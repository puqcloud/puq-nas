// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func TestBuildLocationOverviewAndEligibility(t *testing.T) {
	cfg := StorageLocationsConfig{
		Roles:           map[string]string{RoleUserHome: "vol-1"},
		UserHomeEnabled: true,
	}
	ov := StorageOverview{
		Pools: []PoolView{
			{PoolRecord: PoolRecord{ID: "pool-1", Name: "Main Pool"}, HealthStatus: "healthy"},
			{PoolRecord: PoolRecord{ID: "pool-2", Name: "Bad Pool"}, HealthStatus: "degraded"},
		},
		Volumes: []VolumeView{
			{
				VolumeRecord:     VolumeRecord{ID: "vol-1", PoolID: "pool-1", Name: "Vol 1", MountPath: t.TempDir(), FSType: "btrfs", Encryption: "luks2"},
				Mounted:          true,
				PoolHealthStatus: "healthy",
				TotalBytes:       100 << 30,
				FreeBytes:        80 << 30,
			},
			{
				VolumeRecord:     VolumeRecord{ID: "vol-2", PoolID: "pool-1", Name: "Vol 2 Locked", MountPath: "/mnt/volumes/vol-2"},
				Mounted:          false,
				PoolHealthStatus: "healthy",
			},
			{
				VolumeRecord:     VolumeRecord{ID: "vol-3", PoolID: "pool-2", Name: "Vol 3 Degraded", MountPath: "/mnt/volumes/vol-3"},
				Mounted:          true,
				PoolHealthStatus: "degraded",
			},
		},
		SSDCaches: []SSDCacheStatus{
			{SSDCacheRecord: SSDCacheRecord{ID: "cache-1", VolumeID: "vol-1", Mode: "readwrite"}, Status: "Healthy"},
		},
	}

	locOv := buildLocationOverviewFromStorage(cfg, ov, nil)
	if len(locOv.Roles) != 7 {
		t.Fatalf("expected 7 roles, got %d", len(locOv.Roles))
	}
	if locOv.Roles[0].Role != RoleUserHome || locOv.Roles[0].Status != "configured" || !locOv.Roles[0].UserHomeEnabled {
		t.Fatalf("unexpected user_home role view: %+v", locOv.Roles[0])
	}
	for _, idx := range []int{1, 2, 3, 4, 5} {
		if locOv.Roles[idx].Status != "unassigned" {
			t.Fatalf("expected role[%d] (%s) unassigned, got %+v", idx, locOv.Roles[idx].Role, locOv.Roles[idx])
		}
	}

	if !locOv.Volumes[0].Eligible || !locOv.Volumes[0].HasSSDCache || locOv.Volumes[0].CacheMode != "readwrite" {
		t.Fatalf("expected vol-1 eligible with cache, got %+v", locOv.Volumes[0])
	}
	if locOv.Volumes[1].Eligible || !strings.Contains(strings.ToLower(locOv.Volumes[1].IneligibleReason), "locked") {
		t.Fatalf("expected vol-2 locked ineligibility, got %+v", locOv.Volumes[1])
	}
	if !locOv.Volumes[2].Eligible {
		t.Fatalf("expected mounted degraded vol-3 to remain eligible for storage locations, got %+v", locOv.Volumes[2])
	}
	// Crashed volume must remain ineligible.
	crashedOv := ov
	crashedOv.Volumes = append([]VolumeView(nil), ov.Volumes...)
	crashedOv.Volumes[2].PoolHealthStatus = "crashed"
	crashedLocOv := buildLocationOverviewFromStorage(cfg, crashedOv, nil)
	if crashedLocOv.Volumes[2].Eligible || !strings.Contains(strings.ToLower(crashedLocOv.Volumes[2].IneligibleReason), "crashed") {
		t.Fatalf("expected vol-3 crashed ineligibility, got %+v", crashedLocOv.Volumes[2])
	}
}

