// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRemoteCatalogListBetaFilterAndIconResolution(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/main/index.json":
			_ = json.NewEncoder(w).Encode(RemoteCatalogIndex{
				SchemaVersion: "1.0",
				Repository: RemoteCatalogRepository{
					ID:      "puq-official",
					Name:    "PUQ-NAS Official Apps",
					Channel: "stable",
				},
				UpdatedAt: "2026-12-21T00:00:00Z",
				Apps: []RemoteCatalogEntry{
					{
						ID: "stable-app",
						Icons: map[string]string{
							"package": "apps/stable-app/assets/icon.svg",
						},
						Manifest: AppManifest{
							SchemaVersion:  "1.0",
							ID:             "stable-app",
							Name:           "Stable App",
							Version:        "1.0.0",
							Developer:      "PUQ Software",
							Category:       "Utilities",
							PrimaryService: "app",
							ExecutionMode:  "shared-personal",
							Windows:        []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
						},
						Compose: ComposeDefinition{
							Services: map[string]ComposeService{"app": {Image: "puqcloud/stable-app:1.0.0"}},
						},
					},
					{
						ID: "beta-app",
						Icons: map[string]string{
							"package": "apps/beta-app/assets/icon.svg",
						},
						Manifest: AppManifest{
							SchemaVersion:  "1.0",
							ID:             "beta-app",
							Name:           "Beta App",
							Version:        "1.0.0-beta.1",
							Developer:      "PUQ Software",
							Category:       "Utilities",
							PrimaryService: "app",
							ExecutionMode:  "shared-personal",
							Beta:           true,
							Windows:        []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
						},
						Compose: ComposeDefinition{
							Services: map[string]ComposeService{"app": {Image: "puqcloud/beta-app:dev"}},
						},
					},
				},
			})
		case "/main/apps/stable-app/assets/icon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`))
		case "/main/apps/beta-app/assets/icon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.SetOfficialCatalogURL(srv.URL + "/main/index.json")

	// ShowBetaPackages=false hides beta-app.
	cat := mgr.ListCatalog(context.Background())
	if len(cat) != 1 || cat[0].ID != "stable-app" {
		t.Fatalf("expected only stable-app when ShowBetaPackages=false, got %+v", cat)
	}
	if cat[0].Source != "PUQ Software Official" || cat[0].SourceType != "official" {
		t.Fatalf("unexpected source metadata: %+v", cat[0])
	}

	// Valid SVG icon resolves relative to index.json.
	data, mt, err := mgr.GetCatalogIcon(context.Background(), "stable-app", "")
	if err != nil || mt != "image/svg+xml" || len(data) == 0 {
		t.Fatalf("GetCatalogIcon(stable-app) failed: err=%v mt=%q len=%d", err, mt, len(data))
	}

	// ShowBetaPackages=true reveals beta-app.
	mgr.mu.Lock()
	mgr.cfg.ShowBetaPackages = true
	mgr.mu.Unlock()
	cat = mgr.ListCatalog(context.Background())
	if len(cat) != 2 {
		t.Fatalf("expected 2 apps when ShowBetaPackages=true, got %d", len(cat))
	}

	// Unsafe SVG icon with <script> is rejected.
	if _, _, err := mgr.GetCatalogIcon(context.Background(), "beta-app", ""); err == nil {
		t.Fatal("expected unsafe SVG icon for beta-app to be rejected")
	}
}

func TestBuiltInDevRepoVisibilityAndLegacyMigration(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/main/index.json":
			_ = json.NewEncoder(w).Encode(RemoteCatalogIndex{
				SchemaVersion: "1.0",
				Repository:    RemoteCatalogRepository{ID: "puq-official", Name: "PUQ Software Official", Channel: "stable"},
				UpdatedAt:     "2026-12-21T00:00:00Z",
				Apps:          []RemoteCatalogEntry{},
			})
		case "/dev/index.json":
			_ = json.NewEncoder(w).Encode(RemoteCatalogIndex{
				SchemaVersion: "1.0",
				Repository:    RemoteCatalogRepository{ID: "puq-dev", Name: "PUQ Software Dev", Channel: "dev"},
				UpdatedAt:     "2026-12-21T00:00:00Z",
				Apps: []RemoteCatalogEntry{
					{
						ID: "dev-hello",
						Manifest: AppManifest{
							SchemaVersion:  "1.0",
							ID:             "dev-hello",
							Name:           "Dev Hello",
							Version:        "1.0.0",
							Developer:      "PUQ Software",
							Category:       "Utilities",
							PrimaryService: "app",
							ExecutionMode:  "shared-personal",
							Beta:           true,
							Windows:        []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
						},
						Compose: ComposeDefinition{
							Services: map[string]ComposeService{"app": {Image: "puqcloud/dev-hello:dev"}},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.SetOfficialCatalogURL(srv.URL + "/main/index.json")
	mgr.SetDevCatalogURL(srv.URL + "/dev/index.json")

	// DeveloperMode=false hides dev-hello completely.
	if cat := mgr.ListCatalogWithRefresh(context.Background(), true); len(cat) != 0 {
		t.Fatalf("expected 0 apps when DeveloperMode=false, got %d", len(cat))
	}

	// DeveloperMode=true reveals dev-hello with SourceType="dev".
	mgr.mu.Lock()
	mgr.cfg.DeveloperMode = true
	mgr.mu.Unlock()
	cat := mgr.ListCatalogWithRefresh(context.Background(), true)
	if len(cat) != 1 || cat[0].ID != "dev-hello" || cat[0].SourceType != "dev" || cat[0].Source != "PUQ Software Dev" {
		t.Fatalf("expected dev-hello from PUQ Software Dev, got %+v", cat)
	}

	// Adding built-in Dev URL via UpdateSettings auto-enables DeveloperMode without duplicating PackageSources.
	updatedCfg, err := mgr.UpdateSettings(AppsConfig{
		PackageSources: []PackageSource{{Name: "Dup Dev", URL: DefaultDevCatalogURL}},
	})
	if err != nil || !updatedCfg.DeveloperMode || len(updatedCfg.PackageSources) != 0 {
		t.Fatalf("expected UpdateSettings with DefaultDevCatalogURL to auto-enable DeveloperMode, got err=%v cfg=%+v", err, updatedCfg)
	}

	// Legacy migration moves DefaultDevCatalogURL into DeveloperMode=true.
	migrated := migrateLegacyBuiltInSources(AppsConfig{
		PackageSources: []PackageSource{
			{Name: "PUQ-NAS Dev", URL: DefaultDevCatalogURL},
			{Name: "Custom", URL: "https://apps.example.com/index.json"},
		},
	})
	if !migrated.DeveloperMode || len(migrated.PackageSources) != 1 || migrated.PackageSources[0].Name != "Custom" {
		t.Fatalf("unexpected legacy migration result: %+v", migrated)
	}
}
