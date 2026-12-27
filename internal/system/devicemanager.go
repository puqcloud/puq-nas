// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DeviceCategoryKey identifies a stable category in the Device Manager tree.
const (
	DeviceCatSystem             = "system"
	DeviceCatStorageControllers = "storage_controllers"
	DeviceCatDiskDrives         = "disk_drives"
	DeviceCatNetworkAdapters    = "network_adapters"
	DeviceCatDisplayGPU         = "display_gpu"
	DeviceCatUSBDevices         = "usb_devices"
	DeviceCatPCIDevices         = "pci_devices"
	DeviceCatOtherDevices       = "other_devices"
)

// DeviceDriverInfo describes the kernel driver/module bound to a device.
type DeviceDriverInfo struct {
	Name            string            `json:"name"`
	Module          string            `json:"module,omitempty"`
	Version         string            `json:"version"`
	SrcVersion      string            `json:"srcversion,omitempty"`
	Origin          string            `json:"origin,omitempty"`
	State           string            `json:"state,omitempty"`
	SysfsDriverPath string            `json:"sysfs_driver_path,omitempty"`
	Parameters      map[string]string `json:"parameters,omitempty"`
}

// DeviceHardwareIDs contains bus hardware identifiers for a device.
type DeviceHardwareIDs struct {
	VendorID          string `json:"vendor_id,omitempty"`
	VendorName        string `json:"vendor_name,omitempty"`
	DeviceID          string `json:"device_id,omitempty"`
	DeviceName        string `json:"device_name,omitempty"`
	SubsystemVendorID string `json:"subsystem_vendor_id,omitempty"`
	SubsystemDeviceID string `json:"subsystem_device_id,omitempty"`
	SubsystemName     string `json:"subsystem_name,omitempty"`
	ClassID           string `json:"class_id,omitempty"`
	ClassName         string `json:"class_name,omitempty"`
	Revision          string `json:"revision,omitempty"`
	Modalias          string `json:"modalias,omitempty"`
}

// DeviceResources describes hardware resources and link speeds for a device.
type DeviceResources struct {
	IRQ              string   `json:"irq,omitempty"`
	NUMANode         string   `json:"numa_node,omitempty"`
	IOMMUGroup       string   `json:"iommu_group,omitempty"`
	PCIeCurrentSpeed string   `json:"pcie_current_speed,omitempty"`
	PCIeMaxSpeed     string   `json:"pcie_max_speed,omitempty"`
	PCIeCurrentWidth string   `json:"pcie_current_width,omitempty"`
	PCIeMaxWidth     string   `json:"pcie_max_width,omitempty"`
	USBSpeed         string   `json:"usb_speed,omitempty"`
	USBVersion       string   `json:"usb_version,omitempty"`
	IOPorts          []string `json:"io_ports,omitempty"`
	MemoryRegions    []string `json:"memory_regions,omitempty"`
}

// DeviceAttribute is a key-value detail field for the Device Manager inspector.
type DeviceAttribute struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// DeviceRelatedLink provides navigation hints to related Control Panel or Storage sections.
type DeviceRelatedLink struct {
	AppID   string `json:"app_id,omitempty"`
	Section string `json:"section,omitempty"`
	Label   string `json:"label,omitempty"`
	Note    string `json:"note,omitempty"`
}

// DiskStatusHint injects Storage Manager status into physical disk device entries.
type DiskStatusHint struct {
	BayNumber      int
	Status         string
	AllocationRole string
	PoolName       string
	USBMode        string
}

// SystemDevice represents one hardware node in the Device Manager tree.
type SystemDevice struct {
	ID            string             `json:"id"`
	Category      string             `json:"category"`
	Name          string             `json:"name"`
	Vendor        string             `json:"vendor,omitempty"`
	Model         string             `json:"model,omitempty"`
	Status        string             `json:"status"`
	StatusLabel   string             `json:"status_label"`
	HasProblem    bool               `json:"has_problem"`
	ProblemReason string             `json:"problem_reason,omitempty"`
	Bus           string             `json:"bus"`
	Slot          string             `json:"slot"`
	SysfsPath     string             `json:"sysfs_path,omitempty"`
	ByPath        string             `json:"by_path,omitempty"`
	StableID      string             `json:"stable_id,omitempty"`
	Driver        DeviceDriverInfo   `json:"driver"`
	HardwareIDs   DeviceHardwareIDs  `json:"hardware_ids"`
	Resources     DeviceResources    `json:"resources"`
	Attributes    []DeviceAttribute  `json:"attributes,omitempty"`
	Related       *DeviceRelatedLink `json:"related,omitempty"`
}

// DeviceCategoryGroup groups devices under one tree category.
type DeviceCategoryGroup struct {
	Key          string         `json:"key"`
	Label        string         `json:"label"`
	Count        int            `json:"count"`
	ProblemCount int            `json:"problem_count"`
	Devices      []SystemDevice `json:"devices"`
}

// DeviceInventory is the top-level response for Device Manager.
type DeviceInventory struct {
	Hostname       string                `json:"hostname"`
	KernelRelease  string                `json:"kernel_release"`
	Arch           string                `json:"arch"`
	CollectedAt    string                `json:"collected_at"`
	TotalDevices   int                   `json:"total_devices"`
	ProblemDevices int                   `json:"problem_devices"`
	DriversLoaded  int                   `json:"drivers_loaded"`
	Categories     []DeviceCategoryGroup `json:"categories"`
}

// DeviceProbeOptions configures sysfs/procfs paths and optional disk status hints.
type DeviceProbeOptions struct {
	SysRoot              string
	ProcRoot             string
	DevRoot              string
	ModulesRoot          string
	OptionalManifestPath string
	PCIIDsPath           string
	USBIDsPath           string
	DiskHints            map[string]DiskStatusHint
	ForceRefresh         bool
	RescanHook           func(context.Context) error
}

// DeviceCollector caches hardware ID tables and short-lived sysfs snapshots.
type DeviceCollector struct {
	mu           sync.Mutex
	cachedAt     time.Time
	cachedRaw    *deviceRawSnapshot
	cacheTTL     time.Duration
	pciIDsCache  map[string]*idsDatabase
	usbIDsCache  map[string]*idsDatabase
}

type deviceRawSnapshot struct {
	Hostname      string
	KernelRelease string
	Arch          string
	CollectedAt   string
	DriversLoaded int
	Devices       []SystemDevice
	Disks         []DiskInfo
}

type procModuleMeta struct {
	Name   string
	Size   string
	State  string
	Taint  string
	Holders string
}

type idsDatabase struct {
	vendors    map[string]string
	devices    map[string]string // key: "vvvv:dddd"
	subsystems map[string]string // key: "vvvv:dddd:svvv:sddd"
	classes    map[string]string // key: "cc" or "ccss"
}

