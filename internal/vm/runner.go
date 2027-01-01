// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/system"
)

type vmRuntimeState struct {
	VMUUID                     string
	VMID                       int
	PID                        int
	Status                     string // "starting" | "running" | "shutting_down" | "paused" | "suspended"
	StartedAt                  time.Time
	QMP                        *QMPClient
	HelperPIDs                 []int
	TapNames                   []string
	StartedBootSplash          string
	StartedBootSplashTimeoutMs int
	HostCPUPercent             float64
	HostMemBytes               uint64
	GuestIPs        []string
	GuestAgentState string
	DiskStats       map[string]VMDiskRate
	NICStats        map[string]VMNICRate
	PendingChanges  []string
	LastError       string

	prevCPUJiffies uint64
	prevSampleAt   time.Time
	prevNICBytes   map[string][2]uint64
	prevDiskBytes  map[string][2]uint64
	prevDiskOps    map[string][2]uint64
}

type persistedRunState struct {
	VMUUID     string   `json:"vm_uuid"`
	VMID       int      `json:"vmid,omitempty"`
	PID        int      `json:"pid"`
	StartedAt  string   `json:"started_at"`
	HelperPIDs []int    `json:"helper_pids,omitempty"`
	TapNames   []string `json:"tap_names,omitempty"`
}

func (m *Manager) vmRunDir(vmUUID string) string {
	return filepath.Join(m.runDir, vmUUID)
}

func (m *Manager) saveRunState(rs *vmRuntimeState) {
	dir := m.vmRunDir(rs.VMUUID)
	_ = os.MkdirAll(dir, 0o755)
	st := persistedRunState{
		VMUUID:     rs.VMUUID,
		VMID:       rs.VMID,
		PID:        rs.PID,
		StartedAt:  rs.StartedAt.Format(time.RFC3339),
		HelperPIDs: rs.HelperPIDs,
		TapNames:   rs.TapNames,
	}
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o644)
}

func (m *Manager) removeRunState(vmUUID string) {
	_ = os.RemoveAll(m.vmRunDir(vmUUID))
}

// Bootstrap initializes stored state, mounts NFS datastores, reconciles bridges & running QEMU instances, and starts autostart VMs.
func (m *Manager) Bootstrap(ctx context.Context) {
	m.bootstrapActive.Store(true)
	m.bootstrapStartedNano.Store(time.Now().UnixNano())
	m.bootstrapPhase.Store("loading_vault")
	defer func() {
		m.bootstrapPhase.Store("ready")
		m.bootstrapActive.Store(false)
		go m.publishTaskEvent("vms.changed", map[string]any{"reason": "bootstrap_ready"})
	}()

	if os.Geteuid() == 0 {
		_ = system.EnsureKVMReady(system.DefaultTuningOptions())
	}
	st, err := m.store.LoadAll()
	if err == nil && st != nil {
		m.mu.Lock()
		m.vms = st.VMs
		m.secrets = st.Secrets
		m.datastores = st.Datastores
		m.bridges = st.Bridges
		m.settings = st.Settings
		m.maxMigLimit.Store(int32(m.settings.EffectiveMaxConcurrentMigrations()))
		m.maxBkpLimit.Store(int32(m.settings.EffectiveMaxConcurrentBackups()))
		m.pbsRepos = st.PBSRepos
		m.pools = st.Pools
		m.snippets = st.Snippets
		m.syncPBSReposToDatastoresLocked()
		m.mu.Unlock()
		m.logMu.Lock()
		m.logs = st.Logs
		m.logMu.Unlock()
		if len(st.Operations) > 0 {
			m.opMu.Lock()
			m.operations = st.Operations
			m.opMu.Unlock()
		}
	}

	m.hostCPUCores, m.hostCPUModel = readHostCPUInfo()
	m.bootstrapPhase.Store("mounting_datastores")
	m.syncDefaultDatastoreFromLocation(ctx)
	m.deduplicateDatastoresByPath()
	mountCtx, mountCancel := context.WithTimeout(ctx, 25*time.Second)
	m.MountPersistedNFSDatastores(mountCtx)
	mountCancel()
	m.bootstrapPhase.Store("scanning_datastores")
	m.normalizeAllVMConfigsPortable()
	_, _ = m.ScanAndImportDatastoreVMs(ctx, "SYSTEM")
	m.reconcileAllUnusedDisks()
	m.ReconcileBridges()
	m.bootstrapPhase.Store("reconciling_processes")
	m.reconcileLiveProcesses(ctx)
	m.reconcileStuckVMLocksAndTempFiles()
	m.loadBackupSchedules()
	m.bootstrapPhase.Store("autostart")
	m.runAutostartVMs(ctx)

	m.appendLog("Information", "SYSTEM", "", "Virtual Machine Manager bootstrap completed.")
	go m.telemetryLoop(ctx)
	go m.metricsFlushLoop(ctx)
	go m.datastoreDiscoveryLoop(ctx)
	go m.backupSchedulerLoop(ctx)
}

func (m *Manager) normalizeAllVMConfigsPortable() {
	m.mu.Lock()
	anyChanged := false
	for _, cfg := range m.vms {
		if cfg == nil {
			continue
		}
		if changed, _ := m.normalizePortableVMConfigLocked(cfg, false); changed {
			cfg.Generation++
			if vmDir, err := m.resolveVMDirLocked(cfg); err == nil && vmDir != "" {
				_ = m.store.WriteFolderVMConfig(vmDir, cfg)
			}
			anyChanged = true
		}
	}
	var vmsCopy map[string]*VMConfig
	if anyChanged {
		vmsCopy = cloneVMsMap(m.vms)
	}
	m.mu.Unlock()
	if anyChanged {
		_ = m.store.SaveVMs(vmsCopy)
	}
}

func probeODirectSupport(path string) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	f, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECT, 0)
	if err == nil {
		_ = syscall.Close(f)
		return true
	}
	if errors.Is(err, syscall.EINVAL) {
		return false
	}
	if os.IsNotExist(err) {
		probePath := filepath.Join(filepath.Dir(path), ".odirect-probe")
		pf, perr := syscall.Open(probePath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_DIRECT, 0o600)
		if perr == nil {
			_ = syscall.Close(pf)
			_ = os.Remove(probePath)
			return true
		}
		_ = os.Remove(probePath)
		if errors.Is(perr, syscall.EINVAL) {
			return false
		}
	}
	return true
}

func (m *Manager) reconcileLiveProcesses(ctx context.Context) {
	entries, err := os.ReadDir(m.runDir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(m.runDir, ent.Name(), "state.json"))
		if err != nil {
			continue
		}
		var ps persistedRunState
		if json.Unmarshal(raw, &ps) != nil || ps.PID <= 0 {
			continue
		}
		vmUUID := strings.TrimSpace(ps.VMUUID)
		if vmUUID == "" && isUUIDLike(ent.Name()) {
			vmUUID = strings.ToLower(ent.Name())
		}
		if vmUUID == "" && ps.VMID > 0 {
			m.mu.RLock()
			for _, v := range m.vms {
				if v.VMID == ps.VMID {
					vmUUID = v.UUID
					break
				}
			}
			m.mu.RUnlock()
		}
		if vmUUID == "" {
			continue
		}
		if !isQEMUProcessAlive(ps.PID, vmUUID, ps.VMID) {
			m.cleanupDetachedVM(vmUUID, ps.TapNames)
			continue
		}
		qmpSock := filepath.Join(m.runDir, ent.Name(), "qmp.sock")
		qmp, qerr := DialQMP(ctx, qmpSock)
		if qerr != nil {
			continue
		}
		startedAt, _ := time.Parse(time.RFC3339, ps.StartedAt)
		if startedAt.IsZero() {
			startedAt = time.Now().UTC()
		}
		rs := &vmRuntimeState{
			VMUUID:     vmUUID,
			VMID:       ps.VMID,
			PID:        ps.PID,
			Status:     "running",
			StartedAt:  startedAt,
			QMP:        qmp,
			HelperPIDs: ps.HelperPIDs,
			TapNames:   ps.TapNames,
			DiskStats:  map[string]VMDiskRate{},
			NICStats:   map[string]VMNICRate{},
		}
		if status, serr := qmp.QueryStatus(ctx); serr == nil && status == "paused" {
			rs.Status = "paused"
		}
		m.runMu.Lock()
		m.running[vmUUID] = rs
		m.runMu.Unlock()
		go m.watchQMPEvents(vmUUID, qmp)
	}
}

func isQEMUProcessAlive(pid int, vmUUID string, legacyVMID int) bool {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	s := string(cmdline)
	if vmUUID != "" && strings.Contains(s, vmUUID) {
		return true
	}
	return legacyVMID > 0 && strings.Contains(s, fmt.Sprintf("puqvm-%d", legacyVMID))
}

// AutostartStartupStatus reports whether VM autostart is currently running on boot.
func (m *Manager) AutostartStartupStatus() (bool, string) {
	if !m.autostartActive.Load() {
		return false, ""
	}
	m.autostartMu.RLock()
	p := m.autostartPhase
	m.autostartMu.RUnlock()
	if p == "" {
		p = "Starting Virtual Machines..."
	}
	return true, p
}

func (m *Manager) runAutostartVMs(ctx context.Context) {
	m.mu.RLock()
	var list []*VMConfig
	for _, v := range m.vms {
		if v.Template {
			continue
		}
		if v.Options.Autostart == "yes" || (v.Options.Autostart == "last_state" && v.Options.LastRunning) {
			list = append(list, cloneVMConfig(v))
		}
	}
	m.mu.RUnlock()

	if len(list) == 0 {
		return
	}
	m.autostartActive.Store(true)
	defer func() {
		m.autostartActive.Store(false)
		m.autostartMu.Lock()
		m.autostartPhase = ""
		m.autostartMu.Unlock()
	}()

	sort.Slice(list, func(i, j int) bool {
		if list[i].Options.StartOrder != list[j].Options.StartOrder {
			return list[i].Options.StartOrder < list[j].Options.StartOrder
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})

	for idx, v := range list {
		if ctx.Err() != nil {
			return
		}
		m.autostartMu.Lock()
		m.autostartPhase = fmt.Sprintf("Starting Virtual Machine %q (%d/%d)...", v.Name, idx+1, len(list))
		m.autostartMu.Unlock()
		if v.Options.StartupDelaySec > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(v.Options.StartupDelaySec) * time.Second):
			}
		}
		if err := m.StartVM(ctx, v.UUID, "SYSTEM"); err != nil {
			m.appendLog("Warning", "SYSTEM", v.UUID, fmt.Sprintf("Autostart failed for %s: %v", v.Name, err))
		}
	}
}

