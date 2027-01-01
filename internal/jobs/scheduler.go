// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/puqcloud/puq-nas/internal/update"
)

const (
	schedulerConfigVaultFile  = "task-scheduler.json"
	schedulerHistoryVaultFile = "task-scheduler-history.json"
	regionalVaultFile         = "regional-options.json"

	maxHistoryPerTask = 20
	maxOutputCapture  = 16 * 1024
	defaultTaskTimeout = 30 * time.Minute
)

// Task categories and types supported by Task Scheduler.
const (
	TaskCategoryScheduled = "scheduled"
	TaskCategoryTriggered = "triggered"

	TaskTypeUserScript    = "user_script"
	TaskTypeRecycleBin    = "recycle_bin"
	TaskTypeBeepControl   = "beep_control"
	TaskTypeService       = "service"
	TaskTypeLogRotation   = "log_rotation"
	TaskTypeDataScrubbing = "data_scrubbing"
	TaskTypeVolumeDefrag  = "volume_defrag"
	TaskTypeBtrfsBalance  = "btrfs_balance"
	TaskTypeSSDTrim       = "ssd_trim"
	TaskTypeSystemGC      = "system_gc"
	TaskTypeAppImagePrune    = "app_image_prune"
	TaskTypeDockerImagePrune = "docker_image_prune"
	TaskTypeDockerVolumeTrim = "docker_volume_trim"
	TaskTypeAppAutoUpdate    = "app_auto_update"
	TaskTypeOSUpdateCheck    = "os_update_check"

	TriggerEventBootUp   = "boot_up"
	TriggerEventShutdown = "shutdown"
)

// VaultStore abstracts encrypted vault persistence (implemented by runtime.SystemClient).
type VaultStore interface {
	ReadVaultFile(relPath string) ([]byte, error)
	WriteVaultFile(relPath string, data []byte) error
}

// StorageBridge abstracts internal calls into puqnas-storage over UDS.
type StorageBridge interface {
	RunStorageJob(ctx context.Context, jobType, target string, payload map[string]any) (string, error)
	ResolveSharedFolderPath(ctx context.Context, shareRef string) (string, error)
}

// AppSDKScheduleInfo mirrors an active PUQ App SDK schedule fetched from puqnas-apps.
type AppSDKScheduleInfo struct {
	Name          string `json:"name"`
	AppID         string `json:"app_id"`
	Cron          string `json:"cron"`
	Action        string `json:"action"`
	OverlapPolicy string `json:"overlap_policy,omitempty"`
	OwnerUID      int    `json:"owner_uid,omitempty"`
	Enabled       bool   `json:"enabled"`
}

// AppsBridge abstracts internal calls into puqnas-apps over UDS.
type AppsBridge interface {
	PruneAppImages(ctx context.Context) (string, error)
	PruneDockerImages(ctx context.Context) (string, error)
	TrimDockerQuotaVolumes(ctx context.Context, targetID string) (string, error)
	RunAppAutoUpdate(ctx context.Context) (string, error)
	ListAppSDKSchedules(ctx context.Context) ([]AppSDKScheduleInfo, error)
	TriggerAppSDKSchedule(ctx context.Context, appID, name string) error
}

// SystemBridge abstracts internal calls into puqnas-system over UDS.
type SystemBridge interface {
	CheckOSUpdates(ctx context.Context) (string, error)
}

// SchedulerSettings stores global Task Scheduler preferences.
type SchedulerSettings struct {
	SaveOutputResults bool   `json:"save_output_results"`
	SaveOutputPath    string `json:"save_output_path"`
}

// TaskSchedule defines calendar and intra-day repeat rules for a scheduled task.
type TaskSchedule struct {
	Frequency         string `json:"frequency"` // "daily" | "weekly" | "monthly" | "once"
	Weekdays          []int  `json:"weekdays,omitempty"`
	DayOfMonth        int    `json:"day_of_month,omitempty"`
	RunDate           string `json:"run_date,omitempty"` // YYYY-MM-DD
	StartTime         string `json:"start_time"`         // HH:MM
	RepeatWithinDay   bool   `json:"repeat_within_day"`
	RepeatIntervalMin int    `json:"repeat_interval_min,omitempty"`
	LastRunTime       string `json:"last_run_time,omitempty"` // HH:MM
}

// ScheduledTask holds configuration for one scheduled or event-triggered task.
type ScheduledTask struct {
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	Category      string       `json:"category"` // "scheduled" | "triggered"
	Type          string       `json:"type"`
	Owner         string       `json:"owner"`
	Enabled       bool         `json:"enabled"`
	SystemBuiltin bool         `json:"system_builtin,omitempty"`
	Schedule      TaskSchedule `json:"schedule,omitempty"`
	TriggerEvent  string       `json:"trigger_event,omitempty"` // "boot_up" | "shutdown"
	PreTaskID     string       `json:"pre_task_id,omitempty"`

	// User-defined script
	Script            string `json:"script,omitempty"`
	NotifyEmail       bool   `json:"notify_email,omitempty"`
	Email             string `json:"email,omitempty"`
	NotifyOnErrorOnly bool   `json:"notify_on_error_only,omitempty"`

	// Recycle Bin cleanup
	RecycleScope         string   `json:"recycle_scope,omitempty"` // "all" | "selected"
	RecycleFolderIDs     []string `json:"recycle_folder_ids,omitempty"`
	RecyclePolicy        string   `json:"recycle_policy,omitempty"` // "delete_all" | "older_than_days" | "limit_size_mb"
	RecycleRetentionDays int      `json:"recycle_retention_days,omitempty"`
	RecycleMaxSizeMB     int64    `json:"recycle_max_size_mb,omitempty"`
	RecycleSizeOrder     string   `json:"recycle_size_order,omitempty"` // "largest_first" | "oldest_first"

	// Beep control
	BeepDurationSec int `json:"beep_duration_sec,omitempty"`

	// Service control
	ServiceAction string   `json:"service_action,omitempty"` // "start" | "stop"
	Services      []string `json:"services,omitempty"`       // smb, nfs, ftp, ftps, sftp

	// Storage maintenance target ("all", pool ID, or volume ID)
	TargetID string `json:"target_id,omitempty"`

	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ScheduledTaskView enriches ScheduledTask with runtime and schedule projections for UI rendering.
type ScheduledTaskView struct {
	ScheduledTask
	ActionSummary string `json:"action_summary"`
	NextRunAt     string `json:"next_run_at,omitempty"`
	LastRunAt     string `json:"last_run_at,omitempty"`
	LastStatus    string `json:"last_status,omitempty"`
	LastExitCode  int    `json:"last_exit_code"`
	Running       bool   `json:"running"`
}

// TaskRunResult captures execution telemetry and output for one task run.
type TaskRunResult struct {
	RunID      string `json:"run_id"`
	TaskID     string `json:"task_id"`
	TaskName   string `json:"task_name"`
	Trigger    string `json:"trigger"` // "manual" | "scheduled" | "boot_up" | "shutdown"
	Status     string `json:"status"`  // "running" | "completed" | "failed"
	ExitCode   int    `json:"exit_code"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	OutputFile string `json:"output_file,omitempty"`
	Error      string `json:"error,omitempty"`
}

type schedulerStorePayload struct {
	Version        int               `json:"version"`
	Settings       SchedulerSettings `json:"settings"`
	Tasks          []ScheduledTask   `json:"tasks"`
	SeededBuiltins []string          `json:"seeded_builtins,omitempty"`
}

type schedulerHistoryPayload struct {
	Runs map[string][]TaskRunResult `json:"runs"`
}

// Scheduler manages persistent scheduled/triggered tasks, execution history, and background ticking.
type Scheduler struct {
	mu          sync.Mutex
	vault       VaultStore
	storage     StorageBridge
	apps        AppsBridge
	system      SystemBridge
	onEvent     func(eventType string, payload any)
	nowFn       func() time.Time
	userLookup  func(username string) (uid, gid uint32, ok bool)
	beepHook    func(ctx context.Context, seconds int) (string, error)
	bootDelay   time.Duration
	taskTimeout time.Duration

	loaded         bool
	seeded         bool
	settings       SchedulerSettings
	tasks          []ScheduledTask
	seededBuiltins []string
	history        map[string][]TaskRunResult
	running        map[string]context.CancelFunc
	lastSlotKey    map[string]string
	bootRan        bool

	tzMu      sync.Mutex
	tzName    string
	tzLoc     *time.Location
	tzChecked time.Time

	closed bool
	stopCh chan struct{}
	wg     sync.WaitGroup
}

// HTTPStorageBridge implements StorageBridge over Unix domain socket clients to storage services.
type HTTPStorageBridge struct {
	client      *http.Client
	maintClient *http.Client
	filesClient *http.Client
	logsClient  *http.Client
}

// NewHTTPStorageBridge creates a StorageBridge using an existing HTTP client bound to storage.sock.
func NewHTTPStorageBridge(client *http.Client) *HTTPStorageBridge {
	return &HTTPStorageBridge{client: client}
}

// NewMultiStorageBridge creates a StorageBridge routing jobs across storage, storage-maint, files, and logs sockets.
func NewMultiStorageBridge(coreClient, maintClient, filesClient, logsClient *http.Client) *HTTPStorageBridge {
	return &HTTPStorageBridge{
		client:      coreClient,
		maintClient: maintClient,
		filesClient: filesClient,
		logsClient:  logsClient,
	}
}

// RunStorageJob posts a synchronous internal maintenance or service command to the matching storage service.
func (b *HTTPStorageBridge) RunStorageJob(ctx context.Context, jobType, target string, payload map[string]any) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("storage bridge unavailable")
	}
	targetClient := b.client
	switch jobType {
	case "log_rotation":
		if b.logsClient != nil {
			targetClient = b.logsClient
		}
	case "recycle_bin_cleanup":
		if b.filesClient != nil {
			targetClient = b.filesClient
		}
	case "data_scrubbing", "volume_defrag_all", "btrfs_balance", "ssd_trim", "pool_scrub", "volume_scrub", "volume_defrag", "system_gc":
		if b.maintClient != nil {
			targetClient = b.maintClient
		}
	}
	reqBody, err := json.Marshal(map[string]any{
		"type":    jobType,
		"target":  target,
		"payload": payload,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/storage/jobs/run", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := targetClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 256*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = http.StatusText(res.StatusCode)
		}
		return "", errors.New(msg)
	}
	var out struct {
		Summary string `json:"summary"`
		Note    string `json:"note"`
	}
	if json.Unmarshal(raw, &out) == nil {
		if strings.TrimSpace(out.Summary) != "" {
			return out.Summary, nil
		}
		if strings.TrimSpace(out.Note) != "" {
			return out.Note, nil
		}
	}
	return strings.TrimSpace(string(raw)), nil
}

// ResolveSharedFolderPath resolves a shared folder ID or name to its host subvolume path.
func (b *HTTPStorageBridge) ResolveSharedFolderPath(ctx context.Context, shareRef string) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("storage bridge unavailable")
	}
	target := "http://unix/internal/v1/storage/shared-folders/" + url.PathEscape(shareRef) + "/path"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 16*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		return "", fmt.Errorf("resolve shared folder %q failed (%d)", shareRef, res.StatusCode)
	}
	var out struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || strings.TrimSpace(out.Path) == "" {
		return "", fmt.Errorf("invalid path response for %q", shareRef)
	}
	return out.Path, nil
}

// HTTPAppsBridge implements AppsBridge over a Unix domain socket client to puqnas-apps.
type HTTPAppsBridge struct {
	client *http.Client
}

// NewHTTPAppsBridge creates an AppsBridge using an existing HTTP client bound to apps.sock.
func NewHTTPAppsBridge(client *http.Client) *HTTPAppsBridge {
	return &HTTPAppsBridge{client: client}
}

// PruneDockerImages triggers unused Container Manager image cleanup in puqnas-apps.
func (b *HTTPAppsBridge) PruneDockerImages(ctx context.Context) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("apps bridge unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/docker/images/prune", nil)
	if err != nil {
		return "", err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 128*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		return "", fmt.Errorf("docker image prune failed (%d)", res.StatusCode)
	}
	var out struct {
		DeletedCount   int    `json:"deleted_count"`
		ReclaimedBytes uint64 `json:"reclaimed_bytes"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "Pruned unused container images.", nil
	}
	return fmt.Sprintf("Pruned %d unused container image(s), reclaimed %d bytes.", out.DeletedCount, out.ReclaimedBytes), nil
}

