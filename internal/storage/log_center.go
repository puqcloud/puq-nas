// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"archive/tar"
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
	"sync"
	"sync/atomic"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	logSettingsVaultFile = "log-settings.json"

	LogCategoryServices = "services"
	LogCategorySystem   = "system"
	LogCategoryStorage  = "storage"
	LogCategoryAudit    = "audit"
	LogCategoryApps     = "apps"
	LogCategoryDocker   = "docker"
	LogCategoryVMs      = "vms"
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
	Storage  bool `json:"storage"`
	Audit    bool `json:"audit"`
	Apps     bool `json:"apps"`
	Docker   bool `json:"docker"`
	VMs      bool `json:"vms"`
}

// LogSettings persists centralized log retention, rotation limits, and Syslog forwarding in vault.luks.
type LogSettings struct {
	MaxTotalMB       int                `json:"max_total_mb"`
	MaxFileSizeMB    int                `json:"max_file_size_mb"`
	MaxRetentionDays int                `json:"max_retention_days"`
	MaxArchives      int                `json:"max_archives"`
	CompressRotated  bool               `json:"compress_rotated"`
	MinLevel         string             `json:"min_level"` // "ERROR" | "WARN" | "INFO" | "DEBUG"
	DockerMinLevel   string             `json:"docker_min_level"`
	VMsMinLevel      string             `json:"vms_min_level,omitempty"`
	RateLimitPerMin  int                `json:"rate_limit_per_min"`
	MutedSources     []string           `json:"muted_sources"`
	Categories       LogCategoryToggles `json:"categories"`
	Syslog           SyslogConfig       `json:"syslog"`
}

