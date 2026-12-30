// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	wipeMethodZero     = "zero"
	wipeMethodOne      = "one"
	wipeMethodRandom   = "random"
	wipeMethodDoD3Pass = "dod_5220_22_m"

	wipeBufSize         = 1 << 20 // 1 MiB aligned I/O buffer
	maxConcurrentWipes  = 4
)

// WipeJob tracks an asynchronous software disk overwrite and verification job.
type WipeJob struct {
	ID             string  `json:"id"`
	DiskName       string  `json:"disk_name"`
	DevPath        string  `json:"dev_path"`
	Model          string  `json:"model,omitempty"`
	Serial         string  `json:"serial,omitempty"`
	SizeBytes      uint64  `json:"size_bytes"`
	Method         string  `json:"method"`
	Verify         bool    `json:"verify"`
	Status         string  `json:"status"` // running | completed | cancelled | failed
	PassIndex      int     `json:"pass_index"`
	PassTotal      int     `json:"pass_total"`
	PassLabel      string  `json:"pass_label"`
	PassPercent    int     `json:"pass_percent"`
	OverallPercent int     `json:"overall_percent"`
	BytesWritten   uint64  `json:"bytes_written"`
	SpeedMBps      float64 `json:"speed_mbps"`
	ETASec         int64   `json:"eta_sec"`
	Verified       bool    `json:"verified"`
	StartedAt      string  `json:"started_at"`
	FinishedAt     string  `json:"finished_at,omitempty"`
	Error          string  `json:"error,omitempty"`
}

type wipePassSpec struct {
	kind  string // "zero" | "one" | "random"
	label string
}

func buildWipePasses(method string, verify bool) ([]wipePassSpec, bool, error) {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case wipeMethodZero:
		return []wipePassSpec{{kind: "zero", label: "Pass 1/1: Writing 0x00"}}, verify, nil
	case wipeMethodOne:
		return []wipePassSpec{{kind: "one", label: "Pass 1/1: Writing 0xFF"}}, verify, nil
	case wipeMethodRandom:
		return []wipePassSpec{{kind: "random", label: "Pass 1/1: Writing random data"}}, verify, nil
	case wipeMethodDoD3Pass:
		return []wipePassSpec{
			{kind: "zero", label: "Pass 1/3: Writing 0x00"},
			{kind: "one", label: "Pass 2/3: Writing 0xFF"},
			{kind: "random", label: "Pass 3/3: Writing random data"},
		}, true, nil
	default:
		return nil, false, fmt.Errorf("unsupported software wipe method %q", method)
	}
}

func newDeterministicCTRStream(seedKey [32]byte) (cipher.Stream, error) {
	block, err := aes.NewCipher(seedKey[:])
	if err != nil {
		return nil, err
	}
	iv := make([]byte, aes.BlockSize)
	binary.BigEndian.PutUint64(iv[8:], 1)
	return cipher.NewCTR(block, iv), nil
}

