// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/storage"
)

// ExternalCMRestoreBeginRequest starts a streaming Container Manager restore tracked in CM operations.
type ExternalCMRestoreBeginRequest struct {
	Mode              string `json:"mode"`
	SourceProjectID   string `json:"source_project_id,omitempty"`
	SourceProjectUUID string `json:"source_project_uuid,omitempty"`
	Name              string `json:"name,omitempty"`
	TargetStorageID   string `json:"target_storage_id,omitempty"`
	TotalBytes        int64  `json:"total_bytes,omitempty"`
	Actor             string `json:"actor,omitempty"`
}

// ExternalCMRestoreBeginResponse returns the target directory and CM operation ID.
type ExternalCMRestoreBeginResponse struct {
	OpID        string `json:"op_id"`
	ProjectID   string `json:"project_id"`
	ProjectUUID string `json:"project_uuid"`
	ProjectName string `json:"project_name"`
	StorageID   string `json:"storage_id"`
	TargetDir   string `json:"target_dir"`
	CreatedNew  bool   `json:"created_new"`
}

// ExternalCMRestoreProgressRequest updates live streaming restore progress.
type ExternalCMRestoreProgressRequest struct {
	OpID       string  `json:"op_id"`
	Phase      string  `json:"phase,omitempty"`
	Percent    float64 `json:"percent"`
	BytesDone  int64   `json:"bytes_done"`
	BytesTotal int64   `json:"bytes_total"`
}

