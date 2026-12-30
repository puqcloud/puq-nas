// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
)

const (
	storageLocationsVaultFile = "storage-locations.json"
	migrationReserveBytes     = uint64(256 * 1024 * 1024)
	migrationMaxHistory       = 20
	migrationStatusRunning    = "running"
	migrationStatusCompleted  = "completed"
	migrationStatusFailed     = "failed"
	migrationStatusCancelled  = "cancelled"
	migrationPhasePreparing   = "preparing"
	migrationPhaseCopying     = "copying"
	migrationPhaseVerifying   = "verifying"
	migrationPhaseSwitching   = "switching"
	migrationPhaseCleanup     = "cleanup"
	migrationPhaseCompleted   = "completed"
	migrationPhaseFailed      = "failed"
	migrationPhaseCancelled   = "cancelled"
	migrationCopyBufferSize   = 256 * 1024
	migrationEmitMinInterval  = 500 * time.Millisecond
)

const (
	RoleUserHome     = "user_home"
	RoleSystemApps   = "system_apps"
	RoleDefaultApps  = "default_apps"
	RoleDockerEngine    = "docker_engine"
	RoleSystemLogs      = "system_logs"
	RoleTempStorage     = "temp_storage"
	RoleVirtualMachines = "virtual_machines"

	systemLogsSymlinkPath = "/var/log/puqnas-store"
)

// ErrSystemLocationsAssigned indicates a volume or pool hosts active system storage roles.
var ErrSystemLocationsAssigned = errors.New("system storage locations are still assigned")

// SystemLocationWarning reports an unconfigured or degraded/offline system storage role.
type SystemLocationWarning struct {
	Role       string `json:"role"`
	Label      string `json:"label"`
	Subvolume  string `json:"subvolume"`
	Severity   string `json:"severity"`
	Status     string `json:"status"`
	VolumeID   string `json:"volume_id,omitempty"`
	VolumeName string `json:"volume_name,omitempty"`
	Message    string `json:"message"`
}

type roleSpec struct {
	Role        string
	Label       string
	Description string
	Subvolume   string
}

var storageRoleSpecs = []roleSpec{
	{
		Role:        RoleUserHome,
		Label:       "User Home",
		Description: "Encrypted Btrfs subvolume storing user home directories (@homes).",
		Subvolume:   "@homes",
	},
	{
		Role:        RoleSystemApps,
		Label:       "System Applications",
		Description: "Volume for system components, hardware drivers, and system runtime packages (@puq-system).",
		Subvolume:   "@puq-system",
	},
	{
		Role:        RoleDefaultApps,
		Label:       "Default Applications",
		Description: "Default volume for PUQ Apps and container data stacks (@puq-apps).",
		Subvolume:   "@puq-apps",
	},
	{
		Role:        RoleDockerEngine,
		Label:       "Docker Engine",
		Description: "Encrypted Btrfs subvolume storing Docker Engine images, container layers, and runtime state (@puq-docker).",
		Subvolume:   "@puq-docker",
	},
	{
		Role:        RoleSystemLogs,
		Label:       "System Logs",
		Description: "Encrypted Btrfs subvolume storing rotated system, service, application, and Docker logs (@puq-logs).",
		Subvolume:   "@puq-logs",
	},
	{
		Role:        RoleTempStorage,
		Label:       "Temporary Storage",
		Description: "Encrypted Btrfs subvolume for driver downloads, kernel module compilation, update staging, and temporary package extraction (@puq-temp).",
		Subvolume:   "@puq-temp",
	},
	{
		Role:        RoleVirtualMachines,
		Label:       "Virtual Machines",
		Description: "Encrypted Btrfs subvolume for KVM virtual machine configurations, disks, and snapshots (@puq-vms).",
		Subvolume:   "@puq-vms",
	},
}

func lookupRoleSpec(role string) (roleSpec, bool) {
	for _, spec := range storageRoleSpecs {
		if spec.Role == role {
			return spec, true
		}
	}
	return roleSpec{}, false
}

// StorageLocationsConfig persists centralized role-to-volume assignments and migration history in vault.luks.
type StorageLocationsConfig struct {
	Roles           map[string]string         `json:"roles"`
	UserHomeEnabled bool                      `json:"user_home_enabled"`
	History         []LocationMigrationRecord `json:"history,omitempty"`
}

// LocationMigrationRecord captures a finished, failed, or cancelled migration.
type LocationMigrationRecord struct {
	ID               string `json:"id"`
	Role             string `json:"role"`
	RoleLabel        string `json:"role_label"`
	SourceVolumeID   string `json:"source_volume_id"`
	SourceVolumeName string `json:"source_volume_name"`
	TargetVolumeID   string `json:"target_volume_id"`
	TargetVolumeName string `json:"target_volume_name"`
	Status           string `json:"status"`
	BytesTransferred uint64 `json:"bytes_transferred"`
	StartedAt        string `json:"started_at"`
	FinishedAt       string `json:"finished_at"`
	DurationMs       int64  `json:"duration_ms"`
	Error            string `json:"error,omitempty"`
	CleanupWarning   string `json:"cleanup_warning,omitempty"`
}

// StorageLocationRoleView describes the resolved status and path of one storage role.
type StorageLocationRoleView struct {
	Role            string `json:"role"`
	Label           string `json:"label"`
	Description     string `json:"description"`
	Subvolume       string `json:"subvolume"`
	VolumeID        string `json:"volume_id,omitempty"`
	VolumeName      string `json:"volume_name,omitempty"`
	MountPath       string `json:"mount_path,omitempty"`
	FullPath        string `json:"full_path,omitempty"`
	UsedBytes       uint64 `json:"used_bytes"`
	FreeBytes       uint64 `json:"free_bytes"`
	Status          string `json:"status"`
	UserHomeEnabled bool   `json:"user_home_enabled,omitempty"`
}

// StorageLocationVolumeView describes a volume and its eligibility for hosting roles or receiving migrations.
type StorageLocationVolumeView struct {
	VolumeID         string   `json:"volume_id"`
	Name             string   `json:"name"`
	PoolID           string   `json:"pool_id"`
	PoolName         string   `json:"pool_name"`
	MountPath        string   `json:"mount_path"`
	FSType           string   `json:"fs_type"`
	Encryption       string   `json:"encryption"`
	Mounted          bool     `json:"mounted"`
	HealthStatus     string   `json:"health_status"`
	HasSSDCache      bool     `json:"has_ssd_cache"`
	CacheMode        string   `json:"cache_mode,omitempty"`
	TotalBytes       uint64   `json:"total_bytes"`
	UsedBytes        uint64   `json:"used_bytes"`
	FreeBytes        uint64   `json:"free_bytes"`
	AssignedRoles    []string `json:"assigned_roles,omitempty"`
	Eligible         bool     `json:"eligible"`
	IneligibleReason string   `json:"ineligible_reason,omitempty"`
}

// LocationMigrationJob tracks an active or just-finished background storage location migration.
type LocationMigrationJob struct {
	ID               string   `json:"id"`
	Role             string   `json:"role"`
	RoleLabel        string   `json:"role_label"`
	Subvolume        string   `json:"subvolume"`
	SourceVolumeID   string   `json:"source_volume_id"`
	SourceVolumeName string   `json:"source_volume_name"`
	SourcePath       string   `json:"source_path"`
	TargetVolumeID   string   `json:"target_volume_id"`
	TargetVolumeName string   `json:"target_volume_name"`
	TargetPath       string   `json:"target_path"`
	Phase            string   `json:"phase"`
	Status           string   `json:"status"`
	Percent          float64  `json:"percent"`
	BytesCopied      uint64   `json:"bytes_copied"`
	TotalBytes       uint64   `json:"total_bytes"`
	FilesCopied      int64    `json:"files_copied"`
	TotalFiles       int64    `json:"total_files"`
	SpeedBytesPerSec uint64   `json:"speed_bytes_per_sec"`
	ETASeconds       int64    `json:"eta_seconds"`
	StartedAt        string   `json:"started_at"`
	FinishedAt       string   `json:"finished_at,omitempty"`
	DurationMs       int64    `json:"duration_ms,omitempty"`
	Error            string   `json:"error,omitempty"`
	CleanupWarning   string   `json:"cleanup_warning,omitempty"`
	CanCancel        bool     `json:"can_cancel"`
	Logs             []string `json:"logs,omitempty"`
}

