// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/system"
)

const mdGrowBackupDir = "/run/puqnas"

// AllowedRAIDTransitions lists supported online non-destructive RAID level conversions for a pool.
func AllowedRAIDTransitions(p PoolRecord) []string {
	switch strings.ToLower(p.RAIDType) {
	case "basic":
		return []string{"raid1"}
	case "raid1":
		return []string{"raid5"}
	case "raid5":
		return []string{"raid6"}
	case "puq-hr1":
		return []string{"puq-hr2"}
	default:
		return []string{}
	}
}

func extractFailedMDDisks(arrays []system.MDArrayInfo, pools []PoolRecord) map[string]string {
	poolByMD := make(map[string]PoolRecord)
	for _, p := range pools {
		for _, layer := range p.Layers {
			if layer.MDDev != "" {
				poolByMD[filepath.Base(layer.MDDev)] = p
			}
		}
	}
	failed := make(map[string]string)
	for _, arr := range arrays {
		p, ok := poolByMD[arr.Name]
		if !ok {
			continue
		}
		for _, member := range arr.Members {
			if !strings.Contains(member, "(F)") {
				continue
			}
			partName := member
			if idx := strings.Index(member, "["); idx > 0 {
				partName = member[:idx]
			}
			diskDev, _ := partitionDiskAndNumber(filepath.Join("/dev", partName))
			if diskDev != "" {
				failed[diskDev] = fmt.Sprintf("Failed in %s (%s)", p.Name, arr.Name)
			}
		}
	}
	return failed
}

func resolveDiskByNameOrPath(nameOrPath string) (*system.DiskInfo, error) {
	clean := strings.TrimSpace(nameOrPath)
	base := filepath.Base(clean)
	pre := system.CollectPreflight()
	for i := range pre.Disks {
		d := &pre.Disks[i]
		if d.Name == base || d.DevPath == clean {
			cp := *d
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("unknown disk %q", nameOrPath)
}

func countDegradedSlots(arrays []system.MDArrayInfo, mdDev string) int {
	base := filepath.Base(mdDev)
	for _, a := range arrays {
		if a.Name == base {
			return strings.Count(a.SyncStatus, "_")
		}
	}
	return 0
}

func poolExpectedMediaType(p PoolRecord, pre system.PreflightInfo) string {
	for _, d := range pre.Disks {
		for _, pd := range p.Disks {
			if d.DevPath == pd {
				return d.MediaType
			}
		}
	}
	return ""
}

func removeString(slice []string, target string) []string {
	out := make([]string, 0, len(slice))
	for _, item := range slice {
		if item != target {
			out = append(out, item)
		}
	}
	return out
}

func replaceString(slice []string, oldVal, newVal string) []string {
	out := make([]string, len(slice))
	for i, item := range slice {
		if item == oldVal {
			out[i] = newVal
		} else {
			out[i] = item
		}
	}
	return out
}

func (m *Manager) singleVolumeIDLocked(cfg PoolsConfig, poolID string) string {
	var volID string
	count := 0
	for _, v := range cfg.Volumes {
		if v.PoolID == poolID {
			volID = v.ID
			count++
		}
	}
	if count == 1 {
		return volID
	}
	return ""
}

func repairableDiskDataBytes(info system.DiskInfo) uint64 {
	base := AvailableDataBytes(info.SizeBytes)
	// Initialized PUQ-NAS disks place p1 (10 GiB at 1 MiB) + p2 (2 GiB), ending at 12 GiB + 1 MiB.
	// Leaving 6 MiB total slack covers the 1 MiB start offset, GPT backup header, and 4 MiB alignment,
	// allowing same-size replacement drives to match pools expanded up to actual GPT capacity.
	const postSystemSlack = 6 * 1024 * 1024
	if info.SizeBytes > SystemReserveBytes+postSystemSlack+MinSliceBytes {
		actual := alignDown(info.SizeBytes-SystemReserveBytes-postSystemSlack, SliceAlignBytes)
		if actual > base {
			return actual
		}
	}
	return base
}

func (m *Manager) finishMDGrowth(poolID string, mdDevs []string, backupFiles []string, autoExpand bool) error {
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	for _, mdDev := range mdDevs {
		if mdDev == "" {
			continue
		}
		_ = runCmd("", nil, "mdadm", "--grow", mdDev, "--bitmap=internal")
		_ = runCmd("", noUdevEnv, "lvm", "pvresize", mdDev)
	}
	for _, bf := range backupFiles {
		_ = os.Remove(bf)
	}
	if autoExpand {
		cfg, err := m.loadConfig()
		if err == nil {
			if volID := m.singleVolumeIDLocked(cfg, poolID); volID != "" {
				_ = m.ExpandVolume(volID, 0, true)
			}
		}
	}
	return nil
}

// DeactivateDrive safely offline-evicts a drive from its redundant RAID pool (or marks a free drive unavailable).
func (m *Manager) DeactivateDrive(diskNameOrPath string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	target, err := resolveDiskByNameOrPath(diskNameOrPath)
	if err != nil {
		return err
	}
	if target.IsBootUSB || target.ReadOnly {
		return fmt.Errorf("drive %s is read-only/protected", target.DevPath)
	}

	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	if !isUSBInternal(*target, cfg) {
		return fmt.Errorf("drive %s is in External USB mode; use Eject instead of Deactivate", target.DevPath)
	}
	if _, already := isDiskDeactivated(cfg, *target); already {
		return fmt.Errorf("drive %s is already deactivated", target.DevPath)
	}

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	if md0Members[target.Name] && countActiveMDMembers(sysInfo.Arrays, "md0") < 2 {
		return fmt.Errorf("cannot deactivate %s: it is the last live member of system RAID md0", target.DevPath)
	}

	// Remove from Hot Spares if assigned (match by DiskID or DevPath).
	targetCanonID := canonicalHotSpareDiskID(target.DiskUUID)
	filteredHS := make([]HotSpareRecord, 0, len(cfg.HotSpares))
	for _, hs := range cfg.HotSpares {
		if hs.DiskDev == target.DevPath || (targetCanonID != "" && hs.DiskID != "" && canonicalHotSpareDiskID(hs.DiskID) == targetCanonID) {
			continue
		}
		filteredHS = append(filteredHS, hs)
	}
	cfg.HotSpares = filteredHS

	degradedPoolOrCache := false
	// Check pool membership & fault tolerance before failing MD partitions.
	for i := range cfg.Pools {
		p := &cfg.Pools[i]
		inPool := false
		for _, pd := range p.Disks {
			if pd == target.DevPath {
				inPool = true
				break
			}
		}
		if !inPool {
			continue
		}
		if busy, lbl := m.isPoolBusy(*p); busy {
			return fmt.Errorf("cannot deactivate drive while %s has an active background operation (%s)", p.Name, lbl)
		}
		rt := strings.ToLower(p.RAIDType)
		if rt == "basic" || rt == "raid0" || rt == "jbod" {
			return fmt.Errorf("cannot deactivate %s: %s (%s) has no drive fault tolerance", target.DevPath, p.Name, strings.ToUpper(rt))
		}
		maxMissingAllowed := 0
		if rt == "raid6" || rt == "puq-hr2" {
			maxMissingAllowed = 1
		}
		for _, layer := range p.Layers {
			degraded := countDegradedSlots(sysInfo.Arrays, layer.MDDev)
			if degraded > maxMissingAllowed {
				return fmt.Errorf("cannot deactivate %s: layer %s in %s is already at minimum fault tolerance", target.DevPath, layer.MDDev, p.Name)
			}
		}
		for li := range p.Layers {
			layer := &p.Layers[li]
			var dropParts []string
			for _, part := range layer.Partitions {
				pDisk, _ := partitionDiskAndNumber(part)
				if pDisk == target.DevPath {
					dropParts = append(dropParts, part)
				}
			}
			for _, part := range dropParts {
				if layer.MDDev != "" {
					_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", part)
					_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", part)
				}
				layer.Partitions = removeString(layer.Partitions, part)
			}
		}
		p.Disks = removeString(p.Disks, target.DevPath)
		degradedPoolOrCache = true
	}

	// Check SSD cache membership & fault tolerance before detaching cache partitions.
	for ci := range cfg.Caches {
		c := &cfg.Caches[ci]
		if !cacheRecordUsesDisk(*c, target.DevPath, target.DiskUUID) {
			continue
		}
		if cur := m.cacheJob(c.ID); cur != nil && cur.Busy {
			return fmt.Errorf("cannot deactivate %s while SSD cache is busy (%s)", target.DevPath, cur.Label)
		}
		if !cacheSupportsHotSpare(*c) {
			return fmt.Errorf("cannot deactivate %s: SSD cache (%s) has no drive fault tolerance; remove the SSD cache first", target.DevPath, strings.ToUpper(c.RAIDType))
		}
		st := m.cacheStatus(*c)
		maxMissingAllowed := 0
		if strings.EqualFold(c.RAIDType, "raid6") {
			maxMissingAllowed = 1
		}
		alreadyDegraded := st.MissingSlots
		if alreadyDegraded == 0 && (st.Status == "Degraded" || m.cacheRAIDNeedsRepair(*st)) {
			alreadyDegraded = 1
		}
		if alreadyDegraded > maxMissingAllowed {
			return fmt.Errorf("cannot deactivate %s: SSD cache RAID (%s) is already at minimum fault tolerance", target.DevPath, strings.ToUpper(c.RAIDType))
		}
		if err := faultAndDetachCacheDisk(*c, target.DevPath); err != nil {
			return fmt.Errorf("fault cache disk %s: %w", target.DevPath, err)
		}
		c.Disks = removeString(c.Disks, target.DevPath)
		if targetCanonID != "" {
			c.DiskIDs = removeString(c.DiskIDs, targetCanonID)
		}
		keptParts := make([]string, 0, len(c.Partitions))
		for _, part := range c.Partitions {
			pDisk, _ := partitionDiskAndNumber(part)
			if pDisk == target.DevPath {
				continue
			}
			keptParts = append(keptParts, part)
		}
		c.Partitions = keptParts
		degradedPoolOrCache = true
	}

	p1 := boot.PartitionPath(target.DevPath, 1)
	p2 := boot.PartitionPath(target.DevPath, 2)
	if md0Members[target.Name] {
		shrinkSystemMDAfterUnplug("/dev/md0", p1)
		shrinkSystemMDAfterUnplug("/dev/md1", p2)
	}

	cfg.DeactivatedDisks[diskDeactivatedKey(*target)] = "Manually deactivated"
	if err := m.saveConfig(cfg); err != nil {
		return err
	}
	m.emitChange("disk_deactivated", "warning", fmt.Sprintf("Drive %s deactivated", target.DevPath), "Drive was safely detached from pools and system RAID.")
	if degradedPoolOrCache && len(cfg.HotSpares) > 0 {
		go m.tryAutoReplace()
	}
	return nil
}

func escapeDMName(name string) string {
	return strings.ReplaceAll(name, "-", "--")
}

func faultAndDetachCacheDisk(rec SSDCacheRecord, diskDev string) error {
	lvsOut, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,devices", rec.VGName)
	if err == nil {
		var subLVs []string
		parentLV := ""
		for _, line := range strings.Split(lvsOut, "\n") {
			fields := strings.Split(line, "|")
			if len(fields) < 2 {
				continue
			}
			name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
			if !strings.Contains(name, rec.CacheVolName) {
				continue
			}
			if !strings.Contains(name, "_rimage_") && !strings.Contains(name, "_rmeta_") {
				if name == rec.CacheVolName+"_cvol" || parentLV == "" {
					parentLV = name
				}
				continue
			}
			for _, rawDev := range strings.FieldsFunc(fields[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				dev := normalizeLVMDevice(rawDev)
				pDisk, _ := partitionDiskAndNumber(dev)
				if pDisk == diskDev {
					subLVs = append(subLVs, name)
					break
				}
			}
		}
		vgDM := escapeDMName(rec.VGName)
		for _, lv := range subLVs {
			dmName := vgDM + "-" + escapeDMName(lv)
			tblOut, tblErr := runCmdOutput("dmsetup", "table", dmName)
			if tblErr != nil {
				continue
			}
			tblFields := strings.Fields(strings.TrimSpace(tblOut))
			if len(tblFields) < 2 {
				continue
			}
			errTable := fmt.Sprintf("0 %s error", tblFields[1])
			_ = runCmd("", nil, "dmsetup", "load", dmName, "--table", errTable)
			_ = runCmd("", nil, "dmsetup", "suspend", "--nolockfs", dmName)
			_ = runCmd("", nil, "dmsetup", "resume", dmName)
		}
		if parentLV != "" {
			dmParent := filepath.Join("/dev/mapper", vgDM+"-"+escapeDMName(parentLV))
			if f, openErr := os.Open(dmParent); openErr == nil {
				buf := make([]byte, 2*1024*1024)
				_, _ = io.ReadFull(f, buf)
				_ = f.Close()
			}
		}
	}

	if sgdiskOut, sErr := runCmdOutput("sgdisk", "-p", diskDev); sErr == nil {
		for _, line := range strings.Split(sgdiskOut, "\n") {
			if !strings.Contains(line, "PUQNAS-CACHE") {
				continue
			}
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) == 0 {
				continue
			}
			num, nErr := strconv.Atoi(fields[0])
			if nErr != nil || num < 3 {
				continue
			}
			part := boot.PartitionPath(diskDev, num)
			_ = runCmd("", nil, "wipefs", "-a", part)
			_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), diskDev)
			_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), diskDev)
		}
	}
	return nil
}

