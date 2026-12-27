// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/system"
)

// ActuatorBackend abstracts hardware fan PWM/duty control and hardware AUTO restoration.
type ActuatorBackend interface {
	Name() string
	Capabilities() BackendCapabilities
	EnterManual(ctx context.Context) error
	SetChannelPWM(ctx context.Context, channelID string, pwmPct int) error
	RestoreAuto(ctx context.Context) error
	SetAllPWM(ctx context.Context, pwmPct int) error
}

// DetectOptions allows overriding sysfs/dev/ipmitool in tests.
type DetectOptions struct {
	SysRoot    string
	DevRoot    string
	IPMIRunner func(ctx context.Context, args ...string) (string, error)
}

func defaultDetectOptions(opts DetectOptions) DetectOptions {
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.DevRoot == "" {
		opts.DevRoot = "/dev"
	}
	if opts.IPMIRunner == nil {
		opts.IPMIRunner = func(ctx context.Context, args ...string) (string, error) {
			return system.RunIPMITool(ctx, 4*1e9, args...)
		}
	}
	return opts
}

// DetectBackend inspects DMI, /dev/ipmi0, and /sys/class/hwmon to choose an appropriate ActuatorBackend.
func DetectBackend(ctx context.Context, preferred string, opts DetectOptions) ActuatorBackend {
	opts = defaultDetectOptions(opts)
	vendor := strings.TrimSpace(readFirstTrimmed(
		filepath.Join(opts.SysRoot, "class", "dmi", "id", "sys_vendor"),
		filepath.Join(opts.SysRoot, "class", "dmi", "id", "board_vendor"),
	))
	product := strings.TrimSpace(readFirstTrimmed(
		filepath.Join(opts.SysRoot, "class", "dmi", "id", "product_name"),
		filepath.Join(opts.SysRoot, "class", "dmi", "id", "board_name"),
	))
	platform := formatPlatformVendorProduct(vendor, product)
	if platform == "" {
		platform = "Generic x86_64 Host"
	}

	lowVendor := strings.ToLower(vendor + " " + product)
	ipmiAvail := system.IPMIDevicePresent(opts.DevRoot)

	pref := strings.ToLower(strings.TrimSpace(preferred))
	tryOrder := []string{pref}
	if pref == "" || pref == "auto" {
		if ipmiAvail {
			switch {
			case strings.Contains(lowVendor, "dell"):
				tryOrder = []string{"ipmi-dell", "hwmon-pwm"}
			case strings.Contains(lowVendor, "supermicro"):
				tryOrder = []string{"ipmi-supermicro", "hwmon-pwm"}
			case strings.Contains(lowVendor, "asrock"):
				tryOrder = []string{"ipmi-asrock", "hwmon-pwm"}
			case strings.Contains(lowVendor, "hpe") || strings.Contains(lowVendor, "hewlett"):
				tryOrder = []string{"ipmi-hpe"}
			default:
				tryOrder = []string{"hwmon-pwm", "ipmi-generic"}
			}
		} else {
			tryOrder = []string{"hwmon-pwm"}
		}
	}

	for _, kind := range tryOrder {
		switch kind {
		case "ipmi-dell":
			if ipmiAvail {
				return newDellIPMIBackend(ctx, platform, opts)
			}
		case "ipmi-supermicro":
			if ipmiAvail {
				return newSupermicroIPMIBackend(ctx, platform, opts)
			}
		case "ipmi-asrock":
			if ipmiAvail {
				return newASRockIPMIBackend(ctx, platform, opts)
			}
		case "ipmi-hpe", "ipmi-generic":
			if ipmiAvail {
				return newReadOnlyIPMIBackend(ctx, platform, kind, opts)
			}
		case "hwmon-pwm":
			if b := newHwmonPWMBackend(platform, opts); b != nil && len(b.channels) > 0 {
				return b
			}
		}
	}

	return &readOnlyBackend{
		caps: BackendCapabilities{
			Platform:        platform,
			DetectedBackend: "read-only",
			Controllable:    false,
			Reason:          "No controllable hardware PWM or supported BMC fan controller detected on this host.",
			Channels:        []FanChannelInfo{},
		},
	}
}

// EmergencyRestoreHardwareAuto returns any controllable hwmon/IPMI channels to hardware AUTO on shutdown.
func EmergencyRestoreHardwareAuto(ctx context.Context) {
	opts := defaultDetectOptions(DetectOptions{})
	if system.IPMIDevicePresent(opts.DevRoot) {
		b := DetectBackend(ctx, "auto", opts)
		if b.Capabilities().Controllable {
			_ = b.RestoreAuto(ctx)
		}
	}
	if hw := newHwmonPWMBackend("Host", opts); hw != nil && len(hw.channels) > 0 {
		_ = hw.RestoreAuto(ctx)
	}
}

