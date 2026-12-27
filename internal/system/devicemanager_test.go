// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makeTestSymlink(t *testing.T, target, linkPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", linkPath, err)
	}
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("symlink %s -> %s: %v", linkPath, target, err)
	}
}

func TestDeviceCollectorSyntheticSysfs(t *testing.T) {
	root := t.TempDir()
	sysRoot := filepath.Join(root, "sys")
	procRoot := filepath.Join(root, "proc")
	devRoot := filepath.Join(root, "dev")

	// 1. procfs fixtures
	writeTestFile(t, filepath.Join(procRoot, "sys/kernel/osrelease"), "6.12.117+deb13-amd64\n")
	writeTestFile(t, filepath.Join(procRoot, "cpuinfo"), "processor\t: 0\nmodel name\t: Test EPYC 7313P\ncpu MHz\t\t: 3000.000\n\nprocessor\t: 1\nmodel name\t: Test EPYC 7313P\n")
	writeTestFile(t, filepath.Join(procRoot, "meminfo"), "MemTotal:        8388608 kB\nMemAvailable:    6291456 kB\nSwapTotal:       2097152 kB\nSwapFree:        2097152 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "modules"), "ahci 49152 1 - Live 0xffffffffc0000000\nigb 270336 0 - Live 0xffffffffc0100000\nusb_storage 81920 1 - Live 0xffffffffc0200000\n")

	// 2. DMI fixtures
	writeTestFile(t, filepath.Join(sysRoot, "class/dmi/id/sys_vendor"), "PUQ Software\n")
	writeTestFile(t, filepath.Join(sysRoot, "class/dmi/id/product_name"), "PUQ-NAS X4\n")
	writeTestFile(t, filepath.Join(sysRoot, "class/dmi/id/board_vendor"), "ASRockRack\n")
	writeTestFile(t, filepath.Join(sysRoot, "class/dmi/id/board_name"), "EPYC-TEST\n")
	writeTestFile(t, filepath.Join(sysRoot, "class/dmi/id/bios_version"), "P1.20\n")

	// 3. pci.ids and usb.ids
	pciIDs := filepath.Join(root, "pci.ids")
	writeTestFile(t, pciIDs, strings.Join([]string{
		"10de  NVIDIA Corporation",
		"\t2684  AD102 [GeForce RTX 4090]",
		"8086  Intel Corporation",
		"\t1533  I210 Gigabit Network Connection",
		"\t1d02  C600/X79 series chipset 6-Port SATA AHCI Controller",
		"\t1237  440FX - 82441FX PMC [Natoma]",
		"C 01  Mass storage controller",
		"\t06  SATA controller",
		"C 02  Network controller",
		"\t00  Ethernet controller",
		"C 03  Display controller",
		"\t00  VGA compatible controller",
		"C 06  Bridge",
		"\t00  Host bridge",
	}, "\n")+"\n")

	usbIDs := filepath.Join(root, "usb.ids")
	writeTestFile(t, usbIDs, strings.Join([]string{
		"0781  SanDisk Corp.",
		"\t5581  Ultra",
		"046d  Logitech, Inc.",
		"\tc52b  Unifying Receiver",
	}, "\n")+"\n")

	// 4. Kernel modules & drivers
	ahciDrvDir := filepath.Join(sysRoot, "bus/pci/drivers/ahci")
	igbDrvDir := filepath.Join(sysRoot, "bus/pci/drivers/igb")
	usbStorDrvDir := filepath.Join(sysRoot, "bus/usb/drivers/usb-storage")
	ahciModDir := filepath.Join(sysRoot, "module/ahci")
	writeTestFile(t, filepath.Join(ahciModDir, "version"), "3.0\n")
	writeTestFile(t, filepath.Join(ahciModDir, "srcversion"), "ABC123DEF456\n")
	writeTestFile(t, filepath.Join(ahciModDir, "parameters/mobile_lpm_policy"), "3\n")
	writeTestFile(t, filepath.Join(ahciModDir, "parameters/secret_token"), "should-be-filtered\n")
	makeTestSymlink(t, ahciModDir, filepath.Join(ahciDrvDir, "module"))

	igbModDir := filepath.Join(sysRoot, "module/igb")
	writeTestFile(t, filepath.Join(igbModDir, "version"), "5.15.0\n")
	makeTestSymlink(t, igbModDir, filepath.Join(igbDrvDir, "module"))

	usbStorModDir := filepath.Join(sysRoot, "module/usb_storage")
	writeTestFile(t, filepath.Join(usbStorModDir, "version"), "1.0\n")
	makeTestSymlink(t, usbStorModDir, filepath.Join(usbStorDrvDir, "module"))

	// 5. PCI devices
	// 5a. Host bridge (unbound, passive -> MUST NOT be a problem)
	hbDir := filepath.Join(sysRoot, "bus/pci/devices/0000:00:00.0")
	writeTestFile(t, filepath.Join(hbDir, "vendor"), "0x8086\n")
	writeTestFile(t, filepath.Join(hbDir, "device"), "0x1237\n")
	writeTestFile(t, filepath.Join(hbDir, "class"), "0x060000\n")
	writeTestFile(t, filepath.Join(hbDir, "enable"), "1\n")

	// 5b. AHCI Storage Controller (bound to ahci)
	sataDir := filepath.Join(sysRoot, "bus/pci/devices/0000:00:1f.2")
	writeTestFile(t, filepath.Join(sataDir, "vendor"), "0x8086\n")
	writeTestFile(t, filepath.Join(sataDir, "device"), "0x1d02\n")
	writeTestFile(t, filepath.Join(sataDir, "class"), "0x010601\n")
	writeTestFile(t, filepath.Join(sataDir, "irq"), "24\n")
	writeTestFile(t, filepath.Join(sataDir, "numa_node"), "0\n")
	writeTestFile(t, filepath.Join(sataDir, "resource"), "0x00000000f0000000 0x00000000f00007ff 0x0000000000040200\n")
	makeTestSymlink(t, ahciDrvDir, filepath.Join(sataDir, "driver"))

	// 5c. Bound NIC -> linked to /sys/class/net/eth0
	nic1Dir := filepath.Join(sysRoot, "bus/pci/devices/0000:02:00.0")
	writeTestFile(t, filepath.Join(nic1Dir, "vendor"), "0x8086\n")
	writeTestFile(t, filepath.Join(nic1Dir, "device"), "0x1533\n")
	writeTestFile(t, filepath.Join(nic1Dir, "class"), "0x020000\n")
	makeTestSymlink(t, igbDrvDir, filepath.Join(nic1Dir, "driver"))

	eth0Dir := filepath.Join(sysRoot, "class/net/eth0")
	writeTestFile(t, filepath.Join(eth0Dir, "operstate"), "up\n")
	writeTestFile(t, filepath.Join(eth0Dir, "address"), "52:54:00:12:34:56\n")
	writeTestFile(t, filepath.Join(eth0Dir, "mtu"), "1500\n")
	writeTestFile(t, filepath.Join(eth0Dir, "speed"), "1000\n")
	makeTestSymlink(t, nic1Dir, filepath.Join(eth0Dir, "device"))

	// 5d. Unbound 2nd NIC (no netdev -> should appear as problem in network_adapters)
	nic2Dir := filepath.Join(sysRoot, "bus/pci/devices/0000:03:00.0")
	writeTestFile(t, filepath.Join(nic2Dir, "vendor"), "0x8086\n")
	writeTestFile(t, filepath.Join(nic2Dir, "device"), "0x1533\n")
	writeTestFile(t, filepath.Join(nic2Dir, "class"), "0x020000\n")
	writeTestFile(t, filepath.Join(nic2Dir, "enable"), "1\n")

	// 5e. Unbound GPU (10de:2684 -> should appear as problem in display_gpu)
	gpuDir := filepath.Join(sysRoot, "bus/pci/devices/0000:04:00.0")
	writeTestFile(t, filepath.Join(gpuDir, "vendor"), "0x10de\n")
	writeTestFile(t, filepath.Join(gpuDir, "device"), "0x2684\n")
	writeTestFile(t, filepath.Join(gpuDir, "class"), "0x030000\n")
	writeTestFile(t, filepath.Join(gpuDir, "modalias"), "pci:v000010DEd00002684sv00000000sd00000000bc03sc00i00\n")
	writeTestFile(t, filepath.Join(gpuDir, "enable"), "1\n")

	// 6. USB devices
	// 6a. Composite USB with interface 1-1:1.0 bound to usb-storage
	usb1Dir := filepath.Join(sysRoot, "bus/usb/devices/1-1")
	writeTestFile(t, filepath.Join(usb1Dir, "idVendor"), "0781\n")
	writeTestFile(t, filepath.Join(usb1Dir, "idProduct"), "5581\n")
	writeTestFile(t, filepath.Join(usb1Dir, "speed"), "5000\n")
	writeTestFile(t, filepath.Join(usb1Dir, "version"), "3.00\n")
	writeTestFile(t, filepath.Join(usb1Dir, "authorized"), "1\n")
	makeTestSymlink(t, usbStorDrvDir, filepath.Join(sysRoot, "bus/usb/devices/1-1:1.0/driver"))

	// 6b. Unbound USB device 1-2
	usb2Dir := filepath.Join(sysRoot, "bus/usb/devices/1-2")
	writeTestFile(t, filepath.Join(usb2Dir, "idVendor"), "046d\n")
	writeTestFile(t, filepath.Join(usb2Dir, "idProduct"), "c52b\n")
	writeTestFile(t, filepath.Join(usb2Dir, "authorized"), "1\n")

	// 7. Block disks
	sdaDir := filepath.Join(sysRoot, "block/sda")
	writeTestFile(t, filepath.Join(sdaDir, "size"), "209715200\n") // 100 GiB
	writeTestFile(t, filepath.Join(sdaDir, "queue/rotational"), "1\n")
	writeTestFile(t, filepath.Join(sdaDir, "device/vendor"), "ATA\n")
	writeTestFile(t, filepath.Join(sdaDir, "device/model"), "ST1000TEST\n")

	sdbDir := filepath.Join(sysRoot, "block/sdb")
	writeTestFile(t, filepath.Join(sdbDir, "size"), "41943040\n") // 20 GiB
	writeTestFile(t, filepath.Join(sdbDir, "queue/rotational"), "0\n")
	writeTestFile(t, filepath.Join(sdbDir, "device/vendor"), "NVMe\n")
	writeTestFile(t, filepath.Join(sdbDir, "device/model"), "SSD20TEST\n")

	collector := NewDeviceCollector()
	opts := DeviceProbeOptions{
		SysRoot:    sysRoot,
		ProcRoot:   procRoot,
		DevRoot:    devRoot,
		PCIIDsPath: pciIDs,
		USBIDsPath: usbIDs,
		DiskHints: map[string]DiskStatusHint{
			"/dev/sda": {BayNumber: 1, Status: "Healthy", AllocationRole: "Storage Pool 1"},
			"/dev/sdb": {BayNumber: 2, Status: "Deactivated", AllocationRole: "Manual deactivate"},
		},
	}

	inv := collector.Collect(opts)
	if inv.KernelRelease != "6.12.117+deb13-amd64" {
		t.Fatalf("unexpected kernel release: %q", inv.KernelRelease)
	}
	if inv.DriversLoaded != 3 {
		t.Fatalf("expected 3 loaded modules, got %d", inv.DriversLoaded)
	}
	// Expected problems: nic2 (no_driver), gpu (no_driver), usb2 (no_driver), sdb (Deactivated) = 4
	if inv.ProblemDevices != 4 {
		t.Fatalf("expected 4 problem devices, got %d", inv.ProblemDevices)
	}

	findDev := func(catKey, idPrefix string) *SystemDevice {
		for _, cat := range inv.Categories {
			if cat.Key != catKey {
				continue
			}
			for i := range cat.Devices {
				if strings.HasPrefix(cat.Devices[i].ID, idPrefix) {
					return &cat.Devices[i]
				}
			}
		}
		return nil
	}

	// Host bridge should NOT be marked as a problem
	hb := findDev(DeviceCatPCIDevices, "pci:0000:00:00.0")
	if hb == nil || hb.HasProblem || hb.Status != "working" {
		t.Fatalf("expected working host bridge without problem, got %+v", hb)
	}

	// SATA controller should have ahci v3.0 and filtered parameters
	sata := findDev(DeviceCatStorageControllers, "pci:0000:00:1f.2")
	if sata == nil || sata.Driver.Name != "ahci" || sata.Driver.Version != "3.0" {
		t.Fatalf("expected ahci v3.0 driver info, got %+v", sata)
	}
	if _, leaked := sata.Driver.Parameters["secret_token"]; leaked {
		t.Fatalf("sensitive module parameter leaked: %+v", sata.Driver.Parameters)
	}
	if sata.Driver.Parameters["mobile_lpm_policy"] != "3" {
		t.Fatalf("expected mobile_lpm_policy=3, got %+v", sata.Driver.Parameters)
	}
	if len(sata.Resources.MemoryRegions) != 1 || sata.Resources.IRQ != "24" {
		t.Fatalf("unexpected SATA resources: %+v", sata.Resources)
	}

	// GPU should be in display_gpu with no_driver problem and resolved NVIDIA name
	gpu := findDev(DeviceCatDisplayGPU, "pci:0000:04:00.0")
	if gpu == nil || !gpu.HasProblem || gpu.Status != "no_driver" {
		t.Fatalf("expected unbound GPU problem, got %+v", gpu)
	}
	if !strings.Contains(gpu.ProblemReason, "10de:2684") || !strings.Contains(gpu.Name, "4090") {
		t.Fatalf("unexpected GPU details: name=%q reason=%q", gpu.Name, gpu.ProblemReason)
	}

	// eth0 should be merged with pci:0000:02:00.0 and NOT duplicated in pci_devices
	eth0 := findDev(DeviceCatNetworkAdapters, "net:eth0")
	if eth0 == nil || eth0.HasProblem || eth0.Driver.Name != "igb" {
		t.Fatalf("expected working eth0 with igb driver, got %+v", eth0)
	}
	if dup := findDev(DeviceCatPCIDevices, "pci:0000:02:00.0"); dup != nil {
		t.Fatalf("PCI NIC 0000:02:00.0 should not be duplicated in pci_devices")
	}

	// Unbound NIC should be in network_adapters with problem
	nic2 := findDev(DeviceCatNetworkAdapters, "pci:0000:03:00.0")
	if nic2 == nil || !nic2.HasProblem || nic2.Status != "no_driver" {
		t.Fatalf("expected unbound NIC problem, got %+v", nic2)
	}

	// USB 1-1 should pick up usb-storage from 1-1:1.0
	usb1 := findDev(DeviceCatUSBDevices, "usb:1-1")
	if usb1 == nil || usb1.HasProblem || usb1.Driver.Name != "usb-storage" {
		t.Fatalf("expected working usb 1-1 with usb-storage, got %+v", usb1)
	}
	usb2 := findDev(DeviceCatUSBDevices, "usb:1-2")
	if usb2 == nil || !usb2.HasProblem || usb2.Status != "no_driver" {
		t.Fatalf("expected unbound usb 1-2 problem, got %+v", usb2)
	}

	// Disk hints should reflect Storage Manager state
	sda := findDev(DeviceCatDiskDrives, "disk:sda")
	sdb := findDev(DeviceCatDiskDrives, "disk:sdb")
	if sda == nil || sda.HasProblem || sda.StatusLabel != "Healthy" || !strings.HasPrefix(sda.Name, "Drive 1 (sda)") {
		t.Fatalf("unexpected sda disk view: %+v", sda)
	}
	if sdb == nil || !sdb.HasProblem || sdb.StatusLabel != "Deactivated" {
		t.Fatalf("unexpected sdb disk view: %+v", sdb)
	}

	// Rescan should clear cache and invoke RescanHook
	rescanCalled := false
	opts.RescanHook = func(_ context.Context) error {
		rescanCalled = true
		return nil
	}
	inv2, err := collector.Rescan(context.Background(), opts)
	if err != nil || !rescanCalled || inv2.TotalDevices != inv.TotalDevices {
		t.Fatalf("rescan failed: err=%v called=%v total=%d", err, rescanCalled, inv2.TotalDevices)
	}

	// Text report formatting
	txt := FormatDeviceReportText(inv2)
	if !strings.Contains(txt, "PUQ-NAS Hardware & Driver Report") || !strings.Contains(txt, "10de:2684") {
		t.Fatalf("unexpected formatted report:\n%s", txt)
	}
}

func TestDeviceManagerModaliasOptionalInitFailedAndXeonUncore(t *testing.T) {
	tmp := t.TempDir()
	sysRoot := filepath.Join(tmp, "sys")
	procRoot := filepath.Join(tmp, "proc")
	modsRoot := filepath.Join(tmp, "lib/modules")
	krel := "6.12.117+deb13-amd64"

	_ = os.MkdirAll(filepath.Join(procRoot, "sys/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "sys/kernel/osrelease"), []byte(krel+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "cpuinfo"), []byte("model name\t: Intel Xeon E5-2470 v2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "meminfo"), []byte("MemTotal: 8192000 kB\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "modules"), []byte("broken_nic 16384 0 - Live 0x0\n"), 0o644)

	_ = os.MkdirAll(filepath.Join(modsRoot, krel), 0o755)
	_ = os.MkdirAll(filepath.Join(modsRoot, "optional"), 0o755)
	_ = os.WriteFile(filepath.Join(modsRoot, krel, "modules.alias"), []byte(
		"alias pci:v0000102Bd00000534sv*sd*bc*sc*i* mgag200\n"+
			"alias pci:v000010ECd00008168sv*sd*bc*sc*i* broken_nic\n",
	), 0o644)
	optMan := filepath.Join(modsRoot, "optional/manifest.json")
	_ = os.WriteFile(optMan, []byte(`{"kernel_release":"`+krel+`","drivers":{"mgag200":["/lib/modules/optional/mgag200.ko"]}}`), 0o644)

	mkPCI := func(slot, vid, did, classHex, modalias string) {
		d := filepath.Join(sysRoot, "bus/pci/devices", slot)
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "vendor"), []byte("0x"+vid+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "device"), []byte("0x"+did+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "class"), []byte("0x"+classHex+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "modalias"), []byte(modalias+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "enable"), []byte("1\n"), 0o644)
	}

	// 1. Matrox G200eR2 -> optional_available (no problem)
	mkPCI("0000:06:00.0", "102b", "0534", "030000", "pci:v0000102Bd00000534sv00001028sd000004E0bc03sc00i00")
	// 2. Xeon uncore bus 3f -> system function (no problem)
	mkPCI("0000:3f:13.1", "8086", "0e34", "110100", "pci:v00008086d00000E34sv00008086sd00000000bc11sc01i00")
	// 3. Loaded module broken_nic with unbound sysfs driver -> init_failed (problem)
	mkPCI("0000:02:00.0", "10ec", "8168", "020000", "pci:v000010ECd00008168sv00001028sd000004E0bc02sc00i00")

	c := NewDeviceCollector()
	inv := c.Collect(DeviceProbeOptions{
		SysRoot:              sysRoot,
		ProcRoot:             procRoot,
		DevRoot:              filepath.Join(tmp, "dev"),
		ModulesRoot:          modsRoot,
		OptionalManifestPath: optMan,
		ForceRefresh:         true,
	})
	find := func(id string) *SystemDevice {
		for _, cat := range inv.Categories {
			for i := range cat.Devices {
				if cat.Devices[i].ID == id {
					return &cat.Devices[i]
				}
			}
		}
		return nil
	}
	mga := find("pci:0000:06:00.0")
	if mga == nil || mga.Status != "optional_available" || mga.HasProblem {
		t.Fatalf("expected optional_available without problem for Matrox, got %+v", mga)
	}
	uncore := find("pci:0000:3f:13.1")
	if uncore == nil || uncore.Status != "working" || uncore.HasProblem {
		t.Fatalf("expected working system function for Xeon uncore, got %+v", uncore)
	}
	broken := find("pci:0000:02:00.0")
	if broken == nil || broken.Status != "init_failed" || !broken.HasProblem {
		t.Fatalf("expected init_failed with problem for broken_nic, got %+v", broken)
	}
}
