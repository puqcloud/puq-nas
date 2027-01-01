// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

// PersonalQuotaRow represents one read-only storage/quota line item in Personal -> Quota.
type PersonalQuotaRow struct {
	VolumeID         string `json:"volume_id"`
	VolumeName       string `json:"volume_name"`
	ShareID          string `json:"share_id,omitempty"`
	ShareName        string `json:"share_name"`
	Kind             string `json:"kind"` // "user_home" | "shared_folder" | "volume"
	Permission       string `json:"permission,omitempty"`
	FolderQuotaBytes uint64 `json:"folder_quota_bytes"`
	FolderUsedBytes  uint64 `json:"folder_used_bytes"`
	UserQuotaBytes   uint64 `json:"user_quota_bytes"`
	UserUsedBytes    uint64 `json:"user_used_bytes"`
}

func (s *Server) registerSystemPersonalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/user/personal", s.handlePersonalGet)
	mux.HandleFunc("PUT /api/v1/user/personal/account", s.handlePersonalAccountUpdate)
	mux.HandleFunc("POST /api/v1/user/personal/2fa/setup", s.handlePersonal2FASetup)
	mux.HandleFunc("POST /api/v1/user/personal/2fa/verify", s.handlePersonal2FAVerify)
	mux.HandleFunc("POST /api/v1/user/personal/2fa/disable", s.handlePersonal2FADisable)
	mux.HandleFunc("POST /api/v1/user/personal/sessions/revoke-others", s.handlePersonalRevokeOtherSessions)
}

func (s *Server) registerStoragePersonalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/storage/personal/quota", s.handlePersonalQuotaGet)
}

func (s *Server) handlePersonalGet(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	uView, err := s.runtime.GetUser(info.Username, nil, nil)
	if err != nil {
		// Stage 2 fallback when identity store hasn't loaded a user record yet.
		uView = runtime.IdentityUserView{
			UID:      info.UID,
			Username: info.Username,
			Role:     info.Role,
			Status:   "Normal",
			Groups:   info.Groups,
		}
	}
	tok := readSessionToken(r)
	regional := s.runtime.GetRegionalStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"profile": map[string]any{
			"uid":                      uView.UID,
			"username":                 uView.Username,
			"description":              uView.Description,
			"email":                    uView.Email,
			"role":                     info.Role,
			"is_admin":                 info.IsAdmin,
			"groups":                   uView.Groups,
			"password_changed_at":      uView.PasswordChangedAt,
			"disallow_password_change": uView.DisallowPasswordChange,
			"two_fa_enabled":           uView.TwoFAEnabled,
		},
		"preferences":     s.runtime.GetUserPreferences(info.Username),
		"active_sessions": s.runtime.ListUserSessions(info.Username, tok),
		"login_history":   s.runtime.ListUserLoginHistory(info.Username),
		"system_regional": map[string]string{
			"language":    regional.Options.DisplayLanguage,
			"date_format": regional.Options.DateFormat,
			"time_format": regional.Options.TimeFormat,
			"timezone":    regional.Options.Timezone,
		},
	})
}

