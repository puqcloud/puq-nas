// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	seabiosSplashLockup = "/usr/share/puqnas/vm-boot/puq-nas-seabios-1024x768.jpg"
	seabiosSplashCube   = "/usr/share/puqnas/vm-boot/puq-cube-boot-1024x768.jpg"

	ovmfCodePUQ        = "/usr/share/puqnas/ovmf/OVMF_CODE_PUQ_4M.fd"
	ovmfCodePUQSecboot = "/usr/share/puqnas/ovmf/OVMF_CODE_PUQ_4M.secboot.fd"
	ovmfCodeCube       = "/usr/share/puqnas/ovmf/OVMF_CODE_PUQ_CUBE_4M.fd"
	ovmfCodeCubeSec    = "/usr/share/puqnas/ovmf/OVMF_CODE_PUQ_CUBE_4M.secboot.fd"
	ovmfCodeStd        = "/usr/share/OVMF/OVMF_CODE_4M.fd"
	ovmfCodeStdSec     = "/usr/share/OVMF/OVMF_CODE_4M.secboot.fd"

	ovmfVarsTemplate   = "/usr/share/OVMF/OVMF_VARS_4M.fd"
	ovmfVarsSecbootTpl = "/usr/share/OVMF/OVMF_VARS_4M.ms.fd"
)

// ResolvedVMPaths holds all host-resolved filesystem and socket paths for one VM launch.
type ResolvedVMPaths struct {
	VMDir       string
	DiskPaths   map[string]string // disk.ID -> host file path
	ISOPaths    map[string]string // cdrom.Slot -> host ISO path
	CloudInit   string            // optional cidata ISO path
	EFIVarsPath string
	QMPSock     string
	QGASock     string
	VNCSock     string
	SerialSocks map[int]string
	TPMSock     string
	VirtioFSSocks map[string]string // virtiofs.ID -> socket path
	TapNames           map[string]string   // nic.ID -> tap<vmid>i<n>
	ForceBufferedDisks map[string]bool     // disk.ID -> true when O_DIRECT is unsupported on backing FS
	KVMAvailable       bool
	VhostNetAvail      bool
	LoadVMTag          string // optional snapshot/state tag for -loadvm
	IncomingURI        string // optional -incoming URI for RAM state restore
}

func resolveOVMFCodePath(splash string, secboot bool) string {
	switch splash {
	case "puq-cube":
		if secboot {
			return ovmfCodeCubeSec
		}
		return ovmfCodeCube
	case "standard":
		if secboot {
			return ovmfCodeStdSec
		}
		return ovmfCodeStd
	default: // "puq-lockup"
		if secboot {
			return ovmfCodePUQSecboot
		}
		return ovmfCodePUQ
	}
}

func resolveSeaBIOSSplashPath(splash string) string {
	switch splash {
	case "puq-cube":
		return seabiosSplashCube
	case "standard":
		return ""
	default:
		return seabiosSplashLockup
	}
}

func escapeQEMUDrivePath(p string) string {
	return strings.ReplaceAll(p, ",", ",,")
}

func preferredCDROMIDEUnit(slot string, idx int) (int, int) {
	switch strings.ToLower(strings.TrimSpace(slot)) {
	case "ide0":
		return 0, 0
	case "ide1":
		return 0, 1
	case "ide2":
		return 1, 0
	case "ide3":
		return 1, 1
	default:
		return (idx + 2) / 2, (idx + 2) % 2
	}
}

func preferredCDROMSATAPort(slot string, idx int) int {
	low := strings.ToLower(strings.TrimSpace(slot))
	if strings.HasPrefix(low, "sata") && len(low) == 5 && low[4] >= '0' && low[4] <= '5' {
		return int(low[4] - '0')
	}
	return (idx + 2) % 6
}

