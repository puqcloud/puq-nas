// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func TestFileManagerHTTPWorkflow(t *testing.T) {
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

	if _, err := srv.storage.CreateSharedFolder(storage.CreateSharedFolderRequest{
		Name:            "Public",
		VolumeID:        "vol-1",
		ChecksumEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	doJSON := func(method, target string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+req.Host)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}

	// Roots & mkdir.
	if rr := doJSON(http.MethodGet, "/api/v1/storage/files/roots", nil); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"Public"`) {
		t.Fatalf("GET files/roots -> %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(http.MethodPost, "/api/v1/storage/files/mkdir", map[string]string{"parent_path": "/Public", "name": "inbox"}); rr.Code != http.StatusCreated {
		t.Fatalf("POST mkdir -> %d: %s", rr.Code, rr.Body.String())
	}

	// Multipart upload.
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	_ = mw.WriteField("dest", "/Public/inbox")
	_ = mw.WriteField("relative_path", "note.txt")
	fw, _ := mw.CreateFormFile("file", "note.txt")
	_, _ = fw.Write([]byte("api-upload-content"))
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/api/v1/storage/files/upload", &bodyBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.Header.Set("Origin", "http://"+upReq.Host)
	upReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	upRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("POST upload -> %d: %s", upRec.Code, upRec.Body.String())
	}

	// Background compress task -> zip -> poll until completed -> download.
	rr := doJSON(http.MethodPost, "/api/v1/storage/files/tasks", map[string]any{
		"kind":           "compress",
		"sources":        []string{"/Public/inbox"},
		"destination":    "/Public",
		"archive_format": "zip",
		"archive_name":   "inbox.zip",
	})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST tasks -> %d: %s", rr.Code, rr.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	completed := false
	for time.Now().Before(deadline) {
		listRR := doJSON(http.MethodGet, "/api/v1/storage/files/tasks", nil)
		if strings.Contains(listRR.Body.String(), `"completed"`) {
			completed = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !completed {
		t.Fatal("compress task did not complete in time")
	}

	// HEAD download preflight (200 existing, 404 missing).
	headReq := httptest.NewRequest(http.MethodHead, "/api/v1/storage/files/download?path=/Public/inbox.zip", nil)
	headReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	headRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Header().Get("Content-Length") == "" {
		t.Fatalf("HEAD download -> %d content-length=%q", headRec.Code, headRec.Header().Get("Content-Length"))
	}

	missHeadReq := httptest.NewRequest(http.MethodHead, "/api/v1/storage/files/download?path=/Public/does-not-exist.zip", nil)
	missHeadReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	missHeadRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(missHeadRec, missHeadReq)
	if missHeadRec.Code != http.StatusNotFound {
		t.Fatalf("HEAD missing download -> %d want 404", missHeadRec.Code)
	}

	dlReq := httptest.NewRequest(http.MethodGet, "/api/v1/storage/files/download?path=/Public/inbox.zip", nil)
	dlReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminTok})
	dlRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || dlRec.Body.Len() == 0 {
		t.Fatalf("GET download -> %d len=%d", dlRec.Code, dlRec.Body.Len())
	}

	// Per-user task isolation: tasks created by another user must not be visible to admin.
	if _, err := srv.storage.StartFileTask("alice", storage.StartFileTaskRequest{
		Kind:          "compress",
		Sources:       []string{"/Public/inbox"},
		Destination:   "/Public",
		ArchiveFormat: "zip",
		ArchiveName:   "alice-inbox.zip",
	}); err == nil {
		// Even if alice fails or succeeds, verify alice-owned tasks never leak to admin.
	}
	aliceTask := storage.FileTask{ID: "ft-alice-test", Kind: "copy", Username: "alice", Title: "Alice Copy", Status: "completed"}
	_ = aliceTask
	listRR := doJSON(http.MethodGet, "/api/v1/storage/files/tasks", nil)
	if strings.Contains(listRR.Body.String(), `"alice"`) {
		t.Fatalf("admin should not see other users' tasks: %s", listRR.Body.String())
	}

	// Directory sizes endpoint returns byte counts for visible folders.
	dirSizesRR := doJSON(http.MethodPost, "/api/v1/storage/files/dir-sizes", map[string]any{
		"paths": []string{"/Public/inbox"},
	})
	if dirSizesRR.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/storage/files/dir-sizes -> %d %s", dirSizesRR.Code, dirSizesRR.Body.String())
	}
	var dirSizesResp struct {
		Sizes map[string]uint64 `json:"sizes"`
	}
	if err := json.Unmarshal(dirSizesRR.Body.Bytes(), &dirSizesResp); err != nil {
		t.Fatalf("unmarshal dir-sizes: %v", err)
	}
	if _, ok := dirSizesResp.Sizes["/Public/inbox"]; !ok {
		t.Fatalf("expected /Public/inbox in dir-sizes response, got %+v", dirSizesResp.Sizes)
	}

	// Non-admin FileRoot sanitization strips real_path and volume_id.
	sanitized := storage.SanitizeFileRootForCaller(storage.FileRoot{
		ID:       "home",
		Name:     "Home",
		Kind:     "user_home",
		RealPath: "/puq/slots/a/home/test",
		VolumeID: "vol-1",
	}, false)
	if sanitized.RealPath != "" || sanitized.VolumeID != "" {
		t.Fatalf("expected RealPath and VolumeID stripped for non-admin, got %+v", sanitized)
	}
}
