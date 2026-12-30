// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"testing"
	"time"
)

func TestSensorAlarmEngineHysteresisAndCooldown(t *testing.T) {
	eng := NewSensorAlarmEngine()
	cfg := DefaultSensorAlarmSettings()
	cfg.CooldownSec = 300
	cfg.HysteresisC = 3.0
	eng.UpdateSettings(cfg)

	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	makeSnap := func(cpuC float64, fanRPM float64) *SensorsSnapshot {
		return &SensorsSnapshot{
			OverallStatus: "normal",
			Temperatures: []SensorReading{
				{ID: "hwmon:coretemp:temp1", Name: "CPU Package", Category: "cpu", Unit: "C", Value: cpuC, HasNumeric: true, Status: "normal"},
			},
			Fans: []SensorReading{
				{ID: "hwmon:nct6775:fan1", Name: "Fan 1", Category: "fan", Unit: "RPM", Value: fanRPM, HasNumeric: true, Status: "normal"},
			},
		}
	}

	// 1. Normal: no alarms.
	s1 := makeSnap(55, 1100)
	if alerts := eng.Evaluate(s1, base); len(alerts) != 0 {
		t.Fatalf("expected 0 alerts at normal temps, got %+v", alerts)
	}

	// 2. Cross warning (80C): triggers warning alert.
	s2 := makeSnap(82, 1100)
	alerts := eng.Evaluate(s2, base.Add(4*time.Second))
	if len(alerts) != 1 || alerts[0].Event != "sensor_temp_warning" || s2.OverallStatus != "warning" {
		t.Fatalf("expected warning alert, got alerts=%+v overall=%s", alerts, s2.OverallStatus)
	}

	// 3. Hysteresis band (78C > 80 - 3): stays in warning without spamming.
	s3 := makeSnap(78, 1100)
	if alerts := eng.Evaluate(s3, base.Add(8*time.Second)); len(alerts) != 0 || s3.OverallStatus != "warning" {
		t.Fatalf("expected sustained warning inside hysteresis without spam, got alerts=%+v overall=%s", alerts, s3.OverallStatus)
	}

	// 4. Escalate immediately to critical (93C) even within cooldown!
	s4 := makeSnap(93, 1100)
	alerts = eng.Evaluate(s4, base.Add(12*time.Second))
	if len(alerts) != 1 || alerts[0].Event != "sensor_temp_critical" || s4.OverallStatus != "critical" {
		t.Fatalf("expected immediate escalation to critical, got alerts=%+v overall=%s", alerts, s4.OverallStatus)
	}

	// 5. Cool below hysteresis (76C <= 77C): triggers recovery.
	s5 := makeSnap(76, 1100)
	alerts = eng.Evaluate(s5, base.Add(20*time.Second))
	if len(alerts) != 1 || alerts[0].Event != "sensor_temp_recovered" || s5.OverallStatus != "normal" {
		t.Fatalf("expected recovery alert, got alerts=%+v overall=%s", alerts, s5.OverallStatus)
	}

	// 6. Fan stops (0 RPM after previously spinning): triggers fan_stopped.
	s6 := makeSnap(55, 0)
	alerts = eng.Evaluate(s6, base.Add(24*time.Second))
	if len(alerts) != 1 || alerts[0].Event != "fan_stopped" || s6.OverallStatus != "critical" {
		t.Fatalf("expected fan_stopped alert, got alerts=%+v overall=%s", alerts, s6.OverallStatus)
	}
}

func TestSensorAlarmEngineRapidOscillationRespectsCooldown(t *testing.T) {
	eng := NewSensorAlarmEngine()
	cfg := DefaultSensorAlarmSettings()
	cfg.CooldownSec = 300
	cfg.HysteresisC = 3.0
	eng.UpdateSettings(cfg)

	base := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	makeSnap := func(cpuC float64) *SensorsSnapshot {
		return &SensorsSnapshot{
			OverallStatus: "normal",
			Temperatures: []SensorReading{
				{ID: "hwmon:coretemp:temp1", Name: "CPU Package", Category: "cpu", Unit: "C", Value: cpuC, HasNumeric: true, Status: "normal"},
			},
		}
	}

	// First warning fires immediately.
	if alerts := eng.Evaluate(makeSnap(84), base); len(alerts) != 1 || alerts[0].Event != "sensor_temp_warning" {
		t.Fatalf("expected initial warning, got %+v", alerts)
	}
	// Recover below hysteresis (75C): emits recovery for the notified episode.
	if alerts := eng.Evaluate(makeSnap(75), base.Add(8*time.Second)); len(alerts) != 1 || alerts[0].Event != "sensor_temp_recovered" {
		t.Fatalf("expected recovery for notified episode, got %+v", alerts)
	}
	// Rapid re-trigger 4s later within 300s cooldown must NOT emit another warning or recovery.
	if alerts := eng.Evaluate(makeSnap(85), base.Add(12*time.Second)); len(alerts) != 0 {
		t.Fatalf("expected cooldown suppression on rapid re-trigger, got %+v", alerts)
	}
	if alerts := eng.Evaluate(makeSnap(74), base.Add(16*time.Second)); len(alerts) != 0 {
		t.Fatalf("expected no recovery for suppressed episode, got %+v", alerts)
	}
	// Escalation to critical still fires immediately even inside cooldown.
	if alerts := eng.Evaluate(makeSnap(95), base.Add(20*time.Second)); len(alerts) != 1 || alerts[0].Event != "sensor_temp_critical" {
		t.Fatalf("expected immediate critical escalation, got %+v", alerts)
	}
	// After 300s cooldown elapses, warning may notify again.
	if alerts := eng.Evaluate(makeSnap(74), base.Add(24*time.Second)); len(alerts) != 1 || alerts[0].Event != "sensor_temp_recovered" {
		t.Fatalf("expected recovery after critical episode, got %+v", alerts)
	}
	if alerts := eng.Evaluate(makeSnap(83), base.Add(330*time.Second)); len(alerts) != 1 || alerts[0].Event != "sensor_temp_warning" {
		t.Fatalf("expected warning after cooldown elapsed, got %+v", alerts)
	}
}
