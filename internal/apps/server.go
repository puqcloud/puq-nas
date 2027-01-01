// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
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
	return svc.RequestIDMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") {
			if cred, ok := udsPeerCredFromContext(r.Context()); ok {
				if cred.UID != 0 && cred.UID != os.Geteuid() {
					writeAppError(w, http.StatusForbidden, "internal UDS caller must be root")
					return
				}
			}
		}
		s.mux.ServeHTTP(w, r)
	}))
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /api/v1/apps/engine", s.handleEngineGet)
	s.mux.HandleFunc("PUT /api/v1/apps/engine", s.handleEnginePut)
	s.mux.HandleFunc("GET /api/v1/apps/seeds", s.handleSeedsList)
	s.mux.HandleFunc("GET /api/v1/apps/catalog", s.handleCatalogList)
	s.mux.HandleFunc("GET /api/v1/apps/catalog/{id}/icon", s.handleCatalogIcon)
	s.mux.HandleFunc("GET /api/v1/apps/catalog/{id}/screenshot", s.handleCatalogScreenshot)
	s.mux.HandleFunc("GET /api/v1/apps/catalog/{id}/eula", s.handleCatalogEULA)
	s.mux.HandleFunc("GET /api/v1/apps/licenses", s.handleLicensesList)
	s.mux.HandleFunc("POST /api/v1/apps/licenses/accept", s.handleLicenseAccept)
	s.mux.HandleFunc("GET /api/v1/apps/settings", s.handleSettingsGet)
	s.mux.HandleFunc("PUT /api/v1/apps/settings", s.handleSettingsPut)
	s.mux.HandleFunc("GET /api/v1/apps/images", s.handleImagesList)
	s.mux.HandleFunc("POST /api/v1/apps/images/prune", s.handleImagesPrune)
	s.mux.HandleFunc("DELETE /api/v1/apps/images/{id}", s.handleImageDelete)
	s.mux.HandleFunc("GET /api/v1/apps/garbage", s.handleAppsGarbageGet)
	s.mux.HandleFunc("POST /api/v1/apps/garbage/clean", s.handleAppsGarbageClean)
	s.mux.HandleFunc("POST /api/v1/apps/garbage/dismiss", s.handleAppsGarbageDismiss)
	s.mux.HandleFunc("GET /api/v1/apps/gpus", s.handleAppsGPUsList)
	s.mux.HandleFunc("POST /api/v1/apps/inspect", s.handleAppInspect)
	s.mux.HandleFunc("GET /api/v1/apps/operations", s.handleAppOperationsList)
	s.mux.HandleFunc("GET /api/v1/apps", s.handleAppsList)
	s.mux.HandleFunc("POST /api/v1/apps/install", s.handleAppInstall)
	s.mux.HandleFunc("POST /api/v1/apps/update-all", s.handleAppsUpdateAll)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/operation", s.handleAppOperationGet)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/cancel", s.handleAppCancel)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/icon", s.handleAppIcon)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/screenshot", s.handleAppScreenshot)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/tray-icon", s.handleAppTrayIcon)
	s.mux.HandleFunc("GET /api/v1/desktop/tray", s.handleDesktopTrayGet)
	s.mux.HandleFunc("POST /api/v1/desktop/tray/{id}/action", s.handleDesktopTrayAction)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/preferences", s.handleAppPreferences)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/config", s.handleAppConfigPut)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/start", s.handleAppStart)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/stop", s.handleAppStop)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/restart", s.handleAppRestart)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/repair", s.handleAppRepair)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/update", s.handleAppUpdate)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/ports", s.handleAppPorts)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/gpus", s.handleAppGPUsPut)
	s.mux.HandleFunc("GET /api/v1/apps/hardware/inventory", s.handleAppsHardwareInventory)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/hardware", s.handleAppHardwarePut)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/move-storage", s.handleAppMoveStorage)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/rollback", s.handleAppRollback)
	s.mux.HandleFunc("GET /api/v1/apps/widgets", s.handleAppsWidgetsList)
	s.mux.HandleFunc("GET /api/v1/apps/{id}/instances", s.handleAppInstancesList)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances/{username}/start", s.handleAppInstanceStart)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances/{username}/stop", s.handleAppInstanceStop)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances/{username}/restart", s.handleAppInstanceRestart)
	s.mux.HandleFunc("DELETE /api/v1/apps/{id}/instances/{username}", s.handleAppInstanceDelete)
	s.mux.HandleFunc("POST /api/v1/apps/{id}/instances-restart-all", s.handleAppInstancesRestartAll)
	s.mux.HandleFunc("PUT /api/v1/apps/{id}/instance-policy", s.handleAppInstancePolicy)
	s.mux.HandleFunc("DELETE /api/v1/apps/{id}", s.handleAppUninstall)

	s.mux.HandleFunc("POST /internal/v1/engine/quiesce", s.handleInternalEngineQuiesce)
	s.mux.HandleFunc("POST /internal/v1/engine/prepare-shutdown", s.handleInternalEnginePrepareShutdown)
	s.mux.HandleFunc("POST /internal/v1/engine/reconcile", s.handleInternalEngineReconcile)
	s.mux.HandleFunc("GET /internal/v1/engine/startup-status", s.handleInternalStartupStatus)
	s.mux.HandleFunc("POST /internal/v1/apps/images/prune", s.handleInternalImagesPrune)
	s.mux.HandleFunc("POST /internal/v1/docker/images/prune", s.handleInternalDockerImagesPrune)
	s.mux.HandleFunc("POST /internal/v1/docker/volumes/quota/trim", s.handleInternalDockerQuotaVolumesTrim)
	s.mux.HandleFunc("POST /internal/v1/apps/auto-update", s.handleInternalAutoUpdate)
	s.mux.HandleFunc("GET /internal/v1/apps/sdk-schedules", s.handleInternalSDKSchedulesList)
	s.mux.HandleFunc("POST /internal/v1/apps/sdk-schedules/{app_id}/{name}/trigger", s.handleInternalSDKScheduleTrigger)
	s.mux.HandleFunc("DELETE /internal/v1/apps/users/{username}", s.handleInternalUserDelete)

	s.mux.HandleFunc("/app/{id}", s.handleAppProxy)
	s.mux.HandleFunc("/app/{id}/", s.handleAppProxy)
	s.registerContainerManagerRoutes()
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
	q := r.URL.Query().Get("refresh")
	force := q == "1" || strings.EqualFold(q, "true")
	writeAppJSON(w, http.StatusOK, map[string]any{"packages": s.mgr.ListCatalogWithRefresh(r.Context(), force)})
}

