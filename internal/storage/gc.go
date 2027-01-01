// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

const systemGCVaultFile = "system-gc.json"

const (
	defaultVMSocket   = "/run/puqnas/sockets/vm.sock"
	defaultAppsSocket = "/run/puqnas/sockets/apps.sock"
)

// SystemGCPolicy configures automated and manual system-wide temporary artifact cleanup.
type SystemGCPolicy struct {
	AutoEnabled       bool   `json:"auto_enabled"`
	MinAgeMinutes     int    `json:"min_age_minutes"`
	CleanOnStartup    bool   `json:"clean_on_startup"`
	AutoCleanLowSpace bool   `json:"auto_clean_low_space"`
	LastRunAt         string `json:"last_run_at,omitempty"`
	LastFreedBytes    uint64 `json:"last_freed_bytes,omitempty"`
	LastRemovedCount  int    `json:"last_removed_count,omitempty"`
}

// SystemGCItem describes one detected temporary, partial, or orphaned artifact.
type SystemGCItem struct {
	ID               string `json:"id"`
	Path             string `json:"path"`
	Subsystem        string `json:"subsystem"` // storage | files | vmm | containers | apps | updates | host_temp
	VolumeID         string `json:"volume_id,omitempty"`
	VolumeName       string `json:"volume_name,omitempty"`
	Reason           string `json:"reason"`
	SizeBytes        uint64 `json:"size_bytes"`
	ModifiedAt       string `json:"modified_at,omitempty"`
	AgeSeconds       int64  `json:"age_seconds"`
	LockedByActiveOp bool   `json:"locked_by_active_op"`
}

// SystemGCReport summarizes a system-wide garbage scan or cleanup run.
type SystemGCReport struct {
	ScannedAt        string            `json:"scanned_at"`
	MinAgeMinutes    int               `json:"min_age_minutes"`
	TotalBytes       uint64            `json:"total_bytes"`
	ReclaimableBytes uint64            `json:"reclaimable_bytes"`
	LockedBytes      uint64            `json:"locked_bytes"`
	ItemCount        int               `json:"item_count"`
	Items            []SystemGCItem    `json:"items"`
	RemovedCount     int               `json:"removed_count,omitempty"`
	FreedBytes       uint64            `json:"freed_bytes,omitempty"`
	SubsystemTotals  map[string]uint64 `json:"subsystem_totals"`
}

// SystemGCCleanRequest defines parameters for manual or scheduled garbage cleanup.
type SystemGCCleanRequest struct {
	Paths         []string `json:"paths,omitempty"`
	MinAgeMinutes *int     `json:"min_age_minutes,omitempty"`
}

func defaultSystemGCPolicy() SystemGCPolicy {
	return SystemGCPolicy{
		AutoEnabled:       true,
		MinAgeMinutes:     360,
		CleanOnStartup:    true,
		AutoCleanLowSpace: true,
	}
}

// GetSystemGCPolicy returns the persisted system-wide garbage collector policy.
func (m *Manager) GetSystemGCPolicy() SystemGCPolicy {
	p := defaultSystemGCPolicy()
	if m.rt == nil || m.rt.IsLocked() {
		return p
	}
	raw, err := m.rt.ReadVaultFile(systemGCVaultFile)
	if err != nil || len(raw) == 0 {
		return p
	}
	if json.Unmarshal(raw, &p) != nil {
		return defaultSystemGCPolicy()
	}
	if p.MinAgeMinutes < 0 {
		p.MinAgeMinutes = 0
	}
	return p
}

// SaveSystemGCPolicy validates and saves the system-wide garbage collector policy.
func (m *Manager) SaveSystemGCPolicy(p SystemGCPolicy) (SystemGCPolicy, error) {
	if p.MinAgeMinutes < 0 {
		p.MinAgeMinutes = 0
	}
	if m.rt == nil || m.rt.IsLocked() {
		return p, nil
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return p, err
	}
	if err := m.rt.WriteVaultFile(systemGCVaultFile, append(raw, '\n')); err != nil {
		return p, err
	}
	return p, nil
}

func gcItemID(subsystem, path string) string {
	sum := sha1.Sum([]byte(subsystem + ":" + path))
	return hex.EncodeToString(sum[:8])
}

