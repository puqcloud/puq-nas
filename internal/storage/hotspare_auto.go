// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"os"
	"path/filepath"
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
	livePVs := m.probeLiveLVMPVs()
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
		if d.IsBootUSB || d.PoolID != "" || d.Status == "SSD Cache" || d.Status == "Conflict" {
			blocked[d.DevPath] = true
		} else if verifyDiskDataPartitionsFree(d.DevPath, cfg, livePVs, "/sys") != nil {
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
			if p.UnassignedMissingDrives > 0 {
				if m.healIncompletePoolMemberLayers(p.ID) {
					return
				}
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
			}, p.MinRepairDiskBytes, poolClass)
			// Prefer larger spares first so multi-layer PUQ-HR slices are satisfied cleanly.
			sort.SliceStable(candidates, func(i, j int) bool {
				ai := meta[candidates[i].DiskDev].AvailableBytes
				aj := meta[candidates[j].DiskDev].AvailableBytes
				if ai == aj {
					return candidates[i].DiskDev < candidates[j].DiskDev
				}
				return ai > aj
			})
			missingToFill := p.UnassignedMissingDrives
			if missingToFill <= 0 {
				missingToFill = p.InsufficientDrives
			}
			if missingToFill > 1 && len(candidates) > 1 {
				batch := make([]string, 0, missingToFill)
				for _, hs := range candidates {
					batch = append(batch, hs.DiskDev)
					if len(batch) >= missingToFill {
						break
					}
				}
				if _, err := m.RepairPool(p.ID, batch); err == nil {
					m.clearAutoReplaceFailure("pool:" + p.ID)
					m.emitChange("auto_replace_started", "info", "Auto Replacement started",
						fmt.Sprintf("Hot Spares (%s) replaced failed drives in %s.", strings.Join(batch, ", "), p.Name))
					return
				}
			}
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
				if m.tryAutoReplaceOneCache(cache, hs) {
					return
				}
			}
		}
	}
}

