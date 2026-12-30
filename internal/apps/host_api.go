// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/backupprovider"
	"github.com/puqcloud/puq-nas/internal/docker"
)

// HostAPIServer serves /internal/app-api/v1/* over a per-app host.sock with Bearer token & permission checks.
type HostAPIServer struct {
	appID      string
	token      string
	perms      map[string]bool
	listenSock string
	mgr        *Manager
	srv        *http.Server
	ln         net.Listener
}

// NewHostAPIServer constructs a HostAPIServer for a deployed app.
func NewHostAPIServer(appID, token string, permissions []string, listenSock string, mgr *Manager) *HostAPIServer {
	permSet := make(map[string]bool, len(permissions))
	for _, p := range permissions {
		permSet[p] = true
	}
	return &HostAPIServer{
		appID:      appID,
		token:      token,
		perms:      permSet,
		listenSock: listenSock,
		mgr:        mgr,
	}
}

// Start listens on host.sock.
func (s *HostAPIServer) Start() error {
	if err := os.MkdirAll(filepath.Dir(s.listenSock), 0o755); err != nil {
		return err
	}
	_ = os.Remove(s.listenSock)
	ln, err := net.Listen("unix", s.listenSock)
	if err != nil {
		return err
	}
	_ = os.Chmod(s.listenSock, 0o660)
	s.ln = ln
	s.srv = &http.Server{
		Handler:           s.buildMux(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = s.srv.Serve(ln)
	}()
	return nil
}

// Stop shuts down host.sock.
func (s *HostAPIServer) Stop(ctx context.Context) error {
	var err error
	if s.srv != nil {
		err = s.srv.Shutdown(ctx)
	} else if s.ln != nil {
		err = s.ln.Close()
	}
	_ = os.Remove(s.listenSock)
	return err
}

func (s *HostAPIServer) buildMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/app-api/v1/tray/invalidate", s.withAuth("desktop.tray", s.handleTrayInvalidate))
	mux.HandleFunc("POST /internal/app-api/v1/notifications", s.withAuth("notifications.send", s.handleNotification))
	mux.HandleFunc("GET /internal/app-api/v1/users/current", s.withAuth("users.read", s.handleCurrentUser))
	mux.HandleFunc("GET /internal/app-api/v1/users/{uid}/mounts", s.withAuth("shares.read", s.handleUserMounts))
	mux.HandleFunc("GET /internal/app-api/v1/storage/status", s.withAuth("nas.storage.read", s.handleStorageStatus))
	mux.HandleFunc("POST /internal/app-api/v1/display/switch", s.withAuth("hardware.display", s.handleDisplaySwitch))
	mux.HandleFunc("GET /internal/app-api/v1/instances", s.withAuth("instances.manage", s.handleInstancesList))
	mux.HandleFunc("POST /internal/app-api/v1/instances/{username}/start", s.withAuth("instances.manage", s.handleInstanceStart))
	mux.HandleFunc("POST /internal/app-api/v1/instances/{username}/stop", s.withAuth("instances.manage", s.handleInstanceStop))
	mux.HandleFunc("POST /internal/app-api/v1/instances/{username}/restart", s.withAuth("instances.manage", s.handleInstanceRestart))
	mux.HandleFunc("DELETE /internal/app-api/v1/instances/{username}", s.withAuth("instances.manage", s.handleInstanceDelete))
	mux.HandleFunc("POST /internal/app-api/v1/instances-restart-all", s.withAuth("instances.manage", s.handleInstancesRestartAll))
	mux.HandleFunc("PUT /internal/app-api/v1/instance-policy", s.withAuth("instances.manage", s.handleInstancePolicy))
	mux.HandleFunc("GET /internal/app-api/v1/tasks", s.withAuth("scheduler.manage", s.handleSDKTasksList))
	mux.HandleFunc("POST /internal/app-api/v1/tasks", s.withAuth("scheduler.manage", s.handleSDKTaskUpsert))
	mux.HandleFunc("PATCH /internal/app-api/v1/tasks/{id}", s.withAuth("scheduler.manage", s.handleSDKTaskPatch))
	mux.HandleFunc("POST /internal/app-api/v1/tasks/{id}/cancel", s.withAuth("scheduler.manage", s.handleSDKTaskCancel))
	mux.HandleFunc("POST /internal/app-api/v1/tasks/{id}/log", s.withAuth("scheduler.manage", s.handleSDKTaskLog))
	mux.HandleFunc("GET /internal/app-api/v1/schedules", s.withAuth("scheduler.manage", s.handleSDKSchedulesList))
	mux.HandleFunc("PUT /internal/app-api/v1/schedules/{name}", s.withAuth("scheduler.manage", s.handleSDKSchedulePut))
	mux.HandleFunc("DELETE /internal/app-api/v1/schedules/{name}", s.withAuth("scheduler.manage", s.handleSDKScheduleDelete))
	mux.HandleFunc("POST /internal/app-api/v1/schedules/{name}/run", s.withAuth("scheduler.manage", s.handleSDKScheduleRun))
	mux.HandleFunc("POST /internal/app-api/v1/schedules/{name}/cancel", s.withAuth("scheduler.manage", s.handleSDKScheduleCancel))
	if s.mgr != nil {
		bpHandler := backupprovider.NewHandler(s.mgr.BackupProviderService(), backupprovider.ModeHostSock)
		mux.Handle("/internal/app-api/v1/backup-provider/", s.withAuth("backup.provider", bpHandler.ServeHTTP))
	}
	return mux
}

