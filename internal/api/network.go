// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func (s *Server) handleSystemNetworkGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	ov, err := s.runtime.GetNetworkOverview()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleSystemNetworkPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid network configuration payload")
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawMap); err != nil {
		writeError(w, http.StatusBadRequest, "invalid network configuration payload")
		return
	}
	cfgRaw, ok := rawMap["config"]
	if !ok || len(bytes.TrimSpace(cfgRaw)) == 0 || string(bytes.TrimSpace(cfgRaw)) == "null" {
		writeError(w, http.StatusBadRequest, "missing 'config' object in request payload")
		return
	}
	var req struct {
		Config         runtime.NetworkConfig `json:"config"`
		RequireConfirm bool                  `json:"require_confirm"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid network configuration payload")
		return
	}
	if len(req.Config.Interfaces) == 0 && strings.TrimSpace(req.Config.Hostname) == "" && !req.Config.ManualDNS && !req.Config.ProxyEnabled && len(req.Config.StaticRoutes) == 0 {
		writeError(w, http.StatusBadRequest, "empty network configuration rejected")
		return
	}
	res, err := s.runtime.ApplyNetworkConfig(req.Config, req.RequireConfirm)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("system.network", res)
	s.triggerFileServicesReconcile()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSystemNetworkConfirm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		PendingID string `json:"pending_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req)
	}
	if err := s.runtime.ConfirmNetworkConfig(req.PendingID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ov, _ := s.runtime.GetNetworkOverview()
	s.events.Publish("system.network", ov)
	s.triggerFileServicesReconcile()
	writeJSON(w, http.StatusOK, map[string]any{
		"confirmed": true,
		"overview":  ov,
	})
}

func (s *Server) handleSystemNetworkRollback(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		PendingID string `json:"pending_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req)
	}
	if err := s.runtime.RollbackNetworkConfig(req.PendingID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ov, _ := s.runtime.GetNetworkOverview()
	s.events.Publish("system.network", ov)
	s.triggerFileServicesReconcile()
	writeJSON(w, http.StatusOK, map[string]any{
		"rolled_back": true,
		"overview":    ov,
	})
}

func (s *Server) handleSystemNetworkInterfaceDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	if err := s.runtime.DeleteVirtualInterface(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ov, _ := s.runtime.GetNetworkOverview()
	s.events.Publish("system.network", ov)
	s.triggerFileServicesReconcile()
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":  name,
		"overview": ov,
	})
}
