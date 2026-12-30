// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func TestKernelTuningAPIRBACAndPayload(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)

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
	srv.httpServer.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/kernel-tuning", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth kernel-tuning GET, got %d", rec.Code)
	}

	// 2. Viewer without control_panel -> 403
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/kernel-tuning", nil)
	req.AddCookie(viewerCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer kernel-tuning GET, got %d", rec.Code)
	}

	// 3. Operator with control_panel -> 200 GET, 403 POST apply
	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/kernel-tuning", nil)
	req.AddCookie(operatorCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for operator kernel-tuning GET, got %d: %s", rec.Code, rec.Body.String())
	}
	var rep system.KernelTuningReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode KernelTuningReport: %v", err)
	}
	if rep.Profile == "" || len(rep.Parameters) == 0 {
		t.Fatalf("unexpected empty kernel tuning report: %+v", rep)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/system/kernel-tuning/apply", nil)
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(operatorCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin kernel-tuning POST apply, got %d", rec.Code)
	}

	// 4. Admin -> 200 GET
	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/kernel-tuning", nil)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin kernel-tuning GET, got %d", rec.Code)
	}

	// 5. Operator PUT -> 403 Forbidden
	req = httptest.NewRequest(http.MethodPut, "/api/v1/system/kernel-tuning", bytes.NewBufferString(`{"mode":"standard"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(operatorCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator kernel-tuning PUT, got %d", rec.Code)
	}

	// 6. Admin invalid mode PUT -> 400 Bad Request
	req = httptest.NewRequest(http.MethodPut, "/api/v1/system/kernel-tuning", bytes.NewBufferString(`{"mode":"turbo_invalid"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode PUT, got %d", rec.Code)
	}

	// 6b. Admin invalid writeback_mode PUT -> 400 Bad Request
	req = httptest.NewRequest(http.MethodPut, "/api/v1/system/kernel-tuning", bytes.NewBufferString(`{"mode":"standard","writeback_mode":"invalid_wb"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid writeback_mode PUT, got %d", rec.Code)
	}

	// 7. Admin valid PUT -> 200 OK & persisted
	req = httptest.NewRequest(http.MethodPut, "/api/v1/system/kernel-tuning", bytes.NewBufferString(`{"mode":"standard","writeback_mode":"smooth","nic_optimization_enabled":false,"kvm_optimization_enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid admin kernel-tuning PUT, got %d: %s", rec.Code, rec.Body.String())
	}
	var updated system.KernelTuningReport
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated report: %v", err)
	}
	if updated.ConfiguredMode != system.ProfileStandard || updated.Profile != system.ProfileStandard || updated.WritebackMode != system.WritebackSmooth || updated.EffectiveWriteback != system.WritebackSmooth || updated.DirtyBytes != 256*1024*1024 || updated.NICOptimizationEnabled {
		t.Fatalf("unexpected updated report: %+v", updated)
	}
}
