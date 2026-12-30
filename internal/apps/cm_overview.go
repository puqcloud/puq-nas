// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/storage"
)

// CMContainerTopEntry is a compact container resource summary used by the Overview dashboard.
type CMContainerTopEntry struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Project         string  `json:"project,omitempty"`
	Service         string  `json:"service,omitempty"`
	State           string  `json:"state"`
	EffectiveStatus string  `json:"effective_status,omitempty"`
	Health          string  `json:"health,omitempty"`
	CPUPercent      float64 `json:"cpu_percent"`
	MemoryUsed      uint64  `json:"memory_used"`
	MemoryLimit     uint64  `json:"memory_limit"`
	MemoryPercent   float64 `json:"memory_percent"`
	NetRxBps        float64 `json:"net_rx_bps"`
	NetTxBps        float64 `json:"net_tx_bps"`
}

// CMContainerIssue describes a container that needs attention on the Overview dashboard.
type CMContainerIssue struct {
	Kind          string `json:"kind"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Project       string `json:"project,omitempty"`
	Service       string `json:"service,omitempty"`
	Status        string `json:"status"`
	Message       string `json:"message"`
	HealthFailing int    `json:"health_failing_streak,omitempty"`
	RestartCount  int    `json:"restart_count,omitempty"`
	ExitCode      int    `json:"exit_code,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
}

// GetCMOverview aggregates user projects, containers, images, volumes, and live resource metrics.
// It keeps engine status real-time, caches heavy Docker snapshots for 3.5s with singleflight,
// and returns an immediate degraded/cached snapshot when the engine is starting or unavailable.
func (m *Manager) GetCMOverview(ctx context.Context) map[string]any {
	var engineAny any = map[string]any{"state": "unavailable"}
	engineRunning := true
	if m.daemon != nil {
		engSt := m.daemon.Status(ctx)
		engineAny = engSt
		engineRunning = strings.EqualFold(engSt.State, "running")
	}
	if engineRunning {
		m.maybeAutoMigrate()
	}

	ops, recentErrors := m.recentOverviewOpsAndErrors()

	if !engineRunning {
		m.cmOverviewMu.Lock()
		cached := m.cmOverviewCache
		m.cmOverviewMu.Unlock()
		if cached != nil {
			return cloneOverviewWithDynamic(cached, engineAny, ops, recentErrors, true, true, false)
		}
		dCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		quotaVolumes := m.listQuotaVolumesWithRows(dCtx, nil, true)
		return m.buildCMOverviewMap(nil, nil, quotaVolumes, engineAny, ops, recentErrors, true, false, false)
	}

	const overviewCacheTTL = 3500 * time.Millisecond
	for {
		m.cmOverviewMu.Lock()
		if m.cmOverviewCache != nil && !m.cmOverviewAt.IsZero() && time.Since(m.cmOverviewAt) < overviewCacheTTL {
			cached := m.cmOverviewCache
			m.cmOverviewMu.Unlock()
			return cloneOverviewWithDynamic(cached, engineAny, ops, recentErrors, false, false, false)
		}
		if m.cmOverviewInflight {
			waitCh := m.cmOverviewWait
			m.cmOverviewMu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				m.cmOverviewMu.Lock()
				cached := m.cmOverviewCache
				m.cmOverviewMu.Unlock()
				if cached != nil {
					return cloneOverviewWithDynamic(cached, engineAny, ops, recentErrors, false, true, true)
				}
				return m.buildCMOverviewMap(nil, nil, nil, engineAny, ops, recentErrors, false, false, true)
			}
		}
		waitCh := make(chan struct{})
		m.cmOverviewInflight = true
		m.cmOverviewWait = waitCh
		m.cmOverviewMu.Unlock()

		collectCtx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		var rows []docker.ContainerSummary
		var listErr error
		if m.engine != nil {
			rows, listErr = m.engine.ListContainers(collectCtx, true, "")
		}

		var result map[string]any
		if listErr != nil {
			m.cmOverviewMu.Lock()
			cached := m.cmOverviewCache
			m.cmOverviewMu.Unlock()
			if cached != nil {
				result = cloneOverviewWithDynamic(cached, engineAny, ops, recentErrors, false, true, true)
			} else {
				quotaVolumes := m.listQuotaVolumesWithRows(collectCtx, nil, true)
				result = m.buildCMOverviewMap(nil, nil, quotaVolumes, engineAny, ops, recentErrors, false, false, true)
			}
		} else {
			containers := m.listUserContainersFromRows(collectCtx, rows, true)
			images := m.listUserImagesWithRows(collectCtx, rows, true)
			quotaVolumes := m.listQuotaVolumesWithRows(collectCtx, rows, true)
			result = m.buildCMOverviewMap(containers, images, quotaVolumes, engineAny, ops, recentErrors, false, false, false)
			m.cmOverviewMu.Lock()
			m.cmOverviewCache = result
			m.cmOverviewAt = time.Now()
			m.cmOverviewMu.Unlock()
		}
		cancel()

		m.cmOverviewMu.Lock()
		m.cmOverviewInflight = false
		m.cmOverviewWait = nil
		close(waitCh)
		m.cmOverviewMu.Unlock()
		return result
	}
}

