// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/puqcloud/puq-nas/internal/notifications"
)

func (s *Server) registerNotificationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/notifications/delete", s.handleNotificationsDelete)
	mux.HandleFunc("GET /api/v1/notifications/settings", s.handleNotificationsSettingsGet)
	mux.HandleFunc("PUT /api/v1/notifications/settings", s.handleNotificationsSettingsPut)
	mux.HandleFunc("POST /api/v1/notifications/test/email", s.handleNotificationsTestEmail)
	mux.HandleFunc("POST /api/v1/notifications/test/webhook", s.handleNotificationsTestWebhook)
}

func (s *Server) handleNotificationsDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	deleted, err := s.notifications.DeleteByIDs(req.IDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": deleted})
}

func (s *Server) handleNotificationsSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	settings := s.notifications.GetSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":      settings,
		"event_catalog": notifications.DefaultEventCatalog(),
	})
}

func (s *Server) handleNotificationsSettingsPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req notifications.NotificationSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid notification settings payload")
		return
	}
	updated, err := s.notifications.UpdateSettings(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":      updated,
		"event_catalog": notifications.DefaultEventCatalog(),
	})
}

func (s *Server) handleNotificationsTestEmail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		ToEmail string                       `json:"to_email"`
		Email   *notifications.EmailSettings `json:"email"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.notifications.TestEmail(req.Email, req.ToEmail); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"sent": true})
}

func (s *Server) handleNotificationsTestWebhook(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	var req struct {
		WebhookID string                       `json:"webhook_id"`
		Webhook   *notifications.WebhookConfig `json:"webhook"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	status, err := s.notifications.TestWebhook(req.Webhook, req.WebhookID)
	if err != nil {
		code := http.StatusBadGateway
		low := strings.ToLower(err.Error())
		if errors.Is(err, notifications.ErrWebhookURLBlocked) ||
			strings.Contains(low, "webhook url is required") ||
			strings.Contains(low, "not found") {
			code = http.StatusBadRequest
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sent":        true,
		"status_code": status,
	})
}
