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
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

func hasUnmanagedVMFilesOnDisk(dsPath string) bool {
	if strings.TrimSpace(dsPath) == "" {
		return false
	}
	if ents, err := os.ReadDir(filepath.Join(dsPath, "images")); err == nil {
		for _, ent := range ents {
			if ent.IsDir() {
				continue
			}
			low := strings.ToLower(ent.Name())
			if strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".raw") || strings.HasSuffix(low, ".img") {
				return true
			}
		}
	}
	if vmDirs, err := os.ReadDir(filepath.Join(dsPath, "vms")); err == nil {
		for _, vmEnt := range vmDirs {
			if !vmEnt.IsDir() || strings.HasPrefix(vmEnt.Name(), ".") {
				continue
			}
			subDir := filepath.Join(dsPath, "vms", vmEnt.Name())
			if _, err := os.Stat(filepath.Join(subDir, "vm.json")); err == nil {
				return true
			}
			if diskEnts, err := os.ReadDir(filepath.Join(subDir, "disks")); err == nil {
				for _, de := range diskEnts {
					if de.IsDir() {
						continue
					}
					low := strings.ToLower(de.Name())
					if strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".raw") || strings.HasSuffix(low, ".img") {
						return true
					}
				}
			}
		}
	}
	return false
}

func (m *Manager) datastoreDiscoveryLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.mu.RLock()
			var unmountedNFS []*VMDatastore
			for _, ds := range m.datastores {
				if ds != nil && ds.Enabled && ds.Type == "nfs" && ds.Path != "" && !isMountPoint(ds.Path) {
					cp := *ds
					unmountedNFS = append(unmountedNFS, &cp)
				}
			}
			m.mu.RUnlock()

			mountedAny := false
			for _, ds := range unmountedNFS {
				mCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := mountNFSDatastore(mCtx, ds)
				cancel()
				if err == nil {
					_ = ensureDatastoreLayout(ds.Path, false)
					m.appendLog("Information", "SYSTEM", "", fmt.Sprintf("Mounted NFS datastore %s (%s:%s).", ds.Name, ds.NFSServer, ds.NFSExport))
					mountedAny = true
				}
			}
			imported, _ := m.ScanAndImportDatastoreVMs(ctx, "SYSTEM")
			if mountedAny || len(imported) > 0 {
				go m.publishTaskEvent("vms.changed", map[string]any{"reason": "discovery", "imported": len(imported)})
			}
		}
	}
}

func dirHasInProgressTempFiles(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".vm.json.tmp")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(dir, ".migrating")); err == nil {
		return true
	}
	if ents, err := os.ReadDir(filepath.Join(dir, "disks")); err == nil {
		for _, e := range ents {
			low := strings.ToLower(e.Name())
			if strings.HasSuffix(low, ".part") || strings.HasSuffix(low, ".tmp") {
				return true
			}
		}
	}
	return false
}

