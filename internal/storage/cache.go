// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/system"
)

// SSDCacheRecord persists one SSD cache attached to a volume.
type SSDCacheRecord struct {
	ID             string   `json:"id"`
	PoolID         string   `json:"pool_id"`
	VolumeID       string   `json:"volume_id"`
	VGName         string   `json:"vg_name"`
	OriginLV       string   `json:"origin_lv"`
	CacheVolName   string   `json:"cachevol_name"`
	Mode           string   `json:"mode"`
	RAIDType       string   `json:"raid_type"`
	Disks          []string `json:"disks"`
	DiskIDs        []string `json:"disk_ids"`
	Partitions     []string `json:"partitions"`
	ExpectedDisks  int      `json:"expected_disks,omitempty"`
	SizeBytes      uint64   `json:"size_bytes"`
	ChunkSizeBytes uint64   `json:"chunk_size_bytes,omitempty"`
	CreatedAt      string   `json:"created_at"`
}

// SSDCacheStatus enriches a cache record with live LVM cache telemetry.
type SSDCacheStatus struct {
	SSDCacheRecord
	Status             string         `json:"status"`
	HitRate            float64        `json:"hit_rate"`
	Dirty              uint64         `json:"dirty_blocks,omitempty"`
	Used               uint64         `json:"used_blocks,omitempty"`
	Total              uint64         `json:"total_blocks,omitempty"`
	MissingSlots       int            `json:"missing_slots,omitempty"`
	RequiredSpareBytes uint64         `json:"required_spare_bytes"`
	SupportsHotSpare   bool           `json:"supports_hot_spare"`
	State              string         `json:"state,omitempty"`
	ActiveJob          *PoolJobStatus `json:"active_job,omitempty"`
	Message            string         `json:"message,omitempty"`
}

// SSDCacheRequest creates a Read-Only (writethrough) or Read-Write (writeback) SSD cache.
type SSDCacheRequest struct {
	VolumeID    string   `json:"volume_id"`
	Mode        string   `json:"mode"`
	RAIDType    string   `json:"raid_type"`
	Disks       []string `json:"disks"`
	SizeGiB     int      `json:"size_gib"`
	ConfirmRisk bool     `json:"confirm_risk"`
}

// SSDCacheAdvisor is the advisor recommendation returned by POST /api/v1/storage/cache/advisor.
type SSDCacheAdvisor struct {
	VolumeID           string `json:"volume_id"`
	VolumeName         string `json:"volume_name"`
	AvailableBytes     uint64 `json:"available_bytes"`
	RecommendedBytes   uint64 `json:"recommended_bytes"`
	RecommendedMode    string `json:"recommended_mode"`
	RecommendedRAID    string `json:"recommended_raid,omitempty"`
	ExpectedHitRatePct int    `json:"expected_hit_rate_pct,omitempty"`
	Confidence         string `json:"confidence,omitempty"`
	SampleHours        int    `json:"sample_hours,omitempty"`
	Status             string `json:"status,omitempty"`
	Message            string `json:"message"`
}

func normalizeSSDCacheMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "readonly", "read-only", "ro", "writethrough":
		return "readonly"
	case "readwrite", "read-write", "rw", "writeback":
		return "readwrite"
	default:
		return ""
	}
}

func cacheRecordUsesDisk(rec SSDCacheRecord, devPath, diskID string) bool {
	for _, disk := range rec.Disks {
		if disk == devPath {
			return true
		}
	}
	if diskID != "" {
		canon := canonicalHotSpareDiskID(diskID)
		for _, id := range rec.DiskIDs {
			if id != "" && (id == diskID || canonicalHotSpareDiskID(id) == canon) {
				return true
			}
		}
	}
	return false
}

func cacheForDisk(cfg PoolsConfig, devPath, diskID string) *SSDCacheRecord {
	for i := range cfg.Caches {
		if cacheRecordUsesDisk(cfg.Caches[i], devPath, diskID) {
			return &cfg.Caches[i]
		}
	}
	return nil
}

func cacheUsesDisk(cfg PoolsConfig, devPath string) bool {
	return cacheForDisk(cfg, devPath, "") != nil
}

func cachePerDiskMiB(totalMiB uint64, mode, raidType string, diskCount int) uint64 {
	if diskCount < 1 {
		diskCount = 1
	}
	dataStripes := diskCount
	if mode == "readwrite" {
		switch raidType {
		case "raid1":
			dataStripes = 1
		case "raid5":
			dataStripes = diskCount - 1
		case "raid6":
			dataStripes = diskCount - 2
		case "raid10":
			dataStripes = diskCount / 2
		}
	}
	if dataStripes < 1 {
		dataStripes = 1
	}
	perDiskDataMiB := (totalMiB + uint64(dataStripes) - 1) / uint64(dataStripes)
	perDiskDataMiB = ((perDiskDataMiB + 3) / 4) * 4
	return perDiskDataMiB + 64
}

func cacheExpectedDiskCount(rec SSDCacheRecord) int {
	expected := rec.ExpectedDisks
	if expected < len(rec.Disks) {
		expected = len(rec.Disks)
	}
	if min := minCacheRAIDDisks(rec.RAIDType); expected < min {
		expected = min
	}
	if expected < 1 {
		expected = 1
	}
	return expected
}

func cacheSupportsHotSpare(rec SSDCacheRecord) bool {
	rt := strings.ToLower(strings.TrimSpace(rec.RAIDType))
	mode := normalizeSSDCacheMode(rec.Mode)
	if rt == "raid0" || mode == "readonly" {
		return false
	}
	return true
}

func requiredCacheSpareBytes(rec SSDCacheRecord) uint64 {
	if rec.SizeBytes == 0 {
		return 0
	}
	mode := normalizeSSDCacheMode(rec.Mode)
	if mode == "" {
		mode = "readwrite"
	}
	raidType := strings.ToLower(strings.TrimSpace(rec.RAIDType))
	if raidType == "" {
		raidType = "raid1"
	}
	totalMiB := (rec.SizeBytes + 1024*1024 - 1) / (1024 * 1024)
	perDiskMiB := cachePerDiskMiB(totalMiB, mode, raidType, cacheExpectedDiskCount(rec))
	return perDiskMiB * 1024 * 1024
}

func cleanupOrphanCacheAndBenchPartitions(cfg PoolsConfig, diskDev string) {
	if diskDev == "" || poolForDisk(cfg, diskDev) != nil || cacheForDisk(cfg, diskDev, "") != nil {
		return
	}
	activeVGs := make(map[string]bool, len(cfg.Pools))
	for _, p := range cfg.Pools {
		if p.VGName != "" {
			activeVGs[p.VGName] = true
		}
	}
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	out, err := runCmdOutput("sgdisk", "-p", diskDev)
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "PUQNAS-CACHE") && !strings.Contains(line, "PUQNAS-BENCH") {
			continue
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		num, err := strconv.Atoi(fields[0])
		if err != nil || num < 3 {
			continue
		}
		part := boot.PartitionPath(diskDev, num)
		if vgOut, vgErr := runCmdOutput("lvm", "pvs", "--noheadings", "-o", "vg_name", part); vgErr == nil {
			pvVG := strings.TrimSpace(vgOut)
			if pvVG != "" {
				if !activeVGs[pvVG] {
					_ = runCmd("", noUdevEnv, "lvm", "vgchange", "-an", pvVG)
					_ = runCmd("", noUdevEnv, "lvm", "vgremove", "-ff", "-y", pvVG)
				} else {
					_ = runCmd("", noUdevEnv, "lvm", "vgreduce", pvVG, part)
				}
			}
		}
		_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
		_ = runCmd("", nil, "wipefs", "-a", part)
		_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), diskDev)
		_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), diskDev)
	}
}

func cleanupStaleCachePartitions(vgName, diskDev string) {
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	out, err := runCmdOutput("sgdisk", "-p", diskDev)
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "PUQNAS-CACHE") {
			continue
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		num, err := strconv.Atoi(fields[0])
		if err != nil || num < 3 {
			continue
		}
		part := boot.PartitionPath(diskDev, num)
		if vgName != "" {
			_ = runCmd("", noUdevEnv, "lvm", "vgreduce", vgName, part)
		}
		_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
		_ = runCmd("", nil, "wipefs", "-a", part)
		_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), diskDev)
		_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), diskDev)
	}
}

