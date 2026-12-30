// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/system"
)

const benchmarkVaultFile = "benchmarks.json"

const (
	benchmarkStatusQueued    = "queued"
	benchmarkStatusRunning   = "running"
	benchmarkStatusCompleted = "completed"
	benchmarkStatusFailed    = "failed"
)

// BenchmarkMetrics is one direction (read or write) of a fio test.
type BenchmarkMetrics struct {
	IOPS           float64 `json:"iops,omitempty"`
	ThroughputMBps float64 `json:"throughput_mbps,omitempty"`
	LatencyMs      float64 `json:"latency_ms,omitempty"`
}

// BenchmarkRunResult stores one test type (read, write, rw) from a run.
type BenchmarkRunResult struct {
	TestType   string           `json:"test_type"`
	StartedAt  string           `json:"started_at"`
	DurationMs int64            `json:"duration_ms"`
	Read       BenchmarkMetrics `json:"read,omitempty"`
	Write      BenchmarkMetrics `json:"write,omitempty"`
	Error      string           `json:"error,omitempty"`
}

// DriveBenchmarkRecord is persisted in benchmarks.json inside vault.luks.
type DriveBenchmarkRecord struct {
	DiskKey         string               `json:"disk_key"`
	Device          string               `json:"device"`
	Model           string               `json:"model,omitempty"`
	Serial          string               `json:"serial,omitempty"`
	ByPath          string               `json:"by_path,omitempty"`
	SizeGiB         int                  `json:"size_gib"`
	RunAt           string               `json:"run_at"`
	Results         []BenchmarkRunResult `json:"results"`
	PreviousRunAt   string               `json:"previous_run_at,omitempty"`
	PreviousResults []BenchmarkRunResult `json:"previous_results,omitempty"`
}

// DriveBenchmarkJob is the live queue/running/completed state for one disk.
type DriveBenchmarkJob struct {
	ID             string               `json:"id"`
	DiskKey        string               `json:"disk_key"`
	DiskID         string               `json:"disk_id,omitempty"`
	DiskName       string               `json:"disk_name"`
	Device         string               `json:"device"`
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

// DriveBenchmarkState is returned to the Benchmark modal for one disk.
type DriveBenchmarkState struct {
	DiskKey       string                `json:"disk_key"`
	DiskName      string                `json:"disk_name"`
	Device        string                `json:"device"`
	SizeBytes     uint64                `json:"size_bytes"`
	FreeBytes     uint64                `json:"free_bytes"`
	Job           *DriveBenchmarkJob    `json:"job,omitempty"`
	Record        *DriveBenchmarkRecord `json:"record,omitempty"`
	QueuePosition int                   `json:"queue_position,omitempty"`
}

// BenchmarkOverview lists all known jobs/records for the global queue view.
type BenchmarkOverview struct {
	Jobs    []DriveBenchmarkJob    `json:"jobs"`
	Records []DriveBenchmarkRecord `json:"records"`
}

type fioIOStats struct {
	IOPS    float64 `json:"iops"`
	BWBytes float64 `json:"bw_bytes"`
	CLatNS  struct {
		Mean float64 `json:"mean"`
	} `json:"clat_ns"`
}

type fioJSONOutput struct {
	Jobs []struct {
		Read  fioIOStats `json:"read"`
		Write fioIOStats `json:"write"`
	} `json:"jobs"`
}

func driveBenchmarkKey(disk *system.DiskInfo) string {
	if disk.DiskUUID != "" {
		return "uuid:" + disk.DiskUUID
	}
	if disk.Serial != "" {
		return "serial:" + disk.Serial
	}
	if disk.ByPath != "" {
		return "path:" + disk.ByPath
	}
	return "name:" + disk.Name
}

var gptFreeSpaceRe = regexp.MustCompile(`Total free space is ([0-9]+) sectors`)

func parseGPTFreeBytesWithBlockSize(out string, logicalBlockSize uint64) (uint64, error) {
	if logicalBlockSize < 512 {
		logicalBlockSize = 512
	}
	m := gptFreeSpaceRe.FindStringSubmatch(out)
	if len(m) != 2 {
		return 0, errors.New("could not determine free GPT space")
	}
	sectors, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return 0, err
	}
	return sectors * logicalBlockSize, nil
}

func parseGPTFreeBytes(out string) (uint64, error) {
	return parseGPTFreeBytesWithBlockSize(out, 512)
}

