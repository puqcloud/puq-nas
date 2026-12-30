// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/puqcloud/puq-nas/internal/drivers"
	"github.com/puqcloud/puq-nas/internal/runtime"
)

func TestDriverManagerAPIRBACAndLicenseGate(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)
	tmp := t.TempDir()
	optMan := filepath.Join(tmp, "optional.json")
	_ = os.WriteFile(optMan, []byte(`{"kernel_release":"6.12.117+deb13-amd64","drivers":{}}`), 0o644)
	srv.drivers = drivers.NewManager(rt, drivers.ManagerOptions{
		OptionalManifestPath: optMan,
		CDIDir:               filepath.Join(tmp, "cdi"),
		SysRoot:              filepath.Join(tmp, "sys"),
		ProcRoot:             filepath.Join(tmp, "proc"),
		DevRoot:              filepath.Join(tmp, "dev"),
		ResolveSystemAppsDir: func() (string, error) { return filepath.Join(tmp, "puq-system"), nil },
		InsmodRunner:         func(_ context.Context, _ string) error { return nil },
		RmmodRunner:          func(_ context.Context, _ string) error { return nil },
	})

	if _, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "operator",
		Email:    "operator@example.com",
		Password: "Secret123!",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.UpdateUser("operator", runtime.UpdateUserRequest{
		AppPerms: map[string]string{runtime.AppControlPanel: runtime.AppPermAllow},
	}); err != nil {
		t.Fatal(err)
	}

	adminTok, _, err := rt.Login("admin", "AdminPass123!", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	opTok, _, err := rt.Login("operator", "Secret123!", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := &http.Cookie{Name: sessionCookieName, Value: adminTok}
	opCookie := &http.Cookie{Name: sessionCookieName, Value: opTok}

	// Unauth -> 401
	rec := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/drivers", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Non-admin operator GET -> 403 (admin-only configuration surface)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/drivers", nil)
	req.AddCookie(opCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator GET /api/v1/drivers, got %d: %s", rec.Code, rec.Body.String())
	}

	// Non-admin install -> 403
	req = httptest.NewRequest(http.MethodPost, "/api/v1/drivers/virtio-qemu-guest/install", nil)
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(opCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin install, got %d", rec.Code)
	}

	// Admin install before license acceptance -> 428 Precondition Required
	req = httptest.NewRequest(http.MethodPost, "/api/v1/drivers/virtio-qemu-guest/install", nil)
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 before EULA accept, got %d: %s", rec.Code, rec.Body.String())
	}

	// Admin accept license -> 200
	acceptBody, _ := json.Marshal(map[string]string{"package_id": "virtio-qemu-guest"})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/drivers/licenses/accept", bytes.NewReader(acceptBody))
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on license accept, got %d: %s", rec.Code, rec.Body.String())
	}

	// Admin install after license acceptance -> 200
	req = httptest.NewRequest(http.MethodPost, "/api/v1/drivers/virtio-qemu-guest/install", nil)
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on install after license accept, got %d: %s", rec.Code, rec.Body.String())
	}
}
