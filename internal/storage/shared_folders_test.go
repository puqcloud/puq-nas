// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/runtime"
)

func newTestSharedFolderManager(t *testing.T, volMount string) (*Manager, *runtime.Manager, *[][]string, *[][]string) {
	t.Helper()
	rt := runtime.NewManager(t.TempDir(), "slot-a")
	hash, err := installer.HashPasswordPBKDF2("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	var vMu sync.Mutex
	memVault := map[string][]byte{}
	rt.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			vMu.Lock()
			defer vMu.Unlock()
			b, ok := memVault[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			vMu.Lock()
			defer vMu.Unlock()
			memVault[rel] = append([]byte(nil), data...)
			return nil
		},
	)

	m := NewManager(rt)
	var btrfsCalls [][]string
	var aclCalls [][]string
	m.SetTestSharedFolderHooks(
		func() ([]VolumeView, error) {
			return []VolumeView{{
				VolumeRecord:     VolumeRecord{ID: "vol-1", PoolID: "pool-1", Name: "Volume 1", MountPath: volMount, FSType: "btrfs", Encryption: "luks2"},
				Mounted:          true,
				PoolHealthStatus: "healthy",
				TotalBytes:       100 << 30,
				FreeBytes:        80 << 30,
			}}, nil
		},
		func(args []string) error {
			btrfsCalls = append(btrfsCalls, append([]string(nil), args...))
			if len(args) >= 3 && args[0] == "subvolume" && args[1] == "create" {
				return os.MkdirAll(args[2], 0o755)
			}
			if len(args) >= 3 && args[0] == "subvolume" && args[1] == "delete" {
				return os.RemoveAll(args[2])
			}
			return nil
		},
		func(args []string) error {
			aclCalls = append(aclCalls, append([]string(nil), args...))
			return nil
		},
	)
	return m, rt, &btrfsCalls, &aclCalls
}

