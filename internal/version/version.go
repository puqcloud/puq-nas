// SPDX-License-Identifier: GPL-3.0-or-later

package version

// Build-time variables populated via -ldflags.
var (
	OSVersion      = "0.1.0-dev"
	BootVersion    = "0.1.0-dev"
	MinBootVersion = "0.1.0-dev"
	Commit         = "unknown"
	BuildDate      = "unknown"
)

// Info describes the current OS and Boot USB version metadata.
type Info struct {
	OSVersion      string `json:"os_version"`
	BootVersion    string `json:"boot_version"`
	MinBootVersion string `json:"min_boot_version"`
	Commit         string `json:"commit"`
	BuildDate      string `json:"build_date"`
}

// Current returns the populated version metadata for this binary.
func Current() Info {
	return Info{
		OSVersion:      OSVersion,
		BootVersion:    BootVersion,
		MinBootVersion: MinBootVersion,
		Commit:         Commit,
		BuildDate:      BuildDate,
	}
}
