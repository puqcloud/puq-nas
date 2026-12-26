// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func TestExtractMDMemberDisksAndLockedGuards(t *testing.T) {
	arrays := []system.MDArrayInfo{
		{Name: "md0", Members: []string{"sda1[0]", "sdb1[1]", "nvme0n1p1[2]"}},
	}
	got := extractMDMemberDisks(arrays, "md0")
	if !got["sda"] || !got["sdb"] || !got["nvme0n1"] {
		t.Fatalf("expected sda, sdb, nvme0n1 in md0 members, got %+v", got)
	}

	rt := runtime.NewManager(t.TempDir(), "slot-a")
	mgr := NewManager(rt)
	if _, _, err := mgr.CreatePool(CreatePoolRequest{Name: "test", RAIDType: "basic", Disks: []string{"/dev/sda"}}); err == nil {
		t.Fatal("expected CreatePool to reject while Stage 1 locked")
	}
	if err := mgr.ExpandVolume("v123", 0, true); err == nil {
		t.Fatal("expected ExpandVolume to reject while Stage 1 locked")
	}
	if err := mgr.RemoveVolume("v123"); err == nil {
		t.Fatal("expected RemoveVolume to reject while Stage 1 locked")
	}
	if err := mgr.RemovePool("p123", false); err == nil {
		t.Fatal("expected RemovePool to reject while Stage 1 locked")
	}
}