func isGCMatchedName(name string) (reason string, ok bool) {
	switch {
	case strings.HasPrefix(name, ".puqnas-migrate-"):
		return "stale storage location migration staging directory", true
	case strings.HasPrefix(name, ".backup-tmp-"):
		return "stale backup staging directory", true
	case strings.HasPrefix(name, ".puq-bkp-"):
		return "stale backup temporary artifact", true
	case strings.HasSuffix(name, ".puqtmp") || strings.Contains(name, ".puqtmp."):
		return "incomplete archive or temporary file", true
	case strings.HasSuffix(name, ".puq-part") || strings.HasPrefix(name, "vmbkp-"):
		return "incomplete transfer or backup part", true
	case strings.HasSuffix(name, ".part") || strings.Contains(name, ".part-"):
		return "incomplete download or upload (.part)", true
	case strings.HasPrefix(name, "puqnas-update-") || strings.HasPrefix(name, "puqnas-restore-"):
		return "stale update or restore staging artifact", true
	case strings.HasSuffix(name, ".puqos.part") || strings.HasSuffix(name, ".img.gz.part"):
		return "incomplete OS or Boot USB image download", true
	default:
		return "", false
	}
}

func (m *Manager) hasActiveFileTasks() bool {
	m.ftMu.Lock()
	defer m.ftMu.Unlock()
	for _, t := range m.fileTasks {
		if t != nil && (t.Status == TaskStatusRunning || t.Status == TaskStatusQueued) {
			return true
		}
	}
	return false
}

func (m *Manager) hasActiveLocationMigration() bool {
	m.locMu.Lock()
	defer m.locMu.Unlock()
	return m.activeMigration != nil && m.activeMigration.Status == migrationStatusRunning
}

func (m *Manager) hasActiveVolumeBenchmark() bool {
	m.volBenchmarkMu.Lock()
	defer m.volBenchmarkMu.Unlock()
	return m.volBenchmarkRunning > 0 || len(m.volBenchmarkQueue) > 0
}

// ScanSystemGC scans storage volumes, shared folders, host temp dirs, VMM, and Apps/CM for temporary garbage.
func (m *Manager) ScanSystemGC(ctx context.Context, minAgeMinutes int) SystemGCReport {
	var volMounts []VolumeRecord
	if cfg, err := m.loadConfig(); err == nil {
		volMounts = append(volMounts, cfg.Volumes...)
	}
	return m.scanSystemGCWithVolumes(ctx, minAgeMinutes, volMounts)
}

