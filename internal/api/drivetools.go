// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func (s *Server) handleStorageDriveBenchmark(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, r.Method == http.MethodPost); !ok {
		return
	}
	name := r.PathValue("name")
	if r.Method == http.MethodGet {
		state, err := s.storage.DriveBenchmarkState(name)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, state)
		return
	}
	var req struct {
		SizeGiB int `json:"size_gib"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid benchmark request")
		return
	}
	if req.SizeGiB == 0 {
		req.SizeGiB = 1
	}
	job, err := s.storage.StartDriveBenchmark(name, req.SizeGiB)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleStorageBenchmarks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.storage.BenchmarkOverview())
}

func (s *Server) handleStorageVolumeBenchmark(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, r.Method == http.MethodPost); !ok {
		return
	}
	volID := r.PathValue("id")
	if r.Method == http.MethodGet {
		state, err := s.storage.VolumeBenchmarkState(volID)
		if err != nil {
			code := http.StatusBadRequest
			if strings.Contains(strings.ToLower(err.Error()), "not found") {
				code = http.StatusNotFound
			}
			writeError(w, code, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, state)
		return
	}
	var req struct {
		SizeGiB int `json:"size_gib"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid volume benchmark request")
		return
	}
	if req.SizeGiB == 0 {
		req.SizeGiB = 1
	}
	job, err := s.storage.StartVolumeBenchmark(volID, req.SizeGiB)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleStorageVolumeBenchmarks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.storage.VolumeBenchmarkOverview())
}

func (s *Server) handleStorageDriveLocate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	if err := s.storage.LocateDrive(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"located": true,
		"device":  name,
		"message": "Locate LED command sent",
	})
}

func (s *Server) handleStorageDriveSecureErase(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true)
	if !ok {
		return
	}
	username := info.Username
	var req struct {
		Mode            string `json:"mode"`
		Method          string `json:"method"`
		Verify          bool   `json:"verify"`
		ConfirmPassword string `json:"confirm_password"`
		ConfirmText     string `json:"confirm_text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeFieldError(w, http.StatusBadRequest, "confirmation password is required", "password")
		return
	}
	if req.ConfirmText != "ERASE" {
		writeFieldError(w, http.StatusBadRequest, "type ERASE to confirm irreversible secure erase", "confirm_text")
		return
	}
	if !s.runtime.VerifyUserPassword(username, req.ConfirmPassword) {
		writeFieldError(w, http.StatusForbidden, "Incorrect account password. Please try again.", "password")
		return
	}
	name := r.PathValue("name")
	if strings.EqualFold(strings.TrimSpace(req.Mode), "software") {
		method := strings.TrimSpace(req.Method)
		if method == "" {
			method = "zero"
		}
		job, err := s.storage.StartSoftwareWipe(name, method, req.Verify)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.notifications != nil {
			s.notifications.Add("Storage", "drive-wipe", "info", "Software disk wipe started",
				fmt.Sprintf("Software wipe (%s) started on %s.", job.Method, job.DevPath), "", "storage-manager", "storage")
		}
		writeJSON(w, http.StatusAccepted, job)
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("disk", name, name, "secure_erase", fmt.Sprintf("Hardware Secure Erase %s", name), "Running ATA/NVMe hardware secure erase...", func() error {
			if err := s.storage.SecureEraseDrive(name); err != nil {
				return err
			}
			if s.notifications != nil {
				s.notifications.Add("Storage", "drive-secure-erase", "info", "Drive securely erased",
					fmt.Sprintf("Secure erase completed on %s.", name), "", "storage-manager", "storage")
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "drive_erased"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(35 * time.Minute))
	if err := s.storage.SecureEraseDrive(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Storage", "drive-secure-erase", "info", "Drive securely erased",
			fmt.Sprintf("Secure erase completed on %s.", name), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "drive_erased"})
	writeJSON(w, http.StatusOK, map[string]bool{"erased": true})
}

func (s *Server) handleStorageWipeJobsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": s.storage.ListWipeJobs()})
}

func (s *Server) handleStorageWipeJobCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.storage.CancelWipeJob(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
}

func (s *Server) handleStorageDriveWriteCacheGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, false); !ok {
		return
	}
	name := r.PathValue("name")
	st, err := s.storage.GetDiskWriteCache(name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStorageDriveWriteCachePut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppStorageManager, true); !ok {
		return
	}
	name := r.PathValue("name")
	var req struct {
		Enabled     bool `json:"enabled"`
		ConfirmRisk bool `json:"confirm_risk"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid write cache payload")
		return
	}
	st, err := s.storage.SetDiskWriteCache(name, req.Enabled, req.ConfirmRisk)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifications != nil {
		stateWord := "disabled"
		if st.Enabled {
			stateWord = "enabled"
		}
		s.notifications.Add("Storage", "drive-write-cache", "info", "Drive write cache updated",
			fmt.Sprintf("Hardware writeback cache %s on %s (%s).", stateWord, st.DevPath, st.BusType), "", "storage-manager", "storage")
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "write_cache_updated"})
	writeJSON(w, http.StatusOK, st)
}
