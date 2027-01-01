// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/httpapi"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/pbsclient"
	"github.com/puqcloud/puq-nas/internal/remotestorage"
	"github.com/puqcloud/puq-nas/internal/remotestorage/providers"
	"github.com/puqcloud/puq-nas/internal/secrets"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func (s *Server) ensureRemoteStorageManager() *remotestorage.Manager {
	if s.runtime != nil && s.runtime.IsLocked() {
		return nil
	}
	s.remoteStorageMu.Lock()
	if s.remoteStorage == nil {
		baseDir := "/etc/puqnas"
		if st, err := os.Stat(baseDir); err != nil || !st.IsDir() {
			baseDir = filepath.Join(os.TempDir(), "puqnas-remote-storage")
		}
		var secReadHook, cfgReadHook func() ([]byte, error)
		var secWriteHook, cfgWriteHook func([]byte) error
		if s.runtime != nil {
			secReadHook = func() ([]byte, error) { return s.runtime.ReadVaultFile("remote-secrets.json") }
			secWriteHook = func(b []byte) error { return s.runtime.WriteVaultFile("remote-secrets.json", b) }
			cfgReadHook = func() ([]byte, error) { return s.runtime.ReadVaultFile("remote-storage.json") }
			cfgWriteHook = func(b []byte) error { return s.runtime.WriteVaultFile("remote-storage.json", b) }
		}
		sec, secErr := secrets.NewStoreWithVault(filepath.Join(baseDir, "remote-secrets.json"), secReadHook, secWriteHook)
		if secErr != nil {
			s.remoteStorageMu.Unlock()
			return nil
		}
		mgr, err := remotestorage.NewManagerWithVault(
			filepath.Join(baseDir, "remote-storage.json"),
			"/mnt/puq-remote",
			sec,
			cfgReadHook,
			cfgWriteHook,
			providers.NFSProvider{},
			providers.PBSProvider{ResolveBinary: s.resolveOrInstallPBSClient},
			providers.SMBProvider{},
			providers.SFTPProvider{},
			providers.S3Provider{},
		)
		if err == nil {
			mgr.StartHealthLoop(context.Background(), 30*time.Second)
			s.remoteStorage = mgr
		}
	}
	mgr := s.remoteStorage
	s.remoteStorageMu.Unlock()
	if mgr != nil && (s.runtime == nil || !s.runtime.IsLocked()) {
		if s.remoteStorageMountedOnce.CompareAndSwap(false, true) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				s.reconcileRemoteStorageWithVMMVault(ctx, mgr)
				s.reconcileRemoteStorageWithCMVault(ctx, mgr)
				mgr.MountAllEnabled(ctx)
			}()
		}
	}
	return mgr
}

type vmmVaultDatastoreEntry struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Enabled        bool     `json:"enabled"`
	ContentTypes   []string `json:"content_types"`
	Path           string   `json:"path"`
	NFSServer      string   `json:"nfs_server"`
	NFSExport      string   `json:"nfs_export"`
	NFSVersion     string   `json:"nfs_version"`
	PBSServer      string   `json:"pbs_server"`
	PBSDatastore   string   `json:"pbs_datastore"`
	PBSNamespace   string   `json:"pbs_namespace"`
	PBSAuthID      string   `json:"pbs_auth_id"`
	PBSFingerprint string   `json:"pbs_fingerprint"`
}

