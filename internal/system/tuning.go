// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// ModeAuto selects the tuning profile dynamically from detected RAM.
	ModeAuto = "auto"
	// ProfileCompact targets appliances with <= 8 GiB RAM.
	ProfileCompact = "compact"
	// ProfileStandard targets appliances with > 8 GiB and <= 32 GiB RAM.
	ProfileStandard = "standard"
	// ProfileHighPerformance targets appliances with > 32 GiB RAM.
	ProfileHighPerformance = "high_performance"

	// WritebackAdaptive selects vm.dirty_bytes / vm.dirty_background_bytes from active NIC link speed, storage media, and RAM tier.
	WritebackAdaptive = "adaptive"
	// WritebackSmooth minimizes end-of-file fsync/close stalls on 1GbE SMB/NFS (64 MiB background / 256 MiB max).
	WritebackSmooth = "smooth"
	// WritebackBalanced balances write coalescing and flush latency for 2.5GbE and mixed HDD/SSD arrays (128 MiB background / 512 MiB max).
	WritebackBalanced = "balanced"
	// WritebackThroughput maximizes burst write absorption for 10/25GbE all-flash NVMe pools (256 MiB background / 1 GiB max).
	WritebackThroughput = "throughput"
)

// ValidConfiguredMode reports whether mode is a supported tuning mode.
func ValidConfiguredMode(mode string) bool {
	switch strings.TrimSpace(mode) {
	case ModeAuto, ProfileCompact, ProfileStandard, ProfileHighPerformance:
		return true
	default:
		return false
	}
}

// ValidWritebackMode reports whether mode is a supported dirty writeback cache policy.
func ValidWritebackMode(mode string) bool {
	switch strings.TrimSpace(mode) {
	case WritebackAdaptive, WritebackSmooth, WritebackBalanced, WritebackThroughput:
		return true
	default:
		return false
	}
}

// TuningOptions configures paths and behavior for kernel and block-device tuning.
type TuningOptions struct {
	ProcSysDir                  string
	SysDir                      string
	ProcMeminfoPath             string
	ProcCPUInfoPath             string
	ProcCmdlinePath             string
	DevDir                      string
	OptionalModulesManifestPath string
	NumCPU                      int
	ApplyRlimit                 bool
	RunLiveCommands             bool
	ConfiguredMode              string
	ProfileOverride             string
	WritebackMode               string
	EnableNICTuning             *bool
	EnableKVMTuning             *bool
}

// DefaultTuningOptions returns standard live-host tuning paths.
func DefaultTuningOptions() TuningOptions {
	isRoot := os.Geteuid() == 0
	return TuningOptions{
		ProcSysDir:                  "/proc/sys",
		SysDir:                      "/sys",
		ProcMeminfoPath:             "/proc/meminfo",
		ProcCPUInfoPath:             "/proc/cpuinfo",
		ProcCmdlinePath:             "/proc/cmdline",
		DevDir:                      "/dev",
		OptionalModulesManifestPath: "/lib/modules/optional/manifest.json",
		NumCPU:                      runtime.NumCPU(),
		ApplyRlimit:                 isRoot,
		RunLiveCommands:             isRoot,
		ConfiguredMode:              ModeAuto,
		WritebackMode:               WritebackAdaptive,
	}
}

// TunedParamResult records the status of a single sysctl or sysfs parameter.
type TunedParamResult struct {
	Category        string `json:"category"`
	Path            string `json:"path"`
	Desired         string `json:"desired"`
	Actual          string `json:"actual"`
	Status          string `json:"status"` // "applied" | "verified" | "mismatch" | "skipped" | "error"
	Source          string `json:"source,omitempty"`
	Optional        bool   `json:"optional,omitempty"`
	Note            string `json:"note,omitempty"`
	OverwriteSource string `json:"overwrite_source,omitempty"`
}

// TunedBlockDevice records queue and RAID parameters applied to a block device.
type TunedBlockDevice struct {
	Device         string `json:"device"`
	Kind           string `json:"kind"` // "nvme" | "ssd" | "hdd" | "md_raid" | "virtual"
	Scheduler      string `json:"scheduler,omitempty"`
	ReadAheadKB    string `json:"read_ahead_kb,omitempty"`
	NrRequests     string `json:"nr_requests,omitempty"`
	RQAffinity     string `json:"rq_affinity,omitempty"`
	GroupThreadCnt string `json:"group_thread_cnt,omitempty"`
	Status         string `json:"status"` // "applied" | "verified" | "skipped" | "error"
	Note           string `json:"note,omitempty"`
}

// TunedNICDevice records queue, RPS/RFS, and ring-buffer parameters for a network interface.
type TunedNICDevice struct {
	Interface     string `json:"interface"`
	Driver        string `json:"driver,omitempty"`
	SpeedMbps     int    `json:"speed_mbps,omitempty"`
	OperState     string `json:"oper_state,omitempty"`
	TxQueueLen    string `json:"tx_queue_len,omitempty"`
	RxQueues      int    `json:"rx_queues"`
	RPSMask       string `json:"rps_mask,omitempty"`
	RxRingCurrent int    `json:"rx_ring_current,omitempty"`
	RxRingMax     int    `json:"rx_ring_max,omitempty"`
	TxRingCurrent int    `json:"tx_ring_current,omitempty"`
	TxRingMax     int    `json:"tx_ring_max,omitempty"`
	Status        string `json:"status"` // "applied" | "verified" | "skipped" | "error"
	Note          string `json:"note,omitempty"`
}

// KVMTuningStatus summarizes KVM/QEMU/VFIO hardware virtualization readiness.
type KVMTuningStatus struct {
	Enabled           bool     `json:"enabled"`
	CPUVirtFlag       string   `json:"cpu_virt_flag"`
	DevKVMPresent     bool     `json:"dev_kvm_present"`
	VhostNetPresent   bool     `json:"vhost_net_present"`
	VhostSCSIPresent  bool     `json:"vhost_scsi_present"`
	VhostVsockPresent bool     `json:"vhost_vsock_present"`
	VFIOPresent       bool     `json:"vfio_present"`
	IOMMUPassthrough  bool     `json:"iommu_passthrough"`
	IOMMUGroupCount   int      `json:"iommu_group_count"`
	NestedEnabled     bool     `json:"nested_enabled"`
	IgnoreMSRs        bool     `json:"ignore_msrs"`
	KSMAvailable      bool     `json:"ksm_available"`
	LoadedModules     []string `json:"loaded_modules,omitempty"`
	Status            string   `json:"status"` // "ready" | "no_cpu_virt" | "disabled" | "partial"
	Note              string   `json:"note,omitempty"`
}

