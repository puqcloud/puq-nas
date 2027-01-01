// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func waitFileTask(t *testing.T, m *Manager, user, id string) FileTask {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		for _, task := range m.ListFileTasks(user, false) {
			if task.ID == id && task.Status != TaskStatusRunning && task.Status != TaskStatusQueued {
				return task
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for file task %s", id)
	return FileTask{}
}

func TestFileManagerPermissionsPathTraversalUploadDownloadAndBackgroundTasks(t *testing.T) {
	volMount := t.TempDir()
	m, rt, _, _ := newTestSharedFolderManager(t, volMount)

	sfRW, err := m.CreateSharedFolder(CreateSharedFolderRequest{
		Name:              "Docs",
		VolumeID:          "vol-1",
		RecycleBinEnabled: true,
		ChecksumEnabled:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sfRO, err := m.CreateSharedFolder(CreateSharedFolderRequest{
		Name:            "ReadOnly",
		VolumeID:        "vol-1",
		ChecksumEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = rt.CreateUser(runtime.CreateUserRequest{
		Username: "bob",
		Password: "StrongVaultUser99!",
		FolderPerms: map[string]string{
			sfRW.ID: runtime.FolderPermReadWrite,
			sfRO.ID: runtime.FolderPermReadOnly,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Non-admin bob sees Docs (RW) and ReadOnly (RO).
	roots, err := m.ListAccessibleRoots("bob")
	if err != nil || len(roots) != 2 {
		t.Fatalf("unexpected bob roots (%v): %+v", err, roots)
	}

	// ReadOnly folder rejects mkdir and upload.
	if _, err := m.CreateDirectory("bob", "/ReadOnly", "blocked"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected permission denied on ReadOnly mkdir, got %v", err)
	}

	// Path traversal blocked.
	if _, _, err := m.ListDirectory("bob", "/Docs/../../etc", ""); err == nil {
		t.Fatal("expected traversal rejection")
	}

	// Create subfolder, upload nested file, and test keep_both collision.
	if _, err := m.CreateDirectory("bob", "/Docs", "sub"); err != nil {
		t.Fatalf("CreateDirectory: %v", err)
	}
	if _, err := m.SaveUploadedFile("bob", "/Docs", "sub/hello.txt", ConflictOverwrite, strings.NewReader("v1-payload"), 10); err != nil {
		t.Fatalf("SaveUploadedFile: %v", err)
	}
	entryBoth, err := m.SaveUploadedFile("bob", "/Docs", "sub/hello.txt", ConflictKeepBoth, strings.NewReader("v2-payload"), 10)
	if err != nil || entryBoth.Name != "hello (1).txt" {
		t.Fatalf("expected keep_both -> hello (1).txt, got (%+v, %v)", entryBoth, err)
	}

	// Same source and destination guard on CheckConflicts.
	if _, err := m.CheckConflicts("bob", []string{"/Docs/sub"}, "/Docs"); !errors.Is(err, ErrSameSourceDest) {
		t.Fatalf("expected ErrSameSourceDest, got %v", err)
	}

	// Streaming download for folder produces valid zip.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/storage/files/download", nil)
	if err := m.StreamDownload(rec, req, "bob", []string{"/Docs/sub"}); err != nil {
		t.Fatalf("StreamDownload zip: %v", err)
	}
	if rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("expected application/zip header, got %q", rec.Header().Get("Content-Type"))
	}
	if _, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len())); err != nil {
		t.Fatalf("invalid streamed zip: %v", err)
	}

	// Background Copy.
	if _, err := m.CreateDirectory("bob", "/Docs", "copy-dst"); err != nil {
		t.Fatal(err)
	}
	tCopy, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:        TaskKindCopy,
		Sources:     []string{"/Docs/sub"},
		Destination: "/Docs/copy-dst",
	})
	if err != nil {
		t.Fatal(err)
	}
	doneCopy := waitFileTask(t, m, "bob", tCopy.ID)
	if doneCopy.Status != TaskStatusCompleted || doneCopy.Percent != 100 {
		t.Fatalf("copy failed: %+v", doneCopy)
	}

	// Background Compress (.zip and .tar.gz).
	tZip, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:          TaskKindCompress,
		Sources:       []string{"/Docs/sub"},
		Destination:   "/Docs",
		ArchiveFormat: "zip",
		ArchiveName:   "bundle.zip",
	})
	if err != nil {
		t.Fatal(err)
	}
	doneZip := waitFileTask(t, m, "bob", tZip.ID)
	if doneZip.Status != TaskStatusCompleted {
		t.Fatalf("zip compress failed: %+v", doneZip)
	}

	tTgz, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:          TaskKindCompress,
		Sources:       []string{"/Docs/sub"},
		Destination:   "/Docs",
		ArchiveFormat: "tar.gz",
		ArchiveName:   "bundle.tar.gz",
	})
	if err != nil {
		t.Fatal(err)
	}
	if doneTgz := waitFileTask(t, m, "bob", tTgz.ID); doneTgz.Status != TaskStatusCompleted {
		t.Fatalf("tar.gz compress failed: %+v", doneTgz)
	}

	// Background Extract (.zip).
	if _, err := m.CreateDirectory("bob", "/Docs", "unzipped"); err != nil {
		t.Fatal(err)
	}
	tExt, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:        TaskKindExtract,
		Sources:     []string{"/Docs/bundle.zip"},
		Destination: "/Docs/unzipped",
	})
	if err != nil {
		t.Fatal(err)
	}
	if doneExt := waitFileTask(t, m, "bob", tExt.ID); doneExt.Status != TaskStatusCompleted {
		t.Fatalf("extract failed: %+v", doneExt)
	}
	if _, err := os.Stat(filepath.Join(sfRW.SubvolumePath, "unzipped", "sub", "hello.txt")); err != nil {
		t.Fatalf("expected extracted file: %v", err)
	}

	// ZipSlip archive rejection.
	evilZipPath := filepath.Join(sfRW.SubvolumePath, "evil.zip")
	var evilBuf bytes.Buffer
	zw := zip.NewWriter(&evilBuf)
	w, _ := zw.Create("../../escaped.txt")
	_, _ = w.Write([]byte("pwn"))
	_ = zw.Close()
	if err := os.WriteFile(evilZipPath, evilBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	tEvil, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:        TaskKindExtract,
		Sources:     []string{"/Docs/evil.zip"},
		Destination: "/Docs/unzipped",
	})
	if err != nil {
		t.Fatal(err)
	}
	if doneEvil := waitFileTask(t, m, "bob", tEvil.ID); doneEvil.Status != TaskStatusFailed || !strings.Contains(doneEvil.Error, "escapes") {
		t.Fatalf("expected ZipSlip failure, got %+v", doneEvil)
	}

	// Background Move + Delete to #recycle.
	tMove, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:        TaskKindMove,
		Sources:     []string{"/Docs/bundle.tar.gz"},
		Destination: "/Docs/unzipped",
	})
	if err != nil {
		t.Fatal(err)
	}
	if doneMove := waitFileTask(t, m, "bob", tMove.ID); doneMove.Status != TaskStatusCompleted {
		t.Fatalf("move failed: %+v", doneMove)
	}

	tDel, err := m.StartFileTask("bob", StartFileTaskRequest{
		Kind:    TaskKindDelete,
		Sources: []string{"/Docs/unzipped/bundle.tar.gz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if doneDel := waitFileTask(t, m, "bob", tDel.ID); doneDel.Status != TaskStatusCompleted {
		t.Fatalf("delete failed: %+v", doneDel)
	}
	if _, err := os.Stat(filepath.Join(sfRW.SubvolumePath, recycleDirName, "bundle.tar.gz")); err != nil {
		t.Fatalf("expected deleted file moved to #recycle: %v", err)
	}

	// Verify quota metadata in ListAccessibleRoots & GetFileProperties.
	sfQuota, err := m.CreateSharedFolder(CreateSharedFolderRequest{
		Name:        "QuotaShare",
		VolumeID:    "vol-1",
		EnableQuota: true,
		QuotaValue:  10,
		QuotaUnit:   "MB",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sfQuota.SubvolumePath, "1mb.bin"), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	m.invalidateUsageCache(sfQuota.SubvolumePath)
	roots, err = m.ListAccessibleRoots("admin")
	if err != nil {
		t.Fatal(err)
	}
	var qRoot *FileRoot
	for i := range roots {
		if roots[i].Name == "QuotaShare" {
			qRoot = &roots[i]
			break
		}
	}
	if qRoot == nil || qRoot.QuotaBytes != 10<<20 || qRoot.UsedBytes < 1<<20 || qRoot.FreeBytes == 0 || qRoot.QuotaSource != "share_quota" {
		t.Fatalf("unexpected quota root telemetry: %+v", qRoot)
	}
	qProps, err := m.GetFileProperties("admin", "/QuotaShare")
	if err != nil {
		t.Fatal(err)
	}
	if qProps.QuotaBytes != 10<<20 || qProps.QuotaUsedBytes < 1<<20 || qProps.QuotaFreeBytes == 0 {
		t.Fatalf("unexpected quota properties telemetry: %+v", qProps)
	}
}

func TestFileManagerRemoteNFSScopes(t *testing.T) {
	volMount := t.TempDir()
	m, rt, _, _ := newTestSharedFolderManager(t, volMount)

	_, err := rt.CreateUser(runtime.CreateUserRequest{
		Username: "alice",
		Password: "StrongVaultUser99!",
	})
	if err != nil {
		t.Fatal(err)
	}

	adminShareDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(adminShareDir, "secret.txt"), []byte("admin-only"), 0o644); err != nil {
		t.Fatal(err)
	}
	allRODir := t.TempDir()
	if err := os.WriteFile(filepath.Join(allRODir, "public.txt"), []byte("read-only"), 0o644); err != nil {
		t.Fatal(err)
	}
	vmmOnlyDir := t.TempDir()

	remoteCfg := []map[string]any{
		{
			"id":          "rs-admin",
			"name":        "AdminNFS",
			"type":        "nfs",
			"enabled":     true,
			"scopes":      []string{"files"},
			"file_access": "admin_rw",
			"server":      "10.0.0.10",
			"export":      "/export/admin",
			"mount_path":  adminShareDir,
		},
		{
			"id":          "rs-ro",
			"name":        "PublicRO",
			"type":        "nfs",
			"enabled":     true,
			"scopes":      []string{"files", "vmm"},
			"file_access": "all_ro",
			"server":      "10.0.0.10",
			"export":      "/export/public",
			"mount_path":  allRODir,
		},
		{
			"id":         "rs-vmm",
			"name":       "VMMOnlyNFS",
			"type":       "nfs",
			"enabled":    true,
			"scopes":     []string{"vmm"},
			"server":     "10.0.0.10",
			"export":     "/export/vmm",
			"mount_path": vmmOnlyDir,
		},
	}
	raw, _ := json.Marshal(remoteCfg)
	if err := rt.WriteVaultFile("remote-storage.json", raw); err != nil {
		t.Fatal(err)
	}

	adminRoots, err := m.ListAccessibleRoots("admin")
	if err != nil {
		t.Fatal(err)
	}
	var foundAdmin, foundRO, foundVMM bool
	for _, r := range adminRoots {
		switch r.Name {
		case "AdminNFS":
			foundAdmin = r.Kind == RootKindRemote && r.Permission == runtime.FolderPermReadWrite
		case "PublicRO":
			foundRO = r.Kind == RootKindRemote && r.Permission == runtime.FolderPermReadOnly
		case "VMMOnlyNFS":
			foundVMM = true
		}
	}
	if !foundAdmin || !foundRO || foundVMM {
		t.Fatalf("unexpected admin remote roots: foundAdmin=%v foundRO=%v foundVMM=%v roots=%+v", foundAdmin, foundRO, foundVMM, adminRoots)
	}

	aliceRoots, err := m.ListAccessibleRoots("alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range aliceRoots {
		if r.Name == "AdminNFS" {
			t.Fatalf("non-admin alice must not see admin_rw remote share")
		}
	}
	_, entries, err := m.ListDirectory("alice", "/PublicRO", "")
	if err != nil || len(entries) != 1 || entries[0].Name != "public.txt" {
		t.Fatalf("expected alice to list PublicRO, got entries=%+v err=%v", entries, err)
	}
	if _, err := m.CreateDirectory("alice", "/PublicRO", "blocked"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected read-only remote share to reject mkdir, got %v", err)
	}
}

func TestAdminVolumeRootsAdvancedMode(t *testing.T) {
	volMount := t.TempDir()
	m, _, _, _ := newTestSharedFolderManager(t, volMount)
	for _, d := range []string{
		filepath.Join(volMount, "@shares/Docs"),
		filepath.Join(volMount, "@puq-system"),
		filepath.Join(volMount, "@old-orphan"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(volMount, "@old-orphan/junk.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	// Default roots should NOT include volume_root
	defRoots, err := m.ListAccessibleRoots("admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range defRoots {
		if r.Kind == RootKindVolumeRoot {
			t.Fatalf("default ListAccessibleRoots must not include volume_root")
		}
	}

	// With includeVolumeRoots=true, admin sees /_volumes/vol-1
	advRoots, err := m.ListAccessibleRootsWithOptions("admin", true)
	if err != nil {
		t.Fatal(err)
	}
	foundVol := false
	for _, r := range advRoots {
		if r.Kind == RootKindVolumeRoot && r.VirtualPath == "/_volumes/vol-1" {
			foundVol = true
		}
	}
	if !foundVol {
		t.Fatalf("expected /_volumes/vol-1 volume_root for admin, got %+v", advRoots)
	}

	// Admin can list @ folders and inspect size via GetFileProperties
	_, ents, err := m.ListDirectory("admin", "/_volumes/vol-1", "")
	if err != nil || len(ents) < 3 {
		t.Fatalf("expected >= 3 entries in /_volumes/vol-1, got %+v err=%v", ents, err)
	}
	props, err := m.GetFileProperties("admin", "/_volumes/vol-1/@old-orphan")
	if err != nil || props.SizeBytes != 2048 {
		t.Fatalf("expected 2048 bytes for @old-orphan, got %+v err=%v", props, err)
	}

	// @puq-system root deletion is blocked
	if _, err := m.StartFileTask("admin", StartFileTaskRequest{
		Kind: TaskKindDelete, Sources: []string{"/_volumes/vol-1/@puq-system"}, Permanent: true,
	}); err == nil {
		t.Fatal("expected @puq-system deletion to be rejected")
	}

	// Admin can delete @old-orphan
	task, err := m.StartFileTask("admin", StartFileTaskRequest{
		Kind: TaskKindDelete, Sources: []string{"/_volumes/vol-1/@old-orphan"}, Permanent: true,
	})
	if err != nil {
		t.Fatalf("StartFileTask delete @old-orphan: %v", err)
	}
	waitFileTask(t, m, "admin", task.ID)
	if _, statErr := os.Stat(filepath.Join(volMount, "@old-orphan")); !os.IsNotExist(statErr) {
		t.Fatalf("expected @old-orphan to be deleted (task=%+v)", task)
	}
}