// ActivateDrive re-enables a previously deactivated drive for initialization, pool allocation, or repair.
func (m *Manager) ActivateDrive(diskNameOrPath string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	target, err := resolveDiskByNameOrPath(diskNameOrPath)
	if err != nil {
		return err
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	if _, exists := isDiskDeactivated(cfg, *target); !exists {
		return fmt.Errorf("drive %s is not deactivated", target.DevPath)
	}

	// Protect active non-failed data array members (for example if /dev/sdX device letters shifted).
	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	for _, arr := range sysInfo.Arrays {
		if arr.Name == "md0" || arr.Name == "md1" {
			continue
		}
		for _, member := range arr.Members {
			if strings.Contains(member, "(F)") {
				continue
			}
			partName := member
			if idx := strings.Index(member, "["); idx > 0 {
				partName = member[:idx]
			}
			pDisk, _ := partitionDiskAndNumber(filepath.Join("/dev", partName))
			if pDisk == target.DevPath {
				deleteDeactivatedDisk(&cfg, *target)
				if err := m.saveConfig(cfg); err != nil {
					return err
				}
				m.emitChange("disk_activated", "info", fmt.Sprintf("Drive %s activated", target.DevPath),
					fmt.Sprintf("Drive %s is an active member of %s and was restored cleanly.", target.DevPath, arr.Name))
				return nil
			}
		}
	}

	// Clean only lingering failed MD member slots referencing this drive before wiping p3+.
	for _, arr := range sysInfo.Arrays {
		mdDev := filepath.Join("/dev", arr.Name)
		for _, member := range arr.Members {
			if !strings.Contains(member, "(F)") {
				continue
			}
			partName := member
			if idx := strings.Index(member, "["); idx > 0 {
				partName = member[:idx]
			}
			partDev := filepath.Join("/dev", partName)
			pDisk, _ := partitionDiskAndNumber(partDev)
			if pDisk == target.DevPath {
				_ = runCmd("", nil, "mdadm", mdDev, "--fail", partDev)
				_ = runCmd("", nil, "mdadm", mdDev, "--remove", partDev)
			}
		}
	}

	// Clear any residual data partitions >= 3 so the reactivated drive cleanly enters inventory.
	_ = wipeDataPartitions(target.DevPath)
	if !md0Members[target.Name] {
		p1 := boot.PartitionPath(target.DevPath, 1)
		p2 := boot.PartitionPath(target.DevPath, 2)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p1)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
	}

	deleteDeactivatedDisk(&cfg, *target)
	if err := m.saveConfig(cfg); err != nil {
		return err
	}
	m.emitChange("disk_activated", "info", fmt.Sprintf("Drive %s activated", target.DevPath), "Drive is enabled. Initialize its 12 GiB System RAID before pool allocation or Repair.")
	return nil
}

