// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/puqcloud/puq-nas/internal/bundle"
	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/version"
)

func TestHealthzEndpoint(t *testing.T) {
	srv := NewServer(DefaultAddr, "1", nil)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("failed to decode JSON response: %v", err)
	}

	if body["status"] != "ok" || body["stage"] != "1" {
		t.Fatalf("unexpected healthz payload: %+v", body)
	}
	if bid, _ := body["boot_id"].(string); bid == "" {
		t.Fatalf("expected non-empty boot_id in healthz payload: %+v", body)
	}
}

func TestVersionEndpoint(t *testing.T) {
	srv := NewServer(DefaultAddr, "2", nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/version", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	var info version.Info
	if err := json.NewDecoder(rec.Body).Decode(&info); err != nil {
		t.Fatalf("failed to decode version JSON: %v", err)
	}

	if info.OSVersion == "" || info.BootVersion == "" {
		t.Fatalf("expected non-empty OS and Boot versions, got %+v", info)
	}
}

func TestPreflightEndpoint(t *testing.T) {
	srv := NewServer(DefaultAddr, "installer", nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/installer/preflight", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	var info system.PreflightInfo
	if err := json.NewDecoder(rec.Body).Decode(&info); err != nil {
		t.Fatalf("failed to decode preflight JSON: %v", err)
	}

	if info.MinRAMMiB != system.MinRAMMiB || info.Arch == "" {
		t.Fatalf("unexpected preflight info: %+v", info)
	}
}

func buildTestTarPayload(t *testing.T) []byte {
	t.Helper()
	files := map[string][]byte{
		"rootfs.squashfs": []byte("test-squashfs"),
		"vmlinuz":         []byte("test-kernel"),
		"initrd.img":      []byte("test-initrd"),
	}
	digests := map[string]string{}
	for name, content := range files {
		sum := sha256.Sum256(content)
		digests[name] = hex.EncodeToString(sum[:])
	}
	manifestBytes, _ := json.Marshal(bundle.Manifest{
		OSVersion:      version.OSVersion,
		MinBootVersion: version.BootVersion,
		BuildDate:      "2026-12-11T00:00:00Z",
		Arch:           "amd64",
		SHA256:         digests,
	})

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeFile := func(name string, data []byte) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	writeFile("manifest.json", manifestBytes)
	for name, data := range files {
		writeFile(name, data)
	}
	_ = tw.Close()
	return buf.Bytes()
}

func TestInstallerKeyUploadAndValidationEndpoints(t *testing.T) {
	srv := NewServer(DefaultAddr, "installer", nil)
	srv.installer.StagingDir = t.TempDir()
	srv.installer.BootMountDir = t.TempDir()

	// Generate key.
	genReq := httptest.NewRequest(http.MethodPost, "/api/v1/installer/key/generate", nil)
	genRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusOK {
		t.Fatalf("key generate failed: %d %s", genRec.Code, genRec.Body.String())
	}
	var keyInfo installer.MasterKeyInfo
	if err := json.NewDecoder(genRec.Body).Decode(&keyInfo); err != nil {
		t.Fatal(err)
	}

	// Download key with hostname query param.
	dlReq := httptest.NewRequest(http.MethodGet, "/api/v1/installer/key/download?hostname=storage-eu1", nil)
	dlRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("key download failed: %d", dlRec.Code)
	}
	wantDisp := `attachment; filename="puqnas-storage-eu1-` + keyInfo.NodeID + `.key"`
	if got := dlRec.Header().Get("Content-Disposition"); got != wantDisp {
		t.Fatalf("Content-Disposition = %q, want %q", got, wantDisp)
	}
	if strings.TrimSpace(dlRec.Body.String()) != keyInfo.Passphrase {
		t.Fatalf("downloaded key mismatch: got %q, want %q", dlRec.Body.String(), keyInfo.Passphrase)
	}

	// Upload valid .puqos bundle.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("image", "puqnas-dev-amd64.puqos")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(buildTestTarPayload(t))
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/api/v1/installer/upload", &body)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("bundle upload failed: %d %s", upRec.Code, upRec.Body.String())
	}

	// Start without confirmations should return 400.
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/installer/start", strings.NewReader(`{"hostname":"puq-nas","target_disks":["/dev/sda"],"source_type":"upload"}`))
	startRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 validation error, got %d: %s", startRec.Code, startRec.Body.String())
	}
}

func TestRuntimeModeStage1Guards(t *testing.T) {
	srv := NewRuntimeServer(DefaultAddr, nil, nil)

	// Stage 1 /healthz reports locked=true, stage=1.
	hReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	hRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("healthz failed: %d", hRec.Code)
	}
	if !strings.Contains(hRec.Body.String(), `"locked":true`) {
		t.Fatalf("expected locked:true in runtime healthz, got %s", hRec.Body.String())
	}

	// Login must be rejected while locked in Stage 1.
	lReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"puq-nas"}`))
	lRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(lRec, lReq)
	if lRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when locked, got %d", lRec.Code)
	}

	// Protected endpoints require authenticated session.
	for _, ep := range []string{"/api/v1/system/telemetry", "/api/v1/system/info", "/api/v1/user/preferences", "/api/v1/notifications", "/api/v1/events", "/api/v1/storage/overview"} {
		tReq := httptest.NewRequest(http.MethodGet, ep, nil)
		tRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(tRec, tReq)
		if tRec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 unauthenticated for %s, got %d", ep, tRec.Code)
		}
	}
}
