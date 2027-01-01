// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

const (
	sharedFoldersVaultFile = "shared-folders.json"
	sharesRootDir          = "@shares"
	recycleDirName         = "#recycle"
	userUsageCacheTTL      = 30 * time.Second
)

var validShareNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._ -]{0,63}$`)

var reservedShareNames = map[string]struct{}{
	".": {}, "..": {}, "homes": {}, "home": {}, "@shares": {}, "#recycle": {},
}

type cachedUserUsage struct {
	fetchedAt time.Time
	total     uint64
	recycle   uint64
	byUID     map[string]uint64
}

// NFSRule configures a host/subnet export rule for a shared folder.
type NFSRule struct {
	Host              string `json:"host"`
	Privilege         string `json:"privilege"` // "rw" | "ro"
	Squash            string `json:"squash"`    // "no_mapping" | "root_to_admin" | "root_to_guest" | "all_to_admin" | "all_to_guest"
	Security          string `json:"security"`  // "sys"
	Async             bool   `json:"async"`
	NonPrivilegedPort bool   `json:"non_privileged_port"`
	CrossMount        bool   `json:"cross_mount"`
}

// SharedFolderRecord persists a Btrfs subvolume shared folder inside vault.luks (config-enc/shared-folders.json).
type SharedFolderRecord struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	Description         string    `json:"description,omitempty"`
	VolumeID            string    `json:"volume_id"`
	SubvolumePath       string    `json:"subvolume_path"`
	HideInNetworkPlaces bool      `json:"hide_in_network_places"`
	HideUnreadable      bool      `json:"hide_unreadable"`
	RecycleBinEnabled   bool      `json:"recycle_bin_enabled"`
	RecycleBinAdminOnly bool      `json:"recycle_bin_admin_only"`
	ChecksumEnabled     bool      `json:"checksum_enabled"`
	Compression         string    `json:"compression"` // "zstd" | "lzo" | "none"
	QuotaValue          float64   `json:"quota_value,omitempty"`
	QuotaUnit           string    `json:"quota_unit,omitempty"` // "MB" | "GB" | "TB"
	QuotaBytes          uint64    `json:"quota_bytes,omitempty"`
	NFSRules            []NFSRule `json:"nfs_rules,omitempty"`
	CreatedAt           string    `json:"created_at"`
}

// SharedFolderView enriches SharedFolderRecord with live volume state, Btrfs usage, and per-UID footprint.
type SharedFolderView struct {
	SharedFolderRecord
	VolumeName       string            `json:"volume_name"`
	MountPath        string            `json:"mount_path"`
	NFSExportPath    string            `json:"nfs_export_path,omitempty"`
	SizeBytes        uint64            `json:"size_bytes"`
	RecycleSizeBytes uint64            `json:"recycle_size_bytes"`
	Status           string            `json:"status"` // "healthy" | "locked" | "degraded" | "missing"
	UserUsage        map[string]uint64 `json:"user_usage,omitempty"`
}

// SharedFoldersConfig stores all shared folder definitions in vault.luks.
type SharedFoldersConfig struct {
	Folders []SharedFolderRecord `json:"folders"`
}

// CreateSharedFolderRequest defines parameters to provision a new Btrfs shared folder.
type CreateSharedFolderRequest struct {
	Name                string  `json:"name"`
	Description         string  `json:"description,omitempty"`
	VolumeID            string  `json:"volume_id"`
	HideInNetworkPlaces bool    `json:"hide_in_network_places"`
	HideUnreadable      bool    `json:"hide_unreadable"`
	RecycleBinEnabled   bool    `json:"recycle_bin_enabled"`
	RecycleBinAdminOnly bool    `json:"recycle_bin_admin_only"`
	ChecksumEnabled     bool    `json:"checksum_enabled"`
	EnableCompression   bool    `json:"enable_compression"`
	Compression         string  `json:"compression,omitempty"` // "zstd" | "lzo" | "none"
	EnableQuota         bool    `json:"enable_quota"`
	QuotaValue          float64 `json:"quota_value,omitempty"`
	QuotaUnit           string  `json:"quota_unit,omitempty"`
}

// UpdateSharedFolderRequest updates mutable shared folder configuration and Btrfs qgroup quota.
type UpdateSharedFolderRequest struct {
	Description         *string    `json:"description,omitempty"`
	HideInNetworkPlaces *bool      `json:"hide_in_network_places,omitempty"`
	HideUnreadable      *bool      `json:"hide_unreadable,omitempty"`
	RecycleBinEnabled   *bool      `json:"recycle_bin_enabled,omitempty"`
	RecycleBinAdminOnly *bool      `json:"recycle_bin_admin_only,omitempty"`
	ChecksumEnabled     *bool      `json:"checksum_enabled,omitempty"`
	EnableCompression   *bool      `json:"enable_compression,omitempty"`
	Compression         *string    `json:"compression,omitempty"` // "zstd" | "lzo" | "none"
	EnableQuota         *bool      `json:"enable_quota,omitempty"`
	QuotaValue          *float64   `json:"quota_value,omitempty"`
	QuotaUnit           *string    `json:"quota_unit,omitempty"`
	NFSRules            *[]NFSRule `json:"nfs_rules,omitempty"`
}

// ListSharedFolders returns all configured shared folders enriched with volume health and cached per-UID usage.
func (m *Manager) ListSharedFolders() ([]SharedFolderView, error) {
	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return nil, err
	}
	vols, err := m.availableVolumeViews()
	if err != nil {
		return nil, err
	}
	return m.projectSharedFolderViews(cfg.Folders, vols), nil
}

// GetSharedFolder returns one shared folder view by ID or name.
func (m *Manager) GetSharedFolder(idOrName string) (SharedFolderView, error) {
	items, err := m.ListSharedFolders()
	if err != nil {
		return SharedFolderView{}, err
	}
	for _, item := range items {
		if item.ID == idOrName || strings.EqualFold(item.Name, idOrName) {
			return item, nil
		}
	}
	return SharedFolderView{}, fmt.Errorf("shared folder %q not found", idOrName)
}

func normalizeShareCompression(raw string, legacyEnable *bool, fallback string) (string, error) {
	c := strings.ToLower(strings.TrimSpace(raw))
	if c != "" {
		switch c {
		case "zstd", "lzo":
			return c, nil
		case "none", "no", "off", "disabled":
			return "none", nil
		default:
			return "", fmt.Errorf("unsupported Btrfs compression mode %q (expected none, zstd, or lzo)", raw)
		}
	}
	if legacyEnable != nil {
		if *legacyEnable {
			return "zstd", nil
		}
		return "none", nil
	}
	switch strings.ToLower(strings.TrimSpace(fallback)) {
	case "zstd", "lzo":
		return strings.ToLower(strings.TrimSpace(fallback)), nil
	default:
		return "none", nil
	}
}

func (m *Manager) applySubvolumeCompressionAndCoW(subvolPath string, checksumEnabled bool, compression string) {
	if strings.TrimSpace(subvolPath) == "" {
		return
	}
	if !checksumEnabled {
		// Explicitly set compression=none so the subvolume does not inherit volume-wide -o compress=zstd:3, then set NOCOW.
		_ = m.runBtrfsCmd("property", "set", subvolPath, "compression", "none")
		_ = runCmd("", nil, "chattr", "+C", subvolPath)
		return
	}
	_ = runCmd("", nil, "chattr", "-C", subvolPath)
	propVal := compression
	if propVal != "zstd" && propVal != "lzo" {
		propVal = "none"
	}
	_ = m.runBtrfsCmd("property", "set", subvolPath, "compression", propVal)
}

// CreateSharedFolder provisions a new encrypted Btrfs subvolume shared folder on an active mounted volume.
func (m *Manager) CreateSharedFolder(req CreateSharedFolderRequest) (SharedFolderView, error) {
	name := strings.TrimSpace(req.Name)
	if err := validateShareName(name); err != nil {
		return SharedFolderView{}, err
	}
	enComp := req.EnableCompression
	compression, compErr := normalizeShareCompression(req.Compression, &enComp, "none")
	if compErr != nil {
		return SharedFolderView{}, compErr
	}
	checksumEnabled := req.ChecksumEnabled
	if !checksumEnabled {
		compression = "none"
	}

	var quotaSpec runtime.QuotaSpec
	if req.EnableQuota {
		var qErr error
		quotaSpec, qErr = runtime.NormalizeQuotaSpec(req.QuotaValue, req.QuotaUnit)
		if qErr != nil {
			return SharedFolderView{}, qErr
		}
		if quotaSpec.Bytes == 0 {
			return SharedFolderView{}, errors.New("quota size must be greater than zero when quota is enabled")
		}
	}

	vol, err := m.resolveTargetVolume(strings.TrimSpace(req.VolumeID))
	if err != nil {
		return SharedFolderView{}, err
	}
	if !vol.Mounted {
		return SharedFolderView{}, fmt.Errorf("volume %q is locked or not mounted", vol.Name)
	}
	if vol.PoolHealthStatus == "crashed" {
		return SharedFolderView{}, fmt.Errorf("volume %q pool health is %s", vol.Name, vol.PoolHealthStatus)
	}

	m.sfMu.Lock()
	defer m.sfMu.Unlock()

	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return SharedFolderView{}, err
	}
	for _, existing := range cfg.Folders {
		if strings.EqualFold(existing.Name, name) {
			return SharedFolderView{}, fmt.Errorf("shared folder %q already exists", name)
		}
	}

	sharesParent := filepath.Join(filepath.Clean(vol.MountPath), sharesRootDir)
	if err := os.MkdirAll(sharesParent, 0o755); err != nil {
		return SharedFolderView{}, fmt.Errorf("prepare @shares root: %w", err)
	}
	subvolPath := filepath.Join(sharesParent, name)
	if err := m.createSubvolumeDir(subvolPath); err != nil {
		return SharedFolderView{}, err
	}

	m.applySubvolumeCompressionAndCoW(subvolPath, checksumEnabled, compression)

	if req.RecycleBinEnabled {
		if err := ensureRecycleDir(subvolPath, req.RecycleBinAdminOnly); err != nil {
			return SharedFolderView{}, err
		}
	}

	if quotaSpec.Bytes > 0 {
		m.applyBtrfsSubvolQuota(vol.MountPath, subvolPath, quotaSpec.Bytes)
	}

	rec := SharedFolderRecord{
		ID:                  generateShareID(name),
		Name:                name,
		Description:         strings.TrimSpace(req.Description),
		VolumeID:            vol.ID,
		SubvolumePath:       subvolPath,
		HideInNetworkPlaces: req.HideInNetworkPlaces,
		HideUnreadable:      req.HideUnreadable,
		RecycleBinEnabled:   req.RecycleBinEnabled,
		RecycleBinAdminOnly: req.RecycleBinAdminOnly,
		ChecksumEnabled:     checksumEnabled,
		Compression:         compression,
		QuotaValue:          quotaSpec.Value,
		QuotaUnit:           quotaSpec.Unit,
		QuotaBytes:          quotaSpec.Bytes,
		CreatedAt:           time.Now().UTC().Format(time.RFC3339),
	}
	cfg.Folders = append(cfg.Folders, rec)
	if err := m.saveSharedFoldersConfig(cfg); err != nil {
		return SharedFolderView{}, err
	}
	m.AppendStorageLog("INFO", "files", "Updated shared folder %q (%s)", rec.Name, rec.SubvolumePath)
	m.invalidateUsageCache(subvolPath)
	m.AppendStorageLog("INFO", "files", "Created shared folder %q on volume %s (%s)", rec.Name, vol.Name, rec.SubvolumePath)
	return m.projectSharedFolderViews([]SharedFolderRecord{rec}, []VolumeView{vol})[0], nil
}

// UpdateSharedFolder updates shared folder metadata, Recycle Bin settings, compression, and Btrfs qgroup limit.
func (m *Manager) UpdateSharedFolder(id string, req UpdateSharedFolderRequest) (SharedFolderView, error) {
	m.sfMu.Lock()
	defer m.sfMu.Unlock()

	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return SharedFolderView{}, err
	}
	idx := -1
	for i := range cfg.Folders {
		if cfg.Folders[i].ID == id || strings.EqualFold(cfg.Folders[i].Name, id) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return SharedFolderView{}, fmt.Errorf("shared folder %q not found", id)
	}

	rec := &cfg.Folders[idx]
	vol, _ := m.resolveTargetVolume(rec.VolumeID)

	if req.Description != nil {
		rec.Description = strings.TrimSpace(*req.Description)
	}
	if req.HideInNetworkPlaces != nil {
		rec.HideInNetworkPlaces = *req.HideInNetworkPlaces
	}
	if req.HideUnreadable != nil {
		rec.HideUnreadable = *req.HideUnreadable
	}
	if req.RecycleBinEnabled != nil {
		rec.RecycleBinEnabled = *req.RecycleBinEnabled
	}
	if req.RecycleBinAdminOnly != nil {
		rec.RecycleBinAdminOnly = *req.RecycleBinAdminOnly
	}
	if req.RecycleBinEnabled != nil || req.RecycleBinAdminOnly != nil {
		if rec.RecycleBinEnabled && vol.Mounted {
			_ = ensureRecycleDir(rec.SubvolumePath, rec.RecycleBinAdminOnly)
		}
	}
	if req.ChecksumEnabled != nil || req.Compression != nil || req.EnableCompression != nil {
		rawComp := ""
		if req.Compression != nil {
			rawComp = *req.Compression
		}
		nextComp, compErr := normalizeShareCompression(rawComp, req.EnableCompression, rec.Compression)
		if compErr != nil {
			return SharedFolderView{}, compErr
		}
		nextChecksum := rec.ChecksumEnabled
		if req.ChecksumEnabled != nil {
			nextChecksum = *req.ChecksumEnabled
		} else if (nextComp == "zstd" || nextComp == "lzo") && !nextChecksum {
			nextChecksum = true
		}
		if !nextChecksum {
			nextComp = "none"
		}
		rec.ChecksumEnabled = nextChecksum
		rec.Compression = nextComp
		if vol.Mounted {
			m.applySubvolumeCompressionAndCoW(rec.SubvolumePath, rec.ChecksumEnabled, rec.Compression)
		}
	}
	if req.EnableQuota != nil {
		if !*req.EnableQuota {
			rec.QuotaValue = 0
			rec.QuotaUnit = ""
			rec.QuotaBytes = 0
			if vol.Mounted {
				m.applyBtrfsSubvolQuota(vol.MountPath, rec.SubvolumePath, 0)
			}
		} else {
			val := rec.QuotaValue
			unit := rec.QuotaUnit
			if req.QuotaValue != nil {
				val = *req.QuotaValue
			}
			if req.QuotaUnit != nil {
				unit = *req.QuotaUnit
			}
			spec, qErr := runtime.NormalizeQuotaSpec(val, unit)
			if qErr != nil {
				return SharedFolderView{}, qErr
			}
			if spec.Bytes == 0 {
				return SharedFolderView{}, errors.New("quota size must be greater than zero")
			}
			rec.QuotaValue = spec.Value
			rec.QuotaUnit = spec.Unit
			rec.QuotaBytes = spec.Bytes
			if vol.Mounted {
				m.applyBtrfsSubvolQuota(vol.MountPath, rec.SubvolumePath, spec.Bytes)
			}
		}
	}
	if req.NFSRules != nil {
		normRules, rErr := sanitizeNFSRules(*req.NFSRules)
		if rErr != nil {
			return SharedFolderView{}, rErr
		}
		rec.NFSRules = normRules
	}

	if err := m.saveSharedFoldersConfig(cfg); err != nil {
		return SharedFolderView{}, err
	}
	m.AppendStorageLog("INFO", "files", "Updated shared folder %q (%s)", rec.Name, rec.SubvolumePath)
	vols := []VolumeView{}
	if vol.ID != "" {
		vols = append(vols, vol)
	}
	return m.projectSharedFolderViews([]SharedFolderRecord{*rec}, vols)[0], nil
}

// DeleteSharedFolder irreversibly deletes a shared folder's Btrfs subvolume and config record.
func (m *Manager) DeleteSharedFolder(id string, confirm bool) error {
	if !confirm {
		return errors.New("explicit delete confirmation is required")
	}
	m.sfMu.Lock()
	defer m.sfMu.Unlock()

	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return err
	}
	idx := -1
	for i := range cfg.Folders {
		if cfg.Folders[i].ID == id || strings.EqualFold(cfg.Folders[i].Name, id) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("shared folder %q not found", id)
	}
	target := cfg.Folders[idx]
	if target.Name != "" && os.Geteuid() == 0 {
		expPath := filepath.Join(nfsExportRoot, target.Name)
		_ = exec.Command("umount", "-l", expPath).Run()
		_ = os.Remove(expPath)
	}
	if target.SubvolumePath != "" {
		if err := m.deleteSubvolumeDir(target.SubvolumePath); err != nil && !IsFilesystemErrorIgnorableOnDelete(err) {
			return fmt.Errorf("remove subvolume %s: %w", target.SubvolumePath, err)
		}
	}
	cfg.Folders = append(cfg.Folders[:idx], cfg.Folders[idx+1:]...)
	if err := m.saveSharedFoldersConfig(cfg); err != nil {
		return err
	}
	m.invalidateUsageCache(target.SubvolumePath)
	m.AppendStorageLog("INFO", "files", "Deleted shared folder %q (%s)", target.Name, target.SubvolumePath)
	if m.rt != nil {
		validIDs := make([]string, 0, len(cfg.Folders))
		for _, f := range cfg.Folders {
			validIDs = append(validIDs, f.ID)
		}
		_ = m.rt.PurgeSharedFolderPermissions(id, validIDs)
	}
	return nil
}

// purgeSharedFoldersNotInVolumes removes orphan shared folder records whose volume_id no longer exists.
func (m *Manager) purgeSharedFoldersNotInVolumes(volumes []VolumeRecord) {
	validVols := make(map[string]bool, len(volumes))
	for _, v := range volumes {
		validVols[v.ID] = true
	}

	m.sfMu.Lock()
	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		m.sfMu.Unlock()
		return
	}
	kept := make([]SharedFolderRecord, 0, len(cfg.Folders))
	var removed []SharedFolderRecord
	for _, f := range cfg.Folders {
		if validVols[f.VolumeID] {
			kept = append(kept, f)
		} else {
			removed = append(removed, f)
		}
	}
	if len(removed) == 0 {
		m.sfMu.Unlock()
		return
	}
	cfg.Folders = kept
	_ = m.saveSharedFoldersConfig(cfg)
	m.sfMu.Unlock()

	validIDs := make([]string, 0, len(kept))
	for _, f := range kept {
		validIDs = append(validIDs, f.ID)
	}
	for _, target := range removed {
		if target.Name != "" && os.Geteuid() == 0 {
			expPath := filepath.Join(nfsExportRoot, target.Name)
			_ = exec.Command("umount", "-l", expPath).Run()
			_ = os.Remove(expPath)
		}
		if target.SubvolumePath != "" {
			m.invalidateUsageCache(target.SubvolumePath)
	m.AppendStorageLog("INFO", "files", "Deleted shared folder %q (%s)", target.Name, target.SubvolumePath)
		}
		if m.rt != nil {
			_ = m.rt.PurgeSharedFolderPermissions(target.ID, validIDs)
		}
	}
}

// EmptyRecycleBin removes all files inside one shared folder's #recycle directory while preserving the folder.
func (m *Manager) EmptyRecycleBin(id string) error {
	m.sfMu.Lock()
	defer m.sfMu.Unlock()

	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return err
	}
	for _, f := range cfg.Folders {
		if f.ID == id || strings.EqualFold(f.Name, id) {
			if err := clearRecycleContents(f.SubvolumePath, f.RecycleBinEnabled, f.RecycleBinAdminOnly); err != nil {
				return err
			}
			m.invalidateUsageCache(f.SubvolumePath)
			return nil
		}
	}
	return fmt.Errorf("shared folder %q not found", id)
}

// EmptyAllRecycleBins clears #recycle across every configured shared folder that has Recycle Bin enabled.
func (m *Manager) EmptyAllRecycleBins() (int, error) {
	res, err := m.CleanRecycleBins(RecycleBinCleanupRequest{
		Scope:  "all",
		Policy: "delete_all",
	})
	return res.FoldersScanned, err
}

// RecycleBinCleanupRequest configures a scheduled or manual Recycle Bin retention pass.
type RecycleBinCleanupRequest struct {
	Scope         string   `json:"scope"`           // "all" | "selected"
	FolderIDs     []string `json:"folder_ids"`      // folder IDs or names when scope=="selected"
	Policy        string   `json:"policy"`          // "delete_all" | "older_than_days" | "limit_size_mb"
	RetentionDays int      `json:"retention_days"`  // used when policy=="older_than_days"
	MaxSizeMB     int64    `json:"max_size_mb"`     // used when policy=="limit_size_mb"
	SizeOrder     string   `json:"size_order"`      // "largest_first" | "oldest_first"
}

// RecycleBinCleanupResult summarizes files and bytes reclaimed from #recycle folders.
type RecycleBinCleanupResult struct {
	FoldersScanned int      `json:"folders_scanned"`
	FilesDeleted   int      `json:"files_deleted"`
	BytesReclaimed int64    `json:"bytes_reclaimed"`
	Details        []string `json:"details"`
}

// ResolveSharedFolderPath returns the live subvolume path for a shared folder matched by ID or name.
func (m *Manager) ResolveSharedFolderPath(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("shared folder reference is required")
	}
	sf, err := m.GetSharedFolder(ref)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(sf.SubvolumePath) == "" {
		return "", fmt.Errorf("shared folder %q has no mounted path", sf.Name)
	}
	return sf.SubvolumePath, nil
}

// CleanRecycleBins applies a retention policy across all or selected shared folders' #recycle directories.
func (m *Manager) CleanRecycleBins(req RecycleBinCleanupRequest) (RecycleBinCleanupResult, error) {
	m.sfMu.Lock()
	defer m.sfMu.Unlock()

	cfg, err := m.loadSharedFoldersConfig()
	if err != nil {
		return RecycleBinCleanupResult{}, err
	}
	policy := strings.ToLower(strings.TrimSpace(req.Policy))
	if policy == "" {
		policy = "delete_all"
	}
	switch policy {
	case "delete_all", "older_than_days", "limit_size_mb":
	default:
		return RecycleBinCleanupResult{}, fmt.Errorf("unsupported recycle bin policy %q", req.Policy)
	}
	if policy == "older_than_days" && req.RetentionDays < 1 {
		req.RetentionDays = 1
	}
	if policy == "limit_size_mb" && req.MaxSizeMB < 1 {
		req.MaxSizeMB = 1
	}

	targetSet := make(map[string]struct{}, len(req.FolderIDs))
	for _, id := range req.FolderIDs {
		if t := strings.ToLower(strings.TrimSpace(id)); t != "" {
			targetSet[t] = struct{}{}
		}
	}
	selectedOnly := strings.EqualFold(strings.TrimSpace(req.Scope), "selected")

	res := RecycleBinCleanupResult{Details: []string{}}
	now := time.Now()
	for _, f := range cfg.Folders {
		if selectedOnly {
			_, byID := targetSet[strings.ToLower(f.ID)]
			_, byName := targetSet[strings.ToLower(f.Name)]
			if !byID && !byName {
				continue
			}
		} else if !f.RecycleBinEnabled {
			continue
		}
		if strings.TrimSpace(f.SubvolumePath) == "" {
			continue
		}
		res.FoldersScanned++
		deleted, reclaimed, cErr := cleanSingleRecycleBin(f.SubvolumePath, f.RecycleBinEnabled, f.RecycleBinAdminOnly, req, policy, now)
		if cErr != nil {
			return res, fmt.Errorf("clean recycle bin on %s: %w", f.Name, cErr)
		}
		res.FilesDeleted += deleted
		res.BytesReclaimed += reclaimed
		if deleted > 0 {
			m.invalidateUsageCache(f.SubvolumePath)
			res.Details = append(res.Details, fmt.Sprintf("%s: deleted %d file(s), reclaimed %d bytes", f.Name, deleted, reclaimed))
		} else {
			res.Details = append(res.Details, fmt.Sprintf("%s: clean (0 files removed)", f.Name))
		}
	}
	return res, nil
}

type recycleFileEntry struct {
	path    string
	size    int64
	modTime time.Time
}

func cleanSingleRecycleBin(subvolPath string, enabled, adminOnly bool, req RecycleBinCleanupRequest, policy string, now time.Time) (int, int64, error) {
	rDir := filepath.Join(subvolPath, recycleDirName)
	info, err := os.Lstat(rDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return 0, 0, nil
	}

	var files []recycleFileEntry
	var dirs []string
	var totalBytes int64
	walkErr := filepath.WalkDir(rDir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || p == rDir {
			return wErr
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		fi, lErr := d.Info()
		if lErr != nil {
			return lErr
		}
		files = append(files, recycleFileEntry{
			path:    p,
			size:    fi.Size(),
			modTime: fi.ModTime(),
		})
		totalBytes += fi.Size()
		return nil
	})
	if walkErr != nil {
		return 0, 0, walkErr
	}

	deleted := 0
	var reclaimed int64
	switch policy {
	case "delete_all":
		for _, f := range files {
			if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
				return deleted, reclaimed, err
			}
			deleted++
			reclaimed += f.size
		}
	case "older_than_days":
		cutoff := now.Add(-time.Duration(req.RetentionDays) * 24 * time.Hour)
		for _, f := range files {
			if !f.modTime.Before(cutoff) {
				continue
			}
			if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
				return deleted, reclaimed, err
			}
			deleted++
			reclaimed += f.size
		}
	case "limit_size_mb":
		limitBytes := req.MaxSizeMB * 1024 * 1024
		if totalBytes > limitBytes {
			if strings.EqualFold(req.SizeOrder, "largest_first") {
				sort.Slice(files, func(i, j int) bool {
					if files[i].size == files[j].size {
						return files[i].modTime.Before(files[j].modTime)
					}
					return files[i].size > files[j].size
				})
			} else {
				sort.Slice(files, func(i, j int) bool {
					return files[i].modTime.Before(files[j].modTime)
				})
			}
			remaining := totalBytes
			for _, f := range files {
				if remaining <= limitBytes {
					break
				}
				if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
					return deleted, reclaimed, err
				}
				deleted++
				reclaimed += f.size
				remaining -= f.size
			}
		}
	}

	// Prune empty subdirectories deepest-first while keeping rDir intact.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		entries, rErr := os.ReadDir(d)
		if rErr == nil && len(entries) == 0 {
			_ = os.Remove(d)
		}
	}
	if enabled {
		_ = os.Chmod(rDir, recycleMode(adminOnly))
	}
	return deleted, reclaimed, nil
}

// SyncUserHomeSubvolume creates or updates @homes/<username> Btrfs subvolume and qgroup limit (Option A hybrid quota).
func (m *Manager) SyncUserHomeSubvolume(username string, uid, gid int, quotaBytes uint64) (synced bool, homePath string, err error) {
	username = strings.TrimSpace(username)
	if username == "" || username == "." || username == ".." || strings.ContainsAny(username, `/\`) {
		return false, "", fmt.Errorf("invalid username %q", username)
	}
	if username == "guest" {
		return false, "", fmt.Errorf("user %q does not have a home directory", username)
	}
	if m.rt != nil {
		users, _, snapErr := m.rt.IdentitySnapshot()
		if snapErr == nil {
			found := false
			for _, u := range users {
				if u.Username == username {
					found = true
					if uid <= 0 {
						uid = u.UID
					}
					break
				}
			}
			if !found {
				return false, "", fmt.Errorf("user %q not found", username)
			}
		}
	}
	if gid <= 0 {
		gid = 1001
	}
	locCfg, err := m.loadLocationsConfig()
	if err != nil {
		return false, "", err
	}
	if !locCfg.UserHomeEnabled {
		return false, "", nil
	}
	volID := locCfg.Roles[RoleUserHome]
	if volID == "" {
		return false, "", nil
	}
	vol, err := m.resolveTargetVolume(volID)
	if err != nil || !vol.Mounted {
		return false, "", nil
	}
	homesParent, err := ensureRoleDir(vol.MountPath, "@homes")
	if err != nil {
		return false, "", err
	}
	homePath = filepath.Join(homesParent, username)
	if err := m.createSubvolumeDir(homePath); err != nil {
		return false, "", err
	}
	if os.Geteuid() == 0 && uid > 0 {
		_ = os.Chown(homePath, uid, gid)
	}
	_ = os.Chmod(homePath, 0o700)
	m.applyBtrfsSubvolQuota(vol.MountPath, homePath, quotaBytes)
	return true, homePath, nil
}

// ApplyFolderACLs applies POSIX ACL rules for users and groups on a shared folder's Btrfs subvolume.
func (m *Manager) ApplyFolderACLs(folderID string, userPerms, groupPerms map[string]string) error {
	sf, err := m.GetSharedFolder(folderID)
	if err != nil {
		return err
	}
	if sf.SubvolumePath == "" {
		return errors.New("shared folder subvolume path is empty")
	}

	m.sfHookMu.Lock()
	hook := m.aclCmdHook
	m.sfHookMu.Unlock()

	userIDs := make(map[string]int)
	groupIDs := make(map[string]int)
	if hook == nil && os.Geteuid() == 0 && m.rt != nil {
		if users, groups, snapErr := m.rt.IdentitySnapshot(); snapErr == nil {
			for _, u := range users {
				if u.UID > 0 {
					userIDs[u.Username] = u.UID
				}
			}
			for _, g := range groups {
				if g.GID > 0 {
					groupIDs[g.Name] = g.GID
				}
			}
		}
	}

	specs := make([]string, 0, (len(userPerms)+len(groupPerms))*2)
	for user, perm := range userPerms {
		if acl := aclFlagForPerm(perm); acl != "" {
			principal := user
			if uid, ok := userIDs[user]; ok && uid > 0 {
				principal = strconv.Itoa(uid)
			}
			specs = append(specs, "u:"+principal+":"+acl, "d:u:"+principal+":"+acl)
		}
	}
	for grp, perm := range groupPerms {
		if acl := aclFlagForPerm(perm); acl != "" {
			principal := grp
			if gid, ok := groupIDs[grp]; ok && gid > 0 {
				principal = strconv.Itoa(gid)
			}
			specs = append(specs, "g:"+principal+":"+acl, "d:g:"+principal+":"+acl)
		}
	}
	if len(specs) == 0 {
		return nil
	}
	args := []string{"-m", strings.Join(specs, ","), sf.SubvolumePath}
	if hook != nil {
		return hook(args)
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if _, lookErr := exec.LookPath("setfacl"); lookErr != nil {
		return nil
	}
	return runCmd("", nil, "setfacl", args...)
}

// SyncAllSharedFolderACLs synchronizes Linux POSIX ACLs on every mounted shared folder subvolume
// based on effective permissions in users.json and groups.json so smbd and sshd enforce exact access.
func (m *Manager) SyncAllSharedFolderACLs() error {
	if m.rt == nil {
		return nil
	}
	folders, err := m.ListSharedFolders()
	if err != nil {
		return err
	}
	users, groups, err := m.rt.IdentitySnapshot()
	if err != nil {
		return err
	}
	m.sfHookMu.Lock()
	hook := m.aclCmdHook
	m.sfHookMu.Unlock()

	_, hasSetfacl := exec.LookPath("setfacl")
	isRoot := os.Geteuid() == 0

	for _, sf := range folders {
		if sf.SubvolumePath == "" || sf.Status == "locked" || sf.Status == "missing" {
			continue
		}
		if _, stErr := os.Stat(sf.SubvolumePath); stErr != nil {
			continue
		}
		parent := filepath.Dir(sf.SubvolumePath)
		if isRoot && hook == nil {
			_ = os.Chmod(filepath.Dir(parent), 0o755)
			_ = os.Chmod(parent, 0o755)
			_ = os.Chmod(sf.SubvolumePath, 0o750)
		}

		specs := []string{"u::rwx", "g::---", "o::---", "m::rwx", "d:u::rwx", "d:g::---", "d:o::---", "d:m::rwx"}
		for _, u := range users {
			if u.Username == "" || u.Username == "guest" {
				continue
			}
			perm := runtime.FolderPermNoAccess
			if !u.IsDeactivatedAt(time.Now().UTC()) {
				perm = runtime.ResolveFolderPermission(u, groups, sf.ID)
			}
			acl := aclFlagForPerm(perm)
			if acl == "" {
				acl = "---"
			}
			principal := u.Username
			if u.UID > 0 {
				principal = strconv.Itoa(u.UID)
			}
			specs = append(specs, "u:"+principal+":"+acl, "d:u:"+principal+":"+acl)
		}
		if hook != nil {
			_ = hook([]string{"-m", strings.Join(specs, ","), sf.SubvolumePath})
			continue
		}
		if !isRoot || hasSetfacl != nil {
			continue
		}
		if err := runCmd("", nil, "setfacl", "-b", sf.SubvolumePath); err != nil {
			log.Printf("warning: setfacl -b on %s failed: %v", sf.SubvolumePath, err)
		}
		if err := runCmd("", nil, "setfacl", "-m", strings.Join(specs, ","), sf.SubvolumePath); err != nil {
			log.Printf("warning: setfacl -m on %s failed: %v", sf.SubvolumePath, err)
		}
		// Apply non-default ACLs recursively to existing entries inside the share so existing files inherit updates.
		var fileSpecs []string
		for _, sp := range specs {
			if !strings.HasPrefix(sp, "d:") {
				fileSpecs = append(fileSpecs, sp)
			}
		}
		if len(fileSpecs) > 0 {
			if err := runCmd("", nil, "setfacl", "-R", "-m", strings.Join(fileSpecs, ","), sf.SubvolumePath); err != nil {
				log.Printf("warning: setfacl -R -m on %s failed: %v", sf.SubvolumePath, err)
			}
		}
	}
	return nil
}

func sanitizeNFSRules(in []NFSRule) ([]NFSRule, error) {
	if len(in) == 0 {
		return []NFSRule{}, nil
	}
	out := make([]NFSRule, 0, len(in))
	for _, r := range in {
		host := strings.TrimSpace(r.Host)
		if host == "" {
			return nil, errors.New("NFS rule host or CIDR cannot be empty")
		}
		if strings.ContainsAny(host, " \t\r\n()") {
			return nil, fmt.Errorf("invalid NFS host pattern %q", host)
		}
		priv := strings.ToLower(strings.TrimSpace(r.Privilege))
		if priv == "" {
			priv = "ro"
		}
		if priv != "rw" && priv != "ro" {
			return nil, fmt.Errorf("invalid NFS privilege %q (expected rw or ro)", r.Privilege)
		}
		squash := strings.ToLower(strings.TrimSpace(r.Squash))
		if squash == "" {
			squash = "no_mapping"
		}
		switch squash {
		case "no_mapping", "root_to_admin", "root_to_guest", "all_to_admin", "all_to_guest":
		default:
			return nil, fmt.Errorf("invalid NFS squash mode %q", r.Squash)
		}
		sec := strings.ToLower(strings.TrimSpace(r.Security))
		if sec == "" {
			sec = "sys"
		}
		if sec != "sys" {
			return nil, fmt.Errorf("unsupported NFS security %q (only sys is supported)", r.Security)
		}
		out = append(out, NFSRule{
			Host:              host,
			Privilege:         priv,
			Squash:            squash,
			Security:          sec,
			Async:             r.Async,
			NonPrivilegedPort: r.NonPrivilegedPort,
			CrossMount:        r.CrossMount,
		})
	}
	return out, nil
}

// ExportPermissionsReport builds a CSV permission matrix across all shared folders, users, and groups.
func (m *Manager) ExportPermissionsReport() ([]byte, error) {
	folders, err := m.ListSharedFolders()
	if err != nil {
		return nil, err
	}
	var usersCfg runtime.UsersConfig
	var groupsCfg runtime.GroupsConfig
	if m.rt != nil {
		if raw, rErr := m.rt.ReadVaultFile("users.json"); rErr == nil {
			_ = json.Unmarshal(raw, &usersCfg)
		}
		if raw, rErr := m.rt.ReadVaultFile("groups.json"); rErr == nil {
			_ = json.Unmarshal(raw, &groupsCfg)
		}
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"SharedFolder", "Volume", "Quota", "Principal", "Type", "DirectPermission", "EffectivePermission"})

	groupMap := make(map[string]runtime.IdentityGroup, len(groupsCfg.Groups))
	for _, g := range groupsCfg.Groups {
		groupMap[g.Name] = g
	}

	for _, sf := range folders {
		quotaStr := "Unlimited"
		if sf.QuotaBytes > 0 {
			quotaStr = fmt.Sprintf("%.2f %s", sf.QuotaValue, sf.QuotaUnit)
		}
		for _, g := range groupsCfg.Groups {
			direct := g.FolderPerms[sf.ID]
			if direct == "" {
				direct = "unset"
			}
			_ = w.Write([]string{sf.Name, sf.VolumeName, quotaStr, g.Name, "Group", direct, direct})
		}
		for _, u := range usersCfg.Users {
			direct := u.FolderPerms[sf.ID]
			if direct == "" {
				direct = "inherit"
			}
			var uGroups []runtime.IdentityGroup
			for _, gn := range u.Groups {
				if grp, ok := groupMap[gn]; ok {
					uGroups = append(uGroups, grp)
				}
			}
			eff := runtime.ResolveFolderPermission(u, uGroups, sf.ID)
			_ = w.Write([]string{sf.Name, sf.VolumeName, quotaStr, u.Username, "User", direct, eff})
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ComputeFolderUserUsage scans root and returns total bytes, recycle bin bytes, and per-UID byte totals (cached 30s, non-blocking after 800ms).
func (m *Manager) ComputeFolderUserUsage(root string) (totalBytes uint64, recycleBytes uint64, byUID map[string]uint64) {
	now := time.Now().UTC()
	var staleEntry *cachedUserUsage
	m.sfCacheMu.Lock()
	if m.sfUsageCache == nil {
		m.sfUsageCache = make(map[string]cachedUserUsage)
	}
	if cached, ok := m.sfUsageCache[root]; ok {
		if now.Sub(cached.fetchedAt) < userUsageCacheTTL {
			m.sfCacheMu.Unlock()
			return cached.total, cached.recycle, cloneUIDUsageMap(cached.byUID)
		}
		cp := cached
		staleEntry = &cp
	}
	if m.sfUsageInFlight == nil {
		m.sfUsageInFlight = make(map[string]chan struct{})
	}
	ch, running := m.sfUsageInFlight[root]
	if !running {
		ch = make(chan struct{})
		m.sfUsageInFlight[root] = ch
		go func() {
			total, recycle, usage := scanFolderUIDUsage(root)
			m.sfCacheMu.Lock()
			if m.sfUsageCache == nil {
				m.sfUsageCache = make(map[string]cachedUserUsage)
			}
			m.sfUsageCache[root] = cachedUserUsage{
				fetchedAt: time.Now().UTC(),
				total:     total,
				recycle:   recycle,
				byUID:     cloneUIDUsageMap(usage),
			}
			delete(m.sfUsageInFlight, root)
			close(ch)
			m.sfCacheMu.Unlock()
		}()
	}
	m.sfCacheMu.Unlock()

	if staleEntry != nil {
		return staleEntry.total, staleEntry.recycle, cloneUIDUsageMap(staleEntry.byUID)
	}

	timer := time.NewTimer(800 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ch:
		m.sfCacheMu.Lock()
		if cached, ok := m.sfUsageCache[root]; ok {
			m.sfCacheMu.Unlock()
			return cached.total, cached.recycle, cloneUIDUsageMap(cached.byUID)
		}
		m.sfCacheMu.Unlock()
	case <-timer.C:
	}
	return 0, 0, map[string]uint64{}
}

func (m *Manager) invalidateUsageCache(root string) {
	m.sfCacheMu.Lock()
	if m.sfUsageCache != nil {
		delete(m.sfUsageCache, root)
	}
	m.sfCacheMu.Unlock()
	m.invalidateDirSizeCache(root)
}

func scanFolderUIDUsage(root string) (totalBytes uint64, recycleBytes uint64, byUID map[string]uint64) {
	byUID = make(map[string]uint64)
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return 0, 0, byUID
	}
	recyclePrefix := filepath.Join(filepath.Clean(root), recycleDirName) + string(filepath.Separator)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		fi, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		sz := uint64(max(int64(0), fi.Size()))
		totalBytes += sz
		if p == filepath.Join(root, recycleDirName) || strings.HasPrefix(p, recyclePrefix) {
			recycleBytes += sz
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			uidKey := strconv.FormatUint(uint64(st.Uid), 10)
			byUID[uidKey] += sz
		}
		return nil
	})
	return totalBytes, recycleBytes, byUID
}

// SetTestSharedFolderHooks configures custom volume lookup, btrfs, and setfacl hooks for deterministic testing.
func (m *Manager) SetTestSharedFolderHooks(volsFn func() ([]VolumeView, error), btrfsFn, aclFn func(args []string) error) {
	m.sfHookMu.Lock()
	m.volumesHook = volsFn
	m.btrfsCmdHook = btrfsFn
	m.aclCmdHook = aclFn
	m.sfHookMu.Unlock()
}

func (m *Manager) availableVolumeViews() ([]VolumeView, error) {
	m.sfHookMu.Lock()
	hook := m.volumesHook
	m.sfHookMu.Unlock()
	if hook != nil {
		return hook()
	}
	ov, err := m.OverviewCached(context.Background())
	if err != nil {
		return nil, err
	}
	if len(ov.Volumes) > 0 {
		return ov.Volumes, nil
	}
	// During early boot cold-start, OverviewCached may return an empty slice while disk scanning is in progress;
	// fall back to persisted volume records that are already mounted in /proc/mounts.
	cfg, cerr := m.loadConfig()
	if cerr != nil || len(cfg.Volumes) == 0 {
		return ov.Volumes, nil
	}
	mountsRaw, _ := os.ReadFile("/proc/mounts")
	mountsText := string(mountsRaw)
	var fallback []VolumeView
	for _, vol := range cfg.Volumes {
		mntPath := filepath.Join("/mnt/volumes", vol.ID)
		if !strings.Contains(mountsText, " "+mntPath+" ") {
			continue
		}
		vv := VolumeView{
			VolumeRecord:     vol,
			Mounted:          true,
			State:            "healthy",
			PoolHealthStatus: "healthy",
		}
		var st syscall.Statfs_t
		if serr := syscall.Statfs(mntPath, &st); serr == nil && st.Bsize > 0 {
			vv.TotalBytes = st.Blocks * uint64(st.Bsize)
			vv.FreeBytes = st.Bavail * uint64(st.Bsize)
			if vv.TotalBytes >= vv.FreeBytes {
				vv.UsedBytes = vv.TotalBytes - vv.FreeBytes
			}
		}
		fallback = append(fallback, vv)
	}
	return fallback, nil
}

func (m *Manager) resolveTargetVolume(volumeID string) (VolumeView, error) {
	if volumeID == "" {
		return VolumeView{}, errors.New("volume_id is required")
	}
	vols, err := m.availableVolumeViews()
	if err != nil {
		return VolumeView{}, err
	}
	for _, v := range vols {
		if v.ID == volumeID || v.Name == volumeID {
			return v, nil
		}
	}
	return VolumeView{}, fmt.Errorf("volume %q not found", volumeID)
}

func (m *Manager) projectSharedFolderViews(records []SharedFolderRecord, vols []VolumeView) []SharedFolderView {
	volMap := make(map[string]VolumeView, len(vols))
	for _, v := range vols {
		volMap[v.ID] = v
	}
	out := make([]SharedFolderView, 0, len(records))
	for _, r := range records {
		view := SharedFolderView{
			SharedFolderRecord: r,
			NFSExportPath:      filepath.Join(nfsExportRoot, r.Name),
			Status:             "healthy",
		}
		if v, ok := volMap[r.VolumeID]; ok {
			view.VolumeName = v.Name
			view.MountPath = v.MountPath
			if !v.Mounted {
				view.Status = "locked"
			} else if v.PoolHealthStatus == "crashed" {
				view.Status = "crashed"
			} else if isMountReadOnly(v.MountPath) {
				view.Status = "read_only"
			} else if _, err := os.Stat(r.SubvolumePath); os.IsNotExist(err) {
				view.Status = "missing"
			} else {
				tot, rec, byUID := m.ComputeFolderUserUsage(r.SubvolumePath)
				view.SizeBytes = tot
				view.RecycleSizeBytes = rec
				view.UserUsage = byUID
			}
		} else {
			view.Status = "missing"
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (m *Manager) loadSharedFoldersConfig() (SharedFoldersConfig, error) {
	if m.rt == nil {
		return SharedFoldersConfig{Folders: []SharedFolderRecord{}}, errors.New("runtime manager unavailable")
	}
	data, err := m.rt.ReadVaultFile(sharedFoldersVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SharedFoldersConfig{Folders: []SharedFolderRecord{}}, nil
		}
		return SharedFoldersConfig{Folders: []SharedFolderRecord{}}, err
	}
	var cfg SharedFoldersConfig
	if len(data) > 0 {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return SharedFoldersConfig{}, fmt.Errorf("parse %s: %w", sharedFoldersVaultFile, err)
		}
	}
	if cfg.Folders == nil {
		cfg.Folders = []SharedFolderRecord{}
	}
	return cfg, nil
}

func (m *Manager) saveSharedFoldersConfig(cfg SharedFoldersConfig) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	if cfg.Folders == nil {
		cfg.Folders = []SharedFolderRecord{}
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return m.rt.WriteVaultFile(sharedFoldersVaultFile, append(data, '\n'))
}

func (m *Manager) runBtrfsCmd(args ...string) error {
	m.sfHookMu.Lock()
	hook := m.btrfsCmdHook
	m.sfHookMu.Unlock()
	if hook != nil {
		return hook(args)
	}
	return runCmd("", nil, "btrfs", args...)
}

func (m *Manager) createSubvolumeDir(path string) error {
	if info, err := os.Stat(path); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", path)
		}
		return nil
	}
	if err := m.runBtrfsCmd("subvolume", "create", path); err == nil {
		return nil
	}
	return os.MkdirAll(path, 0o755)
}

func (m *Manager) deleteSubvolumeDir(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	if err := m.runBtrfsCmd("subvolume", "delete", path); err == nil {
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			return nil
		}
	}
	return os.RemoveAll(path)
}

func (m *Manager) applyBtrfsSubvolQuota(mountPath, subvolPath string, quotaBytes uint64) {
	if mountPath == "" || subvolPath == "" {
		return
	}
	_ = m.runBtrfsCmd("quota", "enable", mountPath)
	limitArg := "none"
	if quotaBytes > 0 {
		limitArg = strconv.FormatUint(quotaBytes, 10)
	}
	_ = m.runBtrfsCmd("qgroup", "limit", limitArg, subvolPath)
}

func validateShareName(name string) error {
	if !validShareNameRe.MatchString(name) {
		return errors.New("shared folder name must be 1-64 alphanumeric characters (plus '.', '_', '-', space)")
	}
	if strings.ContainsAny(name, `/\`) {
		return errors.New("shared folder name cannot contain path separators")
	}
	if _, reserved := reservedShareNames[strings.ToLower(name)]; reserved {
		return fmt.Errorf("shared folder name %q is reserved", name)
	}
	return nil
}

func ensureRecycleDir(subvolPath string, adminOnly bool) error {
	rDir := filepath.Join(subvolPath, recycleDirName)
	if err := os.MkdirAll(rDir, recycleMode(adminOnly)); err != nil {
		return fmt.Errorf("create recycle bin: %w", err)
	}
	return os.Chmod(rDir, recycleMode(adminOnly))
}

func clearRecycleContents(subvolPath string, enabled, adminOnly bool) error {
	rDir := filepath.Join(subvolPath, recycleDirName)
	entries, err := os.ReadDir(rDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(rDir, entry.Name())); err != nil {
			return err
		}
	}
	if enabled {
		_ = os.Chmod(rDir, recycleMode(adminOnly))
	}
	return nil
}

func recycleMode(adminOnly bool) os.FileMode {
	if adminOnly {
		return 0o700
	}
	return 0o770
}

func aclFlagForPerm(perm string) string {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case runtime.FolderPermReadWrite:
		return "rwX"
	case runtime.FolderPermReadOnly:
		return "r-X"
	case runtime.FolderPermNoAccess:
		return "---"
	default:
		return ""
	}
}

func generateShareID(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range low {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == '-' || r == '_' || r == ' ' {
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "share"
	}
	return "sf-" + slug
}

func cloneUIDUsageMap(in map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// DeleteUserHomeSubvolume removes @homes/<username> Btrfs subvolume when a user is deleted.
func (m *Manager) DeleteUserHomeSubvolume(username string) error {
	username = strings.TrimSpace(username)
	if username == "" || username == "." || username == ".." || strings.ContainsAny(username, `/\`) || username == "guest" {
		return nil
	}
	locCfg, err := m.loadLocationsConfig()
	if err != nil {
		return err
	}
	if volID := locCfg.Roles[RoleUserHome]; volID != "" {
		if vol, vErr := m.resolveTargetVolume(volID); vErr == nil && vol.Mounted && vol.MountPath != "" {
			homePath := filepath.Join(filepath.Clean(vol.MountPath), "@homes", username)
			if _, stErr := os.Stat(homePath); stErr == nil {
				if dErr := m.deleteSubvolumeDir(homePath); dErr != nil {
					return dErr
				}
				m.invalidateUsageCache(homePath)
			}
		}
	}
	return nil
}