var (
	fallbackPCIVendors = map[string]string{
		"1000": "Broadcom / LSI",
		"1022": "Advanced Micro Devices, Inc. [AMD]",
		"102b": "Matrox Electronics Systems Ltd.",
		"10de": "NVIDIA Corporation",
		"10ec": "Realtek Semiconductor Co., Ltd.",
		"1234": "QEMU Virtual Graphics",
		"14e4": "Broadcom Inc.",
		"15ad": "VMware",
		"15b3": "Mellanox Technologies",
		"1a03": "ASPEED Technology, Inc.",
		"1af4": "Red Hat, Inc. (VirtIO)",
		"1b21": "ASMedia Technology Inc.",
		"1b36": "Red Hat, Inc. (QEMU PCI)",
		"1b4b": "Marvell Technology Group Ltd.",
		"144d": "Samsung Electronics Co., Ltd.",
		"8086": "Intel Corporation",
	}
	fallbackUSBVendors = map[string]string{
		"0627": "Adomax Technology Co., Ltd. (QEMU USB)",
		"0781": "SanDisk Corp.",
		"090c": "Silicon Motion, Inc.",
		"0951": "Kingston Technology",
		"1d6b": "Linux Foundation",
		"8087": "Intel Corp.",
	}
	fallbackPCIClasses = map[string]string{
		"00":   "Unclassified device",
		"01":   "Mass storage controller",
		"0100": "SCSI storage controller",
		"0101": "IDE interface",
		"0104": "RAID bus controller",
		"0106": "SATA controller",
		"0107": "Serial Attached SCSI controller",
		"0108": "Non-Volatile memory controller",
		"02":   "Network controller",
		"0200": "Ethernet controller",
		"0280": "Network controller",
		"03":   "Display controller",
		"0300": "VGA compatible controller",
		"0302": "3D controller",
		"04":   "Multimedia controller",
		"0403": "Audio device",
		"05":   "Memory controller",
		"0500": "RAM memory",
		"06":   "Bridge",
		"0600": "Host bridge",
		"0601": "ISA bridge",
		"0604": "PCI bridge",
		"0680": "Bridge",
		"07":   "Communication controller",
		"08":   "Generic system peripheral",
		"0880": "System peripheral",
		"0c":   "Serial bus controller",
		"0c03": "USB controller",
		"0c05": "SMBus",
		"10":   "Encryption controller",
		"ff":   "Unassigned class",
	}
)

var categoryOrder = []struct {
	Key   string
	Label string
}{
	{DeviceCatSystem, "System & Processors"},
	{DeviceCatStorageControllers, "Storage Controllers"},
	{DeviceCatDiskDrives, "Disk Drives"},
	{DeviceCatNetworkAdapters, "Network Adapters"},
	{DeviceCatDisplayGPU, "Display Adapters / GPU"},
	{DeviceCatUSBDevices, "USB Controllers & Devices"},
	{DeviceCatPCIDevices, "PCI & System Devices"},
	{DeviceCatOtherDevices, "Other Devices"},
}

// NewDeviceCollector constructs a DeviceCollector with a 3-second snapshot TTL.
func NewDeviceCollector() *DeviceCollector {
	return &DeviceCollector{
		cacheTTL:    3 * time.Second,
		pciIDsCache: make(map[string]*idsDatabase),
		usbIDsCache: make(map[string]*idsDatabase),
	}
}

func normalizeProbeOptions(opts DeviceProbeOptions) DeviceProbeOptions {
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.DevRoot == "" {
		opts.DevRoot = "/dev"
	}
	if opts.PCIIDsPath == "" {
		opts.PCIIDsPath = "/usr/share/misc/pci.ids"
	}
	if opts.USBIDsPath == "" {
		opts.USBIDsPath = "/usr/share/misc/usb.ids"
	}
	return opts
}

// Rescan triggers a safe udev settle (when available) and refreshes the hardware inventory.
func (c *DeviceCollector) Rescan(ctx context.Context, opts DeviceProbeOptions) (DeviceInventory, error) {
	opts = normalizeProbeOptions(opts)
	if opts.RescanHook != nil {
		if err := opts.RescanHook(ctx); err != nil {
			return DeviceInventory{}, err
		}
	} else if udevadmPath, err := exec.LookPath("udevadm"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = exec.CommandContext(cctx, udevadmPath, "settle", "--timeout=3").Run()
		cancel()
	}

	c.mu.Lock()
	c.cachedRaw = nil
	c.cachedAt = time.Time{}
	c.mu.Unlock()

	opts.ForceRefresh = true
	return c.Collect(opts), nil
}

// Collect returns the categorized hardware & driver inventory, using a short-lived cache unless ForceRefresh is set.
func (c *DeviceCollector) Collect(opts DeviceProbeOptions) DeviceInventory {
	opts = normalizeProbeOptions(opts)

	c.mu.Lock()
	pciDB := c.loadPCIIDsLocked(opts.PCIIDsPath)
	usbDB := c.loadUSBIDsLocked(opts.USBIDsPath)

	var snap *deviceRawSnapshot
	if !opts.ForceRefresh && c.cachedRaw != nil && time.Since(c.cachedAt) < c.cacheTTL {
		snap = c.cachedRaw
	} else {
		snap = collectRawSnapshot(opts, pciDB, usbDB)
		c.cachedRaw = snap
		c.cachedAt = time.Now().UTC()
	}
	c.mu.Unlock()

	return buildInventoryFromSnapshot(snap, opts.DiskHints)
}

func (c *DeviceCollector) loadPCIIDsLocked(path string) *idsDatabase {
	if db, ok := c.pciIDsCache[path]; ok {
		return db
	}
	db := parseIDsFile(path, true)
	c.pciIDsCache[path] = db
	return db
}

func (c *DeviceCollector) loadUSBIDsLocked(path string) *idsDatabase {
	if db, ok := c.usbIDsCache[path]; ok {
		return db
	}
	db := parseIDsFile(path, false)
	c.usbIDsCache[path] = db
	return db
}

