// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func (s *Server) handleSystemTerminalSNMPGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	st, err := s.runtime.GetTerminalSNMPStatus()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemTerminalSNMPPut(w http.ResponseWriter, r *http.Request) {
	adminUser, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var req struct {
		runtime.TerminalSNMPConfig
		ConfirmPassword string `json:"confirm_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid terminal/SNMP payload")
		return
	}
	prevSt, _ := s.runtime.GetTerminalSNMPStatus()
	if req.RootSSHKeyLogin && !prevSt.Config.RootSSHKeyLogin {
		if !s.runtime.VerifyUserPassword(adminUser, req.ConfirmPassword) {
			writeFieldError(w, http.StatusForbidden, "Admin password confirmation is required to enable root SSH login.", "confirm_password")
			return
		}
	}
	st, err := s.runtime.SaveTerminalSNMPConfig(req.TerminalSNMPConfig)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifications != nil && (req.RootSSHKeyLogin != prevSt.Config.RootSSHKeyLogin || req.SSHDisablePasswordAuth != prevSt.Config.SSHDisablePasswordAuth) {
		s.notifications.Add("Security", "ssh-policy-updated", "info", "SSH authentication policy updated",
			fmt.Sprintf("Root key login: %v, Key-only auth: %v (by %s).", st.Config.RootSSHKeyLogin, st.Config.SSHDisablePasswordAuth, adminUser), "", "control-panel", "security")
	}
	s.events.Publish("system.terminal_snmp", st)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemTerminalSNMPMIB(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAppAccess(w, r, runtime.AppControlPanel, false); !ok {
		return
	}
	mib := runtime.RenderPUQNASMIB()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="PUQ-NAS-MIB.txt"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(mib))
}

func (s *Server) handleRootSSHKeysList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	keys, err := s.runtime.ListSSHKeys("root")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleRootSSHKeysAdd(w http.ResponseWriter, r *http.Request) {
	adminUser, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var req struct {
		Label           string `json:"label"`
		PublicKey       string `json:"public_key"`
		ConfirmPassword string `json:"confirm_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid SSH key payload")
		return
	}
	if !s.runtime.VerifyUserPassword(adminUser, req.ConfirmPassword) {
		writeFieldError(w, http.StatusForbidden, "Incorrect admin password.", "confirm_password")
		return
	}
	rec, err := s.runtime.AddSSHKey("root", req.Label, req.PublicKey, adminUser)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Security", "ssh-key-added", "info", "Root SSH key added",
			fmt.Sprintf("Added root SSH key %q (%s) by %s.", rec.Label, rec.Fingerprint, adminUser), "", "control-panel", "security")
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleRootSSHKeysDelete(w http.ResponseWriter, r *http.Request) {
	adminUser, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	rec, err := s.runtime.DeleteSSHKey("root", id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Security", "ssh-key-removed", "info", "Root SSH key removed",
			fmt.Sprintf("Removed root SSH key %q (%s) by %s.", rec.Label, rec.Fingerprint, adminUser), "", "control-panel", "security")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handlePersonalSSHKeysList(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	termSt, _ := s.runtime.GetTerminalSNMPStatus()
	canSSH := sess.IsAdmin || slices.Contains(sess.AllowedApps, runtime.AppSSH)
	keys, err := s.runtime.ListSSHKeys(sess.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keys":           keys,
		"ssh_allowed":    canSSH,
		"manage_enabled": termSt.Config.IsAllowUserSSHKeys(),
	})
}

func (s *Server) handlePersonalSSHKeysAdd(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	termSt, _ := s.runtime.GetTerminalSNMPStatus()
	if !termSt.Config.IsAllowUserSSHKeys() {
		writeError(w, http.StatusForbidden, "Personal SSH key management is disabled by the administrator")
		return
	}
	if !sess.IsAdmin && !slices.Contains(sess.AllowedApps, runtime.AppSSH) {
		writeError(w, http.StatusForbidden, "SSH access is not permitted for your account")
		return
	}
	var req struct {
		Label     string `json:"label"`
		PublicKey string `json:"public_key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid SSH key payload")
		return
	}
	rec, err := s.runtime.AddSSHKey(sess.Username, req.Label, req.PublicKey, sess.Username)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Security", "user-ssh-key-added", "info", "Personal SSH key added",
			fmt.Sprintf("User %s added SSH key %q (%s).", sess.Username, rec.Label, rec.Fingerprint), "", "personal", "security")
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handlePersonalSSHKeysDelete(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	rec, err := s.runtime.DeleteSSHKey(sess.Username, id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Security", "user-ssh-key-removed", "info", "Personal SSH key removed",
			fmt.Sprintf("User %s removed SSH key %q (%s).", sess.Username, rec.Label, rec.Fingerprint), "", "personal", "security")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleUserSSHKeysList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := r.PathValue("username")
	keys, err := s.runtime.ListSSHKeys(username)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleUserSSHKeysDelete(w http.ResponseWriter, r *http.Request) {
	adminUser, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	username := r.PathValue("username")
	id := r.PathValue("id")
	rec, err := s.runtime.DeleteSSHKey(username, id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if s.notifications != nil {
		s.notifications.Add("Security", "admin-revoked-ssh-key", "warning", "User SSH key revoked",
			fmt.Sprintf("Admin %s revoked SSH key %q (%s) from user %s.", adminUser, rec.Label, rec.Fingerprint, username), "", "control-panel", "security")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
