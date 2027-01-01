// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
)

// VMBackupRecord describes a local .vma* backup file stored on a datastore or NAS folder.
type VMBackupRecord struct {
	ID          string `json:"id"`
	NodeID      string `json:"node_id,omitempty"`
	NodeName    string `json:"node_name,omitempty"`
	VMUUID      string `json:"vm_uuid,omitempty"`
	VMID        int    `json:"vmid,omitempty"`
	VMName      string `json:"vm_name"`
	VMExists    bool   `json:"vm_exists"`
	StorageID   string `json:"storage_id,omitempty"`
	StorageName string `json:"storage_name,omitempty"`
	StorageType string `json:"storage_type,omitempty"`
	FileName    string `json:"file_name"`
	FilePath    string `json:"file_path"`
	Format      string `json:"format,omitempty"` // "vma.zst" | "vma.gz" | "vma"
	SizeBytes   uint64 `json:"size_bytes"`
	Mode        string `json:"mode"` // "snapshot" | "suspend" | "stop"
	Protected   bool   `json:"protected"`
	Notes       string `json:"notes,omitempty"`
	CreatedAt   string `json:"created_at"`
}

type backupMetaSidecar struct {
	VMUUID    string `json:"vm_uuid"`
	VMName    string `json:"vm_name"`
	Mode      string `json:"mode,omitempty"`
	Format    string `json:"format,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

func formatBackupFileName(vmName, vmUUID, ts, ext string) string {
	slug := sanitizeVMNameSlug(vmName)
	if slug == "" {
		slug = "vm"
	}
	return fmt.Sprintf("puqdump-qemu-%s-%s-%s.%s", slug, shortVMUUID(vmUUID), ts, ext)
}

// CreateVMBackup creates a Proxmox-compatible .vma.zst backup of vmUUID into targetDir (or datastore backups/).
func (m *Manager) CreateVMBackup(ctx context.Context, vmUUID, targetDir, mode string, maxKeep int, actor string) (VMBackupRecord, error) {
	return m.CreateVMBackupWithOptions(ctx, vmUUID, "", targetDir, mode, "zstd", "", false, maxKeep, 0, actor)
}

// StartVMBackupOperation launches a background VM backup tracked in the unified VMOperation queue.
func (m *Manager) StartVMBackupOperation(vmUUID, storageID, targetDir, mode, compress, notes string, protected bool, maxKeep int, actor string) (*VMOperation, error) {
	m.mu.RLock()
	cfg, ok := m.vms[vmUUID]
	vmName := ""
	var lockErr error
	if ok && cfg != nil {
		vmName = cfg.Name
		lockErr = m.checkVMEditAllowedLocked(cfg)
	}
	if ok && strings.TrimSpace(storageID) == "" && cfg != nil {
		if ds := m.datastores[cfg.StorageID]; ds != nil && datastoreAllowsContent(ds, "backup") {
			storageID = ds.ID
		} else {
			for _, ds := range m.datastores {
				if ds.Enabled && (ds.Path != "" || ds.Type == "pbs") && datastoreAllowsContent(ds, "backup") {
					storageID = ds.ID
					break
				}
			}
		}
	}
	var targetDS *VMDatastore
	if storageID != "" {
		targetDS = m.datastores[storageID]
	}
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if lockErr != nil {
		return nil, lockErr
	}
	if compress == "" {
		compress = "zstd"
	}
	ext := "vma.zst"
	switch strings.ToLower(compress) {
	case "gzip", "gz":
		ext = "vma.gz"
	case "none", "raw":
		ext = "vma"
	}
	nowUTC := time.Now().UTC()
	plannedFileName := formatBackupFileName(vmName, vmUUID, nowUTC.Format("2006_01_02-15_04_05"), ext)
	if targetDS != nil && targetDS.Type == "pbs" {
		plannedFileName = fmt.Sprintf("vm/%s-%d", pbsBackupIDForVM(vmUUID), nowUTC.Unix())
	}

	return m.enqueueTrackedOperation("vm_backup", fmt.Sprintf("Backup %q", vmName), "backup", storageID, "backup", plannedFileName, storageID, vmUUID, vmName, actor, true, false, func(opID string, bgCtx context.Context) (string, error) {
		m.updateOperation(opID, "Preparing backup", 5, 0, 0, 0, 0, "Starting backup task...")
		rec, err := m.createVMBackupInternal(bgCtx, vmUUID, storageID, targetDir, mode, compress, notes, protected, maxKeep, 0, actor, plannedFileName, func(phase string, pct float64) {
			m.updateOperation(opID, phase, pct, -1, -1, -1, -1, "")
		})
		if err != nil {
			return "", err
		}
		m.updateOperation(opID, "Completed", 100, int64(rec.SizeBytes), int64(rec.SizeBytes), 0, 0, fmt.Sprintf("Archive: %s (%d bytes)", rec.FileName, rec.SizeBytes))
		return fmt.Sprintf("Backup %s created", rec.FileName), nil
	})
}

// CreateVMBackupWithOptions creates a VMA backup with compression, protection lock, notes, and storage selection.
func (m *Manager) CreateVMBackupWithOptions(ctx context.Context, vmUUID, storageID, targetDir, mode, compress, notes string, protected bool, maxKeep, zstdThreads int, actor string) (VMBackupRecord, error) {
	return m.createVMBackupInternal(ctx, vmUUID, storageID, targetDir, mode, compress, notes, protected, maxKeep, zstdThreads, actor, "", nil)
}

func (m *Manager) createVMBackupInternal(ctx context.Context, vmUUID, storageID, targetDir, mode, compress, notes string, protected bool, maxKeep, zstdThreads int, actor, forcedFileName string, onProgress func(phase string, pct float64)) (VMBackupRecord, error) {
	if mode == "" {
		mode = "snapshot"
	}
	if compress == "" {
		compress = "zstd"
	}
	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return VMBackupRecord{}, fmt.Errorf("VM %s not found", vmUUID)
	}
	if cfg.Lock != "" {
		m.mu.Unlock()
		return VMBackupRecord{}, fmt.Errorf("VM %q is busy (%s)", cfg.Name, cfg.Lock)
	}
	cfg.Lock = "backup"
	cfgCopy := cloneVMConfig(cfg)
	if strings.TrimSpace(notes) == "" {
		notes = cfgCopy.Name
	}
	vmDir, _ := m.resolveVMDirLocked(cfg)

	var targetDS *VMDatastore
	if strings.TrimSpace(storageID) != "" {
		targetDS = m.datastores[storageID]
		if targetDS == nil {
			cfg.Lock = ""
			m.mu.Unlock()
			return VMBackupRecord{}, fmt.Errorf("datastore %q not found", storageID)
		}
		if !datastoreAllowsContent(targetDS, "backup") {
			cfg.Lock = ""
			m.mu.Unlock()
			return VMBackupRecord{}, fmt.Errorf("datastore %q is not configured to store backups", storageID)
		}
	}
	if strings.TrimSpace(targetDir) == "" {
		if targetDS == nil {
			if ds := m.datastores[cfg.StorageID]; ds != nil && datastoreAllowsContent(ds, "backup") {
				targetDS = ds
			} else {
				for _, ds := range m.datastores {
					if ds.Enabled && ds.Path != "" && datastoreAllowsContent(ds, "backup") {
						targetDS = ds
						break
					}
				}
			}
		}
		if targetDS != nil && targetDS.Path != "" {
			targetDir = filepath.Join(targetDS.Path, "backups")
		}
	}
	var dsMeta VMDatastore
	if targetDS != nil {
		dsMeta = *targetDS
	}
	diskPaths := make(map[string]string, len(cfg.Hardware.Disks))
	for _, d := range cfg.Hardware.Disks {
		if dp, derr := m.resolveDiskHostPathLocked(cfg, d); derr == nil {
			diskPaths[d.ID] = dp
		}
	}
	m.mu.Unlock()
	m.syncRuntimeFirmwareState(vmUUID)

	defer func() {
		m.mu.Lock()
		if cur := m.vms[vmUUID]; cur != nil && cur.Lock == "backup" {
			cur.Lock = ""
		}
		m.mu.Unlock()
	}()

	if dsMeta.Type == "pbs" {
		return m.createVMPBSBackupInternal(ctx, cfgCopy, vmDir, diskPaths, dsMeta, mode, notes, protected, actor, forcedFileName, onProgress)
	}

	cleanDir, err := ValidateVMFolderPath(targetDir)
	if err != nil {
		return VMBackupRecord{}, err
	}
	if err := os.MkdirAll(cleanDir, 0o750); err != nil {
		return VMBackupRecord{}, err
	}

	var estimatedBytes uint64
	for _, d := range cfgCopy.Hardware.Disks {
		if !d.Backup {
			continue
		}
		if p := diskPaths[d.ID]; p != "" {
			if st, serr := os.Stat(p); serr == nil && st.Size() > 0 {
				estimatedBytes += uint64(st.Size())
			}
		}
	}
	if err := checkPathFreeSpace(cleanDir, estimatedBytes); err != nil {
		return VMBackupRecord{}, err
	}

	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()

	// Never stage inside vmDir (which may be on Volume 1) or /tmp (OverlayFS).
	// Prefer source datastore @puq-temp for zero-space Btrfs CoW reflinks, or target backup datastore.
	stageDir, stageCleanup, err := m.prepareBackupStageDir(cleanDir, vmDir, dsMeta.Path)
	if err != nil {
		return VMBackupRecord{}, err
	}
	defer stageCleanup()

	rawScratchDir := filepath.Join(cleanDir, ".puq-bkp-raw-"+newShortID("r"))
	if err := os.MkdirAll(rawScratchDir, 0o750); err != nil {
		return VMBackupRecord{}, err
	}
	defer func() { _ = os.RemoveAll(rawScratchDir) }()

	if onProgress != nil {
		onProgress("Staging VM disks", 15)
	}
	// Stage disk copies safely while paused/frozen so live QEMU disk locks never conflict with qemu-img convert.
	stagedDisks := make(map[string]string, len(diskPaths))
	if rs != nil {
		switch mode {
		case "stop":
			if err := m.shutdownVMInternal(ctx, vmUUID, false, actor); err != nil {
				return VMBackupRecord{}, fmt.Errorf("stop VM before backup: %w", err)
			}
			deadline := time.Now().Add(90 * time.Second)
			for {
				m.runMu.RLock()
				stillRunning := m.running[vmUUID] != nil
				m.runMu.RUnlock()
				if !stillRunning {
					break
				}
				if time.Now().After(deadline) {
					return VMBackupRecord{}, fmt.Errorf("timed out waiting for VM %s to stop before backup", vmUUID)
				}
				select {
				case <-ctx.Done():
					return VMBackupRecord{}, ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
			for id, src := range diskPaths {
				stagedDisks[id] = src
			}
		case "suspend":
			qmpPaused := false
			defer func() {
				if qmpPaused && rs.QMP != nil {
					thawCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					_, _ = rs.QMP.Execute(thawCtx, "cont", nil)
					cancel()
				}
			}()
			if rs.QMP != nil {
				if _, serr := rs.QMP.Execute(ctx, "stop", nil); serr != nil {
					return VMBackupRecord{}, fmt.Errorf("QMP stop for suspend backup: %w", serr)
				}
				qmpPaused = true
			}
			for id, src := range diskPaths {
				stagedDisks[id] = src
			}
		default: // "snapshot": brief QMP stop + CoW reflink (or target-dir stage) + guaranteed QMP cont
			qgaSock := filepath.Join(m.vmRunDir(vmUUID), "qga.sock")
			qgaFrozen := false
			qmpPaused := false
			defer func() {
				thawCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if qmpPaused && rs.QMP != nil {
					_, _ = rs.QMP.Execute(thawCtx, "cont", nil)
				}
				if qgaFrozen {
					_ = QGAFSThaw(thawCtx, qgaSock)
				}
			}()
			if cfgCopy.Options.GuestAgent.Enabled {
				if QGAFSFreeze(ctx, qgaSock) == nil {
					qgaFrozen = true
				}
			}
			if rs.QMP != nil {
				if _, serr := rs.QMP.Execute(ctx, "stop", nil); serr != nil {
					return VMBackupRecord{}, fmt.Errorf("QMP stop for snapshot backup: %w", serr)
				}
				qmpPaused = true
			}
			var cloneErr error
			for id, src := range diskPaths {
				dst := filepath.Join(stageDir, "stage-"+id+"-"+filepath.Base(src))
				if out, cerr := exec.CommandContext(ctx, "cp", "--reflink=always", "-f", src, dst).CombinedOutput(); cerr != nil {
					// Fallback to target backup datastore staging if source does not support CoW reflink.
					if err := checkPathFreeSpace(cleanDir, estimatedBytes); err != nil {
						cloneErr = err
						break
					}
					dst = filepath.Join(rawScratchDir, "stage-"+id+"-"+filepath.Base(src))
					if out2, cerr2 := exec.CommandContext(ctx, "cp", "--reflink=auto", "-f", src, dst).CombinedOutput(); cerr2 != nil {
						cloneErr = fmt.Errorf("stage disk %s: %w (%s; fallback: %s)", id, cerr2, strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
						break
					}
				}
				stagedDisks[id] = dst
			}
			if rs.QMP != nil && qmpPaused {
				contCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_, cerr := rs.QMP.Execute(contCtx, "cont", nil)
				cancel()
				if cerr == nil {
					qmpPaused = false
				}
			}
			if qgaFrozen {
				thawCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				if QGAFSThaw(thawCtx, qgaSock) == nil {
					qgaFrozen = false
				}
				cancel()
			}
			if cloneErr != nil {
				return VMBackupRecord{}, cloneErr
			}
		}
	} else {
		for id, src := range diskPaths {
			stagedDisks[id] = src
		}
	}

	// Convert/stage raw disk streams into rawScratchDir (on target datastore) for VMA packaging
	var devices []VMADeviceInfo
	totalDisks := len(cfgCopy.Hardware.Disks)
	for i, d := range cfgCopy.Hardware.Disks {
		if ctx.Err() != nil {
			return VMBackupRecord{}, ctx.Err()
		}
		if onProgress != nil && totalDisks > 0 {
			onProgress(fmt.Sprintf("Converting disk %s (%d/%d)", d.ID, i+1, totalDisks), 30+float64(i)/float64(totalDisks)*35)
		}
		if !d.Backup {
			continue
		}
		src := stagedDisks[d.ID]
		if src == "" {
			continue
		}
		rawOut := src
		if d.Format != "raw" {
			rawOut = filepath.Join(rawScratchDir, fmt.Sprintf("%s.raw", d.ID))
			var stderrBuf bytes.Buffer
			convCmd := exec.CommandContext(ctx, "qemu-img", "convert", "-f", d.Format, "-O", "raw", src, rawOut)
			convCmd.Stderr = &stderrBuf
			if cerr := convCmd.Run(); cerr != nil {
				return VMBackupRecord{}, fmt.Errorf("convert disk %s for backup: %w (%s)", d.ID, cerr, strings.TrimSpace(stderrBuf.String()))
			}
		}
		st, _ := os.Stat(rawOut)
		sz := uint64(0)
		if st != nil {
			sz = uint64(st.Size())
		}
		devices = append(devices, VMADeviceInfo{
			DevID:   i + 1,
			Name:    "drive-" + d.ID,
			Size:    sz,
			OutPath: rawOut,
		})
	}

	puqJSON, _ := json.MarshalIndent(cfgCopy, "", "  ")
	configs := map[string]string{
		"qemu-server.conf": GenerateProxmoxVMConf(cfgCopy),
		"puqnas-vm.json":   string(puqJSON),
	}

	ts := time.Now().UTC().Format("2006_01_02-15_04_05")
	ext := "vma.zst"
	switch strings.ToLower(compress) {
	case "gzip", "gz":
		ext = "vma.gz"
	case "none", "raw":
		ext = "vma"
	}
	fileName := forcedFileName
	if fileName == "" {
		fileName = formatBackupFileName(cfgCopy.Name, vmUUID, ts, ext)
	}
	outPath := filepath.Join(cleanDir, fileName)
	tmpOutPath := outPath + ".part"
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpOutPath)
		}
	}()
	if onProgress != nil {
		onProgress("Compressing VMA archive", 75)
	}

	switch ext {
	case "vma":
		f, ferr := os.Create(tmpOutPath)
		if ferr != nil {
			return VMBackupRecord{}, ferr
		}
		werr := WriteVMA(f, configs, devices)
		if werr == nil {
			werr = f.Sync()
		}
		_ = f.Close()
		if werr != nil {
			return VMBackupRecord{}, werr
		}
	case "vma.gz":
		var gzStderr bytes.Buffer
		gzCmd := exec.CommandContext(ctx, "gzip", "-c")
		gzCmd.Stderr = &gzStderr
		outF, ferr := os.Create(tmpOutPath)
		if ferr != nil {
			return VMBackupRecord{}, ferr
		}
		gzCmd.Stdout = outF
		stdin, err := gzCmd.StdinPipe()
		if err != nil {
			_ = outF.Close()
			return VMBackupRecord{}, err
		}
		if err := gzCmd.Start(); err != nil {
			_ = outF.Close()
			return VMBackupRecord{}, fmt.Errorf("start gzip: %w", err)
		}
		werr := WriteVMA(stdin, configs, devices)
		_ = stdin.Close()
		waitErr := gzCmd.Wait()
		if waitErr == nil && werr == nil {
			_ = outF.Sync()
		}
		_ = outF.Close()
		if waitErr != nil || werr != nil {
			if werr != nil {
				return VMBackupRecord{}, werr
			}
			return VMBackupRecord{}, fmt.Errorf("gzip compression failed: %w (%s)", waitErr, strings.TrimSpace(gzStderr.String()))
		}
	default:
		threads := "-T0"
		if zstdThreads > 0 {
			threads = fmt.Sprintf("-T%d", zstdThreads)
		}
		var zstdStderr bytes.Buffer
		zstdCmd := exec.CommandContext(ctx, "zstd", threads, "-3", "-o", tmpOutPath, "-")
		zstdCmd.Stderr = &zstdStderr
		stdin, err := zstdCmd.StdinPipe()
		if err != nil {
			return VMBackupRecord{}, err
		}
		if err := zstdCmd.Start(); err != nil {
			return VMBackupRecord{}, fmt.Errorf("start zstd: %w", err)
		}
		werr := WriteVMA(stdin, configs, devices)
		_ = stdin.Close()
		if waitErr := zstdCmd.Wait(); waitErr != nil || werr != nil {
			if werr != nil {
				return VMBackupRecord{}, werr
			}
			return VMBackupRecord{}, fmt.Errorf("zstd compression failed: %w (%s)", waitErr, strings.TrimSpace(zstdStderr.String()))
		}
	}
	if ctx.Err() != nil {
		return VMBackupRecord{}, ctx.Err()
	}
	if err := os.Rename(tmpOutPath, outPath); err != nil {
		return VMBackupRecord{}, err
	}
	renamed = true

	if strings.TrimSpace(notes) != "" {
		if werr := os.WriteFile(outPath+".notes", []byte(strings.TrimSpace(notes)+"\n"), 0o644); werr != nil {
			log.Printf("puqnas-vm: write backup notes failed (%s): %v", outPath+".notes", werr)
		}
	}
	if protected {
		if werr := os.WriteFile(outPath+".protected", []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); werr != nil {
			return VMBackupRecord{}, fmt.Errorf("write backup protection marker: %w", werr)
		}
	}

	st, _ := os.Stat(outPath)
	sz := uint64(0)
	if st != nil {
		sz = uint64(st.Size())
	}

	createdAt := time.Now().UTC().Format(time.RFC3339)
	metaBytes, _ := json.MarshalIndent(backupMetaSidecar{
		VMUUID:    vmUUID,
		VMName:    cfgCopy.Name,
		Mode:      mode,
		Format:    ext,
		CreatedAt: createdAt,
	}, "", "  ")
	if werr := os.WriteFile(outPath+".meta.json", metaBytes, 0o644); werr != nil {
		log.Printf("puqnas-vm: write backup metadata failed (%s): %v", outPath+".meta.json", werr)
	}

	if maxKeep > 0 {
		pruneVMBackupsForVM(cleanDir, vmUUID, cfgCopy.VMID, maxKeep)
	}

	rec := VMBackupRecord{
		ID:          newShortID("bkp"),
		VMUUID:      vmUUID,
		VMID:        cfgCopy.VMID,
		VMName:      cfgCopy.Name,
		StorageID:   dsMeta.ID,
		StorageName: dsMeta.Name,
		StorageType: dsMeta.Type,
		FileName:    fileName,
		FilePath:    outPath,
		Format:      ext,
		SizeBytes:   sz,
		Mode:        mode,
		Protected:   protected,
		Notes:       strings.TrimSpace(notes),
		CreatedAt:   createdAt,
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Created local backup %s (%d bytes).", fileName, sz))
	return rec, nil
}

func isBackupProtectedFile(path string) bool {
	_, err := os.Stat(path + ".protected")
	return err == nil
}

func pruneVMBackupsForVM(dir, vmUUID string, legacyVMID, maxKeep int) {
	PruneVMBackupsRetention(dir, vmUUID, legacyVMID, VMBackupRetention{KeepLast: maxKeep})
}

func backupMatchesVM(fullPath, fileName, vmUUID string, legacyVMID int) bool {
	if vmUUID == "" && legacyVMID <= 0 {
		return true
	}
	if raw, err := os.ReadFile(fullPath + ".meta.json"); err == nil {
		var meta backupMetaSidecar
		if json.Unmarshal(raw, &meta) == nil && meta.VMUUID != "" {
			return strings.EqualFold(meta.VMUUID, vmUUID)
		}
	}
	if vmUUID != "" && strings.Contains(fileName, "-"+shortVMUUID(vmUUID)+"-") {
		return true
	}
	if legacyVMID > 0 {
		prefixPuq := fmt.Sprintf("puqdump-qemu-%d-", legacyVMID)
		prefixVZ := fmt.Sprintf("vzdump-qemu-%d-", legacyVMID)
		if strings.HasPrefix(fileName, prefixPuq) || strings.HasPrefix(fileName, prefixVZ) {
			return true
		}
	}
	return false
}

// PruneVMBackupsRetention prunes backups for vmUUID in dir using GFS retention,
// always skipping protected backups.
func PruneVMBackupsRetention(dir, vmUUID string, legacyVMID int, ret VMBackupRetention) {
	if ret.KeepAll {
		return
	}
	totalKeep := ret.KeepLast + ret.KeepHourly + ret.KeepDaily + ret.KeepWeekly + ret.KeepMonthly + ret.KeepYearly
	if totalKeep <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type cand struct {
		path    string
		modTime time.Time
	}
	var list []cand
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		n := ent.Name()
		if !isVMAArchiveName(n) {
			continue
		}
		fp := filepath.Join(dir, n)
		if !backupMatchesVM(fp, n, vmUUID, legacyVMID) {
			continue
		}
		info, ierr := ent.Info()
		if ierr != nil {
			continue
		}
		list = append(list, cand{path: fp, modTime: info.ModTime().UTC()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].modTime.After(list[j].modTime) })

	keepSet := make(map[string]bool)
	for i := 0; i < len(list) && i < ret.KeepLast; i++ {
		keepSet[list[i].path] = true
	}
	markBuckets := func(limit int, keyFn func(time.Time) string) {
		if limit <= 0 {
			return
		}
		seen := make(map[string]bool)
		kept := 0
		for _, c := range list {
			k := keyFn(c.modTime)
			if !seen[k] {
				seen[k] = true
				keepSet[c.path] = true
				kept++
				if kept >= limit {
					break
				}
			}
		}
	}
	markBuckets(ret.KeepHourly, func(t time.Time) string { return t.Format("2006-01-02-15") })
	markBuckets(ret.KeepDaily, func(t time.Time) string { return t.Format("2006-01-02") })
	markBuckets(ret.KeepWeekly, func(t time.Time) string {
		y, w := t.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, w)
	})
	markBuckets(ret.KeepMonthly, func(t time.Time) string { return t.Format("2006-01") })
	markBuckets(ret.KeepYearly, func(t time.Time) string { return t.Format("2006") })

	for _, c := range list {
		if keepSet[c.path] || isBackupProtectedFile(c.path) {
			continue
		}
		_ = os.Remove(c.path)
		_ = os.Remove(c.path + ".notes")
	}
}

func isVMAArchiveName(name string) bool {
	low := strings.ToLower(name)
	return strings.HasSuffix(low, ".vma") || strings.HasSuffix(low, ".vma.zst") || strings.HasSuffix(low, ".vma.gz")
}

func parseBackupVMID(name string) int {
	for _, p := range []string{"puqdump-qemu-", "vzdump-qemu-"} {
		if strings.HasPrefix(name, p) {
			rest := strings.TrimPrefix(name, p)
			if idx := strings.IndexByte(rest, '-'); idx > 0 {
				if id, err := strconv.Atoi(rest[:idx]); err == nil {
					return id
				}
			}
		}
	}
	return 0
}

func (m *Manager) resolveBackupVMIdentityLocked(fullPath, fileName string) (vmUUID, vmName string, legacyVMID int, exists bool) {
	if raw, err := os.ReadFile(fullPath + ".meta.json"); err == nil {
		var meta backupMetaSidecar
		if json.Unmarshal(raw, &meta) == nil && meta.VMUUID != "" {
			vmUUID = strings.ToLower(strings.TrimSpace(meta.VMUUID))
			vmName = meta.VMName
			if cfg := m.vms[vmUUID]; cfg != nil {
				vmName = cfg.Name
				legacyVMID = cfg.VMID
				exists = true
			}
			return vmUUID, vmName, legacyVMID, exists
		}
	}
	legacyVMID = parseBackupVMID(fileName)
	if legacyVMID > 0 {
		for _, v := range m.vms {
			if v != nil && v.VMID == legacyVMID {
				return v.UUID, v.Name, legacyVMID, true
			}
		}
	}
	for _, v := range m.vms {
		if v != nil && strings.Contains(fileName, "-"+shortVMUUID(v.UUID)+"-") {
			return v.UUID, v.Name, v.VMID, true
		}
	}
	// Fallback: extract slug from puqdump-qemu-<slug>-<8hex>-<timestamp>.vma*
	for _, p := range []string{"puqdump-qemu-", "vzdump-qemu-"} {
		if strings.HasPrefix(fileName, p) {
			rest := strings.TrimPrefix(fileName, p)
			parts := strings.Split(rest, "-")
			if len(parts) >= 4 {
				vmName = strings.Join(parts[:len(parts)-3], "-")
			}
			break
		}
	}
	return "", vmName, legacyVMID, false
}

// ListVMBackups lists .vma* backups in all datastores' backups/ directories (or an optional custom dir).
func (m *Manager) ListVMBackups(customDir string) []VMBackupRecord {
	if strings.TrimSpace(customDir) != "" {
		c, err := ValidateVMFolderPath(customDir)
		if err != nil {
			return []VMBackupRecord{}
		}
		return m.scanBackupDir(c, VMDatastore{}, "")
	}
	return m.ListVMBackupsForStore(context.Background(), "", "")
}

// ListVMBackupsForStore lists backups in one datastore (or all backup-capable datastores when storageID is empty).
func (m *Manager) ListVMBackupsForStore(ctx context.Context, storageID, vmUUIDFilter string) []VMBackupRecord {
	vmUUIDFilter = strings.ToLower(strings.TrimSpace(vmUUIDFilter))
	m.mu.RLock()
	var targets []VMDatastore
	for _, ds := range m.datastores {
		if ds == nil {
			continue
		}
		if ds.Type != "pbs" && ds.Path == "" {
			continue
		}
		if storageID != "" && ds.ID != storageID {
			continue
		}
		if storageID == "" && !ds.Enabled {
			continue
		}
		targets = append(targets, *ds)
	}
	m.mu.RUnlock()

	var out []VMBackupRecord
	for _, ds := range targets {
		if ds.Type == "pbs" {
			out = append(out, m.listPBSBackupsForDatastore(ctx, ds, vmUUIDFilter)...)
			continue
		}
		out = append(out, m.scanBackupDir(filepath.Join(ds.Path, "backups"), ds, vmUUIDFilter)...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		if out[i].FileName != out[j].FileName {
			return out[i].FileName < out[j].FileName
		}
		return out[i].FilePath < out[j].FilePath
	})
	if out == nil {
		return []VMBackupRecord{}
	}
	return out
}

func (m *Manager) matchPBSVMByBackupIDLocked(backupID string) *VMConfig {
	key := strings.ToLower(strings.TrimSpace(backupID))
	if key == "" {
		return nil
	}
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		if strings.EqualFold(v.UUID, key) ||
			strings.EqualFold("puq-"+shortVMUUID(v.UUID), key) ||
			strings.EqualFold(shortVMUUID(v.UUID), key) {
			return v
		}
	}
	return nil
}

func (m *Manager) mapPBSSnapshotsToRecords(ds VMDatastore, snaps []providers.PBSSnapshot, vmUUIDFilter string) []VMBackupRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []VMBackupRecord
	for _, s := range snaps {
		ts := time.Unix(s.BackupTime, 0).UTC().Format(time.RFC3339)
		matched := m.matchPBSVMByBackupIDLocked(s.BackupID)
		vmUUID := ""
		vmName := s.BackupID
		vmExists := false
		if matched != nil {
			vmUUID = matched.UUID
			vmName = matched.Name
			vmExists = true
		}
		if vmUUIDFilter != "" {
			if !strings.EqualFold(vmUUID, vmUUIDFilter) &&
				!strings.EqualFold(s.BackupID, vmUUIDFilter) &&
				!strings.EqualFold(s.BackupID, "puq-"+shortVMUUID(vmUUIDFilter)) &&
				!strings.EqualFold(s.BackupID, shortVMUUID(vmUUIDFilter)) {
				continue
			}
		}
		fileName := fmt.Sprintf("%s/%s-%d", s.BackupType, s.BackupID, s.BackupTime)
		if s.Size == 0 && m.hasActivePBSBackupForSnap(ds.ID, vmUUID, fileName) {
			continue
		}
		out = append(out, VMBackupRecord{
			ID:          fmt.Sprintf("pbs-%s-%s-%d", ds.ID, s.BackupID, s.BackupTime),
			NodeID:      m.nodeID,
			NodeName:    m.nodeID,
			VMUUID:      vmUUID,
			VMName:      vmName,
			VMExists:    vmExists,
			StorageID:   ds.ID,
			StorageName: ds.Name,
			StorageType: "pbs",
			FileName:    fileName,
			FilePath:    fmt.Sprintf("pbs://%s/%s/%s/%d", ds.ID, s.BackupType, s.BackupID, s.BackupTime),
			SizeBytes:   s.Size,
			Format:      "pbs",
			Protected:   s.Protected,
			Notes:       s.Comment,
			CreatedAt:   ts,
		})
	}
	return out
}

func (m *Manager) hasActivePBSBackupForSnap(dsID, vmUUID, fileName string) bool {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	for _, op := range m.operations {
		if op == nil || (op.Status != "queued" && op.Status != "running") {
			continue
		}
		if op.Kind != "vm_backup" {
			continue
		}
		targetDS := op.TargetStorageID
		if targetDS == "" {
			targetDS = op.StorageID
		}
		if targetDS != dsID {
			continue
		}
		if (fileName != "" && op.TargetID == fileName) || (vmUUID != "" && op.VMUUID == vmUUID) {
			return true
		}
	}
	return false
}

func (m *Manager) listPBSBackupsForDatastore(ctx context.Context, ds VMDatastore, vmUUIDFilter string) []VMBackupRecord {
	prov := providers.PBSProvider{ResolveBinary: m.pbsClientBinaryPath}
	m.mu.RLock()
	secret := m.secrets.PBSSecrets[ds.ID]
	m.mu.RUnlock()

	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snaps, err := prov.ListSnapshots(cctx, toRemotePBSConfig(ds), secret)
	if err != nil {
		return nil
	}
	return m.mapPBSSnapshotsToRecords(ds, snaps, vmUUIDFilter)
}

func (m *Manager) scanBackupDir(dir string, ds VMDatastore, vmUUIDFilter string) []VMBackupRecord {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type rawBackupEntry struct {
		name      string
		fullPath  string
		sizeBytes uint64
		modTime   string
		notes     string
		protected bool
		meta      *backupMetaSidecar
	}
	var rawEntries []rawBackupEntry
	for _, ent := range entries {
		if ent.IsDir() || !isVMAArchiveName(ent.Name()) {
			continue
		}
		info, ierr := ent.Info()
		if ierr != nil {
			continue
		}
		fullPath := filepath.Join(dir, ent.Name())
		notesBytes, _ := os.ReadFile(fullPath + ".notes")
		var metaPtr *backupMetaSidecar
		if raw, merr := os.ReadFile(fullPath + ".meta.json"); merr == nil {
			var meta backupMetaSidecar
			if json.Unmarshal(raw, &meta) == nil && meta.VMUUID != "" {
				metaPtr = &meta
			}
		}
		rawEntries = append(rawEntries, rawBackupEntry{
			name:      ent.Name(),
			fullPath:  fullPath,
			sizeBytes: uint64(info.Size()),
			modTime:   info.ModTime().UTC().Format(time.RFC3339),
			notes:     strings.TrimSpace(string(notesBytes)),
			protected: isBackupProtectedFile(fullPath),
			meta:      metaPtr,
		})
	}
	if len(rawEntries) == 0 {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []VMBackupRecord
	for _, item := range rawEntries {
		var vmUUID, vmName string
		var legacyVMID int
		var vmExists bool
		if item.meta != nil {
			vmUUID = strings.ToLower(strings.TrimSpace(item.meta.VMUUID))
			vmName = item.meta.VMName
			if cfg := m.vms[vmUUID]; cfg != nil {
				vmName = cfg.Name
				legacyVMID = cfg.VMID
				vmExists = true
			}
		} else {
			vmUUID, vmName, legacyVMID, vmExists = m.resolveBackupVMIdentityLocked(item.fullPath, item.name)
		}
		if vmUUIDFilter != "" && vmUUID != vmUUIDFilter {
			continue
		}
		fmtName := "vma"
		low := strings.ToLower(item.name)
		if strings.HasSuffix(low, ".vma.zst") {
			fmtName = "vma.zst"
		} else if strings.HasSuffix(low, ".vma.gz") {
			fmtName = "vma.gz"
		}
		out = append(out, VMBackupRecord{
			ID:          item.name,
			VMUUID:      vmUUID,
			VMID:        legacyVMID,
			VMName:      vmName,
			VMExists:    vmExists,
			StorageID:   ds.ID,
			StorageName: ds.Name,
			StorageType: ds.Type,
			FileName:    item.name,
			FilePath:    item.fullPath,
			Format:      fmtName,
			SizeBytes:   item.sizeBytes,
			Mode:        "snapshot",
			Protected:   item.protected,
			Notes:       item.notes,
			CreatedAt:   item.modTime,
		})
	}
	return out
}

func (m *Manager) scanBackupDirLocked(dir string, ds VMDatastore, vmUUIDFilter string) []VMBackupRecord {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var out []VMBackupRecord
	for _, ent := range entries {
		if ent.IsDir() || !isVMAArchiveName(ent.Name()) {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(dir, ent.Name())
		vmUUID, vmName, legacyVMID, vmExists := m.resolveBackupVMIdentityLocked(fullPath, ent.Name())
		if vmUUIDFilter != "" && vmUUID != vmUUIDFilter {
			continue
		}
		notesBytes, _ := os.ReadFile(fullPath + ".notes")
		fmtName := "vma"
		low := strings.ToLower(ent.Name())
		if strings.HasSuffix(low, ".vma.zst") {
			fmtName = "vma.zst"
		} else if strings.HasSuffix(low, ".vma.gz") {
			fmtName = "vma.gz"
		}
		out = append(out, VMBackupRecord{
			ID:          ent.Name(),
			VMUUID:      vmUUID,
			VMID:        legacyVMID,
			VMName:      vmName,
			VMExists:    vmExists,
			StorageID:   ds.ID,
			StorageName: ds.Name,
			StorageType: ds.Type,
			FileName:    ent.Name(),
			FilePath:    fullPath,
			Format:      fmtName,
			SizeBytes:   uint64(info.Size()),
			Mode:        "snapshot",
			Protected:   isBackupProtectedFile(fullPath),
			Notes:       strings.TrimSpace(string(notesBytes)),
			CreatedAt:   info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	return out
}

func (m *Manager) validateBackupFilePath(filePath string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(filePath))
	if !filepath.IsAbs(clean) {
		return "", errors.New("backup path must be absolute")
	}
	if !isVMAArchiveName(filepath.Base(clean)) {
		return "", errors.New("path is not a valid VMA backup archive")
	}
	if _, err := ValidateVMFolderPath(clean); err == nil {
		return clean, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ds := range m.datastores {
		if ds != nil && ds.Path != "" {
			dsClean := filepath.Clean(ds.Path)
			if clean == dsClean || strings.HasPrefix(clean, dsClean+string(os.PathSeparator)) {
				return clean, nil
			}
		}
	}
	return "", errors.New("backup path must reside inside a configured datastore or NAS volume")
}

// SetBackupProtected toggles the <file>.protected lock sidecar that blocks manual and scheduled deletion.
func (m *Manager) SetBackupProtected(filePath string, protected bool, actor string) error {
	if strings.HasPrefix(strings.TrimSpace(filePath), "pbs://") {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return m.setPBSBackupProtected(ctx, filePath, protected, actor)
	}
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(clean); err != nil {
		return fmt.Errorf("backup file not found: %w", err)
	}
	sidecar := clean + ".protected"
	m.mu.RLock()
	vmUUID, _, _, _ := m.resolveBackupVMIdentityLocked(clean, filepath.Base(clean))
	m.mu.RUnlock()
	if protected {
		if err := os.WriteFile(sidecar, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
			return err
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Protected backup %s against deletion.", filepath.Base(clean)))
		return nil
	}
	_ = os.Remove(sidecar)
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Removed protection lock on backup %s.", filepath.Base(clean)))
	return nil
}

// SetBackupNotes updates or clears the <file>.notes sidecar file.
func (m *Manager) SetBackupNotes(filePath, notes, actor string) error {
	if strings.HasPrefix(strings.TrimSpace(filePath), "pbs://") {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return m.setPBSBackupNotes(ctx, filePath, notes, actor)
	}
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(clean); err != nil {
		return fmt.Errorf("backup file not found: %w", err)
	}
	sidecar := clean + ".notes"
	trimmed := strings.TrimSpace(notes)
	if trimmed == "" {
		_ = os.Remove(sidecar)
	} else if err := os.WriteFile(sidecar, []byte(trimmed+"\n"), 0o644); err != nil {
		return err
	}
	m.mu.RLock()
	vmUUID, _, _, _ := m.resolveBackupVMIdentityLocked(clean, filepath.Base(clean))
	m.mu.RUnlock()
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Updated notes on backup %s.", filepath.Base(clean)))
	return nil
}

// StartDeleteVMBackupOperation enqueues an asynchronous deletion task for a VM backup archive or PBS snapshot.
func (m *Manager) StartDeleteVMBackupOperation(filePath, actor string) (*VMOperation, error) {
	raw := strings.TrimSpace(filePath)
	if raw == "" {
		return nil, errors.New("file_path is required")
	}
	targetKey := raw
	storageID := ""
	vmUUID := ""
	displayName := filepath.Base(raw)

	if strings.HasPrefix(raw, "pbs://") {
		ref, err := parsePBSBackupURI(raw)
		if err != nil {
			return nil, err
		}
		storageID = ref.DatastoreID
		displayName = ref.SnapRef
		m.mu.RLock()
		if matched := m.matchPBSVMByBackupIDLocked(ref.BackupID); matched != nil {
			vmUUID = matched.UUID
		}
		m.mu.RUnlock()
	} else {
		clean, err := m.validateBackupFilePath(raw)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(clean); err != nil {
			return nil, fmt.Errorf("backup file not found: %w", err)
		}
		if isBackupProtectedFile(clean) {
			return nil, fmt.Errorf("backup %q is protected; remove protection before deleting", filepath.Base(clean))
		}
		targetKey = clean
		displayName = filepath.Base(clean)
		m.mu.RLock()
		if ds, _ := m.findDatastoreForAbsPathLocked(clean); ds != nil {
			storageID = ds.ID
		}
		vmUUID, _, _, _ = m.resolveBackupVMIdentityLocked(clean, displayName)
		m.mu.RUnlock()
	}

	title := fmt.Sprintf("Delete backup %s", displayName)
	return m.enqueueTrackedOperation("backup_delete", title, "delete", storageID, "backup", targetKey, "", vmUUID, displayName, actor, false, false, func(opID string, _ context.Context) (string, error) {
		m.updateOperation(opID, fmt.Sprintf("Deleting backup %s", displayName), 30, -1, -1, -1, -1, targetKey)
		if err := m.DeleteVMBackup(targetKey, actor); err != nil {
			return "", err
		}
		return fmt.Sprintf("Deleted %s", displayName), nil
	})
}

// DeleteVMBackup removes a backup archive unless its .protected lock is active.
func (m *Manager) DeleteVMBackup(filePath, actor string) error {
	if strings.HasPrefix(strings.TrimSpace(filePath), "pbs://") {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return m.deletePBSBackup(ctx, filePath, actor)
	}
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(clean); err != nil {
		return fmt.Errorf("backup file not found: %w", err)
	}
	if isBackupProtectedFile(clean) {
		return fmt.Errorf("backup %q is protected; remove protection before deleting", filepath.Base(clean))
	}
	m.mu.RLock()
	vmUUID, _, _, _ := m.resolveBackupVMIdentityLocked(clean, filepath.Base(clean))
	m.mu.RUnlock()
	if err := os.Remove(clean); err != nil {
		return err
	}
	_ = os.Remove(clean + ".notes")
	_ = os.Remove(clean + ".meta.json")
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Deleted backup %s.", filepath.Base(clean)))
	return nil
}

// StartVMRestoreOperation runs a VMA restore asynchronously in the unified operation queue.
func (m *Manager) StartVMRestoreOperation(filePath, targetVMUUID, storageID string, startAfter bool, actor string) (*VMOperation, error) {
	return m.StartVMRestoreOperationWithName(filePath, targetVMUUID, storageID, "", startAfter, actor)
}

// StartVMRestoreOperationWithName launches an asynchronous VM restore operation with an optional VM name override.
func (m *Manager) StartVMRestoreOperationWithName(filePath, targetVMUUID, storageID, nameOverride string, startAfter bool, actor string) (*VMOperation, error) {
	if strings.HasPrefix(strings.TrimSpace(filePath), "pbs://") {
		ref, err := parsePBSBackupURI(filePath)
		if err != nil {
			return nil, err
		}
		targetVMUUID = strings.ToLower(strings.TrimSpace(targetVMUUID))
		if targetVMUUID != "" {
			if err := m.checkVMEditAllowed(targetVMUUID); err != nil {
				return nil, err
			}
			m.runMu.RLock()
			rs := m.running[targetVMUUID]
			m.runMu.RUnlock()
			if rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting") {
				return nil, errors.New("stop the virtual machine before restoring over it")
			}
		}
		vmName := strings.TrimSpace(nameOverride)
		if vmName == "" {
			vmName = m.vmNameForUUID(targetVMUUID)
		}
		if vmName == "" {
			vmName = "pbs-vm-" + ref.BackupID
		}
		op, bgCtx := m.startOperationWithTarget("vm_restore", fmt.Sprintf("Restore PBS %s/%s", ref.BackupType, ref.BackupID), "restore", storageID, "vm", targetVMUUID, storageID, targetVMUUID, vmName, actor, false)
		go func() {
			cfg, rerr := m.restorePBSBackupInternal(bgCtx, op.ID, filePath, targetVMUUID, storageID, nameOverride, startAfter, actor)
			if rerr != nil {
				m.finishOperation(op.ID, "failed", "", rerr.Error())
				return
			}
			m.updateOperation(op.ID, "Completed", 100, 0, 0, 0, 0, fmt.Sprintf("Restored VM %q from PBS", cfg.Name))
			m.finishOperation(op.ID, "completed", fmt.Sprintf("Restored VM %q from PBS", cfg.Name), "")
		}()
		return op, nil
	}
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return nil, err
	}
	targetVMUUID = strings.ToLower(strings.TrimSpace(targetVMUUID))
	if targetVMUUID != "" {
		if err := m.checkVMEditAllowed(targetVMUUID); err != nil {
			return nil, err
		}
		m.runMu.RLock()
		rs := m.running[targetVMUUID]
		m.runMu.RUnlock()
		if rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting") {
			return nil, errors.New("stop the virtual machine before restoring over it")
		}
	}
	vmName := strings.TrimSpace(nameOverride)
	if vmName == "" {
		vmName = m.vmNameForUUID(targetVMUUID)
	}
	if vmName == "" {
		if insp, ierr := InspectVMA(clean); ierr == nil && insp.ParsedVM != nil && insp.ParsedVM.Name != "" {
			vmName = insp.ParsedVM.Name
		}
	}
	if vmName == "" {
		vmName = deriveBackupVMNameFallback(clean)
	}
	op, bgCtx := m.startOperationWithTarget("vm_restore", fmt.Sprintf("Restore %s", filepath.Base(clean)), "restore", storageID, "vm", targetVMUUID, storageID, targetVMUUID, vmName, actor, false)
	go func() {
		cfg, rerr := m.restoreVMBackupInternal(bgCtx, op.ID, clean, targetVMUUID, storageID, nameOverride, startAfter, actor)
		if rerr != nil {
			m.finishOperation(op.ID, "failed", "", rerr.Error())
			return
		}
		m.updateOperation(op.ID, "Completed", 100, 0, 0, 0, 0, fmt.Sprintf("Restored VM %q", cfg.Name))
		m.finishOperation(op.ID, "completed", fmt.Sprintf("Restored VM %q", cfg.Name), "")
	}()
	return op, nil
}

// RestoreVMBackup restores a .vma/.vma.zst/.vma.gz archive into targetVMUUID (or a newly generated UUID) on storageID.
func (m *Manager) RestoreVMBackup(ctx context.Context, filePath, targetVMUUID, storageID string, startAfter bool, actor string) (*VMConfig, error) {
	return m.RestoreVMBackupWithName(ctx, filePath, targetVMUUID, storageID, "", startAfter, actor)
}

// RestoreVMBackupWithName restores a VMA archive or PBS snapshot with an optional explicit VM name override.
func (m *Manager) RestoreVMBackupWithName(ctx context.Context, filePath, targetVMUUID, storageID, nameOverride string, startAfter bool, actor string) (*VMConfig, error) {
	if strings.HasPrefix(strings.TrimSpace(filePath), "pbs://") {
		return m.restorePBSBackupInternal(ctx, "", filePath, targetVMUUID, storageID, nameOverride, startAfter, actor)
	}
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return nil, err
	}
	return m.restoreVMBackupInternal(ctx, "", clean, targetVMUUID, storageID, nameOverride, startAfter, actor)
}

func (m *Manager) restoreVMBackupInternal(ctx context.Context, opID, clean, targetVMUUID, storageID, nameOverride string, startAfter bool, actor string) (*VMConfig, error) {
	targetVMUUID = strings.ToLower(strings.TrimSpace(targetVMUUID))
	updateProg := func(phase string, pct float64, line string) {
		if opID != "" {
			m.updateOperation(opID, phase, pct, -1, -1, -1, -1, line)
		}
	}

	var existingOldDisks []string
	var restoringExisting bool
	if targetVMUUID != "" {
		m.runMu.RLock()
		rs := m.running[targetVMUUID]
		m.runMu.RUnlock()
		if rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting") {
			return nil, errors.New("stop the virtual machine before restoring over it")
		}
		m.mu.Lock()
		existing, ok := m.vms[targetVMUUID]
		if ok && existing != nil {
			if err := m.checkVMEditAllowedLocked(existing); err != nil {
				m.mu.Unlock()
				return nil, err
			}
			existing.Lock = "restore"
			restoringExisting = true
			for _, d := range existing.Hardware.Disks {
				if hp, herr := m.resolveDiskHostPathLocked(existing, d); herr == nil && hp != "" {
					existingOldDisks = append(existingOldDisks, hp)
				}
			}
			for _, u := range existing.Hardware.UnusedDisks {
				if hp, herr := m.resolveDiskHostPathLocked(existing, VMDisk{ID: u.ID, StorageID: u.StorageID, VolumeRef: u.VolumeRef, CustomPath: u.CustomPath}); herr == nil && hp != "" {
					existingOldDisks = append(existingOldDisks, hp)
				}
			}
		}
		m.mu.Unlock()
	}

	lockReleased := false
	defer func() {
		if restoringExisting && !lockReleased {
			m.mu.Lock()
			if cur := m.vms[targetVMUUID]; cur != nil && cur.Lock == "restore" {
				cur.Lock = ""
			}
			m.mu.Unlock()
		}
	}()

	updateProg("Inspecting backup archive", 5, "Inspecting VMA header...")
	inspRes, err := InspectVMA(clean)
	if err != nil {
		return nil, fmt.Errorf("inspect VMA: %w", err)
	}

	var baseCfg VMConfig
	if inspRes.ParsedVM != nil {
		baseCfg = *inspRes.ParsedVM
	} else {
		baseCfg = VMConfig{
			Hardware: VMHardware{
				Sockets: 1, Cores: 2, CPUType: "host", MemoryMB: 2048,
				BIOS: "ovmf", Machine: "q35", Display: VMDisplay{Type: "std", VRAMMB: 16}, SCSIHW: "virtio-scsi-single",
			},
		}
	}
	if ov := strings.TrimSpace(nameOverride); ov != "" {
		baseCfg.Name = ov
	} else if strings.TrimSpace(baseCfg.Name) == "" || strings.EqualFold(strings.TrimSpace(baseCfg.Name), "restored-vm") {
		baseCfg.Name = deriveBackupVMNameFallback(clean)
	}
	if strings.TrimSpace(baseCfg.Name) == "" {
		baseCfg.Name = "restored-vm"
	}
	if baseCfg.Hardware.Display.Type == "" {
		baseCfg.Hardware.Display.Type = "std"
	}
	if storageID != "" {
		baseCfg.StorageID = storageID
	}
	origDisks := append([]VMDisk(nil), baseCfg.Hardware.Disks...)
	baseCfg.Hardware.Disks = nil
	baseCfg.Hardware.UnusedDisks = nil
	baseCfg.Snapshots = nil
	baseCfg.Lock = "restore"

	var targetCfg *VMConfig
	createdNewVM := false
	if !restoringExisting {
		if targetVMUUID != "" {
			baseCfg.UUID = targetVMUUID
		} else {
			baseCfg.UUID = ""
			baseCfg.VMID = 0
		}
		created, cerr := m.CreateVM(ctx, baseCfg, actor)
		if cerr != nil {
			return nil, cerr
		}
		createdNewVM = true
		targetCfg = created
		if opID != "" {
			m.opMu.Lock()
			if curOp := m.operations[opID]; curOp != nil {
				curOp.VMUUID = created.UUID
				curOp.VMName = created.Name
			}
			m.opMu.Unlock()
		}
	} else {
		m.mu.RLock()
		cur := m.vms[targetVMUUID]
		if cur == nil {
			m.mu.RUnlock()
			return nil, fmt.Errorf("VM %s disappeared during restore", targetVMUUID)
		}
		cp := baseCfg
		cp.UUID = cur.UUID
		cp.VMID = cur.VMID
		cp.SchemaVersion = CurrentVMSchemaVersion
		cp.Generation = cur.Generation + 1
		cp.OwnerNodeID = cur.OwnerNodeID
		cp.CreatedAt = cur.CreatedAt
		cp.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if cp.StorageID == "" {
			cp.StorageID = cur.StorageID
		}
		cp.PathMode = "datastore"
		cp.VMDirRel = fmt.Sprintf("vms/%s", cp.UUID)
		cp.CustomDir = ""
		if cp.Options.SMBIOS.UUID == "" {
			cp.Options.SMBIOS.UUID = cp.UUID
		}
		targetCfg = &cp
		m.mu.RUnlock()
	}

	m.mu.RLock()
	vmDir, dirErr := m.resolveVMDirLocked(targetCfg)
	onBtrfs := false
	if ds := m.datastores[targetCfg.StorageID]; ds != nil && ds.Type == "local_btrfs" {
		onBtrfs = true
	}
	m.mu.RUnlock()
	if dirErr != nil {
		if createdNewVM {
			_ = m.DeleteVM(targetCfg.UUID, true, actor)
		}
		return nil, dirErr
	}
	if err := ensureVMFolderLayout(vmDir, onBtrfs); err != nil {
		if createdNewVM {
			_ = m.DeleteVM(targetCfg.UUID, true, actor)
		}
		return nil, err
	}

	tmpStageBase := ""
	if dsPath := func() string {
		m.mu.RLock()
		defer m.mu.RUnlock()
		if ds := m.datastores[targetCfg.StorageID]; ds != nil && ds.Path != "" {
			return ds.Path
		}
		return ""
	}(); dsPath != "" {
		tmpStageBase = filepath.Join(filepath.Clean(dsPath), "@puq-temp")
		if os.MkdirAll(tmpStageBase, 0o750) != nil {
			tmpStageBase = filepath.Clean(dsPath)
		}
	} else {
		tmpStageBase = vmDir
	}
	tmpDir := filepath.Join(tmpStageBase, ".puq-restore-tmp-"+newShortID("rst"))
	if err := os.MkdirAll(tmpDir, 0o750); err != nil {
		if createdNewVM {
			_ = m.DeleteVM(targetCfg.UUID, true, actor)
		}
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	updateProg("Extracting backup archive", 15, "Extracting VMA archive...")
	extRes, err := ExtractVMA(clean, tmpDir, func(pct float64) {
		updateProg("Extracting backup archive", 15+pct*0.40, "")
	})
	if err != nil {
		if createdNewVM {
			_ = m.DeleteVM(targetCfg.UUID, true, actor)
		}
		return nil, fmt.Errorf("extract VMA: %w", err)
	}

	var restoredDiskPaths []string
	cleanupFailedRestore := func() {
		for _, p := range restoredDiskPaths {
			_ = os.Remove(p)
		}
		if createdNewVM {
			m.mu.Lock()
			if cur := m.vms[targetCfg.UUID]; cur != nil {
				cur.Lock = ""
			}
			m.mu.Unlock()
			_ = m.DeleteVM(targetCfg.UUID, true, actor)
		}
	}

	type diskSource struct {
		rawPath string
		devSize uint64
	}
	var diskSources []diskSource
	for _, dev := range extRes.Devices {
		if dev.OutPath != "" {
			diskSources = append(diskSources, diskSource{rawPath: dev.OutPath, devSize: dev.Size})
		}
	}
	if len(diskSources) == 0 {
		rawFiles, _ := filepath.Glob(filepath.Join(tmpDir, "*.raw"))
		sort.Strings(rawFiles)
		for _, rp := range rawFiles {
			diskSources = append(diskSources, diskSource{rawPath: rp})
		}
	}

	totalDisks := len(diskSources)
	for i, src := range diskSources {
		if ctx.Err() != nil {
			cleanupFailedRestore()
			return nil, ctx.Err()
		}
		var diskSpec VMDisk
		if i < len(origDisks) {
			diskSpec = origDisks[i]
		} else {
			diskSpec = VMDisk{
				ID:         fmt.Sprintf("scsi%d", i),
				Format:     "qcow2",
				Controller: "virtio-scsi-single",
				Backup:     true,
			}
		}
		if diskSpec.Format == "" {
			diskSpec.Format = "qcow2"
		}
		diskSpec.StorageID = targetCfg.StorageID
		diskUUID, fileName := newUniqueDiskFileName(diskSpec.Format)
		diskSpec.DiskUUID = diskUUID
		rel := filepath.Join(targetCfg.VMDirRel, "disks", fileName)
		dstPath := filepath.Join(vmDir, "disks", fileName)
		diskSpec.VolumeRef = rel
		diskSpec.CustomPath = ""
		_ = os.MkdirAll(filepath.Dir(dstPath), 0o750)
		pct := 55.0 + (float64(i)/float64(max(1, totalDisks)))*35.0
		updateProg(fmt.Sprintf("Restoring disk %s (%d/%d)", diskSpec.ID, i+1, totalDisks), pct, fileName)
		if out, cerr := exec.CommandContext(ctx, "qemu-img", "convert", "-f", "raw", "-O", diskSpec.Format, src.rawPath, dstPath).CombinedOutput(); cerr != nil {
			cleanupFailedRestore()
			return nil, fmt.Errorf("convert restored disk %s: %w (%s)", diskSpec.ID, cerr, strings.TrimSpace(string(out)))
		}
		restoredDiskPaths = append(restoredDiskPaths, dstPath)
		if diskSpec.SizeBytes == 0 {
			if src.devSize > 0 {
				diskSpec.SizeBytes = src.devSize
			} else if info, ierr := inspectDiskImageFile(dstPath); ierr == nil && info.VirtualSize > 0 {
				diskSpec.SizeBytes = info.VirtualSize
			}
		}
		targetCfg.Hardware.Disks = append(targetCfg.Hardware.Disks, diskSpec)
	}

	if strings.EqualFold(targetCfg.Hardware.BIOS, "ovmf") {
		secboot := targetCfg.Hardware.EFIDisk != nil && targetCfg.Hardware.EFIDisk.PreEnrolledKeys
		_ = ensureEFIVarsFile(vmDir, secboot)
	}

	targetCfg.Lock = ""
	m.mu.Lock()
	_, _ = m.normalizePortableVMConfigLocked(targetCfg, false)
	m.vms[targetCfg.UUID] = cloneVMConfig(targetCfg)
	vmsCopy := cloneVMsMap(m.vms)
	outCfg := cloneVMConfig(targetCfg)
	m.mu.Unlock()
	lockReleased = true

	_ = m.store.SaveVMs(vmsCopy)
	_ = m.store.WriteFolderVMConfig(vmDir, outCfg)

	if restoringExisting {
		keepSet := make(map[string]bool, len(restoredDiskPaths))
		for _, p := range restoredDiskPaths {
			keepSet[filepath.Clean(p)] = true
		}
		for _, oldP := range existingOldDisks {
			if !keepSet[filepath.Clean(oldP)] {
				_ = os.Remove(oldP)
			}
		}
	}

	if startAfter {
		_ = m.StartVM(ctx, outCfg.UUID, actor)
	}
	m.appendLog("Information", actor, outCfg.UUID, fmt.Sprintf("Restored VM %q from %s.", outCfg.Name, filepath.Base(clean)))
	go m.publishTaskEvent("vms.changed", map[string]any{"reason": "vm_restored", "vm_uuid": outCfg.UUID})
	return outCfg, nil
}

func (m *Manager) setJob(j VMJob) {
	m.jobMu.Lock()
	m.jobs[j.ID] = &j
	m.jobMu.Unlock()
}

func (m *Manager) updateJobProgress(id string, pct float64, msg string) {
	m.jobMu.Lock()
	if j := m.jobs[id]; j != nil {
		j.Percent = pct
		j.Message = msg
	}
	m.jobMu.Unlock()
}

func (m *Manager) failJob(id, errMsg string) {
	m.jobMu.Lock()
	if j := m.jobs[id]; j != nil {
		j.Status = "failed"
		j.Error = errMsg
		j.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.jobMu.Unlock()
}

func (m *Manager) completeJob(id, vmUUID, msg string) {
	m.jobMu.Lock()
	if j := m.jobs[id]; j != nil {
		j.Status = "completed"
		j.Percent = 100
		j.VMUUID = vmUUID
		j.Message = msg
		j.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.jobMu.Unlock()
}

func (m *Manager) GetJob(id string) (VMJob, bool) {
	m.jobMu.RLock()
	defer m.jobMu.RUnlock()
	j := m.jobs[id]
	if j == nil {
		return VMJob{}, false
	}
	return *j, true
}

func checkPathFreeSpace(dirPath string, requiredBytes uint64) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dirPath, &st); err != nil || st.Bsize <= 0 {
		return nil
	}
	avail := st.Bavail * uint64(st.Bsize)
	reserve := requiredBytes / 10
	const minReserve = 64 << 20
	if reserve < minReserve {
		reserve = minReserve
	}
	needed := requiredBytes + reserve
	if avail < needed {
		return fmt.Errorf("ENOSPC_PREFLIGHT: insufficient free space on %s (need %d bytes, available %d bytes)", dirPath, needed, avail)
	}
	return nil
}

func (m *Manager) prepareBackupStageDir(cleanTargetDir, vmDir, dsPath string) (string, func(), error) {
	candidates := []string{}
	if strings.TrimSpace(dsPath) != "" {
		candidates = append(candidates, filepath.Join(filepath.Clean(dsPath), "@puq-temp"))
	}
	// Derive datastore root from vmDir (<dsRoot>/vms/<uuid>) if dsPath was empty.
	if vmDir != "" {
		parent := filepath.Dir(filepath.Clean(vmDir))
		if filepath.Base(parent) == "vms" {
			candidates = append(candidates, filepath.Join(filepath.Dir(parent), "@puq-temp"))
		}
	}
	candidates = append(candidates, filepath.Join(cleanTargetDir, ".puq-bkp-stage"))

	for _, base := range candidates {
		if err := os.MkdirAll(base, 0o750); err == nil {
			stageDir := filepath.Join(base, "vmbkp-"+newShortID("s"))
			if err := os.MkdirAll(stageDir, 0o750); err == nil {
				return stageDir, func() { _ = os.RemoveAll(stageDir) }, nil
			}
		}
	}
	return "", func() {}, fmt.Errorf("unable to create backup staging directory outside VM folder")
}

func deriveBackupVMNameFallback(archivePath string) string {
	if notesData, err := os.ReadFile(archivePath + ".notes"); err == nil {
		for _, line := range strings.Split(string(notesData), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				if len(trimmed) > 48 {
					trimmed = trimmed[:48]
				}
				return trimmed
			}
		}
	}
	base := filepath.Base(archivePath)
	for _, suf := range []string{".vma.zst", ".vma.gz", ".vma.lzo", ".vma"} {
		if strings.HasSuffix(strings.ToLower(base), suf) {
			base = base[:len(base)-len(suf)]
			break
		}
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return "restored-vm"
	}
	return base
}

// ResetVMLock clears a stuck transient lock on vmUUID when no active queued/running operation targets it.
func (m *Manager) ResetVMLock(vmUUID, actor string) (*VMConfig, error) {
	vmUUID = strings.ToLower(strings.TrimSpace(vmUUID))
	m.opMu.RLock()
	for _, op := range m.operations {
		if op == nil {
			continue
		}
		if (op.Status == "running" || op.Status == "queued") && (op.VMUUID == vmUUID || op.TargetID == vmUUID) {
			m.opMu.RUnlock()
			return nil, fmt.Errorf("%w: active operation %s (%s) is still running", ErrOperationConflict, op.ID, op.Kind)
		}
	}
	m.opMu.RUnlock()

	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok || cfg == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("VM %q not found", vmUUID)
	}
	prev := cfg.Lock
	vmName := cfg.Name
	cfg.Lock = ""
	cfg.Generation++
	cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	vmDir, dirErr := m.resolveVMDirLocked(cfg)
	vmsCopy := cloneVMsMap(m.vms)
	cp := *cfg
	m.mu.Unlock()

	if dirErr == nil && vmDir != "" {
		_ = m.store.WriteFolderVMConfig(vmDir, &cp)
	}
	_ = m.store.SaveVMs(vmsCopy)
	m.appendLog("Warning", actor, vmUUID, fmt.Sprintf("Cleared stuck VM lock %q on %q.", prev, vmName))
	return &cp, nil
}

// VMStorageCleanupEntry describes an orphaned temporary file/directory safe to remove.
type VMStorageCleanupEntry struct {
	Path      string `json:"path"`
	SizeBytes uint64 `json:"size_bytes"`
	Kind      string `json:"kind"`
}

// VMStorageCleanupReport summarizes datastore usage categories and orphaned backup temp files.
type VMStorageCleanupReport struct {
	Orphans          []VMStorageCleanupEntry `json:"orphans"`
	TotalOrphanBytes uint64                  `json:"total_orphan_bytes"`
	RemovedCount     int                     `json:"removed_count"`
	FreedBytes       uint64                  `json:"freed_bytes"`
	Categories       map[string]uint64       `json:"categories"`
}

// PreviewStorageCleanup scans VM datastores for orphaned backup temp files without deleting them.
func (m *Manager) PreviewStorageCleanup() VMStorageCleanupReport {
	return m.scanStorageCleanup(false)
}

// RunStorageCleanup removes orphaned backup temp files when no backup/restore operation is active.
func (m *Manager) RunStorageCleanup(actor string) (VMStorageCleanupReport, error) {
	m.opMu.RLock()
	for _, op := range m.operations {
		if op != nil && (op.Status == "running" || op.Status == "queued") &&
			(op.Kind == "vm_backup" || op.Kind == "vm_restore" || op.Kind == "backup_job") {
			m.opMu.RUnlock()
			return VMStorageCleanupReport{}, fmt.Errorf("%w: backup/restore operation %s is currently active", ErrOperationConflict, op.ID)
		}
	}
	m.opMu.RUnlock()
	rep := m.scanStorageCleanup(true)
	if rep.RemovedCount > 0 {
		m.appendLog("Information", actor, "", fmt.Sprintf("Cleaned up %d orphaned backup cache entries (%d bytes).", rep.RemovedCount, rep.FreedBytes))
	}
	return rep, nil
}

func (m *Manager) scanStorageCleanup(deleteOrphans bool) VMStorageCleanupReport {
	rep := VMStorageCleanupReport{
		Orphans: []VMStorageCleanupEntry{},
		Categories: map[string]uint64{
			"vms":     0,
			"backups": 0,
			"isos":    0,
			"temp":    0,
		},
	}
	m.mu.RLock()
	var roots []string
	seen := map[string]bool{}
	for _, ds := range m.datastores {
		if ds != nil && ds.Enabled && strings.TrimSpace(ds.Path) != "" && !seen[ds.Path] {
			seen[ds.Path] = true
			roots = append(roots, filepath.Clean(ds.Path))
		}
	}
	m.mu.RUnlock()

	isOrphanName := func(name string) bool {
		return strings.HasPrefix(name, ".backup-tmp-") ||
			strings.HasPrefix(name, ".puq-bkp-raw-") ||
			strings.HasPrefix(name, ".puq-bkp-stage") ||
			strings.HasPrefix(name, ".puq-restore-tmp-") ||
			strings.HasPrefix(name, "vmbkp-") ||
			strings.HasSuffix(name, ".part") ||
			strings.HasSuffix(name, ".tmp")
	}

	dirSize := func(p string) uint64 {
		var sum uint64
		_ = filepath.WalkDir(p, func(_ string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if info, ierr := d.Info(); ierr == nil {
				sum += uint64(info.Size())
			}
			return nil
		})
		return sum
	}

	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			rel, _ := filepath.Rel(root, p)
			if isOrphanName(name) {
				var sz uint64
				if d.IsDir() {
					sz = dirSize(p)
				} else if info, ierr := d.Info(); ierr == nil {
					sz = uint64(info.Size())
				}
				rep.Orphans = append(rep.Orphans, VMStorageCleanupEntry{
					Path:      p,
					SizeBytes: sz,
					Kind:      "temp_orphan",
				})
				rep.TotalOrphanBytes += sz
				rep.Categories["temp"] += sz
				if deleteOrphans {
					if rerr := os.RemoveAll(p); rerr == nil {
						rep.RemovedCount++
						rep.FreedBytes += sz
					}
				}
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				if info, ierr := d.Info(); ierr == nil {
					sz := uint64(info.Size())
					switch {
					case strings.HasPrefix(rel, "backups"+string(filepath.Separator)):
						rep.Categories["backups"] += sz
					case strings.HasPrefix(rel, "template"+string(filepath.Separator)) || strings.HasSuffix(strings.ToLower(name), ".iso"):
						rep.Categories["isos"] += sz
					case strings.HasPrefix(rel, "vms"+string(filepath.Separator)):
						rep.Categories["vms"] += sz
					}
				}
			}
			return nil
		})
	}
	return rep
}

func (m *Manager) reconcileStuckVMLocksAndTempFiles() {
	type clearedLockMsg struct {
		uuid string
		prev string
		name string
	}
	type folderWrite struct {
		vmDir string
		cfg   *VMConfig
	}
	var cleared []clearedLockMsg
	var folderWrites []folderWrite
	m.mu.Lock()
	anyChanged := false
	for uuid, cfg := range m.vms {
		if cfg == nil || cfg.Lock == "" {
			continue
		}
		switch cfg.Lock {
		case "creating", "restore", "backup", "clone", "migrating", "deleting", "snapshot", "rollback":
			prev := cfg.Lock
			cfg.Lock = ""
			cfg.Generation++
			if vmDir, err := m.resolveVMDirLocked(cfg); err == nil && vmDir != "" {
				folderWrites = append(folderWrites, folderWrite{vmDir: vmDir, cfg: cloneVMConfig(cfg)})
			}
			anyChanged = true
			cleared = append(cleared, clearedLockMsg{uuid: uuid, prev: prev, name: cfg.Name})
		}
	}
	var vmsCopy map[string]*VMConfig
	if anyChanged {
		vmsCopy = cloneVMsMap(m.vms)
	}
	m.mu.Unlock()
	for _, fw := range folderWrites {
		_ = m.store.WriteFolderVMConfig(fw.vmDir, fw.cfg)
	}
	for _, item := range cleared {
		m.appendLog("Warning", "SYSTEM", item.uuid, fmt.Sprintf("Cleared stale VM lock %q left on %q after daemon restart.", item.prev, item.name))
	}
	if anyChanged {
		_ = m.store.SaveVMs(vmsCopy)
	}

	// Remove stale .migrating and .vm.json.tmp markers left in VM folders after interrupted restores/moves.
	m.mu.RLock()
	var dsRoots []string
	for _, ds := range m.datastores {
		if ds != nil && ds.Enabled && ds.Type != "pbs" && strings.TrimSpace(ds.Path) != "" {
			dsRoots = append(dsRoots, filepath.Clean(ds.Path))
		}
	}
	m.mu.RUnlock()
	for _, root := range dsRoots {
		if vmEnts, err := os.ReadDir(filepath.Join(root, "vms")); err == nil {
			for _, ent := range vmEnts {
				if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
					continue
				}
				subDir := filepath.Join(root, "vms", ent.Name())
				_ = os.Remove(filepath.Join(subDir, ".migrating"))
				_ = os.Remove(filepath.Join(subDir, ".vm.json.tmp"))
			}
		}
	}
	_ = m.scanStorageCleanup(true)
}
