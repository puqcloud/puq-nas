// SPDX-License-Identifier: GPL-3.0-or-later

package update

import (
	"bytes"
	"compress/gzip"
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
	"strings"
	"sync"
	"testing"
	"time"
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

func TestBootUSBStatusComputation(t *testing.T) {
	cases := []struct {
		name           string
		vers           VersionSnapshot
		latestBoot     string
		wantStatus     string
		wantUpdate     bool
		wantCurrent    string
		wantMinRequire string
	}{
		{
			name:        "no-boot-usb",
			vers:        VersionSnapshot{OSVersion: "0.13.0", BootVersion: "0.1.0", BootUSBVersion: "0.1.0", BootUSBPresent: false},
			latestBoot:  "0.2.0",
			wantStatus:  "no_boot_usb",
			wantUpdate:  true,
			wantCurrent: "0.1.0",
		},
		{
			name:        "read-only",
			vers:        VersionSnapshot{OSVersion: "0.13.0", BootUSBVersion: "0.1.0", BootUSBPresent: true, BootUSBReadOnly: true},
			latestBoot:  "0.2.0",
			wantStatus:  "read_only",
			wantUpdate:  true,
			wantCurrent: "0.1.0",
		},
		{
			name:        "update-available",
			vers:        VersionSnapshot{OSVersion: "0.13.0", BootUSBVersion: "0.1.0", BootUSBPresent: true},
			latestBoot:  "0.2.0",
			wantStatus:  "update_available",
			wantUpdate:  true,
			wantCurrent: "0.1.0",
		},
		{
			name:           "up-to-date",
			vers:           VersionSnapshot{OSVersion: "0.13.0", BootUSBVersion: "0.2.0", BootUSBPresent: true, MinBootVersion: "0.1.0"},
			latestBoot:     "0.2.0",
			wantStatus:     "up_to_date",
			wantUpdate:     false,
			wantCurrent:    "0.2.0",
			wantMinRequire: "0.1.0",
		},
		{
			name:           "update-required-by-os",
			vers:           VersionSnapshot{OSVersion: "0.13.0", BootUSBVersion: "0.1.0", BootUSBPresent: true, MinBootVersion: "0.3.0"},
			latestBoot:     "0.2.0",
			wantStatus:     "update_required",
			wantUpdate:     true,
			wantCurrent:    "0.1.0",
			wantMinRequire: "0.3.0",
		},
		{
			name:        "prefers-boot-json-version",
			vers:        VersionSnapshot{OSVersion: "0.13.0", BootVersion: "0.9.0", BootUSBVersion: "0.1.0", BootUSBPresent: true},
			latestBoot:  "0.2.0",
			wantStatus:  "update_available",
			wantUpdate:  true,
			wantCurrent: "0.1.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vers := tc.vers
			mgr := NewManager(ManagerOptions{
				Vault:             &memVault{},
				CurrentVersionsFn: func() VersionSnapshot { return vers },
				NodeIDFn:          func() string { return "node-test" },
			})
			mgr.mu.Lock()
			_ = mgr.loadLocked()
			mgr.state.Latest = &Manifest{
				Version: "0.13.0",
				Channel: "stable",
				BootUSB: &AssetInfo{Version: tc.latestBoot, Filename: "boot.img", SizeBytes: 100, SHA256: "abc", URL: "https://example.invalid/boot.img"},
			}
			st := mgr.buildStatusLocked()
			mgr.mu.Unlock()
			if st.BootUSBStatus != tc.wantStatus {
				t.Fatalf("BootUSBStatus = %q, want %q", st.BootUSBStatus, tc.wantStatus)
			}
			if st.BootUSBUpdateAvailable != tc.wantUpdate {
				t.Fatalf("BootUSBUpdateAvailable = %v, want %v", st.BootUSBUpdateAvailable, tc.wantUpdate)
			}
			if st.BootUSBCurrentVersion != tc.wantCurrent || st.CurrentBootVersion != tc.wantCurrent {
				t.Fatalf("current boot versions = (%q, %q), want %q", st.BootUSBCurrentVersion, st.CurrentBootVersion, tc.wantCurrent)
			}
			if st.BootUSBMinRequired != tc.wantMinRequire {
				t.Fatalf("BootUSBMinRequired = %q, want %q", st.BootUSBMinRequired, tc.wantMinRequire)
			}
		})
	}
}

