// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

func isHotpluggableDiskController(ctrl string) bool {
	switch strings.ToLower(strings.TrimSpace(ctrl)) {
	case "", "virtio-blk", "virtio-scsi-single", "virtio-scsi", "virtio-scsi-pci":
		return true
	default:
		return false
	}
}

func validateLiveVMUpdate(cur, next *VMConfig) error {
	if cur.Hardware.Sockets != next.Hardware.Sockets ||
		cur.Hardware.Cores != next.Hardware.Cores ||
		cur.Hardware.VCPUs != next.Hardware.VCPUs ||
		cur.Hardware.CPUType != next.Hardware.CPUType ||
		cur.Hardware.CPUUnits != next.Hardware.CPUUnits ||
		cur.Hardware.CPULimit != next.Hardware.CPULimit ||
		cur.Hardware.CPUPinning != next.Hardware.CPUPinning ||
		!reflect.DeepEqual(cur.Hardware.CPUFlags, next.Hardware.CPUFlags) ||
		cur.Hardware.MemoryMB != next.Hardware.MemoryMB ||
		cur.Hardware.BalloonEnabled != next.Hardware.BalloonEnabled ||
		cur.Hardware.BalloonMinMB != next.Hardware.BalloonMinMB ||
		cur.Hardware.MemoryShares != next.Hardware.MemoryShares ||
		!reflect.DeepEqual(cur.Hardware.AllowKSM, next.Hardware.AllowKSM) ||
		cur.Hardware.BIOS != next.Hardware.BIOS ||
		cur.Hardware.Machine != next.Hardware.Machine ||
		cur.Hardware.Display != next.Hardware.Display ||
		cur.Hardware.SCSIHW != next.Hardware.SCSIHW ||
		!reflect.DeepEqual(cur.Hardware.EFIDisk, next.Hardware.EFIDisk) ||
		!reflect.DeepEqual(cur.Hardware.TPM, next.Hardware.TPM) ||
		!reflect.DeepEqual(cur.Hardware.PCIDevices, next.Hardware.PCIDevices) ||
		!reflect.DeepEqual(cur.Hardware.SerialPorts, next.Hardware.SerialPorts) ||
		!reflect.DeepEqual(cur.Hardware.VirtioFS, next.Hardware.VirtioFS) {
		return errors.New("stop the VM before changing CPU, memory, firmware, display, machine, or PCI/VirtioFS/Serial passthrough hardware")
	}

	if len(next.Hardware.USBDevices) != len(cur.Hardware.USBDevices) || !reflect.DeepEqual(cur.Hardware.USBDevices, next.Hardware.USBDevices) {
		ctrl := strings.ToLower(strings.TrimSpace(cur.Hardware.USBController))
		if ctrl == "" || ctrl == "disabled" {
			return errors.New("enable USB controller (USB 2.0 / USB 3.0) before hotplugging USB devices")
		}
	}

	// Validate live disk diffs: allow adding/removing/growing/throttling VirtIO & VirtIO-SCSI disks; reject IDE/SATA or bus/cache/format changes while running.
	oldDisks := make(map[string]VMDisk, len(cur.Hardware.Disks))
	for _, d := range cur.Hardware.Disks {
		oldDisks[d.ID] = d
	}
	newDisks := make(map[string]VMDisk, len(next.Hardware.Disks))
	for _, d := range next.Hardware.Disks {
		newDisks[d.ID] = d
		prev, existed := oldDisks[d.ID]
		if !existed {
			if !isHotpluggableDiskController(d.Controller) {
				return fmt.Errorf("cannot hot-add %s disk (%s) while VM is running; use VirtIO or VirtIO-SCSI, or stop the VM", d.Controller, d.ID)
			}
			continue
		}
		if prev.Controller != d.Controller || prev.Format != d.Format || prev.Cache != d.Cache || prev.AIO != d.AIO || prev.ReadOnly != d.ReadOnly || prev.IOThread != d.IOThread || prev.SSDEmulation != d.SSDEmulation || prev.Discard != d.Discard || prev.StorageID != d.StorageID || prev.VolumeRef != d.VolumeRef || prev.CustomPath != d.CustomPath {
			return fmt.Errorf("stop the VM before changing controller, format, cache, AIO, or storage options of disk %s", d.ID)
		}
		if d.SizeBytes < prev.SizeBytes {
			return fmt.Errorf("cannot shrink disk %s", d.ID)
		}
	}
	for id, prev := range oldDisks {
		if _, kept := newDisks[id]; !kept {
			if !isHotpluggableDiskController(prev.Controller) {
				return fmt.Errorf("cannot hot-unplug %s disk (%s) while VM is running; stop the VM first", prev.Controller, id)
			}
		}
	}

	// Validate live NIC diffs: allow bridge/VLAN/link/firewall/rate edits and VirtIO/e1000 hot-add/remove; reject model/MAC changes on existing NICs.
	oldNICs := make(map[string]VMNIC, len(cur.Hardware.Networks))
	for _, n := range cur.Hardware.Networks {
		oldNICs[n.ID] = n
	}
	for _, n := range next.Hardware.Networks {
		if prev, existed := oldNICs[n.ID]; existed {
			if !strings.EqualFold(prev.Model, n.Model) || !strings.EqualFold(prev.MAC, n.MAC) || prev.MTU != n.MTU || prev.Multiqueues != n.Multiqueues {
				return fmt.Errorf("stop the VM before changing model, MAC address, MTU, or multiqueue of %s", n.ID)
			}
		}
	}
	return nil
}

func qmpPeripheralNames(ctx context.Context, qmp *QMPClient) map[string]bool {
	out := make(map[string]bool)
	if qmp == nil {
		return out
	}
	raw, err := qmp.Execute(ctx, "qom-list", map[string]any{"path": "/machine/peripheral"})
	if err != nil {
		return out
	}
	var items []struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &items) == nil {
		for _, item := range items {
			if item.Name != "" && item.Name != "type" {
				out[item.Name] = true
			}
		}
	}
	return out
}

func qmpHotplugPCIBus(ctx context.Context, qmp *QMPClient, isQ35 bool) string {
	if isQ35 {
		if qmpPeripheralNames(ctx, qmp)["pci.1"] {
			return "pci.1"
		}
		return "pcie.0"
	}
	return "pci.0"
}

func sanitizeQMPNodeID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "cd"
	}
	return b.String()
}

func qmpEjectCDROM(ctx context.Context, qmp *QMPClient, guestDevID string) error {
	if qmp == nil {
		return errors.New("QMP client unavailable")
	}
	if _, err := qmp.Execute(ctx, "blockdev-open-tray", map[string]any{"id": guestDevID, "force": true}); err == nil {
		if _, rerr := qmp.Execute(ctx, "blockdev-remove-medium", map[string]any{"id": guestDevID}); rerr == nil {
			_, _ = qmp.Execute(ctx, "blockdev-close-tray", map[string]any{"id": guestDevID})
			return nil
		}
	}
	if _, err := qmp.Execute(ctx, "eject", map[string]any{"id": guestDevID, "force": true}); err != nil {
		return err
	}
	return nil
}

func qmpChangeCDROM(ctx context.Context, qmp *QMPClient, guestDevID, isoPath string) error {
	if qmp == nil {
		return errors.New("QMP client unavailable")
	}
	nodeName := fmt.Sprintf("cdmedia-%s-%d", sanitizeQMPNodeID(guestDevID), time.Now().UnixNano()%1_000_000_000)
	if _, err := qmp.Execute(ctx, "blockdev-open-tray", map[string]any{"id": guestDevID, "force": true}); err == nil {
		_, _ = qmp.Execute(ctx, "blockdev-remove-medium", map[string]any{"id": guestDevID})
		if _, berr := qmp.Execute(ctx, "blockdev-add", map[string]any{
			"node-name": nodeName,
			"driver":    "raw",
			"read-only": true,
			"file": map[string]any{
				"driver":    "file",
				"filename":  isoPath,
				"read-only": true,
				"locking":   "off",
			},
		}); berr == nil {
			if _, ierr := qmp.Execute(ctx, "blockdev-insert-medium", map[string]any{
				"id":        guestDevID,
				"node-name": nodeName,
			}); ierr == nil {
				_, _ = qmp.Execute(ctx, "blockdev-close-tray", map[string]any{"id": guestDevID})
				return nil
			}
			_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": nodeName})
		}
	}
	_, _ = qmp.Execute(ctx, "blockdev-close-tray", map[string]any{"id": guestDevID})
	if _, err := qmp.Execute(ctx, "blockdev-change-medium", map[string]any{
		"id":             guestDevID,
		"filename":       isoPath,
		"format":         "raw",
		"read-only-mode": "read-only",
		"force":          true,
	}); err != nil {
		return err
	}
	return nil
}