type logRateWindow struct {
	windowStart time.Time
	count       int
	suppressed  int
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

// LogSourceMeta classifies a log source into a UI group for collapsible aggregation.
type LogSourceMeta struct {
	Source   string `json:"source"`
	Category string `json:"category"`
	Group    string `json:"group"`
	Label    string `json:"label,omitempty"`
}

// LogQueryResponse holds matched log entries and total match count.
type LogQueryResponse struct {
	Entries      []LogCenterEntry `json:"entries"`
	Total        int              `json:"total"`
	Sources      []string         `json:"sources"`
	SourceGroups []LogSourceMeta  `json:"source_groups,omitempty"`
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
		MaxTotalMB:       256,
		MaxFileSizeMB:    5,
		MaxRetentionDays: 14,
		MaxArchives:      5,
		CompressRotated:  true,
		MinLevel:         "INFO",
		DockerMinLevel:   "INFO",
		VMsMinLevel:      "INFO",
		RateLimitPerMin:  600,
		MutedSources:     []string{},
		Categories: LogCategoryToggles{
			Services: true,
			System:   true,
			Storage:  true,
			Audit:    true,
			Apps:     true,
			Docker:   true,
			VMs:      true,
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
		in.MaxTotalMB = 256
	}
	if in.MaxTotalMB < 32 || in.MaxTotalMB > 1024*1024 {
		return LogSettings{}, errors.New("max total log size must be between 32 MB and 1048576 MB")
	}
	if in.MaxFileSizeMB == 0 {
		in.MaxFileSizeMB = 5
	}
	if in.MaxFileSizeMB < 1 || in.MaxFileSizeMB > in.MaxTotalMB {
		return LogSettings{}, errors.New("max file size must be between 1 MB and max total log size")
	}
	if in.MaxRetentionDays < 0 || in.MaxRetentionDays > 3650 {
		return LogSettings{}, errors.New("retention days must be between 0 and 3650")
	}
	if in.MaxArchives == 0 {
		in.MaxArchives = 5
	}
	if in.MaxArchives < 1 || in.MaxArchives > 200 {
		return LogSettings{}, errors.New("max archives per source must be between 1 and 200")
	}
	in.MinLevel = normalizeLogLevel(in.MinLevel, "INFO")
	in.DockerMinLevel = normalizeLogLevel(in.DockerMinLevel, "INFO")
	in.VMsMinLevel = normalizeLogLevel(in.VMsMinLevel, "INFO")
	if in.RateLimitPerMin < 0 || in.RateLimitPerMin > 100000 {
		return LogSettings{}, errors.New("container rate limit must be between 0 and 100000 lines per minute")
	}
	mutedSet := make(map[string]struct{}, len(in.MutedSources))
	muted := make([]string, 0, len(in.MutedSources))
	for _, raw := range in.MutedSources {
		clean := sanitizeLogSourceName(raw)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if _, dup := mutedSet[key]; dup {
			continue
		}
		mutedSet[key] = struct{}{}
		muted = append(muted, clean)
		if len(muted) >= 128 {
			break
		}
	}
	sort.Strings(muted)
	in.MutedSources = muted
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
	parsed := def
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
	m.invalidateLogDiscoveryOnly()
	m.AppendAuditLog("admin", "log_settings_updated", fmt.Sprintf("max_total=%dMB max_file=%dMB retention=%dd max_archives=%d syslog=%v", norm.MaxTotalMB, norm.MaxFileSizeMB, norm.MaxRetentionDays, norm.MaxArchives, norm.Syslog.Enabled))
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
	if vol.State == "crashed" || vol.State == "critical" || vol.PoolHealthStatus == "crashed" {
		warn = fmt.Sprintf("System Logs (@puq-logs) volume %q has crashed. Repair or recover the pool or migrate logs to a healthy volume.", vol.Name)
	}
	return true, "ready", warn, vol.ID, vol.Name, dir, rawSourceDirs
}

// resolveLogStorageBase resolves the configured @puq-logs subvolume or falls back to /var/log/puqnas.
func (m *Manager) resolveLogStorageBase() (configured bool, volID, volName, baseDir string, rawSourceDirs []string) {
	configured, _, _, volID, volName, baseDir, rawSourceDirs = m.resolveLogStorageState()
	return configured, volID, volName, baseDir, rawSourceDirs
}

func (m *Manager) StartLogCenterWorker(stopCh <-chan struct{}) {
	atomic.StoreInt32(&m.logWorkerActive, 1)
	go func() {
		select {
		case <-time.After(1 * time.Second):
		case <-stopCh:
			return
		}
		m.syncSystemLogsInternal(false)
		m.warmupLogCache()
		lastRotate := time.Now()
		for {
			diskBusy := len(readMDStatProgress()) > 0
			if !diskBusy {
				if locked, _ := m.lvmLockState(); locked {
					diskBusy = true
				}
			}
			interval := 4 * time.Second
			if diskBusy {
				interval = 12 * time.Second
			}
			select {
			case <-stopCh:
				return
			case <-time.After(interval):
			}
			m.syncSystemLogsInternal(diskBusy)
			if time.Since(lastRotate) >= 60*time.Second {
				_, _ = m.RotateAndPruneLogs()
				lastRotate = time.Now()
			}
		}
	}()
}

// TriggerLogSyncNow runs an immediate log synchronization (coalesced within 1 second) and returns last_sync_at.
func (m *Manager) TriggerLogSyncNow() string {
	m.logMu.Lock()
	recent := !m.logLastManualSync.IsZero() && time.Since(m.logLastManualSync) < time.Second
	if !recent {
		m.logLastManualSync = time.Now()
	}
	m.logMu.Unlock()
	if !recent {
		m.SyncSystemLogs()
	}
	lastSync, _ := m.lastLogSyncAt.Load().(string)
	return lastSync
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
	m.invalidateLogDiscoveryOnly()
}

// AppendStorageLog writes a structured storage or file-service operational log line.
func (m *Manager) AppendStorageLog(level, source, format string, args ...any) {
	settings := m.GetLogSettings()
	if !settings.Categories.Storage {
		return
	}
	configured, _, _, baseDir, _ := m.resolveLogStorageBase()
	targetDir := baseDir
	if configured {
		targetDir = filepath.Join(baseDir, LogCategoryStorage)
	}
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return
	}
	src := sanitizeLogSourceName(source)
	if src == "" {
		src = "storage"
	}
	lvl := normalizeLogLevel(level, "INFO")
	msg := svc.Redact(fmt.Sprintf(format, args...))
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().UTC().Format(time.RFC3339), lvl, msg)
	f, err := os.OpenFile(filepath.Join(targetDir, src+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
	m.invalidateLogDiscoveryOnly()
}

func buildMutedSourceSet(muted []string) map[string]bool {
	if len(muted) == 0 {
		return nil
	}
	out := make(map[string]bool, len(muted))
	for _, s := range muted {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			out[k] = true
		}
	}
	return out
}

