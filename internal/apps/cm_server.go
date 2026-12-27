// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/docker"
)

func (s *Server) registerContainerManagerRoutes() {
	s.mux.HandleFunc("GET /api/v1/docker/overview", s.handleCMOverview)
	s.mux.HandleFunc("GET /api/v1/docker/settings", s.handleCMSettingsGet)
	s.mux.HandleFunc("PUT /api/v1/docker/settings", s.handleCMSettingsPut)

	s.mux.HandleFunc("GET /api/v1/docker/projects", s.handleCMProjectsList)
	s.mux.HandleFunc("POST /api/v1/docker/projects", s.handleCMProjectCreate)
	s.mux.HandleFunc("POST /api/v1/docker/projects/validate", s.handleCMProjectValidate)
	s.mux.HandleFunc("POST /api/v1/docker/projects/import/inspect", s.handleCMProjectImportInspect)
	s.mux.HandleFunc("POST /api/v1/docker/projects/import", s.handleCMProjectImport)
	s.mux.HandleFunc("GET /api/v1/docker/projects/{id}", s.handleCMProjectGet)
	s.mux.HandleFunc("PUT /api/v1/docker/projects/{id}", s.handleCMProjectUpdate)
	s.mux.HandleFunc("DELETE /api/v1/docker/projects/{id}", s.handleCMProjectDelete)
	s.mux.HandleFunc("GET /api/v1/docker/projects/{id}/export", s.handleCMProjectExport)
	s.mux.HandleFunc("GET /api/v1/docker/projects/{id}/logs", s.handleCMProjectLogs)
	s.mux.HandleFunc("POST /api/v1/docker/projects/{id}/{action}", s.handleCMProjectAction)
	s.mux.HandleFunc("GET /api/v1/docker/service-migration", s.handleCMServiceMigrationGet)
	s.mux.HandleFunc("POST /api/v1/docker/service-migration/run", s.handleCMServiceMigrationRun)
	s.mux.HandleFunc("GET /api/v1/docker/operations", s.handleCMOperationsList)
	s.mux.HandleFunc("POST /api/v1/docker/operations/clear-completed", s.handleCMOperationsClearCompleted)
	s.mux.HandleFunc("GET /api/v1/docker/operations/{id}", s.handleCMOperationGet)
	s.mux.HandleFunc("POST /api/v1/docker/operations/{id}/cancel", s.handleCMOperationCancel)
	s.mux.HandleFunc("DELETE /api/v1/docker/operations/{id}", s.handleCMOperationDelete)

	s.mux.HandleFunc("GET /api/v1/docker/fs/roots", s.handleCMFSRoots)
	s.mux.HandleFunc("GET /api/v1/docker/fs/list", s.handleCMFSList)
	s.mux.HandleFunc("POST /api/v1/docker/fs/mkdir", s.handleCMFSMkdir)

	s.mux.HandleFunc("GET /api/v1/docker/containers", s.handleCMContainersList)
	s.mux.HandleFunc("GET /api/v1/docker/containers/stats", s.handleCMContainersStats)
	s.mux.HandleFunc("GET /api/v1/docker/containers/{id}/inspect", s.handleCMContainerInspect)
	s.mux.HandleFunc("GET /api/v1/docker/containers/{id}/stats", s.handleCMContainerStats)
	s.mux.HandleFunc("GET /api/v1/docker/containers/{id}/logs", s.handleCMContainerLogs)
	s.mux.HandleFunc("POST /api/v1/docker/containers/{id}/{action}", s.handleCMContainerAction)
	s.mux.HandleFunc("GET /api/v1/docker/containers/{id}/terminal", s.handleContainerTerminalWS)

	s.mux.HandleFunc("GET /api/v1/docker/volumes/quota", s.handleCMQuotaVolumesList)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota", s.handleCMQuotaVolumeCreate)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/inspect", s.handleCMQuotaVolumeInspect)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/import", s.handleCMQuotaVolumeImport)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/trim-all", s.handleCMQuotaVolumeTrimAll)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/{id}/resize", s.handleCMQuotaVolumeResize)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/{id}/move", s.handleCMQuotaVolumeMove)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/{id}/trim", s.handleCMQuotaVolumeTrim)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/{id}/mount", s.handleCMQuotaVolumeMount)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/{id}/unmount", s.handleCMQuotaVolumeUnmount)
	s.mux.HandleFunc("POST /api/v1/docker/volumes/quota/{id}/relink", s.handleCMQuotaVolumeRelink)
	s.mux.HandleFunc("DELETE /api/v1/docker/volumes/quota/{id}", s.handleCMQuotaVolumeDelete)

	s.mux.HandleFunc("GET /api/v1/docker/devices", s.handleCMDevicesList)

	s.mux.HandleFunc("GET /api/v1/docker/images", s.handleCMImagesList)
	s.mux.HandleFunc("POST /api/v1/docker/images", s.handleCMImagePull)
	s.mux.HandleFunc("POST /api/v1/docker/images/import", s.handleCMImageImport)
	s.mux.HandleFunc("POST /api/v1/docker/images/prune", s.handleCMImagesPrune)
	s.mux.HandleFunc("DELETE /api/v1/docker/images/{id}", s.handleCMImageDelete)

	s.mux.HandleFunc("GET /api/v1/docker/registries", s.handleCMRegistriesList)
	s.mux.HandleFunc("GET /api/v1/docker/registries/search", s.handleCMRegistrySearch)
	s.mux.HandleFunc("POST /api/v1/docker/registries", s.handleCMRegistrySave)
	s.mux.HandleFunc("PUT /api/v1/docker/registries/{id}", s.handleCMRegistrySave)
	s.mux.HandleFunc("POST /api/v1/docker/registries/{id}/activate", s.handleCMRegistryActivate)
	s.mux.HandleFunc("DELETE /api/v1/docker/registries/{id}", s.handleCMRegistryDelete)

	s.mux.HandleFunc("GET /api/v1/docker/networks", s.handleCMNetworksList)
	s.mux.HandleFunc("POST /api/v1/docker/networks", s.handleCMNetworkCreate)
	s.mux.HandleFunc("DELETE /api/v1/docker/networks/{id}", s.handleCMNetworkDelete)

	s.mux.HandleFunc("GET /api/v1/docker/logs", s.handleCMLogsList)
	s.mux.HandleFunc("DELETE /api/v1/docker/logs", s.handleCMLogsClear)
}

