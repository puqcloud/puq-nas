// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func newComprehensiveTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	tmp := t.TempDir()
	ds1Dir := filepath.Join(tmp, "ds1")
	ds2Dir := filepath.Join(tmp, "ds2")
	_ = os.MkdirAll(filepath.Join(ds1Dir, "isos"), 0o755)
	_ = os.MkdirAll(filepath.Join(ds1Dir, "images"), 0o755)
	_ = os.MkdirAll(filepath.Join(ds1Dir, "vms"), 0o755)
	_ = os.MkdirAll(filepath.Join(ds2Dir, "isos"), 0o755)
	_ = os.MkdirAll(filepath.Join(ds2Dir, "images"), 0o755)
	_ = os.MkdirAll(filepath.Join(ds2Dir, "vms"), 0o755)

	m := NewManager("", "", "", filepath.Join(tmp, "run"))
	m.mu.Lock()
	m.datastores["ds1"] = &VMDatastore{
		ID:           "ds1",
		Name:         "Primary Store",
		Type:         "folder",
		Path:         ds1Dir,
		Mounted:      true,
		Enabled:      true,
		IsDefault:    true,
		ContentTypes: []string{"images", "iso", "backup"},
	}
	m.datastores["ds2"] = &VMDatastore{
		ID:           "ds2",
		Name:         "Secondary Store",
		Type:         "folder",
		Path:         ds2Dir,
		Mounted:      true,
		Enabled:      true,
		ContentTypes: []string{"images", "iso", "backup"},
	}
	m.settings.DefaultStorageID = "ds1"
	m.mu.Unlock()
	return m, tmp
}

func TestDeduplicateVMNameAndCreateUpdate(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "puq-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    2,
			Machine:  "q35",
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM 1 failed: %v", err)
	}
	if vm1.Name != "puq-vm" {
		t.Fatalf("expected 'puq-vm', got %q", vm1.Name)
	}

	vm2, err := m.CreateVM(ctx, VMConfig{
		Name:      "puq-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    2,
			Machine:  "q35",
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM 2 failed: %v", err)
	}
	if vm2.Name != "puq-vm-1" {
		t.Fatalf("expected 'puq-vm-1', got %q", vm2.Name)
	}

	vm3, err := m.CreateVM(ctx, VMConfig{
		Name:      "puq-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    2,
			Machine:  "q35",
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM 3 failed: %v", err)
	}
	if vm3.Name != "puq-vm-2" {
		t.Fatalf("expected 'puq-vm-2', got %q", vm3.Name)
	}

	// Renaming vm3 (currently "puq-vm-2") to "puq-vm" excludes vm3.UUID, so "puq-vm-2" is the lowest free suffix
	vm3Copy := *vm3
	vm3Copy.Name = "puq-vm"
	updated, err := m.UpdateVM(ctx, vm3.UUID, vm3Copy, "admin")
	if err != nil {
		t.Fatalf("UpdateVM failed: %v", err)
	}
	if updated.Name != "puq-vm-2" {
		t.Fatalf("expected UpdateVM deduplicated name 'puq-vm-2', got %q", updated.Name)
	}
}

func TestBuildQEMUArgsUSBTabletAlwaysHasBusAndBufferedFallback(t *testing.T) {
	cfg := &VMConfig{
		UUID: "11111111-1111-4111-8111-111111111111",
		Name: "usb-check",
		Hardware: VMHardware{
			MemoryMB:      2048,
			Sockets:       1,
			Cores:         2,
			Machine:       "q35",
			BIOS:          "seabios",
			SCSIHW:        "virtio-scsi-single",
			USBController: "disabled",
			Disks: []VMDisk{{
				ID:         "scsi0",
				Format:     "qcow2",
				Controller: "virtio-scsi-single",
				Cache:      "none",
			}},
		},
		Options: VMOptions{
			TabletPointer: true,
			ACPI:          true,
		},
	}

	args := BuildQEMUArgs(cfg, ResolvedVMPaths{
		VMDir:              "/tmp/vm-test",
		DiskPaths:          map[string]string{"scsi0": "/tmp/vm-test/scsi0.qcow2"},
		ForceBufferedDisks: map[string]bool{"scsi0": true},
		QMPSock:            "/tmp/qmp.sock",
		VNCSock:            "/tmp/vnc.sock",
	})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "qemu-xhci,id=xhci") {
		t.Fatalf("expected qemu-xhci controller emitted when tablet_pointer=true, got: %s", joined)
	}
	if !strings.Contains(joined, "usb-tablet,id=tablet0,bus=xhci.0") {
		t.Fatalf("expected usb-tablet attached to bus=xhci.0, got: %s", joined)
	}
	if !strings.Contains(joined, "cache=writeback") {
		t.Fatalf("expected ForceBufferedDisks to force cache=writeback, got: %s", joined)
	}
}

func TestPortableVMConfigAndOutsideStorageRejected(t *testing.T) {
	m, tmp := newComprehensiveTestManager(t)
	ctx := context.Background()

	isoFile := filepath.Join(m.datastores["ds1"].Path, "isos", "debian.iso")
	if err := os.WriteFile(isoFile, []byte("iso-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Raw path inside ds1 must normalize to portable storage_id + relative iso_path
	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "portable-ok",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
			CDROMs:   []VMCDROM{{Slot: "ide2", ISOPath: isoFile, Role: "boot"}},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM with datastore ISO failed: %v", err)
	}
	if vm1.Hardware.CDROMs[0].StorageID != "ds1" || vm1.Hardware.CDROMs[0].ISOPath != "isos/debian.iso" {
		t.Fatalf("expected normalized portable CDROM {ds1, isos/debian.iso}, got %+v", vm1.Hardware.CDROMs[0])
	}

	// Outside-datastore ISO must be rejected
	outsideISO := filepath.Join(tmp, "outside.iso")
	_ = os.WriteFile(outsideISO, []byte("iso"), 0o644)
	_, err = m.CreateVM(ctx, VMConfig{
		Name:      "outside-iso",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			CDROMs:   []VMCDROM{{Slot: "ide2", ISOPath: outsideISO, Role: "boot"}},
		},
	}, "admin")
	if err == nil {
		t.Fatal("expected outside-datastore ISO path to be rejected")
	}

	// Outside-datastore custom disk path must be rejected
	_, err = m.CreateVM(ctx, VMConfig{
		Name:      "outside-disk",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Disks:    []VMDisk{{ID: "scsi0", CustomPath: filepath.Join(tmp, "rogue.qcow2"), Format: "qcow2"}},
		},
	}, "admin")
	if err == nil {
		t.Fatal("expected outside-datastore disk CustomPath to be rejected")
	}
}

