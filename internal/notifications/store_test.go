// SPDX-License-Identifier: GPL-3.0-or-later

package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memVault struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (v *memVault) ReadVaultFile(relPath string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	raw, ok := v.files[relPath]
	if !ok {
		return nil, os.ErrNotExist
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp, nil
}

func (v *memVault) WriteVaultFile(relPath string, data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	v.files[relPath] = cp
	return nil
}

func TestNotificationStoreLifecycle(t *testing.T) {
	vault := &memVault{files: make(map[string][]byte)}
	changes := 0
	store := NewStore(vault, func() { changes++ })

	if err := store.LoadFromVault(); err != nil {
		t.Fatalf("LoadFromVault on missing file should succeed: %v", err)
	}

	store.Add("Storage", "pool-create", "info", "Storage Pool created", "Created Storage Pool 1", "PUQ-HR1", "storage-manager", "storage")
	store.Add("System Event", "boot", "warning", "Improper shutdown", "System recovered cleanly", "", "", "")

	list := store.List()
	if len(list) != 2 || list[0].Title != "Improper shutdown" || list[0].Read {
		t.Fatalf("unexpected notification list: %+v", list)
	}
	if changes != 2 {
		t.Fatalf("expected 2 onChange calls, got %d", changes)
	}

	// Reload into a fresh Store instance from mock vault.
	reloaded := NewStore(vault, nil)
	if err := reloaded.LoadFromVault(); err != nil {
		t.Fatalf("LoadFromVault failed: %v", err)
	}
	if len(reloaded.List()) != 2 {
		t.Fatalf("expected 2 persisted notifications, got %d", len(reloaded.List()))
	}

	if err := store.MarkAllRead(); err != nil {
		t.Fatalf("MarkAllRead failed: %v", err)
	}
	for _, n := range store.List() {
		if !n.Read {
			t.Fatalf("expected all notifications marked read, got unread: %+v", n)
		}
	}

	if err := store.ClearAll(); err != nil {
		t.Fatalf("ClearAll failed: %v", err)
	}
	if len(store.List()) != 0 {
		t.Fatalf("expected 0 notifications after ClearAll, got %d", len(store.List()))
	}

	// Verify 500-item cap.
	for i := 0; i < 510; i++ {
		store.Add("System Event", "cap", "info", fmt.Sprintf("Event %d", i), "msg", "", "", "")
	}
	if len(store.List()) != maxStoredItems {
		t.Fatalf("expected cap of %d, got %d", maxStoredItems, len(store.List()))
	}

	// Verify DeleteByIDs.
	cur := store.List()
	delCount, err := store.DeleteByIDs([]string{cur[0].ID, cur[1].ID})
	if err != nil || delCount != 2 || len(store.List()) != maxStoredItems-2 {
		t.Fatalf("DeleteByIDs failed: del=%d err=%v len=%d", delCount, err, len(store.List()))
	}
}

func TestNotificationSettingsRulesEventsAndWebhook(t *testing.T) {
	vault := &memVault{files: make(map[string][]byte)}
	store := NewStore(vault, nil)

	var whMu sync.Mutex
	var gotSigs []string
	var gotBodies []string
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sig := r.Header.Get("X-PUQ-Signature-256")
		b, _ := io.ReadAll(r.Body)
		whMu.Lock()
		gotSigs = append(gotSigs, sig)
		gotBodies = append(gotBodies, string(b))
		whMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	cfg := DefaultNotificationSettings()
	cfg.Email.SenderEnabled = true
	cfg.Email.SMTPServer = "smtp.example.com"
	cfg.Email.SenderEmail = "nas@example.com"
	cfg.Email.Password = "super-secret"
	cfg.EventOverrides["suppressed_evt"] = EventOverride{Level: "disabled"}
	cfg.EventOverrides["upgraded_evt"] = EventOverride{Level: "critical", MessageTemplate: "ALERT: {{message}}"}
	SetAllowLoopbackWebhookForTest(true)
	t.Cleanup(func() { SetAllowLoopbackWebhookForTest(false) })
	cfg.Webhooks = []WebhookConfig{
		{
			ID:      "wh-1",
			Name:    "Test Hook",
			URL:     whSrv.URL,
			Method:  "POST",
			Secret:  "hmac-secret",
			RuleID:  "rule-critical",
			Enabled: true,
		},
	}

	sanitized, err := store.UpdateSettings(cfg)
	if err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}
	if sanitized.Email.Password != "" || !sanitized.Email.PasswordSet {
		t.Fatalf("SMTP password was not sanitized properly")
	}
	if sanitized.Webhooks[0].Secret != "" || !sanitized.Webhooks[0].SecretSet {
		t.Fatalf("Webhook secret was not sanitized properly")
	}

	// Disabled event is suppressed.
	suppressed := store.Add("System", "suppressed_evt", "info", "Ignored", "Should not appear", "", "", "")
	if suppressed.ID != "" || len(store.List()) != 0 {
		t.Fatalf("expected disabled event to be suppressed")
	}

	// Overridden event gets critical severity ("error") and custom template.
	upgraded := store.AddWithMeta("Storage", "upgraded_evt", "info", "Disk Alert", "Temp 65C", "", "storage-manager", "disks", map[string]string{"Drive": "/dev/sda"})
	if upgraded.Severity != "error" || upgraded.Message != "ALERT: Temp 65C" || upgraded.Metadata["Drive"] != "/dev/sda" {
		t.Fatalf("unexpected upgraded event: %+v", upgraded)
	}

	status, err := store.TestWebhook(nil, "wh-1")
	if err != nil || status != http.StatusOK {
		t.Fatalf("TestWebhook failed: status=%d err=%v", status, err)
	}
	whMu.Lock()
	sigsCopy := append([]string(nil), gotSigs...)
	bodiesJoined := strings.Join(gotBodies, "\n")
	whMu.Unlock()
	if len(sigsCopy) == 0 || !strings.HasPrefix(sigsCopy[0], "sha256=") || !strings.Contains(bodiesJoined, "Test Webhook Notification") {
		t.Fatalf("unexpected webhook signature/body: sigs=%q body=%q", sigsCopy, bodiesJoined)
	}
}