func (s *Server) handleCatalogIcon(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	data, mediaType, err := s.mgr.GetCatalogIcon(r.Context(), r.PathValue("id"), r.URL.Query().Get("window"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "icon not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func (s *Server) handleAppIcon(w http.ResponseWriter, r *http.Request) {
	appID := r.PathValue("id")
	winID := strings.TrimSpace(r.URL.Query().Get("window"))
	if !s.requireInstalledAppAssetAccess(w, r, appID, winID) {
		return
	}
	data, mediaType, err := s.mgr.GetAppIcon(appID, winID)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "icon not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func (s *Server) handleCatalogScreenshot(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	rawIdx := strings.TrimSpace(r.URL.Query().Get("idx"))
	if rawIdx == "" {
		rawIdx = "0"
	}
	idx, err := strconv.Atoi(rawIdx)
	if err != nil || idx < 0 {
		writeAppError(w, http.StatusBadRequest, "invalid screenshot index")
		return
	}
	data, mediaType, err := s.mgr.GetCatalogScreenshot(r.Context(), r.PathValue("id"), idx)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "screenshot not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func (s *Server) handleAppScreenshot(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	rawIdx := strings.TrimSpace(r.URL.Query().Get("idx"))
	if rawIdx == "" {
		rawIdx = "0"
	}
	idx, err := strconv.Atoi(rawIdx)
	if err != nil || idx < 0 {
		writeAppError(w, http.StatusBadRequest, "invalid screenshot index")
		return
	}
	data, mediaType, err := s.mgr.GetInstalledScreenshot(r.Context(), r.PathValue("id"), idx)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "screenshot not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func (s *Server) handleAppTrayIcon(w http.ResponseWriter, r *http.Request) {
	appID := r.PathValue("id")
	if !s.requireInstalledAppAssetAccess(w, r, appID, "") {
		return
	}
	iconID := strings.TrimSpace(r.URL.Query().Get("icon"))
	data, mediaType, err := s.mgr.GetAppTrayIcon(appID, iconID)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "tray icon not found")
		return
	}
	writeIconResponse(w, data, mediaType)
}

