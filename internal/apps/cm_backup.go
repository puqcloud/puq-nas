// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/pbsclient"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

const cmBackupJobsVaultFile = "cm-backup-jobs.json"

// CMBackupManifest is embedded inside every .tar.zst and PBS container project backup.
type CMBackupManifest struct {
	ManifestVersion  string                  `json:"manifest_version"`
	BackupID         string                  `json:"backup_id"`
	CreatedAt        string                  `json:"created_at"`
	ConsistencyMode  string                  `json:"consistency_mode"` // "stop" | "snapshot"
	Project          CMBackupProjectManifest `json:"project"`
	Images           []CMBackupImageEntry    `json:"images"`
	Volumes          []CMBackupVolumeEntry   `json:"volumes"`
	HostDependencies CMBackupHostDeps        `json:"host_dependencies"`
}

// CMBackupProjectManifest stores the Compose project configuration and .env inside the archive.
type CMBackupProjectManifest struct {
	UUID           string         `json:"uuid"`
	Name           string         `json:"name"`
	StorageID      string         `json:"storage_id,omitempty"`
	ComposeContent string         `json:"compose_content"`
	EnvEncrypted   bool           `json:"env_encrypted"`
	EnvPayload     string         `json:"env_payload,omitempty"`
	Meta           *CMProjectMeta `json:"meta,omitempty"`
}

// CMBackupImageEntry records an image used by the backed-up Compose project.
type CMBackupImageEntry struct {
	Reference         string `json:"reference"`
	Digest            string `json:"digest,omitempty"`
	IncludedInArchive bool   `json:"included_in_archive"`
	ArchivePath       string `json:"archive_path,omitempty"`
}

// CMBackupVolumeEntry records one backed-up mount or quota volume inside the archive.
type CMBackupVolumeEntry struct {
	VolumeUUID     string `json:"volume_uuid,omitempty"`
	MountID        string `json:"mount_id,omitempty"`
	Service        string `json:"service"`
	SourcePath     string `json:"source_path"`
	ContainerPath  string `json:"container_path"`
	Type           string `json:"type"` // "quota" | "bind" | "data"
	FSType         string `json:"fs_type,omitempty"`
	Provisioning   string `json:"provisioning,omitempty"`
	QuotaBytes     uint64 `json:"quota_bytes,omitempty"`
	BackupIncluded bool   `json:"backup_included"`
	ReadOnly       bool   `json:"read_only,omitempty"`
	ArchivePath    string `json:"archive_path,omitempty"`
}

// CMBackupHostDeps lists external networks, published host ports, and host devices required for restore.
type CMBackupHostDeps struct {
	Networks []string `json:"networks"`
	Ports    []string `json:"ports"`
	Devices  []string `json:"devices"`
}

// CMBackupRecord represents one discovered container backup on local/NFS or PBS storage.
type CMBackupRecord struct {
	ID              string `json:"id"`
	BackupURI       string `json:"backup_uri"`
	ProjectID       string `json:"project_id,omitempty"`
	ProjectUUID     string `json:"project_uuid,omitempty"`
	ProjectName     string `json:"project_name"`
	StorageID       string `json:"storage_id"`
	StorageName     string `json:"storage_name"`
	StorageType     string `json:"storage_type"` // "local" | "nfs" | "pbs"
	Format          string `json:"format"`       // "tar.zst" | "pbs"
	ConsistencyMode string `json:"consistency_mode,omitempty"`
	SizeBytes       uint64 `json:"size_bytes"`
	Protected       bool   `json:"protected"`
	Notes           string `json:"notes,omitempty"`
	CreatedAt       string `json:"created_at"`
}

// CMBackupInspectResult describes a parsed backup manifest and preflight conflict checks for restore.
type CMBackupInspectResult struct {
	BackupURI         string           `json:"backup_uri"`
	Manifest          CMBackupManifest `json:"manifest"`
	ExistingProjectID string           `json:"existing_project_id,omitempty"`
	NameConflict      bool             `json:"name_conflict"`
	PortConflicts     []string         `json:"port_conflicts"`
	MissingNetworks   []string         `json:"missing_networks"`
	AvailablePools    []CMStoragePool  `json:"available_pools"`
}

// CMBackupRequest configures an on-demand backup of a Compose project.
type CMBackupRequest struct {
	ProjectID       string `json:"project_id"`
	StorageID       string `json:"storage_id"`
	ConsistencyMode string `json:"consistency_mode"` // "stop" | "snapshot"
	IncludeImages   bool   `json:"include_images"`
	Protected       bool   `json:"protected"`
	Notes           string `json:"notes,omitempty"`
}

// CMRestoreRequest configures restoring a container backup in-place or as a clone.
type CMRestoreRequest struct {
	BackupURI        string            `json:"backup_uri"`
	Mode             string            `json:"mode"` // "in_place" | "clone"
	TargetStorageID  string            `json:"target_storage_id,omitempty"`
	ProjectName      string            `json:"project_name,omitempty"`
	PortOverrides    map[string]string `json:"port_overrides,omitempty"`
	NetworkOverrides map[string]string `json:"network_overrides,omitempty"`
	StartAfter       bool              `json:"start_after"`
}

// CMBackupRetention configures snapshot retention for a scheduled backup job.
type CMBackupRetention struct {
	KeepLast    int `json:"keep_last"`
	KeepDaily   int `json:"keep_daily"`
	KeepWeekly  int `json:"keep_weekly"`
	KeepMonthly int `json:"keep_monthly"`
}

// UnmarshalJSON accepts empty strings "" or numbers for retention counts.
func (r *CMBackupRetention) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parseFlexInt := func(key string) int {
		b, ok := raw[key]
		if !ok || len(b) == 0 || string(b) == "null" || string(b) == `""` {
			return 0
		}
		var n int
		if json.Unmarshal(b, &n) == nil {
			return n
		}
		var s string
		if json.Unmarshal(b, &s) == nil {
			v, _ := strconv.Atoi(strings.TrimSpace(s))
			return v
		}
		return 0
	}
	r.KeepLast = parseFlexInt("keep_last")
	r.KeepDaily = parseFlexInt("keep_daily")
	r.KeepWeekly = parseFlexInt("keep_weekly")
	r.KeepMonthly = parseFlexInt("keep_monthly")
	return nil
}

// CMBackupJob configures a recurring backup schedule for Container Manager projects.
type CMBackupJob struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Enabled         bool              `json:"enabled"`
	AllProjects     bool              `json:"all_projects"`
	ProjectIDs      []string          `json:"project_ids,omitempty"`
	StorageID       string            `json:"storage_id"`
	ConsistencyMode string            `json:"consistency_mode"` // "stop" | "snapshot"
	IncludeImages   bool              `json:"include_images"`
	ScheduleType    string            `json:"schedule_type"` // "daily" | "weekly" | "hourly"
	ScheduleTime    string            `json:"schedule_time"` // "HH:MM"
	Weekday         int               `json:"weekday"`       // 0..6
	Retention       CMBackupRetention `json:"retention"`
	LastRunAt       string            `json:"last_run_at,omitempty"`
	LastStatus      string            `json:"last_status,omitempty"`
	LastError       string            `json:"last_error,omitempty"`
	Running         bool              `json:"running,omitempty"`
	ActiveOpID      string            `json:"active_op_id,omitempty"`
	CreatedAt       string            `json:"created_at"`
	UpdatedAt       string            `json:"updated_at"`
}

func pbsBackupIDForCMProject(projectUUID string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(projectUUID), "-", "")
	if len(clean) > 8 {
		clean = clean[:8]
	}
	if clean == "" {
		clean = "project"
	}
	return "cm-" + clean
}

func (m *Manager) saveCMBackupJobsToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	list := make([]CMBackupJob, 0, len(m.cmBackupJobs))
	for _, j := range m.cmBackupJobs {
		cp := *j
		cp.Running = false
		cp.ActiveOpID = ""
		list = append(list, cp)
	}
	m.cmMu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt < list[j].CreatedAt })
	if raw, err := json.MarshalIndent(list, "", "  "); err != nil {
		log.Printf("puqnas-apps: marshal CM backup jobs failed: %v", err)
	} else if werr := m.systemClient.WriteVaultFile(cmBackupJobsVaultFile, append(raw, '\n')); werr != nil {
		log.Printf("puqnas-apps: write CM backup jobs vault failed: %v", werr)
	}
}

func (m *Manager) startCMBackupSchedulerOnce() {
	m.cmSchedOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(1 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					if m.IsShuttingDown() {
						return
					}
					m.runDueCMBackupJobs(time.Now().UTC())
				}
			}
		}()
	})
}

