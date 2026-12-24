// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/svc"
)

func (s *Server) registerIdentityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/users", s.handleUsersList)
	mux.HandleFunc("POST /api/v1/users", s.handleUsersCreate)
	mux.HandleFunc("POST /api/v1/users/generate-password", s.handleUsersGeneratePassword)
	mux.HandleFunc("POST /api/v1/users/preview", s.handleUsersPreview)
	mux.HandleFunc("GET /api/v1/users/{username}", s.handleUserGet)
	mux.HandleFunc("PUT /api/v1/users/{username}", s.handleUserUpdate)
	mux.HandleFunc("DELETE /api/v1/users/{username}", s.handleUserDelete)
	mux.HandleFunc("POST /api/v1/users/{username}/password", s.handleUserPasswordReset)
	mux.HandleFunc("POST /api/v1/users/{username}/sign-out-all", s.handleUserSignOutAll)
	mux.HandleFunc("POST /api/v1/users/{username}/2fa/setup", s.handleAdminUser2FASetup)
	mux.HandleFunc("POST /api/v1/users/{username}/2fa/verify", s.handleAdminUser2FAVerify)
	mux.HandleFunc("POST /api/v1/users/{username}/2fa/disable", s.handleAdminUser2FADisable)
	mux.HandleFunc("PUT /api/v1/users/folder-permissions/{folderId}", s.handleFolderPermissionsBatch)

	mux.HandleFunc("GET /api/v1/groups", s.handleGroupsList)
	mux.HandleFunc("POST /api/v1/groups", s.handleGroupsCreate)
	mux.HandleFunc("PUT /api/v1/groups/{name}", s.handleGroupUpdate)
	mux.HandleFunc("DELETE /api/v1/groups/{name}", s.handleGroupDelete)

	mux.HandleFunc("GET /api/v1/auth/policy", s.handleAuthPolicyGet)
	mux.HandleFunc("PUT /api/v1/auth/policy", s.handleAuthPolicyUpdate)
}

func splitQueryList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (s *Server) handleUsersList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	folders := splitQueryList(r.URL.Query().Get("folders"))
	targets := splitQueryList(r.URL.Query().Get("targets"))
	users, err := s.runtime.ListUsers(folders, targets)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	policy, _ := s.runtime.GetAuthPolicy()
	supportedApps := append([]string(nil), runtime.SupportedAppIDs...)
	appLabels := map[string]string{}
	if rawApps, err := s.runtime.ReadVaultFile("apps-installed.json"); err == nil && len(rawApps) > 0 {
		type installedWin struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Path  string `json:"path"`
			Role  string `json:"role"`
		}
		var installed []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Manifest struct {
				Windows []installedWin `json:"windows"`
			} `json:"manifest"`
		}
		if json.Unmarshal(rawApps, &installed) == nil {
			for _, a := range installed {
				if a.ID == "" {
					continue
				}
				appName := a.Name
				if appName == "" {
					appName = a.ID
				}
				wins := a.Manifest.Windows
				if len(wins) == 0 {
					wins = []installedWin{{ID: "main", Title: appName, Path: "/", Role: "user"}}
				}
				for _, win := range wins {
					if win.ID == "" {
						continue
					}
					key := "app:" + a.ID + ":" + win.ID
					supportedApps = append(supportedApps, key)
					roleLabel := "User"
					if win.Role == "admin" {
						roleLabel = "Admin"
					}
					winPath := win.Path
					if winPath == "" {
						winPath = "/"
					}
					if win.Title != "" && win.Title != appName {
						appLabels[key] = appName + " — " + win.Title + " [" + roleLabel + " · " + winPath + "]"
					} else {
						appLabels[key] = appName + " [" + roleLabel + " · " + winPath + "]"
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users":            users,
		"policy":           policy,
		"supported_apps":   supportedApps,
		"app_labels":       appLabels,
		"supported_speeds": runtime.SupportedSpeedServices,
	})
}

func (s *Server) handleUserGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	u, err := s.runtime.GetUser(r.PathValue("username"), splitQueryList(r.URL.Query().Get("folders")), splitQueryList(r.URL.Query().Get("targets")))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleUsersCreate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req runtime.CreateUserRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	created, err := s.runtime.CreateUser(req)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "already exists") {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "created", "username": created.Username})
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := r.PathValue("username")
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	encoded, _ := json.Marshal(raw)
	var req runtime.UpdateUserRequest
	if err := json.Unmarshal(encoded, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	_, req.HasGroups = raw["groups"]

	updated, err := s.runtime.UpdateUser(username, req)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "updated", "username": updated.Username})
	s.events.Publish("sessions.changed", map[string]string{"username": updated.Username})
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := r.PathValue("username")
	if err := s.runtime.DeleteUser(username); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.deleteUserHomeInStorage(username)
	s.purgeUserAppInstances(username)
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "deleted", "username": username})
	s.events.Publish("sessions.changed", map[string]string{"username": username})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": username})
}