// SyncSystemLogs incrementally copies new log bytes from supervisor service logs and kernel dmesg into @puq-logs.
func (m *Manager) SyncSystemLogs() {
	m.syncSystemLogsInternal(false)
}

func (m *Manager) syncSystemLogsInternal(throttled bool) {
	m.logMu.Lock()
	defer m.logMu.Unlock()

	configured, _, _, baseDir, rawSources := m.resolveLogStorageBase()
	if !configured {
		return
	}
	settings := m.GetLogSettings()
	mutedSet := buildMutedSourceSet(settings.MutedSources)
	maxChunk := int64(8 * 1024 * 1024)
	if throttled {
		maxChunk = 256 * 1024
	}
	wroteAny := false

	if settings.Categories.Services || settings.Categories.System || settings.Categories.Storage || settings.Categories.Audit || settings.Categories.Docker || settings.Categories.Apps || settings.Categories.VMs {
		svcDstDir := filepath.Join(baseDir, LogCategoryServices)
		sysDstDir := filepath.Join(baseDir, LogCategorySystem)
		storageDstDir := filepath.Join(baseDir, LogCategoryStorage)
		auditDstDir := filepath.Join(baseDir, LogCategoryAudit)
		dockerDstDir := filepath.Join(baseDir, LogCategoryDocker)
		appsDstDir := filepath.Join(baseDir, LogCategoryApps)
		vmsDstDir := filepath.Join(baseDir, LogCategoryVMs)
		_ = os.MkdirAll(svcDstDir, 0o750)
		_ = os.MkdirAll(sysDstDir, 0o750)
		_ = os.MkdirAll(storageDstDir, 0o750)
		_ = os.MkdirAll(auditDstDir, 0o750)
		_ = os.MkdirAll(dockerDstDir, 0o750)
		_ = os.MkdirAll(appsDstDir, 0o750)
		_ = os.MkdirAll(vmsDstDir, 0o750)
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
					srcName := strings.TrimSuffix(e.Name(), ".log")
					isMuted := mutedSet[strings.ToLower(srcName)] || mutedSet[strings.ToLower(e.Name())]
					switch e.Name() {
					case "dockerd.log", "containerd.log":
						if settings.Categories.Docker && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(dockerDstDir, e.Name()), LogCategoryDocker, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					case "vm.log", "puqnas-vm.log":
						if settings.Categories.VMs && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(vmsDstDir, e.Name()), LogCategoryVMs, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					case "storage.log", "storage-maint.log", "files.log", "smb.log", "nfs.log", "sftp.log":
						if settings.Categories.Storage && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(storageDstDir, e.Name()), LogCategoryStorage, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					case "ssh.log":
						if settings.Categories.Audit && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(auditDstDir, e.Name()), LogCategoryAudit, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					case "system.log", "gateway.log", "monitor.log", "jobs.log", "logs.log":
						if settings.Categories.System && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(sysDstDir, e.Name()), LogCategorySystem, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					case "apps.log":
						if settings.Categories.Apps && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(appsDstDir, e.Name()), LogCategoryApps, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					default:
						if settings.Categories.Services && m.syncFileIncrementally(filepath.Join(src, e.Name()), filepath.Join(svcDstDir, e.Name()), LogCategoryServices, e.Name(), settings, isMuted, maxChunk) {
							wroteAny = true
						}
					}
				}
				if settings.Categories.Apps || settings.Categories.Docker {
					appsSrcDir := filepath.Join(src, "apps")
					if appEntries, aErr := os.ReadDir(appsSrcDir); aErr == nil {
						for _, ae := range appEntries {
							if ae.IsDir() || !strings.HasSuffix(ae.Name(), ".log") {
								continue
							}
							srcName := strings.TrimSuffix(ae.Name(), ".log")
							isMuted := mutedSet[strings.ToLower(srcName)] || mutedSet[strings.ToLower(ae.Name())]
							if ae.Name() == "container-manager.log" {
								if settings.Categories.Docker && m.syncFileIncrementally(filepath.Join(appsSrcDir, ae.Name()), filepath.Join(dockerDstDir, ae.Name()), LogCategoryDocker, ae.Name(), settings, isMuted, maxChunk) {
									wroteAny = true
								}
							} else if settings.Categories.Apps && m.syncFileIncrementally(filepath.Join(appsSrcDir, ae.Name()), filepath.Join(appsDstDir, ae.Name()), LogCategoryApps, ae.Name(), settings, isMuted, maxChunk) {
								wroteAny = true
							}
						}
					}
				}
				if settings.Categories.VMs {
					vmsSrcDir := filepath.Join(src, "vms")
					if vmEntries, vErr := os.ReadDir(vmsSrcDir); vErr == nil {
						for _, ve := range vmEntries {
							if ve.IsDir() || !strings.HasSuffix(ve.Name(), ".log") {
								continue
							}
							srcName := strings.TrimSuffix(ve.Name(), ".log")
							if m.syncFileIncrementally(filepath.Join(vmsSrcDir, ve.Name()), filepath.Join(vmsDstDir, ve.Name()), LogCategoryVMs, ve.Name(), settings, mutedSet[strings.ToLower(srcName)] || mutedSet[strings.ToLower(ve.Name())], maxChunk) {
								wroteAny = true
							}
						}
					}
				}
			} else if settings.Categories.System || settings.Categories.Services {
				base := filepath.Base(src)
				dstDir := sysDstDir
				cat := LogCategorySystem
				if !settings.Categories.System {
					dstDir = svcDstDir
					cat = LogCategoryServices
				}
				if m.syncFileIncrementally(src, filepath.Join(dstDir, base), cat, base, settings, mutedSet[strings.ToLower(strings.TrimSuffix(base, ".log"))], maxChunk) {
					wroteAny = true
				}
			}
		}
	}

	if settings.Categories.Docker || settings.Categories.Apps {
		if m.syncDockerContainerLogs(baseDir, settings, mutedSet, maxChunk) {
			wroteAny = true
		}
	}

	if settings.Categories.System && m.logSourceDirsHook == nil {
		runDmesg := !throttled
		if throttled {
			m.logDmesgSkipCounter++
			runDmesg = m.logDmesgSkipCounter%3 == 1
		}
		if runDmesg {
			m.syncKernelDmesg(filepath.Join(baseDir, LogCategorySystem, "kernel.log"), settings)
			wroteAny = true
		}
	}
	if wroteAny {
		m.invalidateLogDiscoveryOnly()
	}
	m.lastLogSyncAt.Store(time.Now().UTC().Format(time.RFC3339))
}

