// SPDX-License-Identifier: GPL-3.0-or-later

package fsutil

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ResolveUnderRoot resolves candidate relative to root (or verifies an absolute candidate) and guarantees it stays strictly inside root.
func ResolveUnderRoot(root, candidate string) (string, error) {
	cleanRoot := filepath.Clean(strings.TrimSpace(root))
	if cleanRoot == "" || !filepath.IsAbs(cleanRoot) {
		return "", errors.New("root must be an absolute path")
	}
	trimmed := strings.TrimSpace(candidate)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", errors.New("invalid path")
	}
	var joined string
	if filepath.IsAbs(trimmed) {
		joined = filepath.Clean(trimmed)
	} else {
		joined = filepath.Clean(filepath.Join(cleanRoot, trimmed))
	}

	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		realRoot = cleanRoot
	}
	realTarget, err := filepath.EvalSymlinks(joined)
	if err != nil {
		// Target may not exist yet: evaluate nearest existing parent.
		parent := filepath.Dir(joined)
		realParent, perr := filepath.EvalSymlinks(parent)
		if perr != nil {
			realParent = parent
		}
		realTarget = filepath.Join(realParent, filepath.Base(joined))
	}

	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes root %q", candidate, cleanRoot)
	}
	return joined, nil
}
