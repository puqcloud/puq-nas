// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	appsStorageLedgerVaultFile    = "apps-storage-ledger.json"
	dockerUnusedImagesVirtualPath = "docker-unused-images"
)

// AppTrackedPath records a persistent or external directory ever associated with an app.
type AppTrackedPath struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // app_root | slot | user_instance | rollback_snapshot | backup_storage | config_path | shared_folder_ref | runtime_dir
	SlotID     string `json:"slot_id,omitempty"`
	Label      string `json:"label"`
	HostPath   string `json:"host_path"`
	VolumeID   string `json:"volume_id,omitempty"`
	Deletable  bool   `json:"deletable"`
	RecordedAt string `json:"recorded_at"`
}

// AppStorageLedgerEntry stores the historical storage footprint of an app across install/uninstall/migration cycles.
type AppStorageLedgerEntry struct {
	AppID         string           `json:"app_id"`
	AppName       string           `json:"app_name"`
	Developer     string           `json:"developer,omitempty"`
	LastVersion   string           `json:"last_version,omitempty"`
	Installed     bool             `json:"installed"`
	InstalledAt   string           `json:"installed_at,omitempty"`
	UpdatedAt     string           `json:"updated_at,omitempty"`
	UninstalledAt string           `json:"uninstalled_at,omitempty"`
	DeleteDataReq *bool            `json:"delete_data_requested,omitempty"`
	Paths         []AppTrackedPath `json:"paths"`
}

// AppGarbageItem describes a single orphaned directory, snapshot, or protected reference on disk.
type AppGarbageItem struct {
	ID             string `json:"id"`
	AppID          string `json:"app_id"`
	Kind           string `json:"kind"`
	Reason         string `json:"reason"`
	SlotID         string `json:"slot_id,omitempty"`
	Label          string `json:"label"`
	HostPath       string `json:"host_path"`
	VolumeID       string `json:"volume_id,omitempty"`
	VolumeName     string `json:"volume_name,omitempty"`
	SizeBytes      int64  `json:"size_bytes"`
	SubvolumeCount int    `json:"subvolume_count"`
	Deletable      bool   `json:"deletable"`
	ProtectedNote  string `json:"protected_note,omitempty"`
	ModTime        string `json:"mod_time,omitempty"`
}

// AppGarbageGroup aggregates orphaned data and protected references by application ID.
type AppGarbageGroup struct {
	AppID            string           `json:"app_id"`
	AppName          string           `json:"app_name"`
	Developer        string           `json:"developer,omitempty"`
	LastVersion      string           `json:"last_version,omitempty"`
	AppInstalled     bool             `json:"app_installed"`
	UninstalledAt    string           `json:"uninstalled_at,omitempty"`
	ReclaimableBytes int64            `json:"reclaimable_bytes"`
	ReclaimableCount int              `json:"reclaimable_count"`
	Items            []AppGarbageItem `json:"items"`
}

// AppGarbageOverview summarizes all detected orphaned app directories and ledger coverage.
type AppGarbageOverview struct {
	Groups                []AppGarbageGroup `json:"groups"`
	OrphanAppsCount       int               `json:"orphan_apps_count"`
	ReclaimableItemsCount int               `json:"reclaimable_items_count"`
	ReclaimableBytes      int64             `json:"reclaimable_bytes"`
	ProtectedRefsCount    int               `json:"protected_refs_count"`
	TrackedAppsCount      int               `json:"tracked_apps_count"`
}

// AppGarbageCleanResult reports deleted orphaned app paths and reclaimed bytes.
type AppGarbageCleanResult struct {
	RemovedCount   int      `json:"removed_count"`
	ReclaimedBytes int64    `json:"reclaimed_bytes"`
	RemovedPaths   []string `json:"removed_paths"`
}

func deterministicPathID(appID, cleanPath string) string {
	sum := sha256.Sum256([]byte(appID + "|" + cleanPath))
	return hex.EncodeToString(sum[:8])
}