func TestLocationsConfigVaultRoundTrip(t *testing.T) {
	rt := newTestVaultRuntime(t, map[string][]byte{
		"pools.json": []byte(`{"pools":[],"volumes":[]}`),
	})
	m := NewManager(rt)

	cfg, err := m.loadLocationsConfig()
	if err != nil {
		t.Fatalf("load default locations config: %v", err)
	}
	if len(cfg.Roles) != 0 || cfg.UserHomeEnabled {
		t.Fatalf("expected empty initial config, got %+v", cfg)
	}

	cfg.Roles[RoleUserHome] = "vol-a"
	cfg.Roles[RoleSystemApps] = "vol-a"
	cfg.UserHomeEnabled = true
	if err := m.saveLocationsConfig(cfg); err != nil {
		t.Fatalf("saveLocationsConfig: %v", err)
	}

	m2 := NewManager(rt)
	reloaded, err := m2.loadLocationsConfig()
	if err != nil {
		t.Fatalf("reload locations config: %v", err)
	}
	if reloaded.Roles[RoleUserHome] != "vol-a" || reloaded.Roles[RoleSystemApps] != "vol-a" || !reloaded.UserHomeEnabled {
		t.Fatalf("unexpected reloaded config: %+v", reloaded)
	}
}

func TestRunLocationMigrationSuccess(t *testing.T) {
	rt := newTestVaultRuntime(t, map[string][]byte{
		"pools.json":             []byte(`{"pools":[],"volumes":[]}`),
		"storage-locations.json": []byte(`{"roles":{"user_home":"vol-src"},"user_home_enabled":true}`),
	})
	m := NewManager(rt)

	srcMount := t.TempDir()
	dstMount := t.TempDir()
	srcRole := filepath.Join(srcMount, "@homes")
	if err := os.MkdirAll(filepath.Join(srcRole, "alice", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRole, "alice", "profile.txt"), []byte("hello puq-nas"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRole, "alice", "nested", "data.bin"), []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("profile.txt", filepath.Join(srcRole, "alice", "current.lnk")); err != nil {
		t.Fatal(err)
	}

	totalBytes, totalFiles, err := dirUsage(srcRole)
	if err != nil {
		t.Fatalf("dirUsage: %v", err)
	}

	spec, _ := lookupRoleSpec(RoleUserHome)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	job := &LocationMigrationJob{
		ID:               "mig-test1",
		Role:             RoleUserHome,
		RoleLabel:        spec.Label,
		Subvolume:        spec.Subvolume,
		SourceVolumeID:   "vol-src",
		SourceVolumeName: "Vol Src",
		SourcePath:       srcRole,
		TargetVolumeID:   "vol-dst",
		TargetVolumeName: "Vol Dst",
		TargetPath:       filepath.Join(dstMount, spec.Subvolume),
		Phase:            migrationPhasePreparing,
		Status:           migrationStatusRunning,
		TotalBytes:       totalBytes,
		TotalFiles:       totalFiles,
		StartedAt:        time.Now().UTC().Format(time.RFC3339),
		CanCancel:        true,
	}
	m.locMu.Lock()
	m.activeMigration = job
	m.migrationCancel = cancel
	m.locMu.Unlock()

	m.runLocationMigration(ctx, job.ID, spec, srcMount, dstMount, "vol-dst")

	got, err := m.GetLocationMigration("mig-test1")
	if err != nil {
		t.Fatalf("GetLocationMigration: %v", err)
	}
	if got.Status != migrationStatusCompleted || got.Phase != migrationPhaseCompleted || got.Percent != 100 {
		t.Fatalf("expected completed migration, got %+v", got)
	}

	// Verify copied content and symlink on target.
	dstData, err := os.ReadFile(filepath.Join(dstMount, "@homes", "alice", "profile.txt"))
	if err != nil || string(dstData) != "hello puq-nas" {
		t.Fatalf("expected target file preserved, got %q err=%v", string(dstData), err)
	}
	linkVal, err := os.Readlink(filepath.Join(dstMount, "@homes", "alice", "current.lnk"))
	if err != nil || linkVal != "profile.txt" {
		t.Fatalf("expected target symlink preserved, got %q err=%v", linkVal, err)
	}

	// Source must be removed after successful switch.
	if _, err := os.Stat(srcRole); !os.IsNotExist(err) {
		t.Fatalf("expected source dir removed after completion, err=%v", err)
	}

	// Vault must point to new volume and keep history.
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		t.Fatalf("loadLocationsConfig: %v", err)
	}
	if cfg.Roles[RoleUserHome] != "vol-dst" {
		t.Fatalf("expected switched role to vol-dst, got %q", cfg.Roles[RoleUserHome])
	}
	if len(cfg.History) != 1 || cfg.History[0].Status != migrationStatusCompleted {
		t.Fatalf("expected completed history record, got %+v", cfg.History)
	}
}

