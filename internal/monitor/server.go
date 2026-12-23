// SPDX-License-Identifier: GPL-3.0-or-later

package monitor

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/version"
)

// DefaultMonitorSocket is the Unix domain socket exposed by puqnas-monitor.
const DefaultMonitorSocket = "/run/puqnas/sockets/monitor.sock"

// Server exposes health and monitoring status/scan APIs over UDS.
type Server struct {
	engine       *Engine
	systemClient *runtime.SystemClient
	httpServer   *http.Server
	startedAt    time.Time
}

// NewServer constructs an HTTP server backed by engine and optional systemSock auth validation.
func NewServer(engine *Engine, systemSock string) *Server {
	s := &Server{
		engine:    engine,
		startedAt: time.Now().UTC(),
	}
	if systemSock != "" {
		s.systemClient = runtime.NewSystemClient(systemSock)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /api/v1/monitor/status", s.handleStatus)
	mux.HandleFunc("POST /api/v1/monitor/scan", s.handleScan)

	s.httpServer = &http.Server{
		Handler:           svc.RequestIDMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	return s
}

// Serve accepts incoming requests on ln and starts the monitoring engine.
func (s *Server) Serve(ln net.Listener) error {
	s.engine.Start()
	return s.httpServer.Serve(ln)
}

// Shutdown stops the HTTP server and background monitoring engine.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.httpServer.Shutdown(ctx)
	s.engine.Stop()
	return err
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) bool {
	if s.systemClient == nil {
		return true
	}
	tok := readToken(r)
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
		svc.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return false
	}
	if vs.MustChangePassword {
		svc.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "change default admin password before modifying system configuration"})
		return false
	}
	if !vs.HasApp("storage_manager") {
		svc.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "access to storage_manager is not permitted for your account"})
		return false
	}
	return true
}

func readToken(r *http.Request) string {
	if c, err := r.Cookie("puqnas_session"); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	return strings.TrimSpace(r.Header.Get("X-Session-Token"))
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	info := version.Current()
	st := s.engine.Snapshot()
	svc.WriteJSON(w, http.StatusOK, svc.HealthPayload{
		Status:    "ok",
		Service:   "monitor",
		Version:   info.OSVersion,
		Commit:    info.Commit,
		UptimeSec: int64(time.Since(s.startedAt).Seconds()),
		Detail:    fmt.Sprintf("health=%s scans=%d", st.HealthStatus, st.ScanCount),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuth(w, r) {
		return
	}
	svc.WriteJSON(w, http.StatusOK, s.engine.Snapshot())
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuth(w, r) {
		return
	}
	st, err := s.engine.ScanNow(r.Context())
	if err != nil {
		svc.WriteJSON(w, http.StatusBadGateway, map[string]any{
			"error":  err.Error(),
			"status": st,
		})
		return
	}
	svc.WriteJSON(w, http.StatusOK, st)
}