func extractVolumeIDFromPath(hostPath string) string {
	clean := filepath.Clean(hostPath)
	const prefix = "/mnt/volumes/"
	if !strings.HasPrefix(clean, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(clean, prefix)
	if idx := strings.IndexByte(rest, '/'); idx > 0 {
		return rest[:idx]
	}
	return rest
}

func deriveAppRootFromPath(appID, hostPath string) string {
	clean := filepath.Clean(hostPath)
	marker := "/@puq-apps/" + appID
	if idx := strings.Index(clean, marker); idx >= 0 {
		after := clean[idx+len(marker):]
		if after == "" || strings.HasPrefix(after, "/") {
			return clean[:idx+len(marker)]
		}
	}
	if strings.HasPrefix(clean, "/mnt/volumes/") && !strings.Contains(clean, "/@") {
		return filepath.Join(clean, "@puq-apps", appID)
	}
	return ""
}

func isProtectedUserSharePath(cleanPath string) bool {
	return strings.Contains(cleanPath, "/@shares") ||
		strings.Contains(cleanPath, "/@homes")
}

func isAllowedDeletableAppPath(appID, cleanPath string) bool {
	if cleanPath == "" || cleanPath == "/" || isProtectedUserSharePath(cleanPath) {
		return false
	}
	for _, forbidden := range []string{"/@puq-vms", "/@puq-docker", "/@puq-system", "/@puq-san", "/@puq-logs"} {
		if strings.Contains(cleanPath, forbidden) {
			return false
		}
	}
	if strings.Contains(cleanPath, "/@puq-apps/"+appID) {
		return true
	}
	if strings.Contains(cleanPath, "/@puq-apps/.snapshots/"+appID+"-pre-") {
		return true
	}
	if appID == "puq-nas-app-backup-center" && (strings.HasSuffix(cleanPath, "/@puq-backups") || strings.HasSuffix(cleanPath, "/.puq-bp-staging")) {
		return true
	}
	return false
}

func isSafeAppGarbageDeleteTarget(item AppGarbageItem, runBaseDir string) bool {
	if item.HostPath == dockerUnusedImagesVirtualPath && item.AppID == "docker-engine-cache" {
		return item.Deletable
	}
	clean := filepath.Clean(item.HostPath)
	if !item.Deletable || clean == "" || clean == "/" || clean == "." {
		return false
	}
	if isAllowedDeletableAppPath(item.AppID, clean) {
		return true
	}
	if runBaseDir != "" {
		cleanRun := filepath.Clean(runBaseDir)
		if clean == filepath.Join(cleanRun, item.AppID) {
			return true
		}
	}
	return false
}

func (m *Manager) loadStorageLedgerFromVault() {
	if m.systemClient == nil {
		return
	}
	raw, err := m.systemClient.ReadVaultFile(appsStorageLedgerVaultFile)
	if err != nil {
		return
	}
	var entries []*AppStorageLedgerEntry
	if json.Unmarshal(raw, &entries) != nil {
		return
	}
	m.mu.Lock()
	if m.storageLedger == nil {
		m.storageLedger = make(map[string]*AppStorageLedgerEntry)
	}
	for _, e := range entries {
		if e != nil && e.AppID != "" {
			m.storageLedger[e.AppID] = e
		}
	}
	m.mu.Unlock()
}

func (m *Manager) saveStorageLedgerToVault() {
	if m.systemClient == nil {
		return
	}
	m.mu.RLock()
	list := make([]*AppStorageLedgerEntry, 0, len(m.storageLedger))
	for _, e := range m.storageLedger {
		list = append(list, e)
	}
	m.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].AppID < list[j].AppID })
	raw, _ := json.MarshalIndent(list, "", "  ")
	_ = m.systemClient.WriteVaultFile(appsStorageLedgerVaultFile, append(raw, '\n'))
}

func upsertLedgerPathLocked(entry *AppStorageLedgerEntry, tp AppTrackedPath) bool {
	clean := filepath.Clean(strings.TrimSpace(tp.HostPath))
	if clean == "" || clean == "." || clean == "/" {
		return false
	}
	tp.HostPath = clean
	tp.ID = deterministicPathID(entry.AppID, clean)
	if tp.VolumeID == "" {
		tp.VolumeID = extractVolumeIDFromPath(clean)
	}
	if tp.RecordedAt == "" {
		tp.RecordedAt = nowRFC3339()
	}
	for i := range entry.Paths {
		if entry.Paths[i].HostPath == clean {
			if tp.Label != "" {
				entry.Paths[i].Label = tp.Label
			}
			if tp.SlotID != "" {
				entry.Paths[i].SlotID = tp.SlotID
			}
			entry.Paths[i].Deletable = entry.Paths[i].Deletable && tp.Deletable
			return false
		}
	}
	entry.Paths = append(entry.Paths, tp)
	return true
}

