// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memVaultStore struct {
	mu    sync.Mutex
	files map[string][]byte
}

func newMemVaultStore() *memVaultStore {
	return &memVaultStore{files: make(map[string][]byte)}
}

func (m *memVaultStore) ReadVaultFile(relPath string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[relPath]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}

func (m *memVaultStore) WriteVaultFile(relPath string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[relPath] = append([]byte(nil), data...)
	return nil
}

type fakeStorageBridge struct {
	mu       sync.Mutex
	shareDir string
	calls    []string
}

func (f *fakeStorageBridge) RunStorageJob(_ context.Context, jobType, target string, payload map[string]any) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, jobType+":"+target)
	f.mu.Unlock()
	raw, _ := json.Marshal(payload)
	return "mocked " + jobType + " " + string(raw), nil
}

func (f *fakeStorageBridge) ResolveSharedFolderPath(_ context.Context, _ string) (string, error) {
	return f.shareDir, nil
}

func TestComputeNextRunSchedules(t *testing.T) {
	loc := time.FixedZone("TEST", 0)
	now := time.Date(2026, time.February, 27, 14, 15, 0, 0, loc) // Friday

	// Daily before start time today -> today.
	tDaily := ScheduledTask{
		Category: TaskCategoryScheduled,
		Enabled:  true,
		Schedule: TaskSchedule{Frequency: "daily", StartTime: "16:00"},
	}
	next, ok := ComputeNextRun(tDaily, now, loc)
	if !ok || !next.Equal(time.Date(2026, time.February, 27, 16, 0, 0, 0, loc)) {
		t.Fatalf("daily same-day got (%v, %v)", next, ok)
	}

	// Daily after start time today -> tomorrow.
	tDailyPast := ScheduledTask{
		Category: TaskCategoryScheduled,
		Enabled:  true,
		Schedule: TaskSchedule{Frequency: "daily", StartTime: "08:00"},
	}
	next, ok = ComputeNextRun(tDailyPast, now, loc)
	if !ok || !next.Equal(time.Date(2026, time.February, 28, 8, 0, 0, 0, loc)) {
		t.Fatalf("daily next-day got (%v, %v)", next, ok)
	}

	// Daily with RepeatWithinDay every 30 min from 08:00 to 20:00 -> 14:30 today.
	tRepeat := ScheduledTask{
		Category: TaskCategoryScheduled,
		Enabled:  true,
		Schedule: TaskSchedule{
			Frequency:         "daily",
			StartTime:         "08:00",
			RepeatWithinDay:   true,
			RepeatIntervalMin: 30,
			LastRunTime:       "20:00",
		},
	}
	next, ok = ComputeNextRun(tRepeat, now, loc)
	if !ok || !next.Equal(time.Date(2026, time.February, 27, 14, 30, 0, 0, loc)) {
		t.Fatalf("intraday repeat got (%v, %v)", next, ok)
	}

	// Weekly Sunday (0) -> 2026-03-01.
	tWeekly := ScheduledTask{
		Category: TaskCategoryScheduled,
		Enabled:  true,
		Schedule: TaskSchedule{Frequency: "weekly", Weekdays: []int{int(time.Sunday)}, StartTime: "02:00"},
	}
	next, ok = ComputeNextRun(tWeekly, now, loc)
	if !ok || !next.Equal(time.Date(2026, time.March, 1, 2, 0, 0, 0, loc)) {
		t.Fatalf("weekly sunday got (%v, %v)", next, ok)
	}

	// Monthly day 31 in non-leap February 2026 -> clamps to Feb 28.
	tMonthly := ScheduledTask{
		Category: TaskCategoryScheduled,
		Enabled:  true,
		Schedule: TaskSchedule{Frequency: "monthly", DayOfMonth: 31, StartTime: "03:00"},
	}
	next, ok = ComputeNextRun(tMonthly, now, loc)
	if !ok || !next.Equal(time.Date(2026, time.February, 28, 3, 0, 0, 0, loc)) {
		t.Fatalf("monthly feb clamping got (%v, %v)", next, ok)
	}

	// Once in past returns false.
	tOncePast := ScheduledTask{
		Category: TaskCategoryScheduled,
		Enabled:  true,
		Schedule: TaskSchedule{Frequency: "once", RunDate: "2026-02-01", StartTime: "00:00"},
	}
	if _, ok := ComputeNextRun(tOncePast, now, loc); ok {
		t.Fatal("expected past one-time task to have no next run")
	}
}