func parseCandidateVMConfigFromDir(candidateDir string) (*VMConfig, error) {
	for _, name := range []string{"vm.json", "puqnas-vm.json"} {
		p := filepath.Join(candidateDir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var cfg VMConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		return &cfg, nil
	}
	if ents, err := os.ReadDir(candidateDir); err == nil {
		for _, ent := range ents {
			if ent.IsDir() {
				continue
			}
			low := strings.ToLower(ent.Name())
			if low == "qemu-server.conf" || strings.HasSuffix(low, ".conf") {
				raw, err := os.ReadFile(filepath.Join(candidateDir, ent.Name()))
				if err != nil {
					continue
				}
				var fwRaw []byte
				if fw, ferr := os.ReadFile(filepath.Join(candidateDir, "qemu-server.fw")); ferr == nil {
					fwRaw = fw
				}
				if parsed := ParseProxmoxVMConf(string(raw), string(fwRaw)); parsed != nil {
					return parsed, nil
				}
			}
		}
	}
	return nil, errors.New("no vm.json or .conf found in folder")
}

// ScanAndImportDatastoreVMs scans all mounted datastores' vms/* directories and registers any copied unmanaged VMs.
func (m *Manager) ScanAndImportDatastoreVMs(ctx context.Context, actor string) ([]*VMConfig, error) {
	if actor == "" {
		actor = "SYSTEM"
	}

	m.mu.RLock()
	stores := make([]VMDatastore, 0, len(m.datastores))
	for _, ds := range m.datastores {
		if ds != nil && ds.Enabled && ds.Type != "pbs" && ds.Path != "" {
			stores = append(stores, *ds)
		}
	}
	managedDirs := make(map[string]bool, len(m.vms))
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		if dir, err := m.resolveVMDirLocked(v); err == nil && dir != "" {
			managedDirs[filepath.Clean(dir)] = true
		}
	}
	m.mu.RUnlock()

	m.opMu.RLock()
	activeOps := false
	for _, op := range m.operations {
		if op != nil && (op.Status == "running" || op.Status == "queued") &&
			(op.Kind == "vm_create" || op.Kind == "vm_import" || op.Kind == "vm_move_storage" || op.Kind == "vm_restore" || op.Kind == "vm_clone") {
			activeOps = true
			break
		}
	}
	m.opMu.RUnlock()
	if activeOps {
		return nil, nil
	}

	var imported []*VMConfig
	for _, ds := range stores {
		if ctx.Err() != nil {
			break
		}
		vmsRoot := filepath.Join(ds.Path, "vms")
		entries, err := os.ReadDir(vmsRoot)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			candDir := filepath.Clean(filepath.Join(vmsRoot, ent.Name()))
			if managedDirs[candDir] || dirHasInProgressTempFiles(candDir) {
				continue
			}
			cfg, perr := parseCandidateVMConfigFromDir(candDir)
			if perr != nil || cfg == nil {
				continue
			}
			reg, rerr := m.registerDiscoveredVMFromDir(ds, ent.Name(), candDir, cfg, actor)
			if rerr != nil {
				continue
			}
			managedDirs[candDir] = true
			imported = append(imported, reg)
		}
	}
	return imported, nil
}

