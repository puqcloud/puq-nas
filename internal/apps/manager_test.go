// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func TestPrepareRuntimePathsAndComposeRender(t *testing.T) {
	tmp := t.TempDir()
	paths, err := PrepareRuntimePaths(
		tmp,
		"hello-puq-app",
		"secret-token-xyz",
		[]string{"-----BEGIN CERTIFICATE-----\nTESTCA\n-----END CERTIFICATE-----"},
		"Europe/Kyiv",
		map[string]map[string]string{"en": {"hello": "world"}},
	)
	if err != nil {
		t.Fatalf("PrepareRuntimePaths: %v", err)
	}

	tokData, err := os.ReadFile(paths.TokenFile)
	if err != nil || strings.TrimSpace(string(tokData)) != "secret-token-xyz" {
		t.Fatalf("unexpected token file: %v %q", err, string(tokData))
	}
	caData, err := os.ReadFile(paths.CABundleFile)
	if err != nil || !strings.Contains(string(caData), "TESTCA") {
		t.Fatalf("expected custom CA in bundle, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.WorkerPuqDir, "app.token")); !os.IsNotExist(err) {
		t.Fatalf("worker-puq must NOT contain app.token")
	}

	app := &InstalledApp{
		ID:      "hello-puq-app",
		Version: "1.0.0",
		Manifest: AppManifest{
			ID:             "hello-puq-app",
			PrimaryService: "app",
			ExecutionMode:  "shared-personal",
			DockerAccess:   "none",
			StorageSlots: []StorageSlotSpec{
				{ID: "data", Label: "Data", ContainerPath: "/puq/slots/data", TierHint: "flash", Required: true},
			},
		},
		Compose: ComposeDefinition{
			Services: map[string]ComposeService{
				"app": {Image: "ghcr.io/puqcloud/hello-puq-app:1.0.0"},
				"db":  {Image: "postgres:16"},
			},
		},
		SlotVolumes: map[string]string{
			"data": filepath.Join(tmp, "vol1/@puq-apps/hello-puq-app/slots/data"),
		},
	}

	ctxPayload := BuildRuntimeContext("puqnas", "1.0.0", runtime.RegionalOptions{Timezone: "Europe/Kyiv", DisplayLanguage: "en"}, app)
	if err := WriteContextJSON(paths, ctxPayload); err != nil {
		t.Fatalf("WriteContextJSON: %v", err)
	}

	raw, err := RenderComposeJSON(app, paths, app.SlotVolumes, "Europe/Kyiv")
	if err != nil {
		t.Fatalf("RenderComposeJSON: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal compose.generated.json: %v", err)
	}
	svcs := parsed["services"].(map[string]any)
	appSvc := svcs["app"].(map[string]any)
	dbSvc := svcs["db"].(map[string]any)
	if !strings.Contains(strings.Join(toStringSlice(appSvc["volumes"]), ","), "primary-puq:/run/puq") {
		t.Fatalf("primary service missing primary-puq mount")
	}
	if !strings.Contains(strings.Join(toStringSlice(dbSvc["volumes"]), ","), "worker-puq:/run/puq:ro") {
		t.Fatalf("worker service missing read-only worker-puq mount")
	}
}

func TestAllocateAppPortsCollisions(t *testing.T) {
	specs := []PortSpec{
		{ID: "web", Protocol: "tcp", ContainerPort: 8080, DefaultHostPort: 3035, Configurable: true},
	}
	if _, err := AllocateAppPorts(specs, nil, nil); err == nil {
		t.Fatalf("expected reserved port 3035 to be rejected")
	}
	specs[0].DefaultHostPort = 18080
	if _, err := AllocateAppPorts(specs, nil, map[int]string{18080: "other-app"}); err == nil {
		t.Fatalf("expected collision with other-app to be rejected")
	}
	got, err := AllocateAppPorts(specs, map[string]int{"web": 18081}, nil)
	if err != nil || got["web"].HostPort != 18081 {
		t.Fatalf("expected valid allocation 18081, got %+v err=%v", got, err)
	}
}

func TestHostAPITokenAndPermissionEnforcement(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	srv := NewHostAPIServer("hello-puq-app", "tok-123", []string{"users.read"}, filepath.Join(t.TempDir(), "host.sock"), mgr)
	h := srv.buildMux()

	// Missing token -> 401
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/internal/app-api/v1/users/current", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Missing permission -> 403
	req := httptest.NewRequest(http.MethodPost, "/internal/app-api/v1/notifications", strings.NewReader(`{"message":"hi"}`))
	req.Header.Set("Authorization", "Bearer tok-123")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing notifications.send permission, got %d", rec2.Code)
	}

	// Permitted -> 200
	req3 := httptest.NewRequest(http.MethodGet, "/internal/app-api/v1/users/current?uid=1000", nil)
	req3.Header.Set("Authorization", "Bearer tok-123")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec3.Code, rec3.Body.String())
	}
}