// RepairPool repairs a degraded storage pool using one or more healthy initialized free drives.
func (m *Manager) RepairPool(poolID string, targetDisks []string) (*PoolRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	if len(targetDisks) == 0 {
		return nil, errors.New("select at least one free drive to repair the pool")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	pIdx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return nil, fmt.Errorf("pool %q not found", poolID)
	}
	pool := &cfg.Pools[pIdx]
	if busy, lbl := m.isPoolBusy(*pool); busy {
		return nil, fmt.Errorf("storage pool is busy (%s)", lbl)
	}
	releaseLVM, err := m.beginLVMOp(pool.VGName, "Repairing Storage Pool")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}

	hStatus, _, insuff, _, _, canRep, minRepairBytes := evaluatePoolHealthView(*pool, sysInfo.Arrays, byDev, nil, cfg.DeactivatedDisks)
	if hStatus != "degraded" || insuff <= 0 || !canRep {
		return nil, errors.New("storage pool is not in a repairable degraded state")
	}

	seen := make(map[string]bool, len(targetDisks))
	cleanTargets := make([]string, 0, len(targetDisks))
	for _, raw := range targetDisks {
		d := filepath.Clean(strings.TrimSpace(raw))
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		cleanTargets = append(cleanTargets, d)
	}
	if len(cleanTargets) == 0 || len(cleanTargets) > insuff {
		return nil, fmt.Errorf("select between 1 and %d drive(s) to repair %s", insuff, pool.Name)
	}

	expectedClass := mediaClass(poolExpectedMediaType(*pool, system.PreflightInfo{Disks: sysInfo.Disks}))
	var minLayerSlice uint64
	var degradedLayers []MDLayerRecord
	for _, layer := range pool.Layers {
		if layer.MDDev == "" {
			continue
		}
		if countDegradedSlots(sysInfo.Arrays, layer.MDDev) > 0 {
			degradedLayers = append(degradedLayers, layer)
			if minLayerSlice == 0 || layer.SliceBytes < minLayerSlice {
				minLayerSlice = layer.SliceBytes
			}
		}
	}

	remainingAvail := make(map[string]uint64, len(cleanTargets))
	for _, dev := range cleanTargets {
		info, err := m.requireInitializedActiveDiskEx(dev, cfg, md0Members, byDev, true)
		if err != nil {
			return nil, err
		}
		if expectedClass != "" && mediaClass(info.MediaType) != expectedClass {
			return nil, fmt.Errorf("drive class mismatch: pool uses %s class, selected %s (%s)", expectedClass, info.MediaType, dev)
		}
		avail := repairableDiskDataBytes(info)
		if minLayerSlice > 0 && avail < minLayerSlice {
			return nil, fmt.Errorf("drive %s (%d MiB free) is smaller than smallest degraded layer (%d MiB)",
				dev, avail/(1024*1024), minLayerSlice/(1024*1024))
		}
		remainingAvail[dev] = avail
	}

	// Order replacement drives largest-first so larger drives cover multi-layer slices
	// while smaller drives fill lower-tier degraded slots cleanly in one pass.
	sort.SliceStable(cleanTargets, func(i, j int) bool {
		if remainingAvail[cleanTargets[i]] == remainingAvail[cleanTargets[j]] {
			return cleanTargets[i] < cleanTargets[j]
		}
		return remainingAvail[cleanTargets[i]] > remainingAvail[cleanTargets[j]]
	})

	// Dry-run assignment check so we never wipe a selected drive that cannot fit any degraded layer.
	simAvail := make(map[string]uint64, len(cleanTargets))
	for _, dev := range cleanTargets {
		simAvail[dev] = remainingAvail[dev]
	}
	simAssigned := make(map[string]bool, len(cleanTargets))
	for _, layer := range degradedLayers {
		missing := countDegradedSlots(sysInfo.Arrays, layer.MDDev)
		added := 0
		for _, dev := range cleanTargets {
			if added >= missing {
				break
			}
			if simAvail[dev] >= layer.SliceBytes {
				simAvail[dev] -= layer.SliceBytes
				simAssigned[dev] = true
				added++
			}
		}
	}
	for _, dev := range cleanTargets {
		if !simAssigned[dev] {
			return nil, fmt.Errorf("drive %s (%d MiB free) cannot fit any remaining degraded RAID slot (min pool repair slice: %d MiB)",
				dev, remainingAvail[dev]/(1024*1024), minRepairBytes/(1024*1024))
		}
	}

	for _, dev := range cleanTargets {
		if err := wipeDataPartitions(dev); err != nil {
			return nil, err
		}
	}

	var repairedMDs []string
	for li := range pool.Layers {
		layer := &pool.Layers[li]
		if layer.MDDev == "" {
			continue
		}
		missing := countDegradedSlots(sysInfo.Arrays, layer.MDDev)
		if missing <= 0 {
			continue
		}
		_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", "detached")
		_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", "detached")

		// Also strip any failed "(F)" partitions from this layer so fresh spares can take their slot.
		for _, arr := range sysInfo.Arrays {
			if arr.Name != filepath.Base(layer.MDDev) {
				continue
			}
			for _, member := range arr.Members {
				if !strings.Contains(member, "(F)") {
					continue
				}
				partName := member
				if idx := strings.Index(member, "["); idx > 0 {
					partName = member[:idx]
				}
				fPart := filepath.Join("/dev", partName)
				_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", fPart)
				_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", fPart)
				layer.Partitions = removeString(layer.Partitions, fPart)
			}
		}

		added := 0
		for _, dev := range cleanTargets {
			if added >= missing {
				break
			}
			if remainingAvail[dev] < layer.SliceBytes {
				continue
			}
			partPath, err := appendGPTPartition(dev, layer.SliceBytes/(1024*1024), fmt.Sprintf("PUQ-%s-L%d", pool.ID, layer.Index))
			if err != nil {
				return nil, fmt.Errorf("partition %s for %s: %w", dev, layer.MDDev, err)
			}
			if err := runCmd("", nil, "mdadm", layer.MDDev, "--add", partPath); err != nil {
				return nil, fmt.Errorf("mdadm add %s to %s: %w", partPath, layer.MDDev, err)
			}
			layer.Partitions = append(layer.Partitions, partPath)
			remainingAvail[dev] -= layer.SliceBytes
			added++
		}
		if added > 0 {
			repairedMDs = append(repairedMDs, layer.MDDev)
		}
	}
	if len(repairedMDs) == 0 {
		return nil, errors.New("no degraded RAID layers could be matched with selected drive(s)")
	}

	inPool := make(map[string]bool, len(pool.Disks))
	for _, d := range pool.Disks {
		inPool[d] = true
	}
	consumedIDs := make(map[string]bool)
	for _, dev := range cleanTargets {
		if !inPool[dev] {
			pool.Disks = append(pool.Disks, dev)
			inPool[dev] = true
		}
		if d, ok := byDev[dev]; ok && d.DiskUUID != "" {
			consumedIDs[canonicalHotSpareDiskID(d.DiskUUID)] = true
		}
	}
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		for i := range latest.Pools {
			if latest.Pools[i].ID == pool.ID {
				latest.Pools[i].Disks = append([]string(nil), pool.Disks...)
				latest.Pools[i].Layers = append([]MDLayerRecord(nil), pool.Layers...)
				break
			}
		}
		filtered := make([]HotSpareRecord, 0, len(latest.HotSpares))
		for _, hs := range latest.HotSpares {
			matched := false
			for _, dev := range cleanTargets {
				if hs.DiskDev == dev {
					matched = true
					break
				}
			}
			if !matched && hs.DiskID != "" && consumedIDs[canonicalHotSpareDiskID(hs.DiskID)] {
				matched = true
			}
			if !matched {
				filtered = append(filtered, hs)
			}
		}
		latest.HotSpares = filtered
		pruneResolvedDeactivatedDisks(latest, sysInfo.Disks, system.ReadLiveMDArrays())
		return nil
	}); err != nil {
		return nil, err
	}

	m.watchMDProgressAsync(pool.ID, pool.Name, "repair", "Repairing", 1, 1, repairedMDs, nil)
	cp := *pool
	return &cp, nil
}