func (m *Manager) syncInstalledAppFootprintLocked(app *InstalledApp) bool {
	if app == nil || app.ID == "" {
		return false
	}
	if m.storageLedger == nil {
		m.storageLedger = make(map[string]*AppStorageLedgerEntry)
	}
	changed := false
	entry, ok := m.storageLedger[app.ID]
	if !ok {
		entry = &AppStorageLedgerEntry{AppID: app.ID}
		m.storageLedger[app.ID] = entry
		changed = true
	}
	if entry.AppName != app.Name || entry.LastVersion != app.Version || !entry.Installed {
		changed = true
	}
	entry.AppName = app.Name
	entry.Developer = app.Manifest.Developer
	entry.LastVersion = app.Version
	entry.Installed = true
	entry.InstalledAt = app.InstalledAt
	entry.UpdatedAt = app.UpdatedAt
	entry.UninstalledAt = ""
	entry.DeleteDataReq = nil

	for slotID, hp := range app.SlotVolumes {
		if strings.TrimSpace(hp) == "" {
			continue
		}
		clean := filepath.Clean(hp)
		if root := deriveAppRootFromPath(app.ID, clean); root != "" {
			if upsertLedgerPathLocked(entry, AppTrackedPath{
				Kind:      "app_root",
				Label:     "Application Root (@puq-apps)",
				HostPath:  root,
				VolumeID:  app.SlotVolumeIDs[slotID],
				Deletable: true,
			}) {
				changed = true
			}
		}
		slotPath := clean
		if !strings.Contains(clean, "/@puq-apps/") {
			slotPath = appSlotDir(clean, app.ID, slotID)
		}
		if upsertLedgerPathLocked(entry, AppTrackedPath{
			Kind:      "slot",
			SlotID:    slotID,
			Label:     fmt.Sprintf("Storage Slot (%s)", slotID),
			HostPath:  slotPath,
			VolumeID:  app.SlotVolumeIDs[slotID],
			Deletable: true,
		}) {
			changed = true
		}
	}

	if app.RollbackSnapshot != nil && strings.TrimSpace(app.RollbackSnapshot.SnapshotPath) != "" {
		if upsertLedgerPathLocked(entry, AppTrackedPath{
			Kind:      "rollback_snapshot",
			Label:     fmt.Sprintf("Pre-update Snapshot (v%s)", app.RollbackSnapshot.PrevVersion),
			HostPath:  app.RollbackSnapshot.SnapshotPath,
			Deletable: true,
		}) {
			changed = true
		}
	}

	for sfID, hp := range app.SharedFolderMounts {
		if strings.TrimSpace(hp) == "" {
			continue
		}
		if upsertLedgerPathLocked(entry, AppTrackedPath{
			Kind:      "shared_folder_ref",
			SlotID:    sfID,
			Label:     fmt.Sprintf("Shared Folder Mount (%s)", sfID),
			HostPath:  hp,
			Deletable: false,
		}) {
			changed = true
		}
	}

	for k, v := range app.ConfigValues {
		strVal, ok := v.(string)
		if !ok {
			continue
		}
		strVal = strings.TrimSpace(strVal)
		if !strings.HasPrefix(strVal, "/mnt/volumes/") {
			continue
		}
		clean := filepath.Clean(strVal)
		if upsertLedgerPathLocked(entry, AppTrackedPath{
			Kind:      "config_path",
			SlotID:    k,
			Label:     fmt.Sprintf("Configured Path (%s)", k),
			HostPath:  clean,
			Deletable: isAllowedDeletableAppPath(app.ID, clean),
		}) {
			changed = true
		}
	}
	return changed
}

func (m *Manager) syncInstalledAppFootprint(app *InstalledApp) {
	m.mu.Lock()
	m.syncInstalledAppFootprintLocked(app)
	m.mu.Unlock()
}

func (m *Manager) syncAllInstalledFootprints() {
	m.mu.Lock()
	changed := false
	for _, app := range m.installed {
		if m.syncInstalledAppFootprintLocked(app) {
			changed = true
		}
	}
	m.mu.Unlock()
	if changed {
		m.saveStorageLedgerToVault()
	}
}

func (m *Manager) markAppUninstalledInLedger(app *InstalledApp, deleteData bool) {
	if app == nil || app.ID == "" {
		return
	}
	m.mu.Lock()
	m.syncInstalledAppFootprintLocked(app)
	if entry := m.storageLedger[app.ID]; entry != nil {
		entry.Installed = false
		entry.UninstalledAt = nowRFC3339()
		dd := deleteData
		entry.DeleteDataReq = &dd
	}
	m.mu.Unlock()
	m.saveStorageLedgerToVault()
}