func TestBootUSBNotificationDeduplicated(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{
		Version:     "0.14.0",
		Channel:     "stable",
		PublishedAt: "2026-12-23T00:00:00Z",
		Changelog:   "Release with new Boot USB",
		BootUSB: &AssetInfo{
			Version:   "0.2.0",
			Filename:  "boot-usb-0.2.0.img.gz",
			SizeBytes: 2048,
			SHA256:    "deadbeef",
			URL:       "https://example.invalid/boot-usb.img.gz",
		},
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

	var titles []string
	mgr := NewManager(ManagerOptions{
		Vault:        &memVault{},
		HTTPClient:   srv.Client(),
		PublicKeyHex: hex.EncodeToString(pub),
		NodeIDFn:     func() string { return "node-test" },
		CurrentVersionsFn: func() VersionSnapshot {
			return VersionSnapshot{
				OSVersion:      "0.13.0",
				BootVersion:    "0.1.0",
				BootUSBVersion: "0.1.0",
				BootUSBPresent: true,
			}
		},
		OnNotifyFn: func(_, title, _, _ string) {
			titles = append(titles, title)
		},
	})
	mgr.mu.Lock()
	_ = mgr.loadLocked()
	mgr.state.Config.ManifestURL = srv.URL
	_ = mgr.saveLocked()
	mgr.mu.Unlock()

	st, err := mgr.CheckNow(context.Background(), "manual")
	if err != nil {
		t.Fatalf("CheckNow: %v", err)
	}
	if st.BootUSBStatus != "update_available" || !st.BootUSBUpdateAvailable || len(titles) != 2 {
		t.Fatalf("expected OS + Boot USB notifications, status=%q titles=%v", st.BootUSBStatus, titles)
	}
	if _, err := mgr.CheckNow(context.Background(), "scheduled"); err != nil {
		t.Fatalf("second CheckNow: %v", err)
	}
	if len(titles) != 2 {
		t.Fatalf("expected deduplicated notifications, got %v", titles)
	}
}

func TestStartBootUSBDownloadAndFlashStages(t *testing.T) {
	payload := []byte("synthetic-boot-usb-image-payload-0123456789")
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	if _, err := gw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	gzData := gz.Bytes()
	sum := sha256.Sum256(gzData)
	sumHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(gzData)
	}))
	defer srv.Close()

	var mu sync.Mutex
	var progressStates []string
	var flashStages []string
	done := make(chan struct{})
	mgr := NewManager(ManagerOptions{
		Vault:    &memVault{},
		NodeIDFn: func() string { return "node-test" },
		CurrentVersionsFn: func() VersionSnapshot {
			return VersionSnapshot{OSVersion: "0.13.0", BootUSBVersion: "0.1.0", BootUSBPresent: true}
		},
		ResolveTempDirFn: func() string { return t.TempDir() },
		FlashBootUSBWithProgress: func(_ string, onStage func(string)) (string, error) {
			for _, stage := range []string{"verifying_image", "flashing", "verifying_flash"} {
				mu.Lock()
				flashStages = append(flashStages, stage)
				mu.Unlock()
				onStage(stage)
			}
			return "/dev/sdz", nil
		},
		OnEventFn: func(payload any) {
			st, ok := payload.(Status)
			if !ok || st.Download == nil {
				return
			}
			mu.Lock()
			if len(progressStates) == 0 || progressStates[len(progressStates)-1] != st.Download.State {
				progressStates = append(progressStates, st.Download.State)
			}
			state := st.Download.State
			mu.Unlock()
			if state == "completed" || state == "failed" || state == "cancelled" {
				select {
				case <-done:
				default:
					close(done)
				}
			}
		},
	})
	mgr.mu.Lock()
	_ = mgr.loadLocked()
	mgr.state.Latest = &Manifest{
		Version: "0.14.0",
		Channel: "stable",
		BootUSB: &AssetInfo{
			Version:   "0.2.0",
			Filename:  "boot-usb-0.2.0.img.gz",
			SizeBytes: int64(len(gzData)),
			SHA256:    sumHex,
			URL:       srv.URL,
		},
	}
	mgr.mu.Unlock()

	if err := mgr.StartBootUSBDownloadAndFlash(context.Background()); err != nil {
		t.Fatalf("StartBootUSBDownloadAndFlash: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Boot USB update stage completion")
	}
	st := mgr.Status()
	if st.Download == nil || st.Download.State != "completed" || st.Download.Operation != "boot_usb" {
		t.Fatalf("unexpected final download progress: %+v", st.Download)
	}
	mu.Lock()
	defer mu.Unlock()
	wantStages := []string{"verifying_image", "flashing", "verifying_flash"}
	if len(flashStages) != len(wantStages) {
		t.Fatalf("flash stages = %v, want %v", flashStages, wantStages)
	}
	for i := range wantStages {
		if flashStages[i] != wantStages[i] {
			t.Fatalf("flash stages = %v, want %v", flashStages, wantStages)
		}
	}
	sawFlashing := false
	for _, state := range progressStates {
		if state == "flashing" {
			sawFlashing = true
		}
	}
	if !sawFlashing {
		t.Fatalf("expected progress events to include flashing, got %v", progressStates)
	}
}

