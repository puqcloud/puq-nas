// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/pbsclient"
	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
	"github.com/puqcloud/puq-nas/internal/storage"
)

const (
	defaultVMMountNFSDir         = "/mnt/puq-vms-nfs"
	defaultRemoteStorageMountDir = "/mnt/puq-remote"
	defaultVMDatastoreID         = "ds-default"
)

// AddDatastoreRequest creates a local Btrfs, NAS folder, remote NFS, or PBS VM datastore.
type AddDatastoreRequest struct {
	ID             string            `json:"id,omitempty"`
	Name           string            `json:"name"`
	Type           string            `json:"type"` // "local_btrfs" | "folder" | "nfs" | "pbs"
	Enabled        *bool             `json:"enabled,omitempty"`
	ContentTypes   []string          `json:"content_types,omitempty"`
	Preallocation  string            `json:"preallocation,omitempty"`
	Retention      VMBackupRetention `json:"retention"`
	StorageGroup   string            `json:"storage_group,omitempty"`
	VolumeID       string            `json:"volume_id,omitempty"`
	Path           string            `json:"path,omitempty"`
	NFSServer      string            `json:"nfs_server,omitempty"`
	NFSExport      string            `json:"nfs_export,omitempty"`
	NFSVersion     string            `json:"nfs_version,omitempty"` // "auto" (default) | "4.2" | "4.1" | "4.0" | "3"
	PBSServer      string            `json:"pbs_server,omitempty"`
	PBSDatastore   string            `json:"pbs_datastore,omitempty"`
	PBSNamespace   string            `json:"pbs_namespace,omitempty"`
	PBSAuthID      string            `json:"pbs_auth_id,omitempty"`
	PBSSecret      string            `json:"pbs_secret,omitempty"`
	PBSFingerprint string            `json:"pbs_fingerprint,omitempty"`
	PBSEncryptKey  string            `json:"pbs_encrypt_key,omitempty"`
}

func normalizeDatastoreContentTypes(dsType string, in []string) []string {
	if dsType == "pbs" {
		return []string{"backup"}
	}
	allowed := map[string]bool{"images": true, "iso": true, "backup": true}
	var out []string
	seen := map[string]bool{}
	for _, c := range in {
		c = strings.ToLower(strings.TrimSpace(c))
		if allowed[c] && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		if dsType == "pbs" {
			return []string{"backup"}
		}
		return []string{"images", "iso", "backup"}
	}
	return out
}

func datastoreAllowsContent(ds *VMDatastore, content string) bool {
	if ds == nil {
		return false
	}
	if !ds.Enabled && len(ds.ContentTypes) > 0 {
		return false
	}
	if len(ds.ContentTypes) == 0 {
		return true
	}
	for _, c := range ds.ContentTypes {
		if c == content {
			return true
		}
	}
	return false
}

// ValidateVMFolderPath validates that a custom folder or disk path resides under a mounted volume or /mnt/puq-vms-nfs.
func ValidateVMFolderPath(raw string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(raw))
	if clean == "" || clean == "." || !filepath.IsAbs(clean) {
		return "", errors.New("path must be an absolute path")
	}
	if strings.Contains(clean, "..") {
		return "", errors.New("path traversal is not allowed")
	}
	if strings.HasPrefix(clean, "/mnt/volumes/") || strings.HasPrefix(clean, defaultVMMountNFSDir+"/") || strings.HasPrefix(clean, defaultRemoteStorageMountDir+"/") {
		return clean, nil
	}
	return "", fmt.Errorf("path %s must reside under a mounted volume (/mnt/volumes/...) or NFS datastore", clean)
}

func (m *Manager) fetchStorageLocations(ctx context.Context) (*storage.StorageLocationsOverview, error) {
	m.locCacheMu.Lock()
	if m.locCacheVal != nil && time.Since(m.locCacheAt) < 2*time.Second {
		if cached, ok := m.locCacheVal.(*storage.StorageLocationsOverview); ok && cached != nil {
			cp := *cached
			m.locCacheMu.Unlock()
			return &cp, nil
		}
	}
	m.locCacheMu.Unlock()

	if m.storageHTTP == nil {
		return nil, errors.New("storage client unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/internal/v1/storage/locations", nil)
	if err != nil {
		return nil, err
	}
	res, err := m.storageHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("storage locations HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var ov storage.StorageLocationsOverview
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&ov); err != nil {
		return nil, err
	}
	m.locCacheMu.Lock()
	ovCopy := ov
	m.locCacheVal = &ovCopy
	m.locCacheAt = time.Now()
	m.locCacheMu.Unlock()
	return &ov, nil
}

// syncDefaultDatastoreFromLocation ensures RoleVirtualMachines (@puq-vms) is reflected as ds-default.
func (m *Manager) syncDefaultDatastoreFromLocation(ctx context.Context) {
	ov, err := m.fetchStorageLocations(ctx)
	if err != nil {
		return
	}
	var vmRole *storage.StorageLocationRoleView
	for i := range ov.Roles {
		if ov.Roles[i].Role == storage.RoleVirtualMachines {
			vmRole = &ov.Roles[i]
			break
		}
	}
	if vmRole == nil || vmRole.VolumeID == "" || vmRole.FullPath == "" {
		// Auto-assign @puq-vms on first run to the volume hosting default_apps / docker_engine (or first eligible mounted volume)
		var targetVolID string
		for _, r := range ov.Roles {
			if (r.Role == storage.RoleDefaultApps || r.Role == storage.RoleDockerEngine) && r.VolumeID != "" {
				targetVolID = r.VolumeID
				break
			}
		}
		if targetVolID == "" {
			for _, v := range ov.Volumes {
				if v.Mounted && v.Eligible && v.VolumeID != "" {
					targetVolID = v.VolumeID
					break
				}
			}
		}
		if targetVolID != "" && m.storageHTTP != nil {
			raw, _ := json.Marshal(map[string]string{"volume_id": targetVolID})
			req, rerr := http.NewRequestWithContext(ctx, http.MethodPut, "http://unix/internal/v1/storage/locations/"+storage.RoleVirtualMachines, bytes.NewReader(raw))
			if rerr == nil {
				req.Header.Set("Content-Type", "application/json")
				if res, derr := m.storageHTTP.Do(req); derr == nil {
					_ = res.Body.Close()
					if res.StatusCode == http.StatusOK {
						if updatedOv, uerr := m.fetchStorageLocations(ctx); uerr == nil {
							for i := range updatedOv.Roles {
								if updatedOv.Roles[i].Role == storage.RoleVirtualMachines {
									vmRole = &updatedOv.Roles[i]
									break
								}
							}
						}
					}
				}
			}
		}
	}
	if vmRole == nil || vmRole.VolumeID == "" || vmRole.FullPath == "" {
		return
	}

	mountState := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", vmRole.VolumeID))
	nextMounted := mountState.Mounted && vmRole.Status == "configured"
	nextReadOnly := mountState.ReadOnly
	nextStatus := vmRole.Status
	nextReason := ""
	switch {
	case vmRole.Status == "crashed" || vmRole.Status == "broken":
		nextMounted = false
		nextStatus = "crashed"
		nextReason = "Backing storage pool/volume is crashed"
	case !mountState.Mounted:
		nextMounted = false
		nextStatus = "missing"
		nextReason = "Backing volume is not mounted"
	case mountState.ReadOnly:
		nextStatus = "read_only"
		nextReason = "Backing volume is mounted read-only (I/O error)"
	case nextMounted:
		nextStatus = "healthy"
		nextReason = ""
	}

	m.mu.RLock()
	if ds, exists := m.datastores[defaultVMDatastoreID]; exists &&
		len(ds.ContentTypes) > 0 &&
		ds.NodeID == m.nodeID &&
		ds.VolumeID == vmRole.VolumeID &&
		ds.VolumeName == vmRole.VolumeName &&
		ds.Path == vmRole.FullPath &&
		ds.Mounted == nextMounted &&
		ds.ReadOnly == nextReadOnly &&
		ds.Status == nextStatus &&
		ds.StatusReason == nextReason &&
		m.settings.DefaultStorageID != "" {
		m.mu.RUnlock()
		return
	}
	m.mu.RUnlock()

	m.mu.Lock()
	ds, exists := m.datastores[defaultVMDatastoreID]
	changed := !exists
	if !exists {
		ds = &VMDatastore{
			ID:           defaultVMDatastoreID,
			Name:         "Default VM Storage (" + vmRole.VolumeName + ")",
			Type:         "local_btrfs",
			Scope:        "local",
			Enabled:      true,
			ContentTypes: []string{"images", "iso", "backup"},
			IsDefault:    true,
			CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
		m.datastores[defaultVMDatastoreID] = ds
	}
	if len(ds.ContentTypes) == 0 {
		ds.Enabled = true
		ds.ContentTypes = []string{"images", "iso", "backup"}
		changed = true
	}
	if ds.NodeID != m.nodeID || ds.VolumeID != vmRole.VolumeID || ds.VolumeName != vmRole.VolumeName ||
		ds.Path != vmRole.FullPath || ds.Mounted != nextMounted || ds.ReadOnly != nextReadOnly ||
		ds.Status != nextStatus || ds.StatusReason != nextReason {
		changed = true
	}
	ds.NodeID = m.nodeID
	ds.NodeName = m.nodeID
	ds.VolumeID = vmRole.VolumeID
	ds.VolumeName = vmRole.VolumeName
	ds.Path = vmRole.FullPath
	ds.Mounted = nextMounted
	ds.ReadOnly = nextReadOnly
	ds.Status = nextStatus
	ds.StatusReason = nextReason
	if m.settings.DefaultStorageID == "" {
		m.settings.DefaultStorageID = defaultVMDatastoreID
		changed = true
	}
	var cp map[string]*VMDatastore
	if changed {
		cp = cloneDatastoresMap(m.datastores)
	}
	m.mu.Unlock()

	if nextMounted && !nextReadOnly {
		_ = ensureDatastoreLayout(vmRole.FullPath, ds.Type == "local_btrfs")
	}
	if changed {
		_ = m.store.SaveDatastores(cp)
	}
}

func cloneDatastoresMap(in map[string]*VMDatastore) map[string]*VMDatastore {
	out := make(map[string]*VMDatastore, len(in))
	for k, v := range in {
		cp := *v
		if len(v.ContentTypes) > 0 {
			cp.ContentTypes = append([]string(nil), v.ContentTypes...)
		}
		out[k] = &cp
	}
	return out
}

func ensureDatastoreLayout(rootPath string, isBtrfs bool) error {
	if strings.TrimSpace(rootPath) == "" {
		return errors.New("datastore root path is empty")
	}
	for _, sub := range []string{"vms", "images", "isos", "backups"} {
		p := filepath.Join(rootPath, sub)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return fmt.Errorf("create datastore dir %s: %w", p, err)
		}
	}
	if isBtrfs {
		_ = storage.EnsureNOCOWDir(filepath.Join(rootPath, "images"))
	}
	return nil
}

func statfsBytes(path string) (total, used, free uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0
	}
	total = st.Blocks * uint64(st.Bsize)
	free = st.Bavail * uint64(st.Bsize)
	if total >= free {
		used = total - free
	}
	return total, used, free
}

