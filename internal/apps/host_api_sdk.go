// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
)

// AppSDKTask represents an app-reported background task mirrored to jobs.ZoneApps.
type AppSDKTask struct {
	ID         string   `json:"id"`
	AppID      string   `json:"app_id"`
	ScheduleID string   `json:"schedule_id,omitempty"`
	Title      string   `json:"title"`
	Action     string   `json:"action,omitempty"`
	Target     string   `json:"target,omitempty"`
	OwnerUID   int      `json:"owner_uid,omitempty"`
	Status     string   `json:"status"` // "queued" | "running" | "cancelling" | "completed" | "failed" | "cancelled"
	Progress   int      `json:"progress"`
	Message    string   `json:"message,omitempty"`
	Error      string   `json:"error,omitempty"`
	Logs       []string `json:"logs,omitempty"`
	CanCancel  bool     `json:"can_cancel,omitempty"`
	CreatedAt  string   `json:"created_at"`
	UpdatedAt  string   `json:"updated_at"`
}

// AppSDKSchedule represents an app-owned recurring schedule persisted per app.
type AppSDKSchedule struct {
	Name          string         `json:"name"`
	AppID         string         `json:"app_id"`
	Cron          string         `json:"cron"`
	Action        string         `json:"action"`
	OverlapPolicy string         `json:"overlap_policy,omitempty"` // "skip" | "queue" | "cancel_previous"
	OwnerUID      int            `json:"owner_uid,omitempty"`
	Enabled       bool           `json:"enabled"`
	Declarative   bool           `json:"declarative,omitempty"`
	UserModified  bool           `json:"user_modified,omitempty"`
	Payload       map[string]any `json:"payload,omitempty"`
	CreatedAt     string         `json:"created_at"`
	UpdatedAt     string         `json:"updated_at"`
}

func normalizeOverlapPolicy(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "skip":
		return "skip", nil
	case "queue":
		return "queue", nil
	case "cancel_previous":
		return "cancel_previous", nil
	default:
		return "", fmt.Errorf("invalid overlap_policy %q (must be skip, queue, or cancel_previous)", raw)
	}
}

// InvokeAppTaskCallback calls POST /_puq/v1/tasks/{task_id}/{action} on the app's /run/puq/app.sock.
func InvokeAppTaskCallback(ctx context.Context, appSocketPath, taskID, action string) error {
	cleanID, err := sanitizeSDKID(taskID)
	if err != nil {
		return err
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "run" && act != "cancel" {
		return fmt.Errorf("unsupported callback action %q", action)
	}
	sock := strings.TrimSpace(appSocketPath)
	if sock == "" {
		return errors.New("app socket path is required")
	}
	tr := &http.Transport{
		DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(c, "unix", sock)
		},
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	u := fmt.Sprintf("http://unix/_puq/v1/tasks/%s/%s", cleanID, act)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("app callback HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

type appSDKStore struct {
	mu        sync.RWMutex
	tasks     map[string]map[string]AppSDKTask     // appID -> taskID -> task
	schedules map[string]map[string]AppSDKSchedule // appID -> name -> schedule
}

var globalAppSDKStore = &appSDKStore{
	tasks:     make(map[string]map[string]AppSDKTask),
	schedules: make(map[string]map[string]AppSDKSchedule),
}

func (s *HostAPIServer) sdkBaseDir() string {
	if s.mgr != nil {
		return filepath.Join(s.mgr.RuntimePathsFor(s.appID).BaseDir, "sdk")
	}
	return filepath.Join(os.TempDir(), "puqnas-app-sdk", s.appID)
}

func (s *HostAPIServer) schedulesFilePath() string {
	return filepath.Join(s.sdkBaseDir(), "schedules.json")
}

func (s *HostAPIServer) loadSchedulesLocked() map[string]AppSDKSchedule {
	if cur, ok := globalAppSDKStore.schedules[s.appID]; ok {
		return cur
	}
	m := make(map[string]AppSDKSchedule)
	if raw, err := os.ReadFile(s.schedulesFilePath()); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	globalAppSDKStore.schedules[s.appID] = m
	return m
}

func (s *HostAPIServer) saveSchedulesLocked(m map[string]AppSDKSchedule) error {
	p := s.schedulesFilePath()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o640)
}

// CleanupAppSDKState removes persisted SDK tasks and schedules for an uninstalled app.
func CleanupAppSDKState(appID string) {
	id := strings.TrimSpace(appID)
	if id == "" {
		return
	}
	globalAppSDKStore.mu.Lock()
	delete(globalAppSDKStore.tasks, id)
	delete(globalAppSDKStore.schedules, id)
	globalAppSDKStore.mu.Unlock()
}

func sanitizeSDKID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 64 {
		return "", errors.New("identifier must be 1..64 characters")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return "", errors.New("identifier contains invalid characters")
		}
	}
	return id, nil
}

