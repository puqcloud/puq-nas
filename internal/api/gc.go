// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/storage"
)

func (s *Server) handleStorageGCGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	policy := s.storage.GetSystemGCPolicy()
	minAge := policy.MinAgeMinutes
	if raw := r.URL.Query().Get("min_age_minutes"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			minAge = v
		}
	}
	report := s.storage.ScanSystemGC(r.Context(), minAge)
	writeJSON(w, http.StatusOK, map[string]any{
		"policy": policy,
		"report": report,
	})
}

func (s *Server) handleStorageGCPolicyPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req storage.SystemGCPolicy
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	cur := s.storage.GetSystemGCPolicy()
	req.LastRunAt = cur.LastRunAt
	req.LastFreedBytes = cur.LastFreedBytes
	req.LastRemovedCount = cur.LastRemovedCount
	saved, err := s.storage.SaveSystemGCPolicy(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleStorageGCClean(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var req storage.SystemGCCleanRequest
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req)
	}
	if isAsyncStorageReq(r) {
		jobID := fmt.Sprintf("system-gc-%d", time.Now().UTC().UnixNano())
		jobs.MirrorJob(jobs.Job{
			ID: jobID, Zone: jobs.ZoneSystem, Title: "System Garbage Collector",
			Phase: "Scanning & cleaning temporary artifacts...", Owner: actor,
			Type: "system_gc", Service: "storage", Target: "system",
			Status: jobs.StatusRunning, Progress: 15,
		})
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			rep, err := s.storage.RunSystemGCClean(ctx, req, actor)
			if err != nil {
				jobs.MirrorJob(jobs.Job{
					ID: jobID, Zone: jobs.ZoneSystem, Title: "System Garbage Collector",
					Phase: "Failed", Owner: actor, Type: "system_gc", Service: "storage", Target: "system",
					Status: jobs.StatusFailed, Error: err.Error(),
				})
				return
			}
			jobs.MirrorJob(jobs.Job{
				ID: jobID, Zone: jobs.ZoneSystem, Title: "System Garbage Collector",
				Phase: fmt.Sprintf("Removed %d item(s)", rep.RemovedCount), Owner: actor,
				Type: "system_gc", Service: "storage", Target: "system",
				Status: jobs.StatusCompleted, Progress: 100,
			})
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
		return
	}
	rep, err := s.storage.RunSystemGCClean(r.Context(), req, actor)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