func (m *Manager) applyLiveHardwareDiff(ctx context.Context, rs *vmRuntimeState, cur, next *VMConfig) error {
	if rs == nil || rs.QMP == nil {
		return nil
	}
	isQ35 := strings.EqualFold(next.Hardware.Machine, "q35")

	// 1. Live CD-ROM media swap / eject
	oldCD := make(map[string]VMCDROM, len(cur.Hardware.CDROMs))
	for _, c := range cur.Hardware.CDROMs {
		oldCD[c.Slot] = c
	}
	for _, nc := range next.Hardware.CDROMs {
		prev, existed := oldCD[nc.Slot]
		if existed && prev.ISOPath == nc.ISOPath && prev.StorageID == nc.StorageID {
			continue
		}
		if nc.ISOPath == "" {
			if err := qmpEjectCDROM(ctx, rs.QMP, nc.Slot); err != nil {
				return fmt.Errorf("eject CD-ROM %s: %w", nc.Slot, err)
			}
			continue
		}
		m.mu.RLock()
		isoPath, isoErr := m.resolveCDROMHostPathLocked(nc)
		m.mu.RUnlock()
		if isoErr != nil {
			return fmt.Errorf("resolve CD-ROM %s ISO: %w", nc.Slot, isoErr)
		}
		if err := qmpChangeCDROM(ctx, rs.QMP, nc.Slot, isoPath); err != nil {
			return fmt.Errorf("change CD-ROM %s media: %w", nc.Slot, err)
		}
	}

	// 2. Live Disks (hot-add, hot-unplug, resize, throttle)
	oldDisks := make(map[string]VMDisk, len(cur.Hardware.Disks))
	for _, d := range cur.Hardware.Disks {
		oldDisks[d.ID] = d
	}
	newDisks := make(map[string]VMDisk, len(next.Hardware.Disks))
	for _, d := range next.Hardware.Disks {
		newDisks[d.ID] = d
	}
	for id := range oldDisks {
		if _, kept := newDisks[id]; !kept {
			if err := m.qmpHotRemoveDisk(ctx, rs.QMP, id); err != nil {
				return err
			}
		}
	}
	for _, d := range next.Hardware.Disks {
		prev, existed := oldDisks[d.ID]
		if !existed {
			m.mu.RLock()
			hp, herr := m.resolveDiskHostPathLocked(next, d)
			m.mu.RUnlock()
			if herr != nil {
				return herr
			}
			if hp == "" {
				return fmt.Errorf("cannot resolve host path for hot-add disk %s", d.ID)
			}
			if err := m.qmpHotAddDisk(ctx, rs.QMP, isQ35, d, hp); err != nil {
				return err
			}
			continue
		}
		if d.SizeBytes > prev.SizeBytes {
			if err := qmpResizeBlockDevice(ctx, rs.QMP, d.ID, d.SizeBytes); err != nil {
				return err
			}
		}
		if d.ReadMBps != prev.ReadMBps || d.WriteMBps != prev.WriteMBps ||
			d.ReadMaxBurstMB != prev.ReadMaxBurstMB || d.WriteMaxBurstMB != prev.WriteMaxBurstMB ||
			d.ReadIOPS != prev.ReadIOPS || d.WriteIOPS != prev.WriteIOPS ||
			d.ReadMaxBurstIOPS != prev.ReadMaxBurstIOPS || d.WriteMaxBurstIOPS != prev.WriteMaxBurstIOPS ||
			d.MaxIOPS != prev.MaxIOPS {
			if err := qmpApplyDiskThrottle(ctx, rs.QMP, d); err != nil {
				return err
			}
		}
	}

	// 3. Live Network Interfaces (hot-add, hot-edit bridge/VLAN/link, hot-remove)
	oldNICs := make(map[string]VMNIC, len(cur.Hardware.Networks))
	oldNICIdx := make(map[string]int, len(cur.Hardware.Networks))
	for i, n := range cur.Hardware.Networks {
		oldNICs[n.ID] = n
		oldNICIdx[n.ID] = i
	}
	newNICs := make(map[string]VMNIC, len(next.Hardware.Networks))
	for _, n := range next.Hardware.Networks {
		newNICs[n.ID] = n
	}
	for id := range oldNICs {
		if _, kept := newNICs[id]; !kept {
			if err := m.qmpHotRemoveNIC(ctx, rs, id, oldNICIdx[id]); err != nil {
				return err
			}
		}
	}
	for idx, nn := range next.Hardware.Networks {
		prev, existed := oldNICs[nn.ID]
		if !existed {
			if err := m.qmpHotAddNIC(ctx, rs, isQ35, next.UUID, idx, m.ResolveBridge(nn.Bridge), nn); err != nil {
				return err
			}
			continue
		}
		if prev.Bridge != nn.Bridge || prev.VLANTag != nn.VLANTag || prev.Disconnected != nn.Disconnected || prev.RateLimitMBps != nn.RateLimitMBps {
			if err := ReconfigureTapLive(next.UUID, idx, m.ResolveBridge(nn.Bridge), nn); err != nil {
				return err
			}
		}
		if prev.Disconnected != nn.Disconnected || prev.Bridge != nn.Bridge {
			_, _ = rs.QMP.Execute(ctx, "set_link", map[string]any{
				"name": nn.ID,
				"up":   !nn.Disconnected && strings.TrimSpace(nn.Bridge) != "",
			})
		}
	}

	// 4. Live USB Passthrough hot-add/remove
	oldUSB := make(map[string]VMUSBDevice, len(cur.Hardware.USBDevices))
	for _, u := range cur.Hardware.USBDevices {
		oldUSB[u.ID] = u
	}
	newUSB := make(map[string]VMUSBDevice, len(next.Hardware.USBDevices))
	for _, u := range next.Hardware.USBDevices {
		newUSB[u.ID] = u
	}
	usbBus := "xhci.0"
	if strings.EqualFold(next.Hardware.USBController, "usb2") {
		usbBus = "ehci.0"
	}
	for id := range oldUSB {
		if _, kept := newUSB[id]; !kept {
			_, _ = rs.QMP.Execute(ctx, "device_del", map[string]any{"id": id})
		}
	}
	for _, u := range next.Hardware.USBDevices {
		if _, existed := oldUSB[u.ID]; !existed {
			args := map[string]any{"driver": "usb-host", "bus": usbBus, "id": u.ID}
			if u.Mode == "port" && u.HostBusPort != "" {
				parts := strings.SplitN(u.HostBusPort, "-", 2)
				if len(parts) == 2 {
					args["hostbus"] = parts[0]
					args["hostport"] = parts[1]
				}
			} else if strings.Contains(u.VendorProduct, ":") {
				vp := strings.SplitN(u.VendorProduct, ":", 2)
				args["vendorid"] = "0x" + vp[0]
				args["productid"] = "0x" + vp[1]
			}
			_, _ = rs.QMP.Execute(ctx, "device_add", args)
		}
	}

	m.applyVMFirewall(next)
	return nil
}