func gptFreeBytes(diskDev string, logicalBlockSize uint64) (uint64, error) {
	out, err := runCmdOutput("sgdisk", "-p", diskDev)
	if err != nil {
		return 0, err
	}
	return parseGPTFreeBytesWithBlockSize(out, logicalBlockSize)
}

func cleanupStaleBenchmarkPartitions(diskDev string) {
	out, err := runCmdOutput("sgdisk", "-p", diskDev)
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "PUQNAS-BENCH") {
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
		partPath := boot.PartitionPath(diskDev, num)
		_ = runCmd("", nil, "wipefs", "-a", partPath)
		_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), diskDev)
		_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), diskDev)
	}
}

func (m *Manager) cleanupOrphanBenchmarkPartitionsOnStartup() {
	cfg, err := m.loadConfig()
	if err != nil {
		return
	}
	sysInfo := system.CollectSystemInfo()
	for _, d := range sysInfo.Disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		if poolForDisk(cfg, d.DevPath) != nil || cacheForDisk(cfg, d.DevPath, d.DiskUUID) != nil || hotSpareForDiskInfo(cfg, d) != nil {
			continue
		}
		if diskInDataArray(sysInfo.Arrays, d.DevPath) {
			continue
		}
		cleanupStaleBenchmarkPartitions(d.DevPath)
	}
}

func diskInSystemRAID(arrays []system.MDArrayInfo, devPath string) bool {
	for _, arrName := range []string{"md0", "md1"} {
		arr := findArrayByName(arrays, arrName)
		if arr == nil {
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

func (m *Manager) loadBenchmarkRecordsLocked() {
	if m.benchmarkRecordsLoaded {
		return
	}
	m.benchmarkRecordsLoaded = true
	if m.rt == nil {
		return
	}
	data, err := m.rt.ReadVaultFile(benchmarkVaultFile)
	if err != nil || len(data) == 0 {
		return
	}
	var records map[string]DriveBenchmarkRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return
	}
	for k, v := range records {
		m.benchmarkRecords[k] = v
	}
}

func (m *Manager) persistBenchmarkRecordLocked(record DriveBenchmarkRecord) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	m.benchmarkRecords[record.DiskKey] = record
	data, err := json.MarshalIndent(m.benchmarkRecords, "", "  ")
	if err != nil {
		return err
	}
	return m.rt.WriteVaultFile(benchmarkVaultFile, data)
}

func (m *Manager) queuePositionLocked(key string) int {
	for i, k := range m.benchmarkQueue {
		if k == key {
			return i + 1
		}
	}
	return 0
}

func cleanupStaleFreeDrivePartitions(diskDev string) {
	out, err := runCmdOutput("sgdisk", "-p", diskDev)
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "PUQNAS-BENCH") && !strings.Contains(line, "PUQNAS-CACHE") {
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
		_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(num), diskDev)
		_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", num, num), diskDev)
	}
}

// StartDriveBenchmark validates a free initialized disk, queues one job, and
// starts it as soon as one of the two worker slots is free.
func (m *Manager) StartDriveBenchmark(name string, sizeGiB int) (*DriveBenchmarkJob, error) {
	if sizeGiB < 1 || sizeGiB > 100 {
		return nil, errors.New("benchmark size must be between 1 and 100 GiB")
	}
	disk, _, err := m.requireFreeDrive(name)
	if err != nil {
		return nil, err
	}
	sysInfo := system.CollectSystemInfo()
	if !diskInSystemRAID(sysInfo.Arrays, disk.DevPath) {
		return nil, fmt.Errorf("drive %s must be initialized into the 12 GiB system RAID before benchmarking", disk.DevPath)
	}
	cleanupStaleFreeDrivePartitions(disk.DevPath)
	freeBytes, err := gptFreeBytes(disk.DevPath, disk.LogicalBlockSize)
	if err != nil {
		return nil, fmt.Errorf("inspect free space on %s: %w", disk.DevPath, err)
	}
	requiredBytes := uint64(sizeGiB)*1024*1024*1024 + 64*1024*1024
	if requiredBytes > freeBytes {
		return nil, fmt.Errorf("requested %d GiB does not fit on %s: free space is %.1f GiB (need %d GiB plus 64 MiB overhead)", sizeGiB, disk.DevPath, float64(freeBytes)/(1024*1024*1024), sizeGiB)
	}
	key := driveBenchmarkKey(disk)

	m.benchmarkMu.Lock()
	m.loadBenchmarkRecordsLocked()
	if existing := m.benchmarkJobs[key]; existing != nil && (existing.Status == benchmarkStatusQueued || existing.Status == benchmarkStatusRunning) {
		m.benchmarkMu.Unlock()
		return nil, errors.New("a benchmark is already running or queued for this drive")
	}
	job := &DriveBenchmarkJob{
		ID:         shortRandomID("bench-"),
		DiskKey:    key,
		DiskID:     disk.DiskUUID,
		DiskName:   disk.Name,
		Device:     disk.DevPath,
		SizeGiB:    sizeGiB,
		Status:     benchmarkStatusQueued,
		TotalTests: 3,
	}
	m.benchmarkJobs[key] = job
	m.benchmarkQueue = append(m.benchmarkQueue, key)
	job.QueuePosition = m.queuePositionLocked(key)
	cp := *job
	m.benchmarkMu.Unlock()

	m.pumpBenchmarkQueue()
	return &cp, nil
}

