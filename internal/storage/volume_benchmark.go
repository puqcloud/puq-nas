// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
)

const (
	volumeBenchmarkVaultFile           = "volume_benchmarks.json"
	volumeBenchmarkDirName             = ".puqnas-benchmark"
	volumeBenchmarkReserveBytes uint64 = 512 * 1024 * 1024 // 512 MiB Btrfs metadata safety reserve
)

// VolumeBenchmarkRecord persists latest and previous benchmark metrics per volume in vault.luks.
type VolumeBenchmarkRecord struct {
	VolumeID        string               `json:"volume_id"`
	VolumeName      string               `json:"volume_name"`
	PoolID          string               `json:"pool_id"`
	MountPath       string               `json:"mount_path"`
	FSType          string               `json:"fs_type"`
	Encryption      string               `json:"encryption"`
	HasSSDCache     bool                 `json:"has_ssd_cache"`
	CacheMode       string               `json:"cache_mode,omitempty"`
	SizeGiB         int                  `json:"size_gib"`
	RunAt           string               `json:"run_at"`
	Results         []BenchmarkRunResult `json:"results"`
	PreviousRunAt   string               `json:"previous_run_at,omitempty"`
	PreviousResults []BenchmarkRunResult `json:"previous_results,omitempty"`
}

// VolumeBenchmarkJob tracks an active or recently completed background volume benchmark.
type VolumeBenchmarkJob struct {
	ID             string               `json:"id"`
	VolumeID       string               `json:"volume_id"`
	VolumeName     string               `json:"volume_name"`
	MountPath      string               `json:"mount_path"`
	SizeGiB        int                  `json:"size_gib"`
	Status         string               `json:"status"`
	CurrentTest    string               `json:"current_test,omitempty"`
	CompletedTests int                  `json:"completed_tests"`
	TotalTests     int                  `json:"total_tests"`
	QueuePosition  int                  `json:"queue_position,omitempty"`
	StartedAt      string               `json:"started_at,omitempty"`
	FinishedAt     string               `json:"finished_at,omitempty"`
	Error          string               `json:"error,omitempty"`
	Results        []BenchmarkRunResult `json:"results,omitempty"`
}

// VolumeBenchmarkState returns live metadata, queue state, and saved records for one volume.
type VolumeBenchmarkState struct {
	VolumeID      string                 `json:"volume_id"`
	VolumeName    string                 `json:"volume_name"`
	PoolID        string                 `json:"pool_id"`
	MountPath     string                 `json:"mount_path"`
	FSType        string                 `json:"fs_type"`
	Encryption    string                 `json:"encryption"`
	Mounted       bool                   `json:"mounted"`
	HealthStatus  string                 `json:"health_status"`
	HasSSDCache   bool                   `json:"has_ssd_cache"`
	CacheMode     string                 `json:"cache_mode,omitempty"`
	TotalBytes    uint64                 `json:"total_bytes"`
	FreeBytes     uint64                 `json:"free_bytes"`
	BlockedReason string                 `json:"blocked_reason,omitempty"`
	QueuePosition int                    `json:"queue_position,omitempty"`
	Job           *VolumeBenchmarkJob    `json:"job,omitempty"`
	Record        *VolumeBenchmarkRecord `json:"record,omitempty"`
}

// VolumeBenchmarkOverview lists all volume benchmark jobs and saved records.
type VolumeBenchmarkOverview struct {
	Jobs    []VolumeBenchmarkJob    `json:"jobs"`
	Records []VolumeBenchmarkRecord `json:"records"`
}

func statfsVolumeSpace(mountPath string) (totalBytes, freeBytes uint64, err error) {
	if strings.TrimSpace(mountPath) == "" {
		return 0, 0, errors.New("volume mount path is empty")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(filepath.Clean(mountPath), &st); err != nil {
		return 0, 0, err
	}
	if st.Bsize <= 0 {
		return 0, 0, errors.New("invalid filesystem block size")
	}
	bsize := uint64(st.Bsize)
	return st.Blocks * bsize, st.Bavail * bsize, nil
}

func volumeCacheBlocked(cache SSDCacheStatus) bool {
	if cache.ActiveJob != nil && cache.ActiveJob.Busy {
		return true
	}
	if cache.MissingSlots > 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(cache.Status)) {
	case "degraded", "critical", "offline", "missing", "crashed":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(cache.State)) {
	case "degraded", "critical", "offline", "missing", "crashed":
		return true
	}
	return false
}

