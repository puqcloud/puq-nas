// SPDX-License-Identifier: GPL-3.0-or-later

package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedFS embed.FS

// FS returns the embedded frontend build directory ready to serve via http.FS.
func FS() (fs.FS, error) {
	return fs.Sub(embeddedFS, "dist")
}
