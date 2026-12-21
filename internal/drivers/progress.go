// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// DriverOperationProgress tracks real-time download, compilation, staging, and activation progress for a driver.
type DriverOperationProgress struct {
	DriverID         string   `json:"driver_id"`
	DriverName       string   `json:"driver_name"`
	Version          string   `json:"version"`
	Operation        string   `json:"operation"` // "install"
	State            string   `json:"state"`     // "running" | "completed" | "failed" | "cancelled"
	Phase            string   `json:"phase"`     // "validating" | "downloading" | "extracting" | "preparing_builder" | "compiling_modules" | "staging" | "activating" | "completed" | "failed" | "cancelled"
	StepIndex        int      `json:"step_index"`
	StepTotal        int      `json:"step_total"`
	Percent          int      `json:"percent"`
	DownloadedBytes  int64    `json:"downloaded_bytes,omitempty"`
	TotalBytes       int64    `json:"total_bytes,omitempty"`
	SpeedBytesPerSec int64    `json:"speed_bytes_per_sec,omitempty"`
	Message          string   `json:"message"`
	Logs             []string `json:"logs,omitempty"`
	Error            string   `json:"error,omitempty"`
	CanCancel        bool     `json:"can_cancel"`
	StartedAt        string   `json:"started_at"`
	UpdatedAt        string   `json:"updated_at"`
}

func cloneDriverOp(op DriverOperationProgress) DriverOperationProgress {
	if len(op.Logs) > 0 {
		cp := make([]string, len(op.Logs))
		copy(cp, op.Logs)
		op.Logs = cp
	}
	return op
}

func (m *Manager) startDriverOp(driverID, driverName, version string, stepTotal int, phase, msg string, cancel context.CancelFunc) error {
	id := strings.TrimSpace(driverID)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	m.opsMu.Lock()
	if cur, exists := m.ops[id]; exists && cur.State == "running" {
		m.opsMu.Unlock()
		return fmt.Errorf("an installation for %s is already running", driverName)
	}
	op := DriverOperationProgress{
		DriverID:   id,
		DriverName: driverName,
		Version:    version,
		Operation:  "install",
		State:      "running",
		Phase:      phase,
		StepIndex:  1,
		StepTotal:  stepTotal,
		Percent:    3,
		Message:    msg,
		Logs:       []string{fmt.Sprintf("[%s] %s", now.Format("15:04:05"), msg)},
		CanCancel:  cancel != nil,
		StartedAt:  nowStr,
		UpdatedAt:  nowStr,
	}
	m.ops[id] = op
	if cancel != nil {
		m.opCancels[id] = cancel
	}
	m.opsLastEmit[id] = now
	cp := cloneDriverOp(op)
	m.opsMu.Unlock()

	if m.opts.OnProgress != nil {
		m.opts.OnProgress(cp)
	}
	return nil
}

func (m *Manager) updateDriverOp(driverID, phase, msg string, stepIndex, stepTotal, percent int, downloaded, total, speed int64, logLine string, canCancel bool, forceEmit bool) {
	id := strings.TrimSpace(driverID)
	if id == "" {
		return
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	now := time.Now().UTC()

	m.opsMu.Lock()
	op, ok := m.ops[id]
	if !ok {
		op = DriverOperationProgress{
			DriverID:  id,
			Operation: "install",
			State:     "running",
			StartedAt: now.Format(time.RFC3339),
		}
	}
	if op.State != "running" {
		m.opsMu.Unlock()
		return
	}
	if phase != "" {
		op.Phase = phase
	}
	if msg != "" {
		op.Message = msg
	}
	if stepTotal > 0 {
		op.StepTotal = stepTotal
	}
	if stepIndex > 0 {
		op.StepIndex = stepIndex
	}
	op.Percent = percent
	op.DownloadedBytes = downloaded
	op.TotalBytes = total
	op.SpeedBytesPerSec = speed
	op.CanCancel = canCancel
	if strings.TrimSpace(logLine) != "" {
		entry := fmt.Sprintf("[%s] %s", now.Format("15:04:05"), strings.TrimSpace(logLine))
		op.Logs = append(op.Logs, entry)
		if len(op.Logs) > 80 {
			op.Logs = op.Logs[len(op.Logs)-80:]
		}
	}
	op.UpdatedAt = now.Format(time.RFC3339)
	m.ops[id] = op

	last := m.opsLastEmit[id]
	shouldEmit := forceEmit || strings.TrimSpace(logLine) != "" || now.Sub(last) >= 250*time.Millisecond
	if shouldEmit {
		m.opsLastEmit[id] = now
	}
	cp := cloneDriverOp(op)
	m.opsMu.Unlock()

	if shouldEmit && m.opts.OnProgress != nil {
		m.opts.OnProgress(cp)
	}
}

func (m *Manager) finishDriverOp(driverID, state, phase, msg, errMsg string) {
	id := strings.TrimSpace(driverID)
	if id == "" {
		return
	}
	now := time.Now().UTC()

	m.opsMu.Lock()
	op, ok := m.ops[id]
	if !ok {
		op = DriverOperationProgress{
			DriverID:  id,
			Operation: "install",
			StartedAt: now.Format(time.RFC3339),
		}
	}
	op.State = state
	op.Phase = phase
	op.CanCancel = false
	op.SpeedBytesPerSec = 0
	if msg != "" {
		op.Message = msg
		op.Logs = append(op.Logs, fmt.Sprintf("[%s] %s", now.Format("15:04:05"), msg))
		if len(op.Logs) > 80 {
			op.Logs = op.Logs[len(op.Logs)-80:]
		}
	}
	if state == "completed" {
		op.Percent = 100
		if op.StepTotal > 0 {
			op.StepIndex = op.StepTotal
		}
		op.Error = ""
	} else {
		op.Error = errMsg
	}
	op.UpdatedAt = now.Format(time.RFC3339)
	m.ops[id] = op
	delete(m.opCancels, id)
	m.opsLastEmit[id] = now
	cp := cloneDriverOp(op)
	m.opsMu.Unlock()

	if m.opts.OnProgress != nil {
		m.opts.OnProgress(cp)
	}
}

// GetOperation returns the latest operation progress for driverID.
func (m *Manager) GetOperation(driverID string) (DriverOperationProgress, bool) {
	id := strings.TrimSpace(driverID)
	m.opsMu.Lock()
	defer m.opsMu.Unlock()
	op, ok := m.ops[id]
	if !ok {
		return DriverOperationProgress{}, false
	}
	return cloneDriverOp(op), true
}

// ListOperations returns all tracked driver operations sorted by driver ID.
func (m *Manager) ListOperations() []DriverOperationProgress {
	m.opsMu.Lock()
	out := make([]DriverOperationProgress, 0, len(m.ops))
	for _, op := range m.ops {
		out = append(out, cloneDriverOp(op))
	}
	m.opsMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].DriverID < out[j].DriverID
	})
	return out
}

// CancelOperation requests cancellation of an active driver download/build operation.
func (m *Manager) CancelOperation(driverID string) error {
	id := strings.TrimSpace(driverID)
	m.opsMu.Lock()
	op, ok := m.ops[id]
	if !ok || op.State != "running" {
		m.opsMu.Unlock()
		return fmt.Errorf("no active operation for driver %q", id)
	}
	if !op.CanCancel {
		m.opsMu.Unlock()
		return fmt.Errorf("driver %q is already activating kernel modules and cannot be cancelled", id)
	}
	cancel := m.opCancels[id]
	m.opsMu.Unlock()

	if cancel != nil {
		cancel()
	}
	return nil
}