func evaluateVolumeBenchmarkEligibility(vol VolumeView, caches []SSDCacheStatus) (hasCache bool, cacheMode string, blockedReason string) {
	var matchedCache *SSDCacheStatus
	for i := range caches {
		if caches[i].VolumeID == vol.ID {
			c := caches[i]
			matchedCache = &c
			hasCache = true
			cacheMode = c.Mode
			break
		}
	}

	if vol.ActiveJob != nil && vol.ActiveJob.Busy {
		label := strings.TrimSpace(vol.ActiveJob.Label)
		if label == "" {
			label = vol.ActiveJob.Operation
		}
		if label == "" {
			label = "a storage operation"
		}
		return hasCache, cacheMode, fmt.Sprintf("Cannot benchmark while %s is in progress.", label)
	}
	if matchedCache != nil && volumeCacheBlocked(*matchedCache) {
		status := matchedCache.Status
		if status == "" {
			status = matchedCache.State
		}
		return hasCache, cacheMode, fmt.Sprintf("Attached SSD cache is %s. Repair or wait for cache recovery before benchmarking.", status)
	}
	if !vol.Mounted {
		return hasCache, cacheMode, "Volume is locked (not mounted). Unlock and mount the volume before benchmarking."
	}
	if vol.PoolHealthStatus == "degraded" || vol.PoolHealthStatus == "crashed" {
		return hasCache, cacheMode, fmt.Sprintf("Volume or parent pool is %s. Repair the pool before benchmarking.", vol.PoolHealthStatus)
	}
	if vol.Expanding {
		return hasCache, cacheMode, "Cannot benchmark while volume expansion is in progress."
	}
	if vol.ScrubState == "running" {
		return hasCache, cacheMode, "Cannot benchmark while Data Scrubbing is in progress."
	}
	if vol.DefragState == "running" {
		return hasCache, cacheMode, "Cannot benchmark while File System Defragmentation is in progress."
	}
	return hasCache, cacheMode, ""
}

func (m *Manager) loadVolumeBenchmarkRecordsLocked() {
	if m.volBenchmarkRecordsLoaded {
		return
	}
	m.volBenchmarkRecordsLoaded = true
	if m.rt == nil {
		return
	}
	data, err := m.rt.ReadVaultFile(volumeBenchmarkVaultFile)
	if err != nil || len(data) == 0 {
		return
	}
	var records map[string]VolumeBenchmarkRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return
	}
	for k, v := range records {
		m.volBenchmarkRecords[k] = v
	}
}

func (m *Manager) persistVolumeBenchmarkRecordLocked(record VolumeBenchmarkRecord) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	m.volBenchmarkRecords[record.VolumeID] = record
	data, err := json.MarshalIndent(m.volBenchmarkRecords, "", "  ")
	if err != nil {
		return err
	}
	return m.rt.WriteVaultFile(volumeBenchmarkVaultFile, data)
}

func (m *Manager) volQueuePositionLocked(volID string) int {
	for i, id := range m.volBenchmarkQueue {
		if id == volID {
			return i + 1
		}
	}
	return 0
}

func findVolumeViewInOverview(ov StorageOverview, volID string) (VolumeView, bool) {
	for _, v := range ov.Volumes {
		if v.ID == volID {
			return v, true
		}
	}
	return VolumeView{}, false
}

func validateVolumeBenchmarkRequest(vol VolumeView, freeBytes uint64, blockedReason string, sizeGiB int) error {
	if sizeGiB < 1 || sizeGiB > 100 {
		return errors.New("benchmark size must be between 1 and 100 GiB")
	}
	if blockedReason != "" {
		return errors.New(blockedReason)
	}
	requiredBytes := uint64(sizeGiB)*1024*1024*1024 + volumeBenchmarkReserveBytes
	if requiredBytes > freeBytes {
		return fmt.Errorf("requested %d GiB does not fit on volume %s: free space is %.1f GiB (need %d GiB plus 512 MiB reserve)",
			sizeGiB, vol.Name, float64(freeBytes)/(1024*1024*1024), sizeGiB)
	}
	return nil
}