func (m *Manager) cachedStatfsBytes(path string) (total, used, free uint64) {
	clean := filepath.Clean(path)
	const cacheTTL = 5 * time.Second

	m.statfsCacheMu.Lock()
	if m.statfsCache == nil {
		m.statfsCache = make(map[string]cachedStatfs)
	}
	c, hasCached := m.statfsCache[clean]
	if hasCached && time.Since(c.at) < cacheTTL {
		m.statfsCacheMu.Unlock()
		return c.total, c.used, c.free
	}
	if hasCached {
		// Stale-while-revalidate: return cached stats immediately and refresh asynchronously.
		if !c.refreshing {
			c.refreshing = true
			m.statfsCache[clean] = c
			go func(p string) {
				t, u, f := statfsBytes(p)
				m.statfsCacheMu.Lock()
				m.statfsCache[p] = cachedStatfs{at: time.Now(), total: t, used: u, free: f, refreshing: false}
				m.statfsCacheMu.Unlock()
			}(clean)
		}
		m.statfsCacheMu.Unlock()
		return c.total, c.used, c.free
	}
	m.statfsCacheMu.Unlock()

	// Cold cache miss: run Statfs with a bounded timeout so saturated NFS mounts never stall /healthz or /overview.
	type statRes struct{ t, u, f uint64 }
	ch := make(chan statRes, 1)
	go func(p string) {
		t, u, f := statfsBytes(p)
		m.statfsCacheMu.Lock()
		m.statfsCache[p] = cachedStatfs{at: time.Now(), total: t, used: u, free: f, refreshing: false}
		m.statfsCacheMu.Unlock()
		ch <- statRes{t, u, f}
	}(clean)

	select {
	case res := <-ch:
		return res.t, res.u, res.f
	case <-time.After(1500 * time.Millisecond):
		return 0, 0, 0
	}
}

// ListDatastores refreshes capacity/allocated vDisk stats and returns all datastores.
// ListDatastoresInventorySnapshot returns an instantaneous in-memory snapshot of registered datastores without remote RPCs.
func (m *Manager) ListDatastoresInventorySnapshot() []VMDatastore {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]VMDatastore, 0, len(m.datastores))
	for _, ds := range m.datastores {
		if ds == nil {
			continue
		}
		cp := *ds
		if len(ds.ContentTypes) > 0 {
			cp.ContentTypes = append([]string(nil), ds.ContentTypes...)
		}
		out = append(out, cp)
	}
	return out
}

