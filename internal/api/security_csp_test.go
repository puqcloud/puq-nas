// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSecurityCSPIconSandboxAndAppRouteIsolation(t *testing.T) {
	_, rt := newTestRBACRuntimeServer(t)
	srv := NewRuntimeServer(DefaultAddr, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><head><title>PUQ-NAS</title></head><body></body></html>")},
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

	// 2. Main Web UI / must enforce CSP Level 3 style-src-elem nonce, style-src-attr 'unsafe-inline', form-action 'self',
	// inject matching <meta name="puqnas-csp-nonce">, and rotate the nonce on every request.
	nonceRe := regexp.MustCompile(`style-src-elem 'self' 'nonce-([^']+)'`)
	var seenNonces []string
	for i := 0; i < 2; i++ {
		uiReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/", nil)
		uiRec := httptest.NewRecorder()
		h.ServeHTTP(uiRec, uiReq)
		if uiRec.Code != http.StatusOK {
			t.Fatalf("GET / expected 200, got %d", uiRec.Code)
		}
		uiCSP := uiRec.Header().Get("Content-Security-Policy")
		m := nonceRe.FindStringSubmatch(uiCSP)
		if len(m) != 2 || len(m[1]) < 16 {
			t.Fatalf("GET / expected style-src-elem nonce in CSP, got %q", uiCSP)
		}
		nonce := m[1]
		seenNonces = append(seenNonces, nonce)
		if !strings.Contains(uiCSP, "style-src-attr 'unsafe-inline'") || !strings.Contains(uiCSP, "form-action 'self'") {
			t.Fatalf("GET / expected style-src-attr and form-action in CSP, got %q", uiCSP)
		}
		expectedMeta := `<meta name="puqnas-csp-nonce" content="` + nonce + `" />`
		if !strings.Contains(uiRec.Body.String(), expectedMeta) {
			t.Fatalf("GET / expected %q in HTML body, got %q", expectedMeta, uiRec.Body.String())
		}
	}
	if seenNonces[0] == seenNonces[1] {
		t.Fatalf("expected unique CSP nonces per request, got %q twice", seenNonces[0])
	}

	// 3. /app/<id>/ routes must never allow 'unsafe-inline' in script-src, must enforce style-src-elem nonce, and must scope connect-src to /app/<id>/.
	appReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/app/demo-app/", nil)
	appReq.Header.Set("X-Forwarded-Proto", "https")
	appRec := httptest.NewRecorder()
	h.ServeHTTP(appRec, appReq)

	appCSP := appRec.Header().Get("Content-Security-Policy")
	if strings.Contains(appCSP, "script-src 'self' 'unsafe-inline'") || !strings.Contains(appCSP, "script-src 'self';") {
		t.Fatalf("/app/demo-app/ CSP must disallow 'unsafe-inline' in script-src, got %q", appCSP)
	}
	if !nonceRe.MatchString(appCSP) || !strings.Contains(appCSP, "style-src-attr 'unsafe-inline'") || !strings.Contains(appCSP, "form-action 'self'") {
		t.Fatalf("/app/demo-app/ CSP must enforce style-src-elem nonce, style-src-attr, and form-action, got %q", appCSP)
	}
	if !strings.Contains(appCSP, "https://nas.local:3035/app/demo-app/") || !strings.Contains(appCSP, "wss://nas.local:3035/app/demo-app/") {
		t.Fatalf("/app/demo-app/ CSP connect-src must be scoped to /app/demo-app/, got %q", appCSP)
	}
	if got := appRec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("/app/demo-app/ Referrer-Policy expected same-origin, got %q", got)
	}
}
