// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/system"
)

const externalMountRoot = "/mnt/external"

// ExternalPartition describes one partition discovered on a removable USB storage device.
type ExternalPartition struct {
	PartDev    string `json:"part_dev"`
	Name       string `json:"name"`
	FSType     string `json:"fs_type"`
	Label      string `json:"label,omitempty"`
	UUID       string `json:"uuid,omitempty"`
	IsLUKS     bool   `json:"is_luks,omitempty"`
	Mounted    bool   `json:"mounted"`
	MountPath  string `json:"mount_path,omitempty"`
	TotalBytes uint64 `json:"total_bytes,omitempty"`
	UsedBytes  uint64 `json:"used_bytes,omitempty"`
	FreeBytes  uint64 `json:"free_bytes,omitempty"`
}

// ExternalDriveView describes a USB drive currently operating in removable External Device mode.
type ExternalDriveView struct {
	DevPath    string              `json:"dev_path"`
	Name       string              `json:"name"`
	ByPath     string              `json:"by_path"`
	Model      string              `json:"model"`
	Vendor     string              `json:"vendor"`
	SizeBytes  uint64              `json:"size_bytes"`
	MediaType  string              `json:"media_type"`
	Mounted    bool                `json:"mounted"`
	Partitions []ExternalPartition `json:"partitions"`
}

// mediaClass groups NVMe, SATA/SAS SSD, and USB Flash into unified "FLASH" while keeping "HDD" separate.
func mediaClass(mediaType string) string {
	switch strings.ToUpper(strings.TrimSpace(mediaType)) {
	case "NVME", "SSD", "USB":
		return "FLASH"
	case "HDD":
		return "HDD"
	default:
		return strings.ToUpper(strings.TrimSpace(mediaType))
	}
}

func isUSBInternal(d system.DiskInfo, cfg PoolsConfig) bool {
	if d.BusType != "USB" || d.IsBootUSB {
		return true
	}
	if cfg.InternalUSBDisks != nil {
		if cfg.InternalUSBDisks[d.DevPath] ||
			(d.ByPath != "" && cfg.InternalUSBDisks[d.ByPath]) ||
			(d.DiskUUID != "" && cfg.InternalUSBDisks[d.DiskUUID]) {
			return true
		}
	}
	for _, p := range cfg.Pools {
		for _, pd := range p.Disks {
			if pd == d.DevPath {
				return true
			}
		}
	}
	for _, c := range cfg.Caches {
		for _, cd := range c.Disks {
			if cd == d.DevPath {
				return true
			}
		}
	}
	for _, hs := range cfg.HotSpares {
		if hs.DiskDev == d.DevPath || (d.DiskUUID != "" && hs.DiskID == d.DiskUUID) {
			return true
		}
	}
	return false
}

func readExternalMounts() map[string]string {
	mounts := make(map[string]string)
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return mounts
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		dev := fields[0]
		mnt := fields[1]
		if strings.HasPrefix(mnt, externalMountRoot+"/") {
			mounts[dev] = mnt
		}
	}
	return mounts
}

func probeBlockPartMeta(partDev string) (fsType, label, uuid string, ok bool) {
	out, err := exec.Command("blkid", "-o", "export", partDev).Output()
	if err != nil {
		return "", "", "", false
	}
	for _, line := range strings.Split(string(out), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if k, v, found := strings.Cut(trim, "="); found {
			switch k {
			case "TYPE":
				fsType = strings.ToLower(strings.TrimSpace(v))
			case "LABEL":
				label = strings.TrimSpace(v)
			case "UUID":
				uuid = strings.TrimSpace(v)
			}
		}
	}
	return fsType, label, uuid, fsType != ""
}

func discoverExternalPartitionNodes(diskDev string) []string {
	entries, err := os.ReadDir(filepath.Join("/sys/block", filepath.Base(diskDev)))
	if err == nil {
		var parts []string
		base := filepath.Base(diskDev)
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, base) && name != base {
				part := filepath.Join("/dev", name)
				if _, statErr := os.Stat(part); statErr == nil {
					parts = append(parts, part)
				}
			}
		}
		if len(parts) > 0 {
			return parts
		}
	}
	// Fallback check for superfloppy formatted whole disk.
	if _, _, _, ok := probeBlockPartMeta(diskDev); ok {
		return []string{diskDev}
	}
	return nil
}

