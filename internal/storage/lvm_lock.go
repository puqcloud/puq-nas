// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/system"
)

// ErrLVMOperationConflict indicates a conflicting LVM or disk operation is already running.
var ErrLVMOperationConflict = errors.New("conflicting disk or LVM operation is already in progress")

type vgBytesEntry struct {
	total     uint64
	free      uint64
	updatedAt time.Time
}

type ssdCacheTelemetryEntry struct {
	status    SSDCacheStatus
	updatedAt time.Time
}

type foreignProbeEntry struct {
	isLUKS    bool
	uuid      string
	label     string
	sizeBytes uint64
	probedAt  time.Time
}

func runCmdTimeout(timeout time.Duration, stdinText string, env []string, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = env
	}
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%s %s: timed out after %s", name, strings.Join(args, " "), timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func runCmdOutputTimeout(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("%s %s: timed out after %s", name, strings.Join(args, " "), timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func (m *Manager) beginLVMOp(vgName, label string) (func(), error) {
	m.lvmMu.Lock()
	defer m.lvmMu.Unlock()
	if m.lvmActiveOp != "" {
		return nil, fmt.Errorf("%w: %s", ErrLVMOperationConflict, m.lvmActiveOp)
	}
	m.lvmActiveOp = label
	m.lvmActiveVG = vgName
	m.lvmActiveSince = time.Now()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.lvmMu.Lock()
			m.lvmActiveOp = ""
			m.lvmActiveVG = ""
			m.lvmActiveSince = time.Time{}
			m.lvmMu.Unlock()
			m.InvalidateSSDCacheTelemetry()
			m.InvalidateOverviewCache()
		})
	}, nil
}

func (m *Manager) lvmLockState() (bool, string) {
	m.lvmMu.Lock()
	defer m.lvmMu.Unlock()
	if m.lvmActiveOp == "" {
		return false, ""
	}
	return true, m.lvmActiveOp
}

func (m *Manager) queryVGBytesCached(vgName string) (total, free uint64, degraded bool, errText string) {
	locked, op := m.lvmLockState()
	m.lvmCacheMu.Lock()
	if m.vgBytesCache == nil {
		m.vgBytesCache = make(map[string]vgBytesEntry)
	}
	cached, hasCached := m.vgBytesCache[vgName]
	m.lvmCacheMu.Unlock()

	if locked {
		if hasCached {
			return cached.total, cached.free, false, ""
		}
		return 0, 0, true, fmt.Sprintf("LVM busy (%s)", op)
	}
	if hasCached && time.Since(cached.updatedAt) < 10*time.Second {
		return cached.total, cached.free, false, ""
	}

	out, err := runCmdOutputTimeout(2500*time.Millisecond, "lvm", "vgs", "--noheadings", "--nosuffix", "--units", "b", "-o", "vg_size,vg_free", vgName)
	if err != nil {
		if hasCached {
			return cached.total, cached.free, true, err.Error()
		}
		return 0, 0, true, err.Error()
	}
	fields := strings.Fields(out)
	if len(fields) >= 2 {
		total, _ = strconv.ParseUint(strings.Split(fields[0], ".")[0], 10, 64)
		free, _ = strconv.ParseUint(strings.Split(fields[1], ".")[0], 10, 64)
	}
	m.lvmCacheMu.Lock()
	if m.vgBytesCache == nil {
		m.vgBytesCache = make(map[string]vgBytesEntry)
	}
	m.vgBytesCache[vgName] = vgBytesEntry{total: total, free: free, updatedAt: time.Now()}
	m.lvmCacheMu.Unlock()
	return total, free, false, ""
}

