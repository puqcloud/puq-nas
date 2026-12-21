// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
)

func newTestSecurityManager(t *testing.T) *Manager {
	t.Helper()
	tmp := t.TempDir()
	vaultMem := make(map[string][]byte)
	var vMu sync.Mutex

	hash, err := installer.HashPasswordPBKDF2("AdminPass123!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	m := NewManager(tmp, "slot-a")
	m.locked = false
	m.masterKey = "test-master-key"
	m.nodeID = "node-test-01"
	m.securityPublicPath = filepath.Join(tmp, "security-public.json")
	m.applyFirewallHook = func(FirewallConfig, DoSConfig) error { return nil }
	m.authCfg = AuthConfig{
		Users: []UserRecord{
			{
				Username:           "admin",
				Role:               "admin",
				PasswordHash:       hash,
				MustChangePassword: false,
				Enabled:            true,
			},
		},
	}
	m.vaultReadHook = func(rel string) ([]byte, error) {
		vMu.Lock()
		defer vMu.Unlock()
		b, ok := vaultMem[rel]
		if !ok {
			return nil, errors.New("not found")
		}
		return append([]byte(nil), b...), nil
	}
	m.vaultWriteHook = func(rel string, data []byte) error {
		vMu.Lock()
		defer vMu.Unlock()
		vaultMem[rel] = append([]byte(nil), data...)
		return nil
	}
	return m
}

func TestAutoBlockAndAllowList(t *testing.T) {
	m := newTestSecurityManager(t)

	// Configure threshold = 3 attempts within 5 minutes.
	cfg := m.GetSecurityConfig()
	cfg.Protection.AutoBlock.LoginAttempts = 3
	cfg.Protection.AutoBlock.WithinMinutes = 5
	if _, err := m.UpdateSecurityConfig(cfg); err != nil {
		t.Fatalf("UpdateSecurityConfig: %v", err)
	}

	// Attempts 1 & 2 return normal generic invalid credentials error.
	for i := 0; i < 2; i++ {
		_, _, _, err := m.LoginWithSecurity("admin", "wrong-pass", "", "10.0.0.50", "", false)
		if err == nil || errors.Is(err, ErrIPAutoBlocked) {
			t.Fatalf("attempt %d unexpected err: %v", i+1, err)
		}
	}

	// Attempt 3 triggers Auto Block.
	_, _, _, err := m.LoginWithSecurity("admin", "wrong-pass", "", "10.0.0.50", "", false)
	if !errors.Is(err, ErrIPAutoBlocked) {
		t.Fatalf("expected ErrIPAutoBlocked on 3rd attempt, got %v", err)
	}

	// Valid password from blocked IP is also rejected.
	_, _, _, err = m.LoginWithSecurity("admin", "AdminPass123!", "", "10.0.0.50", "", false)
	if !errors.Is(err, ErrIPAutoBlocked) {
		t.Fatalf("expected ErrIPAutoBlocked on valid login while blocked, got %v", err)
	}

	// Adding IP to Allow List unblocks and exempts it from future blocks.
	if _, err := m.AddAutoBlockEntry("allow", "10.0.0.50", "trusted host"); err != nil {
		t.Fatalf("AddAutoBlockEntry allow: %v", err)
	}
	for i := 0; i < 5; i++ {
		_, _, _, err = m.LoginWithSecurity("admin", "wrong-pass", "", "10.0.0.50", "", false)
		if errors.Is(err, ErrIPAutoBlocked) {
			t.Fatalf("allow-listed IP should never be auto-blocked")
		}
	}
	tok, _, _, err := m.LoginWithSecurity("admin", "AdminPass123!", "", "10.0.0.50", "", false)
	if err != nil || tok == "" {
		t.Fatalf("allow-listed valid login failed: %v", err)
	}
}

func TestSessionSkipIPCheckAndInactivityTimeout(t *testing.T) {
	m := newTestSecurityManager(t)
	tok, _, _, err := m.LoginWithSecurity("admin", "AdminPass123!", "", "192.168.1.10", "", false)
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Default skip_ip_check=false rejects mismatched IP.
	vsSame := m.ResolveSessionInfoWithIP(tok, "192.168.1.10")
	if !vsSame.Authenticated {
		t.Fatalf("expected matching IP session to be authenticated")
	}
	vsDiff := m.ResolveSessionInfoWithIP(tok, "192.168.1.99")
	if vsDiff.Authenticated {
		t.Fatalf("expected mismatched IP session to be rejected when skip_ip_check=false")
	}

	// Enable skip_ip_check=true -> mismatched IP succeeds.
	cfg := m.GetSecurityConfig()
	cfg.General.SkipIPCheck = true
	if _, err := m.UpdateSecurityConfig(cfg); err != nil {
		t.Fatalf("UpdateSecurityConfig: %v", err)
	}
	if !m.ResolveSessionInfoWithIP(tok, "192.168.1.99").Authenticated {
		t.Fatalf("expected mismatched IP session to pass when skip_ip_check=true")
	}

	// Simulate expired logout_timer_minutes inactivity.
	m.mu.Lock()
	sess := m.sessions[tok]
	sess.LastActiveAt = time.Now().UTC().Add(-20 * time.Minute)
	m.sessions[tok] = sess
	m.mu.Unlock()
	if m.ResolveSessionInfoWithIP(tok, "192.168.1.10").Authenticated {
		t.Fatalf("expected idle session past 15-minute logout_timer_minutes to expire")
	}
}

func TestTrusted2FADeviceToken(t *testing.T) {
	m := newTestSecurityManager(t)
	tok := m.BuildTrusted2FAToken("admin", "JBSWY3DPEHPK3PXP")
	if !m.ValidateTrusted2FAToken(tok, "admin", "JBSWY3DPEHPK3PXP") {
		t.Fatalf("expected valid trusted 2FA token")
	}
	if m.ValidateTrusted2FAToken(tok, "other", "JBSWY3DPEHPK3PXP") {
		t.Fatalf("token must not validate for different user")
	}
	if m.ValidateTrusted2FAToken(tok, "admin", "DIFFERENTSECRET") {
		t.Fatalf("token must invalidate when TOTP secret changes")
	}
}

func TestNFTRulesetAndServiceStatus(t *testing.T) {
	fw := FirewallConfig{
		Enabled:       true,
		ActiveProfile: "default",
		Profiles: []FirewallProfile{
			{
				Name:          "default",
				DefaultPolicy: "deny",
				Rules: []FirewallRule{
					{ID: "r1", Name: "Web UI", Enabled: true, Ports: "3035", Protocol: "tcp", SourceIP: "all", Interface: "all", Action: "allow"},
					{ID: "r2", Name: "Block SSH", Enabled: true, Ports: "22", Protocol: "tcp", SourceIP: "all", Interface: "eth0", Action: "deny"},
				},
			},
		},
	}
	dos := DoSConfig{Enabled: true, EnableICMPFloodProtection: true, EnableSYNFloodProtection: true}

	script := BuildNFTRuleset(fw, dos)
	for _, want := range []string{
		"table inet puqnas_fw",
		"tcp dport 3035 accept",
		`iifname "eth0" tcp dport 22 drop`,
		"limit rate over 20/second",
		"limit rate over 200/second",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("nftables script missing %q:\n%s", want, script)
		}
	}

	if got := EvaluateServiceFirewallStatus(fw, "tcp", 3035); got != "Allowed" {
		t.Fatalf("expected 3035 Allowed, got %s", got)
	}
	if got := EvaluateServiceFirewallStatus(fw, "tcp", 22); got != "Denied" {
		t.Fatalf("expected 22 Denied, got %s", got)
	}
	if got := EvaluateServiceFirewallStatus(fw, "udp", 161); got != "Denied" {
		t.Fatalf("expected unmatched 161 Denied under deny default policy, got %s", got)
	}
}

