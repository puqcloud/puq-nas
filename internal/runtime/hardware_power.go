// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

const hardwarePowerVaultFile = "hardware-power.json"

// HardwarePowerConfig persists scoped Control Panel -> Hardware & Power settings in vault.luks.
type HardwarePowerConfig struct {
	WoLEnabledInterfaces   []string            `json:"wol_enabled_interfaces"`
	InternalHDDSpindownMin int                 `json:"internal_hdd_spindown_min"`
	ExternalHDDSpindownMin int                 `json:"external_hdd_spindown_min"`
	LEDBrightness          map[string]int      `json:"led_brightness"`
	PowerRecoveryMode      string              `json:"power_recovery_mode,omitempty"`
	Beep                   BeepConfig          `json:"beep"`
	PowerSchedule          []PowerScheduleRule `json:"power_schedule,omitempty"`
	UPS                    UPSConfig           `json:"ups"`
	UpdatedAt              string              `json:"updated_at,omitempty"`
}

// NICWoLStatus describes Wake-on-LAN capability and live state for one physical NIC.
type NICWoLStatus struct {
	Name           string `json:"name"`
	MAC            string `json:"mac"`
	State          string `json:"state"`
	SupportsWoL    bool   `json:"supports_wol"`
	SupportedModes string `json:"supported_modes,omitempty"`
	CurrentMode    string `json:"current_mode,omitempty"`
	Enabled        bool   `json:"enabled"`
}

// ChassisLEDStatus describes a controllable host LED under /sys/class/leds.
type ChassisLEDStatus struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Brightness    int    `json:"brightness"`
	MaxBrightness int    `json:"max_brightness"`
	Trigger       string `json:"trigger,omitempty"`
}

// HibernationStatus summarizes HDD standby timeout eligibility and active RAID sync protection.
type HibernationStatus struct {
	InternalEligibleHDDCount int    `json:"internal_eligible_hdd_count"`
	ExternalEligibleHDDCount int    `json:"external_eligible_hdd_count"`
	FlashProtectedCount      int    `json:"flash_protected_count"`
	ActiveSyncPaused         bool   `json:"active_sync_paused"`
	LastAppliedAt            string `json:"last_applied_at,omitempty"`
	LastError                string `json:"last_error,omitempty"`
}

// HardwarePowerStatus is returned by GET/PUT /api/v1/system/hardware-power.
type HardwarePowerStatus struct {
	Config                 HardwarePowerConfig `json:"config"`
	NICs                   []NICWoLStatus      `json:"nics"`
	LEDs                   []ChassisLEDStatus  `json:"leds"`
	Hibernation            HibernationStatus   `json:"hibernation"`
	PowerRecoverySupported bool                `json:"power_recovery_supported"`
	PowerRecoveryBackend   string              `json:"power_recovery_backend,omitempty"`
	RTCWakeSupported       bool                `json:"rtc_wake_supported"`
	NextScheduledWake      string              `json:"next_scheduled_wake,omitempty"`
	UPSStatus              UPSLiveStatus       `json:"ups_status"`
}

// HardwarePowerProbeOptions allows overriding sysfs/procfs and CLI tools in tests.
type HardwarePowerProbeOptions struct {
	SysRoot        string
	ProcMdstatPath string
	EthtoolRunner  func(ctx context.Context, args ...string) (string, error)
	HdparmRunner   func(ctx context.Context, args ...string) (string, error)
	DiskDiscoverer func() []system.DiskInfo
}

