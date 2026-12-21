// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (m *Manager) resolveMaintenanceVolumes(target string) ([]VolumeRecord, *PoolRecord, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, nil, err
	}
	target = strings.TrimSpace(target)
	if target == "" || strings.EqualFold(target, "all") || strings.EqualFold(target, "global") {
		var out []VolumeRecord
		for _, v := range cfg.Volumes {
			mounted, _, _, _ := inspectBtrfsMount(v.MountPath)
			if mounted {
				out = append(out, v)
			}
		}
		return out, nil, nil
	}
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == target || strings.EqualFold(cfg.Volumes[i].Name, target) {
			var pool *PoolRecord
			for pi := range cfg.Pools {
				if cfg.Pools[pi].ID == cfg.Volumes[i].PoolID {
					poolCopy := cfg.Pools[pi]
					pool = &poolCopy
					break
				}
			}
			return []VolumeRecord{cfg.Volumes[i]}, pool, nil
		}
	}
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == target || strings.EqualFold(cfg.Pools[i].Name, target) {
			poolCopy := cfg.Pools[i]
			var out []VolumeRecord
			for _, v := range cfg.Volumes {
				if v.PoolID == poolCopy.ID {
					out = append(out, v)
				}
			}
			return out, &poolCopy, nil
		}
	}
	return nil, nil, fmt.Errorf("storage target %q not found", target)
}

func (m *Manager) poolByID(cfg *PoolsConfig, poolID string) *PoolRecord {
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == poolID {
			p := cfg.Pools[i]
			return &p
		}
	}
	return nil
}

// RunMaintenanceScrub executes 2-phase data scrubbing synchronously for one target or all volumes/pools.
func (m *Manager) RunMaintenanceScrub(target string) (string, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return "", err
	}
	vols, matchedPool, err := m.resolveMaintenanceVolumes(target)
	if err != nil {
		return "", err
	}
	if len(vols) == 0 && matchedPool == nil {
		return "No mounted Btrfs volumes found for data scrubbing.", nil
	}

	var lines []string
	var errs []string
	for _, v := range vols {
		mounted, _, _, _ := inspectBtrfsMount(v.MountPath)
		if !mounted {
			lines = append(lines, fmt.Sprintf("%s: skipped (not mounted)", v.Name))
			continue
		}
		pool := m.poolByID(&cfg, v.PoolID)
		if pool != nil {
			if busy, _ := m.isPoolBusy(*pool); busy {
				msg := fmt.Sprintf("%s: skipped (pool busy)", v.Name)
				lines = append(lines, msg)
				errs = append(errs, msg)
				continue
			}
		}

		now := time.Now().UTC().Format(time.RFC3339)
		m.mu.Lock()
		m.scrubs[v.ID] = &ScrubStatus{
			VolumeID:  v.ID,
			State:     "running",
			Note:      "Scheduled 2-phase scrub: running btrfs scrub",
			StartedAt: now,
		}
		m.mu.Unlock()
		m.recordVolumeOp(v.ID, "scrub", "running", now, "", "Scheduled 2-phase scrub", "", "")

		out, runErr := runCmdOutput("btrfs", "scrub", "start", "-B", v.MountPath)
		if runErr != nil {
			errMsg := fmt.Sprintf("Phase 1 btrfs scrub failed: %v (%s)", runErr, strings.TrimSpace(out))
			m.setScrubState(v.ID, "failed", errMsg)
			m.recordVolumeOp(v.ID, "scrub", "failed", now, time.Now().UTC().Format(time.RFC3339), "Scheduled scrub failed", "", errMsg)
			m.emitChange("scrub_failed", "error", "Data Scrubbing failed on "+v.Name, errMsg)
			lines = append(lines, fmt.Sprintf("%s: FAILED - %s", v.Name, errMsg))
			errs = append(errs, errMsg)
			continue
		}

		checkedLayers, activeLayers := triggerPoolRAIDCheck(pool)
		note := formatScrubCompletionNote(checkedLayers, activeLayers)
		m.setScrubState(v.ID, "completed", note)
		m.recordVolumeOp(v.ID, "scrub", "completed", now, time.Now().UTC().Format(time.RFC3339), note, fmt.Sprintf("Checked RAID layers: %d, already active: %d", checkedLayers, activeLayers), "")
		m.setScrubState(v.ID, "completed", note)
		poolID := ""
		if pool != nil {
			poolID = pool.ID
		}
		m.persistScrubResult(v.ID, poolID, time.Now().UTC().Format(time.RFC3339), note)
		m.emitChange("scrub_completed", "info", "Data Scrubbing completed on "+v.Name, note)
		lines = append(lines, fmt.Sprintf("%s: %s\n%s", v.Name, note, strings.TrimSpace(out)))
	}

	if len(vols) == 0 && matchedPool != nil {
		if busy, _ := m.isPoolBusy(*matchedPool); busy {
			return "", fmt.Errorf("pool %q is busy", matchedPool.Name)
		}
		checked, active := triggerPoolRAIDCheck(matchedPool)
		note := formatScrubCompletionNote(checked, active)
		m.persistScrubResult("", matchedPool.ID, time.Now().UTC().Format(time.RFC3339), note)
		lines = append(lines, fmt.Sprintf("%s: %s", matchedPool.Name, note))
	}

	summary := strings.TrimSpace(strings.Join(lines, "\n\n"))
	if len(errs) > 0 {
		return summary, fmt.Errorf("data scrubbing encountered %d error(s): %s", len(errs), strings.Join(errs, "; "))
	}
	return summary, nil
}

