// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func (s *Server) registerLogCenterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/logs/overview", s.handleLogsOverview)
	mux.HandleFunc("GET /api/v1/logs/entries", s.handleLogsEntries)
	mux.HandleFunc("GET /api/v1/logs/settings", s.handleLogsSettingsGet)
	mux.HandleFunc("PUT /api/v1/logs/settings", s.handleLogsSettingsPut)
	mux.HandleFunc("POST /api/v1/logs/rotate", s.handleLogsRotate)
	mux.HandleFunc("POST /api/v1/logs/sync", s.handleLogsSync)
	mux.HandleFunc("POST /api/v1/logs/clear", s.handleLogsClear)
	mux.HandleFunc("GET /api/v1/logs/export", s.handleLogsExport)
	mux.HandleFunc("POST /api/v1/logs/syslog/test", s.handleLogsSyslogTest)
	mux.HandleFunc("POST /internal/v1/logs/audit", s.handleInternalAuditLogAdd)
}

func (s *Server) handleLogsOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppLogCenter, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.storage.GetLogOverview())
}

func (s *Server) handleLogsEntries(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppLogCenter, false); !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	includeArchived := strings.EqualFold(q.Get("include_archived"), "true") || q.Get("include_archived") == "1"
	resp, err := s.storage.QueryLogs(storage.LogQueryRequest{
		Category:        q.Get("category"),
		Source:          q.Get("source"),
		Level:           q.Get("level"),
		Query:           q.Get("q"),
		IncludeArchived: includeArchived,
		Limit:           limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLogsSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppLogCenter, runtime.AppControlPanel); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.storage.GetLogSettings())
}

func (s *Server) handleLogsSettingsPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req storage.LogSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	saved, err := s.storage.SaveLogSettings(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleLogsRotate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	jobID := fmt.Sprintf("logs-rotate-%d", time.Now().UTC().UnixNano())
	jobs.MirrorJob(jobs.Job{
		ID: jobID, Zone: jobs.ZoneSystem, Title: "Log Sync & Rotation",
		Phase: "Syncing & rotating logs...", Type: "log_rotation", Service: "logs", Target: "all",
		Status: jobs.StatusRunning, Progress: 25,
	})
	res, err := s.storage.RunLogSyncAndRotate()
	if err != nil {
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneSystem, Title: "Log Sync & Rotation",
			Phase: "Failed", Type: "log_rotation", Service: "logs", Target: "all",
			Status: jobs.StatusFailed, Error: err.Error(),
		})
		code := http.StatusInternalServerError
		if errors.Is(err, storage.ErrLogStorageUnavailable) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	jobs.MirrorJob(jobs.Job{
		ID: jobID, Zone: jobs.ZoneSystem, Title: "Log Sync & Rotation",
		Phase: "Completed", Type: "log_rotation", Service: "logs", Target: "all",
		Status: jobs.StatusCompleted, Progress: 100,
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLogsSync(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppLogCenter, true); !ok {
		return
	}
	lastSync := s.storage.TriggerLogSyncNow()
	writeJSON(w, http.StatusOK, map[string]any{
		"synced":       true,
		"last_sync_at": lastSync,
	})
}

func (s *Server) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Category string `json:"category"`
		Confirm  bool   `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, "explicit confirmation is required to clear logs")
		return
	}
	cleared, err := s.storage.ClearLogs(req.Category)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"cleared": cleared})
}

func (s *Server) handleLogsExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppLogCenter, false); !ok {
		return
	}
	cat := strings.TrimSpace(r.URL.Query().Get("category"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="puqnas-logs.tar.gz"`)
	w.WriteHeader(http.StatusOK)
	_ = s.storage.ExportLogsTarGz(w, cat)
}

func (s *Server) handleLogsSyslogTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req storage.SyslogConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.storage.SendSyslogTest(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"sent": true})
}

func (s *Server) handleInternalAuditLogAdd(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	var req struct {
		Actor  string `json:"actor"`
		Action string `json:"action"`
		Detail string `json:"detail"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Action) == "" {
		writeError(w, http.StatusBadRequest, "invalid audit log payload")
		return
	}
	s.storage.AppendAuditLog(req.Actor, req.Action, req.Detail)
	writeJSON(w, http.StatusOK, map[string]bool{"logged": true})
}