func (m *Manager) runDueCMBackupJobs(now time.Time) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	var dueIDs []string
	for _, j := range m.cmBackupJobs {
		if !j.Enabled {
			continue
		}
		if j.LastRunAt != "" {
			if last, err := time.Parse(time.RFC3339, j.LastRunAt); err == nil {
				switch j.ScheduleType {
				case "hourly":
					if now.Sub(last) < 55*time.Minute {
						continue
					}
				case "weekly":
					if int(now.Weekday()) != j.Weekday || now.Sub(last) < 20*time.Hour {
						continue
					}
				default:
					if now.Sub(last) < 20*time.Hour {
						continue
					}
				}
			}
		}
		if j.ScheduleType != "hourly" && j.ScheduleTime != "" {
			parts := strings.SplitN(j.ScheduleTime, ":", 2)
			if len(parts) == 2 {
				hh, _ := strconv.Atoi(parts[0])
				mm, _ := strconv.Atoi(parts[1])
				if now.Hour() != hh || now.Minute() < mm || now.Minute() > mm+4 {
					continue
				}
			}
		}
		dueIDs = append(dueIDs, j.ID)
	}
	m.cmMu.RUnlock()

	for _, id := range dueIDs {
		_, _ = m.StartRunCMBackupJobOperation(id, "scheduler")
	}
}

// StartBackupProjectOperation queues an asynchronous backup of a Compose project.
func (m *Manager) StartBackupProjectOperation(req CMBackupRequest, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[strings.TrimSpace(req.ProjectID)]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	if _, err := m.resolveCMStoragePool(context.Background(), req.StorageID, "backup"); err != nil {
		return CMOperation{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "project_backup",
		Title:       fmt.Sprintf("Backup Project: %s", proj.Name),
		Status:      "queued",
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		Action:      "backup",
		Target:      proj.Name,
		SourcePath:  proj.StorageID,
		DestPath:    req.StorageID,
		Phase:       "Queued — waiting for backup slot...",
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    []string{"project:" + proj.ID, "backup:" + proj.ID},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Preparing project backup...", func() (string, error) {
			rec, berr := m.BackupUserProjectWithProgress(ctx, req, actor, func(phase string, pct float64, done, total, speed, eta int64) {
				st.setProgress(phase, pct, done, total, speed, eta)
			})
			if berr != nil {
				return "", berr
			}
			return fmt.Sprintf("Created backup %s (%d MiB)", rec.ID, rec.SizeBytes/(1024*1024)), nil
		})
	}()
	return snap, nil
}

// BackupUserProjectWithProgress creates a streaming .tar.zst or PBS pxar backup of a Compose project.
func (m *Manager) BackupUserProjectWithProgress(
	ctx context.Context,
	req CMBackupRequest,
	actor string,
	onProgress func(phase string, pct float64, done, total, speedBps, etaSec int64),
) (CMBackupRecord, error) {
	m.ensureCMLoaded()
	pool, err := m.resolveCMStoragePool(ctx, req.StorageID, "backup")
	if err != nil {
		return CMBackupRecord{}, err
	}

	m.cmMu.RLock()
	p, ok := m.cmProjects[strings.TrimSpace(req.ProjectID)]
	if !ok {
		m.cmMu.RUnlock()
		return CMBackupRecord{}, os.ErrNotExist
	}
	proj := *p
	vdisks := make([]CMQuotaVolume, 0)
	for _, v := range m.cmVDisks {
		if v != nil {
			vdisks = append(vdisks, *v)
		}
	}
	m.cmMu.RUnlock()

	if proj.UUID == "" {
		proj.UUID = newUUIDv4()
	}

	mode := strings.ToLower(strings.TrimSpace(req.ConsistencyMode))
	if mode != "stop" && mode != "snapshot" {
		mode = "stop"
	}

	composeRaw, err := os.ReadFile(proj.ComposeFile)
	if err != nil {
		return CMBackupRecord{}, fmt.Errorf("read compose.yaml: %w", err)
	}
	envRaw, _ := os.ReadFile(proj.EnvFile)
	meta, hasMeta := readCMProjectMetaFile(proj.Path)
	visual, perr := m.ParseComposeToVisual(ctx, proj.Name, string(composeRaw), string(envRaw))
	if perr != nil {
		visual = parseComposeFallbackYAML(string(composeRaw))
	}
	m.applyMetaToVisual(proj.Path, &visual)

	// Build volume entries & host dependency summary
	var volEntries []CMBackupVolumeEntry
	var deps CMBackupHostDeps
	netSeen := make(map[string]bool)
	portSeen := make(map[string]bool)
	devSeen := make(map[string]bool)
	imgSeen := make(map[string]bool)
	var imageEntries []CMBackupImageEntry

	for _, s := range visual.Services {
		if s.Image != "" && !imgSeen[s.Image] {
			imgSeen[s.Image] = true
			imageEntries = append(imageEntries, CMBackupImageEntry{
				Reference:         s.Image,
				IncludedInArchive: req.IncludeImages,
			})
		}
		for _, n := range s.Networks {
			if n != "" && !netSeen[n] {
				netSeen[n] = true
				deps.Networks = append(deps.Networks, n)
			}
		}
		for _, pt := range s.Ports {
			spec := pt.HostPort + ":" + pt.ContainerPort
			if !portSeen[spec] {
				portSeen[spec] = true
				deps.Ports = append(deps.Ports, spec)
			}
		}
		for _, d := range s.Devices {
			if d != "" && !devSeen[d] {
				devSeen[d] = true
				deps.Devices = append(deps.Devices, d)
			}
		}
		for _, mnt := range s.Volumes {
			src := strings.TrimSpace(mnt.Source)
			if src == "" || mnt.Type == "volume" {
				continue
			}
			inc := DefaultCMMountBackup(src, mnt.Target, mnt.ReadOnly)
			if mnt.Backup != nil {
				inc = *mnt.Backup
			}
			entry := CMBackupVolumeEntry{
				MountID:        mnt.MountID,
				VolumeUUID:     mnt.VolumeUUID,
				Service:        s.Name,
				SourcePath:     src,
				ContainerPath:  mnt.Target,
				Type:           "bind",
				BackupIncluded: inc,
				ReadOnly:       mnt.ReadOnly,
			}
			for _, vd := range vdisks {
				cleanMnt := filepath.Clean(vd.MountPoint)
				cleanSrc := filepath.Clean(src)
				if cleanSrc == cleanMnt || strings.HasPrefix(cleanSrc, cleanMnt+"/") {
					entry.Type = "quota"
					entry.VolumeUUID = vd.UUID
					entry.FSType = vd.FSType
					entry.Provisioning = vd.Provisioning
					entry.QuotaBytes = vd.QuotaBytes
					if vd.Backup != nil && mnt.Backup == nil {
						entry.BackupIncluded = *vd.Backup
					}
					break
				}
			}
			if entry.BackupIncluded {
				idx := len(volEntries)
				entry.ArchivePath = fmt.Sprintf("volumes/vol_%d_%s.tar", idx, sanitizeCMName(s.Name))
			}
			volEntries = append(volEntries, entry)
		}
	}

	backupID := "cmb-" + randomCMID("")
	now := time.Now().UTC()
	manifest := CMBackupManifest{
		ManifestVersion: "1.0.0",
		BackupID:        backupID,
		CreatedAt:       now.Format(time.RFC3339),
		ConsistencyMode: mode,
		Project: CMBackupProjectManifest{
			UUID:           proj.UUID,
			Name:           proj.Name,
			StorageID:      proj.StorageID,
			ComposeContent: string(composeRaw),
			EnvEncrypted:   false,
			EnvPayload:     string(envRaw),
		},
		Images:           imageEntries,
		Volumes:          volEntries,
		HostDependencies: deps,
	}
	if hasMeta {
		manifest.Project.Meta = &meta
	}

	wasRunning := false
	if m.engine != nil {
		rows, _ := m.engine.ListContainers(ctx, false, "")
		slug := composeProjectName(proj.Name)
		for _, r := range rows {
			if strings.EqualFold(r.Labels["com.docker.compose.project"], slug) || strings.EqualFold(r.Labels["puqnas.project"], proj.Name) {
				wasRunning = true
				break
			}
		}
	}

	if mode == "stop" && wasRunning && m.engine != nil {
		if onProgress != nil {
			onProgress("Stopping project containers for consistent backup...", 10, 0, 0, 0, 0)
		}
		if cerr := m.engine.ComposeDown(ctx, composeProjectName(proj.Name), proj.ComposeFile, false); cerr != nil {
			return CMBackupRecord{}, fmt.Errorf("stop project for backup: %w", cerr)
		}
		defer func() {
			rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer rcancel()
			_ = m.engine.ComposeStream(rctx, composeProjectName(proj.Name), proj.ComposeFile, proj.EnvFile, nil, nil, "up", "-d", "--remove-orphans", "--pull=missing")
		}()
	}

	if strings.TrimSpace(req.Notes) == "" {
		req.Notes = proj.Name
	}
	if pool.Type == "pbs" {
		return m.createCMPBSBackup(ctx, proj, pool, manifest, req.Protected, req.Notes, actor, onProgress)
	}
	return m.createCMTarZstBackup(ctx, proj, pool, manifest, req.Protected, req.Notes, actor, onProgress)
}

