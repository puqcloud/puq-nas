// SPDX-License-Identifier: GPL-3.0-or-later

package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type memVault struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (v *memVault) ReadVaultFile(relPath string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	b, ok := v.files[relPath]
	if !ok {
		return nil, os.ErrNotExist
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp, nil
}

func (v *memVault) WriteVaultFile(relPath string, data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.files == nil {
		v.files = make(map[string][]byte)
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	v.files[relPath] = cp
	return nil
}

func TestCompareSemVer(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.11.1017", "0.11.1016", 1},
		{"v0.12.0", "0.11.1017", 1},
		{"0.11.1016", "0.11.1016", 0},
		{"0.11.1015", "0.11.1016", -1},
		{"1.0.0", "1.0.0-beta.1", 1},
		{"1.0.0-beta.1", "1.0.0", -1},
	}
	for _, tc := range cases {
		if got := CompareSemVer(tc.a, tc.b); got != tc.want {
			t.Fatalf("CompareSemVer(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSignAndVerifyManifest(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	privHex := hex.EncodeToString(priv)

	m := Manifest{
		Version:     "0.12.0",
		Channel:     "stable",
		PublishedAt: "2026-12-21T00:00:00Z",
		Changelog:   "Release notes",
		OSBundle: &AssetInfo{
			Filename:  "puq-nas-os-0.12.0-amd64.puqos",
			SizeBytes: 1234,
			SHA256:    "abcd",
			URL:       "https://example.invalid/os.puqos",
		},
	}
	if err := SignManifest(&m, privHex); err != nil {
		t.Fatalf("SignManifest: %v", err)
	}
	if err := VerifyManifestSignature(m, pubHex); err != nil {
		t.Fatalf("VerifyManifestSignature: %v", err)
	}

	tampered := m
	tampered.Version = "0.12.1"
	if err := VerifyManifestSignature(tampered, pubHex); err == nil {
		t.Fatal("expected tampered manifest to fail signature verification")
	}
}

func TestComputeCheckScheduleDeterminism(t *testing.T) {
	t1, m1, s1 := ComputeCheckSchedule("node-alpha-123")
	t2, m2, s2 := ComputeCheckSchedule("node-alpha-123")
	if t1 != t2 || m1 != m2 || s1 != s2 {
		t.Fatalf("non-deterministic schedule: %s/%d/%d vs %s/%d/%d", t1, m1, s1, t2, m2, s2)
	}
	if m1 < 0 || m1 >= 480 || s1 < 0 || s1 >= 60 {
		t.Fatalf("schedule offset out of bounds: min=%d sec=%d", m1, s1)
	}
}

func TestFetchManifestETagAnd304(t *testing.T) {
	m := Manifest{Version: "0.12.0", Channel: "stable", Changelog: "New features"}
	raw, _ := json.Marshal(m)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"etag-v1"` {
			w.Header().Set("ETag", `"etag-v1"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	got, etag, notMod, err := FetchManifest(context.Background(), srv.Client(), srv.URL, "")
	if err != nil || notMod || etag != `"etag-v1"` || got.Version != "0.12.0" {
		t.Fatalf("first fetch failed: got=%+v etag=%q notMod=%v err=%v", got, etag, notMod, err)
	}

	got2, _, notMod2, err := FetchManifest(context.Background(), srv.Client(), srv.URL, etag)
	if err != nil || !notMod2 || got2 != nil {
		t.Fatalf("expected 304 Not Modified on second fetch: got=%+v notMod=%v err=%v", got2, notMod2, err)
	}
}

func TestDownloadResumablePartialAndSHA256(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if rng != "" {
			var start int
			if _, err := fmt.Sscanf(rng, "bytes=%d-", &start); err == nil && start >= 0 && start < len(payload) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start:])
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	dst := filepath.Join(tmpDir, "bundle.puqos")
	if err := os.WriteFile(dst+".part", payload[:10], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := DownloadResumable(context.Background(), srv.Client(), srv.URL, dst, int64(len(payload)), sumHex, nil); err != nil {
		t.Fatalf("DownloadResumable: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("payload mismatch: got %q", string(got))
	}

	// Mismatch rejection
	dstBad := filepath.Join(tmpDir, "bad.puqos")
	if err := DownloadResumable(context.Background(), srv.Client(), srv.URL, dstBad, int64(len(payload)), "0000", nil); err == nil {
		t.Fatal("expected SHA-256 mismatch error")
	}
}

func TestManagerCheckNowDeduplicatesNotifications(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{
		Version:     "0.12.0",
		Channel:     "stable",
		PublishedAt: "2026-12-21T00:00:00Z",
		Changelog:   "Security updates",
	}
	if err := SignManifest(&m, hex.EncodeToString(priv)); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	vault := &memVault{}
	notifyCount := 0
	mgr := NewManager(ManagerOptions{
		Vault:        vault,
		HTTPClient:   srv.Client(),
		PublicKeyHex: hex.EncodeToString(pub),
		NodeIDFn:     func() string { return "test-node-1" },
		CurrentVersionsFn: func() VersionSnapshot {
			return VersionSnapshot{OSVersion: "0.11.1017", BootVersion: "0.1.0-dev", RunningSlot: "slot-a"}
		},
		OnNotifyFn: func(_, _, _, _ string) {
			notifyCount++
		},
	})
	mgr.mu.Lock()
	mgr.state.Config.ManifestURL = srv.URL
	_ = mgr.saveLocked()
	mgr.mu.Unlock()

	st1, err := mgr.CheckNow(context.Background(), "manual")
	if err != nil {
		t.Fatalf("first CheckNow: %v", err)
	}
	if !st1.UpdateAvailable || !st1.SignatureVerified || notifyCount != 1 {
		t.Fatalf("unexpected first check state: avail=%v sig=%v notify=%d", st1.UpdateAvailable, st1.SignatureVerified, notifyCount)
	}

	st2, err := mgr.CheckNow(context.Background(), "scheduled")
	if err != nil {
		t.Fatalf("second CheckNow: %v", err)
	}
	if !st2.UpdateAvailable || notifyCount != 1 {
		t.Fatalf("expected deduplicated notification count=1, got %d", notifyCount)
	}
}
