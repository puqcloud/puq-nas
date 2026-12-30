// SPDX-License-Identifier: GPL-3.0-or-later

package remotestorage

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// MountEntry represents one parsed line from /proc/self/mountinfo.
type MountEntry struct {
	MountPoint string
	FSType     string
	Source     string
	Options    string
}

// ParseMountInfo reads /proc/self/mountinfo (or an explicit path in tests) and returns active mounts.
func ParseMountInfo(procPath string) ([]MountEntry, error) {
	if procPath == "" {
		procPath = "/proc/self/mountinfo"
	}
	f, err := os.Open(procPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []MountEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		sepIdx := strings.Index(line, " - ")
		if sepIdx < 0 {
			continue
		}
		left := strings.Fields(line[:sepIdx])
		right := strings.Fields(line[sepIdx+3:])
		if len(left) < 6 || len(right) < 3 {
			continue
		}
		out = append(out, MountEntry{
			MountPoint: unescapeMountField(left[4]),
			Options:    left[5],
			FSType:     right[0],
			Source:     unescapeMountField(right[1]),
		})
	}
	return out, sc.Err()
}

// IsMountPoint reports whether targetPath is currently an active mountpoint in /proc/self/mountinfo.
func IsMountPoint(targetPath string) (MountEntry, bool) {
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" || clean == "." {
		return MountEntry{}, false
	}
	entries, err := ParseMountInfo("")
	if err != nil {
		return MountEntry{}, false
	}
	for _, e := range entries {
		if filepath.Clean(e.MountPoint) == clean {
			return e, true
		}
	}
	return MountEntry{}, false
}

func unescapeMountField(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}
