// SPDX-License-Identifier: GPL-3.0-or-later

package svc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RequestIDHeader is the HTTP header carrying end-to-end request correlation IDs.
const RequestIDHeader = "X-Request-ID"

type ctxKey string

const requestIDKey ctxKey = "request_id"

// ErrorResponse is the standard JSON error payload shared across internal services.
type ErrorResponse struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

var (
	unixTransportMu sync.Mutex
	unixTransports  = make(map[string]*http.Transport)
)

func sharedUnixTransport(socketPath string) *http.Transport {
	clean := filepath.Clean(strings.TrimSpace(socketPath))
	unixTransportMu.Lock()
	defer unixTransportMu.Unlock()
	if tr, ok := unixTransports[clean]; ok {
		return tr
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", clean)
		},
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	unixTransports[clean] = tr
	return tr
}

// SharedUnixHTTPClient returns an HTTP client sharing a pooled Unix domain socket Transport per socketPath.
func SharedUnixHTTPClient(socketPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: sharedUnixTransport(socketPath),
		Timeout:   timeout,
	}
}

// NewUnixHTTPClient returns an HTTP client communicating over a Unix domain socket.
func NewUnixHTTPClient(socketPath string, timeout time.Duration) *http.Client {
	return SharedUnixHTTPClient(socketPath, timeout)
}

// ListenUnix binds a Unix domain socket at socketPath, clearing any stale socket file first.
func ListenUnix(socketPath string, perm os.FileMode) (net.Listener, error) {
	if strings.TrimSpace(socketPath) == "" {
		return nil, fmt.Errorf("unix socket path is required")
	}
	dir := filepath.Dir(socketPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create socket directory %s: %w", dir, err)
	}
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("remove stale socket %s: %w", socketPath, err)
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", socketPath, err)
	}
	if perm != 0 {
		if err := os.Chmod(socketPath, perm); err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("chmod socket %s: %w", socketPath, err)
		}
	}
	return ln, nil
}

// NewRequestID generates a random correlation identifier formatted as req-<16 hex chars>.
func NewRequestID() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return "req-" + hex.EncodeToString(raw[:])
}

// RequestIDFromContext returns the correlation ID stored in ctx, or empty string if unset.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(requestIDKey).(string)
	return v
}

// WithRequestID returns a derived context carrying requestID.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDKey, requestID)
}

// RequestIDMiddleware attaches or preserves X-Request-ID across HTTP requests and responses.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get(RequestIDHeader))
		if reqID == "" {
			reqID = NewRequestID()
		}
		w.Header().Set(RequestIDHeader, reqID)
		ctx := WithRequestID(r.Context(), reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// WriteJSON encodes v as JSON with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// WriteError encodes a structured ErrorResponse carrying the request ID from r when available.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	reqID := ""
	if r != nil {
		reqID = RequestIDFromContext(r.Context())
		if reqID == "" {
			reqID = strings.TrimSpace(r.Header.Get(RequestIDHeader))
		}
	}
	if code == "" {
		code = http.StatusText(status)
	}
	WriteJSON(w, status, ErrorResponse{
		Code:      code,
		Message:   msg,
		RequestID: reqID,
	})
}
