// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

const (
	userPrefsVaultFile   = "user-prefs.json"
	maxBgImageDataLength = 2 << 20 // 2 MiB max encoded wallpaper data URI
)

var validDynamicShortcutRe = regexp.MustCompile(`^puqapp:[a-z][a-z0-9-]{1,48}:[a-z][a-z0-9_-]{0,31}$`)
var validDynamicWidgetKeyRe = regexp.MustCompile(`^app:[a-z0-9][a-z0-9._:-]{0,95}$`)

var validDesktopAppIDs = map[string]bool{
	"control-panel":     true,
	"storage-manager":   true,
	"resource-monitor":  true,
	"file-manager":      true,
	"app-center":              true,
	"container-manager":       true,
	"virtual-machine-manager": true,
	"log-center":              true,
}

var defaultWidgetKeys = []string{"users", "storage", "health", "resources", "thermal"}

// DesktopShortcut records an application shortcut placement on the desktop grid.
type DesktopShortcut struct {
	AppID string `json:"app_id"`
	Col   int    `json:"col"`
	Row   int    `json:"row"`
}

// PersonalEmailAccount stores a user-configured SMTP / mail delivery account inside encrypted preferences.
type PersonalEmailAccount struct {
	ID         string `json:"id"`
	Email      string `json:"email"`
	SenderName string `json:"sender_name,omitempty"`
	Provider   string `json:"provider,omitempty"`
	SMTPHost   string `json:"smtp_host,omitempty"`
	SMTPPort   int    `json:"smtp_port,omitempty"`
	UseTLS     bool   `json:"use_tls,omitempty"`
}

// UserPreferences stores per-user appearance, desktop layout, and TASK-013 personal settings inside vault.luks.
type UserPreferences struct {
	Theme                    string                 `json:"theme"`
	DesktopShortcuts         []DesktopShortcut      `json:"desktop_shortcuts"`
	EnabledWidgets           map[string]bool        `json:"enabled_widgets"`
	WidgetOrder              []string               `json:"widget_order,omitempty"`
	ShowWidgets              bool                   `json:"show_widgets"`
	DisplayLanguage          string                 `json:"display_language,omitempty"`
	DateFormat               string                 `json:"date_format,omitempty"`
	TimeFormat               string                 `json:"time_format,omitempty"`
	MainMenuStyle            string                 `json:"main_menu_style,omitempty"`
	DesktopIconSize          string                 `json:"desktop_icon_size,omitempty"`
	IconTextColor            string                 `json:"icon_text_color,omitempty"`
	CustomBackground         bool                   `json:"custom_background,omitempty"`
	BackgroundPreset         string                 `json:"background_preset,omitempty"`
	BackgroundFit            string                 `json:"background_fit,omitempty"`
	BackgroundImageData      string                 `json:"background_image_data,omitempty"`
	EmailAccounts            []PersonalEmailAccount `json:"email_accounts,omitempty"`
	ResumePreviousSession    bool                   `json:"resume_previous_session,omitempty"`
	TaskbarInstantPreview    bool                   `json:"taskbar_instant_preview"`
	DesktopKeyboardShortcuts bool                   `json:"desktop_keyboard_shortcuts"`
	DisableAccessibility     bool                   `json:"disable_accessibility,omitempty"`
	BrowserNotifications     bool                   `json:"browser_notifications,omitempty"`
	AppOpenModes             map[string]string      `json:"app_open_modes,omitempty"`
}

// DefaultUserPreferences returns the initial Phase P1 desktop configuration (light theme, Control Panel only).
func DefaultUserPreferences() UserPreferences {
	widgets := make(map[string]bool, len(defaultWidgetKeys))
	for _, k := range defaultWidgetKeys {
		widgets[k] = true
	}
	return UserPreferences{
		Theme: "light",
		DesktopShortcuts: []DesktopShortcut{
			{AppID: "control-panel", Col: 0, Row: 0},
		},
		EnabledWidgets:           widgets,
		ShowWidgets:              true,
		DisplayLanguage:          "system",
		DateFormat:               "system",
		TimeFormat:               "system",
		MainMenuStyle:            "fullscreen",
		DesktopIconSize:          "normal",
		IconTextColor:            "#ffffff",
		CustomBackground:         false,
		BackgroundPreset:         "default",
		BackgroundFit:            "fill",
		EmailAccounts:            []PersonalEmailAccount{},
		ResumePreviousSession:    false,
		TaskbarInstantPreview:    true,
		DesktopKeyboardShortcuts: true,
		DisableAccessibility:     false,
		BrowserNotifications:     false,
	}
}

