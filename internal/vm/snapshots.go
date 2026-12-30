// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var snapshotNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,39}$`)

func validateSnapshotName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("snapshot name is required")
	}
	if !snapshotNameRe.MatchString(trimmed) {
		return "", errors.New("snapshot name must be 1-40 ASCII letters, digits, '.', '_' or '-' starting with a letter or digit")
	}
	return trimmed, nil
}

// CreateSnapshot captures a point-in-time snapshot (with optional live RAM state and QGA fs-freeze) inside a tracked VMOperation.
func (m *Manager) CreateSnapshot(ctx context.Context, vmUUID, name, description string, includeRAM bool, actor string) (VMSnapshotRecord, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return VMSnapshotRecord{}, err
	}
	snapName, err := validateSnapshotName(name)
	if err != nil {
		return VMSnapshotRecord{}, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	var outRec VMSnapshotRecord
	_, err = m.runTrackedSync("vm_snapshot", fmt.Sprintf("Snapshot %q (%s)", snapName, vmName), "snapshot", "", "snapshot", snapName, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		rec, err := m.executeCreateSnapshot(ctx, opID, vmUUID, snapName, description, includeRAM, actor)
		if err != nil {
			return "", err
		}
		outRec = rec
		return fmt.Sprintf("Created snapshot %q", snapName), nil
	})
	return outRec, err
}

// StartSnapshotCreateOperation launches snapshot creation asynchronously in the background task queue.
func (m *Manager) StartSnapshotCreateOperation(vmUUID, name, description string, includeRAM bool, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	snapName, err := validateSnapshotName(name)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.enqueueTrackedOperation("vm_snapshot", fmt.Sprintf("Snapshot %q (%s)", snapName, vmName), "snapshot", "", "snapshot", snapName, "", vmUUID, vmName, actor, false, true, func(opID string, opCtx context.Context) (string, error) {
		if _, err := m.executeCreateSnapshot(opCtx, opID, vmUUID, snapName, description, includeRAM, actor); err != nil {
			return "", err
		}
		return fmt.Sprintf("Created snapshot %q", snapName), nil
	})
}

// StartSnapshotRollbackOperation launches snapshot rollback asynchronously in the background task queue.
func (m *Manager) StartSnapshotRollbackOperation(vmUUID, snapID, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.enqueueTrackedOperation("vm_rollback", fmt.Sprintf("Rollback %s to %s", vmName, snapID), "rollback", "", "snapshot", snapID, "", vmUUID, vmName, actor, false, true, func(opID string, opCtx context.Context) (string, error) {
		return m.executeRollbackSnapshot(opCtx, opID, vmUUID, snapID, actor)
	})
}

// StartSnapshotDeleteOperation launches snapshot deletion asynchronously in the background task queue.
func (m *Manager) StartSnapshotDeleteOperation(vmUUID, snapID, actor string) (*VMOperation, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	return m.enqueueTrackedOperation("vm_snapshot_delete", fmt.Sprintf("Delete snapshot %s (%s)", snapID, vmName), "delete", "", "snapshot", snapID, "", vmUUID, vmName, actor, false, true, func(opID string, opCtx context.Context) (string, error) {
		return m.executeDeleteSnapshot(opCtx, vmUUID, snapID, actor)
	})
}