func requireContainerManagerOrAdmin(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-PUQ-User")) == "" {
		writeAppError(w, http.StatusUnauthorized, "authentication required")
		return false
	}
	if rejectGuestMutation(w, r) {
		return false
	}
	if isAdminRequest(r) {
		return true
	}
	if hasAllowedApp(r, "container_manager") {
		return true
	}
	writeAppError(w, http.StatusForbidden, "container_manager permission required")
	return false
}

func cmActor(r *http.Request) string {
	u := strings.TrimSpace(r.Header.Get("X-PUQ-User"))
	if u == "" {
		return "admin"
	}
	return u
}

func writeCMError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, os.ErrNotExist) {
		status = http.StatusNotFound
	} else if strings.Contains(strings.ToLower(err.Error()), "forbidden") {
		status = http.StatusForbidden
	}
	writeAppError(w, status, err.Error())
}

func (s *Server) handleCMOverview(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, s.mgr.GetCMOverview(r.Context()))
}

func (s *Server) handleCMSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, s.mgr.GetCMSettings())
}

func (s *Server) handleCMSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body CMSettings
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid settings payload")
		return
	}
	writeAppJSON(w, http.StatusOK, s.mgr.UpdateCMSettings(body, cmActor(r)))
}

func (s *Server) handleCMProjectsList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	s.mgr.maybeAutoMigrate()
	writeAppJSON(w, http.StatusOK, map[string]any{"projects": s.mgr.ListUserProjects(r.Context())})
}

