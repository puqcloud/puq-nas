// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPlannerHR2NineMixedDrives_3x30_3x40_3x50(t *testing.T) {
	const gib = uint64(1024 * 1024 * 1024)
	disks := []DiskCandidate{
		{DevPath: "/dev/sda", SizeBytes: 30 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdb", SizeBytes: 30 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdc", SizeBytes: 30 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdd", SizeBytes: 40 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sde", SizeBytes: 40 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdf", SizeBytes: 40 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdg", SizeBytes: 50 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdh", SizeBytes: 50 * gib, MediaType: "HDD"},
		{DevPath: "/dev/sdi", SizeBytes: 50 * gib, MediaType: "HDD"},
	}

	plan, err := PlanPool("puq-hr2", disks)
	if err != nil {
		t.Fatalf("PlanPool(puq-hr2) failed: %v", err)
	}
	if len(plan.Layers) != 2 {
		t.Fatalf("expected 2 RAID6 layers (9x18G and 6x10G) + 30G unallocated tail, got %d", len(plan.Layers))
	}
	if plan.Layers[0].MDLevel != "raid6" || len(plan.Layers[0].Disks) != 9 {
		t.Fatalf("unexpected layer 1: %+v", plan.Layers[0])
	}
	if plan.Layers[1].MDLevel != "raid6" || len(plan.Layers[1].Disks) != 6 {
		t.Fatalf("unexpected layer 2: %+v", plan.Layers[1])
	}
	expectedUsable := plan.Layers[0].SliceBytes*7 + plan.Layers[1].SliceBytes*4
	if plan.TotalUsableBytes != expectedUsable || plan.TotalUsableBytes < 165*gib {
		t.Fatalf("expected %d usable bytes (>=165 GiB), got %d", expectedUsable, plan.TotalUsableBytes)
	}
	if plan.UnallocatedBytes < 29*gib || plan.UnallocatedBytes > 31*gib {
		t.Fatalf("expected ~30 GiB unallocated upper tail across 3x50G drives, got %d", plan.UnallocatedBytes)
	}
}

func TestInspectVolumeMountStateAndIgnorableErrors(t *testing.T) {
	if got := ExtractManagedVolumeID("/mnt/volumes/va931109d/@puq-vms/vm1"); got != "va931109d" {
		t.Fatalf("unexpected volume id: %q", got)
	}
	if got := ExtractManagedVolumeID("/tmp/other"); got != "" {
		t.Fatalf("expected empty volume id for non-managed path, got %q", got)
	}
	if !IsFilesystemErrorIgnorableOnDelete(syscall.EROFS) {
		t.Fatalf("expected EROFS to be ignorable on force delete")
	}
	if !IsFilesystemErrorIgnorableOnDelete(syscall.EIO) {
		t.Fatalf("expected EIO to be ignorable on force delete")
	}
	if !IsFilesystemErrorIgnorableOnDelete(os.ErrNotExist) {
		t.Fatalf("expected ErrNotExist to be ignorable on force delete")
	}
	if IsFilesystemErrorIgnorableOnDelete(errors.New("permission denied")) {
		t.Fatalf("unexpected ignorable error")
	}
	// Non-existent path must report Mounted: false.
	st := InspectVolumeMountState(filepath.Join(t.TempDir(), "missing-vol"))
	if st.Mounted {
		t.Fatalf("expected Mounted=false for unmounted temp path")
	}
}

func TestStorageTaskQueueOverlay(t *testing.T) {
	m := &Manager{}
	jobID := m.StartStorageTask("pool", "p1", "Pool 1", "create_pool", "Create Pool 1", "Formatting...")
	if jobID == "" {
		t.Fatalf("expected non-empty job ID")
	}
	aj := activeTaskJobForTarget("pool", "p1")
	if aj == nil || !aj.Busy || aj.Operation != "create_pool" {
		t.Fatalf("expected active busy PoolJobStatus, got %+v", aj)
	}
	m.CompleteStorageTask("pool", "p1", "Done")
	if aj2 := activeTaskJobForTarget("pool", "p1"); aj2 != nil {
		t.Fatalf("expected cleared active job after completion, got %+v", aj2)
	}
}