func TestAppProxyAdminPathWithoutTrailingSlash(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.installed["hello-puq-app"] = &InstalledApp{
		ID:      "hello-puq-app",
		Version: "1.0.0",
		Manifest: AppManifest{
			ID: "hello-puq-app",
			Windows: []WindowSpec{
				{ID: "main", Path: "/", Role: "user"},
				{ID: "admin", Path: "/admin/", Role: "admin"},
			},
		},
	}
	srv := NewServer(mgr)
	h := srv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/app/hello-puq-app/admin", nil)
	req.Header.Set("X-PUQ-User", "alice")
	req.Header.Set("X-PUQ-Is-Admin", "false")
	req.Header.Set("X-PUQ-App-Endpoints", "main")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin accessing /app/hello-puq-app/admin without admin endpoint perm, got %d", rec.Code)
	}

	// Non-admin with delegated "admin" endpoint only: / is 403, /admin passes RBAC (502 since no app.sock).
	reqRoot := httptest.NewRequest(http.MethodGet, "/app/hello-puq-app/", nil)
	reqRoot.Header.Set("X-PUQ-User", "alice")
	reqRoot.Header.Set("X-PUQ-Is-Admin", "false")
	reqRoot.Header.Set("X-PUQ-App-Endpoints", "admin")
	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, reqRoot)
	if recRoot.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for / when only admin endpoint allowed, got %d", recRoot.Code)
	}

	reqAdm := httptest.NewRequest(http.MethodGet, "/app/hello-puq-app/admin/", nil)
	reqAdm.Header.Set("X-PUQ-User", "alice")
	reqAdm.Header.Set("X-PUQ-Is-Admin", "false")
	reqAdm.Header.Set("X-PUQ-App-Endpoints", "admin")
	recAdm := httptest.NewRecorder()
	h.ServeHTTP(recAdm, reqAdm)
	if recAdm.Code == http.StatusForbidden {
		t.Fatalf("expected delegated admin endpoint to pass RBAC, got 403")
	}
}

