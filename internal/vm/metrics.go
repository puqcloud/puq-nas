// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

const (
	metricsFileMagic   = "PUQVMM01"
	metricsFileVersion = uint32(1)
	metricsTierCount   = 4
	metricsRecordBytes = 104
)

type metricTierSpec struct {
	stepSec   int64
	maxPoints int
}

var metricTiers = [metricsTierCount]metricTierSpec{
	{stepSec: 10, maxPoints: 360},   // Tier 0: 1 hour @ 10s
	{stepSec: 60, maxPoints: 1440},  // Tier 1: 24 hours @ 1m
	{stepSec: 900, maxPoints: 2880}, // Tier 2: 30 days @ 15m (used for week & month)
	{stepSec: 7200, maxPoints: 4380}, // Tier 3: 365 days @ 2h
}

type metricBucket struct {
	Timestamp        int64
	Samples          uint32
	CPUAvg           float32
	CPUMax           float32
	MemUsedAvg       uint64
	MemUsedMax       uint64
	MemLimit         uint64
	NetRxAvg         uint64
	NetRxMax         uint64
	NetTxAvg         uint64
	NetTxMax         uint64
	DiskReadAvg      uint64
	DiskReadMax      uint64
	DiskWriteAvg     uint64
	DiskWriteMax     uint64
	DiskReadIOPSAvg  uint32
	DiskReadIOPSMax  uint32
	DiskWriteIOPSAvg uint32
	DiskWriteIOPSMax uint32
}

type vmMetricsTracker struct {
	loaded        bool
	dirty         bool
	hadFileOnDisk bool
	tiers         [metricsTierCount][]metricBucket
}

// VMMetricPoint is the JSON-serializable historical telemetry point returned to the Web UI.
type VMMetricPoint struct {
	Timestamp        int64   `json:"ts"`
	CPUAvg           float64 `json:"cpu_avg"`
	CPUMax           float64 `json:"cpu_max"`
	MemUsedAvg       uint64  `json:"mem_used_avg"`
	MemUsedMax       uint64  `json:"mem_used_max"`
	MemLimit         uint64  `json:"mem_limit"`
	NetRxAvg         uint64  `json:"net_rx_avg"`
	NetRxMax         uint64  `json:"net_rx_max"`
	NetTxAvg         uint64  `json:"net_tx_avg"`
	NetTxMax         uint64  `json:"net_tx_max"`
	DiskReadAvg      uint64  `json:"disk_read_avg"`
	DiskReadMax      uint64  `json:"disk_read_max"`
	DiskWriteAvg     uint64  `json:"disk_write_avg"`
	DiskWriteMax     uint64  `json:"disk_write_max"`
	DiskReadIOPSAvg  uint64  `json:"disk_read_iops_avg"`
	DiskReadIOPSMax  uint64  `json:"disk_read_iops_max"`
	DiskWriteIOPSAvg uint64  `json:"disk_write_iops_avg"`
	DiskWriteIOPSMax uint64  `json:"disk_write_iops_max"`
}

// VMMetricsResponse is returned by GET /api/v1/vms/{id}/metrics.
type VMMetricsResponse struct {
	VMUUID           string          `json:"vm_uuid"`
	Timeframe        string          `json:"timeframe"`
	Enabled          bool            `json:"enabled"`
	GlobalEnabled    bool            `json:"global_enabled"`
	StatsMode        string          `json:"stats_mode"`
	RetentionDays    int             `json:"retention_days"`
	StepSeconds      int64           `json:"step_seconds"`
	Points           []VMMetricPoint `json:"points"`
}

func (m *Manager) isVMStatsEnabled(vmUUID string) (effective, global bool, mode string, retentionDays int, vmDir string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	global = m.settings.EffectiveStatsEnabled()
	retentionDays = m.settings.EffectiveStatsRetentionDays()
	cfg := m.vms[vmUUID]
	if cfg == nil {
		return global, global, "inherit", retentionDays, ""
	}
	vmDir, _ = m.resolveVMDirLocked(cfg)
	mode = strings.ToLower(strings.TrimSpace(cfg.Options.StatsMode))
	switch mode {
	case "enabled":
		effective = true
	case "disabled":
		effective = false
	default:
		mode = "inherit"
		effective = global
	}
	return effective, global, mode, retentionDays, vmDir
}