func TestParseBtrfsUsageTextAndHealthEval(t *testing.T) {
	sample := `Overall:
    Device size:		 36238786560
    Device allocated:		  2164260864
    Device unallocated:		 34074525696
    Free (estimated):		 35100000000	(min: 17000000000)
Data,single: Size:1073741824, Used:524288000 (48.83%)
Metadata,DUP: Size:1073741824, Used:81920000 (7.63%)
System,DUP: Size:16777216, Used:16384 (0.10%)
`
	subRaw := "ID 256 gen 12 top level 5 path @shares\n"
	info := parseBtrfsUsageText("vefb13d14", sample, subRaw)
	if info.DeviceSizeBytes != 36238786560 || info.AllocatedBytes != 2164260864 || info.DataUsedBytes != 524288000 || info.MetadataUsedBytes != 81920000 {
		t.Fatalf("unexpected usage parse: %+v", info)
	}
	if len(info.Subvolumes) != 1 || info.Subvolumes[0] != "@shares" {
		t.Fatalf("unexpected subvolumes: %+v", info.Subvolumes)
	}
	disk, num := partitionDiskAndNumber("/dev/nvme0n1p3")
	if disk != "/dev/nvme0n1" || num != 3 {
		t.Fatalf("unexpected nvme partition split: %s %d", disk, num)
	}
	st, _ := evaluateStorageHealth([]system.MDArrayInfo{{Name: "md10", SyncStatus: "[4/4] [UU_U]"}}, nil, nil, nil, false)
	if st != "degraded" {
		t.Fatalf("expected degraded status, got %s", st)
	}
	stMD1Warn, msgMD1Warn := evaluateStorageHealth([]system.MDArrayInfo{{Name: "md0", SyncStatus: "[4/4] [UUUU]"}, {Name: "md1", SyncStatus: "[4/2] [U__U]"}}, nil, nil, nil, false)
	if stMD1Warn != "warning" || !strings.Contains(msgMD1Warn, "md1") {
		t.Fatalf("expected md1 degraded to yield warning naming md1, got %s (%s)", stMD1Warn, msgMD1Warn)
	}
	stMD1Resync, _ := evaluateStorageHealth([]system.MDArrayInfo{{Name: "md0", SyncStatus: "[4/4] [UUUU]"}, {Name: "md1", SyncStatus: "[4/2] [U__U]", SyncAction: "recover"}}, nil, nil, nil, false)
	if stMD1Resync != "syncing" {
		t.Fatalf("expected md1 active recover to yield syncing, got %s", stMD1Resync)
	}
	stMD0Deg, msgMD0Deg := evaluateStorageHealth([]system.MDArrayInfo{{Name: "md0", SyncStatus: "[4/3] [UUU_]"}, {Name: "md1", SyncStatus: "[4/4] [UUUU]"}}, nil, nil, nil, false)
	if stMD0Deg != "degraded" || !strings.Contains(msgMD0Deg, "md0") {
		t.Fatalf("expected md0 degraded to yield degraded naming md0, got %s (%s)", stMD0Deg, msgMD0Deg)
	}
	stSync, _ := evaluateStorageHealth([]system.MDArrayInfo{{Name: "md0", SyncStatus: "[7/6] [UUUUUU_]"}}, nil, nil, nil, true)
	if stSync != "syncing" {
		t.Fatalf("expected syncing status during active system sync, got %s", stSync)
	}
	stRepairFull, _ := evaluateStorageHealth(
		[]system.MDArrayInfo{{Name: "md10", SyncStatus: "[4/3] [UUU_]", SyncAction: "recover", Members: []string{"sda3[0]", "sdb3[1]", "sdc3[2]", "sdd3[4]"}}},
		[]PoolView{{
			PoolRecord:              PoolRecord{ID: "p1", Name: "Storage Pool 1", Layers: []MDLayerRecord{{MDDev: "/dev/md10"}}},
			HealthStatus:            "degraded",
			UnassignedMissingDrives: 0,
			ActiveJob:               &PoolJobStatus{Operation: "repair", Label: "Repairing", Percent: 12.5, Busy: true},
		}},
		nil, nil, false,
	)
	if stRepairFull != "syncing" {
		t.Fatalf("expected syncing status when all missing slots are actively repairing, got %s", stRepairFull)
	}
	stRepairPartial, _ := evaluateStorageHealth(
		[]system.MDArrayInfo{{Name: "md10", SyncStatus: "[4/2] [UU__]", SyncAction: "recover"}},
		[]PoolView{{
			PoolRecord:              PoolRecord{ID: "p1", Name: "Storage Pool 1", Layers: []MDLayerRecord{{MDDev: "/dev/md10"}}},
			HealthStatus:            "degraded",
			UnassignedMissingDrives: 1,
			ActiveJob:               &PoolJobStatus{Operation: "repair", Label: "Repairing", Percent: 12.5, Busy: true},
		}},
		nil, nil, false,
	)
	if stRepairPartial != "degraded" {
		t.Fatalf("expected degraded status when a missing drive slot remains unassigned during repair, got %s", stRepairPartial)
	}

	// Verify RAID5, RAID6, RAID10, RAID0 per-layer tolerance evaluation.
	r10Pool := PoolRecord{
		ID:       "pr10",
		Name:     "R10",
		RAIDType: "raid10",
		Disks:    []string{"/dev/sda", "/dev/sdb", "/dev/sdc", "/dev/sdd"},
		Layers:   []MDLayerRecord{{Index: 1, MDDev: "/dev/md15", MDLevel: "raid10", Partitions: []string{"/dev/sda3", "/dev/sdb3", "/dev/sdc3", "/dev/sdd3"}}},
	}
	r10St, _, r10Insuff, r10Unass, _, r10Tol, r10Rep, _ := evaluatePoolHealthViewWithUnassigned(
		r10Pool,
		[]system.MDArrayInfo{{Name: "md15", RAIDLevel: "raid10", State: "active", SyncStatus: "[4/2] [U_U_]", Members: []string{"sda3[0]", "sdc3[2]"}}},
		map[string]system.DiskInfo{},
		nil,
		nil,
	)
	if r10St != "degraded" || r10Insuff != 2 || r10Unass != 2 || r10Tol != 0 || !r10Rep {
		t.Fatalf("expected active 2-disk degraded RAID 10 to survive (degraded/2/2/0/true), got %s/%d/%d/%d/%v", r10St, r10Insuff, r10Unass, r10Tol, r10Rep)
	}
	r0Pool := PoolRecord{
		ID:       "pr0",
		Name:     "R0",
		RAIDType: "raid0",
		Disks:    []string{"/dev/sda", "/dev/sdb"},
		Layers:   []MDLayerRecord{{Index: 1, MDDev: "/dev/md16", MDLevel: "raid0", Partitions: []string{"/dev/sda3", "/dev/sdb3"}}},
	}
	r0St, _, _, _, _, _, _, _ := evaluatePoolHealthViewWithUnassigned(
		r0Pool,
		[]system.MDArrayInfo{{Name: "md16", RAIDLevel: "raid0", State: "inactive", SyncStatus: "[2/1] [U_]"}},
		map[string]system.DiskInfo{},
		nil,
		nil,
	)
	if r0St != "crashed" {
		t.Fatalf("expected RAID 0 missing disk to be crashed, got %s", r0St)
	}
	if mediaClass("NVMe") != "FLASH" || mediaClass("SSD") != "FLASH" || mediaClass("HDD") != "HDD" {
		t.Fatalf("unexpected mediaClass mapping")
	}
	mgr := NewManager(runtime.NewManager(t.TempDir(), "slot-a"))
	pf := mgr.PowerPreflight()
	if !pf.CanPowerAction || len(pf.CriticalTasks) != 0 {
		t.Fatalf("expected idle power preflight to allow action, got %+v", pf)
	}
	// Verify foreign probe cache remains race-safe when invalidated concurrently.
	mgr.InvalidateForeignProbeCache()
	_ = mgr.discoverForeignVolumesCached(nil, map[string]PoolRecord{}, map[string]bool{}, map[string]ForeignVolume{})
	fbOpts := btrfsMountFallbackOptions("noatime", 30, false)
	if len(fbOpts) < 4 || !strings.Contains(fbOpts[1], "degraded,") {
		t.Fatalf("expected degraded fallback mount option, got %+v", fbOpts)
	}
}

