// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BeepConfig controls system speaker alerts for hardware and storage events.
type BeepConfig struct {
	Muted           bool `json:"muted"`
	SystemBoot      bool `json:"system_boot"`
	StorageDegraded bool `json:"storage_degraded"`
	ThermalCritical bool `json:"thermal_critical"`
	UPSOnBattery    bool `json:"ups_on_battery"`
}

// PowerScheduleRule defines a recurring startup (RTC wake), shutdown, or reboot schedule.
type PowerScheduleRule struct {
	ID                 string `json:"id"`
	Enabled            bool   `json:"enabled"`
	Action             string `json:"action"` // "startup" | "shutdown" | "reboot"
	Days               []int  `json:"days"`   // 0=Sun..6=Sat (empty = every day)
	Hour               int    `json:"hour"`
	Minute             int    `json:"minute"`
	CheckCriticalTasks bool   `json:"check_critical_tasks"`
}

// UPSConfig configures Network UPS Tools (NUT) local USB, client, or SNMP monitoring.
type UPSConfig struct {
	Enabled              bool     `json:"enabled"`
	Mode                 string   `json:"mode"` // "disabled" | "usb_local" | "net_client" | "snmp"
	UPSName              string   `json:"ups_name"`
	Driver               string   `json:"driver,omitempty"`
	Port                 string   `json:"port,omitempty"`
	RemoteHost           string   `json:"remote_host,omitempty"`
	RemoteUser           string   `json:"remote_user,omitempty"`
	RemotePassword       string   `json:"remote_password,omitempty"`
	SNMPCommunity        string   `json:"snmp_community,omitempty"`
	SafeModePolicy       string   `json:"safe_mode_policy"` // "time" | "low_battery"
	SafeModeWaitSec      int      `json:"safe_mode_wait_sec"`
	ShutdownUPSOnSafeMode bool    `json:"shutdown_ups_on_safe_mode"`
	NetworkServerEnabled bool     `json:"network_server_enabled"`
	AllowedClients       []string `json:"allowed_clients,omitempty"`
}

// UPSLiveStatus reports live NUT UPS telemetry when enabled.
type UPSLiveStatus struct {
	Supported        bool   `json:"supported"`
	Connected        bool   `json:"connected"`
	Status           string `json:"status,omitempty"` // "OL" | "OB" | "LB" | "OFFLINE"
	BatteryChargePct int    `json:"battery_charge_pct,omitempty"`
	RuntimeSec       int    `json:"runtime_sec,omitempty"`
	LoadPct          int    `json:"load_pct,omitempty"`
	Model            string `json:"model,omitempty"`
	LastUpdated      string `json:"last_updated,omitempty"`
	Error            string `json:"error,omitempty"`
}

func normalizeExtendedHardwarePower(out *HardwarePowerConfig) error {
	mode := strings.ToLower(strings.TrimSpace(out.PowerRecoveryMode))
	if mode == "" {
		mode = "last_state"
	}
	switch mode {
	case "last_state", "always_on", "always_off":
	default:
		return fmt.Errorf("invalid power_recovery_mode %q", out.PowerRecoveryMode)
	}
	out.PowerRecoveryMode = mode

	for i := range out.PowerSchedule {
		r := &out.PowerSchedule[i]
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			r.ID = fmt.Sprintf("ps-%d", i+1)
		}
		r.Action = strings.ToLower(strings.TrimSpace(r.Action))
		switch r.Action {
		case "startup", "shutdown", "reboot":
		default:
			return fmt.Errorf("invalid power schedule action %q", r.Action)
		}
		if r.Hour < 0 || r.Hour > 23 || r.Minute < 0 || r.Minute > 59 {
			return fmt.Errorf("invalid power schedule time %02d:%02d", r.Hour, r.Minute)
		}
		var cleanDays []int
		seen := map[int]bool{}
		for _, d := range r.Days {
			if d < 0 || d > 6 {
				return fmt.Errorf("invalid weekday %d in power schedule", d)
			}
			if !seen[d] {
				seen[d] = true
				cleanDays = append(cleanDays, d)
			}
		}
		r.Days = cleanDays
	}

	upsMode := strings.ToLower(strings.TrimSpace(out.UPS.Mode))
	if upsMode == "" {
		if out.UPS.Enabled {
			upsMode = "usb_local"
		} else {
			upsMode = "disabled"
		}
	}
	switch upsMode {
	case "disabled", "usb_local", "net_client", "snmp":
	default:
		return fmt.Errorf("invalid ups mode %q", out.UPS.Mode)
	}
	out.UPS.Mode = upsMode
	out.UPS.Enabled = upsMode != "disabled"
	if strings.TrimSpace(out.UPS.UPSName) == "" {
		out.UPS.UPSName = "ups"
	}
	if out.UPS.SafeModePolicy == "" {
		out.UPS.SafeModePolicy = "low_battery"
	}
	if out.UPS.SafeModeWaitSec <= 0 {
		out.UPS.SafeModeWaitSec = 300
	}
	return nil
}