func (m *Manager) pumpBenchmarkQueue() {
	for {
		m.benchmarkMu.Lock()
		if m.benchmarkRunning >= m.benchmarkMaxConcurrent || len(m.benchmarkQueue) == 0 {
			m.benchmarkMu.Unlock()
			return
		}
		key := m.benchmarkQueue[0]
		m.benchmarkQueue = m.benchmarkQueue[1:]
		job := m.benchmarkJobs[key]
		if job == nil {
			m.benchmarkMu.Unlock()
			continue
		}
		job.Status = benchmarkStatusRunning
		job.StartedAt = time.Now().UTC().Format(time.RFC3339)
		job.QueuePosition = 0
		m.benchmarkRunning++
		m.benchmarkMu.Unlock()
		go m.runDriveBenchmark(key)
	}
}

func (m *Manager) updateBenchmarkJob(key, current string, completed int) {
	var snap *DriveBenchmarkJob
	m.benchmarkMu.Lock()
	if job := m.benchmarkJobs[key]; job != nil {
		job.CurrentTest = current
		job.CompletedTests = completed
		cp := *job
		snap = &cp
	}
	m.benchmarkMu.Unlock()
	if snap != nil {
		jobs.MirrorJob(jobs.Job{
			ID:        snap.ID,
			Zone:      jobs.ZoneStorage,
			Title:     fmt.Sprintf("Drive Benchmark (%s)", snap.DiskName),
			Phase:     fmt.Sprintf("Running %s (%d/3)", current, completed+1),
			Type:      "storage_drive_benchmark",
			Service:   "storage",
			Target:    snap.DiskName,
			Status:    jobs.StatusRunning,
			Progress:  (completed * 100) / 3,
			StartedAt: snap.StartedAt,
		})
	}
}

func (m *Manager) failBenchmarkJob(key string, err error) {
	var snap *DriveBenchmarkJob
	m.benchmarkMu.Lock()
	if job := m.benchmarkJobs[key]; job != nil {
		job.Status = benchmarkStatusFailed
		job.Error = err.Error()
		job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		job.CurrentTest = ""
		cp := *job
		snap = &cp
	}
	m.benchmarkMu.Unlock()
	if snap != nil {
		jobs.MirrorJob(jobs.Job{
			ID:         snap.ID,
			Zone:       jobs.ZoneStorage,
			Title:      fmt.Sprintf("Drive Benchmark (%s)", snap.DiskName),
			Phase:      "Failed",
			Type:       "storage_drive_benchmark",
			Service:    "storage",
			Target:     snap.DiskName,
			Status:     jobs.StatusFailed,
			Error:      err.Error(),
			FinishedAt: snap.FinishedAt,
		})
	}
	m.emitChange("benchmark_failed", "error", "Drive benchmark failed", err.Error())
}