func TestStartBootUSBRejectsMissingOrReadOnlyMedia(t *testing.T) {
	makeMgr := func(vers VersionSnapshot) *Manager {
		mgr := NewManager(ManagerOptions{
			Vault:             &memVault{},
			NodeIDFn:          func() string { return "node-test" },
			CurrentVersionsFn: func() VersionSnapshot { return vers },
		})
		mgr.mu.Lock()
		_ = mgr.loadLocked()
		mgr.state.Latest = &Manifest{
			Version: "0.14.0",
			Channel: "stable",
			BootUSB: &AssetInfo{Version: "0.2.0", Filename: "boot.img", SizeBytes: 10, SHA256: "abc", URL: "https://example.invalid/boot.img"},
		}
		mgr.mu.Unlock()
		return mgr
	}
	roMgr := makeMgr(VersionSnapshot{OSVersion: "0.13.0", BootUSBPresent: true, BootUSBReadOnly: true})
	if err := roMgr.StartBootUSBDownloadAndFlash(context.Background()); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only media error, got %v", err)
	}
	missingMgr := makeMgr(VersionSnapshot{OSVersion: "0.13.0", BootUSBPresent: false})
	if err := missingMgr.StartBootUSBDownloadAndFlash(context.Background()); err == nil || !strings.Contains(err.Error(), "no attached Boot USB") {
		t.Fatalf("expected missing Boot USB error, got %v", err)
	}
}

