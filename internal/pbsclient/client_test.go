// SPDX-License-Identifier: GPL-3.0-or-later

package pbsclient

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatRepositoryAndEnv(t *testing.T) {
	spec, err := FormatRepository(RepoConfig{
		Server:    "192.168.131.8:8007",
		Datastore: "1000",
		AuthID:    "root@pam",
	})
	if err != nil {
		t.Fatalf("FormatRepository: %v", err)
	}
	if spec != "root@pam@192.168.131.8:8007:1000" {
		t.Fatalf("unexpected spec %q", spec)
	}

	env := BuildEnv("secret123", "aa:bb:cc")
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "PBS_PASSWORD=secret123") || !strings.Contains(joined, "PBS_FINGERPRINT=aa:bb:cc") {
		t.Fatalf("missing PBS env vars in %q", joined)
	}
}

func TestCheckStatusEmptyDir(t *testing.T) {
	st := CheckStatus(context.Background(), "")
	if st.Installed {
		t.Fatal("expected Installed=false for empty dir")
	}
}

func TestCompareDebVersion(t *testing.T) {
	if compareDebVersion("4.2.16-2", "4.2.8-1") <= 0 {
		t.Fatal("expected 4.2.16-2 > 4.2.8-1")
	}
	if compareDebVersion("4.2.8-1", "4.2.16-2") >= 0 {
		t.Fatal("expected 4.2.8-1 < 4.2.16-2")
	}
	if compareDebVersion("4.2.16-2", "4.2.16-2") != 0 {
		t.Fatal("expected 4.2.16-2 == 4.2.16-2")
	}
	if compareDebVersion("4.2.16-3", "4.2.16-2") <= 0 {
		t.Fatal("expected 4.2.16-3 > 4.2.16-2")
	}
}

func TestResolveFallbackInstallDirFromMounts(t *testing.T) {
	mountsFile := filepath.Join(t.TempDir(), "mounts")
	content := strings.Join([]string{
		"overlay / overlay rw,relatime 0 0",
		"/dev/mapper/puq_vol1 /mnt/volumes/vol-btrfs-1 btrfs rw,relatime 0 0",
		"192.168.131.77:/export/nfs /mnt/remote/nfs-1 nfs4 rw 0 0",
	}, "\n")
	if err := os.WriteFile(mountsFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveFallbackInstallDirFromMounts(mountsFile)
	if err != nil {
		t.Fatalf("resolveFallbackInstallDirFromMounts: %v", err)
	}
	want := "/mnt/volumes/vol-btrfs-1/@puq-system/packages/pbs-client"
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}

	emptyMounts := filepath.Join(t.TempDir(), "empty_mounts")
	if err := os.WriteFile(emptyMounts, []byte("overlay / overlay rw 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveFallbackInstallDirFromMounts(emptyMounts); err == nil {
		t.Fatal("expected error when no mounted /mnt/volumes/* volume exists")
	}
}
