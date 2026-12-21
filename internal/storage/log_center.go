// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	logSettingsVaultFile = "log-settings.json"

	LogCategoryServices = "services"
	LogCategorySystem   = "system"
	LogCategoryAudit    = "audit"
	LogCategoryApps     = "apps"
	LogCategoryDocker   = "docker"
)

// ErrLogStorageUnavailable indicates @puq-logs persistent storage is disabled or its backing volume is offline.
var ErrLogStorageUnavailable = errors.New("System Logs (@puq-logs) is disabled or offline; assign a healthy volume in Control Panel → Storage Locations")

// SyslogConfig configures optional real-time forwarding of logs to a remote Syslog receiver.
type SyslogConfig struct {
	Enabled  bool   `json:"enabled"`
	Protocol string `json:"protocol"` // "udp" | "tcp"
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Format   string `json:"format"`    // "rfc5424" | "bsd"
	MinLevel string `json:"min_level"` // "ERROR" | "WARN" | "INFO" | "DEBUG"
}

// LogCategoryToggles selects which system and runtime log sources are persisted and rotated.
type LogCategoryToggles struct {
	Services bool `json:"services"`
	System   bool `json:"system"`
	Audit    bool `json:"audit"`
	Apps     bool `json:"apps"`
	Docker   bool `json:"docker"`
}

// LogSettings persists centralized log retention, rotation limits, and Syslog forwarding in vault.luks.
type LogSettings struct {
	MaxTotalMB       int                `json:"max_total_mb"`
	MaxFileSizeMB    int                `json:"max_file_size_mb"`
	MaxRetentionDays int                `json:"max_retention_days"`
	CompressRotated  bool               `json:"compress_rotated"`
	MinLevel         string             `json:"min_level"` // "ERROR" | "WARN" | "INFO" | "DEBUG"
	Categories       LogCategoryToggles `json:"categories"`
	Syslog           SyslogConfig       `json:"syslog"`
}

// LogFileInfo describes one active or archived log file on disk.
type LogFileInfo struct {
	Name       string `json:"name"`
	Category   string `json:"category"`
	Source     string `json:"source"`
	RelPath    string `json:"rel_path"`
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
	Compressed bool   `json:"compressed"`
}

// LogCategoryStats summarizes disk footprint and file counts per log category.
type LogCategoryStats struct {
	Category  string `json:"category"`
	Label     string `json:"label"`
	FileCount int    `json:"file_count"`
	SizeBytes uint64 `json:"size_bytes"`
}

// LogOverview summarizes centralized log storage assignment, footprint, limits, and files.
type LogOverview struct {
	Configured       bool               `json:"configured"`
	StorageStatus    string             `json:"storage_status"`
	StorageWarning   string             `json:"storage_warning,omitempty"`
	VolumeID         string             `json:"volume_id,omitempty"`
	VolumeName       string             `json:"volume_name,omitempty"`
	StoragePath      string             `json:"storage_path"`
	FallbackActive   bool               `json:"fallback_active"`
	UsedBytes        uint64             `json:"used_bytes"`
	MaxTotalBytes    uint64             `json:"max_total_bytes"`
	FileCount        int                `json:"file_count"`
	RotatedCount     int                `json:"rotated_count"`
	Categories       []LogCategoryStats `json:"categories"`
	Files            []LogFileInfo      `json:"files"`
	Settings         LogSettings        `json:"settings"`
	LastSyncAt       string             `json:"last_sync_at,omitempty"`
}

// LogCenterEntry represents one normalized, redacted log line displayed in Log Center.
type LogCenterEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Category  string `json:"category"`
	Source    string `json:"source"`
	Message   string `json:"message"`
	File      string `json:"file"`
}

// LogQueryRequest controls filtering when querying centralized logs.
type LogQueryRequest struct {
	Category        string
	Source          string
	Level           string
	Query           string
	IncludeArchived bool
	Limit           int
}

// LogQueryResponse holds matched log entries and total match count.
type LogQueryResponse struct {
	Entries []LogCenterEntry `json:"entries"`
	Total   int              `json:"total"`
	Sources []string         `json:"sources"`
}

// LogRotateResult reports files rotated, compressed, or deleted during a rotation/pruning pass.
type LogRotateResult struct {
	RotatedCount int    `json:"rotated_count"`
	PrunedCount  int    `json:"pruned_count"`
	FreedBytes   uint64 `json:"freed_bytes"`
	UsedBytes    uint64 `json:"used_bytes"`
}

func defaultLogSettings() LogSettings {
	return LogSettings{
		MaxTotalMB:       1024,
		MaxFileSizeMB:    20,
		MaxRetentionDays: 30,
		CompressRotated:  true,
		MinLevel:         "INFO",
		Categories: LogCategoryToggles{
			Services: true,
			System:   true,
			Audit:    true,
			Apps:     true,
			Docker:   true,
		},
		Syslog: SyslogConfig{
			Enabled:  false,
			Protocol: "udp",
			Host:     "",
			Port:     514,
			Format:   "rfc5424",
			MinLevel: "WARN",
		},
	}
}

