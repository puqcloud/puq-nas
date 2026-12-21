// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"os"
	"strings"
	"time"
	_ "time/tzdata"
)

// DetectDHCPTimezone resolves an IANA timezone name from DHCP Option 101 (tzdbstr)
// or Option 100 (POSIX tzstr) files written by udhcpc.script.
func DetectDHCPTimezone(tzFile, posixFile string) string {
	if raw, err := os.ReadFile(tzFile); err == nil {
		cand := strings.TrimSpace(string(raw))
		if cand != "" && !strings.Contains(cand, "..") {
			if _, err := time.LoadLocation(cand); err == nil {
				return cand
			}
		}
	}
	if raw, err := os.ReadFile(posixFile); err == nil {
		posix := strings.TrimSpace(string(raw))
		if mapped := mapPOSIXTZToIANA(posix); mapped != "" {
			if _, err := time.LoadLocation(mapped); err == nil {
				return mapped
			}
		}
	}
	return ""
}

func mapPOSIXTZToIANA(posix string) string {
	if posix == "" {
		return ""
	}
	upper := strings.ToUpper(strings.TrimSpace(posix))
	prefix, _, _ := strings.Cut(upper, ",")
	switch {
	case prefix == "UTC0" || prefix == "GMT0" || prefix == "UTC" || prefix == "GMT":
		return "UTC"
	case strings.HasPrefix(prefix, "CET-1CEST"):
		return "Europe/Berlin"
	case strings.HasPrefix(prefix, "EET-2EEST"):
		return "Europe/Kyiv"
	case strings.HasPrefix(prefix, "WET0WEST"):
		return "Europe/Lisbon"
	case strings.HasPrefix(prefix, "GMT0BST"):
		return "Europe/London"
	case strings.HasPrefix(prefix, "EST5EDT"):
		return "America/New_York"
	case strings.HasPrefix(prefix, "CST6CDT"):
		return "America/Chicago"
	case strings.HasPrefix(prefix, "MST7MDT"):
		return "America/Denver"
	case strings.HasPrefix(prefix, "PST8PDT"):
		return "America/Los_Angeles"
	case strings.HasPrefix(prefix, "JST-9"):
		return "Asia/Tokyo"
	case strings.HasPrefix(prefix, "AEST-10AEDT"):
		return "Australia/Sydney"
	}
	return ""
}