// StorageLocationsOverview returns all roles, available volumes, active migration, and history.
type StorageLocationsOverview struct {
	Roles           []StorageLocationRoleView   `json:"roles"`
	Volumes         []StorageLocationVolumeView `json:"volumes"`
	UserHomeEnabled bool                        `json:"user_home_enabled"`
	ActiveMigration *LocationMigrationJob       `json:"active_migration,omitempty"`
	History         []LocationMigrationRecord   `json:"history"`
}

func (m *Manager) loadLocationsConfig() (StorageLocationsConfig, error) {
	if m.rt == nil {
		return StorageLocationsConfig{Roles: map[string]string{}}, errors.New("runtime manager unavailable")
	}
	data, err := m.rt.ReadVaultFile(storageLocationsVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return StorageLocationsConfig{Roles: map[string]string{}, History: []LocationMigrationRecord{}}, nil
		}
		return StorageLocationsConfig{Roles: map[string]string{}}, err
	}
	var cfg StorageLocationsConfig
	if len(data) > 0 {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return StorageLocationsConfig{Roles: map[string]string{}}, fmt.Errorf("parse %s: %w", storageLocationsVaultFile, err)
		}
	}
	if cfg.Roles == nil {
		cfg.Roles = map[string]string{}
	}
	if cfg.History == nil {
		cfg.History = []LocationMigrationRecord{}
	}
	return cfg, nil
}

func (m *Manager) saveLocationsConfig(cfg StorageLocationsConfig) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	if cfg.Roles == nil {
		cfg.Roles = map[string]string{}
	}
	if len(cfg.History) > migrationMaxHistory {
		cfg.History = cfg.History[:migrationMaxHistory]
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := m.rt.WriteVaultFile(storageLocationsVaultFile, data); err != nil {
		return err
	}
	m.InvalidateOverviewCache()
	return nil
}

func ensureTempStorageLayout(roleDir string) {
	if strings.TrimSpace(roleDir) == "" {
		return
	}
	for _, sub := range []string{"downloads", "driver-builds", "apps-staging"} {
		_ = os.MkdirAll(filepath.Join(roleDir, sub), 0o755)
	}
}

// ResolveConfiguredRoleDir returns the active host directory for a configured and mounted storage location role.
func (m *Manager) ResolveConfiguredRoleDir(role string) (string, error) {
	spec, ok := lookupRoleSpec(role)
	if !ok {
		return "", os.ErrNotExist
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return "", err
	}
	vid := strings.TrimSpace(cfg.Roles[role])
	if vid == "" {
		return "", os.ErrNotExist
	}
	ov, err := m.OverviewCached(context.Background())
	if err != nil {
		return "", err
	}
	for _, v := range ov.Volumes {
		if v.ID == vid && v.Mounted && v.MountPath != "" && v.PoolHealthStatus != "crashed" {
			if role == RoleUserHome && !cfg.UserHomeEnabled {
				return "", os.ErrNotExist
			}
			fullPath := filepath.Join(filepath.Clean(v.MountPath), spec.Subvolume)
			if role == RoleTempStorage {
				ensureTempStorageLayout(fullPath)
			}
			return fullPath, nil
		}
	}
	return "", os.ErrNotExist
}

func ensureRoleDir(mountPath, subvol string) (string, error) {
	if strings.TrimSpace(mountPath) == "" {
		return "", errors.New("mount path is empty")
	}
	target := filepath.Join(filepath.Clean(mountPath), subvol)
	if info, err := os.Stat(target); err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("%s exists and is not a directory", target)
		}
		return target, nil
	}
	if err := runCmd("", nil, "btrfs", "subvolume", "create", target); err == nil {
		return target, nil
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", fmt.Errorf("create role directory %s: %w", target, err)
	}
	return target, nil
}

func unmountSubtreeMounts(rootPath string, includeRoot bool, allowLazyFallback bool) error {
	cleanRoot := filepath.Clean(strings.TrimSpace(rootPath))
	if cleanRoot == "" || cleanRoot == "/" {
		return nil
	}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return nil
	}
	var targets []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		mnt := filepath.Clean(fields[1])
		if (includeRoot && mnt == cleanRoot) || strings.HasPrefix(mnt, cleanRoot+"/") {
			targets = append(targets, mnt)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	// Deepest mount points first so nested bind mounts detach before parents.
	for i := 0; i < len(targets); i++ {
		for j := i + 1; j < len(targets); j++ {
			if len(targets[j]) > len(targets[i]) || (len(targets[j]) == len(targets[i]) && targets[j] > targets[i]) {
				targets[i], targets[j] = targets[j], targets[i]
			}
		}
	}
	for _, mnt := range targets {
		if allowLazyFallback {
			if err := runCmdTimeout(3*time.Second, "", nil, "umount", mnt); err != nil {
				_ = runCmdTimeout(5*time.Second, "", nil, "umount", "-l", mnt)
			}
			continue
		}
		unmounted := false
		var lastErr error
		for attempt := 0; attempt < 5; attempt++ {
			if err := runCmdTimeout(5*time.Second, "", nil, "umount", mnt); err == nil {
				unmounted = true
				break
			} else {
				lastErr = err
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !unmounted {
			return fmt.Errorf("unmount %s: %w", mnt, lastErr)
		}
	}
	return nil
}

func removeRoleDir(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	_ = unmountSubtreeMounts(path, true, true)
	if err := runCmd("", nil, "btrfs", "subvolume", "delete", path); err == nil {
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			return nil
		}
	}
	return os.RemoveAll(path)
}

func dirUsage(root string) (totalBytes uint64, totalFiles int64, err error) {
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	if !info.IsDir() {
		return uint64(info.Size()), 1, nil
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		totalFiles++
		if d.Type()&os.ModeSymlink != 0 || d.IsDir() || d.Type()&(os.ModeSocket|os.ModeNamedPipe|os.ModeDevice|os.ModeCharDevice) != 0 {
			return nil
		}
		fi, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		totalBytes += uint64(fi.Size())
		return nil
	})
	return totalBytes, totalFiles, err
}

type roleUsageCacheEntry struct {
	bytes      uint64
	updated    time.Time
	refreshing bool
}

var roleUsageCache = struct {
	mu      sync.Mutex
	entries map[string]*roleUsageCacheEntry
}{entries: make(map[string]*roleUsageCacheEntry)}

// roleDirUsageCached returns a cached directory size and refreshes it asynchronously
// so StorageLocationsOverview stays fast even for large Docker/app directories.
func roleDirUsageCached(path string) uint64 {
	if strings.TrimSpace(path) == "" {
		return 0
	}
	now := time.Now()
	roleUsageCache.mu.Lock()
	entry := roleUsageCache.entries[path]
	if entry == nil {
		entry = &roleUsageCacheEntry{}
		roleUsageCache.entries[path] = entry
	}
	cold := entry.updated.IsZero()
	var doneCh chan struct{}
	if !entry.refreshing && (cold || now.Sub(entry.updated) > 30*time.Second) {
		entry.refreshing = true
		doneCh = make(chan struct{})
		go func(ch chan struct{}) {
			defer close(ch)
			used, _, err := dirUsage(path)
			roleUsageCache.mu.Lock()
			if cur := roleUsageCache.entries[path]; cur != nil {
				if err == nil {
					cur.bytes = used
				}
				cur.updated = time.Now()
				cur.refreshing = false
			}
			roleUsageCache.mu.Unlock()
		}(doneCh)
	}
	used := entry.bytes
	roleUsageCache.mu.Unlock()

	if cold && doneCh != nil {
		select {
		case <-doneCh:
			roleUsageCache.mu.Lock()
			if cur := roleUsageCache.entries[path]; cur != nil {
				used = cur.bytes
			}
			roleUsageCache.mu.Unlock()
		case <-time.After(120 * time.Millisecond):
		}
	}
	return used
}

