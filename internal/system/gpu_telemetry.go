// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"context"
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

// GPUTelemetry captures live utilization, memory, thermal, power, and CDI state for one GPU.
type GPUTelemetry struct {
	ID             string  `json:"id"`
	Index          int     `json:"index"`
	Name           string  `json:"name"`
	Vendor         string  `json:"vendor"` // "nvidia" | "intel" | "amd" | "virtio"
	Driver         string  `json:"driver"`
	DriverVersion  string  `json:"driver_version,omitempty"`
	PCISlot        string  `json:"pci_slot,omitempty"`
	DeviceNode     string  `json:"device_node,omitempty"`
	RenderNode     string  `json:"render_node,omitempty"`
	CDIDevice      string  `json:"cdi_device,omitempty"`
	UtilPercent    float64 `json:"util_percent"`
	EncoderPercent float64 `json:"encoder_percent,omitempty"`
	DecoderPercent float64 `json:"decoder_percent,omitempty"`
	MemUsedMiB     uint64  `json:"mem_used_mib"`
	MemTotalMiB    uint64  `json:"mem_total_mib"`
	MemPercent     float64 `json:"mem_percent"`
	SharedMemory   bool    `json:"shared_memory,omitempty"`
	TempCelsius    float64 `json:"temp_celsius,omitempty"`
	PowerWatts     float64 `json:"power_watts,omitempty"`
	ClockMHz       int     `json:"clock_mhz,omitempty"`
	MaxClockMHz    int     `json:"max_clock_mhz,omitempty"`
	FanPercent     int     `json:"fan_percent,omitempty"`
}

// GPUProbeOptions allows overriding sysfs/procfs/devfs and nvidia-smi for tests.
type GPUProbeOptions struct {
	SysRoot       string
	ProcRoot      string
	DevRoot       string
	NvidiaSMIPath string
	NvidiaRunner  func(ctx context.Context) (string, error)
}

type gpuPrevSample struct {
	ts          time.Time
	rc6ResMs    uint64
	hasRC6      bool
	energyUJ    uint64
	hasEnergy   bool
	utilPercent float64
}

// GPUCollector samples multi-GPU telemetry across NVIDIA (NVML/nvidia-smi), Intel (i915/xe), AMD (amdgpu), and VirtIO DRM.
type GPUCollector struct {
	mu            sync.Mutex
	prevByID      map[string]gpuPrevSample
	nvidiaCached  []GPUTelemetry
	nvidiaCacheAt time.Time
}

// NewGPUCollector creates a GPUCollector with delta tracking for RC6 residency and power energy counters.
func NewGPUCollector() *GPUCollector {
	return &GPUCollector{
		prevByID: make(map[string]gpuPrevSample),
	}
}

// Collect inspects all active NVIDIA and DRM GPUs on the host.
func (c *GPUCollector) Collect(opts GPUProbeOptions) []GPUTelemetry {
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.DevRoot == "" {
		opts.DevRoot = "/dev"
	}

	now := time.Now().UTC()
	nvidiaGPUs := c.queryNvidia(opts, now)
	nvidiaBySlot := make(map[string]*GPUTelemetry, len(nvidiaGPUs))
	for i := range nvidiaGPUs {
		if nvidiaGPUs[i].PCISlot != "" {
			nvidiaBySlot[nvidiaGPUs[i].PCISlot] = &nvidiaGPUs[i]
		}
	}

	drmCards := c.scanDRM(opts, now, nvidiaBySlot)

	out := make([]GPUTelemetry, 0, len(nvidiaGPUs)+len(drmCards))
	out = append(out, nvidiaGPUs...)
	out = append(out, drmCards...)

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].PCISlot != out[j].PCISlot {
			return out[i].PCISlot < out[j].PCISlot
		}
		return out[i].ID < out[j].ID
	})
	for i := range out {
		out[i].Index = i
	}
	return out
}

