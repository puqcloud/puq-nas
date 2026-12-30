// SPDX-License-Identifier: GPL-3.0-or-later
//go:build dev

package apps

import (
	"net/url"
	"strings"
)

func (m *Manager) allowInsecureCatalogURL(u *url.URL) bool {
	m.catalogMu.RLock()
	testOverride := m.officialCatalogURL != ""
	m.catalogMu.RUnlock()
	if !testOverride {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}
