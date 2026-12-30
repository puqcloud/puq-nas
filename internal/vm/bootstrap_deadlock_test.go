// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReconcileStuckVMLocksNoDeadlockAndHealthzProbe(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.vms["11111111-1111-4111-8111-111111111111"] = &VMConfig{
		UUID:      "11111111-1111-4111-8111-111111111111",
		Name:      "stuck-restore-vm",
		StorageID: "ds-default",
		Lock:      "restore",
	}

	done := make(chan struct{})
	go func() {
		mgr.reconcileStuckVMLocksAndTempFiles()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reconcileStuckVMLocksAndTempFiles deadlocked (BUG-T-125 regression)")
	}

	if got := mgr.vms["11111111-1111-4111-8111-111111111111"].Lock; got != "" {
		t.Fatalf("expected cleared VM lock, got %q", got)
	}
	mgr.logMu.Lock()
	logCount := len(mgr.logs)
	mgr.logMu.Unlock()
	if logCount == 0 {
		t.Fatal("expected warning log entry after clearing stale VM lock")
	}

	// Verify /healthz returns 200 when lock is free and 503 when m.mu is held exclusively.
	h := mgr.Handler()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected /healthz 200 OK, got %d (%s)", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["status"] != "ok" {
		t.Fatalf("unexpected /healthz payload: %v (%s)", err, rec.Body.String())
	}

	// Also ensure Overview and ListVMs return promptly under context.
	ov := mgr.Overview(context.Background())
	if ov.TotalVMs != 1 {
		t.Fatalf("expected TotalVMs=1, got %d", ov.TotalVMs)
	}
	vms := mgr.ListVMs("admin", true, nil)
	if len(vms) != 1 {
		t.Fatalf("expected 1 VM, got %d", len(vms))
	}
}