func defaultHWPowerOpts(opts HardwarePowerProbeOptions) HardwarePowerProbeOptions {
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.ProcMdstatPath == "" {
		opts.ProcMdstatPath = "/proc/mdstat"
	}
	if opts.EthtoolRunner == nil {
		opts.EthtoolRunner = func(ctx context.Context, args ...string) (string, error) {
			cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			out, err := exec.CommandContext(cctx, "ethtool", args...).CombinedOutput()
			return string(out), err
		}
	}
	if opts.HdparmRunner == nil {
		opts.HdparmRunner = func(ctx context.Context, args ...string) (string, error) {
			cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			out, err := exec.CommandContext(cctx, "hdparm", args...).CombinedOutput()
			return string(out), err
		}
	}
	if opts.DiskDiscoverer == nil {
		opts.DiskDiscoverer = func() []system.DiskInfo {
			return system.CollectPreflight().Disks
		}
	}
	return opts
}

// DefaultHardwarePowerConfig returns safe defaults (WoL off, HDD hibernation disabled).
func DefaultHardwarePowerConfig() HardwarePowerConfig {
	return HardwarePowerConfig{
		WoLEnabledInterfaces:   []string{},
		InternalHDDSpindownMin: 0,
		ExternalHDDSpindownMin: 0,
		LEDBrightness:          map[string]int{},
		PowerRecoveryMode:      "last_state",
		Beep:                   BeepConfig{SystemBoot: false, StorageDegraded: true, ThermalCritical: true, UPSOnBattery: true},
		PowerSchedule:          []PowerScheduleRule{},
		UPS:                    UPSConfig{Mode: "disabled", UPSName: "ups", SafeModePolicy: "low_battery", SafeModeWaitSec: 300},
	}
}

var (
	hwWoLIfaceRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,15}$`)
	hwLEDIDRe    = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,64}$`)
)

func isVirtualOrDisallowedWoLIface(name string) bool {
	low := strings.ToLower(name)
	if low == "lo" {
		return true
	}
	for _, pfx := range []string{"docker", "br-", "bond", "veth", "tap", "vnet", "virbr", "wg", "tun"} {
		if strings.HasPrefix(low, pfx) {
			return true
		}
	}
	if strings.HasPrefix(low, "br") && len(low) >= 3 && low[2] >= '0' && low[2] <= '9' {
		return true
	}
	return false
}

// NormalizeHardwarePowerConfig validates and normalizes WoL, spindown minutes, and LED maps.
func NormalizeHardwarePowerConfig(in HardwarePowerConfig) (HardwarePowerConfig, error) {
	return normalizeHardwarePowerConfigWithSysRoot(in, "/sys")
}

func normalizeHardwarePowerConfigWithSysRoot(in HardwarePowerConfig, sysRoot string) (HardwarePowerConfig, error) {
	if strings.TrimSpace(sysRoot) == "" {
		sysRoot = "/sys"
	}
	out := HardwarePowerConfig{
		WoLEnabledInterfaces:   []string{},
		InternalHDDSpindownMin: in.InternalHDDSpindownMin,
		ExternalHDDSpindownMin: in.ExternalHDDSpindownMin,
		LEDBrightness:          map[string]int{},
		PowerRecoveryMode:      in.PowerRecoveryMode,
		Beep:                   in.Beep,
		PowerSchedule:          append([]PowerScheduleRule(nil), in.PowerSchedule...),
		UPS:                    in.UPS,
		UpdatedAt:              in.UpdatedAt,
	}
	if !isAllowedSpindownMinutes(out.InternalHDDSpindownMin) {
		return out, fmt.Errorf("invalid internal_hdd_spindown_min %d (allowed: 0, 10, 15, 20, 30, 60, 120, 180, 300)", out.InternalHDDSpindownMin)
	}
	if !isAllowedSpindownMinutes(out.ExternalHDDSpindownMin) {
		return out, fmt.Errorf("invalid external_hdd_spindown_min %d (allowed: 0, 10, 15, 20, 30, 60, 120, 180, 300)", out.ExternalHDDSpindownMin)
	}
	sysNetDir := filepath.Join(sysRoot, "class", "net")
	_, hasSysNet := os.Stat(sysNetDir)
	seen := make(map[string]bool)
	for _, ifName := range in.WoLEnabledInterfaces {
		name := strings.TrimSpace(ifName)
		if name == "" {
			continue
		}
		if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || !hwWoLIfaceRe.MatchString(name) {
			return out, fmt.Errorf("invalid WoL network interface name %q", ifName)
		}
		if isVirtualOrDisallowedWoLIface(name) {
			return out, fmt.Errorf("virtual or loopback interface %q cannot be used for Wake-on-LAN", name)
		}
		if hasSysNet == nil {
			if _, err := os.Stat(filepath.Join(sysNetDir, name, "device")); err != nil {
				return out, fmt.Errorf("physical network interface %q not found", name)
			}
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out.WoLEnabledInterfaces = append(out.WoLEnabledInterfaces, name)
	}
	sort.Strings(out.WoLEnabledInterfaces)
	for k, v := range in.LEDBrightness {
		id := strings.TrimSpace(k)
		if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") || !hwLEDIDRe.MatchString(id) {
			return out, fmt.Errorf("invalid chassis LED identifier %q", k)
		}
		if v < 0 || v > 255 {
			return out, fmt.Errorf("LED %q brightness %d out of range (0..255)", id, v)
		}
		out.LEDBrightness[id] = v
	}
	if err := normalizeExtendedHardwarePower(&out); err != nil {
		return out, err
	}
	return out, nil
}

