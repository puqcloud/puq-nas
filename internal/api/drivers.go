// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
)

func (s *Server) registerDriverRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/drivers", s.handleDriversOverview)
	mux.HandleFunc("GET /api/v1/drivers/operations", s.handleDriverOperationsList)
	mux.HandleFunc("GET /api/v1/drivers/{id}/operation", s.handleDriverOperationGet)
	mux.HandleFunc("POST /api/v1/drivers/{id}/cancel", s.handleDriverOperationCancel)
	mux.HandleFunc("POST /api/v1/drivers/licenses/accept", s.handleDriverAcceptLicense)
	mux.HandleFunc("POST /api/v1/drivers/{id}/install", s.handleDriverInstall)
	mux.HandleFunc("POST /api/v1/drivers/{id}/enable", s.handleDriverEnable)
	mux.HandleFunc("POST /api/v1/drivers/{id}/disable", s.handleDriverDisable)
	mux.HandleFunc("POST /api/v1/drivers/{id}/rollback", s.handleDriverRollback)
	mux.HandleFunc("DELETE /api/v1/drivers/{id}", s.handleDriverRemove)
	mux.HandleFunc("POST /api/v1/drivers/upload", s.handleDriverUpload)
	mux.HandleFunc("PUT /api/v1/drivers/repository", s.handleDriverRepositoryPut)
}

func (s *Server) handleDriversOverview(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	ov, err := s.drivers.Overview(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleDriverAcceptLicense(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	username, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var req struct {
		PackageID string `json:"package_id"`
		Version   string `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	rec, err := s.drivers.AcceptLicense(req.PackageID, req.Version, username, clientIPFromRequest(r))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleDriverOperationsList(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"operations": s.drivers.ListOperations()})
}

func (s *Server) handleDriverOperationGet(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	op, found := s.drivers.GetOperation(id)
	if !found {
		writeError(w, http.StatusNotFound, "no operation found for driver")
		return
	}
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) handleDriverOperationCancel(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.drivers.CancelOperation(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cancelling": true})
}

func (s *Server) handleDriverInstall(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	username, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Version string `json:"version"`
		Async   bool   `json:"async"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	}
	if req.Async {
		op, err := s.drivers.StartInstallDriverAsync(id, strings.TrimSpace(req.Version), username, clientIPFromRequest(r))
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "license acceptance") {
				status = http.StatusPreconditionRequired
			} else if strings.Contains(err.Error(), "already running") {
				status = http.StatusConflict
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, op)
		return
	}

	view, err := s.drivers.InstallDriverWithVersion(r.Context(), id, strings.TrimSpace(req.Version), username, clientIPFromRequest(r))
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "license acceptance") {
			status = http.StatusPreconditionRequired
		}
		writeError(w, status, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "driver_installed"})
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDriverEnable(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.drivers.EnableDriver(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "driver_enabled"})
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": true})
}

func (s *Server) handleDriverDisable(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.drivers.DisableDriver(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "driver_disabled"})
	writeJSON(w, http.StatusOK, map[string]bool{"disabled": true})
}

func (s *Server) handleDriverRollback(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.drivers.RollbackDriver(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "driver_rolled_back"})
	writeJSON(w, http.StatusOK, map[string]bool{"rolled_back": true})
}

func (s *Server) handleDriverRemove(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.drivers.RemoveDriver(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "driver_removed"})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (s *Server) handleDriverUpload(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	username, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data upload")
		return
	}

	acceptLicense := r.URL.Query().Get("accept_license") == "1" || r.URL.Query().Get("accept_license") == "true"
	stageDir := ""
	if s.storage != nil {
		if td, tErr := s.storage.ResolveConfiguredRoleDir("temp_storage"); tErr == nil && td != "" {
			stageDir = td + "/downloads"
			_ = os.MkdirAll(stageDir, 0o755)
		}
	}
	tmpFile, err := os.CreateTemp(stageDir, "puqdrv-upload-*.puqdrv")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	gotFile := false
	for {
		part, pErr := mr.NextPart()
		if pErr != nil {
			break
		}
		if part.FormName() == "package" || part.FormName() == "file" {
			if _, cErr := io.Copy(tmpFile, part); cErr != nil {
				_ = part.Close()
				writeError(w, http.StatusBadRequest, cErr.Error())
				return
			}
			gotFile = true
			_ = part.Close()
			break
		}
		_ = part.Close()
	}
	_ = tmpFile.Close()
	if !gotFile {
		writeError(w, http.StatusBadRequest, "multipart form field 'package' is required")
		return
	}

	view, err := s.drivers.InstallFromPuqDrv(r.Context(), tmpPath, username, clientIPFromRequest(r), acceptLicense)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "license acceptance") {
			status = http.StatusPreconditionRequired
		}
		writeError(w, status, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "driver_uploaded"})
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDriverRepositoryPut(w http.ResponseWriter, r *http.Request) {
	if s.drivers == nil {
		writeError(w, http.StatusServiceUnavailable, "driver manager unavailable")
		return
	}
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		RepositoryURL string `json:"repository_url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.drivers.SetRepositoryURL(req.RepositoryURL); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"repository_url": req.RepositoryURL})
}
