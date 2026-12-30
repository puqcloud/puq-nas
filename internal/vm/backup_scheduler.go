// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (m *Manager) loadBackupSchedules() {
	if m.store == nil {
		return
	}
	st, err := m.store.LoadAll()
	if err != nil || st == nil {
		return
	}
	m.schedMu.Lock()
	if m.backupJobs == nil {
		m.backupJobs = make(map[string]*VMBackupScheduleJob)
	}
	for id, j := range st.BackupJobs {
		if j != nil && id != "" {
			cp := *j
			if cp.NextRunAt == "" && cp.Enabled {
				cp.NextRunAt = computeNextBackupRun(cp.Schedule, time.Now().UTC()).Format(time.RFC3339)
			}
			m.backupJobs[id] = &cp
		}
	}
	m.schedMu.Unlock()
}

// ListBackupJobs returns all configured scheduled backup jobs sorted by creation time/ID.
func (m *Manager) ListBackupJobs() []VMBackupScheduleJob {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	out := make([]VMBackupScheduleJob, 0, len(m.backupJobs))
	for _, j := range m.backupJobs {
		if j == nil {
			continue
		}
		cp := *j
		cp.VMUUIDs = append([]string(nil), j.VMUUIDs...)
		cp.VMIDs = append([]int(nil), j.VMIDs...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// UpsertBackupJob creates or updates a Proxmox-style scheduled backup job.
func (m *Manager) UpsertBackupJob(job VMBackupScheduleJob, actor string) (VMBackupScheduleJob, error) {
	if strings.TrimSpace(job.StorageID) == "" {
		return VMBackupScheduleJob{}, errors.New("storage_id is required")
	}
	m.mu.RLock()
	ds := m.datastores[job.StorageID]
	m.mu.RUnlock()
	if ds == nil {
		return VMBackupScheduleJob{}, fmt.Errorf("datastore %q not found", job.StorageID)
	}
	if !datastoreAllowsContent(ds, "backup") {
		return VMBackupScheduleJob{}, fmt.Errorf("datastore %q does not allow backup content", job.StorageID)
	}
	if strings.TrimSpace(job.Schedule) == "" {
		job.Schedule = "03:00"
	}
	nextAt, err := ComputeNextBackupRunChecked(job.Schedule, time.Now().UTC())
	if err != nil {
		return VMBackupScheduleJob{}, fmt.Errorf("invalid schedule %q: %w", job.Schedule, err)
	}
	if job.SelectionMode == "" {
		job.SelectionMode = "all"
	}
	if job.Mode == "" {
		job.Mode = "snapshot"
	}
	if job.Compress == "" {
		job.Compress = "zstd"
	}
	if job.ID == "" {
		job.ID = newShortID("bjob")
		job.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if job.Enabled {
		job.NextRunAt = nextAt.Format(time.RFC3339)
	} else {
		job.NextRunAt = ""
	}

	m.schedMu.Lock()
	if m.backupJobs == nil {
		m.backupJobs = make(map[string]*VMBackupScheduleJob)
	}
	if existing := m.backupJobs[job.ID]; existing != nil && job.CreatedAt == "" {
		job.CreatedAt = existing.CreatedAt
		if job.LastRunAt == "" {
			job.LastRunAt = existing.LastRunAt
			job.LastStatus = existing.LastStatus
		}
	}
	cp := job
	cp.VMUUIDs = append([]string(nil), job.VMUUIDs...)
	cp.VMIDs = append([]int(nil), job.VMIDs...)
	m.backupJobs[job.ID] = &cp
	snapshot := make(map[string]*VMBackupScheduleJob, len(m.backupJobs))
	for k, v := range m.backupJobs {
		c := *v
		snapshot[k] = &c
	}
	m.schedMu.Unlock()

	if m.store != nil {
		_ = m.store.SaveBackupJobs(snapshot)
	}
	m.appendLog("Information", actor, "", fmt.Sprintf("Saved backup schedule %s (storage=%s, schedule=%s).", job.ID, job.StorageID, job.Schedule))
	return job, nil
}

// DeleteBackupJob removes a scheduled backup job.
func (m *Manager) DeleteBackupJob(id, actor string) error {
	m.schedMu.Lock()
	if _, ok := m.backupJobs[id]; !ok {
		m.schedMu.Unlock()
		return fmt.Errorf("backup job %q not found", id)
	}
	delete(m.backupJobs, id)
	snapshot := make(map[string]*VMBackupScheduleJob, len(m.backupJobs))
	for k, v := range m.backupJobs {
		c := *v
		snapshot[k] = &c
	}
	m.schedMu.Unlock()

	if m.store != nil {
		_ = m.store.SaveBackupJobs(snapshot)
	}
	m.appendLog("Information", actor, "", fmt.Sprintf("Deleted backup schedule %s.", id))
	return nil
}

// RunBackupJobNow executes a backup job immediately in the background VMOperation queue.
func (m *Manager) RunBackupJobNow(id, actor string) (*VMOperation, error) {
	m.opMu.RLock()
	for _, existing := range m.operations {
		if existing != nil && existing.Kind == "vm_backup_job" && (existing.Status == "running" || existing.Status == "queued") && existing.TargetID == id {
			m.opMu.RUnlock()
			return nil, fmt.Errorf("%w: backup job %s is already running", ErrOperationConflict, id)
		}
	}
	m.opMu.RUnlock()

	m.schedMu.Lock()
	jobPtr := m.backupJobs[id]
	if jobPtr == nil {
		m.schedMu.Unlock()
		return nil, fmt.Errorf("backup job %q not found", id)
	}
	job := *jobPtr
	job.VMUUIDs = append([]string(nil), jobPtr.VMUUIDs...)
	job.VMIDs = append([]int(nil), jobPtr.VMIDs...)
	m.schedMu.Unlock()

	op, bgCtx := m.startOperationWithTarget("vm_backup_job", fmt.Sprintf("Backup Job %s (%s)", job.ID, job.StorageID), "backup_job", job.StorageID, "backup_job", job.ID, "", "", "", actor, true)
	go m.executeBackupJob(bgCtx, op.ID, job, actor)
	return op, nil
}

func (m *Manager) executeBackupJob(ctx context.Context, opID string, job VMBackupScheduleJob, actor string) {
	vmUUIDs := m.resolveBackupJobVMUUIDs(job)
	if len(vmUUIDs) == 0 {
		m.finishOperation(opID, "completed", "No matching VMs to back up", "")
		m.recordBackupJobStatus(job.ID, "ok (0 VMs)")
		return
	}

	m.mu.RLock()
	ds := m.datastores[job.StorageID]
	var dsPath string
	var dsRet VMBackupRetention
	if ds != nil {
		dsPath = ds.Path
		dsRet = ds.Retention
	}
	m.mu.RUnlock()

	ret := job.Retention
	if job.UseStorageDefault {
		ret = dsRet
	}

	var failed []string
	total := len(vmUUIDs)
	for idx, vmUUID := range vmUUIDs {
		if ctx.Err() != nil {
			m.finishOperation(opID, "cancelled", "", "cancelled")
			m.recordBackupJobStatus(job.ID, "cancelled")
			return
		}
		m.mu.RLock()
		cfg := m.vms[vmUUID]
		vmName := vmUUID
		legacyVMID := 0
		if cfg != nil {
			vmName = cfg.Name
			legacyVMID = cfg.VMID
		}
		m.mu.RUnlock()

		pct := float64(idx) / float64(total) * 100.0
		m.updateOperation(opID, fmt.Sprintf("Backing up %q", vmName), pct, 0, 0, 0, 0, fmt.Sprintf("[%d/%d] Starting %q", idx+1, total, vmName))
		notes := expandBackupNoteTemplate(job.NoteTemplate, vmUUID, vmName, m.nodeID)
		rec, err := m.CreateVMBackupWithOptions(ctx, vmUUID, job.StorageID, "", job.Mode, job.Compress, notes, false, 0, job.ZstdThreads, actor)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", vmName, err))
			m.updateOperation(opID, fmt.Sprintf("%q failed", vmName), pct, 0, 0, 0, 0, fmt.Sprintf("ERROR %q: %v", vmName, err))
			continue
		}
		if dsPath != "" {
			PruneVMBackupsRetention(filepath.Join(dsPath, "backups"), vmUUID, legacyVMID, ret)
		}
		m.updateOperation(opID, fmt.Sprintf("Finished %q", vmName), float64(idx+1)/float64(total)*100.0, 0, 0, 0, 0, fmt.Sprintf("OK %q -> %s", vmName, rec.FileName))
	}

	if len(failed) > 0 {
		errSummary := strings.Join(failed, "; ")
		m.finishOperation(opID, "failed", "", errSummary)
		m.recordBackupJobStatus(job.ID, "error: "+errSummary)
		return
	}
	m.finishOperation(opID, "completed", fmt.Sprintf("Backed up %d VM(s)", total), "")
	m.recordBackupJobStatus(job.ID, fmt.Sprintf("ok (%d VMs)", total))
}

func (m *Manager) recordBackupJobStatus(id, status string) {
	now := time.Now().UTC()
	m.schedMu.Lock()
	if j := m.backupJobs[id]; j != nil {
		j.LastRunAt = now.Format(time.RFC3339)
		j.LastStatus = status
		if j.Enabled {
			j.NextRunAt = computeNextBackupRun(j.Schedule, now.Add(time.Minute)).Format(time.RFC3339)
		}
	}
	snapshot := make(map[string]*VMBackupScheduleJob, len(m.backupJobs))
	for k, v := range m.backupJobs {
		c := *v
		snapshot[k] = &c
	}
	m.schedMu.Unlock()
	if m.store != nil {
		_ = m.store.SaveBackupJobs(snapshot)
	}
}

func (m *Manager) resolveBackupJobVMUUIDs(job VMBackupScheduleJob) []string {
	selected := make(map[string]bool, len(job.VMUUIDs)+len(job.VMIDs))
	for _, u := range job.VMUUIDs {
		if trimmed := strings.ToLower(strings.TrimSpace(u)); trimmed != "" {
			selected[trimmed] = true
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(job.VMUUIDs) == 0 && len(job.VMIDs) > 0 {
		legacySet := make(map[int]bool, len(job.VMIDs))
		for _, id := range job.VMIDs {
			legacySet[id] = true
		}
		for _, cfg := range m.vms {
			if cfg != nil && legacySet[cfg.VMID] {
				selected[cfg.UUID] = true
			}
		}
	}
	for _, pid := range job.PoolIDs {
		if pool := m.pools[strings.TrimSpace(pid)]; pool != nil {
			for _, u := range pool.VMUUIDs {
				if strings.TrimSpace(u) != "" {
					selected[strings.TrimSpace(u)] = true
				}
			}
		}
	}
	var out []string
	for uuid, cfg := range m.vms {
		if cfg == nil || cfg.Template {
			continue
		}
		switch job.SelectionMode {
		case "include":
			if selected[uuid] {
				out = append(out, uuid)
			}
		case "exclude":
			if !selected[uuid] {
				out = append(out, uuid)
			}
		default: // "all"
			out = append(out, uuid)
		}
	}
	sort.Strings(out)
	return out
}

func expandBackupNoteTemplate(tpl, vmUUID, vmName, node string) string {
	if strings.TrimSpace(tpl) == "" {
		return ""
	}
	r := strings.NewReplacer(
		"{{guestname}}", vmName,
		"{{uuid}}", vmUUID,
		"{{vmid}}", shortVMUUID(vmUUID),
		"{{node}}", node,
		"{{cluster}}", "single-node",
	)
	return r.Replace(tpl)
}

func (m *Manager) backupSchedulerLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.schedMu.Lock()
			var due []VMBackupScheduleJob
			for _, j := range m.backupJobs {
				if j == nil || !j.Enabled || j.NextRunAt == "" {
					continue
				}
				nextAt, err := time.Parse(time.RFC3339, j.NextRunAt)
				if err != nil {
					continue
				}
				if !now.UTC().Before(nextAt) {
					cp := *j
					cp.VMUUIDs = append([]string(nil), j.VMUUIDs...)
					cp.VMIDs = append([]int(nil), j.VMIDs...)
					j.NextRunAt = computeNextBackupRun(j.Schedule, now.UTC().Add(time.Minute)).Format(time.RFC3339)
					due = append(due, cp)
				}
			}
			m.schedMu.Unlock()
			for _, job := range due {
				op, bgCtx := m.startOperation("vm_backup_job", fmt.Sprintf("Scheduled Backup %s (%s)", job.ID, job.StorageID), "backup_job", job.StorageID, "", "", "scheduler", true)
				go m.executeBackupJob(bgCtx, op.ID, job, "scheduler")
			}
		}
	}
}

// computeNextBackupRun computes the next run time for a schedule, falling back to +24h if invalid.
func computeNextBackupRun(schedule string, from time.Time) time.Time {
	next, err := ComputeNextBackupRunChecked(schedule, from)
	if err != nil {
		return from.UTC().Add(24 * time.Hour)
	}
	return next
}

// ComputeNextBackupRunChecked parses Proxmox/systemd calendar expressions, named shorthands, and 5-field cron.
func ComputeNextBackupRunChecked(schedule string, from time.Time) (time.Time, error) {
	s := strings.ToLower(strings.TrimSpace(schedule))
	now := from.UTC()
	switch s {
	case "", "daily":
		s = "03:00"
	case "minutely":
		return now.Truncate(time.Minute).Add(time.Minute), nil
	case "hourly":
		return now.Truncate(time.Hour).Add(time.Hour), nil
	case "weekly":
		s = "mon 00:00"
	case "monthly":
		s = "*-01 00:00"
	case "yearly", "annually":
		s = "*-01-01 00:00"
	}
	if strings.HasPrefix(s, "every ") {
		rest := strings.TrimSpace(strings.TrimPrefix(s, "every "))
		if strings.HasSuffix(rest, "h") {
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(rest, "h"))); err == nil && n > 0 {
				return now.Truncate(time.Hour).Add(time.Duration(n) * time.Hour), nil
			}
		}
		if strings.HasSuffix(rest, "m") {
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(rest, "m"))); err == nil && n > 0 {
				return now.Truncate(time.Minute).Add(time.Duration(n) * time.Minute), nil
			}
		}
	}

	fields := strings.Fields(s)
	if len(fields) == 5 && !strings.Contains(s, ":") && !strings.Contains(s, ",") {
		return evalCronSchedule(fields, now)
	}

	return evalCalendarSchedule(s, now)
}

