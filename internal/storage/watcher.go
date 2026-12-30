// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/system"
)

// StartWatcher monitors Linux block uevents (NETLINK_KOBJECT_UEVENT) plus a lightweight
// /proc/mdstat + sysfs topology loop, refreshing full disk inventory only on uevent, topology change, or slow interval.
func (m *Manager) StartWatcher(stopCh <-chan struct{}) {
	go m.cleanupOrphanBenchmarkPartitionsOnStartup()
	go m.cleanupOrphanVolumeBenchmarksOnStartup()
	go m.ApplyPersistedWriteCache()
	go m.startCacheAdvisorLoop(stopCh)
	m.StartOverviewCollector(stopCh)
	wakeCh := make(chan struct{}, 1)
	go listenBlockUevents(stopCh, wakeCh)

	go func() {
		knownDisks, knownArrays, knownDegraded := snapshotHardwareState()
		fastTopo := snapshotFastBlockTopology()
		lastFullScan := time.Now()
		lastMountCheck := time.Time{}
		ticker := time.NewTicker(2 * time.Second)
		lastAutoReplaceCheck := time.Time{}
		defer ticker.Stop()

		for {
			ueventWake := false
			select {
			case <-stopCh:
				return
			case <-wakeCh:
				ueventWake = true
				// Coalesce rapid kernel add/remove uevents before scanning.
				select {
				case <-time.After(300 * time.Millisecond):
				case <-stopCh:
					return
				}
			case <-ticker.C:
			}

			// Drain any queued wakeups.
			select {
			case <-wakeCh:
				ueventWake = true
			default:
			}

			if time.Since(lastMountCheck) >= 10*time.Second {
				lastMountCheck = time.Now()
				go m.EnsureNativePoolsMounted()
			}

			curFastTopo := snapshotFastBlockTopology()
			fullInterval := 45 * time.Second
			if curFastTopo.anySyncActive {
				fullInterval = 90 * time.Second
			}
			topoChanged := ueventWake || curFastTopo.signature != fastTopo.signature
			if !topoChanged && time.Since(lastFullScan) < fullInterval {
				continue
			}

			if ueventWake || curFastTopo.disksChanged(fastTopo) {
				system.InvalidateDiskInventoryCache()
				m.InvalidateForeignProbeCache()
			}
			fastTopo = curFastTopo
			lastFullScan = time.Now()

			curDisks, curArrays, curDegraded := snapshotHardwareState()
			changed := false

			// 1. Detect hot-plugged drives.
			for dev, disk := range curDisks {
				if _, existed := knownDisks[dev]; !existed {
					changed = true
					detail := fmt.Sprintf("%s (%s, %s) connected. Initialize its 12 GiB system RAID in HDD/SSD to allocate.",
						disk.DevPath, formatBytesCompact(disk.SizeBytes), disk.MediaType)
					if disk.BusType == "USB" {
						detail = fmt.Sprintf("%s (%s, USB %s) connected as External Device. Mount in External Devices or convert to Internal Storage in HDD/SSD.",
							disk.DevPath, formatBytesCompact(disk.SizeBytes), disk.MediaType)
					}
					m.emitChange(
						"disk_inserted",
						"info",
						fmt.Sprintf("New drive detected (%s)", disk.DevPath),
						detail,
					)
				}
			}

			// 2. Detect hot-unplugged drives.
			for dev, oldDisk := range knownDisks {
				if _, exists := curDisks[dev]; !exists {
					changed = true
					m.handleHotUnplug(oldDisk)
					// Refresh arrays snapshot after cleanup adjustments.
					_, curArrays, curDegraded = snapshotHardwareState()
				}
			}

			// 3. Detect MD array transitions (rebuild progress or newly degraded array).
			for name, fp := range curArrays {
				if prevFP, ok := knownArrays[name]; !ok || prevFP != fp {
					changed = true
				}
				if curDegraded[name] && !knownDegraded[name] {
					if (name == "md0" || name == "md1") && m.isSystemSyncActive() {
						continue
					}
					m.emitChange(
						"raid_degraded",
						"error",
						fmt.Sprintf("RAID array /dev/%s degraded", name),
						fmt.Sprintf("Kernel reported degraded state on /dev/%s. Inspect Storage Manager -> HDD/SSD.", name),
					)
				}
			}
			for name := range knownArrays {
				if _, ok := curArrays[name]; !ok {
					changed = true
				}
			}

			knownDisks = curDisks
			knownArrays = curArrays
			knownDegraded = curDegraded

			if changed {
				if os.Geteuid() == 0 {
					system.TuneBlockDevices(system.DefaultTuningOptions())
				}
				go m.ApplyPersistedWriteCache()
				go m.EnsureNativePoolsMounted()
				m.InvalidateOverviewCache()
				m.emitChange("storage_topology_changed", "", "", "")
			}
			if !m.isExternalMonitor() && time.Since(lastAutoReplaceCheck) >= 15*time.Second {
				lastAutoReplaceCheck = time.Now()
				go m.tryAutoReplace()
			}
		}
	}()
}

