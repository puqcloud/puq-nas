// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestNormalizeStorageSettingsHotSpareDefaults(t *testing.T) {
	in := StorageSettings{}
	got := normalizeStorageSettings(in, nil)
	if !boolSetting(got.HotSpareAllowGlobal, false) {
		t.Fatal("expected HotSpareAllowGlobal default true")
	}
	if !boolSetting(got.HotSpareAutoReplacePools, false) {
		t.Fatal("expected HotSpareAutoReplacePools default true")
	}
	if !boolSetting(got.HotSpareAutoReplaceCaches, false) {
		t.Fatal("expected HotSpareAutoReplaceCaches default true")
	}
	if !boolSetting(got.HotSpareAutoReplaceDegraded, false) {
		t.Fatal("expected HotSpareAutoReplaceDegraded default true")
	}

	f := false
	in2 := StorageSettings{
		HotSpareAllowGlobal:         &f,
		HotSpareAutoReplacePools:    &f,
		HotSpareAutoReplaceCaches:   &f,
		HotSpareAutoReplaceDegraded: &f,
	}
	got2 := normalizeStorageSettings(in2, nil)
	if *got2.HotSpareAllowGlobal || *got2.HotSpareAutoReplacePools ||
		*got2.HotSpareAutoReplaceCaches || *got2.HotSpareAutoReplaceDegraded {
		t.Fatal("explicit false values must be preserved")
	}
}

func TestRequiredSpareBytes(t *testing.T) {
	byDev := map[string]system.DiskInfo{
		"/dev/sda": {DevPath: "/dev/sda", SizeBytes: 30 * 1024 * 1024 * 1024},
		"/dev/sdb": {DevPath: "/dev/sdb", SizeBytes: 20 * 1024 * 1024 * 1024},
	}
	p := PoolRecord{Disks: []string{"/dev/sda", "/dev/sdb"}}
	got := requiredSpareBytes(p, byDev)
	want := AvailableDataBytes(20 * 1024 * 1024 * 1024)
	if got != want {
		t.Fatalf("requiredSpareBytes = %d, want %d", got, want)
	}
}

