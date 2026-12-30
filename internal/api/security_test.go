// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSecurityHeadersCSPAndCSRF(t *testing.T) {
	_, rt := newTestRBACRuntimeServer(t)
	srv := NewRuntimeServer(DefaultAddr, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html></html>")},
	}, rt)

	// SEC-05: GET / and /api/v1/system/state must return CSP, frame restriction, nosniff, Referrer-Policy.
	for _, target := range []string{"/", "/api/v1/system/state"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", target, rec.Code)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("GET %s X-Content-Type-Options = %q", target, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got == "" {
			t.Fatalf("GET %s Referrer-Policy missing", target)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		xfo := rec.Header().Get("X-Frame-Options")
		if csp == "" || xfo != "SAMEORIGIN" || !strings.Contains(csp, "frame-ancestors 'self'") {
			t.Fatalf("GET %s unexpected CSP=%q XFO=%q", target, csp, xfo)
		}
	}

	adminTok, _, err := rt.Login("admin", "AdminPass123!", "10.20.0.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}

	// CSRF cross-origin POST rejected with 403.
	crossReq := httptest.NewRequest(http.MethodPut, "https://nas.local:3035/api/v1/system/security", strings.NewReader(`{}`))
	crossReq.Host = "nas.local:3035"
	crossReq.Header.Set("Origin", "https://evil.example.com")
	crossReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	crossRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin CSRF request, got %d", crossRec.Code)
	}

	// Same-origin PUT /api/v1/system/security succeeds.
	sameReq := httptest.NewRequest(http.MethodPut, "https://nas.local:3035/api/v1/system/security", strings.NewReader(`{"advanced":{"enable_http_compression":true,"tls_profile":"modern","spectre_meltdown_protection":true}}`))
	sameReq.Host = "nas.local:3035"
	sameReq.Header.Set("Origin", "https://nas.local:3035")
	sameReq.Header.Set("Content-Type", "application/json")
	sameReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	sameRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(sameRec, sameReq)
	if sameRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin security update, got %d (%s)", sameRec.Code, sameRec.Body.String())
	}

	// HTTP Compression (gzip) works once enabled.
	gzReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/security", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip")
	gzReq.RemoteAddr = "10.20.0.1:4567"
	gzReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	gzRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(gzRec, gzReq)
	if gzRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/security got %d", gzRec.Code)
	}
	if gzRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", gzRec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(gzRec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gr.Close() }()
	raw, _ := io.ReadAll(gr)
	var secPayload map[string]any
	if err := json.Unmarshal(raw, &secPayload); err != nil {
		t.Fatalf("unmarshal gzipped security response: %v", err)
	}
}

func TestAuthLoginAutoBlock429AndAdminUnblock(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)

	// Pre-authenticated admin session from the same IP should still be able to manage Auto Block.
	adminTok, _, err := rt.Login("admin", "AdminPass123!", "10.99.0.5")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}

	saw429 := false
	for i := 0; i < 12; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
		req.RemoteAddr = "10.99.0.5:12345"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if i < 9 && rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+1, rec.Code)
		}
		if rec.Code == http.StatusTooManyRequests {
			saw429 = true
		}
	}
	if !saw429 {
		t.Fatalf("expected 429 Too Many Requests after 10+ failed logins")
	}

	// Correct password from blocked IP is rejected with 429.
	goodReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"AdminPass123!"}`))
	goodReq.RemoteAddr = "10.99.0.5:12346"
	goodReq.Header.Set("Content-Type", "application/json")
	goodRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for valid login from blocked IP, got %d", goodRec.Code)
	}

	// Existing admin session unblocks its own IP via ?self=1.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/system/security/autoblock/entries?self=1", nil)
	delReq.RemoteAddr = "10.99.0.5:12347"
	delReq.Header.Set("Origin", "http://"+delReq.Host)
	delReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	delRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("admin unblock self expected 200, got %d (%s)", delRec.Code, delRec.Body.String())
	}

	// Valid login succeeds again after unblock.
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"AdminPass123!"}`))
	okReq.RemoteAddr = "10.99.0.5:12348"
	okReq.Header.Set("Content-Type", "application/json")
	okRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after admin unblock, got %d (%s)", okRec.Code, okRec.Body.String())
	}
}

func TestTrustedProxiesSpoofingResistance(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:5555"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")

	// Untrusted peer IP cannot spoof X-Forwarded-For.
	if got := resolveClientIPWithTrust(req, []string{"10.0.0.0/8"}); got != "203.0.113.5" {
		t.Fatalf("expected untrusted peer IP 203.0.113.5, got %q", got)
	}
	// Trusted peer CIDR honors X-Forwarded-For.
	if got := resolveClientIPWithTrust(req, []string{"203.0.113.0/24"}); got != "127.0.0.1" {
		t.Fatalf("expected trusted forwarded IP 127.0.0.1, got %q", got)
	}
}
