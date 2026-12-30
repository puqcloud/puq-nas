// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func TestNetworkAndTerminalSNMPRoutesRBAC(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)

	if _, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "bob",
		Password: "StrongVault99!",
	}); err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	adminTok, _, err := rt.Login("admin", "AdminPass123!", "10.2.0.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	bobTok, _, err := rt.Login("bob", "StrongVault99!", "10.2.0.2")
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

	// 1. Non-admin bob is denied Network and Terminal/SNMP endpoints (403 Forbidden).
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/system/network", ""},
		{http.MethodPut, "/api/v1/system/network", `{"config":{"hostname":"bad"}}`},
		{http.MethodPost, "/api/v1/system/network/confirm", `{"pending_id":"x"}`},
		{http.MethodGet, "/api/v1/system/terminal-snmp", ""},
		{http.MethodPut, "/api/v1/system/terminal-snmp", `{"ssh_enabled":false}`},
		{http.MethodGet, "/api/v1/system/terminal-snmp/mib", ""},
	} {
		rec := doReq(bobTok, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("bob %s %s expected 403, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 2. Admin can read Network overview & MIB.
	if recNet := doReq(adminTok, http.MethodGet, "/api/v1/system/network", ""); recNet.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/system/network expected 200, got %d: %s", recNet.Code, recNet.Body.String())
	}
	if recMIB := doReq(adminTok, http.MethodGet, "/api/v1/system/terminal-snmp/mib", ""); recMIB.Code != http.StatusOK || !strings.Contains(recMIB.Body.String(), "PUQ-NAS-MIB") {
		t.Fatalf("admin GET /api/v1/system/terminal-snmp/mib failed: %d", recMIB.Code)
	}

	// 3. Admin Terminal & SNMP validation error returns 400; valid disable returns 200.
	if recBad := doReq(adminTok, http.MethodPut, "/api/v1/system/terminal-snmp", `{"ssh_enabled":true,"ssh_port":99999}`); recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid SSH port, got %d", recBad.Code)
	}
	recOK := doReq(adminTok, http.MethodPut, "/api/v1/system/terminal-snmp", `{"ssh_enabled":false,"ssh_port":22,"ssh_cipher_profile":"high","snmp_enabled":false}`)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on disabled terminal/snmp save, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var st runtime.TerminalSNMPStatus
	if err := json.NewDecoder(recOK.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Config.SSHPort != 22 {
		t.Fatalf("expected SSHPort 22, got %d", st.Config.SSHPort)
	}
}