func normalizeSDKTaskStatus(st string) string {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case jobs.StatusQueued, jobs.StatusRunning, jobs.StatusCompleted, jobs.StatusFailed, jobs.StatusCancelled, jobs.StatusCancelling:
		return strings.ToLower(strings.TrimSpace(st))
	default:
		return jobs.StatusRunning
	}
}

func mirrorSDKTaskToJobs(task AppSDKTask) {
	if _, err := os.Stat(jobs.DefaultJobsSocket); err != nil {
		return
	}
	jobType := "app_task"
	if task.Action != "" {
		jobType = "app_" + task.Action
	}
	target := task.AppID
	if task.Target != "" {
		target = task.AppID + ":" + task.Target
	}
	payload := jobs.Job{
		ID:          "app-sdk-" + task.AppID + "-" + task.ID,
		Zone:        jobs.ZoneApps,
		Title:       task.Title,
		Phase:       task.Message,
		OwnerUID:    task.OwnerUID,
		Type:        jobType,
		Service:     "apps",
		Target:      target,
		Status:      task.Status,
		Progress:    task.Progress,
		Cancellable: task.CanCancel,
		Logs:        task.Logs,
		Error:       task.Error,
		CreatedAt:   task.CreatedAt,
		StartedAt:   task.CreatedAt,
		UpdatedAt:   task.UpdatedAt,
	}
	go func() {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", jobs.DefaultJobsSocket)
			},
		}
		client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://unix/internal/v1/jobs/mirror", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
}

