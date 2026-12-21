// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/system"
)

func runCommandWithTimeout(timeout time.Duration, name string, args ...string) (string, error) {
	return runCommandWithEnvTimeout(timeout, nil, name, args...)
}

func runCommandWithEnvTimeout(timeout time.Duration, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("%s timed out after %s", name, timeout)
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return "", fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func (m *Manager) resolveDrive(name string) (*system.DiskInfo, PoolsConfig, error) {
	disk, err := resolveDiskByNameOrPath(name)
	if err != nil {
		return nil, PoolsConfig{}, err
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, PoolsConfig{}, err
	}
	return disk, cfg, nil
}

func poolForDisk(cfg PoolsConfig, devPath string) *PoolRecord {
	for i := range cfg.Pools {
		for _, d := range cfg.Pools[i].Disks {
			if d == devPath {
				return &cfg.Pools[i]
			}
		}
	}
	return nil
}

func hotSpareForDisk(cfg PoolsConfig, devPath string) *HotSpareRecord {
	for i := range cfg.HotSpares {
		if cfg.HotSpares[i].DiskDev == devPath {
			return &cfg.HotSpares[i]
		}
	}
	return nil
}

func hotSpareForDiskInfo(cfg PoolsConfig, disk system.DiskInfo) *HotSpareRecord {
	canonID := canonicalHotSpareDiskID(disk.DiskUUID)
	for i := range cfg.HotSpares {
		hs := &cfg.HotSpares[i]
		if hs.DiskDev == disk.DevPath || (canonID != "" && hs.DiskID != "" && canonicalHotSpareDiskID(hs.DiskID) == canonID) {
			return hs
		}
	}
	return nil
}

func diskInDataArray(arrays []system.MDArrayInfo, devPath string) bool {
	for _, arr := range arrays {
		if arr.Name == "md0" || arr.Name == "md1" {
			continue
		}
		for _, member := range arr.Members {
			part := member
			if idx := strings.Index(part, "["); idx > 0 {
				part = part[:idx]
			}
			disk, _ := partitionDiskAndNumber(filepath.Join("/dev", part))
			if disk == devPath {
				return true
			}
		}
	}
	return false
}

func findArrayByName(arrays []system.MDArrayInfo, name string) *system.MDArrayInfo {
	for i := range arrays {
		if arrays[i].Name == name {
			return &arrays[i]
		}
	}
	return nil
}

func md0Array(arrays []system.MDArrayInfo) *system.MDArrayInfo {
	return findArrayByName(arrays, "md0")
}

// requireFreeDrive rejects disks that are Boot USB, active pool members, hot spares,
// or active participants of data RAID arrays. A free drive may still belong to the
// 12 GiB system RAID, but it must not be the last healthy md0 member.
func (m *Manager) requireFreeDrive(name string) (*system.DiskInfo, PoolsConfig, error) {
	return m.requireFreeDriveEx(name, false)
}

func (m *Manager) requireFreeDriveEx(name string, ignoreBenchmark bool) (*system.DiskInfo, PoolsConfig, error) {
	disk, cfg, err := m.resolveDrive(name)
	if err != nil {
		return nil, PoolsConfig{}, err
	}
	if disk.IsBootUSB || disk.ReadOnly {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is protected (Boot USB or read-only)", disk.DevPath)
	}
	if disk.BusType == "USB" && !isUSBInternal(*disk, cfg) {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is an external USB device; convert it to Internal Storage first", disk.DevPath)
	}
	if p := poolForDisk(cfg, disk.DevPath); p != nil {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s belongs to %s; remove or replace it from the pool first", disk.DevPath, p.Name)
	}
	if c := cacheForDisk(cfg, disk.DevPath, disk.DiskUUID); c != nil {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is used by SSD cache %s", disk.DevPath, c.ID)
	}
	if hs := hotSpareForDiskInfo(cfg, *disk); hs != nil {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is assigned as a Hot Spare", disk.DevPath)
	}
	if _, deact := isDiskDeactivated(cfg, *disk); deact {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is deactivated; activate it first", disk.DevPath)
	}
	if busyOp, busy := m.isDiskBusyEx(cfg, disk.DevPath, disk.DiskUUID, ignoreBenchmark); busy {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is currently busy (%s)", disk.DevPath, busyOp)
	}
	sysInfo := system.CollectSystemInfo()
	if diskInDataArray(sysInfo.Arrays, disk.DevPath) {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is an active participant of a data RAID array", disk.DevPath)
	}
	if md0 := md0Array(sysInfo.Arrays); md0 != nil {
		for _, member := range md0.Members {
			part := member
			if idx := strings.Index(part, "["); idx > 0 {
				part = part[:idx]
			}
			memberDisk, _ := partitionDiskAndNumber(filepath.Join("/dev", part))
			if memberDisk == disk.DevPath && strings.Count(md0.SyncStatus, "U") <= 1 {
				return nil, PoolsConfig{}, errors.New("refusing to erase the last healthy disk of the 12 GiB system RAID (md0)")
			}
		}
	}
	return disk, cfg, nil
}

func wrapDriveUtilityError(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "executable file not found") {
		return fmt.Errorf("required utility is missing from the OS image: %w", err)
	}
	return err
}