func TestSchedulerDefaultsScriptOutputAndTriggeredPreTask(t *testing.T) {
	vault := newMemVaultStore()
	shareDir := t.TempDir()
	bridge := &fakeStorageBridge{shareDir: shareDir}
	sched := NewScheduler(vault, bridge, nil)

	// First ListTasks seeds 11 built-in system tasks.
	tasks, _, err := sched.ListTasks()
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 12 {
		t.Fatalf("expected 12 seeded system tasks, got %d", len(tasks))
	}

	// Enable saving script outputs.
	if _, err := sched.UpdateSettings(SchedulerSettings{SaveOutputResults: true, SaveOutputPath: "logs"}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	// Create and run user script.
	scriptTask, err := sched.CreateTask(ScheduledTask{
		Name:     "Check Disk",
		Category: TaskCategoryScheduled,
		Type:     TaskTypeUserScript,
		Owner:    "root",
		Enabled:  true,
		Schedule: TaskSchedule{Frequency: "daily", StartTime: "01:00"},
		Script:   "echo 'ok-stdout' && echo 'warn-stderr' >&2",
	})
	if err != nil {
		t.Fatalf("CreateTask script: %v", err)
	}
	res, err := sched.RunTaskSync(context.Background(), scriptTask.ID, "manual")
	if err != nil {
		t.Fatalf("RunTaskSync: %v", err)
	}
	if res.Status != "completed" || res.ExitCode != 0 || !strings.Contains(res.Stdout, "ok-stdout") || !strings.Contains(res.Stderr, "warn-stderr") {
		t.Fatalf("unexpected script result: %+v", res)
	}
	if res.OutputFile == "" {
		t.Fatal("expected OutputFile to be saved")
	}
	savedRaw, err := os.ReadFile(res.OutputFile)
	if err != nil || !strings.Contains(string(savedRaw), "ok-stdout") {
		t.Fatalf("saved output file missing content: %v %q", err, string(savedRaw))
	}

	// Test Boot-up trigger + PreTask dependency ordering.
	tPre, err := sched.CreateTask(ScheduledTask{
		Name:         "Boot Step 1",
		Category:     TaskCategoryTriggered,
		Type:         TaskTypeUserScript,
		Owner:        "root",
		Enabled:      true,
		TriggerEvent: TriggerEventBootUp,
		Script:       "echo step1",
	})
	if err != nil {
		t.Fatalf("CreateTask pre: %v", err)
	}
	tDep, err := sched.CreateTask(ScheduledTask{
		Name:         "Boot Step 2",
		Category:     TaskCategoryTriggered,
		Type:         TaskTypeUserScript,
		Owner:        "root",
		Enabled:      true,
		TriggerEvent: TriggerEventBootUp,
		PreTaskID:    tPre.ID,
		Script:       "echo step2",
	})
	if err != nil {
		t.Fatalf("CreateTask dep: %v", err)
	}
	bootRuns := sched.RunTriggeredEvent(context.Background(), TriggerEventBootUp)
	if len(bootRuns) != 2 || bootRuns[0].TaskID != tPre.ID || bootRuns[1].TaskID != tDep.ID {
		t.Fatalf("unexpected triggered execution order: %+v", bootRuns)
	}

	// Test HTTP endpoints via Server.
	q := NewQueue(2, nil, nil)
	srv := NewServerWithScheduler(q, sched, "")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	listRes, err := http.Get(ts.URL + "/api/v1/jobs/tasks")
	if err != nil || listRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/jobs/tasks failed: %v %v", err, listRes)
	}
	_ = listRes.Body.Close()

	// Sync run log rotation task via HTTP.
	runReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs/tasks/sys-log-rotation/run?sync=1", nil)
	runResp, err := http.DefaultClient.Do(runReq)
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /run failed: %v %v", err, runResp)
	}
	_ = runResp.Body.Close()

	// Batch disable sys-log-rotation.
	batchBody, _ := json.Marshal(map[string]any{
		"enabled": map[string]bool{"sys-log-rotation": false},
	})
	batchResp, err := http.Post(ts.URL+"/api/v1/jobs/tasks/batch", "application/json", bytes.NewReader(batchBody))
	if err != nil || batchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /batch failed: %v %v", err, batchResp)
	}
	_ = batchResp.Body.Close()

	var after filepath.WalkFunc
	_ = after
	resultsResp, err := http.Get(ts.URL + "/api/v1/jobs/tasks/sys-log-rotation/results")
	if err != nil || resultsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /results failed: %v %v", err, resultsResp)
	}
	var resPayload struct {
		Results []TaskRunResult `json:"results"`
	}
	if err := json.NewDecoder(resultsResp.Body).Decode(&resPayload); err != nil {
		t.Fatal(err)
	}
	_ = resultsResp.Body.Close()
	if len(resPayload.Results) != 1 || resPayload.Results[0].Status != "completed" {
		t.Fatalf("expected completed sys-log-rotation result, got %+v", resPayload.Results)
	}
}

