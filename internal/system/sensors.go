// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const sensorHistoryLimit = 180

// SensorReading describes a single normalized hardware telemetry sensor.
type SensorReading struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Category          string   `json:"category"` // "cpu" | "drive" | "gpu" | "system" | "memory" | "fan" | "voltage" | "power" | "psu"
	Source            string   `json:"source"`   // "hwmon" | "thermal" | "drivetemp" | "smartctl" | "gpu" | "ipmi" | "rapl"
	Chip              string   `json:"chip,omitempty"`
	SourceDetail      string   `json:"source_detail,omitempty"`
	MeasuredAt        string   `json:"measured_at,omitempty"`
	Unit              string   `json:"unit"` // "C" | "RPM" | "%" | "V" | "W" | "state"
	Value             float64  `json:"value"`
	HasNumeric        bool     `json:"has_numeric"`
	TextState         string   `json:"text_state,omitempty"`
	Standby           bool     `json:"standby,omitempty"`
	DiskID            string   `json:"disk_id,omitempty"`
	DiskAliases       []string `json:"disk_aliases,omitempty"`
	DevName           string   `json:"dev_name,omitempty"`
	PWMPercent        *int     `json:"pwm_percent,omitempty"`
	Status            string   `json:"status"` // "normal" | "warning" | "critical" | "standby" | "info"
	WarningThreshold  *float64 `json:"warning_threshold,omitempty"`
	CriticalThreshold *float64 `json:"critical_threshold,omitempty"`
	MinRPMThreshold   *int     `json:"min_rpm_threshold,omitempty"`
	PinnedToWidget    bool     `json:"pinned_to_widget"`
}

// SensorHistoryPoint holds one timestamped sample for sensor sparklines/charts.
type SensorHistoryPoint struct {
	Timestamp int64   `json:"timestamp"`
	Value     float64 `json:"value"`
}

// SensorSummary provides aggregated thermal/power/fan metrics for cards and widgets.
type SensorSummary struct {
	CPUTempC       *float64 `json:"cpu_temp_c,omitempty"`
	MaxDriveTempC  *float64 `json:"max_drive_temp_c,omitempty"`
	MaxGPUTempC    *float64 `json:"max_gpu_temp_c,omitempty"`
	SystemTempC    *float64 `json:"system_temp_c,omitempty"`
	InletTempC      *float64 `json:"inlet_temp_c,omitempty"`
	TotalPowerW     *float64 `json:"total_power_w,omitempty"`
	PowerSource     string   `json:"power_source,omitempty"`
	PowerMeasuredAt string   `json:"power_measured_at,omitempty"`
	ActiveFanCount  int      `json:"active_fan_count"`
	MinFanRPM      *int     `json:"min_fan_rpm,omitempty"`
	MaxFanRPM      *int     `json:"max_fan_rpm,omitempty"`
	FanMode        string   `json:"fan_mode"`
}

// ActiveSensorAlarm describes an active temperature or fan alarm.
type ActiveSensorAlarm struct {
	SensorID    string  `json:"sensor_id"`
	SensorName  string  `json:"sensor_name"`
	Category    string  `json:"category"`
	Severity    string  `json:"severity"` // "warning" | "critical"
	Value       float64 `json:"value"`
	Threshold   float64 `json:"threshold"`
	Unit        string  `json:"unit"`
	Message     string  `json:"message"`
	TriggeredAt string  `json:"triggered_at"`
}

// SensorsSnapshot is the full response payload returned by GET /api/v1/system/sensors.
type SensorsSnapshot struct {
	Timestamp     string                          `json:"timestamp"`
	OverallStatus string                          `json:"overall_status"` // "normal" | "warning" | "critical"
	Summary       SensorSummary                   `json:"summary"`
	Temperatures  []SensorReading                 `json:"temperatures"`
	Fans          []SensorReading                 `json:"fans"`
	Power         []SensorReading                 `json:"power"`
	Voltages      []SensorReading                 `json:"voltages"`
	PSUs          []SensorReading                 `json:"psus"`
	IPMIAvailable bool                            `json:"ipmi_available"`
	BMC           *BMCInfo                        `json:"bmc,omitempty"`
	ActiveAlarms  []ActiveSensorAlarm             `json:"active_alarms"`
	WidgetSensors []SensorReading                 `json:"widget_sensors"`
	History       map[string][]SensorHistoryPoint `json:"history,omitempty"`
}

// SensorCollectorOptions configures sysfs roots and runners (overridable in unit tests).
type SensorCollectorOptions struct {
	SysRoot          string
	DevRoot          string
	DiskPollInterval time.Duration
	IPMIRunner       func(ctx context.Context, args ...string) (string, error)
	SmartctlRunner   func(ctx context.Context, devPath string) (string, int, error)
	DiskDiscoverer   func() []DiskInfo
}

type raplSample struct {
	ts       time.Time
	energyUJ uint64
}

// SensorCollector gathers fast OS/GPU/IPMI telemetry and slow non-waking disk temperatures.
type SensorCollector struct {
	mu   sync.Mutex
	opts SensorCollectorOptions

	gpuCollector *GPUCollector
	raplPrev     map[string]raplSample

	lastDiskPoll  time.Time
	cachedDisks   []SensorReading
	lastIPMISlow  time.Time
	ipmiForceFull bool
	cachedIPMIRec []IPMISDRRecord
	lastBMCInfoAt time.Time
	cachedBMC     *BMCInfo
	dcmiSupported *bool
	lastDCMICheck time.Time

	history map[string][]SensorHistoryPoint
	last    SensorsSnapshot
	hasLast bool
}