func (m *Manager) requireFreeSSD(name string) (*system.DiskInfo, PoolsConfig, error) {
	disk, cfg, err := m.requireFreeDrive(name)
	if err != nil {
		return nil, PoolsConfig{}, err
	}
	if mediaClass(disk.MediaType) != "FLASH" {
		return nil, PoolsConfig{}, fmt.Errorf("drive %s is not a Flash/SSD/NVMe device", disk.DevPath)
	}
	return disk, cfg, nil
}

func computeSSDCacheChunkSizeKiB(sizeBytes uint64) (uint64, error) {
	if sizeBytes == 0 {
		return 0, errors.New("cache size must be greater than zero")
	}
	const maxCacheChunks uint64 = 950_000
	const maxChunkKiB uint64 = 1024 * 1024 // 1 GiB dm-cache limit
	chunkKiB := uint64(64)
	for {
		chunkBytes := chunkKiB * 1024
		chunks := (sizeBytes + chunkBytes - 1) / chunkBytes
		if chunks <= maxCacheChunks {
			return chunkKiB, nil
		}
		if chunkKiB >= maxChunkKiB {
			return 0, fmt.Errorf("cache size %.1f GiB exceeds maximum dm-cache chunk limit", float64(sizeBytes)/(1024*1024*1024))
		}
		chunkKiB *= 2
	}
}

func (m *Manager) watchNewCacheSyncAsync(rec SSDCacheRecord) {
	time.Sleep(1500 * time.Millisecond)
	cfg, err := m.loadConfig()
	if err != nil {
		return
	}
	found := false
	for _, c := range cfg.Caches {
		if c.ID == rec.ID {
			found = true
			break
		}
	}
	if !found {
		return
	}
	waitCacheSyncComplete(rec, 25*time.Minute, nil)
	m.InvalidateSSDCacheTelemetry()
	m.InvalidateOverviewCache()
	m.emitChange("ssd_cache_synced", "info", "", "")
}

func (m *Manager) CreateSSDCache(req SSDCacheRequest) (*SSDCacheStatus, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	mode := normalizeSSDCacheMode(req.Mode)
	if mode == "" {
		return nil, errors.New("cache mode must be readonly or readwrite")
	}
	if req.SizeGiB < 1 || req.SizeGiB > 1000 {
		return nil, errors.New("cache size must be between 1 and 1000 GiB")
	}
	if len(req.Disks) == 0 {
		return nil, errors.New("select at least one free SSD")
	}
	raidType := strings.ToLower(strings.TrimSpace(req.RAIDType))
	if raidType == "" {
		if mode == "readwrite" {
			raidType = "raid1"
		} else {
			raidType = "raid0"
		}
	}
	requiredDisks := 1
	if mode == "readonly" {
		if raidType != "raid0" {
			return nil, errors.New("read-only SSD cache supports RAID 0 only")
		}
	} else {
		if !req.ConfirmRisk {
			return nil, errors.New("confirm the read-write cache data-loss risk")
		}
		minDisks := map[string]int{"raid1": 2, "raid5": 3, "raid6": 4, "raid10": 4}
		reqCount, ok := minDisks[raidType]
		if !ok {
			return nil, errors.New("read-write SSD cache supports RAID 1, 5, 6 or 10")
		}
		requiredDisks = reqCount
	}

	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == req.VolumeID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", req.VolumeID)
	}
	for _, existing := range cfg.Caches {
		if existing.VolumeID == req.VolumeID {
			return nil, errors.New("this volume already has an SSD cache")
		}
	}
	var pool *PoolRecord
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == vol.PoolID {
			pool = &cfg.Pools[i]
			break
		}
	}
	if pool == nil {
		return nil, fmt.Errorf("pool %q not found", vol.PoolID)
	}

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	seen := make(map[string]bool, len(req.Disks))
	disks := make([]*system.DiskInfo, 0, len(req.Disks))
	for _, name := range req.Disks {
		disk, cfgForDisk, err := m.requireFreeSSD(name)
		if err != nil {
			return nil, err
		}
		if seen[disk.DevPath] {
			continue
		}
		seen[disk.DevPath] = true
		if !md0Members[disk.Name] {
			return nil, fmt.Errorf("drive %s is not initialized; initialize its 12 GiB system RAID first", disk.DevPath)
		}
		if c := cacheForDisk(cfgForDisk, disk.DevPath, disk.DiskUUID); c != nil {
			return nil, fmt.Errorf("drive %s is already used by another SSD cache", disk.DevPath)
		}
		disks = append(disks, disk)
	}
	if len(disks) == 0 {
		return nil, errors.New("no unique SSD disks selected")
	}
	if mode == "readwrite" {
		if len(disks) < requiredDisks {
			return nil, fmt.Errorf("%s cache requires at least %d unique SSDs", raidType, requiredDisks)
		}
		if raidType == "raid10" && len(disks)%2 != 0 {
			return nil, fmt.Errorf("RAID 10 SSD cache requires an even number of SSDs (at least 4), got %d", len(disks))
		}
	}

	sizeBytes := uint64(req.SizeGiB) * 1024 * 1024 * 1024
	chunkKiB, err := computeSSDCacheChunkSizeKiB(sizeBytes)
	if err != nil {
		return nil, err
	}

	// Clean up stale cache/bench partitions before inspecting free space on each selected SSD.
	releaseLVM, err := m.beginLVMOp(pool.VGName, "Creating SSD Cache")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()

	for _, disk := range disks {
		cleanupOrphanCacheAndBenchPartitions(cfg, disk.DevPath)
		cleanupStaleCachePartitions(pool.VGName, disk.DevPath)
	}

	id := shortRandomID("cache-")
	cacheVolName := "cachevol_" + id
	cacheSizeMiB := uint64(req.SizeGiB) * 1024
	perDiskMiB := cachePerDiskMiB(cacheSizeMiB, mode, raidType, len(disks))
	perDiskBytes := perDiskMiB * 1024 * 1024
	for _, disk := range disks {
		free, err := gptFreeBytes(disk.DevPath, disk.LogicalBlockSize)
		if err != nil {
			return nil, fmt.Errorf("inspect free space on %s: %w", disk.DevPath, err)
		}
		usableFree := free
		if avail := AvailableDataBytes(disk.SizeBytes); avail > 0 && avail < usableFree {
			usableFree = avail
		}
		if usableFree < perDiskBytes {
			return nil, fmt.Errorf("requested %d GiB cache (%.1f GiB per disk) does not fit on %s: usable space is %.1f GiB", req.SizeGiB, float64(perDiskBytes)/(1024*1024*1024), disk.DevPath, float64(usableFree)/(1024*1024*1024))
		}
	}
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")

	// Create one data partition on each SSD, add them to the pool VG, and
	// allocate a cachevol. A single SSD is a linear/RAID0 cachevol; several
	// SSDs are striped to behave as RAID0.
	createdParts := make([]string, 0, len(disks))
	createdPVs := make([]string, 0, len(disks))
	vgextended := false
	cleanup := func() {
		for _, part := range createdPVs {
			if vgextended {
				_ = runCmd("", noUdevEnv, "lvm", "vgreduce", pool.VGName, part)
			}
			_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
		}
		for _, part := range createdParts {
			disk, num := partitionDiskAndNumber(part)
			if disk != "" && num >= 3 {
				_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), disk)
				_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), disk)
			}
		}
	}
	for _, disk := range disks {
		part, err := appendGPTPartition(disk.DevPath, perDiskMiB, cachePartitionLabel(id))
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("create cache partition on %s: %w", disk.DevPath, err)
		}
		if err := runCmd("", noUdevEnv, "lvm", "pvcreate", "-y", part); err != nil {
			createdParts = append(createdParts, part)
			cleanup()
			return nil, fmt.Errorf("pvcreate %s: %w", part, err)
		}
		createdParts = append(createdParts, part)
		createdPVs = append(createdPVs, part)
	}
	vgextendArgs := append([]string{"vgextend", pool.VGName}, createdPVs...)
	if err := runCmd("", noUdevEnv, "lvm", vgextendArgs...); err != nil {
		cleanup()
		return nil, fmt.Errorf("vgextend %s: %w", pool.VGName, err)
	}
	vgextended = true

	lvcreateArgs := []string{"lvcreate", "-y"}
	if mode == "readonly" {
		if len(createdPVs) > 1 {
			lvcreateArgs = append(lvcreateArgs, "-i", strconv.Itoa(len(createdPVs)), "-I", "128k")
		}
	} else {
		switch raidType {
		case "raid1":
			lvcreateArgs = append(lvcreateArgs, "--type", "raid1", "-m", "1")
		case "raid5":
			lvcreateArgs = append(lvcreateArgs, "--type", "raid5", "-i", strconv.Itoa(len(createdPVs)-1))
		case "raid6":
			lvcreateArgs = append(lvcreateArgs, "--type", "raid6", "-i", strconv.Itoa(len(createdPVs)-2))
		case "raid10":
			lvcreateArgs = append(lvcreateArgs, "--type", "raid10", "-m", "1", "-i", strconv.Itoa(len(createdPVs)/2))
		}
	}
	lvcreateArgs = append(lvcreateArgs, "-L", fmt.Sprintf("%dM", cacheSizeMiB), "-n", cacheVolName, pool.VGName)
	lvcreateArgs = append(lvcreateArgs, createdPVs...)
	if err := runCmd("", noUdevEnv, "lvm", lvcreateArgs...); err != nil {
		cleanup()
		return nil, fmt.Errorf("lvcreate cachevol: %w", err)
	}
	cacheVolPath := filepath.Join("/dev", pool.VGName, cacheVolName)
	cacheMode := "writethrough"
	if mode == "readwrite" {
		cacheMode = "writeback"
	}
	if err := runCmd("", noUdevEnv, "lvm", "lvconvert", "-y", "--type", "cache", "--cachevol", cacheVolPath, "--cachemode", cacheMode, "--cachepolicy", "smq", "--chunksize", fmt.Sprintf("%dk", chunkKiB), vol.LVPath); err != nil {
		_ = runCmd("", noUdevEnv, "lvm", "lvremove", "-f", "-y", cacheVolPath)
		cleanup()
		return nil, fmt.Errorf("attach SSD cache: %w", err)
	}

	rec := SSDCacheRecord{
		ID:             id,
		PoolID:         pool.ID,
		VolumeID:       vol.ID,
		VGName:         pool.VGName,
		OriginLV:       vol.LVPath,
		CacheVolName:   cacheVolName,
		Mode:           mode,
		RAIDType:       raidType,
		Disks:          make([]string, 0, len(disks)),
		DiskIDs:        make([]string, 0, len(disks)),
		Partitions:     append([]string(nil), createdParts...),
		ExpectedDisks:  len(disks),
		SizeBytes:      sizeBytes,
		ChunkSizeBytes: chunkKiB * 1024,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	for _, disk := range disks {
		rec.Disks = append(rec.Disks, disk.DevPath)
		if disk.DiskUUID != "" {
			rec.DiskIDs = append(rec.DiskIDs, canonicalHotSpareDiskID(disk.DiskUUID))
		}
	}
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		for _, existing := range latest.Caches {
			if existing.VolumeID == req.VolumeID {
				return errors.New("this volume already has an SSD cache")
			}
		}
		latest.Caches = append(latest.Caches, rec)
		return nil
	}); err != nil {
		if err := runCmd("", noUdevEnv, "lvm", "lvconvert", "-y", "--uncache", vol.LVPath); err != nil {
			log.Printf("storage-cache: rollback lvconvert --uncache failed for %s: %v", vol.LVPath, err)
		}
		if err := runCmd("", noUdevEnv, "lvm", "lvremove", "-f", "-y", cacheVolPath); err != nil {
			log.Printf("storage-cache: rollback lvremove failed for %s: %v", cacheVolPath, err)
		}
		cleanup()
		return nil, err
	}
	releaseLVM()
	st := m.cacheStatus(rec)
	m.lvmCacheMu.Lock()
	if m.ssdCacheTelemetry == nil {
		m.ssdCacheTelemetry = make(map[string]ssdCacheTelemetryEntry)
	}
	m.ssdCacheTelemetry[rec.ID] = ssdCacheTelemetryEntry{status: *st, updatedAt: time.Now()}
	m.lvmCacheMu.Unlock()
	m.InvalidateOverviewCache()
	if mode == "readwrite" {
		go m.watchNewCacheSyncAsync(rec)
	}
	return st, nil
}

