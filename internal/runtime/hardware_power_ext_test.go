// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtendedHardwarePowerNormalizationScheduleAndNUT(t *testing.T) {
	cfg := DefaultHardwarePowerConfig()
	cfg.PowerRecoveryMode = "always_on"
	cfg.Beep = BeepConfig{StorageDegraded: true, ThermalCritical: true, UPSOnBattery: true}
	cfg.PowerSchedule = []PowerScheduleRule{
		{ID: "wake-1", Enabled: true, Action: "startup", Days: []int{1, 3, 5}, Hour: 8, Minute: 30, CheckCriticalTasks: true},
		{ID: "shut-1", Enabled: true, Action: "shutdown", Days: []int{0}, Hour: 23, Minute: 0, CheckCriticalTasks: true},
	}
	cfg.UPS = UPSConfig{
		Enabled:              true,
		Mode:                 "usb_local",
		UPSName:              "rackups",
		SafeModePolicy:       "time",
		SafeModeWaitSec:      180,
		NetworkServerEnabled: true,
	}

	norm, err := normalizeHardwarePowerConfigWithSysRoot(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("normalizeHardwarePowerConfigWithSysRoot: %v", err)
	}
	if norm.PowerRecoveryMode != "always_on" || len(norm.PowerSchedule) != 2 || !norm.UPS.Enabled {
		t.Fatalf("unexpected normalized config: %+v", norm)
	}

	// ComputeNextStartupWake from Monday 08:00 -> Monday 08:30
	mon := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC) // Monday
	wake, ok := ComputeNextStartupWake(norm.PowerSchedule, mon)
	if !ok || wake.Weekday() != time.Monday || wake.Hour() != 8 || wake.Minute() != 30 {
		t.Fatalf("unexpected next wake: ok=%v wake=%v", ok, wake)
	}

	// RenderNUTConfigs writes ups.conf, upsd.conf, upsmon.conf with 0600
	nutDir := filepath.Join(t.TempDir(), "nut")
	if err := RenderNUTConfigs(norm.UPS, nutDir); err != nil {
		t.Fatalf("RenderNUTConfigs: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(nutDir, "ups.conf"))
	if err != nil || !strings.Contains(string(raw), "[rackups]") {
		t.Fatalf("unexpected ups.conf: %q err=%v", string(raw), err)
	}
}