// NewSensorCollector creates a SensorCollector with safe defaults.
func NewSensorCollector(opts SensorCollectorOptions) *SensorCollector {
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.DevRoot == "" {
		opts.DevRoot = "/dev"
	}
	if opts.DiskPollInterval <= 0 {
		opts.DiskPollInterval = 60 * time.Second
	}
	if opts.IPMIRunner == nil {
		opts.IPMIRunner = func(ctx context.Context, args ...string) (string, error) {
			return RunIPMITool(ctx, 4*time.Second, args...)
		}
	}
	if opts.SmartctlRunner == nil {
		opts.SmartctlRunner = runSmartctlStandbyCheck
	}
	if opts.DiskDiscoverer == nil {
		opts.DiskDiscoverer = func() []DiskInfo {
			return discoverDisks(filepath.Join(opts.SysRoot, "block"), filepath.Join(opts.DevRoot, "disk", "by-path"))
		}
	}
	return &SensorCollector{
		opts:         opts,
		gpuCollector: NewGPUCollector(),
		raplPrev:     make(map[string]raplSample),
		history:      make(map[string][]SensorHistoryPoint),
	}
}

// NotifyPWMChanged marks IPMI fan/other SDR cache as needing refresh on the next fast poll.
func (c *SensorCollector) NotifyPWMChanged() {
	c.mu.Lock()
	c.ipmiForceFull = true
	c.mu.Unlock()
}

// Collect samples fast sensors (hwmon, RAPL, thermal fallback, GPU, IPMI) and slow disk sensors (when due).
func (c *SensorCollector) Collect(ctx context.Context, forceDiskPoll bool, fanMode string, includeHistory bool) SensorsSnapshot {
	now := time.Now().UTC()
	if fanMode == "" {
		fanMode = "Hardware Auto"
	}

	// 1. Hardware hwmon sensors (CPU, MB, fans, voltages, acpi_power_meter, standalone chips).
	blockHwmonDirs := c.findBlockHwmonDirs()
	temps, fans, powers, volts := c.scanHwmon(blockHwmonDirs)

	// 2. RAPL power fallback if no hwmon power sensor was found.
	if len(powers) == 0 {
		powers = append(powers, c.scanRAPL(now)...)
	}

	// 3. Thermal zone fallback when hwmon has no CPU/system temperature sensors.
	if len(temps) == 0 {
		temps = append(temps, c.scanThermalZones()...)
	}

	// 4. GPU telemetry (reusing GPUCollector).
	gpus := c.gpuCollector.Collect(GPUProbeOptions{
		SysRoot: c.opts.SysRoot,
		DevRoot: c.opts.DevRoot,
	})
	for _, g := range gpus {
		if g.TempCelsius > 0 {
			temps = append(temps, SensorReading{
				ID:         fmt.Sprintf("gpu:%d", g.Index),
				Name:       fmt.Sprintf("GPU %d (%s)", g.Index, g.Name),
				Category:   "gpu",
				Source:     "gpu",
				Chip:       g.Driver,
				Unit:       "C",
				Value:      roundOneDecimal(g.TempCelsius),
				HasNumeric: true,
				Status:     "normal",
			})
		}
		if g.PowerWatts > 0 {
			powers = append(powers, SensorReading{
				ID:           fmt.Sprintf("gpu:%d:power", g.Index),
				Name:         fmt.Sprintf("GPU %d Power", g.Index),
				Category:     "power",
				Source:       "gpu",
				Chip:         g.Driver,
				SourceDetail: "GPU Telemetry",
				MeasuredAt:   now.Format(time.RFC3339),
				Unit:         "W",
				Value:        roundOneDecimal(g.PowerWatts),
				HasNumeric:   true,
				Status:       "normal",
			})
		}
		if g.FanPercent > 0 {
			fans = append(fans, SensorReading{
				ID:         fmt.Sprintf("gpu:%d:fan", g.Index),
				Name:       fmt.Sprintf("GPU %d Fan", g.Index),
				Category:   "fan",
				Source:     "gpu",
				Chip:       g.Driver,
				Unit:       "%",
				Value:      float64(g.FanPercent),
				HasNumeric: true,
				Status:     "normal",
			})
		}
	}

	// 5. Slow disk temperature poll (without waking standby HDDs).
	diskSensors := c.collectDiskSensors(ctx, now, forceDiskPoll)
	temps = append(temps, diskSensors...)

	// 6. Optional IPMI/BMC telemetry (strictly silent no-op when /dev/ipmi0 is absent).
	ipmiAvailable := IPMIDevicePresent(c.opts.DevRoot)
	var bmcInfo *BMCInfo
	psus := make([]SensorReading, 0)
	if ipmiAvailable {
		ipmiTemps, ipmiFans, ipmiPowers, ipmiVolts, ipmiPSUs, bmc := c.collectIPMI(ctx, now)
		temps = append(temps, ipmiTemps...)
		fans = append(fans, ipmiFans...)
		powers = append(powers, ipmiPowers...)
		volts = append(volts, ipmiVolts...)
		psus = append(psus, ipmiPSUs...)
		bmcInfo = bmc
	}

	sortReadings(temps)
	sortReadings(fans)
	sortReadings(powers)
	sortReadings(volts)
	sortReadings(psus)

	snap := SensorsSnapshot{
		Timestamp:     now.Format(time.RFC3339),
		OverallStatus: "normal",
		Summary: SensorSummary{
			FanMode: fanMode,
		},
		Temperatures:  temps,
		Fans:          fans,
		Power:         powers,
		Voltages:      volts,
		PSUs:          psus,
		IPMIAvailable: ipmiAvailable,
		BMC:           bmcInfo,
		ActiveAlarms:  []ActiveSensorAlarm{},
		WidgetSensors: []SensorReading{},
	}

	c.recordHistory(now.Unix(), temps, fans, powers)
	computeSensorSummary(&snap)
	snap.WidgetSensors = selectWidgetSensors(&snap)

	if includeHistory {
		snap.History = c.copyHistory()
	}

	c.mu.Lock()
	c.last = snap
	c.hasLast = true
	c.mu.Unlock()

	return snap
}

