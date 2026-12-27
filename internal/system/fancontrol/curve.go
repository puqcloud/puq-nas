// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/puqcloud/puq-nas/internal/system"
)

// NormalizeConfig clamps all intervals, PWM bounds, smoothing parameters, and sorts curve points.
func NormalizeConfig(in FanControlConfig) FanControlConfig {
	out := in
	switch strings.ToLower(strings.TrimSpace(out.Backend)) {
	case "hwmon-pwm", "ipmi-dell", "ipmi-supermicro", "ipmi-asrock":
		out.Backend = strings.ToLower(strings.TrimSpace(out.Backend))
	default:
		out.Backend = "auto"
	}
	if out.PollIntervalSec < 2 {
		out.PollIntervalSec = 2
	} else if out.PollIntervalSec > 30 {
		out.PollIntervalSec = 30
	}
	if out.DiskPollIntervalSec < 15 {
		out.DiskPollIntervalSec = 15
	} else if out.DiskPollIntervalSec > 300 {
		out.DiskPollIntervalSec = 300
	}

	defFS := DefaultFailSafeConfig()
	if out.FailSafe.Action != "full_100" {
		out.FailSafe.Action = "hardware_auto"
	}
	if out.FailSafe.MaxReadFailures < 1 || out.FailSafe.MaxReadFailures > 20 {
		out.FailSafe.MaxReadFailures = defFS.MaxReadFailures
	}
	if out.FailSafe.CPUAvgCritC <= 0 {
		out.FailSafe.CPUAvgCritC = defFS.CPUAvgCritC
	}
	if out.FailSafe.CPURawCritC <= 0 {
		out.FailSafe.CPURawCritC = defFS.CPURawCritC
	}
	cpuMinCrit := out.FailSafe.CPUAvgCritC
	if out.FailSafe.CPURawCritC < cpuMinCrit {
		cpuMinCrit = out.FailSafe.CPURawCritC
	}
	if out.FailSafe.CPURecoveryC <= 0 || out.FailSafe.CPURecoveryC >= cpuMinCrit {
		out.FailSafe.CPURecoveryC = cpuMinCrit - 5
		if out.FailSafe.CPURecoveryC < 20 {
			out.FailSafe.CPURecoveryC = cpuMinCrit - 1
		}
	}
	if out.FailSafe.InletCritC <= 0 {
		out.FailSafe.InletCritC = defFS.InletCritC
	}
	if out.FailSafe.InletRecoveryC <= 0 || out.FailSafe.InletRecoveryC >= out.FailSafe.InletCritC {
		out.FailSafe.InletRecoveryC = out.FailSafe.InletCritC - 5
	}
	if out.FailSafe.DiskCritC <= 0 {
		out.FailSafe.DiskCritC = defFS.DiskCritC
	}
	if out.FailSafe.DiskRecoveryC <= 0 || out.FailSafe.DiskRecoveryC >= out.FailSafe.DiskCritC {
		out.FailSafe.DiskRecoveryC = out.FailSafe.DiskCritC - 8
	}
	if out.FailSafe.GPUCritC <= 0 {
		out.FailSafe.GPUCritC = defFS.GPUCritC
	}
	if out.FailSafe.GPURecoveryC <= 0 || out.FailSafe.GPURecoveryC >= out.FailSafe.GPUCritC {
		out.FailSafe.GPURecoveryC = out.FailSafe.GPUCritC - 10
	}

	if out.Zones == nil {
		out.Zones = []CoolingZone{}
	}
	zones := make([]CoolingZone, 0, len(out.Zones))
	for zi, z := range out.Zones {
		if strings.TrimSpace(z.ID) == "" {
			z.ID = fmt.Sprintf("zone-%d", zi+1)
		}
		if strings.TrimSpace(z.Name) == "" {
			z.Name = fmt.Sprintf("Zone %d", zi+1)
		}
		switch z.Mode {
		case "curve", "fixed", "auto":
		default:
			z.Mode = "curve"
		}
		z.FixedPWM = clampPWM(z.FixedPWM)
		z.MinPWM = clampPWM(z.MinPWM)
		z.MaxPWM = clampPWM(z.MaxPWM)
		if z.MaxPWM < 10 {
			z.MaxPWM = 100
		}
		if z.MinPWM > z.MaxPWM {
			z.MinPWM = z.MaxPWM
		}
		if z.MinStepPct < 0 {
			z.MinStepPct = 0
		} else if z.MinStepPct > 15 {
			z.MinStepPct = 15
		}
		if z.HoldDownSec < 0 {
			z.HoldDownSec = 0
		} else if z.HoldDownSec > 300 {
			z.HoldDownSec = 300
		}
		if z.RampUpPctPerTick < 0 {
			z.RampUpPctPerTick = 0
		} else if z.RampUpPctPerTick > 100 {
			z.RampUpPctPerTick = 100
		}
		if z.RampDownPctPerTick < 0 {
			z.RampDownPctPerTick = 0
		} else if z.RampDownPctPerTick > 100 {
			z.RampDownPctPerTick = 100
		}
		if z.Fans == nil {
			z.Fans = []string{}
		}
		if z.Rules == nil {
			z.Rules = []ZoneHeatRule{}
		}
		for ri := range z.Rules {
			r := &z.Rules[ri]
			if strings.TrimSpace(r.ID) == "" {
				r.ID = fmt.Sprintf("rule-%d-%d", zi+1, ri+1)
			}
			if strings.TrimSpace(r.Label) == "" {
				r.Label = fmt.Sprintf("Rule %d", ri+1)
			}
			switch r.SourceType {
			case "sensor", "disk_group_max", "all_internal_disks_max", "all_gpus_max":
			default:
				r.SourceType = "sensor"
			}
			if r.SmoothingSamples < 1 {
				r.SmoothingSamples = 1
			} else if r.SmoothingSamples > 30 {
				r.SmoothingSamples = 30
			}
			if r.DiskIDs == nil {
				r.DiskIDs = []string{}
			}
			if len(r.Points) == 0 {
				r.Points = []CurvePoint{{Value: 40, PWM: z.MinPWM}, {Value: 75, PWM: z.MaxPWM}}
			}
			sort.SliceStable(r.Points, func(i, j int) bool {
				return r.Points[i].Value < r.Points[j].Value
			})
			for pi := range r.Points {
				r.Points[pi].PWM = clampPWM(r.Points[pi].PWM)
			}
		}
		zones = append(zones, z)
	}
	out.Zones = zones
	return out
}