func isMountReadOnly(mountPath string) bool {
	if strings.TrimSpace(mountPath) == "" {
		return false
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(mountPath, &st); err != nil {
		return false
	}
	const stRdonly = 0x0001
	return (st.Flags & stRdonly) != 0
}

func isVolumeCriticallyFull(totalBytes, freeBytes uint64) bool {
	if totalBytes == 0 {
		return false
	}
	return freeBytes == 0 || (freeBytes*100)/totalBytes < 5
}

// CheckVolumeWriteReserve rejects non-critical bulk writes when a volume drops below 5% free space.
func (m *Manager) CheckVolumeWriteReserve(volID string, requiredBytes uint64) error {
	ov, err := m.OverviewCached(context.Background())
	if err != nil {
		return nil
	}
	for _, v := range ov.Volumes {
		if v.ID != volID {
			continue
		}
		if !v.Mounted || v.TotalBytes == 0 {
			return nil
		}
		minReserve := v.TotalBytes / 20 // 5% safety reserve
		if v.TotalBytes > 0 && (v.FreeBytes*100)/v.TotalBytes < 10 {
			m.MaybeTriggerLowSpaceGC()
		}
		if v.FreeBytes <= minReserve || v.FreeBytes < requiredBytes+minReserve {
			return fmt.Errorf("ENOSPC_RESERVE_GUARD: volume %q is critically full (free %d B, 5%% reserve %d B)", v.Name, v.FreeBytes, minReserve)
		}
	}
	return nil
}

// EmergencyCleanVolumeTemp removes stale temporary files and rotated logs from volMount to recover from ENOSPC.
func EmergencyCleanVolumeTemp(volMount string) (uint64, error) {
	cleanMount := filepath.Clean(strings.TrimSpace(volMount))
	if cleanMount == "" || cleanMount == "/" {
		return 0, errors.New("invalid volume mount path")
	}
	var freed uint64
	// 1. Clean @puq-temp/*
	tempRoot := filepath.Join(cleanMount, "@puq-temp")
	if entries, err := os.ReadDir(tempRoot); err == nil {
		for _, e := range entries {
			p := filepath.Join(tempRoot, e.Name())
			sz := dirEntrySize(p)
			if os.RemoveAll(p) == nil {
				freed += sz
			}
		}
	}
	// 2. Clean *.part, .backup-tmp-*, .puq-bkp-* and old rotated *.gz logs under @system-logs
	_ = filepath.WalkDir(cleanMount, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".backup-tmp-") || strings.HasPrefix(name, ".puq-bkp-") || strings.HasSuffix(name, ".part") {
			sz := dirEntrySize(p)
			if os.RemoveAll(p) == nil {
				freed += sz
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() && strings.Contains(p, string(filepath.Separator)+"@system-logs"+string(filepath.Separator)) && strings.HasSuffix(name, ".gz") {
			if info, ierr := d.Info(); ierr == nil {
				sz := uint64(info.Size())
				if os.Remove(p) == nil {
					freed += sz
				}
			}
		}
		return nil
	})
	return freed, nil
}

func dirEntrySize(p string) uint64 {
	info, err := os.Lstat(p)
	if err != nil {
		return 0
	}
	if !info.IsDir() {
		return uint64(info.Size())
	}
	var sum uint64
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if fi, ferr := d.Info(); ferr == nil {
			sum += uint64(fi.Size())
		}
		return nil
	})
	return sum
}

// RecoverStorageLocationVolume frees temporary/log space on volID and optionally attempts remount,rw.
func (m *Manager) RecoverStorageLocationVolume(volID string, remountRW bool) (uint64, error) {
	ov, err := m.Overview()
	if err != nil {
		return 0, err
	}
	var target *VolumeView
	for i := range ov.Volumes {
		if ov.Volumes[i].ID == volID {
			v := ov.Volumes[i]
			target = &v
			break
		}
	}
	if target == nil {
		return 0, fmt.Errorf("volume %q not found", volID)
	}
	freed, err := EmergencyCleanVolumeTemp(target.MountPath)
	if err != nil {
		return freed, err
	}
	if remountRW && target.MountPath != "" && isMountReadOnly(target.MountPath) {
		if out, rerr := exec.Command("mount", "-o", "remount,rw", target.MountPath).CombinedOutput(); rerr != nil {
			return freed, fmt.Errorf("cleaned %d bytes, but remount rw failed: %w (%s)", freed, rerr, strings.TrimSpace(string(out)))
		}
	}
	return freed, nil
}

func cloneMigrationJob(job *LocationMigrationJob) *LocationMigrationJob {
	if job == nil {
		return nil
	}
	cp := *job
	if len(job.Logs) > 0 {
		cp.Logs = append([]string(nil), job.Logs...)
	}
	return &cp
}

func appendJobLog(job *LocationMigrationJob, line string) {
	entry := fmt.Sprintf("[%s] %s", time.Now().UTC().Format("15:04:05"), line)
	job.Logs = append(job.Logs, entry)
	if len(job.Logs) > 40 {
		job.Logs = job.Logs[len(job.Logs)-40:]
	}
}

func evaluateVolumeLocationEligibility(vol VolumeView, caches []SSDCacheStatus) (hasCache bool, cacheMode string, blockedReason string) {
	for i := range caches {
		if caches[i].VolumeID == vol.ID {
			hasCache = true
			cacheMode = caches[i].Mode
			break
		}
	}
	if !vol.Mounted || strings.TrimSpace(vol.MountPath) == "" {
		return hasCache, cacheMode, "Volume is locked (not mounted)."
	}
	if vol.PoolHealthStatus == "crashed" || vol.State == "crashed" || vol.State == "critical" {
		return hasCache, cacheMode, "Volume or parent pool has crashed."
	}
	return hasCache, cacheMode, ""
}

