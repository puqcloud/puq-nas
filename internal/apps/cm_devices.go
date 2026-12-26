// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/drivers"
	"github.com/puqcloud/puq-nas/internal/hwclaim"
)

// ListHostDevices discovers GPU, input, bluetooth, USB, serial, video, audio, optical, and virtual devices.
func (m *Manager) ListHostDevices(ctx context.Context) []CMDeviceItem {
	inUseMap := m.collectContainerDeviceUsage(ctx)
	var items []CMDeviceItem

	// 1. GPUs from Driver Manager CDI + DRM render nodes
	gpuTargets := drivers.DiscoverHostGPUTargets("/sys", "/dev", "/proc", "/var/run/cdi")
	seenGPU := make(map[string]bool)
	for _, g := range gpuTargets {
		if seenGPU[g.CDIDevice] {
			continue
		}
		seenGPU[g.CDIDevice] = true
		hostPath := strings.Join(g.DeviceNodes, ",")
		if hostPath == "" {
			hostPath = g.RenderNode
		}
		if hostPath == "" {
			hostPath = g.CDIDevice
		}
		var groups []string
		if strings.HasPrefix(g.CDIDevice, "intel.com/") || strings.HasPrefix(g.CDIDevice, "amd.com/") || strings.Contains(hostPath, "/dev/dri") {
			groups = []string{"render", "video"}
		}
		items = append(items, CMDeviceItem{
			ID:            "gpu:" + g.CDIDevice,
			Category:      "gpu",
			Name:          g.Label,
			HostPath:      hostPath,
			ContainerPath: hostPath,
			Vendor:        g.Vendor,
			Details:       fmt.Sprintf("CDI target: %s", g.CDIDevice),
			GroupAdd:      groups,
			CDITarget:     g.CDIDevice,
			InUseBy:       inUseMap[g.CDIDevice],
		})
	}
	if entries, err := filepath.Glob("/dev/dri/renderD*"); err == nil {
		sort.Strings(entries)
		for _, p := range entries {
			id := "drm:" + filepath.Base(p)
			if seenGPU[id] {
				continue
			}
			items = append(items, CMDeviceItem{
				ID:            id,
				Category:      "gpu",
				Name:          "DRM Render Node (" + filepath.Base(p) + ")",
				HostPath:      p,
				ContainerPath: p,
				Details:       "Direct VA-API / Vulkan / OpenCL device",
				GroupAdd:      []string{"render", "video"},
				InUseBy:       inUseMap[p],
			})
		}
	}
	if _, err := os.Stat("/dev/kfd"); err == nil {
		items = append(items, CMDeviceItem{
			ID:            "drm:kfd",
			Category:      "gpu",
			Name:          "AMD ROCm Compute (/dev/kfd)",
			HostPath:      "/dev/kfd",
			ContainerPath: "/dev/kfd",
			Vendor:        "amd",
			GroupAdd:      []string{"render", "video"},
			InUseBy:       inUseMap["/dev/kfd"],
		})
	}

	// 2. Input devices (/dev/input/by-id/*, js*, hidraw*, uinput)
	if byID, err := filepath.Glob("/dev/input/by-id/*"); err == nil {
		sort.Strings(byID)
		for _, p := range byID {
			base := filepath.Base(p)
			resolved, _ := filepath.EvalSymlinks(p)
			name := readInputDeviceName(resolved)
			if name == "" {
				name = base
			}
			kind := "Input"
			low := strings.ToLower(base + " " + name)
			switch {
			case strings.Contains(low, "kbd") || strings.Contains(low, "keyboard"):
				kind = "Keyboard"
			case strings.Contains(low, "mouse"):
				kind = "Mouse"
			case strings.Contains(low, "joystick") || strings.Contains(low, "gamepad") || strings.Contains(low, "controller"):
				kind = "Gamepad"
			}
			items = append(items, CMDeviceItem{
				ID:            "input:" + base,
				Category:      "input",
				Name:          fmt.Sprintf("%s (%s)", name, kind),
				HostPath:      p,
				ContainerPath: p,
				Details:       resolved,
				InUseBy:       inUseMap[p],
			})
		}
	}
	if jsDevs, err := filepath.Glob("/dev/input/js*"); err == nil {
		sort.Strings(jsDevs)
		for _, p := range jsDevs {
			items = append(items, CMDeviceItem{
				ID:            "input:" + filepath.Base(p),
				Category:      "input",
				Name:          "Joystick (" + filepath.Base(p) + ")",
				HostPath:      p,
				ContainerPath: p,
				InUseBy:       inUseMap[p],
			})
		}
	}
	if hidDevs, err := filepath.Glob("/dev/hidraw*"); err == nil {
		sort.Strings(hidDevs)
		for _, p := range hidDevs {
			items = append(items, CMDeviceItem{
				ID:            "hid:" + filepath.Base(p),
				Category:      "input",
				Name:          "HID Raw (" + filepath.Base(p) + ")",
				HostPath:      p,
				ContainerPath: p,
				InUseBy:       inUseMap[p],
			})
		}
	}
	if _, err := os.Stat("/dev/uinput"); err == nil {
		items = append(items, CMDeviceItem{
			ID:            "input:uinput",
			Category:      "input",
			Name:          "Virtual Input (/dev/uinput)",
			HostPath:      "/dev/uinput",
			ContainerPath: "/dev/uinput",
			InUseBy:       inUseMap["/dev/uinput"],
		})
	}

	// 3. Bluetooth adapters
	if hcis, err := filepath.Glob("/sys/class/bluetooth/hci*"); err == nil {
		sort.Strings(hcis)
		for _, h := range hcis {
			name := filepath.Base(h)
			addr := readTrimmedSysfs(filepath.Join(h, "address"))
			items = append(items, CMDeviceItem{
				ID:            "bt:" + name,
				Category:      "bluetooth",
				Name:          "Bluetooth Controller (" + name + ")",
				HostPath:      "/dev/bus/usb",
				ContainerPath: "/dev/bus/usb",
				Details:       addr,
			})
		}
	}

	// 4. USB devices from /sys/bus/usb/devices
	if usbDirs, err := filepath.Glob("/sys/bus/usb/devices/*"); err == nil {
		sort.Strings(usbDirs)
		for _, d := range usbDirs {
			base := filepath.Base(d)
			if strings.Contains(base, ":") || strings.HasPrefix(base, "usb") {
				continue
			}
			vid := readTrimmedSysfs(filepath.Join(d, "idVendor"))
			pid := readTrimmedSysfs(filepath.Join(d, "idProduct"))
			busnum := readTrimmedSysfs(filepath.Join(d, "busnum"))
			devnum := readTrimmedSysfs(filepath.Join(d, "devnum"))
			if vid == "" || pid == "" || busnum == "" || devnum == "" {
				continue
			}
			if isBlockedUSBPassthroughDevice(d) {
				continue
			}
			bInt, err1 := strconv.Atoi(busnum)
			dInt, err2 := strconv.Atoi(devnum)
			if err1 != nil || err2 != nil {
				continue
			}
			devNode := fmt.Sprintf("/dev/bus/usb/%03d/%03d", bInt, dInt)
			if _, err := os.Stat(devNode); err != nil {
				continue
			}
			product := readTrimmedSysfs(filepath.Join(d, "product"))
			mfr := readTrimmedSysfs(filepath.Join(d, "manufacturer"))
			if product == "" {
				product = "USB Device " + vid + ":" + pid
			}
			items = append(items, CMDeviceItem{
				ID:            "usb:" + base,
				Category:      "usb",
				Name:          strings.TrimSpace(mfr + " " + product),
				HostPath:      devNode,
				ContainerPath: devNode,
				Vendor:        vid + ":" + pid,
				Details:       devNode,
				InUseBy:       inUseMap[devNode],
			})
		}
	}

	// 5. Serial / Zigbee / Z-Wave
	seenSerial := make(map[string]bool)
	if sByID, err := filepath.Glob("/dev/serial/by-id/*"); err == nil {
		sort.Strings(sByID)
		for _, p := range sByID {
			resolved, _ := filepath.EvalSymlinks(p)
			seenSerial[resolved] = true
			items = append(items, CMDeviceItem{
				ID:            "serial:" + filepath.Base(p),
				Category:      "serial",
				Name:          filepath.Base(p),
				HostPath:      p,
				ContainerPath: p,
				Details:       resolved,
				InUseBy:       inUseMap[p],
			})
		}
	}
	for _, pat := range []string{"/dev/ttyUSB*", "/dev/ttyACM*"} {
		if ttys, err := filepath.Glob(pat); err == nil {
			sort.Strings(ttys)
			for _, p := range ttys {
				if seenSerial[p] {
					continue
				}
				items = append(items, CMDeviceItem{
					ID:            "serial:" + filepath.Base(p),
					Category:      "serial",
					Name:          "Serial Port (" + filepath.Base(p) + ")",
					HostPath:      p,
					ContainerPath: p,
					InUseBy:       inUseMap[p],
				})
			}
		}
	}

	// 6. Video capture (/dev/video*)
	if vids, err := filepath.Glob("/dev/video*"); err == nil {
		sort.Strings(vids)
		for _, p := range vids {
			vname := readTrimmedSysfs(filepath.Join("/sys/class/video4linux", filepath.Base(p), "name"))
			if vname == "" {
				vname = "Video Device"
			}
			items = append(items, CMDeviceItem{
				ID:            "video:" + filepath.Base(p),
				Category:      "video",
				Name:          fmt.Sprintf("%s (%s)", vname, filepath.Base(p)),
				HostPath:      p,
				ContainerPath: p,
				GroupAdd:      []string{"video"},
				InUseBy:       inUseMap[p],
			})
		}
	}

	// 7. Audio (/dev/snd)
	if _, err := os.Stat("/dev/snd"); err == nil {
		items = append(items, CMDeviceItem{
			ID:            "audio:snd",
			Category:      "audio",
			Name:          "ALSA Sound Devices (/dev/snd)",
			HostPath:      "/dev/snd",
			ContainerPath: "/dev/snd",
			GroupAdd:      []string{"audio"},
			InUseBy:       inUseMap["/dev/snd"],
		})
	}

	// 8. Optical drives (/dev/sr*)
	if srs, err := filepath.Glob("/dev/sr*"); err == nil {
		sort.Strings(srs)
		for _, p := range srs {
			items = append(items, CMDeviceItem{
				ID:            "optical:" + filepath.Base(p),
				Category:      "optical",
				Name:          "Optical Drive (" + filepath.Base(p) + ")",
				HostPath:      p,
				ContainerPath: p,
				GroupAdd:      []string{"cdrom"},
				InUseBy:       inUseMap[p],
			})
		}
	}

	// 9. Virtual devices (/dev/net/tun, /dev/fuse)
	if _, err := os.Stat("/dev/net/tun"); err == nil {
		items = append(items, CMDeviceItem{
			ID:            "virtual:tun",
			Category:      "virtual",
			Name:          "TUN/TAP Network Tunnel (/dev/net/tun)",
			HostPath:      "/dev/net/tun",
			ContainerPath: "/dev/net/tun",
			InUseBy:       inUseMap["/dev/net/tun"],
		})
	}
	if _, err := os.Stat("/dev/fuse"); err == nil {
		items = append(items, CMDeviceItem{
			ID:            "virtual:fuse",
			Category:      "virtual",
			Name:          "FUSE Filesystem (/dev/fuse)",
			HostPath:      "/dev/fuse",
			ContainerPath: "/dev/fuse",
			InUseBy:       inUseMap["/dev/fuse"],
		})
	}

	return items
}

