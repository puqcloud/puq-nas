// SPDX-License-Identifier: GPL-3.0-or-later

package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// Service lifecycle states exposed via supervisor API and Web UI.
const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateRunning  = "running"
	StateDegraded = "degraded"
	StateStopping = "stopping"
	StateFailed   = "failed"
)

// ErrCriticalService indicates an attempt to stop a critical service without explicit confirmation.
var ErrCriticalService = errors.New("critical service requires confirmation to stop")

// ErrServiceNotFound indicates an unknown service identifier.
var ErrServiceNotFound = errors.New("service not found")

// ServiceStatus describes the live operational status of one supervised service.
type ServiceStatus struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	State        string   `json:"state"`
	Stage        int      `json:"stage"`
	Critical     bool     `json:"critical"`
	Enabled      bool     `json:"enabled"`
	PID          int      `json:"pid"`
	Version      string   `json:"version,omitempty"`
	UptimeSec    int64    `json:"uptime_sec"`
	RestartCount int      `json:"restart_count"`
	DependsOn    []string `json:"depends_on,omitempty"`
	LastError    string   `json:"last_error,omitempty"`
	HealthDetail string   `json:"health_detail,omitempty"`
	RSSBytes        int64    `json:"rss_bytes"`
	StartupPriority int      `json:"startup_priority,omitempty"`
	Nice            int      `json:"nice,omitempty"`
	IOClass         string   `json:"io_class,omitempty"`
	IOPriority      int      `json:"io_priority,omitempty"`
	OOMScoreAdj     int      `json:"oom_score_adj,omitempty"`
	StartedAt       string   `json:"started_at,omitempty"`
	UpdatedAt       string   `json:"updated_at"`
}

type managedService struct {
	manifest     Manifest
	logs         *LogBuffer
	state        string
	pid          int
	version         string
	restartCount    int
	unhealthyStreak int
	lastError       string
	healthDetail string
	rssBytes     int64
	startedAt    time.Time
	updatedAt    time.Time
	crashTimes   []time.Time

	active   bool
	stopOnce sync.Once
	stopCh   chan struct{}
	loopDone chan struct{}
}

// Manager coordinates lifecycle, health checks, restarts, and log capture for declared services.
type Manager struct {
	mu       sync.Mutex
	order    []string
	services map[string]*managedService

	currentStage    int
	HealthInterval  time.Duration
	HealthGrace     time.Duration
	StopTimeout     time.Duration
	CrashWindow     time.Duration
	CrashThreshold  int
	BackoffSchedule []time.Duration
}

// NewManager builds a Manager for the supplied service manifests and log directory.
func NewManager(manifests []Manifest, logDir string) (*Manager, error) {
	sorted, err := ValidateAndSort(manifests)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	mgr := &Manager{
		order:           make([]string, 0, len(sorted)),
		services:        make(map[string]*managedService, len(sorted)),
		HealthInterval:  5 * time.Second,
		HealthGrace:     5 * time.Second,
		StopTimeout:     10 * time.Second,
		CrashWindow:     60 * time.Second,
		CrashThreshold:  5,
		BackoffSchedule: []time.Duration{1 * time.Second, 2 * time.Second, 5 * time.Second, 15 * time.Second},
	}
	for _, m := range sorted {
		mgr.order = append(mgr.order, m.ID)
		mgr.services[m.ID] = &managedService{
			manifest:  m,
			logs:      NewLogBuffer(m.ID, logDir, defaultLogCapacity),
			state:     StateStopped,
			updatedAt: now,
		}
	}
	return mgr, nil
}

// StartStage launches all enabled services with manifest.Stage <= stage in dependency order.
func (m *Manager) StartStage(stage int) error {
	m.mu.Lock()
	if stage > m.currentStage {
		m.currentStage = stage
	}
	var toStart []string
	for _, id := range m.order {
		ms := m.services[id]
		if ms.manifest.IsEnabled() && ms.manifest.Stage <= stage && !ms.active {
			toStart = append(toStart, id)
		}
	}
	m.mu.Unlock()

	for _, id := range toStart {
		if err := m.StartService(id); err != nil {
			return err
		}
	}
	return nil
}

