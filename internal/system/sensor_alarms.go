// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// CategoryThreshold defines Warning and Critical temperature thresholds in Celsius.
type CategoryThreshold struct {
	WarningC  float64 `json:"warning_c"`
	CriticalC float64 `json:"critical_c"`
}

// SensorOverride allows per-sensor alarm thresholds and desktop widget pinning.
type SensorOverride struct {
	WarningC       *float64 `json:"warning_c,omitempty"`
	CriticalC      *float64 `json:"critical_c,omitempty"`
	MinRPM         *int     `json:"min_rpm,omitempty"`
	AlarmEnabled   *bool    `json:"alarm_enabled,omitempty"`
	PinnedToWidget bool     `json:"pinned_to_widget"`
}

// SensorAlarmSettings persists thermal/fan alarm thresholds and widget pins in vault.luks.
type SensorAlarmSettings struct {
	Enabled          bool                         `json:"enabled"`
	CooldownSec      int                          `json:"cooldown_sec"`
	HysteresisC      float64                      `json:"hysteresis_c"`
	DefaultFanMinRPM int                          `json:"default_fan_min_rpm"`
	Categories       map[string]CategoryThreshold `json:"categories"`
	Overrides        map[string]SensorOverride    `json:"overrides"`
}

// SensorAlarmNotification describes a notification emitted by SensorAlarmEngine.
type SensorAlarmNotification struct {
	Category  string
	Event     string
	Severity  string
	Title     string
	Detail    string
	TargetTab string
}

type sensorAlarmState struct {
	severity        string // "" | "warning" | "critical"
	lastNotifiedSev string // last emitted alert severity for cooldown across rapid recovery/re-trigger oscillations
	episodeNotified bool
	triggeredAt     time.Time
	lastNotified    time.Time
	wasActiveFan    bool
}

// SensorAlarmEngine evaluates SensorsSnapshot against thresholds with hysteresis and cooldown.
type SensorAlarmEngine struct {
	mu       sync.Mutex
	settings SensorAlarmSettings
	states   map[string]*sensorAlarmState
}

// DefaultSensorAlarmSettings returns safe default thresholds across hardware categories.
func DefaultSensorAlarmSettings() SensorAlarmSettings {
	return SensorAlarmSettings{
		Enabled:          true,
		CooldownSec:      300,
		HysteresisC:      3.0,
		DefaultFanMinRPM: 300,
		Categories: map[string]CategoryThreshold{
			"cpu":    {WarningC: 80, CriticalC: 92},
			"drive":  {WarningC: 50, CriticalC: 60},
			"gpu":    {WarningC: 80, CriticalC: 90},
			"system": {WarningC: 65, CriticalC: 80},
			"memory": {WarningC: 75, CriticalC: 85},
		},
		Overrides: map[string]SensorOverride{},
	}
}

// NormalizeSensorAlarmSettings clamps settings into safe ranges and fills missing category defaults.
// ValidateSensorAlarmSettings rejects negative, inverted, or malformed per-sensor overrides.
func ValidateSensorAlarmSettings(in SensorAlarmSettings) error {
	for id, ov := range in.Overrides {
		if strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\r\n\x00") {
			return fmt.Errorf("invalid sensor override ID %q", id)
		}
		if ov.WarningC != nil && (*ov.WarningC < 0 || *ov.WarningC > 130) {
			return fmt.Errorf("sensor %q warning_c %.1f out of range (0..130)", id, *ov.WarningC)
		}
		if ov.CriticalC != nil && (*ov.CriticalC < 0 || *ov.CriticalC > 150) {
			return fmt.Errorf("sensor %q critical_c %.1f out of range (0..150)", id, *ov.CriticalC)
		}
		if ov.WarningC != nil && ov.CriticalC != nil && *ov.CriticalC <= *ov.WarningC {
			return fmt.Errorf("sensor %q critical_c (%.1f) must be greater than warning_c (%.1f)", id, *ov.CriticalC, *ov.WarningC)
		}
		if ov.MinRPM != nil && (*ov.MinRPM < 0 || *ov.MinRPM > 30000) {
			return fmt.Errorf("sensor %q min_rpm %d out of range (0..30000)", id, *ov.MinRPM)
		}
	}
	return nil
}