// ComputeNextStartupWake returns the earliest future timestamp matching an enabled "startup" schedule rule.
func ComputeNextStartupWake(rules []PowerScheduleRule, now time.Time) (time.Time, bool) {
	var best time.Time
	for _, r := range rules {
		if !r.Enabled || r.Action != "startup" {
			continue
		}
		dayAllowed := map[time.Weekday]bool{}
		if len(r.Days) == 0 {
			for d := time.Sunday; d <= time.Saturday; d++ {
				dayAllowed[d] = true
			}
		} else {
			for _, d := range r.Days {
				dayAllowed[time.Weekday(d)] = true
			}
		}
		for offset := 0; offset <= 7; offset++ {
			candDate := now.AddDate(0, 0, offset)
			if !dayAllowed[candDate.Weekday()] {
				continue
			}
			cand := time.Date(candDate.Year(), candDate.Month(), candDate.Day(), r.Hour, r.Minute, 0, 0, now.Location())
			if !cand.After(now) {
				continue
			}
			if best.IsZero() || cand.Before(best) {
				best = cand
			}
			break
		}
	}
	return best, !best.IsZero()
}

// ProgramRTCWakeAlarm writes wake epoch to /sys/class/rtc/rtc0/wakealarm when supported.
func ProgramRTCWakeAlarm(wake time.Time, wakeAlarmPath string) error {
	if wakeAlarmPath == "" {
		wakeAlarmPath = "/sys/class/rtc/rtc0/wakealarm"
	}
	if _, err := os.Stat(wakeAlarmPath); err != nil {
		return err
	}
	if err := os.WriteFile(wakeAlarmPath, []byte("0\n"), 0o644); err != nil {
		return err
	}
	if wake.IsZero() {
		return nil
	}
	return os.WriteFile(wakeAlarmPath, []byte(fmt.Sprintf("%d\n", wake.Unix())), 0o644)
}

