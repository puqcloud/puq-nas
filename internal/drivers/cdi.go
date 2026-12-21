// SPDX-License-Identifier: GPL-3.0-or-later

package drivers

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// DefaultCDIDir is the standard Linux CDI directory watched by containerd / docker.io.
const DefaultCDIDir = "/var/run/cdi"

var nvidiaCardNodeRegex = regexp.MustCompile(`^nvidia([0-9]+)$`)

type cdiSpec struct {
	CDIVersion     string      `json:"cdiVersion"`
	Kind           string      `json:"kind"`
	Devices        []cdiDevice `json:"devices"`
	ContainerEdits *cdiEdits   `json:"containerEdits,omitempty"`
}

type cdiDevice struct {
	Name           string   `json:"name"`
	ContainerEdits cdiEdits `json:"containerEdits"`
}

type cdiEdits struct {
	DeviceNodes []cdiDeviceNode `json:"deviceNodes,omitempty"`
	Mounts      []cdiMount      `json:"mounts,omitempty"`
	Env         []string        `json:"env,omitempty"`
}

type cdiDeviceNode struct {
	Path        string `json:"path"`
	Type        string `json:"type,omitempty"`
	Permissions string `json:"permissions,omitempty"`
}

type cdiMount struct {
	HostPath      string   `json:"hostPath"`
	ContainerPath string   `json:"containerPath"`
	Options       []string `json:"options,omitempty"`
}

// DiscoveredGPUCard groups the character device nodes belonging to one physical GPU card.
type DiscoveredGPUCard struct {
	Index      int
	PCISlot    string
	Name       string
	RenderNode string
	Nodes      []string
}

// DiscoverDRMCardsForVendor groups /dev/dri/{card*,renderD*} (+ /dev/kfd for AMD) per physical GPU card.
func DiscoverDRMCardsForVendor(sysRoot, devRoot string, vendors []string) []DiscoveredGPUCard {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if devRoot == "" {
		devRoot = "/dev"
	}
	drmDir := filepath.Join(sysRoot, "class/drm")
	entries, err := os.ReadDir(drmDir)
	if err != nil {
		return nil
	}

	vendorSet := make(map[string]bool, len(vendors))
	for _, v := range vendors {
		v = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "0x")
		if v != "" {
			vendorSet[v] = true
		}
	}

	type cardBucket struct {
		slot  string
		nodes []string
	}
	buckets := make(map[string]*cardBucket)
	var keys []string

	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "card") && !strings.HasPrefix(name, "renderD") {
			continue
		}
		if strings.Contains(name, "-") {
			continue
		}
		if len(vendorSet) > 0 {
			rawV, err := os.ReadFile(filepath.Join(drmDir, name, "device/vendor"))
			if err != nil {
				continue
			}
			vHex := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(rawV))), "0x")
			if !vendorSet[vHex] {
				continue
			}
		}
		devPath := filepath.Join(devRoot, "dri", name)
		if _, err := os.Stat(devPath); err != nil {
			continue
		}

		groupKey := name
		slot := ""
		if resolved, err := filepath.EvalSymlinks(filepath.Join(drmDir, name, "device")); err == nil {
			base := strings.ToLower(filepath.Base(resolved))
			if base != "" && base != "device" {
				groupKey = base
				slot = base
			}
		}
		if groupKey == name && strings.HasPrefix(name, "renderD") {
			if n, pErr := strconv.Atoi(strings.TrimPrefix(name, "renderD")); pErr == nil && n >= 128 {
				candKey := fmt.Sprintf("card%d", n-128)
				if _, ok := buckets[candKey]; ok {
					groupKey = candKey
				}
			}
		}

		b, ok := buckets[groupKey]
		if !ok {
			b = &cardBucket{slot: slot}
			buckets[groupKey] = b
			keys = append(keys, groupKey)
		}
		b.nodes = append(b.nodes, devPath)
	}

	hasKFD := false
	kfdPath := filepath.Join(devRoot, "kfd")
	if len(vendorSet) > 0 && vendorSet["1002"] {
		if _, err := os.Stat(kfdPath); err == nil {
			hasKFD = true
		}
	}

	sort.Strings(keys)
	cards := make([]DiscoveredGPUCard, 0, len(keys))
	for idx, k := range keys {
		b := buckets[k]
		nodes := append([]string(nil), b.nodes...)
		if hasKFD {
			nodes = append(nodes, kfdPath)
		}
		nodes = dedupeSortedStrings(nodes)
		renderNode := firstRenderNode(nodes)
		cards = append(cards, DiscoveredGPUCard{
			Index:      idx,
			PCISlot:    b.slot,
			RenderNode: renderNode,
			Nodes:      nodes,
		})
	}
	return cards
}

