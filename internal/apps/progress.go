// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/svc"
)

// ErrAppNotFound is returned when an operation targets an application ID that is not installed.
var ErrAppNotFound = errors.New("app not found")

// ErrOperationCancelled is returned when an administrator cancels an in-flight install or update.
var ErrOperationCancelled = errors.New("operation cancelled by administrator")

// AppOperationProgress tracks live progress for install, uninstall, and repair operations.
type AppOperationProgress struct {
	AppID           string `json:"app_id"`
	AppName         string `json:"app_name,omitempty"`
	Operation       string `json:"operation"` // "install" | "uninstall" | "repair" | "update"
	State           string `json:"state"`     // "running" | "completed" | "failed" | "cancelled"
	Stage           string `json:"stage"`
	Message         string `json:"message"`
	Percent         int    `json:"percent"`
	StepIndex       int    `json:"step_index"`
	StepTotal       int    `json:"step_total"`
	CanCancel       bool   `json:"can_cancel,omitempty"`
	CurrentImage    string `json:"current_image,omitempty"`
	DownloadedBytes int64  `json:"downloaded_bytes,omitempty"`
	TotalBytes      int64  `json:"total_bytes,omitempty"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"started_at"`
	UpdatedAt       string `json:"updated_at"`
}

func (m *Manager) startOpProgress(appID, appName, operation string, stepTotal int, stage, msg string) {
	id := strings.TrimSpace(appID)
	if id == "" {
		return
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	op := AppOperationProgress{
		AppID:     id,
		AppName:   appName,
		Operation: operation,
		State:     "running",
		Stage:     stage,
		Message:   msg,
		Percent:   5,
		StepIndex: 1,
		StepTotal: stepTotal,
		StartedAt: nowStr,
		UpdatedAt: nowStr,
	}
	m.opsMu.Lock()
	m.ops[id] = op
	m.opsLastEmit[id] = now
	m.opsMu.Unlock()
	m.PublishEvent("apps.progress", op)
	m.mirrorAppOpToJobs(op)
}

func (m *Manager) mirrorAppOpToJobs(op AppOperationProgress) {
	if _, err := os.Stat(jobs.DefaultJobsSocket); err != nil {
		return
	}
	st := op.State
	if st == "success" {
		st = jobs.StatusCompleted
	}
	displayName := op.AppName
	if displayName == "" {
		displayName = op.AppID
	}
	actionTitle := strings.ReplaceAll(op.Operation, "_", " ")
	if len(actionTitle) > 0 {
		actionTitle = strings.ToUpper(actionTitle[:1]) + actionTitle[1:]
	}
	finishedAt := ""
	if st == jobs.StatusCompleted || st == jobs.StatusFailed || st == jobs.StatusCancelled {
		finishedAt = op.UpdatedAt
	}
	payload := jobs.Job{
		ID:          "app-" + op.AppID,
		Zone:        jobs.ZoneApps,
		Title:       fmt.Sprintf("%s %s", actionTitle, displayName),
		Phase:       op.Message,
		Type:        "app_" + op.Operation,
		Service:     "apps",
		Target:      op.AppID,
		Status:      st,
		Progress:    op.Percent,
		Cancellable: op.CanCancel,
		Error:       op.Error,
		CreatedAt:   op.StartedAt,
		StartedAt:   op.StartedAt,
		FinishedAt:  finishedAt,
		UpdatedAt:   op.UpdatedAt,
	}
	go func() {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://unix/internal/v1/jobs/mirror", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		client := svc.SharedUnixHTTPClient(jobs.DefaultJobsSocket, 2*time.Second)
		if res, derr := client.Do(req); derr == nil && res != nil {
			_ = res.Body.Close()
		}
	}()
}

// StartBackgroundOp marks an app operation as running and mirrors it to puqnas-jobs.
func (m *Manager) StartBackgroundOp(appID, appName, operation, msg string) {
	m.startOpProgress(appID, appName, operation, 4, operation, msg)
}

// CompleteBackgroundOp marks a background app operation completed and mirrors it to puqnas-jobs.
func (m *Manager) CompleteBackgroundOp(appID, msg string) {
	m.completeOpProgress(appID, msg)
}

// FailBackgroundOp marks a background app operation failed and mirrors it to puqnas-jobs.
func (m *Manager) FailBackgroundOp(appID string, err error) {
	m.failOpProgress(appID, err)
}

// ListActiveOpProgress returns all currently tracked app operations.
func (m *Manager) ListActiveOpProgress() []AppOperationProgress {
	m.opsMu.RLock()
	defer m.opsMu.RUnlock()
	out := make([]AppOperationProgress, 0, len(m.ops))
	for _, op := range m.ops {
		out = append(out, op)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out
}

func (m *Manager) updateOpProgress(appID, stage, msg string, stepIndex, stepTotal, percent int, image string, downloaded, total int64, forceEmit bool) {
	id := strings.TrimSpace(appID)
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
		op = AppOperationProgress{
			AppID:     id,
			State:     "running",
			StartedAt: now.Format(time.RFC3339),
		}
	}
	if stage != "" {
		op.Stage = stage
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
	op.CurrentImage = image
	op.DownloadedBytes = downloaded
	op.TotalBytes = total
	op.UpdatedAt = now.Format(time.RFC3339)
	m.ops[id] = op

	lastEmit := m.opsLastEmit[id]
	shouldEmit := forceEmit || now.Sub(lastEmit) >= 200*time.Millisecond
	if shouldEmit {
		m.opsLastEmit[id] = now
	}
	m.opsMu.Unlock()

	if shouldEmit {
		m.PublishEvent("apps.progress", op)
		m.mirrorAppOpToJobs(op)
	}
}

func (m *Manager) completeOpProgress(appID, msg string) {
	id := strings.TrimSpace(appID)
	if id == "" {
		return
	}
	now := time.Now().UTC()
	m.opsMu.Lock()
	op, ok := m.ops[id]
	if !ok {
		op = AppOperationProgress{
			AppID:     id,
			StartedAt: now.Format(time.RFC3339),
		}
	}
	op.State = "completed"
	op.Stage = "completed"
	op.CanCancel = false
	if msg != "" {
		op.Message = msg
	}
	op.Percent = 100
	if op.StepTotal > 0 {
		op.StepIndex = op.StepTotal
	}
	op.Error = ""
	op.UpdatedAt = now.Format(time.RFC3339)
	m.ops[id] = op
	m.opsLastEmit[id] = now
	m.opsMu.Unlock()
	m.PublishEvent("apps.progress", op)
	m.mirrorAppOpToJobs(op)
}

func (m *Manager) failOpProgress(appID string, err error) {
	id := strings.TrimSpace(appID)
	if id == "" || err == nil {
		return
	}
	now := time.Now().UTC()
	m.opsMu.Lock()
	op, ok := m.ops[id]
	if !ok {
		op = AppOperationProgress{
			AppID:     id,
			StartedAt: now.Format(time.RFC3339),
		}
	}
	op.State = "failed"
	op.Stage = "failed"
	op.CanCancel = false
	op.Error = err.Error()
	op.Message = fmt.Sprintf("Failed: %s", err.Error())
	op.UpdatedAt = now.Format(time.RFC3339)
	m.ops[id] = op
	m.opsLastEmit[id] = now
	m.opsMu.Unlock()
	m.PublishEvent("apps.progress", op)
	m.mirrorAppOpToJobs(op)
}

func (m *Manager) cancelOpProgress(appID, msg string) {
	id := strings.TrimSpace(appID)
	if id == "" {
		return
	}
	if strings.TrimSpace(msg) == "" {
		msg = "Operation cancelled by administrator."
	}
	now := time.Now().UTC()
	m.opsMu.Lock()
	op, ok := m.ops[id]
	if !ok {
		op = AppOperationProgress{
			AppID:     id,
			StartedAt: now.Format(time.RFC3339),
		}
	}
	op.State = "cancelled"
	op.Stage = "cancelled"
	op.CanCancel = false
	op.Error = ""
	op.Message = msg
	op.UpdatedAt = now.Format(time.RFC3339)
	m.ops[id] = op
	m.opsLastEmit[id] = now
	m.opsMu.Unlock()
	m.PublishEvent("apps.progress", op)
	m.mirrorAppOpToJobs(op)
}

func (m *Manager) beginCancellableOp(parent context.Context, appID string) (context.Context, func()) {
	id := strings.TrimSpace(appID)
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	if id == "" {
		return ctx, cancel
	}
	m.opsMu.Lock()
	if m.opCancels == nil {
		m.opCancels = make(map[string]context.CancelFunc)
	}
	m.opCancels[id] = cancel
	if op, ok := m.ops[id]; ok && op.State == "running" {
		op.CanCancel = true
		m.ops[id] = op
	}
	m.opsMu.Unlock()
	return ctx, func() {
		m.opsMu.Lock()
		delete(m.opCancels, id)
		if op, ok := m.ops[id]; ok && op.CanCancel && op.State != "running" {
			op.CanCancel = false
			m.ops[id] = op
		}
		m.opsMu.Unlock()
		cancel()
	}
}

// CancelOperation cancels an in-flight cancellable app install or update operation.
func (m *Manager) CancelOperation(appID string) (AppOperationProgress, error) {
	id := strings.TrimSpace(appID)
	if id == "" {
		return AppOperationProgress{}, fmt.Errorf("%w: empty app id", ErrAppNotFound)
	}
	m.opsMu.Lock()
	cancelFn := m.opCancels[id]
	op, ok := m.ops[id]
	if !ok || op.State != "running" || cancelFn == nil {
		m.opsMu.Unlock()
		return AppOperationProgress{}, fmt.Errorf("%w: no running cancellable operation for %q", ErrAppNotFound, id)
	}
	op.State = "cancelled"
	op.Stage = "cancelled"
	op.CanCancel = false
	op.Error = ""
	op.Message = "Cancelled by administrator."
	op.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.ops[id] = op
	m.opsLastEmit[id] = time.Now().UTC()
	m.opsMu.Unlock()

	cancelFn()
	m.PublishEvent("apps.progress", op)
	return op, nil
}

// GetOperationProgress returns the latest tracked operation progress for appID.
func (m *Manager) GetOperationProgress(appID string) (AppOperationProgress, bool) {
	id := strings.TrimSpace(appID)
	m.opsMu.RLock()
	defer m.opsMu.RUnlock()
	op, ok := m.ops[id]
	return op, ok
}

// ListOperationProgress returns all tracked app operation progress entries sorted by AppID.
func (m *Manager) ListOperationProgress() []AppOperationProgress {
	m.opsMu.RLock()
	out := make([]AppOperationProgress, 0, len(m.ops))
	for _, op := range m.ops {
		out = append(out, op)
	}
	m.opsMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].AppID < out[j].AppID
	})
	return out
}

func (m *Manager) lifecycleLock(appID string) func() {
	mu := m.userInstanceLock("lifecycle:" + appID)
	mu.Lock()
	return mu.Unlock
}
