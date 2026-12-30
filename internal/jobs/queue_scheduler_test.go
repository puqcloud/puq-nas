// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestJobQueueConcurrencyAndDeduplication(t *testing.T) {
	var running atomic.Int32
	var maxRunning atomic.Int32
	gate := make(chan struct{})

	q := NewQueue(2, func(ctx context.Context, job Job, update ProgressFunc) error {
		cur := running.Add(1)
		for {
			prev := maxRunning.Load()
			if cur <= prev || maxRunning.CompareAndSwap(prev, cur) {
				break
			}
		}
		update(50, 0, 0)
		select {
		case <-gate:
		case <-ctx.Done():
			running.Add(-1)
			return ctx.Err()
		}
		running.Add(-1)
		return nil
	}, nil)
	defer q.Close()

	var wg sync.WaitGroup
	var ids [4]string
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			job, deduped, err := q.Enqueue(EnqueueRequest{
				Zone:    ZoneSystem,
				Title:   fmt.Sprintf("Concurrent Job %d", idx),
				Type:    "test_work",
				Service: "test",
				Target:  fmt.Sprintf("tgt-%d", idx),
			})
			if err != nil {
				t.Errorf("Enqueue %d: %v", idx, err)
				return
			}
			if deduped {
				t.Errorf("unexpected dedup for distinct target %d", idx)
			}
			ids[idx] = job.ID
		}(i)
	}
	wg.Wait()

	// Duplicate target must coalesce
	dupJob, deduped, err := q.Enqueue(EnqueueRequest{
		Zone:    ZoneSystem,
		Title:   "Duplicate Job",
		Type:    "test_work",
		Service: "test",
		Target:  "tgt-0",
	})
	if err != nil {
		t.Fatalf("Enqueue dup: %v", err)
	}
	if !deduped || dupJob.ID == "" {
		t.Fatalf("expected deduplication for active target tgt-0")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && running.Load() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if maxRunning.Load() > 2 {
		t.Fatalf("expected max 2 concurrent jobs, observed %d", maxRunning.Load())
	}

	close(gate)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		allDone := true
		for _, id := range ids {
			j, ok := q.Get(id)
			if !ok || j.Status != StatusCompleted {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, id := range ids {
		j, ok := q.Get(id)
		if !ok || j.Status != StatusCompleted {
			t.Fatalf("job %s did not complete: ok=%v status=%v", id, ok, j.Status)
		}
	}
}
