// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/system"
)

func defaultTimeGrid() [][]bool {
	grid := make([][]bool, 7)
	for d := 0; d < 7; d++ {
		row := make([]bool, 24)
		for h := 0; h < 24; h++ {
			row[h] = true
		}
		grid[d] = row
	}
	return grid
}

func normalizeTimeGrid(in [][]bool) [][]bool {
	if len(in) != 7 {
		return defaultTimeGrid()
	}
	out := make([][]bool, 7)
	for d := 0; d < 7; d++ {
		if len(in[d]) != 24 {
			return defaultTimeGrid()
		}
		row := make([]bool, 24)
		copy(row, in[d])
		out[d] = row
	}
	return out
}

func normalizeMaintenanceSchedule(in MaintenanceSchedule) MaintenanceSchedule {
	out := in
	switch out.Frequency {
	case "weekly", "monthly", "quarterly", "semiannual":
	default:
		out.Frequency = "monthly"
	}
	out.TimeGrid = normalizeTimeGrid(out.TimeGrid)
	if out.Enabled && out.NextRun == "" {
		out.NextRun = computeNextScrubRun(out.Frequency)
	} else if !out.Enabled {
		out.NextRun = ""
	}
	return out
}

func normalizeStorageSettings(in StorageSettings, pools []PoolRecord) StorageSettings {
	out := in
	switch out.ScrubSchedule.Frequency {
	case "weekly", "monthly", "quarterly", "semiannual":
	default:
		out.ScrubSchedule.Frequency = "monthly"
	}
	poolMap := make(map[string]bool, len(pools))
	for _, p := range pools {
		poolMap[p.ID] = true
	}
	orderedTargets := make([]string, 0, len(pools))
	seenTargets := make(map[string]bool, len(pools))
	for _, id := range out.ScrubSchedule.TargetPools {
		if poolMap[id] && !seenTargets[id] {
			orderedTargets = append(orderedTargets, id)
			seenTargets[id] = true
		}
	}
	for _, p := range pools {
		if !seenTargets[p.ID] {
			orderedTargets = append(orderedTargets, p.ID)
			seenTargets[p.ID] = true
		}
	}
	out.ScrubSchedule.TargetPools = orderedTargets
	out.ScrubSchedule.TimeGrid = normalizeTimeGrid(out.ScrubSchedule.TimeGrid)

	if out.ScrubSchedule.Enabled && out.ScrubSchedule.NextRun == "" {
		out.ScrubSchedule.NextRun = computeNextScrubRun(out.ScrubSchedule.Frequency)
	}
	out.SpaceReclamationTimeGrid = normalizeTimeGrid(out.SpaceReclamationTimeGrid)
	out.DefragSchedule = normalizeMaintenanceSchedule(out.DefragSchedule)
	out.BalanceSchedule = normalizeMaintenanceSchedule(out.BalanceSchedule)
	if out.FastRepairEnabled == nil {
		v := true
		out.FastRepairEnabled = &v
	}
	if out.AutoRepairEnabled == nil {
		v := true
		out.AutoRepairEnabled = &v
	}
	if out.HotSpareAllowGlobal == nil {
		v := true
		out.HotSpareAllowGlobal = &v
	}
	if out.HotSpareAutoReplacePools == nil {
		v := true
		out.HotSpareAutoReplacePools = &v
	}
	if out.HotSpareAutoReplaceCaches == nil {
		v := true
		out.HotSpareAutoReplaceCaches = &v
	}
	if out.HotSpareAutoReplaceDegraded == nil {
		v := true
		out.HotSpareAutoReplaceDegraded = &v
	}
	switch out.ResyncMode {
	case "lower", "faster", "custom", "default":
	default:
		out.ResyncMode = "default"
	}
	if out.ResyncMode == "lower" {
		out.SpeedLimitMinKB = 1000
		out.SpeedLimitMaxKB = 50000
	} else if out.ResyncMode == "default" {
		out.SpeedLimitMinKB = 10000
		out.SpeedLimitMaxKB = 600000
	} else if out.ResyncMode == "faster" {
		out.SpeedLimitMinKB = 50000
		out.SpeedLimitMaxKB = 2000000
	} else if out.ResyncMode == "custom" {
		if out.SpeedLimitMinKB < 100 {
			out.SpeedLimitMinKB = 100
		}
		if out.SpeedLimitMaxKB < out.SpeedLimitMinKB {
			out.SpeedLimitMaxKB = out.SpeedLimitMinKB
		}
	}
	return out
}

func computeNextScrubRun(freq string) string {
	now := time.Now().UTC()
	switch freq {
	case "weekly":
		return now.AddDate(0, 0, 7).Format("2006-01-02")
	case "quarterly":
		return now.AddDate(0, 3, 0).Format("2006-01-02")
	case "semiannual":
		return now.AddDate(0, 6, 0).Format("2006-01-02")
	default:
		return now.AddDate(0, 1, 0).Format("2006-01-02")
	}
}

func layerMaxTolerance(mdLevel string, slots int) int {
	switch strings.ToLower(strings.TrimSpace(mdLevel)) {
	case "raid1":
		if slots >= 2 {
			return slots - 1
		}
		return 0
	case "raid5":
		if slots >= 3 {
			return 1
		}
		return 0
	case "raid6":
		if slots >= 4 {
			return 2
		}
		return 0
	case "raid10":
		if slots >= 4 {
			return 1
		}
		return 0
	default:
		return 0
	}
}

func isMDMemberRebuilding(mdName, rawMember string, _ int, _ bool) (string, bool) {
	if strings.Contains(rawMember, "(F)") {
		return "", false
	}
	trimmed := strings.TrimSpace(rawMember)
	if trimmed == "" {
		return "", false
	}
	partName := trimmed
	if idx := strings.Index(trimmed, "["); idx > 0 {
		partName = trimmed[:idx]
	}
	if partName == "" {
		return "", false
	}
	diskDev, _ := partitionDiskAndNumber(filepath.Join("/dev", partName))
	if diskDev == "" {
		return "", false
	}
	if strings.Contains(trimmed, "(S)") || strings.Contains(trimmed, "(R)") {
		return diskDev, true
	}
	if mdName != "" {
		statePath := filepath.Join("/sys/block", mdName, "md", "dev-"+partName, "state")
		if rawState, err := os.ReadFile(statePath); err == nil {
			st := strings.TrimSpace(string(rawState))
			if !strings.Contains(st, "faulty") && (strings.Contains(st, "spare") || strings.Contains(st, "replacement")) {
				return diskDev, true
			}
			return "", false
		}
	}
	return "", false
}

func evaluatePoolHealthView(
	p PoolRecord,
	arrays []system.MDArrayInfo,
	byDev map[string]system.DiskInfo,
	liveJob *PoolJobStatus,
	deactivated map[string]string,
) (healthStatus, healthSummary string, insufficient int, degradedDrives []string, remainingTol int, canRepair bool, minRepairBytes uint64) {
	healthStatus, healthSummary, insufficient, _, degradedDrives, _, remainingTol, canRepair, minRepairBytes = evaluatePoolHealthViewFull(p, arrays, byDev, liveJob, deactivated)
	return
}

func evaluatePoolHealthViewWithUnassigned(
	p PoolRecord,
	arrays []system.MDArrayInfo,
	byDev map[string]system.DiskInfo,
	liveJob *PoolJobStatus,
	deactivated map[string]string,
) (healthStatus, healthSummary string, insufficient int, unassignedMissing int, degradedDrives []string, remainingTol int, canRepair bool, minRepairBytes uint64) {
	healthStatus, healthSummary, insufficient, unassignedMissing, degradedDrives, _, remainingTol, canRepair, minRepairBytes = evaluatePoolHealthViewFull(p, arrays, byDev, liveJob, deactivated)
	return
}

