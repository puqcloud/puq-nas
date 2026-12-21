// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyImage(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "boot-usb.img")

	buf := make([]byte, 16*1024*1024)
	copy(buf[gptHeaderOffset:], []byte(gptSignature))
	copy(buf[4*1024*1024:], []byte(fatLabelMarker))

	if err := os.WriteFile(img, buf, 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := verifyImage(img)
	if err != nil {
		t.Fatalf("expected valid image, got error: %v", err)
	}
	if !report.HasGPT || !report.HasPUQBootLabel {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestVerifyImageRejectsMissingGPT(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "bad.img")
	buf := make([]byte, 16*1024*1024)
	if err := os.WriteFile(img, buf, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := verifyImage(img); err == nil {
		t.Fatal("expected error for image without GPT signature")
	}
}
