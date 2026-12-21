// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

// VAAPICapabilityResult summarizes live hardware video decode/encode profiles reported by vainfo on a DRM render node.
type VAAPICapabilityResult struct {
	Driver       string
	DecodeCodecs []string
	EncodeCodecs []string
}

type vaapiCacheEntry struct {
	res VAAPICapabilityResult
	at  time.Time
}

var (
	vaapiCacheMu sync.Mutex
	vaapiCache   = make(map[string]vaapiCacheEntry)

	intelCoreSKURe  = regexp.MustCompile(`(?i)\bi[3579]-([0-9]{4,5}[a-z0-9]*)\b`)
	intelUltraSKURe = regexp.MustCompile(`(?i)\bcore(?:\(tm\))?\s+ultra\s+[3579]\s+([0-9]{3}[a-z0-9]*)\b`)
	intelNSeriesRe  = regexp.MustCompile(`(?i)\bintel(?:\(r\))?\s+n(95|97|100|150|200|300|305)\b`)
	amdRyzenSKURe   = regexp.MustCompile(`(?i)\bryzen\s+(?:ai\s+)?[3579]\s+(?:pro\s+)?([0-9]{3,4}[a-z0-9]*)\b`)
)

// ProbeHostGPUTools inspects which GPU diagnostic binaries and VA-API driver modules are installed on the host rootfs.
func ProbeHostGPUTools(runtimeBinDir string) HostGPUToolsStatus {
	_, hasVAInfo := exec.LookPath("vainfo")
	_, hasIntelTop := exec.LookPath("intel_gpu_top")
	_, hasCLInfo := exec.LookPath("clinfo")
	_, hasSMI := exec.LookPath("nvidia-smi")
	if hasSMI != nil && runtimeBinDir != "" {
		if fi, err := os.Stat(filepath.Join(runtimeBinDir, "nvidia-smi")); err == nil && !fi.IsDir() {
			hasSMI = nil
		}
	}

	var vaDrivers []string
	for _, dir := range []string{"/usr/lib/x86_64-linux-gnu/dri", "/lib/x86_64-linux-gnu/dri"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasSuffix(name, "_drv_video.so") {
				drv := strings.TrimSuffix(name, "_drv_video.so")
				vaDrivers = append(vaDrivers, drv)
			}
		}
	}

	return HostGPUToolsStatus{
		VAInfoAvailable:      hasVAInfo == nil,
		IntelGPUTopAvailable: hasIntelTop == nil,
		CLInfoAvailable:      hasCLInfo == nil,
		NvidiaSMIAvailable:   hasSMI == nil,
		InstalledVADrivers:   dedupeSortedStrings(vaDrivers),
	}
}

// ParseVAInfoOutput extracts the active VA-API driver description and supported hardware decode/encode codec list.
func ParseVAInfoOutput(raw string) VAAPICapabilityResult {
	var driver string
	decSet := make(map[string]bool)
	encSet := make(map[string]bool)

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if idx := strings.Index(trimmed, "Driver version:"); idx >= 0 {
			val := strings.TrimSpace(trimmed[idx+len("Driver version:"):])
			if val != "" {
				driver = val
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "VAProfile") {
			continue
		}
		parts := strings.SplitN(trimmed, ":", 2)
		if len(parts) != 2 {
			continue
		}
		prof := strings.TrimSpace(parts[0])
		ep := strings.TrimSpace(parts[1])
		if prof == "VAProfileNone" {
			continue
		}
		codec := mapVAProfileToCodec(prof)
		if codec == "" {
			continue
		}
		switch {
		case strings.Contains(ep, "VAEntrypointVLD"):
			decSet[codec] = true
		case strings.Contains(ep, "VAEntrypointEncSliceLP"):
			encSet[codec] = true
			if codec == "H.264" || codec == "HEVC" || codec == "VP9" || codec == "AV1" {
				encSet[codec+" (Low-Power)"] = true
			}
		case strings.Contains(ep, "VAEntrypointEncSlice"), strings.Contains(ep, "VAEntrypointEncPicture"):
			encSet[codec] = true
		}
	}

	return VAAPICapabilityResult{
		Driver:       driver,
		DecodeCodecs: orderCodecLabels(decSet),
		EncodeCodecs: orderCodecLabels(encSet),
	}
}

