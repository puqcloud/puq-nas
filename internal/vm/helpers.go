// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/system"
)

// HostNICInfo describes a physical NIC or bond available for attaching to a Virtual Switch bridge.
type HostNICInfo struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"` // "physical" | "bond"
	MAC            string `json:"mac"`
	State          string `json:"state"`
	SpeedMbps      int    `json:"speed_mbps"`
	Master         string `json:"master,omitempty"`
	SRIOVSupported bool   `json:"sriov_supported"`
	SRIOVTotalVFs  int    `json:"sriov_total_vfs,omitempty"`
	RxBytes        uint64 `json:"rx_bytes"`
	TxBytes        uint64 `json:"tx_bytes"`
}

func listHostNICs(sysRoot string) []HostNICInfo {
	entries, err := os.ReadDir(filepath.Join(sysRoot, "class/net"))
	if err != nil {
		return nil
	}
	var out []HostNICInfo
	for _, ent := range entries {
		name := ent.Name()
		if system.IsInternalContainerInterface(name, sysRoot) {
			continue
		}
		if strings.HasPrefix(name, "vmbr") || strings.HasPrefix(name, "virbr") {
			continue
		}
		dir := filepath.Join(sysRoot, "class/net", name)
		kind := "physical"
		if _, err := os.Stat(filepath.Join(dir, "bonding")); err == nil {
			kind = "bond"
		} else if _, err := os.Stat(filepath.Join(dir, "bridge")); err == nil {
			continue
		}
		master := ""
		if ml, err := os.Readlink(filepath.Join(dir, "master")); err == nil {
			master = filepath.Base(ml)
		}
		speed := 0
		if sp, err := strconv.Atoi(readTrimmed(filepath.Join(dir, "speed"))); err == nil && sp > 0 {
			speed = sp
		}
		sriovTotal := 0
		if vf, err := strconv.Atoi(readTrimmed(filepath.Join(dir, "device/sriov_totalvfs"))); err == nil && vf > 0 {
			sriovTotal = vf
		}
		rx, tx := readTapBytes(name)
		out = append(out, HostNICInfo{
			Name:           name,
			Kind:           kind,
			MAC:            readTrimmed(filepath.Join(dir, "address")),
			State:          readTrimmed(filepath.Join(dir, "operstate")),
			SpeedMbps:      speed,
			Master:         master,
			SRIOVSupported: sriovTotal > 0,
			SRIOVTotalVFs:  sriovTotal,
			RxBytes:        rx,
			TxBytes:        tx,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) handleImageUpload(w http.ResponseWriter, r *http.Request) {
	actor, isAdmin, _ := callerIdentity(r)
	if !isAdmin {
		writeError(w, http.StatusForbidden, "administrator access required")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart/form-data required")
		return
	}
	storageID := r.URL.Query().Get("storage_id")
	kind := r.URL.Query().Get("kind")
	totalHint, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("size")), 10, 64)
	if totalHint <= 0 {
		totalHint = -1
	}
	validated := false
	var destDir, targetDSName string
	resolveAndValidate := func() (string, string, int, string) {
		if kind != "disk" {
			kind = "iso"
		}
		m.mu.RLock()
		sid := storageID
		if sid == "" {
			sid = m.settings.DefaultStorageID
		}
		ds := m.datastores[sid]
		m.mu.RUnlock()
		if ds == nil || ds.Path == "" {
			return "", "", http.StatusBadRequest, "target datastore not found"
		}
		reqContent := "iso"
		if kind == "disk" {
			reqContent = "images"
		}
		if !datastoreAllowsContent(ds, reqContent) {
			return "", "", http.StatusBadRequest, fmt.Sprintf("datastore %q does not allow %s content", ds.Name, reqContent)
		}
		sub := "isos"
		if kind == "disk" {
			sub = "images"
		}
		dir := filepath.Join(ds.Path, sub)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", http.StatusInternalServerError, err.Error()
		}
		storageID = sid
		return dir, ds.Name, 0, ""
	}

	var uploaded []string
	var lastOp *VMOperation
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if part.FileName() == "" {
			valBytes, _ := io.ReadAll(io.LimitReader(part, 256))
			_ = part.Close()
			val := strings.TrimSpace(string(valBytes))
			switch part.FormName() {
			case "storage_id":
				if val != "" {
					storageID = val
				}
			case "kind":
				if val != "" {
					kind = val
				}
			}
			continue
		}
		if !validated {
			dir, dsName, code, errMsg := resolveAndValidate()
			if errMsg != "" {
				_ = part.Close()
				writeError(w, code, errMsg)
				return
			}
			destDir = dir
			targetDSName = dsName
			validated = true
		}
		fn := filepath.Base(strings.TrimSpace(part.FileName()))
		if fn == "" || fn == "." || fn == ".." {
			_ = part.Close()
			continue
		}
		dst := filepath.Join(destDir, fn)
		tmpPath := dst + ".part"
		f, ferr := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if ferr != nil {
			_ = part.Close()
			writeError(w, http.StatusInternalServerError, ferr.Error())
			return
		}
		opKind := "iso_upload"
		opTitle := fmt.Sprintf("Upload ISO %s -> %s", fn, targetDSName)
		if kind == "disk" {
			opKind = "disk_upload"
			opTitle = fmt.Sprintf("Upload Disk %s -> %s", fn, targetDSName)
		}
		op, opCtx := m.startOperationWithTarget(opKind, opTitle, "upload", storageID, kind, fn, storageID, "", "", actor, true)
		lastOp = op
		buf := make([]byte, 1024*1024)
		var written int64
		startedAt := time.Now()
		lastTick := startedAt
		var uploadErr error
		for {
			if opCtx.Err() != nil {
				uploadErr = opCtx.Err()
				break
			}
			if r.Context().Err() != nil {
				uploadErr = r.Context().Err()
				break
			}
			n, rerr := part.Read(buf)
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					uploadErr = werr
					break
				}
				written += int64(n)
				if time.Since(lastTick) >= 250*time.Millisecond {
					elapsed := time.Since(startedAt).Seconds()
					var speed int64
					var eta int64 = -1
					var pct float64 = 15
					if elapsed > 0.1 {
						speed = int64(float64(written) / elapsed)
					}
					if totalHint > 0 {
						pct = float64(written) * 100 / float64(totalHint)
						if pct > 99 {
							pct = 99
						}
						if speed > 0 && totalHint > written {
							eta = (totalHint - written) / speed
						}
					}
					m.updateOperation(op.ID, fmt.Sprintf("Uploading %s", fn), pct, written, totalHint, speed, eta, "")
					lastTick = time.Now()
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				uploadErr = rerr
				break
			}
		}
		_ = f.Close()
		_ = part.Close()
		if uploadErr != nil {
			_ = os.Remove(tmpPath)
			status := "failed"
			if errors.Is(uploadErr, context.Canceled) {
				status = "cancelled"
			}
			m.finishOperation(op.ID, status, "", uploadErr.Error())
			if status == "cancelled" {
				writeError(w, 499, "upload cancelled")
			} else {
				writeError(w, http.StatusInternalServerError, uploadErr.Error())
			}
			return
		}
		if rerr := os.Rename(tmpPath, dst); rerr != nil {
			_ = os.Remove(tmpPath)
			m.finishOperation(op.ID, "failed", "", rerr.Error())
			writeError(w, http.StatusInternalServerError, rerr.Error())
			return
		}
		m.finishOperation(op.ID, "completed", fmt.Sprintf("Uploaded %s to %s", fn, targetDSName), "")
		m.appendLog("Information", actor, "", fmt.Sprintf("Uploaded %s (%s) to %s.", fn, kind, targetDSName))
		uploaded = append(uploaded, fn)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"uploaded": uploaded, "storage_id": storageID, "operation": lastOp})
}

