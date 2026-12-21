// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

const monitorSettingsVaultFile = "monitor-settings.json"

// SpeedLimitRule configures per-user/protocol bandwidth ceilings in MB/s.
type SpeedLimitRule struct {
	ID           string  `json:"id"`
	Target       string  `json:"target"`
	Protocol     string  `json:"protocol"`
	UploadMBps   float64 `json:"upload_mbps"`
	DownloadMBps float64 `json:"download_mbps"`
	Enabled      bool    `json:"enabled"`
}

// PerformanceAlarmRule triggers alerts when system telemetry crosses a threshold.
type PerformanceAlarmRule struct {
	ID           string `json:"id"`
	Metric       string `json:"metric"`
	ThresholdPct int    `json:"threshold_pct"`
	Enabled      bool   `json:"enabled"`
}

// MonitorSettings persists Resource Monitor preferences, speed limits, and alarm rules in vault.luks.
type MonitorSettings struct {
	UsageHistoryEnabled bool                   `json:"usage_history_enabled"`
	HistoryMinutes      int                    `json:"history_minutes"`
	RateUnit            string                 `json:"rate_unit"`
	PollIntervalSec     int                    `json:"poll_interval_sec"`
	SpeedLimits         []SpeedLimitRule       `json:"speed_limits"`
	Alarms              []PerformanceAlarmRule `json:"alarms"`
}

func defaultMonitorSettings() MonitorSettings {
	return MonitorSettings{
		UsageHistoryEnabled: true,
		HistoryMinutes:      15,
		RateUnit:            "auto",
		PollIntervalSec:     2,
		SpeedLimits:         []SpeedLimitRule{},
		Alarms: []PerformanceAlarmRule{
			{ID: "cpu-high", Metric: "cpu", ThresholdPct: 90, Enabled: true},
			{ID: "mem-high", Metric: "memory", ThresholdPct: 90, Enabled: true},
		},
	}
}

func normalizeMonitorSettings(s MonitorSettings) MonitorSettings {
	if s.HistoryMinutes < 5 {
		s.HistoryMinutes = 5
	} else if s.HistoryMinutes > 1440 {
		s.HistoryMinutes = 1440
	}
	if s.PollIntervalSec < 1 {
		s.PollIntervalSec = 1
	} else if s.PollIntervalSec > 30 {
		s.PollIntervalSec = 30
	}
	switch s.RateUnit {
	case "auto", "kbps", "mbps":
	default:
		s.RateUnit = "auto"
	}
	if s.SpeedLimits == nil {
		s.SpeedLimits = []SpeedLimitRule{}
	}
	if s.Alarms == nil {
		s.Alarms = []PerformanceAlarmRule{}
	}
	return s
}

func (s *Server) handleSystemTasks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppResourceMonitor, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"processes": system.CollectProcesses(),
	})
}

func (s *Server) handleSystemTaskEnd(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	pidStr := r.PathValue("pid")
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		writeError(w, http.StatusBadRequest, "invalid process PID")
		return
	}
	if err := system.TerminateSafeProcess(pid); err != nil {
		code := http.StatusBadRequest
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "protected") {
			code = http.StatusForbidden
		} else if strings.Contains(lower, "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"terminated": true, "pid": pid})
}

func (s *Server) handleMonitorSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		if _, ok := s.requireAdminSession(w, r); !ok {
			return
		}
	} else {
		if _, ok := s.requireAppAccess(w, r, runtime.AppResourceMonitor, false); !ok {
			return
		}
	}
	if r.Method == http.MethodGet {
		data, err := s.runtime.ReadVaultFile(monitorSettingsVaultFile)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				writeJSON(w, http.StatusOK, defaultMonitorSettings())
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		var cfg MonitorSettings
		if len(data) == 0 || json.Unmarshal(data, &cfg) != nil {
			writeJSON(w, http.StatusOK, defaultMonitorSettings())
			return
		}
		writeJSON(w, http.StatusOK, normalizeMonitorSettings(cfg))
		return
	}

	var req MonitorSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid monitor settings payload")
		return
	}
	normalized := normalizeMonitorSettings(req)
	encoded, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.runtime.WriteVaultFile(monitorSettingsVaultFile, encoded); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, normalized)
}