func (s *Server) reconcileRemoteStorageWithVMMVault(ctx context.Context, mgr *remotestorage.Manager) {
	if s.runtime == nil || s.runtime.IsLocked() || mgr == nil {
		return
	}
	rawDS, err := s.runtime.ReadVaultFile("vm-datastores.json")
	if err != nil || len(rawDS) == 0 {
		return
	}
	var entries []vmmVaultDatastoreEntry
	if err := json.Unmarshal(rawDS, &entries); err != nil {
		var byID map[string]vmmVaultDatastoreEntry
		if json.Unmarshal(rawDS, &byID) != nil {
			return
		}
		for _, v := range byID {
			entries = append(entries, v)
		}
	}
	pbsSecrets := make(map[string]string)
	if rawSec, serr := s.runtime.ReadVaultFile("vm-secrets.json"); serr == nil && len(rawSec) > 0 {
		var secDoc struct {
			PBSSecrets map[string]string `json:"pbs_secrets"`
		}
		if json.Unmarshal(rawSec, &secDoc) == nil && secDoc.PBSSecrets != nil {
			pbsSecrets = secDoc.PBSSecrets
		}
	}

	for _, ds := range entries {
		if ds.ID == "" {
			continue
		}
		dsType := remotestorage.Type(strings.ToLower(strings.TrimSpace(ds.Type)))
		if dsType != remotestorage.TypeNFS && dsType != remotestorage.TypePBS {
			continue
		}
		if _, exists := mgr.Get(ds.ID); exists {
			continue
		}
		enabled := ds.Enabled
		req := remotestorage.AddRequest{
			ID:              ds.ID,
			Name:            ds.Name,
			Type:            dsType,
			Enabled:         &enabled,
			Scopes:          []string{remotestorage.ScopeVMM},
			VMMContentTypes: ds.ContentTypes,
			Server:          ds.NFSServer,
			Export:          ds.NFSExport,
			NFSVersion:      ds.NFSVersion,
			MountPath:       ds.Path,
		}
		if dsType == remotestorage.TypePBS {
			req.Server = ds.PBSServer
			req.Datastore = ds.PBSDatastore
			req.Namespace = ds.PBSNamespace
			req.AuthID = ds.PBSAuthID
			req.Fingerprint = ds.PBSFingerprint
			req.MountPath = ""
			req.Secret = pbsSecrets[ds.ID]
		}
		_, _, _ = mgr.UpsertFromExternal(ctx, req, true)
	}
}

func (s *Server) reconcileRemoteStorageWithCMVault(ctx context.Context, mgr *remotestorage.Manager) {
	if s.runtime == nil || s.runtime.IsLocked() || mgr == nil {
		return
	}
	rawCM, err := s.runtime.ReadVaultFile("cm-storages.json")
	if err != nil || len(rawCM) == 0 {
		return
	}
	var entries []struct {
		ID             string   `json:"id"`
		Name           string   `json:"name"`
		Type           string   `json:"type"`
		Enabled        bool     `json:"enabled"`
		ContentTypes   []string `json:"content_types"`
		Path           string   `json:"path"`
		NFSServer      string   `json:"nfs_server"`
		NFSExport      string   `json:"nfs_export"`
		NFSVersion     string   `json:"nfs_version"`
		PBSServer      string   `json:"pbs_server"`
		PBSDatastore   string   `json:"pbs_datastore"`
		PBSNamespace   string   `json:"pbs_namespace"`
		PBSAuthID      string   `json:"pbs_auth_id"`
		PBSFingerprint string   `json:"pbs_fingerprint"`
	}
	if err := json.Unmarshal(rawCM, &entries); err != nil {
		return
	}
	pbsSecrets := make(map[string]string)
	if rawSec, serr := s.runtime.ReadVaultFile("cm-secrets.json"); serr == nil && len(rawSec) > 0 {
		var secDoc struct {
			PBSSecrets map[string]string `json:"pbs_secrets"`
		}
		if json.Unmarshal(rawSec, &secDoc) == nil && secDoc.PBSSecrets != nil {
			pbsSecrets = secDoc.PBSSecrets
		}
	}

	for _, ds := range entries {
		if ds.ID == "" {
			continue
		}
		dsType := remotestorage.Type(strings.ToLower(strings.TrimSpace(ds.Type)))
		if dsType != remotestorage.TypeNFS && dsType != remotestorage.TypePBS {
			continue
		}
		if _, exists := mgr.Get(ds.ID); exists {
			continue
		}
		enabled := ds.Enabled
		req := remotestorage.AddRequest{
			ID:             ds.ID,
			Name:           ds.Name,
			Type:           dsType,
			Enabled:        &enabled,
			Scopes:         []string{remotestorage.ScopeContainers},
			CMContentTypes: ds.ContentTypes,
			Server:         ds.NFSServer,
			Export:         ds.NFSExport,
			NFSVersion:     ds.NFSVersion,
			MountPath:      ds.Path,
		}
		if dsType == remotestorage.TypePBS {
			req.Server = ds.PBSServer
			req.Datastore = ds.PBSDatastore
			req.Namespace = ds.PBSNamespace
			req.AuthID = ds.PBSAuthID
			req.Fingerprint = ds.PBSFingerprint
			req.MountPath = ""
			req.Secret = pbsSecrets[ds.ID]
		}
		_, _, _ = mgr.UpsertFromExternal(ctx, req, true)
	}
}

