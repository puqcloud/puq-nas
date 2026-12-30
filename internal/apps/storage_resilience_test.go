// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCMAndAppStorageResilienceIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mgr := NewManager("", "", filepath.Join(tmp, "run"), filepath.Join(tmp, "seeds"), "")
	mgr.cmLoaded = true
	mgr.installed = make(map[string]*InstalledApp)
	mgr.cmProjects = make(map[string]*CMProject)
	mgr.cmVDisks = make(map[string]*CMQuotaVolume)
	mgr.cmStorages = make(map[string]*CMStoragePool)
	mgr.cmStorageSecrets = make(map[string]string)

	// Configure 2 managed pools: cm-default on dead voldead123, cm-nfs on missing local dir,
	// plus projects on both dead and non-existent volumes.
	deadProjDir := filepath.Join("/mnt/volumes/voldead123/@puq-docker-user/projects/p-dead")
	mgr.cmStorages["cm-default"] = &CMStoragePool{
		ID:       "cm-default",
		Name:     "Default Container Storage",
		Type:     "local",
		Enabled:  true,
		Path:     "/mnt/volumes/voldead123/@puq-docker-user",
		VolumeID: "voldead123",
	}
	mgr.cmProjects["p-dead"] = &CMProject{
		ID:          "p-dead",
		Name:        "dead-proj",
		StorageID:   "cm-default",
		VolumeID:    "voldead123",
		Path:        deadProjDir,
		ComposeFile: filepath.Join(deadProjDir, "compose.yaml"),
	}

	// 1. Project on unmounted /mnt/volumes/voldead123 MUST be marked storage_broken and block Up/Start.
	projects := mgr.buildUserProjectsFromContainers(nil)
	if len(projects) != 1 || !projects[0].StorageBroken || projects[0].Status != "storage_error" {
		t.Fatalf("expected dead-proj to have StorageBroken=true and status=storage_error, got %+v", projects)
	}
	if err := mgr.RunProjectComposeAction(ctx, "p-dead", "up", "admin", nil); err == nil || !strings.Contains(strings.ToLower(err.Error()), "crashed") {
		t.Fatalf("expected RunProjectComposeAction(up) on dead storage to fail fast, got: %v", err)
	}
	if _, err := os.Stat(deadProjDir); !os.IsNotExist(err) {
		t.Fatalf("blocked Up must NOT create ghost directory under unmounted %s", deadProjDir)
	}

	// 2. DeleteUserProject on broken storage must succeed cleanly without failing on missing mount.
	if err := mgr.DeleteUserProject(ctx, "p-dead", true, nil, "admin"); err != nil {
		t.Fatalf("DeleteUserProject on dead storage failed: %v", err)
	}
	if len(mgr.cmProjects) != 0 {
		t.Fatalf("expected p-dead removed from vault map")
	}

	// 3. App Center: app on dead storage slot must report StorageBroken=true, Health=storage_error, and block StartApp.
	deadApp := &InstalledApp{
		ID:      "dead-app",
		Name:    "Dead App",
		Version: "1.0.0",
		Status:  "stopped",
		Manifest: AppManifest{
			ID: "dead-app",
			StorageSlots: []StorageSlotSpec{
				{ID: "data", Label: "Data", ContainerPath: "/data"},
			},
		},
		SlotVolumes: map[string]string{
			"data": "/mnt/volumes/voldead123/@puq-apps/dead-app/slots/data",
		},
		SlotVolumeIDs: map[string]string{
			"data": "voldead123",
		},
	}
	mgr.installed["dead-app"] = deadApp
	view := mgr.toPublicView(ctx, deadApp)
	if !view.StorageBroken || view.Health != "storage_error" {
		t.Fatalf("expected dead-app StorageBroken=true and Health=storage_error, got %+v", view)
	}
	if _, err := mgr.StartApp(ctx, "dead-app"); err == nil {
		t.Fatalf("expected StartApp on crashed/unmounted volume to fail fast")
	}

	// App with local temp dir (simulating healthy mounted volume) passes checkAppStorageOperational.
	healthySlot := filepath.Join(tmp, "vol-ok-slot")
	if err := os.MkdirAll(healthySlot, 0o755); err != nil {
		t.Fatal(err)
	}
	okApp := &InstalledApp{
		ID:      "ok-app",
		Name:    "OK App",
		Version: "1.0.0",
		Status:  "stopped",
		Manifest: AppManifest{
			ID: "ok-app",
			StorageSlots: []StorageSlotSpec{
				{ID: "data", Label: "Data", ContainerPath: "/data"},
			},
		},
		SlotVolumes: map[string]string{"data": healthySlot},
	}
	if err := mgr.checkAppStorageOperational(ctx, okApp); err != nil {
		t.Fatalf("expected healthy app slot to pass storage check, got %v", err)
	}

	// 4. QuiesceVolume for non-engine volume must NOT clear EngineVolumeID or set DockerLocationDetached.
	mgr.cfg.EngineVolumeID = "vol-engine-1"
	mgr.cfg.EngineMountPath = filepath.Join(tmp, "vol-engine-1")
	if err := mgr.QuiesceVolume(ctx, "voldead123", true); err != nil {
		t.Fatalf("QuiesceVolume(voldead123) failed: %v", err)
	}
	if mgr.cfg.DockerLocationDetached || mgr.cfg.EngineVolumeID != "vol-engine-1" {
		t.Fatalf("QuiesceVolume on secondary volume must NOT detach Docker Engine on vol-engine-1")
	}

	// Ensure unused json import isn't needed or verify serialization of PublicAppView.
	if raw, err := json.Marshal(view); err != nil || !strings.Contains(string(raw), `"storage_broken":true`) {
		t.Fatalf("unexpected PublicAppView JSON: %v %s", err, string(raw))
	}
}
