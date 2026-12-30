// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
)

type storageTaskRecord struct {
	JobID      string
	Operation  string
	Title      string
	TargetType string // "pool" | "volume" | "cache" | "disk"
	TargetID   string
	TargetName string
	Status     string
	Phase      string
	Progress   int
	Error      string
	StartedAt  string
	UpdatedAt  string
}

var (
	stTaskMu sync.RWMutex
	stTasks  = make(map[string]*storageTaskRecord)
)

func storageTaskKey(targetType, targetID string) string {
	return targetType + ":" + strings.TrimSpace(targetID)
}

// StartStorageTask registers an active storage operation for inline UI display and mirrors it to puqnas-jobs.
func (m *Manager) StartStorageTask(targetType, targetID, targetName, operation, title, phase string) string {
	id := fmt.Sprintf("storage-%s-%s-%d", targetType, strings.TrimSpace(targetID), time.Now().UTC().UnixNano())
	now := time.Now().UTC().Format(time.RFC3339)
	rec := &storageTaskRecord{
		JobID:      id,
		Operation:  operation,
		Title:      title,
		TargetType: targetType,
		TargetID:   strings.TrimSpace(targetID),
		TargetName: targetName,
		Status:     jobs.StatusRunning,
		Phase:      phase,
		Progress:   10,
		StartedAt:  now,
		UpdatedAt:  now,
	}
	stTaskMu.Lock()
	stTasks[storageTaskKey(targetType, targetID)] = rec
	cp := *rec
	stTaskMu.Unlock()

	mirrorStorageTaskToJobs(cp)
	m.InvalidateOverviewCache()
	return id
}

// UpdateStorageTask updates progress for an active storage task and mirrors to puqnas-jobs.
func (m *Manager) UpdateStorageTask(targetType, targetID, phase string, progress int) {
	key := storageTaskKey(targetType, targetID)
	stTaskMu.Lock()
	rec, ok := stTasks[key]
	if !ok {
		stTaskMu.Unlock()
		return
	}
	if phase != "" {
		rec.Phase = phase
	}
	if progress >= 0 {
		if progress > 100 {
			progress = 100
		}
		rec.Progress = progress
	}
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cp := *rec
	stTaskMu.Unlock()

	mirrorStorageTaskToJobs(cp)
}

// CompleteStorageTask marks an active storage task completed and mirrors to puqnas-jobs.
func (m *Manager) CompleteStorageTask(targetType, targetID, phase string) {
	key := storageTaskKey(targetType, targetID)
	stTaskMu.Lock()
	rec, ok := stTasks[key]
	if !ok {
		stTaskMu.Unlock()
		return
	}
	rec.Status = jobs.StatusCompleted
	rec.Progress = 100
	if phase != "" {
		rec.Phase = phase
	}
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cp := *rec
	delete(stTasks, key)
	stTaskMu.Unlock()

	mirrorStorageTaskToJobs(cp)
	m.InvalidateOverviewCache()
	_ = m.triggerOverviewRefresh()
}

// FailStorageTask marks an active storage task failed and mirrors to puqnas-jobs.
func (m *Manager) FailStorageTask(targetType, targetID string, err error) {
	key := storageTaskKey(targetType, targetID)
	stTaskMu.Lock()
	rec, ok := stTasks[key]
	if !ok {
		stTaskMu.Unlock()
		return
	}
	rec.Status = jobs.StatusFailed
	if err != nil {
		rec.Error = err.Error()
		rec.Phase = "Failed: " + err.Error()
	}
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cp := *rec
	delete(stTasks, key)
	stTaskMu.Unlock()

	mirrorStorageTaskToJobs(cp)
	m.InvalidateOverviewCache()
	_ = m.triggerOverviewRefresh()
}

// RunAsyncStorageTask launches fn in the background with puqnas-jobs mirroring and returns the job ID immediately.
func (m *Manager) RunAsyncStorageTask(targetType, targetID, targetName, operation, title, phase string, fn func() error) string {
	jobID := m.StartStorageTask(targetType, targetID, targetName, operation, title, phase)
	go func() {
		if err := fn(); err != nil {
			m.FailStorageTask(targetType, targetID, err)
			return
		}
		m.CompleteStorageTask(targetType, targetID, "Completed")
	}()
	return jobID
}

