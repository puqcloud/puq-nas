// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueueZoneConcurrencyLimitsMirroringAndRBAC(t *testing.T) {
	var runningBackup atomic.Int32
	var maxObserved atomic.Int32
	release := make(chan struct{})

	q := NewQueue(4, func(ctx context.Context, job Job, _ ProgressFunc) error {
		cur := runningBackup.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
			runningBackup.Add(-1)
			return ctx.Err()
		}
		runningBackup.Add(-1)
		return nil
	}, nil)
	defer q.Close()
	q.SetZoneLimit(ZoneBackup, 2)

	for _, tgt := range []string{"vm-1", "vm-2", "vm-3"} {
		if _, _, err := q.Enqueue(EnqueueRequest{
			Zone:   ZoneBackup,
			Type:   "vm_backup",
			Target: tgt,
			Owner:  "alice",
		}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(60 * time.Millisecond)
	if got := maxObserved.Load(); got != 2 {
		t.Fatalf("expected ZoneBackup concurrency cap 2, observed %d", got)
	}
	close(release)

	q.UpsertMirroredJob(Job{
		ID:     "vmop-1",
		Zone:   ZoneVMM,
		Title:  "Migrate VM",
		Owner:  "bob",
		Status: StatusRunning,
	})
	aliceJobs := q.ListByZone("", "", "alice", false)
	for _, j := range aliceJobs {
		if j.ID == "vmop-1" {
			t.Fatalf("alice must not see bob's private job")
		}
	}
	if len(q.ListByZone("", ZoneVMM, "alice", true)) != 1 {
		t.Fatalf("admin should see mirrored ZoneVMM job")
	}
}
