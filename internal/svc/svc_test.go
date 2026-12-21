// SPDX-License-Identifier: GPL-3.0-or-later

package svc

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnixSocketRoundTripAndRequestID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "test.sock")
	ln, err := ListenUnix(sock, 0o600)
	if err != nil {
		t.Fatalf("ListenUnix failed: %v", err)
	}
	defer func() { _ = ln.Close() }()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, HealthPayload{
			Status:    "ok",
			Service:   "core",
			Version:   "0.8.0-dev",
			UptimeSec: 12,
			Detail:    RequestIDFromContext(r.Context()),
		})
	})
	mux.HandleFunc("GET /fail", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, http.StatusBadRequest, "bad_input", "invalid value")
	})

	srv := &http.Server{Handler: RequestIDMiddleware(mux)}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(ln) }()

	client := NewUnixHTTPClient(sock, 3*time.Second)

	req, _ := http.NewRequest(http.MethodGet, "http://unix/healthz", nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /healthz over unix socket failed: %v", err)
	}
	defer func() { _ = res.Body.Close() }()

	hdrID := res.Header.Get(RequestIDHeader)
	if !strings.HasPrefix(hdrID, "req-") {
		t.Fatalf("expected generated X-Request-ID, got %q", hdrID)
	}
	var payload HealthPayload
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode HealthPayload failed: %v", err)
	}
	if payload.Status != "ok" || payload.Service != "core" || payload.Detail != hdrID {
		t.Fatalf("unexpected HealthPayload: %+v (hdrID=%q)", payload, hdrID)
	}

	req2, _ := http.NewRequest(http.MethodGet, "http://unix/fail", nil)
	req2.Header.Set(RequestIDHeader, "req-custom-123")
	res2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("GET /fail over unix socket failed: %v", err)
	}
	defer func() { _ = res2.Body.Close() }()
	if res2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", res2.StatusCode)
	}
	var errPayload ErrorResponse
	if err := json.NewDecoder(res2.Body).Decode(&errPayload); err != nil {
		t.Fatalf("decode ErrorResponse failed: %v", err)
	}
	if errPayload.Code != "bad_input" || errPayload.Message != "invalid value" || errPayload.RequestID != "req-custom-123" {
		t.Fatalf("unexpected ErrorResponse: %+v", errPayload)
	}
}

func TestRedactAndLogger(t *testing.T) {
	line := `unlock request passphrase=SuperSecret123 {"master_key":"AAA-BBB","user":"admin"} token=tok_abc Authorization: Bearer xyz123 puqnas_session=sess99`
	redacted := Redact(line)

	for _, forbidden := range []string{"SuperSecret123", "AAA-BBB", "tok_abc", "xyz123", "sess99"} {
		if strings.Contains(redacted, forbidden) {
			t.Fatalf("secret %q leaked in redacted output: %s", forbidden, redacted)
		}
	}
	if !strings.Contains(redacted, `"user":"admin"`) {
		t.Fatalf("non-secret field was altered: %s", redacted)
	}

	var buf bytes.Buffer
	logger := NewLogger("storage", &buf)
	logger.Info("service started", "port", 3035)
	if !strings.Contains(buf.String(), `"service":"storage"`) || !strings.Contains(buf.String(), `"msg":"service started"`) {
		t.Fatalf("unexpected JSON log output: %s", buf.String())
	}

	rec := httptest.NewRecorder()
	WriteError(rec, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusConflict, "", "conflict")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"Conflict"`) {
		t.Fatalf("unexpected recorder response: code=%d body=%s", rec.Code, rec.Body.String())
	}
}