func parseIDsFile(path string, isPCI bool) *idsDatabase {
	db := &idsDatabase{
		vendors:    make(map[string]string),
		devices:    make(map[string]string),
		subsystems: make(map[string]string),
		classes:    make(map[string]string),
	}
	f, err := os.Open(path)
	if err != nil {
		return db
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)

	var curVendor, curDevice, curClass string
	inClassSection := false

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "C ") {
			inClassSection = true
			rest := strings.TrimSpace(line[2:])
			if parts := strings.SplitN(rest, "  ", 2); len(parts) == 2 {
				cid := strings.ToLower(strings.TrimSpace(parts[0]))
				db.classes[cid] = strings.TrimSpace(parts[1])
				curClass = cid
			}
			continue
		}
		if !inClassSection {
			if strings.HasPrefix(line, "\t\t") {
				if !isPCI || curVendor == "" || curDevice == "" {
					continue
				}
				rest := strings.TrimSpace(line)
				fields := strings.Fields(rest)
				if len(fields) >= 3 {
					sv := strings.ToLower(fields[0])
					sd := strings.ToLower(fields[1])
					name := strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
					name = strings.TrimSpace(strings.TrimPrefix(name, fields[1]))
					if len(sv) == 4 && len(sd) == 4 && name != "" {
						db.subsystems[curVendor+":"+curDevice+":"+sv+":"+sd] = name
					}
				}
				continue
			}
			if strings.HasPrefix(line, "\t") {
				if curVendor == "" {
					continue
				}
				rest := strings.TrimSpace(line)
				if len(rest) > 5 && rest[4] == ' ' {
					did := strings.ToLower(rest[:4])
					dname := strings.TrimSpace(rest[4:])
					curDevice = did
					if dname != "" {
						db.devices[curVendor+":"+did] = dname
					}
				}
				continue
			}
			if len(line) > 5 && line[4] == ' ' && isHexString(line[:4]) {
				vid := strings.ToLower(line[:4])
				vname := strings.TrimSpace(line[4:])
				curVendor = vid
				curDevice = ""
				if vname != "" {
					db.vendors[vid] = vname
				}
			}
		} else if curClass != "" && strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "\t\t") {
			rest := strings.TrimSpace(line)
			if len(rest) > 3 && rest[2] == ' ' && isHexString(rest[:2]) {
				sub := strings.ToLower(rest[:2])
				sname := strings.TrimSpace(rest[2:])
				if sname != "" {
					db.classes[curClass+sub] = sname
				}
			}
		}
	}
	return db
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func collectRawSnapshot(opts DeviceProbeOptions, pciDB, usbDB *idsDatabase) *deviceRawSnapshot {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "puq-nas"
	}
	kernelRel := readTrimmedFile(filepath.Join(opts.ProcRoot, "sys/kernel/osrelease"))
	if kernelRel == "" {
		kernelRel = "linux"
	}

	procMods := readProcModules(filepath.Join(opts.ProcRoot, "modules"))
	aliasIdx := loadModaliasIndex(opts)
	optionalMods := loadOptionalModulesSet(opts)
	devices := make([]SystemDevice, 0, 48)

	// 1. System & Processors
	devices = append(devices, collectSystemCoreDevices(opts)...)

	// 2. PCI Devices (parse first so Network Adapters & Storage Controllers can merge backing PCI slots)
	pciDevices, pciBySlot := collectPCIDevices(opts, pciDB, procMods, aliasIdx, optionalMods)
	consumedPCISlots := make(map[string]bool)

	// 3. Network Adapters (/sys/class/net/*) + unbound 02xxxx PCI NICs
	netDevices := collectNetworkDevices(opts, pciBySlot, consumedPCISlots, procMods)
	devices = append(devices, netDevices...)

	// 4. Emit remaining PCI devices into Storage Controllers, Display/GPU, USB Controllers, or PCI & System Devices
	for _, p := range pciDevices {
		if consumedPCISlots[p.Slot] {
			continue
		}
		devices = append(devices, p)
	}

	// 5. USB Devices (/sys/bus/usb/devices/*)
	devices = append(devices, collectUSBDevices(opts, usbDB, procMods)...)

	// 6. Physical Disks
	disks := discoverDisks(filepath.Join(opts.SysRoot, "block"), filepath.Join(opts.DevRoot, "disk/by-path"))

	return &deviceRawSnapshot{
		Hostname:      hostname,
		KernelRelease: kernelRel,
		Arch:          runtime.GOARCH,
		CollectedAt:   time.Now().UTC().Format(time.RFC3339),
		DriversLoaded: len(procMods),
		Devices:       devices,
		Disks:         disks,
	}
}

func buildInventoryFromSnapshot(snap *deviceRawSnapshot, diskHints map[string]DiskStatusHint) DeviceInventory {
	allDevices := make([]SystemDevice, 0, len(snap.Devices)+len(snap.Disks))
	allDevices = append(allDevices, snap.Devices...)
	allDevices = append(allDevices, buildDiskDevices(snap.Disks, diskHints)...)

	grouped := make(map[string][]SystemDevice)
	for _, dev := range allDevices {
		grouped[dev.Category] = append(grouped[dev.Category], dev)
	}

	categories := make([]DeviceCategoryGroup, 0, len(categoryOrder))
	total := 0
	problems := 0
	for _, cat := range categoryOrder {
		devs := grouped[cat.Key]
		if devs == nil {
			devs = []SystemDevice{}
		}
		sort.SliceStable(devs, func(i, j int) bool {
			if devs[i].HasProblem != devs[j].HasProblem {
				return devs[i].HasProblem
			}
			if devs[i].Name != devs[j].Name {
				return devs[i].Name < devs[j].Name
			}
			return devs[i].Slot < devs[j].Slot
		})
		probCnt := 0
		for _, d := range devs {
			if d.HasProblem {
				probCnt++
			}
		}
		total += len(devs)
		problems += probCnt
		categories = append(categories, DeviceCategoryGroup{
			Key:          cat.Key,
			Label:        cat.Label,
			Count:        len(devs),
			ProblemCount: probCnt,
			Devices:      devs,
		})
	}

	return DeviceInventory{
		Hostname:       snap.Hostname,
		KernelRelease:  snap.KernelRelease,
		Arch:           snap.Arch,
		CollectedAt:    snap.CollectedAt,
		TotalDevices:   total,
		ProblemDevices: problems,
		DriversLoaded:  snap.DriversLoaded,
		Categories:     categories,
	}
}

func readProcModules(path string) map[string]procModuleMeta {
	out := make(map[string]procModuleMeta)
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		taint := ""
		if len(fields) >= 7 {
			taint = strings.TrimSpace(fields[6])
		}
		out[normalizeModName(name)] = procModuleMeta{
			Name:    name,
			Size:    fields[1],
			Holders: fields[3],
			State:   fields[4],
			Taint:   taint,
		}
	}
	return out
}

func normalizeModName(name string) string {
	return strings.ReplaceAll(strings.TrimSpace(name), "-", "_")
}

func collectSystemCoreDevices(opts DeviceProbeOptions) []SystemDevice {
	var out []SystemDevice

	cpuModel, cpuCores := readCPUInfo(filepath.Join(opts.ProcRoot, "cpuinfo"))
	if cpuModel == "" {
		cpuModel = runtime.GOARCH + " Processor"
	}
	if cpuCores <= 0 {
		cpuCores = runtime.NumCPU()
	}
	cpuClock := parseCPUClockMHz(filepath.Join(opts.ProcRoot, "cpuinfo"))
	cpuAttrs := []DeviceAttribute{
		{Label: "Architecture", Value: runtime.GOARCH},
		{Label: "Logical Cores", Value: strconv.Itoa(cpuCores)},
	}
	if cpuClock > 0 {
		cpuAttrs = append(cpuAttrs, DeviceAttribute{Label: "Clock Speed", Value: fmt.Sprintf("%.0f MHz", cpuClock)})
	}
	out = append(out, SystemDevice{
		ID:          "sys:cpu",
		Category:    DeviceCatSystem,
		Name:        fmt.Sprintf("%s (%d cores)", cpuModel, cpuCores),
		Model:       cpuModel,
		Status:      "working",
		StatusLabel: "Working",
		Bus:         "CPU",
		Slot:        "socket0",
		Driver: DeviceDriverInfo{
			Name:    "kernel-cpu",
			Version: "Built-in / version unavailable",
			Origin:  "built-in",
			State:   "Built-in",
		},
		Attributes: cpuAttrs,
	})

	memBytes := readMemTotalBytes(filepath.Join(opts.ProcRoot, "meminfo"))
	var memAttrs []DeviceAttribute
	if rawMem, err := os.ReadFile(filepath.Join(opts.ProcRoot, "meminfo")); err == nil {
		b := parseMemInfoBreakdown(string(rawMem))
		memAttrs = append(memAttrs,
			DeviceAttribute{Label: "Total Memory", Value: fmt.Sprintf("%.1f GiB (%d MiB)", float64(b.memTotKB)/(1024*1024), b.memTotKB/1024)},
			DeviceAttribute{Label: "Available", Value: fmt.Sprintf("%d MiB", b.memAvailKB/1024)},
			DeviceAttribute{Label: "Swap Total", Value: fmt.Sprintf("%d MiB", b.swapTotKB/1024)},
		)
	} else {
		memAttrs = append(memAttrs, DeviceAttribute{
			Label: "Total Memory",
			Value: fmt.Sprintf("%.1f GiB", float64(memBytes)/(1024*1024*1024)),
		})
	}
	out = append(out, SystemDevice{
		ID:          "sys:memory",
		Category:    DeviceCatSystem,
		Name:        fmt.Sprintf("System Memory (%.1f GiB)", float64(memBytes)/(1024*1024*1024)),
		Status:      "working",
		StatusLabel: "Working",
		Bus:         "Memory",
		Slot:        "ram",
		Driver: DeviceDriverInfo{
			Name:    "kernel-mm",
			Version: "Built-in / version unavailable",
			Origin:  "built-in",
			State:   "Built-in",
		},
		Attributes: memAttrs,
	})

	dmiDir := filepath.Join(opts.SysRoot, "class/dmi/id")
	hwVendor, hwModel, boardVendor, boardName, biosVer := readDMIInfo(dmiDir)
	dmiName := strings.TrimSpace(strings.Join([]string{hwVendor, hwModel}, " "))
	if dmiName == "" {
		dmiName = strings.TrimSpace(strings.Join([]string{boardVendor, boardName}, " "))
	}
	if dmiName != "" {
		dmiAttrs := []DeviceAttribute{}
		if boardVendor != "" || boardName != "" {
			dmiAttrs = append(dmiAttrs, DeviceAttribute{Label: "Mainboard", Value: strings.TrimSpace(boardVendor + " " + boardName)})
		}
		if biosVer != "" {
			dmiAttrs = append(dmiAttrs, DeviceAttribute{Label: "BIOS / Firmware", Value: biosVer})
		}
		if ser := readDMISerial(dmiDir); ser != "" {
			dmiAttrs = append(dmiAttrs, DeviceAttribute{Label: "System Serial", Value: ser})
		}
		out = append(out, SystemDevice{
			ID:          "sys:platform",
			Category:    DeviceCatSystem,
			Name:        dmiName,
			Vendor:      hwVendor,
			Model:       hwModel,
			Status:      "working",
			StatusLabel: "Working",
			Bus:         "DMI",
			Slot:        "platform",
			SysfsPath:   dmiDir,
			Driver: DeviceDriverInfo{
				Name:    "dmi-sysfs",
				Version: "Built-in / version unavailable",
				Origin:  "built-in",
				State:   "Built-in",
			},
			Attributes: dmiAttrs,
		})
	}

	return out
}

