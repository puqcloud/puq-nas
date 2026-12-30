// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppProxyErrorRendersJSONForAPIAndHTMLForBrowser(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.mu.Lock()
	mgr.installed["puq-nas-app-example-port-probe"] = &InstalledApp{
		Manifest: AppManifest{
			ID:   "puq-nas-app-example-port-probe",
			Name: "Port Probe",
			Windows: []WindowSpec{
				{ID: "admin", Path: "/admin", Role: "admin"},
			},
		},
		Status: "running",
	}
	mgr.mu.Unlock()

	srv := NewServer(mgr)
	h := srv.Handler()

	// 1. API / programmatic request (no Accept: text/html) receives JSON.
	apiReq := httptest.NewRequest(http.MethodGet, "/app/puq-nas-app-example-port-probe/admin/", nil)
	apiReq.Header.Set("X-PUQ-Is-Admin", "true")
	apiReq.Header.Set("X-PUQ-User", "admin")
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for missing socket, got %d", apiRec.Code)
	}
	if ct := apiRec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("expected application/json for API client, got %q", ct)
	}

	// 2. Browser/iframe request receives themed HTML status page (never invisible raw JSON).
	htmlReq := httptest.NewRequest(http.MethodGet, "/app/puq-nas-app-example-port-probe/admin/", nil)
	htmlReq.Header.Set("X-PUQ-Is-Admin", "true")
	htmlReq.Header.Set("X-PUQ-User", "admin")
	htmlReq.Header.Set("Accept", "text/html,application/xhtml+xml")
	htmlReq.Header.Set("Sec-Fetch-Dest", "iframe")
	htmlRec := httptest.NewRecorder()
	h.ServeHTTP(htmlRec, htmlReq)
	if htmlRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for missing socket, got %d", htmlRec.Code)
	}
	if ct := htmlRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("expected text/html for browser iframe, got %q", ct)
	}
	body := htmlRec.Body.String()
	if !strings.Contains(body, "<!doctype html>") || !strings.Contains(body, "Retry Now") {
		t.Fatalf("expected styled HTML status page with Retry Now, got: %s", body)
	}
	if !strings.Contains(body, "application backend unavailable (request_id=") {
		t.Fatalf("expected sanitized request_id diagnostic detail in HTML body, got: %s", body)
	}
	if strings.Contains(body, "/tmp/") || strings.Contains(body, filepath.Base("app.sock")) {
		t.Fatalf("unexpected internal filesystem path leaked in HTML body: %s", body)
	}
}