func TestSharedFolderLifecycleQuotasRecycleACLsAndReport(t *testing.T) {
	volMount := t.TempDir()
	m, rt, btrfsCalls, aclCalls := newTestSharedFolderManager(t, volMount)

	// Guard reserved/invalid names.
	if _, err := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "homes", VolumeID: "vol-1"}); err == nil {
		t.Fatal("expected reserved name 'homes' to fail")
	}
	if _, err := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "bad/name", VolumeID: "vol-1"}); err == nil {
		t.Fatal("expected slash in name to fail")
	}

	sf, err := m.CreateSharedFolder(CreateSharedFolderRequest{
		Name:                "Projects",
		Description:         "Team projects share",
		VolumeID:            "vol-1",
		RecycleBinEnabled:   true,
		RecycleBinAdminOnly: true,
		ChecksumEnabled:     true,
		EnableCompression:   true,
		EnableQuota:         true,
		QuotaValue:          10,
		QuotaUnit:           "GB",
	})
	if err != nil {
		t.Fatalf("CreateSharedFolder: %v", err)
	}
	if sf.ID != "sf-projects" || sf.QuotaBytes != 10<<30 || sf.Compression != "zstd" {
		t.Fatalf("unexpected created shared folder: %+v", sf)
	}

	// Verify #recycle exists and write files to check usage + empty recycle.
	recycleFile := filepath.Join(sf.SubvolumePath, recycleDirName, "old.bin")
	if err := os.WriteFile(recycleFile, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	dataFile := filepath.Join(sf.SubvolumePath, "spec.txt")
	if err := os.WriteFile(dataFile, []byte("hello-puq-nas"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.invalidateUsageCache(sf.SubvolumePath)

	got, err := m.GetSharedFolder(sf.ID)
	if err != nil {
		t.Fatalf("GetSharedFolder: %v", err)
	}
	if got.SizeBytes != 2048+13 || got.RecycleSizeBytes != 2048 || len(got.UserUsage) == 0 {
		t.Fatalf("unexpected usage stats: size=%d recycle=%d uids=%+v", got.SizeBytes, got.RecycleSizeBytes, got.UserUsage)
	}

	if cleared, err := m.EmptyAllRecycleBins(); err != nil || cleared != 1 {
		t.Fatalf("EmptyAllRecycleBins = (%d, %v)", cleared, err)
	}
	if _, err := os.Stat(recycleFile); !os.IsNotExist(err) {
		t.Fatalf("expected recycleFile removed, err=%v", err)
	}
	if _, err := os.Stat(dataFile); err != nil {
		t.Fatalf("expected normal file preserved: %v", err)
	}

	// Verify per-share Btrfs compression modes (zstd -> lzo -> none) and CoW toggle explicitly pass "none" (never "").
	lzoMode := "lzo"
	updComp, err := m.UpdateSharedFolder(sf.ID, UpdateSharedFolderRequest{
		Compression: &lzoMode,
	})
	if err != nil || updComp.Compression != "lzo" || !updComp.ChecksumEnabled {
		t.Fatalf("UpdateSharedFolder compression=lzo: upd=%+v err=%v", updComp, err)
	}
	noneMode := "none"
	updNone, err := m.UpdateSharedFolder(sf.ID, UpdateSharedFolderRequest{
		Compression: &noneMode,
	})
	if err != nil || updNone.Compression != "none" || !updNone.ChecksumEnabled {
		t.Fatalf("UpdateSharedFolder compression=none: upd=%+v err=%v", updNone, err)
	}
	badMode := "brotli99"
	if _, err := m.UpdateSharedFolder(sf.ID, UpdateSharedFolderRequest{Compression: &badMode}); err == nil {
		t.Fatal("expected unsupported compression mode to return error")
	}
	sawExplicitNone := false
	for _, call := range *btrfsCalls {
		if len(call) == 5 && call[0] == "property" && call[1] == "set" && call[3] == "compression" {
			if call[4] == "" {
				t.Fatalf("btrfs property set compression must never pass empty string (falls back to mount compress=zstd:3): %+v", call)
			}
			if call[4] == "none" {
				sawExplicitNone = true
			}
		}
	}
	if !sawExplicitNone {
		t.Fatalf("expected explicit btrfs property set <subvol> compression none call, got %+v", *btrfsCalls)
	}

	// Update quota to 512 MB then disable quota.
	enQuota := true
	val := 512.0
	unit := "MB"
	upd, err := m.UpdateSharedFolder(sf.ID, UpdateSharedFolderRequest{
		EnableQuota: &enQuota,
		QuotaValue:  &val,
		QuotaUnit:   &unit,
	})
	if err != nil || upd.QuotaBytes != 512<<20 {
		t.Fatalf("UpdateSharedFolder quota: upd=%+v err=%v", upd, err)
	}

	// Create identity user + export permissions report + ACL sync.
	_, err = rt.CreateUser(runtime.CreateUserRequest{
		Username:    "alice",
		Password:    "StrongPass99",
		FolderPerms: map[string]string{sf.ID: runtime.FolderPermReadWrite},
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := m.ApplyFolderACLs(sf.ID, map[string]string{"alice": runtime.FolderPermReadWrite}, map[string]string{"users": runtime.FolderPermReadOnly}); err != nil {
		t.Fatalf("ApplyFolderACLs: %v", err)
	}
	if len(*aclCalls) != 1 || !strings.Contains((*aclCalls)[0][1], "u:alice:rwX") {
		t.Fatalf("unexpected setfacl invocation: %+v", *aclCalls)
	}

	csvBytes, err := m.ExportPermissionsReport()
	if err != nil {
		t.Fatalf("ExportPermissionsReport: %v", err)
	}
	csvText := string(csvBytes)
	if !strings.Contains(csvText, "Projects") || !strings.Contains(csvText, "alice") || !strings.Contains(csvText, runtime.FolderPermReadWrite) {
		t.Fatalf("unexpected CSV permissions report:\n%s", csvText)
	}

	// User Home hybrid quota sync.
	locData, _ := json.Marshal(StorageLocationsConfig{
		Roles:           map[string]string{RoleUserHome: "vol-1"},
		UserHomeEnabled: true,
	})
	if err := rt.WriteVaultFile(storageLocationsVaultFile, locData); err != nil {
		t.Fatal(err)
	}
	synced, homePath, err := m.SyncUserHomeSubvolume("alice", 1001, 1001, 20<<30)
	if err != nil || !synced || !strings.HasSuffix(homePath, filepath.Join("@homes", "alice")) {
		t.Fatalf("SyncUserHomeSubvolume = (%v, %q, %v)", synced, homePath, err)
	}

	// Verify btrfs subvolume create, qgroup limit, and subvolume delete flow.
	if err := m.DeleteSharedFolder(sf.ID, false); err == nil {
		t.Fatal("expected delete without confirm=true to fail")
	}
	if err := m.DeleteSharedFolder(sf.ID, true); err != nil {
		t.Fatalf("DeleteSharedFolder(confirm=true): %v", err)
	}
	if len(*btrfsCalls) < 4 {
		t.Fatalf("expected btrfs commands for create/quota/home/delete, got %+v", *btrfsCalls)
	}
}

func TestCleanRecycleBinsRetentionPolicies(t *testing.T) {
	volMount := t.TempDir()
	m, _, _, _ := newTestSharedFolderManager(t, volMount)

	sf, err := m.CreateSharedFolder(CreateSharedFolderRequest{
		Name:              "Backups",
		VolumeID:          "vol-1",
		RecycleBinEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateSharedFolder: %v", err)
	}
	rDir := filepath.Join(sf.SubvolumePath, recycleDirName)
	sub := filepath.Join(rDir, "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(sub, "old.dat")
	newFile := filepath.Join(rDir, "new.dat")
	bigFile := filepath.Join(rDir, "big.dat")
	if err := os.WriteFile(oldFile, make([]byte, 512*1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newFile, make([]byte, 256*1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bigFile, make([]byte, 1536*1024), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	oldTime := now.Add(-15 * 24 * time.Hour)
	_ = os.Chtimes(oldFile, oldTime, oldTime)
	midTime := now.Add(-2 * 24 * time.Hour)
	_ = os.Chtimes(bigFile, midTime, midTime)

	// Policy 1: older_than_days (7 days) removes only oldFile and prunes empty nested dir.
	res, err := m.CleanRecycleBins(RecycleBinCleanupRequest{
		Scope:         "selected",
		FolderIDs:     []string{sf.ID},
		Policy:        "older_than_days",
		RetentionDays: 7,
	})
	if err != nil {
		t.Fatalf("older_than_days CleanRecycleBins: %v", err)
	}
	if res.FilesDeleted != 1 {
		t.Fatalf("expected 1 deleted file, got %+v", res)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected old.dat removed, stat err=%v", err)
	}
	if _, err := os.Stat(sub); !os.IsNotExist(err) {
		t.Fatalf("expected empty nested dir pruned, stat err=%v", err)
	}

	// Policy 2: limit_size_mb (1 MiB, largest_first) removes bigFile (1.5 MiB) and keeps newFile (256 KiB).
	res2, err := m.CleanRecycleBins(RecycleBinCleanupRequest{
		Scope:     "all",
		Policy:    "limit_size_mb",
		MaxSizeMB: 1,
		SizeOrder: "largest_first",
	})
	if err != nil {
		t.Fatalf("limit_size_mb CleanRecycleBins: %v", err)
	}
	if res2.FilesDeleted != 1 {
		t.Fatalf("expected 1 large file deleted, got %+v", res2)
	}
	if _, err := os.Stat(bigFile); !os.IsNotExist(err) {
		t.Fatalf("expected big.dat deleted")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected new.dat retained, got %v", err)
	}

	// Policy 3: delete_all removes newFile.
	res3, err := m.CleanRecycleBins(RecycleBinCleanupRequest{
		Scope:  "all",
		Policy: "delete_all",
	})
	if err != nil || res3.FilesDeleted != 1 {
		t.Fatalf("delete_all CleanRecycleBins = (%+v, %v)", res3, err)
	}
}
