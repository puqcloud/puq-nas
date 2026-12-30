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
		Status: "running",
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
}
