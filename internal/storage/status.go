// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "strings"

// Display states exposed by the storage API. They are additive to health_status so
// the UI can distinguish synchronous maintenance operations from generic syncing.
const (
	StateHealthy       = "healthy"
	StateDegraded      = "degraded"
	StateCritical      = "critical"
	StateWarning       = "warning"
	StateLocked        = "locked"
	StateSynchronizing = "synchronizing"
	StateScrubbing     = "scrubbing"
	StateDefragmenting = "defragmenting"
	StateResyncing     = "resyncing"
	StateRepairing     = "repairing"
	StateReplacing     = "replacing"
	StateExpanding     = "expanding"
	StateReshaping     = "reshaping"
	StateCreating      = "creating"
	StateRemoving      = "removing"
)

func jobDisplayState(job *PoolJobStatus) string {
	if job == nil || !job.Busy {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(job.Operation)) {
	case "repair", "recovery":
		return StateRepairing
	case "replace":
		return StateReplacing
	case "add_drive", "change_raid", "expand_volume", "expand":
		return StateExpanding
	case "reshape":
		return StateReshaping
	case "resync":
		return StateResyncing
	case "scrub", "check":
		return StateScrubbing
	case "defrag":
		return StateDefragmenting
	case "sys_sync":
		return StateSynchronizing
	case "create":
		return StateCreating
	case "remove":
		return StateRemoving
	default:
		return ""
	}
}

func poolDisplayState(health string, job *PoolJobStatus) string {
	if health == "crashed" {
		return StateCritical
	}
	if st := jobDisplayState(job); st != "" {
		return st
	}
	switch health {
	case "degraded":
		return StateDegraded
	case "warning":
		return StateWarning
	case "syncing":
		return StateSynchronizing
	default:
		return StateHealthy
	}
}

func volumeDisplayState(v VolumeView) string {
	if v.PoolHealthStatus == "crashed" {
		return StateCritical
	}
	if v.Expanding {
		return StateExpanding
	}
	if v.ScrubState == "running" {
		return StateScrubbing
	}
	if v.DefragState == "running" {
		return StateDefragmenting
	}
	if st := jobDisplayState(v.ActiveJob); st != "" {
		return st
	}
	switch v.PoolHealthStatus {
	case "degraded":
		return StateDegraded
	case "warning":
		return StateWarning
	}
	if !v.Mounted {
		return StateLocked
	}
	return StateHealthy
}

func isActiveState(state string) bool {
	switch state {
	case StateSynchronizing, StateScrubbing, StateDefragmenting, StateResyncing,
		StateRepairing, StateReplacing, StateExpanding, StateReshaping,
		StateCreating, StateRemoving:
		return true
	default:
		return false
	}
}

func overviewDisplayState(health string, pools []PoolView, vols []VolumeView, sysSyncBusy bool) string {
	if health == "crashed" {
		return StateCritical
	}
	if health == "degraded" {
		return StateDegraded
	}
	if sysSyncBusy {
		return StateSynchronizing
	}
	for _, p := range pools {
		if isActiveState(p.State) {
			return p.State
		}
	}
	for _, v := range vols {
		if isActiveState(v.State) {
			return v.State
		}
	}
	switch health {
	case "warning":
		return StateWarning
	case "syncing":
		return StateSynchronizing
	default:
		return StateHealthy
	}
}
