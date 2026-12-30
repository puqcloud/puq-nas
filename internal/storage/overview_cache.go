// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/system"
)

var errNoReconcileChanges = errors.New("no reconcile changes")

// SetCorePeerSocket configures the UDS path of puqnas-storage (core) for non-core daemons
// (maint, files, logs) so they consume the shared cached StorageOverview instead of rescanning.
func (m *Manager) SetCorePeerSocket(sock string) {
	m.ovCacheMu.Lock()
	m.corePeerSock = strings.TrimSpace(sock)
	m.ovCacheMu.Unlock()
}

// InvalidateOverviewCache marks the cached StorageOverview stale and wakes the background collector.
func (m *Manager) InvalidateOverviewCache() {
	m.ovCacheMu.Lock()
	m.ovCachedAt = time.Time{}
	m.peerOvCachedAt = time.Time{}
	ch := m.ovWakeCh
	m.ovCacheMu.Unlock()

	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func normalizeOverviewSlices(ov *StorageOverview) {
	if ov == nil {
		return
	}
	if ov.Pools == nil {
		ov.Pools = []PoolView{}
	}
	if ov.Volumes == nil {
		ov.Volumes = []VolumeView{}
	}
	if ov.Disks == nil {
		ov.Disks = []StorageDiskView{}
	}
	if ov.Arrays == nil {
		ov.Arrays = []system.MDArrayInfo{}
	}
	if ov.ForeignVolumes == nil {
		ov.ForeignVolumes = []ForeignVolume{}
	}
	if ov.ExternalDrives == nil {
		ov.ExternalDrives = []ExternalDriveView{}
	}
	if ov.UnsyncedSystemDisks == nil {
		ov.UnsyncedSystemDisks = []string{}
	}
	if ov.HotSpares == nil {
		ov.HotSpares = []HotSpareRecord{}
	}
	if ov.HotSpareViews == nil {
		ov.HotSpareViews = []HotSpareView{}
	}
	if ov.SSDCaches == nil {
		ov.SSDCaches = []SSDCacheStatus{}
	}
	for i := range ov.SSDCaches {
		if ov.SSDCaches[i].Disks == nil {
			ov.SSDCaches[i].Disks = []string{}
		}
		if ov.SSDCaches[i].DiskIDs == nil {
			ov.SSDCaches[i].DiskIDs = []string{}
		}
		if ov.SSDCaches[i].Partitions == nil {
			ov.SSDCaches[i].Partitions = []string{}
		}
	}
	for i := range ov.Pools {
		if ov.Pools[i].Disks == nil {
			ov.Pools[i].Disks = []string{}
		}
		if ov.Pools[i].DiskIDs == nil {
			ov.Pools[i].DiskIDs = []string{}
		}
		if ov.Pools[i].DegradedDrives == nil {
			ov.Pools[i].DegradedDrives = []string{}
		}
		if ov.Pools[i].RebuildingDrives == nil {
			ov.Pools[i].RebuildingDrives = []string{}
		}
		if ov.Pools[i].DisconnectedDisks == nil {
			ov.Pools[i].DisconnectedDisks = []string{}
		}
		if ov.Pools[i].AllowedRAIDTargets == nil {
			ov.Pools[i].AllowedRAIDTargets = []string{}
		}
		if ov.Pools[i].Layers == nil {
			ov.Pools[i].Layers = []MDLayerRecord{}
		}
		for j := range ov.Pools[i].Layers {
			if ov.Pools[i].Layers[j].Partitions == nil {
				ov.Pools[i].Layers[j].Partitions = []string{}
			}
		}
	}
	for i := range ov.HotSpares {
		if ov.HotSpares[i].PoolIDs == nil {
			ov.HotSpares[i].PoolIDs = []string{}
		}
		if ov.HotSpares[i].CacheIDs == nil {
			ov.HotSpares[i].CacheIDs = []string{}
		}
	}
	for i := range ov.HotSpareViews {
		if ov.HotSpareViews[i].PoolIDs == nil {
			ov.HotSpareViews[i].PoolIDs = []string{}
		}
		if ov.HotSpareViews[i].CacheIDs == nil {
			ov.HotSpareViews[i].CacheIDs = []string{}
		}
		if ov.HotSpareViews[i].PoolNames == nil {
			ov.HotSpareViews[i].PoolNames = []string{}
		}
		if ov.HotSpareViews[i].CacheLabels == nil {
			ov.HotSpareViews[i].CacheLabels = []string{}
		}
	}
	for i := range ov.ExternalDrives {
		if ov.ExternalDrives[i].Partitions == nil {
			ov.ExternalDrives[i].Partitions = []ExternalPartition{}
		}
	}
	if ov.LocationWarnings == nil {
		ov.LocationWarnings = []SystemLocationWarning{}
	}
}

func cloneStorageOverview(src *StorageOverview) StorageOverview {
	if src == nil {
		var empty StorageOverview
		normalizeOverviewSlices(&empty)
		return empty
	}
	cp := *src
	cp.Pools = append([]PoolView(nil), src.Pools...)
	cp.Volumes = append([]VolumeView(nil), src.Volumes...)
	cp.Disks = append([]StorageDiskView(nil), src.Disks...)
	cp.Arrays = append([]system.MDArrayInfo(nil), src.Arrays...)
	cp.ForeignVolumes = append([]ForeignVolume(nil), src.ForeignVolumes...)
	cp.ExternalDrives = append([]ExternalDriveView(nil), src.ExternalDrives...)
	cp.UnsyncedSystemDisks = append([]string(nil), src.UnsyncedSystemDisks...)
	cp.HotSpares = append([]HotSpareRecord(nil), src.HotSpares...)
	cp.HotSpareViews = append([]HotSpareView(nil), src.HotSpareViews...)
	cp.SSDCaches = append([]SSDCacheStatus(nil), src.SSDCaches...)
	cp.LocationWarnings = append([]SystemLocationWarning(nil), src.LocationWarnings...)
	if src.SystemSyncJob != nil {
		j := *src.SystemSyncJob
		cp.SystemSyncJob = &j
	}
	normalizeOverviewSlices(&cp)
	return cp
}

// StartOverviewCollector runs the single background StorageOverview refresh loop and coalesced vault saver.
func (m *Manager) StartOverviewCollector(stopCh <-chan struct{}) {
	m.ovCacheMu.Lock()
	if m.ovWakeCh == nil {
		m.ovWakeCh = make(chan struct{}, 1)
	}
	wakeCh := m.ovWakeCh
	m.ovCacheMu.Unlock()

	go func() {
		// Initial warm-up shortly after daemon start.
		m.triggerOverviewRefresh()
		for {
			interval := 15 * time.Second
			if m.isAnyStorageActivityFast() {
				interval = 3500 * time.Millisecond
			}
			timer := time.NewTimer(interval)
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-wakeCh:
				timer.Stop()
			case <-timer.C:
			}
			m.triggerOverviewRefresh()
		}
	}()
}

