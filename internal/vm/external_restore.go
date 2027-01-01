// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

// ExternalVMRestoreBeginRequest starts a streaming VM restore tracked in VMM operations.
type ExternalVMRestoreBeginRequest struct {
	Mode            string `json:"mode"`
	TargetVMUUID    string `json:"target_vm_uuid,omitempty"`
	Name            string `json:"name,omitempty"`
	TargetStorageID string `json:"target_storage_id,omitempty"`
	TotalBytes      int64  `json:"total_bytes,omitempty"`
	Actor           string `json:"actor,omitempty"`
}

// ExternalVMRestoreBeginResponse returns the target directory and VMM operation ID.
type ExternalVMRestoreBeginResponse struct {
	OpID       string `json:"op_id"`
	VMUUID     string `json:"vm_uuid"`
	VMName     string `json:"vm_name"`
	StorageID  string `json:"storage_id"`
	DstDir     string `json:"dst_dir"`
	CreatedNew bool   `json:"created_new"`
}

// ExternalVMRestoreProgressRequest updates live streaming restore progress.
type ExternalVMRestoreProgressRequest struct {
	OpID       string  `json:"op_id"`
	Phase      string  `json:"phase,omitempty"`
	Percent    float64 `json:"percent"`
	BytesDone  int64   `json:"bytes_done"`
	BytesTotal int64   `json:"bytes_total"`
	Line       string  `json:"line,omitempty"`
}

