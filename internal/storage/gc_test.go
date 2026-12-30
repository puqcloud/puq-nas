// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSystemGCScanAndCleanSafety(t *testing.T) {
	volDir := t.TempDir()
	vols := []VolumeRecord{
		{ID: "vol-gc-1", Name: "Volume 1", MountPath: volDir},
	}
	mgr := &Manager{}

	// 1. Seed stale artifacts (> 60m old) and fresh artifacts (< 5m old).
	stalePart := filepath.Join(volDir, "stale-download.part")
	freshPart := filepath.Join(volDir, "fresh-upload.part")
	staleMig := filepath.Join(volDir, ".puqnas-migrate-mig123")
	tempDownload := filepath.Join(volDir, "@puq-temp", "downloads", "driver.tar.zst.part")

	if err := os.MkdirAll(staleMig, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(tempDownload), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stalePart, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshPart, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleMig, "payload.bin"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tempDownload, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{stalePart, staleMig, tempDownload} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	// 2. Scan with MinAgeMinutes=60: freshPart must NOT appear, stale items MUST appear.
	rep := mgr.scanSystemGCWithVolumes(context.Background(), 60, vols)
	if rep.ItemCount != 3 {
		t.Fatalf("expected 3 stale GC items, got %d (%+v)", rep.ItemCount, rep.Items)
	}
	for _, it := range rep.Items {
		if it.Path == freshPart {
			t.Fatalf("fresh artifact %s should not be flagged for 60m GC", freshPart)
		}
		if it.LockedByActiveOp {
			t.Fatalf("expected item %s unlocked when no op active", it.Path)
		}
	}

	// 3. Simulate active location migration -> .puqnas-migrate-* must be marked LockedByActiveOp and skipped by clean.
	mgr.locMu.Lock()
	mgr.activeMigration = &LocationMigrationJob{ID: "mig123", Status: migrationStatusRunning}
	mgr.locMu.Unlock()

	minAge := 60
	cleanRep, err := mgr.runSystemGCCleanWithVolumes(context.Background(), SystemGCCleanRequest{MinAgeMinutes: &minAge}, "test", vols)
	if err != nil {
		t.Fatalf("RunSystemGCClean: %v", err)
	}
	if cleanRep.RemovedCount != 2 {
		t.Fatalf("expected 2 unlocked items removed (stalePart + tempDownload), got %d", cleanRep.RemovedCount)
	}
	if _, err := os.Stat(stalePart); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted", stalePart)
	}
	if _, err := os.Stat(tempDownload); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted", tempDownload)
	}
	if _, err := os.Stat(staleMig); err != nil {
		t.Fatalf("expected active migration dir %s to be preserved, got err=%v", staleMig, err)
	}
	if _, err := os.Stat(freshPart); err != nil {
		t.Fatalf("expected fresh artifact %s to be preserved, got err=%v", freshPart, err)
	}
}