func TestNotificationSettingsNonNilSlicesJSON(t *testing.T) {
	store := NewStore(nil, nil)

	rawDefault, err := json.Marshal(store.GetSettings())
	if err != nil {
		t.Fatalf("marshal GetSettings: %v", err)
	}
	if !strings.Contains(string(rawDefault), `"recipients":[]`) {
		t.Fatalf("expected non-nil empty recipients array in GetSettings JSON, got: %s", rawDefault)
	}
	if strings.Contains(string(rawDefault), `"recipients":null`) {
		t.Fatalf("unexpected null recipients in GetSettings JSON: %s", rawDefault)
	}

	req := DefaultNotificationSettings()
	req.Email.SenderEnabled = true
	req.Email.SMTPServer = "smtp.example.com"
	req.Email.SenderEmail = "nas@example.com"
	req.Email.Recipients = nil
	updated, err := store.UpdateSettings(req)
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	rawUpdated, err := json.Marshal(updated)
	if err != nil {
		t.Fatalf("marshal UpdateSettings: %v", err)
	}
	if !strings.Contains(string(rawUpdated), `"recipients":[]`) {
		t.Fatalf("expected non-nil empty recipients array in UpdateSettings JSON, got: %s", rawUpdated)
	}
}

func TestWebhookSSRFProtection(t *testing.T) {
	SetAllowLoopbackWebhookForTest(false)
	for _, badURL := range []string{
		"http://127.0.0.1:3035/healthz",
		"http://localhost/hook",
		"http://169.254.169.254/latest/meta-data/",
		"file:///etc/passwd",
	} {
		_, err := SendWebhook(WebhookConfig{URL: badURL, Method: "POST"}, "puq-nas", Notification{Title: "t"}, "info")
		if !errors.Is(err, ErrWebhookURLBlocked) {
			t.Fatalf("expected ErrWebhookURLBlocked for %q, got %v", badURL, err)
		}
	}
}