func resolveModuleInfo(opts DeviceProbeOptions, driverName, moduleName, sysfsDriverPath string, procMods map[string]procModuleMeta) DeviceDriverInfo {
	info := DeviceDriverInfo{
		Name:            driverName,
		Module:          moduleName,
		SysfsDriverPath: sysfsDriverPath,
	}
	if driverName == "" && moduleName == "" {
		info.Origin = "none"
		info.State = "Unbound"
		return info
	}

	modKey := normalizeModName(moduleName)
	if modKey == "" {
		modKey = normalizeModName(driverName)
	}
	modDir := filepath.Join(opts.SysRoot, "module", modKey)
	if _, err := os.Stat(modDir); err != nil && driverName != "" && moduleName != "" {
		altDir := filepath.Join(opts.SysRoot, "module", normalizeModName(driverName))
		if _, altErr := os.Stat(altDir); altErr == nil {
			modDir = altDir
			modKey = normalizeModName(driverName)
		}
	}

	if ver := readTrimmedFile(filepath.Join(modDir, "version")); ver != "" {
		info.Version = ver
	} else {
		info.Version = "Built-in / version unavailable"
	}
	info.SrcVersion = readTrimmedFile(filepath.Join(modDir, "srcversion"))

	if pm, ok := procMods[modKey]; ok {
		info.State = pm.State
		if strings.Contains(pm.Taint, "O") {
			info.Origin = "loadable (out-of-tree)"
		} else {
			info.Origin = "loadable (in-tree)"
		}
		if info.Module == "" {
			info.Module = pm.Name
		}
	} else {
		info.State = "Built-in"
		info.Origin = "built-in"
	}

	paramsDir := filepath.Join(modDir, "parameters")
	if entries, err := os.ReadDir(paramsDir); err == nil && len(entries) > 0 {
		params := make(map[string]string)
		for _, e := range entries {
			if len(params) >= 12 || e.IsDir() {
				continue
			}
			pname := e.Name()
			lower := strings.ToLower(pname)
			if strings.Contains(lower, "pass") || strings.Contains(lower, "secret") || strings.Contains(lower, "token") || strings.Contains(lower, "key") {
				continue
			}
			val := readTrimmedFile(filepath.Join(paramsDir, pname))
			if val != "" && len(val) <= 64 {
				params[pname] = val
			}
		}
		if len(params) > 0 {
			info.Parameters = params
		}
	}

	return info
}

func readHexID(path string) string {
	raw := strings.ToLower(readTrimmedFile(path))
	raw = strings.TrimPrefix(raw, "0x")
	return raw
}

func lookupPCINames(db *idsDatabase, vid, did, svid, sdid, classHex string) (vName, dName, sName, cName string) {
	if db != nil {
		vName = db.vendors[vid]
		dName = db.devices[vid+":"+did]
		if svid != "" && sdid != "" {
			sName = db.subsystems[vid+":"+did+":"+svid+":"+sdid]
		}
		if len(classHex) >= 4 {
			cName = db.classes[classHex[:4]]
		}
		if cName == "" && len(classHex) >= 2 {
			cName = db.classes[classHex[:2]]
		}
	}
	if vName == "" {
		vName = fallbackPCIVendors[vid]
	}
	if cName == "" && len(classHex) >= 4 {
		cName = fallbackPCIClasses[classHex[:4]]
	}
	if cName == "" && len(classHex) >= 2 {
		cName = fallbackPCIClasses[classHex[:2]]
	}
	return
}

type modaliasRule struct {
	pattern string
	module  string
}

type modaliasIndex struct {
	pciRules []modaliasRule
}

func loadModaliasIndex(opts DeviceProbeOptions) modaliasIndex {
	modsRoot := opts.ModulesRoot
	if modsRoot == "" {
		modsRoot = "/lib/modules"
	}
	var aliasPath string
	if krel := readTrimmedFile(filepath.Join(opts.ProcRoot, "sys/kernel/osrelease")); krel != "" {
		cand := filepath.Join(modsRoot, krel, "modules.alias")
		if _, err := os.Stat(cand); err == nil {
			aliasPath = cand
		}
	}
	if aliasPath == "" {
		if matches, _ := filepath.Glob(filepath.Join(modsRoot, "*", "modules.alias")); len(matches) > 0 {
			aliasPath = matches[0]
		}
	}
	if aliasPath == "" {
		return modaliasIndex{}
	}
	f, err := os.Open(aliasPath)
	if err != nil {
		return modaliasIndex{}
	}
	defer f.Close()
	var idx modaliasIndex
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "alias ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pat := fields[1]
		mod := normalizeModName(fields[2])
		if strings.HasPrefix(pat, "pci:") {
			idx.pciRules = append(idx.pciRules, modaliasRule{pattern: pat, module: mod})
		}
	}
	return idx
}

func (idx modaliasIndex) matchPCI(modalias string) string {
	if modalias == "" || len(idx.pciRules) == 0 {
		return ""
	}
	for _, r := range idx.pciRules {
		if ok, _ := path.Match(r.pattern, modalias); ok {
			return r.module
		}
	}
	return ""
}