func (m *Manager) recentOverviewOpsAndErrors() ([]CMOperation, []CMLogEntry) {
	ops := m.ListCMOperations()
	if len(ops) > 10 {
		ops = ops[:10]
	}
	if ops == nil {
		ops = []CMOperation{}
	}

	recentLogs := m.ListCMLogs()
	recentErrors := make([]CMLogEntry, 0, 10)
	for _, entry := range recentLogs {
		if strings.EqualFold(entry.Level, "ERROR") || strings.EqualFold(entry.Level, "WARN") {
			recentErrors = append(recentErrors, entry)
			if len(recentErrors) >= 10 {
				break
			}
		}
	}
	return ops, recentErrors
}

func cloneOverviewWithDynamic(base map[string]any, engine any, ops []CMOperation, recentErrors []CMLogEntry, degraded, cached, stale bool) map[string]any {
	out := make(map[string]any, len(base)+4)
	for k, v := range base {
		out[k] = v
	}
	out["engine"] = engine
	out["recent_operations"] = ops
	out["recent_errors"] = recentErrors
	if degraded {
		out["degraded"] = true
	} else {
		delete(out, "degraded")
	}
	if cached {
		out["cached"] = true
	} else {
		delete(out, "cached")
	}
	if stale {
		out["stale"] = true
	} else {
		delete(out, "stale")
	}
	return out
}

