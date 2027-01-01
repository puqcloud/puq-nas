// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
)

const maxVMOperationsHistory = 200

// ErrOperationConflict is returned when an incompatible or duplicate task is already queued or running on the target.
var ErrOperationConflict = errors.New("another task is already queued or running on this target")

// ErrVMLocked is returned when a VM cannot be modified or controlled because backup, restore, or clone is active.
var ErrVMLocked = errors.New("virtual machine is locked by an active operation")

func lockLabel(lock string) string {
	switch lock {
	case "backup":
		return "backup"
	case "restore":
		return "restore"
	case "cloning", "cloning_source", "cloning_target":
		return "clone"
	case "snapshot":
		return "snapshot"
	case "rollback":
		return "rollback"
	case "migrating":
		return "storage migration"
	default:
		return lock
	}
}

func (m *Manager) effectiveVMLockAndStatus(cfg *VMConfig, powerStatus string) (lockKind, effectiveStatus string) {
	if cfg == nil {
		return "", powerStatus
	}
	lock := strings.TrimSpace(cfg.Lock)
	m.opMu.RLock()
	for _, op := range m.operations {
		if op == nil || (op.Status != "queued" && op.Status != "running") {
			continue
		}
		if op.VMUUID == cfg.UUID || (op.Kind == "vm_clone" && op.TargetID == cfg.UUID) {
			switch op.Kind {
			case "vm_delete":
				lock = "deleting"
			case "vm_restore":
				if lock == "" {
					lock = "restore"
				}
			case "vm_backup", "vm_backup_job":
				if lock == "" {
					lock = "backup"
				}
			case "vm_clone":
				if lock == "" {
					lock = "cloning"
				}
			case "vm_relocate", "vm_storage_move", "vm_move_storage":
				if lock == "" {
					lock = "migrating"
				}
			}
		}
	}
	m.opMu.RUnlock()

	switch lock {
	case "restore":
		return "restore", "restoring"
	case "backup":
		return "backup", "backing_up"
	case "cloning", "cloning_source", "cloning_target":
		return "cloning", "cloning"
	case "deleting":
		return "deleting", "deleting"
	case "migrating":
		return "migrating", "migrating"
	default:
		return lock, powerStatus
	}
}

func (m *Manager) checkVMEditAllowed(vmUUID string) error {
	m.mu.RLock()
	cfg := m.vms[vmUUID]
	err := m.checkVMEditAllowedLocked(cfg)
	m.mu.RUnlock()
	return err
}

func (m *Manager) checkVMEditAllowedLocked(cfg *VMConfig) error {
	return m.checkVMEditAllowedExceptOpLocked(cfg, "")
}

func (m *Manager) checkVMEditAllowedExceptOpLocked(cfg *VMConfig, skipOpID string) error {
	if cfg == nil {
		return nil
	}
	if cfg.Lock != "" {
		return fmt.Errorf("%w: cannot modify VM %q while %s is in progress", ErrVMLocked, cfg.Name, lockLabel(cfg.Lock))
	}
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	for _, op := range m.operations {
		if op == nil || (op.Status != "queued" && op.Status != "running") {
			continue
		}
		if skipOpID != "" && op.ID == skipOpID {
			continue
		}
		if op.VMUUID == cfg.UUID || (op.Kind == "vm_clone" && op.TargetID == cfg.UUID) {
			switch op.Kind {
			case "vm_backup", "vm_backup_job", "vm_restore", "vm_clone", "vm_rollback", "vm_delete", "vm_relocate", "vm_storage_move", "vm_move_storage":
				return fmt.Errorf("%w: cannot modify VM %q while %s is in progress", ErrVMLocked, cfg.Name, op.Title)
			}
		}
	}
	return nil
}