func (m *Manager) scanSystemGCWithVolumes(ctx context.Context, minAgeMinutes int, volMounts []VolumeRecord) SystemGCReport {
	if minAgeMinutes < 0 {
		minAgeMinutes = 0
	}
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(minAgeMinutes) * time.Minute)

	rep := SystemGCReport{
		ScannedAt:       now.Format(time.RFC3339),
		MinAgeMinutes:   minAgeMinutes,
		Items:           []SystemGCItem{},
		SubsystemTotals: make(map[string]uint64),
	}

	seenPaths := make(map[string]bool)
	addItem := func(it SystemGCItem) {
		clean := filepath.Clean(it.Path)
		if clean == "" || clean == "/" || seenPaths[clean] {
			return
		}
		seenPaths[clean] = true
		it.Path = clean
		if it.ID == "" {
			it.ID = gcItemID(it.Subsystem, clean)
		}
		rep.Items = append(rep.Items, it)
		rep.TotalBytes += it.SizeBytes
		if it.LockedByActiveOp {
			rep.LockedBytes += it.SizeBytes
		} else {
			rep.ReclaimableBytes += it.SizeBytes
		}
		rep.SubsystemTotals[it.Subsystem] += it.SizeBytes
	}

	fileTaskActive := m.hasActiveFileTasks()
	migActive := m.hasActiveLocationMigration()
	benchActive := m.hasActiveVolumeBenchmark()

	for _, v := range volMounts {
		if strings.TrimSpace(v.MountPath) == "" {
			continue
		}
		// 1. Top-level volume temp & migration staging artifacts
		if ents, err := os.ReadDir(v.MountPath); err == nil {
			for _, e := range ents {
				name := e.Name()
				full := filepath.Join(v.MountPath, name)
				if name == volumeBenchmarkDirName {
					if subEnts, serr := os.ReadDir(full); serr == nil {
						for _, se := range subEnts {
							subPath := filepath.Join(full, se.Name())
							info, ierr := se.Info()
							if ierr != nil || (minAgeMinutes > 0 && info.ModTime().After(cutoff)) {
								continue
							}
							sz := dirEntrySize(subPath)
							addItem(SystemGCItem{
								Path:             subPath,
								Subsystem:        "storage",
								VolumeID:         v.ID,
								VolumeName:       v.Name,
								Reason:           "stale volume benchmark file",
								SizeBytes:        sz,
								ModifiedAt:       info.ModTime().UTC().Format(time.RFC3339),
								AgeSeconds:       int64(now.Sub(info.ModTime()).Seconds()),
								LockedByActiveOp: benchActive,
							})
						}
					}
					continue
				}
				if reason, ok := isGCMatchedName(name); ok {
					info, ierr := e.Info()
					if ierr != nil || (minAgeMinutes > 0 && info.ModTime().After(cutoff)) {
						continue
					}
					sz := dirEntrySize(full)
					addItem(SystemGCItem{
						Path:             full,
						Subsystem:        "storage",
						VolumeID:         v.ID,
						VolumeName:       v.Name,
						Reason:           reason,
						SizeBytes:        sz,
						ModifiedAt:       info.ModTime().UTC().Format(time.RFC3339),
						AgeSeconds:       int64(now.Sub(info.ModTime()).Seconds()),
						LockedByActiveOp: migActive && strings.HasPrefix(name, ".puqnas-migrate-"),
					})
				}
			}
		}

		// 2. @puq-temp/* contents
		tempRoot := filepath.Join(v.MountPath, "@puq-temp")
		if ents, err := os.ReadDir(tempRoot); err == nil {
			for _, e := range ents {
				p := filepath.Join(tempRoot, e.Name())
				if e.IsDir() && (e.Name() == "downloads" || e.Name() == "driver-builds" || e.Name() == "apps-staging") {
					if subEnts, serr := os.ReadDir(p); serr == nil {
						for _, se := range subEnts {
							subPath := filepath.Join(p, se.Name())
							sInfo, siErr := se.Info()
							if siErr != nil || (minAgeMinutes > 0 && sInfo.ModTime().After(cutoff)) {
								continue
							}
							subsys := "storage"
							if e.Name() == "driver-builds" {
								subsys = "updates"
							} else if e.Name() == "apps-staging" {
								subsys = "apps"
							}
							addItem(SystemGCItem{
								Path:       subPath,
								Subsystem:  subsys,
								VolumeID:   v.ID,
								VolumeName: v.Name,
								Reason:     "@puq-temp/" + e.Name() + " staging artifact",
								SizeBytes:  dirEntrySize(subPath),
								ModifiedAt: sInfo.ModTime().UTC().Format(time.RFC3339),
								AgeSeconds: int64(now.Sub(sInfo.ModTime()).Seconds()),
							})
						}
					}
					continue
				}
				info, ierr := e.Info()
				if ierr != nil || (minAgeMinutes > 0 && info.ModTime().After(cutoff)) {
					continue
				}
				addItem(SystemGCItem{
					Path:       p,
					Subsystem:  "storage",
					VolumeID:   v.ID,
					VolumeName: v.Name,
					Reason:     "@puq-temp temporary artifact",
					SizeBytes:  dirEntrySize(p),
					ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
					AgeSeconds: int64(now.Sub(info.ModTime()).Seconds()),
				})
			}
		}

		// 2b. Backup provider staging (.puq-bp-staging)
		bpStage := filepath.Join(v.MountPath, ".puq-bp-staging")
		if ents, err := os.ReadDir(bpStage); err == nil {
			for _, e := range ents {
				p := filepath.Join(bpStage, e.Name())
				info, ierr := e.Info()
				if ierr != nil || (minAgeMinutes > 0 && info.ModTime().After(cutoff)) {
					continue
				}
				addItem(SystemGCItem{
					Path:       p,
					Subsystem:  "apps",
					VolumeID:   v.ID,
					VolumeName: v.Name,
					Reason:     "stale backup provider staging directory",
					SizeBytes:  dirEntrySize(p),
					ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
					AgeSeconds: int64(now.Sub(info.ModTime()).Seconds()),
				})
			}
		}

		// 3. Shared folders & File Manager incomplete temp/archive files
		if sfs, err := m.ListSharedFolders(); err == nil {
			for _, sf := range sfs {
				if sf.VolumeID != v.ID || strings.TrimSpace(sf.MountPath) == "" {
					continue
				}
				_ = filepath.WalkDir(sf.MountPath, func(p string, d fs.DirEntry, wErr error) error {
					if wErr != nil || p == sf.MountPath {
						return nil
					}
					name := d.Name()
					if name == ".snapshots" {
						return filepath.SkipDir
					}
					if reason, ok := isGCMatchedName(name); ok {
						info, ierr := d.Info()
						if ierr != nil || (minAgeMinutes > 0 && info.ModTime().After(cutoff)) {
							return nil
						}
						addItem(SystemGCItem{
							Path:             p,
							Subsystem:        "files",
							VolumeID:         v.ID,
							VolumeName:       v.Name,
							Reason:           reason,
							SizeBytes:        dirEntrySize(p),
							ModifiedAt:       info.ModTime().UTC().Format(time.RFC3339),
							AgeSeconds:       int64(now.Sub(info.ModTime()).Seconds()),
							LockedByActiveOp: fileTaskActive,
						})
						if d.IsDir() {
							return filepath.SkipDir
						}
					}
					return nil
				})
			}
		}
	}

	// 4. Host /tmp & /var/tmp stale PUQ-NAS artifacts
	for _, hostRoot := range []string{os.TempDir(), "/var/tmp"} {
		ents, err := os.ReadDir(hostRoot)
		if err != nil {
			continue
		}
		for _, e := range ents {
			name := e.Name()
			reason, ok := isGCMatchedName(name)
			if !ok {
				continue
			}
			full := filepath.Join(hostRoot, name)
			info, ierr := e.Info()
			if ierr != nil || (minAgeMinutes > 0 && info.ModTime().After(cutoff)) {
				continue
			}
			addItem(SystemGCItem{
				Path:       full,
				Subsystem:  "updates",
				VolumeName: hostRoot,
				Reason:     reason,
				SizeBytes:  dirEntrySize(full),
				ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
				AgeSeconds: int64(now.Sub(info.ModTime()).Seconds()),
			})
		}
	}

	// 5. Federated VMM & Apps/CM GC scans over UDS
	for _, item := range fetchFederatedGCItems(ctx, defaultVMSocket, "http://unix/internal/v1/vms/gc/scan?min_age_minutes="+strconv.Itoa(minAgeMinutes)) {
		addItem(item)
	}
	for _, item := range fetchFederatedGCItems(ctx, defaultAppsSocket, "http://unix/internal/v1/apps/gc/scan?min_age_minutes="+strconv.Itoa(minAgeMinutes)) {
		addItem(item)
	}

	sort.Slice(rep.Items, func(i, j int) bool {
		if rep.Items[i].SizeBytes != rep.Items[j].SizeBytes {
			return rep.Items[i].SizeBytes > rep.Items[j].SizeBytes
		}
		return rep.Items[i].Path < rep.Items[j].Path
	})
	rep.ItemCount = len(rep.Items)
	return rep
}

