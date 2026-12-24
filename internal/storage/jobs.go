// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PoolJobStatus summarizes an active background MD/LVM/Btrfs job with % and ETA.
type PoolJobStatus struct {
	Operation  string  `json:"operation"`
	Label      string  `json:"label"`
	Percent    float64 `json:"percent"`
	ETAText    string  `json:"eta_text,omitempty"`
	Speed      string  `json:"speed,omitempty"`
	SpeedKBps  float64 `json:"speed_kbps,omitempty"`
	Step       int     `json:"step,omitempty"`
	TotalSteps int     `json:"total_steps,omitempty"`
	Busy       bool    `json:"busy"`
}

var (
	mdHeaderLineRe = regexp.MustCompile(`^(md\d+)\s*:\s*`)
	mdProgressRe   = regexp.MustCompile(`(recovery|resync|reshape|check|repair)\s*=\s*([0-9]+(?:\.[0-9]+)?)%`)
	mdFinishRe     = regexp.MustCompile(`finish=([^\s]+)`)
	mdSpeedRe      = regexp.MustCompile(`speed=([^\s]+)`)
	mdSpeedValueRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([KMG]?)B?/sec$`)
)

// parseMDSpeedKBps converts an /proc/mdstat speed value such as "36496K/sec"
// or "1.2M/sec" into KB/s for consistent client-side formatting.
func parseMDSpeedKBps(raw string) float64 {
	m := mdSpeedValueRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return 0
	}
	value, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	switch m[2] {
	case "":
		value /= 1024
	case "M":
		value *= 1024
	case "G":
		value *= 1024 * 1024
	}
	return value
}

// ParseMDStatProgress extracts live sync/recovery/reshape/check percentage, ETA, and speed per md device name (e.g. "md10").
func ParseMDStatProgress(raw string) map[string]PoolJobStatus {
	out := make(map[string]PoolJobStatus)
	var currentMD string
	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			currentMD = ""
			continue
		}
		if m := mdHeaderLineRe.FindStringSubmatch(trim); len(m) == 2 {
			currentMD = m[1]
			continue
		}
		if currentMD == "" {
			continue
		}
		if m := mdProgressRe.FindStringSubmatch(trim); len(m) == 3 {
			pct, _ := strconv.ParseFloat(m[2], 64)
			op := m[1]
			stateOp := op
			label := "Optimizing in the background"
			switch op {
			case "recovery":
				label = "Recovering / Rebuilding RAID"
			case "resync":
				label = "Resyncing RAID array"
			case "reshape":
				label = "Reshaping RAID array"
			case "check", "repair":
				// mdadm uses "repair" for a parity check as well as for array repair;
				// in /proc/mdstat this is the Data Scrubbing phase, not a rebuild.
				label = "Data Scrubbing (RAID parity check)"
				stateOp = "scrub"
			}
			eta := ""
			if fm := mdFinishRe.FindStringSubmatch(trim); len(fm) == 2 {
				eta = "Time left: " + fm[1]
			}
			spd := ""
			var spdKBps float64
			if sm := mdSpeedRe.FindStringSubmatch(trim); len(sm) == 2 {
				spd = sm[1]
				spdKBps = parseMDSpeedKBps(spd)
			}
			out[currentMD] = PoolJobStatus{
				Operation: stateOp,
				Label:     label,
				Percent:   pct,
				ETAText:   eta,
				Speed:     spd,
				SpeedKBps: spdKBps,
				Busy:      true,
			}
		}
	}
	return out
}

func readMDStatProgress() map[string]PoolJobStatus {
	raw, err := os.ReadFile("/proc/mdstat")
	if err != nil {
		return map[string]PoolJobStatus{}
	}
	return ParseMDStatProgress(string(raw))
}

func (m *Manager) poolLiveJobLocked(p PoolRecord, mdProgress map[string]PoolJobStatus) *PoolJobStatus {
	var tracked *PoolJobStatus
	if cur, ok := m.jobs[p.ID]; ok && cur != nil && cur.Busy {
		cp := *cur
		tracked = &cp
	}

	var mdLive *PoolJobStatus
	for _, layer := range p.Layers {
		if layer.MDDev == "" {
			continue
		}
		name := filepath.Base(layer.MDDev)
		if st, ok := mdProgress[name]; ok && st.Busy {
			cp := st
			mdLive = &cp
			break
		}
	}

	if tracked != nil && mdLive != nil {
		tracked.Percent = mdLive.Percent
		if mdLive.ETAText != "" {
			tracked.ETAText = mdLive.ETAText
		}
		if mdLive.Speed != "" {
			tracked.Speed = mdLive.Speed
			tracked.SpeedKBps = mdLive.SpeedKBps
		}
		return tracked
	}
	if tracked != nil {
		return tracked
	}
	return mdLive
}

func (m *Manager) isPoolBusy(p PoolRecord) (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.jobs[p.ID]; ok && cur != nil && cur.Busy {
		return true, cur.Label
	}
	mdProg := readMDStatProgress()
	if live := m.poolLiveJobLocked(p, mdProg); live != nil && live.Busy {
		return true, live.Label
	}
	for _, st := range m.scrubs {
		if st != nil && st.State == "running" {
			return true, "Data Scrubbing"
		}
	}
	for _, st := range m.defrags {
		if st != nil && st.State == "running" {
			return true, "Defragmentation"
		}
	}
	for _, st := range m.balances {
		if st != nil && st.State == "running" {
			return true, "Btrfs Balance"
		}
	}
	return false, ""
}

func (m *Manager) setPoolJob(poolID string, job *PoolJobStatus) {
	m.mu.Lock()
	if job == nil {
		delete(m.jobs, poolID)
	} else {
		cp := *job
		m.jobs[poolID] = &cp
	}
	m.mu.Unlock()
	m.InvalidateOverviewCache()
}

func (m *Manager) watchMDProgressAsync(poolID, poolName, opKey, opLabel string, step, totalSteps int, mdDevs []string, onDone func() error) {
	m.setPoolJob(poolID, &PoolJobStatus{
		Operation:  opKey,
		Label:      opLabel,
		Percent:    0,
		Step:       step,
		TotalSteps: totalSteps,
		Busy:       true,
	})
	m.emitJobProgress(poolID)

	go func() {
		// Brief initial window to catch mdadm starting background sync/reshape.
		time.Sleep(1 * time.Second)
		for {
			mdProg := readMDStatProgress()
			var active *PoolJobStatus
			for _, dev := range mdDevs {
				if dev == "" {
					continue
				}
				if st, ok := mdProg[filepath.Base(dev)]; ok && st.Busy {
					cp := st
					active = &cp
					break
				}
			}
			if active == nil {
				break
			}
			m.setPoolJob(poolID, &PoolJobStatus{
				Operation:  opKey,
				Label:      opLabel,
				Percent:    active.Percent,
				ETAText:    active.ETAText,
				Speed:      active.Speed,
				SpeedKBps:  active.SpeedKBps,
				Step:       step,
				TotalSteps: totalSteps,
				Busy:       true,
			})
			m.emitJobProgress(poolID)
			time.Sleep(2 * time.Second)
		}

		// Clear current step job BEFORE invoking onDone so chained Step 2/2 is not overwritten.
		m.setPoolJob(poolID, nil)
		if onDone != nil {
			if doneErr := onDone(); doneErr != nil {
				m.emitChange(opKey+"_failed", "error", fmt.Sprintf("%s failed on %s", opLabel, poolName), doneErr.Error())
				return
			}
		}
		if totalSteps <= 1 || step >= totalSteps {
			m.emitChange(opKey+"_completed", "info", fmt.Sprintf("%s completed on %s", opLabel, poolName), fmt.Sprintf("Storage pool %s is healthy and ready.", poolName))
		}
	}()
}

func (m *Manager) emitJobProgress(poolID string) {
	m.emitChange("job_progress", "", "", poolID)
}

func (m *Manager) setSystemSyncJob(diskDevs []string, job *PoolJobStatus) {
	m.mu.Lock()
	if job == nil {
		m.sysSyncJob = nil
		m.sysSyncDisks = nil
	} else {
		cp := *job
		m.sysSyncJob = &cp
		if len(diskDevs) > 0 {
			m.sysSyncDisks = append([]string(nil), diskDevs...)
		}
	}
	m.mu.Unlock()
}

func (m *Manager) isSystemSyncActive() bool {
	m.mu.Lock()
	tracked := m.sysSyncJob != nil && m.sysSyncJob.Busy
	m.mu.Unlock()
	if tracked {
		return true
	}
	mdProg := readMDStatProgress()
	return mdProg["md0"].Busy || mdProg["md1"].Busy
}

func (m *Manager) resolveSystemSyncJobLocked(mdProg map[string]PoolJobStatus) (*PoolJobStatus, []string) {
	var base *PoolJobStatus
	if m.sysSyncJob != nil && m.sysSyncJob.Busy {
		cp := *m.sysSyncJob
		base = &cp
	}

	var live *PoolJobStatus
	step := 1
	label := "Initializing 12 GiB System RAID (md0)"
	if st, ok := mdProg["md0"]; ok && st.Busy {
		cp := st
		live = &cp
		step = 1
		label = "Syncing 10 GiB System Mirror (md0)"
	} else if st, ok := mdProg["md1"]; ok && st.Busy {
		cp := st
		live = &cp
		step = 2
		label = "Syncing 2 GiB Encrypted Swap Mirror (md1)"
	}

	if base != nil {
		if live != nil {
			base.Percent = live.Percent
			base.ETAText = live.ETAText
			base.Speed = live.Speed
			base.SpeedKBps = live.SpeedKBps
			base.Step = step
			base.TotalSteps = 2
			base.Label = label
		}
		return base, append([]string(nil), m.sysSyncDisks...)
	}
	if live != nil {
		live.Operation = "sys_sync"
		live.Step = step
		live.TotalSteps = 2
		live.Label = label
		return live, append([]string(nil), m.sysSyncDisks...)
	}
	return nil, nil
}

func (m *Manager) watchSystemMDProgressAsync(diskDevs []string) {
	joined := strings.Join(diskDevs, ", ")
	go func() {
		time.Sleep(1 * time.Second)
		for {
			mdProg := readMDStatProgress()
			md0St, md0Busy := mdProg["md0"]
			md1St, md1Busy := mdProg["md1"]
			if !md0Busy && !md1Busy {
				break
			}
			var job PoolJobStatus
			if md0Busy {
				job = PoolJobStatus{
					Operation:  "sys_sync",
					Label:      "Syncing 10 GiB System Mirror (md0)",
					Percent:    md0St.Percent,
					ETAText:    md0St.ETAText,
					Speed:      md0St.Speed,
					SpeedKBps:  md0St.SpeedKBps,
					Step:       1,
					TotalSteps: 2,
					Busy:       true,
				}
			} else {
				job = PoolJobStatus{
					Operation:  "sys_sync",
					Label:      "Syncing 2 GiB Encrypted Swap Mirror (md1)",
					Percent:    md1St.Percent,
					ETAText:    md1St.ETAText,
					Speed:      md1St.Speed,
					SpeedKBps:  md1St.SpeedKBps,
					Step:       2,
					TotalSteps: 2,
					Busy:       true,
				}
			}
			m.setSystemSyncJob(diskDevs, &job)
			m.emitJobProgress("system")
			time.Sleep(1500 * time.Millisecond)
		}

		m.setSystemSyncJob(nil, nil)
		m.emitChange(
			"system_raid_synced",
			"info",
			fmt.Sprintf("System RAID initialized (%d drive(s))", len(diskDevs)),
			fmt.Sprintf("%s joined 10 GiB md0 (OS) and 2 GiB md1 (swap) cleanly and is ready for pool allocation.", joined),
		)
	}()
}

// PowerBlockerTask describes an active storage task that blocks or warns before Restart/Shut Down.
type PowerBlockerTask struct {
	Scope     string  `json:"scope"`
	Target    string  `json:"target"`
	Operation string  `json:"operation"`
	Label     string  `json:"label"`
	Percent   float64 `json:"percent"`
	Severity  string  `json:"severity"` // "critical" | "warning"
}

// PowerPreflight summarizes active disk/RAID operations that affect reboot or shutdown safety.
type PowerPreflight struct {
	CanPowerAction bool               `json:"can_power_action"`
	CriticalTasks  []PowerBlockerTask `json:"critical_tasks"`
	WarningTasks   []PowerBlockerTask `json:"warning_tasks"`
}

// PowerPreflight inspects running pool jobs, volume expansions/maintenance, and mdstat progress
// to classify reboot/shutdown safety.
func (m *Manager) PowerPreflight() PowerPreflight {
	res := PowerPreflight{
		CanPowerAction: true,
		CriticalTasks:  []PowerBlockerTask{},
		WarningTasks:   []PowerBlockerTask{},
	}

	mdProg := readMDStatProgress()
	poolNames := make(map[string]string)
	volNames := make(map[string]string)
	var pools []PoolRecord
	var caches []SSDCacheRecord
	if cfg, err := m.loadConfig(); err == nil {
		pools = cfg.Pools
		caches = cfg.Caches
		for _, p := range cfg.Pools {
			poolNames[p.ID] = p.Name
		}
		for _, v := range cfg.Volumes {
			volNames[v.ID] = v.Name
		}
	}

	m.mu.Lock()

	if sysJob, _ := m.resolveSystemSyncJobLocked(mdProg); sysJob != nil && sysJob.Busy {
		res.WarningTasks = append(res.WarningTasks, PowerBlockerTask{
			Scope:     "system_raid",
			Target:    "System RAID (md0/md1)",
			Operation: sysJob.Operation,
			Label:     sysJob.Label,
			Percent:   sysJob.Percent,
			Severity:  "warning",
		})
	}

	for _, p := range pools {
		job := m.poolLiveJobLocked(p, mdProg)
		if job == nil || !job.Busy {
			continue
		}
		target := p.Name
		if target == "" {
			target = p.ID
		}
		sev := "warning"
		switch job.Operation {
		case "add_drive", "change_raid", "reshape", "create", "remove":
			sev = "critical"
		}
		task := PowerBlockerTask{
			Scope:     "pool",
			Target:    target,
			Operation: job.Operation,
			Label:     job.Label,
			Percent:   job.Percent,
			Severity:  sev,
		}
		if sev == "critical" {
			res.CriticalTasks = append(res.CriticalTasks, task)
		} else {
			res.WarningTasks = append(res.WarningTasks, task)
		}
	}

	for _, c := range caches {
		job := m.jobs["cache:"+c.ID]
		if job == nil || !job.Busy {
			continue
		}
		target := c.ID
		if vn := volNames[c.VolumeID]; vn != "" {
			target = vn + " (" + c.ID + ")"
		}
		res.CriticalTasks = append(res.CriticalTasks, PowerBlockerTask{
			Scope:     "ssd_cache",
			Target:    target,
			Operation: job.Operation,
			Label:     job.Label,
			Percent:   job.Percent,
			Severity:  "critical",
		})
	}
	for k, job := range m.jobs {
		if !strings.HasPrefix(k, "cache:") || job == nil || !job.Busy {
			continue
		}
		cid := strings.TrimPrefix(k, "cache:")
		seen := false
		for _, c := range caches {
			if c.ID == cid {
				seen = true
				break
			}
		}
		if seen {
			continue
		}
		res.CriticalTasks = append(res.CriticalTasks, PowerBlockerTask{
			Scope:     "ssd_cache",
			Target:    cid,
			Operation: job.Operation,
			Label:     job.Label,
			Percent:   job.Percent,
			Severity:  "critical",
		})
	}

	for dev, active := range m.activeErases {
		if !active {
			continue
		}
		res.CriticalTasks = append(res.CriticalTasks, PowerBlockerTask{
			Scope:     "drive",
			Target:    dev,
			Operation: "secure_erase",
			Label:     "Secure Erasing Drive",
			Severity:  "critical",
		})
	}

	for vid, expanding := range m.expandingVols {
		if !expanding {
			continue
		}
		target := volNames[vid]
		if target == "" {
			target = vid
		}
		res.CriticalTasks = append(res.CriticalTasks, PowerBlockerTask{
			Scope:     "volume",
			Target:    target,
			Operation: "expand_volume",
			Label:     "Expanding encrypted Btrfs volume filesystem",
			Severity:  "critical",
		})
	}

	for vid, st := range m.scrubs {
		if st != nil && st.State == "running" {
			target := volNames[vid]
			if target == "" {
				target = vid
			}
			res.WarningTasks = append(res.WarningTasks, PowerBlockerTask{
				Scope:     "volume",
				Target:    target,
				Operation: "scrub",
				Label:     "Data Scrubbing",
				Severity:  "warning",
			})
		}
	}
	for vid, st := range m.defrags {
		if st != nil && st.State == "running" {
			target := volNames[vid]
			if target == "" {
				target = vid
			}
			res.WarningTasks = append(res.WarningTasks, PowerBlockerTask{
				Scope:     "volume",
				Target:    target,
				Operation: "defrag",
				Label:     "File System Defragmentation",
				Severity:  "warning",
			})
		}
	}
	m.mu.Unlock()

	m.benchmarkMu.Lock()
	for _, job := range m.benchmarkJobs {
		if job == nil || (job.Status != benchmarkStatusRunning && job.Status != benchmarkStatusQueued) {
			continue
		}
		label := "Drive Benchmark (" + job.Status + ")"
		if job.CurrentTest != "" {
			label = fmt.Sprintf("Drive Benchmark (%s)", job.CurrentTest)
		}
		pct := float64(job.CompletedTests) * 100 / 3
		res.WarningTasks = append(res.WarningTasks, PowerBlockerTask{
			Scope:     "drive",
			Target:    job.Device,
			Operation: "benchmark",
			Label:     label,
			Percent:   pct,
			Severity:  "warning",
		})
	}
	m.benchmarkMu.Unlock()

	m.volBenchmarkMu.Lock()
	for _, job := range m.volBenchmarkJobs {
		if job == nil || (job.Status != benchmarkStatusRunning && job.Status != benchmarkStatusQueued) {
			continue
		}
		label := "Volume Benchmark (" + job.Status + ")"
		if job.CurrentTest != "" {
			label = fmt.Sprintf("Volume Benchmark (%s)", job.CurrentTest)
		}
		pct := float64(job.CompletedTests) * 100 / 3
		target := job.VolumeName
		if target == "" {
			target = job.VolumeID
		}
		res.WarningTasks = append(res.WarningTasks, PowerBlockerTask{
			Scope:     "volume",
			Target:    target,
			Operation: "benchmark",
			Label:     label,
			Percent:   pct,
			Severity:  "warning",
		})
	}
	m.volBenchmarkMu.Unlock()

	m.locMu.Lock()
	if m.activeMigration != nil && m.activeMigration.Status == "running" {
		res.CriticalTasks = append(res.CriticalTasks, PowerBlockerTask{
			Scope:     "volume",
			Target:    m.activeMigration.TargetVolumeName,
			Operation: "migrate_location",
			Label:     fmt.Sprintf("Migrating %s (%s)", m.activeMigration.RoleLabel, m.activeMigration.Phase),
			Percent:   m.activeMigration.Percent,
			Severity:  "critical",
		})
	}
	m.locMu.Unlock()

	m.wipeMu.Lock()
	for _, wj := range m.wipeJobs {
		if wj == nil || wj.Status != "running" {
			continue
		}
		res.WarningTasks = append(res.WarningTasks, PowerBlockerTask{
			Scope:     "disk",
			Target:    wj.DevPath,
			Operation: "wipe",
			Label:     fmt.Sprintf("%s (%s)", wj.PassLabel, wj.Method),
			Percent:   float64(wj.OverallPercent),
			Severity:  "warning",
		})
	}
	m.wipeMu.Unlock()

	res.CanPowerAction = len(res.CriticalTasks) == 0
	return res
}