func (m *Manager) ListDatastores(ctx context.Context) []VMDatastore {
	m.syncDefaultDatastoreFromLocation(ctx)
	locOverview, locErr := m.fetchStorageLocations(ctx)
	volStatusByID := make(map[string]storage.StorageLocationVolumeView)
	if locErr == nil {
		for _, v := range locOverview.Volumes {
			volStatusByID[v.VolumeID] = v
		}
	}

	m.mu.RLock()
	allocatedByDS := make(map[string]uint64)
	vmCountByDS := make(map[string]int)
	diskCountByDS := make(map[string]int)
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		if v.StorageID != "" {
			vmCountByDS[v.StorageID]++
		}
		for _, d := range v.Hardware.Disks {
			sid := d.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			allocatedByDS[sid] += d.SizeBytes
			if sid != "" {
				diskCountByDS[sid]++
			}
		}
		for _, u := range v.Hardware.UnusedDisks {
			sid := u.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			if sid != "" {
				diskCountByDS[sid]++
			}
		}
	}
	out := make([]VMDatastore, 0, len(m.datastores))
	for _, ds := range m.datastores {
		if ds == nil {
			continue
		}
		cp := *ds
		if len(ds.ContentTypes) > 0 {
			cp.ContentTypes = append([]string(nil), ds.ContentTypes...)
		}
		out = append(out, cp)
	}
	m.mu.RUnlock()

	mountsRawBytes, _ := os.ReadFile("/proc/mounts")
	mountsRaw := string(mountsRawBytes)
	mountInfoEntries, miErr := remotestorage.ParseMountInfo("")
	mountedPaths := make(map[string]bool, len(mountInfoEntries))
	if miErr == nil {
		for _, e := range mountInfoEntries {
			mountedPaths[filepath.Clean(e.MountPoint)] = true
		}
	}

	var pbsTargets []VMDatastore
	for i := range out {
		cp := &out[i]
		if cp.Type == "pbs" {
			cp.ContentTypes = []string{"backup"}
		} else if len(cp.ContentTypes) == 0 {
			cp.Enabled = true
			cp.ContentTypes = normalizeDatastoreContentTypes(cp.Type, nil)
		}
		cp.NodeID = m.nodeID
		cp.NodeName = m.nodeID
		cp.AllocatedVDisks = allocatedByDS[cp.ID]
		cp.VMCount = vmCountByDS[cp.ID]
		cp.DiskCount = diskCountByDS[cp.ID]
		if cp.Type == "nfs" && strings.TrimSpace(cp.NFSVersion) == "" {
			cp.NFSVersion = "auto"
		}
		if cp.Type == "pbs" {
			cp.Mounted = cp.Enabled
			if !cp.Enabled {
				cp.Status = "disabled"
			} else {
				cp.Status = "healthy"
				pbsTargets = append(pbsTargets, *cp)
			}
		} else if cp.Path != "" {
			volID := cp.VolumeID
			if volID == "" {
				volID = storage.ExtractManagedVolumeID(cp.Path)
			}
			if cp.Type != "nfs" && volID != "" {
				mountRoot := filepath.Join("/mnt/volumes", volID)
				st := storage.InspectVolumeMountState(mountRoot)
				locVol, hasLoc := volStatusByID[volID]
				cp.ReadOnly = st.ReadOnly
				if !cp.Enabled {
					cp.Mounted = st.Mounted
					cp.Status = "disabled"
				} else if hasLoc && (locVol.HealthStatus == "crashed" || locVol.HealthStatus == "broken" || locVol.HealthStatus == "missing") {
					cp.Mounted = false
					cp.Status = "crashed"
					cp.StatusReason = "Backing storage pool/volume is crashed"
				} else if !st.Mounted {
					cp.Mounted = false
					cp.Status = "missing"
					cp.StatusReason = "Backing volume is not mounted"
				} else if st.ReadOnly {
					cp.Mounted = true
					cp.Status = "read_only"
					cp.StatusReason = "Backing volume is mounted read-only (I/O error)"
					cp.TotalBytes, cp.UsedBytes, cp.FreeBytes = st.TotalBytes, st.UsedBytes, st.FreeBytes
				} else {
					cp.Mounted = true
					cp.Status = "healthy"
					cp.StatusReason = ""
					cp.TotalBytes, cp.UsedBytes, cp.FreeBytes = m.cachedStatfsBytes(cp.Path)
				}
			} else if cp.Type == "nfs" {
				if miErr == nil {
					cp.Mounted = mountedPaths[filepath.Clean(cp.Path)]
				} else {
					cp.Mounted = isMountPointInMounts(cp.Path, mountsRaw)
				}
				if cp.Mounted {
					cp.NFSActiveVersion = detectMountedNFSVersion(cp.Path, mountsRaw)
				}
				if !cp.Enabled {
					cp.Status = "disabled"
				} else if cp.Mounted {
					if hasReadOnlyMountOption(cp.Path, mountsRaw) {
						cp.ReadOnly = true
						cp.Status = "read_only"
						cp.StatusReason = "NFS share is mounted read-only"
					} else {
						cp.Status = "healthy"
					}
					cp.TotalBytes, cp.UsedBytes, cp.FreeBytes = m.cachedStatfsBytes(cp.Path)
				} else {
					cp.Status = "offline"
				}
			} else if st, err := os.Stat(cp.Path); err == nil && st.IsDir() {
				cp.Mounted = true
				if !cp.Enabled {
					cp.Status = "disabled"
				} else {
					cp.Status = "healthy"
					cp.TotalBytes, cp.UsedBytes, cp.FreeBytes = m.cachedStatfsBytes(cp.Path)
				}
			} else {
				cp.Mounted = false
				cp.Status = "offline"
			}
		}
	}
	if len(pbsTargets) > 0 {
		pbsUsage := m.queryPBSUsageBatch(ctx, pbsTargets)
		for i := range out {
			if u, ok := pbsUsage[out[i].ID]; ok {
				if u.Error != "" && !u.Online {
					out[i].Status = "offline"
					out[i].Mounted = false
				} else if u.Online {
					out[i].Status = "healthy"
					out[i].Mounted = true
					out[i].TotalBytes = u.TotalBytes
					out[i].UsedBytes = u.UsedBytes
					out[i].FreeBytes = u.FreeBytes
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func isMountPoint(path string) bool {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	return isMountPointInMounts(path, string(raw))
}

func isMountPointInMounts(path, mountsRaw string) bool {
	clean := filepath.Clean(path)
	for _, line := range strings.Split(mountsRaw, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && filepath.Clean(fields[1]) == clean {
			return true
		}
	}
	return false
}

func hasReadOnlyMountOption(path, mountsRaw string) bool {
	clean := filepath.Clean(path)
	for _, line := range strings.Split(mountsRaw, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && filepath.Clean(fields[1]) == clean {
			for _, opt := range strings.Split(fields[3], ",") {
				if opt == "ro" {
					return true
				}
			}
			return false
		}
	}
	return false
}

func normalizeNFSVersion(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "auto":
		return "auto", nil
	case "4", "4.0":
		return "4.0", nil
	case "4.2", "4.1", "3":
		return v, nil
	default:
		return "", fmt.Errorf("unsupported NFS version %q (expected auto, 4.2, 4.1, 4.0, or 3)", raw)
	}
}

func detectMountedNFSVersion(mountPath, mountsRaw string) string {
	if strings.TrimSpace(mountsRaw) == "" {
		raw, err := os.ReadFile("/proc/mounts")
		if err != nil {
			return ""
		}
		mountsRaw = string(raw)
	}
	clean := filepath.Clean(mountPath)
	for _, line := range strings.Split(mountsRaw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || filepath.Clean(fields[1]) != clean {
			continue
		}
		fsType := strings.ToLower(strings.TrimSpace(fields[2]))
		if !strings.HasPrefix(fsType, "nfs") {
			continue
		}
		for _, opt := range strings.Split(fields[3], ",") {
			opt = strings.TrimSpace(opt)
			var val string
			if strings.HasPrefix(opt, "vers=") {
				val = strings.TrimPrefix(opt, "vers=")
			} else if strings.HasPrefix(opt, "nfsvers=") {
				val = strings.TrimPrefix(opt, "nfsvers=")
			}
			if val != "" {
				if val == "4" {
					return "4.0"
				}
				return val
			}
		}
		if fsType == "nfs4" {
			return "4.0"
		}
		return "3"
	}
	return ""
}

// ScanNFSExports queries an external NFS server using showmount -e.
func (m *Manager) ScanNFSExports(ctx context.Context, server string) ([]string, error) {
	srv := strings.TrimSpace(server)
	if srv == "" || strings.ContainsAny(srv, " \t\r\n;/|&") {
		return nil, errors.New("invalid NFS server address")
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "showmount", "-e", "--no-headers", srv).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("showmount %s failed: %w (%s)", srv, err, strings.TrimSpace(string(out)))
	}
	var exports []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 && strings.HasPrefix(fields[0], "/") {
			exports = append(exports, fields[0])
		}
	}
	sort.Strings(exports)
	return exports, nil
}

// AddDatastore registers and initializes a local Btrfs, NAS folder, remote NFS, or PBS datastore.
func (m *Manager) AddDatastore(ctx context.Context, req AddDatastoreRequest) (VMDatastore, error) {
	return m.addDatastoreInternal(ctx, req, true)
}

func (m *Manager) addDatastoreInternal(ctx context.Context, req AddDatastoreRequest, notifyRemote bool) (VMDatastore, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return VMDatastore{}, errors.New("datastore name is required")
	}
	dsType := strings.ToLower(strings.TrimSpace(req.Type))
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = newShortID("ds")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	ds := VMDatastore{
		ID:            id,
		Name:          name,
		Type:          dsType,
		Scope:         "local",
		NodeID:        m.nodeID,
		NodeName:      m.nodeID,
		Enabled:       enabled,
		ContentTypes:  normalizeDatastoreContentTypes(dsType, req.ContentTypes),
		Preallocation: strings.TrimSpace(req.Preallocation),
		Retention:     req.Retention,
		StorageGroup:  strings.TrimSpace(req.StorageGroup),
		CreatedAt:     now,
	}

	switch dsType {
	case "local_btrfs":
		ov, err := m.fetchStorageLocations(ctx)
		if err != nil {
			return VMDatastore{}, err
		}
		var vol *storage.StorageLocationVolumeView
		for i := range ov.Volumes {
			if ov.Volumes[i].VolumeID == req.VolumeID {
				v := ov.Volumes[i]
				vol = &v
				break
			}
		}
		if vol == nil || !vol.Mounted {
			return VMDatastore{}, errors.New("selected volume is not mounted or not found")
		}
		ds.VolumeID = vol.VolumeID
		ds.VolumeName = vol.Name
		subName := "@puq-vms-" + sanitizeVMNameSlug(name)
		ds.Path = filepath.Join(filepath.Clean(vol.MountPath), subName)
		if err := ensureDatastoreLayout(ds.Path, true); err != nil {
			return VMDatastore{}, err
		}
		ds.Mounted = true
		ds.Status = "healthy"

	case "folder":
		clean, err := ValidateVMFolderPath(req.Path)
		if err != nil {
			return VMDatastore{}, err
		}
		ds.Path = clean
		if err := ensureDatastoreLayout(ds.Path, true); err != nil {
			return VMDatastore{}, err
		}
		ds.Mounted = true
		ds.Status = "healthy"

	case "nfs":
		srv := strings.TrimSpace(req.NFSServer)
		exp := strings.TrimSpace(req.NFSExport)
		if srv == "" || !strings.HasPrefix(exp, "/") {
			return VMDatastore{}, errors.New("valid NFS server and export path are required")
		}
		ver, verr := normalizeNFSVersion(req.NFSVersion)
		if verr != nil {
			return VMDatastore{}, verr
		}
		ds.Scope = "shared"
		ds.NFSServer = srv
		ds.NFSExport = exp
		ds.NFSVersion = ver
		cleanReqPath := filepath.Clean(strings.TrimSpace(req.Path))
		if strings.HasPrefix(cleanReqPath, defaultRemoteStorageMountDir+"/") || strings.HasPrefix(cleanReqPath, defaultVMMountNFSDir+"/") {
			ds.Path = cleanReqPath
		} else {
			ds.Path = filepath.Join(defaultVMMountNFSDir, id)
		}
		if err := mountNFSDatastore(ctx, &ds); err != nil {
			return VMDatastore{}, err
		}
		if err := ensureDatastoreLayout(ds.Path, false); err != nil {
			if out, uerr := exec.Command("umount", ds.Path).CombinedOutput(); uerr != nil {
				m.logOperationLine("", "SYSTEM", "WARN", fmt.Sprintf("rollback umount %s failed: %v (%s)", ds.Path, uerr, strings.TrimSpace(string(out))))
			}
			return VMDatastore{}, err
		}
		ds.Mounted = true
		ds.Status = "healthy"
		if ds.NFSActiveVersion == "" {
			ds.NFSActiveVersion = detectMountedNFSVersion(ds.Path, "")
		}

	case "pbs":
		srv := strings.TrimSpace(req.PBSServer)
		storeName := strings.TrimSpace(req.PBSDatastore)
		authID := strings.TrimSpace(req.PBSAuthID)
		if srv == "" || storeName == "" || authID == "" {
			return VMDatastore{}, errors.New("PBS server, datastore, and auth_id are required")
		}
		ds.Scope = "shared"
		ds.PBSServer = srv
		ds.PBSDatastore = storeName
		ds.PBSNamespace = strings.TrimSpace(req.PBSNamespace)
		ds.PBSAuthID = authID
		ds.PBSFingerprint = strings.TrimSpace(req.PBSFingerprint)
		ds.PBSEncrypt = strings.TrimSpace(req.PBSEncryptKey) != ""
		ds.Mounted = true
		ds.Status = "healthy"

	default:
		return VMDatastore{}, fmt.Errorf("unsupported datastore type %q", req.Type)
	}

	if ds.Path != "" {
		ds.TotalBytes, ds.UsedBytes, ds.FreeBytes = statfsBytes(ds.Path)
	}

	m.mu.Lock()
	if _, dup := m.datastores[ds.ID]; dup {
		m.mu.Unlock()
		return VMDatastore{}, fmt.Errorf("datastore %q already exists", ds.ID)
	}
	for _, existing := range m.datastores {
		if existing == nil {
			continue
		}
		dupReason := ""
		if dsType == "pbs" {
			if existing.Type == "pbs" &&
				strings.EqualFold(strings.TrimSpace(existing.PBSServer), strings.TrimSpace(ds.PBSServer)) &&
				strings.TrimSpace(existing.PBSDatastore) == strings.TrimSpace(ds.PBSDatastore) &&
				strings.TrimSpace(existing.PBSNamespace) == strings.TrimSpace(ds.PBSNamespace) {
				dupReason = fmt.Sprintf("PBS storage pool %q (%s) already points to %s/%s", existing.Name, existing.ID, ds.PBSServer, ds.PBSDatastore)
			}
		} else {
			if ds.Path != "" && existing.Path != "" && filepath.Clean(existing.Path) == filepath.Clean(ds.Path) {
				dupReason = fmt.Sprintf("storage pool %q (%s) already uses path %s", existing.Name, existing.ID, ds.Path)
			} else if dsType == "nfs" && existing.Type == "nfs" &&
				strings.EqualFold(strings.TrimSpace(existing.NFSServer), strings.TrimSpace(ds.NFSServer)) &&
				filepath.Clean(strings.TrimSpace(existing.NFSExport)) == filepath.Clean(strings.TrimSpace(ds.NFSExport)) {
				dupReason = fmt.Sprintf("NFS storage pool %q (%s) already mounts %s:%s", existing.Name, existing.ID, ds.NFSServer, ds.NFSExport)
			}
		}
		if dupReason != "" {
			if !notifyRemote {
				cpExisting := *existing
				m.mu.Unlock()
				return cpExisting, nil
			}
			m.mu.Unlock()
			return VMDatastore{}, errors.New(dupReason)
		}
	}
	m.datastores[ds.ID] = &ds
	if dsType == "pbs" {
		m.pbsRepos[ds.ID] = &PBSRepository{
			ID:          ds.ID,
			Name:        ds.Name,
			Server:      ds.PBSServer,
			Datastore:   ds.PBSDatastore,
			Namespace:   ds.PBSNamespace,
			AuthID:      ds.PBSAuthID,
			Fingerprint: ds.PBSFingerprint,
			Encrypt:     ds.PBSEncrypt,
			CreatedAt:   ds.CreatedAt,
		}
		if req.PBSSecret != "" {
			m.secrets.PBSSecrets[ds.ID] = req.PBSSecret
		}
		if req.PBSEncryptKey != "" {
			m.secrets.PBSEncryptKeys[ds.ID] = req.PBSEncryptKey
		}
	}
	if m.settings.DefaultStorageID == "" && datastoreAllowsContent(&ds, "images") {
		m.settings.DefaultStorageID = ds.ID
		_ = m.store.SaveSettings(m.settings)
	}
	cp := cloneDatastoresMap(m.datastores)
	pbsCopy := make(map[string]*PBSRepository, len(m.pbsRepos))
	for k, v := range m.pbsRepos {
		c := *v
		pbsCopy[k] = &c
	}
	secCopy := m.secrets
	m.mu.Unlock()
	_ = m.store.SaveDatastores(cp)
	if dsType == "pbs" {
		_ = m.store.SavePBS(pbsCopy)
		_ = m.store.SaveSecrets(secCopy)
	} else if ds.Enabled && ds.Mounted {
		_, _ = m.ScanAndImportDatastoreVMs(ctx, "SYSTEM")
	}
	if notifyRemote && (ds.Type == "nfs" || ds.Type == "pbs") {
		m.notifyRemoteStorageUpsert(ctx, ds, req.PBSSecret)
	}
	return ds, nil
}