func (m *Manager) publishTaskEvent(eventType string, payload map[string]any) {
	if m.gatewayHTTP == nil {
		return
	}
	evt := map[string]any{
		"type":      eventType,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	if payload != nil {
		evt["payload"] = payload
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/events/publish", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.gatewayHTTP.Do(req)
	if err == nil && res != nil {
		_ = res.Body.Close()
	}
}

func cloneVMOperation(op *VMOperation) *VMOperation {
	if op == nil {
		return nil
	}
	cp := *op
	if len(op.Lines) > 0 {
		cp.Lines = append([]string(nil), op.Lines...)
	} else {
		cp.Lines = []string{}
	}
	return &cp
}

func initialPhaseForOperation(kind, action string, queued bool) string {
	if queued {
		return "Queued"
	}
	switch kind {
	case "vm_options":
		return "Saving VM options..."
	case "vm_permissions":
		return "Saving permissions..."
	case "vm_notes":
		return "Saving notes..."
	case "disk_add":
		return "Creating virtual disk..."
	case "disk_edit", "disk_resize":
		return "Updating virtual disk..."
	case "disk_detach":
		return "Detaching virtual disk..."
	case "disk_attach":
		return "Attaching virtual disk..."
	case "disk_delete":
		return "Deleting virtual disk..."
	case "disk_move", "storage_move":
		return "Transferring storage content..."
	case "disk_reassign":
		return "Reassigning virtual disk..."
	case "nic_update", "nic_remove":
		return "Configuring network adapter..."
	case "cdrom_update":
		return "Updating CD/DVD media..."
	case "cloudinit_regen":
		return "Regenerating Cloud-Init ISO..."
	case "vm_snapshot":
		return "Creating snapshot..."
	case "vm_rollback":
		return "Rolling back snapshot..."
	case "vm_snapshot_delete":
		return "Deleting snapshot..."
	case "vm_backup", "vm_backup_job":
		return "Preparing backup..."
	case "vm_restore", "vm_import":
		return "Restoring virtual machine..."
	case "vm_clone":
		return "Cloning virtual machine..."
	case "vm_delete":
		return "Deleting virtual machine..."
	case "vm_start":
		return "Starting virtual machine..."
	case "vm_shutdown", "vm_stop":
		return "Stopping virtual machine..."
	case "vm_reboot":
		return "Rebooting virtual machine..."
	case "vm_pause":
		return "Pausing virtual machine..."
	case "vm_resume":
		return "Resuming virtual machine..."
	default:
		if action == "start" {
			return "Starting virtual machine..."
		}
		return "Applying configuration..."
	}
}

func (m *Manager) startOperation(kind, title, action, storageID, vmUUID, vmName, actor string, canCancel bool) (*VMOperation, context.Context) {
	return m.startOperationWithTarget(kind, title, action, storageID, "", "", "", vmUUID, vmName, actor, canCancel)
}

func (m *Manager) startOperationWithTarget(kind, title, action, storageID, targetType, targetID, targetStorageID, vmUUID, vmName, actor string, canCancel bool) (*VMOperation, context.Context) {
	opCtx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC().Format(time.RFC3339)
	initPhase := initialPhaseForOperation(kind, action, false)
	op := &VMOperation{
		ID:              newShortID("vmop"),
		NodeID:          m.nodeID,
		NodeName:        m.nodeID,
		Kind:            kind,
		Title:           title,
		VMUUID:          vmUUID,
		VMName:          vmName,
		StorageID:       storageID,
		TargetType:      targetType,
		TargetID:        targetID,
		TargetStorageID: targetStorageID,
		Action:          action,
		Status:          "running",
		Phase:           initPhase,
		Percent:         0,
		CanCancel:       canCancel,
		Actor:           actor,
		StartedAt:       now,
		Lines:           []string{fmt.Sprintf("[%s] %s (%s)", time.Now().UTC().Format("15:04:05"), initPhase, title)},
	}

	m.opMu.Lock()
	if m.operations == nil {
		m.operations = make(map[string]*VMOperation)
	}
	if m.opCancels == nil {
		m.opCancels = make(map[string]context.CancelFunc)
	}
	m.operations[op.ID] = op
	m.opCancels[op.ID] = cancel
	m.pruneOperationsLocked()
	snapshot := cloneOperationsMapLocked(m.operations)
	cp := cloneVMOperation(op)
	m.opMu.Unlock()

	_ = m.store.SaveOperations(snapshot)
	m.logOperationLine(vmUUID, actor, "INFO", fmt.Sprintf("[%s] %s: %s", op.ID, initPhase, title))
	go m.publishTaskEvent("vm.tasks", map[string]any{"id": op.ID, "status": op.Status, "operation": cp})
	return cp, opCtx
}

func cloneOperationsMapLocked(in map[string]*VMOperation) map[string]*VMOperation {
	out := make(map[string]*VMOperation, len(in))
	for k, v := range in {
		out[k] = cloneVMOperation(v)
	}
	return out
}

func (m *Manager) logOperationLine(vmUUID, actor, lvl, msg string) {
	if strings.TrimSpace(actor) == "" {
		actor = "SYSTEM"
	}
	if strings.EqualFold(lvl, "INFO") && (strings.Contains(msg, "ERROR:") || strings.Contains(msg, "failed")) {
		lvl = "ERROR"
	}
	vmLabel := ""
	if vmUUID != "" {
		vmLabel = fmt.Sprintf("[vm-%s] ", shortVMUUID(vmUUID))
	}
	line := fmt.Sprintf("%s [%s] [user:%s] %s%s\n", time.Now().UTC().Format(time.RFC3339), lvl, actor, vmLabel, msg)
	m.writeVMLogFile("vm-tasks.log", line)
	if vmUUID != "" {
		m.writeVMLogFile(fmt.Sprintf("vm-%s.log", shortVMUUID(vmUUID)), line)
	}
}

func (m *Manager) updateOperation(opID, phase string, pct float64, done, total, speed, eta int64, line string) {
	m.opMu.Lock()
	op := m.operations[opID]
	if op == nil {
		m.opMu.Unlock()
		return
	}
	if phase != "" {
		op.Phase = phase
	}
	if pct >= 0 {
		if pct > 100 {
			pct = 100
		}
		op.Percent = pct
	}
	if done >= 0 {
		op.BytesDone = done
	}
	if total >= 0 {
		op.BytesTotal = total
	}
	if speed >= 0 {
		op.SpeedBytesSec = speed
	}
	if eta >= 0 {
		op.ETASeconds = eta
	}
	var logVMUUID string
	var logActor string
	if line != "" {
		op.Lines = append(op.Lines, fmt.Sprintf("[%s] %s", time.Now().UTC().Format("15:04:05"), line))
		if len(op.Lines) > 120 {
			op.Lines = op.Lines[len(op.Lines)-120:]
		}
		logVMUUID = op.VMUUID
		logActor = op.Actor
	}
	cp := cloneVMOperation(op)
	m.opMu.Unlock()
	if line != "" {
		m.logOperationLine(logVMUUID, logActor, "INFO", fmt.Sprintf("[%s] %s", opID, line))
	}
	go m.publishTaskEvent("vm.tasks", map[string]any{"id": opID, "operation": cp})
	if m.shouldMirrorVMOpProgress(opID, cp.Percent, line != "") {
		go m.mirrorVMOpToJobs(opID)
	}
}

func (m *Manager) finishOperation(opID, status, summary, errText string) {
	m.opMu.Lock()
	op := m.operations[opID]
	if op == nil {
		m.opMu.Unlock()
		return
	}
	if cancel, ok := m.opCancels[opID]; ok {
		cancel()
		delete(m.opCancels, opID)
	}
	op.Status = status
	op.QueuePosition = 0
	op.CanCancel = false
	op.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if status == "completed" {
		op.Percent = 100
		op.Phase = "Completed"
		op.ResultSummary = summary
		if summary != "" {
			op.Lines = append(op.Lines, fmt.Sprintf("[%s] %s", time.Now().UTC().Format("15:04:05"), summary))
		}
	} else {
		op.Phase = strings.Title(status)
		op.Error = errText
		if errText != "" {
			op.Lines = append(op.Lines, fmt.Sprintf("[%s] ERROR: %s", time.Now().UTC().Format("15:04:05"), errText))
		}
	}
	vmUUID := op.VMUUID
	actor := op.Actor
	m.recomputeQueuePositionsLocked()
	cp := cloneVMOperation(op)
	snapshot := cloneOperationsMapLocked(m.operations)
	m.ensureSlotCondLocked().Broadcast()
	m.opMu.Unlock()

	_ = m.store.SaveOperations(snapshot)
	if status == "completed" {
		m.logOperationLine(vmUUID, actor, "INFO", fmt.Sprintf("[%s] Completed: %s", opID, summary))
	} else {
		m.logOperationLine(vmUUID, actor, "ERROR", fmt.Sprintf("[%s] %s: %s", opID, status, errText))
		if status == "failed" && strings.TrimSpace(errText) != "" {
			m.appendLog("Error", actor, vmUUID, fmt.Sprintf("%s failed: %s", op.Title, errText))
		}
	}
	go m.publishTaskEvent("vm.tasks", map[string]any{"id": opID, "status": status, "operation": cp})
	clearVMOpMirrorState(opID)
	m.mirrorVMOpToJobs(opID)
}

type vmOpMirrorState struct {
	at  time.Time
	pct float64
}

var (
	vmOpMirrorMu    sync.Mutex
	vmOpMirrorCache = make(map[string]vmOpMirrorState)
)

func (m *Manager) shouldMirrorVMOpProgress(opID string, pct float64, hasLine bool) bool {
	now := time.Now()
	vmOpMirrorMu.Lock()
	defer vmOpMirrorMu.Unlock()
	prev, ok := vmOpMirrorCache[opID]
	delta := pct - prev.pct
	if delta < 0 {
		delta = -delta
	}
	if !ok || now.Sub(prev.at) >= 500*time.Millisecond || delta >= 2.0 || hasLine {
		vmOpMirrorCache[opID] = vmOpMirrorState{at: now, pct: pct}
		return true
	}
	return false
}

func clearVMOpMirrorState(opID string) {
	vmOpMirrorMu.Lock()
	delete(vmOpMirrorCache, opID)
	vmOpMirrorMu.Unlock()
}

func (m *Manager) mirrorVMOpToJobs(opID string) {
	if _, err := os.Stat(jobs.DefaultJobsSocket); err != nil {
		return
	}
	m.opMu.RLock()
	op := m.operations[opID]
	if op == nil {
		m.opMu.RUnlock()
		return
	}
	cp := *op
	cp.Lines = append([]string(nil), op.Lines...)
	m.opMu.RUnlock()

	tgt := cp.VMUUID
	if tgt == "" {
		tgt = cp.TargetID
	}
	jobs.MirrorJob(jobs.Job{
		ID:          cp.ID,
		Zone:        jobs.ZoneVMM,
		Title:       cp.Title,
		Phase:       cp.Phase,
		Owner:       cp.Actor,
		Type:        cp.Kind,
		Service:     "vm",
		Target:      tgt,
		Status:      cp.Status,
		Progress:    int(cp.Percent),
		Cancellable: cp.CanCancel,
		Logs:        cp.Lines,
		Error:       cp.Error,
		CreatedAt:   cp.StartedAt,
		StartedAt:   cp.StartedAt,
		FinishedAt:  cp.FinishedAt,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	})
}

func (m *Manager) pruneOperationsLocked() {
	if len(m.operations) <= maxVMOperationsHistory {
		return
	}
	var finished []*VMOperation
	for _, op := range m.operations {
		if op.Status != "running" && op.Status != "queued" {
			finished = append(finished, op)
		}
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].StartedAt < finished[j].StartedAt
	})
	for len(m.operations) > maxVMOperationsHistory && len(finished) > 0 {
		delete(m.operations, finished[0].ID)
		finished = finished[1:]
	}
}