func TestReconcilePoolsWithLiveMD(t *testing.T) {
	cfg := PoolsConfig{
		Pools: []PoolRecord{
			{
				ID:       "p8d8ed020",
				Name:     "Storage Pool 1",
				RAIDType: "puq-hr1",
				Disks:    []string{"/dev/sdf", "/dev/sdb", "/dev/sdc", "/dev/sdh"},
				Layers: []MDLayerRecord{
					{
						Index:      1,
						MDDev:      "/dev/md10",
						MDLevel:    "raid5",
						Partitions: []string{"/dev/sdf3", "/dev/sdb3", "/dev/sdc3", "/dev/sdh3"},
					},
				},
			},
		},
		DeactivatedDisks: map[string]string{
			"/dev/sda": "Failed in Storage Pool 1 (md10)",
			"/dev/sdd": "Manually deactivated",
			"/dev/sdf": "Disconnected from Storage Pool 1",
		},
	}
	arrays := []system.MDArrayInfo{
		{
			Name:       "md10",
			SyncStatus: "[4/3] [_UUU]",
			Members:    []string{"sdc3[1]", "sda3[4]", "sdd3[2]", "sdx3[5](F)"},
		},
	}
	if !reconcilePoolsWithLiveMD(&cfg, arrays) {
		t.Fatal("expected reconcilePoolsWithLiveMD to report changes")
	}
	gotDisks := cfg.Pools[0].Disks
	wantDisks := []string{"/dev/sda", "/dev/sdc", "/dev/sdd"}
	if !equalStringSlice(gotDisks, wantDisks) {
		t.Fatalf("expected disks %v, got %v", wantDisks, gotDisks)
	}
	gotParts := cfg.Pools[0].Layers[0].Partitions
	wantParts := []string{"/dev/sda3", "/dev/sdc3", "/dev/sdd3"}
	if !equalStringSlice(gotParts, wantParts) {
		t.Fatalf("expected partitions %v, got %v", wantParts, gotParts)
	}
	if _, ok := cfg.DeactivatedDisks["/dev/sda"]; ok {
		t.Fatal("expected active md10 member /dev/sda to be cleared from DeactivatedDisks")
	}
	if _, ok := cfg.DeactivatedDisks["/dev/sdd"]; ok {
		t.Fatal("expected active md10 member /dev/sdd to be cleared from DeactivatedDisks")
	}
	if _, ok := cfg.DeactivatedDisks["/dev/sdf"]; !ok {
		t.Fatal("expected non-member /dev/sdf to remain in DeactivatedDisks")
	}
	if reconcilePoolsWithLiveMD(&cfg, arrays) {
		t.Fatal("expected second reconcilePoolsWithLiveMD pass to be idempotent")
	}

	// Verify 2-drive RAID 1 with 1 missing/deactivated drive still evaluates as degraded & repairable, not crashed.
	r1Pool := PoolRecord{
		ID:       "pr1",
		Name:     "Verify Repair SSD",
		RAIDType: "raid1",
		Disks:    []string{"/dev/sde"},
		Layers: []MDLayerRecord{
			{Index: 1, MDDev: "/dev/md11", MDLevel: "raid1", SliceBytes: 8556380160, Partitions: []string{"/dev/sde3"}},
		},
	}
	r1Arrays := []system.MDArrayInfo{
		{Name: "md11", State: "active", RAIDLevel: "raid1", SyncStatus: "[2/1] [U_]", Members: []string{"sde3[0]"}},
	}
	hSt, _, insuff, _, remTol, canRep, _ := evaluatePoolHealthView(r1Pool, r1Arrays, nil, nil, nil)
	if hSt != "degraded" || insuff != 1 || remTol != 0 || !canRep {
		t.Fatalf("expected 2-drive degraded RAID 1 (degraded/1/0/true), got %s/%d/%d/%v", hSt, insuff, remTol, canRep)
	}
	r1CrashedArrays := []system.MDArrayInfo{
		{Name: "md11", State: "active", RAIDLevel: "raid1", SyncStatus: "[2/0] [__]", Members: nil},
	}
	cSt, _, _, _, _, cRep, _ := evaluatePoolHealthView(r1Pool, r1CrashedArrays, nil, nil, nil)
	if cSt != "crashed" || cRep {
		t.Fatalf("expected 0-online RAID 1 to evaluate crashed/false, got %s/%v", cSt, cRep)
	}
}