func normalizeLogSettings(in LogSettings) (LogSettings, error) {
	if in.MaxTotalMB == 0 {
		in.MaxTotalMB = 1024
	}
	if in.MaxTotalMB < 32 || in.MaxTotalMB > 1024*1024 {
		return LogSettings{}, errors.New("max total log size must be between 32 MB and 1048576 MB")
	}
	if in.MaxFileSizeMB == 0 {
		in.MaxFileSizeMB = 20
	}
	if in.MaxFileSizeMB < 1 || in.MaxFileSizeMB > in.MaxTotalMB {
		return LogSettings{}, errors.New("max file size must be between 1 MB and max total log size")
	}
	if in.MaxRetentionDays < 0 || in.MaxRetentionDays > 3650 {
		return LogSettings{}, errors.New("retention days must be between 0 and 3650")
	}
	in.MinLevel = normalizeLogLevel(in.MinLevel, "INFO")
	if in.Syslog.Protocol == "" {
		in.Syslog.Protocol = "udp"
	}
	in.Syslog.Protocol = strings.ToLower(strings.TrimSpace(in.Syslog.Protocol))
	if in.Syslog.Protocol != "udp" && in.Syslog.Protocol != "tcp" {
		return LogSettings{}, errors.New("syslog protocol must be udp or tcp")
	}
	if in.Syslog.Port == 0 {
		in.Syslog.Port = 514
	}
	if in.Syslog.Port < 1 || in.Syslog.Port > 65535 {
		return LogSettings{}, errors.New("syslog port must be between 1 and 65535")
	}
	in.Syslog.Host = strings.TrimSpace(in.Syslog.Host)
	if in.Syslog.Enabled && in.Syslog.Host == "" {
		return LogSettings{}, errors.New("syslog server host is required when Syslog forwarding is enabled")
	}
	in.Syslog.Format = strings.ToLower(strings.TrimSpace(in.Syslog.Format))
	if in.Syslog.Format == "" {
		in.Syslog.Format = "rfc5424"
	}
	if in.Syslog.Format != "rfc5424" && in.Syslog.Format != "bsd" {
		return LogSettings{}, errors.New("syslog format must be rfc5424 or bsd")
	}
	in.Syslog.MinLevel = normalizeLogLevel(in.Syslog.MinLevel, "WARN")
	return in, nil
}

func normalizeLogLevel(raw, fallback string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "ERROR", "ERR", "CRIT", "CRITICAL":
		return "ERROR"
	case "WARN", "WARNING":
		return "WARN"
	case "INFO":
		return "INFO"
	case "DEBUG":
		return "DEBUG"
	default:
		return fallback
	}
}

func logLevelRank(level string) int {
	switch normalizeLogLevel(level, "INFO") {
	case "ERROR":
		return 4
	case "WARN":
		return 3
	case "INFO":
		return 2
	case "DEBUG":
		return 1
	default:
		return 2
	}
}

// GetLogSettings returns persisted log retention/rotation/syslog settings from vault.luks.
func (m *Manager) GetLogSettings() LogSettings {
	def := defaultLogSettings()
	if m.rt == nil {
		return def
	}
	data, err := m.rt.ReadVaultFile(logSettingsVaultFile)
	if err != nil {
		return def
	}
	var parsed LogSettings
	if err := json.Unmarshal(data, &parsed); err != nil {
		return def
	}
	norm, err := normalizeLogSettings(parsed)
	if err != nil {
		return def
	}
	return norm
}

// SaveLogSettings validates and persists log retention, rotation, and Syslog settings to vault.luks.
func (m *Manager) SaveLogSettings(req LogSettings) (LogSettings, error) {
	norm, err := normalizeLogSettings(req)
	if err != nil {
		return LogSettings{}, err
	}
	if m.rt != nil {
		data, err := json.MarshalIndent(norm, "", "  ")
		if err != nil {
			return LogSettings{}, err
		}
		if err := m.rt.WriteVaultFile(logSettingsVaultFile, data); err != nil {
			return LogSettings{}, err
		}
	}
	m.AppendAuditLog("admin", "log_settings_updated", fmt.Sprintf("max_total=%dMB max_file=%dMB retention=%dd syslog=%v", norm.MaxTotalMB, norm.MaxFileSizeMB, norm.MaxRetentionDays, norm.Syslog.Enabled))
	return norm, nil
}

// resolveLogStorageState resolves @puq-logs subvolume availability ("ready" | "disabled" | "offline") and fallback dir.
func (m *Manager) resolveLogStorageState() (configured bool, status, warning, volID, volName, baseDir string, rawSourceDirs []string) {
	if m.logSourceDirsHook != nil {
		b, srcs := m.logSourceDirsHook()
		return true, "ready", "", "test-vol", "Test Volume", b, srcs
	}
	rawSourceDirs = []string{"/var/log/puqnas", "/var/log/puqnasd.log"}

	if m.rt == nil {
		return false, "disabled", ErrLogStorageUnavailable.Error(), "", "", "/var/log/puqnas", rawSourceDirs
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return false, "offline", fmt.Sprintf("Failed to load storage locations config: %v", err), "", "", "/var/log/puqnas", rawSourceDirs
	}
	vid := strings.TrimSpace(cfg.Roles[RoleSystemLogs])
	if vid == "" {
		return false, "disabled", "System Logs (@puq-logs) is disabled/unassigned. Persistent log storage and rotation are unavailable until assigned in Control Panel → Storage Locations.", "", "", "/var/log/puqnas", rawSourceDirs
	}
	vol, vErr := m.resolveTargetVolume(vid)
	if vErr != nil {
		return false, "offline", fmt.Sprintf("System Logs (@puq-logs) points to a missing or unavailable volume (%s). Repair or reassign in Control Panel → Storage Locations.", vid), vid, "", "/var/log/puqnas", rawSourceDirs
	}
	if !vol.Mounted || strings.TrimSpace(vol.MountPath) == "" {
		return false, "offline", fmt.Sprintf("System Logs (@puq-logs) volume %q is offline/locked. Unlock/repair the storage pool or reassign in Control Panel → Storage Locations.", vol.Name), vol.ID, vol.Name, "/var/log/puqnas", rawSourceDirs
	}
	dir := filepath.Join(filepath.Clean(vol.MountPath), "@puq-logs")
	ensureSystemLogsLayout(dir)
	var warn string
	if vol.State == "degraded" || vol.State == "crashed" || vol.PoolHealthStatus == "degraded" || vol.PoolHealthStatus == "crashed" {
		warn = fmt.Sprintf("System Logs (@puq-logs) volume %q is degraded. Repair the pool or migrate logs to a healthy volume.", vol.Name)
	}
	return true, "ready", warn, vol.ID, vol.Name, dir, rawSourceDirs
}

