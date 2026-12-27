// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	cacheAdvisorDirName     = ".puqnas-cache-advisor"
	cacheAdvisorFileName    = "stats.json"
	cacheAdvisorMaxBuckets  = 720 // 30 days * 24 hours
	cacheAdvisorMaxHistory  = 10
	cacheAdvisorSampleEvery = 5 * time.Minute
)

// CacheAdvisorBucket stores aggregated hourly I/O statistics for a data volume.
type CacheAdvisorBucket struct {
	HourUnix   int64  `json:"hour_unix"`
	ReadBytes  uint64 `json:"read_bytes"`
	WriteBytes uint64 `json:"write_bytes"`
	ReadIOs    uint64 `json:"read_ios"`
	WriteIOs   uint64 `json:"write_ios"`
	Samples    int    `json:"samples"`
}

// CacheAdvisorDailyPoint summarizes one UTC day of volume I/O activity.
type CacheAdvisorDailyPoint struct {
	Date       string `json:"date"`
	ReadBytes  uint64 `json:"read_bytes"`
	WriteBytes uint64 `json:"write_bytes"`
	ReadIOs    uint64 `json:"read_ios"`
	WriteIOs   uint64 `json:"write_ios"`
}

// CacheAdvisorReport holds a full 7–30 day working-set analysis and cache recommendation.
type CacheAdvisorReport struct {
	AnalyzedAt         string                   `json:"analyzed_at"`
	VolumeID           string                   `json:"volume_id"`
	VolumeName         string                   `json:"volume_name"`
	WindowDays         int                      `json:"window_days"`
	Status             string                   `json:"status"`     // "no_details" | "collecting" | "ready"
	Confidence         string                   `json:"confidence"` // "none" | "low" | "medium" | "high"
	SampleHours        int                      `json:"sample_hours"`
	TotalReadBytes     uint64                   `json:"total_read_bytes"`
	TotalWriteBytes    uint64                   `json:"total_write_bytes"`
	HotWorkingSetBytes uint64                   `json:"hot_working_set_bytes"`
	AvailableBytes     uint64                   `json:"available_bytes"`
	FreeSSDCount       int                      `json:"free_ssd_count"`
	RecommendedBytes   uint64                   `json:"recommended_bytes"`
	RecommendedMode    string                   `json:"recommended_mode"`
	RecommendedRAID    string                   `json:"recommended_raid"`
	ExpectedHitRatePct int                      `json:"expected_hit_rate_pct"`
	Message            string                   `json:"message"`
	DailySeries        []CacheAdvisorDailyPoint `json:"daily_series,omitempty"`
}

// CacheAdvisorStore is persisted on the data volume (never on md0).
type CacheAdvisorStore struct {
	WindowDays int                  `json:"window_days"`
	UpdatedAt  string               `json:"updated_at"`
	Buckets    []CacheAdvisorBucket `json:"buckets"`
	History    []CacheAdvisorReport `json:"history"`
}

// CacheAdvisorStatus describes collection state and latest analysis for a volume.
type CacheAdvisorStatus struct {
	VolumeID       string               `json:"volume_id"`
	VolumeName     string               `json:"volume_name"`
	Collecting     bool                 `json:"collecting"`
	WindowDays     int                  `json:"window_days"`
	SampleHours    int                  `json:"sample_hours"`
	FirstSampleAt  string               `json:"first_sample_at,omitempty"`
	LastSampleAt   string               `json:"last_sample_at,omitempty"`
	Status         string               `json:"status"` // "no_details" | "collecting" | "ready"
	HasResults     bool                 `json:"has_results"`
	LastAnalyzedAt string               `json:"last_analyzed_at,omitempty"`
	LatestReport   *CacheAdvisorReport  `json:"latest_report,omitempty"`
	History        []CacheAdvisorReport `json:"history,omitempty"`
}

type advisorIOSample struct {
	ReadBytes  uint64
	WriteBytes uint64
	ReadIOs    uint64
	WriteIOs   uint64
}

func clampAdvisorWindowDays(days int) int {
	if days < 7 {
		return 7
	}
	if days > 30 {
		return 30
	}
	return days
}

func cacheAdvisorStorePath(mountPath string) string {
	return filepath.Join(mountPath, cacheAdvisorDirName, cacheAdvisorFileName)
}

