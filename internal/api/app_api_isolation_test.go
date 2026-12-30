// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestAppAPIIsolationAndRefererSecFetchBlocking(t *testing.T) {
	_, rt := newTestRBACRuntimeServer(t)
	adminTok, _, err := rt.Login("admin", "AdminPass123!", "192.0.2.11")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	srv := NewRuntimeServer(DefaultAddr, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html></html>")},
	}, rt)
	h := srv.Handler()

	// 1. puqnas_app_session (Path=/app) alone MUST NOT authenticate /api/v1/* endpoints.
	appCookieOnlyReq := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	appCookieOnlyReq.AddCookie(&http.Cookie{Name: appSessionCookieName, Value: adminTok})
	appCookieOnlyRec := httptest.NewRecorder()
	h.ServeHTTP(appCookieOnlyRec, appCookieOnlyReq)
	if appCookieOnlyRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when only puqnas_app_session is sent to /api/v1/users, got %d", appCookieOnlyRec.Code)
	}

	// 2. /api/v1/* must reject requests whose Referer originates from /app/<id>/.
	refReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/api/v1/system/state", nil)
	refReq.Header.Set("Referer", "https://nas.local:3035/app/notes-app/index.html")
	refReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	refRec := httptest.NewRecorder()
	h.ServeHTTP(refRec, refReq)
	if refRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /api/* with /app/ Referer, got %d", refRec.Code)
	}

	// 3. /api/v1/* must reject Sec-Fetch-Site: cross-site when Sec-Fetch-Mode is cors/same-origin fetch.
	secFetchReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/api/v1/system/state", nil)
	secFetchReq.Header.Set("Sec-Fetch-Mode", "cors")
	secFetchReq.Header.Set("Sec-Fetch-Site", "cross-site")
	secFetchRec := httptest.NewRecorder()
	h.ServeHTTP(secFetchRec, secFetchReq)
	if secFetchRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site on /api/*, got %d", secFetchRec.Code)
	}

	// 4. readSessionTokenForRequest accepts puqnas_app_session on /app/* while ignoring it on /api/*.
	appReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/app/notes-app/api/info", nil)
	appReq.AddCookie(&http.Cookie{Name: appSessionCookieName, Value: adminTok})
	if got := readSessionTokenForRequest(appReq); got != adminTok {
		t.Fatalf("expected readSessionTokenForRequest to read puqnas_app_session for /app/*, got %q", got)
	}
	apiReq := httptest.NewRequest(http.MethodGet, "https://nas.local:3035/api/v1/users", nil)
	apiReq.AddCookie(&http.Cookie{Name: appSessionCookieName, Value: adminTok})
	if got := readSessionTokenForRequest(apiReq); got != "" {
		t.Fatalf("expected readSessionTokenForRequest to ignore puqnas_app_session for /api/*, got %q", got)
	}
}