// ListOperations returns active and recent background VMM tasks (optionally filtered by vmUUID).
func (m *Manager) ListOperations(vmUUIDFilter string) []VMOperation {
	m.opMu.RLock()
	out := make([]VMOperation, 0, len(m.operations))
	for _, op := range m.operations {
		if vmUUIDFilter != "" && op.VMUUID != vmUUIDFilter {
			continue
		}
		out = append(out, *cloneVMOperation(op))
	}
	m.opMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt > out[j].StartedAt
	})
	return out
}

// GetOperation returns a single VMM operation by ID.
func (m *Manager) GetOperation(opID string) (*VMOperation, bool) {
	m.opMu.RLock()
	cp := cloneVMOperation(m.operations[opID])
	m.opMu.RUnlock()
	if cp == nil {
		return nil, false
	}
	return cp, true
}

// CancelOperation cancels a running cancellable operation.
func (m *Manager) CancelOperation(opID string) error {
	m.opMu.Lock()
	op := m.operations[opID]
	if op == nil {
		m.opMu.Unlock()
		return fmt.Errorf("operation %q not found", opID)
	}
	if op.Status != "running" && op.Status != "queued" {
		m.opMu.Unlock()
		return fmt.Errorf("operation %q is already %s", opID, op.Status)
	}
	cancel := m.opCancels[opID]
	op.Status = "cancelled"
	op.QueuePosition = 0
	op.CanCancel = false
	op.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	op.Error = "cancelled by user"
	op.Lines = append(op.Lines, fmt.Sprintf("[%s] Cancelled by user", time.Now().UTC().Format("15:04:05")))
	m.recomputeQueuePositionsLocked()
	cp := cloneVMOperation(op)
	snapshot := cloneOperationsMapLocked(m.operations)
	m.ensureSlotCondLocked().Broadcast()
	m.opMu.Unlock()
	if cancel != nil {
		cancel()
	}
	_ = m.store.SaveOperations(snapshot)
	go m.publishTaskEvent("vm.tasks", map[string]any{"id": opID, "status": "cancelled", "operation": cp})
	clearVMOpMirrorState(opID)
	go m.mirrorVMOpToJobs(opID)
	return nil
}