func TestNormalizeHotSpareTargetsValidation(t *testing.T) {
	byDev := map[string]system.DiskInfo{
		"/dev/sda": {DevPath: "/dev/sda", SizeBytes: 30 * 1024 * 1024 * 1024, MediaType: "HDD"},
		"/dev/sde": {DevPath: "/dev/sde", SizeBytes: 20 * 1024 * 1024 * 1024, MediaType: "SSD"},
	}
	cfg := PoolsConfig{
		Pools: []PoolRecord{
			{ID: "p1", Name: "Pool 1", Disks: []string{"/dev/sda"}},
			{ID: "p2", Name: "Pool 2", Disks: []string{"/dev/sde"}},
		},
		Caches: []SSDCacheRecord{
			{
				ID:        "c1",
				PoolID:    "p1",
				VolumeID:  "v1",
				SizeBytes: 5 * 1024 * 1024 * 1024,
			},
			{
				ID:            "c2",
				PoolID:        "p1",
				VolumeID:      "v1",
				Mode:          "readwrite",
				RAIDType:      "raid5",
				ExpectedDisks: 3,
				SizeBytes:     15 * 1024 * 1024 * 1024,
			},
			{
				ID:            "c3",
				PoolID:        "p1",
				VolumeID:      "v1",
				Mode:          "readonly",
				RAIDType:      "raid0",
				ExpectedDisks: 2,
				SizeBytes:     10 * 1024 * 1024 * 1024,
			},
		},
	}
	hddSpare := system.DiskInfo{DevPath: "/dev/sdc", SizeBytes: 30 * 1024 * 1024 * 1024, MediaType: "HDD"}
	ssdSpare := system.DiskInfo{DevPath: "/dev/sdf", SizeBytes: 30 * 1024 * 1024 * 1024, MediaType: "SSD"}
	ssd20Spare := system.DiskInfo{DevPath: "/dev/sdh", SizeBytes: 20 * 1024 * 1024 * 1024, MediaType: "SSD"}
	ssd18Spare := system.DiskInfo{DevPath: "/dev/sdi", SizeBytes: 18 * 1024 * 1024 * 1024, MediaType: "SSD"}
	smallSpare := system.DiskInfo{DevPath: "/dev/sdg", SizeBytes: 14 * 1024 * 1024 * 1024, MediaType: "HDD"}

	pools, caches, err := normalizeHotSpareTargets(cfg, hddSpare.DevPath, hddSpare, []string{"p1", "p1"}, []string{}, byDev)
	if err != nil {
		t.Fatalf("valid pool target: %v", err)
	}
	if len(pools) != 1 || pools[0] != "p1" || len(caches) != 0 {
		t.Fatalf("unexpected targets: %v %v", pools, caches)
	}

	if _, _, err := normalizeHotSpareTargets(cfg, hddSpare.DevPath, hddSpare, []string{}, []string{"c1"}, byDev); err == nil || !strings.Contains(err.Error(), "SSD/NVMe") {
		t.Fatalf("expected SSD/NVMe rejection for HDD cache target, got %v", err)
	}

	if _, _, err := normalizeHotSpareTargets(cfg, ssdSpare.DevPath, ssdSpare, []string{"p1"}, nil, byDev); err == nil || !strings.Contains(err.Error(), "drive class mismatch") {
		t.Fatalf("expected pool class mismatch rejection, got %v", err)
	}
	if _, caches, err := normalizeHotSpareTargets(cfg, ssdSpare.DevPath, ssdSpare, []string{"p2"}, []string{"c1"}, byDev); err != nil || len(caches) != 1 {
		t.Fatalf("valid mixed targets: caches=%v err=%v", caches, err)
	}
	// 20 GiB SSD (8.0 GiB usable) fits 15 GiB 3-disk RAID-5 cache (7.56 GiB per-disk slice).
	if _, caches, err := normalizeHotSpareTargets(cfg, ssd20Spare.DevPath, ssd20Spare, nil, []string{"c2"}, byDev); err != nil || len(caches) != 1 {
		t.Fatalf("expected 20 GiB SSD spare to fit 15 GiB raid5 cache slice, got caches=%v err=%v", caches, err)
	}
	// 18 GiB SSD (5.97 GiB usable) is smaller than 7.56 GiB per-disk slice.
	if _, _, err := normalizeHotSpareTargets(cfg, ssd18Spare.DevPath, ssd18Spare, nil, []string{"c2"}, byDev); err == nil || !strings.Contains(err.Error(), "smaller") {
		t.Fatalf("expected 18 GiB SSD spare rejection for 15 GiB raid5 cache, got %v", err)
	}
	// Read-only RAID 0 cache has no fault tolerance and rejects Hot Spare binding.
	if _, _, err := normalizeHotSpareTargets(cfg, ssdSpare.DevPath, ssdSpare, nil, []string{"c3"}, byDev); err == nil || !strings.Contains(err.Error(), "no drive fault tolerance") {
		t.Fatalf("expected raid0 cache Hot Spare rejection, got %v", err)
	}

	if _, _, err := normalizeHotSpareTargets(cfg, smallSpare.DevPath, smallSpare, []string{"p1"}, nil, byDev); err == nil || !strings.Contains(err.Error(), "smaller") {
		t.Fatalf("expected smaller-spare rejection, got %v", err)
	}
	if _, _, err := normalizeHotSpareTargets(cfg, smallSpare.DevPath, smallSpare, nil, []string{"c1"}, byDev); err == nil || !strings.Contains(err.Error(), "SSD/NVMe") {
		t.Fatalf("expected SSD/NVMe class rejection before size check, got %v", err)
	}

	f := false
	cfg.Settings.HotSpareAllowGlobal = &f
	if _, _, err := normalizeHotSpareTargets(cfg, hddSpare.DevPath, hddSpare, nil, nil, byDev); err == nil || !strings.Contains(err.Error(), "global") {
		t.Fatalf("expected global rejection, got %v", err)
	}
}

