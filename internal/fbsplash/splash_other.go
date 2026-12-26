// SPDX-License-Identifier: GPL-3.0-or-later
//go:build !linux

package fbsplash

import "errors"

// RenderDefault is only supported on Linux framebuffers.
func RenderDefault() error {
	return errors.New("framebuffer splash requires Linux")
}
