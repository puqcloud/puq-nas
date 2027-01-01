// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

// DefaultJobsSocket is the Unix domain socket exposed by puqnas-jobs.
const DefaultJobsSocket = "/run/puqnas/sockets/jobs.sock"

// Server exposes internal and gateway-proxied job queue HTTP APIs over UDS.
type Server struct {
	queue        *Queue
	scheduler    *Scheduler
	systemClient *runtime.SystemClient
	httpServer   *http.Server
	startedAt    time.Time
}

// NewServer constructs an HTTP server backed by queue and systemClient for session verification.
func NewServer(queue *Queue, systemSock string) *Server {
	return NewServerWithScheduler(queue, nil, systemSock)
}

// NewServerWithScheduler constructs an HTTP server with both the background job queue and Task Scheduler.
func NewServerWithScheduler(queue *Queue, scheduler *Scheduler, systemSock string) *Server {
	s := &Server{
		queue:     queue,
		scheduler: scheduler,
		startedAt: time.Now().UTC(),
	}
	if systemSock != "" {
		s.systemClient = runtime.NewSystemClient(systemSock)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /api/v1/jobs", s.handleList)
	mux.HandleFunc("POST /api/v1/jobs", s.handlePublicEnqueue)
	mux.HandleFunc("POST /api/v1/jobs/clear", s.handleClearFinished)
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.handleGet)
	mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", s.handleCancel)
	mux.HandleFunc("POST /internal/v1/jobs/enqueue", s.handleInternalEnqueue)
	mux.HandleFunc("POST /internal/v1/jobs/mirror", s.handleInternalMirror)
	mux.HandleFunc("DELETE /internal/v1/jobs/mirror/{id}", s.handleInternalMirrorDelete)
	mux.HandleFunc("GET /internal/v1/jobs/active", s.handleInternalActive)

	// Task Scheduler routes (proxied via /api/v1/jobs/ in gateway)
	mux.HandleFunc("GET /api/v1/jobs/tasks", s.handleTasksList)
	mux.HandleFunc("POST /api/v1/jobs/tasks", s.handleTasksCreate)
	mux.HandleFunc("POST /api/v1/jobs/tasks/batch", s.handleTasksBatch)
	mux.HandleFunc("PUT /api/v1/jobs/tasks/{id}", s.handleTasksUpdate)
	mux.HandleFunc("DELETE /api/v1/jobs/tasks/{id}", s.handleTasksDelete)
	mux.HandleFunc("POST /api/v1/jobs/tasks/{id}/run", s.handleTasksRun)
	mux.HandleFunc("GET /api/v1/jobs/tasks/{id}/results", s.handleTasksResults)
	mux.HandleFunc("DELETE /api/v1/jobs/tasks/{id}/results", s.handleTasksResultsClear)
	mux.HandleFunc("GET /api/v1/jobs/scheduler/settings", s.handleSchedulerSettingsGet)
	mux.HandleFunc("PUT /api/v1/jobs/scheduler/settings", s.handleSchedulerSettingsPut)
	mux.HandleFunc("POST /internal/v1/jobs/trigger/shutdown", s.handleInternalTriggerShutdown)

	s.httpServer = &http.Server{
		Handler:           svc.RequestIDMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	return s
}

// Handler returns the HTTP handler for unit testing.
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Serve serves HTTP requests on listener ln until Shutdown is called.
func (s *Server) Serve(ln net.Listener) error {
	return s.httpServer.Serve(ln)
}

// Shutdown gracefully stops the HTTP server, job queue, and task scheduler.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.httpServer.Shutdown(ctx)
	if s.scheduler != nil {
		s.scheduler.Close()
	}
	s.queue.Close()
	return err
}

func (s *Server) requireSessionInfo(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool) (runtime.ValidatedSession, bool) {
	if s.systemClient == nil {
		return runtime.ValidatedSession{Authenticated: true, Username: "admin", Role: "admin", IsAdmin: true}, true
	}
	tok := readSessionCookieOrHeader(r)
	var vs runtime.ValidatedSession
	if tok == "" {
		if peerVS, ok := runtime.ValidatedSessionFromProxyHeaders(r); ok {
			vs = peerVS
		} else {
			vs = s.systemClient.ValidateSessionInfo(tok)
		}
	} else {
		vs = s.systemClient.ValidateSessionInfo(tok)
	}
	if !vs.Authenticated {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return runtime.ValidatedSession{}, false
	}
	if requirePasswordChanged && vs.MustChangePassword {
		writeErr(w, http.StatusForbidden, "change default admin password before modifying system configuration")
		return runtime.ValidatedSession{}, false
	}
	return vs, true
}

func (s *Server) requireAdminAuth(w http.ResponseWriter, r *http.Request) bool {
	vs, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return false
	}
	if !vs.IsAdmin {
		writeErr(w, http.StatusForbidden, "administrator privileges required")
		return false
	}
	return true
}