// TrimDockerQuotaVolumes triggers fstrim on Container Manager quota volumes in puqnas-apps.
func (b *HTTPAppsBridge) TrimDockerQuotaVolumes(ctx context.Context, targetID string) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("apps bridge unavailable")
	}
	rawBody, _ := json.Marshal(map[string]string{"target_id": targetID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/docker/volumes/quota/trim", bytes.NewReader(rawBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 128*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		return "", fmt.Errorf("docker quota volume trim failed (%d)", res.StatusCode)
	}
	var out struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal(raw, &out) == nil && strings.TrimSpace(out.Summary) != "" {
		return out.Summary, nil
	}
	return "Trimmed Container Manager quota volumes.", nil
}

// PruneAppImages triggers unused PUQ App image cleanup in puqnas-apps.
func (b *HTTPAppsBridge) PruneAppImages(ctx context.Context) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("apps bridge unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/apps/images/prune", nil)
	if err != nil {
		return "", err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 128*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		return "", fmt.Errorf("apps image prune failed (%d)", res.StatusCode)
	}
	var out struct {
		RemovedCount   int      `json:"removed_count"`
		RemovedImages  []string `json:"removed_images"`
		ReclaimedBytes int64    `json:"reclaimed_bytes"`
	}
	if json.Unmarshal(raw, &out) == nil {
		if out.RemovedCount == 0 {
			return "No unused PUQ App container images to prune.", nil
		}
		return fmt.Sprintf("Pruned %d unused PUQ App image(s) (%s), reclaimed %d bytes.",
			out.RemovedCount, strings.Join(out.RemovedImages, ", "), out.ReclaimedBytes), nil
	}
	return "Unused PUQ App container images pruned.", nil
}

// RunAppAutoUpdate triggers App Center update check & background auto-update in puqnas-apps.
func (b *HTTPAppsBridge) RunAppAutoUpdate(ctx context.Context) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("apps bridge unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/apps/auto-update", nil)
	if err != nil {
		return "", err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 128*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		return "", fmt.Errorf("apps auto-update failed (%d)", res.StatusCode)
	}
	var out struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal(raw, &out) == nil && strings.TrimSpace(out.Summary) != "" {
		return out.Summary, nil
	}
	return "Checked App Center catalogs for updates.", nil
}