func loadCacheAdvisorStore(mountPath string) CacheAdvisorStore {
	path := cacheAdvisorStorePath(mountPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		return CacheAdvisorStore{WindowDays: 7}
	}
	var st CacheAdvisorStore
	if err := json.Unmarshal(raw, &st); err != nil {
		return CacheAdvisorStore{WindowDays: 7}
	}
	st.WindowDays = clampAdvisorWindowDays(st.WindowDays)
	return st
}

func saveCacheAdvisorStore(mountPath string, st CacheAdvisorStore) error {
	dir := filepath.Join(mountPath, cacheAdvisorDirName)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	st.Buckets = pruneAdvisorBuckets(st.Buckets, time.Now().UTC())
	if len(st.History) > cacheAdvisorMaxHistory {
		st.History = st.History[len(st.History)-cacheAdvisorMaxHistory:]
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := cacheAdvisorStorePath(mountPath) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cacheAdvisorStorePath(mountPath))
}

func pruneAdvisorBuckets(buckets []CacheAdvisorBucket, now time.Time) []CacheAdvisorBucket {
	cutoff := now.UTC().Truncate(time.Hour).Add(-30 * 24 * time.Hour).Unix()
	byHour := make(map[int64]CacheAdvisorBucket, len(buckets))
	for _, b := range buckets {
		if b.HourUnix < cutoff {
			continue
		}
		if existing, ok := byHour[b.HourUnix]; ok {
			existing.ReadBytes += b.ReadBytes
			existing.WriteBytes += b.WriteBytes
			existing.ReadIOs += b.ReadIOs
			existing.WriteIOs += b.WriteIOs
			existing.Samples += b.Samples
			byHour[b.HourUnix] = existing
		} else {
			byHour[b.HourUnix] = b
		}
	}
	out := make([]CacheAdvisorBucket, 0, len(byHour))
	for _, b := range byHour {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HourUnix < out[j].HourUnix })
	if len(out) > cacheAdvisorMaxBuckets {
		out = out[len(out)-cacheAdvisorMaxBuckets:]
	}
	return out
}

func appendAdvisorSample(st *CacheAdvisorStore, now time.Time, delta advisorIOSample) {
	hourUnix := now.UTC().Truncate(time.Hour).Unix()
	for i := range st.Buckets {
		if st.Buckets[i].HourUnix == hourUnix {
			st.Buckets[i].ReadBytes += delta.ReadBytes
			st.Buckets[i].WriteBytes += delta.WriteBytes
			st.Buckets[i].ReadIOs += delta.ReadIOs
			st.Buckets[i].WriteIOs += delta.WriteIOs
			st.Buckets[i].Samples++
			return
		}
	}
	st.Buckets = append(st.Buckets, CacheAdvisorBucket{
		HourUnix:   hourUnix,
		ReadBytes:  delta.ReadBytes,
		WriteBytes: delta.WriteBytes,
		ReadIOs:    delta.ReadIOs,
		WriteIOs:   delta.WriteIOs,
		Samples:    1,
	})
}

func resolveMapperDMName(mapperName string) string {
	mapperPath := filepath.Join("/dev/mapper", mapperName)
	if target, err := os.Readlink(mapperPath); err == nil {
		base := filepath.Base(target)
		if strings.HasPrefix(base, "dm-") {
			return base
		}
	}
	fi, err := os.Stat(mapperPath)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	maj := (st.Rdev >> 8) & 0xfff
	min := (st.Rdev & 0xff) | ((st.Rdev >> 12) & 0xfff00)
	sysLink, err := os.Readlink(fmt.Sprintf("/sys/dev/block/%d:%d", maj, min))
	if err != nil {
		return ""
	}
	base := filepath.Base(sysLink)
	if strings.HasPrefix(base, "dm-") {
		return base
	}
	return ""
}

func readProcDiskstatsSamples() map[string]advisorIOSample {
	out := make(map[string]advisorIOSample)
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		name := fields[2]
		if !strings.HasPrefix(name, "dm-") {
			continue
		}
		reads, _ := strconv.ParseUint(fields[3], 10, 64)
		secRead, _ := strconv.ParseUint(fields[5], 10, 64)
		writes, _ := strconv.ParseUint(fields[7], 10, 64)
		secWrite, _ := strconv.ParseUint(fields[9], 10, 64)
		out[name] = advisorIOSample{
			ReadBytes:  secRead * 512,
			WriteBytes: secWrite * 512,
			ReadIOs:    reads,
			WriteIOs:   writes,
		}
	}
	return out
}