// RecordAppExternalPath records an external storage path used by an app (e.g. via Host SDK).
func (m *Manager) RecordAppExternalPath(appID, hostPath, kind, label string) {
	appID = strings.TrimSpace(appID)
	clean := filepath.Clean(strings.TrimSpace(hostPath))
	if !validAppIDRe.MatchString(appID) || !strings.HasPrefix(clean, "/mnt/volumes/") {
		return
	}
	if kind == "" {
		kind = "config_path"
	}
	if label == "" {
		label = "External App Path"
	}
	m.mu.Lock()
	if m.storageLedger == nil {
		m.storageLedger = make(map[string]*AppStorageLedgerEntry)
	}
	entry, ok := m.storageLedger[appID]
	if !ok {
		name := appID
		ver := ""
		if app := m.installed[appID]; app != nil {
			name = app.Name
			ver = app.Version
		}
		entry = &AppStorageLedgerEntry{
			AppID:       appID,
			AppName:     name,
			LastVersion: ver,
			Installed:   m.installed[appID] != nil,
		}
		m.storageLedger[appID] = entry
	}
	added := upsertLedgerPathLocked(entry, AppTrackedPath{
		Kind:      kind,
		Label:     label,
		HostPath:  clean,
		Deletable: isAllowedDeletableAppPath(appID, clean),
	})
	m.mu.Unlock()
	if added {
		m.saveStorageLedgerToVault()
	}
}

func measurePathSizeAndSubvols(root string) (int64, int, string) {
	info, err := os.Lstat(root)
	if err != nil {
		return 0, 0, ""
	}
	mod := info.ModTime().UTC().Format(time.RFC3339)
	if !info.IsDir() {
		return info.Size(), 0, mod
	}
	var total int64
	var subvols int
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Ino == 256 {
				subvols++
			}
			return nil
		}
		if fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total, subvols, mod
}