func (s *Server) trayUserFromRequest(r *http.Request) trayUserContext {
	username := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	role := strings.TrimSpace(r.Header.Get("X-PUQ-Role"))
	if role == "" {
		if r.Header.Get("X-PUQ-Is-Admin") == "true" {
			role = "admin"
		} else {
			role = "user"
		}
	}
	return trayUserContext{
		Username:     username,
		UID:          strings.TrimSpace(r.Header.Get("X-PUQ-UID")),
		GID:          strings.TrimSpace(r.Header.Get("X-PUQ-GID")),
		Groups:       strings.TrimSpace(r.Header.Get("X-PUQ-Groups")),
		Role:         role,
		IsAdmin:      r.Header.Get("X-PUQ-Is-Admin") == "true",
		AllowedApps:  allowedAppsSet(r),
		AppEndpoints: strings.TrimSpace(r.Header.Get("X-PUQ-App-Endpoints")),
		LegacyUser:   r.Header.Get("X-PUQ-App-Legacy-User") == "true",
		Theme:        s.mgr.ResolveUserTheme(username),
		Language:     s.mgr.ResolveUserLanguage(username),
	}
}

func (s *Server) handleDesktopTrayGet(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	items := s.mgr.GetDesktopTray(r.Context(), s.trayUserFromRequest(r))
	writeAppJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleDesktopTrayAction(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if rejectGuestMutation(w, r) {
		return
	}
	var body struct {
		ActionID string         `json:"action_id"`
		Payload  map[string]any `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil || strings.TrimSpace(body.ActionID) == "" {
		writeAppError(w, http.StatusBadRequest, "action_id is required")
		return
	}
	res, err := s.mgr.InvokeDesktopTrayAction(r.Context(), r.PathValue("id"), strings.TrimSpace(body.ActionID), body.Payload, s.trayUserFromRequest(r))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func writeIconResponse(w http.ResponseWriter, data []byte, mediaType string) {
	if mediaType == "" {
		mediaType = "image/svg+xml"
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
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

func (s *Server) handleAppConfigPut(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		ConfigValues map[string]any `json:"config_values"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid configuration payload")
		return
	}
	app, err := s.mgr.UpdateAppConfig(r.Context(), r.PathValue("id"), body.ConfigValues)
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppCancel(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	op, err := s.mgr.CancelOperation(r.PathValue("id"))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, op)
}

func (s *Server) handleInternalEngineQuiesce(w http.ResponseWriter, r *http.Request) {
	var body struct {
		VolumeID string `json:"volume_id"`
		Detached bool   `json:"detached"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
	}
	if strings.TrimSpace(body.VolumeID) != "" {
		if err := s.mgr.QuiesceVolume(r.Context(), body.VolumeID, body.Detached); err != nil {
			writeAppError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]any{"quiesced": true, "volume_id": body.VolumeID})
		return
	}
	if err := s.mgr.QuiesceEngine(r.Context()); err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"quiesced": true})
}

func (s *Server) handleInternalEnginePrepareShutdown(w http.ResponseWriter, _ *http.Request) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	s.mgr.Shutdown(ctx)
	writeAppJSON(w, http.StatusOK, map[string]any{"shutdown": true})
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
	if !requireAppCenterOrAdmin(w, r) {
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

func (s *Server) handleInternalDockerImagesPrune(w http.ResponseWriter, r *http.Request) {
	res, err := s.mgr.PruneUserImages(r.Context(), "scheduler")
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"deleted_count":   len(res.ImagesDeleted),
		"reclaimed_bytes": res.SpaceReclaimed,
	})
}

func (s *Server) handleInternalDockerQuotaVolumesTrim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TargetID string `json:"target_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&body)
	}
	res, err := s.mgr.TrimQuotaVolumesBatch(r.Context(), body.TargetID, "scheduler", nil)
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

func (s *Server) handleAppsHardwareInventory(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, CollectHardwareInventory("", ""))
}

func (s *Server) handleAppHardwarePut(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body HardwareBindings
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	view, err := s.mgr.UpdateAppHardware(r.Context(), r.PathValue("id"), body)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrAppNotFound) {
			status = http.StatusNotFound
		} else if strings.Contains(strings.ToLower(err.Error()), "claimed") || strings.Contains(strings.ToLower(err.Error()), "conflict") {
			status = http.StatusConflict
		}
		writeAppError(w, status, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"app": view})
}

