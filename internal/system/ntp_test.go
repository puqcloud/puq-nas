// SPDX-License-Identifier: GPL-3.0-or-later

package system

import (
	"testing"
	"time"
)

func TestNTPServerAndQueryClient(t *testing.T) {
	srv := &NTPServer{}
	if err := srv.Start("127.0.0.1:0"); err != nil {
		t.Fatalf("NTPServer.Start: %v", err)
	}
	defer srv.Stop()

	if !srv.Running() || srv.Addr() == "" {
		t.Fatalf("expected running NTP server, running=%v addr=%q", srv.Running(), srv.Addr())
	}

	remoteTime, offset, err := QueryNTP(srv.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("QueryNTP: %v", err)
	}
	if remoteTime.IsZero() {
		t.Fatal("expected non-zero NTP timestamp")
	}
	if offset < -2*time.Second || offset > 2*time.Second {
		t.Fatalf("expected loopback offset near 0, got %v", offset)
	}

	srv.Stop()
	if srv.Running() {
		t.Fatal("expected NTPServer.Running()=false after Stop()")
	}
}

func TestNormalizeNTPAddressValidation(t *testing.T) {
	if _, err := normalizeNTPAddress("   "); err == nil {
		t.Fatal("expected error for empty NTP server")
	}
	got, err := normalizeNTPAddress("time.google.com")
	if err != nil || got != "time.google.com:123" {
		t.Fatalf("unexpected address normalization: got=%q err=%v", got, err)
	}
}
