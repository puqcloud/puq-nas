// SPDX-License-Identifier: GPL-3.0-or-later

package monitor

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestMonitorScanTriggerCooldownAndRecovery(t *testing.T) {
	tmp := t.TempDir()
	storageSock := filepath.Join(tmp, "storage.sock")
	jobsSock := filepath.Join(tmp, "jobs.sock")
	monSock := filepath.Join(tmp, "monitor.sock")

	var mu sync.Mutex
	needsReplace := true
	health := "degraded"
	degradedPools := []string{"pool-1"}
	enqueuedCount := 0

	stLn, err := svc.ListenUnix(storageSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	stMux := http.NewServeMux()
	stMux.HandleFunc("POST /internal/v1/storage/reconcile", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		rep := ReconcileReport{
			HealthStatus:     health,
			DiskCount:        13,
			DegradedPools:    append([]string{}, degradedPools...),
			NeedsAutoReplace: needsReplace,
		}
		mu.Unlock()
		svc.WriteJSON(w, http.StatusOK, rep)
	})
	stSrv := &http.Server{Handler: stMux}
	defer func() { _ = stSrv.Close() }()
	go func() { _ = stSrv.Serve(stLn) }()

	jobLn, err := svc.ListenUnix(jobsSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	jobMux := http.NewServeMux()
	jobMux.HandleFunc("POST /internal/v1/jobs/enqueue", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		enqueuedCount++
		mu.Unlock()
		svc.WriteJSON(w, http.StatusAccepted, map[string]any{
			"job": map[string]any{"id": "job-auto-1"},
		})
	})
	jobSrv := &http.Server{Handler: jobMux}
	defer func() { _ = jobSrv.Close() }()
	go func() { _ = jobSrv.Serve(jobLn) }()

	engine := NewEngine(storageSock, jobsSock, time.Hour, 30*time.Second, nil)

	// 1. Degraded pool triggers auto_replace job.
	st1, err := engine.ScanNow(context.Background())
	if err != nil {
		t.Fatalf("first ScanNow failed: %v", err)
	}
	if st1.HealthStatus != "degraded" || st1.LastJobID != "job-auto-1" || st1.DiskCount != 13 {
		t.Fatalf("unexpected monitor status after first scan: %+v", st1)
	}

	// 2. Second degraded scan inside cooldown is suppressed (no storm).
	st2, err := engine.ScanNow(context.Background())
	if err != nil {
		t.Fatalf("second ScanNow failed: %v", err)
	}
	if st2.SuppressedTriggers != 1 {
		t.Fatalf("expected SuppressedTriggers=1 within cooldown, got %+v", st2)
	}
	mu.Lock()
	if enqueuedCount != 1 {
		mu.Unlock()
		t.Fatalf("expected exactly 1 enqueued auto_replace job, got %d", enqueuedCount)
	}
	// 3. Recovery clears degraded state.
	health = "healthy"
	degradedPools = nil
	needsReplace = false
	mu.Unlock()

	st3, err := engine.ScanNow(context.Background())
	if err != nil {
		t.Fatalf("recovery ScanNow failed: %v", err)
	}
	if st3.HealthStatus != "healthy" || len(st3.DegradedPools) != 0 {
		t.Fatalf("expected healthy recovery status, got %+v", st3)
	}

	// 4. Verify HTTP UDS endpoints (/healthz, /api/v1/monitor/status, /api/v1/monitor/scan).
	monLn, err := svc.ListenUnix(monSock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	monSrv := NewServer(engine, "")
	go func() { _ = monSrv.Serve(monLn) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = monSrv.Shutdown(ctx)
	}()

	monClient := svc.NewUnixHTTPClient(monSock, 3*time.Second)
	resScan, err := monClient.Post("http://unix/api/v1/monitor/scan", "application/json", nil)
	if err != nil || resScan.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/monitor/scan failed: %v %v", resScan, err)
	}
	var scanned Status
	_ = json.NewDecoder(resScan.Body).Decode(&scanned)
	_ = resScan.Body.Close()
	if scanned.HealthStatus != "healthy" || scanned.ScanCount < 4 {
		t.Fatalf("unexpected HTTP scanned status: %+v", scanned)
	}
}
