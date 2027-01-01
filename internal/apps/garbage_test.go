// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/puqcloud/puq-nas/internal/docker"
)

func TestAppStorageLedgerAndGarbageCollector(t *testing.T) {
	tmp := t.TempDir()
	vol1 := filepath.Join(tmp, "mnt/volumes/v1")
	runBase := filepath.Join(tmp, "run/apps")

	appRoot := filepath.Join(vol1, "@puq-apps/demo-app")
	slotDir := filepath.Join(appRoot, "slots/data")
	snapDir := filepath.Join(vol1, "@puq-apps/.snapshots/demo-app-pre-1.0.0")
	shareDir := filepath.Join(vol1, "@shares/Docs")
	ghostDir := filepath.Join(vol1, "@puq-apps/ghost-thirdparty-app/slots/cache")
	ghostRuntime := filepath.Join(runBase, "ghost-thirdparty-app")

	for _, d := range []string{slotDir, snapDir, shareDir, ghostDir, ghostRuntime} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(slotDir, "data.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "snap.bin"), make([]byte, 512), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shareDir, "important.txt"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ghostDir, "leftover.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		runBaseDir:    runBase,
		installed:     make(map[string]*InstalledApp),
		storageLedger: make(map[string]*AppStorageLedgerEntry),
	}

	app := &InstalledApp{
		ID:      "demo-app",
		Name:    "Demo App",
		Version: "1.1.0",
		Manifest: AppManifest{
			ID:        "demo-app",
			Name:      "Demo App",
			Developer: "ThirdParty",
		},
		SlotVolumes: map[string]string{
			"data": slotDir,
		},
		SlotVolumeIDs: map[string]string{
			"data": "v1",
		},
		SharedFolderMounts: map[string]string{
			"docs": shareDir,
		},
		RollbackSnapshot: &AppRollbackInfo{
			PrevVersion:  "1.0.0",
			SnapshotPath: snapDir,
		},
	}

	// 1. Record app footprint while installed, then simulate uninstall with deleteData=false.
	mgr.syncInstalledAppFootprint(app)
	mgr.markAppUninstalledInLedger(app, false)

	ctx := context.Background()
	ov, err := mgr.ScanAppGarbage(ctx)
	if err != nil {
		t.Fatalf("ScanAppGarbage: %v", err)
	}
	if ov.OrphanAppsCount != 2 {
		t.Fatalf("expected 2 orphan app groups (demo-app + ghost-thirdparty-app), got %d: %+v", ov.OrphanAppsCount, ov.Groups)
	}
	if ov.ProtectedRefsCount != 1 {
		t.Fatalf("expected 1 protected shared folder reference, got %d", ov.ProtectedRefsCount)
	}
	if ov.ReclaimableBytes < 2048+512+4096 {
		t.Fatalf("expected reclaimable bytes >= 6656, got %d", ov.ReclaimableBytes)
	}

	// 2. Clean all deletable orphaned data; shared folder must remain untouched.
	res, err := mgr.CleanAppGarbage(ctx, nil, nil, true)
	if err != nil {
		t.Fatalf("CleanAppGarbage: %v", err)
	}
	if res.RemovedCount < 3 {
		t.Fatalf("expected >= 3 removed paths (appRoot, snap, ghostRoot/runtime), got %d (%v)", res.RemovedCount, res.RemovedPaths)
	}
	if _, err := os.Stat(appRoot); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted", appRoot)
	}
	if _, err := os.Stat(snapDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted", snapDir)
	}
	if _, err := os.Stat(filepath.Join(vol1, "@puq-apps/ghost-thirdparty-app")); !os.IsNotExist(err) {
		t.Fatalf("expected ghost-thirdparty-app to be deleted")
	}
	if _, err := os.Stat(filepath.Join(shareDir, "important.txt")); err != nil {
		t.Fatalf("expected protected shared folder file to remain intact: %v", err)
	}

	// 3. Dismiss the remaining shared folder notice.
	if err := mgr.DismissAppGarbageRefs(nil, []string{"demo-app"}); err != nil {
		t.Fatalf("DismissAppGarbageRefs: %v", err)
	}
	ov2, err := mgr.ScanAppGarbage(ctx)
	if err != nil {
		t.Fatalf("ScanAppGarbage after dismiss: %v", err)
	}
	if len(ov2.Groups) != 0 || ov2.ReclaimableItemsCount != 0 || ov2.ProtectedRefsCount != 0 {
		t.Fatalf("expected 0 remaining garbage items after clean+dismiss, got %+v", ov2)
	}
}

