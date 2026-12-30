// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func (s *Server) registerHardwarePowerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/system/hardware-power", s.handleSystemHardwarePower)
	mux.HandleFunc("PUT /api/v1/system/hardware-power", s.handleSystemHardwarePower)
	mux.HandleFunc("POST /api/v1/system/hardware-power/test-beep", s.handleSystemHardwarePowerTestBeep)
}

func (s *Server) handleSystemHardwarePowerTestBeep(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	supported, triggered, detail := runtime.TriggerHardwareBeep("admin_test")
	writeJSON(w, http.StatusOK, map[string]any{
		"supported": supported,
		"triggered": triggered,
		"detail":    detail,
	})
}

func (s *Server) handleSystemHardwarePower(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		if _, ok := s.requireAdminSession(w, r); !ok {
			return
		}
	} else {
		if _, ok := s.requireAnyAppAccess(w, r, false, runtime.AppControlPanel); !ok {
			return
		}
	}

	if r.Method == http.MethodGet {
		cfg := s.runtime.GetHardwarePowerConfig()
		st := runtime.InspectHardwarePowerStatus(r.Context(), cfg, runtime.HardwarePowerProbeOptions{})
		writeJSON(w, http.StatusOK, st)
		return
	}

	var req runtime.HardwarePowerConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid hardware & power configuration payload")
		return
	}
	saved, err := s.runtime.SaveHardwarePowerConfig(req)
	if err != nil {
		if runtime.IsErrLocked(err) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	st := runtime.ApplyHardwarePowerConfig(r.Context(), saved, runtime.HardwarePowerProbeOptions{})
	if s.events != nil {
		s.events.Publish("system.hardware_power", st)
	}
	writeJSON(w, http.StatusOK, st)
}