// LocateDrive triggers the enclosure locate LED via ledctl.
func (m *Manager) LocateDrive(name string) error {
	disk, _, err := m.resolveDrive(name)
	if err != nil {
		return err
	}
	if disk.IsBootUSB {
		return errors.New("cannot locate the Boot USB device")
	}
	if _, err := runCommandWithTimeout(15*time.Second, "ledctl", "locate="+disk.DevPath); err != nil {
		return fmt.Errorf("locate drive via ledctl: %w", err)
	}
	return nil
}

func randomDrivePassword() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// SecureEraseDrive erases a free drive with hdparm or nvme-cli. The caller must
// verify the account password before invoking this method.
func (m *Manager) SecureEraseDrive(name string) error {
	disk, _, err := m.requireFreeDrive(name)
	if err != nil {
		return err
	}
	m.setActiveErase(disk.DevPath, true)
	defer m.setActiveErase(disk.DevPath, false)

	// Safely detach p1/p2 from md0/md1 before wiping the physical drive.
	sysInfo := system.CollectSystemInfo()
	if diskInSystemRAID(sysInfo.Arrays, disk.DevPath) {
		p1 := boot.PartitionPath(disk.DevPath, 1)
		p2 := boot.PartitionPath(disk.DevPath, 2)
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p1)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
	}

	if strings.EqualFold(disk.BusType, "NVMe") || strings.HasPrefix(disk.Name, "nvme") {
		if _, err := runCommandWithTimeout(30*time.Minute, "nvme", "format", disk.DevPath, "-s", "1", "--force"); err != nil {
			return fmt.Errorf("nvme secure erase: %w", wrapDriveUtilityError(err))
		}
	} else {
		pass, err := randomDrivePassword()
		if err != nil {
			return fmt.Errorf("generate temporary security password: %w", err)
		}
		if _, err := runCommandWithTimeout(30*time.Second, "hdparm", "--user-master", "u", "--security-set-pass", pass, disk.DevPath); err != nil {
			return fmt.Errorf("hdparm security-set-pass: %w; the drive may not support ATA Secure Erase", wrapDriveUtilityError(err))
		}
		if _, err := runCommandWithTimeout(30*time.Minute, "hdparm", "--user-master", "u", "--security-erase", pass, disk.DevPath); err != nil {
			_, _ = runCommandWithTimeout(30*time.Second, "hdparm", "--user-master", "u", "--security-disable", pass, disk.DevPath)
			return fmt.Errorf("hdparm security-erase: %w", wrapDriveUtilityError(err))
		}
	}
	_, _ = runCommandWithTimeout(15*time.Second, "wipefs", "-a", disk.DevPath)
	_, _ = runCommandWithTimeout(15*time.Second, "blockdev", "--rereadpt", disk.DevPath)
	return nil
}