func (m *Manager) qmpHotAddDisk(ctx context.Context, qmp *QMPClient, isQ35 bool, d VMDisk, hostPath string) error {
	format := d.Format
	if format == "" {
		format = "qcow2"
	}
	tgID := "tg-" + d.ID
	fmtNode := "fmt-" + d.ID
	nodeName := "drive-" + d.ID

	_, _ = qmp.Execute(ctx, "object-add", map[string]any{
		"qom-type": "throttle-group",
		"id":       tgID,
		"limits":   diskThrottleGroupLimits(d),
	})

	fileNode := map[string]any{
		"driver":   "file",
		"filename": hostPath,
	}
	if d.AIO != "" {
		fileNode["aio"] = d.AIO
	}
	bdev := map[string]any{
		"driver":    format,
		"node-name": fmtNode,
		"file":      fileNode,
	}
	if d.ReadOnly {
		bdev["read-only"] = true
	}
	if d.Discard {
		bdev["discard"] = "unmap"
	}
	if d.Cache == "none" || d.Cache == "" {
		bdev["cache"] = map[string]any{"direct": false}
	}
	_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": nodeName})
	_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": fmtNode})
	if _, err := qmp.Execute(ctx, "blockdev-add", bdev); err != nil {
		if strings.Contains(err.Error(), "Failed to get \"write\" lock") {
			return fmt.Errorf("disk %s is still in use by the guest OS (finish PCI hot-unplug in guest first): %w", d.ID, err)
		}
		return fmt.Errorf("qmp blockdev-add %s: %w", d.ID, err)
	}
	if _, err := qmp.Execute(ctx, "blockdev-add", map[string]any{
		"driver":         "throttle",
		"node-name":      nodeName,
		"throttle-group": tgID,
		"file":           fmtNode,
	}); err != nil {
		_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": fmtNode})
		return fmt.Errorf("qmp blockdev-add throttle %s: %w", d.ID, err)
	}

	pciBus := qmpHotplugPCIBus(ctx, qmp, isQ35)
	peripherals := qmpPeripheralNames(ctx, qmp)
	ctrl := strings.ToLower(strings.TrimSpace(d.Controller))
	switch ctrl {
	case "virtio-blk":
		devArgs := map[string]any{
			"driver": "virtio-blk-pci",
			"bus":    pciBus,
			"drive":  nodeName,
			"id":     d.ID,
		}
		if d.IOThread {
			ioID := "iothread-" + d.ID
			_, _ = qmp.Execute(ctx, "object-add", map[string]any{"qom-type": "iothread", "id": ioID})
			devArgs["iothread"] = ioID
		}
		if _, err := qmp.Execute(ctx, "device_add", devArgs); err != nil {
			_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": nodeName})
			_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": fmtNode})
			return fmt.Errorf("qmp device_add virtio-blk %s: %w", d.ID, err)
		}
	default: // virtio-scsi-single / virtio-scsi
		ctrlID := "scsihw-" + d.ID
		if ctrl == "virtio-scsi" || ctrl == "virtio-scsi-pci" {
			ctrlID = "scsihw0"
		}
		if !peripherals[ctrlID] {
			ioID := "iothread-" + d.ID
			_, _ = qmp.Execute(ctx, "object-add", map[string]any{"qom-type": "iothread", "id": ioID})
			devArgs := map[string]any{
				"driver": "virtio-scsi-pci",
				"bus":    pciBus,
				"id":     ctrlID,
			}
			if ctrl != "virtio-scsi" && ctrl != "virtio-scsi-pci" {
				devArgs["iothread"] = ioID
			}
			if _, err := qmp.Execute(ctx, "device_add", devArgs); err != nil {
				_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": nodeName})
				_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": fmtNode})
				return fmt.Errorf("qmp device_add virtio-scsi-pci %s: %w", d.ID, err)
			}
		}
		scsiArgs := map[string]any{
			"driver": "scsi-hd",
			"bus":    ctrlID + ".0",
			"drive":  nodeName,
			"id":     d.ID,
		}
		if d.SSDEmulation {
			scsiArgs["rotation_rate"] = 1
		}
		if _, err := qmp.Execute(ctx, "device_add", scsiArgs); err != nil {
			_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": nodeName})
			_, _ = qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": fmtNode})
			return fmt.Errorf("qmp device_add scsi-hd %s: %w", d.ID, err)
		}
	}
	return nil
}