func buildLocationOverviewFromStorage(cfg StorageLocationsConfig, ov StorageOverview, active *LocationMigrationJob) *StorageLocationsOverview {
	poolNames := make(map[string]string, len(ov.Pools))
	for _, p := range ov.Pools {
		poolNames[p.ID] = p.Name
	}
	cacheByVol := make(map[string]SSDCacheStatus, len(ov.SSDCaches))
	for _, c := range ov.SSDCaches {
		cacheByVol[c.VolumeID] = c
	}
	volByID := make(map[string]VolumeView, len(ov.Volumes))
	for _, v := range ov.Volumes {
		volByID[v.ID] = v
	}

	rolesByVol := make(map[string][]string)
	for _, spec := range storageRoleSpecs {
		if vid := cfg.Roles[spec.Role]; vid != "" {
			rolesByVol[vid] = append(rolesByVol[vid], spec.Role)
		}
	}

	volViews := make([]StorageLocationVolumeView, 0, len(ov.Volumes))
	for _, v := range ov.Volumes {
		cache, hasCache := cacheByVol[v.ID]
		_, _, blocked := evaluateVolumeLocationEligibility(v, ov.SSDCaches)
		health := v.PoolHealthStatus
		if health == "" {
			health = "healthy"
		}
		fsType := v.FSType
		if fsType == "" {
			fsType = "btrfs"
		}
		enc := v.Encryption
		if enc == "" {
			enc = "luks2"
		}
		tot, used, free := v.TotalBytes, v.UsedBytes, v.FreeBytes
		if v.Mounted && tot == 0 {
			if t, f, err := statfsVolumeSpace(v.MountPath); err == nil {
				tot = t
				free = f
				if t >= f {
					used = t - f
				}
			}
		}
		volViews = append(volViews, StorageLocationVolumeView{
			VolumeID:         v.ID,
			Name:             v.Name,
			PoolID:           v.PoolID,
			PoolName:         poolNames[v.PoolID],
			MountPath:        v.MountPath,
			FSType:           fsType,
			Encryption:       enc,
			Mounted:          v.Mounted,
			HealthStatus:     health,
			HasSSDCache:      hasCache,
			CacheMode:        cache.Mode,
			TotalBytes:       tot,
			UsedBytes:        used,
			FreeBytes:        free,
			AssignedRoles:    rolesByVol[v.ID],
			Eligible:         blocked == "",
			IneligibleReason: blocked,
		})
	}

	roleViews := make([]StorageLocationRoleView, 0, len(storageRoleSpecs))
	for _, spec := range storageRoleSpecs {
		vid := cfg.Roles[spec.Role]
		rv := StorageLocationRoleView{
			Role:        spec.Role,
			Label:       spec.Label,
			Description: spec.Description,
			Subvolume:   spec.Subvolume,
			Status:      "unassigned",
		}
		if spec.Role == RoleUserHome {
			rv.UserHomeEnabled = cfg.UserHomeEnabled
		}
		if vid != "" {
			rv.VolumeID = vid
			if v, ok := volByID[vid]; ok {
				rv.VolumeName = v.Name
				rv.MountPath = v.MountPath
				rv.FullPath = filepath.Join(filepath.Clean(v.MountPath), spec.Subvolume)
				rv.FreeBytes = v.FreeBytes
				if v.Mounted && rv.FreeBytes == 0 {
					if _, f, err := statfsVolumeSpace(v.MountPath); err == nil {
						rv.FreeBytes = f
					}
				}
				if active != nil && active.Status == migrationStatusRunning && active.Role == spec.Role {
					rv.Status = "migrating"
				} else if !v.Mounted {
					rv.Status = "locked"
				} else if v.PoolHealthStatus == "crashed" {
					rv.Status = "crashed"
				} else if isMountReadOnly(v.MountPath) || isVolumeCriticallyFull(v.TotalBytes, rv.FreeBytes) {
					if isVolumeCriticallyFull(v.TotalBytes, rv.FreeBytes) {
						rv.Status = "degraded_enospc"
					} else {
						rv.Status = "read_only"
					}
					rv.UsedBytes = roleDirUsageCached(rv.FullPath)
				} else if spec.Role == RoleUserHome && !cfg.UserHomeEnabled {
					rv.Status = "disabled"
					rv.UsedBytes = roleDirUsageCached(rv.FullPath)
				} else {
					rv.Status = "configured"
					rv.UsedBytes = roleDirUsageCached(rv.FullPath)
				}
			} else {
				rv.Status = "missing"
			}
		}
		roleViews = append(roleViews, rv)
	}

	history := make([]LocationMigrationRecord, len(cfg.History))
	copy(history, cfg.History)

	return &StorageLocationsOverview{
		Roles:           roleViews,
		Volumes:         volViews,
		UserHomeEnabled: cfg.UserHomeEnabled,
		ActiveMigration: cloneMigrationJob(active),
		History:         history,
	}
}

// StorageLocationsOverview returns role assignments, volume eligibility, active migration, and history.
func (m *Manager) StorageLocationsOverview() (*StorageLocationsOverview, error) {
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return nil, err
	}
	ov, err := m.OverviewCached(context.Background())
	if err != nil {
		return nil, err
	}
	m.locMu.Lock()
	active := cloneMigrationJob(m.activeMigration)
	m.locMu.Unlock()
	return buildLocationOverviewFromStorage(cfg, ov, active), nil
}

// SetUserHomeEnabled toggles User Home service after validating that a healthy mounted home volume is assigned.
func (m *Manager) SetUserHomeEnabled(enabled bool) (*StorageLocationsOverview, error) {
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return nil, err
	}
	ov, err := m.Overview()
	if err != nil {
		return nil, err
	}
	if enabled {
		vid := cfg.Roles[RoleUserHome]
		if vid == "" {
			return nil, errors.New("assign a User Home volume in Storage Locations before enabling the service")
		}
		var matched *VolumeView
		for i := range ov.Volumes {
			if ov.Volumes[i].ID == vid {
				v := ov.Volumes[i]
				matched = &v
				break
			}
		}
		if matched == nil {
			return nil, errors.New("configured User Home volume was not found")
		}
		if _, _, blocked := evaluateVolumeLocationEligibility(*matched, ov.SSDCaches); blocked != "" {
			return nil, fmt.Errorf("User Home volume is not ready: %s", blocked)
		}
		if _, err := ensureRoleDir(matched.MountPath, "@homes"); err != nil {
			return nil, err
		}
	}
	cfg.UserHomeEnabled = enabled
	if err := m.saveLocationsConfig(cfg); err != nil {
		return nil, err
	}
	msg := "User Home service disabled."
	if enabled {
		msg = "User Home service enabled on " + cfg.Roles[RoleUserHome] + "."
	}
	m.emitChange("storage_locations_updated", "info", "User Home service updated", msg)

	m.locMu.Lock()
	active := cloneMigrationJob(m.activeMigration)
	m.locMu.Unlock()
	return buildLocationOverviewFromStorage(cfg, ov, active), nil
}

// AssignedRolesForVolume returns all system storage roles currently pointing to volID.
func (m *Manager) AssignedRolesForVolume(volID string) []StorageLocationRoleView {
	if strings.TrimSpace(volID) == "" {
		return nil
	}
	return m.AssignedRolesForVolumes([]string{volID})
}

// AssignedRolesForVolumes returns all system storage roles assigned to any volume ID in volIDs.
func (m *Manager) AssignedRolesForVolumes(volIDs []string) []StorageLocationRoleView {
	if len(volIDs) == 0 {
		return nil
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return nil
	}
	targets := make(map[string]bool, len(volIDs))
	for _, id := range volIDs {
		if id != "" {
			targets[id] = true
		}
	}
	var out []StorageLocationRoleView
	for _, spec := range storageRoleSpecs {
		vid := cfg.Roles[spec.Role]
		if vid == "" || !targets[vid] {
			continue
		}
		out = append(out, StorageLocationRoleView{
			Role:        spec.Role,
			Label:       spec.Label,
			Description: spec.Description,
			Subvolume:   spec.Subvolume,
			VolumeID:    vid,
		})
	}
	return out
}

func formatAssignedRolesRemovalError(kind, name string, assigned []StorageLocationRoleView) error {
	labels := make([]string, 0, len(assigned))
	for _, r := range assigned {
		labels = append(labels, fmt.Sprintf("%s (%s)", r.Label, r.Subvolume))
	}
	return fmt.Errorf(
		"%w: %s %q hosts active system folders (%s); migrate them to another volume or disable them in Control Panel → Storage Locations before removing",
		ErrSystemLocationsAssigned, kind, name, strings.Join(labels, ", "),
	)
}