func triggerPoolRAIDCheck(p *PoolRecord) (checkedLayers, activeLayers int) {
	if p == nil {
		return 0, 0
	}
	for _, layer := range p.Layers {
		if layer.MDDev == "" || len(layer.Partitions) < 2 || layer.MDLevel == "raid0" || layer.MDLevel == "linear" {
			continue
		}
		mdName := filepath.Base(layer.MDDev)
		syncPath := filepath.Join("/sys/block", mdName, "md", "sync_action")
		curRaw, _ := os.ReadFile(syncPath)
		curAction := strings.TrimSpace(string(curRaw))
		if curAction == "idle" || curAction == "" {
			if os.WriteFile(syncPath, []byte("check\n"), 0o644) == nil {
				checkedLayers++
			}
		} else {
			activeLayers++
		}
	}
	return checkedLayers, activeLayers
}

// RunMaintenanceDefrag runs online Btrfs defragmentation synchronously across one or all mounted volumes.
func (m *Manager) RunMaintenanceDefrag(target string) (string, error) {
	vols, _, err := m.resolveMaintenanceVolumes(target)
	if err != nil {
		return "", err
	}
	if len(vols) == 0 {
		return "No mounted Btrfs volumes found for defragmentation.", nil
	}

	var lines []string
	var errs []string
	for _, v := range vols {
		mounted, _, _, _ := inspectBtrfsMount(v.MountPath)
		if !mounted {
			lines = append(lines, fmt.Sprintf("%s: skipped (not mounted)", v.Name))
			continue
		}
		dfStart := time.Now().UTC().Format(time.RFC3339)
		m.mu.Lock()
		m.defrags[v.ID] = &ScrubStatus{
			VolumeID:  v.ID,
			State:     "running",
			Note:      "Running scheduled Btrfs defragmentation",
			StartedAt: dfStart,
		}
		m.mu.Unlock()
		m.recordVolumeOp(v.ID, "defrag", "running", dfStart, "", "Scheduled Btrfs defragmentation", "", "")

		out, runErr := runCmdOutput("btrfs", "filesystem", "defragment", "-r", v.MountPath)
		if runErr != nil {
			errMsg := fmt.Sprintf("Defragmentation failed: %v (%s)", runErr, strings.TrimSpace(out))
			m.setDefragState(v.ID, "failed", errMsg)
			m.recordVolumeOp(v.ID, "defrag", "failed", dfStart, time.Now().UTC().Format(time.RFC3339), "Scheduled defragmentation failed", "", errMsg)
			m.emitChange("defrag_failed", "error", "Defragmentation failed on "+v.Name, errMsg)
			lines = append(lines, fmt.Sprintf("%s: FAILED - %s", v.Name, errMsg))
			errs = append(errs, errMsg)
			continue
		}
		m.setDefragState(v.ID, "completed", "Btrfs defragmentation completed")
		m.recordVolumeOp(v.ID, "defrag", "completed", dfStart, time.Now().UTC().Format(time.RFC3339), "Btrfs defragmentation completed", "Target: "+v.MountPath, "")
		m.emitChange("defrag_completed", "info", "File system defragmentation completed on "+v.Name, "Scheduled Btrfs defragmentation finished cleanly.")
		lines = append(lines, fmt.Sprintf("%s (%s): defragmentation completed", v.Name, v.MountPath))
	}

	summary := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(errs) > 0 {
		return summary, fmt.Errorf("volume defragmentation encountered %d error(s)", len(errs))
	}
	return summary, nil
}

