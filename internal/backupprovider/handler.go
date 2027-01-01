// SPDX-License-Identifier: GPL-3.0-or-later

package backupprovider

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// TransportMode selects local host.sock vs remote HTTPS authentication.
type TransportMode int

const (
	ModeHostSock TransportMode = iota
	ModeRemoteHTTPS
)

// NewHandler returns an http.Handler serving Universal Backup Provider API v1.
func NewHandler(svc *Service, mode TransportMode) http.Handler {
	mux := http.NewServeMux()
	prefix := "/api/v1/backup-provider"
	if mode == ModeHostSock {
		prefix = "/internal/app-api/v1/backup-provider"
	}

	authWrap := func(next http.HandlerFunc) http.HandlerFunc {
		if mode == ModeHostSock {
			return next
		}
		return func(w http.ResponseWriter, r *http.Request) {
			if svc == nil || svc.cfg.Tokens == nil {
				writeAPIError(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "token store unavailable")
				return
			}
			auth := strings.TrimSpace(r.Header.Get("Authorization"))
			const bearer = "Bearer "
			if !strings.HasPrefix(auth, bearer) {
				writeAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing bearer token")
				return
			}
			if _, ok := svc.cfg.Tokens.ValidateBearer(strings.TrimPrefix(auth, bearer)); !ok {
				writeAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid backup provider token")
				return
			}
			next(w, r)
		}
	}

	if mode == ModeRemoteHTTPS {
		mux.HandleFunc("POST "+prefix+"/pair", func(w http.ResponseWriter, r *http.Request) {
			var req PairRequest
			if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
				writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", "invalid pairing request")
				return
			}
			res, status, err := svc.PairWithCredentials(r.Context(), req)
			if err != nil {
				writeAPIError(w, status, ErrCodePairingAuthFailed, err.Error())
				return
			}
			writeJSON(w, status, res)
		})
	}

	mux.HandleFunc("GET "+prefix+"/capabilities", authWrap(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, svc.Capabilities())
	}))

	mux.HandleFunc("GET "+prefix+"/targets", authWrap(func(w http.ResponseWriter, r *http.Request) {
		prov := ProviderType(strings.TrimSpace(r.URL.Query().Get("provider")))
		includeBackups := r.URL.Query().Get("include_backups") != "0"
		var ownerUID uint32
		if raw := strings.TrimSpace(r.URL.Query().Get("owner_uid")); raw != "" {
			v, err := strconv.ParseUint(raw, 10, 32)
			if err != nil {
				writeAPIError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid owner_uid")
				return
			}
			ownerUID = uint32(v)
		}
		targets, status, err := svc.ListTargets(r.Context(), prov, ownerUID, includeBackups)
		if err != nil {
			writeAPIError(w, status, ErrCodeRBACDenied, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, targets)
	}))

	mux.HandleFunc("GET "+prefix+"/targets/{target_id}/tree", authWrap(func(w http.ResponseWriter, r *http.Request) {
		prov := ProviderType(strings.TrimSpace(r.URL.Query().Get("provider")))
		subpath := strings.TrimSpace(r.URL.Query().Get("subpath"))
		var ownerUID uint32
		if raw := strings.TrimSpace(r.URL.Query().Get("owner_uid")); raw != "" {
			if v, err := strconv.ParseUint(raw, 10, 32); err == nil {
				ownerUID = uint32(v)
			}
		}
		entries, status, err := svc.BrowseTargetTree(r.Context(), prov, r.PathValue("target_id"), subpath, ownerUID)
		if err != nil {
			writeAPIError(w, status, ErrCodeNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}))

	mux.HandleFunc("GET "+prefix+"/users", authWrap(func(w http.ResponseWriter, r *http.Request) {
		users, err := svc.ListNASUsers(r.Context())
		if err != nil {
			writeAPIError(w, http.StatusBadGateway, "USERS_UNAVAILABLE", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": users})
	}))

	mux.HandleFunc("GET "+prefix+"/storages", authWrap(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, svc.ListStorages(r.Context()))
	}))

	mux.HandleFunc("GET "+prefix+"/remote-backups", authWrap(func(w http.ResponseWriter, r *http.Request) {
		prov := ProviderType(strings.TrimSpace(r.URL.Query().Get("provider")))
		targets, status, err := svc.ListTargets(r.Context(), prov, 0, true)
		if err != nil {
			writeAPIError(w, status, ErrCodeRBACDenied, err.Error())
			return
		}
		var out []Target
		for _, t := range targets {
			if t.Kind == "cm_backup" || t.Kind == "vm_backup" {
				out = append(out, t)
			}
		}
		if out == nil {
			out = []Target{}
		}
		writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST "+prefix+"/snapshots/prepare", authWrap(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		var req PrepareRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", "invalid prepare payload")
			return
		}
		var ownerUID uint32
		if raw := strings.TrimSpace(r.URL.Query().Get("owner_uid")); raw != "" {
			if v, err := strconv.ParseUint(raw, 10, 32); err == nil {
				ownerUID = uint32(v)
			}
		}
		res, status, code, err := svc.PrepareSnapshot(r.Context(), req, ownerUID)
		if err != nil {
			writeAPIError(w, status, code, err.Error())
			return
		}
		writeJSON(w, status, res)
	}))

	mux.HandleFunc("POST "+prefix+"/snapshots/{ref}/commit-or-release", authWrap(func(w http.ResponseWriter, r *http.Request) {
		var req CommitReleaseRequest
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)
		if err := svc.CommitOrReleaseSnapshot(r.Context(), r.PathValue("ref"), req); err != nil {
			writeAPIError(w, http.StatusInternalServerError, "COMMIT_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("DELETE "+prefix+"/snapshots/{ref}/abort", authWrap(func(w http.ResponseWriter, r *http.Request) {
		_ = svc.AbortSnapshot(r.Context(), r.PathValue("ref"))
		w.WriteHeader(http.StatusNoContent)
	}))

	mux.HandleFunc("GET "+prefix+"/snapshots/{ref}/index", authWrap(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		entries, err := svc.IndexSnapshot(r.Context(), r.PathValue("ref"))
		if err != nil {
			writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}))

	mux.HandleFunc("POST "+prefix+"/snapshots/{ref}/export-delta", authWrap(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		var req ExportDeltaRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 128<<20)).Decode(&req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		ref := r.PathValue("ref")
		if err := svc.ExportDeltaStream(r.Context(), ref, req, w); err != nil {
			log.Printf("backup-provider export-delta ref=%s error: %v", ref, err)
		}
	}))

	mux.HandleFunc("GET "+prefix+"/snapshots/{ref}/export-stream", authWrap(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		ref := r.PathValue("ref")
		if err := svc.ExportStream(r.Context(), ref, r.URL.Query().Get("format"), w); err != nil {
			log.Printf("backup-provider export-stream ref=%s error: %v", ref, err)
		}
	}))

	mux.HandleFunc("POST "+prefix+"/restore", authWrap(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		metaRaw := strings.TrimSpace(r.Header.Get("X-Backup-Restore-Meta"))
		if metaRaw == "" {
			metaRaw = strings.TrimSpace(r.Header.Get("X-PUQ-Restore-Meta"))
		}
		if metaRaw == "" {
			metaRaw = strings.TrimSpace(r.URL.Query().Get("meta"))
		}
		if metaRaw == "" {
			writeAPIError(w, http.StatusBadRequest, "MISSING_HEADER", "X-Backup-Restore-Meta header is required")
			return
		}
		var hdr RestoreRequestHeader
		if err := json.Unmarshal([]byte(metaRaw), &hdr); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_HEADER", "invalid X-PUQ-Restore-Meta JSON")
			return
		}
		var ownerUID uint32
		if raw := strings.TrimSpace(r.URL.Query().Get("owner_uid")); raw != "" {
			if v, err := strconv.ParseUint(raw, 10, 32); err == nil {
				ownerUID = uint32(v)
			}
		}
		res, status, err := svc.RestoreTarget(r.Context(), hdr, r.Body, ownerUID)
		if err != nil {
			writeAPIError(w, status, "RESTORE_FAILED", err.Error())
			return
		}
		writeJSON(w, status, res)
	}))

	if mode == ModeHostSock {
		registerBtrfsDestinationRoutes(mux, prefix)
	}
	return mux
}

