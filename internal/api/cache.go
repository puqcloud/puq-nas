// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func (s *Server) handleStorageCacheList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	caches, err := s.storage.ListSSDCaches()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"caches": caches})
}

func (s *Server) handleStorageCacheCreate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req storage.SSDCacheRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid SSD cache request")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", req.VolumeID, req.VolumeID, "create_cache", "Attach SSD Cache", "Formatting SSD cache & attaching to volume...", func() error {
			st, err := s.storage.CreateSSDCache(req)
			if err != nil {
				return err
			}
			if s.notifications != nil {
				modeLabel := "Read-only"
				if strings.EqualFold(st.Mode, "readwrite") {
					modeLabel = "Read-write"
				}
				s.notifications.Add("Storage", "ssd-cache-create", "info", "SSD cache created",
					fmt.Sprintf("%s cache attached to volume %s.", modeLabel, req.VolumeID), "", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "ssd_cache_created"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	st, err := s.storage.CreateSSDCache(req)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, storage.ErrLVMOperationConflict) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	if s.notifications != nil {
		modeLabel := "Read-only"
		if strings.EqualFold(st.Mode, "readwrite") {
			modeLabel = "Read-write"
		}
		s.notifications.Add("Storage", "ssd-cache-create", "info", "SSD cache created",
			fmt.Sprintf("%s cache attached to volume %s.", modeLabel, req.VolumeID), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "ssd_cache_created"})
	writeJSON(w, http.StatusCreated, st)
}

func (s *Server) handleStorageCacheRepair(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		DiskDev string `json:"disk_dev"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid SSD cache repair request")
		return
	}
	id := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("cache", id, id, "repair_cache", fmt.Sprintf("Repair SSD Cache %s", id), "Rebuilding degraded cache RAID1...", func() error {
			if _, err := s.storage.RepairSSDCache(id, req.DiskDev); err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "ssd-cache-repair", "info", "SSD cache repair started",
					fmt.Sprintf("Added %s to cache %s and started RAID repair.", req.DiskDev, id), "", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "ssd_cache_repaired"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	st, err := s.storage.RepairSSDCache(id, req.DiskDev)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, storage.ErrLVMOperationConflict) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "ssd-cache-repair", "info", "SSD cache repair started",
			fmt.Sprintf("Added %s to cache %s and started RAID repair.", req.DiskDev, id), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "ssd_cache_repaired"})
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStorageCacheRemove(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true)
	if !ok {
		return
	}
	username := info.Username
	var req struct {
		ConfirmPassword string `json:"confirm_password"`
		Force           bool   `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "confirmation password is required", "password")
		return
	}
	if !s.runtime.VerifyUserPassword(username, req.ConfirmPassword) {
		writeFieldError(w, http.StatusForbidden, "Incorrect account password. Please try again.", "password")
		return
	}
	id := r.PathValue("id")
	job, err := s.storage.StartRemoveSSDCache(id, req.Force)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, storage.ErrLVMOperationConflict) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "ssd_cache_remove_started"})
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"removing": true,
		"cache_id": id,
		"job_id":   "storage-cache-op-" + id,
		"force":    req.Force,
		"job":      job,
	})
}

func (s *Server) handleStorageCacheAdvisor(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	var req struct {
		VolumeID string `json:"volume_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid advisor request")
		return
	}
	advisor, err := s.storage.AnalyzeSSDCache(req.VolumeID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, advisor)
}

func (s *Server) handleStorageCacheAdvisorStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	volID := strings.TrimSpace(r.URL.Query().Get("volume_id"))
	if volID == "" {
		writeError(w, http.StatusBadRequest, "volume_id is required")
		return
	}
	st, err := s.storage.GetCacheAdvisorStatus(volID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStorageCacheAdvisorAnalyze(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	var req struct {
		VolumeID   string `json:"volume_id"`
		WindowDays int    `json:"window_days"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid advisor analyze request")
		return
	}
	if strings.TrimSpace(req.VolumeID) == "" {
		writeError(w, http.StatusBadRequest, "volume_id is required")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", req.VolumeID, req.VolumeID, "cache_advisor", fmt.Sprintf("SSD Cache Advisor (%s)", req.VolumeID), "Analyzing volume working-set I/O profile...", func() error {
			if _, err := s.storage.RunCacheAdvisorAnalysis(req.VolumeID, req.WindowDays); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "cache_advisor_completed"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	rep, err := s.storage.RunCacheAdvisorAnalysis(req.VolumeID, req.WindowDays)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleStorageCacheAdvisorReport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	volID := strings.TrimSpace(r.URL.Query().Get("volume_id"))
	if volID == "" {
		writeError(w, http.StatusBadRequest, "volume_id is required")
		return
	}
	rep, err := s.storage.GetCacheAdvisorReport(volID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "csv") {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"cache-advisor-%s.csv\"", volID))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(storage.ExportCacheAdvisorCSV(rep)))
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