// resolveLogStorageBase resolves the configured @puq-logs subvolume or falls back to /var/log/puqnas.
func (m *Manager) resolveLogStorageBase() (configured bool, volID, volName, baseDir string, rawSourceDirs []string) {
	configured, _, _, volID, volName, baseDir, rawSourceDirs = m.resolveLogStorageState()
	return configured, volID, volName, baseDir, rawSourceDirs
}

func (m *Manager) startLogCenterLoop(stopCh <-chan struct{}) {
	// Wait briefly after startup before first sync/rotation pass.
	select {
	case <-time.After(10 * time.Second):
	case <-stopCh:
		return
	}
	_, _ = m.RunLogSyncAndRotate()
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			_, _ = m.RunLogSyncAndRotate()
		}
	}
}

// RunLogSyncAndRotate synchronizes OS/service logs into @puq-logs and applies rotation and retention caps.
func (m *Manager) RunLogSyncAndRotate() (LogRotateResult, error) {
	m.SyncSystemLogs()
	return m.RotateAndPruneLogs()
}

// AppendAuditLog writes one redacted audit event line to the audit log.
func (m *Manager) AppendAuditLog(actor, action, detail string) {
	settings := m.GetLogSettings()
	if !settings.Categories.Audit {
		return
	}
	configured, _, _, baseDir, _ := m.resolveLogStorageBase()
	targetDir := baseDir
	if configured {
		targetDir = filepath.Join(baseDir, LogCategoryAudit)
	}
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return
	}
	line := fmt.Sprintf("%s [INFO] actor=%s action=%s %s\n",
		time.Now().UTC().Format(time.RFC3339),
		svc.Redact(actor),
		svc.Redact(action),
		svc.Redact(detail),
	)
	f, err := os.OpenFile(filepath.Join(targetDir, "audit.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

// SyncSystemLogs incrementally copies new log bytes from supervisor service logs and kernel dmesg into @puq-logs.
func (m *Manager) SyncSystemLogs() {
	m.logMu.Lock()
	defer m.logMu.Unlock()

	configured, _, _, baseDir, rawSources := m.resolveLogStorageBase()
	if !configured {
		return
	}
	settings := m.GetLogSettings()

	if settings.Categories.Services || settings.Categories.Docker || settings.Categories.Apps {
		svcDstDir := filepath.Join(baseDir, LogCategoryServices)
		dockerDstDir := filepath.Join(baseDir, LogCategoryDocker)
		appsDstDir := filepath.Join(baseDir, LogCategoryApps)
		_ = os.MkdirAll(svcDstDir, 0o750)
		_ = os.MkdirAll(dockerDstDir, 0o750)
		_ = os.MkdirAll(appsDstDir, 0o750)
		for _, src := range rawSources {
			st, err := os.Stat(src)
			if err != nil {
				continue
			}
			if st.IsDir() {
				entries, rErr := os.ReadDir(src)
				if rErr != nil {
					continue
				}
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
						continue
					}
					if e.Name() == "dockerd.log" || e.Name() == "containerd.log" {
						if settings.Categories.Docker {
							m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(dockerDstDir, e.Name()), LogCategoryDocker, e.Name(), settings)
						}
						continue
					}
					if settings.Categories.Services {
						m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(svcDstDir, e.Name()), LogCategoryServices, e.Name(), settings)
					}
				}
				if settings.Categories.Apps {
					appsSrcDir := filepath.Join(src, "apps")
					if appEntries, aErr := os.ReadDir(appsSrcDir); aErr == nil {
						for _, ae := range appEntries {
							if ae.IsDir() || !strings.HasSuffix(ae.Name(), ".log") {
								continue
							}
							m.syncFileIncrementally(filepath.Join(appsSrcDir, ae.Name()), filepath.Join(appsDstDir, ae.Name()), LogCategoryApps, ae.Name(), settings)
						}
					}
				}
			} else if settings.Categories.Services {
				m.syncFileIncrementally(src, filepath.Join(svcDstDir, filepath.Base(src)), LogCategoryServices, filepath.Base(src), settings)
			}
		}
	}

	if settings.Categories.Docker || settings.Categories.Apps {
		m.syncDockerContainerLogs(baseDir, settings)
	}

	if settings.Categories.System && m.logSourceDirsHook == nil {
		m.syncKernelDmesg(filepath.Join(baseDir, LogCategorySystem, "kernel.log"), settings)
	}
}