func (m *Manager) createCMTarZstBackup(
	ctx context.Context,
	proj CMProject,
	pool CMStoragePool,
	manifest CMBackupManifest,
	protected bool,
	notes string,
	actor string,
	onProgress func(phase string, pct float64, done, total, speedBps, etaSec int64),
) (CMBackupRecord, error) {
	backupDir := filepath.Join(pool.Path, "backups", proj.UUID)
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		return CMBackupRecord{}, err
	}

	var estBytes uint64 = dirSizeBytes(proj.Path)
	for _, ve := range manifest.Volumes {
		if ve.BackupIncluded && ve.SourcePath != "" {
			estBytes += dirSizeBytes(ve.SourcePath)
		}
	}
	var st syscall.Statfs_t
	if syscall.Statfs(backupDir, &st) == nil && st.Bsize > 0 {
		free := st.Bavail * uint64(st.Bsize)
		const reserve = 64 * 1024 * 1024
		if free < estBytes/2+reserve {
			return CMBackupRecord{}, fmt.Errorf("insufficient free space on %s (%d MiB free)", pool.Name, free/(1024*1024))
		}
	}

	finalTar := filepath.Join(backupDir, manifest.BackupID+".tar.zst")
	partTar := finalTar + ".part"
	finalMeta := filepath.Join(backupDir, manifest.BackupID+".manifest.json")
	partMeta := finalMeta + ".part"
	defer func() {
		_ = os.Remove(partTar)
		_ = os.Remove(partMeta)
	}()

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return CMBackupRecord{}, err
	}

	pr, pw := io.Pipe()
	zstdCmd := exec.CommandContext(ctx, "zstd", "-T0", "-3", "-q", "-o", partTar, "-")
	zstdCmd.Stdin = pr
	var zstdErr strings.Builder
	zstdCmd.Stderr = &zstdErr
	if err := zstdCmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return CMBackupRecord{}, fmt.Errorf("start zstd stream: %w", err)
	}

	started := time.Now()
	var writtenBytes int64
	tw := tar.NewWriter(pw)
	writeErr := func() error {
		defer func() {
			_ = tw.Close()
			_ = pw.Close()
		}()
		writeMem := func(name string, mode int64, data []byte) error {
			hdr := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: time.Now().UTC()}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			_, err := tw.Write(data)
			writtenBytes += int64(len(data))
			return err
		}
		if err := writeMem("backup-manifest.json", 0o644, manifestBytes); err != nil {
			return err
		}
		if err := addDirToTar(ctx, tw, proj.Path, "project", &writtenBytes, func(done int64) {
			if onProgress != nil {
				elapsed := max(0.1, time.Since(started).Seconds())
				onProgress("Streaming project files...", 35, done, int64(estBytes), int64(float64(done)/elapsed), 0)
			}
		}); err != nil {
			return err
		}
		for i, ve := range manifest.Volumes {
			if !ve.BackupIncluded || ve.SourcePath == "" {
				continue
			}
			if _, serr := os.Stat(ve.SourcePath); serr != nil {
				continue
			}
			prefix := fmt.Sprintf("volumes/vol_%d", i)
			if err := addDirToTar(ctx, tw, ve.SourcePath, prefix, &writtenBytes, func(done int64) {
				if onProgress != nil {
					elapsed := max(0.1, time.Since(started).Seconds())
					pct := 40.0 + min(50.0, float64(done)*50.0/float64(max(uint64(1), estBytes)))
					onProgress(fmt.Sprintf("Streaming volume %s...", ve.ContainerPath), pct, done, int64(estBytes), int64(float64(done)/elapsed), 0)
				}
			}); err != nil {
				return err
			}
		}
		return nil
	}()

	waitErr := zstdCmd.Wait()
	if writeErr != nil {
		return CMBackupRecord{}, writeErr
	}
	if waitErr != nil {
		return CMBackupRecord{}, fmt.Errorf("zstd stream failed: %w (%s)", waitErr, strings.TrimSpace(zstdErr.String()))
	}

	var outSize uint64
	if fi, serr := os.Stat(partTar); serr == nil {
		outSize = uint64(fi.Size())
	}

	sidecar := struct {
		Manifest  CMBackupManifest `json:"manifest"`
		Protected bool             `json:"protected"`
		Notes     string           `json:"notes,omitempty"`
		SizeBytes uint64           `json:"size_bytes"`
	}{
		Manifest:  manifest,
		Protected: protected,
		Notes:     strings.TrimSpace(notes),
		SizeBytes: outSize,
	}
	sidecarRaw, _ := json.MarshalIndent(sidecar, "", "  ")
	if err := os.WriteFile(partMeta, append(sidecarRaw, '\n'), 0o644); err != nil {
		return CMBackupRecord{}, err
	}
	if err := os.Rename(partTar, finalTar); err != nil {
		return CMBackupRecord{}, err
	}
	if err := os.Rename(partMeta, finalMeta); err != nil {
		return CMBackupRecord{}, err
	}

	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Created container backup %s on pool %s (%d MiB)", manifest.BackupID, pool.Name, outSize/(1024*1024))
	return CMBackupRecord{
		ID:              manifest.BackupID,
		BackupURI:       finalTar,
		ProjectID:       proj.ID,
		ProjectUUID:     proj.UUID,
		ProjectName:     proj.Name,
		StorageID:       pool.ID,
		StorageName:     pool.Name,
		StorageType:     pool.Type,
		Format:          "tar.zst",
		ConsistencyMode: manifest.ConsistencyMode,
		SizeBytes:       outSize,
		Protected:       protected,
		Notes:           strings.TrimSpace(notes),
		CreatedAt:       manifest.CreatedAt,
	}, nil
}

func addDirToTar(ctx context.Context, tw *tar.Writer, srcDir, tarPrefix string, counter *int64, onBytes func(int64)) error {
	cleanSrc := filepath.Clean(srcDir)
	return filepath.WalkDir(cleanSrc, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, rerr := filepath.Rel(cleanSrc, path)
		if rerr != nil || rel == "." {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		var link string
		if info.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(path)
		}
		hdr, herr := tar.FileInfoHeader(info, link)
		if herr != nil {
			return herr
		}
		hdr.Name = filepath.ToSlash(filepath.Join(tarPrefix, rel))
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, ferr := os.Open(path)
		if ferr != nil {
			return ferr
		}
		n, cerr := io.Copy(tw, f)
		_ = f.Close()
		*counter += n
		if onBytes != nil {
			onBytes(*counter)
		}
		return cerr
	})
}

func (m *Manager) createCMPBSBackup(
	ctx context.Context,
	proj CMProject,
	pool CMStoragePool,
	manifest CMBackupManifest,
	protected bool,
	notes string,
	actor string,
	onProgress func(phase string, pct float64, done, total, speedBps, etaSec int64),
) (CMBackupRecord, error) {
	if onProgress != nil {
		onProgress("Checking PBS client...", 10, 0, 0, 0, 0)
	}
	bin, err := m.ensureCMPBSClient(ctx)
	if err != nil {
		return CMBackupRecord{}, err
	}
	m.cmMu.RLock()
	secret := m.cmStorageSecrets[pool.ID]
	m.cmMu.RUnlock()

	rc := pbsclient.RepoConfig{
		Server:      pool.PBSServer,
		Datastore:   pool.PBSDatastore,
		Namespace:   pool.PBSNamespace,
		AuthID:      pool.PBSAuthID,
		Fingerprint: pool.PBSFingerprint,
	}
	repoSpec, err := pbsclient.FormatRepository(rc)
	if err != nil {
		return CMBackupRecord{}, err
	}

	tmpMetaDir, err := os.MkdirTemp("", "puq-cm-pbs-*")
	if err != nil {
		return CMBackupRecord{}, err
	}
	defer func() { _ = os.RemoveAll(tmpMetaDir) }()
	manifestPath := filepath.Join(tmpMetaDir, "manifest.json")
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, manifestBytes, 0o600); err != nil {
		return CMBackupRecord{}, err
	}

	backupID := pbsBackupIDForCMProject(proj.UUID)
	nowTS := time.Now().UTC().Unix()
	args := []string{
		"backup",
		"manifest.conf:" + manifestPath,
		"project.pxar:" + proj.Path,
	}
	for i, ve := range manifest.Volumes {
		if !ve.BackupIncluded || ve.SourcePath == "" {
			continue
		}
		if _, serr := os.Stat(ve.SourcePath); serr == nil {
			args = append(args, fmt.Sprintf("vol_%d.pxar:%s", i, ve.SourcePath))
		}
	}
	args = append(args,
		"--repository", repoSpec,
		"--backup-type", "host",
		"--backup-id", backupID,
		"--backup-time", strconv.FormatInt(nowTS, 10),
		"--crypt-mode", "none",
	)
	if strings.TrimSpace(pool.PBSNamespace) != "" {
		args = append(args, "--ns", strings.TrimSpace(pool.PBSNamespace))
	}

	if onProgress != nil {
		onProgress("Uploading container pxar chunks to PBS...", 45, 0, 0, 0, 0)
	}
	if _, berr := sysexec.RunInDir(ctx, 2*time.Hour, "", pbsclient.BuildEnv(secret, pool.PBSFingerprint), nil, bin, args...); berr != nil {
		return CMBackupRecord{}, fmt.Errorf("proxmox-backup-client backup: %w", berr)
	}

	snapRef := fmt.Sprintf("host/%s/%s", backupID, time.Unix(nowTS, 0).UTC().Format(time.RFC3339))
	if strings.TrimSpace(notes) != "" {
		_ = pbsclient.UpdateNotes(ctx, bin, rc, secret, snapRef, notes)
	}
	if protected {
		_ = pbsclient.UpdateProtected(ctx, bin, rc, secret, snapRef, true)
	}

	uri := fmt.Sprintf("pbs://%s/host/%s/%d", pool.ID, backupID, nowTS)
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Backed up container project %s to PBS %s (%s)", proj.Name, pool.Name, snapRef)
	return CMBackupRecord{
		ID:              fmt.Sprintf("pbs-%s-%s-%d", pool.ID, backupID, nowTS),
		BackupURI:       uri,
		ProjectID:       proj.ID,
		ProjectUUID:     proj.UUID,
		ProjectName:     proj.Name,
		StorageID:       pool.ID,
		StorageName:     pool.Name,
		StorageType:     "pbs",
		Format:          "pbs",
		ConsistencyMode: manifest.ConsistencyMode,
		Protected:       protected,
		Notes:           strings.TrimSpace(notes),
		CreatedAt:       time.Unix(nowTS, 0).UTC().Format(time.RFC3339),
	}, nil
}