func evaluatePoolHealthViewFull(
	p PoolRecord,
	arrays []system.MDArrayInfo,
	byDev map[string]system.DiskInfo,
	liveJob *PoolJobStatus,
	deactivated map[string]string,
) (healthStatus, healthSummary string, insufficient int, unassignedMissing int, degradedDrives []string, rebuildingDrives []string, remainingTol int, canRepair bool, minRepairBytes uint64) {
	arrByName := make(map[string]system.MDArrayInfo, len(arrays))
	for _, a := range arrays {
		arrByName[a.Name] = a
	}

	crashed := false
	rt := strings.ToLower(strings.TrimSpace(p.RAIDType))
	maxTol := 0
	minLayerRemTol := -1

	for _, layer := range p.Layers {
		if layer.MDDev == "" {
			// Single-disk basic/jbod slice: check disk/partition presence.
			minLayerRemTol = 0
			for _, part := range layer.Partitions {
				diskDev, _ := partitionDiskAndNumber(part)
				d, ok := byDev[diskDev]
				var deact bool
				if ok {
					_, deact = isDiskDeactivated(PoolsConfig{DeactivatedDisks: deactivated}, d)
				} else {
					_, deact = deactivated[diskDev]
				}
				if !ok || deact {
					crashed = true
					degradedDrives = append(degradedDrives, diskDev)
					insufficient++
					unassignedMissing++
				}
			}
			continue
		}

		arrName := filepath.Base(layer.MDDev)
		arr, ok := arrByName[arrName]
		if !ok || strings.EqualFold(strings.TrimSpace(arr.State), "inactive") {
			crashed = true
			insufficient++
			unassignedMissing++
			minLayerRemTol = 0
			continue
		}

		online := strings.Count(arr.SyncStatus, "U")
		missing := strings.Count(arr.SyncStatus, "_")
		if arr.SyncStatus != "" && online == 0 {
			crashed = true
		}

		layerSlots := online + missing
		if layerSlots == 0 {
			layerSlots = len(layer.Partitions)
		}
		if layerSlots == 0 {
			layerSlots = len(p.Disks)
		}

		mdLvl := strings.ToLower(strings.TrimSpace(layer.MDLevel))
		if mdLvl == "" {
			mdLvl = strings.ToLower(strings.TrimSpace(arr.RAIDLevel))
		}
		if mdLvl == "" {
			switch rt {
			case "puq-hr2":
				mdLvl = "raid6"
			case "puq-hr1":
				if layerSlots <= 2 {
					mdLvl = "raid1"
				} else {
					mdLvl = "raid5"
				}
			default:
				mdLvl = rt
			}
		}

		lTol := layerMaxTolerance(mdLvl, layerSlots)
		if lTol > maxTol {
			maxTol = lTol
		}
		layerRemTol := lTol - missing
		if layerRemTol < 0 {
			layerRemTol = 0
		}
		if minLayerRemTol < 0 || layerRemTol < minLayerRemTol {
			minLayerRemTol = layerRemTol
		}

		if lTol == 0 && missing > 0 {
			crashed = true
		} else if lTol > 0 && missing > lTol {
			// RAID 10 can survive multiple failures across separate mirror pairs while keeping online > 0.
			if mdLvl != "raid10" || online == 0 {
				crashed = true
			}
		}

		nonFailedMembers := 0
		vanishedMembers := 0
		for _, m := range arr.Members {
			if strings.Contains(m, "(F)") {
				partName := m
				if idx := strings.Index(m, "["); idx > 0 {
					partName = m[:idx]
				}
				diskDev, _ := partitionDiskAndNumber(filepath.Join("/dev", partName))
				if diskDev != "" {
					degradedDrives = append(degradedDrives, diskDev)
				}
			} else if strings.TrimSpace(m) != "" {
				partName := strings.TrimSpace(m)
				if idx := strings.Index(partName, "["); idx > 0 {
					partName = partName[:idx]
				}
				diskDev, _ := partitionDiskAndNumber(filepath.Join("/dev", partName))
				if len(byDev) > 0 && diskDev != "" {
					if _, present := byDev[diskDev]; !present {
						vanishedMembers++
						degradedDrives = append(degradedDrives, diskDev)
						continue
					}
				}
				nonFailedMembers++
				if rebDisk, ok := isMDMemberRebuilding(arr.Name, m, layerSlots, missing > 0); ok {
					rebuildingDrives = append(rebuildingDrives, rebDisk)
				}
			}
		}
		if vanishedMembers > 0 {
			if online >= vanishedMembers {
				online -= vanishedMembers
			} else {
				online = 0
			}
			missing += vanishedMembers
			if arr.SyncStatus != "" && online == 0 {
				crashed = true
			}
			if lTol == 0 && missing > 0 {
				crashed = true
			} else if lTol > 0 && missing > lTol && (mdLvl != "raid10" || online == 0) {
				crashed = true
			}
		}

		if missing > 0 {
			if minRepairBytes == 0 || layer.SliceBytes < minRepairBytes {
				minRepairBytes = layer.SliceBytes
			}
			if missing > insufficient {
				insufficient = missing
			}
			rebuilding := 0
			if nonFailedMembers > online {
				rebuilding = nonFailedMembers - online
				if rebuilding > missing {
					rebuilding = missing
				}
			}
			layerUnassigned := missing - rebuilding
			if layerUnassigned > unassignedMissing {
				unassignedMissing = layerUnassigned
			}
		}
	}

	if minLayerRemTol < 0 {
		minLayerRemTol = layerMaxTolerance(rt, len(p.Disks))
	}

	// Deduplicate degradedDrives list.
	if len(degradedDrives) > 1 {
		seen := make(map[string]bool, len(degradedDrives))
		uniq := degradedDrives[:0]
		for _, d := range degradedDrives {
			if d != "" && !seen[d] {
				seen[d] = true
				uniq = append(uniq, d)
			}
		}
		degradedDrives = uniq
	}

	// Deduplicate and sort rebuildingDrives list.
	if len(rebuildingDrives) > 0 {
		seen := make(map[string]bool, len(rebuildingDrives))
		uniq := make([]string, 0, len(rebuildingDrives))
		for _, d := range rebuildingDrives {
			if d != "" && !seen[d] {
				seen[d] = true
				uniq = append(uniq, d)
			}
		}
		sort.Strings(uniq)
		rebuildingDrives = uniq
	}

	if crashed {
		return "crashed", "Storage pool redundancy exhausted or underlying device offline.", insufficient, unassignedMissing, degradedDrives, rebuildingDrives, 0, false, minRepairBytes
	}

	if insufficient > 0 {
		canRep := unassignedMissing > 0 && (liveJob == nil || !liveJob.Busy)
		summary := fmt.Sprintf("This storage pool has degraded (%d missing drive slot(s)).", insufficient)
		if liveJob != nil && liveJob.Busy {
			if unassignedMissing == 0 {
				summary = fmt.Sprintf("%s (%.1f%%)", liveJob.Label, liveJob.Percent)
			} else {
				summary = fmt.Sprintf("%s (%.1f%%) — %d drive slot(s) still missing", liveJob.Label, liveJob.Percent, unassignedMissing)
			}
		}
		return "degraded", summary, insufficient, unassignedMissing, degradedDrives, rebuildingDrives, minLayerRemTol, canRep, minRepairBytes
	}

	if liveJob != nil && liveJob.Busy {
		return "syncing", fmt.Sprintf("%s (%.1f%%)", liveJob.Label, liveJob.Percent), 0, 0, nil, rebuildingDrives, minLayerRemTol, false, 0
	}

	return "healthy", "Storage pool is healthy.", 0, 0, nil, nil, minLayerRemTol, false, 0
}

func evaluateStorageHealth(arrays []system.MDArrayInfo, pools []PoolView, vols []VolumeView, unsynced []string, sysSyncBusy bool) (string, string) {
	degradedPools := 0
	syncingPools := 0
	syncSummary := ""
	activelyRepairingMDNames := make(map[string]bool)
	for _, p := range pools {
		if p.HealthStatus == "crashed" {
			degradedPools++
		} else if p.HealthStatus == "degraded" {
			if p.ActiveJob != nil && p.ActiveJob.Busy && p.UnassignedMissingDrives == 0 {
				syncingPools++
				if p.ActiveJob.Label != "" {
					syncSummary = fmt.Sprintf("%s: %s (%.1f%%)", p.Name, p.ActiveJob.Label, p.ActiveJob.Percent)
				}
				for _, l := range p.Layers {
					if l.MDDev != "" {
						activelyRepairingMDNames[filepath.Base(l.MDDev)] = true
					}
				}
			} else {
				degradedPools++
			}
		} else if p.HealthStatus == "syncing" || (p.ActiveJob != nil && p.ActiveJob.Busy) {
			syncingPools++
			if p.ActiveJob != nil && p.ActiveJob.Label != "" {
				syncSummary = fmt.Sprintf("%s: %s (%.1f%%)", p.Name, p.ActiveJob.Label, p.ActiveJob.Percent)
			}
		}
	}

	degradedDataArrays := 0
	var md0Array, md1Array *system.MDArrayInfo
	sysActionRunning := false
	for i := range arrays {
		arr := arrays[i]
		isSystem := arr.Name == "md0" || arr.Name == "md1"
		if isSystem && (sysSyncBusy || strings.TrimSpace(arr.SyncAction) != "") {
			sysActionRunning = true
			continue
		}
		if arr.Name == "md0" {
			cp := arr
			md0Array = &cp
			continue
		}
		if arr.Name == "md1" {
			cp := arr
			md1Array = &cp
			continue
		}
		if strings.Contains(arr.SyncStatus, "_") {
			if activelyRepairingMDNames[arr.Name] {
				continue
			}
			degradedDataArrays++
		}
	}

	if degradedPools > 0 || degradedDataArrays > 0 {
		return "degraded", fmt.Sprintf("Critical: %d storage pool(s) / %d data RAID array(s) degraded. Repair or inspect HDD/SSD.", maxInt(degradedPools, 0), degradedDataArrays)
	}
	if md0Array != nil && strings.Contains(md0Array.SyncStatus, "_") {
		return "degraded", fmt.Sprintf("System OS RAID mirror (md0) is degraded (%s) — all data storage pools are healthy.", md0Array.SyncStatus)
	}

	expandingCount := 0
	scrubOrDefrag := 0
	for _, v := range vols {
		if v.Expanding {
			expandingCount++
		}
		if v.ScrubState == "running" || v.DefragState == "running" {
			scrubOrDefrag++
		}
	}

	if sysSyncBusy || sysActionRunning {
		return "syncing", "Synchronizing 12 GiB system RAID mirror (md0/md1)."
	}
	if syncingPools > 0 {
		if syncSummary != "" {
			return "syncing", syncSummary
		}
		return "syncing", fmt.Sprintf("%d storage pool(s) actively synchronizing or reshaping.", syncingPools)
	}
	if expandingCount > 0 {
		return "syncing", fmt.Sprintf("Expanding encrypted Btrfs capacity on %d volume(s).", expandingCount)
	}
	if scrubOrDefrag > 0 {
		return "syncing", fmt.Sprintf("Running background filesystem maintenance on %d volume(s).", scrubOrDefrag)
	}
	if md1Array != nil && strings.Contains(md1Array.SyncStatus, "_") {
		return "warning", fmt.Sprintf("Encrypted system swap mirror (md1) is degraded (%s) — all data storage pools are healthy.", md1Array.SyncStatus)
	}

	unmountedCount := 0
	for _, v := range vols {
		if !v.Mounted {
			unmountedCount++
		}
	}
	if unmountedCount > 0 {
		return "warning", fmt.Sprintf("%d encrypted volume(s) not mounted.", unmountedCount)
	}
	if len(unsynced) > 0 {
		return "warning", fmt.Sprintf("%d drive(s) awaiting 12 GiB system RAID synchronization.", len(unsynced))
	}
	return "healthy", "Your PUQ-NAS is working well."
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func formatScrubCompletionNote(checkedLayers, activeLayers int) string {
	if checkedLayers > 0 && activeLayers > 0 {
		return fmt.Sprintf("2-phase scrub complete (btrfs verified, %d RAID checks triggered, %d active)", checkedLayers, activeLayers)
	}
	if checkedLayers > 0 {
		return fmt.Sprintf("2-phase scrub complete (btrfs verified, %d RAID layer checks triggered)", checkedLayers)
	}
	if activeLayers > 0 {
		return fmt.Sprintf("2-phase scrub complete (btrfs verified, %d RAID layer check/sync already active)", activeLayers)
	}
	return "2-phase scrub complete (btrfs verified)"
}

func (m *Manager) persistScrubResult(volID, poolID, timestamp, note string) {
	_ = m.updateConfig(func(cfg *PoolsConfig) error {
		changed := false
		for i := range cfg.Volumes {
			if cfg.Volumes[i].ID == volID {
				cfg.Volumes[i].LastScrubAt = timestamp
				cfg.Volumes[i].LastScrubResult = note
				cfg.Volumes[i].ScrubRecommended = false
				cfg.Volumes[i].UncleanCacheDiscardAt = ""
				changed = true
			}
		}
		if poolID != "" {
			for i := range cfg.Pools {
				if cfg.Pools[i].ID == poolID {
					cfg.Pools[i].LastScrubAt = timestamp
					cfg.Pools[i].LastScrubResult = note
					changed = true
				}
			}
		}
		if !changed {
			return errNoReconcileChanges
		}
		return nil
	})
}

// StartPoolScrub triggers 2-phase Data Scrubbing for all volumes in a pool (or its RAID layers directly).
func (m *Manager) StartPoolScrub(poolID string) (*ScrubStatus, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var pool *PoolRecord
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pool = &cfg.Pools[i]
			break
		}
	}
	if pool == nil {
		return nil, fmt.Errorf("pool %q not found", poolID)
	}
	if busy, _ := m.isPoolBusy(*pool); busy {
		return nil, errors.New("Unable to run data scrubbing because the storage pool is busy")
	}

	var firstStatus *ScrubStatus
	for _, v := range cfg.Volumes {
		if v.PoolID != poolID {
			continue
		}
		st, err := m.StartScrub(v.ID)
		if err != nil {
			return nil, err
		}
		if firstStatus == nil {
			firstStatus = st
		}
	}
	if firstStatus != nil {
		return firstStatus, nil
	}

	checked := 0
	for _, layer := range pool.Layers {
		if layer.MDDev == "" || len(layer.Partitions) < 2 || layer.MDLevel == "raid0" || layer.MDLevel == "linear" {
			continue
		}
		syncPath := filepath.Join("/sys/block", filepath.Base(layer.MDDev), "md", "sync_action")
		if os.WriteFile(syncPath, []byte("check\n"), 0o644) == nil {
			checked++
		}
	}
	note := fmt.Sprintf("Pool RAID check triggered across %d redundant layer(s)", checked)
	now := time.Now().UTC().Format(time.RFC3339)
	m.persistScrubResult("", poolID, now, note)
	return &ScrubStatus{
		VolumeID:  poolID,
		State:     "completed",
		Note:      note,
		StartedAt: now,
	}, nil
}

