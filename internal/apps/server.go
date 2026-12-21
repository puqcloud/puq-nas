// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

// Server exposes the puqnas-apps UDS HTTP API (/healthz, /api/v1/apps*, /app/{id}*).
type Server struct {
	mgr             *Manager
	startedAt       time.Time
	mux             *http.ServeMux
	proxyMu         sync.Mutex
	proxyTransports map[string]*http.Transport
	startupMu       sync.Mutex
	startupActive   bool
	startupPhase    string
}

// NewServer constructs an apps HTTP Server.
func NewServer(mgr *Manager) *Server {
	s := &Server{
		mgr:             mgr,
		startedAt:       time.Now().UTC(),
		mux:             http.NewServeMux(),
		proxyTransports: make(map[string]*http.Transport),
	}
	s.routes()
	return s
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	return svc.RequestIDMiddleware(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /api/v1/apps/engine", s.handleEngineGet)
	s.mux.HandleFunc("PUT /api/v1/apps/engine", s.handleEnginePut)
	s.mux.HandleFunc("GET /api/v1/apps/seeds", s.handleSeedsList)
	s.mux.HandleFunc("GET /api/v1/apps/catalog", s.handleCatalogList)
	s.mux.HandleFunc("GET /api/v1/apps/catalog/{id}/icon", s.handleCatalogIcon)
	s.mux.HandleFunc("GET /api/v1/apps/settings", s.handleSettingsGet)
	s.mux.HandleFunc("PUT /api/v1/apps/settings", s.handleSettingsPut)
	s.mux.HandleFunc("GET /api/v1/apps/images", s.handleImagesList)
	s.mux.HandleFunc("POST /api/v1/apps/images/prune", s.handleImagesPrune)
	s.mux.HandleFunc("DELETE /api/v1/apps/images/{id}", s.handleImageDelete)
	s.mux.HandleFunc("GET /api/v1/apps/gpus", s.handleAppsGPUsList)
	s.mux.HandleFunc("POST /api/v1/apps/inspect", s.handleAppInspect)
	s.mux.HandleFunc("GET /api/v1/apps/operations", s.handleAppOperationsList)
	s.mux.HandleFunc("GET /api/v1/apps", s.handleAppsList)
	s.mux.HandleFunc("POST /api/v1/apps/install", s.handleAppInstall)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/operation", s.handleAppOperationGet)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/icon", s.handleAppIcon)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/preferences", s.handleAppPreferences)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/start", s.handleAppStart)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/stop", s.handleAppStop)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/restart", s.handleAppRestart)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/repair", s.handleAppRepair)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/ports", s.handleAppPorts)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/gpus", s.handleAppGPUsPut)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/instances", s.handleAppInstancesList)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances/{username}/start", s.handleAppInstanceStart)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances/{username}/stop", s.handleAppInstanceStop)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances/{username}/restart", s.handleAppInstanceRestart)
	s.mux.HandleFunc("DELETE /api/v1/apps/{id}/instances/{username}", s.handleAppInstanceDelete)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances-restart-all", s.handleAppInstancesRestartAll)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/instance-policy", s.handleAppInstancePolicy)
	s.mux.HandleFunc("DELETE /api/v1/apps/{id}", s.handleAppUninstall)

	s.mux.HandleFunc("POST /internal/v1/engine/quiesce", s.handleInternalEngineQuiesce)
	s.mux.HandleFunc("POST /internal/v1/engine/reconcile", s.handleInternalEngineReconcile)
	s.mux.HandleFunc("GET /internal/v1/engine/startup-status", s.handleInternalStartupStatus)
	s.mux.HandleFunc("POST /internal/v1/apps/images/prune", s.handleInternalImagesPrune)
	s.mux.HandleFunc("DELETE /internal/v1/apps/users/{username}", s.handleInternalUserDelete)

	s.mux.HandleFunc("/app/{id}", s.handleAppProxy)
	s.mux.HandleFunc("/app/{id}/", s.handleAppProxy)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	info := version.Current()
	writeAppJSON(w, http.StatusOK, svc.HealthPayload{
		Status:    "ok",
		Service:   "apps",
		Version:   info.OSVersion,
		Commit:    info.Commit,
		UptimeSec: int64(time.Since(s.startedAt).Seconds()),
		Detail:    "apps ready",
	})
}

func (s *Server) handleEngineGet(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, s.mgr.EngineOverview(r.Context()))
}