func (m *Manager) getOrInitTrackerLocked(vmUUID, vmDir string) *vmMetricsTracker {
	if m.metrics == nil {
		m.metrics = make(map[string]*vmMetricsTracker)
	}
	tr, ok := m.metrics[vmUUID]
	if !ok {
		tr = &vmMetricsTracker{}
		m.metrics[vmUUID] = tr
	}
	if !tr.loaded {
		tr.loaded = true
		if vmDir != "" {
			p := filepath.Join(vmDir, "stats", "metrics.bin")
			if loadedTiers, found, err := loadMetricsBinary(p); err == nil && found {
				tr.tiers = loadedTiers
				tr.hadFileOnDisk = true
			}
		}
	}
	return tr
}

func (m *Manager) detectManualDeletionLocked(tr *vmMetricsTracker, vmDir string) {
	if vmDir == "" || !tr.hadFileOnDisk {
		return
	}
	p := filepath.Join(vmDir, "stats", "metrics.bin")
	if _, err := os.Stat(p); os.IsNotExist(err) {
		for i := range tr.tiers {
			tr.tiers[i] = nil
		}
		tr.hadFileOnDisk = false
		tr.dirty = false
	}
}

func pruneTrackerRetention(tr *vmMetricsTracker, nowSec int64, retentionDays int) {
	cutoff := nowSec - int64(retentionDays)*86400
	for i := range tr.tiers {
		arr := tr.tiers[i]
		if len(arr) == 0 {
			continue
		}
		firstValid := 0
		for firstValid < len(arr) && arr[firstValid].Timestamp < cutoff {
			firstValid++
		}
		if firstValid > 0 {
			arr = append([]metricBucket(nil), arr[firstValid:]...)
		}
		maxPts := metricTiers[i].maxPoints
		if len(arr) > maxPts {
			arr = append([]metricBucket(nil), arr[len(arr)-maxPts:]...)
		}
		tr.tiers[i] = arr
	}
}

func (m *Manager) recordVMMetricSample(vmUUID string, now time.Time, cpuPct float64, memUsed, memLimit, netRx, netTx, diskReadBps, diskWriteBps, diskReadIOPS, diskWriteIOPS uint64) {
	effective, _, _, retentionDays, vmDir := m.isVMStatsEnabled(vmUUID)
	if !effective {
		return
	}
	nowSec := now.Unix()
	if cpuPct < 0 {
		cpuPct = 0
	} else if cpuPct > 100 {
		cpuPct = 100
	}

	m.metricsMu.Lock()
	defer m.metricsMu.Unlock()

	tr := m.getOrInitTrackerLocked(vmUUID, vmDir)
	m.detectManualDeletionLocked(tr, vmDir)

	rIOPS := uint32(min(diskReadIOPS, uint64(^uint32(0))))
	wIOPS := uint32(min(diskWriteIOPS, uint64(^uint32(0))))

	for i, spec := range metricTiers {
		bucketTs := (nowSec / spec.stepSec) * spec.stepSec
		arr := tr.tiers[i]
		if len(arr) > 0 && arr[len(arr)-1].Timestamp == bucketTs {
			b := &arr[len(arr)-1]
			n := uint64(b.Samples)
			n1 := n + 1
			b.Samples++
			b.CPUAvg = float32((float64(b.CPUAvg)*float64(n) + cpuPct) / float64(n1))
			if float32(cpuPct) > b.CPUMax {
				b.CPUMax = float32(cpuPct)
			}
			b.MemUsedAvg = (b.MemUsedAvg*n + memUsed) / n1
			if memUsed > b.MemUsedMax {
				b.MemUsedMax = memUsed
			}
			b.MemLimit = memLimit
			b.NetRxAvg = (b.NetRxAvg*n + netRx) / n1
			if netRx > b.NetRxMax {
				b.NetRxMax = netRx
			}
			b.NetTxAvg = (b.NetTxAvg*n + netTx) / n1
			if netTx > b.NetTxMax {
				b.NetTxMax = netTx
			}
			b.DiskReadAvg = (b.DiskReadAvg*n + diskReadBps) / n1
			if diskReadBps > b.DiskReadMax {
				b.DiskReadMax = diskReadBps
			}
			b.DiskWriteAvg = (b.DiskWriteAvg*n + diskWriteBps) / n1
			if diskWriteBps > b.DiskWriteMax {
				b.DiskWriteMax = diskWriteBps
			}
			b.DiskReadIOPSAvg = uint32((uint64(b.DiskReadIOPSAvg)*n + uint64(rIOPS)) / n1)
			if rIOPS > b.DiskReadIOPSMax {
				b.DiskReadIOPSMax = rIOPS
			}
			b.DiskWriteIOPSAvg = uint32((uint64(b.DiskWriteIOPSAvg)*n + uint64(wIOPS)) / n1)
			if wIOPS > b.DiskWriteIOPSMax {
				b.DiskWriteIOPSMax = wIOPS
			}
		} else {
			arr = append(arr, metricBucket{
				Timestamp:        bucketTs,
				Samples:          1,
				CPUAvg:           float32(cpuPct),
				CPUMax:           float32(cpuPct),
				MemUsedAvg:       memUsed,
				MemUsedMax:       memUsed,
				MemLimit:         memLimit,
				NetRxAvg:         netRx,
				NetRxMax:         netRx,
				NetTxAvg:         netTx,
				NetTxMax:         netTx,
				DiskReadAvg:      diskReadBps,
				DiskReadMax:      diskReadBps,
				DiskWriteAvg:     diskWriteBps,
				DiskWriteMax:     diskWriteBps,
				DiskReadIOPSAvg:  rIOPS,
				DiskReadIOPSMax:  rIOPS,
				DiskWriteIOPSAvg: wIOPS,
				DiskWriteIOPSMax: wIOPS,
			})
			tr.tiers[i] = arr
		}
	}

	pruneTrackerRetention(tr, nowSec, retentionDays)
	tr.dirty = true
}