func (s *HostAPIServer) handleSDKTasksList(w http.ResponseWriter, _ *http.Request) {
	globalAppSDKStore.mu.RLock()
	m := globalAppSDKStore.tasks[s.appID]
	out := make([]AppSDKTask, 0, len(m))
	for _, t := range m {
		out = append(out, t)
	}
	globalAppSDKStore.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	writeAppJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

func (s *HostAPIServer) handleSDKTaskUpsert(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Action    string `json:"action"`
		Target    string `json:"target"`
		OwnerUID  int    `json:"owner_uid"`
		Status    string `json:"status"`
		Progress  int    `json:"progress"`
		Message   string `json:"message"`
		Error     string `json:"error"`
		CanCancel bool   `json:"can_cancel"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid task payload")
		return
	}
	if strings.TrimSpace(body.Title) == "" {
		writeAppError(w, http.StatusBadRequest, "title is required")
		return
	}
	if body.ID == "" {
		body.ID = fmt.Sprintf("t-%d", time.Now().UnixNano())
	}
	id, err := sanitizeSDKID(body.ID)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	pct := max(0, min(100, body.Progress))
	now := time.Now().UTC().Format(time.RFC3339)

	globalAppSDKStore.mu.Lock()
	if globalAppSDKStore.tasks[s.appID] == nil {
		globalAppSDKStore.tasks[s.appID] = make(map[string]AppSDKTask)
	}
	prev, exists := globalAppSDKStore.tasks[s.appID][id]
	createdAt := now
	if exists && prev.CreatedAt != "" {
		createdAt = prev.CreatedAt
	}
	task := AppSDKTask{
		ID:        id,
		AppID:     s.appID,
		Title:     strings.TrimSpace(body.Title),
		Action:    strings.TrimSpace(body.Action),
		Target:    strings.TrimSpace(body.Target),
		OwnerUID:  body.OwnerUID,
		Status:    normalizeSDKTaskStatus(body.Status),
		Progress:  pct,
		Message:   strings.TrimSpace(body.Message),
		Error:     strings.TrimSpace(body.Error),
		CanCancel: body.CanCancel,
		CreatedAt: createdAt,
		UpdatedAt: now,
	}
	globalAppSDKStore.tasks[s.appID][id] = task
	globalAppSDKStore.mu.Unlock()

	mirrorSDKTaskToJobs(task)
	writeAppJSON(w, http.StatusOK, map[string]any{"task": task})
}

func (s *HostAPIServer) handleSDKTaskPatch(w http.ResponseWriter, r *http.Request) {
	id, err := sanitizeSDKID(r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Status   *string `json:"status"`
		Progress *int    `json:"progress"`
		Message  *string `json:"message"`
		Error    *string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid task patch payload")
		return
	}

	globalAppSDKStore.mu.Lock()
	m := globalAppSDKStore.tasks[s.appID]
	task, ok := m[id]
	if !ok {
		globalAppSDKStore.mu.Unlock()
		writeAppError(w, http.StatusNotFound, "task not found")
		return
	}
	if body.Status != nil {
		task.Status = normalizeSDKTaskStatus(*body.Status)
	}
	if body.Progress != nil {
		task.Progress = max(0, min(100, *body.Progress))
	}
	if body.Message != nil {
		task.Message = strings.TrimSpace(*body.Message)
	}
	if body.Error != nil {
		task.Error = strings.TrimSpace(*body.Error)
	}
	task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m[id] = task
	globalAppSDKStore.mu.Unlock()

	mirrorSDKTaskToJobs(task)
	writeAppJSON(w, http.StatusOK, map[string]any{"task": task})
}

func (s *HostAPIServer) handleSDKSchedulesList(w http.ResponseWriter, _ *http.Request) {
	globalAppSDKStore.mu.RLock()
	m := s.loadSchedulesLocked()
	out := make([]AppSDKSchedule, 0, len(m))
	for _, sc := range m {
		out = append(out, sc)
	}
	globalAppSDKStore.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeAppJSON(w, http.StatusOK, map[string]any{"schedules": out})
}

func (s *HostAPIServer) handleSDKSchedulePut(w http.ResponseWriter, r *http.Request) {
	name, err := sanitizeSDKID(r.PathValue("name"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Cron          string         `json:"cron"`
		Action        string         `json:"action"`
		OverlapPolicy string         `json:"overlap_policy"`
		OwnerUID      int            `json:"owner_uid"`
		Enabled       *bool          `json:"enabled"`
		Payload       map[string]any `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid schedule payload")
		return
	}
	overlapPolicy, err := normalizeOverlapPolicy(body.OverlapPolicy)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	cronExpr := strings.TrimSpace(body.Cron)
	if len(strings.Fields(cronExpr)) != 5 {
		writeAppError(w, http.StatusBadRequest, "cron must be a valid 5-field expression")
		return
	}
	action := strings.TrimSpace(body.Action)
	if action == "" {
		writeAppError(w, http.StatusBadRequest, "action is required")
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	now := time.Now().UTC().Format(time.RFC3339)

	globalAppSDKStore.mu.Lock()
	m := s.loadSchedulesLocked()
	prev, exists := m[name]
	createdAt := now
	if exists && prev.CreatedAt != "" {
		createdAt = prev.CreatedAt
	}
	sc := AppSDKSchedule{
		Name:          name,
		AppID:         s.appID,
		Cron:          cronExpr,
		Action:        action,
		OverlapPolicy: overlapPolicy,
		OwnerUID:      body.OwnerUID,
		Enabled:       enabled,
		Declarative:   exists && prev.Declarative,
		UserModified:  exists && prev.Declarative,
		Payload:       body.Payload,
		CreatedAt:     createdAt,
		UpdatedAt:     now,
	}
	m[name] = sc
	saveErr := s.saveSchedulesLocked(m)
	globalAppSDKStore.mu.Unlock()

	if saveErr != nil {
		writeAppError(w, http.StatusInternalServerError, saveErr.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"schedule": sc})
}

func (s *HostAPIServer) handleSDKTaskCancel(w http.ResponseWriter, r *http.Request) {
	id, err := sanitizeSDKID(r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	globalAppSDKStore.mu.Lock()
	m := globalAppSDKStore.tasks[s.appID]
	task, ok := m[id]
	if !ok {
		globalAppSDKStore.mu.Unlock()
		writeAppError(w, http.StatusNotFound, "task not found")
		return
	}
	task.Status = jobs.StatusCancelling
	task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m[id] = task
	globalAppSDKStore.mu.Unlock()

	mirrorSDKTaskToJobs(task)
	if s.mgr != nil {
		appSock := s.mgr.RuntimePathsFor(s.appID).AppSocket
		go func(t AppSDKTask) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = InvokeAppTaskCallback(ctx, appSock, t.ID, "cancel")
			globalAppSDKStore.mu.Lock()
			if cur, exists := globalAppSDKStore.tasks[s.appID][t.ID]; exists && cur.Status == jobs.StatusCancelling {
				cur.Status = jobs.StatusCancelled
				cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				globalAppSDKStore.tasks[s.appID][t.ID] = cur
				mirrorSDKTaskToJobs(cur)
			}
			globalAppSDKStore.mu.Unlock()
		}(task)
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"task": task})
}