func (m *Manager) collectContainerDeviceUsage(ctx context.Context) map[string][]string {
	out := make(map[string][]string)
	for key, claim := range hwclaim.NewBroker("").List() {
		if claim.OwnerService == "vm" {
			label := "VM: " + claim.OwnerLabel
			out[key] = append(out[key], label)
			if strings.HasPrefix(key, "usb:") {
				out[strings.TrimPrefix(key, "usb:")] = append(out[strings.TrimPrefix(key, "usb:")], label)
			}
		}
	}
	if m.engine == nil {
		return out
	}
	rows, err := m.engine.ListContainers(ctx, false, "")
	if err != nil {
		return out
	}
	for _, r := range rows {
		if isAppScopedLabels(r.Labels) {
			continue
		}
		ins, err := m.engine.InspectContainer(ctx, r.ID)
		if err != nil {
			continue
		}
		cname := strings.TrimPrefix(ins.Name, "/")
		if cname == "" {
			cname = r.ID[:min(12, len(r.ID))]
		}
		for _, dev := range ins.HostConfig.Devices {
			if dev.PathOnHost != "" {
				out[dev.PathOnHost] = append(out[dev.PathOnHost], cname)
			}
		}
	}
	return out
}

func readInputDeviceName(devPath string) string {
	if devPath == "" {
		return ""
	}
	base := filepath.Base(devPath)
	return readTrimmedSysfs(filepath.Join("/sys/class/input", base, "device/name"))
}