func (m *Manager) syncFileIncrementally(srcPath, dstPath, category, source string, settings LogSettings) {
	info, err := os.Stat(srcPath)
	if err != nil || info.Size() == 0 {
		return
	}
	prevOffset := m.logSyncOffsets[srcPath]
	if info.Size() < prevOffset {
		prevOffset = 0 // source rotated
	}
	if info.Size() == prevOffset {
		return
	}
	inF, err := os.Open(srcPath)
	if err != nil {
		return
	}
	defer func() { _ = inF.Close() }()
	if _, err := inF.Seek(prevOffset, io.SeekStart); err != nil {
		return
	}
	newBytes, err := io.ReadAll(io.LimitReader(inF, 8*1024*1024))
	if err != nil || len(newBytes) == 0 {
		return
	}
	m.logSyncOffsets[srcPath] = prevOffset + int64(len(newBytes))

	outF, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return
	}
	_, _ = outF.Write(newBytes)
	_ = outF.Close()

	if settings.Syslog.Enabled {
		for _, line := range strings.Split(string(newBytes), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			lvl := detectEntryLevel(line)
			if logLevelRank(lvl) >= logLevelRank(settings.Syslog.MinLevel) {
				_ = sendSyslogLine(settings.Syslog, category, source, lvl, svc.Redact(line))
			}
		}
	}
}

func (m *Manager) resolveDockerContainersDir() string {
	if m.dockerContainersDirHook != nil {
		return strings.TrimSpace(m.dockerContainersDirHook())
	}
	if m.rt == nil {
		return ""
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		return ""
	}
	vid := strings.TrimSpace(cfg.Roles[RoleDockerEngine])
	if vid == "" {
		return ""
	}
	vol, err := m.resolveTargetVolume(vid)
	if err != nil || !vol.Mounted || strings.TrimSpace(vol.MountPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(vol.MountPath), "@puq-docker", "data-root", "containers")
}

func (m *Manager) syncDockerContainerLogs(baseDir string, settings LogSettings) {
	containersDir := m.resolveDockerContainersDir()
	if containersDir == "" {
		return
	}
	entries, err := os.ReadDir(containersDir)
	if err != nil {
		return
	}
	dockerDstDir := filepath.Join(baseDir, LogCategoryDocker)
	appsDstDir := filepath.Join(baseDir, LogCategoryApps)
	if settings.Categories.Docker {
		_ = os.MkdirAll(dockerDstDir, 0o750)
	}
	if settings.Categories.Apps {
		_ = os.MkdirAll(appsDstDir, 0o750)
	}

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		cid := ent.Name()
		cDir := filepath.Join(containersDir, cid)
		jsonLogPath := filepath.Join(cDir, cid+"-json.log")
		info, sErr := os.Stat(jsonLogPath)
		if sErr != nil || info.Size() == 0 {
			continue
		}
		offsetKey := "docker-json:" + jsonLogPath
		prevOffset := m.logSyncOffsets[offsetKey]
		if info.Size() < prevOffset {
			prevOffset = 0
		}
		if info.Size() == prevOffset {
			continue
		}

		cName, labels := readDockerContainerMeta(filepath.Join(cDir, "config.v2.json"), cid)
		inF, oErr := os.Open(jsonLogPath)
		if oErr != nil {
			continue
		}
		if _, seekErr := inF.Seek(prevOffset, io.SeekStart); seekErr != nil {
			_ = inF.Close()
			continue
		}
		newBytes, rErr := io.ReadAll(io.LimitReader(inF, 8*1024*1024))
		_ = inF.Close()
		if rErr != nil || len(newBytes) == 0 {
			continue
		}
		m.logSyncOffsets[offsetKey] = prevOffset + int64(len(newBytes))

		var dockerBuf strings.Builder
		var appBuf strings.Builder
		isPUQApp := labels["puqnas.scope"] == "app" && labels["puqnas.app_id"] != ""
		appID := sanitizeLogSourceName(labels["puqnas.app_id"])
		svcName := labels["com.docker.compose.service"]
		if svcName == "" {
			svcName = cName
		}

		for _, rawLine := range strings.Split(string(newBytes), "\n") {
			rawLine = strings.TrimSpace(rawLine)
			if rawLine == "" {
				continue
			}
			var jl struct {
				Log    string `json:"log"`
				Stream string `json:"stream"`
				Time   string `json:"time"`
			}
			if json.Unmarshal([]byte(rawLine), &jl) != nil {
				continue
			}
			msg := strings.TrimRight(jl.Log, "\r\n")
			if strings.TrimSpace(msg) == "" {
				continue
			}
			msg = svc.Redact(msg)
			ts := time.Now().UTC().Format(time.RFC3339)
			if parsed, ok := parseFlexibleLogTimestamp(strings.TrimSpace(jl.Time)); ok {
				ts = parsed
			}
			if strings.EqualFold(jl.Stream, "stderr") && detectEntryLevel(msg) == "INFO" {
				msg = "[WARN] " + msg
			}
			line := fmt.Sprintf("%s %s\n", ts, msg)
			dockerBuf.WriteString(line)
			if isPUQApp {
				appBuf.WriteString(fmt.Sprintf("%s [container:%s] %s\n", ts, svcName, msg))
			}
			if settings.Syslog.Enabled {
				lvl := detectEntryLevel(msg)
				if logLevelRank(lvl) >= logLevelRank(settings.Syslog.MinLevel) {
					_ = sendSyslogLine(settings.Syslog, LogCategoryDocker, cName, lvl, msg)
				}
			}
		}

		if settings.Categories.Docker && dockerBuf.Len() > 0 {
			dst := filepath.Join(dockerDstDir, cName+".log")
			if outF, fErr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640); fErr == nil {
				_, _ = outF.WriteString(dockerBuf.String())
				_ = outF.Close()
			}
		}
		if settings.Categories.Apps && isPUQApp && appID != "" && appBuf.Len() > 0 {
			dst := filepath.Join(appsDstDir, appID+".log")
			if outF, fErr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640); fErr == nil {
				_, _ = outF.WriteString(appBuf.String())
				_ = outF.Close()
			}
		}
	}
}