func (m *Manager) handleImageDelete(w http.ResponseWriter, r *http.Request) {
	user, isAdmin, _ := callerIdentity(r)
	if !isAdmin {
		writeError(w, http.StatusForbidden, "administrator access required")
		return
	}
	var req struct {
		StorageID string `json:"storage_id"`
		RelPath   string `json:"rel_path"`
		Path      string `json:"path"`
		Force     bool   `json:"force"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req)
	}
	if req.Path == "" {
		req.Path = strings.TrimSpace(r.URL.Query().Get("path"))
	}
	if req.StorageID == "" {
		req.StorageID = strings.TrimSpace(r.URL.Query().Get("storage_id"))
	}
	if req.RelPath == "" {
		req.RelPath = strings.TrimSpace(r.URL.Query().Get("rel_path"))
	}
	forceDelete := req.Force || r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"

	targetPath := ""
	storageID := ""
	if req.Path != "" {
		cleanAbs := filepath.Clean(strings.TrimSpace(req.Path))
		if cleanAbs == "" || cleanAbs == "." || !filepath.IsAbs(cleanAbs) || strings.Contains(cleanAbs, "..") {
			writeError(w, http.StatusBadRequest, "path must be an absolute path without traversal")
			return
		}
		m.mu.RLock()
		allowed := false
		for _, ds := range m.datastores {
			if ds != nil && ds.Path != "" {
				for _, sub := range []string{"isos", "images", "vms", "template/iso"} {
					dir := filepath.Clean(filepath.Join(ds.Path, sub))
					if strings.HasPrefix(cleanAbs, dir+string(os.PathSeparator)) {
						allowed = true
						storageID = ds.ID
						break
					}
				}
				if !allowed && (ds.Type == "folder" || ds.Type == "nfs") {
					dsRoot := filepath.Clean(ds.Path)
					if filepath.Dir(cleanAbs) == dsRoot {
						low := strings.ToLower(filepath.Base(cleanAbs))
						if strings.HasSuffix(low, ".iso") || strings.HasSuffix(low, ".img") {
							allowed = true
							storageID = ds.ID
						}
					}
				}
			}
			if allowed {
				break
			}
		}
		var inUseBy, ownerUUID, ownerName, ownerDiskID string
		var ownerRunning bool
		type diskRefMatch struct {
			vmUUID string
			vmName string
			diskID string
		}
		var diskMatches []diskRefMatch
		for _, v := range m.vms {
			if v == nil {
				continue
			}
			m.runMu.RLock()
			rs := m.running[v.UUID]
			isVMRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
			m.runMu.RUnlock()

			for _, d := range v.Hardware.Disks {
				if hp, herr := m.resolveDiskHostPathLocked(v, d); herr == nil && filepath.Clean(hp) == cleanAbs {
					if inUseBy == "" {
						inUseBy = fmt.Sprintf("disk %s of VM %q", d.ID, v.Name)
						ownerUUID, ownerName, ownerDiskID, ownerRunning = v.UUID, v.Name, d.ID, isVMRunning
					}
					if isVMRunning {
						ownerRunning = true
						ownerUUID, ownerName, ownerDiskID = v.UUID, v.Name, d.ID
						inUseBy = fmt.Sprintf("disk %s of running VM %q", d.ID, v.Name)
					}
					diskMatches = append(diskMatches, diskRefMatch{vmUUID: v.UUID, vmName: v.Name, diskID: d.ID})
				}
			}
			for _, u := range v.Hardware.UnusedDisks {
				if hp, herr := m.resolveDiskHostPathLocked(v, VMDisk{ID: u.ID, StorageID: u.StorageID, VolumeRef: u.VolumeRef, CustomPath: u.CustomPath}); herr == nil && filepath.Clean(hp) == cleanAbs {
					if inUseBy == "" {
						inUseBy = fmt.Sprintf("unused disk %s of VM %q", u.ID, v.Name)
						ownerUUID, ownerName, ownerDiskID, ownerRunning = v.UUID, v.Name, u.ID, isVMRunning
					}
					if isVMRunning {
						ownerRunning = true
						ownerUUID, ownerName, ownerDiskID = v.UUID, v.Name, u.ID
					}
					diskMatches = append(diskMatches, diskRefMatch{vmUUID: v.UUID, vmName: v.Name, diskID: u.ID})
				}
			}
			if isVMRunning {
				for _, cd := range v.Hardware.CDROMs {
					if resolvedISO, rerr := m.resolveCDROMHostPathLocked(cd); rerr == nil && filepath.Clean(resolvedISO) == cleanAbs {
						inUseBy = fmt.Sprintf("running VM %q (%s)", v.Name, cd.Slot)
						ownerUUID, ownerName, ownerDiskID, ownerRunning = v.UUID, v.Name, cd.Slot, true
						break
					}
				}
			}
		}
		m.mu.RUnlock()
		if !allowed {
			writeError(w, http.StatusBadRequest, "path must reside inside a datastore isos/, images/, or vms/ directory")
			return
		}
		if inUseBy != "" {
			if ownerRunning || !forceDelete || len(diskMatches) == 0 {
				msg := fmt.Sprintf("cannot delete file: in use by %s", inUseBy)
				if ownerRunning {
					msg = fmt.Sprintf("cannot delete file while VM %q is running (stop the VM first): in use by %s", ownerName, inUseBy)
				}
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":      msg,
					"in_use":     true,
					"vm_uuid":    ownerUUID,
					"vm_name":    ownerName,
					"disk_id":    ownerDiskID,
					"vm_running": ownerRunning,
				})
				return
			}
			// Force-detach from stopped VM(s) after verifying no active operation owns them
			m.opMu.RLock()
			for _, dm := range diskMatches {
				for _, op := range m.operations {
					if op != nil && (op.Status == "running" || op.Status == "queued") && (op.VMUUID == dm.vmUUID || op.TargetID == dm.vmUUID) {
						m.opMu.RUnlock()
						writeError(w, http.StatusConflict, fmt.Sprintf("cannot force-detach disk from VM %q while operation %s (%s) is active", dm.vmName, op.ID, op.Kind))
						return
					}
				}
			}
			m.opMu.RUnlock()

			if derr := m.forceDetachDiskByHostPath(cleanAbs, user); derr != nil {
				writeError(w, http.StatusConflict, derr.Error())
				return
			}
		}
		targetPath = cleanAbs
	} else {
		m.mu.RLock()
		ds := m.datastores[req.StorageID]
		m.mu.RUnlock()
		if ds == nil || ds.Path == "" {
			writeError(w, http.StatusNotFound, "datastore not found")
			return
		}
		cleanRel := filepath.Clean(req.RelPath)
		if !strings.HasPrefix(cleanRel, "isos/") && !strings.HasPrefix(cleanRel, "images/") {
			writeError(w, http.StatusBadRequest, "invalid image relative path")
			return
		}
		targetPath = filepath.Join(ds.Path, cleanRel)
		storageID = ds.ID
	}

	if r.URL.Query().Get("sync") == "1" {
		if err := os.Remove(targetPath); err != nil && !os.IsNotExist(err) {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		low := strings.ToLower(targetPath)
		if strings.HasSuffix(low, ".iso") || strings.Contains(low, string(os.PathSeparator)+"isos"+string(os.PathSeparator)) {
			m.ejectStoppedVMCDROMPaths(targetPath)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
		return
	}

	op, err := m.StartDeleteImageOperation(targetPath, storageID, user)
	if err != nil {
		if errors.Is(err, ErrOperationConflict) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "deleting", "async": true, "operation": op})
}

func (m *Manager) forceDetachDiskByHostPath(cleanAbs, actor string) error {
	cleanAbs = filepath.Clean(cleanAbs)
	type folderWrite struct {
		vmDir string
		cfg   *VMConfig
	}
	var writes []folderWrite
	var logs []struct {
		uuid   string
		name   string
		diskID string
	}

	m.mu.Lock()
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		m.runMu.RLock()
		rs := m.running[v.UUID]
		isVMRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
		m.runMu.RUnlock()
		if isVMRunning {
			for _, d := range v.Hardware.Disks {
				if hp, herr := m.resolveDiskHostPathLocked(v, d); herr == nil && filepath.Clean(hp) == cleanAbs {
					m.mu.Unlock()
					return fmt.Errorf("cannot force-detach disk %s while VM %q is running", d.ID, v.Name)
				}
			}
			continue
		}

		detachedIDs := make(map[string]bool)
		keptDisks := make([]VMDisk, 0, len(v.Hardware.Disks))
		for _, d := range v.Hardware.Disks {
			if hp, herr := m.resolveDiskHostPathLocked(v, d); herr == nil && filepath.Clean(hp) == cleanAbs {
				detachedIDs[d.ID] = true
				logs = append(logs, struct {
					uuid   string
					name   string
					diskID string
				}{uuid: v.UUID, name: v.Name, diskID: d.ID})
				continue
			}
			keptDisks = append(keptDisks, d)
		}
		keptUnused := make([]VMUnusedDisk, 0, len(v.Hardware.UnusedDisks))
		for _, u := range v.Hardware.UnusedDisks {
			if hp, herr := m.resolveDiskHostPathLocked(v, VMDisk{ID: u.ID, StorageID: u.StorageID, VolumeRef: u.VolumeRef, CustomPath: u.CustomPath}); herr == nil && filepath.Clean(hp) == cleanAbs {
				detachedIDs[u.ID] = true
				logs = append(logs, struct {
					uuid   string
					name   string
					diskID string
				}{uuid: v.UUID, name: v.Name, diskID: u.ID})
				continue
			}
			keptUnused = append(keptUnused, u)
		}
		if len(detachedIDs) == 0 {
			continue
		}
		v.Hardware.Disks = keptDisks
		v.Hardware.UnusedDisks = keptUnused
		if len(v.Options.BootOrder) > 0 {
			keptBoot := make([]VMBootEntry, 0, len(v.Options.BootOrder))
			for _, be := range v.Options.BootOrder {
				if !detachedIDs[be.Device] {
					keptBoot = append(keptBoot, be)
				}
			}
			v.Options.BootOrder = keptBoot
		}
		v.Lock = ""
		v.Generation++
		v.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if dir, err := m.resolveVMDirLocked(v); err == nil && dir != "" {
			writes = append(writes, folderWrite{vmDir: dir, cfg: cloneVMConfig(v)})
		}
	}
	var vmsCopy map[string]*VMConfig
	if len(logs) > 0 {
		vmsCopy = cloneVMsMap(m.vms)
	}
	m.mu.Unlock()

	if len(logs) > 0 {
		_ = m.store.SaveVMs(vmsCopy)
		for _, fw := range writes {
			_ = m.store.WriteFolderVMConfig(fw.vmDir, fw.cfg)
		}
		for _, item := range logs {
			m.appendLog("Warning", actor, item.uuid, fmt.Sprintf("Force-detached disk %s from stopped VM %q for storage deletion.", item.diskID, item.name))
		}
	}
	return nil
}

func (m *Manager) ejectStoppedVMCDROMPaths(deletedISOPath string) {
	cleanISO := filepath.Clean(deletedISOPath)
	type folderWrite struct {
		vmDir string
		cfg   *VMConfig
	}
	var writes []folderWrite
	changed := false

	m.mu.Lock()
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		m.runMu.RLock()
		rs := m.running[v.UUID]
		isVMRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
		m.runMu.RUnlock()
		if isVMRunning {
			continue
		}
		vmChanged := false
		for i := range v.Hardware.CDROMs {
			if v.Hardware.CDROMs[i].ISOPath == "" {
				continue
			}
			if resolved, err := m.resolveCDROMHostPathLocked(v.Hardware.CDROMs[i]); err == nil && filepath.Clean(resolved) == cleanISO {
				v.Hardware.CDROMs[i].StorageID = ""
				v.Hardware.CDROMs[i].ISOPath = ""
				vmChanged = true
			}
		}
		if vmChanged {
			v.Generation++
			v.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if dir, err := m.resolveVMDirLocked(v); err == nil && dir != "" {
				writes = append(writes, folderWrite{vmDir: dir, cfg: cloneVMConfig(v)})
			}
			changed = true
		}
	}
	var vmsCopy map[string]*VMConfig
	if changed {
		vmsCopy = cloneVMsMap(m.vms)
	}
	m.mu.Unlock()

	if changed {
		_ = m.store.SaveVMs(vmsCopy)
		for _, fw := range writes {
			_ = m.store.WriteFolderVMConfig(fw.vmDir, fw.cfg)
		}
	}
}

// StartDeleteImageOperation enqueues an asynchronous deletion task for an ISO or unattached/orphan disk image.
func (m *Manager) StartDeleteImageOperation(cleanAbs, storageID, actor string) (*VMOperation, error) {
	cleanAbs = filepath.Clean(strings.TrimSpace(cleanAbs))
	if cleanAbs == "" || cleanAbs == "." {
		return nil, errors.New("image path is required")
	}
	if storageID == "" {
		m.mu.RLock()
		if ds, _ := m.findDatastoreForAbsPathLocked(cleanAbs); ds != nil {
			storageID = ds.ID
		}
		m.mu.RUnlock()
	}
	low := strings.ToLower(cleanAbs)
	kind := "disk_delete"
	targetType := "disk"
	isISO := strings.HasSuffix(low, ".iso") || strings.Contains(low, string(os.PathSeparator)+"isos"+string(os.PathSeparator))
	if isISO {
		kind = "iso_delete"
		targetType = "image"
	}
	base := filepath.Base(cleanAbs)
	title := fmt.Sprintf("Delete %s", base)
	return m.enqueueTrackedOperation(kind, title, "delete", storageID, targetType, cleanAbs, "", "", "", actor, false, false, func(opID string, _ context.Context) (string, error) {
		m.updateOperation(opID, fmt.Sprintf("Deleting %s", base), 30, -1, -1, -1, -1, cleanAbs)
		if err := os.Remove(cleanAbs); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if isISO {
			m.ejectStoppedVMCDROMPaths(cleanAbs)
		}
		m.appendLog("Warning", actor, "", fmt.Sprintf("Deleted storage object %s.", base))
		return fmt.Sprintf("Deleted %s", base), nil
	})
}

type qemuImgInfo struct {
	Format      string `json:"format"`
	VirtualSize uint64 `json:"virtual-size"`
	ActualSize  uint64 `json:"actual-size"`
}

func inspectDiskImageFile(path string) (qemuImgInfo, error) {
	clean, err := ValidateVMFolderPath(path)
	if err != nil {
		return qemuImgInfo{}, err
	}
	out, err := exec.Command("qemu-img", "info", "--output=json", clean).CombinedOutput()
	if err != nil {
		return qemuImgInfo{}, fmt.Errorf("qemu-img info %s: %w (%s)", clean, err, strings.TrimSpace(string(out)))
	}
	var info qemuImgInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return qemuImgInfo{}, err
	}
	return info, nil
}

// ResizeVMDisk grows a VM disk online (via QMP block_resize) or offline (via qemu-img resize) inside a tracked VMOperation.
func (m *Manager) ResizeVMDisk(ctx context.Context, vmUUID, diskID string, newSizeBytes uint64, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	_, err := m.runTrackedSync("disk_resize", fmt.Sprintf("Resize disk %s (%s)", diskID, vmName), "resize", "", "disk", diskID, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		m.mu.Lock()
		cfg, ok := m.vms[vmUUID]
		if !ok {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		var target *VMDisk
		for i := range cfg.Hardware.Disks {
			if cfg.Hardware.Disks[i].ID == diskID {
				target = &cfg.Hardware.Disks[i]
				break
			}
		}
		if target == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("disk %s not found on VM %q", diskID, cfg.Name)
		}
		if newSizeBytes <= target.SizeBytes {
			m.mu.Unlock()
			return "", errors.New("new disk size must be larger than current size")
		}
		hostPath, err := m.resolveDiskHostPathLocked(cfg, *target)
		if err != nil {
			m.mu.Unlock()
			return "", err
		}
		m.mu.Unlock()

		m.runMu.RLock()
		rs := m.running[vmUUID]
		m.runMu.RUnlock()

		m.updateOperation(opID, "Resizing disk", 45, -1, -1, -1, -1, fmt.Sprintf("Growing %s to %d bytes", diskID, newSizeBytes))
		if rs != nil && rs.QMP != nil {
			if err := qmpResizeBlockDevice(ctx, rs.QMP, diskID, newSizeBytes); err != nil {
				return "", err
			}
		} else {
			if out, err := exec.Command("qemu-img", "resize", hostPath, strconv.FormatUint(newSizeBytes, 10)).CombinedOutput(); err != nil {
				return "", fmt.Errorf("qemu-img resize: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}

		m.mu.Lock()
		if cur := m.vms[vmUUID]; cur != nil {
			for i := range cur.Hardware.Disks {
				if cur.Hardware.Disks[i].ID == diskID {
					cur.Hardware.Disks[i].SizeBytes = newSizeBytes
				}
			}
			cur.Generation++
			vmDir, _ := m.resolveVMDirLocked(cur)
			vmsCopy := cloneVMsMap(m.vms)
			curCopy := cloneVMConfig(cur)
			m.mu.Unlock()
			_ = m.store.SaveVMs(vmsCopy)
			_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
		} else {
			m.mu.Unlock()
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Resized disk %s on %q to %d bytes.", diskID, vmName, newSizeBytes))
		return fmt.Sprintf("Resized %s to %d GiB", diskID, newSizeBytes/(1024*1024*1024)), nil
	})
	return err
}

var qemuImgPctRe = regexp.MustCompile(`\((\d+(?:\.\d+)?)/100%\)`)

func (m *Manager) runQemuImgConvertWithProgress(ctx context.Context, opID, outFmt, srcPath, dstPath string) error {
	cmd := exec.CommandContext(ctx, "qemu-img", "convert", "-p", "-O", outFmt, srcPath, dstPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return err
	}
	buf := make([]byte, 512)
	var acc strings.Builder
	for {
		n, rerr := stdout.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			s := acc.String()
			if matches := qemuImgPctRe.FindAllStringSubmatch(s, -1); len(matches) > 0 {
				if pct, perr := strconv.ParseFloat(matches[len(matches)-1][1], 64); perr == nil {
					m.updateOperation(opID, "Converting disk", pct, -1, -1, -1, -1, "")
				}
			}
			if len(s) > 256 {
				acc.Reset()
				acc.WriteString(s[len(s)-64:])
			}
		}
		if rerr != nil {
			break
		}
	}
	if werr := cmd.Wait(); werr != nil {
		return fmt.Errorf("qemu-img convert: %w (%s)", werr, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

func normalizeDiskFormat(raw string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(raw))
	switch f {
	case "":
		return "", nil
	case "qcow2", "raw":
		return f, nil
	default:
		return "", fmt.Errorf("unsupported disk format %q (expected qcow2 or raw)", raw)
	}
}

// MoveVMDisk moves a stopped VM's disk (attached or unused) to another datastore (or converts format) inside a tracked VMOperation.
func (m *Manager) MoveVMDisk(ctx context.Context, vmUUID, diskID, targetStorageID, targetFormat string, deleteSource bool, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	targetDSName := targetStorageID
	if ds := m.datastores[targetStorageID]; ds != nil && ds.Name != "" {
		targetDSName = ds.Name
	}
	m.mu.RUnlock()
	_, err := m.runTrackedSync("disk_move", fmt.Sprintf("Migrate disk %s (%s) -> %s", diskID, vmName, targetDSName), "move", "", "disk", diskID, targetStorageID, vmUUID, vmName, actor, func(opID string) (string, error) {
		return m.executeMoveVMDisk(ctx, opID, vmUUID, diskID, targetStorageID, targetFormat, deleteSource, actor)
	})
	return err
}

func (m *Manager) executeMoveVMDisk(ctx context.Context, opID, vmUUID, diskID, targetStorageID, targetFormat string, deleteSource bool, actor string) (string, error) {
	reqFmt, err := normalizeDiskFormat(targetFormat)
	if err != nil {
		return "", err
	}

	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return "", fmt.Errorf("VM %s not found", vmUUID)
	}
	targetDS, ok := m.datastores[targetStorageID]
	if !ok || !targetDS.Mounted {
		m.mu.Unlock()
		return "", errors.New("target datastore not found or offline")
	}
	if !datastoreAllowsContent(targetDS, "images") {
		m.mu.Unlock()
		return "", fmt.Errorf("target datastore %q does not allow disk images", targetDS.Name)
	}
	diskIdx := -1
	unusedIdx := -1
	for i := range cfg.Hardware.Disks {
		if cfg.Hardware.Disks[i].ID == diskID {
			diskIdx = i
			break
		}
	}
	if diskIdx < 0 {
		for i := range cfg.Hardware.UnusedDisks {
			if cfg.Hardware.UnusedDisks[i].ID == diskID {
				unusedIdx = i
				break
			}
		}
	}
	if diskIdx < 0 && unusedIdx < 0 {
		m.mu.Unlock()
		return "", fmt.Errorf("disk %s not found", diskID)
	}
	var srcDisk VMDisk
	if diskIdx >= 0 {
		srcDisk = cfg.Hardware.Disks[diskIdx]
	} else {
		u := cfg.Hardware.UnusedDisks[unusedIdx]
		srcDisk = VMDisk{ID: u.ID, DiskUUID: u.DiskUUID, StorageID: u.StorageID, VolumeRef: u.VolumeRef, CustomPath: u.CustomPath, Format: u.Format, SizeBytes: u.SizeBytes}
	}
	srcStorageID := srcDisk.StorageID
	if srcStorageID == "" {
		srcStorageID = cfg.StorageID
	}
	srcFmt := strings.ToLower(strings.TrimSpace(srcDisk.Format))
	if srcFmt != "raw" {
		srcFmt = "qcow2"
	}
	outFmt := reqFmt
	if outFmt == "" {
		outFmt = srcFmt
	}
	if targetStorageID == srcStorageID && outFmt == srcFmt {
		m.mu.Unlock()
		return "", errors.New("cannot migrate disk to the same storage with the same format; select a different storage or change format")
	}
	srcPath, err := m.resolveDiskHostPathLocked(cfg, srcDisk)
	if err != nil {
		m.mu.Unlock()
		return "", err
	}
	vmDir, _ := m.resolveVMDirLocked(cfg)
	vmBaseRel := cfg.VMDirRel
	if vmBaseRel == "" {
		vmBaseRel = fmt.Sprintf("vms/%s", cfg.UUID)
	}
	newUUID, newFileName := newUniqueDiskFileName(outFmt)
	newRel := filepath.Join(vmBaseRel, "disks", newFileName)
	dstPath := filepath.Join(targetDS.Path, newRel)
	targetDSName := targetDS.Name
	targetGroup := targetDS.StorageGroup
	vmName := cfg.Name
	m.mu.Unlock()

	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()
	if rs != nil && rs.QMP != nil && diskIdx >= 0 {
		return m.executeLiveMoveVMDisk(ctx, opID, rs, vmUUID, diskID, targetStorageID, targetDSName, targetGroup, outFmt, newUUID, newRel, srcStorageID, srcDisk, srcPath, dstPath, deleteSource, actor)
	}

	if _, serr := os.Stat(srcPath); os.IsNotExist(serr) && vmDir != "" {
		if matches, gerr := filepath.Glob(filepath.Join(vmDir, "snapshots", "*", filepath.Base(srcPath))); gerr == nil && len(matches) > 0 {
			sort.Strings(matches)
			_ = os.MkdirAll(filepath.Dir(srcPath), 0o755)
			if copyErr := m.copyFileWithProgress(ctx, opID, matches[len(matches)-1], srcPath, 0); copyErr != nil {
				return "", fmt.Errorf("source disk %s missing and recovery failed: %w", srcPath, copyErr)
			}
		} else {
			return "", fmt.Errorf("source disk file %q does not exist", srcPath)
		}
	}

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return "", err
	}
	_ = storage.EnsureNOCOWDir(filepath.Dir(dstPath))
	tmpDst := dstPath + ".converting.part"
	m.markInFlightPath(tmpDst)
	m.markInFlightPath(dstPath)
	defer m.unmarkInFlightPath(tmpDst)
	defer m.unmarkInFlightPath(dstPath)
	m.updateOperation(opID, fmt.Sprintf("Converting/migrating to %s (%s)", targetDSName, outFmt), 5, -1, -1, -1, -1, fmt.Sprintf("%s -> %s", srcPath, dstPath))
	if err := m.runQemuImgConvertWithProgress(ctx, opID, outFmt, srcPath, tmpDst); err != nil {
		_ = os.Remove(tmpDst)
		return "", err
	}
	if err := os.Rename(tmpDst, dstPath); err != nil {
		_ = os.Remove(tmpDst)
		return "", err
	}

	m.mu.Lock()
	if cur := m.vms[vmUUID]; cur != nil {
		if !deleteSource && srcPath != dstPath {
			uid := nextUnusedDiskIDLocked(cur.Hardware.UnusedDisks)
			cur.Hardware.UnusedDisks = append(cur.Hardware.UnusedDisks, VMUnusedDisk{
				ID:           uid,
				DiskUUID:     srcDisk.DiskUUID,
				StorageID:    srcStorageID,
				StorageGroup: srcDisk.StorageGroup,
				VolumeRef:    srcDisk.VolumeRef,
				CustomPath:   srcDisk.CustomPath,
				Format:       srcFmt,
				SizeBytes:    srcDisk.SizeBytes,
			})
		}
		if diskIdx >= 0 && diskIdx < len(cur.Hardware.Disks) {
			cur.Hardware.Disks[diskIdx].StorageID = targetStorageID
			cur.Hardware.Disks[diskIdx].StorageGroup = targetGroup
			cur.Hardware.Disks[diskIdx].VolumeRef = newRel
			cur.Hardware.Disks[diskIdx].Format = outFmt
			cur.Hardware.Disks[diskIdx].DiskUUID = newUUID
			cur.Hardware.Disks[diskIdx].CustomPath = ""
		} else if unusedIdx >= 0 && unusedIdx < len(cur.Hardware.UnusedDisks) {
			cur.Hardware.UnusedDisks[unusedIdx].StorageID = targetStorageID
			cur.Hardware.UnusedDisks[unusedIdx].StorageGroup = targetGroup
			cur.Hardware.UnusedDisks[unusedIdx].VolumeRef = newRel
			cur.Hardware.UnusedDisks[unusedIdx].Format = outFmt
			cur.Hardware.UnusedDisks[unusedIdx].DiskUUID = newUUID
			cur.Hardware.UnusedDisks[unusedIdx].CustomPath = ""
		}
		cur.Generation++
		vmDir, _ := m.resolveVMDirLocked(cur)
		vmsCopy := cloneVMsMap(m.vms)
		curCopy := cloneVMConfig(cur)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
	} else {
		m.mu.Unlock()
	}
	if deleteSource && srcPath != dstPath {
		_ = os.Remove(srcPath)
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Migrated disk %s of %q to %s (%s).", diskID, vmName, targetDSName, outFmt))
	return fmt.Sprintf("Migrated %s to %s (%s)", diskID, targetDSName, outFmt), nil
}

func (m *Manager) executeLiveMoveVMDisk(
	ctx context.Context,
	opID string,
	rs *vmRuntimeState,
	vmUUID, diskID, targetStorageID, targetDSName, targetGroup, outFmt, newUUID, newRel, srcStorageID string,
	srcDisk VMDisk,
	srcPath, dstPath string,
	deleteSource bool,
	actor string,
) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return "", err
	}
	_ = storage.EnsureNOCOWDir(filepath.Dir(dstPath))
	m.markInFlightPath(dstPath)
	defer m.unmarkInFlightPath(dstPath)

	jobID := "mirror-" + diskID
	mirrorArgs := map[string]any{
		"job-id": jobID,
		"device": "drive-" + diskID,
		"target": dstPath,
		"format": outFmt,
		"sync":   "full",
		"mode":   "absolute-paths",
	}
	m.updateOperation(opID, fmt.Sprintf("Live mirroring %s to %s (%s)", diskID, targetDSName, outFmt), 5, -1, -1, -1, -1, fmt.Sprintf("%s -> %s", srcPath, dstPath))
	if _, err := rs.QMP.Execute(ctx, "drive-mirror", mirrorArgs); err != nil {
		mirrorArgs["device"] = "fmt-" + diskID
		if _, err2 := rs.QMP.Execute(ctx, "drive-mirror", mirrorArgs); err2 != nil {
			_ = os.Remove(dstPath)
			return "", fmt.Errorf("live drive-mirror failed: %w", err)
		}
	}

	completeIssued := false
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()

	type blockJobInfo struct {
		Device string `json:"device"`
		Len    int64  `json:"len"`
		Offset int64  `json:"offset"`
		Speed  int64  `json:"speed"`
		Ready  bool   `json:"ready"`
		Status string `json:"status"`
	}

	for {
		select {
		case <-ctx.Done():
			_, _ = rs.QMP.Execute(context.Background(), "block-job-cancel", map[string]any{"device": jobID, "force": true})
			_ = os.Remove(dstPath)
			return "", ctx.Err()
		case <-ticker.C:
			rawJobs, jerr := rs.QMP.Execute(ctx, "query-block-jobs", nil)
			if jerr != nil {
				continue
			}
			var jobs []blockJobInfo
			if err := json.Unmarshal(rawJobs, &jobs); err != nil {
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
				if completeIssued {
					goto mirrorDone
				}
				if st, serr := os.Stat(dstPath); serr == nil && st.Size() >= 0 {
					goto mirrorDone
				}
				return "", errors.New("live disk mirror job disappeared unexpectedly")
			}
			pct := float64(10)
			if match.Len > 0 {
				pct = 5 + (float64(match.Offset)*90)/float64(match.Len)
				if pct > 95 {
					pct = 95
				}
			}
			m.updateOperation(opID, fmt.Sprintf("Live mirroring %s to %s (%s)", diskID, targetDSName, outFmt), pct, match.Offset, match.Len, match.Speed, -1, "")
			if match.Ready && !completeIssued {
				m.updateOperation(opID, fmt.Sprintf("Switching %s to %s", diskID, targetDSName), 97, match.Offset, match.Len, match.Speed, 0, "")
				if _, cerr := rs.QMP.Execute(ctx, "block-job-complete", map[string]any{"device": match.Device}); cerr != nil {
					_, _ = rs.QMP.Execute(context.Background(), "block-job-cancel", map[string]any{"device": match.Device, "force": true})
					_ = os.Remove(dstPath)
					return "", fmt.Errorf("live block-job-complete failed: %w", cerr)
				}
				completeIssued = true
			}
		}
	}

mirrorDone:
	srcFmt := strings.ToLower(strings.TrimSpace(srcDisk.Format))
	if srcFmt != "raw" {
		srcFmt = "qcow2"
	}
	vmName := vmUUID
	m.mu.Lock()
	if cur := m.vms[vmUUID]; cur != nil {
		vmName = cur.Name
		if !deleteSource && srcPath != dstPath {
			uid := nextUnusedDiskIDLocked(cur.Hardware.UnusedDisks)
			cur.Hardware.UnusedDisks = append(cur.Hardware.UnusedDisks, VMUnusedDisk{
				ID:           uid,
				DiskUUID:     srcDisk.DiskUUID,
				StorageID:    srcStorageID,
				StorageGroup: srcDisk.StorageGroup,
				VolumeRef:    srcDisk.VolumeRef,
				CustomPath:   srcDisk.CustomPath,
				Format:       srcFmt,
				SizeBytes:    srcDisk.SizeBytes,
			})
		}
		for i := range cur.Hardware.Disks {
			if cur.Hardware.Disks[i].ID == diskID {
				cur.Hardware.Disks[i].StorageID = targetStorageID
				cur.Hardware.Disks[i].StorageGroup = targetGroup
				cur.Hardware.Disks[i].VolumeRef = newRel
				cur.Hardware.Disks[i].Format = outFmt
				cur.Hardware.Disks[i].DiskUUID = newUUID
				cur.Hardware.Disks[i].CustomPath = ""
				break
			}
		}
		cur.Generation++
		vmDir, _ := m.resolveVMDirLocked(cur)
		vmsCopy := cloneVMsMap(m.vms)
		curCopy := cloneVMConfig(cur)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
	} else {
		m.mu.Unlock()
	}
	if deleteSource && srcPath != dstPath {
		_ = os.Remove(srcPath)
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Live-migrated disk %s of %q to %s (%s).", diskID, vmName, targetDSName, outFmt))
	return fmt.Sprintf("Live-migrated %s to %s (%s)", diskID, targetDSName, outFmt), nil
}

// MoveStorageContentRequest moves a VM disk, ISO image, or backup archive between datastores (and converts disk format when requested).
type MoveStorageContentRequest struct {
	Kind            string `json:"kind"` // "disk" | "iso" | "backup"
	VMUUID          string `json:"vm_uuid,omitempty"`
	VMID            int    `json:"vmid,omitempty"`
	DiskID          string `json:"disk_id,omitempty"`
	SourceStorageID string `json:"source_storage_id,omitempty"`
	FilePath        string `json:"file_path,omitempty"`
	TargetStorageID string `json:"target_storage_id"`
	TargetFormat    string `json:"target_format,omitempty"` // "qcow2" | "raw"
	DeleteSource    bool   `json:"delete_source"`
}

// StartMoveStorageContent launches an asynchronous background task to move/copy/convert content between storage pools.
func (m *Manager) StartMoveStorageContent(req MoveStorageContentRequest, actor string) (*VMOperation, error) {
	if strings.TrimSpace(req.TargetStorageID) == "" {
		return nil, errors.New("target_storage_id is required")
	}
	vmUUID := strings.ToLower(strings.TrimSpace(req.VMUUID))
	if vmUUID == "" && req.VMID > 0 {
		if resolved, err := m.ResolveVMUUID(strconv.Itoa(req.VMID)); err == nil {
			vmUUID = resolved
		}
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "disk" && vmUUID != "" && req.DiskID != "" {
		if err := m.checkVMEditAllowed(vmUUID); err != nil {
			return nil, err
		}
		reqFmt, err := normalizeDiskFormat(req.TargetFormat)
		if err != nil {
			return nil, err
		}
		m.mu.RLock()
		cfg := m.vms[vmUUID]
		var srcStorageID, srcFmt, vmName string
		found := false
		if cfg != nil {
			vmName = cfg.Name
			for _, d := range cfg.Hardware.Disks {
				if d.ID == req.DiskID {
					srcStorageID = d.StorageID
					srcFmt = d.Format
					found = true
					break
				}
			}
			if !found {
				for _, u := range cfg.Hardware.UnusedDisks {
					if u.ID == req.DiskID {
						srcStorageID = u.StorageID
						srcFmt = u.Format
						found = true
						break
					}
				}
			}
			if srcStorageID == "" {
				srcStorageID = cfg.StorageID
			}
		}
		targetDSName := req.TargetStorageID
		if ds := m.datastores[req.TargetStorageID]; ds != nil && ds.Name != "" {
			targetDSName = ds.Name
		}
		m.mu.RUnlock()
		if cfg == nil || !found {
			return nil, fmt.Errorf("disk %s not found on VM", req.DiskID)
		}
		if srcFmt != "raw" {
			srcFmt = "qcow2"
		}
		dstFmt := reqFmt
		if dstFmt == "" {
			dstFmt = srcFmt
		}
		if req.TargetStorageID == srcStorageID && dstFmt == srcFmt {
			return nil, errors.New("cannot migrate disk to the same storage with the same format; select a different storage or change format")
		}
		return m.enqueueTrackedOperation("disk_move", fmt.Sprintf("Migrate %s (%s) -> %s (%s)", req.DiskID, vmName, targetDSName, dstFmt), "move", req.SourceStorageID, "disk", req.DiskID, req.TargetStorageID, vmUUID, vmName, actor, true, true, func(opID string, opCtx context.Context) (string, error) {
			return m.executeMoveVMDisk(opCtx, opID, vmUUID, req.DiskID, req.TargetStorageID, dstFmt, req.DeleteSource, actor)
		})
	}

	srcPath := filepath.Clean(strings.TrimSpace(req.FilePath))
	if srcPath == "" || !filepath.IsAbs(srcPath) {
		return nil, errors.New("valid absolute file_path is required")
	}
	st, err := os.Stat(srcPath)
	if err != nil || st.IsDir() {
		return nil, fmt.Errorf("source file %q not found", srcPath)
	}

	reqContent := "images"
	subDir := "images"
	opKind := "storage_move"
	targetType := "disk"
	switch kind {
	case "iso":
		reqContent = "iso"
		subDir = "isos"
		targetType = "image"
	case "backup":
		reqContent = "backup"
		subDir = "backups"
		targetType = "backup"
	default:
		reqContent = "images"
		subDir = "images"
		targetType = "disk"
	}

	m.mu.RLock()
	dstDS := m.datastores[req.TargetStorageID]
	m.mu.RUnlock()
	if dstDS == nil || !dstDS.Mounted || dstDS.Path == "" {
		return nil, errors.New("target datastore not found or offline")
	}
	if dstDS.Type == "pbs" {
		return nil, errors.New("direct file transfer to PBS datastore is not supported; use Backup Now")
	}
	if !datastoreAllowsContent(dstDS, reqContent) {
		return nil, fmt.Errorf("target datastore %q does not allow %s content", dstDS.Name, reqContent)
	}

	if kind == "disk" {
		reqFmt, err := normalizeDiskFormat(req.TargetFormat)
		if err != nil {
			return nil, err
		}
		srcFmt := "qcow2"
		if info, ierr := inspectDiskImageFile(srcPath); ierr == nil && (info.Format == "raw" || info.Format == "qcow2") {
			srcFmt = info.Format
		} else if strings.HasSuffix(strings.ToLower(srcPath), ".raw") || strings.HasSuffix(strings.ToLower(srcPath), ".img") {
			srcFmt = "raw"
		}
		dstFmt := reqFmt
		if dstFmt == "" {
			dstFmt = srcFmt
		}
		if req.TargetStorageID == req.SourceStorageID && dstFmt == srcFmt {
			return nil, errors.New("cannot migrate disk to the same storage with the same format; select a different storage or change format")
		}
		_, fileName := newUniqueDiskFileName(dstFmt)
		dstDir := filepath.Join(dstDS.Path, "images")
		dstPath := filepath.Join(dstDir, fileName)
		title := fmt.Sprintf("Migrate %s -> %s (%s)", filepath.Base(srcPath), dstDS.Name, dstFmt)
		return m.enqueueTrackedOperation("disk_move", title, "move", req.SourceStorageID, "disk", srcPath, req.TargetStorageID, "", "", actor, true, true, func(opID string, opCtx context.Context) (string, error) {
			if err := os.MkdirAll(dstDir, 0o755); err != nil {
				return "", err
			}
			_ = storage.EnsureNOCOWDir(dstDir)
			tmpDst := dstPath + ".converting.part"
			m.markInFlightPath(tmpDst)
			m.markInFlightPath(dstPath)
			defer m.unmarkInFlightPath(tmpDst)
			defer m.unmarkInFlightPath(dstPath)
			if err := m.runQemuImgConvertWithProgress(opCtx, opID, dstFmt, srcPath, tmpDst); err != nil {
				_ = os.Remove(tmpDst)
				return "", err
			}
			if err := os.Rename(tmpDst, dstPath); err != nil {
				_ = os.Remove(tmpDst)
				return "", err
			}
			if req.DeleteSource && srcPath != dstPath {
				_ = os.Remove(srcPath)
			}
			m.appendLog("Information", actor, "", fmt.Sprintf("Migrated orphan disk %s to %s (%s, delete_source=%v).", filepath.Base(srcPath), dstDS.Name, dstFmt, req.DeleteSource))
			return fmt.Sprintf("Migrated %s to %s (%s)", filepath.Base(srcPath), dstDS.Name, dstFmt), nil
		})
	}

	if kind == "iso" && req.DeleteSource {
		cleanSrc := filepath.Clean(srcPath)
		m.mu.RLock()
		for _, v := range m.vms {
			if v == nil {
				continue
			}
			m.runMu.RLock()
			isRun := m.running[v.UUID] != nil
			m.runMu.RUnlock()
			if !isRun {
				continue
			}
			for _, cd := range v.Hardware.CDROMs {
				if resolvedISO, rerr := m.resolveCDROMHostPathLocked(cd); rerr == nil && filepath.Clean(resolvedISO) == cleanSrc {
					m.mu.RUnlock()
					return nil, fmt.Errorf("ISO %s is mounted in running VM %q; eject it before moving", filepath.Base(srcPath), v.Name)
				}
			}
		}
		m.mu.RUnlock()
	}

	dstDir := filepath.Join(dstDS.Path, subDir)
	dstPath := filepath.Join(dstDir, filepath.Base(srcPath))
	if filepath.Clean(srcPath) == filepath.Clean(dstPath) {
		return nil, errors.New("source and target paths are identical")
	}

	verb := "Copy"
	action := "copy"
	if req.DeleteSource {
		verb = "Move"
		action = "move"
	}
	title := fmt.Sprintf("%s %s -> %s", verb, filepath.Base(srcPath), dstDS.Name)
	return m.enqueueTrackedOperation(opKind, title, action, req.SourceStorageID, targetType, srcPath, req.TargetStorageID, vmUUID, "", actor, true, true, func(opID string, opCtx context.Context) (string, error) {
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return "", err
		}
		if req.DeleteSource {
			if err := os.Rename(srcPath, dstPath); err != nil {
				if cerr := m.copyFileWithProgress(opCtx, opID, srcPath, dstPath, st.Size()); cerr != nil {
					return "", cerr
				}
			}
		} else {
			if cerr := m.copyFileWithProgress(opCtx, opID, srcPath, dstPath, st.Size()); cerr != nil {
				return "", cerr
			}
		}
		if kind == "backup" {
			for _, side := range []string{".notes", ".protected", ".meta.json"} {
				if raw, rerr := os.ReadFile(srcPath + side); rerr == nil {
					_ = os.WriteFile(dstPath+side, raw, 0o644)
				}
			}
		}
		if req.DeleteSource {
			dstInfo, serr := os.Stat(dstPath)
			if serr != nil || dstInfo.Size() != st.Size() {
				return "", fmt.Errorf("refusing to remove source %s: destination verification failed", srcPath)
			}
			_ = os.Remove(srcPath)
			if kind == "backup" {
				_ = os.Remove(srcPath + ".notes")
				_ = os.Remove(srcPath + ".protected")
				_ = os.Remove(srcPath + ".meta.json")
			}
			if kind == "iso" {
				m.updateStoppedVMCDROMPaths(srcPath, dstPath)
			}
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("%s %s to %s (delete_source=%v).", verb, filepath.Base(srcPath), dstDS.Name, req.DeleteSource))
		return fmt.Sprintf("%s %s to %s", verb, filepath.Base(srcPath), dstDS.Name), nil
	})
}

func (m *Manager) updateStoppedVMCDROMPaths(oldPath, newPath string) {
	cleanOld := filepath.Clean(oldPath)
	cleanNew := filepath.Clean(newPath)
	m.mu.Lock()
	newDS, newRel := m.findDatastoreForAbsPathLocked(cleanNew)
	changed := false
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		vmChanged := false
		for i := range v.Hardware.CDROMs {
			resolvedISO, rerr := m.resolveCDROMHostPathLocked(v.Hardware.CDROMs[i])
			if rerr == nil && filepath.Clean(resolvedISO) == cleanOld {
				if newDS != nil && newRel != "" {
					v.Hardware.CDROMs[i].StorageID = newDS.ID
					v.Hardware.CDROMs[i].ISOPath = newRel
				} else {
					v.Hardware.CDROMs[i].ISOPath = cleanNew
				}
				vmChanged = true
			}
		}
		if vmChanged {
			v.Generation++
			v.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if vmDir, err := m.resolveVMDirLocked(v); err == nil && vmDir != "" {
				_ = m.store.WriteFolderVMConfig(vmDir, v)
			}
			changed = true
		}
	}
	var vmsCopy map[string]*VMConfig
	if changed {
		vmsCopy = cloneVMsMap(m.vms)
	}
	m.mu.Unlock()
	if changed {
		_ = m.store.SaveVMs(vmsCopy)
	}
}

// RenameISOImage renames an ISO file inside a configured VM datastore and updates stopped VM CD-ROM references.
func (m *Manager) RenameISOImage(filePath, newName, actor string) (string, error) {
	cleanSrc, err := ValidateVMFolderPath(filePath)
	if err != nil {
		return "", err
	}
	newBase := strings.TrimSpace(newName)
	if newBase == "" || strings.ContainsAny(newBase, "/\\") || newBase == "." || newBase == ".." {
		return "", errors.New("invalid new ISO filename")
	}
	oldExt := strings.ToLower(filepath.Ext(cleanSrc))
	if oldExt != ".iso" && oldExt != ".img" {
		return "", errors.New("only .iso and .img files can be renamed")
	}
	if !strings.HasSuffix(strings.ToLower(newBase), ".iso") && !strings.HasSuffix(strings.ToLower(newBase), ".img") {
		newBase += oldExt
	}
	if _, err := os.Stat(cleanSrc); err != nil {
		return "", fmt.Errorf("ISO file not found: %w", err)
	}

	m.mu.RLock()
	inDatastore := false
	for _, ds := range m.datastores {
		if ds != nil && ds.Path != "" {
			dsClean := filepath.Clean(ds.Path)
			if strings.HasPrefix(cleanSrc, dsClean+string(os.PathSeparator)) {
				inDatastore = true
				break
			}
		}
	}
	if !inDatastore {
		m.mu.RUnlock()
		return "", errors.New("ISO must reside inside a configured VM storage")
	}
	for _, v := range m.vms {
		if v == nil {
			continue
		}
		m.runMu.RLock()
		isRun := m.running[v.UUID] != nil
		m.runMu.RUnlock()
		if !isRun {
			continue
		}
		for _, cd := range v.Hardware.CDROMs {
			if resolvedISO, rerr := m.resolveCDROMHostPathLocked(cd); rerr == nil && filepath.Clean(resolvedISO) == cleanSrc {
				m.mu.RUnlock()
				return "", fmt.Errorf("ISO is mounted in running VM %q; eject or stop the VM first", v.Name)
			}
		}
	}
	m.mu.RUnlock()

	dstPath := filepath.Join(filepath.Dir(cleanSrc), newBase)
	if cleanSrc == dstPath {
		return dstPath, nil
	}
	if _, err := os.Stat(dstPath); err == nil {
		return "", fmt.Errorf("file %q already exists in this storage", newBase)
	}
	if err := os.Rename(cleanSrc, dstPath); err != nil {
		return "", err
	}
	m.updateStoppedVMCDROMPaths(cleanSrc, dstPath)
	m.appendLog("Information", actor, "", fmt.Sprintf("Renamed ISO %s -> %s.", filepath.Base(cleanSrc), newBase))
	return dstPath, nil
}

// StartImportNASISOOperation copies or moves an ISO file from any NAS folder into a target VM datastore's isos/ directory.
func (m *Manager) StartImportNASISOOperation(sourcePath, targetStorageID string, deleteSource bool, actor string) (*VMOperation, error) {
	cleanSrc, err := ValidateVMFolderPath(sourcePath)
	if err != nil {
		return nil, err
	}
	low := strings.ToLower(filepath.Base(cleanSrc))
	if !strings.HasSuffix(low, ".iso") && !strings.HasSuffix(low, ".img") {
		return nil, errors.New("selected file must be an .iso or .img file")
	}
	st, err := os.Stat(cleanSrc)
	if err != nil || st.IsDir() {
		return nil, fmt.Errorf("source ISO %q not found", cleanSrc)
	}

	m.mu.RLock()
	if strings.TrimSpace(targetStorageID) == "" {
		targetStorageID = m.settings.DefaultStorageID
	}
	dstDS := m.datastores[targetStorageID]
	m.mu.RUnlock()
	if dstDS == nil || !dstDS.Mounted || dstDS.Path == "" {
		return nil, errors.New("target datastore not found or offline")
	}
	if !datastoreAllowsContent(dstDS, "iso") {
		return nil, fmt.Errorf("target datastore %q does not allow ISO images", dstDS.Name)
	}
	dstDir := filepath.Join(dstDS.Path, "isos")
	dstPath := filepath.Join(dstDir, filepath.Base(cleanSrc))
	if cleanSrc == filepath.Clean(dstPath) {
		return nil, errors.New("source ISO is already in target storage")
	}

	verb := "Import"
	if deleteSource {
		verb = "Move"
	}
	title := fmt.Sprintf("%s ISO %s -> %s", verb, filepath.Base(cleanSrc), dstDS.Name)
	return m.enqueueTrackedOperation("storage_move", title, "import_iso", "", "image", cleanSrc, targetStorageID, "", "", actor, true, true, func(opID string, opCtx context.Context) (string, error) {
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return "", err
		}
		if deleteSource {
			if err := os.Rename(cleanSrc, dstPath); err != nil {
				if cerr := m.copyFileWithProgress(opCtx, opID, cleanSrc, dstPath, st.Size()); cerr != nil {
					return "", cerr
				}
				_ = os.Remove(cleanSrc)
			}
		} else {
			if cerr := m.copyFileWithProgress(opCtx, opID, cleanSrc, dstPath, st.Size()); cerr != nil {
				return "", cerr
			}
		}
		m.appendLog("Information", actor, "", fmt.Sprintf("%s ISO %s to %s.", verb, filepath.Base(cleanSrc), dstDS.Name))
		return fmt.Sprintf("%s %s to %s", verb, filepath.Base(cleanSrc), dstDS.Name), nil
	})
}

func (m *Manager) copyFileWithProgress(ctx context.Context, opID, srcPath, dstPath string, totalBytes int64) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	tmpPath := dstPath + ".part"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if tmpPath != "" {
			_ = out.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	buf := make([]byte, 1024*1024)
	var done int64
	started := time.Now()
	lastTick := time.Time{}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			now := time.Now()
			if now.Sub(lastTick) >= 250*time.Millisecond || done == totalBytes {
				lastTick = now
				elapsed := now.Sub(started).Seconds()
				var speed int64
				var eta int64
				if elapsed > 0.1 {
					speed = int64(float64(done) / elapsed)
					if speed > 0 && totalBytes > done {
						eta = (totalBytes - done) / speed
					}
				}
				pct := 0.0
				if totalBytes > 0 {
					pct = float64(done) / float64(totalBytes) * 100.0
				}
				m.updateOperation(opID, "Transferring file", pct, done, totalBytes, speed, eta, "")
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	tmpPath = ""
	return nil
}
