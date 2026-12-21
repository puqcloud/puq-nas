// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectDHCPTimezone(t *testing.T) {
	dir := t.TempDir()
	tzFile := filepath.Join(dir, "dhcp_timezone")
	posixFile := filepath.Join(dir, "dhcp_tz_posix")

	_ = os.WriteFile(tzFile, []byte("Europe/Warsaw\n"), 0o644)
	_ = os.WriteFile(posixFile, []byte("EST5EDT,M3.2.0,M11.1.0\n"), 0o644)
	if got := DetectDHCPTimezone(tzFile, posixFile); got != "Europe/Warsaw" {
		t.Fatalf("expected Europe/Warsaw, got %q", got)
	}

	// Invalid IANA falls back to POSIX TZ Option 100.
	_ = os.WriteFile(tzFile, []byte("Invalid/Zone\n"), 0o644)
	if got := DetectDHCPTimezone(tzFile, posixFile); got != "America/New_York" {
		t.Fatalf("expected America/New_York, got %q", got)
	}

	// Unrecognized POSIX returns empty string.
	_ = os.WriteFile(posixFile, []byte("FOOBAR\n"), 0o644)
	if got := DetectDHCPTimezone(tzFile, posixFile); got != "" {
		t.Fatalf("expected empty string, got %q", got)
	}
}