// KernelTuningReport summarizes applied or inspected kernel, limit, NIC, KVM, and block-device tuning.
type KernelTuningReport struct {
	ConfiguredMode         string             `json:"configured_mode"`
	DetectedProfile        string             `json:"detected_profile"`
	Profile                string             `json:"profile"`
	WritebackMode              string             `json:"writeback_mode"`
	EffectiveWriteback         string             `json:"effective_writeback"`
	WritebackSource            string             `json:"writeback_source,omitempty"`
	DirtyBackgroundBytes       uint64             `json:"dirty_background_bytes"`
	DirtyBytes                 uint64             `json:"dirty_bytes"`
	ActualDirtyBackgroundBytes uint64             `json:"actual_dirty_background_bytes,omitempty"`
	ActualDirtyBytes           uint64             `json:"actual_dirty_bytes,omitempty"`
	MaxNICSpeedMbps        int                `json:"max_nic_speed_mbps,omitempty"`
	NICOptimizationEnabled bool               `json:"nic_optimization_enabled"`
	KVMOptimizationEnabled bool               `json:"kvm_optimization_enabled"`
	MemTotalBytes          uint64             `json:"mem_total_bytes"`
	NumCPU                 int                `json:"num_cpu"`
	AppliedAt              string             `json:"applied_at"`
	RlimitNofileSoft       uint64             `json:"rlimit_nofile_soft"`
	RlimitNofileHard       uint64             `json:"rlimit_nofile_hard"`
	AppliedCount           int                `json:"applied_count"`
	VerifiedCount          int                `json:"verified_count"`
	MismatchCount          int                `json:"mismatch_count"`
	SkippedCount           int                `json:"skipped_count"`
	ErrorCount             int                `json:"error_count"`
	Parameters             []TunedParamResult `json:"parameters"`
	BlockDevices           []TunedBlockDevice `json:"block_devices"`
	NetworkInterfaces      []TunedNICDevice   `json:"network_interfaces"`
	KVMStatus              KVMTuningStatus    `json:"kvm_status"`
	Errors                 []string           `json:"errors,omitempty"`
}

type tuningSpec struct {
	category string
	root     string // "proc" | "sys"
	relPath  string
	desired  string
	fallback string
	optional bool
}

// DetectTuningProfile selects a hardware-adaptive profile based on total RAM.
func DetectTuningProfile(memTotalBytes uint64) string {
	const gib = uint64(1024 * 1024 * 1024)
	switch {
	case memTotalBytes <= 8*gib:
		return ProfileCompact
	case memTotalBytes <= 32*gib:
		return ProfileStandard
	default:
		return ProfileHighPerformance
	}
}

// ReadProcessNofileLimits returns the current RLIMIT_NOFILE soft and hard limits.
func ReadProcessNofileLimits() (uint64, uint64) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0, 0
	}
	return lim.Cur, lim.Max
}

// ApplyProcessLimits raises RLIMIT_NOFILE for the current process and all future child processes.
// Calling syscall.Setrlimit explicitly also disables Go's fork-time NOFILE restoration hook.
func ApplyProcessLimits() (uint64, uint64, error) {
	const targetSoft = uint64(524288)
	const targetHard = uint64(1048576)

	_ = os.WriteFile("/proc/sys/fs/nr_open", []byte("2097152\n"), 0o644)

	err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: targetSoft, Max: targetHard})
	if err != nil {
		err2 := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 262144, Max: 524288})
		if err2 != nil {
			soft, hard := ReadProcessNofileLimits()
			return soft, hard, fmt.Errorf("setrlimit RLIMIT_NOFILE: %w", err)
		}
	}
	soft, hard := ReadProcessNofileLimits()
	return soft, hard, nil
}

// ApplyUnlimitedMemlock sets RLIMIT_MEMLOCK to infinity so VFIO DMA page pinning can succeed.
func ApplyUnlimitedMemlock() error {
	const rlimitMemlock = 8 // Linux RLIMIT_MEMLOCK
	const rlimInfinity = ^uint64(0)
	return syscall.Setrlimit(rlimitMemlock, &syscall.Rlimit{Cur: rlimInfinity, Max: rlimInfinity})
}

// ApplyProcessLimitsFromEnv applies NOFILE limits and also raises RLIMIT_MEMLOCK when PUQNAS_MEMLOCK_UNLIMITED=1.
func ApplyProcessLimitsFromEnv() (uint64, uint64, error) {
	soft, hard, err := ApplyProcessLimits()
	if os.Getenv("PUQNAS_MEMLOCK_UNLIMITED") == "1" {
		if mErr := ApplyUnlimitedMemlock(); mErr != nil && err == nil {
			err = fmt.Errorf("setrlimit RLIMIT_MEMLOCK: %w", mErr)
		}
	}
	return soft, hard, err
}

func normalizeTuningOptions(opts TuningOptions) TuningOptions {
	if opts.ProcSysDir == "" {
		opts.ProcSysDir = "/proc/sys"
	}
	if opts.SysDir == "" {
		opts.SysDir = "/sys"
	}
	if opts.ProcMeminfoPath == "" {
		opts.ProcMeminfoPath = "/proc/meminfo"
	}
	if opts.ProcCPUInfoPath == "" {
		opts.ProcCPUInfoPath = "/proc/cpuinfo"
	}
	if opts.ProcCmdlinePath == "" {
		opts.ProcCmdlinePath = "/proc/cmdline"
	}
	if opts.DevDir == "" {
		opts.DevDir = "/dev"
	}
	if opts.OptionalModulesManifestPath == "" {
		opts.OptionalModulesManifestPath = "/lib/modules/optional/manifest.json"
	}
	if opts.ConfiguredMode == "" {
		if opts.ProfileOverride != "" && ValidConfiguredMode(opts.ProfileOverride) {
			opts.ConfiguredMode = opts.ProfileOverride
		} else {
			opts.ConfiguredMode = ModeAuto
		}
	}
	if !ValidWritebackMode(opts.WritebackMode) {
		opts.WritebackMode = WritebackAdaptive
	}
	if opts.NumCPU <= 0 {
		opts.NumCPU = runtime.NumCPU()
		if opts.NumCPU <= 0 {
			opts.NumCPU = 1
		}
	}
	return opts
}

