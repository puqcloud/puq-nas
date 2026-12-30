// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SystemStorageStats summarizes 10 GiB md0 system mirror usage (A/B slots, config, vault) and 2 GiB md1 encrypted swap.
type SystemStorageStats struct {
	MD0TotalBytes  uint64 `json:"md0_total_bytes"`
	MD0UsedBytes   uint64 `json:"md0_used_bytes"`
	MD0FreeBytes   uint64 `json:"md0_free_bytes"`
	SlotABytes     uint64 `json:"slot_a_bytes"`
	SlotBBytes     uint64 `json:"slot_b_bytes"`
	ConfigBytes    uint64 `json:"config_bytes"`
	VaultBytes     uint64 `json:"vault_bytes"`
	MD0SyncStatus  string `json:"md0_sync_status,omitempty"`
	SwapTotalBytes uint64 `json:"swap_total_bytes"`
	SwapUsedBytes  uint64 `json:"swap_used_bytes"`
	SwapFreeBytes  uint64 `json:"swap_free_bytes"`
	SwapActive     bool   `json:"swap_active"`
	MD1SyncStatus  string `json:"md1_sync_status,omitempty"`
}

// NetRate describes per-interface live Rx/Tx throughput in bytes per second.
type NetRate struct {
	Name       string  `json:"name"`
	RxBytesSec float64 `json:"rx_bytes_sec"`
	TxBytesSec float64 `json:"tx_bytes_sec"`
	Virtual    bool    `json:"virtual,omitempty"`
}

// DiskIORate describes per-device live I/O throughput, IOPS, and utilization percentage.
type DiskIORate struct {
	Name          string  `json:"name"`
	ReadBytesSec  float64 `json:"read_bytes_sec"`
	WriteBytesSec float64 `json:"write_bytes_sec"`
	ReadIOPS      float64 `json:"read_iops"`
	WriteIOPS     float64 `json:"write_iops"`
	UtilPercent   float64 `json:"util_percent"`
	MapperName    string  `json:"mapper_name,omitempty"`
	VolumeID      string  `json:"volume_id,omitempty"`
}

// ProcessInfo describes a running Linux OS process for Resource Monitor Task Manager.
type ProcessInfo struct {
	PID        int     `json:"pid"`
	Name       string  `json:"name"`
	Command    string  `json:"command,omitempty"`
	User       string  `json:"user"`
	Status     string  `json:"status"`
	CPUTimeSec float64 `json:"cpu_time_sec"`
	RSSBytes   uint64  `json:"rss_bytes"`
	Protected  bool    `json:"protected"`
	Group      string  `json:"group,omitempty"`
	GroupLabel string  `json:"group_label,omitempty"`
}

// NFSOperationRate describes delta rate for one NFS server operation.
type NFSOperationRate struct {
	Name     string  `json:"name"`
	CallsSec float64 `json:"calls_sec"`
	Percent  float64 `json:"percent"`
}

// NFSExport describes one NFS export entry read from /etc/exports.
type NFSExport struct {
	Path    string `json:"path"`
	Clients string `json:"clients"`
	Enabled bool   `json:"enabled"`
}

// NFSMonitoring summarizes aggregate Linux NFS server load and configured exports.
type NFSMonitoring struct {
	Available     bool               `json:"available"`
	Enabled       bool               `json:"enabled"`
	Running       bool               `json:"running"`
	RPCCallsSec   float64            `json:"rpc_calls_sec"`
	ReadBytesSec  float64            `json:"read_bytes_sec"`
	WriteBytesSec float64            `json:"write_bytes_sec"`
	ReadOpsSec    float64            `json:"read_ops_sec"`
	WriteOpsSec   float64            `json:"write_ops_sec"`
	ThreadsTotal  int                `json:"threads_total"`
	ThreadsBusy   int                `json:"threads_busy"`
	Operations    []NFSOperationRate `json:"operations"`
	Exports       []NFSExport        `json:"exports"`
}

// TelemetrySnapshot contains real-time CPU, memory, swap, load, disk I/O, and network rates.
type TelemetrySnapshot struct {
	Timestamp      string              `json:"timestamp"`
	UptimeSeconds  float64             `json:"uptime_seconds"`
	LoadAvg        [3]float64          `json:"load_avg"`
	CPUPercent     float64             `json:"cpu_percent"`
	MemTotalMiB    uint64              `json:"mem_total_mib"`
	MemUsedMiB     uint64              `json:"mem_used_mib"`
	MemAvailMiB    uint64              `json:"mem_available_mib"`
	MemCachedMiB   uint64              `json:"mem_cached_mib"`
	MemBuffersMiB  uint64              `json:"mem_buffers_mib"`
	MemReservedMiB uint64              `json:"mem_reserved_mib"`
	MemFreeMiB     uint64              `json:"mem_free_mib"`
	MemPercent     float64             `json:"mem_percent"`
	SwapTotalMiB   uint64              `json:"swap_total_mib"`
	SwapUsedMiB    uint64              `json:"swap_used_mib"`
	SwapPercent    float64             `json:"swap_percent"`
	NetRxBytesSec  float64             `json:"net_rx_bytes_sec"`
	NetTxBytesSec  float64             `json:"net_tx_bytes_sec"`
	NetRates       []NetRate           `json:"net_rates"`
	DiskRates      []DiskIORate        `json:"disk_rates"`
	GPUs           []GPUTelemetry      `json:"gpus"`
	SystemStorage  *SystemStorageStats `json:"system_storage,omitempty"`
	NFS            *NFSMonitoring      `json:"nfs,omitempty"`
}

// RouteEntry represents one IPv4 kernel routing table row.
type RouteEntry struct {
	Interface   string `json:"interface"`
	Destination string `json:"destination"`
	Gateway     string `json:"gateway"`
	Netmask     string `json:"netmask"`
	Flags       string `json:"flags"`
	Metric      int    `json:"metric"`
}