func (s *Server) purgeUserAppInstances(username string) {
	const sock = "/run/puqnas/sockets/apps.sock"
	if _, err := os.Stat(sock); err != nil {
		return
	}
	client := svc.NewUnixHTTPClient(sock, 10*time.Second)
	req, err := http.NewRequest(http.MethodDelete, "http://unix/internal/v1/apps/users/"+url.PathEscape(username), nil)
	if err != nil {
		return
	}
	if res, err := client.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

func (s *Server) handleUserPasswordReset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := r.PathValue("username")
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.runtime.AdminResetUserPassword(username, req.Password); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("sessions.changed", map[string]string{"username": username})
	s.emitAuditLog("admin", "admin_password_reset", "target="+username)
	s.emitSystemNotification("Security", "auth.password_reset", "info", "Account password reset", fmt.Sprintf("Administrator reset password for account %q; active sessions were signed out.", username), "personal", "account")
	writeJSON(w, http.StatusOK, map[string]any{"updated": username})
}

func (s *Server) handleUserSignOutAll(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := r.PathValue("username")
	revoked := s.runtime.RevokeUserSessions(username)
	s.events.Publish("sessions.changed", nil)
	writeJSON(w, http.StatusOK, map[string]any{"username": username, "revoked_sessions": revoked})
}

func (s *Server) handleAdminUser2FASetup(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := strings.TrimSpace(r.PathValue("username"))
	info, err := s.runtime.SetupPersonal2FA(username)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleAdminUser2FAVerify(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := strings.TrimSpace(r.PathValue("username"))
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.runtime.VerifyAndEnablePersonal2FA(username, req.Code); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.events.Publish("users.changed", map[string]string{"action": "2fa_enabled", "username": username})
	s.events.Publish("sessions.changed", map[string]string{"username": username})
	s.emitAuditLog("admin", "admin_2fa_enabled", "target="+username)
	writeJSON(w, http.StatusOK, map[string]bool{"two_fa_enabled": true})
}

func (s *Server) handleAdminUser2FADisable(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	username := strings.TrimSpace(r.PathValue("username"))
	if err := s.runtime.AdminDisableUser2FA(username); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	s.events.Publish("users.changed", map[string]string{"action": "2fa_disabled", "username": username})
	s.events.Publish("sessions.changed", map[string]string{"username": username})
	s.emitAuditLog("admin", "admin_2fa_disabled", "target="+username)
	writeJSON(w, http.StatusOK, map[string]bool{"two_fa_enabled": false})
}

func (s *Server) handleUsersGeneratePassword(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Length int `json:"length"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	pw, err := runtime.GenerateRandomPassword(req.Length)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"password": pw})
}

func (s *Server) handleUsersPreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		Groups      []string                         `json:"groups"`
		FolderPerms map[string]string                `json:"folder_perms"`
		Quotas      map[string]runtime.QuotaSpec     `json:"quotas"`
		AppPerms    map[string]string                `json:"app_perms"`
		SpeedLimits map[string]runtime.SpeedLimitSpec `json:"speed_limits"`
		FolderIDs   []string                         `json:"folder_ids"`
		TargetKeys  []string                         `json:"target_keys"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	view, err := s.runtime.PreviewUser(req.Groups, req.FolderPerms, req.Quotas, req.AppPerms, req.SpeedLimits, req.FolderIDs, req.TargetKeys)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleGroupsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	groups, err := s.runtime.ListGroups()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (s *Server) handleGroupsCreate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req runtime.CreateGroupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	grp, err := s.runtime.CreateGroup(req)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "already exists") {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "group_created", "group": grp.Name})
	writeJSON(w, http.StatusCreated, grp)
}

func (s *Server) handleGroupUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	var req runtime.UpdateGroupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	grp, err := s.runtime.UpdateGroup(name, req)
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "group_updated", "group": grp.Name})
	s.events.Publish("sessions.changed", nil)
	writeJSON(w, http.StatusOK, grp)
}

func (s *Server) handleGroupDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	if err := s.runtime.DeleteGroup(name); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = http.StatusNotFound
		}
		writeError(w, code, err.Error())
		return
	}
	_ = s.runtime.ReconcileTerminalSNMPIfEnabled()
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "group_deleted", "group": name})
	s.events.Publish("sessions.changed", nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) handleFolderPermissionsBatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	folderID := strings.TrimSpace(r.PathValue("folderId"))
	var req struct {
		UserPerms  map[string]string `json:"user_perms"`
		GroupPerms map[string]string `json:"group_perms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.runtime.SetFolderPermissionsBatch(folderID, req.UserPerms, req.GroupPerms); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.triggerFileServicesReconcile()
	s.events.Publish("users.changed", map[string]string{"action": "folder_permissions_updated", "folder_id": folderID})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthPolicyGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	pol, err := s.runtime.GetAuthPolicy()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, pol)
}

func (s *Server) handleAuthPolicyUpdate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var pol runtime.AuthPolicy
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&pol); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	saved, err := s.runtime.UpdateAuthPolicy(pol)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}
