// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/system"
)

const kernelTuningVaultFile = "kernel-tuning.json"

// ErrLocked is returned when an operation requires Stage 2 vault unlock.
var ErrLocked = errors.New("system is locked (Stage 1); unlock with master key first")

// KernelTuningConfig stores persisted performance profile, writeback policy, NIC, and KVM tuning preferences in vault.luks.
type KernelTuningConfig struct {
	Mode                   string `json:"mode"`
	WritebackMode          string `json:"writeback_mode,omitempty"`
	NICOptimizationEnabled bool   `json:"nic_optimization_enabled"`
	KVMOptimizationEnabled bool   `json:"kvm_optimization_enabled"`
	UpdatedAt              string `json:"updated_at,omitempty"`
}

// DefaultKernelTuningConfig returns the default hardware-adaptive tuning configuration.
func DefaultKernelTuningConfig() KernelTuningConfig {
	return KernelTuningConfig{
		Mode:                   system.ModeAuto,
		WritebackMode:          system.WritebackAdaptive,
		NICOptimizationEnabled: true,
		KVMOptimizationEnabled: true,
	}
}

// ValidateKernelTuningMode reports whether mode is a valid configured profile mode.
func ValidateKernelTuningMode(mode string) bool {
	return system.ValidConfiguredMode(mode)
}

// ValidateKernelWritebackMode reports whether mode is a valid dirty writeback policy.
func ValidateKernelWritebackMode(mode string) bool {
	return system.ValidWritebackMode(mode)
}

func normalizeKernelTuningConfig(in KernelTuningConfig) (KernelTuningConfig, error) {
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = system.ModeAuto
	}
	if !ValidateKernelTuningMode(mode) {
		return KernelTuningConfig{}, fmt.Errorf("invalid kernel tuning mode %q (expected auto, compact, standard, or high_performance)", in.Mode)
	}
	wbMode := strings.TrimSpace(in.WritebackMode)
	if wbMode == "" {
		wbMode = system.WritebackAdaptive
	}
	if !ValidateKernelWritebackMode(wbMode) {
		return KernelTuningConfig{}, fmt.Errorf("invalid writeback mode %q (expected adaptive, smooth, balanced, or throughput)", in.WritebackMode)
	}
	in.Mode = mode
	in.WritebackMode = wbMode
	return in, nil
}

// GetKernelTuningConfig reads the saved kernel tuning config from vault.luks, or returns defaults.
func (m *Manager) GetKernelTuningConfig() KernelTuningConfig {
	def := DefaultKernelTuningConfig()
	if m == nil || m.IsLocked() {
		return def
	}
	data, err := m.ReadVaultFile(kernelTuningVaultFile)
	if err != nil {
		return def
	}
	var parsed KernelTuningConfig
	if err := json.Unmarshal(data, &parsed); err != nil {
		return def
	}
	norm, err := normalizeKernelTuningConfig(parsed)
	if err != nil {
		return def
	}
	return norm
}

// SaveKernelTuningConfig validates and persists the kernel tuning config in vault.luks.
func (m *Manager) SaveKernelTuningConfig(in KernelTuningConfig) (KernelTuningConfig, error) {
	if m == nil || m.IsLocked() {
		return KernelTuningConfig{}, ErrLocked
	}
	norm, err := normalizeKernelTuningConfig(in)
	if err != nil {
		return KernelTuningConfig{}, err
	}
	norm.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	payload, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return KernelTuningConfig{}, err
	}
	payload = append(payload, '\n')
	if err := m.WriteVaultFile(kernelTuningVaultFile, payload); err != nil {
		return KernelTuningConfig{}, err
	}
	return norm, nil
}

// TuningOptionsFromConfig builds system.TuningOptions from a persisted KernelTuningConfig.
func (m *Manager) TuningOptionsFromConfig(cfg KernelTuningConfig) system.TuningOptions {
	opts := system.DefaultTuningOptions()
	if !ValidateKernelTuningMode(cfg.Mode) {
		cfg = DefaultKernelTuningConfig()
	}
	wbMode := cfg.WritebackMode
	if !ValidateKernelWritebackMode(wbMode) {
		wbMode = system.WritebackAdaptive
	}
	nic := cfg.NICOptimizationEnabled
	kvm := cfg.KVMOptimizationEnabled
	opts.ConfiguredMode = cfg.Mode
	opts.WritebackMode = wbMode
	opts.EnableNICTuning = &nic
	opts.EnableKVMTuning = &kvm
	return opts
}

func (m *Manager) applyPersistedKernelTuningOnUnlock() {
	if os.Geteuid() != 0 {
		return
	}
	cfg := m.GetKernelTuningConfig()
	_ = system.ApplyKernelTuning(m.TuningOptionsFromConfig(cfg))
}