func (m *Manager) isBackupPathActivelyLinked(ctx context.Context, backupDir, volMountPath string) bool {
	m.mu.RLock()
	app := m.installed["puq-nas-app-backup-center"]
	m.mu.RUnlock()
	if app == nil {
		return false
	}
	sock := m.RuntimePathsFor("puq-nas-app-backup-center").AppSocket
	if _, err := os.Stat(sock); err != nil {
		return true // Backup Center is stopped; avoid false positive.
	}
	cli := svc.NewUnixHTTPClient(sock, 2*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/api/v1/destinations", nil)
	if err != nil {
		return true
	}
	req.Header.Set("X-PUQ-User", "admin")
	req.Header.Set("X-PUQ-Is-Admin", "true")
	res, err := cli.Do(req)
	if err != nil {
		return true
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return true
	}
	var dests []struct {
		MountPath string `json:"mount_path"`
	}
	if json.NewDecoder(res.Body).Decode(&dests) != nil {
		return true
	}
	cleanBkp := filepath.Clean(backupDir)
	cleanVol := filepath.Clean(volMountPath)
	for _, d := range dests {
		mp := filepath.Clean(d.MountPath)
		if mp == cleanBkp || mp == cleanVol || strings.HasPrefix(cleanBkp, mp+"/") {
			return true
		}
	}
	return false
}

func (m *Manager) hasActiveOperation(appID string) bool {
	m.opsMu.RLock()
	defer m.opsMu.RUnlock()
	op, ok := m.ops[appID]
	return ok && op.State == "running"
}

// ScanAppGarbage inspects mounted volumes, runtime directories, and the persistent storage ledger
// for leftover app data, orphaned rollback snapshots, and stale pre-migration directories.
func (m *Manager) ScanAppGarbage(ctx context.Context) (AppGarbageOverview, error) {
	locs, _ := m.FetchStorageLocations(ctx)
	volNames := make(map[string]string, len(locs.Volumes))
	type scanVol struct {
		id        string
		name      string
		mountPath string
	}
	volSeen := make(map[string]bool)
	var scanVols []scanVol
	for _, v := range locs.Volumes {
		if v.Mounted && v.MountPath != "" {
			volNames[v.VolumeID] = v.Name
			clean := filepath.Clean(v.MountPath)
			if !volSeen[clean] {
				volSeen[clean] = true
				scanVols = append(scanVols, scanVol{id: v.VolumeID, name: v.Name, mountPath: clean})
			}
		}
	}

	m.mu.Lock()
	for _, app := range m.installed {
		m.syncInstalledAppFootprintLocked(app)
	}
	installedMap := make(map[string]*InstalledApp, len(m.installed))
	activeAppRoots := make(map[string]map[string]bool)
	activeRollbacks := make(map[string]string)
	for id, app := range m.installed {
		installedMap[id] = app
		roots := make(map[string]bool)
		for _, hp := range app.SlotVolumes {
			if root := deriveAppRootFromPath(id, hp); root != "" {
				roots[filepath.Clean(root)] = true
			}
		}
		activeAppRoots[id] = roots
		if app.RollbackSnapshot != nil && app.RollbackSnapshot.SnapshotPath != "" {
			activeRollbacks[id] = filepath.Clean(app.RollbackSnapshot.SnapshotPath)
		}
	}
	ledgerCopy := make(map[string]AppStorageLedgerEntry, len(m.storageLedger))
	for id, e := range m.storageLedger {
		cp := *e
		cp.Paths = append([]AppTrackedPath(nil), e.Paths...)
		ledgerCopy[id] = cp
	}
	runBaseDir := m.runBaseDir
	m.mu.Unlock()

	// Fallback volume discovery from ledger paths when storage service is absent (e.g. unit tests).
	for _, e := range ledgerCopy {
		for _, p := range e.Paths {
			clean := filepath.Clean(p.HostPath)
			if idx := strings.Index(clean, "/@puq-apps"); idx > 0 {
				mp := clean[:idx]
				if !volSeen[mp] {
					volSeen[mp] = true
					vid := extractVolumeIDFromPath(mp)
					scanVols = append(scanVols, scanVol{id: vid, name: vid, mountPath: mp})
				}
			}
		}
	}

	groupsMap := make(map[string]*AppGarbageGroup)
	itemSeen := make(map[string]bool)
	ensureGroup := func(appID string) *AppGarbageGroup {
		if g, ok := groupsMap[appID]; ok {
			return g
		}
		g := &AppGarbageGroup{
			AppID:        appID,
			AppName:      appID,
			AppInstalled: installedMap[appID] != nil,
			Items:        []AppGarbageItem{},
		}
		if app := installedMap[appID]; app != nil {
			g.AppName = app.Name
			g.Developer = app.Manifest.Developer
			g.LastVersion = app.Version
		} else if le, ok := ledgerCopy[appID]; ok {
			if le.AppName != "" {
				g.AppName = le.AppName
			}
			g.Developer = le.Developer
			g.LastVersion = le.LastVersion
			g.UninstalledAt = le.UninstalledAt
		}
		groupsMap[appID] = g
		return g
	}
	addItem := func(item AppGarbageItem) {
		isVirtual := strings.HasPrefix(item.HostPath, "docker-")
		clean := item.HostPath
		if !isVirtual {
			clean = filepath.Clean(item.HostPath)
			item.HostPath = clean
		}
		if item.ID == "" {
			item.ID = deterministicPathID(item.AppID, clean)
		}
		if itemSeen[item.ID] {
			return
		}
		itemSeen[item.ID] = true
		if !isVirtual {
			if item.VolumeID == "" {
				item.VolumeID = extractVolumeIDFromPath(clean)
			}
			if item.VolumeName == "" {
				item.VolumeName = volNames[item.VolumeID]
			}
		}
		if item.Deletable {
			if !isVirtual {
				sz, subvols, mod := measurePathSizeAndSubvols(clean)
				item.SizeBytes = sz
				item.SubvolumeCount = subvols
				item.ModTime = mod
			}
		} else {
			item.ProtectedNote = "User shared folder referenced by app settings — protected from automatic cleanup"
		}
		g := ensureGroup(item.AppID)
		g.Items = append(g.Items, item)
		if item.Deletable {
			g.ReclaimableBytes += item.SizeBytes
			g.ReclaimableCount++
		}
	}

	discoveredRootsByApp := make(map[string][]string)

	// 1. Live volume scan: @puq-apps/*, @puq-apps/.snapshots/*, @puq-backups
	for _, sv := range scanVols {
		appsRoot := filepath.Join(sv.mountPath, "@puq-apps")
		if entries, err := os.ReadDir(appsRoot); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if name == ".snapshots" || !ent.IsDir() {
					continue
				}
				fullPath := filepath.Join(appsRoot, name)
				if m.hasActiveOperation(name) {
					continue
				}
				if installedMap[name] == nil {
					discoveredRootsByApp[name] = append(discoveredRootsByApp[name], fullPath)
					addItem(AppGarbageItem{
						AppID:      name,
						Kind:       "app_root",
						Reason:     "uninstalled_app_data",
						Label:      "Application Data Directory (@puq-apps)",
						HostPath:   fullPath,
						VolumeID:   sv.id,
						VolumeName: sv.name,
						Deletable:  true,
					})
				} else if !activeAppRoots[name][fullPath] {
					discoveredRootsByApp[name] = append(discoveredRootsByApp[name], fullPath)
					addItem(AppGarbageItem{
						AppID:      name,
						Kind:       "app_root",
						Reason:     "stale_after_migration",
						Label:      "Stale Application Directory (Inactive Volume)",
						HostPath:   fullPath,
						VolumeID:   sv.id,
						VolumeName: sv.name,
						Deletable:  true,
					})
				}
			}
		}

		snapRoot := filepath.Join(appsRoot, ".snapshots")
		if entries, err := os.ReadDir(snapRoot); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				idx := strings.Index(name, "-pre-")
				if idx <= 0 {
					continue
				}
				appID := name[:idx]
				fullPath := filepath.Join(snapRoot, name)
				if installedMap[appID] == nil || activeRollbacks[appID] != fullPath {
					addItem(AppGarbageItem{
						AppID:      appID,
						Kind:       "rollback_snapshot",
						Reason:     "orphan_rollback_snapshot",
						Label:      fmt.Sprintf("Orphaned Update Snapshot (%s)", name[idx+5:]),
						HostPath:   fullPath,
						VolumeID:   sv.id,
						VolumeName: sv.name,
						Deletable:  true,
					})
				}
			}
		}

		backupDir := filepath.Join(sv.mountPath, "@puq-backups")
		if _, err := os.Stat(backupDir); err == nil && !m.isBackupPathActivelyLinked(ctx, backupDir, sv.mountPath) {
			sz, subvols, _ := measurePathSizeAndSubvols(backupDir)
			if sz > 0 || subvols > 0 {
				addItem(AppGarbageItem{
					AppID:      "puq-nas-app-backup-center",
					Kind:       "backup_storage",
					Reason:     "uninstalled_backup_storage",
					Label:      "Unlinked Backup Storage (@puq-backups)",
					HostPath:   backupDir,
					VolumeID:   sv.id,
					VolumeName: sv.name,
					Deletable:  true,
				})
			}
		}

		bpStaging := filepath.Join(sv.mountPath, ".puq-bp-staging")
		if _, err := os.Stat(bpStaging); err == nil {
			sz, subvols, _ := measurePathSizeAndSubvols(bpStaging)
			if sz > 0 || subvols > 0 {
				addItem(AppGarbageItem{
					AppID:      "puq-nas-app-backup-center",
					Kind:       "backup_storage",
					Reason:     "stale_backup_staging",
					Label:      "Backup Provider Staging (.puq-bp-staging)",
					HostPath:   bpStaging,
					VolumeID:   sv.id,
					VolumeName: sv.name,
					Deletable:  true,
				})
			}
		}
	}

	// 1b. Reclaimable Docker Engine images, dangling layers, and exited build containers
	if imgOv, err := m.ListAppImages(ctx); err == nil {
		orphanCtrs := m.findOrphanedAppAndBuildContainers(ctx)
		if imgOv.ReclaimableCount > 0 || len(orphanCtrs) > 0 {
			lbl := fmt.Sprintf("%d unused/dangling image(s)", imgOv.ReclaimableCount)
			if len(orphanCtrs) > 0 {
				lbl += fmt.Sprintf(", %d exited build container(s)", len(orphanCtrs))
			}
			g := ensureGroup("docker-engine-cache")
			g.AppName = "Docker Engine Unused Images & Build Layers (@puq-docker)"
			g.Developer = "Docker Engine"
			g.AppInstalled = true
			addItem(AppGarbageItem{
				AppID:     "docker-engine-cache",
				Kind:      "docker_cache",
				Reason:    "unused_docker_images",
				Label:     lbl,
				HostPath:  dockerUnusedImagesVirtualPath,
				SizeBytes: imgOv.ReclaimableBytes,
				Deletable: true,
			})
		}
	}

	// 2. Ledger-tracked paths scan (external paths, migrated slots, protected shared folder refs)
	for appID, le := range ledgerCopy {
		if m.hasActiveOperation(appID) {
			continue
		}
		for _, tp := range le.Paths {
			clean := filepath.Clean(tp.HostPath)
			if _, err := os.Lstat(clean); err != nil {
				continue
			}
			// Skip children already covered by a discovered app_root item.
			coveredByRoot := false
			for _, root := range discoveredRootsByApp[appID] {
				if clean == root || strings.HasPrefix(clean, root+string(os.PathSeparator)) {
					coveredByRoot = true
					break
				}
			}
			if coveredByRoot {
				continue
			}
			if !le.Installed {
				reason := "uninstalled_app_data"
				if !tp.Deletable {
					reason = "shared_folder_reference"
				} else if tp.Kind == "rollback_snapshot" {
					reason = "orphan_rollback_snapshot"
				} else if tp.Kind == "backup_storage" {
					reason = "uninstalled_backup_storage"
				}
				addItem(AppGarbageItem{
					ID:       tp.ID,
					AppID:    appID,
					Kind:     tp.Kind,
					Reason:   reason,
					SlotID:   tp.SlotID,
					Label:    tp.Label,
					HostPath: clean,
					VolumeID: tp.VolumeID,
					Deletable: tp.Deletable,
				})
			} else if tp.Deletable {
				isActive := activeAppRoots[appID][clean] || activeRollbacks[appID] == clean
				if !isActive {
					for root := range activeAppRoots[appID] {
						if strings.HasPrefix(clean, root+string(os.PathSeparator)) {
							isActive = true
							break
						}
					}
				}
				if !isActive {
					addItem(AppGarbageItem{
						ID:        tp.ID,
						AppID:     appID,
						Kind:      tp.Kind,
						Reason:    "stale_after_migration",
						SlotID:    tp.SlotID,
						Label:     tp.Label,
						HostPath:  clean,
						VolumeID:  tp.VolumeID,
						Deletable: true,
					})
				}
			}
		}
	}

	// 3. Orphaned runtime directories under runBaseDir
	if runBaseDir != "" {
		if entries, err := os.ReadDir(runBaseDir); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if !ent.IsDir() || !validAppIDRe.MatchString(name) {
					continue
				}
				if installedMap[name] == nil && !m.hasActiveOperation(name) {
					addItem(AppGarbageItem{
						AppID:     name,
						Kind:      "runtime_dir",
						Reason:    "orphan_runtime_dir",
						Label:     "Orphaned Runtime Directory",
						HostPath:  filepath.Join(runBaseDir, name),
						Deletable: true,
					})
				}
			}
		}
	}

	ov := AppGarbageOverview{
		Groups:           make([]AppGarbageGroup, 0, len(groupsMap)),
		TrackedAppsCount: len(ledgerCopy),
	}
	for _, g := range groupsMap {
		sort.Slice(g.Items, func(i, j int) bool {
			if g.Items[i].Deletable != g.Items[j].Deletable {
				return g.Items[i].Deletable
			}
			return g.Items[i].HostPath < g.Items[j].HostPath
		})
		ov.Groups = append(ov.Groups, *g)
		if g.ReclaimableCount > 0 {
			ov.OrphanAppsCount++
		}
		ov.ReclaimableItemsCount += g.ReclaimableCount
		ov.ReclaimableBytes += g.ReclaimableBytes
		for _, it := range g.Items {
			if !it.Deletable {
				ov.ProtectedRefsCount++
			}
		}
	}
	sort.Slice(ov.Groups, func(i, j int) bool {
		if ov.Groups[i].ReclaimableBytes != ov.Groups[j].ReclaimableBytes {
			return ov.Groups[i].ReclaimableBytes > ov.Groups[j].ReclaimableBytes
		}
		return ov.Groups[i].AppID < ov.Groups[j].AppID
	})
	return ov, nil
}