func NormalizeSensorAlarmSettings(in SensorAlarmSettings) SensorAlarmSettings {
	def := DefaultSensorAlarmSettings()
	out := in
	if out.CooldownSec < 30 {
		out.CooldownSec = 30
	} else if out.CooldownSec > 86400 {
		out.CooldownSec = 86400
	}
	if out.HysteresisC < 0.5 {
		out.HysteresisC = 0.5
	} else if out.HysteresisC > 15 {
		out.HysteresisC = 15
	}
	if out.DefaultFanMinRPM < 0 {
		out.DefaultFanMinRPM = 0
	} else if out.DefaultFanMinRPM > 5000 {
		out.DefaultFanMinRPM = 5000
	}
	cats := make(map[string]CategoryThreshold, len(def.Categories))
	for k, dv := range def.Categories {
		v := dv
		if cur, ok := out.Categories[k]; ok {
			if cur.WarningC >= 20 && cur.WarningC <= 130 {
				v.WarningC = cur.WarningC
			}
			if cur.CriticalC >= 25 && cur.CriticalC <= 140 {
				v.CriticalC = cur.CriticalC
			}
			if v.CriticalC <= v.WarningC {
				v.CriticalC = v.WarningC + 5
			}
		}
		cats[k] = v
	}
	out.Categories = cats
	cleanOverrides := make(map[string]SensorOverride, len(out.Overrides))
	for id, ov := range out.Overrides {
		if strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\r\n\x00") {
			continue
		}
		if ov.WarningC != nil {
			w := *ov.WarningC
			if w < 0 {
				w = 0
			} else if w > 130 {
				w = 130
			}
			ov.WarningC = &w
		}
		if ov.CriticalC != nil {
			c := *ov.CriticalC
			if c < 0 {
				c = 0
			} else if c > 150 {
				c = 150
			}
			ov.CriticalC = &c
		}
		if ov.WarningC != nil && ov.CriticalC != nil && *ov.CriticalC <= *ov.WarningC {
			c := *ov.WarningC + 5
			ov.CriticalC = &c
		}
		if ov.MinRPM != nil {
			r := *ov.MinRPM
			if r < 0 {
				r = 0
			} else if r > 30000 {
				r = 30000
			}
			ov.MinRPM = &r
		}
		cleanOverrides[id] = ov
	}
	out.Overrides = cleanOverrides
	return out
}

// NewSensorAlarmEngine constructs a SensorAlarmEngine with default settings.
func NewSensorAlarmEngine() *SensorAlarmEngine {
	return &SensorAlarmEngine{
		settings: DefaultSensorAlarmSettings(),
		states:   make(map[string]*sensorAlarmState),
	}
}

// Settings returns a copy of current SensorAlarmSettings.
func (e *SensorAlarmEngine) Settings() SensorAlarmSettings {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := e.settings
	cp.Categories = make(map[string]CategoryThreshold, len(e.settings.Categories))
	for k, v := range e.settings.Categories {
		cp.Categories[k] = v
	}
	cp.Overrides = make(map[string]SensorOverride, len(e.settings.Overrides))
	for k, v := range e.settings.Overrides {
		cp.Overrides[k] = v
	}
	return cp
}

// UpdateSettings validates, normalizes, and applies new SensorAlarmSettings.
func (e *SensorAlarmEngine) UpdateSettings(in SensorAlarmSettings) SensorAlarmSettings {
	norm := NormalizeSensorAlarmSettings(in)
	e.mu.Lock()
	e.settings = norm
	e.mu.Unlock()
	return e.Settings()
}