func TestAttachUnusedDiskCanonicalRelocation(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "attach-test",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM failed: %v", err)
	}

	orphanDisk := filepath.Join(m.datastores["ds1"].Path, "images", "legacy-disk.qcow2")
	if err := os.WriteFile(orphanDisk, []byte("fake-qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}

	m.mu.Lock()
	m.vms[vm1.UUID].Hardware.UnusedDisks = append(m.vms[vm1.UUID].Hardware.UnusedDisks, VMUnusedDisk{
		ID:         "unused0",
		StorageID:  "ds1",
		CustomPath: orphanDisk,
		Format:     "qcow2",
		SizeBytes:  1024,
	})
	m.mu.Unlock()

	_, err = m.AttachUnusedDisk(ctx, vm1.UUID, "unused0", AttachUnusedDiskRequest{
		Controller: "virtio-scsi-single",
		Backup:     true,
	}, "admin")
	if err != nil {
		t.Fatalf("AttachUnusedDisk failed: %v", err)
	}
	m.mu.RLock()
	if len(m.vms[vm1.UUID].Hardware.Disks) != 1 {
		m.mu.RUnlock()
		t.Fatalf("expected 1 attached disk, got %d", len(m.vms[vm1.UUID].Hardware.Disks))
	}
	attached := m.vms[vm1.UUID].Hardware.Disks[0]
	m.mu.RUnlock()
	if attached.CustomPath != "" {
		t.Fatalf("expected attached disk CustomPath cleared, got %q", attached.CustomPath)
	}
	if !strings.HasPrefix(filepath.ToSlash(attached.VolumeRef), "vms/") || !strings.Contains(filepath.ToSlash(attached.VolumeRef), "/disks/") {
		t.Fatalf("expected canonical vms/<uuid>/disks/... volume_ref, got %q", attached.VolumeRef)
	}
	if _, serr := os.Stat(orphanDisk); !os.IsNotExist(serr) {
		t.Fatalf("expected original orphan disk relocated away from %s", orphanDisk)
	}
}

func TestSnapshotRollbackDiskRestoreAndOfflineMigration(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed in test environment")
	}
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "snap-mig",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
			Disks: []VMDisk{{
				ID:         "scsi0",
				StorageID:  "ds1",
				Format:     "qcow2",
				SizeBytes:  16 * 1024 * 1024,
				Controller: "virtio-scsi-single",
			}},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM failed: %v", err)
	}

	// Simulate snapshot taken when scsi0 existed, followed by detaching/removing scsi0
	m.mu.Lock()
	cur := m.vms[vm1.UUID]
	origDisk := cur.Hardware.Disks[0]
	origHostPath, err := m.resolveDiskHostPathLocked(cur, origDisk)
	if err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	snapDir := filepath.Join(m.datastores["ds1"].Path, cur.VMDirRel, "snapshots", "snap1")
	_ = os.MkdirAll(snapDir, 0o755)
	snapCopy := filepath.Join(snapDir, filepath.Base(origHostPath))
	rawBytes, _ := os.ReadFile(origHostPath)
	_ = os.WriteFile(snapCopy, rawBytes, 0o644)
	_ = os.Remove(origHostPath)

	cur.Snapshots = []VMSnapshotRecord{{
		Name: "snap1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
			Disks:    []VMDisk{origDisk},
		},
	}}
	cur.Hardware.Disks = nil
	m.mu.Unlock()

	if _, err := m.executeRollbackSnapshot(ctx, "op-rb", vm1.UUID, "snap1", "admin"); err != nil {
		t.Fatalf("executeRollbackSnapshot failed: %v", err)
	}

	m.mu.RLock()
	restored := m.vms[vm1.UUID]
	diskCount := len(restored.Hardware.Disks)
	m.mu.RUnlock()
	if diskCount != 1 {
		t.Fatalf("expected scsi0 restored on rollback, got %d disks", diskCount)
	}

	// Now migrate restored scsi0 from ds1 to ds2
	if err := m.MoveVMDisk(ctx, vm1.UUID, "scsi0", "ds2", "qcow2", true, "admin"); err != nil {
		t.Fatalf("MoveVMDisk failed: %v", err)
	}
	m.mu.RLock()
	migrated := m.vms[vm1.UUID].Hardware.Disks[0]
	m.mu.RUnlock()
	if migrated.StorageID != "ds2" || migrated.CustomPath != "" {
		t.Fatalf("expected migrated disk on ds2 with portable volume_ref, got %+v", migrated)
	}
}

func TestHandleImageUploadTracked(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "alpine-virt.iso")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(fw, "fake-iso-payload")
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/vms/images/upload?storage_id=ds1&kind=iso&size=16", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-PUQ-User", "admin")
	req.Header.Set("X-PUQ-Is-Admin", "true")

	rec := httptest.NewRecorder()
	m.handleImageUpload(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}
	dst := filepath.Join(m.datastores["ds1"].Path, "isos", "alpine-virt.iso")
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("expected uploaded ISO at %s: %v", dst, err)
	}
	m.opMu.RLock()
	opsLen := len(m.operations)
	var found bool
	for _, op := range m.operations {
		if op.Kind == "iso_upload" && op.Status == "completed" {
			found = true
			break
		}
	}
	m.opMu.RUnlock()
	if opsLen == 0 || !found {
		t.Fatalf("expected completed iso_upload VMOperation recorded, got ops=%d", opsLen)
	}
}