func (m *Manager) datastoreUsedByRunningVMLocked(dsID string) string {
	for uuid, v := range m.vms {
		if v == nil {
			continue
		}
		m.runMu.RLock()
		rs := m.running[uuid]
		isActive := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
		m.runMu.RUnlock()
		if !isActive {
			continue
		}
		if v.StorageID == dsID {
			return v.Name
		}
		for _, d := range v.Hardware.Disks {
			sid := d.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			if sid == dsID {
				return v.Name
			}
		}
		for _, cd := range v.Hardware.CDROMs {
			if cd.StorageID == dsID && strings.TrimSpace(cd.ISOPath) != "" {
				return v.Name
			}
		}
	}
	return ""
}

// UpdateDatastore edits an existing VM datastore (name, enabled, content_types, preallocation, retention, NFS protocol, PBS creds).
func (m *Manager) UpdateDatastore(ctx context.Context, id string, req AddDatastoreRequest) (VMDatastore, error) {
	return m.updateDatastoreInternal(ctx, id, req, true)
}

func (m *Manager) updateDatastoreInternal(ctx context.Context, id string, req AddDatastoreRequest, notifyRemote bool) (VMDatastore, error) {
	m.mu.Lock()
	ds, ok := m.datastores[id]
	if !ok {
		m.mu.Unlock()
		return VMDatastore{}, errors.New("datastore not found")
	}
	prevDS := *ds

	var needNFSRemount bool
	var nextNFSServer, nextNFSExport, nextNFSVer string
	if ds.Type == "nfs" {
		nextNFSServer = ds.NFSServer
		if strings.TrimSpace(req.NFSServer) != "" {
			nextNFSServer = strings.TrimSpace(req.NFSServer)
		}
		nextNFSExport = ds.NFSExport
		if strings.TrimSpace(req.NFSExport) != "" {
			nextNFSExport = strings.TrimSpace(req.NFSExport)
		}
		if nextNFSServer == "" || !strings.HasPrefix(nextNFSExport, "/") {
			m.mu.Unlock()
			return VMDatastore{}, errors.New("valid NFS server and export path are required")
		}
		nextNFSVer = ds.NFSVersion
		if nextNFSVer == "" {
			nextNFSVer = "auto"
		}
		if strings.TrimSpace(req.NFSVersion) != "" {
			normVer, verr := normalizeNFSVersion(req.NFSVersion)
			if verr != nil {
				m.mu.Unlock()
				return VMDatastore{}, verr
			}
			nextNFSVer = normVer
		}
		curActive := detectMountedNFSVersion(ds.Path, "")
		wantEnabled := ds.Enabled
		if req.Enabled != nil {
			wantEnabled = *req.Enabled
		}
		if nextNFSServer != ds.NFSServer || nextNFSExport != ds.NFSExport {
			needNFSRemount = true
		} else if wantEnabled && !isMountPoint(ds.Path) {
			needNFSRemount = true
		} else if nextNFSVer != "auto" && curActive != "" && curActive != nextNFSVer {
			needNFSRemount = true
		} else if nextNFSVer == "auto" && curActive != "" && curActive != "4.2" && req.NFSVersion != "" {
			needNFSRemount = true
		}
		if needNFSRemount {
			if vmName := m.datastoreUsedByRunningVMLocked(id); vmName != "" {
				m.mu.Unlock()
				return VMDatastore{}, fmt.Errorf("stop running VM %q before changing active NFS mount settings on %q", vmName, ds.Name)
			}
		}
	}

	if strings.TrimSpace(req.Name) != "" {
		ds.Name = strings.TrimSpace(req.Name)
	}
	if req.Enabled != nil {
		ds.Enabled = *req.Enabled
	}
	if len(req.ContentTypes) > 0 {
		ds.ContentTypes = normalizeDatastoreContentTypes(ds.Type, req.ContentTypes)
	}
	if strings.TrimSpace(req.Preallocation) != "" {
		ds.Preallocation = strings.TrimSpace(req.Preallocation)
	}
	ds.Retention = req.Retention
	if ds.Type == "nfs" {
		ds.NFSServer = nextNFSServer
		ds.NFSExport = nextNFSExport
		ds.NFSVersion = nextNFSVer
		if !notifyRemote && strings.TrimSpace(req.Path) != "" {
			cleanReqPath := filepath.Clean(strings.TrimSpace(req.Path))
			if strings.HasPrefix(cleanReqPath, defaultRemoteStorageMountDir+"/") || strings.HasPrefix(cleanReqPath, defaultVMMountNFSDir+"/") {
				ds.Path = cleanReqPath
			}
		}
	}
	if ds.Type == "pbs" {
		if strings.TrimSpace(req.PBSServer) != "" {
			ds.PBSServer = strings.TrimSpace(req.PBSServer)
		}
		if strings.TrimSpace(req.PBSDatastore) != "" {
			ds.PBSDatastore = strings.TrimSpace(req.PBSDatastore)
		}
		ds.PBSNamespace = strings.TrimSpace(req.PBSNamespace)
		if strings.TrimSpace(req.PBSAuthID) != "" {
			ds.PBSAuthID = strings.TrimSpace(req.PBSAuthID)
		}
		ds.PBSFingerprint = strings.TrimSpace(req.PBSFingerprint)
		if req.PBSSecret != "" {
			m.secrets.PBSSecrets[id] = req.PBSSecret
		}
		if req.PBSEncryptKey != "" {
			m.secrets.PBSEncryptKeys[id] = req.PBSEncryptKey
			ds.PBSEncrypt = true
		}
		m.pbsRepos[id] = &PBSRepository{
			ID:          ds.ID,
			Name:        ds.Name,
			Server:      ds.PBSServer,
			Datastore:   ds.PBSDatastore,
			Namespace:   ds.PBSNamespace,
			AuthID:      ds.PBSAuthID,
			Fingerprint: ds.PBSFingerprint,
			Encrypt:     ds.PBSEncrypt,
			CreatedAt:   ds.CreatedAt,
		}
	}
	remountDS := *ds
	m.mu.Unlock()

	if remountDS.Type == "nfs" && needNFSRemount && remountDS.Enabled {
		if isMountPoint(remountDS.Path) {
			if out, uerr := exec.Command("umount", remountDS.Path).CombinedOutput(); uerr != nil {
				m.logOperationLine("", "SYSTEM", "WARN", fmt.Sprintf("umount %s before remount failed: %v (%s)", remountDS.Path, uerr, strings.TrimSpace(string(out))))
			}
		}
		if merr := mountNFSDatastore(ctx, &remountDS); merr != nil {
			// Roll back datastore metadata and attempt to restore previous mount
			m.mu.Lock()
			if cur := m.datastores[id]; cur != nil {
				*cur = prevDS
			}
			m.mu.Unlock()
			if prevDS.NFSServer != "" && prevDS.NFSExport != "" {
				if rerr := mountNFSDatastore(ctx, &prevDS); rerr != nil {
					m.logOperationLine("", "SYSTEM", "ERROR", fmt.Sprintf("rollback mountNFSDatastore %s failed: %v", prevDS.Path, rerr))
				}
			}
			return VMDatastore{}, merr
		}
		if lerr := ensureDatastoreLayout(remountDS.Path, false); lerr != nil {
			m.logOperationLine("", "SYSTEM", "WARN", fmt.Sprintf("ensureDatastoreLayout %s failed: %v", remountDS.Path, lerr))
		}
	}

	m.mu.Lock()
	ds = m.datastores[id]
	if ds == nil {
		m.mu.Unlock()
		return VMDatastore{}, errors.New("datastore not found")
	}
	if ds.Type == "nfs" {
		ds.Mounted = isMountPoint(ds.Path)
		if ds.Mounted {
			ds.Status = "healthy"
			ds.NFSActiveVersion = detectMountedNFSVersion(ds.Path, "")
			ds.TotalBytes, ds.UsedBytes, ds.FreeBytes = statfsBytes(ds.Path)
		} else if !ds.Enabled {
			ds.Status = "disabled"
		} else {
			ds.Status = "offline"
		}
	}
	out := *ds
	cp := cloneDatastoresMap(m.datastores)
	pbsCopy := make(map[string]*PBSRepository, len(m.pbsRepos))
	for k, v := range m.pbsRepos {
		c := *v
		pbsCopy[k] = &c
	}
	secCopy := m.secrets
	m.mu.Unlock()
	_ = m.store.SaveDatastores(cp)
	if out.Type == "pbs" {
		_ = m.store.SavePBS(pbsCopy)
		_ = m.store.SaveSecrets(secCopy)
	} else if out.Enabled && out.Mounted {
		_, _ = m.ScanAndImportDatastoreVMs(ctx, "SYSTEM")
	}
	if notifyRemote && (out.Type == "nfs" || out.Type == "pbs") {
		m.notifyRemoteStorageUpsert(ctx, out, req.PBSSecret)
	}
	return out, nil
}

func mountNFSDatastore(ctx context.Context, ds *VMDatastore) error {
	if err := os.MkdirAll(ds.Path, 0o755); err != nil {
		return err
	}
	if isMountPoint(ds.Path) {
		ds.NFSActiveVersion = detectMountedNFSVersion(ds.Path, "")
		return nil
	}
	ver := strings.TrimSpace(ds.NFSVersion)
	var candidates []string
	var perAttemptTimeout time.Duration
	if ver == "" || strings.EqualFold(ver, "auto") {
		ds.NFSVersion = "auto"
		candidates = []string{"4.2", "4.1", "4.0", "3"}
		perAttemptTimeout = 8 * time.Second
	} else {
		candidates = []string{ver}
		perAttemptTimeout = 15 * time.Second
	}
	src := fmt.Sprintf("%s:%s", ds.NFSServer, ds.NFSExport)
	var lastErr error
	for _, cand := range candidates {
		opts := fmt.Sprintf("vers=%s,hard,timeo=600,retrans=2,noatime", cand)
		if cand == "3" {
			opts = "vers=3,nolock,hard,timeo=600,retrans=2,noatime"
		}
		cctx, cancel := context.WithTimeout(ctx, perAttemptTimeout)
		out, err := exec.CommandContext(cctx, "mount.nfs", src, ds.Path, "-o", opts).CombinedOutput()
		cancel()
		if err == nil {
			ds.NFSActiveVersion = detectMountedNFSVersion(ds.Path, "")
			if ds.NFSActiveVersion == "" {
				ds.NFSActiveVersion = cand
			}
			return nil
		}
		lastErr = fmt.Errorf("mount NFS %s (vers=%s): %w (%s)", src, cand, err, strings.TrimSpace(string(out)))
	}
	return lastErr
}

