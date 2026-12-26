// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

func TestCompareAppVersionsAndImportance(t *testing.T) {
	if CompareAppVersions("1.0.2", "1.0.1") <= 0 {
		t.Fatalf("expected 1.0.2 > 1.0.1")
	}
	if CompareAppVersions("v1.2.0", "1.2.0-beta.1") <= 0 {
		t.Fatalf("expected release 1.2.0 > 1.2.0-beta.1")
	}
	if CompareAppVersions("1.2.0", "1.3.0") >= 0 {
		t.Fatalf("expected 1.2.0 < 1.3.0")
	}
	if !IsImportantAppUpdate(AppManifest{Version: "1.2.1"}, "1.2.0") {
		t.Fatalf("same-minor patch bump should be marked important")
	}
	if IsImportantAppUpdate(AppManifest{Version: "1.3.0"}, "1.2.0") {
		t.Fatalf("minor bump without important_update flag should not be important")
	}
	if !IsImportantAppUpdate(AppManifest{Version: "2.0.0", ImportantUpdate: true}, "1.2.0") {
		t.Fatalf("explicit important_update=true should be important")
	}
}

func TestCatalogEULAUpdateAndScheduledAutoUpdate(t *testing.T) {
	ctx := context.Background()
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSysTestVault(w, r)
	}))
	defer sysSrv.Close()

	// Use the shared vault test helper from catalog_test.go? Let's use an in-memory vault map via fake server.
	_ = sysSrv
	vault := map[string][]byte{}
	vaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/internal/v1/vault/file" && r.Method == http.MethodGet:
			p := r.URL.Query().Get("path")
			b, ok := vault[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case r.URL.Path == "/internal/v1/vault/file" && r.Method == http.MethodPut:
			p := r.URL.Query().Get("path")
			var buf [1 << 20]byte
			n, _ := r.Body.Read(buf[:])
			vault[p] = append([]byte(nil), buf[:n]...)
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/internal/v1/identity/seed-app-perms":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer vaultSrv.Close()

	_ = vaultSrv
	// Instead of custom http server, we test via Manager with a fake unix socket or direct methods:
	// Verify semver & EULA helpers directly and catalog EULA + UpdateApp via mock HTTP catalog server.
	idxVersion := "1.0.0"
	eulaText := "Proprietary EULA v1"
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		idx := RemoteCatalogIndex{
			SchemaVersion: "1.0",
			Repository: RemoteCatalogRepository{
				ID:      "puq-official",
				Name:    "PUQ Software Official",
				Channel: "stable",
			},
			Apps: []RemoteCatalogEntry{
				{
					ID:       "prop-app",
					EULAText: eulaText,
					Manifest: AppManifest{
						SchemaVersion:    "1.0",
						ID:               "prop-app",
						Name:             "Proprietary App",
						Version:          idxVersion,
						MinPUQNASVersion: "0.12.0",
						Developer:        "PUQ Software",
						Category:         "Utilities",
						Description:      "Proprietary test app",
						PrimaryService:   "app",
						ExecutionMode:    "shared-personal",
						Windows:          []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
						License: &LicenseSpec{
							SPDX:        "Proprietary",
							Proprietary: true,
						},
					},
					Compose: ComposeDefinition{
						Services: map[string]ComposeService{
							"app": {Image: "puqcloud/prop-app:" + idxVersion},
						},
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(idx)
	}))
	defer catSrv.Close()

	mgr := NewManager("", "", "", "", t.TempDir())
	mgr.daemon = nil
	mgr.engine = nil
	mgr.SetOfficialCatalogURL(catSrv.URL + "/index.json")

	eulaResp, err := mgr.GetCatalogEULA(ctx, "prop-app")
	if err != nil {
		t.Fatalf("GetCatalogEULA: %v", err)
	}
	if !eulaResp.Proprietary || eulaResp.EULAText != eulaText || eulaResp.EULASHA256 == "" {
		t.Fatalf("unexpected GetCatalogEULA response: %+v", eulaResp)
	}

	// Simulate installed v1.0.0, then bump catalog to v1.0.1 with changed EULA text.
	mgr.mu.Lock()
	mgr.installed["prop-app"] = &InstalledApp{
		ID:       "prop-app",
		Name:     "Proprietary App",
		Version:  "1.0.0",
		Status:   "stopped",
		AppToken: "keep-token-123",
		Manifest: AppManifest{
			SchemaVersion:    "1.0",
			ID:               "prop-app",
			Name:             "Proprietary App",
			Version:          "1.0.0",
			MinPUQNASVersion: "0.12.0",
			Developer:        "PUQ Software",
			Category:         "Utilities",
			Description:      "Proprietary test app",
			PrimaryService:   "app",
			ExecutionMode:    "shared-personal",
			Windows:          []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
		},
		SlotVolumes:   map[string]string{"data": "/mnt/volumes/v1/@puq-apps/prop-app/data"},
		SlotVolumeIDs: map[string]string{"data": "v1"},
	}
	mgr.cfg.AutoUpdateEnabled = true
	mgr.cfg.AutoUpdatePolicy = "important"
	mgr.mu.Unlock()

	idxVersion = "1.0.1"
	eulaText = "Proprietary EULA v2 (changed)"
	mgr.InvalidateCatalogCache()

	cat := mgr.ListCatalog(ctx)
	if len(cat) != 1 || !cat[0].UpdateAvailable || !cat[0].ImportantUpdateAvailable {
		t.Fatalf("expected UpdateAvailable & ImportantUpdateAvailable, got %+v", cat)
	}

	// Manual update without AcceptEULA must fail on unaccepted proprietary EULA.
	if _, err := mgr.UpdateApp(ctx, "prop-app", "admin", "127.0.0.1", false, false); err == nil || !strings.Contains(err.Error(), "license agreement") {
		t.Fatalf("expected EULA error on manual update without acceptEULA, got %v", err)
	}

	// Scheduled auto-update must proceed without pausing even when EULA changed (User Decision A2).
	summary, err := mgr.RunScheduledAutoUpdate(ctx)
	if err != nil {
		t.Fatalf("RunScheduledAutoUpdate: %v (%s)", err, summary)
	}
	inst, ok := mgr.GetInstalled("prop-app")
	if !ok || inst.Version != "1.0.1" || inst.AppToken != "keep-token-123" {
		t.Fatalf("expected auto-updated v1.0.1 preserving AppToken, got %+v", inst)
	}
}

func writeSysTestVault(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
}

func TestCancelOperationAndEmailNotificationChannels(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), "")
	mgr.startOpProgress("cancel-demo", "Cancel Demo", "install", 6, "pulling_images", "Downloading image...")
	opCtx, cancelFn := mgr.beginCancellableOp(context.Background(), "cancel-demo")
	defer cancelFn()

	op, err := mgr.CancelOperation("cancel-demo")
	if err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}
	if op.State != "cancelled" || op.CanCancel {
		t.Fatalf("expected cancelled state and CanCancel=false, got %+v", op)
	}
	select {
	case <-opCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("expected opCtx to be cancelled")
	}

	// Verify RunScheduledAutoUpdate sends notify_email=true, notify_desktop=false to /internal/v1/notifications.
	sockPath := filepath.Join(t.TempDir(), "storage.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var mu sync.Mutex
	var captured struct {
		Title string            `json:"title"`
		Event string            `json:"event"`
		Meta  map[string]string `json:"meta"`
	}
	gotCh := make(chan struct{}, 1)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/v1/notifications" {
				raw, _ := io.ReadAll(r.Body)
				mu.Lock()
				_ = json.Unmarshal(raw, &captured)
				mu.Unlock()
				select {
				case gotCh <- struct{}{}:
				default:
				}
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(RemoteCatalogIndex{
			SchemaVersion: "1.0",
			Repository:    RemoteCatalogRepository{ID: "official", Name: "Official"},
			Apps: []RemoteCatalogEntry{{
				ID: "mail-demo",
				Manifest: AppManifest{
					SchemaVersion:    "1.0",
					ID:               "mail-demo",
					Name:             "Mail Demo",
					Version:          "2.0.0",
					MinPUQNASVersion: "0.10.0-dev",
					Developer:        "PUQcloud",
					Category:         "Utilities",
					Description:      "Demo",
					PrimaryService:   "app",
					ExecutionMode:    "shared-personal",
					Windows:          []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
				},
				Compose: ComposeDefinition{Services: map[string]ComposeService{"app": {Image: "example/mail-demo:2.0.0"}}},
			}},
		})
	}))
	defer idxSrv.Close()

	mgr2 := NewManager("", sockPath, "", t.TempDir(), "")
	mgr2.storageHTTP = svc.NewUnixHTTPClient(sockPath, 3*time.Second)
	mgr2.SetOfficialCatalogURL(idxSrv.URL)
	mgr2.mu.Lock()
	mgr2.installed["mail-demo"] = &InstalledApp{
		ID:      "mail-demo",
		Name:    "Mail Demo",
		Version: "1.0.0",
		Status:  "running",
		Manifest: AppManifest{
			SchemaVersion: "1.0",
			ID:            "mail-demo",
			Name:          "Mail Demo",
			Version:       "1.0.0",
			Developer:     "PUQcloud",
			Category:      "Utilities",
			PrimaryService: "app",
			ExecutionMode: "shared-personal",
			Windows:       []WindowSpec{{ID: "main", Title: "Main", Path: "/", Role: "user"}},
		},
	}
	mgr2.cfg.SettingsInitialized = true
	mgr2.cfg.AutoUpdateEnabled = false
	mgr2.cfg.NotifyDesktop = false
	mgr2.cfg.NotifyEmail = true
	mgr2.mu.Unlock()

	if _, err := mgr2.RunScheduledAutoUpdate(context.Background()); err != nil {
		t.Fatalf("RunScheduledAutoUpdate: %v", err)
	}
	select {
	case <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notification request")
	}
	mu.Lock()
	defer mu.Unlock()
	if captured.Event != "apps-updates-available" || captured.Meta["notify_email"] != "true" || captured.Meta["notify_desktop"] != "false" {
		t.Fatalf("unexpected notification payload: %+v", captured)
	}
}