func TestNotificationSettingsValidationHardening(t *testing.T) {
	store := NewStore(nil, nil)

	badMutators := []struct {
		name  string
		field string
		mut   func(*NotificationSettings)
	}{
		{"port_zero", "email.smtp_port", func(s *NotificationSettings) { s.Email.SMTPPort = 0 }},
		{"port_negative", "email.smtp_port", func(s *NotificationSettings) { s.Email.SMTPPort = -25 }},
		{"port_too_large", "email.smtp_port", func(s *NotificationSettings) { s.Email.SMTPPort = 70000 }},
		{"smtp_server_crlf", "email.smtp_server", func(s *NotificationSettings) { s.Email.SMTPServer = "smtp.example.com\r\nBcc: a@b.com" }},
		{"smtp_server_spaces", "email.smtp_server", func(s *NotificationSettings) { s.Email.SMTPServer = "smtp example com" }},
		{"sender_email_bad", "email.sender_email", func(s *NotificationSettings) { s.Email.SenderEmail = "not-an-email" }},
		{"sender_email_crlf", "email.sender_email", func(s *NotificationSettings) { s.Email.SenderEmail = "nas@example.com\r\nBcc: a@b.com" }},
		{"sender_name_crlf", "email.sender_name", func(s *NotificationSettings) { s.Email.SenderName = "PUQ\r\nX-Injected: 1" }},
		{"subject_prefix_crlf", "email.subject_prefix", func(s *NotificationSettings) { s.Email.SubjectPrefix = "[PUQ]\r\nX-Injected: 1" }},
		{"recipient_bad", "email.recipients", func(s *NotificationSettings) {
			s.Email.Recipients = []EmailRecipientProfile{{ID: "r1", Email: "bad-addr", RuleID: "rule-all", Enabled: true}}
		}},
		{"webhook_method_get", "webhooks.method", func(s *NotificationSettings) {
			s.Webhooks = []WebhookConfig{{ID: "w1", Name: "wh", URL: "https://hooks.example.com/1", Method: "GET", RuleID: "rule-all"}}
		}},
		{"webhook_header_crlf", "webhooks.headers", func(s *NotificationSettings) {
			s.Webhooks = []WebhookConfig{{ID: "w1", Name: "wh", URL: "https://hooks.example.com/1", Method: "POST", Headers: map[string]string{"X-Test": "ok\r\nEvil: 1"}, RuleID: "rule-all"}}
		}},
		{"webhook_header_bad_name", "webhooks.headers", func(s *NotificationSettings) {
			s.Webhooks = []WebhookConfig{{ID: "w1", Name: "wh", URL: "https://hooks.example.com/1", Method: "POST", Headers: map[string]string{"Bad Header": "ok"}, RuleID: "rule-all"}}
		}},
		{"webhook_private_ip", "webhooks.url", func(s *NotificationSettings) {
			s.Webhooks = []WebhookConfig{{ID: "w1", Name: "wh", URL: "http://192.168.1.10/hook", Method: "POST", RuleID: "rule-all"}}
		}},
	}
	SetAllowLoopbackWebhookForTest(false)
	for _, tc := range badMutators {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultNotificationSettings()
			tc.mut(&cfg)
			_, err := store.UpdateSettings(cfg)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var fe *FieldValidationError
			if !errors.As(err, &fe) || fe.Field != tc.field {
				t.Fatalf("expected FieldValidationError field=%q, got %T (%v)", tc.field, err, err)
			}
		})
	}

	// Valid Display Name <addr>, multi-recipient, IDN domain, and IPv6 SMTP server pass.
	okCfg := DefaultNotificationSettings()
	okCfg.Email.SenderEnabled = true
	okCfg.Email.SMTPServer = "[2001:db8::1]"
	okCfg.Email.SMTPPort = 587
	okCfg.Email.SenderEmail = "PUQ NAS <nas@bücher.example>"
	okCfg.Email.Recipients = []EmailRecipientProfile{
		{ID: "r1", Email: "Ops Team <ops@example.com>; sec@example.org", RuleID: "rule-all", Enabled: true},
	}
	okCfg.Webhooks = []WebhookConfig{
		{ID: "w1", Name: "Hook", URL: "https://hooks.example.com/notify", Method: "PUT", Headers: map[string]string{"X-Custom-Token": "abc123"}, RuleID: "rule-all", Enabled: true},
	}
	if _, err := store.UpdateSettings(okCfg); err != nil {
		t.Fatalf("expected valid notification settings to pass: %v", err)
	}
	addrs := ExtractEnvelopeEmails("Ops Team <ops@example.com>; sec@example.org")
	if len(addrs) != 2 || addrs[0] != "ops@example.com" || addrs[1] != "sec@example.org" {
		t.Fatalf("unexpected ExtractEnvelopeEmails result: %v", addrs)
	}

	// Legacy persisted settings with smtp_port=0 migrate on load without failing.
	vault := &memVault{files: map[string][]byte{
		settingsVaultFile: []byte(`{"email":{"smtp_port":0,"smtp_server":"smtp.example.com","sender_email":"nas@example.com"}}`),
	}}
	reloaded := NewStore(vault, nil)
	if err := reloaded.LoadFromVault(); err != nil {
		t.Fatalf("LoadFromVault failed on legacy settings: %v", err)
	}
	if reloaded.GetSettings().Email.SMTPPort != 587 {
		t.Fatalf("expected migrated smtp_port 587, got %d", reloaded.GetSettings().Email.SMTPPort)
	}
}

type slowBurstVault struct {
	memVault
	writes atomic.Int32
	delay  time.Duration
}

func (v *slowBurstVault) WriteVaultFile(relPath string, data []byte) error {
	v.writes.Add(1)
	time.Sleep(v.delay)
	return v.memVault.WriteVaultFile(relPath, data)
}

func TestNotificationStoreCoalescesSlowVaultBursts(t *testing.T) {
	vault := &slowBurstVault{
		memVault: memVault{files: make(map[string][]byte)},
		delay:    35 * time.Millisecond,
	}
	store := NewStore(vault, nil)
	store.coalesceDelay = 40 * time.Millisecond

	for i := 0; i < 12; i++ {
		store.Add("System", "sensor_temp_warning", "warning", fmt.Sprintf("Alert %d", i), "Hot", "Detail", "resource-monitor", "sensors")
	}

	// Wait for coalescer goroutine to finish flushing.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.persistMu.Lock()
		busy := store.flushRunning || store.hasPending
		store.persistMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := store.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	writes := vault.writes.Load()
	if writes > 3 {
		t.Fatalf("expected burst of 12 slow writes to coalesce into <= 3 vault writes, got %d", writes)
	}
	reloaded := NewStore(vault, nil)
	if err := reloaded.LoadFromVault(); err != nil {
		t.Fatalf("LoadFromVault failed: %v", err)
	}
	if len(reloaded.List()) != 12 {
		t.Fatalf("expected all 12 notifications persisted after coalescing, got %d", len(reloaded.List()))
	}
}