func (m *Manager) startCacheAdvisorLoop(stopCh <-chan struct{}) {
	select {
	case <-time.After(15 * time.Second):
	case <-stopCh:
		return
	}
	m.SampleVolumeIOForAdvisor()
	ticker := time.NewTicker(cacheAdvisorSampleEvery)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			m.SampleVolumeIOForAdvisor()
		}
	}
}

// SampleVolumeIOForAdvisor collects low-overhead I/O counters for mounted volumes onto the data pool.
func (m *Manager) SampleVolumeIOForAdvisor() {
	cfg, err := m.loadConfig()
	if err != nil || len(cfg.Volumes) == 0 {
		return
	}
	diskStats := readProcDiskstatsSamples()
	now := time.Now().UTC()

	m.advisorMu.Lock()
	if m.advisorPrevIO == nil {
		m.advisorPrevIO = make(map[string]advisorIOSample)
	}
	defer m.advisorMu.Unlock()

	for _, vol := range cfg.Volumes {
		if vol.MountPath == "" || !isMountPoint(vol.MountPath) {
			continue
		}
		dmName := resolveMapperDMName("puqvol_" + vol.ID)
		if dmName == "" {
			continue
		}
		cur, ok := diskStats[dmName]
		if !ok {
			continue
		}
		prev, hadPrev := m.advisorPrevIO[vol.ID]
		m.advisorPrevIO[vol.ID] = cur

		var delta advisorIOSample
		if hadPrev {
			if cur.ReadBytes >= prev.ReadBytes {
				delta.ReadBytes = cur.ReadBytes - prev.ReadBytes
			}
			if cur.WriteBytes >= prev.WriteBytes {
				delta.WriteBytes = cur.WriteBytes - prev.WriteBytes
			}
			if cur.ReadIOs >= prev.ReadIOs {
				delta.ReadIOs = cur.ReadIOs - prev.ReadIOs
			}
			if cur.WriteIOs >= prev.WriteIOs {
				delta.WriteIOs = cur.WriteIOs - prev.WriteIOs
			}
		}
		st := loadCacheAdvisorStore(vol.MountPath)
		appendAdvisorSample(&st, now, delta)
		_ = saveCacheAdvisorStore(vol.MountPath, st)
	}
}

func (m *Manager) freeFlashPoolStats(cfg PoolsConfig) (uint64, int) {
	pre := system.CollectPreflight()
	var available uint64
	var count int
	for _, disk := range pre.Disks {
		if mediaClass(disk.MediaType) != "FLASH" {
			continue
		}
		if disk.IsBootUSB || disk.ReadOnly || !isUSBInternal(disk, cfg) {
			continue
		}
		if poolForDisk(cfg, disk.DevPath) != nil || hotSpareForDiskInfo(cfg, disk) != nil || cacheForDisk(cfg, disk.DevPath, disk.DiskUUID) != nil {
			continue
		}
		if _, deact := isDiskDeactivated(cfg, disk); deact {
			continue
		}
		if free, err := gptFreeBytes(disk.DevPath, disk.LogicalBlockSize); err == nil {
			available += free
			count++
		}
	}
	return available, count
}

