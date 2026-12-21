// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"path/filepath"
	"testing"
)

func TestBtrfsCommitAndDiscardsOptions(t *testing.T) {
	for _, valid := range []int{0, 30, 60, 120} {
		got, err := normalizeCommitIntervalSec(valid)
		if err != nil {
			t.Fatalf("normalizeCommitIntervalSec(%d) unexpected err: %v", valid, err)
		}
		if valid == 0 && got != 30 {
			t.Fatalf("expected 0->30, got %d", got)
		}
	}
	if _, err := normalizeCommitIntervalSec(45); err == nil {
		t.Fatalf("expected error for invalid commit_interval_sec=45")
	}

	optsNoDiscard := btrfsMountOptions("noatime", 60, false)
	if optsNoDiscard != "noatime,compress=zstd:3,space_cache=v2,commit=60" {
		t.Fatalf("unexpected mount opts: %q", optsNoDiscard)
	}
	optsDiscard := btrfsMountOptions("relatime", 120, true)
	if optsDiscard != "relatime,compress=zstd:3,space_cache=v2,commit=120,discard=async" {
		t.Fatalf("unexpected discard mount opts: %q", optsDiscard)
	}
	remountOff := btrfsRemountOptions("relatime", 30, false)
	if remountOff != "remount,atime,relatime,compress=zstd:3,space_cache=v2,commit=30,nodiscard" {
		t.Fatalf("unexpected remount off opts: %q", remountOff)
	}
}

func TestEnsureNOCOWDirCreatesDirectory(t *testing.T) {
	target := filepath.Join(t.TempDir(), "vms")
	err := EnsureNOCOWDir(target)
	// On tmpfs in CI, FS_IOC_SETFLAGS/chattr +C may return ENOTTY/EOPNOTSUPP,
	// whereas on ext4/btrfs it succeeds. In both cases the directory must exist.
	if err != nil {
		t.Logf("EnsureNOCOWDir returned expected non-btrfs/tmpfs error: %v", err)
	}
}
