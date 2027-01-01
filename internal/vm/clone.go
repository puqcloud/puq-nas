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
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

// CloneVMRequest configures full or linked virtual machine cloning (stopped or running).
type CloneVMRequest struct {
	Name            string `json:"name"`
	TargetStorageID string `json:"target_storage_id,omitempty"`
	Mode            string `json:"mode,omitempty"`        // "" / "full" | "linked"
	PoolID          string `json:"pool_id,omitempty"`
	DiskFormat      string `json:"disk_format,omitempty"` // "" / "same" | "qcow2" | "raw"
	RegenerateMACs  *bool  `json:"regenerate_macs,omitempty"`
	StartAfter      bool   `json:"start_after,omitempty"`
	Async           bool   `json:"async,omitempty"`
}

// CloneVM duplicates a VM (stopped or running) synchronously inside a tracked VMOperation.
func (m *Manager) CloneVM(ctx context.Context, vmUUID, newName, targetStorageID, actor string) (*VMConfig, error) {
	return m.CloneVMWithOptions(ctx, vmUUID, CloneVMRequest{
		Name:            newName,
		TargetStorageID: targetStorageID,
	}, actor)
}

// CloneVMWithOptions duplicates a VM synchronously with full options inside a tracked VMOperation.
func (m *Manager) CloneVMWithOptions(ctx context.Context, vmUUID string, req CloneVMRequest, actor string) (*VMConfig, error) {
	targetStorageID, vmName, err := m.prepareCloneValidation(vmUUID, &req)
	if err != nil {
		return nil, err
	}
	var out *VMConfig
	_, err = m.runTrackedSync("vm_clone", fmt.Sprintf("Clone %q", vmName), "clone", targetStorageID, "vm", vmUUID, targetStorageID, vmUUID, vmName, actor, func(opID string) (string, error) {
		cloned, cerr := m.executeCloneVM(ctx, opID, vmUUID, req, actor)
		if cerr != nil {
			return "", cerr
		}
		out = cloned
		return fmt.Sprintf("Cloned to %q", cloned.Name), nil
	})
	return out, err
}

// StartCloneVMOperation launches a full VM clone asynchronously in the unified VMOperation queue.
func (m *Manager) StartCloneVMOperation(vmUUID string, req CloneVMRequest, actor string) (*VMOperation, error) {
	targetStorageID, vmName, err := m.prepareCloneValidation(vmUUID, &req)
	if err != nil {
		return nil, err
	}
	op, bgCtx := m.startOperationWithTarget("vm_clone", fmt.Sprintf("Clone %q", vmName), "clone", targetStorageID, "vm", vmUUID, targetStorageID, vmUUID, vmName, actor, true)
	go func() {
		cloned, cerr := m.executeCloneVM(bgCtx, op.ID, vmUUID, req, actor)
		if cerr != nil {
			if errors.Is(cerr, context.Canceled) || bgCtx.Err() != nil {
				m.finishOperation(op.ID, "cancelled", "", "cancelled by user")
			} else {
				m.finishOperation(op.ID, "failed", "", cerr.Error())
			}
			return
		}
		m.updateOperation(op.ID, "Completed", 100, -1, -1, -1, 0, fmt.Sprintf("Cloned to %q", cloned.Name))
		m.finishOperation(op.ID, "completed", fmt.Sprintf("Cloned to %q", cloned.Name), "")
	}()
	return op, nil
}