func normalizeLVMDevice(raw string) string {
	dev := strings.TrimSpace(strings.Trim(raw, "[]"))
	if idx := strings.Index(dev, "("); idx >= 0 {
		dev = dev[:idx]
	}
	if dev == "" {
		return ""
	}
	if !strings.HasPrefix(dev, "/dev/") {
		dev = "/dev/" + dev
	}
	return dev
}

func parseLiveCacheLVDevices(out string) map[string][]string {
	lvDevices := make(map[string][]string)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 2 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
		rawParts := strings.FieldsFunc(fields[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
		if len(rawParts) > 0 {
			lvDevices[name] = append(lvDevices[name], rawParts...)
		}
	}
	return lvDevices
}

func liveCachePartitions(rec SSDCacheRecord) []string {
	out, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,devices", rec.VGName)
	if err != nil {
		return nil
	}
	return resolveLiveCachePartitionsFromLVS(out, rec.CacheVolName)
}

func resolveLiveCachePartitionsFromLVS(out, cacheVolName string) []string {
	lvDevices := parseLiveCacheLVDevices(out)
	if len(lvDevices) == 0 {
		return nil
	}
	var resolve func(name string, seen map[string]bool) []string
	resolve = func(name string, seen map[string]bool) []string {
		if seen[name] {
			return nil
		}
		seen[name] = true
		var parts []string
		for _, raw := range lvDevices[name] {
			clean := strings.Trim(strings.TrimSpace(strings.Trim(raw, "[]")), " ")
			if idx := strings.Index(clean, "("); idx >= 0 {
				clean = clean[:idx]
			}
			if _, isLV := lvDevices[clean]; isLV {
				parts = append(parts, resolve(clean, seen)...)
				continue
			}
			dev := normalizeLVMDevice(raw)
			if dev != "" && !strings.Contains(strings.ToLower(dev), "unknown") {
				parts = append(parts, dev)
			}
		}
		return parts
	}
	name := ""
	for _, cand := range []string{cacheVolName, cacheVolName + "_cvol"} {
		if _, ok := lvDevices[cand]; ok {
			name = cand
			break
		}
	}
	if name == "" {
		keys := make([]string, 0, len(lvDevices))
		for lv := range lvDevices {
			keys = append(keys, lv)
		}
		sort.Strings(keys)
		for _, lv := range keys {
			if strings.Contains(lv, cacheVolName) && !strings.Contains(lv, "_rimage_") && !strings.Contains(lv, "_rmeta_") {
				name = lv
				break
			}
		}
	}
	if name == "" {
		return nil
	}
	parts := mergeUniqueStrings(resolve(name, make(map[string]bool)))
	if len(parts) == 0 {
		return nil
	}
	return parts
}

func cacheDisksFromPartitions(parts []string) []string {
	disks := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		disk, _ := partitionDiskAndNumber(part)
		if disk == "" || seen[disk] {
			continue
		}
		seen[disk] = true
		disks = append(disks, disk)
	}
	sort.Strings(disks)
	return disks
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
		if seen[s] < 0 {
			return false
		}
	}
	return true
}

func minCacheRAIDDisks(raidType string) int {
	switch strings.ToLower(strings.TrimSpace(raidType)) {
	case "raid1":
		return 2
	case "raid5":
		return 3
	case "raid6", "raid10":
		return 4
	default:
		return 1
	}
}

func cachePartitionLabel(cacheID string) string {
	suffix := strings.TrimPrefix(cacheID, "cache-")
	label := "PUQNAS-CACHE-" + suffix
	if len(label) > 36 {
		label = label[:36]
	}
	return label
}

func scanCachePartitionLabels(disks []system.DiskInfo, label string) []string {
	var parts []string
	for _, d := range disks {
		if d.IsBootUSB || d.ReadOnly || d.DevPath == "" {
			continue
		}
		for gotLabel, gotParts := range readGPTLabeledPartitions(d.DevPath) {
			if gotLabel != label {
				continue
			}
			parts = append(parts, gotParts...)
		}
	}
	sort.Strings(parts)
	return parts
}

func mergeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, list := range lists {
		for _, s := range list {
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func selectAuthoritativeCachePartitions(live, exact, legacy []string, cacheCount int) []string {
	if len(live) > 0 {
		return live
	}
	if cacheCount == 1 {
		if merged := mergeUniqueStrings(exact, legacy); len(merged) > 0 {
			return merged
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return nil
}

func cachePartitionsForRecord(rec SSDCacheRecord, disks []system.DiskInfo, cacheCount int) []string {
	live := liveCachePartitions(rec)
	if len(live) > 0 {
		return live
	}
	exact := scanCachePartitionLabels(disks, cachePartitionLabel(rec.ID))
	var legacy []string
	if cacheCount == 1 {
		legacy = scanCachePartitionLabels(disks, "PUQNAS-CACHE")
	}
	return selectAuthoritativeCachePartitions(nil, exact, legacy, cacheCount)
}

func (m *Manager) isCacheMutationActive() bool {
	if m == nil {
		return false
	}
	if locked, _ := m.lvmLockState(); locked {
		return true
	}
	m.autoReplaceMu.Lock()
	autoBusy := m.autoReplaceRunning
	m.autoReplaceMu.Unlock()
	if autoBusy {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, job := range m.jobs {
		if strings.HasPrefix(k, "cache:") && job != nil && job.Busy {
			return true
		}
	}
	return false
}

func cacheVolExistsInVG(vgName, cacheVolName string) bool {
	if vgName == "" || cacheVolName == "" {
		return false
	}
	out, err := runCmdOutputTimeout(4*time.Second, "lvm", "lvs", "--all", "--noheadings", "-o", "lv_name", vgName)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		name := strings.Trim(strings.TrimSpace(line), "[]")
		if name == cacheVolName || name == cacheVolName+"_cvol" || strings.HasPrefix(name, cacheVolName+"_") {
			return true
		}
	}
	return false
}

// reconcileCacheDevices rebinds cache display/removal paths from GPT cache
// partition labels (with LVM device fallback), so /dev/sdX letter shifts and
// disk hotplug renumbering do not corrupt the UI or removal.
func (m *Manager) reconcileCacheDevices(cfg *PoolsConfig, disks []system.DiskInfo) bool {
	if cfg == nil || len(cfg.Caches) == 0 {
		return false
	}
	byDev := make(map[string]system.DiskInfo, len(disks))
	for _, d := range disks {
		byDev[d.DevPath] = d
	}
	changed := false
	for i := range cfg.Caches {
		if cfg.Caches[i].ExpectedDisks == 0 {
			expected := len(cfg.Caches[i].Disks)
			if min := minCacheRAIDDisks(cfg.Caches[i].RAIDType); min > expected {
				expected = min
			}
			cfg.Caches[i].ExpectedDisks = expected
			changed = true
		}
		parts := cachePartitionsForRecord(cfg.Caches[i], disks, len(cfg.Caches))
		if len(parts) > 0 {
			filteredParts := make([]string, 0, len(parts))
			for _, part := range parts {
				dPath, _ := partitionDiskAndNumber(part)
				if d, ok := byDev[dPath]; ok {
					if _, deact := isDiskDeactivated(*cfg, d); deact {
						continue
					}
				}
				filteredParts = append(filteredParts, part)
			}
			parts = filteredParts
		}
		if len(parts) == 0 {
			if len(cfg.Caches[i].Disks) > 0 || len(cfg.Caches[i].Partitions) > 0 || len(cfg.Caches[i].DiskIDs) > 0 ||
				cfg.Caches[i].Disks == nil || cfg.Caches[i].Partitions == nil {
				changed = true
			}
			cfg.Caches[i].Disks = []string{}
			cfg.Caches[i].Partitions = []string{}
			cfg.Caches[i].DiskIDs = []string{}
			continue
		}
		disksForCache := cacheDisksFromPartitions(parts)
		if !sameStringSet(parts, cfg.Caches[i].Partitions) {
			cfg.Caches[i].Partitions = parts
			changed = true
		}
		if !sameStringSet(disksForCache, cfg.Caches[i].Disks) {
			cfg.Caches[i].Disks = disksForCache
			changed = true
		}
		ids := make([]string, 0, len(disksForCache))
		for _, dev := range disksForCache {
			if d, ok := byDev[dev]; ok && d.DiskUUID != "" {
				ids = append(ids, canonicalHotSpareDiskID(d.DiskUUID))
			}
		}
		if len(ids) > 0 && !sameStringSet(ids, cfg.Caches[i].DiskIDs) {
			cfg.Caches[i].DiskIDs = ids
			changed = true
		}
	}
	return changed
}

func (m *Manager) cacheJob(cacheID string) *PoolJobStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.jobs["cache:"+cacheID]
	if !ok || cur == nil || !cur.Busy {
		return nil
	}
	cp := *cur
	return &cp
}

func (m *Manager) setCacheJob(cacheID string, job *PoolJobStatus) {
	m.setPoolJob("cache:"+cacheID, job)
	if job == nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	status := "running"
	pct := int(job.Percent)
	finishedAt := ""
	if !job.Busy {
		status = "completed"
		pct = 100
		finishedAt = now
	}
	m.UpdateStorageTask("cache", cacheID, job.Label, pct)
	jobs.MirrorJob(jobs.Job{
		ID:         "storage-cache-op-" + cacheID,
		Zone:       jobs.ZoneStorage,
		Title:      "SSD Cache " + job.Operation + " (" + cacheID + ")",
		Phase:      job.Label,
		Type:       "storage_cache_" + job.Operation,
		Service:    "storage",
		Target:     cacheID,
		Status:     status,
		Progress:   pct,
		UpdatedAt:  now,
		FinishedAt: finishedAt,
	})
}

func (m *Manager) finishCacheJob(cacheID, op, phase string, err error) {
	m.setPoolJob("cache:"+cacheID, nil)
	now := time.Now().UTC().Format(time.RFC3339)
	status := jobs.StatusCompleted
	pct := 100
	errMsg := ""
	if err != nil {
		status = jobs.StatusFailed
		pct = 0
		errMsg = err.Error()
		phase = "Failed: " + errMsg
		m.FailStorageTask("cache", cacheID, err)
	} else {
		if phase == "" {
			phase = "Completed"
		}
		m.CompleteStorageTask("cache", cacheID, phase)
	}
	jobs.MirrorJob(jobs.Job{
		ID:         "storage-cache-op-" + cacheID,
		Zone:       jobs.ZoneStorage,
		Title:      "SSD Cache " + op + " (" + cacheID + ")",
		Phase:      phase,
		Type:       "storage_cache_" + op,
		Service:    "storage",
		Target:     cacheID,
		Status:     status,
		Progress:   pct,
		Error:      errMsg,
		FinishedAt: now,
		UpdatedAt:  now,
	})
}

func (m *Manager) updateCacheJobPercent(cacheID string, percent float64) {
	var op, label string
	m.mu.Lock()
	if cur := m.jobs["cache:"+cacheID]; cur != nil && cur.Busy {
		cp := *cur
		cp.Percent = percent
		m.jobs["cache:"+cacheID] = &cp
		op = cp.Operation
		label = cp.Label
	}
	m.mu.Unlock()
	if op != "" {
		m.UpdateStorageTask("cache", cacheID, label, int(percent))
		jobs.MirrorJob(jobs.Job{
			ID:       "storage-cache-op-" + cacheID,
			Zone:     jobs.ZoneStorage,
			Title:    "SSD Cache " + op + " (" + cacheID + ")",
			Phase:    label,
			Type:     "storage_cache_" + op,
			Service:  "storage",
			Target:   cacheID,
			Status:   jobs.StatusRunning,
			Progress: int(percent),
		})
	}
}

func (m *Manager) finalizeCacheStatus(st *SSDCacheStatus) *SSDCacheStatus {
	return m.finalizeCacheStatusWithJob(st, m.cacheJob(st.ID))
}

func (m *Manager) finalizeCacheStatusWithJob(st *SSDCacheStatus, job *PoolJobStatus) *SSDCacheStatus {
	if job != nil && job.Busy {
		cp := *job
		st.ActiveJob = &cp
		if job.Operation == "repair" {
			st.Status = "Degraded"
		}
	}
	if st.MissingSlots > 0 && st.Status == "Healthy" {
		st.Status = "Degraded"
	}
	if st.MissingSlots > 0 {
		missingMsg := fmt.Sprintf("%d SSD slot(s) missing; cache RAID is degraded.", st.MissingSlots)
		if st.Message == "" {
			st.Message = missingMsg
		} else if !strings.Contains(st.Message, missingMsg) {
			st.Message += "; " + missingMsg
		}
	}
	if st.ChunkSizeBytes == 0 {
		st.ChunkSizeBytes = 64 * 1024
	}
	if st.Disks == nil {
		st.Disks = []string{}
	}
	if st.DiskIDs == nil {
		st.DiskIDs = []string{}
	}
	if st.Partitions == nil {
		st.Partitions = []string{}
	}
	if st.State == "" {
		if state := jobDisplayState(st.ActiveJob); state != "" {
			st.State = state
		} else if st.Status == "Healthy" || st.Status == "Saving cached data" || st.Status == "Locked" {
			st.State = StateHealthy
		} else if st.Status == "Resyncing" {
			st.State = StateSyncing
		} else if st.Status == "Busy" && st.MissingSlots == 0 {
			st.State = StateSynchronizing
		} else {
			st.State = StateDegraded
		}
	}
	return st
}

func cacheRepairPercent(rec SSDCacheRecord) (float64, bool) {
	out, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,sync_percent", rec.VGName)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 2 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
		if !strings.Contains(name, rec.CacheVolName) {
			continue
		}
		if strings.Contains(name, "_rimage_") || strings.Contains(name, "_rmeta_") {
			continue
		}
		raw := strings.TrimSuffix(strings.TrimSpace(fields[1]), "%")
		if raw == "" {
			continue
		}
		pct, err := strconv.ParseFloat(raw, 64)
		if err != nil || pct <= 0 || pct >= 100 {
			continue
		}
		return pct, true
	}
	return 0, false
}

func waitCacheSyncComplete(rec SSDCacheRecord, timeout time.Duration, onProgress func(float64)) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,lv_attr,lv_health_status,sync_percent", rec.VGName)
		if err != nil {
			return
		}
		var sawCacheLV bool
		var syncing bool
		var degraded bool
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Split(line, "|")
			if len(fields) < 4 {
				continue
			}
			name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
			if !strings.Contains(name, rec.CacheVolName) || strings.Contains(name, "_rimage_") || strings.Contains(name, "_rmeta_") {
				continue
			}
			sawCacheLV = true
			attr := strings.TrimSpace(fields[1])
			health := strings.ToLower(strings.TrimSpace(fields[2]))
			if (len(attr) >= 9 && attr[8] == 'p') || (health != "" && health != "healthy") {
				degraded = true
			}
			rawPct := strings.TrimSuffix(strings.TrimSpace(fields[3]), "%")
			if rawPct != "" {
				if pct, pErr := strconv.ParseFloat(rawPct, 64); pErr == nil {
					if onProgress != nil && pct > 0 && pct <= 100 {
						onProgress(pct)
					}
					if pct < 100 {
						syncing = true
					}
				}
			}
		}
		if !sawCacheLV || (!syncing && !degraded) {
			return
		}
		time.Sleep(1 * time.Second)
	}
}

