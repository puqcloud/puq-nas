// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// ErrPoolNotEmpty is returned when deleting a pool that still holds VMs or storages without force_detach_resources.
var ErrPoolNotEmpty = errors.New("resource pool is not empty")

// ErrPoolQuotaExceeded is returned when creating, cloning, or resizing a VM would exceed pool quotas.
var ErrPoolQuotaExceeded = errors.New("resource pool quota exceeded")

func cloneVMPool(p *VMPool) *VMPool {
	if p == nil {
		return nil
	}
	cp := *p
	cp.VMUUIDs = append([]string(nil), p.VMUUIDs...)
	cp.StorageIDs = append([]string(nil), p.StorageIDs...)
	cp.RBACBindings = append([]VMPoolRBACBinding(nil), p.RBACBindings...)
	return &cp
}

func (m *Manager) ensurePoolsMapLocked() {
	if m.pools == nil {
		m.pools = make(map[string]*VMPool)
	}
}

// ListPools returns all configured Resource Pools sorted by name.
func (m *Manager) ListPools() []VMPool {
	m.mu.RLock()
	out := make([]VMPool, 0, len(m.pools))
	for _, p := range m.pools {
		if p != nil {
			out = append(out, *cloneVMPool(p))
		}
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// CreatePool creates a new Resource Pool and persists it to vault.luks.
func (m *Manager) CreatePool(req VMPool, actor string) (*VMPool, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 64 {
		return nil, errors.New("pool name must be 1..64 characters")
	}
	m.mu.Lock()
	m.ensurePoolsMapLocked()
	for _, existing := range m.pools {
		if existing != nil && strings.EqualFold(existing.Name, name) {
			m.mu.Unlock()
			return nil, fmt.Errorf("resource pool %q already exists", name)
		}
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = newShortID("pool")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	p := &VMPool{
		ID:             id,
		Name:           name,
		Comment:        strings.TrimSpace(req.Comment),
		Color:          strings.TrimSpace(req.Color),
		VMUUIDs:        dedupStrings(req.VMUUIDs),
		StorageIDs:     dedupStrings(req.StorageIDs),
		Quotas:         req.Quotas,
		BackupPolicyID: strings.TrimSpace(req.BackupPolicyID),
		RBACBindings:   normalizePoolBindings(req.RBACBindings),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if p.Color == "" {
		p.Color = "#0077e6"
	}
	m.pools[p.ID] = p
	for _, u := range p.VMUUIDs {
		if vm := m.vms[u]; vm != nil {
			vm.PoolID = p.ID
		}
	}
	poolsCopy := clonePoolsMap(m.pools)
	vmsCopy := cloneVMsMap(m.vms)
	cp := cloneVMPool(p)
	m.mu.Unlock()

	_ = m.store.SavePools(poolsCopy)
	_ = m.store.SaveVMs(vmsCopy)
	m.appendLog("Information", actor, "", fmt.Sprintf("Created resource pool %q (%s).", p.Name, p.ID))
	return cp, nil
}

// UpdatePool updates an existing Resource Pool's metadata, quotas, storages, or RBAC bindings.
func (m *Manager) UpdatePool(id string, req VMPool, actor string) (*VMPool, error) {
	m.mu.Lock()
	m.ensurePoolsMapLocked()
	p := m.pools[id]
	if p == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("resource pool %q not found", id)
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		for otherID, other := range m.pools {
			if otherID != id && other != nil && strings.EqualFold(other.Name, name) {
				m.mu.Unlock()
				return nil, fmt.Errorf("resource pool %q already exists", name)
			}
		}
		p.Name = name
	}
	p.Comment = strings.TrimSpace(req.Comment)
	if c := strings.TrimSpace(req.Color); c != "" {
		p.Color = c
	}
	p.Quotas = req.Quotas
	p.BackupPolicyID = strings.TrimSpace(req.BackupPolicyID)
	if req.StorageIDs != nil {
		p.StorageIDs = dedupStrings(req.StorageIDs)
	}
	if req.RBACBindings != nil {
		p.RBACBindings = normalizePoolBindings(req.RBACBindings)
	}
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	poolsCopy := clonePoolsMap(m.pools)
	cp := cloneVMPool(p)
	m.mu.Unlock()

	_ = m.store.SavePools(poolsCopy)
	m.appendLog("Information", actor, "", fmt.Sprintf("Updated resource pool %q (%s).", p.Name, p.ID))
	return cp, nil
}

// DeletePool deletes a Resource Pool; rejects non-empty pools with ErrPoolNotEmpty unless forceDetach is true.
func (m *Manager) DeletePool(id string, forceDetach bool, actor string) error {
	m.mu.Lock()
	m.ensurePoolsMapLocked()
	p := m.pools[id]
	if p == nil {
		m.mu.Unlock()
		return fmt.Errorf("resource pool %q not found", id)
	}
	if (len(p.VMUUIDs) > 0 || len(p.StorageIDs) > 0) && !forceDetach {
		m.mu.Unlock()
		return fmt.Errorf("%w: pool %q still contains %d VMs and %d storages", ErrPoolNotEmpty, p.Name, len(p.VMUUIDs), len(p.StorageIDs))
	}
	poolName := p.Name
	for _, u := range p.VMUUIDs {
		if vm := m.vms[u]; vm != nil && vm.PoolID == id {
			vm.PoolID = ""
		}
	}
	delete(m.pools, id)
	poolsCopy := clonePoolsMap(m.pools)
	vmsCopy := cloneVMsMap(m.vms)
	m.mu.Unlock()

	_ = m.store.SavePools(poolsCopy)
	_ = m.store.SaveVMs(vmsCopy)
	m.appendLog("Information", actor, "", fmt.Sprintf("Deleted resource pool %q (%s).", poolName, id))
	return nil
}

// AssignVMToPool moves a VM into targetPoolID (or detaches it when targetPoolID is empty).
func (m *Manager) AssignVMToPool(vmUUID, targetPoolID, actor string) error {
	m.mu.Lock()
	m.ensurePoolsMapLocked()
	cfg := m.vms[vmUUID]
	if cfg == nil {
		m.mu.Unlock()
		return fmt.Errorf("VM %s not found", vmUUID)
	}
	if targetPoolID != "" {
		if m.pools[targetPoolID] == nil {
			m.mu.Unlock()
			return fmt.Errorf("resource pool %q not found", targetPoolID)
		}
		if err := m.validatePoolQuotaLocked(targetPoolID, vmUUID, 1, cfg.Hardware.Sockets*cfg.Hardware.Cores, cfg.Hardware.MemoryMB, totalVMDiskBytes(cfg)); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	// Remove from any previous pool
	for _, p := range m.pools {
		if p != nil {
			p.VMUUIDs = removeString(p.VMUUIDs, vmUUID)
		}
	}
	cfg.PoolID = targetPoolID
	if targetPoolID != "" {
		p := m.pools[targetPoolID]
		p.VMUUIDs = dedupStrings(append(p.VMUUIDs, vmUUID))
		p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	poolsCopy := clonePoolsMap(m.pools)
	vmsCopy := cloneVMsMap(m.vms)
	cfgCopy := cloneVMConfig(cfg)
	vmDir, _ := m.resolveVMDirLocked(cfg)
	m.mu.Unlock()

	_ = m.store.SavePools(poolsCopy)
	_ = m.store.SaveVMs(vmsCopy)
	if vmDir != "" {
		_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Assigned VM %q to pool %q.", cfgCopy.Name, targetPoolID))
	return nil
}

func (m *Manager) validatePoolQuotaLocked(poolID, excludeVMUUID string, addVMs, addVCPU, addRAMMB int, addDiskBytes uint64) error {
	if poolID == "" {
		return nil
	}
	p := m.pools[poolID]
	if p == nil {
		return nil
	}
	q := p.Quotas
	if q.MaxVMs <= 0 && q.MaxVCPU <= 0 && q.MaxRAMMB <= 0 && q.MaxStorageGB <= 0 {
		return nil
	}
	var usedVMs, usedVCPU, usedRAMMB int
	var usedBytes uint64
	for _, u := range p.VMUUIDs {
		if u == excludeVMUUID {
			continue
		}
		vm := m.vms[u]
		if vm == nil {
			continue
		}
		usedVMs++
		vcpus := vm.Hardware.VCPUs
		if vcpus <= 0 {
			vcpus = max(1, vm.Hardware.Sockets) * max(1, vm.Hardware.Cores)
		}
		usedVCPU += vcpus
		usedRAMMB += vm.Hardware.MemoryMB
		usedBytes += totalVMDiskBytes(vm)
	}
	if q.MaxVMs > 0 && usedVMs+addVMs > q.MaxVMs {
		return fmt.Errorf("%w: pool %q max_vms=%d (used=%d, requested=+%d)", ErrPoolQuotaExceeded, p.Name, q.MaxVMs, usedVMs, addVMs)
	}
	if q.MaxVCPU > 0 && usedVCPU+addVCPU > q.MaxVCPU {
		return fmt.Errorf("%w: pool %q max_vcpu=%d (used=%d, requested=+%d)", ErrPoolQuotaExceeded, p.Name, q.MaxVCPU, usedVCPU, addVCPU)
	}
	if q.MaxRAMMB > 0 && usedRAMMB+addRAMMB > q.MaxRAMMB {
		return fmt.Errorf("%w: pool %q max_ram_mb=%d (used=%d, requested=+%d)", ErrPoolQuotaExceeded, p.Name, q.MaxRAMMB, usedRAMMB, addRAMMB)
	}
	if q.MaxStorageGB > 0 {
		maxBytes := uint64(q.MaxStorageGB) * 1024 * 1024 * 1024
		if usedBytes+addDiskBytes > maxBytes {
			return fmt.Errorf("%w: pool %q max_storage_gb=%d", ErrPoolQuotaExceeded, p.Name, q.MaxStorageGB)
		}
	}
	return nil
}

func totalVMDiskBytes(cfg *VMConfig) uint64 {
	if cfg == nil {
		return 0
	}
	var sum uint64
	for _, d := range cfg.Hardware.Disks {
		sum += d.SizeBytes
	}
	return sum
}

// callerPoolRole returns "admin", "operator", "viewer", or "" for the VM's resource pool.
func (m *Manager) callerPoolRole(r *http.Request, vmUUID string) string {
	user, isAdmin, groups := callerIdentity(r)
	if isAdmin {
		return "admin"
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg := m.vms[vmUUID]
	if cfg == nil || cfg.PoolID == "" {
		return ""
	}
	p := m.pools[cfg.PoolID]
	if p == nil {
		return ""
	}
	rank := map[string]int{"": 0, "viewer": 1, "operator": 2, "admin": 3}
	best := ""
	groupSet := make(map[string]bool, len(groups))
	for _, g := range groups {
		groupSet[strings.ToLower(strings.TrimSpace(g))] = true
	}
	for _, b := range p.RBACBindings {
		matched := false
		if b.IsGroup {
			matched = groupSet[strings.ToLower(strings.TrimSpace(b.Principal))]
		} else {
			matched = strings.EqualFold(strings.TrimSpace(b.Principal), strings.TrimSpace(user))
		}
		if matched && rank[b.Role] > rank[best] {
			best = b.Role
		}
	}
	return best
}

// ExecutePoolAction runs a batch lifecycle action (start, shutdown, stop, reboot) across pool VMs ordered by StartOrder/ShutdownOrder.
func (m *Manager) ExecutePoolAction(ctx context.Context, poolID, action, targetStorageID, actor string) (*VMOperation, error) {
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "start", "shutdown", "stop", "reboot", "migrate":
	default:
		return nil, fmt.Errorf("unsupported pool action %q", action)
	}
	m.mu.RLock()
	p := m.pools[poolID]
	if p == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("resource pool %q not found", poolID)
	}
	poolName := p.Name
	type member struct {
		uuid          string
		name          string
		startOrder    int
		shutdownOrder int
		delaySec      int
	}
	var members []member
	for _, u := range p.VMUUIDs {
		if cfg := m.vms[u]; cfg != nil && !cfg.Template {
			members = append(members, member{
				uuid:          u,
				name:          cfg.Name,
				startOrder:    cfg.Options.StartOrder,
				shutdownOrder: cfg.Options.ShutdownOrder,
				delaySec:      cfg.Options.StartupDelaySec,
			})
		}
	}
	m.mu.RUnlock()

	if action == "start" {
		sort.Slice(members, func(i, j int) bool {
			if members[i].startOrder != members[j].startOrder {
				return members[i].startOrder < members[j].startOrder
			}
			return members[i].name < members[j].name
		})
	} else {
		sort.Slice(members, func(i, j int) bool {
			if members[i].shutdownOrder != members[j].shutdownOrder {
				return members[i].shutdownOrder < members[j].shutdownOrder
			}
			return members[i].startOrder > members[j].startOrder
		})
	}

	return m.enqueueTrackedOperation(
		"pool_action",
		fmt.Sprintf("Pool %q: %s (%d VMs)", poolName, strings.Title(action), len(members)),
		action, targetStorageID, "pool", poolID, targetStorageID, "", poolName, actor, true, true,
		func(opID string, opCtx context.Context) (string, error) {
			done := 0
			total := max(1, len(members))
			for idx, mem := range members {
				if opCtx.Err() != nil {
					return "", opCtx.Err()
				}
				pct := float64(idx*100) / float64(total)
				m.updateOperation(opID, fmt.Sprintf("%s %s", strings.Title(action), mem.name), pct, -1, -1, -1, -1, "")
				var err error
				switch action {
				case "start":
					err = m.StartVM(opCtx, mem.uuid, actor)
					if err == nil && mem.delaySec > 0 && idx < len(members)-1 {
						select {
						case <-time.After(time.Duration(min(mem.delaySec, 30)) * time.Second):
						case <-opCtx.Done():
							return "", opCtx.Err()
						}
					}
				case "shutdown":
					err = m.ShutdownVM(opCtx, mem.uuid, false, actor)
				case "stop":
					err = m.ShutdownVM(opCtx, mem.uuid, true, actor)
				case "reboot":
					err = m.RebootVM(opCtx, mem.uuid, actor)
				case "migrate":
					if targetStorageID != "" {
						_, err = m.StartMoveVMStorageOperation(mem.uuid, targetStorageID, true, actor)
					}
				}
				if err != nil {
					m.updateOperation(opID, "", pct, -1, -1, -1, -1, fmt.Sprintf("%s: %v", mem.name, err))
				} else {
					done++
				}
			}
			return fmt.Sprintf("Pool %s completed (%d/%d VMs)", action, done, len(members)), nil
		},
	)
}

func clonePoolsMap(in map[string]*VMPool) map[string]*VMPool {
	out := make(map[string]*VMPool, len(in))
	for k, v := range in {
		if v != nil {
			out[k] = cloneVMPool(v)
		}
	}
	return out
}

func normalizePoolBindings(in []VMPoolRBACBinding) []VMPoolRBACBinding {
	var out []VMPoolRBACBinding
	for _, b := range in {
		p := strings.TrimSpace(b.Principal)
		if p == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(b.Role))
		if role != "viewer" && role != "operator" && role != "admin" {
			role = "viewer"
		}
		out = append(out, VMPoolRBACBinding{Principal: p, IsGroup: b.IsGroup, Role: role})
	}
	return out
}

func dedupStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func removeString(in []string, target string) []string {
	out := in[:0]
	for _, s := range in {
		if s != target {
			out = append(out, s)
		}
	}
	return out
}