// LastSnapshot returns the most recent cached snapshot (or collects a fresh one if none exists).
func (c *SensorCollector) LastSnapshot() (SensorsSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasLast {
		return SensorsSnapshot{}, false
	}
	return c.last, true
}

func (c *SensorCollector) findBlockHwmonDirs() map[string]bool {
	out := make(map[string]bool)
	blockDir := filepath.Join(c.opts.SysRoot, "block")
	entries, err := os.ReadDir(blockDir)
	if err != nil {
		return out
	}
	for _, ent := range entries {
		for _, sub := range []string{
			filepath.Join(blockDir, ent.Name(), "device", "hwmon"),
			filepath.Join(blockDir, ent.Name(), "device", "device", "hwmon"),
		} {
			hEnts, err := os.ReadDir(sub)
			if err != nil {
				continue
			}
			for _, h := range hEnts {
				if realPath, err := filepath.EvalSymlinks(filepath.Join(sub, h.Name())); err == nil {
					out[realPath] = true
				}
			}
		}
	}
	return out
}

func (c *SensorCollector) scanHwmon(blockHwmonDirs map[string]bool) (temps, fans, powers, volts []SensorReading) {
	temps = make([]SensorReading, 0)
	fans = make([]SensorReading, 0)
	powers = make([]SensorReading, 0)
	volts = make([]SensorReading, 0)

	hwDir := filepath.Join(c.opts.SysRoot, "class", "hwmon")
	entries, err := os.ReadDir(hwDir)
	if err != nil {
		return
	}

	type hwEntry struct {
		dir      string
		realDir  string
		chip     string
		slotHint string
	}
	var hwList []hwEntry
	chipCounts := make(map[string]int)
	for _, ent := range entries {
		dir := filepath.Join(hwDir, ent.Name())
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			realDir = dir
		}
		if blockHwmonDirs[realDir] {
			continue
		}
		chip := readTrimmedFile(filepath.Join(dir, "name"))
		if chip == "" {
			chip = ent.Name()
		}
		if chip == "drivetemp" || chip == "nvme" {
			continue
		}
		chipSlug := strings.ToLower(ipmiSlug(chip))
		if chipSlug == "" {
			chipSlug = ent.Name()
		}
		chipCounts[chipSlug]++
		slotHint := ""
		if devLink, err := os.Readlink(filepath.Join(dir, "device")); err == nil {
			slotHint = filepath.Base(devLink)
		}
		hwList = append(hwList, hwEntry{dir: dir, realDir: realDir, chip: chip, slotHint: slotHint})
	}

	sort.Slice(hwList, func(i, j int) bool {
		if hwList[i].chip != hwList[j].chip {
			return hwList[i].chip < hwList[j].chip
		}
		return hwList[i].slotHint < hwList[j].slotHint
	})

	chipSeen := make(map[string]int)
	for _, hw := range hwList {
		chipSlug := strings.ToLower(ipmiSlug(hw.chip))
		if chipSlug == "" {
			chipSlug = "hwmon"
		}
		idx := chipSeen[chipSlug]
		chipSeen[chipSlug] = idx + 1
		chipKey := chipSlug
		if chipCounts[chipSlug] > 1 {
			chipKey = fmt.Sprintf("%s%d", chipSlug, idx)
		}

		// Read PWM channels first so fans can expose paired PWM%.
		pwmByIndex := make(map[string]int)
		if files, err := os.ReadDir(hw.dir); err == nil {
			for _, f := range files {
				fn := f.Name()
				if strings.HasPrefix(fn, "pwm") && !strings.Contains(fn, "_") {
					num := strings.TrimPrefix(fn, "pwm")
					if raw := readTrimmedFile(filepath.Join(hw.dir, fn)); raw != "" {
						if v, err := strconv.Atoi(raw); err == nil && v >= 0 && v <= 255 {
							pwmByIndex[num] = (v*100 + 127) / 255
						}
					}
				}
			}
		}

		files, err := os.ReadDir(hw.dir)
		if err != nil {
			continue
		}
		for _, f := range files {
			fn := f.Name()
			switch {
			case strings.HasPrefix(fn, "temp") && strings.HasSuffix(fn, "_input"):
				idxStr := strings.TrimSuffix(strings.TrimPrefix(fn, "temp"), "_input")
				raw := readTrimmedFile(filepath.Join(hw.dir, fn))
				milli, err := strconv.ParseFloat(raw, 64)
				if err != nil {
					continue
				}
				valC := roundOneDecimal(milli / 1000.0)
				if valC <= -50 || valC >= 180 {
					continue
				}
				label := readTrimmedFile(filepath.Join(hw.dir, "temp"+idxStr+"_label"))
				if label == "" {
					label = fmt.Sprintf("%s Temp %s", hw.chip, idxStr)
				} else if chipCounts[chipSlug] > 1 {
					label = fmt.Sprintf("%s #%d %s", hw.chip, idx, label)
				}
				cat := classifyTempCategory(hw.chip, label)
				temps = append(temps, SensorReading{
					ID:         fmt.Sprintf("hwmon:%s:temp%s", chipKey, idxStr),
					Name:       label,
					Category:   cat,
					Source:     "hwmon",
					Chip:       hw.chip,
					Unit:       "C",
					Value:      valC,
					HasNumeric: true,
					Status:     "normal",
				})

			case strings.HasPrefix(fn, "fan") && strings.HasSuffix(fn, "_input"):
				idxStr := strings.TrimSuffix(strings.TrimPrefix(fn, "fan"), "_input")
				raw := readTrimmedFile(filepath.Join(hw.dir, fn))
				rpm, err := strconv.ParseFloat(raw, 64)
				if err != nil || rpm < 0 || rpm > 40000 {
					continue
				}
				label := readTrimmedFile(filepath.Join(hw.dir, "fan"+idxStr+"_label"))
				if label == "" {
					label = fmt.Sprintf("Fan %s (%s)", idxStr, hw.chip)
				}
				var pwmPtr *int
				if p, ok := pwmByIndex[idxStr]; ok {
					pv := p
					pwmPtr = &pv
				}
				fans = append(fans, SensorReading{
					ID:         fmt.Sprintf("hwmon:%s:fan%s", chipKey, idxStr),
					Name:       label,
					Category:   "fan",
					Source:     "hwmon",
					Chip:       hw.chip,
					Unit:       "RPM",
					Value:      rpm,
					HasNumeric: true,
					PWMPercent: pwmPtr,
					Status:     "normal",
				})

			case strings.HasPrefix(fn, "power") && (strings.HasSuffix(fn, "_average") || strings.HasSuffix(fn, "_input")):
				isAvg := strings.HasSuffix(fn, "_average")
				idxStr := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(fn, "power"), "_average"), "_input")
				if !isAvg {
					if _, err := os.Stat(filepath.Join(hw.dir, "power"+idxStr+"_average")); err == nil {
						continue
					}
				}
				raw := readTrimmedFile(filepath.Join(hw.dir, fn))
				uw, err := strconv.ParseFloat(raw, 64)
				if err != nil || uw < 0 || uw > 1e10 {
					continue
				}
				label := readTrimmedFile(filepath.Join(hw.dir, "power"+idxStr+"_label"))
				if label == "" {
					if hw.chip == "acpi_power_meter" || strings.Contains(hw.chip, "power_meter") {
						label = "System Power (ACPI)"
					} else {
						label = fmt.Sprintf("%s Power %s", hw.chip, idxStr)
					}
				}
				srcDetail := "hwmon (" + hw.chip + ")"
				if hw.chip == "acpi_power_meter" || strings.Contains(hw.chip, "power_meter") {
					srcDetail = "ACPI Power Meter"
				}
				powers = append(powers, SensorReading{
					ID:           fmt.Sprintf("hwmon:%s:power%s", chipKey, idxStr),
					Name:         label,
					Category:     "power",
					Source:       "hwmon",
					Chip:         hw.chip,
					SourceDetail: srcDetail,
					MeasuredAt:   time.Now().UTC().Format(time.RFC3339),
					Unit:         "W",
					Value:        roundOneDecimal(uw / 1e6),
					HasNumeric:   true,
					Status:       "normal",
				})

			case strings.HasPrefix(fn, "in") && strings.HasSuffix(fn, "_input"):
				idxStr := strings.TrimSuffix(strings.TrimPrefix(fn, "in"), "_input")
				label := readTrimmedFile(filepath.Join(hw.dir, "in"+idxStr+"_label"))
				if label == "" {
					continue
				}
				raw := readTrimmedFile(filepath.Join(hw.dir, fn))
				mv, err := strconv.ParseFloat(raw, 64)
				if err != nil || mv <= 0 || mv > 60000 {
					continue
				}
				volts = append(volts, SensorReading{
					ID:         fmt.Sprintf("hwmon:%s:in%s", chipKey, idxStr),
					Name:       label,
					Category:   "voltage",
					Source:     "hwmon",
					Chip:       hw.chip,
					Unit:       "V",
					Value:      roundTwoDecimals(mv / 1000.0),
					HasNumeric: true,
					Status:     "normal",
				})
			}
		}
	}
	return
}