func (m *Manager) syncFileIncrementally(srcPath, dstPath, category, source string, settings LogSettings, muted bool, maxChunk int64) bool {
	info, err := os.Stat(srcPath)
	if err != nil || info.Size() == 0 {
		return false
	}
	prevOffset := m.logSyncOffsets[srcPath]
	if info.Size() < prevOffset {
		prevOffset = 0 // source rotated
	}
	if info.Size() == prevOffset {
		return false
	}
	if muted && category != LogCategoryAudit {
		m.logSyncOffsets[srcPath] = info.Size()
		return false
	}
	inF, err := os.Open(srcPath)
	if err != nil {
		return false
	}
	defer func() { _ = inF.Close() }()
	if _, err := inF.Seek(prevOffset, io.SeekStart); err != nil {
		return false
	}
	if maxChunk <= 0 {
		maxChunk = 8 * 1024 * 1024
	}
	newBytes, err := io.ReadAll(io.LimitReader(inF, maxChunk))
	if err != nil || len(newBytes) == 0 {
		return false
	}
	m.logSyncOffsets[srcPath] = prevOffset + int64(len(newBytes))

	outF, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return false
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
	return true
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

func (m *Manager) allowDockerLogLineLocked(source string, limitPerMin int) (allow bool, suppressedSummary string) {
	if limitPerMin <= 0 {
		return true, ""
	}
	if m.logRateWindows == nil {
		m.logRateWindows = make(map[string]*logRateWindow)
	}
	now := time.Now()
	w := m.logRateWindows[source]
	if w == nil {
		w = &logRateWindow{windowStart: now}
		m.logRateWindows[source] = w
	}
	if now.Sub(w.windowStart) >= time.Minute {
		if w.suppressed > 0 {
			suppressedSummary = fmt.Sprintf("%s [WARN] noisy container log rate-limited: suppressed %d excess lines in previous minute\n",
				now.UTC().Format(time.RFC3339), w.suppressed)
		}
		w.windowStart = now
		w.count = 0
		w.suppressed = 0
	}
	w.count++
	if w.count > limitPerMin {
		w.suppressed++
		return false, suppressedSummary
	}
	return true, suppressedSummary
}

func (m *Manager) syncDockerContainerLogs(baseDir string, settings LogSettings, mutedSet map[string]bool, maxChunk int64) bool {
	containersDir := m.resolveDockerContainersDir()
	if containersDir == "" {
		return false
	}
	entries, err := os.ReadDir(containersDir)
	if err != nil {
		return false
	}
	dockerDstDir := filepath.Join(baseDir, LogCategoryDocker)
	appsDstDir := filepath.Join(baseDir, LogCategoryApps)
	if settings.Categories.Docker {
		_ = os.MkdirAll(dockerDstDir, 0o750)
	}
	if settings.Categories.Apps {
		_ = os.MkdirAll(appsDstDir, 0o750)
	}
	if maxChunk <= 0 {
		maxChunk = 8 * 1024 * 1024
	}
	minDockerRank := logLevelRank(settings.MinLevel)
	if dr := logLevelRank(settings.DockerMinLevel); dr > minDockerRank {
		minDockerRank = dr
	}
	minAppsRank := logLevelRank(settings.MinLevel)
	wroteAny := false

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
		isPUQApp := labels["puqnas.scope"] == "app" && labels["puqnas.app_id"] != ""
		appID := sanitizeLogSourceName(labels["puqnas.app_id"])
		if mutedSet[strings.ToLower(cName)] || (appID != "" && mutedSet[strings.ToLower(appID)]) {
			m.logSyncOffsets[offsetKey] = info.Size()
			continue
		}

		inF, oErr := os.Open(jsonLogPath)
		if oErr != nil {
			continue
		}
		if _, seekErr := inF.Seek(prevOffset, io.SeekStart); seekErr != nil {
			_ = inF.Close()
			continue
		}
		newBytes, rErr := io.ReadAll(io.LimitReader(inF, maxChunk))
		_ = inF.Close()
		if rErr != nil || len(newBytes) == 0 {
			continue
		}
		m.logSyncOffsets[offsetKey] = prevOffset + int64(len(newBytes))

		var dockerBuf strings.Builder
		var appBuf strings.Builder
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
			lvl := detectEntryLevel(msg)
			rank := logLevelRank(lvl)

			if settings.Categories.Docker && rank >= minDockerRank {
				allow, supNote := m.allowDockerLogLineLocked(cName, settings.RateLimitPerMin)
				if supNote != "" {
					dockerBuf.WriteString(supNote)
				}
				if allow {
					dockerBuf.WriteString(fmt.Sprintf("%s %s\n", ts, msg))
				}
			}
			if settings.Categories.Apps && isPUQApp && appID != "" && rank >= minAppsRank {
				appBuf.WriteString(fmt.Sprintf("%s [container:%s] %s\n", ts, svcName, msg))
			}
			if settings.Syslog.Enabled && rank >= logLevelRank(settings.Syslog.MinLevel) {
				_ = sendSyslogLine(settings.Syslog, LogCategoryDocker, cName, lvl, msg)
			}
		}

		if settings.Categories.Docker && dockerBuf.Len() > 0 {
			dst := filepath.Join(dockerDstDir, cName+".log")
			if outF, fErr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640); fErr == nil {
				_, _ = outF.WriteString(dockerBuf.String())
				_ = outF.Close()
				wroteAny = true
			}
		}
		if settings.Categories.Apps && isPUQApp && appID != "" && appBuf.Len() > 0 {
			dst := filepath.Join(appsDstDir, appID+".log")
			if outF, fErr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640); fErr == nil {
				_, _ = outF.WriteString(appBuf.String())
				_ = outF.Close()
				wroteAny = true
			}
		}
	}
	return wroteAny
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
		case LogCategoryServices, LogCategorySystem, LogCategoryStorage, LogCategoryAudit, LogCategoryApps, LogCategoryDocker, LogCategoryVMs:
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

	// 2. Enforce per-source archive cap (settings.MaxArchives) and MaxRetentionDays.
	allFiles = m.discoverLogFiles(baseDir, configured)
	if settings.MaxArchives > 0 {
		bySource := make(map[string][]discoveredLogFile)
		for _, lf := range allFiles {
			if lf.isActive {
				continue
			}
			key := lf.info.Category + "/" + lf.info.Source
			bySource[key] = append(bySource[key], lf)
		}
		for _, group := range bySource {
			if len(group) <= settings.MaxArchives {
				continue
			}
			sort.Slice(group, func(i, j int) bool {
				return group[i].modTime.After(group[j].modTime)
			})
			for _, extra := range group[settings.MaxArchives:] {
				if err := os.Remove(extra.absPath); err == nil {
					res.PrunedCount++
					res.FreedBytes += uint64(max(int64(0), extra.info.SizeBytes))
				}
			}
		}
		allFiles = m.discoverLogFiles(baseDir, configured)
	}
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
	m.invalidateLogDiscoveryOnly()
	if atomic.LoadInt32(&m.logWorkerActive) == 1 {
		go m.warmupLogCache()
	}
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
	if atomic.LoadInt32(&m.logWorkerActive) == 0 {
		m.SyncSystemLogs()
	}
	configured, storageStatus, storageWarning, volID, volName, baseDir, _ := m.resolveLogStorageStateCached()
	settings := m.GetLogSettings()
	discovered := m.discoverLogFilesCached(baseDir, configured)

	catMap := map[string]*LogCategoryStats{
		LogCategorySystem:   {Category: LogCategorySystem, Label: "System & Kernel"},
		LogCategoryStorage:  {Category: LogCategoryStorage, Label: "Storage & File Services"},
		LogCategoryAudit:    {Category: LogCategoryAudit, Label: "Audit & Security"},
		LogCategoryVMs:      {Category: LogCategoryVMs, Label: "Virtual Machine Manager"},
		LogCategoryDocker:   {Category: LogCategoryDocker, Label: "Container Manager"},
		LogCategoryApps:     {Category: LogCategoryApps, Label: "App Center & Packages"},
		LogCategoryServices: {Category: LogCategoryServices, Label: "PUQ-NAS Services"},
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
	for _, key := range []string{LogCategorySystem, LogCategoryStorage, LogCategoryAudit, LogCategoryVMs, LogCategoryDocker, LogCategoryApps, LogCategoryServices} {
		cats = append(cats, *catMap[key])
	}

	lastSync, _ := m.lastLogSyncAt.Load().(string)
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
		LastSyncAt:     lastSync,
	}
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