// StartVolumeBenchmark validates an eligible mounted volume, queues a benchmark job,
// and executes Read -> Write -> Mixed using a safe hidden directory on the volume.
func (m *Manager) StartVolumeBenchmark(volID string, sizeGiB int) (*VolumeBenchmarkJob, error) {
	if sizeGiB < 1 || sizeGiB > 100 {
		return nil, errors.New("benchmark size must be between 1 and 100 GiB")
	}
	ov, err := m.Overview()
	if err != nil {
		return nil, err
	}
	vol, ok := findVolumeViewInOverview(ov, volID)
	if !ok {
		return nil, fmt.Errorf("volume %q not found", volID)
	}
	_, _, blockedReason := evaluateVolumeBenchmarkEligibility(vol, ov.SSDCaches)
	freeBytes := vol.FreeBytes
	if freeBytes == 0 && vol.Mounted {
		if _, f, statErr := statfsVolumeSpace(vol.MountPath); statErr == nil {
			freeBytes = f
		}
	}
	if err := validateVolumeBenchmarkRequest(vol, freeBytes, blockedReason, sizeGiB); err != nil {
		return nil, err
	}

	m.volBenchmarkMu.Lock()
	m.loadVolumeBenchmarkRecordsLocked()
	if existing := m.volBenchmarkJobs[vol.ID]; existing != nil && (existing.Status == benchmarkStatusQueued || existing.Status == benchmarkStatusRunning) {
		m.volBenchmarkMu.Unlock()
		return nil, errors.New("a benchmark is already running or queued for this volume")
	}
	job := &VolumeBenchmarkJob{
		ID:         shortRandomID("vbench-"),
		VolumeID:   vol.ID,
		VolumeName: vol.Name,
		MountPath:  vol.MountPath,
		SizeGiB:    sizeGiB,
		Status:     benchmarkStatusQueued,
		TotalTests: 3,
	}
	m.volBenchmarkJobs[vol.ID] = job
	m.volBenchmarkQueue = append(m.volBenchmarkQueue, vol.ID)
	job.QueuePosition = m.volQueuePositionLocked(vol.ID)
	cp := *job
	m.volBenchmarkMu.Unlock()

	m.emitChange("volume_benchmark_queued", "info", "Volume benchmark queued", fmt.Sprintf("Queued %d GiB benchmark on %s.", sizeGiB, vol.Name))
	m.pumpVolumeBenchmarkQueue()
	return &cp, nil
}

func (m *Manager) pumpVolumeBenchmarkQueue() {
	for {
		m.volBenchmarkMu.Lock()
		if m.volBenchmarkRunning >= m.volBenchmarkMaxConcurrent || len(m.volBenchmarkQueue) == 0 {
			m.volBenchmarkMu.Unlock()
			return
		}
		volID := m.volBenchmarkQueue[0]
		m.volBenchmarkQueue = m.volBenchmarkQueue[1:]
		job := m.volBenchmarkJobs[volID]
		if job == nil {
			m.volBenchmarkMu.Unlock()
			continue
		}
		job.Status = benchmarkStatusRunning
		job.StartedAt = time.Now().UTC().Format(time.RFC3339)
		job.QueuePosition = 0
		m.volBenchmarkRunning++
		m.volBenchmarkMu.Unlock()
		go m.runVolumeBenchmark(volID)
	}
}

func (m *Manager) updateVolumeBenchmarkJob(volID, current string, completed int) {
	var snap *VolumeBenchmarkJob
	m.volBenchmarkMu.Lock()
	if job := m.volBenchmarkJobs[volID]; job != nil {
		job.CurrentTest = current
		job.CompletedTests = completed
		cp := *job
		snap = &cp
	}
	m.volBenchmarkMu.Unlock()
	if snap != nil {
		target := snap.VolumeName
		if target == "" {
			target = volID
		}
		jobs.MirrorJob(jobs.Job{
			ID:        snap.ID,
			Zone:      jobs.ZoneStorage,
			Title:     fmt.Sprintf("Volume Benchmark (%s)", target),
			Phase:     fmt.Sprintf("Running %s (%d/3)", current, completed+1),
			Type:      "storage_volume_benchmark",
			Service:   "storage",
			Target:    target,
			Status:    jobs.StatusRunning,
			Progress:  (completed * 100) / 3,
			StartedAt: snap.StartedAt,
		})
	}
}

