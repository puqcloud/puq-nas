// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createSyntheticBootImage(t *testing.T, path string) {
	t.Helper()
	const size = 16 * 1024 * 1024
	buf := make([]byte, size)
	copy(buf[gptHeaderOffset:], []byte(gptSignature))
	copy(buf[1024*1024:], []byte(fatLabelMarker))
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatalf("write synthetic boot image: %v", err)
	}
}

func TestRunVerifyAcceptsImageAndBootImgFlags(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "boot.img")
	createSyntheticBootImage(t, img)

	if err := runVerify([]string{"--image", img}); err != nil {
		t.Fatalf("runVerify --image failed: %v", err)
	}
	if err := runVerify([]string{"--boot-img", img}); err != nil {
		t.Fatalf("runVerify --boot-img failed: %v", err)
	}
}

func TestRunFlashAcceptsBootImgAndImageFlags(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.img")
	createSyntheticBootImage(t, src)

	dstA := filepath.Join(dir, "dst-a.img")
	if err := runFlash([]string{"--boot-img", src, "--target", dstA, "--yes"}); err != nil {
		t.Fatalf("runFlash --boot-img failed: %v", err)
	}
	if _, err := verifyImage(dstA); err != nil {
		t.Fatalf("verify flashed dstA: %v", err)
	}

	dstB := filepath.Join(dir, "dst-b.img")
	if err := runFlash([]string{"--image", src, "--target", dstB, "--yes"}); err != nil {
		t.Fatalf("runFlash --image alias failed: %v", err)
	}
	if _, err := verifyImage(dstB); err != nil {
		t.Fatalf("verify flashed dstB: %v", err)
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

func TestRunFlashEmitsProgressLines(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.img")
	createSyntheticBootImage(t, src)
	dst := filepath.Join(dir, "dst-progress.img")

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	flashErr := runFlash([]string{"--boot-img", src, "--target", dst, "--yes", "--progress"})
	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()

	if flashErr != nil {
		t.Fatalf("runFlash --progress failed: %v", flashErr)
	}
	if _, err := verifyImage(dst); err != nil {
		t.Fatalf("verify flashed dst: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "PROGRESS written=") || !strings.Contains(out, "percent=100 ") {
		t.Fatalf("expected PROGRESS lines ending at percent=100, got:\n%s", out)
	}
}