func (c *SensorCollector) scanRAPL(now time.Time) []SensorReading {
	raplRoot := filepath.Join(c.opts.SysRoot, "class", "powercap")
	entries, err := os.ReadDir(raplRoot)
	if err != nil {
		return nil
	}
	var out []SensorReading
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "intel-rapl:") || strings.Count(name, ":") != 1 {
			continue
		}
		energyRaw := readTrimmedFile(filepath.Join(raplRoot, name, "energy_uj"))
		if energyRaw == "" {
			continue
		}
		uj, err := strconv.ParseUint(energyRaw, 10, 64)
		if err != nil {
			continue
		}
		domainName := readTrimmedFile(filepath.Join(raplRoot, name, "name"))
		if domainName == "" {
			domainName = "CPU Package Power"
		} else {
			domainName = "RAPL " + domainName
		}
		prev, ok := c.raplPrev[name]
		c.raplPrev[name] = raplSample{ts: now, energyUJ: uj}
		if ok && uj >= prev.energyUJ {
			dt := now.Sub(prev.ts).Seconds()
			if dt >= 0.5 && dt <= 60 {
				watts := float64(uj-prev.energyUJ) / 1e6 / dt
				if watts >= 0 && watts < 2000 {
					out = append(out, SensorReading{
						ID:           "rapl:" + strings.ReplaceAll(name, ":", "_"),
						Name:         domainName,
						Category:     "power",
						Source:       "rapl",
						Chip:         "intel_rapl",
						SourceDetail: "Intel RAPL",
						MeasuredAt:   now.Format(time.RFC3339),
						Unit:         "W",
						Value:        roundOneDecimal(watts),
						HasNumeric:   true,
						Status:       "normal",
					})
				}
			}
		}
	}
	return out
}

