// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/puqcloud/puq-nas/internal/hwclaim"
)

func TestSeatBrokerSlotMigrationRollbackAndWidgets(t *testing.T) {
	tmp := t.TempDir()
	mgr := NewManager("", "", "", tmp, t.TempDir())
	mgr.hwClaims = hwclaim.NewBroker(filepath.Join(tmp, "claims"))

	vol1 := filepath.Join(tmp, "vol1")
	vol2 := filepath.Join(tmp, "vol2")
	srcSlot := appSlotDir(vol1, "seat-app", "data")
	if err := os.MkdirAll(srcSlot, 0o755); err != nil {
		t.Fatalf("mkdir srcSlot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcSlot, "db.sqlite"), []byte("payload-v1"), 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}

	mgr.mu.Lock()
	mgr.installed["seat-app"] = &InstalledApp{
		ID:      "seat-app",
		Name:    "Seat App",
		Version: "1.0.0",
		Status:  "running",
		Manifest: AppManifest{
			SchemaVersion:  "1.0",
			ID:             "seat-app",
			Name:           "Seat App",
			Version:        "1.0.0",
			Category:       "Utilities",
			PrimaryService: "web",
			ExecutionMode:  "hybrid",
			Permissions:    []string{"desktop.widget", "hardware.display"},
			Widget:         &WidgetSpec{Enabled: true, Title: "Seat Status", RefreshSec: 10},
			Windows:        []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
		},
		Compose: ComposeDefinition{
			Services: map[string]ComposeService{
				"web": {Image: "alpine:latest", LifecycleScope: "shared"},
			},
		},
		SlotVolumes:   map[string]string{"data": vol1},
		SlotVolumeIDs: map[string]string{"data": "vol-1"},
	}
	mgr.mu.Unlock()

	// 1. Hardware inventory & exclusive-kms arbitration with KVM
	if err := mgr.hwClaims.Acquire([]hwclaim.Claim{{DeviceKey: "drm:card0-HDMI-A-1", Kind: "drm", OwnerService: "vm", OwnerID: "vm:test-vm"}}); err != nil {
		t.Fatalf("vm claim: %v", err)
	}
	if _, err := mgr.UpdateAppHardware(context.Background(), "seat-app", HardwareBindings{
		DisplayMode: "exclusive-kms",
		Connectors:  []string{"card0-HDMI-A-1"},
	}); err == nil {
		t.Fatal("expected conflict when DRM connector is claimed by KVM")
	}
	_ = mgr.hwClaims.ReleaseOwner("vm:test-vm")
	if _, err := mgr.UpdateAppHardware(context.Background(), "seat-app", HardwareBindings{
		DisplayMode: "exclusive-kms",
		Connectors:  []string{"card0-HDMI-A-1"},
	}); err != nil {
		t.Fatalf("UpdateAppHardware after release: %v", err)
	}
	sw, err := mgr.SwitchAppDisplay("seat-app", "card0-HDMI-A-1", "exclusive-kms")
	if err != nil || sw["status"] != "switched" {
		t.Fatalf("SwitchAppDisplay: %+v err=%v", sw, err)
	}

	// 2. MoveAppSlotStorage (stopped app) moves data from vol1 to vol2
	mgr.mu.Lock()
	mgr.installed["seat-app"].Status = "stopped"
	mgr.mu.Unlock()
	view, err := mgr.MoveAppSlotStorage(context.Background(), "seat-app", "data", "vol-2", vol2)
	if err != nil {
		t.Fatalf("MoveAppSlotStorage: %v", err)
	}
	if view.SlotVolumeIDs["data"] != "vol-2" {
		t.Fatalf("expected slot moved to vol-2, got %+v", view.SlotVolumeIDs)
	}
	movedData, err := os.ReadFile(filepath.Join(appSlotDir(vol2, "seat-app", "data"), "db.sqlite"))
	if err != nil || string(movedData) != "payload-v1" {
		t.Fatalf("moved payload mismatch: %q err=%v", string(movedData), err)
	}

	// 3. Pre-update snapshot & Rollback
	mgr.CreatePreUpdateSnapshot(context.Background(), "seat-app")
	mgr.mu.Lock()
	mgr.installed["seat-app"].Version = "2.0.0"
	mgr.mu.Unlock()
	rbView, err := mgr.RollbackAppUpdate(context.Background(), "seat-app")
	if err != nil || rbView.Version != "1.0.0" {
		t.Fatalf("RollbackAppUpdate: version=%s err=%v", rbView.Version, err)
	}

	// 4. Widgets list respects running + permission
	mgr.mu.Lock()
	mgr.installed["seat-app"].Status = "running"
	mgr.mu.Unlock()
	widgets := mgr.ListAppWidgets(context.Background(), false, []string{"app:seat-app:main"})
	if len(widgets) != 1 || widgets[0].Title != "Seat Status" {
		t.Fatalf("expected 1 app widget, got %+v", widgets)
	}
}
