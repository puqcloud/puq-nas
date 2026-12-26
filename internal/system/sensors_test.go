// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSensorCollectorHwmonAndStandbyDiskAndIPMI(t *testing.T) {
	tmp := t.TempDir()
	sysRoot := filepath.Join(tmp, "sys")
	devRoot := filepath.Join(tmp, "dev")

	// Create coretemp hwmon
	hw0 := filepath.Join(sysRoot, "class", "hwmon", "hwmon0")
	if err := os.MkdirAll(hw0, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(hw0, "name"), []byte("coretemp\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw0, "temp1_label"), []byte("Package id 0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw0, "temp1_input"), []byte("54000\n"), 0o644)

	// Create nct6775 fan + pwm + acpi_power_meter
	hw1 := filepath.Join(sysRoot, "class", "hwmon", "hwmon1")
	_ = os.MkdirAll(hw1, 0o755)
	_ = os.WriteFile(filepath.Join(hw1, "name"), []byte("nct6775\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw1, "fan1_label"), []byte("Chassis Fan 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw1, "fan1_input"), []byte("1120\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw1, "pwm1"), []byte("128\n"), 0o644)

	hw2 := filepath.Join(sysRoot, "class", "hwmon", "hwmon2")
	_ = os.MkdirAll(hw2, 0o755)
	_ = os.WriteFile(filepath.Join(hw2, "name"), []byte("acpi_power_meter\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hw2, "power1_average"), []byte("142500000\n"), 0o644)

	// Create /dev/ipmi0 and /dev/disk/by-id
	_ = os.MkdirAll(filepath.Join(devRoot, "disk", "by-id"), 0o755)
	_ = os.WriteFile(filepath.Join(devRoot, "ipmi0"), []byte{}, 0o600)
	_ = os.Symlink("../../sda", filepath.Join(devRoot, "disk", "by-id", "scsi-35000c50058995c3f"))
	_ = os.Symlink("../../sdb", filepath.Join(devRoot, "disk", "by-id", "ata-TOSHIBA_HDWG11A_12345"))

	// sda has sysfs drivetemp (no wake); sdb is in STANDBY (exit 2)
	drivetempDir := filepath.Join(sysRoot, "block", "sda", "device", "hwmon", "hwmon9")
	_ = os.MkdirAll(drivetempDir, 0o755)
	_ = os.WriteFile(filepath.Join(drivetempDir, "temp1_input"), []byte("38000\n"), 0o644)

	col := NewSensorCollector(SensorCollectorOptions{
		SysRoot:          sysRoot,
		DevRoot:          devRoot,
		DiskPollInterval: time.Minute,
		DiskDiscoverer: func() []DiskInfo {
			return []DiskInfo{
				{Name: "sda", DevPath: "/dev/sda", BusType: "SAS", Model: "ST4000NM0023", DiskUUID: "uuid-sda"},
				{Name: "sdb", DevPath: "/dev/sdb", BusType: "SATA", Model: "TOSHIBA", DiskUUID: "uuid-sdb"},
			}
		},
		SmartctlRunner: func(_ context.Context, devPath string) (string, int, error) {
			if devPath == "/dev/sdb" {
				return "Device is in STANDBY mode, exit(2)", 2, nil
			}
			return "", 0, nil
		},
		IPMIRunner: func(_ context.Context, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "sdr" && args[1] == "elist" {
				return "Inlet Temp | 04h | ok | 7.1 | 24 degrees C\nFan1 RPM | 30h | ok | 7.1 | 1080 RPM\n", nil
			}
			if len(args) >= 2 && args[0] == "mc" && args[1] == "info" {
				return "Device ID : 32\nFirmware Revision : 2.65\nManufacturer Name : Dell Inc.\nProduct Name : PowerEdge T320\n", nil
			}
			if len(args) >= 2 && args[0] == "lan" && args[1] == "print" {
				return "IP Address : 192.168.131.50\n", nil
			}
			return "", nil
		},
	})

	snap := col.Collect(context.Background(), true, "Zone Controller", true)
	if !snap.IPMIAvailable || snap.BMC == nil || snap.BMC.ProductName != "PowerEdge T320" {
		t.Fatalf("expected BMC info populated, got available=%v bmc=%+v", snap.IPMIAvailable, snap.BMC)
	}
	if snap.Summary.CPUTempC == nil || *snap.Summary.CPUTempC != 54.0 {
		t.Fatalf("expected CPU temp 54.0, got %v", snap.Summary.CPUTempC)
	}
	if snap.Summary.MaxDriveTempC == nil || *snap.Summary.MaxDriveTempC != 38.0 {
		t.Fatalf("expected MaxDriveTempC 38.0 (ignoring standby sdb), got %v", snap.Summary.MaxDriveTempC)
	}
	if snap.Summary.TotalPowerW == nil || *snap.Summary.TotalPowerW != 142.5 {
		t.Fatalf("expected TotalPowerW 142.5, got %v", snap.Summary.TotalPowerW)
	}
	if snap.Summary.InletTempC == nil || *snap.Summary.InletTempC != 24.0 {
		t.Fatalf("expected InletTempC 24.0, got %v", snap.Summary.InletTempC)
	}

	var foundStandby bool
	for _, r := range snap.Temperatures {
		if r.DevName == "sdb" {
			foundStandby = true
			if !r.Standby || r.Status != "standby" || r.DiskID != "by-id:ata-TOSHIBA_HDWG11A_12345" {
				t.Fatalf("unexpected standby disk reading: %+v", r)
			}
		}
	}
	if !foundStandby {
		t.Fatalf("expected standby disk sdb in temperatures list")
	}
	if len(snap.History["hwmon:coretemp:temp1"]) != 1 {
		t.Fatalf("expected 1 history point for coretemp")
	}
}