// ReplaceDrive replaces a pool member drive with a healthy free drive without losing redundancy,
// and automatically transitions the replaced drive to Deactivated status.
func (m *Manager) ReplaceDrive(poolID, sourceDisk, targetDisk string) (*PoolRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	pIdx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return nil, fmt.Errorf("pool %q not found", poolID)
	}
	pool := &cfg.Pools[pIdx]
	if busy, lbl := m.isPoolBusy(*pool); busy {
		return nil, fmt.Errorf("storage pool is busy (%s)", lbl)
	}
	rt := strings.ToLower(pool.RAIDType)
	if rt == "basic" || rt == "raid0" || rt == "jbod" {
		return nil, fmt.Errorf("Replace Drive requires a redundant RAID pool (%s has no redundancy)", strings.ToUpper(rt))
	}
	releaseLVM, err := m.beginLVMOp(pool.VGName, "Replacing Pool Drive")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()

	inPool := false
	for _, pd := range pool.Disks {
		if pd == sourceDisk {
			inPool = true
			break
		}
	}
	if !inPool {
		return nil, fmt.Errorf("source drive %s is not an active member of %s", sourceDisk, pool.Name)
	}

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	srcInfo, ok := byDev[sourceDisk]
	if !ok {
		return nil, fmt.Errorf("unknown source disk %s", sourceDisk)
	}
	tgtInfo, err := m.requireInitializedActiveDisk(targetDisk, cfg, md0Members, byDev)
	if err != nil {
		return nil, err
	}
	if mediaClass(tgtInfo.MediaType) != mediaClass(srcInfo.MediaType) {
		return nil, fmt.Errorf("drive class mismatch: source is %s, replacement is %s", srcInfo.MediaType, tgtInfo.MediaType)
	}

	var requiredBytes uint64
	for _, layer := range pool.Layers {
		for _, part := range layer.Partitions {
			if pd, _ := partitionDiskAndNumber(part); pd == sourceDisk {
				requiredBytes += layer.SliceBytes
			}
		}
	}
	if repairableDiskDataBytes(tgtInfo) < requiredBytes {
		return nil, fmt.Errorf("replacement drive %s (%d MiB free) is smaller than required pool slices (%d MiB)",
			targetDisk, repairableDiskDataBytes(tgtInfo)/(1024*1024), requiredBytes/(1024*1024))
	}

	if err := wipeDataPartitions(targetDisk); err != nil {
		return nil, err
	}

	var touchedMDs []string
	for li := range pool.Layers {
		layer := &pool.Layers[li]
		var oldPart string
		for _, part := range layer.Partitions {
			if pd, _ := partitionDiskAndNumber(part); pd == sourceDisk {
				oldPart = part
				break
			}
		}
		if oldPart == "" || layer.MDDev == "" {
			continue
		}
		sliceMiB := layer.SliceBytes / (1024 * 1024)
		newPart, err := appendGPTPartition(targetDisk, sliceMiB, fmt.Sprintf("PUQ-%s-L%d", pool.ID, layer.Index))
		if err != nil {
			return nil, fmt.Errorf("partition %s for layer %d: %w", targetDisk, layer.Index, err)
		}
		if err := runCmd("", nil, "mdadm", layer.MDDev, "--add", newPart); err != nil {
			return nil, fmt.Errorf("mdadm add %s to %s: %w", newPart, layer.MDDev, err)
		}
		// Prefer non-degrading mdadm --replace; fall back to failing old partition if already dropped.
		if err := runCmd("", nil, "mdadm", layer.MDDev, "--replace", oldPart, "--with", newPart); err != nil {
			_ = runCmd("", nil, "mdadm", layer.MDDev, "--fail", oldPart)
			_ = runCmd("", nil, "mdadm", layer.MDDev, "--remove", oldPart)
		}
		layer.Partitions = replaceString(layer.Partitions, oldPart, newPart)
		touchedMDs = append(touchedMDs, layer.MDDev)
	}

	pool.Disks = replaceString(pool.Disks, sourceDisk, targetDisk)
	cfg.DeactivatedDisks[diskDeactivatedKey(srcInfo)] = "Replaced in " + pool.Name
	if err := m.saveConfig(cfg); err != nil {
		return nil, err
	}

	m.watchMDProgressAsync(pool.ID, pool.Name, "replace", "Replacing drive", 1, 1, touchedMDs, nil)
	cp := *pool
	return &cp, nil
}

// AddDriveToPool expands an existing Storage Pool with free initialized drives
// (growing single-layer arrays or adding protected RAID slice tiers) and optionally auto-expands a single volume.
func (m *Manager) AddDriveToPool(poolID string, diskDevs []string, autoExpandVolume bool) (*PoolRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	if len(diskDevs) == 0 {
		return nil, errors.New("select at least one free drive")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	pIdx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return nil, fmt.Errorf("pool %q not found", poolID)
	}
	pool := &cfg.Pools[pIdx]
	if busy, lbl := m.isPoolBusy(*pool); busy {
		return nil, fmt.Errorf("storage pool is busy (%s)", lbl)
	}

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	expectedClass := poolExpectedMediaType(*pool, system.PreflightInfo{Disks: sysInfo.Disks})
	releaseLVM, err := m.beginLVMOp(pool.VGName, "Adding Drive to Pool")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()

	cands := make([]DiskCandidate, 0, len(diskDevs))
	for _, dev := range diskDevs {
		info, err := m.requireInitializedActiveDisk(dev, cfg, md0Members, byDev)
		if err != nil {
			return nil, err
		}
		if expectedClass != "" && mediaClass(info.MediaType) != mediaClass(expectedClass) {
			return nil, fmt.Errorf("drive class mismatch: pool uses %s, selected %s (%s)", expectedClass, info.MediaType, dev)
		}
		if AvailableDataBytes(info.SizeBytes) < MinSliceBytes {
			return nil, fmt.Errorf("disk %s has insufficient free data space", dev)
		}
		cands = append(cands, DiskCandidate{DevPath: dev, SizeBytes: info.SizeBytes, MediaType: info.MediaType})
	}
	for _, dev := range diskDevs {
		if err := wipeDataPartitions(dev); err != nil {
			return nil, err
		}
	}

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	_ = os.MkdirAll(mdGrowBackupDir, 0o700)

	// Single-layer expansion (supports single-drive and multi-drive growth on RAID 1/5/6 and PUQ-HR1/HR2).
	if len(pool.Layers) == 1 {
		layer := &pool.Layers[0]
		if layer.MDLevel == "raid1" || layer.MDLevel == "raid5" || layer.MDLevel == "raid6" {
			sliceBytes := layer.SliceBytes
			for _, c := range cands {
				if AvailableDataBytes(c.SizeBytes) < sliceBytes {
					return nil, fmt.Errorf("drive %s is smaller than the existing RAID slice (%d MiB)", c.DevPath, sliceBytes/(1024*1024))
				}
			}

			backupFile := filepath.Join(mdGrowBackupDir, fmt.Sprintf("grow-%s-%s.bak", pool.ID, filepath.Base(layer.MDDev)))
			var addedParts []string
			for _, c := range cands {
				partPath, err := appendGPTPartition(c.DevPath, sliceBytes/(1024*1024), fmt.Sprintf("PUQ-%s-L%d", pool.ID, layer.Index))
				if err != nil {
					return nil, fmt.Errorf("partition %s: %w", c.DevPath, err)
				}
				if err := runCmd("", nil, "mdadm", layer.MDDev, "--add", partPath); err != nil {
					return nil, fmt.Errorf("mdadm add %s: %w", partPath, err)
				}
				addedParts = append(addedParts, partPath)
			}

			newCount := len(layer.Partitions) + len(addedParts)
			needGrowLevel := ""
			if layer.MDLevel == "raid1" && strings.ToLower(pool.RAIDType) == "puq-hr1" && newCount >= 3 {
				needGrowLevel = "5"
				layer.MDLevel = "raid5"
				pool.TotalUsableBytes = sliceBytes * uint64(newCount-1)
			} else if layer.MDLevel == "raid5" {
				pool.TotalUsableBytes = sliceBytes * uint64(newCount-1)
			} else if layer.MDLevel == "raid6" {
				pool.TotalUsableBytes = sliceBytes * uint64(newCount-2)
			}

			_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=none")
			growArgs := []string{"--grow", layer.MDDev, fmt.Sprintf("--raid-devices=%d", newCount)}
			if needGrowLevel != "" {
				growArgs = append(growArgs, "--level="+needGrowLevel)
			}
			if layer.MDLevel == "raid5" || layer.MDLevel == "raid6" {
				growArgs = append(growArgs, "--backup-file="+backupFile)
			}
			if err := runCmd("", nil, "mdadm", growArgs...); err != nil {
				_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=internal")
				return nil, fmt.Errorf("mdadm grow %s: %w", layer.MDDev, err)
			}

			layer.Partitions = append(layer.Partitions, addedParts...)
			pool.Disks = append(pool.Disks, diskDevs...)
			if err := m.saveConfig(cfg); err != nil {
				return nil, err
			}

			m.watchMDProgressAsync(pool.ID, pool.Name, "add_drive", "Adding drives", 1, 1, []string{layer.MDDev}, func() error {
				return m.finishMDGrowth(pool.ID, []string{layer.MDDev}, []string{backupFile}, autoExpandVolume)
			})
			cp := *pool
			return &cp, nil
		}
	}

	// For multi-layer additions (including PUQ-HR1/HR2), plan a new protected RAID layer across the added drives.
	planType := strings.ToLower(pool.RAIDType)
	if len(cands) == 2 && (planType == "puq-hr1" || planType == "raid5" || planType == "raid6") {
		planType = "raid1"
	} else if len(cands) < 4 && (planType == "puq-hr2" || planType == "raid6") {
		return nil, errors.New("expanding multi-layer PUQ-HR2 / RAID 6 with a new slice requires at least 4 free drives")
	} else if len(cands) == 1 && planType != "jbod" {
		return nil, errors.New("adding a single drive requires a single-layer RAID 1/5/6/PUQ-HR or JBOD pool; select 2+ drives to add a new slice")
	}
	subPlan, err := PlanPool(planType, cands)
	if err != nil {
		return nil, err
	}
	nextMD := nextFreeMDNumber()
	nextLayerIdx := len(pool.Layers) + 1
	pvDevs := []string{}
	var syncingMDs []string
	for _, lp := range subPlan.Layers {
		sliceMiB := lp.SliceBytes / (1024 * 1024)
		parts := make([]string, 0, len(lp.Disks))
		for _, diskDev := range lp.Disks {
			partPath, err := appendGPTPartition(diskDev, sliceMiB, fmt.Sprintf("PUQ-%s-L%d", pool.ID, nextLayerIdx))
			if err != nil {
				return nil, fmt.Errorf("partition %s: %w", diskDev, err)
			}
			parts = append(parts, partPath)
		}
		if lp.MDLevel == "basic" {
			pvDevs = append(pvDevs, parts[0])
			pool.Layers = append(pool.Layers, MDLayerRecord{
				Index:      nextLayerIdx,
				MDLevel:    lp.MDLevel,
				SliceBytes: lp.SliceBytes,
				Partitions: parts,
			})
			nextLayerIdx++
			continue
		}
		mdDev := fmt.Sprintf("/dev/md%d", nextMD)
		nextMD++
		mdName := fmt.Sprintf("%s_l%d", pool.ID, nextLayerIdx)
		isRedundant := len(parts) >= 2 && (lp.MDLevel == "raid1" || lp.MDLevel == "raid5" || lp.MDLevel == "raid6" || lp.MDLevel == "raid10")
		args := []string{
			"--create", mdDev,
			"--level=" + lp.MDLevel,
			fmt.Sprintf("--raid-devices=%d", len(parts)),
			"--metadata=1.2",
			"--homehost=puqnas",
			"--name=" + mdName,
		}
		if !isRedundant {
			args = append(args, "--assume-clean")
		}
		args = append(args, "--force", "--run")
		if isRedundant {
			args = append(args, "--bitmap=internal")
			syncingMDs = append(syncingMDs, mdDev)
		}
		args = append(args, parts...)
		if err := runCmd("", nil, "mdadm", args...); err != nil {
			return nil, fmt.Errorf("create MD layer %s: %w", mdDev, err)
		}
		uuid := inspectMDUUID(mdDev)
		pvDevs = append(pvDevs, mdDev)
		pool.Layers = append(pool.Layers, MDLayerRecord{
			Index:      nextLayerIdx,
			MDDev:      mdDev,
			UUID:       uuid,
			MDLevel:    lp.MDLevel,
			SliceBytes: lp.SliceBytes,
			Partitions: parts,
		})
		nextLayerIdx++
	}
	for _, pv := range pvDevs {
		if err := runCmd("", noUdevEnv, "lvm", "pvcreate", "-ff", "-y", pv); err != nil {
			return nil, fmt.Errorf("pvcreate %s: %w", pv, err)
		}
	}
	vgArgs := append([]string{"vgextend", pool.VGName}, pvDevs...)
	if err := runCmd("", noUdevEnv, "lvm", vgArgs...); err != nil {
		return nil, fmt.Errorf("vgextend %s: %w", pool.VGName, err)
	}
	pool.Disks = append(pool.Disks, diskDevs...)
	pool.TotalUsableBytes += subPlan.TotalUsableBytes
	if err := m.saveConfig(cfg); err != nil {
		return nil, err
	}
	if autoExpandVolume {
		if volID := m.singleVolumeIDLocked(cfg, pool.ID); volID != "" {
			_ = m.ExpandVolume(volID, 0, true)
		}
	}
	if len(syncingMDs) > 0 {
		m.watchMDProgressAsync(pool.ID, pool.Name, "resync", "Resyncing RAID array", 1, 1, syncingMDs, nil)
	}
	cp := *pool
	return &cp, nil
}

