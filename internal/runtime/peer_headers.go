// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"net/http"
	"strconv"
	"strings"
)

// ValidatedSessionFromProxyHeaders reconstructs a ValidatedSession from trusted X-PUQ-* headers
// injected by puqnas-gateway when authenticating a local Unix SO_PEERCRED client.
func ValidatedSessionFromProxyHeaders(r *http.Request) (ValidatedSession, bool) {
	if r == nil {
		return ValidatedSession{}, false
	}
	if strings.TrimSpace(r.Header.Get("X-PUQ-Auth-Source")) != "so_peercred" {
		return ValidatedSession{}, false
	}
	username := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	if username == "" {
		return ValidatedSession{}, false
	}
	uid, _ := strconv.Atoi(strings.TrimSpace(r.Header.Get("X-PUQ-UID")))
	role := strings.TrimSpace(r.Header.Get("X-PUQ-Role"))
	isAdmin := strings.EqualFold(strings.TrimSpace(r.Header.Get("X-PUQ-Is-Admin")), "true")
	if role == "" {
		if isAdmin {
			role = "admin"
		} else {
			role = "user"
		}
	}
	var groups []string
	if rawG := strings.TrimSpace(r.Header.Get("X-PUQ-Groups")); rawG != "" {
		for _, g := range strings.Split(rawG, ",") {
			if g = strings.TrimSpace(g); g != "" {
				groups = append(groups, g)
			}
		}
	}
	var allowed []string
	eff := make(map[string]string)
	if isAdmin {
		for _, appID := range SupportedAppIDs {
			eff[appID] = AppPermAllow
			allowed = append(allowed, appID)
		}
	} else if rawA := strings.TrimSpace(r.Header.Get("X-PUQ-Allowed-Apps")); rawA != "" {
		for _, a := range strings.Split(rawA, ",") {
			if a = strings.TrimSpace(a); a != "" {
				eff[a] = AppPermAllow
				allowed = append(allowed, a)
			}
		}
	}
	return ValidatedSession{
		Authenticated:     true,
		Username:          username,
		UID:               uid,
		Role:              role,
		IsAdmin:           isAdmin,
		Groups:            groups,
		EffectiveAppPerms: eff,
		AllowedApps:       allowed,
	}, true
}
