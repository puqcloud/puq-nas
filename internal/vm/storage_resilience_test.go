// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVMMStorageResilienceAndIsolation(t *testing.T) {
	mgr, healthyDSDir := newTestManager(t)

	// Add a second datastore pointing to an unmounted/crashed managed volume path.
	mgr.mu.Lock()
	mgr.datastores["ds-crashed"] = &VMDatastore{
		ID:           "ds-crashed",
		Name:         "Crashed Pool DS",
		Type:         "local_btrfs",
		Enabled:      true,
		Path:         "/mnt/volumes/volcrashed99/@puq-vms",
		VolumeID:     "volcrashed99",
		Status:       "crashed",
		StatusReason: "Backing storage pool/volume is crashed",
	}
	mgr.datastores["ds-degraded"] = &VMDatastore{
		ID:       "ds-degraded",
		Name:     "Degraded Healthy Mount DS",
		Type:     "local_btrfs",
		Enabled:  true,
		Mounted:  true,
		Path:     healthyDSDir,
		Status:   "healthy",
	}

	// VM on healthy/degraded datastore with actual disk file -> NOT broken!
	okDiskPath := filepath.Join(healthyDSDir, "images", "vm-ok", "disk0.qcow2")
	if err := os.MkdirAll(filepath.Dir(okDiskPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(okDiskPath, []byte("qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}
	vmOK := &VMConfig{
		UUID:      "vm-ok-uuid",
		Name:      "vm-ok",
		StorageID: "ds-degraded",
		Hardware: VMHardware{
			Sockets:  1,
			Cores:    2,
			MemoryMB: 1024,
			Disks: []VMDisk{
				{ID: "scsi0", StorageID: "ds-degraded", VolumeRef: "images/vm-ok/disk0.qcow2", SizeBytes: 10 << 30},
			},
		},
	}

	// VM on crashed datastore -> MUST report StorageBroken=true and block StartVM.
	vmCrashed := &VMConfig{
		UUID:      "vm-crashed-uuid",
		Name:      "vm-crashed",
		StorageID: "ds-crashed",
		Hardware: VMHardware{
			Sockets:  1,
			Cores:    2,
			MemoryMB: 1024,
			Disks: []VMDisk{
				{ID: "scsi0", StorageID: "ds-crashed", VolumeRef: "images/vm-crashed/disk0.qcow2", SizeBytes: 10 << 30},
			},
		},
	}
	mgr.vms[vmOK.UUID] = vmOK
	mgr.vms[vmCrashed.UUID] = vmCrashed

	if broken, _, reason := mgr.isVMStorageBrokenLocked(vmOK); broken {
		t.Fatalf("expected vm-ok on degraded-but-mounted datastore to stay operational, got broken=%q", reason)
	}
	broken, _, reason := mgr.isVMStorageBrokenLocked(vmCrashed)
	if !broken || !strings.Contains(strings.ToLower(reason), "crashed") {
		t.Fatalf("expected vm-crashed to report StorageBroken, got broken=%v reason=%q", broken, reason)
	}
	mgr.mu.Unlock()

	views := mgr.ListVMs("admin", true, nil)
	if len(views) != 2 {
		t.Fatalf("expected 2 VMs, got %d", len(views))
	}
	for _, sv := range views {
		if sv.Config.UUID == vmOK.UUID && sv.StorageBroken {
			t.Fatalf("vm-ok must not be StorageBroken")
		}
		if sv.Config.UUID == vmCrashed.UUID && !sv.StorageBroken {
			t.Fatalf("vm-crashed must be StorageBroken")
		}
	}

	if err := mgr.StartVM(context.Background(), vmCrashed.UUID, "admin"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "crashed") {
		t.Fatalf("expected StartVM on crashed storage to be rejected, got: %v", err)
	}

	// Force-delete of VM on crashed storage must succeed cleanly.
	if err := mgr.DeleteVMForceWithOptions(vmCrashed.UUID, true, true, true, "admin"); err != nil {
		t.Fatalf("DeleteVMForceWithOptions on crashed storage failed: %v", err)
	}
	if _, exists := mgr.vms[vmCrashed.UUID]; exists {
		t.Fatalf("expected vm-crashed deleted cleanly")
	}
	if _, exists := mgr.vms[vmOK.UUID]; !exists {
		t.Fatalf("expected vm-ok unaffected by vm-crashed deletion")
	}
}
