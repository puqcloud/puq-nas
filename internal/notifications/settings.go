// SPDX-License-Identifier: GPL-3.0-or-later

package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/mail"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FieldValidationError represents a field-level validation failure mapped to HTTP 400.
type FieldValidationError struct {
	Field   string
	Message string
}

func (e *FieldValidationError) Error() string {
	return e.Message
}

// ErrorField returns the offending request field path.
func (e *FieldValidationError) ErrorField() string {
	return e.Field
}

func containsControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7F {
			return true
		}
	}
	return false
}

func stripControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7F {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func validateSingleLine(field, raw string, maxRunes int) (string, error) {
	if containsControlChars(raw) {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s must not contain control characters or newlines", field)}
	}
	trimmed := strings.TrimSpace(raw)
	if maxRunes > 0 && utf8.RuneCountInString(trimmed) > maxRunes {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s must be %d characters or fewer", field, maxRunes)}
	}
	return trimmed, nil
}

func validateHostnameOrIP(field, raw string, maxLen int) (string, error) {
	trimmed, err := validateSingleLine(field, raw, maxLen)
	if err != nil {
		return "", err
	}
	if trimmed == "" {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s is required", field)}
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s must not contain whitespace", field)}
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s must not start with '-'", field)}
	}
	bare := strings.Trim(trimmed, "[]")
	if ip := net.ParseIP(bare); ip != nil {
		return trimmed, nil
	}
	if strings.HasPrefix(trimmed, "[") || strings.Contains(trimmed, ":") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s is not a valid IP address or hostname", field)}
	}
	if len(trimmed) > 253 || strings.HasSuffix(trimmed, ".") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s is not a valid hostname", field)}
	}
	labels := strings.Split(trimmed, ".")
	allNumeric := len(labels) == 4
	for _, lbl := range labels {
		if lbl == "" || utf8.RuneCountInString(lbl) > 63 || strings.HasPrefix(lbl, "-") || strings.HasSuffix(lbl, "-") {
			return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s contains an invalid hostname label", field)}
		}
		for _, r := range lbl {
			if r < '0' || r > '9' {
				allNumeric = false
			}
			okASCII := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
			okIDN := r >= 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r))
			if !okASCII && !okIDN {
				return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s contains invalid hostname character %q", field, r)}
			}
		}
	}
	if allNumeric {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s is not a valid IPv4 address", field)}
	}
	return trimmed, nil
}

func validateDomainPart(domain string) bool {
	if domain == "" || len(domain) > 253 || strings.HasSuffix(domain, ".") || !strings.Contains(domain, ".") {
		return false
	}
	for _, lbl := range strings.Split(domain, ".") {
		if lbl == "" || utf8.RuneCountInString(lbl) > 63 || strings.HasPrefix(lbl, "-") || strings.HasSuffix(lbl, "-") {
			return false
		}
		for _, r := range lbl {
			okASCII := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
			okIDN := r >= 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r))
			if !okASCII && !okIDN {
				return false
			}
		}
	}
	return true
}

func validateSingleEmailToken(field, raw string) (string, error) {
	trimmed, err := validateSingleLine(field, raw, 254)
	if err != nil {
		return "", err
	}
	if trimmed == "" {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s is required", field)}
	}
	addrSpec := trimmed
	if parsed, pErr := mail.ParseAddress(trimmed); pErr == nil && parsed.Address != "" {
		addrSpec = parsed.Address
	} else if strings.ContainsAny(trimmed, "<>") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s is not a valid email address", field)}
	}
	if strings.ContainsAny(addrSpec, " \t\r\n<>") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s contains invalid characters", field)}
	}
	at := strings.LastIndex(addrSpec, "@")
	if at <= 0 || at >= len(addrSpec)-1 {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s must be a valid email address", field)}
	}
	local := addrSpec[:at]
	domain := addrSpec[at+1:]
	if len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s has an invalid local part", field)}
	}
	if !validateDomainPart(domain) {
		return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s has an invalid email domain", field)}
	}
	return trimmed, nil
}

