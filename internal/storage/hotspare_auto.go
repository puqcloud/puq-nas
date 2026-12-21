// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

type hotSpareDiskMeta struct {
	AvailableBytes uint64
	MediaType      string
	BusType        string
}

// rankHotSpareCandidates filters matching spares and orders them from the
// smallest adequate capacity to the largest. A spare must be at least
// minBytes and match requiredClass (DD class: "HDD" or "FLASH" for SSD/NVMe).
func rankHotSpareCandidates(
	spares []HotSpareRecord,
	meta map[string]hotSpareDiskMeta,
	matches func(HotSpareRecord) bool,
	minBytes uint64,
	requiredClass string,
) []HotSpareRecord {
	type candidate struct {
		rec   HotSpareRecord
		avail uint64
	}
	cands := make([]candidate, 0, len(spares))
	for _, hs := range spares {
		if !matches(hs) {
			continue
		}
		m, ok := meta[hs.DiskDev]
		if !ok {
			continue
		}
		if requiredClass != "" && mediaClass(m.MediaType) != requiredClass {
			continue
		}
		if m.AvailableBytes < minBytes {
			continue
		}
		cands = append(cands, candidate{rec: hs, avail: m.AvailableBytes})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].avail == cands[j].avail {
			return cands[i].rec.DiskDev < cands[j].rec.DiskDev
		}
		return cands[i].avail < cands[j].avail
	})
	out := make([]HotSpareRecord, len(cands))
	for i := range cands {
		out[i] = cands[i].rec
	}
	return out
}

func (m *Manager) emitAutoReplaceFailure(key, title, detail string) {
	m.autoReplaceMu.Lock()
	if m.autoReplaceLastErr == nil {
		m.autoReplaceLastErr = make(map[string]string)
	}
	if m.autoReplaceLastErr[key] == detail {
		m.autoReplaceMu.Unlock()
		return
	}
	m.autoReplaceLastErr[key] = detail
	m.autoReplaceMu.Unlock()
	m.emitChange("auto_replace_failed", "error", title, detail)
}

func (m *Manager) clearAutoReplaceFailure(key string) {
	m.autoReplaceMu.Lock()
	delete(m.autoReplaceLastErr, key)
	m.autoReplaceMu.Unlock()
}