func (m *Manager) failVolumeBenchmarkJob(volID string, err error) {
	volName := volID
	var snap *VolumeBenchmarkJob
	m.volBenchmarkMu.Lock()
	if job := m.volBenchmarkJobs[volID]; job != nil {
		job.Status = benchmarkStatusFailed
		job.Error = err.Error()
		job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		job.CurrentTest = ""
		if job.VolumeName != "" {
			volName = job.VolumeName
		}
		cp := *job
		snap = &cp
	}
	m.volBenchmarkMu.Unlock()
	if snap != nil {
		jobs.MirrorJob(jobs.Job{
			ID:         snap.ID,
			Zone:       jobs.ZoneStorage,
			Title:      fmt.Sprintf("Volume Benchmark (%s)", volName),
			Phase:      "Failed",
			Type:       "storage_volume_benchmark",
			Service:    "storage",
			Target:     volName,
			Status:     jobs.StatusFailed,
			Error:      err.Error(),
			FinishedAt: snap.FinishedAt,
		})
	}
	m.emitChange("volume_benchmark_failed", "error", "Volume benchmark failed", fmt.Sprintf("%s: %s", volName, err.Error()))
}

func (m *Manager) runVolumeBenchmark(volID string) {
	defer func() {
		m.volBenchmarkMu.Lock()
		if m.volBenchmarkRunning > 0 {
			m.volBenchmarkRunning--
		}
		m.volBenchmarkMu.Unlock()
		m.pumpVolumeBenchmarkQueue()
	}()

	m.volBenchmarkMu.Lock()
	job := m.volBenchmarkJobs[volID]
	var jobID string
	var sizeGiB int
	if job != nil {
		jobID = job.ID
		sizeGiB = job.SizeGiB
	}
	m.volBenchmarkMu.Unlock()
	if job == nil {
		return
	}

	ov, err := m.Overview()
	if err != nil {
		m.failVolumeBenchmarkJob(volID, err)
		return
	}
	vol, ok := findVolumeViewInOverview(ov, volID)
	if !ok {
		m.failVolumeBenchmarkJob(volID, fmt.Errorf("volume %q no longer exists", volID))
		return
	}
	hasCache, cacheMode, blockedReason := evaluateVolumeBenchmarkEligibility(vol, ov.SSDCaches)
	freeBytes := vol.FreeBytes
	if freeBytes == 0 && vol.Mounted {
		if _, f, statErr := statfsVolumeSpace(vol.MountPath); statErr == nil {
			freeBytes = f
		}
	}
	if err := validateVolumeBenchmarkRequest(vol, freeBytes, blockedReason, sizeGiB); err != nil {
		m.failVolumeBenchmarkJob(volID, err)
		return
	}

	targetFile, cleanup, err := prepareVolumeBenchmarkTarget(vol.MountPath, jobID)
	if err != nil {
		m.failVolumeBenchmarkJob(volID, err)
		return
	}
	cleaned := false
	runCleanup := func() {
		if !cleaned {
			cleaned = true
			cleanup()
		}
	}
	defer runCleanup()

	var results []BenchmarkRunResult
	for i, testType := range []string{"read", "write", "rw"} {
		m.updateVolumeBenchmarkJob(volID, testType, i)
		res, err := runVolumeFIOBenchmark(targetFile, testType, sizeGiB)
		if err != nil {
			runCleanup()
			m.failVolumeBenchmarkJob(volID, fmt.Errorf("%s test: %w", testType, err))
			return
		}
		results = append(results, *res)
		m.volBenchmarkMu.Lock()
		if job := m.volBenchmarkJobs[volID]; job != nil {
			job.Results = append([]BenchmarkRunResult(nil), results...)
			job.CompletedTests = i + 1
		}
		m.volBenchmarkMu.Unlock()
	}
	m.updateVolumeBenchmarkJob(volID, "", 3)
	// Clean temporary test file and directory before marking job completed so
	// callers immediately observe restored free space.
	runCleanup()

	now := time.Now().UTC().Format(time.RFC3339)
	fsType := vol.FSType
	if fsType == "" {
		fsType = "btrfs"
	}
	enc := vol.Encryption
	if enc == "" {
		enc = "luks2"
	}

	m.volBenchmarkMu.Lock()
	m.loadVolumeBenchmarkRecordsLocked()
	record := VolumeBenchmarkRecord{
		VolumeID:    vol.ID,
		VolumeName:  vol.Name,
		PoolID:      vol.PoolID,
		MountPath:   vol.MountPath,
		FSType:      fsType,
		Encryption:  enc,
		HasSSDCache: hasCache,
		CacheMode:   cacheMode,
		SizeGiB:     sizeGiB,
		RunAt:       now,
		Results:     results,
	}
	if old, ok := m.volBenchmarkRecords[vol.ID]; ok && len(old.Results) > 0 {
		record.PreviousRunAt = old.RunAt
		record.PreviousResults = old.Results
	}
	if err := m.persistVolumeBenchmarkRecordLocked(record); err != nil {
		m.volBenchmarkMu.Unlock()
		m.failVolumeBenchmarkJob(volID, fmt.Errorf("save benchmark result: %w", err))
		return
	}
	var doneSnap *VolumeBenchmarkJob
	if job := m.volBenchmarkJobs[volID]; job != nil {
		job.Status = benchmarkStatusCompleted
		job.Results = results
		job.FinishedAt = now
		job.CurrentTest = ""
		job.CompletedTests = 3
		cp := *job
		doneSnap = &cp
	}
	m.volBenchmarkMu.Unlock()
	if doneSnap != nil {
		jobs.MirrorJob(jobs.Job{
			ID:         doneSnap.ID,
			Zone:       jobs.ZoneStorage,
			Title:      fmt.Sprintf("Volume Benchmark (%s)", vol.Name),
			Phase:      "Completed",
			Type:       "storage_volume_benchmark",
			Service:    "storage",
			Target:     vol.Name,
			Status:     jobs.StatusCompleted,
			Progress:   100,
			FinishedAt: now,
		})
	}
	m.emitChange("volume_benchmark_completed", "info", "Volume benchmark completed",
		fmt.Sprintf("%s: read, write and mixed tests finished (%d GiB).", vol.Name, sizeGiB))
}