func (m *Manager) runDriveBenchmark(key string) {
	defer func() {
		m.benchmarkMu.Lock()
		if m.benchmarkRunning > 0 {
			m.benchmarkRunning--
		}
		m.benchmarkMu.Unlock()
		m.pumpBenchmarkQueue()
	}()

	m.benchmarkMu.Lock()
	job := m.benchmarkJobs[key]
	var diskName, diskID string
	var sizeGiB int
	if job != nil {
		diskName = job.DiskName
		diskID = job.DiskID
		sizeGiB = job.SizeGiB
	}
	m.benchmarkMu.Unlock()
	if job == nil {
		return
	}

	resolveName := diskName
	if diskID != "" {
		sysInfo := system.CollectSystemInfo()
		for _, d := range sysInfo.Disks {
			if d.DiskUUID == diskID {
				resolveName = d.Name
				break
			}
		}
	}
	disk, _, err := m.requireFreeDriveEx(resolveName, true)
	if err != nil {
		m.failBenchmarkJob(key, err)
		return
	}
	sysInfo := system.CollectSystemInfo()
	if !diskInSystemRAID(sysInfo.Arrays, disk.DevPath) {
		m.failBenchmarkJob(key, fmt.Errorf("drive %s is no longer initialized in the 12 GiB system RAID", disk.DevPath))
		return
	}
	freeBytes, err := gptFreeBytes(disk.DevPath, disk.LogicalBlockSize)
	if err != nil {
		m.failBenchmarkJob(key, fmt.Errorf("inspect free space on %s: %w", disk.DevPath, err))
		return
	}
	requiredBytes := uint64(sizeGiB)*1024*1024*1024 + 64*1024*1024
	if requiredBytes > freeBytes {
		m.failBenchmarkJob(key, fmt.Errorf("requested %d GiB no longer fits on %s", sizeGiB, disk.DevPath))
		return
	}
	target, cleanup, err := m.prepareBenchmarkTarget(disk, sizeGiB)
	if err != nil {
		m.failBenchmarkJob(key, err)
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
		m.updateBenchmarkJob(key, testType, i)
		res, err := runFIOBenchmark(target, testType, sizeGiB)
		if err != nil {
			runCleanup()
			m.failBenchmarkJob(key, fmt.Errorf("%s test: %w", testType, err))
			return
		}
		results = append(results, *res)
		m.benchmarkMu.Lock()
		if job := m.benchmarkJobs[key]; job != nil {
			job.Results = append([]BenchmarkRunResult(nil), results...)
			job.CompletedTests = i + 1
		}
		m.benchmarkMu.Unlock()
	}
	m.updateBenchmarkJob(key, "", 3)
	// Remove temporary PUQNAS-BENCH partition before reporting job completion
	// so callers immediately observe restored free space and an unlocked disk.
	runCleanup()

	now := time.Now().UTC().Format(time.RFC3339)
	m.benchmarkMu.Lock()
	m.loadBenchmarkRecordsLocked()
	record := DriveBenchmarkRecord{
		DiskKey: key,
		Device:  disk.DevPath,
		Model:   disk.Model,
		Serial:  disk.Serial,
		ByPath:  disk.ByPath,
		SizeGiB: sizeGiB,
		RunAt:   now,
		Results: results,
	}
	if old, ok := m.benchmarkRecords[key]; ok && len(old.Results) > 0 {
		record.PreviousRunAt = old.RunAt
		record.PreviousResults = old.Results
	}
	if err := m.persistBenchmarkRecordLocked(record); err != nil {
		m.benchmarkMu.Unlock()
		m.failBenchmarkJob(key, fmt.Errorf("save benchmark result: %w", err))
		return
	}
	var doneSnap *DriveBenchmarkJob
	if job := m.benchmarkJobs[key]; job != nil {
		job.Status = benchmarkStatusCompleted
		job.Results = results
		job.FinishedAt = now
		job.CurrentTest = ""
		job.CompletedTests = 3
		cp := *job
		doneSnap = &cp
	}
	m.benchmarkMu.Unlock()
	if doneSnap != nil {
		jobs.MirrorJob(jobs.Job{
			ID:         doneSnap.ID,
			Zone:       jobs.ZoneStorage,
			Title:      fmt.Sprintf("Drive Benchmark (%s)", doneSnap.DiskName),
			Phase:      "Completed",
			Type:       "storage_drive_benchmark",
			Service:    "storage",
			Target:     doneSnap.DiskName,
			Status:     jobs.StatusCompleted,
			Progress:   100,
			FinishedAt: now,
		})
	}
	m.emitChange("benchmark_completed", "info", "Drive benchmark completed", fmt.Sprintf("%s: read, write and mixed tests finished.", disk.DevPath))
}

