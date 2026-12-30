// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeSDKSchedAppsBridge struct {
	mu        sync.Mutex
	schedules []AppSDKScheduleInfo
	triggered []string
}

func (f *fakeSDKSchedAppsBridge) PruneAppImages(_ context.Context) (string, error) { return "", nil }
func (f *fakeSDKSchedAppsBridge) PruneDockerImages(_ context.Context) (string, error) {
	return "", nil
}
func (f *fakeSDKSchedAppsBridge) TrimDockerQuotaVolumes(_ context.Context, _ string) (string, error) {
	return "", nil
}
func (f *fakeSDKSchedAppsBridge) RunAppAutoUpdate(_ context.Context) (string, error) {
	return "", nil
}
func (f *fakeSDKSchedAppsBridge) ListAppSDKSchedules(_ context.Context) ([]AppSDKScheduleInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]AppSDKScheduleInfo(nil), f.schedules...), nil
}
func (f *fakeSDKSchedAppsBridge) TriggerAppSDKSchedule(_ context.Context, appID, name string) error {
	f.mu.Lock()
	f.triggered = append(f.triggered, appID+":"+name)
	f.mu.Unlock()
	return nil
}

func TestCronMatchesMinute(t *testing.T) {
	ts := time.Date(2026, 12, 29, 4, 15, 0, 0, time.UTC) // Tuesday = 2
	if !CronMatchesMinute("15 4 * * *", ts) {
		t.Fatal("expected 15 4 * * * to match")
	}
	if !CronMatchesMinute("*/15 0-6 29 12 1-5", ts) {
		t.Fatal("expected range/step cron to match")
	}
	if CronMatchesMinute("16 4 * * *", ts) {
		t.Fatal("did not expect 16 4 * * * to match")
	}
	sunday := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC) // Sunday = 0 (or 7)
	if !CronMatchesMinute("0 2 * * 7", sunday) {
		t.Fatal("expected weekday 7 to match Sunday")
	}
}

func TestSchedulerTickAppSDKSchedules(t *testing.T) {
	vault := newMemVaultStore()
	s := NewScheduler(vault, nil, nil)
	bridge := &fakeSDKSchedAppsBridge{
		schedules: []AppSDKScheduleInfo{
			{AppID: "puq-nas-app-backup-center", Name: "retention-gc", Cron: "0 4 * * *", Action: "retention-gc", Enabled: true},
			{AppID: "puq-nas-app-backup-center", Name: "disabled-task", Cron: "0 4 * * *", Action: "disabled", Enabled: false},
		},
	}
	s.SetAppsBridge(bridge)

	minute := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	slot := minute.Format("2006-01-02 15:04")
	s.tickAppSDKSchedules(minute, slot)
	// Same minute slot must not double-fire.
	s.tickAppSDKSchedules(minute, slot)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		bridge.mu.Lock()
		n := len(bridge.triggered)
		bridge.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if len(bridge.triggered) != 1 || bridge.triggered[0] != "puq-nas-app-backup-center:retention-gc" {
		t.Fatalf("unexpected triggered schedules: %v", bridge.triggered)
	}
}
