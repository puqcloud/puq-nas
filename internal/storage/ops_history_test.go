// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "testing"

func TestVolumeOpsHistoryPersistenceAndDuration(t *testing.T) {
	mgr := &Manager{
		volOpsHistory:       make(map[string]map[string]VolumeOperationRecord),
		volOpsHistoryLoaded: true,
	}

	mgr.recordVolumeOp("v1", "balance", "running", "2026-12-21T10:00:00Z", "", "Balancing Btrfs block groups", "", "")
	mgr.recordVolumeOp("v1", "balance", "completed", "", "2026-12-21T10:01:15Z", "Btrfs balance completed", "Filter: -dusage=50", "")

	snap := mgr.snapshotVolumeOpsHistory()
	rec, ok := snap["v1"]["balance"]
	if !ok {
		t.Fatalf("expected balance record for v1, got %+v", snap)
	}
	if rec.Status != "completed" || rec.DurationSec != 75 {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if rec.StartedAt != "2026-12-21T10:00:00Z" {
		t.Fatalf("expected preserved StartedAt, got %q", rec.StartedAt)
	}
}