func (m *Manager) tryAutoReplaceOneCache(cache SSDCacheStatus, hs HotSpareRecord) bool {
	releaseLVM, lvmErr := m.beginLVMOp(cache.VGName, "Auto-Replacing SSD Cache")
	if lvmErr != nil {
		return false
	}

	freshCfg, err := m.loadConfig()
	if err != nil {
		releaseLVM()
		return false
	}
	var liveRec *SSDCacheRecord
	for i := range freshCfg.Caches {
		if freshCfg.Caches[i].ID == cache.ID {
			cp := freshCfg.Caches[i]
			liveRec = &cp
			break
		}
	}
	if liveRec == nil {
		releaseLVM()
		return false
	}
	if cur := m.cacheJob(cache.ID); cur != nil && cur.Busy {
		releaseLVM()
		return false
	}
	if !isOriginLVCached(liveRec.OriginLV) || !cacheVolExistsInVG(liveRec.VGName, liveRec.CacheVolName) {
		releaseLVM()
		return false
	}

	m.InvalidateSSDCacheTelemetry()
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
	go m.pollCacheRepairProgress(cache.ID, *liveRec, stop)
	repErr := m.replaceCacheWithSpare(cache, hs.DiskDev)
	close(stop)
	if repErr != nil {
		releaseLVM()
		m.setCacheJob(cache.ID, nil)
		m.emitJobProgress(cache.PoolID)
		m.emitAutoReplaceFailure("cache:"+cache.ID, "SSD cache Auto Replacement failed",
			fmt.Sprintf("Could not use %s for cache %s: %v", hs.DiskDev, cache.ID, repErr))
		return false
	}

	sys2 := system.CollectSystemInfo()
	byID2, byDev2 := diskLookupMaps(sys2.Disks)
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	_ = runCmd("", noUdevEnv, "lvm", "vgreduce", "--removemissing", cache.VGName)
	if live := liveCachePartitions(*liveRec); len(live) > 0 {
		liveSet := make(map[string]bool, len(live))
		for _, p := range live {
			liveSet[p] = true
		}
		candidatesParts := scanCachePartitionLabels(sys2.Disks, cachePartitionLabel(cache.ID))
		if len(freshCfg.Caches) == 1 {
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
		pruneResolvedDeactivatedDisks(latest, fresh.Disks, fresh.Arrays)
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
	releaseLVM()
	waitCacheSyncComplete(*liveRec, 25*time.Minute, func(pct float64) {
		m.updateCacheJobPercent(cache.ID, pct)
		m.emitJobProgress(cache.PoolID)
	})
	m.InvalidateSSDCacheTelemetry()
	for _, c := range cfg2.Caches {
		if c.ID == cache.ID {
			_, _, _ = m.cacheStatusCached(c)
			break
		}
	}
	m.setCacheJob(cache.ID, nil)
	m.InvalidateOverviewCache()
	m.emitJobProgress(cache.PoolID)
	m.clearAutoReplaceFailure("cache:" + cache.ID)
	m.emitChange("auto_replace_cache_started", "info", "SSD cache Auto Replacement completed",
		fmt.Sprintf("Hot Spare %s replaced a failed cache SSD in %s.", hs.DiskDev, cache.ID))
	return true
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

func cacheStagingLabel(cacheID string) string {
	suffix := strings.TrimPrefix(cacheID, "cache-")
	label := "PUQNAS-SPARE-" + suffix
	if len(label) > 36 {
		label = label[:36]
	}
	return label
}

func (m *Manager) replaceCacheWithSpare(cache SSDCacheStatus, spareDev string) error {
	spare, err := resolveDiskByNameOrPath(spareDev)
	if err != nil {
		return err
	}
	if cfg, cfgErr := m.loadConfig(); cfgErr == nil {
		if err := m.verifyDiskFreeForAllocation(spare.DevPath, cfg); err != nil {
			return err
		}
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
	part, err := appendGPTPartition(spare.DevPath, sizeMiB, cacheStagingLabel(cache.ID))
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
			if _, pNum := partitionDiskAndNumber(part); pNum >= 3 {
				_ = runCmd("", nil, "sgdisk", "-c", fmt.Sprintf("%d:%s", pNum, cachePartitionLabel(cache.ID)), spare.DevPath)
			}
			return nil
		} else {
			lastErr = err
		}
	}
	cleanup()
	return fmt.Errorf("lvconvert --repair cachevol: %w", lastErr)
}


// healIncompletePoolMemberLayers attaches missing RAID slices onto existing pool member drives
// when a previous multi-layer repair skipped a top slice due to capacity rounding.
func (m *Manager) healIncompletePoolMemberLayers(poolID string) bool {
	cfg, err := m.loadConfig()
	if err != nil {
		return false
	}
	var poolVG string
	for _, p := range cfg.Pools {
		if p.ID == poolID {
			poolVG = p.VGName
			break
		}
	}
	if poolVG == "" {
		return false
	}
	releaseLVM, err := m.beginLVMOp(poolVG, "Completing Multi-Layer Pool Repair")
	if err != nil {
		return false
	}
	defer releaseLVM()

	cfg, err = m.loadConfig()
	if err != nil {
		return false
	}
	pIdx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return false
	}
	pool := cfg.Pools[pIdx]
	sysInfo := system.CollectSystemInfo()
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	arrByName := make(map[string]system.MDArrayInfo, len(sysInfo.Arrays))
	for _, a := range sysInfo.Arrays {
		arrByName[a.Name] = a
	}

	var healedMDs []string
	healedSet := make(map[string]bool)
	for li := range pool.Layers {
		layer := &pool.Layers[li]
		if layer.MDDev == "" || layer.SliceBytes == 0 {
			continue
		}
		arr, ok := arrByName[filepath.Base(layer.MDDev)]
		if !ok {
			continue
		}
		online := strings.Count(arr.SyncStatus, "U")
		missing := strings.Count(arr.SyncStatus, "_")
		if missing <= 0 {
			continue
		}

		disksInLayer := make(map[string]bool)
		nonFailed := 0
		for _, mem := range arr.Members {
			if strings.Contains(mem, "(F)") || strings.TrimSpace(mem) == "" {
				continue
			}
			nonFailed++
			partName := mem
			if idx := strings.Index(mem, "["); idx > 0 {
				partName = mem[:idx]
			}
			if dd, _ := partitionDiskAndNumber(filepath.Join("/dev", partName)); dd != "" {
				disksInLayer[dd] = true
			}
		}
		rebuilding := 0
		if nonFailed > online {
			rebuilding = nonFailed - online
			if rebuilding > missing {
				rebuilding = missing
			}
		}
		unassigned := missing - rebuilding
		if unassigned <= 0 {
			continue
		}

		_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", "detached")
		_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", "detached")
		for _, mem := range arr.Members {
			if !strings.Contains(mem, "(F)") {
				continue
			}
			partName := mem
			if idx := strings.Index(mem, "["); idx > 0 {
				partName = mem[:idx]
			}
			fPart := filepath.Join("/dev", partName)
			_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", fPart)
			_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", fPart)
			layer.Partitions = removeString(layer.Partitions, fPart)
		}

		for _, dev := range pool.Disks {
			if unassigned <= 0 {
				break
			}
			if disksInLayer[dev] {
				continue
			}
			d, ok := byDev[dev]
			if !ok {
				continue
			}
			if _, deact := isDiskDeactivated(cfg, d); deact {
				continue
			}
			free, gErr := gptFreeBytes(dev, d.LogicalBlockSize)
			if gErr != nil || free < layer.SliceBytes+2*1024*1024 {
				continue
			}
			partPath, pErr := appendGPTPartition(dev, layer.SliceBytes/(1024*1024), fmt.Sprintf("PUQ-%s-L%d", pool.ID, layer.Index))
			if pErr != nil {
				continue
			}
			if addErr := runCmd("", nil, "mdadm", layer.MDDev, "--add", partPath); addErr != nil {
				continue
			}
			layer.Partitions = append(layer.Partitions, partPath)
			disksInLayer[dev] = true
			unassigned--
			if !healedSet[layer.MDDev] {
				healedSet[layer.MDDev] = true
				healedMDs = append(healedMDs, layer.MDDev)
			}
		}
	}
	if len(healedMDs) == 0 {
		return false
	}

	if err := m.updateConfig(func(latest *PoolsConfig) error {
		for i := range latest.Pools {
			if latest.Pools[i].ID == pool.ID {
				latest.Pools[i].Layers = append([]MDLayerRecord(nil), pool.Layers...)
				break
			}
		}
		pruneResolvedDeactivatedDisks(latest, sysInfo.Disks, system.ReadLiveMDArrays())
		return nil
	}); err != nil {
		return false
	}

	m.mu.Lock()
	if cur := m.jobs[pool.ID]; cur != nil && cur.Busy {
		existing := make(map[string]bool, len(cur.TargetMDs))
		for _, md := range cur.TargetMDs {
			existing[md] = true
		}
		for _, md := range healedMDs {
			if !existing[md] {
				cur.TargetMDs = append(cur.TargetMDs, md)
			}
		}
		m.mu.Unlock()
	} else {
		m.mu.Unlock()
		m.watchMDProgressAsync(pool.ID, pool.Name, "repair", "Repairing", 1, 1, healedMDs, nil)
	}

	m.InvalidateOverviewCache()
	m.emitChange("pool_layers_healed", "info", "Multi-layer RAID repair completed slot assignment",
		fmt.Sprintf("Attached missing RAID slice(s) (%s) on active member drive in %s.", strings.Join(healedMDs, ", "), pool.Name))
	return true
}