func (m *Manager) prepareCloneValidation(vmUUID string, req *CloneVMRequest) (string, string, error) {
	reqFmt := strings.ToLower(strings.TrimSpace(req.DiskFormat))
	if reqFmt != "" && reqFmt != "same" && reqFmt != "qcow2" && reqFmt != "raw" {
		return "", "", fmt.Errorf("unsupported disk_format %q (expected same, qcow2, or raw)", req.DiskFormat)
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "" && mode != "full" && mode != "linked" {
		return "", "", fmt.Errorf("unsupported clone mode %q (expected full or linked)", req.Mode)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	src, ok := m.vms[vmUUID]
	if !ok || src == nil {
		return "", "", fmt.Errorf("VM %s not found", vmUUID)
	}
	if mode == "linked" {
		if !src.Template {
			return "", "", errors.New("linked clone requires the source VM to be converted to a Template first")
		}
		for _, d := range src.Hardware.Disks {
			if strings.ToLower(strings.TrimSpace(d.Format)) == "raw" {
				return "", "", fmt.Errorf("linked clone requires qcow2 disks (disk %s is raw)", d.ID)
			}
		}
	}
	poolID := strings.TrimSpace(req.PoolID)
	if poolID == "" {
		poolID = src.PoolID
	}
	if poolID != "" {
		if err := m.validatePoolQuotaLocked(poolID, "", 1, max(1, src.Hardware.Sockets)*max(1, src.Hardware.Cores), src.Hardware.MemoryMB, totalVMDiskBytes(src)); err != nil {
			return "", "", err
		}
	}
	if err := m.checkVMEditAllowedLocked(src); err != nil {
		return "", "", err
	}
	targetSID := strings.TrimSpace(req.TargetStorageID)
	if targetSID == "" {
		targetSID = src.StorageID
	}
	ds := m.datastores[targetSID]
	if ds == nil || !ds.Enabled || !ds.Mounted || ds.Path == "" {
		return "", "", errors.New("target storage not found or offline")
	}
	if ds.Type == "pbs" {
		return "", "", errors.New("cannot clone a VM to a PBS backup repository")
	}
	if !datastoreAllowsContent(ds, "images") {
		return "", "", fmt.Errorf("target storage %q does not allow VM disk images", ds.Name)
	}
	req.TargetStorageID = targetSID
	return targetSID, src.Name, nil
}

func copyTPMStateDir(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.Name()
		if name == ".lock" || strings.HasSuffix(name, ".sock") || strings.HasPrefix(name, ".tmp-fw-") {
			continue
		}
		srcPath := filepath.Join(srcDir, name)
		dstPath := filepath.Join(dstDir, name)
		if ent.IsDir() {
			if err := copyTPMStateDir(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if err := copyFileRegular(srcPath, dstPath); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) executeCloneVM(ctx context.Context, opID, srcUUID string, req CloneVMRequest, actor string) (*VMConfig, error) {
	if opID != "" {
		m.updateOperation(opID, "Preparing VM clone", 5, -1, -1, -1, -1, "")
	}

	m.mu.Lock()
	src, ok := m.vms[srcUUID]
	if !ok || src == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("VM %s not found", srcUUID)
	}
	if err := m.checkVMEditAllowedExceptOpLocked(src, opID); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	src.Lock = "cloning"
	srcName := src.Name
	srcDir, _ := m.resolveVMDirLocked(src)
	srcPass := m.secrets.CloudInitPasswords[srcUUID]
	cloneCfg := cloneVMConfig(src)
	srcDisks := make(map[string]string, len(src.Hardware.Disks))
	for _, d := range src.Hardware.Disks {
		if dp, derr := m.resolveDiskHostPathLocked(src, d); derr == nil {
			srcDisks[d.ID] = dp
		}
	}
	targetSID := strings.TrimSpace(req.TargetStorageID)
	if targetSID == "" {
		targetSID = cloneCfg.StorageID
	}
	targetDS := m.datastores[targetSID]
	targetBtrfs := targetDS != nil && targetDS.Type == "local_btrfs"
	srcDS := m.datastores[cloneCfg.StorageID]
	srcBtrfs := srcDS != nil && srcDS.Type == "local_btrfs"
	sameStorage := cloneCfg.StorageID == targetSID
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		if cur := m.vms[srcUUID]; cur != nil && cur.Lock == "cloning" {
			cur.Lock = ""
		}
		m.mu.Unlock()
	}()

	m.syncRuntimeFirmwareState(srcUUID)

	newName := strings.TrimSpace(req.Name)
	if newName == "" {
		newName = cloneCfg.Name + "-clone"
	}
	cloneCfg.VMID = 0
	cloneCfg.UUID = ""
	cloneCfg.Name = newName
	cloneCfg.Template = false
	isLinked := strings.EqualFold(strings.TrimSpace(req.Mode), "linked")
	if isLinked {
		cloneCfg.TemplateParentUUID = srcUUID
	} else {
		cloneCfg.TemplateParentUUID = ""
	}
	if strings.TrimSpace(req.PoolID) != "" {
		cloneCfg.PoolID = strings.TrimSpace(req.PoolID)
	}
	cloneCfg.Snapshots = nil
	cloneCfg.VMDirRel = ""
	cloneCfg.StorageID = targetSID
	if targetDS != nil {
		cloneCfg.StorageGroup = targetDS.StorageGroup
	}
	cloneCfg.Options.SMBIOS.UUID = ""
	cloneCfg.Options.Protection = false
	cloneCfg.Lock = "cloning"
	if cloneCfg.Hardware.EFIDisk != nil {
		cloneCfg.Hardware.EFIDisk.StorageID = targetSID
	}
	if cloneCfg.Hardware.TPM != nil {
		cloneCfg.Hardware.TPM.StorageID = targetSID
	}
	if cloneCfg.Hardware.CloudInit != nil {
		cloneCfg.Hardware.CloudInit.StorageID = targetSID
		if cloneCfg.Hardware.CloudInit.Hostname == srcName {
			cloneCfg.Hardware.CloudInit.Hostname = newName
		}
	}
	regenMAC := req.RegenerateMACs == nil || *req.RegenerateMACs
	if regenMAC {
		for i := range cloneCfg.Hardware.Networks {
			cloneCfg.Hardware.Networks[i].MAC = GenerateMAC()
		}
	}

	origDisks := append([]VMDisk(nil), cloneCfg.Hardware.Disks...)
	cloneCfg.Hardware.Disks = nil
	cloneCfg.Hardware.UnusedDisks = nil

	created, err := m.CreateVM(ctx, *cloneCfg, actor)
	if err != nil {
		return nil, err
	}

	if opID != "" {
		m.opMu.Lock()
		if curOp := m.operations[opID]; curOp != nil {
			curOp.VMUUID = created.UUID
			curOp.VMName = created.Name
			curOp.TargetID = srcUUID
		}
		m.opMu.Unlock()
	}

	m.mu.RLock()
	newVMDir, _ := m.resolveVMDirLocked(created)
	m.mu.RUnlock()

	cleanupFailedClone := func() {
		m.mu.Lock()
		if cur := m.vms[created.UUID]; cur != nil {
			cur.Lock = ""
		}
		delete(m.vms, created.UUID)
		delete(m.secrets.CloudInitPasswords, created.UUID)
		vmsCopy := cloneVMsMap(m.vms)
		secCopy := m.secrets
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.SaveSecrets(secCopy)
		if newVMDir != "" {
			if exec.Command("btrfs", "subvolume", "delete", newVMDir).Run() != nil {
				_ = os.RemoveAll(newVMDir)
			}
		}
	}

	if srcDir != "" && newVMDir != "" {
		efiSrc := filepath.Join(srcDir, "efivars.fd")
		if fi, serr := os.Stat(efiSrc); serr == nil && !fi.IsDir() {
			if cerr := copyFileRegular(efiSrc, filepath.Join(newVMDir, "efivars.fd")); cerr != nil {
				_ = os.RemoveAll(newVMDir)
				return nil, fmt.Errorf("copy efivars.fd: %w", cerr)
			}
		}
		_ = copyTPMStateDir(filepath.Join(srcDir, "tpm"), filepath.Join(newVMDir, "tpm"))
	}
	if srcPass != "" {
		m.mu.Lock()
		m.secrets.CloudInitPasswords[created.UUID] = srcPass
		secCopy := m.secrets
		m.mu.Unlock()
		_ = m.store.SaveSecrets(secCopy)
	}
	if created.Hardware.CloudInit != nil && created.Hardware.CloudInit.Enabled && newVMDir != "" {
		_, _ = m.EnsureCloudInitISO(created, newVMDir)
	}

	reqFmt := strings.ToLower(strings.TrimSpace(req.DiskFormat))
	if reqFmt == "same" {
		reqFmt = ""
	}
	totalDisks := len(origDisks)
	for i, d := range origDisks {
		if ctx.Err() != nil {
			cleanupFailedClone()
			return nil, ctx.Err()
		}
		srcPath := srcDisks[d.ID]
		if srcPath == "" {
			continue
		}
		srcFmt := strings.ToLower(strings.TrimSpace(d.Format))
		if srcFmt != "raw" {
			srcFmt = "qcow2"
		}
		outFmt := reqFmt
		if outFmt == "" {
			outFmt = srcFmt
		}
		diskUUID, fileName := newUniqueDiskFileName(outFmt)
		rel := filepath.ToSlash(filepath.Join(created.VMDirRel, "disks", fileName))
		dstPath := filepath.Join(newVMDir, "disks", fileName)
		_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
		_ = storage.EnsureNOCOWDir(filepath.Dir(dstPath))

		basePct := 10.0 + (float64(i)/float64(max(1, totalDisks)))*80.0
		if opID != "" {
			m.updateOperation(opID, fmt.Sprintf("Cloning disk %s (%d/%d)", d.ID, i+1, totalDisks), basePct, -1, -1, -1, -1, fileName)
		}

		m.runMu.RLock()
		rs := m.running[srcUUID]
		m.runMu.RUnlock()

		var cloneErr error
		if isLinked {
			outFmt = "qcow2"
			cmd := exec.CommandContext(ctx, "qemu-img", "create", "-f", "qcow2", "-F", "qcow2", "-b", srcPath, dstPath)
			if out, cerr := cmd.CombinedOutput(); cerr != nil {
				cloneErr = fmt.Errorf("linked clone disk %s: %w (%s)", d.ID, cerr, strings.TrimSpace(string(out)))
			}
			d.ReadOnly = false
		} else if rs != nil && rs.QMP != nil {
			cloneErr = m.cloneRunningDiskViaQMP(ctx, opID, rs, d.ID, dstPath, outFmt, srcPath, basePct, 80.0/float64(max(1, totalDisks)))
		} else if outFmt == srcFmt && sameStorage && srcBtrfs && targetBtrfs {
			if out, cerr := exec.CommandContext(ctx, "cp", "--reflink=auto", "-f", srcPath, dstPath).CombinedOutput(); cerr != nil {
				cloneErr = fmt.Errorf("clone disk %s: %w (%s)", d.ID, cerr, strings.TrimSpace(string(out)))
			}
		} else {
			cloneErr = m.runQemuImgConvertWithProgress(ctx, opID, outFmt, srcPath, dstPath)
		}
		if cloneErr != nil {
			_ = os.Remove(dstPath)
			cleanupFailedClone()
			return nil, cloneErr
		}

		if d.SizeBytes == 0 {
			if info, ierr := inspectDiskImageFile(dstPath); ierr == nil && info.VirtualSize > 0 {
				d.SizeBytes = info.VirtualSize
			}
		}
		d.StorageID = created.StorageID
		d.StorageGroup = created.StorageGroup
		d.DiskUUID = diskUUID
		d.VolumeRef = rel
		d.CustomPath = ""
		d.Format = outFmt
		created.Hardware.Disks = append(created.Hardware.Disks, d)
	}

	created.Lock = ""
	created.Generation++
	created.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	m.vms[created.UUID] = cloneVMConfig(created)
	vmsCopy := cloneVMsMap(m.vms)
	outCfg := cloneVMConfig(created)
	if curSrc := m.vms[srcUUID]; curSrc != nil && curSrc.Lock == "cloning" {
		curSrc.Lock = ""
	}
	m.mu.Unlock()

	_ = m.store.SaveVMs(vmsCopy)
	if newVMDir != "" {
		_ = m.store.WriteFolderVMConfig(newVMDir, outCfg)
	}

	if req.StartAfter {
		if serr := m.StartVM(ctx, outCfg.UUID, actor); serr != nil {
			m.appendLog("Warning", actor, outCfg.UUID, fmt.Sprintf("Cloned VM %q created, but auto-start failed: %v", outCfg.Name, serr))
		}
	}
	m.appendLog("Information", actor, outCfg.UUID, fmt.Sprintf("Cloned VM %q from %q.", outCfg.Name, srcName))
	return outCfg, nil
}

func (m *Manager) cloneRunningDiskViaQMP(
	ctx context.Context,
	opID string,
	rs *vmRuntimeState,
	diskID, dstPath, outFmt, srcPath string,
	basePct, spanPct float64,
) error {
	jobID := "clone-" + diskID + "-" + newShortID("j")
	backupArgs := map[string]any{
		"job-id": jobID,
		"device": "drive-" + diskID,
		"target": dstPath,
		"format": outFmt,
		"sync":   "full",
		"mode":   "absolute-paths",
	}
	_, err := rs.QMP.Execute(ctx, "drive-backup", backupArgs)
	if err != nil {
		backupArgs["device"] = "fmt-" + diskID
		_, err2 := rs.QMP.Execute(ctx, "drive-backup", backupArgs)
		if err2 != nil {
			// Fallback: brief QMP stop + qemu-img convert + cont
			if _, stopErr := rs.QMP.Execute(ctx, "stop", nil); stopErr != nil {
				return fmt.Errorf("QMP stop for live clone fallback: %w", stopErr)
			}
			defer func() { _, _ = rs.QMP.Execute(context.Background(), "cont", nil) }()
			return m.runQemuImgConvertWithProgress(ctx, opID, outFmt, srcPath, dstPath)
		}
	}

	type blockJobInfo struct {
		Device string `json:"device"`
		Len    int64  `json:"len"`
		Offset int64  `json:"offset"`
		Speed  int64  `json:"speed"`
		Status string `json:"status"`
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_, _ = rs.QMP.Execute(context.Background(), "block-job-cancel", map[string]any{"device": jobID, "force": true})
			return ctx.Err()
		case <-ticker.C:
			rawJobs, jerr := rs.QMP.Execute(ctx, "query-block-jobs", nil)
			if jerr != nil {
				continue
			}
			var jobs []blockJobInfo
			if json.Unmarshal(rawJobs, &jobs) != nil {
				continue
			}
			var match *blockJobInfo
			for i := range jobs {
				if jobs[i].Device == jobID || jobs[i].Device == "drive-"+diskID || jobs[i].Device == "fmt-"+diskID {
					match = &jobs[i]
					break
				}
			}
			if match == nil {
				st, serr := os.Stat(dstPath)
				if serr != nil || st.Size() <= 0 {
					return errors.New("live disk clone job produced missing or empty image")
				}
				if out, chkErr := exec.CommandContext(ctx, "qemu-img", "check", "-f", outFmt, dstPath).CombinedOutput(); chkErr != nil {
					return fmt.Errorf("cloned disk %s failed integrity check: %w (%s)", diskID, chkErr, strings.TrimSpace(string(out)))
				}
				return nil
			}
			if match.Len > 0 && opID != "" {
				pct := basePct + (float64(match.Offset)/float64(match.Len))*spanPct
				m.updateOperation(opID, fmt.Sprintf("Live cloning disk %s", diskID), pct, match.Offset, match.Len, match.Speed, -1, "")
			}
		}
	}
}
