// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestEvalCurve(t *testing.T) {
	pts := []CurvePoint{
		{Value: 40, PWM: 15},
		{Value: 60, PWM: 45},
		{Value: 80, PWM: 95},
	}
	if got := EvalCurve(pts, 30); got != 15 {
		t.Fatalf("below floor expected 15, got %d", got)
	}
	if got := EvalCurve(pts, 50); got != 30 {
		t.Fatalf("midpoint expected 30, got %d", got)
	}
	if got := EvalCurve(pts, 90); got != 95 {
		t.Fatalf("above ceiling expected 95, got %d", got)
	}
}

func TestAcousticSmootherAntiSawtooth(t *testing.T) {
	sm := NewZoneAcousticSmoother()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// Initial step seeds at 20%.
	p, held, _ := sm.Step(20, 10, 80, 2, 40, 4, 2, now)
	if p != 20 || held != 20 {
		t.Fatalf("expected initial 20/20, got %d/%d", p, held)
	}

	// Spike target to 40%: heldTarget jumps to 40% immediately, applied ramps +4%/tick -> 24%.
	p, held, _ = sm.Step(40, 10, 80, 2, 40, 4, 2, now.Add(4*time.Second))
	if held != 40 || p != 24 {
		t.Fatalf("expected ramp up to 24 toward 40, got applied=%d held=%d", p, held)
	}

	// Target drops back to 15% after 8s: hold-down (40s) prevents dropping heldTarget!
	p, held, rem := sm.Step(15, 10, 80, 2, 40, 4, 2, now.Add(12*time.Second))
	if held != 40 || rem <= 0 || p != 28 {
		t.Fatalf("expected hold-down keeping held=40 (rem=%d) and ramping toward it (%d)", rem, p)
	}

	// After hold-down expires (+45s), heldTarget drops to 15% and applied ramps down gently -2%/tick.
	p2, held2, _ := sm.Step(15, 10, 80, 2, 40, 4, 2, now.Add(50*time.Second))
	if held2 != 15 || p2 != 26 {
		t.Fatalf("expected gradual ramp down 28 -> 26 toward 15, got applied=%d held=%d", p2, held2)
	}
}

func TestControllerHwmonManualFailSafeAndStopRestore(t *testing.T) {
	tmp := t.TempDir()
	sysRoot := filepath.Join(tmp, "sys")
	devRoot := filepath.Join(tmp, "dev")
	hw := filepath.Join(sysRoot, "class", "hwmon", "hwmon0")
	_ = os.MkdirAll(hw, 0o755)
	_ = os.MkdirAll(devRoot, 0o755)
	_ = os.WriteFile(filepath.Join(hw, "name"), []byte("nct6775\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw, "pwm1"), []byte("64\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw, "pwm1_enable"), []byte("2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw, "fan1_input"), []byte("900\n"), 0o644)

	var notified []string
	cfg := FanControlConfig{
		Enabled:             true,
		Backend:             "hwmon-pwm",
		PollIntervalSec:     4,
		DiskPollIntervalSec: 60,
		FailSafe:            DefaultFailSafeConfig(),
		Zones: []CoolingZone{
			{
				ID:                 "z1",
				Name:               "Zone 1",
				Mode:               "curve",
				Fans:               []string{"hwmon:nct6775:pwm1"},
				MinPWM:             15,
				MaxPWM:             85,
				MinStepPct:         0,
				HoldDownSec:        10,
				RampUpPctPerTick:   0,
				RampDownPctPerTick: 0,
				Rules: []ZoneHeatRule{
					{
						ID:               "r1",
						Label:            "CPU",
						SourceType:       "sensor",
						SensorID:         "hwmon:coretemp:temp1",
						SmoothingSamples: 1,
						Points:           []CurvePoint{{Value: 40, PWM: 20}, {Value: 80, PWM: 80}},
					},
				},
			},
		},
	}

	ctrl := NewController(context.Background(), cfg, DetectOptions{SysRoot: sysRoot, DevRoot: devRoot}, func(_, ev, _, _, _ string) {
		notified = append(notified, ev)
	})

	now := time.Now()
	snapNormal := system.SensorsSnapshot{
		Temperatures: []system.SensorReading{
			{ID: "hwmon:coretemp:temp1", Name: "CPU", Category: "cpu", Unit: "C", Value: 60, HasNumeric: true},
		},
	}
	st := ctrl.Step(context.Background(), snapNormal, now)
	if st.State != StateManual || len(st.Zones) != 1 || st.Zones[0].CurrentPWM != 50 {
		t.Fatalf("expected MANUAL at 50%%, got %+v", st)
	}
	if en := strings.TrimSpace(readTrimmed(filepath.Join(hw, "pwm1_enable"))); en != "1" {
		t.Fatalf("expected pwm1_enable=1 in manual mode, got %q", en)
	}

	// Critical CPU peak >= 85C triggers FAILSAFE and restores pwm1_enable=2.
	snapCrit := system.SensorsSnapshot{
		Temperatures: []system.SensorReading{
			{ID: "hwmon:coretemp:temp1", Name: "CPU", Category: "cpu", Unit: "C", Value: 86, HasNumeric: true},
		},
	}
	st = ctrl.Step(context.Background(), snapCrit, now.Add(4*time.Second))
	if st.State != StateFailSafe {
		t.Fatalf("expected FAILSAFE state, got %s", st.State)
	}
	if en := strings.TrimSpace(readTrimmed(filepath.Join(hw, "pwm1_enable"))); en != "2" {
		t.Fatalf("expected pwm1_enable restored to 2 on failsafe, got %q", en)
	}
	if len(notified) != 1 || notified[0] != "fan_failsafe_triggered" {
		t.Fatalf("expected fan_failsafe_triggered notification, got %+v", notified)
	}

	// Hysteresis: 74C is still > 70C recovery, stays in FAILSAFE.
	st = ctrl.Step(context.Background(), system.SensorsSnapshot{
		Temperatures: []system.SensorReading{{ID: "hwmon:coretemp:temp1", Name: "CPU", Category: "cpu", Unit: "C", Value: 74, HasNumeric: true}},
	}, now.Add(8*time.Second))
	if st.State != StateFailSafe {
		t.Fatalf("expected FAILSAFE to hold above recovery 70C, got %s", st.State)
	}

	// Cool to 65C <= 70C: resumes MANUAL.
	st = ctrl.Step(context.Background(), system.SensorsSnapshot{
		Temperatures: []system.SensorReading{{ID: "hwmon:coretemp:temp1", Name: "CPU", Category: "cpu", Unit: "C", Value: 65, HasNumeric: true}},
	}, now.Add(12*time.Second))
	if st.State != StateManual {
		t.Fatalf("expected recovery to MANUAL at 65C, got %s", st.State)
	}

	// Stop() restores hardware AUTO.
	ctrl.Stop(context.Background())
	if en := strings.TrimSpace(readTrimmed(filepath.Join(hw, "pwm1_enable"))); en != "2" {
		t.Fatalf("expected pwm1_enable=2 after Stop(), got %q", en)
	}
}
