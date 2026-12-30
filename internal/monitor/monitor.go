// SPDX-License-Identifier: GPL-3.0-or-later

package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// ReconcileReport describes hardware and pool health returned by storage reconcile.
type ReconcileReport struct {
	HealthStatus     string   `json:"health_status"`
	DiskCount        int      `json:"disk_count"`
	DegradedPools    []string `json:"degraded_pools,omitempty"`
	DegradedCaches   []string `json:"degraded_caches,omitempty"`
	NeedsAutoReplace bool     `json:"needs_auto_replace"`
	Summary          string   `json:"summary,omitempty"`
}

// Status summarizes the live state of puqnas-monitor scans and auto-replacement triggers.
type Status struct {
	LastScanAt         string   `json:"last_scan_at,omitempty"`
	ScanCount          int64    `json:"scan_count"`
	HealthStatus       string   `json:"health_status"`
	DiskCount          int      `json:"disk_count"`
	DegradedPools      []string `json:"degraded_pools"`
	DegradedCaches     []string `json:"degraded_caches"`
	LastJobID          string   `json:"last_job_id,omitempty"`
	LastTriggerAt      string   `json:"last_trigger_at,omitempty"`
	SuppressedTriggers int64    `json:"suppressed_triggers"`
	LastError          string   `json:"last_error,omitempty"`
}

// Engine periodically reconciles storage state and schedules auto-replacement jobs with cooldown deduplication.
type Engine struct {
	mu            sync.Mutex
	storageClient *http.Client
	jobsClient    *http.Client
	interval      time.Duration
	cooldown      time.Duration
	onEvent       func(eventType string, payload any)

	status      Status
	lastTrigger time.Time
	stopCh      chan struct{}
	startOnce   sync.Once
	stopOnce    sync.Once
	wg          sync.WaitGroup
}

// NewEngine constructs a Monitor Engine targeting storageSock and jobsSock over UDS.
func NewEngine(storageSock, jobsSock string, interval, cooldown time.Duration, onEvent func(eventType string, payload any)) *Engine {
	if storageSock == "" {
		storageSock = "/run/puqnas/sockets/storage.sock"
	}
	if jobsSock == "" {
		jobsSock = "/run/puqnas/sockets/jobs.sock"
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if cooldown <= 0 {
		cooldown = 30 * time.Second
	}
	return &Engine{
		storageClient: svc.NewUnixHTTPClient(storageSock, 15*time.Second),
		jobsClient:    svc.NewUnixHTTPClient(jobsSock, 10*time.Second),
		interval:      interval,
		cooldown:      cooldown,
		onEvent:       onEvent,
		status: Status{
			HealthStatus:   "unknown",
			DegradedPools:  []string{},
			DegradedCaches: []string{},
		},
		stopCh: make(chan struct{}),
	}
}

// Start launches the background periodic reconciliation loop.
func (e *Engine) Start() {
	e.startOnce.Do(func() {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			// Brief startup delay so Stage 2 storage completes initial bind.
			select {
			case <-e.stopCh:
				return
			case <-time.After(1 * time.Second):
			}
			_, _ = e.ScanNow(context.Background())

			ticker := time.NewTicker(e.interval)
			defer ticker.Stop()
			for {
				select {
				case <-e.stopCh:
					return
				case <-ticker.C:
					_, _ = e.ScanNow(context.Background())
				}
			}
		}()
	})
}

// Stop shuts down the background reconciliation loop cleanly.
func (e *Engine) Stop() {
	e.stopOnce.Do(func() {
		close(e.stopCh)
	})
	e.wg.Wait()
}

// Snapshot returns a thread-safe copy of current monitor telemetry.
func (e *Engine) Snapshot() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.status
	out.DegradedPools = append([]string{}, e.status.DegradedPools...)
	out.DegradedCaches = append([]string{}, e.status.DegradedCaches...)
	return out
}