func (m *Manager) buildCMOverviewMap(
	containers []CMContainerRow,
	images []CMImageRow,
	quotaVolumes []CMQuotaVolume,
	engine any,
	ops []CMOperation,
	recentErrors []CMLogEntry,
	degraded bool,
	cached bool,
	stale bool,
) map[string]any {
	projects := m.buildUserProjectsFromContainers(containers)

	statusCounts := map[string]int{}
	var runningC, stoppedC, pausedC, restartingC, deadC int
	var healthyC, unhealthyC, startingC, noHealthC int
	var totalCPU, totalMemPct float64
	var totalMemUsed, totalMemLim, totalRx, totalTx uint64
	var totalRxBps, totalTxBps float64
	var totalBlockRead, totalBlockWrite uint64
	var totalBlockReadBps, totalBlockWriteBps float64

	top := make([]CMContainerTopEntry, 0, len(containers))
	issues := make([]CMContainerIssue, 0)

	for _, c := range containers {
		eff := strings.ToLower(strings.TrimSpace(c.EffectiveStatus))
		if eff == "" {
			eff = strings.ToLower(strings.TrimSpace(c.State))
		}
		if eff != "" {
			statusCounts[eff]++
		}
		running := strings.EqualFold(c.State, "running")
		if running {
			runningC++
			totalCPU += c.CPUPercent
			totalMemUsed += c.MemoryUsed
			totalMemLim += c.MemoryLim
			totalMemPct += c.MemoryPercent
			totalRx += c.NetRxBytes
			totalTx += c.NetTxBytes
			totalRxBps += c.NetRxBps
			totalTxBps += c.NetTxBps
			totalBlockRead += c.BlockRead
			totalBlockWrite += c.BlockWrite
			totalBlockReadBps += c.BlockReadBps
			totalBlockWriteBps += c.BlockWriteBps
		} else if strings.EqualFold(c.State, "restarting") || c.Restarting {
			restartingC++
		} else if strings.EqualFold(c.State, "paused") || c.Paused {
			pausedC++
		} else if strings.EqualFold(c.State, "dead") || c.Dead {
			deadC++
		} else {
			stoppedC++
		}
		if c.Restarting && eff != "restarting" {
			restartingC++
		}
		switch strings.ToLower(strings.TrimSpace(c.Health)) {
		case "healthy":
			healthyC++
		case "unhealthy":
			unhealthyC++
		case "starting":
			startingC++
		default:
			noHealthC++
		}

		top = append(top, CMContainerTopEntry{
			ID:              c.ID,
			Name:            c.Name,
			Project:         c.Project,
			Service:         c.Service,
			State:           c.State,
			EffectiveStatus: eff,
			Health:          c.Health,
			CPUPercent:      c.CPUPercent,
			MemoryUsed:      c.MemoryUsed,
			MemoryLimit:     c.MemoryLim,
			MemoryPercent:   c.MemoryPercent,
			NetRxBps:        c.NetRxBps,
			NetTxBps:        c.NetTxBps,
		})

		if issue, ok := containerIssueFor(c); ok {
			issues = append(issues, issue)
		}
	}

	// Project-level errors surface as issues too (skipping stale errors once running healthy).
	for _, p := range projects {
		if strings.TrimSpace(p.LastError) != "" && p.Status != "running" {
			issues = append(issues, CMContainerIssue{
				Kind:      "project",
				ID:        p.ID,
				Name:      p.Name,
				Project:   p.Name,
				ProjectID: p.ID,
				Status:    "error",
				Message:   p.LastError,
			})
		}
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Kind != issues[j].Kind {
			return issues[i].Kind < issues[j].Kind
		}
		return issues[i].Name < issues[j].Name
	})

	topByCPU := append([]CMContainerTopEntry(nil), top...)
	sort.Slice(topByCPU, func(i, j int) bool {
		if topByCPU[i].CPUPercent != topByCPU[j].CPUPercent {
			return topByCPU[i].CPUPercent > topByCPU[j].CPUPercent
		}
		if topByCPU[i].MemoryUsed != topByCPU[j].MemoryUsed {
			return topByCPU[i].MemoryUsed > topByCPU[j].MemoryUsed
		}
		return topByCPU[i].Name < topByCPU[j].Name
	})
	if len(topByCPU) > 5 {
		topByCPU = topByCPU[:5]
	}
	topByMem := append([]CMContainerTopEntry(nil), top...)
	sort.Slice(topByMem, func(i, j int) bool {
		if topByMem[i].MemoryUsed != topByMem[j].MemoryUsed {
			return topByMem[i].MemoryUsed > topByMem[j].MemoryUsed
		}
		if topByMem[i].CPUPercent != topByMem[j].CPUPercent {
			return topByMem[i].CPUPercent > topByMem[j].CPUPercent
		}
		return topByMem[i].Name < topByMem[j].Name
	})
	if len(topByMem) > 5 {
		topByMem = topByMem[:5]
	}

	var totalImgBytes, unusedImgBytes int64
	unusedImgs := 0
	for _, img := range images {
		totalImgBytes += img.Size
		if !img.InUse {
			unusedImgs++
			unusedImgBytes += img.Size
		}
	}

	var quotaUsed, quotaTotal uint64
	mountedVolumes := 0
	for _, v := range quotaVolumes {
		quotaUsed += v.UsedBytes
		quotaTotal += v.QuotaBytes
		if v.Mounted {
			mountedVolumes++
		}
	}

	var memoryPercent float64
	if totalMemLim > 0 {
		memoryPercent = float64(totalMemUsed) / float64(totalMemLim) * 100
	}

	if recentErrors == nil {
		recentErrors = []CMLogEntry{}
	}
	if ops == nil {
		ops = []CMOperation{}
	}
	if engine == nil {
		engine = map[string]any{"state": "unavailable"}
	}

	brokenPools := 0
	var storageWarnings []string
	m.cmMu.RLock()
	for _, pool := range m.cmStorages {
		if pool == nil || pool.Type == "pbs" || pool.Path == "" {
			continue
		}
		if volID := pool.VolumeID; volID != "" || storage.ExtractManagedVolumeID(pool.Path) != "" {
			if volID == "" {
				volID = storage.ExtractManagedVolumeID(pool.Path)
			}
			st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", volID))
			if !st.Mounted {
				brokenPools++
				storageWarnings = append(storageWarnings, fmt.Sprintf("Storage pool %q backing volume is crashed or unmounted", pool.Name))
			} else if st.ReadOnly {
				brokenPools++
				storageWarnings = append(storageWarnings, fmt.Sprintf("Storage pool %q backing volume is read-only (I/O error)", pool.Name))
			}
		} else if pool.Type == "nfs" && !isMountPointActive(pool.Path) {
			brokenPools++
			storageWarnings = append(storageWarnings, fmt.Sprintf("NFS storage pool %q is offline", pool.Name))
		}
	}
	m.cmMu.RUnlock()

	projectsOut := map[string]int{
		"total":         len(projects),
		"running":       countProjectsByStatus(projects, "running"),
		"partial":       countProjectsByStatus(projects, "partial"),
		"stopped":       countProjectsByStatus(projects, "stopped"),
		"error":         countProjectsByStatus(projects, "error") + countProjectsByStatus(projects, "storage_error"),
		"storage_error": countProjectsByStatus(projects, "storage_error"),
	}

	out := map[string]any{
		"engine":           engine,
		"broken_pools":     brokenPools,
		"storage_warnings": storageWarnings,
		"projects":         projectsOut,
		"containers": map[string]int{
			"total":      len(containers),
			"running":    runningC,
			"healthy":    healthyC,
			"unhealthy":  unhealthyC,
			"starting":   startingC,
			"restarting": restartingC,
			"paused":     pausedC,
			"dead":       deadC,
			"stopped":    stoppedC,
			"no_health":  noHealthC,
		},
		"images": map[string]any{
			"count":             len(images),
			"size_bytes":        totalImgBytes,
			"unused_count":      unusedImgs,
			"unused_size_bytes": unusedImgBytes,
		},
		"quota_volumes": map[string]any{
			"count":       len(quotaVolumes),
			"mounted":     mountedVolumes,
			"used_bytes":  quotaUsed,
			"quota_bytes": quotaTotal,
		},
		"telemetry": map[string]any{
			"cpu_percent":     totalCPU,
			"memory_used":     totalMemUsed,
			"memory_limit":    totalMemLim,
			"memory_percent":  memoryPercent,
			"net_rx_bytes":    totalRx,
			"net_tx_bytes":    totalTx,
			"net_rx_bps":      totalRxBps,
			"net_tx_bps":      totalTxBps,
			"block_read":      totalBlockRead,
			"block_write":     totalBlockWrite,
			"block_read_bps":  totalBlockReadBps,
			"block_write_bps": totalBlockWriteBps,
		},
		"top_containers":        topByCPU,
		"top_memory_containers": topByMem,
		"issues":                issues,
		"recent_operations":     ops,
		"recent_errors":         recentErrors,
		"status_counts":         statusCounts,
		"updated_at":            time.Now().UTC().Format(time.RFC3339),
	}
	if degraded {
		out["degraded"] = true
	}
	if cached {
		out["cached"] = true
	}
	if stale {
		out["stale"] = true
	}
	return out
}