func listenBlockUevents(stopCh <-chan struct{}, wakeCh chan<- struct{}) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return
	}
	defer syscall.Close(fd)

	_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 0, Usec: 500000})
	addr := &syscall.SockaddrNetlink{
		Family: syscall.AF_NETLINK,
		Groups: 1,
	}
	if err := syscall.Bind(fd, addr); err != nil {
		return
	}

	buf := make([]byte, 8192)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil || n <= 0 {
			continue
		}
		pkt := buf[:n]
		if bytes.Contains(pkt, []byte("SUBSYSTEM=block\x00")) {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	}
}

type fastBlockTopology struct {
	disksSig      string
	signature     string
	anySyncActive bool
}

func (f fastBlockTopology) disksChanged(prev fastBlockTopology) bool {
	return f.disksSig != prev.disksSig
}

func snapshotFastBlockTopology() fastBlockTopology {
	var diskParts []string
	if entries, err := os.ReadDir("/sys/block"); err == nil {
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "dm-") || strings.HasPrefix(name, "md") || strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "nbd") {
				continue
			}
			rawSize, _ := os.ReadFile(filepath.Join("/sys/block", name, "size"))
			sz := strings.TrimSpace(string(rawSize))
			if sz == "" || sz == "0" {
				continue
			}
			diskParts = append(diskParts, name+":"+sz)
		}
	}
	disksSig := strings.Join(diskParts, ",")

	mdRaw, _ := os.ReadFile("/proc/mdstat")
	mdStr := string(mdRaw)
	syncActive := strings.Contains(mdStr, "recovery =") ||
		strings.Contains(mdStr, "resync =") ||
		strings.Contains(mdStr, "reshape =") ||
		strings.Contains(mdStr, "check =") ||
		strings.Contains(mdStr, "repair =")

	return fastBlockTopology{
		disksSig:      disksSig,
		signature:     disksSig + "|" + mdStr,
		anySyncActive: syncActive,
	}
}

func snapshotHardwareState() (map[string]system.DiskInfo, map[string]string, map[string]bool) {
	sysInfo := system.CollectSystemInfoCached(2 * time.Second)
	disks := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		if d.IsBootUSB {
			continue
		}
		disks[d.DevPath] = d
	}
	arrays := make(map[string]string, len(sysInfo.Arrays))
	degraded := make(map[string]bool, len(sysInfo.Arrays))
	for _, a := range sysInfo.Arrays {
		arrays[a.Name] = a.State + "|" + a.SyncStatus + "|" + strings.TrimSpace(a.SyncAction) + "|" + strings.Join(a.Members, ",")
		if strings.Contains(a.SyncStatus, "_") {
			degraded[a.Name] = true
		}
	}
	return disks, arrays, degraded
}