// CreateVM assigns a UUID, creates its Btrfs subvolume/folder + NOCOW disks, and persists vm.json.
func (m *Manager) CreateVM(ctx context.Context, cfg VMConfig, actor string) (*VMConfig, error) {
	if err := validateVMConfigBasics(&cfg); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	cfg.UUID = strings.ToLower(strings.TrimSpace(cfg.UUID))
	if cfg.UUID == "" {
		cfg.UUID = generateUUIDv4()
	} else if _, used := m.vms[cfg.UUID]; used {
		m.mu.Unlock()
		return nil, fmt.Errorf("VM UUID %s is already in use", cfg.UUID)
	}
	cfg.Name = DeduplicateVMName(cfg.Name, m.vms, "")
	cfg.SchemaVersion = CurrentVMSchemaVersion
	cfg.Generation = 1
	if cfg.OwnerNodeID == "" {
		cfg.OwnerNodeID = m.nodeID
	}
	if cfg.PathMode == "" {
		cfg.PathMode = "datastore"
	}
	if cfg.PathMode == "custom" || cfg.PathMode == "share" {
		cleanCustom, verr := ValidateVMFolderPath(cfg.CustomDir)
		if verr != nil {
			m.mu.Unlock()
			return nil, verr
		}
		var matchedDS *VMDatastore
		for _, ds := range m.datastores {
			if ds != nil && ds.Path != "" && filepath.Clean(ds.Path) == cleanCustom {
				matchedDS = ds
				break
			}
		}
		if matchedDS == nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("VM storage path %q must be a configured VMM Storage pool", cleanCustom)
		}
		cfg.PathMode = "datastore"
		cfg.StorageID = matchedDS.ID
		cfg.CustomDir = ""
	}
	if cfg.StorageID == "" && cfg.PathMode == "datastore" {
		cfg.StorageID = m.settings.DefaultStorageID
	}
	if cfg.PathMode == "datastore" && cfg.StorageID != "" {
		if err := m.requireDatastoreOnlineLocked(cfg.StorageID); err != nil {
			m.mu.Unlock()
			return nil, err
		}
	}
	if ds, ok := m.datastores[cfg.StorageID]; ok && cfg.StorageGroup == "" {
		cfg.StorageGroup = ds.StorageGroup
	}
	if cfg.PoolID != "" {
		if m.pools[cfg.PoolID] == nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("resource pool %q not found", cfg.PoolID)
		}
		if err := m.validatePoolQuotaLocked(cfg.PoolID, "", 1, max(1, cfg.Hardware.Sockets)*max(1, cfg.Hardware.Cores), cfg.Hardware.MemoryMB, totalVMDiskBytes(&cfg)); err != nil {
			m.mu.Unlock()
			return nil, err
		}
	}
	if _, perr := m.normalizePortableVMConfigLocked(&cfg, true); perr != nil {
		m.mu.Unlock()
		return nil, perr
	}
	if cfg.Options.SMBIOS.UUID == "" {
		cfg.Options.SMBIOS.UUID = cfg.UUID
	}
	cfg.CreatedAt = now
	cfg.UpdatedAt = now

	vmDir, err := m.resolveVMDirLocked(&cfg)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	onBtrfs := false
	if ds, ok := m.datastores[cfg.StorageID]; ok && ds.Type == "local_btrfs" {
		onBtrfs = true
	}
	m.mu.Unlock()

	if err := ensureVMFolderLayout(vmDir, onBtrfs); err != nil {
		return nil, err
	}

	// Provision any newly requested disks
	for i := range cfg.Hardware.Disks {
		d := &cfg.Hardware.Disks[i]
		if d.ID == "" {
			d.ID = fmt.Sprintf("scsi%d", i)
		}
		if d.Format == "" {
			d.Format = "qcow2"
		}
		if d.Controller == "" {
			d.Controller = cfg.Hardware.SCSIHW
		}
		if d.CustomPath == "" && d.VolumeRef == "" {
			if d.StorageID == "" {
				d.StorageID = cfg.StorageID
			}
			diskUUID, fileName := newUniqueDiskFileName(d.Format)
			if d.DiskUUID == "" {
				d.DiskUUID = diskUUID
			}
			relDisk := filepath.Join(cfg.VMDirRel, "disks", fileName)
			if cfg.PathMode != "datastore" {
				d.CustomPath = filepath.Join(vmDir, "disks", fileName)
			} else {
				d.VolumeRef = relDisk
			}
			m.mu.RLock()
			hostPath, perr := m.resolveDiskHostPathLocked(&cfg, *d)
			m.mu.RUnlock()
			if perr != nil {
				return nil, perr
			}
			if _, statErr := os.Stat(hostPath); os.IsNotExist(statErr) && d.SizeBytes > 0 {
				if d.StorageID != "" && d.StorageID != cfg.StorageID && cfg.PathMode == "datastore" && cfg.VMDirRel != "" {
					m.mu.RLock()
					secDS := m.datastores[d.StorageID]
					m.mu.RUnlock()
					if secDS != nil && secDS.Path != "" {
						_ = ensureVMFolderLayout(filepath.Join(secDS.Path, cfg.VMDirRel), secDS.Type == "local_btrfs")
					}
				}
				if err := createDiskImageFile(hostPath, d.Format, d.SizeBytes); err != nil {
					return nil, err
				}
			}
		}
	}

	// Initialize OVMF efivars.fd when UEFI is selected
	if strings.EqualFold(cfg.Hardware.BIOS, "ovmf") {
		if cfg.Hardware.EFIDisk == nil {
			cfg.Hardware.EFIDisk = &VMEFIDisk{StorageID: cfg.StorageID}
		}
		if err := ensureEFIVarsFile(vmDir, cfg.Hardware.EFIDisk.PreEnrolledKeys); err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	m.vms[cfg.UUID] = cloneVMConfig(&cfg)
	var poolsCopy map[string]*VMPool
	if cfg.PoolID != "" && m.pools != nil {
		if p := m.pools[cfg.PoolID]; p != nil {
			p.VMUUIDs = dedupStrings(append(p.VMUUIDs, cfg.UUID))
			poolsCopy = clonePoolsMap(m.pools)
		}
	}
	vmsCopy := cloneVMsMap(m.vms)
	settingsCopy := m.settings
	m.mu.Unlock()

	_ = m.store.SaveVMs(vmsCopy)
	if poolsCopy != nil {
		_ = m.store.SavePools(poolsCopy)
	}
	_ = m.store.SaveSettings(settingsCopy)
	_ = m.store.WriteFolderVMConfig(vmDir, &cfg)
	m.appendLog("Information", actor, cfg.UUID, fmt.Sprintf("Created virtual machine %q.", cfg.Name))
	return cloneVMConfig(&cfg), nil
}

func ensureEFIVarsFile(vmDir string, secboot bool) error {
	dst := filepath.Join(vmDir, "efivars.fd")
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	tpl := ovmfVarsTemplate
	if secboot {
		if _, err := os.Stat(ovmfVarsSecbootTpl); err == nil {
			tpl = ovmfVarsSecbootTpl
		}
	}
	raw, err := os.ReadFile(tpl)
	if err != nil {
		// Create 528 KiB zeroed NVRAM fallback in unit tests where /usr/share/OVMF isn't present
		if os.IsNotExist(err) {
			return os.WriteFile(dst, make([]byte, 540672), 0o644)
		}
		return err
	}
	return os.WriteFile(dst, raw, 0o644)
}

func cloneVMsMap(in map[string]*VMConfig) map[string]*VMConfig {
	out := make(map[string]*VMConfig, len(in))
	for k, v := range in {
		out[k] = cloneVMConfig(v)
	}
	return out
}

// UpdateVM updates a VM's configuration and mirrors vm.json.
func (m *Manager) UpdateVM(ctx context.Context, vmUUID string, next VMConfig, actor string) (*VMConfig, error) {
	if err := validateVMConfigBasics(&next); err != nil {
		return nil, err
	}

	m.runMu.RLock()
	rs := m.running[vmUUID]
	isRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
	m.runMu.RUnlock()

	m.mu.Lock()
	cur, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if err := m.checkVMEditAllowedLocked(cur); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if isRunning {
		if err := validateLiveVMUpdate(cur, &next); err != nil {
			m.mu.Unlock()
			return nil, err
		}
	}
	next.VMID = cur.VMID
	next.UUID = cur.UUID
	next.Name = DeduplicateVMName(next.Name, m.vms, vmUUID)
	next.SchemaVersion = CurrentVMSchemaVersion
	next.Generation = cur.Generation + 1
	next.OwnerNodeID = cur.OwnerNodeID
	next.CreatedAt = cur.CreatedAt
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if len(next.Snapshots) == 0 && len(cur.Snapshots) > 0 {
		next.Snapshots = cur.Snapshots
	}
	if _, perr := m.normalizePortableVMConfigLocked(&next, true); perr != nil {
		m.mu.Unlock()
		return nil, perr
	}
	vmDir, err := m.resolveVMDirLocked(&next)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}

	// Auto-provision any newly added disks that do not have a backing file yet,
	// and relocate disks in images/ into the VM's canonical disks/ directory.
	type diskProvisionSpec struct {
		path   string
		format string
		size   uint64
	}
	var toCreate []diskProvisionSpec
	for i := range next.Hardware.Disks {
		d := &next.Hardware.Disks[i]
		if d.ID == "" {
			d.ID = fmt.Sprintf("%s%d", normalizeDiskPrefix(d.Controller), i)
		}
		if d.Format == "" {
			d.Format = "qcow2"
		}
		if d.StorageID == "" {
			d.StorageID = next.StorageID
		}
		if d.VolumeRef != "" && strings.HasPrefix(filepath.ToSlash(d.VolumeRef), "images/") {
			if ds := m.datastores[d.StorageID]; ds != nil && ds.Path != "" {
				srcPath := filepath.Join(ds.Path, filepath.Clean(d.VolumeRef))
				if _, serr := os.Stat(srcPath); serr == nil {
					vmBaseRel := next.VMDirRel
					if vmBaseRel == "" {
						vmBaseRel = fmt.Sprintf("vms/%s", next.UUID)
					}
					diskUUID, fileName := newUniqueDiskFileName(d.Format)
					dstRel := filepath.Join(vmBaseRel, "disks", fileName)
					dstPath := filepath.Join(ds.Path, dstRel)
					_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
					if os.Rename(srcPath, dstPath) == nil {
						d.DiskUUID = diskUUID
						d.VolumeRef = dstRel
						d.CustomPath = ""
					}
				}
			}
		}
		if d.VolumeRef == "" && d.CustomPath == "" {
			diskUUID, fileName := newUniqueDiskFileName(d.Format)
			if d.DiskUUID == "" {
				d.DiskUUID = diskUUID
			}
			if next.VMDirRel != "" {
				d.VolumeRef = filepath.Join(next.VMDirRel, "disks", fileName)
			} else {
				d.CustomPath = filepath.Join(vmDir, "disks", fileName)
			}
		}
		hostPath, derr := m.resolveDiskHostPathLocked(&next, *d)
		if derr == nil && hostPath != "" {
			if _, statErr := os.Stat(hostPath); os.IsNotExist(statErr) && d.SizeBytes > 0 {
				toCreate = append(toCreate, diskProvisionSpec{
					path:   hostPath,
					format: d.Format,
					size:   d.SizeBytes,
				})
			}
		}
	}

	for i := range next.Hardware.Networks {
		if next.Hardware.Networks[i].ID == "" {
			next.Hardware.Networks[i].ID = fmt.Sprintf("net%d", i)
		}
		if next.Hardware.Networks[i].MAC == "" {
			next.Hardware.Networks[i].MAC = GenerateMAC()
		}
	}

	op, _ := m.startOperationWithTarget("hw_update", fmt.Sprintf("Update VM %q", next.Name), "update", next.StorageID, "vm", vmUUID, "", vmUUID, next.Name, actor, false)

	oldCfg := cloneVMConfig(cur)
	m.vms[vmUUID] = cloneVMConfig(&next)
	vmsCopy := cloneVMsMap(m.vms)
	m.mu.Unlock()

	for _, spec := range toCreate {
		_ = os.MkdirAll(filepath.Dir(spec.path), 0o755)
		_ = exec.Command("chattr", "+C", filepath.Dir(spec.path)).Run()
		if err := createDiskImageFile(spec.path, spec.format, spec.size); err != nil {
			m.finishOperation(op.ID, "failed", "", err.Error())
			return nil, fmt.Errorf("create disk %s: %w", filepath.Base(spec.path), err)
		}
	}

	if strings.EqualFold(next.Hardware.BIOS, "ovmf") {
		secboot := next.Hardware.EFIDisk != nil && next.Hardware.EFIDisk.PreEnrolledKeys
		_ = ensureEFIVarsFile(vmDir, secboot)
	}

	if isRunning && rs != nil && rs.QMP != nil {
		if err := m.applyLiveHardwareDiff(ctx, rs, oldCfg, &next); err != nil {
			m.mu.Lock()
			m.vms[vmUUID] = oldCfg
			m.mu.Unlock()
			m.finishOperation(op.ID, "failed", "", err.Error())
			return nil, err
		}
	}

	_ = m.store.SaveVMs(vmsCopy)
	_ = m.store.WriteFolderVMConfig(vmDir, &next)
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Updated configuration for %q.", next.Name))
	m.finishOperation(op.ID, "completed", fmt.Sprintf("Updated %q configuration", next.Name), "")
	return cloneVMConfig(&next), nil
}

