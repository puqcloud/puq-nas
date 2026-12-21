// SPDX-License-Identifier: GPL-3.0-or-later

package installer

import (
	"crypto/x509"
	"encoding/pem"
	"regexp"
	"testing"

	"github.com/puqcloud/puq-nas/internal/bundle"
	"github.com/puqcloud/puq-nas/internal/system"
)

func TestGenerateMasterKeyAndNodeID(t *testing.T) {
	k1, err := GenerateMasterKey()
	if err != nil {
		t.Fatalf("GenerateMasterKey: %v", err)
	}
	k2, err := GenerateMasterKey()
	if err != nil {
		t.Fatalf("GenerateMasterKey: %v", err)
	}
	if k1.Passphrase == k2.Passphrase {
		t.Fatal("expected distinct random master keys")
	}
	matched, _ := regexp.MatchString(`^[0-9A-F]{8}(-[0-9A-F]{8}){7}$`, k1.Passphrase)
	if !matched {
		t.Fatalf("unexpected passphrase format: %q", k1.Passphrase)
	}
	if len(k1.KeyID) != 8 {
		t.Fatalf("expected 8-char KeyID, got %q", k1.KeyID)
	}

	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !uuidRe.MatchString(k1.NodeID) {
		t.Fatalf("expected UUIDv4 NodeID on MasterKeyInfo, got %q", k1.NodeID)
	}
	if id := GenerateNodeID(); !uuidRe.MatchString(id) {
		t.Fatalf("unexpected UUIDv4 format: %q", id)
	}

	if fn := MasterKeyFilename("puqnas_01!", k1.NodeID); fn != "puqnas-puqnas01-"+k1.NodeID+".key" {
		t.Fatalf("unexpected MasterKeyFilename: %q", fn)
	}
	if fn := MasterKeyFilename("", k1.NodeID); fn != "puqnas-puq-nas-"+k1.NodeID+".key" {
		t.Fatalf("unexpected default MasterKeyFilename: %q", fn)
	}
}

func TestPBKDF2HashAndVerify(t *testing.T) {
	encoded, err := HashPasswordPBKDF2("puq-nas")
	if err != nil {
		t.Fatalf("HashPasswordPBKDF2: %v", err)
	}
	if !VerifyPasswordPBKDF2("puq-nas", encoded) {
		t.Fatal("expected VerifyPasswordPBKDF2 to accept correct password")
	}
	if VerifyPasswordPBKDF2("wrong-password", encoded) {
		t.Fatal("expected VerifyPasswordPBKDF2 to reject incorrect password")
	}
}

func TestGenerateSelfSignedTLS(t *testing.T) {
	certPEM, keyPEM, err := GenerateSelfSignedTLS("puq-test-nas")
	if err != nil {
		t.Fatalf("GenerateSelfSignedTLS: %v", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("failed to decode certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	if cert.Subject.CommonName != "puq-test-nas" {
		t.Fatalf("unexpected CN %q", cert.Subject.CommonName)
	}
	if len(keyPEM) == 0 {
		t.Fatal("expected non-empty key PEM")
	}
}

func TestStartInstallValidation(t *testing.T) {
	mgr := NewManager()
	mgr.BootMountDir = "/mnt/boot"
	mgr.preflightFn = func() system.PreflightInfo {
		return system.PreflightInfo{
			BootVersion: "0.1.0-dev",
			Disks: []system.DiskInfo{
				{Name: "sdg", DevPath: "/dev/sdg", IsBootUSB: true, ReadOnly: true, SizeBytes: 256 * 1024 * 1024},
				{Name: "sda", DevPath: "/dev/sda", SizeBytes: 20 * 1024 * 1024 * 1024},
				{Name: "sdb", DevPath: "/dev/sdb", SizeBytes: 8 * 1024 * 1024 * 1024},
			},
		}
	}

	if _, err := mgr.GenerateKey(false); err != nil {
		t.Fatal(err)
	}
	mgr.uploadedBundle = &bundle.InspectResult{SHA256Verified: true}
	mgr.uploadedPath = "/tmp/fake.puqos"

	// Missing wipe confirmation.
	err := mgr.StartInstall(InstallRequest{
		Hostname:        "puq-nas",
		TargetDisks:     []string{"/dev/sda"},
		SourceType:      "upload",
		ConfirmWipe:     false,
		ConfirmKeySaved: true,
	})
	if err == nil {
		t.Fatal("expected error when confirm_wipe=false")
	}

	// Missing key confirmation.
	err = mgr.StartInstall(InstallRequest{
		Hostname:        "puq-nas",
		TargetDisks:     []string{"/dev/sda"},
		SourceType:      "upload",
		ConfirmWipe:     true,
		ConfirmKeySaved: false,
	})
	if err == nil {
		t.Fatal("expected error when confirm_key_saved=false")
	}

	// Targeting Boot USB disk.
	err = mgr.StartInstall(InstallRequest{
		Hostname:        "puq-nas",
		TargetDisks:     []string{"/dev/sdg"},
		SourceType:      "upload",
		ConfirmWipe:     true,
		ConfirmKeySaved: true,
	})
	if err == nil {
		t.Fatal("expected error when targeting Boot USB disk")
	}

	// Undersized disk (< 14 GiB).
	err = mgr.StartInstall(InstallRequest{
		Hostname:        "puq-nas",
		TargetDisks:     []string{"/dev/sdb"},
		SourceType:      "upload",
		ConfirmWipe:     true,
		ConfirmKeySaved: true,
	})
	if err == nil {
		t.Fatal("expected error when targeting disk < 14 GiB")
	}
}