func TestRunLocationMigrationCancelPreservesSource(t *testing.T) {
	rt := newTestVaultRuntime(t, map[string][]byte{
		"storage-locations.json": []byte(`{"roles":{"system_apps":"vol-src"}}`),
	})
	m := NewManager(rt)

	srcMount := t.TempDir()
	dstMount := t.TempDir()
	srcRole := filepath.Join(srcMount, "@puq-system")
	if err := os.MkdirAll(srcRole, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRole, "driver.ko"), []byte("kernel-blob"), 0o644); err != nil {
		t.Fatal(err)
	}

	spec, _ := lookupRoleSpec(RoleSystemApps)
	ctx, cancel := context.WithCancel(context.Background())

	job := &LocationMigrationJob{
		ID:               "mig-cancel1",
		Role:             RoleSystemApps,
		RoleLabel:        spec.Label,
		Subvolume:        spec.Subvolume,
		SourceVolumeID:   "vol-src",
		SourceVolumeName: "Vol Src",
		SourcePath:       srcRole,
		TargetVolumeID:   "vol-dst",
		TargetVolumeName: "Vol Dst",
		TargetPath:       filepath.Join(dstMount, spec.Subvolume),
		Phase:            migrationPhasePreparing,
		Status:           migrationStatusRunning,
		TotalBytes:       11,
		TotalFiles:       1,
		StartedAt:        time.Now().UTC().Format(time.RFC3339),
		CanCancel:        true,
	}
	m.locMu.Lock()
	m.activeMigration = job
	m.migrationCancel = cancel
	m.locMu.Unlock()

	if err := m.CancelLocationMigration("mig-cancel1"); err != nil {
		t.Fatalf("CancelLocationMigration: %v", err)
	}
	m.runLocationMigration(ctx, job.ID, spec, srcMount, dstMount, "vol-dst")

	got, err := m.GetLocationMigration("mig-cancel1")
	if err != nil {
		t.Fatalf("GetLocationMigration: %v", err)
	}
	if got.Status != migrationStatusCancelled {
		t.Fatalf("expected cancelled status, got %+v", got)
	}

	// Source file must remain intact; staging dir must be removed; role stays vol-src.
	if raw, err := os.ReadFile(filepath.Join(srcRole, "driver.ko")); err != nil || string(raw) != "kernel-blob" {
		t.Fatalf("source data lost on cancel: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstMount, ".puqnas-migrate-mig-cancel1")); !os.IsNotExist(err) {
		t.Fatalf("staging directory should be removed on cancel, err=%v", err)
	}
	cfg, err := m.loadLocationsConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Roles[RoleSystemApps] != "vol-src" {
		t.Fatalf("role should remain vol-src after cancel, got %q", cfg.Roles[RoleSystemApps])
	}
}