func loadOptionalModulesSet(opts DeviceProbeOptions) map[string]bool {
	out := make(map[string]bool)
	manPath := opts.OptionalManifestPath
	if manPath == "" {
		manPath = "/lib/modules/optional/manifest.json"
	}
	raw, err := os.ReadFile(manPath)
	if err == nil {
		var parsed struct {
			Drivers map[string][]string `json:"drivers"`
		}
		if json.Unmarshal(raw, &parsed) == nil {
			for _, list := range parsed.Drivers {
				for _, p := range list {
					base := filepath.Base(p)
					base = strings.TrimSuffix(base, ".ko.zst")
					base = strings.TrimSuffix(base, ".ko.xz")
					base = strings.TrimSuffix(base, ".ko")
					if base != "" {
						out[normalizeModName(base)] = true
					}
				}
			}
		}
	}
	if modsRoot := opts.ModulesRoot; modsRoot == "" {
		modsRoot = "/lib/modules"
	} else if ents, err := os.ReadDir(filepath.Join(modsRoot, "optional")); err == nil {
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".ko") {
				out[normalizeModName(strings.TrimSuffix(e.Name(), ".ko"))] = true
			}
		}
	}
	return out
}

func isPassivePCIClass(classHex string) bool {
	if len(classHex) < 4 {
		return false
	}
	prefix4 := classHex[:4]
	prefix2 := classHex[:2]
	switch prefix4 {
	case "0600", "0601", "0602", "0603", "0604", "0680",
		"0500", "0800", "0801", "0802", "0803", "0880",
		"0780", "0c05", "0c80", "1100", "1101", "1180":
		return true
	}
	return prefix2 == "05" || prefix2 == "06" || prefix2 == "08" || prefix2 == "11"
}

func isPassiveSystemPCIDevice(vid, did, classHex, slot string) bool {
	if isPassivePCIClass(classHex) {
		return true
	}
	// Intel Xeon uncore / IMC / QPI registers typically reside on high PCI buses (0x3f, 0x7f, 0xff).
	if vid == "8086" && (strings.Contains(slot, ":3f:") || strings.Contains(slot, ":7f:") || strings.Contains(slot, ":ff:")) {
		return true
	}
	return false
}

func classifyPCICategory(classHex string) string {
	if len(classHex) < 2 {
		return DeviceCatPCIDevices
	}
	switch classHex[:2] {
	case "01":
		return DeviceCatStorageControllers
	case "02":
		return DeviceCatNetworkAdapters
	case "03":
		return DeviceCatDisplayGPU
	case "0c":
		if len(classHex) >= 4 && classHex[:4] == "0c03" {
			return DeviceCatUSBDevices
		}
		return DeviceCatPCIDevices
	case "ff":
		return DeviceCatOtherDevices
	default:
		return DeviceCatPCIDevices
	}
}

func collectPCIDevices(opts DeviceProbeOptions, pciDB *idsDatabase, procMods map[string]procModuleMeta, aliasIdx modaliasIndex, optionalMods map[string]bool) ([]SystemDevice, map[string]SystemDevice) {
	pciDir := filepath.Join(opts.SysRoot, "bus/pci/devices")
	entries, err := os.ReadDir(pciDir)
	if err != nil {
		return nil, map[string]SystemDevice{}
	}

	out := make([]SystemDevice, 0, len(entries))
	bySlot := make(map[string]SystemDevice, len(entries))

	for _, entry := range entries {
		slot := entry.Name()
		devDir := filepath.Join(pciDir, slot)
		vid := readHexID(filepath.Join(devDir, "vendor"))
		did := readHexID(filepath.Join(devDir, "device"))
		svid := readHexID(filepath.Join(devDir, "subsystem_vendor"))
		sdid := readHexID(filepath.Join(devDir, "subsystem_device"))
		classHex := readHexID(filepath.Join(devDir, "class"))
		rev := readHexID(filepath.Join(devDir, "revision"))
		modalias := readTrimmedFile(filepath.Join(devDir, "modalias"))

		vName, dName, sName, cName := lookupPCINames(pciDB, vid, did, svid, sdid, classHex)
		cat := classifyPCICategory(classHex)

		// Resolve driver (including VirtIO child bus driver when parent is virtio-pci).
		driverName := ""
		driverSysfsPath := ""
		if drvLink, err := os.Readlink(filepath.Join(devDir, "driver")); err == nil {
			driverName = filepath.Base(drvLink)
			driverSysfsPath = filepath.Join(devDir, "driver")
		}
		moduleName := ""
		if modLink, err := os.Readlink(filepath.Join(devDir, "driver/module")); err == nil {
			moduleName = filepath.Base(modLink)
		}

		if driverName == "virtio-pci" {
			if subEntries, err := os.ReadDir(devDir); err == nil {
				for _, se := range subEntries {
					if strings.HasPrefix(se.Name(), "virtio") {
						if subDrv, err := os.Readlink(filepath.Join(devDir, se.Name(), "driver")); err == nil {
							subDrvName := filepath.Base(subDrv)
							if subDrvName != "" {
								driverName = fmt.Sprintf("%s (%s)", subDrvName, driverName)
								driverSysfsPath = filepath.Join(devDir, se.Name(), "driver")
							}
							if subMod, err := os.Readlink(filepath.Join(devDir, se.Name(), "driver/module")); err == nil {
								moduleName = filepath.Base(subMod)
							} else {
								moduleName = subDrvName
							}
						}
						break
					}
				}
			}
		}

		drvInfo := resolveModuleInfo(opts, driverName, moduleName, driverSysfsPath, procMods)
		status := "working"
		statusLabel := "Working"
		hasProblem := false
		problemReason := ""

		enableFlag := readTrimmedFile(filepath.Join(devDir, "enable"))
		brokenParity := readTrimmedFile(filepath.Join(devDir, "broken_parity_status"))

		if driverName == "" {
			matchedMod := aliasIdx.matchPCI(modalias)
			if brokenParity == "1" {
				status = "error"
				statusLabel = "Error"
				hasProblem = true
				problemReason = fmt.Sprintf("PCI parity error reported on device %s:%s.", vid, did)
			} else if matchedMod != "" {
				if _, loaded := procMods[matchedMod]; loaded {
					status = "init_failed"
					statusLabel = "Init failed"
					hasProblem = true
					drvInfo = DeviceDriverInfo{
						Name:   matchedMod,
						Module: matchedMod,
						Origin: "loadable (in-tree)",
						State:  "Initialization failed",
					}
					problemReason = fmt.Sprintf("Kernel module %s is loaded, but device initialization did not bind (%s:%s).", matchedMod, vid, did)
				} else if optionalMods[matchedMod] {
					status = "optional_available"
					statusLabel = "Optional driver"
					hasProblem = false
					drvInfo = DeviceDriverInfo{
						Name:   matchedMod,
						Module: matchedMod,
						Origin: "optional",
						State:  "Available as optional",
					}
				} else if isPassiveSystemPCIDevice(vid, did, classHex, slot) {
					status = "working"
					statusLabel = "System function"
					hasProblem = false
					drvInfo = DeviceDriverInfo{
						Name:    "kernel-system",
						Version: "No standalone driver required",
						Origin:  "built-in",
						State:   "Built-in / System",
					}
				} else {
					status = "no_driver"
					statusLabel = "No driver"
					hasProblem = true
					drvInfo = DeviceDriverInfo{
						Name:   matchedMod,
						Module: matchedMod,
						Origin: "unloaded",
						State:  "Unbound",
					}
					problemReason = fmt.Sprintf("Matching kernel module %s is not active for %s:%s.", matchedMod, vid, did)
				}
			} else if isPassiveSystemPCIDevice(vid, did, classHex, slot) {
				status = "working"
				statusLabel = "System function"
				hasProblem = false
				drvInfo = DeviceDriverInfo{
					Name:    "kernel-system",
					Version: "No standalone driver required",
					Origin:  "built-in",
					State:   "Built-in / System",
				}
			} else if enableFlag == "0" {
				status = "disabled"
				statusLabel = "Disabled"
				hasProblem = true
				problemReason = fmt.Sprintf("Device is disabled or has no active driver. Vendor/Device ID: %s:%s.", vid, did)
			} else {
				status = "no_driver"
				statusLabel = "No matching driver"
				hasProblem = true
				problemReason = fmt.Sprintf("No matching kernel driver alias found for %s:%s.", vid, did)
			}
		} else if brokenParity == "1" {
			status = "error"
			statusLabel = "Error"
			hasProblem = true
			problemReason = fmt.Sprintf("PCI parity error reported while driver %s is bound.", driverName)
		}

		displayName := dName
		if displayName == "" {
			if sName != "" {
				displayName = sName
			} else if cName != "" {
				displayName = fmt.Sprintf("%s (%s:%s)", cName, vid, did)
			} else {
				displayName = fmt.Sprintf("Unknown PCI Device (%s:%s)", vid, did)
			}
		} else if vName != "" && !strings.Contains(strings.ToLower(displayName), strings.ToLower(strings.Split(vName, " ")[0])) {
			displayName = vName + " " + displayName
		}

		res := readPCIResources(devDir)
		var related *DeviceRelatedLink
		if status == "optional_available" {
			related = &DeviceRelatedLink{
				AppID:   "control-panel",
				Section: "drivers",
				Label:   "Open Driver Manager",
				Note:    "This device has an optional driver staged in /lib/modules/optional and can be activated via Control Panel -> Driver Manager.",
			}
		} else if cat == DeviceCatDisplayGPU {
			related = &DeviceRelatedLink{
				AppID:   "control-panel",
				Section: "drivers",
				Label:   "Open Driver Manager",
				Note:    "Out-of-tree, optional, and server BMC GPU drivers are managed in Control Panel -> Driver Manager.",
			}
		}

		dev := SystemDevice{
			ID:            "pci:" + slot,
			Category:      cat,
			Name:          displayName,
			Vendor:        vName,
			Model:         dName,
			Status:        status,
			StatusLabel:   statusLabel,
			HasProblem:    hasProblem,
			ProblemReason: problemReason,
			Bus:           "PCI",
			Slot:          slot,
			SysfsPath:     devDir,
			Driver:        drvInfo,
			HardwareIDs: DeviceHardwareIDs{
				VendorID:          vid,
				VendorName:        vName,
				DeviceID:          did,
				DeviceName:        dName,
				SubsystemVendorID: svid,
				SubsystemDeviceID: sdid,
				SubsystemName:     sName,
				ClassID:           classHex,
				ClassName:         cName,
				Revision:          rev,
				Modalias:          modalias,
			},
			Resources: res,
			Related:   related,
		}
		out = append(out, dev)
		bySlot[slot] = dev
	}

	return out, bySlot
}