func containerIssueFor(c CMContainerRow) (CMContainerIssue, bool) {
	eff := strings.ToLower(strings.TrimSpace(c.EffectiveStatus))
	if eff == "" {
		eff = strings.ToLower(strings.TrimSpace(c.State))
	}
	base := CMContainerIssue{
		Kind:          "container",
		ID:            c.ID,
		Name:          c.Name,
		Project:       c.Project,
		ProjectID:     c.ProjectID,
		Service:       c.Service,
		Status:        eff,
		HealthFailing: c.HealthFailingStreak,
		RestartCount:  c.RestartCount,
		ExitCode:      c.ExitCode,
	}
	switch eff {
	case "unhealthy":
		fails := c.HealthFailingStreak
		if fails > 0 {
			base.Message = fmt.Sprintf("Unhealthy (%d consecutive failures)", fails)
		} else {
			base.Message = "Healthcheck is failing"
		}
		return base, true
	case "restarting":
		if c.ExitCode != 0 {
			base.Message = fmt.Sprintf("Restarting (exit code %d, restarts %d)", c.ExitCode, c.RestartCount)
		} else {
			base.Message = fmt.Sprintf("Restarting (restarts %d)", c.RestartCount)
		}
		return base, true
	case "dead":
		base.Message = "Container is dead"
		return base, true
	case "exited":
		if c.ExitCode != 0 {
			base.Message = fmt.Sprintf("Exited with code %d", c.ExitCode)
			return base, true
		}
	}
	if c.State == "stopped" && c.ExitCode != 0 {
		base.Status = "exited"
		base.Message = fmt.Sprintf("Exited with code %d", c.ExitCode)
		return base, true
	}
	return CMContainerIssue{}, false
}
