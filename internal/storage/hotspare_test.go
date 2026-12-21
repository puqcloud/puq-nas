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