func evalCronSchedule(fields []string, now time.Time) (time.Time, error) {
	mins, err := parseNumSet(fields[0], 0, 59, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("cron minute: %w", err)
	}
	hours, err := parseNumSet(fields[1], 0, 23, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("cron hour: %w", err)
	}
	doms, err := parseNumSet(fields[2], 1, 31, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("cron day-of-month: %w", err)
	}
	months, err := parseNumSet(fields[3], 1, 12, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("cron month: %w", err)
	}
	dows, err := parseCronDowSet(fields[4])
	if err != nil {
		return time.Time{}, fmt.Errorf("cron day-of-week: %w", err)
	}
	return searchNextMatch(now, nil, months, doms, dows, []hmPair{{hours: hours, mins: mins}})
}

type hmPair struct {
	hours map[int]bool
	mins  map[int]bool
}

func evalCalendarSchedule(s string, now time.Time) (time.Time, error) {
	// Split comma-separated time lists (e.g. "02:30, 22:30" or "mon..fri 02:30, 22:30")
	// while keeping intra-field commas like "2,22:30" or "mon,wed,fri 02:30" intact.
	var rawParts []string
	if strings.Contains(s, ",") {
		parts := strings.Split(s, ",")
		if strings.Contains(parts[0], ":") {
			rawParts = parts
		} else {
			rawParts = []string{s}
		}
	} else {
		rawParts = []string{s}
	}
	firstTokens := strings.Fields(strings.TrimSpace(rawParts[0]))
	if len(firstTokens) == 0 {
		return time.Time{}, errors.New("empty schedule")
	}

	var weekdayTok, dateTok string
	idx := 0
	if idx < len(firstTokens) && isWeekdayToken(firstTokens[idx]) {
		weekdayTok = firstTokens[idx]
		idx++
	}
	if idx < len(firstTokens) && !strings.Contains(firstTokens[idx], ":") && strings.Contains(firstTokens[idx], "-") {
		dateTok = firstTokens[idx]
		idx++
	}
	if idx >= len(firstTokens) {
		return time.Time{}, errors.New("missing time specification")
	}
	timeExprs := []string{strings.Join(firstTokens[idx:], " ")}
	for _, extra := range rawParts[1:] {
		trimmed := strings.TrimSpace(extra)
		if trimmed == "" {
			continue
		}
		// Handle weekday lists like "mon,wed,fri 02:30" where a comma split a weekday token
		if isWeekdayToken(trimmed) && len(timeExprs) == 1 && !strings.Contains(timeExprs[0], ":") {
			weekdayTok = weekdayTok + "," + trimmed
			continue
		}
		if weekdayTok != "" && dateTok == "" && idx == 1 && !strings.Contains(timeExprs[0], ":") && isWeekdayToken(timeExprs[0]) {
			weekdayTok = weekdayTok + "," + timeExprs[0]
			sub := strings.Fields(trimmed)
			if len(sub) > 1 && !strings.Contains(sub[0], ":") && strings.Contains(sub[0], "-") {
				dateTok = sub[0]
				timeExprs = []string{strings.Join(sub[1:], " ")}
			} else {
				timeExprs = []string{trimmed}
			}
			continue
		}
		timeExprs = append(timeExprs, trimmed)
	}

	// Also support "mon,wed,fri 02:30" where spaces only separate weekday from time
	if weekdayTok == "" && len(firstTokens) >= 2 && strings.Contains(firstTokens[0], ",") {
		allWD := true
		for _, p := range strings.Split(firstTokens[0], ",") {
			if !isWeekdayToken(p) {
				allWD = false
				break
			}
		}
		if allWD {
			weekdayTok = firstTokens[0]
			timeExprs[0] = strings.Join(firstTokens[1:], " ")
		}
	}

	var dows map[int]bool
	if weekdayTok != "" {
		var err error
		dows, err = parseWeekdaySet(weekdayTok)
		if err != nil {
			return time.Time{}, err
		}
	}

	var years, months, doms map[int]bool
	if dateTok != "" {
		parts := strings.Split(dateTok, "-")
		switch len(parts) {
		case 2: // MM-DD (e.g. *-01 or *-1..7)
			var err error
			if months, err = parseNumSet(parts[0], 1, 12, false); err != nil {
				return time.Time{}, fmt.Errorf("month: %w", err)
			}
			if doms, err = parseNumSet(parts[1], 1, 31, false); err != nil {
				return time.Time{}, fmt.Errorf("day: %w", err)
			}
		case 3: // YYYY-MM-DD (e.g. *-01-01)
			var err error
			if parts[0] != "*" {
				if years, err = parseNumSet(parts[0], 1970, 2100, false); err != nil {
					return time.Time{}, fmt.Errorf("year: %w", err)
				}
			}
			if months, err = parseNumSet(parts[1], 1, 12, false); err != nil {
				return time.Time{}, fmt.Errorf("month: %w", err)
			}
			if doms, err = parseNumSet(parts[2], 1, 31, false); err != nil {
				return time.Time{}, fmt.Errorf("day: %w", err)
			}
		default:
			return time.Time{}, fmt.Errorf("invalid date spec %q", dateTok)
		}
	}

	var pairs []hmPair
	for _, te := range timeExprs {
		te = strings.TrimSpace(te)
		if te == "" {
			continue
		}
		hm := strings.Split(te, ":")
		if len(hm) < 2 || len(hm) > 3 {
			return time.Time{}, fmt.Errorf("invalid time spec %q", te)
		}
		hours, err := parseNumSet(hm[0], 0, 23, false)
		if err != nil {
			return time.Time{}, fmt.Errorf("hour in %q: %w", te, err)
		}
		mins, err := parseNumSet(hm[1], 0, 59, false)
		if err != nil {
			return time.Time{}, fmt.Errorf("minute in %q: %w", te, err)
		}
		pairs = append(pairs, hmPair{hours: hours, mins: mins})
	}
	if len(pairs) == 0 {
		return time.Time{}, errors.New("no valid time spec")
	}

	return searchNextMatch(now, years, months, doms, dows, pairs)
}