func TestAppIconSettingsCatalogAndPreferencesEndpoints(t *testing.T) {
	seedDir := t.TempDir()
	appDir := filepath.Join(seedDir, "hello-puq-app")
	if err := os.MkdirAll(filepath.Join(appDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`{
  "schema_version":"1.0",
  "repository":{"id":"puq-official","name":"PUQ-NAS Official Apps","channel":"stable"},
  "updated_at":"2026-12-21T00:00:00Z",
  "apps":[{
    "id":"hello-puq-app",
    "icons":{"package":"apps/hello-puq-app/assets/icon.svg"},
    "manifest":{
      "schema_version":"1.0","id":"hello-puq-app","name":"Hello PUQ App","version":"1.0.0",
      "min_puqnas_version":"1.0.0","developer":"PUQ Software","category":"Utilities","description":"Test",
      "primary_service":"app","execution_mode":"shared-personal",
      "windows":[{"id":"main","title":"Hello","path":"/","role":"user","open_mode":"both","default_open_mode":"window"}]
    },
    "compose":{"services":{"app":{"image":"puqcloud/hello-puq-app:1.0.0"}}}
  }]
}`))
		case "/apps/hello-puq-app/assets/icon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6"/></svg>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer catSrv.Close()

	mgr := NewManager("", "", "", t.TempDir(), seedDir)
	mgr.SetOfficialCatalogURL(catSrv.URL + "/index.json")
	mgr.installed["hello-puq-app"] = &InstalledApp{
		ID:      "hello-puq-app",
		Name:    "Hello PUQ App",
		Version: "1.0.0",
		Manifest: AppManifest{
			ID: "hello-puq-app",
			Windows: []WindowSpec{
				{ID: "main", Title: "Hello", Path: "/", Role: "user", OpenMode: "both", DefaultOpenMode: "window"},
				{ID: "locked", Title: "Locked", Path: "/l", Role: "user", OpenMode: "new_tab", DefaultOpenMode: "new_tab"},
			},
		},
	}
	srv := NewServer(mgr)
	h := srv.Handler()

	// Icon endpoint with CSP
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/hello-puq-app/icon", nil)
	req.Header.Set("X-PUQ-User", "alice")
	req.Header.Set("X-PUQ-Allowed-Apps", "app_center")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("unexpected icon response: %d csp=%q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}

	// Catalog endpoint
	reqCat := httptest.NewRequest(http.MethodGet, "/api/v1/apps/catalog", nil)
	reqCat.Header.Set("X-PUQ-User", "admin")
	reqCat.Header.Set("X-PUQ-Is-Admin", "true")
	recCat := httptest.NewRecorder()
	h.ServeHTTP(recCat, reqCat)
	if recCat.Code != http.StatusOK || !strings.Contains(recCat.Body.String(), `"hello-puq-app"`) {
		t.Fatalf("unexpected catalog response: %d %s", recCat.Code, recCat.Body.String())
	}

	// Settings validation (reject http:// or localhost SSRF)
	reqBadSet := httptest.NewRequest(http.MethodPut, "/api/v1/apps/settings", strings.NewReader(`{"package_sources":[{"name":"bad","url":"http://127.0.0.1/repo"}]}`))
	reqBadSet.Header.Set("X-PUQ-User", "admin")
	reqBadSet.Header.Set("X-PUQ-Is-Admin", "true")
	recBadSet := httptest.NewRecorder()
	h.ServeHTTP(recBadSet, reqBadSet)
	if recBadSet.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-HTTPS/localhost source, got %d", recBadSet.Code)
	}

	// Preferences update on "both" window succeeds; locked window fails
	reqPrefOK := httptest.NewRequest(http.MethodPut, "/api/v1/apps/hello-puq-app/preferences", strings.NewReader(`{"window_open_modes":{"main":"new_tab"}}`))
	reqPrefOK.Header.Set("X-PUQ-User", "admin")
	reqPrefOK.Header.Set("X-PUQ-Is-Admin", "true")
	recPrefOK := httptest.NewRecorder()
	h.ServeHTTP(recPrefOK, reqPrefOK)
	if recPrefOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for preferences update, got %d: %s", recPrefOK.Code, recPrefOK.Body.String())
	}

	reqPrefBad := httptest.NewRequest(http.MethodPut, "/api/v1/apps/hello-puq-app/preferences", strings.NewReader(`{"window_open_modes":{"locked":"window"}}`))
	reqPrefBad.Header.Set("X-PUQ-User", "admin")
	reqPrefBad.Header.Set("X-PUQ-Is-Admin", "true")
	recPrefBad := httptest.NewRecorder()
	h.ServeHTTP(recPrefBad, reqPrefBad)
	if recPrefBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for locked window override, got %d", recPrefBad.Code)
	}

	// Per-window distinct icons + fallback
	mgr.installed["hello-puq-app"].Icons = map[string]AppIconAsset{
		"package":      {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`), MediaType: "image/svg+xml"},
		"window:main":  {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle cx="1" cy="1" r="1"/></svg>`), MediaType: "image/svg+xml"},
		"window:admin": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><polygon points="0,0 1,1 0,1"/></svg>`), MediaType: "image/svg+xml"},
	}
	for winQ, expectSub := range map[string]string{
		"":       "<rect",
		"main":   "<circle",
		"admin":  "<polygon",
		"other":  "<rect",
	} {
		u := "/api/v1/apps/hello-puq-app/icon"
		if winQ != "" {
			u += "?window=" + winQ
		}
		ri := httptest.NewRequest(http.MethodGet, u, nil)
		ri.Header.Set("X-PUQ-User", "alice")
		ri.Header.Set("X-PUQ-Allowed-Apps", "app_center")
		rci := httptest.NewRecorder()
		h.ServeHTTP(rci, ri)
		if rci.Code != http.StatusOK || !strings.Contains(rci.Body.String(), expectSub) {
			t.Fatalf("window=%q expected %q, got %d %s", winQ, expectSub, rci.Code, rci.Body.String())
		}
	}

	// per-user-instance policy endpoint
	mgr.installed["ws"] = &InstalledApp{
		ID:   "ws",
		Name: "WS",
		Manifest: AppManifest{
			ID:             "ws",
			ExecutionMode:  "per-user-instance",
			InstancePolicy: &InstancePolicy{DefaultIdleSleepMinutes: 15, AllowAdminOverride: true, DeleteUserDataOnUserDelete: true},
		},
	}
	rPol := httptest.NewRequest(http.MethodPut, "/api/v1/apps/ws/instance-policy", strings.NewReader(`{"idle_sleep_minutes":30}`))
	rPol.Header.Set("X-PUQ-User", "admin")
	rPol.Header.Set("X-PUQ-Is-Admin", "true")
	recPol := httptest.NewRecorder()
	h.ServeHTTP(recPol, rPol)
	if recPol.Code != http.StatusOK || !strings.Contains(recPol.Body.String(), `"idle_sleep_minutes":30`) {
		t.Fatalf("expected 200 with idle_sleep_minutes=30, got %d %s", recPol.Code, recPol.Body.String())
	}
}

func toStringSlice(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		out = append(out, x.(string))
	}
	return out
}

func TestAllocateAppPortsWithOwnedAndImageClassification(t *testing.T) {
	// Self-owned busy port should be accepted when ownedBySelf matches.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	busyPort := ln.Addr().(*net.TCPAddr).Port

	specs := []PortSpec{{ID: "http_probe", Protocol: "tcp", ContainerPort: 8090, DefaultHostPort: busyPort, Configurable: true}}
	if _, err := AllocateAppPorts(specs, map[string]int{"http_probe": busyPort}, nil); err == nil {
		t.Fatalf("expected busy port %d to fail without ownedBySelf", busyPort)
	}
	assigned, err := AllocateAppPortsWithOwned(specs, map[string]int{"http_probe": busyPort}, nil, map[string]int{"http_probe": busyPort})
	if err != nil || assigned["http_probe"].HostPort != busyPort {
		t.Fatalf("expected owned port %d to succeed, got %+v err=%v", busyPort, assigned, err)
	}

	// Image classification must protect puqnas.scope=user and sleeping app images, while marking unused app images deletable.
	imgs := []docker.ImageSummary{
		{ID: "sha256:appactive", RepoTags: []string{"puqcloud/hello:1.0.0"}, Size: 1000, Labels: map[string]string{"puqnas.scope": "app"}},
		{ID: "sha256:appsleeping", RepoTags: []string{"puqcloud/ws:1.0.0"}, Size: 2000, Labels: map[string]string{"puqnas.scope": "app"}},
		{ID: "sha256:appunused", RepoTags: []string{"puqcloud/probe:1.0.0"}, Size: 3000, Labels: map[string]string{"puqnas.scope": "app"}},
		{ID: "sha256:userimg", RepoTags: []string{"nginx:latest"}, Size: 4000, Labels: map[string]string{"puqnas.scope": "user"}},
	}
	ctrs := []docker.ContainerSummary{
		{ID: "c1", Image: "puqcloud/hello:1.0.0", ImageID: "sha256:appactive", Labels: map[string]string{"puqnas.scope": "app", "puqnas.app_id": "hello"}},
	}
	installed := []*InstalledApp{
		{ID: "hello", Name: "Hello", Compose: ComposeDefinition{Services: map[string]ComposeService{"web": {Image: "puqcloud/hello:1.0.0"}}}},
		{ID: "ws", Name: "WS", Compose: ComposeDefinition{Services: map[string]ComposeService{"ws": {Image: "puqcloud/ws:1.0.0"}}}},
	}
	views := classifyAppImages(imgs, ctrs, installed, map[string]bool{"puqcloud/probe:1.0.0": true})
	byID := map[string]AppImageView{}
	for _, v := range views {
		byID[v.ID] = v
	}
	if byID["sha256:appactive"].Deletable || !byID["sha256:appactive"].InUse {
		t.Fatalf("active app image must be in_use and not deletable: %+v", byID["sha256:appactive"])
	}
	if byID["sha256:appsleeping"].Deletable || !byID["sha256:appsleeping"].InUse {
		t.Fatalf("sleeping installed app image must be protected: %+v", byID["sha256:appsleeping"])
	}
	if !byID["sha256:appunused"].Deletable || byID["sha256:appunused"].Scope != "app" {
		t.Fatalf("unused app image must be deletable and scope=app: %+v", byID["sha256:appunused"])
	}
	if byID["sha256:userimg"].Deletable || !byID["sha256:userimg"].ProtectedUser {
		t.Fatalf("user docker image must be protected_user and never deletable: %+v", byID["sha256:userimg"])
	}

	// Missing slot directory detection in toPublicView.
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	missingSlot := filepath.Join(t.TempDir(), "does-not-exist")
	view := mgr.toPublicView(context.Background(), &InstalledApp{
		ID:          "probe",
		Name:        "Probe",
		Status:      "stopped",
		SlotVolumes: map[string]string{"data": missingSlot},
		Manifest: AppManifest{
			ID:           "probe",
			StorageSlots: []StorageSlotSpec{{ID: "data", Label: "Data", ContainerPath: "/puq/slots/data"}},
		},
	})
	if !view.DataMissing || !view.RepairNeeded {
		t.Fatalf("expected DataMissing=true and RepairNeeded=true, got %+v", view)
	}
}

func TestAppOperationProgressEndpointsAndNotFoundStatus(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.installed["sample-app"] = &InstalledApp{
		ID:      "sample-app",
		Name:    "Sample App",
		Version: "1.0.0",
		Status:  "stopped",
		Manifest: AppManifest{
			ID:   "sample-app",
			Name: "Sample App",
		},
	}
	srv := NewServer(mgr)
	h := srv.Handler()

	// Missing app uninstall must return 404 Not Found.
	reqMissing := httptest.NewRequest(http.MethodDelete, "/api/v1/apps/nonexistent-app?delete_data=false", nil)
	reqMissing.Header.Set("X-PUQ-User", "admin")
	reqMissing.Header.Set("X-PUQ-Is-Admin", "true")
	recMissing := httptest.NewRecorder()
	h.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing app uninstall, got %d (%s)", recMissing.Code, recMissing.Body.String())
	}

	// Uninstall installed app and verify operation progress is recorded.
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/apps/sample-app?delete_data=false", nil)
	reqDel.Header.Set("X-PUQ-User", "admin")
	reqDel.Header.Set("X-PUQ-Is-Admin", "true")
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200 on uninstall, got %d (%s)", recDel.Code, recDel.Body.String())
	}

	reqOp := httptest.NewRequest(http.MethodGet, "/api/v1/apps/sample-app/operation", nil)
	reqOp.Header.Set("X-PUQ-User", "admin")
	reqOp.Header.Set("X-PUQ-Is-Admin", "true")
	recOp := httptest.NewRecorder()
	h.ServeHTTP(recOp, reqOp)
	if recOp.Code != http.StatusOK {
		t.Fatalf("expected 200 on operation progress get, got %d (%s)", recOp.Code, recOp.Body.String())
	}
	var op AppOperationProgress
	if err := json.Unmarshal(recOp.Body.Bytes(), &op); err != nil {
		t.Fatalf("decode operation progress: %v", err)
	}
	if op.Operation != "uninstall" || op.State != "completed" || op.Percent != 100 {
		t.Fatalf("unexpected uninstall operation progress: %+v", op)
	}

	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/apps/operations", nil)
	reqList.Header.Set("X-PUQ-User", "admin")
	reqList.Header.Set("X-PUQ-Is-Admin", "true")
	recList := httptest.NewRecorder()
	h.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), `"sample-app"`) {
		t.Fatalf("expected sample-app in operations list, got %d (%s)", recList.Code, recList.Body.String())
	}
}

func TestSharedMultiContainerGPUAssignmentAndValidation(t *testing.T) {
	// Reject raw /dev paths; accept valid CDI GPU targets.
	if _, err := ValidateAndNormalizeCDIDevices([]string{"/dev/sda"}); err == nil {
		t.Fatal("expected /dev/sda to be rejected by ValidateAndNormalizeCDIDevices")
	}
	norm, err := ValidateAndNormalizeCDIDevices([]string{"nvidia.com/gpu=1", "nvidia.com/gpu=0", "nvidia.com/gpu=1"})
	if err != nil || len(norm) != 2 || norm[0] != "nvidia.com/gpu=0" || norm[1] != "nvidia.com/gpu=1" {
		t.Fatalf("unexpected normalized CDI devices: %v (err=%v)", norm, err)
	}

	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.mu.Lock()
	mgr.installed["app-one"] = &InstalledApp{
		ID:     "app-one",
		Name:   "App One",
		Status: "stopped",
		Manifest: AppManifest{
			ID:             "app-one",
			Name:           "App One",
			Version:        "1.0.0",
			Category:       "Multimedia",
			PrimaryService: "web",
			ExecutionMode:  "shared-service",
			Windows:        []WindowSpec{{ID: "main", Title: "App One", Path: "/", Role: "user"}},
		},
		Compose: ComposeDefinition{
			Services: map[string]ComposeService{"web": {Image: "example/one:1"}},
		},
	}
	mgr.installed["app-two"] = &InstalledApp{
		ID:     "app-two",
		Name:   "App Two",
		Status: "stopped",
		Manifest: AppManifest{
			ID:             "app-two",
			Name:           "App Two",
			Version:        "1.0.0",
			Category:       "Multimedia",
			PrimaryService: "web",
			ExecutionMode:  "shared-service",
			Windows:        []WindowSpec{{ID: "main", Title: "App Two", Path: "/", Role: "user"}},
		},
		Compose: ComposeDefinition{
			Services: map[string]ComposeService{"web": {Image: "example/two:1"}},
		},
	}
	mgr.mu.Unlock()

	// Both apps can simultaneously be assigned the exact same GPU (nvidia.com/gpu=0) without exclusive lock,
	// while app-two also takes GPU 1.
	v1, err := mgr.UpdateAppGPUs(context.Background(), "app-one", []string{"nvidia.com/gpu=0"})
	if err != nil || len(v1.AssignedGPUs) != 1 || v1.AssignedGPUs[0] != "nvidia.com/gpu=0" {
		t.Fatalf("UpdateAppGPUs app-one: %v %+v", err, v1)
	}
	v2, err := mgr.UpdateAppGPUs(context.Background(), "app-two", []string{"nvidia.com/gpu=0", "nvidia.com/gpu=1"})
	if err != nil || len(v2.AssignedGPUs) != 2 {
		t.Fatalf("UpdateAppGPUs app-two: %v %+v", err, v2)
	}
}

func TestAppCenterAndContainerManagerRBAC(t *testing.T) {
	mgr := NewManager("", "", "", t.TempDir(), t.TempDir())
	mgr.mu.Lock()
	mgr.installed["sample-app"] = &InstalledApp{
		ID:     "sample-app",
		Name:   "Sample App",
		Status: "running",
		Manifest: AppManifest{
			ID:             "sample-app",
			Name:           "Sample App",
			Version:        "1.0.0",
			Category:       "Utilities",
			PrimaryService: "web",
			ExecutionMode:  "shared-service",
			Windows: []WindowSpec{
				{ID: "main", Title: "Main", Path: "/", Role: "user"},
				{ID: "admin", Title: "Admin", Path: "/admin", Role: "admin"},
			},
		},
		Icons: map[string]AppIconAsset{
			"package": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), MediaType: "image/svg+xml"},
		},
	}
	mgr.mu.Unlock()
	srv := NewServer(mgr)
	h := srv.Handler()

	// 1. Unauthenticated requests -> 401
	for _, path := range []string{"/api/v1/apps/catalog", "/api/v1/apps", "/api/v1/docker/overview"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET %s expected 401, got %d", path, rec.Code)
		}
	}

	// 2. Non-admin without app_center -> 404 on App Center endpoints
	appCenterEndpoints := []string{
		"/api/v1/apps/catalog",
		"/api/v1/apps/seeds",
		"/api/v1/apps/licenses",
		"/api/v1/apps/images",
		"/api/v1/apps/operations",
		"/api/v1/apps/gpus",
		"/api/v1/apps/catalog/sample-app/eula",
		"/api/v1/apps/catalog/sample-app/icon",
		"/api/v1/apps/sample-app/icon",
		"/api/v1/apps/sample-app/tray-icon",
	}
	for _, path := range appCenterEndpoints {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-PUQ-User", "alice")
		req.Header.Set("X-PUQ-Is-Admin", "false")
		req.Header.Set("X-PUQ-Allowed-Apps", "web_ui,file_manager")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("non-admin without app_center GET %s expected 404, got %d (%s)", path, rec.Code, rec.Body.String())
		}
	}

	// 3. Non-admin with app_center -> 200 on reads, 403 on admin-only install/uninstall
	reqSeeds := httptest.NewRequest(http.MethodGet, "/api/v1/apps/seeds", nil)
	reqSeeds.Header.Set("X-PUQ-User", "alice")
	reqSeeds.Header.Set("X-PUQ-Is-Admin", "false")
	reqSeeds.Header.Set("X-PUQ-Allowed-Apps", "web_ui,app_center")
	recSeeds := httptest.NewRecorder()
	h.ServeHTTP(recSeeds, reqSeeds)
	if recSeeds.Code != http.StatusOK {
		t.Fatalf("non-admin with app_center GET /api/v1/apps/seeds expected 200, got %d", recSeeds.Code)
	}

	reqInst := httptest.NewRequest(http.MethodPost, "/api/v1/apps/install", strings.NewReader(`{"seed_id":"sample-app"}`))
	reqInst.Header.Set("X-PUQ-User", "alice")
	reqInst.Header.Set("X-PUQ-Is-Admin", "false")
	reqInst.Header.Set("X-PUQ-Allowed-Apps", "web_ui,app_center")
	recInst := httptest.NewRecorder()
	h.ServeHTTP(recInst, reqInst)
	if recInst.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/v1/apps/install expected 403, got %d", recInst.Code)
	}

	// 4. Non-admin GET /api/v1/apps filters out unpermitted apps and admin windows
	reqAppsNone := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
	reqAppsNone.Header.Set("X-PUQ-User", "alice")
	reqAppsNone.Header.Set("X-PUQ-Is-Admin", "false")
	reqAppsNone.Header.Set("X-PUQ-Allowed-Apps", "web_ui")
	recAppsNone := httptest.NewRecorder()
	h.ServeHTTP(recAppsNone, reqAppsNone)
	if recAppsNone.Code != http.StatusOK || strings.Contains(recAppsNone.Body.String(), `"sample-app"`) {
		t.Fatalf("expected empty filtered apps for alice without app perm, got %d %s", recAppsNone.Code, recAppsNone.Body.String())
	}

	reqAppsWin := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
	reqAppsWin.Header.Set("X-PUQ-User", "alice")
	reqAppsWin.Header.Set("X-PUQ-Is-Admin", "false")
	reqAppsWin.Header.Set("X-PUQ-Allowed-Apps", "web_ui,app:sample-app:main")
	recAppsWin := httptest.NewRecorder()
	h.ServeHTTP(recAppsWin, reqAppsWin)
	if recAppsWin.Code != http.StatusOK || !strings.Contains(recAppsWin.Body.String(), `"sample-app"`) || strings.Contains(recAppsWin.Body.String(), `"/admin"`) {
		t.Fatalf("expected only main window for alice, got %d %s", recAppsWin.Code, recAppsWin.Body.String())
	}

	// 5. requireContainerManagerOrAdmin must reject empty X-PUQ-Allowed-Apps for non-admin
	reqCM := httptest.NewRequest(http.MethodGet, "/api/v1/docker/overview", nil)
	reqCM.Header.Set("X-PUQ-User", "alice")
	reqCM.Header.Set("X-PUQ-Is-Admin", "false")
	recCM := httptest.NewRecorder()
	h.ServeHTTP(recCM, reqCM)
	if recCM.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when X-PUQ-Allowed-Apps is empty for non-admin, got %d", recCM.Code)
	}

	// 6. Guest mutations rejected
	reqGuest := httptest.NewRequest(http.MethodPost, "/api/v1/docker/projects", strings.NewReader(`{}`))
	reqGuest.Header.Set("X-PUQ-User", "guest")
	reqGuest.Header.Set("X-PUQ-Is-Admin", "false")
	reqGuest.Header.Set("X-PUQ-Allowed-Apps", "container_manager")
	recGuest := httptest.NewRecorder()
	h.ServeHTTP(recGuest, reqGuest)
	if recGuest.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for guest mutation, got %d", recGuest.Code)
	}
}

func TestAppPlatformSecurityAndTaskCallbacks(t *testing.T) {
	// 1. sanitizeProxyDetail strips internal host paths and socket details
	raw := "dial unix /run/puqnas/apps/hello/app.sock: connect: connection refused (/mnt/volumes/vol1)"
	sanitized := sanitizeProxyDetail(raw)
	if strings.Contains(sanitized, "/run/puqnas") || strings.Contains(sanitized, "/mnt/") || strings.Contains(sanitized, "dial unix") {
		t.Fatalf("expected sanitized detail to strip internal paths, got %q", sanitized)
	}

	// 2. normalizeOverlapPolicy accepts skip, queue, cancel_previous and rejects invalid
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "skip", true},
		{"skip", "skip", true},
		{"QUEUE", "queue", true},
		{"cancel_previous", "cancel_previous", true},
		{"invalid_policy", "", false},
	} {
		got, err := normalizeOverlapPolicy(tc.in)
		if (err == nil) != tc.ok {
			t.Fatalf("normalizeOverlapPolicy(%q) err=%v wantOk=%v", tc.in, err, tc.ok)
		}
		if tc.ok && got != tc.want {
			t.Fatalf("normalizeOverlapPolicy(%q)=%q want=%q", tc.in, got, tc.want)
		}
	}

	// 3. InvokeAppTaskCallback calls /_puq/v1/tasks/{id}/{action} over unix socket
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "app.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var calledPath string
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calledPath = r.Method + " " + r.URL.Path
			w.WriteHeader(http.StatusOK)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	if err := InvokeAppTaskCallback(context.Background(), sockPath, "task-42", "run"); err != nil {
		t.Fatalf("InvokeAppTaskCallback failed: %v", err)
	}
	if calledPath != "POST /_puq/v1/tasks/task-42/run" {
		t.Fatalf("unexpected callback request: %q", calledPath)
	}
}

func TestStartBackgroundOpPreservesJobIDAndLogs(t *testing.T) {
	mgr := &Manager{
		ops:         make(map[string]AppOperationProgress),
		opsLastEmit: make(map[string]time.Time),
	}
	jobID := mgr.StartBackgroundOp("demo-app", "Demo App", "install", "Preparing installation...")
	if jobID == "" {
		t.Fatal("expected non-empty job id")
	}
	mgr.startOpProgress("demo-app", "Demo App", "install", 6, "validating", "Fetching catalog manifest...")
	mgr.appendOpLog("demo-app", "Validated manifest v1.0.0")
	mgr.updateOpProgress("demo-app", "engine", "Preparing Docker Engine...", 2, 6, 20, "", 0, 0, true)
	mgr.completeOpProgress("demo-app", "Application installed and ready.")

	op, ok := mgr.GetOperationProgress("demo-app")
	if !ok {
		t.Fatal("expected operation progress")
	}
	if op.JobID != jobID {
		t.Fatalf("expected preserved JobID %q, got %q", jobID, op.JobID)
	}
	if op.State != "completed" || op.Percent != 100 {
		t.Fatalf("unexpected final state: %+v", op)
	}
	if len(op.Logs) < 5 {
		t.Fatalf("expected detailed operation logs, got %v", op.Logs)
	}
}

func TestDeleteAndPruneMultiTagAppImages(t *testing.T) {
	sockDir := t.TempDir()
	dockerSock := filepath.Join(sockDir, "docker.sock")
	ln, err := net.Listen("unix", dockerSock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	tags := map[string]bool{
		"puqcloud/puq-nas-app-backup-center:1.1.0-dev": true,
		"puqcloud/puq-nas-app-backup-center:dev":       true,
	}
	imageID := "sha256:5931bf92b2aac13457d79dedff234754362b68b88e30ea84c016906aa5ceda50"
	imagePresent := true

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/_ping":
				_, _ = w.Write([]byte("OK"))
			case r.Method == http.MethodGet && r.URL.Path == "/images/json":
				var list []docker.ImageSummary
				if imagePresent {
					var repoTags []string
					for tag := range tags {
						repoTags = append(repoTags, tag)
					}
					sort.Strings(repoTags)
					list = append(list, docker.ImageSummary{
						ID:       imageID,
						RepoTags: repoTags,
						Labels:   map[string]string{"puqnas.scope": "app"},
						Size:     130 << 20,
						Created:  time.Now().Unix(),
					})
				}
				_ = json.NewEncoder(w).Encode(list)
			case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
				_ = json.NewEncoder(w).Encode([]docker.ContainerSummary{})
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/images/"):
				ref := strings.TrimPrefix(r.URL.Path, "/images/")
				force := r.URL.Query().Get("force") == "true"
				if !imagePresent {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"No such image"}`))
					return
				}
				if tags[ref] {
					delete(tags, ref)
					if len(tags) == 0 {
						imagePresent = false
					}
					_ = json.NewEncoder(w).Encode([]map[string]string{{"Untagged": ref}})
					return
				}
				if ref == imageID {
					if len(tags) > 1 && !force {
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"message":"conflict: unable to delete image (must be forced) - image is referenced in multiple repositories"}`))
						return
					}
					tags = map[string]bool{}
					imagePresent = false
					_ = json.NewEncoder(w).Encode([]map[string]string{{"Deleted": imageID}})
					return
				}
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	mgr := &Manager{
		engine:    docker.NewEngineClient(dockerSock),
		installed: make(map[string]*InstalledApp),
	}
	if err := mgr.DeleteAppImage(context.Background(), imageID); err != nil {
		t.Fatalf("DeleteAppImage failed for multi-tag image: %v", err)
	}
	if imagePresent {
		t.Fatal("expected multi-tag image to be deleted")
	}

	// Re-seed two tags and verify PruneUnusedAppImages also removes it cleanly.
	tags = map[string]bool{
		"puqcloud/puq-nas-app-backup-center:1.1.0-dev": true,
		"puqcloud/puq-nas-app-backup-center:dev":       true,
	}
	imagePresent = true
	res, err := mgr.PruneUnusedAppImages(context.Background())
	if err != nil {
		t.Fatalf("PruneUnusedAppImages failed: %v", err)
	}
	if res.RemovedCount != 1 || imagePresent {
		t.Fatalf("expected 1 pruned image, got %+v (imagePresent=%v)", res, imagePresent)
	}
}

func TestReconcileStaleDefaultAppsVolume(t *testing.T) {
	mgr := &Manager{
		cfg: AppsConfig{
			DefaultAppsVolumeID: "va931109d",
		},
	}

	// 1. Pre-unlock / empty volumes list must preserve DefaultAppsVolumeID.
	mgr.reconcileStaleDefaultAppsVolume(storage.StorageLocationsOverview{})
	if mgr.cfg.DefaultAppsVolumeID != "va931109d" {
		t.Fatalf("expected DefaultAppsVolumeID preserved when volumes empty, got %q", mgr.cfg.DefaultAppsVolumeID)
	}

	// 2. When no mounted volumes exist yet, DefaultAppsVolumeID must also be preserved.
	mgr.reconcileStaleDefaultAppsVolume(storage.StorageLocationsOverview{
		Volumes: []storage.StorageLocationVolumeView{
			{VolumeID: "v49f3101e", Name: "Volume 1", Mounted: false},
		},
	})
	if mgr.cfg.DefaultAppsVolumeID != "va931109d" {
		t.Fatalf("expected DefaultAppsVolumeID preserved when no volume is mounted, got %q", mgr.cfg.DefaultAppsVolumeID)
	}

	// 3. When mounted volumes exist and none match DefaultAppsVolumeID, clear it.
	mgr.reconcileStaleDefaultAppsVolume(storage.StorageLocationsOverview{
		Volumes: []storage.StorageLocationVolumeView{
			{VolumeID: "v49f3101e", Name: "Volume 1", Mounted: true, MountPath: "/mnt/volumes/v49f3101e"},
		},
	})
	if mgr.cfg.DefaultAppsVolumeID != "" {
		t.Fatalf("expected stale DefaultAppsVolumeID cleared, got %q", mgr.cfg.DefaultAppsVolumeID)
	}

	// 4. Valid DefaultAppsVolumeID (whether mounted or unmounted alongside another mounted volume) is preserved.
	mgr.cfg.DefaultAppsVolumeID = "v-valid"
	mgr.reconcileStaleDefaultAppsVolume(storage.StorageLocationsOverview{
		Volumes: []storage.StorageLocationVolumeView{
			{VolumeID: "v49f3101e", Name: "Volume 1", Mounted: true, MountPath: "/mnt/volumes/v49f3101e"},
			{VolumeID: "v-valid", Name: "Volume 2", Mounted: false},
		},
	})
	if mgr.cfg.DefaultAppsVolumeID != "v-valid" {
		t.Fatalf("expected valid DefaultAppsVolumeID preserved, got %q", mgr.cfg.DefaultAppsVolumeID)
	}
}
