// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"archive/tar"
	"context"
	"encoding/xml"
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

// VMJob tracks background import/backup/restore progress for SSE and polling.
type VMJob struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"` // "import" | "backup" | "restore"
	Status     string  `json:"status"` // "running" | "completed" | "failed"
	Percent    float64 `json:"percent"`
	Message    string  `json:"message"`
	VMUUID     string  `json:"vm_uuid,omitempty"`
	VMID       int     `json:"vmid,omitempty"`
	Error      string  `json:"error,omitempty"`
	StartedAt  string  `json:"started_at"`
	FinishedAt string  `json:"finished_at,omitempty"`
}

// ImportInspectRequest inspects a .vma*, .ova, or disk image file.
type ImportInspectRequest struct {
	Method   string `json:"method"` // "vma" | "ova" | "disk"
	FilePath string `json:"file_path"`
}

// ImportInspectResponse previews detected VM configuration and disks.
type ImportInspectResponse struct {
	Method   string          `json:"method"`
	FilePath string          `json:"file_path"`
	VM       *VMConfig       `json:"vm,omitempty"`
	Devices  []VMADeviceInfo `json:"devices,omitempty"`
}

// StartImportRequest launches an asynchronous VM import/restore job.
func (m *Manager) InspectImportArchive(req ImportInspectRequest) (ImportInspectResponse, error) {
	path := filepath.Clean(strings.TrimSpace(req.FilePath))
	if path == "" || !filepath.IsAbs(path) {
		return ImportInspectResponse{}, errors.New("valid absolute file path is required")
	}
	method := strings.ToLower(strings.TrimSpace(req.Method))
	if method == "" {
		low := strings.ToLower(path)
		switch {
		case strings.Contains(low, ".vma"):
			method = "vma"
		case strings.HasSuffix(low, ".ova"):
			method = "ova"
		default:
			method = "disk"
		}
	}

	switch method {
	case "vma":
		res, err := InspectVMA(path)
		if err != nil {
			return ImportInspectResponse{}, err
		}
		return ImportInspectResponse{
			Method:   "vma",
			FilePath: path,
			VM:       res.ParsedVM,
			Devices:  res.Devices,
		}, nil

	case "ova":
		vmCfg, devs, err := inspectOVAHeader(path)
		if err != nil {
			return ImportInspectResponse{}, err
		}
		return ImportInspectResponse{
			Method:   "ova",
			FilePath: path,
			VM:       vmCfg,
			Devices:  devs,
		}, nil

	case "disk":
		info, err := inspectDiskImageFile(path)
		if err != nil {
			return ImportInspectResponse{}, err
		}
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		vmCfg := &VMConfig{
			Name: sanitizeVMNameSlug(base),
			Hardware: VMHardware{
				MemoryMB: 2048,
				Sockets:  1,
				Cores:    2,
				BIOS:     "seabios",
				Machine:  "i440fx",
				SCSIHW:   "virtio-scsi-single",
				Display:  VMDisplay{Type: "std"},
				Disks: []VMDisk{
					{ID: "scsi0", Format: "qcow2", Controller: "virtio-scsi-single", SizeBytes: info.VirtualSize, Backup: true},
				},
			},
		}
		return ImportInspectResponse{
			Method:   "disk",
			FilePath: path,
			VM:       vmCfg,
			Devices:  []VMADeviceInfo{{DevID: 1, Name: filepath.Base(path), Size: info.VirtualSize}},
		}, nil

	case "folder":
		cleanDir, verr := ValidateVMFolderPath(path)
		if verr != nil {
			return ImportInspectResponse{}, verr
		}
		vmCfg, perr := parseCandidateVMConfigFromDir(cleanDir)
		if perr != nil {
			return ImportInspectResponse{}, perr
		}
		var devs []VMADeviceInfo
		for i, d := range vmCfg.Hardware.Disks {
			devs = append(devs, VMADeviceInfo{
				DevID: i + 1,
				Name:  filepath.Base(d.VolumeRef + d.CustomPath),
				Size:  d.SizeBytes,
			})
		}
		return ImportInspectResponse{
			Method:   "folder",
			FilePath: cleanDir,
			VM:       vmCfg,
			Devices:  devs,
		}, nil

	default:
		return ImportInspectResponse{}, fmt.Errorf("unsupported import method %q", req.Method)
	}
}