func isAsyncAppReq(r *http.Request) bool {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("async")))
	return q == "1" || q == "true"
}

func (s *Server) handleAppMoveStorage(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		SlotID          string `json:"slot_id"`
		TargetVolumeID  string `json:"target_volume_id"`
		TargetMountPath string `json:"target_mount_path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "move_storage", "Moving application storage...")
		go func() {
			if _, err := s.mgr.MoveAppSlotStorage(context.Background(), appID, body.SlotID, body.TargetVolumeID, body.TargetMountPath); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
				return
			}
			s.mgr.CompleteBackgroundOp(appID, "Application storage moved.")
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	view, err := s.mgr.MoveAppSlotStorage(r.Context(), appID, body.SlotID, body.TargetVolumeID, body.TargetMountPath)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"app": view})
}

func (s *Server) handleAppRollback(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "rollback", "Rolling back application...")
		go func() {
			if _, err := s.mgr.RollbackAppUpdate(context.Background(), appID); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
				return
			}
			s.mgr.CompleteBackgroundOp(appID, "Application rolled back.")
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	view, err := s.mgr.RollbackAppUpdate(r.Context(), appID)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"app": view})
}

func (s *Server) handleAppsWidgetsList(w http.ResponseWriter, r *http.Request) {
	user := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	if user == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	isAdmin := strings.EqualFold(r.Header.Get("X-PUQ-Is-Admin"), "true")
	allowed := strings.Split(r.Header.Get("X-PUQ-Allowed-Apps"), ",")
	writeAppJSON(w, http.StatusOK, map[string]any{"widgets": s.mgr.ListAppWidgets(r.Context(), isAdmin, allowed)})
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
	installed := s.mgr.ListInstalled(r.Context())
	if isAdminRequest(r) || hasAllowedApp(r, "app_center") {
		writeAppJSON(w, http.StatusOK, map[string]any{"apps": installed})
		return
	}
	filtered := make([]PublicAppView, 0)
	for _, app := range installed {
		all, winIDs := allowedWindowsForInstalledApp(r, app.ID)
		if !all && len(winIDs) == 0 {
			continue
		}
		var allowedWins []WindowSpec
		for _, win := range app.Windows {
			if all {
				if win.Role != "admin" {
					allowedWins = append(allowedWins, win)
				}
				continue
			}
			if winIDs[win.ID] {
				allowedWins = append(allowedWins, win)
			}
		}
		if len(allowedWins) == 0 {
			continue
		}
		filtered = append(filtered, PublicAppView{
			ID:              app.ID,
			Name:            app.Name,
			Version:         app.Version,
			Category:        app.Category,
			Developer:       app.Developer,
			Description:     app.Description,
			ExecutionMode:   app.ExecutionMode,
			Status:          app.Status,
			Health:          app.Health,
			HasIcon:         app.HasIcon,
			IconURL:         app.IconURL,
			Windows:         allowedWins,
			WindowOpenModes: app.WindowOpenModes,
		})
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"apps": filtered})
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
		req.ClientIP = strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP"))
		app, err := s.mgr.InstallArchive(r.Context(), archiveBytes, actor, req)
		if err != nil {
			writeAppServiceError(w, err)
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
	req.ClientIP = strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP"))
	targetID := strings.TrimSpace(req.CatalogID)
	if targetID == "" {
		targetID = strings.TrimSpace(req.SeedID)
	}
	if targetID == "" {
		writeAppError(w, http.StatusBadRequest, "catalog_id or multipart package is required")
		return
	}
	if isAsyncAppReq(r) {
		jobID := s.mgr.StartBackgroundOp(targetID, targetID, "install", "Preparing installation...")
		go func() {
			if _, err := s.mgr.InstallCatalogApp(context.Background(), targetID, actor, req); err != nil {
				s.mgr.FailBackgroundOp(targetID, err)
			}
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": targetID, "status": "running"})
		return
	}
	app, err := s.mgr.InstallCatalogApp(r.Context(), targetID, actor, req)
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, app)
}

func (s *Server) handleAppStart(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "start", "Starting application...")
		go func() {
			if _, err := s.mgr.StartApp(context.Background(), appID); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
				return
			}
			s.mgr.CompleteBackgroundOp(appID, "Application started.")
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	app, err := s.mgr.StartApp(r.Context(), appID)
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
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "stop", "Stopping application...")
		go func() {
			if _, err := s.mgr.StopApp(context.Background(), appID); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
				return
			}
			s.mgr.CompleteBackgroundOp(appID, "Application stopped.")
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	app, err := s.mgr.StopApp(r.Context(), appID)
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
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "restart", "Restarting application...")
		go func() {
			if _, err := s.mgr.RestartApp(context.Background(), appID); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
				return
			}
			s.mgr.CompleteBackgroundOp(appID, "Application restarted.")
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	app, err := s.mgr.RestartApp(r.Context(), appID)
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleCatalogEULA(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	res, err := s.mgr.GetCatalogEULA(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleLicensesList(w http.ResponseWriter, r *http.Request) {
	if !requireAppCenterOrAdmin(w, r) {
		return
	}
	list, err := s.mgr.ListAcceptedLicenses()
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"licenses": list})
}

func (s *Server) handleLicenseAccept(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		PackageID   string `json:"package_id"`
		PackageName string `json:"package_name"`
		Version     string `json:"version"`
		SPDX        string `json:"spdx"`
		EULAText    string `json:"eula_text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid license acceptance payload")
		return
	}
	actor := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	clientIP := strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP"))
	rec, err := s.mgr.AcceptAppLicense(body.PackageID, body.PackageName, body.Version, body.SPDX, body.EULAText, actor, clientIP)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, rec)
}

