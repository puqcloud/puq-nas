// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	securityVaultFile            = "security-config.json"
	DefaultSecurityPublicSnap    = "/run/puqnas/security-public.json"
	Trusted2FACookieName         = "puqnas_2fa_trust"
	defaultTrusted2FADays        = 30
)

// ErrIPAutoBlocked indicates that an IP address is currently blocked by Auto Block protection.
var ErrIPAutoBlocked = errors.New("too many failed login attempts; IP address is temporarily blocked")

// ErrAccountAutoBlocked indicates that an account is temporarily throttled by Account Protection.
var ErrAccountAutoBlocked = errors.New("too many failed login attempts for this account; try again later")

// SecurityGeneralConfig controls Web UI session, CSRF, CSP, iFrame, and trusted proxy policies.
type SecurityGeneralConfig struct {
	SkipIPCheck            bool     `json:"skip_ip_check"`
	EnableCSRFProtection   bool     `json:"enable_csrf_protection"`
	EnableCSPHeader        bool     `json:"enable_csp_header"`
	IframePolicy           string   `json:"iframe_policy"`
	AllowedFrameWebsites   []string `json:"allowed_frame_websites"`
	ClearSessionsOnRestart bool     `json:"clear_sessions_on_restart"`
	LogoutTimerMinutes     int      `json:"logout_timer_minutes"`
	AllowStaySignedIn      bool     `json:"allow_stay_signed_in"`
	Allow2FATrustedDevices bool     `json:"allow_2fa_trusted_devices"`
	TrustedProxies         []string `json:"trusted_proxies"`
}

// SecurityAccountConfig controls mandatory 2FA, Adaptive MFA, and Account Protection.
type SecurityAccountConfig struct {
	Enforce2FA                bool     `json:"enforce_2fa"`
	Enforce2FAScope           string   `json:"enforce_2fa_scope"`
	Enforce2FAUsers           []string `json:"enforce_2fa_users"`
	Enforce2FAGroups          []string `json:"enforce_2fa_groups"`
	EnableAdaptiveMFA         bool     `json:"enable_adaptive_mfa"`
	EnableAccountProtection   bool     `json:"enable_account_protection"`
	AccountUntrustedAttempts  int      `json:"account_untrusted_attempts"`
	AccountUntrustedWithinMin int      `json:"account_untrusted_within_minutes"`
	AccountUntrustedBlockMin  int      `json:"account_untrusted_block_minutes"`
	AccountTrustedAttempts    int      `json:"account_trusted_attempts"`
	AccountTrustedWithinMin   int      `json:"account_trusted_within_minutes"`
	AccountTrustedBlockMin    int      `json:"account_trusted_block_minutes"`
}

// FirewallRule represents one packet filtering rule within a firewall profile.
type FirewallRule struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Enabled   bool     `json:"enabled"`
	Ports     string   `json:"ports"`
	Services  []string `json:"services,omitempty"`
	Protocol  string   `json:"protocol"`
	SourceIP  string   `json:"source_ip"`
	Interface string   `json:"interface"`
	Action    string   `json:"action"`
}

// FirewallProfile groups ordered rules and a default policy.
type FirewallProfile struct {
	Name          string         `json:"name"`
	DefaultPolicy string         `json:"default_policy"`
	Rules         []FirewallRule `json:"rules"`
}

// FirewallConfig controls host nftables firewall activation and profiles.
type FirewallConfig struct {
	Enabled             bool              `json:"enabled"`
	EnableNotifications bool              `json:"enable_notifications"`
	ActiveProfile       string            `json:"active_profile"`
	Profiles            []FirewallProfile `json:"profiles"`
}

// IPListEntry represents an IP address or CIDR in the Auto Block Allow or Block list.
type IPListEntry struct {
	IP          string `json:"ip"`
	Description string `json:"description,omitempty"`
	CreatedAt   string `json:"created_at"`
	ExpiresAt   string `json:"expires_at,omitempty"`
	Source      string `json:"source,omitempty"`
}

// AutoBlockConfig controls brute-force IP blocking.
type AutoBlockConfig struct {
	Enabled          bool          `json:"enabled"`
	LoginAttempts    int           `json:"login_attempts"`
	WithinMinutes    int           `json:"within_minutes"`
	EnableExpiration bool          `json:"enable_expiration"`
	UnblockAfterDays int           `json:"unblock_after_days"`
	AllowList        []IPListEntry `json:"allow_list"`
	BlockList        []IPListEntry `json:"block_list"`
}

// DoSConfig controls kernel and nftables DoS rate-limiting mitigations.
type DoSConfig struct {
	Enabled                   bool `json:"enabled"`
	EnableICMPFloodProtection bool `json:"enable_icmp_flood_protection"`
	EnableSYNFloodProtection  bool `json:"enable_syn_flood_protection"`
}

// ProtectionConfig groups Auto Block and DoS Protection settings.
type ProtectionConfig struct {
	AutoBlock AutoBlockConfig `json:"auto_block"`
	DoS       DoSConfig       `json:"dos"`
}

// AdvancedSecurityConfig controls HTTP compression, TLS cipher profile, and CPU mitigations.
type AdvancedSecurityConfig struct {
	EnableHTTPCompression     bool     `json:"enable_http_compression"`
	TLSProfile                string   `json:"tls_profile"`
	CustomCiphers             []string `json:"custom_ciphers,omitempty"`
	SpectreMeltdownProtection bool     `json:"spectre_meltdown_protection"`
}

// SecurityConfig is the persisted Control Panel -> Security configuration stored in vault.luks.
type SecurityConfig struct {
	General    SecurityGeneralConfig  `json:"general"`
	Account    SecurityAccountConfig  `json:"account"`
	Firewall   FirewallConfig         `json:"firewall"`
	Protection ProtectionConfig       `json:"protection"`
	Advanced   AdvancedSecurityConfig `json:"advanced"`
}

