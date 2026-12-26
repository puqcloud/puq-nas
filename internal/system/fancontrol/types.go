// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

// ControllerState represents the Fail-Safe state machine states.
type ControllerState string

const (
	StateAuto     ControllerState = "AUTO"
	StateManual   ControllerState = "MANUAL"
	StateFailSafe ControllerState = "FAILSAFE"
	StateIdentify ControllerState = "IDENTIFY"
)

// CurvePoint defines one (input value, target PWM%) vertex on a piecewise-linear curve.
type CurvePoint struct {
	Value float64 `json:"value"`
	PWM   int     `json:"pwm"`
}

// ZoneHeatRule binds a sensor, power meter, or disk/GPU group to a cooling curve.
type ZoneHeatRule struct {
	ID               string       `json:"id"`
	Label            string       `json:"label"`
	SourceType       string       `json:"source_type"` // "sensor" | "disk_group_max" | "all_internal_disks_max" | "all_gpus_max"
	SensorID         string       `json:"sensor_id,omitempty"`
	FallbackSensorID string       `json:"fallback_sensor_id,omitempty"`
	DiskIDs          []string     `json:"disk_ids,omitempty"`
	SmoothingSamples int          `json:"smoothing_samples"`
	Points           []CurvePoint `json:"points"`
}

// CoolingZone represents one physical airflow zone with assigned fan channels and heat rules.
type CoolingZone struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	Mode               string         `json:"mode"` // "curve" | "fixed" | "auto"
	FixedPWM           int            `json:"fixed_pwm"`
	Fans               []string       `json:"fans"`
	MinPWM             int            `json:"min_pwm"`
	MaxPWM             int            `json:"max_pwm"`
	MinStepPct         int            `json:"min_step_pct"`
	HoldDownSec        int            `json:"hold_down_sec"`
	RampUpPctPerTick   int            `json:"ramp_up_pct_per_tick"`
	RampDownPctPerTick int            `json:"ramp_down_pct_per_tick"`
	Rules              []ZoneHeatRule `json:"rules"`
}

// FailSafeConfig configures emergency hardware-auto fallback and hysteresis recovery thresholds.
type FailSafeConfig struct {
	Action          string  `json:"action"` // "hardware_auto" | "full_100"
	MaxReadFailures int     `json:"max_read_failures"`
	CPUAvgCritC     float64 `json:"cpu_avg_crit_c"`
	CPURawCritC     float64 `json:"cpu_raw_crit_c"`
	CPURecoveryC    float64 `json:"cpu_recovery_c"`
	InletCritC      float64 `json:"inlet_crit_c"`
	InletRecoveryC  float64 `json:"inlet_recovery_c"`
	DiskCritC       float64 `json:"disk_crit_c"`
	DiskRecoveryC   float64 `json:"disk_recovery_c"`
	GPUCritC        float64 `json:"gpu_crit_c"`
	GPURecoveryC    float64 `json:"gpu_recovery_c"`
}

// FanControlConfig is persisted in vault.luks (fan-control.json).
type FanControlConfig struct {
	Enabled             bool           `json:"enabled"`
	Backend             string         `json:"backend"` // "auto" | "hwmon-pwm" | "ipmi-dell" | "ipmi-supermicro" | "ipmi-asrock"
	PollIntervalSec     int            `json:"poll_interval_sec"`
	DiskPollIntervalSec int            `json:"disk_poll_interval_sec"`
	FailSafe            FailSafeConfig `json:"failsafe"`
	Zones               []CoolingZone  `json:"zones"`
}

// FanChannelInfo describes a discovered physical PWM/IPMI fan channel.
type FanChannelInfo struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Backend      string `json:"backend"`
	Controllable bool   `json:"controllable"`
	CurrentPWM   *int   `json:"current_pwm,omitempty"`
	CurrentRPM   *int   `json:"current_rpm,omitempty"`
	HwmonPath    string `json:"hwmon_path,omitempty"`
	IPMIChannel  string `json:"ipmi_channel,omitempty"`
	Note         string `json:"note,omitempty"`
}