func firstRenderNode(nodes []string) string {
	for _, n := range nodes {
		if strings.HasPrefix(filepath.Base(n), "renderD") {
			return n
		}
	}
	return ""
}

// DiscoverDRMNodesForVendor returns all /dev/dri/{card*,renderD*} paths owned by vendors.
func DiscoverDRMNodesForVendor(sysRoot, devRoot string, vendors []string) []string {
	cards := DiscoverDRMCardsForVendor(sysRoot, devRoot, vendors)
	if len(cards) == 0 {
		return nil
	}
	var all []string
	for _, c := range cards {
		all = append(all, c.Nodes...)
	}
	return dedupeSortedStrings(all)
}

// DiscoverNVIDIACards discovers individual NVIDIA GPUs (/dev/nvidia0, /dev/nvidia1, ...) plus shared control nodes.
func DiscoverNVIDIACards(sysRoot, devRoot, procRoot string) ([]DiscoveredGPUCard, []string) {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if devRoot == "" {
		devRoot = "/dev"
	}
	if procRoot == "" {
		procRoot = "/proc"
	}

	allNodes := DiscoverNVIDIANodes(devRoot)
	var sharedNodes []string
	type indexedCard struct {
		num  int
		node string
	}
	var rawCards []indexedCard

	for _, full := range allNodes {
		base := filepath.Base(full)
		if m := nvidiaCardNodeRegex.FindStringSubmatch(base); len(m) == 2 {
			idx, _ := strconv.Atoi(m[1])
			rawCards = append(rawCards, indexedCard{num: idx, node: full})
		} else {
			sharedNodes = append(sharedNodes, full)
		}
	}
	if capsMatches, _ := filepath.Glob(filepath.Join(devRoot, "nvidia-caps", "nvidia-cap*")); len(capsMatches) > 0 {
		sharedNodes = append(sharedNodes, capsMatches...)
		allNodes = append(allNodes, capsMatches...)
	}

	// Optional PCI slot & model enrichment from /proc/driver/nvidia/gpus/<slot>/information.
	slotByMinor := make(map[int]string)
	modelByMinor := make(map[int]string)
	if gpuDirs, err := os.ReadDir(filepath.Join(procRoot, "driver/nvidia/gpus")); err == nil {
		for _, gd := range gpuDirs {
			slot := normalizeNVSlot(gd.Name())
			infoBytes, rErr := os.ReadFile(filepath.Join(procRoot, "driver/nvidia/gpus", gd.Name(), "information"))
			if rErr != nil {
				continue
			}
			minor := -1
			model := ""
			for _, line := range strings.Split(string(infoBytes), "\n") {
				if strings.HasPrefix(line, "Device Minor:") {
					val := strings.TrimSpace(strings.TrimPrefix(line, "Device Minor:"))
					if n, err := strconv.Atoi(val); err == nil {
						minor = n
					}
				} else if strings.HasPrefix(line, "Model:") {
					model = strings.TrimSpace(strings.TrimPrefix(line, "Model:"))
				}
			}
			if minor >= 0 {
				slotByMinor[minor] = slot
				modelByMinor[minor] = model
			}
		}
	}

	drmBySlot := make(map[string][]string)
	for _, dc := range DiscoverDRMCardsForVendor(sysRoot, devRoot, []string{"10de"}) {
		if dc.PCISlot != "" {
			drmBySlot[dc.PCISlot] = dc.Nodes
		}
		allNodes = append(allNodes, dc.Nodes...)
	}

	sort.Slice(rawCards, func(i, j int) bool { return rawCards[i].num < rawCards[j].num })
	cards := make([]DiscoveredGPUCard, 0, len(rawCards))
	for _, rc := range rawCards {
		slot := slotByMinor[rc.num]
		cardNodes := []string{rc.node}
		cardNodes = append(cardNodes, sharedNodes...)
		if slot != "" && len(drmBySlot[slot]) > 0 {
			cardNodes = append(cardNodes, drmBySlot[slot]...)
		}
		sortedNodes := dedupeSortedStrings(cardNodes)
		cards = append(cards, DiscoveredGPUCard{
			Index:      rc.num,
			PCISlot:    slot,
			Name:       modelByMinor[rc.num],
			RenderNode: firstRenderNode(sortedNodes),
			Nodes:      sortedNodes,
		})
	}
	return cards, dedupeSortedStrings(allNodes)
}

