// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func (s *Server) handleSystemRegionalGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppControlPanel, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.runtime.GetRegionalStatus())
}

func (s *Server) handleSystemRegionalPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req runtime.UpdateRegionalRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid regional options payload")
		return
	}
	st, err := s.runtime.SaveRegionalOptions(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.regional", st)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemRegionalSyncNow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		NTPServer string `json:"ntp_server"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req)
	}
	st, err := s.runtime.SyncRegionalNTPNow(req.NTPServer)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": err.Error(),
			"state": st,
		})
		return
	}
	s.events.Publish("system.regional", st)
	writeJSON(w, http.StatusOK, st)
}
