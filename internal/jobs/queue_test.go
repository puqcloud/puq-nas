// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestQueuePriorityTargetLocksDedupeAndCancel(t *testing.T) {
	var mu sync.Mutex
	var runningOnPool int
	var maxOverlapOnPool int
	var executionOrder []string

	blocker := make(chan struct{})
	startedPool1 := make(chan struct{})
	var oncePool1 sync.Once

	q := NewQueue(4, func(ctx context.Context, job Job, update ProgressFunc) error {
		mu.Lock()
		executionOrder = append(executionOrder, job.Type+":"+job.Target)
		if job.Target == "pool-1" {
			runningOnPool++
			if runningOnPool > maxOverlapOnPool {
				maxOverlapOnPool = runningOnPool
			}
		}
		mu.Unlock()

		defer func() {
			if job.Target == "pool-1" {
				mu.Lock()
				runningOnPool--
				mu.Unlock()
			}
		}()

		switch job.Type {
		case "hold":
			oncePool1.Do(func() { close(startedPool1) })
			update(50, 1024, 5)
			select {
			case <-blocker:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		case "noop":
			update(100, 0, 0)
			return nil
		default:
			return nil
		}
	}, nil)
	defer q.Close()

	// 1. Start blocking job on pool-1.
	j1, dedup1, err := q.Enqueue(EnqueueRequest{Type: "hold", Target: "pool-1", Priority: PriorityNormal})
	if err != nil || dedup1 {
		t.Fatalf("enqueue j1 failed: dedup=%v err=%v", dedup1, err)
	}
	<-startedPool1

	// 2. Duplicate (hold, pool-1) deduplicates instead of creating a second job.
	jDup, dedup2, err := q.Enqueue(EnqueueRequest{Type: "hold", Target: "pool-1"})
	if err != nil || !dedup2 || jDup.ID != j1.ID {
		t.Fatalf("expected deduplication to %s, got id=%s dedup=%v err=%v", j1.ID, jDup.ID, dedup2, err)
	}

	// 3. Different (scrub, pool-1) queues behind hold(pool-1) due to per-target lock.
	j2, _, err := q.Enqueue(EnqueueRequest{Type: "scrub", Target: "pool-1", Priority: PriorityLow})
	if err != nil {
		t.Fatal(err)
	}

	// 4. Independent target pool-2 runs immediately without waiting for pool-1!
	j3, _, err := q.Enqueue(EnqueueRequest{Type: "noop", Target: "pool-2", Priority: PriorityHigh})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := q.Get(j3.ID)
		if ok && snap.Status == StatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if snap3, _ := q.Get(j3.ID); snap3.Status != StatusCompleted {
		t.Fatalf("expected pool-2 noop to complete immediately despite pool-1 lock, got %+v", snap3)
	}

	// 5. Enqueue queued job on pool-3 and cancel while queued (or cancel hold directly).
	cancellableFalse := false
	jNonCancel, _, _ := q.Enqueue(EnqueueRequest{Type: "hold", Target: "pool-3", Cancellable: &cancellableFalse})
	if _, err := q.Cancel(jNonCancel.ID); err != nil {
		// It may already be running; check if non-cancellable error is returned when running.
		if !errors.Is(err, ErrNotCancellable) {
			t.Fatalf("unexpected cancel error on non-cancellable job: %v", err)
		}
	}

	// 6. Release blocker -> j2 on pool-1 finishes cleanly without overlapping j1.
	close(blocker)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s1, _ := q.Get(j1.ID)
		s2, _ := q.Get(j2.ID)
		if s1.Status == StatusCompleted && s2.Status == StatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	overlap := maxOverlapOnPool
	mu.Unlock()
	if overlap > 1 {
		t.Fatalf("per-target mutual exclusion violated: maxOverlapOnPool=%d", overlap)
	}
	if s2, _ := q.Get(j2.ID); s2.Status != StatusCompleted {
		t.Fatalf("expected j2 completed after pool-1 released, got %+v", s2)
	}
}

func TestJobsUDSHTTPServer(t *testing.T) {
	q := NewQueue(2, func(_ context.Context, _ Job, update ProgressFunc) error {
		update(100, 0, 0)
		return nil
	}, nil)
	defer q.Close()

	sock := filepath.Join(t.TempDir(), "jobs.sock")
	ln, err := svc.ListenUnix(sock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(q, "")
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	client := svc.NewUnixHTTPClient(sock, 3*time.Second)

	resH, err := client.Get("http://unix/healthz")
	if err != nil || resH.StatusCode != http.StatusOK {
		t.Fatalf("jobs /healthz failed: %v %v", resH, err)
	}
	_ = resH.Body.Close()

	body := bytes.NewBufferString(`{"type":"noop","service":"jobs","target":"smoke"}`)
	resE, err := client.Post("http://unix/internal/v1/jobs/enqueue", "application/json", body)
	if err != nil || resE.StatusCode != http.StatusAccepted {
		t.Fatalf("jobs internal enqueue failed: %v %v", resE, err)
	}
	var enqResp struct {
		Job Job `json:"job"`
	}
	if err := json.NewDecoder(resE.Body).Decode(&enqResp); err != nil {
		t.Fatal(err)
	}
	_ = resE.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rGet, err := client.Get("http://unix/api/v1/jobs/" + enqResp.Job.ID)
		if err == nil && rGet.StatusCode == http.StatusOK {
			var j Job
			_ = json.NewDecoder(rGet.Body).Decode(&j)
			_ = rGet.Body.Close()
			if j.Status == StatusCompleted {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("enqueued job did not complete in time")
}