// tryAutoReplace is called periodically by the hardware watcher. Auto
// Replacement is always active and protects any degraded/crashed pool or SSD
// cache group as soon as a compatible Hot Spare is available.
func (m *Manager) tryAutoReplace() {
	m.autoReplaceMu.Lock()
	if m.autoReplaceRunning {
		m.autoReplaceMu.Unlock()
		return
	}
	m.autoReplaceRunning = true
	m.autoReplaceMu.Unlock()
	defer func() {
		m.autoReplaceMu.Lock()
		m.autoReplaceRunning = false
		m.autoReplaceMu.Unlock()
	}()

	cfg, err := m.loadConfig()
	if err != nil {
		return
	}
	ov, err := m.Overview()
	if err != nil {
		return
	}

	spares := ov.HotSpares
	sysInfo := system.CollectSystemInfo()
	byID, byDev := diskLookupMaps(sysInfo.Disks)
	meta := make(map[string]hotSpareDiskMeta, len(spares))
	for _, hs := range spares {
		if _, ok := meta[hs.DiskDev]; ok {
			continue
		}
		info, ok := resolveHotSpareDisk(hs, byID, byDev)
		if !ok || info.IsBootUSB {
			continue
		}
		meta[hs.DiskDev] = hotSpareDiskMeta{
			AvailableBytes: AvailableDataBytes(info.SizeBytes),
			MediaType:      info.MediaType,
			BusType:        info.BusType,
		}
	}

	mediaByDev := make(map[string]string, len(ov.Disks))
	blocked := make(map[string]bool, len(ov.Disks))
	for _, d := range ov.Disks {
		mediaByDev[d.DevPath] = d.MediaType
		if d.IsBootUSB || d.PoolID != "" || d.Status == "SSD Cache" {
			blocked[d.DevPath] = true
		}
	}

	allowGlobal := boolSetting(cfg.Settings.HotSpareAllowGlobal, true)
	replacePools := boolSetting(cfg.Settings.HotSpareAutoReplacePools, true)
	replaceCaches := boolSetting(cfg.Settings.HotSpareAutoReplaceCaches, true)
	replaceDegraded := boolSetting(cfg.Settings.HotSpareAutoReplaceDegraded, true)

	if replacePools {
		for _, p := range ov.Pools {
			if p.HealthStatus != "degraded" && p.HealthStatus != "crashed" {
				continue
			}
			if p.HealthStatus == "degraded" && !replaceDegraded {
				continue
			}
			if p.ActiveJob != nil && p.ActiveJob.Busy {
				continue
			}
			if !p.CanRepair || p.InsufficientDrives == 0 {
				continue
			}
			poolClass := ""
			for _, dev := range p.Disks {
				if mt := mediaByDev[dev]; mt != "" {
					poolClass = mediaClass(mt)
					break
				}
			}
			candidates := rankHotSpareCandidates(spares, meta, func(hs HotSpareRecord) bool {
				if blocked[hs.DiskDev] {
					return false
				}
				if len(hs.PoolIDs) == 0 && len(hs.CacheIDs) == 0 {
					return allowGlobal
				}
				for _, pid := range hs.PoolIDs {
					if pid == p.ID {
						return true
					}
				}
				return false
			}, p.RequiredSpareBytes, poolClass)
			for _, hs := range candidates {
				if _, err := m.RepairPool(p.ID, []string{hs.DiskDev}); err != nil {
					m.emitAutoReplaceFailure("pool:"+p.ID, "Auto Replacement failed",
						fmt.Sprintf("Could not use %s for %s: %v", hs.DiskDev, p.Name, err))
					continue
				}
				m.clearAutoReplaceFailure("pool:" + p.ID)
				m.emitChange("auto_replace_started", "info", "Auto Replacement started",
					fmt.Sprintf("Hot Spare %s replaced a failed drive in %s.", hs.DiskDev, p.Name))
				return
			}
		}
	}

	// Best-effort replacement for a degraded LVM RAID cachevol.
	if replaceCaches {
		for _, cache := range ov.SSDCaches {
			if !cacheSupportsHotSpare(cache.SSDCacheRecord) {
				continue
			}
			if cache.ActiveJob != nil && cache.ActiveJob.Busy {
				continue
			}
			if cur := m.cacheJob(cache.ID); cur != nil && cur.Busy {
				continue
			}
			if !m.cacheRAIDNeedsRepair(cache) && cache.MissingSlots == 0 {
				continue
			}
			reqSpareBytes := requiredCacheSpareBytes(cache.SSDCacheRecord)
			candidates := rankHotSpareCandidates(spares, meta, func(hs HotSpareRecord) bool {
				if blocked[hs.DiskDev] {
					return false
				}
				if _, busy := m.isDiskBusy(cfg, hs.DiskDev, hs.DiskID); busy {
					return false
				}
				if len(hs.PoolIDs) == 0 && len(hs.CacheIDs) == 0 {
					return allowGlobal
				}
				for _, cid := range hs.CacheIDs {
					if cid == cache.ID {
						return true
					}
				}
				return false
			}, reqSpareBytes, "FLASH")
			for _, hs := range candidates {
				m.setCacheJob(cache.ID, &PoolJobStatus{
					Operation:  "repair",
					Label:      "Repairing SSD Cache",
					Percent:    0,
					Step:       1,
					TotalSteps: 1,
					Busy:       true,
				})
				m.emitJobProgress(cache.PoolID)
				stop := make(chan struct{})
				go m.pollCacheRepairProgress(cache.ID, cache.SSDCacheRecord, stop)
				repErr := m.replaceCacheWithSpare(cache, hs.DiskDev)
				close(stop)
				if repErr != nil {
					m.setCacheJob(cache.ID, nil)
					m.emitJobProgress(cache.PoolID)
					m.emitAutoReplaceFailure("cache:"+cache.ID, "SSD cache Auto Replacement failed",
						fmt.Sprintf("Could not use %s for cache %s: %v", hs.DiskDev, cache.ID, repErr))
					continue
				}

				sys2 := system.CollectSystemInfo()
				byID2, byDev2 := diskLookupMaps(sys2.Disks)
				noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
				_ = runCmd("", noUdevEnv, "lvm", "vgreduce", "--removemissing", cache.VGName)
				if live := liveCachePartitions(cache.SSDCacheRecord); len(live) > 0 {
					liveSet := make(map[string]bool, len(live))
					for _, p := range live {
						liveSet[p] = true
					}
					candidatesParts := scanCachePartitionLabels(sys2.Disks, cachePartitionLabel(cache.ID))
					if len(cfg.Caches) == 1 {
						candidatesParts = mergeUniqueStrings(candidatesParts, scanCachePartitionLabels(sys2.Disks, "PUQNAS-CACHE"))
					}
					for _, part := range candidatesParts {
						if !liveSet[part] {
							cleanupCacheSparePartition(cache.VGName, part, true)
						}
					}
				}
				fresh := system.CollectSystemInfo()
				var cfg2 PoolsConfig
				_ = m.updateConfig(func(latest *PoolsConfig) error {
					sparesKept := make([]HotSpareRecord, 0, len(latest.HotSpares))
					for _, recHS := range latest.HotSpares {
						if recHS.DiskDev == hs.DiskDev || (hs.DiskID != "" && recHS.DiskID != "" && canonicalHotSpareDiskID(recHS.DiskID) == canonicalHotSpareDiskID(hs.DiskID)) {
							continue
						}
						if d, ok := resolveHotSpareDisk(recHS, byID2, byDev2); ok && d.DevPath == hs.DiskDev {
							continue
						}
						sparesKept = append(sparesKept, recHS)
					}
					latest.HotSpares = sparesKept
					_ = m.reconcileCacheDevices(latest, fresh.Disks)
					for i := range latest.Caches {
						if latest.Caches[i].ID != cache.ID {
							continue
						}
						cs := m.cacheStatus(latest.Caches[i])
						if !m.cacheRAIDNeedsRepair(*cs) && cs.Status == "Healthy" {
							latest.Caches[i].ExpectedDisks = len(latest.Caches[i].Disks)
						} else if latest.Caches[i].ExpectedDisks < cache.ExpectedDisks {
							latest.Caches[i].ExpectedDisks = cache.ExpectedDisks
						}
					}
					cfg2 = *latest
					return nil
				})
				if key, ok := m.rt.MasterKey(); ok {
					for _, vol := range cfg2.Volumes {
						if vol.ID == cache.VolumeID {
							_ = m.mountVolumeRecord(cfg2, vol, key)
							break
						}
					}
				}
				waitCacheSyncComplete(cache.SSDCacheRecord, 25*time.Minute, func(pct float64) {
					m.updateCacheJobPercent(cache.ID, pct)
					m.emitJobProgress(cache.PoolID)
				})
				m.setCacheJob(cache.ID, nil)
				m.emitJobProgress(cache.PoolID)
				m.clearAutoReplaceFailure("cache:" + cache.ID)
				m.emitChange("auto_replace_cache_started", "info", "SSD cache Auto Replacement completed",
					fmt.Sprintf("Hot Spare %s replaced a failed cache SSD in %s.", hs.DiskDev, cache.ID))
				return
			}
		}
	}
}

