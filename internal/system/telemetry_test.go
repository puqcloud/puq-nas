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