// StartService ensures dependencies are active and starts the named service.
func (m *Manager) StartService(id string) error {
	m.mu.Lock()
	ms, ok := m.services[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrServiceNotFound, id)
	}
	deps := append([]string(nil), ms.manifest.DependsOn...)
	m.mu.Unlock()

	for _, dep := range deps {
		if err := m.StartService(dep); err != nil {
			return fmt.Errorf("start dependency %s for %s: %w", dep, id, err)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if isHostShuttingDown() {
		return errors.New("host is shutting down")
	}
	ms = m.services[id]
	if ms.active {
		return nil
	}
	ms.crashTimes = nil
	ms.lastError = ""
	ms.healthDetail = ""
	ms.state = StateStarting
	ms.updatedAt = time.Now().UTC()
	ms.active = true
	ms.stopOnce = sync.Once{}
	ms.stopCh = make(chan struct{})
	ms.loopDone = make(chan struct{})

	go m.superviseLoop(ms, ms.stopCh, ms.loopDone)
	return nil
}

// StopService stops the named service, requiring force=true if the service is marked critical.
func (m *Manager) StopService(id string, force bool) error {
	m.mu.Lock()
	ms, ok := m.services[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrServiceNotFound, id)
	}
	if ms.manifest.Critical && !force {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrCriticalService, id)
	}
	if !ms.active {
		ms.state = StateStopped
		ms.pid = 0
		ms.updatedAt = time.Now().UTC()
		m.mu.Unlock()
		return nil
	}
	ms.state = StateStopping
	ms.updatedAt = time.Now().UTC()
	ms.stopOnce.Do(func() {
		close(ms.stopCh)
	})
	done := ms.loopDone
	m.mu.Unlock()

	<-done
	return nil
}

// RestartService performs a forced stop followed by a fresh start of the named service.
func (m *Manager) RestartService(id string) error {
	if err := m.StopService(id, true); err != nil {
		return err
	}
	m.mu.Lock()
	if ms, ok := m.services[id]; ok {
		ms.restartCount++
	}
	m.mu.Unlock()
	return m.StartService(id)
}

// ShutdownAll stops all running services in reverse dependency order and closes their log buffers.
func (m *Manager) ShutdownAll(ctx context.Context) {
	m.mu.Lock()
	rev := make([]string, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		rev = append(rev, m.order[i])
	}
	m.mu.Unlock()

	for _, id := range rev {
		done := make(chan struct{})
		go func(svcID string) {
			_ = m.StopService(svcID, true)
			close(done)
		}(id)

		select {
		case <-done:
		case <-ctx.Done():
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ms := range m.services {
		ms.logs.Close()
	}
}

// ListServices returns a snapshot of all configured service statuses in declaration order.
func (m *Manager) ListServices() []ServiceStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ServiceStatus, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.snapshotLocked(m.services[id]))
	}
	return out
}

// GetService returns the current status snapshot for one service.
func (m *Manager) GetService(id string) (ServiceStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.services[id]
	if !ok {
		return ServiceStatus{}, false
	}
	return m.snapshotLocked(ms), true
}

// ServiceLogs returns recent redacted log lines for the named service.
func (m *Manager) ServiceLogs(id string, limit int, level string) ([]LogEntry, error) {
	m.mu.Lock()
	ms, ok := m.services[id]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrServiceNotFound, id)
	}
	return ms.logs.List(limit, level), nil
}

// SubscribeLogs subscribes to live log entries for the named service.
func (m *Manager) SubscribeLogs(id string) (<-chan LogEntry, func(), error) {
	m.mu.Lock()
	ms, ok := m.services[id]
	m.mu.Unlock()
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s", ErrServiceNotFound, id)
	}
	ch, unsub := ms.logs.Subscribe()
	return ch, unsub, nil
}

func (m *Manager) snapshotLocked(ms *managedService) ServiceStatus {
	var uptime int64
	startedAt := ""
	if !ms.startedAt.IsZero() && (ms.state == StateRunning || ms.state == StateStarting || ms.state == StateDegraded || ms.state == StateStopping) {
		uptime = int64(time.Since(ms.startedAt).Seconds())
		if uptime < 0 {
			uptime = 0
		}
		startedAt = ms.startedAt.UTC().Format(time.RFC3339)
	}
	var rss int64
	if ms.pid > 0 {
		rss = readProcRSSBytes(ms.pid)
		ms.rssBytes = rss
	}
	deps := append([]string(nil), ms.manifest.DependsOn...)
	return ServiceStatus{
		ID:           ms.manifest.ID,
		Name:         ms.manifest.Name,
		Description:  ms.manifest.Description,
		State:        ms.state,
		Stage:        ms.manifest.Stage,
		Critical:     ms.manifest.Critical,
		Enabled:      ms.manifest.IsEnabled(),
		PID:          ms.pid,
		Version:      ms.version,
		UptimeSec:    uptime,
		RestartCount: ms.restartCount,
		DependsOn:    deps,
		LastError:       ms.lastError,
		HealthDetail:    ms.healthDetail,
		RSSBytes:        rss,
		StartupPriority: ms.manifest.StartupPriority,
		Nice:            ms.manifest.Nice,
		IOClass:         ms.manifest.IOClass,
		IOPriority:      ms.manifest.IOPriority,
		OOMScoreAdj:     ms.manifest.OOMScoreAdj,
		StartedAt:       startedAt,
		UpdatedAt:       ms.updatedAt.UTC().Format(time.RFC3339),
	}
}