func (s *Server) handleEnginePut(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		VolumeID string `json:"volume_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.VolumeID) == "" {
		writeAppError(w, http.StatusBadRequest, "volume_id is required")
		return
	}
	st, err := s.mgr.ConfigureEngineVolume(r.Context(), body.VolumeID)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, st)
}

func (s *Server) handleSeedsList(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"seeds": s.mgr.ListSeeds()})
}

func (s *Server) handleCatalogList(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"packages": s.mgr.ListCatalog(r.Context())})
}

func (s *Server) handleCatalogIcon(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	data, mediaType, err := s.mgr.GetCatalogIcon(r.PathValue("id"), r.URL.Query().Get("window"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "icon not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func (s *Server) handleAppIcon(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	data, mediaType, err := s.mgr.GetAppIcon(r.PathValue("id"), r.URL.Query().Get("window"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "icon not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func writeIconResponse(w http.ResponseWriter, data []byte, mediaType string) {
	if mediaType == "" {
		mediaType = "image/svg+xml"
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, s.mgr.GetSettings())
}

func (s *Server) handleSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var cfg AppsConfig
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&cfg); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid settings payload")
		return
	}
	updated, err := s.mgr.UpdateSettings(cfg)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, updated)
}

func (s *Server) handleAppInspect(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
		return
	}
	file, _, err := r.FormFile("package")
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "package file is required")
		return
	}
	defer func() { _ = file.Close() }()
	archiveBytes, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "failed to read package file")
		return
	}
	info, err := s.mgr.InspectArchive(archiveBytes)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, info)
}

func (s *Server) handleAppPreferences(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		WindowOpenModes map[string]string `json:"window_open_modes"`
		AutoUpdateMode  string            `json:"auto_update_mode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid preferences payload")
		return
	}
	app, err := s.mgr.UpdateAppPreferences(r.Context(), r.PathValue("id"), body.WindowOpenModes, body.AutoUpdateMode)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleInternalEngineQuiesce(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.QuiesceEngine(r.Context()); err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"quiesced": true})
}

func (s *Server) handleInternalEngineReconcile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		VolumeID string `json:"volume_id"`
		Detached bool   `json:"detached"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
	}
	if err := s.mgr.ReconcileEngineFromLocations(r.Context(), body.VolumeID, body.Detached); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"reconciled": true})
}

func (s *Server) handleInternalUserDelete(w http.ResponseWriter, r *http.Request) {
	s.mgr.PurgeDeletedNASUser(r.Context(), r.PathValue("username"))
	writeAppJSON(w, http.StatusOK, map[string]any{"purged": true})
}

func (s *Server) handleImagesList(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ov, err := s.mgr.ListAppImages(r.Context())
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, ov)
}

func (s *Server) handleImageDelete(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if err := s.mgr.DeleteAppImage(r.Context(), r.PathValue("id")); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrImageInUse) {
			status = http.StatusConflict
		}
		writeAppError(w, status, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleImagesPrune(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	res, err := s.mgr.PruneUnusedAppImages(r.Context())
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleInternalImagesPrune(w http.ResponseWriter, r *http.Request) {
	res, err := s.mgr.PruneUnusedAppImages(r.Context())
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleAppInstancesList(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	list, idleMins, err := s.mgr.ListUserInstances(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"instances":          list,
		"idle_sleep_minutes": idleMins,
	})
}

func (s *Server) handleAppInstanceStart(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if _, err := s.mgr.EnsureUserInstanceRunning(r.Context(), r.PathValue("id"), r.PathValue("username")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"started": true})
}

func (s *Server) handleAppInstanceStop(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if err := s.mgr.StopUserInstance(r.Context(), r.PathValue("id"), r.PathValue("username"), false); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"stopped": true})
}

func (s *Server) handleAppInstanceRestart(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if err := s.mgr.RestartUserInstance(r.Context(), r.PathValue("id"), r.PathValue("username")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"restarted": true})
}

func (s *Server) handleAppInstanceDelete(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	del := r.URL.Query().Get("delete_data") == "true" || r.URL.Query().Get("delete_data") == "1"
	if err := s.mgr.StopUserInstance(r.Context(), r.PathValue("id"), r.PathValue("username"), del); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true, "delete_data": del})
}

func (s *Server) handleAppInstancesRestartAll(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if err := s.mgr.RestartAllUserInstances(r.Context(), r.PathValue("id")); err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"restarted_all": true})
}

func (s *Server) handleAppInstancePolicy(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		IdleSleepMinutes int `json:"idle_sleep_minutes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid policy payload")
		return
	}
	mins, err := s.mgr.UpdateInstancePolicy(r.Context(), r.PathValue("id"), body.IdleSleepMinutes)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"idle_sleep_minutes": mins})
}