// BuildQEMUArgs constructs the deterministic qemu-system-x86_64 argument list from VMConfig.
func BuildQEMUArgs(cfg *VMConfig, p ResolvedVMPaths) []string {
	args := []string{
		"-name", fmt.Sprintf("guest=%s,debug-threads=on", sanitizeVMNameSlug(cfg.Name)),
	}
	if strings.TrimSpace(cfg.UUID) != "" {
		args = append(args, "-uuid", strings.TrimSpace(cfg.UUID))
	}

	// Machine & acceleration (KVM vs TCG fallback)
	machineType := "pc-i440fx-10.0"
	isQ35 := strings.EqualFold(cfg.Hardware.Machine, "q35")
	if isQ35 {
		machineType = "pc-q35-10.0"
	}
	useKVM := cfg.Options.KVM && p.KVMAvailable
	accel := "tcg"
	if useKVM {
		accel = "kvm"
	}
	machineArg := fmt.Sprintf("type=%s,accel=%s", machineType, accel)
	if !cfg.Options.ACPI {
		machineArg += ",acpi=off"
	}
	if len(cfg.Hardware.VirtioFS) > 0 {
		machineArg += ",memory-backend=mem-ram"
	}
	if cfg.Hardware.AllowKSM != nil && !*cfg.Hardware.AllowKSM {
		machineArg += ",mem-merge=off"
	}
	args = append(args, "-machine", machineArg)
	pciHotBus := "pci.0"
	if isQ35 {
		args = append(args, "-device", "pcie-pci-bridge,id=pci.1,bus=pcie.0,addr=0x1e")
		pciHotBus = "pci.1"
	}

	// CPU
	cpuType := strings.TrimSpace(cfg.Hardware.CPUType)
	if cpuType == "" {
		if cfg.Hardware.CompatMode {
			cpuType = "x86-64-v2-AES"
		} else {
			cpuType = "host"
		}
	}
	if !useKVM && cpuType == "host" {
		cpuType = "max"
	}
	cpuArgs := []string{cpuType}
	if cfg.Hardware.HyperV || strings.HasPrefix(cfg.Options.OSType, "win") {
		cpuArgs = append(cpuArgs, "hv_relaxed", "hv_spinlocks=0x1fff", "hv_vapic", "hv_time", "hv_vpindex", "hv_runtime", "hv_synic", "hv_stimer", "hv_reset")
	}
	if len(cfg.Hardware.CPUFlags) > 0 {
		flagNames := make([]string, 0, len(cfg.Hardware.CPUFlags))
		for k := range cfg.Hardware.CPUFlags {
			flagNames = append(flagNames, k)
		}
		sort.Strings(flagNames)
		for _, flag := range flagNames {
			state := strings.ToLower(strings.TrimSpace(cfg.Hardware.CPUFlags[flag]))
			if state != "on" && state != "off" {
				continue
			}
			qemuFlag := flag
			if flag == "nested-virt" {
				qemuFlag = detectNestedVirtCPUFlag()
			}
			if state == "on" {
				cpuArgs = append(cpuArgs, "+"+qemuFlag)
			} else {
				cpuArgs = append(cpuArgs, "-"+qemuFlag)
			}
		}
	}
	args = append(args, "-cpu", strings.Join(cpuArgs, ","))

	sockets := max(1, cfg.Hardware.Sockets)
	cores := max(1, cfg.Hardware.Cores)
	totalCPUs := sockets * cores
	if cfg.Hardware.VCPUs > 0 && cfg.Hardware.VCPUs < totalCPUs {
		args = append(args, "-smp", fmt.Sprintf("cpus=%d,maxcpus=%d,sockets=%d,cores=%d,threads=1", cfg.Hardware.VCPUs, totalCPUs, sockets, cores))
	} else {
		args = append(args, "-smp", fmt.Sprintf("%d,sockets=%d,cores=%d,threads=1", totalCPUs, sockets, cores))
	}

	// Memory (+ shared memfd backend when virtiofs is attached)
	memMB := max(64, cfg.Hardware.MemoryMB)
	if len(cfg.Hardware.VirtioFS) > 0 {
		args = append(args, "-m", fmt.Sprintf("%dM", memMB))
		args = append(args, "-object", fmt.Sprintf("memory-backend-memfd,id=mem-ram,size=%dM,share=on", memMB))
	} else {
		args = append(args, "-m", fmt.Sprintf("%dM", memMB))
	}
	if cfg.Hardware.NUMA {
		args = append(args, "-numa", "node")
	}
	if cfg.Hardware.BalloonEnabled {
		args = append(args, "-device", "virtio-balloon-pci,id=balloon0")
	}

	// SMBIOS Type 1
	smbiosUUID := cfg.Options.SMBIOS.UUID
	if smbiosUUID == "" {
		smbiosUUID = cfg.UUID
	}
	smParts := []string{"type=1"}
	if smbiosUUID != "" {
		smParts = append(smParts, "uuid="+smbiosUUID)
	}
	if cfg.Options.SMBIOS.Manufacturer != "" {
		smParts = append(smParts, "manufacturer="+cfg.Options.SMBIOS.Manufacturer)
	}
	if cfg.Options.SMBIOS.Product != "" {
		smParts = append(smParts, "product="+cfg.Options.SMBIOS.Product)
	}
	if cfg.Options.SMBIOS.Version != "" {
		smParts = append(smParts, "version="+cfg.Options.SMBIOS.Version)
	}
	if cfg.Options.SMBIOS.Serial != "" {
		smParts = append(smParts, "serial="+cfg.Options.SMBIOS.Serial)
	}
	if cfg.Options.SMBIOS.SKU != "" {
		smParts = append(smParts, "sku="+cfg.Options.SMBIOS.SKU)
	}
	if cfg.Options.SMBIOS.Family != "" {
		smParts = append(smParts, "family="+cfg.Options.SMBIOS.Family)
	}
	args = append(args, "-smbios", strings.Join(smParts, ","))

	// RTC
	rtcBase := "utc"
	if cfg.Options.LocalTimeRTC != nil {
		if *cfg.Options.LocalTimeRTC {
			rtcBase = "localtime"
		}
	} else if strings.HasPrefix(cfg.Options.OSType, "win") {
		rtcBase = "localtime"
	}
	rtcArg := "base=" + rtcBase
	if cfg.Options.RTCStartDate != "" && cfg.Options.RTCStartDate != "now" {
		rtcArg = "base=" + cfg.Options.RTCStartDate
	}
	args = append(args, "-rtc", rtcArg)

	// BIOS / OVMF + TASK-086 Boot Splash
	timeoutMs := cfg.Options.BootSplashTimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 3000
	}
	if strings.EqualFold(cfg.Hardware.BIOS, "ovmf") {
		secboot := cfg.Hardware.EFIDisk != nil && cfg.Hardware.EFIDisk.PreEnrolledKeys
		codePath := resolveOVMFCodePath(cfg.Options.BootSplash, secboot)
		args = append(args,
			"-drive", fmt.Sprintf("if=pflash,unit=0,format=raw,readonly=on,file=%s", escapeQEMUDrivePath(codePath)),
			"-drive", fmt.Sprintf("if=pflash,unit=1,format=raw,file=%s", escapeQEMUDrivePath(p.EFIVarsPath)),
			"-boot", "strict=on,menu=on",
		)
	} else {
		bootArg := "strict=on,menu=on"
		if splash := resolveSeaBIOSSplashPath(cfg.Options.BootSplash); splash != "" {
			bootArg += fmt.Sprintf(",splash=%s,splash-time=%d", splash, timeoutMs)
		}
		args = append(args, "-boot", bootArg)
	}

	// TPM 2.0 (swtpm)
	if cfg.Hardware.TPM != nil && p.TPMSock != "" {
		args = append(args,
			"-chardev", fmt.Sprintf("socket,id=chrtpm,path=%s", p.TPMSock),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
			"-device", "tpm-tis,tpmdev=tpm0",
		)
	}

	// Display & VNC (local Unix socket only; proxied by puqnas-gateway)
	dispType := strings.ToLower(strings.TrimSpace(cfg.Hardware.Display.Type))
	if dispType == "" {
		dispType = "std"
	}
	switch dispType {
	case "none":
		args = append(args, "-nographic")
	case "virtio-gpu":
		args = append(args, "-device", "virtio-vga,id=vga0")
	case "qxl":
		args = append(args, "-vga", "qxl")
	case "std", "vga":
		args = append(args, "-vga", "std")
	case "cirrus":
		args = append(args, "-vga", "cirrus")
	default:
		args = append(args, "-vga", "vmware")
	}
	if dispType != "none" && p.VNCSock != "" {
		args = append(args, "-vnc", fmt.Sprintf("unix:%s", p.VNCSock))
	}
	if km := strings.TrimSpace(cfg.Hardware.Display.Keymap); km != "" && !strings.HasPrefix(strings.ToLower(km), "default") {
		args = append(args, "-k", km)
	}

	// USB Controller & Tablet Pointer
	usbCtrl := strings.ToLower(strings.TrimSpace(cfg.Hardware.USBController))
	needUSB := (usbCtrl != "disabled" && usbCtrl != "") || cfg.Options.TabletPointer || len(cfg.Hardware.USBDevices) > 0
	needXHCI := usbCtrl == "usb3" || usbCtrl == "" || usbCtrl == "disabled"
	for _, u := range cfg.Hardware.USBDevices {
		if u.USB3 || u.Mode == "spice" {
			needXHCI = true
		}
	}
	if needUSB {
		tabletBus := "xhci.0"
		if needXHCI {
			args = append(args, "-device", "qemu-xhci,id=xhci")
		}
		if usbCtrl == "usb2" {
			args = append(args, "-device", "usb-ehci,id=ehci")
			if !needXHCI {
				tabletBus = "ehci.0"
			}
		}
		if cfg.Options.TabletPointer {
			args = append(args, "-device", fmt.Sprintf("usb-tablet,id=tablet0,bus=%s", tabletBus))
		}
	}

	// Boot priority lookup
	bootIdxMap := make(map[string]int, len(cfg.Options.BootOrder))
	nextBootIdx := 1
	for _, be := range cfg.Options.BootOrder {
		if be.Enabled && be.Device != "" {
			bootIdxMap[be.Device] = nextBootIdx
			nextBootIdx++
		}
	}
	if len(bootIdxMap) == 0 {
		if len(cfg.Hardware.Disks) > 0 && p.DiskPaths[cfg.Hardware.Disks[0].ID] != "" {
			bootIdxMap[cfg.Hardware.Disks[0].ID] = nextBootIdx
			nextBootIdx++
		}
		for _, cd := range cfg.Hardware.CDROMs {
			if cd.Slot != "" && p.ISOPaths[cd.Slot] != "" {
				if _, exists := bootIdxMap[cd.Slot]; !exists {
					bootIdxMap[cd.Slot] = nextBootIdx
					nextBootIdx++
				}
			}
		}
		for _, d := range cfg.Hardware.Disks {
			if p.DiskPaths[d.ID] != "" {
				if _, exists := bootIdxMap[d.ID]; !exists {
					bootIdxMap[d.ID] = nextBootIdx
					nextBootIdx++
				}
			}
		}
		for _, cd := range cfg.Hardware.CDROMs {
			if cd.Slot != "" {
				if _, exists := bootIdxMap[cd.Slot]; !exists {
					bootIdxMap[cd.Slot] = nextBootIdx
					nextBootIdx++
				}
			}
		}
	}
	assignBootIndex := func(devID string) string {
		if idx, ok := bootIdxMap[devID]; ok {
			return fmt.Sprintf(",bootindex=%d", idx)
		}
		return ""
	}

	// SCSI Controller(s)
	scsiHW := cfg.Hardware.SCSIHW
	if scsiHW == "" {
		scsiHW = "virtio-scsi-single"
	}
	needSharedSCSI := false
	scsiSlotIdx := 0
	for _, d := range cfg.Hardware.Disks {
		ctrl := strings.ToLower(d.Controller)
		if ctrl == "" {
			ctrl = scsiHW
		}
		if ctrl == "virtio-scsi-single" {
			ioThreadID := fmt.Sprintf("iothread-%s", d.ID)
			args = append(args, "-object", fmt.Sprintf("iothread,id=%s", ioThreadID))
			addrOpt := ""
			if scsiSlotIdx < 6 {
				addrOpt = fmt.Sprintf(",addr=0x%x", 0x18+scsiSlotIdx)
			}
			scsiSlotIdx++
			args = append(args, "-device", fmt.Sprintf("virtio-scsi-pci,bus=%s%s,id=scsihw-%s,iothread=%s", pciHotBus, addrOpt, d.ID, ioThreadID))
		} else if ctrl == "virtio-scsi" || ctrl == "virtio-scsi-pci" {
			needSharedSCSI = true
		}
	}
	if needSharedSCSI {
		args = append(args, "-device", fmt.Sprintf("virtio-scsi-pci,bus=%s,addr=0x18,id=scsihw0", pciHotBus))
	}

	// AHCI controller for i440fx when SATA drives are attached
	hasSATA := false
	for _, d := range cfg.Hardware.Disks {
		if strings.EqualFold(d.Controller, "sata") {
			hasSATA = true
			break
		}
	}
	for _, cd := range cfg.Hardware.CDROMs {
		if strings.HasPrefix(strings.ToLower(cd.Slot), "sata") {
			hasSATA = true
			break
		}
	}
	if p.CloudInit != "" && cfg.Hardware.CloudInit != nil && strings.HasPrefix(strings.ToLower(cfg.Hardware.CloudInit.Slot), "sata") {
		hasSATA = true
	}
	if hasSATA && !isQ35 {
		args = append(args, "-device", "ahci,id=ahci0")
	}

	usedIDE := make(map[string]bool)
	usedAHCI := make(map[int]bool)

	// Virtual Disks
	for idx, d := range cfg.Hardware.Disks {
		hostPath := p.DiskPaths[d.ID]
		if hostPath == "" {
			continue
		}
		format := d.Format
		if format == "" {
			format = "qcow2"
		}
		cache := d.Cache
		if cache == "" {
			cache = "none"
		}
		aio := d.AIO
		if p.ForceBufferedDisks[d.ID] && (cache == "none" || cache == "directsync") {
			cache = "writeback"
			if aio == "" || aio == "io_uring" || aio == "native" {
				aio = "threads"
			}
		}
		driveArg := fmt.Sprintf("file=%s,if=none,id=drive-%s,format=%s,cache=%s", escapeQEMUDrivePath(hostPath), d.ID, format, cache)
		if d.ReadOnly {
			driveArg += ",readonly=on"
		}
		if d.Discard {
			driveArg += ",discard=unmap"
		}
		if aio != "" {
			driveArg += ",aio=" + aio
		}
		if d.MaxIOPS > 0 && d.ReadIOPS == 0 && d.WriteIOPS == 0 {
			driveArg += fmt.Sprintf(",throttling.iops-total=%d", d.MaxIOPS)
		}
		if d.ReadMBps > 0 {
			driveArg += fmt.Sprintf(",throttling.bps-read=%d", int64(d.ReadMBps*1024*1024))
		}
		if d.WriteMBps > 0 {
			driveArg += fmt.Sprintf(",throttling.bps-write=%d", int64(d.WriteMBps*1024*1024))
		}
		if d.ReadMaxBurstMB > 0 {
			driveArg += fmt.Sprintf(",throttling.bps-read-max=%d", int64(d.ReadMaxBurstMB*1024*1024))
		}
		if d.WriteMaxBurstMB > 0 {
			driveArg += fmt.Sprintf(",throttling.bps-write-max=%d", int64(d.WriteMaxBurstMB*1024*1024))
		}
		if d.ReadIOPS > 0 {
			driveArg += fmt.Sprintf(",throttling.iops-read=%d", d.ReadIOPS)
		}
		if d.WriteIOPS > 0 {
			driveArg += fmt.Sprintf(",throttling.iops-write=%d", d.WriteIOPS)
		}
		if d.ReadMaxBurstIOPS > 0 {
			driveArg += fmt.Sprintf(",throttling.iops-read-max=%d", d.ReadMaxBurstIOPS)
		}
		if d.WriteMaxBurstIOPS > 0 {
			driveArg += fmt.Sprintf(",throttling.iops-write-max=%d", d.WriteMaxBurstIOPS)
		}
		args = append(args, "-drive", driveArg)

		bootOpt := assignBootIndex(d.ID)
		if len(bootIdxMap) == 0 && idx == 0 {
			bootOpt = ",bootindex=1"
		}
		ssdOpt := ""
		if d.SSDEmulation {
			ssdOpt = ",rotation_rate=1"
		}
		ctrl := strings.ToLower(d.Controller)
		if ctrl == "" {
			ctrl = scsiHW
		}
		switch ctrl {
		case "virtio-scsi-single":
			args = append(args, "-device", fmt.Sprintf("scsi-hd,bus=scsihw-%s.0,drive=drive-%s,id=%s%s%s", d.ID, d.ID, d.ID, ssdOpt, bootOpt))
		case "virtio-scsi", "virtio-scsi-pci":
			args = append(args, "-device", fmt.Sprintf("scsi-hd,bus=scsihw0.0,drive=drive-%s,id=%s%s%s", d.ID, d.ID, ssdOpt, bootOpt))
		case "virtio-blk":
			ioThreadOpt := ""
			if d.IOThread {
				ioThreadID := fmt.Sprintf("iothread-%s", d.ID)
				args = append(args, "-object", fmt.Sprintf("iothread,id=%s", ioThreadID))
				ioThreadOpt = ",iothread=" + ioThreadID
			}
			args = append(args, "-device", fmt.Sprintf("virtio-blk-pci,bus=%s,drive=drive-%s,id=%s%s%s", pciHotBus, d.ID, d.ID, ioThreadOpt, bootOpt))
		case "sata":
			bus := "ahci0"
			if isQ35 {
				bus = "ide"
			}
			port := idx % 6
			usedAHCI[port] = true
			args = append(args, "-device", fmt.Sprintf("ide-hd,bus=%s.%d,drive=drive-%s,id=%s%s%s", bus, port, d.ID, d.ID, ssdOpt, bootOpt))
		default: // "ide"
			ideBus, ideUnit := idx/2, idx%2
			usedIDE[fmt.Sprintf("ide.%d:%d", ideBus, ideUnit)] = true
			args = append(args, "-device", fmt.Sprintf("ide-hd,bus=ide.%d,unit=%d,drive=drive-%s,id=%s%s%s", ideBus, ideUnit, d.ID, d.ID, ssdOpt, bootOpt))
		}
	}

	// CD/DVD ISO Drives (always attach configured optical slots, even when empty, so live media insert works)
	seenCDSlots := make(map[string]bool, len(cfg.Hardware.CDROMs))
	for idx, cd := range cfg.Hardware.CDROMs {
		slot := strings.TrimSpace(cd.Slot)
		if slot == "" || seenCDSlots[slot] {
			continue
		}
		seenCDSlots[slot] = true
		isoPath := p.ISOPaths[slot]
		var driveArg string
		if isoPath != "" {
			driveArg = fmt.Sprintf("file=%s,if=none,id=drive-%s,media=cdrom,format=raw,readonly=on,file.locking=off", escapeQEMUDrivePath(isoPath), slot)
		} else {
			driveArg = fmt.Sprintf("if=none,id=drive-%s,media=cdrom,readonly=on", slot)
		}
		args = append(args, "-drive", driveArg)
		bootOpt := assignBootIndex(slot)
		if strings.HasPrefix(strings.ToLower(slot), "sata") || isQ35 {
			bus := "ahci0"
			if isQ35 {
				bus = "ide"
			}
			port := preferredCDROMSATAPort(slot, idx)
			for tries := 0; tries < 6 && usedAHCI[port]; tries++ {
				port = (port + 1) % 6
			}
			usedAHCI[port] = true
			args = append(args, "-device", fmt.Sprintf("ide-cd,bus=%s.%d,drive=drive-%s,id=%s%s", bus, port, slot, slot, bootOpt))
		} else {
			prefBus, prefUnit := preferredCDROMIDEUnit(slot, idx)
			ideBus, ideUnit := prefBus, prefUnit
			for _, cand := range [][2]int{{prefBus, prefUnit}, {1, 0}, {1, 1}, {0, 1}, {0, 0}} {
				key := fmt.Sprintf("ide.%d:%d", cand[0], cand[1])
				if !usedIDE[key] {
					ideBus, ideUnit = cand[0], cand[1]
					usedIDE[key] = true
					break
				}
			}
			args = append(args, "-device", fmt.Sprintf("ide-cd,bus=ide.%d,unit=%d,drive=drive-%s,id=%s%s", ideBus, ideUnit, slot, slot, bootOpt))
		}
	}

	// Cloud-Init NoCloud Drive (auto-picks a non-colliding IDE or AHCI unit)
	if p.CloudInit != "" {
		slot := "ide3"
		if cfg.Hardware.CloudInit != nil && cfg.Hardware.CloudInit.Slot != "" {
			slot = cfg.Hardware.CloudInit.Slot
		}
		args = append(args, "-drive", fmt.Sprintf("file=%s,if=none,id=drive-cloudinit,media=cdrom,format=raw,readonly=on,file.locking=off", escapeQEMUDrivePath(p.CloudInit)))
		if isQ35 || strings.HasPrefix(slot, "sata") {
			bus := "ahci0"
			if isQ35 {
				bus = "ide"
			}
			port := 5
			for pCand := 5; pCand >= 0; pCand-- {
				if !usedAHCI[pCand] {
					port = pCand
					usedAHCI[pCand] = true
					break
				}
			}
			args = append(args, "-device", fmt.Sprintf("ide-cd,bus=%s.%d,drive=drive-cloudinit,id=cloudinit0", bus, port))
		} else {
			ideBus, ideUnit := 1, 1
			for _, cand := range [][2]int{{1, 1}, {1, 0}, {0, 1}, {0, 0}} {
				key := fmt.Sprintf("ide.%d:%d", cand[0], cand[1])
				if !usedIDE[key] {
					ideBus, ideUnit = cand[0], cand[1]
					usedIDE[key] = true
					break
				}
			}
			args = append(args, "-device", fmt.Sprintf("ide-cd,bus=ide.%d,unit=%d,drive=drive-cloudinit,id=cloudinit0", ideBus, ideUnit))
		}
	}

	// Network Interfaces (Proxmox tap + optional vhost_net + multiqueue + MTU)
	for _, nic := range cfg.Hardware.Networks {
		tap := p.TapNames[nic.ID]
		if tap == "" {
			continue
		}
		isVirtio := strings.EqualFold(nic.Model, "virtio") || nic.Model == ""
		netdevArg := fmt.Sprintf("tap,id=host%s,ifname=%s,script=no,downscript=no", nic.ID, tap)
		if p.VhostNetAvail && isVirtio {
			netdevArg += ",vhost=on"
		}
		if isVirtio && nic.Multiqueues > 1 {
			netdevArg += fmt.Sprintf(",queues=%d", nic.Multiqueues)
		}
		args = append(args, "-netdev", netdevArg)

		devModel := "virtio-net-pci"
		switch strings.ToLower(nic.Model) {
		case "e1000":
			devModel = "e1000"
		case "e1000e":
			devModel = "e1000e"
		case "rtl8139":
			devModel = "rtl8139"
		case "vmxnet3":
			devModel = "vmxnet3"
		}
		devArg := fmt.Sprintf("%s,bus=%s,netdev=host%s,id=%s,mac=%s%s", devModel, pciHotBus, nic.ID, nic.ID, nic.MAC, assignBootIndex(nic.ID))
		if isVirtio && nic.Multiqueues > 1 {
			devArg += fmt.Sprintf(",mq=on,vectors=%d", nic.Multiqueues*2+2)
		}
		if isVirtio && nic.MTU >= 576 {
			devArg += fmt.Sprintf(",host_mtu=%d", nic.MTU)
		}
		if nic.Disconnected {
			// Link starts down via QMP set_link after start, or keep attached with link=off
			devArg += ",link_status=off"
		}
		args = append(args, "-device", devArg)
	}

	// USB Passthrough Devices
	for idx, u := range cfg.Hardware.USBDevices {
		bus := "xhci.0"
		if usbCtrl == "usb2" && !u.USB3 && u.Mode != "spice" {
			bus = "ehci.0"
		}
		devID := u.ID
		if devID == "" {
			devID = fmt.Sprintf("usbdev%d", idx)
		}
		if u.Mode == "spice" {
			args = append(args,
				"-chardev", fmt.Sprintf("spicevmc,id=charredir%d,name=usbredir", idx),
				"-device", fmt.Sprintf("usb-redir,chardev=charredir%d,id=%s,bus=%s", idx, devID, bus),
			)
		} else if u.Mode == "port" && u.HostBusPort != "" {
			parts := strings.SplitN(u.HostBusPort, "-", 2)
			if len(parts) == 2 {
				args = append(args, "-device", fmt.Sprintf("usb-host,bus=%s,hostbus=%s,hostport=%s,id=%s", bus, parts[0], parts[1], devID))
			}
		} else if strings.Contains(u.VendorProduct, ":") {
			vp := strings.SplitN(u.VendorProduct, ":", 2)
			args = append(args, "-device", fmt.Sprintf("usb-host,bus=%s,vendorid=0x%s,productid=0x%s,id=%s", bus, vp[0], vp[1], devID))
		}
	}

	// PCIe / GPU VFIO Passthrough
	for _, pci := range cfg.Hardware.PCIDevices {
		devArg := fmt.Sprintf("vfio-pci,host=%s,id=%s", pci.BDF, pci.ID)
		if pci.AllFunctions {
			devArg += ",multifunction=on"
		}
		if !pci.ROMBar {
			devArg += ",rombar=0"
		}
		if pci.PrimaryGPU {
			devArg += ",x-vga=on"
		}
		args = append(args, "-device", devArg)
	}

	// Audio
	if cfg.Hardware.Audio != nil && cfg.Hardware.Audio.Controller != "" {
		switch strings.ToLower(cfg.Hardware.Audio.Controller) {
		case "ac97":
			args = append(args, "-audiodev", "none,id=snd0", "-device", "AC97,audiodev=snd0")
		default:
			args = append(args, "-audiodev", "none,id=snd0", "-device", "ich9-intel-hda,id=sound0", "-device", "hda-duplex,audiodev=snd0")
		}
	}

	// VirtIO RNG
	if cfg.Hardware.RNG != nil && cfg.Hardware.RNG.Source != "" {
		args = append(args, "-object", fmt.Sprintf("rng-random,id=rng0,filename=%s", cfg.Hardware.RNG.Source))
		rngDev := "virtio-rng-pci,rng=rng0"
		if cfg.Hardware.RNG.MaxBytes > 0 && cfg.Hardware.RNG.PeriodMs > 0 {
			rngDev += fmt.Sprintf(",max-bytes=%d,period=%d", cfg.Hardware.RNG.MaxBytes, cfg.Hardware.RNG.PeriodMs)
		}
		args = append(args, "-device", rngDev)
	}

	// Virtiofs Shared Folders
	for idx, vfs := range cfg.Hardware.VirtioFS {
		sock := p.VirtioFSSocks[vfs.ID]
		if sock == "" || vfs.MountTag == "" {
			continue
		}
		args = append(args,
			"-chardev", fmt.Sprintf("socket,id=charvfs%d,path=%s", idx, sock),
			"-device", fmt.Sprintf("vhost-user-fs-pci,chardev=charvfs%d,tag=%s", idx, vfs.MountTag),
		)
	}

	// Serial Ports
	for _, port := range cfg.Hardware.SerialPorts {
		if sock := p.SerialSocks[port]; sock != "" {
			args = append(args, "-chardev", fmt.Sprintf("socket,id=serial%d,path=%s,server=on,wait=off", port, sock), "-serial", fmt.Sprintf("chardev:serial%d", port))
		}
	}

	// QMP & QEMU Guest Agent
	if p.QMPSock != "" {
		args = append(args, "-qmp", fmt.Sprintf("unix:%s,server=on,wait=off", p.QMPSock))
	}
	if cfg.Options.GuestAgent.Enabled && p.QGASock != "" {
		args = append(args,
			"-chardev", fmt.Sprintf("socket,path=%s,server=on,wait=off,id=qga0", p.QGASock),
			"-device", "virtio-serial",
			"-device", "virtserialport,chardev=qga0,name=org.qemu.guest_agent.0",
		)
	}

	if cfg.Options.FreezeCPU {
		args = append(args, "-S")
	}
	if p.LoadVMTag != "" {
		args = append(args, "-loadvm", p.LoadVMTag)
	}
	if p.IncomingURI != "" {
		args = append(args, "-incoming", p.IncomingURI)
	}

	// Keep PID file path deterministic in VM run dir
	_ = filepath.Clean(p.VMDir)
	return args
}

func detectNestedVirtCPUFlag() string {
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		if strings.Contains(string(raw), "AuthenticAMD") {
			return "svm"
		}
	}
	return "vmx"
}
