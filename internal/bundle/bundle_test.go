// SPDX-License-Identifier: GPL-3.0-or-later

package bundle

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestBundle(t *testing.T, path string, tamperHash bool, badEntryName string, minBoot string) {
	t.Helper()

	files := map[string][]byte{
		"rootfs.squashfs": []byte("fake-squashfs-payload-data"),
		"vmlinuz":         []byte("fake-kernel-image"),
		"initrd.img":      []byte("fake-initrd-archive"),
	}
	digests := make(map[string]string, len(files))
	for name, content := range files {
		sum := sha256.Sum256(content)
		digests[name] = hex.EncodeToString(sum[:])
	}
	if tamperHash {
		digests["rootfs.squashfs"] = strings.Repeat("0", 64)
	}

	manifest := Manifest{
		OSVersion:      "0.2.0",
		MinBootVersion: minBoot,
		BuildDate:      "2026-12-11T00:00:00Z",
		Arch:           "amd64",
		SHA256:         digests,
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeEntry := func(name string, data []byte) {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}

	writeEntry("manifest.json", manifestBytes)
	for name, content := range files {
		entryName := name
		if badEntryName != "" && name == "initrd.img" {
			entryName = badEntryName
		}
		writeEntry(entryName, content)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInspectAndExtractValidBundle(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "test.puqos")
	buildTestBundle(t, tarPath, false, "", "0.1.0-dev")

	res, err := InspectAndVerify(tarPath, "0.1.0-dev")
	if err != nil {
		t.Fatalf("InspectAndVerify failed: %v", err)
	}
	if !res.SHA256Verified {
		t.Fatal("expected SHA256Verified=true")
	}
	if res.Compatibility != CompatOK {
		t.Fatalf("expected compatibility=%s, got %s (%s)", CompatOK, res.Compatibility, res.CompatMessage)
	}

	slotDir := filepath.Join(dir, "slot-a")
	if err := ExtractToSlot(tarPath, slotDir); err != nil {
		t.Fatalf("ExtractToSlot failed: %v", err)
	}
	for _, fn := range requiredEntries {
		if _, err := os.Stat(filepath.Join(slotDir, fn)); err != nil {
			t.Fatalf("expected extracted file %s: %v", fn, err)
		}
	}
}

func TestInspectRejectsCorruptedSHA256(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "bad-hash.puqos")
	buildTestBundle(t, tarPath, true, "", "0.1.0")

	if _, err := InspectAndVerify(tarPath, "0.1.0"); err == nil {
		t.Fatal("expected SHA-256 mismatch error, got nil")
	}
}

func TestInspectRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "traversal.puqos")
	buildTestBundle(t, tarPath, false, "../../etc/passwd", "0.1.0")

	if _, err := InspectAndVerify(tarPath, "0.1.0"); err == nil {
		t.Fatal("expected path traversal rejection, got nil")
	}
}

func TestCheckBootCompatibility(t *testing.T) {
	cases := []struct {
		cur  string
		min  string
		want string
	}{
		{"0.1.0-dev", "0.1.0-dev", CompatOK},
		{"0.2.0", "0.1.5", CompatOK},
		{"0.1.0-dev", "0.2.0", CompatIncompatible},
		{"1.0.0", "1.0.1", CompatIncompatible},
	}

	for _, tc := range cases {
		got, _ := CheckBootCompatibility(tc.cur, tc.min)
		if got != tc.want {
			t.Fatalf("CheckBootCompatibility(%q, %q) = %q, want %q", tc.cur, tc.min, got, tc.want)
		}
	}
}

func TestDiscoverUSBBundles(t *testing.T) {
	bootDir := t.TempDir()
	imagesDir := filepath.Join(bootDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(imagesDir, "puqnas-0.2.0-amd64.puqos"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(bootDir, "puqnas-0.1.0-amd64.puqos"), []byte("bb"), 0o644)
	_ = os.WriteFile(filepath.Join(bootDir, "ignore.txt"), []byte("c"), 0o644)

	got := DiscoverUSBBundles(bootDir)
	if len(got) != 2 {
		t.Fatalf("expected 2 usb bundles, got %d", len(got))
	}
	if got[0].Name != "puqnas-0.1.0-amd64.puqos" || got[1].Name != "puqnas-0.2.0-amd64.puqos" {
		t.Fatalf("unexpected bundle list order: %+v", got)
	}
}