// ExternalVMRestoreFinishRequest finalizes or rolls back a streaming VM restore.
type ExternalVMRestoreFinishRequest struct {
	OpID       string `json:"op_id"`
	VMUUID     string `json:"vm_uuid"`
	StorageID  string `json:"storage_id"`
	DstDir     string `json:"dst_dir"`
	Mode       string `json:"mode"`
	Name       string `json:"name,omitempty"`
	CreatedNew bool   `json:"created_new"`
	Success    bool   `json:"success"`
	StartAfter bool   `json:"start_after,omitempty"`
	Error      string `json:"error,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

func (m *Manager) resolveRestoreDatastoreLocked(targetStorageID string) (*VMDatastore, error) {
	reqID := strings.TrimSpace(targetStorageID)
	isEligible := func(ds *VMDatastore) bool {
		if ds == nil || !ds.Enabled || strings.EqualFold(ds.Type, "pbs") || strings.TrimSpace(ds.Path) == "" {
			return false
		}
		if len(ds.ContentTypes) > 0 && !datastoreAllowsContent(ds, "images") {
			return false
		}
		if strings.HasPrefix(ds.Path, "/mnt/volumes/") {
			parts := strings.Split(strings.TrimPrefix(ds.Path, "/mnt/volumes/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", parts[0]))
				if !st.Mounted || st.ReadOnly {
					return false
				}
			}
		} else if ds.Type == "nfs" && !isMountPoint(ds.Path) {
			return false
		}
		return true
	}

	if reqID != "" {
		if ds := m.datastores[reqID]; isEligible(ds) {
			cp := *ds
			return &cp, nil
		}
		for _, ds := range m.datastores {
			if isEligible(ds) && ds.VolumeID == reqID && ds.IsDefault {
				cp := *ds
				return &cp, nil
			}
		}
		for _, ds := range m.datastores {
			if isEligible(ds) && ds.VolumeID == reqID {
				cp := *ds
				return &cp, nil
			}
		}
		return nil, fmt.Errorf("target VM storage %q not found or offline on this host", reqID)
	}

	if ds := m.datastores[m.settings.DefaultStorageID]; isEligible(ds) {
		cp := *ds
		return &cp, nil
	}
	for _, ds := range m.datastores {
		if isEligible(ds) && ds.IsDefault {
			cp := *ds
			return &cp, nil
		}
	}
	for _, ds := range m.datastores {
		if isEligible(ds) {
			cp := *ds
			return &cp, nil
		}
	}
	return nil, errors.New("no healthy mounted VM storage pool is available on this host")
}

// BeginExternalRestore creates or locks the target VM and starts a tracked vm_restore operation.
func (m *Manager) BeginExternalRestore(ctx context.Context, req ExternalVMRestoreBeginRequest) (ExternalVMRestoreBeginResponse, error) {
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "backup-center"
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "in_place" {
		mode = "new_clone"
	}
	targetUUID := strings.ToLower(strings.TrimSpace(req.TargetVMUUID))

	m.mu.Lock()
	ds, err := m.resolveRestoreDatastoreLocked(req.TargetStorageID)
	if err != nil {
		m.mu.Unlock()
		return ExternalVMRestoreBeginResponse{}, err
	}

	var existing *VMConfig
	if mode == "in_place" && targetUUID != "" {
		existing = m.vms[targetUUID]
		if existing != nil {
			if err := m.checkVMEditAllowedLocked(existing); err != nil {
				m.mu.Unlock()
				return ExternalVMRestoreBeginResponse{}, err
			}
		}
	}
	m.mu.Unlock()

	if existing != nil {
		m.runMu.RLock()
		rs := m.running[targetUUID]
		m.runMu.RUnlock()
		if rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting") {
			_ = m.shutdownVMInternal(ctx, targetUUID, true, actor)
			time.Sleep(1500 * time.Millisecond)
		}

		m.mu.Lock()
		cur := m.vms[targetUUID]
		if cur == nil {
			m.mu.Unlock()
			return ExternalVMRestoreBeginResponse{}, fmt.Errorf("VM %s disappeared", targetUUID)
		}
		if err := m.checkVMEditAllowedLocked(cur); err != nil {
			m.mu.Unlock()
			return ExternalVMRestoreBeginResponse{}, err
		}
		cur.Lock = "restore"
		displayName := cur.Name
		m.mu.Unlock()

		dstDir := filepath.Join(ds.Path, "vms", cur.UUID)
		if err := ensureVMFolderLayout(dstDir, ds.Type == "local_btrfs"); err != nil {
			m.mu.Lock()
			if v := m.vms[cur.UUID]; v != nil && v.Lock == "restore" {
				v.Lock = ""
			}
			m.mu.Unlock()
			return ExternalVMRestoreBeginResponse{}, err
		}
		_ = os.WriteFile(filepath.Join(dstDir, ".migrating"), []byte(time.Now().UTC().Format(time.RFC3339)), 0o644)

		op, _ := m.startOperationWithTarget("vm_restore", fmt.Sprintf("Restore VM %q", displayName), "restore", ds.ID, "vm", cur.UUID, ds.ID, cur.UUID, displayName, actor, false)
		m.updateOperation(op.ID, "Restoring virtual machine...", 2, 0, req.TotalBytes, -1, -1, "Receiving backup stream into "+ds.Name)
		go m.publishTaskEvent("vms.changed", map[string]any{"reason": "restore_begin", "vm_uuid": cur.UUID})
		return ExternalVMRestoreBeginResponse{
			OpID:       op.ID,
			VMUUID:     cur.UUID,
			VMName:     displayName,
			StorageID:  ds.ID,
			DstDir:     dstDir,
			CreatedNew: false,
		}, nil
	}

	// Create placeholder VM so it appears immediately in VMM with status "restoring"
	vmName := strings.TrimSpace(req.Name)
	if vmName == "" {
		vmName = "restored-vm"
	}
	placeholder := VMConfig{
		Name:         vmName,
		StorageID:    ds.ID,
		StorageGroup: ds.StorageGroup,
		PathMode:     "datastore",
		Lock:         "restore",
		Hardware: VMHardware{
			Sockets: 1,
			Cores:   2,
			CPUType: "host",
			MemoryMB: 2048,
			BIOS:    "ovmf",
			Machine: "q35",
			SCSIHW:  "virtio-scsi-single",
			Display: VMDisplay{Type: "std", VRAMMB: 16},
		},
	}
	if mode == "in_place" && targetUUID != "" {
		placeholder.UUID = targetUUID
	}
	created, err := m.CreateVM(ctx, placeholder, actor)
	if err != nil {
		return ExternalVMRestoreBeginResponse{}, err
	}
	dstDir := filepath.Join(ds.Path, "vms", created.UUID)
	if err := ensureVMFolderLayout(dstDir, ds.Type == "local_btrfs"); err != nil {
		_ = m.DeleteVM(created.UUID, true, actor)
		return ExternalVMRestoreBeginResponse{}, err
	}
	_ = os.WriteFile(filepath.Join(dstDir, ".migrating"), []byte(time.Now().UTC().Format(time.RFC3339)), 0o644)

	op, _ := m.startOperationWithTarget("vm_restore", fmt.Sprintf("Restore VM %q", created.Name), "restore", ds.ID, "vm", created.UUID, ds.ID, created.UUID, created.Name, actor, false)
	m.updateOperation(op.ID, "Restoring virtual machine...", 2, 0, req.TotalBytes, -1, -1, "Receiving backup stream into "+ds.Name)
	go m.publishTaskEvent("vms.changed", map[string]any{"reason": "restore_begin", "vm_uuid": created.UUID})

	return ExternalVMRestoreBeginResponse{
		OpID:       op.ID,
		VMUUID:     created.UUID,
		VMName:     created.Name,
		StorageID:  ds.ID,
		DstDir:     dstDir,
		CreatedNew: true,
	}, nil
}

// UpdateExternalRestore pushes streaming byte/percent progress to an active vm_restore operation.
func (m *Manager) UpdateExternalRestore(req ExternalVMRestoreProgressRequest) {
	if strings.TrimSpace(req.OpID) == "" {
		return
	}
	m.updateOperation(req.OpID, req.Phase, req.Percent, req.BytesDone, req.BytesTotal, -1, -1, req.Line)
}

// FinishExternalRestore finalizes restored vm.json metadata, clears locks, or rolls back on failure.
func (m *Manager) FinishExternalRestore(ctx context.Context, req ExternalVMRestoreFinishRequest) error {
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "backup-center"
	}
	if strings.TrimSpace(req.DstDir) != "" {
		_ = os.Remove(filepath.Join(req.DstDir, ".migrating"))
	}

	if !req.Success {
		m.mu.Lock()
		if cur := m.vms[req.VMUUID]; cur != nil && cur.Lock == "restore" {
			cur.Lock = ""
		}
		m.mu.Unlock()
		if req.CreatedNew && req.VMUUID != "" {
			_ = m.DeleteVM(req.VMUUID, true, actor)
			if strings.TrimSpace(req.DstDir) != "" {
				_ = os.RemoveAll(req.DstDir)
			}
		}
		if req.OpID != "" {
			m.finishOperation(req.OpID, "failed", "", firstNonEmptyVM(req.Error, "VM restore failed"))
		}
		go m.publishTaskEvent("vms.changed", map[string]any{"reason": "restore_failed", "vm_uuid": req.VMUUID})
		return nil
	}

	var parsed *VMConfig
	if strings.TrimSpace(req.DstDir) != "" {
		parsed, _ = parseCandidateVMConfigFromDir(req.DstDir)
	}

	// Discover and inspect restored disk images BEFORE acquiring m.mu.Lock() so slow NFS/qemu-img never stalls /healthz.
	type discoveredDiskMeta struct {
		fileName    string
		format      string
		virtualSize uint64
	}
	disksDir := filepath.Join(req.DstDir, "disks")
	diskFilesByName := make(map[string]discoveredDiskMeta)
	var diskFilesOrder []string
	if diskEnts, rerr := os.ReadDir(disksDir); rerr == nil {
		for _, de := range diskEnts {
			if de.IsDir() || strings.HasPrefix(de.Name(), ".") {
				continue
			}
			full := filepath.Clean(filepath.Join(disksDir, de.Name()))
			info, ierr := inspectDiskImageFile(full)
			sz := info.VirtualSize
			fmtStr := info.Format
			if ierr != nil || fmtStr == "" {
				if fi, serr := de.Info(); serr == nil {
					sz = uint64(fi.Size())
				}
				fmtStr = strings.TrimPrefix(strings.ToLower(filepath.Ext(de.Name())), ".")
			}
			diskFilesByName[de.Name()] = discoveredDiskMeta{
				fileName:    de.Name(),
				format:      fmtStr,
				virtualSize: sz,
			}
			diskFilesOrder = append(diskFilesOrder, de.Name())
		}
	}

	m.mu.Lock()
	cur := m.vms[req.VMUUID]
	if cur == nil {
		m.mu.Unlock()
		if req.OpID != "" {
			m.finishOperation(req.OpID, "failed", "", "restored VM record missing")
		}
		return fmt.Errorf("VM %s not found", req.VMUUID)
	}
	ds := m.datastores[req.StorageID]
	var next VMConfig
	if parsed != nil {
		next = *parsed
	} else {
		next = *cur
	}
	next.SchemaVersion = CurrentVMSchemaVersion
	next.UUID = cur.UUID
	next.VMID = cur.VMID
	next.Generation = cur.Generation + 1
	next.OwnerNodeID = cur.OwnerNodeID
	next.CreatedAt = cur.CreatedAt
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	next.Lock = ""
	next.Snapshots = nil
	next.PathMode = "datastore"
	next.StorageID = req.StorageID
	if ds != nil {
		next.StorageGroup = ds.StorageGroup
	}
	next.VMDirRel = filepath.ToSlash(filepath.Join("vms", cur.UUID))
	next.CustomDir = ""
	next.Options.SMBIOS.UUID = cur.UUID

	wantName := strings.TrimSpace(req.Name)
	if wantName != "" {
		next.Name = DeduplicateVMName(wantName, m.vms, cur.UUID)
	} else if strings.TrimSpace(next.Name) == "" {
		next.Name = cur.Name
	} else {
		next.Name = DeduplicateVMName(next.Name, m.vms, cur.UUID)
	}

	if strings.ToLower(strings.TrimSpace(req.Mode)) != "in_place" {
		for i := range next.Hardware.Networks {
			var macB [3]byte
			_, _ = rand.Read(macB[:])
			next.Hardware.Networks[i].MAC = fmt.Sprintf("52:54:00:%02X:%02X:%02X", macB[0], macB[1], macB[2])
		}
	}

	usedDiskFiles := make(map[string]bool)
	rebindDisk := func(storageID, volRef, customPath *string, format *string, sizeBytes *uint64) bool {
		base := filepath.Base(strings.TrimSpace(*volRef))
		if base == "" || base == "." {
			base = filepath.Base(strings.TrimSpace(*customPath))
		}
		if base != "" && base != "." {
			if meta, ok := diskFilesByName[base]; ok {
				*storageID = req.StorageID
				*volRef = filepath.ToSlash(filepath.Join("vms", cur.UUID, "disks", base))
				*customPath = ""
				usedDiskFiles[base] = true
				if *format == "" {
					*format = meta.format
				}
				if *sizeBytes == 0 {
					*sizeBytes = meta.virtualSize
				}
				return true
			}
		}
		return false
	}

	keptDisks := make([]VMDisk, 0, len(next.Hardware.Disks))
	for i := range next.Hardware.Disks {
		d := next.Hardware.Disks[i]
		if rebindDisk(&d.StorageID, &d.VolumeRef, &d.CustomPath, &d.Format, &d.SizeBytes) {
			keptDisks = append(keptDisks, d)
		}
	}
	for _, fname := range diskFilesOrder {
		low := strings.ToLower(fname)
		if !strings.HasSuffix(low, ".qcow2") && !strings.HasSuffix(low, ".raw") && !strings.HasSuffix(low, ".img") {
			continue
		}
		if usedDiskFiles[fname] {
			continue
		}
		meta := diskFilesByName[fname]
		keptDisks = append(keptDisks, VMDisk{
			ID:         fmt.Sprintf("scsi%d", len(keptDisks)),
			StorageID:  req.StorageID,
			VolumeRef:  filepath.ToSlash(filepath.Join("vms", cur.UUID, "disks", fname)),
			Format:     meta.format,
			Controller: "virtio-scsi-single",
			SizeBytes:  meta.virtualSize,
			Backup:     true,
		})
	}
	next.Hardware.Disks = keptDisks
	next.Hardware.UnusedDisks = nil
	if next.Hardware.EFIDisk != nil {
		next.Hardware.EFIDisk.StorageID = req.StorageID
	}
	if next.Hardware.TPM != nil {
		next.Hardware.TPM.StorageID = req.StorageID
	}
	if next.Hardware.CloudInit != nil {
		next.Hardware.CloudInit.StorageID = req.StorageID
	}
	for i := range next.Hardware.CDROMs {
		cd := &next.Hardware.CDROMs[i]
		if cd.ISOPath == "" {
			continue
		}
		if hp, herr := m.resolveCDROMHostPathLocked(*cd); herr != nil || hp == "" {
			cd.StorageID = ""
			cd.ISOPath = ""
		} else if st, serr := os.Stat(hp); serr != nil || st.IsDir() {
			cd.StorageID = ""
			cd.ISOPath = ""
		}
	}

	m.vms[cur.UUID] = &next
	finalName := next.Name
	vmsCopy := cloneVMsMap(m.vms)
	m.mu.Unlock()

	if strings.TrimSpace(req.DstDir) != "" {
		if raw, merr := json.MarshalIndent(&next, "", "  "); merr == nil {
			_ = os.WriteFile(filepath.Join(req.DstDir, "vm.json"), append(raw, '\n'), 0o640)
		}
	}
	_ = m.store.SaveVMs(vmsCopy)
	if req.OpID != "" {
		m.finishOperation(req.OpID, "completed", fmt.Sprintf("Restored VM %q", finalName), "")
	}
	go m.publishTaskEvent("vms.changed", map[string]any{"reason": "restore_finished", "vm_uuid": cur.UUID})

	if req.StartAfter {
		go func() {
			_ = m.StartVM(context.Background(), cur.UUID, actor)
		}()
	}
	return nil
}

func firstNonEmptyVM(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ExternalVMBackupBeginRequest starts a streaming VM backup tracked in VMM operations.
type ExternalVMBackupBeginRequest struct {
	VMUUID     string `json:"vm_uuid"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

// ExternalVMBackupBeginResponse returns the VMM operation ID and resolved VM metadata.
type ExternalVMBackupBeginResponse struct {
	OpID      string `json:"op_id"`
	VMUUID    string `json:"vm_uuid"`
	VMName    string `json:"vm_name"`
	StorageID string `json:"storage_id"`
}

// ExternalVMBackupProgressRequest updates live streaming backup progress.
type ExternalVMBackupProgressRequest struct {
	OpID       string  `json:"op_id"`
	Phase      string  `json:"phase,omitempty"`
	Percent    float64 `json:"percent"`
	BytesDone  int64   `json:"bytes_done"`
	BytesTotal int64   `json:"bytes_total"`
	Line       string  `json:"line,omitempty"`
}

// ExternalVMBackupFinishRequest completes or fails a tracked external VM backup operation.
type ExternalVMBackupFinishRequest struct {
	OpID      string `json:"op_id"`
	VMUUID    string `json:"vm_uuid"`
	Success   bool   `json:"success"`
	BytesDone int64  `json:"bytes_done,omitempty"`
	Error     string `json:"error,omitempty"`
	Actor     string `json:"actor,omitempty"`
}

// BeginExternalBackup creates a tracked vm_backup operation so Backup Center backups appear live in VMM.
func (m *Manager) BeginExternalBackup(_ context.Context, req ExternalVMBackupBeginRequest) (ExternalVMBackupBeginResponse, error) {
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "backup-center"
	}
	vmUUID := strings.ToLower(strings.TrimSpace(req.VMUUID))
	if vmUUID == "" {
		return ExternalVMBackupBeginResponse{}, errors.New("vm_uuid is required")
	}

	m.mu.RLock()
	cfg := m.vms[vmUUID]
	if cfg == nil {
		m.mu.RUnlock()
		return ExternalVMBackupBeginResponse{}, fmt.Errorf("VM %s not found", vmUUID)
	}
	vmName := cfg.Name
	storageID := cfg.StorageID
	m.mu.RUnlock()

	op, _ := m.startOperationWithTarget("vm_backup", fmt.Sprintf("Backup VM %q", vmName), "backup", storageID, "vm", vmUUID, storageID, vmUUID, vmName, actor, false)
	m.updateOperation(op.ID, "Preparing VM snapshot...", 5, 0, req.TotalBytes, -1, -1, fmt.Sprintf("Starting backup of %q", vmName))
	go m.publishTaskEvent("vms.changed", map[string]any{"reason": "backup_begin", "vm_uuid": vmUUID})

	return ExternalVMBackupBeginResponse{
		OpID:      op.ID,
		VMUUID:    vmUUID,
		VMName:    vmName,
		StorageID: storageID,
	}, nil
}