// CleanAppGarbage safely removes verified orphaned app directories and Btrfs subvolumes.
func (m *Manager) CleanAppGarbage(ctx context.Context, itemIDs, appIDs []string, cleanAll bool) (AppGarbageCleanResult, error) {
	ov, err := m.ScanAppGarbage(ctx)
	if err != nil {
		return AppGarbageCleanResult{}, err
	}
	wantItem := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		if s := strings.TrimSpace(id); s != "" {
			wantItem[s] = true
		}
	}
	wantApp := make(map[string]bool, len(appIDs))
	for _, id := range appIDs {
		if s := strings.TrimSpace(id); s != "" {
			wantApp[s] = true
		}
	}

	res := AppGarbageCleanResult{RemovedPaths: []string{}}
	removedByApp := make(map[string][]string)

	for _, g := range ov.Groups {
		if m.hasActiveOperation(g.AppID) {
			continue
		}
		for _, item := range g.Items {
			if !item.Deletable {
				continue
			}
			if !cleanAll && !wantItem[item.ID] && !wantApp[item.AppID] {
				continue
			}
			if !isSafeAppGarbageDeleteTarget(item, m.runBaseDir) {
				continue
			}
			if item.HostPath == dockerUnusedImagesVirtualPath {
				pruneRes, perr := m.PruneUnusedAppImages(ctx)
				if perr != nil {
					if !cleanAll || len(ov.Groups) == 1 {
						return res, perr
					}
					m.appendAppLog("app-center", "WARN", "Failed to prune unused Docker images during CleanAppGarbage: %v", perr)
					continue
				}
				if pruneRes.RemovedCount > 0 || pruneRes.ReclaimedBytes > 0 {
					cnt := pruneRes.RemovedCount
					if cnt == 0 {
						cnt = 1
					}
					res.RemovedCount += cnt
					res.ReclaimedBytes += pruneRes.ReclaimedBytes
					res.RemovedPaths = append(res.RemovedPaths, item.HostPath)
				}
				continue
			}
			removeSubvolumeOrDir(item.HostPath)
			if _, statErr := os.Lstat(item.HostPath); os.IsNotExist(statErr) {
				res.RemovedCount++
				res.ReclaimedBytes += item.SizeBytes
				res.RemovedPaths = append(res.RemovedPaths, item.HostPath)
				removedByApp[item.AppID] = append(removedByApp[item.AppID], item.HostPath)
			}
		}
	}

	if len(removedByApp) > 0 {
		m.mu.Lock()
		for appID, removedPaths := range removedByApp {
			entry := m.storageLedger[appID]
			if entry == nil {
				continue
			}
			kept := make([]AppTrackedPath, 0, len(entry.Paths))
			for _, tp := range entry.Paths {
				cleaned := false
				for _, rp := range removedPaths {
					if tp.HostPath == rp || strings.HasPrefix(tp.HostPath, rp+string(os.PathSeparator)) {
						cleaned = true
						break
					}
				}
				if !cleaned {
					kept = append(kept, tp)
				}
			}
			entry.Paths = kept
		}
		m.mu.Unlock()
		m.saveStorageLedgerToVault()
	}
	if len(removedByApp) > 0 || res.RemovedCount > 0 || res.ReclaimedBytes > 0 {
		m.appendAppLog("app-center", "INFO", "Cleaned %d orphaned app item(s), reclaimed %d bytes", res.RemovedCount, res.ReclaimedBytes)
		m.PublishEvent("apps.changed", map[string]string{"action": "garbage_cleaned"})
	}
	return res, nil
}