func boolOptOrDefault(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

func readTuningMemTotalBytes(meminfoPath string) uint64 {
	raw, err := os.ReadFile(meminfoPath)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

func resolveProfile(opts TuningOptions, memBytes uint64) (configuredMode, detectedProfile, activeProfile string) {
	detectedProfile = DetectTuningProfile(memBytes)
	configuredMode = strings.TrimSpace(opts.ConfiguredMode)
	if !ValidConfiguredMode(configuredMode) {
		configuredMode = ModeAuto
	}
	if opts.ProfileOverride != "" {
		switch opts.ProfileOverride {
		case ProfileCompact, ProfileStandard, ProfileHighPerformance:
			return configuredMode, detectedProfile, opts.ProfileOverride
		case ModeAuto:
			return ModeAuto, detectedProfile, detectedProfile
		}
	}
	switch configuredMode {
	case ProfileCompact, ProfileStandard, ProfileHighPerformance:
		return configuredMode, detectedProfile, configuredMode
	default:
		return ModeAuto, detectedProfile, detectedProfile
	}
}

type resolvedWriteback struct {
	configuredMode   string
	effectiveMode    string
	dirtyBgStr       string
	dirtyMaxStr      string
	expireCS         string
	writebackCS      string
	dirtyBgBytes     uint64
	dirtyMaxBytes    uint64
	maxNICSpeedMbps  int
}

func detectHardwareForWriteback(sysDir string) (maxNICSpeedMbps int, hasRotationalDisk bool) {
	if netEntries, err := os.ReadDir(filepath.Join(sysDir, "class", "net")); err == nil {
		maxAnySpeed := 0
		for _, ent := range netEntries {
			iface := ent.Name()
			if isVirtualOrContainerNIC(iface, sysDir) {
				continue
			}
			ifDir := filepath.Join(sysDir, "class", "net", iface)
			spRaw := strings.TrimSpace(readTextFile(filepath.Join(ifDir, "speed")))
			sp, err := strconv.Atoi(spRaw)
			if err != nil || sp <= 0 {
				continue
			}
			if sp > maxAnySpeed {
				maxAnySpeed = sp
			}
			oper := strings.ToLower(strings.TrimSpace(readTextFile(filepath.Join(ifDir, "operstate"))))
			if oper == "up" || oper == "unknown" || oper == "" {
				if sp > maxNICSpeedMbps {
					maxNICSpeedMbps = sp
				}
			}
		}
		if maxNICSpeedMbps == 0 {
			maxNICSpeedMbps = maxAnySpeed
		}
	}
	if blockEntries, err := os.ReadDir(filepath.Join(sysDir, "block")); err == nil {
		for _, ent := range blockEntries {
			name := ent.Name()
			if !strings.HasPrefix(name, "sd") && !strings.HasPrefix(name, "nvme") && !strings.HasPrefix(name, "vd") {
				continue
			}
			devDir := filepath.Join(sysDir, "block", name)
			if strings.TrimSpace(readTextFile(filepath.Join(devDir, "ro"))) == "1" {
				continue
			}
			if strings.TrimSpace(readTextFile(filepath.Join(devDir, "queue", "rotational"))) == "1" {
				hasRotationalDisk = true
				break
			}
		}
	}
	return maxNICSpeedMbps, hasRotationalDisk
}

func resolveWritebackParameters(profile, writebackMode, sysDir string) resolvedWriteback {
	cfgMode := strings.TrimSpace(writebackMode)
	if !ValidWritebackMode(cfgMode) {
		cfgMode = WritebackAdaptive
	}
	maxSpeed, hasHDD := detectHardwareForWriteback(sysDir)

	eff := cfgMode
	if cfgMode == WritebackAdaptive {
		switch {
		case profile == ProfileCompact || (maxSpeed > 0 && maxSpeed <= 1000):
			eff = WritebackSmooth
		case (maxSpeed > 1000 && maxSpeed <= 2500) || hasHDD:
			eff = WritebackBalanced
		case profile == ProfileHighPerformance:
			eff = WritebackThroughput
		default:
			eff = WritebackBalanced
		}
	}

	switch eff {
	case WritebackSmooth:
		return resolvedWriteback{
			configuredMode:  cfgMode,
			effectiveMode:   WritebackSmooth,
			dirtyBgStr:      "67108864",
			dirtyMaxStr:     "268435456",
			expireCS:        "1000",
			writebackCS:     "200",
			dirtyBgBytes:    64 * 1024 * 1024,
			dirtyMaxBytes:   256 * 1024 * 1024,
			maxNICSpeedMbps: maxSpeed,
		}
	case WritebackThroughput:
		return resolvedWriteback{
			configuredMode:  cfgMode,
			effectiveMode:   WritebackThroughput,
			dirtyBgStr:      "268435456",
			dirtyMaxStr:     "1073741824",
			expireCS:        "1500",
			writebackCS:     "300",
			dirtyBgBytes:    256 * 1024 * 1024,
			dirtyMaxBytes:   1024 * 1024 * 1024,
			maxNICSpeedMbps: maxSpeed,
		}
	default:
		return resolvedWriteback{
			configuredMode:  cfgMode,
			effectiveMode:   WritebackBalanced,
			dirtyBgStr:      "134217728",
			dirtyMaxStr:     "536870912",
			expireCS:        "1500",
			writebackCS:     "300",
			dirtyBgBytes:    128 * 1024 * 1024,
			dirtyMaxBytes:   512 * 1024 * 1024,
			maxNICSpeedMbps: maxSpeed,
		}
	}
}

// DesiredMaxMapCount returns the target vm.max_map_count value for a hardware tuning profile.
// Table:
//   - compact (<= 8 GiB RAM): 1048576
//   - standard (> 8..32 GiB RAM): 1048576
//   - high_performance (> 32 GiB RAM): 2097152
func DesiredMaxMapCount(profile string) string {
	switch profile {
	case ProfileHighPerformance:
		return "2097152"
	case ProfileCompact, ProfileStandard:
		return "1048576"
	default:
		return "1048576"
	}
}

var (
	lastAppliedMu     sync.RWMutex
	lastAppliedParams = map[string]string{}
)

func recordAppliedParam(fullPath, val string) {
	lastAppliedMu.Lock()
	lastAppliedParams[fullPath] = val
	lastAppliedMu.Unlock()
}

func detectOverwriteSource(relPath, fullPath, desired, actual string) string {
	sysctlKey := strings.ReplaceAll(relPath, "/", ".")
	confDirs := []string{
		"/etc/sysctl.d",
		"/run/sysctl.d",
		"/usr/local/lib/sysctl.d",
		"/usr/lib/sysctl.d",
		"/lib/sysctl.d",
	}
	var candidateFiles []string
	if _, err := os.Stat("/etc/sysctl.conf"); err == nil {
		candidateFiles = append(candidateFiles, "/etc/sysctl.conf")
	}
	for _, dir := range confDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".conf") {
				candidateFiles = append(candidateFiles, filepath.Join(dir, ent.Name()))
			}
		}
	}
	for _, cf := range candidateFiles {
		raw, err := os.ReadFile(cf)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
				continue
			}
			eq := strings.IndexByte(trimmed, '=')
			if eq <= 0 {
				continue
			}
			k := strings.TrimSpace(trimmed[:eq])
			v := strings.TrimSpace(trimmed[eq+1:])
			if k == sysctlKey && v == actual && v != desired {
				return cf
			}
		}
	}

	lastAppliedMu.RLock()
	prevApplied := lastAppliedParams[fullPath]
	lastAppliedMu.RUnlock()
	if prevApplied != "" && prevApplied == desired {
		if _, err := os.Stat("/run/puqnas/docker/docker.sock"); err == nil {
			return "Docker/container init or runtime sysctl override"
		}
		return "runtime sysctl override after boot tuning"
	}
	return "kernel/OS default (profile not reapplied yet)"
}

