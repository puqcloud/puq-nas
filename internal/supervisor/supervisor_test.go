// SPDX-License-Identifier: GPL-3.0-or-later

package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// TestHelperProcess emulates a supervised child service binary during supervisor tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("PUQ_TEST_HELPER") != "1" {
		return
	}
	mode := os.Getenv("PUQ_HELPER_MODE")
	sock := os.Getenv("PUQ_HELPER_SOCK")

	if mode == "crash" {
		fmt.Fprintln(os.Stderr, `{"level":"ERROR","msg":"helper fatal crash password=TopSecretValue"}`)
		os.Exit(1)
	}

	fmt.Fprintln(os.Stdout, `{"level":"INFO","msg":"helper starting passphrase=LeakMeNot"}`)
	fmt.Fprintln(os.Stderr, `{"level":"WARN","msg":"helper warning sample"}`)

	var srv *http.Server
	if sock != "" {
		ln, err := svc.ListenUnix(sock, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR listen unix failed: %v\n", err)
			os.Exit(2)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
			svc.WriteJSON(w, http.StatusOK, svc.HealthPayload{
				Status:    "ok",
				Service:   os.Getenv("PUQ_HELPER_ID"),
				Version:   "0.8.0-test",
				UptimeSec: 1,
				Detail:    "healthy",
			})
		})
		srv = &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
	}

	if mode == "crash-once" {
		marker := os.Getenv("PUQ_CRASH_ONCE_MARKER")
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			_ = os.WriteFile(marker, []byte("1"), 0o600)
			fmt.Fprintln(os.Stderr, "ERROR helper simulated single crash")
			os.Exit(3)
		}
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	os.Exit(0)
}

func waitUntil(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("condition not satisfied within %s", timeout)
}

func TestManifestValidationAndTopologicalSort(t *testing.T) {
	dir := t.TempDir()
	bRaw, _ := json.Marshal(Manifest{
		ID:        "b",
		Name:      "Service B",
		Binary:    "/bin/true",
		DependsOn: []string{"a"},
	})
	aRaw, _ := json.Marshal(Manifest{
		ID:     "a",
		Name:   "Service A",
		Binary: "/bin/true",
	})
	if err := os.WriteFile(filepath.Join(dir, "01-b.json"), bRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "02-a.json"), aRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadManifests(dir)
	if err != nil {
		t.Fatalf("LoadManifests failed: %v", err)
	}
	if len(loaded) != 2 || loaded[0].ID != "a" || loaded[1].ID != "b" {
		t.Fatalf("unexpected topological order: %+v", loaded)
	}

	_, err = ValidateAndSort([]Manifest{
		{ID: "x", Binary: "/bin/true", DependsOn: []string{"y"}},
		{ID: "y", Binary: "/bin/true", DependsOn: []string{"x"}},
	})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected dependency cycle error, got: %v", err)
	}
}