// ScanNow invokes storage reconcile, updates monitor status, and triggers debounced auto-replace jobs when needed.
func (e *Engine) ScanNow(ctx context.Context) (Status, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/storage/reconcile", nil)
	if err != nil {
		return e.Snapshot(), err
	}
	res, err := e.storageClient.Do(req)
	now := time.Now().UTC()
	if err != nil {
		e.mu.Lock()
		e.status.LastScanAt = now.Format(time.RFC3339)
		e.status.ScanCount++
		e.status.LastError = err.Error()
		snap := e.snapshotLocked()
		e.mu.Unlock()
		return snap, err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		scanErr := fmt.Errorf("storage reconcile HTTP %d: %s", res.StatusCode, string(bytes.TrimSpace(raw)))
		e.mu.Lock()
		e.status.LastScanAt = now.Format(time.RFC3339)
		e.status.ScanCount++
		e.status.LastError = scanErr.Error()
		snap := e.snapshotLocked()
		e.mu.Unlock()
		return snap, scanErr
	}

	var report ReconcileReport
	if err := json.NewDecoder(io.LimitReader(res.Body, 2*1024*1024)).Decode(&report); err != nil {
		e.mu.Lock()
		e.status.LastError = err.Error()
		snap := e.snapshotLocked()
		e.mu.Unlock()
		return snap, err
	}

	e.mu.Lock()
	prevHealth := e.status.HealthStatus
	e.status.LastScanAt = now.Format(time.RFC3339)
	e.status.ScanCount++
	e.status.HealthStatus = report.HealthStatus
	if e.status.HealthStatus == "" {
		e.status.HealthStatus = "unknown"
	}
	e.status.DiskCount = report.DiskCount
	e.status.DegradedPools = append([]string{}, report.DegradedPools...)
	e.status.DegradedCaches = append([]string{}, report.DegradedCaches...)
	e.status.LastError = ""

	shouldTrigger := false
	if report.NeedsAutoReplace {
		if e.lastTrigger.IsZero() || now.Sub(e.lastTrigger) >= e.cooldown {
			shouldTrigger = true
			e.lastTrigger = now
		} else {
			e.status.SuppressedTriggers++
		}
	}
	snap := e.snapshotLocked()
	onEvent := e.onEvent
	e.mu.Unlock()

	if shouldTrigger {
		jobID, trigErr := e.enqueueAutoReplace(ctx)
		e.mu.Lock()
		if trigErr != nil {
			e.status.LastError = fmt.Sprintf("enqueue auto_replace: %v", trigErr)
			log.Printf("[ERROR] storage monitor auto-replace enqueue failed: %v", trigErr)
		} else {
			e.status.LastJobID = jobID
			e.status.LastTriggerAt = now.Format(time.RFC3339)
			log.Printf("[WARN] storage monitor triggered auto-replace job %s (degraded pools=%v)", jobID, snap.DegradedPools)
		}
		snap = e.snapshotLocked()
		e.mu.Unlock()
	}

	if prevHealth != snap.HealthStatus {
		lvl := "INFO"
		if snap.HealthStatus == "degraded" || snap.HealthStatus == "critical" || snap.HealthStatus == "crashed" {
			lvl = "WARN"
		}
		log.Printf("[%s] storage health transition: %s -> %s (disks=%d degraded_pools=%v degraded_caches=%v)",
			lvl, prevHealth, snap.HealthStatus, snap.DiskCount, snap.DegradedPools, snap.DegradedCaches)
	}

	if onEvent != nil && (prevHealth != snap.HealthStatus || shouldTrigger) {
		onEvent("monitor.status", snap)
	}
	return snap, nil
}

func (e *Engine) snapshotLocked() Status {
	out := e.status
	if out.DegradedPools == nil {
		out.DegradedPools = []string{}
	} else {
		out.DegradedPools = append([]string{}, out.DegradedPools...)
	}
	if out.DegradedCaches == nil {
		out.DegradedCaches = []string{}
	} else {
		out.DegradedCaches = append([]string{}, out.DegradedCaches...)
	}
	return out
}

func (e *Engine) enqueueAutoReplace(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"type":     "auto_replace",
		"service":  "monitor",
		"target":   "storage:auto-replace",
		"priority": 10,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/jobs/enqueue", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.jobsClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return "", fmt.Errorf("jobs HTTP %d: %s", res.StatusCode, string(bytes.TrimSpace(raw)))
	}
	var resp struct {
		Job struct {
			ID string `json:"id"`
		} `json:"job"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 16*1024)).Decode(&resp)
	return resp.Job.ID, nil
}