func buildTuningSpecs(profile string, procSysDir string, wb resolvedWriteback) []tuningSpec {
	fileMax := "1048576"
	inotifyWatches := "524288"
	dirtyBgBytes := wb.dirtyBgStr
	dirtyBytes := wb.dirtyMaxStr
	dirtyExpireCS := wb.expireCS
	dirtyWritebackCS := wb.writebackCS
	minFreeKB := "65536"
	rmemMax := "16777216"
	tcpRmem := "4096 131072 16777216"
	tcpWmem := "4096 65536 16777216"
	conntrackMax := "131072"
	threadsMax := "131072"

	switch profile {
	case ProfileStandard:
		fileMax = "2097152"
		inotifyWatches = "1048576"
		minFreeKB = "131072"
		rmemMax = "33554432"
		tcpRmem = "4096 131072 33554432"
		tcpWmem = "4096 65536 33554432"
		conntrackMax = "524288"
		threadsMax = "262144"
	case ProfileHighPerformance:
		fileMax = "4194304"
		inotifyWatches = "2097152"
		minFreeKB = "262144"
		rmemMax = "33554432"
		tcpRmem = "4096 131072 33554432"
		tcpWmem = "4096 65536 33554432"
		conntrackMax = "1048576"
		threadsMax = "524288"
	}

	tcpCongDesired := "bbr"
	if availRaw, err := os.ReadFile(filepath.Join(procSysDir, "net/ipv4/tcp_available_congestion_control")); err == nil {
		avail := strings.Fields(string(availRaw))
		hasBBR := false
		for _, a := range avail {
			if a == "bbr" {
				hasBBR = true
				break
			}
		}
		if !hasBBR {
			tcpCongDesired = "cubic"
		}
	}

	return []tuningSpec{
		// Security invariants (preserved per SEC-22)
		{category: "security", root: "proc", relPath: "kernel/printk", desired: "3"},
		{category: "security", root: "proc", relPath: "kernel/dmesg_restrict", desired: "1"},
		{category: "security", root: "proc", relPath: "kernel/kptr_restrict", desired: "1"},
		{category: "security", root: "proc", relPath: "fs/protected_symlinks", desired: "1"},
		{category: "security", root: "proc", relPath: "fs/protected_hardlinks", desired: "1"},
		{category: "security", root: "proc", relPath: "fs/suid_dumpable", desired: "0", optional: true},
		{category: "security", root: "proc", relPath: "net/ipv4/tcp_syncookies", desired: "1"},

		// File descriptors, AIO, leases & inotify
		{category: "filesystem", root: "proc", relPath: "fs/nr_open", desired: "2097152"},
		{category: "filesystem", root: "proc", relPath: "fs/file-max", desired: fileMax},
		{category: "filesystem", root: "proc", relPath: "fs/aio-max-nr", desired: "1048576"},
		{category: "filesystem", root: "proc", relPath: "fs/leases-enable", desired: "1"},
		{category: "filesystem", root: "proc", relPath: "fs/inotify/max_user_instances", desired: "8192"},
		{category: "filesystem", root: "proc", relPath: "fs/inotify/max_user_watches", desired: inotifyWatches},
		{category: "filesystem", root: "proc", relPath: "fs/inotify/max_queued_events", desired: "65536"},

		// Virtual memory, dirty writeback smoothing, THP, MGLRU & zswap
		{category: "memory", root: "proc", relPath: "vm/dirty_background_bytes", desired: dirtyBgBytes},
		{category: "memory", root: "proc", relPath: "vm/dirty_bytes", desired: dirtyBytes},
		{category: "memory", root: "proc", relPath: "vm/dirty_expire_centisecs", desired: dirtyExpireCS},
		{category: "memory", root: "proc", relPath: "vm/dirty_writeback_centisecs", desired: dirtyWritebackCS},
		{category: "memory", root: "proc", relPath: "vm/swappiness", desired: "10"},
		{category: "memory", root: "proc", relPath: "vm/vfs_cache_pressure", desired: "50"},
		{category: "memory", root: "proc", relPath: "vm/max_map_count", desired: DesiredMaxMapCount(profile)},
		{category: "memory", root: "proc", relPath: "vm/min_free_kbytes", desired: minFreeKB},
		{category: "memory", root: "proc", relPath: "vm/watermark_scale_factor", desired: "50", optional: true},
		{category: "memory", root: "sys", relPath: "kernel/mm/transparent_hugepage/enabled", desired: "madvise", optional: true},
		{category: "memory", root: "sys", relPath: "kernel/mm/transparent_hugepage/defrag", desired: "defer+madvise", optional: true},
		{category: "memory", root: "sys", relPath: "kernel/mm/lru_gen/enabled", desired: "7", optional: true},
		{category: "memory", root: "sys", relPath: "module/zswap/parameters/compressor", desired: "lz4", fallback: "zstd", optional: true},
		{category: "memory", root: "sys", relPath: "module/zswap/parameters/max_pool_percent", desired: "20", optional: true},
		{category: "memory", root: "sys", relPath: "module/zswap/parameters/shrinker_enabled", desired: "Y", optional: true},
		{category: "memory", root: "sys", relPath: "module/zswap/parameters/enabled", desired: "Y", optional: true},

		// Network stack
		{category: "network", root: "proc", relPath: "net/core/somaxconn", desired: "32768"},
		{category: "network", root: "proc", relPath: "net/core/netdev_max_backlog", desired: "32768"},
		{category: "network", root: "proc", relPath: "net/core/netdev_budget", desired: "600"},
		{category: "network", root: "proc", relPath: "net/core/netdev_budget_usecs", desired: "8000", optional: true},
		{category: "network", root: "proc", relPath: "net/core/rps_sock_flow_entries", desired: "32768", optional: true},
		{category: "network", root: "proc", relPath: "net/core/rmem_default", desired: "262144"},
		{category: "network", root: "proc", relPath: "net/core/wmem_default", desired: "262144"},
		{category: "network", root: "proc", relPath: "net/core/optmem_max", desired: "262144"},
		{category: "network", root: "proc", relPath: "net/core/rmem_max", desired: rmemMax},
		{category: "network", root: "proc", relPath: "net/core/wmem_max", desired: rmemMax},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_rmem", desired: tcpRmem},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_wmem", desired: tcpWmem},
		{category: "network", root: "proc", relPath: "net/core/default_qdisc", desired: "fq", fallback: "fq_codel", optional: true},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_congestion_control", desired: tcpCongDesired, fallback: "cubic", optional: true},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_max_syn_backlog", desired: "16384"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_slow_start_after_idle", desired: "0"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_mtu_probing", desired: "1"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_fin_timeout", desired: "15"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_tw_reuse", desired: "1"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_keepalive_time", desired: "600"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_keepalive_intvl", desired: "30"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_keepalive_probes", desired: "5"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_window_scaling", desired: "1"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_sack", desired: "1"},
		{category: "network", root: "proc", relPath: "net/ipv4/tcp_moderate_rcvbuf", desired: "1"},
		{category: "network", root: "proc", relPath: "net/ipv4/ip_local_port_range", desired: "24000 65535"},
		{category: "network", root: "proc", relPath: "net/ipv4/ip_local_reserved_ports", desired: "55536-55899", optional: true},
		{category: "network", root: "proc", relPath: "net/ipv4/neigh/default/gc_thresh1", desired: "1024"},
		{category: "network", root: "proc", relPath: "net/ipv4/neigh/default/gc_thresh2", desired: "4096"},
		{category: "network", root: "proc", relPath: "net/ipv4/neigh/default/gc_thresh3", desired: "8192"},
		{category: "network", root: "proc", relPath: "net/ipv4/conf/all/arp_ignore", desired: "1", optional: true},
		{category: "network", root: "proc", relPath: "net/ipv4/conf/default/arp_ignore", desired: "1", optional: true},
		{category: "network", root: "proc", relPath: "net/ipv4/conf/all/arp_announce", desired: "2", optional: true},
		{category: "network", root: "proc", relPath: "net/ipv4/conf/default/arp_announce", desired: "2", optional: true},
		{category: "network", root: "proc", relPath: "net/netfilter/nf_conntrack_max", desired: conntrackMax, optional: true},
		{category: "network", root: "proc", relPath: "net/netfilter/nf_conntrack_tcp_be_liberal", desired: "1", optional: true},
		{category: "network", root: "proc", relPath: "net/netfilter/nf_conntrack_tcp_timeout_established", desired: "86400", optional: true},
		{category: "network", root: "proc", relPath: "net/netfilter/nf_conntrack_tcp_timeout_time_wait", desired: "30", optional: true},
		{category: "network", root: "proc", relPath: "sunrpc/tcp_max_slot_table_entries", desired: "128", optional: true},

		// RAID, scheduler, processes, keys & power stability
		{category: "kernel", root: "proc", relPath: "dev/raid/speed_limit_min", desired: "10000", optional: true},
		{category: "kernel", root: "proc", relPath: "dev/raid/speed_limit_max", desired: "600000", optional: true},
		{category: "kernel", root: "proc", relPath: "kernel/pid_max", desired: "4194304"},
		{category: "kernel", root: "proc", relPath: "kernel/threads-max", desired: threadsMax},
		{category: "kernel", root: "proc", relPath: "kernel/sched_autogroup_enabled", desired: "0", optional: true},
		{category: "kernel", root: "proc", relPath: "kernel/keys/maxkeys", desired: "20000", optional: true},
		{category: "kernel", root: "proc", relPath: "kernel/keys/maxbytes", desired: "1000000", optional: true},
		{category: "kernel", root: "proc", relPath: "kernel/panic", desired: "10"},
		{category: "hardware", root: "sys", relPath: "module/usbcore/parameters/autosuspend", desired: "-1", optional: true},
		{category: "hardware", root: "sys", relPath: "module/nvme_core/parameters/default_ps_max_latency_us", desired: "0", optional: true},
	}
}