func (c *SensorCollector) scanThermalZones() []SensorReading {
	tzDir := filepath.Join(c.opts.SysRoot, "class", "thermal")
	entries, err := os.ReadDir(tzDir)
	if err != nil {
		return nil
	}
	var out []SensorReading
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "thermal_zone") {
			continue
		}
		raw := readTrimmedFile(filepath.Join(tzDir, ent.Name(), "temp"))
		milli, err := strconv.ParseFloat(raw, 64)
		if err != nil || milli <= 0 || milli > 180000 {
			continue
		}
		tzType := readTrimmedFile(filepath.Join(tzDir, ent.Name(), "type"))
		if tzType == "" {
			tzType = ent.Name()
		}
		cat := classifyTempCategory(tzType, tzType)
		out = append(out, SensorReading{
			ID:         "thermal:" + ent.Name(),
			Name:       tzType,
			Category:   cat,
			Source:     "thermal",
			Chip:       tzType,
			Unit:       "C",
			Value:      roundOneDecimal(milli / 1000.0),
			HasNumeric: true,
			Status:     "normal",
		})
	}
	return out
}

func (c *SensorCollector) collectDiskSensors(ctx context.Context, now time.Time, force bool) []SensorReading {
	c.mu.Lock()
	if !force && !c.lastDiskPoll.IsZero() && now.Sub(c.lastDiskPoll) < c.opts.DiskPollInterval && c.cachedDisks != nil {
		cp := append([]SensorReading(nil), c.cachedDisks...)
		c.mu.Unlock()
		return cp
	}
	c.mu.Unlock()

	disks := c.opts.DiskDiscoverer()
	byIDMap := scanDiskByIDLinks(filepath.Join(c.opts.DevRoot, "disk", "by-id"))
	out := make([]SensorReading, 0, len(disks))

	for _, d := range disks {
		if d.IsBootUSB {
			continue
		}
		byID := byIDMap[d.Name]
		stableID := d.Name
		switch {
		case byID != "":
			stableID = "by-id:" + byID
		case d.DiskUUID != "":
			stableID = d.DiskUUID
		case d.Serial != "":
			stableID = "serial:" + d.Serial
		case d.ByPath != "":
			stableID = "by-path:" + d.ByPath
		}

		var aliases []string
		for _, a := range []string{stableID, "disk:" + stableID, d.DiskUUID, d.Name, "/dev/" + d.Name} {
			if a != "" {
				aliases = append(aliases, a)
			}
		}
		if byID != "" {
			aliases = append(aliases, byID, "by-id:"+byID)
		}

		label := d.Model
		if label == "" {
			label = d.Name
		}
		reading := SensorReading{
			ID:          "disk:" + stableID,
			Name:        fmt.Sprintf("Drive %s (%s)", d.Name, label),
			Category:    "drive",
			Source:      "drivetemp",
			Chip:        d.BusType,
			Unit:        "C",
			DiskID:      stableID,
			DiskAliases: aliases,
			DevName:     d.Name,
			Status:      "normal",
		}

		// 1. Prefer zero-wake sysfs hwmon (drivetemp / nvme).
		if tempC, ok := readBlockHwmonTemp(c.opts.SysRoot, d.Name); ok {
			reading.Value = tempC
			reading.HasNumeric = true
			out = append(out, reading)
			continue
		}

		// 2. Fallback to smartctl -n standby -A (never wakes sleeping drives).
		devPath := d.DevPath
		if devPath == "" {
			devPath = filepath.Join(c.opts.DevRoot, d.Name)
		}
		smartOut, exitCode, _ := c.opts.SmartctlRunner(ctx, devPath)
		lowOut := strings.ToLower(smartOut)
		if strings.Contains(lowOut, "standby") || strings.Contains(lowOut, "sleep") || (exitCode&2 != 0 && !strings.Contains(lowOut, "temperature")) {
			reading.Source = "smartctl"
			reading.Standby = true
			reading.HasNumeric = false
			reading.TextState = "Standby"
			reading.Status = "standby"
			out = append(out, reading)
			continue
		}
		if tempC, ok := parseSmartctlTemp(smartOut); ok {
			reading.Source = "smartctl"
			reading.Value = float64(tempC)
			reading.HasNumeric = true
			out = append(out, reading)
		}
	}

	c.mu.Lock()
	c.lastDiskPoll = now
	c.cachedDisks = append([]SensorReading(nil), out...)
	c.mu.Unlock()
	return out
}

