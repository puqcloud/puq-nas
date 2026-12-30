// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSecurityCSPIconSandboxAndAppRouteIsolation(t *testing.T) {
	_, rt := newTestRBACRuntimeServer(t)
	srv := NewRuntimeServer(DefaultAddr, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html></html>")},
	}, rt)
	h := srv.Handler()

	// 1. Icon / tray-icon / screenshot routes under /api/v1/apps/ must enforce sandbox CSP + nosniff.
	for _, p := range []string{
		"/api/v1/apps/demo-app/icon",
		"/api/v1/apps/catalog/demo-app/icon",
		"/api/v1/apps/demo-app/tray-icon",
		"/api/v1/apps/demo-app/screenshot",
	} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
			t.Fatalf("GET %s expected sandbox default-src 'none' CSP, got %q", p, csp)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("GET %s expected nosniff, got %q", p, got)
		}
	}

	// 2. /app/<id>/ routes must never allow 'unsafe-inline' in script-src and must scope connect-src to /app/<id>/.
	appReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/app/demo-app/", nil)
	appReq.Header.Set("X-Forwarded-Proto", "https")
	appRec := httptest.NewRecorder()
	h.ServeHTTP(appRec, appReq)

	appCSP := appRec.Header().Get("Content-Security-Policy")
	if strings.Contains(appCSP, "script-src 'self' 'unsafe-inline'") || !strings.Contains(appCSP, "script-src 'self';") {
		t.Fatalf("/app/demo-app/ CSP must disallow 'unsafe-inline' in script-src, got %q", appCSP)
	}
	if !strings.Contains(appCSP, "https://nas.local:3035/app/demo-app/") || !strings.Contains(appCSP, "wss://nas.local:3035/app/demo-app/") {
		t.Fatalf("/app/demo-app/ CSP connect-src must be scoped to /app/demo-app/, got %q", appCSP)
	}
	if got := appRec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("/app/demo-app/ Referrer-Policy expected same-origin, got %q", got)
	}
}
