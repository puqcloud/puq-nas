// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

// Controller manages zone-based cooling, acoustic smoothing, fan identification, and Fail-Safe transitions.
type Controller struct {
	mu      sync.Mutex
	cfg     FanControlConfig
	backend ActuatorBackend
	detect  DetectOptions

	state         ControllerState
	manualEntered bool
	failReason    string
	readFailures  int
	lastAppliedAt time.Time
	lastErr       string

	identifyChannelID string
	identifyPWM       int
	identifyUntil     time.Time

	smoothers     map[string]*ZoneAcousticSmoother
	lastZoneStats []ZoneRuntimeStatus
	lastFans      []system.SensorReading
	lastPWMs      map[string]int
	onNotify      func(category, event, severity, title, detail string)
	onPWMChanged  func()
}

// SetOnPWMChanged registers a callback invoked whenever actuator PWM changes so sensor collectors can refresh RPMs.
func (c *Controller) SetOnPWMChanged(fn func()) {
	c.mu.Lock()
	c.onPWMChanged = fn
	c.mu.Unlock()
}

// NewController constructs a Controller with initial config and hardware backend detection.
func NewController(ctx context.Context, cfg FanControlConfig, detectOpts DetectOptions, onNotify func(category, event, severity, title, detail string)) *Controller {
	norm := NormalizeConfig(cfg)
	backend := DetectBackend(ctx, norm.Backend, detectOpts)
	return &Controller{
		cfg:       norm,
		backend:   backend,
		detect:    detectOpts,
		state:     StateAuto,
		smoothers: make(map[string]*ZoneAcousticSmoother),
		onNotify:  onNotify,
	}
}

// Capabilities returns detected platform & channel capabilities.
func (c *Controller) Capabilities() BackendCapabilities {
	c.mu.Lock()
	b := c.backend
	fans := append([]system.SensorReading(nil), c.lastFans...)
	c.mu.Unlock()
	caps := b.Capabilities()
	if len(fans) > 0 {
		for i := range caps.Channels {
			rpms := MatchFanRPMs(caps.Channels[i].ID, fans)
			for _, rpm := range rpms {
				v := rpm
				caps.Channels[i].CurrentRPM = &v
				break
			}
		}
	}
	return caps
}

// RefreshCapabilities re-probes the hardware backend.
func (c *Controller) RefreshCapabilities(ctx context.Context) BackendCapabilities {
	c.mu.Lock()
	pref := c.cfg.Backend
	detect := c.detect
	c.mu.Unlock()
	b := DetectBackend(ctx, pref, detect)
	c.mu.Lock()
	c.backend = b
	c.mu.Unlock()
	return b.Capabilities()
}

// Config returns a copy of current FanControlConfig.
func (c *Controller) Config() FanControlConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return NormalizeConfig(c.cfg)
}

// ApplyConfig updates config with hot-reload; if disabled, restores Hardware AUTO immediately.
func (c *Controller) ApplyConfig(ctx context.Context, next FanControlConfig) ControllerStatus {
	norm := NormalizeConfig(next)
	c.mu.Lock()
	prevBackend := c.cfg.Backend
	wasManual := c.manualEntered
	c.cfg = norm
	for _, s := range c.smoothers {
		s.Reset()
	}
	if norm.Backend != prevBackend {
		c.backend = DetectBackend(ctx, norm.Backend, c.detect)
		wasManual = false
		c.manualEntered = false
	}
	b := c.backend
	c.mu.Unlock()

	if !norm.Enabled || !b.Capabilities().Controllable {
		if wasManual {
			_ = b.RestoreAuto(ctx)
		}
		c.mu.Lock()
		c.manualEntered = false
		c.state = StateAuto
		c.failReason = ""
		c.readFailures = 0
		c.mu.Unlock()
	}
	return c.Status()
}