func (s *Server) syncRemoteStorageToVMM(ctx context.Context, cfg remotestorage.Config, secret string) error {
	if s.vmHTTP == nil || (cfg.Type != remotestorage.TypeNFS && cfg.Type != remotestorage.TypePBS) {
		return nil
	}
	payload := map[string]any{
		"id":            cfg.ID,
		"name":          cfg.Name,
		"type":          string(cfg.Type),
		"enabled":       cfg.Enabled,
		"content_types": cfg.VMMContentTypes,
		"path":          cfg.MountPath,
		"nfs_server":    cfg.Server,
		"nfs_export":    cfg.Export,
		"nfs_version":   cfg.NFSVersion,
	}
	if cfg.Type == remotestorage.TypePBS {
		payload["path"] = ""
		payload["pbs_server"] = cfg.Server
		payload["pbs_datastore"] = cfg.Datastore
		payload["pbs_namespace"] = cfg.Namespace
		payload["pbs_auth_id"] = cfg.AuthID
		payload["pbs_fingerprint"] = cfg.Fingerprint
		if secret != "" {
			payload["pbs_secret"] = secret
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/vms/datastores/sync", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.vmHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("sync with Virtual Machine Manager failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		var errDoc struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errDoc) == nil && errDoc.Error != "" {
			return errors.New(errDoc.Error)
		}
		return fmt.Errorf("VMM sync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (s *Server) unsyncRemoteStorageFromVMM(ctx context.Context, id string, keepMounted bool) error {
	if s.vmHTTP == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	u := "http://unix/internal/v1/vms/datastores/sync/" + id
	if keepMounted {
		u += "?keep_mounted=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	res, err := s.vmHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("unsync from Virtual Machine Manager failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		var errDoc struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errDoc) == nil && errDoc.Error != "" {
			return errors.New(errDoc.Error)
		}
		return fmt.Errorf("VMM unsync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (s *Server) syncRemoteStorageToCM(ctx context.Context, cfg remotestorage.Config, secret string) error {
	if s.appsHTTP == nil || (cfg.Type != remotestorage.TypeNFS && cfg.Type != remotestorage.TypePBS) {
		return nil
	}
	payload := map[string]any{
		"id":            cfg.ID,
		"name":          cfg.Name,
		"type":          string(cfg.Type),
		"enabled":       cfg.Enabled,
		"content_types": cfg.CMContentTypes,
		"path":          cfg.MountPath,
		"nfs_server":    cfg.Server,
		"nfs_export":    cfg.Export,
		"nfs_version":   cfg.NFSVersion,
	}
	if cfg.Type == remotestorage.TypePBS {
		payload["path"] = ""
		payload["pbs_server"] = cfg.Server
		payload["pbs_datastore"] = cfg.Datastore
		payload["pbs_namespace"] = cfg.Namespace
		payload["pbs_auth_id"] = cfg.AuthID
		payload["pbs_fingerprint"] = cfg.Fingerprint
		if secret != "" {
			payload["pbs_secret"] = secret
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/internal/v1/docker/storages/sync", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.appsHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("sync with Container Manager failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		var errDoc struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errDoc) == nil && errDoc.Error != "" {
			return errors.New(errDoc.Error)
		}
		return fmt.Errorf("CM sync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (s *Server) unsyncRemoteStorageFromCM(ctx context.Context, id string, keepMounted bool) error {
	if s.appsHTTP == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	u := "http://unix/internal/v1/docker/storages/sync/" + id
	if keepMounted {
		u += "?keep_mounted=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	res, err := s.appsHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("unsync from Container Manager failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		var errDoc struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errDoc) == nil && errDoc.Error != "" {
			return errors.New(errDoc.Error)
		}
		return fmt.Errorf("CM unsync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (s *Server) handleRemoteStorageList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	s.reconcileRemoteStorageWithVMMVault(r.Context(), mgr)
	s.reconcileRemoteStorageWithCMVault(r.Context(), mgr)
	mgr.RefreshMissing(r.Context(), 3*time.Second)
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": mgr.List()})
}

func (s *Server) handleRemoteStorageAdd(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	var req remotestorage.AddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid JSON payload")
		return
	}
	runAdd := func(ctx context.Context) (remotestorage.Status, string, error) {
		if req.Type == remotestorage.TypePBS && pbsclient.FindInstalledBinary("") == "" {
			if _, ok := ctx.Deadline(); !ok {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
				defer cancel()
			}
		}
		st, err := mgr.Add(ctx, req)
		if err != nil {
			return st, "REMOTE_STORAGE_ADD_FAILED", err
		}
		if slices.Contains(st.Scopes, remotestorage.ScopeVMM) {
			if serr := s.syncRemoteStorageToVMM(ctx, st.Config, mgr.Secret(st.ID)); serr != nil {
				_ = mgr.Delete(ctx, st.ID)
				return st, "REMOTE_STORAGE_VMM_SYNC_FAILED", serr
			}
		}
		if slices.Contains(st.Scopes, remotestorage.ScopeContainers) {
			if serr := s.syncRemoteStorageToCM(ctx, st.Config, mgr.Secret(st.ID)); serr != nil {
				if slices.Contains(st.Scopes, remotestorage.ScopeVMM) {
					_ = s.unsyncRemoteStorageFromVMM(ctx, st.ID, false)
				}
				_ = mgr.Delete(ctx, st.ID)
				return st, "REMOTE_STORAGE_CM_SYNC_FAILED", serr
			}
		}
		s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_added"})
		s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_added"})
		return st, "", nil
	}
	if isAsyncStorageReq(r) {
		jobID := fmt.Sprintf("remote-storage-add-%d", time.Now().UTC().UnixNano())
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Add Remote Storage (%s)", req.Name),
			Phase: "Mounting & syncing remote storage...", Type: "remote_storage_add", Service: "storage", Target: req.Name,
			Status: jobs.StatusRunning, Progress: 20,
		})
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, _, err := runAdd(ctx); err != nil {
				jobs.MirrorJob(jobs.Job{
					ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Add Remote Storage (%s)", req.Name),
					Phase: "Failed", Type: "remote_storage_add", Service: "storage", Target: req.Name,
					Status: jobs.StatusFailed, Error: err.Error(),
				})
				return
			}
			jobs.MirrorJob(jobs.Job{
				ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Add Remote Storage (%s)", req.Name),
				Phase: "Completed", Type: "remote_storage_add", Service: "storage", Target: req.Name,
				Status: jobs.StatusCompleted, Progress: 100,
			})
		}()
		httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	st, code, err := runAdd(r.Context())
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, code, err.Error())
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, st)
}

func (s *Server) handleRemoteStorageUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	prev, exists := mgr.Get(id)
	if !exists {
		httpapi.WriteError(w, r, http.StatusNotFound, "REMOTE_STORAGE_NOT_FOUND", "remote storage not found")
		return
	}
	var req remotestorage.AddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid JSON payload")
		return
	}
	hadVMM := slices.Contains(prev.Scopes, remotestorage.ScopeVMM)
	hadCM := slices.Contains(prev.Scopes, remotestorage.ScopeContainers)
	wantScopes := remotestorage.NormalizeScopes(prev.Type, req.Scopes)
	wantVMM := slices.Contains(wantScopes, remotestorage.ScopeVMM)
	wantCM := slices.Contains(wantScopes, remotestorage.ScopeContainers)
	if hadVMM && !wantVMM {
		if uerr := s.unsyncRemoteStorageFromVMM(r.Context(), id, prev.Type == remotestorage.TypeNFS); uerr != nil {
			httpapi.WriteError(w, r, http.StatusConflict, "REMOTE_STORAGE_VMM_DETACH_FAILED", uerr.Error())
			return
		}
	}
	if hadCM && !wantCM {
		if uerr := s.unsyncRemoteStorageFromCM(r.Context(), id, prev.Type == remotestorage.TypeNFS); uerr != nil {
			httpapi.WriteError(w, r, http.StatusConflict, "REMOTE_STORAGE_CM_DETACH_FAILED", uerr.Error())
			return
		}
	}
	updateCtx := r.Context()
	if prev.Type == remotestorage.TypePBS && pbsclient.FindInstalledBinary("") == "" {
		var cancel context.CancelFunc
		updateCtx, cancel = context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
	}
	st, err := mgr.Update(updateCtx, id, req)
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "REMOTE_STORAGE_UPDATE_FAILED", err.Error())
		return
	}
	if wantVMM {
		if serr := s.syncRemoteStorageToVMM(r.Context(), st.Config, mgr.Secret(st.ID)); serr != nil {
			httpapi.WriteError(w, r, http.StatusBadRequest, "REMOTE_STORAGE_VMM_SYNC_FAILED", serr.Error())
			return
		}
	}
	if wantCM {
		if serr := s.syncRemoteStorageToCM(r.Context(), st.Config, mgr.Secret(st.ID)); serr != nil {
			httpapi.WriteError(w, r, http.StatusBadRequest, "REMOTE_STORAGE_CM_SYNC_FAILED", serr.Error())
			return
		}
	}
	s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_updated"})
	s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_updated"})
	httpapi.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleRemoteStorageDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if prev, ok := mgr.Get(id); ok {
		if slices.Contains(prev.Scopes, remotestorage.ScopeVMM) {
			if uerr := s.unsyncRemoteStorageFromVMM(r.Context(), id, false); uerr != nil {
				httpapi.WriteError(w, r, http.StatusConflict, "REMOTE_STORAGE_IN_USE", uerr.Error())
				return
			}
		}
		if slices.Contains(prev.Scopes, remotestorage.ScopeContainers) {
			if uerr := s.unsyncRemoteStorageFromCM(r.Context(), id, false); uerr != nil {
				httpapi.WriteError(w, r, http.StatusConflict, "REMOTE_STORAGE_IN_USE", uerr.Error())
				return
			}
		}
	}
	if err := mgr.Delete(r.Context(), id); err != nil {
		status := http.StatusBadRequest
		if os.IsNotExist(err) {
			status = http.StatusNotFound
		}
		httpapi.WriteError(w, r, status, "REMOTE_STORAGE_DELETE_FAILED", err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_deleted"})
	s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_deleted"})
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleRemoteStorageTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	var req remotestorage.AddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid JSON payload")
		return
	}
	testCtx := r.Context()
	if req.Type == remotestorage.TypePBS && pbsclient.FindInstalledBinary("") == "" {
		var cancel context.CancelFunc
		testCtx, cancel = context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
	}
	u, err := mgr.TestConnection(testCtx, req)
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadGateway, "REMOTE_STORAGE_TEST_FAILED", err.Error())
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, u)
}