func readDockerContainerMeta(cfgPath, fallbackID string) (string, map[string]string) {
	shortID := fallbackID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return "container-" + shortID, nil
	}
	var parsed struct {
		Name   string `json:"Name"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return "container-" + shortID, nil
	}
	name := sanitizeLogSourceName(strings.TrimPrefix(parsed.Name, "/"))
	if name == "" {
		name = "container-" + shortID
	}
	return name, parsed.Config.Labels
}

func sanitizeLogSourceName(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "._")
}

func (m *Manager) syncKernelDmesg(dstPath string, settings LogSettings) {
	out, err := exec.Command("dmesg", "--time-format=iso").Output()
	if err != nil {
		out, err = exec.Command("dmesg", "-T").Output()
		if err != nil {
			out, err = exec.Command("dmesg").Output()
		}
	}
	if err != nil || len(out) == 0 {
		return
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) == 0 {
		return
	}
	startIdx := 0
	if m.logLastKernelLine != "" {
		for i := len(lines) - 1; i >= 0; i-- {
			if lines[i] == m.logLastKernelLine {
				startIdx = i + 1
				break
			}
		}
	} else if len(lines) > 200 {
		startIdx = len(lines) - 200
	}
	if startIdx >= len(lines) {
		return
	}
	_ = os.MkdirAll(filepath.Dir(dstPath), 0o750)
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	for _, line := range lines[startIdx:] {
		clean := svc.Redact(strings.TrimSpace(line))
		if clean == "" {
			continue
		}
		_, _ = f.WriteString(clean + "\n")
		m.logLastKernelLine = line
		if settings.Syslog.Enabled {
			lvl := detectEntryLevel(clean)
			if logLevelRank(lvl) >= logLevelRank(settings.Syslog.MinLevel) {
				_ = sendSyslogLine(settings.Syslog, LogCategorySystem, "kernel", lvl, clean)
			}
		}
	}
}

type discoveredLogFile struct {
	info     LogFileInfo
	absPath  string
	modTime  time.Time
	isActive bool
}

func (m *Manager) discoverLogFiles(baseDir string, configured bool) []discoveredLogFile {
	var files []discoveredLogFile
	_ = filepath.WalkDir(baseDir, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		isCompressed := strings.HasSuffix(name, ".gz")
		isLog := strings.HasSuffix(name, ".log") || strings.Contains(name, ".log.")
		if !isLog && !isCompressed {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(baseDir, p)
		relSlash := filepath.ToSlash(rel)
		cat := inferCategoryFromRel(relSlash, configured)
		source := inferSourceFromFilename(name)
		isActive := strings.HasSuffix(name, ".log") && !strings.Contains(name, ".log.")
		files = append(files, discoveredLogFile{
			info: LogFileInfo{
				Name:       name,
				Category:   cat,
				Source:     source,
				RelPath:    relSlash,
				SizeBytes:  fi.Size(),
				ModifiedAt: fi.ModTime().UTC().Format(time.RFC3339),
				Compressed: isCompressed,
			},
			absPath:  p,
			modTime:  fi.ModTime(),
			isActive: isActive,
		})
		return nil
	})
	return files
}

func inferCategoryFromRel(relSlash string, configured bool) string {
	parts := strings.Split(strings.TrimLeft(relSlash, "/"), "/")
	if len(parts) > 1 {
		switch parts[0] {
		case LogCategoryServices, LogCategorySystem, LogCategoryAudit, LogCategoryApps, LogCategoryDocker:
			return parts[0]
		}
	}
	if !configured {
		return LogCategoryServices
	}
	return LogCategorySystem
}

func inferSourceFromFilename(name string) string {
	base := name
	base = strings.TrimSuffix(base, ".gz")
	if idx := strings.Index(base, ".log."); idx > 0 {
		base = base[:idx]
	} else {
		base = strings.TrimSuffix(base, ".log")
	}
	return base
}

// RotateAndPruneLogs rotates oversized active logs, prunes expired archives, and enforces MaxTotalMB.
func (m *Manager) RotateAndPruneLogs() (LogRotateResult, error) {
	m.logMu.Lock()
	defer m.logMu.Unlock()

	configured, status, _, _, _, baseDir, _ := m.resolveLogStorageState()
	if !configured || status != "ready" {
		return LogRotateResult{}, ErrLogStorageUnavailable
	}
	settings := m.GetLogSettings()
	maxFileBytes := int64(settings.MaxFileSizeMB) * 1024 * 1024
	maxTotalBytes := uint64(settings.MaxTotalMB) * 1024 * 1024

	var res LogRotateResult
	allFiles := m.discoverLogFiles(baseDir, configured)

	// 1. Rotate active logs exceeding MaxFileSizeMB.
	for _, lf := range allFiles {
		if !lf.isActive || lf.info.SizeBytes <= maxFileBytes {
			continue
		}
		if err := rotateSingleLogFile(lf.absPath, settings.CompressRotated); err == nil {
			res.RotatedCount++
		}
	}

	// 2. Prune rotated archives older than MaxRetentionDays.
	allFiles = m.discoverLogFiles(baseDir, configured)
	if settings.MaxRetentionDays > 0 {
		cutoff := time.Now().Add(-time.Duration(settings.MaxRetentionDays) * 24 * time.Hour)
		for _, lf := range allFiles {
			if lf.isActive {
				continue
			}
			if lf.modTime.Before(cutoff) {
				if err := os.Remove(lf.absPath); err == nil {
					res.PrunedCount++
					res.FreedBytes += uint64(max(int64(0), lf.info.SizeBytes))
				}
			}
		}
	}

	// 3. Enforce hard MaxTotalMB limit (oldest rotated files first, then trim active logs).
	allFiles = m.discoverLogFiles(baseDir, configured)
	var totalBytes uint64
	var rotated []discoveredLogFile
	var actives []discoveredLogFile
	for _, lf := range allFiles {
		totalBytes += uint64(max(int64(0), lf.info.SizeBytes))
		if lf.isActive {
			actives = append(actives, lf)
		} else {
			rotated = append(rotated, lf)
		}
	}
	sort.Slice(rotated, func(i, j int) bool {
		return rotated[i].modTime.Before(rotated[j].modTime)
	})
	for totalBytes > maxTotalBytes && len(rotated) > 0 {
		oldest := rotated[0]
		rotated = rotated[1:]
		sz := uint64(max(int64(0), oldest.info.SizeBytes))
		if err := os.Remove(oldest.absPath); err == nil {
			res.PrunedCount++
			res.FreedBytes += sz
			if totalBytes >= sz {
				totalBytes -= sz
			} else {
				totalBytes = 0
			}
		}
	}

	if totalBytes > maxTotalBytes && len(actives) > 0 {
		sort.Slice(actives, func(i, j int) bool {
			return actives[i].info.SizeBytes > actives[j].info.SizeBytes
		})
		for _, act := range actives {
			if totalBytes <= maxTotalBytes {
				break
			}
			sz := uint64(max(int64(0), act.info.SizeBytes))
			if sz == 0 {
				continue
			}
			keep := sz / 2
			if trimLogTail(act.absPath, int64(keep)) == nil {
				saved := sz - keep
				res.FreedBytes += saved
				if totalBytes >= saved {
					totalBytes -= saved
				} else {
					totalBytes = 0
				}
			}
		}
	}

	res.UsedBytes = totalBytes
	return res, nil
}

func rotateSingleLogFile(path string, compress bool) error {
	stamp := time.Now().UTC().Format("20060102-150405.000")
	rotatedPath := fmt.Sprintf("%s.%s", path, stamp)
	inF, err := os.OpenFile(path, os.O_RDWR, 0o640)
	if err != nil {
		return err
	}
	defer func() { _ = inF.Close() }()

	if compress {
		gzPath := rotatedPath + ".gz"
		outF, err := os.OpenFile(gzPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
		if err != nil {
			return err
		}
		gzw := gzip.NewWriter(outF)
		_, copyErr := io.Copy(gzw, inF)
		closeErr := gzw.Close()
		fileCloseErr := outF.Close()
		if copyErr != nil || closeErr != nil || fileCloseErr != nil {
			_ = os.Remove(gzPath)
			return errors.New("compress rotated log failed")
		}
	} else {
		outF, err := os.OpenFile(rotatedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(outF, inF)
		closeErr := outF.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(rotatedPath)
			return errors.New("write rotated log failed")
		}
	}

	_ = inF.Truncate(0)
	_, _ = inF.Seek(0, io.SeekStart)
	return nil
}

func trimLogTail(path string, keepBytes int64) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if int64(len(data)) <= keepBytes {
		return nil
	}
	slice := data[int64(len(data))-keepBytes:]
	if idx := bytes.IndexByte(slice, '\n'); idx >= 0 && idx+1 < len(slice) {
		slice = slice[idx+1:]
	}
	return os.WriteFile(path, slice, 0o640)
}

// GetLogOverview returns centralized log storage health, quota usage, categories, and file list.
func (m *Manager) GetLogOverview() LogOverview {
	m.SyncSystemLogs()
	configured, storageStatus, storageWarning, volID, volName, baseDir, _ := m.resolveLogStorageState()
	settings := m.GetLogSettings()
	discovered := m.discoverLogFiles(baseDir, configured)

	catMap := map[string]*LogCategoryStats{
		LogCategoryServices: {Category: LogCategoryServices, Label: "PUQ-NAS Services"},
		LogCategorySystem:   {Category: LogCategorySystem, Label: "System & Kernel"},
		LogCategoryAudit:    {Category: LogCategoryAudit, Label: "Audit & Security"},
		LogCategoryApps:     {Category: LogCategoryApps, Label: "Applications"},
		LogCategoryDocker:   {Category: LogCategoryDocker, Label: "Docker Containers"},
	}

	var used uint64
	var rotatedCount int
	files := make([]LogFileInfo, 0, len(discovered))
	for _, d := range discovered {
		files = append(files, d.info)
		used += uint64(max(int64(0), d.info.SizeBytes))
		if !d.isActive {
			rotatedCount++
		}
		if cs, ok := catMap[d.info.Category]; ok {
			cs.FileCount++
			cs.SizeBytes += uint64(max(int64(0), d.info.SizeBytes))
		}
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].ModifiedAt > files[j].ModifiedAt
	})

	cats := make([]LogCategoryStats, 0, len(catMap))
	for _, key := range []string{LogCategoryServices, LogCategorySystem, LogCategoryAudit, LogCategoryApps, LogCategoryDocker} {
		cats = append(cats, *catMap[key])
	}

	return LogOverview{
		Configured:     configured,
		StorageStatus:  storageStatus,
		StorageWarning: storageWarning,
		VolumeID:       volID,
		VolumeName:     volName,
		StoragePath:    baseDir,
		FallbackActive: !configured,
		UsedBytes:      used,
		MaxTotalBytes:  uint64(settings.MaxTotalMB) * 1024 * 1024,
		FileCount:      len(files),
		RotatedCount:   rotatedCount,
		Categories:     cats,
		Files:          files,
		Settings:       settings,
	}
}

// QueryLogs filters log lines across active (and optionally archived .gz) files and returns newest first.
func (m *Manager) QueryLogs(req LogQueryRequest) (LogQueryResponse, error) {
	m.SyncSystemLogs()
	configured, _, _, baseDir, _ := m.resolveLogStorageBase()
	discovered := m.discoverLogFiles(baseDir, configured)

	limit := req.Limit
	if limit <= 0 || limit > 2000 {
		limit = 300
	}
	minLevel := strings.ToUpper(strings.TrimSpace(req.Level))
	if minLevel == "ALL" {
		minLevel = ""
	}
	qLower := strings.ToLower(strings.TrimSpace(req.Query))
	catFilter := strings.TrimSpace(req.Category)
	if catFilter == "all" {
		catFilter = ""
	}
	srcFilter := strings.TrimSpace(req.Source)

	sourceSet := make(map[string]struct{})
	var matched []LogCenterEntry

	sort.Slice(discovered, func(i, j int) bool {
		return discovered[i].modTime.After(discovered[j].modTime)
	})

	for _, df := range discovered {
		sourceSet[df.info.Source] = struct{}{}
		if df.info.Compressed && !req.IncludeArchived {
			continue
		}
		if catFilter != "" && df.info.Category != catFilter {
			continue
		}
		if srcFilter != "" && df.info.Source != srcFilter {
			continue
		}
		entries, err := parseLogFileLines(df.absPath, df.info.RelPath, df.info.Category, df.info.Source, df.info.Compressed)
		if err != nil {
			continue
		}
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			if minLevel != "" && logLevelRank(e.Level) < logLevelRank(minLevel) {
				continue
			}
			if qLower != "" {
				hay := strings.ToLower(e.Message + " " + e.Source + " " + e.Category)
				if !strings.Contains(hay, qLower) {
					continue
				}
			}
			matched = append(matched, e)
		}
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return matched[i].Timestamp > matched[j].Timestamp
	})

	total := len(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}

	sources := make([]string, 0, len(sourceSet))
	for s := range sourceSet {
		sources = append(sources, s)
	}
	sort.Strings(sources)

	return LogQueryResponse{
		Entries: matched,
		Total:   total,
		Sources: sources,
	}, nil
}

func parseLogFileLines(absPath, relPath, category, source string, compressed bool) ([]LogCenterEntry, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var r io.Reader = f
	if compressed {
		gzr, gErr := gzip.NewReader(f)
		if gErr != nil {
			return nil, gErr
		}
		defer func() { _ = gzr.Close() }()
		r = gzr
	} else {
		// Cap single active file read tail to last 2 MiB for crisp UI responsiveness.
		if st, sErr := f.Stat(); sErr == nil && st.Size() > 2*1024*1024 {
			_, _ = f.Seek(st.Size()-2*1024*1024, io.SeekStart)
			br := bufio.NewReader(f)
			_, _ = br.ReadString('\n') // discard partial first line
			r = br
		}
	}

	var out []LogCenterEntry
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		out = append(out, parseNormalizedLogLine(line, relPath, category, source))
	}
	return out, nil
}

func parseNormalizedLogLine(raw, fileRel, category, source string) LogCenterEntry {
	var jl struct {
		Timestamp string `json:"timestamp"`
		Level     string `json:"level"`
		Message   string `json:"message"`
	}
	if strings.HasPrefix(raw, "{") && json.Unmarshal([]byte(raw), &jl) == nil && jl.Message != "" {
		ts := jl.Timestamp
		if ts == "" {
			ts = time.Now().UTC().Format(time.RFC3339)
		}
		return LogCenterEntry{
			Timestamp: ts,
			Level:     normalizeLogLevel(jl.Level, "INFO"),
			Category:  category,
			Source:    source,
			Message:   svc.Redact(jl.Message),
			File:      fileRel,
		}
	}

	ts := ""
	msg := raw
	parts := strings.SplitN(raw, " ", 2)
	if len(parts) == 2 {
		tok := strings.TrimSpace(parts[0])
		if parsed, ok := parseFlexibleLogTimestamp(tok); ok {
			ts = parsed
			msg = strings.TrimSpace(parts[1])
		}
	}
	if ts == "" {
		if parsed, stripped, ok := parseStdlibOrBootLogTimestamp(raw); ok {
			ts = parsed
			msg = stripped
		}
	}
	lvl := detectEntryLevel(msg)
	return LogCenterEntry{
		Timestamp: ts,
		Level:     lvl,
		Category:  category,
		Source:    source,
		Message:   svc.Redact(msg),
		File:      fileRel,
	}
}

func parseFlexibleLogTimestamp(tok string) (string, bool) {
	if t, err := time.Parse(time.RFC3339Nano, tok); err == nil {
		return t.UTC().Format(time.RFC3339), true
	}
	// GNU dmesg --time-format=iso emits comma microseconds and offset like 2026-12-15T07:08:02,123456+00:00
	norm := strings.Replace(tok, ",", ".", 1)
	if t, err := time.Parse(time.RFC3339Nano, norm); err == nil {
		return t.UTC().Format(time.RFC3339), true
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999-0700", "2006-01-02T15:04:05-0700"} {
		if t, err := time.Parse(layout, norm); err == nil {
			return t.UTC().Format(time.RFC3339), true
		}
	}
	return "", false
}

func parseStdlibOrBootLogTimestamp(raw string) (string, string, bool) {
	// Go standard library logger: "2026/12/15 07:08:02 message"
	if len(raw) > 20 && raw[4] == '/' && raw[7] == '/' && raw[10] == ' ' {
		if t, err := time.ParseInLocation("2006/01/02 15:04:05", raw[:19], time.UTC); err == nil {
			return t.UTC().Format(time.RFC3339), strings.TrimSpace(raw[19:]), true
		}
	}
	// Raw dmesg boot-offset prefix: "[  103.638045] EXT4-fs ..."
	if strings.HasPrefix(raw, "[") {
		if end := strings.IndexByte(raw, ']'); end > 1 {
			inner := strings.TrimSpace(raw[1:end])
			if secs, err := strconv.ParseFloat(inner, 64); err == nil && secs >= 0 {
				if bootTime, ok := systemBootTimeUTC(); ok {
					ts := bootTime.Add(time.Duration(secs * float64(time.Second))).UTC().Format(time.RFC3339)
					return ts, strings.TrimSpace(raw[end+1:]), true
				}
			}
		}
	}
	return "", raw, false
}

func systemBootTimeUTC() (time.Time, bool) {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return time.Time{}, false
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return time.Time{}, false
	}
	upSec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || upSec < 0 {
		return time.Time{}, false
	}
	return time.Now().UTC().Add(-time.Duration(upSec * float64(time.Second))), true
}

func detectEntryLevel(msg string) string {
	upper := strings.ToUpper(msg)
	switch {
	case strings.Contains(upper, "[ERROR]") || strings.Contains(upper, "ERROR") || strings.Contains(upper, "FATAL") || strings.Contains(upper, "PANIC") || strings.Contains(upper, "FAILED"):
		return "ERROR"
	case strings.Contains(upper, "[WARN]") || strings.Contains(upper, "WARN") || strings.Contains(upper, "DEGRADED"):
		return "WARN"
	case strings.Contains(upper, "[DEBUG]") || strings.Contains(upper, "DEBUG"):
		return "DEBUG"
	default:
		return "INFO"
	}
}

// ClearLogs removes rotated archives and truncates active logs in the selected category (or all).
func (m *Manager) ClearLogs(category string) (int, error) {
	m.logMu.Lock()
	defer m.logMu.Unlock()

	configured, _, _, baseDir, _ := m.resolveLogStorageBase()
	discovered := m.discoverLogFiles(baseDir, configured)
	catFilter := strings.TrimSpace(category)
	if catFilter == "all" {
		catFilter = ""
	}
	cleared := 0
	for _, df := range discovered {
		if catFilter != "" && df.info.Category != catFilter {
			continue
		}
		if df.isActive {
			if os.Truncate(df.absPath, 0) == nil {
				cleared++
			}
		} else {
			if os.Remove(df.absPath) == nil {
				cleared++
			}
		}
	}
	return cleared, nil
}

// ExportLogsTarGz streams a compressed .tar.gz archive of all logs (or one category) to w.
func (m *Manager) ExportLogsTarGz(w io.Writer, category string) error {
	m.SyncSystemLogs()
	configured, _, _, baseDir, _ := m.resolveLogStorageBase()
	discovered := m.discoverLogFiles(baseDir, configured)
	catFilter := strings.TrimSpace(category)
	if catFilter == "all" {
		catFilter = ""
	}

	gzw := gzip.NewWriter(w)
	defer func() { _ = gzw.Close() }()
	tw := tar.NewWriter(gzw)
	defer func() { _ = tw.Close() }()

	buf := make([]byte, 128*1024)
	for _, df := range discovered {
		if catFilter != "" && df.info.Category != catFilter {
			continue
		}
		f, err := os.Open(df.absPath)
		if err != nil {
			continue
		}
		fi, err := f.Stat()
		if err != nil {
			_ = f.Close()
			continue
		}
		hdr, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			_ = f.Close()
			continue
		}
		hdr.Name = df.info.RelPath
		if err := tw.WriteHeader(hdr); err == nil {
			_, _ = io.CopyBuffer(tw, f, buf)
		}
		_ = f.Close()
	}
	return nil
}

// SendSyslogTest sends a single RFC 5424 or BSD Syslog test packet to verify server connectivity.
func (m *Manager) SendSyslogTest(cfg SyslogConfig) error {
	if strings.TrimSpace(cfg.Host) == "" {
		return errors.New("syslog server host is required")
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		cfg.Port = 514
	}
	if cfg.Protocol == "" {
		cfg.Protocol = "udp"
	}
	return sendSyslogLine(cfg, LogCategoryAudit, "log-center", "INFO", "PUQ-NAS remote Syslog test message")
}

func sendSyslogLine(cfg SyslogConfig, category, source, level, msg string) error {
	addr := net.JoinHostPort(strings.TrimSpace(cfg.Host), fmt.Sprintf("%d", cfg.Port))
	proto := strings.ToLower(strings.TrimSpace(cfg.Protocol))
	if proto != "tcp" {
		proto = "udp"
	}
	conn, err := net.DialTimeout(proto, addr, 3*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))

	pri := 14 // user.info
	switch normalizeLogLevel(level, "INFO") {
	case "ERROR":
		pri = 11
	case "WARN":
		pri = 12
	case "DEBUG":
		pri = 15
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "puqnas"
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	var frame string
	if strings.ToLower(cfg.Format) == "bsd" {
		frame = fmt.Sprintf("<%d>%s %s puqnas-%s[%s]: %s\n", pri, time.Now().UTC().Format(time.Stamp), host, category, source, msg)
	} else {
		frame = fmt.Sprintf("<%d>1 %s %s puqnas-%s - %s - %s\n", pri, ts, host, category, source, msg)
	}
	_, err = conn.Write([]byte(frame))
	return err
}