func isAllowedSpindownMinutes(m int) bool {
	switch m {
	case 0, 10, 15, 20, 30, 60, 120, 180, 300:
		return true
	default:
		return false
	}
}

// SpindownMinutesToHdparmCode maps minutes to ATA `hdparm -S` standby timer encoding.
func SpindownMinutesToHdparmCode(minutes int) int {
	switch minutes {
	case 0:
		return 0
	case 10:
		return 120 // 10 * 60 / 5
	case 15:
		return 180 // 15 * 60 / 5
	case 20:
		return 240 // 20 * 60 / 5
	case 30:
		return 241 // 30 min (1 * 30 min)
	case 60:
		return 242 // 60 min (2 * 30 min)
	case 120:
		return 244 // 120 min (4 * 30 min)
	case 180:
		return 246 // 180 min (6 * 30 min)
	case 300:
		return 250 // 300 min (10 * 30 min)
	default:
		return 0
	}
}

// GetHardwarePowerConfig reads saved Hardware & Power settings from vault.luks, or returns defaults.
func (m *Manager) GetHardwarePowerConfig() HardwarePowerConfig {
	def := DefaultHardwarePowerConfig()
	if m == nil || m.IsLocked() {
		return def
	}
	data, err := m.ReadVaultFile(hardwarePowerVaultFile)
	if err != nil {
		return def
	}
	var parsed HardwarePowerConfig
	if err := json.Unmarshal(data, &parsed); err != nil {
		return def
	}
	norm, err := NormalizeHardwarePowerConfig(parsed)
	if err != nil {
		return def
	}
	return norm
}

// SaveHardwarePowerConfig validates and persists Hardware & Power settings in vault.luks.
func (m *Manager) SaveHardwarePowerConfig(cfg HardwarePowerConfig) (HardwarePowerConfig, error) {
	if m == nil || m.IsLocked() {
		return HardwarePowerConfig{}, ErrLocked
	}
	norm, err := NormalizeHardwarePowerConfig(cfg)
	if err != nil {
		return HardwarePowerConfig{}, err
	}
	norm.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return HardwarePowerConfig{}, err
	}
	if err := m.WriteVaultFile(hardwarePowerVaultFile, data); err != nil {
		return HardwarePowerConfig{}, err
	}
	return norm, nil
}

func (m *Manager) applyPersistedHardwarePowerOnUnlock() {
	if m == nil || m.IsLocked() {
		return
	}
	cfg := m.GetHardwarePowerConfig()
	_ = ApplyHardwarePowerConfig(context.Background(), cfg, HardwarePowerProbeOptions{})
}