// BackendCapabilities summarizes detected platform fan-control support.
type BackendCapabilities struct {
	Platform        string           `json:"platform"`
	DetectedBackend string           `json:"detected_backend"` // "hwmon-pwm" | "ipmi-dell" | "ipmi-supermicro" | "ipmi-asrock" | "read-only"
	Controllable    bool             `json:"controllable"`
	Reason          string           `json:"reason,omitempty"`
	Warning         string           `json:"warning,omitempty"`
	Channels        []FanChannelInfo `json:"channels"`
}

// RuleEvaluation reports live curve evaluation details for one rule (used by UI SVG curve dot & simulator).
type RuleEvaluation struct {
	RuleID        string  `json:"rule_id"`
	Label         string  `json:"label"`
	ResolvedID    string  `json:"resolved_id,omitempty"`
	RawValue      float64 `json:"raw_value"`
	SmoothedValue float64 `json:"smoothed_value"`
	Unit          string  `json:"unit"`
	HasValue      bool    `json:"has_value"`
	StandbyOnly   bool    `json:"standby_only,omitempty"`
	ComputedPWM   int     `json:"computed_pwm"`
}

// ZoneRuntimeStatus reports live state of a cooling zone.
type ZoneRuntimeStatus struct {
	ID                   string           `json:"id"`
	Name                 string           `json:"name"`
	Mode                 string           `json:"mode"`
	CurrentPWM           int              `json:"current_pwm"`
	TargetPWM            int              `json:"target_pwm"`
	HeldTargetPWM        int              `json:"held_target_pwm"`
	HoldDownRemainingSec int              `json:"hold_down_remaining_sec"`
	ActiveReason         string           `json:"active_reason"`
	FanRPMs              map[string]int   `json:"fan_rpms"`
	RuleEvaluations      []RuleEvaluation `json:"rule_evaluations"`
}

// ControllerStatus is returned by GET /api/v1/system/fans/status and SSE system.fans.
type ControllerStatus struct {
	State                   ControllerState     `json:"state"`
	Enabled                 bool                `json:"enabled"`
	ActiveBackend           string              `json:"active_backend"`
	Controllable            bool                `json:"controllable"`
	FailSafeReason          string              `json:"failsafe_reason,omitempty"`
	ConsecutiveReadFailures int                 `json:"consecutive_read_failures"`
	IdentifyChannelID       string              `json:"identify_channel_id,omitempty"`
	IdentifyRemainingSec    int                 `json:"identify_remaining_sec,omitempty"`
	LastAppliedAt           string              `json:"last_applied_at,omitempty"`
	LastError               string              `json:"last_error,omitempty"`
	Zones                   []ZoneRuntimeStatus `json:"zones"`
}

// SimulateRequest tests virtual sensor values against current or candidate config without touching hardware.
type SimulateRequest struct {
	Config        *FanControlConfig  `json:"config,omitempty"`
	VirtualValues map[string]float64 `json:"virtual_values"`
}

// SimulateResponse returns dry-run calculated targets and active drivers per zone.
type SimulateResponse struct {
	Zones []ZoneRuntimeStatus `json:"zones"`
}

// DefaultFailSafeConfig returns safe emergency defaults.
func DefaultFailSafeConfig() FailSafeConfig {
	return FailSafeConfig{
		Action:          "hardware_auto",
		MaxReadFailures: 3,
		CPUAvgCritC:     80,
		CPURawCritC:     85,
		CPURecoveryC:    70,
		InletCritC:      38,
		InletRecoveryC:  33,
		DiskCritC:       58,
		DiskRecoveryC:   50,
		GPUCritC:        88,
		GPURecoveryC:    75,
	}
}

// DefaultConfig returns the initial Hardware Auto configuration.
func DefaultConfig() FanControlConfig {
	return FanControlConfig{
		Enabled:             false,
		Backend:             "auto",
		PollIntervalSec:     4,
		DiskPollIntervalSec: 60,
		FailSafe:            DefaultFailSafeConfig(),
		Zones:               []CoolingZone{},
	}
}