func (m *Manager) registerDiscoveredVMFromDir(ds VMDatastore, dirName, candDir string, cfg *VMConfig, actor string) (*VMConfig, error) {
	now := time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	if m.vms == nil {
		m.vms = make(map[string]*VMConfig)
	}
	// Re-check inside lock so concurrent scans never duplicate
	for _, existing := range m.vms {
		if existing == nil {
			continue
		}
		if dir, err := m.resolveVMDirLocked(existing); err == nil && filepath.Clean(dir) == filepath.Clean(candDir) {
			m.mu.Unlock()
			return nil, errors.New("already managed")
		}
	}

	cfg.Lock = ""
	cfg.SchemaVersion = CurrentVMSchemaVersion
	cfg.UUID = strings.ToLower(strings.TrimSpace(cfg.UUID))
	if !isUUIDLike(cfg.UUID) || m.vms[cfg.UUID] != nil {
		cfg.UUID = generateUUIDv4()
		cfg.Options.SMBIOS.UUID = cfg.UUID
	}
	if cfg.Name == "" {
		cfg.Name = sanitizeVMNameSlug(dirName)
	}
	cfg.Name = DeduplicateVMName(cfg.Name, m.vms, "")
	cfg.PathMode = "datastore"
	cfg.StorageID = ds.ID
	cfg.StorageGroup = ds.StorageGroup
	cfg.VMDirRel = filepath.ToSlash(filepath.Join("vms", dirName))
	cfg.CustomDir = ""
	if cfg.OwnerNodeID == "" {
		cfg.OwnerNodeID = m.nodeID
	}
	if cfg.CreatedAt == "" {
		cfg.CreatedAt = now
	}
	cfg.UpdatedAt = now
	if cfg.Generation == 0 {
		cfg.Generation = 1
	}

	disksDir := filepath.Join(candDir, "disks")
	usedDiskFiles := make(map[string]bool)
	rebindDisk := func(storageID, volRef, customPath *string, format *string, sizeBytes *uint64) bool {
		base := filepath.Base(strings.TrimSpace(*volRef))
		if base == "" || base == "." {
			base = filepath.Base(strings.TrimSpace(*customPath))
		}
		if base != "" && base != "." {
			localPath := filepath.Join(disksDir, base)
			if st, err := os.Stat(localPath); err == nil && !st.IsDir() {
				*storageID = ds.ID
				*volRef = filepath.ToSlash(filepath.Join("vms", dirName, "disks", base))
				*customPath = ""
				usedDiskFiles[filepath.Clean(localPath)] = true
				if *format == "" {
					*format = strings.TrimPrefix(strings.ToLower(filepath.Ext(base)), ".")
				}
				if *sizeBytes == 0 {
					if info, ierr := inspectDiskImageFile(localPath); ierr == nil && info.VirtualSize > 0 {
						*sizeBytes = info.VirtualSize
					} else {
						*sizeBytes = uint64(st.Size())
					}
				}
				return true
			}
		}
		if *storageID != "" && *volRef != "" {
			if targetDS := m.datastores[*storageID]; targetDS != nil && targetDS.Path != "" {
				p := filepath.Join(targetDS.Path, filepath.Clean(*volRef))
				if _, err := os.Stat(p); err == nil {
					usedDiskFiles[filepath.Clean(p)] = true
					return true
				}
			}
		}
		return false
	}

	keptDisks := make([]VMDisk, 0, len(cfg.Hardware.Disks))
	for i := range cfg.Hardware.Disks {
		d := cfg.Hardware.Disks[i]
		if rebindDisk(&d.StorageID, &d.VolumeRef, &d.CustomPath, &d.Format, &d.SizeBytes) {
			keptDisks = append(keptDisks, d)
		}
	}
	cfg.Hardware.Disks = keptDisks

	keptUnused := make([]VMUnusedDisk, 0, len(cfg.Hardware.UnusedDisks))
	for i := range cfg.Hardware.UnusedDisks {
		u := cfg.Hardware.UnusedDisks[i]
		if rebindDisk(&u.StorageID, &u.VolumeRef, &u.CustomPath, &u.Format, &u.SizeBytes) {
			keptUnused = append(keptUnused, u)
		}
	}
	if diskEnts, err := os.ReadDir(disksDir); err == nil {
		for _, de := range diskEnts {
			if de.IsDir() || strings.HasPrefix(de.Name(), ".") {
				continue
			}
			low := strings.ToLower(de.Name())
			if !strings.HasSuffix(low, ".qcow2") && !strings.HasSuffix(low, ".raw") && !strings.HasSuffix(low, ".img") {
				continue
			}
			full := filepath.Clean(filepath.Join(disksDir, de.Name()))
			if usedDiskFiles[full] {
				continue
			}
			info, ierr := inspectDiskImageFile(full)
			sz := info.VirtualSize
			fmtStr := info.Format
			if ierr != nil || fmtStr == "" {
				if fi, serr := de.Info(); serr == nil {
					sz = uint64(fi.Size())
				}
				fmtStr = strings.TrimPrefix(strings.ToLower(filepath.Ext(de.Name())), ".")
			}
			keptUnused = append(keptUnused, VMUnusedDisk{
				ID:        nextUnusedDiskIDLocked(keptUnused),
				StorageID: ds.ID,
				VolumeRef: filepath.ToSlash(filepath.Join("vms", dirName, "disks", de.Name())),
				Format:    fmtStr,
				SizeBytes: sz,
			})
		}
	}
	cfg.Hardware.UnusedDisks = keptUnused

	if cfg.Hardware.EFIDisk != nil {
		cfg.Hardware.EFIDisk.StorageID = ds.ID
	}
	if cfg.Hardware.TPM != nil {
		cfg.Hardware.TPM.StorageID = ds.ID
	}
	if cfg.Hardware.CloudInit != nil {
		cfg.Hardware.CloudInit.StorageID = ds.ID
	}
	for i := range cfg.Hardware.CDROMs {
		cd := &cfg.Hardware.CDROMs[i]
		if cd.ISOPath == "" {
			continue
		}
		if hp, herr := m.resolveCDROMHostPathLocked(*cd); herr != nil || hp == "" {
			cd.StorageID = ""
			cd.ISOPath = ""
		} else if _, serr := os.Stat(hp); serr != nil {
			cd.StorageID = ""
			cd.ISOPath = ""
		}
	}
	_, _ = m.normalizePortableVMConfigLocked(cfg, false)
	if err := validateVMConfigBasics(cfg); err != nil {
		m.mu.Unlock()
		return nil, err
	}

	m.vms[cfg.UUID] = cloneVMConfig(cfg)
	vmsCopy := cloneVMsMap(m.vms)
	out := cloneVMConfig(cfg)
	m.mu.Unlock()

	_ = m.store.SaveVMs(vmsCopy)
	_ = m.store.WriteFolderVMConfig(candDir, out)
	m.appendLog("Information", actor, out.UUID, fmt.Sprintf("Discovered and registered virtual machine %q on storage %q.", out.Name, ds.Name))
	return out, nil
}