func TestRankHotSpareCandidatesSmallestAdequateFirst(t *testing.T) {
	spares := []HotSpareRecord{
		{DiskDev: "/dev/sdb", PoolIDs: []string{"p1"}},
		{DiskDev: "/dev/sdc", PoolIDs: []string{"p1"}},
		{DiskDev: "/dev/sdd", PoolIDs: []string{"p1"}},
		{DiskDev: "/dev/sde", PoolIDs: []string{"p2"}},
	}
	meta := map[string]hotSpareDiskMeta{
		"/dev/sdb": {AvailableBytes: 100, MediaType: "HDD"},
		"/dev/sdc": {AvailableBytes: 200, MediaType: "HDD"},
		"/dev/sdd": {AvailableBytes: 400, MediaType: "HDD"},
		"/dev/sde": {AvailableBytes: 200, MediaType: "HDD"},
	}
	match := func(hs HotSpareRecord) bool { return len(hs.PoolIDs) > 0 && hs.PoolIDs[0] == "p1" }
	got := rankHotSpareCandidates(spares, meta, match, 150, "HDD")
	if len(got) != 2 || got[0].DiskDev != "/dev/sdc" || got[1].DiskDev != "/dev/sdd" {
		t.Fatalf("unexpected ranking: %+v", got)
	}
	flash := rankHotSpareCandidates(spares, meta, match, 150, "FLASH")
	if len(flash) != 0 {
		t.Fatalf("HDD spares must not be selected for SSD cache, got %+v", flash)
	}
	meta["/dev/sdd"] = hotSpareDiskMeta{AvailableBytes: 400, MediaType: "SSD"}
	gotHDD := rankHotSpareCandidates(spares, meta, match, 150, "HDD")
	if len(gotHDD) != 1 || gotHDD[0].DiskDev != "/dev/sdc" {
		t.Fatalf("HDD pool must not select SSD spare: %+v", gotHDD)
	}
	gotFlash := rankHotSpareCandidates(spares, meta, match, 150, "FLASH")
	if len(gotFlash) != 1 || gotFlash[0].DiskDev != "/dev/sdd" {
		t.Fatalf("FLASH target must select SSD spare: %+v", gotFlash)
	}
}

func TestRequireInitializedActiveDiskExBlocksCacheAndDeactivated(t *testing.T) {
	m := NewManager(nil)
	cfg := PoolsConfig{
		Pools:            []PoolRecord{{ID: "p1", Name: "Pool 1", Disks: []string{"/dev/sda"}}},
		HotSpares:        []HotSpareRecord{{DiskDev: "/dev/sdj", DiskID: "uuid-sdj"}},
		Caches:           []SSDCacheRecord{{ID: "c1", Disks: []string{"/dev/sde"}, DiskIDs: []string{"uuid-sde"}}},
		DeactivatedDisks: map[string]string{"uuid-sdk": "Manually deactivated"},
	}
	byDev := map[string]system.DiskInfo{
		"/dev/sdj": {Name: "sdj", DevPath: "/dev/sdj", DiskUUID: "uuid-sdj", SizeBytes: 30 * 1024 * 1024 * 1024, MediaType: "HDD"},
		"/dev/sde": {Name: "sde", DevPath: "/dev/sde", DiskUUID: "uuid-sde", SizeBytes: 30 * 1024 * 1024 * 1024, MediaType: "SSD"},
		"/dev/sdk": {Name: "sdk", DevPath: "/dev/sdk", DiskUUID: "uuid-sdk", SizeBytes: 30 * 1024 * 1024 * 1024, MediaType: "HDD"},
	}
	md0 := map[string]bool{"sdj": true, "sde": true, "sdk": true}
	if _, err := m.requireInitializedActiveDisk("/dev/sdj", cfg, md0, byDev); err == nil {
		t.Fatal("plain validation must reject a Hot Spare")
	}
	if _, err := m.requireInitializedActiveDiskEx("/dev/sdj", cfg, md0, byDev, true); err != nil {
		t.Fatalf("repair validation must allow using a Hot Spare: %v", err)
	}
	if _, err := m.requireInitializedActiveDiskEx("/dev/sde", cfg, md0, byDev, true); err == nil || !strings.Contains(err.Error(), "SSD cache") {
		t.Fatalf("expected active SSD cache disk to be blocked, got %v", err)
	}
	if _, err := m.requireInitializedActiveDiskEx("/dev/sdk", cfg, md0, byDev, true); err == nil || !strings.Contains(err.Error(), "deactivated") {
		t.Fatalf("expected UUID-deactivated disk to be blocked, got %v", err)
	}
}