func (s *Server) handleRemoteStorageNFSScan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Server string `json:"server"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "invalid JSON payload")
		return
	}
	exports, err := providers.ScanNFSExports(r.Context(), req.Server)
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "NFS_SCAN_FAILED", err.Error())
		return
	}
	if exports == nil {
		exports = []string{}
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"exports": exports})
}

func (s *Server) handleRemoteStorageMount(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if isAsyncStorageReq(r) {
		jobID := fmt.Sprintf("remote-storage-mount-%s-%d", id, time.Now().UTC().UnixNano())
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Mount Remote Storage (%s)", id),
			Phase: "Connecting & mounting...", Type: "remote_storage_mount", Service: "storage", Target: id,
			Status: jobs.StatusRunning, Progress: 20,
		})
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, err := mgr.Mount(ctx, id); err != nil {
				jobs.MirrorJob(jobs.Job{
					ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Mount Remote Storage (%s)", id),
					Phase: "Failed", Type: "remote_storage_mount", Service: "storage", Target: id,
					Status: jobs.StatusFailed, Error: err.Error(),
				})
				return
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_mounted"})
			jobs.MirrorJob(jobs.Job{
				ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Mount Remote Storage (%s)", id),
				Phase: "Mounted", Type: "remote_storage_mount", Service: "storage", Target: id,
				Status: jobs.StatusCompleted, Progress: 100,
			})
		}()
		httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	st, err := mgr.Mount(r.Context(), id)
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "REMOTE_STORAGE_MOUNT_FAILED", err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_mounted"})
	httpapi.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleRemoteStorageUnmount(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		httpapi.WriteError(w, r, http.StatusInternalServerError, "REMOTE_STORAGE_UNAVAILABLE", "remote storage manager unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if isAsyncStorageReq(r) {
		jobID := fmt.Sprintf("remote-storage-unmount-%s-%d", id, time.Now().UTC().UnixNano())
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Unmount Remote Storage (%s)", id),
			Phase: "Unmounting...", Type: "remote_storage_unmount", Service: "storage", Target: id,
			Status: jobs.StatusRunning, Progress: 20,
		})
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, err := mgr.Unmount(ctx, id); err != nil {
				jobs.MirrorJob(jobs.Job{
					ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Unmount Remote Storage (%s)", id),
					Phase: "Failed", Type: "remote_storage_unmount", Service: "storage", Target: id,
					Status: jobs.StatusFailed, Error: err.Error(),
				})
				return
			}
			s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_unmounted"})
			jobs.MirrorJob(jobs.Job{
				ID: jobID, Zone: jobs.ZoneStorage, Title: fmt.Sprintf("Unmount Remote Storage (%s)", id),
				Phase: "Unmounted", Type: "remote_storage_unmount", Service: "storage", Target: id,
				Status: jobs.StatusCompleted, Progress: 100,
			})
		}()
		httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	st, err := mgr.Unmount(r.Context(), id)
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "REMOTE_STORAGE_UNMOUNT_FAILED", err.Error())
		return
	}
	s.events.Publish("storage.changed", map[string]string{"reason": "remote_storage_unmounted"})
	httpapi.WriteJSON(w, http.StatusOK, st)
}

func (s *Server) handleInternalRemoteStorageFromVMM(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		writeError(w, http.StatusInternalServerError, "remote storage unavailable")
		return
	}
	var req remotestorage.AddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	st, _, err := mgr.UpsertFromExternal(r.Context(), req, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_synced"})
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleInternalRemoteStorageDeleteFromVMM(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		writeError(w, http.StatusInternalServerError, "remote storage unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	deleted, st, err := mgr.DetachScope(r.Context(), id, remotestorage.ScopeVMM)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_detached"})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "item": st})
}

func (s *Server) handleInternalRemoteStorageFromCM(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		writeError(w, http.StatusInternalServerError, "remote storage unavailable")
		return
	}
	var req remotestorage.AddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	st, _, err := mgr.UpsertFromExternal(r.Context(), req, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_synced"})
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleInternalRemoteStorageDeleteFromCM(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureRemoteStorageManager()
	if mgr == nil {
		writeError(w, http.StatusInternalServerError, "remote storage unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	deleted, st, err := mgr.DetachScope(r.Context(), id, remotestorage.ScopeContainers)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.changed", map[string]string{"reason": "remote_storage_detached"})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "item": st})
}

func (s *Server) resolvePBSInstallDir() (string, error) {
	if s.storage != nil {
		if dir, err := s.storage.ResolveConfiguredRoleDir(storage.RoleSystemApps); err == nil && strings.TrimSpace(dir) != "" {
			return filepath.Join(dir, "packages", "pbs-client"), nil
		}
	}
	return pbsclient.ResolveFallbackInstallDir()
}

func (s *Server) ensurePBSClientBackground() (<-chan struct{}, string) {
	dir, dirErr := s.resolvePBSInstallDir()
	if bin := pbsclient.FindInstalledBinary(dir); bin != "" {
		ch := make(chan struct{})
		close(ch)
		return ch, bin
	}
	if dirErr != nil || s.runtime == nil || s.runtime.IsLocked() {
		ch := make(chan struct{})
		close(ch)
		return ch, ""
	}
	s.pbsInstallMu.Lock()
	if s.pbsInstallRunning && s.pbsInstallDone != nil {
		ch := s.pbsInstallDone
		s.pbsInstallMu.Unlock()
		return ch, ""
	}
	ch := make(chan struct{})
	s.pbsInstallRunning = true
	s.pbsInstallDone = ch
	s.pbsInstallErr = nil
	s.pbsInstallMu.Unlock()

	go func() {
		jobID := fmt.Sprintf("pbs-client-install-%d", time.Now().UTC().UnixNano())
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneStorage, Title: "Install Proxmox Backup Server client",
			Phase: "Downloading proxmox-backup-client...", Type: "pbs_client_install", Service: "storage", Target: "proxmox-backup-client",
			Status: jobs.StatusRunning, Progress: 20,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		st, err := pbsclient.Install(ctx, dir)

		s.pbsInstallMu.Lock()
		s.pbsInstallRunning = false
		s.pbsInstallErr = err
		close(ch)
		s.pbsInstallMu.Unlock()

		if err != nil {
			jobs.MirrorJob(jobs.Job{
				ID: jobID, Zone: jobs.ZoneStorage, Title: "Install Proxmox Backup Server client",
				Phase: "Failed", Type: "pbs_client_install", Service: "storage", Target: "proxmox-backup-client",
				Status: jobs.StatusFailed, Error: err.Error(),
			})
			return
		}
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneStorage, Title: "Install Proxmox Backup Server client",
			Phase: "Installed " + st.Version, Type: "pbs_client_install", Service: "storage", Target: "proxmox-backup-client",
			Status: jobs.StatusCompleted, Progress: 100,
		})
		if mgr := s.remoteStorage; mgr != nil {
			for _, item := range mgr.List() {
				if item.Type == remotestorage.TypePBS && item.Enabled {
					id := item.ID
					go func() {
						rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer rcancel()
						mgr.RefreshOne(rctx, id)
					}()
				}
			}
		}
		s.events.Publish("system.changed", map[string]string{"reason": "pbs_client_installed"})
		s.events.Publish("storage.changed", map[string]string{"reason": "pbs_client_installed"})
	}()
	return ch, ""
}

func (s *Server) resolveOrInstallPBSClient(ctx context.Context) string {
	dir, _ := s.resolvePBSInstallDir()
	if bin := pbsclient.FindInstalledBinary(dir); bin != "" {
		return bin
	}
	if s.runtime == nil || s.runtime.IsLocked() {
		return ""
	}
	done, bin := s.ensurePBSClientBackground()
	if bin != "" {
		return bin
	}
	select {
	case <-done:
		return pbsclient.FindInstalledBinary(dir)
	case <-ctx.Done():
		return ""
	}
}

func (s *Server) handleRemoteStoragePBSClientStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	dir, _ := s.resolvePBSInstallDir()
	if bin := pbsclient.FindInstalledBinary(dir); bin != "" {
		httpapi.WriteJSON(w, http.StatusOK, pbsclient.CheckStatus(r.Context(), filepath.Dir(bin)))
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, pbsclient.Status{})
}

func (s *Server) handleRemoteStoragePBSClientInstall(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	dir, err := s.resolvePBSInstallDir()
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadRequest, "PBS_INSTALL_DIR_UNAVAILABLE", err.Error())
		return
	}
	if bin := pbsclient.FindInstalledBinary(dir); bin != "" {
		st := pbsclient.CheckStatus(r.Context(), filepath.Dir(bin))
		if st.Installed {
			httpapi.WriteJSON(w, http.StatusOK, st)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	st, err := pbsclient.Install(ctx, dir)
	if err != nil {
		httpapi.WriteError(w, r, http.StatusBadGateway, "PBS_CLIENT_INSTALL_FAILED", err.Error())
		return
	}
	if mgr := s.ensureRemoteStorageManager(); mgr != nil {
		for _, item := range mgr.List() {
			if item.Type == remotestorage.TypePBS && item.Enabled {
				rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
				mgr.RefreshOne(rctx, item.ID)
				rcancel()
			}
		}
	}
	s.events.Publish("system.changed", map[string]string{"reason": "pbs_client_installed"})
	s.events.Publish("storage.changed", map[string]string{"reason": "pbs_client_installed"})
	httpapi.WriteJSON(w, http.StatusOK, st)
}