// ChangeRAIDType performs online non-destructive RAID level upgrades:
// basic -> raid1, raid1 -> raid5, raid5 -> raid6, and puq-hr1 -> puq-hr2.
func (m *Manager) ChangeRAIDType(poolID, targetRAID string, addDisks []string, autoExpandVolume bool) (*PoolRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	target := strings.ToLower(strings.TrimSpace(targetRAID))
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	pIdx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return nil, fmt.Errorf("pool %q not found", poolID)
	}
	pool := &cfg.Pools[pIdx]
	if busy, lbl := m.isPoolBusy(*pool); busy {
		return nil, fmt.Errorf("storage pool is busy (%s)", lbl)
	}

	allowed := false
	for _, opt := range AllowedRAIDTransitions(*pool) {
		if opt == target {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, fmt.Errorf("cannot change RAID type from %s to %s", strings.ToUpper(pool.RAIDType), strings.ToUpper(target))
	}
	releaseLVM, err := m.beginLVMOp(pool.VGName, "Changing Pool RAID Type")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()
	if len(pool.Layers) != 1 {
		return nil, errors.New("Change RAID Type requires a single-layer storage pool")
	}
	layer := &pool.Layers[0]

	if len(addDisks) == 0 && !(strings.ToLower(pool.RAIDType) == "raid5" && target == "raid6" && len(pool.Disks) >= 4) {
		return nil, fmt.Errorf("select at least one additional drive to convert %s to %s", strings.ToUpper(pool.RAIDType), strings.ToUpper(target))
	}

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	expectedClass := poolExpectedMediaType(*pool, system.PreflightInfo{Disks: sysInfo.Disks})
	for _, dev := range addDisks {
		info, err := m.requireInitializedActiveDisk(dev, cfg, md0Members, byDev)
		if err != nil {
			return nil, err
		}
		if expectedClass != "" && mediaClass(info.MediaType) != mediaClass(expectedClass) {
			return nil, fmt.Errorf("drive class mismatch: pool uses %s, selected %s (%s)", expectedClass, info.MediaType, dev)
		}
		if AvailableDataBytes(info.SizeBytes) < layer.SliceBytes {
			return nil, fmt.Errorf("drive %s (%d MiB free) is smaller than pool slice (%d MiB)",
				dev, AvailableDataBytes(info.SizeBytes)/(1024*1024), layer.SliceBytes/(1024*1024))
		}
	}
	for _, dev := range addDisks {
		if err := wipeDataPartitions(dev); err != nil {
			return nil, err
		}
	}

	_ = os.MkdirAll(mdGrowBackupDir, 0o700)
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	current := strings.ToLower(pool.RAIDType)

	// 1. Basic -> RAID 1 (online LVM pvmove onto degraded MD RAID 1 mirror, then add original partition)
	if current == "basic" && target == "raid1" {
		if len(addDisks) < 1 {
			return nil, errors.New("converting Basic to RAID 1 requires at least 1 additional drive")
		}
		oldPart := layer.Partitions[0]
		sliceMiB := layer.SliceBytes / (1024 * 1024)
		var newParts []string
		for _, dev := range addDisks {
			np, err := appendGPTPartition(dev, sliceMiB, fmt.Sprintf("PUQ-%s-L1", pool.ID))
			if err != nil {
				return nil, fmt.Errorf("partition %s: %w", dev, err)
			}
			newParts = append(newParts, np)
		}

		mdDev := fmt.Sprintf("/dev/md%d", nextFreeMDNumber())
		mdName := fmt.Sprintf("%s_l1", pool.ID)
		if err := runCmd("", nil, "mdadm",
			"--create", mdDev,
			"--level=raid1",
			"--raid-devices=2",
			"--bitmap=internal",
			"--metadata=1.2",
			"--homehost=puqnas",
			"--name="+mdName,
			"--force", "--run",
			newParts[0], "missing",
		); err != nil {
			return nil, fmt.Errorf("create mirror %s: %w", mdDev, err)
		}

		_ = runCmd("", nil, "modprobe", "dm-mirror")
		if err := runCmd("", noUdevEnv, "lvm", "pvcreate", "-ff", "-y", mdDev); err != nil {
			return nil, fmt.Errorf("pvcreate %s: %w", mdDev, err)
		}
		if err := runCmd("", noUdevEnv, "lvm", "vgextend", pool.VGName, mdDev); err != nil {
			return nil, fmt.Errorf("vgextend %s: %w", pool.VGName, err)
		}
		if err := runCmd("", noUdevEnv, "lvm", "pvmove", oldPart, mdDev); err != nil {
			return nil, fmt.Errorf("pvmove %s to %s: %w", oldPart, mdDev, err)
		}
		_ = runCmd("", noUdevEnv, "lvm", "vgreduce", pool.VGName, oldPart)
		_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", oldPart)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", oldPart)

		if err := runCmd("", nil, "mdadm", mdDev, "--add", oldPart); err != nil {
			return nil, fmt.Errorf("add original partition %s to mirror: %w", oldPart, err)
		}
		allParts := []string{newParts[0], oldPart}
		for _, extraPart := range newParts[1:] {
			if err := runCmd("", nil, "mdadm", mdDev, "--add", extraPart); err != nil {
				return nil, fmt.Errorf("add extra partition %s: %w", extraPart, err)
			}
			allParts = append(allParts, extraPart)
		}
		if len(allParts) > 2 {
			_ = runCmd("", nil, "mdadm", "--grow", mdDev, fmt.Sprintf("--raid-devices=%d", len(allParts)))
		}

		layer.MDDev = mdDev
		layer.UUID = inspectMDUUID(mdDev)
		layer.MDLevel = "raid1"
		layer.Partitions = allParts
		pool.RAIDType = "raid1"
		pool.Disks = append(pool.Disks, addDisks...)
		if err := m.saveConfig(cfg); err != nil {
			return nil, err
		}
		m.watchMDProgressAsync(pool.ID, pool.Name, "change_raid", "Changing RAID type (Basic -> RAID 1)", 1, 1, []string{mdDev}, nil)
		cp := *pool
		return &cp, nil
	}

	// Partition new drives for mdadm --grow transitions.
	sliceMiB := layer.SliceBytes / (1024 * 1024)
	var addedParts []string
	for _, dev := range addDisks {
		np, err := appendGPTPartition(dev, sliceMiB, fmt.Sprintf("PUQ-%s-L%d", pool.ID, layer.Index))
		if err != nil {
			return nil, fmt.Errorf("partition %s: %w", dev, err)
		}
		if err := runCmd("", nil, "mdadm", layer.MDDev, "--add", np); err != nil {
			return nil, fmt.Errorf("mdadm add %s: %w", np, err)
		}
		addedParts = append(addedParts, np)
	}

	newTotal := len(layer.Partitions) + len(addedParts)
	backupFile := filepath.Join(mdGrowBackupDir, fmt.Sprintf("reshape-%s.bak", pool.ID))

	// 2. Two-step PUQ-HR1 (2-drive RAID 1) -> PUQ-HR2 (4+ drive RAID 6)
	if current == "puq-hr1" && target == "puq-hr2" && layer.MDLevel == "raid1" {
		if newTotal < 4 {
			return nil, errors.New("PUQ-HR2 requires at least 4 total drives")
		}
		_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=none")
		step1Count := newTotal - 1
		if err := runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--level=5", fmt.Sprintf("--raid-devices=%d", step1Count), "--backup-file="+backupFile); err != nil {
			_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=internal")
			return nil, fmt.Errorf("mdadm step 1 (RAID1 -> RAID5): %w", err)
		}

		layer.MDLevel = "raid6"
		layer.Partitions = append(layer.Partitions, addedParts...)
		pool.RAIDType = "puq-hr2"
		pool.Disks = append(pool.Disks, addDisks...)
		pool.TotalUsableBytes = layer.SliceBytes * uint64(newTotal-2)
		if err := m.saveConfig(cfg); err != nil {
			return nil, err
		}

		mdDev := layer.MDDev
		pName := pool.Name
		pID := pool.ID
		m.watchMDProgressAsync(pID, pName, "change_raid", "Changing RAID type (PUQ-HR1 -> PUQ-HR2)", 1, 2, []string{mdDev}, func() error {
			// Wait briefly for Step 1 reshape completion, then launch Step 2 (RAID5 -> RAID6).
			if err := runCmd("", nil, "mdadm", "--grow", mdDev, "--level=6", fmt.Sprintf("--raid-devices=%d", newTotal), "--backup-file="+backupFile); err != nil {
				_ = runCmd("", nil, "mdadm", "--grow", mdDev, "--bitmap=internal")
				return fmt.Errorf("step 2 (RAID5 -> RAID6): %w", err)
			}
			m.watchMDProgressAsync(pID, pName, "change_raid", "Changing RAID type (PUQ-HR1 -> PUQ-HR2)", 2, 2, []string{mdDev}, func() error {
				return m.finishMDGrowth(pID, []string{mdDev}, []string{backupFile}, autoExpandVolume)
			})
			return nil
		})
		cp := *pool
		return &cp, nil
	}

	// 3. Single-step grow transitions: RAID 1 -> RAID 5, RAID 5 -> RAID 6, PUQ-HR1 (RAID 5) -> PUQ-HR2 (RAID 6)
	targetMDLevel := "5"
	usableMult := uint64(newTotal - 1)
	if target == "raid6" || target == "puq-hr2" {
		if newTotal < 4 {
			return nil, fmt.Errorf("%s requires at least 4 total drives", strings.ToUpper(target))
		}
		targetMDLevel = "6"
		usableMult = uint64(newTotal - 2)
		layer.MDLevel = "raid6"
	} else {
		if newTotal < 3 {
			return nil, errors.New("RAID 5 requires at least 3 total drives")
		}
		layer.MDLevel = "raid5"
	}

	_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=none")
	if err := runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--level="+targetMDLevel, fmt.Sprintf("--raid-devices=%d", newTotal), "--backup-file="+backupFile); err != nil {
		_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=internal")
		return nil, fmt.Errorf("mdadm grow to RAID %s: %w", targetMDLevel, err)
	}

	layer.Partitions = append(layer.Partitions, addedParts...)
	pool.RAIDType = target
	pool.Disks = append(pool.Disks, addDisks...)
	pool.TotalUsableBytes = layer.SliceBytes * usableMult
	if err := m.saveConfig(cfg); err != nil {
		return nil, err
	}

	mdDev := layer.MDDev
	m.watchMDProgressAsync(pool.ID, pool.Name, "change_raid", fmt.Sprintf("Changing RAID type (%s -> %s)", strings.ToUpper(current), strings.ToUpper(target)), 1, 1, []string{mdDev}, func() error {
		return m.finishMDGrowth(pool.ID, []string{mdDev}, []string{backupFile}, autoExpandVolume)
	})
	cp := *pool
	return &cp, nil
}