func executeWipeOnTarget(
	ctx context.Context,
	targetPath string,
	totalBytes uint64,
	method string,
	verify bool,
	onProgress func(passIdx, passTotal int, label string, passPct, overallPct int, written uint64, speedMBps float64, etaSec int64),
) (bool, error) {
	passes, doVerify, err := buildWipePasses(method, verify)
	if err != nil {
		return false, err
	}
	if totalBytes == 0 {
		return false, errors.New("target device reported zero size")
	}

	totalSteps := len(passes)
	if doVerify {
		totalSteps++
	}

	f, err := os.OpenFile(targetPath, os.O_RDWR, 0)
	if err != nil {
		return false, fmt.Errorf("open %s: %w", targetPath, err)
	}
	defer f.Close()

	var seedKey [32]byte
	if _, err := rand.Read(seedKey[:]); err != nil {
		return false, fmt.Errorf("generate ephemeral random key: %w", err)
	}
	defer func() {
		for i := range seedKey {
			seedKey[i] = 0
		}
	}()

	buf := make([]byte, wipeBufSize)
	readBuf := make([]byte, wipeBufSize)
	var lastKind string

	for pIdx, p := range passes {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return false, err
		}
		var stream cipher.Stream
		switch p.kind {
		case "zero":
			clear(buf)
		case "one":
			for i := range buf {
				buf[i] = 0xFF
			}
		case "random":
			stream, err = newDeterministicCTRStream(seedKey)
			if err != nil {
				return false, err
			}
		}
		lastKind = p.kind

		passStart := time.Now()
		lastEmit := time.Time{}
		var offset uint64
		for offset < totalBytes {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			chunk := wipeBufSize
			if rem := totalBytes - offset; rem < uint64(chunk) {
				chunk = int(rem)
			}
			if stream != nil {
				clear(buf[:chunk])
				stream.XORKeyStream(buf[:chunk], buf[:chunk])
			}
			n, wErr := f.Write(buf[:chunk])
			if wErr != nil {
				return false, fmt.Errorf("%s write at offset %d: %w", p.label, offset, wErr)
			}
			offset += uint64(n)

			if time.Since(lastEmit) >= 400*time.Millisecond || offset >= totalBytes {
				lastEmit = time.Now()
				elapsed := time.Since(passStart).Seconds()
				speed := 0.0
				if elapsed > 0.05 {
					speed = float64(offset) / (1024 * 1024) / elapsed
				}
				passPct := int((offset * 100) / totalBytes)
				overallPct := ((pIdx * 100) + passPct) / totalSteps
				remStepsBytes := uint64(totalSteps-pIdx-1)*totalBytes + (totalBytes - offset)
				eta := int64(0)
				if speed > 0.05 {
					eta = int64(float64(remStepsBytes) / (1024 * 1024) / speed)
				}
				if onProgress != nil {
					onProgress(pIdx+1, len(passes), p.label, passPct, overallPct, offset, speed, eta)
				}
			}
		}
		if err := f.Sync(); err != nil {
			return false, fmt.Errorf("sync after %s: %w", p.label, err)
		}
	}

	if !doVerify {
		return false, nil
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	var verifyStream cipher.Stream
	switch lastKind {
	case "zero":
		clear(buf)
	case "one":
		for i := range buf {
			buf[i] = 0xFF
		}
	case "random":
		verifyStream, err = newDeterministicCTRStream(seedKey)
		if err != nil {
			return false, err
		}
	}

	verifyLabel := fmt.Sprintf("Verifying pass %d/%d", len(passes), len(passes))
	verifyStart := time.Now()
	lastEmit := time.Time{}
	var offset uint64
	for offset < totalBytes {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		chunk := wipeBufSize
		if rem := totalBytes - offset; rem < uint64(chunk) {
			chunk = int(rem)
		}
		if _, rErr := io.ReadFull(f, readBuf[:chunk]); rErr != nil {
			return false, fmt.Errorf("verify read at offset %d: %w", offset, rErr)
		}
		if verifyStream != nil {
			clear(buf[:chunk])
			verifyStream.XORKeyStream(buf[:chunk], buf[:chunk])
		}
		if !bytes.Equal(readBuf[:chunk], buf[:chunk]) {
			return false, fmt.Errorf("verification mismatch at offset %d", offset)
		}
		offset += uint64(chunk)

		if time.Since(lastEmit) >= 400*time.Millisecond || offset >= totalBytes {
			lastEmit = time.Now()
			elapsed := time.Since(verifyStart).Seconds()
			speed := 0.0
			if elapsed > 0.05 {
				speed = float64(offset) / (1024 * 1024) / elapsed
			}
			passPct := int((offset * 100) / totalBytes)
			overallPct := (((len(passes)) * 100) + passPct) / totalSteps
			eta := int64(0)
			if speed > 0.05 {
				eta = int64(float64(totalBytes-offset) / (1024 * 1024) / speed)
			}
			if onProgress != nil {
				onProgress(len(passes), len(passes), verifyLabel, passPct, overallPct, offset, speed, eta)
			}
		}
	}
	return true, nil
}

