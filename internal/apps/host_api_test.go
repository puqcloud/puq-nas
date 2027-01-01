// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestHostAPISDK_TasksAndSchedulesIsolation(t *testing.T) {
	CleanupAppSDKState("app-a")
	CleanupAppSDKState("app-b")

	srvA := NewHostAPIServer("app-a", "tok-a", []string{"scheduler.manage"}, t.TempDir()+"/a.sock", nil)
	srvB := NewHostAPIServer("app-b", "tok-b", []string{"scheduler.manage"}, t.TempDir()+"/b.sock", nil)
	srvNoPerm := NewHostAPIServer("app-c", "tok-c", []string{"users.read"}, t.TempDir()+"/c.sock", nil)
	muxA := srvA.buildMux()
	muxB := srvB.buildMux()
	muxNoPerm := srvNoPerm.buildMux()

	doReq := func(h http.Handler, tok, method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Missing scheduler.manage permission returns 403
	if rec := doReq(muxNoPerm, "tok-c", http.MethodGet, "/internal/app-api/v1/schedules", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing scheduler.manage, got %d", rec.Code)
	}
	if rec := doReq(muxNoPerm, "tok-c", http.MethodPost, "/internal/app-api/v1/tasks", map[string]any{"title": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing scheduler.manage on tasks, got %d", rec.Code)
	}

	// Create task in app-a
	rec := doReq(muxA, "tok-a", http.MethodPost, "/internal/app-api/v1/tasks", map[string]any{
		"id":       "sync-1",
		"title":    "Sync Data",
		"status":   "running",
		"progress": 25,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create task: %d %s", rec.Code, rec.Body.String())
	}

	// Patch task in app-a
	rec = doReq(muxA, "tok-a", http.MethodPatch, "/internal/app-api/v1/tasks/sync-1", map[string]any{
		"status":   "completed",
		"progress": 100,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch task: %d %s", rec.Code, rec.Body.String())
	}

	// Cross-app isolation: app-b cannot patch or see app-a's task
	if rec := doReq(muxB, "tok-b", http.MethodPatch, "/internal/app-api/v1/tasks/sync-1", map[string]any{"progress": 50}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-app task patch, got %d", rec.Code)
	}

	// Schedule CRUD + manual run/cancel in app-a
	rec = doReq(muxA, "tok-a", http.MethodPut, "/internal/app-api/v1/schedules/nightly", map[string]any{
		"cron":           "0 3 * * *",
		"action":         "backup",
		"overlap_policy": "skip",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put schedule: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(muxA, "tok-a", http.MethodPost, "/internal/app-api/v1/schedules/nightly/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manual run schedule: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(muxA, "tok-a", http.MethodPost, "/internal/app-api/v1/schedules/nightly/run", nil); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on skip overlap, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(muxA, "tok-a", http.MethodPost, "/internal/app-api/v1/schedules/nightly/cancel", nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel schedule run: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(muxA, "tok-a", http.MethodGet, "/internal/app-api/v1/schedules", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("nightly")) {
		t.Fatalf("list schedules: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(muxA, "tok-a", http.MethodDelete, "/internal/app-api/v1/schedules/nightly", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete schedule: %d %s", rec.Code, rec.Body.String())
	}

	CleanupAppSDKState("app-a")
	CleanupAppSDKState("app-b")
}

func TestHandleSDKSchedulesListConcurrentColdStart(t *testing.T) {
	CleanupAppSDKState("app-concurrent")
	defer CleanupAppSDKState("app-concurrent")

	srv := NewHostAPIServer("app-concurrent", "tok-conc", []string{"scheduler.manage"}, t.TempDir()+"/c.sock", nil)
	mux := srv.buildMux()

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/internal/app-api/v1/schedules", nil)
			req.Header.Set("Authorization", "Bearer tok-conc")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent GET /schedules returned %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
}

func TestSanitizeSDKIDRejectsTraversal(t *testing.T) {
	bad := []string{"", ".", "..", "a..b", ".hidden", "task.", "a/b"}
	for _, id := range bad {
		if _, err := sanitizeSDKID(id); err == nil {
			t.Fatalf("expected sanitizeSDKID(%q) to fail", id)
		}
	}
	if got, err := sanitizeSDKID("backup-daily_1.0"); err != nil || got != "backup-daily_1.0" {
		t.Fatalf("expected valid ID backup-daily_1.0, got %q err=%v", got, err)
	}
}

func TestCorruptSchedulesJSONNotOverwritten(t *testing.T) {
	CleanupAppSDKState("app-corrupt")
	defer CleanupAppSDKState("app-corrupt")

	srv := NewHostAPIServer("app-corrupt", "tok-corrupt", []string{"scheduler.manage"}, t.TempDir()+"/corrupt.sock", nil)
	schedPath := srv.schedulesFilePath()
	if err := os.MkdirAll(filepath.Dir(schedPath), 0o750); err != nil {
		t.Fatal(err)
	}
	corruptData := []byte(`{"broken": `)
	if err := os.WriteFile(schedPath, corruptData, 0o640); err != nil {
		t.Fatal(err)
	}
	mux := srv.buildMux()
	req := httptest.NewRequest(http.MethodPut, "/internal/app-api/v1/schedules/nightly", bytes.NewReader([]byte(`{"cron":"0 3 * * *","action":"run"}`)))
	req.Header.Set("Authorization", "Bearer tok-corrupt")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupt schedules.json, got %d", rec.Code)
	}
	after, _ := os.ReadFile(schedPath)
	if string(after) != string(corruptData) {
		t.Fatalf("corrupt schedules.json was overwritten: %q", string(after))
	}
}

func TestDisplaySwitchRejectsMalformedJSON(t *testing.T) {
	srv := NewHostAPIServer("app-disp", "tok-disp", []string{"hardware.display"}, t.TempDir()+"/d.sock", nil)
	mux := srv.buildMux()
	req := httptest.NewRequest(http.MethodPost, "/internal/app-api/v1/display/switch", bytes.NewReader([]byte(`{"invalid`)))
	req.Header.Set("Authorization", "Bearer tok-disp")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on malformed JSON, got %d", rec.Code)
	}
}

func TestRenderComposeDiskTmpAndExtraBinds(t *testing.T) {
	tmp := t.TempDir()
	paths, err := PrepareRuntimePaths(tmp, "dm-test", "tok", nil, "UTC", nil)
	if err != nil {
		t.Fatal(err)
	}
	slotDir := filepath.Join(tmp, "vol1/@puq-apps/dm-test/slots/state")
	app := &InstalledApp{
		ID:      "dm-test",
		Version: "1.0.0",
		Manifest: AppManifest{
			ID:             "dm-test",
			PrimaryService: "app",
			ExecutionMode:  "shared-service",
			DockerAccess:   "none",
			StorageSlots: []StorageSlotSpec{
				{ID: "state", Label: "State", ContainerPath: "/var/lib/puq-download-manager", TierHint: "flash", Required: true},
			},
		},
		Compose: ComposeDefinition{
			Services: map[string]ComposeService{
				"app": {Image: "puqcloud/puq-nas-app-download-manager:dev"},
			},
		},
	}
	raw, err := RenderComposeJSONWithExtraBinds(app, paths, map[string]string{"state": slotDir}, "UTC", "", []string{"/mnt/volumes/vol1/@homes:/puq/volumes/vol1/homes:rw"})
	if err != nil {
		t.Fatalf("RenderComposeJSONWithExtraBinds: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	svcs := parsed["services"].(map[string]any)
	appSvc := svcs["app"].(map[string]any)
	vols := strings.Join(toStringSlice(appSvc["volumes"]), ",")
	if !strings.Contains(vols, ":/tmp:rw") {
		t.Fatalf("expected disk-backed /tmp bind mount, got volumes=%s", vols)
	}
	if !strings.Contains(vols, ":/puq/volumes/vol1/homes:rw") {
		t.Fatalf("expected extra bind mount, got volumes=%s", vols)
	}
	if _, hasTmpfs := appSvc["tmpfs"]; hasTmpfs {
		t.Fatalf("expected no tmpfs when disk-backed /tmp is mounted")
	}
}