func TestManifestMinBootVersionSigningAndCombinedUpdate(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	privHex := hex.EncodeToString(priv)

	osBytes := []byte("fake-os-bundle-content")
	usbBytes := []byte("fake-boot-usb-image-content")
	osSum := fmt.Sprintf("%x", sha256.Sum256(osBytes))
	usbSum := fmt.Sprintf("%x", sha256.Sum256(usbBytes))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/boot.img":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(usbBytes)))
			_, _ = w.Write(usbBytes)
		case "/os.puqos":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(osBytes)))
			_, _ = w.Write(osBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := Manifest{
		Version:        "0.14.0",
		Channel:        "stable",
		PublishedAt:    "2026-12-24T00:00:00Z",
		MinBootVersion: "0.2.0",
		Changelog:      "Combined Boot USB + OS release",
		OSBundle:       &AssetInfo{Filename: "os.puqos", SizeBytes: int64(len(osBytes)), SHA256: osSum, URL: srv.URL + "/os.puqos"},
		BootUSB:        &AssetInfo{Version: "0.2.0", Filename: "boot.img", SizeBytes: int64(len(usbBytes)), SHA256: usbSum, URL: srv.URL + "/boot.img"},
	}
	if err := SignManifest(&m, privHex); err != nil {
		t.Fatalf("SignManifest: %v", err)
	}
	if err := VerifyManifestSignature(m, pubHex); err != nil {
		t.Fatalf("VerifyManifestSignature: %v", err)
	}

	tmpDir := t.TempDir()
	var events []string
	var order []string
	var mu sync.Mutex
	mgr := NewManager(ManagerOptions{
		Vault:        &memVault{},
		PublicKeyHex: pubHex,
		NodeIDFn:     func() string { return "node-comb" },
		CurrentVersionsFn: func() VersionSnapshot {
			return VersionSnapshot{
				OSVersion:      "0.13.1012",
				BootVersion:    "0.1.0-dev",
				BootUSBVersion: "0.1.0-dev",
				MinBootVersion: "0.1.0-dev",
				BootUSBPresent: true,
				BootUSBDevice:  "/dev/sdz",
			}
		},
		ResolveTempDirFn: func() string { return tmpDir },
		FlashBootUSBDetailed: func(imgPath string, onProgress func(FlashProgressDetail)) (string, error) {
			mu.Lock()
			order = append(order, "flash")
			mu.Unlock()
			onProgress(FlashProgressDetail{Stage: "flashing", WrittenBytes: 12, TotalBytes: 24, Percent: 50, SpeedBps: 1024, ETASec: 1})
			onProgress(FlashProgressDetail{Stage: "verifying_flash", WrittenBytes: 24, TotalBytes: 24, Percent: 100})
			return "/dev/sdz", nil
		},
		StageOSBundleFn: func(bundlePath, origFilename string) error {
			mu.Lock()
			order = append(order, "stage_os")
			mu.Unlock()
			return nil
		},
		OnEventFn: func(payload any) {
			if st, ok := payload.(Status); ok && st.Download != nil {
				mu.Lock()
				events = append(events, st.Download.Operation+":"+st.Download.State)
				mu.Unlock()
			}
		},
	})
	mgr.mu.Lock()
	_ = mgr.loadLocked()
	mgr.state.Latest = &m
	mgr.state.SignatureVerified = true
	mgr.mu.Unlock()

	st := mgr.Status()
	if st.BootUSBStatus != "update_required" {
		t.Fatalf("expected boot_usb_status=update_required from manifest min_boot_version, got %s", st.BootUSBStatus)
	}
	if err := mgr.StartCombinedOSAndBootUSBUpdate(context.Background()); err != nil {
		t.Fatalf("StartCombinedOSAndBootUSBUpdate: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur := mgr.Status()
		if cur.Download != nil && cur.Download.State == "completed" && cur.Download.Operation == "combined_os_bundle" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	gotEvents := strings.Join(events, ",")
	mu.Unlock()
	if strings.Join(gotOrder, ",") != "flash,stage_os" {
		t.Fatalf("expected flash then stage_os, got %v", gotOrder)
	}
	if !strings.Contains(gotEvents, "combined_boot_usb:flashing") || !strings.Contains(gotEvents, "combined_os_bundle:completed") {
		t.Fatalf("expected combined flash & OS progress events, got: %s", gotEvents)
	}
}

func TestManifestSignatureBackwardCompatWithoutMinBoot(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	privHex := hex.EncodeToString(priv)

	m := Manifest{
		Version:     "0.14.0-beta",
		Channel:     "beta",
		PublishedAt: "2026-12-24T17:00:00Z",
		Changelog:   "Notes",
		BootUSB: &AssetInfo{
			Version:   "0.2.0",
			Filename:  "puq-nas-boot-usb-0.2.0-amd64.img.gz",
			SizeBytes: 12345,
			SHA256:    "abcd",
			URL:       "https://example.invalid/boot.img.gz",
		},
	}
	if err := SignManifest(&m, privHex); err != nil {
		t.Fatalf("SignManifest: %v", err)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate pre-0.14 struct lacking MinBootVersion.
	type legacyManifest struct {
		Version        string     `json:"version"`
		Channel        string     `json:"channel"`
		PublishedAt    string     `json:"published_at"`
		MinUpgradeFrom string     `json:"min_upgrade_from,omitempty"`
		Changelog      string     `json:"changelog"`
		OSBundle       *AssetInfo `json:"os_bundle,omitempty"`
		BootUSB        *AssetInfo `json:"boot_usb,omitempty"`
		Signature      string     `json:"signature,omitempty"`
	}
	var lm legacyManifest
	if err := json.Unmarshal(raw, &lm); err != nil {
		t.Fatal(err)
	}
	sigHex := lm.Signature
	lm.Signature = ""
	legacyPayload, err := json.Marshal(lm)
	if err != nil {
		t.Fatal(err)
	}
	rawSig, err := hex.DecodeString(sigHex)
	if err != nil {
		t.Fatal(err)
	}
	if !ed25519.Verify(pub, legacyPayload, rawSig) {
		t.Fatal("legacy manifest struct failed to verify signed manifest without min_boot_version")
	}
	if err := VerifyManifestSignature(m, pubHex); err != nil {
		t.Fatalf("VerifyManifestSignature: %v", err)
	}
}

func TestManifestSignatureForwardCompatUnknownFields(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	type futureManifest struct {
		Version        string     `json:"version"`
		Channel        string     `json:"channel"`
		PublishedAt    string     `json:"published_at"`
		MinBootVersion string     `json:"min_boot_version,omitempty"`
		FutureField    string     `json:"future_field"`
		FutureNested   []string   `json:"future_nested"`
		Changelog      string     `json:"changelog"`
		OSBundle       *AssetInfo `json:"os_bundle,omitempty"`
		Signature      string     `json:"signature,omitempty"`
	}

	fm := futureManifest{
		Version:        "0.15.0-beta",
		Channel:        "beta",
		PublishedAt:    "2026-12-25T00:00:00Z",
		MinBootVersion: "0.2.0",
		FutureField:    "future-value",
		FutureNested:   []string{"a", "b"},
		Changelog:      "Future release",
		OSBundle: &AssetInfo{
			Filename:  "puq-nas-os-0.15.0-beta-amd64.puqos",
			SizeBytes: 999,
			SHA256:    "deadbeef",
			URL:       "https://example.invalid/os.puqos",
		},
	}
	unsignedRaw, err := json.Marshal(fm)
	if err != nil {
		t.Fatal(err)
	}
	fm.Signature = hex.EncodeToString(ed25519.Sign(priv, unsignedRaw))
	signedPretty, err := json.MarshalIndent(fm, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(signedPretty)
	}))
	defer srv.Close()

	m, _, _, err := FetchManifest(context.Background(), srv.Client(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchManifest: %v", err)
	}
	if err := VerifyManifestSignature(*m, pubHex); err != nil {
		t.Fatalf("VerifyManifestSignature failed on manifest with unknown future fields: %v", err)
	}

	// Tampering with an unknown field in rawJSON must fail verification.
	tampered := *m
	tampered.rawJSON = bytes.ReplaceAll(m.rawJSON, []byte("future-value"), []byte("tampered-val"))
	if err := VerifyManifestSignature(tampered, pubHex); err == nil {
		t.Fatal("expected tampered unknown field to fail signature verification")
	}
}
