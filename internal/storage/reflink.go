// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"os"
	"syscall"
)

// linuxFICLONE is the Linux ioctl number _IOW(0x94, 9, int) = 0x40049409 (BTRFS_IOC_CLONE / FICLONE),
// which creates an instant zero-space Copy-on-Write extent clone between two files on the same Btrfs volume.
const linuxFICLONE = 0x40049409

// TryReflinkClone attempts an atomic kernel Copy-on-Write extent clone (FICLONE) from src to dst.
// When both files reside on the same Btrfs volume (with CoW enabled), the entire file is cloned
// in sub-millisecond metadata time without copying data blocks or consuming additional disk space.
// If the filesystem or file flags (e.g. cross-volume or +C NOCOW) do not support reflink cloning,
// an error is returned and callers fall back to standard buffered I/O.
func TryReflinkClone(dst, src *os.File) error {
	if dst == nil || src == nil {
		return syscall.EINVAL
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, dst.Fd(), uintptr(linuxFICLONE), src.Fd())
	if errno != 0 {
		return errno
	}
	return nil
}
