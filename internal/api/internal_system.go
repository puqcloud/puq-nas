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
)

func (s *Server) registerInternalSystemRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /internal/v1/session/validate", s.handleInternalSessionValidate)
	mux.HandleFunc("GET /internal/v1/session/peer-uid", s.handleInternalSessionPeerUID)
	mux.HandleFunc("POST /internal/v1/auth/verify-password", s.handleInternalVerifyPassword)
	mux.HandleFunc("GET /internal/v1/vault/key", s.handleInternalVaultKey)
	mux.HandleFunc("GET /internal/v1/vault/file", s.handleInternalVaultReadFile)
	mux.HandleFunc("PUT /internal/v1/vault/file", s.handleInternalVaultWriteFile)
	mux.HandleFunc("POST /internal/v1/identity/purge-folder-perms", s.handleInternalPurgeFolderPerms)
	mux.HandleFunc("POST /internal/v1/identity/seed-app-perms", s.handleInternalSeedAppPerms)
	mux.HandleFunc("POST /internal/v1/identity/purge-app-perms", s.handleInternalPurgeAppPerms)
	mux.HandleFunc("POST /internal/v1/system/update/check", s.handleInternalOnlineUpdateCheck)
}

func (s *Server) handleInternalSessionValidate(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.Header.Get("X-Session-Token"))
	if tok == "" {
		tok = readSessionToken(r)
	}
	clientIP := strings.TrimSpace(r.Header.Get("X-PUQ-Client-IP"))
	writeJSON(w, http.StatusOK, s.runtime.ResolveSessionInfoWithIP(tok, clientIP))
}

func (s *Server) handleInternalSessionPeerUID(w http.ResponseWriter, r *http.Request) {
	uidStr := strings.TrimSpace(r.URL.Query().Get("uid"))
	uid, err := strconv.Atoi(uidStr)
	if err != nil || uid < 0 {
		writeError(w, http.StatusBadRequest, "valid non-negative uid is required")
		return
	}
	writeJSON(w, http.StatusOK, s.runtime.ResolvePeerUIDSession(uid))
}

func (s *Server) handleInternalVerifyPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	valid := s.runtime.VerifyUserPassword(req.Username, req.Password)
	writeJSON(w, http.StatusOK, map[string]any{
		"valid": valid,
	})
}

func (s *Server) handleInternalVaultKey(w http.ResponseWriter, _ *http.Request) {
	key, ok := s.runtime.MasterKey()
	writeJSON(w, http.StatusOK, map[string]any{
		"locked":     !ok,
		"master_key": key,
	})
}

func (s *Server) handleInternalVaultReadFile(w http.ResponseWriter, r *http.Request) {
	if s.runtime.IsLocked() {
		writeError(w, http.StatusLocked, "system is locked")
		return
	}
	relPath := r.URL.Query().Get("path")
	data, err := s.runtime.ReadVaultFile(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleInternalVaultWriteFile(w http.ResponseWriter, r *http.Request) {
	if s.runtime.IsLocked() {
		writeError(w, http.StatusLocked, "system is locked")
		return
	}
	relPath := r.URL.Query().Get("path")
	data, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.runtime.WriteVaultFile(relPath, data); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleInternalPurgeFolderPerms(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeletedID      string   `json:"deleted_id"`
		ValidFolderIDs []string `json:"valid_folder_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.runtime.PurgeSharedFolderPermissions(req.DeletedID, req.ValidFolderIDs); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"purged": true})
}

func (s *Server) handleInternalSeedAppPerms(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AppID     string                    `json:"app_id"`
		Endpoints []runtime.AppEndpointSeed `json:"endpoints"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.runtime.SeedAppEndpointPermissions(req.AppID, req.Endpoints); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleInternalPurgeAppPerms(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AppID string `json:"app_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.runtime.PurgeAppEndpointPermissions(req.AppID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"purged": true})
}
