// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/system/fancontrol"
)

const (
	sensorAlarmsVaultFile = "sensor-alarms.json"
	fanControlVaultFile   = "fan-control.json"
)

func (s *Server) registerSensorAndFanRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/system/sensors", s.handleSystemSensors)
	mux.HandleFunc("GET /api/v1/system/sensors/settings", s.handleSystemSensorSettings)
	mux.HandleFunc("PUT /api/v1/system/sensors/settings", s.handleSystemSensorSettings)
	mux.HandleFunc("GET /api/v1/system/ipmi/sel", s.handleSystemIPMISEL)

	mux.HandleFunc("GET /api/v1/system/fans/capabilities", s.handleSystemFansCapabilities)
	mux.HandleFunc("GET /api/v1/system/fans/status", s.handleSystemFansStatus)
	mux.HandleFunc("GET /api/v1/system/fans/config", s.handleSystemFansConfig)
	mux.HandleFunc("PUT /api/v1/system/fans/config", s.handleSystemFansConfig)
	mux.HandleFunc("POST /api/v1/system/fans/identify", s.handleSystemFansIdentify)
	mux.HandleFunc("POST /api/v1/system/fans/simulate", s.handleSystemFansSimulate)
	mux.HandleFunc("POST /api/v1/system/fans/preset", s.handleSystemFansPreset)
	mux.HandleFunc("POST /api/v1/system/fans/failsafe/reset", s.handleSystemFansFailSafeReset)
	mux.HandleFunc("GET /api/v1/system/fans/export", s.handleSystemFansExport)
	mux.HandleFunc("POST /api/v1/system/fans/import", s.handleSystemFansImport)
}

func (s *Server) initSensorsAndFans() {
	s.sensorCollector = system.NewSensorCollector(system.SensorCollectorOptions{
		DiskPollInterval: 60 * time.Second,
	})
	s.sensorAlarms = system.NewSensorAlarmEngine()
	s.fanController = fancontrol.NewController(
		context.Background(),
		fancontrol.DefaultConfig(),
		fancontrol.DetectOptions{},
		func(category, event, severity, title, detail string) {
			s.emitSystemNotification(category, event, severity, title, detail, "control-panel", "hardware-power")
		},
	)
	s.fanController.SetOnPWMChanged(s.sensorCollector.NotifyPWMChanged)
}

func (s *Server) loadSensorsAndFansFromVault() {
	if s.runtime == nil || s.runtime.IsLocked() {
		return
	}
	if raw, err := s.runtime.ReadVaultFile(sensorAlarmsVaultFile); err == nil && len(raw) > 0 {
		var cfg system.SensorAlarmSettings
		if json.Unmarshal(raw, &cfg) == nil && s.sensorAlarms != nil {
			s.sensorAlarms.UpdateSettings(cfg)
		}
	}
	if raw, err := s.runtime.ReadVaultFile(fanControlVaultFile); err == nil && len(raw) > 0 {
		var cfg fancontrol.FanControlConfig
		if json.Unmarshal(raw, &cfg) == nil && s.fanController != nil {
			s.fanController.ApplyConfig(context.Background(), cfg)
		}
	}
}

func (s *Server) startSensorAndFanLoop() {
	if s.sensorCollector == nil || s.sensorAlarms == nil || s.fanController == nil {
		return
	}
	go func() {
		// Initial fast sample right away.
		s.stepSensorsAndFans(true)
		for {
			pollSec := 4
			if cfg := s.fanController.Config(); cfg.PollIntervalSec >= 2 {
				pollSec = cfg.PollIntervalSec
			}
			select {
			case <-s.stopCh:
				return
			case <-time.After(time.Duration(pollSec) * time.Second):
				s.stepSensorsAndFans(false)
			}
		}
	}()
}