// UpdateExternalBackup pushes streaming byte/percent progress to an active vm_backup operation.
func (m *Manager) UpdateExternalBackup(req ExternalVMBackupProgressRequest) {
	if strings.TrimSpace(req.OpID) == "" {
		return
	}
	m.updateOperation(req.OpID, req.Phase, req.Percent, req.BytesDone, req.BytesTotal, -1, -1, req.Line)
}

// FinishExternalBackup marks a tracked vm_backup operation completed or failed.
func (m *Manager) FinishExternalBackup(req ExternalVMBackupFinishRequest) {
	vmUUID := strings.ToLower(strings.TrimSpace(req.VMUUID))
	vmName := vmUUID
	if vmUUID != "" {
		m.mu.RLock()
		if cfg := m.vms[vmUUID]; cfg != nil && cfg.Name != "" {
			vmName = cfg.Name
		}
		m.mu.RUnlock()
	}
	if strings.TrimSpace(req.OpID) != "" {
		if req.Success {
			m.finishOperation(req.OpID, "completed", fmt.Sprintf("Backed up VM %q", vmName), "")
		} else {
			m.finishOperation(req.OpID, "failed", "", firstNonEmptyVM(req.Error, "VM backup failed"))
		}
	}
	go m.publishTaskEvent("vms.changed", map[string]any{"reason": "backup_finished", "vm_uuid": vmUUID})
}
