// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"net"
	"testing"
)

func TestValidateExternalHTTPSURL_AntiSSRF(t *testing.T) {
	blocked := []string{
		"",
		"http://fedorapeople.org/virtio-win.iso",
		"ftp://example.com/test.iso",
		"https://localhost/test.iso",
		"https://127.0.0.1/test.iso",
		"https://192.168.1.10/test.iso",
		"https://10.0.0.5/test.iso",
		"https://172.16.0.1/test.iso",
		"https://169.254.169.254/latest/meta-data",
		"https://100.64.0.1/test.iso",
		"https://[::1]/test.iso",
		"https://[fc00::1]/test.iso",
	}
	for _, raw := range blocked {
		if _, err := validateExternalHTTPSURL(raw); err == nil {
			t.Fatalf("expected URL %q to be blocked", raw)
		}
	}

	u, err := validateExternalHTTPSURL("https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso")
	if err != nil {
		t.Fatalf("expected valid https URL, got: %v", err)
	}
	name, err := sanitizeISOFilename("", u)
	if err != nil || name != "virtio-win.iso" {
		t.Fatalf("unexpected filename %q (err=%v)", name, err)
	}
}

func TestIsBlockedDownloadIP(t *testing.T) {
	if !isBlockedDownloadIP(net.ParseIP("127.0.0.1")) {
		t.Fatal("expected loopback to be blocked")
	}
	if !isBlockedDownloadIP(net.ParseIP("169.254.169.254")) {
		t.Fatal("expected link-local metadata IP to be blocked")
	}
	if isBlockedDownloadIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("expected public IP 8.8.8.8 to be allowed")
	}
}