func TestCertificatesSeedImportExportAndBindings(t *testing.T) {
	m := newTestSecurityManager(t)

	list, err := m.ListCertificates()
	if err != nil || len(list.Certificates) != 1 {
		t.Fatalf("expected seeded default cert, err=%v list=%+v", err, list)
	}
	if !strings.Contains(list.Certificates[0].Issuer, "PUQ-NAS Local CA") {
		t.Fatalf("expected Clean-Room PUQ-NAS Local CA issuer, got %q", list.Certificates[0].Issuer)
	}

	certPEM, keyPEM, err := installer.GenerateSelfSignedTLS("custom-nas")
	if err != nil {
		t.Fatalf("GenerateSelfSignedTLS: %v", err)
	}
	// Mismatched key must be rejected.
	_, otherKeyPEM, _ := installer.GenerateSelfSignedTLS("other-nas")
	if _, err := m.ImportCertificate(CertificateImportRequest{
		Mode:    "add",
		CertPEM: string(certPEM),
		KeyPEM:  string(otherKeyPEM),
	}); err == nil {
		t.Fatalf("expected mismatched cert/key import to fail")
	}

	imported, err := m.ImportCertificate(CertificateImportRequest{
		Mode:        "add",
		Description: "Custom Imported",
		CertPEM:     string(certPEM),
		KeyPEM:      string(keyPEM),
	})
	if err != nil {
		t.Fatalf("ImportCertificate: %v", err)
	}

	bindings, err := m.UpdateCertificateBindings(map[string]string{"ftps": imported.ID})
	if err != nil {
		t.Fatalf("UpdateCertificateBindings: %v", err)
	}
	if len(bindings) < 2 {
		t.Fatalf("expected service bindings, got %+v", bindings)
	}

	archivePub, filename, err := m.ExportCertificateTarGz(imported.ID, false)
	if err != nil || !strings.HasSuffix(filename, ".tar.gz") {
		t.Fatalf("ExportCertificateTarGz public: %v (%s)", err, filename)
	}
	if bytes.Contains(archivePub, []byte("privkey.pem")) {
		t.Fatalf("public export must not include privkey.pem")
	}

	archive, filename, err := m.ExportCertificateTarGz(imported.ID, true)
	if err != nil || !strings.HasSuffix(filename, ".tar.gz") {
		t.Fatalf("ExportCertificateTarGz: %v (%s)", err, filename)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		names = append(names, hdr.Name)
	}
	if len(names) != 2 || names[0] != "cert.pem" || names[1] != "privkey.pem" {
		t.Fatalf("unexpected exported archive files: %v", names)
	}

	// Default cert cannot be deleted; imported cert can be deleted (auto-rebinds ftps).
	if err := m.DeleteCertificate(list.Certificates[0].ID); err == nil {
		t.Fatalf("expected default certificate deletion to fail")
	}
	if err := m.DeleteCertificate(imported.ID); err != nil {
		t.Fatalf("DeleteCertificate: %v", err)
	}
}

