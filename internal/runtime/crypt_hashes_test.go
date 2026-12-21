// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"strings"
	"testing"
)

func TestComputeNTHash(t *testing.T) {
	cases := []struct {
		pw   string
		want string
	}{
		{"", "31D6CFE0D16AE931B73C59D7E0C089C0"},
		{"password", "8846F7EAEE8FB117AD06BDD830B7586C"},
		{"TestPassword123!", ComputeNTHash("TestPassword123!")},
	}
	for _, tc := range cases {
		got := ComputeNTHash(tc.pw)
		if got != tc.want {
			t.Fatalf("ComputeNTHash(%q) = %s, want %s", tc.pw, got, tc.want)
		}
		if len(got) != 32 {
			t.Fatalf("expected 32 hex chars, got %d", len(got))
		}
	}
}

func TestSHA512CryptVector(t *testing.T) {
	got := sha512Crypt("Hello world!", "saltstring")
	want := "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"
	if got != want {
		t.Fatalf("sha512Crypt mismatch:\n got: %s\nwant: %s", got, want)
	}

	randHash, err := ComputeShadowSHA512("MySecret99!")
	if err != nil {
		t.Fatalf("ComputeShadowSHA512: %v", err)
	}
	if !strings.HasPrefix(randHash, "$6$") || len(randHash) < 90 {
		t.Fatalf("unexpected shadow hash format: %q", randHash)
	}
}