func fetchFederatedGCItems(ctx context.Context, sockPath, url string) []SystemGCItem {
	if _, err := os.Stat(sockPath); err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	client := svc.SharedUnixHTTPClient(sockPath, 5*time.Second)
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		return nil
	}
	var payload struct {
		Items []SystemGCItem `json:"items"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4*1024*1024)).Decode(&payload) != nil {
		return nil
	}
	return payload.Items
}

func postFederatedGCClean(ctx context.Context, sockPath, url string, paths []string) (int, uint64) {
	if _, err := os.Stat(sockPath); err != nil {
		return 0, 0
	}
	raw, _ := json.Marshal(map[string]any{"paths": paths})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return 0, 0
	}
	req.Header.Set("Content-Type", "application/json")
	client := svc.SharedUnixHTTPClient(sockPath, 30*time.Second)
	res, err := client.Do(req)
	if err != nil {
		return 0, 0
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		return 0, 0
	}
	var payload struct {
		RemovedCount int    `json:"removed_count"`
		FreedBytes   uint64 `json:"freed_bytes"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 256*1024)).Decode(&payload) != nil {
		return 0, 0
	}
	return payload.RemovedCount, payload.FreedBytes
}

// RunSystemGCClean deletes eligible unlocked temporary artifacts across subsystems.
func (m *Manager) RunSystemGCClean(ctx context.Context, req SystemGCCleanRequest, actor string) (SystemGCReport, error) {
	var volMounts []VolumeRecord
	if cfg, err := m.loadConfig(); err == nil {
		volMounts = append(volMounts, cfg.Volumes...)
	}
	return m.runSystemGCCleanWithVolumes(ctx, req, actor, volMounts)
}