func (c *GPUCollector) queryNvidia(opts GPUProbeOptions, now time.Time) []GPUTelemetry {
	c.mu.Lock()
	if opts.NvidiaRunner == nil && time.Since(c.nvidiaCacheAt) < 2*time.Second && c.nvidiaCached != nil {
		cp := append([]GPUTelemetry(nil), c.nvidiaCached...)
		c.mu.Unlock()
		return cp
	}
	c.mu.Unlock()

	var rawOut string
	var err error
	if opts.NvidiaRunner != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		rawOut, err = opts.NvidiaRunner(ctx)
		cancel()
	} else {
		smi := opts.NvidiaSMIPath
		if smi == "" {
			smi, err = exec.LookPath("nvidia-smi")
		}
		if err == nil && smi != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			b, runErr := exec.CommandContext(ctx, smi,
				"--query-gpu=index,name,driver_version,pci.bus_id,utilization.gpu,utilization.encoder,utilization.decoder,memory.used,memory.total,temperature.gpu,power.draw,clocks.current.graphics,clocks.max.graphics,fan.speed",
				"--format=csv,noheader,nounits",
			).Output()
			cancel()
			rawOut = string(b)
			err = runErr
		} else {
			err = os.ErrNotExist
		}
	}
	if err != nil || strings.TrimSpace(rawOut) == "" {
		return nil
	}

	var list []GPUTelemetry
	for _, line := range strings.Split(strings.TrimSpace(rawOut), "\n") {
		cols := strings.Split(line, ",")
		if len(cols) < 14 {
			continue
		}
		trim := func(i int) string { return strings.TrimSpace(cols[i]) }
		parseF := func(i int) float64 {
			v, _ := strconv.ParseFloat(trim(i), 64)
			return v
		}
		parseU := func(i int) uint64 {
			v, _ := strconv.ParseUint(trim(i), 10, 64)
			return v
		}
		parseI := func(i int) int {
			v, _ := strconv.Atoi(trim(i))
			return v
		}

		idxStr := trim(0)
		slot := normalizePCIBusID(trim(3))
		memUsed := parseU(7)
		memTot := parseU(8)
		memPct := 0.0
		if memTot > 0 {
			memPct = roundOneDecimal(float64(memUsed) * 100.0 / float64(memTot))
		}
		list = append(list, GPUTelemetry{
			ID:             "nvidia:" + idxStr,
			Name:           trim(1),
			Vendor:         "nvidia",
			Driver:         "nvidia",
			DriverVersion:  trim(2),
			PCISlot:        slot,
			DeviceNode:     filepath.Join(opts.DevRoot, "nvidia"+idxStr),
			CDIDevice:      "nvidia.com/gpu=all",
			UtilPercent:    roundOneDecimal(parseF(4)),
			EncoderPercent: roundOneDecimal(parseF(5)),
			DecoderPercent: roundOneDecimal(parseF(6)),
			MemUsedMiB:     memUsed,
			MemTotalMiB:    memTot,
			MemPercent:     memPct,
			TempCelsius:    roundOneDecimal(parseF(9)),
			PowerWatts:     roundOneDecimal(parseF(10)),
			ClockMHz:       parseI(11),
			MaxClockMHz:    parseI(12),
			FanPercent:     parseI(13),
		})
	}

	if opts.NvidiaRunner == nil {
		c.mu.Lock()
		c.nvidiaCached = append([]GPUTelemetry(nil), list...)
		c.nvidiaCacheAt = now
		c.mu.Unlock()
	}
	return list
}

func normalizePCIBusID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	// nvidia-smi emits 00000000:01:00.0; sysfs uses 0000:01:00.0
	if len(s) == 16 && s[8] == ':' && strings.HasPrefix(s, "0000") {
		return s[4:]
	}
	return s
}