// activeTaskJobForTarget returns a PoolJobStatus if a Task Queue job is currently active for targetType/targetID.
func activeTaskJobForTarget(targetType, targetID string) *PoolJobStatus {
	key := storageTaskKey(targetType, targetID)
	stTaskMu.RLock()
	rec, ok := stTasks[key]
	if !ok || rec == nil || rec.Status != jobs.StatusRunning {
		stTaskMu.RUnlock()
		return nil
	}
	cp := *rec
	stTaskMu.RUnlock()

	return &PoolJobStatus{
		Operation: cp.Operation,
		Label:     cp.Phase,
		Percent:   float64(cp.Progress),
		Busy:      true,
	}
}

func mirrorStorageTaskToJobs(rec storageTaskRecord) {
	target := rec.TargetName
	if target == "" {
		target = rec.TargetID
	}
	finishedAt := ""
	if rec.Status == jobs.StatusCompleted || rec.Status == jobs.StatusFailed || rec.Status == jobs.StatusCancelled {
		finishedAt = rec.UpdatedAt
	}
	jobs.MirrorJob(jobs.Job{
		ID:          rec.JobID,
		Zone:        jobs.ZoneStorage,
		Title:       rec.Title,
		Phase:       rec.Phase,
		Type:        "storage_" + rec.Operation,
		Service:     "storage",
		Target:      target,
		Status:      rec.Status,
		Progress:    rec.Progress,
		Cancellable: false,
		Error:       rec.Error,
		CreatedAt:   rec.StartedAt,
		StartedAt:   rec.StartedAt,
		FinishedAt:  finishedAt,
		UpdatedAt:   rec.UpdatedAt,
	})
}

func hasActiveStorageTaskWithOp(op string) bool {
	stTaskMu.RLock()
	defer stTaskMu.RUnlock()
	for _, rec := range stTasks {
		if rec != nil && rec.Status == jobs.StatusRunning && rec.Operation == op {
			return true
		}
	}
	return false
}

func (m *Manager) reconcileOrphanCacheTasks(caches []SSDCacheStatus) {
	present := make(map[string]bool, len(caches))
	for _, c := range caches {
		present[c.ID] = true
	}
	var orphanIDs []string
	stTaskMu.RLock()
	for _, rec := range stTasks {
		if rec != nil && rec.Status == jobs.StatusRunning && rec.TargetType == "cache" && !present[rec.TargetID] {
			orphanIDs = append(orphanIDs, rec.TargetID)
		}
	}
	stTaskMu.RUnlock()
	for _, id := range orphanIDs {
		if m != nil && m.cacheJob(id) != nil {
			continue
		}
		m.CompleteStorageTask("cache", id, "Completed")
	}
}

var (
	mdSyncMirrorMu     sync.Mutex
	activeMDSyncMirror = make(map[string]jobs.Job)
)

// mirrorMDSyncJobs mirrors live MD RAID sync/resync/reshape/repair jobs and system RAID syncs into puqnas-jobs,
// skipping targets already tracked by explicit storage tasks or SSD cache jobs to avoid duplicates.
func (m *Manager) mirrorLiveMDSyncJobs(ov *StorageOverview) {
	if ov == nil {
		return
	}
	m.reconcileOrphanCacheTasks(ov.SSDCaches)
	mirrorMDSyncJobsFiltered(ov, func(cacheID string) bool {
		return m != nil && m.cacheJob(cacheID) != nil
	})
}

func mirrorMDSyncJobs(ov *StorageOverview) {
	mirrorMDSyncJobsFiltered(ov, nil)
}

