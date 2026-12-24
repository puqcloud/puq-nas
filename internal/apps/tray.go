// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

const (
	trayQueryTimeout = 1500 * time.Millisecond
	trayCacheTTL     = 4 * time.Second
)

// TrayBadge represents the status badge overlay on a taskbar tray icon.
type TrayBadge struct {
	Preset string `json:"preset,omitempty"` // ok | syncing | paused | warning | error | none
	IconID string `json:"icon_id,omitempty"`
	Text   string `json:"text,omitempty"`
	Color  string `json:"color,omitempty"`
}

// TrayMenuItem represents a declarative tray menu entry or submenu item.
type TrayMenuItem struct {
	ID          string         `json:"id,omitempty"`
	Type        string         `json:"type"` // status | section | divider | action | toggle | submenu | launch_window
	Icon        string         `json:"icon,omitempty"`
	IconID      string         `json:"icon_id,omitempty"`
	Label       string         `json:"label,omitempty"`
	Tooltip     string         `json:"tooltip,omitempty"`
	ProgressPct *int           `json:"progress_pct,omitempty"`
	ActionID    string         `json:"action_id,omitempty"`
	Payload     map[string]any `json:"payload,omitempty"`
	Checked     *bool          `json:"checked,omitempty"`
	Disabled    bool           `json:"disabled,omitempty"`
	Danger      bool           `json:"danger,omitempty"`
	Confirm     string         `json:"confirm,omitempty"`
	WindowID    string         `json:"window_id,omitempty"`
	Route       string         `json:"route,omitempty"`
	Items       []TrayMenuItem `json:"items,omitempty"`
}

// TrayToast represents an optional deduplicated desktop toast from an app.
type TrayToast struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

// AppTrayStatusPayload is the JSON payload returned by an app's status_endpoint.
type AppTrayStatusPayload struct {
	Visible     bool           `json:"visible"`
	Title       string         `json:"title,omitempty"`
	Tooltip     string         `json:"tooltip,omitempty"`
	IconID      string         `json:"icon_id,omitempty"`
	Animate     string         `json:"animate,omitempty"` // none | spin | pulse
	Badge       *TrayBadge     `json:"badge,omitempty"`
	StatusText  string         `json:"status_text,omitempty"`
	ProgressPct *int           `json:"progress_pct,omitempty"`
	MenuMode    string         `json:"menu_mode,omitempty"` // declarative | popover_url
	Menu        []TrayMenuItem `json:"menu,omitempty"`
	Toast       *TrayToast     `json:"toast,omitempty"`
}

// DesktopTrayItem is the aggregated per-user tray widget sent to Web Desktop.
type DesktopTrayItem struct {
	AppID        string          `json:"app_id"`
	Title        string          `json:"title"`
	Tooltip      string          `json:"tooltip"`
	IconURL      string          `json:"icon_url"`
	IconID       string          `json:"icon_id,omitempty"`
	Animate      string          `json:"animate,omitempty"`
	Badge        *TrayBadge      `json:"badge,omitempty"`
	BadgeIconURL string          `json:"badge_icon_url,omitempty"`
	StatusText   string          `json:"status_text,omitempty"`
	ProgressPct  *int            `json:"progress_pct,omitempty"`
	MenuMode     string          `json:"menu_mode"`
	Menu         []TrayMenuItem  `json:"menu,omitempty"`
	PopoverSrc   string          `json:"popover_src,omitempty"`
	PopoverSize  TrayPopoverSize `json:"popover_size,omitempty"`
	Toast        *TrayToast      `json:"toast,omitempty"`
}

type trayUserContext struct {
	Username     string
	UID          string
	GID          string
	Groups       string
	Role         string
	IsAdmin      bool
	AllowedApps  map[string]bool
	AppEndpoints string
	LegacyUser   bool
	Theme        string
	Language     string
}

type cachedTrayEntry struct {
	FetchedAt time.Time
	Visible   bool
	Item      DesktopTrayItem
}

// GetAppTrayIcon returns a sanitized tray icon (named icon_id, "default", or package fallback).
func (m *Manager) GetAppTrayIcon(appID, iconID string) ([]byte, string, error) {
	m.mu.RLock()
	app, ok := m.installed[appID]
	var data []byte
	var mediaType string
	if ok && app != nil && app.Icons != nil {
		if iconID != "" && iconID != "default" {
			if a, exists := app.Icons["tray:"+iconID]; exists && len(a.Data) > 0 {
				data = append([]byte(nil), a.Data...)
				mediaType = a.MediaType
			}
		}
		if len(data) == 0 {
			if a, exists := app.Icons["tray:default"]; exists && len(a.Data) > 0 {
				data = append([]byte(nil), a.Data...)
				mediaType = a.MediaType
			}
		}
	}
	m.mu.RUnlock()
	if len(data) > 0 {
		if mediaType == "" {
			mediaType = "image/svg+xml"
		}
		return data, mediaType, nil
	}
	return m.GetAppIcon(appID, "")
}