func buildAdvisorReportFromStore(vol VolumeRecord, st CacheAdvisorStore, availableBytes uint64, freeSSDCount int, windowDays int, now time.Time) CacheAdvisorReport {
	windowDays = clampAdvisorWindowDays(windowDays)
	cutoff := now.UTC().Truncate(time.Hour).Add(-time.Duration(windowDays) * 24 * time.Hour).Unix()

	var windowBuckets []CacheAdvisorBucket
	var totalRead, totalWrite uint64
	dailyMap := make(map[string]*CacheAdvisorDailyPoint)
	for _, b := range st.Buckets {
		if b.HourUnix < cutoff {
			continue
		}
		windowBuckets = append(windowBuckets, b)
		totalRead += b.ReadBytes
		totalWrite += b.WriteBytes
		day := time.Unix(b.HourUnix, 0).UTC().Format("2006-01-02")
		dp, ok := dailyMap[day]
		if !ok {
			dp = &CacheAdvisorDailyPoint{Date: day}
			dailyMap[day] = dp
		}
		dp.ReadBytes += b.ReadBytes
		dp.WriteBytes += b.WriteBytes
		dp.ReadIOs += b.ReadIOs
		dp.WriteIOs += b.WriteIOs
	}

	dailySeries := make([]CacheAdvisorDailyPoint, 0, len(dailyMap))
	for _, dp := range dailyMap {
		dailySeries = append(dailySeries, *dp)
	}
	sort.Slice(dailySeries, func(i, j int) bool { return dailySeries[i].Date < dailySeries[j].Date })

	sampleHours := len(windowBuckets)
	status := "no_details"
	confidence := "none"
	if sampleHours > 0 {
		if sampleHours >= 24*7 {
			status = "ready"
			if sampleHours >= 24*14 {
				confidence = "high"
			} else {
				confidence = "medium"
			}
		} else {
			status = "collecting"
			confidence = "low"
		}
	}

	// Estimate hot working set from observed daily traffic + 10% baseline of volume size.
	var hotWorkingSet uint64
	if len(dailySeries) > 0 {
		var maxDaily uint64
		for _, d := range dailySeries {
			tot := d.ReadBytes + d.WriteBytes
			if tot > maxDaily {
				maxDaily = tot
			}
		}
		hotWorkingSet = maxDaily
	}
	baseline := vol.SizeBytes / 10
	if hotWorkingSet < baseline {
		hotWorkingSet = baseline
	}
	const minCacheBytes uint64 = 1 << 30
	if hotWorkingSet < minCacheBytes && vol.SizeBytes >= minCacheBytes {
		hotWorkingSet = minCacheBytes
	}

	recommendedBytes := hotWorkingSet
	if availableBytes > 0 && recommendedBytes > availableBytes {
		recommendedBytes = availableBytes
	}

	totalIO := totalRead + totalWrite
	recommendedMode := "readonly"
	if totalIO > 0 && totalWrite*100/totalIO >= 30 && freeSSDCount >= 2 {
		recommendedMode = "readwrite"
	}

	recommendedRAID := "raid0"
	if recommendedMode == "readwrite" {
		switch {
		case freeSSDCount >= 4:
			recommendedRAID = "raid5"
		case freeSSDCount >= 3:
			recommendedRAID = "raid5"
		case freeSSDCount >= 2:
			recommendedRAID = "raid1"
		default:
			recommendedMode = "readonly"
			recommendedRAID = "raid0"
		}
	}

	if recommendedMode == "readwrite" && freeSSDCount >= 2 && availableBytes > 0 {
		availPerDrive := availableBytes / uint64(freeSSDCount)
		stripes := 1
		if recommendedRAID == "raid5" {
			stripes = freeSSDCount - 1
		}
		usableFlash := availPerDrive * uint64(stripes)
		if usableFlash > 0 && recommendedBytes > usableFlash {
			recommendedBytes = usableFlash
		}
	}
	const maxCacheBytes uint64 = 1000 * 1024 * 1024 * 1024
	if recommendedBytes > maxCacheBytes {
		recommendedBytes = maxCacheBytes
	}

	expectedHitRate := 0
	if hotWorkingSet > 0 {
		ratio := float64(recommendedBytes) / float64(hotWorkingSet)
		if ratio > 1 {
			ratio = 1
		}
		expectedHitRate = int(ratio * 85)
		if expectedHitRate > 95 {
			expectedHitRate = 95
		}
		if sampleHours == 0 {
			expectedHitRate = int(ratio * 65)
		}
	}

	var msg string
	switch status {
	case "no_details":
		msg = fmt.Sprintf("No details available yet. Collected 0 hourly samples; showing baseline estimate from %d free SSD(s).", freeSSDCount)
	case "collecting":
		msg = fmt.Sprintf("Collecting workload history (%d/%d hours for 7-day baseline); preliminary estimate from %d free SSD(s).", sampleHours, 24*7, freeSSDCount)
	default:
		msg = fmt.Sprintf("Analyzed %d hourly samples over %d-day window across %d free SSD(s).", sampleHours, windowDays, freeSSDCount)
	}

	return CacheAdvisorReport{
		AnalyzedAt:         now.UTC().Format(time.RFC3339),
		VolumeID:           vol.ID,
		VolumeName:         vol.Name,
		WindowDays:         windowDays,
		Status:             status,
		Confidence:         confidence,
		SampleHours:        sampleHours,
		TotalReadBytes:     totalRead,
		TotalWriteBytes:    totalWrite,
		HotWorkingSetBytes: hotWorkingSet,
		AvailableBytes:     availableBytes,
		FreeSSDCount:       freeSSDCount,
		RecommendedBytes:   recommendedBytes,
		RecommendedMode:    recommendedMode,
		RecommendedRAID:    recommendedRAID,
		ExpectedHitRatePct: expectedHitRate,
		Message:            msg,
		DailySeries:        dailySeries,
	}
}