func (s *Server) requireStorageOrControlAuth(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool) bool {
	vs, ok := s.requireSessionInfo(w, r, requirePasswordChanged)
	if !ok {
		return false
	}
	if !vs.HasAnyApp(runtime.AppStorageManager, runtime.AppControlPanel) {
		writeErr(w, http.StatusForbidden, "insufficient application permissions")
		return false
	}
	return true
}

func readSessionCookieOrHeader(r *http.Request) string {
	if c, err := r.Cookie("puqnas_session"); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	return strings.TrimSpace(r.Header.Get("X-Session-Token"))
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	svc.WriteJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	info := version.Current()
	queued, running := s.queue.Counts()
	svc.WriteJSON(w, http.StatusOK, svc.HealthPayload{
		Status:    "ok",
		Service:   "jobs",
		Version:   info.OSVersion,
		Commit:    info.Commit,
		UptimeSec: int64(time.Since(s.startedAt).Seconds()),
		Detail:    fmt.Sprintf("queued=%d running=%d", queued, running),
	})
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	vs, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	if !vs.IsAdmin && !vs.HasAnyApp(
		runtime.AppStorageManager,
		runtime.AppControlPanel,
		runtime.AppFileManager,
		runtime.AppContainerManager,
		runtime.AppVirtualMachineManager,
		runtime.AppAppCenter,
	) {
		writeErr(w, http.StatusForbidden, "insufficient application permissions")
		return
	}
	statusFilter := r.URL.Query().Get("status")
	zoneFilter := r.URL.Query().Get("zone")
	items := s.queue.ListByZoneForUser(statusFilter, zoneFilter, vs.Username, vs.UID, vs.IsAdmin)
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"jobs": items,
	})
}

func (s *Server) handleInternalMirror(w http.ResponseWriter, r *http.Request) {
	var job Job
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&job); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if strings.TrimSpace(job.ID) == "" {
		writeErr(w, http.StatusBadRequest, "job id is required")
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{"job": s.queue.UpsertMirroredJob(job)})
}

func (s *Server) handleInternalMirrorDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "job id is required")
		return
	}
	removed := s.queue.RemoveMirroredJob(id)
	svc.WriteJSON(w, http.StatusOK, map[string]any{"deleted": removed})
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	vs, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	if !vs.IsAdmin && !vs.HasAnyApp(
		runtime.AppStorageManager,
		runtime.AppControlPanel,
		runtime.AppFileManager,
		runtime.AppContainerManager,
		runtime.AppVirtualMachineManager,
		runtime.AppAppCenter,
	) {
		writeErr(w, http.StatusForbidden, "insufficient application permissions")
		return
	}
	id := r.PathValue("id")
	job, ok := s.queue.Get(id)
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("job %q not found", id))
		return
	}
	if !vs.IsAdmin && !JobBelongsToUser(job, vs.Username, vs.UID) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("job %q not found", id))
		return
	}
	svc.WriteJSON(w, http.StatusOK, job)
}

func (s *Server) handleClearFinished(w http.ResponseWriter, r *http.Request) {
	vs, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	if !vs.IsAdmin && !vs.HasAnyApp(
		runtime.AppStorageManager,
		runtime.AppControlPanel,
		runtime.AppFileManager,
		runtime.AppContainerManager,
		runtime.AppVirtualMachineManager,
		runtime.AppAppCenter,
	) {
		writeErr(w, http.StatusForbidden, "insufficient application permissions")
		return
	}
	var req struct {
		Zone string `json:"zone"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	}
	if req.Zone == "" {
		req.Zone = r.URL.Query().Get("zone")
	}
	cleared := s.queue.ClearFinishedForUser(req.Zone, vs.Username, vs.UID, vs.IsAdmin)
	svc.WriteJSON(w, http.StatusOK, map[string]any{"cleared": cleared})
}

func (s *Server) requireScheduler(w http.ResponseWriter) bool {
	if s.scheduler == nil {
		writeErr(w, http.StatusServiceUnavailable, "task scheduler unavailable")
		return false
	}
	return true
}

func (s *Server) handleTasksList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	tasks, settings, err := s.scheduler.ListTasks()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"tasks":    tasks,
		"settings": settings,
	})
}

func (s *Server) handleTasksCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	var req ScheduledTask
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	created, err := s.scheduler.CreateTask(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusCreated, map[string]any{"task": created})
}

func (s *Server) handleTasksUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	var req ScheduledTask
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	updated, err := s.scheduler.UpdateTask(r.PathValue("id"), req)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeErr(w, status, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{"task": updated})
}

func (s *Server) handleTasksDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.scheduler.DeleteTask(id); err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "currently running") {
			status = http.StatusConflict
		}
		writeErr(w, status, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleTasksBatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	var req struct {
		Enabled map[string]bool `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.scheduler.BatchUpdateEnabled(req.Enabled); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	tasks, settings, err := s.scheduler.ListTasks()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"tasks":    tasks,
		"settings": settings,
	})
}