func TestVMMHandlerAuthAndRBAC(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vmA, err := m.CreateVM(ctx, VMConfig{
		Name:        "bob-vm",
		StorageID:   "ds1",
		Permissions: VMPermissions{AllowedUsers: []string{"bob"}},
		Hardware:    VMHardware{MemoryMB: 1024, Cores: 1, Machine: "q35"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	vmB, err := m.CreateVM(ctx, VMConfig{
		Name:      "admin-only-vm",
		StorageID: "ds1",
		Hardware:  VMHardware{MemoryMB: 1024, Cores: 1, Machine: "q35"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	h := m.Handler()

	// 1. Unauthenticated requests -> 401
	for _, path := range []string{"/api/v1/vms", "/api/v1/vms/operations", "/api/v1/vms/events"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET %s expected 401, got %d", path, rec.Code)
		}
	}

	// 2. Non-admin without virtual-machine-manager app access -> 403
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vms", nil)
	req.Header.Set("X-PUQ-User", "bob")
	req.Header.Set("X-PUQ-Is-Admin", "false")
	req.Header.Set("X-PUQ-Allowed-Apps", "file-station")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin without VMM app expected 403, got %d", rec.Code)
	}

	// 3. Non-admin with VMM app access sees only allowed VMs and gets 403 on admin routes / other VMs
	req = httptest.NewRequest(http.MethodGet, "/api/v1/vms", nil)
	req.Header.Set("X-PUQ-User", "bob")
	req.Header.Set("X-PUQ-Is-Admin", "false")
	req.Header.Set("X-PUQ-Allowed-Apps", runtime.AppVirtualMachineManager)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob GET /api/v1/vms expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		VMs []VMStatusView `json:"vms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.VMs) != 1 || listResp.VMs[0].Config.UUID != vmA.UUID {
		t.Fatalf("expected only vmA (%s) for bob, got %+v", vmA.UUID, listResp.VMs)
	}

	// 403 on vmB
	req = httptest.NewRequest(http.MethodGet, "/api/v1/vms/"+vmB.UUID+"/metrics", nil)
	req.Header.Set("X-PUQ-User", "bob")
	req.Header.Set("X-PUQ-Is-Admin", "false")
	req.Header.Set("X-PUQ-Allowed-Apps", runtime.AppVirtualMachineManager)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob GET vmB metrics expected 403, got %d", rec.Code)
	}

	// 403 on admin-only host routes
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/vms/datastores/scan"},
		{http.MethodDelete, "/api/v1/vms/metrics"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-PUQ-User", "bob")
		req.Header.Set("X-PUQ-Is-Admin", "false")
		req.Header.Set("X-PUQ-Allowed-Apps", runtime.AppVirtualMachineManager)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("bob %s %s expected 403, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestRemoveDatastoreGuardAndMoveVMStorage(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "move-test-vm",
		StorageID: "ds2",
		Hardware:  VMHardware{MemoryMB: 1024, Cores: 1, Machine: "q35"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	// Add a raw disk inside ds2/vms/<uuid>/disk0.raw
	vm2Dir, err := m.resolveVMDirLocked(vm1)
	if err != nil {
		t.Fatal(err)
	}
	diskPath := filepath.Join(vm2Dir, "disk0.raw")
	if err := os.WriteFile(diskPath, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.vms[vm1.UUID].Hardware.Disks = []VMDisk{{
		ID:        "scsi0",
		StorageID: "ds2",
		Format:    "raw",
		SizeBytes: 4096,
		VolumeRef: "vms/" + vm1.UUID + "/disk0.raw",
	}}
	cfgBytes, _ := json.MarshalIndent(m.vms[vm1.UUID], "", "  ")
	m.mu.Unlock()
	_ = os.WriteFile(filepath.Join(vm2Dir, "vm.json"), cfgBytes, 0o644)

	// RemoveDatastore("ds2") must fail while VM config/disk is on ds2
	if err := m.RemoveDatastore("ds2"); err == nil {
		t.Fatalf("expected RemoveDatastore('ds2') to fail while VM resides on ds2")
	}

	// Provide a stub qemu-img in PATH when qemu-img is not installed on the build host
	if _, err := exec.LookPath("qemu-img"); err != nil {
		binDir := t.TempDir()
		stub := filepath.Join(binDir, "qemu-img")
		script := "#!/bin/sh\nif [ \"$1\" = \"convert\" ]; then\n  prev=\"\"; last=\"\"\n  for a in \"$@\"; do prev=\"$last\"; last=\"$a\"; done\n  mkdir -p \"$(dirname \"$last\")\" && cp \"$prev\" \"$last\"\nfi\nexit 0\n"
		if werr := os.WriteFile(stub, []byte(script), 0o755); werr != nil {
			t.Fatal(werr)
		}
		t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	}

	// Relocate VM config & disks to ds1
	op, err := m.StartMoveVMStorageOperation(vm1.UUID, "ds1", true, "admin")
	if err != nil {
		t.Fatalf("StartMoveVMStorageOperation failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ops := m.ListOperations(vm1.UUID)
		var done bool
		for _, o := range ops {
			if o.ID == op.ID && (o.Status == "completed" || o.Status == "failed") {
				if o.Status == "failed" {
					t.Fatalf("move storage op failed: %s", o.Error)
				}
				done = true
				break
			}
		}
		if done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	m.mu.RLock()
	cur := cloneVMConfig(m.vms[vm1.UUID])
	m.mu.RUnlock()
	if cur.StorageID != "ds1" {
		t.Fatalf("expected StorageID == 'ds1', got %q", cur.StorageID)
	}
	if len(cur.Hardware.Disks) != 1 || cur.Hardware.Disks[0].StorageID != "ds1" {
		t.Fatalf("expected moved disk on ds1, got %+v", cur.Hardware.Disks)
	}
	if _, err := os.Stat(filepath.Join(m.datastores["ds1"].Path, cur.Hardware.Disks[0].VolumeRef)); err != nil {
		t.Fatalf("expected migrated disk at %s in ds1: %v", cur.Hardware.Disks[0].VolumeRef, err)
	}

	// RemoveDatastore("ds2") must now pass all VMM/disk/folder guards (only vault socket is absent in unit tests)
	if err := m.RemoveDatastore("ds2"); err != nil && !strings.Contains(err.Error(), "system.sock") {
		t.Fatalf("expected RemoveDatastore('ds2') to pass VMM guards after move, got %v", err)
	}
}

func TestAutoDiscoverAndImportVMFromFolder(t *testing.T) {
	m, tmp := newComprehensiveTestManager(t)
	ctx := context.Background()

	// Create copied VM folder directly inside ds1/vms/999-copied
	copiedDir := filepath.Join(m.datastores["ds1"].Path, "vms", "999-copied")
	if err := os.MkdirAll(copiedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copiedDir, "disk0.raw"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	copiedCfg := VMConfig{
		UUID:      "11111111-2222-3333-4444-555555555555",
		Name:      "copied-vm",
		StorageID: "old-store",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    2,
			Machine:  "q35",
			Disks: []VMDisk{{
				ID:        "scsi0",
				StorageID: "old-store",
				Format:    "raw",
				SizeBytes: 4096,
				VolumeRef: "old-store:999-copied/disk0.raw",
			}},
		},
	}
	b, _ := json.MarshalIndent(copiedCfg, "", "  ")
	if err := os.WriteFile(filepath.Join(copiedDir, "vm.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	imported, err := m.ScanAndImportDatastoreVMs(ctx, "system")
	if err != nil {
		t.Fatalf("ScanAndImportDatastoreVMs failed: %v", err)
	}
	if len(imported) != 1 || imported[0].StorageID != "ds1" {
		t.Fatalf("expected 1 discovered VM on ds1, got %+v", imported)
	}

	// Test ImportVMFromFolder from an NFS-backed datastore path (accepted by validateHostBrowsePath)
	_ = tmp
	m.mu.Lock()
	m.datastores["ds2"].Type = "nfs"
	m.mu.Unlock()
	extDir := filepath.Join(m.datastores["ds2"].Path, "external-vm-folder")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "boot.raw"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	extCfg := VMConfig{
		Name: "ext-vm",
		Hardware: VMHardware{
			MemoryMB: 512,
			Cores:    1,
			Machine:  "q35",
			Disks: []VMDisk{{
				ID:         "scsi0",
				Format:     "raw",
				SizeBytes:  4096,
				CustomPath: filepath.Join(extDir, "boot.raw"),
			}},
		},
	}
	eb, _ := json.MarshalIndent(extCfg, "", "  ")
	if err := os.WriteFile(filepath.Join(extDir, "vm.json"), eb, 0o644); err != nil {
		t.Fatal(err)
	}

	// Verify ImportVMFromFolder rejects unapproved host paths outside /mnt/volumes or NFS mount
	if _, err := m.ImportVMFromFolder(ctx, extDir, "folder-imported", "ds1", "", false, false, "admin"); err == nil {
		t.Fatalf("expected ImportVMFromFolder to reject /tmp path")
	}

	// Verify parseCandidateVMConfigFromDir + copyDirectoryContents + ScanAndImportDatastoreVMs end-to-end
	parsedCfg, err := parseCandidateVMConfigFromDir(extDir)
	if err != nil || parsedCfg.Name != "ext-vm" {
		t.Fatalf("parseCandidateVMConfigFromDir failed: %v (%+v)", err, parsedCfg)
	}
	dstFolder := filepath.Join(m.datastores["ds1"].Path, "vms", "folder-imported")
	if err := copyDirectoryContents(ctx, extDir, dstFolder); err != nil {
		t.Fatalf("copyDirectoryContents failed: %v", err)
	}
	imported2, err := m.ScanAndImportDatastoreVMs(ctx, "admin")
	if err != nil || len(imported2) != 1 || imported2[0].StorageID != "ds1" {
		t.Fatalf("expected 1 imported VM from copied folder, got %+v (err=%v)", imported2, err)
	}
}

func TestVMMetricsRRDFlushReloadAndManualDeleteResilience(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "metrics-vm",
		StorageID: "ds1",
		Hardware:  VMHardware{MemoryMB: 1024, Cores: 2, Machine: "q35"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Truncate(time.Minute)
	m.recordVMMetricSample(vm1.UUID, now.Add(-2*time.Minute), 25.0, 512<<20, 1024<<20, 1000, 2000, 4096, 8192, 12, 24)
	m.recordVMMetricSample(vm1.UUID, now.Add(-1*time.Minute), 55.0, 768<<20, 1024<<20, 3000, 4000, 8192, 16384, 30, 50)

	resp, err := m.QueryVMMetrics(vm1.UUID, "hour")
	if err != nil {
		t.Fatalf("QueryVMMetrics failed: %v", err)
	}
	if len(resp.Points) < 2 {
		t.Fatalf("expected >= 2 metric points, got %d", len(resp.Points))
	}

	// Flush to disk, clear in-memory trackers, and verify binary reload
	m.flushAllDirtyVMMetrics()
	vmDir, _ := m.resolveVMDirLocked(vm1)
	if _, err := os.Stat(filepath.Join(vmDir, "stats", "metrics.bin")); err != nil {
		t.Fatalf("expected stats/metrics.bin on disk: %v", err)
	}
	m.metricsMu.Lock()
	m.metrics = make(map[string]*vmMetricsTracker)
	m.metricsMu.Unlock()

	reloaded, err := m.QueryVMMetrics(vm1.UUID, "hour")
	if err != nil || len(reloaded.Points) < 2 {
		t.Fatalf("expected >= 2 reloaded points, got %d (err=%v)", len(reloaded.Points), err)
	}

	// Simulate manual deletion of stats folder by user
	if err := os.RemoveAll(filepath.Join(vmDir, "stats")); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := m.QueryVMMetrics(vm1.UUID, "hour")
	if err != nil {
		t.Fatalf("QueryVMMetrics after manual stats delete failed: %v", err)
	}
	if len(afterDelete.Points) != 0 {
		t.Fatalf("expected 0 points after manual stats deletion, got %d", len(afterDelete.Points))
	}

	// Recording after manual deletion works cleanly
	m.recordVMMetricSample(vm1.UUID, now, 40.0, 512<<20, 1024<<20, 500, 500, 1024, 1024, 5, 5)
	afterNew, _ := m.QueryVMMetrics(vm1.UUID, "hour")
	if len(afterNew.Points) != 1 {
		t.Fatalf("expected 1 point after re-recording, got %d", len(afterNew.Points))
	}

	// Per-VM override: disabled skips recording even when global enabled
	m.mu.Lock()
	m.vms[vm1.UUID].Options.StatsMode = "disabled"
	m.mu.Unlock()
	m.recordVMMetricSample(vm1.UUID, now.Add(time.Minute), 99.0, 512<<20, 1024<<20, 0, 0, 0, 0, 0, 0)
	afterDisabled, _ := m.QueryVMMetrics(vm1.UUID, "hour")
	if len(afterDisabled.Points) != 1 {
		t.Fatalf("expected stats_mode=disabled to skip recording, got %d points", len(afterDisabled.Points))
	}

	// Per-VM override: enabled forces recording even when global disabled
	m.mu.Lock()
	disabledGlobal := false
	m.settings.StatsEnabled = &disabledGlobal
	m.vms[vm1.UUID].Options.StatsMode = "enabled"
	m.mu.Unlock()
	m.recordVMMetricSample(vm1.UUID, now.Add(time.Minute), 77.0, 512<<20, 1024<<20, 0, 0, 0, 0, 0, 0)
	afterForced, _ := m.QueryVMMetrics(vm1.UUID, "hour")
	if len(afterForced.Points) != 2 {
		t.Fatalf("expected stats_mode=enabled to force recording, got %d points", len(afterForced.Points))
	}

	if err := m.ClearVMMetrics(vm1.UUID); err != nil {
		t.Fatal(err)
	}
	cleared, _ := m.QueryVMMetrics(vm1.UUID, "hour")
	if len(cleared.Points) != 0 {
		t.Fatalf("expected 0 points after ClearVMMetrics, got %d", len(cleared.Points))
	}
	m.recordVMMetricSample(vm1.UUID, now.Add(2*time.Minute), 10.0, 128<<20, 1024<<20, 0, 0, 0, 0, 0, 0)
	m.ClearAllVMMetrics()
	clearedAll, _ := m.QueryVMMetrics(vm1.UUID, "hour")
	if len(clearedAll.Points) != 0 {
		t.Fatalf("expected 0 points after ClearAllVMMetrics, got %d", len(clearedAll.Points))
	}
}

func TestListImagesExcludesPartAndTmpAndPopulatesUsedBy(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	isoDir := filepath.Join(m.datastores["ds1"].Path, "isos")
	for _, name := range []string{"ubuntu.iso", "ubuntu.iso.part", "uploading.tmp", ".hidden.iso"} {
		if err := os.WriteFile(filepath.Join(isoDir, name), []byte("iso-data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "iso-user-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
			CDROMs:   []VMCDROM{{Slot: "ide2", StorageID: "ds1", ISOPath: "isos/ubuntu.iso"}},
		},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	imgs := m.ListImages()
	if len(imgs) != 1 || imgs[0].Name != "ubuntu.iso" {
		t.Fatalf("expected only ubuntu.iso in ListImages, got %+v", imgs)
	}
	if len(imgs[0].UsedBy) != 1 || imgs[0].UsedBy[0].VMUUID != vm1.UUID || imgs[0].UsedBy[0].VMName != vm1.Name {
		t.Fatalf("expected UsedBy to contain %s (%s), got %+v", vm1.Name, vm1.UUID, imgs[0].UsedBy)
	}
}

func TestParseLspciDmmOutputAndClassNames(t *testing.T) {
	raw := strings.Join([]string{
		`0000:01:00.0 "Non-Volatile memory controller" "Samsung Electronics Co Ltd" "NVMe SSD Controller PM9A1" -r00 "Samsung Electronics Co Ltd" "Device 0000"`,
		`0000:02:00.0 "VGA compatible controller" "NVIDIA Corporation" "GA104 [GeForce RTX 3070]" -ra1 "" ""`,
		`0000:00:14.0 "USB controller" "Intel Corporation" "Alder Lake-P USB 3.2 xHCI Host Controller" -r01 "" ""`,
	}, "\n")

	parsed := parseLspciDmmOutput(raw)
	if len(parsed) != 3 {
		t.Fatalf("expected 3 parsed PCI devices, got %d", len(parsed))
	}
	nvme := resolvePCIDeviceMeta("0000:01:00.0", "0x0108", "0x144d", "0xa80a", parsed)
	if nvme.ClassName != "Non-Volatile memory controller" || nvme.VendorName != "Samsung Electronics Co Ltd" || nvme.DeviceName != "NVMe SSD Controller PM9A1" {
		t.Fatalf("unexpected NVMe meta: %+v", nvme)
	}
	fallback := resolvePCIDeviceMeta("0000:05:00.0", "0x020000", "0x8086", "0x15f3", parsed)
	if fallback.ClassName != "Ethernet controller" || !strings.Contains(fallback.Label, "Ethernet controller") {
		t.Fatalf("unexpected fallback PCI meta: %+v", fallback)
	}
}


func TestRuntimeFirmwareSyncOnCleanupAndPeriodic(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "fw-sync-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
			BIOS:     "ovmf",
			EFIDisk:  &VMEFIDisk{StorageID: "ds1"},
			TPM:      &VMTPMState{Version: "2.0", StorageID: "ds1"},
		},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	m.mu.RLock()
	vmDir, err := m.resolveVMDirLocked(m.vms[vm1.UUID])
	m.mu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}

	runDir := m.vmRunDir(vm1.UUID)
	if err := os.MkdirAll(filepath.Join(runDir, "tpm"), 0o755); err != nil {
		t.Fatal(err)
	}
	efiBytes := []byte("UEFI-NVRAM-TEST-DATA-0123456789")
	if err := os.WriteFile(filepath.Join(runDir, "efivars.fd"), efiBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	tpmBytes := []byte("SWTPM-PERMALL-STATE")
	if err := os.WriteFile(filepath.Join(runDir, "tpm", "tpm2-00.permall"), tpmBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "tpm", ".lock"), []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.syncRuntimeFirmwareState(vm1.UUID)

	gotEFI, err := os.ReadFile(filepath.Join(vmDir, "efivars.fd"))
	if err != nil {
		t.Fatalf("expected efivars.fd in vmDir: %v", err)
	}
	if string(gotEFI) != string(efiBytes) {
		t.Fatalf("efivars mismatch: got %q", gotEFI)
	}
	gotTPM, err := os.ReadFile(filepath.Join(vmDir, "tpm", "tpm2-00.permall"))
	if err != nil {
		t.Fatalf("expected tpm2-00.permall in vmDir: %v", err)
	}
	if string(gotTPM) != string(tpmBytes) {
		t.Fatalf("tpm permall mismatch: got %q", gotTPM)
	}
	if _, err := os.Stat(filepath.Join(vmDir, "tpm", ".lock")); !os.IsNotExist(err) {
		t.Fatalf(".lock should not be synced to persistent vmDir")
	}
}

func TestHotMoveVMStorageRunningOVMFAndTPM(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "hot-ovmf-tpm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Cores:    1,
			Machine:  "q35",
			BIOS:     "ovmf",
			EFIDisk:  &VMEFIDisk{StorageID: "ds1"},
			TPM:      &VMTPMState{Version: "2.0", StorageID: "ds1"},
			CloudInit: &VMCloudInit{
				Enabled:   true,
				StorageID: "ds1",
				Username:  "ubuntu",
			},
		},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	m.mu.RLock()
	oldVMDir, _ := m.resolveVMDirLocked(m.vms[vm1.UUID])
	m.mu.RUnlock()

	m.runMu.Lock()
	m.running[vm1.UUID] = &vmRuntimeState{
		VMUUID: vm1.UUID,
		Status: "running",
	}
	m.runMu.Unlock()

	runDir := m.vmRunDir(vm1.UUID)
	if err := os.MkdirAll(filepath.Join(runDir, "tpm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "efivars.fd"), []byte("LIVE-OVMF-VARS"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "tpm", "tpm2-00.permall"), []byte("LIVE-TPM-STATE"), 0o600); err != nil {
		t.Fatal(err)
	}

	op, err := m.StartMoveVMStorageOperation(vm1.UUID, "ds2", false, "admin")
	if err != nil {
		t.Fatalf("expected live OVMF+TPM move-storage to start without error, got: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.opMu.RLock()
		curOp := m.operations[op.ID]
		status := ""
		errStr := ""
		if curOp != nil {
			status = curOp.Status
			errStr = curOp.Error
		}
		m.opMu.RUnlock()
		if status == "completed" {
			break
		}
		if status == "failed" {
			t.Fatalf("hot move-storage failed: %s", errStr)
		}
		time.Sleep(25 * time.Millisecond)
	}

	m.mu.RLock()
	cfg := m.vms[vm1.UUID]
	m.mu.RUnlock()
	if cfg.StorageID != "ds2" {
		t.Fatalf("expected VM StorageID=ds2, got %q", cfg.StorageID)
	}
	if cfg.Hardware.EFIDisk == nil || cfg.Hardware.EFIDisk.StorageID != "ds2" {
		t.Fatalf("expected EFIDisk.StorageID=ds2")
	}
	if cfg.Hardware.TPM == nil || cfg.Hardware.TPM.StorageID != "ds2" {
		t.Fatalf("expected TPM.StorageID=ds2")
	}
	if cfg.Hardware.CloudInit == nil || cfg.Hardware.CloudInit.StorageID != "ds2" {
		t.Fatalf("expected CloudInit.StorageID=ds2")
	}

	newVMDir := filepath.Join(m.datastores["ds2"].Path, "vms", vm1.UUID)
	if got, err := os.ReadFile(filepath.Join(newVMDir, "efivars.fd")); err != nil || string(got) != "LIVE-OVMF-VARS" {
		t.Fatalf("expected efivars.fd copied to newVMDir, err=%v got=%q", err, got)
	}
	if got, err := os.ReadFile(filepath.Join(newVMDir, "tpm", "tpm2-00.permall")); err != nil || string(got) != "LIVE-TPM-STATE" {
		t.Fatalf("expected tpm2-00.permall copied to newVMDir, err=%v got=%q", err, got)
	}
	if _, err := os.Stat(oldVMDir); !os.IsNotExist(err) {
		t.Fatalf("expected oldVMDir %s to be removed", oldVMDir)
	}
}

func TestAuditLogsSortedNewestFirstAndDeleteProgress(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	vm1, err := m.CreateVM(ctx, VMConfig{
		Name:      "del-progress-vm",
		StorageID: "ds1",
		Hardware:  VMHardware{MemoryMB: 1024, Cores: 1, Machine: "q35"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	m.appendLog("Information", "admin", vm1.UUID, "older-entry")
	m.appendLog("Information", "admin", vm1.UUID, "newer-entry")

	h := m.Handler()
	reqLogs := httptest.NewRequest(http.MethodGet, "/api/v1/vms/logs", nil)
	reqLogs.Header.Set("X-PUQ-User", "admin")
	reqLogs.Header.Set("X-PUQ-Is-Admin", "true")
	recLogs := httptest.NewRecorder()
	h.ServeHTTP(recLogs, reqLogs)
	if recLogs.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/vms/logs status=%d body=%s", recLogs.Code, recLogs.Body.String())
	}
	var logResp struct {
		Logs []VMLogEntry `json:"logs"`
	}
	if err := json.Unmarshal(recLogs.Body.Bytes(), &logResp); err != nil {
		t.Fatal(err)
	}
	if len(logResp.Logs) < 2 || logResp.Logs[0].Event != "newer-entry" {
		t.Fatalf("expected newest log first, got: %+v", logResp.Logs)
	}

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/vms/"+vm1.UUID+"?purge=true", nil)
	reqDel.Header.Set("X-PUQ-User", "admin")
	reqDel.Header.Set("X-PUQ-Is-Admin", "true")
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/vms/%s status=%d body=%s", vm1.UUID, recDel.Code, recDel.Body.String())
	}

	m.opMu.RLock()
	var delOp *VMOperation
	for _, op := range m.operations {
		if op.Kind == "vm_delete" && op.VMUUID == vm1.UUID {
			delOp = op
			break
		}
	}
	m.opMu.RUnlock()
	if delOp == nil || delOp.StorageID != "ds1" || delOp.Status != "completed" || delOp.Percent != 100 {
		t.Fatalf("expected completed vm_delete operation with storage_id=ds1 and percent=100, got %+v", delOp)
	}
}

func TestResolveBridgeFromSystemNetworkAndCreateVMDefaults(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)

	// Attach a mock systemHTTP returning br0 from Control Panel -> Network even though m.bridges is empty.
	m.systemHTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/internal/v1/system/network" {
				body := `{"config":{"interfaces":[{"name":"eth0","kind":"physical","ipv4_mode":"none"},{"name":"br0","kind":"bridge","slaves":["eth0"],"vlan_filtering":true,"ipv4_mode":"manual","ipv4_address":"192.168.131.67","mtu":1500}]},"interfaces":[{"name":"br0","kind":"bridge","mtu":1500,"ipv4":["192.168.131.67/24"],"config":{"name":"br0","kind":"bridge","slaves":["eth0"],"vlan_filtering":true}}]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}),
	}

	br := m.ResolveBridge("br0")
	if br == nil || br.Name != "br0" || !br.VLANFiltering || br.Type != "external" {
		t.Fatalf("expected br0 resolved from system network overview, got %+v", br)
	}

	// Verify POST /api/v1/vms defaults omitted kvm/acpi/tablet_pointer to true, while honoring explicit false.
	h := m.Handler()
	reqDefault := httptest.NewRequest(http.MethodPost, "/api/v1/vms", strings.NewReader(`{"config":{"name":"default-opts-vm","storage_id":"ds1","hardware":{"memory_mb":512,"cores":1,"machine":"q35"}}}`))
	reqDefault.Header.Set("Content-Type", "application/json")
	reqDefault.Header.Set("X-PUQ-User", "admin")
	reqDefault.Header.Set("X-PUQ-Is-Admin", "true")
	recDefault := httptest.NewRecorder()
	h.ServeHTTP(recDefault, reqDefault)
	if recDefault.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/vms (defaults) status=%d body=%s", recDefault.Code, recDefault.Body.String())
	}
	var respDefault struct {
		VM VMConfig `json:"vm"`
	}
	if err := json.Unmarshal(recDefault.Body.Bytes(), &respDefault); err != nil {
		t.Fatal(err)
	}
	if !respDefault.VM.Options.KVM || !respDefault.VM.Options.ACPI || !respDefault.VM.Options.TabletPointer {
		t.Fatalf("expected omitted kvm/acpi/tablet_pointer to default true, got %+v", respDefault.VM.Options)
	}

	reqExplicit := httptest.NewRequest(http.MethodPost, "/api/v1/vms", strings.NewReader(`{"config":{"name":"explicit-false-vm","storage_id":"ds1","hardware":{"memory_mb":512,"cores":1,"machine":"q35"},"options":{"kvm":false,"acpi":false,"tablet_pointer":false}}}`))
	reqExplicit.Header.Set("Content-Type", "application/json")
	reqExplicit.Header.Set("X-PUQ-User", "admin")
	reqExplicit.Header.Set("X-PUQ-Is-Admin", "true")
	recExplicit := httptest.NewRecorder()
	h.ServeHTTP(recExplicit, reqExplicit)
	if recExplicit.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/vms (explicit false) status=%d body=%s", recExplicit.Code, recExplicit.Body.String())
	}
	var respExplicit struct {
		VM VMConfig `json:"vm"`
	}
	if err := json.Unmarshal(recExplicit.Body.Bytes(), &respExplicit); err != nil {
		t.Fatal(err)
	}
	if respExplicit.VM.Options.KVM || respExplicit.VM.Options.ACPI || respExplicit.VM.Options.TabletPointer {
		t.Fatalf("expected explicit false kvm/acpi/tablet_pointer preserved, got %+v", respExplicit.VM.Options)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestNFSVersionNormalizationAndMountDetection(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "auto", true},
		{"auto", "auto", true},
		{"4.2", "4.2", true},
		{"4.1", "4.1", true},
		{"4.0", "4.0", true},
		{"4", "4.0", true},
		{"3", "3", true},
		{"v4.1", "", false},
		{"2", "", false},
	}
	for _, tc := range cases {
		got, err := normalizeNFSVersion(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Fatalf("normalizeNFSVersion(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Fatalf("normalizeNFSVersion(%q) expected error, got %q", tc.in, got)
		}
	}

	mounts := `192.168.131.66:/export/v42 /mnt/puqnas-nfs/ds-a nfs4 rw,relatime,vers=4.2,rsize=1048576,wsize=1048576 0 0
192.168.131.66:/export/v41 /mnt/puqnas-nfs/ds-b nfs4 rw,vers=4.1,proto=tcp 0 0
192.168.131.66:/export/v3 /mnt/puqnas-nfs/ds-c nfs rw,vers=3,proto=tcp 0 0
`
	if got := detectMountedNFSVersion("/mnt/puqnas-nfs/ds-a", mounts); got != "4.2" {
		t.Fatalf("expected 4.2 for ds-a, got %q", got)
	}
	if got := detectMountedNFSVersion("/mnt/puqnas-nfs/ds-b", mounts); got != "4.1" {
		t.Fatalf("expected 4.1 for ds-b, got %q", got)
	}
	if got := detectMountedNFSVersion("/mnt/puqnas-nfs/ds-c", mounts); got != "3" {
		t.Fatalf("expected 3 for ds-c, got %q", got)
	}
	if got := detectMountedNFSVersion("/mnt/puqnas-nfs/missing", mounts); got != "" {
		t.Fatalf("expected empty for missing mount, got %q", got)
	}
}

func TestBackupRestoreStatusesEditLockAndVMAConfigPreservation(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	cfg := VMConfig{
		Name:      "lock-test-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Sockets:  1,
			Cores:    2,
			Machine:  "q35",
			Display:  VMDisplay{Type: "std"},
			Networks: []VMNIC{{ID: "net0", Model: "virtio", Bridge: "br0", MAC: "52:54:00:11:22:33"}},
		},
		Options: VMOptions{
			KVM:           true,
			ACPI:          true,
			TabletPointer: true,
		},
	}
	created, err := m.CreateVM(context.Background(), cfg, "admin")
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Verify lock statuses map to backing_up / restoring / cloning and block edits with ErrVMLocked (409 via HTTP).
	h := m.Handler()
	for _, tc := range []struct {
		lock       string
		power      string
		wantStatus string
	}{
		{"backup", "running", "backing_up"},
		{"restore", "stopped", "restoring"},
		{"cloning", "running", "cloning"},
	} {
		m.mu.Lock()
		m.vms[created.UUID].Lock = tc.lock
		cfgSnapshot := *m.vms[created.UUID]
		m.mu.Unlock()

		lk, eff := m.effectiveVMLockAndStatus(&cfgSnapshot, tc.power)
		if lk != tc.lock || eff != tc.wantStatus {
			t.Fatalf("effectiveVMLockAndStatus(%q, %q) = (%q, %q), want (%q, %q)", tc.lock, tc.power, lk, eff, tc.lock, tc.wantStatus)
		}
		if err := m.checkVMEditAllowed(created.UUID); !errors.Is(err, ErrVMLocked) {
			t.Fatalf("expected ErrVMLocked for lock %q, got %v", tc.lock, err)
		}

		updateCfg := cfgSnapshot
		updateCfg.Name = "renamed"
		updateBody, _ := json.Marshal(updateCfg)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/vms/"+created.UUID, bytes.NewReader(updateBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-PUQ-User", "admin")
		req.Header.Set("X-PUQ-Is-Admin", "true")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("PUT while lock=%q expected 409 Conflict, got %d body=%s", tc.lock, rec.Code, rec.Body.String())
		}
	}

	m.mu.Lock()
	m.vms[created.UUID].Lock = ""
	m.mu.Unlock()

	// Verify VMA archive preserves puqnas-vm.json fields (including Display.Type="std", KVM, TabletPointer).
	rawJSON, err := json.Marshal(created)
	if err != nil {
		t.Fatal(err)
	}
	vmaBuf := new(bytes.Buffer)
	if err := WriteVMA(vmaBuf, map[string]string{
		"qemu-server.conf": GenerateProxmoxVMConf(created),
		"puqnas-vm.json":   string(rawJSON),
	}, nil); err != nil {
		t.Fatalf("WriteVMA: %v", err)
	}
	_, _, inspectRes, err := readVMAHeaderFromReader(bytes.NewReader(vmaBuf.Bytes()))
	if err != nil {
		t.Fatalf("readVMAHeaderFromReader: %v", err)
	}
	if inspectRes.ParsedVM == nil {
		t.Fatalf("expected ParsedVM from VMA")
	}
	if inspectRes.ParsedVM.Hardware.Display.Type != "std" {
		t.Fatalf("expected restored Display.Type=std, got %q", inspectRes.ParsedVM.Hardware.Display.Type)
	}
	if !inspectRes.ParsedVM.Options.KVM || !inspectRes.ParsedVM.Options.ACPI || !inspectRes.ParsedVM.Options.TabletPointer {
		t.Fatalf("expected KVM/ACPI/TabletPointer preserved in VMA, got %+v", inspectRes.ParsedVM.Options)
	}
}