func (c *GPUCollector) scanDRM(opts GPUProbeOptions, now time.Time, nvidiaBySlot map[string]*GPUTelemetry) []GPUTelemetry {
	drmDir := filepath.Join(opts.SysRoot, "class/drm")
	entries, err := os.ReadDir(drmDir)
	if err != nil {
		return nil
	}

	// Map PCI slot -> renderD* node if present.
	renderBySlot := make(map[string]string)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "renderD") || strings.Contains(name, "-") {
			continue
		}
		if target, err := filepath.EvalSymlinks(filepath.Join(drmDir, name, "device")); err == nil {
			renderBySlot[strings.ToLower(filepath.Base(target))] = filepath.Join(opts.DevRoot, "dri", name)
		}
	}

	var out []GPUTelemetry
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "card") || strings.Contains(name, "-") {
			continue
		}
		cardDir := filepath.Join(drmDir, name)
		devDir, err := filepath.EvalSymlinks(filepath.Join(cardDir, "device"))
		if err != nil {
			devDir = filepath.Join(cardDir, "device")
		}
		pciSlot := strings.ToLower(filepath.Base(devDir))
		if nv, ok := nvidiaBySlot[pciSlot]; ok {
			if nv.RenderNode == "" {
				nv.RenderNode = renderBySlot[pciSlot]
			}
			continue
		}

		vendorHex := readHexID(filepath.Join(devDir, "vendor"))
		deviceHex := readHexID(filepath.Join(devDir, "device"))
		drvName := ""
		if drvLink, err := os.Readlink(filepath.Join(devDir, "driver")); err == nil {
			drvName = filepath.Base(drvLink)
		}
		if drvName == "" {
			continue
		}

		vendor := "virtio"
		cdi := "puqnas.io/gpu=all"
		gpuName := fmt.Sprintf("GPU (%s)", drvName)
		switch vendorHex {
		case "8086":
			vendor = "intel"
			cdi = "intel.com/gpu=all"
			gpuName = fmt.Sprintf("Intel Graphics (%s:%s)", vendorHex, deviceHex)
		case "1002":
			vendor = "amd"
			cdi = "amd.com/gpu=all"
			gpuName = fmt.Sprintf("AMD Radeon Graphics (%s:%s)", vendorHex, deviceHex)
		default:
			if vName := fallbackPCIVendors[vendorHex]; vName != "" {
				gpuName = fmt.Sprintf("%s (%s)", vName, drvName)
			}
		}

		g := GPUTelemetry{
			ID:         "drm:" + name,
			Name:       gpuName,
			Vendor:     vendor,
			Driver:     drvName,
			PCISlot:    pciSlot,
			DeviceNode: filepath.Join(opts.DevRoot, "dri", name),
			RenderNode: renderBySlot[pciSlot],
			CDIDevice:  cdi,
		}

		switch vendor {
		case "amd":
			c.populateAMDStats(cardDir, devDir, &g)
		case "intel":
			c.populateIntelStats(cardDir, devDir, now, &g)
		}
		c.populateHWMon(devDir, now, &g)
		out = append(out, g)
	}
	return out
}

func (c *GPUCollector) populateAMDStats(_, devDir string, g *GPUTelemetry) {
	if busyStr := readTrimmedFile(filepath.Join(devDir, "gpu_busy_percent")); busyStr != "" {
		if v, err := strconv.ParseFloat(busyStr, 64); err == nil {
			g.UtilPercent = roundOneDecimal(v)
		}
	}
	vramUsed, _ := readUint64File(filepath.Join(devDir, "mem_info_vram_used"))
	vramTotal, _ := readUint64File(filepath.Join(devDir, "mem_info_vram_total"))
	if vramTotal == 0 {
		vramUsed, _ = readUint64File(filepath.Join(devDir, "mem_info_gtt_used"))
		vramTotal, _ = readUint64File(filepath.Join(devDir, "mem_info_gtt_total"))
		g.SharedMemory = true
	}
	g.MemUsedMiB = vramUsed / (1024 * 1024)
	g.MemTotalMiB = vramTotal / (1024 * 1024)
	if g.MemTotalMiB > 0 {
		g.MemPercent = roundOneDecimal(float64(g.MemUsedMiB) * 100.0 / float64(g.MemTotalMiB))
	}
}

