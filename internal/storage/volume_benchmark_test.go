// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func newTestVaultRuntime(t *testing.T, initial map[string][]byte) *runtime.Manager {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "system.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen uds: %v", err)
	}
	var mu sync.Mutex
	files := make(map[string][]byte, len(initial))
	for k, v := range initial {
		files[k] = append([]byte(nil), v...)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/internal/v1/vault/file" {
				http.NotFound(w, r)
				return
			}
			rel := r.URL.Query().Get("path")
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case http.MethodGet:
				data, ok := files[rel]
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
			case http.MethodPut:
				body, _ := io.ReadAll(r.Body)
				files[rel] = body
				w.WriteHeader(http.StatusOK)
			default:
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
	})
	return runtime.NewRemoteManager(t.TempDir(), sockPath)
}

func TestEvaluateVolumeBenchmarkEligibility(t *testing.T) {
	baseVol := VolumeView{
		VolumeRecord:     VolumeRecord{ID: "vol-1", PoolID: "pool-1", Name: "Media"},
		Mounted:          true,
		PoolHealthStatus: "healthy",
		ScrubState:       "idle",
		DefragState:      "idle",
	}

	// Healthy mounted volume with writethrough SSD cache.
	caches := []SSDCacheStatus{{
		SSDCacheRecord: SSDCacheRecord{ID: "cache-1", VolumeID: "vol-1", Mode: "writethrough"},
		Status:         "Healthy",
	}}
	hasCache, mode, reason := evaluateVolumeBenchmarkEligibility(baseVol, caches)
	if !hasCache || mode != "writethrough" || reason != "" {
		t.Fatalf("unexpected healthy eligibility: hasCache=%v mode=%q reason=%q", hasCache, mode, reason)
	}

	// Unmounted (Locked) volume must block.
	lockedVol := baseVol
	lockedVol.Mounted = false
	if _, _, reason := evaluateVolumeBenchmarkEligibility(lockedVol, caches); !strings.Contains(strings.ToLower(reason), "locked") {
		t.Fatalf("expected locked reason, got %q", reason)
	}

	// Degraded pool must block.
	degVol := baseVol
	degVol.PoolHealthStatus = "degraded"
	if _, _, reason := evaluateVolumeBenchmarkEligibility(degVol, caches); !strings.Contains(strings.ToLower(reason), "degraded") {
		t.Fatalf("expected degraded reason, got %q", reason)
	}

	// Degraded SSD cache must block.
	degCaches := []SSDCacheStatus{{
		SSDCacheRecord: SSDCacheRecord{ID: "cache-1", VolumeID: "vol-1", Mode: "writeback"},
		Status:         "Degraded",
		MissingSlots:   1,
	}}
	if _, _, reason := evaluateVolumeBenchmarkEligibility(baseVol, degCaches); !strings.Contains(strings.ToLower(reason), "cache") {
		t.Fatalf("expected cache blocked reason, got %q", reason)
	}

	// Active scrub, defrag, and expansion must block.
	scrubVol := baseVol
	scrubVol.ScrubState = "running"
	if _, _, reason := evaluateVolumeBenchmarkEligibility(scrubVol, nil); !strings.Contains(strings.ToLower(reason), "scrubbing") {
		t.Fatalf("expected scrub blocked reason, got %q", reason)
	}
	defragVol := baseVol
	defragVol.DefragState = "running"
	if _, _, reason := evaluateVolumeBenchmarkEligibility(defragVol, nil); !strings.Contains(strings.ToLower(reason), "defragmentation") {
		t.Fatalf("expected defrag blocked reason, got %q", reason)
	}
	expandVol := baseVol
	expandVol.Expanding = true
	if _, _, reason := evaluateVolumeBenchmarkEligibility(expandVol, nil); !strings.Contains(strings.ToLower(reason), "expansion") {
		t.Fatalf("expected expansion blocked reason, got %q", reason)
	}
}

