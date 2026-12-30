// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

func (s *Server) registerKernelTuningRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/system/kernel-tuning", s.handleSystemKernelTuningGet)
	mux.HandleFunc("PUT /api/v1/system/kernel-tuning", s.handleSystemKernelTuningPut)
	mux.HandleFunc("POST /api/v1/system/kernel-tuning/apply", s.handleSystemKernelTuningApply)
}

func (s *Server) handleSystemKernelTuningGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppControlPanel, false); !ok {
		return
	}
	cfg := s.runtime.GetKernelTuningConfig()
	opts := s.runtime.TuningOptionsFromConfig(cfg)
	if prof := r.URL.Query().Get("profile"); prof != "" {
		opts.ProfileOverride = prof
	}
	rep := system.InspectKernelTuning(opts)
	writeJSON(w, http.StatusOK, rep)
}

type updateKernelTuningRequest struct {
	Mode                   string  `json:"mode"`
	WritebackMode          *string `json:"writeback_mode"`
	NICOptimizationEnabled *bool   `json:"nic_optimization_enabled"`
	KVMOptimizationEnabled *bool   `json:"kvm_optimization_enabled"`
}

func (s *Server) handleSystemKernelTuningPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req updateKernelTuningRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid kernel tuning payload")
		return
	}
	cur := s.runtime.GetKernelTuningConfig()
	next := cur
	if req.Mode != "" {
		next.Mode = req.Mode
	}
	if req.WritebackMode != nil {
		next.WritebackMode = *req.WritebackMode
	}
	if req.NICOptimizationEnabled != nil {
		next.NICOptimizationEnabled = *req.NICOptimizationEnabled
	}
	if req.KVMOptimizationEnabled != nil {
		next.KVMOptimizationEnabled = *req.KVMOptimizationEnabled
	}
	if !runtime.ValidateKernelTuningMode(next.Mode) {
		writeError(w, http.StatusBadRequest, "mode must be auto, compact, standard, or high_performance")
		return
	}
	if !runtime.ValidateKernelWritebackMode(next.WritebackMode) {
		writeError(w, http.StatusBadRequest, "writeback_mode must be adaptive, smooth, balanced, or throughput")
		return
	}
	saved, err := s.runtime.SaveKernelTuningConfig(next)
	if err != nil {
		if errors.Is(err, runtime.ErrLocked) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	opts := s.runtime.TuningOptionsFromConfig(saved)
	rep := system.ApplyKernelTuning(opts)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleSystemKernelTuningApply(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	cfg := s.runtime.GetKernelTuningConfig()
	opts := s.runtime.TuningOptionsFromConfig(cfg)
	if prof := r.URL.Query().Get("profile"); prof != "" {
		opts.ProfileOverride = prof
	}
	jobID := fmt.Sprintf("kernel-tuning-%d", time.Now().UTC().UnixNano())
	rep := system.ApplyKernelTuning(opts)
	jobs.MirrorJob(jobs.Job{
		ID: jobID, Zone: jobs.ZoneSystem, Title: "Apply Kernel Tuning Profile",
		Phase: "Completed", Type: "kernel_tuning_apply", Service: "system", Target: cfg.Mode,
		Status: jobs.StatusCompleted, Progress: 100,
	})
	writeJSON(w, http.StatusOK, rep)
}