func classifyVMUpdateOperation(cur, next *VMConfig, sectionHint string) (kind, title, targetType, targetID string) {
	vmName := next.Name
	sec := strings.ToLower(strings.TrimSpace(sectionHint))
	if sec == "permissions" || (sec == "" && !reflectDeepEqualPerms(cur.Permissions, next.Permissions) && reflectDeepEqualHW(cur.Hardware, next.Hardware)) {
		return "vm_permissions", fmt.Sprintf("Update Permissions (%s)", vmName), "permissions", "permissions"
	}
	if sec == "options" {
		return "vm_options", fmt.Sprintf("Update Options (%s)", vmName), "options", "options"
	}
	if sec == "notes" {
		return "vm_notes", fmt.Sprintf("Update Notes (%s)", vmName), "notes", "notes"
	}

	oldDisks := make(map[string]VMDisk, len(cur.Hardware.Disks))
	for _, d := range cur.Hardware.Disks {
		oldDisks[d.ID] = d
	}
	for _, d := range next.Hardware.Disks {
		if _, ok := oldDisks[d.ID]; !ok {
			return "disk_add", fmt.Sprintf("Add Hard Disk %s (%s)", d.ID, vmName), "disk", d.ID
		}
	}

	oldNICs := make(map[string]VMNIC, len(cur.Hardware.Networks))
	for _, n := range cur.Hardware.Networks {
		oldNICs[n.ID] = n
	}
	for _, n := range next.Hardware.Networks {
		prev, ok := oldNICs[n.ID]
		if !ok || prev != n {
			return "nic_update", fmt.Sprintf("Configure Network %s (%s)", n.ID, vmName), "nic", n.ID
		}
	}
	if len(next.Hardware.Networks) < len(cur.Hardware.Networks) {
		newNICs := make(map[string]bool, len(next.Hardware.Networks))
		for _, n := range next.Hardware.Networks {
			newNICs[n.ID] = true
		}
		for _, n := range cur.Hardware.Networks {
			if !newNICs[n.ID] {
				return "nic_remove", fmt.Sprintf("Remove Network %s (%s)", n.ID, vmName), "nic", n.ID
			}
		}
	}

	oldCDs := make(map[string]VMCDROM, len(cur.Hardware.CDROMs))
	for _, c := range cur.Hardware.CDROMs {
		oldCDs[c.Slot] = c
	}
	for _, c := range next.Hardware.CDROMs {
		prev, ok := oldCDs[c.Slot]
		if !ok || prev != c {
			return "cdrom_update", fmt.Sprintf("Configure CD/DVD %s (%s)", c.Slot, vmName), "cdrom", c.Slot
		}
	}
	if len(next.Hardware.CDROMs) < len(cur.Hardware.CDROMs) {
		return "cdrom_update", fmt.Sprintf("Remove CD/DVD (%s)", vmName), "cdrom", "ide2"
	}

	if cur.Hardware.MemoryMB != next.Hardware.MemoryMB || cur.Hardware.BalloonEnabled != next.Hardware.BalloonEnabled {
		return "hw_update", fmt.Sprintf("Update Memory (%s)", vmName), "hardware", "memory"
	}
	if cur.Hardware.Sockets != next.Hardware.Sockets || cur.Hardware.Cores != next.Hardware.Cores || cur.Hardware.CPUType != next.Hardware.CPUType {
		return "hw_update", fmt.Sprintf("Update CPU (%s)", vmName), "hardware", "cpu"
	}
	if cur.Hardware.BIOS != next.Hardware.BIOS {
		return "hw_update", fmt.Sprintf("Update BIOS (%s)", vmName), "hardware", "bios"
	}
	if cur.Hardware.Display != next.Hardware.Display {
		return "hw_update", fmt.Sprintf("Update Display (%s)", vmName), "hardware", "display"
	}
	if cur.Hardware.Machine != next.Hardware.Machine {
		return "hw_update", fmt.Sprintf("Update Machine (%s)", vmName), "hardware", "machine"
	}
	if cur.Hardware.SCSIHW != next.Hardware.SCSIHW {
		return "hw_update", fmt.Sprintf("Update SCSI Controller (%s)", vmName), "hardware", "scsihw"
	}
	return "hw_update", fmt.Sprintf("Update VM %q", vmName), "vm", next.UUID
}

func reflectDeepEqualPerms(a, b VMPermissions) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return string(aj) == string(bj)
}

func reflectDeepEqualHW(a, b VMHardware) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return string(aj) == string(bj)
}

// StartUpdateVMAsync validates and enqueues a VM configuration update in the per-VM FIFO task queue.
func (m *Manager) StartUpdateVMAsync(vmUUID string, next VMConfig, sectionHint, actor string) (*VMConfig, *VMOperation, error) {
	if err := validateVMConfigBasics(&next); err != nil {
		return nil, nil, err
	}

	m.runMu.RLock()
	rs := m.running[vmUUID]
	isRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
	m.runMu.RUnlock()

	m.mu.Lock()
	cur, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if err := m.checkVMEditAllowedLocked(cur); err != nil {
		m.mu.Unlock()
		return nil, nil, err
	}
	if isRunning {
		if err := validateLiveVMUpdate(cur, &next); err != nil {
			m.mu.Unlock()
			return nil, nil, err
		}
	}
	next.VMID = cur.VMID
	next.UUID = cur.UUID
	next.Name = DeduplicateVMName(next.Name, m.vms, vmUUID)
	next.SchemaVersion = CurrentVMSchemaVersion
	next.Generation = cur.Generation + 1
	next.OwnerNodeID = cur.OwnerNodeID
	next.CreatedAt = cur.CreatedAt
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if len(next.Snapshots) == 0 && len(cur.Snapshots) > 0 {
		next.Snapshots = cur.Snapshots
	}
	if _, perr := m.normalizePortableVMConfigLocked(&next, true); perr != nil {
		m.mu.Unlock()
		return nil, nil, perr
	}
	vmDir, err := m.resolveVMDirLocked(&next)
	if err != nil {
		m.mu.Unlock()
		return nil, nil, err
	}

	type diskProvisionSpec struct {
		path   string
		format string
		size   uint64
	}
	var toCreate []diskProvisionSpec
	for i := range next.Hardware.Disks {
		d := &next.Hardware.Disks[i]
		if d.ID == "" {
			d.ID = fmt.Sprintf("%s%d", normalizeDiskPrefix(d.Controller), i)
		}
		if d.Format == "" {
			d.Format = "qcow2"
		}
		if d.StorageID == "" {
			d.StorageID = next.StorageID
		}
		if d.VolumeRef != "" && strings.HasPrefix(filepath.ToSlash(d.VolumeRef), "images/") {
			if ds := m.datastores[d.StorageID]; ds != nil && ds.Path != "" {
				srcPath := filepath.Join(ds.Path, filepath.Clean(d.VolumeRef))
				if _, serr := os.Stat(srcPath); serr == nil {
					vmBaseRel := next.VMDirRel
					if vmBaseRel == "" {
						vmBaseRel = fmt.Sprintf("vms/%s", next.UUID)
					}
					diskUUID, fileName := newUniqueDiskFileName(d.Format)
					dstRel := filepath.Join(vmBaseRel, "disks", fileName)
					dstPath := filepath.Join(ds.Path, dstRel)
					_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
					if os.Rename(srcPath, dstPath) == nil {
						d.DiskUUID = diskUUID
						d.VolumeRef = dstRel
						d.CustomPath = ""
					}
				}
			}
		}
		if d.VolumeRef == "" && d.CustomPath == "" {
			diskUUID, fileName := newUniqueDiskFileName(d.Format)
			if d.DiskUUID == "" {
				d.DiskUUID = diskUUID
			}
			if next.VMDirRel != "" {
				d.VolumeRef = filepath.Join(next.VMDirRel, "disks", fileName)
			} else {
				d.CustomPath = filepath.Join(vmDir, "disks", fileName)
			}
		}
		hostPath, derr := m.resolveDiskHostPathLocked(&next, *d)
		if derr == nil && hostPath != "" {
			if _, statErr := os.Stat(hostPath); os.IsNotExist(statErr) && d.SizeBytes > 0 {
				toCreate = append(toCreate, diskProvisionSpec{
					path:   hostPath,
					format: d.Format,
					size:   d.SizeBytes,
				})
			}
		}
	}
	for i := range next.Hardware.Networks {
		if next.Hardware.Networks[i].ID == "" {
			next.Hardware.Networks[i].ID = fmt.Sprintf("net%d", i)
		}
		if next.Hardware.Networks[i].MAC == "" {
			next.Hardware.Networks[i].MAC = GenerateMAC()
		}
	}

	kind, title, targetType, targetID := classifyVMUpdateOperation(cur, &next, sectionHint)
	oldCfg := cloneVMConfig(cur)
	nextCopy := cloneVMConfig(&next)

	op, opErr := m.enqueueTrackedOperation(kind, title, "update", next.StorageID, targetType, targetID, "", vmUUID, next.Name, actor, true, true, func(opID string, opCtx context.Context) (string, error) {
		var createdFiles []string
		for _, spec := range toCreate {
			if opCtx.Err() != nil {
				for _, f := range createdFiles {
					_ = os.Remove(f)
				}
				return "", opCtx.Err()
			}
			m.updateOperation(opID, "Creating disk image", 25, -1, -1, -1, -1, filepath.Base(spec.path))
			_ = os.MkdirAll(filepath.Dir(spec.path), 0o755)
			_ = exec.Command("chattr", "+C", filepath.Dir(spec.path)).Run()
			if err := createDiskImageFile(spec.path, spec.format, spec.size); err != nil {
				for _, f := range createdFiles {
					_ = os.Remove(f)
				}
				m.mu.Lock()
				m.vms[vmUUID] = oldCfg
				m.mu.Unlock()
				return "", fmt.Errorf("create disk %s: %w", filepath.Base(spec.path), err)
			}
			createdFiles = append(createdFiles, spec.path)
		}

		if strings.EqualFold(nextCopy.Hardware.BIOS, "ovmf") {
			secboot := nextCopy.Hardware.EFIDisk != nil && nextCopy.Hardware.EFIDisk.PreEnrolledKeys
			_ = ensureEFIVarsFile(vmDir, secboot)
		}

		m.runMu.RLock()
		curRS := m.running[vmUUID]
		curRunning := curRS != nil && (curRS.Status == "running" || curRS.Status == "paused" || curRS.Status == "starting")
		m.runMu.RUnlock()
		if curRunning && curRS != nil && curRS.QMP != nil {
			m.updateOperation(opID, "Applying live hardware changes", 65, -1, -1, -1, -1, "")
			if err := m.applyLiveHardwareDiff(opCtx, curRS, oldCfg, nextCopy); err != nil {
				for _, f := range createdFiles {
					_ = os.Remove(f)
				}
				m.mu.Lock()
				m.vms[vmUUID] = oldCfg
				m.mu.Unlock()
				return "", err
			}
		}

		m.mu.Lock()
		m.vms[vmUUID] = cloneVMConfig(nextCopy)
		vmsCopy := cloneVMsMap(m.vms)
		m.mu.Unlock()

		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, nextCopy)
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Updated configuration for %q.", nextCopy.Name))
		return fmt.Sprintf("Updated %q (%s)", nextCopy.Name, targetID), nil
	})
	if opErr != nil {
		m.mu.Unlock()
		return nil, nil, opErr
	}

	m.vms[vmUUID] = cloneVMConfig(&next)
	m.mu.Unlock()
	return cloneVMConfig(&next), op, nil
}

func normalizeDiskPrefix(ctrl string) string {
	switch strings.ToLower(ctrl) {
	case "virtio-blk":
		return "virtio"
	case "sata":
		return "sata"
	case "ide":
		return "ide"
	default:
		return "scsi"
	}
}

// DeleteVM removes a stopped VM and optionally purges its disk files.
func (m *Manager) DeleteVM(vmUUID string, purgeDisks bool, actor string) error {
	return m.DeleteVMWithOptions(vmUUID, purgeDisks, false, actor)
}

// DeleteVMWithOptions removes a stopped VM, optionally purging its disk files and unprotected backup archives.
func (m *Manager) DeleteVMWithOptions(vmUUID string, purgeDisks, purgeBackups bool, actor string) error {
	return m.deleteVMWithProgress("", vmUUID, purgeDisks, purgeBackups, false, actor)
}

// DeleteVMForceWithOptions removes a VM, optionally forcing deletion when storage is crashed/broken.
func (m *Manager) DeleteVMForceWithOptions(vmUUID string, purgeDisks, purgeBackups, force bool, actor string) error {
	return m.deleteVMWithProgress("", vmUUID, purgeDisks, purgeBackups, force, actor)
}

