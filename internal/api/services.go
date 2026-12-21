// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/events"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/supervisor"
	"github.com/puqcloud/puq-nas/internal/version"
)

func standaloneServiceList() []supervisor.ServiceStatus {
	info := version.Current()
	now := time.Now().UTC().Format(time.RFC3339)
	return []supervisor.ServiceStatus{
		{
			ID:           "core",
			Name:         "Core Platform Service",
			Description:  "In-process standalone runtime (supervisor disabled)",
			State:        supervisor.StateRunning,
			Stage:        1,
			Critical:     true,
			Enabled:      true,
			PID:          os.Getpid(),
			Version:      info.OSVersion,
			UptimeSec:    0,
			RestartCount: 0,
			HealthDetail: "standalone",
			UpdatedAt:    now,
		},
	}
}

func isSelfDisconnectService(id string, splitGateway bool) bool {
	if id == "gateway" || id == "system" {
		return true
	}
	return !splitGateway && id == "core"
}

func serveServicesList(w http.ResponseWriter, r *http.Request, sup *supervisor.Client) {
	if sup == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":     "standalone",
			"services": standaloneServiceList(),
		})
		return
	}
	services, err := sup.ListServices(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("supervisor unavailable: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":     "supervised",
		"services": services,
	})
}

func serveServiceGet(w http.ResponseWriter, r *http.Request, sup *supervisor.Client) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "service id is required")
		return
	}
	if sup == nil {
		for _, item := range standaloneServiceList() {
			if item.ID == id {
				writeJSON(w, http.StatusOK, item)
				return
			}
		}
		writeError(w, http.StatusNotFound, fmt.Sprintf("service %q not found", id))
		return
	}
	st, code, err := sup.GetService(r.Context(), id)
	if err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func serveServiceStart(w http.ResponseWriter, r *http.Request, sup *supervisor.Client, hub *events.Hub) {
	if sup == nil {
		writeError(w, http.StatusNotImplemented, "service lifecycle control requires supervised mode")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	st, code, err := sup.StartService(r.Context(), id)
	if err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}
	if hub != nil {
		hub.Publish("service.status", st)
	}
	writeJSON(w, http.StatusOK, st)
}

func serveServiceStop(w http.ResponseWriter, r *http.Request, sup *supervisor.Client, hub *events.Hub, preflight func() storage.PowerPreflight) {
	if sup == nil {
		writeError(w, http.StatusNotImplemented, "service lifecycle control requires supervised mode")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Confirm bool `json:"confirm"`
		Force   bool `json:"force"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	}

	st, code, err := sup.GetService(r.Context(), id)
	if err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}
	if st.Critical && !req.Confirm && !req.Force {
		writeError(w, http.StatusConflict, fmt.Sprintf("Stopping critical service %q requires explicit confirmation.", id))
		return
	}
	if (id == "core" || id == "storage") && !req.Force && preflight != nil {
		pf := preflight()
		if len(pf.CriticalTasks) > 0 || len(pf.WarningTasks) > 0 {
			writeError(w, http.StatusConflict, "Active storage operations are running; confirm forced stop to interrupt them.")
			return
		}
	}

	updated, code, err := sup.StopService(r.Context(), id, true)
	if err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}
	if hub != nil {
		hub.Publish("service.status", updated)
	}
	writeJSON(w, http.StatusOK, updated)
}

func serveServiceRestart(w http.ResponseWriter, r *http.Request, sup *supervisor.Client, hub *events.Hub, splitGateway bool) {
	if sup == nil {
		writeError(w, http.StatusNotImplemented, "service lifecycle control requires supervised mode")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if _, code, err := sup.GetService(r.Context(), id); err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}

	if isSelfDisconnectService(id, splitGateway) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":     "restarting",
			"service_id": id,
			"message":    fmt.Sprintf("Service %s is restarting; reconnect shortly.", id),
		})
		_ = http.NewResponseController(w).Flush()
		go func() {
			time.Sleep(150 * time.Millisecond)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, _, _ = sup.RestartService(ctx, id)
		}()
		return
	}

	updated, code, err := sup.RestartService(r.Context(), id)
	if err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}
	if hub != nil {
		hub.Publish("service.status", updated)
	}
	writeJSON(w, http.StatusOK, updated)
}

func serveServiceLogs(w http.ResponseWriter, r *http.Request, sup *supervisor.Client) {
	id := strings.TrimSpace(r.PathValue("id"))
	if sup == nil {
		if id != "core" {
			writeError(w, http.StatusNotFound, fmt.Sprintf("service %q not found", id))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"service_id": id,
			"mode":       "standalone",
			"entries": []supervisor.LogEntry{
				{
					Seq:       1,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
					Level:     "INFO",
					Stream:    "stdout",
					Message:   "Running in standalone mode; launch via puqnasd supervisor for live log capture.",
				},
			},
		})
		return
	}

	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	level := strings.TrimSpace(r.URL.Query().Get("level"))
	entries, code, err := sup.GetLogs(r.Context(), id, limit, level)
	if err != nil {
		if code == 0 {
			code = http.StatusBadGateway
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service_id": id,
		"mode":       "supervised",
		"entries":    entries,
	})
}

func serveServiceLogsStream(w http.ResponseWriter, r *http.Request, sup *supervisor.Client) {
	if sup == nil {
		writeError(w, http.StatusNotImplemented, "log streaming requires supervised mode")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	upstream, err := sup.StreamLogs(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("open supervisor log stream: %v", err))
		return
	}
	defer func() { _ = upstream.Body.Close() }()

	if upstream.StatusCode >= 400 {
		writeError(w, upstream.StatusCode, fmt.Sprintf("service %q log stream unavailable", id))
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	reader := bufio.NewReader(upstream.Body)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			_, _ = io.WriteString(w, line)
			if line == "\n" {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *Server) handleServicesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor); !ok {
		return
	}
	serveServicesList(w, r, s.supervisor)
}

func (s *Server) handleServiceGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor); !ok {
		return
	}
	serveServiceGet(w, r, s.supervisor)
}

func (s *Server) handleServiceStart(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	serveServiceStart(w, r, s.supervisor, s.events)
}

func (s *Server) handleServiceStop(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	serveServiceStop(w, r, s.supervisor, s.events, s.effectivePowerPreflight)
}

func (s *Server) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	serveServiceRestart(w, r, s.supervisor, s.events, false)
}

func (s *Server) handleServiceLogs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppLogCenter); !ok {
		return
	}
	serveServiceLogs(w, r, s.supervisor)
}

func (s *Server) handleServiceLogsStream(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppLogCenter); !ok {
		return
	}
	serveServiceLogsStream(w, r, s.supervisor)
}
