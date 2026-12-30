// SPDX-License-Identifier: GPL-3.0-or-later

package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveUnderRootAndAtomicWrite(t *testing.T) {
	root := t.TempDir()
	okPath, err := ResolveUnderRoot(root, "sub/file.txt")
	if err != nil || okPath != filepath.Join(root, "sub", "file.txt") {
		t.Fatalf("ResolveUnderRoot valid failed: %q err=%v", okPath, err)
	}
	if _, err := ResolveUnderRoot(root, "../escape"); err == nil {
		t.Fatal("expected traversal error")
	}
	outside := t.TempDir()
	link := filepath.Join(root, "sym")
	if err := os.Symlink(outside, link); err == nil {
		if _, err := ResolveUnderRoot(root, "sym/secret"); err == nil {
			t.Fatal("expected symlink escape error")
		}
	}

	target := filepath.Join(root, "cfg.json")
	if err := WriteFileAtomic(target, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("unexpected file contents: %q err=%v", string(got), err)
	}
}

func FuzzResolveUnderRoot(f *testing.F) {
	root := f.TempDir()
	for _, seed := range []string{"a/b", "../x", "/etc/passwd", "a/../../b", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, cand string) {
		res, err := ResolveUnderRoot(root, cand)
		if err == nil {
			rel, rerr := filepath.Rel(root, res)
			if rerr != nil || rel == ".." || (len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator)) {
				t.Fatalf("escaped root: cand=%q res=%q", cand, res)
			}
		}
	})
}