func mapVAProfileToCodec(profile string) string {
	switch {
	case strings.HasPrefix(profile, "VAProfileH264"):
		return "H.264"
	case strings.HasPrefix(profile, "VAProfileHEVCMain10"), strings.HasPrefix(profile, "VAProfileHEVCSccMain10"):
		return "HEVC 10-bit"
	case strings.HasPrefix(profile, "VAProfileHEVCMain12"):
		return "HEVC 12-bit"
	case strings.HasPrefix(profile, "VAProfileHEVC"):
		return "HEVC"
	case strings.HasPrefix(profile, "VAProfileVP9Profile2"), strings.HasPrefix(profile, "VAProfileVP9Profile3"):
		return "VP9 10-bit"
	case strings.HasPrefix(profile, "VAProfileVP9"):
		return "VP9"
	case strings.HasPrefix(profile, "VAProfileVP8"):
		return "VP8"
	case strings.HasPrefix(profile, "VAProfileAV1"):
		return "AV1"
	case strings.HasPrefix(profile, "VAProfileJPEGBaseline"):
		return "JPEG"
	case strings.HasPrefix(profile, "VAProfileMPEG2"):
		return "MPEG-2"
	case strings.HasPrefix(profile, "VAProfileVC1"):
		return "VC-1"
	default:
		return ""
	}
}