// ApplyKernelTuning applies hardware-adaptive sysctl, sysfs, rlimit, and block queue settings.
func ApplyKernelTuning(opts TuningOptions) KernelTuningReport {
	return runKernelTuning(opts, true)
}

// InspectKernelTuning inspects live sysctl, sysfs, rlimit, and block queue values without modifying them.
func InspectKernelTuning(opts TuningOptions) KernelTuningReport {
	return runKernelTuning(opts, false)
}

func runKernelTuning(opts TuningOptions, apply bool) KernelTuningReport {
	opts = normalizeTuningOptions(opts)
	memTotal := readTuningMemTotalBytes(opts.ProcMeminfoPath)
	configuredMode, detectedProfile, profile := resolveProfile(opts, memTotal)
	wb := resolveWritebackParameters(profile, opts.WritebackMode, opts.SysDir)
	nicEnabled := boolOptOrDefault(opts.EnableNICTuning, true)
	kvmEnabled := boolOptOrDefault(opts.EnableKVMTuning, true)

	wbSource := "manual"
	if wb.configuredMode == WritebackAdaptive {
		wbSource = "adaptive"
	}
	actualDirtyBg, _ := strconv.ParseUint(strings.TrimSpace(readTextFile(filepath.Join(opts.ProcSysDir, "vm/dirty_background_bytes"))), 10, 64)
	actualDirtyMax, _ := strconv.ParseUint(strings.TrimSpace(readTextFile(filepath.Join(opts.ProcSysDir, "vm/dirty_bytes"))), 10, 64)

	report := KernelTuningReport{
		ConfiguredMode:             configuredMode,
		DetectedProfile:            detectedProfile,
		Profile:                    profile,
		WritebackMode:              wb.configuredMode,
		EffectiveWriteback:         wb.effectiveMode,
		WritebackSource:            wbSource,
		DirtyBackgroundBytes:       wb.dirtyBgBytes,
		DirtyBytes:                 wb.dirtyMaxBytes,
		ActualDirtyBackgroundBytes: actualDirtyBg,
		ActualDirtyBytes:           actualDirtyMax,
		MaxNICSpeedMbps:        wb.maxNICSpeedMbps,
		NICOptimizationEnabled: nicEnabled,
		KVMOptimizationEnabled: kvmEnabled,
		MemTotalBytes:          memTotal,
		NumCPU:                 opts.NumCPU,
		AppliedAt:              time.Now().UTC().Format(time.RFC3339),
	}

	if apply && opts.ApplyRlimit {
		soft, hard, err := ApplyProcessLimits()
		report.RlimitNofileSoft = soft
		report.RlimitNofileHard = hard
		if err != nil {
			report.Errors = append(report.Errors, err.Error())
		}
	} else {
		report.RlimitNofileSoft, report.RlimitNofileHard = ReadProcessNofileLimits()
	}

	specs := buildTuningSpecs(profile, opts.ProcSysDir, wb)
	report.Parameters = make([]TunedParamResult, 0, len(specs))

	for _, sp := range specs {
		base := opts.ProcSysDir
		if sp.root == "sys" {
			base = opts.SysDir
		}
		fullPath := filepath.Join(base, filepath.FromSlash(sp.relPath))
		res := TunedParamResult{
			Category: sp.category,
			Path:     fullPath,
			Desired:  sp.desired,
			Optional: sp.optional,
		}
		if strings.HasPrefix(sp.relPath, "vm/dirty_") {
			if wb.configuredMode == WritebackAdaptive {
				res.Source = "adaptive:" + wb.effectiveMode
			} else {
				res.Source = "manual:" + wb.effectiveMode
			}
		}

		if _, err := os.Stat(fullPath); err != nil {
			res.Status = "skipped"
			res.Note = "parameter not exposed by current kernel"
			report.SkippedCount++
			report.Parameters = append(report.Parameters, res)
			continue
		}

		effectiveDesired := sp.desired
		skipWriteForStorageMgr := false
		if apply && (sp.relPath == "dev/raid/speed_limit_min" || sp.relPath == "dev/raid/speed_limit_max") {
			curMin := strings.TrimSpace(readTextFile(filepath.Join(opts.ProcSysDir, "dev/raid/speed_limit_min")))
			curMax := strings.TrimSpace(readTextFile(filepath.Join(opts.ProcSysDir, "dev/raid/speed_limit_max")))
			isUntuned := (curMin == "" || curMin == "0" || (curMin == "1000" && (curMax == "" || curMax == "0" || curMax == "200000"))) &&
				(curMax == "" || curMax == "0" || curMax == "200000")
			if !isUntuned {
				skipWriteForStorageMgr = true
				res.Note = "managed by Storage Manager Global Settings"
			}
		}
		if apply && !skipWriteForStorageMgr {
			if err := os.WriteFile(fullPath, []byte(sp.desired+"\n"), 0o644); err != nil {
				if sp.fallback != "" {
					if err2 := os.WriteFile(fullPath, []byte(sp.fallback+"\n"), 0o644); err2 == nil {
						effectiveDesired = sp.fallback
						res.Desired = sp.fallback
						res.Note = fmt.Sprintf("used fallback %q (%v)", sp.fallback, err)
					} else if sp.optional {
						res.Status = "skipped"
						res.Note = err2.Error()
						report.SkippedCount++
						report.Parameters = append(report.Parameters, res)
						continue
					} else {
						res.Status = "error"
						res.Note = err2.Error()
						report.ErrorCount++
						report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", fullPath, err2))
						report.Parameters = append(report.Parameters, res)
						continue
					}
				} else if sp.optional {
					res.Status = "skipped"
					res.Note = err.Error()
					report.SkippedCount++
					report.Parameters = append(report.Parameters, res)
					continue
				} else {
					res.Status = "error"
					res.Note = err.Error()
					report.ErrorCount++
					report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", fullPath, err))
					report.Parameters = append(report.Parameters, res)
					continue
				}
			}
		}

		rawActual, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			if sp.optional {
				res.Status = "skipped"
				res.Note = readErr.Error()
				report.SkippedCount++
			} else {
				res.Status = "error"
				res.Note = readErr.Error()
				report.ErrorCount++
				report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", fullPath, readErr))
			}
			report.Parameters = append(report.Parameters, res)
			continue
		}

		res.Actual = normalizeParamActual(sp.relPath, string(rawActual))
		if (sp.relPath == "dev/raid/speed_limit_min" || sp.relPath == "dev/raid/speed_limit_max") && res.Actual != effectiveDesired && paramMatches(sp.relPath, effectiveDesired, res.Actual) {
			res.Note = "managed by Storage Manager Global Settings"
			res.Status = "verified"
			report.VerifiedCount++
		} else if paramMatches(sp.relPath, effectiveDesired, res.Actual) {
			if apply {
				res.Status = "applied"
				report.AppliedCount++
				recordAppliedParam(fullPath, res.Actual)
			} else {
				res.Status = "verified"
				report.VerifiedCount++
			}
		} else {
			if sp.fallback != "" && paramMatches(sp.relPath, sp.fallback, res.Actual) {
				res.Status = "verified"
				report.VerifiedCount++
				if apply {
					recordAppliedParam(fullPath, res.Actual)
				}
			} else {
				res.Status = "mismatch"
				res.OverwriteSource = detectOverwriteSource(sp.relPath, fullPath, effectiveDesired, res.Actual)
				if res.Note == "" {
					res.Note = "overwritten by " + res.OverwriteSource
				}
				report.MismatchCount++
			}
		}
		report.Parameters = append(report.Parameters, res)
	}

	report.BlockDevices = runBlockDeviceTuning(opts, apply, &report)
	report.NetworkInterfaces = runNetworkInterfaceTuning(opts, profile, apply && nicEnabled)
	report.KVMStatus = runKVMTuning(opts, apply, kvmEnabled)
	return report
}

