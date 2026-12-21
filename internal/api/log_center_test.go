// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func TestLogCenterHTTPWorkflow(t *testing.T) {
	mgr := runtime.NewManager(t.TempDir(), "slot-a")
	hash, err := installer.HashPasswordPBKDF2("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	vault := map[string][]byte{}
	mgr.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			b, ok := vault[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			vault[rel] = append([]byte(nil), data...)
			return nil
		},
	)

	srv := NewRuntimeServer(":0", nil, mgr)
	adminTok, _, err := mgr.Login("admin", "AdminPass123!", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}

	doJSON := func(method, target string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}

	if rr := doJSON(http.MethodGet, "/api/v1/logs/settings", nil); rr.Code != http.StatusOK {
		t.Fatalf("GET logs/settings -> %d: %s", rr.Code, rr.Body.String())
	}

	cfg := storage.LogSettings{
		MaxTotalMB:       512,
		MaxFileSizeMB:    10,
		MaxRetentionDays: 14,
		CompressRotated:  true,
		MinLevel:         "INFO",
		Categories: storage.LogCategoryToggles{
			Services: true,
			System:   true,
			Audit:    true,
			Apps:     true,
			Docker:   true,
		},
		Syslog: storage.SyslogConfig{
			Enabled:  false,
			Protocol: "udp",
			Port:     514,
			Format:   "rfc5424",
			MinLevel: "WARN",
		},
	}
	if rr := doJSON(http.MethodPut, "/api/v1/logs/settings", cfg); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"max_total_mb":512`) {
		t.Fatalf("PUT logs/settings -> %d: %s", rr.Code, rr.Body.String())
	}

	if rr := doJSON(http.MethodGet, "/api/v1/logs/overview", nil); rr.Code != http.StatusOK {
		t.Fatalf("GET logs/overview -> %d: %s", rr.Code, rr.Body.String())
	}

	if rr := doJSON(http.MethodPost, "/api/v1/logs/clear", map[string]any{"confirm": false}); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when confirm=false, got %d", rr.Code)
	}
}
