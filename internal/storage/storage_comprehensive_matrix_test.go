// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/svc"
	"github.com/puqcloud/puq-nas/internal/system"
)

func TestRAIDPlannerAndHealthToleranceMatrix(t *testing.T) {
	const gib = uint64(1024 * 1024 * 1024)
	makeDisks := func(sizesGiB ...uint64) ([]DiskCandidate, map[string]system.DiskInfo) {
		cands := make([]DiskCandidate, 0, len(sizesGiB))
		byDev := make(map[string]system.DiskInfo, len(sizesGiB))
		for i, sz := range sizesGiB {
			dev := "/dev/sd" + string(rune('a'+i))
			cands = append(cands, DiskCandidate{DevPath: dev, SizeBytes: sz * gib, MediaType: "HDD"})
			byDev[dev] = system.DiskInfo{DevPath: dev, Name: filepath.Base(dev), SizeBytes: sz * gib, MediaType: "HDD"}
		}
		return cands, byDev
	}

	cases := []struct {
		name           string
		raidType       string
		sizesGiB       []uint64
		expectedTol    int
		expectedLayers int
	}{
		{"basic-1", "basic", []uint64{40}, 0, 1},
		{"raid0-2", "raid0", []uint64{40, 40}, 0, 1},
		{"raid1-2", "raid1", []uint64{40, 40}, 1, 1},
		{"raid5-3", "raid5", []uint64{40, 40, 40}, 1, 1},
		{"raid6-4", "raid6", []uint64{40, 40, 40, 40}, 2, 1},
		{"raid10-4", "raid10", []uint64{40, 40, 40, 40}, 1, 1},
		{"puq-hr1-mixed", "puq-hr1", []uint64{30, 30, 40, 50}, 1, 2},
		{"puq-hr2-9mixed", "puq-hr2", []uint64{30, 30, 30, 40, 40, 40, 50, 50, 50}, 2, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cands, byDev := makeDisks(tc.sizesGiB...)
			plan, err := PlanPool(tc.raidType, cands)
			if err != nil {
				t.Fatalf("PlanPool(%s) failed: %v", tc.raidType, err)
			}
			if len(plan.Layers) != tc.expectedLayers {
				t.Fatalf("expected %d layers, got %d", tc.expectedLayers, len(plan.Layers))
			}

			rec := PoolRecord{
				ID:       "pool-" + tc.name,
				Name:     "Pool " + tc.name,
				RAIDType: tc.raidType,
				Disks:    make([]string, 0, len(cands)),
			}
			for _, c := range cands {
				rec.Disks = append(rec.Disks, c.DevPath)
			}
			arrays := make([]system.MDArrayInfo, 0, len(plan.Layers))
			for idx, l := range plan.Layers {
				mdDev := ""
				if l.MDLevel != "basic" {
					mdDev = "/dev/md" + string(rune('1'+idx)) + "0"
				}
				parts := make([]string, 0, len(l.Disks))
				members := make([]string, 0, len(l.Disks))
				for _, d := range l.Disks {
					p := d + "3"
					parts = append(parts, p)
					members = append(members, filepath.Base(p))
				}
				rec.Layers = append(rec.Layers, MDLayerRecord{
					Index:      idx + 1,
					MDDev:      mdDev,
					MDLevel:    l.MDLevel,
					SliceBytes: l.SliceBytes,
					Partitions: parts,
				})
				if mdDev != "" {
					arrays = append(arrays, system.MDArrayInfo{
						Name:       filepath.Base(mdDev),
						State:      "active",
						RAIDLevel:  l.MDLevel,
						SyncStatus: strings.Repeat("U", len(l.Disks)),
						Members:    members,
					})
				}
			}

			// 1. Healthy state
			hSt, _, _, _, _, _, remTol, _, _ := evaluatePoolHealthViewFull(rec, arrays, byDev, nil, nil)
			if hSt != "healthy" {
				t.Fatalf("expected healthy, got %s", hSt)
			}
			if remTol != tc.expectedTol {
				t.Fatalf("expected remaining tolerance %d, got %d", tc.expectedTol, remTol)
			}

			// 2. Degraded within tolerance (if tol > 0): must remain degraded + repairable + volumes eligible!
			if tc.expectedTol > 0 {
				degArrays := append([]system.MDArrayInfo(nil), arrays...)
				degDev := make(map[string]system.DiskInfo, len(byDev))
				for k, v := range byDev {
					if k != cands[0].DevPath {
						degDev[k] = v
					}
				}
				for i := range degArrays {
					n := len(degArrays[i].SyncStatus)
					if n > 1 {
						degArrays[i].SyncStatus = strings.Repeat("U", n-1) + "_"
						degArrays[i].Members = degArrays[i].Members[1:]
					}
				}
				dSt, _, _, unass, _, _, dRem, canRep, _ := evaluatePoolHealthViewFull(rec, degArrays, degDev, nil, nil)
				if dSt != "degraded" {
					t.Fatalf("expected degraded on 1 missing disk, got %s (unassigned=%d)", dSt, unass)
				}
				if !canRep || dRem != tc.expectedTol-1 {
					t.Fatalf("expected CanRepair=true and remTol=%d, got canRep=%v remTol=%d", tc.expectedTol-1, canRep, dRem)
				}
				_, _, blocked := evaluateVolumeLocationEligibility(VolumeView{
					VolumeRecord:     VolumeRecord{ID: "v1", PoolID: rec.ID, MountPath: "/mnt/volumes/v1"},
					Mounted:          true,
					PoolHealthStatus: dSt,
					State:            dSt,
				}, nil)
				if blocked != "" {
					t.Fatalf("degraded pool volume must stay operational/eligible, got blocked=%q", blocked)
				}
			}

			// 3. Crashed beyond tolerance: tol + 1 missing disks
			crashMissing := tc.expectedTol + 1
			crashArrays := append([]system.MDArrayInfo(nil), arrays...)
			crashDev := make(map[string]system.DiskInfo, len(byDev))
			for i, c := range cands {
				if i >= crashMissing {
					crashDev[c.DevPath] = byDev[c.DevPath]
				}
			}
			for i := range crashArrays {
				n := len(crashArrays[i].SyncStatus)
				miss := crashMissing
				if miss > n {
					miss = n
				}
				crashArrays[i].SyncStatus = strings.Repeat("U", n-miss) + strings.Repeat("_", miss)
				if n-miss == 0 {
					crashArrays[i].State = "inactive"
				}
			}
			cSt, _, _, _, _, _, _, _, _ := evaluatePoolHealthViewFull(rec, crashArrays, crashDev, nil, nil)
			if cSt != "crashed" {
				t.Fatalf("expected crashed on %d missing disks, got %s", crashMissing, cSt)
			}
			_, _, blocked := evaluateVolumeLocationEligibility(VolumeView{
				VolumeRecord:     VolumeRecord{ID: "v1", PoolID: rec.ID, MountPath: "/mnt/volumes/v1"},
				Mounted:          true,
				PoolHealthStatus: cSt,
				State:            cSt,
			}, nil)
			if blocked == "" {
				t.Fatalf("crashed pool volume must be ineligible/blocked")
			}
		})
	}
}

