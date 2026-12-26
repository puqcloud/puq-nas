// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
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
				if ds.Enabled && ds.Path != "" && datastoreAllowsContent(ds, "backup") {
					storageID = ds.ID
					break
				}
			}
		}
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
	plannedFileName := formatBackupFileName(vmName, vmUUID, time.Now().UTC().Format("2006_01_02-15_04_05"), ext)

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

	cleanDir, err := ValidateVMFolderPath(targetDir)
	if err != nil {
		return VMBackupRecord{}, err
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return VMBackupRecord{}, err
	}

	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()

	tmpDir := filepath.Join(vmDir, ".backup-tmp-"+newShortID("b"))
	_ = os.RemoveAll(tmpDir)
	_ = os.MkdirAll(tmpDir, 0o755)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if onProgress != nil {
		onProgress("Staging VM disks", 15)
	}
	// Stage disk copies safely while paused/frozen so live QEMU disk locks never conflict with qemu-img convert.
	stagedDisks := make(map[string]string, len(diskPaths))
	if rs != nil {
		switch mode {
		case "stop":
			_ = m.shutdownVMInternal(ctx, vmUUID, false, actor)
			time.Sleep(2 * time.Second)
			for id, src := range diskPaths {
				stagedDisks[id] = src
			}
		case "suspend":
			if rs.QMP != nil {
				_, _ = rs.QMP.Execute(ctx, "stop", nil)
				defer func() { _, _ = rs.QMP.Execute(context.Background(), "cont", nil) }()
			}
			for id, src := range diskPaths {
				stagedDisks[id] = src
			}
		default: // "snapshot": brief QMP stop + reflink clone + immediate QMP cont
			if cfgCopy.Options.GuestAgent.Enabled {
				qgaSock := filepath.Join(m.vmRunDir(vmUUID), "qga.sock")
				if QGAFSFreeze(ctx, qgaSock) == nil {
					defer func() { _ = QGAFSThaw(context.Background(), qgaSock) }()
				}
			}
			if rs.QMP != nil {
				_, _ = rs.QMP.Execute(ctx, "stop", nil)
			}
			var cloneErr error
			for id, src := range diskPaths {
				dst := filepath.Join(tmpDir, "stage-"+id+"-"+filepath.Base(src))
				if out, cerr := exec.Command("cp", "--reflink=auto", "-f", src, dst).CombinedOutput(); cerr != nil {
					cloneErr = fmt.Errorf("stage disk %s: %w (%s)", id, cerr, strings.TrimSpace(string(out)))
					break
				}
				stagedDisks[id] = dst
			}
			if rs.QMP != nil {
				_, _ = rs.QMP.Execute(context.Background(), "cont", nil)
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

	// Convert/stage raw disk streams into tmpDir for VMA packaging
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
		rawOut := filepath.Join(tmpDir, fmt.Sprintf("%s.raw", d.ID))
		if d.Format == "raw" {
			if exec.Command("cp", "--reflink=auto", src, rawOut).Run() != nil {
				return VMBackupRecord{}, fmt.Errorf("copy raw disk %s", d.ID)
			}
		} else {
			if out, cerr := exec.Command("qemu-img", "convert", "-f", d.Format, "-O", "raw", src, rawOut).CombinedOutput(); cerr != nil {
				return VMBackupRecord{}, fmt.Errorf("convert disk %s for backup: %v (%s)", d.ID, cerr, strings.TrimSpace(string(out)))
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
	tmpOutPath := outPath + ".tmp"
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
		_ = f.Close()
		if werr != nil {
			_ = os.Remove(tmpOutPath)
			return VMBackupRecord{}, werr
		}
	case "vma.gz":
		gzCmd := exec.CommandContext(ctx, "gzip", "-c")
		outF, ferr := os.Create(tmpOutPath)
		if ferr != nil {
			return VMBackupRecord{}, ferr
		}
		gzCmd.Stdout = outF
		stdin, err := gzCmd.StdinPipe()
		if err != nil {
			_ = outF.Close()
			_ = os.Remove(tmpOutPath)
			return VMBackupRecord{}, err
		}
		if err := gzCmd.Start(); err != nil {
			_ = outF.Close()
			_ = os.Remove(tmpOutPath)
			return VMBackupRecord{}, fmt.Errorf("start gzip: %w", err)
		}
		werr := WriteVMA(stdin, configs, devices)
		_ = stdin.Close()
		waitErr := gzCmd.Wait()
		_ = outF.Close()
		if waitErr != nil || werr != nil {
			_ = os.Remove(tmpOutPath)
			if werr != nil {
				return VMBackupRecord{}, werr
			}
			return VMBackupRecord{}, fmt.Errorf("gzip compression failed: %w", waitErr)
		}
	default:
		threads := "-T0"
		if zstdThreads > 0 {
			threads = fmt.Sprintf("-T%d", zstdThreads)
		}
		zstdCmd := exec.CommandContext(ctx, "zstd", threads, "-3", "-o", tmpOutPath, "-")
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
			_ = os.Remove(tmpOutPath)
			if werr != nil {
				return VMBackupRecord{}, werr
			}
			return VMBackupRecord{}, fmt.Errorf("zstd compression failed: %w", waitErr)
		}
	}
	if ctx.Err() != nil {
		_ = os.Remove(tmpOutPath)
		return VMBackupRecord{}, ctx.Err()
	}
	if err := os.Rename(tmpOutPath, outPath); err != nil {
		_ = os.Remove(tmpOutPath)
		return VMBackupRecord{}, err
	}

	if strings.TrimSpace(notes) != "" {
		_ = os.WriteFile(outPath+".notes", []byte(strings.TrimSpace(notes)+"\n"), 0o644)
	}
	if protected {
		_ = os.WriteFile(outPath+".protected", []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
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
	_ = os.WriteFile(outPath+".meta.json", metaBytes, 0o644)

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
func (m *Manager) ListVMBackupsForStore(_ context.Context, storageID, vmUUIDFilter string) []VMBackupRecord {
	vmUUIDFilter = strings.ToLower(strings.TrimSpace(vmUUIDFilter))
	m.mu.RLock()
	var targets []VMDatastore
	for _, ds := range m.datastores {
		if ds == nil || ds.Path == "" {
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
		out = append(out, m.scanBackupDir(filepath.Join(ds.Path, "backups"), ds, vmUUIDFilter)...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	if out == nil {
		return []VMBackupRecord{}
	}
	return out
}

func (m *Manager) scanBackupDir(dir string, ds VMDatastore, vmUUIDFilter string) []VMBackupRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.scanBackupDirLocked(dir, ds, vmUUIDFilter)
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

// DeleteVMBackup removes a backup archive unless its .protected lock is active.
func (m *Manager) DeleteVMBackup(filePath, actor string) error {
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
	vmName := m.vmNameForUUID(targetVMUUID)
	if vmName == "" {
		if insp, ierr := InspectVMA(clean); ierr == nil && insp.ParsedVM != nil && insp.ParsedVM.Name != "" {
			vmName = insp.ParsedVM.Name
		}
	}
	op, bgCtx := m.startOperationWithTarget("vm_restore", fmt.Sprintf("Restore %s", filepath.Base(clean)), "restore", storageID, "vm", targetVMUUID, storageID, targetVMUUID, vmName, actor, false)
	go func() {
		cfg, rerr := m.restoreVMBackupInternal(bgCtx, op.ID, clean, targetVMUUID, storageID, startAfter, actor)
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
	clean, err := m.validateBackupFilePath(filePath)
	if err != nil {
		return nil, err
	}
	return m.restoreVMBackupInternal(ctx, "", clean, targetVMUUID, storageID, startAfter, actor)
}

func (m *Manager) restoreVMBackupInternal(ctx context.Context, opID, clean, targetVMUUID, storageID string, startAfter bool, actor string) (*VMConfig, error) {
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
			Name: "restored-vm",
			Hardware: VMHardware{
				Sockets: 1, Cores: 2, CPUType: "host", MemoryMB: 2048,
				BIOS: "ovmf", Machine: "q35", Display: VMDisplay{Type: "std", VRAMMB: 16}, SCSIHW: "virtio-scsi-single",
			},
		}
	}
	if baseCfg.Name == "" {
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
		m.mu.Unlock()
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

	tmpDir, err := os.MkdirTemp("", "puqnas-restore-*")
	if err != nil {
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
		_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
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
