// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "testing"

func TestPlanPoolPUQHR1Heterogeneous(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	disks := []DiskCandidate{
		{DevPath: "/dev/sda", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdb", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdc", SizeBytes: 30 * gib},
		{DevPath: "/dev/sdd", SizeBytes: 40 * gib},
	}

	plan, err := PlanPool("puq-hr1", disks)
	if err != nil {
		t.Fatalf("PlanPool puq-hr1 failed: %v", err)
	}
	if len(plan.Layers) != 2 {
		t.Fatalf("expected 2 PUQ-HR1 layers (raid5 + raid1), got %d: %+v", len(plan.Layers), plan.Layers)
	}
	if plan.Layers[0].MDLevel != "raid5" || len(plan.Layers[0].Disks) != 4 {
		t.Fatalf("unexpected layer 0: %+v", plan.Layers[0])
	}
	if plan.Layers[1].MDLevel != "raid1" || len(plan.Layers[1].Disks) != 2 {
		t.Fatalf("unexpected layer 1: %+v", plan.Layers[1])
	}
	if plan.UnallocatedBytes < 9*gib || plan.UnallocatedBytes > 11*gib {
		t.Fatalf("expected ~10 GiB unallocated tail on 40G drive, got %d", plan.UnallocatedBytes)
	}
	if plan.TotalUsableBytes-plan.MaxVolumeBytes < DRBDReserveBytes {
		t.Fatalf("expected >= 128 MiB DRBD reserve preserved")
	}
}