func computePoolExpandableBytes(p PoolRecord, byDev map[string]system.DiskInfo) uint64 {
	if len(p.Disks) == 0 || len(p.Layers) == 0 {
		return 0
	}
	usedByDisk := make(map[string]uint64, len(p.Disks))
	for _, layer := range p.Layers {
		for _, part := range layer.Partitions {
			diskDev, _ := partitionDiskAndNumber(part)
			if diskDev != "" {
				usedByDisk[diskDev] += layer.SliceBytes
			}
		}
	}
	remByDisk := make(map[string]uint64, len(p.Disks))
	for _, dev := range p.Disks {
		d, ok := byDev[dev]
		if !ok {
			return 0
		}
		avail := AvailableDataBytes(d.SizeBytes)
		if avail <= usedByDisk[dev] {
			remByDisk[dev] = 0
		} else {
			remByDisk[dev] = alignDown(avail-usedByDisk[dev], SliceAlignBytes)
		}
	}

	rt := strings.ToLower(strings.TrimSpace(p.RAIDType))
	if rt == "puq-hr1" || rt == "puq-hr2" {
		var expandable uint64
		// 1. Existing layers missing newer/larger pool member disks.
		for _, layer := range p.Layers {
			if layer.MDDev == "" || layer.SliceBytes == 0 {
				continue
			}
			layerDisks := make(map[string]bool, len(layer.Partitions))
			for _, part := range layer.Partitions {
				if dd, _ := partitionDiskAndNumber(part); dd != "" {
					layerDisks[dd] = true
				}
			}
			extra := 0
			for _, dev := range p.Disks {
				if layerDisks[dev] || remByDisk[dev] < layer.SliceBytes {
					continue
				}
				remByDisk[dev] -= layer.SliceBytes
				extra++
			}
			if extra > 0 {
				expandable += layer.SliceBytes * uint64(extra)
			}
		}

		// 2. Remaining free tail space eligible for new horizontal RAID tiers.
		minDisks := 2
		parityDisks := 1
		if rt == "puq-hr2" {
			minDisks = 4
			parityDisks = 2
		}
		for {
			var active []string
			var tierMin uint64
			for _, dev := range p.Disks {
				rem := alignDown(remByDisk[dev], SliceAlignBytes)
				if rem >= MinSliceBytes {
					active = append(active, dev)
					if tierMin == 0 || rem < tierMin {
						tierMin = rem
					}
				}
			}
			if len(active) < minDisks || tierMin < MinSliceBytes {
				break
			}
			for _, dev := range active {
				remByDisk[dev] -= tierMin
			}
			dataMult := len(active) - parityDisks
			if rt == "puq-hr1" && len(active) == 2 {
				dataMult = 1
			}
			if dataMult > 0 {
				expandable += tierMin * uint64(dataMult)
			}
		}
		return alignDown(expandable, SliceAlignBytes)
	}

	// Single-layer standard RAID / Basic pool expansion when all member disks grew.
	if len(p.Layers) != 1 {
		return 0
	}
	var minRem uint64
	for i, dev := range p.Disks {
		rem := remByDisk[dev]
		if rem < MinSliceBytes {
			return 0
		}
		if i == 0 || rem < minRem {
			minRem = rem
		}
	}
	if minRem < MinSliceBytes {
		return 0
	}
	switch rt {
	case "basic", "raid1":
		return minRem
	case "raid5":
		return minRem * uint64(len(p.Disks)-1)
	case "raid6":
		return minRem * uint64(len(p.Disks)-2)
	case "raid10":
		return minRem * uint64(len(p.Disks)/2)
	default:
		return 0
	}
}

