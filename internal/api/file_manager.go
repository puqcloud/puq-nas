// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func (s *Server) registerFileManagerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/storage/files/roots", s.handleFileRoots)
	mux.HandleFunc("GET /api/v1/storage/files/list", s.handleFileList)
	mux.HandleFunc("POST /api/v1/storage/files/dir-sizes", s.handleFileDirSizes)
	mux.HandleFunc("GET /api/v1/storage/files/properties", s.handleFilePropertiesGet)
	mux.HandleFunc("PUT /api/v1/storage/files/properties", s.handleFilePropertiesUpdate)
	mux.HandleFunc("POST /api/v1/storage/files/mkdir", s.handleFileMkdir)
	mux.HandleFunc("POST /api/v1/storage/files/rename", s.handleFileRename)
	mux.HandleFunc("POST /api/v1/storage/files/upload", s.handleFileUpload)
	mux.HandleFunc("GET /api/v1/storage/files/download", s.handleFileDownload)
	mux.HandleFunc("HEAD /api/v1/storage/files/download", s.handleFileDownload)
	mux.HandleFunc("POST /api/v1/storage/files/check-conflicts", s.handleFileCheckConflicts)
	mux.HandleFunc("GET /api/v1/storage/files/tasks", s.handleFileTasksList)
	mux.HandleFunc("POST /api/v1/storage/files/tasks", s.handleFileTasksCreate)
	mux.HandleFunc("POST /api/v1/storage/files/tasks/clear-completed", s.handleFileTasksClearCompleted)
	mux.HandleFunc("POST /api/v1/storage/files/tasks/{id}/cancel", s.handleFileTaskCancel)
	mux.HandleFunc("DELETE /api/v1/storage/files/tasks/{id}", s.handleFileTaskRemove)
}

func (s *Server) requireSessionUser(w http.ResponseWriter, r *http.Request, requirePasswordChanged bool) (string, bool) {
	info, ok := s.requireAppAccess(w, r, runtime.AppFileManager, requirePasswordChanged)
	if !ok {
		return "", false
	}
	return info.Username, true
}

func writeFileError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	low := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, storage.ErrPermissionDenied):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, os.ErrNotExist) || strings.Contains(low, "not found"):
		writeError(w, http.StatusNotFound, err.Error())
	case strings.Contains(low, "conflict:") || strings.Contains(low, "already exists"):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

func (s *Server) handleFileRoots(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAppAccess(w, r, runtime.AppFileManager, false)
	if !ok {
		return
	}
	incVols := info.IsAdmin && (r.URL.Query().Get("include_volumes") == "1" || strings.EqualFold(r.URL.Query().Get("include_volumes"), "true"))
	roots, err := s.storage.ListAccessibleRootsWithOptions(info.Username, incVols)
	if err != nil {
		writeFileError(w, err)
		return
	}
	for i := range roots {
		roots[i] = storage.SanitizeFileRootForCaller(roots[i], info.IsAdmin)
	}
	writeJSON(w, http.StatusOK, map[string]any{"roots": roots})
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireAppAccess(w, r, runtime.AppFileManager, false)
	if !ok {
		return
	}
	vpath := r.URL.Query().Get("path")
	search := r.URL.Query().Get("search")
	root, entries, err := s.storage.ListDirectory(info.Username, vpath, search)
	if err != nil {
		writeFileError(w, err)
		return
	}
	root = storage.SanitizeFileRootForCaller(root, info.IsAdmin)
	writeJSON(w, http.StatusOK, map[string]any{
		"root":    root,
		"path":    vpath,
		"entries": entries,
	})
}

func (s *Server) handleFileDirSizes(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, false)
	if !ok {
		return
	}
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	sizes, err := s.storage.ComputeDirectorySizes(r.Context(), username, req.Paths)
	if err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sizes": sizes})
}

func (s *Server) handleFilePropertiesGet(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, false)
	if !ok {
		return
	}
	props, err := s.storage.GetFileProperties(username, r.URL.Query().Get("path"))
	if err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, props)
}