func (m *Manager) superviseLoop(ms *managedService, stopCh <-chan struct{}, doneCh chan struct{}) {
	defer func() {
		m.mu.Lock()
		ms.active = false
		ms.pid = 0
		ms.startedAt = time.Time{}
		ms.updatedAt = time.Now().UTC()
		m.mu.Unlock()
		close(doneCh)
	}()

	manifest := ms.manifest
	healthInterval := m.HealthInterval
	if healthInterval <= 0 {
		healthInterval = 5 * time.Second
	}
	healthGrace := m.HealthGrace
	if healthGrace <= 0 {
		healthGrace = 5 * time.Second
	}
	stopTimeout := m.StopTimeout
	if stopTimeout <= 0 {
		stopTimeout = 10 * time.Second
	}
	crashWindow := m.CrashWindow
	if crashWindow <= 0 {
		crashWindow = 60 * time.Second
	}
	crashThreshold := m.CrashThreshold
	if crashThreshold <= 0 {
		crashThreshold = 5
	}

	for {
		select {
		case <-stopCh:
			m.mu.Lock()
			ms.state = StateStopped
			ms.pid = 0
			ms.startedAt = time.Time{}
			ms.updatedAt = time.Now().UTC()
			m.mu.Unlock()
			return
		default:
		}

		cmd := exec.Command(manifest.Binary, manifest.Args...)
		gomemlimit := ResolveGOMEMLIMIT(manifest.GOMEMLIMIT, manifest.MemoryLimitPct)
		if len(manifest.Env) > 0 || manifest.MemlockUnlimited || gomemlimit != "" {
			env := os.Environ()
			for k, v := range manifest.Env {
				env = append(env, k+"="+v)
			}
			if manifest.MemlockUnlimited {
				env = append(env, "PUQNAS_MEMLOCK_UNLIMITED=1")
			}
			if gomemlimit != "" {
				env = append(env, "GOMEMLIMIT="+gomemlimit)
			}
			cmd.Env = env
		}

		stdout, errOut := cmd.StdoutPipe()
		stderr, errErr := cmd.StderrPipe()
		if errOut != nil || errErr != nil {
			err := errOut
			if err == nil {
				err = errErr
			}
			ms.logs.Append("stderr", fmt.Sprintf("ERROR supervisor pipe setup failed: %v", err))
			if !m.handleExitAndWait(ms, err, stopCh, crashWindow, crashThreshold) {
				return
			}
			continue
		}

		if err := cmd.Start(); err != nil {
			ms.logs.Append("stderr", fmt.Sprintf("ERROR supervisor failed to start %s: %v", manifest.Binary, err))
			if !m.handleExitAndWait(ms, err, stopCh, crashWindow, crashThreshold) {
				return
			}
			continue
		}

		pid := cmd.Process.Pid
		ApplyProcessPriority(pid, manifest.Nice, manifest.IOClass, manifest.IOPriority, manifest.OOMScoreAdj)
		startedAt := time.Now().UTC()
		ms.logs.Append("stdout", fmt.Sprintf("INFO supervisor started %s (pid=%d)", manifest.ID, pid))

		m.mu.Lock()
		ms.pid = pid
		ms.startedAt = startedAt
		ms.updatedAt = startedAt
		ms.healthDetail = ""
		if manifest.HealthURL == "" {
			ms.state = StateRunning
			ms.healthDetail = "process alive"
			ms.lastError = ""
		} else {
			ms.state = StateStarting
		}
		m.mu.Unlock()

		var ioWG sync.WaitGroup
		ioWG.Add(2)
		go scanLogPipe(&ioWG, stdout, "stdout", ms.logs)
		go scanLogPipe(&ioWG, stderr, "stderr", ms.logs)

		waitCh := make(chan error, 1)
		go func() {
			ioWG.Wait()
			waitCh <- cmd.Wait()
		}()

		initialProbe := time.NewTimer(200 * time.Millisecond)
		healthTicker := time.NewTicker(healthInterval)
		stoppedByRequest := false
		var exitErr error

	loopWait:
		for {
			select {
			case <-stopCh:
				stoppedByRequest = true
				m.terminateProcess(cmd, waitCh, stopTimeout, ms.logs)
				exitErr = nil
				break loopWait
			case exitErr = <-waitCh:
				break loopWait
			case <-initialProbe.C:
				m.probeHealth(ms, startedAt, healthGrace)
			case <-healthTicker.C:
				m.probeHealth(ms, startedAt, healthGrace)
			}
		}
		initialProbe.Stop()
		healthTicker.Stop()

		if stoppedByRequest {
			m.mu.Lock()
			ms.state = StateStopped
			ms.pid = 0
			ms.startedAt = time.Time{}
			ms.healthDetail = "stopped by supervisor"
			ms.updatedAt = time.Now().UTC()
			m.mu.Unlock()
			ms.logs.Append("stdout", fmt.Sprintf("INFO supervisor stopped %s", manifest.ID))
			return
		}

		exitMsg := "exited cleanly"
		if exitErr != nil {
			exitMsg = fmt.Sprintf("exited unexpectedly: %v", exitErr)
		}
		ms.logs.Append("stderr", fmt.Sprintf("WARN supervisor observed %s %s", manifest.ID, exitMsg))

		if !m.handleExitAndWait(ms, exitErr, stopCh, crashWindow, crashThreshold) {
			return
		}
	}
}

