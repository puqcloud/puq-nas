// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/events"
	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
)

func newTestRBACRuntimeServer(t *testing.T) (*Server, *runtime.Manager) {
	t.Helper()
	md0 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(md0, "config"), 0o755)
	_ = boot.AtomicWriteBootState(md0, boot.BootState{ActiveSlot: "slot-a", OSVersion: "0.10.0-dev"})

	rt := runtime.NewManager(md0, "slot-a")
	hash, err := installer.HashPasswordPBKDF2("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	var vMu sync.Mutex
	vaultFiles := map[string][]byte{}
	rt.ConfigureMemoryAuth(
		hash,
		func(relPath string) ([]byte, error) {
			vMu.Lock()
			defer vMu.Unlock()
			b, ok := vaultFiles[relPath]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(relPath string, data []byte) error {
			vMu.Lock()
			defer vMu.Unlock()
			vaultFiles[relPath] = append([]byte(nil), data...)
			return nil
		},
	)
	srv := NewRuntimeServer(DefaultAddr, nil, rt)
	secCfg := rt.GetSecurityConfig()
	secCfg.General.SkipIPCheck = true
	_, _ = rt.UpdateSecurityConfig(secCfg)
	return srv, rt
}

func TestRBACNonAdminIsolationPersonalAndGatewayHeaders(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)

	_, err := rt.CreateUser(runtime.CreateUserRequest{
		Username:    "alice",
		Description: "Standard User",
		Email:       "alice@example.com",
		Password:    "StrongVault99!",
	})
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}

	adminTok, _, err := rt.Login("admin", "AdminPass123!", "10.1.0.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	aliceTok, _, err := rt.Login("alice", "StrongVault99!", "10.1.0.2")
	if err != nil {
		t.Fatalf("alice login: %v", err)
	}

	doReq := func(tok, method, target, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		if tok != "" {
			r.Header.Set("Origin", "http://"+r.Host)
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		return rec
	}

	// 1. Standard non-admin user alice is denied admin & unpermitted app APIs (403 Forbidden).
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/users"},
		{http.MethodGet, "/api/v1/system/power/preflight"},
		{http.MethodPost, "/api/v1/system/reboot"},
		{http.MethodGet, "/api/v1/system/telemetry"},
		{http.MethodGet, "/api/v1/system/tasks"},
		{http.MethodGet, "/api/v1/services"},
		{http.MethodGet, "/api/v1/system/regional"},
	} {
		rec := doReq(aliceTok, tc.method, tc.path, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("alice %s %s expected 403, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 2. Standard non-admin user alice can read & update her own Personal profile and preferences (200 OK).
	recPers := doReq(aliceTok, http.MethodGet, "/api/v1/user/personal", "")
	if recPers.Code != http.StatusOK {
		t.Fatalf("alice GET /api/v1/user/personal expected 200, got %d: %s", recPers.Code, recPers.Body.String())
	}
	recUpd := doReq(aliceTok, http.MethodPut, "/api/v1/user/personal/account", `{"description":"Media Editor","email":"alice@nas.local"}`)
	if recUpd.Code != http.StatusOK {
		t.Fatalf("alice PUT /api/v1/user/personal/account expected 200, got %d: %s", recUpd.Code, recUpd.Body.String())
	}

	// 3. Granting resource_monitor to alice via admin immediately enables telemetry/tasks (200),
	//    only shows her own session in telemetry, and still blocks killing processes (403).
	if _, err := rt.UpdateUser("alice", runtime.UpdateUserRequest{
		AppPerms: map[string]string{runtime.AppResourceMonitor: runtime.AppPermAllow},
	}); err != nil {
		t.Fatalf("grant resource_monitor: %v", err)
	}
	recTel := doReq(aliceTok, http.MethodGet, "/api/v1/system/telemetry", "")
	if recTel.Code != http.StatusOK {
		t.Fatalf("alice GET /api/v1/system/telemetry after grant expected 200, got %d: %s", recTel.Code, recTel.Body.String())
	}
	var telBody struct {
		Sessions []runtime.SessionSummary `json:"sessions"`
	}
	if err := json.NewDecoder(recTel.Body).Decode(&telBody); err != nil {
		t.Fatal(err)
	}
	for _, sess := range telBody.Sessions {
		if sess.Username != "alice" {
			t.Fatalf("non-admin telemetry leaked session for %q", sess.Username)
		}
	}
	if recEnd := doReq(aliceTok, http.MethodPost, "/api/v1/system/tasks/999999/end", ""); recEnd.Code != http.StatusForbidden {
		t.Fatalf("expected non-admin task termination 403, got %d", recEnd.Code)
	}

	// 4. Admin retains full access everywhere (including killing/reading).
	if recAdminUsers := doReq(adminTok, http.MethodGet, "/api/v1/users", ""); recAdminUsers.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/users expected 200, got %d", recAdminUsers.Code)
	}

	// 5. Gateway strips spoofed X-PUQ-* headers and injects authoritative caller identity headers.
	tmp := t.TempDir()
	sysSock := filepath.Join(tmp, "system.sock")
	coreSock := filepath.Join(tmp, "core.sock")
	sysLn, err := svc.ListenUnix(sysSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	sysMux := http.NewServeMux()
	sysMux.HandleFunc("GET /internal/v1/session/validate", func(w http.ResponseWriter, r *http.Request) {
		vs := rt.ResolveSessionInfo(r.Header.Get("X-Session-Token"))
		svc.WriteJSON(w, http.StatusOK, vs)
	})
	sysSrv := &http.Server{Handler: sysMux}
	defer func() { _ = sysSrv.Close() }()
	go func() { _ = sysSrv.Serve(sysLn) }()

	coreLn, err := svc.ListenUnix(coreSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	var seenUser, seenAdmin string
	coreMux := http.NewServeMux()
	coreMux.HandleFunc("GET /api/v1/storage/ping", func(w http.ResponseWriter, r *http.Request) {
		seenUser = r.Header.Get("X-PUQ-User")
		seenAdmin = r.Header.Get("X-PUQ-Is-Admin")
		svc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	coreSrv := &http.Server{Handler: coreMux}
	defer func() { _ = coreSrv.Close() }()
	go func() { _ = coreSrv.Serve(coreLn) }()

	gw := NewGateway(GatewayConfig{
		SystemSock:  sysSock,
		StorageSock: coreSock,
	})
	pubTS := httptest.NewServer(gw.PublicHandler())
	defer pubTS.Close()

	req, _ := http.NewRequest(http.MethodGet, pubTS.URL+"/api/v1/storage/ping", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: aliceTok})
	req.Header.Set("X-PUQ-User", "admin")
	req.Header.Set("X-PUQ-Is-Admin", "true")
	cli := &http.Client{Timeout: 5 * time.Second}
	res, err := cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if seenUser != "alice" || seenAdmin != "false" {
		t.Fatalf("expected stripped+authoritative headers X-PUQ-User=alice X-PUQ-Is-Admin=false, got user=%q admin=%q", seenUser, seenAdmin)
	}
}

func TestEmailValidationAdmin2FAAndHTTPTOTPLogin(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)

	_, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "bob",
		Email:    "bob@example.com",
		Password: "StrongVault99!",
	})
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	adminTok, _, err := rt.Login("admin", "AdminPass123!", "10.1.0.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	bobTok, _, err := rt.Login("bob", "StrongVault99!", "10.1.0.2")
	if err != nil {
		t.Fatalf("bob login: %v", err)
	}

	doReq := func(tok, method, target, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		if tok != "" {
			r.Header.Set("Origin", "http://"+r.Host)
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		return rec
	}

	// 1. Invalid email rejection on personal account, user update, and preferences.
	if rec := doReq(bobTok, http.MethodPut, "/api/v1/user/personal/account", `{"description":"Ops","email":"not-an-email"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("personal invalid email expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(adminTok, http.MethodPut, "/api/v1/users/bob", `{"email":"bad@localhost"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("admin update invalid email expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(bobTok, http.MethodPut, "/api/v1/user/preferences", `{"theme":"light","email_accounts":[{"id":"1","email":"bad"}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("prefs invalid email expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Non-admin cannot call admin 2FA management endpoints.
	if rec := doReq(bobTok, http.MethodPost, "/api/v1/users/bob/2fa/setup", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/v1/users/bob/2fa/setup expected 403, got %d", rec.Code)
	}
	if rec := doReq(bobTok, http.MethodPost, "/api/v1/users/bob/2fa/disable", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/v1/users/bob/2fa/disable expected 403, got %d", rec.Code)
	}

	// 3. Admin sets up & enables 2FA for bob.
	recSetup := doReq(adminTok, http.MethodPost, "/api/v1/users/bob/2fa/setup", "")
	if recSetup.Code != http.StatusOK {
		t.Fatalf("admin 2fa setup expected 200, got %d: %s", recSetup.Code, recSetup.Body.String())
	}
	var setupPayload struct {
		Secret     string `json:"secret"`
		OtpauthURL string `json:"otpauth_url"`
	}
	if err := json.NewDecoder(recSetup.Body).Decode(&setupPayload); err != nil {
		t.Fatal(err)
	}
	if setupPayload.Secret == "" || !strings.HasPrefix(setupPayload.OtpauthURL, "otpauth://totp/") {
		t.Fatalf("unexpected setup payload: %+v", setupPayload)
	}
	code, err := runtime.ComputeTOTPCode(setupPayload.Secret, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if recVerify := doReq(adminTok, http.MethodPost, "/api/v1/users/bob/2fa/verify", `{"code":"`+code+`"}`); recVerify.Code != http.StatusOK {
		t.Fatalf("admin 2fa verify expected 200, got %d: %s", recVerify.Code, recVerify.Body.String())
	}

	// 4. HTTP /api/v1/auth/login TOTP flow: password only -> 401 two_fa_required, wrong code -> 401 field=totp_code, valid code -> 200 OK with session cookie.
	recNoTotp := doReq("", http.MethodPost, "/api/v1/auth/login", `{"username":"bob","password":"StrongVault99!"}`)
	if recNoTotp.Code != http.StatusUnauthorized {
		t.Fatalf("login without TOTP expected 401, got %d: %s", recNoTotp.Code, recNoTotp.Body.String())
	}
	var noTotpPayload struct {
		TwoFARequired bool   `json:"two_fa_required"`
		Field         string `json:"field"`
	}
	_ = json.NewDecoder(recNoTotp.Body).Decode(&noTotpPayload)
	if !noTotpPayload.TwoFARequired || noTotpPayload.Field != "totp_code" {
		t.Fatalf("expected two_fa_required=true and field=totp_code, got %+v", noTotpPayload)
	}

	wrongCode := "000000"
	if code == wrongCode {
		wrongCode = "111111"
	}
	recWrong := doReq("", http.MethodPost, "/api/v1/auth/login", `{"username":"bob","password":"StrongVault99!","totp_code":"`+wrongCode+`"}`)
	if recWrong.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong TOTP expected 401, got %d", recWrong.Code)
	}
	var wrongPayload struct {
		TwoFARequired bool   `json:"two_fa_required"`
		Field         string `json:"field"`
	}
	_ = json.NewDecoder(recWrong.Body).Decode(&wrongPayload)
	if wrongPayload.TwoFARequired || wrongPayload.Field != "totp_code" {
		t.Fatalf("expected two_fa_required=false and field=totp_code, got %+v", wrongPayload)
	}

	// Reusing the 2FA setup code for login must be rejected (401); next time-step code succeeds.
	if recSetupReuse := doReq("", http.MethodPost, "/api/v1/auth/login", `{"username":"bob","password":"StrongVault99!","totp_code":"`+code+`"}`); recSetupReuse.Code != http.StatusUnauthorized {
		t.Fatalf("login reusing setup TOTP expected 401, got %d: %s", recSetupReuse.Code, recSetupReuse.Body.String())
	}
	nextCode, err := runtime.ComputeTOTPCode(setupPayload.Secret, time.Now().UTC().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	recGood := doReq("", http.MethodPost, "/api/v1/auth/login", `{"username":"bob","password":"StrongVault99!","totp_code":"`+nextCode+`"}`)
	if recGood.Code != http.StatusOK {
		t.Fatalf("login with valid TOTP expected 200, got %d: %s", recGood.Code, recGood.Body.String())
	}
	if len(recGood.Result().Cookies()) == 0 {
		t.Fatal("expected session cookie after successful TOTP login")
	}

	// 5. Admin disables 2FA for bob -> login without TOTP succeeds again.
	if recDis := doReq(adminTok, http.MethodPost, "/api/v1/users/bob/2fa/disable", ""); recDis.Code != http.StatusOK {
		t.Fatalf("admin 2fa disable expected 200, got %d: %s", recDis.Code, recDis.Body.String())
	}
	if recNoTotpAfter := doReq("", http.MethodPost, "/api/v1/auth/login", `{"username":"bob","password":"StrongVault99!"}`); recNoTotpAfter.Code != http.StatusOK {
		t.Fatalf("login without TOTP after disable expected 200, got %d: %s", recNoTotpAfter.Code, recNoTotpAfter.Body.String())
	}
}

func TestNonAdminVersionHealthzAndSSEFilter(t *testing.T) {
	filter := buildPublicSSEFilter(runtime.ValidatedSession{
		Username: "test",
		UID:      1001,
		IsAdmin:  false,
	})

	if _, ok := filter(events.Event{Type: "system.update", Payload: map[string]any{"version": "0.17.1013"}}); ok {
		t.Fatal("expected system.update to be dropped for non-admin")
	}
	if _, ok := filter(events.Event{Type: "docker.tasks", Payload: map[string]any{"id": "d1"}}); ok {
		t.Fatal("expected docker.tasks to be dropped for non-admin without Container Manager")
	}
	if _, ok := filter(events.Event{Type: "job.updated", Payload: map[string]any{"id": "j1", "owner": "admin"}}); ok {
		t.Fatal("expected foreign job.updated to be dropped for non-admin")
	}
	if _, ok := filter(events.Event{Type: "job.updated", Payload: map[string]any{"id": "j2", "owner": "test"}}); !ok {
		t.Fatal("expected own job.updated to pass for non-admin")
	}
	if ev, ok := filter(events.Event{Type: "sessions.changed", Payload: map[string]any{"user": "admin"}}); !ok {
		t.Fatal("expected sessions.changed to pass with nil payload")
	} else if ev.Payload != nil {
		t.Fatalf("expected sessions.changed payload redacted to nil, got %+v", ev.Payload)
	}
}
