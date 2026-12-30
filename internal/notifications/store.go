// SPDX-License-Identifier: GPL-3.0-or-later

package notifications

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	vaultFile      = "notifications.json"
	maxStoredItems = 500
)

// VaultIO abstracts encrypted reading and writing inside vault.luks config-enc/.
type VaultIO interface {
	ReadVaultFile(relPath string) ([]byte, error)
	WriteVaultFile(relPath string, data []byte) error
}

// Notification represents one persisted administrative system event.
type Notification struct {
	ID            string            `json:"id"`
	Category      string            `json:"category"`
	GroupKey      string            `json:"group_key"`
	EventKey      string            `json:"event_key,omitempty"`
	Severity      string            `json:"severity"` // "info" | "warning" | "error"
	Title         string            `json:"title"`
	Message       string            `json:"message"`
	Details       string            `json:"details,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	ActionApp     string            `json:"action_app,omitempty"`
	ActionSection string            `json:"action_section,omitempty"`
	CreatedAt     string            `json:"created_at"`
	Read          bool              `json:"read"`
}

// Store persists centralized admin notifications in vault.luks and notifies listeners on change.
type Store struct {
	mu       sync.Mutex
	vault    VaultIO
	onChange func()
	items    []Notification
	settings *NotificationSettings

	persistMu      sync.Mutex
	lastPersistDur time.Duration
	pendingSnap    []Notification
	hasPending     bool
	flushRunning   bool
	coalesceDelay  time.Duration
}

// NewStore creates a centralized Notification Store backed by vault.
func NewStore(vault VaultIO, onChange func()) *Store {
	return &Store{
		vault:         vault,
		onChange:      onChange,
		items:         []Notification{},
		coalesceDelay: 1500 * time.Millisecond,
	}
}

// LoadFromVault loads existing notifications once Stage 2 unlocks vault.luks.
func (s *Store) LoadFromVault() error {
	if s.vault == nil {
		return nil
	}
	data, err := s.vault.ReadVaultFile(vaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var list []Notification
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	s.mu.Lock()
	if list == nil {
		list = []Notification{}
	}
	if len(list) > maxStoredItems {
		list = list[:maxStoredItems]
	}
	s.items = list
	s.mu.Unlock()
	_ = s.loadSettingsFromVault()
	return nil
}

// Add records a new notification, persists it into vault.luks, and fires onChange.
func (s *Store) Add(category, groupKey, severity, title, message, details, actionApp, actionSection string) Notification {
	return s.AddWithMeta(category, groupKey, severity, title, message, details, actionApp, actionSection, nil)
}

// AddWithMeta records a new notification with structured metadata, applying event overrides and external dispatch.
func (s *Store) AddWithMeta(category, groupKey, severity, title, message, details, actionApp, actionSection string, meta map[string]string) Notification {
	switch severity {
	case "warning", "error", "info":
	default:
		severity = "info"
	}
	if category == "" {
		category = "System Event"
	}
	if groupKey == "" {
		groupKey = category
	}
	eventKey := groupKey

	s.mu.Lock()
	var override *EventOverride
	var vars map[string]string
	if s.settings != nil {
		if ov, ok := s.settings.EventOverrides[eventKey]; ok {
			cp := ov
			override = &cp
		}
		vars = s.settings.Variables
	}
	s.mu.Unlock()

	if override != nil {
		if override.Level == "disabled" {
			return Notification{}
		}
		switch override.Level {
		case "critical":
			severity = "error"
		case "warning":
			severity = "warning"
		case "info":
			severity = "info"
		}
		if strings.TrimSpace(override.MessageTemplate) != "" {
			msg := override.MessageTemplate
			msg = strings.ReplaceAll(msg, "{{title}}", title)
			msg = strings.ReplaceAll(msg, "{{message}}", message)
			msg = strings.ReplaceAll(msg, "{{category}}", category)
			for k, v := range vars {
				msg = strings.ReplaceAll(msg, "{{"+k+"}}", v)
			}
			message = msg
		}
	}

	item := Notification{
		ID:            newNotificationID(),
		Category:      category,
		GroupKey:      groupKey,
		EventKey:      eventKey,
		Severity:      severity,
		Title:         title,
		Message:       message,
		Details:       details,
		Metadata:      meta,
		ActionApp:     actionApp,
		ActionSection: actionSection,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Read:          false,
	}

	levelLabel := severity
	if levelLabel == "error" {
		levelLabel = "critical"
	}

	if meta != nil && meta["notify_desktop"] == "false" {
		if meta["notify_email"] == "true" {
			go s.dispatchExternal(item, levelLabel)
		}
		return item
	}

	s.mu.Lock()
	s.items = append([]Notification{item}, s.items...)
	if len(s.items) > maxStoredItems {
		s.items = s.items[:maxStoredItems]
	}
	snapshot := make([]Notification, len(s.items))
	copy(snapshot, s.items)
	hook := s.onChange
	s.mu.Unlock()

	s.persist(snapshot)
	if hook != nil {
		hook()
	}
	go s.dispatchExternal(item, levelLabel)
	return item
}

// DeleteByIDs removes notifications with matching IDs and persists the remaining list.
func (s *Store) DeleteByIDs(ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			idSet[trimmed] = true
		}
	}
	s.mu.Lock()
	kept := make([]Notification, 0, len(s.items))
	deleted := 0
	for _, item := range s.items {
		if idSet[item.ID] {
			deleted++
			continue
		}
		kept = append(kept, item)
	}
	if deleted == 0 {
		s.mu.Unlock()
		return 0, nil
	}
	s.items = kept
	snapshot := make([]Notification, len(s.items))
	copy(snapshot, s.items)
	hook := s.onChange
	s.mu.Unlock()

	if err := s.persistSync(snapshot); err != nil {
		return 0, err
	}
	if hook != nil {
		hook()
	}
	return deleted, nil
}

// TestEmail sends a test email using saved or supplied SMTP settings.
func (s *Store) TestEmail(draft *EmailSettings, toEmail string) error {
	s.mu.Lock()
	cfg := DefaultNotificationSettings().Email
	if s.settings != nil {
		cfg = s.settings.Email
	}
	s.mu.Unlock()

	if draft != nil {
		if draft.Password == "" && draft.PasswordSet {
			draft.Password = cfg.Password
		}
		cfg = *draft
	}
	toEmail = strings.TrimSpace(toEmail)
	if toEmail == "" && len(cfg.Recipients) > 0 {
		toEmail = cfg.Recipients[0].Email
	}
	if toEmail == "" {
		return errors.New("target recipient email is required")
	}
	return SendEmail(cfg, []string{toEmail}, "Test Notification", "This is a test notification from PUQ-NAS.")
}

// TestWebhook sends a sample payload to a saved or draft webhook configuration.
func (s *Store) TestWebhook(draft *WebhookConfig, webhookID string) (int, error) {
	s.mu.Lock()
	var saved WebhookConfig
	var found bool
	if s.settings != nil {
		for _, wh := range s.settings.Webhooks {
			if wh.ID == webhookID {
				saved = wh
				found = true
				break
			}
		}
	}
	s.mu.Unlock()

	var target WebhookConfig
	if draft != nil {
		target = *draft
		if target.Secret == "" && target.SecretSet && found {
			target.Secret = saved.Secret
		}
	} else if found {
		target = saved
	} else {
		return 0, errors.New("webhook configuration not found")
	}

	sample := Notification{
		ID:        "n-test",
		Category:  "System Event",
		EventKey:  "test_notification",
		Severity:  "info",
		Title:     "Test Webhook Notification",
		Message:   "This is a test notification from PUQ-NAS Control Panel -> Notification.",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	return SendWebhook(target, "", sample, "info")
}

// Unused slices import guard if needed.
var _ = slices.Contains[[]string, string]

// List returns a copy of all stored notifications ordered newest first.
func (s *Store) List() []Notification {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Notification, len(s.items))
	copy(out, s.items)
	return out
}

// MarkAllRead marks every current notification as read and persists the update.
func (s *Store) MarkAllRead() error {
	s.mu.Lock()
	changed := false
	for i := range s.items {
		if !s.items[i].Read {
			s.items[i].Read = true
			changed = true
		}
	}
	if !changed {
		s.mu.Unlock()
		return nil
	}
	snapshot := make([]Notification, len(s.items))
	copy(snapshot, s.items)
	hook := s.onChange
	s.mu.Unlock()

	if err := s.persistSync(snapshot); err != nil {
		return err
	}
	if hook != nil {
		hook()
	}
	return nil
}

// ClearAll removes all stored notifications and persists the empty list.
func (s *Store) ClearAll() error {
	s.mu.Lock()
	s.items = []Notification{}
	hook := s.onChange
	s.mu.Unlock()

	if err := s.persistSync([]Notification{}); err != nil {
		return err
	}
	if hook != nil {
		hook()
	}
	return nil
}

// Flush immediately persists any pending coalesced notification snapshot to vault.luks.
func (s *Store) Flush() error {
	s.persistMu.Lock()
	if !s.hasPending {
		s.persistMu.Unlock()
		return nil
	}
	snap := s.pendingSnap
	s.pendingSnap = nil
	s.hasPending = false
	s.persistMu.Unlock()
	return s.persistErr(snap)
}

func (s *Store) persistSync(snapshot []Notification) error {
	s.persistMu.Lock()
	s.pendingSnap = nil
	s.hasPending = false
	s.persistMu.Unlock()
	return s.persistErr(snapshot)
}

func (s *Store) persist(snapshot []Notification) {
	if s.vault == nil {
		return
	}
	s.persistMu.Lock()
	if !s.flushRunning && s.lastPersistDur < 20*time.Millisecond {
		s.persistMu.Unlock()
		start := time.Now()
		_ = s.persistErr(snapshot)
		dur := time.Since(start)
		s.persistMu.Lock()
		s.lastPersistDur = dur
		s.persistMu.Unlock()
		return
	}
	s.pendingSnap = snapshot
	s.hasPending = true
	if s.flushRunning {
		s.persistMu.Unlock()
		return
	}
	s.flushRunning = true
	delay := s.coalesceDelay
	if delay <= 0 {
		delay = 1500 * time.Millisecond
	}
	s.persistMu.Unlock()

	go func() {
		for {
			time.Sleep(delay)
			s.persistMu.Lock()
			if !s.hasPending {
				s.flushRunning = false
				s.persistMu.Unlock()
				return
			}
			snap := s.pendingSnap
			s.pendingSnap = nil
			s.hasPending = false
			s.persistMu.Unlock()

			start := time.Now()
			_ = s.persistErr(snap)
			dur := time.Since(start)

			s.persistMu.Lock()
			s.lastPersistDur = dur
			if !s.hasPending {
				s.flushRunning = false
				s.persistMu.Unlock()
				return
			}
			s.persistMu.Unlock()
		}
	}()
}

func (s *Store) persistErr(snapshot []Notification) error {
	if s.vault == nil {
		return nil
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	return s.vault.WriteVaultFile(vaultFile, data)
}

func newNotificationID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return "n-" + hex.EncodeToString(buf)
}