func searchNextMatch(now time.Time, years, months, doms, dows map[int]bool, pairs []hmPair) (time.Time, error) {
	startDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	for d := 0; d <= 800; d++ {
		day := startDay.AddDate(0, 0, d)
		if years != nil && !years[day.Year()] {
			continue
		}
		if months != nil && !months[int(day.Month())] {
			continue
		}
		if doms != nil && !doms[day.Day()] {
			continue
		}
		if dows != nil && !dows[int(day.Weekday())] {
			continue
		}
		for h := 0; h < 24; h++ {
			for m := 0; m < 60; m++ {
				matched := false
				for _, p := range pairs {
					if p.hours[h] && p.mins[m] {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
				cand := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.UTC)
				if cand.After(now) {
					return cand, nil
				}
			}
		}
	}
	return time.Time{}, errors.New("no matching run time within 800 days")
}

var calWeekdays = map[string]int{
	"sun": 0, "sunday": 0,
	"mon": 1, "monday": 1,
	"tue": 2, "tuesday": 2,
	"wed": 3, "wednesday": 3,
	"thu": 4, "thursday": 4,
	"fri": 5, "friday": 5,
	"sat": 6, "saturday": 6,
}

func isWeekdayToken(tok string) bool {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return false
	}
	for _, seg := range strings.Split(tok, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return false
		}
		var parts []string
		if strings.Contains(seg, "..") {
			parts = strings.Split(seg, "..")
		} else if strings.Contains(seg, "-") {
			parts = strings.Split(seg, "-")
		} else {
			parts = []string{seg}
		}
		for _, p := range parts {
			if _, ok := calWeekdays[strings.TrimSpace(p)]; !ok {
				return false
			}
		}
	}
	return true
}