func (m *Manager) metricsFlushLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			m.flushAllDirtyVMMetrics()
			return
		case <-ticker.C:
			m.flushAllDirtyVMMetrics()
		}
	}
}

func (m *Manager) flushAllDirtyVMMetrics() {
	m.metricsMu.Lock()
	var ids []string
	for id, tr := range m.metrics {
		if tr != nil && tr.dirty {
			ids = append(ids, id)
		}
	}
	m.metricsMu.Unlock()
	for _, id := range ids {
		m.flushVMMetrics(id)
	}
}

func (m *Manager) flushVMMetrics(vmUUID string) {
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	var vmDir string
	onBtrfs := false
	if cfg != nil {
		vmDir, _ = m.resolveVMDirLocked(cfg)
		if ds := m.datastores[cfg.StorageID]; ds != nil && ds.Type == "local_btrfs" {
			onBtrfs = true
		}
	}
	retentionDays := m.settings.EffectiveStatsRetentionDays()
	m.mu.RUnlock()
	if vmDir == "" {
		return
	}

	m.metricsMu.Lock()
	tr := m.metrics[vmUUID]
	if tr == nil || !tr.dirty {
		m.metricsMu.Unlock()
		return
	}
	m.detectManualDeletionLocked(tr, vmDir)
	if !tr.dirty {
		m.metricsMu.Unlock()
		return
	}
	pruneTrackerRetention(tr, time.Now().Unix(), retentionDays)
	var tiersCopy [metricsTierCount][]metricBucket
	for i := range tr.tiers {
		if len(tr.tiers[i]) > 0 {
			tiersCopy[i] = append([]metricBucket(nil), tr.tiers[i]...)
		}
	}
	m.metricsMu.Unlock()

	statsDir := filepath.Join(vmDir, "stats")
	if err := os.MkdirAll(statsDir, 0o755); err != nil {
		return
	}
	if onBtrfs {
		_ = storage.EnsureNOCOWDir(statsDir)
	}
	if err := saveMetricsBinary(filepath.Join(statsDir, "metrics.bin"), tiersCopy); err == nil {
		m.metricsMu.Lock()
		if cur := m.metrics[vmUUID]; cur != nil {
			cur.dirty = false
			cur.hadFileOnDisk = true
		}
		m.metricsMu.Unlock()
	}
}