type readOnlyBackend struct {
	caps BackendCapabilities
}

func (r *readOnlyBackend) Name() string                      { return r.caps.DetectedBackend }
func (r *readOnlyBackend) Capabilities() BackendCapabilities { return r.caps }
func (r *readOnlyBackend) EnterManual(context.Context) error {
	return fmt.Errorf("hardware fan control is read-only (%s)", r.caps.Reason)
}
func (r *readOnlyBackend) SetChannelPWM(context.Context, string, int) error {
	return fmt.Errorf("hardware fan control is read-only (%s)", r.caps.Reason)
}
func (r *readOnlyBackend) RestoreAuto(context.Context) error     { return nil }
func (r *readOnlyBackend) SetAllPWM(context.Context, int) error { return nil }

func newReadOnlyIPMIBackend(ctx context.Context, platform, kind string, opts DetectOptions) ActuatorBackend {
	channels := discoverIPMIFanChannels(ctx, opts.IPMIRunner, kind, false)
	reason := "Vendor BMC does not expose safe open raw PWM control; operating in read-only SDR monitoring mode."
	if kind == "ipmi-hpe" {
		reason = "HPE iLO BMC thermal control is proprietary; operating in read-only SDR monitoring mode."
	}
	return &readOnlyBackend{
		caps: BackendCapabilities{
			Platform:        platform,
			DetectedBackend: kind,
			Controllable:    false,
			Reason:          reason,
			Channels:        channels,
		},
	}
}

// --- hwmon-pwm backend ---

type hwmonChannel struct {
	info        FanChannelInfo
	pwmPath     string
	enablePath  string
	savedEnable string
}

type hwmonPWMBackend struct {
	platform string
	channels []hwmonChannel
	byID     map[string]*hwmonChannel
}

func newHwmonPWMBackend(platform string, opts DetectOptions) *hwmonPWMBackend {
	hwRoot := filepath.Join(opts.SysRoot, "class", "hwmon")
	entries, err := os.ReadDir(hwRoot)
	if err != nil {
		return nil
	}
	b := &hwmonPWMBackend{
		platform: platform,
		byID:     make(map[string]*hwmonChannel),
	}
	for _, ent := range entries {
		dir := filepath.Join(hwRoot, ent.Name())
		chip := readTrimmed(filepath.Join(dir, "name"))
		if chip == "" {
			chip = ent.Name()
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, f := range files {
			fn := f.Name()
			if !strings.HasPrefix(fn, "pwm") || strings.Contains(fn, "_") {
				continue
			}
			idxStr := strings.TrimPrefix(fn, "pwm")
			pwmPath := filepath.Join(dir, fn)
			enablePath := filepath.Join(dir, "pwm"+idxStr+"_enable")
			id := fmt.Sprintf("hwmon:%s:pwm%s", strings.ToLower(chip), idxStr)
			label := readTrimmed(filepath.Join(dir, "fan"+idxStr+"_label"))
			if label == "" {
				label = fmt.Sprintf("%s PWM %s", chip, idxStr)
			}

			var curPWM *int
			if raw := readTrimmed(pwmPath); raw != "" {
				if v, err := strconv.Atoi(raw); err == nil && v >= 0 && v <= 255 {
					p := (v*100 + 127) / 255
					curPWM = &p
				}
			}
			var curRPM *int
			if raw := readTrimmed(filepath.Join(dir, "fan"+idxStr+"_input")); raw != "" {
				if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
					curRPM = &v
				}
			}

			controllable := isWritableFile(pwmPath)
			savedEn := readTrimmed(enablePath)
			ch := hwmonChannel{
				info: FanChannelInfo{
					ID:           id,
					Name:         label,
					Backend:      "hwmon-pwm",
					Controllable: controllable,
					CurrentPWM:   curPWM,
					CurrentRPM:   curRPM,
					HwmonPath:    pwmPath,
				},
				pwmPath:     pwmPath,
				enablePath:  enablePath,
				savedEnable: savedEn,
			}
			b.channels = append(b.channels, ch)
			b.byID[id] = &b.channels[len(b.channels)-1]
		}
	}
	sort.Slice(b.channels, func(i, j int) bool {
		return b.channels[i].info.ID < b.channels[j].info.ID
	})
	return b
}