var (
	bootTimeOnce   sync.Once
	cachedBootTime time.Time
	cachedBootOK   bool
)

func systemBootTimeUTC() (time.Time, bool) {
	bootTimeOnce.Do(func() {
		raw, err := os.ReadFile("/proc/uptime")
		if err != nil {
			return
		}
		fields := strings.Fields(string(raw))
		if len(fields) == 0 {
			return
		}
		upSec, err := strconv.ParseFloat(fields[0], 64)
		if err != nil || upSec < 0 {
			return
		}
		cachedBootTime = time.Now().UTC().Add(-time.Duration(upSec * float64(time.Second)))
		cachedBootOK = true
	})
	return cachedBootTime, cachedBootOK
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
	var clearedPaths []string
	for _, df := range discovered {
		if catFilter != "" && df.info.Category != catFilter {
			continue
		}
		if df.isActive {
			if os.Truncate(df.absPath, 0) == nil {
				cleared++
				clearedPaths = append(clearedPaths, df.absPath)
			}
		} else {
			if os.Remove(df.absPath) == nil {
				cleared++
				clearedPaths = append(clearedPaths, df.absPath)
			}
		}
	}
	if cleared > 0 {
		m.logCacheMu.Lock()
		if m.logParsedFiles != nil {
			for _, p := range clearedPaths {
				delete(m.logParsedFiles, p)
			}
		}
		m.logDiscoveredAt = time.Time{}
		m.logStateCacheAt = time.Time{}
		m.logCacheMu.Unlock()
		if atomic.LoadInt32(&m.logWorkerActive) == 1 {
			go m.warmupLogCache()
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