func normalizeNVSlot(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) == 16 && s[8] == ':' && strings.HasPrefix(s, "0000") {
		return s[4:]
	}
	return s
}

// DiscoverNVIDIANodes returns present /dev/nvidia* device nodes.
func DiscoverNVIDIANodes(devRoot string) []string {
	if devRoot == "" {
		devRoot = "/dev"
	}
	matches, _ := filepath.Glob(filepath.Join(devRoot, "nvidia*"))
	var out []string
	for _, m := range matches {
		if filepath.Base(m) == "nvidia-caps" {
			continue
		}
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// CDIMountSpec maps a host file or directory to an explicit container mount path inside a CDI spec.
type CDIMountSpec struct {
	HostPath      string
	ContainerPath string
}

// BuildNVIDIACDIMounts builds container bind mounts for NVIDIA user-space libraries (/usr/lib/x86_64-linux-gnu/*
// and /usr/local/nvidia/lib64) plus /usr/bin/nvidia-smi so standard Linux/CUDA/FFmpeg containers work out of the box.
func BuildNVIDIACDIMounts(installPath string) []CDIMountSpec {
	if strings.TrimSpace(installPath) == "" {
		return nil
	}
	var specs []CDIMountSpec
	seenDest := make(map[string]bool)
	addMount := func(hostPath, containerPath string) {
		if hostPath == "" || containerPath == "" || seenDest[containerPath] {
			return
		}
		seenDest[containerPath] = true
		specs = append(specs, CDIMountSpec{
			HostPath:      hostPath,
			ContainerPath: containerPath,
		})
	}

	libDir := filepath.Join(installPath, "lib")
	if info, err := os.Stat(libDir); err == nil && info.IsDir() {
		addMount(libDir, "/usr/local/nvidia/lib64")
		if entries, rErr := os.ReadDir(libDir); rErr == nil {
			for _, e := range entries {
				name := e.Name()
				if !strings.Contains(name, ".so") {
					continue
				}
				resolved, evalErr := filepath.EvalSymlinks(filepath.Join(libDir, name))
				if evalErr != nil {
					continue
				}
				if fi, stErr := os.Stat(resolved); stErr == nil && fi.Mode().IsRegular() {
					addMount(resolved, "/usr/lib/x86_64-linux-gnu/"+name)
				}
			}
		}
	}

	for _, binName := range []string{"nvidia-smi", "nvidia-debugdump"} {
		binPath := filepath.Join(installPath, "bin", binName)
		if fi, err := os.Stat(binPath); err == nil && fi.Mode().IsRegular() {
			addMount(binPath, "/usr/bin/"+binName)
		}
	}
	return specs
}

// BuildDRMCDIMounts returns an optional non-intrusive read-only mount of host VA-API drivers
// (/usr/lib/x86_64-linux-gnu/dri -> /run/puqnas/dri) when present on the host rootfs, without overriding
// container LIBVA_DRIVERS_PATH or LD_LIBRARY_PATH so glibc and musl transcoding containers coexist cleanly.
func BuildDRMCDIMounts(hostRoot string) []CDIMountSpec {
	if hostRoot == "" {
		hostRoot = "/"
	}
	driDir := filepath.Join(hostRoot, "usr/lib/x86_64-linux-gnu/dri")
	entries, err := os.ReadDir(driDir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "_drv_video.so") {
			return []CDIMountSpec{
				{
					HostPath:      driDir,
					ContainerPath: "/run/puqnas/dri",
				},
			}
		}
	}
	return nil
}

// EnsureDRMDeviceNodes creates any missing /dev/dri/{card*,renderD*} character nodes on headless systems
// without desktop udev rules and sets 0666 permissions on /dev/dri/* and /dev/kfd so non-root multi-container
// video encoding/transcoding workloads (FFmpeg, Jellyfin, Plex, Frigate, Immich) can share integrated GPUs.
func EnsureDRMDeviceNodes(sysRoot, devRoot string) {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if devRoot == "" {
		devRoot = "/dev"
	}
	isRealDev := filepath.Clean(devRoot) == "/dev"

	drmSysDir := filepath.Join(sysRoot, "class/drm")
	if entries, err := os.ReadDir(drmSysDir); err == nil {
		driDevDir := filepath.Join(devRoot, "dri")
		ensuredDir := false
		for _, e := range entries {
			name := e.Name()
			if (!strings.HasPrefix(name, "card") && !strings.HasPrefix(name, "renderD")) || strings.Contains(name, "-") {
				continue
			}
			if !ensuredDir {
				_ = os.MkdirAll(driDevDir, 0o755)
				ensuredDir = true
			}
			nodePath := filepath.Join(driDevDir, name)
			if _, stErr := os.Stat(nodePath); stErr == nil {
				_ = os.Chmod(nodePath, 0o666)
				continue
			}
			if isRealDev {
				if maj, min, ok := parseSysfsDevMajorMinor(filepath.Join(drmSysDir, name, "dev")); ok {
					dev := int((uint64(maj) << 8) | (uint64(min) & 0xff) | ((uint64(min) &^ 0xff) << 12))
					if syscall.Mknod(nodePath, syscall.S_IFCHR|0o666, dev) == nil {
						_ = os.Chmod(nodePath, 0o666)
					}
				}
			}
		}
	}

	if driEntries, err := os.ReadDir(filepath.Join(devRoot, "dri")); err == nil {
		for _, de := range driEntries {
			name := de.Name()
			if strings.HasPrefix(name, "card") || strings.HasPrefix(name, "renderD") {
				_ = os.Chmod(filepath.Join(devRoot, "dri", name), 0o666)
			}
		}
	}

	kfdPath := filepath.Join(devRoot, "kfd")
	if _, err := os.Stat(kfdPath); err == nil {
		_ = os.Chmod(kfdPath, 0o666)
	} else if isRealDev {
		if maj, min, ok := parseSysfsDevMajorMinor(filepath.Join(sysRoot, "class/kfd/kfd/dev")); ok {
			dev := int((uint64(maj) << 8) | (uint64(min) & 0xff) | ((uint64(min) &^ 0xff) << 12))
			if syscall.Mknod(kfdPath, syscall.S_IFCHR|0o666, dev) == nil {
				_ = os.Chmod(kfdPath, 0o666)
			}
		}
	}
}

func parseSysfsDevMajorMinor(path string) (int, int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	parts := strings.SplitN(strings.TrimSpace(string(b)), ":", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || maj <= 0 || min < 0 {
		return 0, 0, false
	}
	return maj, min, true
}

// EnsureNVIDIADeviceNodes creates /dev/nvidiactl, /dev/nvidia-modeset, /dev/nvidia0..N, /dev/nvidia-uvm*,
// and /dev/nvidia-caps/* on headless Linux systems without desktop udev NVIDIA helpers, then runs nvidia-smi -L
// so the kernel driver wakes each GPU and populates /proc/driver/nvidia/gpus/*/information.
func EnsureNVIDIADeviceNodes(sysRoot, procRoot, devRoot, smiPath string) {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	if devRoot == "" {
		devRoot = "/dev"
	}

	// 1. First create /dev/nvidia* character device nodes on real /dev when majors exist in /proc/devices.
	if filepath.Clean(devRoot) == "/dev" {
		if devData, err := os.ReadFile(filepath.Join(procRoot, "devices")); err == nil {
			nvMajor := 0
			uvmMajor := 0
			capsMajor := 0
			inChar := false
			scanner := bufio.NewScanner(strings.NewReader(string(devData)))
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				switch {
				case strings.HasPrefix(line, "Character devices:"):
					inChar = true
					continue
				case strings.HasPrefix(line, "Block devices:"):
					inChar = false
					continue
				}
				if !inChar || line == "" {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				maj, err := strconv.Atoi(fields[0])
				if err != nil || maj <= 0 {
					continue
				}
				switch fields[1] {
				case "nvidia-frontend", "nvidia":
					nvMajor = maj
				case "nvidia-uvm":
					uvmMajor = maj
				case "nvidia-caps":
					capsMajor = maj
				}
			}

			gpuCount := 0
			if pciEntries, err := os.ReadDir(filepath.Join(sysRoot, "bus/pci/devices")); err == nil {
				for _, pe := range pciEntries {
					vRaw, _ := os.ReadFile(filepath.Join(sysRoot, "bus/pci/devices", pe.Name(), "vendor"))
					cRaw, _ := os.ReadFile(filepath.Join(sysRoot, "bus/pci/devices", pe.Name(), "class"))
					v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(vRaw))), "0x")
					c := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(cRaw))), "0x")
					if v == "10de" && strings.HasPrefix(c, "03") {
						gpuCount++
					}
				}
			}
			if gpuCount == 0 && nvMajor > 0 {
				gpuCount = 1
			}

			makeCharNode := func(path string, major, minor int) {
				if major <= 0 {
					return
				}
				if _, err := os.Stat(path); err == nil {
					_ = os.Chmod(path, 0o666)
					return
				}
				dev := int((uint64(major) << 8) | (uint64(minor) & 0xff) | ((uint64(minor) &^ 0xff) << 12))
				if err := syscall.Mknod(path, syscall.S_IFCHR|0o666, dev); err == nil {
					_ = os.Chmod(path, 0o666)
				}
			}

			if nvMajor > 0 {
				makeCharNode(filepath.Join(devRoot, "nvidiactl"), nvMajor, 255)
				makeCharNode(filepath.Join(devRoot, "nvidia-modeset"), nvMajor, 254)
				for i := 0; i < gpuCount; i++ {
					makeCharNode(filepath.Join(devRoot, fmt.Sprintf("nvidia%d", i)), nvMajor, i)
				}
			}
			if uvmMajor > 0 {
				makeCharNode(filepath.Join(devRoot, "nvidia-uvm"), uvmMajor, 0)
				makeCharNode(filepath.Join(devRoot, "nvidia-uvm-tools"), uvmMajor, 1)
			}
			if capsMajor > 0 {
				capsDir := filepath.Join(devRoot, "nvidia-caps")
				if os.MkdirAll(capsDir, 0o755) == nil {
					makeCharNode(filepath.Join(capsDir, "nvidia-cap1"), capsMajor, 1)
					makeCharNode(filepath.Join(capsDir, "nvidia-cap2"), capsMajor, 2)
				}
			}
		}
	}

	// 2. Now run nvidia-smi -L so it opens /dev/nvidiactl + /dev/nvidia0..N and initializes GPU metadata.
	if smiPath != "" {
		if _, err := os.Stat(smiPath); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = exec.CommandContext(ctx, smiPath, "-L").Run()
			cancel()
		}
	}
}

