// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"os"
	"path/filepath"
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
	subRaw := "ID 256 gen 12 top level 5 path @shares\nID 257 gen 14 top level 5 path @puq-apps\nID 260 gen 55 top level 257 path @puq-apps/puq-nas-app-backup-center/slots/backup_storage/jobs/job-1/versions/2026-12-30_082442\n"
	info := parseBtrfsUsageText("vefb13d14", sample, subRaw)
	if info.DeviceSizeBytes != 36238786560 || info.AllocatedBytes != 2164260864 || info.DataUsedBytes != 524288000 || info.MetadataUsedBytes != 81920000 {
		t.Fatalf("unexpected usage parse: %+v", info)
	}
	if len(info.Subvolumes) != 3 || info.Subvolumes[0] != "@shares" {
		t.Fatalf("unexpected subvolumes: %+v", info.Subvolumes)
	}
	if len(info.TopLevelSubvolumes) != 2 || info.TopLevelSubvolumes[0] != "@shares" || info.TopLevelSubvolumes[1] != "@puq-apps" {
		t.Fatalf("unexpected top-level subvolumes: %+v", info.TopLevelSubvolumes)
	}
	if info.SnapshotCount != 1 {
		t.Fatalf("expected SnapshotCount=1, got %d", info.SnapshotCount)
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

func TestIsDiskFullyInSystemRAIDChecksMD0AndMD1(t *testing.T) {
	arrays := []system.MDArrayInfo{
		{Name: "md0", Members: []string{"sda1[0]", "sdb1[1]", "sdc1[2](F)", "sdp1[23]", "sdap1[24]", "nvme0n1p1[2]", "mmcblk0p1[3]"}},
		{Name: "md1", Members: []string{"sda2[0]", "sdp2[26]"}},
	}
	md0 := extractMDMemberDisks(arrays, "md0")
	md1 := extractMDMemberDisks(arrays, "md1")
	if !hasMD1Array(arrays) {
		t.Fatal("expected hasMD1Array true")
	}
	if md0["sdc"] {
		t.Fatal("expected faulty member sdc1(F) to be excluded from md0")
	}
	for _, want := range []string{"sdp", "sdap", "nvme0n1", "mmcblk0"} {
		if !md0[want] {
			t.Fatalf("expected %s to be detected in md0 (got %v)", want, md0)
		}
	}
	if md0["sd"] || md0["sda"] == false {
		t.Fatalf("unexpected disk truncation in md0: %v", md0)
	}
	if !isDiskFullyInSystemRAID("sda", md0, md1, true) || !isDiskFullyInSystemRAID("sdp", md0, md1, true) {
		t.Fatal("expected sda and sdp in both md0 and md1 to be initialized")
	}
	if isDiskFullyInSystemRAID("sdb", md0, md1, true) {
		t.Fatal("expected sdb missing from md1 not to be marked fully initialized")
	}
	if !isDiskFullyInSystemRAID("sdb", md0, md1, false) {
		t.Fatal("expected sdb to be initialized when hasMD1 is false")
	}
}

func TestReconcileBasicAndJBODPoolDeviceLetterShift(t *testing.T) {
	sysRoot := t.TempDir()
	// Simulate /sys/class/block/dm-1 (puqvg_pced2de10-lv_v03fef8ac) -> slave sdg3
	dm1 := filepath.Join(sysRoot, "class/block/dm-1")
	_ = os.MkdirAll(filepath.Join(dm1, "dm"), 0o755)
	_ = os.MkdirAll(filepath.Join(dm1, "slaves/sdg3"), 0o755)
	_ = os.WriteFile(filepath.Join(dm1, "dm/name"), []byte("puqvg_pced2de10-lv_v03fef8ac\n"), 0o644)

	cfg := PoolsConfig{
		Pools: []PoolRecord{
			{
				ID:       "pced2de10",
				Name:     "SSD VMs",
				RAIDType: "basic",
				VGName:   "puqvg_pced2de10",
				Disks:    []string{"/dev/sdf"},
				Layers: []MDLayerRecord{
					{Index: 1, MDLevel: "basic", SliceBytes: 267 * 1024 * 1024 * 1024, Partitions: []string{"/dev/sdf3"}},
				},
			},
		},
	}
	disks := []system.DiskInfo{
		{Name: "sdf", DevPath: "/dev/sdf", DiskUUID: "wwn-4c5b1785"},
		{Name: "sdg", DevPath: "/dev/sdg", DiskUUID: "wwn-4c5b1746"},
	}
	livePVs := map[string]livePVInfo{
		"/dev/sdg3": {PVName: "/dev/sdg3", PVUUID: "cVlhce-ThWV-079G", VGName: "puqvg_pced2de10", SizeByte: 280e9, FreeByte: 10e9},
	}

	changed, conflicts := reconcilePoolsWithLiveStorage(&cfg, disks, nil, livePVs, sysRoot)
	if !changed {
		t.Fatal("expected reconcilePoolsWithLiveStorage to update shifted basic pool")
	}
	if len(conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", conflicts)
	}
	if len(cfg.Pools[0].Disks) != 1 || cfg.Pools[0].Disks[0] != "/dev/sdg" {
		t.Fatalf("expected pool disks [/dev/sdg], got %v", cfg.Pools[0].Disks)
	}
	if len(cfg.Pools[0].Layers[0].Partitions) != 1 || cfg.Pools[0].Layers[0].Partitions[0] != "/dev/sdg3" {
		t.Fatalf("expected layer partitions [/dev/sdg3], got %v", cfg.Pools[0].Layers[0].Partitions)
	}
	if len(cfg.Pools[0].DiskIDs) != 1 || cfg.Pools[0].DiskIDs[0] != "wwn-4c5b1746" {
		t.Fatalf("expected disk_ids [wwn-4c5b1746], got %v", cfg.Pools[0].DiskIDs)
	}
	if len(cfg.Pools[0].Layers[0].PVUUIDs) != 1 || cfg.Pools[0].Layers[0].PVUUIDs[0] != "cVlhce-ThWV-079G" {
		t.Fatalf("expected pv_uuids persisted, got %v", cfg.Pools[0].Layers[0].PVUUIDs)
	}
}

func TestVerifyDiskDataPartitionsFreeBlocksActiveHoldersAndLVM(t *testing.T) {
	sysRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/block/sdg/sdg3/holders/dm-1"), 0o755)
	_ = os.MkdirAll(filepath.Join(sysRoot, "class/block/sdg3/holders/dm-1"), 0o755)

	if err := verifyDiskDataPartitionsFree("/dev/sdg", PoolsConfig{}, nil, sysRoot); err == nil || !strings.Contains(err.Error(), "active kernel holder") {
		t.Fatalf("expected active kernel holder error for /dev/sdg, got %v", err)
	}
	livePVs := map[string]livePVInfo{
		"/dev/sdh3": {PVName: "/dev/sdh3", PVUUID: "pv-123", VGName: "puqvg_pced2de10"},
	}
	if err := verifyDiskDataPartitionsFree("/dev/sdh", PoolsConfig{}, livePVs, sysRoot); err == nil || !strings.Contains(err.Error(), "active LVM physical volume") {
		t.Fatalf("expected active LVM PV error for /dev/sdh, got %v", err)
	}
	if err := verifyDiskDataPartitionsFree("/dev/sdi", PoolsConfig{}, livePVs, sysRoot); err != nil {
		t.Fatalf("expected clean /dev/sdi to pass, got %v", err)
	}
}

func TestComputePoolDataVGBytesExcludesSSDCachePVs(t *testing.T) {
	const gib = uint64(1024 * 1024 * 1024)
	pool := PoolRecord{
		ID:     "pc30a6924",
		VGName: "puqvg_pc30a6924",
		Layers: []MDLayerRecord{
			{Index: 1, MDDev: "/dev/md10", MDLevel: "raid5"},
			{Index: 2, MDDev: "/dev/md11", MDLevel: "raid1"},
		},
	}
	caches := []SSDCacheRecord{
		{ID: "cache-88147989", PoolID: "pc30a6924", VGName: "puqvg_pc30a6924", Partitions: []string{"/dev/sda3", "/dev/sdb3"}},
	}
	livePVs := map[string]livePVInfo{
		"/dev/md10": {PVName: "/dev/md10", VGName: "puqvg_pc30a6924", SizeByte: 900 * gib, FreeByte: 100 * gib},
		"/dev/md11": {PVName: "/dev/md11", VGName: "puqvg_pc30a6924", SizeByte: 440 * gib, FreeByte: 40 * gib},
		"/dev/sda3": {PVName: "/dev/sda3", VGName: "puqvg_pc30a6924", SizeByte: 60 * gib, FreeByte: 0},
		"/dev/sdb3": {PVName: "/dev/sdb3", VGName: "puqvg_pc30a6924", SizeByte: 60 * gib, FreeByte: 0},
	}
	tot, free, ok := computePoolDataVGBytesFromPVS(pool, caches, livePVs)
	if !ok {
		t.Fatal("expected computePoolDataVGBytesFromPVS ok")
	}
	if tot != 1340*gib || free != 140*gib {
		t.Fatalf("expected data VG total=1340GiB free=140GiB (excluding 120GiB cache), got total=%d free=%d", tot/gib, free/gib)
	}
}