func (m *Manager) pollCacheRepairProgress(cacheID string, rec SSDCacheRecord, stop <-chan struct{}) {
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if pct, ok := cacheRepairPercent(rec); ok {
				m.updateCacheJobPercent(cacheID, pct)
				m.emitJobProgress(rec.PoolID)
			}
		}
	}
}

func parseCacheVolHealth(out, cacheVolName string) (degraded bool, msg string) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 3 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
		if !strings.Contains(name, cacheVolName) {
			continue
		}
		if strings.Contains(name, "_rimage_") || strings.Contains(name, "_rmeta_") {
			continue
		}
		attr := strings.TrimSpace(fields[1])
		health := strings.ToLower(strings.TrimSpace(fields[2]))
		partialAttr := len(attr) >= 9 && attr[8] == 'p'
		if partialAttr || (health != "" && health != "healthy") {
			if health != "" && health != "healthy" {
				return true, fmt.Sprintf("Cache volume health is %s.", health)
			}
			return true, "Cache volume is running in partial mode."
		}
	}
	return false, ""
}

func (m *Manager) cacheStatus(record SSDCacheRecord) *SSDCacheStatus {
	st, _ := m.probeCacheStatusBounded(record, 5*time.Second)
	return m.finalizeCacheStatus(st)
}

func (m *Manager) probeCacheStatusBounded(record SSDCacheRecord, timeout time.Duration) (*SSDCacheStatus, error) {
	st := &SSDCacheStatus{
		SSDCacheRecord:     record,
		Status:             "Healthy",
		RequiredSpareBytes: requiredCacheSpareBytes(record),
		SupportsHotSpare:   cacheSupportsHotSpare(record),
	}
	expected := record.ExpectedDisks
	if expected == 0 {
		expected = len(record.Disks)
		if min := minCacheRAIDDisks(record.RAIDType); min > expected {
			expected = min
		}
	}
	if expected < len(record.Disks) {
		expected = len(record.Disks)
	}
	st.ExpectedDisks = expected
	if expected > len(record.Disks) {
		st.MissingSlots = expected - len(record.Disks)
	}
	if st.ChunkSizeBytes == 0 {
		st.ChunkSizeBytes = 64 * 1024
	}
	if st.Disks == nil {
		st.Disks = []string{}
	}
	if st.DiskIDs == nil {
		st.DiskIDs = []string{}
	}
	if st.Partitions == nil {
		st.Partitions = []string{}
	}
	out, err := runCmdOutputTimeout(timeout, "lvm", "lvs", "--noheadings", "--nosuffix", "--units", "b", "--separator", "|", "-o",
		"lv_attr,chunk_size,cache_total_blocks,cache_used_blocks,cache_dirty_blocks,cache_read_hits,cache_read_misses,cache_write_hits,cache_write_misses",
		record.OriginLV,
	)
	if err != nil {
		st.Status = "Unknown"
		st.Message = err.Error()
		return st, err
	}
	fields := strings.Split(strings.TrimSpace(out), "|")
	if len(fields) < 9 {
		st.Message = "Cache telemetry is unavailable"
		return st, nil
	}
	parse := func(s string) uint64 {
		clean := strings.Split(strings.TrimSpace(s), ".")[0]
		v, _ := strconv.ParseUint(clean, 10, 64)
		return v
	}
	if chunkBytes := parse(fields[1]); chunkBytes >= 32*1024 {
		st.ChunkSizeBytes = chunkBytes
	}
	st.Total = parse(fields[2])
	st.Used = parse(fields[3])
	st.Dirty = parse(fields[4])
	readHits, readMisses := parse(fields[5]), parse(fields[6])
	writeHits, writeMisses := parse(fields[7]), parse(fields[8])
	hits, total := readHits+writeHits, readHits+readMisses+writeHits+writeMisses
	if total > 0 {
		st.HitRate = float64(hits) * 100 / float64(total)
	}
	if !strings.HasPrefix(strings.TrimSpace(fields[0]), "C") {
		if locked, _ := m.lvmLockState(); locked && st.MissingSlots == 0 {
			st.Status = "Locked"
			st.Message = "Volume is locked; waiting for unlock."
			return st, nil
		}
		st.Status = "Inactive"
	}
	if _, statErr := os.Stat(record.OriginLV); statErr != nil {
		if locked, _ := m.lvmLockState(); locked && st.MissingSlots == 0 {
			st.Status = "Locked"
			st.Message = "Volume is locked; waiting for unlock."
			return st, nil
		}
		st.Status = "Inactive"
		if st.Message == "" {
			st.Message = "Volume logical volume is not active; cache/RAID needs repair."
		}
	}
	if cOut, cErr := runCmdOutputTimeout(timeout, "lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,lv_attr,lv_health_status,sync_percent", record.VGName); cErr == nil {
		if deg, degMsg := parseCacheVolHealth(cOut, record.CacheVolName); deg {
			if st.Status == "Healthy" || st.Status == "Saving cached data" {
				st.Status = "Degraded"
			}
			if st.Message == "" {
				st.Message = degMsg
			} else if !strings.Contains(st.Message, degMsg) {
				st.Message += "; " + degMsg
			}
		} else if syncPct, syncing := parseCacheVolSyncPercent(cOut, record.CacheVolName); syncing && st.MissingSlots == 0 && st.Status == "Healthy" {
			st.Status = "Resyncing"
			st.Message = fmt.Sprintf("Resyncing cache RAID array (%.1f%%)", syncPct)
		}
	}
	return st, nil
}

func parseCacheVolSyncPercent(out, cacheVolName string) (float64, bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 4 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(fields[0]), "[]")
		if !strings.Contains(name, cacheVolName) {
			continue
		}
		if strings.Contains(name, "_rimage_") || strings.Contains(name, "_rmeta_") {
			continue
		}
		raw := strings.TrimSuffix(strings.TrimSpace(fields[3]), "%")
		if raw == "" {
			continue
		}
		pct, err := strconv.ParseFloat(raw, 64)
		if err == nil && pct >= 0 && pct < 100 {
			return pct, true
		}
	}
	return 0, false
}

func (m *Manager) ListSSDCaches() ([]SSDCacheStatus, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	if !m.isCacheMutationActive() {
		sysInfo := system.CollectSystemInfoCached(2 * time.Second)
		_ = m.reconcileCacheDevices(&cfg, sysInfo.Disks)
	}
	out := make([]SSDCacheStatus, 0, len(cfg.Caches))
	for _, rec := range cfg.Caches {
		cs, _, _ := m.cacheStatusCached(rec)
		out = append(out, *cs)
	}
	return out, nil
}

