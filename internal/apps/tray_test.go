// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"
)

func TestTraySpecValidation(t *testing.T) {
	mf := AppManifest{
		SchemaVersion:  "1.0",
		ID:             "tray-test",
		Name:           "Tray Test",
		Version:        "1.0.0",
		Developer:      "PUQ Software",
		Category:       "Utilities",
		PrimaryService: "app",
		ExecutionMode:  "shared-personal",
		Windows:        []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
		Tray: &TraySpec{
			Enabled:        true,
			Icon:           "assets/tray.svg",
			Icons:          map[string]string{"syncing": "assets/tray-sync.svg"},
			StatusEndpoint: "/api/tray/status",
			ActionEndpoint: "/api/tray/action",
			PopoverURL:     "/tray-popover",
		},
	}
	comp := ComposeDefinition{
		Services: map[string]ComposeService{"app": {Image: "puqcloud/tray-test:1.0.0"}},
	}
	if err := ValidateManifestAndCompose(&mf, &comp); err != nil {
		t.Fatalf("expected valid tray manifest, got %v", err)
	}

	mf.Tray.StatusEndpoint = "https://evil.example/status"
	if err := ValidateManifestAndCompose(&mf, &comp); err == nil {
		t.Fatal("expected external URL in status_endpoint to fail validation")
	}

	mf.Tray.StatusEndpoint = "/api/tray/status"
	mf.Tray.Icons["bad"] = "../secret.svg"
	if err := ValidateManifestAndCompose(&mf, &comp); err == nil {
		t.Fatal("expected path traversal in tray.icons to fail validation")
	}
}

func TestDesktopTrayPerUserAndAction(t *testing.T) {
	tmpDir := t.TempDir()
	mgr := NewManager("", "", "", tmpDir, t.TempDir())

	appID := "cloud-sync"
	paths, err := PrepareRuntimePaths(tmpDir, appID, "tok123", nil, "UTC", nil)
	if err != nil {
		t.Fatalf("PrepareRuntimePaths: %v", err)
	}

	ln, err := net.Listen("unix", paths.AppSocket)
	if err != nil {
		t.Fatalf("listen app.sock: %v", err)
	}
	defer func() { _ = ln.Close() }()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tray/status", func(w http.ResponseWriter, r *http.Request) {
		user := r.Header.Get("X-PUQ-User")
		if user == "alice" {
			_ = json.NewEncoder(w).Encode(AppTrayStatusPayload{Visible: false})
			return
		}
		_ = json.NewEncoder(w).Encode(AppTrayStatusPayload{
			Visible:    true,
			Title:      "Cloud Sync",
			Tooltip:    "Syncing for " + user,
			IconID:     "syncing",
			Badge:      &TrayBadge{Preset: "syncing", Text: "2"},
			StatusText: "Syncing 2 files",
			MenuMode:   "declarative",
			Menu: []TrayMenuItem{
				{ID: "pause", Type: "action", Label: "Pause"},
				{ID: "open", Type: "launch_window", WindowID: "main", Label: "Open"},
			},
		})
	})
	mux.HandleFunc("POST /api/tray/action", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"user":      r.Header.Get("X-PUQ-User"),
			"action_id": body["action_id"],
		})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	mgr.mu.Lock()
	mgr.installed[appID] = &InstalledApp{
		ID:     appID,
		Name:   "Cloud Sync",
		Status: "running",
		Icons: map[string]AppIconAsset{
			"tray:default": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle r="5"/></svg>`), MediaType: "image/svg+xml"},
			"tray:syncing": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="5" height="5"/></svg>`), MediaType: "image/svg+xml"},
		},
		Manifest: AppManifest{
			ID:             appID,
			Name:           "Cloud Sync",
			PrimaryService: "app",
			ExecutionMode:  "shared-personal",
			Windows:        []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
			Tray: &TraySpec{
				Enabled:        true,
				Icon:           "assets/tray.svg",
				Icons:          map[string]string{"syncing": "assets/tray-sync.svg"},
				StatusEndpoint: "/api/tray/status",
				ActionEndpoint: "/api/tray/action",
			},
		},
	}
	mgr.mu.Unlock()

	// Alice sees nothing (visible=false).
	aliceItems := mgr.GetDesktopTray(context.Background(), trayUserContext{
		Username: "alice", UID: "1001", AppEndpoints: "main", Theme: "light",
	})
	if len(aliceItems) != 0 {
		t.Fatalf("expected 0 tray items for alice, got %d", len(aliceItems))
	}

	// Bob sees his personalized tray item.
	bobItems := mgr.GetDesktopTray(context.Background(), trayUserContext{
		Username: "bob", UID: "1002", AppEndpoints: "main", Theme: "dark",
	})
	if len(bobItems) != 1 {
		t.Fatalf("expected 1 tray item for bob, got %d", len(bobItems))
	}
	if bobItems[0].Tooltip != "Syncing for bob" || bobItems[0].IconID != "syncing" {
		t.Fatalf("unexpected bob tray item: %+v", bobItems[0])
	}

	// Tray icon endpoint serves sanitized SVG.
	iconData, mt, err := mgr.GetAppTrayIcon(appID, "syncing")
	if err != nil || mt != "image/svg+xml" || len(iconData) == 0 {
		t.Fatalf("GetAppTrayIcon failed: err=%v mt=%q", err, mt)
	}

	// Action proxies to app and invalidates cache.
	res, err := mgr.InvokeDesktopTrayAction(context.Background(), appID, "pause", map[string]any{"scope": "all"}, trayUserContext{
		Username: "bob", UID: "1002", AppEndpoints: "main",
	})
	if err != nil || res["action_id"] != "pause" || res["user"] != "bob" {
		t.Fatalf("InvokeDesktopTrayAction failed: err=%v res=%+v", err, res)
	}
	_ = filepath.Join(tmpDir, "unused")
}
