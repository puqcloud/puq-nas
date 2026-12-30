// SPDX-License-Identifier: GPL-3.0-or-later

package remotestorage_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
	"github.com/puqcloud/puq-nas/internal/secrets"
)

func TestParseMountInfoAndRemoteStorageRegistryContract(t *testing.T) {
	tmp := t.TempDir()
	miPath := filepath.Join(tmp, "mountinfo")
	sample := "22 1 0:21 / /mnt/puq-vms-nfs/nfs-1 rw,relatime shared:1 - nfs4 10.0.0.5:/export/vms rw,vers=4.2\n"
	if err := os.WriteFile(miPath, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := remotestorage.ParseMountInfo(miPath)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ParseMountInfo failed: len=%d err=%v", len(entries), err)
	}
	if entries[0].MountPoint != "/mnt/puq-vms-nfs/nfs-1" || entries[0].FSType != "nfs4" {
		t.Fatalf("unexpected mountinfo entry: %+v", entries[0])
	}

	sec, err := secrets.NewStore(filepath.Join(tmp, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := remotestorage.NewManager(
		filepath.Join(tmp, "remote-storage.json"),
		filepath.Join(tmp, "mnt"),
		sec,
		providers.NFSProvider{},
		providers.PBSProvider{},
	)
	if err != nil {
		t.Fatal(err)
	}

	st, err := mgr.Add(context.Background(), remotestorage.AddRequest{
		Name:      "Lab PBS",
		Type:      remotestorage.TypePBS,
		Server:    "10.0.0.10:8007",
		Datastore: "nas-backups",
		Namespace: "puq",
		AuthID:    "backup@pbs!token",
		Secret:    "top-secret-token",
	})
	if err != nil {
		t.Fatalf("mgr.Add: %v", err)
	}
	if !st.HasSecret {
		t.Fatal("expected HasSecret=true")
	}
	rawCfg, err := os.ReadFile(filepath.Join(tmp, "remote-storage.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rawCfg) == "" || (len(rawCfg) > 0 && string(rawCfg) != "" && (func() bool { return len(rawCfg) > 0 && (filepath.Base(st.ID) != "") })()) {
		if contains := string(rawCfg); len(contains) > 0 {
			for _, bad := range []string{"top-secret-token"} {
				if indexString(contains, bad) {
					t.Fatalf("secret leaked into remote-storage.json: %s", contains)
				}
			}
		}
	}
	if err := mgr.Delete(context.Background(), st.ID); err != nil {
		t.Fatalf("mgr.Delete: %v", err)
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("expected empty list after Delete")
	}
}

func TestRemoteStorageScopesUpdateAndExternalUpsert(t *testing.T) {
	tmp := t.TempDir()
	sec, err := secrets.NewStore(filepath.Join(tmp, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := remotestorage.NewManager(
		filepath.Join(tmp, "remote-storage.json"),
		filepath.Join(tmp, "mnt"),
		sec,
		providers.NFSProvider{},
		providers.PBSProvider{},
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, err := mgr.Add(ctx, remotestorage.AddRequest{
		ID:         "ds-nfs-1",
		Name:       "Shared NFS",
		Type:       remotestorage.TypeNFS,
		Server:     "127.0.0.1",
		Export:     "/export/test",
		Scopes:     []string{remotestorage.ScopeFiles},
		FileAccess: remotestorage.FileAccessAllRO,
	})
	if err != nil {
		t.Fatalf("Add NFS: %v", err)
	}
	if len(st.Scopes) != 1 || st.Scopes[0] != remotestorage.ScopeFiles {
		t.Fatalf("expected files scope, got %v", st.Scopes)
	}

	// External VMM upsert must merge ScopeVMM without clobbering ScopeFiles.
	up, changed, err := mgr.UpsertFromExternal(ctx, remotestorage.AddRequest{
		ID:              "ds-nfs-1",
		Name:            "Shared NFS Renamed",
		Type:            remotestorage.TypeNFS,
		Server:          "127.0.0.1",
		Export:          "/export/test",
		VMMContentTypes: []string{"iso", "backup"},
	}, true)
	if err != nil || !changed {
		t.Fatalf("UpsertFromExternal failed: changed=%v err=%v", changed, err)
	}
	if len(up.Scopes) != 2 || up.FileAccess != remotestorage.FileAccessAllRO {
		t.Fatalf("expected merged [files, vmm] and preserved FileAccess, got scopes=%v access=%s", up.Scopes, up.FileAccess)
	}

	// DetachScope("vmm") should keep the target alive with ScopeFiles.
	deleted, afterDetach, err := mgr.DetachScope(ctx, "ds-nfs-1", remotestorage.ScopeVMM)
	if err != nil || deleted {
		t.Fatalf("expected non-deleting DetachScope, deleted=%v err=%v", deleted, err)
	}
	if len(afterDetach.Scopes) != 1 || afterDetach.Scopes[0] != remotestorage.ScopeFiles {
		t.Fatalf("expected remaining files scope, got %v", afterDetach.Scopes)
	}

	// Update should update name & scopes cleanly.
	updated, err := mgr.Update(ctx, "ds-nfs-1", remotestorage.AddRequest{
		Name:       "Shared NFS Final",
		Server:     "127.0.0.1",
		Export:     "/export/test",
		Scopes:     []string{remotestorage.ScopeFiles, remotestorage.ScopeBackup},
		FileAccess: remotestorage.FileAccessAdminRW,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Name != "Shared NFS Final" || len(updated.Scopes) != 2 {
		t.Fatalf("unexpected updated status: %+v", updated)
	}
}

func TestNormalizeCMContentTypesAndScopeContainers(t *testing.T) {
	if got := remotestorage.NormalizeCMContentTypes(remotestorage.TypePBS, []string{"projects", "volumes", "backup"}); len(got) != 1 || got[0] != "backup" {
		t.Fatalf("PBS CM content types must normalize to [backup], got %v", got)
	}
	if got := remotestorage.NormalizeCMContentTypes(remotestorage.TypeNFS, nil); len(got) != 3 {
		t.Fatalf("NFS default CM content types expected 3 entries, got %v", got)
	}
	if got := remotestorage.NormalizeCMContentTypes(remotestorage.TypeNFS, []string{"backup", "projects", "invalid", "projects"}); len(got) != 2 || got[0] != "backup" || got[1] != "projects" {
		t.Fatalf("unexpected NFS CM content types normalization: %v", got)
	}

	tmp := t.TempDir()
	sec, err := secrets.NewStore(filepath.Join(tmp, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := remotestorage.NewManager(
		filepath.Join(tmp, "remote-storage.json"),
		filepath.Join(tmp, "mnt"),
		sec,
		providers.NFSProvider{},
		providers.PBSProvider{},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, changed, err := mgr.UpsertFromExternal(ctx, remotestorage.AddRequest{
		ID:             "ds-cm-1",
		Name:           "CM NFS",
		Type:           remotestorage.TypeNFS,
		Server:         "127.0.0.1",
		Export:         "/export/cm",
		Scopes:         []string{remotestorage.ScopeContainers},
		CMContentTypes: []string{"projects", "backup"},
	}, true)
	if err != nil || !changed {
		t.Fatalf("UpsertFromExternal containers failed: changed=%v err=%v", changed, err)
	}
	if len(st.Scopes) != 1 || st.Scopes[0] != remotestorage.ScopeContainers {
		t.Fatalf("expected containers scope, got %v", st.Scopes)
	}
	if len(st.CMContentTypes) != 2 {
		t.Fatalf("expected 2 CMContentTypes, got %v", st.CMContentTypes)
	}
	deleted, _, err := mgr.DetachScope(ctx, "ds-cm-1", remotestorage.ScopeContainers)
	if err != nil || !deleted {
		t.Fatalf("expected DetachScope to delete single-scope target: deleted=%v err=%v", deleted, err)
	}
}

func indexString(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

type stubNFSTimeoutProvider struct {
	usage remotestorage.Usage
}

func (s *stubNFSTimeoutProvider) Type() remotestorage.Type { return remotestorage.TypeNFS }
func (s *stubNFSTimeoutProvider) TestConnection(context.Context, remotestorage.Config, string) (remotestorage.Usage, error) {
	return s.usage, nil
}
func (s *stubNFSTimeoutProvider) Mount(context.Context, remotestorage.Config) error   { return nil }
func (s *stubNFSTimeoutProvider) Unmount(context.Context, remotestorage.Config) error { return nil }
func (s *stubNFSTimeoutProvider) Usage(context.Context, remotestorage.Config, string) (remotestorage.Usage, error) {
	return s.usage, nil
}

func TestRefreshOne_PreservesMountedNFSOnStatfsTimeout(t *testing.T) {
	prov := &stubNFSTimeoutProvider{
		usage: remotestorage.Usage{
			Online:     true,
			Mounted:    true,
			TotalBytes: 4000,
			UsedBytes:  1500,
			FreeBytes:  2500,
		},
	}
	mgr, err := remotestorage.NewManager(t.TempDir()+"/rs.json", t.TempDir(), nil, prov)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := mgr.Add(ctx, remotestorage.AddRequest{
		ID:        "nfs-1",
		Name:      "NFS",
		Type:      remotestorage.TypeNFS,
		Server:    "192.168.131.77",
		Export:    "/export/nfs",
		MountPath: t.TempDir(),
	})
	if err != nil || !st.Online || st.TotalBytes != 4000 {
		t.Fatalf("expected initial online=true total=4000, got st=%+v err=%v", st, err)
	}

	// Simulate transient statfs timeout while NFS mount remains active.
	prov.usage = remotestorage.Usage{
		Online:  false,
		Mounted: true,
		Error:   "NFS statfs timed out",
	}
	mgr.RefreshOne(ctx, "nfs-1")
	after, ok := mgr.Get("nfs-1")
	if !ok || !after.Online || !after.Mounted || after.TotalBytes != 4000 || after.Error != "" {
		t.Fatalf("expected stale-while-revalidate to preserve online=true and capacity on statfs timeout, got %+v", after)
	}
}