func (m *Manager) AnalyzeSSDCache(volumeID string) (*SSDCacheAdvisor, error) {
	rep, err := m.RunCacheAdvisorAnalysis(volumeID, 7)
	if err != nil {
		return nil, err
	}
	return &SSDCacheAdvisor{
		VolumeID:           rep.VolumeID,
		VolumeName:         rep.VolumeName,
		AvailableBytes:     rep.AvailableBytes,
		RecommendedBytes:   rep.RecommendedBytes,
		RecommendedMode:    rep.RecommendedMode,
		RecommendedRAID:    rep.RecommendedRAID,
		ExpectedHitRatePct: rep.ExpectedHitRatePct,
		Confidence:         rep.Confidence,
		SampleHours:        rep.SampleHours,
		Status:             rep.Status,
		Message:            rep.Message,
	}, nil
}

func removeCacheRecordAndHotSpareTargets(cfg *PoolsConfig, id string) bool {
	if cfg == nil {
		return false
	}
	idx := -1
	for i := range cfg.Caches {
		if cfg.Caches[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	cfg.Caches = append(cfg.Caches[:idx], cfg.Caches[idx+1:]...)
	filteredSpares := make([]HotSpareRecord, 0, len(cfg.HotSpares))
	for _, hs := range cfg.HotSpares {
		if len(hs.CacheIDs) == 0 {
			filteredSpares = append(filteredSpares, hs)
			continue
		}
		kept := make([]string, 0, len(hs.CacheIDs))
		for _, cid := range hs.CacheIDs {
			if cid != id {
				kept = append(kept, cid)
			}
		}
		hs.CacheIDs = kept
		if len(kept) == 0 && len(hs.PoolIDs) == 0 {
			continue
		}
		filteredSpares = append(filteredSpares, hs)
	}
	cfg.HotSpares = filteredSpares
	if len(cfg.DeactivatedDisks) > 0 {
		sysDisks := system.CollectSystemInfoCached(2 * time.Second).Disks
		for key, reason := range cfg.DeactivatedDisks {
			if cid, ok := deactivatedReasonCacheID(reason); ok && cid == id && !isDeactivatedKeyPresent(key, sysDisks) {
				delete(cfg.DeactivatedDisks, key)
			}
		}
	}
	return true
}

func isOriginLVCached(originLV string) bool {
	out, err := runCmdOutput("lvm", "lvs", "--noheadings", "-o", "lv_attr", originLV)
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(out), "C")
}

// ForceRemoveSSDCache discards a broken cache without a clean writeback flush:
// it tries a forced uncache, removes cachevol LVs and cache PVs, drops
// unreferenced missing PV metadata from the VG, and detaches the cache from config.
// Volume data outside the cache is preserved whenever its PVs are still present.
func (m *Manager) forceRemoveSSDCacheWithRecord(id string, rec SSDCacheRecord, cfg PoolsConfig, onProgress func(float64)) error {
	sysInfo := system.CollectSystemInfoCached(2 * time.Second)
	if parts := cachePartitionsForRecord(rec, sysInfo.Disks, len(cfg.Caches)); len(parts) > 0 {
		rec.Partitions = parts
		rec.Disks = cacheDisksFromPartitions(parts)
	}
	if onProgress != nil {
		onProgress(15)
	}
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	_ = runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "vgchange", "-ay", "--activationmode", "partial", rec.VGName)

	// Forced uncache first; if origin LV stays cached, do not drop missing PVs with --force
	// because that could destroy the origin data LV or sibling volumes in the same VG.
	if isOriginLVCached(rec.OriginLV) {
		originRefs := []string{rec.OriginLV, rec.VGName + "/" + strings.TrimPrefix(strings.TrimPrefix(rec.OriginLV, "/dev/"+rec.VGName+"/"), "/dev/")}
		for _, ref := range originRefs {
			if _, err := runCommandWithEnvTimeout(20*time.Second, noUdevEnv, "lvm", "lvconvert", "-y", "--uncache", "--force", ref); err == nil {
				break
			}
		}
	}
	if onProgress != nil {
		onProgress(60)
	}
	lvTargets := cacheRepairLVTargets(SSDCacheStatus{SSDCacheRecord: rec})
	for _, lv := range lvTargets {
		_ = runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "lvremove", "-f", "-y", rec.VGName+"/"+lv)
	}
	_ = runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "lvremove", "-f", "-y", rec.VGName+"/"+rec.CacheVolName)
	_ = runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "lvremove", "-f", "-y", rec.VGName+"/"+rec.CacheVolName+"_cvol")

	if isOriginLVCached(rec.OriginLV) {
		return fmt.Errorf("could not uncache %s safely; origin volume still references cache metadata", rec.OriginLV)
	}

	// Remove present cache PVs and their GPT partitions, then drop unreferenced missing PVs safely (no --force).
	for _, part := range rec.Partitions {
		if _, statErr := os.Stat(part); statErr != nil {
			continue
		}
		if err := runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "vgreduce", "-f", rec.VGName, part); err != nil {
			continue
		}
		if err := runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part); err != nil {
			continue
		}
		disk, num := partitionDiskAndNumber(part)
		if disk != "" && num >= 3 {
			_ = runCmdTimeout(5*time.Second, "", nil, "sgdisk", "-d", strconv.Itoa(num), disk)
			_ = runCmdTimeout(5*time.Second, "", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), disk)
		}
	}
	if err := runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "vgreduce", "--removemissing", rec.VGName); err != nil {
		// Only fail if non-cache LVs are still blocked; cache PVs are detached once origin is uncached.
		if _, vgErr := runCmdOutputTimeout(5*time.Second, "lvm", "vgs", "--noheadings", "-o", "vg_name", rec.VGName); vgErr == nil {
			return fmt.Errorf("remove missing cache PVs from %s without risking data volumes: %w", rec.VGName, err)
		}
	}
	_ = runCmdTimeout(10*time.Second, "", noUdevEnv, "lvm", "vgchange", "-ay", rec.VGName)
	if onProgress != nil {
		onProgress(90)
	}

	err := m.updateConfig(func(latest *PoolsConfig) error {
		removeCacheRecordAndHotSpareTargets(latest, id)
		nowStr := time.Now().UTC().Format(time.RFC3339)
		for i := range latest.Volumes {
			if latest.Volumes[i].ID == rec.VolumeID {
				latest.Volumes[i].ScrubRecommended = true
				latest.Volumes[i].UncleanCacheDiscardAt = nowStr
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.ensureCacheVolumeMounted(rec.VolumeID)
	return nil
}

func (m *Manager) ensureCacheVolumeMounted(volID string) {
	if m == nil || m.rt == nil || volID == "" {
		return
	}
	key, ok := m.rt.MasterKey()
	if !ok || key == "" {
		return
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return
	}
	for _, vol := range cfg.Volumes {
		if vol.ID == volID {
			if mounted, _, _, _ := inspectBtrfsMount(vol.MountPath); !mounted {
				_ = m.mountVolumeRecord(cfg, vol, key)
			}
			break
		}
	}
}

func (m *Manager) ForceRemoveSSDCache(id string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	if cur := m.cacheJob(id); cur != nil && cur.Busy {
		return fmt.Errorf("%w: %s", ErrLVMOperationConflict, cur.Label)
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	idx := -1
	for i := range cfg.Caches {
		if cfg.Caches[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("SSD cache %q not found", id)
	}
	rec := cfg.Caches[idx]
	releaseLVM, err := m.beginLVMOp(rec.VGName, "Force Removing SSD Cache")
	if err != nil {
		return err
	}
	defer releaseLVM()

	m.setCacheJob(id, &PoolJobStatus{
		Operation:  "remove",
		Label:      "Force Removing SSD Cache",
		Percent:    0,
		Step:       1,
		TotalSteps: 1,
		Busy:       true,
	})
	m.emitJobProgress(rec.PoolID)
	defer func() {
		m.setCacheJob(id, nil)
		m.emitJobProgress(rec.PoolID)
	}()

	return m.forceRemoveSSDCacheWithRecord(id, rec, cfg, func(pct float64) {
		m.updateCacheJobPercent(id, pct)
		m.emitJobProgress(rec.PoolID)
	})
}

// RepairSSDCache adds a compatible SSD (free initialized or a Hot Spare
// protecting this cache) to a degraded cache RAID and triggers LVM repair.
func (m *Manager) RepairSSDCache(id, diskDev string) (*SSDCacheStatus, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	idx := -1
	for i := range cfg.Caches {
		if cfg.Caches[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("SSD cache %q not found", id)
	}
	sysInfo := system.CollectSystemInfo()
	_ = m.reconcileCacheDevices(&cfg, sysInfo.Disks)
	rec := cfg.Caches[idx]
	if !cacheSupportsHotSpare(rec) {
		return nil, errors.New("read-only RAID 0 SSD cache has no redundancy and cannot be repaired; remove and recreate the cache")
	}
	st := m.cacheStatus(rec)
	healthy := st.Status == "Healthy" || st.Status == "Saving cached data"
	if st.MissingSlots == 0 && healthy && !m.cacheRAIDNeedsRepair(*st) {
		return nil, errors.New("SSD cache does not need repair")
	}
	diskDev = filepath.Clean(strings.TrimSpace(diskDev))
	if diskDev == "" || diskDev == "." {
		return nil, errors.New("select a compatible SSD for cache repair")
	}
	info, err := resolveDiskByNameOrPath(diskDev)
	if err != nil {
		return nil, err
	}
	diskDev = info.DevPath
	if info.IsBootUSB || info.ReadOnly {
		return nil, fmt.Errorf("drive %s is read-only/protected", diskDev)
	}
	if info.BusType == "USB" && !isUSBInternal(*info, cfg) {
		return nil, fmt.Errorf("USB drive %s is in External Device mode", diskDev)
	}
	if !(strings.Contains(strings.ToUpper(info.MediaType), "SSD") || strings.EqualFold(info.BusType, "NVMe")) {
		return nil, fmt.Errorf("drive %s is not an SSD/NVMe device", diskDev)
	}
	if _, deact := isDiskDeactivated(cfg, *info); deact {
		return nil, fmt.Errorf("drive %s is deactivated; activate it first", diskDev)
	}
	for _, p := range cfg.Pools {
		for _, d := range p.Disks {
			if d == diskDev {
				return nil, fmt.Errorf("drive %s already belongs to pool %s", diskDev, p.Name)
			}
		}
	}
	if cacheForDisk(cfg, diskDev, info.DiskUUID) != nil {
		return nil, fmt.Errorf("drive %s is already used by an SSD cache", diskDev)
	}
	if busyOp, busy := m.isDiskBusy(cfg, info.DevPath, info.DiskUUID); busy {
		return nil, fmt.Errorf("drive %s is currently busy (%s)", diskDev, busyOp)
	}
	if err := m.verifyDiskFreeForAllocation(info.DevPath, cfg); err != nil {
		return nil, err
	}
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	if !md0Members[info.Name] {
		return nil, fmt.Errorf("drive %s is not initialized; initialize its 12 GiB system RAID first", diskDev)
	}
	cleanupOrphanCacheAndBenchPartitions(cfg, info.DevPath)
	cleanupStaleCachePartitions(rec.VGName, info.DevPath)
	perDiskBytes := requiredCacheSpareBytes(rec)
	if free, gErr := gptFreeBytes(info.DevPath, info.LogicalBlockSize); gErr == nil {
		if free < perDiskBytes {
			return nil, fmt.Errorf("drive %s has insufficient free space (%s) for cache slice %s", diskDev, formatBytesCompact(free), formatBytesCompact(perDiskBytes))
		}
	} else if AvailableDataBytes(info.SizeBytes) < perDiskBytes {
		return nil, fmt.Errorf("drive %s is smaller than cache slice %s", diskDev, formatBytesCompact(perDiskBytes))
	}
	byID, byDev := diskLookupMaps(sysInfo.Disks)
	hsIdx := -1
	for i, hs := range cfg.HotSpares {
		if d, ok := resolveHotSpareDisk(hs, byID, byDev); ok && d.DevPath == diskDev {
			hsIdx = i
			break
		}
	}
	if hsIdx >= 0 {
		hs := cfg.HotSpares[hsIdx]
		global := len(hs.PoolIDs) == 0 && len(hs.CacheIDs) == 0
		targeted := false
		for _, cid := range hs.CacheIDs {
			if cid == id {
				targeted = true
				break
			}
		}
		if !targeted && !(global && boolSetting(cfg.Settings.HotSpareAllowGlobal, true)) {
			return nil, fmt.Errorf("Hot Spare %s is not assigned to protect this SSD cache", diskDev)
		}
	}
	if cur := m.cacheJob(id); cur != nil && cur.Busy {
		return nil, fmt.Errorf("%w: %s", ErrLVMOperationConflict, cur.Label)
	}
	releaseLVM, err := m.beginLVMOp(rec.VGName, "Repairing SSD Cache")
	if err != nil {
		return nil, err
	}
	m.setCacheJob(id, &PoolJobStatus{
		Operation:  "repair",
		Label:      "Repairing SSD Cache",
		Percent:    0,
		Step:       1,
		TotalSteps: 1,
		Busy:       true,
	})
	m.InvalidateSSDCacheTelemetry()
	m.emitJobProgress(rec.PoolID)
	stCopy := *st
	go func() {
		defer releaseLVM()
		stop := make(chan struct{})
		go m.pollCacheRepairProgress(id, rec, stop)
		err := m.replaceCacheWithSpare(stCopy, diskDev)
		close(stop)
		if err != nil {
			m.setCacheJob(id, nil)
			m.emitChange("ssd_cache_repair_failed", "error", "SSD cache repair failed",
				fmt.Sprintf("Could not repair cache %s with %s: %v", id, diskDev, err))
			m.emitJobProgress(rec.PoolID)
			return
		}
		sys2 := system.CollectSystemInfo()
		byID, byDev := diskLookupMaps(sys2.Disks)
		noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
		_ = runCmd("", noUdevEnv, "lvm", "vgreduce", "--removemissing", rec.VGName)
		if live := liveCachePartitions(rec); len(live) > 0 {
			liveSet := make(map[string]bool, len(live))
			for _, part := range live {
				liveSet[part] = true
			}
			candidates := scanCachePartitionLabels(sys2.Disks, cachePartitionLabel(rec.ID))
			if len(cfg.Caches) == 1 {
				candidates = mergeUniqueStrings(candidates, scanCachePartitionLabels(sys2.Disks, "PUQNAS-CACHE"))
			}
			for _, part := range candidates {
				if !liveSet[part] {
					cleanupCacheSparePartition(rec.VGName, part, true)
				}
			}
		}
		fresh := system.CollectSystemInfo()
		var cfg2 PoolsConfig
		if err := m.updateConfig(func(latest *PoolsConfig) error {
			spares := make([]HotSpareRecord, 0, len(latest.HotSpares))
			for _, hs := range latest.HotSpares {
				if d, ok := resolveHotSpareDisk(hs, byID, byDev); ok && d.DevPath == diskDev {
					continue
				}
				spares = append(spares, hs)
			}
			latest.HotSpares = spares
			_ = m.reconcileCacheDevices(latest, fresh.Disks)
			for i := range latest.Caches {
				if latest.Caches[i].ID != id {
					continue
				}
				cs := m.cacheStatus(latest.Caches[i])
				if !m.cacheRAIDNeedsRepair(*cs) && cs.Status == "Healthy" {
					latest.Caches[i].ExpectedDisks = len(latest.Caches[i].Disks)
				} else if latest.Caches[i].ExpectedDisks < stCopy.ExpectedDisks {
					latest.Caches[i].ExpectedDisks = stCopy.ExpectedDisks
				}
			}
			pruneResolvedDeactivatedDisks(latest, fresh.Disks, fresh.Arrays)
			cfg2 = *latest
			return nil
		}); err == nil {
			// Ensure encrypted volume is unlocked and mounted after cache repair.
			if key, ok := m.rt.MasterKey(); ok {
				for _, vol := range cfg2.Volumes {
					if vol.ID == rec.VolumeID {
						_ = m.mountVolumeRecord(cfg2, vol, key)
						break
					}
				}
			}
		}
		waitCacheSyncComplete(rec, 25*time.Minute, func(pct float64) {
			m.updateCacheJobPercent(id, pct)
			m.emitJobProgress(rec.PoolID)
		})
		m.InvalidateSSDCacheTelemetry()
		if latestCfg, cErr := m.loadConfig(); cErr == nil {
			for _, c := range latestCfg.Caches {
				if c.ID == id {
					_, _, _ = m.cacheStatusCached(c)
					break
				}
			}
		}
		m.finishCacheJob(id, "repair", "Completed", nil)
		m.InvalidateOverviewCache()
		m.emitChange("ssd_cache_repair_completed", "info", "SSD cache repair completed",
			fmt.Sprintf("SSD cache %s repair finished.", id))
		m.emitJobProgress(rec.PoolID)
	}()
	return m.cacheStatus(rec), nil
}

// markMissingCacheSubLVsError switches any missing/unknown cache RAID leg dm-targets
// to the error target and probes the parent cachevol so dm-raid immediately marks
// the leg degraded on hot-unplug instead of waiting for random user I/O.
func markMissingCacheSubLVsError(rec SSDCacheRecord, unpluggedDiskDev string) {
	lvsOut, err := runCmdOutput("lvm", "lvs", "--all", "--noheadings", "--separator", "|", "-o", "lv_name,devices", rec.VGName)
	if err != nil {
		return
	}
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
			isMissing := strings.Contains(strings.ToLower(dev), "unknown")
			if !isMissing && unpluggedDiskDev != "" {
				pDisk, _ := partitionDiskAndNumber(dev)
				if pDisk == unpluggedDiskDev {
					isMissing = true
				}
			}
			if isMissing {
				subLVs = append(subLVs, name)
				break
			}
		}
	}
	if len(subLVs) == 0 {
		return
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
		if err := runCmd("", nil, "dmsetup", "load", dmName, "--table", errTable); err != nil {
			log.Printf("storage-cache: dmsetup load failed for %s: %v", dmName, err)
		}
		if err := runCmd("", nil, "dmsetup", "suspend", "--nolockfs", dmName); err != nil {
			log.Printf("storage-cache: dmsetup suspend failed for %s: %v", dmName, err)
		}
		if err := runCmd("", nil, "dmsetup", "resume", dmName); err != nil {
			log.Printf("storage-cache: dmsetup resume failed for %s: %v", dmName, err)
		}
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

func (m *Manager) removeSSDCacheWithRecord(id string, rec SSDCacheRecord, cfg PoolsConfig, onProgress func(float64)) error {
	sysInfo := system.CollectSystemInfoCached(2 * time.Second)
	if parts := cachePartitionsForRecord(rec, sysInfo.Disks, len(cfg.Caches)); len(parts) > 0 {
		rec.Partitions = parts
		rec.Disks = cacheDisksFromPartitions(parts)
	}
	if onProgress != nil {
		onProgress(15)
	}
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	if isOriginLVCached(rec.OriginLV) {
		if _, err := runCommandWithEnvTimeout(30*time.Minute, noUdevEnv, "lvm", "lvconvert", "-y", "--uncache", rec.OriginLV); err != nil {
			if normalizeSSDCacheMode(rec.Mode) == "readonly" {
				// Read-only (writethrough) cache has no dirty blocks; force-detach if the cache SSD failed.
				if _, err2 := runCommandWithEnvTimeout(90*time.Second, noUdevEnv, "lvm", "lvconvert", "-y", "--uncache", "--force", rec.OriginLV); err2 != nil {
					return fmt.Errorf("flush and detach SSD cache: %w", err)
				}
			} else {
				return fmt.Errorf("flush and detach SSD cache: %w", err)
			}
		}
	}
	if onProgress != nil {
		onProgress(65)
	}
	lvTargets := cacheRepairLVTargets(SSDCacheStatus{SSDCacheRecord: rec})
	for _, lv := range lvTargets {
		_ = runCmd("", noUdevEnv, "lvm", "lvremove", "-f", "-y", rec.VGName+"/"+lv)
	}
	_ = runCmd("", noUdevEnv, "lvm", "lvremove", "-f", "-y", rec.VGName+"/"+rec.CacheVolName)
	_ = runCmd("", noUdevEnv, "lvm", "lvremove", "-f", "-y", rec.VGName+"/"+rec.CacheVolName+"_cvol")

	if isOriginLVCached(rec.OriginLV) {
		return fmt.Errorf("cache metadata still attached to %s", rec.OriginLV)
	}

	hasMissingPart := false
	for _, part := range rec.Partitions {
		if _, statErr := os.Stat(part); statErr != nil {
			hasMissingPart = true
			continue
		}
		if err := runCmd("", noUdevEnv, "lvm", "vgreduce", rec.VGName, part); err != nil {
			if err2 := runCmd("", noUdevEnv, "lvm", "vgreduce", "-f", rec.VGName, part); err2 != nil {
				hasMissingPart = true
				continue
			}
		}
		_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
		disk, num := partitionDiskAndNumber(part)
		if disk != "" && num >= 3 {
			_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), disk)
			_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), disk)
		}
	}
	if hasMissingPart {
		_ = runCmd("", noUdevEnv, "lvm", "vgreduce", "--removemissing", rec.VGName)
	}
	_ = runCmd("", noUdevEnv, "lvm", "vgchange", "-ay", rec.VGName)
	if onProgress != nil {
		onProgress(90)
	}
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		removeCacheRecordAndHotSpareTargets(latest, id)
		return nil
	}); err != nil {
		return err
	}
	m.ensureCacheVolumeMounted(rec.VolumeID)
	return nil
}