// WriteCDISpec writes a CDI v0.6.0 JSON file with a single "all" device entry.
func WriteCDISpec(cdiDir, filename, kind string, nodes []string, extraMounts []string, env []string) (string, error) {
	return WriteMultiGPUCDISpec(cdiDir, filename, kind, nil, nodes, extraMounts, env)
}

// WriteMultiGPUCDISpec writes a CDI v0.6.0 JSON file exposing both individual GPU indices ("0", "1", ...)
// and "all", allowing non-exclusive shared multi-container access as well as per-card pinning.
func WriteMultiGPUCDISpec(cdiDir, filename, kind string, cards []DiscoveredGPUCard, allNodes []string, extraMounts []string, env []string) (string, error) {
	specs := make([]CDIMountSpec, 0, len(extraMounts))
	for _, m := range extraMounts {
		if m != "" {
			specs = append(specs, CDIMountSpec{HostPath: m, ContainerPath: m})
		}
	}
	return WriteMultiGPUCDISpecDetailed(cdiDir, filename, kind, cards, allNodes, specs, env)
}

// WriteMultiGPUCDISpecDetailed writes a CDI v0.6.0 JSON file with explicit host->container mount mappings.
func WriteMultiGPUCDISpecDetailed(cdiDir, filename, kind string, cards []DiscoveredGPUCard, allNodes []string, mountSpecs []CDIMountSpec, env []string) (string, error) {
	if cdiDir == "" {
		cdiDir = DefaultCDIDir
	}
	allNodes = dedupeSortedStrings(allNodes)
	if len(allNodes) == 0 {
		// Do not publish an empty CDI spec when the GPU hardware is absent or disabled in BIOS.
		_ = os.Remove(filepath.Join(cdiDir, filename))
		return "", nil
	}
	if err := os.MkdirAll(cdiDir, 0o755); err != nil {
		return "", err
	}

	var mounts []cdiMount
	for _, m := range mountSpecs {
		if m.HostPath == "" || m.ContainerPath == "" {
			continue
		}
		mounts = append(mounts, cdiMount{
			HostPath:      m.HostPath,
			ContainerPath: m.ContainerPath,
			Options:       []string{"ro", "nosuid", "nodev", "bind"},
		})
	}

	toDevNodes := func(paths []string) []cdiDeviceNode {
		out := make([]cdiDeviceNode, 0, len(paths))
		for _, n := range dedupeSortedStrings(paths) {
			out = append(out, cdiDeviceNode{
				Path:        n,
				Type:        "c",
				Permissions: "rwm",
			})
		}
		return out
	}

	buildCardEnv := func(visible, renderNode string) []string {
		if len(env) == 0 {
			return nil
		}
		out := make([]string, 0, len(env))
		for _, kv := range env {
			switch {
			case strings.HasPrefix(kv, "NVIDIA_VISIBLE_DEVICES=") && visible != "":
				out = append(out, "NVIDIA_VISIBLE_DEVICES="+visible)
			case strings.HasPrefix(kv, "PUQ_VAAPI_RENDER_NODE="):
				if renderNode != "" {
					out = append(out, "PUQ_VAAPI_RENDER_NODE="+renderNode)
				}
			default:
				out = append(out, kv)
			}
		}
		return out
	}

	devices := make([]cdiDevice, 0, len(cards)+1)
	for _, card := range cards {
		if len(card.Nodes) == 0 {
			continue
		}
		idxStr := strconv.Itoa(card.Index)
		rn := card.RenderNode
		if rn == "" {
			rn = firstRenderNode(card.Nodes)
		}
		devices = append(devices, cdiDevice{
			Name: idxStr,
			ContainerEdits: cdiEdits{
				DeviceNodes: toDevNodes(card.Nodes),
				Mounts:      mounts,
				Env:         buildCardEnv(idxStr, rn),
			},
		})
	}
	devices = append(devices, cdiDevice{
		Name: "all",
		ContainerEdits: cdiEdits{
			DeviceNodes: toDevNodes(allNodes),
			Mounts:      mounts,
			Env:         buildCardEnv("all", firstRenderNode(allNodes)),
		},
	})

	spec := cdiSpec{
		CDIVersion: "0.6.0",
		Kind:       kind,
		Devices:    devices,
	}

	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return "", err
	}
	outPath := filepath.Join(cdiDir, filename)
	if err := os.WriteFile(outPath, append(data, '\n'), 0o644); err != nil {
		return "", err
	}
	return outPath, nil
}