func (m *Manager) terminateProcess(cmd *exec.Cmd, waitCh <-chan error, timeout time.Duration, logs *LogBuffer) {
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-waitCh:
		return
	case <-timer.C:
		logs.Append("stderr", "WARN supervisor stop timeout exceeded, sending SIGKILL")
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-waitCh
	}
}

func isHostShuttingDown() bool {
	_, err := os.Stat("/run/puqnas-shutting-down")
	return err == nil
}

func (m *Manager) handleExitAndWait(ms *managedService, exitErr error, stopCh <-chan struct{}, window time.Duration, threshold int) bool {
	if isHostShuttingDown() {
		m.mu.Lock()
		ms.active = false
		ms.state = StateStopped
		ms.pid = 0
		ms.startedAt = time.Time{}
		ms.updatedAt = time.Now().UTC()
		m.mu.Unlock()
		return false
	}
	policy := ms.manifest.RestartPolicy
	if policy == RestartNever || (policy == RestartOnFailure && exitErr == nil) {
		m.mu.Lock()
		ms.state = StateStopped
		ms.pid = 0
		ms.startedAt = time.Time{}
		if exitErr != nil {
			ms.lastError = exitErr.Error()
		}
		ms.updatedAt = time.Now().UTC()
		m.mu.Unlock()
		return false
	}

	now := time.Now().UTC()
	m.mu.Lock()
	var recent []time.Time
	for _, ts := range ms.crashTimes {
		if now.Sub(ts) <= window {
			recent = append(recent, ts)
		}
	}
	recent = append(recent, now)
	ms.crashTimes = recent

	if len(recent) >= threshold {
		ms.state = StateFailed
		ms.pid = 0
		ms.startedAt = time.Time{}
		ms.lastError = "crash loop detected: too many restarts"
		ms.updatedAt = now
		m.mu.Unlock()
		ms.logs.Append("stderr", fmt.Sprintf("ERROR %s entered failed state: crash loop detected (%d exits in %s)", ms.manifest.ID, len(recent), window))
		return false
	}

	ms.restartCount++
	ms.pid = 0
	ms.startedAt = time.Time{}
	ms.state = StateStarting
	if exitErr != nil {
		ms.lastError = exitErr.Error()
	} else {
		ms.lastError = "process exited unexpectedly"
	}
	ms.updatedAt = now

	backoff := 1 * time.Second
	if len(m.BackoffSchedule) > 0 {
		idx := len(recent) - 1
		if idx >= len(m.BackoffSchedule) {
			idx = len(m.BackoffSchedule) - 1
		}
		backoff = m.BackoffSchedule[idx]
	}
	m.mu.Unlock()

	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-stopCh:
		m.mu.Lock()
		ms.state = StateStopped
		ms.updatedAt = time.Now().UTC()
		m.mu.Unlock()
		return false
	case <-timer.C:
		return true
	}
}