func (s *Server) handleAppUpdate(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		AcceptEULA bool `json:"accept_eula"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body)
	actor := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	clientIP := strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP"))
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "update", "Updating application...")
		go func() {
			if _, err := s.mgr.UpdateApp(context.Background(), appID, actor, clientIP, body.AcceptEULA, false); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
			}
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	app, err := s.mgr.UpdateApp(r.Context(), appID, actor, clientIP, body.AcceptEULA, false)
	if err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, app)
}

func (s *Server) handleAppsUpdateAll(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body struct {
		AppIDs     []string `json:"app_ids"`
		AcceptEULA bool     `json:"accept_eula"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body)
	actor := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	clientIP := strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP"))
	updated, err := s.mgr.UpdateAllApps(r.Context(), body.AppIDs, actor, clientIP, body.AcceptEULA)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

func (s *Server) handleInternalAutoUpdate(w http.ResponseWriter, r *http.Request) {
	summary, err := s.mgr.RunScheduledAutoUpdate(r.Context())
	if err != nil {
		writeAppJSON(w, http.StatusInternalServerError, map[string]string{
			"error":   err.Error(),
			"summary": summary,
		})
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]string{"summary": summary})
}

func (s *Server) handleInternalSDKSchedulesList(w http.ResponseWriter, _ *http.Request) {
	writeAppJSON(w, http.StatusOK, map[string]any{"schedules": s.mgr.ListActiveSDKSchedules()})
}

func (s *Server) handleInternalSDKScheduleTrigger(w http.ResponseWriter, r *http.Request) {
	appID := r.PathValue("app_id")
	name := r.PathValue("name")
	task, code, err := s.mgr.TriggerSDKSchedule(r.Context(), appID, name, "cron")
	if err != nil {
		writeAppError(w, code, err.Error())
		return
	}
	writeAppJSON(w, http.StatusAccepted, map[string]any{"task": task})
}

func (s *Server) handleAppRepair(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "repair", "Repairing application...")
		go func() {
			if _, err := s.mgr.RepairApp(context.Background(), appID); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
			}
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	app, err := s.mgr.RepairApp(r.Context(), appID)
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
	appID := r.PathValue("id")
	if isAsyncAppReq(r) {
		appName := appID
		if app, ok := s.mgr.GetInstalled(appID); ok && app.Name != "" {
			appName = app.Name
		}
		jobID := s.mgr.StartBackgroundOp(appID, appName, "uninstall", "Uninstalling application...")
		go func() {
			if err := s.mgr.UninstallApp(context.Background(), appID, deleteData); err != nil {
				s.mgr.FailBackgroundOp(appID, err)
			}
		}()
		writeAppJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "app_id": appID, "status": "running"})
		return
	}
	if err := s.mgr.UninstallApp(r.Context(), appID, deleteData); err != nil {
		writeAppServiceError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"uninstalled": true, "delete_data": deleteData})
}