func (m *Manager) isAnyStorageActivityFast() bool {
	if locked, _ := m.lvmLockState(); locked {
		return true
	}
	m.mu.Lock()
	hasJobs := len(m.jobs) > 0 || (m.sysSyncJob != nil && m.sysSyncJob.Busy) || len(m.expandingVols) > 0
	for _, s := range m.scrubs {
		if s != nil && s.State == "running" {
			hasJobs = true
			break
		}
	}
	if !hasJobs {
		for _, s := range m.defrags {
			if s != nil && s.State == "running" {
				hasJobs = true
				break
			}
		}
	}
	if !hasJobs {
		for _, s := range m.balances {
			if s != nil && s.State == "running" {
				hasJobs = true
				break
			}
		}
	}
	m.mu.Unlock()
	if hasJobs {
		return true
	}
	raw, err := os.ReadFile("/proc/mdstat")
	if err != nil {
		return false
	}
	return len(ParseMDStatProgress(string(raw))) > 0
}

func (m *Manager) triggerOverviewRefresh() chan struct{} {
	m.ovCacheMu.Lock()
	if m.ovInFlight && m.ovWaitCh != nil {
		ch := m.ovWaitCh
		m.ovCacheMu.Unlock()
		return ch
	}
	m.ovInFlight = true
	ch := make(chan struct{})
	m.ovWaitCh = ch
	m.ovCacheMu.Unlock()

	go func() {
		defer func() {
			m.ovCacheMu.Lock()
			m.ovInFlight = false
			close(ch)
			m.ovCacheMu.Unlock()
		}()

		fn := m.collectOverviewHook
		var ov StorageOverview
		var err error
		if fn != nil {
			ov, err = fn()
		} else {
			ov, err = m.collectOverview()
		}

		m.ovCacheMu.Lock()
		if err != nil {
			m.ovLastErr = err.Error()
		} else {
			now := time.Now().UTC()
			ov.CollectedAt = now.Format(time.RFC3339)
			normalizeOverviewSlices(&ov)
			m.ovCached = &ov
			m.ovCachedAt = now
			if ov.CollectorLastError != "" {
				m.ovLastErr = ov.CollectorLastError
			} else {
				m.ovLastErr = ""
			}
		}
		m.ovCacheMu.Unlock()
	}()
	return ch
}