func inspectOVAHeader(path string) (*VMConfig, []VMADeviceInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()

	tr := tar.NewReader(f)
	var ovfXML []byte
	var devs []VMADeviceInfo
	devIdx := 1
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		low := strings.ToLower(hdr.Name)
		if strings.HasSuffix(low, ".ovf") && len(ovfXML) == 0 {
			ovfXML, _ = io.ReadAll(io.LimitReader(tr, 2<<20))
		} else if strings.HasSuffix(low, ".vmdk") || strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".raw") {
			devs = append(devs, VMADeviceInfo{DevID: devIdx, Name: filepath.Base(hdr.Name), Size: uint64(hdr.Size)})
			devIdx++
		}
	}

	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	var parsed struct {
		VirtualSystem struct {
			Name string `xml:"Name"`
		} `xml:"VirtualSystem"`
	}
	if len(ovfXML) > 0 && xml.Unmarshal(ovfXML, &parsed) == nil && strings.TrimSpace(parsed.VirtualSystem.Name) != "" {
		name = parsed.VirtualSystem.Name
	}
	cfg := &VMConfig{
		Name: name,
		Hardware: VMHardware{
			MemoryMB: 2048,
			Sockets:  1,
			Cores:    2,
			BIOS:     "seabios",
			Machine:  "i440fx",
			SCSIHW:   "virtio-scsi-single",
			Display:  VMDisplay{Type: "std"},
		},
	}
	for i, d := range devs {
		cfg.Hardware.Disks = append(cfg.Hardware.Disks, VMDisk{
			ID:         fmt.Sprintf("scsi%d", i),
			Format:     "qcow2",
			Controller: "virtio-scsi-single",
			SizeBytes:  d.Size,
			Backup:     true,
		})
	}
	return cfg, devs, nil
}

// ImportVMRequest configures target datastore, bridge, and name overrides during VM import.
type ImportVMRequest struct {
	Method          string `json:"method"` // "vma" | "ova" | "disk"
	FilePath        string `json:"file_path"`
	Name            string `json:"name,omitempty"`
	TargetStorageID string `json:"target_storage_id,omitempty"`
	TargetBridge    string `json:"target_bridge,omitempty"`
	DiskFormat      string `json:"disk_format,omitempty"` // "qcow2" | "raw"
	StartAfter      bool   `json:"start_after,omitempty"`
}