func (s *Server) handleCMProjectCreate(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body CreateUserProjectRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid project payload")
		return
	}
	detail, err := s.mgr.CreateUserProject(r.Context(), body, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleCMProjectValidate(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		Name        string         `json:"name"`
		ComposeYAML string         `json:"compose_yaml"`
		EnvText     string         `json:"env_text"`
		Visual      *CMVisualModel `json:"visual"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid validation payload")
		return
	}
	if body.Visual != nil && len(body.Visual.Services) > 0 && strings.TrimSpace(body.ComposeYAML) == "" {
		rendered := RenderVisualToComposeYAML(body.Name, *body.Visual)
		normalizedVisual, _, nerr := NormalizeVisualModelServiceNames(body.Name, *body.Visual)
		if nerr != nil {
			writeAppJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": nerr.Error()})
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]any{
			"valid":        true,
			"compose_yaml": rendered,
			"visual":       normalizedVisual,
		})
		return
	}
	composeYAML := body.ComposeYAML
	normalizedYAML, _, nerr := NormalizeComposeYAMLServiceNames(body.Name, composeYAML)
	if nerr != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": nerr.Error()})
		return
	}
	composeYAML = normalizedYAML
	visual, err := s.mgr.ValidateComposeYAML(r.Context(), body.Name, composeYAML, body.EnvText)
	if err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	if len(visual.Services) == 0 {
		writeAppJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": "compose.yaml must define at least one service under services:"})
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"valid":        true,
		"visual":       visual,
		"compose_yaml": composeYAML,
	})
}

func (s *Server) handleCMProjectImportInspect(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	req, err := parseCMImportHTTPRequest(w, r)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.SourcePath) != "" {
		if err := s.mgr.authorizeCMPath(cmActor(r), isAdminRequest(r), req.SourcePath, false); err != nil {
			writeCMError(w, err)
			return
		}
	}
	preview, err := s.mgr.InspectProjectImport(r.Context(), req)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppJSON(w, http.StatusOK, preview)
}

func (s *Server) handleCMProjectImport(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	req, err := parseCMImportHTTPRequest(w, r)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.SourcePath) != "" {
		if err := s.mgr.authorizeCMPath(cmActor(r), isAdminRequest(r), req.SourcePath, false); err != nil {
			writeCMError(w, err)
			return
		}
	}
	detail, err := s.mgr.ImportUserProject(r.Context(), req, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, detail)
}

func parseCMImportHTTPRequest(w http.ResponseWriter, r *http.Request) (CMImportRequest, error) {
	var req CMImportRequest
	ctype := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ctype, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, cmImportMaxArchiveBytes+4<<20)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return req, fmt.Errorf("invalid multipart form: %w", err)
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		req.Name = strings.TrimSpace(r.FormValue("name"))
		req.ComposeYAML = r.FormValue("compose_yaml")
		req.EnvText = r.FormValue("env_text")
		req.SourcePath = strings.TrimSpace(r.FormValue("path"))
		req.PathMode = strings.TrimSpace(r.FormValue("path_mode"))
		req.CustomPath = strings.TrimSpace(r.FormValue("custom_path"))
		req.AutoCreateDirs = parseBoolFormValue(r.FormValue("auto_create_dirs"))
		req.StartNow = parseBoolFormValue(r.FormValue("start_now"))

		readFile := func(field string, limit int64) ([]byte, string, bool, error) {
			f, hdr, err := r.FormFile(field)
			if err != nil {
				return nil, "", false, nil
			}
			defer f.Close()
			data, rerr := io.ReadAll(io.LimitReader(f, limit+1))
			if rerr != nil {
				return nil, "", true, fmt.Errorf("read %s: %w", field, rerr)
			}
			if int64(len(data)) > limit {
				return nil, "", true, fmt.Errorf("%s exceeds maximum allowed size of %d MB", field, limit>>20)
			}
			return data, hdr.Filename, true, nil
		}
		if data, fname, ok, err := readFile("archive", cmImportMaxArchiveBytes); err != nil {
			return req, err
		} else if ok {
			req.ArchiveData = data
			req.ArchiveName = fname
		}
		if data, fname, ok, err := readFile("compose", cmImportMaxFileBytes); err != nil {
			return req, err
		} else if ok {
			req.ComposeYAML = string(data)
			if strings.TrimSpace(fname) != "" && strings.TrimSpace(req.Name) == "" {
				base := strings.ToLower(fname)
				if base == "compose.yaml" || base == "compose.yml" || base == "docker-compose.yml" || base == "docker-compose.yaml" {
					// Keep the name empty so it is derived from the compose content or user input.
				}
			}
		}
		if data, _, ok, err := readFile("env", cmImportMaxFileBytes); err != nil {
			return req, err
		} else if ok {
			req.EnvText = string(data)
		}
		return req, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		return req, errors.New("invalid import payload")
	}
	req.Name = strings.TrimSpace(req.Name)
	req.SourcePath = strings.TrimSpace(req.SourcePath)
	req.PathMode = strings.TrimSpace(req.PathMode)
	req.CustomPath = strings.TrimSpace(req.CustomPath)
	return req, nil
}

func parseBoolFormValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Server) handleCMServiceMigrationGet(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	s.mgr.maybeAutoMigrate()
	writeAppJSON(w, http.StatusOK, s.mgr.GetCMServiceMigrationStatus())
}

func (s *Server) handleCMServiceMigrationRun(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	st, err := s.mgr.StartServiceMigration(cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusAccepted, st)
}

func (s *Server) handleCMProjectGet(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	withStats := r.URL.Query().Get("stats") != "0"
	detail, err := s.mgr.GetUserProjectWithStats(r.Context(), r.PathValue("id"), withStats)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, detail)
}

func (s *Server) handleCMProjectUpdate(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		ComposeYAML    string         `json:"compose_yaml"`
		EnvText        string         `json:"env_text"`
		Visual         *CMVisualModel `json:"visual"`
		AutoCreateDirs *bool          `json:"auto_create_dirs"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid project update payload")
		return
	}
	detail, err := s.mgr.UpdateUserProject(r.Context(), r.PathValue("id"), body.ComposeYAML, body.EnvText, body.Visual, body.AutoCreateDirs, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, detail)
}