// StartSoftwareWipe launches an asynchronous software overwrite (+ optional/DoD verification) job on a free drive.
func (m *Manager) StartSoftwareWipe(name, method string, verify bool) (*WipeJob, error) {
	if _, _, err := buildWipePasses(method, verify); err != nil {
		return nil, err
	}
	disk, _, err := m.requireFreeDrive(name)
	if err != nil {
		return nil, err
	}
	if disk.SizeBytes == 0 {
		return nil, fmt.Errorf("disk %s reported zero size", disk.DevPath)
	}

	m.wipeMu.Lock()
	if m.wipeJobs == nil {
		m.wipeJobs = make(map[string]*WipeJob)
	}
	if m.wipeCancels == nil {
		m.wipeCancels = make(map[string]context.CancelFunc)
	}
	runningCount := 0
	for _, j := range m.wipeJobs {
		if j.Status == "running" {
			runningCount++
			if j.DevPath == disk.DevPath {
				m.wipeMu.Unlock()
				return nil, fmt.Errorf("software wipe is already running on %s", disk.DevPath)
			}
		}
	}
	if runningCount >= maxConcurrentWipes {
		m.wipeMu.Unlock()
		return nil, fmt.Errorf("maximum %d concurrent disk wipe jobs already running", maxConcurrentWipes)
	}

	passes, doVerify, _ := buildWipePasses(method, verify)
	jobID := "wipe-" + shortRandomID("w")
	job := &WipeJob{
		ID:        jobID,
		DiskName:  disk.Name,
		DevPath:   disk.DevPath,
		Model:     disk.Model,
		Serial:    disk.Serial,
		SizeBytes: disk.SizeBytes,
		Method:    strings.ToLower(strings.TrimSpace(method)),
		Verify:    doVerify,
		Status:    "running",
		PassIndex: 1,
		PassTotal: len(passes),
		PassLabel: passes[0].label,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.wipeJobs[jobID] = job
	m.wipeCancels[jobID] = cancel
	m.wipeMu.Unlock()

	m.setActiveErase(disk.DevPath, true)
	m.emitChange("wipe_started", "info", "Disk wipe started on "+disk.Name, fmt.Sprintf("Method: %s (verify=%v) on %s.", job.Method, doVerify, disk.DevPath))
	jobs.MirrorJob(jobs.Job{
		ID:        jobID,
		Zone:      jobs.ZoneStorage,
		Title:     fmt.Sprintf("Software Wipe %s (%s)", disk.Name, job.Method),
		Phase:     job.PassLabel,
		Type:      "storage_wipe",
		Service:   "storage",
		Target:    disk.DevPath,
		Status:    jobs.StatusRunning,
		Progress:  0,
		CreatedAt: job.StartedAt,
		StartedAt: job.StartedAt,
	})

	go func(d system.DiskInfo, jID, mtd string, ver bool, wCtx context.Context) {
		defer m.setActiveErase(d.DevPath, false)
		defer func() {
			m.wipeMu.Lock()
			delete(m.wipeCancels, jID)
			m.wipeMu.Unlock()
		}()

		// Detach p1/p2 from md0/md1 before overwriting raw device.
		sysInfo := system.CollectSystemInfo()
		if diskInSystemRAID(sysInfo.Arrays, d.DevPath) {
			p1 := boot.PartitionPath(d.DevPath, 1)
			p2 := boot.PartitionPath(d.DevPath, 2)
			shrinkSystemMDAfterUnplug("/dev/md0", p1)
			shrinkSystemMDAfterUnplug("/dev/md1", p2)
			_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p1)
			_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
		}

		verified, wipeErr := executeWipeOnTarget(wCtx, d.DevPath, d.SizeBytes, mtd, ver, func(passIdx, passTotal int, label string, passPct, overallPct int, written uint64, speedMBps float64, etaSec int64) {
			m.wipeMu.Lock()
			if cur, ok := m.wipeJobs[jID]; ok {
				cur.PassIndex = passIdx
				cur.PassTotal = passTotal
				cur.PassLabel = label
				cur.PassPercent = passPct
				cur.OverallPercent = overallPct
				cur.BytesWritten = written
				cur.SpeedMBps = speedMBps
				cur.ETASec = etaSec
			}
			m.wipeMu.Unlock()
			m.emitChange("job.progress", "", "", "")
			jobs.MirrorJob(jobs.Job{
				ID:       jID,
				Zone:     jobs.ZoneStorage,
				Title:    fmt.Sprintf("Software Wipe %s (%s)", d.Name, mtd),
				Phase:    label,
				Type:     "storage_wipe",
				Service:  "storage",
				Target:   d.DevPath,
				Status:   jobs.StatusRunning,
				Progress: overallPct,
				SpeedBps: int64(speedMBps * 1024 * 1024),
				EtaSec:   etaSec,
			})
		})

		if wipeErr == nil {
			_, _ = runCommandWithTimeout(15*time.Second, "blockdev", "--rereadpt", d.DevPath)
		}

		m.wipeMu.Lock()
		cur := m.wipeJobs[jID]
		if cur != nil {
			cur.FinishedAt = time.Now().UTC().Format(time.RFC3339)
			cur.Verified = verified
			switch {
			case errors.Is(wipeErr, context.Canceled):
				cur.Status = "cancelled"
				cur.PassLabel = "Cancelled"
			case wipeErr != nil:
				cur.Status = "failed"
				cur.Error = wipeErr.Error()
			default:
				cur.Status = "completed"
				cur.OverallPercent = 100
				cur.PassPercent = 100
				cur.ETASec = 0
				cur.PassLabel = "Completed"
			}
		}
		m.wipeMu.Unlock()

		switch {
		case errors.Is(wipeErr, context.Canceled):
			jobs.MirrorJob(jobs.Job{
				ID:      jID,
				Zone:    jobs.ZoneStorage,
				Title:   fmt.Sprintf("Software Wipe %s (%s)", d.Name, mtd),
				Phase:   "Cancelled",
				Type:    "storage_wipe",
				Service: "storage",
				Target:  d.DevPath,
				Status:  jobs.StatusCancelled,
			})
			m.emitChange("wipe_cancelled", "warning", "Disk wipe cancelled on "+d.Name, fmt.Sprintf("Software wipe (%s) was cancelled on %s.", mtd, d.DevPath))
		case wipeErr != nil:
			jobs.MirrorJob(jobs.Job{
				ID:      jID,
				Zone:    jobs.ZoneStorage,
				Title:   fmt.Sprintf("Software Wipe %s (%s)", d.Name, mtd),
				Phase:   "Failed",
				Type:    "storage_wipe",
				Service: "storage",
				Target:  d.DevPath,
				Status:  jobs.StatusFailed,
				Error:   wipeErr.Error(),
			})
			m.emitChange("wipe_failed", "error", "Disk wipe failed on "+d.Name, wipeErr.Error())
		default:
			vStr := ""
			if verified {
				vStr = " with verification"
			}
			jobs.MirrorJob(jobs.Job{
				ID:       jID,
				Zone:     jobs.ZoneStorage,
				Title:    fmt.Sprintf("Software Wipe %s (%s)", d.Name, mtd),
				Phase:    "Completed",
				Type:     "storage_wipe",
				Service:  "storage",
				Target:   d.DevPath,
				Status:   jobs.StatusCompleted,
				Progress: 100,
			})
			m.emitChange("wipe_completed", "info", "Disk wipe completed on "+d.Name, fmt.Sprintf("Software wipe (%s%s) finished cleanly on %s.", mtd, vStr, d.DevPath))
		}
	}(*disk, jobID, job.Method, doVerify, ctx)

	cp := *job
	return &cp, nil
}

// ListWipeJobs returns active and recent software wipe jobs.
func (m *Manager) ListWipeJobs() []WipeJob {
	m.wipeMu.Lock()
	defer m.wipeMu.Unlock()
	out := make([]WipeJob, 0, len(m.wipeJobs))
	for _, j := range m.wipeJobs {
		out = append(out, *j)
	}
	return out
}

// CancelWipeJob cancels a running software wipe job.
func (m *Manager) CancelWipeJob(id string) error {
	m.wipeMu.Lock()
	defer m.wipeMu.Unlock()
	cancel, ok := m.wipeCancels[id]
	if !ok {
		return fmt.Errorf("wipe job %q is not running", id)
	}
	cancel()
	return nil
}
