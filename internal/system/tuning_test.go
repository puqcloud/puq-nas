// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectTuningProfile(t *testing.T) {
	const gib = uint64(1024 * 1024 * 1024)
	if got := DetectTuningProfile(4 * gib); got != ProfileCompact {
		t.Fatalf("4 GiB expected %q, got %q", ProfileCompact, got)
	}
	if got := DetectTuningProfile(8 * gib); got != ProfileCompact {
		t.Fatalf("8 GiB expected %q, got %q", ProfileCompact, got)
	}
	if got := DetectTuningProfile(16 * gib); got != ProfileStandard {
		t.Fatalf("16 GiB expected %q, got %q", ProfileStandard, got)
	}
	if got := DetectTuningProfile(64 * gib); got != ProfileHighPerformance {
		t.Fatalf("64 GiB expected %q, got %q", ProfileHighPerformance, got)
	}
}

func TestApplyAndInspectKernelTuningMockedSysfs(t *testing.T) {
	tmp := t.TempDir()
	procSys := filepath.Join(tmp, "proc", "sys")
	sysDir := filepath.Join(tmp, "sys")
	meminfo := filepath.Join(tmp, "meminfo")

	// 16 GiB RAM -> standard profile
	if err := os.WriteFile(meminfo, []byte("MemTotal:       16777216 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeMockFile := func(base, rel, val string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(val), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Required proc/sys files
	for _, rel := range []string{
		"kernel/printk", "kernel/dmesg_restrict", "kernel/kptr_restrict",
		"fs/protected_symlinks", "fs/protected_hardlinks", "net/ipv4/tcp_syncookies",
		"fs/nr_open", "fs/file-max", "fs/aio-max-nr", "fs/leases-enable",
		"fs/inotify/max_user_instances", "fs/inotify/max_user_watches", "fs/inotify/max_queued_events",
		"vm/dirty_background_bytes", "vm/dirty_bytes", "vm/dirty_expire_centisecs",
		"vm/dirty_writeback_centisecs", "vm/swappiness", "vm/vfs_cache_pressure",
		"vm/max_map_count", "vm/min_free_kbytes",
		"net/core/somaxconn", "net/core/netdev_max_backlog", "net/core/netdev_budget",
		"net/core/rmem_default", "net/core/wmem_default", "net/core/optmem_max",
		"net/core/rmem_max", "net/core/wmem_max",
		"net/ipv4/tcp_rmem", "net/ipv4/tcp_wmem",
		"net/core/default_qdisc", "net/ipv4/tcp_congestion_control",
		"net/ipv4/tcp_max_syn_backlog", "net/ipv4/tcp_slow_start_after_idle",
		"net/ipv4/tcp_mtu_probing", "net/ipv4/tcp_fin_timeout", "net/ipv4/tcp_tw_reuse",
		"net/ipv4/tcp_keepalive_time", "net/ipv4/tcp_keepalive_intvl", "net/ipv4/tcp_keepalive_probes",
		"net/ipv4/tcp_window_scaling", "net/ipv4/tcp_sack", "net/ipv4/tcp_moderate_rcvbuf",
		"net/ipv4/ip_local_port_range",
		"net/ipv4/neigh/default/gc_thresh1", "net/ipv4/neigh/default/gc_thresh2", "net/ipv4/neigh/default/gc_thresh3",
		"kernel/pid_max", "kernel/threads-max", "kernel/panic",
	} {
		writeMockFile(procSys, rel, "0\n")
	}
	writeMockFile(procSys, "net/ipv4/tcp_available_congestion_control", "reno cubic bbr\n")
	// Simulate Storage Manager Global Settings "faster" mode already active
	writeMockFile(procSys, "dev/raid/speed_limit_min", "50000\n")
	writeMockFile(procSys, "dev/raid/speed_limit_max", "2000000\n")

	// Mock sysfs THP & MGLRU
	writeMockFile(sysDir, "kernel/mm/transparent_hugepage/enabled", "always [madvise] never\n")
	writeMockFile(sysDir, "kernel/mm/transparent_hugepage/defrag", "always defer [defer+madvise] madvise never\n")
	writeMockFile(sysDir, "kernel/mm/lru_gen/enabled", "0x0007\n")

	// Mock block devices: sda (HDD), sdb (QEMU SSD), md10 (raid6)
	writeMockFile(sysDir, "block/sda/ro", "0\n")
	writeMockFile(sysDir, "block/sda/queue/rotational", "1\n")
	writeMockFile(sysDir, "block/sda/queue/scheduler", "[none] mq-deadline\n")
	writeMockFile(sysDir, "block/sda/queue/read_ahead_kb", "128\n")
	writeMockFile(sysDir, "block/sda/queue/rq_affinity", "1\n")
	writeMockFile(sysDir, "block/sda/queue/nr_requests", "128\n")

	writeMockFile(sysDir, "block/sdb/ro", "0\n")
	writeMockFile(sysDir, "block/sdb/queue/rotational", "0\n")
	writeMockFile(sysDir, "block/sdb/device/vendor", "QEMU    \n")
	writeMockFile(sysDir, "block/sdb/queue/scheduler", "none [mq-deadline]\n")
	writeMockFile(sysDir, "block/sdb/queue/read_ahead_kb", "128\n")
	writeMockFile(sysDir, "block/sdb/queue/rq_affinity", "1\n")

	writeMockFile(sysDir, "block/md10/ro", "0\n")
	writeMockFile(sysDir, "block/md10/md/level", "raid6\n")
	writeMockFile(sysDir, "block/md10/md/group_thread_cnt", "0\n")
	writeMockFile(sysDir, "block/md10/queue/read_ahead_kb", "1024\n")

	opts := TuningOptions{
		ProcSysDir:      procSys,
		SysDir:          sysDir,
		ProcMeminfoPath: meminfo,
		NumCPU:          4,
		ApplyRlimit:     false,
	}

	report := ApplyKernelTuning(opts)
	if report.Profile != ProfileStandard {
		t.Fatalf("expected profile %q, got %q", ProfileStandard, report.Profile)
	}
	if report.ErrorCount != 0 {
		t.Fatalf("unexpected tuning errors: %v", report.Errors)
	}
	if report.MismatchCount != 0 {
		t.Fatalf("unexpected mismatches: %+v", report.Parameters)
	}

	// Verify Storage Manager RAID speed limits were preserved
	raidMin, _ := os.ReadFile(filepath.Join(procSys, "dev/raid/speed_limit_min"))
	if strings.TrimSpace(string(raidMin)) != "50000" {
		t.Fatalf("expected speed_limit_min preserved at 50000, got %q", string(raidMin))
	}

	// Verify BBR and security sysctl preserved
	bbrVal, _ := os.ReadFile(filepath.Join(procSys, "net/ipv4/tcp_congestion_control"))
	if strings.TrimSpace(string(bbrVal)) != "bbr" {
		t.Fatalf("expected bbr, got %q", string(bbrVal))
	}
	secVal, _ := os.ReadFile(filepath.Join(procSys, "kernel/dmesg_restrict"))
	if strings.TrimSpace(string(secVal)) != "1" {
		t.Fatalf("expected dmesg_restrict=1, got %q", string(secVal))
	}

	// Verify block device tuning
	sdaSched, _ := os.ReadFile(filepath.Join(sysDir, "block/sda/queue/scheduler"))
	if strings.TrimSpace(string(sdaSched)) != "mq-deadline" {
		t.Fatalf("expected sda scheduler mq-deadline, got %q", string(sdaSched))
	}
	sdbSched, _ := os.ReadFile(filepath.Join(sysDir, "block/sdb/queue/scheduler"))
	if strings.TrimSpace(string(sdbSched)) != "none" {
		t.Fatalf("expected sdb scheduler none, got %q", string(sdbSched))
	}
	mdThreads, _ := os.ReadFile(filepath.Join(sysDir, "block/md10/md/group_thread_cnt"))
	if strings.TrimSpace(string(mdThreads)) != "4" {
		t.Fatalf("expected md10 group_thread_cnt 4, got %q", string(mdThreads))
	}
	mdRA, _ := os.ReadFile(filepath.Join(sysDir, "block/md10/queue/read_ahead_kb"))
	if strings.TrimSpace(string(mdRA)) != "4096" {
		t.Fatalf("expected md10 read_ahead_kb 4096, got %q", string(mdRA))
	}

	// Simulate kernel rounding vm.min_free_kbytes up (e.g. 67584 >= 65536 on 4 GiB compact)
	if !paramMatches("vm/min_free_kbytes", "65536", "67584") {
		t.Fatalf("expected paramMatches to accept rounded-up min_free_kbytes 67584 >= 65536")
	}

	// Read-only inspect should also pass with 0 mismatches
	inspectRep := InspectKernelTuning(opts)
	if inspectRep.ErrorCount != 0 || inspectRep.MismatchCount != 0 {
		t.Fatalf("inspect errors=%d mismatches=%d", inspectRep.ErrorCount, inspectRep.MismatchCount)
	}
}

func TestTuneNetworkInterfacesAndKVMReadyMocked(t *testing.T) {
	tmp := t.TempDir()
	sysDir := filepath.Join(tmp, "sys")
	devDir := filepath.Join(tmp, "dev")
	cpuinfo := filepath.Join(tmp, "cpuinfo")
	cmdline := filepath.Join(tmp, "cmdline")

	writeMockFile := func(base, rel, val string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(val), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Mock NICs: eth0 (physical/VM NIC) + docker0 + vethabc (must be skipped)
	writeMockFile(sysDir, "class/net/eth0/operstate", "up\n")
	writeMockFile(sysDir, "class/net/eth0/tx_queue_len", "1000\n")
	writeMockFile(sysDir, "class/net/eth0/queues/rx-0/rps_cpus", "0\n")
	writeMockFile(sysDir, "class/net/eth0/queues/rx-0/rps_flow_cnt", "0\n")
	writeMockFile(sysDir, "class/net/docker0/operstate", "up\n")
	writeMockFile(sysDir, "class/net/vethabc/operstate", "up\n")

	// Mock KVM sysfs & /dev nodes
	if err := os.WriteFile(cpuinfo, []byte("processor\t: 0\nflags\t\t: fpu vmx lm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmdline, []byte("intel_iommu=on iommu=pt kvm.ignore_msrs=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeMockFile(devDir, "kvm", "")
	writeMockFile(devDir, "vhost-net", "")
	writeMockFile(devDir, "vfio/vfio", "")
	writeMockFile(sysDir, "module/kvm/parameters/ignore_msrs", "N\n")
	writeMockFile(sysDir, "module/kvm/parameters/report_ignored_msrs", "Y\n")
	writeMockFile(sysDir, "module/kvm_intel/parameters/nested", "Y\n")
	writeMockFile(sysDir, "kernel/mm/ksm/run", "0\n")
	writeMockFile(sysDir, "kernel/mm/ksm/sleep_millisecs", "20\n")
	writeMockFile(sysDir, "kernel/mm/ksm/pages_to_scan", "100\n")

	opts := TuningOptions{
		SysDir:          sysDir,
		DevDir:          devDir,
		ProcCPUInfoPath: cpuinfo,
		ProcCmdlinePath: cmdline,
		NumCPU:          4,
		RunLiveCommands: false,
	}

	nics := TuneNetworkInterfaces(opts)
	if len(nics) != 1 || nics[0].Interface != "eth0" {
		t.Fatalf("expected only eth0 tuned, got %+v", nics)
	}
	if nics[0].TxQueueLen != "2000" {
		t.Fatalf("expected tx_queue_len 2000, got %q", nics[0].TxQueueLen)
	}
	if nics[0].RPSMask != "f" {
		t.Fatalf("expected rps_mask f for 4 CPUs, got %q", nics[0].RPSMask)
	}

	kvm := EnsureKVMReady(opts)
	if kvm.Status != "ready" || kvm.CPUVirtFlag != "vmx" || !kvm.IgnoreMSRs || !kvm.NestedEnabled || !kvm.IOMMUPassthrough {
		t.Fatalf("unexpected KVM status: %+v", kvm)
	}
	if got := strings.TrimSpace(readTextFile(filepath.Join(sysDir, "kernel/mm/ksm/sleep_millisecs"))); got != "200" {
		t.Fatalf("expected ksm sleep_millisecs=200, got %q", got)
	}
}

func TestResolveWritebackParametersAdaptiveAndExplicit(t *testing.T) {
	tmp := t.TempDir()
	sys1G := filepath.Join(tmp, "sys1g")
	if err := os.MkdirAll(filepath.Join(sys1G, "class/net/eth0"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sys1G, "class/net/eth0/operstate"), []byte("up\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sys1G, "class/net/eth0/speed"), []byte("1000\n"), 0o644)

	// Even on 32 GiB RAM (ProfileStandard) or 64 GiB RAM (ProfileHighPerformance), 1GbE adaptive selects smooth (64/256 MiB).
	wb1G := resolveWritebackParameters(ProfileHighPerformance, WritebackAdaptive, sys1G)
	if wb1G.effectiveMode != WritebackSmooth || wb1G.dirtyMaxBytes != 256*1024*1024 || wb1G.dirtyBgBytes != 64*1024*1024 || wb1G.maxNICSpeedMbps != 1000 {
		t.Fatalf("expected 1GbE adaptive -> smooth 64/256 MiB, got %+v", wb1G)
	}

	// Explicit override to throughput on 1GbE honors administrator choice.
	wbExplicit := resolveWritebackParameters(ProfileStandard, WritebackThroughput, sys1G)
	if wbExplicit.effectiveMode != WritebackThroughput || wbExplicit.dirtyMaxBytes != 1024*1024*1024 {
		t.Fatalf("expected explicit throughput -> 1 GiB, got %+v", wbExplicit)
	}

	// 10GbE all-flash on HighPerformance selects throughput (256 MiB / 1 GiB).
	sys10G := filepath.Join(tmp, "sys10g")
	if err := os.MkdirAll(filepath.Join(sys10G, "class/net/eth0"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sys10G, "class/net/eth0/operstate"), []byte("up\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sys10G, "class/net/eth0/speed"), []byte("10000\n"), 0o644)
	if err := os.MkdirAll(filepath.Join(sys10G, "block/nvme0n1/queue"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sys10G, "block/nvme0n1/ro"), []byte("0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sys10G, "block/nvme0n1/queue/rotational"), []byte("0\n"), 0o644)

	wb10G := resolveWritebackParameters(ProfileHighPerformance, WritebackAdaptive, sys10G)
	if wb10G.effectiveMode != WritebackThroughput || wb10G.dirtyMaxBytes != 1024*1024*1024 || wb10G.maxNICSpeedMbps != 10000 {
		t.Fatalf("expected 10GbE flash adaptive -> throughput 1 GiB, got %+v", wb10G)
	}
}

func TestDesiredMaxMapCountAndOverwriteDetection(t *testing.T) {
	if got := DesiredMaxMapCount(ProfileCompact); got != "1048576" {
		t.Fatalf("compact max_map_count expected 1048576, got %q", got)
	}
	if got := DesiredMaxMapCount(ProfileStandard); got != "1048576" {
		t.Fatalf("standard max_map_count expected 1048576, got %q", got)
	}
	if got := DesiredMaxMapCount(ProfileHighPerformance); got != "2097152" {
		t.Fatalf("high_performance max_map_count expected 2097152, got %q", got)
	}

	tmp := t.TempDir()
	procSys := filepath.Join(tmp, "proc", "sys")
	sysDir := filepath.Join(tmp, "sys")
	meminfo := filepath.Join(tmp, "meminfo")
	// 8 GiB -> compact profile
	if err := os.WriteFile(meminfo, []byte("MemTotal:        8388608 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	maxMapPath := filepath.Join(procSys, "vm", "max_map_count")
	if err := os.MkdirAll(filepath.Dir(maxMapPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(maxMapPath, []byte("262144\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := TuningOptions{
		ProcSysDir:      procSys,
		SysDir:          sysDir,
		ProcMeminfoPath: meminfo,
		NumCPU:          4,
		ApplyRlimit:     false,
	}
	applied := ApplyKernelTuning(opts)
	if applied.Profile != ProfileCompact || applied.MismatchCount != 0 {
		t.Fatalf("expected compact profile with 0 mismatches, got profile=%s mismatches=%d", applied.Profile, applied.MismatchCount)
	}
	gotVal, _ := os.ReadFile(maxMapPath)
	if strings.TrimSpace(string(gotVal)) != "1048576" {
		t.Fatalf("expected vm/max_map_count=1048576, got %q", string(gotVal))
	}

	// Simulate external overwrite after boot tuning and verify InspectKernelTuning reports overwrite_source.
	if err := os.WriteFile(maxMapPath, []byte("65530\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inspected := InspectKernelTuning(opts)
	if inspected.MismatchCount != 1 {
		t.Fatalf("expected 1 mismatch after external overwrite, got %d", inspected.MismatchCount)
	}
	var found *TunedParamResult
	for i := range inspected.Parameters {
		if strings.HasSuffix(inspected.Parameters[i].Path, "vm/max_map_count") {
			found = &inspected.Parameters[i]
			break
		}
	}
	if found == nil || found.OverwriteSource == "" {
		t.Fatalf("expected overwrite_source on mismatched max_map_count, got %+v", found)
	}

	// Reapply restores 1048576 cleanly.
	reapplied := ApplyKernelTuning(opts)
	if reapplied.MismatchCount != 0 {
		t.Fatalf("expected 0 mismatches after reapply, got %d", reapplied.MismatchCount)
	}
}