func (s *Server) handleAppsGPUsList(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"gpus": s.mgr.ListAvailableGPUs(r.Context())})
}

func (s *Server) handleAppGPUsPut(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		GPUs []string `json:"gpus"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid GPU assignment payload")
		return
	}
	view, err := s.mgr.UpdateAppGPUs(r.Context(), r.PathValue("id"), body.GPUs)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrAppNotFound) {
			status = http.StatusNotFound
		}
		writeAppError(w, status, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, view)
}

func (s *Server) handleAppOperationsList(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"operations": s.mgr.ListOperationProgress()})
}

func (s *Server) handleAppOperationGet(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	op, ok := s.mgr.GetOperationProgress(r.PathValue("id"))
	if !ok {
		writeAppError(w, http.StatusNotFound, "operation not found")
		return
	}
	writeAppJSON(w, http.StatusOK, op)
}

func (s *Server) handleAppsList(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"apps": s.mgr.ListInstalled(r.Context())})
}

func (s *Server) handleAppInstall(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	actor := r.Header.Get("X-PUQ-User")
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeAppError(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
			return
		}
		file, _, err := r.FormFile("package")
		if err != nil {
			writeAppError(w, http.StatusBadRequest, "package file is required")
			return
		}
		defer func() { _ = file.Close() }()
		archiveBytes, err := io.ReadAll(io.LimitReader(file, 32<<20))
		if err != nil {
			writeAppError(w, http.StatusBadRequest, "failed to read package file")
			return
		}
		var req InstallRequest
		if meta := r.FormValue("options"); meta != "" {
			_ = json.Unmarshal([]byte(meta), &req)
		}
		app, err := s.mgr.InstallArchive(r.Context(), archiveBytes, actor, req)
		if err != nil {
			writeAppError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAppJSON(w, http.StatusCreated, app)
		return
	}

	var req InstallRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid install request")
		return
	}
	if strings.TrimSpace(req.SeedID) == "" {
		writeAppError(w, http.StatusBadRequest, "seed_id or multipart package is required")
		return
	}
	app, err := s.mgr.InstallSeedApp(r.Context(), req.SeedID, actor, req)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusCreated, app)
}

func (s *Server) handleAppStart(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	app, err := s.mgr.StartApp(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppStop(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	app, err := s.mgr.StopApp(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppRestart(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	app, err := s.mgr.RestartApp(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppRepair(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	app, err := s.mgr.RepairApp(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppPorts(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		Ports map[string]int `json:"ports"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid ports payload")
		return
	}
	app, err := s.mgr.UpdateAppPorts(r.Context(), r.PathValue("id"), body.Ports)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppUninstall(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	deleteData := r.URL.Query().Get("delete_data") == "true" || r.URL.Query().Get("delete_data") == "1"
	if err := s.mgr.UninstallApp(r.Context(), r.PathValue("id"), deleteData); err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"uninstalled": true, "delete_data": deleteData})
}

func writeAppServiceError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, ErrAppNotFound) {
		status = http.StatusNotFound
	}
	writeAppError(w, status, err.Error())
}

func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return false
	}
	if r.Header.Get("X-PUQ-Is-Admin") != "true" {
		writeAppError(w, http.StatusForbidden, "administrator privileges required")
		return false
	}
	return true
}

func requireAppCenterOrAdmin(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return false
	}
	return true
}

// SetStartupStatus updates the live bootstrap status reported to puqnas-system during Stage 2 startup.
func (s *Server) SetStartupStatus(initializing bool, phase string) {
	s.startupMu.Lock()
	defer s.startupMu.Unlock()
	s.startupActive = initializing
	if !initializing {
		s.startupPhase = ""
	} else {
		s.startupPhase = phase
	}
}

func (s *Server) handleInternalStartupStatus(w http.ResponseWriter, _ *http.Request) {
	s.startupMu.Lock()
	active := s.startupActive
	phase := s.startupPhase
	s.startupMu.Unlock()
	writeAppJSON(w, http.StatusOK, map[string]any{
		"initializing": active,
		"phase":        phase,
	})
}

func writeAppJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAppError(w http.ResponseWriter, status int, msg string) {
	writeAppJSON(w, status, map[string]string{"error": msg})
}