func (m *Manager) cacheStatusCached(record SSDCacheRecord) (*SSDCacheStatus, bool, string) {
	locked, op := m.lvmLockState()
	m.lvmCacheMu.Lock()
	if m.ssdCacheTelemetry == nil {
		m.ssdCacheTelemetry = make(map[string]ssdCacheTelemetryEntry)
	}
	cached, hasCached := m.ssdCacheTelemetry[record.ID]
	m.lvmCacheMu.Unlock()

	if locked {
		if hasCached {
			cp := cached.status
			cp.SSDCacheRecord = record
			cp.ActiveJob = nil
			cp.State = ""
			return m.finalizeCacheStatus(&cp), false, ""
		}
		st := &SSDCacheStatus{
			SSDCacheRecord:     record,
			Status:             "Busy",
			RequiredSpareBytes: requiredCacheSpareBytes(record),
			SupportsHotSpare:   cacheSupportsHotSpare(record),
			Message:            fmt.Sprintf("LVM busy (%s)", op),
		}
		return m.finalizeCacheStatus(st), false, ""
	}

	if hasCached && time.Since(cached.updatedAt) < 10*time.Second {
		cp := cached.status
		cp.SSDCacheRecord = record
		cp.ActiveJob = nil
		cp.State = ""
		return m.finalizeCacheStatus(&cp), false, ""
	}

	st, lvmErr := m.probeCacheStatusBounded(record, 2500*time.Millisecond)
	if lvmErr != nil {
		if hasCached {
			cp := cached.status
			cp.SSDCacheRecord = record
			cp.ActiveJob = nil
			cp.State = ""
			return m.finalizeCacheStatus(&cp), true, lvmErr.Error()
		}
		return m.finalizeCacheStatus(st), true, lvmErr.Error()
	}

	m.lvmCacheMu.Lock()
	if m.ssdCacheTelemetry == nil {
		m.ssdCacheTelemetry = make(map[string]ssdCacheTelemetryEntry)
	}
	m.ssdCacheTelemetry[record.ID] = ssdCacheTelemetryEntry{status: *st, updatedAt: time.Now()}
	m.lvmCacheMu.Unlock()
	return m.finalizeCacheStatus(st), false, ""
}

// InvalidateForeignProbeCache clears cached cryptsetup foreign-volume probe results.
func (m *Manager) InvalidateForeignProbeCache() {
	m.lvmCacheMu.Lock()
	m.foreignProbeCache = nil
	m.lvmCacheMu.Unlock()
}

// InvalidateSSDCacheTelemetry clears cached LVM VG capacity and SSD cache telemetry.
func (m *Manager) InvalidateSSDCacheTelemetry() {
	m.lvmCacheMu.Lock()
	m.ssdCacheTelemetry = nil
	m.vgBytesCache = nil
	m.lvmCacheMu.Unlock()
}

func (m *Manager) discoverForeignVolumesCached(disks []system.DiskInfo, poolDisks map[string]PoolRecord, nativeDevs map[string]bool, foreignSnap map[string]ForeignVolume) []ForeignVolume {
	type cand struct {
		part string
		size uint64
	}
	var candidates []cand
	for _, d := range disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		if _, inPool := poolDisks[d.DevPath]; inPool {
			continue
		}
		for pNum := 3; pNum <= 8; pNum++ {
			part := boot.PartitionPath(d.DevPath, pNum)
			if st, err := os.Stat(part); err == nil {
				_ = st
				candidates = append(candidates, cand{part: part, size: d.SizeBytes})
			}
		}
	}

	out := []ForeignVolume{}
	for _, c := range candidates {
		if nativeDevs[c.part] {
			continue
		}
		m.lvmCacheMu.Lock()
		if m.foreignProbeCache == nil {
			m.foreignProbeCache = make(map[string]foreignProbeEntry)
		}
		cached, ok := m.foreignProbeCache[c.part]
		m.lvmCacheMu.Unlock()

		if ok && cached.sizeBytes == c.size && time.Since(cached.probedAt) < 5*time.Minute {
			if cached.isLUKS {
				if existing, hasMnt := foreignSnap[c.part]; hasMnt {
					out = append(out, existing)
				} else {
					out = append(out, ForeignVolume{
						Device: c.part,
						UUID:   cached.uuid,
						Label:  cached.label,
					})
				}
			}
			continue
		}

		isLUKS := runCmdTimeout(2*time.Second, "", nil, "cryptsetup", "isLuks", c.part) == nil
		var uuid, label string
		if isLUKS {
			uuid = readLUKSFieldBounded(c.part, "UUID")
			label = readLUKSFieldBounded(c.part, "Label")
		}
		m.lvmCacheMu.Lock()
		if m.foreignProbeCache == nil {
			m.foreignProbeCache = make(map[string]foreignProbeEntry)
		}
		m.foreignProbeCache[c.part] = foreignProbeEntry{
			isLUKS:    isLUKS,
			uuid:      uuid,
			label:     label,
			sizeBytes: c.size,
			probedAt:  time.Now(),
		}
		m.lvmCacheMu.Unlock()

		if isLUKS {
			if existing, hasMnt := foreignSnap[c.part]; hasMnt {
				out = append(out, existing)
			} else {
				out = append(out, ForeignVolume{
					Device: c.part,
					UUID:   uuid,
					Label:  label,
				})
			}
		}
	}
	return out
}

func readLUKSFieldBounded(dev, fieldName string) string {
	out, err := runCmdOutputTimeout(2*time.Second, "cryptsetup", "luksDump", dev)
	if err != nil {
		return ""
	}
	prefix := fieldName + ":"
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}
