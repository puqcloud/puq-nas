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
	"github.com/puqcloud/puq-nas/internal/svc"
)

func (s *Server) registerSharedFolderRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/storage/shared-folders", s.handleSharedFoldersList)
	mux.HandleFunc("POST /api/v1/storage/shared-folders", s.handleSharedFoldersCreate)
	mux.HandleFunc("GET /api/v1/storage/shared-folders/permissions-report", s.handleSharedFoldersPermissionsReport)
	mux.HandleFunc("POST /api/v1/storage/shared-folders/empty-all-recycle", s.handleSharedFoldersEmptyAllRecycle)
	mux.HandleFunc("GET /api/v1/storage/shared-folders/{id}", s.handleSharedFolderGet)
	mux.HandleFunc("PUT /api/v1/storage/shared-folders/{id}", s.handleSharedFolderUpdate)
	mux.HandleFunc("DELETE /api/v1/storage/shared-folders/{id}", s.handleSharedFolderDelete)
	mux.HandleFunc("POST /api/v1/storage/shared-folders/{id}/empty-recycle", s.handleSharedFolderEmptyRecycle)
	mux.HandleFunc("POST /api/v1/storage/shared-folders/{id}/apply-acls", s.handleSharedFolderApplyACLs)
	mux.HandleFunc("POST /api/v1/storage/users/{username}/home-sync", s.handleStorageUserHomeSync)
}

func (s *Server) handleSharedFoldersList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppStorageManager); !ok {
		return
	}
	folders, err := s.storage.ListSharedFolders()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
}

func (s *Server) handleSharedFolderGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel, runtime.AppStorageManager); !ok {
		return
	}
	sf, err := s.storage.GetSharedFolder(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sf)
}

func (s *Server) handleSharedFoldersCreate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req storage.CreateSharedFolderRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", req.Name, req.Name, "shared_folder_create", fmt.Sprintf("Create Shared Folder %s", req.Name), "Creating Btrfs subvolume & applying permissions...", func() error {
			sf, err := s.storage.CreateSharedFolder(req)
			if err != nil {
				return err
			}
			s.triggerFileServicesReconcile()
			s.events.Publish("storage.changed", map[string]string{"reason": "shared_folder_created", "id": sf.ID})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	sf, err := s.storage.CreateSharedFolder(req)
	if err != nil {
		code := http.StatusBadRequest
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "already exists") {
			code = http.StatusConflict
		} else if strings.Contains(low, "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	s.events.Publish("storage.changed", map[string]string{"reason": "shared_folder_created", "id": sf.ID})
	writeJSON(w, http.StatusCreated, sf)
}

func (s *Server) handleSharedFolderUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	var req storage.UpdateSharedFolderRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	sf, err := s.storage.UpdateSharedFolder(id, req)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	s.events.Publish("storage.changed", map[string]string{"reason": "shared_folder_updated", "id": sf.ID})
	writeJSON(w, http.StatusOK, sf)
}

func (s *Server) handleSharedFolderDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	var req struct {
		Confirm bool `json:"confirm"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	if !req.Confirm && strings.EqualFold(r.URL.Query().Get("confirm"), "true") {
		req.Confirm = true
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", id, id, "shared_folder_delete", fmt.Sprintf("Delete Shared Folder %s", id), "Removing shared folder & subvolume...", func() error {
			if err := s.storage.DeleteSharedFolder(id, req.Confirm); err != nil {
				return err
			}
			s.triggerFileServicesReconcile()
			s.events.Publish("storage.changed", map[string]string{"reason": "shared_folder_deleted", "id": id})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.DeleteSharedFolder(id, req.Confirm); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	s.events.Publish("storage.changed", map[string]string{"reason": "shared_folder_deleted", "id": id})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleSharedFolderEmptyRecycle(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", id, id, "empty_recycle_bin", fmt.Sprintf("Empty Recycle Bin (%s)", id), "Purging #recycle items...", func() error {
			if err := s.storage.EmptyRecycleBin(id); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "recycle_emptied", "id": id})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	if err := s.storage.EmptyRecycleBin(id); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "recycle_emptied", "id": id})
	writeJSON(w, http.StatusOK, map[string]any{"emptied": id})
}

func (s *Server) handleSharedFoldersEmptyAllRecycle(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	if isAsyncStorageReq(r) {
		jobID := s.storage.RunAsyncStorageTask("volume", "all", "All Shared Folders", "empty_all_recycle_bins", "Empty All Recycle Bins", "Purging #recycle across all shared folders...", func() error {
			if _, err := s.storage.EmptyAllRecycleBins(); err != nil {
				return err
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "all_recycle_emptied"})
			return nil
		})
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	cleared, err := s.storage.EmptyAllRecycleBins()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "all_recycle_emptied"})
	writeJSON(w, http.StatusOK, map[string]any{"emptied_count": cleared})
}

func (s *Server) handleSharedFoldersPermissionsReport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	csvBytes, err := s.storage.ExportPermissionsReport()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="puqnas-permissions-report.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(csvBytes)
}

func (s *Server) handleSharedFolderApplyACLs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	var req struct {
		UserPerms  map[string]string `json:"user_perms"`
		GroupPerms map[string]string `json:"group_perms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.storage.ApplyFolderACLs(id, req.UserPerms, req.GroupPerms); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	writeJSON(w, http.StatusOK, map[string]any{"applied": id})
}

func (s *Server) handleStorageUserHomeSync(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := r.PathValue("username")
	var req struct {
		UID        int    `json:"uid"`
		GID        int    `json:"gid"`
		QuotaBytes uint64 `json:"quota_bytes"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	synced, homePath, err := s.storage.SyncUserHomeSubvolume(username, req.UID, req.GID, req.QuotaBytes)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"synced":    synced,
		"home_path": homePath,
	})
}

func (s *Server) handleInternalDeleteUserHome(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeError(w, http.StatusServiceUnavailable, "storage manager unavailable")
		return
	}
	username := r.PathValue("username")
	if err := s.storage.DeleteUserHomeSubvolume(username); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) deleteUserHomeInStorage(username string) {
	if s.storage != nil {
		_ = s.storage.DeleteUserHomeSubvolume(username)
		return
	}
	if s.mode == "system" {
		c := svc.NewUnixHTTPClient(defaultStorageSocket, 5*time.Second)
		req, err := http.NewRequest(http.MethodDelete, "http://unix/internal/v1/storage/users/"+username+"/home", nil)
		if err != nil {
			return
		}
		resp, err := c.Do(req)
		if err == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}
}