// ListAppSDKSchedules fetches enabled app SDK schedules from puqnas-apps.
func (b *HTTPAppsBridge) ListAppSDKSchedules(ctx context.Context) ([]AppSDKScheduleInfo, error) {
	if b == nil || b.client == nil {
		return nil, errors.New("apps bridge unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/internal/v1/apps/sdk-schedules", nil)
	if err != nil {
		return nil, err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 {
		return nil, fmt.Errorf("list app sdk schedules HTTP %d", res.StatusCode)
	}
	var out struct {
		Schedules []AppSDKScheduleInfo `json:"schedules"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out.Schedules, nil
}

// TriggerAppSDKSchedule triggers an app SDK schedule via puqnas-apps.
func (b *HTTPAppsBridge) TriggerAppSDKSchedule(ctx context.Context, appID, name string) error {
	if b == nil || b.client == nil {
		return errors.New("apps bridge unavailable")
	}
	u := fmt.Sprintf("http://unix/internal/v1/apps/sdk-schedules/%s/%s/trigger", url.PathEscape(appID), url.PathEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 && res.StatusCode != http.StatusConflict {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("trigger app schedule HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// SetAppsBridge attaches an AppsBridge for app maintenance tasks such as app_image_prune.
func (s *Scheduler) SetAppsBridge(b AppsBridge) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apps = b
}

// HTTPSystemBridge implements SystemBridge over a Unix domain socket client to puqnas-system.
type HTTPSystemBridge struct {
	client *http.Client
}

// NewHTTPSystemBridge creates a SystemBridge using an existing HTTP client bound to system.sock.
func NewHTTPSystemBridge(client *http.Client) *HTTPSystemBridge {
	return &HTTPSystemBridge{client: client}
}

// CheckOSUpdates triggers an online GitHub Release check via puqnas-system.
func (b *HTTPSystemBridge) CheckOSUpdates(ctx context.Context) (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("system bridge unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/system/update/check", nil)
	if err != nil {
		return "", err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 128*1024))
	if res.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return "", errors.New(errObj.Error)
		}
		return "", fmt.Errorf("online OS update check failed (%d)", res.StatusCode)
	}
	var out struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal(raw, &out) == nil && strings.TrimSpace(out.Summary) != "" {
		return out.Summary, nil
	}
	return "Checked GitHub Releases for PUQ-NAS OS updates.", nil
}

// SetSystemBridge attaches a SystemBridge for system tasks such as os_update_check.
func (s *Scheduler) SetSystemBridge(b SystemBridge) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.system = b
}

// NewScheduler constructs a Scheduler backed by vault and storage.
func NewScheduler(vault VaultStore, storage StorageBridge, onEvent func(eventType string, payload any)) *Scheduler {
	return &Scheduler{
		vault:       vault,
		storage:     storage,
		onEvent:     onEvent,
		nowFn:       time.Now,
		userLookup:  lookupOSUser,
		bootDelay:   5 * time.Second,
		taskTimeout: defaultTaskTimeout,
		history:     make(map[string][]TaskRunResult),
		running:     make(map[string]context.CancelFunc),
		lastSlotKey: make(map[string]string),
		stopCh:      make(chan struct{}),
	}
}

// Start launches the background schedule ticker and one-shot boot-up trigger pass.
func (s *Scheduler) Start() {
	s.wg.Add(1)
	go s.loop()
}

// Close cancels active task runs and waits for background scheduler goroutines to stop.
func (s *Scheduler) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.stopCh)
	cancels := make([]context.CancelFunc, 0, len(s.running))
	for _, fn := range s.running {
		cancels = append(cancels, fn)
	}
	s.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	s.wg.Wait()
}

func (s *Scheduler) loop() {
	defer s.wg.Done()
	// Wait briefly before initial boot-up check and periodic polling.
	if s.bootDelay > 0 {
		select {
		case <-s.stopCh:
			return
		case <-time.After(s.bootDelay):
		}
	}

	s.tryRunBootTasks()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.tryRunBootTasks()
			s.tickScheduled()
		}
	}
}

func (s *Scheduler) tryRunBootTasks() {
	s.mu.Lock()
	if s.closed || s.bootRan {
		s.mu.Unlock()
		return
	}
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return
	}
	s.bootRan = true
	s.mu.Unlock()

	_ = s.RunTriggeredEvent(context.Background(), TriggerEventBootUp)
}

func (s *Scheduler) tickScheduled() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return
	}
	loc := s.currentLocation()
	now := s.nowFn().In(loc)
	minuteNow := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), 0, 0, loc)
	slotKey := minuteNow.Format("2006-01-02 15:04")

	var due []string
	for _, t := range s.tasks {
		if !t.Enabled || t.Category != TaskCategoryScheduled {
			continue
		}
		if s.lastSlotKey[t.ID] == slotKey {
			continue
		}
		nextAt, ok := ComputeNextRun(t, minuteNow, loc)
		if !ok {
			continue
		}
		if nextAt.Year() == minuteNow.Year() && nextAt.Month() == minuteNow.Month() && nextAt.Day() == minuteNow.Day() &&
			nextAt.Hour() == minuteNow.Hour() && nextAt.Minute() == minuteNow.Minute() {
			s.lastSlotKey[t.ID] = slotKey
			due = append(due, t.ID)
		}
	}
	s.mu.Unlock()

	for _, id := range due {
		s.launchAsync(id, "scheduled")
	}
	s.tickAppSDKSchedules(minuteNow, slotKey)
}

func (s *Scheduler) tickAppSDKSchedules(minuteNow time.Time, slotKey string) {
	s.mu.Lock()
	appsBridge := s.apps
	s.mu.Unlock()
	if appsBridge == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	scheds, err := appsBridge.ListAppSDKSchedules(ctx)
	cancel()
	if err != nil || len(scheds) == 0 {
		return
	}
	var toRun []AppSDKScheduleInfo
	s.mu.Lock()
	for _, sc := range scheds {
		if !sc.Enabled || !CronMatchesMinute(sc.Cron, minuteNow) {
			continue
		}
		key := "app:" + sc.AppID + ":" + sc.Name
		if s.lastSlotKey[key] == slotKey {
			continue
		}
		s.lastSlotKey[key] = slotKey
		toRun = append(toRun, sc)
	}
	s.mu.Unlock()
	for _, sc := range toRun {
		go func(item AppSDKScheduleInfo) {
			tctx, tcancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer tcancel()
			_ = appsBridge.TriggerAppSDKSchedule(tctx, item.AppID, item.Name)
		}(sc)
	}
}

// CronMatchesMinute evaluates a standard 5-field cron expression against minuteNow.
func CronMatchesMinute(expr string, t time.Time) bool {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return false
	}
	return matchCronField(fields[0], t.Minute(), 0, 59, false) &&
		matchCronField(fields[1], t.Hour(), 0, 23, false) &&
		matchCronField(fields[2], t.Day(), 1, 31, false) &&
		matchCronField(fields[3], int(t.Month()), 1, 12, false) &&
		matchCronField(fields[4], int(t.Weekday()), 0, 7, true)
}

func matchCronField(field string, val, minV, maxV int, isWeekday bool) bool {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		step := 1
		base := part
		if slash := strings.IndexByte(part, '/'); slash >= 0 {
			base = part[:slash]
			st, err := strconv.Atoi(part[slash+1:])
			if err != nil || st <= 0 {
				continue
			}
			step = st
		}
		if base == "*" {
			if (val-minV)%step == 0 {
				return true
			}
			continue
		}
		if dash := strings.IndexByte(base, '-'); dash >= 0 {
			lo, err1 := strconv.Atoi(base[:dash])
			hi, err2 := strconv.Atoi(base[dash+1:])
			if err1 != nil || err2 != nil || lo > hi || lo < minV || hi > maxV {
				continue
			}
			checkVal := val
			if isWeekday && val == 0 && hi == 7 {
				if (0 >= lo && 0 <= hi && (0-lo)%step == 0) || (7 >= lo && 7 <= hi && (7-lo)%step == 0) {
					return true
				}
			}
			if checkVal >= lo && checkVal <= hi && (checkVal-lo)%step == 0 {
				return true
			}
			continue
		}
		num, err := strconv.Atoi(base)
		if err != nil || num < minV || num > maxV {
			continue
		}
		if isWeekday && num == 7 {
			num = 0
		}
		if num == val {
			return true
		}
	}
	return false
}

func defaultBuiltinTasks(now string, nodeID ...string) []ScheduledTask {
	nid := ""
	if len(nodeID) > 0 {
		nid = nodeID[0]
	}
	updateCheckStart, _, _ := update.ComputeCheckSchedule(nid)
	return []ScheduledTask{
		{
			ID:            "sys-log-rotation",
			Name:          "Log Center Rotation & Prune",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeLogRotation,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "daily",
				StartTime: "03:00",
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-recycle-cleanup",
			Name:          "Empty Recycle Bins (30 Days)",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeRecycleBin,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "weekly",
				Weekdays:  []int{0},
				StartTime: "02:00",
			},
			RecycleScope:         "all",
			RecyclePolicy:        "older_than_days",
			RecycleRetentionDays: 30,
			CreatedAt:            now,
			UpdatedAt:            now,
		},
		{
			ID:            "sys-data-scrub",
			Name:          "Btrfs Data Scrubbing",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeDataScrubbing,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency:  "monthly",
				DayOfMonth: 1,
				StartTime:  "01:00",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-ssd-trim",
			Name:          "SSD TRIM Maintenance",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeSSDTrim,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "weekly",
				Weekdays:  []int{6},
				StartTime: "04:00",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-gc-cleanup",
			Name:          "System Temporary Files Cleanup (GC)",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeSystemGC,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "daily",
				StartTime: "03:30",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-btrfs-balance",
			Name:          "Btrfs Balance (All Volumes)",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeBtrfsBalance,
			Owner:         "root",
			Enabled:       false,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency:  "monthly",
				DayOfMonth: 10,
				StartTime:  "03:30",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-volume-defrag",
			Name:          "Btrfs Volume Defragmentation",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeVolumeDefrag,
			Owner:         "root",
			Enabled:       false,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency:  "monthly",
				DayOfMonth: 15,
				StartTime:  "04:00",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-app-image-prune",
			Name:          "Unused App Container Images Cleanup",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeAppImagePrune,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "weekly",
				Weekdays:  []int{0},
				StartTime: "03:30",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-docker-image-prune",
			Name:          "Unused User Container Images Cleanup",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeDockerImagePrune,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "weekly",
				Weekdays:  []int{0},
				StartTime: "03:45",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-docker-volume-trim",
			Name:          "Container Quota Volumes TRIM",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeDockerVolumeTrim,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency: "weekly",
				Weekdays:  []int{0},
				StartTime: "04:15",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-app-auto-update",
			Name:          "App Center Update Check & Auto-Update",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeAppAutoUpdate,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency:         "daily",
				StartTime:         "03:30",
				RepeatWithinDay:   true,
				RepeatIntervalMin: 360,
				LastRunTime:       "23:59",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "sys-os-update-check",
			Name:          "Online OS Update Check",
			Category:      TaskCategoryScheduled,
			Type:          TaskTypeOSUpdateCheck,
			Owner:         "root",
			Enabled:       true,
			SystemBuiltin: true,
			Schedule: TaskSchedule{
				Frequency:         "daily",
				StartTime:         updateCheckStart,
				RepeatWithinDay:   true,
				RepeatIntervalMin: 480,
				LastRunTime:       "23:59",
			},
			TargetID:  "all",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
}

func (s *Scheduler) readNodeIDLocked() string {
	if s.vault == nil {
		return ""
	}
	raw, err := s.vault.ReadVaultFile("system.json")
	if err != nil {
		return ""
	}
	var sysCfg struct {
		NodeID string `json:"node_id"`
	}
	if json.Unmarshal(raw, &sysCfg) == nil {
		return strings.TrimSpace(sysCfg.NodeID)
	}
	return ""
}

func (s *Scheduler) ensureLoadedLocked() error {
	if s.loaded {
		return nil
	}
	if s.vault == nil {
		if !s.seeded {
			s.tasks = defaultBuiltinTasks(s.nowFn().UTC().Format(time.RFC3339))
			s.seeded = true
		}
		s.loaded = true
		return nil
	}
	raw, err := s.vault.ReadVaultFile(schedulerConfigVaultFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		now := s.nowFn().UTC().Format(time.RFC3339)
		s.settings = SchedulerSettings{}
		s.tasks = defaultBuiltinTasks(now, s.readNodeIDLocked())
		s.seededBuiltins = collectBuiltinIDs(s.tasks)
		if wErr := s.saveConfigLocked(); wErr != nil {
			return wErr
		}
	} else if len(bytes.TrimSpace(raw)) > 0 {
		var payload schedulerStorePayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("parse %s: %w", schedulerConfigVaultFile, err)
		}
		s.settings = payload.Settings
		s.tasks = payload.Tasks
		s.seededBuiltins = payload.SeededBuiltins
		if s.backfillBuiltinTasksLocked() {
			_ = s.saveConfigLocked()
		}
	}

	histRaw, hErr := s.vault.ReadVaultFile(schedulerHistoryVaultFile)
	if hErr == nil && len(bytes.TrimSpace(histRaw)) > 0 {
		var hp schedulerHistoryPayload
		if json.Unmarshal(histRaw, &hp) == nil && hp.Runs != nil {
			s.history = hp.Runs
		}
	}
	s.loaded = true
	return nil
}

func collectBuiltinIDs(tasks []ScheduledTask) []string {
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		if t.ID != "" {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

func (s *Scheduler) backfillBuiltinTasksLocked() bool {
	seededSet := make(map[string]bool, len(s.seededBuiltins))
	for _, id := range s.seededBuiltins {
		seededSet[id] = true
	}
	existingSet := make(map[string]bool, len(s.tasks))
	for _, t := range s.tasks {
		existingSet[t.ID] = true
	}
	changed := false
	// Backfill newly introduced system builtins once per vault.
	for _, bt := range defaultBuiltinTasks(s.nowFn().UTC().Format(time.RFC3339), s.readNodeIDLocked()) {
		if (bt.ID == "sys-app-image-prune" || bt.ID == "sys-docker-image-prune" || bt.ID == "sys-docker-volume-trim" || bt.ID == "sys-app-auto-update" || bt.ID == "sys-os-update-check") && !existingSet[bt.ID] && !seededSet[bt.ID] {
			s.tasks = append(s.tasks, bt)
			existingSet[bt.ID] = true
			changed = true
		}
		if !seededSet[bt.ID] {
			s.seededBuiltins = append(s.seededBuiltins, bt.ID)
			seededSet[bt.ID] = true
			changed = true
		}
	}
	return changed
}

func (s *Scheduler) saveConfigLocked() error {
	if s.vault == nil {
		return nil
	}
	payload := schedulerStorePayload{
		Version:        1,
		Settings:       s.settings,
		Tasks:          s.tasks,
		SeededBuiltins: s.seededBuiltins,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return s.vault.WriteVaultFile(schedulerConfigVaultFile, append(raw, '\n'))
}

func (s *Scheduler) saveHistoryLocked() error {
	if s.vault == nil {
		return nil
	}
	raw, err := json.MarshalIndent(schedulerHistoryPayload{Runs: s.history}, "", "  ")
	if err != nil {
		return err
	}
	return s.vault.WriteVaultFile(schedulerHistoryVaultFile, append(raw, '\n'))
}

func (s *Scheduler) currentLocation() *time.Location {
	s.tzMu.Lock()
	defer s.tzMu.Unlock()

	if s.tzLoc != nil && time.Since(s.tzChecked) < 30*time.Second {
		return s.tzLoc
	}
	s.tzChecked = time.Now()
	if s.vault == nil {
		s.tzLoc = time.UTC
		return s.tzLoc
	}
	raw, err := s.vault.ReadVaultFile(regionalVaultFile)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		if s.tzLoc == nil {
			s.tzLoc = time.UTC
		}
		return s.tzLoc
	}
	var reg struct {
		TimeZone string `json:"timezone"`
	}
	if json.Unmarshal(raw, &reg) == nil && strings.TrimSpace(reg.TimeZone) != "" {
		if tz := strings.TrimSpace(reg.TimeZone); tz != s.tzName {
			if loc, lErr := time.LoadLocation(tz); lErr == nil {
				s.tzName = tz
				s.tzLoc = loc
				return s.tzLoc
			}
		}
	}
	if s.tzLoc == nil {
		s.tzLoc = time.UTC
	}
	return s.tzLoc
}

// ListTasks returns all configured tasks with computed action summaries and next run times.
func (s *Scheduler) ListTasks() ([]ScheduledTaskView, SchedulerSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.ensureLoadedLocked(); err != nil {
		return nil, SchedulerSettings{}, err
	}
	loc := s.currentLocation()
	now := s.nowFn().In(loc)
	out := make([]ScheduledTaskView, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, s.buildViewLocked(t, now, loc))
	}
	return out, s.settings, nil
}

func (s *Scheduler) buildViewLocked(t ScheduledTask, now time.Time, loc *time.Location) ScheduledTaskView {
	v := ScheduledTaskView{
		ScheduledTask: cloneTask(t),
		ActionSummary: formatActionSummary(t),
		Running:       s.running[t.ID] != nil,
	}
	if t.Enabled && t.Category == TaskCategoryScheduled {
		if nextAt, ok := ComputeNextRun(t, now, loc); ok {
			v.NextRunAt = nextAt.Format("2006-01-02 15:04")
		}
	}
	if runs := s.history[t.ID]; len(runs) > 0 {
		last := runs[0]
		v.LastRunAt = last.StartedAt
		v.LastStatus = last.Status
		v.LastExitCode = last.ExitCode
	}
	return v
}

// GetSettings returns current global Task Scheduler settings.
func (s *Scheduler) GetSettings() (SchedulerSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return SchedulerSettings{}, err
	}
	return s.settings, nil
}

// UpdateSettings validates and persists global Task Scheduler settings.
func (s *Scheduler) UpdateSettings(in SchedulerSettings) (SchedulerSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return SchedulerSettings{}, err
	}
	in.SaveOutputPath = strings.TrimSpace(in.SaveOutputPath)
	if in.SaveOutputResults && in.SaveOutputPath == "" {
		return SchedulerSettings{}, errors.New("select a destination shared folder for saved task outputs")
	}
	prev := s.settings
	s.settings = in
	if err := s.saveConfigLocked(); err != nil {
		s.settings = prev
		return SchedulerSettings{}, err
	}
	s.emit("scheduler.updated", map[string]string{"action": "settings"})
	return s.settings, nil
}

// CreateTask validates, assigns an ID, and persists a new scheduled or triggered task.
func (s *Scheduler) CreateTask(in ScheduledTask) (ScheduledTaskView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return ScheduledTaskView{}, err
	}
	if err := normalizeAndValidateTask(&in, "", s.tasks); err != nil {
		return ScheduledTaskView{}, err
	}
	now := s.nowFn().UTC().Format(time.RFC3339)
	in.ID = newTaskID("task")
	in.SystemBuiltin = false
	in.CreatedAt = now
	in.UpdatedAt = now
	s.tasks = append(s.tasks, cloneTask(in))
	if err := s.saveConfigLocked(); err != nil {
		s.tasks = s.tasks[:len(s.tasks)-1]
		return ScheduledTaskView{}, err
	}
	loc := s.currentLocation()
	view := s.buildViewLocked(in, s.nowFn().In(loc), loc)
	s.emit("scheduler.updated", map[string]string{"action": "created", "task_id": in.ID})
	return view, nil
}

// UpdateTask updates an existing scheduled or triggered task by ID.
func (s *Scheduler) UpdateTask(id string, in ScheduledTask) (ScheduledTaskView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return ScheduledTaskView{}, err
	}
	idx := -1
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ScheduledTaskView{}, fmt.Errorf("task %q not found", id)
	}
	if err := normalizeAndValidateTask(&in, id, s.tasks); err != nil {
		return ScheduledTaskView{}, err
	}
	prev := cloneTask(s.tasks[idx])
	in.ID = prev.ID
	in.SystemBuiltin = prev.SystemBuiltin
	in.CreatedAt = prev.CreatedAt
	in.UpdatedAt = s.nowFn().UTC().Format(time.RFC3339)
	s.tasks[idx] = cloneTask(in)
	delete(s.lastSlotKey, id)
	if err := s.saveConfigLocked(); err != nil {
		s.tasks[idx] = prev
		return ScheduledTaskView{}, err
	}
	loc := s.currentLocation()
	view := s.buildViewLocked(in, s.nowFn().In(loc), loc)
	s.emit("scheduler.updated", map[string]string{"action": "updated", "task_id": id})
	return view, nil
}

// DeleteTask removes a task and its run history.
func (s *Scheduler) DeleteTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	if s.running[id] != nil {
		return fmt.Errorf("task %q is currently running", id)
	}
	idx := -1
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("task %q not found", id)
	}
	prevTasks := append([]ScheduledTask(nil), s.tasks...)
	s.tasks = append(s.tasks[:idx], s.tasks[idx+1:]...)
	// Clear PreTaskID references pointing to deleted task.
	for i := range s.tasks {
		if s.tasks[i].PreTaskID == id {
			s.tasks[i].PreTaskID = ""
		}
	}
	if err := s.saveConfigLocked(); err != nil {
		s.tasks = prevTasks
		return err
	}
	delete(s.history, id)
	delete(s.lastSlotKey, id)
	_ = s.saveHistoryLocked()
	s.emit("scheduler.updated", map[string]string{"action": "deleted", "task_id": id})
	return nil
}

// BatchUpdateEnabled toggles Enabled states for multiple tasks at once (Apply button).
func (s *Scheduler) BatchUpdateEnabled(states map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	prev := append([]ScheduledTask(nil), s.tasks...)
	now := s.nowFn().UTC().Format(time.RFC3339)
	for i := range s.tasks {
		if en, ok := states[s.tasks[i].ID]; ok {
			s.tasks[i].Enabled = en
			s.tasks[i].UpdatedAt = now
		}
	}
	if err := s.saveConfigLocked(); err != nil {
		s.tasks = prev
		return err
	}
	s.emit("scheduler.updated", map[string]string{"action": "batch"})
	return nil
}

// RunTaskNow starts a single task asynchronously (trigger="manual") and returns immediately.
func (s *Scheduler) RunTaskNow(id string) error {
	s.mu.Lock()
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	var found bool
	for _, t := range s.tasks {
		if t.ID == id {
			found = true
			break
		}
	}
	if !found {
		s.mu.Unlock()
		return fmt.Errorf("task %q not found", id)
	}
	if s.running[id] != nil {
		s.mu.Unlock()
		return fmt.Errorf("task %q is already running", id)
	}
	s.mu.Unlock()

	s.launchAsync(id, "manual")
	return nil
}

// RunTaskSync executes one task synchronously and returns its completed TaskRunResult.
func (s *Scheduler) RunTaskSync(ctx context.Context, id, trigger string) (TaskRunResult, error) {
	s.mu.Lock()
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return TaskRunResult{}, err
	}
	var task ScheduledTask
	found := false
	for _, t := range s.tasks {
		if t.ID == id {
			task = cloneTask(t)
			found = true
			break
		}
	}
	if !found {
		s.mu.Unlock()
		return TaskRunResult{}, fmt.Errorf("task %q not found", id)
	}
	if s.running[id] != nil {
		s.mu.Unlock()
		return TaskRunResult{}, fmt.Errorf("task %q is already running", id)
	}
	settings := s.settings
	runCtx, cancel := context.WithTimeout(ctx, s.taskTimeout)
	s.running[id] = cancel
	started := s.nowFn().UTC()
	runID := newTaskID("run")
	initial := TaskRunResult{
		RunID:     runID,
		TaskID:    task.ID,
		TaskName:  task.Name,
		Trigger:   trigger,
		Status:    "running",
		StartedAt: started.Format(time.RFC3339),
	}
	s.prependHistoryLocked(task.ID, initial)
	s.mu.Unlock()

	s.emit("scheduler.updated", map[string]string{"action": "started", "task_id": task.ID, "run_id": runID})
	defer cancel()

	res := s.executeTask(runCtx, task, settings, initial, started)

	s.mu.Lock()
	delete(s.running, id)
	s.updateHistoryLocked(task.ID, res)
	_ = s.saveHistoryLocked()
	s.mu.Unlock()

	s.emit("scheduler.updated", map[string]string{
		"action":  "finished",
		"task_id": task.ID,
		"run_id":  runID,
		"status":  res.Status,
	})
	return res, nil
}

func (s *Scheduler) launchAsync(id, trigger string) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		_, _ = s.RunTaskSync(context.Background(), id, trigger)
	}()
}

// RunTriggeredEvent executes all enabled tasks matching event ("boot_up" or "shutdown") in dependency order.
func (s *Scheduler) RunTriggeredEvent(ctx context.Context, event string) []TaskRunResult {
	s.mu.Lock()
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return nil
	}
	var matching []ScheduledTask
	byID := make(map[string]ScheduledTask)
	for _, t := range s.tasks {
		if t.Category == TaskCategoryTriggered && t.Enabled && t.TriggerEvent == event {
			matching = append(matching, cloneTask(t))
			byID[t.ID] = cloneTask(t)
		}
	}
	s.mu.Unlock()

	ordered := orderTriggeredTasks(matching, byID)
	failedSet := make(map[string]bool)
	results := make([]TaskRunResult, 0, len(ordered))

	for _, t := range ordered {
		if t.PreTaskID != "" && failedSet[t.PreTaskID] {
			nowStr := s.nowFn().UTC().Format(time.RFC3339)
			skipped := TaskRunResult{
				RunID:      newTaskID("run"),
				TaskID:     t.ID,
				TaskName:   t.Name,
				Trigger:    event,
				Status:     "failed",
				ExitCode:   1,
				StartedAt:  nowStr,
				FinishedAt: nowStr,
				Error:      fmt.Sprintf("skipped because pre-task %q failed", t.PreTaskID),
			}
			s.mu.Lock()
			s.prependHistoryLocked(t.ID, skipped)
			_ = s.saveHistoryLocked()
			s.mu.Unlock()
			failedSet[t.ID] = true
			results = append(results, skipped)
			continue
		}
		res, err := s.RunTaskSync(ctx, t.ID, event)
		if err != nil || res.Status != "completed" {
			failedSet[t.ID] = true
		}
		results = append(results, res)
	}
	return results
}

func orderTriggeredTasks(tasks []ScheduledTask, byID map[string]ScheduledTask) []ScheduledTask {
	visited := make(map[string]int, len(tasks)) // 0=unvisited, 1=visiting, 2=done
	out := make([]ScheduledTask, 0, len(tasks))
	var visit func(t ScheduledTask)
	visit = func(t ScheduledTask) {
		switch visited[t.ID] {
		case 1, 2:
			return
		}
		visited[t.ID] = 1
		if t.PreTaskID != "" {
			if pre, ok := byID[t.PreTaskID]; ok {
				visit(pre)
			}
		}
		visited[t.ID] = 2
		out = append(out, t)
	}
	for _, t := range tasks {
		visit(t)
	}
	return out
}

// GetResults returns execution history for a task (newest first).
func (s *Scheduler) GetResults(id string) ([]TaskRunResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	found := false
	for _, t := range s.tasks {
		if t.ID == id {
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("task %q not found", id)
	}
	runs := s.history[id]
	out := make([]TaskRunResult, len(runs))
	copy(out, runs)
	return out, nil
}

// ClearResults clears saved run history for a task.
func (s *Scheduler) ClearResults(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	delete(s.history, id)
	return s.saveHistoryLocked()
}

func (s *Scheduler) prependHistoryLocked(taskID string, r TaskRunResult) {
	list := append([]TaskRunResult{r}, s.history[taskID]...)
	if len(list) > maxHistoryPerTask {
		list = list[:maxHistoryPerTask]
	}
	s.history[taskID] = list
}

func (s *Scheduler) updateHistoryLocked(taskID string, r TaskRunResult) {
	list := s.history[taskID]
	for i := range list {
		if list[i].RunID == r.RunID {
			list[i] = r
			s.history[taskID] = list
			return
		}
	}
	s.prependHistoryLocked(taskID, r)
}

func (s *Scheduler) emit(eventType string, payload any) {
	if s.onEvent != nil {
		s.onEvent(eventType, payload)
	}
}

func (s *Scheduler) executeTask(ctx context.Context, t ScheduledTask, settings SchedulerSettings, base TaskRunResult, started time.Time) TaskRunResult {
	res := base
	var runErr error
	jobID := "sched-" + base.RunID
	MirrorJob(Job{
		ID:        jobID,
		Zone:      ZoneSystem,
		Title:     "Scheduled Task: " + t.Name,
		Phase:     "Running (" + t.Type + ")",
		Owner:     t.Owner,
		Type:      "scheduler_" + t.Type,
		Service:   "scheduler",
		Target:    t.Name,
		Status:    StatusRunning,
		Progress:  15,
		CreatedAt: base.StartedAt,
		StartedAt: base.StartedAt,
	})
	defer func() {
		st := StatusCompleted
		pct := 100
		errText := ""
		if runErr != nil {
			st = StatusFailed
			errText = runErr.Error()
		}
		MirrorJob(Job{
			ID:         jobID,
			Zone:       ZoneSystem,
			Title:      "Scheduled Task: " + t.Name,
			Phase:      st,
			Owner:      t.Owner,
			Type:       "scheduler_" + t.Type,
			Service:    "scheduler",
			Target:     t.Name,
			Status:     st,
			Progress:   pct,
			Error:      errText,
			CreatedAt:  base.StartedAt,
			StartedAt:  base.StartedAt,
			FinishedAt: time.Now().UTC().Format(time.RFC3339),
		})
	}()

	switch t.Type {
	case TaskTypeUserScript:
		var code int
		res.Stdout, res.Stderr, code, runErr = s.execUserScript(ctx, t)
		res.ExitCode = code
	case TaskTypeBeepControl:
		if s.beepHook != nil {
			res.Stdout, runErr = s.beepHook(ctx, t.BeepDurationSec)
		} else {
			res.Stdout, runErr = runHardwareBeep(ctx, t.BeepDurationSec)
		}
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeRecycleBin:
		payload := map[string]any{
			"scope":          t.RecycleScope,
			"folder_ids":     t.RecycleFolderIDs,
			"policy":         t.RecyclePolicy,
			"retention_days": t.RecycleRetentionDays,
			"max_size_mb":    t.RecycleMaxSizeMB,
			"size_order":     t.RecycleSizeOrder,
		}
		res.Stdout, runErr = s.callStorage(ctx, "recycle_bin_cleanup", "", payload)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeService:
		payload := map[string]any{
			"action":   t.ServiceAction,
			"services": t.Services,
		}
		res.Stdout, runErr = s.callStorage(ctx, "file_service_control", "", payload)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeLogRotation:
		res.Stdout, runErr = s.callStorage(ctx, "log_rotation", "", nil)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeDataScrubbing:
		res.Stdout, runErr = s.callStorage(ctx, "data_scrubbing", t.TargetID, nil)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeVolumeDefrag:
		res.Stdout, runErr = s.callStorage(ctx, "volume_defrag_all", t.TargetID, nil)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeBtrfsBalance:
		res.Stdout, runErr = s.callStorage(ctx, "btrfs_balance", t.TargetID, nil)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeSSDTrim:
		res.Stdout, runErr = s.callStorage(ctx, "ssd_trim", t.TargetID, nil)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeSystemGC:
		res.Stdout, runErr = s.callStorage(ctx, "system_gc", t.TargetID, nil)
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeAppImagePrune:
		if s.apps == nil {
			runErr = errors.New("apps bridge unavailable")
		} else {
			res.Stdout, runErr = s.apps.PruneAppImages(ctx)
		}
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeDockerImagePrune:
		if s.apps == nil {
			runErr = errors.New("apps bridge unavailable")
		} else {
			res.Stdout, runErr = s.apps.PruneDockerImages(ctx)
		}
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeDockerVolumeTrim:
		if s.apps == nil {
			runErr = errors.New("apps bridge unavailable")
		} else {
			res.Stdout, runErr = s.apps.TrimDockerQuotaVolumes(ctx, t.TargetID)
		}
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeAppAutoUpdate:
		if s.apps == nil {
			runErr = errors.New("apps bridge unavailable")
		} else {
			res.Stdout, runErr = s.apps.RunAppAutoUpdate(ctx)
		}
		if runErr != nil {
			res.ExitCode = 1
		}
	case TaskTypeOSUpdateCheck:
		if s.system == nil {
			runErr = errors.New("system bridge unavailable")
		} else {
			res.Stdout, runErr = s.system.CheckOSUpdates(ctx)
		}
		if runErr != nil {
			res.ExitCode = 1
		}
	default:
		runErr = fmt.Errorf("unsupported task type %q", t.Type)
		res.ExitCode = 1
	}

	finished := s.nowFn().UTC()
	res.FinishedAt = finished.Format(time.RFC3339)
	res.DurationMs = finished.Sub(started).Milliseconds()
	if res.DurationMs < 0 {
		res.DurationMs = 0
	}
	res.Stdout = truncateOutput(res.Stdout, maxOutputCapture)
	res.Stderr = truncateOutput(res.Stderr, maxOutputCapture)

	if runErr != nil {
		res.Status = "failed"
		res.Error = runErr.Error()
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
	} else {
		res.Status = "completed"
	}

	if t.Type == TaskTypeUserScript && settings.SaveOutputResults && strings.TrimSpace(settings.SaveOutputPath) != "" && s.storage != nil {
		if outPath, sErr := s.saveScriptOutputFile(ctx, settings.SaveOutputPath, t, res); sErr == nil {
			res.OutputFile = outPath
		} else if res.Stderr == "" {
			res.Stderr = "save output failed: " + sErr.Error()
		} else {
			res.Stderr += "\nsave output failed: " + sErr.Error()
		}
	}
	return res
}

func (s *Scheduler) callStorage(ctx context.Context, jobType, target string, payload map[string]any) (string, error) {
	if s.storage == nil {
		return "", errors.New("storage bridge unavailable")
	}
	return s.storage.RunStorageJob(ctx, jobType, target, payload)
}

func (s *Scheduler) saveScriptOutputFile(ctx context.Context, shareRef string, t ScheduledTask, res TaskRunResult) (string, error) {
	sharePath, err := s.storage.ResolveSharedFolderPath(ctx, shareRef)
	if err != nil {
		return "", err
	}
	safeName := sanitizeTaskFolderName(t.Name)
	stamp := s.nowFn().UTC().Format("20060102-150405")
	dir := filepath.Join(sharePath, "task-scheduler", safeName, stamp)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	outPath := filepath.Join(dir, "output.log")
	content := fmt.Sprintf("Task: %s (%s)\nTrigger: %s\nStatus: %s\nExit code: %d\nStarted: %s\nFinished: %s\n\n--- STDOUT ---\n%s\n\n--- STDERR ---\n%s\n",
		t.Name, t.ID, res.Trigger, res.Status, res.ExitCode, res.StartedAt, res.FinishedAt, res.Stdout, res.Stderr)
	if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
		return "", err
	}
	return outPath, nil
}

var unsafeFolderCharsRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeTaskFolderName(name string) string {
	s := unsafeFolderCharsRe.ReplaceAllString(strings.TrimSpace(name), "_")
	s = strings.Trim(s, "._-")
	if s == "" {
		return "task"
	}
	return s
}

func (s *Scheduler) execUserScript(ctx context.Context, t ScheduledTask) (stdout, stderr string, exitCode int, err error) {
	if strings.TrimSpace(t.Script) == "" {
		return "", "", 1, errors.New("script body is empty")
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", t.Script)
	sysAttr := &syscall.SysProcAttr{Setpgid: true}

	owner := strings.TrimSpace(t.Owner)
	if owner != "" && owner != "root" && os.Geteuid() == 0 && s.userLookup != nil {
		uid, gid, ok := s.userLookup(owner)
		if !ok {
			return "", "", 1, fmt.Errorf("owner account %q does not exist on OS", owner)
		}
		sysAttr.Credential = &syscall.Credential{Uid: uid, Gid: gid}
	}
	cmd.SysProcAttr = sysAttr
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second

	outBuf := &limitedBuffer{max: maxOutputCapture * 2}
	errBuf := &limitedBuffer{max: maxOutputCapture * 2}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	runErr := cmd.Run()
	if runErr != nil {
		code := 1
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			code = exitErr.ExitCode()
		}
		return outBuf.String(), errBuf.String(), code, runErr
	}
	return outBuf.String(), errBuf.String(), 0, nil
}

func lookupOSUser(username string) (uint32, uint32, bool) {
	u, err := user.Lookup(username)
	if err != nil {
		return 0, 0, false
	}
	uid, uErr := strconv.ParseUint(u.Uid, 10, 32)
	gid, gErr := strconv.ParseUint(u.Gid, 10, 32)
	if uErr != nil || gErr != nil {
		return 0, 0, false
	}
	return uint32(uid), uint32(gid), true
}

func runHardwareBeep(ctx context.Context, durationSec int) (string, error) {
	if durationSec <= 0 {
		durationSec = 1
	}
	if durationSec > 300 {
		durationSec = 300
	}
	const kiocsound = 0x4B2F
	const pitFreq = 1193180 / 880

	f, err := os.OpenFile("/dev/tty0", os.O_WRONLY, 0)
	if err != nil {
		return fmt.Sprintf("Hardware speaker unavailable (%v); simulated beep completed (%ds).", err, durationSec), nil
	}
	defer func() { _ = f.Close() }()

	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(kiocsound), uintptr(unsafe.Pointer(nil))+uintptr(pitFreq))
	if errno != 0 {
		return fmt.Sprintf("Hardware speaker buzzer unsupported on this host (%v); simulated beep completed (%ds).", errno, durationSec), nil
	}
	defer func() {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(kiocsound), 0)
	}()

	waitDur := time.Duration(minInt(durationSec, 15)) * time.Second
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(waitDur):
	}
	return fmt.Sprintf("Hardware buzzer sounded for %d second(s).", durationSec), nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ComputeNextRun returns the next scheduled run timestamp >= now (truncated to minute) in loc.
func ComputeNextRun(t ScheduledTask, now time.Time, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.UTC
	}
	if !t.Enabled || t.Category != TaskCategoryScheduled {
		return time.Time{}, false
	}
	ref := now.In(loc)
	refMin := time.Date(ref.Year(), ref.Month(), ref.Day(), ref.Hour(), ref.Minute(), 0, 0, loc)
	slots := dailyMinuteOffsets(t.Schedule)
	if len(slots) == 0 {
		return time.Time{}, false
	}

	freq := strings.ToLower(strings.TrimSpace(t.Schedule.Frequency))
	if freq == "" {
		freq = "daily"
	}

	switch freq {
	case "once":
		targetDate, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(t.Schedule.RunDate), loc)
		if err != nil {
			return time.Time{}, false
		}
		return firstSlotOnDayAtOrAfter(targetDate, slots, refMin, loc)

	case "daily":
		for offset := 0; offset <= 2; offset++ {
			day := refMin.AddDate(0, 0, offset)
			if cand, ok := firstSlotOnDayAtOrAfter(day, slots, refMin, loc); ok {
				return cand, true
			}
		}
		return time.Time{}, false

	case "weekly":
		allowed := make(map[int]bool, len(t.Schedule.Weekdays))
		for _, wd := range t.Schedule.Weekdays {
			if wd >= 0 && wd <= 6 {
				allowed[wd] = true
			}
		}
		if len(allowed) == 0 {
			return time.Time{}, false
		}
		for offset := 0; offset <= 8; offset++ {
			day := refMin.AddDate(0, 0, offset)
			if !allowed[int(day.Weekday())] {
				continue
			}
			if cand, ok := firstSlotOnDayAtOrAfter(day, slots, refMin, loc); ok {
				return cand, true
			}
		}
		return time.Time{}, false

	case "monthly":
		dom := t.Schedule.DayOfMonth
		if dom < 1 {
			dom = 1
		}
		if dom > 31 {
			dom = 31
		}
		year, month := refMin.Year(), refMin.Month()
		for mOff := 0; mOff < 14; mOff++ {
			mStart := time.Date(year, month+time.Month(mOff), 1, 0, 0, 0, 0, loc)
			lastDay := daysInMonth(mStart.Year(), mStart.Month())
			d := dom
			if d > lastDay {
				d = lastDay
			}
			day := time.Date(mStart.Year(), mStart.Month(), d, 0, 0, 0, 0, loc)
			if cand, ok := firstSlotOnDayAtOrAfter(day, slots, refMin, loc); ok {
				return cand, true
			}
		}
		return time.Time{}, false

	default:
		return time.Time{}, false
	}
}

func firstSlotOnDayAtOrAfter(day time.Time, slots []int, refMin time.Time, loc *time.Location) (time.Time, bool) {
	base := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	for _, minOfDay := range slots {
		cand := time.Date(base.Year(), base.Month(), base.Day(), minOfDay/60, minOfDay%60, 0, 0, loc)
		if !cand.Before(refMin) {
			return cand, true
		}
	}
	return time.Time{}, false
}

func dailyMinuteOffsets(sched TaskSchedule) []int {
	startMin, ok := parseHHMM(sched.StartTime)
	if !ok {
		startMin = 0
	}
	if !sched.RepeatWithinDay || sched.RepeatIntervalMin <= 0 {
		return []int{startMin}
	}
	endMin, ok := parseHHMM(sched.LastRunTime)
	if !ok {
		endMin = 23*60 + 59
	}
	if endMin < startMin {
		return []int{startMin}
	}
	var out []int
	for m := startMin; m <= endMin && m < 24*60; m += sched.RepeatIntervalMin {
		out = append(out, m)
	}
	if len(out) == 0 {
		out = []int{startMin}
	}
	return out
}

func parseHHMM(s string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, hErr := strconv.Atoi(parts[0])
	m, mErr := strconv.Atoi(parts[1])
	if hErr != nil || mErr != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func normalizeAndValidateTask(t *ScheduledTask, existingID string, allTasks []ScheduledTask) error {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" {
		return errors.New("task name is required")
	}
	if len(t.Name) > 80 {
		return errors.New("task name must be at most 80 characters")
	}
	t.Owner = strings.TrimSpace(t.Owner)
	if t.Owner == "" {
		t.Owner = "root"
	}
	t.Category = strings.ToLower(strings.TrimSpace(t.Category))
	if t.Category == "" {
		t.Category = TaskCategoryScheduled
	}
	if t.Category != TaskCategoryScheduled && t.Category != TaskCategoryTriggered {
		return fmt.Errorf("invalid task category %q", t.Category)
	}

	t.Type = strings.ToLower(strings.TrimSpace(t.Type))
	switch t.Type {
	case TaskTypeUserScript:
		if strings.TrimSpace(t.Script) == "" {
			return errors.New("user-defined script cannot be empty")
		}
		t.Email = strings.TrimSpace(t.Email)
	case TaskTypeRecycleBin:
		if t.Category != TaskCategoryScheduled {
			return errors.New("recycle bin tasks must use scheduled category")
		}
		t.RecycleScope = strings.ToLower(strings.TrimSpace(t.RecycleScope))
		if t.RecycleScope == "" {
			t.RecycleScope = "all"
		}
		if t.RecycleScope != "all" && t.RecycleScope != "selected" {
			return fmt.Errorf("invalid recycle scope %q", t.RecycleScope)
		}
		if t.RecycleScope == "selected" && len(t.RecycleFolderIDs) == 0 {
			return errors.New("select at least one shared folder for Recycle Bin cleanup")
		}
		t.RecyclePolicy = strings.ToLower(strings.TrimSpace(t.RecyclePolicy))
		if t.RecyclePolicy == "" {
			t.RecyclePolicy = "delete_all"
		}
		switch t.RecyclePolicy {
		case "delete_all":
		case "older_than_days":
			if t.RecycleRetentionDays < 1 {
				t.RecycleRetentionDays = 30
			}
		case "limit_size_mb":
			if t.RecycleMaxSizeMB < 1 {
				t.RecycleMaxSizeMB = 1024
			}
			t.RecycleSizeOrder = strings.ToLower(strings.TrimSpace(t.RecycleSizeOrder))
			if t.RecycleSizeOrder != "largest_first" && t.RecycleSizeOrder != "oldest_first" {
				t.RecycleSizeOrder = "oldest_first"
			}
		default:
			return fmt.Errorf("invalid recycle policy %q", t.RecyclePolicy)
		}
	case TaskTypeBeepControl:
		t.Owner = "root"
		if t.BeepDurationSec < 1 {
			t.BeepDurationSec = 60
		}
		if t.BeepDurationSec > 300 {
			t.BeepDurationSec = 300
		}
	case TaskTypeService:
		t.Owner = "root"
		t.ServiceAction = strings.ToLower(strings.TrimSpace(t.ServiceAction))
		if t.ServiceAction != "start" && t.ServiceAction != "stop" {
			return errors.New("service action must be start or stop")
		}
		clean := make([]string, 0, len(t.Services))
		seen := make(map[string]bool)
		for _, svcName := range t.Services {
			low := strings.ToLower(strings.TrimSpace(svcName))
			switch low {
			case "smb", "nfs", "ftp", "ftps", "sftp":
				if !seen[low] {
					seen[low] = true
					clean = append(clean, low)
				}
			default:
				return fmt.Errorf("unsupported service %q", svcName)
			}
		}
		if len(clean) == 0 {
			return errors.New("select at least one service")
		}
		t.Services = clean
	case TaskTypeLogRotation, TaskTypeDataScrubbing, TaskTypeVolumeDefrag, TaskTypeBtrfsBalance, TaskTypeSSDTrim, TaskTypeSystemGC, TaskTypeAppImagePrune, TaskTypeDockerImagePrune, TaskTypeDockerVolumeTrim, TaskTypeAppAutoUpdate, TaskTypeOSUpdateCheck:
		t.Owner = "root"
		t.TargetID = strings.TrimSpace(t.TargetID)
		if t.TargetID == "" {
			t.TargetID = "all"
		}
	default:
		return fmt.Errorf("unsupported task type %q", t.Type)
	}

	if t.Category == TaskCategoryScheduled {
		if err := normalizeAndValidateSchedule(&t.Schedule); err != nil {
			return err
		}
		t.TriggerEvent = ""
		t.PreTaskID = ""
	} else {
		t.TriggerEvent = strings.ToLower(strings.TrimSpace(t.TriggerEvent))
		if t.TriggerEvent == "" {
			t.TriggerEvent = TriggerEventBootUp
		}
		if t.TriggerEvent != TriggerEventBootUp && t.TriggerEvent != TriggerEventShutdown {
			return fmt.Errorf("invalid trigger event %q", t.TriggerEvent)
		}
		t.PreTaskID = strings.TrimSpace(t.PreTaskID)
		if t.PreTaskID != "" {
			if existingID != "" && t.PreTaskID == existingID {
				return errors.New("pre-task cannot reference itself")
			}
			var validPre bool
			for _, other := range allTasks {
				if other.ID == t.PreTaskID && other.Category == TaskCategoryTriggered {
					validPre = true
					break
				}
			}
			if !validPre {
				return fmt.Errorf("pre-task %q not found among triggered tasks", t.PreTaskID)
			}
		}
	}
	return nil
}

func normalizeAndValidateSchedule(s *TaskSchedule) error {
	s.Frequency = strings.ToLower(strings.TrimSpace(s.Frequency))
	if s.Frequency == "" {
		s.Frequency = "daily"
	}
	if _, ok := parseHHMM(s.StartTime); !ok {
		if strings.TrimSpace(s.StartTime) == "" {
			s.StartTime = "00:00"
		} else {
			return fmt.Errorf("invalid start time %q (want HH:MM)", s.StartTime)
		}
	}
	if s.RepeatWithinDay {
		if s.RepeatIntervalMin <= 0 {
			s.RepeatIntervalMin = 60
		}
		if _, ok := parseHHMM(s.LastRunTime); !ok {
			if strings.TrimSpace(s.LastRunTime) == "" {
				s.LastRunTime = "23:59"
			} else {
				return fmt.Errorf("invalid last run time %q (want HH:MM)", s.LastRunTime)
			}
		}
	}
	switch s.Frequency {
	case "daily":
	case "weekly":
		if len(s.Weekdays) == 0 {
			return errors.New("select at least one weekday for weekly schedule")
		}
		seen := make(map[int]bool)
		var clean []int
		for _, wd := range s.Weekdays {
			if wd < 0 || wd > 6 {
				return fmt.Errorf("invalid weekday %d", wd)
			}
			if !seen[wd] {
				seen[wd] = true
				clean = append(clean, wd)
			}
		}
		sort.Ints(clean)
		s.Weekdays = clean
	case "monthly":
		if s.DayOfMonth < 1 || s.DayOfMonth > 31 {
			return errors.New("day of month must be between 1 and 31")
		}
	case "once":
		if _, err := time.Parse("2006-01-02", strings.TrimSpace(s.RunDate)); err != nil {
			return errors.New("valid run date (YYYY-MM-DD) is required for one-time schedule")
		}
	default:
		return fmt.Errorf("unsupported schedule frequency %q", s.Frequency)
	}
	return nil
}

func formatActionSummary(t ScheduledTask) string {
	switch t.Type {
	case TaskTypeUserScript:
		first := strings.TrimSpace(strings.Split(t.Script, "\n")[0])
		if len(first) > 64 {
			first = first[:61] + "..."
		}
		if t.Category == TaskCategoryTriggered {
			ev := "Boot-up"
			if t.TriggerEvent == TriggerEventShutdown {
				ev = "Shutdown"
			}
			return fmt.Sprintf("[%s] Run: %s", ev, first)
		}
		return "Run: " + first
	case TaskTypeRecycleBin:
		scope := "all folders"
		if t.RecycleScope == "selected" {
			scope = fmt.Sprintf("%d folder(s)", len(t.RecycleFolderIDs))
		}
		switch t.RecyclePolicy {
		case "older_than_days":
			return fmt.Sprintf("Prune %s (>%dd)", scope, t.RecycleRetentionDays)
		case "limit_size_mb":
			return fmt.Sprintf("Cap %s (%d MiB)", scope, t.RecycleMaxSizeMB)
		default:
			return fmt.Sprintf("Empty %s", scope)
		}
	case TaskTypeBeepControl:
		return fmt.Sprintf("Beep for %ds", t.BeepDurationSec)
	case TaskTypeService:
		verb := "Start"
		if t.ServiceAction == "stop" {
			verb = "Stop"
		}
		return fmt.Sprintf("%s %s", verb, strings.ToUpper(strings.Join(t.Services, ", ")))
	case TaskTypeLogRotation:
		return "Sync, rotate & prune system logs"
	case TaskTypeDataScrubbing:
		return formatMaintenanceSummary("2-phase scrub", t.TargetID)
	case TaskTypeVolumeDefrag:
		return formatMaintenanceSummary("Btrfs defrag", t.TargetID)
	case TaskTypeBtrfsBalance:
		return formatMaintenanceSummary("Btrfs balance", t.TargetID)
	case TaskTypeSSDTrim:
		return formatMaintenanceSummary("SSD fstrim", t.TargetID)
	case TaskTypeSystemGC:
		return "Scan & remove stale temporary, partial, and staging files"
	case TaskTypeAppImagePrune:
		return "Prune unused PUQ App container images"
	case TaskTypeDockerImagePrune:
		return "Prune unused Container Manager images"
	case TaskTypeDockerVolumeTrim:
		return formatMaintenanceSummary("Reclaim unused blocks on Docker Quota Volumes (fstrim)", t.TargetID)
	case TaskTypeAppAutoUpdate:
		return "Check catalogs & auto-update eligible PUQ Apps"
	case TaskTypeOSUpdateCheck:
		return "Check GitHub Releases for OS updates (manual install only)"
	default:
		return t.Type
	}
}

func formatMaintenanceSummary(prefix, target string) string {
	if target == "" || strings.EqualFold(target, "all") {
		return prefix + " (all volumes)"
	}
	return fmt.Sprintf("%s (%s)", prefix, target)
}

func cloneTask(t ScheduledTask) ScheduledTask {
	if t.Schedule.Weekdays != nil {
		t.Schedule.Weekdays = append([]int(nil), t.Schedule.Weekdays...)
	}
	if t.RecycleFolderIDs != nil {
		t.RecycleFolderIDs = append([]string(nil), t.RecycleFolderIDs...)
	}
	if t.Services != nil {
		t.Services = append([]string(nil), t.Services...)
	}
	return t
}

func newTaskID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%d-%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func truncateOutput(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n... (output truncated)"
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.max {
		rem := b.max - b.buf.Len()
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}
