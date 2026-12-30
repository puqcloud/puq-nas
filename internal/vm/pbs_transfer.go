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
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/pbsclient"
	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

type pbsParsedRef struct {
	DatastoreID string
	BackupType  string
	BackupID    string
	BackupTime  int64
	SnapRef     string
}

type pbsIndexFile struct {
	Filename  string `json:"filename"`
	Size      uint64 `json:"size"`
	CryptMode string `json:"crypt-mode"`
}

type pbsIndexManifest struct {
	BackupID   string         `json:"backup-id"`
	BackupTime int64          `json:"backup-time"`
	BackupType string         `json:"backup-type"`
	Files      []pbsIndexFile `json:"files"`
}

type pbsDiskRestoreTarget struct {
	ArchiveName string
	Slot        string
	Size        uint64
	Spec        VMDisk
}

func parsePBSBackupURI(raw string) (pbsParsedRef, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "pbs://") {
		return pbsParsedRef{}, errors.New("not a pbs:// backup URI")
	}
	rest := strings.TrimPrefix(trimmed, "pbs://")
	parts := strings.Split(rest, "/")
	if len(parts) != 4 {
		return pbsParsedRef{}, fmt.Errorf("invalid PBS backup URI %q", raw)
	}
	dsID, bType, bID, tsRaw := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2]), strings.TrimSpace(parts[3])
	if dsID == "" || bType == "" || bID == "" || tsRaw == "" {
		return pbsParsedRef{}, fmt.Errorf("incomplete PBS backup URI %q", raw)
	}
	var unixTS int64
	var isoTS string
	if sec, err := strconv.ParseInt(tsRaw, 10, 64); err == nil && sec > 0 {
		unixTS = sec
		isoTS = time.Unix(sec, 0).UTC().Format(time.RFC3339)
	} else if t, terr := time.Parse(time.RFC3339, tsRaw); terr == nil {
		unixTS = t.UTC().Unix()
		isoTS = t.UTC().Format(time.RFC3339)
	} else {
		return pbsParsedRef{}, fmt.Errorf("invalid PBS snapshot timestamp %q", tsRaw)
	}
	return pbsParsedRef{
		DatastoreID: dsID,
		BackupType:  bType,
		BackupID:    bID,
		BackupTime:  unixTS,
		SnapRef:     fmt.Sprintf("%s/%s/%s", bType, bID, isoTS),
	}, nil
}

func buildPBSClientEnv(secret, fingerprint string) []string {
	return pbsclient.BuildEnv(secret, fingerprint)
}

func (m *Manager) resolvePBSRepoParams(dsID string) (VMDatastore, string, string, error) {
	m.mu.RLock()
	ds := m.datastores[dsID]
	secret := m.secrets.PBSSecrets[dsID]
	m.mu.RUnlock()
	if ds == nil || ds.Type != "pbs" {
		return VMDatastore{}, "", "", fmt.Errorf("PBS datastore %q not found", dsID)
	}
	repoSpec, err := providers.BuildPBSRepositorySpec(toRemotePBSConfig(*ds))
	if err != nil {
		return VMDatastore{}, "", "", err
	}
	return *ds, repoSpec, secret, nil
}

func runPBSRestoreBlob(ctx context.Context, bin, snapRef, archiveFile, repoSpec, ns, secret, fingerprint string) (string, error) {
	args := []string{"restore", snapRef, archiveFile, "-", "--repository", repoSpec}
	if strings.TrimSpace(ns) != "" {
		args = append(args, "--ns", strings.TrimSpace(ns))
	}
	res, err := sysexec.RunInDir(ctx, 30*time.Second, "", buildPBSClientEnv(secret, fingerprint), nil, bin, args...)
	if err != nil {
		return "", fmt.Errorf("pbs restore %s: %w", archiveFile, err)
	}
	return res.Stdout, nil
}