// OverviewCached returns a fast StorageOverview with always-fresh active_job/pool status,
// singleflight background collection, degraded stale fallback, and non-blocking cold-start response.
func (m *Manager) OverviewCached(ctx context.Context) (StorageOverview, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	m.ovCacheMu.Lock()
	peerSock := m.corePeerSock
	peerCached := m.peerOvCached
	peerAt := m.peerOvCachedAt
	m.ovCacheMu.Unlock()

	if peerSock != "" {
		if peerCached != nil && time.Since(peerAt) <= 1*time.Second {
			out := cloneStorageOverview(peerCached)
			m.overlayAlwaysFreshState(&out)
			out.SnapshotAgeMs = time.Since(peerAt).Milliseconds()
			return out, nil
		}
		if _, statErr := os.Stat(peerSock); statErr == nil {
			c := svc.NewUnixHTTPClient(peerSock, 1800*time.Millisecond)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/internal/v1/storage/overview-cached", nil)
			if err == nil {
				if res, err := c.Do(req); err == nil {
					defer func() { _ = res.Body.Close() }()
					if res.StatusCode == http.StatusOK {
						var ov StorageOverview
						if decErr := json.NewDecoder(io.LimitReader(res.Body, 4*1024*1024)).Decode(&ov); decErr == nil {
							normalizeOverviewSlices(&ov)
							m.ovCacheMu.Lock()
							cp := cloneStorageOverview(&ov)
							m.peerOvCached = &cp
							m.peerOvCachedAt = time.Now()
							m.ovCacheMu.Unlock()
							return ov, nil
						}
					}
				}
			}
			if peerCached != nil {
				out := cloneStorageOverview(peerCached)
				out.Degraded = true
				out.Stale = true
				out.StaleWarning = "Storage service is busy; showing cached storage snapshot."
				m.overlayAlwaysFreshState(&out)
				out.SnapshotAgeMs = time.Since(peerAt).Milliseconds()
				return out, nil
			}
		}
	}

	ttl := 1500 * time.Millisecond
	if m.isAnyStorageActivityFast() {
		ttl = 3500 * time.Millisecond
	}

	m.ovCacheMu.Lock()
	cached := m.ovCached
	cachedAt := m.ovCachedAt
	lastErr := m.ovLastErr
	m.ovCacheMu.Unlock()

	if cached != nil && !cachedAt.IsZero() && time.Since(cachedAt) <= ttl {
		out := cloneStorageOverview(cached)
		m.overlayAlwaysFreshState(&out)
		out.SnapshotAgeMs = time.Since(cachedAt).Milliseconds()
		return out, nil
	}

	// Non-blocking stale-while-revalidate when a recent cached snapshot (< 30s) exists,
	// so UI polling never stalls or flashes "Storage subsystem is busy" banners.
	if cached != nil && !cachedAt.IsZero() && time.Since(cachedAt) <= 30*time.Second {
		_ = m.triggerOverviewRefresh()
		out := cloneStorageOverview(cached)
		if lastErr != "" {
			out.CollectorLastError = lastErr
			out.Stale = true
			out.Degraded = true
			out.StaleWarning = "Storage collector encountered an error; showing latest cached snapshot."
		} else {
			out.Stale = false
			out.Degraded = false
			out.StaleWarning = ""
		}
		m.overlayAlwaysFreshState(&out)
		out.SnapshotAgeMs = time.Since(cachedAt).Milliseconds()
		return out, nil
	}

	waitCh := m.triggerOverviewRefresh()
	waitBudget := 1500 * time.Millisecond
	if cached != nil {
		waitBudget = 1200 * time.Millisecond
	}

	timer := time.NewTimer(waitBudget)
	defer timer.Stop()

	select {
	case <-waitCh:
		m.ovCacheMu.Lock()
		fresh := m.ovCached
		freshAt := m.ovCachedAt
		freshErr := m.ovLastErr
		m.ovCacheMu.Unlock()
		if fresh != nil && !freshAt.IsZero() && time.Since(freshAt) <= 10*time.Second {
			out := cloneStorageOverview(fresh)
			m.overlayAlwaysFreshState(&out)
			out.SnapshotAgeMs = time.Since(freshAt).Milliseconds()
			return out, nil
		}
		if fresh != nil {
			out := cloneStorageOverview(fresh)
			out.Degraded = true
			out.Stale = true
			out.StaleWarning = "Storage collector encountered an error; showing latest cached snapshot."
			if freshErr != "" {
				out.CollectorLastError = freshErr
			}
			m.overlayAlwaysFreshState(&out)
			out.SnapshotAgeMs = time.Since(freshAt).Milliseconds()
			return out, nil
		}
		return m.buildColdStartPartialOverview("Initializing storage inventory...", freshErr), nil
	case <-timer.C:
	case <-ctx.Done():
	}

	m.ovCacheMu.Lock()
	cached = m.ovCached
	cachedAt = m.ovCachedAt
	lastErr = m.ovLastErr
	m.ovCacheMu.Unlock()

	if cached != nil {
		out := cloneStorageOverview(cached)
		age := time.Duration(0)
		if !cachedAt.IsZero() {
			age = time.Since(cachedAt)
			out.SnapshotAgeMs = age.Milliseconds()
		}
		if cachedAt.IsZero() || age > 45*time.Second || lastErr != "" {
			out.Degraded = true
			out.Stale = true
			out.StaleWarning = "Storage subsystem is busy; showing latest cached snapshot while background scan finishes."
		} else {
			out.Degraded = false
			out.Stale = false
			out.StaleWarning = ""
		}
		if lastErr != "" {
			out.CollectorLastError = lastErr
		}
		m.overlayAlwaysFreshState(&out)
		return out, nil
	}

	return m.buildColdStartPartialOverview("Scanning disks, RAID arrays, and encrypted volumes...", lastErr), nil
}

