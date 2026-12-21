// SPDX-License-Identifier: GPL-3.0-or-later

package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// DefaultSupervisorSocket is the Unix domain socket used by services to reach the supervisor.
const DefaultSupervisorSocket = "/run/puqnas/supervisor.sock"

// Server exposes the supervisor control plane API over a Unix domain socket.
type Server struct {
	mgr        *Manager
	httpServer *http.Server
	listener   net.Listener
}

// NewServer creates a Unix-socket API server backed by mgr.
func NewServer(mgr *Manager, socketPath string) (*Server, error) {
	if socketPath == "" {
		socketPath = DefaultSupervisorSocket
	}
	ln, err := svc.ListenUnix(socketPath, 0o660)
	if err != nil {
		return nil, err
	}

	s := &Server{
		mgr:      mgr,
		listener: ln,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /v1/services", s.handleListServices)
	mux.HandleFunc("GET /v1/services/{id}", s.handleGetService)
	mux.HandleFunc("POST /v1/services/{id}/start", s.handleStartService)
	mux.HandleFunc("POST /v1/services/{id}/stop", s.handleStopService)
	mux.HandleFunc("POST /v1/services/{id}/restart", s.handleRestartService)
	mux.HandleFunc("GET /v1/services/{id}/logs", s.handleGetLogs)
	mux.HandleFunc("GET /v1/services/{id}/logs/stream", s.handleStreamLogs)
	mux.HandleFunc("POST /v1/stage", s.handleStage)

	s.httpServer = &http.Server{
		Handler:           svc.RequestIDMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s, nil
}

// Start serves supervisor control requests asynchronously until Shutdown is called.
func (s *Server) Start() {
	go func() {
		_ = s.httpServer.Serve(s.listener)
	}()
}

// Shutdown closes the supervisor control plane socket server.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	svc.WriteJSON(w, http.StatusOK, svc.HealthPayload{
		Status:  "ok",
		Service: "supervisor",
	})
}

func (s *Server) handleListServices(w http.ResponseWriter, _ *http.Request) {
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"services": s.mgr.ListServices(),
	})
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, ok := s.mgr.GetService(id)
	if !ok {
		svc.WriteError(w, r, http.StatusNotFound, "not_found", fmt.Sprintf("service %q not found", id))
		return
	}
	svc.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleStartService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.StartService(id); err != nil {
		status := http.StatusInternalServerError
		code := "start_failed"
		if errors.Is(err, ErrServiceNotFound) {
			status = http.StatusNotFound
			code = "not_found"
		}
		svc.WriteError(w, r, status, code, err.Error())
		return
	}
	st, _ := s.mgr.GetService(id)
	svc.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleStopService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Force bool `json:"force"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	}
	if err := s.mgr.StopService(id, req.Force); err != nil {
		status := http.StatusInternalServerError
		code := "stop_failed"
		switch {
		case errors.Is(err, ErrServiceNotFound):
			status = http.StatusNotFound
			code = "not_found"
		case errors.Is(err, ErrCriticalService):
			status = http.StatusConflict
			code = "critical_service"
		}
		svc.WriteError(w, r, status, code, err.Error())
		return
	}
	st, _ := s.mgr.GetService(id)
	svc.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleRestartService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.RestartService(id); err != nil {
		status := http.StatusInternalServerError
		code := "restart_failed"
		if errors.Is(err, ErrServiceNotFound) {
			status = http.StatusNotFound
			code = "not_found"
		}
		svc.WriteError(w, r, status, code, err.Error())
		return
	}
	st, _ := s.mgr.GetService(id)
	svc.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > defaultLogCapacity {
		limit = defaultLogCapacity
	}
	level := r.URL.Query().Get("level")
	entries, err := s.mgr.ServiceLogs(id, limit, level)
	if err != nil {
		svc.WriteError(w, r, http.StatusNotFound, "not_found", err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"service_id": id,
		"entries":    entries,
	})
}

func (s *Server) handleStreamLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ch, unsub, err := s.mgr.SubscribeLogs(id)
	if err != nil {
		svc.WriteError(w, r, http.StatusNotFound, "not_found", err.Error())
		return
	}
	defer unsub()

	flusher, ok := w.(http.Flusher)
	if !ok {
		svc.WriteError(w, r, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"service_id\":%q}\n\n", id)
	flusher.Flush()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case entry, open := <-ch:
			if !open {
				return
			}
			raw, _ := json.Marshal(entry)
			_, _ = fmt.Fprintf(w, "event: log\ndata: %s\n\n", raw)
			flusher.Flush()
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleStage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stage int `json:"stage"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.Stage <= 0 {
		svc.WriteError(w, r, http.StatusBadRequest, "bad_stage", "valid stage number is required")
		return
	}
	if err := s.mgr.StartStage(req.Stage); err != nil {
		svc.WriteError(w, r, http.StatusInternalServerError, "stage_failed", err.Error())
		return
	}
	svc.WriteJSON(w, http.StatusOK, map[string]any{
		"stage":    req.Stage,
		"services": s.mgr.ListServices(),
	})
}