// TuneBlockDevices applies I/O scheduler, read-ahead, rq_affinity, nr_requests, and RAID thread tuning.
func TuneBlockDevices(opts TuningOptions) []TunedBlockDevice {
	opts = normalizeTuningOptions(opts)
	var dummy KernelTuningReport
	return runBlockDeviceTuning(opts, true, &dummy)
}

func runBlockDeviceTuning(opts TuningOptions, apply bool, report *KernelTuningReport) []TunedBlockDevice {
	blockRoot := filepath.Join(opts.SysDir, "block")
	entries, err := os.ReadDir(blockRoot)
	if err != nil {
		return nil
	}

	var out []TunedBlockDevice
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
			strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "sr") ||
			strings.HasPrefix(name, "dm-") {
			continue
		}
		devDir := filepath.Join(blockRoot, name)
		if roRaw, err := os.ReadFile(filepath.Join(devDir, "ro")); err == nil && strings.TrimSpace(string(roRaw)) == "1" {
			out = append(out, TunedBlockDevice{
				Device: name,
				Kind:   "readonly",
				Status: "skipped",
				Note:   "read-only device",
			})
			continue
		}

		if strings.HasPrefix(name, "md") {
			devRec := tuneMDDevice(name, devDir, opts.NumCPU, apply, report)
			out = append(out, devRec)
			continue
		}

		if strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "vd") {
			devRec := tunePhysicalDisk(name, devDir, apply, report)
			out = append(out, devRec)
		}
	}
	return out
}

func tuneMDDevice(name, devDir string, numCPU int, apply bool, report *KernelTuningReport) TunedBlockDevice {
	rec := TunedBlockDevice{
		Device: name,
		Kind:   "md_raid",
		Status: "verified",
	}
	level := strings.TrimSpace(readTextFile(filepath.Join(devDir, "md", "level")))
	threadsPath := filepath.Join(devDir, "md", "group_thread_cnt")
	if (level == "raid5" || level == "raid6") && fileExists(threadsPath) {
		targetThreads := clampInt(numCPU, 2, 8)
		targetStr := strconv.Itoa(targetThreads)
		if apply {
			if err := os.WriteFile(threadsPath, []byte(targetStr+"\n"), 0o644); err != nil {
				rec.Status = "error"
				rec.Note = err.Error()
				report.ErrorCount++
				report.Errors = append(report.Errors, fmt.Sprintf("%s group_thread_cnt: %v", name, err))
			} else {
				rec.Status = "applied"
			}
		}
		rec.GroupThreadCnt = strings.TrimSpace(readTextFile(threadsPath))
	}

	raPath := filepath.Join(devDir, "queue", "read_ahead_kb")
	if fileExists(raPath) {
		curRA, _ := strconv.Atoi(strings.TrimSpace(readTextFile(raPath)))
		if name != "md0" && name != "md1" && curRA < 4096 {
			if apply {
				_ = os.WriteFile(raPath, []byte("4096\n"), 0o644)
				if rec.Status == "verified" {
					rec.Status = "applied"
				}
			}
		}
		rec.ReadAheadKB = strings.TrimSpace(readTextFile(raPath))
	}
	return rec
}

func tunePhysicalDisk(name, devDir string, apply bool, report *KernelTuningReport) TunedBlockDevice {
	queueDir := filepath.Join(devDir, "queue")
	rotRaw := strings.TrimSpace(readTextFile(filepath.Join(queueDir, "rotational")))
	vendor := strings.ToUpper(strings.TrimSpace(readTextFile(filepath.Join(devDir, "device", "vendor"))))
	devTarget, _ := os.Readlink(devDir)
	if devTarget == "" {
		devTarget, _ = filepath.EvalSymlinks(devDir)
	}
	isUSB := strings.Contains(strings.ToLower(devTarget), "/usb")

	kind := "hdd"
	desiredSched := "mq-deadline"
	desiredRA := "512"
	if strings.HasPrefix(name, "nvme") {
		kind = "nvme"
		desiredSched = "none"
		desiredRA = "256"
	} else if isUSB {
		kind = "usb"
		desiredSched = "mq-deadline"
		desiredRA = "128"
	} else if rotRaw == "0" {
		kind = "ssd"
		desiredRA = "256"
		if strings.HasPrefix(name, "vd") || strings.Contains(vendor, "QEMU") {
			desiredSched = "none"
		}
	} else if strings.HasPrefix(name, "vd") {
		kind = "virtual"
		desiredSched = "none"
	}

	rec := TunedBlockDevice{
		Device: name,
		Kind:   kind,
		Status: "verified",
	}

	schedPath := filepath.Join(queueDir, "scheduler")
	if fileExists(schedPath) {
		schedRaw := readTextFile(schedPath)
		if apply && schedulerAvailable(schedRaw, desiredSched) {
			if err := os.WriteFile(schedPath, []byte(desiredSched+"\n"), 0o644); err == nil {
				rec.Status = "applied"
			}
		}
		rec.Scheduler = extractActiveBracketToken(readTextFile(schedPath))
	}

	raPath := filepath.Join(queueDir, "read_ahead_kb")
	if fileExists(raPath) {
		if apply {
			if err := os.WriteFile(raPath, []byte(desiredRA+"\n"), 0o644); err == nil {
				rec.Status = "applied"
			}
		}
		rec.ReadAheadKB = strings.TrimSpace(readTextFile(raPath))
	}

	rqPath := filepath.Join(queueDir, "rq_affinity")
	if fileExists(rqPath) {
		if apply {
			_ = os.WriteFile(rqPath, []byte("2\n"), 0o644)
		}
		rec.RQAffinity = strings.TrimSpace(readTextFile(rqPath))
	}

	nrPath := filepath.Join(queueDir, "nr_requests")
	if fileExists(nrPath) {
		curNR, _ := strconv.Atoi(strings.TrimSpace(readTextFile(nrPath)))
		if apply && curNR > 0 && curNR < 256 && curNR > 4 {
			_ = os.WriteFile(nrPath, []byte("256\n"), 0o644)
		}
		rec.NrRequests = strings.TrimSpace(readTextFile(nrPath))
	}

	return rec
}