func (m *Manager) StartImportJob(ctx context.Context, req ImportVMRequest, actor string) (VMJob, error) {
	insp, err := m.InspectImportArchive(ImportInspectRequest{Method: req.Method, FilePath: req.FilePath})
	if err != nil {
		return VMJob{}, err
	}
	job := VMJob{
		ID:        newShortID("vmjob"),
		Kind:      "import",
		Status:    "running",
		Percent:   5,
		Message:   "Preparing VM import...",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	m.setJob(job)
	op, _ := m.startOperationWithTarget("vm_import", fmt.Sprintf("Import VM (%s)", filepath.Base(insp.FilePath)), "import", req.TargetStorageID, "vm", filepath.Base(insp.FilePath), req.TargetStorageID, "", req.Name, actor, false)

	go func() {
		bgCtx := context.Background()
		if insp.Method == "folder" {
			m.updateJobProgress(job.ID, 25, "Importing VM folder...")
			reg, ferr := m.ImportVMFromFolder(bgCtx, insp.FilePath, req.Name, req.TargetStorageID, req.TargetBridge, false, req.StartAfter, actor)
			if ferr != nil {
				m.finishOperation(op.ID, "failed", "", ferr.Error())
				m.failJob(job.ID, ferr.Error())
				return
			}
			m.opMu.Lock()
			if curOp := m.operations[op.ID]; curOp != nil {
				curOp.VMUUID = reg.UUID
				curOp.VMName = reg.Name
			}
			m.opMu.Unlock()
			msg := fmt.Sprintf("Imported VM %q from folder.", reg.Name)
			m.finishOperation(op.ID, "completed", msg, "")
			m.completeJob(job.ID, reg.UUID, msg)
			return
		}
		vmCfg := insp.VM
		if vmCfg == nil {
			vmCfg = &VMConfig{Name: "imported-vm"}
		}
		if strings.TrimSpace(req.Name) != "" {
			vmCfg.Name = strings.TrimSpace(req.Name)
		}
		if req.TargetStorageID != "" {
			vmCfg.StorageID = req.TargetStorageID
		}
		if req.TargetBridge != "" {
			if len(vmCfg.Hardware.Networks) == 0 {
				vmCfg.Hardware.Networks = []VMNIC{{ID: "net0", Model: "virtio", MAC: GenerateMAC()}}
			}
			for i := range vmCfg.Hardware.Networks {
				vmCfg.Hardware.Networks[i].Bridge = req.TargetBridge
			}
		}
		diskFmt := req.DiskFormat
		if diskFmt != "raw" {
			diskFmt = "qcow2"
		}
		origDisks := vmCfg.Hardware.Disks
		vmCfg.Hardware.Disks = nil

		created, cerr := m.CreateVM(bgCtx, *vmCfg, actor)
		if cerr != nil {
			m.finishOperation(op.ID, "failed", "", cerr.Error())
			m.failJob(job.ID, cerr.Error())
			return
		}
		m.opMu.Lock()
		if curOp := m.operations[op.ID]; curOp != nil {
			curOp.VMUUID = created.UUID
			curOp.VMName = created.Name
		}
		m.opMu.Unlock()
		m.updateOperation(op.ID, "Importing disks", 20, -1, -1, -1, -1, fmt.Sprintf("Provisioned VM %q", created.Name))
		m.mu.RLock()
		vmDir, _ := m.resolveVMDirLocked(created)
		m.mu.RUnlock()
		disksDir := filepath.Join(vmDir, "disks")
		_ = os.MkdirAll(disksDir, 0o750)
		_ = storage.EnsureNOCOWDir(disksDir)

		var srcStat os.FileInfo
		if s, serr := os.Stat(insp.FilePath); serr == nil {
			srcStat = s
		}
		if srcStat != nil {
			if ferr := checkPathFreeSpace(disksDir, uint64(srcStat.Size())); ferr != nil {
				_ = m.DeleteVM(created.UUID, true, actor)
				m.finishOperation(op.ID, "failed", "", ferr.Error())
				m.failJob(job.ID, ferr.Error())
				return
			}
		}

		switch insp.Method {
		case "vma":
			tmpRaw := filepath.Join(vmDir, ".vma-extract")
			extRes, eerr := ExtractVMA(insp.FilePath, tmpRaw, func(pct float64) {
				m.updateJobProgress(job.ID, 10+pct*0.6, "Extracting Proxmox VMA disk streams...")
			})
			if eerr != nil {
				_ = os.RemoveAll(tmpRaw)
				m.failJob(job.ID, eerr.Error())
				return
			}
			for i, dev := range extRes.Devices {
				slotID := fmt.Sprintf("scsi%d", i)
				ctrl := created.Hardware.SCSIHW
				discard := true
				if i < len(origDisks) {
					slotID = origDisks[i].ID
					ctrl = origDisks[i].Controller
					discard = origDisks[i].Discard
				}
				diskUUID, fileName := newUniqueDiskFileName(diskFmt)
				dstPath := filepath.Join(disksDir, fileName)
				if diskFmt == "raw" {
					if rerr := os.Rename(dev.OutPath, dstPath); rerr != nil {
						_ = os.RemoveAll(tmpRaw)
						_ = m.DeleteVM(created.UUID, true, actor)
						m.finishOperation(op.ID, "failed", "", rerr.Error())
						m.failJob(job.ID, rerr.Error())
						return
					}
				} else {
					m.updateJobProgress(job.ID, 75, fmt.Sprintf("Converting %s to qcow2...", dev.Name))
					if out, convErr := exec.Command("qemu-img", "convert", "-f", "raw", "-O", "qcow2", dev.OutPath, dstPath).CombinedOutput(); convErr != nil {
						_ = os.RemoveAll(tmpRaw)
						m.failJob(job.ID, fmt.Sprintf("qemu-img convert: %v (%s)", convErr, strings.TrimSpace(string(out))))
						return
					}
				}
				created.Hardware.Disks = append(created.Hardware.Disks, VMDisk{
					ID:         slotID,
					DiskUUID:   diskUUID,
					StorageID:  created.StorageID,
					VolumeRef:  filepath.Join(created.VMDirRel, "disks", filepath.Base(dstPath)),
					Format:     diskFmt,
					SizeBytes:  dev.Size,
					Controller: ctrl,
					Discard:    discard,
					Backup:     true,
				})
			}
			_ = os.RemoveAll(tmpRaw)

		case "ova":
			tmpOVA := filepath.Join(vmDir, ".ova-extract")
			_ = os.MkdirAll(tmpOVA, 0o755)
			f, ferr := os.Open(insp.FilePath)
			if ferr != nil {
				m.failJob(job.ID, ferr.Error())
				return
			}
			tr := tar.NewReader(f)
			var diskIdx int
			for {
				hdr, herr := tr.Next()
				if errors.Is(herr, io.EOF) {
					break
				}
				if herr != nil {
					_ = f.Close()
					_ = os.RemoveAll(tmpOVA)
					m.failJob(job.ID, herr.Error())
					return
				}
				low := strings.ToLower(hdr.Name)
				if strings.HasSuffix(low, ".vmdk") || strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".raw") {
					tmpSrc := filepath.Join(tmpOVA, filepath.Base(hdr.Name))
					outF, _ := os.Create(tmpSrc)
					_, _ = io.Copy(outF, tr)
					_ = outF.Close()
					slotID := fmt.Sprintf("scsi%d", diskIdx)
					diskUUID, fileName := newUniqueDiskFileName(diskFmt)
					dstPath := filepath.Join(disksDir, fileName)
					if out, convErr := exec.Command("qemu-img", "convert", "-O", diskFmt, tmpSrc, dstPath).CombinedOutput(); convErr != nil {
						_ = f.Close()
						_ = os.RemoveAll(tmpOVA)
						m.failJob(job.ID, fmt.Sprintf("convert OVA disk: %v (%s)", convErr, strings.TrimSpace(string(out))))
						return
					}
					info, _ := inspectDiskImageFile(dstPath)
					created.Hardware.Disks = append(created.Hardware.Disks, VMDisk{
						ID:         slotID,
						DiskUUID:   diskUUID,
						StorageID:  created.StorageID,
						VolumeRef:  filepath.Join(created.VMDirRel, "disks", filepath.Base(dstPath)),
						Format:     diskFmt,
						SizeBytes:  info.VirtualSize,
						Controller: created.Hardware.SCSIHW,
						Discard:    true,
						Backup:     true,
					})
					diskIdx++
				}
			}
			_ = f.Close()
			_ = os.RemoveAll(tmpOVA)

		case "disk":
			diskUUID, fileName := newUniqueDiskFileName(diskFmt)
			dstPath := filepath.Join(disksDir, fileName)
			m.updateJobProgress(job.ID, 40, "Converting disk image...")
			if out, convErr := exec.Command("qemu-img", "convert", "-O", diskFmt, insp.FilePath, dstPath).CombinedOutput(); convErr != nil {
				m.failJob(job.ID, fmt.Sprintf("convert disk: %v (%s)", convErr, strings.TrimSpace(string(out))))
				return
			}
			info, _ := inspectDiskImageFile(dstPath)
			created.Hardware.Disks = append(created.Hardware.Disks, VMDisk{
				ID:         "scsi0",
				DiskUUID:   diskUUID,
				StorageID:  created.StorageID,
				VolumeRef:  filepath.Join(created.VMDirRel, "disks", filepath.Base(dstPath)),
				Format:     diskFmt,
				SizeBytes:  info.VirtualSize,
				Controller: created.Hardware.SCSIHW,
				Discard:    true,
				Backup:     true,
			})
		}

		if _, uerr := m.UpdateVM(bgCtx, created.UUID, *created, actor); uerr != nil {
			m.finishOperation(op.ID, "failed", "", uerr.Error())
			m.failJob(job.ID, uerr.Error())
			return
		}
		if req.StartAfter {
			_ = m.StartVM(bgCtx, created.UUID, actor)
		}
		msg := fmt.Sprintf("Imported VM %q.", created.Name)
		m.finishOperation(op.ID, "completed", msg, "")
		m.completeJob(job.ID, created.UUID, msg)
	}()

	return job, nil
}