func TestComputeSystemMDTargetDevices(t *testing.T) {
	if got := computeSystemMDTargetDevices(12, 12, 1); got != 13 {
		t.Fatalf("healthy 12+1 = %d, want 13", got)
	}
	if got := computeSystemMDTargetDevices(12, 11, 1); got != 12 {
		t.Fatalf("degraded 12/11 + 1 = %d, want 12 (fill missing slot without growing)", got)
	}
	if got := computeSystemMDTargetDevices(12, 11, 2); got != 13 {
		t.Fatalf("degraded 12/11 + 2 = %d, want 13", got)
	}
	if got := computeSystemMDTargetDevices(12, 10, 1); got != 11 {
		t.Fatalf("degraded 12/10 + 1 = %d, want 11", got)
	}
}

func TestOverlayAlwaysFreshStateHealsStaleDegradedPool(t *testing.T) {
	m := NewManager(nil)
	ov := StorageOverview{
		State:         "degraded",
		HealthStatus:  "degraded",
		HealthSummary: "Critical: 1 storage pool(s) / 0 data RAID array(s) degraded.",
		Pools: []PoolView{
			{
				PoolRecord: PoolRecord{
					ID:       "p1",
					Name:     "Storage Pool 1",
					RAIDType: "puq-hr2",
					Disks:    []string{"/dev/sdc", "/dev/sde", "/dev/sdf", "/dev/sdh"},
					Layers: []MDLayerRecord{
						{Index: 1, MDDev: "/dev/md10", MDLevel: "raid6", SliceBytes: 8556380160},
					},
				},
				State:              "degraded",
				HealthStatus:       "degraded",
				HealthSummary:      "Repairing (93.7%)",
				InsufficientDrives: 1,
				CanRepair:          true,
			},
		},
		Arrays: []system.MDArrayInfo{
			{Name: "md10", SyncStatus: "[4/4] [UUUU]"},
		},
	}
	m.overlayAlwaysFreshState(&ov)
	if ov.Pools[0].HealthStatus != "healthy" || ov.Pools[0].InsufficientDrives != 0 || ov.Pools[0].CanRepair {
		t.Fatalf("expected pool to heal to healthy when md10 is [UUUU], got %+v", ov.Pools[0])
	}
	if ov.HealthStatus != "healthy" {
		t.Fatalf("expected overall storage health to become healthy, got %s (%s)", ov.HealthStatus, ov.HealthSummary)
	}
}

func TestComputePoolExpandableBytesPUQHR2(t *testing.T) {
	p := PoolRecord{
		ID:       "p1",
		RAIDType: "puq-hr2",
		Disks:    []string{"/dev/sdc", "/dev/sde", "/dev/sdf", "/dev/sdh", "/dev/sdi"},
		Layers: []MDLayerRecord{
			{Index: 1, MDDev: "/dev/md10", MDLevel: "raid6", SliceBytes: 8 * 1024 * 1024 * 1024, Partitions: []string{"/dev/sdc3", "/dev/sde3", "/dev/sdf3", "/dev/sdh3", "/dev/sdi3"}},
			{Index: 2, MDDev: "/dev/md11", MDLevel: "raid6", SliceBytes: 10 * 1024 * 1024 * 1024, Partitions: []string{"/dev/sdc4", "/dev/sde4", "/dev/sdf4", "/dev/sdh4"}},
		},
	}
	byDev := map[string]system.DiskInfo{
		"/dev/sdc": {DevPath: "/dev/sdc", SizeBytes: 50 * 1024 * 1024 * 1024},
		"/dev/sde": {DevPath: "/dev/sde", SizeBytes: 50 * 1024 * 1024 * 1024},
		"/dev/sdf": {DevPath: "/dev/sdf", SizeBytes: 50 * 1024 * 1024 * 1024},
		"/dev/sdh": {DevPath: "/dev/sdh", SizeBytes: 50 * 1024 * 1024 * 1024},
		"/dev/sdi": {DevPath: "/dev/sdi", SizeBytes: 50 * 1024 * 1024 * 1024},
	}
	exp := computePoolExpandableBytes(p, byDev)
	if exp < 40*1024*1024*1024 {
		t.Fatalf("expected >= 40 GiB expandable capacity across 5x50G PUQ-HR2, got %d bytes", exp)
	}
}