// InspectHardwarePowerStatus reads live NIC WoL capabilities, chassis LEDs, and HDD hibernation eligibility.
func InspectHardwarePowerStatus(ctx context.Context, cfg HardwarePowerConfig, opts HardwarePowerProbeOptions) HardwarePowerStatus {
	opts = defaultHWPowerOpts(opts)
	norm, err := NormalizeHardwarePowerConfig(cfg)
	if err != nil {
		norm = DefaultHardwarePowerConfig()
	}

	enabledWoL := make(map[string]bool, len(norm.WoLEnabledInterfaces))
	for _, n := range norm.WoLEnabledInterfaces {
		enabledWoL[n] = true
	}

	nics := inspectPhysicalNICWoL(ctx, opts, enabledWoL)
	leds := inspectChassisLEDs(opts.SysRoot)
	hib := inspectHibernationStatus(opts, norm)
	_, ipmiErr := os.Stat("/dev/ipmi0")
	_, rtcErr := os.Stat(filepath.Join(opts.SysRoot, "class", "rtc", "rtc0", "wakealarm"))
	nextWake, hasWake := ComputeNextStartupWake(norm.PowerSchedule, time.Now())
	nextWakeStr := ""
	if hasWake {
		nextWakeStr = nextWake.Format(time.RFC3339)
	}
	prBackend := "unavailable"
	if ipmiErr == nil {
		prBackend = "ipmi"
	}

	return HardwarePowerStatus{
		Config:                 norm,
		NICs:                   nics,
		LEDs:                   leds,
		Hibernation:            hib,
		PowerRecoverySupported: ipmiErr == nil,
		PowerRecoveryBackend:   prBackend,
		RTCWakeSupported:       rtcErr == nil,
		NextScheduledWake:      nextWakeStr,
		UPSStatus:              InspectUPSStatus(ctx, norm.UPS),
	}
}

