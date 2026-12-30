// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/jobs"
)

const cmOperationsVaultFile = "cm-operations.json"

// ErrCMConflict indicates a concurrent conflicting operation on the same Container Manager resource.
var ErrCMConflict = errors.New("operation conflict")

type cmOperationState struct {
	mu               sync.Mutex
	op               CMOperation
	layerOrder       []string
	layersByID       map[string]CMLayerProgress
	cancel           context.CancelFunc
	onChange         func(snap CMOperation, terminal bool)
	lastMirroredNano int64
}

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	composeBarRe     = regexp.MustCompile(`\[[=>\s-]{4,}\]`)
	composeLayerLine = regexp.MustCompile(`^([0-9a-f]{12})\s+(Waiting|Pulling fs layer|Downloading|Verifying Checksum|Download complete|Extracting|Pull complete|Already exists)\b(.*)$`)
	bytePairRe       = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*([kKmMgGtT]?i?[bB])\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*([kKmMgGtT]?i?[bB])`)
)

func stripANSI(s string) string {
	return ansiEscapeRe.ReplaceAllString(s, "")
}

// parseComposeLayerLine parses a Docker Compose pull/extract layer progress line.
func parseComposeLayerLine(raw string) (CMLayerProgress, bool) {
	clean := strings.TrimSpace(stripANSI(raw))
	m := composeLayerLine.FindStringSubmatch(clean)
	if len(m) != 4 {
		return CMLayerProgress{}, false
	}
	id := m[1]
	status := m[2]
	rest := strings.TrimSpace(composeBarRe.ReplaceAllString(m[3], ""))
	pct := 0
	switch status {
	case "Waiting", "Pulling fs layer":
		pct = 5
	case "Downloading":
		pct = 15
	case "Verifying Checksum":
		pct = 90
	case "Download complete":
		pct = 100
	case "Extracting":
		pct = 50
	case "Pull complete", "Already exists":
		pct = 100
	}
	if bm := bytePairRe.FindStringSubmatch(rest); len(bm) == 5 {
		cur := parseHumanSizeBytes(bm[1], bm[2])
		tot := parseHumanSizeBytes(bm[3], bm[4])
		if tot > 0 {
			calc := int((cur * 100) / tot)
			if calc < 0 {
				calc = 0
			}
			if calc > 100 {
				calc = 100
			}
			pct = calc
		}
	}
	return CMLayerProgress{
		ID:      id,
		Status:  status,
		Detail:  rest,
		Percent: pct,
	}, true
}

func parseHumanSizeBytes(valStr, unit string) float64 {
	v, err := strconv.ParseFloat(valStr, 64)
	if err != nil || v < 0 {
		return 0
	}
	switch strings.ToLower(unit) {
	case "b":
		return v
	case "kb", "kib":
		return v * 1024
	case "mb", "mib":
		return v * 1024 * 1024
	case "gb", "gib":
		return v * 1024 * 1024 * 1024
	case "tb", "tib":
		return v * 1024 * 1024 * 1024 * 1024
	default:
		return v
	}
}

// sanitizeCMErrorSummary removes ANSI codes, ASCII progress bars, and layer-progress spam from Compose error strings.
func sanitizeCMErrorSummary(err error) string {
	if err == nil {
		return ""
	}
	s := stripANSI(err.Error())
	s = composeBarRe.ReplaceAllString(s, "")
	parts := strings.Split(s, " | ")
	if len(parts) > 1 {
		kept := make([]string, 0, len(parts))
		for _, part := range parts {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			if _, isLayer := parseComposeLayerLine(trimmed); isLayer {
				continue
			}
			if idx := strings.Index(trimmed, " ("); idx >= 0 {
				after := strings.TrimSpace(trimmed[idx+2:])
				if _, isLayer := parseComposeLayerLine(after); isLayer {
					trimmed = strings.TrimSpace(trimmed[:idx])
				}
			}
			if trimmed != "" {
				kept = append(kept, trimmed)
			}
		}
		if len(kept) > 0 {
			s = strings.Join(kept, " | ")
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 420 {
		s = s[:420] + "..."
	}
	return s
}

func (st *cmOperationState) recordLine(raw string) {
	clean := strings.TrimSpace(stripANSI(raw))
	if clean == "" {
		return
	}
	st.mu.Lock()
	if layer, ok := parseComposeLayerLine(clean); ok {
		if _, exists := st.layersByID[layer.ID]; !exists {
			st.layerOrder = append(st.layerOrder, layer.ID)
		}
		st.layersByID[layer.ID] = layer
		if len(st.layerOrder) > 0 {
			sum := 0
			doneCnt := 0
			for _, lid := range st.layerOrder {
				lp := st.layersByID[lid]
				sum += lp.Percent
				if lp.Percent >= 100 {
					doneCnt++
				}
			}
			st.op.Percent = float64(sum) / float64(len(st.layerOrder))
			st.op.Phase = fmt.Sprintf("Processing image layers (%d/%d)...", doneCnt, len(st.layerOrder))
		}
		cb := st.onChange
		var snap CMOperation
		shouldEmit := false
		if cb != nil {
			now := time.Now().UnixNano()
			if now-st.lastMirroredNano >= 350_000_000 {
				st.lastMirroredNano = now
				snap = st.op
				shouldEmit = true
			}
		}
		st.mu.Unlock()
		if shouldEmit && cb != nil {
			cb(snap, false)
		}
		return
	}
	st.op.Lines = append(st.op.Lines, clean)
	if len(st.op.Lines) > 250 {
		st.op.Lines = st.op.Lines[len(st.op.Lines)-250:]
	}
	if len(clean) > 120 {
		st.op.Phase = clean[:120] + "..."
	} else {
		st.op.Phase = clean
	}
	cb := st.onChange
	var snap CMOperation
	shouldEmit := false
	if cb != nil {
		now := time.Now().UnixNano()
		if now-st.lastMirroredNano >= 350_000_000 {
			st.lastMirroredNano = now
			snap = st.op
			shouldEmit = true
		}
	}
	st.mu.Unlock()
	if shouldEmit && cb != nil {
		cb(snap, false)
	}
}

func (st *cmOperationState) setProgress(phase string, pct float64, done, total, speedBps, etaSec int64) {
	st.mu.Lock()
	if phase != "" {
		st.op.Phase = phase
	}
	if pct >= 0 {
		if pct > 100 {
			pct = 100
		}
		st.op.Percent = pct
	}
	if done >= 0 {
		st.op.BytesDone = done
	}
	if total >= 0 {
		st.op.BytesTotal = total
	}
	if speedBps >= 0 {
		st.op.SpeedBytesSec = speedBps
	}
	if etaSec >= 0 {
		st.op.ETASeconds = etaSec
	}
	cb := st.onChange
	var snap CMOperation
	shouldEmit := false
	if cb != nil {
		now := time.Now().UnixNano()
		if now-st.lastMirroredNano >= 350_000_000 {
			st.lastMirroredNano = now
			snap = st.op
			shouldEmit = true
		}
	}
	st.mu.Unlock()
	if shouldEmit && cb != nil {
		cb(snap, false)
	}
}

func (st *cmOperationState) markRunning(phase string) {
	st.mu.Lock()
	st.op.Status = "running"
	if phase != "" {
		st.op.Phase = phase
	}
	cb := st.onChange
	var snap CMOperation
	if cb != nil {
		st.lastMirroredNano = time.Now().UnixNano()
		snap = st.op
	}
	st.mu.Unlock()
	if cb != nil {
		cb(snap, false)
	}
}

func (st *cmOperationState) finish(status, errMsg, summary string) {
	st.mu.Lock()
	st.op.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	st.op.Status = status
	st.op.Error = errMsg
	if summary != "" {
		st.op.ResultSummary = summary
	}
	if status == "completed" {
		st.op.Percent = 100
		st.op.Phase = "Completed"
		st.op.ETASeconds = 0
		if st.op.BytesTotal > 0 {
			st.op.BytesDone = st.op.BytesTotal
		}
	} else if status == "cancelled" {
		st.op.Phase = "Cancelled"
	} else if status == "failed" {
		st.op.Phase = "Failed"
	}
	cb := st.onChange
	var snap CMOperation
	if cb != nil {
		st.lastMirroredNano = time.Now().UnixNano()
		snap = st.op
	}
	st.mu.Unlock()
	if cb != nil {
		cb(snap, true)
	}
}

func (st *cmOperationState) snapshot() CMOperation {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := st.op
	out.Layers = make([]CMLayerProgress, 0, len(st.layerOrder))
	for _, id := range st.layerOrder {
		out.Layers = append(out.Layers, st.layersByID[id])
	}
	if st.op.Lines == nil {
		out.Lines = []string{}
	} else {
		out.Lines = append([]string(nil), st.op.Lines...)
	}
	return out
}

func (m *Manager) saveCMOpsToVault() {
	if m.systemClient == nil {
		return
	}
	ops := m.ListCMOperations()
	if len(ops) > 100 {
		ops = ops[:100]
	}
	if raw, err := json.MarshalIndent(ops, "", "  "); err == nil {
		_ = m.systemClient.WriteVaultFile(cmOperationsVaultFile, append(raw, '\n'))
	}
}

func lockKeysOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(a))
	for _, k := range a {
		if k != "" {
			set[k] = struct{}{}
		}
	}
	for _, k := range b {
		if _, ok := set[k]; ok {
			return true
		}
	}
	return false
}

func (m *Manager) ensureCMSlotCondLocked() *sync.Cond {
	if m.cmSlotCond == nil {
		m.cmSlotCond = sync.NewCond(&m.cmOpsMu)
	}
	return m.cmSlotCond
}

func (m *Manager) notifyCMSlotCond() {
	m.cmOpsMu.Lock()
	m.ensureCMSlotCondLocked().Broadcast()
	m.cmOpsMu.Unlock()
}

func cmOperationSlotKind(kind string) string {
	switch kind {
	case "project_relocate", "vdisk_move", "backup_move":
		return "migration"
	case "project_backup", "project_restore", "backup_job":
		return "backup"
	default:
		return ""
	}
}

func (m *Manager) maxConcurrentForCMSlot(slotKind string) int {
	m.cmMu.RLock()
	st := m.cmSettings
	m.cmMu.RUnlock()
	switch slotKind {
	case "migration":
		return normalizeCMConcurrency(st.MaxConcurrentMigrations)
	case "backup":
		return normalizeCMConcurrency(st.MaxConcurrentBackups)
	default:
		return 16
	}
}

func (m *Manager) activeRunningForCMSlotLocked(slotKind, excludeOpID string) int {
	if slotKind == "" {
		return 0
	}
	count := 0
	for _, st := range m.cmOps {
		if st == nil {
			continue
		}
		st.mu.Lock()
		id := st.op.ID
		status := st.op.Status
		kind := st.op.Kind
		st.mu.Unlock()
		if id == excludeOpID || status != "running" {
			continue
		}
		if cmOperationSlotKind(kind) == slotKind {
			count++
		}
	}
	return count
}

func (m *Manager) canStartCMSlotLocked(slotKind, opID string, mySeq uint64, limit int) bool {
	running := m.activeRunningForCMSlotLocked(slotKind, opID)
	if running >= limit {
		return false
	}
	ahead := 0
	for _, st := range m.cmOps {
		if st == nil {
			continue
		}
		st.mu.Lock()
		id := st.op.ID
		status := st.op.Status
		kind := st.op.Kind
		seq := st.op.QueueSeq
		st.mu.Unlock()
		if id == opID || status != "queued" || cmOperationSlotKind(kind) != slotKind {
			continue
		}
		if seq < mySeq {
			ahead++
		}
	}
	return running+ahead < limit
}

func (m *Manager) recomputeCMQueuePositionsLocked() {
	type qItem struct {
		st  *cmOperationState
		seq uint64
		ts  string
		id  string
	}
	var queued []qItem
	for _, st := range m.cmOps {
		if st == nil {
			continue
		}
		st.mu.Lock()
		if st.op.Status == "queued" {
			queued = append(queued, qItem{st: st, seq: st.op.QueueSeq, ts: st.op.StartedAt, id: st.op.ID})
		} else {
			st.op.QueuePosition = 0
		}
		st.mu.Unlock()
	}
	sort.Slice(queued, func(i, j int) bool {
		if queued[i].seq != queued[j].seq {
			return queued[i].seq < queued[j].seq
		}
		if queued[i].ts != queued[j].ts {
			return queued[i].ts < queued[j].ts
		}
		return queued[i].id < queued[j].id
	})
	for idx, item := range queued {
		item.st.mu.Lock()
		item.st.op.QueuePosition = idx + 1
		item.st.mu.Unlock()
	}
}

func (m *Manager) ensureCMSems() {
	m.cmMu.Lock()
	if m.cmDiskSem == nil {
		m.cmDiskSem = make(chan struct{}, 2)
	}
	if m.cmCtlSem == nil {
		m.cmCtlSem = make(chan struct{}, 4)
	}
	m.cmMu.Unlock()
}

func (m *Manager) reserveOrEnqueueCMOperation(op CMOperation, cancel context.CancelFunc, dedupExact bool) (*cmOperationState, bool, error) {
	m.ensureCMSems()
	if op.ID == "" {
		op.ID = randomCMID("op")
	}
	if op.Status == "" {
		op.Status = "queued"
	}
	if op.Phase == "" && op.Status == "queued" {
		op.Phase = "Queued — waiting for worker slot..."
	}
	if op.StartedAt == "" {
		op.StartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if op.Layers == nil {
		op.Layers = []CMLayerProgress{}
	}
	if op.Lines == nil {
		op.Lines = []string{}
	}

	m.cmOpsMu.Lock()
	if m.cmOps == nil {
		m.cmOps = make(map[string]*cmOperationState)
	}
	for _, existing := range m.cmOps {
		snap := existing.snapshot()
		if snap.Status != "running" && snap.Status != "queued" {
			continue
		}
		if dedupExact && snap.Kind == op.Kind && snap.Action == op.Action && snap.Target == op.Target {
			m.cmOpsMu.Unlock()
			if cancel != nil {
				cancel()
			}
			return existing, true, nil
		}
		if lockKeysOverlap(snap.LockKeys, op.LockKeys) {
			m.cmOpsMu.Unlock()
			if cancel != nil {
				cancel()
			}
			return nil, false, fmt.Errorf("%w: %s is already %s on this resource", ErrCMConflict, snap.Title, snap.Status)
		}
	}
	m.pruneFinishedCMOpsLocked()
	op.QueueSeq = m.cmQueueSeq.Add(1)
	if cmOperationSlotKind(op.Kind) != "" && op.Status != "queued" {
		op.Status = "queued"
	}
	st := &cmOperationState{
		op:         op,
		layersByID: make(map[string]CMLayerProgress),
		cancel:     cancel,
		onChange: func(snap CMOperation, terminal bool) {
			m.PublishEvent("docker.tasks", map[string]string{"op_id": snap.ID, "status": snap.Status})
			m.mirrorCMOpToJobs(snap)
			if terminal {
				go m.saveCMOpsToVault()
			}
		},
	}
	m.cmOps[op.ID] = st
	m.recomputeCMQueuePositionsLocked()
	m.cmOpsMu.Unlock()

	snap := st.snapshot()
	m.PublishEvent("docker.tasks", map[string]string{"op_id": op.ID, "status": op.Status})
	m.mirrorCMOpToJobs(snap)
	go m.saveCMOpsToVault()
	return st, false, nil
}

func (m *Manager) runWithCMWorker(ctx context.Context, st *cmOperationState, heavyDisk bool, runningPhase string, fn func() (string, error)) {
	m.ensureCMSems()
	initSnap := st.snapshot()
	slotKind := cmOperationSlotKind(initSnap.Kind)
	if slotKind != "" {
		doneCh := make(chan struct{})
		defer close(doneCh)
		go func() {
			select {
			case <-ctx.Done():
				m.notifyCMSlotCond()
			case <-doneCh:
			}
		}()

		m.cmOpsMu.Lock()
		cond := m.ensureCMSlotCondLocked()
		for ctx.Err() == nil && !m.canStartCMSlotLocked(slotKind, initSnap.ID, initSnap.QueueSeq, m.maxConcurrentForCMSlot(slotKind)) {
			cond.Wait()
		}
		if ctx.Err() != nil {
			m.cmOpsMu.Unlock()
			st.finish("cancelled", "operation cancelled while queued", "")
			m.cmOpsMu.Lock()
			m.recomputeCMQueuePositionsLocked()
			cond.Broadcast()
			m.cmOpsMu.Unlock()
			fin := st.snapshot()
			m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
			m.mirrorCMOpToJobs(fin)
			go m.saveCMOpsToVault()
			return
		}
		st.mu.Lock()
		st.op.Status = "running"
		st.op.QueuePosition = 0
		if runningPhase != "" {
			st.op.Phase = runningPhase
		}
		st.mu.Unlock()
		m.recomputeCMQueuePositionsLocked()
		m.cmOpsMu.Unlock()
		m.PublishEvent("docker.tasks", map[string]string{"op_id": initSnap.ID, "status": "running"})
		m.mirrorCMOpToJobs(st.snapshot())
		defer func() {
			m.cmOpsMu.Lock()
			m.recomputeCMQueuePositionsLocked()
			m.ensureCMSlotCondLocked().Broadcast()
			m.cmOpsMu.Unlock()
		}()
	} else {
		sem := m.cmCtlSem
		if heavyDisk {
			sem = m.cmDiskSem
		}

		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			st.finish("cancelled", "operation cancelled while queued", "")
			fin := st.snapshot()
			m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
			m.mirrorCMOpToJobs(fin)
			go m.saveCMOpsToVault()
			return
		}

		if ctx.Err() != nil {
			st.finish("cancelled", "operation cancelled by user", "")
			fin := st.snapshot()
			m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
			m.mirrorCMOpToJobs(fin)
			go m.saveCMOpsToVault()
			return
		}

		st.markRunning(runningPhase)
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "running"})
		m.mirrorCMOpToJobs(st.snapshot())
	}

	summary, err := fn()
	if errors.Is(ctx.Err(), context.Canceled) {
		st.finish("cancelled", "operation cancelled by user", summary)
	} else if err != nil {
		st.finish("failed", sanitizeCMErrorSummary(err), summary)
	} else {
		st.finish("completed", "", summary)
	}
	fin := st.snapshot()
	m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
	m.mirrorCMOpToJobs(fin)
	go m.saveCMOpsToVault()
}

func (m *Manager) registerCMOperation(op CMOperation, cancel context.CancelFunc) *cmOperationState {
	if op.ID == "" {
		op.ID = randomCMID("op")
	}
	if op.Status == "" {
		op.Status = "running"
	}
	if op.StartedAt == "" {
		op.StartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	st := &cmOperationState{
		op:         op,
		layersByID: make(map[string]CMLayerProgress),
		cancel:     cancel,
		onChange: func(snap CMOperation, terminal bool) {
			m.PublishEvent("docker.tasks", map[string]string{"op_id": snap.ID, "status": snap.Status})
			m.mirrorCMOpToJobs(snap)
			if terminal {
				go m.saveCMOpsToVault()
			}
		},
	}

	m.cmOpsMu.Lock()
	if m.cmOps == nil {
		m.cmOps = make(map[string]*cmOperationState)
	}
	m.pruneFinishedCMOpsLocked()
	m.cmOps[op.ID] = st
	m.cmOpsMu.Unlock()

	m.PublishEvent("docker.tasks", map[string]string{"op_id": op.ID, "status": op.Status})
	m.mirrorCMOpToJobs(st.snapshot())
	go m.saveCMOpsToVault()
	return st
}

func (m *Manager) mirrorCMOpToJobs(op CMOperation) {
	zone := jobs.ZoneContainers
	if op.Kind == "project_backup" || op.Kind == "project_restore" {
		zone = jobs.ZoneBackup
	}
	jobs.MirrorJob(jobs.Job{
		ID:          op.ID,
		Zone:        zone,
		Title:       op.Title,
		Phase:       op.Phase,
		Owner:       op.Actor,
		Type:        op.Kind,
		Service:     "apps",
		Target:      op.Target,
		Status:      op.Status,
		Progress:    int(op.Percent),
		SpeedBps:    op.SpeedBytesSec,
		EtaSec:      op.ETASeconds,
		Cancellable: op.CanCancel,
		Logs:        op.Lines,
		Error:       op.Error,
		CreatedAt:   op.StartedAt,
		StartedAt:   op.StartedAt,
		FinishedAt:  op.FinishedAt,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	})
}

// StartDeleteProjectOperation deletes a Compose project asynchronously in the Container Manager task queue.
func (m *Manager) StartDeleteProjectOperation(id string, deleteFiles bool, deleteVDiskIDs []string, removeImages bool, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	lockKeys := []string{"project:" + proj.ID}
	for _, vid := range deleteVDiskIDs {
		if v := strings.TrimSpace(vid); v != "" {
			lockKeys = append(lockKeys, "vdisk:"+v)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "project_delete",
		Title:       fmt.Sprintf("Delete Project: %s", proj.Name),
		Status:      "queued",
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		Action:      "delete",
		Target:      proj.Name,
		SourcePath:  proj.StorageID,
		Phase:       "Queued — waiting to delete project...",
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    lockKeys,
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()

	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, false, "Stopping containers and removing project...", func() (string, error) {
			return m.DeleteUserProjectWithProgress(ctx, id, deleteFiles, deleteVDiskIDs, removeImages, actor, func(phase string, pct float64) {
				st.setProgress(phase, pct, -1, -1, -1, -1)
			})
		})
	}()
	return snap, nil
}

// StartCreateProjectOperation creates a Compose project asynchronously in the Container Manager task queue.
func (m *Manager) StartCreateProjectOperation(req CreateUserProjectRequest, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	name := sanitizeCMName(req.Name)
	if name == "" {
		return CMOperation{}, errors.New("valid project name is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "project_create",
		Title:       fmt.Sprintf("Create Project: %s", name),
		Status:      "queued",
		ProjectName: name,
		Action:      "create",
		Target:      name,
		DestPath:    strings.TrimSpace(req.StorageID),
		Phase:       "Queued — preparing project...",
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    []string{"project-name:" + strings.ToLower(name)},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, false, "Creating Compose project "+name+"...", func() (string, error) {
			detail, cerr := m.CreateUserProject(ctx, req, actor)
			if cerr != nil {
				return "", cerr
			}
			return fmt.Sprintf("Created project %s at %s", detail.Project.Name, detail.Project.Path), nil
		})
	}()
	return snap, nil
}

// StartImportProjectOperation imports a Compose project asynchronously in the Container Manager task queue.
func (m *Manager) StartImportProjectOperation(req CMImportRequest, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	name := sanitizeCMName(req.Name)
	if name == "" {
		name = "imported-project"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "project_import",
		Title:       fmt.Sprintf("Import Project: %s", name),
		Status:      "queued",
		ProjectName: name,
		Action:      "import",
		Target:      name,
		DestPath:    strings.TrimSpace(req.CustomPath),
		Phase:       "Queued — preparing import...",
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    []string{"project-name:" + strings.ToLower(name)},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, false, "Importing Compose project "+name+"...", func() (string, error) {
			detail, ierr := m.ImportUserProject(ctx, req, actor)
			if ierr != nil {
				return "", ierr
			}
			return fmt.Sprintf("Imported project %s", detail.Project.Name), nil
		})
	}()
	return snap, nil
}

// StartRelocateProjectOperation relocates a project and optionally its quota volumes to targetStorageID.
func (m *Manager) StartRelocateProjectOperation(id, targetStorageID string, includeVolumes bool, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	proj := *p
	lockKeys := []string{"project:" + proj.ID}
	if includeVolumes {
		for vid, v := range m.cmVDisks {
			if v.ProjectID == proj.ID || strings.EqualFold(v.ProjectName, proj.Name) {
				lockKeys = append(lockKeys, "vdisk:"+vid)
			}
		}
	}
	m.cmMu.RUnlock()

	action := "relocate_project"
	if includeVolumes {
		action = "relocate_all"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "project_relocate",
		Title:       fmt.Sprintf("Relocate Project: %s", proj.Name),
		Status:      "queued",
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		Action:      action,
		Target:      proj.Name,
		SourcePath:  proj.StorageID,
		DestPath:    targetStorageID,
		Phase:       "Queued — waiting for storage slot...",
		CanCancel:   true,
		Actor:       actor,
		LockKeys:    lockKeys,
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Relocating project "+proj.Name+"...", func() (string, error) {
			moved, rerr := m.RelocateUserProjectWithProgress(ctx, id, targetStorageID, includeVolumes, actor, func(phase string, pct float64) {
				st.setProgress(phase, pct, -1, -1, -1, -1)
			})
			if rerr != nil {
				return "", rerr
			}
			return fmt.Sprintf("Relocated %s to %s", moved.Name, moved.StorageName), nil
		})
	}()
	return snap, nil
}

// StartDeleteQuotaVolumeOperation deletes a quota volume asynchronously.
func (m *Manager) StartDeleteQuotaVolumeOperation(id string, keepFile bool, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	v, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	vd := *v
	m.cmMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "vdisk_delete",
		Title:       fmt.Sprintf("Delete Quota Volume: %s", vd.Name),
		Status:      "queued",
		ProjectName: vd.ProjectName,
		Action:      "delete",
		Target:      vd.ID,
		SourcePath:  vd.StorageID,
		Phase:       "Queued — waiting to delete quota volume...",
		CanCancel:   false,
		Actor:       actor,
		LockKeys:    []string{"vdisk:" + vd.ID},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Deleting quota volume "+vd.Name+"...", func() (string, error) {
			if derr := m.DeleteQuotaVolumeWithOpts(ctx, id, keepFile, actor); derr != nil {
				return "", derr
			}
			return fmt.Sprintf("Deleted quota volume %s", vd.Name), nil
		})
	}()
	return snap, nil
}

// StartMountQuotaVolumeOperation mounts a quota volume asynchronously.
func (m *Manager) StartMountQuotaVolumeOperation(id, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	v, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	vd := *v
	m.cmMu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "vdisk_mount",
		Title:       fmt.Sprintf("Mount Quota Volume: %s", vd.Name),
		Status:      "queued",
		ProjectName: vd.ProjectName,
		Action:      "mount",
		Target:      vd.ID,
		SourcePath:  vd.StorageID,
		Phase:       "Queued — mounting quota volume...",
		CanCancel:   false,
		Actor:       actor,
		LockKeys:    []string{"vdisk:" + vd.ID},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Mounting quota volume "+vd.Name+"...", func() (string, error) {
			rec, merr := m.MountQuotaVolume(ctx, id, actor)
			if merr != nil {
				return "", merr
			}
			return fmt.Sprintf("Mounted %s at %s", rec.Name, rec.MountPoint), nil
		})
	}()
	return snap, nil
}

// StartUnmountQuotaVolumeOperation unmounts a quota volume asynchronously.
func (m *Manager) StartUnmountQuotaVolumeOperation(id, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	v, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	vd := *v
	m.cmMu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "vdisk_unmount",
		Title:       fmt.Sprintf("Unmount Quota Volume: %s", vd.Name),
		Status:      "queued",
		ProjectName: vd.ProjectName,
		Action:      "unmount",
		Target:      vd.ID,
		SourcePath:  vd.StorageID,
		Phase:       "Queued — unmounting quota volume...",
		CanCancel:   false,
		Actor:       actor,
		LockKeys:    []string{"vdisk:" + vd.ID},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Unmounting quota volume "+vd.Name+"...", func() (string, error) {
			rec, uerr := m.UnmountQuotaVolume(ctx, id, actor)
			if uerr != nil {
				return "", uerr
			}
			return fmt.Sprintf("Unmounted %s", rec.Name), nil
		})
	}()
	return snap, nil
}

// StartRelinkQuotaVolumeOperation relinks a quota volume's backing image asynchronously.
func (m *Manager) StartRelinkQuotaVolumeOperation(id, imagePath, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	m.cmMu.RLock()
	v, ok := m.cmVDisks[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	vd := *v
	m.cmMu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "vdisk_relink",
		Title:       fmt.Sprintf("Relink Quota Volume: %s", vd.Name),
		Status:      "queued",
		ProjectName: vd.ProjectName,
		Action:      "relink",
		Target:      vd.ID,
		SourcePath:  vd.StorageID,
		DestPath:    imagePath,
		Phase:       "Queued — relinking quota volume...",
		CanCancel:   false,
		Actor:       actor,
		LockKeys:    []string{"vdisk:" + vd.ID},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Relinking quota volume "+vd.Name+"...", func() (string, error) {
			rec, rerr := m.RelinkQuotaVolume(ctx, id, imagePath, actor)
			if rerr != nil {
				return "", rerr
			}
			return fmt.Sprintf("Relinked %s to %s", rec.Name, rec.ImagePath), nil
		})
	}()
	return snap, nil
}

// StartDeleteImageOperation removes a Docker image asynchronously.
func (m *Manager) StartDeleteImageOperation(id string, force bool, actor string) (CMOperation, error) {
	if m.engine == nil {
		return CMOperation{}, errors.New("Docker Engine is not available")
	}
	label := id[:min(16, len(id))]
	for _, im := range m.ListUserImages(context.Background()) {
		if im.ID == id {
			if im.Repository != "" && im.Tag != "" {
				label = im.Repository + ":" + im.Tag
			}
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:        "image_delete",
		Title:       "Delete Image: " + label,
		Status:      "queued",
		ProjectName: label,
		Action:      "delete",
		Target:      id,
		Phase:       "Queued — removing Docker image...",
		CanCancel:   false,
		Actor:       actor,
		LockKeys:    []string{"image:" + id},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, false, "Removing Docker image "+label+"...", func() (string, error) {
			st.setProgress("Removing Docker image...", 35, -1, -1, -1, -1)
			if rerr := m.RemoveUserImage(ctx, id, force, actor); rerr != nil {
				return "", rerr
			}
			return "Docker image deleted.", nil
		})
	}()
	return snap, nil
}

// StartImportImageTarOperation loads an uploaded Docker image tar archive asynchronously.
func (m *Manager) StartImportImageTarOperation(fileName string, data []byte, actor string) (CMOperation, error) {
	if m.engine == nil {
		return CMOperation{}, errors.New("Docker Engine is not available")
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		name = "image.tar"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:       "image_import",
		Title:      "Import Image: " + name,
		Action:     "import",
		Target:     name,
		Phase:      "Loading image archive into Docker Engine...",
		Percent:    60,
		BytesTotal: int64(len(data)),
		BytesDone:  int64(len(data)),
		CanCancel:  false,
		Actor:      actor,
	}, cancel)
	go func() {
		defer cancel()
		if err := m.ImportUserImageTar(ctx, data, actor); err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", "Imported Docker image from "+name)
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()
	return st.snapshot(), nil
}

// StartCreateNetworkOperation creates a Docker network asynchronously.
func (m *Manager) StartCreateNetworkOperation(req CreateUserNetworkRequest, actor string) (CMOperation, error) {
	name := strings.TrimSpace(req.Name)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:      "network_create",
		Title:     "Create Network: " + name,
		Status:    "queued",
		Action:    "create",
		Target:    name,
		Phase:     "Queued — creating Docker network...",
		CanCancel: false,
		Actor:     actor,
		LockKeys:  []string{"network:" + strings.ToLower(name)},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, false, "Creating Docker network "+name+"...", func() (string, error) {
			id, cerr := m.CreateUserNetwork(ctx, req, actor)
			if cerr != nil {
				return "", cerr
			}
			return fmt.Sprintf("Created network %s (%s)", name, id[:min(12, len(id))]), nil
		})
	}()
	return snap, nil
}

// StartDeleteNetworkOperation deletes a Docker network asynchronously.
func (m *Manager) StartDeleteNetworkOperation(idOrName, actor string) (CMOperation, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:      "network_delete",
		Title:     "Delete Network: " + idOrName,
		Status:    "queued",
		Action:    "delete",
		Target:    idOrName,
		Phase:     "Queued — removing Docker network...",
		CanCancel: false,
		Actor:     actor,
		LockKeys:  []string{"network:" + strings.ToLower(idOrName)},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, false, "Removing Docker network...", func() (string, error) {
			if derr := m.DeleteUserNetwork(ctx, idOrName, actor); derr != nil {
				return "", derr
			}
			return "Docker network deleted.", nil
		})
	}()
	return snap, nil
}

// StartStorageCleanupOperation cleans orphaned directories and temporary files on a CM pool asynchronously.
func (m *Manager) StartStorageCleanupOperation(id string, paths []string, actor string) (CMOperation, error) {
	destMarker := "*"
	if len(paths) > 0 {
		destMarker = strings.Join(paths, "\n")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:       "storage_cleanup",
		Title:      "Cleanup Storage Orphans",
		Status:     "queued",
		Action:     "cleanup",
		Target:     id,
		SourcePath: id,
		DestPath:   destMarker,
		Phase:      "Queued — scanning orphaned files...",
		CanCancel:  false,
		Actor:      actor,
		LockKeys:   []string{"storage:" + id},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}
	snap := st.snapshot()
	go func() {
		defer cancel()
		m.runWithCMWorker(ctx, st, true, "Cleaning orphaned files...", func() (string, error) {
			cnt, freed, cerr := m.CleanupCMStorageOrphansWithProgress(ctx, id, paths, actor, func(phase string, pct float64) {
				st.setProgress(phase, pct, -1, -1, -1, -1)
			})
			if cerr != nil {
				return "", cerr
			}
			return fmt.Sprintf("Removed %d orphan(s), reclaimed %d MiB.", cnt, freed/(1024*1024)), nil
		})
	}()
	return snap, nil
}

func (m *Manager) pruneFinishedCMOpsLocked() {
	cutoff := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	type finItem struct {
		id         string
		finishedAt string
	}
	var finished []finItem
	for id, st := range m.cmOps {
		snap := st.snapshot()
		if snap.Status != "running" && snap.Status != "queued" {
			if snap.FinishedAt != "" && snap.FinishedAt < cutoff {
				delete(m.cmOps, id)
				continue
			}
			finished = append(finished, finItem{id: id, finishedAt: snap.FinishedAt})
		}
	}
	if len(finished) > 100 {
		sort.Slice(finished, func(i, j int) bool {
			return finished[i].finishedAt < finished[j].finishedAt
		})
		for i := 0; i < len(finished)-100; i++ {
			delete(m.cmOps, finished[i].id)
		}
	}
}

func (m *Manager) isVDiskBusy(vdiskID string) bool {
	m.cmOpsMu.RLock()
	defer m.cmOpsMu.RUnlock()
	for _, st := range m.cmOps {
		snap := st.snapshot()
		if snap.Status == "running" && strings.HasPrefix(snap.Kind, "vdisk_") && snap.Target == vdiskID {
			return true
		}
	}
	return false
}

// StartProjectComposeOperation launches a Compose lifecycle action in a detached background goroutine.
func (m *Manager) StartProjectComposeOperation(id, action, actor string) (CMOperation, error) {
	m.ensureCMLoaded()
	if m.engine == nil {
		return CMOperation{}, errors.New("Docker Engine is not available")
	}
	switch action {
	case "up", "start", "stop", "restart", "down", "pull":
	default:
		return CMOperation{}, fmt.Errorf("unsupported compose action %q", action)
	}

	m.cmMu.RLock()
	p, ok := m.cmProjects[id]
	if !ok {
		m.cmMu.RUnlock()
		return CMOperation{}, os.ErrNotExist
	}
	proj := *p
	m.cmMu.RUnlock()

	if action == "up" || action == "start" || action == "restart" || action == "pull" {
		if broken, _, reason := m.checkCMProjectStorageOperational(context.Background(), proj); broken {
			return CMOperation{}, errors.New(reason)
		}
	}

	engState := "running"
	if m.daemon != nil {
		engState = m.daemon.Status(context.Background()).State
	}
	if engState == "stopped" || engState == "error" {
		return CMOperation{}, errors.New("Docker Engine is not running")
	}
	initStatus := "running"
	initPhase := fmt.Sprintf("Running docker compose %s...", action)
	if engState != "running" {
		initStatus = "queued"
		initPhase = "Queued — waiting for Docker Engine to finish starting..."
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	op := CMOperation{
		ID:          randomCMID("op"),
		Kind:        "compose",
		Title:       fmt.Sprintf("Compose %s: %s", strings.ToUpper(action), proj.Name),
		Status:      initStatus,
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		Action:      action,
		Target:      proj.Name,
		Phase:       initPhase,
		CanCancel:   true,
		Actor:       actor,
		StartedAt:   time.Now().UTC().Format(time.RFC3339),
		Layers:      []CMLayerProgress{},
		Lines:       []string{},
	}

	m.cmOpsMu.Lock()
	for _, existing := range m.cmOps {
		snap := existing.snapshot()
		if snap.ProjectID == proj.ID && (snap.Status == "running" || snap.Status == "queued") {
			if snap.Action == action {
				m.cmOpsMu.Unlock()
				cancel()
				return snap, nil
			}
			m.cmOpsMu.Unlock()
			cancel()
			return CMOperation{}, fmt.Errorf("compose %s is already active for project %s", snap.Action, proj.Name)
		}
	}
	if m.cmOps == nil {
		m.cmOps = make(map[string]*cmOperationState)
	}
	m.pruneFinishedCMOpsLocked()
	op.QueueSeq = m.cmQueueSeq.Add(1)
	if cmOperationSlotKind(op.Kind) != "" && op.Status != "queued" {
		op.Status = "queued"
	}
	st := &cmOperationState{
		op:         op,
		layersByID: make(map[string]CMLayerProgress),
		cancel:     cancel,
		onChange: func(snap CMOperation, terminal bool) {
			m.PublishEvent("docker.tasks", map[string]string{"op_id": snap.ID, "status": snap.Status})
			m.mirrorCMOpToJobs(snap)
			if terminal {
				go m.saveCMOpsToVault()
			}
		},
	}
	m.cmOps[op.ID] = st
	m.recomputeCMQueuePositionsLocked()
	m.cmOpsMu.Unlock()
	m.PublishEvent("docker.tasks", map[string]string{"op_id": op.ID, "status": op.Status})

	go func() {
		defer cancel()
		if m.daemon != nil && m.daemon.Status(ctx).State != "running" {
			waitDeadline := time.Now().Add(6 * time.Minute)
			for time.Now().Before(waitDeadline) {
				if ctx.Err() != nil {
					st.finish("cancelled", "operation cancelled by user", "")
					m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
					return
				}
				es := m.daemon.Status(ctx)
				if es.State == "running" {
					st.markRunning(fmt.Sprintf("Running docker compose %s...", action))
					m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "running"})
					break
				}
				if es.State == "error" || es.State == "stopped" {
					msg := "Docker Engine is not running"
					if es.LastError != "" {
						msg += ": " + es.LastError
					}
					st.finish("failed", msg, "")
					m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
					return
				}
				phaseDetail := es.Phase
				if phaseDetail == "" {
					phaseDetail = es.State
				}
				st.setProgress(fmt.Sprintf("Queued — Docker Engine %s (%ds)...", phaseDetail, es.StartingSeconds), -1, -1, -1, -1, -1)
				select {
				case <-ctx.Done():
					st.finish("cancelled", "operation cancelled by user", "")
					m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
					return
				case <-time.After(1 * time.Second):
				}
			}
			if m.daemon.Status(ctx).State != "running" {
				st.finish("failed", "timed out waiting for Docker Engine to start", "")
				m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
				return
			}
		}

		err := m.RunProjectComposeAction(ctx, proj.ID, action, actor, func(line string) {
			st.recordLine(line)
		})
		m.InvalidateCMCaches()
		if errors.Is(ctx.Err(), context.Canceled) {
			st.finish("cancelled", "operation cancelled by user", "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
			return
		}
		if err != nil {
			summary := sanitizeCMErrorSummary(err)
			snap := st.snapshot()
			if len(snap.Lines) > 0 {
				start := max(0, len(snap.Lines)-3)
				tailMsg := strings.Join(snap.Lines[start:], " | ")
				if tailMsg != "" && !strings.Contains(summary, tailMsg) {
					summary = sanitizeCMErrorSummary(errors.New(tailMsg))
				}
			}
			st.finish("failed", summary, "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", fmt.Sprintf("Project %s compose %s finished.", proj.Name, action))
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartCreateQuotaVolumeOperation creates a quota volume in the background.
func (m *Manager) StartCreateQuotaVolumeOperation(req CreateQuotaVolumeRequest, actor string) (CMOperation, error) {
	name := sanitizeCMName(req.Name)
	if name == "" {
		return CMOperation{}, errors.New("quota volume name is required")
	}
	if req.SizeBytes < 256*1024*1024 {
		return CMOperation{}, errors.New("minimum quota volume size is 256 MiB")
	}
	proj := sanitizeCMName(req.ProjectName)
	if proj == "" {
		proj = "shared"
	}
	_ = os.MkdirAll(filepath.Join(defaultVDiskMountDir, proj, name), 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:        "vdisk_create",
		Title:       fmt.Sprintf("Create Quota Volume: %s", name),
		ProjectName: sanitizeCMName(req.ProjectName),
		Action:      "create",
		Target:      name,
		DestPath:    strings.TrimSpace(req.CustomDir),
		Phase:       "Preparing virtual disk...",
		BytesTotal:  int64(req.SizeBytes),
		CanCancel:   false,
		Actor:       actor,
	}, cancel)

	go func() {
		defer cancel()
		rec, err := m.CreateQuotaVolumeWithProgress(ctx, req, func(phase string, pct float64) {
			st.setProgress(phase, pct, -1, -1, -1, -1)
		})
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.setProgress("Mounted at "+rec.MountPoint, 100, int64(rec.QuotaBytes), int64(rec.QuotaBytes), 0, 0)
		st.finish("completed", "", fmt.Sprintf("Created %s (%s) at %s", rec.Name, strings.ToUpper(rec.FSType), rec.ImagePath))
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartMoveQuotaVolumeOperation validates and moves a quota volume in the background with live byte progress.
func (m *Manager) StartMoveQuotaVolumeOperation(ctx context.Context, id string, req MoveQuotaVolumeRequest, actor string) (CMOperation, error) {
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:      "vdisk_move",
		Title:     "Move Quota Volume: " + id,
		Status:    "queued",
		Action:    "move",
		Target:    id,
		Phase:     "Queued — waiting for worker slot...",
		CanCancel: true,
		Actor:     actor,
		LockKeys:  []string{"vdisk:" + id},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}

	rec, newProj, _, _, newImgPath, _, err := m.ValidateMoveQuotaVolume(ctx, id, req)
	if err != nil {
		cancel()
		st.finish("failed", err.Error(), "")
		m.cmOpsMu.Lock()
		delete(m.cmOps, st.op.ID)
		m.cmOpsMu.Unlock()
		return CMOperation{}, err
	}
	st.mu.Lock()
	st.op.Title = fmt.Sprintf("Move Quota Volume: %s", rec.Name)
	st.op.ProjectName = newProj
	st.op.SourcePath = rec.ImagePath
	st.op.DestPath = newImgPath
	st.op.BytesTotal = int64(rec.QuotaBytes)
	st.mu.Unlock()
	snap := st.snapshot()

	go func() {
		defer cancel()
		m.runWithCMWorker(bgCtx, st, true, "Preparing move...", func() (string, error) {
			moved, err := m.MoveQuotaVolumeWithProgress(bgCtx, id, req, actor, func(phase string, pct float64, done, total, speedBps, etaSec int64) {
				st.setProgress(phase, pct, done, total, speedBps, etaSec)
			})
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Moved %s to %s (%s)", moved.Name, moved.ProjectName, moved.ImagePath), nil
		})
	}()

	return snap, nil
}

// StartResizeQuotaVolumeOperation validates and resizes a quota volume in the background.
func (m *Manager) StartResizeQuotaVolumeOperation(id string, newSizeBytes uint64, actor string) (CMOperation, error) {
	bgCtx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	st, _, err := m.reserveOrEnqueueCMOperation(CMOperation{
		Kind:       "vdisk_resize",
		Title:      "Resize Quota Volume: " + id,
		Status:     "queued",
		Action:     "resize",
		Target:     id,
		Phase:      "Queued — waiting for worker slot...",
		BytesTotal: int64(newSizeBytes),
		CanCancel:  false,
		Actor:      actor,
		LockKeys:   []string{"vdisk:" + id},
	}, cancel, false)
	if err != nil {
		return CMOperation{}, err
	}

	rec, err := m.ValidateResizeQuotaVolume(id, newSizeBytes)
	if err != nil {
		cancel()
		m.cmOpsMu.Lock()
		delete(m.cmOps, st.op.ID)
		m.cmOpsMu.Unlock()
		return CMOperation{}, err
	}
	st.mu.Lock()
	st.op.Title = fmt.Sprintf("Resize Quota Volume: %s", rec.Name)
	st.op.ProjectName = rec.ProjectName
	st.op.SourcePath = rec.ImagePath
	st.mu.Unlock()
	snap := st.snapshot()

	go func() {
		defer cancel()
		m.runWithCMWorker(bgCtx, st, true, "Preparing resize...", func() (string, error) {
			updated, err := m.ResizeQuotaVolumeWithProgress(bgCtx, id, newSizeBytes, actor, func(phase string, pct float64) {
				st.setProgress(phase, pct, -1, -1, -1, -1)
			})
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Resized %s to %d MiB", updated.Name, updated.QuotaBytes/(1024*1024)), nil
		})
	}()

	return snap, nil
}

// StartImportQuotaVolumeOperation imports an existing .img file in the background.
func (m *Manager) StartImportQuotaVolumeOperation(req ImportQuotaVolumeRequest, actor string) (CMOperation, error) {
	cleanSrc, err := ValidateUserProjectPath(req.ImagePath)
	if err != nil {
		return CMOperation{}, err
	}
	if _, _, _, _, _, derr := detectDiskImageFS(cleanSrc); derr != nil {
		return CMOperation{}, derr
	}
	name := sanitizeCMName(req.Name)
	if name == "" {
		name = sanitizeCMName(strings.TrimSuffix(filepath.Base(cleanSrc), filepath.Ext(cleanSrc)))
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st := m.registerCMOperation(CMOperation{
		Kind:        "vdisk_import",
		Title:       fmt.Sprintf("Import Quota Volume: %s", name),
		ProjectName: sanitizeCMName(req.ProjectName),
		Action:      "import",
		Target:      name,
		SourcePath:  cleanSrc,
		DestPath:    strings.TrimSpace(req.TargetDir),
		Phase:       "Inspecting disk image...",
		CanCancel:   true,
		Actor:       actor,
	}, cancel)

	go func() {
		defer cancel()
		rec, err := m.ImportQuotaVolume(bgCtx, req, actor, func(phase string, pct float64, done, total, speedBps, etaSec int64) {
			st.setProgress(phase, pct, done, total, speedBps, etaSec)
		})
		if errors.Is(bgCtx.Err(), context.Canceled) {
			st.finish("cancelled", "import cancelled by user", "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
			return
		}
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", fmt.Sprintf("Imported %s (%s) at %s", rec.Name, strings.ToUpper(rec.FSType), rec.ImagePath))
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartTrimQuotaVolumeOperation runs fstrim on one or all quota volumes in the background.
func (m *Manager) StartTrimQuotaVolumeOperation(targetID, actor string) (CMOperation, error) {
	title := "TRIM All Quota Volumes"
	if targetID != "" && !strings.EqualFold(targetID, "all") {
		title = "TRIM Quota Volume"
		m.ensureCMLoaded()
		m.cmMu.RLock()
		if v, ok := m.cmVDisks[targetID]; ok {
			title = "TRIM Quota Volume: " + v.Name
		}
		m.cmMu.RUnlock()
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:      "vdisk_trim",
		Title:     title,
		Action:    "trim",
		Target:    targetID,
		Phase:     "Running fstrim...",
		CanCancel: true,
		Actor:     actor,
	}, cancel)

	go func() {
		defer cancel()
		res, err := m.TrimQuotaVolumesBatch(bgCtx, targetID, actor, func(done, total int, current string) {
			pct := 0.0
			if total > 0 {
				pct = (float64(done) * 100.0) / float64(total)
			}
			phase := "Running fstrim..."
			if current != "" {
				phase = fmt.Sprintf("Trimming %s (%d/%d)...", current, done+1, total)
			}
			st.setProgress(phase, pct, -1, -1, -1, -1)
		})
		if errors.Is(bgCtx.Err(), context.Canceled) {
			st.finish("cancelled", "TRIM cancelled by user", "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
			return
		}
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", res.Summary)
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartPullImageOperation pulls a Docker image in the background with byte progress.
func (m *Manager) StartPullImageOperation(imageRef, actor string) (CMOperation, error) {
	imageRef = strings.TrimSpace(imageRef)
	if imageRef == "" {
		return CMOperation{}, errors.New("image is required")
	}
	if m.engine == nil {
		return CMOperation{}, errors.New("Docker Engine is not available")
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:      "image_pull",
		Title:     "Pull Image: " + imageRef,
		Action:    "pull",
		Target:    imageRef,
		Phase:     "Starting pull...",
		CanCancel: true,
		Actor:     actor,
	}, cancel)

	go func() {
		defer cancel()
		err := m.PullUserImage(bgCtx, imageRef, actor, func(p docker.PullProgress) {
			phase := p.Status
			if p.LayersTotal > 0 {
				phase = fmt.Sprintf("%s (%d/%d layers)", p.Status, p.LayersDone, p.LayersTotal)
			}
			st.setProgress(phase, float64(p.Percent), p.DownloadedBytes, p.TotalBytes, -1, -1)
		})
		if errors.Is(bgCtx.Err(), context.Canceled) {
			st.finish("cancelled", "image pull cancelled by user", "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
			return
		}
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", "Pulled image "+imageRef)
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartPruneImagesOperation prunes unused user Docker images in the background.
func (m *Manager) StartPruneImagesOperation(actor string) (CMOperation, error) {
	if m.engine == nil {
		return CMOperation{}, errors.New("Docker Engine is not available")
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:      "image_prune",
		Title:     "Prune Unused Images",
		Action:    "prune",
		Phase:     "Removing unused images...",
		CanCancel: false,
		Actor:     actor,
	}, cancel)

	go func() {
		defer cancel()
		res, err := m.PruneUserImages(bgCtx, actor)
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		summary := fmt.Sprintf("Removed %d unused image(s), reclaimed %d MiB.", len(res.ImagesDeleted), res.SpaceReclaimed/(1024*1024))
		st.finish("completed", "", summary)
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartContainerActionOperation executes start/stop/restart/kill/delete on a container in the background.
func (m *Manager) StartContainerActionOperation(ctx context.Context, cid, action, actor string) (CMOperation, error) {
	if err := m.EnsureUserContainerAccess(ctx, cid); err != nil {
		return CMOperation{}, err
	}
	cname := cid[:min(12, len(cid))]
	projName := ""
	if ins, ierr := m.engine.InspectContainer(ctx, cid); ierr == nil {
		if n := strings.TrimPrefix(strings.TrimSpace(ins.Name), "/"); n != "" {
			cname = n
		}
		projName = strings.TrimSpace(ins.Config.Labels["puqnas.project"])
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:        "container",
		Title:       fmt.Sprintf("Container %s: %s", strings.ToUpper(action), cname),
		ProjectName: projName,
		Action:      action,
		Target:      cname,
		SourcePath:  cid,
		Phase:       fmt.Sprintf("Running %s on %s...", action, cname),
		CanCancel:   true,
		Actor:       actor,
	}, cancel)

	go func() {
		defer cancel()
		err := m.RunUserContainerAction(bgCtx, cid, action, actor)
		if errors.Is(bgCtx.Err(), context.Canceled) {
			st.finish("cancelled", "container action cancelled", "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
			return
		}
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", fmt.Sprintf("Container %s %s completed.", cname, action))
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// ListCMOperations returns recent and active Container Manager background tasks (newest first).
func (m *Manager) ListCMOperations() []CMOperation {
	m.cmOpsMu.RLock()
	states := make([]*cmOperationState, 0, len(m.cmOps))
	for _, st := range m.cmOps {
		states = append(states, st)
	}
	m.cmOpsMu.RUnlock()

	out := make([]CMOperation, 0, len(states))
	for _, st := range states {
		out = append(out, st.snapshot())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt > out[j].StartedAt
	})
	return out
}

// GetCMOperation returns the current state of a Container Manager background task.
func (m *Manager) GetCMOperation(opID string) (CMOperation, bool) {
	m.cmOpsMu.RLock()
	st, ok := m.cmOps[opID]
	m.cmOpsMu.RUnlock()
	if !ok {
		return CMOperation{}, false
	}
	return st.snapshot(), true
}

// CancelCMOperation cancels a running Container Manager background task.
func (m *Manager) CancelCMOperation(opID string) error {
	m.cmOpsMu.RLock()
	st, ok := m.cmOps[opID]
	m.cmOpsMu.RUnlock()
	if !ok {
		return os.ErrNotExist
	}
	st.mu.Lock()
	cancel := st.cancel
	active := st.op.Status == "running" || st.op.Status == "queued"
	canCancel := st.op.CanCancel || st.op.Status == "queued"
	st.mu.Unlock()
	if active && !canCancel {
		return errors.New("this operation cannot be cancelled safely while running")
	}
	if active && cancel != nil {
		cancel()
	}
	return nil
}

// RemoveCMOperation removes a finished/failed/cancelled task from the Task Monitor list.
func (m *Manager) RemoveCMOperation(opID string) error {
	m.cmOpsMu.Lock()
	defer m.cmOpsMu.Unlock()
	st, ok := m.cmOps[opID]
	if !ok {
		return os.ErrNotExist
	}
	snap := st.snapshot()
	if snap.Status == "running" || snap.Status == "queued" {
		return errors.New("cannot remove a running task; cancel it first")
	}
	delete(m.cmOps, opID)
	jobs.DeleteMirroredJob(opID)
	return nil
}

// ClearCompletedCMOperations removes all non-running tasks and returns the count cleared.
func (m *Manager) ClearCompletedCMOperations() int {
	m.cmOpsMu.Lock()
	defer m.cmOpsMu.Unlock()
	cleared := 0
	for id, st := range m.cmOps {
		snap := st.snapshot()
		if snap.Status != "running" && snap.Status != "queued" {
			delete(m.cmOps, id)
			jobs.DeleteMirroredJob(id)
			cleared++
		}
	}
	return cleared
}