func (m *Manager) handleHotUnplug(oldDisk system.DiskInfo) {
	// Always shrink missing free slots out of md0 / md1 if possible,
	// unless the disk belonged to an active pool (handled below too).
	p1 := boot.PartitionPath(oldDisk.DevPath, 1)
	p2 := boot.PartitionPath(oldDisk.DevPath, 2)

	if m.rt == nil {
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		return
	}
	if _, unlocked := m.rt.MasterKey(); !unlocked {
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		return
	}

	cfg, err := m.loadConfig()
	if err != nil {
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		return
	}

	var memberPool *PoolRecord
	for i := range cfg.Pools {
		p := &cfg.Pools[i]
		for _, pd := range p.Disks {
			if pd == oldDisk.DevPath {
				memberPool = p
				break
			}
		}
		if memberPool != nil {
			break
		}
	}

	if memberPool != nil {
		for _, layer := range memberPool.Layers {
			if layer.MDDev == "" {
				continue
			}
			_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", "detached")
			_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", "detached")
			for _, part := range layer.Partitions {
				if pd, _ := partitionDiskAndNumber(part); pd == oldDisk.DevPath {
					_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", part)
					_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", part)
				}
			}
		}
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		_ = m.updateConfig(func(latest *PoolsConfig) error {
			latest.DeactivatedDisks[diskDeactivatedKey(oldDisk)] = "Disconnected from " + memberPool.Name
			return nil
		})
		if latestCfg, lerr := m.loadConfig(); lerr == nil && m.isPoolCrashed(memberPool.ID, latestCfg) {
			crashedPoolID := memberPool.ID
			crashedPoolName := memberPool.Name
			var affectedVols []VolumeRecord
			for _, v := range latestCfg.Volumes {
				if v.PoolID == crashedPoolID {
					affectedVols = append(affectedVols, v)
				}
			}
			go func(vols []VolumeRecord, pName string) {
				for _, vol := range vols {
					qCtx, qCancel := context.WithTimeout(context.Background(), 20*time.Second)
					_ = m.notifyVMEngine(qCtx, vol.ID)
					_ = m.notifyAppsEngine(qCtx, "quiesce", vol.ID, true)
					qCancel()
					detachVolumeLoopAndExportMounts(vol)
					if vol.MountPath != "" {
						_ = unmountSubtreeMounts(vol.MountPath, true, true)
					}
				}
				m.InvalidateOverviewCache()
				m.emitChange(
					"pool_crashed",
					"error",
					fmt.Sprintf("Storage pool %s crashed", pName),
					fmt.Sprintf("Storage pool %s exceeded fault tolerance and is unrecoverable. Dependent services on its volumes were stopped.", pName),
				)
			}(affectedVols, crashedPoolName)
		}
		m.emitChange(
			"pool_disk_unplugged",
			"error",
			fmt.Sprintf("Drive %s disconnected from %s", oldDisk.DevPath, memberPool.Name),
			fmt.Sprintf("Physical drive %s (%s) was removed while assigned to %s. Pool redundancy may be degraded.",
				oldDisk.DevPath, oldDisk.MediaType, memberPool.Name),
		)
		return
	}

	if memberCache := cacheForDisk(cfg, oldDisk.DevPath, oldDisk.DiskUUID); memberCache != nil {
		markMissingCacheSubLVsError(*memberCache, oldDisk.DevPath)
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
		if normalizeSSDCacheMode(memberCache.Mode) == "readonly" {
			// Read-only (writethrough) cache has no dirty data; detach immediately so dead cache sectors never cause Btrfs EIO.
			cacheID := memberCache.ID
			m.emitChange(
				"cache_disk_unplugged",
				"warning",
				fmt.Sprintf("Read-only SSD Cache drive %s disconnected", oldDisk.DevPath),
				fmt.Sprintf("Drive %s was removed from read-only SSD Cache %s; detaching cache automatically to keep volume online.", oldDisk.DevPath, cacheID),
			)
			go func() {
				_, _ = m.StartRemoveSSDCache(cacheID, true)
			}()
			return
		}
		_ = m.updateConfig(func(latest *PoolsConfig) error {
			latest.DeactivatedDisks[diskDeactivatedKey(oldDisk)] = "Disconnected from SSD Cache (" + memberCache.ID + ")"
			return nil
		})
		m.InvalidateSSDCacheTelemetry()
		m.InvalidateOverviewCache()
		m.emitChange(
			"cache_disk_unplugged",
			"error",
			fmt.Sprintf("SSD Cache drive %s disconnected", oldDisk.DevPath),
			fmt.Sprintf("Physical drive %s (%s) was removed from SSD Cache %s.", oldDisk.DevPath, oldDisk.MediaType, memberCache.ID),
		)
		if !m.isExternalMonitor() {
			go m.tryAutoReplace()
		}
		return
	}

	// Free, Hot Spare, or previously Deactivated drive unplugged: shrink system md0/md1 cleanly so no false Degraded remains.
	oldCanonID := canonicalHotSpareDiskID(oldDisk.DiskUUID)
	_ = m.updateConfig(func(latest *PoolsConfig) error {
		cfgChanged := false
		filteredHS := make([]HotSpareRecord, 0, len(latest.HotSpares))
		for _, hs := range latest.HotSpares {
			if hs.DiskDev == oldDisk.DevPath || (oldCanonID != "" && hs.DiskID != "" && canonicalHotSpareDiskID(hs.DiskID) == oldCanonID) {
				cfgChanged = true
			} else {
				filteredHS = append(filteredHS, hs)
			}
		}
		latest.HotSpares = filteredHS
		if deleteDeactivatedDisk(latest, oldDisk) {
			cfgChanged = true
		}
		if !cfgChanged {
			return nil
		}
		return nil
	})

	shrinkSystemMDAfterUnplug("/dev/md0", p1)
	shrinkSystemMDAfterUnplug("/dev/md1", p2)
	m.emitChange(
		"disk_unplugged",
		"warning",
		fmt.Sprintf("Drive %s disconnected", oldDisk.DevPath),
		fmt.Sprintf("Unallocated %s drive (%s) was removed cleanly and system RAID adjusted.", oldDisk.MediaType, formatBytesCompact(oldDisk.SizeBytes)),
	)
}