func (s *Server) handleTasksRun(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	id := r.PathValue("id")
	if strings.EqualFold(r.URL.Query().Get("sync"), "true") || r.URL.Query().Get("sync") == "1" {
		res, err := s.scheduler.RunTaskSync(r.Context(), id, "manual")
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			} else if strings.Contains(err.Error(), "already running") {
				status = http.StatusConflict
			}
			writeErr(w, status, err.Error())
			return
		}
		svc.WriteJSON(w, http.StatusOK, map[string]any{"result": res})
		return
	}
	if err := s.scheduler.RunTaskNow(id); err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "already running") {
			status = http.StatusConflict
		}
		writeErr(w, status, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status":  "started",
		"task_id": id,
	})
}

func (s *Server) handleTasksResults(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	runs, err := s.scheduler.GetResults(r.PathValue("id"))
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeErr(w, status, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{"results": runs})
}

func (s *Server) handleTasksResultsClear(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	if err := s.scheduler.ClearResults(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]bool{"cleared": true})
}

func (s *Server) handleSchedulerSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	st, err := s.scheduler.GetSettings()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleSchedulerSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminAuth(w, r) || !s.requireScheduler(w) {
		return
	}
	var req SchedulerSettings
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	st, err := s.scheduler.UpdateSettings(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleInternalTriggerShutdown(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		svc.WriteJSON(w, http.StatusOK, map[string]any{"results": []any{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 14*time.Second)
	defer cancel()
	results := s.scheduler.RunTriggeredEvent(ctx, TriggerEventShutdown)
	svc.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handlePublicEnqueue(w http.ResponseWriter, r *http.Request) {
	if !s.requireStorageOrControlAuth(w, r, true) {
		return
	}
	s.enqueueFromBody(w, r)
}

func (s *Server) handleInternalEnqueue(w http.ResponseWriter, r *http.Request) {
	s.enqueueFromBody(w, r)
}

// IsSupportedJobType reports whether t is a known job type accepted by the jobs queue.
func IsSupportedJobType(t string) bool {
	switch strings.TrimSpace(t) {
	case "noop", "auto_replace", "pool_scrub", "volume_scrub", "volume_defrag", "pool_repair", "cache_repair",
		"recycle_bin_cleanup", "file_service_control", "log_rotation", "data_scrubbing", "volume_defrag_all", "btrfs_balance", "ssd_trim", "system_gc":
		return true
	default:
		return false
	}
}

func (s *Server) enqueueFromBody(w http.ResponseWriter, r *http.Request) {
	var req EnqueueRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if !IsSupportedJobType(req.Type) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported job type %q", req.Type))
		return
	}
	job, dedup, err := s.queue.Enqueue(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	status := http.StatusAccepted
	if dedup {
		status = http.StatusOK
	}
	svc.WriteJSON(w, status, map[string]any{
		"job":          job,
		"deduplicated": dedup,
	})
}

func (s *Server) handleInternalActive(w http.ResponseWriter, _ *http.Request) {
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"jobs": s.queue.Active(),
	})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	vs, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	if !vs.IsAdmin && !vs.HasAnyApp(
		runtime.AppStorageManager,
		runtime.AppControlPanel,
		runtime.AppFileManager,
		runtime.AppContainerManager,
		runtime.AppVirtualMachineManager,
		runtime.AppAppCenter,
	) {
		writeErr(w, http.StatusForbidden, "insufficient application permissions")
		return
	}
	id := r.PathValue("id")
	existing, exists := s.queue.Get(id)
	if !exists {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("%v: %s", ErrJobNotFound, id))
		return
	}
	if !vs.IsAdmin && !JobBelongsToUser(existing, vs.Username, vs.UID) {
		writeErr(w, http.StatusForbidden, "insufficient permissions for job")
		return
	}
	job, err := s.queue.Cancel(id)
	if err != nil {
		if errors.Is(err, ErrJobNotFound) {
			mj := existing
			sock := ""
			cancelPath := ""
			if mj.Zone == ZoneVMM || mj.Service == "vm" {
				sock = "/run/puqnas/sockets/vm.sock"
				cancelPath = "http://unix/api/v1/vms/operations/" + id + "/cancel"
			} else if mj.Zone == ZoneContainers || mj.Service == "apps" {
				sock = "/run/puqnas/sockets/apps.sock"
				cancelPath = "http://unix/api/v1/docker/operations/" + id + "/cancel"
			}
			if sock != "" && cancelPath != "" {
				req, rerr := http.NewRequestWithContext(r.Context(), http.MethodPost, cancelPath, nil)
				if rerr == nil {
					req.Header.Set("X-Puq-Auth-User", vs.Username)
					req.Header.Set("X-Puq-Auth-Role", vs.Role)
					if res, derr := svc.SharedUnixHTTPClient(sock, 5*time.Second).Do(req); derr == nil && res != nil {
						_ = res.Body.Close()
					}
				}
			}
			mj.Status = StatusCancelled
			mj.Phase = "Cancelled"
			mj.FinishedAt = time.Now().UTC().Format(time.RFC3339)
			mj.UpdatedAt = mj.FinishedAt
			svc.WriteJSON(w, http.StatusOK, s.queue.UpsertMirroredJob(mj))
			return
		}
		switch {
		case errors.Is(err, ErrJobNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, ErrNotCancellable):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	svc.WriteJSON(w, http.StatusOK, job)
}