func TestManagerLifecycleHealthLogsAndCrashLoop(t *testing.T) {
	tmp := t.TempDir()
	coreSock := filepath.Join(tmp, "core.sock")
	stage2Sock := filepath.Join(tmp, "stage2.sock")
	supSock := filepath.Join(tmp, "supervisor.sock")
	logDir := filepath.Join(tmp, "logs")
	crashMarker := filepath.Join(tmp, "crashed_once")

	manifests := []Manifest{
		{
			ID:         "core",
			Name:       "Core Platform",
			Binary:     os.Args[0],
			Args:       []string{"-test.run=TestHelperProcess", "--"},
			Stage:      1,
			Critical:   true,
			SocketPath: coreSock,
			HealthURL:  "http://unix/healthz",
			Env: map[string]string{
				"PUQ_TEST_HELPER":       "1",
				"PUQ_HELPER_ID":         "core",
				"PUQ_HELPER_MODE":       "crash-once",
				"PUQ_HELPER_SOCK":       coreSock,
				"PUQ_CRASH_ONCE_MARKER": crashMarker,
			},
		},
		{
			ID:         "worker",
			Name:       "Stage 2 Worker",
			Binary:     os.Args[0],
			Args:       []string{"-test.run=TestHelperProcess", "--"},
			Stage:      2,
			Critical:   false,
			DependsOn:  []string{"core"},
			SocketPath: stage2Sock,
			HealthURL:  "http://unix/healthz",
			Env: map[string]string{
				"PUQ_TEST_HELPER": "1",
				"PUQ_HELPER_ID":   "worker",
				"PUQ_HELPER_MODE": "healthy",
				"PUQ_HELPER_SOCK": stage2Sock,
			},
		},
		{
			ID:       "flaky",
			Name:     "Crash Loop Tester",
			Binary:   os.Args[0],
			Args:     []string{"-test.run=TestHelperProcess", "--"},
			Stage:    2,
			Critical: false,
			Env: map[string]string{
				"PUQ_TEST_HELPER": "1",
				"PUQ_HELPER_ID":   "flaky",
				"PUQ_HELPER_MODE": "crash",
			},
		},
	}

	mgr, err := NewManager(manifests, logDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	mgr.HealthInterval = 200 * time.Millisecond
	mgr.HealthGrace = 500 * time.Millisecond
	mgr.StopTimeout = 2 * time.Second
	mgr.CrashWindow = 30 * time.Second
	mgr.CrashThreshold = 3
	mgr.BackoffSchedule = []time.Duration{25 * time.Millisecond}

	srv, err := NewServer(mgr, supSock)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	srv.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mgr.ShutdownAll(ctx)
		_ = srv.Shutdown(ctx)
	}()

	// Start Stage 1 only: core crashes once, auto-restarts, and becomes running.
	if err := mgr.StartStage(1); err != nil {
		t.Fatalf("StartStage(1) failed: %v", err)
	}

	client := NewClient(supSock)
	waitUntil(t, 5*time.Second, func() bool {
		st, _, err := client.GetService(context.Background(), "core")
		return err == nil && st.State == StateRunning && st.PID > 0 && st.RestartCount >= 1
	})

	coreBefore, _, err := client.GetService(context.Background(), "core")
	if err != nil {
		t.Fatalf("GetService(core) failed: %v", err)
	}
	if coreBefore.Version != "0.8.0-test" || coreBefore.HealthDetail != "healthy" {
		t.Fatalf("unexpected core health snapshot: %+v", coreBefore)
	}

	// Stage 2 services remain stopped before Stage 2 unlock notification.
	workerBefore, _, err := client.GetService(context.Background(), "worker")
	if err != nil || workerBefore.State != StateStopped {
		t.Fatalf("expected worker stopped before stage 2, got %+v (err=%v)", workerBefore, err)
	}

	// Critical service stop without force returns ErrCriticalService / HTTP 409.
	if err := mgr.StopService("core", false); !errors.Is(err, ErrCriticalService) {
		t.Fatalf("expected ErrCriticalService, got %v", err)
	}
	if _, code, err := client.StopService(context.Background(), "core", false); err == nil || code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 stopping critical service without force, got code=%d err=%v", code, err)
	}

	// Restart core cleanly via supervisor client and confirm PID changed.
	if _, code, err := client.RestartService(context.Background(), "core"); err != nil || code != http.StatusOK {
		t.Fatalf("RestartService failed: code=%d err=%v", code, err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		st, _, err := client.GetService(context.Background(), "core")
		return err == nil && st.State == StateRunning && st.PID > 0 && st.PID != coreBefore.PID && st.RestartCount == coreBefore.RestartCount+1
	})

	// Notify stage 2 via supervisor client -> starts worker + triggers crash-loop on flaky.
	if err := client.NotifyStage(context.Background(), 2); err != nil {
		t.Fatalf("NotifyStage(2) failed: %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		st, _, err := client.GetService(context.Background(), "worker")
		return err == nil && st.State == StateRunning
	})
	waitUntil(t, 5*time.Second, func() bool {
		st, _, err := client.GetService(context.Background(), "flaky")
		return err == nil && st.State == StateFailed && strings.Contains(st.LastError, "crash loop")
	})

	// Verify log capture, redaction, and level filtering.
	flakyErrLogs, _, err := client.GetLogs(context.Background(), "flaky", 50, "ERROR")
	if err != nil || len(flakyErrLogs) == 0 {
		t.Fatalf("expected ERROR logs for flaky service, got %d (err=%v)", len(flakyErrLogs), err)
	}
	for _, ent := range flakyErrLogs {
		if strings.Contains(ent.Message, "TopSecretValue") {
			t.Fatalf("secret leaked in supervisor logs: %+v", ent)
		}
	}

	coreLogs, _, err := client.GetLogs(context.Background(), "core", 100, "")
	if err != nil || len(coreLogs) == 0 {
		t.Fatalf("expected logs for core service, got %d (err=%v)", len(coreLogs), err)
	}
	for _, ent := range coreLogs {
		if strings.Contains(ent.Message, "LeakMeNot") {
			t.Fatalf("passphrase leaked in core logs: %+v", ent)
		}
	}
}

func TestValidateAndSortStartupPriorityOrder(t *testing.T) {
	sorted, err := ValidateAndSort([]Manifest{
		{ID: "storage-maint", Binary: "/bin/true", Stage: 2, StartupPriority: 90, Nice: 10, IOClass: "idle", IOPriority: 7, OOMScoreAdj: 500},
		{ID: "files", Binary: "/bin/true", Stage: 2, StartupPriority: 40, Nice: 5, IOClass: "best-effort", IOPriority: 5, OOMScoreAdj: 100},
		{ID: "logs", Binary: "/bin/true", Stage: 2, StartupPriority: 20, OOMScoreAdj: -200},
		{ID: "storage", Binary: "/bin/true", Stage: 2, StartupPriority: 10, Critical: true, Nice: -5, IOClass: "best-effort", IOPriority: 0, OOMScoreAdj: -500},
		{ID: "system", Binary: "/bin/true", Stage: 1, StartupPriority: 10, Critical: true},
	})
	if err != nil {
		t.Fatalf("ValidateAndSort: %v", err)
	}
	want := []string{"system", "storage", "logs", "files", "storage-maint"}
	for i, id := range want {
		if sorted[i].ID != id {
			t.Fatalf("expected index %d to be %s, got %s", i, id, sorted[i].ID)
		}
	}
}