func (m *Manager) probeHealth(ms *managedService, startedAt time.Time, grace time.Duration) {
	manifest := ms.manifest
	if manifest.HealthURL == "" {
		return
	}

	var client *http.Client
	if manifest.SocketPath != "" {
		client = svc.NewUnixHTTPClient(manifest.SocketPath, 3*time.Second)
	} else {
		client = &http.Client{Timeout: 3 * time.Second}
	}

	req, err := http.NewRequest(http.MethodGet, manifest.HealthURL, nil)
	if err != nil {
		return
	}
	res, err := client.Do(req)
	now := time.Now().UTC()
	if err != nil {
		m.mu.Lock()
		prevState := ms.state
		if ms.active && ms.state != StateStopping {
			if time.Since(startedAt) >= grace {
				ms.unhealthyStreak++
				if ms.unhealthyStreak >= 2 {
					ms.state = StateDegraded
				}
			}
			ms.lastError = err.Error()
			ms.healthDetail = "health check unreachable"
			ms.updatedAt = now
		}
		streak := ms.unhealthyStreak
		pid := ms.pid
		shouldAutoRestart := ms.active && ms.state == StateDegraded && manifest.RestartPolicy == RestartAlways && !manifest.Critical && streak >= 6
		m.mu.Unlock()
		if prevState != StateDegraded && ms.state == StateDegraded && time.Since(startedAt) >= grace {
			ms.logs.Append("stderr", fmt.Sprintf("WARN supervisor health check failed for %s: %v", manifest.ID, err))
		}
		if shouldAutoRestart && pid > 0 {
			ms.logs.Append("stderr", fmt.Sprintf("ERROR supervisor watchdog restarting unresponsive service %s after %d failed health probes (%v)", manifest.ID, streak, err))
			if proc, perr := os.FindProcess(pid); perr == nil {
				_ = proc.Signal(syscall.SIGTERM)
			}
		}
		return
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		m.mu.Lock()
		prevState := ms.state
		if ms.active && ms.state != StateStopping {
			if time.Since(startedAt) >= grace {
				ms.unhealthyStreak++
				if ms.unhealthyStreak >= 2 {
					ms.state = StateDegraded
				}
			}
			ms.lastError = fmt.Sprintf("health check returned HTTP %d", res.StatusCode)
			ms.healthDetail = fmt.Sprintf("HTTP %d", res.StatusCode)
			ms.updatedAt = now
		}
		streak := ms.unhealthyStreak
		pid := ms.pid
		shouldAutoRestart := ms.active && ms.state == StateDegraded && manifest.RestartPolicy == RestartAlways && !manifest.Critical && streak >= 6
		m.mu.Unlock()
		if prevState != StateDegraded && ms.state == StateDegraded && time.Since(startedAt) >= grace {
			ms.logs.Append("stderr", fmt.Sprintf("WARN supervisor health check failed for %s: HTTP %d", manifest.ID, res.StatusCode))
		}
		if shouldAutoRestart && pid > 0 {
			ms.logs.Append("stderr", fmt.Sprintf("ERROR supervisor watchdog restarting unresponsive service %s after %d failed health probes (HTTP %d)", manifest.ID, streak, res.StatusCode))
			if proc, perr := os.FindProcess(pid); perr == nil {
				_ = proc.Signal(syscall.SIGTERM)
			}
		}
		return
	}

	var payload svc.HealthPayload
	_ = json.NewDecoder(io.LimitReader(res.Body, 16*1024)).Decode(&payload)

	m.mu.Lock()
	prevState := ms.state
	if ms.active && ms.state != StateStopping {
		ms.state = StateRunning
		ms.unhealthyStreak = 0
		if payload.Version != "" {
			ms.version = payload.Version
		}
		if payload.Detail != "" {
			ms.healthDetail = payload.Detail
		} else if payload.Status != "" {
			ms.healthDetail = payload.Status
		} else {
			ms.healthDetail = "ok"
		}
		ms.lastError = ""
		ms.updatedAt = now
	}
	detail := ms.healthDetail
	m.mu.Unlock()
	if prevState == StateDegraded {
		ms.logs.Append("stdout", fmt.Sprintf("INFO supervisor service %s recovered (%s)", manifest.ID, detail))
	}
}

func scanLogPipe(wg *sync.WaitGroup, r io.Reader, stream string, logs *LogBuffer) {
	defer wg.Done()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 64*1024)
	for scanner.Scan() {
		logs.Append(stream, scanner.Text())
	}
}

func readProcRSSBytes(pid int) int64 {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages < 0 {
		return 0
	}
	return pages * int64(os.Getpagesize())
}