func startTestJobsServer(t *testing.T) (*jobs.Queue, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "jobs.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen jobs unix socket: %v", err)
	}
	q := jobs.NewQueue(1, nil, nil)
	srv := jobs.NewServer(q, "")
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
		jobs.SetMirrorSocketForTest("")
	})
	jobs.SetMirrorSocketForTest(sock)
	return q, sock
}

func fetchJobsFromUDS(t *testing.T, sock string) []jobs.Job {
	t.Helper()
	client := svc.NewUnixHTTPClient(sock, 2*time.Second)
	res, err := client.Get("http://unix/api/v1/jobs?zone=storage")
	if err != nil {
		t.Fatalf("GET /api/v1/jobs: %v", err)
	}
	defer res.Body.Close()
	var payload struct {
		Jobs []jobs.Job `json:"jobs"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode jobs: %v", err)
	}
	return payload.Jobs
}

func TestSSDCacheTaskFinalizationAndNoDuplicateTasks(t *testing.T) {
	_, sock := startTestJobsServer(t)
	m := &Manager{
		jobs: make(map[string]*PoolJobStatus),
	}

	// 1. Start + finish SSD cache removal cleanly -> exactly 1 job, transitions to completed 100%.
	m.setCacheJob("cache-abc", &PoolJobStatus{
		Operation: "remove",
		Label:     "Removing SSD Cache",
		Percent:   15,
		Busy:      true,
	})
	m.updateCacheJobPercent("cache-abc", 90)
	// Simulate overview refresh during active cache remove: must NOT emit a duplicate md-sync-cache-* or md-sync-pool-* job.
	ov := &StorageOverview{
		Pools: []PoolView{
			{
				PoolRecord: PoolRecord{ID: "p1", Name: "Pool 1"},
				ActiveJob:  &PoolJobStatus{Operation: "remove", Label: "Removing SSD Cache", Percent: 90, Busy: true},
			},
		},
		SSDCaches: []SSDCacheStatus{
			{
				SSDCacheRecord: SSDCacheRecord{ID: "cache-abc", PoolID: "p1"},
				ActiveJob:      &PoolJobStatus{Operation: "remove", Label: "Removing SSD Cache", Percent: 90, Busy: true},
			},
		},
	}
	m.mirrorLiveMDSyncJobs(ov)
	time.Sleep(150 * time.Millisecond)

	list := fetchJobsFromUDS(t, sock)
	if len(list) != 1 || list[0].ID != "storage-cache-op-cache-abc" || list[0].Status != jobs.StatusRunning {
		t.Fatalf("expected exactly 1 running cache job without duplicates, got %+v", list)
	}

	// Finish cache job (success) -> must transition to completed 100%.
	m.finishCacheJob("cache-abc", "remove", "Completed", nil)
	time.Sleep(150 * time.Millisecond)
	list = fetchJobsFromUDS(t, sock)
	if len(list) != 1 || list[0].Status != jobs.StatusCompleted || list[0].Progress != 100 {
		t.Fatalf("expected single completed 100%% cache job, got %+v", list)
	}

	// 2. Failed cache job transitions cleanly to failed.
	m.setCacheJob("cache-fail", &PoolJobStatus{Operation: "remove", Label: "Removing SSD Cache", Percent: 30, Busy: true})
	time.Sleep(30 * time.Millisecond)
	m.finishCacheJob("cache-fail", "remove", "Failed", errors.New("dirty flush timeout"))
	time.Sleep(150 * time.Millisecond)
	list = fetchJobsFromUDS(t, sock)
	foundFail := false
	for _, j := range list {
		if j.ID == "storage-cache-op-cache-fail" {
			foundFail = true
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "dirty flush timeout") {
				t.Fatalf("unexpected failed cache job: %+v", j)
			}
		}
	}
	if !foundFail {
		t.Fatalf("missing failed cache job in %+v", list)
	}

	// 3. Explicit pool/system task must NOT produce duplicate md-sync-* jobs, and orphan cache task auto-completes.
	sysJobID := m.StartStorageTask("disk", "/dev/sdx", "/dev/sdx", "system_raid_sync", "Initialize System RAID", "Syncing...")
	poolJobID := m.StartStorageTask("pool", "p1", "Pool 1", "repair_pool", "Repair Pool 1", "Rebuilding...")
	orphanCacheJobID := m.StartStorageTask("cache", "cache-gone", "cache-gone", "repair_cache", "Repair Cache", "Rebuilding...")
	time.Sleep(30 * time.Millisecond)

	ov2 := &StorageOverview{
		SystemSyncJob: &PoolJobStatus{Operation: "system_raid_sync", Label: "Syncing", Percent: 40, Busy: true},
		Pools: []PoolView{
			{
				PoolRecord: PoolRecord{ID: "p1", Name: "Pool 1"},
				ActiveJob:  &PoolJobStatus{Operation: "repair_pool", Label: "Rebuilding...", Percent: 40, Busy: true},
			},
		},
		SSDCaches: []SSDCacheStatus{},
	}
	m.mirrorLiveMDSyncJobs(ov2)
	time.Sleep(150 * time.Millisecond)

	list = fetchJobsFromUDS(t, sock)
	byID := make(map[string]jobs.Job, len(list))
	for _, j := range list {
		byID[j.ID] = j
	}
	if _, dup := byID["md-sync-system-raid"]; dup {
		t.Fatalf("unexpected duplicate md-sync-system-raid job alongside %s", sysJobID)
	}
	if _, dup := byID["md-sync-pool-p1"]; dup {
		t.Fatalf("unexpected duplicate md-sync-pool-p1 job alongside %s", poolJobID)
	}
	if j, ok := byID[orphanCacheJobID]; !ok || j.Status != jobs.StatusCompleted {
		t.Fatalf("expected orphan cache task %s to auto-complete when cache vanished, got %+v", orphanCacheJobID, j)
	}

	m.CompleteStorageTask("disk", "/dev/sdx", "Done")
	m.CompleteStorageTask("pool", "p1", "Done")

	// 4. Passive kernel MD resync WITH NO explicit task DOES mirror md-sync-pool-p2 and completes when done.
	ov3 := &StorageOverview{
		Pools: []PoolView{
			{
				PoolRecord: PoolRecord{ID: "p2", Name: "Pool 2"},
				ActiveJob:  &PoolJobStatus{Operation: "repair", Label: "Resyncing RAID", Percent: 42, Busy: true},
			},
		},
	}
	m.mirrorLiveMDSyncJobs(ov3)
	time.Sleep(150 * time.Millisecond)
	list = fetchJobsFromUDS(t, sock)
	var foundP2 bool
	for _, j := range list {
		if j.ID == "md-sync-pool-p2" {
			foundP2 = true
			if j.Status != jobs.StatusRunning || j.Progress != 42 {
				t.Fatalf("unexpected passive md-sync-pool-p2 state: %+v", j)
			}
		}
	}
	if !foundP2 {
		t.Fatalf("expected passive md-sync-pool-p2 to be mirrored")
	}
	m.mirrorLiveMDSyncJobs(&StorageOverview{Pools: []PoolView{{PoolRecord: PoolRecord{ID: "p2", Name: "Pool 2"}}}})
	time.Sleep(150 * time.Millisecond)
	list = fetchJobsFromUDS(t, sock)
	for _, j := range list {
		if j.ID == "md-sync-pool-p2" && j.Status != jobs.StatusCompleted {
			t.Fatalf("expected passive md-sync-pool-p2 to complete when resync finished, got %+v", j)
		}
	}
}

func TestMultiVolumeIsolationLocationsAndSharedFolders(t *testing.T) {
	vol1Dir := t.TempDir()
	vol2Dir := t.TempDir()
	sf1Sub := filepath.Join(vol1Dir, "@shares", "Media")
	sf2Sub := filepath.Join(vol2Dir, "@shares", "VMData")
	if err := os.MkdirAll(sf1Sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sf2Sub, 0o755); err != nil {
		t.Fatal(err)
	}

	rt := newTestVaultRuntime(t, map[string][]byte{
		"pools.json": []byte(`{"pools":[],"volumes":[]}`),
	})
	m := NewManager(rt)
	m.SetTestSharedFolderHooks(nil, func([]string) error { return nil }, func([]string) error { return nil })

	// Save 2 shared folders: sf-media on vol-1, sf-vmdata on vol-2.
	if err := m.saveSharedFoldersConfig(SharedFoldersConfig{
		Folders: []SharedFolderRecord{
			{ID: "sf-media", Name: "Media", VolumeID: "vol-1", SubvolumePath: sf1Sub},
			{ID: "sf-vmdata", Name: "VMData", VolumeID: "vol-2", SubvolumePath: sf2Sub},
		},
	}); err != nil {
		t.Fatal(err)
	}

	locCfg := StorageLocationsConfig{
		Roles: map[string]string{
			RoleDockerEngine:    "vol-1",
			RoleVirtualMachines: "vol-2",
		},
	}

	// Stage 1: vol-1 healthy, vol-2 degraded -> BOTH volumes and BOTH shared folders are healthy/configured!
	volsDegraded := []VolumeView{
		{VolumeRecord: VolumeRecord{ID: "vol-1", PoolID: "p1", Name: "Vol 1", MountPath: vol1Dir}, Mounted: true, PoolHealthStatus: "healthy"},
		{VolumeRecord: VolumeRecord{ID: "vol-2", PoolID: "p2", Name: "Vol 2", MountPath: vol2Dir}, Mounted: true, PoolHealthStatus: "degraded"},
	}
	sfViews := m.projectSharedFolderViews([]SharedFolderRecord{
		{ID: "sf-media", Name: "Media", VolumeID: "vol-1", SubvolumePath: sf1Sub},
		{ID: "sf-vmdata", Name: "VMData", VolumeID: "vol-2", SubvolumePath: sf2Sub},
	}, volsDegraded)
	if sfViews[0].Status != "healthy" || sfViews[1].Status != "healthy" {
		t.Fatalf("expected both shares healthy when vol-2 is degraded, got %+v", sfViews)
	}
	locOv := buildLocationOverviewFromStorage(locCfg, StorageOverview{
		Pools:   []PoolView{{PoolRecord: PoolRecord{ID: "p1", Name: "P1"}, HealthStatus: "healthy"}, {PoolRecord: PoolRecord{ID: "p2", Name: "P2"}, HealthStatus: "degraded"}},
		Volumes: volsDegraded,
	}, nil)
	for _, rv := range locOv.Roles {
		if (rv.Role == RoleDockerEngine || rv.Role == RoleVirtualMachines) && rv.Status != "configured" {
			t.Fatalf("expected %s configured under degraded vol-2, got %+v", rv.Role, rv)
		}
	}

	// Stage 2: vol-2 crashed -> vol-2 role + share become crashed, vol-1 role + share stay healthy/configured!
	volsCrashed := []VolumeView{
		{VolumeRecord: VolumeRecord{ID: "vol-1", PoolID: "p1", Name: "Vol 1", MountPath: vol1Dir}, Mounted: true, PoolHealthStatus: "healthy"},
		{VolumeRecord: VolumeRecord{ID: "vol-2", PoolID: "p2", Name: "Vol 2", MountPath: vol2Dir}, Mounted: true, PoolHealthStatus: "crashed"},
	}
	sfViews = m.projectSharedFolderViews([]SharedFolderRecord{
		{ID: "sf-media", Name: "Media", VolumeID: "vol-1", SubvolumePath: sf1Sub},
		{ID: "sf-vmdata", Name: "VMData", VolumeID: "vol-2", SubvolumePath: sf2Sub},
	}, volsCrashed)
	if sfViews[0].Status != "healthy" || sfViews[1].Status != "crashed" {
		t.Fatalf("expected Media=healthy and VMData=crashed, got %+v", sfViews)
	}
	locOv = buildLocationOverviewFromStorage(locCfg, StorageOverview{
		Pools:   []PoolView{{PoolRecord: PoolRecord{ID: "p1", Name: "P1"}, HealthStatus: "healthy"}, {PoolRecord: PoolRecord{ID: "p2", Name: "P2"}, HealthStatus: "crashed"}},
		Volumes: volsCrashed,
	}, nil)
	for _, rv := range locOv.Roles {
		if rv.Role == RoleDockerEngine && rv.Status != "configured" {
			t.Fatalf("expected docker_engine on vol-1 to stay configured, got %+v", rv)
		}
		if rv.Role == RoleVirtualMachines && rv.Status != "crashed" {
			t.Fatalf("expected virtual_machines on vol-2 to report crashed, got %+v", rv)
		}
	}

	// Stage 3: vol-2 deleted -> purgeSharedFoldersNotInVolumes removes only sf-vmdata, keeping sf-media intact!
	m.purgeSharedFoldersNotInVolumes([]VolumeRecord{{ID: "vol-1", PoolID: "p1", Name: "Vol 1", MountPath: vol1Dir}})
	loadedSF, err := m.loadSharedFoldersConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(loadedSF.Folders) != 1 || loadedSF.Folders[0].ID != "sf-media" {
		t.Fatalf("expected only sf-media to remain after vol-2 purge, got %+v", loadedSF.Folders)
	}

	// Force-delete of a crashed share (with read-only/EIO simulated via non-empty path on crashed vol) works cleanly.
	if err := m.DeleteSharedFolder("sf-media", true); err != nil {
		t.Fatalf("DeleteSharedFolder(sf-media) failed: %v", err)
	}
}
