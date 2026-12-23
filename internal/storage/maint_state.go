// SPDX-License-Identifier: GPL-3.0-or-later

package storage

// MaintLiveState captures active maintenance operations hosted by 07-storage-maint.
type MaintLiveState struct {
	Scrubs   map[string]ScrubStatus       `json:"scrubs,omitempty"`
	Defrags  map[string]ScrubStatus       `json:"defrags,omitempty"`
	Balances map[string]ScrubStatus       `json:"balances,omitempty"`
	Dedup    map[string]VolumeDedupReport `json:"dedup,omitempty"`
}

// SnapshotMaintLiveState returns a thread-safe snapshot of active maintenance statuses.
func (m *Manager) SnapshotMaintLiveState() MaintLiveState {
	m.mu.Lock()
	scrubs := make(map[string]ScrubStatus, len(m.scrubs))
	for k, v := range m.scrubs {
		if v != nil {
			scrubs[k] = *v
		}
	}
	defrags := make(map[string]ScrubStatus, len(m.defrags))
	for k, v := range m.defrags {
		if v != nil {
			defrags[k] = *v
		}
	}
	balances := make(map[string]ScrubStatus, len(m.balances))
	for k, v := range m.balances {
		if v != nil {
			balances[k] = *v
		}
	}
	m.mu.Unlock()

	return MaintLiveState{
		Scrubs:   scrubs,
		Defrags:  defrags,
		Balances: balances,
		Dedup:    m.snapshotDedupStates(),
	}
}

// ApplyMaintLiveState overlays active maintenance states from 07-storage-maint onto a StorageOverview.
func ApplyMaintLiveState(ov *StorageOverview, st MaintLiveState) {
	if ov == nil {
		return
	}
	for i := range ov.Volumes {
		v := &ov.Volumes[i]
		if sc, ok := st.Scrubs[v.ID]; ok {
			v.ScrubState = sc.State
			v.ScrubNote = sc.Note
			if sc.State == "running" {
				v.State = "scrubbing"
			}
		}
		if df, ok := st.Defrags[v.ID]; ok {
			v.DefragState = df.State
			v.DefragNote = df.Note
			if df.State == "running" {
				v.State = "defragmenting"
			}
		}
		if bl, ok := st.Balances[v.ID]; ok {
			v.BalanceState = bl.State
			v.BalanceNote = bl.Note
			if bl.State == "running" {
				v.State = "balancing"
			}
		}
		if dd, ok := st.Dedup[v.ID]; ok {
			v.DedupState = dd.State
			v.DedupNote = dd.Note
			if dd.CumulativeSaved > v.DedupSavedBytes {
				v.DedupSavedBytes = dd.CumulativeSaved
			}
			if dd.State == "running" {
				v.State = "deduplicating"
			}
		}
	}
}
