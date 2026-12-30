// SPDX-License-Identifier: GPL-3.0-or-later

package fsutil

import (
	"fmt"
	"syscall"
)

// CheckFreeSpace verifies dirPath has at least requiredBytes plus reservePct% (minimum 64 MiB) available.
func CheckFreeSpace(dirPath string, requiredBytes uint64, reservePct int) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dirPath, &st); err != nil || st.Bsize <= 0 {
		return err
	}
	avail := st.Bavail * uint64(st.Bsize)
	if reservePct < 0 {
		reservePct = 0
	}
	reserve := (requiredBytes * uint64(reservePct)) / 100
	const minReserve = 64 << 20
	if reserve < minReserve {
		reserve = minReserve
	}
	needed := requiredBytes + reserve
	if avail < needed {
		return fmt.Errorf("ENOSPC_PREFLIGHT: insufficient free space on %s (need %d bytes, available %d bytes)", dirPath, needed, avail)
	}
	return nil
}