// SystemLocationWarnings inspects all 4 system storage roles against live volumes and returns warnings
// for unassigned roles ("warning") and missing/locked/degraded assigned volumes ("critical").
func (m *Manager) SystemLocationWarnings(volumes []VolumeView) []SystemLocationWarning {
	if m.rt == nil {
		return nil
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return nil
	}
	volByID := make(map[string]VolumeView, len(volumes))
	for _, v := range volumes {
		volByID[v.ID] = v
	}
	warnings := make([]SystemLocationWarning, 0)
	for _, spec := range storageRoleSpecs {
		vid := strings.TrimSpace(cfg.Roles[spec.Role])
		if vid == "" {
			warnings = append(warnings, SystemLocationWarning{
				Role:      spec.Role,
				Label:     spec.Label,
				Subvolume: spec.Subvolume,
				Severity:  "warning",
				Status:    "unassigned",
				Message:   fmt.Sprintf("%s (%s) is not configured. Assign a volume in Control Panel → Storage Locations.", spec.Label, spec.Subvolume),
			})
			continue
		}
		v, ok := volByID[vid]
		if !ok {
			warnings = append(warnings, SystemLocationWarning{
				Role:      spec.Role,
				Label:     spec.Label,
				Subvolume: spec.Subvolume,
				Severity:  "critical",
				Status:    "missing",
				VolumeID:  vid,
				Message:   fmt.Sprintf("%s (%s) points to a missing volume (%s). Reassign or disable it in Storage Locations.", spec.Label, spec.Subvolume, vid),
			})
			continue
		}
		if !v.Mounted {
			warnings = append(warnings, SystemLocationWarning{
				Role:       spec.Role,
				Label:      spec.Label,
				Subvolume:  spec.Subvolume,
				Severity:   "critical",
				Status:     "locked",
				VolumeID:   vid,
				VolumeName: v.Name,
				Message:    fmt.Sprintf("%s (%s) volume %q is offline/locked. Repair the array or reassign in Storage Locations.", spec.Label, spec.Subvolume, v.Name),
			})
			continue
		}
		if v.State == "crashed" || v.State == "critical" || v.PoolHealthStatus == "crashed" {
			warnings = append(warnings, SystemLocationWarning{
				Role:       spec.Role,
				Label:      spec.Label,
				Subvolume:  spec.Subvolume,
				Severity:   "critical",
				Status:     "crashed",
				VolumeID:   vid,
				VolumeName: v.Name,
				Message:    fmt.Sprintf("%s (%s) is on crashed volume %q. Repair or force-remove the broken storage pool, or reassign in Storage Locations.", spec.Label, spec.Subvolume, v.Name),
			})
			continue
		}
		if isVolumeCriticallyFull(v.TotalBytes, v.FreeBytes) {
			warnings = append(warnings, SystemLocationWarning{
				Role:       spec.Role,
				Label:      spec.Label,
				Subvolume:  spec.Subvolume,
				Severity:   "critical",
				Status:     "degraded_enospc",
				VolumeID:   vid,
				VolumeName: v.Name,
				Message:    fmt.Sprintf("%s (%s) volume %q is critically full (ENOSPC). Free space or run recovery in Storage Locations.", spec.Label, spec.Subvolume, v.Name),
			})
			continue
		}
		if isMountReadOnly(v.MountPath) {
			warnings = append(warnings, SystemLocationWarning{
				Role:       spec.Role,
				Label:      spec.Label,
				Subvolume:  spec.Subvolume,
				Severity:   "critical",
				Status:     "read_only",
				VolumeID:   vid,
				VolumeName: v.Name,
				Message:    fmt.Sprintf("%s (%s) volume %q switched to read-only due to an I/O or filesystem error.", spec.Label, spec.Subvolume, v.Name),
			})
		}
	}
	return warnings
}

// UnassignStorageLocation explicitly disables and detaches a system storage role so volumes/pools can be removed.
func (m *Manager) UnassignStorageLocation(role string, deleteData bool, confirm bool) (*StorageLocationsOverview, error) {
	spec, ok := lookupRoleSpec(role)
	if !ok {
		return nil, fmt.Errorf("unknown storage location role %q", role)
	}
	if !confirm {
		return nil, errors.New("confirmation is required to disable and detach a system storage location")
	}

	m.locMu.Lock()
	if m.activeMigration != nil && m.activeMigration.Status == migrationStatusRunning {
		m.locMu.Unlock()
		return nil, errors.New("cannot disable storage location while a migration is already running")
	}
	m.locMu.Unlock()

	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return nil, err
	}
	ov, err := m.Overview()
	if err != nil {
		return nil, err
	}

	prevVolID := strings.TrimSpace(cfg.Roles[role])
	if role == RoleDockerEngine {
		if err := m.notifyAppsEngine(context.Background(), "quiesce", "", true); err != nil {
			return nil, fmt.Errorf("stop Docker Engine before detaching: %w", err)
		}
	}
	var prevVolName string
	if prevVolID != "" && deleteData {
		for _, v := range ov.Volumes {
			if v.ID == prevVolID {
				prevVolName = v.Name
				if v.Mounted && v.MountPath != "" {
					rolePath := filepath.Join(filepath.Clean(v.MountPath), spec.Subvolume)
					if remErr := removeRoleDir(rolePath); remErr != nil {
						return nil, fmt.Errorf("delete %s data at %s: %w", spec.Subvolume, rolePath, remErr)
					}
				}
				break
			}
		}
	}

	delete(cfg.Roles, role)
	if role == RoleUserHome {
		cfg.UserHomeEnabled = false
	}
	if role == RoleSystemLogs {
		_ = os.Remove(systemLogsSymlinkPath)
	}
	if err := m.saveLocationsConfig(cfg); err != nil {
		return nil, err
	}
	if role == RoleDockerEngine {
		_ = m.notifyAppsEngine(context.Background(), "reconcile", "", true)
	}

	detail := fmt.Sprintf("Detached %s (%s)", spec.Label, spec.Subvolume)
	if prevVolName != "" {
		detail += " from " + prevVolName
	}
	if deleteData {
		detail += " and deleted subvolume data"
	}
	m.AppendAuditLog("admin", "storage_location_detached", detail)
	m.emitChange("storage_locations_updated", "warning", spec.Label+" detached", detail+".")

	m.locMu.Lock()
	active := cloneMigrationJob(m.activeMigration)
	m.locMu.Unlock()
	return buildLocationOverviewFromStorage(cfg, ov, active), nil
}

// AssignStorageLocation assigns a volume to role, switching immediately when empty or launching
// a background Migrator job when data exists on the previous volume.
func (m *Manager) AssignStorageLocation(role, targetVolumeID string) (bool, *LocationMigrationJob, error) {
	return m.AssignStorageLocationWithNotify(role, targetVolumeID, true)
}