func (s *Server) stepSensorsAndFans(forceDisk bool) {
	if s.sensorCollector == nil || s.sensorAlarms == nil || s.fanController == nil {
		return
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	fanSt := s.fanController.Status()
	fanModeLabel := formatFanModeLabel(fanSt)
	snap := s.sensorCollector.Collect(ctx, forceDisk, fanModeLabel, false)
	alerts := s.sensorAlarms.Evaluate(&snap, now)
	for _, a := range alerts {
		s.emitSystemNotification(a.Category, a.Event, a.Severity, a.Title, a.Detail, "resource-monitor", a.TargetTab)
	}
	nextFanSt := s.fanController.Step(ctx, snap, now)
	snap.Summary.FanMode = formatFanModeLabel(nextFanSt)

	if s.events != nil {
		s.events.Publish("system.sensors", snap)
		s.events.Publish("system.fans", nextFanSt)
	}
}

func formatFanModeLabel(st fancontrol.ControllerStatus) string {
	switch st.State {
	case fancontrol.StateManual:
		return "Zone Controller"
	case fancontrol.StateFailSafe:
		return "Fail-Safe (Auto)"
	case fancontrol.StateIdentify:
		return "Identify Test"
	default:
		if !st.Controllable {
			return "Hardware Auto (Read-Only)"
		}
		return "Hardware Auto"
	}
}

func (s *Server) currentSensorSnapshot(includeHistory bool) system.SensorsSnapshot {
	if s.sensorCollector == nil {
		return system.SensorsSnapshot{
			Timestamp:     time.Now().UTC().Format(time.RFC3339),
			OverallStatus: "normal",
			Temperatures:  []system.SensorReading{},
			Fans:          []system.SensorReading{},
			Power:         []system.SensorReading{},
			Voltages:      []system.SensorReading{},
			PSUs:          []system.SensorReading{},
			ActiveAlarms:  []system.ActiveSensorAlarm{},
			WidgetSensors: []system.SensorReading{},
		}
	}
	fanMode := "Hardware Auto"
	if s.fanController != nil {
		fanMode = formatFanModeLabel(s.fanController.Status())
	}
	var snap system.SensorsSnapshot
	if !includeHistory {
		if cached, ok := s.sensorCollector.LastSnapshot(); ok {
			snap = cached
			snap.Summary.FanMode = fanMode
		} else {
			snap = s.sensorCollector.Collect(context.Background(), false, fanMode, false)
		}
	} else {
		snap = s.sensorCollector.Collect(context.Background(), false, fanMode, true)
	}
	if s.sensorAlarms != nil {
		s.sensorAlarms.Evaluate(&snap, time.Now().UTC())
	}
	return snap
}

func (s *Server) handleSystemSensors(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor, runtime.AppWidgets); !ok {
		return
	}
	includeHistory := r.URL.Query().Get("history") == "1" || r.URL.Query().Get("history") == "true"
	if r.URL.Query().Get("refresh") == "1" && s.sensorCollector != nil {
		fanMode := "Hardware Auto"
		if s.fanController != nil {
			fanMode = formatFanModeLabel(s.fanController.Status())
		}
		snap := s.sensorCollector.Collect(r.Context(), true, fanMode, includeHistory)
		if s.sensorAlarms != nil {
			s.sensorAlarms.Evaluate(&snap, time.Now().UTC())
		}
		writeJSON(w, http.StatusOK, snap)
		return
	}
	writeJSON(w, http.StatusOK, s.currentSensorSnapshot(includeHistory))
}

func (s *Server) handleSystemSensorSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		if _, ok := s.requireAdminSession(w, r); !ok {
			return
		}
	} else {
		if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor, runtime.AppWidgets); !ok {
			return
		}
	}

	if r.Method == http.MethodGet {
		if s.runtime != nil && !s.runtime.IsLocked() {
			if raw, err := s.runtime.ReadVaultFile(sensorAlarmsVaultFile); err == nil && len(raw) > 0 {
				var parsed system.SensorAlarmSettings
				if json.Unmarshal(raw, &parsed) == nil {
					writeJSON(w, http.StatusOK, s.sensorAlarms.UpdateSettings(parsed))
					return
				}
			}
		}
		writeJSON(w, http.StatusOK, s.sensorAlarms.Settings())
		return
	}

	if s.runtime == nil || s.runtime.IsLocked() {
		writeError(w, http.StatusConflict, runtime.ErrLocked.Error())
		return
	}
	var req system.SensorAlarmSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid sensor alarm settings payload")
		return
	}
	if err := system.ValidateSensorAlarmSettings(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved := s.sensorAlarms.UpdateSettings(req)
	encoded, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.runtime.WriteVaultFile(sensorAlarmsVaultFile, encoded); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.stepSensorsAndFans(false)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleSystemIPMISEL(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor); !ok {
		return
	}
	if !system.IPMIDevicePresent("/dev") {
		writeJSON(w, http.StatusOK, map[string]any{
			"ipmi_available": false,
			"entries":        []system.IPMISELEntry{},
		})
		return
	}
	out, err := system.RunIPMITool(r.Context(), 5*time.Second, "sel", "elist")
	if err != nil && strings.TrimSpace(out) == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ipmi_available": true,
			"entries":        []system.IPMISELEntry{},
			"error":          err.Error(),
		})
		return
	}
	entries := system.ParseIPMISEL(out, 300)
	if entries == nil {
		entries = []system.IPMISELEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ipmi_available": true,
		"entries":        entries,
	})
}