// VolumeUsage inspects detailed Btrfs allocation and subvolumes on a mounted volume.
func (m *Manager) VolumeUsage(volID string) (*VolumeUsageInfo, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", volID)
	}
	mounted, _, _, _ := inspectBtrfsMount(vol.MountPath)
	if !mounted {
		return nil, fmt.Errorf("volume %q is not mounted", vol.Name)
	}

	raw, err := runCmdOutput("btrfs", "filesystem", "usage", "-b", vol.MountPath)
	if err != nil {
		return nil, fmt.Errorf("btrfs filesystem usage: %w", err)
	}
	subOut, _ := runCmdOutput("btrfs", "subvolume", "list", vol.MountPath)

	info := parseBtrfsUsageText(volID, raw, subOut)
	info.Categories = collectVolumeUsageCategories(vol.MountPath)
	return &info, nil
}

func collectVolumeUsageCategories(mountPath string) []VolumeUsageCategory {
	if strings.TrimSpace(mountPath) == "" {
		return nil
	}
	entries, err := os.ReadDir(mountPath)
	if err != nil {
		return nil
	}
	labelForDir := func(name string) (string, string) {
		switch {
		case name == "@shares":
			return "shares", "Shared Folders"
		case name == "@homes":
			return "homes", "Home Folders"
		case name == "@puq-apps":
			return "apps", "Applications & App Data"
		case name == "@puq-docker" || name == "@docker":
			return "docker", "Docker Engine & Images"
		case name == "@puq-docker-user":
			return "docker_user", "Container Manager Stacks"
		case name == "@puq-vms" || name == "@vms":
			return "vms", "Virtual Machines (Default)"
		case strings.HasPrefix(name, "@puq-vms-"):
			suffix := strings.TrimPrefix(name, "@puq-vms-")
			return "vms_" + suffix, "Virtual Machines (" + suffix + ")"
		case name == "@puq-backups":
			return "puq_backups", "Backup Storage (@puq-backups)"
		case name == "@puq-system":
			return "system", "System Packages & Metadata"
		case name == "@puq-logs":
			return "logs", "System & Service Logs"
		case name == "@puq-temp" || name == "@backup-staging":
			return "temp", "Temporary Staging"
		case name == "@puq-san":
			return "san", "iSCSI / SAN Storage"
		case name == "@snapshots":
			return "snapshots", "Volume Snapshots"
		default:
			return "dir_" + name, "Volume Directory"
		}
	}
	var cats []VolumeUsageCategory
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if name == "." || name == ".." || name == "lost+found" {
			continue
		}
		p := filepath.Join(mountPath, name)
		used := roleDirUsageCached(p)
		if used == 0 {
			continue
		}
		catKey, catLabel := labelForDir(name)
		cats = append(cats, VolumeUsageCategory{
			Name:      catKey,
			Label:     catLabel,
			Bytes:     used,
			Subvolume: name,
		})
	}
	sort.Slice(cats, func(i, j int) bool {
		if cats[i].Bytes != cats[j].Bytes {
			return cats[i].Bytes > cats[j].Bytes
		}
		return cats[i].Name < cats[j].Name
	})
	return cats
}

func parseBtrfsUsageText(volID, usageRaw, subRaw string) VolumeUsageInfo {
	info := VolumeUsageInfo{
		VolumeID:           volID,
		Subvolumes:         []string{},
		TopLevelSubvolumes: []string{},
		RawOutput:          usageRaw,
	}
	for _, line := range strings.Split(usageRaw, "\n") {
		trim := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trim, "Device size:"):
			info.DeviceSizeBytes = parseTrailingBytes(trim)
		case strings.HasPrefix(trim, "Device allocated:"):
			info.AllocatedBytes = parseTrailingBytes(trim)
		case strings.HasPrefix(trim, "Device unallocated:"):
			info.UnallocatedBytes = parseTrailingBytes(trim)
		case strings.HasPrefix(trim, "Free (estimated):"):
			info.FreeEstimatedBytes = parseFirstBytes(trim)
		case strings.HasPrefix(trim, "Data,") && strings.Contains(trim, "Used:"):
			info.DataUsedBytes = parseUsedAfterKeyword(trim)
		case strings.HasPrefix(trim, "Metadata,") && strings.Contains(trim, "Used:"):
			info.MetadataUsedBytes = parseUsedAfterKeyword(trim)
		case strings.HasPrefix(trim, "System,") && strings.Contains(trim, "Used:"):
			info.SystemUsedBytes = parseUsedAfterKeyword(trim)
		}
	}
	for _, line := range strings.Split(subRaw, "\n") {
		trim := strings.TrimSpace(line)
		if idx := strings.Index(trim, " path "); idx >= 0 {
			sub := strings.TrimSpace(trim[idx+6:])
			if sub != "" {
				info.Subvolumes = append(info.Subvolumes, sub)
				if !strings.Contains(sub, "/") {
					info.TopLevelSubvolumes = append(info.TopLevelSubvolumes, sub)
				}
				if strings.Contains(sub, "/versions/") || strings.HasPrefix(sub, "@snapshots/") {
					info.SnapshotCount++
				}
			}
		}
	}
	return info
}

func parseTrailingBytes(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseUint(fields[len(fields)-1], 10, 64)
	return v
}

func parseFirstBytes(line string) uint64 {
	if idx := strings.Index(line, ":"); idx >= 0 {
		fields := strings.Fields(line[idx+1:])
		if len(fields) > 0 {
			v, _ := strconv.ParseUint(fields[0], 10, 64)
			return v
		}
	}
	return 0
}

func parseUsedAfterKeyword(line string) uint64 {
	if idx := strings.Index(line, "Used:"); idx >= 0 {
		rest := strings.TrimSpace(line[idx+5:])
		end := strings.IndexAny(rest, ", ")
		if end > 0 {
			rest = rest[:end]
		}
		v, _ := strconv.ParseUint(rest, 10, 64)
		return v
	}
	return 0
}