func (m *Manager) isVMStorageBrokenLocked(cfg *VMConfig) (broken bool, readOnly bool, reason string) {
	if cfg == nil {
		return false, false, ""
	}
	checkDS := func(dsID string) (bool, bool, string) {
		if dsID == "" {
			return false, false, ""
		}
		ds := m.datastores[dsID]
		if ds == nil {
			return true, false, fmt.Sprintf("Datastore %q is missing", dsID)
		}
		if ds.Type == "pbs" {
			return false, false, ""
		}
		if ds.Path != "" {
			if volID := storage.ExtractManagedVolumeID(ds.Path); volID != "" {
				st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", volID))
				if !st.Mounted {
					return true, false, fmt.Sprintf("Storage %q backing volume is crashed or unmounted", ds.Name)
				}
				if st.ReadOnly {
					return true, true, fmt.Sprintf("Storage %q backing volume is read-only (I/O error)", ds.Name)
				}
			} else if ds.Type == "nfs" && ds.Mounted && storage.IsMountReadOnly(ds.Path) {
				return true, true, fmt.Sprintf("NFS storage %q is mounted read-only", ds.Name)
			}
		}
		if ds.Status == "crashed" || ds.Status == "missing" || ds.Status == "read_only" {
			msg := ds.StatusReason
			if msg == "" {
				msg = fmt.Sprintf("Storage %q is %s", ds.Name, ds.Status)
			}
			return true, ds.ReadOnly || ds.Status == "read_only", msg
		}
		return false, false, ""
	}
	if b, ro, msg := checkDS(cfg.StorageID); b {
		return b, ro, msg
	}
	for _, d := range cfg.Hardware.Disks {
		if d.StorageID != "" && d.StorageID != cfg.StorageID {
			if b, ro, msg := checkDS(d.StorageID); b {
				return b, ro, msg
			}
		}
		if d.CustomPath != "" {
			if volID := storage.ExtractManagedVolumeID(d.CustomPath); volID != "" {
				st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", volID))
				if !st.Mounted {
					return true, false, fmt.Sprintf("Disk %s backing volume is crashed or unmounted", d.ID)
				}
				if st.ReadOnly {
					return true, true, fmt.Sprintf("Disk %s backing volume is read-only (I/O error)", d.ID)
				}
			}
		}
		if dp, derr := m.resolveDiskHostPathLocked(cfg, d); derr == nil && strings.HasPrefix(filepath.Clean(dp), "/mnt/volumes/") {
			if _, statErr := os.Stat(dp); errors.Is(statErr, os.ErrNotExist) {
				return true, false, fmt.Sprintf("Virtual disk %s file is missing (%s) — backing storage was lost or recreated", d.ID, dp)
			}
		}
	}
	return false, false, ""
}

// QuiesceVolume force-stops running VMs whose storage resides on the given managed volumeID.
func (m *Manager) QuiesceVolume(volumeID string) int {
	volID := strings.TrimSpace(volumeID)
	if volID == "" {
		return 0
	}
	prefix := filepath.Join("/mnt/volumes", volID)
	matchesPrefix := func(p string) bool {
		clean := filepath.Clean(strings.TrimSpace(p))
		return clean == prefix || strings.HasPrefix(clean, prefix+"/")
	}
	m.mu.RLock()
	affected := make(map[string]bool)
	for uuid, cfg := range m.vms {
		if cfg == nil {
			continue
		}
		if ds := m.datastores[cfg.StorageID]; ds != nil && matchesPrefix(ds.Path) {
			affected[uuid] = true
			continue
		}
		for _, d := range cfg.Hardware.Disks {
			if ds := m.datastores[d.StorageID]; ds != nil && matchesPrefix(ds.Path) {
				affected[uuid] = true
				break
			}
			if d.CustomPath != "" && matchesPrefix(d.CustomPath) {
				affected[uuid] = true
				break
			}
		}
	}
	m.mu.RUnlock()

	killed := 0
	m.runMu.RLock()
	for uuid, rs := range m.running {
		if !affected[uuid] || rs == nil || rs.PID <= 0 {
			continue
		}
		if err := syscall.Kill(rs.PID, syscall.SIGKILL); err == nil {
			killed++
		}
	}
	m.runMu.RUnlock()
	return killed
}

// StartDeleteVMOperation validates VM deletion preconditions and enqueues an async vm_delete operation.
func (m *Manager) StartDeleteVMOperation(vmUUID string, purgeDisks, purgeBackups, force bool, actor string) (*VMOperation, error) {
	m.mu.RLock()
	cfgCheck := m.vms[vmUUID]
	if cfgCheck == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	vmName := cfgCheck.Name
	if vmName == "" {
		vmName = vmUUID
	}
	storageID := cfgCheck.StorageID
	storageBroken, _, _ := m.isVMStorageBrokenLocked(cfgCheck)
	effectiveForce := force || storageBroken
	if !effectiveForce {
		if err := m.checkVMEditAllowedLocked(cfgCheck); err != nil {
			m.mu.RUnlock()
			return nil, err
		}
		if cfgCheck.Options.Protection {
			m.mu.RUnlock()
			return nil, fmt.Errorf("virtual machine %q has Protection enabled; disable Protection in Options before deleting", cfgCheck.Name)
		}
		if cfgCheck.Template && m.TemplateRefCountLocked(vmUUID) > 0 {
			m.mu.RUnlock()
			return nil, fmt.Errorf("%w: template %q is referenced by %d linked clone(s)", ErrTemplateInUse, cfgCheck.Name, m.TemplateRefCountLocked(vmUUID))
		}
	}
	m.mu.RUnlock()

	if !effectiveForce {
		m.runMu.RLock()
		rs := m.running[vmUUID]
		m.runMu.RUnlock()
		if rs != nil && (rs.Status == "running" || rs.Status == "starting" || rs.Status == "paused") {
			return nil, errors.New("stop the virtual machine before deleting it")
		}
	}

	return m.enqueueTrackedOperation("vm_delete", fmt.Sprintf("Delete VM %q", vmName), "delete", storageID, "vm", vmUUID, "", vmUUID, vmName, actor, false, true, func(opID string, _ context.Context) (string, error) {
		if err := m.deleteVMWithProgress(opID, vmUUID, purgeDisks, purgeBackups, force, actor); err != nil {
			return "", err
		}
		return fmt.Sprintf("Deleted VM %q", vmName), nil
	})
}

func (m *Manager) deleteVMWithProgress(opID, vmUUID string, purgeDisks, purgeBackups, force bool, actor string) error {
	m.mu.RLock()
	cfgCheck := m.vms[vmUUID]
	storageBroken, _, _ := m.isVMStorageBrokenLocked(cfgCheck)
	m.mu.RUnlock()
	effectiveForce := force || storageBroken

	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs != nil && (rs.Status == "running" || rs.Status == "starting" || rs.Status == "paused") {
		if !effectiveForce {
			return errors.New("stop the virtual machine before deleting it")
		}
		if rs.PID > 0 {
			_ = syscall.Kill(rs.PID, syscall.SIGKILL)
		}
	}

	if opID != "" {
		m.updateOperation(opID, "Preparing virtual machine removal...", 15, -1, -1, -1, -1, "")
	}

	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("VM %s not found", vmUUID)
	}
	if !effectiveForce {
		if err := m.checkVMEditAllowedExceptOpLocked(cfg, opID); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	if cfg.Options.Protection && !effectiveForce {
		m.mu.Unlock()
		return fmt.Errorf("virtual machine %q has Protection enabled; disable Protection in Options before deleting", cfg.Name)
	}
	if cfg.Template && m.TemplateRefCountLocked(vmUUID) > 0 && !effectiveForce {
		m.mu.Unlock()
		return fmt.Errorf("%w: template %q is referenced by %d linked clone(s)", ErrTemplateInUse, cfg.Name, m.TemplateRefCountLocked(vmUUID))
	}
	prevLock := cfg.Lock
	cfg.Lock = "deleting"
	vmDir, _ := m.resolveVMDirLocked(cfg)
	name := cfg.Name
	legacyID := cfg.VMID
	var preserveMoves [][2]string
	if !purgeDisks && !effectiveForce {
		collectPreserve := func(storageID, volRef, customPath, format, diskUUID string) {
			dp, err := m.resolveDiskHostPathLocked(cfg, VMDisk{
				StorageID:  storageID,
				VolumeRef:  volRef,
				CustomPath: customPath,
			})
			if err != nil || dp == "" {
				return
			}
			if _, serr := os.Stat(dp); serr != nil {
				return
			}
			if vmDir != "" && !strings.HasPrefix(filepath.Clean(dp), filepath.Clean(vmDir)+string(os.PathSeparator)) {
				return
			}
			sid := storageID
			if sid == "" {
				sid = cfg.StorageID
			}
			ds := m.datastores[sid]
			if ds == nil || ds.Path == "" {
				return
			}
			base := filepath.Base(dp)
			if !strings.HasPrefix(base, "disk-") {
				if format == "" {
					format = strings.TrimPrefix(strings.ToLower(filepath.Ext(base)), ".")
				}
				_, base = newUniqueDiskFileName(format)
			}
			dst := filepath.Join(ds.Path, "images", base)
			preserveMoves = append(preserveMoves, [2]string{dp, dst})
		}
		for _, d := range cfg.Hardware.Disks {
			collectPreserve(d.StorageID, d.VolumeRef, d.CustomPath, d.Format, d.DiskUUID)
		}
		for _, u := range cfg.Hardware.UnusedDisks {
			collectPreserve(u.StorageID, u.VolumeRef, u.CustomPath, u.Format, u.DiskUUID)
		}
	}

	var backupStores []VMDatastore
	if purgeBackups {
		for _, ds := range m.datastores {
			if ds != nil && ds.Path != "" && ds.Type != "pbs" {
				backupStores = append(backupStores, *ds)
			}
		}
	}
	m.mu.Unlock()

	restoreDeletingLock := func() {
		m.mu.Lock()
		if cur := m.vms[vmUUID]; cur != nil && cur.Lock == "deleting" {
			cur.Lock = prevLock
		}
		m.mu.Unlock()
	}

	var backupsToDelete []VMBackupRecord
	if purgeBackups {
		for _, ds := range backupStores {
			for _, b := range m.scanBackupDirLocked(filepath.Join(ds.Path, "backups"), ds, vmUUID) {
				if !b.Protected {
					backupsToDelete = append(backupsToDelete, b)
				}
			}
		}
	}

	for _, mv := range preserveMoves {
		if err := os.MkdirAll(filepath.Dir(mv[1]), 0o750); err != nil {
			restoreDeletingLock()
			return fmt.Errorf("prepare preserved disk directory %s: %w", filepath.Dir(mv[1]), err)
		}
		_ = storage.EnsureNOCOWDir(filepath.Dir(mv[1]))
		if err := os.Rename(mv[0], mv[1]); err != nil {
			out, cerr := exec.Command("cp", "--reflink=auto", "-f", mv[0], mv[1]).CombinedOutput()
			if cerr != nil {
				restoreDeletingLock()
				return fmt.Errorf("preserve disk %s -> %s: %w (%s)", mv[0], mv[1], cerr, strings.TrimSpace(string(out)))
			}
			_ = os.Remove(mv[0])
		}
	}

	if opID != "" {
		m.updateOperation(opID, "Deleting virtual machine files", 45, -1, -1, -1, -1, "")
	}
	if vmDir != "" {
		if exec.Command("btrfs", "subvolume", "delete", vmDir).Run() != nil {
			_ = os.RemoveAll(vmDir)
		}
	}
	if opID != "" && len(backupsToDelete) > 0 {
		m.updateOperation(opID, "Purging backup archives", 80, -1, -1, -1, -1, "")
	}
	for _, b := range backupsToDelete {
		_ = m.DeleteVMBackup(b.FilePath, actor)
	}

	if opID != "" {
		m.updateOperation(opID, "Removing virtual machine configuration", 95, -1, -1, -1, -1, "")
	}
	var poolsCopy map[string]*VMPool
	poolsChanged := false
	m.mu.Lock()
	if cur := m.vms[vmUUID]; cur != nil && cur.PoolID != "" && m.pools != nil {
		if p := m.pools[cur.PoolID]; p != nil {
			p.VMUUIDs = removeString(p.VMUUIDs, vmUUID)
			poolsCopy = clonePoolsMap(m.pools)
			poolsChanged = true
		}
	}
	delete(m.vms, vmUUID)
	delete(m.secrets.CloudInitPasswords, vmUUID)
	vmsCopy := cloneVMsMap(m.vms)
	secCopy := m.secrets

	jobsChanged := false
	for _, job := range m.backupJobs {
		if job == nil {
			continue
		}
		keptUUIDs := make([]string, 0, len(job.VMUUIDs))
		for _, u := range job.VMUUIDs {
			if u == vmUUID {
				jobsChanged = true
				continue
			}
			keptUUIDs = append(keptUUIDs, u)
		}
		job.VMUUIDs = keptUUIDs
		if legacyID > 0 && len(job.VMIDs) > 0 {
			keptIDs := make([]int, 0, len(job.VMIDs))
			for _, id := range job.VMIDs {
				if id == legacyID {
					jobsChanged = true
					continue
				}
				keptIDs = append(keptIDs, id)
			}
			job.VMIDs = keptIDs
		}
	}
	var jobsCopy map[string]*VMBackupScheduleJob
	if jobsChanged {
		jobsCopy = make(map[string]*VMBackupScheduleJob, len(m.backupJobs))
		for k, v := range m.backupJobs {
			if v != nil {
				cp := *v
				cp.VMUUIDs = append([]string(nil), v.VMUUIDs...)
				cp.VMIDs = append([]int(nil), v.VMIDs...)
				jobsCopy[k] = &cp
			}
		}
	}
	m.mu.Unlock()

	if poolsChanged {
		_ = m.store.SavePools(poolsCopy)
	}
	_ = m.store.SaveVMs(vmsCopy)
	_ = m.store.SaveSecrets(secCopy)
	if jobsChanged {
		_ = m.store.SaveBackupJobs(jobsCopy)
	}
	m.metricsMu.Lock()
	if m.metrics != nil {
		delete(m.metrics, vmUUID)
	}
	m.metricsMu.Unlock()
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Deleted virtual machine %q (purge_disks=%v, purge_backups=%v).", name, purgeDisks, purgeBackups))
	go m.publishTaskEvent("vms.changed", map[string]any{"reason": "vm_deleted", "vm_uuid": vmUUID})
	return nil
}