func (c *SensorCollector) collectIPMI(ctx context.Context, now time.Time) (temps, fans, powers, volts, psus []SensorReading, bmc *BMCInfo) {
	c.mu.Lock()
	needFull := c.ipmiForceFull || c.lastIPMISlow.IsZero() || now.Sub(c.lastIPMISlow) >= 28*time.Second
	needBMC := c.cachedBMC == nil || now.Sub(c.lastBMCInfoAt) >= 5*time.Minute
	prevRecs := append([]IPMISDRRecord(nil), c.cachedIPMIRec...)
	prevBMC := c.cachedBMC
	dcmiSup := c.dcmiSupported
	needDCMI := dcmiSup == nil || *dcmiSup || now.Sub(c.lastDCMICheck) >= 5*time.Minute
	c.ipmiForceFull = false
	c.mu.Unlock()

	measuredTS := now.Format(time.RFC3339)

	// Probe IPMI DCMI power reading (preferred BMC chassis power source when ACPI Power Meter is unavailable).
	dcmiOK := false
	if needDCMI {
		if dcmiOut, dErr := c.opts.IPMIRunner(ctx, "-I", "open", "dcmi", "power", "reading"); dErr == nil {
			if instW, avgW, ipmiTS, ok := ParseIPMIDCMIPower(dcmiOut); ok {
				dcmiOK = true
				supported := true
				c.mu.Lock()
				c.dcmiSupported = &supported
				c.lastDCMICheck = now
				c.mu.Unlock()
				stateParts := []string{"active"}
				if avgW > 0 {
					stateParts = append(stateParts, fmt.Sprintf("avg %.0f W", avgW))
				}
				if ipmiTS != "" {
					stateParts = append(stateParts, ipmiTS)
				}
				powers = append(powers, SensorReading{
					ID:           "ipmi:dcmi_power",
					Name:         "System Power (IPMI DCMI)",
					Category:     "power",
					Source:       "ipmi",
					Chip:         "ipmi_dcmi",
					SourceDetail: "IPMI DCMI",
					MeasuredAt:   measuredTS,
					Unit:         "W",
					Value:        roundOneDecimal(instW),
					HasNumeric:   true,
					TextState:    strings.Join(stateParts, " · "),
					Status:       "normal",
				})
			} else {
				supported := false
				c.mu.Lock()
				c.dcmiSupported = &supported
				c.lastDCMICheck = now
				c.mu.Unlock()
			}
		} else {
			supported := false
			c.mu.Lock()
			c.dcmiSupported = &supported
			c.lastDCMICheck = now
			c.mu.Unlock()
		}
	}

	var recs []IPMISDRRecord
	if needFull {
		if out, err := c.opts.IPMIRunner(ctx, "sdr", "elist"); err == nil && strings.TrimSpace(out) != "" {
			recs = ParseIPMISDRList(out)
			c.mu.Lock()
			c.lastIPMISlow = now
			c.cachedIPMIRec = append([]IPMISDRRecord(nil), recs...)
			c.mu.Unlock()
		} else {
			recs = prevRecs
		}
	} else {
		// Fast poll: temperatures + (if DCMI unavailable and SDR has a Watt sensor) SDR Current/power sensors.
		fastMap := make(map[string]IPMISDRRecord)
		if out, err := c.opts.IPMIRunner(ctx, "sdr", "type", "temperature"); err == nil && strings.TrimSpace(out) != "" {
			for _, r := range ParseIPMISDRList(out) {
				fastMap[r.SensorID] = r
			}
		}
		hasSDRWattPower := false
		for _, pr := range prevRecs {
			if pr.Category == "power" && pr.Unit == "W" {
				hasSDRWattPower = true
				break
			}
		}
		if !dcmiOK && hasSDRWattPower {
			if out, err := c.opts.IPMIRunner(ctx, "sdr", "type", "Current"); err == nil && strings.TrimSpace(out) != "" {
				for _, r := range ParseIPMISDRList(out) {
					fastMap[r.SensorID] = r
				}
			}
		}
		if len(prevRecs) == 0 {
			for _, r := range fastMap {
				recs = append(recs, r)
			}
		} else {
			for _, pr := range prevRecs {
				if fresh, ok := fastMap[pr.SensorID]; ok {
					recs = append(recs, fresh)
				} else {
					recs = append(recs, pr)
				}
			}
		}
	}

	if needBMC {
		if mcOut, err := c.opts.IPMIRunner(ctx, "mc", "info"); err == nil && strings.TrimSpace(mcOut) != "" {
			info := ParseIPMIMcInfo(mcOut)
			if lanOut, lerr := c.opts.IPMIRunner(ctx, "lan", "print"); lerr == nil {
				ParseIPMILanPrint(lanOut, &info)
			}
			bmc = &info
			c.mu.Lock()
			c.cachedBMC = bmc
			c.lastBMCInfoAt = now
			c.mu.Unlock()
		} else {
			bmc = prevBMC
		}
	} else {
		bmc = prevBMC
	}

	for _, r := range recs {
		st := "normal"
		if r.Status == "warning" {
			st = "warning"
		} else if r.Status == "critical" {
			st = "critical"
		} else if r.Status == "ns" {
			st = "info"
		}
		sr := SensorReading{
			ID:         r.SensorID,
			Name:       "IPMI " + r.Name,
			Source:     "ipmi",
			Chip:       "ipmi_sdr",
			MeasuredAt: measuredTS,
			Unit:       r.Unit,
			Value:      roundOneDecimal(r.Value),
			HasNumeric: r.HasNumeric,
			TextState:  r.RawValue,
			Status:     st,
		}
		switch r.Category {
		case "temperature":
			if !r.HasNumeric {
				continue
			}
			sr.Category = classifyTempCategory("ipmi", r.Name)
			temps = append(temps, sr)
		case "fan":
			sr.Category = "fan"
			fans = append(fans, sr)
		case "power":
			sr.Category = "power"
			sr.SourceDetail = "IPMI SDR"
			powers = append(powers, sr)
		case "voltage":
			sr.Category = "voltage"
			sr.Value = roundTwoDecimals(r.Value)
			volts = append(volts, sr)
		case "psu":
			sr.Category = "psu"
			sr.Unit = "state"
			psus = append(psus, sr)
		}
	}
	return
}

