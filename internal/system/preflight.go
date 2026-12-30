// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/puqcloud/puq-nas/internal/version"
)

// MinRAMMiB defines the minimum usable MemTotal (in MiB) corresponding to 4 GiB physical RAM.
const MinRAMMiB uint64 = 3584

// DiskInfo describes a physical block device discovered on the host.
type DiskInfo struct {
	Name              string `json:"name"`
	DevPath           string `json:"dev_path"`
	DiskUUID          string `json:"disk_uuid,omitempty"`
	ByPath            string `json:"by_path"`
	PathLabel         string `json:"path_label"`
	SizeBytes         uint64 `json:"size_bytes"`
	BusType           string `json:"bus_type"`
	MediaType         string `json:"media_type"`
	Rotational        bool   `json:"rotational"`
	ReadOnly          bool   `json:"read_only"`
	IsBootUSB         bool   `json:"is_boot_usb"`
	Model             string `json:"model"`
	Vendor            string `json:"vendor"`
	Firmware          string `json:"firmware"`
	Serial            string `json:"serial"`
	LogicalBlockSize  uint64 `json:"logical_block_size"`
	PhysicalBlockSize uint64 `json:"physical_block_size"`
	FourKNative       bool   `json:"four_k_native"`
	TempCelsius       int    `json:"temp_celsius"`
}

// NetInterface describes a network interface and its assigned IPv4 addresses.
type NetInterface struct {
	Name  string   `json:"name"`
	MAC   string   `json:"mac"`
	State string   `json:"state"`
	IPv4  []string `json:"ipv4"`
}

// PreflightInfo contains hardware, network, and Boot USB inspection results.
type PreflightInfo struct {
	Hostname       string         `json:"hostname"`
	Arch           string         `json:"arch"`
	BootVersion    string         `json:"boot_version"`
	TotalRAMBytes  uint64         `json:"total_ram_bytes"`
	TotalRAMMiB    uint64         `json:"total_ram_mib"`
	MinRAMMiB      uint64         `json:"min_ram_mib"`
	RAMWarning     bool           `json:"ram_warning"`
	Disks          []DiskInfo     `json:"disks"`
	Interfaces     []NetInterface `json:"interfaces"`
	ExistingArrays []string       `json:"existing_arrays"`
}

// CollectPreflight inspects the running host using sysfs, procfs, and net interfaces.
func CollectPreflight() PreflightInfo {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "puq-nas"
	}

	totalRAMBytes := readMemTotalBytes("/proc/meminfo")
	totalRAMMiB := totalRAMBytes / (1024 * 1024)

	bootVer := readBootVersion("/boot/boot.json")
	if bootVer == "" {
		bootVer = version.BootVersion
	}

	return PreflightInfo{
		Hostname:       hostname,
		Arch:           runtime.GOARCH,
		BootVersion:    bootVer,
		TotalRAMBytes:  totalRAMBytes,
		TotalRAMMiB:    totalRAMMiB,
		MinRAMMiB:      MinRAMMiB,
		RAMWarning:     totalRAMMiB < MinRAMMiB,
		Disks:          discoverDisks("/sys/block", "/dev/disk/by-path"),
		Interfaces:     discoverInterfaces(),
		ExistingArrays: discoverMDArrayNames("/proc/mdstat"),
	}
}

// BootUSBInfo describes the attached Boot USB media and the version recorded on it.
type BootUSBInfo struct {
	Present    bool   `json:"present"`
	ReadOnly   bool   `json:"read_only"`
	Device     string `json:"device,omitempty"`
	Version    string `json:"version,omitempty"`
	MountPoint string `json:"mount_point,omitempty"`
}

// DetectBootUSBInfo scans physical disks for the PUQBOOT Boot USB media and reads /boot/boot.json.
func DetectBootUSBInfo() BootUSBInfo {
	info := BootUSBInfo{Version: readBootVersion("/boot/boot.json")}
	for _, d := range discoverDisks("/sys/block", "/dev/disk/by-path") {
		if d.IsBootUSB {
			info.Present = true
			info.ReadOnly = d.ReadOnly
			info.Device = d.DevPath
			break
		}
	}
	if info.Version == "" {
		info.Version = version.BootVersion
	}
	return info
}

func readBootVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var payload struct {
		BootVersion string `json:"boot_version"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return ""
	}
	return payload.BootVersion
}

func readMemTotalBytes(meminfoPath string) uint64 {
	f, err := os.Open(meminfoPath)
	if err != nil {
		return 0
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}

func isAnyMDSyncActive(mdstatPath string) bool {
	data, err := os.ReadFile(mdstatPath)
	if err != nil {
		return false
	}
	s := string(data)
	return strings.Contains(s, "recovery =") ||
		strings.Contains(s, "resync =") ||
		strings.Contains(s, "reshape =") ||
		strings.Contains(s, "check =") ||
		strings.Contains(s, "repair =")
}

type diskIdentityEntry struct {
	sizeBytes  uint64
	partSig    string
	diskUUID   string
	hasPUQBoot bool
	cachedAt   time.Time
}

var (
	diskIdentityMu    sync.Mutex
	diskIdentityCache = make(map[string]diskIdentityEntry)
)

// InvalidateDiskInventoryCache clears cached disk GPT identity entries so the next probe re-reads metadata.
func InvalidateDiskInventoryCache() {
	diskIdentityMu.Lock()
	diskIdentityCache = make(map[string]diskIdentityEntry)
	diskIdentityMu.Unlock()
}

func computeBlockPartSig(blockDir, name string) string {
	entries, err := os.ReadDir(blockDir)
	if err != nil {
		return ""
	}
	var parts []string
	for _, entry := range entries {
		pName := entry.Name()
		if !entry.IsDir() || !strings.HasPrefix(pName, name) || pName == name {
			continue
		}
		pSize, err := readUint64File(filepath.Join(blockDir, pName, "size"))
		if err != nil {
			continue
		}
		pStart, _ := readUint64File(filepath.Join(blockDir, pName, "start"))
		parts = append(parts, fmt.Sprintf("%s:%d:%d", pName, pStart, pSize))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func runBoundedDiskProbe[T any](timeout time.Duration, fallback T, fn func() T) T {
	done := make(chan T, 1)
	go func() {
		done <- fn()
	}()
	select {
	case v := <-done:
		return v
	case <-time.After(timeout):
		return fallback
	}
}

func discoverDisks(sysBlockDir string, byPathDir string) []DiskInfo {
	byPathMap := mapDevToByPath(byPathDir)
	partUUIDMap := mapDiskToPartUUID("/dev/disk/by-partuuid")

	entries, err := os.ReadDir(sysBlockDir)
	if err != nil {
		return nil
	}

	bootUSBPartBase := ""
	if sysBlockDir == "/sys/block" {
		if resolvedBoot, err := filepath.EvalSymlinks("/dev/disk/by-label/PUQBOOT"); err == nil {
			bootUSBPartBase = filepath.Base(resolvedBoot)
		} else if rawBootDev, err := os.ReadFile("/run/boot_dev"); err == nil {
			if trimmed := strings.TrimSpace(string(rawBootDev)); trimmed != "" {
				bootUSBPartBase = filepath.Base(trimmed)
			}
		}
	}

	var disks []DiskInfo
	for _, entry := range entries {
		name := entry.Name()
		if isVirtualBlockDevice(name) {
			continue
		}

		blockDir := filepath.Join(sysBlockDir, name)
		devState := strings.ToLower(readTrimmedFile(filepath.Join(blockDir, "device", "state")))
		if devState == "offline" || devState == "transport-offline" || devState == "deleted" {
			continue
		}
		sectors, err := readUint64File(filepath.Join(blockDir, "size"))
		if err != nil || sectors == 0 {
			continue
		}
		if sysBlockDir == "/sys/block" {
			if _, statErr := os.Stat(filepath.Join("/dev", name)); statErr != nil {
				continue
			}
		}

		roVal, _ := readUint64File(filepath.Join(blockDir, "ro"))
		rotVal, _ := readUint64File(filepath.Join(blockDir, "queue", "rotational"))
		remVal, _ := readUint64File(filepath.Join(blockDir, "removable"))

		devLink, _ := filepath.EvalSymlinks(filepath.Join(blockDir, "device"))
		isUSB := strings.Contains(devLink, "/usb") || strings.Contains(byPathMap[name], "-usb-")
		isNVMe := strings.HasPrefix(name, "nvme") || strings.Contains(devLink, "/nvme")
		sizeBytes := sectors * 512

		lbs, _ := readUint64File(filepath.Join(blockDir, "queue", "logical_block_size"))
		if lbs == 0 {
			lbs = 512
		}
		pbs, _ := readUint64File(filepath.Join(blockDir, "queue", "physical_block_size"))
		if pbs == 0 {
			pbs = lbs
		}

		isBootUSB := false
		devPath := filepath.Join("/dev", name)
		partSig := ""
		var cachedID diskIdentityEntry
		hasCachedID := false
		if sysBlockDir == "/sys/block" {
			partSig = computeBlockPartSig(blockDir, name)
			diskIdentityMu.Lock()
			if entry, ok := diskIdentityCache[name]; ok && entry.sizeBytes == sizeBytes && entry.partSig == partSig && time.Since(entry.cachedAt) < 10*time.Minute {
				cachedID = entry
				hasCachedID = true
			}
			diskIdentityMu.Unlock()
		}
		checkedBootGPT := false
		checkedPUQBoot := false

		if bootUSBPartBase != "" {
			if bootUSBPartBase == name {
				isBootUSB = true
			} else if _, err := os.Stat(filepath.Join(blockDir, bootUSBPartBase)); err == nil {
				isBootUSB = true
			}
		} else if sysBlockDir == "/sys/block" && (isUSB || remVal == 1) {
			if hasCachedID {
				isBootUSB = cachedID.hasPUQBoot
			} else {
				checkedPUQBoot = runBoundedDiskProbe(400*time.Millisecond, false, func() bool {
					return diskHasPUQBootPartition(devPath, lbs)
				})
				checkedBootGPT = true
				isBootUSB = checkedPUQBoot
			}
		} else if (isUSB || (remVal == 1 && roVal == 1)) && roVal == 1 && sizeBytes <= 4<<30 {
			isBootUSB = true
		}

		byPath := byPathMap[name]
		if byPath == "" {
			if resolved, err := filepath.EvalSymlinks(blockDir); err == nil {
				byPath = resolved
			} else {
				byPath = name
			}
		}

		busType := "SATA"
		if isNVMe {
			busType = "NVMe"
		} else if isUSB {
			busType = "USB"
		} else if strings.Contains(devLink, "/sas") || strings.Contains(byPath, "-sas-") {
			busType = "SAS"
		} else if strings.Contains(devLink, "virtio") {
			busType = "VirtIO"
		}

		model := readTrimmedFile(filepath.Join(blockDir, "device", "model"))
		vendor := readTrimmedFile(filepath.Join(blockDir, "device", "vendor"))
		firmware := readTrimmedFile(filepath.Join(blockDir, "device", "rev"))
		if firmware == "" {
			firmware = readTrimmedFile(filepath.Join(blockDir, "device", "firmware_rev"))
		}
		serial := readTrimmedFile(filepath.Join(blockDir, "device", "serial"))
		if serial == "" {
			serial = readTrimmedFile(filepath.Join(blockDir, "device", "wwid"))
		}
		tempC := readDiskHwmonTempC(blockDir)
		if tempC < 0 && sysBlockDir == "/sys/block" && !isBootUSB && !isUSB {
			tempC = probeSmartDiskTempC(name)
		}

		mediaType, rotational := classifyDiskMedia(blockDir, name, sysBlockDir == "/sys/block", isBootUSB, isNVMe, isUSB, rotVal, remVal, vendor, model, serial, sizeBytes)

		diskUUID := partUUIDMap[name]
		if diskUUID == "" && sysBlockDir == "/sys/block" {
			if hasCachedID && cachedID.diskUUID != "" {
				diskUUID = cachedID.diskUUID
			} else {
				gptUUID := runBoundedDiskProbe(400*time.Millisecond, "", func() string {
					if u := readGPTPartUUID(devPath, 1, lbs); u != "" {
						return u
					}
					if u := readGPTPartUUID(devPath, 2, lbs); u != "" {
						return u
					}
					return readGPTDiskGUID(devPath, lbs)
				})
				diskUUID = gptUUID
				if checkedBootGPT || gptUUID != "" {
					diskIdentityMu.Lock()
					diskIdentityCache[name] = diskIdentityEntry{
						sizeBytes:  sizeBytes,
						partSig:    partSig,
						diskUUID:   gptUUID,
						hasPUQBoot: checkedPUQBoot || isBootUSB,
						cachedAt:   time.Now(),
					}
					diskIdentityMu.Unlock()
				}
			}
		} else if diskUUID == "" {
			diskUUID = readGPTPartUUID(devPath, 1, lbs)
			if diskUUID == "" {
				diskUUID = readGPTPartUUID(devPath, 2, lbs)
			}
			if diskUUID == "" {
				diskUUID = readGPTDiskGUID(devPath, lbs)
			}
		} else if sysBlockDir == "/sys/block" && !hasCachedID {
			diskIdentityMu.Lock()
			diskIdentityCache[name] = diskIdentityEntry{
				sizeBytes:  sizeBytes,
				partSig:    partSig,
				diskUUID:   diskUUID,
				hasPUQBoot: checkedPUQBoot || isBootUSB,
				cachedAt:   time.Now(),
			}
			diskIdentityMu.Unlock()
		}
		if diskUUID == "" {
			if serial != "" {
				diskUUID = "serial:" + serial
			} else if byPath != "" {
				diskUUID = "path:" + formatPhysicalPath(byPath)
			}
		}
		disks = append(disks, DiskInfo{
			Name:              name,
			DevPath:           filepath.Join("/dev", name),
			DiskUUID:          diskUUID,
			ByPath:            byPath,
			PathLabel:         formatPhysicalPath(byPath),
			SizeBytes:         sizeBytes,
			BusType:           busType,
			MediaType:         mediaType,
			Rotational:        rotational,
			ReadOnly:          roVal == 1,
			IsBootUSB:         isBootUSB,
			Model:             model,
			Vendor:            vendor,
			Firmware:          firmware,
			Serial:            serial,
			LogicalBlockSize:  lbs,
			PhysicalBlockSize: pbs,
			FourKNative:       lbs == 4096,
			TempCelsius:       tempC,
		})
	}

	sort.Slice(disks, func(i, j int) bool {
		if disks[i].ByPath == disks[j].ByPath {
			return disks[i].Name < disks[j].Name
		}
		return disks[i].ByPath < disks[j].ByPath
	})
	ensureUniqueDiskUUIDs(disks)
	return disks
}

// ensureUniqueDiskUUIDs replaces duplicated PARTUUIDs (common on cloned VM
// images) with the physical path fingerprint so every disk has a distinct ID.
func ensureUniqueDiskUUIDs(disks []DiskInfo) {
	counts := make(map[string]int, len(disks))
	for _, d := range disks {
		if d.DiskUUID != "" {
			counts[d.DiskUUID]++
		}
	}
	for i := range disks {
		if disks[i].DiskUUID == "" || counts[disks[i].DiskUUID] < 2 {
			continue
		}
		if disks[i].ByPath != "" {
			disks[i].DiskUUID = "path:" + formatPhysicalPath(disks[i].ByPath)
		} else {
			disks[i].DiskUUID = "name:" + disks[i].Name
		}
	}
}

func formatMixedEndianGUID(b []byte) string {
	if len(b) < 16 {
		return ""
	}
	allZero := true
	for _, v := range b[:16] {
		if v != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return ""
	}
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.LittleEndian.Uint32(b[0:4]),
		binary.LittleEndian.Uint16(b[4:6]),
		binary.LittleEndian.Uint16(b[6:8]),
		binary.BigEndian.Uint16(b[8:10]),
		b[10:16])
}

// readGPTDiskGUID reads the GPT Disk GUID (header bytes 56..71) directly from LBA 1.
func readGPTDiskGUID(devPath string, blockSize uint64) string {
	if blockSize < 512 {
		blockSize = 512
	}
	f, err := os.Open(devPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	hdr := make([]byte, blockSize)
	if _, err := f.ReadAt(hdr, int64(blockSize)); err != nil {
		return ""
	}
	if string(hdr[:8]) != "EFI PART" {
		return ""
	}
	return formatMixedEndianGUID(hdr[56:72])
}

// readGPTPartUUID reads the GPT unique partition GUID (entry bytes 16..31) directly from the disk.
// This avoids depending on udev by-partuuid symlinks or external tools.
func readGPTPartUUID(devPath string, partNum int, blockSize uint64) string {
	if blockSize < 512 {
		blockSize = 512
	}
	f, err := os.Open(devPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	hdr := make([]byte, blockSize)
	if _, err := f.ReadAt(hdr, int64(blockSize)); err != nil {
		return ""
	}
	if string(hdr[:8]) != "EFI PART" {
		return ""
	}
	entryLBA := binary.LittleEndian.Uint64(hdr[72:80])
	entryCount := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if partNum <= 0 || entryCount == 0 || entryCount > 1024 || partNum > int(entryCount) || entrySize < 32 || entrySize > 4096 {
		return ""
	}
	entry := make([]byte, entrySize)
	offset := int64(entryLBA)*int64(blockSize) + int64(partNum-1)*int64(entrySize)
	if _, err := f.ReadAt(entry, offset); err != nil {
		return ""
	}
	return formatMixedEndianGUID(entry[16:32])
}

// mapDiskToPartUUID maps a whole disk (e.g. sda) to the PARTUUID of its
// lowest-numbered partition. PARTUUID survives kernel device-letter changes.
func mapDiskToPartUUID(byPartUUIDDir string) map[string]string {
	result := make(map[string]string)
	entries, err := os.ReadDir(byPartUUIDDir)
	if err != nil {
		return result
	}
	for _, entry := range entries {
		target, err := filepath.EvalSymlinks(filepath.Join(byPartUUIDDir, entry.Name()))
		if err != nil {
			continue
		}
		diskName, partNum := splitPartitionName(filepath.Base(target))
		if diskName == "" || partNum <= 0 {
			continue
		}
		if prev, ok := result[diskName]; ok && prev != "" {
			// Prefer p1, otherwise keep the first discovered partition UUID.
			if partNum != 1 {
				continue
			}
		}
		result[diskName] = entry.Name()
	}
	return result
}

func splitPartitionName(name string) (string, int) {
	if strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "mmcblk") || strings.HasPrefix(name, "nbd") {
		idx := strings.LastIndex(name, "p")
		if idx <= 0 || idx == len(name)-1 {
			return "", 0
		}
		n, err := strconv.Atoi(name[idx+1:])
		if err != nil {
			return "", 0
		}
		return name[:idx], n
	}
	idx := len(name)
	for idx > 0 && name[idx-1] >= '0' && name[idx-1] <= '9' {
		idx--
	}
	if idx == len(name) || idx == 0 {
		return "", 0
	}
	n, err := strconv.Atoi(name[idx:])
	if err != nil {
		return "", 0
	}
	return name[:idx], n
}

func mapDevToByPath(byPathDir string) map[string]string {
	result := make(map[string]string)
	entries, err := os.ReadDir(byPathDir)
	if err != nil {
		return result
	}

	for _, entry := range entries {
		name := entry.Name()
		if strings.Contains(name, "-part") {
			continue
		}
		full := filepath.Join(byPathDir, name)
		target, err := filepath.EvalSymlinks(full)
		if err != nil {
			continue
		}
		devName := filepath.Base(target)
		if _, exists := result[devName]; !exists {
			result[devName] = full
		}
	}
	return result
}

var (
	pciAddrRegex  = regexp.MustCompile(`^[0-9a-fA-F]{4}:[0-9a-fA-F]{2}:[0-9a-fA-F]{2}\.[0-9a-fA-F]$`)
	usbBusRegex   = regexp.MustCompile(`^usb\d+$`)
	usbPortRegex  = regexp.MustCompile(`^\d+-[0-9.]+$`)
	nvmeBusRegex  = regexp.MustCompile(`^nvme\d+$`)
	ataBusRegex   = regexp.MustCompile(`^ata\d+$`)
	scsiHCTLRegex = regexp.MustCompile(`^\d+:\d+:\d+:\d+$`)
)

// DiskPathFingerprint returns the stable physical path label for a disk.
func DiskPathFingerprint(byPath string) string {
	return formatPhysicalPath(byPath)
}

func formatPhysicalPath(byPath string) string {
	if strings.HasPrefix(byPath, "/dev/disk/by-path/") {
		return strings.TrimPrefix(byPath, "/dev/disk/by-path/")
	}

	parts := strings.Split(byPath, "/")
	pciAddr := ""
	pciIdx := -1
	for i, p := range parts {
		if pciAddrRegex.MatchString(p) {
			pciAddr = p
			pciIdx = i
		}
	}

	if pciAddr != "" {
		tail := parts[pciIdx+1:]
		for i, p := range tail {
			if usbBusRegex.MatchString(p) && i+1 < len(tail) && usbPortRegex.MatchString(tail[i+1]) {
				return "pci-" + pciAddr + "-usb-" + tail[i+1]
			}
		}
		for _, p := range tail {
			if nvmeBusRegex.MatchString(p) {
				return "pci-" + pciAddr + "-" + p
			}
		}
		for _, p := range tail {
			if ataBusRegex.MatchString(p) {
				return "pci-" + pciAddr + "-" + p
			}
		}
		for _, p := range tail {
			if scsiHCTLRegex.MatchString(p) {
				return "pci-" + pciAddr + "-scsi-" + p
			}
		}
	}

	trimmed := strings.TrimPrefix(byPath, "/sys/devices/")
	if idx := strings.Index(trimmed, "/block/"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if trimmed == "" {
		return byPath
	}
	return trimmed
}

func isVirtualBlockDevice(name string) bool {
	prefixes := []string{"loop", "ram", "dm-", "md", "sr", "zram", "nbd"}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func isInternalContainerNetdev(name string) bool {
	return IsInternalContainerInterface(name, "/sys")
}

func discoverInterfaces() []NetInterface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}

	var result []NetInterface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || isInternalContainerNetdev(iface.Name) {
			continue
		}
		addrs, _ := iface.Addrs()
		var ipv4s []string
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok {
				if v4 := ipnet.IP.To4(); v4 != nil {
					ipv4s = append(ipv4s, addr.String())
				}
			}
		}

		state := "down"
		if iface.Flags&net.FlagUp != 0 {
			state = "up"
		}

		result = append(result, NetInterface{
			Name:  iface.Name,
			MAC:   iface.HardwareAddr.String(),
			State: state,
			IPv4:  ipv4s,
		})
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
	return result
}

func discoverMDArrayNames(mdstatPath string) []string {
	arrays := []string{}
	data, err := os.ReadFile(mdstatPath)
	if err != nil {
		return arrays
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "md") && strings.Contains(line, ":") {
			fields := strings.Fields(line)
			if len(fields) > 0 {
				arrays = append(arrays, fields[0])
			}
		}
	}
	return arrays
}

func readTrimmedFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readUint64File(path string) (uint64, error) {
	raw := readTrimmedFile(path)
	if raw == "" {
		return 0, os.ErrNotExist
	}
	return strconv.ParseUint(raw, 10, 64)
}

func readDiskHwmonTempC(blockDir string) int {
	for _, pat := range []string{
		filepath.Join(blockDir, "device", "hwmon*", "temp1_input"),
		filepath.Join(blockDir, "device", "hwmon", "*", "temp1_input"),
		filepath.Join(blockDir, "hwmon*", "temp1_input"),
		filepath.Join(blockDir, "hwmon", "*", "temp1_input"),
	} {
		matches, _ := filepath.Glob(pat)
		for _, m := range matches {
			if raw := readTrimmedFile(m); raw != "" {
				if milli, err := strconv.Atoi(raw); err == nil && milli > -100000 && milli < 200000 {
					return (milli + 500) / 1000
				}
			}
		}
	}
	return -1
}

type cachedDiskTemp struct {
	tempC     int
	fetchedAt time.Time
}

type smartProbeReq struct {
	kind      string // "temp" | "usb"
	name      string
	serial    string
	sizeBytes uint64
}

var (
	diskSmartTempCache sync.Map // key: disk name -> cachedDiskTemp
	smartProbeOnce     sync.Once
	smartProbeCh       = make(chan smartProbeReq, 64)
	smartInFlightMu    sync.Mutex
	smartInFlight      = make(map[string]bool)
)

func ensureSmartWorkerStarted() {
	smartProbeOnce.Do(func() {
		go func() {
			for req := range smartProbeCh {
				key := req.kind + ":" + req.name
				if req.kind == "temp" {
					runSmartTempProbe(req.name)
				} else {
					runUSBSmartRotationProbe(req.name, req.serial, req.sizeBytes)
				}
				smartInFlightMu.Lock()
				delete(smartInFlight, key)
				smartInFlightMu.Unlock()
			}
		}()
	})
}

func enqueueSmartProbe(req smartProbeReq) {
	ensureSmartWorkerStarted()
	key := req.kind + ":" + req.name
	smartInFlightMu.Lock()
	if smartInFlight[key] {
		smartInFlightMu.Unlock()
		return
	}
	smartInFlight[key] = true
	smartInFlightMu.Unlock()

	select {
	case smartProbeCh <- req:
	default:
		smartInFlightMu.Lock()
		delete(smartInFlight, key)
		smartInFlightMu.Unlock()
	}
}

func runSmartTempProbe(name string) {
	tempC := -1
	if _, err := exec.LookPath("smartctl"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, _ := exec.CommandContext(ctx, "smartctl", "-A", "-j", filepath.Join("/dev", name)).Output()
		cancel()
		if len(out) > 0 {
			var parsed struct {
				Temperature struct {
					Current int `json:"current"`
				} `json:"temperature"`
				NVMeLog struct {
					Temperature int `json:"temperature"`
				} `json:"nvme_smart_health_information_log"`
			}
			if json.Unmarshal(out, &parsed) == nil {
				if parsed.Temperature.Current > 0 && parsed.Temperature.Current < 150 {
					tempC = parsed.Temperature.Current
				} else if parsed.NVMeLog.Temperature > 0 && parsed.NVMeLog.Temperature < 150 {
					tempC = parsed.NVMeLog.Temperature
				}
			}
		}
	}
	diskSmartTempCache.Store(name, cachedDiskTemp{tempC: tempC, fetchedAt: time.Now()})
}

func probeSmartDiskTempC(name string) int {
	ttl := 10 * time.Minute
	if isAnyMDSyncActive("/proc/mdstat") {
		ttl = 20 * time.Minute
	}
	if raw, ok := diskSmartTempCache.Load(name); ok {
		entry := raw.(cachedDiskTemp)
		if time.Since(entry.fetchedAt) < ttl {
			return entry.tempC
		}
		enqueueSmartProbe(smartProbeReq{kind: "temp", name: name})
		return entry.tempC
	}
	enqueueSmartProbe(smartProbeReq{kind: "temp", name: name})
	return -1
}

var usbSmartCache sync.Map // key: "name|serial|sizeBytes" -> string ("HDD" | "SSD" | "USB")

func classifyDiskMedia(blockDir, name string, allowSmart bool, isBootUSB, isNVMe, isUSB bool, rotVal, remVal uint64, vendor, model, serial string, sizeBytes uint64) (string, bool) {
	if isBootUSB {
		return "USB", false
	}
	if isNVMe {
		return "NVMe", false
	}
	if !isUSB {
		if rotVal == 0 {
			return "SSD", false
		}
		return "HDD", true
	}

	// USB devices: check SCSI VPD Page 0xB1 (Block Device Characteristics) first.
	if vpd, err := os.ReadFile(filepath.Join(blockDir, "device", "vpd_pgb1")); err == nil && len(vpd) >= 6 {
		rpm := binary.BigEndian.Uint16(vpd[4:6])
		if rpm >= 0x0401 && rpm <= 0xFFFE {
			return "HDD", true
		}
		if rpm == 0x0001 {
			return "SSD", false
		}
	}

	// Removable USB thumb drives (e.g. General UDisk) are flash media.
	if remVal == 1 {
		return "USB", false
	}

	upper := strings.ToUpper(vendor + " " + model)
	if rotVal == 0 || strings.Contains(upper, "SSD") || strings.Contains(upper, "NVME") {
		return "SSD", false
	}

	if allowSmart {
		if smartMedia := probeUSBSmartRotation(name, serial, sizeBytes); smartMedia != "" {
			return smartMedia, smartMedia == "HDD"
		}
	}

	// Default for USB flash/bridge without mechanical RPM: non-rotational USB.
	return "USB", false
}

func runUSBSmartRotationProbe(name, serial string, sizeBytes uint64) {
	key := fmt.Sprintf("%s|%s|%d", name, serial, sizeBytes)
	res := ""
	if _, err := exec.LookPath("smartctl"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, _ := exec.CommandContext(ctx, "smartctl", "-i", filepath.Join("/dev", name)).CombinedOutput()
		cancel()
		text := string(out)
		for _, line := range strings.Split(text, "\n") {
			low := strings.ToLower(line)
			if strings.Contains(low, "rotation rate:") {
				if strings.Contains(low, "solid state") {
					res = "SSD"
					break
				}
				if strings.Contains(low, "rpm") {
					res = "HDD"
					break
				}
			}
		}
	}
	usbSmartCache.Store(key, res)
}

func probeUSBSmartRotation(name, serial string, sizeBytes uint64) string {
	key := fmt.Sprintf("%s|%s|%d", name, serial, sizeBytes)
	if cached, ok := usbSmartCache.Load(key); ok {
		return cached.(string)
	}
	enqueueSmartProbe(smartProbeReq{kind: "usb", name: name, serial: serial, sizeBytes: sizeBytes})
	return ""
}

func diskHasPUQBootPartition(devPath string, lbs uint64) bool {
	if lbs < 512 {
		lbs = 512
	}
	f, err := os.Open(devPath)
	if err != nil {
		return false
	}
	defer f.Close()

	hdr := make([]byte, 92)
	if _, err := f.ReadAt(hdr, int64(lbs)); err != nil {
		return false
	}
	if string(hdr[0:8]) != "EFI PART" {
		return false
	}
	partStartLBA := binary.LittleEndian.Uint64(hdr[72:80])
	numEntries := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entrySize < 128 || numEntries == 0 || numEntries > 128 {
		return false
	}
	table := make([]byte, int(numEntries)*int(entrySize))
	if _, err := f.ReadAt(table, int64(partStartLBA*lbs)); err != nil {
		return false
	}
	for i := uint32(0); i < numEntries; i++ {
		off := int(i * entrySize)
		nameBytes := table[off+56 : off+128]
		u16 := make([]uint16, 36)
		for j := 0; j < 36; j++ {
			u16[j] = binary.LittleEndian.Uint16(nameBytes[j*2 : j*2+2])
		}
		partName := strings.TrimRight(string(utf16.Decode(u16)), "\x00 ")
		if strings.EqualFold(partName, "PUQBOOT") {
			return true
		}
	}
	return false
}
