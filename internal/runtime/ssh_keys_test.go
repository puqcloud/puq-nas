// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestEd25519PublicKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// OpenSSH wire format: string("ssh-ed25519") || string(pub)
	var wire []byte
	appendStr := func(b []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(b)))
		wire = append(wire, lenBuf[:]...)
		wire = append(wire, b...)
	}
	appendStr([]byte("ssh-ed25519"))
	appendStr(pub)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire) + " " + comment
}

func TestValidateAndManageSSHKeys(t *testing.T) {
	key1 := makeTestEd25519PublicKey(t, "dev@laptop")
	kt, clean, fp, err := ValidateSSHPublicKey(key1)
	if err != nil {
		t.Fatalf("ValidateSSHPublicKey failed: %v", err)
	}
	if kt != "ssh-ed25519" || !strings.HasPrefix(fp, "SHA256:") || !strings.HasPrefix(clean, "ssh-ed25519 ") {
		t.Fatalf("unexpected validation result: kt=%q fp=%q clean=%q", kt, fp, clean)
	}

	// Reject option-prefix injection and multiline keys.
	if _, _, _, err := ValidateSSHPublicKey(`command="/bin/sh" ` + key1); err == nil {
		t.Fatal("expected option prefix injection to be rejected")
	}
	if _, _, _, err := ValidateSSHPublicKey(key1 + "\n" + key1); err == nil {
		t.Fatal("expected multiline key to be rejected")
	}

	mgr, _ := newUnlockedIdentityTestManager(t)
	mgr.sshAuthKeysDir = filepath.Join(t.TempDir(), "authorized_keys")

	rec, err := mgr.AddSSHKey("root", "Dev Laptop", key1, "admin")
	if err != nil {
		t.Fatalf("AddSSHKey failed: %v", err)
	}
	// Duplicate fingerprint must be rejected.
	if _, err := mgr.AddSSHKey("root", "Dup", key1, "admin"); err == nil {
		t.Fatal("expected duplicate SSH key to be rejected")
	}

	authFile := filepath.Join(mgr.sshAuthKeysDir, "root")
	raw, err := os.ReadFile(authFile)
	if err != nil || !strings.Contains(string(raw), "ssh-ed25519 ") {
		t.Fatalf("expected materialized authorized_keys file, got err=%v content=%q", err, string(raw))
	}

	if _, err := mgr.DeleteSSHKey("root", rec.ID); err != nil {
		t.Fatalf("DeleteSSHKey failed: %v", err)
	}
	if _, err := os.Stat(authFile); !os.IsNotExist(err) {
		t.Fatalf("expected authorized_keys file removed after deleting last key")
	}
}

func TestRenderSSHConfigWithRootAndKeyOnly(t *testing.T) {
	cfg := defaultTerminalSNMPConfig("puq-nas")
	cfg.RootSSHKeyLogin = true
	cfg.SSHDisablePasswordAuth = true

	// Without root keys, PermitRootLogin must remain 'no' even if RootSSHKeyLogin=true.
	noKeys := RenderSSHConfigWithRoot(cfg, []string{"admin"}, false)
	if !strings.Contains(noKeys, "PermitRootLogin no") || strings.Contains(noKeys, "AllowUsers admin root") {
		t.Fatalf("expected PermitRootLogin no when root has no keys:\n%s", noKeys)
	}
	if !strings.Contains(noKeys, "PasswordAuthentication no") || !strings.Contains(noKeys, "AuthorizedKeysFile /run/puqnas/ssh/authorized_keys/%u") {
		t.Fatalf("expected key-only and AuthorizedKeysFile directives:\n%s", noKeys)
	}

	// With root keys + RootSSHKeyLogin=true, PermitRootLogin prohibit-password and root in AllowUsers.
	withKeys := RenderSSHConfigWithRoot(cfg, []string{"admin"}, true)
	if !strings.Contains(withKeys, "PermitRootLogin prohibit-password") || !strings.Contains(withKeys, "AllowUsers admin root") {
		t.Fatalf("expected PermitRootLogin prohibit-password and root in AllowUsers:\n%s", withKeys)
	}
}