// MountPersistedNFSDatastores mounts all saved NFS datastores during Stage 2 startup.
func (m *Manager) MountPersistedNFSDatastores(ctx context.Context) {
	m.mu.RLock()
	var nfsStores []*VMDatastore
	for _, ds := range m.datastores {
		if ds.Type == "nfs" {
			cp := *ds
			nfsStores = append(nfsStores, &cp)
		}
	}
	m.mu.RUnlock()
	for _, ds := range nfsStores {
		if err := mountNFSDatastore(ctx, ds); err != nil {
			m.appendLog("Warning", "SYSTEM", "", fmt.Sprintf("Failed to mount NFS datastore %s (%s:%s): %v", ds.Name, ds.NFSServer, ds.NFSExport, err))
		} else {
			_ = ensureDatastoreLayout(ds.Path, false)
		}
	}
}

// RemoveDatastore detaches a non-default datastore (unmounting NFS if applicable) when no VMs reference it.
func (m *Manager) RemoveDatastore(id string) error {
	return m.RemoveDatastoreWithOptions(id, false)
}

// RemoveDatastoreWithOptions detaches a datastore, supporting force removal when broken/missing.
func (m *Manager) RemoveDatastoreWithOptions(id string, force bool) error {
	return m.removeDatastoreInternal(id, false, true, force)
}

// UpsertDatastoreFromRemote creates or updates a VMM datastore synced from Control Panel -> Remote Storage.
func (m *Manager) UpsertDatastoreFromRemote(ctx context.Context, req AddDatastoreRequest) (VMDatastore, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return VMDatastore{}, errors.New("datastore id is required")
	}
	m.mu.RLock()
	_, exists := m.datastores[id]
	m.mu.RUnlock()
	if exists {
		return m.updateDatastoreInternal(ctx, id, req, false)
	}
	return m.addDatastoreInternal(ctx, req, false)
}

// RemoveDatastoreFromRemote detaches a datastore synced from Control Panel -> Remote Storage.
func (m *Manager) RemoveDatastoreFromRemote(id string, keepMounted bool) error {
	m.mu.RLock()
	_, exists := m.datastores[id]
	m.mu.RUnlock()
	if !exists {
		return nil
	}
	return m.removeDatastoreInternal(id, keepMounted, false, false)
}

func (m *Manager) removeDatastoreInternal(id string, keepMounted, notifyRemote, force bool) error {
	m.mu.Lock()
	ds, ok := m.datastores[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("datastore not found")
	}
	if ds.IsDefault {
		m.mu.Unlock()
		return errors.New("default @puq-vms datastore is managed via Control Panel -> Storage Locations")
	}
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		if v.StorageID == id {
			m.mu.Unlock()
			return fmt.Errorf("cannot remove storage %q: hosts configuration of VM %q (move VM config to another storage first)", ds.Name, v.Name)
		}
		for _, d := range v.Hardware.Disks {
			sid := d.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			if sid == id {
				m.mu.Unlock()
				return fmt.Errorf("cannot remove storage %q: hosts disk %s of VM %q", ds.Name, d.ID, v.Name)
			}
		}
		for _, u := range v.Hardware.UnusedDisks {
			sid := u.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			if sid == id {
				m.mu.Unlock()
				return fmt.Errorf("cannot remove storage %q: hosts unused disk %s of VM %q", ds.Name, u.ID, v.Name)
			}
		}
		if v.Hardware.EFIDisk != nil && v.Hardware.EFIDisk.StorageID == id {
			m.mu.Unlock()
			return fmt.Errorf("cannot remove storage %q: hosts EFI disk of VM %q", ds.Name, v.Name)
		}
		if v.Hardware.TPM != nil && v.Hardware.TPM.StorageID == id {
			m.mu.Unlock()
			return fmt.Errorf("cannot remove storage %q: hosts TPM state of VM %q", ds.Name, v.Name)
		}
	}
	pathSharedWithOtherDS := false
	if ds.Path != "" {
		cleanDSPath := filepath.Clean(ds.Path)
		for otherID, other := range m.datastores {
			if otherID != id && other != nil && other.Path != "" && filepath.Clean(other.Path) == cleanDSPath {
				pathSharedWithOtherDS = true
				break
			}
		}
	}
	if ds.Type != "pbs" && ds.Path != "" && !keepMounted && !force && !pathSharedWithOtherDS {
		if hasUnmanagedVMFilesOnDisk(ds.Path) {
			m.mu.Unlock()
			return fmt.Errorf("cannot remove storage %q: still contains VM folders or disk images on disk (inspect and move/delete them first)", ds.Name)
		}
	}
	dsCopy := *ds
	delete(m.datastores, id)
	isPBS := dsCopy.Type == "pbs"
	if _, hasPBS := m.pbsRepos[id]; hasPBS {
		isPBS = true
		delete(m.pbsRepos, id)
	}
	delete(m.secrets.PBSSecrets, id)
	delete(m.secrets.PBSEncryptKeys, id)
	if m.settings.DefaultStorageID == id {
		m.settings.DefaultStorageID = defaultVMDatastoreID
		_ = m.store.SaveSettings(m.settings)
	}
	cp := cloneDatastoresMap(m.datastores)
	var pbsCopy map[string]*PBSRepository
	if isPBS {
		pbsCopy = make(map[string]*PBSRepository, len(m.pbsRepos))
		for k, v := range m.pbsRepos {
			c := *v
			pbsCopy[k] = &c
		}
	}
	secCopy := m.secrets
	m.mu.Unlock()

	if !keepMounted && !pathSharedWithOtherDS && dsCopy.Type == "nfs" && dsCopy.Path != "" && isMountPoint(dsCopy.Path) {
		if out, uerr := exec.Command("umount", dsCopy.Path).CombinedOutput(); uerr != nil {
			m.logOperationLine("", "SYSTEM", "WARN", fmt.Sprintf("umount %s on datastore delete failed: %v (%s)", dsCopy.Path, uerr, strings.TrimSpace(string(out))))
		}
	}
	if isPBS {
		_ = m.store.SavePBS(pbsCopy)
		_ = m.store.SaveSecrets(secCopy)
	}
	if err := m.store.SaveDatastores(cp); err != nil {
		return err
	}
	if notifyRemote && (dsCopy.Type == "nfs" || dsCopy.Type == "pbs") {
		m.notifyRemoteStorageDelete(context.Background(), id)
	}
	return nil
}