// AssignStorageLocationWithNotify assigns a volume to role and optionally notifies puqnas-apps.
func (m *Manager) AssignStorageLocationWithNotify(role, targetVolumeID string, notifyApps bool) (bool, *LocationMigrationJob, error) {
	spec, ok := lookupRoleSpec(role)
	if !ok {
		return false, nil, fmt.Errorf("unknown storage location role %q", role)
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return false, nil, err
	}
	ov, err := m.Overview()
	if err != nil {
		return false, nil, err
	}

	m.locMu.Lock()
	if m.activeMigration != nil && m.activeMigration.Status == migrationStatusRunning {
		activeRole := m.activeMigration.RoleLabel
		m.locMu.Unlock()
		return false, nil, fmt.Errorf("a storage location migration for %s is already running", activeRole)
	}
	m.locMu.Unlock()

	locOv := buildLocationOverviewFromStorage(cfg, ov, nil)
	var targetVol *StorageLocationVolumeView
	var srcVol *StorageLocationVolumeView
	currentVolID := cfg.Roles[spec.Role]
	for i := range locOv.Volumes {
		v := locOv.Volumes[i]
		if v.VolumeID == targetVolumeID {
			cp := v
			targetVol = &cp
		}
		if currentVolID != "" && v.VolumeID == currentVolID {
			cp := v
			srcVol = &cp
		}
	}
	if targetVol == nil {
		return false, nil, fmt.Errorf("target volume %q not found", targetVolumeID)
	}
	if !targetVol.Eligible {
		return false, nil, fmt.Errorf("target volume %s is unavailable: %s", targetVol.Name, targetVol.IneligibleReason)
	}

	// Same volume or no prior volume -> immediate configuration.
	if currentVolID == "" || currentVolID == targetVolumeID || srcVol == nil {
		roleDir, err := ensureRoleDir(targetVol.MountPath, spec.Subvolume)
		if err != nil {
			return false, nil, err
		}
		if spec.Role == RoleSystemLogs {
			ensureSystemLogsLayout(roleDir)
		}
		if spec.Role == RoleTempStorage {
			ensureTempStorageLayout(roleDir)
		}
		cfg.Roles[spec.Role] = targetVol.VolumeID
		if err := m.saveLocationsConfig(cfg); err != nil {
			return false, nil, err
		}
		if spec.Role == RoleDockerEngine && notifyApps {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", targetVol.VolumeID, false)
		}
		m.emitChange("storage_locations_updated", "info", spec.Label+" location updated",
			fmt.Sprintf("Assigned %s (%s) to %s.", targetVol.Name, spec.Subvolume, spec.Label))
		return true, nil, nil
	}

	if !srcVol.Mounted {
		return false, nil, fmt.Errorf("source volume %s is locked (not mounted); unlock it before migrating %s", srcVol.Name, spec.Label)
	}
	if spec.Role == RoleDockerEngine && notifyApps {
		if err := m.notifyAppsEngine(context.Background(), "quiesce", "", false); err != nil {
			return false, nil, fmt.Errorf("quiesce Docker Engine before migration: %w", err)
		}
	}

	srcPath := filepath.Join(filepath.Clean(srcVol.MountPath), spec.Subvolume)
	totalBytes, totalFiles, err := dirUsage(srcPath)
	if err != nil {
		return false, nil, fmt.Errorf("inspect source %s: %w", srcPath, err)
	}
	if totalFiles == 0 && totalBytes == 0 {
		roleDir, err := ensureRoleDir(targetVol.MountPath, spec.Subvolume)
		if err != nil {
			return false, nil, err
		}
		if spec.Role == RoleSystemLogs {
			ensureSystemLogsLayout(roleDir)
		}
		if spec.Role == RoleTempStorage {
			ensureTempStorageLayout(roleDir)
		}
		cfg.Roles[spec.Role] = targetVol.VolumeID
		if err := m.saveLocationsConfig(cfg); err != nil {
			return false, nil, err
		}
		_ = removeRoleDir(srcPath)
		if spec.Role == RoleDockerEngine {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", targetVol.VolumeID, false)
		}
		m.emitChange("storage_locations_updated", "info", spec.Label+" location updated",
			fmt.Sprintf("Switched %s to %s (no existing data to migrate).", spec.Label, targetVol.Name))
		return true, nil, nil
	}

	if targetVol.FreeBytes < totalBytes+migrationReserveBytes {
		if spec.Role == RoleDockerEngine {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", currentVolID, false)
		}
		return false, nil, fmt.Errorf("insufficient free space on %s: need %s + 256 MiB reserve, only %s free",
			targetVol.Name, formatBytesCompact(totalBytes), formatBytesCompact(targetVol.FreeBytes))
	}

	ctx, cancel := context.WithCancel(context.Background())
	job := &LocationMigrationJob{
		ID:               shortRandomID("mig-"),
		Role:             spec.Role,
		RoleLabel:        spec.Label,
		Subvolume:        spec.Subvolume,
		SourceVolumeID:   srcVol.VolumeID,
		SourceVolumeName: srcVol.Name,
		SourcePath:       srcPath,
		TargetVolumeID:   targetVol.VolumeID,
		TargetVolumeName: targetVol.Name,
		TargetPath:       filepath.Join(filepath.Clean(targetVol.MountPath), spec.Subvolume),
		Phase:            migrationPhasePreparing,
		Status:           migrationStatusRunning,
		TotalBytes:       totalBytes,
		TotalFiles:       totalFiles,
		StartedAt:        time.Now().UTC().Format(time.RFC3339),
		CanCancel:        true,
	}
	appendJobLog(job, fmt.Sprintf("Prepared %s migration (%d entries, %s): %s -> %s",
		spec.Label, totalFiles, formatBytesCompact(totalBytes), srcVol.Name, targetVol.Name))

	m.locMu.Lock()
	if m.activeMigration != nil && m.activeMigration.Status == migrationStatusRunning {
		m.locMu.Unlock()
		cancel()
		if spec.Role == RoleDockerEngine {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", currentVolID, false)
		}
		return false, nil, errors.New("another storage location migration is already active")
	}
	m.activeMigration = job
	m.migrationCancel = cancel
	cp := cloneMigrationJob(job)
	m.locMu.Unlock()

	m.emitChange("location_migration_started", "info", spec.Label+" migration started",
		fmt.Sprintf("Migrating %s (%s) from %s to %s.", spec.Label, formatBytesCompact(totalBytes), srcVol.Name, targetVol.Name))

	go m.runLocationMigration(ctx, job.ID, spec, srcVol.MountPath, targetVol.MountPath, targetVol.VolumeID)
	return false, cp, nil
}

// SetAppsEngineNotifier registers a callback for quiescing and reconciling the Docker Engine service.
func (m *Manager) SetAppsEngineNotifier(fn func(ctx context.Context, action, volumeID string, detached bool) error) {
	m.locMu.Lock()
	m.appsEngineNotify = fn
	m.locMu.Unlock()
}

func (m *Manager) notifyAppsEngine(ctx context.Context, action, volumeID string, detached bool) error {
	m.locMu.Lock()
	fn := m.appsEngineNotify
	m.locMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, action, volumeID, detached)
}

// SetVMEngineNotifier registers a callback for quiescing VMs using a volume being force-removed.
func (m *Manager) SetVMEngineNotifier(fn func(ctx context.Context, volumeID string) error) {
	m.locMu.Lock()
	m.vmEngineNotify = fn
	m.locMu.Unlock()
}

func (m *Manager) notifyVMEngine(ctx context.Context, volumeID string) error {
	m.locMu.Lock()
	fn := m.vmEngineNotify
	m.locMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, volumeID)
}

// DetachRolesForVolumes clears any Storage Locations roles pointing to the given removed volume IDs.
func (m *Manager) DetachRolesForVolumes(volIDs []string) {
	if len(volIDs) == 0 || m.rt == nil {
		return
	}
	target := make(map[string]bool, len(volIDs))
	for _, id := range volIDs {
		if id != "" {
			target[id] = true
		}
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return
	}
	changed := false
	for role, vid := range cfg.Roles {
		if target[vid] {
			delete(cfg.Roles, role)
			if role == RoleUserHome {
				cfg.UserHomeEnabled = false
			}
			changed = true
		}
	}
	if changed {
		_ = m.saveLocationsConfig(cfg)
	}
}

// GetLocationMigration returns the active or recent migration job matching id.
func (m *Manager) GetLocationMigration(id string) (*LocationMigrationJob, error) {
	m.locMu.Lock()
	defer m.locMu.Unlock()
	if m.activeMigration != nil && m.activeMigration.ID == id {
		return cloneMigrationJob(m.activeMigration), nil
	}
	return nil, fmt.Errorf("migration %q not found", id)
}

// CancelLocationMigration cancels an in-progress migration while still safely reversible.
func (m *Manager) CancelLocationMigration(id string) error {
	m.locMu.Lock()
	if m.activeMigration == nil || m.activeMigration.ID != id {
		m.locMu.Unlock()
		return fmt.Errorf("migration %q not found", id)
	}
	if m.activeMigration.Status != migrationStatusRunning {
		m.locMu.Unlock()
		return errors.New("migration is no longer running")
	}
	if !m.activeMigration.CanCancel {
		m.locMu.Unlock()
		return errors.New("migration is already switching volumes and cannot be cancelled")
	}
	cancel := m.migrationCancel
	appendJobLog(m.activeMigration, "Cancellation requested by user")
	m.locMu.Unlock()

	if cancel != nil {
		cancel()
	}
	return nil
}

func mirrorLocationMigrationToJobs(j *LocationMigrationJob) {
	if j == nil {
		return
	}
	status := jobs.StatusRunning
	switch j.Status {
	case migrationStatusCompleted:
		status = jobs.StatusCompleted
	case migrationStatusFailed:
		status = jobs.StatusFailed
	case migrationStatusCancelled:
		status = jobs.StatusCancelled
	}
	target := j.TargetVolumeName
	if target == "" {
		target = j.TargetVolumeID
	}
	jobs.MirrorJob(jobs.Job{
		ID:          j.ID,
		Zone:        jobs.ZoneStorage,
		Title:       fmt.Sprintf("Migrate %s (%s -> %s)", j.RoleLabel, j.SourceVolumeName, target),
		Phase:       j.Phase,
		Type:        "storage_location_migrate",
		Service:     "storage",
		Target:      j.RoleLabel,
		Status:      status,
		Progress:    int(j.Percent),
		SpeedBps:    int64(j.SpeedBytesPerSec),
		EtaSec:      j.ETASeconds,
		Cancellable: j.CanCancel,
		Logs:        append([]string(nil), j.Logs...),
		Error:       j.Error,
		CreatedAt:   j.StartedAt,
		StartedAt:   j.StartedAt,
		FinishedAt:  j.FinishedAt,
	})
}