func (m *Manager) executeCreateSnapshot(ctx context.Context, opID, vmUUID, snapName, description string, includeRAM bool, actor string) (VMSnapshotRecord, error) {
	m.updateOperation(opID, "Preparing snapshot", 10, -1, -1, -1, -1, "")

	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return VMSnapshotRecord{}, fmt.Errorf("VM %s not found", vmUUID)
	}
	if cfg.Lock != "" {
		m.mu.Unlock()
		return VMSnapshotRecord{}, fmt.Errorf("VM %q is busy (%s)", cfg.Name, cfg.Lock)
	}
	for _, s := range cfg.Snapshots {
		if s.Name == snapName {
			m.mu.Unlock()
			return VMSnapshotRecord{}, fmt.Errorf("snapshot %q already exists", snapName)
		}
	}
	cfg.Lock = "snapshot"
	cfgCopy := cloneVMConfig(cfg)
	vmDir, err := m.resolveVMDirLocked(cfg)
	if err != nil {
		cfg.Lock = ""
		m.mu.Unlock()
		return VMSnapshotRecord{}, err
	}
	diskPaths := make(map[string]string, len(cfg.Hardware.Disks))
	allQCOW2 := len(cfg.Hardware.Disks) > 0
	for _, d := range cfg.Hardware.Disks {
		if d.Format != "qcow2" {
			allQCOW2 = false
		}
		if dp, derr := m.resolveDiskHostPathLocked(cfg, d); derr == nil {
			diskPaths[d.ID] = dp
		}
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		if cur := m.vms[vmUUID]; cur != nil && cur.Lock == "snapshot" {
			cur.Lock = ""
		}
		m.mu.Unlock()
	}()

	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()

	// Freeze guest filesystems if QGA is active
	if rs != nil && cfgCopy.Options.GuestAgent.Enabled && cfgCopy.Options.GuestAgent.FreezeOnSnapshot {
		qgaSock := filepath.Join(m.vmRunDir(vmUUID), "qga.sock")
		if QGAFSFreeze(ctx, qgaSock) == nil {
			defer func() { _ = QGAFSThaw(context.Background(), qgaSock) }()
		}
	}

	snapID := newShortID("snap")
	backend := "btrfs"
	stateFile := ""
	stateRel := ""
	snapsDir := filepath.Join(vmDir, "snapshots", snapName)
	_ = os.MkdirAll(snapsDir, 0o755)
	_ = allQCOW2

	if rs != nil && rs.QMP != nil {
		// Fast, lock-free live snapshot via QMP stop + sequential migrate RAM state + reflink disk copy
		m.updateOperation(opID, "Pausing VM for consistent snapshot", 25, -1, -1, -1, -1, "")
		_, _ = rs.QMP.Execute(ctx, "stop", nil)
		defer func() { _, _ = rs.QMP.Execute(context.Background(), "cont", nil) }()
		m.syncRuntimeFirmwareState(vmUUID)

		if includeRAM {
			m.updateOperation(opID, "Saving live RAM state", 40, -1, -1, -1, -1, "")
			stateRel = filepath.ToSlash(filepath.Join("snapshots", snapName, "ram.state"))
			stateFile = filepath.Join(vmDir, stateRel)
			cleanState, cerr := ValidateVMFolderPath(stateFile)
			if cerr != nil || !strings.HasPrefix(cleanState, filepath.Clean(vmDir)+string(filepath.Separator)) {
				return VMSnapshotRecord{}, errors.New("invalid snapshot RAM state path")
			}
			// Adaptive timeout scaled by VM memory (minimum 2m, +30s per GiB up to 15m).
			ramTimeout := 2*time.Minute + time.Duration(cfgCopy.Hardware.MemoryMB/1024)*30*time.Second
			if ramTimeout > 15*time.Minute {
				ramTimeout = 15 * time.Minute
			}
			migURI := fmt.Sprintf("exec:sh -c 'cat > \"$1\"' -- %s", cleanState)
			if _, merr := rs.QMP.Execute(ctx, "migrate", map[string]any{"uri": migURI}); merr != nil {
				_ = os.Remove(cleanState)
				return VMSnapshotRecord{}, fmt.Errorf("live migrate RAM state: %w", merr)
			}
			deadline := time.Now().Add(ramTimeout)
			migDone := false
			for time.Now().Before(deadline) {
				if ctx.Err() != nil {
					_, _ = rs.QMP.Execute(context.Background(), "migrate_cancel", nil)
					_ = os.Remove(cleanState)
					return VMSnapshotRecord{}, ctx.Err()
				}
				stRaw, serr := rs.QMP.Execute(ctx, "query-migrate", nil)
				if serr == nil {
					stStr := string(stRaw)
					if strings.Contains(stStr, `"completed"`) {
						migDone = true
						break
					}
					if strings.Contains(stStr, `"failed"`) || strings.Contains(stStr, `"cancelled"`) {
						_ = os.Remove(cleanState)
						return VMSnapshotRecord{}, fmt.Errorf("live RAM state save failed: %s", stStr)
					}
				}
				time.Sleep(150 * time.Millisecond)
			}
			if !migDone {
				_, _ = rs.QMP.Execute(context.Background(), "migrate_cancel", nil)
				_ = os.Remove(cleanState)
				return VMSnapshotRecord{}, fmt.Errorf("live RAM state save timed out after %s", ramTimeout)
			}
		}
		m.updateOperation(opID, "Snapshotting virtual disks", 70, -1, -1, -1, -1, "")
		for _, p := range diskPaths {
			dst := filepath.Join(snapsDir, filepath.Base(p))
			if out, cerr := exec.Command("cp", "--reflink=auto", "-f", p, dst).CombinedOutput(); cerr != nil {
				return VMSnapshotRecord{}, fmt.Errorf("snapshot copy disk %s: %w (%s)", filepath.Base(p), cerr, strings.TrimSpace(string(out)))
			}
		}
	} else {
		// Stopped VM: use uniform btrfs/reflink copy into snapshots/<name>/ so snapshots work across all disk formats cleanly.
		m.updateOperation(opID, "Snapshotting virtual disks", 70, -1, -1, -1, -1, "")
		for _, p := range diskPaths {
			dst := filepath.Join(snapsDir, filepath.Base(p))
			if out, err := exec.Command("cp", "--reflink=auto", "-f", p, dst).CombinedOutput(); err != nil {
				return VMSnapshotRecord{}, fmt.Errorf("copy snapshot %s: %w (%s)", snapName, err, strings.TrimSpace(string(out)))
			}
		}
	}

	parentID := ""
	if n := len(cfgCopy.Snapshots); n > 0 {
		parentID = cfgCopy.Snapshots[n-1].ID
	}
	rec := VMSnapshotRecord{
		ID:          snapID,
		Name:        snapName,
		Description: strings.TrimSpace(description),
		ParentID:    parentID,
		IncludeRAM:  includeRAM && rs != nil,
		Backend:     backend,
		StateFile:   stateRel,
		Hardware:    cfgCopy.Hardware,
		Options:     cfgCopy.Options,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}

	m.mu.Lock()
	if cur := m.vms[vmUUID]; cur != nil {
		cur.Snapshots = append(cur.Snapshots, rec)
		cur.Generation++
		vmsCopy := cloneVMsMap(m.vms)
		curCopy := cloneVMConfig(cur)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
	} else {
		m.mu.Unlock()
	}

	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Created snapshot %q for %q.", snapName, cfgCopy.Name))
	return rec, nil
}