func TestDockerOrphanBuildContainersAndDependentParentImagePrune(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "puq-dk-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "docker.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	const (
		parentID = "sha256:72fd06a5dd05d7cb31d0fa2a125e89eecc16fbff26acf95bbd2762cdcfb5af38"
		childID  = "sha256:0f3c031ef794fe1cffba7f6d6c4424378ecebef0065e7ccbec04b5f830789c5a"
		userID   = "sha256:1ee6c31b82039c826580f846927c8a7150b5a7f828225f033abbef92b2e9c10a"
		buildCtr = "63eced7b5dd146cd990db7768d0423eaeb7b2e2f7af178da37f65f857b7611c4"
		userCtr  = "ed9cffbbc4ca8b4a6bc01299919ecc850b99aedd5e574067f35296e80b65fb3a"
	)

	var mu sync.Mutex
	hasBuildCtr := true
	hasChildImg := true
	hasParentImg := true
	parentTags := []string{"golang:1.23-alpine"}

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/images/json":
				var imgs []docker.ImageSummary
				if hasParentImg {
					imgs = append(imgs, docker.ImageSummary{ID: parentID, RepoTags: parentTags, Created: 1000, Size: 246135626})
				}
				if hasChildImg {
					imgs = append(imgs, docker.ImageSummary{ID: childID, RepoTags: []string{}, Created: 2000, Size: 259586725})
				}
				imgs = append(imgs, docker.ImageSummary{ID: userID, RepoTags: []string{"nginx:alpine"}, Created: 1500, Size: 45000000, Labels: map[string]string{"puqnas.scope": "user"}})
				_ = json.NewEncoder(w).Encode(imgs)
			case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
				var ctrs []docker.ContainerSummary
				if hasBuildCtr {
					ctrs = append(ctrs, docker.ContainerSummary{
						ID:      buildCtr,
						Names:   []string{"/dazzling_ardinghelli"},
						Image:   childID,
						ImageID: childID,
						State:   "exited",
					})
				}
				ctrs = append(ctrs, docker.ContainerSummary{
					ID:      userCtr,
					Names:   []string{"/test-test_web-1"},
					Image:   "nginx:alpine",
					ImageID: userID,
					State:   "running",
					Labels:  map[string]string{"puqnas.scope": "user", "com.docker.compose.project": "test"},
				})
				_ = json.NewEncoder(w).Encode(ctrs)
			case r.Method == http.MethodDelete && r.URL.Path == "/containers/"+buildCtr:
				hasBuildCtr = false
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/images/prune":
				var deleted []map[string]string
				var reclaimed uint64
				if hasChildImg && !hasBuildCtr {
					hasChildImg = false
					deleted = append(deleted, map[string]string{"Deleted": childID})
					reclaimed += 259586725
				}
				_ = json.NewEncoder(w).Encode(docker.ImagePruneResult{ImagesDeleted: deleted, SpaceReclaimed: reclaimed})
			case r.Method == http.MethodPost && r.URL.Path == "/build/prune":
				_ = json.NewEncoder(w).Encode(map[string]any{"SpaceReclaimed": 0})
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/images/"):
				rawRef := strings.TrimPrefix(r.URL.Path, "/images/")
				ref, _ := url.PathUnescape(rawRef)
				if ref == "golang:1.23-alpine" && len(parentTags) > 0 {
					parentTags = nil
					if !hasChildImg {
						hasParentImg = false
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]string{{"Untagged": "golang:1.23-alpine"}})
					return
				}
				if ref == parentID {
					if !hasParentImg {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if hasChildImg {
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"message":"conflict: unable to delete 72fd06a5dd05 (cannot be forced) - image has dependent child images"}`))
						return
					}
					hasParentImg = false
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]string{{"Deleted": parentID}})
					return
				}
				if ref == childID {
					if !hasChildImg {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if hasBuildCtr {
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"message":"conflict: unable to delete 0f3c031ef794 - container is using its referenced image"}`))
						return
					}
					hasChildImg = false
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]string{{"Deleted": childID}})
					return
				}
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	mgr := &Manager{
		engine:        docker.NewEngineClient(sockPath),
		installed:     make(map[string]*InstalledApp),
		storageLedger: make(map[string]*AppStorageLedgerEntry),
	}

	ctx := context.Background()
	ov, err := mgr.ListAppImages(ctx)
	if err != nil {
		t.Fatalf("ListAppImages: %v", err)
	}
	if ov.ReclaimableCount != 2 {
		t.Fatalf("expected 2 reclaimable images (child + parent) after ignoring orphan sha256 build container, got %d: %+v", ov.ReclaimableCount, ov.Images)
	}

	res, err := mgr.CleanAppGarbage(ctx, nil, nil, true)
	if err != nil {
		t.Fatalf("CleanAppGarbage: %v", err)
	}
	if res.RemovedCount == 0 || res.ReclaimedBytes == 0 {
		t.Fatalf("expected positive removed count and reclaimed bytes, got %+v", res)
	}

	mu.Lock()
	leftBuild, leftChild, leftParent := hasBuildCtr, hasChildImg, hasParentImg
	mu.Unlock()
	if leftBuild || leftChild || leftParent {
		t.Fatalf("expected build container, child image, and parent image all deleted; got build=%v child=%v parent=%v", leftBuild, leftChild, leftParent)
	}

	ovAfter, err := mgr.ScanAppGarbage(ctx)
	if err != nil {
		t.Fatalf("ScanAppGarbage after clean: %v", err)
	}
	if ovAfter.ReclaimableItemsCount != 0 {
		t.Fatalf("expected 0 remaining garbage items after clean, got %+v", ovAfter)
	}
}
