// SPDX-License-Identifier: GPL-3.0-or-later

package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

const settingsVaultFile = "notification-settings.json"

// EventCatalogItem defines one built-in system or platform event for Notification -> Events and Rules.
type EventCatalogItem struct {
	Key             string `json:"key"`
	Category        string `json:"category"`
	Title           string `json:"title"`
	DefaultLevel    string `json:"default_level"` // "info" | "warning" | "critical"
	DefaultTemplate string `json:"default_template"`
}

// EventOverride stores admin customization for a single catalog event.
type EventOverride struct {
	Level           string `json:"level"` // "info" | "warning" | "critical" | "disabled"
	MessageTemplate string `json:"message_template,omitempty"`
}

// NotificationRule defines which events or severity levels route to bound delivery channels.
type NotificationRule struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	IsDefault bool     `json:"is_default"`
	Levels    []string `json:"levels"`
	EventKeys []string `json:"event_keys,omitempty"`
}

// EmailRecipientProfile maps a recipient address to a notification rule.
type EmailRecipientProfile struct {
	ID      string `json:"id"`
	Email   string `json:"email"`
	RuleID  string `json:"rule_id"`
	Enabled bool   `json:"enabled"`
}

// EmailSettings holds SMTP sender configuration and recipient profiles.
type EmailSettings struct {
	SenderEnabled    bool                    `json:"sender_enabled"`
	SMTPServer       string                  `json:"smtp_server"`
	SMTPPort         int                     `json:"smtp_port"`
	Encryption       string                  `json:"encryption"` // "none" | "starttls" | "ssl_tls"
	AuthEnabled      bool                    `json:"auth_enabled"`
	Username         string                  `json:"username"`
	Password         string                  `json:"password,omitempty"`
	PasswordSet      bool                    `json:"password_set"`
	SenderEmail      string                  `json:"sender_email"`
	SenderName       string                  `json:"sender_name"`
	Recipients       []EmailRecipientProfile `json:"recipients"`
	SubjectPrefix    string                  `json:"subject_prefix"`
	SendWelcomeEmail bool                    `json:"send_welcome_email"`
}

// WebhookConfig holds HTTP/HTTPS webhook delivery configuration.
type WebhookConfig struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	Method          string            `json:"method"` // "POST" | "PUT"
	ContentType     string            `json:"content_type"`
	Headers         map[string]string `json:"headers,omitempty"`
	Secret          string            `json:"secret,omitempty"`
	SecretSet       bool              `json:"secret_set"`
	PayloadTemplate string            `json:"payload_template"`
	RuleID          string            `json:"rule_id"`
	Enabled         bool              `json:"enabled"`
}

// NotificationSettings persists Control Panel -> Notification configuration in vault.luks.
type NotificationSettings struct {
	Rules          []NotificationRule       `json:"rules"`
	EventOverrides map[string]EventOverride `json:"event_overrides"`
	Variables      map[string]string        `json:"variables"`
	Email          EmailSettings            `json:"email"`
	Webhooks       []WebhookConfig          `json:"webhooks"`
}