// ExtractEnvelopeEmails extracts bare addr-spec addresses from a single or comma/semicolon-separated recipient string.
func ExtractEnvelopeEmails(raw string) []string {
	var out []string
	for _, chunk := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' }) {
		tok := strings.TrimSpace(chunk)
		if tok == "" {
			continue
		}
		if parsed, err := mail.ParseAddress(tok); err == nil && parsed.Address != "" {
			out = append(out, strings.TrimSpace(parsed.Address))
		} else {
			out = append(out, tok)
		}
	}
	return out
}

func validateEmailRecipientsField(field, raw string) (string, error) {
	trimmed, err := validateSingleLine(field, raw, 1024)
	if err != nil {
		return "", err
	}
	if trimmed == "" {
		return "", &FieldValidationError{Field: field, Message: "recipient email is required"}
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool { return r == ',' || r == ';' })
	if len(parts) == 0 {
		return "", &FieldValidationError{Field: field, Message: "recipient email is required"}
	}
	cleanParts := make([]string, 0, len(parts))
	for _, part := range parts {
		one, err := validateSingleEmailToken(field, part)
		if err != nil {
			return "", err
		}
		cleanParts = append(cleanParts, one)
	}
	return strings.Join(cleanParts, ", "), nil
}

func isValidHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		isTChar := strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))
		if !isAlphaNum && !isTChar {
			return false
		}
	}
	return true
}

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
		{Key: "fan_failsafe_triggered", Category: "System", Title: "Fan controller entered hardware Fail-Safe", DefaultLevel: "critical", DefaultTemplate: "Fan controller Fail-Safe triggered on {{hostname}}: {{message}}"},
		{Key: "sensor_temp_warning", Category: "System", Title: "Hardware temperature warning threshold exceeded", DefaultLevel: "warning", DefaultTemplate: "Temperature warning on {{hostname}}: {{message}}"},
		{Key: "sensor_temp_critical", Category: "System", Title: "Hardware temperature critical threshold exceeded", DefaultLevel: "critical", DefaultTemplate: "Critical temperature alert on {{hostname}}: {{message}}"},
		{Key: "sensor_temp_recovered", Category: "System", Title: "Hardware temperature returned to normal", DefaultLevel: "info", DefaultTemplate: "Temperature normalized on {{hostname}}: {{message}}"},
		{Key: "ipmi_sensor_alert", Category: "System", Title: "IPMI/BMC hardware sensor alert", DefaultLevel: "warning", DefaultTemplate: "IPMI sensor alert on {{hostname}}: {{message}}"},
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