func (s *Server) handlePersonalAccountUpdate(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Description string `json:"description"`
		Email       string `json:"email"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	updated, err := s.runtime.UpdateOwnProfile(info.Username, req.Description, req.Email)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("users.changed", map[string]string{"action": "profile_updated", "username": info.Username})
	writeJSON(w, http.StatusOK, map[string]any{
		"username":    updated.Username,
		"description": updated.Description,
		"email":       updated.Email,
	})
}

func (s *Server) handlePersonal2FASetup(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	setup, err := s.runtime.SetupPersonal2FA(info.Username)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, setup)
}

func (s *Server) handlePersonal2FAVerify(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.runtime.VerifyAndEnablePersonal2FAWithSession(info.Username, req.Code, readSessionToken(r)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.events.Publish("sessions.changed", map[string]string{"username": info.Username})
	s.emitAuditLog(info.Username, "2fa_enabled", "personal 2FA enabled")
	writeJSON(w, http.StatusOK, map[string]bool{"two_fa_enabled": true})
}

func (s *Server) handlePersonal2FADisable(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, true)
	if !ok {
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	if err := s.runtime.DisablePersonal2FA(info.Username, req.CurrentPassword); err != nil {
		code := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "incorrect") {
			code = http.StatusForbidden
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"two_fa_enabled": false})
}

func (s *Server) handlePersonalRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	revoked := s.runtime.RevokeOtherUserSessions(info.Username, readSessionToken(r))
	s.events.Publish("sessions.changed", map[string]string{"username": info.Username})
	writeJSON(w, http.StatusOK, map[string]int{"revoked_sessions": revoked})
}

func (s *Server) handlePersonalQuotaGet(w http.ResponseWriter, r *http.Request) {
	info, ok := s.requireSessionInfo(w, r, false)
	if !ok {
		return
	}
	if s.storage == nil {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []PersonalQuotaRow{}})
		return
	}

	users, groups, err := s.runtime.IdentitySnapshot()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []PersonalQuotaRow{}})
		return
	}
	var target *runtime.IdentityUser
	for i := range users {
		if users[i].Username == info.Username {
			target = &users[i]
			break
		}
	}
	if target == nil {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []PersonalQuotaRow{}})
		return
	}
	var uGroups []runtime.IdentityGroup
	for _, g := range groups {
		for _, m := range g.Members {
			if m == target.Username {
				uGroups = append(uGroups, g)
				break
			}
		}
	}

	ov, _ := s.storage.Overview()
	volNames := make(map[string]string, len(ov.Volumes))
	for _, v := range ov.Volumes {
		volNames[v.ID] = v.Name
	}

	folders, _ := s.storage.ListSharedFolders()
	uidKey := strconv.Itoa(target.UID)
	rows := make([]PersonalQuotaRow, 0, len(folders)+len(ov.Volumes)+1)

	for _, sf := range folders {
		if sf.Status == "locked" || sf.Status == "missing" {
			continue
		}
		perm := runtime.ResolveFolderPermission(*target, uGroups, sf.ID)
		if perm != runtime.FolderPermReadWrite && perm != runtime.FolderPermReadOnly {
			continue
		}
		uq := runtime.ResolveEffectiveQuota(*target, uGroups, sf.ID)
		if uq.EffectiveBytes == 0 && sf.VolumeID != "" {
			uq = runtime.ResolveEffectiveQuota(*target, uGroups, sf.VolumeID)
		}
		vName := sf.VolumeName
		if vName == "" {
			vName = volNames[sf.VolumeID]
		}
		rows = append(rows, PersonalQuotaRow{
			VolumeID:         func() string { if info.IsAdmin { return sf.VolumeID }; return "" }(),
			VolumeName:       vName,
			ShareID:          sf.ID,
			ShareName:        sf.Name,
			Kind:             "shared_folder",
			Permission:       perm,
			FolderQuotaBytes: sf.QuotaBytes,
			FolderUsedBytes:  sf.SizeBytes,
			UserQuotaBytes:   uq.EffectiveBytes,
			UserUsedBytes:    sf.UserUsage[uidKey],
		})
	}

	locOv, locErr := s.storage.StorageLocationsOverview()
	if locErr == nil && locOv.UserHomeEnabled {
		var homeUsed uint64
		if roots, rErr := s.storage.ListAccessibleRoots(target.Username); rErr == nil {
			for _, rtRoot := range roots {
				if rtRoot.Kind == "user_home" {
					homeUsed = rtRoot.UsedBytes
					break
				}
			}
		}
		for _, loc := range locOv.Roles {
			if loc.Role == "user_home" && loc.VolumeID != "" {
				uq := runtime.ResolveEffectiveQuota(*target, uGroups, "user_home")
				if uq.EffectiveBytes == 0 {
					uq = runtime.ResolveEffectiveQuota(*target, uGroups, loc.VolumeID)
				}
				folderUsed := loc.UsedBytes
				if !info.IsAdmin {
					folderUsed = homeUsed
				}
				rows = append(rows, PersonalQuotaRow{
					VolumeID:         func() string { if info.IsAdmin { return loc.VolumeID }; return "" }(),
					VolumeName:       volNames[loc.VolumeID],
					ShareID:          "user_home",
					ShareName:        "home (" + target.Username + ")",
					Kind:             "user_home",
					Permission:       runtime.FolderPermReadWrite,
					FolderQuotaBytes: 0,
					FolderUsedBytes:  folderUsed,
					UserQuotaBytes:   uq.EffectiveBytes,
					UserUsedBytes:    homeUsed,
				})
				break
			}
		}
	}

	for _, v := range ov.Volumes {
		uq := runtime.ResolveEffectiveQuota(*target, uGroups, v.ID)
		if uq.EffectiveBytes == 0 {
			continue
		}
		rows = append(rows, PersonalQuotaRow{
			VolumeID:         func() string { if info.IsAdmin { return v.ID }; return "" }(),
			VolumeName:       v.Name,
			ShareName:        v.Name + " (Volume Limit)",
			Kind:             "volume",
			FolderQuotaBytes: v.TotalBytes,
			FolderUsedBytes:  v.UsedBytes,
			UserQuotaBytes:   uq.EffectiveBytes,
			UserUsedBytes:    0,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"rows": rows})
}
