// SPDX-License-Identifier: GPL-3.0-or-later
//go:build !dev

package apps

import (
	"net"
	"net/url"
	"strings"
	"testing"
)

func (m *Manager) allowInsecureCatalogURL(u *url.URL) bool {
	if !testing.Testing() && m.catalogHTTP == nil {
		return false
	}
	if u == nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