func orderCodecLabels(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	priority := []string{
		"H.264", "H.264 (Low-Power)",
		"HEVC", "HEVC (Low-Power)", "HEVC 10-bit", "HEVC 12-bit",
		"AV1", "AV1 (Low-Power)",
		"VP9", "VP9 (Low-Power)", "VP9 10-bit",
		"VP8", "MPEG-2", "VC-1", "JPEG",
	}
	var out []string
	seen := make(map[string]bool, len(set))
	for _, p := range priority {
		if set[p] {
			out = append(out, p)
			seen[p] = true
		}
	}
	var rest []string
	for k := range set {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// ProbeRenderNodeVAAPI inspects hardware decode/encode capabilities on a /dev/dri/renderD* device via vainfo.
func ProbeRenderNodeVAAPI(
	ctx context.Context,
	renderNode string,
	vendor string,
	runner func(ctx context.Context, renderNode, driverEnv string) (string, error),
) VAAPICapabilityResult {
	if strings.TrimSpace(renderNode) == "" {
		return VAAPICapabilityResult{}
	}

	if runner == nil {
		vaapiCacheMu.Lock()
		if cached, ok := vaapiCache[renderNode]; ok && time.Since(cached.at) < 30*time.Second {
			vaapiCacheMu.Unlock()
			return cached.res
		}
		vaapiCacheMu.Unlock()

		if _, err := exec.LookPath("vainfo"); err != nil {
			return VAAPICapabilityResult{}
		}
		if _, err := os.Stat(renderNode); err != nil {
			return VAAPICapabilityResult{}
		}
		runner = func(runCtx context.Context, devPath, driverEnv string) (string, error) {
			pCtx, cancel := context.WithTimeout(runCtx, 2500*time.Millisecond)
			defer cancel()
			cmd := exec.CommandContext(pCtx, "vainfo", "--display", "drm", "--device", devPath)
			cmd.Env = os.Environ()
			if driverEnv != "" {
				cmd.Env = append(cmd.Env, "LIBVA_DRIVER_NAME="+driverEnv)
			}
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
	}

	candidates := []string{""}
	if vendor == "intel" {
		candidates = []string{"iHD", "i965"}
	}
	var best VAAPICapabilityResult
	for _, drvEnv := range candidates {
		raw, err := runner(ctx, renderNode, drvEnv)
		parsed := ParseVAInfoOutput(raw)
		if len(parsed.DecodeCodecs) > 0 || len(parsed.EncodeCodecs) > 0 {
			best = parsed
			break
		}
		if err == nil && parsed.Driver != "" && best.Driver == "" {
			best = parsed
		}
	}

	vaapiCacheMu.Lock()
	vaapiCache[renderNode] = vaapiCacheEntry{res: best, at: time.Now()}
	vaapiCacheMu.Unlock()
	return best
}

// DetectHiddenCPUIntegratedGPU checks whether the host CPU includes integrated graphics (Intel UHD/Iris/QuickSync
// or AMD Radeon iGPU) that is currently absent from the PCI bus because BIOS/UEFI powered it off.
func DetectHiddenCPUIntegratedGPU(
	sysRoot, procRoot string,
	pciDevices []system.SystemDevice,
	installed map[string]InstalledDriverRecord,
) *IntegratedGPUBIOSHint {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	cpuRaw, err := os.ReadFile(filepath.Join(procRoot, "cpuinfo"))
	if err != nil || len(cpuRaw) == 0 {
		return nil
	}

	var cpuModel, cpuVendor string
	for _, line := range strings.Split(string(cpuRaw), "\n") {
		if strings.HasPrefix(line, "model name") && cpuModel == "" {
			if idx := strings.Index(line, ":"); idx >= 0 {
				cpuModel = strings.TrimSpace(line[idx+1:])
			}
		} else if strings.HasPrefix(line, "vendor_id") && cpuVendor == "" {
			if idx := strings.Index(line, ":"); idx >= 0 {
				cpuVendor = strings.TrimSpace(line[idx+1:])
			}
		}
		if cpuModel != "" && cpuVendor != "" {
			break
		}
	}
	if cpuModel == "" {
		return nil
	}

	// Skip virtualized guests (QEMU / KVM / Virtual CPU).
	lowerModel := strings.ToLower(cpuModel)
	for _, virtMarker := range []string{"qemu", "kvm", "virtual", "hypervisor", "bochs"} {
		if strings.Contains(lowerModel, virtMarker) {
			return nil
		}
	}
	dmiVendor := readDMITrimmed(filepath.Join(sysRoot, "class/dmi/id/sys_vendor"))
	dmiProduct := readDMITrimmed(filepath.Join(sysRoot, "class/dmi/id/product_name"))
	lowerDMI := strings.ToLower(dmiVendor + " " + dmiProduct)
	for _, virtDMI := range []string{"qemu", "kvm", "proxmox", "vmware", "virtualbox", "xen", "bhyve"} {
		if strings.Contains(lowerDMI, virtDMI) {
			return nil
		}
	}

	hasIntelDisplay := false
	hasAMDDisplay := false
	hasDiscreteDisplay := false
	for _, d := range pciDevices {
		cid := strings.ToLower(d.HardwareIDs.ClassID)
		if !strings.HasPrefix(cid, "03") {
			continue
		}
		vid := strings.ToLower(d.HardwareIDs.VendorID)
		switch vid {
		case "8086":
			hasIntelDisplay = true
		case "1002":
			hasAMDDisplay = true
			hasDiscreteDisplay = true
		case "10de":
			hasDiscreteDisplay = true
		}
	}

	hwModel := strings.TrimSpace(dmiVendor + " " + dmiProduct)

	if (cpuVendor == "GenuineIntel" || strings.Contains(lowerModel, "intel")) && !hasIntelDisplay && cpuHasIntelIGPU(cpuModel) {
		_, drvInstalled := installed["intel-gpu-driver"]
		biosMsg := "Enable 'Integrated Graphics' / 'IGD Multi-Monitor' (or switch Graphics Mode from 'Discrete' to 'Hybrid / Auto') in BIOS/UEFI so the CPU iGPU stays powered on alongside your discrete GPU."
		if strings.Contains(lowerDMI, "hp") && strings.Contains(lowerDMI, "zbook") {
			biosMsg = "On HP ZBook workstations, open BIOS Setup (F10) -> Advanced -> Built-In Device Options -> Graphics and switch from 'Discrete Graphics' to 'Hybrid Graphics' (or 'Auto') so PCI 00:02.0 Intel UHD Graphics is active alongside NVIDIA Quadro."
		}
		summary := "Your CPU (" + cpuModel + ") includes built-in Intel QuickSync integrated graphics, but PCI 00:02.0 is currently powered off by BIOS/UEFI."
		if hasDiscreteDisplay {
			summary = "Your CPU (" + cpuModel + ") includes built-in Intel QuickSync integrated graphics, which is currently disabled by BIOS Discrete-only mode while your discrete GPU is active."
		}
		return &IntegratedGPUBIOSHint{
			CPUModel:        cpuModel,
			ExpectedVendor:  "intel",
			DriverID:        "intel-gpu-driver",
			ExpectedGPUName: "Intel Integrated Graphics (UHD / Iris Xe QuickSync VA-API)",
			HardwareModel:   hwModel,
			DriverInstalled: drvInstalled,
			Summary:         summary,
			BIOSInstruction: biosMsg,
		}
	}

	if (cpuVendor == "AuthenticAMD" || strings.Contains(lowerModel, "amd")) && !hasAMDDisplay && cpuHasAMDIGPU(cpuModel) {
		_, drvInstalled := installed["amd-gpu-driver"]
		return &IntegratedGPUBIOSHint{
			CPUModel:        cpuModel,
			ExpectedVendor:  "amd",
			DriverID:        "amd-gpu-driver",
			ExpectedGPUName: "AMD Radeon Integrated Graphics (VCN VA-API)",
			HardwareModel:   hwModel,
			DriverInstalled: drvInstalled,
			Summary:         "Your CPU (" + cpuModel + ") includes built-in AMD Radeon integrated graphics, which is currently disabled or hidden by BIOS/UEFI.",
			BIOSInstruction: "In BIOS/UEFI, set 'Integrated Graphics' to 'Forces / Enabled' (and enable 'Hybrid Graphics' / 'IGPU Multi-Monitor') so the CPU integrated GPU remains active alongside any discrete GPU.",
		}
	}

	return nil
}

func cpuHasIntelIGPU(model string) bool {
	if intelNSeriesRe.MatchString(model) {
		return true
	}
	if m := intelUltraSKURe.FindStringSubmatch(model); len(m) == 2 {
		sku := strings.ToUpper(m[1])
		return !strings.HasSuffix(sku, "F")
	}
	if m := intelCoreSKURe.FindStringSubmatch(model); len(m) == 2 {
		sku := strings.ToUpper(m[1])
		if strings.HasSuffix(sku, "F") || strings.HasSuffix(sku, "X") || strings.HasSuffix(sku, "XE") {
			return false
		}
		return true
	}
	lower := strings.ToLower(model)
	if (strings.Contains(lower, "pentium") || strings.Contains(lower, "celeron")) && !strings.Contains(lower, "xeon") {
		return true
	}
	return false
}

func cpuHasAMDIGPU(model string) bool {
	m := amdRyzenSKURe.FindStringSubmatch(model)
	if len(m) != 2 {
		return false
	}
	sku := strings.ToUpper(m[1])
	if strings.HasSuffix(sku, "F") || sku == "7435HS" || sku == "7235HS" || sku == "7235H" {
		return false
	}
	// Desktop/PRO APUs ending in G / GE / GT
	if strings.HasSuffix(sku, "G") || strings.HasSuffix(sku, "GE") || strings.HasSuffix(sku, "GT") {
		return true
	}
	// Mobile Ryzen U / H / HS / HX APUs
	for _, suf := range []string{"U", "H", "HS", "HX"} {
		if strings.HasSuffix(sku, suf) {
			return true
		}
	}
	// Ryzen 7000 / 9000 desktop CPUs (Zen 4 / Zen 5) include 2-CU RDNA2 integrated graphics (non-F).
	digits := ""
	for _, r := range sku {
		if r >= '0' && r <= '9' {
			digits += string(r)
		} else {
			break
		}
	}
	if len(digits) == 4 {
		if num, err := strconv.Atoi(digits); err == nil && (num >= 7600 && num < 8000 || num >= 9600 && num < 10000) {
			return true
		}
	}
	return false
}

func readDMITrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
