// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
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

	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/storage"
)

const (
	cmVDisksVaultFile    = "cm-vdisks.json"
	defaultVDiskMountDir = "/mnt/puq-docker-vdisks"
)

// CreateQuotaVolumeRequest configures a new quota-enforced virtual block disk.
type CreateQuotaVolumeRequest struct {
	Name         string `json:"name"`
	ProjectName  string `json:"project_name"`
	StorageID    string `json:"storage_id,omitempty"`
	VolumeID     string `json:"volume_id"`
	CustomDir    string `json:"custom_dir,omitempty"`
	SizeBytes    uint64 `json:"size_bytes"`
	FSType       string `json:"fs_type"`      // "btrfs" | "ext4"
	Provisioning string `json:"provisioning"` // "thin" | "thick"
	Backup       *bool  `json:"backup,omitempty"`
}

// MoveQuotaVolumeRequest reassigns a quota volume to another project and/or moves its .img file.
type MoveQuotaVolumeRequest struct {
	ProjectName        string `json:"project_name"`
	StorageID          string `json:"storage_id,omitempty"`
	VolumeID           string `json:"volume_id,omitempty"`
	CustomDir          string `json:"custom_dir,omitempty"`
	AutoStopContainers bool   `json:"auto_stop_containers,omitempty"`
}

func mountLoopWithFallback(ctx context.Context, imgPath, mountPoint string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "mount", "-o", "loop,discard", imgPath, mountPoint).CombinedOutput()
	if err == nil {
		return out, nil
	}
	// NFS and some backing filesystems reject discard on loop devices; retry without discard.
	out2, err2 := exec.CommandContext(ctx, "mount", "-o", "loop", imgPath, mountPoint).CombinedOutput()
	if err2 == nil {
		return out2, nil
	}
	return out, err
}

// ImportQuotaVolumeRequest registers an existing .img disk image (e.g. migrated from another NAS).
type ImportQuotaVolumeRequest struct {
	ImagePath         string `json:"image_path"`
	Name              string `json:"name"`
	ProjectName       string `json:"project_name"`
	RelocateToDefault bool   `json:"relocate_to_default,omitempty"`
	TargetDir         string `json:"target_dir,omitempty"`
	VolumeID          string `json:"volume_id,omitempty"`
	MountNow          *bool  `json:"mount_now,omitempty"`
}

// QuotaVolumeInspectResult describes a detected disk image before importing.
type QuotaVolumeInspectResult struct {
	ImagePath         string `json:"image_path"`
	SuggestedName     string `json:"suggested_name"`
	FSType            string `json:"fs_type"`
	Label             string `json:"label,omitempty"`
	SizeBytes         uint64 `json:"size_bytes"`
	ActualPoolBytes   uint64 `json:"actual_pool_bytes"`
	Provisioning      string `json:"provisioning"`
	VolumeID          string `json:"volume_id,omitempty"`
	VolumeName        string `json:"volume_name,omitempty"`
	AlreadyRegistered bool   `json:"already_registered"`
	ExistingID        string `json:"existing_id,omitempty"`
}

// TrimBatchResult summarizes a single or batch fstrim run across Quota Volumes.
type TrimBatchResult struct {
	TrimmedCount   int    `json:"trimmed_count"`
	SkippedCount   int    `json:"skipped_count"`
	ReclaimedBytes uint64 `json:"reclaimed_bytes"`
	Summary        string `json:"summary"`
}

// ListQuotaVolumes returns all registered quota virtual disks with live usage stats and attached containers.
func (m *Manager) ListQuotaVolumes(ctx context.Context) []CMQuotaVolume {
	return m.listQuotaVolumesWithRows(ctx, nil, false)
}