func TestPlanPoolStandardRAIDValidation(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	twoDisks := []DiskCandidate{
		{DevPath: "/dev/sde", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdf", SizeBytes: 20 * gib},
	}

	p1, err := PlanPool("raid1", twoDisks)
	if err != nil || p1.Layers[0].MDLevel != "raid1" || p1.MaxVolumeBytes == 0 {
		t.Fatalf("expected valid 2-disk raid1: err=%v plan=%+v", err, p1)
	}

	if _, err := PlanPool("raid5", twoDisks); err == nil {
		t.Fatal("expected raid5 with 2 disks to fail")
	}
	if _, err := PlanPool("raid6", twoDisks); err == nil {
		t.Fatal("expected raid6 with 2 disks to fail")
	}
	if _, err := PlanPool("raid10", twoDisks); err == nil {
		t.Fatal("expected raid10 with 2 disks to fail")
	}

	fourDisks := append(twoDisks,
		DiskCandidate{DevPath: "/dev/sda", SizeBytes: 20 * gib},
		DiskCandidate{DevPath: "/dev/sdb", SizeBytes: 20 * gib},
	)
	p10, err := PlanPool("raid10", fourDisks)
	if err != nil || p10.Layers[0].MDLevel != "raid10" {
		t.Fatalf("expected valid 4-disk raid10: err=%v plan=%+v", err, p10)
	}
}

func TestPlanPoolPUQHR2Validation(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	threeDisks := []DiskCandidate{
		{DevPath: "/dev/sda", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdb", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdc", SizeBytes: 20 * gib},
	}
	if _, err := PlanPool("puq-hr2", threeDisks); err == nil {
		t.Fatal("expected puq-hr2 with 3 disks to fail")
	}
}

func TestPlanPoolPUQHR2HomogeneousAndHeterogeneous(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	fourDisks := []DiskCandidate{
		{DevPath: "/dev/sda", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdb", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdc", SizeBytes: 30 * gib},
		{DevPath: "/dev/sdd", SizeBytes: 40 * gib},
	}
	plan4, err := PlanPool("puq-hr2", fourDisks)
	if err != nil {
		t.Fatalf("PlanPool puq-hr2 4 disks failed: %v", err)
	}
	if len(plan4.Layers) != 1 || plan4.Layers[0].MDLevel != "raid6" || len(plan4.Layers[0].Disks) != 4 {
		t.Fatalf("unexpected 4-disk puq-hr2 plan: %+v", plan4.Layers)
	}
	if plan4.UnallocatedBytes < 29*gib || plan4.UnallocatedBytes > 31*gib {
		t.Fatalf("expected ~30 GiB unallocated tail across 30G+40G drives, got %d", plan4.UnallocatedBytes)
	}
	if plan4.TotalUsableBytes-plan4.MaxVolumeBytes < DRBDReserveBytes {
		t.Fatalf("expected >= 128 MiB DRBD reserve preserved")
	}

	sixDisks := []DiskCandidate{
		{DevPath: "/dev/sda", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdb", SizeBytes: 20 * gib},
		{DevPath: "/dev/sdc", SizeBytes: 40 * gib},
		{DevPath: "/dev/sdd", SizeBytes: 40 * gib},
		{DevPath: "/dev/sde", SizeBytes: 40 * gib},
		{DevPath: "/dev/sdf", SizeBytes: 40 * gib},
	}
	plan6, err := PlanPool("puq-hr2", sixDisks)
	if err != nil {
		t.Fatalf("PlanPool puq-hr2 6 disks failed: %v", err)
	}
	if len(plan6.Layers) != 2 {
		t.Fatalf("expected 2 puq-hr2 raid6 layers, got %d: %+v", len(plan6.Layers), plan6.Layers)
	}
	if plan6.Layers[0].MDLevel != "raid6" || len(plan6.Layers[0].Disks) != 6 {
		t.Fatalf("unexpected layer 0: %+v", plan6.Layers[0])
	}
	if plan6.Layers[1].MDLevel != "raid6" || len(plan6.Layers[1].Disks) != 4 {
		t.Fatalf("unexpected layer 1: %+v", plan6.Layers[1])
	}
	if plan6.UnallocatedBytes != 0 {
		t.Fatalf("expected 0 unallocated bytes on symmetric 6-disk puq-hr2, got %d", plan6.UnallocatedBytes)
	}
	if plan6.TotalUsableBytes-plan6.MaxVolumeBytes < DRBDReserveBytes {
		t.Fatalf("expected >= 128 MiB DRBD reserve preserved")
	}
}

func TestPlanPoolJBODHeterogeneousPerDiskBasicLayers(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	disks := []DiskCandidate{
		{DevPath: "/dev/sdd", SizeBytes: 500 * gib},
		{DevPath: "/dev/sdc", SizeBytes: 1000 * gib},
		{DevPath: "/dev/sdb", SizeBytes: 2000 * gib},
	}

	plan, err := PlanPool("jbod", disks)
	if err != nil {
		t.Fatalf("PlanPool jbod failed: %v", err)
	}
	if len(plan.Layers) != 3 {
		t.Fatalf("expected 3 per-disk basic layers for jbod, got %d: %+v", len(plan.Layers), plan.Layers)
	}
	var sum uint64
	for i, l := range plan.Layers {
		if l.MDLevel != "basic" {
			t.Fatalf("layer %d MDLevel = %q, want basic", i, l.MDLevel)
		}
		if len(l.Disks) != 1 {
			t.Fatalf("layer %d Disks = %v, want 1 disk", i, l.Disks)
		}
		if l.SliceBytes != l.UsableBytes || l.SliceBytes == 0 {
			t.Fatalf("layer %d SliceBytes=%d UsableBytes=%d", i, l.SliceBytes, l.UsableBytes)
		}
		if l.SliceBytes > disks[0].SizeBytes && l.Disks[0] == "/dev/sdd" {
			t.Fatalf("layer for /dev/sdd exceeded disk size: %d", l.SliceBytes)
		}
		sum += l.UsableBytes
	}
	if sum != plan.TotalUsableBytes {
		t.Fatalf("sum of layer usable bytes %d != TotalUsableBytes %d", sum, plan.TotalUsableBytes)
	}
}