func TestFullCloneVM(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	m, _ := newComprehensiveTestManager(t)
	created, err := m.CreateVM(context.Background(), VMConfig{
		Name:      "clone-src-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 1024,
			Sockets:  1,
			Cores:    2,
			BIOS:     "ovmf",
			Machine:  "q35",
			Display:  VMDisplay{Type: "std"},
			EFIDisk:  &VMEFIDisk{StorageID: "ds1", PreEnrolledKeys: true},
			TPM:      &VMTPMState{StorageID: "ds1", Version: "2.0"},
			Disks: []VMDisk{
				{ID: "scsi0", StorageID: "ds1", Controller: "virtio-scsi-single", Format: "qcow2", SizeBytes: 64 * 1024 * 1024, Backup: true},
			},
			Networks: []VMNIC{
				{ID: "net0", Model: "virtio", Bridge: "br0", MAC: "52:54:00:aa:bb:cc"},
			},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Create fake efivars.fd and tpm state in source VM dir to verify full state copy.
	srcDir, _ := m.resolveVMDirLocked(created)
	_ = os.WriteFile(filepath.Join(srcDir, "efivars.fd"), []byte("EFI-VARS-STATE"), 0o644)
	_ = os.MkdirAll(filepath.Join(srcDir, "tpm"), 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "tpm", "tpm2-00.permall"), []byte("TPM-STATE"), 0o644)

	regen := true
	cloned, err := m.CloneVMWithOptions(context.Background(), created.UUID, CloneVMRequest{
		Name:            "clone-dst-vm",
		TargetStorageID: "ds2",
		DiskFormat:      "qcow2",
		RegenerateMACs:  &regen,
	}, "admin")
	if err != nil {
		t.Fatalf("CloneVMWithOptions: %v", err)
	}
	if cloned.UUID == created.UUID || cloned.Name != "clone-dst-vm" || cloned.StorageID != "ds2" {
		t.Fatalf("unexpected cloned metadata: %+v", cloned)
	}
	if cloned.Lock != "" || created.Lock != "" {
		t.Fatalf("expected locks cleared after clone, src=%q dst=%q", created.Lock, cloned.Lock)
	}
	if len(cloned.Hardware.Disks) != 1 || cloned.Hardware.Disks[0].StorageID != "ds2" {
		t.Fatalf("expected cloned disk on ds2, got %+v", cloned.Hardware.Disks)
	}
	if cloned.Hardware.Networks[0].MAC == created.Hardware.Networks[0].MAC {
		t.Fatalf("expected regenerated MAC address, still %s", cloned.Hardware.Networks[0].MAC)
	}
	dstDir, _ := m.resolveVMDirLocked(cloned)
	if data, err := os.ReadFile(filepath.Join(dstDir, "efivars.fd")); err != nil || string(data) != "EFI-VARS-STATE" {
		t.Fatalf("expected efivars.fd copied to clone, err=%v data=%q", err, string(data))
	}
	if data, err := os.ReadFile(filepath.Join(dstDir, "tpm", "tpm2-00.permall")); err != nil || string(data) != "TPM-STATE" {
		t.Fatalf("expected tpm state copied to clone, err=%v data=%q", err, string(data))
	}
}

func TestDatastoreDeduplicationInspectAndForceDetachDelete(t *testing.T) {
	m, _ := newComprehensiveTestManager(t)
	ctx := context.Background()

	// 1. AddDatastore must reject duplicate folder path
	if _, err := m.AddDatastore(ctx, AddDatastoreRequest{
		Name: "Dup Pool",
		Type: "folder",
		Path: m.datastores["ds1"].Path,
	}); err == nil {
		t.Fatal("expected duplicate path AddDatastore to fail")
	}

	// 2. Simulate legacy duplicate datastore sharing ds1.Path
	m.mu.Lock()
	ds1Path := m.datastores["ds1"].Path
	m.datastores["ds-dup"] = &VMDatastore{
		ID:           "ds-dup",
		Name:         "Dup Pool",
		Type:         "folder",
		Scope:        "local",
		Enabled:      true,
		ContentTypes: []string{"images", "iso", "backup"},
		Path:         ds1Path,
		Mounted:      true,
		Status:       "healthy",
		CreatedAt:    "2026-12-30T00:00:00Z",
	}
	m.mu.Unlock()

	vmUUID := "44444444-4444-4444-8444-444444444444"
	diskRel := filepath.ToSlash(filepath.Join("vms", vmUUID, "disks", "disk-dup.qcow2"))
	diskAbs := filepath.Join(ds1Path, filepath.FromSlash(diskRel))
	if err := os.MkdirAll(filepath.Dir(diskAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskAbs, []byte("fake-qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}

	vm1, err := m.CreateVM(ctx, VMConfig{
		UUID:      vmUUID,
		Name:      "inspect-dup-vm",
		StorageID: "ds1",
		Hardware: VMHardware{
			MemoryMB: 512,
			Sockets:  1,
			Cores:    1,
			Machine:  "q35",
			Disks: []VMDisk{
				{ID: "scsi0", StorageID: "ds-dup", VolumeRef: diskRel, Format: "qcow2", Controller: "virtio-scsi-single", SizeBytes: 16 * 1024 * 1024},
			},
		},
		Options: VMOptions{
			BootOrder: []VMBootEntry{{Device: "scsi0", Enabled: true}},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Inspecting ds1 must NOT mark the disk on ds-dup (same host Path) as Orphan/Unattached
	contents, err := m.InspectDatastoreContents(ctx, "ds1")
	if err != nil {
		t.Fatalf("InspectDatastoreContents(ds1): %v", err)
	}
	if len(contents.Disks) != 1 || contents.Disks[0].Orphan || contents.Disks[0].VMUUID != vm1.UUID {
		t.Fatalf("expected attached disk owned by %s, got %+v", vm1.UUID, contents.Disks)
	}

	// Removing ds-dup must succeed without "still contains VM folders" when ds1 shares Path and VM is moved to ds1
	m.deduplicateDatastoresByPath()
	m.mu.RLock()
	_, dupExists := m.datastores["ds-dup"]
	updatedVM := m.vms[vm1.UUID]
	m.mu.RUnlock()
	if dupExists {
		t.Fatal("expected ds-dup to be consolidated by deduplicateDatastoresByPath")
	}
	if updatedVM.Hardware.Disks[0].StorageID != "ds1" {
		t.Fatalf("expected disk storage_id rewritten to ds1, got %q", updatedVM.Hardware.Disks[0].StorageID)
	}

	// 3. Test DELETE /api/v1/vms/images conflict & force=1 detach-and-delete
	m.mu.RLock()
	diskPath, err := m.resolveDiskHostPathLocked(updatedVM, updatedVM.Hardware.Disks[0])
	m.mu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}

	h := m.Handler()
	reqConflict := httptest.NewRequest(http.MethodDelete, "/api/v1/vms/images?path="+diskPath+"&sync=1", nil)
	reqConflict.Header.Set("X-PUQ-User", "admin")
	reqConflict.Header.Set("X-PUQ-Is-Admin", "true")
	recConflict := httptest.NewRecorder()
	h.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict without force=1, got %d (%s)", recConflict.Code, recConflict.Body.String())
	}
	if !strings.Contains(recConflict.Body.String(), `"vm_running":false`) {
		t.Fatalf("expected structured vm_running:false in 409 body, got %s", recConflict.Body.String())
	}

	// Running VM must block even force=1
	m.runMu.Lock()
	m.running[vm1.UUID] = &vmRuntimeState{VMUUID: vm1.UUID, Status: "running"}
	m.runMu.Unlock()
	reqRunning := httptest.NewRequest(http.MethodDelete, "/api/v1/vms/images?path="+diskPath+"&force=1&sync=1", nil)
	reqRunning.Header.Set("X-PUQ-User", "admin")
	reqRunning.Header.Set("X-PUQ-Is-Admin", "true")
	recRunning := httptest.NewRecorder()
	h.ServeHTTP(recRunning, reqRunning)
	if recRunning.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict when VM is running even with force=1, got %d (%s)", recRunning.Code, recRunning.Body.String())
	}

	// Stopped VM + force=1 must detach disk and delete file
	m.runMu.Lock()
	delete(m.running, vm1.UUID)
	m.runMu.Unlock()
	reqForce := httptest.NewRequest(http.MethodDelete, "/api/v1/vms/images?path="+diskPath+"&force=1&sync=1", nil)
	reqForce.Header.Set("X-PUQ-User", "admin")
	reqForce.Header.Set("X-PUQ-Is-Admin", "true")
	recForce := httptest.NewRecorder()
	h.ServeHTTP(recForce, reqForce)
	if recForce.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on force=1 detach-and-delete, got %d (%s)", recForce.Code, recForce.Body.String())
	}
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("expected disk file %s deleted, err=%v", diskPath, err)
	}
	m.mu.RLock()
	afterVM := m.vms[vm1.UUID]
	m.mu.RUnlock()
	if len(afterVM.Hardware.Disks) != 0 || len(afterVM.Options.BootOrder) != 0 {
		t.Fatalf("expected disk detached and removed from BootOrder, got disks=%+v boot=%+v", afterVM.Hardware.Disks, afterVM.Options.BootOrder)
	}
}

func TestCDROMSharedISOLockingEmptyDriveBootIndexAndQMP(t *testing.T) {
	cfg := &VMConfig{
		UUID: "33333333-3333-4333-8333-333333333333",
		Name: "cdrom-parity",
		Hardware: VMHardware{
			MemoryMB: 2048,
			Sockets:  1,
			Cores:    2,
			BIOS:     "ovmf",
			Machine:  "q35",
			SCSIHW:   "virtio-scsi-single",
			Disks: []VMDisk{
				{ID: "scsi0", Format: "qcow2", Controller: "virtio-scsi-single"},
			},
			CDROMs: []VMCDROM{
				{Slot: "ide2", ISOPath: "isos/win,11.iso", Role: "boot"},
				{Slot: "ide3", Role: "driver"},
			},
		},
	}
	args := BuildQEMUArgs(cfg, ResolvedVMPaths{
		VMDir:       "/tmp/vm-cd",
		EFIVarsPath: "/tmp/vm-cd/efivars.fd",
		DiskPaths:   map[string]string{"scsi0": "/tmp/vm-cd/scsi0.qcow2"},
		ISOPaths:    map[string]string{"ide2": "/mnt/volumes/v1/@puq-vms/isos/win,11.iso"},
	})
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"file=/mnt/volumes/v1/@puq-vms/isos/win,,11.iso,if=none,id=drive-ide2,media=cdrom,format=raw,readonly=on,file.locking=off",
		"if=none,id=drive-ide3,media=cdrom,readonly=on",
		"id=ide2,bootindex=2",
		"id=ide3,bootindex=3",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected QEMU args to contain %q\ngot: %s", want, joined)
		}
	}

	// Verify QMP CD-ROM swap/eject uses QEMU 10 blockdev-* commands (never removed "change" command)
	sockPath := filepath.Join(t.TempDir(), "qmp.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var cmds []string
	var cmdsMu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":10,"minor":0,"micro":0}},"capabilities":["oob"]}}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			var req struct {
				Execute string `json:"execute"`
			}
			if json.Unmarshal(sc.Bytes(), &req) == nil && req.Execute != "" {
				cmdsMu.Lock()
				cmds = append(cmds, req.Execute)
				cmdsMu.Unlock()
			}
			_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
		}
	}()

	qmp, err := DialQMP(context.Background(), sockPath)
	if err != nil {
		t.Fatalf("DialQMP: %v", err)
	}
	if err := qmpChangeCDROM(context.Background(), qmp, "ide2", "/mnt/volumes/v1/@puq-vms/isos/ubuntu.iso"); err != nil {
		t.Fatalf("qmpChangeCDROM: %v", err)
	}
	if err := qmpEjectCDROM(context.Background(), qmp, "ide2"); err != nil {
		t.Fatalf("qmpEjectCDROM: %v", err)
	}
	_ = qmp.Close()
	<-done

	cmdsMu.Lock()
	gotCmds := strings.Join(cmds, ",")
	cmdsMu.Unlock()
	if strings.Contains(gotCmds, ",change,") || strings.HasSuffix(gotCmds, ",change") {
		t.Fatalf("unexpected deprecated QMP 'change' command in sequence: %s", gotCmds)
	}
	for _, wantCmd := range []string{"qmp_capabilities", "blockdev-open-tray", "blockdev-remove-medium", "blockdev-add", "blockdev-insert-medium", "blockdev-close-tray"} {
		if !strings.Contains(gotCmds, wantCmd) {
			t.Fatalf("expected QMP sequence to contain %q, got %s", wantCmd, gotCmds)
		}
	}
}
