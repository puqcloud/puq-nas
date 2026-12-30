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

func TestSharedFoldersHTTPFlow(t *testing.T) {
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

	volMount := t.TempDir()
	srv := NewRuntimeServer(":0", nil, mgr)
	srv.storage.SetTestSharedFolderHooks(
		func() ([]storage.VolumeView, error) {
			return []storage.VolumeView{{
				VolumeRecord:     storage.VolumeRecord{ID: "vol-1", PoolID: "pool-1", Name: "Volume 1", MountPath: volMount, FSType: "btrfs", Encryption: "luks2"},
				Mounted:          true,
				PoolHealthStatus: "healthy",
				TotalBytes:       100 << 30,
				FreeBytes:        80 << 30,
			}}, nil
		},
		func(args []string) error {
			if len(args) >= 3 && args[0] == "subvolume" && args[1] == "create" {
				return os.MkdirAll(args[2], 0o755)
			}
			if len(args) >= 3 && args[0] == "subvolume" && args[1] == "delete" {
				return os.RemoveAll(args[2])
			}
			return nil
		},
		func(_ []string) error { return nil },
	)

	adminTok, _, err := mgr.Login("admin", "AdminPass123!", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+req.Host)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}

	// Create shared folder.
	rr := doReq(http.MethodPost, "/api/v1/storage/shared-folders", map[string]any{
		"name":                "Media",
		"description":         "Shared videos",
		"volume_id":           "vol-1",
		"recycle_bin_enabled": true,
		"checksum_enabled":    true,
		"enable_compression":  true,
		"enable_quota":        true,
		"quota_value":         20,
		"quota_unit":          "GB",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST shared-folders -> %d: %s", rr.Code, rr.Body.String())
	}

	// List shared folders.
	rr = doReq(http.MethodGet, "/api/v1/storage/shared-folders", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"sf-media"`) {
		t.Fatalf("GET shared-folders -> %d: %s", rr.Code, rr.Body.String())
	}

	// Export permissions report CSV.
	rr = doReq(http.MethodGet, "/api/v1/storage/shared-folders/permissions-report", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "SharedFolder,Volume,Quota") {
		t.Fatalf("GET permissions-report -> %d: %s", rr.Code, rr.Body.String())
	}

	// Empty all recycle bins.
	rr = doReq(http.MethodPost, "/api/v1/storage/shared-folders/empty-all-recycle", map[string]any{})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST empty-all-recycle -> %d: %s", rr.Code, rr.Body.String())
	}

	// Delete requires confirm=true.
	rr = doReq(http.MethodDelete, "/api/v1/storage/shared-folders/sf-media", map[string]any{"confirm": false})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when confirm=false, got %d", rr.Code)
	}
	rr = doReq(http.MethodDelete, "/api/v1/storage/shared-folders/sf-media", map[string]any{"confirm": true})
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE shared-folders -> %d: %s", rr.Code, rr.Body.String())
	}
}
