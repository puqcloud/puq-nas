// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
)

func TestIdentityHTTPFlowAndNonAdminRejection(t *testing.T) {
	mgr := runtime.NewManager(t.TempDir(), "slot-a")
	adminHash, err := installer.HashPasswordPBKDF2("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	memVault := map[string][]byte{}
	mgr.ConfigureMemoryAuth(
		adminHash,
		func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			b, ok := memVault[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			memVault[rel] = append([]byte(nil), data...)
			return nil
		},
	)
	srv := NewRuntimeServer(":0", nil, mgr)

	adminTok, _, err := srv.runtime.Login("admin", "AdminPass123!", "192.0.2.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}

	// Create group.
	doJSON := func(method, target, tok string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+req.Host)
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
		}
		rr := httptest.NewRecorder()
		srv.httpServer.Handler.ServeHTTP(rr, req)
		return rr
	}

	rr := doJSON(http.MethodPost, "/api/v1/groups", adminTok, map[string]any{
		"name":        "qa",
		"description": "QA Team",
		"folder_perms": map[string]string{
			"builds": runtime.FolderPermReadOnly,
		},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/groups -> %d: %s", rr.Code, rr.Body.String())
	}

	// Create regular user.
	rr = doJSON(http.MethodPost, "/api/v1/users", adminTok, map[string]any{
		"username": "bob",
		"email":    "bob@example.org",
		"password": "StrongUser99!",
		"groups":   []string{"qa"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/users -> %d: %s", rr.Code, rr.Body.String())
	}

	// Non-admin user cannot call admin User & Group endpoints.
	bobTok, _, err := srv.runtime.Login("bob", "StrongUser99!", "192.0.2.1")
	if err != nil {
		t.Fatalf("bob login: %v", err)
	}
	rr = doJSON(http.MethodGet, "/api/v1/users", bobTok, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin GET /api/v1/users, got %d", rr.Code)
	}

	// Admin can generate password & preview effective profile.
	rr = doJSON(http.MethodPost, "/api/v1/users/generate-password", adminTok, map[string]int{"length": 16})
	if rr.Code != http.StatusOK {
		t.Fatalf("generate-password -> %d", rr.Code)
	}
	rr = doJSON(http.MethodPost, "/api/v1/users/preview", adminTok, map[string]any{
		"groups":    []string{"qa"},
		"folder_ids": []string{"builds"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("preview -> %d: %s", rr.Code, rr.Body.String())
	}

	// Admin updates policy & deletes user/group.
	pol := runtime.DefaultAuthPolicy()
	pol.PasswordSettings.RequireSpecialChar = true
	rr = doJSON(http.MethodPut, "/api/v1/auth/policy", adminTok, pol)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/auth/policy -> %d: %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(http.MethodDelete, "/api/v1/users/bob", adminTok, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/users/bob -> %d: %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(http.MethodDelete, "/api/v1/groups/qa", adminTok, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/groups/qa -> %d: %s", rr.Code, rr.Body.String())
	}
}
