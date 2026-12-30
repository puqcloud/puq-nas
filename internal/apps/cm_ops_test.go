// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetActiveRegistryInvalidIDPreservesCurrentActive(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmRegistries = []CMRegistry{
		{ID: "reg-1", Name: "Primary", URL: "https://reg1.example.com", Active: true},
		{ID: "reg-2", Name: "Backup", URL: "https://reg2.example.com", Active: false},
	}

	if err := mgr.SetActiveRegistry("non-existent", "admin"); err == nil {
		t.Fatal("expected error for non-existent registry ID")
	}
	if !mgr.cmRegistries[0].Active || mgr.cmRegistries[1].Active {
		t.Fatalf("expected existing active registry to be preserved on invalid ID, got %+v", mgr.cmRegistries)
	}
	if err := mgr.SetActiveRegistry("reg-2", "admin"); err != nil {
		t.Fatalf("SetActiveRegistry(reg-2): %v", err)
	}
	if mgr.cmRegistries[0].Active || !mgr.cmRegistries[1].Active {
		t.Fatalf("expected reg-2 to become active, got %+v", mgr.cmRegistries)
	}
}

func TestDeleteUserProjectRefusesDeletingDirectoryWithKeptQuotaVolume(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "@puq-docker-user", "myproj")
	if err := os.MkdirAll(projDir, 0o750); err != nil {
		t.Fatal(err)
	}
	keptImg := filepath.Join(projDir, "data.img")
	if err := os.WriteFile(keptImg, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmProjects = map[string]*CMProject{
		"p1": {
			ID:          "p1",
			Name:        "myproj",
			Path:        projDir,
			ComposeFile: filepath.Join(projDir, "compose.yml"),
		},
	}
	// Quota volume kept inside projDir with no valid move target -> MoveQuotaVolume fails -> must abort deletion.
	mgr.cmVDisks = map[string]*CMQuotaVolume{
		"vd1": {
			ID:          "vd1",
			Name:        "data",
			ProjectID:   "p1",
			ProjectName: "myproj",
			ImagePath:   keptImg,
		},
	}

	err := mgr.DeleteUserProject(context.Background(), "p1", true, nil, "admin")
	if err == nil {
		t.Fatal("expected DeleteUserProject to fail when kept quota volume cannot be relocated out of projDir")
	}
	if _, statErr := os.Stat(keptImg); statErr != nil {
		t.Fatalf("kept quota volume image %s must NOT be deleted: %v", keptImg, statErr)
	}
	if !strings.Contains(err.Error(), "relocate") && !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestCMMigrationConcurrencyQueueDefaultTwo(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmSettings = CMSettings{
		DefaultLogDriver:  "json-file",
		DefaultLogMaxSize: "50m",
		DefaultLogMaxFile: "3",
	}

	st := mgr.GetCMSettings()
	if st.MaxConcurrentMigrations != 2 || st.MaxConcurrentBackups != 2 {
		t.Fatalf("expected default concurrency 2/2, got %+v", st)
	}

	// Queue 3 migration ops (default limit = 2): 2 must run concurrently while 3rd stays queued.
	started := make(chan string, 3)
	release := make(chan struct{})
	var ops []CMOperation
	for _, name := range []string{"m1", "m2", "m3"} {
		opSt, _, err := mgr.reserveOrEnqueueCMOperation(CMOperation{
			Kind:     "project_relocate",
			Title:    "Relocate " + name,
			Action:   "relocate",
			Target:   name,
			LockKeys: []string{"project:" + name},
		}, nil, false)
		if err != nil {
			t.Fatalf("reserveOrEnqueueCMOperation(%s): %v", name, err)
		}
		snap := opSt.snapshot()
		ops = append(ops, snap)
		go func(id string, s *cmOperationState) {
			mgr.runWithCMWorker(context.Background(), s, true, "Relocating...", func() (string, error) {
				started <- id
				<-release
				return "ok", nil
			})
		}(snap.ID, opSt)
	}

	// Wait for exactly 2 workers to start.
	for i := 0; i < 2; i++ {
		<-started
	}
	// Give scheduler a brief moment to verify 3rd does NOT start while 2 are active.
	select {
	case extra := <-started:
		t.Fatalf("expected max 2 concurrent migrations, but %s also started", extra)
	default:
	}
	third, ok := mgr.GetCMOperation(ops[2].ID)
	if !ok || third.Status != "queued" || third.QueuePosition != 1 {
		t.Fatalf("expected 3rd migration queued at position 1, got ok=%v op=%+v", ok, third)
	}

	// Release workers and verify 3rd runs and completes.
	close(release)
	<-started
}
