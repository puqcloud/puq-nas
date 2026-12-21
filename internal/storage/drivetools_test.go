// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"math"
	"testing"

	"github.com/puqcloud/puq-nas/internal/system"
)

func TestParseFIOBenchmark(t *testing.T) {
	sample := `{
	  "jobs": [{
	    "read":  {"iops": 1200.5, "bw_bytes": 125829120, "clat_ns": {"mean": 500000}},
	    "write": {"iops": 640.0,  "bw_bytes": 67108864,  "clat_ns": {"mean": 1500000}}
	  }]
	}`
	res := &BenchmarkRunResult{}
	if err := parseFIOBenchmark(sample, res); err != nil {
		t.Fatalf("parseFIOBenchmark: %v", err)
	}
	if res.Read.IOPS != 1200.5 || math.Abs(res.Read.ThroughputMBps-120) > 0.001 || math.Abs(res.Read.LatencyMs-0.5) > 0.001 {
		t.Fatalf("unexpected read metrics: %+v", res)
	}
	if res.Write.IOPS != 640 || math.Abs(res.Write.ThroughputMBps-64) > 0.001 || math.Abs(res.Write.LatencyMs-1.5) > 0.001 {
		t.Fatalf("unexpected write metrics: %+v", res)
	}
}

func TestParseFIOBenchmarkRejectsEmptyJobs(t *testing.T) {
	if err := parseFIOBenchmark(`{"jobs":[]}`, &BenchmarkRunResult{}); err == nil {
		t.Fatal("expected empty jobs to fail")
	}
}

func TestDriveSafetyHelpers(t *testing.T) {
	cfg := PoolsConfig{
		Pools:     []PoolRecord{{ID: "p1", Name: "Pool 1", Disks: []string{"/dev/sda"}}},
		HotSpares: []HotSpareRecord{{DiskDev: "/dev/sdb", PoolID: "p1"}},
	}
	if p := poolForDisk(cfg, "/dev/sda"); p == nil || p.ID != "p1" {
		t.Fatalf("expected /dev/sda to belong to p1, got %+v", p)
	}
	if p := poolForDisk(cfg, "/dev/sdc"); p != nil {
		t.Fatalf("expected /dev/sdc to be free, got %+v", p)
	}
	if hs := hotSpareForDisk(cfg, "/dev/sdb"); hs == nil {
		t.Fatal("expected /dev/sdb to be a hot spare")
	}
	arrays := []system.MDArrayInfo{{Name: "md10", Members: []string{"sda3[0]", "sdb3[1]"}}}
	if !diskInDataArray(arrays, "/dev/sda") {
		t.Fatal("expected /dev/sda to be in data array")
	}
	if diskInDataArray(arrays, "/dev/sdc") {
		t.Fatal("expected /dev/sdc not to be in data array")
	}
}

func TestDriveBenchmarkKeyAndSystemRAID(t *testing.T) {
	if got := driveBenchmarkKey(&system.DiskInfo{Name: "sda", DiskUUID: "part-uuid-1", Serial: "SN1", ByPath: "pci-1"}); got != "uuid:part-uuid-1" {
		t.Fatalf("expected DiskUUID key, got %q", got)
	}
	if got := driveBenchmarkKey(&system.DiskInfo{Name: "sda", Serial: "SN1", ByPath: "pci-1"}); got != "serial:SN1" {
		t.Fatalf("unexpected serial key: %q", got)
	}
	if got := driveBenchmarkKey(&system.DiskInfo{Name: "sda", ByPath: "pci-1"}); got != "path:pci-1" {
		t.Fatalf("unexpected path key: %q", got)
	}
	if got := driveBenchmarkKey(&system.DiskInfo{Name: "sda"}); got != "name:sda" {
		t.Fatalf("unexpected name key: %q", got)
	}
	arrays := []system.MDArrayInfo{{Name: "md0", Members: []string{"sda1[0]", "sdb1[1]"}}}
	if !diskInSystemRAID(arrays, "/dev/sda") || diskInDataArray(arrays, "/dev/sda") || diskInSystemRAID(arrays, "/dev/sdc") {
		t.Fatal("unexpected system RAID membership")
	}
}

func TestParseGPTFreeBytes(t *testing.T) {
	out := "Total free space is 16777149 sectors (8.0 GiB)\n"
	got, err := parseGPTFreeBytes(out)
	if err != nil {
		t.Fatalf("parseGPTFreeBytes: %v", err)
	}
	if want := uint64(16777149 * 512); got != want {
		t.Fatalf("got %d, want %d", got, want)
	}
	got4k, err := parseGPTFreeBytesWithBlockSize(out, 4096)
	if err != nil {
		t.Fatalf("parseGPTFreeBytesWithBlockSize(4096): %v", err)
	}
	if want4k := uint64(16777149 * 4096); got4k != want4k {
		t.Fatalf("4Kn got %d, want %d", got4k, want4k)
	}
}

func TestIsDiskBusyEx(t *testing.T) {
	m := NewManager(nil)
	m.benchmarkJobs["uuid-sdd"] = &DriveBenchmarkJob{
		ID:     "bench-1",
		DiskID: "uuid-sdd",
		Device: "/dev/sdd",
		Status: benchmarkStatusRunning,
	}
	if op, busy := m.isDiskBusy(PoolsConfig{}, "/dev/sdd", "uuid-sdd"); !busy || op != "Drive Benchmark" {
		t.Fatalf("expected Drive Benchmark busy, got busy=%v op=%q", busy, op)
	}
	if _, busy := m.isDiskBusyEx(PoolsConfig{}, "/dev/sdd", "uuid-sdd", true); busy {
		t.Fatal("expected ignoreBenchmark=true to allow running benchmark itself")
	}
	m.setActiveErase("/dev/sdd", true)
	if op, busy := m.isDiskBusyEx(PoolsConfig{}, "/dev/sdd", "uuid-sdd", true); !busy || op != "Secure Erase" {
		t.Fatalf("expected Secure Erase to still block with ignoreBenchmark=true, got busy=%v op=%q", busy, op)
	}
}