// Client communicates with the supervisor Unix-socket control plane API.
type Client struct {
	httpClient *http.Client
	socketPath string
}

// NewClient constructs a supervisor API client targeting socketPath.
func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultSupervisorSocket
	}
	return &Client{
		httpClient: svc.NewUnixHTTPClient(socketPath, 15*time.Second),
		socketPath: socketPath,
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if reqID := svc.RequestIDFromContext(ctx); reqID != "" {
		req.Header.Set(svc.RequestIDHeader, reqID)
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()

	rawResp, err := io.ReadAll(io.LimitReader(res.Body, 4*1024*1024))
	if err != nil {
		return res.StatusCode, err
	}
	if res.StatusCode >= 400 {
		var errEnv svc.ErrorResponse
		if json.Unmarshal(rawResp, &errEnv) == nil && errEnv.Message != "" {
			return res.StatusCode, errors.New(errEnv.Message)
		}
		return res.StatusCode, fmt.Errorf("supervisor HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	if out != nil && len(rawResp) > 0 {
		if err := json.Unmarshal(rawResp, out); err != nil {
			return res.StatusCode, err
		}
	}
	return res.StatusCode, nil
}

// ListServices fetches status snapshots for all supervised services.
func (c *Client) ListServices(ctx context.Context) ([]ServiceStatus, error) {
	var resp struct {
		Services []ServiceStatus `json:"services"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/v1/services", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Services, nil
}

// GetService fetches status for a single service.
func (c *Client) GetService(ctx context.Context, id string) (ServiceStatus, int, error) {
	var st ServiceStatus
	code, err := c.doJSON(ctx, http.MethodGet, "/v1/services/"+id, nil, &st)
	return st, code, err
}

// StartService requests supervisor startup of service id.
func (c *Client) StartService(ctx context.Context, id string) (ServiceStatus, int, error) {
	var st ServiceStatus
	code, err := c.doJSON(ctx, http.MethodPost, "/v1/services/"+id+"/start", nil, &st)
	return st, code, err
}

// StopService requests supervisor stop of service id.
func (c *Client) StopService(ctx context.Context, id string, force bool) (ServiceStatus, int, error) {
	var st ServiceStatus
	code, err := c.doJSON(ctx, http.MethodPost, "/v1/services/"+id+"/stop", map[string]bool{"force": force}, &st)
	return st, code, err
}

// RestartService requests supervisor restart of service id.
func (c *Client) RestartService(ctx context.Context, id string) (ServiceStatus, int, error) {
	var st ServiceStatus
	code, err := c.doJSON(ctx, http.MethodPost, "/v1/services/"+id+"/restart", nil, &st)
	return st, code, err
}

// GetLogs fetches recent logs for service id.
func (c *Client) GetLogs(ctx context.Context, id string, limit int, level string) ([]LogEntry, int, error) {
	path := fmt.Sprintf("/v1/services/%s/logs?limit=%d", id, limit)
	if level != "" {
		path += "&level=" + level
	}
	var resp struct {
		Entries []LogEntry `json:"entries"`
	}
	code, err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Entries, code, err
}

// StreamLogs opens a streaming SSE HTTP response for live log events from service id.
func (c *Client) StreamLogs(ctx context.Context, id string) (*http.Response, error) {
	streamClient := svc.NewUnixHTTPClient(c.socketPath, 0)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://unix/v1/services/%s/logs/stream", id), nil)
	if err != nil {
		return nil, err
	}
	return streamClient.Do(req)
}

// NotifyStage informs the supervisor that the host has entered the requested boot stage.
func (c *Client) NotifyStage(ctx context.Context, stage int) error {
	_, err := c.doJSON(ctx, http.MethodPost, "/v1/stage", map[string]int{"stage": stage}, nil)
	return err
}