// prepareBenchmarkTarget creates a temporary GPT partition in free space so a
// system-RAID member can be benchmarked without touching p1/p2 or any pool.
func (m *Manager) prepareBenchmarkTarget(disk *system.DiskInfo, sizeGiB int) (string, func(), error) {
	cleanupStaleBenchmarkPartitions(disk.DevPath)
	sizeMiB := uint64(sizeGiB)*1024 + 64
	partPath, err := appendGPTPartition(disk.DevPath, sizeMiB, "PUQNAS-BENCH")
	if err != nil {
		return "", nil, fmt.Errorf("create temporary benchmark partition on %s: %w", disk.DevPath, err)
	}
	_, partNum := partitionDiskAndNumber(partPath)
	cleanup := func() {
		_ = runCmd("", nil, "wipefs", "-a", partPath)
		_ = runCmd("", nil, "sgdisk", "-d", strconv.Itoa(partNum), disk.DevPath)
		_ = runCmd("", nil, "partx", "-d", "--nr", fmt.Sprintf("%d:%d", partNum, partNum), disk.DevPath)
	}
	return partPath, cleanup, nil
}

func runFIOBenchmark(target, testType string, sizeGiB int) (*BenchmarkRunResult, error) {
	rw := testType
	if rw == "rw" {
		rw = "randrw"
	}
	started := time.Now().UTC()
	args := []string{
		"--name=puqnas-benchmark",
		"--filename=" + target,
		"--direct=1",
		"--ioengine=libaio",
		"--iodepth=16",
		"--bs=1M",
		fmt.Sprintf("--size=%dG", sizeGiB),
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

func parseFIOBenchmark(out string, res *BenchmarkRunResult) error {
	var parsed fioJSONOutput
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		return fmt.Errorf("parse fio output: %w", err)
	}
	if len(parsed.Jobs) == 0 {
		return errors.New("fio returned no jobs")
	}
	read := parsed.Jobs[0].Read
	write := parsed.Jobs[0].Write
	res.Read = BenchmarkMetrics{
		IOPS:           read.IOPS,
		ThroughputMBps: read.BWBytes / (1024 * 1024),
		LatencyMs:      read.CLatNS.Mean / 1e6,
	}
	res.Write = BenchmarkMetrics{
		IOPS:           write.IOPS,
		ThroughputMBps: write.BWBytes / (1024 * 1024),
		LatencyMs:      write.CLatNS.Mean / 1e6,
	}
	return nil
}

// DriveBenchmarkState returns the saved record and live job for one disk.
func (m *Manager) DriveBenchmarkState(name string) (*DriveBenchmarkState, error) {
	disk, _, err := m.resolveDrive(name)
	if err != nil {
		return nil, err
	}
	free, freeErr := gptFreeBytes(disk.DevPath, disk.LogicalBlockSize)
	key := driveBenchmarkKey(disk)
	m.benchmarkMu.Lock()
	m.loadBenchmarkRecordsLocked()
	state := &DriveBenchmarkState{DiskKey: key, DiskName: disk.Name, Device: disk.DevPath, SizeBytes: disk.SizeBytes}
	if freeErr == nil {
		state.FreeBytes = free
	}
	if job := m.benchmarkJobs[key]; job != nil {
		cp := *job
		cp.Results = append([]BenchmarkRunResult(nil), job.Results...)
		state.Job = &cp
		state.QueuePosition = m.queuePositionLocked(key)
	}
	if record, ok := m.benchmarkRecords[key]; ok {
		cp := record
		state.Record = &cp
	}
	m.benchmarkMu.Unlock()
	return state, nil
}

// BenchmarkOverview returns all live jobs and saved records for the global queue.
func (m *Manager) BenchmarkOverview() *BenchmarkOverview {
	m.benchmarkMu.Lock()
	defer m.benchmarkMu.Unlock()
	m.loadBenchmarkRecordsLocked()
	ov := &BenchmarkOverview{}
	for _, job := range m.benchmarkJobs {
		cp := *job
		cp.Results = append([]BenchmarkRunResult(nil), job.Results...)
		cp.QueuePosition = m.queuePositionLocked(cp.DiskKey)
		ov.Jobs = append(ov.Jobs, cp)
	}
	for _, record := range m.benchmarkRecords {
		ov.Records = append(ov.Records, record)
	}
	return ov
}