func TestReconcileDeactivatedDisksUUIDMigration(t *testing.T) {
	cfg := PoolsConfig{
		Pools: []PoolRecord{{ID: "p1", Disks: []string{"/dev/sda"}}},
		DeactivatedDisks: map[string]string{
			"/dev/sda": "Old failure",
			"/dev/sdb": "Manually deactivated",
		},
	}
	disks := []system.DiskInfo{
		{Name: "sda", DevPath: "/dev/sda", DiskUUID: "uuid-a"},
		{Name: "sdb", DevPath: "/dev/sdb", DiskUUID: "uuid-b"},
	}
	if !reconcileDeactivatedDisks(&cfg, disks) {
		t.Fatal("expected DeactivatedDisks reconciliation")
	}
	if _, exists := cfg.DeactivatedDisks["/dev/sda"]; exists {
		t.Fatal("expected active pool disk /dev/sda to be cleared")
	}
	if cfg.DeactivatedDisks["uuid-b"] != "Manually deactivated" {
		t.Fatalf("expected /dev/sdb to migrate to uuid-b, got %+v", cfg.DeactivatedDisks)
	}
	if _, legacy := cfg.DeactivatedDisks["/dev/sdb"]; legacy {
		t.Fatal("expected legacy /dev/sdb key to be removed after migration")
	}
}

func TestReconcileHotSparesRemovesPoolMembersAndBootUSB(t *testing.T) {
	cfg := PoolsConfig{
		Pools:  []PoolRecord{{ID: "p1", Name: "Pool 1", Disks: []string{"/dev/sdb", "/dev/sdg"}}},
		Caches: []SSDCacheRecord{{ID: "c1", Disks: []string{"/dev/sde"}}},
		HotSpares: []HotSpareRecord{
			{DiskDev: "/dev/sdb"},
			{DiskDev: "/dev/sdg"},
			{DiskDev: "/dev/sde"},
			{DiskDev: "/dev/sdl"},
			{DiskDev: "/dev/sdj"},
		},
	}
	disks := []system.DiskInfo{
		{DevPath: "/dev/sdl", IsBootUSB: true},
		{DevPath: "/dev/sdj", MediaType: "SSD"},
	}
	if !reconcileHotSpares(&cfg, disks) {
		t.Fatal("expected stale hot spare records to be removed")
	}
	if len(cfg.HotSpares) != 1 || cfg.HotSpares[0].DiskDev != "/dev/sdj" {
		t.Fatalf("unexpected remaining spares: %+v", cfg.HotSpares)
	}
}

func TestResolveHotSpareRecordsByDiskID(t *testing.T) {
	cfg := PoolsConfig{HotSpares: []HotSpareRecord{
		{DiskDev: "/dev/sda", DiskID: "uuid-a"},
		{DiskDev: "/dev/sdb", DiskID: "uuid-b"},
		{DiskDev: "/dev/sdc"},
	}}
	disks := []system.DiskInfo{
		{Name: "sdz", DevPath: "/dev/sdz", DiskUUID: "uuid-a", MediaType: "HDD"},
		{Name: "sdq", DevPath: "/dev/sdq", DiskUUID: "uuid-c", MediaType: "HDD"},
	}
	if !resolveHotSpareRecords(&cfg, disks) {
		t.Fatal("expected legacy path to be resolved and IDs to follow devices")
	}
	if cfg.HotSpares[0].DiskDev != "/dev/sdz" {
		t.Fatalf("uuid-a should resolve to /dev/sdz, got %s", cfg.HotSpares[0].DiskDev)
	}
	if cfg.HotSpares[1].DiskDev != "/dev/sdb" {
		t.Fatalf("unresolved uuid-b should retain its last path, got %s", cfg.HotSpares[1].DiskDev)
	}
	if cfg.HotSpares[2].DiskDev != "/dev/sdc" {
		t.Fatalf("unknown legacy path should stay unchanged, got %s", cfg.HotSpares[2].DiskDev)
	}
}