func (s *HostAPIServer) withAuth(requiredPerm string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			writeAppError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		tok := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
			writeAppError(w, http.StatusUnauthorized, "invalid app token")
			return
		}
		if requiredPerm != "" && !s.perms[requiredPerm] {
			writeAppError(w, http.StatusForbidden, fmt.Sprintf("missing manifest permission %q", requiredPerm))
			return
		}
		next(w, r)
	}
}

func (s *HostAPIServer) handleTrayInvalidate(w http.ResponseWriter, _ *http.Request) {
	s.mgr.InvalidateTrayCache(s.appID)
	s.mgr.PublishEvent("apps.tray.updated", map[string]string{"app_id": s.appID})
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *HostAPIServer) handleNotification(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title   string            `json:"title"`
		Message string            `json:"message"`
		Details string            `json:"details"`
		Level   string            `json:"level"`
		Meta    map[string]string `json:"meta,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid notification payload")
		return
	}
	if strings.TrimSpace(body.Title) == "" {
		body.Title = s.appID
	}
	if strings.TrimSpace(body.Message) == "" {
		writeAppError(w, http.StatusBadRequest, "message is required")
		return
	}
	if body.Level == "" {
		body.Level = "info"
	}
	if err := s.mgr.SendAppNotification(r.Context(), s.appID, body.Level, body.Title, body.Message, body.Details, body.Meta); err != nil {
		writeAppError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"sent": true})
}

func (s *HostAPIServer) handleCurrentUser(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	writeAppJSON(w, http.StatusOK, map[string]any{
		"uid":      uid,
		"app_id":   s.appID,
		"language": s.mgr.ResolveLanguage(uid),
	})
}

func (s *HostAPIServer) handleUserMounts(w http.ResponseWriter, r *http.Request) {
	writeAppJSON(w, http.StatusOK, map[string]any{
		"uid":    r.PathValue("uid"),
		"mounts": []any{},
	})
}

func (s *HostAPIServer) handleStorageStatus(w http.ResponseWriter, r *http.Request) {
	locs, err := s.mgr.FetchStorageLocations(r.Context())
	if err != nil {
		writeAppError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, locs)
}

func (s *HostAPIServer) handleDisplaySwitch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Connector string `json:"connector"`
		Mode      string `json:"mode"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
	res, err := s.mgr.SwitchAppDisplay(s.appID, body.Connector, body.Mode)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *HostAPIServer) handleInstancesList(w http.ResponseWriter, r *http.Request) {
	list, idleMins, err := s.mgr.ListUserInstances(r.Context(), s.appID)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"instances":          list,
		"idle_sleep_minutes": idleMins,
	})
}

func (s *HostAPIServer) handleInstanceStart(w http.ResponseWriter, r *http.Request) {
	if _, err := s.mgr.EnsureUserInstanceRunning(r.Context(), s.appID, r.PathValue("username")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"started": true})
}

func (s *HostAPIServer) handleInstanceStop(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.StopUserInstance(r.Context(), s.appID, r.PathValue("username"), false); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"stopped": true})
}

func (s *HostAPIServer) handleInstanceRestart(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RestartUserInstance(r.Context(), s.appID, r.PathValue("username")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"restarted": true})
}

func (s *HostAPIServer) handleInstanceDelete(w http.ResponseWriter, r *http.Request) {
	del := r.URL.Query().Get("delete_data") == "true" || r.URL.Query().Get("delete_data") == "1"
	if err := s.mgr.StopUserInstance(r.Context(), s.appID, r.PathValue("username"), del); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true, "delete_data": del})
}

func (s *HostAPIServer) handleInstancesRestartAll(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RestartAllUserInstances(r.Context(), s.appID); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"restarted_all": true})
}

func (s *HostAPIServer) handleInstancePolicy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IdleSleepMinutes int `json:"idle_sleep_minutes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid policy payload")
		return
	}
	mins, err := s.mgr.UpdateInstancePolicy(r.Context(), s.appID, body.IdleSleepMinutes)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"idle_sleep_minutes": mins})
}

// AppSocketClient queries /_puq/v1/* on an app's primary_service app.sock.
type AppSocketClient struct {
	sock string
	http *http.Client
}

// NewAppSocketClient returns an AppSocketClient for app.sock.
func NewAppSocketClient(appSock string) *AppSocketClient {
	return &AppSocketClient{
		sock: appSock,
		http: docker.NewUnixClient(appSock, 5*time.Second),
	}
}

// Health checks GET /_puq/v1/health.
func (c *AppSocketClient) Health(ctx context.Context) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/_puq/v1/health", nil)
	if err != nil {
		return false, err.Error()
	}
	res, err := c.http.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("HTTP %d", res.StatusCode)
	}
	return true, "ok"
}

// SendEvent posts an event to POST /_puq/v1/events.
func (c *AppSocketClient) SendEvent(ctx context.Context, evType string, payload map[string]any) error {
	raw, _ := json.Marshal(map[string]any{
		"type":      evType,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"payload":   payload,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/_puq/v1/events", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		return fmt.Errorf("app event returned HTTP %d", res.StatusCode)
	}
	return nil
}