func parseWeekdaySet(tok string) (map[int]bool, error) {
	out := make(map[int]bool)
	for _, seg := range strings.Split(tok, ",") {
		seg = strings.TrimSpace(seg)
		var a, b string
		if strings.Contains(seg, "..") {
			p := strings.SplitN(seg, "..", 2)
			a, b = p[0], p[1]
		} else if strings.Contains(seg, "-") {
			p := strings.SplitN(seg, "-", 2)
			a, b = p[0], p[1]
		} else {
			wd, ok := calWeekdays[seg]
			if !ok {
				return nil, fmt.Errorf("unknown weekday %q", seg)
			}
			out[wd] = true
			continue
		}
		start, ok1 := calWeekdays[strings.TrimSpace(a)]
		end, ok2 := calWeekdays[strings.TrimSpace(b)]
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("invalid weekday range %q", seg)
		}
		for cur := start; ; cur = (cur + 1) % 7 {
			out[cur] = true
			if cur == end {
				break
			}
		}
	}
	return out, nil
}

func parseCronDowSet(tok string) (map[int]bool, error) {
	raw, err := parseNumSet(tok, 0, 7, true)
	if err != nil {
		return nil, err
	}
	if raw[7] {
		raw[0] = true
		delete(raw, 7)
	}
	return raw, nil
}