func TestPowerPreflightIncludesActiveMigration(t *testing.T) {
	m := NewManager(nil)
	m.locMu.Lock()
	m.activeMigration = &LocationMigrationJob{
		ID:               "mig-pf",
		Role:             RoleDefaultApps,
		RoleLabel:        "Default Applications",
		TargetVolumeName: "Vol 2",
		Phase:            migrationPhaseCopying,
		Status:           migrationStatusRunning,
		Percent:          42.5,
	}
	m.locMu.Unlock()

	pf := m.PowerPreflight()
	if pf.CanPowerAction {
		t.Fatal("expected CanPowerAction=false during active storage location migration")
	}
	found := false
	for _, ct := range pf.CriticalTasks {
		if ct.Operation == "migrate_location" && ct.Target == "Vol 2" && ct.Percent == 42.5 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected migrate_location in critical_tasks, got %+v", pf.CriticalTasks)
	}
}

func newUnlockedTestVaultRuntime(t *testing.T, initial map[string][]byte) *runtime.Manager {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "system.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen uds: %v", err)
	}
	var mu sync.Mutex
	files := make(map[string][]byte, len(initial))
	for k, v := range initial {
		files[k] = append([]byte(nil), v...)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/v1/vault/key" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"locked":false,"master_key":"test-master-key"}`))
				return
			}
			if r.URL.Path != "/internal/v1/vault/file" {
				http.NotFound(w, r)
				return
			}
			rel := r.URL.Query().Get("path")
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case http.MethodGet:
				data, ok := files[rel]
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
			case http.MethodPut:
				body, _ := io.ReadAll(r.Body)
				files[rel] = body
				w.WriteHeader(http.StatusOK)
			default:
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return runtime.NewRemoteManager(t.TempDir(), sockPath)
}

func TestVolumeAndPoolRemovalBlockedAndUnassign(t *testing.T) {
	rt := newUnlockedTestVaultRuntime(t, map[string][]byte{
		"pools.json":             []byte(`{"pools":[{"id":"p1","name":"Main Pool"}],"volumes":[{"id":"v1","pool_id":"p1","name":"Main Vol","lv_path":"/dev/nonexistent/lv1","mapper_name":"puq_nonexistent","mount_path":"/tmp/nonexistent-mnt"}]}`),
		"storage-locations.json": []byte(`{"roles":{"user_home":"v1","system_logs":"v1"},"user_home_enabled":true}`),
	})
	m := NewManager(rt)

	if err := m.RemoveVolume("v1"); !errors.Is(err, ErrSystemLocationsAssigned) {
		t.Fatalf("expected ErrSystemLocationsAssigned on RemoveVolume, got %v", err)
	}
	if err := m.RemovePool("p1", true); !errors.Is(err, ErrSystemLocationsAssigned) {
		t.Fatalf("expected ErrSystemLocationsAssigned on RemovePool, got %v", err)
	}

	// Confirmation required to unassign.
	if _, err := m.UnassignStorageLocation(RoleUserHome, false, false); err == nil {
		t.Fatal("expected error when confirm=false")
	}

	ov, err := m.UnassignStorageLocation(RoleUserHome, false, true)
	if err != nil {
		t.Fatalf("UnassignStorageLocation user_home: %v", err)
	}
	if ov.UserHomeEnabled {
		t.Fatal("expected UserHomeEnabled=false after detaching user_home")
	}
	if _, err := m.UnassignStorageLocation(RoleSystemLogs, false, true); err != nil {
		t.Fatalf("UnassignStorageLocation system_logs: %v", err)
	}

	// Now both volume and pool pass the system-folder guard and proceed to remove the dummy volume/pool.
	if err := m.RemoveVolume("v1"); errors.Is(err, ErrSystemLocationsAssigned) {
		t.Fatalf("volume should no longer be blocked by system roles, got %v", err)
	}
}