func prepareVolumeBenchmarkTarget(mountPath, jobID string) (string, func(), error) {
	if strings.TrimSpace(mountPath) == "" {
		return "", nil, errors.New("volume mount path is empty")
	}
	benchDir := filepath.Join(filepath.Clean(mountPath), volumeBenchmarkDirName)
	if err := os.MkdirAll(benchDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create benchmark directory %s: %w", benchDir, err)
	}
	fileName := strings.TrimSpace(jobID)
	if fileName == "" {
		fileName = shortRandomID("vbench-")
	}
	targetFile := filepath.Join(benchDir, fileName+".bin")
	cleanup := func() {
		_ = os.Remove(targetFile)
		_ = os.Remove(benchDir)
	}
	return targetFile, cleanup, nil
}

func runVolumeFIOBenchmark(targetFile, testType string, sizeGiB int) (*BenchmarkRunResult, error) {
	rw := testType
	if rw == "rw" {
		rw = "randrw"
	}
	started := time.Now().UTC()
	args := []string{
		"--name=puqnas-volume-benchmark",
		"--filename=" + targetFile,
		"--direct=1",
		"--ioengine=libaio",
		"--iodepth=16",
		"--bs=1M",
		fmt.Sprintf("--size=%dG", sizeGiB),
		"--fallocate=none",
		"--numjobs=1",
		"--rw=" + rw,
		"--group_reporting=1",
		"--output-format=json",
	}
	timeout := 10*time.Minute + time.Duration(sizeGiB)*time.Minute
	if timeout > 45*time.Minute {
		timeout = 45 * time.Minute
	}
	out, err := runCommandWithTimeout(timeout, "fio", args...)
	if err != nil {
		return nil, err
	}
	res := &BenchmarkRunResult{TestType: testType, StartedAt: started.Format(time.RFC3339)}
	if err := parseFIOBenchmark(out, res); err != nil {
		return nil, err
	}
	res.DurationMs = time.Since(started).Milliseconds()
	return res, nil
}