func (m *Manager) listQuotaVolumesWithRows(ctx context.Context, rows []docker.ContainerSummary, hasRows bool) []CMQuotaVolume {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	out := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	projByName := make(map[string]string, len(m.cmProjects)*2)
	projDisplayByName := make(map[string]string, len(m.cmProjects)*2)
	for _, p := range m.cmProjects {
		low := strings.ToLower(p.Name)
		slug := composeProjectName(p.Name)
		projByName[low] = p.ID
		projByName[slug] = p.ID
		projDisplayByName[low] = p.Name
		projDisplayByName[slug] = p.Name
	}
	for _, v := range m.cmVDisks {
		cp := *v
		cp.AttachedContainers = []CMNetworkContainerRef{}
		if cp.ProjectID == "" && cp.ProjectName != "" {
			cp.ProjectID = projByName[strings.ToLower(cp.ProjectName)]
		}
		out = append(out, cp)
	}
	m.cmMu.RUnlock()

	mountedPrefixes := m.mountedVolumePrefixes(ctx)
	for i := range out {
		refreshQuotaVolumeStatsWithVolumes(&out[i], mountedPrefixes)
	}

	if !hasRows && m.engine != nil && len(out) > 0 {
		if m.daemon == nil || m.daemon.Status(ctx).State == "running" {
			rows, _ = m.engine.ListContainers(ctx, true, "")
		}
	}

	if len(rows) > 0 && len(out) > 0 {
		for _, r := range rows {
			if isAppScopedLabels(r.Labels) {
				continue
			}
			cname := ""
			if len(r.Names) > 0 {
				cname = strings.TrimPrefix(r.Names[0], "/")
			}
			if cname == "" {
				cname = r.ID[:min(12, len(r.ID))]
			}
			cproj := r.Labels["puqnas.project"]
			if cproj == "" {
				cproj = r.Labels["com.docker.compose.project"]
			}
			if disp, ok := projDisplayByName[strings.ToLower(cproj)]; ok && disp != "" {
				cproj = disp
			}
			ref := CMNetworkContainerRef{
				ID:        r.ID,
				ShortID:   r.ID[:min(12, len(r.ID))],
				Name:      cname,
				State:     r.State,
				ProjectID: projByName[strings.ToLower(cproj)],
				Project:   cproj,
			}
			for i := range out {
				cleanPrefix := filepath.Clean(out[i].MountPoint)
				for _, mnt := range r.Mounts {
					src := filepath.Clean(mnt.Source)
					if src == cleanPrefix || strings.HasPrefix(src, cleanPrefix+"/") {
						out[i].AttachedContainers = append(out[i].AttachedContainers, ref)
						break
					}
				}
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectName != out[j].ProjectName {
			return out[i].ProjectName < out[j].ProjectName
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (m *Manager) mountedVolumePrefixes(ctx context.Context) []string {
	var prefixes []string
	if raw, err := os.ReadFile("/proc/mounts"); err == nil {
		seen := map[string]bool{}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 3 || fields[2] != "btrfs" {
				continue
			}
			mp := strings.TrimSpace(fields[1])
			rel := strings.TrimPrefix(mp, "/mnt/volumes/")
			if rel == mp || rel == "" || strings.Contains(rel, "/") {
				continue
			}
			clean := filepath.Clean(mp)
			if !seen[clean] {
				seen[clean] = true
				prefixes = append(prefixes, clean)
			}
		}
	}
	if len(prefixes) > 0 || m == nil || m.storageHTTP == nil {
		return prefixes
	}
	locs, err := m.FetchStorageLocations(ctx)
	if err != nil {
		return nil
	}
	for _, v := range locs.Volumes {
		if v.Mounted && strings.TrimSpace(v.MountPath) != "" {
			prefixes = append(prefixes, filepath.Clean(v.MountPath))
		}
	}
	return prefixes
}

// CreateQuotaVolume allocates a NOCOW virtual disk image, formats it as Btrfs or ext4, and mounts it.
func (m *Manager) CreateQuotaVolume(ctx context.Context, req CreateQuotaVolumeRequest) (CMQuotaVolume, error) {
	return m.CreateQuotaVolumeWithProgress(ctx, req, nil)
}

// CreateQuotaVolumeWithProgress allocates, formats, and mounts a quota volume while reporting phase progress.
func (m *Manager) CreateQuotaVolumeWithProgress(ctx context.Context, req CreateQuotaVolumeRequest, onProgress func(phase string, pct float64)) (CMQuotaVolume, error) {
	m.ensureCMLoaded()
	name := sanitizeCMName(req.Name)
	proj := sanitizeCMName(req.ProjectName)
	if name == "" {
		return CMQuotaVolume{}, errors.New("quota volume name is required")
	}
	if proj == "" {
		proj = "shared"
	}
	fsType := strings.ToLower(strings.TrimSpace(req.FSType))
	if fsType == "" {
		fsType = "btrfs"
	}
	if fsType != "btrfs" && fsType != "ext4" {
		return CMQuotaVolume{}, errors.New("fs_type must be btrfs or ext4")
	}
	prov := strings.ToLower(strings.TrimSpace(req.Provisioning))
	if prov == "" {
		prov = "thin"
	}
	if prov != "thin" && prov != "thick" {
		return CMQuotaVolume{}, errors.New("provisioning must be thin or thick")
	}
	minBytes := uint64(256 * 1024 * 1024)
	if req.SizeBytes < minBytes {
		return CMQuotaVolume{}, errors.New("minimum quota volume size is 256 MiB")
	}

	volMount, volName, volID, err := m.resolveStorageVolume(ctx, req.VolumeID)
	var pool *CMStoragePool
	var storageID, storageName string
	if sid := strings.TrimSpace(req.StorageID); sid != "" {
		p, serr := m.resolveCMStoragePool(ctx, sid, "volumes")
		if serr != nil {
			return CMQuotaVolume{}, serr
		}
		pool = &p
	} else if err != nil || strings.TrimSpace(req.CustomDir) == "" {
		if p, derr := m.resolveDefaultCMStoragePool(ctx, "volumes"); derr == nil && strings.TrimSpace(req.VolumeID) == "" {
			pool = &p
		}
	}
	if pool == nil && err != nil {
		return CMQuotaVolume{}, err
	}

	volUUID := newUUIDv4()
	var vdiskDir string
	if custom := strings.TrimSpace(req.CustomDir); custom != "" {
		cleanCustom, verr := ValidateUserProjectPath(custom)
		if verr != nil {
			return CMQuotaVolume{}, fmt.Errorf("invalid custom_dir: %w", verr)
		}
		vdiskDir = cleanCustom
		if locs, lerr := m.FetchStorageLocations(ctx); lerr == nil {
			for _, lv := range locs.Volumes {
				if lv.Mounted && lv.MountPath != "" && strings.HasPrefix(cleanCustom, filepath.Clean(lv.MountPath)+"/") {
					volID = lv.VolumeID
					volName = lv.Name
					break
				}
			}
		}
	} else if pool != nil {
		storageID = pool.ID
		storageName = pool.Name
		if pool.VolumeID != "" {
			volID = pool.VolumeID
			volName = pool.Name
		}
		vdiskDir = filepath.Join(pool.Path, "volumes", volUUID)
	} else {
		vdiskDir = filepath.Join(volMount, "@puq-docker-user", proj, ".vdisks")
	}
	if err := os.MkdirAll(vdiskDir, 0o755); err != nil {
		return CMQuotaVolume{}, fmt.Errorf("create vdisks dir: %w", err)
	}
	_ = storage.EnsureNOCOWDir(vdiskDir)

	imgPath := filepath.Join(vdiskDir, name+".img")
	if _, err := os.Stat(imgPath); err == nil {
		return CMQuotaVolume{}, fmt.Errorf("quota volume image %s already exists", imgPath)
	}
	mountPoint := filepath.Join(defaultVDiskMountDir, proj, name)
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return CMQuotaVolume{}, fmt.Errorf("create mount point: %w", err)
	}

	if onProgress != nil {
		onProgress("Allocating virtual disk image...", 20)
	}
	if prov == "thick" {
		if out, err := exec.CommandContext(ctx, "fallocate", "-l", strconv.FormatUint(req.SizeBytes, 10), imgPath).CombinedOutput(); err != nil {
			_ = os.Remove(imgPath)
			return CMQuotaVolume{}, fmt.Errorf("fallocate failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	} else {
		f, err := os.OpenFile(imgPath, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
		if err != nil {
			return CMQuotaVolume{}, fmt.Errorf("create sparse image: %w", err)
		}
		_ = f.Close()
		if err := os.Truncate(imgPath, int64(req.SizeBytes)); err != nil {
			_ = os.Remove(imgPath)
			return CMQuotaVolume{}, fmt.Errorf("truncate sparse image: %w", err)
		}
	}

	if onProgress != nil {
		onProgress("Formatting "+strings.ToUpper(fsType)+" filesystem...", 60)
	}
	if fsType == "btrfs" {
		if out, err := exec.CommandContext(ctx, "mkfs.btrfs", "-f", "-L", "puqvd_"+name, imgPath).CombinedOutput(); err != nil {
			_ = os.Remove(imgPath)
			return CMQuotaVolume{}, fmt.Errorf("mkfs.btrfs failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	} else {
		if out, err := exec.CommandContext(ctx, "mkfs.ext4", "-F", "-L", "puqvd_"+name, imgPath).CombinedOutput(); err != nil {
			_ = os.Remove(imgPath)
			return CMQuotaVolume{}, fmt.Errorf("mkfs.ext4 failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	if onProgress != nil {
		onProgress("Mounting loop device with TRIM...", 90)
	}
	if out, err := mountLoopWithFallback(ctx, imgPath, mountPoint); err != nil {
		_ = os.Remove(imgPath)
		return CMQuotaVolume{}, fmt.Errorf("mount loop failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	now := time.Now().UTC().Format(time.RFC3339)
	rec := CMQuotaVolume{
		ID:                 randomCMID("vd"),
		UUID:               volUUID,
		Name:               name,
		StorageID:          storageID,
		StorageName:        storageName,
		ProjectName:        proj,
		VolumeID:           volID,
		VolumeName:         volName,
		ImagePath:          imgPath,
		MountPoint:         mountPoint,
		FSType:             fsType,
		Provisioning:       prov,
		Backup:             req.Backup,
		QuotaBytes:         req.SizeBytes,
		Mounted:            true,
		ImageExists:        true,
		Status:             "mounted",
		AttachedContainers: []CMNetworkContainerRef{},
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	refreshQuotaVolumeStats(&rec)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", "system", proj, "", "Created %s quota volume %s (%s, %d MiB) at %s", fsType, name, prov, req.SizeBytes/(1024*1024), imgPath)
	return rec, nil
}

// ResizeQuotaVolume grows or shrinks a virtual disk image and its filesystem.
func (m *Manager) ResizeQuotaVolume(ctx context.Context, id string, newSizeBytes uint64, actor string) (CMQuotaVolume, error) {
	return m.ResizeQuotaVolumeWithProgress(ctx, id, newSizeBytes, actor, nil)
}

// ValidateResizeQuotaVolume checks resize preconditions before starting a background resize task.
func (m *Manager) ValidateResizeQuotaVolume(id string, newSizeBytes uint64) (CMQuotaVolume, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMQuotaVolume{}, os.ErrNotExist
	}
	rec := *existing
	m.cmMu.RUnlock()

	if newSizeBytes < 256*1024*1024 {
		return CMQuotaVolume{}, errors.New("minimum quota volume size is 256 MiB")
	}
	refreshQuotaVolumeStats(&rec)
	if !rec.ImageExists {
		return CMQuotaVolume{}, errors.New("disk image file is missing; relocate or delete the quota volume first")
	}
	if !rec.Mounted {
		return CMQuotaVolume{}, errors.New("mount the quota volume before resizing it")
	}
	if newSizeBytes < rec.QuotaBytes {
		margin := rec.UsedBytes / 10
		if margin < 512*1024*1024 {
			margin = 512 * 1024 * 1024
		}
		if newSizeBytes < rec.UsedBytes+margin {
			return CMQuotaVolume{}, fmt.Errorf("cannot shrink below used space plus safety margin (%d MiB)", (rec.UsedBytes+margin)/(1024*1024))
		}
	}
	return rec, nil
}

// ResizeQuotaVolumeWithProgress resizes a virtual disk and its filesystem with phase reporting.
func (m *Manager) ResizeQuotaVolumeWithProgress(ctx context.Context, id string, newSizeBytes uint64, actor string, onProgress func(phase string, pct float64)) (CMQuotaVolume, error) {
	rec, err := m.ValidateResizeQuotaVolume(id, newSizeBytes)
	if err != nil {
		return CMQuotaVolume{}, err
	}
	if newSizeBytes == rec.QuotaBytes {
		return rec, nil
	}

	grow := newSizeBytes > rec.QuotaBytes
	loopDev, err := findLoopDeviceForMount(rec.MountPoint)
	if err != nil {
		return CMQuotaVolume{}, fmt.Errorf("resolve loop device: %w", err)
	}

	if grow {
		if onProgress != nil {
			onProgress("Expanding virtual disk image...", 35)
		}
		if err := os.Truncate(rec.ImagePath, int64(newSizeBytes)); err != nil {
			return CMQuotaVolume{}, fmt.Errorf("grow image file: %w", err)
		}
		if out, err := exec.CommandContext(ctx, "losetup", "-c", loopDev).CombinedOutput(); err != nil {
			return CMQuotaVolume{}, fmt.Errorf("losetup -c failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		if onProgress != nil {
			onProgress("Resizing "+strings.ToUpper(rec.FSType)+" filesystem...", 75)
		}
		if rec.FSType == "btrfs" {
			if out, err := exec.CommandContext(ctx, "btrfs", "filesystem", "resize", "max", rec.MountPoint).CombinedOutput(); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("btrfs resize max failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		} else {
			if out, err := exec.CommandContext(ctx, "resize2fs", loopDev).CombinedOutput(); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("resize2fs failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	} else {
		if rec.FSType == "btrfs" {
			if onProgress != nil {
				onProgress("Shrinking Btrfs filesystem...", 40)
			}
			if out, err := exec.CommandContext(ctx, "btrfs", "filesystem", "resize", strconv.FormatUint(newSizeBytes, 10), rec.MountPoint).CombinedOutput(); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("btrfs shrink failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			if onProgress != nil {
				onProgress("Trimming & truncating disk image...", 80)
			}
			_, _ = exec.CommandContext(ctx, "fstrim", rec.MountPoint).CombinedOutput()
			if err := os.Truncate(rec.ImagePath, int64(newSizeBytes)); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("shrink image file: %w", err)
			}
			_, _ = exec.CommandContext(ctx, "losetup", "-c", loopDev).CombinedOutput()
		} else {
			if onProgress != nil {
				onProgress("Stopping dependent containers for offline ext4 shrink...", 15)
			}
			depContainers := m.findContainersUsingPath(ctx, rec.MountPoint)
			for _, cid := range depContainers {
				_ = m.engine.StopContainer(ctx, cid, 15)
			}
			restartDeps := func() {
				for _, cid := range depContainers {
					_ = m.engine.StartContainer(ctx, cid)
				}
			}
			if out, err := exec.CommandContext(ctx, "umount", rec.MountPoint).CombinedOutput(); err != nil {
				restartDeps()
				return CMQuotaVolume{}, fmt.Errorf("umount for ext4 shrink failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			if onProgress != nil {
				onProgress("Checking ext4 filesystem (e2fsck)...", 40)
			}
			if out, err := exec.CommandContext(ctx, "e2fsck", "-f", "-y", rec.ImagePath).CombinedOutput(); err != nil {
				if _, merr := exec.CommandContext(ctx, "mount", "-o", "loop,discard", rec.ImagePath, rec.MountPoint).CombinedOutput(); merr == nil {
					restartDeps()
				}
				return CMQuotaVolume{}, fmt.Errorf("e2fsck failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			if onProgress != nil {
				onProgress("Shrinking ext4 filesystem (resize2fs)...", 70)
			}
			sizeK := strconv.FormatUint(newSizeBytes/1024, 10) + "K"
			if out, err := exec.CommandContext(ctx, "resize2fs", rec.ImagePath, sizeK).CombinedOutput(); err != nil {
				if _, merr := exec.CommandContext(ctx, "mount", "-o", "loop,discard", rec.ImagePath, rec.MountPoint).CombinedOutput(); merr == nil {
					restartDeps()
				}
				return CMQuotaVolume{}, fmt.Errorf("ext4 resize2fs shrink failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			if err := os.Truncate(rec.ImagePath, int64(newSizeBytes)); err != nil {
				if _, merr := exec.CommandContext(ctx, "mount", "-o", "loop,discard", rec.ImagePath, rec.MountPoint).CombinedOutput(); merr == nil {
					restartDeps()
				}
				return CMQuotaVolume{}, fmt.Errorf("shrink ext4 image file: %w", err)
			}
			if onProgress != nil {
				onProgress("Remounting disk & restarting containers...", 90)
			}
			if out, err := exec.CommandContext(ctx, "mount", "-o", "loop,discard", rec.ImagePath, rec.MountPoint).CombinedOutput(); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("remount after ext4 shrink failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			restartDeps()
		}
	}

	rec.QuotaBytes = newSizeBytes
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	refreshQuotaVolumeStats(&rec)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", actor, rec.ProjectName, "", "Resized quota volume %s to %d MiB", rec.Name, newSizeBytes/(1024*1024))
	return rec, nil
}

// TrimQuotaVolume runs fstrim to punch holes in sparse .img files and reclaim pool space.
func (m *Manager) TrimQuotaVolume(ctx context.Context, id, actor string) (CMQuotaVolume, string, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMQuotaVolume{}, "", os.ErrNotExist
	}
	rec := *existing
	m.cmMu.RUnlock()

	refreshQuotaVolumeStats(&rec)
	if !rec.ImageExists {
		return rec, "", errors.New("disk image file is missing; cannot run TRIM")
	}
	if !rec.Mounted {
		return rec, "", errors.New("quota volume must be mounted before running TRIM")
	}

	out, err := exec.CommandContext(ctx, "fstrim", "-v", rec.MountPoint).CombinedOutput()
	if err != nil {
		return rec, string(out), fmt.Errorf("fstrim failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	refreshQuotaVolumeStats(&rec)
	m.appendCMLogScoped("INFO", actor, rec.ProjectName, "", "Reclaimed space on quota volume %s: %s", rec.Name, strings.TrimSpace(string(out)))
	return rec, strings.TrimSpace(string(out)), nil
}

// TrimQuotaVolumesBatch runs fstrim on one or all mounted Quota Volumes (used by Task Scheduler and UI).
func (m *Manager) TrimQuotaVolumesBatch(ctx context.Context, targetID, actor string, onProgress func(done, total int, current string)) (TrimBatchResult, error) {
	m.ensureCMLoaded()
	targetID = strings.TrimSpace(targetID)
	if targetID != "" && !strings.EqualFold(targetID, "all") {
		before := uint64(0)
		m.cmMu.RLock()
		if v, ok := m.cmVDisks[targetID]; ok {
			cp := *v
			refreshQuotaVolumeStats(&cp)
			before = cp.ActualPoolBytes
		}
		m.cmMu.RUnlock()
		rec, out, err := m.TrimQuotaVolume(ctx, targetID, actor)
		if err != nil {
			return TrimBatchResult{}, err
		}
		var reclaimed uint64
		if before > rec.ActualPoolBytes {
			reclaimed = before - rec.ActualPoolBytes
		}
		return TrimBatchResult{
			TrimmedCount:   1,
			ReclaimedBytes: reclaimed,
			Summary:        fmt.Sprintf("Trimmed quota volume %s: %s", rec.Name, out),
		}, nil
	}

	m.cmMu.RLock()
	list := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		list = append(list, *v)
	}
	m.cmMu.RUnlock()

	var mountedTargets []CMQuotaVolume
	skipped := 0
	for _, v := range list {
		refreshQuotaVolumeStats(&v)
		if v.Mounted && v.ImageExists {
			mountedTargets = append(mountedTargets, v)
		} else {
			skipped++
		}
	}

	if len(mountedTargets) == 0 {
		return TrimBatchResult{
			SkippedCount: skipped,
			Summary:      fmt.Sprintf("No mounted quota volumes to trim (%d skipped).", skipped),
		}, nil
	}

	trimmed := 0
	var reclaimedTotal uint64
	var errs []string
	for idx, v := range mountedTargets {
		if ctx.Err() != nil {
			return TrimBatchResult{}, ctx.Err()
		}
		if onProgress != nil {
			onProgress(idx, len(mountedTargets), v.Name)
		}
		before := v.ActualPoolBytes
		afterRec, _, err := m.TrimQuotaVolume(ctx, v.ID, actor)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", v.Name, err))
			continue
		}
		trimmed++
		if before > afterRec.ActualPoolBytes {
			reclaimedTotal += before - afterRec.ActualPoolBytes
		}
	}
	if onProgress != nil {
		onProgress(len(mountedTargets), len(mountedTargets), "")
	}
	if len(errs) > 0 && trimmed == 0 {
		return TrimBatchResult{}, errors.New(strings.Join(errs, "; "))
	}
	summary := fmt.Sprintf("Trimmed %d quota volume(s) (%d skipped), reclaimed %d MiB.", trimmed, skipped, reclaimedTotal/(1024*1024))
	if len(errs) > 0 {
		summary += " Errors: " + strings.Join(errs, "; ")
	}
	return TrimBatchResult{
		TrimmedCount:   trimmed,
		SkippedCount:   skipped,
		ReclaimedBytes: reclaimedTotal,
		Summary:        summary,
	}, nil
}

// MountQuotaVolume mounts a registered Quota Volume onto its host mount point and clears UserUnmounted.
func (m *Manager) MountQuotaVolume(ctx context.Context, id, actor string) (CMQuotaVolume, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMQuotaVolume{}, os.ErrNotExist
	}
	rec := *existing
	m.cmMu.RUnlock()

	mountedPrefixes := m.mountedVolumePrefixes(ctx)
	refreshQuotaVolumeStatsWithVolumes(&rec, mountedPrefixes)
	if rec.Status == "volume_locked" {
		return rec, errors.New("parent storage volume is locked or unmounted; unlock it in Storage Manager first")
	}
	if !rec.ImageExists {
		return rec, fmt.Errorf("disk image %s is missing; use Locate .img to relink it", rec.ImagePath)
	}
	if !isMountPointActive(rec.MountPoint) {
		if err := os.MkdirAll(rec.MountPoint, 0o755); err != nil {
			return rec, fmt.Errorf("create mount point: %w", err)
		}
		if out, err := mountLoopWithFallback(ctx, rec.ImagePath, rec.MountPoint); err != nil {
			return rec, fmt.Errorf("mount quota volume failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	rec.UserUnmounted = false
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	refreshQuotaVolumeStatsWithVolumes(&rec, mountedPrefixes)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", actor, rec.ProjectName, "", "Mounted quota volume %s at %s", rec.Name, rec.MountPoint)
	return rec, nil
}

// UnmountQuotaVolume cleanly unmounts a Quota Volume if no running containers use it.
func (m *Manager) UnmountQuotaVolume(ctx context.Context, id, actor string) (CMQuotaVolume, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMQuotaVolume{}, os.ErrNotExist
	}
	rec := *existing
	m.cmMu.RUnlock()

	if names := m.findRunningContainerNamesUsingPath(ctx, rec.MountPoint); len(names) > 0 {
		return rec, fmt.Errorf("cannot unmount: quota volume is in use by running container(s): %s", strings.Join(names, ", "))
	}

	refreshQuotaVolumeStats(&rec)
	if isMountPointActive(rec.MountPoint) {
		if out, err := exec.CommandContext(ctx, "umount", rec.MountPoint).CombinedOutput(); err != nil {
			if !rec.ImageExists {
				if out2, err2 := exec.CommandContext(ctx, "umount", "-l", rec.MountPoint).CombinedOutput(); err2 != nil {
					return rec, fmt.Errorf("lazy umount failed: %w (%s)", err2, strings.TrimSpace(string(out2)))
				}
			} else {
				return rec, fmt.Errorf("umount quota volume failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}

	rec.UserUnmounted = rec.ImageExists
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	refreshQuotaVolumeStats(&rec)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", actor, rec.ProjectName, "", "Unmounted quota volume %s", rec.Name)
	return rec, nil
}

// RelinkQuotaVolume updates a missing/unmounted quota volume to point to a relocated .img file and mounts it.
func (m *Manager) RelinkQuotaVolume(ctx context.Context, id, newImagePath, actor string) (CMQuotaVolume, error) {
	m.ensureCMLoaded()
	cleanPath, err := ValidateUserProjectPath(newImagePath)
	if err != nil {
		return CMQuotaVolume{}, fmt.Errorf("invalid image_path: %w", err)
	}
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMQuotaVolume{}, os.ErrNotExist
	}
	for otherID, other := range m.cmVDisks {
		if otherID != id && filepath.Clean(other.ImagePath) == cleanPath {
			m.cmMu.RUnlock()
			return CMQuotaVolume{}, fmt.Errorf("disk image %s is already registered as quota volume %q", cleanPath, other.Name)
		}
	}
	rec := *existing
	m.cmMu.RUnlock()

	if names := m.findRunningContainerNamesUsingPath(ctx, rec.MountPoint); len(names) > 0 {
		return rec, fmt.Errorf("stop running container(s) (%s) before relinking disk image", strings.Join(names, ", "))
	}

	fsType, _, sizeBytes, _, prov, err := detectDiskImageFS(cleanPath)
	if err != nil {
		return rec, err
	}

	if isMountPointActive(rec.MountPoint) {
		if out, err := exec.CommandContext(ctx, "umount", rec.MountPoint).CombinedOutput(); err != nil {
			_, _ = exec.CommandContext(ctx, "umount", "-l", rec.MountPoint).CombinedOutput()
			_ = out
		}
	}

	if err := os.MkdirAll(rec.MountPoint, 0o755); err != nil {
		return rec, fmt.Errorf("create mount point: %w", err)
	}
	if out, err := mountLoopWithFallback(ctx, cleanPath, rec.MountPoint); err != nil {
		return rec, fmt.Errorf("mount relinked disk failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	if locs, lerr := m.FetchStorageLocations(ctx); lerr == nil {
		for _, lv := range locs.Volumes {
			if lv.Mounted && lv.MountPath != "" && strings.HasPrefix(cleanPath, filepath.Clean(lv.MountPath)+"/") {
				rec.VolumeID = lv.VolumeID
				rec.VolumeName = lv.Name
				break
			}
		}
	}

	rec.ImagePath = cleanPath
	rec.FSType = fsType
	rec.Provisioning = prov
	rec.QuotaBytes = sizeBytes
	rec.UserUnmounted = false
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	refreshQuotaVolumeStats(&rec)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", actor, rec.ProjectName, "", "Relinked quota volume %s to %s", rec.Name, cleanPath)
	return rec, nil
}

// DeleteQuotaVolume unmounts and deletes a virtual disk image if no running container uses it.
func (m *Manager) DeleteQuotaVolume(ctx context.Context, id, actor string) error {
	return m.DeleteQuotaVolumeWithOpts(ctx, id, false, actor)
}

// DeleteQuotaVolumeWithOpts unmounts and unregisters a virtual disk, optionally keeping the .img file on disk.
func (m *Manager) DeleteQuotaVolumeWithOpts(ctx context.Context, id string, keepFile bool, actor string) error {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return os.ErrNotExist
	}
	rec := *existing
	m.cmMu.RUnlock()

	if names := m.findRunningContainerNamesUsingPath(ctx, rec.MountPoint); len(names) > 0 {
		return fmt.Errorf("quota volume is currently mounted by running container(s): %s", strings.Join(names, ", "))
	}
	refreshQuotaVolumeStats(&rec)
	if isMountPointActive(rec.MountPoint) {
		if out, err := exec.CommandContext(ctx, "umount", rec.MountPoint).CombinedOutput(); err != nil {
			if out2, err2 := exec.CommandContext(ctx, "umount", "-l", rec.MountPoint).CombinedOutput(); err2 != nil {
				if !rec.ImageExists || storage.IsFilesystemErrorIgnorableOnDelete(err) {
					// Best effort when backing storage is crashed/unrecoverable.
				} else {
					return fmt.Errorf("umount quota volume failed: %w (%s; %s)", err, strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
				}
			}
		}
	}
	if rec.LoopDevice != "" {
		_ = exec.CommandContext(ctx, "losetup", "-d", rec.LoopDevice).Run()
	}
	if !keepFile && rec.ImagePath != "" {
		_ = os.Remove(rec.ImagePath)
	}
	_ = os.Remove(rec.MountPoint)

	m.cmMu.Lock()
	delete(m.cmVDisks, id)
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", actor, rec.ProjectName, "", "Deleted quota volume %s (keep_file=%v)", rec.Name, keepFile)
	return nil
}

// InspectQuotaVolumeImage inspects an existing .img/.raw file on NAS storage for import.
func (m *Manager) InspectQuotaVolumeImage(ctx context.Context, rawPath string) (QuotaVolumeInspectResult, error) {
	m.ensureCMLoaded()
	cleanPath, err := ValidateUserProjectPath(rawPath)
	if err != nil {
		return QuotaVolumeInspectResult{}, fmt.Errorf("invalid image_path: %w", err)
	}
	fsType, label, sizeBytes, allocBytes, prov, err := detectDiskImageFS(cleanPath)
	if err != nil {
		return QuotaVolumeInspectResult{}, err
	}
	res := QuotaVolumeInspectResult{
		ImagePath:       cleanPath,
		SuggestedName:   sanitizeCMName(strings.TrimSuffix(filepath.Base(cleanPath), filepath.Ext(cleanPath))),
		FSType:          fsType,
		Label:           label,
		SizeBytes:       sizeBytes,
		ActualPoolBytes: allocBytes,
		Provisioning:    prov,
	}
	if res.SuggestedName == "" {
		res.SuggestedName = "imported-disk"
	}

	m.cmMu.RLock()
	for _, v := range m.cmVDisks {
		if filepath.Clean(v.ImagePath) == cleanPath {
			res.AlreadyRegistered = true
			res.ExistingID = v.ID
			break
		}
	}
	m.cmMu.RUnlock()

	if locs, lerr := m.FetchStorageLocations(ctx); lerr == nil {
		bestLen := 0
		for _, lv := range locs.Volumes {
			if !lv.Mounted || lv.MountPath == "" {
				continue
			}
			mp := filepath.Clean(lv.MountPath)
			if strings.HasPrefix(cleanPath, mp+"/") && len(mp) > bestLen {
				bestLen = len(mp)
				res.VolumeID = lv.VolumeID
				res.VolumeName = lv.Name
			}
		}
	}
	return res, nil
}

// ImportQuotaVolume registers an existing .img disk image (optionally relocating it) and mounts it.
func (m *Manager) ImportQuotaVolume(ctx context.Context, req ImportQuotaVolumeRequest, actor string, onProgress func(phase string, pct float64, done, total, speedBps, etaSec int64)) (CMQuotaVolume, error) {
	m.ensureCMLoaded()
	cleanSrc, err := ValidateUserProjectPath(req.ImagePath)
	if err != nil {
		return CMQuotaVolume{}, fmt.Errorf("invalid image_path: %w", err)
	}
	fsType, _, sizeBytes, _, prov, err := detectDiskImageFS(cleanSrc)
	if err != nil {
		return CMQuotaVolume{}, err
	}

	name := sanitizeCMName(req.Name)
	if name == "" {
		name = sanitizeCMName(strings.TrimSuffix(filepath.Base(cleanSrc), filepath.Ext(cleanSrc)))
	}
	if name == "" {
		return CMQuotaVolume{}, errors.New("valid quota volume name is required")
	}
	proj := sanitizeCMName(req.ProjectName)
	if proj == "" {
		proj = "shared"
	}

	m.cmMu.RLock()
	for _, v := range m.cmVDisks {
		if filepath.Clean(v.ImagePath) == cleanSrc {
			m.cmMu.RUnlock()
			return CMQuotaVolume{}, fmt.Errorf("disk image %s is already registered as %q", cleanSrc, v.Name)
		}
		if strings.EqualFold(v.ProjectName, proj) && strings.EqualFold(v.Name, name) {
			m.cmMu.RUnlock()
			return CMQuotaVolume{}, fmt.Errorf("quota volume %q already exists in project %q", name, proj)
		}
	}
	m.cmMu.RUnlock()

	volID := strings.TrimSpace(req.VolumeID)
	volName := ""
	volMount := ""
	if locs, lerr := m.FetchStorageLocations(ctx); lerr == nil {
		bestLen := 0
		for _, lv := range locs.Volumes {
			if !lv.Mounted || lv.MountPath == "" {
				continue
			}
			mp := filepath.Clean(lv.MountPath)
			if volID != "" && lv.VolumeID == volID {
				volMount = mp
				volName = lv.Name
			}
			if volID == "" && strings.HasPrefix(cleanSrc, mp+"/") && len(mp) > bestLen {
				bestLen = len(mp)
				volID = lv.VolumeID
				volName = lv.Name
				volMount = mp
			}
		}
	}

	finalImgPath := cleanSrc
	var targetDir string
	if strings.TrimSpace(req.TargetDir) != "" {
		td, derr := ValidateUserProjectPath(req.TargetDir)
		if derr != nil {
			return CMQuotaVolume{}, fmt.Errorf("invalid target_dir: %w", derr)
		}
		targetDir = td
	} else if req.RelocateToDefault {
		if volMount == "" {
			var rerr error
			volMount, volName, volID, rerr = m.resolveStorageVolume(ctx, volID)
			if rerr != nil {
				return CMQuotaVolume{}, rerr
			}
		}
		targetDir = filepath.Join(volMount, "@puq-docker-user", proj, ".vdisks")
	}

	if targetDir != "" {
		destPath := filepath.Join(targetDir, name+".img")
		if filepath.Clean(destPath) != cleanSrc {
			if _, serr := os.Stat(destPath); serr == nil {
				return CMQuotaVolume{}, fmt.Errorf("target disk image %s already exists", destPath)
			}
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("create target directory: %w", err)
			}
			_ = storage.EnsureNOCOWDir(targetDir)
			if onProgress != nil {
				onProgress("Relocating imported disk image...", 10, 0, int64(sizeBytes), 0, 0)
			}
			if err := moveQuotaImageWithProgress(ctx, cleanSrc, destPath, func(done, total, speedBps, etaSec int64) {
				if onProgress != nil {
					pct := 10.0
					if total > 0 {
						pct = 10.0 + (float64(done)*80.0)/float64(total)
					}
					onProgress("Relocating imported disk image...", pct, done, total, speedBps, etaSec)
				}
			}); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("relocate imported disk image: %w", err)
			}
			finalImgPath = destPath
		}
	} else {
		_ = storage.EnsureNOCOWDir(filepath.Dir(finalImgPath))
	}

	mountPoint := filepath.Join(defaultVDiskMountDir, proj, name)
	mountNow := true
	if req.MountNow != nil {
		mountNow = *req.MountNow
	}
	if mountNow {
		if onProgress != nil {
			onProgress("Mounting imported disk image...", 92, int64(sizeBytes), int64(sizeBytes), 0, 0)
		}
		if err := os.MkdirAll(mountPoint, 0o755); err != nil {
			return CMQuotaVolume{}, fmt.Errorf("create mount point: %w", err)
		}
		if !isMountPointActive(mountPoint) {
			if out, err := mountLoopWithFallback(ctx, finalImgPath, mountPoint); err != nil {
				return CMQuotaVolume{}, fmt.Errorf("mount imported disk failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	rec := CMQuotaVolume{
		ID:                 randomCMID("vd"),
		Name:               name,
		ProjectName:        proj,
		VolumeID:           volID,
		VolumeName:         volName,
		ImagePath:          finalImgPath,
		MountPoint:         mountPoint,
		FSType:             fsType,
		Provisioning:       prov,
		QuotaBytes:         sizeBytes,
		Mounted:            mountNow,
		ImageExists:        true,
		UserUnmounted:      !mountNow,
		AttachedContainers: []CMNetworkContainerRef{},
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	refreshQuotaVolumeStats(&rec)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.appendCMLogScoped("INFO", actor, proj, "", "Imported %s quota volume %s from %s", fsType, name, finalImgPath)
	return rec, nil
}

// ValidateMoveQuotaVolume validates move preconditions synchronously before launching background move.
func (m *Manager) ValidateMoveQuotaVolume(ctx context.Context, id string, req MoveQuotaVolumeRequest) (CMQuotaVolume, string, string, string, string, string, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	existing, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMQuotaVolume{}, "", "", "", "", "", os.ErrNotExist
	}
	rec := *existing
	m.cmMu.RUnlock()

	refreshQuotaVolumeStats(&rec)
	if !rec.ImageExists {
		return CMQuotaVolume{}, "", "", "", "", "", errors.New("disk image file is missing; cannot move")
	}
	if !req.AutoStopContainers {
		if names := m.findRunningContainerNamesUsingPath(ctx, rec.MountPoint); len(names) > 0 {
			return CMQuotaVolume{}, "", "", "", "", "", fmt.Errorf("stop containers using this quota volume before moving it (%s)", strings.Join(names, ", "))
		}
	}

	newProj := sanitizeCMName(req.ProjectName)
	if newProj == "" {
		newProj = rec.ProjectName
	}
	if newProj == "" {
		newProj = "shared"
	}

	newVolID := rec.VolumeID
	newVolName := rec.VolumeName
	newVDiskDir := filepath.Dir(rec.ImagePath)

	if custom := strings.TrimSpace(req.CustomDir); custom != "" {
		cleanCustom, verr := ValidateUserProjectPath(custom)
		if verr != nil {
			return CMQuotaVolume{}, "", "", "", "", "", fmt.Errorf("invalid custom_dir: %w", verr)
		}
		newVDiskDir = cleanCustom
		if locs, lerr := m.FetchStorageLocations(ctx); lerr == nil {
			for _, lv := range locs.Volumes {
				if lv.Mounted && lv.MountPath != "" && strings.HasPrefix(cleanCustom, filepath.Clean(lv.MountPath)+"/") {
					newVolID = lv.VolumeID
					newVolName = lv.Name
					break
				}
			}
		}
	} else if sid := strings.TrimSpace(req.StorageID); sid != "" {
		pool, serr := m.resolveCMStoragePool(ctx, sid, "volumes")
		if serr != nil {
			return CMQuotaVolume{}, "", "", "", "", "", serr
		}
		volUUID := rec.UUID
		if volUUID == "" {
			volUUID = newUUIDv4()
		}
		newVolID = pool.VolumeID
		newVolName = pool.Name
		newVDiskDir = filepath.Join(pool.Path, "volumes", volUUID)
	} else if strings.TrimSpace(req.VolumeID) != "" && req.VolumeID != rec.VolumeID {
		volMount, volName, volID, err := m.resolveStorageVolume(ctx, req.VolumeID)
		if err != nil {
			return CMQuotaVolume{}, "", "", "", "", "", err
		}
		newVolID = volID
		newVolName = volName
		newVDiskDir = filepath.Join(volMount, "@puq-docker-user", newProj, ".vdisks")
	} else if newProj != rec.ProjectName && strings.Contains(rec.ImagePath, "/@puq-docker-user/") {
		if volMount, volName, volID, err := m.resolveStorageVolume(ctx, rec.VolumeID); err == nil {
			newVolID = volID
			newVolName = volName
			newVDiskDir = filepath.Join(volMount, "@puq-docker-user", newProj, ".vdisks")
		}
	}

	newImgPath := filepath.Join(newVDiskDir, rec.Name+".img")
	newMountPoint := filepath.Join(defaultVDiskMountDir, newProj, rec.Name)
	if filepath.Clean(newImgPath) == filepath.Clean(rec.ImagePath) && newProj == rec.ProjectName {
		return CMQuotaVolume{}, "", "", "", "", "", errors.New("select a different target storage pool, folder, or project")
	}

	if newImgPath != rec.ImagePath {
		if _, err := os.Stat(newImgPath); err == nil {
			return CMQuotaVolume{}, "", "", "", "", "", fmt.Errorf("target quota volume image %s already exists", newImgPath)
		}
		var st syscall.Statfs_t
		if checkDir := existingAncestorDir(newVDiskDir); checkDir != "" && syscall.Statfs(checkDir, &st) == nil && st.Bsize > 0 {
			freeBytes := st.Bavail * uint64(st.Bsize)
			needBytes := rec.ActualPoolBytes
			if needBytes == 0 {
				if fi, ferr := os.Stat(rec.ImagePath); ferr == nil {
					needBytes = uint64(fi.Size())
				}
			}
			const safetyReserve = uint64(64 * 1024 * 1024)
			if freeBytes < needBytes+safetyReserve {
				return CMQuotaVolume{}, "", "", "", "", "", fmt.Errorf("insufficient free space at destination (%d MiB free, %d MiB required)", freeBytes/(1024*1024), (needBytes+safetyReserve)/(1024*1024))
			}
		}
	}
	return rec, newProj, newVolID, newVolName, newImgPath, newMountPoint, nil
}

// MoveQuotaVolume reassigns a quota volume to another project and/or moves its backing .img file.
func (m *Manager) MoveQuotaVolume(ctx context.Context, id string, req MoveQuotaVolumeRequest, actor string) (CMQuotaVolume, error) {
	return m.MoveQuotaVolumeWithProgress(ctx, id, req, actor, nil)
}

// MoveQuotaVolumeWithProgress moves a quota volume with live byte progress and cancellation rollback.
func (m *Manager) MoveQuotaVolumeWithProgress(ctx context.Context, id string, req MoveQuotaVolumeRequest, actor string, onProgress func(phase string, pct float64, done, total, speedBps, etaSec int64)) (CMQuotaVolume, error) {
	rec, newProj, newVolID, newVolName, newImgPath, newMountPoint, err := m.ValidateMoveQuotaVolume(ctx, id, req)
	if err != nil {
		return CMQuotaVolume{}, err
	}
	newVDiskDir := filepath.Dir(newImgPath)
	oldMountPoint := rec.MountPoint

	var stoppedContainerIDs []string
	var affectedProjects []CMProject
	if req.AutoStopContainers && m.engine != nil {
		stoppedContainerIDs = m.findContainersUsingPath(ctx, oldMountPoint)
		if len(stoppedContainerIDs) > 0 && onProgress != nil {
			onProgress("Stopping attached containers...", 2, 0, int64(rec.QuotaBytes), 0, 0)
		}
		for _, cid := range stoppedContainerIDs {
			_ = m.engine.StopContainer(ctx, cid, 15)
		}
	}
	if newMountPoint != oldMountPoint {
		m.cmMu.RLock()
		for _, p := range m.cmProjects {
			if raw, rerr := os.ReadFile(p.ComposeFile); rerr == nil && strings.Contains(string(raw), oldMountPoint) {
				affectedProjects = append(affectedProjects, *p)
			}
		}
		m.cmMu.RUnlock()
	}

	restartStopped := func() {
		if m.engine == nil || len(stoppedContainerIDs) == 0 {
			return
		}
		for _, cid := range stoppedContainerIDs {
			_ = m.engine.StartContainer(context.Background(), cid)
		}
	}

	wasMounted := isMountPointActive(oldMountPoint)
	if (newImgPath != rec.ImagePath || newMountPoint != oldMountPoint) && wasMounted {
		if onProgress != nil {
			onProgress("Unmounting virtual disk...", 5, 0, int64(rec.QuotaBytes), 0, 0)
		}
		if out, err := exec.CommandContext(ctx, "umount", oldMountPoint).CombinedOutput(); err != nil {
			restartStopped()
			return CMQuotaVolume{}, fmt.Errorf("umount quota volume failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	if newImgPath != rec.ImagePath {
		if err := os.MkdirAll(newVDiskDir, 0o755); err != nil {
			if wasMounted {
				_, _ = mountLoopWithFallback(context.Background(), rec.ImagePath, oldMountPoint)
			}
			restartStopped()
			return CMQuotaVolume{}, fmt.Errorf("create destination directory: %w", err)
		}
		_ = storage.EnsureNOCOWDir(newVDiskDir)
		if onProgress != nil {
			onProgress("Moving disk image...", 10, 0, int64(rec.QuotaBytes), 0, 0)
		}
		if err := moveQuotaImageWithProgress(ctx, rec.ImagePath, newImgPath, func(done, total, speedBps, etaSec int64) {
			if onProgress != nil {
				pct := 10.0
				if total > 0 {
					pct = 10.0 + (float64(done)*80.0)/float64(total)
				}
				onProgress("Moving disk image...", pct, done, total, speedBps, etaSec)
			}
		}); err != nil {
			if wasMounted {
				_, _ = mountLoopWithFallback(context.Background(), rec.ImagePath, oldMountPoint)
			}
			restartStopped()
			return CMQuotaVolume{}, fmt.Errorf("move quota volume image: %w", err)
		}
	}

	rollbackMovedImage := func() {
		if newImgPath != rec.ImagePath {
			_ = os.MkdirAll(filepath.Dir(rec.ImagePath), 0o750)
			_ = moveQuotaImageWithProgress(context.Background(), newImgPath, rec.ImagePath, nil)
		}
		if newMountPoint != oldMountPoint {
			_ = os.MkdirAll(oldMountPoint, 0o750)
		}
		if wasMounted {
			_, _ = mountLoopWithFallback(context.Background(), rec.ImagePath, oldMountPoint)
		}
		restartStopped()
	}

	if newMountPoint != oldMountPoint {
		if err := os.MkdirAll(newMountPoint, 0o750); err != nil {
			rollbackMovedImage()
			return CMQuotaVolume{}, fmt.Errorf("create new mount point: %w", err)
		}
		_ = os.Remove(oldMountPoint)
	}

	if (wasMounted || newImgPath != rec.ImagePath || newMountPoint != oldMountPoint) && !rec.UserUnmounted {
		if onProgress != nil {
			onProgress("Mounting disk at target location...", 95, int64(rec.QuotaBytes), int64(rec.QuotaBytes), 0, 0)
		}
		if out, err := mountLoopWithFallback(ctx, newImgPath, newMountPoint); err != nil {
			rollbackMovedImage()
			return CMQuotaVolume{}, fmt.Errorf("mount moved quota volume failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	// Update compose.yaml / meta.json references if the mount point changed, then restart/redeploy containers.
	if newMountPoint != oldMountPoint && len(affectedProjects) > 0 {
		for _, ap := range affectedProjects {
			if raw, rerr := os.ReadFile(ap.ComposeFile); rerr == nil {
				updated := strings.ReplaceAll(string(raw), oldMountPoint, newMountPoint)
				if updated != string(raw) {
					_ = writeFileAtomic(ap.ComposeFile, []byte(updated), 0o644)
				}
			}
			if meta, ok := readCMProjectMetaFile(ap.Path); ok {
				for mi := range meta.Mounts {
					if strings.HasPrefix(filepath.Clean(meta.Mounts[mi].Source), filepath.Clean(oldMountPoint)) {
						meta.Mounts[mi].Source = strings.Replace(meta.Mounts[mi].Source, oldMountPoint, newMountPoint, 1)
					}
				}
				if mraw, merr := json.MarshalIndent(meta, "", "  "); merr == nil {
					_ = writeFileAtomic(filepath.Join(ap.Path, "meta.json"), append(mraw, '\n'), 0o644)
				}
			}
			if m.engine != nil && len(stoppedContainerIDs) > 0 {
				_ = m.engine.ComposeUp(ctx, composeProjectName(ap.Name), ap.ComposeFile, nil)
			}
		}
	} else {
		restartStopped()
	}

	rec.ProjectName = newProj
	rec.ProjectID = ""
	m.cmMu.RLock()
	for _, p := range m.cmProjects {
		if strings.EqualFold(p.Name, newProj) {
			rec.ProjectID = p.ID
			break
		}
	}
	m.cmMu.RUnlock()
	if sid := strings.TrimSpace(req.StorageID); sid != "" {
		rec.StorageID = sid
		rec.StorageName = newVolName
	}
	rec.VolumeID = newVolID
	rec.VolumeName = newVolName
	rec.ImagePath = newImgPath
	rec.MountPoint = newMountPoint
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	refreshQuotaVolumeStats(&rec)

	m.cmMu.Lock()
	m.cmVDisks[rec.ID] = &rec
	m.cmMu.Unlock()
	m.saveCMVDisksToVault()
	m.InvalidateCMCaches()
	m.appendCMLogScoped("INFO", actor, newProj, "", "Moved quota volume %s to project %s (%s)", rec.Name, newProj, rec.ImagePath)
	return rec, nil
}

func moveQuotaImageWithProgress(ctx context.Context, src, dst string, onProgress func(done, total, speedBps, etaSec int64)) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	total := fi.Size()

	if err := os.Rename(src, dst); err == nil {
		if onProgress != nil {
			onProgress(total, total, 0, 0)
		}
		return nil
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst+"."+randomCMID("tmp")+".puqtmp", os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	tmpDst := out.Name()

	cleanupTmp := func() {
		_ = out.Close()
		_ = os.Remove(tmpDst)
	}

	buf := make([]byte, 4*1024*1024)
	var done int64
	started := time.Now()
	lastEmit := started
	wroteSparseHole := false

	for {
		if err := ctx.Err(); err != nil {
			cleanupTmp()
			return err
		}
		n, rErr := in.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if isAllZero(chunk) {
				if _, sErr := out.Seek(int64(n), io.SeekCurrent); sErr != nil {
					cleanupTmp()
					return sErr
				}
				wroteSparseHole = true
			} else {
				if _, wErr := out.Write(chunk); wErr != nil {
					cleanupTmp()
					return wErr
				}
				wroteSparseHole = false
			}
			done += int64(n)
			now := time.Now()
			if onProgress != nil && now.Sub(lastEmit) >= 250*time.Millisecond {
				elapsed := now.Sub(started).Seconds()
				var speed, eta int64
				if elapsed > 0.05 {
					speed = int64(float64(done) / elapsed)
					if speed > 0 && total > done {
						eta = (total - done) / speed
					}
				}
				onProgress(done, total, speed, eta)
				lastEmit = now
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			cleanupTmp()
			return rErr
		}
	}

	if wroteSparseHole || total > 0 {
		if err := out.Truncate(total); err != nil {
			cleanupTmp()
			return err
		}
	}
	if err := out.Sync(); err != nil {
		cleanupTmp()
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	if err := os.Rename(tmpDst, dst); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	if onProgress != nil {
		elapsed := time.Since(started).Seconds()
		var speed int64
		if elapsed > 0.01 {
			speed = int64(float64(total) / elapsed)
		}
		onProgress(total, total, speed, 0)
	}
	return os.Remove(src)
}

func isAllZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// detectDiskImageFS inspects a .img/.raw file superblock (ext4 or btrfs) without mounting it.
func detectDiskImageFS(imgPath string) (fsType, label string, sizeBytes, allocBytes uint64, provisioning string, err error) {
	fi, err := os.Stat(imgPath)
	if err != nil {
		return "", "", 0, 0, "", err
	}
	if fi.IsDir() {
		return "", "", 0, 0, "", errors.New("selected path is a directory, not a disk image file")
	}
	if fi.Size() < 16*1024*1024 {
		return "", "", 0, 0, "", errors.New("disk image is smaller than 16 MiB")
	}
	sizeBytes = uint64(fi.Size())
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys != nil {
		allocBytes = uint64(sys.Blocks) * 512
	}
	if allocBytes+4*1024*1024 < sizeBytes {
		provisioning = "thin"
	} else {
		provisioning = "thick"
	}

	f, err := os.Open(imgPath)
	if err != nil {
		return "", "", 0, 0, "", err
	}
	defer func() { _ = f.Close() }()

	// Check Btrfs superblock magic "_BHRfS_M" at 0x10040 (65600)
	var btrfsMagic [8]byte
	if _, rErr := f.ReadAt(btrfsMagic[:], 0x10040); rErr == nil && string(btrfsMagic[:]) == "_BHRfS_M" {
		var lbl [256]byte
		if _, lErr := f.ReadAt(lbl[:], 0x1012B); lErr == nil {
			label = trimCString(lbl[:])
		}
		return "btrfs", label, sizeBytes, allocBytes, provisioning, nil
	}

	// Check ext4/ext2/ext3 superblock magic 0xEF53 at 1024 + 0x38 (1080)
	var extMagic [2]byte
	if _, rErr := f.ReadAt(extMagic[:], 1024+0x38); rErr == nil && binary.LittleEndian.Uint16(extMagic[:]) == 0xEF53 {
		var lbl [16]byte
		if _, lErr := f.ReadAt(lbl[:], 1024+0x78); lErr == nil {
			label = trimCString(lbl[:])
		}
		return "ext4", label, sizeBytes, allocBytes, provisioning, nil
	}

	// Fallback to blkid if present
	if out, bErr := exec.Command("blkid", "-o", "export", imgPath).CombinedOutput(); bErr == nil {
		var detectedType, detectedLabel string
		for _, line := range strings.Split(string(out), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				switch k {
				case "TYPE":
					detectedType = strings.ToLower(v)
				case "LABEL":
					detectedLabel = v
				}
			}
		}
		if detectedType == "btrfs" || detectedType == "ext4" {
			return detectedType, detectedLabel, sizeBytes, allocBytes, provisioning, nil
		}
	}

	return "", "", 0, 0, "", errors.New("unsupported or unformatted disk image (expected ext4 or btrfs filesystem)")
}

func trimCString(b []byte) string {
	if idx := strings.IndexByte(string(b), 0); idx >= 0 {
		return strings.TrimSpace(string(b[:idx]))
	}
	return strings.TrimSpace(string(b))
}

// MountAllQuotaVolumes mounts all persisted virtual disks on Stage 2 startup before containers start.
func (m *Manager) MountAllQuotaVolumes(ctx context.Context) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	list := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		list = append(list, *v)
	}
	m.cmMu.RUnlock()

	for _, v := range list {
		if v.UserUnmounted {
			continue
		}
		if isMountPointActive(v.MountPoint) {
			continue
		}
		if _, err := os.Stat(v.ImagePath); err != nil {
			continue
		}
		_ = os.MkdirAll(v.MountPoint, 0o755)
		_, _ = exec.CommandContext(ctx, "mount", "-o", "loop,discard", v.ImagePath, v.MountPoint).CombinedOutput()
	}
}

// ReconcileQuotaVolumes ensures non-user-unmounted quota disks are mounted when their backing storage becomes available.
func (m *Manager) ReconcileQuotaVolumes(ctx context.Context) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	list := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		list = append(list, *v)
	}
	m.cmMu.RUnlock()

	var newlyMounted []CMQuotaVolume
	for _, v := range list {
		if v.UserUnmounted || isMountPointActive(v.MountPoint) {
			continue
		}
		if _, err := os.Stat(v.ImagePath); err != nil {
			continue
		}
		_ = os.MkdirAll(v.MountPoint, 0o755)
		if _, err := mountLoopWithFallback(ctx, v.ImagePath, v.MountPoint); err == nil {
			newlyMounted = append(newlyMounted, v)
		}
	}

	if len(newlyMounted) > 0 && m.engine != nil {
		for _, v := range newlyMounted {
			for _, cid := range m.findContainersUsingPath(ctx, v.MountPoint) {
				_ = m.engine.RestartContainer(ctx, cid, 10)
			}
		}
	}
}

// UnmountAllQuotaVolumes unmounts all virtual disks cleanly during engine quiesce.
func (m *Manager) UnmountAllQuotaVolumes(ctx context.Context) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	list := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		list = append(list, *v)
	}
	m.cmMu.RUnlock()

	for _, v := range list {
		if isMountPointActive(v.MountPoint) {
			_, _ = exec.CommandContext(ctx, "umount", v.MountPoint).CombinedOutput()
		}
	}
}

func (m *Manager) hasPendingVDiskOpForPath(mountPath string) bool {
	if m == nil {
		return false
	}
	cleanTarget := filepath.Clean(strings.TrimSpace(mountPath))
	if cleanTarget == "" {
		return false
	}
	m.cmOpsMu.RLock()
	defer m.cmOpsMu.RUnlock()
	for _, st := range m.cmOps {
		op := st.snapshot()
		if op.Status != "queued" && op.Status != "running" {
			continue
		}
		if op.Kind != "vdisk_create" && op.Kind != "vdisk_move" && op.Kind != "vdisk_import" {
			continue
		}
		proj := sanitizeCMName(op.ProjectName)
		if proj == "" {
			proj = "shared"
		}
		disk := sanitizeCMName(op.Target)
		if disk != "" {
			expectedMP := filepath.Join(defaultVDiskMountDir, proj, disk)
			if cleanTarget == expectedMP || strings.HasPrefix(cleanTarget, expectedMP+"/") {
				return true
			}
		}
	}
	return false
}

// EnsureProjectQuotaVolumesMounted ensures every quota volume referenced by a project is mounted before Compose starts.
func (m *Manager) EnsureProjectQuotaVolumesMounted(ctx context.Context, proj CMProject) error {
	m.ensureCMLoaded()
	rawYAML, err := os.ReadFile(proj.ComposeFile)
	if err != nil {
		return nil
	}
	envRaw, _ := os.ReadFile(proj.EnvFile)
	visual, _ := m.ParseComposeToVisual(ctx, proj.Name, string(rawYAML), string(envRaw))

	var refPaths []string
	seen := make(map[string]bool)
	addPath := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean != "" && !seen[clean] {
			seen[clean] = true
			refPaths = append(refPaths, clean)
		}
	}
	for _, svc := range visual.Services {
		for _, vol := range svc.Volumes {
			if strings.HasPrefix(filepath.Clean(vol.Source), defaultVDiskMountDir) {
				addPath(vol.Source)
			}
		}
	}

	m.cmMu.RLock()
	disks := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, d := range m.cmVDisks {
		disks = append(disks, *d)
	}
	m.cmMu.RUnlock()

	// Also catch raw YAML references to registered quota volume mount points
	yamlStr := string(rawYAML)
	for _, d := range disks {
		if d.MountPoint != "" && strings.Contains(yamlStr, d.MountPoint) {
			addPath(d.MountPoint)
		}
	}

	for _, p := range refPaths {
		findMatched := func() *CMQuotaVolume {
			m.cmMu.RLock()
			defer m.cmMu.RUnlock()
			for _, d := range m.cmVDisks {
				mp := filepath.Clean(d.MountPoint)
				if p == mp || strings.HasPrefix(p, mp+"/") {
					cp := *d
					return &cp
				}
			}
			return nil
		}
		matched := findMatched()
		if matched == nil && m.hasPendingVDiskOpForPath(p) {
			ticker := time.NewTicker(300 * time.Millisecond)
			for matched == nil && m.hasPendingVDiskOpForPath(p) {
				select {
				case <-ctx.Done():
					ticker.Stop()
					return ctx.Err()
				case <-ticker.C:
					matched = findMatched()
				}
			}
			ticker.Stop()
		}
		if matched == nil {
			return fmt.Errorf("quota volume path %s is not registered; import or create the quota volume before starting", p)
		}
		if _, merr := m.MountQuotaVolume(ctx, matched.ID, "auto"); merr != nil {
			return fmt.Errorf("cannot mount required quota volume %s (%s): %w", matched.Name, matched.MountPoint, merr)
		}
		if proj.AutoCreateDirs && strings.HasPrefix(p, filepath.Clean(matched.MountPoint)+"/") {
			_ = os.MkdirAll(p, 0o755)
		}
	}
	return nil
}

// EnsureContainerQuotaVolumesMounted ensures quota volumes mounted by a container are mounted before starting it.
func (m *Manager) EnsureContainerQuotaVolumesMounted(ctx context.Context, cid string) error {
	if m.engine == nil {
		return nil
	}
	ins, err := m.engine.InspectContainer(ctx, cid)
	if err != nil {
		return nil
	}
	m.ensureCMLoaded()
	m.cmMu.RLock()
	disks := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, d := range m.cmVDisks {
		disks = append(disks, *d)
	}
	m.cmMu.RUnlock()

	for _, mnt := range ins.Mounts {
		src := filepath.Clean(mnt.Source)
		if !strings.HasPrefix(src, defaultVDiskMountDir) {
			continue
		}
		var matched *CMQuotaVolume
		for i := range disks {
			mp := filepath.Clean(disks[i].MountPoint)
			if src == mp || strings.HasPrefix(src, mp+"/") {
				matched = &disks[i]
				break
			}
		}
		if matched == nil {
			return fmt.Errorf("quota volume path %s is not registered; cannot start container", src)
		}
		if _, merr := m.MountQuotaVolume(ctx, matched.ID, "auto"); merr != nil {
			return fmt.Errorf("cannot mount required quota volume %s: %w", matched.Name, merr)
		}
	}
	return nil
}

func (m *Manager) findContainersUsingPath(ctx context.Context, targetPrefix string) []string {
	if m.engine == nil {
		return nil
	}
	rows, err := m.engine.ListContainers(ctx, false, "")
	if err != nil {
		return nil
	}
	var ids []string
	cleanPrefix := filepath.Clean(targetPrefix)
	for _, r := range rows {
		if !strings.EqualFold(r.State, "running") {
			continue
		}
		ins, err := m.engine.InspectContainer(ctx, r.ID)
		if err != nil {
			continue
		}
		for _, mnt := range ins.Mounts {
			src := filepath.Clean(mnt.Source)
			if src == cleanPrefix || strings.HasPrefix(src, cleanPrefix+"/") {
				ids = append(ids, r.ID)
				break
			}
		}
	}
	return ids
}

func (m *Manager) findRunningContainerNamesUsingPath(ctx context.Context, targetPrefix string) []string {
	if m.engine == nil {
		return nil
	}
	rows, err := m.engine.ListContainers(ctx, false, "")
	if err != nil {
		return nil
	}
	var names []string
	cleanPrefix := filepath.Clean(targetPrefix)
	for _, r := range rows {
		if !strings.EqualFold(r.State, "running") {
			continue
		}
		ins, err := m.engine.InspectContainer(ctx, r.ID)
		if err != nil {
			continue
		}
		for _, mnt := range ins.Mounts {
			src := filepath.Clean(mnt.Source)
			if src == cleanPrefix || strings.HasPrefix(src, cleanPrefix+"/") {
				cname := strings.TrimPrefix(ins.Name, "/")
				if cname == "" && len(r.Names) > 0 {
					cname = strings.TrimPrefix(r.Names[0], "/")
				}
				if cname == "" {
					cname = r.ID[:min(12, len(r.ID))]
				}
				names = append(names, cname)
				break
			}
		}
	}
	return names
}

func refreshQuotaVolumeStats(v *CMQuotaVolume) {
	refreshQuotaVolumeStatsWithVolumes(v, nil)
}

func refreshQuotaVolumeStatsWithVolumes(v *CMQuotaVolume, mountedPrefixes []string) {
	v.Mounted = isMountPointActive(v.MountPoint)
	v.LoopDevice = ""
	if v.Mounted {
		if ldev, err := findLoopDeviceForMount(v.MountPoint); err == nil {
			v.LoopDevice = ldev
		}
	}

	fi, statErr := os.Stat(v.ImagePath)
	v.ImageExists = statErr == nil && !fi.IsDir()
	if v.Mounted && v.LoopDevice != "" {
		bfPath := filepath.Join("/sys/block", filepath.Base(v.LoopDevice), "loop/backing_file")
		if raw, bErr := os.ReadFile(bfPath); bErr == nil {
			if strings.HasSuffix(strings.TrimSpace(string(raw)), "(deleted)") {
				v.ImageExists = false
			}
		}
	}

	parentMounted := true
	if len(mountedPrefixes) > 0 && !v.ImageExists {
		parentMounted = false
		cleanImg := filepath.Clean(v.ImagePath)
		for _, pfx := range mountedPrefixes {
			if strings.HasPrefix(cleanImg, pfx+"/") {
				parentMounted = true
				break
			}
		}
	}

	parentVolID := v.VolumeID
	if parentVolID == "" {
		parentVolID = storage.ExtractManagedVolumeID(v.ImagePath)
	}
	var parentState storage.VolumeMountState
	hasParentManagedVol := parentVolID != ""
	if hasParentManagedVol {
		parentState = storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", parentVolID))
	}

	switch {
	case hasParentManagedVol && !parentState.Mounted:
		v.Status = "crashed"
		v.StorageBroken = true
		v.StatusMessage = "Backing storage pool/volume is crashed or unmounted"
	case hasParentManagedVol && parentState.ReadOnly:
		v.Status = "read_only"
		v.ReadOnly = true
		v.StorageBroken = true
		v.StatusMessage = "Backing storage volume is mounted read-only (I/O error)"
	case v.Mounted && storage.IsMountReadOnly(v.MountPoint):
		v.Status = "read_only"
		v.ReadOnly = true
		v.StorageBroken = true
		v.StatusMessage = "Quota volume is mounted read-only (I/O error)"
	case !parentMounted && !v.Mounted:
		v.Status = "volume_locked"
		v.StatusMessage = "Parent storage volume is locked or unmounted"
	case v.Mounted && !v.ImageExists:
		v.Status = "orphaned_mount"
		v.StatusMessage = "Backing .img file was deleted while mounted"
	case !v.Mounted && !v.ImageExists:
		v.Status = "missing"
		v.StatusMessage = "Disk image file is missing from folder"
	case v.Mounted:
		v.Status = "mounted"
		v.StatusMessage = ""
	default:
		v.Status = "unmounted"
		v.StatusMessage = ""
	}

	if v.Mounted {
		var st syscall.Statfs_t
		if err := syscall.Statfs(v.MountPoint, &st); err == nil && st.Bsize > 0 {
			total := st.Blocks * uint64(st.Bsize)
			avail := st.Bavail * uint64(st.Bsize)
			if total > avail {
				v.UsedBytes = total - avail
			}
			if total > 0 {
				v.QuotaBytes = total
			}
		}
	}
	if v.ImageExists {
		if !v.Mounted && fi.Size() > 0 {
			v.QuotaBytes = uint64(fi.Size())
		}
		if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys != nil {
			v.ActualPoolBytes = uint64(sys.Blocks) * 512
		}
	} else {
		v.ActualPoolBytes = 0
	}
}

func isMountPointActive(mountPoint string) bool {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	clean := filepath.Clean(mountPoint)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && filepath.Clean(fields[1]) == clean {
			return true
		}
	}
	return false
}

func findLoopDeviceForMount(mountPoint string) (string, error) {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(mountPoint)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && filepath.Clean(fields[1]) == clean {
			if strings.HasPrefix(fields[0], "/dev/loop") {
				return fields[0], nil
			}
		}
	}
	return "", fmt.Errorf("no active loop device found for %s", mountPoint)
}

func (m *Manager) saveCMVDisksToVault() {
	if m.systemClient == nil {
		return
	}
	m.cmMu.RLock()
	list := make([]CMQuotaVolume, 0, len(m.cmVDisks))
	for _, v := range m.cmVDisks {
		list = append(list, *v)
	}
	m.cmMu.RUnlock()
	raw, _ := json.MarshalIndent(list, "", "  ")
	_ = m.systemClient.WriteVaultFile(cmVDisksVaultFile, append(raw, '\n'))
}

func randomCMID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