// RollbackSnapshot restores a VM's disks (and RAM state if live qcow2) to snapID inside a tracked VMOperation.
func (m *Manager) RollbackSnapshot(ctx context.Context, vmUUID, snapID, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	_, err := m.runTrackedSync("vm_rollback", fmt.Sprintf("Rollback %s to %s", vmName, snapID), "rollback", "", "snapshot", snapID, "", vmUUID, vmName, actor, func(opID string) (string, error) {
		return m.executeRollbackSnapshot(ctx, opID, vmUUID, snapID, actor)
	})
	return err
}

func (m *Manager) executeRollbackSnapshot(ctx context.Context, opID, vmUUID, snapID, actor string) (string, error) {
	m.updateOperation(opID, "Restoring snapshot disks", 35, -1, -1, -1, -1, "")
	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return "", fmt.Errorf("VM %s not found", vmUUID)
	}
	vmName := cfg.Name
	var snap *VMSnapshotRecord
	for i := range cfg.Snapshots {
		if cfg.Snapshots[i].ID == snapID || cfg.Snapshots[i].Name == snapID {
			s := cfg.Snapshots[i]
			snap = &s
			break
		}
	}
	if snap == nil {
		m.mu.Unlock()
		return "", fmt.Errorf("snapshot %q not found", snapID)
	}
	vmDir, _ := m.resolveVMDirLocked(cfg)
	diskPaths := make(map[string]string, len(snap.Hardware.Disks))
	snapDiskPathsSet := make(map[string]bool, len(snap.Hardware.Disks))
	for _, d := range snap.Hardware.Disks {
		if dp, derr := m.resolveDiskHostPathLocked(cfg, d); derr == nil && dp != "" {
			diskPaths[d.ID] = dp
			snapDiskPathsSet[filepath.Clean(dp)] = true
		}
	}
	// Preserve any post-snapshot disks into UnusedDisks so rollback never orphans or loses them.
	extraUnused := make([]VMUnusedDisk, 0)
	for _, cd := range cfg.Hardware.Disks {
		if hp, herr := m.resolveDiskHostPathLocked(cfg, cd); herr == nil && hp != "" && !snapDiskPathsSet[filepath.Clean(hp)] {
			extraUnused = append(extraUnused, VMUnusedDisk{
				ID:           nextUnusedDiskIDLocked(append(append([]VMUnusedDisk(nil), cfg.Hardware.UnusedDisks...), extraUnused...)),
				DiskUUID:     cd.DiskUUID,
				StorageID:    cd.StorageID,
				StorageGroup: cd.StorageGroup,
				VolumeRef:    cd.VolumeRef,
				CustomPath:   cd.CustomPath,
				Format:       cd.Format,
				SizeBytes:    cd.SizeBytes,
			})
		}
	}
	existingUnused := append([]VMUnusedDisk(nil), cfg.Hardware.UnusedDisks...)
	m.mu.Unlock()

	m.runMu.RLock()
	rs := m.running[vmUUID]
	m.runMu.RUnlock()

	if rs != nil {
		if err := m.ShutdownVM(ctx, vmUUID, true, actor); err != nil {
			return "", fmt.Errorf("stop VM before rollback: %w", err)
		}
		// Deterministically wait for QEMU runtime state to clear instead of fixed sleep.
		waitDeadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(waitDeadline) {
			m.runMu.RLock()
			curRS := m.running[vmUUID]
			m.runMu.RUnlock()
			if curRS == nil || curRS.Status == "stopped" {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	snapsDir := filepath.Join(vmDir, "snapshots", snap.Name)
	for _, p := range diskPaths {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if snap.Backend == "qcow2" {
			if out, err := exec.Command("qemu-img", "snapshot", "-a", snap.Name, p).CombinedOutput(); err != nil {
				return "", fmt.Errorf("qemu-img rollback %s: %w (%s)", snap.Name, err, strings.TrimSpace(string(out)))
			}
		} else {
			src := filepath.Join(snapsDir, filepath.Base(p))
			if out, err := exec.Command("cp", "--reflink=auto", "-f", src, p).CombinedOutput(); err != nil {
				return "", fmt.Errorf("reflink rollback %s: %w (%s)", snap.Name, err, strings.TrimSpace(string(out)))
			}
		}
	}

	m.mu.Lock()
	if cur := m.vms[vmUUID]; cur != nil {
		cur.Hardware = snap.Hardware
		cur.Hardware.UnusedDisks = append(existingUnused, extraUnused...)
		cur.Options = snap.Options
		cur.Generation++
		_, _ = m.normalizePortableVMConfigLocked(cur, false)
		vmsCopy := cloneVMsMap(m.vms)
		curCopy := cloneVMConfig(cur)
		m.mu.Unlock()
		_ = m.store.SaveVMs(vmsCopy)
		_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
	} else {
		m.mu.Unlock()
	}

	if snap.IncludeRAM && snap.StateFile != "" {
		statePath := snap.StateFile
		if !filepath.IsAbs(statePath) {
			statePath = filepath.Join(vmDir, statePath)
		}
		if cleanState, cerr := ValidateVMFolderPath(statePath); cerr == nil {
			if _, serr := os.Stat(cleanState); serr == nil {
				migURI := fmt.Sprintf("exec:sh -c 'cat \"$1\"' -- %s", cleanState)
				if serr := m.startVMInternal(ctx, vmUUID, migURI, actor, true); serr != nil {
					return "", fmt.Errorf("restore live RAM state: %w", serr)
				}
				if snap.Options.GuestAgent.Enabled {
					go func() {
						time.Sleep(1500 * time.Millisecond)
						_ = QGASetTime(context.Background(), filepath.Join(m.vmRunDir(vmUUID), "qga.sock"))
					}()
				}
			}
		}
	}

	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Rolled back %q to snapshot %q.", vmName, snap.Name))
	return fmt.Sprintf("Rolled back to %q", snap.Name), nil
}

// DeleteSnapshot removes a snapshot from disk and metadata inside a tracked VMOperation.
func (m *Manager) DeleteSnapshot(ctx context.Context, vmUUID, snapID, actor string) error {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return err
	}
	m.mu.RLock()
	vmName := ""
	if v := m.vms[vmUUID]; v != nil {
		vmName = v.Name
	}
	m.mu.RUnlock()
	_, err := m.runTrackedSync("vm_snapshot_delete", fmt.Sprintf("Delete snapshot %s (%s)", snapID, vmName), "delete", "", "snapshot", snapID, "", vmUUID, vmName, actor, func(_ string) (string, error) {
		return m.executeDeleteSnapshot(ctx, vmUUID, snapID, actor)
	})
	return err
}

func (m *Manager) executeDeleteSnapshot(ctx context.Context, vmUUID, snapID, actor string) (string, error) {
	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return "", fmt.Errorf("VM %s not found", vmUUID)
	}
	vmName := cfg.Name
	idx := -1
	for i := range cfg.Snapshots {
		if cfg.Snapshots[i].ID == snapID || cfg.Snapshots[i].Name == snapID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return "", fmt.Errorf("snapshot %q not found", snapID)
	}
	snap := cfg.Snapshots[idx]
	vmDir, _ := m.resolveVMDirLocked(cfg)
	diskPaths := make(map[string]string, len(cfg.Hardware.Disks))
	for _, d := range cfg.Hardware.Disks {
		if dp, derr := m.resolveDiskHostPathLocked(cfg, d); derr == nil {
			diskPaths[d.ID] = dp
		}
	}
	m.mu.Unlock()

	for _, p := range diskPaths {
		if snap.Backend == "qcow2" {
			if out, derr := exec.CommandContext(ctx, "qemu-img", "snapshot", "-d", snap.Name, p).CombinedOutput(); derr != nil && !strings.Contains(string(out), "does not exist") {
				return "", fmt.Errorf("delete qcow2 snapshot %s: %w (%s)", snap.Name, derr, strings.TrimSpace(string(out)))
			}
		}
	}
	if err := os.RemoveAll(filepath.Join(vmDir, "snapshots", snap.Name)); err != nil {
		return "", fmt.Errorf("remove snapshot directory: %w", err)
	}
	var vmsCopy map[string]*VMConfig
	var curCopy *VMConfig
	m.mu.Lock()
	if cur := m.vms[vmUUID]; cur != nil {
		newList := make([]VMSnapshotRecord, 0, len(cur.Snapshots))
		for _, s := range cur.Snapshots {
			if s.ID != snap.ID && s.Name != snap.Name {
				newList = append(newList, s)
			}
		}
		cur.Snapshots = newList
		cur.Generation++
		vmsCopy = cloneVMsMap(m.vms)
		curCopy = cloneVMConfig(cur)
	}
	m.mu.Unlock()
	if vmsCopy != nil {
		_ = m.store.SaveVMs(vmsCopy)
	}
	if curCopy != nil && vmDir != "" {
		_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Deleted snapshot %q on %q.", snap.Name, vmName))
	return fmt.Sprintf("Deleted snapshot %q", snap.Name), nil
}

// ListSnapshots returns all snapshots for a VM (always non-nil).
func (m *Manager) ListSnapshots(vmUUID string) ([]VMSnapshotRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	if len(cfg.Snapshots) == 0 {
		return []VMSnapshotRecord{}, nil
	}
	out := make([]VMSnapshotRecord, len(cfg.Snapshots))
	copy(out, cfg.Snapshots)
	return out, nil
}

// UpdateSnapshotDescription edits the description/notes of a snapshot.
func (m *Manager) UpdateSnapshotDescription(vmUUID, snapID, description, actor string) (*VMSnapshotRecord, error) {
	if err := m.checkVMEditAllowed(vmUUID); err != nil {
		return nil, err
	}
	m.mu.Lock()
	cfg, ok := m.vms[vmUUID]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("VM %s not found", vmUUID)
	}
	vmName := cfg.Name
	var updated *VMSnapshotRecord
	for i := range cfg.Snapshots {
		if cfg.Snapshots[i].ID == snapID || cfg.Snapshots[i].Name == snapID {
			cfg.Snapshots[i].Description = strings.TrimSpace(description)
			cp := cfg.Snapshots[i]
			updated = &cp
			break
		}
	}
	if updated == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("snapshot %q not found", snapID)
	}
	cfg.Generation++
	vmDir, _ := m.resolveVMDirLocked(cfg)
	vmsCopy := cloneVMsMap(m.vms)
	curCopy := cloneVMConfig(cfg)
	m.mu.Unlock()

	_ = m.store.SaveVMs(vmsCopy)
	if vmDir != "" {
		_ = m.store.WriteFolderVMConfig(vmDir, curCopy)
	}
	m.appendLog("Information", actor, vmUUID, fmt.Sprintf("Updated description for snapshot %q on %q.", updated.Name, vmName))
	return updated, nil
}