func probeExternalDrives(disks []system.DiskInfo, cfg PoolsConfig) []ExternalDriveView {
	mnts := readExternalMounts()
	out := []ExternalDriveView{}
	for _, d := range disks {
		if d.IsBootUSB || d.BusType != "USB" || isUSBInternal(d, cfg) {
			continue
		}
		nodes := discoverExternalPartitionNodes(d.DevPath)
		parts := make([]ExternalPartition, 0, len(nodes))
		anyMounted := false
		for _, node := range nodes {
			fsType, label, uuid, _ := probeBlockPartMeta(node)
			mntPath, isMnt := mnts[node]
			ep := ExternalPartition{
				PartDev:   node,
				Name:      filepath.Base(node),
				FSType:    fsType,
				Label:     label,
				UUID:      uuid,
				IsLUKS:    fsType == "crypto_luks",
				Mounted:   isMnt,
				MountPath: mntPath,
			}
			if isMnt {
				anyMounted = true
				var st syscall.Statfs_t
				if err := syscall.Statfs(mntPath, &st); err == nil && st.Bsize > 0 {
					bsize := uint64(st.Bsize)
					ep.TotalBytes = st.Blocks * bsize
					ep.FreeBytes = st.Bavail * bsize
					if st.Blocks >= st.Bfree {
						ep.UsedBytes = (st.Blocks - st.Bfree) * bsize
					}
				}
			}
			parts = append(parts, ep)
		}
		out = append(out, ExternalDriveView{
			DevPath:    d.DevPath,
			Name:       d.Name,
			ByPath:     d.ByPath,
			Model:      d.Model,
			Vendor:     d.Vendor,
			SizeBytes:  d.SizeBytes,
			MediaType:  d.MediaType,
			Mounted:    anyMounted,
			Partitions: parts,
		})
	}
	return out
}

// MountExternalDrive safely mounts supported partitions of a removable USB drive under /mnt/external/.
func (m *Manager) MountExternalDrive(diskNameOrPath string) ([]ExternalPartition, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	target, err := resolveDiskByNameOrPath(diskNameOrPath)
	if err != nil {
		return nil, err
	}
	if target.IsBootUSB || target.BusType != "USB" {
		return nil, fmt.Errorf("drive %s is not a removable external USB drive", target.DevPath)
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	if isUSBInternal(*target, cfg) {
		return nil, fmt.Errorf("drive %s is configured in Internal Storage mode", target.DevPath)
	}

	nodes := discoverExternalPartitionNodes(target.DevPath)
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no mountable filesystem partitions detected on %s", target.DevPath)
	}

	mnts := readExternalMounts()
	var mounted []ExternalPartition
	for _, node := range nodes {
		fsType, label, uuid, ok := probeBlockPartMeta(node)
		if !ok || fsType == "crypto_luks" || fsType == "linux_raid_member" || fsType == "lvm2_member" {
			continue
		}
		if existing, isMnt := mnts[node]; isMnt {
			mounted = append(mounted, ExternalPartition{
				PartDev:   node,
				Name:      filepath.Base(node),
				FSType:    fsType,
				Label:     label,
				UUID:      uuid,
				Mounted:   true,
				MountPath: existing,
			})
			continue
		}

		mntType := fsType
		if fsType == "ntfs" {
			mntType = "ntfs3"
		}
		mntDir := filepath.Join(externalMountRoot, filepath.Base(node))
		if err := os.MkdirAll(mntDir, 0o755); err != nil {
			return mounted, err
		}
		opts := "nodev,nosuid,noexec"
		if mntType == "vfat" || mntType == "exfat" || mntType == "ntfs3" {
			opts += ",umask=0022"
		}
		if err := runCmd("", nil, "mount", "-t", mntType, "-o", opts, node, mntDir); err != nil {
			if fsType == "ntfs" {
				// Retry with default mount type in case kernel uses ntfs-3g/fuse or legacy ntfs.
				if errFallback := runCmd("", nil, "mount", "-o", "nodev,nosuid,noexec", node, mntDir); errFallback != nil {
					return mounted, fmt.Errorf("mount %s (%s): %w", node, fsType, err)
				}
			} else {
				return mounted, fmt.Errorf("mount %s (%s): %w", node, fsType, err)
			}
		}
		mounted = append(mounted, ExternalPartition{
			PartDev:   node,
			Name:      filepath.Base(node),
			FSType:    fsType,
			Label:     label,
			UUID:      uuid,
			Mounted:   true,
			MountPath: mntDir,
		})
	}
	if len(mounted) == 0 {
		return nil, fmt.Errorf("no supported filesystems (NTFS, exFAT, FAT32, ext4, Btrfs, XFS) found on %s", target.DevPath)
	}
	m.emitChange("external_mounted", "info", fmt.Sprintf("External USB mounted (%s)", target.DevPath), fmt.Sprintf("Mounted %d partition(s) safely under %s.", len(mounted), externalMountRoot))
	return mounted, nil
}

// EjectExternalDrive flushes caches and unmounts all partitions of an External USB drive for safe removal.
func (m *Manager) EjectExternalDrive(diskNameOrPath string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	target, err := resolveDiskByNameOrPath(diskNameOrPath)
	if err != nil {
		return err
	}
	syscall.Sync()
	mnts := readExternalMounts()
	unmounted := 0
	for dev, mntPath := range mnts {
		if dev == target.DevPath || strings.HasPrefix(dev, target.DevPath) {
			if err := runCmd("", nil, "umount", mntPath); err != nil {
				return fmt.Errorf("unmount %s: %w", mntPath, err)
			}
			_ = os.Remove(mntPath)
			unmounted++
		}
	}
	m.emitChange("external_ejected", "info", fmt.Sprintf("External USB ejected (%s)", target.DevPath), fmt.Sprintf("Flushed buffers and safely unmounted %d partition(s).", unmounted))
	return nil
}