// StartVM validates ReservedHostMemory, claims VFIO/USB devices, sets up taps/swtpm/virtiofsd, and launches QEMU.
func (m *Manager) StartVM(ctx context.Context, vmUUID, actor string) error {
	return m.startVMInternal(ctx, vmUUID, "", actor, false)
}

func (m *Manager) startVMInternal(ctx context.Context, vmUUID, incomingURI, actor string, allowLocked bool) error {
	m.runMu.Lock()
	if existing := m.running[vmUUID]; existing != nil && existing.Status != "stopped" {
		m.runMu.Unlock()
		return fmt.Errorf("VM is already %s", existing.Status)
	}
	m.runMu.Unlock()

	m.mu.RLock()
	cfgRaw, ok := m.vms[vmUUID]
	if !ok {
		m.mu.RUnlock()
		return fmt.Errorf("VM %s not found", vmUUID)
	}
	if !allowLocked {
		if err := m.checkVMEditAllowedLocked(cfgRaw); err != nil {
			m.mu.RUnlock()
			return err
		}
	}
	if cfgRaw.Template {
		m.mu.RUnlock()
		return fmt.Errorf("cannot start VM %q because it is a read-only Template; clone it first", cfgRaw.Name)
	}
	if broken, _, reason := m.isVMStorageBrokenLocked(cfgRaw); broken {
		m.mu.RUnlock()
		return fmt.Errorf("cannot start VM %q: %s", cfgRaw.Name, reason)
	}
	cfg := cloneVMConfig(cfgRaw)
	reservedMB := m.settings.ReservedHostMemoryMB
	if m.settings.DefaultBootSplash != "" {
		cfg.Options.BootSplash = m.settings.DefaultBootSplash
	}
	if m.settings.DefaultBootSplashTimeoutMs >= 0 {
		cfg.Options.BootSplashTimeoutMs = m.settings.DefaultBootSplashTimeoutMs
	}
	vmDir, err := m.resolveVMDirLocked(cfg)
	if err != nil {
		m.mu.RUnlock()
		return err
	}
	diskPaths := make(map[string]string, len(cfg.Hardware.Disks))
	for _, d := range cfg.Hardware.Disks {
		dp, derr := m.resolveDiskHostPathLocked(cfg, d)
		if derr != nil {
			m.mu.RUnlock()
			return derr
		}
		diskPaths[d.ID] = dp
	}
	isoPaths := make(map[string]string, len(cfg.Hardware.CDROMs))
	var missingISOWarnings []string
	for i := range cfg.Hardware.CDROMs {
		cd := &cfg.Hardware.CDROMs[i]
		if cd.ISOPath == "" {
			continue
		}
		if resolvedISO, rerr := m.resolveCDROMHostPathLocked(*cd); rerr == nil && resolvedISO != "" {
			if st, serr := os.Stat(resolvedISO); serr == nil && !st.IsDir() {
				isoPaths[cd.Slot] = resolvedISO
			} else {
				missingISOWarnings = append(missingISOWarnings, fmt.Sprintf("CD-ROM %s ISO %q is missing on storage; starting %q with empty optical drive.", cd.Slot, cd.ISOPath, cfg.Name))
				cd.StorageID = ""
				cd.ISOPath = ""
			}
		} else if rerr != nil {
			missingISOWarnings = append(missingISOWarnings, fmt.Sprintf("CD-ROM %s ISO %q cannot be resolved (%v); starting %q with empty optical drive.", cd.Slot, cd.ISOPath, rerr, cfg.Name))
			cd.StorageID = ""
			cd.ISOPath = ""
		}
	}
	m.mu.RUnlock()

	if len(missingISOWarnings) > 0 {
		m.mu.Lock()
		if cur := m.vms[vmUUID]; cur != nil {
			cur.Hardware.CDROMs = append([]VMCDROM(nil), cfg.Hardware.CDROMs...)
			cur.Generation++
			cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			vmsCopy := cloneVMsMap(m.vms)
			curCopy := cloneVMConfig(cur)
			m.mu.Unlock()
			_ = m.store.SaveVMs(vmsCopy)
			_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
		} else {
			m.mu.Unlock()
		}
		for _, wmsg := range missingISOWarnings {
			m.appendLog("Warning", actor, vmUUID, wmsg)
		}
	}

	forceBuffered := make(map[string]bool)
	for _, d := range cfg.Hardware.Disks {
		cacheMode := strings.ToLower(strings.TrimSpace(d.Cache))
		if cacheMode == "" || cacheMode == "none" || cacheMode == "directsync" {
			if dp := diskPaths[d.ID]; dp != "" && !probeODirectSupport(dp) {
				forceBuffered[d.ID] = true
			}
		}
	}

	if cfg.Template {
		return errors.New("cannot start a VM template; clone it first")
	}

	// 1. Check Reserved Host Memory guard
	if err := CheckReservedHostMemory(cfg.Name, cfg.Hardware.MemoryMB, reservedMB, ""); err != nil {
		return err
	}

	// 2. Claim VFIO/USB devices exclusively against Docker & other VMs
	claims := buildVMHardwareClaims(cfg, "/sys")
	if len(claims) > 0 {
		if err := m.claims.Acquire(claims); err != nil {
			return err
		}
	}
	rollbackClaims := true
	defer func() {
		if rollbackClaims {
			_ = m.claims.ReleaseOwner("vm:" + vmUUID)
		}
	}()

	for _, pci := range cfg.Hardware.PCIDevices {
		if err := bindVFIOForDevice("/sys", pci.BDF); err != nil {
			return err
		}
	}

	runDir := m.vmRunDir(vmUUID)
	_ = os.MkdirAll(runDir, 0o755)

	var helperPIDs []int
	var createdTaps []string
	cleanupHelpers := func() {
		for _, pid := range helperPIDs {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		for i := range createdTaps {
			TeardownTap(vmUUID, i)
		}
	}

	// 3. Setup tap interfaces & VLANs
	tapMap := make(map[string]string, len(cfg.Hardware.Networks))
	for idx, nic := range cfg.Hardware.Networks {
		br := m.ResolveBridge(nic.Bridge)
		tap, terr := SetupTap(vmUUID, idx, br, nic)
		if terr != nil {
			cleanupHelpers()
			return terr
		}
		tapMap[nic.ID] = tap
		createdTaps = append(createdTaps, tap)
	}

	// 4. Ensure VM firewall rules for this VM's tap interfaces
	m.applyVMFirewall(cfg)

	// 5. Start swtpm if TPM 2.0 is configured (staged in /run/puqnas/vm/<uuid>/tpm so datastore moves work online)
	var tpmSock string
	if cfg.Hardware.TPM != nil {
		persistTPMDir := filepath.Join(vmDir, "tpm")
		_ = os.MkdirAll(persistTPMDir, 0o755)
		runTPMDir := filepath.Join(runDir, "tpm")
		_ = os.RemoveAll(runTPMDir)
		_ = os.MkdirAll(runTPMDir, 0o755)
		_ = syncDirAtomicNoLock(persistTPMDir, runTPMDir)
		tpmSock = filepath.Join(runDir, "swtpm.sock")
		_ = os.Remove(tpmSock)
		if _, permErr := os.Stat(filepath.Join(runTPMDir, "tpm2-00.permall")); os.IsNotExist(permErr) {
			if out, serr := exec.Command("swtpm_setup", "--tpm2", "--tpmstate", runTPMDir, "--create-ek-cert", "--create-platform-cert").CombinedOutput(); serr != nil {
				cleanupHelpers()
				return fmt.Errorf("initialize TPM state: %w (%s)", serr, strings.TrimSpace(string(out)))
			}
			_ = syncDirAtomicNoLock(runTPMDir, persistTPMDir)
		}
		swCmd := exec.Command("swtpm", "socket", "--tpm2", "--tpmstate", "dir="+runTPMDir, "--ctrl", "type=unixio,path="+tpmSock)
		swCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := swCmd.Start(); err != nil {
			cleanupHelpers()
			return fmt.Errorf("start swtpm: %w", err)
		}
		helperPIDs = append(helperPIDs, swCmd.Process.Pid)
		go func() { _ = swCmd.Wait() }()
		for i := 0; i < 30; i++ {
			if _, serr := os.Stat(tpmSock); serr == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// 6. Start virtiofsd helpers
	vfsSocks := make(map[string]string, len(cfg.Hardware.VirtioFS))
	for idx, vfs := range cfg.Hardware.VirtioFS {
		cleanHost, verr := ValidateVMFolderPath(vfs.HostPath)
		if verr != nil {
			cleanupHelpers()
			return fmt.Errorf("virtiofs %s: %w", vfs.ID, verr)
		}
		sock := filepath.Join(runDir, fmt.Sprintf("vfs-%d.sock", idx))
		_ = os.Remove(sock)
		vCmd := exec.Command("/usr/libexec/virtiofsd", "--socket-path="+sock, "--shared-dir="+cleanHost, "--sandbox=none")
		vCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := vCmd.Start(); err != nil {
			cleanupHelpers()
			return fmt.Errorf("start virtiofsd: %w", err)
		}
		helperPIDs = append(helperPIDs, vCmd.Process.Pid)
		vfsSocks[vfs.ID] = sock
		go func() { _ = vCmd.Wait() }()
	}

	// 7. Regenerate Cloud-Init ISO if enabled
	var cloudInitISO string
	if cfg.Hardware.CloudInit != nil && cfg.Hardware.CloudInit.Enabled {
		ciPath, ciErr := m.EnsureCloudInitISO(cfg, vmDir)
		if ciErr != nil {
			cleanupHelpers()
			return fmt.Errorf("cloud-init ISO: %w", ciErr)
		}
		cloudInitISO = ciPath
	}

	// 8. Build QEMU command and launch detached
	serialSocks := make(map[int]string, len(cfg.Hardware.SerialPorts))
	for _, port := range cfg.Hardware.SerialPorts {
		serialSocks[port] = filepath.Join(runDir, fmt.Sprintf("serial%d.sock", port))
		_ = os.Remove(serialSocks[port])
	}
	qmpSock := filepath.Join(runDir, "qmp.sock")
	qgaSock := filepath.Join(runDir, "qga.sock")
	vncSock := filepath.Join(runDir, "vnc.sock")
	_ = os.Remove(qmpSock)
	_ = os.Remove(qgaSock)
	_ = os.Remove(vncSock)

	_, kvmErr := os.Stat("/dev/kvm")
	_, vhostErr := os.Stat("/dev/vhost-net")

	efiVarsPath := filepath.Join(vmDir, "efivars.fd")
	if strings.EqualFold(cfg.Hardware.BIOS, "ovmf") || cfg.Hardware.EFIDisk != nil {
		secboot := cfg.Hardware.EFIDisk != nil && cfg.Hardware.EFIDisk.PreEnrolledKeys
		_ = ensureEFIVarsFile(vmDir, secboot)
		runEFIVars := filepath.Join(runDir, "efivars.fd")
		if copyFileAtomic(efiVarsPath, runEFIVars) == nil {
			efiVarsPath = runEFIVars
		}
	}

	resolved := ResolvedVMPaths{
		VMDir:              vmDir,
		DiskPaths:          diskPaths,
		ForceBufferedDisks: forceBuffered,
		ISOPaths:           isoPaths,
		CloudInit:          cloudInitISO,
		EFIVarsPath:        efiVarsPath,
		QMPSock:       qmpSock,
		QGASock:       qgaSock,
		VNCSock:       vncSock,
		SerialSocks:   serialSocks,
		TPMSock:       tpmSock,
		VirtioFSSocks: vfsSocks,
		TapNames:      tapMap,
		KVMAvailable:  kvmErr == nil,
		VhostNetAvail: vhostErr == nil,
		IncomingURI:   incomingURI,
	}

	args := BuildQEMUArgs(cfg, resolved)
	logFile, _ := os.OpenFile(filepath.Join(runDir, "qemu.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	cmd := exec.Command("qemu-system-x86_64", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		cleanupHelpers()
		return fmt.Errorf("start qemu-system-x86_64: %w", err)
	}
	if logFile != nil {
		_ = logFile.Close()
	}

	// Best-effort CPU affinity & cgroup2 CPU weight/quota limits
	if pin := strings.TrimSpace(cfg.Hardware.CPUPinning); pin != "" {
		_ = exec.Command("taskset", "-apc", pin, strconv.Itoa(cmd.Process.Pid)).Run()
	}
	if cfg.Hardware.CPUUnits > 0 || cfg.Hardware.CPULimit > 0 {
		applyVMCgroupCPULimits(vmUUID, cmd.Process.Pid, cfg.Hardware.CPUUnits, cfg.Hardware.CPULimit)
	}

	// Wait briefly for QMP socket
	var qmp *QMPClient
	for i := 0; i < 60; i++ {
		if _, serr := os.Stat(qmpSock); serr == nil {
			if qmp, err = DialQMP(ctx, qmpSock); err == nil {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if qmp == nil {
		_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
		cleanupHelpers()
		logTail, _ := os.ReadFile(filepath.Join(runDir, "qemu.log"))
		tail := strings.TrimSpace(string(logTail))
		if tail != "" {
			m.writeVMLogFile(fmt.Sprintf("qemu-vm-%s.log", shortVMUUID(vmUUID)), fmt.Sprintf("%s [ERROR] QEMU exit: %s\n", time.Now().UTC().Format(time.RFC3339), tail))
		}
		return fmt.Errorf("QEMU failed to initialize QMP: %s", tail)
	}

	if incomingURI != "" {
		migCompleted := false
		for i := 0; i < 300; i++ {
			if migRaw, merr := qmp.Execute(ctx, "query-migrate", nil); merr == nil {
				migStr := string(migRaw)
				if strings.Contains(migStr, `"failed"`) || strings.Contains(migStr, `"cancelled"`) {
					cleanupHelpers()
					_ = cmd.Process.Kill()
					return fmt.Errorf("incoming RAM state migration failed: %s", migStr)
				}
				if strings.Contains(migStr, `"completed"`) {
					migCompleted = true
					break
				}
			}
			st, qerr := qmp.QueryStatus(ctx)
			if qerr == nil && st != "inmigrate" && st != "prelaunch" {
				migCompleted = true
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !migCompleted {
			cleanupHelpers()
			_ = cmd.Process.Kill()
			return errors.New("timed out waiting for incoming RAM state migration to complete")
		}
		if st, qerr := qmp.QueryStatus(ctx); qerr == nil && (st == "paused" || st == "prelaunch") {
			_, _ = qmp.Execute(ctx, "cont", nil)
		}
	}

	rollbackClaims = false
	rs := &vmRuntimeState{
		VMUUID:                     vmUUID,
		VMID:                       cfg.VMID,
		PID:                        cmd.Process.Pid,
		Status:                     "running",
		StartedAt:                  time.Now().UTC(),
		QMP:                        qmp,
		HelperPIDs:                 helperPIDs,
		TapNames:                   createdTaps,
		StartedBootSplash:          cfg.Options.BootSplash,
		StartedBootSplashTimeoutMs: cfg.Options.BootSplashTimeoutMs,
		DiskStats:                  map[string]VMDiskRate{},
		NICStats:                   map[string]VMNICRate{},
	}
	m.saveRunState(rs)

	m.runMu.Lock()
	m.running[vmUUID] = rs
	m.runMu.Unlock()

	m.markLastRunning(vmUUID, true)
	go func() {
		_ = cmd.Wait()
	}()
	go m.watchQMPEvents(vmUUID, qmp)

	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Started virtual machine %q (PID %d).", cfg.Name, cmd.Process.Pid))
	return nil
}

func (m *Manager) markLastRunning(vmUUID string, running bool) {
	m.mu.Lock()
	if v, ok := m.vms[vmUUID]; ok && v.Options.LastRunning != running {
		v.Options.LastRunning = running
		vmsCopy := cloneVMsMap(m.vms)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		return
	}
	m.mu.Unlock()
}

func (m *Manager) watchQMPEvents(vmUUID string, qmp *QMPClient) {
	for {
		select {
		case evt := <-qmp.Events():
			switch evt.Event {
			case "STOP":
				m.runMu.Lock()
				if rs := m.running[vmUUID]; rs != nil {
					rs.Status = "paused"
				}
				m.runMu.Unlock()
			case "RESUME":
				m.runMu.Lock()
				if rs := m.running[vmUUID]; rs != nil {
					rs.Status = "running"
				}
				m.runMu.Unlock()
			case "SHUTDOWN":
				m.runMu.Lock()
				if rs := m.running[vmUUID]; rs != nil {
					rs.Status = "shutting_down"
				}
				m.runMu.Unlock()
			}
		case <-qmp.Closed():
			m.runMu.Lock()
			rs := m.running[vmUUID]
			var taps []string
			var helpers []int
			if rs != nil {
				taps = rs.TapNames
				helpers = rs.HelperPIDs
				delete(m.running, vmUUID)
			}
			m.runMu.Unlock()
			for _, pid := range helpers {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
			if len(helpers) > 0 {
				time.Sleep(150 * time.Millisecond)
			}
			for _, pid := range helpers {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			m.cleanupDetachedVM(vmUUID, taps)
			return
		}
	}
}

func (m *Manager) cleanupDetachedVM(vmUUID string, taps []string) {
	m.syncRuntimeFirmwareState(vmUUID)
	m.flushVMMetrics(vmUUID)
	for i := range taps {
		TeardownTap(vmUUID, i)
	}
	if len(taps) == 0 {
		for i := 0; i < 8; i++ {
			if _, err := os.Stat(filepath.Join("/sys/class/net", TapName(vmUUID, i))); err == nil {
				TeardownTap(vmUUID, i)
			}
		}
	}
	_ = m.claims.ReleaseOwner("vm:" + vmUUID)
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	m.mu.RUnlock()
	if cfg != nil {
		for _, pci := range cfg.Hardware.PCIDevices {
			releaseVFIOForDevice("/sys", pci.BDF)
		}
		m.removeVMFirewall(vmUUID)
	}
	m.removeRunState(vmUUID)
}

// ShutdownVM sends a graceful shutdown (QGA guest-shutdown -> QMP system_powerdown) with timeout fallback.
func (m *Manager) ShutdownVM(ctx context.Context, vmUUID string, force bool, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	return m.shutdownVMInternal(ctx, vmUUID, force, actor)
}

func (m *Manager) shutdownVMInternal(ctx context.Context, vmUUID string, force bool, actor string) error {
	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs == nil {
		return nil
	}
	m.mu.RLock()
	vmName := vmUUID
	if cfg := m.vms[vmUUID]; cfg != nil && cfg.Name != "" {
		vmName = cfg.Name
	}
	m.mu.RUnlock()

	if force {
		if rs.QMP != nil {
			_, _ = rs.QMP.Execute(ctx, "quit", nil)
		}
		_ = syscall.Kill(rs.PID, syscall.SIGKILL)
		m.markLastRunning(vmUUID, false)
		m.appendLog("Warning", actor, vmUUID, fmt.Sprintf("Force powered off virtual machine %q.", vmName))
		return nil
	}

	m.runMu.Lock()
	rs.Status = "shutting_down"
	m.runMu.Unlock()

	qgaSock := filepath.Join(m.vmRunDir(vmUUID), "qga.sock")
	if QGAShutdown(ctx, qgaSock, "powerdown") != nil && rs.QMP != nil {
		if _, err := rs.QMP.Execute(ctx, "system_powerdown", nil); err != nil {
			return err
		}
	}
	m.markLastRunning(vmUUID, false)
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Sent ACPI shutdown to virtual machine %q.", vmName))
	return nil
}

// RebootVM sends QMP system_reset or QGA reboot, or performs a full QEMU restart when Global Boot Splash changed.
func (m *Manager) RebootVM(ctx context.Context, vmUUID, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs == nil || rs.QMP == nil {
		return errors.New("VM is not running")
	}

	m.mu.RLock()
	wantSplash := m.settings.DefaultBootSplash
	wantTimeout := m.settings.DefaultBootSplashTimeoutMs
	vmName := vmUUID
	if cfg := m.vms[vmUUID]; cfg != nil && cfg.Name != "" {
		vmName = cfg.Name
	}
	m.mu.RUnlock()

	if (wantSplash != "" && wantSplash != rs.StartedBootSplash) || (wantTimeout >= 0 && wantTimeout != rs.StartedBootSplashTimeoutMs) {
		_ = m.ShutdownVM(ctx, vmUUID, false, actor)
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			m.runMu.RLock()
			still := m.running[vmUUID] != nil
			m.runMu.RUnlock()
			if !still {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		m.runMu.RLock()
		still := m.running[vmUUID] != nil
		m.runMu.RUnlock()
		if still {
			_ = m.ShutdownVM(ctx, vmUUID, true, actor)
			time.Sleep(300 * time.Millisecond)
		}
		return m.StartVM(ctx, vmUUID, actor)
	}

	qgaSock := filepath.Join(m.vmRunDir(vmUUID), "qga.sock")
	if QGAShutdown(ctx, qgaSock, "reboot") != nil {
		if _, err := rs.QMP.Execute(ctx, "system_reset", nil); err != nil {
			return err
		}
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Restarted virtual machine %q.", vmName))
	return nil
}

// PauseVM pauses vCPU execution (Suspend/Pause).
func (m *Manager) PauseVM(ctx context.Context, vmUUID, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs == nil || rs.QMP == nil {
		return errors.New("VM is not running")
	}
	if _, err := rs.QMP.Execute(ctx, "stop", nil); err != nil {
		return err
	}
	m.mu.RLock()
	vmName := vmUUID
	if cfg := m.vms[vmUUID]; cfg != nil && cfg.Name != "" {
		vmName = cfg.Name
	}
	m.mu.RUnlock()
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Paused virtual machine %q.", vmName))
	return nil
}

// ResumeVM resumes a paused VM.
func (m *Manager) ResumeVM(ctx context.Context, vmUUID, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs == nil || rs.QMP == nil {
		return errors.New("VM is not running")
	}
	if _, err := rs.QMP.Execute(ctx, "cont", nil); err != nil {
		return err
	}
	m.mu.RLock()
	vmName := vmUUID
	qgaEnabled := false
	if cfg := m.vms[vmUUID]; cfg != nil {
		if cfg.Name != "" {
			vmName = cfg.Name
		}
		qgaEnabled = cfg.Options.GuestAgent.Enabled
	}
	m.mu.RUnlock()
	if qgaEnabled {
		go func() {
			_ = QGASetTime(context.Background(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"))
		}()
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Resumed virtual machine %q.", vmName))
	return nil
}

// ShutdownAllForHostPower gracefully shuts down all running VMs before host reboot/poweroff,
// preserving LastRunning = true so Autostart: "last_state" restores them on next boot.
func (m *Manager) ShutdownAllForHostPower(ctx context.Context) {
	m.runMu.RLock()
	var ids []string
	for id := range m.running {
		ids = append(ids, id)
	}
	m.runMu.RUnlock()
	defer func() {
		for _, id := range ids {
			m.syncRuntimeFirmwareState(id)
		}
		m.flushAllDirtyVMMetrics()
		if vs, ok := m.store.(*VaultMetadataStore); ok {
			_ = vs.Flush()
		}
	}()
	if len(ids) == 0 {
		return
	}
	for _, id := range ids {
		m.runMu.Lock()
		rs := m.running[id]
		if rs != nil {
			rs.Status = "shutting_down"
			qgaSock := filepath.Join(m.vmRunDir(id), "qga.sock")
			if QGAShutdown(ctx, qgaSock, "powerdown") != nil && rs.QMP != nil {
				_, _ = rs.QMP.Execute(ctx, "system_powerdown", nil)
			}
		}
		m.runMu.Unlock()
	}
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		m.runMu.RLock()
		left := len(m.running)
		m.runMu.RUnlock()
		if left == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	m.runMu.RLock()
	for id, rs := range m.running {
		if rs.QMP != nil {
			_, _ = rs.QMP.Execute(ctx, "quit", nil)
		}
		_ = syscall.Kill(rs.PID, syscall.SIGKILL)
		_ = id
	}
	m.runMu.RUnlock()
}

// PowerPreflight reports running VMs and active VM jobs for host reboot/shutdown safety.
func (m *Manager) PowerPreflight() storage.PowerPreflight {
	res := storage.PowerPreflight{
		CanPowerAction: true,
		CriticalTasks:  []storage.PowerBlockerTask{},
		WarningTasks:   []storage.PowerBlockerTask{},
	}
	m.runMu.RLock()
	runningCount := len(m.running)
	m.runMu.RUnlock()
	if runningCount > 0 {
		res.WarningTasks = append(res.WarningTasks, storage.PowerBlockerTask{
			Scope:     "vm",
			Target:    "virtual_machines",
			Operation: "running",
			Label:     fmt.Sprintf("%d virtual machine(s) running (will receive graceful ACPI shutdown)", runningCount),
			Severity:  "warning",
		})
	}
	m.mu.RLock()
	for _, v := range m.vms {
		if v.Lock != "" {
			res.CanPowerAction = false
			res.CriticalTasks = append(res.CriticalTasks, storage.PowerBlockerTask{
				Scope:     "vm",
				Target:    v.Name,
				Operation: v.Lock,
				Label:     fmt.Sprintf("VM %q: %s in progress", v.Name, v.Lock),
				Severity:  "critical",
			})
		}
	}
	m.mu.RUnlock()
	return res
}

func (m *Manager) telemetryLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var prevHostTotal, prevHostIdle uint64
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			if pct, tot, idle, ok := sampleHostCPUPercent(prevHostTotal, prevHostIdle); ok {
				prevHostTotal = tot
				prevHostIdle = idle
				m.runMu.Lock()
				m.hostCPUPercent = pct
				m.runMu.Unlock()
			}
			m.sampleRunningVMs(ctx)
			if ticks%5 == 0 {
				m.reconcileRunningVMTaps()
			}
			if ticks%15 == 0 {
				m.runMu.RLock()
				runningIDs := make([]string, 0, len(m.running))
				for id := range m.running {
					runningIDs = append(runningIDs, id)
				}
				m.runMu.RUnlock()
				for _, id := range runningIDs {
					m.syncRuntimeFirmwareState(id)
				}
			}
		}
	}
}

func copyFileAtomic(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil || info.IsDir() {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s is a directory", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-fw-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

func syncDirAtomicNoLock(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == ".lock" || strings.HasPrefix(name, ".tmp-fw-") {
			continue
		}
		srcPath := filepath.Join(srcDir, name)
		dstPath := filepath.Join(dstDir, name)
		if e.IsDir() {
			if err := syncDirAtomicNoLock(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if err := copyFileAtomic(srcPath, dstPath); err != nil {
			return err
		}
	}
	return nil
}

// syncRuntimeFirmwareState atomically persists runtime-staged efivars.fd and TPM state
// back into the VM's datastore folder so live config migrations, snapshots, and backups stay consistent.
func (m *Manager) syncRuntimeFirmwareState(vmUUID string) {
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	var vmDir string
	if cfg != nil {
		vmDir, _ = m.resolveVMDirLocked(cfg)
	}
	m.mu.RUnlock()
	if cfg == nil || vmDir == "" {
		return
	}
	runDir := m.vmRunDir(vmUUID)
	if strings.EqualFold(cfg.Hardware.BIOS, "ovmf") || cfg.Hardware.EFIDisk != nil {
		runEFIVars := filepath.Join(runDir, "efivars.fd")
		if fi, err := os.Stat(runEFIVars); err == nil && fi.Size() > 0 {
			if cerr := copyFileAtomic(runEFIVars, filepath.Join(vmDir, "efivars.fd")); cerr != nil {
				m.logOperationLine(vmUUID, "SYSTEM", "WARN", fmt.Sprintf("failed to sync efivars.fd: %v", cerr))
			}
		}
	}
	if cfg.Hardware.TPM != nil {
		runTPMDir := filepath.Join(runDir, "tpm")
		if fi, err := os.Stat(runTPMDir); err == nil && fi.IsDir() {
			if serr := syncDirAtomicNoLock(runTPMDir, filepath.Join(vmDir, "tpm")); serr != nil {
				m.logOperationLine(vmUUID, "SYSTEM", "WARN", fmt.Sprintf("failed to sync TPM state: %v", serr))
			}
		}
	}
}

func (m *Manager) sampleRunningVMs(ctx context.Context) {
	m.runMu.RLock()
	var active []*vmRuntimeState
	for _, rs := range m.running {
		active = append(active, rs)
	}
	m.runMu.RUnlock()

	now := time.Now()
	for _, rs := range active {
		jiffies, rssBytes := readProcStatAndRSS(rs.PID)
		var cpuPct float64
		if !rs.prevSampleAt.IsZero() && jiffies >= rs.prevCPUJiffies {
			dt := now.Sub(rs.prevSampleAt).Seconds()
			if dt > 0 {
				vcpus := 1
				m.mu.RLock()
				if cfg := m.vms[rs.VMUUID]; cfg != nil {
					vcpus = max(1, cfg.Hardware.Sockets*cfg.Hardware.Cores)
				}
				m.mu.RUnlock()
				// Linux USER_HZ is 100; normalize to 0..100% of allocated vCPUs.
				cpuPct = ((float64(jiffies-rs.prevCPUJiffies) / 100.0) / dt * 100.0) / float64(vcpus)
				if cpuPct > 100 {
					cpuPct = 100
				}
			}
		}

		// Sample NIC stats from sysfs tap devices
		nicStats := make(map[string]VMNICRate, len(rs.TapNames))
		newNICBytes := make(map[string][2]uint64, len(rs.TapNames))
		for i, tap := range rs.TapNames {
			nicID := fmt.Sprintf("net%d", i)
			rx, tx := readTapBytes(tap)
			newNICBytes[tap] = [2]uint64{rx, tx}
			var rxRate, txRate uint64
			if prev, ok := rs.prevNICBytes[tap]; ok && !rs.prevSampleAt.IsZero() {
				dt := now.Sub(rs.prevSampleAt).Seconds()
				if dt > 0 {
					if rx >= prev[0] {
						rxRate = uint64(float64(rx-prev[0]) / dt)
					}
					if tx >= prev[1] {
						txRate = uint64(float64(tx-prev[1]) / dt)
					}
				}
			}
			nicStats[nicID] = VMNICRate{
				ID:            nicID,
				TapName:       tap,
				Connected:     true,
				RxBytesPerSec: rxRate,
				TxBytesPerSec: txRate,
			}
		}

		// Sample QMP blockstats & QGA IPs
		diskStats := make(map[string]VMDiskRate)
		newDiskBytes := make(map[string][2]uint64)
		newDiskOps := make(map[string][2]uint64)
		var totalDiskReadBps, totalDiskWriteBps, totalDiskReadIOPS, totalDiskWriteIOPS uint64
		if rs.QMP != nil {
			if bstats, err := rs.QMP.QueryBlockStats(ctx); err == nil {
				for _, bs := range bstats {
					id := strings.TrimPrefix(bs.Device, "drive-")
					if id == bs.Device || id == "cloudinit" {
						continue
					}
					newDiskBytes[id] = [2]uint64{bs.Stats.RdBytes, bs.Stats.WrBytes}
					newDiskOps[id] = [2]uint64{bs.Stats.RdOperations, bs.Stats.WrOperations}
					var rRate, wRate, rIOPS, wIOPS uint64
					if !rs.prevSampleAt.IsZero() {
						dt := now.Sub(rs.prevSampleAt).Seconds()
						if dt > 0 {
							if prev, ok := rs.prevDiskBytes[id]; ok {
								if bs.Stats.RdBytes >= prev[0] {
									rRate = uint64(float64(bs.Stats.RdBytes-prev[0]) / dt)
								}
								if bs.Stats.WrBytes >= prev[1] {
									wRate = uint64(float64(bs.Stats.WrBytes-prev[1]) / dt)
								}
							}
							if prevOps, ok := rs.prevDiskOps[id]; ok {
								if bs.Stats.RdOperations >= prevOps[0] {
									rIOPS = uint64(float64(bs.Stats.RdOperations-prevOps[0]) / dt)
								}
								if bs.Stats.WrOperations >= prevOps[1] {
									wIOPS = uint64(float64(bs.Stats.WrOperations-prevOps[1]) / dt)
								}
							}
						}
					}
					totalDiskReadBps += rRate
					totalDiskWriteBps += wRate
					totalDiskReadIOPS += rIOPS
					totalDiskWriteIOPS += wIOPS
					diskStats[id] = VMDiskRate{
						ID:            id,
						ReadBytesSec:  rRate,
						WriteBytesSec: wRate,
						ReadIOPS:      rIOPS,
						WriteIOPS:     wIOPS,
					}
				}
			}
		}

		var totalNetRx, totalNetTx uint64
		for _, ns := range nicStats {
			totalNetRx += ns.RxBytesPerSec
			totalNetTx += ns.TxBytesPerSec
		}

		qgaSock := filepath.Join(m.vmRunDir(rs.VMUUID), "qga.sock")
		var ips []string
		qgaState := "not_running"
		if ipsVal, err := QGAGetIPs(ctx, qgaSock); err == nil {
			ips = ipsVal
			qgaState = "running"
		}
		if len(ips) == 0 {
			m.mu.RLock()
			cfg := m.vms[rs.VMUUID]
			var macs []string
			if cfg != nil {
				for _, nic := range cfg.Hardware.Networks {
					if nic.MAC != "" {
						macs = append(macs, strings.ToLower(nic.MAC))
					}
				}
			}
			m.mu.RUnlock()
			if len(macs) > 0 {
				ips = lookupARPIPsForMACs(macs)
			}
		}

		var memLimit uint64
		m.mu.RLock()
		if cfg := m.vms[rs.VMUUID]; cfg != nil {
			memLimit = uint64(cfg.Hardware.MemoryMB) * 1024 * 1024
		}
		m.mu.RUnlock()

		m.runMu.Lock()
		rs.prevCPUJiffies = jiffies
		rs.prevSampleAt = now
		rs.prevNICBytes = newNICBytes
		rs.prevDiskBytes = newDiskBytes
		rs.prevDiskOps = newDiskOps
		rs.HostCPUPercent = cpuPct
		rs.HostMemBytes = rssBytes
		rs.NICStats = nicStats
		rs.DiskStats = diskStats
		rs.GuestIPs = ips
		rs.GuestAgentState = qgaState
		m.runMu.Unlock()

		m.recordVMMetricSample(rs.VMUUID, now, cpuPct, rssBytes, memLimit, totalNetRx, totalNetTx, totalDiskReadBps, totalDiskWriteBps, totalDiskReadIOPS, totalDiskWriteIOPS)
	}
}

func readProcStatAndRSS(pid int) (jiffies uint64, rssBytes uint64) {
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		s := string(raw)
		if idx := strings.LastIndexByte(s, ')'); idx >= 0 && idx+2 < len(s) {
			fields := strings.Fields(s[idx+2:])
			if len(fields) > 12 {
				ut, _ := strconv.ParseUint(fields[11], 10, 64)
				st, _ := strconv.ParseUint(fields[12], 10, 64)
				jiffies = ut + st
			}
		}
	}
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					kb, _ := strconv.ParseUint(fields[1], 10, 64)
					rssBytes = kb * 1024
				}
				break
			}
		}
	}
	return jiffies, rssBytes
}

func readTapBytes(tap string) (rx, tx uint64) {
	if b, err := os.ReadFile(filepath.Join("/sys/class/net", tap, "statistics/rx_bytes")); err == nil {
		rx, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	}
	if b, err := os.ReadFile(filepath.Join("/sys/class/net", tap, "statistics/tx_bytes")); err == nil {
		tx, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	}
	return rx, tx
}

// ListVMs returns all VMs visible to actor (admins see all; non-admins see permitted VMs).
func (m *Manager) ListVMs(username string, isAdmin bool, groups []string) []VMStatusView {
	type diskPathRef struct {
		disk VMDisk
		path string
	}
	m.mu.RLock()
	list := make([]*VMConfig, 0, len(m.vms))
	diskRefsByUUID := make(map[string][]diskPathRef, len(m.vms))
	for _, v := range m.vms {
		if isAdmin || userHasVMAccess(v, username, groups) {
			cp := cloneVMConfig(v)
			list = append(list, cp)
			if len(cp.Hardware.Disks) > 0 {
				refs := make([]diskPathRef, 0, len(cp.Hardware.Disks))
				for _, d := range cp.Hardware.Disks {
					dp, _ := m.resolveDiskHostPathLocked(cp, d)
					refs = append(refs, diskPathRef{disk: d, path: dp})
				}
				diskRefsByUUID[cp.UUID] = refs
			}
		}
	}
	datastoresSnap := cloneDatastoresMap(m.datastores)
	m.mu.RUnlock()

	mountsRawBytes, _ := os.ReadFile("/proc/mounts")
	mountsRaw := string(mountsRawBytes)
	mountOptsByPath := make(map[string]struct {
		fsType   string
		readOnly bool
	})
	for _, line := range strings.Split(mountsRaw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		mp := filepath.Clean(fields[1])
		ro := false
		for _, opt := range strings.Split(fields[3], ",") {
			if opt == "ro" {
				ro = true
				break
			}
		}
		// Keep last/btrfs entry if multiple
		prev, exists := mountOptsByPath[mp]
		if !exists || fields[2] == "btrfs" || prev.fsType != "btrfs" {
			mountOptsByPath[mp] = struct {
				fsType   string
				readOnly bool
			}{fsType: fields[2], readOnly: ro}
		}
	}

	checkDS := func(dsID string) (bool, bool, string) {
		if dsID == "" {
			return false, false, ""
		}
		ds := datastoresSnap[dsID]
		if ds == nil {
			return true, false, fmt.Sprintf("Datastore %q is missing", dsID)
		}
		if ds.Type == "pbs" {
			return false, false, ""
		}
		if ds.Path != "" {
			if volID := storage.ExtractManagedVolumeID(ds.Path); volID != "" {
				mp := filepath.Join("/mnt/volumes", volID)
				mo, mounted := mountOptsByPath[mp]
				if !mounted || mo.fsType != "btrfs" {
					return true, false, fmt.Sprintf("Storage %q backing volume is crashed or unmounted", ds.Name)
				}
				if mo.readOnly {
					return true, true, fmt.Sprintf("Storage %q backing volume is read-only (I/O error)", ds.Name)
				}
			} else if ds.Type == "nfs" && ds.Mounted {
				if mo, mounted := mountOptsByPath[filepath.Clean(ds.Path)]; mounted && mo.readOnly {
					return true, true, fmt.Sprintf("NFS storage %q is mounted read-only", ds.Name)
				}
			}
		}
		if ds.Status == "crashed" || ds.Status == "missing" || ds.Status == "read_only" {
			msg := ds.StatusReason
			if msg == "" {
				msg = fmt.Sprintf("Storage %q is %s", ds.Name, ds.Status)
			}
			return true, ds.ReadOnly || ds.Status == "read_only", msg
		}
		return false, false, ""
	}

	storageStatusByUUID := make(map[string]struct {
		broken   bool
		readOnly bool
		err      string
	}, len(list))
	for _, cp := range list {
		if b, ro, msg := checkDS(cp.StorageID); b {
			storageStatusByUUID[cp.UUID] = struct {
				broken   bool
				readOnly bool
				err      string
			}{broken: b, readOnly: ro, err: msg}
			continue
		}
		for _, ref := range diskRefsByUUID[cp.UUID] {
			d := ref.disk
			if d.StorageID != "" && d.StorageID != cp.StorageID {
				if b, ro, msg := checkDS(d.StorageID); b {
					storageStatusByUUID[cp.UUID] = struct {
						broken   bool
						readOnly bool
						err      string
					}{broken: b, readOnly: ro, err: msg}
					break
				}
			}
			if d.CustomPath != "" {
				if volID := storage.ExtractManagedVolumeID(d.CustomPath); volID != "" {
					mp := filepath.Join("/mnt/volumes", volID)
					mo, mounted := mountOptsByPath[mp]
					if !mounted || mo.fsType != "btrfs" {
						storageStatusByUUID[cp.UUID] = struct {
							broken   bool
							readOnly bool
							err      string
						}{broken: true, err: fmt.Sprintf("Disk %s backing volume is crashed or unmounted", d.ID)}
						break
					}
					if mo.readOnly {
						storageStatusByUUID[cp.UUID] = struct {
							broken   bool
							readOnly bool
							err      string
						}{broken: true, readOnly: true, err: fmt.Sprintf("Disk %s backing volume is read-only (I/O error)", d.ID)}
						break
					}
				}
			}
			if cp.Lock != "restore" && cp.Lock != "creating" && ref.path != "" && strings.HasPrefix(filepath.Clean(ref.path), "/mnt/volumes/") {
				if _, statErr := os.Stat(ref.path); errors.Is(statErr, os.ErrNotExist) {
					storageStatusByUUID[cp.UUID] = struct {
						broken   bool
						readOnly bool
						err      string
					}{broken: true, err: fmt.Sprintf("Virtual disk %s file is missing (%s) — backing storage was lost or recreated", d.ID, ref.path)}
					break
				}
			}
		}
	}

	sort.Slice(list, func(i, j int) bool {
		ni := strings.ToLower(list[i].Name)
		nj := strings.ToLower(list[j].Name)
		if ni != nj {
			return ni < nj
		}
		if list[i].CreatedAt != list[j].CreatedAt {
			return list[i].CreatedAt < list[j].CreatedAt
		}
		return list[i].UUID < list[j].UUID
	})
	out := make([]VMStatusView, 0, len(list))
	m.runMu.RLock()
	for _, cfg := range list {
		powerStatus := "stopped"
		sv := VMStatusView{
			Config:          *cfg,
			Status:          "stopped",
			PowerState:      "stopped",
			HostMemLimit:    uint64(cfg.Hardware.MemoryMB) * 1024 * 1024,
			GuestAgentState: "not_configured",
		}
		if cfg.Options.GuestAgent.Enabled {
			sv.GuestAgentState = "not_running"
		}
		if rs := m.running[cfg.UUID]; rs != nil {
			powerStatus = rs.Status
			sv.PowerState = rs.Status
			sv.PID = rs.PID
			sv.HostCPUPercent = rs.HostCPUPercent
			sv.HostMemBytes = rs.HostMemBytes
			sv.GuestIPs = append([]string(nil), rs.GuestIPs...)
			if rs.GuestAgentState != "" {
				sv.GuestAgentState = rs.GuestAgentState
			}
			sv.DiskStats = rs.DiskStats
			sv.NICStats = rs.NICStats
			for _, dr := range rs.DiskStats {
				sv.DiskReadBytesSec += dr.ReadBytesSec
				sv.DiskWriteBytesSec += dr.WriteBytesSec
				sv.DiskReadIOPS += dr.ReadIOPS
				sv.DiskWriteIOPS += dr.WriteIOPS
			}
			for _, nr := range rs.NICStats {
				sv.NetRxBytesSec += nr.RxBytesPerSec
				sv.NetTxBytesSec += nr.TxBytesPerSec
			}
			sv.UptimeSec = int64(time.Since(rs.StartedAt).Seconds())
		}
		sv.ActiveLock, sv.Status = m.effectiveVMLockAndStatus(cfg, powerStatus)
		if st, ok := storageStatusByUUID[cfg.UUID]; ok && st.broken {
			sv.StorageBroken = st.broken
			sv.StorageReadOnly = st.readOnly
			sv.StorageError = st.err
		}
		out = append(out, sv)
	}
	m.runMu.RUnlock()
	return out
}

func userHasVMAccess(v *VMConfig, username string, groups []string) bool {
	if v == nil || username == "" {
		return false
	}
	for _, u := range v.Permissions.AllowedUsers {
		if strings.EqualFold(u, username) {
			return true
		}
	}
	for _, ug := range groups {
		for _, ag := range v.Permissions.AllowedGroups {
			if strings.EqualFold(ug, ag) {
				return true
			}
		}
	}
	return false
}

func readHostCPUInfo() (cores int, model string) {
	cores = 1
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return cores, ""
	}
	count := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "processor") {
			count++
		} else if model == "" && strings.HasPrefix(line, "model name") {
			if idx := strings.IndexByte(line, ':'); idx >= 0 {
				model = strings.TrimSpace(line[idx+1:])
			}
		}
	}
	if count > 0 {
		cores = count
	}
	return cores, model
}

func sampleHostCPUPercent(prevTotal, prevIdle uint64) (pct float64, total, idle uint64, ok bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return 0, 0, 0, false
		}
		var vals [10]uint64
		for i := 1; i < len(fields) && i <= 10; i++ {
			v, _ := strconv.ParseUint(fields[i], 10, 64)
			vals[i-1] = v
			total += v
		}
		idle = vals[3] + vals[4] // idle + iowait
		if prevTotal > 0 && total > prevTotal && idle >= prevIdle {
			dTotal := total - prevTotal
			dIdle := idle - prevIdle
			pct = float64(dTotal-dIdle) / float64(dTotal) * 100.0
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
		}
		return pct, total, idle, true
	}
	return 0, 0, 0, false
}

func lookupARPIPsForMACs(macs []string) []string {
	raw, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return nil
	}
	macSet := make(map[string]struct{}, len(macs))
	for _, m := range macs {
		macSet[strings.ToLower(m)] = struct{}{}
	}
	var out []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(string(raw), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		ip := fields[0]
		mac := strings.ToLower(fields[3])
		if mac == "00:00:00:00:00:00" {
			continue
		}
		if _, ok := macSet[mac]; ok {
			if _, dup := seen[ip]; !dup {
				seen[ip] = struct{}{}
				out = append(out, ip)
			}
		}
	}
	return out
}

func applyVMCgroupCPULimits(vmUUID string, pid int, cpuUnits int, cpuLimit float64) {
	if pid <= 0 {
		return
	}
	cgRoot := "/sys/fs/cgroup"
	if st, err := os.Stat(filepath.Join(cgRoot, "cgroup.controllers")); err != nil || st.IsDir() {
		return
	}
	vmDir := filepath.Join(cgRoot, "puqnas-vms", shortVMUUID(vmUUID))
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(cgRoot, "cgroup.subtree_control"), []byte("+cpu"), 0o644)
	_ = os.WriteFile(filepath.Join(cgRoot, "puqnas-vms", "cgroup.subtree_control"), []byte("+cpu"), 0o644)
	_ = os.WriteFile(filepath.Join(vmDir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644)
	if cpuUnits > 0 {
		// Proxmox CPU units default=100 (1..10000), cgroup2 cpu.weight default=100 (1..10000)
		w := max(1, min(10000, cpuUnits))
		if err := os.WriteFile(filepath.Join(vmDir, "cpu.weight"), []byte(strconv.Itoa(w)), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "puqnas-vm: cgroup cpu.weight write failed for vm %s pid %d: %v\n", vmUUID, pid, err)
		}
	}
	if cpuLimit > 0 {
		quota := int64(cpuLimit * 100000)
		if quota < 1000 {
			quota = 1000
		}
		if err := os.WriteFile(filepath.Join(vmDir, "cpu.max"), []byte(fmt.Sprintf("%d 100000", quota)), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "puqnas-vm: cgroup cpu.max write failed for vm %s pid %d: %v\n", vmUUID, pid, err)
		}
	}
}
