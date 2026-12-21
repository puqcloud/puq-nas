// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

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
	st, err := s.storage.CreateSSDCache(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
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
	st, err := s.storage.RepairSSDCache(id, req.DiskDev)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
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
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(35 * time.Minute))
	var removeErr error
	if req.Force {
		removeErr = s.storage.ForceRemoveSSDCache(id)
	} else {
		removeErr = s.storage.RemoveSSDCache(id)
	}
	if removeErr != nil {
		msg := removeErr.Error()
		if !req.Force {
			msg += " — enable Force Remove to discard the broken cache and try to keep the volume data."
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if s.notifications != nil {
		detail := fmt.Sprintf("Cache %s flushed and detached.", id)
		if req.Force {
			detail = fmt.Sprintf("Force-removed cache %s (dirty cache data discarded).", id)
		}
		s.notifications.Add("Storage", "ssd-cache-remove", "info", "SSD cache removed",
			detail, "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "ssd_cache_removed"})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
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
