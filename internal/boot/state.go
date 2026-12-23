// SPDX-License-Identifier: GPL-3.0-or-later

package boot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const defaultMaxBootAttempts = 2

// BootState tracks active and pending A/B OS slots on md0.
type BootState struct {
	ActiveSlot         string `json:"active_slot"`
	PendingSlot        string `json:"pending_slot"`
	PendingVersion     string `json:"pending_version,omitempty"`
	BootAttempts       int    `json:"boot_attempts"`
	MaxBootAttempts    int    `json:"max_boot_attempts,omitempty"`
	OSVersion          string `json:"os_version"`
	MinBootVersion     string `json:"min_boot_version"`
	InstalledAt        string `json:"installed_at,omitempty"`
	LastRollbackReason string `json:"last_rollback_reason,omitempty"`
}

// InactiveSlot returns the alternate A/B slot name.
func InactiveSlot(active string) string {
	if active == "slot-b" {
		return "slot-a"
	}
	return "slot-b"
}

// ReadBootState loads and parses boot.state from the mounted md0 root directory.
func ReadBootState(md0Dir string) (BootState, error) {
	data, err := os.ReadFile(filepath.Join(md0Dir, "boot.state"))
	if err != nil {
		return BootState{}, fmt.Errorf("read boot.state: %w", err)
	}
	var st BootState
	if err := json.Unmarshal(data, &st); err != nil {
		return BootState{}, fmt.Errorf("parse boot.state: %w", err)
	}
	if st.ActiveSlot != "slot-a" && st.ActiveSlot != "slot-b" {
		st.ActiveSlot = "slot-a"
	}
	return st, nil
}

// AtomicWriteBootState writes boot.state via temporary file + fsync + rename.
func AtomicWriteBootState(md0Dir string, st BootState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal boot.state: %w", err)
	}
	data = append(data, '\n')

	target := filepath.Join(md0Dir, "boot.state")
	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("open boot.state.tmp: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write boot.state.tmp: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync boot.state.tmp: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close boot.state.tmp: %w", err)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename boot.state: %w", err)
	}
	return nil
}

// NextBootDecision determines which slot to kexec into and handles attempt counting and auto-rollback.
func NextBootDecision(st BootState) (chosenSlot string, updated BootState, needsWrite bool, rolledBack bool) {
	updated = st
	if updated.ActiveSlot != "slot-a" && updated.ActiveSlot != "slot-b" {
		updated.ActiveSlot = "slot-a"
	}

	maxAttempts := updated.MaxBootAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxBootAttempts
	}

	if updated.PendingSlot == "slot-a" || updated.PendingSlot == "slot-b" {
		if updated.BootAttempts >= maxAttempts {
			updated.PendingSlot = ""
			updated.PendingVersion = ""
			updated.BootAttempts = 0
			updated.LastRollbackReason = fmt.Sprintf("pending slot exceeded %d boot attempts", maxAttempts)
			return updated.ActiveSlot, updated, true, true
		}
		updated.BootAttempts++
		return updated.PendingSlot, updated, true, false
	}

	return updated.ActiveSlot, updated, false, false
}

// CommitHealthyBoot promotes a pending A/B slot to active once Stage 2 healthcheck succeeds.
func CommitHealthyBoot(st BootState, runningSlot string) (updated BootState, changed bool) {
	updated = st
	if (updated.PendingSlot == "slot-a" || updated.PendingSlot == "slot-b") && updated.PendingSlot == runningSlot {
		updated.ActiveSlot = runningSlot
		if updated.PendingVersion != "" {
			updated.OSVersion = updated.PendingVersion
		}
		updated.PendingSlot = ""
		updated.PendingVersion = ""
		updated.BootAttempts = 0
		updated.LastRollbackReason = ""
		return updated, true
	}
	return updated, false
}

// StagePendingSlot configures boot.state to trial-boot a newly installed alternate slot on next reboot.
func StagePendingSlot(st BootState, targetSlot, newOSVersion, newMinBootVersion string) BootState {
	updated := st
	updated.PendingSlot = targetSlot
	updated.PendingVersion = newOSVersion
	updated.BootAttempts = 0
	if updated.MinBootVersion == "" && newMinBootVersion != "" {
		updated.MinBootVersion = newMinBootVersion
	}
	return updated
}

// ClearPendingSlot cancels a staged A/B update before reboot.
func ClearPendingSlot(st BootState) BootState {
	updated := st
	updated.PendingSlot = ""
	updated.PendingVersion = ""
	updated.BootAttempts = 0
	return updated
}
