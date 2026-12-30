// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/supervisor"
)

// TestAPIHelperProcess acts as a lightweight subprocess for supervised API handler tests.
func TestAPIHelperProcess(t *testing.T) {
	if os.Getenv("PUQ_API_HELPER") != "1" {
		return
	}
	fmt.Fprintln(os.Stdout, `{"level":"INFO","msg":"api helper online"}`)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	os.Exit(0)
}

func TestServicesEndpointsStandaloneAndSupervised(t *testing.T) {
	srv := NewRuntimeServer(DefaultAddr, nil, nil)

	// Unauthenticated request returns 401.
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/services", nil)
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}

	// Authenticate via test session validator.
	srv.sessionValidator = func(token string) (string, bool, bool) {
		if token == "valid-admin-token" {
			return "admin", false, true
		}
		return "", false, false
	}

	authedReq := func(method, target, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		r.Header.Set("Origin", "http://"+r.Host)
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "valid-admin-token"})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		return rec
	}

	// Standalone fallback mode lists core service cleanly.
	listStandalone := authedReq(http.MethodGet, "/api/v1/services", "")
	if listStandalone.Code != http.StatusOK {
		t.Fatalf("standalone GET /api/v1/services failed: %d %s", listStandalone.Code, listStandalone.Body.String())
	}
	var standaloneBody struct {
		Mode     string                     `json:"mode"`
		Services []supervisor.ServiceStatus `json:"services"`
	}
	if err := json.NewDecoder(listStandalone.Body).Decode(&standaloneBody); err != nil {
		t.Fatal(err)
	}
	if standaloneBody.Mode != "standalone" || len(standaloneBody.Services) != 1 || standaloneBody.Services[0].ID != "core" {
		t.Fatalf("unexpected standalone services payload: %+v", standaloneBody)
	}

	// Wire real supervisor manager + UDS server.
	tmp := t.TempDir()
	supSock := filepath.Join(tmp, "supervisor.sock")
	manifests := []supervisor.Manifest{
		{
			ID:       "core",
			Name:     "Core Platform",
			Binary:   os.Args[0],
			Args:     []string{"-test.run=TestAPIHelperProcess", "--"},
			Stage:    1,
			Critical: true,
			Env:      map[string]string{"PUQ_API_HELPER": "1"},
		},
		{
			ID:       "worker",
			Name:     "Background Worker",
			Binary:   os.Args[0],
			Args:     []string{"-test.run=TestAPIHelperProcess", "--"},
			Stage:    1,
			Critical: false,
			Env:      map[string]string{"PUQ_API_HELPER": "1"},
		},
	}
	mgr, err := supervisor.NewManager(manifests, filepath.Join(tmp, "logs"))
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	mgr.StopTimeout = 2 * time.Second

	supSrv, err := supervisor.NewServer(mgr, supSock)
	if err != nil {
		t.Fatalf("supervisor NewServer failed: %v", err)
	}
	supSrv.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mgr.ShutdownAll(ctx)
		_ = supSrv.Shutdown(ctx)
	}()

	if err := mgr.StartStage(1); err != nil {
		t.Fatalf("StartStage(1) failed: %v", err)
	}
	srv.SetSupervisorClient(supervisor.NewClient(supSock))

	// Supervised list returns both services.
	listSup := authedReq(http.MethodGet, "/api/v1/services", "")
	if listSup.Code != http.StatusOK {
		t.Fatalf("supervised GET /api/v1/services failed: %d %s", listSup.Code, listSup.Body.String())
	}
	var supBody struct {
		Mode     string                     `json:"mode"`
		Services []supervisor.ServiceStatus `json:"services"`
	}
	if err := json.NewDecoder(listSup.Body).Decode(&supBody); err != nil {
		t.Fatal(err)
	}
	if supBody.Mode != "supervised" || len(supBody.Services) != 2 {
		t.Fatalf("unexpected supervised services payload: %+v", supBody)
	}

	// Stopping critical service without confirm returns 409 Conflict.
	stopReject := authedReq(http.MethodPost, "/api/v1/services/core/stop", `{}`)
	if stopReject.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict stopping critical service without confirm, got %d: %s", stopReject.Code, stopReject.Body.String())
	}

	// Stopping non-critical service succeeds, then starting it brings it back.
	stopWorker := authedReq(http.MethodPost, "/api/v1/services/worker/stop", `{}`)
	if stopWorker.Code != http.StatusOK {
		t.Fatalf("expected 200 stopping worker, got %d: %s", stopWorker.Code, stopWorker.Body.String())
	}
	startWorker := authedReq(http.MethodPost, "/api/v1/services/worker/start", `{}`)
	if startWorker.Code != http.StatusOK {
		t.Fatalf("expected 200 starting worker, got %d: %s", startWorker.Code, startWorker.Body.String())
	}

	// Restarting worker synchronously works cleanly.
	restartWorker := authedReq(http.MethodPost, "/api/v1/services/worker/restart", `{}`)
	if restartWorker.Code != http.StatusOK {
		t.Fatalf("expected 200 restarting worker, got %d: %s", restartWorker.Code, restartWorker.Body.String())
	}

	// Logs endpoint returns captured helper logs.
	logsRec := authedReq(http.MethodGet, "/api/v1/services/worker/logs?limit=50", "")
	if logsRec.Code != http.StatusOK {
		t.Fatalf("GET logs failed: %d %s", logsRec.Code, logsRec.Body.String())
	}
	var logsBody struct {
		ServiceID string                `json:"service_id"`
		Mode      string                `json:"mode"`
		Entries   []supervisor.LogEntry `json:"entries"`
	}
	if err := json.NewDecoder(logsRec.Body).Decode(&logsBody); err != nil {
		t.Fatal(err)
	}
	if logsBody.ServiceID != "worker" || logsBody.Mode != "supervised" || len(logsBody.Entries) == 0 {
		t.Fatalf("unexpected logs response: %+v", logsBody)
	}
}