// ListCMBackups lists container backups across all enabled CM storage pools (local, NFS, PBS).
func (m *Manager) ListCMBackups(ctx context.Context, projectID, storageID string) []CMBackupRecord {
	pools := m.ListCMStoragePools(ctx)
	m.cmMu.RLock()
	projByUUID := make(map[string]*CMProject, len(m.cmProjects))
	for _, p := range m.cmProjects {
		projByUUID[p.UUID] = p
	}
	secrets := make(map[string]string, len(m.cmStorageSecrets))
	for k, v := range m.cmStorageSecrets {
		secrets[k] = v
	}
	m.cmMu.RUnlock()

	out := make([]CMBackupRecord, 0)
	for _, pool := range pools {
		if storageID != "" && pool.ID != storageID {
			continue
		}
		if !pool.Enabled {
			continue
		}
		if pool.Type == "pbs" {
			bin, err := m.ensureCMPBSClient(ctx)
			if err != nil {
				continue
			}
			rc := pbsclient.RepoConfig{
				Server:      pool.PBSServer,
				Datastore:   pool.PBSDatastore,
				Namespace:   pool.PBSNamespace,
				AuthID:      pool.PBSAuthID,
				Fingerprint: pool.PBSFingerprint,
			}
			snaps, serr := pbsclient.ListSnapshots(ctx, bin, rc, secrets[pool.ID])
			if serr != nil {
				continue
			}
			for _, sn := range snaps {
				if sn.BackupType != "host" || !strings.HasPrefix(sn.BackupID, "cm-") {
					continue
				}
				shortHex := strings.TrimPrefix(sn.BackupID, "cm-")
				pName := sn.BackupID
				pID := ""
				pUUID := ""
				for uuid, p := range projByUUID {
					if strings.HasPrefix(strings.ReplaceAll(uuid, "-", ""), shortHex) {
						pName = p.Name
						pID = p.ID
						pUUID = p.UUID
						break
					}
				}
				if projectID != "" && pID != projectID {
					continue
				}
				if sn.Size == 0 && m.hasActiveCMBackupForProject(pool.ID, pID) {
					continue
				}
				out = append(out, CMBackupRecord{
					ID:          fmt.Sprintf("pbs-%s-%s-%d", pool.ID, sn.BackupID, sn.BackupTime),
					BackupURI:   fmt.Sprintf("pbs://%s/host/%s/%d", pool.ID, sn.BackupID, sn.BackupTime),
					ProjectID:   pID,
					ProjectUUID: pUUID,
					ProjectName: pName,
					StorageID:   pool.ID,
					StorageName: pool.Name,
					StorageType: "pbs",
					Format:      "pbs",
					SizeBytes:   sn.Size,
					Protected:   sn.Protected,
					Notes:       sn.Comment,
					CreatedAt:   time.Unix(sn.BackupTime, 0).UTC().Format(time.RFC3339),
				})
			}
			continue
		}

		if pool.Path == "" || !pool.Online {
			continue
		}
		bkpRoot := filepath.Join(pool.Path, "backups")
		dirs, derr := os.ReadDir(bkpRoot)
		if derr != nil {
			continue
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			pUUID := d.Name()
			pDir := filepath.Join(bkpRoot, pUUID)
			files, ferr := os.ReadDir(pDir)
			if ferr != nil {
				continue
			}
			for _, f := range files {
				if !strings.HasSuffix(f.Name(), ".tar.zst") {
					continue
				}
				bID := strings.TrimSuffix(f.Name(), ".tar.zst")
				tarPath := filepath.Join(pDir, f.Name())
				metaPath := filepath.Join(pDir, bID+".manifest.json")
				rec := CMBackupRecord{
					ID:          bID,
					BackupURI:   tarPath,
					ProjectUUID: pUUID,
					ProjectName: pUUID,
					StorageID:   pool.ID,
					StorageName: pool.Name,
					StorageType: pool.Type,
					Format:      "tar.zst",
				}
				if info, ierr := f.Info(); ierr == nil {
					rec.SizeBytes = uint64(info.Size())
					rec.CreatedAt = info.ModTime().UTC().Format(time.RFC3339)
				}
				if p, ok := projByUUID[pUUID]; ok {
					rec.ProjectID = p.ID
					rec.ProjectName = p.Name
				}
				if raw, rerr := os.ReadFile(metaPath); rerr == nil {
					var side struct {
						Manifest  CMBackupManifest `json:"manifest"`
						Protected bool             `json:"protected"`
						Notes     string           `json:"notes"`
					}
					if json.Unmarshal(raw, &side) == nil {
						if side.Manifest.Project.Name != "" {
							rec.ProjectName = side.Manifest.Project.Name
						}
						if side.Manifest.CreatedAt != "" {
							rec.CreatedAt = side.Manifest.CreatedAt
						}
						rec.ConsistencyMode = side.Manifest.ConsistencyMode
						rec.Protected = side.Protected
						rec.Notes = side.Notes
					}
				}
				if projectID != "" && rec.ProjectID != projectID {
					continue
				}
				out = append(out, rec)
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		if out[i].BackupURI != out[j].BackupURI {
			return out[i].BackupURI < out[j].BackupURI
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (m *Manager) hasActiveCMBackupForProject(poolID, projectID string) bool {
	m.cmOpsMu.RLock()
	defer m.cmOpsMu.RUnlock()
	for _, st := range m.cmOps {
		snap := st.snapshot()
		if snap.Status != "queued" && snap.Status != "running" {
			continue
		}
		if snap.Kind != "project_backup" {
			continue
		}
		if snap.DestPath != "" && snap.DestPath != poolID {
			continue
		}
		if projectID == "" || snap.ProjectID == projectID {
			return true
		}
	}
	return false
}

// InspectCMBackup reads the backup manifest and detects port/network/name conflicts on this host.
func (m *Manager) InspectCMBackup(ctx context.Context, backupURI string) (CMBackupInspectResult, error) {
	manifest, err := m.readCMBackupManifest(ctx, backupURI)
	if err != nil {
		return CMBackupInspectResult{}, err
	}
	res := CMBackupInspectResult{
		BackupURI:       backupURI,
		Manifest:        manifest,
		PortConflicts:   []string{},
		MissingNetworks: []string{},
		AvailablePools:  m.ListCMStoragePools(ctx),
	}
	m.cmMu.RLock()
	for _, p := range m.cmProjects {
		if p.UUID == manifest.Project.UUID {
			res.ExistingProjectID = p.ID
		}
		if strings.EqualFold(p.Name, manifest.Project.Name) {
			res.NameConflict = true
		}
	}
	m.cmMu.RUnlock()

	if m.engine != nil {
		nets, _ := m.ListUserNetworks(ctx)
		existingNets := make(map[string]bool, len(nets))
		for _, n := range nets {
			existingNets[n.Name] = true
		}
		for _, n := range manifest.HostDependencies.Networks {
			if !existingNets[n] && n != "default" && n != "bridge" && n != "host" && n != "none" {
				res.MissingNetworks = append(res.MissingNetworks, n)
			}
		}
	}
	return res, nil
}

func (m *Manager) readCMBackupManifest(ctx context.Context, backupURI string) (CMBackupManifest, error) {
	if strings.HasPrefix(backupURI, "pbs://") {
		dsID, snapRef, err := parseCMPBSURI(backupURI)
		if err != nil {
			return CMBackupManifest{}, err
		}
		pool, err := m.resolveCMStoragePool(ctx, dsID, "")
		if err != nil {
			return CMBackupManifest{}, err
		}
		bin, err := m.ensureCMPBSClient(ctx)
		if err != nil {
			return CMBackupManifest{}, err
		}
		m.cmMu.RLock()
		secret := m.cmStorageSecrets[pool.ID]
		m.cmMu.RUnlock()
		rc := pbsclient.RepoConfig{
			Server:      pool.PBSServer,
			Datastore:   pool.PBSDatastore,
			Namespace:   pool.PBSNamespace,
			AuthID:      pool.PBSAuthID,
			Fingerprint: pool.PBSFingerprint,
		}
		raw, rerr := pbsclient.RestoreBlob(ctx, bin, rc, secret, snapRef, "manifest.conf.blob")
		if rerr != nil {
			return CMBackupManifest{}, rerr
		}
		var man CMBackupManifest
		if err := json.Unmarshal([]byte(raw), &man); err != nil {
			return CMBackupManifest{}, err
		}
		return man, nil
	}

	metaPath := strings.TrimSuffix(backupURI, ".tar.zst") + ".manifest.json"
	if raw, err := os.ReadFile(metaPath); err == nil {
		var side struct {
			Manifest CMBackupManifest `json:"manifest"`
		}
		if json.Unmarshal(raw, &side) == nil && side.Manifest.BackupID != "" {
			return side.Manifest, nil
		}
	}
	return CMBackupManifest{}, errors.New("backup manifest not found")
}

func parseCMPBSURI(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "pbs://") {
		return "", "", errors.New("not a pbs:// URI")
	}
	parts := strings.Split(strings.TrimPrefix(trimmed, "pbs://"), "/")
	if len(parts) != 4 {
		return "", "", fmt.Errorf("invalid PBS backup URI %q", raw)
	}
	sec, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || sec <= 0 {
		return "", "", fmt.Errorf("invalid PBS timestamp in %q", raw)
	}
	snapRef := fmt.Sprintf("%s/%s/%s", parts[1], parts[2], time.Unix(sec, 0).UTC().Format(time.RFC3339))
	return parts[0], snapRef, nil
}

// UpdateCMBackupMeta toggles protected state or notes on a container backup.
func (m *Manager) UpdateCMBackupMeta(ctx context.Context, backupURI string, protected *bool, notes *string, actor string) error {
	if strings.HasPrefix(backupURI, "pbs://") {
		dsID, snapRef, err := parseCMPBSURI(backupURI)
		if err != nil {
			return err
		}
		pool, err := m.resolveCMStoragePool(ctx, dsID, "")
		if err != nil {
			return err
		}
		bin, err := m.ensureCMPBSClient(ctx)
		if err != nil {
			return err
		}
		m.cmMu.RLock()
		secret := m.cmStorageSecrets[pool.ID]
		m.cmMu.RUnlock()
		rc := pbsclient.RepoConfig{
			Server:      pool.PBSServer,
			Datastore:   pool.PBSDatastore,
			Namespace:   pool.PBSNamespace,
			AuthID:      pool.PBSAuthID,
			Fingerprint: pool.PBSFingerprint,
		}
		if protected != nil {
			if uerr := pbsclient.UpdateProtected(ctx, bin, rc, secret, snapRef, *protected); uerr != nil {
				return uerr
			}
		}
		if notes != nil {
			if uerr := pbsclient.UpdateNotes(ctx, bin, rc, secret, snapRef, *notes); uerr != nil {
				return uerr
			}
		}
		return nil
	}

	metaPath := strings.TrimSuffix(backupURI, ".tar.zst") + ".manifest.json"
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return err
	}
	var side struct {
		Manifest  CMBackupManifest `json:"manifest"`
		Protected bool             `json:"protected"`
		Notes     string           `json:"notes,omitempty"`
		SizeBytes uint64           `json:"size_bytes"`
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		return err
	}
	if protected != nil {
		side.Protected = *protected
	}
	if notes != nil {
		side.Notes = strings.TrimSpace(*notes)
	}
	out, _ := json.MarshalIndent(side, "", "  ")
	return os.WriteFile(metaPath, append(out, '\n'), 0o644)
}

// DeleteCMBackup deletes an unprotected container backup archive.
func (m *Manager) DeleteCMBackup(ctx context.Context, backupURI, actor string) error {
	if strings.HasPrefix(backupURI, "pbs://") {
		dsID, snapRef, err := parseCMPBSURI(backupURI)
		if err != nil {
			return err
		}
		pool, err := m.resolveCMStoragePool(ctx, dsID, "")
		if err != nil {
			return err
		}
		bin, err := m.ensureCMPBSClient(ctx)
		if err != nil {
			return err
		}
		m.cmMu.RLock()
		secret := m.cmStorageSecrets[pool.ID]
		m.cmMu.RUnlock()
		rc := pbsclient.RepoConfig{
			Server:      pool.PBSServer,
			Datastore:   pool.PBSDatastore,
			Namespace:   pool.PBSNamespace,
			AuthID:      pool.PBSAuthID,
			Fingerprint: pool.PBSFingerprint,
		}
		return pbsclient.ForgetSnapshot(ctx, bin, rc, secret, snapRef)
	}

	metaPath := strings.TrimSuffix(backupURI, ".tar.zst") + ".manifest.json"
	if raw, err := os.ReadFile(metaPath); err == nil {
		var side struct {
			Protected bool `json:"protected"`
		}
		if json.Unmarshal(raw, &side) == nil && side.Protected {
			return errors.New("backup is protected; unprotect it before deleting")
		}
	}
	_ = os.Remove(metaPath)
	if err := os.Remove(backupURI); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.appendCMLog("INFO", actor, "Deleted container backup %s", filepath.Base(backupURI))
	return nil
}

func (m *Manager) resolveCMBackupStorageID(ctx context.Context, backupURI string) string {
	if strings.HasPrefix(backupURI, "pbs://") {
		if dsID, _, err := parseCMPBSURI(backupURI); err == nil {
			return dsID
		}
		return ""
	}
	clean := filepath.Clean(strings.TrimSpace(backupURI))
	for _, p := range m.ListCMStoragePools(ctx) {
		if p.Path != "" && strings.HasPrefix(clean, filepath.Clean(p.Path)+string(os.PathSeparator)) {
			return p.ID
		}
	}
	return ""
}

// StartDeleteCMBackupOperation deletes a container backup asynchronously in the task queue.
func (m *Manager) StartDeleteCMBackupOperation(ctx context.Context, backupURI, actor string) (CMOperation, error) {
	backupURI = strings.TrimSpace(backupURI)
	if backupURI == "" {
		return CMOperation{}, errors.New("backup_uri is required")
	}
	if !strings.HasPrefix(backupURI, "pbs://") {
		metaPath := strings.TrimSuffix(backupURI, ".tar.zst") + ".manifest.json"
		if raw, err := os.ReadFile(metaPath); err == nil {
			var side struct {
				Protected bool `json:"protected"`
			}
			if json.Unmarshal(raw, &side) == nil && side.Protected {
				return CMOperation{}, errors.New("backup is protected; unprotect it before deleting")
			}
		}
	}
	srcStorageID := m.resolveCMBackupStorageID(ctx, backupURI)
	base := filepath.Base(backupURI)
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "backup_delete",
		Title:       "Delete Backup: " + base,
		Status:      "queued",
		ProjectName: base,
		Action:      "delete",
		Target:      backupURI,
		SourcePath:  srcStorageID,
		Phase:       "Queued — deleting backup...",
		CanCancel:   false,
		Actor:       actor,
		LockKeys:    []string{"backup-uri:" + backupURI},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(bgCtx, st, true, "Deleting backup archive...", func() (string, error) {
			st.setProgress("Deleting backup archive...", 30, -1, -1, -1, -1)
			if derr := m.DeleteCMBackup(bgCtx, backupURI, actor); derr != nil {
				return "", derr
			}
			return fmt.Sprintf("Deleted backup %s", base), nil
		})
	}()
	return snap, nil
}

// StartMoveCMBackupOperation copies or moves a local/NFS container backup archive to another backup-capable pool.
func (m *Manager) StartMoveCMBackupOperation(ctx context.Context, backupURI, targetStorageID string, deleteSource bool, actor string) (CMOperation, error) {
	backupURI = strings.TrimSpace(backupURI)
	targetStorageID = strings.TrimSpace(targetStorageID)
	if backupURI == "" || targetStorageID == "" {
		return CMOperation{}, errors.New("backup_uri and target_storage_id are required")
	}
	if strings.HasPrefix(backupURI, "pbs://") {
		return CMOperation{}, errors.New("moving PBS snapshots between repositories is not supported")
	}
	dstPool, err := m.resolveCMStoragePool(ctx, targetStorageID, "backup")
	if err != nil {
		return CMOperation{}, err
	}
	if dstPool.Type == "pbs" || dstPool.Path == "" {
		return CMOperation{}, errors.New("target storage must be a mounted local or NFS pool")
	}
	srcStorageID := m.resolveCMBackupStorageID(ctx, backupURI)
	if srcStorageID == dstPool.ID {
		return CMOperation{}, errors.New("backup is already stored on the selected storage pool")
	}
	if _, err := os.Stat(backupURI); err != nil {
		return CMOperation{}, fmt.Errorf("backup archive not found: %w", err)
	}
	metaPath := strings.TrimSuffix(backupURI, ".tar.zst") + ".manifest.json"
	if deleteSource {
		if raw, err := os.ReadFile(metaPath); err == nil {
			var side struct {
				Protected bool `json:"protected"`
			}
			if json.Unmarshal(raw, &side) == nil && side.Protected {
				return CMOperation{}, errors.New("backup is protected; unprotect it before moving")
			}
		}
	}
	action := "copy"
	verb := "Copy"
	if deleteSource {
		action = "move"
		verb = "Move"
	}
	base := filepath.Base(backupURI)
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "backup_move",
		Title:       fmt.Sprintf("%s Backup: %s -> %s", verb, base, dstPool.Name),
		Status:      "queued",
		ProjectName: base,
		Action:      action,
		Target:      backupURI,
		SourcePath:  srcStorageID,
		DestPath:    dstPool.ID,
		Phase:       fmt.Sprintf("Queued — waiting to %s backup...", action),
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    []string{"backup-uri:" + backupURI},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(bgCtx, st, true, verb+"ing backup archive...", func() (string, error) {
			rec, merr := m.MoveCMBackupWithProgress(bgCtx, backupURI, dstPool.ID, deleteSource, actor, func(phase string, pct float64, done, total, speed, eta int64) {
				st.setProgress(phase, pct, done, total, speed, eta)
			})
			if merr != nil {
				return "", merr
			}
			return fmt.Sprintf("%sed backup to %s (%s)", verb, dstPool.Name, filepath.Base(rec.BackupURI)), nil
		})
	}()
	return snap, nil
}

// MoveCMBackupWithProgress copies or moves a local/NFS .tar.zst backup archive and manifest to targetStorageID.
func (m *Manager) MoveCMBackupWithProgress(
	ctx context.Context,
	backupURI, targetStorageID string,
	deleteSource bool,
	actor string,
	onProgress func(phase string, pct float64, done, total, speedBps, etaSec int64),
) (CMBackupRecord, error) {
	dstPool, err := m.resolveCMStoragePool(ctx, targetStorageID, "backup")
	if err != nil {
		return CMBackupRecord{}, err
	}
	if dstPool.Type == "pbs" || dstPool.Path == "" {
		return CMBackupRecord{}, errors.New("target storage must be a local or NFS pool")
	}
	cleanSrc := filepath.Clean(backupURI)
	srcInfo, err := os.Stat(cleanSrc)
	if err != nil {
		return CMBackupRecord{}, err
	}
	totalBytes := srcInfo.Size()
	pUUID := filepath.Base(filepath.Dir(cleanSrc))
	if pUUID == "" || pUUID == "." || pUUID == "backups" {
		pUUID = "shared"
	}
	dstDir := filepath.Join(dstPool.Path, "backups", pUUID)
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		return CMBackupRecord{}, err
	}
	fileName := filepath.Base(cleanSrc)
	dstTar := filepath.Join(dstDir, fileName)
	if filepath.Clean(dstTar) == cleanSrc {
		return CMBackupRecord{}, errors.New("source and destination paths are identical")
	}
	partTar := filepath.Join(dstDir, ".cm-move-"+fileName+".part")
	srcMeta := strings.TrimSuffix(cleanSrc, ".tar.zst") + ".manifest.json"
	dstMeta := strings.TrimSuffix(dstTar, ".tar.zst") + ".manifest.json"
	partMeta := filepath.Join(dstDir, ".cm-move-"+strings.TrimSuffix(fileName, ".tar.zst")+".manifest.json.part")
	defer func() {
		_ = os.Remove(partTar)
		_ = os.Remove(partMeta)
	}()

	in, err := os.Open(cleanSrc)
	if err != nil {
		return CMBackupRecord{}, err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(partTar, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return CMBackupRecord{}, err
	}

	buf := make([]byte, 1024*1024)
	var copied int64
	started := time.Now()
	lastReport := time.Time{}
	for {
		if ctx.Err() != nil {
			_ = out.Close()
			return CMBackupRecord{}, ctx.Err()
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				return CMBackupRecord{}, werr
			}
			copied += int64(n)
			if onProgress != nil && (time.Since(lastReport) >= 250*time.Millisecond || copied == totalBytes) {
				lastReport = time.Now()
				elapsed := max(0.1, time.Since(started).Seconds())
				speed := int64(float64(copied) / elapsed)
				pct := 100.0
				if totalBytes > 0 {
					pct = min(98.0, (float64(copied)*98.0)/float64(totalBytes))
				}
				eta := int64(-1)
				if speed > 0 && totalBytes > copied {
					eta = (totalBytes - copied) / speed
				}
				onProgress("Transferring backup archive...", pct, copied, totalBytes, speed, eta)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Close()
			return CMBackupRecord{}, rerr
		}
	}
	if err := out.Close(); err != nil {
		return CMBackupRecord{}, err
	}

	if rawMeta, merr := os.ReadFile(srcMeta); merr == nil {
		if werr := os.WriteFile(partMeta, rawMeta, 0o644); werr != nil {
			return CMBackupRecord{}, werr
		}
		if rerr := os.Rename(partMeta, dstMeta); rerr != nil {
			return CMBackupRecord{}, rerr
		}
	}
	if err := os.Rename(partTar, dstTar); err != nil {
		return CMBackupRecord{}, err
	}
	if deleteSource {
		_ = os.Remove(srcMeta)
		_ = os.Remove(cleanSrc)
	}
	if onProgress != nil {
		onProgress("Completed", 100, totalBytes, totalBytes, 0, 0)
	}
	m.appendCMLog("INFO", actor, "Moved container backup %s to pool %s (delete_source=%v)", fileName, dstPool.Name, deleteSource)
	return CMBackupRecord{
		ID:          strings.TrimSuffix(fileName, ".tar.zst"),
		BackupURI:   dstTar,
		ProjectUUID: pUUID,
		StorageID:   dstPool.ID,
		StorageName: dstPool.Name,
		StorageType: dstPool.Type,
		Format:      "tar.zst",
		SizeBytes:   uint64(totalBytes),
	}, nil
}

// StartRestoreProjectOperation queues an asynchronous restore of a container project backup.
func (m *Manager) StartRestoreProjectOperation(req CMRestoreRequest, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	projName := strings.TrimSpace(req.ProjectName)
	projID := ""
	if !strings.HasPrefix(req.BackupURI, "pbs://") {
		metaPath := strings.TrimSuffix(req.BackupURI, ".tar.zst") + ".manifest.json"
		if raw, rerr := os.ReadFile(metaPath); rerr == nil {
			var side struct {
				Manifest CMBackupManifest `json:"manifest"`
			}
			if json.Unmarshal(raw, &side) == nil {
				if projName == "" {
					projName = side.Manifest.Project.Name
				}
				m.cmMu.RLock()
				for _, p := range m.cmProjects {
					if p.UUID == side.Manifest.Project.UUID || strings.EqualFold(p.Name, projName) {
						projID = p.ID
						if projName == "" {
							projName = p.Name
						}
						break
					}
				}
				m.cmMu.RUnlock()
			}
		}
	}
	if projName != "" && projID == "" && strings.ToLower(strings.TrimSpace(req.Mode)) == "in_place" {
		m.cmMu.RLock()
		for _, p := range m.cmProjects {
			if strings.EqualFold(p.Name, projName) {
				projID = p.ID
				break
			}
		}
		m.cmMu.RUnlock()
	}
	lockKeys := []string{"restore:" + req.BackupURI}
	if projID != "" && strings.ToLower(strings.TrimSpace(req.Mode)) == "in_place" {
		lockKeys = append(lockKeys, "project:"+projID)
	} else if projName != "" {
		lockKeys = append(lockKeys, "project-name:"+strings.ToLower(projName))
	}
	displayName := projName
	if displayName == "" {
		displayName = filepath.Base(req.BackupURI)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "project_restore",
		Title:       "Restore Project: " + displayName,
		Status:      "queued",
		ProjectID:   projID,
		ProjectName: projName,
		Action:      "restore",
		Target:      req.BackupURI,
		DestPath:    req.TargetStorageID,
		Phase:       "Queued — waiting for restore slot...",
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    lockKeys,
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Restoring container project...", func() (string, error) {
			detail, rerr := m.RestoreCMBackupWithProgress(ctx, req, actor, func(phase string, pct float64) {
				st.setProgress(phase, pct, -1, -1, -1, -1)
			})
			if rerr != nil {
				return "", rerr
			}
			return fmt.Sprintf("Restored project %s (%s)", detail.Project.Name, detail.Project.Path), nil
		})
	}()
	return snap, nil
}