func (m *Manager) cacheRAIDNeedsRepair(cache SSDCacheStatus) bool {
	out, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,lv_attr,lv_health_status", cache.VGName)
	if err != nil {
		return false
	}
	degraded, _ := parseCacheVolHealth(out, cache.CacheVolName)
	return degraded
}

func cleanupCacheSparePartition(vgName, part string, inVG bool) {
	if part == "" {
		return
	}
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	if inVG && vgName != "" {
		// Only remove the PV label after vgreduce actually succeeded; otherwise
		// removing the label would leave another missing PV in the VG metadata.
		if err := runCmd("", noUdevEnv, "lvm", "vgreduce", vgName, part); err != nil {
			return
		}
	}
	if err := runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part); err != nil && inVG {
		return
	}
	disk, num := partitionDiskAndNumber(part)
	if disk != "" && num >= 3 {
		_ = runCmd("", nil, "sgdisk", "-d", fmt.Sprintf("%d", num), disk)
		_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), disk)
	}
}

func cacheRepairLVTargets(cache SSDCacheStatus) []string {
	out, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,lv_attr", cache.VGName)
	if err != nil {
		return []string{cache.CacheVolName, cache.CacheVolName + "_cvol"}
	}
	prioritized := []string{}
	others := []string{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 2 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
		if !strings.Contains(name, cache.CacheVolName) {
			continue
		}
		if strings.Contains(name, "_rimage_") || strings.Contains(name, "_rmeta_") {
			continue
		}
		if name == cache.CacheVolName+"_cvol" || name == cache.CacheVolName {
			prioritized = append(prioritized, name)
		} else {
			others = append(others, name)
		}
	}
	if len(prioritized) == 0 {
		prioritized = []string{cache.CacheVolName + "_cvol", cache.CacheVolName}
	}
	return append(prioritized, others...)
}

