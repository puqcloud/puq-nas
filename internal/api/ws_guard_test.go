// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestIsAllowedWebSocketOrigin(t *testing.T) {
	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{name: "empty origin allowed", host: "nas.local:3035", origin: "", want: true},
		{name: "matching https origin", host: "192.168.131.67:3035", origin: "https://192.168.131.67:3035", want: true},
		{name: "case insensitive host match", host: "PUQ-NAS.local:3035", origin: "https://puq-nas.local:3035", want: true},
		{name: "mismatched host rejected", host: "192.168.131.67:3035", origin: "https://evil.example.com", want: false},
		{name: "mismatched port rejected", host: "192.168.131.67:3035", origin: "https://192.168.131.67:9999", want: false},
		{name: "malformed origin rejected", host: "192.168.131.67:3035", origin: "://bad-url", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/api/v1/system/terminal", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := isAllowedWebSocketOrigin(req); got != tc.want {
				t.Fatalf("isAllowedWebSocketOrigin(%q vs %q) = %v, want %v", tc.origin, tc.host, got, tc.want)
			}
		})
	}
}

func TestSessionConnGuardRevocation(t *testing.T) {
	guard := newSessionConnGuard()
	var tok1Hits atomic.Int32
	var tok2Hits atomic.Int32
	var userHits atomic.Int32

	id1 := guard.Register("tok-a", "admin", func() { tok1Hits.Add(1) })
	_ = guard.Register("tok-b", "admin", func() { tok2Hits.Add(1) })
	id3 := guard.Register("tok-c", "bob", func() { userHits.Add(1) })

	guard.RevokeToken("tok-a")
	if tok1Hits.Load() != 1 {
		t.Fatalf("expected tok-a to be revoked once, got %d", tok1Hits.Load())
	}
	if tok2Hits.Load() != 0 {
		t.Fatalf("expected tok-b not to be revoked, got %d", tok2Hits.Load())
	}

	// Unregistered entry should not fire.
	guard.Unregister(id3)
	guard.RevokeUser("bob")
	if userHits.Load() != 0 {
		t.Fatalf("expected unregistered bob entry not to fire, got %d", userHits.Load())
	}

	// RevokeUser should fire remaining active connections for admin.
	guard.RevokeUser("admin")
	if tok2Hits.Load() != 1 {
		t.Fatalf("expected tok-b for admin to be revoked, got %d", tok2Hits.Load())
	}
	// id1 was already removed by RevokeToken; should not fire a second time.
	if tok1Hits.Load() != 1 {
		t.Fatalf("expected id1=%d not to fire twice, got %d", id1, tok1Hits.Load())
	}
}