func (s *Server) handleFilePropertiesUpdate(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	var req storage.FilePropertiesUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	props, err := s.storage.UpdateFileProperties(username, req)
	if err != nil {
		writeFileError(w, err)
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "file_properties_updated"})
	writeJSON(w, http.StatusOK, props)
}

func (s *Server) handleFileMkdir(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	var req struct {
		ParentPath string `json:"parent_path"`
		Name       string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	entry, err := s.storage.CreateDirectory(username, req.ParentPath, req.Name)
	if err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleFileRename(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Path    string `json:"path"`
		NewName string `json:"new_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	entry, err := s.storage.RenamePath(username, req.Path, req.NewName)
	if err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data upload")
		return
	}

	destPath := r.URL.Query().Get("dest")
	relPath := r.URL.Query().Get("relative_path")
	conflictPolicy := r.URL.Query().Get("conflict_policy")
	declaredSize, _ := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)

	for {
		part, nextErr := mr.NextPart()
		if nextErr != nil {
			if errors.Is(nextErr, io.EOF) {
				break
			}
			writeError(w, http.StatusBadRequest, nextErr.Error())
			return
		}
		formName := part.FormName()
		if formName != "file" {
			valBytes, _ := io.ReadAll(io.LimitReader(part, 16*1024))
			_ = part.Close()
			val := strings.TrimSpace(string(valBytes))
			switch formName {
			case "dest":
				if val != "" {
					destPath = val
				}
			case "relative_path":
				if val != "" {
					relPath = val
				}
			case "conflict_policy":
				if val != "" {
					conflictPolicy = val
				}
			case "size":
				if parsed, pErr := strconv.ParseInt(val, 10, 64); pErr == nil {
					declaredSize = parsed
				}
			}
			continue
		}

		if relPath == "" {
			relPath = part.FileName()
		}
		entry, saveErr := s.storage.SaveUploadedFile(username, destPath, relPath, conflictPolicy, part, declaredSize)
		_ = part.Close()
		if saveErr != nil {
			writeFileError(w, saveErr)
			return
		}
		writeJSON(w, http.StatusCreated, entry)
		return
	}
	writeError(w, http.StatusBadRequest, "multipart field 'file' is required")
}

func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, false)
	if !ok {
		return
	}
	rawPaths := r.URL.Query()["path"]
	var vpaths []string
	for _, p := range rawPaths {
		for _, item := range strings.Split(p, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				vpaths = append(vpaths, trimmed)
			}
		}
	}
	if err := s.storage.StreamDownload(w, r, username, vpaths); err != nil {
		writeFileError(w, err)
	}
}

func (s *Server) handleFileCheckConflicts(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Sources     []string `json:"sources"`
		Destination string   `json:"destination"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	conflicts, err := s.storage.CheckConflicts(username, req.Sources, req.Destination)
	if err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conflicts": conflicts})
}

func (s *Server) handleFileTasksList(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, false)
	if !ok {
		return
	}
	tasks := s.storage.ListFileTasks(username, false)
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleFileTasksCreate(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	var req storage.StartFileTaskRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	task, err := s.storage.StartFileTask(username, req)
	if err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

func (s *Server) handleFileTaskCancel(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	if err := s.storage.CancelFileTask(username, r.PathValue("id"), false); err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"cancelling": r.PathValue("id")})
}

func (s *Server) handleFileTaskRemove(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	if err := s.storage.RemoveFileTask(username, r.PathValue("id"), false); err != nil {
		writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"removed": r.PathValue("id")})
}

func (s *Server) handleFileTasksClearCompleted(w http.ResponseWriter, r *http.Request) {
	username, ok := s.requireSessionUser(w, r, true)
	if !ok {
		return
	}
	removed := s.storage.ClearCompletedFileTasks(username, false)
	writeJSON(w, http.StatusOK, map[string]int{"removed": removed})
}