// ListCDISpecs reads all *.json CDI specs from cdiDir for Driver Manager UI inspection.
func ListCDISpecs(cdiDir string) []CDISpecSummary {
	if cdiDir == "" {
		cdiDir = DefaultCDIDir
	}
	entries, err := os.ReadDir(cdiDir)
	if err != nil {
		return []CDISpecSummary{}
	}
	out := make([]CDISpecSummary, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(cdiDir, e.Name())
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var sp cdiSpec
		if err := json.Unmarshal(raw, &sp); err != nil {
			continue
		}
		var devNames, hostNodes []string
		for _, d := range sp.Devices {
			devNames = append(devNames, sp.Kind+"="+d.Name)
			for _, dn := range d.ContainerEdits.DeviceNodes {
				hostNodes = append(hostNodes, dn.Path)
			}
		}
		out = append(out, CDISpecSummary{
			Filename:    e.Name(),
			Path:        fullPath,
			Kind:        sp.Kind,
			DeviceNames: devNames,
			HostNodes:   dedupeSortedStrings(hostNodes),
		})
	}
	return out
}

// DiscoverHostGPUTargets enumerates all active CDI GPU targets (individual cards 0, 1, 2... and =all)
// published in cdiDir, enriched with live PCI slot and model names when available.
func DiscoverHostGPUTargets(sysRoot, devRoot, procRoot, cdiDir string) []HostGPUTarget {
	if cdiDir == "" {
		cdiDir = DefaultCDIDir
	}
	entries, err := os.ReadDir(cdiDir)
	if err != nil {
		return []HostGPUTarget{}
	}

	nvCards, _ := DiscoverNVIDIACards(sysRoot, devRoot, procRoot)
	intelCards := DiscoverDRMCardsForVendor(sysRoot, devRoot, []string{"8086"})
	amdCards := DiscoverDRMCardsForVendor(sysRoot, devRoot, []string{"1002"})
	virtioCards := DiscoverDRMCardsForVendor(sysRoot, devRoot, []string{"1234", "1af4", "1b36"})

	lookupCard := func(vendor string, idx int) (string, string) {
		var list []DiscoveredGPUCard
		switch vendor {
		case "nvidia":
			list = nvCards
		case "intel":
			list = intelCards
		case "amd":
			list = amdCards
		default:
			list = virtioCards
		}
		for _, c := range list {
			if c.Index == idx {
				return c.PCISlot, c.Name
			}
		}
		return "", ""
	}

	var targets []HostGPUTarget
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(cdiDir, e.Name()))
		if err != nil {
			continue
		}
		var sp cdiSpec
		if err := json.Unmarshal(raw, &sp); err != nil || sp.Kind == "" {
			continue
		}
		vendor := "virtio"
		vendorTitle := "VirtIO / Virtual GPU"
		switch {
		case strings.HasPrefix(sp.Kind, "nvidia.com/"):
			vendor = "nvidia"
			vendorTitle = "NVIDIA GPU"
		case strings.HasPrefix(sp.Kind, "intel.com/"):
			vendor = "intel"
			vendorTitle = "Intel Graphics"
		case strings.HasPrefix(sp.Kind, "amd.com/"):
			vendor = "amd"
			vendorTitle = "AMD Radeon GPU"
		}

		for _, dev := range sp.Devices {
			var nodes []string
			for _, dn := range dev.ContainerEdits.DeviceNodes {
				nodes = append(nodes, dn.Path)
			}
			nodes = dedupeSortedStrings(nodes)
			if len(nodes) == 0 {
				continue
			}
			cdiID := sp.Kind + "=" + dev.Name
			renderNode := firstRenderNode(nodes)
			if dev.Name == "all" {
				targets = append(targets, HostGPUTarget{
					CDIDevice:   cdiID,
					Vendor:      vendor,
					Index:       -1,
					IsAll:       true,
					Label:       fmt.Sprintf("All %s Cards (%s)", vendorTitle, cdiID),
					RenderNode:  renderNode,
					DeviceNodes: nodes,
					SharedReady: true,
				})
				continue
			}
			idx, pErr := strconv.Atoi(dev.Name)
			if pErr != nil {
				idx = 0
			}
			slot, model := lookupCard(vendor, idx)
			title := fmt.Sprintf("%s #%d", vendorTitle, idx)
			if model != "" {
				title = fmt.Sprintf("GPU %d · %s", idx, model)
			}
			if slot != "" {
				title += fmt.Sprintf(" (%s)", slot)
			}
			targets = append(targets, HostGPUTarget{
				CDIDevice:   cdiID,
				Vendor:      vendor,
				Index:       idx,
				IsAll:       false,
				Label:       title,
				PCISlot:     slot,
				RenderNode:  renderNode,
				DeviceNodes: nodes,
				SharedReady: true,
			})
		}
	}
	return targets
}

func dedupeSortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
