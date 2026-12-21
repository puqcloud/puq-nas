// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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

// EngineStatus describes the live state of Stage 2 containerd + dockerd.
type EngineStatus struct {
	State        string `json:"state"` // "awaiting_storage" | "starting" | "running" | "stopped" | "error"
	VolumeID     string `json:"volume_id,omitempty"`
	VolumeName   string `json:"volume_name,omitempty"`
	DataRoot     string `json:"data_root,omitempty"`
	SocketPath   string `json:"socket_path"`
	DockerPID    int    `json:"docker_pid,omitempty"`
	ContainerdPID int   `json:"containerd_pid,omitempty"`
	Version      string `json:"version,omitempty"`
	StorageDriver string `json:"storage_driver,omitempty"`
	LastError    string `json:"last_error,omitempty"`
}

// DaemonManager supervises Stage 2 containerd and dockerd on a mounted Btrfs volume.
type DaemonManager struct {
	mu            sync.Mutex
	runDir        string
	socketPath    string
	containerdSock string
	cdiDir        string

	volumeID      string
	volumeName    string
	dataRoot      string
	state         string
	lastError     string
	containerdCmd *exec.Cmd
	dockerdCmd    *exec.Cmd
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

// Status returns a snapshot of the engine state.
func (m *DaemonManager) Status(ctx context.Context) EngineStatus {
	m.mu.Lock()
	st := EngineStatus{
		State:      m.state,
		VolumeID:   m.volumeID,
		VolumeName: m.volumeName,
		DataRoot:   m.dataRoot,
		SocketPath: m.socketPath,
		LastError:  m.lastError,
	}
	if m.dockerdCmd != nil && m.dockerdCmd.Process != nil {
		st.DockerPID = m.dockerdCmd.Process.Pid
	}
	if m.containerdCmd != nil && m.containerdCmd.Process != nil {
		st.ContainerdPID = m.containerdCmd.Process.Pid
	}
	sock := m.socketPath
	m.mu.Unlock()

	if st.State == "running" {
		client := NewEngineClient(sock)
		if info, err := client.Version(ctx); err == nil {
			st.Version = info.Version
		}
		if sysInfo, err := client.Info(ctx); err == nil {
			st.StorageDriver = sysInfo.Driver
		}
	}
	return st
}

// EnsureRunning starts containerd and dockerd on mountPath/@puq-docker if not already running there.
func (m *DaemonManager) EnsureRunning(ctx context.Context, volumeID, volumeName, mountPath string) error {
	mountPath = strings.TrimSpace(mountPath)
	if mountPath == "" {
		m.mu.Lock()
		m.state = "awaiting_storage"
		m.lastError = "no mounted storage volume selected for Docker engine"
		m.mu.Unlock()
		return errors.New("no mounted storage volume selected for Docker engine")
	}
	if !isMountedBtrfs(mountPath) {
		m.mu.Lock()
		m.state = "awaiting_storage"
		m.lastError = fmt.Sprintf("volume path %s is not mounted yet", mountPath)
		m.mu.Unlock()
		return fmt.Errorf("volume path %s is not mounted as btrfs yet", mountPath)
	}

	subvolRoot := filepath.Join(mountPath, "@puq-docker")
	dataRoot := filepath.Join(subvolRoot, "data-root")
	containerdRoot := filepath.Join(subvolRoot, "containerd-root")

	m.mu.Lock()
	if m.state == "running" && m.dataRoot == dataRoot && m.isDockerAliveLocked() {
		m.volumeID = volumeID
		m.volumeName = volumeName
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	if m.Status(ctx).State == "running" {
		_ = m.Stop(ctx)
	}

	m.mu.Lock()
	m.state = "starting"
	m.volumeID = volumeID
	m.volumeName = volumeName
	m.dataRoot = dataRoot
	m.lastError = ""
	m.mu.Unlock()

	if err := ensureSubvolumeOrDir(subvolRoot); err != nil {
		return m.failStart(fmt.Errorf("prepare @puq-docker subvolume: %w", err))
	}
	for _, dir := range []string{dataRoot, containerdRoot, m.runDir, filepath.Join(m.runDir, "exec"), filepath.Join(m.runDir, "containerd-state"), m.cdiDir} {
		perm := os.FileMode(0o755)
		if dir == m.runDir {
			perm = 0o700
		}
		if err := os.MkdirAll(dir, perm); err != nil {
			return m.failStart(fmt.Errorf("create directory %s: %w", dir, err))
		}
	}
	_ = os.Chmod(m.runDir, 0o700)

	// Enable IPv4 forwarding required for bridge networking.
	_ = os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0o644)

	containerdCfgPath := filepath.Join(m.runDir, "containerd.toml")
	containerdCfg := fmt.Sprintf(`version = 2
root = %q
state = %q

[grpc]
  address = %q

[plugins."io.containerd.grpc.v1.cri"]
  enable_cdi = true
  cdi_spec_dirs = [%q]
`, containerdRoot, filepath.Join(m.runDir, "containerd-state"), m.containerdSock, m.cdiDir)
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

	if err := waitForUnixSocket(ctx, m.containerdSock, 15*time.Second); err != nil {
		_ = m.Stop(context.Background())
		return m.failStart(fmt.Errorf("wait for containerd socket: %w", err))
	}

	ddLog, err := os.OpenFile("/var/log/puqnas/dockerd.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		ddLog = nil
	}
	ddCmd := exec.Command(dockerdBin, "--config-file", daemonCfgPath)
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

	m.mu.Lock()
	m.dockerdCmd = ddCmd
	m.mu.Unlock()
	go func() { _ = ddCmd.Wait() }()

	if err := waitForDockerPing(ctx, m.socketPath, 25*time.Second); err != nil {
		_ = m.Stop(context.Background())
		return m.failStart(fmt.Errorf("wait for dockerd ping: %w", err))
	}

	// Convenience root-only symlink (directory /run/puqnas/docker remains 0700).
	_ = os.Remove("/run/docker.sock")
	_ = os.Symlink(m.socketPath, "/run/docker.sock")

	m.mu.Lock()
	m.state = "running"
	m.lastError = ""
	m.mu.Unlock()
	return nil
}

// Stop gracefully shuts down dockerd and containerd.
func (m *DaemonManager) Stop(ctx context.Context) error {
	m.mu.Lock()
	dd := m.dockerdCmd
	cd := m.containerdCmd
	m.dockerdCmd = nil
	m.containerdCmd = nil
	m.state = "stopped"
	m.mu.Unlock()

	terminateCmd(ctx, dd, 10*time.Second)
	terminateCmd(ctx, cd, 5*time.Second)
	_ = os.Remove("/run/docker.sock")
	return nil
}

func (m *DaemonManager) failStart(err error) error {
	m.mu.Lock()
	m.state = "error"
	m.lastError = err.Error()
	m.mu.Unlock()
	return err
}

func (m *DaemonManager) isDockerAliveLocked() bool {
	if m.dockerdCmd == nil || m.dockerdCmd.Process == nil {
		return false
	}
	if m.dockerdCmd.ProcessState != nil && m.dockerdCmd.ProcessState.Exited() {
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

func waitForDockerPing(ctx context.Context, sock string, timeout time.Duration) error {
	client := NewEngineClient(sock)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := client.Ping(ctx); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return errors.New("dockerd did not respond to _ping before timeout")
}

func terminateCmd(ctx context.Context, cmd *exec.Cmd, grace time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			return
		}
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			return
		case <-time.After(150 * time.Millisecond):
		}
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
