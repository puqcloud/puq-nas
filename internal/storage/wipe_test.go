// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestExecuteWipeOnTargetAllMethodsAndVerify(t *testing.T) {
	tmp := t.TempDir()
	size := uint64(256 * 1024)

	checkAllBytes := func(t *testing.T, data []byte, want byte) {
		t.Helper()
		for i, b := range data {
			if b != want {
				t.Fatalf("byte[%d] = 0x%02x, want 0x%02x", i, b, want)
			}
		}
	}

	// 1. Zero fill with verify.
	pZero := filepath.Join(tmp, "zero.img")
	if err := os.WriteFile(pZero, bytes.Repeat([]byte{0xAA}, int(size)), 0o600); err != nil {
		t.Fatal(err)
	}
	verified, err := executeWipeOnTarget(context.Background(), pZero, size, wipeMethodZero, true, nil)
	if err != nil || !verified {
		t.Fatalf("zero wipe failed: verified=%v err=%v", verified, err)
	}
	data, _ := os.ReadFile(pZero)
	checkAllBytes(t, data, 0x00)

	// 2. One fill with verify.
	pOne := filepath.Join(tmp, "one.img")
	if err := os.WriteFile(pOne, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	verified, err = executeWipeOnTarget(context.Background(), pOne, size, wipeMethodOne, true, nil)
	if err != nil || !verified {
		t.Fatalf("one wipe failed: verified=%v err=%v", verified, err)
	}
	data, _ = os.ReadFile(pOne)
	checkAllBytes(t, data, 0xFF)

	// 3. US DoD 5220.22-M 3-pass + mandatory deterministic verify.
	pDoD := filepath.Join(tmp, "dod.img")
	if err := os.WriteFile(pDoD, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	verified, err = executeWipeOnTarget(context.Background(), pDoD, size, wipeMethodDoD3Pass, false, nil)
	if err != nil || !verified {
		t.Fatalf("DoD 3-pass wipe failed: verified=%v err=%v", verified, err)
	}
	data, _ = os.ReadFile(pDoD)
	if bytes.Equal(data, make([]byte, size)) || bytes.Equal(data, bytes.Repeat([]byte{0xFF}, int(size))) {
		t.Fatalf("expected pseudo-random data after DoD pass 3")
	}

	// 4. Cancellation.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = executeWipeOnTarget(ctx, pZero, size, wipeMethodRandom, false, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