func readTrimmedSysfs(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func isBlockedUSBPassthroughDevice(usbDevSysDir string) bool {
	devClass := strings.ToLower(readTrimmedSysfs(filepath.Join(usbDevSysDir, "bDeviceClass")))
	if devClass == "09" || devClass == "08" {
		return true
	}

	if blocks, _ := filepath.Glob(filepath.Join(usbDevSysDir, "*", "host*", "target*", "*", "block", "*")); len(blocks) > 0 {
		return true
	}
	if blocks, _ := filepath.Glob(filepath.Join(usbDevSysDir, "*", "block", "*")); len(blocks) > 0 {
		return true
	}

	ifaces, _ := filepath.Glob(filepath.Join(usbDevSysDir, filepath.Base(usbDevSysDir)+":*"))
	hasNonStorageInterface := false
	hasStorageOrHubInterface := false
	for _, iface := range ifaces {
		ifaceClass := strings.ToLower(readTrimmedSysfs(filepath.Join(iface, "bInterfaceClass")))
		driverLink, err := os.Readlink(filepath.Join(iface, "driver"))
		driverName := ""
		if err == nil {
			driverName = strings.ToLower(filepath.Base(driverLink))
		}
		if ifaceClass == "08" || ifaceClass == "09" || driverName == "usb-storage" || driverName == "uas" || driverName == "hub" {
			hasStorageOrHubInterface = true
		} else if ifaceClass != "" || driverName != "" {
			hasNonStorageInterface = true
		}
	}
	return hasStorageOrHubInterface && !hasNonStorageInterface
}

// ValidateUserDevicePath rejects dangerous host OS/pool block devices and raw docker.sock unless explicitly confirmed.
func ValidateUserDevicePath(hostPath string, allowDockerSock bool) error {
	clean := filepath.Clean(strings.TrimSpace(hostPath))
	if clean == "" || clean == "." {
		return errors.New("device path cannot be empty")
	}
	if clean == "/var/run/docker.sock" || clean == "/run/puqnas/docker/docker.sock" || strings.HasSuffix(clean, "/docker.sock") {
		if !allowDockerSock {
			return errors.New("mounting raw docker.sock is blocked by default; explicit confirmation is required")
		}
		return nil
	}
	base := filepath.Base(clean)
	if strings.HasPrefix(base, "md") || strings.HasPrefix(clean, "/dev/mapper/puq_") || strings.HasPrefix(clean, "/dev/mapper/puqvol_") {
		return fmt.Errorf("system or pool block device %s cannot be passed into a container", clean)
	}
	if strings.HasPrefix(base, "sd") || strings.HasPrefix(base, "nvme") || strings.HasPrefix(base, "vd") || strings.HasPrefix(base, "hd") {
		return fmt.Errorf("raw host block disk %s cannot be passed into a container", clean)
	}
	if !strings.HasPrefix(clean, "/dev/") {
		return fmt.Errorf("device path %s must reside under /dev/", clean)
	}
	return nil
}
