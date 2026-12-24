// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"runtime"
	"syscall"
)

func syncFilesystemPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	var sysSyncfs uintptr
	switch runtime.GOARCH {
	case "amd64":
		sysSyncfs = 306
	case "arm64":
		sysSyncfs = 267
	default:
		syscall.Sync()
		return nil
	}

	_, _, errno := syscall.Syscall(sysSyncfs, f.Fd(), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func fsyncDir(dirPath string) error {
	d, err := os.Open(dirPath)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