func mirrorMDSyncJobsFiltered(ov *StorageOverview, hasCacheJob func(string) bool) {
	if ov == nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	seen := make(map[string]jobs.Job)

	if ov.SystemSyncJob != nil && ov.SystemSyncJob.Busy && !hasActiveStorageTaskWithOp("system_raid_sync") {
		id := "md-sync-system-raid"
		title := ov.SystemSyncJob.Label
		if title == "" {
			title = "System RAID Synchronization"
		}
		seen[id] = jobs.Job{
			ID:        id,
			Zone:      jobs.ZoneStorage,
			Title:     title,
			Phase:     ov.SystemSyncJob.ETAText,
			Type:      "storage_system_raid_sync",
			Service:   "storage",
			Target:    "md0/md1",
			Status:    jobs.StatusRunning,
			Progress:  int(math.Round(ov.SystemSyncJob.Percent)),
			SpeedBps:  int64(ov.SystemSyncJob.SpeedKBps * 1024),
			UpdatedAt: now,
		}
	}

	cacheJobByPool := make(map[string]*PoolJobStatus)
	for _, c := range ov.SSDCaches {
		if c.ActiveJob != nil && c.ActiveJob.Busy && c.PoolID != "" {
			cacheJobByPool[c.PoolID] = c.ActiveJob
		}
	}

	for _, p := range ov.Pools {
		if p.ActiveJob == nil || !p.ActiveJob.Busy {
			continue
		}
		if activeTaskJobForTarget("pool", p.ID) != nil {
			continue
		}
		if cj := cacheJobByPool[p.ID]; cj != nil && cj.Operation == p.ActiveJob.Operation && cj.Label == p.ActiveJob.Label {
			continue
		}
		id := "md-sync-pool-" + p.ID
		title := p.ActiveJob.Label
		if title == "" {
			title = "Storage Pool " + p.Name + " " + p.ActiveJob.Operation
		}
		seen[id] = jobs.Job{
			ID:        id,
			Zone:      jobs.ZoneStorage,
			Title:     title,
			Phase:     p.ActiveJob.ETAText,
			Type:      "storage_" + p.ActiveJob.Operation,
			Service:   "storage",
			Target:    p.Name,
			Status:    jobs.StatusRunning,
			Progress:  int(math.Round(p.ActiveJob.Percent)),
			SpeedBps:  int64(p.ActiveJob.SpeedKBps * 1024),
			UpdatedAt: now,
		}
	}

	for _, c := range ov.SSDCaches {
		if c.ActiveJob == nil || !c.ActiveJob.Busy {
			continue
		}
		if activeTaskJobForTarget("cache", c.ID) != nil || (hasCacheJob != nil && hasCacheJob(c.ID)) {
			continue
		}
		id := "md-sync-cache-" + c.ID
		title := c.ActiveJob.Label
		if title == "" {
			title = "SSD Cache " + c.ID + " " + c.ActiveJob.Operation
		}
		seen[id] = jobs.Job{
			ID:        id,
			Zone:      jobs.ZoneStorage,
			Title:     title,
			Phase:     c.ActiveJob.ETAText,
			Type:      "storage_" + c.ActiveJob.Operation,
			Service:   "storage",
			Target:    c.ID,
			Status:    jobs.StatusRunning,
			Progress:  int(math.Round(c.ActiveJob.Percent)),
			SpeedBps:  int64(c.ActiveJob.SpeedKBps * 1024),
			UpdatedAt: now,
		}
	}

	mdSyncMirrorMu.Lock()
	var toEmit []jobs.Job
	for id, j := range seen {
		prev, existed := activeMDSyncMirror[id]
		if !existed {
			j.CreatedAt = now
			j.StartedAt = now
		} else {
			j.CreatedAt = prev.CreatedAt
			j.StartedAt = prev.StartedAt
		}
		if !existed || prev.Progress != j.Progress || prev.Title != j.Title || prev.Phase != j.Phase {
			activeMDSyncMirror[id] = j
			toEmit = append(toEmit, j)
		}
	}
	for id, prev := range activeMDSyncMirror {
		if _, stillActive := seen[id]; !stillActive {
			delete(activeMDSyncMirror, id)
			prev.Status = jobs.StatusCompleted
			prev.Progress = 100
			prev.Phase = "Completed"
			prev.FinishedAt = now
			prev.UpdatedAt = now
			toEmit = append(toEmit, prev)
		}
	}
	mdSyncMirrorMu.Unlock()

	for _, j := range toEmit {
		jobs.MirrorJob(j)
	}
}