// DefaultEventCatalog returns the Clean-Room PUQ-NAS event catalog covering storage, system, security, and platform events.
func DefaultEventCatalog() []EventCatalogItem {
	return []EventCatalogItem{
		// Storage
		{Key: "pool_degraded", Category: "Storage", Title: "Storage pool has degraded", DefaultLevel: "critical", DefaultTemplate: "Storage pool {{title}} on {{hostname}} is degraded: {{message}}"},
		{Key: "pool_crashed", Category: "Storage", Title: "Storage pool has crashed or become unavailable", DefaultLevel: "critical", DefaultTemplate: "Storage pool error on {{hostname}}: {{message}}"},
		{Key: "pool_repair", Category: "Storage", Title: "Storage pool repair status changed", DefaultLevel: "info", DefaultTemplate: "Storage pool repair update on {{hostname}}: {{message}}"},
		{Key: "volume_readonly", Category: "Storage", Title: "Volume has become read-only", DefaultLevel: "critical", DefaultTemplate: "Volume switched to read-only on {{hostname}}: {{message}}"},
		{Key: "volume_low_space", Category: "Storage", Title: "Volume free space is running low", DefaultLevel: "warning", DefaultTemplate: "Low available space on {{hostname}}: {{message}}"},
		{Key: "scrub_completed", Category: "Storage", Title: "Data scrubbing completed", DefaultLevel: "info", DefaultTemplate: "Data scrubbing finished on {{hostname}}: {{message}}"},
		{Key: "drive_smart_error", Category: "Storage", Title: "S.M.A.R.T. health error or bad sectors detected", DefaultLevel: "critical", DefaultTemplate: "Drive health alert on {{hostname}}: {{message}}"},
		{Key: "drive_io_error", Category: "Storage", Title: "Drive I/O read/write error occurred", DefaultLevel: "warning", DefaultTemplate: "Drive I/O error on {{hostname}}: {{message}}"},
		{Key: "drive_overheat", Category: "Storage", Title: "Drive temperature exceeded threshold", DefaultLevel: "critical", DefaultTemplate: "Drive overheating on {{hostname}}: {{message}}"},
		{Key: "secure_erase_completed", Category: "Storage", Title: "Secure Erase completed", DefaultLevel: "info", DefaultTemplate: "Secure Erase finished on {{hostname}}: {{message}}"},
		{Key: "cache_degraded", Category: "Storage", Title: "SSD cache degraded or failed", DefaultLevel: "critical", DefaultTemplate: "SSD cache alert on {{hostname}}: {{message}}"},
		{Key: "hot_spare_replaced", Category: "Storage", Title: "Hot Spare automatically replaced degraded drive", DefaultLevel: "info", DefaultTemplate: "Hot Spare replacement on {{hostname}}: {{message}}"},
		{Key: "hot_spare_failed", Category: "Storage", Title: "Hot Spare replacement failed", DefaultLevel: "critical", DefaultTemplate: "Hot Spare replacement failed on {{hostname}}: {{message}}"},

		// External Storage
		{Key: "external_mounted", Category: "External Storage", Title: "External USB storage device connected", DefaultLevel: "info", DefaultTemplate: "External device connected on {{hostname}}: {{message}}"},
		{Key: "external_improper_eject", Category: "External Storage", Title: "External device was disconnected improperly", DefaultLevel: "warning", DefaultTemplate: "External device removed without ejecting on {{hostname}}: {{message}}"},
		{Key: "external_readonly", Category: "External Storage", Title: "External device filesystem became read-only", DefaultLevel: "critical", DefaultTemplate: "External device read-only on {{hostname}}: {{message}}"},

		// System
		{Key: "system-unlock", Category: "System", Title: "System vault unlocked", DefaultLevel: "info", DefaultTemplate: "System vault unlocked on {{hostname}}: {{message}}"},
		{Key: "system_partition_degraded", Category: "System", Title: "System partition (md0/md1) degraded", DefaultLevel: "critical", DefaultTemplate: "System RAID partition degraded on {{hostname}}: {{message}}"},
		{Key: "improper_shutdown", Category: "System", Title: "System suffered improper shutdown", DefaultLevel: "warning", DefaultTemplate: "Improper shutdown detected on {{hostname}}: {{message}}"},
		{Key: "fan_stopped", Category: "System", Title: "Cooling fan stopped rotating", DefaultLevel: "critical", DefaultTemplate: "Fan stopped on {{hostname}}: {{message}}"},
		{Key: "thermal_shutdown", Category: "System", Title: "System overheating warning or thermal shutdown", DefaultLevel: "critical", DefaultTemplate: "Thermal alert on {{hostname}}: {{message}}"},
		{Key: "ecc_memory_error", Category: "System", Title: "Memory ECC / CECC hardware error detected", DefaultLevel: "warning", DefaultTemplate: "Memory hardware alert on {{hostname}}: {{message}}"},
		{Key: "ip_conflict", Category: "System", Title: "Network IP address conflict detected", DefaultLevel: "warning", DefaultTemplate: "IP conflict on {{hostname}}: {{message}}"},
		{Key: "ntp_sync_failed", Category: "System", Title: "NTP time synchronization failed", DefaultLevel: "warning", DefaultTemplate: "NTP sync failure on {{hostname}}: {{message}}"},
		{Key: "update_available", Category: "System", Title: "PUQ-NAS OS update or A/B slot change", DefaultLevel: "info", DefaultTemplate: "System update notice on {{hostname}}: {{message}}"},
		{Key: "scheduled_task_failed", Category: "System", Title: "Scheduled task failed or was skipped", DefaultLevel: "warning", DefaultTemplate: "Task Scheduler notice on {{hostname}}: {{message}}"},

		// Security
		{Key: "ip_auto_blocked", Category: "Security", Title: "IP address blocked by Auto Block", DefaultLevel: "warning", DefaultTemplate: "Security Auto Block on {{hostname}}: {{message}}"},
		{Key: "firewall_blocked", Category: "Security", Title: "Firewall blocked suspicious connection", DefaultLevel: "info", DefaultTemplate: "Firewall notice on {{hostname}}: {{message}}"},
		{Key: "cert_expiring", Category: "Security", Title: "TLS certificate expiring or renewed", DefaultLevel: "warning", DefaultTemplate: "Certificate notice on {{hostname}}: {{message}}"},
		{Key: "password_expired", Category: "Security", Title: "Account password expired or reset", DefaultLevel: "info", DefaultTemplate: "Account notice on {{hostname}}: {{message}}"},

		// Log Center & App Center
		{Key: "log_center_error", Category: "Log Center", Title: "Cannot enable Log Center service", DefaultLevel: "critical", DefaultTemplate: "Log Center error on {{hostname}}: {{message}}"},
		{Key: "app_update_available", Category: "App Center", Title: "PUQ Apps updates available", DefaultLevel: "info", DefaultTemplate: "App Center update on {{hostname}}: {{message}}"},

		// Performance Event
		{Key: "perf_cpu_threshold", Category: "Performance Event", Title: "CPU utilization or load average exceeded threshold", DefaultLevel: "critical", DefaultTemplate: "CPU alarm on {{hostname}}: {{message}}"},
		{Key: "perf_memory_threshold", Category: "Performance Event", Title: "Memory utilization exceeded threshold", DefaultLevel: "critical", DefaultTemplate: "Memory alarm on {{hostname}}: {{message}}"},
		{Key: "perf_disk_threshold", Category: "Performance Event", Title: "Drive I/O utilization or latency exceeded threshold", DefaultLevel: "critical", DefaultTemplate: "Disk performance alarm on {{hostname}}: {{message}}"},

		// Power System
		{Key: "ups_battery", Category: "Power System", Title: "UPS entered battery mode or low battery", DefaultLevel: "warning", DefaultTemplate: "UPS power alert on {{hostname}}: {{message}}"},
		{Key: "ups_ac_restored", Category: "Power System", Title: "UPS connected or returned to AC mode", DefaultLevel: "info", DefaultTemplate: "UPS status on {{hostname}}: {{message}}"},
	}
}

