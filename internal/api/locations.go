// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func (s *Server) handleStorageLocations(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppStorageManager, runtime.AppControlPanel); !ok {
		return
	}
	ov, err := s.storage.StorageLocationsOverview()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleStorageLocationsUserHomeService(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	ov, err := s.storage.SetUserHomeEnabled(req.Enabled)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	s.events.Publish("storage.changed", map[string]string{"reason": "storage_locations_updated"})
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleStorageLocationAssign(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	role := r.PathValue("role")
	var req struct {
		VolumeID string `json:"volume_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.VolumeID) == "" {
		writeError(w, http.StatusBadRequest, "volume_id is required")
		return
	}
	switched, job, err := s.storage.AssignStorageLocation(role, strings.TrimSpace(req.VolumeID))
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		} else if strings.Contains(strings.ToLower(err.Error()), "already running") {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	if switched {
		ov, err := s.storage.StorageLocationsOverview()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.triggerFileServicesReconcile()
		s.events.Publish("storage.changed", map[string]string{"reason": "storage_locations_updated"})
		writeJSON(w, http.StatusOK, map[string]any{
			"switched": true,
			"state":    ov,
		})
		return
	}
	s.events.Publish("job.progress", map[string]any{"kind": "location_migration", "migration": job})
	writeJSON(w, http.StatusAccepted, map[string]any{
		"switched":  false,
		"migration": job,
	})
}

func (s *Server) handleStorageLocationUnassign(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	role := r.PathValue("role")
	var req struct {
		DeleteData bool `json:"delete_data"`
		Confirm    bool `json:"confirm"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	}
	ov, err := s.storage.UnassignStorageLocation(role, req.DeleteData, req.Confirm)
	if err != nil {
		code := http.StatusBadRequest
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "unknown storage location") {
			code = http.StatusNotFound
		} else if strings.Contains(lower, "already running") {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	s.events.Publish("storage.changed", map[string]string{"reason": "storage_locations_updated"})
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleStorageMigrationGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	job, err := s.storage.GetLocationMigration(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleStorageMigrationCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.storage.CancelLocationMigration(id); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	job, _ := s.storage.GetLocationMigration(id)
	s.events.Publish("job.progress", map[string]any{"kind": "location_migration", "migration": job})
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelling": true,
		"migration":  job,
	})
}
