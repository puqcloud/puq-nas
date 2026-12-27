// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultDockerSocket     = "/run/puqnas/docker/docker.sock"
	DefaultContainerdSocket = "/run/puqnas/docker/containerd.sock"
	DefaultDockerRunDir     = "/run/puqnas/docker"
	DefaultCDIDir           = "/var/run/cdi"
)

var errDockerdExitedEarly = errors.New("dockerd exited during startup")

// EngineStatus describes the live state of Stage 2 containerd + dockerd.
type EngineStatus struct {
	State           string `json:"state"` // "awaiting_storage" | "starting" | "running" | "stopped" | "error"
	Phase           string `json:"phase,omitempty"`
	VolumeID        string `json:"volume_id,omitempty"`
	VolumeName      string `json:"volume_name,omitempty"`
	DataRoot        string `json:"data_root,omitempty"`
	SocketPath      string `json:"socket_path"`
	DockerPID       int    `json:"docker_pid,omitempty"`
	ContainerdPID   int    `json:"containerd_pid,omitempty"`
	Version         string `json:"version,omitempty"`
	StorageDriver   string `json:"storage_driver,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	UptimeSeconds   int64  `json:"uptime_seconds,omitempty"`
	StartingSince   string `json:"starting_since,omitempty"`
	StartingSeconds int64  `json:"starting_seconds,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

// DaemonManager supervises Stage 2 containerd and dockerd on a mounted Btrfs volume.
type DaemonManager struct {
	mu                 sync.Mutex
	startMu            sync.Mutex
	runDir             string
	socketPath         string
	containerdSock     string
	cdiDir             string

	volumeID           string
	volumeName         string
	dataRoot           string
	state              string
	phase              string
	lastError          string
	startedAt          time.Time
	startingAt         time.Time
	cachedVersion      string
	cachedDriver       string
	networkDBRecovered bool
	pendingAutostart   []AutostartContainerCandidate
	containerdCmd      *exec.Cmd
	dockerdCmd         *exec.Cmd
	dockerdExitCh      chan error
}

// NewDaemonManager creates a DaemonManager using the standard /run/puqnas/docker paths.
func NewDaemonManager() *DaemonManager {
	return &DaemonManager{
		runDir:         DefaultDockerRunDir,
		socketPath:     DefaultDockerSocket,
		containerdSock: DefaultContainerdSocket,
		cdiDir:         DefaultCDIDir,
		state:          "awaiting_storage",
	}
}

// SocketPath returns the Docker Engine Unix socket path.
func (m *DaemonManager) SocketPath() string {
	return m.socketPath
}

// Status returns a snapshot of the engine state without blocking on slow Docker calls.
func (m *DaemonManager) Status(ctx context.Context) EngineStatus {
	m.mu.Lock()
	if m.state == "running" && m.dockerdExitCh != nil {
		select {
		case <-m.dockerdExitCh:
			m.state = "error"
			m.phase = ""
			m.lastError = "dockerd exited unexpectedly"
			m.startedAt = time.Time{}
		default:
		}
	}
	st := EngineStatus{
		State:         m.state,
		Phase:         m.phase,
		VolumeID:      m.volumeID,
		VolumeName:    m.volumeName,
		DataRoot:      m.dataRoot,
		SocketPath:    m.socketPath,
		Version:       m.cachedVersion,
		StorageDriver: m.cachedDriver,
		LastError:     m.lastError,
	}
	if !m.startedAt.IsZero() && m.state == "running" {
		st.StartedAt = m.startedAt.UTC().Format(time.RFC3339)
		if uptime := int64(time.Since(m.startedAt).Seconds()); uptime > 0 {
			st.UptimeSeconds = uptime
		}
	}
	if !m.startingAt.IsZero() && m.state == "starting" {
		st.StartingSince = m.startingAt.UTC().Format(time.RFC3339)
		if elapsed := int64(time.Since(m.startingAt).Seconds()); elapsed >= 0 {
			st.StartingSeconds = elapsed
		}
	}
	if m.dockerdCmd != nil && m.dockerdCmd.Process != nil {
		st.DockerPID = m.dockerdCmd.Process.Pid
	}
	if m.containerdCmd != nil && m.containerdCmd.Process != nil {
		st.ContainerdPID = m.containerdCmd.Process.Pid
	}
	sock := m.socketPath
	m.mu.Unlock()

	if st.State == "running" && (st.Version == "" || st.StorageDriver == "") {
		qCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		client := NewEngineClient(sock)
		var ver, drv string
		if info, err := client.Version(qCtx); err == nil {
			ver = info.Version
		}
		if sysInfo, err := client.Info(qCtx); err == nil {
			drv = sysInfo.Driver
		}
		if ver != "" || drv != "" {
			m.mu.Lock()
			if ver != "" {
				m.cachedVersion = ver
				st.Version = ver
			}
			if drv != "" {
				m.cachedDriver = drv
				st.StorageDriver = drv
			}
			m.mu.Unlock()
		}
	}
	return st
}

// AutostartContainerCandidate describes a persisted container eligible for background startup after dockerd opens its API socket.
type AutostartContainerCandidate struct {
	ID         string
	Name       string
	Project    string
	Service    string
	IsAppScope bool
	Priority   int
}

func isInfraServicePriority(name, service string) int {
	combined := strings.ToLower(name + " " + service)
	for _, kw := range []string{"db", "mysql", "mariadb", "postgres", "redis", "etcd", "minio"} {
		if strings.Contains(combined, kw) {
			return 0
		}
	}
	return 1
}

// SnapshotAutostartContainers scans Docker's persisted container configs to find containers that
// should be started asynchronously once dockerd opens its Unix socket.
func SnapshotAutostartContainers(dataRoot string) []AutostartContainerCandidate {
	containersDir := filepath.Join(dataRoot, "containers")
	entries, err := os.ReadDir(containersDir)
	if err != nil {
		return nil
	}
	var out []AutostartContainerCandidate
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		cDir := filepath.Join(containersDir, ent.Name())
		cfgRaw, err := os.ReadFile(filepath.Join(cDir, "config.v2.json"))
		if err != nil {
			continue
		}
		hcRaw, err := os.ReadFile(filepath.Join(cDir, "hostconfig.json"))
		if err != nil {
			continue
		}
		var cfg struct {
			ID                     string `json:"ID"`
			Name                   string `json:"Name"`
			HasBeenManuallyStopped bool   `json:"HasBeenManuallyStopped"`
			State                  struct {
				Running  bool `json:"Running"`
				ExitCode int  `json:"ExitCode"`
			} `json:"State"`
			Config struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
		}
		if json.Unmarshal(cfgRaw, &cfg) != nil || strings.TrimSpace(cfg.ID) == "" {
			continue
		}
		var hc struct {
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
		}
		if json.Unmarshal(hcRaw, &hc) != nil {
			continue
		}
		policy := strings.ToLower(strings.TrimSpace(hc.RestartPolicy.Name))
		var shouldStart bool
		switch policy {
		case "always":
			shouldStart = true
		case "unless-stopped":
			shouldStart = !cfg.HasBeenManuallyStopped
		case "on-failure":
			shouldStart = !cfg.HasBeenManuallyStopped && (cfg.State.Running || cfg.State.ExitCode != 0)
		default:
			shouldStart = false
		}
		if !shouldStart {
			continue
		}
		labels := cfg.Config.Labels
		isApp := labels["puqnas.scope"] == "app" || strings.TrimSpace(labels["io.puqnas.app.id"]) != ""
		name := strings.TrimPrefix(strings.TrimSpace(cfg.Name), "/")
		proj := strings.TrimSpace(labels["com.docker.compose.project"])
		svc := strings.TrimSpace(labels["com.docker.compose.service"])
		out = append(out, AutostartContainerCandidate{
			ID:         cfg.ID,
			Name:       name,
			Project:    proj,
			Service:    svc,
			IsAppScope: isApp,
			Priority:   isInfraServicePriority(name, svc),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ConsumePendingAutostart returns and clears the autostart container list captured before dockerd launch.
func (m *DaemonManager) ConsumePendingAutostart() []AutostartContainerCandidate {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.pendingAutostart
	m.pendingAutostart = nil
	return out
}

// ConsumeNetworkDBRecovered returns true once if EnsureRunning self-healed a corrupted network DB.
func (m *DaemonManager) ConsumeNetworkDBRecovered() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := m.networkDBRecovered
	m.networkDBRecovered = false
	return v
}

// EnsureRunning starts containerd and dockerd on mountPath/@puq-docker if not already running there.
func (m *DaemonManager) EnsureRunning(ctx context.Context, volumeID, volumeName, mountPath string) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()

	mountPath = strings.TrimSpace(mountPath)
	if mountPath == "" {
		m.mu.Lock()
		m.state = "awaiting_storage"
		m.phase = "Awaiting storage volume"
		m.lastError = "no mounted storage volume selected for Docker engine"
		m.mu.Unlock()
		return errors.New("no mounted storage volume selected for Docker engine")
	}
	if !isMountedBtrfs(mountPath) {
		m.mu.Lock()
		m.state = "awaiting_storage"
		m.phase = "Awaiting storage volume"
		m.lastError = fmt.Sprintf("volume path %s is not mounted yet", mountPath)
		m.mu.Unlock()
		return fmt.Errorf("volume path %s is not mounted as btrfs yet", mountPath)
	}

	subvolRoot := filepath.Join(mountPath, "@puq-docker")
	dataRoot := filepath.Join(subvolRoot, "data-root")
	containerdRoot := filepath.Join(subvolRoot, "containerd-root")

	// Adopt an already-running dockerd on the same data-root (including after puqnas-apps restart).
	if m.tryAdoptRunningSocket(volumeID, volumeName, dataRoot) {
		return nil
	}

	// If a live dockerd is already initializing for this data-root, keep waiting on it instead of killing it.
	m.mu.Lock()
	alreadyStartingSame := m.state == "starting" && m.dataRoot == dataRoot && m.isDockerProcessAliveLocked()
	m.mu.Unlock()

	if alreadyStartingSame {
		if err := m.waitForDockerReady(ctx); err == nil {
			m.finalizeRunning(volumeID, volumeName, dataRoot)
			return nil
		} else if ctx.Err() != nil && m.isDockerProcessAlive() {
			return ctx.Err()
		} else if errors.Is(err, errDockerdExitedEarly) && isNetworkControllerBridgeConflict() {
			if recErr := m.recoverNetworkDBAndRestart(ctx, volumeID, volumeName, subvolRoot, dataRoot, containerdRoot); recErr == nil {
				return nil
			} else {
				return recErr
			}
		}
		_ = m.Stop(context.Background())
	} else if m.Status(ctx).State == "running" {
		// Different data-root: stop the old daemon cleanly before switching.
		_ = m.Stop(ctx)
	}

	return m.startAndWaitWithRecovery(ctx, volumeID, volumeName, subvolRoot, dataRoot, containerdRoot, true)
}

func temporarilyYieldRAIDSync() func() {
	const path = "/proc/sys/dev/raid/speed_limit_min"
	raw, err := os.ReadFile(path)
	if err != nil {
		return func() {}
	}
	orig := strings.TrimSpace(string(raw))
	val, err := strconv.Atoi(orig)
	if err != nil || val <= 1000 {
		return func() {}
	}
	if os.WriteFile(path, []byte("1000\n"), 0o644) != nil {
		return func() {}
	}
	return func() {
		_ = os.WriteFile(path, []byte(orig+"\n"), 0o644)
	}
}

func (m *DaemonManager) startAndWaitWithRecovery(ctx context.Context, volumeID, volumeName, subvolRoot, dataRoot, containerdRoot string, allowNetRecover bool) error {
	restoreRAIDSync := temporarilyYieldRAIDSync()
	defer restoreRAIDSync()

	m.mu.Lock()
	m.state = "starting"
	m.phase = "Preparing Docker runtime directories..."
	m.volumeID = volumeID
	m.volumeName = volumeName
	m.dataRoot = dataRoot
	m.startingAt = time.Now()
	m.lastError = ""
	m.cachedVersion = ""
	m.cachedDriver = ""
	m.mu.Unlock()

	if err := ensureSubvolumeOrDir(subvolRoot); err != nil {
		return m.failStart(fmt.Errorf("prepare @puq-docker subvolume: %w", err))
	}
	for _, dir := range []string{dataRoot, containerdRoot, filepath.Join(dataRoot, "containers"), m.runDir, filepath.Join(m.runDir, "exec"), filepath.Join(m.runDir, "containerd-state"), m.cdiDir} {
		perm := os.FileMode(0o755)
		if dir == m.runDir {
			perm = 0o700
		}
		if err := os.MkdirAll(dir, perm); err != nil {
			return m.failStart(fmt.Errorf("create directory %s: %w", dir, err))
		}
	}
	_ = os.Chmod(m.runDir, 0o700)
	for _, nocowDir := range []string{subvolRoot, dataRoot, containerdRoot, filepath.Join(dataRoot, "containers")} {
		_ = exec.Command("chattr", "+C", nocowDir).Run()
	}

	// Enable IPv4 forwarding required for bridge networking.
	_ = os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0o644)

	containerdCfgPath := filepath.Join(m.runDir, "containerd.toml")
	// Disable unused CRI plugin (dockerd uses native containerd gRPC + CDI).
	containerdCfg := fmt.Sprintf(`version = 2
root = %q
state = %q
disabled_plugins = ["io.containerd.grpc.v1.cri"]

[grpc]
  address = %q
`, containerdRoot, filepath.Join(m.runDir, "containerd-state"), m.containerdSock)
	if err := os.WriteFile(containerdCfgPath, []byte(containerdCfg), 0o600); err != nil {
		return m.failStart(fmt.Errorf("write containerd.toml: %w", err))
	}

	daemonCfg := map[string]any{
		"data-root":           dataRoot,
		"exec-root":           filepath.Join(m.runDir, "exec"),
		"pidfile":             filepath.Join(m.runDir, "dockerd.pid"),
		"hosts":               []string{"unix://" + m.socketPath},
		"containerd":          m.containerdSock,
		"iptables":            true,
		"ip-forward":          true,
		"live-restore":        false,
		"shutdown-timeout":    10,
		"userland-proxy-path": "/usr/bin/docker-proxy",
		"init-path":           "/usr/bin/docker-init",
		"features":            map[string]bool{"cdi": true},
		"log-driver":          "json-file",
		"log-opts": map[string]string{
			"max-size": "10m",
			"max-file": "3",
		},
		"default-ulimits": map[string]any{
			"nofile": map[string]any{
				"Name": "nofile",
				"Soft": 65536,
				"Hard": 262144,
			},
		},
	}
	daemonCfgRaw, _ := json.MarshalIndent(daemonCfg, "", "  ")
	daemonCfgPath := filepath.Join(m.runDir, "daemon.json")
	if err := os.WriteFile(daemonCfgPath, append(daemonCfgRaw, '\n'), 0o600); err != nil {
		return m.failStart(fmt.Errorf("write daemon.json: %w", err))
	}

	_ = os.Remove(m.containerdSock)
	_ = os.Remove(m.socketPath)

	containerdBin, err := exec.LookPath("containerd")
	if err != nil {
		return m.failStart(fmt.Errorf("containerd binary not found: %w", err))
	}
	dockerdBin, err := exec.LookPath("dockerd")
	if err != nil {
		return m.failStart(fmt.Errorf("dockerd binary not found: %w", err))
	}

	// Disable Btrfs Copy-on-Write on BoltDB database directories to eliminate fdatasync() write amplification.
	ensureBoltDBNoCoW(filepath.Join(dataRoot, "network", "files"), "local-kv.db")
	ensureBoltDBNoCoW(filepath.Join(containerdRoot, "io.containerd.metadata.v1.bolt"), "meta.db")
	ensureBoltDBNoCoW(filepath.Join(dataRoot, "volumes"), "metadata.db")
	for _, bkDB := range []string{"metadata_v2.db", "history.db", "cache.db", "snapshots.db", "containerdmeta.db"} {
		ensureBoltDBNoCoW(filepath.Join(dataRoot, "buildkit"), bkDB)
	}

	autostartCands := SnapshotAutostartContainers(dataRoot)
	m.mu.Lock()
	m.pendingAutostart = autostartCands
	m.mu.Unlock()

	m.setPhase("Starting containerd...")
	cdLog, err := os.OpenFile("/var/log/puqnas/containerd.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		cdLog = nil
	}
	cdCmd := exec.Command(containerdBin, "--config", containerdCfgPath)
	cdCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cdLog != nil {
		cdCmd.Stdout = cdLog
		cdCmd.Stderr = cdLog
	}
	if err := cdCmd.Start(); err != nil {
		if cdLog != nil {
			_ = cdLog.Close()
		}
		return m.failStart(fmt.Errorf("start containerd: %w", err))
	}
	if cdLog != nil {
		_ = cdLog.Close()
	}

	m.mu.Lock()
	m.containerdCmd = cdCmd
	m.mu.Unlock()
	go func() { _ = cdCmd.Wait() }()

	if err := waitForUnixSocket(ctx, m.containerdSock, 30*time.Second); err != nil {
		_ = m.Stop(context.Background())
		return m.failStart(fmt.Errorf("wait for containerd socket: %w", err))
	}

	m.setPhase("Starting dockerd...")
	ddLog, err := os.OpenFile("/var/log/puqnas/dockerd.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		ddLog = nil
	}
	ddCmd := exec.Command(dockerdBin, "--restart=false", "--config-file", daemonCfgPath)
	ddCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if ddLog != nil {
		ddCmd.Stdout = ddLog
		ddCmd.Stderr = ddLog
	}
	if err := ddCmd.Start(); err != nil {
		if ddLog != nil {
			_ = ddLog.Close()
		}
		_ = m.Stop(context.Background())
		return m.failStart(fmt.Errorf("start dockerd: %w", err))
	}
	if ddLog != nil {
		_ = ddLog.Close()
	}

	ddExitCh := make(chan error, 1)
	m.mu.Lock()
	m.dockerdCmd = ddCmd
	m.dockerdExitCh = ddExitCh
	m.mu.Unlock()
	go func() {
		ddExitCh <- ddCmd.Wait()
		close(ddExitCh)
	}()

	if err := m.waitForDockerReady(ctx); err != nil {
		if allowNetRecover && errors.Is(err, errDockerdExitedEarly) && isNetworkControllerBridgeConflict() {
			return m.recoverNetworkDBAndRestart(ctx, volumeID, volumeName, subvolRoot, dataRoot, containerdRoot)
		}
		// Never kill a live, still-initializing dockerd on context cancellation alone.
		if ctx.Err() != nil && m.isDockerProcessAlive() {
			return ctx.Err()
		}
		_ = m.Stop(context.Background())
		return m.failStart(fmt.Errorf("wait for dockerd ping: %w", err))
	}

	m.finalizeRunning(volumeID, volumeName, dataRoot)
	return nil
}

func (m *DaemonManager) recoverNetworkDBAndRestart(ctx context.Context, volumeID, volumeName, subvolRoot, dataRoot, containerdRoot string) error {
	m.setPhase("Recovering corrupted Docker network state...")
	_ = m.Stop(context.Background())
	kvPath := filepath.Join(dataRoot, "network", "files", "local-kv.db")
	if _, err := os.Stat(kvPath); err == nil {
		backup := fmt.Sprintf("%s.corrupt.%d", kvPath, time.Now().Unix())
		_ = os.Rename(kvPath, backup)
	}
	_ = exec.Command("ip", "link", "delete", "docker0").Run()
	m.mu.Lock()
	m.networkDBRecovered = true
	m.mu.Unlock()
	return m.startAndWaitWithRecovery(ctx, volumeID, volumeName, subvolRoot, dataRoot, containerdRoot, false)
}

func (m *DaemonManager) finalizeRunning(volumeID, volumeName, dataRoot string) {
	// Convenience root-only symlink (directory /run/puqnas/docker remains 0700).
	_ = os.Remove("/run/docker.sock")
	_ = os.Symlink(m.socketPath, "/run/docker.sock")

	m.mu.Lock()
	m.state = "running"
	m.phase = "Ready"
	m.volumeID = volumeID
	m.volumeName = volumeName
	m.dataRoot = dataRoot
	m.lastError = ""
	if m.startedAt.IsZero() {
		m.startedAt = time.Now()
	}
	m.mu.Unlock()
}

func (m *DaemonManager) tryAdoptRunningSocket(volumeID, volumeName, dataRoot string) bool {
	m.mu.Lock()
	curDataRoot := m.dataRoot
	sock := m.socketPath
	runDir := m.runDir
	m.mu.Unlock()

	if curDataRoot == "" {
		curDataRoot = readDaemonJSONDataRoot(filepath.Join(runDir, "daemon.json"))
	}
	if curDataRoot != dataRoot {
		return false
	}
	client := NewEngineClient(sock)
	pCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if client.Ping(pCtx) != nil {
		return false
	}
	m.finalizeRunning(volumeID, volumeName, dataRoot)
	return true
}

func readDaemonJSONDataRoot(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var cfg map[string]any
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	v, _ := cfg["data-root"].(string)
	return strings.TrimSpace(v)
}

func (m *DaemonManager) setPhase(phase string) {
	m.mu.Lock()
	m.phase = phase
	m.mu.Unlock()
}

// Stop gracefully shuts down dockerd and containerd.
func (m *DaemonManager) Stop(ctx context.Context) error {
	m.mu.Lock()
	dd := m.dockerdCmd
	cd := m.containerdCmd
	prevDataRoot := m.dataRoot
	runDir := m.runDir
	m.dockerdCmd = nil
	m.containerdCmd = nil
	m.dockerdExitCh = nil
	m.state = "stopped"
	m.phase = ""
	m.dataRoot = ""
	m.startedAt = time.Time{}
	m.startingAt = time.Time{}
	m.cachedVersion = ""
	m.cachedDriver = ""
	m.mu.Unlock()

	terminateCmd(ctx, dd, 45*time.Second)
	terminateCmd(ctx, cd, 10*time.Second)
	if prevDataRoot == "" && runDir != "" {
		prevDataRoot = readDaemonJSONDataRoot(filepath.Join(runDir, "daemon.json"))
	}
	unmountDockerSubmounts(prevDataRoot, runDir)
	_ = os.Remove("/run/docker.sock")
	return nil
}

func unmountDockerSubmounts(dataRoot, runDir string) {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return
	}
	var prefixes []string
	if cleanDataRoot := filepath.Clean(strings.TrimSpace(dataRoot)); cleanDataRoot != "" && cleanDataRoot != "/" {
		subvolRoot := filepath.Dir(cleanDataRoot)
		if filepath.Base(subvolRoot) == "@puq-docker" {
			prefixes = append(prefixes, subvolRoot)
		} else {
			prefixes = append(prefixes, cleanDataRoot)
		}
	}
	if cleanRunDir := filepath.Clean(strings.TrimSpace(runDir)); cleanRunDir != "" && cleanRunDir != "/" {
		prefixes = append(prefixes, cleanRunDir)
	}
	if len(prefixes) == 0 {
		return
	}
	var targets []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		mnt := filepath.Clean(fields[1])
		for _, pfx := range prefixes {
			if mnt == pfx || strings.HasPrefix(mnt, pfx+"/") {
				targets = append(targets, mnt)
				break
			}
		}
	}
	if len(targets) == 0 {
		return
	}
	for i := 0; i < len(targets); i++ {
		for j := i + 1; j < len(targets); j++ {
			if len(targets[j]) > len(targets[i]) || (len(targets[j]) == len(targets[i]) && targets[j] > targets[i]) {
				targets[i], targets[j] = targets[j], targets[i]
			}
		}
	}
	for _, mnt := range targets {
		unmounted := false
		for attempt := 0; attempt < 4; attempt++ {
			if exec.Command("umount", mnt).Run() == nil {
				unmounted = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !unmounted {
			_ = exec.Command("umount", "-l", mnt).Run()
		}
	}
}

func (m *DaemonManager) failStart(err error) error {
	m.mu.Lock()
	m.state = "error"
	m.phase = ""
	m.startingAt = time.Time{}
	m.lastError = err.Error()
	m.mu.Unlock()
	return err
}

func (m *DaemonManager) isDockerProcessAliveLocked() bool {
	if m.dockerdCmd == nil || m.dockerdCmd.Process == nil {
		return false
	}
	if m.dockerdExitCh != nil {
		select {
		case <-m.dockerdExitCh:
			return false
		default:
		}
	}
	return syscall.Kill(m.dockerdCmd.Process.Pid, 0) == nil
}

func (m *DaemonManager) isDockerProcessAlive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isDockerProcessAliveLocked()
}