// DefaultNotificationSettings returns initial Clean-Room notification rules, SMTP, and webhook settings.
func DefaultNotificationSettings() NotificationSettings {
	return NotificationSettings{
		Rules: []NotificationRule{
			{ID: "rule-all", Name: "All", IsDefault: true, Levels: []string{"info", "warning", "critical"}},
			{ID: "rule-warning", Name: "Warning", IsDefault: true, Levels: []string{"warning", "critical"}},
			{ID: "rule-critical", Name: "Critical", IsDefault: true, Levels: []string{"critical"}},
		},
		EventOverrides: map[string]EventOverride{},
		Variables: map[string]string{
			"site": "PUQ-NAS",
		},
		Email: EmailSettings{
			SenderEnabled:    false,
			SMTPServer:       "",
			SMTPPort:         587,
			Encryption:       "starttls",
			AuthEnabled:      true,
			Username:         "",
			SenderEmail:      "",
			SenderName:       "PUQ-NAS",
			Recipients:       []EmailRecipientProfile{},
			SubjectPrefix:    "[PUQ-NAS]",
			SendWelcomeEmail: false,
		},
		Webhooks: []WebhookConfig{},
	}
}

func normalizeNotificationSettings(in, existing NotificationSettings) (NotificationSettings, error) {
	def := DefaultNotificationSettings()
	out := in

	if out.EventOverrides == nil {
		out.EventOverrides = map[string]EventOverride{}
	}
	if out.Variables == nil {
		out.Variables = map[string]string{}
	}

	// Preserve immutable default rules and normalize custom rules.
	byID := make(map[string]NotificationRule, len(out.Rules))
	var customRules []NotificationRule
	for _, r := range out.Rules {
		if r.ID == "rule-all" || r.ID == "rule-warning" || r.ID == "rule-critical" {
			byID[r.ID] = r
			continue
		}
		if strings.TrimSpace(r.Name) == "" {
			return out, errors.New("custom notification rule name is required")
		}
		if strings.TrimSpace(r.ID) == "" {
			r.ID = "rule-" + newNotificationID()[2:]
		}
		r.IsDefault = false
		if len(r.Levels) == 0 && len(r.EventKeys) == 0 {
			r.Levels = []string{"warning", "critical"}
		}
		customRules = append(customRules, r)
	}
	out.Rules = append(append([]NotificationRule(nil), def.Rules...), customRules...)

	for k, ov := range out.EventOverrides {
		lvl := strings.ToLower(strings.TrimSpace(ov.Level))
		if !slices.Contains([]string{"info", "warning", "critical", "disabled"}, lvl) {
			return out, fmt.Errorf("invalid event level %q for %s", ov.Level, k)
		}
		ov.Level = lvl
		out.EventOverrides[k] = ov
	}

	if out.Email.SMTPPort <= 0 {
		out.Email.SMTPPort = 587
	}
	if out.Email.Encryption == "" {
		out.Email.Encryption = "starttls"
	}
	if !slices.Contains([]string{"none", "starttls", "ssl_tls"}, out.Email.Encryption) {
		return out, fmt.Errorf("invalid SMTP encryption %q", out.Email.Encryption)
	}
	if out.Email.SubjectPrefix == "" {
		out.Email.SubjectPrefix = "[PUQ-NAS]"
	}
	if out.Email.SenderName == "" {
		out.Email.SenderName = "PUQ-NAS"
	}
	if out.Email.Password == "" && out.Email.PasswordSet {
		out.Email.Password = existing.Email.Password
	}
	out.Email.PasswordSet = out.Email.Password != ""
	if out.Email.Recipients == nil {
		out.Email.Recipients = []EmailRecipientProfile{}
	}
	for i := range out.Rules {
		if out.Rules[i].Levels == nil {
			out.Rules[i].Levels = []string{}
		}
	}
	for i := range out.Email.Recipients {
		if strings.TrimSpace(out.Email.Recipients[i].ID) == "" {
			out.Email.Recipients[i].ID = "rcpt-" + newNotificationID()[2:]
		}
		if strings.TrimSpace(out.Email.Recipients[i].RuleID) == "" {
			out.Email.Recipients[i].RuleID = "rule-warning"
		}
	}

	if out.Webhooks == nil {
		out.Webhooks = []WebhookConfig{}
	}
	existingSecrets := make(map[string]string, len(existing.Webhooks))
	for _, wh := range existing.Webhooks {
		existingSecrets[wh.ID] = wh.Secret
	}
	for i := range out.Webhooks {
		wh := &out.Webhooks[i]
		if strings.TrimSpace(wh.ID) == "" {
			wh.ID = "wh-" + newNotificationID()[2:]
		}
		if strings.TrimSpace(wh.Name) == "" {
			return out, errors.New("webhook name is required")
		}
		if err := ValidateWebhookURL(wh.URL); err != nil {
			return out, fmt.Errorf("webhook %q: %w", wh.Name, err)
		}
		if wh.Method == "" {
			wh.Method = "POST"
		}
		if wh.ContentType == "" {
			wh.ContentType = "application/json"
		}
		if wh.RuleID == "" {
			wh.RuleID = "rule-warning"
		}
		if wh.Secret == "" && wh.SecretSet {
			wh.Secret = existingSecrets[wh.ID]
		}
		wh.SecretSet = wh.Secret != ""
	}

	return out, nil
}

