// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// VMBrowseRoot represents a NAS folder or mounted datastore root for the VMM file browser.
type VMBrowseRoot struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	VolumeID   string `json:"volume_id,omitempty"`
	VolumeName string `json:"volume_name,omitempty"`
	MountPath  string `json:"mount_path"`
	RealPath   string `json:"real_path"`
	Kind       string `json:"kind"` // "vm_storage" | "shared_folder" | "nfs" | "user_home"
	FreeBytes  uint64 `json:"free_bytes"`
}

// VMBrowseEntry represents a file or directory in the VMM host browser.
type VMBrowseEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsDir       bool   `json:"is_dir"`
	SizeBytes   int64  `json:"size_bytes"`
	IsDiskImage bool   `json:"is_disk_image"`
}

// ListVMBrowseRoots returns mounted @puq-vms, @shares/*, NFS datastores, and @homes/<actor> directories.
func (m *Manager) ListVMBrowseRoots(ctx context.Context, actor string) ([]VMBrowseRoot, error) {
	var roots []VMBrowseRoot
	seenPaths := map[string]bool{}

	if ov, err := m.fetchStorageLocations(ctx); err == nil && ov != nil {
		for _, v := range ov.Volumes {
			if !v.Mounted || strings.TrimSpace(v.MountPath) == "" {
				continue
			}
			volMount := filepath.Clean(v.MountPath)
			freeBytes := uint64(0)
			var st syscall.Statfs_t
			if syscall.Statfs(volMount, &st) == nil && st.Bsize > 0 {
				freeBytes = st.Bavail * uint64(st.Bsize)
			}

			// 1. @puq-vms
			vmPath := filepath.Join(volMount, "@puq-vms")
			if fi, serr := os.Stat(vmPath); serr == nil && fi.IsDir() {
				seenPaths[vmPath] = true
				roots = append(roots, VMBrowseRoot{
					ID:         "vms:" + v.VolumeID,
					Name:       fmt.Sprintf("VM Storage (%s)", v.Name),
					VolumeID:   v.VolumeID,
					VolumeName: v.Name,
					MountPath:  volMount,
					RealPath:   vmPath,
					Kind:       "vm_storage",
					FreeBytes:  freeBytes,
				})
			}

			// 2. @shares/*
			sharesDir := filepath.Join(volMount, "@shares")
			if entries, rErr := os.ReadDir(sharesDir); rErr == nil {
				for _, ent := range entries {
					if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") || ent.Name() == "#recycle" {
						continue
					}
					sharePath := filepath.Join(sharesDir, ent.Name())
					seenPaths[sharePath] = true
					roots = append(roots, VMBrowseRoot{
						ID:         "share:" + v.VolumeID + ":" + ent.Name(),
						Name:       fmt.Sprintf("%s (%s)", ent.Name(), v.Name),
						VolumeID:   v.VolumeID,
						VolumeName: v.Name,
						MountPath:  volMount,
						RealPath:   sharePath,
						Kind:       "shared_folder",
						FreeBytes:  freeBytes,
					})
				}
			}

			// 3. @homes/<actor>
			if actor != "" && actor != "guest" {
				homePath := filepath.Join(volMount, "@homes", actor)
				if fi, sErr := os.Stat(homePath); sErr == nil && fi.IsDir() {
					seenPaths[homePath] = true
					roots = append(roots, VMBrowseRoot{
						ID:         "home:" + v.VolumeID + ":" + actor,
						Name:       fmt.Sprintf("Home (%s)", v.Name),
						VolumeID:   v.VolumeID,
						VolumeName: v.Name,
						MountPath:  volMount,
						RealPath:   homePath,
						Kind:       "user_home",
						FreeBytes:  freeBytes,
					})
				}
			}
		}
	}

	// 4. Mounted NFS datastores
	m.mu.RLock()
	for _, ds := range m.datastores {
		if ds.Type == "nfs" && ds.Path != "" && isMountPoint(ds.Path) && !seenPaths[ds.Path] {
			_, _, freeBytes := statfsBytes(ds.Path)
			seenPaths[ds.Path] = true
			roots = append(roots, VMBrowseRoot{
				ID:        "nfs:" + ds.ID,
				Name:      fmt.Sprintf("%s (NFS)", ds.Name),
				MountPath: ds.Path,
				RealPath:  ds.Path,
				Kind:      "nfs",
				FreeBytes: freeBytes,
			})
		}
	}
	m.mu.RUnlock()

	sort.Slice(roots, func(i, j int) bool {
		order := map[string]int{"shared_folder": 0, "vm_storage": 1, "nfs": 2, "user_home": 3}
		if order[roots[i].Kind] != order[roots[j].Kind] {
			return order[roots[i].Kind] < order[roots[j].Kind]
		}
		return roots[i].Name < roots[j].Name
	})
	return roots, nil
}

