// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "testing"

func TestJobDisplayState(t *testing.T) {
	tests := []struct {
		operation string
		want      string
	}{
		{"repair", StateRepairing},
		{"recovery", StateRepairing},
		{"replace", StateReplacing},
		{"add_drive", StateExpanding},
		{"change_raid", StateExpanding},
		{"expand_volume", StateExpanding},
		{"reshape", StateReshaping},
		{"resync", StateResyncing},
		{"check", StateScrubbing},
		{"scrub", StateScrubbing},
		{"defrag", StateDefragmenting},
		{"sys_sync", StateSynchronizing},
		{"create", StateCreating},
		{"remove", StateRemoving},
		{"unknown", ""},
	}
	for _, tc := range tests {
		got := jobDisplayState(&PoolJobStatus{Operation: tc.operation, Busy: true})
		if got != tc.want {
			t.Fatalf("jobDisplayState(%q) = %q, want %q", tc.operation, got, tc.want)
		}
	}
	if got := jobDisplayState(&PoolJobStatus{Operation: "repair", Busy: false}); got != "" {
		t.Fatalf("idle job should have empty state, got %q", got)
	}
}

func TestPoolDisplayStateKeepsDegradedHealthDuringRepair(t *testing.T) {
	got := poolDisplayState("degraded", &PoolJobStatus{Operation: "repair", Busy: true})
	if got != StateRepairing {
		t.Fatalf("expected repairing state while health remains degraded, got %q", got)
	}
	if got := poolDisplayState("degraded", nil); got != StateDegraded {
		t.Fatalf("expected degraded state without active job, got %q", got)
	}
	if got := poolDisplayState("crashed", &PoolJobStatus{Operation: "repair", Busy: true}); got != StateCritical {
		t.Fatalf("expected critical state to win over repair, got %q", got)
	}
}

func TestVolumeDisplayState(t *testing.T) {
	base := VolumeView{VolumeRecord: VolumeRecord{ID: "v1", PoolID: "p1"}, Mounted: true, PoolHealthStatus: "healthy"}
	if got := volumeDisplayState(base); got != StateHealthy {
		t.Fatalf("expected healthy volume, got %q", got)
	}
	scrub := base
	scrub.ScrubState = "running"
	if got := volumeDisplayState(scrub); got != StateScrubbing {
		t.Fatalf("expected scrubbing volume, got %q", got)
	}
	defrag := base
	defrag.DefragState = "running"
	if got := volumeDisplayState(defrag); got != StateDefragmenting {
		t.Fatalf("expected defragmenting volume, got %q", got)
	}
	expanding := base
	expanding.Expanding = true
	if got := volumeDisplayState(expanding); got != StateExpanding {
		t.Fatalf("expected expanding volume, got %q", got)
	}
	locked := base
	locked.Mounted = false
	if got := volumeDisplayState(locked); got != StateLocked {
		t.Fatalf("expected locked volume, got %q", got)
	}
	degraded := base
	degraded.PoolHealthStatus = "degraded"
	if got := volumeDisplayState(degraded); got != StateHealthy {
		t.Fatalf("expected mounted volume on degraded pool to stay healthy, got %q", got)
	}
	degraded.ActiveJob = &PoolJobStatus{Operation: "replace", Busy: true}
	if got := volumeDisplayState(degraded); got != StateReplacing {
		t.Fatalf("expected replacing volume during degraded pool, got %q", got)
	}
	crashed := base
	crashed.PoolHealthStatus = "crashed"
	if got := volumeDisplayState(crashed); got != StateCritical {
		t.Fatalf("expected critical state for crashed pool, got %q", got)
	}
}

func TestOverviewDisplayState(t *testing.T) {
	pools := []PoolView{{State: StateRepairing}}
	if got := overviewDisplayState("syncing", pools, nil, false); got != StateRepairing {
		t.Fatalf("expected active pool operation, got %q", got)
	}
	if got := overviewDisplayState("degraded", pools, nil, false); got != StateDegraded {
		t.Fatalf("expected degraded overview to win, got %q", got)
	}
	if got := overviewDisplayState("healthy", nil, nil, true); got != StateSynchronizing {
		t.Fatalf("expected system sync state, got %q", got)
	}
	if got := overviewDisplayState("degraded", nil, nil, true); got != StateDegraded {
		t.Fatalf("expected degraded overview to win over system sync, got %q", got)
	}
}