func parseNumSet(tok string, minVal, maxVal int, cronStyle bool) (map[int]bool, error) {
	out := make(map[int]bool)
	for _, seg := range strings.Split(tok, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return nil, errors.New("empty numeric token")
		}
		step := 1
		hasSlash := false
		if slashIdx := strings.IndexByte(seg, '/'); slashIdx >= 0 {
			st, err := strconv.Atoi(strings.TrimSpace(seg[slashIdx+1:]))
			if err != nil || st <= 0 {
				return nil, fmt.Errorf("invalid step in %q", seg)
			}
			step = st
			hasSlash = true
			seg = strings.TrimSpace(seg[:slashIdx])
		}
		var lo, hi int
		switch {
		case seg == "*":
			lo, hi = minVal, maxVal
		case strings.Contains(seg, ".."):
			p := strings.SplitN(seg, "..", 2)
			var err error
			if lo, err = strconv.Atoi(strings.TrimSpace(p[0])); err != nil {
				return nil, err
			}
			if hi, err = strconv.Atoi(strings.TrimSpace(p[1])); err != nil {
				return nil, err
			}
		case strings.Contains(seg, "-"):
			p := strings.SplitN(seg, "-", 2)
			var err error
			if lo, err = strconv.Atoi(strings.TrimSpace(p[0])); err != nil {
				return nil, err
			}
			if hi, err = strconv.Atoi(strings.TrimSpace(p[1])); err != nil {
				return nil, err
			}
		default:
			v, err := strconv.Atoi(seg)
			if err != nil {
				return nil, fmt.Errorf("invalid number %q", seg)
			}
			lo = v
			if hasSlash && !cronStyle {
				hi = maxVal
			} else {
				hi = v
			}
		}
		if lo < minVal || hi > maxVal || lo > hi {
			return nil, fmt.Errorf("value %d..%d out of bounds %d..%d", lo, hi, minVal, maxVal)
		}
		for v := lo; v <= hi; v += step {
			out[v] = true
		}
	}
	return out, nil
}