// ListVMBrowseDir lists subdirectories and files inside a validated NAS/NFS path.
func (m *Manager) ListVMBrowseDir(dirPath string) ([]VMBrowseEntry, error) {
	clean, err := ValidateVMFolderPath(dirPath)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return nil, err
	}
	out := make([]VMBrowseEntry, 0, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "@") || name == "#recycle" {
			continue
		}
		full := filepath.Join(clean, name)
		fi, err := ent.Info()
		if err != nil {
			continue
		}
		low := strings.ToLower(name)
		isDisk := !ent.IsDir() && (strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".raw") ||
			strings.HasSuffix(low, ".img") || strings.HasSuffix(low, ".vmdk") ||
			strings.HasSuffix(low, ".vdi") || strings.HasSuffix(low, ".vhdx") ||
			strings.HasSuffix(low, ".iso") || strings.HasSuffix(low, ".ova") ||
			strings.HasSuffix(low, ".vma") || strings.HasSuffix(low, ".vma.zst") || strings.HasSuffix(low, ".vma.gz"))
		out = append(out, VMBrowseEntry{
			Name:        name,
			Path:        full,
			IsDir:       ent.IsDir(),
			SizeBytes:   fi.Size(),
			IsDiskImage: isDisk,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// CreateVMBrowseDir creates a subdirectory inside a validated NAS/NFS path.
func (m *Manager) CreateVMBrowseDir(parentPath, name string) (string, error) {
	cleanParent, err := ValidateVMFolderPath(parentPath)
	if err != nil {
		return "", err
	}
	sub := strings.TrimSpace(name)
	if sub == "" || strings.ContainsAny(sub, "/\\") || sub == "." || sub == ".." {
		return "", errors.New("invalid folder name")
	}
	target := filepath.Join(cleanParent, sub)
	if err := os.MkdirAll(target, 0o750); err != nil {
		return "", err
	}
	return target, nil
}

func resolveBlockedUSBPrefixes(sysRoot string) []string {
	var prefixes []string
	addBlockSysPrefix := func(devName string) {
		devName = strings.TrimSpace(devName)
		if devName == "" {
			return
		}
		if resolved, err := filepath.EvalSymlinks(filepath.Join(sysRoot, "class/block", devName)); err == nil {
			prefixes = append(prefixes, resolved)
		}
	}
	if bootLink, berr := os.Readlink("/dev/disk/by-label/PUQBOOT"); berr == nil {
		addBlockSysPrefix(filepath.Base(bootLink))
	}
	for _, mdName := range []string{"md0", "md1"} {
		if slaves, err := os.ReadDir(filepath.Join(sysRoot, "block", mdName, "slaves")); err == nil {
			for _, sl := range slaves {
				addBlockSysPrefix(sl.Name())
			}
		}
	}
	return prefixes
}

func isBlockedVMUSBDevice(sysRoot, devDir string, blockedPrefixes []string) bool {
	if realUSBDir, rerr := filepath.EvalSymlinks(devDir); rerr == nil {
		for _, pfx := range blockedPrefixes {
			if strings.HasPrefix(pfx, realUSBDir+"/") || pfx == realUSBDir {
				return true
			}
		}
	}
	readSys := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	devClass := strings.ToLower(readSys(filepath.Join(devDir, "bDeviceClass")))
	if devClass == "09" || devClass == "08" {
		return true
	}
	if blocks, _ := filepath.Glob(filepath.Join(devDir, "*", "host*", "target*", "*", "block", "*")); len(blocks) > 0 {
		return true
	}
	if blocks, _ := filepath.Glob(filepath.Join(devDir, "*", "block", "*")); len(blocks) > 0 {
		return true
	}
	ifaces, _ := filepath.Glob(filepath.Join(devDir, filepath.Base(devDir)+":*"))
	hasNonStorageInterface := false
	hasStorageOrHubInterface := false
	for _, iface := range ifaces {
		ifaceClass := strings.ToLower(readSys(filepath.Join(iface, "bInterfaceClass")))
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

// ListHostDevices enumerates physical USB and PCI/IOMMU devices available for passthrough.
func (m *Manager) ListHostDevices() []VMHostDevice {
	var out []VMHostDevice
	claims := m.claims.List()
	claimed := make(map[string]string, len(claims))
	for _, c := range claims {
		claimed[c.DeviceKey] = c.OwnerID
	}

	blockedPrefixes := resolveBlockedUSBPrefixes("/sys")

	// USB devices
	if usbEnts, err := os.ReadDir("/sys/bus/usb/devices"); err == nil {
		for _, ent := range usbEnts {
			name := ent.Name()
			if strings.Contains(name, ":") || strings.HasPrefix(name, "usb") {
				continue
			}
			devDir := filepath.Join("/sys/bus/usb/devices", name)
			if isBlockedVMUSBDevice("/sys", devDir, blockedPrefixes) {
				continue
			}
			vidBytes, err1 := os.ReadFile(filepath.Join(devDir, "idVendor"))
			pidBytes, err2 := os.ReadFile(filepath.Join(devDir, "idProduct"))
			if err1 != nil || err2 != nil {
				continue
			}
			vid := strings.TrimSpace(string(vidBytes))
			pid := strings.TrimSpace(string(pidBytes))
			prodBytes, _ := os.ReadFile(filepath.Join(devDir, "product"))
			mfgBytes, _ := os.ReadFile(filepath.Join(devDir, "manufacturer"))
			spdBytes, _ := os.ReadFile(filepath.Join(devDir, "speed"))
			mfg := strings.TrimSpace(string(mfgBytes))
			prod := strings.TrimSpace(string(prodBytes))
			spd := formatUSBSpeedLabel(strings.TrimSpace(string(spdBytes)))
			label := strings.TrimSpace(mfg + " " + prod)
			if label == "" {
				label = "USB Device " + vid + ":" + pid
			}
			out = append(out, VMHostDevice{
				Kind:          "usb",
				ID:            vid + ":" + pid,
				Label:         fmt.Sprintf("%s (%s:%s)", label, vid, pid),
				VendorProduct: vid + ":" + pid,
				Manufacturer:  mfg,
				Product:       prod,
				Speed:         spd,
				BusPort:       name,
				ClaimedBy:     claimed["usb:"+name],
			})
		}
	}

	// PCI devices
	lspciMeta := readLspciDeviceMap()
	if pciEnts, err := os.ReadDir("/sys/bus/pci/devices"); err == nil {
		for _, ent := range pciEnts {
			bdf := ent.Name()
			devDir := filepath.Join("/sys/bus/pci/devices", bdf)
			clsRaw, _ := os.ReadFile(filepath.Join(devDir, "class"))
			cls := strings.TrimSpace(string(clsRaw))
			// Focus on VGA/3D/Display (0x03), Network (0x02), Storage (0x01), USB/Serial (0x0c), Audio (0x04)
			if !strings.HasPrefix(cls, "0x03") && !strings.HasPrefix(cls, "0x02") &&
				!strings.HasPrefix(cls, "0x01") && !strings.HasPrefix(cls, "0x0c") && !strings.HasPrefix(cls, "0x04") {
				continue
			}
			venRaw, _ := os.ReadFile(filepath.Join(devDir, "vendor"))
			devRaw, _ := os.ReadFile(filepath.Join(devDir, "device"))
			drv := ""
			if dl, derr := os.Readlink(filepath.Join(devDir, "driver")); derr == nil {
				drv = filepath.Base(dl)
			}
			grp := ""
			if target, lerr := os.Readlink(filepath.Join(devDir, "iommu_group")); lerr == nil {
				grp = filepath.Base(target)
			}
			meta := resolvePCIDeviceMeta(bdf, cls, strings.TrimSpace(string(venRaw)), strings.TrimSpace(string(devRaw)), lspciMeta)
			out = append(out, VMHostDevice{
				Kind:       "pci",
				ID:         bdf,
				Label:      meta.Label,
				ClassName:  meta.ClassName,
				VendorName: meta.VendorName,
				DeviceName: meta.DeviceName,
				Driver:     drv,
				IOMMUGroup: grp,
				ClaimedBy:  claimed["pci:"+bdf],
			})
		}
	}
	return out
}

type pciDeviceMeta struct {
	ClassName  string
	VendorName string
	DeviceName string
	Label      string
}

func readLspciDeviceMap() map[string]pciDeviceMeta {
	out, err := exec.Command("lspci", "-Dmm").Output()
	if err != nil {
		return nil
	}
	return parseLspciDmmOutput(string(out))
}

func parseLspciDmmOutput(raw string) map[string]pciDeviceMeta {
	res := make(map[string]pciDeviceMeta)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := splitLspciDmmLine(line)
		if len(fields) < 4 {
			continue
		}
		bdf := strings.ToLower(strings.TrimSpace(fields[0]))
		cls := strings.TrimSpace(fields[1])
		vend := strings.TrimSpace(fields[2])
		dev := strings.TrimSpace(fields[3])
		name := strings.TrimSpace(vend + " " + dev)
		label := bdf
		if name != "" && cls != "" {
			label = fmt.Sprintf("%s · %s: %s", bdf, cls, name)
		} else if name != "" {
			label = fmt.Sprintf("%s · %s", bdf, name)
		}
		res[bdf] = pciDeviceMeta{
			ClassName:  cls,
			VendorName: vend,
			DeviceName: dev,
			Label:      label,
		}
	}
	return res
}

func splitLspciDmmLine(line string) []string {
	var fields []string
	i := 0
	n := len(line)
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if line[i] == '"' {
			i++
			var b strings.Builder
			for i < n {
				if line[i] == '\\' && i+1 < n {
					b.WriteByte(line[i+1])
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				b.WriteByte(line[i])
				i++
			}
			fields = append(fields, b.String())
		} else {
			start := i
			for i < n && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			fields = append(fields, line[start:i])
		}
	}
	return fields
}

func resolvePCIDeviceMeta(bdf, clsHex, venHex, devHex string, lspciMap map[string]pciDeviceMeta) pciDeviceMeta {
	if lspciMap != nil {
		if m, ok := lspciMap[strings.ToLower(strings.TrimSpace(bdf))]; ok && m.Label != "" {
			return m
		}
		if !strings.Contains(bdf, ":") {
			if m, ok := lspciMap["0000:"+strings.ToLower(bdf)]; ok && m.Label != "" {
				return m
			}
		}
	}
	clsName := pciClassName(clsHex)
	venShort := strings.TrimPrefix(strings.ToLower(venHex), "0x")
	devShort := strings.TrimPrefix(strings.ToLower(devHex), "0x")
	return pciDeviceMeta{
		ClassName: clsName,
		Label:     fmt.Sprintf("%s · %s [%s:%s]", bdf, clsName, venShort, devShort),
	}
}

func pciClassName(clsHex string) string {
	c := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(clsHex), "0x"))
	if len(c) >= 4 {
		switch c[:4] {
		case "0100":
			return "SCSI storage controller"
		case "0101":
			return "IDE interface"
		case "0104":
			return "RAID bus controller"
		case "0106":
			return "SATA controller"
		case "0107":
			return "Serial Attached SCSI controller"
		case "0108":
			return "Non-Volatile memory controller"
		case "0200":
			return "Ethernet controller"
		case "0280":
			return "Network controller"
		case "0300":
			return "VGA compatible controller"
		case "0302":
			return "3D controller"
		case "0401":
			return "Multimedia audio controller"
		case "0403":
			return "Audio device"
		case "0c03":
			return "USB controller"
		case "0c05":
			return "SMBus"
		}
	}
	if len(c) >= 2 {
		switch c[:2] {
		case "01":
			return "Mass storage controller"
		case "02":
			return "Network controller"
		case "03":
			return "Display controller"
		case "04":
			return "Multimedia controller"
		case "0c":
			return "Serial bus controller"
		}
	}
	return "PCI device"
}

func formatUSBSpeedLabel(raw string) string {
	switch raw {
	case "1.5":
		return "USB 1.1 (1.5 Mbps)"
	case "12":
		return "USB 1.1 (12 Mbps)"
	case "480":
		return "USB 2.0 (480 Mbps)"
	case "5000":
		return "USB 3.0 (5 Gbps)"
	case "10000":
		return "USB 3.1 (10 Gbps)"
	case "20000":
		return "USB 3.2 (20 Gbps)"
	default:
		if raw != "" {
			return raw + " Mbps"
		}
		return ""
	}
}