// RunBtrfsBalance runs filtered Btrfs block group balancing (-dusage=50 -musage=50) synchronously.
func (m *Manager) RunBtrfsBalance(target string) (string, error) {
	vols, _, err := m.resolveMaintenanceVolumes(target)
	if err != nil {
		return "", err
	}
	if len(vols) == 0 {
		return "No mounted Btrfs volumes found for Btrfs balance.", nil
	}

	var lines []string
	var errs []string
	for _, v := range vols {
		mounted, _, _, _ := inspectBtrfsMount(v.MountPath)
		if !mounted {
			lines = append(lines, fmt.Sprintf("%s: skipped (not mounted)", v.Name))
			continue
		}
		out, runErr := runCmdOutput("btrfs", "balance", "start", "-dusage=50", "-musage=50", v.MountPath)
		if runErr != nil {
			errMsg := fmt.Sprintf("%s: balance failed: %v (%s)", v.Name, runErr, strings.TrimSpace(out))
			lines = append(lines, errMsg)
			errs = append(errs, errMsg)
			continue
		}
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = "balance completed"
		}
		m.emitChange("balance_completed", "info", "Btrfs balance completed on "+v.Name, msg)
		lines = append(lines, fmt.Sprintf("%s (%s): %s", v.Name, v.MountPath, msg))
	}
	summary := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(errs) > 0 {
		return summary, fmt.Errorf("btrfs balance encountered %d error(s)", len(errs))
	}
	return summary, nil
}

// RunSSDTrim invokes fstrim on one or all mounted Btrfs volumes.
func (m *Manager) RunSSDTrim(target string) (string, error) {
	vols, _, err := m.resolveMaintenanceVolumes(target)
	if err != nil {
		return "", err
	}
	if len(vols) == 0 {
		return "No mounted volumes found for TRIM.", nil
	}

	var lines []string
	var fatalErrs []string
	for _, v := range vols {
		mounted, _, _, _ := inspectBtrfsMount(v.MountPath)
		if !mounted {
			lines = append(lines, fmt.Sprintf("%s: skipped (not mounted)", v.Name))
			continue
		}
		out, runErr := runCmdOutput("fstrim", "-v", v.MountPath)
		trimmedOut := strings.TrimSpace(out)
		if runErr != nil {
			low := strings.ToLower(trimmedOut + " " + runErr.Error())
			if strings.Contains(low, "not supported") || strings.Contains(low, "eopnotsupp") {
				lines = append(lines, fmt.Sprintf("%s (%s): skipped (%s)", v.Name, v.MountPath, trimmedOut))
				continue
			}
			msg := fmt.Sprintf("%s (%s): fstrim failed: %v (%s)", v.Name, v.MountPath, runErr, trimmedOut)
			lines = append(lines, msg)
			fatalErrs = append(fatalErrs, msg)
			continue
		}
		if trimmedOut == "" {
			trimmedOut = fmt.Sprintf("%s: trimmed", v.MountPath)
		}
		lines = append(lines, fmt.Sprintf("%s: %s", v.Name, trimmedOut))
	}
	summary := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(fatalErrs) > 0 {
		return summary, fmt.Errorf("fstrim encountered %d error(s)", len(fatalErrs))
	}
	return summary, nil
}