// RestoreCMBackupWithProgress restores a .tar.zst or PBS container backup in-place or as a clone.
func (m *Manager) RestoreCMBackupWithProgress(
	ctx context.Context,
	req CMRestoreRequest,
	actor string,
	onProgress func(phase string, pct float64),
) (CMProjectDetail, error) {
	m.ensureCMLoaded()
	if onProgress != nil {
		onProgress("Inspecting backup manifest...", 10)
	}
	manifest, err := m.readCMBackupManifest(ctx, req.BackupURI)
	if err != nil {
		return CMProjectDetail{}, err
	}
	var pool CMStoragePool
	if strings.TrimSpace(req.TargetStorageID) != "" {
		pool, err = m.resolveCMStoragePool(ctx, req.TargetStorageID, "projects")
	} else {
		pool, err = m.resolveDefaultCMStoragePool(ctx, "projects")
	}
	if err != nil {
		return CMProjectDetail{}, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "in_place" && mode != "clone" {
		mode = "clone"
	}

	projName := manifest.Project.Name
	projUUID := manifest.Project.UUID
	var existingID string
	var existingProj CMProject
	m.cmMu.RLock()
	for _, p := range m.cmProjects {
		if p.UUID == projUUID || strings.EqualFold(p.Name, projName) {
			existingID = p.ID
			existingProj = *p
			break
		}
	}
	m.cmMu.RUnlock()

	if mode == "clone" {
		projUUID = newUUIDv4()
		if n := sanitizeCMName(req.ProjectName); n != "" {
			projName = n
		} else {
			projName = sanitizeCMName(manifest.Project.Name + "-clone")
		}
	}

	projDir := filepath.Join(pool.Path, "projects", projUUID)
	dataBase := filepath.Join(pool.Path, "data", projUUID)
	stageProjDir := filepath.Join(pool.Path, "projects", ".cm-restore-proj-"+newUUIDv4())
	stageDataDir := filepath.Join(pool.Path, "data", ".cm-restore-data-"+newUUIDv4())
	if err := os.MkdirAll(stageProjDir, 0o755); err != nil {
		return CMProjectDetail{}, err
	}
	defer func() { _ = os.RemoveAll(stageProjDir) }()
	if err := os.MkdirAll(stageDataDir, 0o755); err != nil {
		return CMProjectDetail{}, err
	}
	defer func() { _ = os.RemoveAll(stageDataDir) }()

	volPathOverrides := make(map[string]string)
	for i, ve := range manifest.Volumes {
		if !ve.BackupIncluded || ve.SourcePath == "" {
			continue
		}
		finalVolDir := filepath.Join(dataBase, fmt.Sprintf("vol_%d", i))
		stageVolDir := filepath.Join(stageDataDir, fmt.Sprintf("vol_%d", i))
		if err := os.MkdirAll(stageVolDir, 0o755); err != nil {
			return CMProjectDetail{}, err
		}
		volPathOverrides[ve.SourcePath] = finalVolDir
	}

	composeText := applyCMComposeRestoreOverrides(manifest.Project.ComposeContent, req.PortOverrides, req.NetworkOverrides, volPathOverrides)
	if err := os.WriteFile(filepath.Join(stageProjDir, "compose.yaml"), []byte(composeText), 0o644); err != nil {
		return CMProjectDetail{}, err
	}
	if strings.TrimSpace(manifest.Project.EnvPayload) != "" {
		if err := os.WriteFile(filepath.Join(stageProjDir, ".env"), []byte(manifest.Project.EnvPayload), 0o600); err != nil {
			return CMBackupError(err)
		}
	}

	if onProgress != nil {
		onProgress("Extracting volume payloads...", 50)
	}
	if !strings.HasPrefix(req.BackupURI, "pbs://") {
		tmpExtract := filepath.Join(pool.Path, "data", ".cm-restore-extract-"+newUUIDv4())
		if err := os.MkdirAll(tmpExtract, 0o755); err != nil {
			return CMProjectDetail{}, err
		}
		defer func() { _ = os.RemoveAll(tmpExtract) }()
		if _, err := sysexec.RunInDir(ctx, 1*time.Hour, tmpExtract, nil, nil, "tar", "--zstd", "-xf", req.BackupURI, "-C", tmpExtract); err != nil {
			return CMProjectDetail{}, fmt.Errorf("extract backup archive: %w", err)
		}
		for i, ve := range manifest.Volumes {
			if !ve.BackupIncluded {
				continue
			}
			srcSub := filepath.Join(tmpExtract, "volumes", fmt.Sprintf("vol_%d", i))
			dstSub := filepath.Join(stageDataDir, fmt.Sprintf("vol_%d", i))
			if _, serr := os.Stat(srcSub); serr == nil {
				if err := os.MkdirAll(dstSub, 0o755); err != nil {
					return CMProjectDetail{}, err
				}
				if out, cpErr := exec.CommandContext(ctx, "cp", "-a", srcSub+"/.", dstSub).CombinedOutput(); cpErr != nil {
					return CMProjectDetail{}, fmt.Errorf("copy restored volume %d: %w (%s)", i, cpErr, strings.TrimSpace(string(out)))
				}
			}
		}
	}

	if mode == "in_place" && existingID != "" {
		if onProgress != nil {
			onProgress("Replacing existing project...", 75)
		}
		if m.engine != nil {
			_ = m.engine.ComposeDown(ctx, composeProjectName(existingProj.Name), existingProj.ComposeFile, false)
		}
	}

	stamp := fmt.Sprintf("%d", time.Now().UnixNano())
	var rollbackProj, rollbackData string
	if _, err := os.Stat(projDir); err == nil {
		rollbackProj = projDir + ".rollback-" + stamp
		if err := os.Rename(projDir, rollbackProj); err != nil {
			return CMProjectDetail{}, fmt.Errorf("backup existing project dir: %w", err)
		}
	}
	if _, err := os.Stat(dataBase); err == nil {
		rollbackData = dataBase + ".rollback-" + stamp
		if err := os.Rename(dataBase, rollbackData); err != nil {
			if rollbackProj != "" {
				_ = os.Rename(rollbackProj, projDir)
			}
			return CMProjectDetail{}, fmt.Errorf("backup existing data dir: %w", err)
		}
	}
	restoreRollbacks := func() {
		if rollbackProj != "" {
			_ = os.RemoveAll(projDir)
			_ = os.Rename(rollbackProj, projDir)
		}
		if rollbackData != "" {
			_ = os.RemoveAll(dataBase)
			_ = os.Rename(rollbackData, dataBase)
		}
	}

	if err := os.Rename(stageDataDir, dataBase); err != nil {
		restoreRollbacks()
		return CMProjectDetail{}, fmt.Errorf("activate restored data dir: %w", err)
	}
	if err := os.Rename(stageProjDir, projDir); err != nil {
		restoreRollbacks()
		return CMProjectDetail{}, fmt.Errorf("activate restored project dir: %w", err)
	}
	if rollbackProj != "" {
		_ = os.RemoveAll(rollbackProj)
	}
	if rollbackData != "" {
		_ = os.RemoveAll(rollbackData)
	}

	composeFile := filepath.Join(projDir, "compose.yaml")
	envFile := filepath.Join(projDir, ".env")

	now := time.Now().UTC().Format(time.RFC3339)
	proj := CMProject{
		ID:          randomCMID("prj"),
		UUID:        projUUID,
		Name:        projName,
		StorageID:   pool.ID,
		StorageName: pool.Name,
		VolumeID:    pool.VolumeID,
		Path:        projDir,
		ComposeFile: composeFile,
		EnvFile:     envFile,
		PathMode:    "pool",
		Status:      "stopped",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_ = writeCMProjectMetaFile(&proj, nil)

	m.cmMu.Lock()
	if mode == "in_place" && existingID != "" && existingID != proj.ID {
		delete(m.cmProjects, existingID)
	}
	m.cmProjects[proj.ID] = &proj
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()

	if req.StartAfter && m.engine != nil {
		if onProgress != nil {
			onProgress("Starting restored project...", 90)
		}
		_ = m.RunProjectComposeAction(ctx, proj.ID, "up", actor, nil)
	}
	m.appendCMLogScoped("INFO", actor, proj.Name, "", "Restored project %s (%s) to pool %s", proj.Name, mode, pool.Name)
	return m.GetUserProject(ctx, proj.ID)
}

func CMBackupError(err error) (CMProjectDetail, error) {
	return CMProjectDetail{}, err
}

func applyCMComposeRestoreOverrides(composeText string, portOverrides, netOverrides, volOverrides map[string]string) string {
	lines := strings.Split(composeText, "\n")
	section := ""
	sectionIndent := -1
	inTopNetworks := false

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent == 0 {
			inTopNetworks = strings.HasPrefix(trimmed, "networks:")
		}
		if section != "" && indent <= sectionIndent {
			section = ""
			sectionIndent = -1
		}
		switch {
		case strings.HasPrefix(trimmed, "ports:") && indent > 0:
			section = "ports"
			sectionIndent = indent
			continue
		case strings.HasPrefix(trimmed, "networks:") && indent > 0:
			section = "networks"
			sectionIndent = indent
			continue
		case strings.HasPrefix(trimmed, "volumes:") && indent > 0:
			section = "volumes"
			sectionIndent = indent
			continue
		}

		switch section {
		case "ports":
			for oldPort, newPort := range portOverrides {
				if oldPort == "" || newPort == "" {
					continue
				}
				if strings.HasPrefix(trimmed, "-") {
					// Match "- 80:80" or "- \"80:80\"" or "- 127.0.0.1:80:80" without touching other lines
					lines[i] = replacePortMappingLine(line, oldPort, newPort)
				}
			}
		case "networks":
			for oldNet, newNet := range netOverrides {
				if oldNet == "" || newNet == "" {
					continue
				}
				if trimmed == "- "+oldNet || trimmed == oldNet+":" {
					lines[i] = strings.Replace(line, oldNet, newNet, 1)
				}
			}
		case "volumes":
			for oldPath, newPath := range volOverrides {
				if oldPath == "" || newPath == "" {
					continue
				}
				if strings.Contains(line, oldPath+":") {
					lines[i] = strings.Replace(line, oldPath+":", newPath+":", 1)
				}
			}
		}
		if inTopNetworks && indent > 0 {
			for oldNet, newNet := range netOverrides {
				if oldNet != "" && newNet != "" && trimmed == oldNet+":" {
					lines[i] = strings.Replace(line, oldNet+":", newNet+":", 1)
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}

func replacePortMappingLine(line, oldPort, newPort string) string {
	idx := strings.Index(line, oldPort+":")
	if idx > 0 {
		prev := line[idx-1]
		if prev == ' ' || prev == '"' || prev == '\'' || prev == ':' || prev == '-' {
			return line[:idx] + newPort + line[idx+len(oldPort):]
		}
	}
	return line
}

// ListCMBackupJobs returns all configured Container Manager scheduled backup jobs.
func (m *Manager) ListCMBackupJobs() []CMBackupJob {
	m.ensureCMLoaded()
	m.cmOpsMu.RLock()
	activeByJob := make(map[string]string)
	for _, st := range m.cmOps {
		snap := st.snapshot()
		if (snap.Status == "running" || snap.Status == "queued") && snap.Kind == "backup_job" {
			activeByJob[snap.Target] = snap.ID
		}
	}
	m.cmOpsMu.RUnlock()

	m.cmMu.RLock()
	out := make([]CMBackupJob, 0, len(m.cmBackupJobs))
	for _, j := range m.cmBackupJobs {
		cp := *j
		if opID, ok := activeByJob[cp.ID]; ok {
			cp.Running = true
			cp.ActiveOpID = opID
		}
		out = append(out, cp)
	}
	m.cmMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

// SaveCMBackupJob creates or updates a Container Manager backup schedule job.
func (m *Manager) SaveCMBackupJob(job CMBackupJob, actor string) (CMBackupJob, error) {
	m.ensureCMLoaded()
	job.Name = strings.TrimSpace(job.Name)
	if job.Name == "" {
		return CMBackupJob{}, errors.New("backup job name is required")
	}
	if strings.TrimSpace(job.StorageID) == "" {
		return CMBackupJob{}, errors.New("storage_id is required")
	}
	if job.ConsistencyMode != "stop" && job.ConsistencyMode != "snapshot" {
		job.ConsistencyMode = "stop"
	}
	if job.ScheduleType == "" {
		job.ScheduleType = "daily"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	m.cmMu.Lock()
	if job.ID == "" {
		job.ID = randomCMID("cmbj")
		job.CreatedAt = now
	} else if prev, ok := m.cmBackupJobs[job.ID]; ok {
		job.CreatedAt = prev.CreatedAt
		job.LastRunAt = prev.LastRunAt
		job.LastStatus = prev.LastStatus
		job.LastError = prev.LastError
	} else {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	m.cmBackupJobs[job.ID] = &job
	m.cmMu.Unlock()
	m.saveCMBackupJobsToVault()
	m.appendCMLog("INFO", actor, "Saved container backup job %s", job.Name)
	return job, nil
}

// DeleteCMBackupJob deletes a Container Manager backup schedule job.
func (m *Manager) DeleteCMBackupJob(id, actor string) error {
	m.ensureCMLoaded()
	m.cmMu.Lock()
	if _, ok := m.cmBackupJobs[id]; !ok {
		m.cmMu.Unlock()
		return os.ErrNotExist
	}
	delete(m.cmBackupJobs, id)
	m.cmMu.Unlock()
	m.saveCMBackupJobsToVault()
	m.appendCMLog("INFO", actor, "Deleted container backup job %s", id)
	return nil
}

// StartRunCMBackupJobOperation executes a scheduled backup job asynchronously with 409 conflict guard.
func (m *Manager) StartRunCMBackupJobOperation(jobID, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	j, ok := m.cmBackupJobs[jobID]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	job := *j
	var projIDs []string
	if job.AllProjects {
		for pid := range m.cmProjects {
			projIDs = append(projIDs, pid)
		}
	} else {
		projIDs = append(projIDs, job.ProjectIDs...)
	}
	m.cmMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Hour)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:      "backup_job",
		Title:     "Backup Job: " + job.Name,
		Status:    "queued",
		Action:    "run",
		Target:    job.ID,
		DestPath:  job.StorageID,
		Phase:     "Queued — waiting for backup slot...",
		CanCancel: true,
		Actor:     actor,
		LockKeys:  []string{"cm-bjob:" + job.ID},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, fmt.Sprintf("Backing up %d project(s)...", len(projIDs)), func() (string, error) {
			var errs []string
			doneCnt := 0
			for idx, pid := range projIDs {
				if ctx.Err() != nil {
					break
				}
				st.setProgress(fmt.Sprintf("Backing up project %d/%d...", idx+1, len(projIDs)), float64(idx*100)/float64(max(1, len(projIDs))), -1, -1, -1, -1)
				_, berr := m.BackupUserProjectWithProgress(ctx, CMBackupRequest{
					ProjectID:       pid,
					StorageID:       job.StorageID,
					ConsistencyMode: job.ConsistencyMode,
					IncludeImages:   job.IncludeImages,
					Notes:           "Scheduled job: " + job.Name,
				}, actor, nil)
				if berr != nil {
					errs = append(errs, berr.Error())
				} else {
					doneCnt++
					m.applyCMBackupRetention(ctx, pid, job.StorageID, job.Retention, actor)
				}
			}
			nowStr := time.Now().UTC().Format(time.RFC3339)
			m.cmMu.Lock()
			if cur, exists := m.cmBackupJobs[job.ID]; exists {
				cur.LastRunAt = nowStr
				if len(errs) > 0 {
					cur.LastStatus = "failed"
					cur.LastError = strings.Join(errs, "; ")
				} else {
					cur.LastStatus = "completed"
					cur.LastError = ""
				}
			}
			m.cmMu.Unlock()
			m.saveCMBackupJobsToVault()
			if len(errs) > 0 {
				return "", errors.New(strings.Join(errs, "; "))
			}
			return fmt.Sprintf("Completed backup job %s (%d project(s))", job.Name, doneCnt), nil
		})
	}()
	return snap, nil
}

func (m *Manager) applyCMBackupRetention(ctx context.Context, projectID, storageID string, ret CMBackupRetention, actor string) {
	if ret.KeepLast <= 0 {
		return
	}
	all := m.ListCMBackups(ctx, projectID, storageID)
	if len(all) <= ret.KeepLast {
		return
	}
	for _, b := range all[ret.KeepLast:] {
		if !b.Protected {
			_ = m.DeleteCMBackup(ctx, b.BackupURI, actor)
		}
	}
}
