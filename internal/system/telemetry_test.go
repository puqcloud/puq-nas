// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCPUClockMHz(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "cpuinfo")
	if err := os.WriteFile(p, []byte("processor\t: 0\ncpu MHz\t\t: 3499.998\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := parseCPUClockMHz(p)
	if got != 3500.0 {
		t.Fatalf("expected 3500.0, got %v", got)
	}
}

func TestParseDNSServers(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "resolv.conf")
	content := "# generated\nnameserver 1.1.1.1\nnameserver 8.8.8.8\nnameserver 1.1.1.1\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	got := parseDNSServers(p)
	if len(got) != 2 || got[0] != "1.1.1.1" || got[1] != "8.8.8.8" {
		t.Fatalf("unexpected DNS servers: %#v", got)
	}
}

func TestFormatThermalStatus(t *testing.T) {
	if formatThermalStatus(45) != "Normal" {
		t.Fatalf("expected Normal for 45C")
	}
	if formatThermalStatus(78) != "Warning" {
		t.Fatalf("expected Warning for 78C")
	}
	if formatThermalStatus(92) != "Critical" {
		t.Fatalf("expected Critical for 92C")
	}
}

func TestReadUSBDevices(t *testing.T) {
	tmp := t.TempDir()
	// Root hub should be skipped
	if err := os.MkdirAll(filepath.Join(tmp, "usb1"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Interface entry should be skipped
	if err := os.MkdirAll(filepath.Join(tmp, "1-1:1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Valid USB device
	devDir := filepath.Join(tmp, "1-2")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(devDir, "idVendor"), []byte("0781\n"), 0o644)
	_ = os.WriteFile(filepath.Join(devDir, "idProduct"), []byte("5583\n"), 0o644)
	_ = os.WriteFile(filepath.Join(devDir, "manufacturer"), []byte("SanDisk\n"), 0o644)
	_ = os.WriteFile(filepath.Join(devDir, "product"), []byte("Ultra Fit\n"), 0o644)

	devs := readUSBDevices(tmp)
	if len(devs) != 1 {
		t.Fatalf("expected 1 USB device, got %d", len(devs))
	}
	if devs[0].VendorID != "0781" || devs[0].Product != "Ultra Fit" {
		t.Fatalf("unexpected USB device: %#v", devs[0])
	}
}

func TestCollectSystemInfoSanity(t *testing.T) {
	info := CollectSystemInfo()
	if info.ThermalStatus == "" {
		t.Fatalf("expected non-empty ThermalStatus")
	}
	if info.FanSpeedMode == "" {
		t.Fatalf("expected non-empty FanSpeedMode")
	}
	if len(info.Services) == 0 {
		t.Fatalf("expected non-empty Services")
	}
}

func TestParseDiskStatsAndComputeDiskRates(t *testing.T) {
	prevText := "   8       0 sda 100 0 2000 0 50 0 1000 0 0 500 0\n" +
		" 253       2 dm-2 40 0 800 0 20 0 400 0 0 200 0\n"
	curText := "   8       0 sda 200 0 4000 0 100 0 2000 0 0 1000 0\n" +
		" 253       2 dm-2 140 0 2800 0 70 0 1400 0 0 450 0\n"

	prev := parseDiskStatsText(prevText)
	cur := parseDiskStatsText(curText)
	rates := computeDiskRates(prev, cur, 1.0)
	if len(rates) != 2 {
		t.Fatalf("expected 2 disk rates, got %d", len(rates))
	}
	var foundDM bool
	for _, r := range rates {
		if r.Name == "dm-2" {
			foundDM = true
			if r.ReadIOPS != 100 || r.WriteIOPS != 50 {
				t.Fatalf("dm-2 IOPS = (%v, %v), want (100, 50)", r.ReadIOPS, r.WriteIOPS)
			}
			if r.UtilPercent != 25 {
				t.Fatalf("dm-2 UtilPercent = %v, want 25", r.UtilPercent)
			}
		}
	}
	if !foundDM {
		t.Fatalf("expected dm-2 in rates: %+v", rates)
	}
}

func TestResolveDMVolumeMap(t *testing.T) {
	tmp := t.TempDir()
	devDir := filepath.Join(tmp, "dev")
	mapperDir := filepath.Join(devDir, "mapper")
	if err := os.MkdirAll(mapperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dmPath := filepath.Join(devDir, "dm-2")
	if err := os.WriteFile(dmPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../dm-2", filepath.Join(mapperDir, "puqvol_v40679439")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../dm-9", filepath.Join(mapperDir, "other-lv")); err != nil {
		t.Fatal(err)
	}

	got := resolveDMVolumeMap(mapperDir)
	info, ok := got["dm-2"]
	if !ok {
		t.Fatalf("expected dm-2 in map, got %+v", got)
	}
	if info.volumeID != "v40679439" || info.mapperName != "puqvol_v40679439" {
		t.Fatalf("unexpected dm-2 info: %+v", info)
	}
	if _, exists := got["dm-9"]; exists {
		t.Fatalf("unexpected non-puqvol mapping in %+v", got)
	}
}

const testNFSdStats = `rc 10 2 0
fh 3 0 0 0 0
io 1048576 524288
th 8 2 0.000 0.000
ra 0 0 0 0 0 0 0 0 0 0 0 0
net 100 10 80 20
rpc 1200 1 0 1 0
proc3 22 1 30 2 40 50 1 60 70 5 6 0 0 7 8 9 10 11 12 13 14 15 16
proc4 2 3 4
proc4ops 71 0 0 0 0 20 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 25 0 0 0 0 0 0 0 0 0 0 0 26 0
`

func TestParseNFSdStatsText(t *testing.T) {
	c := parseNFSdStatsText(testNFSdStats)
	if c.rpcCalls != 1200 {
		t.Fatalf("rpcCalls = %d, want 1200", c.rpcCalls)
	}
	if c.readBytes != 1048576 || c.writeBytes != 524288 {
		t.Fatalf("io bytes = (%d, %d)", c.readBytes, c.writeBytes)
	}
	if c.threadsTotal != 8 || c.threadsBusy != 2 {
		t.Fatalf("threads = (%d, %d), want (8, 2)", c.threadsBusy, c.threadsTotal)
	}
	if c.ops["getattr"] != 30 || c.ops["lookup"] != 40 || c.ops["access"] != 50 {
		t.Fatalf("unexpected NFSv3 ops: %+v", c.ops)
	}
	if c.ops["read"] != 60+25 {
		t.Fatalf("expected NFSv3 + NFSv4 read aggregation, got %d", c.ops["read"])
	}
	if c.ops["write"] != 70+26 {
		t.Fatalf("expected NFSv3 + NFSv4 write aggregation, got %d", c.ops["write"])
	}
	if c.ops["close"] != 20 {
		t.Fatalf("expected NFSv4 close=20, got %d", c.ops["close"])
	}
}

func TestComputeNFSMonitoringDeltasAndResets(t *testing.T) {
	prev := parseNFSdStatsText(testNFSdStats)
	// Advance counters by 2 seconds worth of activity.
	next := prev
	next.ops = make(map[string]uint64, len(prev.ops))
	for k, v := range prev.ops {
		next.ops[k] = v
	}
	next.rpcCalls += 200
	next.readBytes += 4096 * 2
	next.writeBytes += 1024 * 2
	next.ops["read"] += 40
	next.ops["write"] += 20
	next.ops["getattr"] += 40

	mon := computeNFSMonitoring(prev, next, 2.0, true, []NFSExport{{Path: "/export/test", Clients: "*", Enabled: true}})
	if !mon.Available || !mon.Running || !mon.Enabled {
		t.Fatalf("expected available running monitoring: %+v", mon)
	}
	if mon.RPCCallsSec != 100 || mon.ReadBytesSec != 4096 || mon.WriteBytesSec != 1024 {
		t.Fatalf("unexpected rates: %+v", mon)
	}
	if mon.ReadOpsSec != 20 || mon.WriteOpsSec != 10 {
		t.Fatalf("unexpected IOPS: read=%v write=%v", mon.ReadOpsSec, mon.WriteOpsSec)
	}
	if len(mon.Operations) != 3 || mon.Operations[0].Name != "getattr" && mon.Operations[0].Name != "read" {
		t.Fatalf("unexpected operations: %+v", mon.Operations)
	}
	var pct float64
	for _, op := range mon.Operations {
		pct += op.Percent
	}
	if pct < 99 || pct > 101 {
		t.Fatalf("operation percentages should total 100, got %v", pct)
	}

	// First sample must report zero rates, not cumulative spikes.
	first := computeNFSMonitoring(nfsdCounters{}, prev, 2.0, false, nil)
	if first.RPCCallsSec != 0 || first.ReadBytesSec != 0 || len(first.Operations) != 0 {
		t.Fatalf("first sample should have zero rates: %+v", first)
	}
	if first.Exports == nil {
		t.Fatal("exports should be an empty slice, not nil")
	}

	// Counter reset (nfsd restart) must not produce negative or huge spikes.
	cur := prev
	cur.rpcCalls = 50
	cur.readBytes = 100
	cur.writeBytes = 50
	cur.ops = map[string]uint64{"read": 3, "write": 2}
	reset := computeNFSMonitoring(prev, cur, 1.0, true, nil)
	if reset.RPCCallsSec != 0 || reset.ReadBytesSec != 0 || reset.WriteBytesSec != 0 {
		t.Fatalf("reset counters should yield zero rates: %+v", reset)
	}
	if reset.ReadOpsSec != 0 || reset.WriteOpsSec != 0 {
		t.Fatalf("reset op counters should yield zero IOPS: %+v", reset)
	}
}

func TestReadNFSExports(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "exports")
	content := "# Managed by PUQ-NAS File Services\n/export/Media *(rw,sync) 192.168.1.0/24(ro)\n/export/Empty\n\n/export/Test 10.0.0.5(rw,sync,no_subtree_check)\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	exports := readNFSExports(p)
	if len(exports) != 3 {
		t.Fatalf("expected 3 exports, got %+v", exports)
	}
	if exports[0].Path != "/export/Media" || !exports[0].Enabled || exports[0].Clients != "*(rw,sync) 192.168.1.0/24(ro)" {
		t.Fatalf("unexpected export 0: %+v", exports[0])
	}
	if exports[1].Path != "/export/Empty" || exports[1].Enabled {
		t.Fatalf("export without clients should be disabled: %+v", exports[1])
	}
	if exports[2].Path != "/export/Test" || exports[2].Clients != "10.0.0.5(rw,sync,no_subtree_check)" {
		t.Fatalf("unexpected export 2: %+v", exports[2])
	}
	missing := readNFSExports(filepath.Join(tmp, "missing"))
	if missing == nil || len(missing) != 0 {
		t.Fatalf("missing exports file should return empty slice: %#v", missing)
	}
}