func TestValidateVolumeBenchmarkRequest(t *testing.T) {
	vol := VolumeView{
		VolumeRecord: VolumeRecord{ID: "vol-1", Name: "Data"},
		Mounted:      true,
	}
	// Reject out-of-range sizes.
	if err := validateVolumeBenchmarkRequest(vol, 10<<30, "", 0); err == nil {
		t.Fatal("expected size 0 GiB to fail")
	}
	if err := validateVolumeBenchmarkRequest(vol, 200<<30, "", 101); err == nil {
		t.Fatal("expected size 101 GiB to fail")
	}
	// Reject when free space lacks the 512 MiB Btrfs reserve.
	justBelowReserve := uint64(5)<<30 + volumeBenchmarkReserveBytes - 1
	if err := validateVolumeBenchmarkRequest(vol, justBelowReserve, "", 5); err == nil {
		t.Fatal("expected insufficient space with reserve to fail")
	}
	// Accept exact 5 GiB + 512 MiB reserve.
	exactRequired := uint64(5)<<30 + volumeBenchmarkReserveBytes
	if err := validateVolumeBenchmarkRequest(vol, exactRequired, "", 5); err != nil {
		t.Fatalf("expected exact free+reserve to pass, got: %v", err)
	}
	// Reject when blocked reason is non-empty.
	if err := validateVolumeBenchmarkRequest(vol, exactRequired, "locked", 5); err == nil {
		t.Fatal("expected blocked reason to fail")
	}
}

func TestPrepareVolumeBenchmarkTargetAndCleanup(t *testing.T) {
	mountDir := t.TempDir()
	targetFile, cleanup, err := prepareVolumeBenchmarkTarget(mountDir, "vbench-abc123")
	if err != nil {
		t.Fatalf("prepareVolumeBenchmarkTarget: %v", err)
	}
	benchDir := filepath.Join(mountDir, volumeBenchmarkDirName)
	if filepath.Dir(targetFile) != benchDir {
		t.Fatalf("unexpected target dir: %s", targetFile)
	}
	if _, err := os.Stat(benchDir); err != nil {
		t.Fatalf("expected hidden benchmark dir to exist: %v", err)
	}
	if err := os.WriteFile(targetFile, []byte("test"), 0o600); err != nil {
		t.Fatalf("write target file: %v", err)
	}
	cleanup()
	if _, err := os.Stat(targetFile); !os.IsNotExist(err) {
		t.Fatalf("expected target benchmark file removed, stat err=%v", err)
	}
	if _, err := os.Stat(benchDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty benchmark directory removed, stat err=%v", err)
	}
}

func TestStatfsVolumeSpace(t *testing.T) {
	dir := t.TempDir()
	tot, free, err := statfsVolumeSpace(dir)
	if err != nil {
		t.Fatalf("statfsVolumeSpace: %v", err)
	}
	if tot == 0 || free == 0 || free > tot {
		t.Fatalf("unexpected statfs values: total=%d free=%d", tot, free)
	}
	if _, _, err := statfsVolumeSpace(""); err == nil {
		t.Fatal("expected empty mountPath to fail")
	}
}