// StartIdentify briefly spins one channel at pwmPct (60..80%) for durationSec (5..15s).
func (c *Controller) StartIdentify(ctx context.Context, channelID string, pwmPct, durationSec int) error {
	if pwmPct < 40 {
		pwmPct = 70
	} else if pwmPct > 100 {
		pwmPct = 100
	}
	if durationSec < 3 {
		durationSec = 8
	} else if durationSec > 20 {
		durationSec = 20
	}

	c.mu.Lock()
	b := c.backend
	if !b.Capabilities().Controllable {
		c.mu.Unlock()
		return fmt.Errorf("hardware fan control is read-only (%s)", b.Capabilities().Reason)
	}
	c.identifyChannelID = channelID
	c.identifyPWM = pwmPct
	c.identifyUntil = time.Now().Add(time.Duration(durationSec) * time.Second)
	c.state = StateIdentify
	needEnter := !c.manualEntered
	c.mu.Unlock()

	if needEnter {
		if err := b.EnterManual(ctx); err != nil {
			return err
		}
		c.mu.Lock()
		c.manualEntered = true
		c.mu.Unlock()
	}
	return b.SetChannelPWM(ctx, channelID, pwmPct)
}

// ResetFailSafe clears Fail-Safe / Manual state and returns hardware to AUTO.
func (c *Controller) ResetFailSafe(ctx context.Context) ControllerStatus {
	c.mu.Lock()
	b := c.backend
	c.cfg.Enabled = false
	c.manualEntered = false
	c.state = StateAuto
	c.failReason = ""
	c.readFailures = 0
	c.identifyChannelID = ""
	c.identifyUntil = time.Time{}
	c.lastErr = ""
	for _, s := range c.smoothers {
		s.Reset()
	}
	c.mu.Unlock()
	_ = b.RestoreAuto(ctx)
	return c.Status()
}

// Stop restores hardware AUTO before process shutdown.
func (c *Controller) Stop(ctx context.Context) {
	c.mu.Lock()
	b := c.backend
	wasActive := c.manualEntered || c.state == StateManual || c.state == StateIdentify
	c.manualEntered = false
	c.state = StateAuto
	c.mu.Unlock()
	if wasActive && b.Capabilities().Controllable {
		_ = b.RestoreAuto(ctx)
	}
}

// Status returns current live ControllerStatus.
func (c *Controller) Status() ControllerStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	caps := c.backend.Capabilities()
	rem := 0
	if !c.identifyUntil.IsZero() && time.Now().Before(c.identifyUntil) {
		rem = int(time.Until(c.identifyUntil).Seconds()) + 1
	}
	lastApplied := ""
	if !c.lastAppliedAt.IsZero() {
		lastApplied = c.lastAppliedAt.UTC().Format(time.RFC3339)
	}
	zones := make([]ZoneRuntimeStatus, len(c.lastZoneStats))
	copy(zones, c.lastZoneStats)
	return ControllerStatus{
		State:                   c.state,
		Enabled:                 c.cfg.Enabled,
		ActiveBackend:           caps.DetectedBackend,
		Controllable:            caps.Controllable,
		FailSafeReason:          c.failReason,
		ConsecutiveReadFailures: c.readFailures,
		IdentifyChannelID:       c.identifyChannelID,
		IdentifyRemainingSec:    rem,
		LastAppliedAt:           lastApplied,
		LastError:               c.lastErr,
		Zones:                   zones,
	}
}