// ApplyHardwarePowerConfig enforces WoL, HDD spindown timeouts, and LED brightness on the host OS.
func ApplyHardwarePowerConfig(ctx context.Context, cfg HardwarePowerConfig, opts HardwarePowerProbeOptions) HardwarePowerStatus {
	opts = defaultHWPowerOpts(opts)
	norm, err := normalizeHardwarePowerConfigWithSysRoot(cfg, opts.SysRoot)
	if err != nil {
		norm = DefaultHardwarePowerConfig()
	}

	enabledWoL := make(map[string]bool, len(norm.WoLEnabledInterfaces))
	for _, n := range norm.WoLEnabledInterfaces {
		enabledWoL[n] = true
	}

	// 1. Wake on LAN via ethtool.
	nics := inspectPhysicalNICWoL(ctx, opts, enabledWoL)
	for _, nic := range nics {
		if !nic.SupportsWoL {
			continue
		}
		target := "d"
		if enabledWoL[nic.Name] {
			target = "g"
		}
		if nic.CurrentMode != target {
			_, _ = opts.EthtoolRunner(ctx, "-s", nic.Name, "wol", target)
		}
	}
	nics = inspectPhysicalNICWoL(ctx, opts, enabledWoL)

	// 2. Chassis LEDs via sysfs.
	leds := inspectChassisLEDs(opts.SysRoot)
	for _, led := range leds {
		target, ok := norm.LEDBrightness[led.ID]
		if !ok {
			continue
		}
		if target > led.MaxBrightness {
			target = led.MaxBrightness
		}
		if target < 0 {
			target = 0
		}
		_ = os.WriteFile(filepath.Join(opts.SysRoot, "class", "leds", led.ID, "brightness"), []byte(strconv.Itoa(target)), 0o644)
	}
	leds = inspectChassisLEDs(opts.SysRoot)

	// 3. HDD Hibernation via hdparm -S (skipping Boot USB, FLASH SSD/NVMe, and active MD sync).
	hib := inspectHibernationStatus(opts, norm)
	if !hib.ActiveSyncPaused {
		var applyErrs []string
		for _, d := range opts.DiskDiscoverer() {
			if d.IsBootUSB || !d.Rotational {
				continue
			}
			mins := norm.InternalHDDSpindownMin
			if strings.EqualFold(d.BusType, "USB") {
				mins = norm.ExternalHDDSpindownMin
			}
			code := SpindownMinutesToHdparmCode(mins)
			devPath := d.DevPath
			if devPath == "" {
				devPath = "/dev/" + d.Name
			}
			if _, err := opts.HdparmRunner(ctx, "-S", strconv.Itoa(code), devPath); err != nil {
				applyErrs = append(applyErrs, fmt.Sprintf("%s: %v", d.Name, err))
			}
		}
		if len(applyErrs) > 0 {
			hib.LastError = strings.Join(applyErrs, "; ")
		}
	}
	hib.LastAppliedAt = time.Now().UTC().Format(time.RFC3339)

	// 4. Power Recovery, RTC Wake Alarm, and NUT UPS configuration.
	prSupported, prBackend := ApplyPowerRecoveryPolicy(ctx, norm.PowerRecoveryMode)
	nextWake, hasWake := ComputeNextStartupWake(norm.PowerSchedule, time.Now())
	wakePath := filepath.Join(opts.SysRoot, "class", "rtc", "rtc0", "wakealarm")
	_, rtcErr := os.Stat(wakePath)
	nextWakeStr := ""
	if hasWake {
		nextWakeStr = nextWake.Format(time.RFC3339)
		_ = ProgramRTCWakeAlarm(nextWake, wakePath)
	} else if rtcErr == nil {
		_ = ProgramRTCWakeAlarm(time.Time{}, wakePath)
	}
	_ = RenderNUTConfigs(norm.UPS, "")

	return HardwarePowerStatus{
		Config:                 norm,
		NICs:                   nics,
		LEDs:                   leds,
		Hibernation:            hib,
		PowerRecoverySupported: prSupported,
		PowerRecoveryBackend:   prBackend,
		RTCWakeSupported:       rtcErr == nil,
		NextScheduledWake:      nextWakeStr,
		UPSStatus:              InspectUPSStatus(ctx, norm.UPS),
	}
}