func (s *HostAPIServer) handleSDKTaskLog(w http.ResponseWriter, r *http.Request) {
	id, err := sanitizeSDKID(r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Line  string   `json:"line"`
		Lines []string `json:"lines"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid log payload")
		return
	}
	globalAppSDKStore.mu.Lock()
	m := globalAppSDKStore.tasks[s.appID]
	task, ok := m[id]
	if !ok {
		globalAppSDKStore.mu.Unlock()
		writeAppError(w, http.StatusNotFound, "task not found")
		return
	}
	if strings.TrimSpace(body.Line) != "" {
		task.Logs = append(task.Logs, strings.TrimSpace(body.Line))
	}
	for _, l := range body.Lines {
		if strings.TrimSpace(l) != "" {
			task.Logs = append(task.Logs, strings.TrimSpace(l))
		}
	}
	if len(task.Logs) > 200 {
		task.Logs = task.Logs[len(task.Logs)-200:]
	}
	task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m[id] = task
	globalAppSDKStore.mu.Unlock()

	mirrorSDKTaskToJobs(task)
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *HostAPIServer) handleSDKScheduleRun(w http.ResponseWriter, r *http.Request) {
	name, err := sanitizeSDKID(r.PathValue("name"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	appSock := ""
	if s.mgr != nil {
		appSock = s.mgr.RuntimePathsFor(s.appID).AppSocket
	}
	task, code, terr := TriggerAppSDKSchedule(r.Context(), s.appID, appSock, s.sdkBaseDir(), name, "manual")
	if terr != nil {
		writeAppError(w, code, terr.Error())
		return
	}
	writeAppJSON(w, http.StatusAccepted, map[string]any{
		"task_id": task.ID,
		"status":  task.Status,
	})
}

func (s *HostAPIServer) handleSDKScheduleCancel(w http.ResponseWriter, r *http.Request) {
	name, err := sanitizeSDKID(r.PathValue("name"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	appSock := ""
	if s.mgr != nil {
		appSock = s.mgr.RuntimePathsFor(s.appID).AppSocket
	}
	canceled, cerr := CancelAppSDKScheduleRuns(r.Context(), s.appID, appSock, name)
	if cerr != nil {
		writeAppError(w, http.StatusInternalServerError, cerr.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"canceled": canceled})
}

func loadAppSchedulesFile(sdkBaseDir, appID string) map[string]AppSDKSchedule {
	if cur, ok := globalAppSDKStore.schedules[appID]; ok {
		return cur
	}
	m := make(map[string]AppSDKSchedule)
	p := filepath.Join(sdkBaseDir, "schedules.json")
	if raw, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	globalAppSDKStore.schedules[appID] = m
	return m
}

func saveAppSchedulesFile(sdkBaseDir, appID string, m map[string]AppSDKSchedule) error {
	p := filepath.Join(sdkBaseDir, "schedules.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o640)
}

// SyncAppDeclarativeSchedules upserts integrations.scheduled_tasks from manifest into schedules.json.
func SyncAppDeclarativeSchedules(app *InstalledApp, sdkBaseDir string) error {
	if app == nil || app.Manifest.Integrations == nil {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	globalAppSDKStore.mu.Lock()
	defer globalAppSDKStore.mu.Unlock()
	m := loadAppSchedulesFile(sdkBaseDir, app.ID)
	for _, st := range app.Manifest.Integrations.ScheduledTasks {
		pol, _ := normalizeOverlapPolicy(st.OverlapPolicy)
		prev, exists := m[st.ID]
		if exists && prev.UserModified {
			prev.Action = st.ID
			if prev.OverlapPolicy == "" {
				prev.OverlapPolicy = pol
			}
			prev.UpdatedAt = now
			m[st.ID] = prev
			continue
		}
		createdAt := now
		if exists && prev.CreatedAt != "" {
			createdAt = prev.CreatedAt
		}
		m[st.ID] = AppSDKSchedule{
			Name:          st.ID,
			AppID:         app.ID,
			Cron:          st.Schedule,
			Action:        st.ID,
			OverlapPolicy: pol,
			Enabled:       st.EnabledByDefault,
			Declarative:   true,
			CreatedAt:     createdAt,
			UpdatedAt:     now,
		}
	}
	return saveAppSchedulesFile(sdkBaseDir, app.ID, m)
}

// DisableAppSchedules marks declarative schedules disabled when an app is stopped.
func DisableAppSchedules(appID, sdkBaseDir string) error {
	globalAppSDKStore.mu.Lock()
	defer globalAppSDKStore.mu.Unlock()
	m := loadAppSchedulesFile(sdkBaseDir, appID)
	changed := false
	now := time.Now().UTC().Format(time.RFC3339)
	for k, sc := range m {
		if sc.Declarative && sc.Enabled {
			sc.Enabled = false
			sc.UpdatedAt = now
			m[k] = sc
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return saveAppSchedulesFile(sdkBaseDir, appID, m)
}

// RemoveAppSchedulesAndCancelActive cancels active app tasks and removes schedules on uninstall.
func RemoveAppSchedulesAndCancelActive(ctx context.Context, appID, appSock, sdkBaseDir string) {
	globalAppSDKStore.mu.Lock()
	var active []AppSDKTask
	for tid, t := range globalAppSDKStore.tasks[appID] {
		if t.Status == jobs.StatusQueued || t.Status == jobs.StatusRunning {
			active = append(active, t)
			t.Status = jobs.StatusCancelled
			t.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			globalAppSDKStore.tasks[appID][tid] = t
			mirrorSDKTaskToJobs(t)
		}
	}
	delete(globalAppSDKStore.schedules, appID)
	delete(globalAppSDKStore.tasks, appID)
	globalAppSDKStore.mu.Unlock()
	_ = os.Remove(filepath.Join(sdkBaseDir, "schedules.json"))
	for _, t := range active {
		if appSock != "" {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = InvokeAppTaskCallback(cctx, appSock, t.ID, "cancel")
			cancel()
		}
	}
}

// CancelAppSDKScheduleRuns cancels any active task instances belonging to schedule name.
func CancelAppSDKScheduleRuns(ctx context.Context, appID, appSock, name string) (int, error) {
	globalAppSDKStore.mu.Lock()
	var toCancel []AppSDKTask
	for tid, t := range globalAppSDKStore.tasks[appID] {
		if (t.ScheduleID == name || t.Action == name) && (t.Status == jobs.StatusQueued || t.Status == jobs.StatusRunning) {
			t.Status = jobs.StatusCancelled
			t.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			globalAppSDKStore.tasks[appID][tid] = t
			toCancel = append(toCancel, t)
		}
	}
	globalAppSDKStore.mu.Unlock()
	for _, t := range toCancel {
		mirrorSDKTaskToJobs(t)
		if appSock != "" {
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = InvokeAppTaskCallback(cctx, appSock, t.ID, "cancel")
			cancel()
		}
	}
	return len(toCancel), nil
}

// TriggerAppSDKSchedule executes overlap_policy checks and invokes app.sock callback for a schedule.
func TriggerAppSDKSchedule(ctx context.Context, appID, appSock, sdkBaseDir, name, trigger string) (AppSDKTask, int, error) {
	globalAppSDKStore.mu.Lock()
	m := loadAppSchedulesFile(sdkBaseDir, appID)
	sc, ok := m[name]
	if !ok {
		globalAppSDKStore.mu.Unlock()
		return AppSDKTask{}, http.StatusNotFound, fmt.Errorf("schedule %q not found", name)
	}
	pol, _ := normalizeOverlapPolicy(sc.OverlapPolicy)
	var activeTasks []AppSDKTask
	for _, t := range globalAppSDKStore.tasks[appID] {
		if (t.ScheduleID == name || t.Action == sc.Action) && (t.Status == jobs.StatusQueued || t.Status == jobs.StatusRunning) {
			activeTasks = append(activeTasks, t)
		}
	}
	if len(activeTasks) > 0 && pol == "skip" {
		globalAppSDKStore.mu.Unlock()
		return AppSDKTask{}, http.StatusConflict, fmt.Errorf("schedule %q already running (overlap_policy=skip)", name)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tid := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
	if len(tid) > 64 {
		tid = tid[:64]
	}
	task := AppSDKTask{
		ID:         tid,
		AppID:      appID,
		ScheduleID: name,
		Title:      fmt.Sprintf("%s (%s)", sc.Action, trigger),
		Action:     sc.Action,
		Target:     name,
		OwnerUID:   sc.OwnerUID,
		Status:     jobs.StatusQueued,
		Progress:   0,
		Message:    "Queued by " + trigger,
		CanCancel:  true,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if globalAppSDKStore.tasks[appID] == nil {
		globalAppSDKStore.tasks[appID] = make(map[string]AppSDKTask)
	}
	globalAppSDKStore.tasks[appID][tid] = task
	globalAppSDKStore.mu.Unlock()

	mirrorSDKTaskToJobs(task)

	go func(active []AppSDKTask, newTask AppSDKTask) {
		if len(active) > 0 && pol == "cancel_previous" {
			for _, old := range active {
				if appSock != "" {
					cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = InvokeAppTaskCallback(cctx, appSock, old.ID, "cancel")
					cancel()
				}
				globalAppSDKStore.mu.Lock()
				if cur, ok := globalAppSDKStore.tasks[appID][old.ID]; ok {
					cur.Status = jobs.StatusCancelled
					cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
					globalAppSDKStore.tasks[appID][old.ID] = cur
					mirrorSDKTaskToJobs(cur)
				}
				globalAppSDKStore.mu.Unlock()
			}
		}
		if appSock == "" {
			return
		}
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := InvokeAppTaskCallback(cctx, appSock, newTask.ID, "run"); err != nil {
			globalAppSDKStore.mu.Lock()
			if cur, ok := globalAppSDKStore.tasks[appID][newTask.ID]; ok {
				cur.Status = jobs.StatusFailed
				cur.Error = err.Error()
				cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				globalAppSDKStore.tasks[appID][newTask.ID] = cur
				mirrorSDKTaskToJobs(cur)
			}
			globalAppSDKStore.mu.Unlock()
		}
	}(activeTasks, task)

	return task, http.StatusAccepted, nil
}

func (s *HostAPIServer) handleSDKScheduleDelete(w http.ResponseWriter, r *http.Request) {
	name, err := sanitizeSDKID(r.PathValue("name"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	globalAppSDKStore.mu.Lock()
	m := s.loadSchedulesLocked()
	if _, ok := m[name]; !ok {
		globalAppSDKStore.mu.Unlock()
		writeAppError(w, http.StatusNotFound, "schedule not found")
		return
	}
	delete(m, name)
	saveErr := s.saveSchedulesLocked(m)
	globalAppSDKStore.mu.Unlock()

	if saveErr != nil {
		writeAppError(w, http.StatusInternalServerError, saveErr.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