func TestSecurityFirewallInjectionNonNilAndThrottling(t *testing.T) {
	m := newTestSecurityManager(t)
	cfg := m.GetSecurityConfig()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal security config: %v", err)
	}
	if bytes.Contains(raw, []byte(":null")) {
		t.Fatalf("security config JSON contains null slices: %s", raw)
	}

	for _, mutate := range []func(*FirewallRule){
		func(r *FirewallRule) { r.Ports = "3035; tcp dport 1-65535 accept" },
		func(r *FirewallRule) { r.SourceIP = "198.51.100.1 accept; #" },
		func(r *FirewallRule) { r.Interface = "eth0\naccept #" },
	} {
		bad := m.GetSecurityConfig()
		rule := FirewallRule{ID: "bad", Name: "bad", Enabled: true, Ports: "3035", Protocol: "tcp", SourceIP: "all", Interface: "all", Action: "allow"}
		mutate(&rule)
		bad.Firewall.Profiles[0].Rules = append(bad.Firewall.Profiles[0].Rules, rule)
		if _, err := m.UpdateSecurityConfig(bad); err == nil {
			t.Fatalf("expected firewall injection rule to be rejected: %+v", rule)
		}
	}

	for i := 0; i < 3; i++ {
		if !m.CheckVerifyPasswordAllowed("admin", "198.51.100.88") {
			t.Fatalf("unexpected verify-password block at attempt %d", i)
		}
		m.RecordFailedVerifyPassword("admin", "198.51.100.88")
	}
	if m.CheckVerifyPasswordAllowed("admin", "198.51.100.88") {
		t.Fatalf("expected verify-password to be throttled after 3 failed attempts")
	}
}