func readPCIResources(devDir string) DeviceResources {
	var res DeviceResources
	if irq := readTrimmedFile(filepath.Join(devDir, "irq")); irq != "" && irq != "0" && !strings.HasPrefix(irq, "-") {
		res.IRQ = irq
	}
	if numa := readTrimmedFile(filepath.Join(devDir, "numa_node")); numa != "" && numa != "-1" {
		res.NUMANode = numa
	}
	if iommuLink, err := os.Readlink(filepath.Join(devDir, "iommu_group")); err == nil {
		res.IOMMUGroup = filepath.Base(iommuLink)
	}
	res.PCIeCurrentSpeed = readTrimmedFile(filepath.Join(devDir, "current_link_speed"))
	res.PCIeMaxSpeed = readTrimmedFile(filepath.Join(devDir, "max_link_speed"))
	res.PCIeCurrentWidth = readTrimmedFile(filepath.Join(devDir, "current_link_width"))
	res.PCIeMaxWidth = readTrimmedFile(filepath.Join(devDir, "max_link_width"))

	if rawRes, err := os.ReadFile(filepath.Join(devDir, "resource")); err == nil {
		for _, line := range strings.Split(string(rawRes), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 {
				continue
			}
			start, err1 := strconv.ParseUint(strings.TrimPrefix(fields[0], "0x"), 16, 64)
			end, err2 := strconv.ParseUint(strings.TrimPrefix(fields[1], "0x"), 16, 64)
			flags, err3 := strconv.ParseUint(strings.TrimPrefix(fields[2], "0x"), 16, 64)
			if err1 != nil || err2 != nil || err3 != nil || start == 0 || end < start {
				continue
			}
			span := fmt.Sprintf("0x%x-0x%x", start, end)
			if flags&0x100 != 0 && len(res.IOPorts) < 6 {
				res.IOPorts = append(res.IOPorts, span)
			} else if flags&0x200 != 0 && len(res.MemoryRegions) < 6 {
				res.MemoryRegions = append(res.MemoryRegions, span)
			}
		}
	}
	return res
}