// Step evaluates one control tick against snap (and writes PWM when active & controllable).
func (c *Controller) Step(ctx context.Context, snap system.SensorsSnapshot, now time.Time) ControllerStatus {
	c.mu.Lock()
	cfg := c.cfg
	b := c.backend
	caps := b.Capabilities()
	state := c.state
	idChan := c.identifyChannelID
	idPWM := c.identifyPWM
	idUntil := c.identifyUntil
	c.mu.Unlock()

	if now.IsZero() {
		now = time.Now()
	}

	byID, allTemps := IndexReadings(snap)

	c.mu.Lock()
	c.lastFans = append([]system.SensorReading(nil), snap.Fans...)
	if c.lastPWMs == nil {
		c.lastPWMs = make(map[string]int)
	}
	c.mu.Unlock()

	// Handle Identify expiration.
	if state == StateIdentify {
		if now.Before(idUntil) && idChan != "" && caps.Controllable {
			_ = b.SetChannelPWM(ctx, idChan, idPWM)
			return c.Status()
		}
		c.mu.Lock()
		c.identifyChannelID = ""
		c.identifyUntil = time.Time{}
		if cfg.Enabled && caps.Controllable {
			c.state = StateManual
		} else {
			c.state = StateAuto
			wasMan := c.manualEntered
			c.manualEntered = false
			c.mu.Unlock()
			if wasMan {
				_ = b.RestoreAuto(ctx)
			}
			return c.Status()
		}
		c.mu.Unlock()
	}

	// Compute dry zone evaluations even in AUTO mode so UI shows live active driver & operating dots.
	zoneStatuses := make([]ZoneRuntimeStatus, 0, len(cfg.Zones))
	for _, z := range cfg.Zones {
		c.mu.Lock()
		sm := c.smoothers[z.ID]
		if sm == nil {
			sm = NewZoneAcousticSmoother()
			c.smoothers[z.ID] = sm
		}
		c.mu.Unlock()

		zs := evaluateZone(z, sm, byID, allTemps, snap.Fans, nil, now)
		zoneStatuses = append(zoneStatuses, zs)
	}

	if !cfg.Enabled || !caps.Controllable {
		c.mu.Lock()
		c.state = StateAuto
		c.lastZoneStats = zoneStatuses
		c.mu.Unlock()
		return c.Status()
	}

	// Fail-Safe checks (raw critical thresholds + read failure count).
	if len(snap.Temperatures) == 0 {
		c.mu.Lock()
		c.readFailures++
		fails := c.readFailures
		c.mu.Unlock()
		if fails >= cfg.FailSafe.MaxReadFailures {
			c.triggerFailSafe(ctx, fmt.Sprintf("Sensor read failure (%d consecutive empty scans)", fails))
			return c.Status()
		}
	} else {
		c.mu.Lock()
		c.readFailures = 0
		c.mu.Unlock()
	}

	if tripReason := checkFailSafeCritical(cfg.FailSafe, snap); tripReason != "" {
		c.triggerFailSafe(ctx, tripReason)
		c.mu.Lock()
		c.lastZoneStats = zoneStatuses
		c.mu.Unlock()
		return c.Status()
	}

	// Recovery from FAILSAFE requires cooling below recovery thresholds.
	c.mu.Lock()
	inFailSafe := c.state == StateFailSafe
	c.mu.Unlock()
	if inFailSafe {
		if !isRecoveredFromFailSafe(cfg.FailSafe, snap) {
			c.mu.Lock()
			c.lastZoneStats = zoneStatuses
			c.mu.Unlock()
			return c.Status()
		}
		// Recovered! Reset smoothers cleanly and resume MANUAL.
		c.mu.Lock()
		for _, s := range c.smoothers {
			s.Reset()
		}
		c.state = StateManual
		c.failReason = ""
		c.mu.Unlock()
	}

	// Enter manual mode on BMC/hwmon if needed.
	c.mu.Lock()
	needEnter := !c.manualEntered
	c.mu.Unlock()
	if needEnter {
		if err := b.EnterManual(ctx); err != nil {
			c.triggerFailSafe(ctx, fmt.Sprintf("Failed to enter manual fan mode: %v", err))
			return c.Status()
		}
		c.mu.Lock()
		c.manualEntered = true
		c.mu.Unlock()
	}

	// Apply PWM per zone channel.
	pwmChanged := false
	for _, zs := range zoneStatuses {
		if zs.Mode == "auto" {
			continue
		}
		var zoneFans []string
		for _, z := range cfg.Zones {
			if z.ID == zs.ID {
				zoneFans = z.Fans
				break
			}
		}
		for _, chID := range zoneFans {
			if err := b.SetChannelPWM(ctx, chID, zs.CurrentPWM); err != nil {
				c.triggerFailSafe(ctx, fmt.Sprintf("Fan actuator write error on %s: %v", chID, err))
				return c.Status()
			}
			c.mu.Lock()
			if prev, ok := c.lastPWMs[chID]; !ok || prev != zs.CurrentPWM {
				c.lastPWMs[chID] = zs.CurrentPWM
				pwmChanged = true
			}
			c.mu.Unlock()
		}
	}

	c.mu.Lock()
	c.state = StateManual
	c.lastAppliedAt = now
	c.lastErr = ""
	c.lastZoneStats = zoneStatuses
	cb := c.onPWMChanged
	c.mu.Unlock()
	if pwmChanged && cb != nil {
		cb()
	}
	return c.Status()
}