// InvalidateTrayCache drops cached per-user tray responses for appID (or all apps if empty).
func (m *Manager) InvalidateTrayCache(appID string) {
	m.trayCacheMu.Lock()
	defer m.trayCacheMu.Unlock()
	if appID == "" {
		m.trayCache = make(map[string]cachedTrayEntry)
		return
	}
	suffix := ":" + appID
	for k := range m.trayCache {
		if strings.HasSuffix(k, suffix) {
			delete(m.trayCache, k)
		}
	}
}

// GetDesktopTray aggregates per-user tray items from all accessible running apps.
func (m *Manager) GetDesktopTray(ctx context.Context, u trayUserContext) []DesktopTrayItem {
	m.mu.RLock()
	candidates := make([]*InstalledApp, 0, len(m.installed))
	for _, app := range m.installed {
		if app == nil || app.Status != "running" {
			continue
		}
		if !appSupportsTray(app) {
			continue
		}
		if !userCanAccessAppTray(app, u) {
			continue
		}
		cp := *app
		candidates = append(candidates, &cp)
	}
	m.mu.RUnlock()

	if len(candidates) == 0 {
		return []DesktopTrayItem{}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].Name < candidates[j].Name
	})

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		items = make([]DesktopTrayItem, 0, len(candidates))
	)
	for _, app := range candidates {
		wg.Add(1)
		go func(a *InstalledApp) {
			defer wg.Done()
			if item, visible := m.queryAppTrayForUser(ctx, a, u); visible {
				mu.Lock()
				items = append(items, item)
				mu.Unlock()
			}
		}(app)
	}
	wg.Wait()

	sort.Slice(items, func(i, j int) bool {
		if items[i].Title != items[j].Title {
			return items[i].Title < items[j].Title
		}
		return items[i].AppID < items[j].AppID
	})
	return items
}