// DeleteOperation removes a finished operation from history.
func (m *Manager) DeleteOperation(opID string) error {
	m.opMu.Lock()
	op := m.operations[opID]
	if op == nil {
		m.opMu.Unlock()
		return fmt.Errorf("operation %q not found", opID)
	}
	if op.Status == "running" || op.Status == "queued" {
		m.opMu.Unlock()
		return errors.New("cannot remove a running operation")
	}
	delete(m.operations, opID)
	snapshot := cloneOperationsMapLocked(m.operations)
	m.opMu.Unlock()
	_ = m.store.SaveOperations(snapshot)
	jobs.DeleteMirroredJob(opID)
	go m.publishTaskEvent("vm.tasks", map[string]any{"deleted": opID})
	return nil
}

// ClearCompletedOperations removes all non-running operations from history.
func (m *Manager) ClearCompletedOperations() int {
	m.opMu.Lock()
	removed := 0
	var removedIDs []string
	for id, op := range m.operations {
		if op.Status != "running" && op.Status != "queued" {
			delete(m.operations, id)
			removedIDs = append(removedIDs, id)
			removed++
		}
	}
	snapshot := cloneOperationsMapLocked(m.operations)
	m.opMu.Unlock()
	_ = m.store.SaveOperations(snapshot)
	for _, id := range removedIDs {
		jobs.DeleteMirroredJob(id)
	}
	go m.publishTaskEvent("vm.tasks", map[string]any{"cleared": removed})
	return removed
}