// StartDefrag triggers asynchronous online Btrfs filesystem defragmentation on a volume.
func (m *Manager) StartDefrag(volID string) (*ScrubStatus, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", volID)
	}
	mounted, _, _, _ := inspectBtrfsMount(vol.MountPath)
	if !mounted {
		return nil, fmt.Errorf("volume %q is not mounted", vol.Name)
	}
	if pool := m.poolByID(&cfg, vol.PoolID); pool != nil {
		if busy, reason := m.isPoolBusy(*pool); busy {
			return nil, fmt.Errorf("storage pool is busy: %s", reason)
		}
	}

	m.mu.Lock()
	if cur, ok := m.defrags[volID]; ok && cur.State == "running" {
		m.mu.Unlock()
		cp := *cur
		return &cp, nil
	}
	st := &ScrubStatus{
		VolumeID:  volID,
		State:     "running",
		Note:      "Analyze...",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	m.defrags[volID] = st
	m.mu.Unlock()
	m.recordVolumeOp(volID, "defrag", "running", st.StartedAt, "", "Running Btrfs defragmentation", "", "")
	jobs.MirrorJob(jobs.Job{
		ID:        "storage-defrag-" + volID,
		Zone:      jobs.ZoneStorage,
		Title:     "Btrfs Defragmentation (" + vol.Name + ")",
		Phase:     st.Note,
		Type:      "storage_defrag",
		Service:   "storage",
		Target:    vol.Name,
		Status:    jobs.StatusRunning,
		Progress:  15,
		CreatedAt: st.StartedAt,
		StartedAt: st.StartedAt,
	})

	m.emitChange("defrag_started", "info", "File system defragmentation started on "+vol.Name, "Analyze...")

	go func(v VolumeRecord, startedAt string) {
		if err := runCmd("", nil, "btrfs", "filesystem", "defragment", "-r", v.MountPath); err != nil {
			errMsg := "Defragmentation failed: " + err.Error()
			m.setDefragState(v.ID, "failed", errMsg)
			m.recordVolumeOp(v.ID, "defrag", "failed", startedAt, time.Now().UTC().Format(time.RFC3339), "Defragmentation failed", "", errMsg)
			m.emitChange("defrag_failed", "error", "Defragmentation failed on "+v.Name, err.Error())
			return
		}
		m.setDefragState(v.ID, "completed", "Btrfs defragmentation completed")
		m.recordVolumeOp(v.ID, "defrag", "completed", startedAt, time.Now().UTC().Format(time.RFC3339), "Btrfs defragmentation completed", "Target: "+v.MountPath, "")
		m.emitChange("defrag_completed", "info", "File system defragmentation completed on "+v.Name, "Btrfs online defragmentation finished cleanly.")
	}(*vol, st.StartedAt)

	cp := *st
	return &cp, nil
}

func (m *Manager) setDefragState(volID, state, note string) {
	m.mu.Lock()
	if cur, ok := m.defrags[volID]; ok {
		cur.State = state
		cur.Note = note
	}
	m.mu.Unlock()
	jStatus := jobs.StatusRunning
	pct := 50
	if state == "completed" {
		jStatus = jobs.StatusCompleted
		pct = 100
	} else if state == "failed" {
		jStatus = jobs.StatusFailed
	}
	jobs.MirrorJob(jobs.Job{
		ID:       "storage-defrag-" + volID,
		Zone:     jobs.ZoneStorage,
		Title:    "Btrfs Defragmentation (" + volID + ")",
		Phase:    note,
		Type:     "storage_defrag",
		Service:  "storage",
		Target:   volID,
		Status:   jStatus,
		Progress: pct,
	})
}

// StartBalance triggers asynchronous online Btrfs block group balancing on a volume.
func (m *Manager) StartBalance(volID string) (*ScrubStatus, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", volID)
	}
	mounted, _, _, _ := inspectBtrfsMount(vol.MountPath)
	if !mounted {
		return nil, fmt.Errorf("volume %q is not mounted", vol.Name)
	}
	if pool := m.poolByID(&cfg, vol.PoolID); pool != nil {
		if busy, reason := m.isPoolBusy(*pool); busy {
			return nil, fmt.Errorf("storage pool is busy: %s", reason)
		}
	}

	m.mu.Lock()
	if cur, ok := m.balances[volID]; ok && cur.State == "running" {
		m.mu.Unlock()
		cp := *cur
		return &cp, nil
	}
	st := &ScrubStatus{
		VolumeID:  volID,
		State:     "running",
		Note:      "Balancing Btrfs block groups...",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	m.balances[volID] = st
	m.mu.Unlock()
	m.recordVolumeOp(volID, "balance", "running", st.StartedAt, "", "Balancing Btrfs block groups", "-dusage=50 -musage=50", "")
	jobs.MirrorJob(jobs.Job{
		ID:        "storage-balance-" + volID,
		Zone:      jobs.ZoneStorage,
		Title:     "Btrfs Balance (" + vol.Name + ")",
		Phase:     st.Note,
		Type:      "storage_balance",
		Service:   "storage",
		Target:    vol.Name,
		Status:    jobs.StatusRunning,
		Progress:  15,
		CreatedAt: st.StartedAt,
		StartedAt: st.StartedAt,
	})

	m.emitChange("balance_started", "info", "Btrfs balance started on "+vol.Name, "Balancing Btrfs block groups...")

	go func(v VolumeRecord, startedAt string) {
		if err := runCmd("", nil, "btrfs", "balance", "start", "-dusage=50", "-musage=50", v.MountPath); err != nil {
			errMsg := "Btrfs balance failed: " + err.Error()
			m.setBalanceState(v.ID, "failed", errMsg)
			m.recordVolumeOp(v.ID, "balance", "failed", startedAt, time.Now().UTC().Format(time.RFC3339), "Btrfs balance failed", "", errMsg)
			m.emitChange("balance_failed", "error", "Btrfs balance failed on "+v.Name, err.Error())
			return
		}
		m.setBalanceState(v.ID, "completed", "Btrfs balance completed")
		m.recordVolumeOp(v.ID, "balance", "completed", startedAt, time.Now().UTC().Format(time.RFC3339), "Btrfs balance completed", "Filter: -dusage=50 -musage=50 on "+v.MountPath, "")
		m.emitChange("balance_completed", "info", "Btrfs balance completed on "+v.Name, "Btrfs balance finished cleanly.")
	}(*vol, st.StartedAt)

	cp := *st
	return &cp, nil
}

func (m *Manager) setBalanceState(volID, state, note string) {
	m.mu.Lock()
	if cur, ok := m.balances[volID]; ok {
		cur.State = state
		cur.Note = note
	}
	m.mu.Unlock()
	jStatus := jobs.StatusRunning
	pct := 50
	if state == "completed" {
		jStatus = jobs.StatusCompleted
		pct = 100
	} else if state == "failed" {
		jStatus = jobs.StatusFailed
	}
	jobs.MirrorJob(jobs.Job{
		ID:       "storage-balance-" + volID,
		Zone:     jobs.ZoneStorage,
		Title:    "Btrfs Balance (" + volID + ")",
		Phase:    note,
		Type:     "storage_balance",
		Service:  "storage",
		Target:   volID,
		Status:   jStatus,
		Progress: pct,
	})
}

// UpdateVolumeRequest carries editable volume metadata, atime policy, commit interval, threshold alert, and online resize.
type UpdateVolumeRequest struct {
	Name                    string  `json:"name"`
	Description             *string `json:"description"`
	AtimeMode               string  `json:"atime_mode"`
	CommitIntervalSec       *int    `json:"commit_interval_sec,omitempty"`
	LowCapacityThresholdPct *int    `json:"low_capacity_threshold_pct"`
	AddMiB                  uint64  `json:"add_mib"`
	UseMax                  bool    `json:"use_max"`
}

func normalizeAtimeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "relatime":
		return "relatime"
	case "strictatime":
		return "strictatime"
	default:
		return "noatime"
	}
}

func normalizeCommitIntervalSec(v int) (int, error) {
	switch v {
	case 0, 30:
		return 30, nil
	case 60, 120:
		return v, nil
	default:
		return 0, fmt.Errorf("commit_interval_sec must be 30, 60, or 120")
	}
}

func (m *Manager) effectiveCommitSec(configured int) int {
	norm, err := normalizeCommitIntervalSec(configured)
	if err != nil {
		norm = 30
	}
	m.mu.Lock()
	onBattery := m.upsOnBattery
	m.mu.Unlock()
	if onBattery && norm > 30 {
		return 30
	}
	return norm
}

func btrfsMountOptions(atimeMode string, commitSec int, allowDiscards bool) string {
	atimeOpt := normalizeAtimeMode(atimeMode)
	commit, err := normalizeCommitIntervalSec(commitSec)
	if err != nil {
		commit = 30
	}
	opts := fmt.Sprintf("%s,compress=zstd:3,space_cache=v2,commit=%d", atimeOpt, commit)
	if allowDiscards {
		opts += ",discard=async"
	}
	return opts
}

func btrfsRemountOptions(atimeMode string, commitSec int, allowDiscards bool) string {
	atimeOpt := normalizeAtimeMode(atimeMode)
	commit, err := normalizeCommitIntervalSec(commitSec)
	if err != nil {
		commit = 30
	}
	atimeClause := atimeOpt
	if atimeOpt == "relatime" || atimeOpt == "strictatime" {
		atimeClause = "atime," + atimeOpt
	}
	discardClause := "nodiscard"
	if allowDiscards {
		discardClause = "discard=async"
	}
	return fmt.Sprintf("remount,%s,compress=zstd:3,space_cache=v2,commit=%d,%s", atimeClause, commit, discardClause)
}

func applyPoolStripeCache(p PoolRecord) {
	val := "4096\n"
	if strings.ToLower(strings.TrimSpace(p.StripeCacheSize)) == "smaller" {
		val = "1024\n"
	}
	for _, layer := range p.Layers {
		if layer.MDDev == "" || (layer.MDLevel != "raid5" && layer.MDLevel != "raid6") {
			continue
		}
		sysPath := filepath.Join("/sys/block", filepath.Base(layer.MDDev), "md", "stripe_cache_size")
		if _, err := os.Stat(sysPath); err == nil {
			_ = os.WriteFile(sysPath, []byte(val), 0o644)
		}
	}
}