func normalizeNotificationSettings(in, existing NotificationSettings, strict bool) (NotificationSettings, error) {
	def := DefaultNotificationSettings()
	out := in

	if out.EventOverrides == nil {
		out.EventOverrides = map[string]EventOverride{}
	}
	if out.Variables == nil {
		out.Variables = map[string]string{}
	}
	for vk, vv := range out.Variables {
		if containsControlChars(vk) || containsControlChars(vv) {
			if strict {
				return out, &FieldValidationError{Field: "variables", Message: "notification variables must not contain control characters"}
			}
			delete(out.Variables, vk)
			out.Variables[stripControlChars(vk)] = stripControlChars(vv)
		}
	}

	// Preserve immutable default rules and normalize custom rules.
	byID := make(map[string]NotificationRule, len(out.Rules))
	var customRules []NotificationRule
	for _, r := range out.Rules {
		if r.ID == "rule-all" || r.ID == "rule-warning" || r.ID == "rule-critical" {
			byID[r.ID] = r
			continue
		}
		if containsControlChars(r.Name) {
			if strict {
				return out, &FieldValidationError{Field: "rules", Message: "notification rule name must not contain control characters"}
			}
			r.Name = stripControlChars(r.Name)
		}
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" {
			return out, &FieldValidationError{Field: "rules", Message: "custom notification rule name is required"}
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
			return out, &FieldValidationError{Field: "event_overrides", Message: fmt.Sprintf("invalid event level %q for %s", ov.Level, k)}
		}
		ov.Level = lvl
		out.EventOverrides[k] = ov
	}

	if strict {
		if out.Email.SMTPPort < 1 || out.Email.SMTPPort > 65535 {
			return out, &FieldValidationError{Field: "email.smtp_port", Message: "SMTP port must be between 1 and 65535"}
		}
	} else if out.Email.SMTPPort < 1 || out.Email.SMTPPort > 65535 {
		log.Printf("[WARN] puqnas-notifications: migrating invalid persisted smtp_port %d to 587", out.Email.SMTPPort)
		out.Email.SMTPPort = 587
	}

	if containsControlChars(out.Email.Encryption) {
		if strict {
			return out, &FieldValidationError{Field: "email.encryption", Message: "SMTP encryption must not contain control characters"}
		}
		out.Email.Encryption = stripControlChars(out.Email.Encryption)
	}
	out.Email.Encryption = strings.TrimSpace(out.Email.Encryption)
	if out.Email.Encryption == "" {
		out.Email.Encryption = "starttls"
	}
	if !slices.Contains([]string{"none", "starttls", "ssl_tls"}, out.Email.Encryption) {
		if strict {
			return out, &FieldValidationError{Field: "email.encryption", Message: fmt.Sprintf("invalid SMTP encryption %q", out.Email.Encryption)}
		}
		out.Email.Encryption = "starttls"
	}

	if srv, err := validateSingleLine("email.smtp_server", out.Email.SMTPServer, 253); err != nil {
		if strict {
			return out, err
		}
		log.Printf("[WARN] puqnas-notifications: migrating invalid persisted smtp_server (%v)", err)
		out.Email.SMTPServer = stripControlChars(out.Email.SMTPServer)
	} else {
		out.Email.SMTPServer = srv
	}
	if out.Email.SMTPServer != "" {
		if srv, err := validateHostnameOrIP("email.smtp_server", out.Email.SMTPServer, 253); err != nil {
			if strict {
				return out, err
			}
			log.Printf("[WARN] puqnas-notifications: clearing invalid persisted smtp_server (%v)", err)
			out.Email.SMTPServer = ""
			out.Email.SenderEnabled = false
		} else {
			out.Email.SMTPServer = srv
		}
	} else if strict && out.Email.SenderEnabled {
		return out, &FieldValidationError{Field: "email.smtp_server", Message: "SMTP server is required when email sender is enabled"}
	}

	if se, err := validateSingleLine("email.sender_email", out.Email.SenderEmail, 254); err != nil {
		if strict {
			return out, err
		}
		log.Printf("[WARN] puqnas-notifications: clearing invalid persisted sender_email (%v)", err)
		out.Email.SenderEmail = ""
		out.Email.SenderEnabled = false
	} else {
		out.Email.SenderEmail = se
	}
	if out.Email.SenderEmail != "" {
		if se, err := validateSingleEmailToken("email.sender_email", out.Email.SenderEmail); err != nil {
			if strict {
				return out, err
			}
			log.Printf("[WARN] puqnas-notifications: clearing invalid persisted sender_email (%v)", err)
			out.Email.SenderEmail = ""
			out.Email.SenderEnabled = false
		} else {
			out.Email.SenderEmail = se
		}
	} else if strict && out.Email.SenderEnabled {
		return out, &FieldValidationError{Field: "email.sender_email", Message: "sender email is required when email sender is enabled"}
	}

	if sn, err := validateSingleLine("email.sender_name", out.Email.SenderName, 128); err != nil {
		if strict {
			return out, err
		}
		out.Email.SenderName = stripControlChars(out.Email.SenderName)
	} else {
		out.Email.SenderName = sn
	}
	if out.Email.SenderName == "" {
		out.Email.SenderName = "PUQ-NAS"
	}

	if sp, err := validateSingleLine("email.subject_prefix", out.Email.SubjectPrefix, 128); err != nil {
		if strict {
			return out, err
		}
		out.Email.SubjectPrefix = stripControlChars(out.Email.SubjectPrefix)
	} else {
		out.Email.SubjectPrefix = sp
	}
	if out.Email.SubjectPrefix == "" {
		out.Email.SubjectPrefix = "[PUQ-NAS]"
	}

	if un, err := validateSingleLine("email.username", out.Email.Username, 255); err != nil {
		if strict {
			return out, err
		}
		out.Email.Username = stripControlChars(out.Email.Username)
	} else {
		out.Email.Username = un
	}
	if containsControlChars(out.Email.Password) {
		if strict {
			return out, &FieldValidationError{Field: "email.password", Message: "SMTP password must not contain control characters"}
		}
		out.Email.Password = stripControlChars(out.Email.Password)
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
	validRecipients := make([]EmailRecipientProfile, 0, len(out.Email.Recipients))
	for i := range out.Email.Recipients {
		rcpt := out.Email.Recipients[i]
		if strings.TrimSpace(rcpt.ID) == "" {
			rcpt.ID = "rcpt-" + newNotificationID()[2:]
		}
		if strings.TrimSpace(rcpt.RuleID) == "" {
			rcpt.RuleID = "rule-warning"
		}
		if cleanedRcpt, err := validateEmailRecipientsField("email.recipients", rcpt.Email); err != nil {
			if strict {
				return out, err
			}
			log.Printf("[WARN] puqnas-notifications: skipping invalid persisted recipient %q (%v)", rcpt.Email, err)
			continue
		} else {
			rcpt.Email = cleanedRcpt
		}
		validRecipients = append(validRecipients, rcpt)
	}
	out.Email.Recipients = validRecipients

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
		if whName, err := validateSingleLine("webhooks.name", wh.Name, 128); err != nil {
			if strict {
				return out, err
			}
			wh.Name = stripControlChars(wh.Name)
		} else {
			wh.Name = whName
		}
		if wh.Name == "" {
			return out, &FieldValidationError{Field: "webhooks.name", Message: "webhook name is required"}
		}
		if err := ValidateWebhookURL(wh.URL); err != nil {
			if strict {
				return out, &FieldValidationError{Field: "webhooks.url", Message: fmt.Sprintf("webhook %q: %v", wh.Name, err)}
			}
			log.Printf("[WARN] puqnas-notifications: disabling invalid persisted webhook %q (%v)", wh.Name, err)
			wh.Enabled = false
		}
		if containsControlChars(wh.Method) {
			if strict {
				return out, &FieldValidationError{Field: "webhooks.method", Message: "webhook method must not contain control characters"}
			}
			wh.Method = stripControlChars(wh.Method)
		}
		wh.Method = strings.ToUpper(strings.TrimSpace(wh.Method))
		if wh.Method == "" {
			wh.Method = "POST"
		}
		if wh.Method != "POST" && wh.Method != "PUT" {
			if strict {
				return out, &FieldValidationError{Field: "webhooks.method", Message: fmt.Sprintf("webhook method %q must be POST or PUT", wh.Method)}
			}
			wh.Method = "POST"
		}
		if ct, err := validateSingleLine("webhooks.content_type", wh.ContentType, 128); err != nil {
			if strict {
				return out, err
			}
			wh.ContentType = "application/json"
		} else {
			wh.ContentType = ct
		}
		if wh.ContentType == "" {
			wh.ContentType = "application/json"
		}
		if len(wh.Headers) > 0 {
			normHeaders := make(map[string]string, len(wh.Headers))
			for hk, hv := range wh.Headers {
				if containsControlChars(hk) || containsControlChars(hv) {
					if strict {
						return out, &FieldValidationError{Field: "webhooks.headers", Message: "webhook headers must not contain control characters or CRLF"}
					}
					continue
				}
				kTrim := strings.TrimSpace(hk)
				if !isValidHTTPToken(kTrim) {
					if strict {
						return out, &FieldValidationError{Field: "webhooks.headers", Message: fmt.Sprintf("invalid HTTP header name %q", hk)}
					}
					continue
				}
				normHeaders[kTrim] = strings.TrimSpace(hv)
			}
			wh.Headers = normHeaders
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

	norm, err := normalizeNotificationSettings(in, cur, true)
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
	norm, err := normalizeNotificationSettings(cfg, DefaultNotificationSettings(), false)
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