// Sanitize returns a copy of NotificationSettings with SMTP password and webhook secrets redacted.
func (s NotificationSettings) Sanitize() NotificationSettings {
	out := s
	if out.EventOverrides == nil {
		out.EventOverrides = map[string]EventOverride{}
	}
	if out.Variables == nil {
		out.Variables = map[string]string{}
	}
	out.Email.PasswordSet = out.Email.Password != ""
	out.Email.Password = ""
	out.Email.Recipients = make([]EmailRecipientProfile, len(s.Email.Recipients))
	copy(out.Email.Recipients, s.Email.Recipients)
	out.Rules = make([]NotificationRule, len(s.Rules))
	for i, r := range s.Rules {
		rc := r
		if r.Levels != nil {
			rc.Levels = append([]string(nil), r.Levels...)
		} else {
			rc.Levels = []string{}
		}
		if r.EventKeys != nil {
			rc.EventKeys = append([]string(nil), r.EventKeys...)
		}
		out.Rules[i] = rc
	}
	out.Webhooks = make([]WebhookConfig, len(s.Webhooks))
	for i, wh := range s.Webhooks {
		c := wh
		c.SecretSet = wh.Secret != ""
		c.Secret = ""
		out.Webhooks[i] = c
	}
	return out
}

// GetSettings returns a sanitized copy of the notification settings.
func (s *Store) GetSettings() NotificationSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		return DefaultNotificationSettings().Sanitize()
	}
	return s.settings.Sanitize()
}