func (m *DaemonManager) isDockerAliveLocked() bool {
	if !m.isDockerProcessAliveLocked() {
		return false
	}
	client := NewEngineClient(m.socketPath)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return client.Ping(ctx) == nil
}

func isMountedBtrfs(mountPath string) bool {
	cleaned := filepath.Clean(mountPath)
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] == cleaned && fields[2] == "btrfs" {
			return true
		}
	}
	return false
}

func ensureSubvolumeOrDir(path string) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil
	}
	if btrfsBin, err := exec.LookPath("btrfs"); err == nil {
		cmd := exec.Command(btrfsBin, "subvolume", "create", path)
		if out, runErr := cmd.CombinedOutput(); runErr == nil {
			return nil
		} else if !strings.Contains(strings.ToLower(string(out)), "not a btrfs") {
			// Fall back to MkdirAll if parent is not btrfs in dev/test environments.
			if _, statErr := os.Stat(path); statErr == nil {
				return nil
			}
		}
	}
	return os.MkdirAll(path, 0o755)
}

func waitForUnixSocket(ctx context.Context, sock string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		conn, err := net.DialTimeout("unix", sock, 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", sock)
}

func ensureBoltDBNoCoW(dir, dbFilename string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = exec.Command("chattr", "+C", dir).Run()
	dbPath := filepath.Join(dir, dbFilename)
	marker := filepath.Join(dir, "."+dbFilename+".nocow")
	if _, err := os.Stat(marker); err == nil {
		return
	}
	info, err := os.Stat(dbPath)
	if err != nil {
		_ = os.WriteFile(marker, []byte("1\n"), 0o644)
		return
	}
	src, err := os.Open(dbPath)
	if err != nil {
		return
	}
	tmpPath := dbPath + ".nocow.tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		_ = src.Close()
		return
	}
	_ = exec.Command("chattr", "+C", tmpPath).Run()
	_, copyErr := io.Copy(dst, src)
	_ = src.Close()
	if copyErr == nil {
		copyErr = dst.Sync()
	}
	_ = dst.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, dbPath); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	_ = os.WriteFile(marker, []byte("1\n"), 0o644)
}

