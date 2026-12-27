// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "testing"

func TestNormalizeSSDCacheMode(t *testing.T) {
	cases := map[string]string{
		"readonly":     "readonly",
		"read-only":    "readonly",
		"ro":           "readonly",
		"writethrough": "readonly",
		"readwrite":    "readwrite",
		"rw":           "readwrite",
		"":             "",
		"unknown":      "",
	}
	for in, want := range cases {
		if got := normalizeSSDCacheMode(in); got != want {
			t.Fatalf("normalizeSSDCacheMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCacheUsesDisk(t *testing.T) {
	cfg := PoolsConfig{Caches: []SSDCacheRecord{{
		Disks:   []string{"/dev/sde"},
		DiskIDs: []string{"uuid-sde"},
	}}}
	if !cacheUsesDisk(cfg, "/dev/sde") {
		t.Fatal("expected /dev/sde to be used by cache")
	}
	if cacheUsesDisk(cfg, "/dev/sdf") {
		t.Fatal("expected /dev/sdf not to be used by cache")
	}
	if cacheForDisk(cfg, "/dev/sdz", "uuid-sde") == nil {
		t.Fatal("expected cacheForDisk to match by DiskID across device letter shift")
	}
}

func TestParseLiveCacheLVDevicesMultiSegment(t *testing.T) {
	raw := `
  [cachevol_c1_cvol_rimage_0]|/dev/sdd3(0)
  [cachevol_c1_cvol_rimage_0]|/dev/sde3(0)
  [cachevol_c1_cvol]|cachevol_c1_cvol_rimage_0(0),cachevol_c1_cvol_rimage_1(0)
`
	m := parseLiveCacheLVDevices(raw)
	got := m["cachevol_c1_cvol_rimage_0"]
	if len(got) != 2 || got[0] != "/dev/sdd3(0)" || got[1] != "/dev/sde3(0)" {
		t.Fatalf("expected multi-segment devices appended, got %+v", got)
	}
}

func TestParseCacheVolHealthAndFinalizeStatus(t *testing.T) {
	raw := `
  lv_v1|Cwi-a-C---|
  [cachevol_c1_cvol]|Cwi-a-r-p-|partial
`
	deg, msg := parseCacheVolHealth(raw, "cachevol_c1")
	if !deg || msg == "" {
		t.Fatalf("expected partial cachevol to be flagged degraded, got deg=%v msg=%q", deg, msg)
	}

	healthyRaw := `
  [cachevol_c1_cvol]|Cwi-a-r---|healthy
`
	if deg2, _ := parseCacheVolHealth(healthyRaw, "cachevol_c1"); deg2 {
		t.Fatal("expected healthy cachevol not to be degraded")
	}

	m := NewManager(nil)
	st := m.finalizeCacheStatus(&SSDCacheStatus{
		SSDCacheRecord: SSDCacheRecord{ID: "c1", ExpectedDisks: 3},
		Status:         "Healthy",
		MissingSlots:   1,
	})
	if st.Status != "Degraded" || st.State != StateDegraded {
		t.Fatalf("expected MissingSlots>0 to force Degraded, got status=%q state=%q", st.Status, st.State)
	}
}

func TestReconcileCacheDevicesClearsOnTotalLoss(t *testing.T) {
	m := NewManager(nil)
	cfg := PoolsConfig{
		Caches: []SSDCacheRecord{{
			ID:            "cache-1",
			VGName:        "nonexistent_vg",
			CacheVolName:  "cachevol_cache-1",
			RAIDType:      "raid5",
			Disks:         []string{"/dev/sde", "/dev/sdf", "/dev/sdk"},
			Partitions:    []string{"/dev/sde3", "/dev/sdf3", "/dev/sdk3"},
			ExpectedDisks: 3,
		}},
	}
	if !m.reconcileCacheDevices(&cfg, nil) {
		t.Fatal("expected reconcileCacheDevices to clear missing cache disks on total loss")
	}
	if len(cfg.Caches[0].Disks) != 0 || cfg.Caches[0].ExpectedDisks != 3 {
		t.Fatalf("unexpected cache state after total loss: %+v", cfg.Caches[0])
	}
}

func TestRemoveCacheRecordAndHotSpareTargets(t *testing.T) {
	cfg := PoolsConfig{
		Caches: []SSDCacheRecord{{ID: "c1"}, {ID: "c2"}},
		HotSpares: []HotSpareRecord{
			{DiskDev: "/dev/sde", CacheIDs: []string{"c1"}},
			{DiskDev: "/dev/sdf", PoolIDs: []string{"p1"}, CacheIDs: []string{"c1"}},
			{DiskDev: "/dev/sdg"},
		},
	}
	if !removeCacheRecordAndHotSpareTargets(&cfg, "c1") {
		t.Fatal("expected c1 removal")
	}
	if len(cfg.Caches) != 1 || cfg.Caches[0].ID != "c2" {
		t.Fatalf("unexpected caches: %+v", cfg.Caches)
	}
	if len(cfg.HotSpares) != 2 {
		t.Fatalf("expected dedicated c1 hot spare removed and shared/global kept, got %+v", cfg.HotSpares)
	}
	if len(cfg.HotSpares[0].CacheIDs) != 0 || len(cfg.HotSpares[0].PoolIDs) != 1 {
		t.Fatalf("unexpected shared hot spare targets: %+v", cfg.HotSpares[0])
	}
}

func TestSelectAuthoritativeCachePartitions(t *testing.T) {
	live := []string{"/dev/sdb3", "/dev/sdh3", "/dev/sdl3"}
	exact := []string{"/dev/sdb3", "/dev/sdh3", "/dev/sdl3", "/dev/sdn3"}
	got := selectAuthoritativeCachePartitions(live, exact, nil, 1)
	if !sameStringSet(got, live) {
		t.Fatalf("expected live LVM partitions %v without retired /dev/sdn3, got %v", live, got)
	}
	gotOffline := selectAuthoritativeCachePartitions(nil, exact, []string{"/dev/sdo3"}, 1)
	if len(gotOffline) != 5 {
		t.Fatalf("expected offline fallback to merge exact+legacy, got %v", gotOffline)
	}
}

func TestResolveLiveCachePartitionsFromLVSDeterministic(t *testing.T) {
	lvsOut := `
  [cachevol_cache-86d4e206_cvol]|cachevol_cache-86d4e206_cvol_rimage_0(0),cachevol_cache-86d4e206_cvol_rimage_1(0),cachevol_cache-86d4e206_cvol_rimage_2(0)
  [cachevol_cache-86d4e206_cvol_rimage_0]|/dev/sdb3(1)
  [cachevol_cache-86d4e206_cvol_rimage_1]|/dev/sdh3(1)
  [cachevol_cache-86d4e206_cvol_rimage_2]|/dev/sdm3(1)
  [cachevol_cache-86d4e206_cvol_rmeta_0]|/dev/sdb3(0)
  [cachevol_cache-86d4e206_cvol_rmeta_1]|/dev/sdh3(0)
  [cachevol_cache-86d4e206_cvol_rmeta_2]|/dev/sdm3(0)
`
	want := []string{"/dev/sdb3", "/dev/sdh3", "/dev/sdm3"}
	for i := 0; i < 30; i++ {
		got := resolveLiveCachePartitionsFromLVS(lvsOut, "cachevol_cache-86d4e206")
		if !sameStringSet(got, want) {
			t.Fatalf("iteration %d: got %v, want %v", i, got, want)
		}
	}
}

func TestCachePerDiskMiB(t *testing.T) {
	// 5 GiB = 5120 MiB
	if got := cachePerDiskMiB(5120, "readonly", "raid0", 4); got != 1280+64 {
		t.Fatalf("readonly raid0 4 disks: expected %d, got %d", 1280+64, got)
	}
	if got := cachePerDiskMiB(5120, "readwrite", "raid1", 2); got != 5120+64 {
		t.Fatalf("readwrite raid1 2 disks: expected %d, got %d", 5120+64, got)
	}
	// 5120 / 3 = 1706.67 -> ceil = 1707 -> align 4 MiB = 1708 + 64 = 1772
	if got := cachePerDiskMiB(5120, "readwrite", "raid5", 4); got != 1772 {
		t.Fatalf("readwrite raid5 4 disks: expected 1772, got %d", got)
	}
	if got := cachePerDiskMiB(5120, "readwrite", "raid6", 4); got != 2560+64 {
		t.Fatalf("readwrite raid6 4 disks: expected %d, got %d", 2560+64, got)
	}
	if got := cachePerDiskMiB(5120, "readwrite", "raid10", 4); got != 2560+64 {
		t.Fatalf("readwrite raid10 4 disks: expected %d, got %d", 2560+64, got)
	}
}

func TestRequiredCacheSpareBytesAndSupport(t *testing.T) {
	// 15 GiB readwrite raid5 across 3x 20 GiB SSDs -> 7744 MiB per disk (<= 8160 MiB usable).
	rec15R5 := SSDCacheRecord{
		ID:            "cache-18302b16",
		Mode:          "readwrite",
		RAIDType:      "raid5",
		Disks:         []string{"/dev/sdb", "/dev/sdh", "/dev/sde"},
		ExpectedDisks: 3,
		SizeBytes:     15 * 1024 * 1024 * 1024,
	}
	if !cacheSupportsHotSpare(rec15R5) {
		t.Fatal("expected readwrite raid5 cache to support Hot Spare")
	}
	want15R5 := uint64(7744) * 1024 * 1024
	if got := requiredCacheSpareBytes(rec15R5); got != want15R5 {
		t.Fatalf("requiredCacheSpareBytes(15GiB raid5 3-disk) = %d, want %d", got, want15R5)
	}
	if avail20G := AvailableDataBytes(20 * 1024 * 1024 * 1024); want15R5 > avail20G {
		t.Fatalf("expected 15 GiB raid5 slice %d <= 20 GiB SSD usable %d", want15R5, avail20G)
	}

	// RAID 1, 6, 10 also support Hot Spare; readonly/raid0 do not.
	for _, tc := range []struct {
		mode string
		rt   string
		n    int
		size uint64
		want bool
	}{
		{"readwrite", "raid1", 2, 5 * 1024 * 1024 * 1024, true},
		{"readwrite", "raid6", 4, 10 * 1024 * 1024 * 1024, true},
		{"readwrite", "raid10", 4, 10 * 1024 * 1024 * 1024, true},
		{"readonly", "raid0", 2, 10 * 1024 * 1024 * 1024, false},
		{"readwrite", "raid0", 2, 10 * 1024 * 1024 * 1024, false},
	} {
		rec := SSDCacheRecord{Mode: tc.mode, RAIDType: tc.rt, ExpectedDisks: tc.n, SizeBytes: tc.size}
		if got := cacheSupportsHotSpare(rec); got != tc.want {
			t.Fatalf("cacheSupportsHotSpare(%s/%s) = %v, want %v", tc.mode, tc.rt, got, tc.want)
		}
	}
}

func TestCacheDirtyHealthyLockedAndResyncing(t *testing.T) {
	m := NewManager(nil)

	// Dirty > 0 must remain Healthy (never "Saving cached data")
	stDirty := m.finalizeCacheStatus(&SSDCacheStatus{
		SSDCacheRecord: SSDCacheRecord{ID: "c1", ExpectedDisks: 3},
		Status:         "Healthy",
		Dirty:          512 * 1024 * 1024,
	})
	if stDirty.Status != "Healthy" || stDirty.State != StateHealthy {
		t.Fatalf("expected Dirty>0 to stay Healthy, got status=%q state=%q", stDirty.Status, stDirty.State)
	}

	// Resyncing cachevol with MissingSlots == 0 must map to StateSyncing
	stSync := m.finalizeCacheStatus(&SSDCacheStatus{
		SSDCacheRecord: SSDCacheRecord{ID: "c1", ExpectedDisks: 3},
		Status:         "Resyncing",
		MissingSlots:   0,
	})
	if stSync.Status != "Resyncing" || stSync.State != StateSyncing {
		t.Fatalf("expected Resyncing with 0 missing slots to map to StateSyncing, got status=%q state=%q", stSync.Status, stSync.State)
	}

	stBusy := m.finalizeCacheStatus(&SSDCacheStatus{
		SSDCacheRecord: SSDCacheRecord{ID: "c1", ExpectedDisks: 2},
		Status:         "Busy",
		MissingSlots:   0,
		Message:        "LVM busy (Creating SSD Cache)",
	})
	if stBusy.State == StateDegraded || stBusy.State != StateSynchronizing {
		t.Fatalf("expected Busy with 0 missing slots to map to StateSynchronizing (not degraded), got state=%q", stBusy.State)
	}
}

func TestComputeSSDCacheChunkSizeKiB(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	cases := []struct {
		sizeBytes uint64
		wantKiB   uint64
	}{
		{1 * gib, 64},
		{57 * gib, 64},
		{60 * gib, 128},
		{138 * gib, 256},
		{500 * gib, 1024},
		{1000 * gib, 2048},
	}
	for _, tc := range cases {
		got, err := computeSSDCacheChunkSizeKiB(tc.sizeBytes)
		if err != nil {
			t.Fatalf("computeSSDCacheChunkSizeKiB(%d GiB) error: %v", tc.sizeBytes/gib, err)
		}
		if got != tc.wantKiB {
			t.Fatalf("computeSSDCacheChunkSizeKiB(%d GiB) = %d KiB, want %d KiB", tc.sizeBytes/gib, got, tc.wantKiB)
		}
		chunks := (tc.sizeBytes + got*1024 - 1) / (got * 1024)
		if chunks > 950_000 {
			t.Fatalf("chunks %d > 950000 for %d GiB", chunks, tc.sizeBytes/gib)
		}
	}
	if _, err := computeSSDCacheChunkSizeKiB(0); err == nil {
		t.Fatal("expected error for 0 cache size")
	}
}

func TestReconcileCacheDevicesClearsDiskIDsOnTotalLossAndSkipsDuringActiveOp(t *testing.T) {
	m := NewManager(nil)
	cfg := PoolsConfig{
		Caches: []SSDCacheRecord{
			{
				ID:            "cache-35771f3f",
				VGName:        "puqvg_pc30a6924",
				CacheVolName:  "cachevol_cache-35771f3f",
				Disks:         []string{"/dev/sda"},
				DiskIDs:       []string{"uuid-sda"},
				Partitions:    []string{"/dev/sda3"},
				ExpectedDisks: 2,
			},
		},
	}

	release, err := m.beginLVMOp("puqvg_pc30a6924", "Removing SSD Cache")
	if err != nil {
		t.Fatalf("beginLVMOp: %v", err)
	}
	if !m.isCacheMutationActive() {
		t.Fatal("expected isCacheMutationActive true while LVM lock is active")
	}
	release()
	if m.isCacheMutationActive() {
		t.Fatal("expected isCacheMutationActive false after LVM lock released")
	}

	if !m.reconcileCacheDevices(&cfg, nil) {
		t.Fatal("expected reconcileCacheDevices to clear missing cache state")
	}
	if cfg.Caches[0].Disks == nil || len(cfg.Caches[0].Disks) != 0 ||
		cfg.Caches[0].Partitions == nil || len(cfg.Caches[0].Partitions) != 0 ||
		cfg.Caches[0].DiskIDs == nil || len(cfg.Caches[0].DiskIDs) != 0 {
		t.Fatalf("expected non-nil empty Disks/Partitions/DiskIDs, got %+v", cfg.Caches[0])
	}
	// Simulate json.Unmarshal where omitempty DiskIDs comes back as nil; second pass must be idempotent.
	cfg.Caches[0].DiskIDs = nil
	if m.reconcileCacheDevices(&cfg, nil) {
		t.Fatal("expected second reconcileCacheDevices pass to be idempotent")
	}
}
