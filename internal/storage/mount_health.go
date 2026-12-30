// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// VolumeMountState describes the live kernel mount state of a Btrfs storage volume.
type VolumeMountState struct {
	Mounted    bool
	ReadOnly   bool
	FSType     string
	TotalBytes uint64
	UsedBytes  uint64
	FreeBytes  uint64
}

// ExtractManagedVolumeID returns the volume ID if path resides at or under /mnt/volumes/<volID>.
func ExtractManagedVolumeID(rawPath string) string {
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	const prefix = "/mnt/volumes/"
	if !strings.HasPrefix(clean, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(clean, prefix)
	if rest == "" {
		return ""
	}
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		return rest[:idx]
	}
	return rest
}

// InspectVolumeMountState checks /proc/mounts and syscall.Statfs for a volume mount point
// without acquiring storage locks or falling back to the underlying OverlayFS root directory.
func InspectVolumeMountState(mountPath string) VolumeMountState {
	clean := filepath.Clean(strings.TrimSpace(mountPath))
	if clean == "" || clean == "." || clean == "/" {
		return VolumeMountState{}
	}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return VolumeMountState{}
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if filepath.Clean(fields[1]) != clean {
			continue
		}
		fsType := fields[2]
		if strings.HasPrefix(clean, "/mnt/volumes/") && fsType != "btrfs" {
			continue
		}
		opts := strings.Split(fields[3], ",")
		readOnly := slices.Contains(opts, "ro")
		var st syscall.Statfs_t
		var tot, used, free uint64
		if err := syscall.Statfs(clean, &st); err == nil && st.Bsize > 0 {
			const stRdonly = 0x0001
			if (st.Flags & stRdonly) != 0 {
				readOnly = true
			}
			tot = st.Blocks * uint64(st.Bsize)
			free = st.Bavail * uint64(st.Bsize)
			avail := st.Bfree * uint64(st.Bsize)
			if tot >= avail {
				used = tot - avail
			}
		}
		return VolumeMountState{
			Mounted:    true,
			ReadOnly:   readOnly,
			FSType:     fsType,
			TotalBytes: tot,
			UsedBytes:  used,
			FreeBytes:  free,
		}
	}
	return VolumeMountState{}
}

// IsMountReadOnly reports whether a mounted filesystem path is read-only according to /proc/mounts or Statfs.
func IsMountReadOnly(mountPath string) bool {
	return isMountReadOnly(mountPath)
}

// IsFilesystemErrorIgnorableOnDelete reports whether an error from deleting files/subvolumes on a broken/crashed
// volume (EROFS, EIO, ENOENT) should be tolerated so stale metadata can still be cleaned up.
func IsFilesystemErrorIgnorableOnDelete(err error) bool {
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "read-only file system") ||
		strings.Contains(low, "input/output error") ||
		strings.Contains(low, "no such file or directory") ||
		strings.Contains(low, "erofs") ||
		strings.Contains(low, "eio")
}