// ImportVMFromFolder copies (or registers in-place) a VM folder from NAS storage into targetStorageID.
func (m *Manager) ImportVMFromFolder(ctx context.Context, folderPath, overrideName, targetStorageID, targetBridge string, moveFiles, startAfter bool, actor string) (*VMConfig, error) {
	cleanSrc, err := ValidateVMFolderPath(folderPath)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(cleanSrc)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("folder %q not found", cleanSrc)
	}
	parsedCfg, err := parseCandidateVMConfigFromDir(cleanSrc)
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	if strings.TrimSpace(targetStorageID) == "" {
		targetStorageID = m.settings.DefaultStorageID
	}
	ds := m.datastores[targetStorageID]
	m.mu.RUnlock()
	if ds == nil || !ds.Enabled || ds.Type == "pbs" || ds.Path == "" {
		return nil, errors.New("target VM storage not found or unavailable")
	}

	if strings.TrimSpace(overrideName) != "" {
		parsedCfg.Name = strings.TrimSpace(overrideName)
	}
	if targetBridge != "" {
		if len(parsedCfg.Hardware.Networks) == 0 {
			parsedCfg.Hardware.Networks = []VMNIC{{ID: "net0", Model: "virtio", MAC: GenerateMAC()}}
		}
		for i := range parsedCfg.Hardware.Networks {
			parsedCfg.Hardware.Networks[i].Bridge = targetBridge
		}
	}

	// If folder is already directly under <ds.Path>/vms/<dirName>, register in-place
	vmsRoot := filepath.Clean(filepath.Join(ds.Path, "vms"))
	if filepath.Dir(cleanSrc) == vmsRoot {
		reg, err := m.registerDiscoveredVMFromDir(*ds, filepath.Base(cleanSrc), cleanSrc, parsedCfg, actor)
		if err != nil {
			return nil, err
		}
		if startAfter {
			_ = m.StartVM(ctx, reg.UUID, actor)
		}
		return reg, nil
	}

	newUUID := generateUUIDv4()
	parsedCfg.UUID = newUUID
	parsedCfg.Options.SMBIOS.UUID = newUUID
	dirName := newUUID
	dstDir := filepath.Join(vmsRoot, dirName)
	if err := ensureVMFolderLayout(dstDir, ds.Type == "local_btrfs"); err != nil {
		return nil, err
	}
	if err := copyDirectoryContents(ctx, cleanSrc, dstDir); err != nil {
		_ = os.RemoveAll(dstDir)
		return nil, err
	}
	reg, err := m.registerDiscoveredVMFromDir(*ds, dirName, dstDir, parsedCfg, actor)
	if err != nil {
		_ = os.RemoveAll(dstDir)
		return nil, err
	}
	if moveFiles {
		_ = os.RemoveAll(cleanSrc)
	}
	if startAfter {
		_ = m.StartVM(ctx, reg.UUID, actor)
	}
	return reg, nil
}

func copyDirectoryContents(ctx context.Context, srcDir, dstDir string) error {
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if info.IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			if info.Name() == "disks" || info.Name() == "stats" {
				_ = storage.EnsureNOCOWDir(target)
			}
			return nil
		}
		return copyFileRegular(path, target)
	})
}

func copyFileRegular(srcPath, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	return out.Close()
}