func (c *GPUCollector) populateIntelStats(cardDir, _ string, now time.Time, g *GPUTelemetry) {
	g.SharedMemory = true
	for _, p := range []string{
		filepath.Join(cardDir, "gt_act_freq_mhz"),
		filepath.Join(cardDir, "gt_cur_freq_mhz"),
		filepath.Join(cardDir, "gt/gt0/rps_act_freq_mhz"),
	} {
		if v, err := readUint64File(p); err == nil && v > 0 {
			g.ClockMHz = int(v)
			break
		}
	}
	for _, p := range []string{
		filepath.Join(cardDir, "gt_max_freq_mhz"),
		filepath.Join(cardDir, "gt/gt0/rps_max_freq_mhz"),
	} {
		if v, err := readUint64File(p); err == nil && v > 0 {
			g.MaxClockMHz = int(v)
			break
		}
	}

	var rc6Ms uint64
	var hasRC6 bool
	for _, p := range []string{
		filepath.Join(cardDir, "gt/gt0/rc6_residency_ms"),
		filepath.Join(cardDir, "power/rc6_residency_ms"),
	} {
		if v, err := readUint64File(p); err == nil {
			rc6Ms = v
			hasRC6 = true
			break
		}
	}
	if hasRC6 {
		c.mu.Lock()
		prev := c.prevByID[g.ID]
		if prev.hasRC6 && rc6Ms >= prev.rc6ResMs {
			dtMs := float64(now.Sub(prev.ts).Milliseconds())
			if dtMs > 50 {
				idlePct := (float64(rc6Ms-prev.rc6ResMs) * 100.0) / dtMs
				if idlePct < 0 {
					idlePct = 0
				} else if idlePct > 100 {
					idlePct = 100
				}
				g.UtilPercent = roundOneDecimal(100.0 - idlePct)
			}
		}
		prev.ts = now
		prev.rc6ResMs = rc6Ms
		prev.hasRC6 = true
		prev.utilPercent = g.UtilPercent
		c.prevByID[g.ID] = prev
		c.mu.Unlock()
	}
}

func (c *GPUCollector) populateHWMon(devDir string, now time.Time, g *GPUTelemetry) {
	hwmonDirs, _ := filepath.Glob(filepath.Join(devDir, "hwmon/hwmon*"))
	if len(hwmonDirs) == 0 {
		return
	}
	hd := hwmonDirs[0]
	if g.TempCelsius == 0 {
		if milli, err := readUint64File(filepath.Join(hd, "temp1_input")); err == nil && milli > 0 {
			g.TempCelsius = roundOneDecimal(float64(milli) / 1000.0)
		}
	}
	if g.ClockMHz == 0 {
		if hz, err := readUint64File(filepath.Join(hd, "freq1_input")); err == nil && hz > 0 {
			g.ClockMHz = int(hz / 1_000_000)
		}
	}
	if g.PowerWatts == 0 {
		if uW, err := readUint64File(filepath.Join(hd, "power1_average")); err == nil && uW > 0 {
			g.PowerWatts = roundOneDecimal(float64(uW) / 1_000_000.0)
		} else if uW, err := readUint64File(filepath.Join(hd, "power1_input")); err == nil && uW > 0 {
			g.PowerWatts = roundOneDecimal(float64(uW) / 1_000_000.0)
		} else if uJ, err := readUint64File(filepath.Join(hd, "energy1_input")); err == nil && uJ > 0 {
			c.mu.Lock()
			prev := c.prevByID[g.ID]
			if prev.hasEnergy && uJ >= prev.energyUJ {
				dtSec := now.Sub(prev.ts).Seconds()
				if dtSec > 0.05 {
					g.PowerWatts = roundOneDecimal(float64(uJ-prev.energyUJ) / (1_000_000.0 * dtSec))
				}
			}
			prev.energyUJ = uJ
			prev.hasEnergy = true
			if prev.ts.IsZero() {
				prev.ts = now
			}
			c.prevByID[g.ID] = prev
			c.mu.Unlock()
		}
	}
	if g.FanPercent == 0 {
		if pwm, err := readUint64File(filepath.Join(hd, "pwm1")); err == nil {
			maxPWM, err2 := readUint64File(filepath.Join(hd, "pwm1_max"))
			if err2 != nil || maxPWM == 0 {
				maxPWM = 255
			}
			g.FanPercent = int(pwm * 100 / maxPWM)
		}
	}
}