func normalizeParamActual(relPath, raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch relPath {
	case "kernel/mm/transparent_hugepage/enabled", "kernel/mm/transparent_hugepage/defrag":
		if tok := extractActiveBracketToken(trimmed); tok != "" {
			return tok
		}
	case "kernel/printk":
		fields := strings.Fields(trimmed)
		if len(fields) > 0 {
			return fields[0]
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) > 1 {
		return strings.Join(fields, " ")
	}
	return trimmed
}

func paramMatches(relPath, desired, actual string) bool {
	if relPath == "kernel/mm/lru_gen/enabled" {
		if actual == desired {
			return true
		}
		dInt, err1 := strconv.ParseUint(desired, 0, 64)
		aInt, err2 := strconv.ParseUint(actual, 0, 64)
		return err1 == nil && err2 == nil && dInt == aInt
	}
	if relPath == "vm/min_free_kbytes" {
		if actual == desired {
			return true
		}
		dInt, err1 := strconv.ParseUint(desired, 10, 64)
		aInt, err2 := strconv.ParseUint(actual, 10, 64)
		return err1 == nil && err2 == nil && aInt >= dInt
	}
	if relPath == "dev/raid/speed_limit_min" {
		v, err := strconv.ParseUint(actual, 10, 64)
		return err == nil && v >= 100
	}
	if relPath == "dev/raid/speed_limit_max" {
		v, err := strconv.ParseUint(actual, 10, 64)
		return err == nil && v >= 1000
	}
	return actual == desired
}

func extractActiveBracketToken(s string) string {
	start := strings.IndexByte(s, '[')
	end := strings.IndexByte(s, ']')
	if start >= 0 && end > start+1 {
		return s[start+1 : end]
	}
	return strings.TrimSpace(s)
}

func schedulerAvailable(raw, target string) bool {
	for _, tok := range strings.Fields(raw) {
		cleaned := strings.Trim(tok, "[]")
		if cleaned == target {
			return true
		}
	}
	return false
}

func readTextFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// TuneNetworkInterfaces applies queue length, RPS/RFS CPU steering, and ring-buffer scaling to physical/VM NICs.
func TuneNetworkInterfaces(opts TuningOptions) []TunedNICDevice {
	opts = normalizeTuningOptions(opts)
	memTotal := readTuningMemTotalBytes(opts.ProcMeminfoPath)
	_, _, profile := resolveProfile(opts, memTotal)
	return runNetworkInterfaceTuning(opts, profile, true)
}

func isVirtualOrContainerNIC(name, sysRoot string) bool {
	if IsInternalContainerInterface(name, sysRoot) {
		return true
	}
	n := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"virbr", "wg", "tailscale"} {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

func formatCPURPSMask(numCPU int) string {
	if numCPU <= 1 {
		return "0"
	}
	if numCPU > 64 {
		numCPU = 64
	}
	if numCPU <= 32 {
		var mask uint32
		if numCPU == 32 {
			mask = ^uint32(0)
		} else {
			mask = (uint32(1) << numCPU) - 1
		}
		return fmt.Sprintf("%x", mask)
	}
	hiBits := numCPU - 32
	var hiMask uint32
	if hiBits == 32 {
		hiMask = ^uint32(0)
	} else {
		hiMask = (uint32(1) << hiBits) - 1
	}
	return fmt.Sprintf("%x,ffffffff", hiMask)
}

func parseEthtoolRings(iface string) (rxCur, rxMax, txCur, txMax int, ok bool) {
	out, err := exec.Command("ethtool", "-g", iface).CombinedOutput()
	if err != nil {
		return 0, 0, 0, 0, false
	}
	section := ""
	for _, rawLine := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(rawLine)
		switch {
		case strings.HasPrefix(line, "Pre-set maximums"):
			section = "max"
			continue
		case strings.HasPrefix(line, "Current hardware settings"):
			section = "cur"
			continue
		}
		if section == "" || !strings.Contains(line, ":") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		key := strings.TrimSpace(parts[0])
		val, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || val < 0 {
			continue
		}
		switch {
		case section == "max" && key == "RX":
			rxMax = val
		case section == "max" && key == "TX":
			txMax = val
		case section == "cur" && key == "RX":
			rxCur = val
		case section == "cur" && key == "TX":
			txCur = val
		}
	}
	return rxCur, rxMax, txCur, txMax, rxMax > 0 || txMax > 0
}

func runNetworkInterfaceTuning(opts TuningOptions, profile string, apply bool) []TunedNICDevice {
	netDir := filepath.Join(opts.SysDir, "class", "net")
	entries, err := os.ReadDir(netDir)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	ringCap := 4096
	if profile == ProfileHighPerformance {
		ringCap = 8192
	}
	ethtoolPath, _ := exec.LookPath("ethtool")
	rpsMask := formatCPURPSMask(opts.NumCPU)

	var out []TunedNICDevice
	for _, ent := range entries {
		iface := ent.Name()
		if isVirtualOrContainerNIC(iface, opts.SysDir) {
			continue
		}
		ifDir := filepath.Join(netDir, iface)
		if st, err := os.Stat(ifDir); err != nil || !st.IsDir() {
			continue
		}
		rec := TunedNICDevice{
			Interface: iface,
			OperState: strings.TrimSpace(readTextFile(filepath.Join(ifDir, "operstate"))),
			Status:    "verified",
		}
		if drvTarget, err := os.Readlink(filepath.Join(ifDir, "device", "driver")); err == nil {
			rec.Driver = filepath.Base(drvTarget)
		}
		if spRaw := strings.TrimSpace(readTextFile(filepath.Join(ifDir, "speed"))); spRaw != "" {
			if sp, err := strconv.Atoi(spRaw); err == nil && sp > 0 {
				rec.SpeedMbps = sp
			}
		}

		// Scale tx_queue_len based on link speed.
		desiredTxQ := 2000
		if rec.SpeedMbps >= 10000 {
			desiredTxQ = 10000
		} else if rec.SpeedMbps >= 2500 {
			desiredTxQ = 5000
		}
		txQPath := filepath.Join(ifDir, "tx_queue_len")
		if fileExists(txQPath) {
			curTxQ, _ := strconv.Atoi(strings.TrimSpace(readTextFile(txQPath)))
			if apply && curTxQ < desiredTxQ {
				if err := os.WriteFile(txQPath, []byte(strconv.Itoa(desiredTxQ)+"\n"), 0o644); err == nil {
					rec.Status = "applied"
				}
			}
			rec.TxQueueLen = strings.TrimSpace(readTextFile(txQPath))
		}

		// Configure RPS/RFS CPU steering when interface has fewer RX queues than CPU cores.
		queuesDir := filepath.Join(ifDir, "queues")
		if qEntries, err := os.ReadDir(queuesDir); err == nil {
			var rxQueues []string
			for _, qe := range qEntries {
				if strings.HasPrefix(qe.Name(), "rx-") {
					rxQueues = append(rxQueues, filepath.Join(queuesDir, qe.Name()))
				}
			}
			rec.RxQueues = len(rxQueues)
			if len(rxQueues) > 0 && opts.NumCPU > 1 && len(rxQueues) < opts.NumCPU {
				flowPerQueue := strconv.Itoa(32768 / len(rxQueues))
				for _, rq := range rxQueues {
					rpsPath := filepath.Join(rq, "rps_cpus")
					flowPath := filepath.Join(rq, "rps_flow_cnt")
					if apply && fileExists(rpsPath) {
						if err := os.WriteFile(rpsPath, []byte(rpsMask+"\n"), 0o644); err == nil {
							rec.Status = "applied"
						}
					}
					if apply && fileExists(flowPath) {
						_ = os.WriteFile(flowPath, []byte(flowPerQueue+"\n"), 0o644)
					}
				}
				rec.RPSMask = strings.TrimSpace(readTextFile(filepath.Join(rxQueues[0], "rps_cpus")))
			} else if len(rxQueues) > 0 {
				rec.RPSMask = strings.TrimSpace(readTextFile(filepath.Join(rxQueues[0], "rps_cpus")))
			}
		}

		// Best-effort ethtool ring buffer scaling (gracefully no-ops on virtio_net).
		if opts.RunLiveCommands && ethtoolPath != "" {
			rxCur, rxMax, txCur, txMax, ok := parseEthtoolRings(iface)
			if ok {
				if apply {
					var args []string
					if rxMax > 0 {
						targetRX := rxMax
						if targetRX > ringCap {
							targetRX = ringCap
						}
						if targetRX > rxCur {
							args = append(args, "rx", strconv.Itoa(targetRX))
						}
					}
					if txMax > 0 {
						targetTX := txMax
						if targetTX > ringCap {
							targetTX = ringCap
						}
						if targetTX > txCur {
							args = append(args, "tx", strconv.Itoa(targetTX))
						}
					}
					if len(args) > 0 {
						cmdArgs := append([]string{"-G", iface}, args...)
						if err := exec.Command(ethtoolPath, cmdArgs...).Run(); err == nil {
							rec.Status = "applied"
							rxCur, rxMax, txCur, txMax, _ = parseEthtoolRings(iface)
						}
					}
				}
				rec.RxRingCurrent = rxCur
				rec.RxRingMax = rxMax
				rec.TxRingCurrent = txCur
				rec.TxRingMax = txMax
			}
		}
		out = append(out, rec)
	}
	return out
}

// EnsureKVMReady loads KVM/vhost/VFIO kernel modules and pre-tunes KVM and KSM sysfs parameters.
func EnsureKVMReady(opts TuningOptions) KVMTuningStatus {
	opts = normalizeTuningOptions(opts)
	return runKVMTuning(opts, true, true)
}

func detectCPUVirtFlag(cpuinfoPath string) string {
	raw := readTextFile(cpuinfoPath)
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "flags") {
			continue
		}
		for _, field := range strings.Fields(line) {
			if field == "vmx" {
				return "vmx"
			}
			if field == "svm" {
				return "svm"
			}
		}
	}
	return ""
}

