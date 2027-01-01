// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppProxyRBACRoleHeaderPathTraversalAndResponseSanitization(t *testing.T) {
	dataDir, err := os.MkdirTemp("", "pa-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	mgr := NewManager("", "", "", dataDir, t.TempDir())
	appID := "notes-app"
	instDir := filepath.Join(dataDir, appID, "primary-puq")
	if err := os.MkdirAll(instDir, 0o750); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(instDir, "app.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var gotRole string
	var gotPath string
	backend := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotRole = r.Header.Get("X-PUQ-Role")
			gotPath = r.URL.Path
			w.Header().Set("Content-Security-Policy", "default-src * 'unsafe-inline'")
			w.Header().Set("Referrer-Policy", "unsafe-url")
			http.SetCookie(w, &http.Cookie{Name: "app_internal", Value: "1", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = backend.Serve(ln) }()
	defer func() { _ = backend.Close() }()

	mgr.mu.Lock()
	mgr.installed[appID] = &InstalledApp{
		ID: appID,
		Manifest: AppManifest{
			ID:            appID,
			Name:          "Notes",
			ExecutionMode: "shared-personal",
			Windows: []WindowSpec{
				{ID: "main", Path: "/", Role: "user"},
				{ID: "admin", Path: "/admin", Role: "admin"},
			},
		},
		IconData:      []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`),
		IconMediaType: "image/svg+xml",
		Status:        "running",
	}
	mgr.mu.Unlock()

	srv := NewServer(mgr)
	h := srv.Handler()

	// 1. Non-admin user receives X-PUQ-Role: user (never hardcoded admin), and container CSP/Referrer-Policy are stripped.
	userReq := httptest.NewRequest(http.MethodGet, "/app/"+appID+"/workspace", nil)
	userReq.Header.Set("X-PUQ-User", "alice")
	userReq.Header.Set("X-PUQ-Is-Admin", "false")
	userReq.Header.Set("X-PUQ-App-Endpoints", "main")
	userRec := httptest.NewRecorder()
	h.ServeHTTP(userRec, userReq)
	if userRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for user app request, got %d (%s)", userRec.Code, userRec.Body.String())
	}
	if gotRole != "user" {
		t.Fatalf("expected X-PUQ-Role=user for non-admin, got %q", gotRole)
	}
	if gotPath != "/workspace" {
		t.Fatalf("expected normalized upstream path /workspace, got %q", gotPath)
	}
	if csp := userRec.Header().Get("Content-Security-Policy"); csp != "" {
		t.Fatalf("expected container Content-Security-Policy to be stripped, got %q", csp)
	}
	if rp := userRec.Header().Get("Referrer-Policy"); rp != "" {
		t.Fatalf("expected container Referrer-Policy to be stripped, got %q", rp)
	}
	if sc := userRec.Header().Get("Set-Cookie"); !strings.Contains(sc, "Path=/app/"+appID+"/") {
		t.Fatalf("expected container Set-Cookie Path=/app/%s/, got %q", appID, sc)
	}

	// 2. Non-admin trying /admin directly is denied (403), and path traversal (/public/../admin) is blocked/redirected cleanly.
	adminReq := httptest.NewRequest(http.MethodGet, "/app/"+appID+"/admin", nil)
	adminReq.Header.Set("X-PUQ-User", "alice")
	adminReq.Header.Set("X-PUQ-Is-Admin", "false")
	adminReq.Header.Set("X-PUQ-App-Endpoints", "main")
	adminRec := httptest.NewRecorder()
	h.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin /admin, got %d", adminRec.Code)
	}

	travReq := httptest.NewRequest(http.MethodGet, "/app/"+appID+"/public/../admin", nil)
	travReq.Header.Set("X-PUQ-User", "alice")
	travReq.Header.Set("X-PUQ-Is-Admin", "false")
	travReq.Header.Set("X-PUQ-App-Endpoints", "main")
	travRec := httptest.NewRecorder()
	h.ServeHTTP(travRec, travReq)
	if travRec.Code != http.StatusForbidden && travRec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("expected 403 or 307 canonical redirect for path traversal into /admin, got %d", travRec.Code)
	}

	// 3. Internal /_puq/* callback paths are blocked through the app proxy (404).
	puqReq := httptest.NewRequest(http.MethodGet, "/app/"+appID+"/_puq/v1/tasks", nil)
	puqReq.Header.Set("X-PUQ-User", "alice")
	puqReq.Header.Set("X-PUQ-Is-Admin", "false")
	puqReq.Header.Set("X-PUQ-App-Endpoints", "main")
	puqRec := httptest.NewRecorder()
	h.ServeHTTP(puqRec, puqReq)
	if puqRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /_puq/* through proxy, got %d", puqRec.Code)
	}

	// 4. App icon endpoint allows permitted non-admin user (200) and hides unpermitted app (404).
	iconNoPermReq := httptest.NewRequest(http.MethodGet, "/api/v1/apps/"+appID+"/icon", nil)
	iconNoPermReq.Header.Set("X-PUQ-User", "alice")
	iconNoPermReq.Header.Set("X-PUQ-Is-Admin", "false")
	iconNoPermRec := httptest.NewRecorder()
	h.ServeHTTP(iconNoPermRec, iconNoPermReq)
	if iconNoPermRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unpermitted user icon request, got %d", iconNoPermRec.Code)
	}

	iconPermReq := httptest.NewRequest(http.MethodGet, "/api/v1/apps/"+appID+"/icon", nil)
	iconPermReq.Header.Set("X-PUQ-User", "alice")
	iconPermReq.Header.Set("X-PUQ-Is-Admin", "false")
	iconPermReq.Header.Set("X-PUQ-Allowed-Apps", "app:"+appID+":main")
	iconPermRec := httptest.NewRecorder()
	h.ServeHTTP(iconPermRec, iconPermReq)
	if iconPermRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for permitted non-admin user icon request, got %d", iconPermRec.Code)
	}
}

func TestAppProxyHTMLNoCacheAndImmutableAssets(t *testing.T) {
	dataDir, err := os.MkdirTemp("", "pa-cache-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	mgr := NewManager("", "", "", dataDir, t.TempDir())
	appID := "notes-app"
	instDir := filepath.Join(dataDir, appID, "primary-puq")
	if err := os.MkdirAll(instDir, 0o750); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(instDir, "app.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	backend := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".js") {
				w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				_, _ = w.Write([]byte("console.log(1)"))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "max-age=3600")
			_, _ = w.Write([]byte("<!doctype html><html></html>"))
		}),
	}
	go func() { _ = backend.Serve(ln) }()
	defer func() { _ = backend.Close() }()

	mgr.mu.Lock()
	mgr.installed[appID] = &InstalledApp{
		ID: appID,
		Manifest: AppManifest{
			ID:            appID,
			Name:          "Notes",
			ExecutionMode: "shared-personal",
			Windows:       []WindowSpec{{ID: "main", Path: "/", Role: "user"}},
		},
		Status: "running",
	}
	mgr.mu.Unlock()

	h := NewServer(mgr).Handler()

	htmlReq := httptest.NewRequest(http.MethodGet, "/app/"+appID+"/", nil)
	htmlReq.Header.Set("X-PUQ-User", "alice")
	htmlReq.Header.Set("X-PUQ-Is-Admin", "false")
	htmlReq.Header.Set("X-PUQ-App-Endpoints", "main")
	htmlRec := httptest.NewRecorder()
	h.ServeHTTP(htmlRec, htmlReq)
	if htmlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for html, got %d", htmlRec.Code)
	}
	if got := htmlRec.Header().Get("Cache-Control"); got != "no-store, no-cache, must-revalidate, max-age=0" {
		t.Fatalf("expected strict no-store Cache-Control for proxied html, got %q", got)
	}
	if got := htmlRec.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("expected Pragma=no-cache for proxied html, got %q", got)
	}

	jsReq := httptest.NewRequest(http.MethodGet, "/app/"+appID+"/assets/index-v1.0.0.js", nil)
	jsReq.Header.Set("X-PUQ-User", "alice")
	jsReq.Header.Set("X-PUQ-Is-Admin", "false")
	jsReq.Header.Set("X-PUQ-App-Endpoints", "main")
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, jsReq)
	if jsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for js, got %d", jsRec.Code)
	}
	if got := jsRec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("expected immutable Cache-Control preserved for js asset, got %q", got)
	}
}

func TestAppProxyErrorPageUsesCSPNonceAndZeroInlineScripts(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.mu.Lock()
	mgr.installed["notes-app"] = &InstalledApp{
		ID: "notes-app",
		Manifest: AppManifest{
			ID:            "notes-app",
			Name:          "Notes",
			ExecutionMode: "shared-service",
			Windows:       []WindowSpec{{ID: "main", Path: "/", Role: "user"}},
		},
		Status: "starting",
	}
	mgr.mu.Unlock()

	h := NewServer(mgr).Handler()
	req := httptest.NewRequest(http.MethodGet, "/app/notes-app/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-PUQ-User", "admin")
	req.Header.Set("X-PUQ-Is-Admin", "true")
	req.Header.Set("X-PUQ-CSP-Nonce", "AbCdEf0123456789xyz")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 starting page, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<style nonce="AbCdEf0123456789xyz">`) {
		t.Fatalf("expected <style nonce=\"...\"> in proxy error page")
	}
	if !strings.Contains(body, `<meta http-equiv="refresh" content="`) {
		t.Fatalf("expected meta refresh in starting proxy page, got %q", body)
	}
	if strings.Contains(body, "<script") || strings.Contains(body, "onclick=") {
		t.Fatalf("proxy error page must not contain inline scripts or handlers under script-src 'self': %q", body)
	}
}