// InvokeDesktopTrayAction forwards a declarative tray menu action to the target app.
func (m *Manager) InvokeDesktopTrayAction(ctx context.Context, appID, actionID string, payload map[string]any, u trayUserContext) (map[string]any, error) {
	app, ok := m.GetInstalled(appID)
	if !ok || app == nil {
		return nil, ErrAppNotFound
	}
	if app.Status != "running" {
		return nil, errors.New("application is not running")
	}
	if !appSupportsTray(app) {
		return nil, errors.New("application does not expose a tray integration")
	}
	if !userCanAccessAppTray(app, u) {
		return nil, errors.New("insufficient permissions for application tray")
	}
	sockPath := m.traySocketPathForUser(app, u.Username)
	if sockPath == "" {
		return nil, errors.New("application socket is not active")
	}

	useLegacy := app.Manifest.Tray == nil || !app.Manifest.Tray.Enabled
	endpoint := "/api/tray/action"
	bodyObj := map[string]any{
		"action_id": actionID,
		"payload":   payload,
	}
	if useLegacy {
		endpoint = "/_puq/v1/tray/action"
		bodyObj = map[string]any{
			"uid":       u.UID,
			"action":    actionID,
			"action_id": actionID,
			"payload":   payload,
		}
	} else if ep := strings.TrimSpace(app.Manifest.Tray.ActionEndpoint); ep != "" {
		endpoint = ep
	}

	rawBody, err := json.Marshal(bodyObj)
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://unix"+endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applyTrayUserHeaders(req, app.ID, u)

	client := svc.NewUnixHTTPClient(sockPath, 5*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tray action request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("tray action rejected (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	m.InvalidateTrayCache(app.ID)
	m.PublishEvent("apps.tray.updated", map[string]string{"app_id": app.ID, "user": u.Username})

	var out map[string]any
	if json.Unmarshal(respBytes, &out) != nil || out == nil {
		out = map[string]any{"ok": true}
	}
	return out, nil
}

func appSupportsTray(app *InstalledApp) bool {
	if app == nil {
		return false
	}
	if app.Manifest.Tray != nil && app.Manifest.Tray.Enabled {
		return true
	}
	return app.Manifest.Integrations != nil && app.Manifest.Integrations.Tray
}

func userCanAccessAppTray(app *InstalledApp, u trayUserContext) bool {
	if u.IsAdmin || u.AppEndpoints == "*" {
		return true
	}
	defaultWin := "main"
	if app.Manifest.Tray != nil && strings.TrimSpace(app.Manifest.Tray.DefaultWindow) != "" {
		defaultWin = strings.TrimSpace(app.Manifest.Tray.DefaultWindow)
	}
	if u.AppEndpoints != "" {
		allowed := strings.Split(u.AppEndpoints, ",")
		if slices.Contains(allowed, defaultWin) {
			return true
		}
		for _, w := range app.Manifest.Windows {
			if slices.Contains(allowed, w.ID) {
				return true
			}
		}
		return false
	}
	if len(u.AllowedApps) > 0 {
		prefix := "app:" + app.ID + ":"
		hasPerWindow := false
		for k := range u.AllowedApps {
			if strings.HasPrefix(k, prefix) {
				hasPerWindow = true
				winID := strings.TrimPrefix(k, prefix)
				if winID == defaultWin {
					return true
				}
				for _, w := range app.Manifest.Windows {
					if w.ID == winID {
						return true
					}
				}
			}
		}
		if !hasPerWindow && u.AllowedApps["app:"+app.ID] {
			return true
		}
		return false
	}
	return false
}

func (m *Manager) traySocketPathForUser(app *InstalledApp, username string) string {
	if app.Manifest.ExecutionMode == "per-user-instance" {
		m.mu.RLock()
		rt, ok := m.userInstances[app.ID+":"+username]
		m.mu.RUnlock()
		if !ok || rt == nil {
			return ""
		}
		return rt.paths.AppSocket
	}
	return m.RuntimePathsFor(app.ID).AppSocket
}

func (m *Manager) queryAppTrayForUser(ctx context.Context, app *InstalledApp, u trayUserContext) (DesktopTrayItem, bool) {
	cacheKey := u.Username + ":" + app.ID
	now := time.Now().UTC()

	m.trayCacheMu.RLock()
	cached, hasCached := m.trayCache[cacheKey]
	m.trayCacheMu.RUnlock()
	if hasCached && now.Sub(cached.FetchedAt) < trayCacheTTL {
		return cached.Item, cached.Visible
	}

	sockPath := m.traySocketPathForUser(app, u.Username)
	if sockPath == "" {
		return DesktopTrayItem{}, false
	}

	var (
		item    DesktopTrayItem
		visible bool
	)
	if app.Manifest.Tray != nil && app.Manifest.Tray.Enabled {
		item, visible = m.fetchCanonicalTrayStatus(ctx, sockPath, app, u)
	} else {
		item, visible = m.fetchLegacyTrayState(ctx, sockPath, app, u)
	}

	m.trayCacheMu.Lock()
	m.trayCache[cacheKey] = cachedTrayEntry{
		FetchedAt: now,
		Visible:   visible,
		Item:      item,
	}
	m.trayCacheMu.Unlock()
	return item, visible
}

func (m *Manager) fetchCanonicalTrayStatus(ctx context.Context, sockPath string, app *InstalledApp, u trayUserContext) (DesktopTrayItem, bool) {
	ep := "/api/tray/status"
	if strings.TrimSpace(app.Manifest.Tray.StatusEndpoint) != "" {
		ep = strings.TrimSpace(app.Manifest.Tray.StatusEndpoint)
	}
	reqCtx, cancel := context.WithTimeout(ctx, trayQueryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix"+ep, nil)
	if err != nil {
		return DesktopTrayItem{}, false
	}
	applyTrayUserHeaders(req, app.ID, u)

	client := svc.NewUnixHTTPClient(sockPath, trayQueryTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return DesktopTrayItem{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return DesktopTrayItem{}, false
	}

	var payload AppTrayStatusPayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&payload); err != nil {
		return DesktopTrayItem{}, false
	}
	if !payload.Visible {
		return DesktopTrayItem{}, false
	}

	title := strings.TrimSpace(payload.Title)
	if title == "" {
		title = app.Name
	}
	tooltip := strings.TrimSpace(payload.Tooltip)
	if tooltip == "" {
		tooltip = strings.TrimSpace(app.Manifest.Tray.Tooltip)
	}
	if tooltip == "" {
		tooltip = title
	}
	iconID := strings.TrimSpace(payload.IconID)
	if iconID == "" {
		iconID = "default"
	}
	iconURL := fmt.Sprintf("/api/v1/apps/%s/tray-icon?icon=%s", url.PathEscape(app.ID), url.QueryEscape(iconID))

	badgeIconURL := ""
	if payload.Badge != nil && strings.TrimSpace(payload.Badge.IconID) != "" {
		badgeIconURL = fmt.Sprintf("/api/v1/apps/%s/tray-icon?icon=%s", url.PathEscape(app.ID), url.QueryEscape(strings.TrimSpace(payload.Badge.IconID)))
	}

	menuMode := strings.TrimSpace(payload.MenuMode)
	if menuMode != "popover_url" {
		menuMode = "declarative"
	}
	popoverSrc := ""
	if app.Manifest.Tray.PopoverURL != "" {
		sep := "?"
		if strings.Contains(app.Manifest.Tray.PopoverURL, "?") {
			sep = "&"
		}
		popoverSrc = fmt.Sprintf("/app/%s%s%stheme=%s", url.PathEscape(app.ID), app.Manifest.Tray.PopoverURL, sep, url.QueryEscape(u.Theme))
	}
	if menuMode == "popover_url" && popoverSrc == "" {
		menuMode = "declarative"
	}

	popSize := clampPopoverSize(app.Manifest.Tray.PopoverSize)
	anim := payload.Animate
	if anim != "spin" && anim != "pulse" {
		anim = "none"
	}

	return DesktopTrayItem{
		AppID:        app.ID,
		Title:        title,
		Tooltip:      tooltip,
		IconURL:      iconURL,
		IconID:       iconID,
		Animate:      anim,
		Badge:        payload.Badge,
		BadgeIconURL: badgeIconURL,
		StatusText:   payload.StatusText,
		ProgressPct:  payload.ProgressPct,
		MenuMode:     menuMode,
		Menu:         payload.Menu,
		PopoverSrc:   popoverSrc,
		PopoverSize:  popSize,
		Toast:        payload.Toast,
	}, true
}

func (m *Manager) fetchLegacyTrayState(ctx context.Context, sockPath string, app *InstalledApp, u trayUserContext) (DesktopTrayItem, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, trayQueryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix/_puq/v1/state?uid="+url.QueryEscape(u.UID), nil)
	if err != nil {
		return DesktopTrayItem{}, false
	}
	applyTrayUserHeaders(req, app.ID, u)

	client := svc.NewUnixHTTPClient(sockPath, trayQueryTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return DesktopTrayItem{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return DesktopTrayItem{}, false
	}

	var legacy struct {
		Tray struct {
			Visible bool   `json:"visible"`
			Status  string `json:"status"`
			Actions []struct {
				ID    string `json:"id"`
				Label string `json:"label"`
			} `json:"actions"`
		} `json:"tray"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&legacy); err != nil {
		return DesktopTrayItem{}, false
	}
	if !legacy.Tray.Visible {
		return DesktopTrayItem{}, false
	}

	menu := make([]TrayMenuItem, 0, len(legacy.Tray.Actions)+3)
	if legacy.Tray.Status != "" {
		menu = append(menu, TrayMenuItem{
			ID:    "status",
			Type:  "status",
			Label: legacy.Tray.Status,
		})
	}
	if len(legacy.Tray.Actions) > 0 {
		if len(menu) > 0 {
			menu = append(menu, TrayMenuItem{Type: "divider"})
		}
		for _, act := range legacy.Tray.Actions {
			menu = append(menu, TrayMenuItem{
				ID:       act.ID,
				Type:     "action",
				ActionID: act.ID,
				Label:    act.Label,
			})
		}
	}
	menu = append(menu,
		TrayMenuItem{Type: "divider"},
		TrayMenuItem{
			ID:       "launch",
			Type:     "launch_window",
			WindowID: "main",
			Icon:     "app",
			Label:    "Launch " + app.Name,
		},
	)

	tooltip := app.Name
	if legacy.Tray.Status != "" {
		tooltip += " — " + legacy.Tray.Status
	}

	return DesktopTrayItem{
		AppID:      app.ID,
		Title:      app.Name,
		Tooltip:    tooltip,
		IconURL:    fmt.Sprintf("/api/v1/apps/%s/tray-icon?icon=default", url.PathEscape(app.ID)),
		IconID:     "default",
		Animate:    "none",
		Badge:      &TrayBadge{Preset: "ok"},
		StatusText: legacy.Tray.Status,
		MenuMode:   "declarative",
		Menu:       menu,
	}, true
}

func applyTrayUserHeaders(req *http.Request, appID string, u trayUserContext) {
	req.Header.Set("X-PUQ-User", u.Username)
	req.Header.Set("X-PUQ-UID", u.UID)
	req.Header.Set("X-PUQ-GID", u.GID)
	req.Header.Set("X-PUQ-Groups", u.Groups)
	req.Header.Set("X-PUQ-Role", u.Role)
	if u.IsAdmin {
		req.Header.Set("X-PUQ-Is-Admin", "true")
	} else {
		req.Header.Set("X-PUQ-Is-Admin", "false")
	}
	req.Header.Set("X-PUQ-App-ID", appID)
	req.Header.Set("X-PUQ-Theme", u.Theme)
	req.Header.Set("X-PUQ-Language", u.Language)
}

func clampPopoverSize(sz *TrayPopoverSize) TrayPopoverSize {
	w, h := 320, 380
	if sz != nil {
		if sz.Width > 0 {
			w = sz.Width
		}
		if sz.Height > 0 {
			h = sz.Height
		}
	}
	if w < 240 {
		w = 240
	}
	if w > 480 {
		w = 480
	}
	if h < 160 {
		h = 160
	}
	if h > 600 {
		h = 600
	}
	return TrayPopoverSize{Width: w, Height: h}
}