// SecurityPublicSnapshot is the non-secret runtime view consumed synchronously by puqnas-gateway.
type SecurityPublicSnapshot struct {
	EnableCSRFProtection  bool     `json:"enable_csrf_protection"`
	EnableCSPHeader       bool     `json:"enable_csp_header"`
	IframePolicy          string   `json:"iframe_policy"`
	AllowedFrameWebsites  []string `json:"allowed_frame_websites"`
	TrustedProxies        []string `json:"trusted_proxies"`
	EnableHTTPCompression bool     `json:"enable_http_compression"`
	TLSProfile            string   `json:"tls_profile"`
	CustomCiphers         []string `json:"custom_ciphers,omitempty"`
}

// DefaultSecurityPublicSnapshot returns safe defaults before Stage 2 vault unlock.
func DefaultSecurityPublicSnapshot() SecurityPublicSnapshot {
	cfg := DefaultSecurityConfig()
	return cfg.PublicSnapshot()
}

func cloneNonNilSlice[T any](in []T) []T {
	out := make([]T, len(in))
	copy(out, in)
	return out
}

// PublicSnapshot extracts the non-sensitive subset used by HTTP/TLS ingress.
func (c SecurityConfig) PublicSnapshot() SecurityPublicSnapshot {
	return SecurityPublicSnapshot{
		EnableCSRFProtection:  c.General.EnableCSRFProtection,
		EnableCSPHeader:       c.General.EnableCSPHeader,
		IframePolicy:          c.General.IframePolicy,
		AllowedFrameWebsites:  cloneNonNilSlice(c.General.AllowedFrameWebsites),
		TrustedProxies:        cloneNonNilSlice(c.General.TrustedProxies),
		EnableHTTPCompression: c.Advanced.EnableHTTPCompression,
		TLSProfile:            c.Advanced.TLSProfile,
		CustomCiphers:         cloneNonNilSlice(c.Advanced.CustomCiphers),
	}
}

// DefaultSecurityConfig returns PUQ-NAS recommended security defaults.
func DefaultSecurityConfig() SecurityConfig {
	return SecurityConfig{
		General: SecurityGeneralConfig{
			SkipIPCheck:            false,
			EnableCSRFProtection:   true,
			EnableCSPHeader:        true,
			IframePolicy:           "disallow",
			AllowedFrameWebsites:   []string{},
			ClearSessionsOnRestart: true,
			LogoutTimerMinutes:     15,
			AllowStaySignedIn:      true,
			Allow2FATrustedDevices: true,
			TrustedProxies:         []string{},
		},
		Account: SecurityAccountConfig{
			Enforce2FA:                false,
			Enforce2FAScope:           "administrators",
			Enforce2FAUsers:           []string{},
			Enforce2FAGroups:          []string{},
			EnableAdaptiveMFA:         false,
			EnableAccountProtection:   false,
			AccountUntrustedAttempts:  10,
			AccountUntrustedWithinMin: 5,
			AccountUntrustedBlockMin:  30,
			AccountTrustedAttempts:    20,
			AccountTrustedWithinMin:   5,
			AccountTrustedBlockMin:    15,
		},
		Firewall: FirewallConfig{
			Enabled:             false,
			EnableNotifications: true,
			ActiveProfile:       "default",
			Profiles: []FirewallProfile{
				{
					Name:          "default",
					DefaultPolicy: "allow",
					Rules: []FirewallRule{
						{
							ID:        "rule-webui",
							Name:      "PUQ-NAS Web UI",
							Enabled:   true,
							Ports:     "3035",
							Services:  []string{"web_ui"},
							Protocol:  "tcp",
							SourceIP:  "all",
							Interface: "all",
							Action:    "allow",
						},
					},
				},
			},
		},
		Protection: ProtectionConfig{
			AutoBlock: AutoBlockConfig{
				Enabled:          true,
				LoginAttempts:    10,
				WithinMinutes:    5,
				EnableExpiration: false,
				UnblockAfterDays: 0,
				AllowList:        []IPListEntry{},
				BlockList:        []IPListEntry{},
			},
			DoS: DoSConfig{
				Enabled:                   false,
				EnableICMPFloodProtection: true,
				EnableSYNFloodProtection:  true,
			},
		},
		Advanced: AdvancedSecurityConfig{
			EnableHTTPCompression:     false,
			TLSProfile:                "intermediate",
			CustomCiphers:             []string{},
			SpectreMeltdownProtection: true,
		},
	}
}