func registerBtrfsDestinationRoutes(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/btrfs/volumes", func(w http.ResponseWriter, _ *http.Request) {
		vols := ListMountedBtrfsVolumes()
		if vols == nil {
			vols = []BtrfsVolumeInfo{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"volumes": vols})
	})

	mux.HandleFunc("GET "+prefix+"/btrfs/stats", func(w http.ResponseWriter, r *http.Request) {
		stats, err := InspectBtrfsDestinationStats(r.URL.Query().Get("dest_root"))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_STATS_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, stats)
	})

	mux.HandleFunc("GET "+prefix+"/btrfs/inventory", func(w http.ResponseWriter, r *http.Request) {
		inv, err := InspectBtrfsInventory(r.URL.Query().Get("dest_root"))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_INVENTORY_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, inv)
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/begin", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DestRoot      string `json:"dest_root"`
			JobID         string `json:"job_id"`
			RunID         string `json:"run_id"`
			ParentVersion string `json:"parent_version"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		runPath, err := BeginBtrfsRun(r.Context(), body.DestRoot, body.JobID, body.RunID, body.ParentVersion)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_BEGIN_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"run_path": runPath})
	})

	mux.HandleFunc("GET "+prefix+"/btrfs/run/baseline", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		entries, totalBytes, err := BaselineBtrfsRun(q.Get("dest_root"), q.Get("job_id"), q.Get("run_id"), q.Get("subprefix"))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_BASELINE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "total_bytes": totalBytes})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/plan-delta", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		var req BtrfsDeltaPlanRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 128<<20)).Decode(&req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		resp, err := PlanBtrfsDelta(r.Context(), req)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_PLAN_DELTA_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/apply-delta", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		q := r.URL.Query()
		n, err := ApplyDeltaToRun(q.Get("dest_root"), q.Get("job_id"), q.Get("run_id"), q.Get("subprefix"), r.Body)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_APPLY_DELTA_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"written_bytes": n})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/prune", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DestRoot  string   `json:"dest_root"`
			JobID     string   `json:"job_id"`
			RunID     string   `json:"run_id"`
			Subprefix string   `json:"subprefix"`
			KeepPaths []string `json:"keep_paths"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&body); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		removed, err := PruneMissingInRun(body.DestRoot, body.JobID, body.RunID, body.Subprefix, body.KeepPaths)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_PRUNE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/write-tar", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		n, err := WriteTarToRun(q.Get("dest_root"), q.Get("job_id"), q.Get("run_id"), r.Body)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_WRITE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"written_bytes": n})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/finalize", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DestRoot   string `json:"dest_root"`
			JobID      string `json:"job_id"`
			RunID      string `json:"run_id"`
			VersionTag string `json:"version_tag"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		finalPath, err := FinalizeBtrfsRun(r.Context(), body.DestRoot, body.JobID, body.RunID, body.VersionTag)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_FINALIZE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"snapshot_path": finalPath})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/run/abort", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DestRoot string `json:"dest_root"`
			JobID    string `json:"job_id"`
			RunID    string `json:"run_id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		_ = AbortBtrfsRun(r.Context(), body.DestRoot, body.JobID, body.RunID)
		writeJSON(w, http.StatusOK, map[string]any{"aborted": true})
	})

	mux.HandleFunc("GET "+prefix+"/btrfs/snapshot/tree", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		entries, err := BrowseSnapshotTree(q.Get("dest_root"), q.Get("job_id"), q.Get("version_tag"), q.Get("path"))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_BROWSE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	})

	mux.HandleFunc("GET "+prefix+"/btrfs/snapshot/read-tar", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		paths := q["path"]
		w.Header().Set("Content-Type", "application/x-tar")
		w.WriteHeader(http.StatusOK)
		if len(paths) > 1 || q.Get("preserve_relative") == "1" || q.Get("base_prefix") != "" {
			_ = StreamSnapshotSelection(q.Get("dest_root"), q.Get("job_id"), q.Get("version_tag"), q.Get("base_prefix"), paths, q.Get("preserve_relative") == "1", w)
			return
		}
		_ = StreamSnapshotSubpath(q.Get("dest_root"), q.Get("job_id"), q.Get("version_tag"), q.Get("path"), w)
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/snapshot/read-tar", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			DestRoot         string   `json:"dest_root"`
			JobID            string   `json:"job_id"`
			VersionTag       string   `json:"version_tag"`
			BasePrefix       string   `json:"base_prefix"`
			Paths            []string `json:"paths"`
			PreserveRelative bool     `json:"preserve_relative"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/x-tar")
		w.WriteHeader(http.StatusOK)
		_ = StreamSnapshotSelection(req.DestRoot, req.JobID, req.VersionTag, req.BasePrefix, req.Paths, req.PreserveRelative, w)
	})

	mux.HandleFunc("DELETE "+prefix+"/btrfs/snapshot", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		q := r.URL.Query()
		if err := DeleteBtrfsSnapshot(r.Context(), q.Get("dest_root"), q.Get("job_id"), q.Get("version_tag")); err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_DELETE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	})

	mux.HandleFunc("DELETE "+prefix+"/btrfs/job", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		q := r.URL.Query()
		deleted, err := PurgeBtrfsJob(r.Context(), q.Get("dest_root"), q.Get("job_id"))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_JOB_PURGE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted_snapshots": deleted})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/gc", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		var body struct {
			DestRoot      string `json:"dest_root"`
			MinAgeMinutes int    `json:"min_age_minutes"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
		removed, err := GCBtrfsInProgress(r.Context(), body.DestRoot, time.Duration(body.MinAgeMinutes)*time.Minute)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_GC_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/dedup", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		var body struct {
			DestRoot string `json:"dest_root"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
		saved, err := DedupBtrfsDestination(r.Context(), body.DestRoot)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_DEDUP_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved_bytes": saved})
	})

	mux.HandleFunc("POST "+prefix+"/btrfs/verify", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		var body struct {
			DestRoot string `json:"dest_root"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
		report, err := VerifyBtrfsDestination(r.Context(), body.DestRoot)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "BTRFS_VERIFY_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"report": report})
	})
}