func (m *DaemonManager) waitForDockerReady(ctx context.Context) error {
	m.mu.Lock()
	sock := m.socketPath
	exitCh := m.dockerdExitCh
	m.mu.Unlock()

	client := NewEngineClient(sock)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if exitCh != nil {
			select {
			case waitErr := <-exitCh:
				return fmt.Errorf("%w: %v", errDockerdExitedEarly, waitErr)
			default:
			}
		}
		if phase := inferDockerStartupPhase(); phase != "" {
			m.setPhase(phase)
		}
		pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		err := client.Ping(pCtx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func readDockerdLogTail(maxBytes int64) string {
	f, err := os.Open("/var/log/puqnas/dockerd.log")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	if st.Size() > maxBytes {
		_, _ = f.Seek(st.Size()-maxBytes, io.SeekStart)
	}
	buf := make([]byte, maxBytes)
	n, _ := io.ReadFull(f, buf)
	return string(buf[:n])
}

func inferDockerStartupPhase() string {
	tail := readDockerdLogTail(4096)
	if tail == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(tail), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		ln := lines[i]
		switch {
		case strings.Contains(ln, "Loading containers: start"):
			return "Loading containers..."
		case strings.Contains(ln, "Unable to complete atomic operation") ||
			strings.Contains(ln, "deleting object [endpoint") ||
			strings.Contains(ln, "Failed to delete conntrack state"):
			return "Cleaning up stale network endpoints from unclean shutdown..."
		case strings.Contains(ln, "stale sandbox"):
			return "Cleaning up stale sandboxes..."
		case strings.Contains(ln, "Default bridge"):
			return "Finalizing network bridges..."
		case strings.Contains(ln, "network controller"):
			return "Initializing network controller..."
		case strings.Contains(ln, "overlay2"):
			return "Mounting overlay2 storage..."
		case strings.Contains(ln, "Starting up"):
			return "Starting dockerd..."
		}
	}
	return ""
}

func isNetworkControllerBridgeConflict() bool {
	tail := readDockerdLogTail(8192)
	return strings.Contains(tail, "Error initializing network controller") &&
		strings.Contains(tail, "networks have same bridge name")
}

func terminateCmd(_ context.Context, cmd *exec.Cmd, grace time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if grace <= 0 {
		grace = 15 * time.Second
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			return
		}
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// NewUnixClient creates an HTTP client targeting a Unix domain socket.
func NewUnixClient(socketPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socketPath)
			},
		},
	}
}