func normalizeSecurityConfig(cfg SecurityConfig) (SecurityConfig, error) {
	def := DefaultSecurityConfig()

	if cfg.General.IframePolicy == "" {
		cfg.General.IframePolicy = def.General.IframePolicy
	}
	if cfg.General.IframePolicy != "disallow" && cfg.General.IframePolicy != "allow_list" {
		return cfg, fmt.Errorf("invalid iframe_policy %q", cfg.General.IframePolicy)
	}
	if cfg.General.LogoutTimerMinutes <= 0 {
		cfg.General.LogoutTimerMinutes = def.General.LogoutTimerMinutes
	}
	if cfg.General.LogoutTimerMinutes > 10080 {
		return cfg, errors.New("logout_timer_minutes must be between 1 and 10080")
	}
	cfg.General.AllowedFrameWebsites = cleanNonEmptyList(cfg.General.AllowedFrameWebsites)
	for _, proxy := range cfg.General.TrustedProxies {
		p := strings.TrimSpace(proxy)
		if p == "" {
			continue
		}
		if !isValidIPOrCIDR(p) {
			return cfg, fmt.Errorf("invalid trusted proxy %q", p)
		}
	}
	cfg.General.TrustedProxies = cleanNonEmptyList(cfg.General.TrustedProxies)

	if cfg.Account.Enforce2FAScope == "" {
		cfg.Account.Enforce2FAScope = "administrators"
	}
	if !slices.Contains([]string{"administrators", "all", "specific"}, cfg.Account.Enforce2FAScope) {
		return cfg, fmt.Errorf("invalid enforce_2fa_scope %q", cfg.Account.Enforce2FAScope)
	}
	cfg.Account.Enforce2FAUsers = cleanNonEmptyList(cfg.Account.Enforce2FAUsers)
	cfg.Account.Enforce2FAGroups = cleanNonEmptyList(cfg.Account.Enforce2FAGroups)
	if cfg.Account.AccountUntrustedAttempts <= 0 {
		cfg.Account.AccountUntrustedAttempts = def.Account.AccountUntrustedAttempts
	}
	if cfg.Account.AccountUntrustedWithinMin <= 0 {
		cfg.Account.AccountUntrustedWithinMin = def.Account.AccountUntrustedWithinMin
	}
	if cfg.Account.AccountUntrustedBlockMin <= 0 {
		cfg.Account.AccountUntrustedBlockMin = def.Account.AccountUntrustedBlockMin
	}
	if cfg.Account.AccountTrustedAttempts <= 0 {
		cfg.Account.AccountTrustedAttempts = def.Account.AccountTrustedAttempts
	}
	if cfg.Account.AccountTrustedWithinMin <= 0 {
		cfg.Account.AccountTrustedWithinMin = def.Account.AccountTrustedWithinMin
	}
	if cfg.Account.AccountTrustedBlockMin <= 0 {
		cfg.Account.AccountTrustedBlockMin = def.Account.AccountTrustedBlockMin
	}

	if len(cfg.Firewall.Profiles) == 0 {
		cfg.Firewall.Profiles = def.Firewall.Profiles
	}
	for i := range cfg.Firewall.Profiles {
		p := &cfg.Firewall.Profiles[i]
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			return cfg, errors.New("firewall profile name cannot be empty")
		}
		if p.DefaultPolicy == "" {
			p.DefaultPolicy = "allow"
		}
		if p.DefaultPolicy != "allow" && p.DefaultPolicy != "deny" {
			return cfg, fmt.Errorf("invalid firewall default_policy %q", p.DefaultPolicy)
		}
		for j := range p.Rules {
			r := &p.Rules[j]
			if strings.TrimSpace(r.ID) == "" {
				r.ID = fmt.Sprintf("rule-%d-%d", i+1, j+1)
			}
			r.Protocol = strings.ToLower(strings.TrimSpace(r.Protocol))
			if r.Protocol == "" {
				r.Protocol = "tcp"
			}
			if !slices.Contains([]string{"tcp", "udp", "all", "icmp"}, r.Protocol) {
				return cfg, fmt.Errorf("invalid firewall rule protocol %q", r.Protocol)
			}
			r.Action = strings.ToLower(strings.TrimSpace(r.Action))
			if r.Action != "allow" && r.Action != "deny" {
				return cfg, fmt.Errorf("invalid firewall rule action %q", r.Action)
			}
			cleanSrc, err := validateFirewallSourceIP(r.SourceIP)
			if err != nil {
				return cfg, err
			}
			r.SourceIP = cleanSrc
			cleanIfc, err := validateFirewallInterface(r.Interface)
			if err != nil {
				return cfg, err
			}
			r.Interface = cleanIfc
			cleanPorts, err := validateFirewallPorts(r.Ports)
			if err != nil {
				return cfg, err
			}
			r.Ports = cleanPorts
			r.Services = cleanNonEmptyList(r.Services)
		}
	}
	if cfg.Firewall.ActiveProfile == "" {
		cfg.Firewall.ActiveProfile = cfg.Firewall.Profiles[0].Name
	}

	if cfg.Protection.AutoBlock.LoginAttempts <= 0 {
		cfg.Protection.AutoBlock.LoginAttempts = def.Protection.AutoBlock.LoginAttempts
	}
	if cfg.Protection.AutoBlock.WithinMinutes <= 0 {
		cfg.Protection.AutoBlock.WithinMinutes = def.Protection.AutoBlock.WithinMinutes
	}
	if cfg.Protection.AutoBlock.UnblockAfterDays < 0 {
		cfg.Protection.AutoBlock.UnblockAfterDays = 0
	}
	if cfg.Protection.AutoBlock.AllowList == nil {
		cfg.Protection.AutoBlock.AllowList = []IPListEntry{}
	}
	if cfg.Protection.AutoBlock.BlockList == nil {
		cfg.Protection.AutoBlock.BlockList = []IPListEntry{}
	}

	if cfg.Advanced.TLSProfile == "" {
		cfg.Advanced.TLSProfile = def.Advanced.TLSProfile
	}
	if !slices.Contains([]string{"modern", "intermediate", "old", "custom"}, cfg.Advanced.TLSProfile) {
		return cfg, fmt.Errorf("invalid tls_profile %q", cfg.Advanced.TLSProfile)
	}
	cfg.Advanced.CustomCiphers = cleanNonEmptyList(cfg.Advanced.CustomCiphers)

	return cfg, nil
}

func cleanNonEmptyList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