func TestPruneResolvedDeactivatedDisksAndRebuildingDrives(t *testing.T) {
	pool := PoolRecord{
		ID:       "pf0da1ce5",
		Name:     "Storage Pool 1",
		RAIDType: "puq-hr2",
		Disks:    []string{"/dev/sda", "/dev/sdc", "/dev/sdf", "/dev/sdg", "/dev/sdi", "/dev/sdj", "/dev/sdn"},
		Layers: []MDLayerRecord{
			{Index: 0, MDDev: "/dev/md10", MDLevel: "raid6", SliceBytes: 10 << 30},
		},
	}
	disks := []system.DiskInfo{
		{Name: "sda", DevPath: "/dev/sda", DiskUUID: "uuid-sda"},
		{Name: "sdc", DevPath: "/dev/sdc", DiskUUID: "uuid-sdc"},
		{Name: "sdf", DevPath: "/dev/sdf", DiskUUID: "uuid-sdf"},
		{Name: "sdg", DevPath: "/dev/sdg", DiskUUID: "uuid-sdg"},
		{Name: "sdi", DevPath: "/dev/sdi", DiskUUID: "uuid-sdi"},
		{Name: "sdj", DevPath: "/dev/sdj", DiskUUID: "uuid-sdj"},
		{Name: "sdn", DevPath: "/dev/sdn", DiskUUID: "uuid-sdn"},
		// Physically present failed/replaced drive still in bay must remain Deactivated.
		{Name: "sdk", DevPath: "/dev/sdk", DiskUUID: "uuid-sdk-present"},
	}

	// Case 1: Unassigned missing slot -> keeps up to 1 absent disconnected key.
	cfgUnassigned := PoolsConfig{
		Pools: []PoolRecord{pool},
		DeactivatedDisks: map[string]string{
			"19de3e81-676a-45c6-8352-ca75e2724005": "Disconnected from Storage Pool 1",
			"4a84c234-5d83-4983-adc6-56c69190007b": "Disconnected from Storage Pool 1",
		},
	}
	unassignedArrays := []system.MDArrayInfo{
		{
			Name:       "md10",
			State:      "active",
			RAIDLevel:  "raid6",
			SyncStatus: "UUUUUU_",
			Members:    []string{"sda3[0]", "sdc3[1]", "sdf3[2]", "sdg3[3]", "sdi3[4]", "sdj3[5]"},
		},
	}
	if !pruneResolvedDeactivatedDisks(&cfgUnassigned, disks, unassignedArrays) {
		t.Fatal("expected excess absent keys to be pruned when only 1 slot is unassigned")
	}
	if len(cfgUnassigned.DeactivatedDisks) != 1 {
		t.Fatalf("expected 1 remaining absent key for 1 unassigned slot, got %+v", cfgUnassigned.DeactivatedDisks)
	}

	// Case 2: Replacement spare is actively rebuilding -> unassignedMissing == 0 -> all absent keys pruned,
	// rebuildingDrives reports /dev/sdn, and computePoolDisconnectedDisks returns nil.
	rebuildingArrays := []system.MDArrayInfo{
		{
			Name:       "md10",
			State:      "active",
			RAIDLevel:  "raid6",
			SyncStatus: "UUUUUU_",
			Members:    []string{"sda3[0]", "sdc3[1]", "sdf3[2]", "sdg3[3]", "sdi3[4]", "sdj3[5]", "sdn3[7](S)"},
		},
	}
	cfgRebuilding := PoolsConfig{
		Pools: []PoolRecord{pool},
		DeactivatedDisks: map[string]string{
			"19de3e81-676a-45c6-8352-ca75e2724005": "Disconnected from Storage Pool 1",
			"uuid-sdk-present":                     "Replaced in Storage Pool 1",
		},
	}
	if !pruneResolvedDeactivatedDisks(&cfgRebuilding, disks, rebuildingArrays) {
		t.Fatal("expected absent disconnected key to be pruned once replacement spare is rebuilding")
	}
	if _, hasGhost := cfgRebuilding.DeactivatedDisks["19de3e81-676a-45c6-8352-ca75e2724005"]; hasGhost {
		t.Fatal("ghost absent key must be removed during active rebuild")
	}
	if _, hasPresent := cfgRebuilding.DeactivatedDisks["uuid-sdk-present"]; !hasPresent {
		t.Fatal("physically present replaced disk must stay Deactivated in HDD/SSD")
	}

	byDev := map[string]system.DiskInfo{}
	byUUID := map[string]system.DiskInfo{}
	for _, d := range disks {
		byDev[d.DevPath] = d
		byUUID[d.DiskUUID] = d
	}
	hSt, _, insuff, unassigned, _, rebDrives, _, _, _ := evaluatePoolHealthViewFull(pool, rebuildingArrays, byDev, nil, cfgRebuilding.DeactivatedDisks)
	if hSt != "degraded" || insuff != 1 || unassigned != 0 {
		t.Fatalf("unexpected health during rebuild: status=%s insuff=%d unassigned=%d", hSt, insuff, unassigned)
	}
	if len(rebDrives) != 1 || rebDrives[0] != "/dev/sdn" {
		t.Fatalf("expected rebuilding drive /dev/sdn, got %+v", rebDrives)
	}
	if disc := computePoolDisconnectedDisks(pool, unassigned, cfgRebuilding.DeactivatedDisks, byUUID); len(disc) != 0 {
		t.Fatalf("expected zero disconnected disks while rebuilding slot is assigned, got %+v", disc)
	}

	// Case 3: Healthy pool + SSD Cache resolved -> purges all 3 ghost UUIDs and cache ghost UUID.
	healthyArrays := []system.MDArrayInfo{
		{
			Name:       "md10",
			State:      "active",
			RAIDLevel:  "raid6",
			SyncStatus: "UUUUUUU",
			Members:    []string{"sda3[0]", "sdc3[1]", "sdf3[2]", "sdg3[3]", "sdi3[4]", "sdj3[5]", "sdn3[6]"},
		},
	}
	cfgHealthy := PoolsConfig{
		Pools: []PoolRecord{pool},
		Caches: []SSDCacheRecord{
			{ID: "cache-1", RAIDType: "raid5", ExpectedDisks: 3, Disks: []string{"/dev/sde", "/dev/sdh", "/dev/sdm"}},
		},
		DeactivatedDisks: map[string]string{
			"19de3e81-676a-45c6-8352-ca75e2724005": "Disconnected from Storage Pool 1",
			"4a84c234-5d83-4983-adc6-56c69190007b": "Disconnected from Storage Pool 1",
			"943e7fe4-4e3a-4d40-be74-dc7ddcd205c0": "Disconnected from Storage Pool 1",
			"cache-ghost-uuid":                     "Disconnected from SSD Cache (cache-1)",
			"uuid-sdk-present":                     "Failed in Storage Pool 1 (md10)",
		},
	}
	if !pruneResolvedDeactivatedDisks(&cfgHealthy, disks, healthyArrays) {
		t.Fatal("expected ghost pool and cache keys to be pruned when healthy")
	}
	if len(cfgHealthy.DeactivatedDisks) != 1 {
		t.Fatalf("expected only physically present drive to remain in DeactivatedDisks, got %+v", cfgHealthy.DeactivatedDisks)
	}
	_, _, _, _, _, rebHealthy, _, _, _ := evaluatePoolHealthViewFull(pool, healthyArrays, byDev, nil, cfgHealthy.DeactivatedDisks)
	if len(rebHealthy) != 0 {
		t.Fatalf("expected no rebuilding drives on healthy pool, got %+v", rebHealthy)
	}
}


func TestRepairableDiskDataBytesFitsExpanded50GiBSlices(t *testing.T) {
	avail := repairableDiskDataBytes(system.DiskInfo{SizeBytes: 50 << 30})
	// Mirrors live 50 GiB PUQ-HR2 layout: md10 (8160 MiB) + md11 (10240 MiB) + md12 (10240 MiB) + md13 (10264 MiB).
	needed := uint64(8160+10240+10240+10264) * 1024 * 1024
	if avail < needed {
		t.Fatalf("repairableDiskDataBytes(50GiB) = %d MiB, want >= %d MiB", avail/(1024*1024), needed/(1024*1024))
	}
}