// SetUSBDiskMode switches a non-boot USB drive between "external" (removable) and "internal" (system 12 GiB + pools/cache).
func (m *Manager) SetUSBDiskMode(diskNameOrPath, mode string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	target, err := resolveDiskByNameOrPath(diskNameOrPath)
	if err != nil {
		return err
	}
	if target.IsBootUSB || target.BusType != "USB" {
		return fmt.Errorf("drive %s is not a convertible non-boot USB device", target.DevPath)
	}
	cleanMode := strings.ToLower(strings.TrimSpace(mode))
	if cleanMode != "internal" && cleanMode != "external" {
		return fmt.Errorf("invalid USB mode %q: expected 'internal' or 'external'", mode)
	}

	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	if cfg.InternalUSBDisks == nil {
		cfg.InternalUSBDisks = make(map[string]bool)
	}

	if cleanMode == "internal" {
		mnts := readExternalMounts()
		for dev := range mnts {
			if dev == target.DevPath || strings.HasPrefix(dev, target.DevPath) {
				return fmt.Errorf("eject external drive %s before converting to internal storage", target.DevPath)
			}
		}
		arrays := system.CollectSystemInfo().Arrays
		md0Members := extractMDMemberDisks(arrays, "md0")
		md1Members := extractMDMemberDisks(arrays, "md1")
		inSys := md0Members[target.Name] || md1Members[target.Name]
		inPool := poolForDisk(cfg, target.DevPath) != nil || cacheForDisk(cfg, target.DevPath, target.DiskUUID) != nil
		if !inSys && !inPool {
			if err := wipeDataPartitions(target.DevPath); err != nil {
				return err
			}
		}
		if err := m.updateConfig(func(latest *PoolsConfig) error {
			if latest.InternalUSBDisks == nil {
				latest.InternalUSBDisks = make(map[string]bool)
			}
			latest.InternalUSBDisks[target.DevPath] = true
			if target.ByPath != "" {
				latest.InternalUSBDisks[target.ByPath] = true
			}
			if target.DiskUUID != "" {
				latest.InternalUSBDisks[target.DiskUUID] = true
			}
			return nil
		}); err != nil {
			return err
		}
		detail := "Initialize its mandatory 12 GiB system RAID in HDD/SSD before adding to pools or SSD cache."
		if inSys {
			detail = "System RAID (md0/md1) is already active on this USB drive."
		}
		m.emitChange("usb_mode_internal", "info", fmt.Sprintf("USB %s converted to Internal mode", target.DevPath), detail)
		return nil
	}

	// Returning to external mode requires the drive not to belong to any pool or Hot Spare.
	for _, p := range cfg.Pools {
		for _, pd := range p.Disks {
			if pd == target.DevPath {
				return fmt.Errorf("cannot switch %s to external mode while assigned to pool %s", target.DevPath, p.Name)
			}
		}
	}
	for _, hs := range cfg.HotSpares {
		if hs.DiskDev == target.DevPath {
			return fmt.Errorf("remove %s from Hot Spares before switching to external mode", target.DevPath)
		}
	}
	sysInfo := system.CollectSystemInfo()
	if extractMDMemberDisks(sysInfo.Arrays, "md0")[target.Name] {
		if countActiveMDMembers(sysInfo.Arrays, "md0") < 2 {
			return fmt.Errorf("cannot switch %s to external mode: it is the last live member of system RAID md0", target.DevPath)
		}
		p1 := boot.PartitionPath(target.DevPath, 1)
		p2 := boot.PartitionPath(target.DevPath, 2)
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p1)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
	}
	if err := wipeDataPartitions(target.DevPath); err != nil {
		return err
	}
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		delete(latest.InternalUSBDisks, target.DevPath)
		if target.ByPath != "" {
			delete(latest.InternalUSBDisks, target.ByPath)
		}
		if target.DiskUUID != "" {
			delete(latest.InternalUSBDisks, target.DiskUUID)
		}
		return nil
	}); err != nil {
		return err
	}
	m.emitChange("usb_mode_external", "info", fmt.Sprintf("USB %s returned to External Device mode", target.DevPath), "Drive is now excluded from system RAID and pool allocation.")
	return nil
}

func countActiveMDMembers(arrays []system.MDArrayInfo, name string) int {
	for _, arr := range arrays {
		if arr.Name != name {
			continue
		}
		cnt := 0
		for _, m := range arr.Members {
			if !strings.Contains(m, "(F)") {
				cnt++
			}
		}
		return cnt
	}
	return 0
}

var externalPartLabelCache sync.Map // devNode -> string

func cachedExternalPartLabel(devNode string) (string, bool) {
	if v, ok := externalPartLabelCache.Load(devNode); ok {
		s, _ := v.(string)
		return s, s != ""
	}
	_, label, _, ok := probeBlockPartMeta(devNode)
	if ok && label != "" {
		externalPartLabelCache.Store(devNode, label)
		return label, true
	}
	externalPartLabelCache.Store(devNode, "")
	return "", false
}
