// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	// Linux ext2/btrfs ioctl numbers on 64-bit architectures (FS_IOC_GETFLAGS / FS_IOC_SETFLAGS)
	fsIOCGetFlags = uintptr(0x80086601)
	fsIOCSetFlags = uintptr(0x40086602)
	// FS_NOCOW_FL disables Copy-on-Write on Btrfs for newly created files inside the directory (chattr +C).
	fsNOCOWFlag = uint32(0x00800000)
)

// EnsureNOCOWDir creates dirPath if needed and sets the Btrfs NOCOW attribute (FS_NOCOW_FL / chattr +C)
// so future VM qcow2/raw disk images avoid Btrfs CoW fragmentation.
func EnsureNOCOWDir(dirPath string) error {
	if err := os.MkdirAll(dirPath, 0o750); err != nil {
		return fmt.Errorf("mkdir %s: %w", dirPath, err)
	}
	f, err := os.OpenFile(dirPath, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", dirPath, err)
	}
	defer f.Close()

	var flags uint64
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIOCGetFlags, uintptr(unsafe.Pointer(&flags))); errno == 0 {
		if flags&uint64(fsNOCOWFlag) != 0 {
			return nil
		}
		flags |= uint64(fsNOCOWFlag)
		if _, _, errno2 := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIOCSetFlags, uintptr(unsafe.Pointer(&flags))); errno2 == 0 {
			return nil
		}
	}

	if out, chErr := exec.Command("chattr", "+C", dirPath).CombinedOutput(); chErr != nil {
		return fmt.Errorf("set NOCOW on %s: %w (%s)", dirPath, chErr, string(out))
	}
	return nil
}

// HasNOCOWFlag reports whether FS_NOCOW_FL (+C) is set on path.
func HasNOCOWFlag(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()

	var flags uint64
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIOCGetFlags, uintptr(unsafe.Pointer(&flags))); errno != 0 {
		return false, errno
	}
	return flags&uint64(fsNOCOWFlag) != 0, nil
}