func writeAppServiceError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrOperationCancelled) {
		writeAppJSON(w, http.StatusConflict, map[string]any{
			"error":     err.Error(),
			"cancelled": true,
		})
		return
	}
	status := http.StatusBadRequest
	if errors.Is(err, ErrAppNotFound) {
		status = http.StatusNotFound
	}
	writeAppError(w, status, err.Error())
}

func isAdminRequest(r *http.Request) bool {
	return r.Header.Get("X-PUQ-Is-Admin") == "true"
}

func isGuestRequest(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-PUQ-User")), "guest") ||
		strings.EqualFold(strings.TrimSpace(r.Header.Get("X-PUQ-Role")), "guest")
}

func rejectGuestMutation(w http.ResponseWriter, r *http.Request) bool {
	if isGuestRequest(r) && r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeAppError(w, http.StatusForbidden, "guest account is read-only")
		return true
	}
	return false
}

func allowedAppsSet(r *http.Request) map[string]bool {
	raw := strings.TrimSpace(r.Header.Get("X-PUQ-Allowed-Apps"))
	if raw == "" {
		return nil
	}
	out := make(map[string]bool)
	for _, item := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(item); t != "" {
			out[t] = true
		}
	}
	return out
}

func hasAllowedApp(r *http.Request, appID string) bool {
	if isAdminRequest(r) {
		return true
	}
	return allowedAppsSet(r)[appID]
}

func allowedWindowsForInstalledApp(r *http.Request, appID string) (bool, map[string]bool) {
	if isAdminRequest(r) {
		return true, nil
	}
	allowed := allowedAppsSet(r)
	if len(allowed) == 0 {
		return false, nil
	}
	prefix := "app:" + appID + ":"
	wins := make(map[string]bool)
	for k := range allowed {
		if strings.HasPrefix(k, prefix) {
			if winID := strings.TrimPrefix(k, prefix); winID != "" {
				wins[winID] = true
			}
		}
	}
	if len(wins) > 0 {
		return false, wins
	}
	if allowed["app:"+appID] {
		return true, nil
	}
	return false, nil
}

func (s *Server) requireInstalledAppAssetAccess(w http.ResponseWriter, r *http.Request, appID, windowID string) bool {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return false
	}
	if isAdminRequest(r) || hasAllowedApp(r, "app_center") {
		return true
	}
	all, winIDs := allowedWindowsForInstalledApp(r, appID)
	if !all && len(winIDs) == 0 {
		writeAppError(w, http.StatusNotFound, "not found")
		return false
	}
	if windowID != "" {
		if !all {
			if !winIDs[windowID] {
				writeAppError(w, http.StatusNotFound, "not found")
				return false
			}
		} else if s != nil && s.mgr != nil {
			if app, ok := s.mgr.GetInstalled(appID); ok && app != nil {
				for _, win := range app.Manifest.Windows {
					if win.ID == windowID && win.Role == "admin" {
						writeAppError(w, http.StatusNotFound, "not found")
						return false
					}
				}
			}
		}
	}
	return true
}

func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return false
	}
	if !isAdminRequest(r) {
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
	if !hasAllowedApp(r, "app_center") {
		writeAppError(w, http.StatusNotFound, "not found")
		return false
	}
	if rejectGuestMutation(w, r) {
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

func (s *Server) handleInternalStartupStatus(w http.ResponseWriter, r *http.Request) {
	s.startupMu.Lock()
	active := s.startupActive
	phase := s.startupPhase
	s.startupMu.Unlock()

	st := s.mgr.EngineStatus(r.Context())
	switch st.State {
	case "starting":
		active = true
		p := strings.TrimSpace(st.Phase)
		if p == "" {
			p = "Initializing daemon..."
		}
		if st.StartingSeconds > 3 {
			phase = fmt.Sprintf("Starting Docker Engine (%ds): %s", st.StartingSeconds, p)
		} else {
			phase = fmt.Sprintf("Starting Docker Engine: %s", p)
		}
	case "running":
		if autoActive, done, total := s.mgr.AutostartProgress(); autoActive {
			active = true
			phase = fmt.Sprintf("Docker Engine ready — starting containers (%d/%d)...", done, total)
		}
	}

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