func (b *hwmonPWMBackend) Name() string { return "hwmon-pwm" }

func (b *hwmonPWMBackend) Capabilities() BackendCapabilities {
	out := make([]FanChannelInfo, 0, len(b.channels))
	anyCtrl := false
	for _, ch := range b.channels {
		out = append(out, ch.info)
		if ch.info.Controllable {
			anyCtrl = true
		}
	}
	reason := ""
	if !anyCtrl {
		reason = "hwmon PWM channels are exposed read-only by firmware/EC."
	}
	return BackendCapabilities{
		Platform:        b.platform,
		DetectedBackend: "hwmon-pwm",
		Controllable:    anyCtrl,
		Reason:          reason,
		Channels:        out,
	}
}

func (b *hwmonPWMBackend) EnterManual(context.Context) error {
	for i := range b.channels {
		ch := &b.channels[i]
		if !ch.info.Controllable {
			continue
		}
		if ch.savedEnable == "" {
			ch.savedEnable = readTrimmed(ch.enablePath)
		}
		if _, err := os.Stat(ch.enablePath); err == nil {
			if err := os.WriteFile(ch.enablePath, []byte("1"), 0o644); err != nil {
				return fmt.Errorf("enable manual PWM on %s: %w", ch.info.ID, err)
			}
		}
	}
	return nil
}

func (b *hwmonPWMBackend) SetChannelPWM(_ context.Context, channelID string, pwmPct int) error {
	ch, ok := b.byID[channelID]
	if !ok {
		return fmt.Errorf("unknown hwmon PWM channel %s", channelID)
	}
	if !ch.info.Controllable {
		return fmt.Errorf("hwmon channel %s is read-only", channelID)
	}
	if _, err := os.Stat(ch.enablePath); err == nil {
		if cur := readTrimmed(ch.enablePath); cur != "1" {
			if err := os.WriteFile(ch.enablePath, []byte("1"), 0o644); err != nil {
				return err
			}
		}
	}
	rawVal := (clampPWM(pwmPct) * 255) / 100
	return os.WriteFile(ch.pwmPath, []byte(strconv.Itoa(rawVal)), 0o644)
}