// GetCacheAdvisorStatus returns collection status and stored history for a volume.
func (m *Manager) GetCacheAdvisorStatus(volumeID string) (*CacheAdvisorStatus, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volumeID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", volumeID)
	}
	st := CacheAdvisorStore{WindowDays: 7}
	if vol.MountPath != "" && isMountPoint(vol.MountPath) {
		st = loadCacheAdvisorStore(vol.MountPath)
	}
	status := "no_details"
	if len(st.Buckets) >= 24*7 {
		status = "ready"
	} else if len(st.Buckets) > 0 {
		status = "collecting"
	}
	var firstAt, lastAt string
	if len(st.Buckets) > 0 {
		firstAt = time.Unix(st.Buckets[0].HourUnix, 0).UTC().Format(time.RFC3339)
		lastAt = time.Unix(st.Buckets[len(st.Buckets)-1].HourUnix, 0).UTC().Format(time.RFC3339)
	}
	var latest *CacheAdvisorReport
	var lastAnalyzed string
	if len(st.History) > 0 {
		cp := st.History[len(st.History)-1]
		latest = &cp
		lastAnalyzed = cp.AnalyzedAt
	}
	return &CacheAdvisorStatus{
		VolumeID:       vol.ID,
		VolumeName:     vol.Name,
		Collecting:     vol.MountPath != "" && isMountPoint(vol.MountPath),
		WindowDays:     clampAdvisorWindowDays(st.WindowDays),
		SampleHours:    len(st.Buckets),
		FirstSampleAt:  firstAt,
		LastSampleAt:   lastAt,
		Status:         status,
		HasResults:     latest != nil,
		LastAnalyzedAt: lastAnalyzed,
		LatestReport:   latest,
		History:        st.History,
	}, nil
}

// RunCacheAdvisorAnalysis runs a working-set analysis for volumeID and persists the report on the volume.
func (m *Manager) RunCacheAdvisorAnalysis(volumeID string, windowDays int) (*CacheAdvisorReport, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volumeID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", volumeID)
	}

	available, count := m.freeFlashPoolStats(cfg)
	st := CacheAdvisorStore{WindowDays: clampAdvisorWindowDays(windowDays)}
	mounted := vol.MountPath != "" && isMountPoint(vol.MountPath)
	if mounted {
		st = loadCacheAdvisorStore(vol.MountPath)
		st.WindowDays = clampAdvisorWindowDays(windowDays)
	}

	report := buildAdvisorReportFromStore(*vol, st, available, count, windowDays, time.Now().UTC())
	if mounted {
		m.advisorMu.Lock()
		st.History = append(st.History, report)
		_ = saveCacheAdvisorStore(vol.MountPath, st)
		m.advisorMu.Unlock()
	}
	return &report, nil
}

// GetCacheAdvisorReport returns the latest stored analysis report for volumeID (or a baseline report if none yet).
func (m *Manager) GetCacheAdvisorReport(volumeID string) (*CacheAdvisorReport, error) {
	st, err := m.GetCacheAdvisorStatus(volumeID)
	if err != nil {
		return nil, err
	}
	if st.LatestReport != nil {
		return st.LatestReport, nil
	}
	return m.RunCacheAdvisorAnalysis(volumeID, st.WindowDays)
}

// ExportCacheAdvisorCSV formats a CacheAdvisorReport into CSV for download.
func ExportCacheAdvisorCSV(report *CacheAdvisorReport) string {
	var b strings.Builder
	b.WriteString("volume_id,volume_name,analyzed_at,window_days,status,confidence,sample_hours,recommended_bytes,recommended_mode,recommended_raid,expected_hit_rate_pct\n")
	if report == nil {
		return b.String()
	}
	b.WriteString(fmt.Sprintf("%s,%q,%s,%d,%s,%s,%d,%d,%s,%s,%d\n\n",
		report.VolumeID, report.VolumeName, report.AnalyzedAt, report.WindowDays,
		report.Status, report.Confidence, report.SampleHours, report.RecommendedBytes,
		report.RecommendedMode, report.RecommendedRAID, report.ExpectedHitRatePct))
	b.WriteString("date,read_bytes,write_bytes,read_ios,write_ios\n")
	for _, d := range report.DailySeries {
		b.WriteString(fmt.Sprintf("%s,%d,%d,%d,%d\n", d.Date, d.ReadBytes, d.WriteBytes, d.ReadIOs, d.WriteIOs))
	}
	return b.String()
}