func (s *Server) handleCMProjectDelete(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	delFiles := r.URL.Query().Get("delete_files") == "true" || r.URL.Query().Get("delete_files") == "1"
	var delVDisks []string
	if raw := strings.TrimSpace(r.URL.Query().Get("delete_vdisks")); raw != "" {
		delVDisks = strings.Split(raw, ",")
	}
	if err := s.mgr.DeleteUserProject(r.Context(), r.PathValue("id"), delFiles, delVDisks, cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleCMProjectExport(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	filename, tarBytes, err := s.mgr.ExportProjectTar(r.PathValue("id"))
	if err != nil {
		writeCMError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(tarBytes)
}

func (s *Server) handleCMProjectLogs(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	svcName := r.URL.Query().Get("service")
	logs, err := s.mgr.GetUserProjectLogs(r.Context(), r.PathValue("id"), svcName, tail)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

func (s *Server) handleCMProjectAction(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	action := r.PathValue("action")
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartProjectComposeOperation(id, action, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	stream := r.URL.Query().Get("stream") == "1" || strings.Contains(r.Header.Get("Accept"), "text/event-stream")

	if !stream {
		var lines []string
		err := s.mgr.RunProjectComposeAction(r.Context(), id, action, cmActor(r), func(line string) {
			lines = append(lines, line)
		})
		if err != nil {
			writeAppJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "lines": lines})
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]any{"ok": true, "lines": lines})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, _ := w.(http.Flusher)

	emit := func(ev string, payload any) {
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}

	emit("log", map[string]string{"line": fmt.Sprintf("[puq-cm] Running docker compose %s...", action)})
	err := s.mgr.RunProjectComposeAction(r.Context(), id, action, cmActor(r), func(line string) {
		emit("log", map[string]string{"line": line})
	})
	if err != nil {
		emit("done", map[string]any{"ok": false, "error": err.Error()})
		return
	}
	emit("done", map[string]any{"ok": true})
}

func (s *Server) handleCMOperationsList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"operations": s.mgr.ListCMOperations()})
}

func (s *Server) handleCMOperationGet(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	op, ok := s.mgr.GetCMOperation(r.PathValue("id"))
	if !ok {
		writeAppError(w, http.StatusNotFound, "operation not found")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"operation": op})
}

func (s *Server) handleCMOperationCancel(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if err := s.mgr.CancelCMOperation(r.PathValue("id")); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCMOperationDelete(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if err := s.mgr.RemoveCMOperation(r.PathValue("id")); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleCMOperationsClearCompleted(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	cleared := s.mgr.ClearCompletedCMOperations()
	writeAppJSON(w, http.StatusOK, map[string]any{"cleared": cleared})
}

func (s *Server) handleCMFSRoots(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	isAdmin := r.Header.Get("X-PUQ-Is-Admin") == "true"
	roots, err := s.mgr.ListCMBrowseRoots(r.Context(), cmActor(r), isAdmin)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"roots": roots})
}