func (b *hwmonPWMBackend) RestoreAuto(context.Context) error {
	var firstErr error
	for i := range b.channels {
		ch := &b.channels[i]
		if !ch.info.Controllable {
			continue
		}
		if _, err := os.Stat(ch.enablePath); err == nil {
			target := ch.savedEnable
			if target == "" || target == "1" {
				target = "2"
			}
			if err := os.WriteFile(ch.enablePath, []byte(target), 0o644); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (b *hwmonPWMBackend) SetAllPWM(ctx context.Context, pwmPct int) error {
	for _, ch := range b.channels {
		if ch.info.Controllable {
			if err := b.SetChannelPWM(ctx, ch.info.ID, pwmPct); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- ipmi-dell backend ---

type dellIPMIBackend struct {
	platform string
	runner   func(ctx context.Context, args ...string) (string, error)
	channels []FanChannelInfo
	locked   bool
	reason   string
}

func newDellIPMIBackend(ctx context.Context, platform string, opts DetectOptions) *dellIPMIBackend {
	channels := discoverIPMIFanChannels(ctx, opts.IPMIRunner, "ipmi-dell", true)
	if len(channels) == 0 {
		channels = []FanChannelInfo{{
			ID:           "ipmi-dell:0xff",
			Name:         "All Chassis Fans (Global)",
			Backend:      "ipmi-dell",
			Controllable: true,
			IPMIChannel:  "0xff",
		}}
	}
	return &dellIPMIBackend{
		platform: platform,
		runner:   opts.IPMIRunner,
		channels: channels,
	}
}

func (b *dellIPMIBackend) Name() string { return "ipmi-dell" }

func (b *dellIPMIBackend) Capabilities() BackendCapabilities {
	return BackendCapabilities{
		Platform:        b.platform,
		DetectedBackend: "ipmi-dell",
		Controllable:    !b.locked,
		Reason:          b.reason,
		Channels:        append([]FanChannelInfo(nil), b.channels...),
	}
}

func (b *dellIPMIBackend) EnterManual(ctx context.Context) error {
	out, err := b.runner(ctx, "raw", "0x30", "0x30", "0x01", "0x00")
	if err != nil {
		b.locked = true
		b.reason = fmt.Sprintf("BMC rejected raw manual fan control (newer iDRAC firmware may block IPMI 0x30 0x30): %s", strings.TrimSpace(out))
		for i := range b.channels {
			b.channels[i].Controllable = false
		}
		return fmt.Errorf("%s: %w", b.reason, err)
	}
	return nil
}

func (b *dellIPMIBackend) SetChannelPWM(ctx context.Context, channelID string, pwmPct int) error {
	if b.locked {
		return fmt.Errorf("ipmi-dell is locked: %s", b.reason)
	}
	fanHex := "0xff"
	for _, ch := range b.channels {
		if ch.ID == channelID && ch.IPMIChannel != "" {
			fanHex = ch.IPMIChannel
			break
		}
	}
	pwmHex := fmt.Sprintf("0x%02x", clampPWM(pwmPct))
	if out, err := b.runner(ctx, "raw", "0x30", "0x30", "0x02", fanHex, pwmHex); err != nil {
		return fmt.Errorf("ipmi-dell set %s=%d%% (%s): %w", fanHex, pwmPct, strings.TrimSpace(out), err)
	}
	return nil
}

func (b *dellIPMIBackend) RestoreAuto(ctx context.Context) error {
	_, err := b.runner(ctx, "raw", "0x30", "0x30", "0x01", "0x01")
	return err
}

func (b *dellIPMIBackend) SetAllPWM(ctx context.Context, pwmPct int) error {
	return b.SetChannelPWM(ctx, "ipmi-dell:0xff", pwmPct)
}

// --- ipmi-supermicro backend ---

type supermicroIPMIBackend struct {
	platform  string
	runner    func(ctx context.Context, args ...string) (string, error)
	channels  []FanChannelInfo
	savedMode string
}

func newSupermicroIPMIBackend(_ context.Context, platform string, opts DetectOptions) *supermicroIPMIBackend {
	return &supermicroIPMIBackend{
		platform: platform,
		runner:   opts.IPMIRunner,
		channels: []FanChannelInfo{
			{ID: "ipmi-supermicro:0x00", Name: "Zone 0 - CPU / System Fans", Backend: "ipmi-supermicro", Controllable: true, IPMIChannel: "0x00"},
			{ID: "ipmi-supermicro:0x01", Name: "Zone 1 - Peripheral / Drive Fans", Backend: "ipmi-supermicro", Controllable: true, IPMIChannel: "0x01"},
		},
	}
}

func (b *supermicroIPMIBackend) Name() string { return "ipmi-supermicro" }

func (b *supermicroIPMIBackend) Capabilities() BackendCapabilities {
	return BackendCapabilities{
		Platform:        b.platform,
		DetectedBackend: "ipmi-supermicro",
		Controllable:    true,
		Warning:         "Supermicro BMC enforces LCR/LNR minimum RPM thresholds; setting Min PWM too low may cause BMC to pulse fans to 100%.",
		Channels:        append([]FanChannelInfo(nil), b.channels...),
	}
}

func (b *supermicroIPMIBackend) EnterManual(ctx context.Context) error {
	if b.savedMode == "" {
		if out, err := b.runner(ctx, "raw", "0x30", "0x45", "0x00"); err == nil {
			fields := strings.Fields(strings.TrimSpace(out))
			if len(fields) > 0 {
				b.savedMode = "0x" + fields[0]
			}
		}
	}
	_, err := b.runner(ctx, "raw", "0x30", "0x45", "0x01", "0x01")
	return err
}

func (b *supermicroIPMIBackend) SetChannelPWM(ctx context.Context, channelID string, pwmPct int) error {
	zoneHex := "0x00"
	if strings.HasSuffix(channelID, "0x01") {
		zoneHex = "0x01"
	}
	pwmHex := fmt.Sprintf("0x%02x", clampPWM(pwmPct))
	_, err := b.runner(ctx, "raw", "0x30", "0x70", "0x66", "0x01", zoneHex, pwmHex)
	return err
}

func (b *supermicroIPMIBackend) RestoreAuto(ctx context.Context) error {
	mode := b.savedMode
	if mode == "" || mode == "0x01" {
		mode = "0x02" // Optimal
	}
	_, err := b.runner(ctx, "raw", "0x30", "0x45", "0x01", mode)
	return err
}

func (b *supermicroIPMIBackend) SetAllPWM(ctx context.Context, pwmPct int) error {
	if err := b.SetChannelPWM(ctx, "ipmi-supermicro:0x00", pwmPct); err != nil {
		return err
	}
	return b.SetChannelPWM(ctx, "ipmi-supermicro:0x01", pwmPct)
}

// --- ipmi-asrock backend ---

type asrockIPMIBackend struct {
	platform string
	runner   func(ctx context.Context, args ...string) (string, error)
	channels []FanChannelInfo
}

func newASRockIPMIBackend(ctx context.Context, platform string, opts DetectOptions) *asrockIPMIBackend {
	channels := discoverIPMIFanChannels(ctx, opts.IPMIRunner, "ipmi-asrock", true)
	if len(channels) == 0 {
		for i := 0; i < 4; i++ {
			channels = append(channels, FanChannelInfo{
				ID:           fmt.Sprintf("ipmi-asrock:0x%02x", i),
				Name:         fmt.Sprintf("ASRock Fan %d", i+1),
				Backend:      "ipmi-asrock",
				Controllable: true,
				IPMIChannel:  fmt.Sprintf("0x%02x", i),
			})
		}
	}
	return &asrockIPMIBackend{platform: platform, runner: opts.IPMIRunner, channels: channels}
}

func (b *asrockIPMIBackend) Name() string { return "ipmi-asrock" }
func (b *asrockIPMIBackend) Capabilities() BackendCapabilities {
	return BackendCapabilities{
		Platform:        b.platform,
		DetectedBackend: "ipmi-asrock",
		Controllable:    true,
		Channels:        append([]FanChannelInfo(nil), b.channels...),
	}
}
func (b *asrockIPMIBackend) EnterManual(context.Context) error { return nil }
func (b *asrockIPMIBackend) SetChannelPWM(ctx context.Context, channelID string, pwmPct int) error {
	idx := 0
	for i, ch := range b.channels {
		if ch.ID == channelID {
			idx = i
			break
		}
	}
	args := []string{"raw", "0x3a", "0x01"}
	p := clampPWM(pwmPct)
	if p == 0 {
		p = 1 // 0x00 means Auto in ASRock IPMI raw protocol
	}
	for i := 0; i < 8; i++ {
		if i == idx {
			args = append(args, fmt.Sprintf("0x%02x", p))
		} else {
			args = append(args, "0x00")
		}
	}
	_, err := b.runner(ctx, args...)
	return err
}
func (b *asrockIPMIBackend) RestoreAuto(ctx context.Context) error {
	_, err := b.runner(ctx, "raw", "0x3a", "0x01", "0x00", "0x00", "0x00", "0x00", "0x00", "0x00", "0x00", "0x00")
	return err
}
func (b *asrockIPMIBackend) SetAllPWM(ctx context.Context, pwmPct int) error {
	p := fmt.Sprintf("0x%02x", clampPWM(pwmPct))
	_, err := b.runner(ctx, "raw", "0x3a", "0x01", p, p, p, p, p, p, p, p)
	return err
}

func discoverIPMIFanChannels(ctx context.Context, runner func(context.Context, ...string) (string, error), backendName string, controllable bool) []FanChannelInfo {
	out, err := runner(ctx, "sdr", "type", "fan")
	if err != nil {
		return nil
	}
	recs := system.ParseIPMISDRList(out)
	channels := make([]FanChannelInfo, 0, len(recs))
	for i, r := range recs {
		if r.Status == "ns" {
			continue
		}
		var rpmPtr *int
		if r.HasNumeric {
			rpm := int(r.Value)
			rpmPtr = &rpm
		}
		chHex := fmt.Sprintf("0x%02x", i)
		channels = append(channels, FanChannelInfo{
			ID:           fmt.Sprintf("%s:%s", backendName, chHex),
			Name:         r.Name,
			Backend:      backendName,
			Controllable: controllable,
			CurrentRPM:   rpmPtr,
			IPMIChannel:  chHex,
		})
	}
	return channels
}

func isWritableFile(path string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func readTrimmed(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func formatPlatformVendorProduct(vendor, product string) string {
	v := strings.TrimSpace(vendor)
	p := strings.TrimSpace(product)
	if v == "" {
		return p
	}
	if p == "" {
		return v
	}
	if strings.EqualFold(p, v) {
		return p
	}
	if len(p) > len(v) && strings.EqualFold(p[:len(v)], v) && (p[len(v)] == ' ' || p[len(v)] == '-' || p[len(v)] == '_') {
		return p
	}
	return v + " " + p
}

func readFirstTrimmed(paths ...string) string {
	for _, p := range paths {
		if v := readTrimmed(p); v != "" {
			return v
		}
	}
	return ""
}