func (m *Manager) qmpHotRemoveDisk(ctx context.Context, qmp *QMPClient, diskID string) error {
	if _, err := qmp.Execute(ctx, "device_del", map[string]any{"id": diskID}); err != nil {
		return fmt.Errorf("qmp device_del %s: %w", diskID, err)
	}
	for i := 0; i < 10; i++ {
		if !qmpPeripheralNames(ctx, qmp)[diskID] {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	isNodeGone := func(err error) bool {
		if err == nil {
			return true
		}
		s := strings.ToLower(err.Error())
		return strings.Contains(s, "cannot find") || strings.Contains(s, "not found")
	}
	for i := 0; i < 15; i++ {
		_, err1 := qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": "drive-" + diskID})
		_, err2 := qmp.Execute(ctx, "blockdev-del", map[string]any{"node-name": "fmt-" + diskID})
		if isNodeGone(err1) && isNodeGone(err2) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, _ = qmp.Execute(ctx, "human-monitor-command", map[string]any{"command-line": "drive_del drive-" + diskID})
	return nil
}

func qmpResizeBlockDevice(ctx context.Context, qmp *QMPClient, diskID string, newSizeBytes uint64) error {
	if _, err := qmp.Execute(ctx, "block_resize", map[string]any{
		"device": "drive-" + diskID,
		"size":   newSizeBytes,
	}); err == nil {
		return nil
	}
	if _, err := qmp.Execute(ctx, "block_resize", map[string]any{
		"node-name": "fmt-" + diskID,
		"size":      newSizeBytes,
	}); err == nil {
		return nil
	}
	_, err := qmp.Execute(ctx, "block_resize", map[string]any{
		"node-name": "drive-" + diskID,
		"size":      newSizeBytes,
	})
	return err
}

func diskThrottleGroupLimits(d VMDisk) map[string]any {
	iopsTotal := d.MaxIOPS
	if d.ReadIOPS > 0 || d.WriteIOPS > 0 {
		iopsTotal = 0
	}
	return map[string]any{
		"bps-read":      int64(d.ReadMBps * 1024 * 1024),
		"bps-write":     int64(d.WriteMBps * 1024 * 1024),
		"bps-read-max":  int64(d.ReadMaxBurstMB * 1024 * 1024),
		"bps-write-max": int64(d.WriteMaxBurstMB * 1024 * 1024),
		"iops-total":    iopsTotal,
		"iops-read":     d.ReadIOPS,
		"iops-write":    d.WriteIOPS,
		"iops-read-max": d.ReadMaxBurstIOPS,
		"iops-write-max": d.WriteMaxBurstIOPS,
	}
}

func qmpApplyDiskThrottle(ctx context.Context, qmp *QMPClient, d VMDisk) error {
	iopsTotal := d.MaxIOPS
	if d.ReadIOPS > 0 || d.WriteIOPS > 0 {
		iopsTotal = 0
	}
	if _, err := qmp.Execute(ctx, "block_set_io_throttle", map[string]any{
		"device":      "drive-" + d.ID,
		"bps":         0,
		"bps_rd":      int64(d.ReadMBps * 1024 * 1024),
		"bps_wr":      int64(d.WriteMBps * 1024 * 1024),
		"bps_rd_max":  int64(d.ReadMaxBurstMB * 1024 * 1024),
		"bps_wr_max":  int64(d.WriteMaxBurstMB * 1024 * 1024),
		"iops":        iopsTotal,
		"iops_rd":     d.ReadIOPS,
		"iops_wr":     d.WriteIOPS,
		"iops_rd_max": d.ReadMaxBurstIOPS,
		"iops_wr_max": d.WriteMaxBurstIOPS,
	}); err == nil {
		return nil
	}
	_, err := qmp.Execute(ctx, "qom-set", map[string]any{
		"path":     "/objects/tg-" + d.ID,
		"property": "limits",
		"value":    diskThrottleGroupLimits(d),
	})
	return err
}

func (m *Manager) qmpHotAddNIC(ctx context.Context, rs *vmRuntimeState, isQ35 bool, vmUUID string, tapIdx int, br *VMBridge, nic VMNIC) error {
	tap, err := SetupTap(vmUUID, tapIdx, br, nic)
	if err != nil {
		return err
	}
	netdevID := "host" + nic.ID
	if _, err := rs.QMP.Execute(ctx, "netdev_add", map[string]any{
		"type":       "tap",
		"id":         netdevID,
		"ifname":     tap,
		"script":     "no",
		"downscript": "no",
	}); err != nil {
		TeardownTap(vmUUID, tapIdx)
		return fmt.Errorf("qmp netdev_add %s: %w", nic.ID, err)
	}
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
	pciBus := qmpHotplugPCIBus(ctx, rs.QMP, isQ35)
	if _, err := rs.QMP.Execute(ctx, "device_add", map[string]any{
		"driver": devModel,
		"bus":    pciBus,
		"netdev": netdevID,
		"id":     nic.ID,
		"mac":    nic.MAC,
	}); err != nil {
		_, _ = rs.QMP.Execute(ctx, "netdev_del", map[string]any{"id": netdevID})
		TeardownTap(vmUUID, tapIdx)
		return fmt.Errorf("qmp device_add %s: %w", nic.ID, err)
	}
	if nic.Disconnected {
		_, _ = rs.QMP.Execute(ctx, "set_link", map[string]any{"name": nic.ID, "up": false})
	}
	m.runMu.Lock()
	found := false
	for _, t := range rs.TapNames {
		if t == tap {
			found = true
			break
		}
	}
	if !found {
		rs.TapNames = append(rs.TapNames, tap)
	}
	m.saveRunState(rs)
	m.runMu.Unlock()
	return nil
}

func (m *Manager) qmpHotRemoveNIC(ctx context.Context, rs *vmRuntimeState, nicID string, tapIdx int) error {
	_, _ = rs.QMP.Execute(ctx, "device_del", map[string]any{"id": nicID})
	time.Sleep(150 * time.Millisecond)
	_, _ = rs.QMP.Execute(ctx, "netdev_del", map[string]any{"id": "host" + nicID})
	TeardownTap(rs.VMUUID, tapIdx)
	return nil
}

// EditDiskRequest updates an attached VM disk's size, bus/controller (stopped), cache, backup flag, and I/O limits.
type EditDiskRequest struct {
	Controller       string   `json:"controller,omitempty"`
	SizeBytes        uint64   `json:"size_bytes,omitempty"`
	Cache            string   `json:"cache,omitempty"`
	AIO              string   `json:"aio,omitempty"`
	Discard          *bool    `json:"discard,omitempty"`
	IOThread         *bool    `json:"iothread,omitempty"`
	SSDEmulation     *bool    `json:"ssd_emulation,omitempty"`
	ReadOnly         *bool    `json:"readonly,omitempty"`
	Backup           *bool    `json:"backup,omitempty"`
	ReadMBps         *float64 `json:"read_mbps,omitempty"`
	WriteMBps        *float64 `json:"write_mbps,omitempty"`
	ReadMaxBurstMB   *float64 `json:"read_max_burst_mb,omitempty"`
	WriteMaxBurstMB  *float64 `json:"write_max_burst_mb,omitempty"`
	ReadIOPS         *int     `json:"read_iops,omitempty"`
	WriteIOPS        *int     `json:"write_iops,omitempty"`
	ReadMaxBurstIOPS *int     `json:"read_max_burst_iops,omitempty"`
	WriteMaxBurstIOPS *int    `json:"write_max_burst_iops,omitempty"`
	MaxIOPS          *int     `json:"max_iops,omitempty"`
}

// EditVMDisk updates disk properties and optionally grows the disk image (online or offline) inside a tracked VMOperation.
func (m *Manager) EditVMDisk(ctx context.Context, vmUUID, diskID string, req EditDiskRequest, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.runTrackedSync("disk_edit", fmt.Sprintf("Edit disk %s (%s)", diskID, vmName), "edit", "", "disk", diskID, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		m.runMu.RLock()
		rs := m.running[vmUUID]
		isRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
		m.runMu.RUnlock()

		m.mu.Lock()
		cfg, ok := m.vms[vmUUID]
		if !ok {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		idx := -1
		for i := range cfg.Hardware.Disks {
			if cfg.Hardware.Disks[i].ID == diskID {
				idx = i
				break
			}
		}
		if idx < 0 {
			m.mu.Unlock()
			return "", fmt.Errorf("disk %s not found on VM %q", diskID, cfg.Name)
		}
		d := cfg.Hardware.Disks[idx]
		if isRunning {
			if req.Controller != "" && req.Controller != d.Controller {
				m.mu.Unlock()
				return "", errors.New("stop the VM before changing disk controller/bus")
			}
			if req.Cache != "" && req.Cache != d.Cache {
				m.mu.Unlock()
				return "", errors.New("stop the VM before changing disk cache mode")
			}
		}
		growBytes := uint64(0)
		if req.SizeBytes > 0 {
			if req.SizeBytes < d.SizeBytes {
				m.mu.Unlock()
				return "", errors.New("cannot shrink a virtual disk")
			}
			if req.SizeBytes > d.SizeBytes {
				growBytes = req.SizeBytes
			}
		}
		hostPath, err := m.resolveDiskHostPathLocked(cfg, d)
		if err != nil {
			m.mu.Unlock()
			return "", err
		}
		m.mu.Unlock()

		if growBytes > 0 {
			m.updateOperation(opID, "Resizing disk image", 40, -1, -1, -1, -1, fmt.Sprintf("Growing %s to %d bytes", diskID, growBytes))
			if isRunning && rs != nil && rs.QMP != nil {
				if err := qmpResizeBlockDevice(ctx, rs.QMP, diskID, growBytes); err != nil {
					return "", err
				}
			} else {
				if out, err := exec.CommandContext(ctx, "qemu-img", "resize", hostPath, strconv.FormatUint(growBytes, 10)).CombinedOutput(); err != nil {
					return "", fmt.Errorf("qemu-img resize: %w (%s)", err, strings.TrimSpace(string(out)))
				}
			}
		}

		m.mu.Lock()
		cur := m.vms[vmUUID]
		if cur == nil || idx >= len(cur.Hardware.Disks) {
			m.mu.Unlock()
			return "", fmt.Errorf("VM or disk %s disappeared", diskID)
		}
		td := &cur.Hardware.Disks[idx]
		if growBytes > 0 {
			td.SizeBytes = growBytes
		}
		if req.Controller != "" && !isRunning && req.Controller != td.Controller {
			oldID := td.ID
			td.Controller = req.Controller
			newID := nextAvailableDiskSlotLocked(cur.Hardware.Disks, req.Controller, oldID)
			td.ID = newID
			for bi := range cur.Options.BootOrder {
				if cur.Options.BootOrder[bi].Device == oldID {
					cur.Options.BootOrder[bi].Device = newID
				}
			}
		}
		if req.Cache != "" && !isRunning {
			td.Cache = req.Cache
		}
		if req.AIO != "" && !isRunning {
			if req.AIO == "default" {
				td.AIO = ""
			} else {
				td.AIO = req.AIO
			}
		}
		if req.Discard != nil && !isRunning {
			td.Discard = *req.Discard
		}
		if req.IOThread != nil && !isRunning {
			td.IOThread = *req.IOThread
		}
		if req.SSDEmulation != nil && !isRunning {
			td.SSDEmulation = *req.SSDEmulation
		}
		if req.ReadOnly != nil && !isRunning {
			td.ReadOnly = *req.ReadOnly
		}
		if req.Backup != nil {
			td.Backup = *req.Backup
		}
		if req.ReadMBps != nil {
			td.ReadMBps = *req.ReadMBps
		}
		if req.WriteMBps != nil {
			td.WriteMBps = *req.WriteMBps
		}
		if req.ReadMaxBurstMB != nil {
			td.ReadMaxBurstMB = *req.ReadMaxBurstMB
		}
		if req.WriteMaxBurstMB != nil {
			td.WriteMaxBurstMB = *req.WriteMaxBurstMB
		}
		if req.ReadIOPS != nil {
			td.ReadIOPS = *req.ReadIOPS
		}
		if req.WriteIOPS != nil {
			td.WriteIOPS = *req.WriteIOPS
		}
		if req.ReadMaxBurstIOPS != nil {
			td.ReadMaxBurstIOPS = *req.ReadMaxBurstIOPS
		}
		if req.WriteMaxBurstIOPS != nil {
			td.WriteMaxBurstIOPS = *req.WriteMaxBurstIOPS
		}
		if req.MaxIOPS != nil {
			td.MaxIOPS = *req.MaxIOPS
		}
		updatedDisk := *td
		cur.Generation++
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		vmDir, _ := m.resolveVMDirLocked(cur)
		vmsCopy := cloneVMsMap(m.vms)
		cfgCopy := cloneVMConfig(cur)
		m.mu.Unlock()

		throttleChanged := req.ReadMBps != nil || req.WriteMBps != nil || req.ReadMaxBurstMB != nil || req.WriteMaxBurstMB != nil ||
			req.ReadIOPS != nil || req.WriteIOPS != nil || req.ReadMaxBurstIOPS != nil || req.WriteMaxBurstIOPS != nil || req.MaxIOPS != nil
		if isRunning && rs != nil && rs.QMP != nil && throttleChanged {
			if err := qmpApplyDiskThrottle(ctx, rs.QMP, updatedDisk); err != nil {
				return "", err
			}
		}

		_ = m.store.SaveVMs(vmsCopy)
		if vmDir != "" {
			_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Updated disk %s on %q.", updatedDisk.ID, cfgCopy.Name))
		return fmt.Sprintf("Updated disk %s", updatedDisk.ID), nil
	})
}

func nextAvailableDiskSlotLocked(disks []VMDisk, controller, excludeID string) string {
	prefix := normalizeDiskPrefix(controller)
	used := make(map[string]bool, len(disks))
	for _, d := range disks {
		if d.ID != excludeID {
			used[d.ID] = true
		}
	}
	for i := 0; i < 32; i++ {
		cand := fmt.Sprintf("%s%d", prefix, i)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s%d", prefix, len(disks))
}

func nextUnusedDiskIDLocked(unused []VMUnusedDisk) string {
	used := make(map[string]bool, len(unused))
	for _, u := range unused {
		used[u.ID] = true
	}
	for i := 0; i < 64; i++ {
		cand := fmt.Sprintf("unused%d", i)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("unused%d", len(unused))
}

// DetachVMDisk detaches a disk from a VM (hot-unplugging via QMP if VirtIO/SCSI while running) and moves it to UnusedDisks without deleting its image file.
func (m *Manager) DetachVMDisk(ctx context.Context, vmUUID, diskID, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.runTrackedSync("disk_detach", fmt.Sprintf("Detach disk %s (%s)", diskID, vmName), "detach", "", "disk", diskID, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		m.runMu.RLock()
		rs := m.running[vmUUID]
		isRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
		m.runMu.RUnlock()

		m.mu.Lock()
		cur, ok := m.vms[vmUUID]
		if !ok {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		var target VMDisk
		kept := make([]VMDisk, 0, len(cur.Hardware.Disks))
		found := false
		for _, d := range cur.Hardware.Disks {
			if d.ID == diskID {
				found = true
				target = d
				continue
			}
			kept = append(kept, d)
		}
		if !found {
			m.mu.Unlock()
			return "", fmt.Errorf("disk %s not found on VM %q", diskID, cur.Name)
		}
		if isRunning && !isHotpluggableDiskController(target.Controller) {
			m.mu.Unlock()
			return "", fmt.Errorf("cannot hot-unplug %s disk (%s) while VM is running; stop the VM first", target.Controller, diskID)
		}
		hostPath, _ := m.resolveDiskHostPathLocked(cur, target)
		m.mu.Unlock()

		if isRunning && rs != nil && rs.QMP != nil {
			m.updateOperation(opID, "Hot-unplugging disk via QMP", 45, -1, -1, -1, -1, fmt.Sprintf("Detaching %s from running VM", diskID))
			if err := m.qmpHotRemoveDisk(ctx, rs.QMP, diskID); err != nil {
				return "", err
			}
		}

		sz := target.SizeBytes
		if sz == 0 && hostPath != "" {
			if info, err := inspectDiskImageFile(hostPath); err == nil {
				sz = info.VirtualSize
			}
		}

		m.mu.Lock()
		cur = m.vms[vmUUID]
		if cur == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		kept = make([]VMDisk, 0, len(cur.Hardware.Disks))
		for _, d := range cur.Hardware.Disks {
			if d.ID != diskID {
				kept = append(kept, d)
			}
		}
		cur.Hardware.Disks = kept
		unusedID := nextUnusedDiskIDLocked(cur.Hardware.UnusedDisks)
		cur.Hardware.UnusedDisks = append(cur.Hardware.UnusedDisks, VMUnusedDisk{
			ID:           unusedID,
			DiskUUID:     target.DiskUUID,
			StorageID:    target.StorageID,
			StorageGroup: target.StorageGroup,
			VolumeRef:    target.VolumeRef,
			CustomPath:   target.CustomPath,
			Format:       target.Format,
			SizeBytes:    sz,
		})
		cur.Generation++
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		vmDir, _ := m.resolveVMDirLocked(cur)
		vmsCopy := cloneVMsMap(m.vms)
		cfgCopy := cloneVMConfig(cur)
		m.mu.Unlock()

		_ = m.store.SaveVMs(vmsCopy)
		if vmDir != "" {
			_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Detached disk %s as %s on %q.", diskID, unusedID, cfgCopy.Name))
		return fmt.Sprintf("Detached %s -> %s", diskID, unusedID), nil
	})
}

// AttachUnusedDiskRequest configures controller and options when re-attaching an unused disk.
type AttachUnusedDiskRequest struct {
	Controller       string  `json:"controller"`
	Cache            string  `json:"cache,omitempty"`
	AIO              string  `json:"aio,omitempty"`
	Discard          bool    `json:"discard,omitempty"`
	IOThread         bool    `json:"iothread,omitempty"`
	SSDEmulation     bool    `json:"ssd_emulation,omitempty"`
	ReadOnly         bool    `json:"readonly,omitempty"`
	Backup           bool    `json:"backup"`
	ReadMBps         float64 `json:"read_mbps,omitempty"`
	WriteMBps        float64 `json:"write_mbps,omitempty"`
	ReadMaxBurstMB   float64 `json:"read_max_burst_mb,omitempty"`
	WriteMaxBurstMB  float64 `json:"write_max_burst_mb,omitempty"`
	ReadIOPS         int     `json:"read_iops,omitempty"`
	WriteIOPS        int     `json:"write_iops,omitempty"`
	ReadMaxBurstIOPS int     `json:"read_max_burst_iops,omitempty"`
	WriteMaxBurstIOPS int    `json:"write_max_burst_iops,omitempty"`
	MaxIOPS          int     `json:"max_iops,omitempty"`
}

// AttachUnusedDisk attaches an unused disk back to the VM (with QMP hotplug when running on VirtIO/SCSI).
func (m *Manager) AttachUnusedDisk(ctx context.Context, vmUUID, unusedID string, req AttachUnusedDiskRequest, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.runTrackedSync("disk_attach", fmt.Sprintf("Attach %s (%s)", unusedID, vmName), "attach", "", "disk", unusedID, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		m.runMu.RLock()
		rs := m.running[vmUUID]
		isRunning := rs != nil && (rs.Status == "running" || rs.Status == "paused" || rs.Status == "starting")
		m.runMu.RUnlock()

		ctrl := strings.TrimSpace(req.Controller)
		if ctrl == "" {
			ctrl = "virtio-scsi-single"
		}
		if isRunning && !isHotpluggableDiskController(ctrl) {
			return "", fmt.Errorf("cannot hot-attach %s disk while VM is running; use VirtIO or VirtIO-SCSI", ctrl)
		}

		m.mu.Lock()
		cur, ok := m.vms[vmUUID]
		if !ok {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		var target *VMUnusedDisk
		for i := range cur.Hardware.UnusedDisks {
			if cur.Hardware.UnusedDisks[i].ID == unusedID {
				u := cur.Hardware.UnusedDisks[i]
				target = &u
				break
			}
		}
		if target == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("unused disk %s not found on VM %q", unusedID, cur.Name)
		}
		newSlot := nextAvailableDiskSlotLocked(cur.Hardware.Disks, ctrl, "")
		if isRunning && rs != nil && rs.QMP != nil {
			peripherals := qmpPeripheralNames(ctx, rs.QMP)
			if peripherals[newSlot] {
				prefix := normalizeDiskPrefix(ctrl)
				used := make(map[string]bool, len(cur.Hardware.Disks)+len(peripherals))
				for _, d := range cur.Hardware.Disks {
					used[d.ID] = true
				}
				for p := range peripherals {
					used[p] = true
				}
				for i := 0; i < 32; i++ {
					cand := fmt.Sprintf("%s%d", prefix, i)
					if !used[cand] {
						newSlot = cand
						break
					}
				}
			}
		}
		isQ35 := strings.EqualFold(cur.Hardware.Machine, "q35")
		attached := VMDisk{
			ID:           newSlot,
			DiskUUID:     target.DiskUUID,
			StorageID:    target.StorageID,
			StorageGroup: target.StorageGroup,
			VolumeRef:    target.VolumeRef,
			CustomPath:   target.CustomPath,
			Format:       target.Format,
			SizeBytes:    target.SizeBytes,
			Controller:   ctrl,
			Cache:            req.Cache,
			AIO:              req.AIO,
			Discard:          req.Discard,
			IOThread:         req.IOThread,
			SSDEmulation:     req.SSDEmulation,
			ReadOnly:         req.ReadOnly,
			Backup:           req.Backup,
			ReadMBps:         req.ReadMBps,
			WriteMBps:        req.WriteMBps,
			ReadMaxBurstMB:   req.ReadMaxBurstMB,
			WriteMaxBurstMB:  req.WriteMaxBurstMB,
			ReadIOPS:         req.ReadIOPS,
			WriteIOPS:        req.WriteIOPS,
			ReadMaxBurstIOPS: req.ReadMaxBurstIOPS,
			WriteMaxBurstIOPS: req.WriteMaxBurstIOPS,
			MaxIOPS:          req.MaxIOPS,
		}
		hostPath, herr := m.resolveDiskHostPathLocked(cur, attached)
		sid := attached.StorageID
		if sid == "" {
			sid = cur.StorageID
		}
		ds := m.datastores[sid]
		vmDirRel := cur.VMDirRel
		if vmDirRel == "" {
			vmDirRel = fmt.Sprintf("vms/%s", cur.UUID)
		}
		m.mu.Unlock()
		if herr != nil {
			return "", herr
		}

		// Standardize disk location: relocate into <ds.Path>/<vm_dir_rel>/disks/disk-<uuid>.<fmt> if needed.
		if ds != nil && ds.Path != "" && hostPath != "" {
			canonicalDir := filepath.Join(ds.Path, vmDirRel, "disks")
			if filepath.Clean(filepath.Dir(hostPath)) != filepath.Clean(canonicalDir) || attached.DiskUUID == "" || attached.CustomPath != "" {
				fmtStr := strings.ToLower(strings.TrimSpace(attached.Format))
				if fmtStr != "raw" {
					fmtStr = "qcow2"
				}
				if attached.DiskUUID == "" {
					attached.DiskUUID = generateUUIDv4()
				}
				fileName := fmt.Sprintf("disk-%s.%s", attached.DiskUUID, fmtStr)
				dstPath := filepath.Join(canonicalDir, fileName)
				if err := os.MkdirAll(canonicalDir, 0o755); err != nil {
					return "", err
				}
				_ = storage.EnsureNOCOWDir(canonicalDir)
				if filepath.Clean(hostPath) != filepath.Clean(dstPath) {
					m.updateOperation(opID, "Standardizing disk location", 30, -1, -1, -1, -1, fileName)
					if err := os.Rename(hostPath, dstPath); err != nil {
						if cerr := m.runQemuImgConvertWithProgress(ctx, opID, fmtStr, hostPath, dstPath); cerr != nil {
							_ = os.Remove(dstPath)
							return "", cerr
						}
						_ = os.Remove(hostPath)
					}
					hostPath = dstPath
				}
				attached.StorageID = ds.ID
				attached.VolumeRef = filepath.ToSlash(filepath.Join(vmDirRel, "disks", fileName))
				attached.CustomPath = ""
			}
		}

		if isRunning && rs != nil && rs.QMP != nil {
			m.updateOperation(opID, "Hot-plugging disk via QMP", 50, -1, -1, -1, -1, fmt.Sprintf("Attaching %s as %s", unusedID, newSlot))
			if err := m.qmpHotAddDisk(ctx, rs.QMP, isQ35, attached, hostPath); err != nil {
				return "", err
			}
		}

		m.mu.Lock()
		cur = m.vms[vmUUID]
		if cur == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		keptUnused := make([]VMUnusedDisk, 0, len(cur.Hardware.UnusedDisks))
		for _, u := range cur.Hardware.UnusedDisks {
			if u.ID != unusedID {
				keptUnused = append(keptUnused, u)
			}
		}
		cur.Hardware.UnusedDisks = keptUnused
		cur.Hardware.Disks = append(cur.Hardware.Disks, attached)
		cur.Generation++
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		vmDir, _ := m.resolveVMDirLocked(cur)
		vmsCopy := cloneVMsMap(m.vms)
		cfgCopy := cloneVMConfig(cur)
		m.mu.Unlock()

		_ = m.store.SaveVMs(vmsCopy)
		if vmDir != "" {
			_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
		}
		m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Attached %s as %s on %q.", unusedID, newSlot, cfgCopy.Name))
		return fmt.Sprintf("Attached %s as %s", unusedID, newSlot), nil
	})
}

// StartDeleteUnusedDiskOperation enqueues an asynchronous deletion task for an unused VM disk.
func (m *Manager) StartDeleteUnusedDiskOperation(_ context.Context, vmUUID, unusedID, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	cur, ok := m.vms[vmUUID]
	if !ok || cur == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	vmName := cur.Name
	storageID := ""
	found := false
	for _, u := range cur.Hardware.UnusedDisks {
		if u.ID == unusedID {
			found = true
			storageID = u.StorageID
			if storageID == "" {
				storageID = cur.StorageID
			}
			break
		}
	}
	m.mu.RUnlock()
	if !found {
		return nil, fmt.Errorf("unused disk %s not found on VM %q", unusedID, vmName)
	}

	return m.enqueueTrackedOperation("disk_delete", fmt.Sprintf("Delete unused disk %s (%s)", unusedID, vmName), "delete", storageID, "disk", unusedID, "", vmUUID, vmName, actor, false, false, func(opID string, _ context.Context) (string, error) {
		m.mu.Lock()
		cur, ok := m.vms[vmUUID]
		if !ok || cur == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		var target *VMUnusedDisk
		kept := make([]VMUnusedDisk, 0, len(cur.Hardware.UnusedDisks))
		for _, u := range cur.Hardware.UnusedDisks {
			if u.ID == unusedID {
				cp := u
				target = &cp
				continue
			}
			kept = append(kept, u)
		}
		if target == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("unused disk %s not found on VM %q", unusedID, cur.Name)
		}
		hostPath, _ := m.resolveDiskHostPathLocked(cur, VMDisk{
			ID:         target.ID,
			StorageID:  target.StorageID,
			VolumeRef:  target.VolumeRef,
			CustomPath: target.CustomPath,
		})
		m.mu.Unlock()

		m.updateOperation(opID, "Deleting disk image file", 35, -1, -1, -1, -1, hostPath)
		if hostPath != "" {
			if err := os.Remove(hostPath); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}

		m.mu.Lock()
		if cur2, ok2 := m.vms[vmUUID]; ok2 && cur2 != nil {
			kept2 := make([]VMUnusedDisk, 0, len(cur2.Hardware.UnusedDisks))
			for _, u := range cur2.Hardware.UnusedDisks {
				if u.ID != unusedID {
					kept2 = append(kept2, u)
				}
			}
			cur2.Hardware.UnusedDisks = kept2
			cur2.Generation++
			cur2.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			vmDir, _ := m.resolveVMDirLocked(cur2)
			vmsCopy := cloneVMsMap(m.vms)
			cfgCopy := cloneVMConfig(cur2)
			m.mu.Unlock()
			_ = m.store.SaveVMs(vmsCopy)
			if vmDir != "" {
				_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
			}
		} else {
			m.mu.Unlock()
		}
		m.appendLog("Warning", actor, vmUUID, fmt.Sprintf("Permanently deleted unused disk %s (%s) from %q.", unusedID, filepath.Base(hostPath), vmName))
		return fmt.Sprintf("Deleted %s", unusedID), nil
	})
}

// DeleteUnusedDisk permanently deletes an unused disk's backing file from storage.
func (m *Manager) DeleteUnusedDisk(_ context.Context, vmUUID, unusedID, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.runTrackedSync("disk_delete", fmt.Sprintf("Delete unused disk %s (%s)", unusedID, vmName), "delete", "", "disk", unusedID, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		m.mu.Lock()
		cur, ok := m.vms[vmUUID]
		if !ok {
			m.mu.Unlock()
			return "", fmt.Errorf("VM %s not found", vmUUID)
		}
		var target *VMUnusedDisk
		kept := make([]VMUnusedDisk, 0, len(cur.Hardware.UnusedDisks))
		for _, u := range cur.Hardware.UnusedDisks {
			if u.ID == unusedID {
				cp := u
				target = &cp
				continue
			}
			kept = append(kept, u)
		}
		if target == nil {
			m.mu.Unlock()
			return "", fmt.Errorf("unused disk %s not found on VM %q", unusedID, cur.Name)
		}
		hostPath, _ := m.resolveDiskHostPathLocked(cur, VMDisk{
			ID:         target.ID,
			StorageID:  target.StorageID,
			VolumeRef:  target.VolumeRef,
			CustomPath: target.CustomPath,
		})
		cur.Hardware.UnusedDisks = kept
		cur.Generation++
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		vmDir, _ := m.resolveVMDirLocked(cur)
		vmsCopy := cloneVMsMap(m.vms)
		cfgCopy := cloneVMConfig(cur)
		m.mu.Unlock()

		m.updateOperation(opID, "Deleting disk image file", 50, -1, -1, -1, -1, hostPath)
		if hostPath != "" {
			if err := os.Remove(hostPath); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}
		_ = m.store.SaveVMs(vmsCopy)
		if vmDir != "" {
			_ = m.store.WriteFolderVMConfig(vmDir, cfgCopy)
		}
		m.appendLog("Warning", actor, vmUUID, fmt.Sprintf("Permanently deleted unused disk %s (%s) from %q.", unusedID, filepath.Base(hostPath), cfgCopy.Name))
		return fmt.Sprintf("Deleted %s", unusedID), nil
	})
}

func (m *Manager) reconcileUnusedDisksLocked(cfg *VMConfig) bool {
	if cfg == nil {
		return false
	}
	vmDir, err := m.resolveVMDirLocked(cfg)
	if err != nil || vmDir == "" {
		return false
	}
	disksDir := filepath.Join(vmDir, "disks")
	entries, err := os.ReadDir(disksDir)
	if err != nil {
		return false
	}
	known := make(map[string]bool)
	for _, d := range cfg.Hardware.Disks {
		if hp, err := m.resolveDiskHostPathLocked(cfg, d); err == nil && hp != "" {
			known[filepath.Clean(hp)] = true
		}
	}
	for _, u := range cfg.Hardware.UnusedDisks {
		if hp, err := m.resolveDiskHostPathLocked(cfg, VMDisk{ID: u.ID, StorageID: u.StorageID, VolumeRef: u.VolumeRef, CustomPath: u.CustomPath}); err == nil && hp != "" {
			known[filepath.Clean(hp)] = true
		}
	}
	changed := false
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		lowName := strings.ToLower(ent.Name())
		if strings.HasPrefix(ent.Name(), ".") || strings.HasSuffix(lowName, ".part") || strings.HasSuffix(lowName, ".tmp") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(ent.Name()))
		if ext != ".qcow2" && ext != ".raw" && ext != ".img" {
			continue
		}
		full := filepath.Clean(filepath.Join(disksDir, ent.Name()))
		if known[full] || m.isInFlightPath(full) {
			continue
		}
		fmtStr := strings.TrimPrefix(ext, ".")
		if fmtStr == "img" {
			fmtStr = "raw"
		}
		var sz uint64
		if info, ierr := inspectDiskImageFile(full); ierr == nil {
			sz = info.VirtualSize
			if info.Format != "" {
				fmtStr = info.Format
			}
		} else if st, serr := ent.Info(); serr == nil {
			sz = uint64(st.Size())
		}
		uid := nextUnusedDiskIDLocked(cfg.Hardware.UnusedDisks)
		diskUUID := ""
		baseNoExt := strings.TrimSuffix(ent.Name(), ext)
		if strings.HasPrefix(baseNoExt, "disk-") && len(baseNoExt) > 10 {
			diskUUID = strings.TrimPrefix(baseNoExt, "disk-")
		}
		u := VMUnusedDisk{
			ID:        uid,
			DiskUUID:  diskUUID,
			StorageID: cfg.StorageID,
			Format:    fmtStr,
			SizeBytes: sz,
		}
		if cfg.PathMode == "datastore" && cfg.VMDirRel != "" {
			u.VolumeRef = filepath.Join(cfg.VMDirRel, "disks", ent.Name())
		} else {
			u.CustomPath = full
		}
		cfg.Hardware.UnusedDisks = append(cfg.Hardware.UnusedDisks, u)
		known[full] = true
		changed = true
	}
	return changed
}

func (m *Manager) reconcileAllUnusedDisks() {
	m.mu.Lock()
	anyChanged := false
	for _, cfg := range m.vms {
		if m.reconcileUnusedDisksLocked(cfg) {
			anyChanged = true
			if vmDir, err := m.resolveVMDirLocked(cfg); err == nil && vmDir != "" {
				_ = m.store.WriteFolderVMConfig(vmDir, cfg)
			}
		}
	}
	var vmsCopy map[string]*VMConfig
	if anyChanged {
		vmsCopy = cloneVMsMap(m.vms)
	}
	m.mu.Unlock()
	if anyChanged {
		_ = m.store.SaveVMs(vmsCopy)
	}
}

func (m *Manager) EnsureDiskStorageProvisioned(cfg *VMConfig, d *VMDisk, vmDir string) error {
	_ = storage.EnsureNOCOWDir(filepath.Join(vmDir, "disks"))
	return nil
}

// ReassignDiskRequest moves an unused VM disk (or orphan datastore disk) to another VM, optionally attaching it.
type ReassignDiskRequest struct {
	SourceVMUUID    string `json:"source_vm_uuid,omitempty"`
	SourceVMID      int    `json:"source_vmid,omitempty"`
	UnusedID        string `json:"unused_id,omitempty"`
	SourceStorageID string `json:"source_storage_id,omitempty"`
	FilePath        string `json:"file_path,omitempty"`
	TargetVMUUID    string `json:"target_vm_uuid"`
	TargetVMID      int    `json:"target_vmid,omitempty"`
	Attach          bool   `json:"attach"`
	Controller      string `json:"controller,omitempty"`
	Cache           string `json:"cache,omitempty"`
	Discard         bool   `json:"discard,omitempty"`
	IOThread        bool   `json:"iothread,omitempty"`
	Backup          bool   `json:"backup"`
}

// StartReassignDiskOperation moves an unused or orphan disk into TargetVMUUID's folder and registers it (or attaches it live).
func (m *Manager) StartReassignDiskOperation(req ReassignDiskRequest, actor string) (*VMOperation, error) {
	targetUUID := strings.ToLower(strings.TrimSpace(req.TargetVMUUID))
	if targetUUID == "" && req.TargetVMID > 0 {
		if resolved, err := m.ResolveVMUUID(strconv.Itoa(req.TargetVMID)); err == nil {
			targetUUID = resolved
		}
	}
	if targetUUID == "" {
		return nil, errors.New("target_vm_uuid is required")
	}
	if err := m.checkVMEditAllowed(targetUUID); err != nil {
		return nil, err
	}
	sourceUUID := strings.ToLower(strings.TrimSpace(req.SourceVMUUID))
	if sourceUUID == "" && req.SourceVMID > 0 {
		if resolved, err := m.ResolveVMUUID(strconv.Itoa(req.SourceVMID)); err == nil {
			sourceUUID = resolved
		}
	}
	if sourceUUID != "" && sourceUUID == targetUUID {
		return nil, errors.New("source and target VM cannot be the same")
	}
	if sourceUUID != "" {
		if err := m.checkVMEditAllowed(sourceUUID); err != nil {
			return nil, err
		}
	}
	ctrl := strings.TrimSpace(req.Controller)
	if ctrl == "" {
		ctrl = "virtio-scsi-single"
	}

	m.runMu.RLock()
	targetRS := m.running[targetUUID]
	targetRunning := targetRS != nil && (targetRS.Status == "running" || targetRS.Status == "paused" || targetRS.Status == "starting")
	m.runMu.RUnlock()
	if req.Attach && targetRunning && !isHotpluggableDiskController(ctrl) {
		return nil, fmt.Errorf("cannot hot-attach %s disk while target VM is running; use VirtIO or VirtIO-SCSI", ctrl)
	}

	m.mu.RLock()
	targetVM := m.vms[targetUUID]
	if targetVM == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("target VM %s not found", targetUUID)
	}
	targetVMName := targetVM.Name
	targetVMDir, err := m.resolveVMDirLocked(targetVM)
	if err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	targetVMDirRel := targetVM.VMDirRel
	isQ35 := strings.EqualFold(targetVM.Hardware.Machine, "q35")

	var srcPath, diskUUID, diskFmt, diskStorageID, diskStorageGroup string
	var diskSize uint64
	if sourceUUID != "" {
		srcVM := m.vms[sourceUUID]
		if srcVM == nil {
			m.mu.RUnlock()
			return nil, fmt.Errorf("source VM %s not found", sourceUUID)
		}
		var foundUnused *VMUnusedDisk
		for i := range srcVM.Hardware.UnusedDisks {
			if srcVM.Hardware.UnusedDisks[i].ID == req.UnusedID {
				u := srcVM.Hardware.UnusedDisks[i]
				foundUnused = &u
				break
			}
		}
		if foundUnused == nil {
			m.mu.RUnlock()
			return nil, fmt.Errorf("unused disk %q not found on VM %q (detach active disks first)", req.UnusedID, srcVM.Name)
		}
		srcPath, err = m.resolveDiskHostPathLocked(srcVM, VMDisk{
			ID:         foundUnused.ID,
			StorageID:  foundUnused.StorageID,
			VolumeRef:  foundUnused.VolumeRef,
			CustomPath: foundUnused.CustomPath,
		})
		if err != nil {
			m.mu.RUnlock()
			return nil, err
		}
		diskUUID = foundUnused.DiskUUID
		diskFmt = foundUnused.Format
		diskStorageID = foundUnused.StorageID
		diskStorageGroup = foundUnused.StorageGroup
		diskSize = foundUnused.SizeBytes
	} else {
		clean, verr := ValidateVMFolderPath(req.FilePath)
		if verr != nil {
			m.mu.RUnlock()
			return nil, verr
		}
		srcPath = clean
		diskStorageID = req.SourceStorageID
		if diskStorageID == "" {
			diskStorageID = targetVM.StorageID
		}
		// Ensure not already attached to any VM
		for _, v := range m.vms {
			for _, d := range v.Hardware.Disks {
				if hp, herr := m.resolveDiskHostPathLocked(v, d); herr == nil && filepath.Clean(hp) == filepath.Clean(srcPath) {
					m.mu.RUnlock()
					return nil, fmt.Errorf("disk %s is already attached to VM %q", filepath.Base(srcPath), v.Name)
				}
			}
		}
	}
	diskDS := m.datastores[diskStorageID]
	if diskDS == nil || diskDS.Path == "" {
		diskStorageID = targetVM.StorageID
		diskDS = m.datastores[diskStorageID]
	}
	targetDSPath := ""
	if diskDS != nil {
		targetDSPath = diskDS.Path
		if diskStorageGroup == "" {
			diskStorageGroup = diskDS.StorageGroup
		}
	}
	m.mu.RUnlock()

	if _, serr := os.Stat(srcPath); serr != nil {
		return nil, fmt.Errorf("source disk file %s not found: %w", srcPath, serr)
	}
	if diskFmt == "" || diskSize == 0 {
		if info, ierr := inspectDiskImageFile(srcPath); ierr == nil {
			if diskFmt == "" {
				diskFmt = info.Format
			}
			if diskSize == 0 {
				diskSize = info.VirtualSize
			}
		}
	}
	if diskFmt != "raw" {
		diskFmt = "qcow2"
	}
	if diskUUID == "" {
		diskUUID = generateUUIDv4()
	}
	fileName := fmt.Sprintf("disk-%s.%s", diskUUID, diskFmt)
	if targetVMDirRel == "" {
		targetVMDirRel = fmt.Sprintf("vms/%s", targetUUID)
	}
	var dstPath, newRel, newCustom string
	if targetDSPath != "" {
		newRel = filepath.ToSlash(filepath.Join(targetVMDirRel, "disks", fileName))
		dstPath = filepath.Join(targetDSPath, newRel)
	} else {
		dstPath = filepath.Join(targetVMDir, "disks", fileName)
		newCustom = dstPath
	}

	targetLabel := req.UnusedID
	if targetLabel == "" {
		targetLabel = filepath.Base(srcPath)
	}
	title := fmt.Sprintf("Reassign disk %s -> %s", targetLabel, targetVMName)
	return m.enqueueTrackedOperation("disk_reassign", title, "reassign", diskStorageID, "disk", targetLabel, diskStorageID, targetUUID, targetVMName, actor, true, true, func(opID string, opCtx context.Context) (string, error) {
		m.updateOperation(opID, "Moving disk file to target VM", 20, -1, -1, -1, -1, fmt.Sprintf("%s -> %s", srcPath, dstPath))
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return "", err
		}
		_ = storage.EnsureNOCOWDir(filepath.Dir(dstPath))
		if filepath.Clean(srcPath) != filepath.Clean(dstPath) {
			if err := os.Rename(srcPath, dstPath); err != nil {
				if cerr := m.runQemuImgConvertWithProgress(opCtx, opID, diskFmt, srcPath, dstPath); cerr != nil {
					_ = os.Remove(dstPath)
					return "", cerr
				}
				_ = os.Remove(srcPath)
			}
		}

		// Remove from source VM if applicable
		if sourceUUID != "" {
			m.mu.Lock()
			if srcVM := m.vms[sourceUUID]; srcVM != nil {
				kept := make([]VMUnusedDisk, 0, len(srcVM.Hardware.UnusedDisks))
				for _, u := range srcVM.Hardware.UnusedDisks {
					if u.ID != req.UnusedID {
						kept = append(kept, u)
					}
				}
				srcVM.Hardware.UnusedDisks = kept
				srcVM.Generation++
				srcDir, _ := m.resolveVMDirLocked(srcVM)
				srcCopy := cloneVMConfig(srcVM)
				m.mu.Unlock()
				if srcDir != "" {
					_ = m.store.WriteFolderVMConfig(srcDir, srcCopy)
				}
			} else {
				m.mu.Unlock()
			}
		}

		// Add to target VM (and hot-attach if requested & running)
		var attachedSlot string
		if req.Attach {
			m.mu.Lock()
			tVM := m.vms[targetUUID]
			if tVM == nil {
				m.mu.Unlock()
				return "", fmt.Errorf("target VM %s disappeared", targetUUID)
			}
			attachedSlot = nextAvailableDiskSlotLocked(tVM.Hardware.Disks, ctrl, "")
			newDisk := VMDisk{
				ID:           attachedSlot,
				DiskUUID:     diskUUID,
				StorageID:    diskStorageID,
				StorageGroup: diskStorageGroup,
				VolumeRef:    newRel,
				CustomPath:   newCustom,
				Format:       diskFmt,
				SizeBytes:    diskSize,
				Controller:   ctrl,
				Cache:        req.Cache,
				Discard:      req.Discard,
				IOThread:     req.IOThread,
				Backup:       req.Backup,
			}
			m.mu.Unlock()

			m.runMu.RLock()
			curRS := m.running[targetUUID]
			curRunning := curRS != nil && (curRS.Status == "running" || curRS.Status == "paused" || curRS.Status == "starting")
			m.runMu.RUnlock()
			if curRunning && curRS != nil && curRS.QMP != nil {
				m.updateOperation(opID, "Hot-plugging disk into target VM", 75, -1, -1, -1, -1, attachedSlot)
				if qerr := m.qmpHotAddDisk(opCtx, curRS.QMP, isQ35, newDisk, dstPath); qerr != nil {
					return "", qerr
				}
			}

			m.mu.Lock()
			if tVM = m.vms[targetUUID]; tVM != nil {
				tVM.Hardware.Disks = append(tVM.Hardware.Disks, newDisk)
				tVM.Generation++
				tVM.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				tDir, _ := m.resolveVMDirLocked(tVM)
				vmsCopy := cloneVMsMap(m.vms)
				tCopy := cloneVMConfig(tVM)
				m.mu.Unlock()
				_ = m.store.SaveVMs(vmsCopy)
				if tDir != "" {
					_ = m.store.WriteFolderVMConfig(tDir, tCopy)
				}
			} else {
				m.mu.Unlock()
			}
			m.appendLog("Information", actor, targetUUID, fmt.Sprintf("Reassigned disk %s to %q as %s.", targetLabel, targetVMName, attachedSlot))
			return fmt.Sprintf("Reassigned to %s as %s", targetVMName, attachedSlot), nil
		}

		m.mu.Lock()
		if tVM := m.vms[targetUUID]; tVM != nil {
			uid := nextUnusedDiskIDLocked(tVM.Hardware.UnusedDisks)
			tVM.Hardware.UnusedDisks = append(tVM.Hardware.UnusedDisks, VMUnusedDisk{
				ID:           uid,
				DiskUUID:     diskUUID,
				StorageID:    diskStorageID,
				StorageGroup: diskStorageGroup,
				VolumeRef:    newRel,
				CustomPath:   newCustom,
				Format:       diskFmt,
				SizeBytes:    diskSize,
			})
			tVM.Generation++
			tVM.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			tDir, _ := m.resolveVMDirLocked(tVM)
			vmsCopy := cloneVMsMap(m.vms)
			tCopy := cloneVMConfig(tVM)
			m.mu.Unlock()
			_ = m.store.SaveVMs(vmsCopy)
			if tDir != "" {
				_ = m.store.WriteFolderVMConfig(tDir, tCopy)
			}
			attachedSlot = uid
		} else {
			m.mu.Unlock()
		}
		m.appendLog("Information", actor, targetUUID, fmt.Sprintf("Reassigned disk %s to %q (%s).", targetLabel, targetVMName, attachedSlot))
		return fmt.Sprintf("Reassigned to %s (%s)", targetVMName, attachedSlot), nil
	})
}
