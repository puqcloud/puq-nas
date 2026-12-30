// SPDX-License-Identifier: GPL-3.0-or-later

package svc

import (
	"testing"
	"time"
)

func TestSharedUnixHTTPClientReusesTransport(t *testing.T) {
	c1 := SharedUnixHTTPClient("/tmp/puqnas-test-uds-1.sock", 5*time.Second)
	c2 := SharedUnixHTTPClient("/tmp/puqnas-test-uds-1.sock", 10*time.Second)
	if c1.Transport != c2.Transport {
		t.Fatalf("expected SharedUnixHTTPClient to reuse transport for same socket path")
	}
	c3 := SharedUnixHTTPClient("/tmp/puqnas-test-uds-2.sock", 5*time.Second)
	if c1.Transport == c3.Transport {
		t.Fatalf("expected distinct transports for distinct socket paths")
	}
}