func (m *Manager) cleanupOrphanVolumeBenchmarksOnStartup() {
	cfg, err := m.loadConfig()
	if err != nil {
		return
	}
	for _, vol := range cfg.Volumes {
		if strings.TrimSpace(vol.MountPath) == "" {
			continue
		}
		m.volBenchmarkMu.Lock()
		job := m.volBenchmarkJobs[vol.ID]
		active := job != nil && (job.Status == benchmarkStatusQueued || job.Status == benchmarkStatusRunning)
		m.volBenchmarkMu.Unlock()
		if active {
			continue
		}
		mounted, _, _, _ := inspectBtrfsMount(vol.MountPath)
		if !mounted {
			continue
		}
		_ = os.RemoveAll(filepath.Join(filepath.Clean(vol.MountPath), volumeBenchmarkDirName))
	}
}

// VolumeBenchmarkState returns eligibility, live job status, and saved benchmark history for a volume.
func (m *Manager) VolumeBenchmarkState(volID string) (*VolumeBenchmarkState, error) {
	ov, err := m.Overview()
	if err != nil {
		return nil, err
	}
	vol, ok := findVolumeViewInOverview(ov, volID)
	if !ok {
		return nil, fmt.Errorf("volume %q not found", volID)
	}
	hasCache, cacheMode, blockedReason := evaluateVolumeBenchmarkEligibility(vol, ov.SSDCaches)
	totalBytes, freeBytes := vol.TotalBytes, vol.FreeBytes
	if vol.Mounted && (totalBytes == 0 || freeBytes == 0) {
		if t, f, statErr := statfsVolumeSpace(vol.MountPath); statErr == nil {
			totalBytes = t
			freeBytes = f
		}
	}
	fsType := vol.FSType
	if fsType == "" {
		fsType = "btrfs"
	}
	enc := vol.Encryption
	if enc == "" {
		enc = "luks2"
	}
	health := vol.PoolHealthStatus
	if health == "" {
		health = "healthy"
	}

	m.volBenchmarkMu.Lock()
	m.loadVolumeBenchmarkRecordsLocked()
	state := &VolumeBenchmarkState{
		VolumeID:      vol.ID,
		VolumeName:    vol.Name,
		PoolID:        vol.PoolID,
		MountPath:     vol.MountPath,
		FSType:        fsType,
		Encryption:    enc,
		Mounted:       vol.Mounted,
		HealthStatus:  health,
		HasSSDCache:   hasCache,
		CacheMode:     cacheMode,
		TotalBytes:    totalBytes,
		FreeBytes:     freeBytes,
		BlockedReason: blockedReason,
	}
	if job := m.volBenchmarkJobs[vol.ID]; job != nil {
		cp := *job
		cp.Results = append([]BenchmarkRunResult(nil), job.Results...)
		state.Job = &cp
		state.QueuePosition = m.volQueuePositionLocked(vol.ID)
	}
	if record, ok := m.volBenchmarkRecords[vol.ID]; ok {
		cp := record
		state.Record = &cp
	}
	m.volBenchmarkMu.Unlock()
	return state, nil
}

// VolumeBenchmarkOverview returns all active/recent volume benchmark jobs and saved records.
func (m *Manager) VolumeBenchmarkOverview() *VolumeBenchmarkOverview {
	m.volBenchmarkMu.Lock()
	defer m.volBenchmarkMu.Unlock()
	m.loadVolumeBenchmarkRecordsLocked()
	ov := &VolumeBenchmarkOverview{}
	for _, job := range m.volBenchmarkJobs {
		cp := *job
		cp.Results = append([]BenchmarkRunResult(nil), job.Results...)
		cp.QueuePosition = m.volQueuePositionLocked(cp.VolumeID)
		ov.Jobs = append(ov.Jobs, cp)
	}
	for _, record := range m.volBenchmarkRecords {
		ov.Records = append(ov.Records, record)
	}
	return ov
}