func (c *SensorCollector) recordHistory(ts int64, groups ...[]SensorReading) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, list := range groups {
		for _, r := range list {
			if !r.HasNumeric || r.Standby {
				continue
			}
			pts := c.history[r.ID]
			pts = append(pts, SensorHistoryPoint{Timestamp: ts, Value: r.Value})
			if len(pts) > sensorHistoryLimit {
				pts = pts[len(pts)-sensorHistoryLimit:]
			}
			c.history[r.ID] = pts
		}
	}
}

func (c *SensorCollector) copyHistory() map[string][]SensorHistoryPoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]SensorHistoryPoint, len(c.history))
	for k, v := range c.history {
		cp := make([]SensorHistoryPoint, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

func readBlockHwmonTemp(sysRoot, devName string) (float64, bool) {
	for _, base := range []string{
		filepath.Join(sysRoot, "block", devName, "device", "hwmon"),
		filepath.Join(sysRoot, "block", devName, "device", "device", "hwmon"),
	} {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			raw := readTrimmedFile(filepath.Join(base, ent.Name(), "temp1_input"))
			if raw == "" {
				continue
			}
			milli, err := strconv.ParseFloat(raw, 64)
			if err != nil || milli <= -50000 || milli >= 180000 {
				continue
			}
			return roundOneDecimal(milli / 1000.0), true
		}
	}
	return 0, false
}

func scanDiskByIDLinks(byIDDir string) map[string]string {
	out := make(map[string]string)
	entries, err := os.ReadDir(byIDDir)
	if err != nil {
		return out
	}
	prio := func(name string) int {
		switch {
		case strings.HasPrefix(name, "nvme-eui."):
			return 0
		case strings.HasPrefix(name, "wwn-"):
			return 1
		case strings.HasPrefix(name, "scsi-"):
			return 2
		case strings.HasPrefix(name, "ata-"):
			return 3
		case strings.HasPrefix(name, "nvme-"):
			return 4
		default:
			return 5
		}
	}
	bestPrio := make(map[string]int)
	for _, ent := range entries {
		name := ent.Name()
		if strings.Contains(name, "-part") {
			continue
		}
		target, err := os.Readlink(filepath.Join(byIDDir, name))
		if err != nil {
			continue
		}
		devName := filepath.Base(target)
		p := prio(name)
		if curP, ok := bestPrio[devName]; !ok || p < curP {
			bestPrio[devName] = p
			out[devName] = name
		}
	}
	return out
}

func runSmartctlStandbyCheck(ctx context.Context, devPath string) (string, int, error) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "smartctl", "-n", "standby", "-A", "-j", devPath)
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	return string(out), exitCode, err
}

func parseSmartctlTemp(output string) (int, bool) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return 0, false
	}
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			Temperature struct {
				Current int `json:"current"`
			} `json:"temperature"`
			NVMeLog struct {
				Temperature int `json:"temperature"`
			} `json:"nvme_smart_health_information_log"`
		}
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			if parsed.Temperature.Current > 0 && parsed.Temperature.Current < 150 {
				return parsed.Temperature.Current, true
			}
			if parsed.NVMeLog.Temperature > 0 && parsed.NVMeLog.Temperature < 150 {
				return parsed.NVMeLog.Temperature, true
			}
		}
	}
	for _, line := range strings.Split(trimmed, "\n") {
		low := strings.ToLower(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(low, "194 ") || strings.HasPrefix(low, "190 "):
			fields := strings.Fields(line)
			if len(fields) >= 10 {
				if v, err := strconv.Atoi(strings.SplitN(fields[9], "(", 2)[0]); err == nil && v > 0 && v < 150 {
					return v, true
				}
			}
		case strings.Contains(low, "current drive temperature:") || strings.HasPrefix(low, "temperature:"):
			idx := strings.Index(line, ":")
			if idx > 0 {
				fields := strings.Fields(line[idx+1:])
				if len(fields) > 0 {
					if v, err := strconv.Atoi(fields[0]); err == nil && v > 0 && v < 150 {
						return v, true
					}
				}
			}
		}
	}
	return 0, false
}