// UpdatePoolSettings updates pool name, description, RAID5/6 stripe_cache_size, and LUKS2 allow_discards.
func (m *Manager) UpdatePoolSettings(poolID, name string, description, stripeCacheSize *string, allowDiscards *bool) (*PoolRecord, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var updated PoolRecord
	var discardsChanged bool
	if err := m.updateConfig(func(cfg *PoolsConfig) error {
		idx := -1
		for i := range cfg.Pools {
			if cfg.Pools[i].ID == poolID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("pool %q not found", poolID)
		}
		oldName := cfg.Pools[idx].Name
		if clean := strings.TrimSpace(name); clean != "" {
			cfg.Pools[idx].Name = clean
			if oldName != "" && oldName != clean && len(cfg.DeactivatedDisks) > 0 {
				for key, reason := range cfg.DeactivatedDisks {
					if pName, kind, ok := deactivatedReasonPoolName(reason); ok && pName == oldName {
						switch kind {
						case "disconnected":
							cfg.DeactivatedDisks[key] = "Disconnected from " + clean
						case "replaced":
							cfg.DeactivatedDisks[key] = "Replaced in " + clean
						case "failed":
							cfg.DeactivatedDisks[key] = strings.Replace(reason, "Failed in "+oldName, "Failed in "+clean, 1)
						}
					}
				}
			}
		}
		if description != nil {
			cfg.Pools[idx].Description = strings.TrimSpace(*description)
		}
		if stripeCacheSize != nil {
			sc := strings.ToLower(strings.TrimSpace(*stripeCacheSize))
			if sc != "smaller" {
				sc = "default"
			}
			cfg.Pools[idx].StripeCacheSize = sc
		}
		if allowDiscards != nil && *allowDiscards != cfg.Pools[idx].AllowDiscards {
			cfg.Pools[idx].AllowDiscards = *allowDiscards
			discardsChanged = true
		}
		updated = cfg.Pools[idx]
		return nil
	}); err != nil {
		return nil, err
	}
	cfg, _ = m.loadConfig()
	applyPoolStripeCache(updated)
	if discardsChanged {
		if key, ok := m.rt.MasterKey(); ok {
			noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
			for _, v := range cfg.Volumes {
				if v.PoolID != poolID {
					continue
				}
				mapperPath := filepath.Join("/dev/mapper", v.MapperName)
				if _, err := os.Stat(mapperPath); err == nil {
					if err := refreshLUKS2Volume(key, noUdevEnv, v.MapperName, updated.AllowDiscards); err != nil {
						return nil, fmt.Errorf("refresh LUKS2 discards on %s: %w", v.Name, err)
					}
				}
				if mounted, _, _, _ := inspectBtrfsMount(v.MountPath); mounted {
					remountOpt := btrfsRemountOptions(v.AtimeMode, m.effectiveCommitSec(v.CommitIntervalSec), updated.AllowDiscards)
					if err := runCmd("", nil, "mount", "-o", remountOpt, v.MountPath); err != nil {
						return nil, fmt.Errorf("remount discards on %s: %w", v.Name, err)
					}
				}
			}
		}
	}
	return &updated, nil
}

// UpdateVolume updates volume properties, remounts atime/commit policy if needed, and optionally expands capacity online.
func (m *Manager) UpdateVolume(volID string, req UpdateVolumeRequest) error {
	var updated VolumeRecord
	var oldAtime, newAtime string
	var oldCommit, newCommit int
	var allowDiscards bool

	if err := m.updateConfig(func(cfg *PoolsConfig) error {
		idx := -1
		for i := range cfg.Volumes {
			if cfg.Volumes[i].ID == volID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("volume %q not found", volID)
		}
		v := &cfg.Volumes[idx]
		if clean := strings.TrimSpace(req.Name); clean != "" {
			v.Name = clean
		}
		if req.Description != nil {
			v.Description = strings.TrimSpace(*req.Description)
		}
		if req.LowCapacityThresholdPct != nil {
			pct := *req.LowCapacityThresholdPct
			if pct < 0 {
				pct = 0
			} else if pct > 50 {
				pct = 50
			}
			v.LowCapacityThresholdPct = pct
		}
		oldAtime = normalizeAtimeMode(v.AtimeMode)
		newAtime = oldAtime
		if strings.TrimSpace(req.AtimeMode) != "" {
			newAtime = normalizeAtimeMode(req.AtimeMode)
			v.AtimeMode = newAtime
		}
		oldCommit, _ = normalizeCommitIntervalSec(v.CommitIntervalSec)
		newCommit = oldCommit
		if req.CommitIntervalSec != nil {
			parsedCommit, err := normalizeCommitIntervalSec(*req.CommitIntervalSec)
			if err != nil {
				return err
			}
			newCommit = parsedCommit
			v.CommitIntervalSec = newCommit
		}
		for _, p := range cfg.Pools {
			if p.ID == v.PoolID {
				allowDiscards = p.AllowDiscards
				break
			}
		}
		updated = *v
		return nil
	}); err != nil {
		return err
	}
	if newAtime != oldAtime || newCommit != oldCommit {
		if mounted, _, _, _ := inspectBtrfsMount(updated.MountPath); mounted {
			remountOpt := btrfsRemountOptions(newAtime, m.effectiveCommitSec(newCommit), allowDiscards)
			if err := runCmd("", nil, "mount", "-o", remountOpt, updated.MountPath); err != nil {
				return fmt.Errorf("remount %s (%s): %w", updated.Name, remountOpt, err)
			}
		}
	}
	if req.UseMax || req.AddMiB > 0 {
		return m.ExpandVolume(volID, req.AddMiB, req.UseMax)
	}
	return nil
}

// ApplyUPSCommitPolicy temporarily forces commit=30 on all mounted Btrfs volumes while on UPS battery,
// and restores configured commit_interval_sec when AC power returns.
func (m *Manager) ApplyUPSCommitPolicy(onBattery bool) error {
	m.mu.Lock()
	m.upsOnBattery = onBattery
	m.mu.Unlock()

	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	poolAllowDiscards := make(map[string]bool, len(cfg.Pools))
	for _, p := range cfg.Pools {
		poolAllowDiscards[p.ID] = p.AllowDiscards
	}
	for _, v := range cfg.Volumes {
		normCommit, _ := normalizeCommitIntervalSec(v.CommitIntervalSec)
		if normCommit <= 30 {
			continue
		}
		if mounted, _, _, _ := inspectBtrfsMount(v.MountPath); !mounted {
			continue
		}
		targetCommit := normCommit
		if onBattery {
			targetCommit = 30
		}
		remountOpt := btrfsRemountOptions(v.AtimeMode, targetCommit, poolAllowDiscards[v.PoolID])
		if err := runCmd("", nil, "mount", "-o", remountOpt, v.MountPath); err != nil {
			return fmt.Errorf("apply UPS commit=%d on %s: %w", targetCommit, v.Name, err)
		}
	}
	return nil
}

func (m *Manager) isPoolCrashed(poolID string, cfg PoolsConfig) bool {
	if poolID == "" {
		return false
	}
	sysInfo := system.CollectSystemInfoCached(2 * time.Second)
	_, hasSysBlock := os.Stat("/sys/block")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		if hasSysBlock == nil {
			if _, err := os.Stat(filepath.Join("/sys/block", filepath.Base(d.DevPath))); err != nil {
				continue
			}
		}
		byDev[d.DevPath] = d
	}
	arrays := system.ReadLiveMDArrays()
	if len(arrays) == 0 {
		arrays = sysInfo.Arrays
	}
	for _, p := range cfg.Pools {
		if p.ID == poolID {
			st, _, _, _, _, _, _, _, _ := evaluatePoolHealthViewFull(p, arrays, byDev, nil, cfg.DeactivatedDisks)
			return st == "crashed"
		}
	}
	return false
}

func detachVolumeLoopAndExportMounts(vol VolumeRecord) {
	if vol.MountPath == "" {
		return
	}
	cleanVolMount := filepath.Clean(vol.MountPath)
	if loops, err := filepath.Glob("/sys/block/loop*/loop/backing_file"); err == nil {
		for _, bf := range loops {
			raw, rerr := os.ReadFile(bf)
			if rerr != nil {
				continue
			}
			backing := filepath.Clean(strings.TrimSpace(string(raw)))
			if !strings.HasPrefix(backing, cleanVolMount+"/") {
				continue
			}
			loopName := filepath.Base(filepath.Dir(filepath.Dir(bf)))
			loopDev := "/dev/" + loopName
			if mountsRaw, merr := os.ReadFile("/proc/mounts"); merr == nil {
				for _, line := range strings.Split(string(mountsRaw), "\n") {
					fields := strings.Fields(line)
					if len(fields) >= 2 && filepath.Clean(fields[0]) == loopDev {
						_ = runCmdTimeout(5*time.Second, "", nil, "umount", "-l", fields[1])
					}
				}
			}
			_ = runCmdTimeout(5*time.Second, "", nil, "losetup", "-d", loopDev)
		}
	}
	if mountsRaw, merr := os.ReadFile("/proc/mounts"); merr == nil {
		mapperDev := filepath.Join("/dev/mapper", vol.MapperName)
		for _, line := range strings.Split(string(mountsRaw), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			mp := filepath.Clean(fields[1])
			if strings.HasPrefix(mp, "/export/") && (filepath.Clean(fields[0]) == mapperDev || strings.Contains(line, vol.ID)) {
				_ = runCmdTimeout(5*time.Second, "", nil, "umount", "-l", mp)
			}
		}
	}
}

func forceCloseVolumeMapper(vol VolumeRecord, noUdevEnv []string) error {
	mapperPath := filepath.Join("/dev/mapper", vol.MapperName)
	if _, err := os.Stat(mapperPath); err != nil {
		return nil
	}
	if err := runCmdTimeout(10*time.Second, "", noUdevEnv, "cryptsetup", "close", vol.MapperName); err == nil {
		return nil
	}
	if err := runCmdTimeout(10*time.Second, "", noUdevEnv, "dmsetup", "remove", "--force", "--retry", vol.MapperName); err == nil {
		return nil
	}
	return fmt.Errorf("close LUKS2 volume %s", vol.MapperName)
}