func (m *Manager) updateActiveMigration(jobID string, fn func(job *LocationMigrationJob)) {
	var snap *LocationMigrationJob
	m.locMu.Lock()
	if m.activeMigration != nil && m.activeMigration.ID == jobID {
		fn(m.activeMigration)
		snap = cloneMigrationJob(m.activeMigration)
	}
	m.locMu.Unlock()
	if snap != nil {
		mirrorLocationMigrationToJobs(snap)
	}
}

func (m *Manager) finalizeLocationMigration(jobID, status, phase, errMsg, cleanupWarn string) {
	now := time.Now().UTC()
	var snap *LocationMigrationJob
	m.locMu.Lock()
	if m.activeMigration != nil && m.activeMigration.ID == jobID {
		j := m.activeMigration
		j.Status = status
		j.Phase = phase
		j.CanCancel = false
		j.FinishedAt = now.Format(time.RFC3339)
		if startT, err := time.Parse(time.RFC3339, j.StartedAt); err == nil {
			j.DurationMs = now.Sub(startT).Milliseconds()
		}
		j.Error = errMsg
		j.CleanupWarning = cleanupWarn
		if status == migrationStatusCompleted {
			j.Percent = 100
			j.ETASeconds = 0
		}
		appendJobLog(j, fmt.Sprintf("Migration %s (%s)", status, phase))
		snap = cloneMigrationJob(j)
		m.migrationCancel = nil
	}
	m.locMu.Unlock()

	if snap == nil {
		return
	}
	mirrorLocationMigrationToJobs(snap)
	if cfg, err := m.loadLocationsConfig(); err == nil {
		rec := LocationMigrationRecord{
			ID:               snap.ID,
			Role:             snap.Role,
			RoleLabel:        snap.RoleLabel,
			SourceVolumeID:   snap.SourceVolumeID,
			SourceVolumeName: snap.SourceVolumeName,
			TargetVolumeID:   snap.TargetVolumeID,
			TargetVolumeName: snap.TargetVolumeName,
			Status:           snap.Status,
			BytesTransferred: snap.BytesCopied,
			StartedAt:        snap.StartedAt,
			FinishedAt:       snap.FinishedAt,
			DurationMs:       snap.DurationMs,
			Error:            snap.Error,
			CleanupWarning:   snap.CleanupWarning,
		}
		cfg.History = append([]LocationMigrationRecord{rec}, cfg.History...)
		if len(cfg.History) > migrationMaxHistory {
			cfg.History = cfg.History[:migrationMaxHistory]
		}
		_ = m.saveLocationsConfig(cfg)
	}

	switch status {
	case migrationStatusCompleted:
		if snap.Role == RoleDockerEngine {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", snap.TargetVolumeID, false)
		}
		detail := fmt.Sprintf("%s moved from %s to %s.", snap.RoleLabel, snap.SourceVolumeName, snap.TargetVolumeName)
		if cleanupWarn != "" {
			detail += " Warning: " + cleanupWarn
		}
		m.emitChange("location_migration_completed", "info", snap.RoleLabel+" migration completed", detail)
	case migrationStatusCancelled:
		if snap.Role == RoleDockerEngine {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", snap.SourceVolumeID, false)
		}
		m.emitChange("location_migration_cancelled", "warning", snap.RoleLabel+" migration cancelled",
			fmt.Sprintf("Cancelled %s migration; data remains safely on %s.", snap.RoleLabel, snap.SourceVolumeName))
	default:
		if snap.Role == RoleDockerEngine {
			_ = m.notifyAppsEngine(context.Background(), "reconcile", snap.SourceVolumeID, false)
		}
		m.emitChange("location_migration_failed", "error", snap.RoleLabel+" migration failed",
			fmt.Sprintf("%s migration aborted safely (%s); original data remains on %s.", snap.RoleLabel, errMsg, snap.SourceVolumeName))
	}
}

func (m *Manager) runLocationMigration(ctx context.Context, jobID string, spec roleSpec, srcMount, dstMount, targetVolID string) {
	stagingDir := filepath.Join(filepath.Clean(dstMount), ".puqnas-migrate-"+jobID)
	cleanupStaging := func() {
		_ = removeRoleDir(stagingDir)
	}

	if _, err := ensureRoleDir(dstMount, ".puqnas-migrate-"+jobID); err != nil {
		m.finalizeLocationMigration(jobID, migrationStatusFailed, migrationPhaseFailed, err.Error(), "")
		return
	}

	srcDir := filepath.Join(filepath.Clean(srcMount), spec.Subvolume)
	m.updateActiveMigration(jobID, func(j *LocationMigrationJob) {
		j.Phase = migrationPhaseCopying
		j.Percent = 2
		appendJobLog(j, "Copying files into staging directory")
	})
	m.emitChange("job_progress", "info", "", jobID)

	startCopy := time.Now()
	lastEmit := time.Time{}
	var copiedBytes uint64
	var copiedFiles int64
	buf := make([]byte, migrationCopyBufferSize)

	copyErr := copyTreeWithProgress(ctx, srcDir, stagingDir, buf, func(deltaBytes uint64, fileDone bool) {
		copiedBytes += deltaBytes
		if fileDone {
			copiedFiles++
		}
		now := time.Now()
		if !fileDone && now.Sub(lastEmit) < migrationEmitMinInterval {
			return
		}
		elapsed := now.Sub(startCopy).Seconds()
		var speed uint64
		var eta int64
		if elapsed > 0.2 && copiedBytes > 0 {
			speed = uint64(float64(copiedBytes) / elapsed)
		}
		m.updateActiveMigration(jobID, func(j *LocationMigrationJob) {
			j.BytesCopied = copiedBytes
			j.FilesCopied = copiedFiles
			j.SpeedBytesPerSec = speed
			if j.TotalBytes > 0 {
				pct := (float64(copiedBytes) / float64(j.TotalBytes)) * 85.0
				if pct < 2 {
					pct = 2
				}
				if pct > 87 {
					pct = 87
				}
				j.Percent = pct
				if speed > 0 && j.TotalBytes > copiedBytes {
					eta = int64((j.TotalBytes - copiedBytes) / speed)
				}
			} else if j.TotalFiles > 0 {
				j.Percent = 2 + (float64(copiedFiles)/float64(j.TotalFiles))*85.0
			}
			j.ETASeconds = eta
		})
		if now.Sub(lastEmit) >= migrationEmitMinInterval {
			lastEmit = now
			m.emitChange("job_progress", "info", "", jobID)
		}
	})
	if copyErr != nil {
		cleanupStaging()
		if errors.Is(copyErr, context.Canceled) {
			m.finalizeLocationMigration(jobID, migrationStatusCancelled, migrationPhaseCancelled, "", "")
			return
		}
		m.finalizeLocationMigration(jobID, migrationStatusFailed, migrationPhaseFailed, copyErr.Error(), "")
		return
	}

	// Verification phase.
	m.updateActiveMigration(jobID, func(j *LocationMigrationJob) {
		j.Phase = migrationPhaseVerifying
		j.BytesCopied = copiedBytes
		j.FilesCopied = copiedFiles
		j.Percent = 90
		j.ETASeconds = 1
		appendJobLog(j, "Verifying copied files and symlinks on target volume")
	})
	m.emitChange("job_progress", "info", "", jobID)

	if err := verifyTree(ctx, srcDir, stagingDir); err != nil {
		cleanupStaging()
		if errors.Is(err, context.Canceled) {
			m.finalizeLocationMigration(jobID, migrationStatusCancelled, migrationPhaseCancelled, "", "")
			return
		}
		m.finalizeLocationMigration(jobID, migrationStatusFailed, migrationPhaseFailed, "verify failed: "+err.Error(), "")
		return
	}

	// Switchover phase (atomic commit point — disable cancel).
	m.updateActiveMigration(jobID, func(j *LocationMigrationJob) {
		j.Phase = migrationPhaseSwitching
		j.Percent = 95
		j.CanCancel = false
		appendJobLog(j, "Switching "+spec.Label+" configuration to "+j.TargetVolumeName)
	})
	m.emitChange("job_progress", "info", "", jobID)

	targetDir := filepath.Join(filepath.Clean(dstMount), spec.Subvolume)
	if err := commitMigratedTree(stagingDir, targetDir); err != nil {
		cleanupStaging()
		m.finalizeLocationMigration(jobID, migrationStatusFailed, migrationPhaseFailed, "switch failed: "+err.Error(), "")
		return
	}
	if spec.Role == RoleSystemLogs {
		ensureSystemLogsLayout(targetDir)
	}
	if spec.Role == RoleTempStorage {
		ensureTempStorageLayout(targetDir)
	}

	cfg, err := m.loadLocationsConfig()
	if err != nil {
		m.finalizeLocationMigration(jobID, migrationStatusFailed, migrationPhaseFailed, "reload config: "+err.Error(), "")
		return
	}
	cfg.Roles[spec.Role] = targetVolID
	if err := m.saveLocationsConfig(cfg); err != nil {
		m.finalizeLocationMigration(jobID, migrationStatusFailed, migrationPhaseFailed, "persist vault location: "+err.Error(), "")
		return
	}

	// Cleanup phase — source deletion only happens AFTER vault switch succeeded.
	m.updateActiveMigration(jobID, func(j *LocationMigrationJob) {
		j.Phase = migrationPhaseCleanup
		j.Percent = 98
		appendJobLog(j, "Cleaning up old data from "+j.SourceVolumeName)
	})
	cleanupWarn := ""
	if err := removeRoleDir(srcDir); err != nil {
		cleanupWarn = fmt.Sprintf("could not remove old directory %s (%v); data kept as backup", srcDir, err)
	}

	m.finalizeLocationMigration(jobID, migrationStatusCompleted, migrationPhaseCompleted, "", cleanupWarn)
}