// DismissAppGarbageRefs clears non-deletable shared-folder reference notices from the ledger.
func (m *Manager) DismissAppGarbageRefs(itemIDs, appIDs []string) error {
	wantItem := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		if s := strings.TrimSpace(id); s != "" {
			wantItem[s] = true
		}
	}
	wantApp := make(map[string]bool, len(appIDs))
	for _, id := range appIDs {
		if s := strings.TrimSpace(id); s != "" {
			wantApp[s] = true
		}
	}
	if len(wantItem) == 0 && len(wantApp) == 0 {
		return errors.New("item_ids or app_ids is required")
	}

	m.mu.Lock()
	changed := false
	for appID, entry := range m.storageLedger {
		if entry == nil || entry.Installed {
			continue
		}
		kept := make([]AppTrackedPath, 0, len(entry.Paths))
		for _, tp := range entry.Paths {
			if !tp.Deletable && (wantItem[tp.ID] || wantApp[appID]) {
				changed = true
				continue
			}
			kept = append(kept, tp)
		}
		entry.Paths = kept
	}
	m.mu.Unlock()
	if changed {
		m.saveStorageLedgerToVault()
	}
	return nil
}

func (s *Server) handleAppsGarbageGet(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ov, err := s.mgr.ScanAppGarbage(r.Context())
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, ov)
}

func (s *Server) handleAppsGarbageClean(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		ItemIDs  []string `json:"item_ids"`
		AppIDs   []string `json:"app_ids"`
		CleanAll bool     `json:"clean_all"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body)
	res, err := s.mgr.CleanAppGarbage(r.Context(), body.ItemIDs, body.AppIDs, body.CleanAll)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleAppsGarbageDismiss(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		ItemIDs []string `json:"item_ids"`
		AppIDs  []string `json:"app_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	if err := s.mgr.DismissAppGarbageRefs(body.ItemIDs, body.AppIDs); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}