// ApplyPowerRecoveryPolicy applies AC power recovery policy via IPMI chassis policy when BMC is available.
func ApplyPowerRecoveryPolicy(ctx context.Context, mode string) (supported bool, backend string) {
	if _, err := os.Stat("/dev/ipmi0"); err != nil {
		return false, "unavailable"
	}
	ipmiMode := "previous"
	switch mode {
	case "always_on":
		ipmiMode = "always-on"
	case "always_off":
		ipmiMode = "always-off"
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(cctx, "ipmitool", "chassis", "policy", ipmiMode).Run()
	return true, "ipmi"
}

// TriggerHardwareBeep triggers the host PC speaker if present (safe no-op when absent in VMs).
func TriggerHardwareBeep(reason string) (supported bool, triggered bool, detail string) {
	if _, err := exec.LookPath("beep"); err == nil {
		if exec.Command("beep", "-f", "880", "-l", "120").Run() == nil {
			return true, true, "triggered via beep (" + reason + ")"
		}
	}
	if f, err := os.OpenFile("/dev/tty0", os.O_WRONLY, 0); err == nil {
		_, werr := f.Write([]byte("\a"))
		_ = f.Close()
		if werr == nil {
			return true, true, "triggered via /dev/tty0 bell (" + reason + ")"
		}
	}
	return false, false, "no physical PC speaker device available"
}

// RenderNUTConfigs writes ephemeral NUT configuration files under dir (default /run/puqnas/nut).
func RenderNUTConfigs(ups UPSConfig, dir string) error {
	if dir == "" {
		dir = "/run/puqnas/nut"
	}
	if !ups.Enabled || ups.Mode == "disabled" {
		_ = os.RemoveAll(dir)
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := strings.TrimSpace(ups.UPSName)
	if name == "" {
		name = "ups"
	}
	driver := strings.TrimSpace(ups.Driver)
	if driver == "" {
		if ups.Mode == "snmp" {
			driver = "snmp-ups"
		} else {
			driver = "usbhid-ups"
		}
	}
	port := strings.TrimSpace(ups.Port)
	if port == "" {
		if ups.Mode == "snmp" {
			port = strings.TrimSpace(ups.RemoteHost)
		} else {
			port = "auto"
		}
	}
	if ups.Mode == "usb_local" || ups.Mode == "snmp" {
		upsConf := fmt.Sprintf("[%s]\n  driver = %s\n  port = %s\n", name, driver, port)
		if ups.Mode == "snmp" && ups.SNMPCommunity != "" {
			upsConf += fmt.Sprintf("  community = %s\n", ups.SNMPCommunity)
		}
		if err := os.WriteFile(filepath.Join(dir, "ups.conf"), []byte(upsConf), 0o600); err != nil {
			return err
		}
	}
	upsdConf := "LISTEN 127.0.0.1 3493\n"
	if ups.NetworkServerEnabled {
		upsdConf = "LISTEN 0.0.0.0 3493\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "upsd.conf"), []byte(upsdConf), 0o600); err != nil {
		return err
	}
	host := strings.TrimSpace(ups.RemoteHost)
	if host == "" || ups.Mode != "net_client" {
		host = "127.0.0.1"
	}
	user := strings.TrimSpace(ups.RemoteUser)
	if user == "" {
		user = "puqmon"
	}
	pass := strings.TrimSpace(ups.RemotePassword)
	if pass == "" {
		pass = "puqnas"
	}
	upsmonConf := fmt.Sprintf("MONITOR %s@%s 1 %s %s primary\nSHUTDOWNCMD \"/sbin/poweroff\"\n", name, host, user, pass)
	return os.WriteFile(filepath.Join(dir, "upsmon.conf"), []byte(upsmonConf), 0o600)
}

// InspectUPSStatus queries upsc when NUT is enabled and upsc is available.
func InspectUPSStatus(ctx context.Context, cfg UPSConfig) UPSLiveStatus {
	st := UPSLiveStatus{LastUpdated: time.Now().UTC().Format(time.RFC3339)}
	if _, err := exec.LookPath("upsc"); err == nil {
		st.Supported = true
	}
	if !cfg.Enabled || cfg.Mode == "disabled" {
		st.Status = "OFFLINE"
		return st
	}
	if !st.Supported {
		st.Status = "OFFLINE"
		st.Error = "nut-client (upsc) binary not installed on host"
		return st
	}
	host := "127.0.0.1"
	if cfg.Mode == "net_client" && strings.TrimSpace(cfg.RemoteHost) != "" {
		host = strings.TrimSpace(cfg.RemoteHost)
	}
	target := fmt.Sprintf("%s@%s", cfg.UPSName, host)
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "upsc", target).CombinedOutput()
	if err != nil {
		st.Status = "OFFLINE"
		st.Error = strings.TrimSpace(string(out))
		return st
	}
	st.Connected = true
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "ups.status":
			st.Status = v
		case "ups.model", "device.model":
			st.Model = v
		case "battery.charge":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				st.BatteryChargePct = int(f)
			}
		case "battery.runtime":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				st.RuntimeSec = int(f)
			}
		case "ups.load":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				st.LoadPct = int(f)
			}
		}
	}
	return st
}