func sanitizeUserPreferences(in UserPreferences) UserPreferences {
	out := DefaultUserPreferences()
	switch strings.ToLower(strings.TrimSpace(in.Theme)) {
	case "dark":
		out.Theme = "dark"
	default:
		out.Theme = "light"
	}

	if in.DesktopShortcuts != nil {
		seen := make(map[string]bool, len(in.DesktopShortcuts))
		list := make([]DesktopShortcut, 0, len(in.DesktopShortcuts))
		for _, sc := range in.DesktopShortcuts {
			id := strings.TrimSpace(sc.AppID)
			if (!validDesktopAppIDs[id] && !validDynamicShortcutRe.MatchString(id)) || seen[id] {
				continue
			}
			seen[id] = true
			col := sc.Col
			if col < 0 {
				col = 0
			} else if col > 30 {
				col = 30
			}
			row := sc.Row
			if row < 0 {
				row = 0
			} else if row > 20 {
				row = 20
			}
			list = append(list, DesktopShortcut{AppID: id, Col: col, Row: row})
		}
		out.DesktopShortcuts = list
	}

	if in.EnabledWidgets != nil {
		for _, k := range defaultWidgetKeys {
			if val, exists := in.EnabledWidgets[k]; exists {
				out.EnabledWidgets[k] = val
			}
		}
		dynCount := 0
		for k, val := range in.EnabledWidgets {
			if validDynamicWidgetKeyRe.MatchString(k) {
				out.EnabledWidgets[k] = val
				dynCount++
				if dynCount >= 64 {
					break
				}
			}
		}
		out.ShowWidgets = in.ShowWidgets
	}
	if len(in.WidgetOrder) > 0 {
		seenOrder := make(map[string]bool, len(in.WidgetOrder))
		order := make([]string, 0, len(in.WidgetOrder))
		for _, k := range in.WidgetOrder {
			k = strings.TrimSpace(k)
			if k == "" || seenOrder[k] {
				continue
			}
			isDefault := false
			for _, dk := range defaultWidgetKeys {
				if dk == k {
					isDefault = true
					break
				}
			}
			if !isDefault && !validDynamicWidgetKeyRe.MatchString(k) {
				continue
			}
			seenOrder[k] = true
			order = append(order, k)
			if len(order) >= 70 {
				break
			}
		}
		if len(order) > 0 {
			out.WidgetOrder = order
		}
	}

	switch strings.ToLower(strings.TrimSpace(in.DisplayLanguage)) {
	case "en":
		out.DisplayLanguage = "en"
	default:
		out.DisplayLanguage = "system"
	}
	switch strings.TrimSpace(in.DateFormat) {
	case "YYYY/MM/DD", "DD/MM/YYYY", "MM/DD/YYYY", "YYYY-MM-DD":
		out.DateFormat = strings.TrimSpace(in.DateFormat)
	default:
		out.DateFormat = "system"
	}
	switch strings.TrimSpace(in.TimeFormat) {
	case "24h", "12h":
		out.TimeFormat = strings.TrimSpace(in.TimeFormat)
	default:
		out.TimeFormat = "system"
	}
	switch strings.ToLower(strings.TrimSpace(in.MainMenuStyle)) {
	case "compact":
		out.MainMenuStyle = "compact"
	default:
		out.MainMenuStyle = "fullscreen"
	}
	switch strings.ToLower(strings.TrimSpace(in.DesktopIconSize)) {
	case "small":
		out.DesktopIconSize = "small"
	default:
		out.DesktopIconSize = "normal"
	}
	color := strings.TrimSpace(in.IconTextColor)
	if len(color) == 7 && color[0] == '#' {
		out.IconTextColor = strings.ToLower(color)
	}
	out.CustomBackground = in.CustomBackground
	switch strings.ToLower(strings.TrimSpace(in.BackgroundPreset)) {
	case "ocean", "aurora", "slate", "sunset", "custom":
		out.BackgroundPreset = strings.ToLower(strings.TrimSpace(in.BackgroundPreset))
	default:
		out.BackgroundPreset = "default"
	}
	switch strings.ToLower(strings.TrimSpace(in.BackgroundFit)) {
	case "fit", "stretch", "center", "tile":
		out.BackgroundFit = strings.ToLower(strings.TrimSpace(in.BackgroundFit))
	default:
		out.BackgroundFit = "fill"
	}
	bgData := strings.TrimSpace(in.BackgroundImageData)
	if strings.HasPrefix(bgData, "data:image/") && len(bgData) <= maxBgImageDataLength {
		out.BackgroundImageData = bgData
	}

	if in.EmailAccounts != nil {
		accts := make([]PersonalEmailAccount, 0, len(in.EmailAccounts))
		for _, a := range in.EmailAccounts {
			email := strings.TrimSpace(a.Email)
			if email == "" || len(accts) >= 10 {
				continue
			}
			port := a.SMTPPort
			if port <= 0 || port > 65535 {
				port = 587
			}
			id := strings.TrimSpace(a.ID)
			if id == "" {
				id = email
			}
			accts = append(accts, PersonalEmailAccount{
				ID:         id,
				Email:      email,
				SenderName: strings.TrimSpace(a.SenderName),
				Provider:   strings.TrimSpace(a.Provider),
				SMTPHost:   strings.TrimSpace(a.SMTPHost),
				SMTPPort:   port,
				UseTLS:     a.UseTLS,
			})
		}
		out.EmailAccounts = accts
	}

	out.ResumePreviousSession = in.ResumePreviousSession
	// Preserve sensible defaults when upgrading legacy prefs that lacked TaskbarInstantPreview/DesktopKeyboardShortcuts.
	out.TaskbarInstantPreview = in.TaskbarInstantPreview || (!in.CustomBackground && in.DisplayLanguage == "" && in.MainMenuStyle == "")
	out.DesktopKeyboardShortcuts = in.DesktopKeyboardShortcuts || (!in.CustomBackground && in.DisplayLanguage == "" && in.MainMenuStyle == "")
	out.DisableAccessibility = in.DisableAccessibility
	out.BrowserNotifications = in.BrowserNotifications
	if len(in.AppOpenModes) > 0 {
		modes := make(map[string]string, len(in.AppOpenModes))
		for k, v := range in.AppOpenModes {
			k = strings.TrimSpace(k)
			if !validDynamicShortcutRe.MatchString(k) {
				continue
			}
			if v == "window" || v == "new_tab" {
				modes[k] = v
			}
		}
		if len(modes) > 0 {
			out.AppOpenModes = modes
		}
	}

	return out
}

