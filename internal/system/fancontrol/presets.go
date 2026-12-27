// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"strings"

	"github.com/puqcloud/puq-nas/internal/system"
)

// BuildPreset generates a complete FanControlConfig for a named preset using detected channels & sensors.
func BuildPreset(presetName string, caps BackendCapabilities, snap system.SensorsSnapshot) FanControlConfig {
	cfg := DefaultConfig()
	name := strings.ToLower(strings.TrimSpace(presetName))
	if name == "hardware_auto" || name == "auto" {
		cfg.Enabled = false
		return cfg
	}

	var minPWM, maxPWM, holdDown, rampUp, rampDown int
	var cpuStart, cpuMid, cpuHigh, diskStart, diskHigh float64
	switch name {
	case "balanced":
		minPWM, maxPWM = 20, 90
		holdDown, rampUp, rampDown = 35, 6, 3
		cpuStart, cpuMid, cpuHigh = 50, 65, 78
		diskStart, diskHigh = 42, 54
	case "cool", "rack":
		minPWM, maxPWM = 35, 100
		holdDown, rampUp, rampDown = 25, 10, 4
		cpuStart, cpuMid, cpuHigh = 42, 58, 72
		diskStart, diskHigh = 38, 50
	default: // "quiet", "whisper_quiet", "office"
		minPWM, maxPWM = 12, 78
		holdDown, rampUp, rampDown = 45, 4, 2
		cpuStart, cpuMid, cpuHigh = 56, 67, 79
		diskStart, diskHigh = 45, 57
	}

	cfg.Enabled = caps.Controllable

	var controllableFans []string
	for _, ch := range caps.Channels {
		if ch.Controllable {
			controllableFans = append(controllableFans, ch.ID)
		}
	}

	cpuSensorID, fallbackCPUID := pickBestCPUSensor(snap)
	rules := make([]ZoneHeatRule, 0, 3)
	if cpuSensorID != "" {
		rules = append(rules, ZoneHeatRule{
			ID:               "r-cpu",
			Label:            "CPU",
			SourceType:       "sensor",
			SensorID:         cpuSensorID,
			FallbackSensorID: fallbackCPUID,
			SmoothingSamples: 4,
			Points: []CurvePoint{
				{Value: cpuStart, PWM: minPWM},
				{Value: cpuMid, PWM: minPWM + (maxPWM-minPWM)/3},
				{Value: cpuHigh, PWM: maxPWM},
			},
		})
	}
	hasDrives := false
	for _, t := range snap.Temperatures {
		if t.Category == "drive" {
			hasDrives = true
			break
		}
	}
	if hasDrives {
		rules = append(rules, ZoneHeatRule{
			ID:               "r-drives",
			Label:            "Internal Drives",
			SourceType:       "all_internal_disks_max",
			SmoothingSamples: 1,
			Points: []CurvePoint{
				{Value: diskStart, PWM: minPWM},
				{Value: (diskStart + diskHigh) / 2, PWM: minPWM + (maxPWM-minPWM)/2},
				{Value: diskHigh, PWM: maxPWM},
			},
		})
	}
	if len(rules) == 0 && len(snap.Temperatures) > 0 {
		rules = append(rules, ZoneHeatRule{
			ID:               "r-sys",
			Label:            snap.Temperatures[0].Name,
			SourceType:       "sensor",
			SensorID:         snap.Temperatures[0].ID,
			SmoothingSamples: 4,
			Points: []CurvePoint{
				{Value: cpuStart, PWM: minPWM},
				{Value: cpuHigh, PWM: maxPWM},
			},
		})
	}

	cfg.Zones = []CoolingZone{
		{
			ID:                 "zone-1",
			Name:               "Zone 1 - Primary Airflow",
			Mode:               "curve",
			FixedPWM:           minPWM + 10,
			Fans:               controllableFans,
			MinPWM:             minPWM,
			MaxPWM:             maxPWM,
			MinStepPct:         2,
			HoldDownSec:        holdDown,
			RampUpPctPerTick:   rampUp,
			RampDownPctPerTick: rampDown,
			Rules:              rules,
		},
	}
	return NormalizeConfig(cfg)
}

func pickBestCPUSensor(snap system.SensorsSnapshot) (primary, fallback string) {
	var ipmiCPU string
	bestRank := -1
	bestVal := -1e9
	bestID := ""
	for _, t := range snap.Temperatures {
		if t.Category != "cpu" {
			continue
		}
		if t.Source == "ipmi" {
			if ipmiCPU == "" {
				ipmiCPU = t.ID
			}
			continue
		}
		if t.Source != "hwmon" {
			continue
		}
		low := strings.ToLower(t.Name)
		rank := 0
		switch {
		case strings.Contains(low, "package"):
			rank = 3
		case strings.Contains(low, "tctl") || strings.Contains(low, "tdie"):
			rank = 2
		case !strings.Contains(low, "core "):
			rank = 1
		default:
			rank = 0
		}
		val := -1e9
		if t.HasNumeric {
			val = t.Value
		}
		if rank > bestRank || (rank == bestRank && val > bestVal) {
			bestRank = rank
			bestVal = val
			bestID = t.ID
		}
	}
	if bestID != "" {
		return bestID, ipmiCPU
	}
	return ipmiCPU, ""
}
