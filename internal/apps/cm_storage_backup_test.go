// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCMUUIDBackfillAndPoolInspectCleanup(t *testing.T) {
	root := t.TempDir()
	poolDir := filepath.Join(root, "pool-main")
	if err := ensureCMPoolLayout(poolDir); err != nil {
		t.Fatalf("ensureCMPoolLayout: %v", err)
	}
	for _, sub := range []string{"projects", "volumes", "data", "backups"} {
		if _, err := os.Stat(filepath.Join(poolDir, sub)); err != nil {
			t.Fatalf("missing pool subdir %s: %v", sub, err)
		}
	}

	legacyDir := filepath.Join(root, "@puq-docker-user", "legacy-app")
	if err := os.MkdirAll(legacyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	composePath := filepath.Join(legacyDir, "compose.yaml")
	if err := os.WriteFile(composePath, []byte("services:\n  web:\n    image: nginx:alpine\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmStorages = make(map[string]*CMStoragePool)
	mgr.cmProjects = make(map[string]*CMProject)
	mgr.cmVDisks = make(map[string]*CMQuotaVolume)
	mgr.cmBackupJobs = make(map[string]*CMBackupJob)
	mgr.cmStorages["cm-default"] = &CMStoragePool{
		ID:           "cm-default",
		Name:         "Default Container Storage",
		Type:         "local",
		IsDefault:    true,
		Enabled:      true,
		ContentTypes: []string{"projects", "volumes", "backup"},
		Path:         poolDir,
	}
	mgr.cmProjects["proj-legacy"] = &CMProject{
		ID:          "proj-legacy",
		Name:        "legacy-app",
		Path:        legacyDir,
		ComposeFile: composePath,
	}

	mgr.cmMu.Lock()
	mgr.reconcileCMUUIDsAndPoolsLocked()
	mgr.cmMu.Unlock()

	p := mgr.cmProjects["proj-legacy"]
	if p.UUID == "" {
		t.Fatal("expected UUIDv4 to be assigned on backfill")
	}
	if !p.LegacyPath {
		t.Fatal("expected LegacyPath=true for project outside <pool>/projects/<uuid>")
	}
	if _, ok := readCMProjectMetaFile(legacyDir); !ok {
		t.Fatal("expected meta.json to be written non-destructively in legacy directory")
	}

	// Create an orphan directory in <pool>/projects/orphan-uuid and verify Inspect & Cleanup.
	orphanDir := filepath.Join(poolDir, "projects", "orphan-uuid")
	if err := os.MkdirAll(orphanDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "stale.txt"), []byte("stale-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	insp, err := mgr.InspectCMStoragePool(ctx, "cm-default")
	if err != nil {
		t.Fatalf("InspectCMStoragePool: %v", err)
	}
	if len(insp.Orphans) != 1 || insp.Orphans[0].Path != orphanDir {
		t.Fatalf("expected 1 orphan at %s, got %+v", orphanDir, insp.Orphans)
	}

	removed, reclaimed, err := mgr.CleanupCMStorageOrphans(ctx, "cm-default", []string{orphanDir}, "admin")
	if err != nil {
		t.Fatalf("CleanupCMStorageOrphans: %v", err)
	}
	if removed != 1 || reclaimed == 0 {
		t.Fatalf("expected removed=1, reclaimed>0, got removed=%d reclaimed=%d", removed, reclaimed)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("expected orphan directory to be deleted")
	}
}

func TestCMOperationTargetLockConflict(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true

	op1 := CMOperation{
		ID:       "op-1",
		Kind:     "project_backup",
		Target:   "proj-1",
		Status:   "running",
		LockKeys: []string{"project:proj-1"},
	}
	st1, dup, err := mgr.reserveOrEnqueueCMOperation(op1, func() {}, false)
	if err != nil || dup || st1 == nil {
		t.Fatalf("first reserve failed: st=%v dup=%v err=%v", st1, dup, err)
	}

	op2 := CMOperation{
		ID:       "op-2",
		Kind:     "project_relocate",
		Target:   "proj-1",
		Status:   "queued",
		LockKeys: []string{"project:proj-1"},
	}
	_, _, err = mgr.reserveOrEnqueueCMOperation(op2, func() {}, false)
	if !errors.Is(err, ErrCMConflict) {
		t.Fatalf("expected ErrCMConflict on overlapping LockKeys, got %v", err)
	}

	// Non-overlapping target must succeed.
	op3 := CMOperation{
		ID:       "op-3",
		Kind:     "project_backup",
		Target:   "proj-2",
		Status:   "queued",
		LockKeys: []string{"project:proj-2"},
	}
	if _, _, err := mgr.reserveOrEnqueueCMOperation(op3, func() {}, false); err != nil {
		t.Fatalf("expected non-overlapping target to succeed, got %v", err)
	}
}

func TestCMDeletePreviewAndNetworkValidation(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "projects", "uuid-1")
	if err := os.MkdirAll(projDir, 0o750); err != nil {
		t.Fatal(err)
	}
	composeFile := filepath.Join(projDir, "compose.yaml")
	if err := os.WriteFile(composeFile, []byte("services:\n  app:\n    image: alpine:3.20\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmProjects = make(map[string]*CMProject)
	mgr.cmVDisks = make(map[string]*CMQuotaVolume)
	mgr.cmProjects["p1"] = &CMProject{
		ID:          "p1",
		UUID:        "uuid-1",
		Name:        "demo-app",
		Path:        projDir,
		ComposeFile: composeFile,
	}
	mgr.cmVDisks["vd1"] = &CMQuotaVolume{
		ID:          "vd1",
		Name:        "demo-vol",
		ProjectID:   "p1",
		ProjectName: "demo-app",
		ImagePath:   filepath.Join(root, "volumes", "vd1.img"),
		QuotaBytes:  1024 * 1024 * 100,
	}

	ctx := context.Background()
	prev, err := mgr.GetProjectDeletePreview(ctx, "p1")
	if err != nil {
		t.Fatalf("GetProjectDeletePreview: %v", err)
	}
	if len(prev.VDisks) != 1 || prev.VDisks[0].ID != "vd1" {
		t.Fatalf("expected 1 associated vdisk in preview, got %+v", prev.VDisks)
	}

	// Network validation checks
	for _, bad := range []CreateUserNetworkRequest{
		{Name: "ingress", Driver: "bridge"},
		{Name: "puqapp-internal", Driver: "bridge"},
		{Name: "host", Driver: "bridge"},
		{Name: "none", Driver: "bridge"},
		{Name: "mynet", Driver: "macvlan", ParentInterface: ""},
		{Name: "mybridge", Driver: "bridge", BridgeName: "bad bridge!"},
	} {
		if _, err := mgr.CreateUserNetwork(ctx, bad, "admin"); err == nil {
			t.Fatalf("expected CreateUserNetwork validation error for %+v", bad)
		}
	}
}

func TestCMTarZstBackupInspectRestoreAndRetention(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd binary not installed in test environment")
	}

	root := t.TempDir()
	poolDir := filepath.Join(root, "pool")
	if err := ensureCMPoolLayout(poolDir); err != nil {
		t.Fatal(err)
	}

	projUUID := newUUIDv4()
	projDir := filepath.Join(poolDir, "projects", projUUID)
	keepDir := filepath.Join(poolDir, "data", "bind-keep")
	skipDir := filepath.Join(poolDir, "data", "bind-skip")
	if err := os.MkdirAll(projDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(keepDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skipDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keepDir, "hello.txt"), []byte("hello-world"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skipDir, "cache.bin"), []byte("skip-me"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".env"), []byte("SECRET_KEY=demo123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	composeYAML := "services:\n  web:\n    image: nginx:alpine\n    volumes:\n      - " +
		keepDir + ":/data\n      - " +
		skipDir + ":/cache\n"
	composePath := filepath.Join(projDir, "compose.yaml")
	if err := os.WriteFile(composePath, []byte(composeYAML), 0o640); err != nil {
		t.Fatal(err)
	}

	proj := &CMProject{
		ID:          "p-bkp",
		UUID:        projUUID,
		Name:        "backup-demo",
		StorageID:   "cm-default",
		Path:        projDir,
		ComposeFile: composePath,
		EnvFile:     filepath.Join(projDir, ".env"),
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	vis := &CMVisualModel{
		Services: []CMVisualService{
			{
				Name:  "web",
				Image: "nginx:alpine",
				Volumes: []CMVisualMount{
					{Source: keepDir, Target: "/data", Backup: boolPtr(true)},
					{Source: skipDir, Target: "/cache", Backup: boolPtr(false)},
				},
			},
		},
	}
	if err := writeCMProjectMetaFile(proj, vis); err != nil {
		t.Fatalf("writeCMProjectMetaFile: %v", err)
	}

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmStorages = make(map[string]*CMStoragePool)
	mgr.cmProjects = make(map[string]*CMProject)
	mgr.cmVDisks = make(map[string]*CMQuotaVolume)
	mgr.cmBackupJobs = make(map[string]*CMBackupJob)
	mgr.cmStorages["cm-default"] = &CMStoragePool{
		ID:           "cm-default",
		Name:         "Default Pool",
		Type:         "local",
		IsDefault:    true,
		Enabled:      true,
		ContentTypes: []string{"projects", "volumes", "backup"},
		Path:         poolDir,
	}
	mgr.cmProjects[proj.ID] = proj

	ctx := context.Background()
	bkpRec, err := mgr.BackupUserProjectWithProgress(ctx, CMBackupRequest{
		ProjectID:       proj.ID,
		StorageID:       "cm-default",
		ConsistencyMode: "snapshot",
		Notes:           "unit-test-backup",
	}, "admin", nil)
	if err != nil {
		t.Fatalf("BackupUserProjectWithProgress: %v", err)
	}
	if bkpRec.Format != "tar.zst" || bkpRec.SizeBytes == 0 {
		t.Fatalf("unexpected backup record: %+v", bkpRec)
	}

	// Verify bind-keep and .env are inside archive while bind-skip is excluded.
	cmd := exec.Command("zstd", "-dc", bkpRec.BackupURI)
	outBytes, err := cmd.Output()
	if err != nil {
		t.Fatalf("zstd decompress: %v", err)
	}
	tr := tar.NewReader(strings.NewReader(string(outBytes)))
	foundEnv := false
	foundKeep := false
	foundSkip := false
	var tarNames []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next: %v", err)
		}
		tarNames = append(tarNames, hdr.Name)
		if hdr.Name == "project/.env" {
			foundEnv = true
		}
		if strings.Contains(hdr.Name, "hello.txt") {
			foundKeep = true
		}
		if strings.Contains(hdr.Name, "cache.bin") {
			foundSkip = true
		}
	}
	if !foundEnv || !foundKeep || foundSkip {
		t.Fatalf("archive contents mismatch: foundEnv=%v foundKeep=%v foundSkip=%v entries=%v", foundEnv, foundKeep, foundSkip, tarNames)
	}

	insp, err := mgr.InspectCMBackup(ctx, bkpRec.BackupURI)
	if err != nil {
		t.Fatalf("InspectCMBackup: %v", err)
	}
	foundExcluded := false
	for _, v := range insp.Manifest.Volumes {
		if !v.BackupIncluded && strings.Contains(v.SourcePath, "bind-skip") {
			foundExcluded = true
		}
	}
	if insp.Manifest.Project.Name != "backup-demo" || !foundExcluded {
		t.Fatalf("unexpected manifest: %+v", insp.Manifest)
	}

	// Restore as clone into same pool.
	restored, err := mgr.RestoreCMBackupWithProgress(ctx, CMRestoreRequest{
		BackupURI:       bkpRec.BackupURI,
		Mode:            "clone",
		TargetStorageID: "cm-default",
		ProjectName:     "backup-demo-clone",
	}, "admin", nil)
	if err != nil {
		t.Fatalf("RestoreCMBackupWithProgress(clone): %v", err)
	}
	if restored.Project.Name != "backup-demo-clone" || restored.Project.UUID == proj.UUID {
		t.Fatalf("expected new cloned project with distinct UUID, got %+v", restored.Project)
	}
	if _, err := os.Stat(filepath.Join(restored.Project.Path, ".env")); err != nil {
		t.Fatalf("expected restored .env in clone: %v", err)
	}

	// Retention pruning: create 2nd backup, keep_last=1 should remove the older unprotected one.
	time.Sleep(1100 * time.Millisecond)
	_, err = mgr.BackupUserProjectWithProgress(ctx, CMBackupRequest{
		ProjectID:       proj.ID,
		StorageID:       "cm-default",
		ConsistencyMode: "snapshot",
	}, "admin", nil)
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}
	mgr.applyCMBackupRetention(ctx, proj.ID, "cm-default", CMBackupRetention{KeepLast: 1}, "admin")
	left := mgr.ListCMBackups(ctx, proj.ID, "cm-default")
	if len(left) != 1 {
		t.Fatalf("expected 1 backup left after keep_last=1 retention, got %d", len(left))
	}
}

func TestMoveAndDeleteCMBackupAsyncAndStagingFilter(t *testing.T) {
	root := t.TempDir()
	poolA := filepath.Join(root, "pool-a")
	poolB := filepath.Join(root, "pool-b")
	if err := ensureCMPoolLayout(poolA); err != nil {
		t.Fatal(err)
	}
	if err := ensureCMPoolLayout(poolB); err != nil {
		t.Fatal(err)
	}

	// Create deterministic unsorted orphan & staging entries in poolA.
	if err := os.MkdirAll(filepath.Join(poolA, "projects", "zeta-orphan"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(poolA, "projects", "alpha-orphan"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(poolA, "projects", ".cm-relocate-1234.tmp"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(poolA, "backups", ".cm-move-abcd.tmp"), []byte("tmp"), 0o640); err != nil {
		t.Fatal(err)
	}
	bkpFile := filepath.Join(poolA, "backups", "demo-20261230-100000.tar.zst")
	if err := os.WriteFile(bkpFile, []byte("dummy-zst-archive"), 0o640); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.cmLoaded = true
	mgr.cmStorages = map[string]*CMStoragePool{
		"pool-a": {ID: "pool-a", Name: "Pool A", Type: "local", Enabled: true, Path: poolA, ContentTypes: []string{"projects", "volumes", "backup"}},
		"pool-b": {ID: "pool-b", Name: "Pool B", Type: "local", Enabled: true, Path: poolB, ContentTypes: []string{"projects", "volumes", "backup"}},
	}
	mgr.cmProjects = make(map[string]*CMProject)
	mgr.cmVDisks = make(map[string]*CMQuotaVolume)
	mgr.cmBackupJobs = make(map[string]*CMBackupJob)

	ctx := context.Background()
	ins, err := mgr.InspectCMStoragePool(ctx, "pool-a")
	if err != nil {
		t.Fatalf("InspectCMStoragePool: %v", err)
	}
	if len(ins.Orphans) != 4 ||
		ins.Orphans[0].Name != ".cm-move-abcd.tmp" || ins.Orphans[0].Status != "temp" ||
		ins.Orphans[1].Name != ".cm-relocate-1234.tmp" || ins.Orphans[1].Status != "temp" ||
		ins.Orphans[2].Name != "alpha-orphan" || ins.Orphans[3].Name != "zeta-orphan" {
		t.Fatalf("expected deterministic sorted orphans with temp classification, got %+v", ins.Orphans)
	}

	// Async move backup from pool-a to pool-b (delete_source=true).
	opMove, err := mgr.StartMoveCMBackupOperation(ctx, bkpFile, "pool-b", true, "admin")
	if err != nil {
		t.Fatalf("StartMoveCMBackupOperation: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := mgr.GetCMOperation(opMove.ID); ok && (cur.Status == "completed" || cur.Status == "failed") {
			if cur.Status != "completed" {
				t.Fatalf("move backup failed: %s", cur.Error)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	destFile := filepath.Join(poolB, "backups", "shared", "demo-20261230-100000.tar.zst")
	if _, err := os.Stat(destFile); err != nil {
		t.Fatalf("expected moved backup at %s: %v", destFile, err)
	}
	if _, err := os.Stat(bkpFile); !os.IsNotExist(err) {
		t.Fatalf("expected source backup removed after move, err=%v", err)
	}

	// Async delete backup from pool-b.
	opDel, err := mgr.StartDeleteCMBackupOperation(ctx, destFile, "admin")
	if err != nil {
		t.Fatalf("StartDeleteCMBackupOperation: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := mgr.GetCMOperation(opDel.ID); ok && (cur.Status == "completed" || cur.Status == "failed") {
			if cur.Status != "completed" {
				t.Fatalf("delete backup failed: %s", cur.Error)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(destFile); !os.IsNotExist(err) {
		t.Fatalf("expected deleted backup removed, err=%v", err)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestComposeOverridePreservesImageTags(t *testing.T) {
	compose := `services:
  web:
    image: app:v80.1
    ports:
      - "80:80"
    networks:
      - app_net
    volumes:
      - /old/data:/var/lib/data
networks:
  app_net:
    driver: bridge
`
	out := applyCMComposeRestoreOverrides(
		compose,
		map[string]string{"80": "8080"},
		map[string]string{"app_net": "restored_net"},
		map[string]string{"/old/data": "/mnt/vol1/new_data"},
	)
	if !strings.Contains(out, "image: app:v80.1") {
		t.Fatalf("image tag was corrupted by port override:\n%s", out)
	}
	if !strings.Contains(out, `"8080:80"`) {
		t.Fatalf("expected port 80 overridden to 8080:\n%s", out)
	}
	if !strings.Contains(out, "restored_net") {
		t.Fatalf("expected network overridden:\n%s", out)
	}
	if !strings.Contains(out, "/mnt/vol1/new_data:/var/lib/data") {
		t.Fatalf("expected volume path overridden:\n%s", out)
	}
}