type optionalModulesManifest struct {
	Drivers map[string][]string `json:"drivers"`
}

func kernelModuleSysName(modPath string) string {
	base := filepath.Base(modPath)
	base = strings.TrimSuffix(base, ".ko.zst")
	base = strings.TrimSuffix(base, ".ko.xz")
	base = strings.TrimSuffix(base, ".ko")
	return strings.ReplaceAll(base, "-", "_")
}

func runKVMTuning(opts TuningOptions, apply, enabled bool) KVMTuningStatus {
	status := KVMTuningStatus{
		Enabled:     enabled,
		CPUVirtFlag: detectCPUVirtFlag(opts.ProcCPUInfoPath),
	}

	if !enabled {
		status.Status = "disabled"
		status.Note = "KVM hardware virtualization optimization is disabled"
		return status
	}

	if status.CPUVirtFlag == "" {
		status.Status = "no_cpu_virt"
		status.Note = "CPU does not expose hardware virtualization flags (vmx/svm)"
		return status
	}

	if apply && opts.RunLiveCommands && fileExists(opts.OptionalModulesManifestPath) {
		if raw, err := os.ReadFile(opts.OptionalModulesManifestPath); err == nil {
			var man optionalModulesManifest
			if json.Unmarshal(raw, &man) == nil {
				for _, relMod := range man.Drivers["kvm_virt"] {
					base := filepath.Base(relMod)
					if status.CPUVirtFlag == "vmx" && (strings.HasPrefix(base, "kvm-amd.") || strings.HasPrefix(base, "ccp.")) {
						continue
					}
					if status.CPUVirtFlag == "svm" && strings.HasPrefix(base, "kvm-intel.") {
						continue
					}
					sysName := kernelModuleSysName(relMod)
					if fileExists(filepath.Join(opts.SysDir, "module", sysName)) {
						continue
					}
					modPath := relMod
					if !filepath.IsAbs(modPath) {
						modPath = filepath.Join("/lib/modules", relMod)
					}
					if !fileExists(modPath) {
						continue
					}
					args := []string{modPath}
					if strings.HasPrefix(base, "kvm-intel.") || strings.HasPrefix(base, "kvm-amd.") {
						args = append(args, "nested=1")
					}
					_ = exec.Command("insmod", args...).Run()
				}
			}
		}
	}

	if apply {
		ignoreMSRsPath := filepath.Join(opts.SysDir, "module", "kvm", "parameters", "ignore_msrs")
		if fileExists(ignoreMSRsPath) {
			_ = os.WriteFile(ignoreMSRsPath, []byte("Y\n"), 0o644)
		}
		reportMSRsPath := filepath.Join(opts.SysDir, "module", "kvm", "parameters", "report_ignored_msrs")
		if fileExists(reportMSRsPath) {
			_ = os.WriteFile(reportMSRsPath, []byte("N\n"), 0o644)
		}
		ksmSleepPath := filepath.Join(opts.SysDir, "kernel", "mm", "ksm", "sleep_millisecs")
		if fileExists(ksmSleepPath) {
			_ = os.WriteFile(ksmSleepPath, []byte("200\n"), 0o644)
		}
		ksmPagesPath := filepath.Join(opts.SysDir, "kernel", "mm", "ksm", "pages_to_scan")
		if fileExists(ksmPagesPath) {
			_ = os.WriteFile(ksmPagesPath, []byte("256\n"), 0o644)
		}
	}

	status.DevKVMPresent = fileExists(filepath.Join(opts.DevDir, "kvm"))
	status.VhostNetPresent = fileExists(filepath.Join(opts.DevDir, "vhost-net"))
	status.VhostSCSIPresent = fileExists(filepath.Join(opts.DevDir, "vhost-scsi"))
	status.VhostVsockPresent = fileExists(filepath.Join(opts.DevDir, "vhost-vsock"))
	status.VFIOPresent = fileExists(filepath.Join(opts.DevDir, "vfio", "vfio"))

	cmdline := readTextFile(opts.ProcCmdlinePath)
	status.IOMMUPassthrough = strings.Contains(cmdline, "iommu=pt")
	if iommuGroups, err := os.ReadDir(filepath.Join(opts.SysDir, "kernel", "iommu_groups")); err == nil {
		status.IOMMUGroupCount = len(iommuGroups)
	}

	nestedMod := "kvm_intel"
	if status.CPUVirtFlag == "svm" {
		nestedMod = "kvm_amd"
	}
	nestedVal := strings.TrimSpace(readTextFile(filepath.Join(opts.SysDir, "module", nestedMod, "parameters", "nested")))
	status.NestedEnabled = nestedVal == "Y" || nestedVal == "1"

	ignoreVal := strings.TrimSpace(readTextFile(filepath.Join(opts.SysDir, "module", "kvm", "parameters", "ignore_msrs")))
	status.IgnoreMSRs = ignoreVal == "Y" || ignoreVal == "1"

	status.KSMAvailable = fileExists(filepath.Join(opts.SysDir, "kernel", "mm", "ksm", "run"))

	for _, mod := range []string{"kvm", "kvm_intel", "kvm_amd", "vhost", "vhost_net", "vhost_scsi", "vhost_vsock", "vfio", "vfio_iommu_type1", "vfio_pci"} {
		if fileExists(filepath.Join(opts.SysDir, "module", mod)) {
			status.LoadedModules = append(status.LoadedModules, mod)
		}
	}

	if status.DevKVMPresent && status.VhostNetPresent && status.VFIOPresent {
		status.Status = "ready"
	} else {
		status.Status = "partial"
		status.Note = "Some KVM/vhost/VFIO device nodes are not active yet"
	}
	return status
}