func (m *Manager) buildColdStartPartialOverview(initPhase, lastErr string) StorageOverview {
	mdProg := readMDStatProgress()
	m.mu.Lock()
	sysSyncJob, _ := m.resolveSystemSyncJobLocked(mdProg)
	m.mu.Unlock()
	locked, op := m.lvmLockState()

	ov := StorageOverview{
		State:              "initializing",
		HealthStatus:       "healthy",
		HealthSummary:      initPhase,
		Initializing:       true,
		InitPhase:          initPhase,
		LVMLocked:          locked,
		LVMOperation:       op,
		CollectorLastError: lastErr,
		SystemSyncJob:      sysSyncJob,
		CollectedAt:        time.Now().UTC().Format(time.RFC3339),
	}
	ov.Arrays = system.ReadLiveMDArrays()
	normalizeOverviewSlices(&ov)
	return ov
}

// overlayAlwaysFreshState updates live active_job, /proc/mdstat sync progress, pool/volume states,
// and LVM lock diagnostics without invoking any external commands.
func (m *Manager) overlayAlwaysFreshState(ov *StorageOverview) {
	if ov == nil {
		return
	}
	normalizeOverviewSlices(ov)
	mdProg := readMDStatProgress()
	locked, op := m.lvmLockState()
	ov.LVMLocked = locked
	ov.LVMOperation = op

	liveArrays := system.ReadLiveMDArrays()
	byName := make(map[string]system.MDArrayInfo, len(liveArrays))
	if len(liveArrays) > 0 {
		for _, a := range liveArrays {
			byName[a.Name] = a
			if a.Name == "md0" {
				ov.SystemStorage.MD0SyncStatus = a.SyncStatus
			} else if a.Name == "md1" {
				ov.SystemStorage.MD1SyncStatus = a.SyncStatus
			}
		}
		for i := range ov.Arrays {
			if la, ok := byName[ov.Arrays[i].Name]; ok {
				ov.Arrays[i] = la
			}
		}
	}

	byDev := make(map[string]system.DiskInfo, len(ov.Disks))
	deactivated := make(map[string]string)
	for _, d := range ov.Disks {
		byDev[d.DevPath] = d.DiskInfo
		if d.Status == "Deactivated" {
			key := diskDeactivatedKey(d.DiskInfo)
			deactivated[key] = d.AllocationRole
		}
	}

	mountsData, _ := os.ReadFile("/proc/mounts")
	mountedPaths := make(map[string]bool)
	for _, line := range strings.Split(string(mountsData), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			mountedPaths[filepath.Clean(fields[1])] = true
		}
	}

	if freshCfg, cfgErr := m.loadConfig(); cfgErr == nil {
		poolByID := make(map[string]PoolRecord, len(freshCfg.Pools))
		for _, pr := range freshCfg.Pools {
			poolByID[pr.ID] = pr
		}
		for i := range ov.Pools {
			if pr, ok := poolByID[ov.Pools[i].ID]; ok {
				ov.Pools[i].Name = pr.Name
				ov.Pools[i].Description = pr.Description
				ov.Pools[i].AllowDiscards = pr.AllowDiscards
				ov.Pools[i].StripeCacheSize = pr.StripeCacheSize
			}
		}
		volByID := make(map[string]VolumeRecord, len(freshCfg.Volumes))
		for _, vr := range freshCfg.Volumes {
			volByID[vr.ID] = vr
		}
		for i := range ov.Volumes {
			if vr, ok := volByID[ov.Volumes[i].ID]; ok {
				ov.Volumes[i].Name = vr.Name
				ov.Volumes[i].Description = vr.Description
				ov.Volumes[i].LowCapacityThresholdPct = vr.LowCapacityThresholdPct
				ov.Volumes[i].AtimeMode = vr.AtimeMode
				ov.Volumes[i].CommitIntervalSec = vr.CommitIntervalSec
			}
		}
	}

	m.mu.Lock()
	sysSyncJob, _ := m.resolveSystemSyncJobLocked(mdProg)
	ov.SystemSyncJob = sysSyncJob

	needCacheRefresh := false
	for i := range ov.SSDCaches {
		if !locked && ov.SSDCaches[i].Status == "Busy" {
			m.lvmCacheMu.Lock()
			cachedEntry, ok := m.ssdCacheTelemetry[ov.SSDCaches[i].ID]
			m.lvmCacheMu.Unlock()
			if ok && cachedEntry.status.Status != "" && cachedEntry.status.Status != "Busy" {
				cp := cachedEntry.status
				var jobCopy *PoolJobStatus
				if j := m.jobs["cache:"+ov.SSDCaches[i].ID]; j != nil && j.Busy {
					jc := *j
					jobCopy = &jc
				}
				ov.SSDCaches[i] = *m.finalizeCacheStatusWithJob(&cp, jobCopy)
			} else {
				needCacheRefresh = true
			}
		}
		if job := activeTaskJobForTarget("cache", ov.SSDCaches[i].ID); job != nil {
			ov.SSDCaches[i].ActiveJob = job
		} else if job := m.jobs["cache:"+ov.SSDCaches[i].ID]; job != nil && job.Busy {
			cp := *job
			ov.SSDCaches[i].ActiveJob = &cp
			ov.SSDCaches[i].State = jobDisplayState(&cp)
		} else if ov.SSDCaches[i].ActiveJob != nil && ov.SSDCaches[i].ActiveJob.Busy {
			ov.SSDCaches[i].ActiveJob = nil
			needCacheRefresh = true
		}
	}

	for i := range ov.Pools {
		p := &ov.Pools[i]
		if job := activeTaskJobForTarget("pool", p.ID); job != nil {
			p.ActiveJob = job
		} else if job := m.poolLiveJobLocked(p.PoolRecord, mdProg); job != nil {
			p.ActiveJob = job
		} else {
			p.ActiveJob = nil
		}

		hSt, hSum, insuff, unassignedMissing, degDrives, rebDrives, remTol, canRep, minRepBytes := evaluatePoolHealthViewFull(p.PoolRecord, ov.Arrays, byDev, p.ActiveJob, deactivated)
		p.HealthStatus = hSt
		p.HealthSummary = hSum
		p.InsufficientDrives = insuff
		p.UnassignedMissingDrives = unassignedMissing
		p.DegradedDrives = degDrives
		p.RebuildingDrives = rebDrives
		p.RemainingTolerance = remTol
		p.CanRepair = canRep
		p.MinRepairDiskBytes = minRepBytes
		p.MissingDriveSlots = unassignedMissing
		if unassignedMissing <= 0 {
			p.DisconnectedDisks = []string{}
		} else if len(p.DisconnectedDisks) > unassignedMissing {
			p.DisconnectedDisks = p.DisconnectedDisks[:unassignedMissing]
		}

		for _, cv := range ov.SSDCaches {
			if cv.PoolID != p.ID {
				continue
			}
			if (cv.Status == "Locked" || cv.Status == "Busy") && cv.MissingSlots == 0 {
				continue
			}
			cacheJobBusy := cv.ActiveJob != nil && cv.ActiveJob.Busy
			cacheResyncing := cv.Status == "Resyncing" && cv.MissingSlots == 0
			cacheBroken := cv.MissingSlots > 0 || (cv.Status != "Healthy" && cv.Status != "Saving cached data" && !cacheResyncing)
			if !cacheBroken && !cacheJobBusy && !cacheResyncing {
				continue
			}
			effectiveMissing := cv.MissingSlots
			if cacheJobBusy && cv.ActiveJob.Operation == "repair" && effectiveMissing > 0 {
				effectiveMissing--
			}
			cacheFullRepair := (cacheResyncing || cacheJobBusy) && effectiveMissing == 0 && cv.Status != "Inactive" && cv.Status != "Offline" && cv.Status != "Crashed"
			if cacheFullRepair {
				if p.HealthStatus == "healthy" || p.HealthStatus == "warning" {
					p.HealthStatus = "syncing"
				}
			} else {
				if p.HealthStatus == "healthy" || p.HealthStatus == "warning" || p.HealthStatus == "syncing" {
					p.HealthStatus = "degraded"
				}
				miss := effectiveMissing
				if miss <= 0 {
					miss = 1
				}
				p.UnassignedMissingDrives += miss
			}
			desc := fmt.Sprintf("SSD Cache Group is %s", cv.Status)
			if cv.MissingSlots > 0 {
				desc += fmt.Sprintf(" (%d missing SSD slot(s))", cv.MissingSlots)
			}
			if cv.Message != "" {
				desc += " — " + cv.Message
			}
			if p.HealthSummary == "" {
				p.HealthSummary = desc
			} else if !strings.Contains(p.HealthSummary, desc) {
				p.HealthSummary = desc + "; " + p.HealthSummary
			}
			if p.ActiveJob == nil && cacheJobBusy {
				cp := *cv.ActiveJob
				p.ActiveJob = &cp
			}
		}
		p.State = poolDisplayState(p.HealthStatus, p.ActiveJob)
		if p.HealthStatus == "healthy" && (p.ActiveJob == nil || !p.ActiveJob.Busy) {
			expBytes := computePoolExpandableBytes(p.PoolRecord, byDev)
			p.ExpandableBytes = expBytes
			p.CanExpandCapacity = expBytes >= MinSliceBytes
		} else {
			p.ExpandableBytes = 0
			p.CanExpandCapacity = false
		}
	}

	poolByID := make(map[string]PoolView, len(ov.Pools))
	for _, p := range ov.Pools {
		poolByID[p.ID] = p
	}

	for i := range ov.Volumes {
		v := &ov.Volumes[i]
		if len(mountsData) > 0 && v.MountPath != "" {
			v.Mounted = mountedPaths[filepath.Clean(v.MountPath)]
		}
		v.ReadOnly = v.Mounted && IsMountReadOnly(v.MountPath)
		if pv, ok := poolByID[v.PoolID]; ok {
			v.PoolHealthStatus = pv.HealthStatus
			v.ActiveJob = pv.ActiveJob
		}
		if vjob := activeTaskJobForTarget("volume", v.ID); vjob != nil {
			v.ActiveJob = vjob
		}
		if st, ok := m.scrubs[v.ID]; ok && st != nil {
			v.ScrubState = st.State
			v.ScrubNote = st.Note
		}
		if dst, ok := m.defrags[v.ID]; ok && dst != nil {
			v.DefragState = dst.State
			v.DefragNote = dst.Note
		}
		if bst, ok := m.balances[v.ID]; ok && bst != nil {
			v.BalanceState = bst.State
			v.BalanceNote = bst.Note
		}
		v.Expanding = m.expandingVols[v.ID]
		v.State = volumeDisplayState(*v)
	}
	for i := range ov.Disks {
		d := &ov.Disks[i]
		if djob := activeTaskJobForTarget("disk", d.Name); djob != nil {
			d.ActiveJob = djob
		} else if djob := activeTaskJobForTarget("disk", d.DevPath); djob != nil {
			d.ActiveJob = djob
		} else if d.DiskUUID != "" {
			if djob := activeTaskJobForTarget("disk", d.DiskUUID); djob != nil {
				d.ActiveJob = djob
			} else {
				d.ActiveJob = nil
			}
		} else {
			d.ActiveJob = nil
		}
	}
	m.mu.Unlock()
	if needCacheRefresh {
		m.InvalidateSSDCacheTelemetry()
		_ = m.triggerOverviewRefresh()
	}

	sysSyncBusy := sysSyncJob != nil && sysSyncJob.Busy
	ov.HealthStatus, ov.HealthSummary = evaluateStorageHealth(ov.Arrays, ov.Pools, ov.Volumes, ov.UnsyncedSystemDisks, sysSyncBusy)
	ov.State = overviewDisplayState(ov.HealthStatus, ov.Pools, ov.Volumes, sysSyncBusy)
	if m.corePeerSock == "" {
		m.mirrorLiveMDSyncJobs(ov)
	}
}