func (m *Manager) vmNameForUUID(vmUUID string) string {
	if vmUUID == "" {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if v := m.vms[vmUUID]; v != nil {
		return v.Name
	}
	return ""
}

func (m *Manager) runTrackedSync(kind, title, action, storageID, targetType, targetID, targetStorageID, vmUUID, vmName, actor string, fn func(opID string) (string, error)) (*VMOperation, error) {
	if vmName == "" && vmUUID != "" {
		vmName = m.vmNameForUUID(vmUUID)
	}
	op, _ := m.startOperationWithTarget(kind, title, action, storageID, targetType, targetID, targetStorageID, vmUUID, vmName, actor, false)
	summary, err := fn(op.ID)
	if err != nil {
		m.finishOperation(op.ID, "failed", "", err.Error())
		if cur, ok := m.GetOperation(op.ID); ok {
			return cur, err
		}
		return op, err
	}
	m.finishOperation(op.ID, "completed", summary, "")
	if cur, ok := m.GetOperation(op.ID); ok {
		return cur, nil
	}
	return op, nil
}

func (m *Manager) startTrackedAsync(kind, title, action, storageID, targetType, targetID, targetStorageID, vmUUID, vmName, actor string, canCancel bool, fn func(opID string, opCtx context.Context) (string, error)) *VMOperation {
	if vmName == "" && vmUUID != "" {
		vmName = m.vmNameForUUID(vmUUID)
	}
	op, opCtx := m.startOperationWithTarget(kind, title, action, storageID, targetType, targetID, targetStorageID, vmUUID, vmName, actor, canCancel)
	go func() {
		summary, err := fn(op.ID, opCtx)
		if err != nil {
			if errors.Is(err, context.Canceled) || opCtx.Err() != nil {
				m.finishOperation(op.ID, "cancelled", "", "cancelled by user")
			} else {
				m.finishOperation(op.ID, "failed", "", err.Error())
			}
			return
		}
		m.finishOperation(op.ID, "completed", summary, "")
	}()
	return op
}

func (m *Manager) hasActiveOperationForTargetLocked(vmUUID, targetType, targetID string) (*VMOperation, bool) {
	for _, op := range m.operations {
		if op == nil || (op.Status != "queued" && op.Status != "running") {
			continue
		}
		if vmUUID != "" && op.VMUUID == vmUUID {
			if op.Kind == "vm_delete" || op.Kind == "vm_restore" || op.Kind == "vm_rollback" {
				return cloneVMOperation(op), true
			}
		}
		if vmUUID != "" && op.VMUUID != vmUUID {
			continue
		}
		if targetType != "" && targetID != "" && op.TargetType == targetType && op.TargetID == targetID {
			return cloneVMOperation(op), true
		}
	}
	return nil, false
}

// HasActiveOperationForTarget reports whether a queued or running operation already targets (vmUUID, targetType, targetID).
func (m *Manager) HasActiveOperationForTarget(vmUUID, targetType, targetID string) (*VMOperation, bool) {
	m.opMu.RLock()
	defer m.opMu.RUnlock()
	return m.hasActiveOperationForTargetLocked(vmUUID, targetType, targetID)
}

func (m *Manager) hasActiveVMQueueLocked(vmUUID string) bool {
	if vmUUID == "" {
		return false
	}
	for _, op := range m.operations {
		if op != nil && op.VMUUID == vmUUID && (op.Status == "queued" || op.Status == "running") {
			return true
		}
	}
	return false
}

func (m *Manager) getOrCreateVMQueueLocked(vmUUID string) chan func() {
	if m.vmQueues == nil {
		m.vmQueues = make(map[string]chan func())
	}
	ch, ok := m.vmQueues[vmUUID]
	if !ok {
		ch = make(chan func(), 64)
		m.vmQueues[vmUUID] = ch
		go func(q chan func()) {
			for fn := range q {
				fn()
			}
		}(ch)
	}
	return ch
}

func (m *Manager) ensureSlotCondLocked() *sync.Cond {
	if m.slotCond == nil {
		m.slotCond = sync.NewCond(&m.opMu)
	}
	return m.slotCond
}

func (m *Manager) notifySlotCond() {
	m.opMu.Lock()
	m.ensureSlotCondLocked().Broadcast()
	m.opMu.Unlock()
}

func operationSlotKind(kind string) string {
	switch kind {
	case "disk_move", "storage_move", "vm_relocate", "vm_storage_move", "vm_move_storage":
		return "migration"
	case "vm_backup", "vm_backup_job":
		return "backup"
	default:
		return ""
	}
}

func (m *Manager) maxConcurrentForSlot(slotKind string) int {
	switch slotKind {
	case "migration":
		if v := m.maxMigLimit.Load(); v > 0 {
			return int(v)
		}
		return 2
	case "backup":
		if v := m.maxBkpLimit.Load(); v > 0 {
			return int(v)
		}
		return 2
	default:
		return 16
	}
}

func (m *Manager) activeRunningForSlotLocked(slotKind, excludeOpID string) int {
	if slotKind == "" {
		return 0
	}
	count := 0
	for _, op := range m.operations {
		if op == nil || op.ID == excludeOpID || op.Status != "running" {
			continue
		}
		if operationSlotKind(op.Kind) == slotKind {
			count++
		}
	}
	return count
}

func (m *Manager) recomputeQueuePositionsLocked() {
	var queued []*VMOperation
	for _, op := range m.operations {
		if op == nil {
			continue
		}
		if op.Status == "queued" {
			queued = append(queued, op)
		} else {
			op.QueuePosition = 0
		}
	}
	sort.Slice(queued, func(i, j int) bool {
		if queued[i].QueueSeq != queued[j].QueueSeq {
			return queued[i].QueueSeq < queued[j].QueueSeq
		}
		if queued[i].StartedAt != queued[j].StartedAt {
			return queued[i].StartedAt < queued[j].StartedAt
		}
		return queued[i].ID < queued[j].ID
	})
	for idx, op := range queued {
		op.QueuePosition = idx + 1
	}
}

// enqueueTrackedOperation creates a queued VMOperation (checking duplicate active targets when rejectDupTarget is true)
// and dispatches fn sequentially in the per-VM FIFO queue and global migration/backup concurrency limits.
func (m *Manager) enqueueTrackedOperation(
	kind, title, action, storageID, targetType, targetID, targetStorageID, vmUUID, vmName, actor string,
	canCancel, rejectDupTarget bool,
	fn func(opID string, opCtx context.Context) (string, error),
) (*VMOperation, error) {
	if vmName == "" && vmUUID != "" {
		vmName = m.vmNameForUUID(vmUUID)
	}
	opCtx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC().Format(time.RFC3339)
	slotKind := operationSlotKind(kind)
	maxSlot := m.maxConcurrentForSlot(slotKind)

	m.opMu.Lock()
	if m.operations == nil {
		m.operations = make(map[string]*VMOperation)
	}
	if m.opCancels == nil {
		m.opCancels = make(map[string]context.CancelFunc)
	}
	if rejectDupTarget {
		if existing, conflict := m.hasActiveOperationForTargetLocked(vmUUID, targetType, targetID); conflict {
			m.opMu.Unlock()
			cancel()
			return nil, fmt.Errorf("%w: %s (%s)", ErrOperationConflict, existing.Title, existing.Status)
		}
	}
	alreadyBusy := m.hasActiveVMQueueLocked(vmUUID)
	slotBusy := slotKind != "" && m.activeRunningForSlotLocked(slotKind, "") >= maxSlot
	queued := alreadyBusy || slotBusy
	initStatus := "running"
	if queued {
		initStatus = "queued"
	}
	initPhase := initialPhaseForOperation(kind, action, queued)
	op := &VMOperation{
		ID:              newShortID("vmop"),
		NodeID:          m.nodeID,
		NodeName:        m.nodeID,
		Kind:            kind,
		Title:           title,
		VMUUID:          vmUUID,
		VMName:          vmName,
		StorageID:       storageID,
		TargetType:      targetType,
		TargetID:        targetID,
		TargetStorageID: targetStorageID,
		Action:          action,
		Status:          initStatus,
		QueueSeq:        m.opSeq.Add(1),
		Phase:           initPhase,
		Percent:         0,
		CanCancel:       canCancel,
		Actor:           actor,
		StartedAt:       now,
		Lines:           []string{fmt.Sprintf("[%s] %s (%s)", time.Now().UTC().Format("15:04:05"), initPhase, title)},
	}
	m.operations[op.ID] = op
	m.opCancels[op.ID] = cancel
	m.recomputeQueuePositionsLocked()
	m.pruneOperationsLocked()
	snapshot := cloneOperationsMapLocked(m.operations)
	cp := cloneVMOperation(op)
	var vmCh chan func()
	if vmUUID != "" {
		vmCh = m.getOrCreateVMQueueLocked(vmUUID)
	}
	m.opMu.Unlock()

	_ = m.store.SaveOperations(snapshot)
	m.logOperationLine(vmUUID, actor, "INFO", fmt.Sprintf("[%s] %s: %s", op.ID, initPhase, title))
	go m.publishTaskEvent("vm.tasks", map[string]any{"id": op.ID, "status": op.Status, "operation": cp})

	runPhase := initialPhaseForOperation(kind, action, false)
	runTask := func() {
		if slotKind != "" {
			m.opMu.Lock()
			cond := m.ensureSlotCondLocked()
			for opCtx.Err() == nil && m.activeRunningForSlotLocked(slotKind, op.ID) >= m.maxConcurrentForSlot(slotKind) {
				cond.Wait()
			}
			if opCtx.Err() != nil {
				if cur := m.operations[op.ID]; cur != nil && cur.Status == "queued" {
					cur.Status = "cancelled"
					cur.QueuePosition = 0
					cur.FinishedAt = time.Now().UTC().Format(time.RFC3339)
					cur.Error = "cancelled by user"
				}
				m.recomputeQueuePositionsLocked()
				m.opMu.Unlock()
				return
			}
			var runCP *VMOperation
			if cur := m.operations[op.ID]; cur != nil {
				cur.Status = "running"
				cur.QueuePosition = 0
				cur.Phase = runPhase
				cur.Lines = append(cur.Lines, fmt.Sprintf("[%s] %s (%s)", time.Now().UTC().Format("15:04:05"), runPhase, title))
				runCP = cloneVMOperation(cur)
			}
			m.recomputeQueuePositionsLocked()
			m.opMu.Unlock()
			go m.publishTaskEvent("vm.tasks", map[string]any{"id": op.ID, "status": "running", "operation": runCP})
		} else {
			if opCtx.Err() != nil {
				m.finishOperation(op.ID, "cancelled", "", "cancelled by user")
				return
			}
			m.opMu.Lock()
			var runCP *VMOperation
			if cur := m.operations[op.ID]; cur != nil && cur.Status == "queued" {
				cur.Status = "running"
				cur.QueuePosition = 0
				cur.Phase = runPhase
				cur.Lines = append(cur.Lines, fmt.Sprintf("[%s] %s (%s)", time.Now().UTC().Format("15:04:05"), runPhase, title))
				runCP = cloneVMOperation(cur)
			}
			m.recomputeQueuePositionsLocked()
			m.opMu.Unlock()
			go m.publishTaskEvent("vm.tasks", map[string]any{"id": op.ID, "status": "running", "operation": runCP})
		}

		summary, err := fn(op.ID, opCtx)
		if err != nil {
			if errors.Is(err, context.Canceled) || opCtx.Err() != nil {
				m.finishOperation(op.ID, "cancelled", "", "cancelled by user")
			} else {
				m.finishOperation(op.ID, "failed", "", err.Error())
			}
			return
		}
		m.finishOperation(op.ID, "completed", summary, "")
	}

	if vmCh != nil {
		vmCh <- runTask
	} else {
		go runTask()
	}
	return cp, nil
}