func collectNetworkDevices(opts DeviceProbeOptions, pciBySlot map[string]SystemDevice, consumedPCISlots map[string]bool, procMods map[string]procModuleMeta) []SystemDevice {
	netDir := filepath.Join(opts.SysRoot, "class/net")
	entries, err := os.ReadDir(netDir)
	if err != nil {
		return nil
	}

	var out []SystemDevice
	for _, entry := range entries {
		iface := entry.Name()
		if iface == "lo" || iface == "bonding_masters" {
			continue
		}
		ifaceDir := filepath.Join(netDir, iface)
		if st, statErr := os.Stat(ifaceDir); statErr != nil || !st.IsDir() {
			continue
		}
		operstate := readTrimmedFile(filepath.Join(ifaceDir, "operstate"))
		mac := readTrimmedFile(filepath.Join(ifaceDir, "address"))
		mtu := readTrimmedFile(filepath.Join(ifaceDir, "mtu"))
		speed := readTrimmedFile(filepath.Join(ifaceDir, "speed"))
		duplex := readTrimmedFile(filepath.Join(ifaceDir, "duplex"))
		uevent := readTrimmedFile(filepath.Join(ifaceDir, "uevent"))

		attrs := []DeviceAttribute{
			{Label: "Interface", Value: iface},
		}
		if operstate != "" {
			attrs = append(attrs, DeviceAttribute{Label: "Link State", Value: operstate})
		}
		if mac != "" {
			attrs = append(attrs, DeviceAttribute{Label: "MAC Address", Value: mac})
		}
		if mtu != "" {
			attrs = append(attrs, DeviceAttribute{Label: "MTU", Value: mtu})
		}
		if speed != "" && !strings.HasPrefix(speed, "-") {
			attrs = append(attrs, DeviceAttribute{Label: "Link Speed", Value: speed + " Mbps"})
		}
		if duplex != "" && duplex != "unknown" {
			attrs = append(attrs, DeviceAttribute{Label: "Duplex", Value: duplex})
		}
		if liveIface, err := net.InterfaceByName(iface); err == nil {
			if addrs, err := liveIface.Addrs(); err == nil && len(addrs) > 0 {
				ips := make([]string, 0, len(addrs))
				for _, a := range addrs {
					ips = append(ips, a.String())
				}
				attrs = append(attrs, DeviceAttribute{Label: "Addresses", Value: strings.Join(ips, ", ")})
			}
		}

		// Try to associate with backing PCI device.
		var backingPCI *SystemDevice
		devTarget, devErr := filepath.EvalSymlinks(filepath.Join(ifaceDir, "device"))
		if devErr == nil {
			base := filepath.Base(devTarget)
			if p, ok := pciBySlot[base]; ok {
				backingPCI = &p
				consumedPCISlots[base] = true
			} else {
				// VirtIO net devices sit at <slot>/virtioN
				parentBase := filepath.Base(filepath.Dir(devTarget))
				if p, ok := pciBySlot[parentBase]; ok {
					backingPCI = &p
					consumedPCISlots[parentBase] = true
				}
			}
		}

		if backingPCI != nil {
			dev := *backingPCI
			dev.ID = "net:" + iface
			dev.Category = DeviceCatNetworkAdapters
			dev.Name = fmt.Sprintf("%s (%s)", iface, backingPCI.Name)
			dev.Attributes = append(attrs, backingPCI.Attributes...)
			dev.Related = &DeviceRelatedLink{
				AppID:   "control-panel",
				Section: "network",
				Label:   "Open Network Settings",
			}
			out = append(out, dev)
			continue
		}

		// Virtual or USB-backed network interface.
		drvName := ""
		modName := ""
		drvSysfs := ""
		if drvLink, err := os.Readlink(filepath.Join(ifaceDir, "device/driver")); err == nil {
			drvName = filepath.Base(drvLink)
			drvSysfs = filepath.Join(ifaceDir, "device/driver")
		}
		if modLink, err := os.Readlink(filepath.Join(ifaceDir, "device/driver/module")); err == nil {
			modName = filepath.Base(modLink)
		}
		bus := "Virtual"
		if drvName != "" {
			bus = "NIC"
		} else {
			for _, line := range strings.Split(uevent, "\n") {
				if strings.HasPrefix(line, "DEVTYPE=") {
					dt := strings.TrimPrefix(line, "DEVTYPE=")
					switch dt {
					case "bond":
						drvName = "bonding"
						modName = "bonding"
					case "bridge":
						drvName = "bridge"
						modName = "bridge"
					case "vlan":
						drvName = "8021q"
						modName = "8021q"
					}
				}
			}
			if drvName == "" {
				if _, err := os.Stat(filepath.Join(ifaceDir, "bonding")); err == nil {
					drvName = "bonding"
					modName = "bonding"
				} else if _, err := os.Stat(filepath.Join(ifaceDir, "bridge")); err == nil {
					drvName = "bridge"
					modName = "bridge"
				}
			}
		}

		drvInfo := resolveModuleInfo(opts, drvName, modName, drvSysfs, procMods)
		if drvName == "" {
			drvInfo = DeviceDriverInfo{
				Name:    "net-core",
				Version: "Built-in / version unavailable",
				Origin:  "built-in",
				State:   "Built-in",
			}
		}

		out = append(out, SystemDevice{
			ID:          "net:" + iface,
			Category:    DeviceCatNetworkAdapters,
			Name:        iface,
			Status:      "working",
			StatusLabel: "Working",
			Bus:         bus,
			Slot:        iface,
			SysfsPath:   ifaceDir,
			Driver:      drvInfo,
			Attributes:  attrs,
			Related: &DeviceRelatedLink{
				AppID:   "control-panel",
				Section: "network",
				Label:   "Open Network Settings",
			},
		})
	}

	return out
}

func collectUSBDevices(opts DeviceProbeOptions, usbDB *idsDatabase, procMods map[string]procModuleMeta) []SystemDevice {
	usbDir := filepath.Join(opts.SysRoot, "bus/usb/devices")
	entries, err := os.ReadDir(usbDir)
	if err != nil {
		return nil
	}

	var out []SystemDevice
	for _, entry := range entries {
		name := entry.Name()
		if strings.Contains(name, ":") {
			// Interface sub-node; inspected via parent device.
			continue
		}
		devDir := filepath.Join(usbDir, name)
		vid := readHexID(filepath.Join(devDir, "idVendor"))
		pid := readHexID(filepath.Join(devDir, "idProduct"))
		if vid == "" || pid == "" {
			continue
		}

		manufacturer := readTrimmedFile(filepath.Join(devDir, "manufacturer"))
		product := readTrimmedFile(filepath.Join(devDir, "product"))
		serial := readTrimmedFile(filepath.Join(devDir, "serial"))
		speed := readTrimmedFile(filepath.Join(devDir, "speed"))
		usbVer := readTrimmedFile(filepath.Join(devDir, "version"))
		devClass := readHexID(filepath.Join(devDir, "bDeviceClass"))
		authorized := readTrimmedFile(filepath.Join(devDir, "authorized"))
		modalias := readTrimmedFile(filepath.Join(devDir, "modalias"))

		vName := manufacturer
		dName := product
		if usbDB != nil {
			if vName == "" {
				vName = usbDB.vendors[vid]
			}
			if dName == "" {
				dName = usbDB.devices[vid+":"+pid]
			}
		}
		if vName == "" {
			vName = fallbackUSBVendors[vid]
		}

		// Collect bound drivers on the USB device node and all its :config.iface children.
		drvSet := make(map[string]struct{})
		var drivers []string
		var firstMod, firstDrvPath string
		addDriver := func(drvDir string) {
			if drvLink, err := os.Readlink(drvDir); err == nil {
				d := filepath.Base(drvLink)
				if _, seen := drvSet[d]; !seen {
					drvSet[d] = struct{}{}
					drivers = append(drivers, d)
					if firstDrvPath == "" {
						firstDrvPath = drvDir
					}
					if firstMod == "" {
						if modLink, err := os.Readlink(filepath.Join(drvDir, "module")); err == nil {
							firstMod = filepath.Base(modLink)
						} else {
							firstMod = d
						}
					}
				}
			}
		}
		addDriver(filepath.Join(devDir, "driver"))
		for _, sub := range entries {
			if strings.HasPrefix(sub.Name(), name+":") {
				addDriver(filepath.Join(usbDir, sub.Name(), "driver"))
			}
		}
		if len(drivers) == 0 {
			if subEntries, err := os.ReadDir(devDir); err == nil {
				for _, sub := range subEntries {
					if strings.HasPrefix(sub.Name(), name+":") {
						addDriver(filepath.Join(devDir, sub.Name(), "driver"))
					}
				}
			}
		}

		driverName := strings.Join(drivers, ", ")
		drvInfo := resolveModuleInfo(opts, driverName, firstMod, firstDrvPath, procMods)

		isRootHub := strings.HasPrefix(name, "usb")
		status := "working"
		statusLabel := "Working"
		hasProblem := false
		problemReason := ""

		if !isRootHub && authorized == "0" {
			status = "disabled"
			statusLabel = "Disabled"
			hasProblem = true
			problemReason = fmt.Sprintf("USB device is disabled (unauthorized). Vendor/Product ID: %s:%s.", vid, pid)
		} else if !isRootHub && driverName == "" {
			status = "no_driver"
			statusLabel = "No driver"
			hasProblem = true
			problemReason = fmt.Sprintf("No kernel driver is bound to this USB device. Vendor/Device ID: %s:%s.", vid, pid)
		}

		displayName := strings.TrimSpace(strings.Join([]string{vName, dName}, " "))
		if dName != "" && vName != "" && strings.Contains(strings.ToLower(dName), strings.ToLower(strings.Split(vName, " ")[0])) {
			displayName = dName
		}
		if displayName == "" {
			displayName = fmt.Sprintf("Unknown USB Device (%s:%s)", vid, pid)
		}

		attrs := []DeviceAttribute{
			{Label: "USB Port", Value: name},
		}
		if serial != "" {
			attrs = append(attrs, DeviceAttribute{Label: "Serial", Value: serial})
		}

		var res DeviceResources
		if speed != "" {
			res.USBSpeed = speed + " Mbps"
		}
		if usbVer != "" {
			res.USBVersion = usbVer
		}

		out = append(out, SystemDevice{
			ID:            "usb:" + name,
			Category:      DeviceCatUSBDevices,
			Name:          displayName,
			Vendor:        vName,
			Model:         dName,
			Status:        status,
			StatusLabel:   statusLabel,
			HasProblem:    hasProblem,
			ProblemReason: problemReason,
			Bus:           "USB",
			Slot:          name,
			SysfsPath:     devDir,
			Driver:        drvInfo,
			HardwareIDs: DeviceHardwareIDs{
				VendorID:   vid,
				VendorName: vName,
				DeviceID:   pid,
				DeviceName: dName,
				ClassID:    devClass,
				Modalias:   modalias,
			},
			Resources:  res,
			Attributes: attrs,
		})
	}
	return out
}

