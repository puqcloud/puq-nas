// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/notifications"
	"github.com/puqcloud/puq-nas/internal/runtime"
)

func TestNotificationSettingsAndHistoryDeleteAPI(t *testing.T) {
	srv, rt := newTestRBACRuntimeServer(t)

	if _, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "bob",
		Password: "StrongVault99!",
	}); err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	adminTok, _, err := rt.Login("admin", "AdminPass123!", "10.30.0.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	bobTok, _, err := rt.Login("bob", "StrongVault99!", "10.30.0.2")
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

	// Non-admin bob cannot read or update notification settings or delete items.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/notifications/settings", ""},
		{http.MethodPut, "/api/v1/notifications/settings", `{}`},
		{http.MethodPost, "/api/v1/notifications/delete", `{"ids":["n-1"]}`},
	} {
		rec := doReq(bobTok, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("bob %s %s expected 403, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Admin reads settings & catalog.
	rec := doReq(adminTok, http.MethodGet, "/api/v1/notifications/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET settings expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Settings     map[string]any `json:"settings"`
		EventCatalog []any          `json:"event_catalog"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if len(payload.EventCatalog) < 20 {
		t.Fatalf("expected full event catalog, got %d", len(payload.EventCatalog))
	}

	// Add and selectively delete a notification via POST /api/v1/notifications/delete.
	added := srv.notifications.Add("System", "system-unlock", "info", "Vault Ready", "Unlocked", "Slot A", "", "")
	delRec := doReq(adminTok, http.MethodPost, "/api/v1/notifications/delete", `{"ids":["`+added.ID+`"]}`)
	if delRec.Code != http.StatusOK || !strings.Contains(delRec.Body.String(), `"deleted":1`) {
		t.Fatalf("POST /api/v1/notifications/delete failed: %d %s", delRec.Code, delRec.Body.String())
	}

	// Test webhook endpoint against a local httptest server: blocked by default SSRF policy, allowed in loopback test mode.
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer whSrv.Close()

	ssrfRec := doReq(adminTok, http.MethodPost, "/api/v1/notifications/test/webhook",
		`{"webhook":{"id":"wh-tmp","name":"Local","url":"`+whSrv.URL+`","method":"POST","rule_id":"rule-all","enabled":true}}`)
	if ssrfRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 SSRF block for loopback webhook, got %d: %s", ssrfRec.Code, ssrfRec.Body.String())
	}

	notifications.SetAllowLoopbackWebhookForTest(true)
	t.Cleanup(func() { notifications.SetAllowLoopbackWebhookForTest(false) })
	testWHRec := doReq(adminTok, http.MethodPost, "/api/v1/notifications/test/webhook",
		`{"webhook":{"id":"wh-tmp","name":"Local","url":"`+whSrv.URL+`","method":"POST","rule_id":"rule-all","enabled":true}}`)
	if testWHRec.Code != http.StatusOK || !strings.Contains(testWHRec.Body.String(), `"status_code":202`) {
		t.Fatalf("POST /api/v1/notifications/test/webhook failed: %d %s", testWHRec.Code, testWHRec.Body.String())
	}
}