// StartMoveVMStorageOperation relocates a VM's config folder (vm.json, efivars.fd, tpm/, snapshots/, stats/)
// and optionally all attached/unused disks to another VM storage pool.
func (m *Manager) StartMoveVMStorageOperation(vmUUID, targetStorageID string, moveDisks bool, actor string) (*VMOperation, error) {
	targetStorageID = strings.TrimSpace(targetStorageID)
	if targetStorageID == "" {
		return nil, errors.New("target_storage_id is required")
	}

	m.mu.RLock()
	cfg := m.vms[vmUUID]
	targetDS := m.datastores[targetStorageID]
	m.mu.RUnlock()
	if cfg == nil {
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if cfg.Options.Protection {
		return nil, fmt.Errorf("virtual machine %q has Protection enabled; disable Protection before relocating storage", cfg.Name)
	}
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	if targetDS == nil || !targetDS.Enabled || !targetDS.Mounted || targetDS.Path == "" {
		return nil, errors.New("target storage not found or offline")
	}
	if targetDS.Type == "pbs" {
		return nil, errors.New("cannot move VM config to a PBS backup repository")
	}
	if !datastoreAllowsContent(targetDS, "images") {
		return nil, fmt.Errorf("target storage %q does not allow VM images/configs", targetDS.Name)
	}
	if !moveDisks && cfg.StorageID == targetStorageID {
		return nil, errors.New("VM configuration is already stored on this storage")
	}

	title := fmt.Sprintf("Move VM %q Config -> %s", cfg.Name, targetDS.Name)
	action := "move_storage_config"
	if moveDisks {
		title = fmt.Sprintf("Move VM %q & Disks -> %s", cfg.Name, targetDS.Name)
		action = "move_storage_all"
	}
	return m.enqueueTrackedOperation("vm_move_storage", title, action, cfg.StorageID, "vm", vmUUID, targetStorageID, vmUUID, cfg.Name, actor, true, true, func(opID string, opCtx context.Context) (string, error) {
		m.flushVMMetrics(vmUUID)
		m.syncRuntimeFirmwareState(vmUUID)

		if moveDisks {
			m.mu.RLock()
			cur := cloneVMConfig(m.vms[vmUUID])
			m.mu.RUnlock()
			if cur == nil {
				return "", fmt.Errorf("VM %s not found", vmUUID)
			}
			for idx, d := range cur.Hardware.Disks {
				sid := d.StorageID
				if sid == "" {
					sid = cur.StorageID
				}
				if sid == targetStorageID {
					continue
				}
				pct := 10.0 + (float64(idx)/float64(max(1, len(cur.Hardware.Disks))))*55.0
				m.updateOperation(opID, fmt.Sprintf("Migrating disk %s", d.ID), pct, -1, -1, -1, -1, "")
				fmtStr := d.Format
				if fmtStr != "raw" {
					fmtStr = "qcow2"
				}
				if _, derr := m.executeMoveVMDisk(opCtx, opID, vmUUID, d.ID, targetStorageID, fmtStr, true, actor); derr != nil {
					return "", derr
				}
			}
			m.mu.RLock()
			cur = cloneVMConfig(m.vms[vmUUID])
			m.mu.RUnlock()
			if cur != nil {
				for _, u := range cur.Hardware.UnusedDisks {
					sid := u.StorageID
					if sid == "" {
						sid = cur.StorageID
					}
					if sid == targetStorageID {
						continue
					}
					fmtStr := u.Format
					if fmtStr != "raw" {
						fmtStr = "qcow2"
					}
					if _, uerr := m.executeMoveVMDisk(opCtx, opID, vmUUID, u.ID, targetStorageID, fmtStr, true, actor); uerr != nil {
						return "", uerr
					}
				}
			}
		}

		m.mu.Lock()
		cur := m.vms[vmUUID]
		if cur == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		oldStorageID := cur.StorageID
		if oldStorageID == targetStorageID {
			m.mu.Unlock()
			return fmt.Sprintf("Migrated disks of %q to %s", cur.Name, targetDS.Name), nil
		}
		oldVMDir, _ := m.resolveVMDirLocked(cur)
		newRel := filepath.ToSlash(filepath.Join("vms", cur.UUID))
		newVMDir := filepath.Join(targetDS.Path, newRel)
		curCopy := cloneVMConfig(cur)
		m.mu.Unlock()

		m.updateOperation(opID, fmt.Sprintf("Moving config folder to %s", targetDS.Name), 75, -1, -1, -1, -1, "")
		if err := ensureVMFolderLayout(newVMDir, targetDS.Type == "local_btrfs"); err != nil {
			return "", err
		}
		_ = os.MkdirAll(filepath.Join(newVMDir, "stats"), 0o755)
		if targetDS.Type == "local_btrfs" {
			_ = storage.EnsureNOCOWDir(filepath.Join(newVMDir, "stats"))
		}

		if oldVMDir != "" && filepath.Clean(oldVMDir) != filepath.Clean(newVMDir) {
			if st, serr := os.Stat(filepath.Join(oldVMDir, "efivars.fd")); serr == nil && !st.IsDir() {
				if cerr := copyFileRegular(filepath.Join(oldVMDir, "efivars.fd"), filepath.Join(newVMDir, "efivars.fd")); cerr != nil {
					return "", fmt.Errorf("copy efivars.fd to %s: %w", newVMDir, cerr)
				}
			}
			for _, sub := range []string{"tpm", "snapshots", "stats"} {
				srcSub := filepath.Join(oldVMDir, sub)
				if st, serr := os.Stat(srcSub); serr == nil && st.IsDir() {
					if cerr := copyDirectoryContents(opCtx, srcSub, filepath.Join(newVMDir, sub)); cerr != nil {
						return "", fmt.Errorf("copy %s to %s: %w", sub, newVMDir, cerr)
					}
				}
			}
		}

		m.mu.Lock()
		cur = m.vms[vmUUID]
		if cur == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		for i := range cur.Hardware.Disks {
			if cur.Hardware.Disks[i].StorageID == "" {
				cur.Hardware.Disks[i].StorageID = oldStorageID
			}
		}
		for i := range cur.Hardware.UnusedDisks {
			if cur.Hardware.UnusedDisks[i].StorageID == "" {
				cur.Hardware.UnusedDisks[i].StorageID = oldStorageID
			}
		}
		for i := range cur.Snapshots {
			for j := range cur.Snapshots[i].Hardware.Disks {
				if cur.Snapshots[i].Hardware.Disks[j].StorageID == "" {
					cur.Snapshots[i].Hardware.Disks[j].StorageID = oldStorageID
				}
			}
		}
		cur.PathMode = "datastore"
		cur.StorageID = targetStorageID
		cur.StorageGroup = targetDS.StorageGroup
		cur.VMDirRel = newRel
		cur.CustomDir = ""
		if cur.Hardware.EFIDisk != nil {
			cur.Hardware.EFIDisk.StorageID = targetStorageID
		}
		if cur.Hardware.TPM != nil {
			cur.Hardware.TPM.StorageID = targetStorageID
		}
		if cur.Hardware.CloudInit != nil {
			cur.Hardware.CloudInit.StorageID = targetStorageID
		}
		if cur.Options.StateStorageID == oldStorageID {
			cur.Options.StateStorageID = targetStorageID
		}
		cur.Generation++
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		curCopy = cloneVMConfig(cur)
		vmsCopy := cloneVMsMap(m.vms)
		m.mu.Unlock()

		if curCopy.Hardware.CloudInit != nil && curCopy.Hardware.CloudInit.Enabled {
			if ciPath, ciErr := m.EnsureCloudInitISO(curCopy, newVMDir); ciErr == nil && ciPath != "" {
				m.runMu.RLock()
				curRS := m.running[vmUUID]
				m.runMu.RUnlock()
				if curRS != nil && curRS.QMP != nil {
					_, _ = curRS.QMP.Execute(opCtx, "change", map[string]any{"device": "drive-cloudinit", "target": ciPath, "arg": "raw"})
				}
			}
		}

		_ = m.store.SaveVMs(vmsCopy)
		if err := m.store.WriteFolderVMConfig(newVMDir, curCopy); err != nil {
			return "", err
		}
		m.syncRuntimeFirmwareState(vmUUID)

		if oldVMDir != "" && filepath.Clean(oldVMDir) != filepath.Clean(newVMDir) {
			hasRemainingDisks := false
			if dents, derr := os.ReadDir(filepath.Join(oldVMDir, "disks")); derr == nil && len(dents) > 0 {
				hasRemainingDisks = true
			}
			if !hasRemainingDisks {
				if exec.Command("btrfs", "subvolume", "delete", oldVMDir).Run() != nil {
					_ = os.RemoveAll(oldVMDir)
				}
			} else {
				// Remove config & non-disk metadata so auto-discovery won't re-register leftover disks folder
				for _, item := range []string{"vm.json", "puqnas-vm.json", "efivars.fd", "cloudinit.iso", "tpm", "snapshots", "stats"} {
					_ = os.RemoveAll(filepath.Join(oldVMDir, item))
				}
			}
		}

		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Moved VM %q configuration to storage %q (move_disks=%v).", curCopy.Name, targetDS.Name, moveDisks))
		return fmt.Sprintf("Moved VM %q to %s", curCopy.Name, targetDS.Name), nil
	})
}
