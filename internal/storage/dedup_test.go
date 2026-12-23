// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestExecuteDirectoryDeduplicationFindsDuplicateExtentsAndSkipsSystemDirs(t *testing.T) {
	volDir := t.TempDir()
	shareA := filepath.Join(volDir, "@shares", "ISOs")
	shareB := filepath.Join(volDir, "@shares", "Backups")
	recycleDir := filepath.Join(shareA, "#recycle")
	dockerDir := filepath.Join(volDir, "@puq-docker")

	for _, d := range []string{shareA, shareB, recycleDir, dockerDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Build two exact 1 MiB (32 * 32768 = 1048576 bytes) deterministic blocks A and B + a 256 KiB tail C.
	blockA := bytes.Repeat([]byte("PUQ-NAS-DEDUP-EXTENT-A-012345678"), 32768) // 1 MiB
	blockB := bytes.Repeat([]byte("PUQ-NAS-DEDUP-EXTENT-B-89ABCDEF0"), 32768) // 1 MiB
	tailC := bytes.Repeat([]byte("PUQ-NAS-TAIL-EXTENT-C-0011223344"), 8192)   // 256 KiB

	// File 1: [A][B][C] (2.25 MiB)
	file1 := filepath.Join(shareA, "ubuntu-1.iso")
	if err := os.WriteFile(file1, append(append([]byte{}, blockA...), append(blockB, tailC...)...), 0o644); err != nil {
		t.Fatal(err)
	}
	// File 2 in another shared folder: [A][different 1 MiB][C] -> shares blockA (1 MiB) and tailC (256 KiB)!
	uniqueMid := bytes.Repeat([]byte("UNIQUE-MIDDLE-BLOCK-ZZZZZZZZZZZZ"), 32768)
	file2 := filepath.Join(shareB, "ubuntu-2-modified.iso")
	if err := os.WriteFile(file2, append(append([]byte{}, blockA...), append(uniqueMid, tailC...)...), 0o644); err != nil {
		t.Fatal(err)
	}
	// Files inside #recycle and @puq-docker must be ignored completely.
	if err := os.WriteFile(filepath.Join(recycleDir, "trashed.iso"), blockA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dockerDir, "layer.tar"), blockA, 0o644); err != nil {
		t.Fatal(err)
	}

	var calls int
	mockDedupe := func(srcPath string, srcOff uint64, dstPath string, dstOff uint64, length uint64) (uint64, error) {
		calls++
		srcBytes, err := os.ReadFile(srcPath)
		if err != nil {
			return 0, err
		}
		dstBytes, err := os.ReadFile(dstPath)
		if err != nil {
			return 0, err
		}
		if !bytes.Equal(srcBytes[srcOff:srcOff+length], dstBytes[dstOff:dstOff+length]) {
			t.Fatalf("dedupFn called on non-identical byte range: %s@%d vs %s@%d len=%d", srcPath, srcOff, dstPath, dstOff, length)
		}
		return length, nil
	}

	rep, err := executeDirectoryDeduplication(context.Background(), volDir, mockDedupe, nil)
	if err != nil {
		t.Fatalf("executeDirectoryDeduplication failed: %v", err)
	}
	if rep.FilesTotal != 2 || rep.FilesScanned != 2 {
		t.Fatalf("expected exactly 2 user files scanned (skipping #recycle & @puq-docker), got %+v", rep)
	}
	wantSaved := uint64(len(blockA) + len(tailC))
	if rep.DuplicateExtents != 2 || rep.BytesSaved != wantSaved || calls != 2 {
		t.Fatalf("expected 2 duplicate extents saving %d bytes, got extents=%d saved=%d calls=%d",
			wantSaved, rep.DuplicateExtents, rep.BytesSaved, calls)
	}
}

func TestAdaptiveDedupLimits(t *testing.T) {
	limLow, entLow := AdaptiveDedupLimits(512 << 20)
	if limLow != minDedupWorkerRAMBytes || entLow != minDedupIndexEntries {
		t.Fatalf("expected clamped min limits for 512 MiB host, got lim=%d ent=%d", limLow, entLow)
	}
	limHigh, entHigh := AdaptiveDedupLimits(64 << 30)
	if limHigh != maxDedupWorkerRAMBytes || entHigh != maxDedupIndexEntries {
		t.Fatalf("expected clamped max limits for 64 GiB host, got lim=%d ent=%d", limHigh, entHigh)
	}
}