func TestSystemLocationWarnings(t *testing.T) {
	rt := newTestVaultRuntime(t, map[string][]byte{
		"pools.json":             []byte(`{"pools":[],"volumes":[]}`),
		"storage-locations.json": []byte(`{"roles":{"user_home":"v-deg","system_apps":"v-locked","default_apps":"v-missing","system_logs":"v-crashed"},"user_home_enabled":true}`),
	})
	m := NewManager(rt)

	warnings := m.SystemLocationWarnings([]VolumeView{
		{VolumeRecord: VolumeRecord{ID: "v-deg", Name: "DegradedMounted"}, Mounted: true, PoolHealthStatus: "degraded", State: "healthy"},
		{VolumeRecord: VolumeRecord{ID: "v-locked", Name: "Locked"}, Mounted: false, PoolHealthStatus: "healthy", State: "locked"},
		{VolumeRecord: VolumeRecord{ID: "v-crashed", Name: "Crashed"}, Mounted: true, PoolHealthStatus: "crashed", State: "critical"},
	})
	byRole := map[string]SystemLocationWarning{}
	for _, w := range warnings {
		byRole[w.Role] = w
	}
	if _, exists := byRole[RoleUserHome]; exists {
		t.Fatalf("mounted degraded volume should not produce warning for user_home: %+v", byRole[RoleUserHome])
	}
	if w := byRole[RoleSystemApps]; w.Status != "locked" || w.Severity != "critical" {
		t.Fatalf("expected locked critical warning for system_apps, got %+v", w)
	}
	if w := byRole[RoleDefaultApps]; w.Status != "missing" || w.Severity != "critical" {
		t.Fatalf("expected missing critical warning for default_apps, got %+v", w)
	}
	if w := byRole[RoleSystemLogs]; w.Status != "crashed" || w.Severity != "critical" {
		t.Fatalf("expected crashed critical warning for system_logs, got %+v", w)
	}
	if w := byRole[RoleDockerEngine]; w.Status != "unassigned" || w.Severity != "warning" || w.Subvolume != "@puq-docker" {
		t.Fatalf("expected unassigned warning for docker_engine, got %+v", w)
	}
	if w := byRole[RoleTempStorage]; w.Status != "unassigned" || w.Severity != "warning" || w.Subvolume != "@puq-temp" {
		t.Fatalf("expected unassigned warning for temp_storage, got %+v", w)
	}
}

func TestDockerEngineRoleNotifierAndHardlinks(t *testing.T) {
	rt := newUnlockedTestVaultRuntime(t, map[string][]byte{
		"pools.json":             []byte(`{"pools":[],"volumes":[]}`),
		"storage-locations.json": []byte(`{"roles":{"docker_engine":"vol-1"},"user_home_enabled":false}`),
	})
	m := NewManager(rt)
	var events []string
	m.SetAppsEngineNotifier(func(_ context.Context, action, volumeID string, detached bool) error {
		events = append(events, action+":"+volumeID+":"+map[bool]string{true: "detached", false: "attached"}[detached])
		return nil
	})
	if _, err := m.UnassignStorageLocation(RoleDockerEngine, false, true); err != nil {
		t.Fatalf("UnassignStorageLocation docker_engine: %v", err)
	}
	if len(events) != 2 || events[0] != "quiesce::detached" || events[1] != "reconcile::detached" {
		t.Fatalf("unexpected docker_engine detach events: %v", events)
	}

	// Verify hardlinks & regular files migrate cleanly via copyTreeWithProgress + verifyTree.
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	orig := filepath.Join(srcDir, "layer-a")
	link := filepath.Join(srcDir, "layer-b")
	if err := os.WriteFile(orig, []byte("layer-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(orig, link); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	if err := copyTreeWithProgress(context.Background(), srcDir, dstDir, buf, func(uint64, bool) {}); err != nil {
		t.Fatalf("copyTreeWithProgress: %v", err)
	}
	if err := verifyTree(context.Background(), srcDir, dstDir); err != nil {
		t.Fatalf("verifyTree: %v", err)
	}
}