// ExternalCMRestoreFinishRequest finalizes or rolls back a streaming Container Manager restore.
type ExternalCMRestoreFinishRequest struct {
	OpID       string `json:"op_id"`
	ProjectID  string `json:"project_id"`
	StorageID  string `json:"storage_id"`
	TargetDir  string `json:"target_dir"`
	Mode       string `json:"mode"`
	CreatedNew bool   `json:"created_new"`
	Success    bool   `json:"success"`
	StartAfter bool   `json:"start_after,omitempty"`
	Error      string `json:"error,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

func (m *Manager) resolveExternalCMStoragePool(ctx context.Context, targetStorageID string) (CMStoragePool, error) {
	m.ensureCMLoaded()
	reqID := strings.TrimSpace(targetStorageID)
	pools := m.ListCMStoragePools(ctx)

	isEligible := func(p CMStoragePool) bool {
		if !p.Enabled || p.Type == "pbs" || !p.Online || strings.TrimSpace(p.Path) == "" {
			return false
		}
		if len(p.ContentTypes) > 0 {
			allowsProjects := false
			for _, ct := range p.ContentTypes {
				if ct == "projects" {
					allowsProjects = true
					break
				}
			}
			if !allowsProjects {
				return false
			}
		}
		if strings.HasPrefix(p.Path, "/mnt/volumes/") {
			parts := strings.Split(strings.TrimPrefix(p.Path, "/mnt/volumes/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				st := storage.InspectVolumeMountState(filepath.Join("/mnt/volumes", parts[0]))
				if !st.Mounted || st.ReadOnly {
					return false
				}
			}
		} else if p.Type == "nfs" && !isMountPointActive(p.Path) {
			return false
		}
		return true
	}

	if reqID != "" {
		for _, p := range pools {
			if isEligible(p) && p.ID == reqID {
				return p, nil
			}
		}
		for _, p := range pools {
			if isEligible(p) && p.VolumeID == reqID && p.IsDefault {
				return p, nil
			}
		}
		for _, p := range pools {
			if isEligible(p) && p.VolumeID == reqID {
				return p, nil
			}
		}
		return CMStoragePool{}, fmt.Errorf("target container storage %q not found or offline on this host", reqID)
	}

	for _, p := range pools {
		if isEligible(p) && p.IsDefault {
			return p, nil
		}
	}
	for _, p := range pools {
		if isEligible(p) {
			return p, nil
		}
	}
	return CMStoragePool{}, errors.New("no healthy container storage pool is available on this host")
}

func (m *Manager) deduplicateCMProjectNameLocked(base string, selfID string) string {
	clean := sanitizeCMName(base)
	if clean == "" {
		clean = "restored-stack"
	}
	exists := func(candidate string) bool {
		for id, p := range m.cmProjects {
			if id != selfID && p != nil && strings.EqualFold(p.Name, candidate) {
				return true
			}
		}
		return false
	}
	if !exists(clean) {
		return clean
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", clean, i)
		if !exists(cand) {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", clean, time.Now().Unix())
}

// BeginExternalCMRestore creates or locks the target Compose project and registers a live project_restore operation.
func (m *Manager) BeginExternalCMRestore(ctx context.Context, req ExternalCMRestoreBeginRequest) (ExternalCMRestoreBeginResponse, error) {
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "backup-center"
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "in_place" {
		mode = "clone"
	}
	pool, err := m.resolveExternalCMStoragePool(ctx, req.TargetStorageID)
	if err != nil {
		return ExternalCMRestoreBeginResponse{}, err
	}

	var existingID string
	if mode == "in_place" {
		m.cmMu.RLock()
		for id, p := range m.cmProjects {
			if p == nil {
				continue
			}
			if (req.SourceProjectID != "" && p.ID == req.SourceProjectID) ||
				(req.SourceProjectUUID != "" && p.UUID == req.SourceProjectUUID) ||
				(req.Name != "" && strings.EqualFold(p.Name, req.Name)) {
				existingID = id
				break
			}
		}
		m.cmMu.RUnlock()
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if existingID != "" {
		_ = m.RunProjectComposeAction(ctx, existingID, "down", actor, nil)
		m.cmMu.Lock()
		p := m.cmProjects[existingID]
		if p == nil {
			m.cmMu.Unlock()
			return ExternalCMRestoreBeginResponse{}, os.ErrNotExist
		}
		targetDir := filepath.Clean(p.Path)
		if strings.TrimSpace(req.TargetStorageID) != "" && p.StorageID != pool.ID {
			targetDir = filepath.Join(pool.Path, "projects", p.UUID)
			p.StorageID = pool.ID
			p.StorageName = pool.Name
			p.VolumeID = pool.VolumeID
			p.Path = targetDir
			p.ComposeFile = filepath.Join(targetDir, "compose.yaml")
			p.EnvFile = filepath.Join(targetDir, ".env")
		}
		p.Status = "restoring"
		p.UpdatedAt = now
		projCopy := *p
		m.cmMu.Unlock()

		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return ExternalCMRestoreBeginResponse{}, err
		}
		m.saveCMProjectsToVault()
		m.InvalidateCMCaches()

		st := m.registerCMOperation(CMOperation{
			Kind:        "project_restore",
			Title:       "Restore Project " + projCopy.Name,
			ProjectID:   projCopy.ID,
			ProjectName: projCopy.Name,
			Action:      "restoring",
			Target:      projCopy.Name,
			DestPath:    pool.ID,
			Status:      "running",
			Phase:       "Restoring container project...",
			Percent:     2,
			BytesTotal:  req.TotalBytes,
			Actor:       actor,
		}, nil)
		return ExternalCMRestoreBeginResponse{
			OpID:        st.op.ID,
			ProjectID:   projCopy.ID,
			ProjectUUID: projCopy.UUID,
			ProjectName: projCopy.Name,
			StorageID:   pool.ID,
			TargetDir:   targetDir,
			CreatedNew:  false,
		}, nil
	}

	projUUID := newUUIDv4()
	targetDir := filepath.Join(pool.Path, "projects", projUUID)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return ExternalCMRestoreBeginResponse{}, err
	}

	m.cmMu.Lock()
	projName := m.deduplicateCMProjectNameLocked(req.Name, "")
	proj := CMProject{
		ID:          randomCMID("prj"),
		UUID:        projUUID,
		Name:        projName,
		StorageID:   pool.ID,
		StorageName: pool.Name,
		VolumeID:    pool.VolumeID,
		Path:        targetDir,
		ComposeFile: filepath.Join(targetDir, "compose.yaml"),
		EnvFile:     filepath.Join(targetDir, ".env"),
		PathMode:    "pool",
		Status:      "restoring",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	m.cmProjects[proj.ID] = &proj
	m.cmMu.Unlock()
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()

	st := m.registerCMOperation(CMOperation{
		Kind:        "project_restore",
		Title:       "Restore Project " + proj.Name,
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		Action:      "restoring",
		Target:      proj.Name,
		DestPath:    pool.ID,
		Status:      "running",
		Phase:       "Restoring container project...",
		Percent:     2,
		BytesTotal:  req.TotalBytes,
		Actor:       actor,
	}, nil)

	return ExternalCMRestoreBeginResponse{
		OpID:        st.op.ID,
		ProjectID:   proj.ID,
		ProjectUUID: proj.UUID,
		ProjectName: proj.Name,
		StorageID:   pool.ID,
		TargetDir:   targetDir,
		CreatedNew:  true,
	}, nil
}

// UpdateExternalCMRestore pushes streaming byte/percent progress to an active project_restore operation.
func (m *Manager) UpdateExternalCMRestore(req ExternalCMRestoreProgressRequest) {
	if strings.TrimSpace(req.OpID) == "" {
		return
	}
	m.cmOpsMu.RLock()
	st := m.cmOps[req.OpID]
	m.cmOpsMu.RUnlock()
	if st == nil {
		return
	}
	st.setProgress(req.Phase, req.Percent, req.BytesDone, req.BytesTotal, -1, -1)
	snap := st.snapshot()
	m.PublishEvent("docker.tasks", map[string]string{"op_id": snap.ID, "status": snap.Status})
	m.mirrorCMOpToJobs(snap)
}

// FinishExternalCMRestore finalizes restored Compose files or rolls back on failure.
func (m *Manager) FinishExternalCMRestore(ctx context.Context, req ExternalCMRestoreFinishRequest) error {
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "backup-center"
	}
	m.cmOpsMu.RLock()
	st := m.cmOps[req.OpID]
	m.cmOpsMu.RUnlock()

	if !req.Success {
		m.cmMu.Lock()
		if req.CreatedNew {
			delete(m.cmProjects, req.ProjectID)
		} else if p := m.cmProjects[req.ProjectID]; p != nil {
			p.Status = "stopped"
		}
		m.cmMu.Unlock()
		if req.CreatedNew && strings.TrimSpace(req.TargetDir) != "" {
			_ = os.RemoveAll(req.TargetDir)
		}
		m.saveCMProjectsToVault()
		m.InvalidateCMCaches()
		if st != nil {
			st.finish("failed", req.Error, "")
			fin := st.snapshot()
			m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
			m.mirrorCMOpToJobs(fin)
			go m.saveCMOpsToVault()
		}
		return nil
	}

	composePath := ""
	for _, cname := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
		cand := filepath.Join(req.TargetDir, cname)
		if _, err := os.Stat(cand); err == nil {
			composePath = cand
			break
		}
	}
	if composePath != "" && filepath.Base(composePath) != "compose.yaml" {
		if raw, err := os.ReadFile(composePath); err == nil {
			_ = os.WriteFile(filepath.Join(req.TargetDir, "compose.yaml"), raw, 0o644)
			composePath = filepath.Join(req.TargetDir, "compose.yaml")
		}
	}
	if composePath == "" {
		composePath = filepath.Join(req.TargetDir, "compose.yaml")
	}

	m.cmMu.Lock()
	p := m.cmProjects[req.ProjectID]
	var projCopy CMProject
	if p != nil {
		p.ComposeFile = composePath
		p.Status = "stopped"
		p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		projCopy = *p
	}
	m.cmMu.Unlock()
	if projCopy.ID != "" {
		_ = writeCMProjectMetaFile(&projCopy, nil)
	}
	m.saveCMProjectsToVault()
	m.InvalidateCMCaches()

	if st != nil {
		st.finish("completed", "", fmt.Sprintf("Restored project %s", projCopy.Name))
		fin := st.snapshot()
		m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
		m.mirrorCMOpToJobs(fin)
		go m.saveCMOpsToVault()
	}

	if req.StartAfter && projCopy.ID != "" && m.engine != nil {
		_, _ = m.StartProjectComposeOperation(projCopy.ID, "up", actor)
	}
	return nil
}

func (s *Server) handleInternalCMRestoreBegin(w http.ResponseWriter, r *http.Request) {
	var body ExternalCMRestoreBeginRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res, err := s.mgr.BeginExternalCMRestore(r.Context(), body)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleInternalCMRestoreProgress(w http.ResponseWriter, r *http.Request) {
	var body ExternalCMRestoreProgressRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	s.mgr.UpdateExternalCMRestore(body)
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleInternalCMRestoreFinish(w http.ResponseWriter, r *http.Request) {
	var body ExternalCMRestoreFinishRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := s.mgr.FinishExternalCMRestore(r.Context(), body); err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ExternalCMBackupBeginRequest starts a streaming Container Manager backup tracked in CM operations.
type ExternalCMBackupBeginRequest struct {
	ProjectID   string `json:"project_id,omitempty"`
	ProjectUUID string `json:"project_uuid,omitempty"`
	Name        string `json:"name,omitempty"`
	TotalBytes  int64  `json:"total_bytes,omitempty"`
	Actor       string `json:"actor,omitempty"`
}

// ExternalCMBackupBeginResponse returns the CM operation ID and project metadata.
type ExternalCMBackupBeginResponse struct {
	OpID        string `json:"op_id"`
	ProjectID   string `json:"project_id"`
	ProjectUUID string `json:"project_uuid"`
	ProjectName string `json:"project_name"`
	StorageID   string `json:"storage_id"`
}

// ExternalCMBackupFinishRequest completes or fails a tracked external CM project backup operation.
type ExternalCMBackupFinishRequest struct {
	OpID      string `json:"op_id"`
	ProjectID string `json:"project_id,omitempty"`
	Success   bool   `json:"success"`
	Error     string `json:"error,omitempty"`
	Actor     string `json:"actor,omitempty"`
}

// BeginExternalCMBackup registers a live project_backup operation so Backup Center backups appear in CM.
func (m *Manager) BeginExternalCMBackup(_ context.Context, req ExternalCMBackupBeginRequest) (ExternalCMBackupBeginResponse, error) {
	m.ensureCMLoaded()
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "backup-center"
	}

	var matched *CMProject
	m.cmMu.RLock()
	for _, p := range m.cmProjects {
		if p == nil {
			continue
		}
		if (req.ProjectID != "" && p.ID == req.ProjectID) ||
			(req.ProjectUUID != "" && p.UUID == req.ProjectUUID) ||
			(req.Name != "" && strings.EqualFold(p.Name, req.Name)) {
			cp := *p
			matched = &cp
			break
		}
	}
	m.cmMu.RUnlock()

	if matched == nil {
		return ExternalCMBackupBeginResponse{}, os.ErrNotExist
	}

	st := m.registerCMOperation(CMOperation{
		Kind:        "project_backup",
		Title:       "Backup Project " + matched.Name,
		ProjectID:   matched.ID,
		ProjectName: matched.Name,
		Action:      "backing up",
		Target:      matched.Name,
		DestPath:    matched.StorageID,
		Status:      "running",
		Phase:       "Preparing project backup...",
		Percent:     5,
		BytesTotal:  req.TotalBytes,
		Actor:       actor,
	}, nil)

	return ExternalCMBackupBeginResponse{
		OpID:        st.op.ID,
		ProjectID:   matched.ID,
		ProjectUUID: matched.UUID,
		ProjectName: matched.Name,
		StorageID:   matched.StorageID,
	}, nil
}

// UpdateExternalCMBackup pushes streaming byte/percent progress to an active project_backup operation.
func (m *Manager) UpdateExternalCMBackup(req ExternalCMRestoreProgressRequest) {
	m.UpdateExternalCMRestore(req)
}

// FinishExternalCMBackup marks a tracked project_backup operation completed or failed.
func (m *Manager) FinishExternalCMBackup(req ExternalCMBackupFinishRequest) {
	if strings.TrimSpace(req.OpID) == "" {
		return
	}
	m.cmOpsMu.RLock()
	st := m.cmOps[req.OpID]
	m.cmOpsMu.RUnlock()
	if st == nil {
		return
	}
	if req.Success {
		st.finish("completed", "", "Backed up project "+st.op.ProjectName)
	} else {
		errMsg := strings.TrimSpace(req.Error)
		if errMsg == "" {
			errMsg = "Project backup failed"
		}
		st.finish("failed", errMsg, "")
	}
	fin := st.snapshot()
	m.PublishEvent("docker.tasks", map[string]string{"op_id": fin.ID, "status": fin.Status})
	m.mirrorCMOpToJobs(fin)
	go m.saveCMOpsToVault()
}

func (s *Server) handleInternalCMBackupBegin(w http.ResponseWriter, r *http.Request) {
	var body ExternalCMBackupBeginRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res, err := s.mgr.BeginExternalCMBackup(r.Context(), body)
	if err != nil {
		writeCMError(w, err)
		return
	}
	writeAppJSON(w, http.StatusOK, res)
}

func (s *Server) handleInternalCMBackupProgress(w http.ResponseWriter, r *http.Request) {
	var body ExternalCMRestoreProgressRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	s.mgr.UpdateExternalCMBackup(body)
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleInternalCMBackupFinish(w http.ResponseWriter, r *http.Request) {
	var body ExternalCMBackupFinishRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&body); err != nil {
		writeAppError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	s.mgr.FinishExternalCMBackup(body)
	writeAppJSON(w, http.StatusOK, map[string]any{"ok": true})
}