var firewallIfaceRegex = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,15}$`)

func validateFirewallInterface(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "all") {
		return "all", nil
	}
	if !firewallIfaceRegex.MatchString(s) {
		return "", fmt.Errorf("invalid firewall interface %q", raw)
	}
	return s, nil
}

func validateFirewallSourceIP(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "all") {
		return "all", nil
	}
	if strings.ContainsAny(s, " \t\r\n;#'\"{}") {
		return "", fmt.Errorf("invalid firewall source_ip %q", raw)
	}
	if isValidIPOrCIDR(s) {
		return s, nil
	}
	if parts := strings.SplitN(s, "-", 2); len(parts) == 2 {
		start := net.ParseIP(strings.TrimSpace(parts[0])).To4()
		end := net.ParseIP(strings.TrimSpace(parts[1])).To4()
		if start != nil && end != nil && bytes.Compare(start, end) <= 0 {
			return start.String() + "-" + end.String(), nil
		}
	}
	return "", fmt.Errorf("invalid firewall source_ip %q", raw)
}

func validateFirewallPorts(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "all") {
		return "all", nil
	}
	if strings.ContainsAny(s, ";#'\"{}\r\n") {
		return "", fmt.Errorf("invalid firewall ports %q", raw)
	}
	tokens := strings.Split(s, ",")
	cleaned := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return "", fmt.Errorf("empty port token in %q", raw)
		}
		if strings.Contains(tok, "-") {
			bounds := strings.Split(tok, "-")
			if len(bounds) != 2 {
				return "", fmt.Errorf("invalid firewall port range %q", tok)
			}
			lo, err1 := strconv.Atoi(strings.TrimSpace(bounds[0]))
			hi, err2 := strconv.Atoi(strings.TrimSpace(bounds[1]))
			if err1 != nil || err2 != nil || lo < 1 || hi > 65535 || lo > hi {
				return "", fmt.Errorf("invalid firewall port range %q", tok)
			}
			cleaned = append(cleaned, fmt.Sprintf("%d-%d", lo, hi))
			continue
		}
		p, err := strconv.Atoi(tok)
		if err != nil || p < 1 || p > 65535 {
			return "", fmt.Errorf("invalid firewall port %q", tok)
		}
		cleaned = append(cleaned, strconv.Itoa(p))
	}
	return strings.Join(cleaned, ","), nil
}

func isValidIPOrCIDR(raw string) bool {
	if raw == "" {
		return false
	}
	if net.ParseIP(raw) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(raw)
	return err == nil
}

// MatchIPOrCIDR checks whether clientIP matches an IP, CIDR, or hyphenated IPv4 range pattern.
func MatchIPOrCIDR(clientIP, pattern string) bool {
	ipStr := strings.TrimSpace(clientIP)
	pat := strings.TrimSpace(pattern)
	if ipStr == "" || pat == "" {
		return false
	}
	if strings.EqualFold(pat, "all") {
		return true
	}
	parsedIP := net.ParseIP(ipStr)
	if parsedIP == nil {
		return ipStr == pat
	}
	if targetIP := net.ParseIP(pat); targetIP != nil {
		return parsedIP.Equal(targetIP)
	}
	if _, ipNet, err := net.ParseCIDR(pat); err == nil {
		return ipNet.Contains(parsedIP)
	}
	if parts := strings.SplitN(pat, "-", 2); len(parts) == 2 {
		start := net.ParseIP(strings.TrimSpace(parts[0])).To4()
		end := net.ParseIP(strings.TrimSpace(parts[1])).To4()
		cur := parsedIP.To4()
		if start != nil && end != nil && cur != nil {
			return bytes.Compare(cur, start) >= 0 && bytes.Compare(cur, end) <= 0
		}
	}
	return false
}

// GetSecurityConfig returns the active Control Panel -> Security configuration.
func (m *Manager) GetSecurityConfig() SecurityConfig {
	_ = m.ensureSecurityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.securityCfg == nil {
		return DefaultSecurityConfig()
	}
	return cloneSecurityConfig(*m.securityCfg)
}

func (m *Manager) ensureSecurityLoaded() error {
	m.securityLoadMu.Lock()
	defer m.securityLoadMu.Unlock()

	m.mu.Lock()
	if m.securityLoaded || m.locked || (m.masterKey == "" && m.vaultReadHook == nil) {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	cfg := DefaultSecurityConfig()
	if raw, err := m.ReadVaultFile(securityVaultFile); err == nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err == nil {
			if norm, nErr := normalizeSecurityConfig(cfg); nErr == nil {
				cfg = norm
			}
		}
	}
	if norm, err := normalizeSecurityConfig(cfg); err == nil {
		cfg = norm
	}

	m.mu.Lock()
	m.securityCfg = &cfg
	m.securityLoaded = true
	m.mu.Unlock()
	m.writeSecurityPublicSnapshot(cfg)
	return nil
}

// UpdateSecurityConfig validates, persists, and applies Control Panel -> Security settings.
func (m *Manager) UpdateSecurityConfig(cfg SecurityConfig) (SecurityConfig, error) {
	if m.IsLocked() {
		return SecurityConfig{}, errors.New("system is locked")
	}
	_ = m.ensureSecurityLoaded()

	norm, err := normalizeSecurityConfig(cfg)
	if err != nil {
		return SecurityConfig{}, err
	}

	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return SecurityConfig{}, err
	}
	if err := m.WriteVaultFile(securityVaultFile, append(data, '\n')); err != nil {
		return SecurityConfig{}, err
	}

	m.mu.Lock()
	prev := m.securityCfg
	needFirewall := prev == nil || prev.Firewall.Enabled != norm.Firewall.Enabled ||
		prev.Firewall.ActiveProfile != norm.Firewall.ActiveProfile ||
		len(prev.Firewall.Profiles) != len(norm.Firewall.Profiles) ||
		prev.Protection.DoS != norm.Protection.DoS ||
		!slices.EqualFunc(prev.Firewall.Profiles, norm.Firewall.Profiles, firewallProfileEqual)
	m.securityCfg = &norm
	m.securityLoaded = true
	hook := m.applyFirewallHook
	m.mu.Unlock()

	m.writeSecurityPublicSnapshot(norm)

	if needFirewall {
		if hook != nil {
			if err := hook(norm.Firewall, norm.Protection.DoS); err != nil {
				return norm, err
			}
		} else if err := applySystemFirewall(norm.Firewall, norm.Protection.DoS); err != nil {
			return norm, err
		}
	}
	return cloneSecurityConfig(norm), nil
}

func firewallProfileEqual(a, b FirewallProfile) bool {
	if a.Name != b.Name || a.DefaultPolicy != b.DefaultPolicy || len(a.Rules) != len(b.Rules) {
		return false
	}
	for i := range a.Rules {
		ra, rb := a.Rules[i], b.Rules[i]
		if ra.ID != rb.ID || ra.Name != rb.Name || ra.Enabled != rb.Enabled ||
			ra.Ports != rb.Ports || ra.Protocol != rb.Protocol ||
			ra.SourceIP != rb.SourceIP || ra.Interface != rb.Interface ||
			ra.Action != rb.Action || !slices.Equal(ra.Services, rb.Services) {
			return false
		}
	}
	return true
}

func (m *Manager) applyPersistedSecurityOnUnlock() {
	if err := m.ensureSecurityLoaded(); err != nil {
		return
	}
	_ = m.ensureCertificatesLoaded()
	cfg := m.GetSecurityConfig()
	m.writeSecurityPublicSnapshot(cfg)
	m.mu.Lock()
	hook := m.applyFirewallHook
	m.mu.Unlock()
	if cfg.Firewall.Enabled || cfg.Protection.DoS.Enabled {
		if hook != nil {
			_ = hook(cfg.Firewall, cfg.Protection.DoS)
		} else {
			_ = applySystemFirewall(cfg.Firewall, cfg.Protection.DoS)
		}
	}
}

func (m *Manager) writeSecurityPublicSnapshot(cfg SecurityConfig) {
	m.mu.Lock()
	snapPath := m.securityPublicPath
	m.mu.Unlock()
	if snapPath == "" {
		snapPath = DefaultSecurityPublicSnap
	}
	_ = os.MkdirAll(filepath.Dir(snapPath), 0o755)
	data, err := json.MarshalIndent(cfg.PublicSnapshot(), "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(snapPath, append(data, '\n'), 0o644)
}

func (m *Manager) securityConfigLocked() SecurityConfig {
	if m.securityCfg != nil {
		return *m.securityCfg
	}
	return DefaultSecurityConfig()
}

func cloneSecurityConfig(cfg SecurityConfig) SecurityConfig {
	out := cfg
	out.General.AllowedFrameWebsites = cloneNonNilSlice(cfg.General.AllowedFrameWebsites)
	out.General.TrustedProxies = cloneNonNilSlice(cfg.General.TrustedProxies)
	out.Account.Enforce2FAUsers = cloneNonNilSlice(cfg.Account.Enforce2FAUsers)
	out.Account.Enforce2FAGroups = cloneNonNilSlice(cfg.Account.Enforce2FAGroups)
	out.Firewall.Profiles = make([]FirewallProfile, len(cfg.Firewall.Profiles))
	for i, p := range cfg.Firewall.Profiles {
		cp := FirewallProfile{
			Name:          p.Name,
			DefaultPolicy: p.DefaultPolicy,
			Rules:         make([]FirewallRule, len(p.Rules)),
		}
		for j, r := range p.Rules {
			cr := r
			cr.Services = cloneNonNilSlice(r.Services)
			cp.Rules[j] = cr
		}
		out.Firewall.Profiles[i] = cp
	}
	out.Protection.AutoBlock.AllowList = cloneNonNilSlice(cfg.Protection.AutoBlock.AllowList)
	out.Protection.AutoBlock.BlockList = cloneNonNilSlice(cfg.Protection.AutoBlock.BlockList)
	out.Advanced.CustomCiphers = cloneNonNilSlice(cfg.Advanced.CustomCiphers)
	return out
}

// AddAutoBlockEntry adds an IP/CIDR entry to either the Allow List or Block List.
func (m *Manager) AddAutoBlockEntry(listType, ip, description string) (SecurityConfig, error) {
	ip = strings.TrimSpace(ip)
	if !isValidIPOrCIDR(ip) {
		return SecurityConfig{}, fmt.Errorf("invalid IP or CIDR %q", ip)
	}
	cfg := m.GetSecurityConfig()
	now := time.Now().UTC()
	entry := IPListEntry{
		IP:          ip,
		Description: strings.TrimSpace(description),
		CreatedAt:   now.Format(time.RFC3339),
		Source:      "manual",
	}
	switch strings.ToLower(strings.TrimSpace(listType)) {
	case "allow":
		cfg.Protection.AutoBlock.AllowList = upsertIPListEntry(cfg.Protection.AutoBlock.AllowList, entry)
		cfg.Protection.AutoBlock.BlockList = removeIPListEntry(cfg.Protection.AutoBlock.BlockList, ip)
	case "block":
		if cfg.Protection.AutoBlock.EnableExpiration && cfg.Protection.AutoBlock.UnblockAfterDays > 0 {
			entry.ExpiresAt = now.Add(time.Duration(cfg.Protection.AutoBlock.UnblockAfterDays) * 24 * time.Hour).Format(time.RFC3339)
		}
		cfg.Protection.AutoBlock.BlockList = upsertIPListEntry(cfg.Protection.AutoBlock.BlockList, entry)
		cfg.Protection.AutoBlock.AllowList = removeIPListEntry(cfg.Protection.AutoBlock.AllowList, ip)
	default:
		return SecurityConfig{}, fmt.Errorf("invalid list type %q (expected allow or block)", listType)
	}
	return m.UpdateSecurityConfig(cfg)
}

// RemoveAutoBlockEntry removes an IP/CIDR entry (or all entries if clearAll is true) from allow or block list.
func (m *Manager) RemoveAutoBlockEntry(listType, ip string, clearAll bool) (SecurityConfig, error) {
	cfg := m.GetSecurityConfig()
	ip = strings.TrimSpace(ip)
	switch strings.ToLower(strings.TrimSpace(listType)) {
	case "allow":
		if clearAll {
			cfg.Protection.AutoBlock.AllowList = []IPListEntry{}
		} else {
			cfg.Protection.AutoBlock.AllowList = removeIPListEntry(cfg.Protection.AutoBlock.AllowList, ip)
		}
	case "block":
		if clearAll {
			cfg.Protection.AutoBlock.BlockList = []IPListEntry{}
		} else {
			cfg.Protection.AutoBlock.BlockList = removeIPListEntry(cfg.Protection.AutoBlock.BlockList, ip)
		}
		m.mu.Lock()
		if clearAll {
			m.failedLoginsByIP = nil
		} else if ip != "" && m.failedLoginsByIP != nil {
			delete(m.failedLoginsByIP, ip)
		}
		m.mu.Unlock()
	default:
		return SecurityConfig{}, fmt.Errorf("invalid list type %q (expected allow or block)", listType)
	}
	return m.UpdateSecurityConfig(cfg)
}

func upsertIPListEntry(list []IPListEntry, entry IPListEntry) []IPListEntry {
	for i := range list {
		if strings.EqualFold(list[i].IP, entry.IP) {
			list[i] = entry
			return list
		}
	}
	return append(list, entry)
}

func removeIPListEntry(list []IPListEntry, ip string) []IPListEntry {
	out := make([]IPListEntry, 0, len(list))
	for _, item := range list {
		if strings.EqualFold(item.IP, ip) || MatchIPOrCIDR(ip, item.IP) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (m *Manager) pruneExpiredBlockListLocked(now time.Time) bool {
	if m.securityCfg == nil {
		return false
	}
	bl := m.securityCfg.Protection.AutoBlock.BlockList
	if len(bl) == 0 {
		return false
	}
	kept := make([]IPListEntry, 0, len(bl))
	changed := false
	for _, entry := range bl {
		if entry.ExpiresAt != "" {
			if exp, err := time.Parse(time.RFC3339, entry.ExpiresAt); err == nil && now.After(exp) {
				changed = true
				continue
			}
		}
		kept = append(kept, entry)
	}
	if changed {
		m.securityCfg.Protection.AutoBlock.BlockList = kept
	}
	return changed
}

func (m *Manager) isIPAllowListedLocked(ip string) bool {
	if ip == "" || ip == "unknown" || ip == "unix" {
		return false
	}
	cfg := m.securityConfigLocked()
	for _, entry := range cfg.Protection.AutoBlock.AllowList {
		if MatchIPOrCIDR(ip, entry.IP) {
			return true
		}
	}
	return false
}

func (m *Manager) isIPBlockedLocked(ip string, now time.Time) bool {
	if ip == "" || ip == "unknown" || ip == "unix" {
		return false
	}
	m.pruneExpiredBlockListLocked(now)
	if m.isIPAllowListedLocked(ip) {
		return false
	}
	cfg := m.securityConfigLocked()
	if !cfg.Protection.AutoBlock.Enabled {
		return false
	}
	for _, entry := range cfg.Protection.AutoBlock.BlockList {
		if MatchIPOrCIDR(ip, entry.IP) {
			return true
		}
	}
	return false
}

// CheckLoginAllowed checks whether clientIP is permitted to attempt login.
func (m *Manager) CheckLoginAllowed(clientIP string) bool {
	_ = m.ensureSecurityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.isIPBlockedLocked(strings.TrimSpace(clientIP), time.Now().UTC())
}

// CheckStage1UnlockAllowed checks whether clientIP is permitted to attempt Stage 1 unlock.
func (m *Manager) CheckStage1UnlockAllowed(clientIP string) bool {
	_ = m.ensureSecurityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	ip := strings.TrimSpace(clientIP)
	now := time.Now().UTC()
	if m.isIPBlockedLocked(ip, now) {
		return false
	}
	return len(pruneTimestamps(m.failedUnlockByIP[ip], now.Add(-60*time.Second))) < 3
}

// RecordFailedStage1Unlock records a failed Stage 1 unlock attempt and returns true when throttled.
func (m *Manager) RecordFailedStage1Unlock(clientIP string) bool {
	_ = m.ensureSecurityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	ip := strings.TrimSpace(clientIP)
	if ip == "" || ip == "unknown" || ip == "unix" || m.isIPAllowListedLocked(ip) {
		return false
	}
	now := time.Now().UTC()
	if m.failedUnlockByIP == nil {
		m.failedUnlockByIP = make(map[string][]time.Time)
	}
	recent := append(pruneTimestamps(m.failedUnlockByIP[ip], now.Add(-60*time.Second)), now)
	m.failedUnlockByIP[ip] = recent
	if m.locked {
		_, _ = m.recordFailedIPAttemptLocked(ip, now)
	}
	return len(recent) >= 3
}

// CheckVerifyPasswordAllowed checks whether (username, clientIP) is within the verify-password rate limit.
func (m *Manager) CheckVerifyPasswordAllowed(username, clientIP string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(strings.TrimSpace(username)) + "|" + strings.TrimSpace(clientIP)
	return len(pruneTimestamps(m.failedVerifyByKey[key], time.Now().UTC().Add(-60*time.Second))) < 3
}

// RecordFailedVerifyPassword records a failed verify-password attempt.
func (m *Manager) RecordFailedVerifyPassword(username, clientIP string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failedVerifyByKey == nil {
		m.failedVerifyByKey = make(map[string][]time.Time)
	}
	key := strings.ToLower(strings.TrimSpace(username)) + "|" + strings.TrimSpace(clientIP)
	now := time.Now().UTC()
	m.failedVerifyByKey[key] = append(pruneTimestamps(m.failedVerifyByKey[key], now.Add(-60*time.Second)), now)
}

// ClearFailedVerifyPassword clears failed verify-password attempts after a successful verification.
func (m *Manager) ClearFailedVerifyPassword(username, clientIP string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failedVerifyByKey == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(username)) + "|" + strings.TrimSpace(clientIP)
	delete(m.failedVerifyByKey, key)
}

func pruneTimestamps(items []time.Time, cutoff time.Time) []time.Time {
	out := make([]time.Time, 0, len(items))
	for _, ts := range items {
		if ts.After(cutoff) {
			out = append(out, ts)
		}
	}
	return out
}

func (m *Manager) recordFailedIPAttemptLocked(ip string, now time.Time) (newlyBlocked bool, updatedCfg *SecurityConfig) {
	ip = strings.TrimSpace(ip)
	if ip == "" || ip == "unknown" || ip == "unix" || m.isIPAllowListedLocked(ip) {
		return false, nil
	}
	cfg := m.securityConfigLocked()
	if !cfg.Protection.AutoBlock.Enabled {
		return false, nil
	}
	if m.failedLoginsByIP == nil {
		m.failedLoginsByIP = make(map[string][]time.Time)
	}
	cutoff := now.Add(-time.Duration(cfg.Protection.AutoBlock.WithinMinutes) * time.Minute)
	recent := m.failedLoginsByIP[ip]
	pruned := make([]time.Time, 0, len(recent)+1)
	for _, ts := range recent {
		if ts.After(cutoff) {
			pruned = append(pruned, ts)
		}
	}
	pruned = append(pruned, now)
	if len(pruned) >= cfg.Protection.AutoBlock.LoginAttempts {
		delete(m.failedLoginsByIP, ip)
		entry := IPListEntry{
			IP:          ip,
			Description: "Auto-blocked after failed login attempts",
			CreatedAt:   now.Format(time.RFC3339),
			Source:      "auto",
		}
		if cfg.Protection.AutoBlock.EnableExpiration && cfg.Protection.AutoBlock.UnblockAfterDays > 0 {
			entry.ExpiresAt = now.Add(time.Duration(cfg.Protection.AutoBlock.UnblockAfterDays) * 24 * time.Hour).Format(time.RFC3339)
		}
		cfg.Protection.AutoBlock.BlockList = upsertIPListEntry(cfg.Protection.AutoBlock.BlockList, entry)
		cp := cloneSecurityConfig(cfg)
		m.securityCfg = &cp
		cpOut := cloneSecurityConfig(cp)
		return true, &cpOut
	}
	m.failedLoginsByIP[ip] = pruned
	return false, nil
}

func (m *Manager) isAccountBlockedLocked(username string, now time.Time) bool {
	cfg := m.securityConfigLocked()
	if !cfg.Account.EnableAccountProtection {
		return false
	}
	if m.blockedAccountsUntil == nil {
		return false
	}
	until, ok := m.blockedAccountsUntil[strings.ToLower(username)]
	if !ok {
		return false
	}
	if now.After(until) {
		delete(m.blockedAccountsUntil, strings.ToLower(username))
		return false
	}
	return true
}

func (m *Manager) recordFailedAccountAttemptLocked(username string, now time.Time) {
	cfg := m.securityConfigLocked()
	if !cfg.Account.EnableAccountProtection || username == "" {
		return
	}
	key := strings.ToLower(username)
	if m.failedAccountLogins == nil {
		m.failedAccountLogins = make(map[string][]time.Time)
	}
	cutoff := now.Add(-time.Duration(cfg.Account.AccountUntrustedWithinMin) * time.Minute)
	var pruned []time.Time
	for _, ts := range m.failedAccountLogins[key] {
		if ts.After(cutoff) {
			pruned = append(pruned, ts)
		}
	}
	pruned = append(pruned, now)
	if len(pruned) >= cfg.Account.AccountUntrustedAttempts {
		delete(m.failedAccountLogins, key)
		if m.blockedAccountsUntil == nil {
			m.blockedAccountsUntil = make(map[string]time.Time)
		}
		m.blockedAccountsUntil[key] = now.Add(time.Duration(cfg.Account.AccountUntrustedBlockMin) * time.Minute)
		return
	}
	m.failedAccountLogins[key] = pruned
}

func (m *Manager) is2FAEnforcedForUserLocked(user *UserRecord, iu *IdentityUser) bool {
	if user == nil {
		return false
	}
	cfg := m.securityConfigLocked()
	if !cfg.Account.Enforce2FA {
		return false
	}
	isAdmin := strings.EqualFold(user.Role, "admin")
	var groups []string
	if iu != nil {
		groups = iu.Groups
		if slices.ContainsFunc(groups, func(g string) bool { return strings.EqualFold(g, "administrators") }) {
			isAdmin = true
		}
	}
	switch cfg.Account.Enforce2FAScope {
	case "all":
		return true
	case "administrators":
		return isAdmin
	case "specific":
		for _, u := range cfg.Account.Enforce2FAUsers {
			if strings.EqualFold(u, user.Username) {
				return true
			}
		}
		for _, g := range cfg.Account.Enforce2FAGroups {
			if slices.ContainsFunc(groups, func(ug string) bool { return strings.EqualFold(ug, g) }) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func trusted2FASecretMaterial(iu *IdentityUser) string {
	if iu == nil {
		return ""
	}
	return fmt.Sprintf("%s:%d", iu.TwoFASecret, iu.Trusted2FAGen)
}

// BuildTrusted2FATokenForUser issues a trusted-device 2FA token if username has 2FA enabled.
func (m *Manager) BuildTrusted2FATokenForUser(username string) (string, bool) {
	_ = m.ensureIdentityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	iu := m.findIdentityUserLocked(strings.TrimSpace(username))
	if iu == nil || !iu.TwoFAEnabled || iu.TwoFASecret == "" {
		return "", false
	}
	return m.BuildTrusted2FAToken(iu.Username, trusted2FASecretMaterial(iu)), true
}

// BuildTrusted2FAToken computes a signed cookie token allowing a user to skip 2FA on a trusted device.
func (m *Manager) BuildTrusted2FAToken(username, secret string) string {
	key := m.trustedDeviceHMACKeyLocked()
	exp := time.Now().UTC().Add(defaultTrusted2FADays * 24 * time.Hour).Unix()
	payload := fmt.Sprintf("%s|%d|%x", username, exp, sha256.Sum256([]byte(secret)))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return fmt.Sprintf("%s|%x", payload, mac.Sum(nil))
}

// ValidateTrusted2FAToken verifies whether token grants 2FA device trust for username+secret.
func (m *Manager) ValidateTrusted2FAToken(token, username, secret string) bool {
	if token == "" || username == "" || secret == "" {
		return false
	}
	parts := strings.Split(token, "|")
	if len(parts) != 4 || parts[0] != username {
		return false
	}
	expUnix, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().UTC().Unix() > expUnix {
		return false
	}
	expectedSec := fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))
	if parts[2] != expectedSec {
		return false
	}
	payload := strings.Join(parts[:3], "|")
	mac := hmac.New(sha256.New, m.trustedDeviceHMACKeyLocked())
	mac.Write([]byte(payload))
	expectedMAC := fmt.Sprintf("%x", mac.Sum(nil))
	return hmac.Equal([]byte(parts[3]), []byte(expectedMAC))
}

func (m *Manager) trustedDeviceHMACKeyLocked() []byte {
	sum := sha256.Sum256([]byte("puqnas-2fa-trust:" + m.nodeID + ":" + m.masterKey))
	return sum[:]
}

// BuildNFTRuleset generates an atomic nftables script for table inet puqnas_fw.
func BuildNFTRuleset(fw FirewallConfig, dos DoSConfig) string {
	if !fw.Enabled && !dos.Enabled {
		return "table inet puqnas_fw\ndelete table inet puqnas_fw\n"
	}

	var profile *FirewallProfile
	for i := range fw.Profiles {
		if fw.Profiles[i].Name == fw.ActiveProfile {
			profile = &fw.Profiles[i]
			break
		}
	}
	if profile == nil && len(fw.Profiles) > 0 {
		profile = &fw.Profiles[0]
	}

	policy := "accept"
	if fw.Enabled && profile != nil && profile.DefaultPolicy == "deny" {
		policy = "drop"
	}

	var b strings.Builder
	b.WriteString("table inet puqnas_fw\n")
	b.WriteString("delete table inet puqnas_fw\n")
	b.WriteString("table inet puqnas_fw {\n")
	b.WriteString("  chain input {\n")
	fmt.Fprintf(&b, "    type filter hook input priority 0; policy %s;\n", policy)
	b.WriteString("    iifname \"lo\" accept\n")
	b.WriteString("    ct state established,related accept\n")
	b.WriteString("    ct state invalid drop\n")

	if dos.Enabled {
		if dos.EnableICMPFloodProtection {
			b.WriteString("    ip protocol icmp limit rate over 20/second burst 40 packets drop\n")
			b.WriteString("    ip6 nexthdr ipv6-icmp limit rate over 20/second burst 40 packets drop\n")
		}
		if dos.EnableSYNFloodProtection {
			b.WriteString("    tcp flags syn / fin,syn,rst,ack limit rate over 200/second burst 400 packets drop\n")
		}
	}

	if fw.Enabled && profile != nil {
		for _, rule := range profile.Rules {
			if !rule.Enabled {
				continue
			}
			line := formatNFTRule(rule)
			if line != "" {
				b.WriteString("    ")
				b.WriteString(line)
				b.WriteByte('\n')
			}
		}
	}

	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}

func formatNFTRule(rule FirewallRule) string {
	var parts []string
	if iface := strings.TrimSpace(rule.Interface); iface != "" && !strings.EqualFold(iface, "all") {
		parts = append(parts, fmt.Sprintf("iifname %q", iface))
	}
	if src := strings.TrimSpace(rule.SourceIP); src != "" && !strings.EqualFold(src, "all") {
		if strings.Contains(src, ":") {
			parts = append(parts, "ip6 saddr "+src)
		} else {
			parts = append(parts, "ip saddr "+src)
		}
	}
	proto := strings.ToLower(strings.TrimSpace(rule.Protocol))
	ports := normalizeNFTPortSet(rule.Ports)
	switch proto {
	case "icmp":
		parts = append(parts, "meta l4proto { icmp, ipv6-icmp }")
	case "tcp", "udp":
		if ports != "" {
			parts = append(parts, fmt.Sprintf("%s dport %s", proto, ports))
		} else {
			parts = append(parts, "meta l4proto "+proto)
		}
	default:
		if ports != "" {
			parts = append(parts, "th dport "+ports)
		}
	}

	act := "accept"
	if strings.EqualFold(rule.Action, "deny") {
		act = "drop"
	}
	parts = append(parts, act)
	return strings.Join(parts, " ")
}

func normalizeNFTPortSet(ports string) string {
	raw := strings.TrimSpace(ports)
	if raw == "" || strings.EqualFold(raw, "all") {
		return ""
	}
	tokens := strings.Split(raw, ",")
	cleaned := make([]string, 0, len(tokens))
	for _, t := range tokens {
		s := strings.TrimSpace(t)
		if s == "" {
			continue
		}
		cleaned = append(cleaned, s)
	}
	if len(cleaned) == 0 {
		return ""
	}
	if len(cleaned) == 1 {
		return cleaned[0]
	}
	return "{ " + strings.Join(cleaned, ", ") + " }"
}

func applySystemFirewall(fw FirewallConfig, dos DoSConfig) error {
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		if !fw.Enabled && !dos.Enabled {
			return nil
		}
		return fmt.Errorf("nft binary not found: %w", err)
	}
	if dos.Enabled && dos.EnableSYNFloodProtection {
		_ = os.WriteFile("/proc/sys/net/ipv4/tcp_syncookies", []byte("1\n"), 0o644)
	}
	script := BuildNFTRuleset(fw, dos)
	cmd := exec.Command(nftBin, "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nftables apply failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// EvaluateServiceFirewallStatus returns "Allowed" or "Denied" for a service port under active firewall rules.
func EvaluateServiceFirewallStatus(fw FirewallConfig, proto string, port int) string {
	if !fw.Enabled {
		return "Allowed"
	}
	var profile *FirewallProfile
	for i := range fw.Profiles {
		if fw.Profiles[i].Name == fw.ActiveProfile {
			profile = &fw.Profiles[i]
			break
		}
	}
	if profile == nil && len(fw.Profiles) > 0 {
		profile = &fw.Profiles[0]
	}
	if profile == nil {
		return "Allowed"
	}

	normProto := strings.ToLower(strings.TrimSpace(proto))
	if normProto == "https" {
		normProto = "tcp"
	}
	for _, rule := range profile.Rules {
		if !rule.Enabled {
			continue
		}
		if !firewallProtoMatches(rule.Protocol, normProto) {
			continue
		}
		if !firewallPortMatches(rule.Ports, port) {
			continue
		}
		if strings.EqualFold(rule.Action, "deny") {
			return "Denied"
		}
		return "Allowed"
	}
	if strings.EqualFold(profile.DefaultPolicy, "deny") {
		return "Denied"
	}
	return "Allowed"
}

func firewallProtoMatches(ruleProto, svcProto string) bool {
	rp := strings.ToLower(strings.TrimSpace(ruleProto))
	if rp == "" || rp == "all" {
		return true
	}
	return strings.Contains(strings.ToLower(svcProto), rp)
}

func firewallPortMatches(rulePorts string, port int) bool {
	raw := strings.TrimSpace(rulePorts)
	if raw == "" || strings.EqualFold(raw, "all") {
		return true
	}
	for _, tok := range strings.Split(raw, ",") {
		t := strings.TrimSpace(tok)
		if t == "" {
			continue
		}
		if parts := strings.SplitN(t, "-", 2); len(parts) == 2 {
			lo, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			hi, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err1 == nil && err2 == nil && port >= lo && port <= hi {
				return true
			}
			continue
		}
		if p, err := strconv.Atoi(t); err == nil && p == port {
			return true
		}
	}
	return false
}

// ReadKernelVulnerabilities reads CPU mitigation status from sysfs when available.
func ReadKernelVulnerabilities() map[string]string {
	out := make(map[string]string)
	entries, err := os.ReadDir("/sys/devices/system/cpu/vulnerabilities")
	if err != nil {
		return out
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join("/sys/devices/system/cpu/vulnerabilities", ent.Name())); err == nil {
			out[ent.Name()] = strings.TrimSpace(string(raw))
		}
	}
	return out
}