func (m *Manager) scheduleReconcileSave() {
	m.ovCacheMu.Lock()
	if m.reconcilePending {
		m.ovCacheMu.Unlock()
		return
	}
	m.reconcilePending = true
	m.ovCacheMu.Unlock()

	go func() {
		time.Sleep(3 * time.Second)
		m.ovCacheMu.Lock()
		m.reconcilePending = false
		m.ovCacheMu.Unlock()

		sysInfo := system.CollectSystemInfoCached(5 * time.Second)
		livePVs := m.probeLiveLVMPVs()
		_ = m.updateConfig(func(latest *PoolsConfig) error {
			changed, _ := reconcilePoolsWithLiveStorage(latest, sysInfo.Disks, sysInfo.Arrays, livePVs, "/sys")
			if !m.isCacheMutationActive() {
				changed = m.reconcileCacheDevices(latest, sysInfo.Disks) || changed
			}
			changed = resolveHotSpareRecords(latest, sysInfo.Disks) || changed
			changed = reconcileHotSpares(latest, sysInfo.Disks) || changed

			byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
			for _, d := range sysInfo.Disks {
				byDev[d.DevPath] = d
			}
			for devPath, reason := range extractFailedMDDisks(sysInfo.Arrays, latest.Pools) {
				if d, ok := byDev[devPath]; ok {
					if _, exists := isDiskDeactivated(*latest, d); !exists {
						latest.DeactivatedDisks[diskDeactivatedKey(d)] = reason
						changed = true
					}
				} else if _, exists := latest.DeactivatedDisks[devPath]; !exists {
					latest.DeactivatedDisks[devPath] = reason
					changed = true
				}
			}

			changed = pruneResolvedDeactivatedDisks(latest, sysInfo.Disks, sysInfo.Arrays) || changed

			md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
			md1Members := extractMDMemberDisks(sysInfo.Arrays, "md1")
			for _, d := range sysInfo.Disks {
				if d.IsBootUSB || d.BusType != "USB" {
					continue
				}
				if md0Members[d.Name] || md1Members[d.Name] || isUSBInternal(d, *latest) {
					if latest.InternalUSBDisks == nil {
						latest.InternalUSBDisks = make(map[string]bool)
					}
					for _, k := range []string{d.DevPath, d.ByPath, d.DiskUUID} {
						if k != "" && !latest.InternalUSBDisks[k] {
							latest.InternalUSBDisks[k] = true
							changed = true
						}
					}
				}
			}
			if !changed {
				return errNoReconcileChanges
			}
			return nil
		})
		// Keep sort import used cleanly if needed in future expansions.
		_ = sort.StringsAreSorted
	}()
}