// EvalCurve interpolates a piecewise-linear fan curve at input value.
func EvalCurve(points []CurvePoint, val float64) int {
	if len(points) == 0 {
		return 0
	}
	if val <= points[0].Value {
		return clampPWM(points[0].PWM)
	}
	last := points[len(points)-1]
	if val >= last.Value {
		return clampPWM(last.PWM)
	}
	for i := 1; i < len(points); i++ {
		p0 := points[i-1]
		p1 := points[i]
		if val <= p1.Value {
			span := p1.Value - p0.Value
			if span <= 0.0001 {
				return clampPWM(p1.PWM)
			}
			ratio := (val - p0.Value) / span
			pwm := float64(p0.PWM) + ratio*float64(p1.PWM-p0.PWM)
			return clampPWM(int(math.Round(pwm)))
		}
	}
	return clampPWM(last.PWM)
}

func clampPWM(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// IndexReadings builds lookup maps for sensors and disk aliases from a SensorsSnapshot.
func IndexReadings(snap system.SensorsSnapshot) (byID map[string]system.SensorReading, allTemps []system.SensorReading) {
	byID = make(map[string]system.SensorReading, len(snap.Temperatures)+len(snap.Power)+len(snap.Fans))
	for _, r := range snap.Temperatures {
		byID[r.ID] = r
		for _, alias := range r.DiskAliases {
			if alias != "" {
				if _, exists := byID[alias]; !exists {
					byID[alias] = r
				}
			}
		}
	}
	for _, r := range snap.Power {
		byID[r.ID] = r
	}
	for _, r := range snap.Fans {
		byID[r.ID] = r
	}
	return byID, snap.Temperatures
}

// ResolveRuleInput finds the current raw reading for a ZoneHeatRule.
func ResolveRuleInput(rule ZoneHeatRule, byID map[string]system.SensorReading, allTemps []system.SensorReading, virtual map[string]float64) (rawVal float64, unit string, resolvedID string, hasVal bool, standbyOnly bool) {
	switch rule.SourceType {
	case "sensor":
		if virtual != nil {
			if v, ok := virtual[rule.SensorID]; ok {
				return v, guessUnitFromID(rule.SensorID), rule.SensorID, true, false
			}
			if rule.FallbackSensorID != "" {
				if v, ok := virtual[rule.FallbackSensorID]; ok {
					return v, guessUnitFromID(rule.FallbackSensorID), rule.FallbackSensorID, true, false
				}
			}
		}
		if r, ok := byID[rule.SensorID]; ok && r.HasNumeric && !r.Standby {
			return r.Value, r.Unit, r.ID, true, false
		}
		if rule.FallbackSensorID != "" {
			if r, ok := byID[rule.FallbackSensorID]; ok && r.HasNumeric && !r.Standby {
				return r.Value, r.Unit, r.ID, true, false
			}
		}
		if r, ok := byID[rule.SensorID]; ok && r.Standby {
			return 0, r.Unit, r.ID, false, true
		}
		return 0, "C", "", false, false

	case "disk_group_max":
		var maxV float64
		found := false
		sawStandby := false
		bestID := ""
		for _, did := range rule.DiskIDs {
			if virtual != nil {
				if v, ok := virtual[did]; ok {
					if !found || v > maxV {
						maxV = v
						bestID = did
						found = true
					}
					continue
				}
				if v, ok := virtual["disk:"+did]; ok {
					if !found || v > maxV {
						maxV = v
						bestID = "disk:" + did
						found = true
					}
					continue
				}
			}
			r, ok := byID[did]
			if !ok {
				r, ok = byID["disk:"+did]
			}
			if !ok {
				continue
			}
			if r.Standby {
				sawStandby = true
				continue
			}
			if r.HasNumeric && (!found || r.Value > maxV) {
				maxV = r.Value
				bestID = r.ID
				found = true
			}
		}
		return maxV, "C", bestID, found, !found && sawStandby

	case "all_internal_disks_max":
		if virtual != nil {
			if v, ok := virtual["group:all_internal_disks"]; ok {
				return v, "C", "group:all_internal_disks", true, false
			}
		}
		var maxV float64
		found := false
		sawStandby := false
		bestID := ""
		for _, r := range allTemps {
			if r.Category != "drive" {
				continue
			}
			if r.Standby {
				sawStandby = true
				continue
			}
			if r.HasNumeric && (!found || r.Value > maxV) {
				maxV = r.Value
				bestID = r.ID
				found = true
			}
		}
		return maxV, "C", bestID, found, !found && sawStandby

	case "all_gpus_max":
		if virtual != nil {
			if v, ok := virtual["group:all_gpus"]; ok {
				return v, "C", "group:all_gpus", true, false
			}
		}
		var maxV float64
		found := false
		bestID := ""
		for _, r := range allTemps {
			if r.Category != "gpu" || !r.HasNumeric {
				continue
			}
			if !found || r.Value > maxV {
				maxV = r.Value
				bestID = r.ID
				found = true
			}
		}
		return maxV, "C", bestID, found, false
	}
	return 0, "C", "", false, false
}

func guessUnitFromID(id string) string {
	low := strings.ToLower(id)
	if strings.Contains(low, "power") || strings.Contains(low, "pwr") || strings.Contains(low, "watt") {
		return "W"
	}
	return "C"
}

func formatReason(label string, val float64, unit string) string {
	if unit == "" {
		unit = "C"
	}
	if unit == "C" {
		return fmt.Sprintf("%s (%.1f°C)", label, val)
	}
	return fmt.Sprintf("%s (%.1f%s)", label, val, unit)
}