func (m *Manager) replaceCacheWithSpare(cache SSDCacheStatus, spareDev string) error {
	spare, err := resolveDiskByNameOrPath(spareDev)
	if err != nil {
		return err
	}
	if cfg, cfgErr := m.loadConfig(); cfgErr == nil {
		cleanupOrphanCacheAndBenchPartitions(cfg, spare.DevPath)
	}
	cleanupStaleCachePartitions(cache.VGName, spare.DevPath)
	perDiskBytes := requiredCacheSpareBytes(cache.SSDCacheRecord)
	sizeMiB := perDiskBytes / (1024 * 1024)
	if free, gErr := gptFreeBytes(spare.DevPath, spare.LogicalBlockSize); gErr == nil {
		if free < perDiskBytes {
			return fmt.Errorf("spare %s has insufficient free space (%s) for cache slice %s", spareDev, formatBytesCompact(free), formatBytesCompact(perDiskBytes))
		}
	} else if AvailableDataBytes(spare.SizeBytes) < perDiskBytes {
		return fmt.Errorf("spare %s is smaller than cache slice", spareDev)
	}
	part, err := appendGPTPartition(spare.DevPath, sizeMiB, cachePartitionLabel(cache.ID))
	if err != nil {
		return fmt.Errorf("create spare cache partition: %w", err)
	}
	inVG := false
	cleanup := func() { cleanupCacheSparePartition(cache.VGName, part, inVG) }
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	if err := runCmd("", noUdevEnv, "lvm", "pvcreate", "-y", part); err != nil {
		cleanup()
		return fmt.Errorf("pvcreate spare: %w", err)
	}
	if err := runCmd("", noUdevEnv, "lvm", "vgextend", cache.VGName, part); err != nil {
		cleanup()
		return fmt.Errorf("vgextend spare: %w", err)
	}
	inVG = true
	var lastErr error
	for _, lv := range cacheRepairLVTargets(cache) {
		if err := runCmd("", noUdevEnv, "lvm", "vgchange", "-ay", "--activationmode", "partial", cache.VGName); err != nil {
			lastErr = fmt.Errorf("activate VG %s: %w", cache.VGName, err)
		}
		if err := runCmd("", noUdevEnv, "lvm", "lvchange", "-ay", "--activationmode", "partial", cache.VGName+"/"+lv); err != nil {
			lastErr = fmt.Errorf("activate cache LV %s: %w", lv, err)
		}
		// Explicitly specify the SSD partition PV so LVM never allocates a cache RAID leg onto an HDD pool PV.
		if _, err := runCommandWithEnvTimeout(30*time.Minute, noUdevEnv, "lvm", "lvconvert", "--repair", "--force", "-y", cache.VGName+"/"+lv, part); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	cleanup()
	return fmt.Errorf("lvconvert --repair cachevol: %w", lastErr)
}
