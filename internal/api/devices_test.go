// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func TestDeviceManagerAPIRBACAndExport(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)
	srv.deviceProbeOpts = system.DeviceProbeOptions{
		RescanHook: func(_ context.Context) error { return nil },
	}

	if _, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "operator",
		Email:    "operator@example.com",
		Password: "Secret123!",
	}); err != nil {
		t.Fatalf("CreateUser operator: %v", err)
	}
	if _, err := rt.UpdateUser("operator", runtime.UpdateUserRequest{
		AppPerms: map[string]string{runtime.AppControlPanel: runtime.AppPermAllow},
	}); err != nil {
		t.Fatalf("UpdateUser operator: %v", err)
	}

	if _, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "viewer",
		Email:    "viewer@example.com",
		Password: "Secret123!",
	}); err != nil {
		t.Fatalf("CreateUser viewer: %v", err)
	}
	if _, err := rt.UpdateUser("viewer", runtime.UpdateUserRequest{
		AppPerms: map[string]string{runtime.AppFileManager: runtime.AppPermAllow},
	}); err != nil {
		t.Fatalf("UpdateUser viewer: %v", err)
	}

	adminTok, _, err := rt.Login("admin", "AdminPass123!", "192.0.2.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	operatorTok, _, err := rt.Login("operator", "Secret123!", "192.0.2.1")
	if err != nil {
		t.Fatalf("operator login: %v", err)
	}
	viewerTok, _, err := rt.Login("viewer", "Secret123!", "192.0.2.1")
	if err != nil {
		t.Fatalf("viewer login: %v", err)
	}

	adminCookie := &http.Cookie{Name: sessionCookieName, Value: adminTok}
	operatorCookie := &http.Cookie{Name: sessionCookieName, Value: operatorTok}
	viewerCookie := &http.Cookie{Name: sessionCookieName, Value: viewerTok}

	// 1. Unauthenticated -> 401
	rec := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/devices", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth devices GET, got %d", rec.Code)
	}

	// 2. Viewer without control_panel permission -> 403
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/devices", nil)
	req.AddCookie(viewerCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer devices GET, got %d", rec.Code)
	}

	// 3. Operator with control_panel permission -> 200 on GET devices & export, 403 on rescan
	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/devices", nil)
	req.AddCookie(operatorCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for operator devices GET, got %d: %s", rec.Code, rec.Body.String())
	}
	var inv system.DeviceInventory
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatalf("decode inventory: %v", err)
	}
	if inv.TotalDevices == 0 || len(inv.Categories) == 0 {
		t.Fatalf("expected non-empty inventory, got %+v", inv)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/system/devices/rescan", nil)
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(operatorCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin rescan, got %d", rec.Code)
	}

	// 4. Admin -> 200 on rescan & export (json + txt)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/system/devices/rescan", nil)
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin rescan, got %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/devices/export?format=txt", nil)
	req.AddCookie(operatorCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for txt export, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), ".txt") {
		t.Fatalf("expected .txt attachment header, got %q", rec.Header().Get("Content-Disposition"))
	}
	if !strings.Contains(rec.Body.String(), "PUQ-NAS Hardware & Driver Report") {
		t.Fatalf("unexpected txt export body")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/devices/export?format=json", nil)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for json export, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), ".json") {
		t.Fatalf("expected .json attachment header, got %q", rec.Header().Get("Content-Disposition"))
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/devices/export?format=xml", nil)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported export format, got %d", rec.Code)
	}
}