func (s *Server) handleCMFSList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	entries, err := s.mgr.ListCMBrowseDir(r.Context(), cmActor(r), isAdminRequest(r), r.URL.Query().Get("path"))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleCMFSMkdir(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		ParentPath string `json:"parent_path"`
		Path       string `json:"path"`
		Name       string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid mkdir payload")
		return
	}
	parentPath := strings.TrimSpace(body.ParentPath)
	if parentPath == "" {
		parentPath = strings.TrimSpace(body.Path)
	}
	ent, err := s.mgr.CreateCMBrowseDir(r.Context(), cmActor(r), isAdminRequest(r), parentPath, body.Name)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, ent)
}

func (s *Server) handleCMContainersList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	withStats := r.URL.Query().Get("stats") != "0"
	writeAppJSON(w, http.StatusOK, map[string]any{"containers": s.mgr.ListUserContainers(r.Context(), withStats)})
}

func (s *Server) handleCMContainersStats(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{
		"stats":      s.mgr.ListUserContainerStats(r.Context()),
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleCMContainerInspect(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	ins, err := s.mgr.InspectUserContainer(r.Context(), r.PathValue("id"))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, ins)
}

func (s *Server) handleCMContainerStats(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	res, err := s.mgr.UserContainerStats(r.Context(), r.PathValue("id"))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleCMContainerLogs(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	stdout := r.URL.Query().Get("stdout") != "0"
	stderr := r.URL.Query().Get("stderr") != "0"
	ts := r.URL.Query().Get("timestamps") != "0"
	logs, err := s.mgr.UserContainerLogs(r.Context(), r.PathValue("id"), tail, stdout, stderr, ts)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

func (s *Server) handleCMContainerAction(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	action := r.PathValue("action")
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartContainerActionOperation(r.Context(), id, action, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	if err := s.mgr.RunUserContainerAction(r.Context(), id, action, cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCMQuotaVolumesList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"volumes": s.mgr.ListQuotaVolumes(r.Context())})
}

func (s *Server) handleCMQuotaVolumeCreate(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body CreateQuotaVolumeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid quota volume payload")
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartCreateQuotaVolumeOperation(body, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	rec, err := s.mgr.CreateQuotaVolume(r.Context(), body)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleCMQuotaVolumeInspect(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		ImagePath string `json:"image_path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.ImagePath) == "" {
		writeAppError(w, http.StatusBadRequest, "image_path is required")
		return
	}
	res, err := s.mgr.InspectQuotaVolumeImage(r.Context(), body.ImagePath)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleCMQuotaVolumeImport(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body ImportQuotaVolumeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid import payload")
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartImportQuotaVolumeOperation(body, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	rec, err := s.mgr.ImportQuotaVolume(r.Context(), body, cmActor(r), nil)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleCMQuotaVolumeResize(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		SizeBytes uint64 `json:"size_bytes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || body.SizeBytes == 0 {
		writeAppError(w, http.StatusBadRequest, "size_bytes is required")
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartResizeQuotaVolumeOperation(r.PathValue("id"), body.SizeBytes, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	rec, err := s.mgr.ResizeQuotaVolume(r.Context(), r.PathValue("id"), body.SizeBytes, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, rec)
}

func (s *Server) handleCMQuotaVolumeMove(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body MoveQuotaVolumeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid move payload")
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartMoveQuotaVolumeOperation(r.Context(), r.PathValue("id"), body, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	rec, err := s.mgr.MoveQuotaVolume(r.Context(), r.PathValue("id"), body, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, rec)
}

func (s *Server) handleCMQuotaVolumeTrim(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartTrimQuotaVolumeOperation(r.PathValue("id"), cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	rec, out, err := s.mgr.TrimQuotaVolume(r.Context(), r.PathValue("id"), cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"volume": rec, "output": out})
}

func (s *Server) handleCMQuotaVolumeTrimAll(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartTrimQuotaVolumeOperation("all", cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	res, err := s.mgr.TrimQuotaVolumesBatch(r.Context(), "all", cmActor(r), nil)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleCMQuotaVolumeMount(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	rec, err := s.mgr.MountQuotaVolume(r.Context(), r.PathValue("id"), cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, rec)
}

func (s *Server) handleCMQuotaVolumeUnmount(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	rec, err := s.mgr.UnmountQuotaVolume(r.Context(), r.PathValue("id"), cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, rec)
}

func (s *Server) handleCMQuotaVolumeRelink(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		ImagePath string `json:"image_path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.ImagePath) == "" {
		writeAppError(w, http.StatusBadRequest, "image_path is required")
		return
	}
	rec, err := s.mgr.RelinkQuotaVolume(r.Context(), r.PathValue("id"), body.ImagePath, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, rec)
}

func (s *Server) handleCMQuotaVolumeDelete(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	keepFile := r.URL.Query().Get("keep_file") == "true" || r.URL.Query().Get("keep_file") == "1"
	if err := s.mgr.DeleteQuotaVolumeWithOpts(r.Context(), r.PathValue("id"), keepFile, cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true, "keep_file": keepFile})
}

func (s *Server) handleCMDevicesList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"devices": s.mgr.ListHostDevices(r.Context())})
}

func (s *Server) handleCMImagesList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"images": s.mgr.ListUserImages(r.Context())})
}

func (s *Server) handleCMImagePull(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body struct {
		Image string `json:"image"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil || strings.TrimSpace(body.Image) == "" {
		writeAppError(w, http.StatusBadRequest, "image is required")
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartPullImageOperation(body.Image, cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	stream := r.URL.Query().Get("stream") == "1" || strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	if !stream {
		if err := s.mgr.PullUserImage(r.Context(), body.Image, cmActor(r), nil); err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]any{"pulled": body.Image})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, _ := w.(http.Flusher)

	emit := func(ev string, payload any) {
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}

	err := s.mgr.PullUserImage(r.Context(), body.Image, cmActor(r), func(p docker.PullProgress) {
		emit("progress", p)
	})
	if err != nil {
		emit("done", map[string]any{"ok": false, "error": err.Error()})
		return
	}
	emit("done", map[string]any{"ok": true, "image": body.Image})
}

func (s *Server) handleCMImageImport(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 1024<<20))
	if err != nil || len(data) == 0 {
		writeAppError(w, http.StatusBadRequest, "image tar archive body is required")
		return
	}
	if err := s.mgr.ImportUserImageTar(r.Context(), data, cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"imported": true})
}

func (s *Server) handleCMImagesPrune(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if r.URL.Query().Get("async") == "1" {
		op, err := s.mgr.StartPruneImagesOperation(cmActor(r))
		if err != nil {
			writeCMError(w, err)
			return
		}
		writeAppJSON(w, http.StatusAccepted, map[string]any{"operation": op})
		return
	}
	res, err := s.mgr.PruneUserImages(r.Context(), cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleCMImageDelete(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	force := r.URL.Query().Get("force") == "true" || r.URL.Query().Get("force") == "1"
	if err := s.mgr.RemoveUserImage(r.Context(), r.PathValue("id"), force, cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleCMRegistriesList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"registries": s.mgr.ListRegistries()})
}

func (s *Server) handleCMRegistrySearch(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	q := r.URL.Query().Get("q")
	items, err := s.mgr.SearchRegistry(r.Context(), q)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"results": items})
}

func (s *Server) handleCMRegistrySave(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body CMRegistry
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid registry payload")
		return
	}
	if id := r.PathValue("id"); id != "" {
		body.ID = id
	}
	saved, err := s.mgr.SaveRegistry(body, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, saved)
}

func (s *Server) handleCMRegistryActivate(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if err := s.mgr.SetActiveRegistry(r.PathValue("id"), cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"active": r.PathValue("id")})
}

func (s *Server) handleCMRegistryDelete(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if err := s.mgr.DeleteRegistry(r.PathValue("id"), cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleCMNetworksList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	nets, err := s.mgr.ListUserNetworks(r.Context())
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"networks": nets})
}

func (s *Server) handleCMNetworkCreate(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	var body CreateUserNetworkRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid network payload")
		return
	}
	id, err := s.mgr.CreateUserNetwork(r.Context(), body, cmActor(r))
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleCMNetworkDelete(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	if err := s.mgr.DeleteUserNetwork(r.Context(), r.PathValue("id"), cmActor(r)); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleCMLogsList(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"logs": s.mgr.ListCMLogs()})
}

func (s *Server) handleCMLogsClear(w http.ResponseWriter, r *http.Request) {
	if !requireContainerManagerOrAdmin(w, r) {
		return
	}
	s.mgr.ClearCMLogs(cmActor(r))
	writeAppJSON(w, http.StatusOK, map[string]any{"cleared": true})
}