// Evaluate annotates snapshot sensors with thresholds/statuses/pins, populates ActiveAlarms,
// and returns any new debounced notifications.
func (e *SensorAlarmEngine) Evaluate(snap *SensorsSnapshot, now time.Time) []SensorAlarmNotification {
	if snap == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	cfg := e.settings
	cooldown := time.Duration(cfg.CooldownSec) * time.Second
	var alerts []SensorAlarmNotification
	active := make([]ActiveSensorAlarm, 0)
	overall := "normal"

	bumpOverall := func(sev string) {
		if sev == "critical" {
			overall = "critical"
		} else if sev == "warning" && overall == "normal" {
			overall = "warning"
		}
	}

	// Evaluate temperatures.
	for i := range snap.Temperatures {
		r := &snap.Temperatures[i]
		ov := cfg.Overrides[r.ID]
		r.PinnedToWidget = ov.PinnedToWidget

		if !r.HasNumeric || r.Standby {
			continue
		}
		catTh, hasCat := cfg.Categories[r.Category]
		if !hasCat {
			catTh = cfg.Categories["system"]
		}
		warnC := catTh.WarningC
		critC := catTh.CriticalC
		if ov.WarningC != nil {
			warnC = *ov.WarningC
		}
		if ov.CriticalC != nil {
			critC = *ov.CriticalC
		}
		if critC <= warnC {
			critC = warnC + 5
		}
		r.WarningThreshold = &warnC
		r.CriticalThreshold = &critC

		alarmEnabled := cfg.Enabled
		if ov.AlarmEnabled != nil {
			alarmEnabled = alarmEnabled && *ov.AlarmEnabled
		}
		if !alarmEnabled {
			delete(e.states, r.ID)
			continue
		}

		st := e.states[r.ID]
		if st == nil {
			st = &sensorAlarmState{}
			e.states[r.ID] = st
		}

		newSev := ""
		thUsed := warnC
		switch {
		case r.Value >= critC:
			newSev = "critical"
			thUsed = critC
		case r.Value >= warnC:
			newSev = "warning"
			thUsed = warnC
		case st.severity != "" && r.Value > warnC-cfg.HysteresisC:
			// Stay in prior alarm state within hysteresis band.
			newSev = st.severity
			if newSev == "critical" && r.Value <= critC-cfg.HysteresisC {
				newSev = "warning"
				thUsed = warnC
			} else if newSev == "critical" {
				thUsed = critC
			}
		}

		if newSev == "" {
			if st.severity != "" {
				if st.episodeNotified {
					alerts = append(alerts, SensorAlarmNotification{
						Category:  "System",
						Event:     "sensor_temp_recovered",
						Severity:  "info",
						Title:     fmt.Sprintf("%s temperature normalized (%.1f°C)", r.Name, r.Value),
						Detail:    fmt.Sprintf("Sensor %s cooled below %.1f°C.", r.ID, warnC-cfg.HysteresisC),
						TargetTab: "sensors",
					})
				}
				st.severity = ""
				st.triggeredAt = time.Time{}
				st.episodeNotified = false
			}
			r.Status = "normal"
			continue
		}

		r.Status = newSev
		bumpOverall(newSev)
		if st.triggeredAt.IsZero() {
			st.triggeredAt = now
		}

		cooldownElapsed := st.lastNotified.IsZero() || now.Sub(st.lastNotified) >= cooldown
		escalated := newSev == "critical" && (st.severity == "warning" || st.lastNotifiedSev != "critical")
		if cooldownElapsed || escalated {
			evKey := "sensor_temp_warning"
			if newSev == "critical" {
				evKey = "sensor_temp_critical"
			}
			if r.Category == "drive" && newSev == "critical" {
				evKey = "drive_overheat"
			}
			alerts = append(alerts, SensorAlarmNotification{
				Category:  "System",
				Event:     evKey,
				Severity:  newSev,
				Title:     fmt.Sprintf("%s %s: %.1f°C (threshold %.1f°C)", r.Name, strings.ToUpper(newSev), r.Value, thUsed),
				Detail:    fmt.Sprintf("Sensor %s reported %.1f°C (limit %.1f°C).", r.ID, r.Value, thUsed),
				TargetTab: "sensors",
			})
			st.lastNotified = now
			st.lastNotifiedSev = newSev
			st.episodeNotified = true
		}
		st.severity = newSev

		active = append(active, ActiveSensorAlarm{
			SensorID:    r.ID,
			SensorName:  r.Name,
			Category:    r.Category,
			Severity:    newSev,
			Value:       r.Value,
			Threshold:   thUsed,
			Unit:        r.Unit,
			Message:     fmt.Sprintf("%.1f°C >= %.1f°C", r.Value, thUsed),
			TriggeredAt: st.triggeredAt.UTC().Format(time.RFC3339),
		})
	}

	// Evaluate fans (stopped / below MinRPM).
	for i := range snap.Fans {
		r := &snap.Fans[i]
		ov := cfg.Overrides[r.ID]
		r.PinnedToWidget = ov.PinnedToWidget
		if r.Unit != "RPM" || !r.HasNumeric {
			continue
		}
		minRPM := cfg.DefaultFanMinRPM
		if ov.MinRPM != nil {
			minRPM = *ov.MinRPM
		}
		if minRPM > 0 {
			r.MinRPMThreshold = &minRPM
		}

		st := e.states[r.ID]
		if st == nil {
			st = &sensorAlarmState{}
			e.states[r.ID] = st
		}
		if int(r.Value) > minRPM && int(r.Value) > 0 {
			st.wasActiveFan = true
		}

		alarmEnabled := cfg.Enabled && minRPM > 0
		if ov.AlarmEnabled != nil {
			alarmEnabled = alarmEnabled && *ov.AlarmEnabled
		}
		// Only alert if fan is expected running (PWM == nil or PWM > 0) and was previously spinning or IPMI reports critical.
		intentionallyStopped := r.PWMPercent != nil && *r.PWMPercent == 0
		if !alarmEnabled || intentionallyStopped {
			continue
		}
		if (st.wasActiveFan && int(r.Value) < minRPM) || r.Status == "critical" {
			r.Status = "critical"
			bumpOverall("critical")
			if st.triggeredAt.IsZero() {
				st.triggeredAt = now
			}
			if st.severity != "critical" || now.Sub(st.lastNotified) >= cooldown {
				alerts = append(alerts, SensorAlarmNotification{
					Category:  "System",
					Event:     "fan_stopped",
					Severity:  "critical",
					Title:     fmt.Sprintf("%s speed critical: %.0f RPM (min %d RPM)", r.Name, r.Value, minRPM),
					Detail:    fmt.Sprintf("Cooling fan %s dropped below minimum %d RPM.", r.ID, minRPM),
					TargetTab: "hardware-power",
				})
				st.lastNotified = now
			}
			st.severity = "critical"
			active = append(active, ActiveSensorAlarm{
				SensorID:    r.ID,
				SensorName:  r.Name,
				Category:    "fan",
				Severity:    "critical",
				Value:       r.Value,
				Threshold:   float64(minRPM),
				Unit:        "RPM",
				Message:     fmt.Sprintf("%.0f RPM < %d RPM", r.Value, minRPM),
				TriggeredAt: st.triggeredAt.UTC().Format(time.RFC3339),
			})
		} else if st.severity != "" && int(r.Value) >= minRPM+50 {
			st.severity = ""
			st.triggeredAt = time.Time{}
			r.Status = "normal"
		}
	}

	snap.OverallStatus = overall
	snap.ActiveAlarms = active
	snap.WidgetSensors = selectWidgetSensors(snap)
	return alerts
}