func cloneUserPreferences(in UserPreferences) UserPreferences {
	cp := in
	cp.EnabledWidgets = make(map[string]bool, len(in.EnabledWidgets))
	for k, v := range in.EnabledWidgets {
		cp.EnabledWidgets[k] = v
	}
	if len(in.WidgetOrder) > 0 {
		cp.WidgetOrder = make([]string, len(in.WidgetOrder))
		copy(cp.WidgetOrder, in.WidgetOrder)
	}
	if in.DesktopShortcuts != nil {
		cp.DesktopShortcuts = make([]DesktopShortcut, len(in.DesktopShortcuts))
		copy(cp.DesktopShortcuts, in.DesktopShortcuts)
	}
	if in.EmailAccounts != nil {
		cp.EmailAccounts = make([]PersonalEmailAccount, len(in.EmailAccounts))
		copy(cp.EmailAccounts, in.EmailAccounts)
	} else {
		cp.EmailAccounts = []PersonalEmailAccount{}
	}
	if len(in.AppOpenModes) > 0 {
		cp.AppOpenModes = make(map[string]string, len(in.AppOpenModes))
		for k, v := range in.AppOpenModes {
			cp.AppOpenModes[k] = v
		}
	}
	return cp
}

// GetUserPreferences returns the sanitized customization settings for username.
func (m *Manager) GetUserPreferences(username string) UserPreferences {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pref, ok := m.userPrefs[strings.TrimSpace(username)]; ok {
		return cloneUserPreferences(sanitizeUserPreferences(pref))
	}
	return DefaultUserPreferences()
}

// ValidateUserPreferences verifies user-supplied preference fields such as configured email accounts.
func ValidateUserPreferences(in UserPreferences) error {
	for _, a := range in.EmailAccounts {
		norm, err := ValidateEmail(a.Email)
		if err != nil {
			return err
		}
		if norm == "" {
			return errors.New("email address is required for personal email accounts")
		}
	}
	return nil
}

// UpdateUserPreferences validates and atomically persists username's customization settings into vault.luks.
func (m *Manager) UpdateUserPreferences(username string, prefs UserPreferences) (UserPreferences, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return UserPreferences{}, errors.New("username is required")
	}
	if err := ValidateUserPreferences(prefs); err != nil {
		return UserPreferences{}, err
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return UserPreferences{}, errors.New("system is locked")
	}
	allPrefs := make(map[string]UserPreferences, len(m.userPrefs)+1)
	for k, v := range m.userPrefs {
		allPrefs[k] = cloneUserPreferences(v)
	}
	sanitized := sanitizeUserPreferences(prefs)
	allPrefs[username] = sanitized
	hook := m.vaultWriteHook
	m.mu.Unlock()

	data, err := json.MarshalIndent(allPrefs, "", "  ")
	if err != nil {
		return UserPreferences{}, err
	}

	if hook != nil {
		if err := hook(userPrefsVaultFile, data); err != nil {
			return UserPreferences{}, err
		}
	} else if err := m.WriteVaultFile(userPrefsVaultFile, data); err != nil {
		return UserPreferences{}, err
	}

	m.mu.Lock()
	m.userPrefs = allPrefs
	m.mu.Unlock()

	return cloneUserPreferences(sanitized), nil
}

func loadUserPrefsFromVaultRO(md0Dir, vaultDir, passphrase string) map[string]UserPreferences {
	data, err := readVaultBytesRO(md0Dir, vaultDir, passphrase, userPrefsVaultFile)
	if err != nil {
		return make(map[string]UserPreferences)
	}
	return parseUserPrefsBytes(data)
}

func parseUserPrefsBytes(data []byte) map[string]UserPreferences {
	if len(data) == 0 {
		return make(map[string]UserPreferences)
	}
	var loaded map[string]UserPreferences
	if err := json.Unmarshal(data, &loaded); err != nil || loaded == nil {
		return make(map[string]UserPreferences)
	}
	for user, pref := range loaded {
		loaded[user] = sanitizeUserPreferences(pref)
	}
	return loaded
}