func (m *Manager) inspectPBSBackupArchive(ctx context.Context, pbsURI string) (*VMAInspectResult, error) {
	ref, err := parsePBSBackupURI(pbsURI)
	if err != nil {
		return nil, err
	}
	bin, err := m.EnsurePBSClient(ctx)
	if err != nil {
		return nil, err
	}
	ds, repoSpec, secret, err := m.resolvePBSRepoParams(ref.DatastoreID)
	if err != nil {
		return nil, err
	}

	idxText, err := runPBSRestoreBlob(ctx, bin, ref.SnapRef, "index.json.blob", repoSpec, ds.PBSNamespace, secret, ds.PBSFingerprint)
	if err != nil {
		return nil, err
	}
	var manifest pbsIndexManifest
	if err := json.Unmarshal([]byte(idxText), &manifest); err != nil {
		return nil, fmt.Errorf("parse PBS index.json.blob: %w", err)
	}

	hasFile := func(name string) bool {
		for _, f := range manifest.Files {
			if f.Filename == name {
				return true
			}
		}
		return false
	}

	configs := make(map[string]string)
	if hasFile("qemu-server.conf.blob") {
		if qsConf, qerr := runPBSRestoreBlob(ctx, bin, ref.SnapRef, "qemu-server.conf.blob", repoSpec, ds.PBSNamespace, secret, ds.PBSFingerprint); qerr == nil {
			configs["qemu-server.conf"] = qsConf
		}
	}
	if hasFile("puq-vm.conf.blob") {
		if puqJSON, perr := runPBSRestoreBlob(ctx, bin, ref.SnapRef, "puq-vm.conf.blob", repoSpec, ds.PBSNamespace, secret, ds.PBSFingerprint); perr == nil {
			configs["puq-vm.json"] = puqJSON
		}
	} else if hasFile("puq-vm.json.blob") {
		if puqJSON, perr := runPBSRestoreBlob(ctx, bin, ref.SnapRef, "puq-vm.json.blob", repoSpec, ds.PBSNamespace, secret, ds.PBSFingerprint); perr == nil {
			configs["puq-vm.json"] = puqJSON
		}
	}

	var parsedVM *VMConfig
	if rawJSON, ok := configs["puq-vm.json"]; ok && strings.TrimSpace(rawJSON) != "" {
		var cfg VMConfig
		if json.Unmarshal([]byte(rawJSON), &cfg) == nil && cfg.Name != "" {
			parsedVM = &cfg
		}
	}
	if parsedVM == nil {
		if qsConf, ok := configs["qemu-server.conf"]; ok {
			parsedVM = ParseProxmoxVMConf(qsConf, "")
		}
	}

	var devices []VMADeviceInfo
	devIdx := 1
	for _, f := range manifest.Files {
		if strings.HasSuffix(f.Filename, ".img.fidx") {
			devices = append(devices, VMADeviceInfo{
				DevID: devIdx,
				Name:  strings.TrimSuffix(f.Filename, ".img.fidx"),
				Size:  f.Size,
			})
			devIdx++
		}
	}

	return &VMAInspectResult{
		Version:   1,
		CreatedAt: ref.BackupTime,
		Configs:   configs,
		Devices:   devices,
		ParsedVM:  parsedVM,
	}, nil
}

func filterPBSArchivedDisks(files []pbsIndexFile, confText string, origDisks []VMDisk) []pbsDiskRestoreTarget {
	slotByDrive := make(map[string]string)
	for _, line := range strings.Split(confText, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#qmdump#map:") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(line, "#qmdump#map:"), ":")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			slotByDrive[parts[1]] = parts[0]
		}
	}

	diskByID := make(map[string]VMDisk, len(origDisks))
	for _, d := range origDisks {
		diskByID[d.ID] = d
	}

	var out []pbsDiskRestoreTarget
	for _, f := range files {
		if !strings.HasSuffix(f.Filename, ".img.fidx") {
			continue
		}
		driveName := strings.TrimSuffix(f.Filename, ".img.fidx")
		slot := slotByDrive[driveName]
		if slot == "" {
			slot = strings.TrimPrefix(driveName, "drive-")
		}
		lowSlot := strings.ToLower(slot)
		if lowSlot == "efidisk0" || strings.HasPrefix(lowSlot, "tpmstate") {
			continue
		}

		spec, ok := diskByID[slot]
		if !ok {
			ctrl := "virtio-scsi-single"
			switch {
			case strings.HasPrefix(lowSlot, "virtio"):
				ctrl = "virtio-blk"
			case strings.HasPrefix(lowSlot, "sata"):
				ctrl = "sata"
			case strings.HasPrefix(lowSlot, "ide"):
				ctrl = "ide"
			}
			spec = VMDisk{
				ID:         slot,
				Format:     "qcow2",
				Controller: ctrl,
				Backup:     true,
			}
		}
		spec.Format = "qcow2"
		out = append(out, pbsDiskRestoreTarget{
			ArchiveName: f.Filename,
			Slot:        slot,
			Size:        f.Size,
			Spec:        spec,
		})
	}
	return out
}