// RemoveVolume unmounts Btrfs, closes LUKS2, removes the LVM LV, and deletes the volume record.
func (m *Manager) RemoveVolume(volID string) error {
	return m.RemoveVolumeWithOptions(volID, false)
}

// RemoveVolumeWithOptions unmounts Btrfs, closes LUKS2, removes the LVM LV, and deletes the volume record.
func (m *Manager) RemoveVolumeWithOptions(volID string, force bool) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	idx := -1
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("volume %q not found", volID)
	}
	vol := cfg.Volumes[idx]
	if m.isPoolCrashed(vol.PoolID, cfg) {
		force = true
	}
	if !force {
		if assigned := m.AssignedRolesForVolume(volID); len(assigned) > 0 {
			return formatAssignedRolesRemovalError("volume", vol.Name, assigned)
		}
	}
	releaseLVM, err := m.beginLVMOp("", "Removing Volume")
	if err != nil {
		return err
	}
	defer releaseLVM()
	m.setDeletingVolume(volID, true)
	defer m.setDeletingVolume(volID, false)

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	qCtx, qCancel := context.WithTimeout(context.Background(), 20*time.Second)
	_ = m.notifyVMEngine(qCtx, volID)
	_ = m.notifyAppsEngine(qCtx, "quiesce", volID, true)
	qCancel()
	detachVolumeLoopAndExportMounts(vol)

	if mounted, _, _, _ := inspectBtrfsMount(vol.MountPath); mounted {
		if err := unmountSubtreeMounts(vol.MountPath, false, force); err != nil && !force {
			return fmt.Errorf("volume %s (%s) has busy nested mount: %w", vol.Name, vol.MountPath, err)
		}
		if err := unmountSubtreeMounts(vol.MountPath, true, force); err != nil && !force {
			return fmt.Errorf("unmount volume %s: %w", vol.MountPath, err)
		}
	}

	for _, cache := range cfg.Caches {
		if cache.VolumeID == volID {
			if err := m.removeSSDCacheWithRecord(cache.ID, cache, cfg, nil); err != nil {
				_ = m.forceRemoveSSDCacheWithRecord(cache.ID, cache, cfg, nil)
			}
			cfg, err = m.loadConfig()
			if err != nil {
				return err
			}
			idx = -1
			for i := range cfg.Volumes {
				if cfg.Volumes[i].ID == volID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return fmt.Errorf("volume %q disappeared after cache removal", volID)
			}
			vol = cfg.Volumes[idx]
			break
		}
	}
	_ = os.Remove(vol.MountPath)

	if err := forceCloseVolumeMapper(vol, noUdevEnv); err != nil && !force {
		return err
	}
	vgName := filepath.Base(filepath.Dir(vol.LVPath))
	lvName := vol.LVName
	if lvName == "" {
		lvName = filepath.Base(vol.LVPath)
	}
	if err := runCmdTimeout(15*time.Second, "", noUdevEnv, "lvm", "lvremove", "-f", "-y", vgName+"/"+lvName); err != nil {
		if _, pathErr := os.Stat(vol.LVPath); pathErr == nil {
			if err2 := runCmdTimeout(15*time.Second, "", noUdevEnv, "lvm", "lvremove", "-f", "-y", vol.LVPath); err2 != nil && !force {
				return fmt.Errorf("remove LV %s: %w", vol.LVPath, err2)
			}
		}
	}

	var remainVols []VolumeRecord
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		kept := make([]VolumeRecord, 0, len(latest.Volumes))
		for _, v := range latest.Volumes {
			if v.ID != volID {
				kept = append(kept, v)
			}
		}
		latest.Volumes = kept
		remainVols = append([]VolumeRecord(nil), kept...)
		return nil
	}); err != nil {
		return err
	}
	m.DetachRolesForVolumes([]string{volID})
	m.purgeSharedFoldersNotInVolumes(remainVols)
	if force {
		_ = m.ReconcileFileServices()
	}
	return nil
}

// RemovePool destroys a Storage Pool (optionally cascading removal of its encrypted volumes),
// tearing down its LVM VG, MD layers, and data partitions >= 3.
func (m *Manager) RemovePool(poolID string, cascadeVolumes bool) error {
	return m.RemovePoolWithOptions(poolID, cascadeVolumes, false)
}

