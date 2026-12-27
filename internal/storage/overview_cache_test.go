// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestNormalizeOverviewSlicesNonNil(t *testing.T) {
	var ov StorageOverview
	normalizeOverviewSlices(&ov)
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatalf("marshal overview: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}
	for _, field := range []string{
		"pools", "volumes", "disks", "arrays", "foreign_volumes",
		"external_drives", "unsynced_system_disks", "hot_spares",
		"hot_spare_views", "ssd_caches", "location_warnings",
	} {
		val, exists := decoded[field]
		if !exists {
			t.Fatalf("missing field %q in JSON", field)
		}
		if val == nil {
			t.Fatalf("field %q marshaled as null instead of []", field)
		}
	}
}

func TestBeginLVMOpConflict(t *testing.T) {
	m := NewManager(nil)
	release, err := m.beginLVMOp("vg_test", "Force Removing SSD Cache")
	if err != nil {
		t.Fatalf("first beginLVMOp failed: %v", err)
	}
	defer release()

	if _, err := m.beginLVMOp("vg_test", "Expanding Volume"); !errors.Is(err, ErrLVMOperationConflict) {
		t.Fatalf("expected ErrLVMOperationConflict, got %v", err)
	}
	if locked, op := m.lvmLockState(); !locked || op != "Force Removing SSD Cache" {
		t.Fatalf("unexpected lvmLockState: locked=%v op=%q", locked, op)
	}
	release()
	if locked, _ := m.lvmLockState(); locked {
		t.Fatal("expected lvmLockState to clear after release")
	}
}

func TestOverviewCachedColdStartAndStaleFallback(t *testing.T) {
	m := NewManager(nil)
	var gate atomic.Bool
	gate.Store(true)
	var calls atomic.Int32

	m.collectOverviewHook = func() (StorageOverview, error) {
		calls.Add(1)
		if gate.Load() {
			time.Sleep(1800 * time.Millisecond)
		}
		return StorageOverview{
			State:        "healthy",
			HealthStatus: "healthy",
			Pools:        []PoolView{{PoolRecord: PoolRecord{ID: "p1", Name: "Pool 1"}}},
		}, nil
	}

	// Cold start when collector is slow should return initializing partial snapshot within ~1.6s.
	start := time.Now()
	cold, err := m.OverviewCached(context.Background())
	if err != nil {
		t.Fatalf("cold OverviewCached failed: %v", err)
	}
	if !cold.Initializing {
		t.Fatalf("expected Initializing=true on slow cold start, got %+v", cold)
	}
	if time.Since(start) > 1900*time.Millisecond {
		t.Fatalf("cold start took too long: %s", time.Since(start))
	}

	// Let collector finish, then warm cache.
	gate.Store(false)
	time.Sleep(250 * time.Millisecond)
	m.InvalidateOverviewCache()
	warm, err := m.OverviewCached(context.Background())
	if err != nil {
		t.Fatalf("warm OverviewCached failed: %v", err)
	}
	if warm.Initializing || warm.Stale || len(warm.Pools) != 1 {
		t.Fatalf("expected warm snapshot with 1 pool, got %+v", warm)
	}

	// Subsequent slow refresh should return stale/degraded cached snapshot with live LVM lock overlay.
	gate.Store(true)
	m.InvalidateOverviewCache()
	release, err := m.beginLVMOp("vg_1", "Removing SSD Cache")
	if err != nil {
		t.Fatalf("beginLVMOp: %v", err)
	}
	defer release()

	stale, err := m.OverviewCached(context.Background())
	if err != nil {
		t.Fatalf("stale OverviewCached failed: %v", err)
	}
	if !stale.Stale || !stale.Degraded || len(stale.Pools) != 1 {
		t.Fatalf("expected stale degraded fallback with 1 pool, got %+v", stale)
	}
	if !stale.LVMLocked || stale.LVMOperation != "Removing SSD Cache" {
		t.Fatalf("expected LVMLocked overlay, got locked=%v op=%q", stale.LVMLocked, stale.LVMOperation)
	}
}

func TestOverlayBusyCacheDoesNotDegradePoolAndReleaseInvalidates(t *testing.T) {
	m := NewManager(nil)
	ov := StorageOverview{
		State:        "healthy",
		HealthStatus: "healthy",
		Pools: []PoolView{
			{
				PoolRecord: PoolRecord{
					ID:       "p1",
					Name:     "HDD HR1",
					RAIDType: "puq-hr1",
					Disks:    []string{"/dev/sda", "/dev/sdc", "/dev/sdd"},
					Layers:   []MDLayerRecord{{Index: 1, MDDev: "/dev/md10", MDLevel: "raid5", SliceBytes: 400 << 30}},
				},
			},
		},
		Arrays: []system.MDArrayInfo{
			{Name: "md10", SyncStatus: "[3/3] [UUU]"},
		},
		SSDCaches: []SSDCacheStatus{
			{
				SSDCacheRecord: SSDCacheRecord{ID: "c1", PoolID: "p1", ExpectedDisks: 2, Disks: []string{"/dev/sde", "/dev/sdb"}},
				Status:         "Busy",
				MissingSlots:   0,
				Message:        "LVM busy (Creating SSD Cache)",
			},
		},
	}

	m.overlayAlwaysFreshState(&ov)
	if ov.Pools[0].HealthStatus != "healthy" || ov.Pools[0].UnassignedMissingDrives != 0 {
		t.Fatalf("Busy cache with 0 missing slots degraded pool: %+v", ov.Pools[0])
	}
	if ov.HealthStatus != "healthy" {
		t.Fatalf("expected overall storage health healthy, got %q (%s)", ov.HealthStatus, ov.HealthSummary)
	}

	// Verify releaseLVM invalidates ovCachedAt.
	m.ovCacheMu.Lock()
	m.ovCachedAt = time.Now()
	m.ovCacheMu.Unlock()
	release, err := m.beginLVMOp("vg_test", "Creating SSD Cache")
	if err != nil {
		t.Fatalf("beginLVMOp: %v", err)
	}
	release()
	m.ovCacheMu.Lock()
	cachedAt := m.ovCachedAt
	m.ovCacheMu.Unlock()
	if !cachedAt.IsZero() {
		t.Fatalf("expected releaseLVM to invalidate ovCachedAt, got %v", cachedAt)
	}
}

func TestNormalizeOverviewSlicesNeverEmitsNullNestedArrays(t *testing.T) {
	ov := StorageOverview{
		SSDCaches: []SSDCacheStatus{
			{
				SSDCacheRecord: SSDCacheRecord{
					ID:            "cache-35771f3f",
					ExpectedDisks: 2,
					Disks:         nil,
					DiskIDs:       nil,
					Partitions:    nil,
				},
				State:        "degraded",
				Status:       "Inactive",
				MissingSlots: 2,
			},
		},
		Pools: []PoolView{
			{
				PoolRecord: PoolRecord{
					ID:     "p1",
					Disks:  nil,
					Layers: []MDLayerRecord{{Index: 1, Partitions: nil}},
				},
			},
		},
	}
	normalizeOverviewSlices(&ov)
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatalf("marshal overview: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}
	caches := decoded["ssd_caches"].([]any)
	c0 := caches[0].(map[string]any)
	for _, k := range []string{"disks", "disk_ids", "partitions"} {
		if _, ok := c0[k].([]any); !ok {
			t.Fatalf("expected ssd_caches[0].%s to be JSON array [], got %#v", k, c0[k])
		}
	}
}
