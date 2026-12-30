// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQEMUCmdDeterministicVirtioSCSIPCIAddr(t *testing.T) {
	cfg1 := VMConfig{
		UUID: "11111111-1111-4111-8111-111111111111",
		Name: "uefi-boot",
		Hardware: VMHardware{
			MemoryMB: 2048,
			Sockets:  1,
			Cores:    2,
			BIOS:     "ovmf",
			Machine:  "q35",
			SCSIHW:   "virtio-scsi-single",
			Disks: []VMDisk{
				{ID: "scsi0", Format: "qcow2", Controller: "virtio-scsi-single", VolumeRef: "vms/1/disks/scsi0.qcow2"},
			},
			Networks: []VMNIC{
				{ID: "net0", Model: "virtio", Bridge: "vmbr0", MAC: "52:54:00:12:34:56"},
			},
		},
	}
	cfg2 := cfg1
	cfg2.Hardware.Networks = append(append([]VMNIC(nil), cfg1.Hardware.Networks...), VMNIC{
		ID: "net1", Model: "virtio", Bridge: "vmbr0", MAC: "52:54:00:12:34:57",
	})

	args1 := BuildQEMUArgs(&cfg1, ResolvedVMPaths{
		VMDir:     t.TempDir(),
		DiskPaths: map[string]string{"scsi0": "/tmp/scsi0.qcow2"},
	})
	args2 := BuildQEMUArgs(&cfg2, ResolvedVMPaths{
		VMDir:     t.TempDir(),
		DiskPaths: map[string]string{"scsi0": "/tmp/scsi0.qcow2"},
	})

	findSCSI := func(args []string) string {
		for _, a := range args {
			if strings.Contains(a, "virtio-scsi-pci") {
				return a
			}
		}
		return ""
	}
	s1, s2 := findSCSI(args1), findSCSI(args2)
	if !strings.Contains(s1, "addr=0x18") || s1 != s2 {
		t.Fatalf("expected deterministic addr=0x18 on virtio-scsi-pci across NIC changes, got s1=%q s2=%q", s1, s2)
	}
}

func TestBackupStageDirNeverInsideVMDirAndResetLock(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir())
	root := t.TempDir()
	dsDir := filepath.Join(root, "ds1")
	vmDir := filepath.Join(dsDir, "vms", "u1")
	bkpDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(vmDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bkpDir, 0o750); err != nil {
		t.Fatal(err)
	}

	stageDir, cleanup, err := mgr.prepareBackupStageDir(bkpDir, vmDir, dsDir)
	if err != nil {
		t.Fatalf("prepareBackupStageDir: %v", err)
	}
	defer cleanup()
	if strings.HasPrefix(filepath.Clean(stageDir), filepath.Clean(vmDir)+string(filepath.Separator)) {
		t.Fatalf("stageDir %q must NEVER be inside vmDir %q", stageDir, vmDir)
	}
	if strings.HasPrefix(filepath.Clean(stageDir), "/tmp/") && !strings.HasPrefix(filepath.Clean(root), "/tmp/") {
		t.Fatalf("stageDir %q must not fall back to /tmp", stageDir)
	}

	// Verify ResetVMLock clears a stuck lock when no active op runs.
	mgr.mu.Lock()
	mgr.vms["u1"] = &VMConfig{UUID: "u1", Name: "vm-u1", Lock: "restore", PathMode: "custom", CustomDir: vmDir}
	mgr.mu.Unlock()
	if _, err := mgr.ResetVMLock("u1", "admin"); err != nil {
		t.Fatalf("ResetVMLock: %v", err)
	}
	mgr.mu.RLock()
	gotLock := mgr.vms["u1"].Lock
	mgr.mu.RUnlock()
	if gotLock != "" {
		t.Fatalf("expected cleared Lock, got %q", gotLock)
	}
}