func inspectPhysicalNICWoL(ctx context.Context, opts HardwarePowerProbeOptions, enabledWoL map[string]bool) []NICWoLStatus {
	netDir := filepath.Join(opts.SysRoot, "class", "net")
	entries, err := os.ReadDir(netDir)
	if err != nil {
		return []NICWoLStatus{}
	}
	out := make([]NICWoLStatus, 0, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		if !isPhysicalNICName(filepath.Join(netDir, name), name) {
			continue
		}
		mac := readTrimmedSys(filepath.Join(netDir, name, "address"))
		state := readTrimmedSys(filepath.Join(netDir, name, "operstate"))
		if state == "" {
			state = "unknown"
		}
		st := NICWoLStatus{
			Name:    name,
			MAC:     mac,
			State:   state,
			Enabled: enabledWoL[name],
		}
		if ethOut, eerr := opts.EthtoolRunner(ctx, name); eerr == nil || strings.TrimSpace(ethOut) != "" {
			sup, cur := parseEthtoolWoL(ethOut)
			st.SupportedModes = sup
			st.CurrentMode = cur
			st.SupportsWoL = strings.Contains(sup, "g")
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func isPhysicalNICName(ifaceDir, name string) bool {
	if name == "" || name == "lo" ||
		strings.HasPrefix(name, "docker") ||
		strings.HasPrefix(name, "veth") ||
		strings.HasPrefix(name, "virbr") ||
		strings.HasPrefix(name, "tap") ||
		strings.HasPrefix(name, "vnet") ||
		strings.HasPrefix(name, "br") ||
		strings.HasPrefix(name, "bond") ||
		strings.Contains(name, ".") {
		return false
	}
	// Real physical NICs have a sysfs device symlink.
	if _, err := os.Stat(filepath.Join(ifaceDir, "device")); err != nil {
		return false
	}
	return true
}

func parseEthtoolWoL(output string) (supported, current string) {
	for _, line := range strings.Split(output, "\n") {
		trim := strings.TrimSpace(line)
		low := strings.ToLower(trim)
		if strings.HasPrefix(low, "supports wake-on:") {
			supported = strings.TrimSpace(trim[len("Supports Wake-on:"):])
		} else if strings.HasPrefix(low, "wake-on:") {
			current = strings.TrimSpace(trim[len("Wake-on:"):])
		}
	}
	return supported, current
}

func inspectChassisLEDs(sysRoot string) []ChassisLEDStatus {
	ledDir := filepath.Join(sysRoot, "class", "leds")
	entries, err := os.ReadDir(ledDir)
	if err != nil {
		return []ChassisLEDStatus{}
	}
	out := make([]ChassisLEDStatus, 0)
	for _, ent := range entries {
		id := ent.Name()
		low := strings.ToLower(id)
		if strings.HasPrefix(low, "input") || strings.Contains(low, "capslock") ||
			strings.Contains(low, "numlock") || strings.Contains(low, "scrolllock") {
			continue
		}
		dir := filepath.Join(ledDir, id)
		maxB, err := strconv.Atoi(readTrimmedSys(filepath.Join(dir, "max_brightness")))
		if err != nil || maxB <= 0 {
			continue
		}
		curB, _ := strconv.Atoi(readTrimmedSys(filepath.Join(dir, "brightness")))
		trig := parseActiveLEDTrigger(readTrimmedSys(filepath.Join(dir, "trigger")))
		out = append(out, ChassisLEDStatus{
			ID:            id,
			Name:          strings.ReplaceAll(id, ":", " · "),
			Brightness:    curB,
			MaxBrightness: maxB,
			Trigger:       trig,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func parseActiveLEDTrigger(raw string) string {
	for _, f := range strings.Fields(raw) {
		if strings.HasPrefix(f, "[") && strings.HasSuffix(f, "]") {
			return strings.TrimSuffix(strings.TrimPrefix(f, "["), "]")
		}
	}
	return ""
}

func inspectHibernationStatus(opts HardwarePowerProbeOptions, cfg HardwarePowerConfig) HibernationStatus {
	var intHDD, extHDD, flashCnt int
	for _, d := range opts.DiskDiscoverer() {
		if d.IsBootUSB {
			continue
		}
		if !d.Rotational {
			flashCnt++
			continue
		}
		if strings.EqualFold(d.BusType, "USB") {
			extHDD++
		} else {
			intHDD++
		}
	}
	syncActive := false
	if cfg.InternalHDDSpindownMin > 0 || cfg.ExternalHDDSpindownMin > 0 {
		if raw, err := os.ReadFile(opts.ProcMdstatPath); err == nil {
			low := strings.ToLower(string(raw))
			if strings.Contains(low, "resync =") || strings.Contains(low, "recovery =") ||
				strings.Contains(low, "reshape =") || strings.Contains(low, "check =") {
				syncActive = true
			}
		}
	}
	return HibernationStatus{
		InternalEligibleHDDCount: intHDD,
		ExternalEligibleHDDCount: extHDD,
		FlashProtectedCount:      flashCnt,
		ActiveSyncPaused:         syncActive,
	}
}

func readTrimmedSys(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// ValidateHardwarePowerPayload validates incoming JSON without allowing excluded fields.
func ValidateHardwarePowerPayload(cfg HardwarePowerConfig) error {
	if _, err := NormalizeHardwarePowerConfig(cfg); err != nil {
		return err
	}
	return nil
}

// IsErrLocked reports whether err is ErrLocked.
func IsErrLocked(err error) bool {
	return errors.Is(err, ErrLocked)
}
