// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEmergencyCleanVolumeTempAndColdRoleUsage(t *testing.T) {
	volDir := t.TempDir()
	tempDir := filepath.Join(volDir, "@puq-temp")
	if err := os.MkdirAll(tempDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "stale-staging.raw"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	logsDir := filepath.Join(volDir, "@system-logs")
	if err := os.MkdirAll(logsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "old.log.1.gz"), make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}

	// Cold cache roleDirUsageCached must return actual bytes (>0) rather than 0 B.
	used := roleDirUsageCached(tempDir)
	if used < 4096 {
		t.Fatalf("expected roleDirUsageCached >= 4096, got %d", used)
	}

	freed, err := EmergencyCleanVolumeTemp(volDir)
	if err != nil {
		t.Fatalf("EmergencyCleanVolumeTemp: %v", err)
	}
	if freed < 6144 {
		t.Fatalf("expected freed >= 6144 bytes, got %d", freed)
	}

	// Verify ENOSPC critical fullness preserves volume assignment as degraded_enospc instead of missing.
	ov := StorageOverview{
		Volumes: []VolumeView{
			{
				VolumeRecord: VolumeRecord{
					ID:        "vol-1",
					Name:      "Volume 1",
					MountPath: volDir,
				},
				Mounted:    true,
				TotalBytes: 100 * 1024 * 1024,
				FreeBytes:  1 * 1024 * 1024, // 1% free -> critically full
			},
		},
	}
	cfg := StorageLocationsConfig{
		Roles: map[string]string{
			RoleVirtualMachines: "vol-1",
		},
	}
	locOv := buildLocationOverviewFromStorage(cfg, ov, nil)
	var vmRole *StorageLocationRoleView
	for i := range locOv.Roles {
		if locOv.Roles[i].Role == RoleVirtualMachines {
			vmRole = &locOv.Roles[i]
			break
		}
	}
	if vmRole == nil {
		t.Fatal("missing RoleVirtualMachines in overview")
	}
	if vmRole.Status != "degraded_enospc" {
		t.Fatalf("expected degraded_enospc status, got %q", vmRole.Status)
	}
	if vmRole.VolumeName != "Volume 1" {
		t.Fatalf("expected preserved VolumeName Volume 1, got %q", vmRole.VolumeName)
	}
}
