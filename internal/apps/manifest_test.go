// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestPuqAppTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("write tar hdr %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar body %s: %v", name, err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	return buf.Bytes()
}

func TestParsePackageArchiveValidAndSecurityRejections(t *testing.T) {
	validManifest := `{
  "schema_version": "1.0",
  "id": "demo-app",
  "name": "Demo App",
  "version": "1.0.0",
  "min_puqnas_version": "1.0.0",
  "developer": "PUQ Software",
  "category": "Utilities",
  "description": "Demo",
  "primary_service": "app",
  "execution_mode": "shared-personal",
  "windows": [{"id": "main", "title": "Demo", "path": "/", "role": "user"}]
}`
	validCompose := `{"services":{"app":{"image":"ghcr.io/puqcloud/demo:1.0.0"}}}`

	pkg, err := ParsePackageArchive(buildTestPuqAppTarGz(t, map[string]string{
		"puq-app.json":    validManifest,
		"compose.json":    validCompose,
		"locales/en.json": `{"app.name":"Demo App"}`,
	}))
	if err != nil {
		t.Fatalf("expected valid archive, got %v", err)
	}
	if pkg.Manifest.ID != "demo-app" || pkg.Locales["en"]["app.name"] != "Demo App" {
		t.Fatalf("unexpected parsed package: %+v", pkg)
	}

	// Reject raw host bind mount in compose.json
	badCompose := `{"services":{"app":{"image":"alpine","volumes":["/mnt/md0:/steal"]}}}`
	if _, err := ParsePackageArchive(buildTestPuqAppTarGz(t, map[string]string{
		"puq-app.json": validManifest,
		"compose.json": badCompose,
	})); err == nil || !strings.Contains(err.Error(), "raw host bind mount") {
		t.Fatalf("expected raw host bind mount rejection, got %v", err)
	}

	// Reject privileged service
	privCompose := `{"services":{"app":{"image":"alpine","privileged":true}}}`
	if _, err := ParsePackageArchive(buildTestPuqAppTarGz(t, map[string]string{
		"puq-app.json": validManifest,
		"compose.json": privCompose,
	})); err == nil || !strings.Contains(err.Error(), "privileged") {
		t.Fatalf("expected privileged rejection, got %v", err)
	}

	// Reject path traversal entry
	if _, err := ParsePackageArchive(buildTestPuqAppTarGz(t, map[string]string{
		"../evil":      "x",
		"puq-app.json": validManifest,
		"compose.json": validCompose,
	})); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("expected path traversal rejection, got %v", err)
	}

	// Reject unsafe SVG with <script>
	if _, err := ParsePackageArchive(buildTestPuqAppTarGz(t, map[string]string{
		"puq-app.json":    validManifest,
		"compose.json":    validCompose,
		"assets/icon.svg": `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
	})); err == nil || !strings.Contains(err.Error(), "unsafe icon") {
		t.Fatalf("expected unsafe SVG rejection, got %v", err)
	}

	// Validate open_mode, default_open_mode & 3 distinct icons (package + 2 windows)
	modeManifest := `{
  "schema_version": "1.0",
  "id": "mode-app",
  "name": "Mode App",
  "version": "1.0.0",
  "min_puqnas_version": "1.0.0",
  "developer": "PUQ Software",
  "category": "Business",
  "description": "Modes",
  "icon": "assets/icon.svg",
  "primary_service": "app",
  "execution_mode": "shared-service",
  "windows": [
    {"id": "w1", "title": "Win", "path": "/", "role": "user", "icon": "assets/app-icon.svg", "open_mode": "new_tab"},
    {"id": "w2", "title": "Admin", "path": "/admin/", "role": "admin", "icon": "assets/admin-icon.svg", "open_mode": "both", "default_open_mode": "new_tab"}
  ]
}`
	pkg2, err := ParsePackageArchive(buildTestPuqAppTarGz(t, map[string]string{
		"puq-app.json":          modeManifest,
		"compose.json":          validCompose,
		"assets/icon.svg":       `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32"/></svg>`,
		"assets/app-icon.svg":   `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><circle cx="16" cy="16" r="10"/></svg>`,
		"assets/admin-icon.svg": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><polygon points="16,4 28,28 4,28"/></svg>`,
	}))
	if err != nil {
		t.Fatalf("expected valid modeManifest, got %v", err)
	}
	if pkg2.Manifest.Windows[0].DefaultOpenMode != "new_tab" || pkg2.Manifest.Windows[0].MainMenu == nil || !*pkg2.Manifest.Windows[0].MainMenu {
		t.Fatalf("unexpected window 0 normalization: %+v", pkg2.Manifest.Windows[0])
	}
	if pkg2.Manifest.Windows[1].DefaultOpenMode != "new_tab" || pkg2.IconMediaType != "image/svg+xml" {
		t.Fatalf("unexpected window 1 or icon: %+v %q", pkg2.Manifest.Windows[1], pkg2.IconMediaType)
	}
	if len(pkg2.Icons["package"].Data) == 0 || len(pkg2.Icons["window:w1"].Data) == 0 || len(pkg2.Icons["window:w2"].Data) == 0 {
		t.Fatalf("expected 3 distinct icons in pkg2.Icons, got %+v", pkg2.Icons)
	}
}

func TestValidateAllSDKExamples(t *testing.T) {
	examples := []string{
		"hello-puq-app",
		"puq-cloud-workspace",
		"puq-notes-stack",
		"puq-port-probe",
	}
	for _, id := range examples {
		dir := filepath.Join("testdata", "seed-apps", id)
		mfRaw, err := os.ReadFile(filepath.Join(dir, "puq-app.json"))
		if err != nil {
			t.Fatalf("%s: read puq-app.json: %v", id, err)
		}
		compRaw, err := os.ReadFile(filepath.Join(dir, "compose.json"))
		if err != nil {
			t.Fatalf("%s: read compose.json: %v", id, err)
		}
		var mf AppManifest
		if err := json.Unmarshal(mfRaw, &mf); err != nil {
			t.Fatalf("%s: unmarshal puq-app.json: %v", id, err)
		}
		var comp ComposeDefinition
		if err := json.Unmarshal(compRaw, &comp); err != nil {
			t.Fatalf("%s: unmarshal compose.json: %v", id, err)
		}
		if err := ValidateManifestAndCompose(&mf, &comp); err != nil {
			t.Fatalf("%s: ValidateManifestAndCompose failed: %v", id, err)
		}
	}
}