func TestVolumeBenchmarkVaultPersistenceAndPreviousShift(t *testing.T) {
	rt := newTestVaultRuntime(t, map[string][]byte{
		"pools.json": []byte(`{"pools":[],"volumes":[]}`),
	})
	m1 := NewManager(rt)

	first := VolumeBenchmarkRecord{
		VolumeID:    "vol-cache",
		VolumeName:  "Cache Vol",
		PoolID:      "pool-1",
		MountPath:   "/mnt/vol-cache",
		FSType:      "btrfs",
		Encryption:  "luks2",
		HasSSDCache: true,
		CacheMode:   "writethrough",
		SizeGiB:     1,
		RunAt:       "2026-12-14T10:00:00Z",
		Results: []BenchmarkRunResult{
			{TestType: "read", Read: BenchmarkMetrics{IOPS: 500, ThroughputMBps: 500, LatencyMs: 1.2}},
		},
	}

	m1.volBenchmarkMu.Lock()
	m1.loadVolumeBenchmarkRecordsLocked()
	if err := m1.persistVolumeBenchmarkRecordLocked(first); err != nil {
		m1.volBenchmarkMu.Unlock()
		t.Fatalf("persist first record: %v", err)
	}
	second := first
	second.RunAt = "2026-12-14T11:00:00Z"
	second.Results = []BenchmarkRunResult{
		{TestType: "read", Read: BenchmarkMetrics{IOPS: 750, ThroughputMBps: 750, LatencyMs: 0.9}},
	}
	second.PreviousRunAt = first.RunAt
	second.PreviousResults = first.Results
	if err := m1.persistVolumeBenchmarkRecordLocked(second); err != nil {
		m1.volBenchmarkMu.Unlock()
		t.Fatalf("persist second record: %v", err)
	}
	m1.volBenchmarkMu.Unlock()

	// Fresh Manager reading back from vault.luks must restore both latest and previous.
	m2 := NewManager(rt)
	ov := m2.VolumeBenchmarkOverview()
	if len(ov.Records) != 1 {
		t.Fatalf("expected 1 persisted record, got %d", len(ov.Records))
	}
	got := ov.Records[0]
	if got.RunAt != "2026-12-14T11:00:00Z" || got.PreviousRunAt != "2026-12-14T10:00:00Z" {
		t.Fatalf("unexpected timestamps: run=%q prev=%q", got.RunAt, got.PreviousRunAt)
	}
	if len(got.Results) != 1 || got.Results[0].Read.IOPS != 750 {
		t.Fatalf("unexpected latest results: %+v", got.Results)
	}
	if len(got.PreviousResults) != 1 || got.PreviousResults[0].Read.IOPS != 500 {
		t.Fatalf("unexpected previous results: %+v", got.PreviousResults)
	}
}

func TestPowerPreflightIncludesVolumeBenchmark(t *testing.T) {
	m := NewManager(nil)
	m.volBenchmarkMu.Lock()
	m.volBenchmarkJobs["vol-1"] = &VolumeBenchmarkJob{
		ID:             "vbench-1",
		VolumeID:       "vol-1",
		VolumeName:     "Fast Pool Vol",
		MountPath:      "/mnt/vol-1",
		SizeGiB:        5,
		Status:         benchmarkStatusRunning,
		CurrentTest:    "rw",
		CompletedTests: 2,
		TotalTests:     3,
	}
	m.volBenchmarkQueue = []string{"vol-2"}
	m.volBenchmarkJobs["vol-2"] = &VolumeBenchmarkJob{
		ID:         "vbench-2",
		VolumeID:   "vol-2",
		VolumeName: "Archive Vol",
		Status:     benchmarkStatusQueued,
		TotalTests: 3,
	}
	m.volBenchmarkMu.Unlock()

	res := m.PowerPreflight()
	if !res.CanPowerAction {
		t.Fatal("volume benchmarks should produce warning_tasks, not critical blockers")
	}
	foundRunning, foundQueued := false, false
	for _, wt := range res.WarningTasks {
		if wt.Scope == "volume" && wt.Operation == "benchmark" {
			if wt.Target == "Fast Pool Vol" && strings.Contains(wt.Label, "(rw)") {
				foundRunning = true
			}
			if wt.Target == "Archive Vol" && strings.Contains(wt.Label, "queued") {
				foundQueued = true
			}
		}
	}
	if !foundRunning || !foundQueued {
		t.Fatalf("expected running and queued volume benchmark warnings, got %+v", res.WarningTasks)
	}

	m.volBenchmarkMu.Lock()
	pos := m.volQueuePositionLocked("vol-2")
	m.volBenchmarkMu.Unlock()
	if pos != 1 {
		t.Fatalf("expected queue position 1, got %d", pos)
	}
}