// USBDeviceInfo describes one connected USB device from sysfs.
type USBDeviceInfo struct {
	BusPath      string `json:"bus_path"`
	VendorID     string `json:"vendor_id"`
	ProductID    string `json:"product_id"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Product      string `json:"product"`
}

// NICDetail extends NetInterface with sysfs MTU, duplex, IPv6, subnet mask, and link speed.
type NICDetail struct {
	Name       string   `json:"name"`
	MAC        string   `json:"mac"`
	State      string   `json:"state"`
	IPv4       []string `json:"ipv4"`
	IPv6       []string `json:"ipv6,omitempty"`
	SubnetMask string   `json:"subnet_mask,omitempty"`
	Duplex     string   `json:"duplex,omitempty"`
	Method     string   `json:"method,omitempty"`
	MTU        int      `json:"mtu"`
	SpeedMbps  int      `json:"speed_mbps"`
}

// MDArrayInfo summarizes one Linux software RAID array from /proc/mdstat.
type MDArrayInfo struct {
	Name       string   `json:"name"`
	UUID       string   `json:"uuid,omitempty"`
	State      string   `json:"state"`
	RAIDLevel  string   `json:"raid_level"`
	Blocks     uint64   `json:"blocks"`
	SyncStatus  string   `json:"sync_status"`
	SyncAction  string   `json:"sync_action,omitempty"`
	SyncDelayed bool     `json:"sync_delayed,omitempty"`
	Members     []string `json:"members"`
}

// ServicePortInfo documents one PUQ-NAS network service and listening port.
type ServicePortInfo struct {
	Name           string `json:"name"`
	Category       string `json:"category,omitempty"`
	Protocol       string `json:"protocol"`
	Port           int    `json:"port"`
	Enabled        bool   `json:"enabled"`
	FirewallStatus string `json:"firewall_status,omitempty"`
}

// SystemInfo aggregates static and configuration metadata for Info Center and Network views.
type SystemInfo struct {
	CPUModel       string            `json:"cpu_model"`
	CPUClockMHz    float64           `json:"cpu_clock_mhz,omitempty"`
	CPUCores       int               `json:"cpu_cores"`
	KernelRelease  string            `json:"kernel_release"`
	Arch           string            `json:"arch"`
	UptimeSeconds  float64           `json:"uptime_seconds"`
	TotalRAMBytes  uint64            `json:"total_ram_bytes"`
	TotalRAMMiB    uint64            `json:"total_ram_mib"`
	BootVersion    string            `json:"boot_version"`
	SerialNumber   string            `json:"serial_number,omitempty"`
	HardwareVendor string            `json:"hardware_vendor,omitempty"`
	HardwareModel  string            `json:"hardware_model,omitempty"`
	BoardVendor    string            `json:"board_vendor,omitempty"`
	BoardName      string            `json:"board_name,omitempty"`
	BIOSVersion    string            `json:"bios_version,omitempty"`
	ThermalStatus  string            `json:"thermal_status"`
	CPUTempC       float64           `json:"cpu_temp_c,omitempty"`
	FanSpeedMode   string            `json:"fan_speed_mode"`
	USBDevices     []USBDeviceInfo   `json:"usb_devices,omitempty"`
	DefaultGateway string            `json:"default_gateway,omitempty"`
	DNSServers     []string          `json:"dns_servers,omitempty"`
	Workgroup      string            `json:"workgroup,omitempty"`
	NTPServer      string            `json:"ntp_server,omitempty"`
	Timezone       string            `json:"timezone,omitempty"`
	SystemTime     string            `json:"system_time,omitempty"`
	Interfaces     []NICDetail       `json:"interfaces"`
	Routes         []RouteEntry      `json:"routes"`
	Disks          []DiskInfo        `json:"disks"`
	Arrays         []MDArrayInfo     `json:"arrays"`
	Services       []ServicePortInfo `json:"services"`
}

type netCounters struct {
	rxBytes uint64
	txBytes uint64
}

type diskCounters struct {
	readsDone    uint64
	readSectors  uint64
	writesDone   uint64
	writeSectors uint64
	ioTicksMs    uint64
}

// TelemetrySampler maintains previous CPU, NIC, and block device counters to report live rates.
type TelemetrySampler struct {
	mu sync.Mutex

	hasPrevCPU   bool
	prevTotal    uint64
	prevIdle     uint64
	hasPrevNet   bool
	prevNetTime  time.Time
	prevNet      map[string]netCounters
	hasPrevDisk  bool
	prevDiskTime time.Time
	prevDisk     map[string]diskCounters
	gpuCollector *GPUCollector
	hasPrevNFS   bool
	prevNFSTime  time.Time
	prevNFS      nfsdCounters
}

// NewTelemetrySampler creates a new live telemetry delta sampler.
func NewTelemetrySampler() *TelemetrySampler {
	return &TelemetrySampler{
		prevNet:      make(map[string]netCounters),
		prevDisk:     make(map[string]diskCounters),
		gpuCollector: NewGPUCollector(),
	}
}

// Sample reads procfs counters and computes CPU%, memory composition, disk I/O, and network byte rates.
func (s *TelemetrySampler) Sample() TelemetrySnapshot {
	now := time.Now().UTC()
	snap := TelemetrySnapshot{
		Timestamp:     now.Format(time.RFC3339),
		UptimeSeconds: readUptimeSeconds("/proc/uptime"),
		LoadAvg:       readLoadAvg("/proc/loadavg"),
		NetRates:      []NetRate{},
		DiskRates:     []DiskIORate{},
		GPUs:          []GPUTelemetry{},
	}

	memData, _ := os.ReadFile("/proc/meminfo")
	mb := parseMemInfoBreakdown(string(memData))
	snap.MemTotalMiB = mb.memTotKB / 1024
	snap.MemAvailMiB = mb.memAvailKB / 1024
	snap.MemFreeMiB = mb.memFreeKB / 1024
	snap.MemBuffersMiB = mb.buffersKB / 1024
	snap.MemCachedMiB = mb.cachedKB / 1024
	if mb.memTotKB >= mb.memAvailKB {
		snap.MemUsedMiB = (mb.memTotKB - mb.memAvailKB) / 1024
	}
	reclaimedSum := snap.MemUsedMiB + snap.MemCachedMiB + snap.MemBuffersMiB + snap.MemFreeMiB
	if snap.MemTotalMiB > reclaimedSum {
		snap.MemReservedMiB = snap.MemTotalMiB - reclaimedSum
	}
	if mb.memTotKB > 0 {
		snap.MemPercent = roundOneDecimal(float64(mb.memTotKB-mb.memAvailKB) * 100.0 / float64(mb.memTotKB))
	}
	snap.SwapTotalMiB = mb.swapTotKB / 1024
	if mb.swapTotKB >= mb.swapFreeKB {
		snap.SwapUsedMiB = (mb.swapTotKB - mb.swapFreeKB) / 1024
	}
	if mb.swapTotKB > 0 {
		snap.SwapPercent = roundOneDecimal(float64(mb.swapTotKB-mb.swapFreeKB) * 100.0 / float64(mb.swapTotKB))
	}

	totTicks, idleTicks, cpuOK := readCPUTicks("/proc/stat")
	curNet := readNetCounters("/proc/net/dev")
	curDisk := readDiskCounters("/proc/diskstats")

	s.mu.Lock()
	defer s.mu.Unlock()

	if cpuOK {
		if s.hasPrevCPU && totTicks > s.prevTotal {
			snap.CPUPercent = computeCPUPercent(s.prevTotal, s.prevIdle, totTicks, idleTicks)
		}
		s.prevTotal = totTicks
		s.prevIdle = idleTicks
		s.hasPrevCPU = true
	}

	if s.hasPrevNet {
		elapsed := now.Sub(s.prevNetTime).Seconds()
		if elapsed > 0.05 {
			var totalRxRate, totalTxRate float64
			for name, cur := range curNet {
				prev, ok := s.prevNet[name]
				if !ok {
					continue
				}
				var rxRate, txRate float64
				if cur.rxBytes >= prev.rxBytes {
					rxRate = float64(cur.rxBytes-prev.rxBytes) / elapsed
				}
				if cur.txBytes >= prev.txBytes {
					txRate = float64(cur.txBytes-prev.txBytes) / elapsed
				}
				isVirt := isVirtualTelemetryNetIface(name)
				if !isVirt {
					totalRxRate += rxRate
					totalTxRate += txRate
				}
				snap.NetRates = append(snap.NetRates, NetRate{
					Name:       name,
					RxBytesSec: roundOneDecimal(rxRate),
					TxBytesSec: roundOneDecimal(txRate),
					Virtual:    isVirt,
				})
			}
			snap.NetRxBytesSec = roundOneDecimal(totalRxRate)
			snap.NetTxBytesSec = roundOneDecimal(totalTxRate)
		}
	}
	s.prevNet = curNet
	s.prevNetTime = now
	s.hasPrevNet = true

	if s.hasPrevDisk {
		elapsed := now.Sub(s.prevDiskTime).Seconds()
		if elapsed > 0.05 {
			snap.DiskRates = computeDiskRates(s.prevDisk, curDisk, elapsed)
			dmMap := resolveDMVolumeMap("/dev/mapper")
			for i := range snap.DiskRates {
				if info, ok := dmMap[snap.DiskRates[i].Name]; ok {
					snap.DiskRates[i].MapperName = info.mapperName
					snap.DiskRates[i].VolumeID = info.volumeID
				}
			}
		}
	}
	s.prevDisk = curDisk
	s.prevDiskTime = now
	s.hasPrevDisk = true

	if _, err := os.Stat("/mnt/md0"); err == nil {
		ss := CollectSystemStorageStats("/mnt/md0")
		snap.SystemStorage = &ss
	}

	if s.gpuCollector != nil {
		if gpus := s.gpuCollector.Collect(GPUProbeOptions{}); len(gpus) > 0 {
			snap.GPUs = gpus
		}
	}

	exports := readNFSExports("/etc/exports")
	nfsRaw, nfsErr := os.ReadFile("/proc/net/rpc/nfsd")
	if nfsErr != nil {
		snap.NFS = &NFSMonitoring{Available: false, Enabled: false, Running: false, Operations: []NFSOperationRate{}, Exports: exports}
		s.prevNFS = nfsdCounters{}
		s.hasPrevNFS = false
		s.prevNFSTime = now
	} else {
		curNFS := parseNFSdStatsText(string(nfsRaw))
		var prev nfsdCounters
		elapsed := 0.0
		hasDelta := false
		if s.hasPrevNFS {
			prev = s.prevNFS
			elapsed = now.Sub(s.prevNFSTime).Seconds()
			hasDelta = elapsed > 0.05
		}
		mon := computeNFSMonitoring(prev, curNFS, elapsed, hasDelta, exports)
		snap.NFS = &mon
		s.prevNFS = curNFS
		s.prevNFSTime = now
		s.hasPrevNFS = true
	}

	return snap
}

type md0FootprintEntry struct {
	slotABytes  uint64
	slotBBytes  uint64
	configBytes uint64
	vaultBytes  uint64
	updatedAt   time.Time
	inFlight    bool
	waitCh      chan struct{}
}

var (
	md0FootprintMu    sync.Mutex
	md0FootprintCache = make(map[string]*md0FootprintEntry)
)

// InvalidateMD0FootprintCache clears cached md0 slot/config/vault byte totals.
func InvalidateMD0FootprintCache() {
	md0FootprintMu.Lock()
	md0FootprintCache = make(map[string]*md0FootprintEntry)
	md0FootprintMu.Unlock()
}

func getMD0FootprintCached(md0Dir string) (slotA, slotB, config, vault uint64) {
	ttl := 60 * time.Second
	if isAnyMDSyncActive("/proc/mdstat") {
		ttl = 180 * time.Second
	}

	md0FootprintMu.Lock()
	entry := md0FootprintCache[md0Dir]
	if entry == nil {
		entry = &md0FootprintEntry{}
		md0FootprintCache[md0Dir] = entry
	}
	fresh := !entry.updatedAt.IsZero() && time.Since(entry.updatedAt) < ttl
	if fresh {
		slotA, slotB, config, vault = entry.slotABytes, entry.slotBBytes, entry.configBytes, entry.vaultBytes
		md0FootprintMu.Unlock()
		return slotA, slotB, config, vault
	}

	var waitCh chan struct{}
	if !entry.inFlight {
		entry.inFlight = true
		waitCh = make(chan struct{})
		entry.waitCh = waitCh
		go func(dir string, ent *md0FootprintEntry, ch chan struct{}) {
			a := boundedDirSize(filepath.Join(dir, "slot-a"), 4, 2000)
			b := boundedDirSize(filepath.Join(dir, "slot-b"), 4, 2000)
			c := boundedDirSize(filepath.Join(dir, "config"), 4, 2000)
			var v uint64
			if info, err := os.Stat(filepath.Join(dir, "vault.luks")); err == nil && !info.IsDir() {
				v = uint64(info.Size())
			}
			md0FootprintMu.Lock()
			ent.slotABytes = a
			ent.slotBBytes = b
			ent.configBytes = c
			ent.vaultBytes = v
			ent.updatedAt = time.Now()
			ent.inFlight = false
			close(ch)
			md0FootprintMu.Unlock()
		}(md0Dir, entry, waitCh)
	} else {
		waitCh = entry.waitCh
	}
	hasPrev := !entry.updatedAt.IsZero()
	slotA, slotB, config, vault = entry.slotABytes, entry.slotBBytes, entry.configBytes, entry.vaultBytes
	md0FootprintMu.Unlock()

	if hasPrev {
		return slotA, slotB, config, vault
	}
	// On very first cold call, wait briefly so small/fast dirs return exact numbers immediately.
	select {
	case <-waitCh:
	case <-time.After(120 * time.Millisecond):
	}
	md0FootprintMu.Lock()
	slotA, slotB, config, vault = entry.slotABytes, entry.slotBBytes, entry.configBytes, entry.vaultBytes
	md0FootprintMu.Unlock()
	return slotA, slotB, config, vault
}

// CollectSystemStorageStats inspects 10 GiB md0 capacity, A/B slot footprints, config/vault usage, and 2 GiB swap usage.
func CollectSystemStorageStats(md0Dir string) SystemStorageStats {
	var stats SystemStorageStats
	if md0Dir != "" {
		var st syscall.Statfs_t
		if err := syscall.Statfs(md0Dir, &st); err == nil && st.Bsize > 0 {
			bsize := uint64(st.Bsize)
			stats.MD0TotalBytes = st.Blocks * bsize
			stats.MD0FreeBytes = st.Bavail * bsize
			if st.Blocks >= st.Bfree {
				stats.MD0UsedBytes = (st.Blocks - st.Bfree) * bsize
			}
		}
		stats.SlotABytes, stats.SlotBBytes, stats.ConfigBytes, stats.VaultBytes = getMD0FootprintCached(md0Dir)
	}

	_, _, swapTotKiB, swapFreeKiB := readMemStats("/proc/meminfo")
	stats.SwapTotalBytes = swapTotKiB * 1024
	stats.SwapFreeBytes = swapFreeKiB * 1024
	if stats.SwapTotalBytes >= stats.SwapFreeBytes {
		stats.SwapUsedBytes = stats.SwapTotalBytes - stats.SwapFreeBytes
	}
	stats.SwapActive = stats.SwapTotalBytes > 0

	for _, arr := range parseProcMDStat("/proc/mdstat") {
		if arr.Name == "md0" {
			stats.MD0SyncStatus = arr.SyncStatus
		} else if arr.Name == "md1" {
			stats.MD1SyncStatus = arr.SyncStatus
		}
	}
	return stats
}

func boundedDirSize(root string, maxDepth, maxEntries int) uint64 {
	var total uint64
	seen := 0
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > maxDepth || seen >= maxEntries {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if seen >= maxEntries {
				return
			}
			seen++
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				walk(full, depth+1)
				continue
			}
			if info, err := entry.Info(); err == nil {
				total += uint64(info.Size())
			}
		}
	}
	walk(root, 0)
	return total
}

type systemInfoCacheState struct {
	mu       sync.Mutex
	cached   *SystemInfo
	cachedAt time.Time
	inFlight bool
	waitCh   chan struct{}
}

var sysInfoCache systemInfoCacheState

// CollectSystemInfoCached returns a cached SystemInfo snapshot (with live uptime and MD arrays)
// using singleflight deduplication so concurrent API callers never stampede disk/network scans.
func CollectSystemInfoCached(maxAge time.Duration) SystemInfo {
	if maxAge <= 0 {
		maxAge = 2 * time.Second
	}
	sysInfoCache.mu.Lock()
	if sysInfoCache.cached != nil && time.Since(sysInfoCache.cachedAt) <= maxAge {
		cp := *sysInfoCache.cached
		sysInfoCache.mu.Unlock()
		cp.UptimeSeconds = readUptimeSeconds("/proc/uptime")
		cp.Arrays = readLiveMDArrays()
		return cp
	}
	var waitCh chan struct{}
	if !sysInfoCache.inFlight {
		sysInfoCache.inFlight = true
		waitCh = make(chan struct{})
		sysInfoCache.waitCh = waitCh
		go func(ch chan struct{}) {
			fresh := CollectSystemInfo()
			sysInfoCache.mu.Lock()
			sysInfoCache.cached = &fresh
			sysInfoCache.cachedAt = time.Now()
			sysInfoCache.inFlight = false
			close(ch)
			sysInfoCache.mu.Unlock()
		}(waitCh)
	} else {
		waitCh = sysInfoCache.waitCh
	}
	hasPrev := sysInfoCache.cached != nil
	var prev SystemInfo
	if hasPrev {
		prev = *sysInfoCache.cached
	}
	sysInfoCache.mu.Unlock()

	if hasPrev {
		select {
		case <-waitCh:
			sysInfoCache.mu.Lock()
			cp := *sysInfoCache.cached
			sysInfoCache.mu.Unlock()
			cp.UptimeSeconds = readUptimeSeconds("/proc/uptime")
			cp.Arrays = readLiveMDArrays()
			return cp
		case <-time.After(800 * time.Millisecond):
			prev.UptimeSeconds = readUptimeSeconds("/proc/uptime")
			prev.Arrays = readLiveMDArrays()
			return prev
		}
	}
	<-waitCh
	sysInfoCache.mu.Lock()
	cp := *sysInfoCache.cached
	sysInfoCache.mu.Unlock()
	cp.UptimeSeconds = readUptimeSeconds("/proc/uptime")
	cp.Arrays = readLiveMDArrays()
	return cp
}

// ReadLiveMDArrays parses /proc/mdstat and enriches each array with its sysfs UUID.
func ReadLiveMDArrays() []MDArrayInfo {
	return readLiveMDArrays()
}

func readLiveMDArrays() []MDArrayInfo {
	arrays := parseProcMDStat("/proc/mdstat")
	for i := range arrays {
		arrays[i].UUID = readTrimmedFile(filepath.Join("/sys/block", arrays[i].Name, "md", "uuid"))
	}
	return arrays
}

// CollectSystemInfo inspects hardware, kernel, NIC details, routing table, disks, and MD arrays.
func CollectSystemInfo() SystemInfo {
	pre := CollectPreflight()
	cpuModel, cpuCores := readCPUInfo("/proc/cpuinfo")
	kernelRel := readTrimmedFile("/proc/sys/kernel/osrelease")
	if kernelRel == "" {
		kernelRel = runtime.GOOS
	}

	nics := make([]NICDetail, 0, len(pre.Interfaces))
	for _, nic := range pre.Interfaces {
		mtu := 1500
		if v, err := readUint64File(filepath.Join("/sys/class/net", nic.Name, "mtu")); err == nil && v > 0 {
			mtu = int(v)
		}
		speed := 0
		if raw := readTrimmedFile(filepath.Join("/sys/class/net", nic.Name, "speed")); raw != "" {
			if sp, err := strconv.Atoi(raw); err == nil && sp > 0 {
				speed = sp
			}
		}
		ipv6, subnetMask := readNICIPv6AndMask(nic.Name)
		duplex := readTrimmedFile(filepath.Join("/sys/class/net", nic.Name, "duplex"))
		nics = append(nics, NICDetail{
			Name:       nic.Name,
			MAC:        nic.MAC,
			State:      nic.State,
			IPv4:       nic.IPv4,
			IPv6:       ipv6,
			SubnetMask: subnetMask,
			Duplex:     duplex,
			MTU:        mtu,
			SpeedMbps:  speed,
		})
	}

	arrays := parseProcMDStat("/proc/mdstat")
	for i := range arrays {
		arrays[i].UUID = readTrimmedFile(filepath.Join("/sys/block", arrays[i].Name, "md", "uuid"))
	}

	hwVendor, hwModel, boardVendor, boardName, biosVer := readDMIInfo("/sys/class/dmi/id")
	serial := readDMISerial("/sys/class/dmi/id")
	routes := parseProcNetRoute("/proc/net/route")
	thermalStatus, cpuTempC := readThermalStatus("/sys/class/thermal")

	return SystemInfo{
		CPUModel:       cpuModel,
		CPUClockMHz:    parseCPUClockMHz("/proc/cpuinfo"),
		CPUCores:       cpuCores,
		KernelRelease:  kernelRel,
		Arch:           pre.Arch,
		UptimeSeconds:  readUptimeSeconds("/proc/uptime"),
		TotalRAMBytes:  pre.TotalRAMBytes,
		TotalRAMMiB:    pre.TotalRAMMiB,
		BootVersion:    pre.BootVersion,
		SerialNumber:   serial,
		HardwareVendor: hwVendor,
		HardwareModel:  hwModel,
		BoardVendor:    boardVendor,
		BoardName:      boardName,
		BIOSVersion:    biosVer,
		ThermalStatus:  thermalStatus,
		CPUTempC:       cpuTempC,
		FanSpeedMode:   "Auto",
		USBDevices:     readUSBDevices("/sys/bus/usb/devices"),
		DefaultGateway: readDefaultGateway(routes),
		DNSServers:     parseDNSServers("/etc/resolv.conf"),
		Interfaces:     nics,
		Routes:         routes,
		Disks:          pre.Disks,
		Arrays:         arrays,
		Services: []ServicePortInfo{
			{Name: "PUQ-NAS Web UI", Category: "Built-in Service", Protocol: "HTTPS", Port: 3035, Enabled: true, FirewallStatus: "Allowed"},
			{Name: "SSH Terminal", Category: "Built-in Service", Protocol: "TCP", Port: 22, Enabled: false, FirewallStatus: "Allowed"},
			{Name: "NFS File Service", Category: "Built-in Service", Protocol: "TCP/UDP", Port: 2049, Enabled: false, FirewallStatus: "Allowed"},
			{Name: "SMB File Service", Category: "Built-in Service", Protocol: "TCP", Port: 445, Enabled: false, FirewallStatus: "Allowed"},
		},
	}
}

func parseCPUClockMHz(path string) float64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "cpu MHz") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				if v, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64); err == nil && v > 0 {
					return roundOneDecimal(v)
				}
			}
		}
	}
	return 0
}

func formatThermalStatus(tempC float64) string {
	if tempC >= 90 {
		return "Critical"
	}
	if tempC >= 75 {
		return "Warning"
	}
	return "Normal"
}

func readThermalStatus(baseDir string) (string, float64) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return "Normal", 0
	}
	var maxC float64
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "thermal_zone") {
			continue
		}
		raw := readTrimmedFile(filepath.Join(baseDir, entry.Name(), "temp"))
		if raw == "" {
			continue
		}
		milli, err := strconv.ParseFloat(raw, 64)
		if err != nil || milli <= 0 || milli > 200000 {
			continue
		}
		c := roundOneDecimal(milli / 1000.0)
		if c > maxC {
			maxC = c
		}
	}
	return formatThermalStatus(maxC), maxC
}

func readUSBDevices(baseDir string) []USBDeviceInfo {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil
	}
	var out []USBDeviceInfo
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "usb") || strings.Contains(name, ":") {
			continue
		}
		devDir := filepath.Join(baseDir, name)
		vid := readTrimmedFile(filepath.Join(devDir, "idVendor"))
		pid := readTrimmedFile(filepath.Join(devDir, "idProduct"))
		if vid == "" || pid == "" {
			continue
		}
		mfg := readTrimmedFile(filepath.Join(devDir, "manufacturer"))
		prod := readTrimmedFile(filepath.Join(devDir, "product"))
		if prod == "" {
			prod = fmt.Sprintf("USB Device %s:%s", vid, pid)
		}
		out = append(out, USBDeviceInfo{
			BusPath:      name,
			VendorID:     vid,
			ProductID:    pid,
			Manufacturer: mfg,
			Product:      prod,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BusPath < out[j].BusPath })
	return out
}

func parseDNSServers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var servers []string
	seen := make(map[string]bool)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			ip := fields[1]
			if !seen[ip] {
				seen[ip] = true
				servers = append(servers, ip)
			}
		}
	}
	return servers
}

func readDefaultGateway(routes []RouteEntry) string {
	for _, r := range routes {
		if r.Destination == "0.0.0.0" && r.Gateway != "" && r.Gateway != "0.0.0.0" {
			return r.Gateway
		}
	}
	return ""
}

func readNICIPv6AndMask(name string) ([]string, string) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, ""
	}
	var ipv6 []string
	var maskStr string
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip4 := ipNet.IP.To4(); ip4 != nil {
			if maskStr == "" && len(ipNet.Mask) == 4 {
				maskStr = net.IP(ipNet.Mask).String()
			}
		} else if ipNet.IP.To16() != nil && !ipNet.IP.IsLinkLocalUnicast() {
			ipv6 = append(ipv6, ipNet.String())
		}
	}
	return ipv6, maskStr
}

func readDMISerial(baseDir string) string {
	for _, file := range []string{"product_serial", "board_serial"} {
		v := readTrimmedFile(filepath.Join(baseDir, file))
		low := strings.ToLower(v)
		if v == "" || strings.Contains(low, "to be filled") || low == "default string" || low == "none" || low == "not specified" {
			continue
		}
		return v
	}
	return ""
}

func computeCPUPercent(prevTot, prevIdle, curTot, curIdle uint64) float64 {
	if curTot <= prevTot {
		return 0
	}
	totDelta := curTot - prevTot
	var idleDelta uint64
	if curIdle >= prevIdle {
		idleDelta = curIdle - prevIdle
	}
	if idleDelta >= totDelta {
		return 0
	}
	pct := float64(totDelta-idleDelta) * 100.0 / float64(totDelta)
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return roundOneDecimal(pct)
}

func readCPUTicks(path string) (total, idle uint64, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return 0, 0, false
		}
		var vals []uint64
		for _, fld := range fields[1:] {
			v, err := strconv.ParseUint(fld, 10, 64)
			if err != nil {
				return 0, 0, false
			}
			vals = append(vals, v)
			total += v
		}
		idle = vals[3]
		if len(vals) > 4 {
			idle += vals[4] // include iowait
		}
		return total, idle, true
	}
	return 0, 0, false
}

type memInfoBreakdown struct {
	memTotKB   uint64
	memAvailKB uint64
	memFreeKB  uint64
	buffersKB  uint64
	cachedKB   uint64
	swapTotKB  uint64
	swapFreeKB uint64
}

func readMemStats(path string) (memTotKB, memAvailKB, swapTotKB, swapFreeKB uint64) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, 0, 0
	}
	return parseMemInfoText(string(data))
}

func parseMemInfoBreakdown(text string) memInfoBreakdown {
	var out memInfoBreakdown
	hasAvail := false
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			out.memTotKB = val
		case "MemAvailable:":
			out.memAvailKB = val
			hasAvail = true
		case "MemFree:":
			out.memFreeKB = val
		case "Buffers:":
			out.buffersKB = val
		case "Cached:":
			out.cachedKB = val
		case "SwapTotal:":
			out.swapTotKB = val
		case "SwapFree:":
			out.swapFreeKB = val
		}
	}
	if !hasAvail {
		out.memAvailKB = out.memFreeKB + out.buffersKB + out.cachedKB
	}
	return out
}

func parseMemInfoText(text string) (memTotKB, memAvailKB, swapTotKB, swapFreeKB uint64) {
	b := parseMemInfoBreakdown(text)
	return b.memTotKB, b.memAvailKB, b.swapTotKB, b.swapFreeKB
}

func readUptimeSeconds(path string) float64 {
	raw := readTrimmedFile(path)
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return v
}

func readLoadAvg(path string) [3]float64 {
	var out [3]float64
	raw := readTrimmedFile(path)
	fields := strings.Fields(raw)
	for i := 0; i < 3 && i < len(fields); i++ {
		if v, err := strconv.ParseFloat(fields[i], 64); err == nil {
			out[i] = v
		}
	}
	return out
}

func readNetCounters(path string) map[string]netCounters {
	out := make(map[string]netCounters)
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "|") || !strings.Contains(line, ":") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		ifname := strings.TrimSpace(parts[0])
		if ifname == "" || ifname == "lo" || isInternalContainerNetdev(ifname) {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 10 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 == nil && err2 == nil {
			out[ifname] = netCounters{rxBytes: rx, txBytes: tx}
		}
	}
	return out
}

func readCPUInfo(path string) (model string, cores int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "unknown", runtime.NumCPU()
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "processor") && strings.Contains(line, ":") {
			cores++
		} else if model == "" && strings.HasPrefix(line, "model name") && strings.Contains(line, ":") {
			parts := strings.SplitN(line, ":", 2)
			model = strings.TrimSpace(parts[1])
		}
	}
	if model == "" {
		model = "x86_64 CPU"
	}
	if cores == 0 {
		cores = runtime.NumCPU()
	}
	return model, cores
}

// ReadIPv4Routes reads the live Linux kernel IPv4 routing table from /proc/net/route.
func ReadIPv4Routes() []RouteEntry {
	return parseProcNetRoute("/proc/net/route")
}

func parseProcNetRoute(path string) []RouteEntry {
	data, err := os.ReadFile(path)
	if err != nil {
		return []RouteEntry{}
	}
	return parseRouteText(string(data))
}

func parseRouteText(text string) []RouteEntry {
	routes := []RouteEntry{}
	for idx, line := range strings.Split(text, "\n") {
		if idx == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		metric, _ := strconv.Atoi(fields[6])
		routes = append(routes, RouteEntry{
			Interface:   fields[0],
			Destination: decodeHexIPv4(fields[1]),
			Gateway:     decodeHexIPv4(fields[2]),
			Flags:       fields[3],
			Metric:      metric,
			Netmask:     decodeHexIPv4(fields[7]),
		})
	}
	return routes
}

func decodeHexIPv4(hexStr string) string {
	b, err := hex.DecodeString(strings.TrimSpace(hexStr))
	if err != nil || len(b) != 4 {
		return hexStr
	}
	// On x86_64 little-endian Linux, /proc/net/route prints 32-bit host-order IPv4 hex.
	return fmt.Sprintf("%d.%d.%d.%d", b[3], b[2], b[1], b[0])
}

func parseProcMDStat(path string) []MDArrayInfo {
	data, err := os.ReadFile(path)
	if err != nil {
		return []MDArrayInfo{}
	}
	return parseMDStatText(string(data))
}

func parseMDStatText(text string) []MDArrayInfo {
	arrays := []MDArrayInfo{}
	var current *MDArrayInfo

	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "Personalities") || strings.HasPrefix(line, "unused devices") {
			if current != nil {
				arrays = append(arrays, *current)
				current = nil
			}
			continue
		}
		if strings.HasPrefix(line, "md") && strings.Contains(line, ":") {
			if current != nil {
				arrays = append(arrays, *current)
			}
			parts := strings.SplitN(line, ":", 2)
			name := strings.TrimSpace(parts[0])
			fields := strings.Fields(parts[1])
			arr := MDArrayInfo{Name: name, Members: []string{}}
			if len(fields) >= 1 {
				arr.State = fields[0]
			}
			idx := 1
			for idx < len(fields) && strings.HasPrefix(fields[idx], "(") && strings.HasSuffix(fields[idx], ")") {
				arr.State += " " + fields[idx]
				idx++
			}
			if idx < len(fields) {
				arr.RAIDLevel = fields[idx]
				idx++
			}
			if idx < len(fields) {
				arr.Members = append(arr.Members, fields[idx:]...)
			}
			current = &arr
			continue
		}
		if current != nil && strings.Contains(line, "blocks") {
			fields := strings.Fields(line)
			if len(fields) > 0 {
				if blks, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					current.Blocks = blks
				}
			}
			if idx := strings.Index(line, "["); idx >= 0 {
				current.SyncStatus = strings.TrimSpace(line[idx:])
			}
		}
		if current != nil {
			for _, action := range []string{"recovery", "resync", "reshape", "check", "repair"} {
				if strings.Contains(line, action+" =") || strings.Contains(line, action+"=") {
					current.SyncAction = action
					if strings.Contains(line, "DELAYED") || strings.Contains(line, "PENDING") {
						current.SyncDelayed = true
					}
					break
				}
			}
		}
	}
	if current != nil {
		arrays = append(arrays, *current)
	}
	return arrays
}

func roundOneDecimal(v float64) float64 {
	return float64(int(v*10+0.5)) / 10.0
}

func isMonitoredBlockDevice(name string) bool {
	if strings.HasPrefix(name, "dm-") {
		return len(name) > 3 && isAllDigits(name[3:])
	}
	if strings.HasPrefix(name, "md") {
		return len(name) > 2 && isAllDigits(name[2:])
	}
	if strings.HasPrefix(name, "nvme") {
		idx := strings.LastIndexByte(name, 'n')
		if idx <= 4 || !isAllDigits(name[4:idx]) {
			return false
		}
		rest := name[idx+1:]
		return rest != "" && isAllDigits(rest)
	}
	if strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "vd") || strings.HasPrefix(name, "hd") {
		rest := name[2:]
		if rest == "" {
			return false
		}
		for i := 0; i < len(rest); i++ {
			if rest[i] < 'a' || rest[i] > 'z' {
				return false
			}
		}
		return true
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func readDiskCounters(path string) map[string]diskCounters {
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]diskCounters{}
	}
	return parseDiskStatsText(string(data))
}

func parseDiskStatsText(text string) map[string]diskCounters {
	res := make(map[string]diskCounters)
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 13 {
			continue
		}
		name := fields[2]
		if !isMonitoredBlockDevice(name) {
			continue
		}
		readsDone, _ := strconv.ParseUint(fields[3], 10, 64)
		readSectors, _ := strconv.ParseUint(fields[5], 10, 64)
		writesDone, _ := strconv.ParseUint(fields[7], 10, 64)
		writeSectors, _ := strconv.ParseUint(fields[9], 10, 64)
		ioTicksMs, _ := strconv.ParseUint(fields[12], 10, 64)
		res[name] = diskCounters{
			readsDone:    readsDone,
			readSectors:  readSectors,
			writesDone:   writesDone,
			writeSectors: writeSectors,
			ioTicksMs:    ioTicksMs,
		}
	}
	return res
}

func computeDiskRates(prev, cur map[string]diskCounters, elapsed float64) []DiskIORate {
	out := make([]DiskIORate, 0, len(cur))
	for name, c := range cur {
		p, ok := prev[name]
		if !ok {
			continue
		}
		var rBytes, wBytes, rIOPS, wIOPS, util float64
		if c.readSectors >= p.readSectors {
			rBytes = float64(c.readSectors-p.readSectors) * 512.0 / elapsed
		}
		if c.writeSectors >= p.writeSectors {
			wBytes = float64(c.writeSectors-p.writeSectors) * 512.0 / elapsed
		}
		if c.readsDone >= p.readsDone {
			rIOPS = float64(c.readsDone-p.readsDone) / elapsed
		}
		if c.writesDone >= p.writesDone {
			wIOPS = float64(c.writesDone-p.writesDone) / elapsed
		}
		if c.ioTicksMs >= p.ioTicksMs {
			util = (float64(c.ioTicksMs-p.ioTicksMs) / (elapsed * 1000.0)) * 100.0
			if util > 100 {
				util = 100
			}
		}
		out = append(out, DiskIORate{
			Name:          name,
			ReadBytesSec:  roundOneDecimal(rBytes),
			WriteBytesSec: roundOneDecimal(wBytes),
			ReadIOPS:      roundOneDecimal(rIOPS),
			WriteIOPS:     roundOneDecimal(wIOPS),
			UtilPercent:   roundOneDecimal(util),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type dmVolumeInfo struct {
	mapperName string
	volumeID   string
}

func resolveDMVolumeMap(mapperDir string) map[string]dmVolumeInfo {
	out := make(map[string]dmVolumeInfo)
	entries, err := os.ReadDir(mapperDir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "puqvol_") {
			continue
		}
		volID := strings.TrimPrefix(name, "puqvol_")
		if volID == "" {
			continue
		}
		fullPath := filepath.Join(mapperDir, name)
		dmName := ""
		if resolved, err := filepath.EvalSymlinks(fullPath); err == nil {
			base := filepath.Base(resolved)
			if strings.HasPrefix(base, "dm-") {
				dmName = base
			}
		}
		if dmName == "" {
			if fi, err := os.Stat(fullPath); err == nil {
				if st, ok := fi.Sys().(*syscall.Stat_t); ok {
					rdev := uint64(st.Rdev)
					major := ((rdev >> 8) & 0xfff) | ((rdev >> 32) & ^uint64(0xfff))
					minor := (rdev & 0xff) | ((rdev >> 12) & ^uint64(0xff))
					if sysTarget, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", major, minor)); err == nil {
						base := filepath.Base(sysTarget)
						if strings.HasPrefix(base, "dm-") {
							dmName = base
						}
					}
				}
			}
		}
		if !strings.HasPrefix(dmName, "dm-") {
			continue
		}
		out[dmName] = dmVolumeInfo{
			mapperName: name,
			volumeID:   volID,
		}
	}
	return out
}

func isProtectedProcess(pid int, name string, rssBytes uint64) bool {
	if pid <= 1 || pid == os.Getpid() || rssBytes == 0 {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "puqnas") || strings.HasPrefix(lower, "systemd") {
		return true
	}
	switch lower {
	case "init", "kthreadd", "sshd", "dockerd", "containerd", "udevd":
		return true
	}
	return false
}

// CollectProcesses lists active Linux processes from /proc sorted by resident memory usage.
func CollectProcesses() []ProcessInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []ProcessInfo{}
	}
	pageSize := uint64(os.Getpagesize())
	list := make([]ProcessInfo, 0, 128)
	for _, ent := range entries {
		if !ent.IsDir() || !isAllDigits(ent.Name()) {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statBytes, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "stat"))
		if err != nil {
			continue
		}
		statStr := string(statBytes)
		lp := strings.IndexByte(statStr, '(')
		rp := strings.LastIndexByte(statStr, ')')
		if lp < 0 || rp <= lp+1 || rp+2 >= len(statStr) {
			continue
		}
		name := statStr[lp+1 : rp]
		rest := strings.Fields(statStr[rp+2:])
		if len(rest) < 22 {
			continue
		}
		statusCode := rest[0]
		utime, _ := strconv.ParseUint(rest[11], 10, 64)
		stime, _ := strconv.ParseUint(rest[12], 10, 64)
		rssPages, _ := strconv.ParseUint(rest[21], 10, 64)
		rssBytes := rssPages * pageSize

		uidStr := "root"
		if stData, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "status")); err == nil {
			for _, ln := range strings.Split(string(stData), "\n") {
				if strings.HasPrefix(ln, "Uid:") {
					uf := strings.Fields(ln)
					if len(uf) >= 2 && uf[1] != "0" {
						uidStr = "uid:" + uf[1]
					}
					break
				}
			}
		}

		cmdLine := name
		if rawCmd, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "cmdline")); err == nil && len(rawCmd) > 0 {
			cleanCmd := strings.TrimSpace(strings.ReplaceAll(string(rawCmd), "\x00", " "))
			if cleanCmd != "" {
				if len(cleanCmd) > 160 {
					cleanCmd = cleanCmd[:160]
				}
				cmdLine = cleanCmd
			}
		}

		grp, grpLabel := classifyProcessGroup(pid, name, cmdLine)
		list = append(list, ProcessInfo{
			PID:        pid,
			Name:       name,
			Command:    cmdLine,
			User:       uidStr,
			Status:     statusCode,
			CPUTimeSec: roundOneDecimal(float64(utime+stime) / 100.0),
			RSSBytes:   rssBytes,
			Protected:  isProtectedProcess(pid, name, rssBytes),
			Group:      grp,
			GroupLabel: grpLabel,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].RSSBytes != list[j].RSSBytes {
			return list[i].RSSBytes > list[j].RSSBytes
		}
		return list[i].PID < list[j].PID
	})
	if len(list) > 250 {
		list = list[:250]
	}
	return list
}

// TerminateSafeProcess validates that pid is not protected and sends SIGTERM.
func TerminateSafeProcess(pid int) error {
	if pid <= 1 || pid == os.Getpid() {
		return fmt.Errorf("process %d is system-protected and cannot be terminated", pid)
	}
	for _, p := range CollectProcesses() {
		if p.PID == pid {
			if p.Protected {
				return fmt.Errorf("process %s (PID %d) is system-protected and cannot be terminated", p.Name, pid)
			}
			return syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	return fmt.Errorf("process PID %d not found", pid)
}

func cleanDMIString(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "", "to be filled by o.e.m.", "default string", "system product name", "system manufacturer", "not specified", "none", "n/a":
		return ""
	}
	return s
}

func readDMIInfo(dmiDir string) (hwVendor, hwModel, boardVendor, boardName, biosVer string) {
	hwVendor = cleanDMIString(readTrimmedFile(filepath.Join(dmiDir, "sys_vendor")))
	hwModel = cleanDMIString(readTrimmedFile(filepath.Join(dmiDir, "product_name")))
	boardVendor = cleanDMIString(readTrimmedFile(filepath.Join(dmiDir, "board_vendor")))
	boardName = cleanDMIString(readTrimmedFile(filepath.Join(dmiDir, "board_name")))
	biosVer = cleanDMIString(readTrimmedFile(filepath.Join(dmiDir, "bios_version")))
	return hwVendor, hwModel, boardVendor, boardName, biosVer
}

var nfsV3OpNames = []string{
	"null", "getattr", "setattr", "lookup", "access", "readlink", "read", "write",
	"create", "mkdir", "symlink", "mknod", "remove", "rmdir", "rename", "link",
	"readdir", "readdirplus", "fsstat", "fsinfo", "pathconf", "commit",
}

var nfsV4OpNames = []string{
	"", "", "", "access", "close", "commit", "create", "delegpurge", "delegreturn",
	"getattr", "getfh", "link", "lock", "lockt", "locku", "lookup", "lookupp", "nverify",
	"open", "openattr", "open_confirm", "open_downgrade", "putfh", "putpubfh", "putrootfh",
	"read", "readdir", "readlink", "remove", "rename", "restorefh", "savefh", "secinfo",
	"setattr", "setclientid", "setclientid_confirm", "verify", "write", "release_lockowner",
	"backchannel_ctl", "bind_conn_to_session", "exchange_id", "create_session", "destroy_session",
	"free_stateid", "get_dir_delegation", "getdeviceinfo", "getdevicelist", "layoutcommit",
	"layoutget", "layoutreturn", "secinfo_no_name", "sequence", "set_ssv", "test_stateid",
	"want_delegation", "destroy_clientid", "reclaim_complete", "allocate", "copy", "copy_notify",
	"deallocate", "io_advise", "layouterror", "layoutstats", "offload_cancel", "offload_status",
	"read_plus", "seek", "write_same", "clone",
}

type nfsdCounters struct {
	rpcCalls     uint64
	readBytes    uint64
	writeBytes   uint64
	threadsTotal int
	threadsBusy  int
	ops          map[string]uint64
}

// parseNFSdStatsText parses Linux /proc/net/rpc/nfsd into cumulative counters.
func parseNFSdStatsText(text string) nfsdCounters {
	out := nfsdCounters{ops: make(map[string]uint64)}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "io":
			if len(fields) >= 3 {
				if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					out.readBytes = v
				}
				if v, err := strconv.ParseUint(fields[2], 10, 64); err == nil {
					out.writeBytes = v
				}
			}
		case "th":
			if v, err := strconv.Atoi(fields[1]); err == nil && v >= 0 {
				out.threadsTotal = v
			}
			if len(fields) >= 3 {
				if v, err := strconv.Atoi(fields[2]); err == nil && v >= 0 {
					out.threadsBusy = v
				}
			}
		case "rpc":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				out.rpcCalls = v
			}
		case "proc3":
			for i := 0; i < len(fields)-2; i++ {
				name := ""
				if i < len(nfsV3OpNames) {
					name = nfsV3OpNames[i]
				}
				if name == "" {
					continue
				}
				if v, err := strconv.ParseUint(fields[2+i], 10, 64); err == nil {
					out.ops[name] += v
				}
			}
		case "proc4ops":
			for i := 0; i < len(fields)-2; i++ {
				name := "nfs4_op_" + strconv.Itoa(i)
				if i < len(nfsV4OpNames) && nfsV4OpNames[i] != "" {
					name = nfsV4OpNames[i]
				}
				if v, err := strconv.ParseUint(fields[2+i], 10, 64); err == nil {
					out.ops[name] += v
				}
			}
		}
	}
	return out
}

// computeNFSMonitoring builds rates from cumulative nfsd counters without spiking on first sample or reset.
func computeNFSMonitoring(prev, cur nfsdCounters, elapsed float64, hasDelta bool, exports []NFSExport) NFSMonitoring {
	if exports == nil {
		exports = []NFSExport{}
	}
	mon := NFSMonitoring{
		Available:    true,
		Enabled:      cur.threadsTotal > 0,
		Running:      cur.threadsTotal > 0,
		ThreadsTotal: cur.threadsTotal,
		ThreadsBusy:  cur.threadsBusy,
		Operations:   []NFSOperationRate{},
		Exports:      exports,
	}
	if mon.ThreadsBusy > mon.ThreadsTotal && mon.ThreadsTotal > 0 {
		mon.ThreadsBusy = mon.ThreadsTotal
	}
	if !hasDelta || elapsed <= 0.05 {
		return mon
	}
	if cur.rpcCalls >= prev.rpcCalls {
		mon.RPCCallsSec = roundOneDecimal(float64(cur.rpcCalls-prev.rpcCalls) / elapsed)
	}
	if cur.readBytes >= prev.readBytes {
		mon.ReadBytesSec = roundOneDecimal(float64(cur.readBytes-prev.readBytes) / elapsed)
	}
	if cur.writeBytes >= prev.writeBytes {
		mon.WriteBytesSec = roundOneDecimal(float64(cur.writeBytes-prev.writeBytes) / elapsed)
	}
	deltas := make(map[string]uint64)
	var totalOps uint64
	for name, curVal := range cur.ops {
		prevVal := prev.ops[name]
		if curVal < prevVal {
			continue
		}
		if d := curVal - prevVal; d > 0 {
			deltas[name] = d
			totalOps += d
		}
	}
	mon.ReadOpsSec = roundOneDecimal(float64(deltas["read"]+deltas["read_plus"]) / elapsed)
	mon.WriteOpsSec = roundOneDecimal(float64(deltas["write"]) / elapsed)
	if totalOps > 0 {
		ops := make([]NFSOperationRate, 0, len(deltas))
		for name, d := range deltas {
			ops = append(ops, NFSOperationRate{
				Name:     name,
				CallsSec: roundOneDecimal(float64(d) / elapsed),
				Percent:  roundOneDecimal(float64(d) * 100.0 / float64(totalOps)),
			})
		}
		sort.Slice(ops, func(i, j int) bool {
			if ops[i].CallsSec != ops[j].CallsSec {
				return ops[i].CallsSec > ops[j].CallsSec
			}
			return ops[i].Name < ops[j].Name
		})
		mon.Operations = ops
	}
	return mon
}

// readNFSExports parses /etc/exports into a compact export list.
func readNFSExports(path string) []NFSExport {
	out := []NFSExport{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		clients := ""
		if len(fields) > 1 {
			clients = strings.Join(fields[1:], " ")
		}
		out = append(out, NFSExport{
			Path:    fields[0],
			Clients: clients,
			Enabled: clients != "",
		})
	}
	return out
}

func isVirtualTelemetryNetIface(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || lower == "lo" || lower == "docker0" {
		return true
	}
	for _, p := range []string{"docker", "br-", "veth", "tap", "vnet", "vmbr", "macvtap", "ipvtap", "virbr"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func classifyProcessGroup(pid int, name, cmdLine string) (string, string) {
	lowerName := strings.ToLower(name)
	lowerCmd := strings.ToLower(cmdLine)
	if strings.HasPrefix(lowerName, "qemu-system") || lowerName == "swtpm" || strings.Contains(lowerCmd, "qemu-system-") {
		label := "Virtual Machines"
		if idx := strings.Index(cmdLine, "guest="); idx >= 0 {
			rest := cmdLine[idx+len("guest="):]
			if end := strings.IndexAny(rest, ", \t"); end > 0 {
				rest = rest[:end]
			}
			if rest != "" {
				label = "VM: " + rest
			}
		}
		return "vm", label
	}
	if rawCG, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup")); err == nil {
		cg := string(rawCG)
		if strings.Contains(cg, "/docker/") || strings.Contains(cg, "docker-") || strings.Contains(cg, "containerd") {
			return "container", "Containers"
		}
	}
	if strings.HasPrefix(lowerName, "docker") || strings.HasPrefix(lowerName, "containerd") {
		return "container", "Containers"
	}
	if strings.HasPrefix(lowerName, "puq-") || strings.Contains(lowerCmd, "puq-") {
		return "system", "PUQ-NAS Services"
	}
	return "system", "System & OS"
}