func (m *Manager) notifyRemoteStorageUpsert(ctx context.Context, ds VMDatastore, pbsSecret string) {
	if m.systemHTTP == nil {
		return
	}
	payload := map[string]any{
		"id":                ds.ID,
		"name":              ds.Name,
		"type":              ds.Type,
		"enabled":           ds.Enabled,
		"server":            ds.NFSServer,
		"export":            ds.NFSExport,
		"nfs_version":       ds.NFSVersion,
		"mount_path":        ds.Path,
		"vmm_content_types": ds.ContentTypes,
	}
	if ds.Type == "pbs" {
		payload["server"] = ds.PBSServer
		payload["datastore"] = ds.PBSDatastore
		payload["namespace"] = ds.PBSNamespace
		payload["auth_id"] = ds.PBSAuthID
		payload["fingerprint"] = ds.PBSFingerprint
		payload["mount_path"] = ""
		if pbsSecret != "" {
			payload["secret"] = pbsSecret
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, "http://unix/internal/v1/remote-storage/from-vmm", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if res, derr := m.systemHTTP.Do(req); derr == nil {
		_ = res.Body.Close()
	}
}

func (m *Manager) notifyRemoteStorageDelete(ctx context.Context, id string) {
	if m.systemHTTP == nil || strings.TrimSpace(id) == "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodDelete, "http://unix/internal/v1/remote-storage/from-vmm/"+id, nil)
	if err != nil {
		return
	}
	if res, derr := m.systemHTTP.Do(req); derr == nil {
		_ = res.Body.Close()
	}
}

// ListEligibleBtrfsVolumes returns mounted storage volumes that can host a local_btrfs VM datastore.
func (m *Manager) ListEligibleBtrfsVolumes(ctx context.Context) ([]storage.StorageLocationVolumeView, error) {
	ov, err := m.fetchStorageLocations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]storage.StorageLocationVolumeView, 0, len(ov.Volumes))
	for _, v := range ov.Volumes {
		if !v.Mounted || strings.TrimSpace(v.MountPath) == "" {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

func (m *Manager) resolveVMDirLocked(cfg *VMConfig) (string, error) {
	if cfg.PathMode == "custom" || cfg.PathMode == "share" {
		if strings.TrimSpace(cfg.CustomDir) != "" {
			return ValidateVMFolderPath(cfg.CustomDir)
		}
	}
	sid := cfg.StorageID
	if sid == "" {
		sid = m.settings.DefaultStorageID
	}
	ds, ok := m.datastores[sid]
	if !ok || ds.Path == "" {
		return "", fmt.Errorf("datastore %q not configured", sid)
	}
	rel := cfg.VMDirRel
	if rel == "" {
		rel = fmt.Sprintf("vms/%s", cfg.UUID)
		cfg.VMDirRel = rel
	}
	return filepath.Join(ds.Path, rel), nil
}

// ensureVMFolderLayout creates the per-VM directory (as a Btrfs subvolume on Btrfs datastores)
// and marks disks/ as NOCOW via EnsureNOCOWDir.
func ensureVMFolderLayout(vmDir string, onBtrfs bool) error {
	parent := filepath.Dir(vmDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(vmDir); os.IsNotExist(err) {
		createdSubvol := false
		if onBtrfs {
			if exec.Command("btrfs", "subvolume", "create", vmDir).Run() == nil {
				createdSubvol = true
			}
		}
		if !createdSubvol {
			if err := os.MkdirAll(vmDir, 0o755); err != nil {
				return err
			}
		}
	}
	for _, sub := range []string{"disks", "tpm", "snapshots"} {
		p := filepath.Join(vmDir, sub)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	if onBtrfs {
		_ = storage.EnsureNOCOWDir(filepath.Join(vmDir, "disks"))
	}
	return nil
}

func (m *Manager) resolveDiskHostPathLocked(cfg *VMConfig, d VMDisk) (string, error) {
	if strings.TrimSpace(d.CustomPath) != "" {
		if ds, rel := m.findDatastoreForAbsPathLocked(d.CustomPath); ds != nil && rel != "" {
			return filepath.Join(ds.Path, filepath.FromSlash(rel)), nil
		}
		return ValidateVMFolderPath(d.CustomPath)
	}
	sid := d.StorageID
	if sid == "" {
		sid = cfg.StorageID
	}
	if sid == "" {
		sid = m.settings.DefaultStorageID
	}
	ds, ok := m.datastores[sid]
	if !ok || ds.Path == "" {
		return "", fmt.Errorf("disk %s datastore %q not found", d.ID, sid)
	}
	return filepath.Join(ds.Path, filepath.Clean(d.VolumeRef)), nil
}

// findDatastoreForAbsPathLocked returns the datastore with the longest matching root Path for absPath,
// along with the relative path inside that datastore.
func (m *Manager) findDatastoreForAbsPathLocked(absPath string) (*VMDatastore, string) {
	clean := filepath.Clean(strings.TrimSpace(absPath))
	if clean == "" || !filepath.IsAbs(clean) {
		return nil, ""
	}
	var bestDS *VMDatastore
	var bestRel string
	bestLen := -1
	for _, ds := range m.datastores {
		if ds == nil || strings.TrimSpace(ds.Path) == "" || ds.Type == "pbs" {
			continue
		}
		dsRoot := filepath.Clean(ds.Path)
		if clean == dsRoot {
			if len(dsRoot) > bestLen {
				bestDS = ds
				bestRel = ""
				bestLen = len(dsRoot)
			}
			continue
		}
		prefix := dsRoot + string(filepath.Separator)
		if strings.HasPrefix(clean, prefix) && len(dsRoot) > bestLen {
			rel, err := filepath.Rel(dsRoot, clean)
			if err == nil && !strings.HasPrefix(rel, "..") {
				bestDS = ds
				bestRel = filepath.ToSlash(filepath.Clean(rel))
				bestLen = len(dsRoot)
			}
		}
	}
	return bestDS, bestRel
}

// resolveCDROMHostPathLocked resolves a VMCDROM entry (portable storage_id + relative iso_path,
// "<storage_id>:<rel_path>" URI, or legacy absolute path) into the host filesystem path.
func (m *Manager) resolveCDROMHostPathLocked(cd VMCDROM) (string, error) {
	raw := strings.TrimSpace(cd.ISOPath)
	if raw == "" {
		return "", nil
	}
	sid := strings.TrimSpace(cd.StorageID)
	// Support compact "<storage_id>:<rel_path>" form.
	if !filepath.IsAbs(raw) && strings.Contains(raw, ":") {
		parts := strings.SplitN(raw, ":", 2)
		if parts[0] != "" && parts[1] != "" {
			if _, ok := m.datastores[parts[0]]; ok {
				sid = parts[0]
				raw = parts[1]
			}
		}
	}
	if sid != "" && !filepath.IsAbs(raw) {
		ds := m.datastores[sid]
		if ds == nil || ds.Path == "" {
			return "", fmt.Errorf("ISO datastore %q not found", sid)
		}
		cleanRel := filepath.Clean(raw)
		if strings.HasPrefix(cleanRel, "..") {
			return "", errors.New("invalid relative ISO path")
		}
		return filepath.Join(ds.Path, cleanRel), nil
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw), nil
	}
	return "", fmt.Errorf("cannot resolve ISO path %q without storage_id", cd.ISOPath)
}

// normalizePortableVMConfigLocked converts any raw host paths inside cfg into portable datastore-relative
// references (storage_id + volume_ref / iso_path) and enforces configured VMM datastores.
func (m *Manager) normalizePortableVMConfigLocked(cfg *VMConfig, rejectOutsideStorage bool) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	changed := false

	if cfg.PathMode == "" || cfg.PathMode == "custom" || cfg.PathMode == "share" {
		if strings.TrimSpace(cfg.CustomDir) != "" {
			if ds, rel := m.findDatastoreForAbsPathLocked(cfg.CustomDir); ds != nil {
				cfg.StorageID = ds.ID
				if rel != "" {
					cfg.VMDirRel = rel
				}
				cfg.CustomDir = ""
				cfg.PathMode = "datastore"
				changed = true
			} else if rejectOutsideStorage {
				return changed, errors.New("VM storage must be a configured VMM Storage pool")
			}
		} else {
			cfg.PathMode = "datastore"
			changed = true
		}
	}
	if cfg.StorageID == "" {
		if m.settings.DefaultStorageID != "" {
			cfg.StorageID = m.settings.DefaultStorageID
		} else {
			cfg.StorageID = defaultVMDatastoreID
		}
		changed = true
	}
	if cfg.PathMode == "datastore" && cfg.VMDirRel == "" && cfg.UUID != "" {
		cfg.VMDirRel = fmt.Sprintf("vms/%s", cfg.UUID)
		changed = true
	}

	normalizeDiskEntry := func(storageID, volRef, customPath *string) error {
		cp := strings.TrimSpace(*customPath)
		if cp != "" {
			if ds, rel := m.findDatastoreForAbsPathLocked(cp); ds != nil && rel != "" {
				*storageID = ds.ID
				*volRef = rel
				*customPath = ""
				changed = true
			} else if rejectOutsideStorage {
				return fmt.Errorf("disk path %q must reside inside a configured VMM Storage pool", cp)
			}
		}
		if *storageID == "" {
			*storageID = cfg.StorageID
			changed = true
		}
		if !filepath.IsAbs(*volRef) && *volRef != "" {
			clean := filepath.ToSlash(filepath.Clean(*volRef))
			if clean != *volRef {
				*volRef = clean
				changed = true
			}
		}
		return nil
	}

	for i := range cfg.Hardware.Disks {
		d := &cfg.Hardware.Disks[i]
		if err := normalizeDiskEntry(&d.StorageID, &d.VolumeRef, &d.CustomPath); err != nil {
			return changed, err
		}
	}
	for i := range cfg.Hardware.UnusedDisks {
		u := &cfg.Hardware.UnusedDisks[i]
		if err := normalizeDiskEntry(&u.StorageID, &u.VolumeRef, &u.CustomPath); err != nil {
			return changed, err
		}
	}

	for i := range cfg.Hardware.CDROMs {
		cd := &cfg.Hardware.CDROMs[i]
		raw := strings.TrimSpace(cd.ISOPath)
		if raw == "" {
			continue
		}
		if !filepath.IsAbs(raw) && strings.Contains(raw, ":") {
			parts := strings.SplitN(raw, ":", 2)
			if parts[0] != "" && parts[1] != "" {
				if _, ok := m.datastores[parts[0]]; ok {
					cd.StorageID = parts[0]
					cd.ISOPath = filepath.ToSlash(filepath.Clean(parts[1]))
					changed = true
					continue
				}
			}
		}
		if filepath.IsAbs(raw) {
			if ds, rel := m.findDatastoreForAbsPathLocked(raw); ds != nil && rel != "" {
				cd.StorageID = ds.ID
				cd.ISOPath = rel
				changed = true
			} else if rejectOutsideStorage {
				return changed, fmt.Errorf("ISO %q must be stored in or imported into a configured VMM Storage pool", filepath.Base(raw))
			}
		}
	}

	if cfg.Hardware.EFIDisk != nil && cfg.Hardware.EFIDisk.StorageID == "" {
		cfg.Hardware.EFIDisk.StorageID = cfg.StorageID
		changed = true
	}
	if cfg.Hardware.TPM != nil && cfg.Hardware.TPM.StorageID == "" {
		cfg.Hardware.TPM.StorageID = cfg.StorageID
		changed = true
	}
	for i := range cfg.Snapshots {
		s := &cfg.Snapshots[i]
		if s.StateFile != "" && filepath.IsAbs(s.StateFile) {
			if idx := strings.Index(s.StateFile, "/snapshots/"); idx >= 0 {
				s.StateFile = strings.TrimPrefix(s.StateFile[idx+1:], "/")
				changed = true
			}
		}
		for di := range s.Hardware.Disks {
			d := &s.Hardware.Disks[di]
			_ = normalizeDiskEntry(&d.StorageID, &d.VolumeRef, &d.CustomPath)
		}
		for ci := range s.Hardware.CDROMs {
			cd := &s.Hardware.CDROMs[ci]
			if filepath.IsAbs(cd.ISOPath) {
				if ds, rel := m.findDatastoreForAbsPathLocked(cd.ISOPath); ds != nil && rel != "" {
					cd.StorageID = ds.ID
					cd.ISOPath = rel
					changed = true
				}
			}
		}
	}

	return changed, nil
}

func createDiskImageFile(path, format string, sizeBytes uint64) error {
	if format == "" {
		format = "qcow2"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	_ = storage.EnsureNOCOWDir(filepath.Dir(path))
	sizeStr := strconv.FormatUint(sizeBytes, 10)
	out, err := exec.Command("qemu-img", "create", "-f", format, path, sizeStr).CombinedOutput()
	if err != nil {
		return fmt.Errorf("qemu-img create %s: %w (%s)", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ListImages scans all configured datastores' isos/, template/iso/, and images/ directories (plus root ISOs on folder/nfs stores).
func (m *Manager) ListImages() []VMImage {
	m.mu.RLock()
	stores := make([]VMDatastore, 0, len(m.datastores))
	for _, ds := range m.datastores {
		stores = append(stores, *ds)
	}
	usedByISO := make(map[string][]string)
	usedByRefs := make(map[string][]VMRef)
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		for _, cd := range v.Hardware.CDROMs {
			if cd.ISOPath == "" {
				continue
			}
			hp, err := m.resolveCDROMHostPathLocked(cd)
			if err != nil || hp == "" {
				continue
			}
			clean := filepath.Clean(hp)
			usedByISO[clean] = append(usedByISO[clean], v.Name)
			usedByRefs[clean] = append(usedByRefs[clean], VMRef{VMUUID: v.UUID, VMName: v.Name})
		}
	}
	m.mu.RUnlock()

	var out []VMImage
	seen := make(map[string]bool)
	for _, ds := range stores {
		if ds.Path == "" {
			continue
		}
		type scanSpec struct {
			sub        string
			kind       string
			filterExts bool
		}
		specs := []scanSpec{
			{"isos", "iso", false},
			{"template/iso", "iso", true},
			{"images", "disk", false},
		}
		if ds.Type == "folder" || ds.Type == "nfs" {
			specs = append(specs, scanSpec{"", "iso", true})
		}
		for _, spec := range specs {
			dir := ds.Path
			if spec.sub != "" {
				dir = filepath.Join(ds.Path, spec.sub)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				name := ent.Name()
				lowName := strings.ToLower(name)
				if strings.HasPrefix(name, ".") || strings.HasSuffix(lowName, ".part") || strings.HasSuffix(lowName, ".tmp") {
					continue
				}
				ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
				if spec.filterExts && ext != "iso" && ext != "img" {
					continue
				}
				full := filepath.Clean(filepath.Join(dir, name))
				if seen[full] {
					continue
				}
				info, err := ent.Info()
				if err != nil {
					continue
				}
				seen[full] = true
				rel := name
				if spec.sub != "" {
					rel = filepath.Join(spec.sub, name)
				}
				out = append(out, VMImage{
					ID:          ds.ID + ":" + rel,
					Name:        name,
					Kind:        spec.kind,
					StorageID:   ds.ID,
					StorageName: ds.Name,
					RelPath:     rel,
					FullPath:    full,
					Format:      ext,
					SizeBytes:   uint64(info.Size()),
					UsedByVMs:   usedByISO[full],
					UsedBy:      usedByRefs[full],
					CreatedAt:   info.ModTime().UTC().Format(time.RFC3339),
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		if out[i].StorageID != out[j].StorageID {
			return out[i].StorageID < out[j].StorageID
		}
		return out[i].FullPath < out[j].FullPath
	})
	return out
}

func (m *Manager) syncPBSReposToDatastoresLocked() {
	for id, repo := range m.pbsRepos {
		if _, ok := m.datastores[id]; ok {
			continue
		}
		m.datastores[id] = &VMDatastore{
			ID:             id,
			Name:           repo.Name,
			Type:           "pbs",
			Scope:          "shared",
			NodeID:         m.nodeID,
			NodeName:       m.nodeID,
			Enabled:        true,
			ContentTypes:   []string{"backup"},
			PBSServer:      repo.Server,
			PBSDatastore:   repo.Datastore,
			PBSNamespace:   repo.Namespace,
			PBSAuthID:      repo.AuthID,
			PBSFingerprint: repo.Fingerprint,
			PBSEncrypt:     repo.Encrypt,
			Status:         "healthy",
			Mounted:        true,
			CreatedAt:      repo.CreatedAt,
		}
	}
}

// InspectDatastoreContents returns all VM disks, ISOs, and backups stored inside a datastore (Req #14).
func (m *Manager) InspectDatastoreContents(ctx context.Context, id string) (VMDatastoreContents, error) {
	stores := m.ListDatastores(ctx)
	var target *VMDatastore
	for i := range stores {
		if stores[i].ID == id {
			cp := stores[i]
			target = &cp
			break
		}
	}
	if target == nil {
		return VMDatastoreContents{}, errors.New("datastore not found")
	}

	res := VMDatastoreContents{
		Datastore: *target,
		VMs:       []VMDatastoreVMItem{},
		Disks:     []VMDatastoreDiskItem{},
		ISOs:      []VMImage{},
		Backups:   []VMBackupRecord{},
	}

	// 1. Collect VM configs & disks referencing this datastore (by ID or backing filesystem path)
	seenPaths := map[string]bool{}
	targetRoot := ""
	if strings.TrimSpace(target.Path) != "" {
		targetRoot = filepath.Clean(target.Path)
	}
	pathWithinTarget := func(p string) bool {
		if targetRoot == "" || strings.TrimSpace(p) == "" {
			return false
		}
		clean := filepath.Clean(p)
		return clean == targetRoot || strings.HasPrefix(clean, targetRoot+string(os.PathSeparator))
	}
	m.mu.RLock()
	vmsCopy := make([]*VMConfig, 0, len(m.vms))
	vmDirsByUUID := make(map[string]string, len(m.vms))
	allDiskPathsByKey := make(map[string]string)
	for _, v := range m.vms {
		vmsCopy = append(vmsCopy, cloneVMConfig(v))
		if v == nil {
			continue
		}
		if vdir, verr := m.resolveVMDirLocked(v); verr == nil && vdir != "" {
			vmDirsByUUID[v.UUID] = filepath.Clean(vdir)
		}
		for _, d := range v.Hardware.Disks {
			if hp, herr := m.resolveDiskHostPathLocked(v, d); herr == nil && hp != "" {
				cleanHP := filepath.Clean(hp)
				allDiskPathsByKey[v.UUID+":d:"+d.ID] = cleanHP
				seenPaths[cleanHP] = true
			}
		}
		for _, u := range v.Hardware.UnusedDisks {
			if hp, herr := m.resolveDiskHostPathLocked(v, VMDisk{ID: u.ID, StorageID: u.StorageID, VolumeRef: u.VolumeRef, CustomPath: u.CustomPath}); herr == nil && hp != "" {
				cleanHP := filepath.Clean(hp)
				allDiskPathsByKey[v.UUID+":u:"+u.ID] = cleanHP
				seenPaths[cleanHP] = true
			}
		}
	}
	sort.Slice(vmsCopy, func(i, j int) bool {
		li, lj := strings.ToLower(vmsCopy[i].Name), strings.ToLower(vmsCopy[j].Name)
		if li != lj {
			return li < lj
		}
		return vmsCopy[i].UUID < vmsCopy[j].UUID
	})
	usedByISO := make(map[string][]string)
	usedByRefs := make(map[string][]VMRef)
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		for _, cd := range v.Hardware.CDROMs {
			if cd.ISOPath == "" {
				continue
			}
			if hp, herr := m.resolveCDROMHostPathLocked(cd); herr == nil && hp != "" {
				clean := filepath.Clean(hp)
				usedByISO[clean] = append(usedByISO[clean], v.Name)
				usedByRefs[clean] = append(usedByRefs[clean], VMRef{VMUUID: v.UUID, VMName: v.Name})
			}
		}
	}
	m.mu.RUnlock()

	for _, v := range vmsCopy {
		powerSt := "stopped"
		m.runMu.RLock()
		if rs := m.running[v.UUID]; rs != nil {
			powerSt = rs.Status
		}
		m.runMu.RUnlock()
		_, stStr := m.effectiveVMLockAndStatus(v, powerSt)

		vmOnStore := v.StorageID == id || pathWithinTarget(vmDirsByUUID[v.UUID])
		if vmOnStore {
			disksOnStore := 0
			var totalDiskBytes uint64
			for _, d := range v.Hardware.Disks {
				sid := d.StorageID
				if sid == "" {
					sid = v.StorageID
				}
				hp := allDiskPathsByKey[v.UUID+":d:"+d.ID]
				if sid == id || pathWithinTarget(hp) {
					disksOnStore++
				}
				totalDiskBytes += d.SizeBytes
			}
			res.VMs = append(res.VMs, VMDatastoreVMItem{
				VMUUID:         v.UUID,
				VMName:         v.Name,
				VMStatus:       stStr,
				DisksOnStore:   disksOnStore,
				TotalDisks:     len(v.Hardware.Disks),
				TotalDiskBytes: totalDiskBytes,
				BIOS:           v.Hardware.BIOS,
				HasTPM:         v.Hardware.TPM != nil,
			})
		}

		for _, d := range v.Hardware.Disks {
			sid := d.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			hp := allDiskPathsByKey[v.UUID+":d:"+d.ID]
			if sid != id && !pathWithinTarget(hp) {
				continue
			}
			if hp == "" {
				continue
			}
			seenPaths[hp] = true
			actual := uint64(0)
			if fi, serr := os.Stat(hp); serr == nil {
				if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys.Blocks > 0 {
					actual = uint64(sys.Blocks) * 512
				} else {
					actual = uint64(fi.Size())
				}
			}
			res.Disks = append(res.Disks, VMDatastoreDiskItem{
				VMUUID:           v.UUID,
				VMName:           v.Name,
				VMStatus:         stStr,
				DiskID:           d.ID,
				RawDiskID:        d.ID,
				DiskUUID:         d.DiskUUID,
				FileName:         filepath.Base(hp),
				FilePath:         hp,
				Format:           d.Format,
				ProvisionedBytes: d.SizeBytes,
				ActualBytes:      actual,
			})
		}
		for _, u := range v.Hardware.UnusedDisks {
			sid := u.StorageID
			if sid == "" {
				sid = v.StorageID
			}
			hp := allDiskPathsByKey[v.UUID+":u:"+u.ID]
			if sid != id && !pathWithinTarget(hp) {
				continue
			}
			if hp == "" {
				continue
			}
			seenPaths[hp] = true
			actual := uint64(0)
			if fi, serr := os.Stat(hp); serr == nil {
				if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys.Blocks > 0 {
					actual = uint64(sys.Blocks) * 512
				} else {
					actual = uint64(fi.Size())
				}
			}
			res.Disks = append(res.Disks, VMDatastoreDiskItem{
				VMUUID:           v.UUID,
				VMName:           v.Name,
				VMStatus:         stStr,
				DiskID:           u.ID + " (unused)",
				RawDiskID:        u.ID,
				DiskUUID:         u.DiskUUID,
				IsUnused:         true,
				FileName:         filepath.Base(hp),
				FilePath:         hp,
				Format:           u.Format,
				ProvisionedBytes: u.SizeBytes,
				ActualBytes:      actual,
			})
		}
	}

	// Also scan unattached/orphan disk images in images/ and vms/*/disks/
	if target.Path != "" {
		scanOrphanDisks := func(dir string) {
			ents, err := os.ReadDir(dir)
			if err != nil {
				return
			}
			for _, ent := range ents {
				if ent.IsDir() {
					continue
				}
				low := strings.ToLower(ent.Name())
				if strings.HasPrefix(ent.Name(), ".") || strings.HasSuffix(low, ".part") || strings.HasSuffix(low, ".tmp") {
					continue
				}
				if !strings.HasSuffix(low, ".qcow2") && !strings.HasSuffix(low, ".raw") && !strings.HasSuffix(low, ".img") {
					continue
				}
				fp := filepath.Join(dir, ent.Name())
				if seenPaths[fp] || m.isInFlightPath(fp) {
					continue
				}
				fi, err := ent.Info()
				if err != nil {
					continue
				}
				actual := uint64(fi.Size())
				if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys.Blocks > 0 {
					actual = uint64(sys.Blocks) * 512
				}
				res.Disks = append(res.Disks, VMDatastoreDiskItem{
					FileName:         ent.Name(),
					FilePath:         fp,
					Format:           strings.TrimPrefix(strings.ToLower(filepath.Ext(ent.Name())), "."),
					ProvisionedBytes: uint64(fi.Size()),
					ActualBytes:      actual,
					Orphan:           true,
				})
			}
		}
		scanOrphanDisks(filepath.Join(target.Path, "images"))
		if vmDirs, err := os.ReadDir(filepath.Join(target.Path, "vms")); err == nil {
			for _, vmEnt := range vmDirs {
				if vmEnt.IsDir() {
					scanOrphanDisks(filepath.Join(target.Path, "vms", vmEnt.Name(), "disks"))
				}
			}
		}

		// 2. ISOs
		isoDir := filepath.Join(target.Path, "isos")
		if ents, err := os.ReadDir(isoDir); err == nil {
			for _, ent := range ents {
				if ent.IsDir() {
					continue
				}
				lowName := strings.ToLower(ent.Name())
				if strings.HasPrefix(ent.Name(), ".") || strings.HasSuffix(lowName, ".part") || strings.HasSuffix(lowName, ".tmp") {
					continue
				}
				fi, err := ent.Info()
				if err != nil {
					continue
				}
				rel := filepath.Join("isos", ent.Name())
				full := filepath.Join(isoDir, ent.Name())
				res.ISOs = append(res.ISOs, VMImage{
					ID:          target.ID + ":" + rel,
					Name:        ent.Name(),
					Kind:        "iso",
					StorageID:   target.ID,
					StorageName: target.Name,
					RelPath:     rel,
					FullPath:    full,
					Format:      strings.TrimPrefix(strings.ToLower(filepath.Ext(ent.Name())), "."),
					SizeBytes:   uint64(fi.Size()),
					UsedByVMs:   usedByISO[full],
					UsedBy:      usedByRefs[full],
					CreatedAt:   fi.ModTime().UTC().Format(time.RFC3339),
				})
			}
		}
	}

	sort.Slice(res.VMs, func(i, j int) bool {
		li, lj := strings.ToLower(res.VMs[i].VMName), strings.ToLower(res.VMs[j].VMName)
		if li != lj {
			return li < lj
		}
		return res.VMs[i].VMUUID < res.VMs[j].VMUUID
	})
	sort.Slice(res.Disks, func(i, j int) bool {
		if res.Disks[i].Orphan != res.Disks[j].Orphan {
			return !res.Disks[i].Orphan
		}
		vni, vnj := strings.ToLower(res.Disks[i].VMName), strings.ToLower(res.Disks[j].VMName)
		if vni != vnj {
			return vni < vnj
		}
		if res.Disks[i].IsUnused != res.Disks[j].IsUnused {
			return !res.Disks[i].IsUnused
		}
		if res.Disks[i].RawDiskID != res.Disks[j].RawDiskID {
			return res.Disks[i].RawDiskID < res.Disks[j].RawDiskID
		}
		fni, fnj := strings.ToLower(res.Disks[i].FileName), strings.ToLower(res.Disks[j].FileName)
		if fni != fnj {
			return fni < fnj
		}
		return res.Disks[i].FilePath < res.Disks[j].FilePath
	})
	sort.Slice(res.ISOs, func(i, j int) bool {
		li, lj := strings.ToLower(res.ISOs[i].Name), strings.ToLower(res.ISOs[j].Name)
		if li != lj {
			return li < lj
		}
		return res.ISOs[i].FullPath < res.ISOs[j].FullPath
	})

	// 3. Backups
	res.Backups = m.ListVMBackupsForStore(ctx, id, "")
	return res, nil
}

func (m *Manager) pbsClientBinaryPath(ctx context.Context) string {
	if bin := pbsclient.FindInstalledBinary(""); bin != "" {
		return bin
	}
	st := m.GetPBSClientStatus(ctx)
	return st.InstallPath
}

func toRemotePBSConfig(ds VMDatastore) remotestorage.Config {
	return remotestorage.Config{
		ID:          ds.ID,
		Name:        ds.Name,
		Type:        remotestorage.TypePBS,
		Enabled:     ds.Enabled,
		Server:      ds.PBSServer,
		Datastore:   ds.PBSDatastore,
		Namespace:   ds.PBSNamespace,
		AuthID:      ds.PBSAuthID,
		Fingerprint: ds.PBSFingerprint,
	}
}

func (m *Manager) queryPBSUsageBatch(ctx context.Context, targets []VMDatastore) map[string]remotestorage.Usage {
	out := make(map[string]remotestorage.Usage, len(targets))
	if len(targets) > 0 && pbsclient.FindInstalledBinary("") == "" {
		if m.pbsAutoInstallActive.CompareAndSwap(false, true) {
			go func() {
				defer m.pbsAutoInstallActive.Store(false)
				bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				_, _ = m.EnsurePBSClient(bgCtx)
			}()
		}
	}
	prov := providers.PBSProvider{ResolveBinary: m.pbsClientBinaryPath}
	for _, ds := range targets {
		m.mu.RLock()
		secret := m.secrets.PBSSecrets[ds.ID]
		m.mu.RUnlock()
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		u, _ := prov.Usage(cctx, toRemotePBSConfig(ds), secret)
		cancel()
		out[ds.ID] = u
	}
	return out
}

// requireDatastoreOnlineLocked checks that storageID is enabled and (if NFS) actively mounted.
func (m *Manager) requireDatastoreOnlineLocked(storageID string) error {
	id := strings.TrimSpace(storageID)
	if id == "" {
		return nil
	}
	ds, ok := m.datastores[id]
	if !ok || ds == nil {
		return fmt.Errorf("datastore %q not found", id)
	}
	if !ds.Enabled && len(ds.ContentTypes) > 0 {
		return fmt.Errorf("datastore %q is disabled", ds.Name)
	}
	if ds.Type == "nfs" && ds.Path != "" {
		if _, mounted := remotestorage.IsMountPoint(ds.Path); !mounted {
			return fmt.Errorf("NFS datastore %q is offline (not mounted)", ds.Name)
		}
	}
	return nil
}

// deduplicateDatastoresByPath consolidates duplicate non-PBS datastores that point to the exact same host Path.
func (m *Manager) deduplicateDatastoresByPath() {
	m.mu.Lock()
	byPath := make(map[string][]*VMDatastore)
	for _, ds := range m.datastores {
		if ds == nil || ds.Type == "pbs" || strings.TrimSpace(ds.Path) == "" {
			continue
		}
		clean := filepath.Clean(ds.Path)
		byPath[clean] = append(byPath[clean], ds)
	}

	refCounts := make(map[string]int)
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		if v.StorageID != "" {
			refCounts[v.StorageID]++
		}
		for _, d := range v.Hardware.Disks {
			if d.StorageID != "" {
				refCounts[d.StorageID]++
			}
		}
		for _, u := range v.Hardware.UnusedDisks {
			if u.StorageID != "" {
				refCounts[u.StorageID]++
			}
		}
	}

	aliasToCanonical := make(map[string]string)
	for _, group := range byPath {
		if len(group) < 2 {
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			a, b := group[i], group[j]
			if a.IsDefault != b.IsDefault {
				return a.IsDefault
			}
			aDef := a.ID == m.settings.DefaultStorageID
			bDef := b.ID == m.settings.DefaultStorageID
			if aDef != bDef {
				return aDef
			}
			if refCounts[a.ID] != refCounts[b.ID] {
				return refCounts[a.ID] > refCounts[b.ID]
			}
			if a.CreatedAt != b.CreatedAt && a.CreatedAt != "" && b.CreatedAt != "" {
				return a.CreatedAt < b.CreatedAt
			}
			return a.ID < b.ID
		})
		canonical := group[0].ID
		for _, dup := range group[1:] {
			aliasToCanonical[dup.ID] = canonical
		}
	}
	if len(aliasToCanonical) == 0 {
		m.mu.Unlock()
		return
	}

	rewriteID := func(sid *string) bool {
		if sid == nil || *sid == "" {
			return false
		}
		if canon, ok := aliasToCanonical[*sid]; ok {
			*sid = canon
			return true
		}
		return false
	}

	type vmFolderWrite struct {
		vmDir string
		cfg   *VMConfig
	}
	var folderWrites []vmFolderWrite
	vmsChanged := false
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		changed := rewriteID(&v.StorageID)
		for i := range v.Hardware.Disks {
			if rewriteID(&v.Hardware.Disks[i].StorageID) {
				changed = true
			}
		}
		for i := range v.Hardware.UnusedDisks {
			if rewriteID(&v.Hardware.UnusedDisks[i].StorageID) {
				changed = true
			}
		}
		for i := range v.Hardware.CDROMs {
			if rewriteID(&v.Hardware.CDROMs[i].StorageID) {
				changed = true
			}
		}
		if v.Hardware.EFIDisk != nil && rewriteID(&v.Hardware.EFIDisk.StorageID) {
			changed = true
		}
		if v.Hardware.TPM != nil && rewriteID(&v.Hardware.TPM.StorageID) {
			changed = true
		}
		if v.Hardware.CloudInit != nil && rewriteID(&v.Hardware.CloudInit.StorageID) {
			changed = true
		}
		for si := range v.Snapshots {
			s := &v.Snapshots[si]
			for di := range s.Hardware.Disks {
				if rewriteID(&s.Hardware.Disks[di].StorageID) {
					changed = true
				}
			}
			for ci := range s.Hardware.CDROMs {
				if rewriteID(&s.Hardware.CDROMs[ci].StorageID) {
					changed = true
				}
			}
		}
		if changed {
			v.Generation++
			vmsChanged = true
			if dir, err := m.resolveVMDirLocked(v); err == nil && dir != "" {
				folderWrites = append(folderWrites, vmFolderWrite{vmDir: dir, cfg: cloneVMConfig(v)})
			}
		}
	}

	settingsChanged := false
	if canon, ok := aliasToCanonical[m.settings.DefaultStorageID]; ok {
		m.settings.DefaultStorageID = canon
		settingsChanged = true
	}

	jobsChanged := false
	for _, job := range m.backupJobs {
		if job != nil && rewriteID(&job.StorageID) {
			jobsChanged = true
		}
	}

	removedIDs := make([]string, 0, len(aliasToCanonical))
	for dupID := range aliasToCanonical {
		delete(m.datastores, dupID)
		removedIDs = append(removedIDs, dupID)
	}
	sort.Strings(removedIDs)

	dsCopy := cloneDatastoresMap(m.datastores)
	var vmsCopy map[string]*VMConfig
	if vmsChanged {
		vmsCopy = cloneVMsMap(m.vms)
	}
	settingsCopy := m.settings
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

	_ = m.store.SaveDatastores(dsCopy)
	if vmsChanged {
		_ = m.store.SaveVMs(vmsCopy)
	}
	for _, fw := range folderWrites {
		_ = m.store.WriteFolderVMConfig(fw.vmDir, fw.cfg)
	}
	if settingsChanged {
		_ = m.store.SaveSettings(settingsCopy)
	}
	if jobsChanged {
		_ = m.store.SaveBackupJobs(jobsCopy)
	}
	m.appendLog("Warning", "SYSTEM", "", fmt.Sprintf("Consolidated %d duplicate path storage pool(s): %s.", len(removedIDs), strings.Join(removedIDs, ", ")))
}