// QueryVMMetrics returns historical telemetry for a VM over "hour", "day", "week", "month", or "year".
func (m *Manager) QueryVMMetrics(vmUUID, timeframe string) (VMMetricsResponse, error) {
	effective, global, mode, retentionDays, vmDir := m.isVMStatsEnabled(vmUUID)

	m.mu.RLock()
	_, exists := m.vms[vmUUID]
	m.mu.RUnlock()
	if !exists {
		return VMMetricsResponse{}, fmt.Errorf("VM %s not found", vmUUID)
	}

	tf := strings.ToLower(strings.TrimSpace(timeframe))
	tierIdx := 0
	windowSec := int64(3600)
	switch tf {
	case "day":
		tierIdx = 1
		windowSec = 86400
	case "week":
		tierIdx = 2
		windowSec = 7 * 86400
	case "month":
		tierIdx = 2
		windowSec = 30 * 86400
	case "year":
		tierIdx = 3
		windowSec = 365 * 86400
	default:
		tf = "hour"
		tierIdx = 0
		windowSec = 3600
	}

	m.metricsMu.Lock()
	tr := m.getOrInitTrackerLocked(vmUUID, vmDir)
	m.detectManualDeletionLocked(tr, vmDir)
	nowSec := time.Now().Unix()
	pruneTrackerRetention(tr, nowSec, retentionDays)
	cutoff := nowSec - windowSec
	src := tr.tiers[tierIdx]
	points := make([]VMMetricPoint, 0, len(src))
	for _, b := range src {
		if b.Timestamp < cutoff {
			continue
		}
		points = append(points, VMMetricPoint{
			Timestamp:        b.Timestamp,
			CPUAvg:           float64(b.CPUAvg),
			CPUMax:           float64(b.CPUMax),
			MemUsedAvg:       b.MemUsedAvg,
			MemUsedMax:       b.MemUsedMax,
			MemLimit:         b.MemLimit,
			NetRxAvg:         b.NetRxAvg,
			NetRxMax:         b.NetRxMax,
			NetTxAvg:         b.NetTxAvg,
			NetTxMax:         b.NetTxMax,
			DiskReadAvg:      b.DiskReadAvg,
			DiskReadMax:      b.DiskReadMax,
			DiskWriteAvg:     b.DiskWriteAvg,
			DiskWriteMax:     b.DiskWriteMax,
			DiskReadIOPSAvg:  uint64(b.DiskReadIOPSAvg),
			DiskReadIOPSMax:  uint64(b.DiskReadIOPSMax),
			DiskWriteIOPSAvg: uint64(b.DiskWriteIOPSAvg),
			DiskWriteIOPSMax: uint64(b.DiskWriteIOPSMax),
		})
	}
	m.metricsMu.Unlock()

	return VMMetricsResponse{
		VMUUID:        vmUUID,
		Timeframe:     tf,
		Enabled:       effective,
		GlobalEnabled: global,
		StatsMode:     mode,
		RetentionDays: retentionDays,
		StepSeconds:   metricTiers[tierIdx].stepSec,
		Points:        points,
	}, nil
}

// ClearVMMetrics removes in-RAM and on-disk historical statistics for a single VM.
func (m *Manager) ClearVMMetrics(vmUUID string) error {
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	var vmDir string
	if cfg != nil {
		vmDir, _ = m.resolveVMDirLocked(cfg)
	}
	m.mu.RUnlock()
	if cfg == nil {
		return fmt.Errorf("VM %s not found", vmUUID)
	}

	m.metricsMu.Lock()
	if m.metrics != nil {
		delete(m.metrics, vmUUID)
	}
	m.metricsMu.Unlock()

	if vmDir != "" {
		_ = os.RemoveAll(filepath.Join(vmDir, "stats"))
	}
	return nil
}

// ClearAllVMMetrics removes in-RAM and on-disk historical statistics across all VMs.
func (m *Manager) ClearAllVMMetrics() int {
	m.mu.RLock()
	dirs := make([]string, 0, len(m.vms))
	for _, cfg := range m.vms {
		if cfg == nil {
			continue
		}
		if d, err := m.resolveVMDirLocked(cfg); err == nil && d != "" {
			dirs = append(dirs, d)
		}
	}
	m.mu.RUnlock()

	m.metricsMu.Lock()
	m.metrics = make(map[string]*vmMetricsTracker)
	m.metricsMu.Unlock()

	cleared := 0
	for _, d := range dirs {
		statsDir := filepath.Join(d, "stats")
		if _, err := os.Stat(statsDir); err == nil {
			if os.RemoveAll(statsDir) == nil {
				cleared++
			}
		}
	}
	return cleared
}