func (m *Manager) runSystemGCCleanWithVolumes(ctx context.Context, req SystemGCCleanRequest, actor string, volMounts []VolumeRecord) (SystemGCReport, error) {
	policy := m.GetSystemGCPolicy()
	minAge := policy.MinAgeMinutes
	if req.MinAgeMinutes != nil {
		minAge = *req.MinAgeMinutes
	}
	scan := m.scanSystemGCWithVolumes(ctx, minAge, volMounts)

	wanted := make(map[string]bool, len(req.Paths))
	for _, p := range req.Paths {
		if clean := filepath.Clean(strings.TrimSpace(p)); clean != "" && clean != "." {
			wanted[clean] = true
		}
	}

	var localTargets []SystemGCItem
	var vmPaths []string
	var appPaths []string
	for _, it := range scan.Items {
		if it.LockedByActiveOp {
			continue
		}
		if len(wanted) > 0 && !wanted[it.Path] {
			continue
		}
		switch it.Subsystem {
		case "vmm":
			vmPaths = append(vmPaths, it.Path)
		case "containers", "apps":
			appPaths = append(appPaths, it.Path)
		default:
			localTargets = append(localTargets, it)
		}
	}

	removed := 0
	var freed uint64
	for _, it := range localTargets {
		if os.RemoveAll(it.Path) == nil {
			removed++
			freed += it.SizeBytes
		}
	}
	if len(vmPaths) > 0 {
		r, f := postFederatedGCClean(ctx, defaultVMSocket, "http://unix/internal/v1/vms/gc/clean", vmPaths)
		removed += r
		freed += f
	}
	if len(appPaths) > 0 {
		r, f := postFederatedGCClean(ctx, defaultAppsSocket, "http://unix/internal/v1/apps/gc/clean", appPaths)
		removed += r
		freed += f
	}

	policy.LastRunAt = time.Now().UTC().Format(time.RFC3339)
	policy.LastRemovedCount = removed
	policy.LastFreedBytes = freed
	_, _ = m.SaveSystemGCPolicy(policy)

	if removed > 0 {
		m.emitChange("system_gc_completed", "info",
			"System garbage cleanup completed",
			fmt.Sprintf("Removed %d temporary artifact(s) and freed %s (actor: %s).", removed, formatHumanBytes(freed), actor),
		)
	}
	post := m.scanSystemGCWithVolumes(ctx, minAge, volMounts)
	post.RemovedCount = removed
	post.FreedBytes = freed
	return post, nil
}

var (
	gcAutoMu       sync.Mutex
	lastLowSpaceGC time.Time
)

// MaybeRunStartupGC runs automatic stale temp cleanup 45s after Stage 2 unlock if enabled.
func (m *Manager) MaybeRunStartupGC() {
	go func() {
		select {
		case <-time.After(45 * time.Second):
		}
		policy := m.GetSystemGCPolicy()
		if !policy.AutoEnabled || !policy.CleanOnStartup {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, _ = m.RunSystemGCClean(ctx, SystemGCCleanRequest{}, "auto-startup")
	}()
}

// MaybeTriggerLowSpaceGC runs throttled automatic GC when a volume drops below 10% free space.
func (m *Manager) MaybeTriggerLowSpaceGC() {
	gcAutoMu.Lock()
	if !lastLowSpaceGC.IsZero() && time.Since(lastLowSpaceGC) < 15*time.Minute {
		gcAutoMu.Unlock()
		return
	}
	lastLowSpaceGC = time.Now()
	gcAutoMu.Unlock()

	go func() {
		policy := m.GetSystemGCPolicy()
		if !policy.AutoEnabled || !policy.AutoCleanLowSpace {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, _ = m.RunSystemGCClean(ctx, SystemGCCleanRequest{}, "auto-low-space")
	}()
}
