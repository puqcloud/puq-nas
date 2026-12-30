// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	defaultFilesSocket        = "/run/puqnas/sockets/files.sock"
	defaultStorageMaintSocket = "/run/puqnas/sockets/storage-maint.sock"
	defaultLogsSocket         = "/run/puqnas/sockets/logs.sock"
)

func (s *Server) registerStorageMaintRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/storage/pools/{id}/scrub", s.handleStorageScrubPool)
	mux.HandleFunc("POST /api/v1/storage/volumes/{id}/scrub", s.handleStorageScrubVolume)
	mux.HandleFunc("POST /api/v1/storage/volumes/{id}/defrag", s.handleStorageDefragVolume)
	mux.HandleFunc("POST /api/v1/storage/volumes/{id}/balance", s.handleStorageVolumeBalance)
	mux.HandleFunc("GET /api/v1/storage/volumes/{id}/dedup", s.handleStorageVolumeDedupGet)
	mux.HandleFunc("POST /api/v1/storage/volumes/{id}/dedup", s.handleStorageVolumeDedupStart)
	mux.HandleFunc("POST /api/v1/storage/volumes/{id}/dedup/cancel", s.handleStorageVolumeDedupCancel)
	mux.HandleFunc("GET /api/v1/storage/disks/{name}/smart", s.handleStorageDiskSMART)
	mux.HandleFunc("GET /api/v1/storage/disks/{name}/benchmark", s.handleStorageDriveBenchmark)
	mux.HandleFunc("POST /api/v1/storage/disks/{name}/benchmark", s.handleStorageDriveBenchmark)
	mux.HandleFunc("GET /api/v1/storage/benchmarks", s.handleStorageBenchmarks)
	mux.HandleFunc("GET /api/v1/storage/volumes/{id}/benchmark", s.handleStorageVolumeBenchmark)
	mux.HandleFunc("POST /api/v1/storage/volumes/{id}/benchmark", s.handleStorageVolumeBenchmark)
	mux.HandleFunc("GET /api/v1/storage/volume-benchmarks", s.handleStorageVolumeBenchmarks)
	mux.HandleFunc("POST /api/v1/storage/disks/{name}/secure-erase", s.handleStorageDriveSecureErase)
	mux.HandleFunc("GET /api/v1/storage/wipe/jobs", s.handleStorageWipeJobsList)
	mux.HandleFunc("POST /api/v1/storage/wipe/jobs/{id}/cancel", s.handleStorageWipeJobCancel)
	mux.HandleFunc("GET /api/v1/storage/locations", s.handleStorageLocations)
	mux.HandleFunc("GET /api/v1/storage/gc", s.handleStorageGCGet)
	mux.HandleFunc("PUT /api/v1/storage/gc/policy", s.handleStorageGCPolicyPut)
	mux.HandleFunc("POST /api/v1/storage/gc/clean", s.handleStorageGCClean)
	mux.HandleFunc("PUT /api/v1/storage/locations/user-home-service", s.handleStorageLocationsUserHomeService)
	mux.HandleFunc("POST /api/v1/storage/locations/assign-all", s.handleStorageLocationsAssignAll)
	mux.HandleFunc("PUT /api/v1/storage/locations/{role}", s.handleStorageLocationAssign)
	mux.HandleFunc("DELETE /api/v1/storage/locations/{role}", s.handleStorageLocationUnassign)
	mux.HandleFunc("POST /api/v1/storage/locations/recover", s.handleStorageLocationsRecover)
	mux.HandleFunc("GET /api/v1/storage/migrations/{id}", s.handleStorageMigrationGet)
	mux.HandleFunc("POST /api/v1/storage/migrations/{id}/cancel", s.handleStorageMigrationCancel)
	mux.HandleFunc("GET /internal/v1/storage/locations", s.handleInternalStorageLocations)
	mux.HandleFunc("PUT /internal/v1/storage/locations/{role}", s.handleInternalStorageLocationAssign)
	mux.HandleFunc("GET /internal/v1/maint/live-state", s.handleInternalMaintLiveState)
	mux.HandleFunc("POST /internal/v1/storage/jobs/run", s.handleInternalStorageJobRun)
}

func (s *Server) registerFilesOnlyRoutes(mux *http.ServeMux) {
	s.registerFileManagerRoutes(mux)
	mux.HandleFunc("POST /api/v1/storage/external/{name}/mount", s.handleStorageExternalMount)
	mux.HandleFunc("POST /api/v1/storage/external/{name}/eject", s.handleStorageExternalEject)
	mux.HandleFunc("POST /internal/v1/files/reconcile", s.handleInternalFilesReconcile)
	mux.HandleFunc("GET /internal/v1/files/status", s.handleInternalFilesStatus)
	mux.HandleFunc("POST /internal/v1/storage/jobs/run", s.handleInternalStorageJobRun)
}

func (s *Server) registerLogsOnlyRoutes(mux *http.ServeMux) {
	s.registerLogCenterRoutes(mux)
	mux.HandleFunc("POST /internal/v1/storage/jobs/run", s.handleInternalStorageJobRun)
}

func (s *Server) handleInternalMaintLiveState(w http.ResponseWriter, _ *http.Request) {
	if s.storage == nil {
		writeJSON(w, http.StatusOK, storage.MaintLiveState{})
		return
	}
	writeJSON(w, http.StatusOK, s.storage.SnapshotMaintLiveState())
}

func (s *Server) handleInternalFilesReconcile(w http.ResponseWriter, _ *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	if err := s.storage.ReconcileFileServices(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"reconciled": true})
}

func (s *Server) handleInternalFilesStatus(w http.ResponseWriter, _ *http.Request) {
	if s.storage == nil {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, s.storage.FilesPeerRuntimeStatus())
}

func (s *Server) initFilesServiceStage2() {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := s.runtime.MasterKey(); ok {
			_ = s.storage.ReconcileFileServices()
			return
		}
		select {
		case <-s.stopCh:
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

var (
	maintLiveStateMu       sync.Mutex
	maintLiveStateCached   storage.MaintLiveState
	maintLiveStateCachedAt time.Time
)

func (s *Server) overlayMaintLiveState(ov *storage.StorageOverview) {
	if ov == nil || s.mode != "core" {
		return
	}
	maintLiveStateMu.Lock()
	if !maintLiveStateCachedAt.IsZero() && time.Since(maintLiveStateCachedAt) < 1*time.Second {
		st := maintLiveStateCached
		maintLiveStateMu.Unlock()
		storage.ApplyMaintLiveState(ov, st)
		return
	}
	maintLiveStateMu.Unlock()

	c := svc.NewUnixHTTPClient(defaultStorageMaintSocket, 250*time.Millisecond)
	res, err := c.Get("http://unix/internal/v1/maint/live-state")
	if err != nil {
		return
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return
	}
	var st storage.MaintLiveState
	if json.NewDecoder(io.LimitReader(res.Body, 512*1024)).Decode(&st) == nil {
		maintLiveStateMu.Lock()
		maintLiveStateCached = st
		maintLiveStateCachedAt = time.Now()
		maintLiveStateMu.Unlock()
		storage.ApplyMaintLiveState(ov, st)
	}
}