func saveMetricsBinary(path string, tiers [metricsTierCount][]metricBucket) error {
	var buf bytes.Buffer
	buf.WriteString(metricsFileMagic)
	_ = binary.Write(&buf, binary.LittleEndian, metricsFileVersion)
	for i := 0; i < metricsTierCount; i++ {
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(tiers[i])))
	}
	for i := 0; i < metricsTierCount; i++ {
		for _, b := range tiers[i] {
			_ = binary.Write(&buf, binary.LittleEndian, b.Timestamp)
			_ = binary.Write(&buf, binary.LittleEndian, b.Samples)
			_ = binary.Write(&buf, binary.LittleEndian, b.CPUAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.CPUMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.MemUsedAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.MemUsedMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.MemLimit)
			_ = binary.Write(&buf, binary.LittleEndian, b.NetRxAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.NetRxMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.NetTxAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.NetTxMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskReadAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskReadMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskWriteAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskWriteMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskReadIOPSAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskReadIOPSMax)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskWriteIOPSAvg)
			_ = binary.Write(&buf, binary.LittleEndian, b.DiskWriteIOPSMax)
		}
	}
	sum := crc32.ChecksumIEEE(buf.Bytes())
	_ = binary.Write(&buf, binary.LittleEndian, sum)

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadMetricsBinary(path string) (tiers [metricsTierCount][]metricBucket, found bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return tiers, false, nil
		}
		return tiers, false, err
	}
	headerLen := len(metricsFileMagic) + 4 + metricsTierCount*4
	if len(raw) < headerLen+4 {
		return tiers, false, errors.New("metrics file too short")
	}
	if string(raw[:len(metricsFileMagic)]) != metricsFileMagic {
		return tiers, false, errors.New("invalid metrics file magic")
	}
	wantSum := binary.LittleEndian.Uint32(raw[len(raw)-4:])
	gotSum := crc32.ChecksumIEEE(raw[:len(raw)-4])
	if wantSum != gotSum {
		return tiers, false, errors.New("metrics file checksum mismatch")
	}
	r := bytes.NewReader(raw[len(metricsFileMagic) : len(raw)-4])
	var ver uint32
	if err := binary.Read(r, binary.LittleEndian, &ver); err != nil || ver != metricsFileVersion {
		return tiers, false, errors.New("unsupported metrics file version")
	}
	var counts [metricsTierCount]uint32
	for i := 0; i < metricsTierCount; i++ {
		if err := binary.Read(r, binary.LittleEndian, &counts[i]); err != nil {
			return tiers, false, err
		}
		if int(counts[i]) > metricTiers[i].maxPoints*2 {
			return tiers, false, errors.New("corrupt tier count")
		}
	}
	for i := 0; i < metricsTierCount; i++ {
		n := int(counts[i])
		if n == 0 {
			continue
		}
		arr := make([]metricBucket, n)
		for j := 0; j < n; j++ {
			b := &arr[j]
			if err := binary.Read(r, binary.LittleEndian, &b.Timestamp); err != nil {
				return tiers, false, err
			}
			_ = binary.Read(r, binary.LittleEndian, &b.Samples)
			_ = binary.Read(r, binary.LittleEndian, &b.CPUAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.CPUMax)
			_ = binary.Read(r, binary.LittleEndian, &b.MemUsedAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.MemUsedMax)
			_ = binary.Read(r, binary.LittleEndian, &b.MemLimit)
			_ = binary.Read(r, binary.LittleEndian, &b.NetRxAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.NetRxMax)
			_ = binary.Read(r, binary.LittleEndian, &b.NetTxAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.NetTxMax)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskReadAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskReadMax)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskWriteAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskWriteMax)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskReadIOPSAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskReadIOPSMax)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskWriteIOPSAvg)
			_ = binary.Read(r, binary.LittleEndian, &b.DiskWriteIOPSMax)
		}
		tiers[i] = arr
	}
	return tiers, true, nil
}