func (s *Server) handleSystemFansCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor); !ok {
		return
	}
	caps := s.fanController.RefreshCapabilities(r.Context())
	snap := s.currentSensorSnapshot(false)
	writeJSON(w, http.StatusOK, map[string]any{
		"capabilities": caps,
		"sensors":      snap,
	})
}

func (s *Server) handleSystemFansStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor, runtime.AppWidgets); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.fanController.Status())
}

func (s *Server) handleSystemFansConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		if _, ok := s.requireAdminSession(w, r); !ok {
			return
		}
	} else {
		if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppResourceMonitor); !ok {
			return
		}
	}

	if r.Method == http.MethodGet {
		if s.runtime != nil && !s.runtime.IsLocked() {
			if raw, err := s.runtime.ReadVaultFile(fanControlVaultFile); err == nil && len(raw) > 0 {
				var parsed fancontrol.FanControlConfig
				if json.Unmarshal(raw, &parsed) == nil {
					writeJSON(w, http.StatusOK, fancontrol.NormalizeConfig(parsed))
					return
				}
			} else if !errors.Is(err, os.ErrNotExist) && err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, s.fanController.Config())
		return
	}

	if s.runtime == nil || s.runtime.IsLocked() {
		writeError(w, http.StatusConflict, runtime.ErrLocked.Error())
		return
	}
	var req fancontrol.FanControlConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid fan control configuration payload")
		return
	}
	norm := fancontrol.NormalizeConfig(req)
	encoded, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.runtime.WriteVaultFile(fanControlVaultFile, encoded); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	st := s.fanController.ApplyConfig(r.Context(), norm)
	s.stepSensorsAndFans(false)
	writeJSON(w, http.StatusOK, map[string]any{
		"config": s.fanController.Config(),
		"status": st,
	})
}

func (s *Server) handleSystemFansIdentify(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		FanID       string `json:"fan_id"`
		PWMPct      int    `json:"pwm_pct"`
		DurationSec int    `json:"duration_sec"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.FanID) == "" {
		writeError(w, http.StatusBadRequest, "fan_id is required")
		return
	}
	if err := s.fanController.StartIdentify(r.Context(), strings.TrimSpace(req.FanID), req.PWMPct, req.DurationSec); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if s.sensorCollector != nil {
		s.sensorCollector.NotifyPWMChanged()
	}
	writeJSON(w, http.StatusOK, s.fanController.Status())
}

func (s *Server) handleSystemFansSimulate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel); !ok {
		return
	}
	var req fancontrol.SimulateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid simulation payload")
		return
	}
	cfg := s.fanController.Config()
	if req.Config != nil {
		cfg = *req.Config
	}
	snap := s.currentSensorSnapshot(false)
	resp := fancontrol.Simulate(cfg, snap, req)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSystemFansPreset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel); !ok {
		return
	}
	var req struct {
		Preset string `json:"preset"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid preset payload")
		return
	}
	caps := s.fanController.RefreshCapabilities(r.Context())
	snap := s.currentSensorSnapshot(false)
	cfg := fancontrol.BuildPreset(req.Preset, caps, snap)
	writeJSON(w, http.StatusOK, map[string]any{
		"config": cfg,
	})
}

func (s *Server) handleSystemFansFailSafeReset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.runtime != nil && !s.runtime.IsLocked() {
		cfg := s.fanController.Config()
		cfg.Enabled = false
		if raw, err := json.MarshalIndent(cfg, "", "  "); err == nil {
			_ = s.runtime.WriteVaultFile(fanControlVaultFile, raw)
		}
	}
	st := s.fanController.ResetFailSafe(r.Context())
	s.stepSensorsAndFans(false)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemFansExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel); !ok {
		return
	}
	cfg := s.fanController.Config()
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="puqnas-fan-control.json"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleSystemFansImport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if s.runtime == nil || s.runtime.IsLocked() {
		writeError(w, http.StatusConflict, runtime.ErrLocked.Error())
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 512<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read import payload")
		return
	}
	var cfg fancontrol.FanControlConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON fan profile")
		return
	}
	norm := fancontrol.NormalizeConfig(cfg)
	encoded, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.runtime.WriteVaultFile(fanControlVaultFile, encoded); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	st := s.fanController.ApplyConfig(r.Context(), norm)
	s.stepSensorsAndFans(false)
	writeJSON(w, http.StatusOK, map[string]any{
		"config": norm,
		"status": st,
	})
}
