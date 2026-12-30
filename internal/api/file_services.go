// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
	"github.com/puqcloud/puq-nas/internal/svc"
)

const defaultStorageSocket = "/run/puqnas/sockets/storage.sock"

func (s *Server) registerFileServiceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/storage/file-services", s.handleFileServicesGet)
	mux.HandleFunc("PUT /api/v1/storage/file-services", s.handleFileServicesUpdate)
	mux.HandleFunc("POST /api/v1/storage/file-services/reconcile", s.handleFileServicesReconcile)
}

func (s *Server) handleFileServicesGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	status, err := s.storage.GetFileServicesStatus()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleFileServicesUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req storage.FileServicesConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("system", "file-services", "File Services", "file_services_update", "Apply File Services Configuration", "Reconfiguring SMB, NFS, FTP & SFTP services...", func() error {
			if _, err := s.storage.UpdateFileServicesConfig(req); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "file_services_updated"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	status, err := s.storage.UpdateFileServicesConfig(req)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "locked") {
			code = http.StatusLocked
		}
		writeError(w, code, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "file_services_updated"})
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleFileServicesReconcile(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if err := s.storage.ReconcileFileServices(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	status, err := s.storage.GetFileServicesStatus()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "file_services_reconciled"})
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleInternalFileServicesReconcile(w http.ResponseWriter, _ *http.Request) {
	if s.storage != nil {
		if err := s.storage.ReconcileFileServices(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// triggerFileServicesReconcile schedules non-blocking reconciliation either in-process
// or via UDS to puqnas-storage when called from puqnas-system.
func (s *Server) triggerFileServicesReconcile() {
	if s.storage != nil && (s.mode == "all" || s.mode == "core" || s.mode == "files") {
		go func() {
			_ = s.storage.ReconcileFileServices()
		}()
		return
	}
	if s.mode == "system" || s.mode == "maint" {
		go func() {
			client := svc.NewUnixHTTPClient(defaultStorageSocket, 5*time.Second)
			req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/file-services/reconcile", nil)
			if err != nil {
				return
			}
			if res, rErr := client.Do(req); rErr == nil {
				_ = res.Body.Close()
			}
		}()
	}
}
