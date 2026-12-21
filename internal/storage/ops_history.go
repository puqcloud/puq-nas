// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/json"
	"strings"
	"time"
)

const volumeOpsHistoryVaultFile = "volume-ops-history.json"

// VolumeOperationRecord persists the latest status, timing, and metrics of a volume maintenance operation.
type VolumeOperationRecord struct {
	Op          string `json:"op"`
	Status      string `json:"status"` // "running" | "completed" | "failed" | "cancelled"
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	DurationSec int64  `json:"duration_sec,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Details     string `json:"details,omitempty"`
	Error       string `json:"error,omitempty"`
}

func (m *Manager) loadVolumeOpsHistoryLocked() map[string]map[string]VolumeOperationRecord {
	if m.volOpsHistory == nil {
		m.volOpsHistory = make(map[string]map[string]VolumeOperationRecord)
	}
	if m.volOpsHistoryLoaded {
		return m.volOpsHistory
	}
	if m.rt == nil {
		return m.volOpsHistory
	}
	raw, err := m.rt.ReadVaultFile(volumeOpsHistoryVaultFile)
	if err != nil {
		return m.volOpsHistory
	}
	m.volOpsHistoryLoaded = true
	if len(raw) == 0 {
		return m.volOpsHistory
	}
	var parsed map[string]map[string]VolumeOperationRecord
	if json.Unmarshal(raw, &parsed) == nil && parsed != nil {
		m.volOpsHistory = parsed
	}
	return m.volOpsHistory
}

func (m *Manager) persistVolumeOpsHistoryLocked() {
	if m.rt == nil || m.volOpsHistory == nil {
		return
	}
	raw, err := json.MarshalIndent(m.volOpsHistory, "", "  ")
	if err != nil {
		return
	}
	_ = m.rt.WriteVaultFile(volumeOpsHistoryVaultFile, raw)
}

func computeOpDurationSec(startedAt, finishedAt string) int64 {
	if startedAt == "" || finishedAt == "" {
		return 0
	}
	s, err1 := time.Parse(time.RFC3339, startedAt)
	f, err2 := time.Parse(time.RFC3339, finishedAt)
	if err1 != nil || err2 != nil || f.Before(s) {
		return 0
	}
	return int64(f.Sub(s).Round(time.Second).Seconds())
}

func (m *Manager) recordVolumeOp(volID, op, status, startedAt, finishedAt, summary, details, errMsg string) {
	if strings.TrimSpace(volID) == "" || strings.TrimSpace(op) == "" {
		return
	}
	m.volOpsMu.Lock()
	defer m.volOpsMu.Unlock()

	hist := m.loadVolumeOpsHistoryLocked()
	byOp, ok := hist[volID]
	if !ok || byOp == nil {
		byOp = make(map[string]VolumeOperationRecord)
		hist[volID] = byOp
	}
	prev := byOp[op]
	if startedAt == "" {
		startedAt = prev.StartedAt
	}
	if startedAt == "" {
		startedAt = time.Now().UTC().Format(time.RFC3339)
	}
	rec := VolumeOperationRecord{
		Op:          op,
		Status:      status,
		StartedAt:   startedAt,
		FinishedAt:  finishedAt,
		DurationSec: computeOpDurationSec(startedAt, finishedAt),
		Summary:     summary,
		Details:     details,
		Error:       errMsg,
	}
	byOp[op] = rec
	m.persistVolumeOpsHistoryLocked()
}

func (m *Manager) snapshotVolumeOpsHistory() map[string]map[string]VolumeOperationRecord {
	m.volOpsMu.Lock()
	defer m.volOpsMu.Unlock()

	hist := m.loadVolumeOpsHistoryLocked()
	out := make(map[string]map[string]VolumeOperationRecord, len(hist))
	for volID, byOp := range hist {
		cp := make(map[string]VolumeOperationRecord, len(byOp))
		for op, rec := range byOp {
			cp[op] = rec
		}
		out[volID] = cp
	}
	return out
}