type fakeAppsBridge struct {
	called int
}

func (f *fakeAppsBridge) PruneAppImages(_ context.Context) (string, error) {
	f.called++
	return "Pruned 1 unused PUQ App image(s), reclaimed 1024 bytes.", nil
}

func (f *fakeAppsBridge) PruneDockerImages(_ context.Context) (string, error) {
	f.called++
	return "Pruned 1 unused container image(s), reclaimed 2048 bytes.", nil
}

func (f *fakeAppsBridge) TrimDockerQuotaVolumes(_ context.Context, _ string) (string, error) {
	f.called++
	return "Trimmed 1 quota volume(s), reclaimed 10 MiB.", nil
}

func (f *fakeAppsBridge) RunAppAutoUpdate(_ context.Context) (string, error) {
	f.called++
	return "All installed PUQ Apps are up to date.", nil
}

func (f *fakeAppsBridge) ListAppSDKSchedules(_ context.Context) ([]AppSDKScheduleInfo, error) {
	return nil, nil
}

func (f *fakeAppsBridge) TriggerAppSDKSchedule(_ context.Context, _, _ string) error {
	return nil
}

func TestSchedulerBackfillsAppImagePruneAndRuns(t *testing.T) {
	vault := newMemVaultStore()
	// Seed an existing pre-1C-W2c vault config without sys-app-image-prune.
	legacyCfg := `{"version":1,"settings":{},"tasks":[{"id":"sys-log-rotation","name":"Log Center Rotation & Prune","category":"scheduled","type":"log_rotation","owner":"root","enabled":true,"system_builtin":true,"schedule":{"frequency":"daily","start_time":"03:00"}}]}`
	_ = vault.WriteVaultFile(schedulerConfigVaultFile, []byte(legacyCfg))

	sched := NewScheduler(vault, &fakeStorageBridge{}, nil)
	ab := &fakeAppsBridge{}
	sched.SetAppsBridge(ab)

	tasks, _, err := sched.ListTasks()
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	var found bool
	for _, tk := range tasks {
		if tk.ID == "sys-app-image-prune" && tk.Type == TaskTypeAppImagePrune {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected sys-app-image-prune to be backfilled into legacy vault, got %+v", tasks)
	}

	res, err := sched.RunTaskSync(context.Background(), "sys-app-image-prune", "manual")
	if err != nil || res.Status != "completed" || ab.called != 1 {
		t.Fatalf("expected app_image_prune run to succeed via AppsBridge, got res=%+v err=%v called=%d", res, err, ab.called)
	}
}

type fakeSystemBridge struct {
	called int
}

func (f *fakeSystemBridge) CheckOSUpdates(_ context.Context) (string, error) {
	f.called++
	return "Checked GitHub Releases: current=0.11.1017, latest=0.12.0, update_available=true", nil
}

func TestSchedulerBackfillsOSUpdateCheckAndRuns(t *testing.T) {
	vault := newMemVaultStore()
	_ = vault.WriteVaultFile("system.json", []byte(`{"node_id":"node-test-42"}`))
	legacyCfg := `{"version":1,"settings":{},"tasks":[{"id":"sys-log-rotation","name":"Log Center Rotation & Prune","category":"scheduled","type":"log_rotation","owner":"root","enabled":true,"system_builtin":true,"schedule":{"frequency":"daily","start_time":"03:00"}}],"seeded_builtins":["sys-log-rotation","sys-app-image-prune"]}`
	_ = vault.WriteVaultFile(schedulerConfigVaultFile, []byte(legacyCfg))

	sched := NewScheduler(vault, &fakeStorageBridge{}, nil)
	sb := &fakeSystemBridge{}
	sched.SetSystemBridge(sb)

	tasks, _, err := sched.ListTasks()
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	var found *ScheduledTaskView
	for i := range tasks {
		if tasks[i].ID == "sys-os-update-check" && tasks[i].Type == TaskTypeOSUpdateCheck {
			found = &tasks[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected sys-os-update-check to be backfilled, got %+v", tasks)
	}
	if !found.Schedule.RepeatWithinDay || found.Schedule.RepeatIntervalMin != 480 {
		t.Fatalf("expected 8h (480m) repeat schedule, got %+v", found.Schedule)
	}

	res, err := sched.RunTaskSync(context.Background(), "sys-os-update-check", "manual")
	if err != nil || res.Status != "completed" || sb.called != 1 {
		t.Fatalf("expected os_update_check run to succeed via SystemBridge, got res=%+v err=%v called=%d", res, err, sb.called)
	}
}

func TestSchedulerBackfillsDockerVolumeTrimAndRuns(t *testing.T) {
	vault := newMemVaultStore()
	legacyCfg := `{"version":1,"settings":{},"tasks":[{"id":"sys-log-rotation","name":"Log Center Rotation & Prune","category":"scheduled","type":"log_rotation","owner":"root","enabled":true,"system_builtin":true,"schedule":{"frequency":"daily","start_time":"03:00"}}]}`
	_ = vault.WriteVaultFile(schedulerConfigVaultFile, []byte(legacyCfg))

	sched := NewScheduler(vault, &fakeStorageBridge{}, nil)
	ab := &fakeAppsBridge{}
	sched.SetAppsBridge(ab)

	tasks, _, err := sched.ListTasks()
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	found := false
	for _, tk := range tasks {
		if tk.ID == "sys-docker-volume-trim" {
			found = true
			if tk.Type != TaskTypeDockerVolumeTrim || !tk.Enabled {
				t.Fatalf("unexpected sys-docker-volume-trim task: %+v", tk)
			}
		}
	}
	if !found {
		t.Fatal("expected sys-docker-volume-trim to be backfilled")
	}

	res, err := sched.RunTaskSync(context.Background(), "sys-docker-volume-trim", "manual")
	if err != nil || res.Status != "completed" {
		t.Fatalf("RunTaskSync(sys-docker-volume-trim) = (%+v, %v)", res, err)
	}
	if ab.called == 0 {
		t.Fatal("expected fakeAppsBridge.TrimDockerQuotaVolumes to be called")
	}
}