func shrinkSystemMDAfterUnplug(mdDev, missingPart string) {
	_ = runCmd("", nil, "mdadm", "--readwrite", mdDev)
	_ = runCmd("", nil, "mdadm", mdDev, "--fail", "detached")
	_ = runCmd("", nil, "mdadm", mdDev, "--remove", "detached")
	if missingPart != "" {
		_ = runCmd("", nil, "mdadm", mdDev, "--fail", missingPart)
		_ = runCmd("", nil, "mdadm", mdDev, "--remove", missingPart)
	}

	name := filepath.Base(mdDev)
	liveCount := 0
	for _, arr := range system.CollectSystemInfo().Arrays {
		if arr.Name != name {
			continue
		}
		for _, member := range arr.Members {
			if !strings.Contains(member, "(F)") {
				liveCount++
			}
		}
		break
	}
	curSlots := readSysfsRAIDDisks(mdDev)
	if liveCount >= 1 && liveCount < curSlots {
		_ = runCmd("", nil, "mdadm", "--grow", mdDev, fmt.Sprintf("--raid-devices=%d", liveCount), "--force")
	}
}

func formatBytesCompact(bytes uint64) string {
	const gib = 1024 * 1024 * 1024
	if bytes >= gib {
		return fmt.Sprintf("%.1f GiB", float64(bytes)/float64(gib))
	}
	return fmt.Sprintf("%d MiB", bytes/(1024*1024))
}