func growLastGPTPartition(diskDev, partPath string, addBytes uint64) error {
	diskDev, partNum := partitionDiskAndNumber(partPath)
	if diskDev == "" || partNum < 3 {
		return fmt.Errorf("invalid partition %s", partPath)
	}
	nums, err := listGPTPartitionNumbers(diskDev)
	if err != nil || len(nums) == 0 || nums[len(nums)-1] != partNum {
		return fmt.Errorf("partition %s is not the last GPT partition on %s", partPath, diskDev)
	}
	partBase := filepath.Base(partPath)
	startRaw, err := os.ReadFile(filepath.Join("/sys/class/block", partBase, "start"))
	if err != nil {
		return fmt.Errorf("read start sector of %s: %w", partPath, err)
	}
	startSec, err := strconv.ParseUint(strings.TrimSpace(string(startRaw)), 10, 64)
	if err != nil || startSec == 0 {
		return fmt.Errorf("parse start sector of %s", partPath)
	}
	sizeRaw, err := os.ReadFile(filepath.Join("/sys/class/block", partBase, "size"))
	if err != nil {
		return fmt.Errorf("read size sectors of %s: %w", partPath, err)
	}
	curSec, err := strconv.ParseUint(strings.TrimSpace(string(sizeRaw)), 10, 64)
	if err != nil || curSec == 0 {
		return fmt.Errorf("parse size sectors of %s", partPath)
	}
	lbs := uint64(512)
	if lbsRaw, lerr := os.ReadFile(filepath.Join("/sys/class/block", filepath.Base(diskDev), "queue", "logical_block_size")); lerr == nil {
		if v, perr := strconv.ParseUint(strings.TrimSpace(string(lbsRaw)), 10, 64); perr == nil && v >= 512 {
			lbs = v
		}
	}
	addSec := alignDown(addBytes, SliceAlignBytes) / lbs
	endSec := startSec + curSec + addSec - 1
	label := fmt.Sprintf("PUQ-GROW-%d", partNum)
	if err := runCmd("", nil, "sgdisk",
		"-d", strconv.Itoa(partNum),
		"-n", fmt.Sprintf("%d:%d:%d", partNum, startSec, endSec),
		"-t", fmt.Sprintf("%d:FD00", partNum),
		"-c", fmt.Sprintf("%d:%s", partNum, label),
		diskDev,
	); err != nil {
		return err
	}
	_ = runCmd("", nil, "partx", "-u", diskDev)
	return nil
}