// UpdateSettings validates and persists NotificationSettings into vault.luks.
func (s *Store) UpdateSettings(in NotificationSettings) (NotificationSettings, error) {
	s.mu.Lock()
	cur := DefaultNotificationSettings()
	if s.settings != nil {
		cur = *s.settings
	}
	s.mu.Unlock()

	norm, err := normalizeNotificationSettings(in, cur)
	if err != nil {
		return NotificationSettings{}, err
	}

	if s.vault != nil {
		data, mErr := json.MarshalIndent(norm, "", "  ")
		if mErr != nil {
			return NotificationSettings{}, mErr
		}
		if err := s.vault.WriteVaultFile(settingsVaultFile, append(data, '\n')); err != nil {
			return NotificationSettings{}, err
		}
	}

	s.mu.Lock()
	s.settings = &norm
	hook := s.onChange
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return norm.Sanitize(), nil
}

func (s *Store) loadSettingsFromVault() error {
	if s.vault == nil {
		return nil
	}
	data, err := s.vault.ReadVaultFile(settingsVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var cfg NotificationSettings
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	norm, err := normalizeNotificationSettings(cfg, DefaultNotificationSettings())
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings = &norm
	s.mu.Unlock()
	return nil
}

func ruleMatchesEvent(rule NotificationRule, eventKey, levelLabel string) bool {
	if len(rule.EventKeys) > 0 {
		if slices.Contains(rule.EventKeys, eventKey) {
			return true
		}
	}
	if len(rule.Levels) > 0 {
		return slices.Contains(rule.Levels, levelLabel)
	}
	return false
}