func remapMissingBridges(nics []VMNIC, available []VMBridge) []VMNIC {
	if len(nics) == 0 {
		return nics
	}
	valid := make(map[string]bool, len(available))
	for _, br := range available {
		valid[br.Name] = true
	}
	fallback := ""
	if len(available) > 0 {
		fallback = available[0].Name
	}
	out := make([]VMNIC, len(nics))
	for i, nic := range nics {
		cp := nic
		if cp.Bridge != "" && !valid[cp.Bridge] {
			if fallback != "" {
				cp.Bridge = fallback
			} else {
				cp.Bridge = ""
				cp.Disconnected = true
			}
		}
		out[i] = cp
	}
	return out
}

func (m *Manager) restorePBSBackupInternal(ctx context.Context, opID, pbsURI, targetVMUUID, storageID, nameOverride string, startAfter bool, actor string) (*VMConfig, error) {
	ref, err := parsePBSBackupURI(pbsURI)
	if err != nil {
		return nil, err
	}
	targetVMUUID = strings.ToLower(strings.TrimSpace(targetVMUUID))
	updateProg := func(phase string, pct float64, line string) {
		if opID != "" {
			m.updateOperation(opID, phase, pct, -1, -1, -1, -1, line)
		}
	}

	updateProg("Checking PBS client", 3, "Preparing proxmox-backup-client...")
	bin, err := m.EnsurePBSClient(ctx)
	if err != nil {
		return nil, err
	}
	ds, repoSpec, secret, err := m.resolvePBSRepoParams(ref.DatastoreID)
	if err != nil {
		return nil, err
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

	updateProg("Inspecting PBS snapshot", 8, "Reading snapshot manifest and VM config...")
	inspRes, err := m.inspectPBSBackupArchive(ctx, pbsURI)
	if err != nil {
		return nil, err
	}
	idxText, err := runPBSRestoreBlob(ctx, bin, ref.SnapRef, "index.json.blob", repoSpec, ds.PBSNamespace, secret, ds.PBSFingerprint)
	if err != nil {
		return nil, err
	}
	var manifest pbsIndexManifest
	if err := json.Unmarshal([]byte(idxText), &manifest); err != nil {
		return nil, fmt.Errorf("parse PBS index.json.blob: %w", err)
	}

	var baseCfg VMConfig
	if inspRes.ParsedVM != nil {
		baseCfg = *inspRes.ParsedVM
	} else {
		baseCfg = VMConfig{
			Name: "pbs-restored-" + ref.BackupID,
			Hardware: VMHardware{
				Sockets: 1, Cores: 2, CPUType: "host", MemoryMB: 2048,
				BIOS: "ovmf", Machine: "q35", Display: VMDisplay{Type: "std", VRAMMB: 16}, SCSIHW: "virtio-scsi-single",
			},
		}
	}
	if ov := strings.TrimSpace(nameOverride); ov != "" {
		baseCfg.Name = ov
	}
	if strings.TrimSpace(baseCfg.Name) == "" {
		baseCfg.Name = "pbs-restored-" + ref.BackupID
	}
	if baseCfg.Hardware.Display.Type == "" {
		baseCfg.Hardware.Display.Type = "std"
	}

	// Resolve target images datastore
	resolvedStorage := strings.TrimSpace(storageID)
	if resolvedStorage == "" {
		m.mu.RLock()
		if m.settings.DefaultStorageID != "" {
			if tds := m.datastores[m.settings.DefaultStorageID]; tds != nil && tds.Enabled && tds.Type != "pbs" && datastoreAllowsContent(tds, "images") {
				resolvedStorage = tds.ID
			}
		}
		if resolvedStorage == "" {
			for _, tds := range m.datastores {
				if tds.Enabled && tds.Path != "" && tds.Type != "pbs" && datastoreAllowsContent(tds, "images") {
					resolvedStorage = tds.ID
					break
				}
			}
		}
		m.mu.RUnlock()
	}
	if resolvedStorage == "" {
		return nil, errors.New("no enabled VM image datastore available for PBS restore")
	}
	baseCfg.StorageID = resolvedStorage
	baseCfg.Hardware.Networks = remapMissingBridges(baseCfg.Hardware.Networks, m.ListBridges())

	diskTargets := filterPBSArchivedDisks(manifest.Files, inspRes.Configs["qemu-server.conf"], baseCfg.Hardware.Disks)
	baseCfg.Hardware.Disks = nil
	baseCfg.Hardware.UnusedDisks = nil
	baseCfg.Snapshots = nil
	baseCfg.Lock = "restore"

	var targetCfg *VMConfig
	createdNewVM := false
	if !restoringExisting {
		baseCfg.UUID = targetVMUUID
		baseCfg.VMID = 0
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
		cp.StorageID = resolvedStorage
		cp.PathMode = "datastore"
		cp.VMDirRel = fmt.Sprintf("vms/%s", cp.UUID)
		cp.CustomDir = ""
		targetCfg = &cp
		m.mu.Unlock()
	}

	m.mu.RLock()
	vmDir, dirErr := m.resolveVMDirLocked(targetCfg)
	onBtrfs := false
	if tds := m.datastores[targetCfg.StorageID]; tds != nil && tds.Type == "local_btrfs" {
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

	totalDisks := len(diskTargets)
	for i, dt := range diskTargets {
		if ctx.Err() != nil {
			cleanupFailedRestore()
			return nil, ctx.Err()
		}
		diskSpec := dt.Spec
		diskSpec.StorageID = targetCfg.StorageID
		diskUUID, fileName := newUniqueDiskFileName(diskSpec.Format)
		diskSpec.DiskUUID = diskUUID
		diskSpec.VolumeRef = filepath.Join(targetCfg.VMDirRel, "disks", fileName)
		diskSpec.CustomPath = ""
		dstPath := filepath.Join(vmDir, "disks", fileName)
		_ = os.MkdirAll(filepath.Dir(dstPath), 0o750)

		rawTmp := filepath.Join(vmDir, "disks", ".pbs-restore-"+dt.Slot+"-"+newShortID("r")+".raw")
		basePct := 15.0 + (float64(i)/float64(max(1, totalDisks)))*75.0
		updateProg(fmt.Sprintf("Downloading %s from PBS (%d/%d)", dt.Slot, i+1, totalDisks), basePct, dt.ArchiveName)

		args := []string{"restore", ref.SnapRef, dt.ArchiveName, rawTmp, "--repository", repoSpec}
		if strings.TrimSpace(ds.PBSNamespace) != "" {
			args = append(args, "--ns", strings.TrimSpace(ds.PBSNamespace))
		}
		if _, rerr := sysexec.RunInDir(ctx, 2*time.Hour, "", buildPBSClientEnv(secret, ds.PBSFingerprint), nil, bin, args...); rerr != nil {
			_ = os.Remove(rawTmp)
			cleanupFailedRestore()
			return nil, fmt.Errorf("restore %s from PBS: %w", dt.ArchiveName, rerr)
		}

		updateProg(fmt.Sprintf("Converting %s to qcow2", dt.Slot), basePct+35.0/float64(max(1, totalDisks)), fileName)
		out, cerr := exec.CommandContext(ctx, "qemu-img", "convert", "-f", "raw", "-O", "qcow2", rawTmp, dstPath).CombinedOutput()
		_ = os.Remove(rawTmp)
		if cerr != nil {
			cleanupFailedRestore()
			return nil, fmt.Errorf("convert PBS disk %s: %w (%s)", dt.Slot, cerr, strings.TrimSpace(string(out)))
		}
		restoredDiskPaths = append(restoredDiskPaths, dstPath)
		if info, ierr := inspectDiskImageFile(dstPath); ierr == nil && info.VirtualSize > 0 {
			diskSpec.SizeBytes = info.VirtualSize
		} else if dt.Size > 0 {
			diskSpec.SizeBytes = dt.Size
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
		if serr := m.StartVM(ctx, outCfg.UUID, actor); serr != nil {
			m.appendLog("Warning", actor, outCfg.UUID, fmt.Sprintf("Restored VM %q from PBS, but auto-start failed: %v", outCfg.Name, serr))
		}
	}
	m.appendLog("Information", actor, outCfg.UUID, fmt.Sprintf("Restored VM %q from PBS snapshot %s.", outCfg.Name, ref.SnapRef))
	return outCfg, nil
}

func (m *Manager) createVMPBSBackupInternal(
	ctx context.Context,
	cfgCopy *VMConfig,
	vmDir string,
	diskPaths map[string]string,
	targetDS VMDatastore,
	mode string,
	notes string,
	protected bool,
	actor string,
	forcedFileName string,
	onProgress func(phase string, pct float64),
) (VMBackupRecord, error) {
	if strings.TrimSpace(notes) == "" {
		notes = cfgCopy.Name
	}
	if onProgress != nil {
		onProgress("Checking PBS client", 5)
	}
	bin, err := m.EnsurePBSClient(ctx)
	if err != nil {
		return VMBackupRecord{}, err
	}
	repoSpec, err := providers.BuildPBSRepositorySpec(toRemotePBSConfig(targetDS))
	if err != nil {
		return VMBackupRecord{}, err
	}
	m.mu.RLock()
	secret := m.secrets.PBSSecrets[targetDS.ID]
	m.mu.RUnlock()

	if onProgress != nil {
		onProgress("Staging VM disks", 15)
	}
	stageDir, stageCleanup, err := m.prepareBackupStageDir("", vmDir, "")
	if err != nil {
		return VMBackupRecord{}, err
	}
	defer stageCleanup()

	m.runMu.RLock()
	rs := m.running[cfgCopy.UUID]
	m.runMu.RUnlock()

	stagedDisks := make(map[string]string, len(diskPaths))
	if rs != nil {
		switch mode {
		case "stop":
			_ = m.shutdownVMInternal(ctx, cfgCopy.UUID, false, actor)
			time.Sleep(2 * time.Second)
			for id, src := range diskPaths {
				stagedDisks[id] = src
			}
		default:
			qgaSock := filepath.Join(m.vmRunDir(cfgCopy.UUID), "qga.sock")
			qgaFrozen := false
			qmpPaused := false
			thawAll := func() {
				thawCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if qmpPaused && rs.QMP != nil {
					_, _ = rs.QMP.Execute(thawCtx, "cont", nil)
					qmpPaused = false
				}
				if qgaFrozen {
					_ = QGAFSThaw(thawCtx, qgaSock)
					qgaFrozen = false
				}
			}
			defer thawAll()
			if cfgCopy.Options.GuestAgent.Enabled {
				if QGAFSFreeze(ctx, qgaSock) == nil {
					qgaFrozen = true
				}
			}
			if rs.QMP != nil {
				if _, serr := rs.QMP.Execute(ctx, "stop", nil); serr != nil {
					return VMBackupRecord{}, fmt.Errorf("QMP stop for PBS backup: %w", serr)
				}
				qmpPaused = true
			}
			for id, src := range diskPaths {
				dst := filepath.Join(stageDir, "stage-"+id+"-"+filepath.Base(src))
				if out, cerr := exec.CommandContext(ctx, "cp", "--reflink=auto", "-f", src, dst).CombinedOutput(); cerr != nil {
					return VMBackupRecord{}, fmt.Errorf("stage disk %s: %w (%s)", id, cerr, strings.TrimSpace(string(out)))
				}
				stagedDisks[id] = dst
			}
			thawAll()
		}
	} else {
		for id, src := range diskPaths {
			stagedDisks[id] = src
		}
	}

	rawScratchDir := filepath.Join(stageDir, "pbs-upload")
	if err := os.MkdirAll(rawScratchDir, 0o750); err != nil {
		return VMBackupRecord{}, err
	}

	confPath := filepath.Join(rawScratchDir, "qemu-server.conf")
	if err := os.WriteFile(confPath, []byte(GenerateProxmoxVMConf(cfgCopy)), 0o640); err != nil {
		return VMBackupRecord{}, err
	}
	jsonBytes, _ := json.MarshalIndent(cfgCopy, "", "  ")
	jsonPath := filepath.Join(rawScratchDir, "puq-vm.json")
	if err := os.WriteFile(jsonPath, jsonBytes, 0o640); err != nil {
		return VMBackupRecord{}, err
	}

	backupID := pbsBackupIDForVM(cfgCopy.UUID)

	args := []string{
		"backup",
		"qemu-server.conf:" + confPath,
		"puq-vm.conf:" + jsonPath,
	}

	var totalBytes uint64
	for _, d := range cfgCopy.Hardware.Disks {
		if !d.Backup {
			continue
		}
		src := stagedDisks[d.ID]
		if src == "" {
			continue
		}
		if onProgress != nil {
			onProgress("Preparing disk "+d.ID, 35)
		}
		rawDisk := filepath.Join(rawScratchDir, "drive-"+d.ID+".img")
		if strings.EqualFold(d.Format, "raw") {
			if out, cerr := exec.CommandContext(ctx, "cp", "--reflink=auto", "-f", src, rawDisk).CombinedOutput(); cerr != nil {
				return VMBackupRecord{}, fmt.Errorf("prepare raw disk %s: %w (%s)", d.ID, cerr, strings.TrimSpace(string(out)))
			}
		} else {
			if out, cerr := exec.CommandContext(ctx, "qemu-img", "convert", "-O", "raw", src, rawDisk).CombinedOutput(); cerr != nil {
				return VMBackupRecord{}, fmt.Errorf("convert disk %s to raw for PBS: %w (%s)", d.ID, cerr, strings.TrimSpace(string(out)))
			}
		}
		if st, serr := os.Stat(rawDisk); serr == nil {
			totalBytes += uint64(st.Size())
		}
		args = append(args, fmt.Sprintf("drive-%s.img:%s", d.ID, rawDisk))
	}

	nowTS := time.Now().UTC().Unix()
	if strings.HasPrefix(forcedFileName, "vm/"+backupID+"-") {
		if parsedTS, perr := strconv.ParseInt(strings.TrimPrefix(forcedFileName, "vm/"+backupID+"-"), 10, 64); perr == nil && parsedTS > 0 {
			nowTS = parsedTS
		}
	}
	args = append(args,
		"--repository", repoSpec,
		"--backup-type", "vm",
		"--backup-id", backupID,
		"--backup-time", strconv.FormatInt(nowTS, 10),
		"--crypt-mode", "none",
	)
	if strings.TrimSpace(targetDS.PBSNamespace) != "" {
		args = append(args, "--ns", strings.TrimSpace(targetDS.PBSNamespace))
	}

	if onProgress != nil {
		onProgress("Uploading chunks to PBS", 60)
	}
	if _, berr := sysexec.RunInDir(ctx, 2*time.Hour, "", buildPBSClientEnv(secret, targetDS.PBSFingerprint), nil, bin, args...); berr != nil {
		return VMBackupRecord{}, fmt.Errorf("proxmox-backup-client backup: %w", berr)
	}

	snapRef := fmt.Sprintf("vm/%s/%s", backupID, time.Unix(nowTS, 0).UTC().Format(time.RFC3339))
	if strings.TrimSpace(notes) != "" {
		noteArgs := []string{"snapshot", "notes", "update", snapRef, strings.TrimSpace(notes), "--repository", repoSpec}
		if strings.TrimSpace(targetDS.PBSNamespace) != "" {
			noteArgs = append(noteArgs, "--ns", strings.TrimSpace(targetDS.PBSNamespace))
		}
		_, _ = sysexec.RunInDir(ctx, 15*time.Second, "", buildPBSClientEnv(secret, targetDS.PBSFingerprint), nil, bin, noteArgs...)
	}
	if protected {
		protArgs := []string{"snapshot", "protected", "update", snapRef, "true", "--repository", repoSpec}
		if strings.TrimSpace(targetDS.PBSNamespace) != "" {
			protArgs = append(protArgs, "--ns", strings.TrimSpace(targetDS.PBSNamespace))
		}
		_, _ = sysexec.RunInDir(ctx, 15*time.Second, "", buildPBSClientEnv(secret, targetDS.PBSFingerprint), nil, bin, protArgs...)
	}

	m.appendLog("Information", actor, cfgCopy.UUID, fmt.Sprintf("Backed up VM %q to PBS datastore %s (vm/%s).", cfgCopy.Name, targetDS.Name, backupID))
	return VMBackupRecord{
		ID:          fmt.Sprintf("pbs-%s-%s-%d", targetDS.ID, backupID, nowTS),
		NodeID:      m.nodeID,
		NodeName:    m.nodeID,
		VMUUID:      cfgCopy.UUID,
		VMName:      cfgCopy.Name,
		VMExists:    true,
		StorageID:   targetDS.ID,
		StorageName: targetDS.Name,
		StorageType: "pbs",
		FileName:    fmt.Sprintf("vm/%s-%d", backupID, nowTS),
		FilePath:    fmt.Sprintf("pbs://%s/vm/%s/%d", targetDS.ID, backupID, nowTS),
		SizeBytes:   totalBytes,
		Format:      "pbs",
		Protected:   protected,
		Notes:       strings.TrimSpace(notes),
		CreatedAt:   time.Unix(nowTS, 0).UTC().Format(time.RFC3339),
	}, nil
}

func pbsBackupIDForVM(vmUUID string) string {
	return "puq-" + shortVMUUID(vmUUID)
}

func (m *Manager) setPBSBackupProtected(ctx context.Context, pbsURI string, protected bool, actor string) error {
	ref, err := parsePBSBackupURI(pbsURI)
	if err != nil {
		return err
	}
	bin, err := m.EnsurePBSClient(ctx)
	if err != nil {
		return err
	}
	ds, repoSpec, secret, err := m.resolvePBSRepoParams(ref.DatastoreID)
	if err != nil {
		return err
	}
	val := "false"
	if protected {
		val = "true"
	}
	args := []string{"snapshot", "protected", "update", ref.SnapRef, val, "--repository", repoSpec}
	if strings.TrimSpace(ds.PBSNamespace) != "" {
		args = append(args, "--ns", strings.TrimSpace(ds.PBSNamespace))
	}
	if _, uerr := sysexec.RunInDir(ctx, 20*time.Second, "", buildPBSClientEnv(secret, ds.PBSFingerprint), nil, bin, args...); uerr != nil {
		return fmt.Errorf("update PBS snapshot protection %s: %w", ref.SnapRef, uerr)
	}
	m.appendLog("Information", actor, "", fmt.Sprintf("Updated protection=%v on PBS snapshot %s.", protected, ref.SnapRef))
	return nil
}

func (m *Manager) setPBSBackupNotes(ctx context.Context, pbsURI, notes, actor string) error {
	ref, err := parsePBSBackupURI(pbsURI)
	if err != nil {
		return err
	}
	bin, err := m.EnsurePBSClient(ctx)
	if err != nil {
		return err
	}
	ds, repoSpec, secret, err := m.resolvePBSRepoParams(ref.DatastoreID)
	if err != nil {
		return err
	}
	args := []string{"snapshot", "notes", "update", ref.SnapRef, strings.TrimSpace(notes), "--repository", repoSpec}
	if strings.TrimSpace(ds.PBSNamespace) != "" {
		args = append(args, "--ns", strings.TrimSpace(ds.PBSNamespace))
	}
	if _, uerr := sysexec.RunInDir(ctx, 20*time.Second, "", buildPBSClientEnv(secret, ds.PBSFingerprint), nil, bin, args...); uerr != nil {
		return fmt.Errorf("update PBS snapshot notes %s: %w", ref.SnapRef, uerr)
	}
	m.appendLog("Information", actor, "", fmt.Sprintf("Updated notes on PBS snapshot %s.", ref.SnapRef))
	return nil
}

func (m *Manager) deletePBSBackup(ctx context.Context, pbsURI, actor string) error {
	ref, err := parsePBSBackupURI(pbsURI)
	if err != nil {
		return err
	}
	bin, err := m.EnsurePBSClient(ctx)
	if err != nil {
		return err
	}
	ds, repoSpec, secret, err := m.resolvePBSRepoParams(ref.DatastoreID)
	if err != nil {
		return err
	}
	args := []string{"snapshot", "forget", ref.SnapRef, "--repository", repoSpec}
	if strings.TrimSpace(ds.PBSNamespace) != "" {
		args = append(args, "--ns", strings.TrimSpace(ds.PBSNamespace))
	}
	if _, ferr := sysexec.RunInDir(ctx, 30*time.Second, "", buildPBSClientEnv(secret, ds.PBSFingerprint), nil, bin, args...); ferr != nil {
		return fmt.Errorf("forget PBS snapshot %s: %w", ref.SnapRef, ferr)
	}
	m.appendLog("Information", actor, "", fmt.Sprintf("Deleted PBS snapshot %s from %s.", ref.SnapRef, ds.Name))
	return nil
}