// RemovePoolWithOptions destroys a Storage Pool, supporting force removal when
// the underlying pool is crashed or unrecoverable.
func (m *Manager) RemovePoolWithOptions(poolID string, cascadeVolumes, force bool) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	idx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("pool %q not found", poolID)
	}
	if !force && m.isPoolCrashed(poolID, cfg) {
		force = true
		cascadeVolumes = true
	}

	var childVols []VolumeRecord
	var keepVols []VolumeRecord
	for _, v := range cfg.Volumes {
		if v.PoolID == poolID {
			childVols = append(childVols, v)
		} else {
			keepVols = append(keepVols, v)
		}
	}
	if len(childVols) > 0 && !cascadeVolumes && !force {
		return errors.New("pool still contains volumes; remove all volumes before removing the pool")
	}
	childIDs := make([]string, 0, len(childVols))
	for _, v := range childVols {
		childIDs = append(childIDs, v.ID)
	}
	if len(childVols) > 0 && !force {
		if assigned := m.AssignedRolesForVolumes(childIDs); len(assigned) > 0 {
			return formatAssignedRolesRemovalError("storage pool", cfg.Pools[idx].Name, assigned)
		}
	}
	releaseLVM, err := m.beginLVMOp(cfg.Pools[idx].VGName, "Removing Storage Pool")
	if err != nil {
		return err
	}
	defer releaseLVM()
	for _, cv := range childVols {
		m.setDeletingVolume(cv.ID, true)
		defer m.setDeletingVolume(cv.ID, false)
	}
	for _, vol := range childVols {
		qCtx, qCancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = m.notifyVMEngine(qCtx, vol.ID)
		_ = m.notifyAppsEngine(qCtx, "quiesce", vol.ID, true)
		qCancel()
		detachVolumeLoopAndExportMounts(vol)
		if mounted, _, _, _ := inspectBtrfsMount(vol.MountPath); mounted || IsMountReadOnly(vol.MountPath) {
			if err := unmountSubtreeMounts(vol.MountPath, false, force); err != nil && !force {
				return fmt.Errorf("volume %s (%s) has busy nested mount: %w", vol.Name, vol.MountPath, err)
			}
			if err := unmountSubtreeMounts(vol.MountPath, true, force); err != nil && !force {
				return fmt.Errorf("unmount volume %s: %w", vol.Name, err)
			}
		}
	}
	var poolCaches []SSDCacheRecord
	sysForCaches := system.CollectSystemInfo()
	for _, cache := range cfg.Caches {
		matchesPool := cache.PoolID == poolID
		if !matchesPool {
			for _, v := range childVols {
				if cache.VolumeID == v.ID {
					matchesPool = true
					break
				}
			}
		}
		if !matchesPool {
			continue
		}
		if parts := cachePartitionsForRecord(cache, sysForCaches.Disks, len(cfg.Caches)); len(parts) > 0 {
			cache.Partitions = parts
		}
		poolCaches = append(poolCaches, cache)
	}
	if !force {
		for _, cache := range poolCaches {
			if err := m.removeSSDCacheWithRecord(cache.ID, cache, cfg, nil); err != nil {
				// Removing the pool is destructive; discard a broken cache first.
				_ = m.forceRemoveSSDCacheWithRecord(cache.ID, cache, cfg, nil)
			}
			cfg, err = m.loadConfig()
			if err != nil {
				return err
			}
		}
	}

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	for _, vol := range childVols {
		_ = os.Remove(vol.MountPath)

		if err := forceCloseVolumeMapper(vol, noUdevEnv); err != nil && !force {
			return err
		}
		if !force {
			if _, err := os.Stat(vol.LVPath); err == nil {
				if err := runCmdTimeout(15*time.Second, "", noUdevEnv, "lvm", "lvremove", "-f", "-y", vol.LVPath); err != nil {
					return fmt.Errorf("remove LV %s: %w", vol.LVPath, err)
				}
			}
		}
	}
	cfg.Volumes = keepVols

	pool := cfg.Pools[idx]
	if force && pool.VGName != "" {
		if dms, gerr := filepath.Glob(filepath.Join("/dev/mapper", strings.ReplaceAll(pool.VGName, "-", "--")+"-*")); gerr == nil {
			for _, dm := range dms {
				_ = runCmdTimeout(5*time.Second, "", noUdevEnv, "dmsetup", "remove", "--force", dm)
			}
		}
	}
	_, _ = runCmdOutputTimeout(10*time.Second, "lvm", "vgreduce", "--removemissing", "--force", pool.VGName)
	_ = runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "vgchange", "-an", pool.VGName)
	_ = runCmdTimeout(15*time.Second, "", noUdevEnv, "lvm", "vgremove", "-ff", "-y", pool.VGName)

	for _, cache := range poolCaches {
		for _, part := range cache.Partitions {
			if _, statErr := os.Stat(part); statErr != nil {
				continue
			}
			_ = runCmdTimeout(5*time.Second, "", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
			_ = runCmdTimeout(5*time.Second, "", nil, "wipefs", "-a", part)
			disk, pNum := partitionDiskAndNumber(part)
			if disk != "" && pNum >= 3 {
				_ = runCmdTimeout(5*time.Second, "", nil, "sgdisk", "-d", strconv.Itoa(pNum), disk)
				_ = runCmdTimeout(5*time.Second, "", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", pNum, pNum), disk)
			}
		}
	}
	keptCaches := make([]SSDCacheRecord, 0, len(cfg.Caches))
	for _, c := range cfg.Caches {
		if c.PoolID == poolID {
			continue
		}
		keptCaches = append(keptCaches, c)
	}
	cfg.Caches = keptCaches

	touchedDisks := make(map[string]bool)
	for _, layer := range pool.Layers {
		if layer.MDDev != "" {
			_ = runCmdTimeout(5*time.Second, "", noUdevEnv, "lvm", "pvremove", "-ff", "-y", layer.MDDev)
			_ = runCmdTimeout(10*time.Second, "", nil, "mdadm", "--stop", layer.MDDev)
		}
		for _, part := range layer.Partitions {
			if _, statErr := os.Stat(part); statErr != nil {
				continue
			}
			if layer.MDLevel == "basic" {
				_ = runCmdTimeout(5*time.Second, "", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
			}
			_ = runCmdTimeout(5*time.Second, "", nil, "mdadm", "--zero-superblock", part)
			disk, pNum := partitionDiskAndNumber(part)
			if disk != "" && pNum >= 3 {
				_ = runCmdTimeout(5*time.Second, "", nil, "sgdisk", "-d", strconv.Itoa(pNum), disk)
				_ = runCmdTimeout(5*time.Second, "", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", pNum, pNum), disk)
				touchedDisks[disk] = true
			}
		}
	}
	for disk := range touchedDisks {
		_ = runCmdTimeout(5*time.Second, "", nil, "partx", "-d", "--nr", "3:128", disk)
	}

	var remainVols []VolumeRecord
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		pIdx := -1
		for i := range latest.Pools {
			if latest.Pools[i].ID == poolID {
				pIdx = i
				break
			}
		}
		if pIdx >= 0 {
			latest.Pools = append(latest.Pools[:pIdx], latest.Pools[pIdx+1:]...)
		}
		keptVols := make([]VolumeRecord, 0, len(latest.Volumes))
		for _, v := range latest.Volumes {
			if v.PoolID != poolID {
				keptVols = append(keptVols, v)
			}
		}
		latest.Volumes = keptVols
		remainVols = append([]VolumeRecord(nil), keptVols...)

		keptCaches := make([]SSDCacheRecord, 0, len(latest.Caches))
		for _, c := range latest.Caches {
			if c.PoolID != poolID {
				keptCaches = append(keptCaches, c)
			}
		}
		latest.Caches = keptCaches

		filteredSpares := make([]HotSpareRecord, 0, len(latest.HotSpares))
		for _, hs := range latest.HotSpares {
			if len(hs.PoolIDs) == 0 && hs.PoolID == "" {
				filteredSpares = append(filteredSpares, hs)
				continue
			}
			kept := make([]string, 0, len(hs.PoolIDs))
			for _, pid := range hs.PoolIDs {
				if pid != poolID {
					kept = append(kept, pid)
				}
			}
			hs.PoolIDs = kept
			hs.PoolID = ""
			if len(kept) == 0 && len(hs.CacheIDs) == 0 {
				continue
			}
			filteredSpares = append(filteredSpares, hs)
		}
		latest.HotSpares = filteredSpares
		if len(latest.DeactivatedDisks) > 0 {
			sysDisks := system.CollectSystemInfoCached(2 * time.Second).Disks
			for key, reason := range latest.DeactivatedDisks {
				if pName, _, ok := deactivatedReasonPoolName(reason); ok && pName == pool.Name {
					if !isDeactivatedKeyPresent(key, sysDisks) {
						delete(latest.DeactivatedDisks, key)
					}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	m.DetachRolesForVolumes(childIDs)
	m.purgeSharedFoldersNotInVolumes(remainVols)
	if force {
		_ = m.ReconcileFileServices()
	}
	return nil
}

func partitionDiskAndNumber(partPath string) (string, int) {
	base := filepath.Base(partPath)
	digits := 0
	for i := len(base) - 1; i >= 0; i-- {
		if base[i] >= '0' && base[i] <= '9' {
			digits++
		} else {
			break
		}
	}
	if digits == 0 {
		return "", 0
	}
	num, err := strconv.Atoi(base[len(base)-digits:])
	if err != nil {
		return "", 0
	}
	prefix := base[:len(base)-digits]
	if strings.HasSuffix(prefix, "p") && len(prefix) > 1 {
		last := prefix[len(prefix)-2]
		if last >= '0' && last <= '9' {
			prefix = prefix[:len(prefix)-1]
		}
	}
	return filepath.Join(filepath.Dir(partPath), prefix), num
}

// GetSettings returns persisted global Storage Manager settings.
func (m *Manager) GetSettings() (StorageSettings, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return StorageSettings{}, err
	}
	return normalizeStorageSettings(cfg.Settings, cfg.Pools), nil
}

// UpdateSettings saves Data Scrubbing schedule and MD resync limits to pools.json and procfs.
func (m *Manager) UpdateSettings(in StorageSettings) (StorageSettings, error) {
	if in.ScrubSchedule.Enabled {
		if in.ScrubSchedule.Frequency == "" {
			in.ScrubSchedule.Frequency = "monthly"
		}
		if in.ScrubSchedule.NextRun == "" {
			in.ScrubSchedule.NextRun = computeNextScrubRun(in.ScrubSchedule.Frequency)
		}
	} else {
		in.ScrubSchedule.NextRun = ""
	}
	var norm StorageSettings
	if err := m.updateConfig(func(cfg *PoolsConfig) error {
		norm = normalizeStorageSettings(in, cfg.Pools)
		cfg.Settings = norm
		return nil
	}); err != nil {
		return StorageSettings{}, err
	}
	applyRAIDSpeedLimits(norm.SpeedLimitMinKB, norm.SpeedLimitMaxKB)
	return norm, nil
}

func applyRAIDSpeedLimits(minKB, maxKB uint64) {
	if minKB > 0 {
		_ = os.WriteFile("/proc/sys/dev/raid/speed_limit_min", []byte(strconv.FormatUint(minKB, 10)+"\n"), 0o644)
	}
	if maxKB > 0 {
		_ = os.WriteFile("/proc/sys/dev/raid/speed_limit_max", []byte(strconv.FormatUint(maxKB, 10)+"\n"), 0o644)
	}
}

func boolSetting(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// requiredSpareBytes returns the minimum available data capacity required for a
// replacement drive of this pool (the smallest member's usable data area).
func requiredSpareBytes(p PoolRecord, byDev map[string]system.DiskInfo) uint64 {
	var minBytes uint64
	for _, dev := range p.Disks {
		d, ok := byDev[dev]
		if !ok {
			continue
		}
		avail := AvailableDataBytes(d.SizeBytes)
		if avail == 0 {
			continue
		}
		if minBytes == 0 || avail < minBytes {
			minBytes = avail
		}
	}
	return minBytes
}

func normalizeHotSpareTargets(cfg PoolsConfig, diskDev string, targetInfo system.DiskInfo, poolIDs, cacheIDs []string, byDev map[string]system.DiskInfo) ([]string, []string, error) {
	poolSet := make(map[string]bool)
	cacheSet := make(map[string]bool)
	normPools := make([]string, 0, len(poolIDs))
	for _, id := range poolIDs {
		id = strings.TrimSpace(id)
		if id == "" || poolSet[id] {
			continue
		}
		var targetPool *PoolRecord
		for i := range cfg.Pools {
			if cfg.Pools[i].ID == id {
				targetPool = &cfg.Pools[i]
				break
			}
		}
		if targetPool == nil {
			return nil, nil, fmt.Errorf("pool %q not found", id)
		}
		expectedClass := ""
		for _, pd := range targetPool.Disks {
			if d, ok := byDev[pd]; ok && d.MediaType != "" {
				expectedClass = mediaClass(d.MediaType)
				break
			}
		}
		if expectedClass != "" && mediaClass(targetInfo.MediaType) != expectedClass {
			return nil, nil, fmt.Errorf("drive class mismatch: pool %s uses %s class, selected %s (%s)",
				targetPool.Name, expectedClass, mediaClass(targetInfo.MediaType), diskDev)
		}
		req := requiredSpareBytes(*targetPool, byDev)
		if req > 0 && AvailableDataBytes(targetInfo.SizeBytes) < req {
			return nil, nil, fmt.Errorf("Hot Spare %s (%s available) is smaller than required %s for pool %s",
				diskDev, formatBytesCompact(AvailableDataBytes(targetInfo.SizeBytes)), formatBytesCompact(req), targetPool.Name)
		}
		poolSet[id] = true
		normPools = append(normPools, id)
	}
	normCaches := make([]string, 0, len(cacheIDs))
	for _, id := range cacheIDs {
		id = strings.TrimSpace(id)
		if id == "" || cacheSet[id] {
			continue
		}
		var targetCache *SSDCacheRecord
		for i := range cfg.Caches {
			if cfg.Caches[i].ID == id {
				targetCache = &cfg.Caches[i]
				break
			}
		}
		if targetCache == nil {
			return nil, nil, fmt.Errorf("SSD cache %q not found", id)
		}
		if !cacheSupportsHotSpare(*targetCache) {
			return nil, nil, fmt.Errorf("SSD cache %q (%s) has no drive fault tolerance and cannot use a Hot Spare", id, targetCache.RAIDType)
		}
		if mediaClass(targetInfo.MediaType) != "FLASH" {
			return nil, nil, fmt.Errorf("SSD cache %q requires an SSD/NVMe Hot Spare, got %s", id, targetInfo.DevPath)
		}
		reqBytes := requiredCacheSpareBytes(*targetCache)
		if AvailableDataBytes(targetInfo.SizeBytes) < reqBytes {
			return nil, nil, fmt.Errorf("Hot Spare %s (%s available) is smaller than required slice %s for SSD cache %q",
				diskDev, formatBytesCompact(AvailableDataBytes(targetInfo.SizeBytes)), formatBytesCompact(reqBytes), id)
		}
		cacheSet[id] = true
		normCaches = append(normCaches, id)
	}
	if len(normPools) == 0 && len(normCaches) == 0 && !boolSetting(cfg.Settings.HotSpareAllowGlobal, true) {
		return nil, nil, errors.New("global Hot Spare is disabled in Settings; select at least one pool or SSD cache group")
	}
	return normPools, normCaches, nil
}

// AssignHotSpare registers a free initialized drive as a Hot Spare for one or
// more pools and/or SSD cache groups. Empty target lists mean a global spare.
func (m *Manager) AssignHotSpare(diskDev string, poolIDs, cacheIDs []string) (*HotSpareRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	diskDev = filepath.Clean(strings.TrimSpace(diskDev))
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	if cacheUsesDisk(cfg, diskDev) {
		return nil, fmt.Errorf("drive %s is already used by an SSD cache", diskDev)
	}
	sysInfo := system.CollectSystemInfo()
	livePVs := m.probeLiveLVMPVs()
	_, _ = reconcilePoolsWithLiveStorage(&cfg, sysInfo.Disks, sysInfo.Arrays, livePVs, "/sys")
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	targetInfo, err := m.requireInitializedActiveDisk(diskDev, cfg, md0Members, byDev)
	if err != nil {
		return nil, err
	}
	canonTargetID := canonicalHotSpareDiskID(targetInfo.DiskUUID)
	for _, hs := range cfg.HotSpares {
		if hs.DiskDev == diskDev || (hs.DiskID != "" && canonTargetID != "" && canonicalHotSpareDiskID(hs.DiskID) == canonTargetID) {
			return nil, fmt.Errorf("drive %s is already assigned as a Hot Spare", diskDev)
		}
	}
	if AvailableDataBytes(targetInfo.SizeBytes) < MinSliceBytes {
		return nil, fmt.Errorf("disk %s has insufficient free space after 12 GiB system area", diskDev)
	}
	normPools, normCaches, err := normalizeHotSpareTargets(cfg, diskDev, targetInfo, poolIDs, cacheIDs, byDev)
	if err != nil {
		return nil, err
	}
	cleanupOrphanCacheAndBenchPartitions(cfg, diskDev)
	rec := HotSpareRecord{
		DiskDev:   diskDev,
		DiskID:    canonTargetID,
		PoolIDs:   normPools,
		CacheIDs:  normCaches,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		for _, hs := range latest.HotSpares {
			if hs.DiskDev == diskDev || (hs.DiskID != "" && canonTargetID != "" && canonicalHotSpareDiskID(hs.DiskID) == canonTargetID) {
				return fmt.Errorf("drive %s is already assigned as a Hot Spare", diskDev)
			}
		}
		latest.HotSpares = append(latest.HotSpares, rec)
		return nil
	}); err != nil {
		return nil, err
	}
	return &rec, nil
}

// UpdateHotSpare changes the protected targets of an existing Hot Spare without
// releasing the drive or losing its created_at timestamp.
func (m *Manager) UpdateHotSpare(diskDev string, poolIDs, cacheIDs []string) (*HotSpareRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	diskDev = filepath.Clean(strings.TrimSpace(diskDev))
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	sysInfo := system.CollectSystemInfo()
	livePVs := m.probeLiveLVMPVs()
	_, _ = reconcilePoolsWithLiveStorage(&cfg, sysInfo.Disks, sysInfo.Arrays, livePVs, "/sys")
	resolveHotSpareRecords(&cfg, sysInfo.Disks)
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	idx := -1
	targetDiskID := ""
	if d, ok := byDev[diskDev]; ok {
		targetDiskID = canonicalHotSpareDiskID(d.DiskUUID)
	}
	for i := range cfg.HotSpares {
		if cfg.HotSpares[i].DiskDev == diskDev || (targetDiskID != "" && cfg.HotSpares[i].DiskID != "" && canonicalHotSpareDiskID(cfg.HotSpares[i].DiskID) == targetDiskID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("drive %s is not assigned as a Hot Spare", diskDev)
	}
	checkCfg := cfg
	checkCfg.HotSpares = make([]HotSpareRecord, 0, len(cfg.HotSpares))
	for i, hs := range cfg.HotSpares {
		if i != idx {
			checkCfg.HotSpares = append(checkCfg.HotSpares, hs)
		}
	}
	targetInfo, err := m.requireInitializedActiveDisk(diskDev, checkCfg, md0Members, byDev)
	if err != nil {
		return nil, err
	}
	normPools, normCaches, err := normalizeHotSpareTargets(cfg, diskDev, targetInfo, poolIDs, cacheIDs, byDev)
	if err != nil {
		return nil, err
	}
	canonID := canonicalHotSpareDiskID(targetInfo.DiskUUID)
	var updated HotSpareRecord
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		resolveHotSpareRecords(latest, sysInfo.Disks)
		lIdx := -1
		for i := range latest.HotSpares {
			if latest.HotSpares[i].DiskDev == diskDev || (canonID != "" && latest.HotSpares[i].DiskID != "" && canonicalHotSpareDiskID(latest.HotSpares[i].DiskID) == canonID) {
				lIdx = i
				break
			}
		}
		if lIdx < 0 {
			return fmt.Errorf("drive %s is not assigned as a Hot Spare", diskDev)
		}
		rec := &latest.HotSpares[lIdx]
		rec.DiskDev = diskDev
		rec.DiskID = canonID
		rec.PoolID = ""
		rec.PoolIDs = normPools
		rec.CacheIDs = normCaches
		updated = *rec
		return nil
	}); err != nil {
		return nil, err
	}
	return &updated, nil
}

func buildHotSpareViews(cfg PoolsConfig, disks []system.DiskInfo) []HotSpareView {
	byID, byDev := diskLookupMaps(disks)
	cacheByID := make(map[string]SSDCacheRecord, len(cfg.Caches))
	cacheGroupByID := make(map[string]string, len(cfg.Caches))
	cacheSeq := make(map[string]int)
	for _, c := range cfg.Caches {
		cacheSeq[c.PoolID]++
		cacheByID[c.ID] = c
		cacheGroupByID[c.ID] = fmt.Sprintf("SSD Cache Group %d", cacheSeq[c.PoolID])
	}
	out := make([]HotSpareView, 0, len(cfg.HotSpares))
	for _, hs := range cfg.HotSpares {
		view := HotSpareView{
			DiskDev:   hs.DiskDev,
			DiskID:    hs.DiskID,
			DiskName:  filepath.Base(hs.DiskDev),
			PoolIDs:   append([]string(nil), hs.PoolIDs...),
			CacheIDs:  append([]string(nil), hs.CacheIDs...),
			CreatedAt: hs.CreatedAt,
		}
		view.Status = "Disconnected"
		if d, ok := resolveHotSpareDisk(hs, byID, byDev); ok && !d.IsBootUSB {
			view.DiskName = d.Name
			view.Model = d.Model
			view.Serial = d.Serial
			view.MediaType = d.MediaType
			view.BusType = d.BusType
			view.SizeBytes = d.SizeBytes
			view.AvailableBytes = AvailableDataBytes(d.SizeBytes)
			view.Status = "Healthy"
		}
		for _, id := range hs.PoolIDs {
			for _, p := range cfg.Pools {
				if p.ID == id {
					view.PoolNames = append(view.PoolNames, p.Name)
					break
				}
			}
		}
		for _, id := range hs.CacheIDs {
			if c, ok := cacheByID[id]; ok {
				label := cacheGroupByID[id]
				if label == "" {
					label = "SSD Cache"
				}
				if c.VolumeID != "" {
					for _, v := range cfg.Volumes {
						if v.ID == c.VolumeID {
							label = fmt.Sprintf("%s (%s)", label, v.Name)
							break
						}
					}
				}
				view.CacheLabels = append(view.CacheLabels, label)
			}
		}
		out = append(out, view)
	}
	return out
}

// ListHotSpares returns disk identity and target names for the Hot Spare UI.
func (m *Manager) ListHotSpares() ([]HotSpareView, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	sysInfo := system.CollectSystemInfo()
	livePVs := m.probeLiveLVMPVs()
	_, _ = reconcilePoolsWithLiveStorage(&cfg, sysInfo.Disks, sysInfo.Arrays, livePVs, "/sys")
	resolveHotSpareRecords(&cfg, sysInfo.Disks)
	return buildHotSpareViews(cfg, sysInfo.Disks), nil
}

// RemoveHotSpare releases a Hot Spare assignment back to free initialized pool inventory.
func (m *Manager) RemoveHotSpare(diskNameOrDev string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	clean := strings.TrimSpace(diskNameOrDev)
	if !strings.HasPrefix(clean, "/dev/") {
		clean = filepath.Join("/dev", clean)
	}
	sysInfo := system.CollectSystemInfo()
	var targetCanonID string
	for _, d := range sysInfo.Disks {
		if d.DevPath == clean || d.Name == filepath.Base(clean) {
			targetCanonID = canonicalHotSpareDiskID(d.DiskUUID)
			break
		}
	}
	return m.updateConfig(func(cfg *PoolsConfig) error {
		resolveHotSpareRecords(cfg, sysInfo.Disks)
		idx := -1
		for i, hs := range cfg.HotSpares {
			if hs.DiskDev == clean || filepath.Base(hs.DiskDev) == filepath.Base(clean) ||
				(targetCanonID != "" && hs.DiskID != "" && canonicalHotSpareDiskID(hs.DiskID) == targetCanonID) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("hot spare %q not found", diskNameOrDev)
		}
		cfg.HotSpares = append(cfg.HotSpares[:idx], cfg.HotSpares[idx+1:]...)
		return nil
	})
}
