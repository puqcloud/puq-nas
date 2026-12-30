// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSecurityCSRFFailClosedAndXFFRightToLeft(t *testing.T) {
	_, rt := newTestRBACRuntimeServer(t)
	adminTok, _, err := rt.Login("admin", "AdminPass123!", "192.0.2.10")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	srv := NewRuntimeServer(DefaultAddr, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html></html>")},
	}, rt)
	h := srv.Handler()

	// 1. Authenticated mutating request with NO Origin, NO Referer, NO X-PUQ-CSRF must fail closed (403).
	noOriginReq := httptest.NewRequest(http.MethodPut, "https://nas.local:3035/api/v1/system/security", strings.NewReader(`{}`))
	noOriginReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	noOriginRec := httptest.NewRecorder()
	h.ServeHTTP(noOriginRec, noOriginReq)
	if noOriginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Origin/Referer/CSRF absent, got %d (%s)", noOriginRec.Code, noOriginRec.Body.String())
	}

	// 2. Forged X-PUQ-CSRF token must fail closed (403).
	forgedReq := httptest.NewRequest(http.MethodPut, "https://nas.local:3035/api/v1/system/security", strings.NewReader(`{}`))
	forgedReq.Header.Set("X-PUQ-CSRF", "forged-token")
	forgedReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	forgedRec := httptest.NewRecorder()
	h.ServeHTTP(forgedRec, forgedReq)
	if forgedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for forged X-PUQ-CSRF, got %d", forgedRec.Code)
	}

	// 3. Mismatched Origin must fail closed (403).
	badOriginReq := httptest.NewRequest(http.MethodPut, "https://nas.local:3035/api/v1/system/security", strings.NewReader(`{}`))
	badOriginReq.Header.Set("Origin", "https://evil.example")
	badOriginReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	badOriginRec := httptest.NewRecorder()
	h.ServeHTTP(badOriginRec, badOriginReq)
	if badOriginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched Origin, got %d", badOriginRec.Code)
	}

	// 4. Valid session-bound csrf_token from /api/v1/system/state allows mutating call even without Origin/Referer.
	stateReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/api/v1/system/state", nil)
	stateReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	stateRec := httptest.NewRecorder()
	h.ServeHTTP(stateRec, stateReq)
	if stateRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/state expected 200, got %d", stateRec.Code)
	}
	var stPayload struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(stateRec.Body.Bytes(), &stPayload); err != nil || stPayload.CSRFToken == "" {
		t.Fatalf("expected non-empty csrf_token in system/state, got %q (err=%v)", stateRec.Body.String(), err)
	}

	csrfReq := httptest.NewRequest(http.MethodPost, "https://nas.local:3035/api/v1/notifications/delete", strings.NewReader(`{"ids":["none"]}`))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("X-PUQ-CSRF", stPayload.CSRFToken)
	csrfReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid session-bound X-PUQ-CSRF, got %d (%s)", csrfRec.Code, csrfRec.Body.String())
	}

	// 5. Right-to-left X-Forwarded-For ignores attacker-prepended leftmost IP when RemoteAddr is trusted loopback proxy.
	xffReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/state", nil)
	xffReq.RemoteAddr = "127.0.0.1:54321"
	xffReq.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.42")
	if got := clientIPFromRequest(xffReq); got != "198.51.100.42" {
		t.Fatalf("expected rightmost untrusted XFF IP 198.51.100.42, got %q", got)
	}
}
