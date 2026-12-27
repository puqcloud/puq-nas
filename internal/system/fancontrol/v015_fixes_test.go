// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestPickBestCPUSensorPrefersPackageOverCore0(t *testing.T) {
	snap := system.SensorsSnapshot{
		Temperatures: []system.SensorReading{
			{ID: "hwmon:coretemp:temp2", Name: "Core 0", Category: "cpu", Source: "hwmon", HasNumeric: true, Value: 77},
			{ID: "hwmon:coretemp:temp3", Name: "Core 1", Category: "cpu", Source: "hwmon", HasNumeric: true, Value: 88},
			{ID: "hwmon:coretemp:temp1", Name: "Package id 0", Category: "cpu", Source: "hwmon", HasNumeric: true, Value: 94},
		},
	}
	primary, _ := pickBestCPUSensor(snap)
	if primary != "hwmon:coretemp:temp1" {
		t.Fatalf("expected Package id 0 (hwmon:coretemp:temp1), got %q", primary)
	}
}

func TestMatchFanRPMsHWMonAndIPMI(t *testing.T) {
	fans := []system.SensorReading{
		{ID: "hwmon:nct6775:fan1", Unit: "RPM", HasNumeric: true, Value: 1200},
		{ID: "ipmi:fan:fan1a", Unit: "RPM", HasNumeric: true, Value: 3600},
	}
	hw := MatchFanRPMs("hwmon:nct6775:pwm1", fans)
	if hw["hwmon:nct6775:fan1"] != 1200 {
		t.Fatalf("expected hwmon fan1=1200, got %+v", hw)
	}
	ipmi := MatchFanRPMs("ipmi-dell:0xff", fans)
	if ipmi["ipmi:fan:fan1a"] != 3600 {
		t.Fatalf("expected ipmi fan1a=3600, got %+v", ipmi)
	}
}

func TestFailSafeRecoveryChecksPeakCoreAndClampsBounds(t *testing.T) {
	norm := NormalizeConfig(FanControlConfig{
		FailSafe: FailSafeConfig{
			CPUAvgCritC:  90,
			CPURawCritC:  85,
			CPURecoveryC: 88,
		},
	})
	if norm.FailSafe.CPURecoveryC >= norm.FailSafe.CPURawCritC {
		t.Fatalf("expected CPURecoveryC < CPURawCritC (85), got %.1f", norm.FailSafe.CPURecoveryC)
	}

	fs := FailSafeConfig{
		CPUAvgCritC:  90,
		CPURawCritC:  85,
		CPURecoveryC: 75,
	}
	hotCoreSnap := system.SensorsSnapshot{
		Temperatures: []system.SensorReading{
			{ID: "c0", Name: "Core 0", Category: "cpu", HasNumeric: true, Value: 50},
			{ID: "c1", Name: "Core 1", Category: "cpu", HasNumeric: true, Value: 82},
		},
	}
	if isRecoveredFromFailSafe(fs, hotCoreSnap) {
		t.Fatalf("should not recover from failsafe while Core 1 (82C) > CPURecoveryC (75C)")
	}
}

func TestFormatPlatformVendorProduct(t *testing.T) {
	if got := formatPlatformVendorProduct("HP", "HP ZBook 15 G5"); got != "HP ZBook 15 G5" {
		t.Fatalf("expected deduplicated HP ZBook 15 G5, got %q", got)
	}
	if got := formatPlatformVendorProduct("Dell Inc.", "PowerEdge R730"); got != "Dell Inc. PowerEdge R730" {
		t.Fatalf("expected Dell Inc. PowerEdge R730, got %q", got)
	}
}