// ExpandPoolCapacity expands a healthy pool online to claim unallocated capacity gained
// after replacing smaller member drives with larger ones, and optionally expands its volume.
func (m *Manager) ExpandPoolCapacity(poolID string, autoExpandVolume bool) (*PoolRecord, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	pIdx := -1
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return nil, fmt.Errorf("pool %q not found", poolID)
	}
	pool := &cfg.Pools[pIdx]
	if busy, lbl := m.isPoolBusy(*pool); busy {
		return nil, fmt.Errorf("storage pool is busy (%s)", lbl)
	}

	sysInfo := system.CollectSystemInfo()
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	hSt, _, _, _, _, _, _, _ := evaluatePoolHealthViewWithUnassigned(*pool, sysInfo.Arrays, byDev, nil, cfg.DeactivatedDisks)
	if hSt != "healthy" {
		return nil, fmt.Errorf("storage pool must be healthy to expand capacity (current: %s)", hSt)
	}
	if computePoolExpandableBytes(*pool, byDev) < MinSliceBytes {
		return nil, errors.New("no expandable unallocated capacity available on pool drives")
	}

	releaseLVM, err := m.beginLVMOp(pool.VGName, "Expanding Pool Capacity")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	_ = os.MkdirAll(mdGrowBackupDir, 0o700)
	rt := strings.ToLower(strings.TrimSpace(pool.RAIDType))

	if rt == "puq-hr1" || rt == "puq-hr2" {
		usedByDisk := make(map[string]uint64, len(pool.Disks))
		for _, layer := range pool.Layers {
			for _, part := range layer.Partitions {
				if dd, _ := partitionDiskAndNumber(part); dd != "" {
					usedByDisk[dd] += layer.SliceBytes
				}
			}
		}
		remByDisk := make(map[string]uint64, len(pool.Disks))
		for _, dev := range pool.Disks {
			d := byDev[dev]
			avail := AvailableDataBytes(d.SizeBytes)
			if avail > usedByDisk[dev] {
				rem := alignDown(avail-usedByDisk[dev], SliceAlignBytes)
				if free, gErr := gptFreeBytes(dev, d.LogicalBlockSize); gErr == nil {
					const gptSlack = 8 * 1024 * 1024
					if free <= gptSlack {
						rem = 0
					} else if clamped := alignDown(free-gptSlack, SliceAlignBytes); clamped < rem {
						rem = clamped
					}
				}
				remByDisk[dev] = rem
			}
		}

		// Step 1: Grow existing layers where newer/larger member disks were missing.
		var reshapedMDs []string
		var backupFiles []string
		for li := range pool.Layers {
			layer := &pool.Layers[li]
			if layer.MDDev == "" || layer.SliceBytes == 0 {
				continue
			}
			layerDisks := make(map[string]bool, len(layer.Partitions))
			for _, part := range layer.Partitions {
				if dd, _ := partitionDiskAndNumber(part); dd != "" {
					layerDisks[dd] = true
				}
			}
			var addedParts []string
			for _, dev := range pool.Disks {
				if layerDisks[dev] || remByDisk[dev] < layer.SliceBytes {
					continue
				}
				partPath, err := appendGPTPartition(dev, layer.SliceBytes/(1024*1024), fmt.Sprintf("PUQ-%s-L%d", pool.ID, layer.Index))
				if err != nil {
					return nil, fmt.Errorf("partition %s for %s: %w", dev, layer.MDDev, err)
				}
				if err := runCmd("", nil, "mdadm", layer.MDDev, "--add", partPath); err != nil {
					return nil, fmt.Errorf("mdadm add %s to %s: %w", partPath, layer.MDDev, err)
				}
				addedParts = append(addedParts, partPath)
				remByDisk[dev] -= layer.SliceBytes
			}
			if len(addedParts) == 0 {
				continue
			}
			newCount := len(layer.Partitions) + len(addedParts)
			backupFile := filepath.Join(mdGrowBackupDir, fmt.Sprintf("grow-%s-%s.bak", pool.ID, filepath.Base(layer.MDDev)))
			_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=none")
			growArgs := []string{"--grow", layer.MDDev, fmt.Sprintf("--raid-devices=%d", newCount)}
			if layer.MDLevel == "raid1" && rt == "puq-hr1" && newCount >= 3 {
				growArgs = append(growArgs, "--level=5")
				layer.MDLevel = "raid5"
			}
			if layer.MDLevel == "raid5" || layer.MDLevel == "raid6" {
				growArgs = append(growArgs, "--backup-file="+backupFile)
				backupFiles = append(backupFiles, backupFile)
			}
			if err := runCmd("", nil, "mdadm", growArgs...); err != nil {
				_ = runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--bitmap=internal")
				return nil, fmt.Errorf("mdadm grow %s: %w", layer.MDDev, err)
			}
			layer.Partitions = append(layer.Partitions, addedParts...)
			reshapedMDs = append(reshapedMDs, layer.MDDev)
		}

		// Step 2: Plan any remaining tail capacity into new upper RAID layers.
		var tailCands []DiskCandidate
		for _, dev := range pool.Disks {
			rem := alignDown(remByDisk[dev], SliceAlignBytes)
			if rem >= MinSliceBytes {
				tailCands = append(tailCands, DiskCandidate{
					DevPath:   dev,
					SizeBytes: rem + SystemReserveBytes + gptTailSlack,
					MediaType: byDev[dev].MediaType,
				})
			}
		}
		var tailLayers []LayerPlan
		if subPlan, pErr := PlanPool(rt, tailCands); pErr == nil && len(subPlan.Layers) > 0 {
			tailLayers = subPlan.Layers
		}

		// Recalculate TotalUsableBytes for existing grown layers.
		var totalUsable uint64
		for _, l := range pool.Layers {
			cnt := len(l.Partitions)
			switch l.MDLevel {
			case "raid1":
				totalUsable += l.SliceBytes
			case "raid5":
				if cnt >= 2 {
					totalUsable += l.SliceBytes * uint64(cnt-1)
				}
			case "raid6":
				if cnt >= 3 {
					totalUsable += l.SliceBytes * uint64(cnt-2)
				}
			}
		}
		pool.TotalUsableBytes = totalUsable
		if err := m.saveConfig(cfg); err != nil {
			return nil, err
		}

		addTailLayers := func() error {
			if len(tailLayers) == 0 {
				if autoExpandVolume {
					if c2, cerr := m.loadConfig(); cerr == nil {
						if vid := m.singleVolumeIDLocked(c2, pool.ID); vid != "" {
							_ = m.ExpandVolume(vid, 0, true)
						}
					}
				}
				return nil
			}
			c2, cerr := m.loadConfig()
			if cerr != nil {
				return cerr
			}
			var targetP *PoolRecord
			for i := range c2.Pools {
				if c2.Pools[i].ID == pool.ID {
					targetP = &c2.Pools[i]
					break
				}
			}
			if targetP == nil {
				return fmt.Errorf("pool %s disappeared", pool.ID)
			}
			var tailCands []DiskCandidate
			for _, dev := range targetP.Disks {
				d := byDev[dev]
				free, gErr := gptFreeBytes(dev, d.LogicalBlockSize)
				if gErr != nil {
					continue
				}
				const gptTailMargin = 4 * 1024 * 1024
				if free <= gptTailMargin+MinSliceBytes {
					continue
				}
				safeRem := alignDown(free-gptTailMargin, SliceAlignBytes)
				usedOnDisk := uint64(0)
				for _, l := range targetP.Layers {
					for _, part := range l.Partitions {
						if dd, _ := partitionDiskAndNumber(part); dd == dev {
							usedOnDisk += l.SliceBytes
						}
					}
				}
				avail := AvailableDataBytes(d.SizeBytes)
				if avail <= usedOnDisk {
					continue
				}
				maxByAvail := alignDown(avail-usedOnDisk, SliceAlignBytes)
				if safeRem > maxByAvail {
					safeRem = maxByAvail
				}
				if safeRem >= MinSliceBytes {
					tailCands = append(tailCands, DiskCandidate{
						DevPath:   dev,
						SizeBytes: safeRem + SystemReserveBytes + gptTailSlack,
						MediaType: d.MediaType,
					})
				}
			}
			var rePlannedTail []LayerPlan
			if subPlan, pErr := PlanPool(rt, tailCands); pErr == nil && len(subPlan.Layers) > 0 {
				rePlannedTail = subPlan.Layers
			}
			if len(rePlannedTail) == 0 {
				if autoExpandVolume {
					if vid := m.singleVolumeIDLocked(c2, targetP.ID); vid != "" {
						_ = m.ExpandVolume(vid, 0, true)
					}
				}
				return nil
			}
			nextMD := nextFreeMDNumber()
			nextIdx := len(targetP.Layers) + 1
			var pvDevs []string
			var extraUsable uint64
			for _, lp := range rePlannedTail {
				sliceMiB := lp.SliceBytes / (1024 * 1024)
				parts := make([]string, 0, len(lp.Disks))
				for _, diskDev := range lp.Disks {
					partPath, err := appendGPTPartition(diskDev, sliceMiB, fmt.Sprintf("PUQ-%s-L%d", targetP.ID, nextIdx))
					if err != nil {
						return fmt.Errorf("partition %s: %w", diskDev, err)
					}
					parts = append(parts, partPath)
				}
				mdDev := fmt.Sprintf("/dev/md%d", nextMD)
				nextMD++
				mdName := fmt.Sprintf("%s_l%d", targetP.ID, nextIdx)
				isRedundant := len(parts) >= 2 && (lp.MDLevel == "raid1" || lp.MDLevel == "raid5" || lp.MDLevel == "raid6" || lp.MDLevel == "raid10")
				args := []string{
					"--create", mdDev,
					"--level=" + lp.MDLevel,
					fmt.Sprintf("--raid-devices=%d", len(parts)),
					"--metadata=1.2",
					"--homehost=puqnas",
					"--name=" + mdName,
				}
				if !isRedundant {
					args = append(args, "--assume-clean")
				}
				args = append(args, "--force", "--run")
				if isRedundant {
					args = append(args, "--bitmap=internal")
				}
				args = append(args, parts...)
				if err := runCmd("", nil, "mdadm", args...); err != nil {
					return fmt.Errorf("create MD layer %s: %w", mdDev, err)
				}
				pvDevs = append(pvDevs, mdDev)
				targetP.Layers = append(targetP.Layers, MDLayerRecord{
					Index:      nextIdx,
					MDDev:      mdDev,
					UUID:       inspectMDUUID(mdDev),
					MDLevel:    lp.MDLevel,
					SliceBytes: lp.SliceBytes,
					Partitions: parts,
				})
				extraUsable += lp.UsableBytes
				nextIdx++
			}
			for _, pv := range pvDevs {
				if err := runCmd("", noUdevEnv, "lvm", "pvcreate", "-ff", "-y", pv); err != nil {
					return fmt.Errorf("pvcreate %s: %w", pv, err)
				}
			}
			vgArgs := append([]string{"vgextend", targetP.VGName}, pvDevs...)
			if err := runCmd("", noUdevEnv, "lvm", vgArgs...); err != nil {
				return fmt.Errorf("vgextend %s: %w", targetP.VGName, err)
			}
			targetP.TotalUsableBytes += extraUsable
			if err := m.saveConfig(c2); err != nil {
				return err
			}
			if autoExpandVolume {
				if vid := m.singleVolumeIDLocked(c2, targetP.ID); vid != "" {
					_ = m.ExpandVolume(vid, 0, true)
				}
			}
			return nil
		}

		if len(reshapedMDs) > 0 {
			m.watchMDProgressAsync(pool.ID, pool.Name, "add_drive", "Expanding pool capacity", 1, 1, reshapedMDs, func() error {
				if err := m.finishMDGrowth(pool.ID, reshapedMDs, backupFiles, false); err != nil {
					return err
				}
				return addTailLayers()
			})
		} else {
			if err := addTailLayers(); err != nil {
				return nil, err
			}
			m.InvalidateOverviewCache()
		}
		cp := *pool
		return &cp, nil
	}

	// Single-layer standard RAID / Basic expansion.
	if len(pool.Layers) != 1 {
		return nil, errors.New("unsupported multi-layer non-HR pool for capacity expansion")
	}
	layer := &pool.Layers[0]
	var minRem uint64
	for i, dev := range pool.Disks {
		avail := AvailableDataBytes(byDev[dev].SizeBytes)
		if avail <= layer.SliceBytes {
			return nil, fmt.Errorf("drive %s has no additional space", dev)
		}
		rem := alignDown(avail-layer.SliceBytes, SliceAlignBytes)
		if i == 0 || rem < minRem {
			minRem = rem
		}
	}
	if minRem < MinSliceBytes {
		return nil, errors.New("additional space per drive is below minimum 256 MiB slice")
	}
	for _, part := range layer.Partitions {
		if err := growLastGPTPartition("", part, minRem); err != nil {
			return nil, err
		}
	}
	layer.SliceBytes += minRem
	switch rt {
	case "basic":
		pool.TotalUsableBytes = layer.SliceBytes
		if err := runCmd("", noUdevEnv, "lvm", "pvresize", layer.Partitions[0]); err != nil {
			return nil, fmt.Errorf("pvresize %s: %w", layer.Partitions[0], err)
		}
		if err := m.saveConfig(cfg); err != nil {
			return nil, err
		}
		if autoExpandVolume {
			if vid := m.singleVolumeIDLocked(cfg, pool.ID); vid != "" {
				_ = m.ExpandVolume(vid, 0, true)
			}
		}
	default:
		if err := runCmd("", nil, "mdadm", "--grow", layer.MDDev, "--size=max"); err != nil {
			return nil, fmt.Errorf("mdadm grow %s size=max: %w", layer.MDDev, err)
		}
		switch rt {
		case "raid1":
			pool.TotalUsableBytes = layer.SliceBytes
		case "raid5":
			pool.TotalUsableBytes = layer.SliceBytes * uint64(len(pool.Disks)-1)
		case "raid6":
			pool.TotalUsableBytes = layer.SliceBytes * uint64(len(pool.Disks)-2)
		case "raid10":
			pool.TotalUsableBytes = layer.SliceBytes * uint64(len(pool.Disks)/2)
		}
		if err := m.saveConfig(cfg); err != nil {
			return nil, err
		}
		m.watchMDProgressAsync(pool.ID, pool.Name, "add_drive", "Expanding pool capacity", 1, 1, []string{layer.MDDev}, func() error {
			return m.finishMDGrowth(pool.ID, []string{layer.MDDev}, nil, autoExpandVolume)
		})
	}
	m.InvalidateOverviewCache()
	cp := *pool
	return &cp, nil
}