func (c *Controller) triggerFailSafe(ctx context.Context, reason string) {
	c.mu.Lock()
	already := c.state == StateFailSafe
	b := c.backend
	action := c.cfg.FailSafe.Action
	c.state = StateFailSafe
	c.failReason = reason
	c.manualEntered = false
	c.lastErr = reason
	notify := c.onNotify
	c.mu.Unlock()

	if action == "full_100" {
		if err := b.SetAllPWM(ctx, 100); err != nil {
			_ = b.RestoreAuto(ctx)
		}
	} else {
		if err := b.RestoreAuto(ctx); err != nil {
			_ = b.SetAllPWM(ctx, 100)
		}
	}

	if !already && notify != nil {
		notify("System", "fan_failsafe_triggered", "critical", "Fan controller entered Fail-Safe", reason)
	}
}

// Simulate evaluates virtual sensor values against cfg without modifying hardware or controller state.
func Simulate(cfg FanControlConfig, snap system.SensorsSnapshot, req SimulateRequest) SimulateResponse {
	norm := NormalizeConfig(cfg)
	byID, allTemps := IndexReadings(snap)
	now := time.Now()
	zones := make([]ZoneRuntimeStatus, 0, len(norm.Zones))
	for _, z := range norm.Zones {
		sm := NewZoneAcousticSmoother()
		// Instant response in dry-run simulator.
		zSim := z
		zSim.HoldDownSec = 0
		zSim.RampUpPctPerTick = 0
		zSim.RampDownPctPerTick = 0
		zSim.MinStepPct = 0
		for ri := range zSim.Rules {
			zSim.Rules[ri].SmoothingSamples = 1
		}
		zs := evaluateZone(zSim, sm, byID, allTemps, snap.Fans, req.VirtualValues, now)
		zones = append(zones, zs)
	}
	return SimulateResponse{Zones: zones}
}

// MatchFanRPMs maps an actuator channel ID (e.g. hwmon:<chip>:pwm1, ipmi-dell:0xff) to matching fan RPM sensor readings.
func MatchFanRPMs(channelID string, fans []system.SensorReading) map[string]int {
	out := make(map[string]int)
	if len(fans) == 0 {
		return out
	}
	for _, f := range fans {
		if f.Unit != "RPM" || !f.HasNumeric {
			continue
		}
		if f.ID == channelID {
			out[f.ID] = int(f.Value)
		}
	}
	if len(out) > 0 {
		return out
	}
	if strings.HasPrefix(channelID, "hwmon:") {
		parts := strings.Split(channelID, ":")
		if len(parts) == 3 && strings.HasPrefix(parts[2], "pwm") {
			idx := strings.TrimPrefix(parts[2], "pwm")
			expectedID := "hwmon:" + parts[1] + ":fan" + idx
			for _, f := range fans {
				if f.Unit == "RPM" && f.HasNumeric && f.ID == expectedID {
					out[f.ID] = int(f.Value)
				}
			}
			if len(out) > 0 {
				return out
			}
			chipPrefix := "hwmon:" + parts[1] + ":fan"
			for _, f := range fans {
				if f.Unit == "RPM" && f.HasNumeric && strings.HasPrefix(f.ID, chipPrefix) {
					out[f.ID] = int(f.Value)
				}
			}
		}
		return out
	}
	if strings.HasPrefix(channelID, "ipmi-") {
		for _, f := range fans {
			if f.Unit == "RPM" && f.HasNumeric && strings.HasPrefix(f.ID, "ipmi:") {
				out[f.ID] = int(f.Value)
			}
		}
	}
	return out
}