func copyTreeWithProgress(ctx context.Context, srcRoot, dstRoot string, buf []byte, onProgress func(deltaBytes uint64, fileDone bool)) error {
	hardlinks := make(map[[2]uint64]string)
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dstRoot, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode&(os.ModeSocket|os.ModeNamedPipe) != 0:
			// Ephemeral sockets and FIFOs (e.g., runtime socket files) are recreated by services.
			return nil
		case mode&os.ModeSymlink != 0:
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(linkTarget, target); err != nil {
				return err
			}
			onProgress(0, true)
			return nil
		case mode.IsDir():
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
			_ = os.Chmod(target, info.Mode().Perm())
			onProgress(0, true)
			return nil
		case mode&(os.ModeDevice|os.ModeCharDevice) != 0:
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return err
				}
				_ = os.Remove(target)
				if err := syscall.Mknod(target, st.Mode, int(st.Rdev)); err != nil {
					// Unprivileged unit tests may lack CAP_MKNOD; skip gracefully only if EPERM.
					if !errors.Is(err, syscall.EPERM) {
						return err
					}
				}
			}
			onProgress(0, true)
			return nil
		case mode.IsRegular():
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
				key := [2]uint64{uint64(st.Dev), st.Ino}
				if firstDst, exists := hardlinks[key]; exists {
					if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
						return err
					}
					_ = os.Remove(target)
					if err := os.Link(firstDst, target); err == nil {
						onProgress(0, true)
						return nil
					}
				} else {
					hardlinks[key] = target
				}
			}
			if err := copyRegularFileWithProgress(ctx, path, target, info, buf, onProgress); err != nil {
				return err
			}
			onProgress(0, true)
			return nil
		default:
			return fmt.Errorf("unsupported file type for migration: %s", path)
		}
	})
}

func copyRegularFileWithProgress(ctx context.Context, srcPath, dstPath string, info fs.FileInfo, buf []byte, onProgress func(deltaBytes uint64, fileDone bool)) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	if info != nil && info.Size() > 0 && ctx.Err() == nil {
		if TryReflinkClone(out, in) == nil {
			if err := out.Sync(); err != nil {
				return err
			}
			onProgress(uint64(info.Size()), true)
			_ = os.Chmod(dstPath, info.Mode().Perm())
			_ = os.Chtimes(dstPath, info.ModTime(), info.ModTime())
			return nil
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := in.Read(buf)
		if n > 0 {
			written := 0
			for written < n {
				w, wErr := out.Write(buf[written:n])
				if wErr != nil {
					return wErr
				}
				written += w
			}
			onProgress(uint64(n), false)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	_ = os.Chmod(dstPath, info.Mode().Perm())
	_ = os.Chtimes(dstPath, info.ModTime(), info.ModTime())
	return nil
}

func verifyTree(ctx context.Context, srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		srcInfo, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if srcInfo.Mode()&(os.ModeSocket|os.ModeNamedPipe|os.ModeDevice|os.ModeCharDevice) != 0 {
			return nil
		}
		dstPath := filepath.Join(dstRoot, rel)
		dstInfo, err := os.Lstat(dstPath)
		if err != nil {
			return fmt.Errorf("missing target entry %s: %w", rel, err)
		}
		if srcInfo.Mode()&os.ModeSymlink != 0 {
			if dstInfo.Mode()&os.ModeSymlink == 0 {
				return fmt.Errorf("symlink type mismatch for %s", rel)
			}
			sLink, err := os.Readlink(path)
			if err != nil {
				return err
			}
			dLink, err := os.Readlink(dstPath)
			if err != nil {
				return err
			}
			if sLink != dLink {
				return fmt.Errorf("symlink target mismatch for %s", rel)
			}
			return nil
		}
		if srcInfo.IsDir() {
			if !dstInfo.IsDir() {
				return fmt.Errorf("directory mismatch for %s", rel)
			}
			return nil
		}
		if srcInfo.Size() != dstInfo.Size() {
			return fmt.Errorf("size mismatch for %s (%d != %d)", rel, srcInfo.Size(), dstInfo.Size())
		}
		return nil
	})
}

func commitMigratedTree(stagingDir, targetDir string) error {
	if _, err := os.Lstat(targetDir); os.IsNotExist(err) {
		if renameErr := os.Rename(stagingDir, targetDir); renameErr == nil {
			return nil
		}
	} else if err == nil {
		// Remove empty pre-existing role directory/subvolume before atomic rename.
		if entries, readErr := os.ReadDir(targetDir); readErr == nil && len(entries) == 0 {
			if remErr := removeRoleDir(targetDir); remErr == nil {
				if renameErr := os.Rename(stagingDir, targetDir); renameErr == nil {
					return nil
				}
			}
		}
	}

	// Fallback if targetDir is already a Btrfs subvolume that cannot be overwritten by Rename:
	// create targetDir if needed and move all children from stagingDir into targetDir.
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(stagingDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		src := filepath.Join(stagingDir, entry.Name())
		dst := filepath.Join(targetDir, entry.Name())
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	return removeRoleDir(stagingDir)
}

func ensureSystemLogsLayout(baseDir string) {
	if strings.TrimSpace(baseDir) == "" {
		return
	}
	for _, sub := range []string{"services", "system", "storage", "audit", "apps", "docker", "vms"} {
		_ = os.MkdirAll(filepath.Join(baseDir, sub), 0o750)
	}
	if _, err := os.Lstat("/var/log"); err == nil {
		_ = os.Remove(systemLogsSymlinkPath)
		_ = os.Symlink(baseDir, systemLogsSymlinkPath)
	}
}