func buildDiskDevices(disks []DiskInfo, hints map[string]DiskStatusHint) []SystemDevice {
	out := make([]SystemDevice, 0, len(disks))
	nonBootIdx := 0
	for _, d := range disks {
		var hint DiskStatusHint
		hasHint := false
		if hints != nil {
			if h, ok := hints[d.DevPath]; ok {
				hint = h
				hasHint = true
			} else if h, ok := hints[d.Name]; ok {
				hint = h
				hasHint = true
			} else if d.DiskUUID != "" {
				if h, ok := hints[d.DiskUUID]; ok {
					hint = h
					hasHint = true
				}
			}
		}

		label := ""
		if d.IsBootUSB {
			label = fmt.Sprintf("Boot USB (%s)", d.Name)
		} else {
			nonBootIdx++
			bay := nonBootIdx
			if hasHint && hint.BayNumber > 0 {
				bay = hint.BayNumber
			}
			label = fmt.Sprintf("Drive %d (%s)", bay, d.Name)
		}

		modelDesc := strings.TrimSpace(strings.Join([]string{d.Vendor, d.Model}, " "))
		if modelDesc != "" {
			label = fmt.Sprintf("%s — %s", label, modelDesc)
		}

		status := "working"
		statusLabel := "Working"
		hasProblem := false
		problemReason := ""

		if d.IsBootUSB {
			statusLabel = "Boot USB"
		} else if hasHint && hint.Status != "" {
			statusLabel = hint.Status
			if strings.EqualFold(hint.Status, "Deactivated") {
				status = "disabled"
				hasProblem = true
				problemReason = fmt.Sprintf("Drive is deactivated in Storage Manager (%s).", hint.AllocationRole)
			}
		}

		drvName := inferDiskDriverName(d)
		drvInfo := DeviceDriverInfo{
			Name:    drvName,
			Module:  drvName,
			Version: "Built-in / version unavailable",
			Origin:  "kernel-block",
			State:   "Active",
		}

		attrs := []DeviceAttribute{
			{Label: "Device Node", Value: d.DevPath},
			{Label: "Media Type", Value: d.MediaType},
			{Label: "Bus Type", Value: d.BusType},
			{Label: "Capacity", Value: formatBytesIEC(d.SizeBytes)},
			{Label: "Sector Size", Value: fmt.Sprintf("%d / %d B", d.LogicalBlockSize, d.PhysicalBlockSize)},
		}
		if d.Serial != "" {
			attrs = append(attrs, DeviceAttribute{Label: "Serial", Value: d.Serial})
		}
		if d.Firmware != "" {
			attrs = append(attrs, DeviceAttribute{Label: "Firmware", Value: d.Firmware})
		}
		if d.TempCelsius > 0 {
			attrs = append(attrs, DeviceAttribute{Label: "Temperature", Value: fmt.Sprintf("%d C", d.TempCelsius)})
		}
		if hasHint && hint.AllocationRole != "" && hint.AllocationRole != "-" {
			attrs = append(attrs, DeviceAttribute{Label: "Allocation", Value: hint.AllocationRole})
		}

		var related *DeviceRelatedLink
		if !d.IsBootUSB {
			related = &DeviceRelatedLink{
				AppID:   "storage-manager",
				Section: "hdd-ssd",
				Label:   "Open in Storage Manager",
			}
		}

		out = append(out, SystemDevice{
			ID:            "disk:" + d.Name,
			Category:      DeviceCatDiskDrives,
			Name:          label,
			Vendor:        d.Vendor,
			Model:         d.Model,
			Status:        status,
			StatusLabel:   statusLabel,
			HasProblem:    hasProblem,
			ProblemReason: problemReason,
			Bus:           d.BusType,
			Slot:          d.DevPath,
			ByPath:        d.ByPath,
			StableID:      d.DiskUUID,
			Driver:        drvInfo,
			Attributes:    attrs,
			Related:       related,
		})
	}
	return out
}

func inferDiskDriverName(d DiskInfo) string {
	switch {
	case d.BusType == "NVMe" || strings.HasPrefix(d.Name, "nvme"):
		return "nvme"
	case d.BusType == "USB":
		return "usb-storage / uas"
	case strings.HasPrefix(d.Name, "vd"):
		return "virtio_blk"
	default:
		return "sd / scsi"
	}
}

func formatBytesIEC(b uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	switch {
	case b >= tib:
		return fmt.Sprintf("%.2f TiB", float64(b)/float64(tib))
	case b >= gib:
		return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%.1f MiB", float64(b)/float64(mib))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// FormatDeviceReportText renders a diagnostic plain-text report for Export Report.
func FormatDeviceReportText(inv DeviceInventory) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "PUQ-NAS Hardware & Driver Report\n")
	fmt.Fprintf(&sb, "================================\n")
	fmt.Fprintf(&sb, "Hostname:        %s\n", inv.Hostname)
	fmt.Fprintf(&sb, "Kernel:          %s (%s)\n", inv.KernelRelease, inv.Arch)
	fmt.Fprintf(&sb, "Collected At:    %s\n", inv.CollectedAt)
	fmt.Fprintf(&sb, "Total Devices:   %d\n", inv.TotalDevices)
	fmt.Fprintf(&sb, "Loaded Modules:  %d\n", inv.DriversLoaded)
	fmt.Fprintf(&sb, "Problem Devices: %d\n\n", inv.ProblemDevices)

	for _, cat := range inv.Categories {
		if len(cat.Devices) == 0 {
			continue
		}
		fmt.Fprintf(&sb, "[%s] (%d devices, %d problems)\n", cat.Label, cat.Count, cat.ProblemCount)
		fmt.Fprintf(&sb, "%s\n", strings.Repeat("-", 60))
		for _, d := range cat.Devices {
			drv := d.Driver.Name
			if drv == "" {
				drv = "No driver"
			}
			fmt.Fprintf(&sb, "  * %s\n", d.Name)
			fmt.Fprintf(&sb, "    Status: %s | Bus/Slot: %s %s | Driver: %s (%s)\n",
				d.StatusLabel, d.Bus, d.Slot, drv, d.Driver.Version)
			if d.HardwareIDs.VendorID != "" || d.HardwareIDs.DeviceID != "" {
				fmt.Fprintf(&sb, "    IDs:    %s:%s (class=%s)\n",
					d.HardwareIDs.VendorID, d.HardwareIDs.DeviceID, d.HardwareIDs.ClassID)
			}
			if d.ProblemReason != "" {
				fmt.Fprintf(&sb, "    Issue:  %s\n", d.ProblemReason)
			}
			for _, a := range d.Attributes {
				fmt.Fprintf(&sb, "    %s: %s\n", a.Label, a.Value)
			}
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}
