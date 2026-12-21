// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"testing"
	"time"
)

func TestNormalizeStorageSettingsWave1(t *testing.T) {
	pools := []PoolRecord{{ID: "p1", Name: "Pool 1"}}
	grid := make([][]bool, 7)
	for i := range grid {
		grid[i] = make([]bool, 24)
	}
	grid[0][2] = true

	in := StorageSettings{
		ScrubSchedule: ScrubSchedule{
			Enabled:     true,
			Frequency:   "semiannual",
			UseTimeGrid: true,
			TimeGrid:    grid,
		},
		SpaceReclamationEnabled:  true,
		SpaceReclamationTimeGrid: grid,
		DefragSchedule: MaintenanceSchedule{
			Enabled:   true,
			Frequency: "quarterly",
		},
		BalanceSchedule: MaintenanceSchedule{
			Enabled:   true,
			Frequency: "weekly",
		},
		ResyncMode: "lower",
	}

	got := normalizeStorageSettings(in, pools)
	if got.ScrubSchedule.Frequency != "semiannual" {
		t.Fatalf("expected semiannual scrub frequency, got %q", got.ScrubSchedule.Frequency)
	}
	if got.SpeedLimitMinKB != 1000 || got.SpeedLimitMaxKB != 50000 {
		t.Fatalf("expected lower resync limits 1000/50000, got %d/%d", got.SpeedLimitMinKB, got.SpeedLimitMaxKB)
	}
	if got.FastRepairEnabled == nil || !*got.FastRepairEnabled {
		t.Fatalf("expected FastRepairEnabled default true")
	}
	if got.AutoRepairEnabled == nil || !*got.AutoRepairEnabled {
		t.Fatalf("expected AutoRepairEnabled default true")
	}
	if got.DefragSchedule.NextRun == "" || got.BalanceSchedule.NextRun == "" {
		t.Fatalf("expected NextRun populated for enabled defrag/balance schedules")
	}
	if len(got.SpaceReclamationTimeGrid) != 7 || !got.SpaceReclamationTimeGrid[0][2] {
		t.Fatalf("expected SpaceReclamationTimeGrid preserved")
	}

	custom := normalizeStorageSettings(StorageSettings{
		ResyncMode:      "custom",
		SpeedLimitMinKB: 50,
		SpeedLimitMaxKB: 20,
	}, pools)
	if custom.SpeedLimitMinKB != 100 || custom.SpeedLimitMaxKB != 100 {
		t.Fatalf("expected custom resync limits clamped to 100/100, got %d/%d", custom.SpeedLimitMinKB, custom.SpeedLimitMaxKB)
	}
}

func TestComputeNextScrubRunSemiannual(t *testing.T) {
	got := computeNextScrubRun("semiannual")
	expected := time.Now().UTC().AddDate(0, 6, 0).Format("2006-01-02")
	if got != expected {
		t.Fatalf("expected %q, got %q", expected, got)
	}
}

func TestIsPoolBusyWithDefragOrBalance(t *testing.T) {
	mgr := NewManager(nil)
	p := PoolRecord{ID: "p1", Name: "Pool 1"}

	if busy, _ := mgr.isPoolBusy(p); busy {
		t.Fatalf("expected idle pool not busy")
	}

	mgr.mu.Lock()
	mgr.defrags["v1"] = &ScrubStatus{VolumeID: "v1", State: "running", Note: "Analyze..."}
	mgr.mu.Unlock()

	if busy, reason := mgr.isPoolBusy(p); !busy || reason != "Defragmentation" {
		t.Fatalf("expected pool busy with Defragmentation, got busy=%v reason=%q", busy, reason)
	}

	mgr.mu.Lock()
	delete(mgr.defrags, "v1")
	mgr.balances["v1"] = &ScrubStatus{VolumeID: "v1", State: "running", Note: "Balancing..."}
	mgr.mu.Unlock()

	if busy, reason := mgr.isPoolBusy(p); !busy || reason != "Btrfs Balance" {
		t.Fatalf("expected pool busy with Btrfs Balance, got busy=%v reason=%q", busy, reason)
	}
}