// StartRemoveSSDCache launches SSD cache removal (clean flush or forced discard) as a background job.
func (m *Manager) StartRemoveSSDCache(id string, force bool) (*PoolJobStatus, error) {
	if _, ok := m.rt.MasterKey(); !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	if cur := m.cacheJob(id); cur != nil && cur.Busy {
		return nil, fmt.Errorf("%w: %s", ErrLVMOperationConflict, cur.Label)
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	idx := -1
	for i := range cfg.Caches {
		if cfg.Caches[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("SSD cache %q not found", id)
	}
	rec := cfg.Caches[idx]
	label := "Removing SSD Cache"
	if force {
		label = "Force Removing SSD Cache"
	}
	releaseLVM, err := m.beginLVMOp(rec.VGName, label)
	if err != nil {
		return nil, err
	}

	job := &PoolJobStatus{
		Operation:  "remove",
		Label:      label,
		Percent:    5,
		Step:       1,
		TotalSteps: 1,
		Busy:       true,
	}
	m.setCacheJob(id, job)
	m.emitJobProgress(rec.PoolID)

	go func() {
		defer releaseLVM()
		onProgress := func(pct float64) {
			m.updateCacheJobPercent(id, pct)
			m.emitJobProgress(rec.PoolID)
		}
		var rmErr error
		if force {
			rmErr = m.forceRemoveSSDCacheWithRecord(id, rec, cfg, onProgress)
		} else {
			rmErr = m.removeSSDCacheWithRecord(id, rec, cfg, onProgress)
		}
		m.finishCacheJob(id, "remove", "Completed", rmErr)
		m.InvalidateOverviewCache()
		if rmErr != nil {
			errMsg := rmErr.Error()
			if !force {
				errMsg += " — enable Force Remove to discard the broken cache and try to keep the volume data."
			}
			m.emitChange("ssd_cache_remove_failed", "error", "SSD cache removal failed", errMsg)
			m.emitJobProgress(rec.PoolID)
			return
		}
		detail := fmt.Sprintf("Cache %s flushed and detached.", id)
		if force {
			detail = fmt.Sprintf("Force-removed cache %s (dirty cache data discarded).", id)
		}
		m.emitChange("ssd_cache_removed", "info", "SSD cache removed", detail)
		m.emitJobProgress(rec.PoolID)
	}()

	cp := *job
	return &cp, nil
}

func (m *Manager) RemoveSSDCache(id string) error {
	if _, ok := m.rt.MasterKey(); !ok {
		return errors.New("system is locked in Stage 1")
	}
	if cur := m.cacheJob(id); cur != nil && cur.Busy {
		return fmt.Errorf("%w: %s", ErrLVMOperationConflict, cur.Label)
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	idx := -1
	for i := range cfg.Caches {
		if cfg.Caches[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("SSD cache %q not found", id)
	}
	rec := cfg.Caches[idx]
	releaseLVM, err := m.beginLVMOp(rec.VGName, "Removing SSD Cache")
	if err != nil {
		return err
	}
	defer releaseLVM()

	m.setCacheJob(id, &PoolJobStatus{
		Operation:  "remove",
		Label:      "Removing SSD Cache",
		Percent:    0,
		Step:       1,
		TotalSteps: 1,
		Busy:       true,
	})
	m.emitJobProgress(rec.PoolID)
	var rmErr error
	defer func() {
		m.finishCacheJob(id, "remove", "Completed", rmErr)
		m.emitJobProgress(rec.PoolID)
	}()

	rmErr = m.removeSSDCacheWithRecord(id, rec, cfg, func(pct float64) {
		m.updateCacheJobPercent(id, pct)
		m.emitJobProgress(rec.PoolID)
	})
	return rmErr
}
