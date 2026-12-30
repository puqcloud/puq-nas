// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
