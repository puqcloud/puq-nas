// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/hwclaim"
)

// ErrReservedHostMemoryExceeded indicates starting a VM would breach ReservedHostMemoryMB.
var ErrReservedHostMemoryExceeded = errors.New("reserved host memory threshold exceeded")

// ReadMemAvailableMB reads MemAvailable (in MiB) from procMeminfoPath (defaults to /proc/meminfo).
func ReadMemAvailableMB(procMeminfoPath string) (totalMB, availMB uint64, err error) {
	if procMeminfoPath == "" {
		procMeminfoPath = "/proc/meminfo"
	}
	raw, err := os.ReadFile(procMeminfoPath)
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, perr := strconv.ParseUint(fields[1], 10, 64)
		if perr != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalMB = kb / 1024
		case "MemAvailable:":
			availMB = kb / 1024
		}
	}
	return totalMB, availMB, nil
}

// CheckReservedHostMemory verifies that launching a VM with vmMemoryMB leaves at least reservedMB free on the host.
func CheckReservedHostMemory(vmName string, vmMemoryMB, reservedMB int, procMeminfoPath string) error {
	if reservedMB <= 0 {
		return nil
	}
	_, availMB, err := ReadMemAvailableMB(procMeminfoPath)
	if err != nil || availMB == 0 {
		return nil
	}
	if int(availMB)-vmMemoryMB < reservedMB {
		freeAfter := int(availMB) - vmMemoryMB
		if freeAfter < 0 {
			freeAfter = 0
		}
		return fmt.Errorf(
			"%w: Cannot start virtual machine %q: starting this VM requires %d MB of RAM and would leave %d MB free on the host, below the Reserved Host Memory threshold (%d MB). You can change this setting in Virtual Machine Manager → Settings → General → Reserved Host Memory",
			ErrReservedHostMemoryExceeded, vmName, vmMemoryMB, freeAfter, reservedMB,
		)
	}
	return nil
}

func readIOMMUGroupForBDF(sysRoot, bdf string) string {
	link, err := os.Readlink(filepath.Join(sysRoot, "bus/pci/devices", bdf, "iommu_group"))
	if err != nil {
		return ""
	}
	return filepath.Base(link)
}

func buildVMHardwareClaims(cfg *VMConfig, sysRoot string) []hwclaim.Claim {
	ownerID := "vm:" + cfg.UUID
	var claims []hwclaim.Claim
	for _, pci := range cfg.Hardware.PCIDevices {
		grp := readIOMMUGroupForBDF(sysRoot, pci.BDF)
		claims = append(claims, hwclaim.Claim{
			DeviceKey:    "pci:" + pci.BDF,
			Kind:         "pci",
			OwnerService: "vm",
			OwnerID:      ownerID,
			OwnerLabel:   cfg.Name,
			IOMMUGroup:   grp,
		})
	}
	for _, u := range cfg.Hardware.USBDevices {
		key := "usb:" + u.VendorProduct
		if u.Mode == "port" && u.HostBusPort != "" {
			key = "usb:port:" + u.HostBusPort
		}
		claims = append(claims, hwclaim.Claim{
			DeviceKey:    key,
			Kind:         "usb",
			OwnerService: "vm",
			OwnerID:      ownerID,
			OwnerLabel:   cfg.Name,
		})
	}
	return claims
}

// bindVFIOForDevice unbinds any host driver from bdf and binds vfio-pci.
func bindVFIOForDevice(sysRoot, bdf string) error {
	devDir := filepath.Join(sysRoot, "bus/pci/devices", bdf)
	if _, err := os.Stat(devDir); err != nil {
		return fmt.Errorf("PCI device %s not found: %w", bdf, err)
	}
	drvLink, err := os.Readlink(filepath.Join(devDir, "driver"))
	if err == nil {
		curDrv := filepath.Base(drvLink)
		if curDrv == "vfio-pci" {
			return nil
		}
		_ = os.WriteFile(filepath.Join(devDir, "driver/unbind"), []byte(bdf), 0o200)
	}
	if err := os.WriteFile(filepath.Join(devDir, "driver_override"), []byte("vfio-pci\n"), 0o644); err != nil {
		return fmt.Errorf("set driver_override on %s: %w", bdf, err)
	}
	if err := os.WriteFile(filepath.Join(sysRoot, "bus/pci/drivers_probe"), []byte(bdf), 0o200); err != nil {
		return fmt.Errorf("probe vfio-pci for %s: %w", bdf, err)
	}
	return nil
}

func releaseVFIOForDevice(sysRoot, bdf string) {
	devDir := filepath.Join(sysRoot, "bus/pci/devices", bdf)
	_ = os.WriteFile(filepath.Join(devDir, "driver_override"), []byte("\n"), 0o644)
}