func evaluateZone(z CoolingZone, sm *ZoneAcousticSmoother, byID map[string]system.SensorReading, allTemps []system.SensorReading, fans []system.SensorReading, virtual map[string]float64, now time.Time) ZoneRuntimeStatus {
	evals := make([]RuleEvaluation, 0, len(z.Rules))
	rawTarget := z.MinPWM
	activeReason := fmt.Sprintf("Idle floor (%d%%)", z.MinPWM)

	if z.Mode == "fixed" {
		rawTarget = clampPWM(z.FixedPWM)
		if rawTarget < z.MinPWM {
			rawTarget = z.MinPWM
		}
		if rawTarget > z.MaxPWM {
			rawTarget = z.MaxPWM
		}
		activeReason = fmt.Sprintf("Fixed PWM (%d%%)", rawTarget)
	} else if z.Mode == "auto" {
		activeReason = "Hardware Auto"
	} else {
		for _, r := range z.Rules {
			rawVal, unit, resolvedID, hasVal, standbyOnly := ResolveRuleInput(r, byID, allTemps, virtual)
			ev := RuleEvaluation{
				RuleID:      r.ID,
				Label:       r.Label,
				ResolvedID:  resolvedID,
				Unit:        unit,
				HasValue:    hasVal,
				StandbyOnly: standbyOnly,
			}
			if hasVal {
				smoothed := sm.SmoothRule(r.ID, rawVal, r.SmoothingSamples)
				pwm := EvalCurve(r.Points, smoothed)
				ev.RawValue = rawVal
				ev.SmoothedValue = smoothed
				ev.ComputedPWM = pwm
				if pwm > rawTarget {
					rawTarget = pwm
					activeReason = formatReason(r.Label, smoothed, unit)
				}
			}
			evals = append(evals, ev)
		}
		if rawTarget > z.MaxPWM {
			rawTarget = z.MaxPWM
		}
	}

	applied, held, holdRem := sm.Step(
		rawTarget,
		z.MinPWM,
		z.MaxPWM,
		z.MinStepPct,
		z.HoldDownSec,
		z.RampUpPctPerTick,
		z.RampDownPctPerTick,
		now,
	)

	rpms := make(map[string]int)
	for _, fid := range z.Fans {
		for k, rpm := range MatchFanRPMs(fid, fans) {
			rpms[k] = rpm
		}
	}

	return ZoneRuntimeStatus{
		ID:                   z.ID,
		Name:                 z.Name,
		Mode:                 z.Mode,
		CurrentPWM:           applied,
		TargetPWM:            rawTarget,
		HeldTargetPWM:        held,
		HoldDownRemainingSec: holdRem,
		ActiveReason:         activeReason,
		FanRPMs:              rpms,
		RuleEvaluations:      evals,
	}
}

func checkFailSafeCritical(fs FailSafeConfig, snap system.SensorsSnapshot) string {
	var cpuSum float64
	var cpuCnt int
	for _, t := range snap.Temperatures {
		if !t.HasNumeric || t.Standby {
			continue
		}
		switch t.Category {
		case "cpu":
			if t.Value >= fs.CPURawCritC {
				return fmt.Sprintf("CPU peak %s reached %.1f°C (limit %.1f°C)", t.Name, t.Value, fs.CPURawCritC)
			}
			cpuSum += t.Value
			cpuCnt++
		case "drive":
			if t.Value >= fs.DiskCritC {
				return fmt.Sprintf("Drive %s reached %.1f°C (limit %.1f°C)", t.Name, t.Value, fs.DiskCritC)
			}
		case "gpu":
			if t.Value >= fs.GPUCritC {
				return fmt.Sprintf("GPU %s reached %.1f°C (limit %.1f°C)", t.Name, t.Value, fs.GPUCritC)
			}
		case "system":
			if t.Value >= fs.InletCritC && (containsInletHint(t.Name)) {
				return fmt.Sprintf("%s reached %.1f°C (limit %.1f°C)", t.Name, t.Value, fs.InletCritC)
			}
		}
	}
	if cpuCnt > 0 && (cpuSum/float64(cpuCnt)) >= fs.CPUAvgCritC {
		return fmt.Sprintf("CPU average reached %.1f°C (limit %.1f°C)", cpuSum/float64(cpuCnt), fs.CPUAvgCritC)
	}
	return ""
}

func isRecoveredFromFailSafe(fs FailSafeConfig, snap system.SensorsSnapshot) bool {
	if len(snap.Temperatures) == 0 {
		return false
	}
	var cpuSum float64
	var cpuCnt int
	for _, t := range snap.Temperatures {
		if !t.HasNumeric || t.Standby {
			continue
		}
		switch t.Category {
		case "cpu":
			if t.Value > fs.CPURecoveryC {
				return false
			}
			cpuSum += t.Value
			cpuCnt++
		case "drive":
			if t.Value > fs.DiskRecoveryC {
				return false
			}
		case "gpu":
			if t.Value > fs.GPURecoveryC {
				return false
			}
		case "system":
			if containsInletHint(t.Name) && t.Value > fs.InletRecoveryC {
				return false
			}
		}
	}
	if cpuCnt > 0 && (cpuSum/float64(cpuCnt)) > fs.CPURecoveryC {
		return false
	}
	return true
}

func containsInletHint(name string) bool {
	low := toLowerASCII(name)
	return containsSub(low, "inlet") || containsSub(low, "ambient")
}

func toLowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func containsSub(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