func classifyTempCategory(chip, label string) string {
	low := strings.ToLower(chip + " " + label)
	switch {
	case strings.Contains(low, "coretemp") || strings.Contains(low, "k10temp") || strings.Contains(low, "zenpower") ||
		strings.Contains(low, "package") || strings.Contains(low, "tctl") || strings.Contains(low, "tdie") ||
		strings.Contains(low, "cpu"):
		return "cpu"
	case strings.Contains(low, "dimm") || strings.Contains(low, "jc42") || strings.Contains(low, "mem"):
		return "memory"
	case strings.Contains(low, "amdgpu") || strings.Contains(low, "nouveau") || strings.Contains(low, "gpu"):
		return "gpu"
	default:
		return "system"
	}
}

func sortReadings(list []SensorReading) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Category != list[j].Category {
			return list[i].Category < list[j].Category
		}
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].ID < list[j].ID
	})
}

func computeSensorSummary(snap *SensorsSnapshot) {
	var maxCPU, maxDrive, maxGPU, maxSys, inlet *float64
	var powerSum float64
	hasPower := false
	for _, t := range snap.Temperatures {
		if !t.HasNumeric || t.Standby {
			continue
		}
		v := t.Value
		switch t.Category {
		case "cpu":
			if maxCPU == nil || v > *maxCPU {
				cp := v
				maxCPU = &cp
			}
		case "drive":
			if maxDrive == nil || v > *maxDrive {
				cp := v
				maxDrive = &cp
			}
		case "gpu":
			if maxGPU == nil || v > *maxGPU {
				cp := v
				maxGPU = &cp
			}
		case "system":
			lowName := strings.ToLower(t.Name)
			if strings.Contains(lowName, "inlet") || strings.Contains(lowName, "ambient") {
				if inlet == nil || v < *inlet {
					cp := v
					inlet = &cp
				}
			}
			if maxSys == nil || v > *maxSys {
				cp := v
				maxSys = &cp
			}
		}
	}
	var bestPower *SensorReading
	bestPowerPrio := 99
	for i := range snap.Power {
		p := &snap.Power[i]
		if !p.HasNumeric || p.Unit != "W" || p.Value <= 0 {
			continue
		}
		prio := 5
		switch {
		case p.Chip == "acpi_power_meter" || strings.Contains(p.Chip, "power_meter"):
			prio = 1
		case p.Chip == "ipmi_dcmi":
			prio = 2
		case p.Source == "ipmi":
			prio = 3
		case p.Source == "rapl" || strings.Contains(strings.ToLower(p.Name), "package"):
			prio = 4
		}
		if bestPower == nil || prio < bestPowerPrio {
			bestPower = p
			bestPowerPrio = prio
		}
	}
	if bestPower != nil {
		powerSum = roundOneDecimal(bestPower.Value)
		hasPower = true
		snap.Summary.PowerSource = bestPower.SourceDetail
		if snap.Summary.PowerSource == "" {
			snap.Summary.PowerSource = bestPower.Source
		}
		snap.Summary.PowerMeasuredAt = bestPower.MeasuredAt
	}

	var minRPM, maxRPM *int
	activeFans := 0
	for _, f := range snap.Fans {
		if f.Unit == "RPM" && f.HasNumeric {
			rpm := int(f.Value)
			if rpm > 0 {
				activeFans++
			}
			if minRPM == nil || rpm < *minRPM {
				cp := rpm
				minRPM = &cp
			}
			if maxRPM == nil || rpm > *maxRPM {
				cp := rpm
				maxRPM = &cp
			}
		}
	}

	snap.Summary.CPUTempC = maxCPU
	snap.Summary.MaxDriveTempC = maxDrive
	snap.Summary.MaxGPUTempC = maxGPU
	snap.Summary.SystemTempC = maxSys
	snap.Summary.InletTempC = inlet
	if hasPower {
		snap.Summary.TotalPowerW = &powerSum
	}
	snap.Summary.ActiveFanCount = activeFans
	snap.Summary.MinFanRPM = minRPM
	snap.Summary.MaxFanRPM = maxRPM
}

func selectWidgetSensors(snap *SensorsSnapshot) []SensorReading {
	const maxItems = 6
	var out []SensorReading
	seen := make(map[string]bool)
	add := func(r SensorReading) {
		if len(out) >= maxItems || seen[r.ID] {
			return
		}
		seen[r.ID] = true
		out = append(out, r)
	}

	// 1. User-pinned sensors first.
	for _, list := range [][]SensorReading{snap.Temperatures, snap.Fans, snap.Power} {
		for _, r := range list {
			if r.PinnedToWidget {
				add(r)
			}
		}
	}
	// 2. Best CPU, Drive, GPU, System/Inlet, Power, Fan defaults.
	pickBest := func(list []SensorReading, cat string) {
		var best *SensorReading
		for i := range list {
			r := &list[i]
			if r.Category != cat || !r.HasNumeric || r.Standby {
				continue
			}
			if best == nil || r.Value > best.Value {
				best = r
			}
		}
		if best != nil {
			add(*best)
		}
	}
	pickBest(snap.Temperatures, "cpu")
	pickBest(snap.Temperatures, "drive")
	pickBest(snap.Temperatures, "gpu")
	pickBest(snap.Temperatures, "system")
	if len(snap.Power) > 0 && snap.Power[0].HasNumeric {
		add(snap.Power[0])
	}
	if len(snap.Fans) > 0 && snap.Fans[0].HasNumeric {
		add(snap.Fans[0])
	}
	return out
}

func roundTwoDecimals(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
