// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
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
)

type cmOperationState struct {
	mu         sync.Mutex
	op         CMOperation
	layerOrder []string
	layersByID map[string]CMLayerProgress
	cancel     context.CancelFunc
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
	defer st.mu.Unlock()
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
}

func (st *cmOperationState) setProgress(phase string, pct float64, done, total, speedBps, etaSec int64) {
	st.mu.Lock()
	defer st.mu.Unlock()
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
}

func (st *cmOperationState) markRunning(phase string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.op.Status = "running"
	if phase != "" {
		st.op.Phase = phase
	}
}

func (st *cmOperationState) finish(status, errMsg, summary string) {
	st.mu.Lock()
	defer st.mu.Unlock()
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
	}

	m.cmOpsMu.Lock()
	if m.cmOps == nil {
		m.cmOps = make(map[string]*cmOperationState)
	}
	m.pruneFinishedCMOpsLocked()
	m.cmOps[op.ID] = st
	m.cmOpsMu.Unlock()

	m.PublishEvent("docker.tasks", map[string]string{"op_id": op.ID, "status": op.Status})
	return st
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

	m.cmOpsMu.RLock()
	for _, existing := range m.cmOps {
		snap := existing.snapshot()
		if snap.ProjectID == proj.ID && (snap.Status == "running" || snap.Status == "queued") {
			if snap.Action == action {
				m.cmOpsMu.RUnlock()
				return snap, nil
			}
			m.cmOpsMu.RUnlock()
			return CMOperation{}, fmt.Errorf("compose %s is already active for project %s", snap.Action, proj.Name)
		}
	}
	m.cmOpsMu.RUnlock()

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
	st := m.registerCMOperation(CMOperation{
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
		Layers:      []CMLayerProgress{},
		Lines:       []string{},
	}, cancel)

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
	if m.isVDiskBusy(id) {
		return CMOperation{}, errors.New("another disk operation is already running on this quota volume")
	}
	rec, newProj, _, _, newImgPath, _, err := m.ValidateMoveQuotaVolume(ctx, id, req)
	if err != nil {
		return CMOperation{}, err
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	st := m.registerCMOperation(CMOperation{
		Kind:        "vdisk_move",
		Title:       fmt.Sprintf("Move Quota Volume: %s", rec.Name),
		ProjectName: newProj,
		Action:      "move",
		Target:      rec.ID,
		SourcePath:  rec.ImagePath,
		DestPath:    newImgPath,
		Phase:       "Preparing move...",
		BytesTotal:  int64(rec.QuotaBytes),
		CanCancel:   true,
		Actor:       actor,
	}, cancel)

	go func() {
		defer cancel()
		moved, err := m.MoveQuotaVolumeWithProgress(bgCtx, id, req, actor, func(phase string, pct float64, done, total, speedBps, etaSec int64) {
			st.setProgress(phase, pct, done, total, speedBps, etaSec)
		})
		if errors.Is(bgCtx.Err(), context.Canceled) {
			st.finish("cancelled", "move cancelled by user (original disk preserved)", "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "cancelled"})
			return
		}
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", fmt.Sprintf("Moved %s to %s (%s)", moved.Name, moved.ProjectName, moved.ImagePath))
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
}

// StartResizeQuotaVolumeOperation validates and resizes a quota volume in the background.
func (m *Manager) StartResizeQuotaVolumeOperation(id string, newSizeBytes uint64, actor string) (CMOperation, error) {
	if m.isVDiskBusy(id) {
		return CMOperation{}, errors.New("another disk operation is already running on this quota volume")
	}
	rec, err := m.ValidateResizeQuotaVolume(id, newSizeBytes)
	if err != nil {
		return CMOperation{}, err
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	st := m.registerCMOperation(CMOperation{
		Kind:        "vdisk_resize",
		Title:       fmt.Sprintf("Resize Quota Volume: %s", rec.Name),
		ProjectName: rec.ProjectName,
		Action:      "resize",
		Target:      rec.ID,
		SourcePath:  rec.ImagePath,
		Phase:       "Preparing resize...",
		BytesTotal:  int64(newSizeBytes),
		CanCancel:   false,
		Actor:       actor,
	}, cancel)

	go func() {
		defer cancel()
		updated, err := m.ResizeQuotaVolumeWithProgress(bgCtx, id, newSizeBytes, actor, func(phase string, pct float64) {
			st.setProgress(phase, pct, -1, -1, -1, -1)
		})
		if err != nil {
			st.finish("failed", err.Error(), "")
			m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "failed"})
			return
		}
		st.finish("completed", "", fmt.Sprintf("Resized %s to %d MiB", updated.Name, updated.QuotaBytes/(1024*1024)))
		m.PublishEvent("docker.tasks", map[string]string{"op_id": st.op.ID, "status": "completed"})
	}()

	return st.snapshot(), nil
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
	running := st.op.Status == "running"
	canCancel := st.op.CanCancel
	st.mu.Unlock()
	if running && !canCancel {
		return errors.New("this operation cannot be cancelled safely while running")
	}
	if running && cancel != nil {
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
			cleared++
		}
	}
	return cleared
}
