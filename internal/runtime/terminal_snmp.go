// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const (
	terminalSNMPVaultFile = "terminal-snmp.json"
	sshHostKeyVaultFile   = "ssh-host-ed25519.key"
	sshRunDir             = "/run/puqnas/ssh"
	sshConfPath           = "/run/puqnas/ssh/sshd_config"
	sshHostKeyPath        = "/run/puqnas/ssh/ssh_host_ed25519_key"
	sshLogPath            = "/var/log/puqnas/ssh.log"
	snmpRunDir            = "/run/puqnas/snmp"
	snmpConfPath          = "/run/puqnas/snmp/snmpd.conf"
	snmpLogPath           = "/var/log/puqnas/snmpd.log"
)

// PreferredSSHShell returns the interactive login shell path available in the rootfs.
func PreferredSSHShell() string {
	if info, err := os.Stat("/bin/bash"); err == nil && !info.IsDir() {
		return "/bin/bash"
	}
	return "/bin/sh"
}

func (m *Manager) ensureSSHHostKey() error {
	return m.ensureSSHHostKeyAt(sshRunDir, sshHostKeyPath)
}

func (m *Manager) ensureSSHHostKeyAt(runDir, keyPath string) error {
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	if raw, err := m.ReadVaultFile(sshHostKeyVaultFile); err == nil && len(raw) > 0 {
		writeFileTempReplace(keyPath, raw, 0o600)
		return os.Chmod(keyPath, 0o600)
	}
	_ = os.Remove(keyPath)
	_ = os.Remove(keyPath + ".pub")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", keyPath).CombinedOutput(); err != nil {
		return fmt.Errorf("generate SSH host key: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = os.Chmod(keyPath, 0o600)
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	return m.WriteVaultFile(sshHostKeyVaultFile, raw)
}

// TerminalSNMPConfig stores TASK-012 SSH & SNMP configuration inside vault.luks.
// Insecure Telnet is intentionally omitted per PUQ-NAS security baseline.
type TerminalSNMPConfig struct {
	SSHEnabled             bool   `json:"ssh_enabled"`
	SSHPort                int    `json:"ssh_port"`
	SSHCipherProfile       string `json:"ssh_cipher_profile"` // high | medium | custom
	SSHCiphers             string `json:"ssh_ciphers,omitempty"`
	SSHKexAlgorithms       string `json:"ssh_kex_algorithms,omitempty"`
	SSHMACs                string `json:"ssh_macs,omitempty"`
	ProhibitConsolePort    bool   `json:"prohibit_console_port"`
	RootSSHKeyLogin        bool   `json:"root_ssh_key_login"`
	AllowUserSSHKeys       *bool  `json:"allow_user_ssh_keys,omitempty"`
	SSHDisablePasswordAuth bool   `json:"ssh_disable_password_auth"`

	SNMPEnabled           bool   `json:"snmp_enabled"`
	SNMPv1v2Enabled       bool   `json:"snmp_v1v2_enabled"`
	SNMPCommunity         string `json:"snmp_community,omitempty"`
	SNMPv3Enabled         bool   `json:"snmp_v3_enabled"`
	SNMPv3Username        string `json:"snmp_v3_username,omitempty"`
	SNMPv3AuthProtocol    string `json:"snmp_v3_auth_protocol,omitempty"` // MD5 | SHA1 | SHA256
	SNMPv3AuthPassword    string `json:"snmp_v3_auth_password,omitempty"`
	SNMPv3PrivacyEnabled  bool   `json:"snmp_v3_privacy_enabled"`
	SNMPv3PrivProtocol    string `json:"snmp_v3_priv_protocol,omitempty"` // DES | AES
	SNMPv3PrivPassword    string `json:"snmp_v3_priv_password,omitempty"`
	DeviceName            string `json:"device_name,omitempty"`
	DeviceLocation        string `json:"device_location,omitempty"`
	DeviceContact         string `json:"device_contact,omitempty"`
}

// IsAllowUserSSHKeys returns whether users are permitted to manage personal SSH keys (default true).
func (c TerminalSNMPConfig) IsAllowUserSSHKeys() bool {
	if c.AllowUserSSHKeys == nil {
		return true
	}
	return *c.AllowUserSSHKeys
}

// TerminalSNMPStatus reports saved configuration alongside live sshd/snmpd runtime state.
type TerminalSNMPStatus struct {
	Config          TerminalSNMPConfig `json:"config"`
	SSHRunning      bool               `json:"ssh_running"`
	SNMPRunning     bool               `json:"snmp_running"`
	SSHError        string             `json:"ssh_error,omitempty"`
	SNMPError       string             `json:"snmp_error,omitempty"`
	AllowedSSHUsers []string           `json:"allowed_ssh_users"`
	RootSSHKeyCount int                `json:"root_ssh_key_count"`
}

type managedDaemon struct {
	opMu       sync.Mutex // serializes start, reload, and stop lifecycle operations
	mu         sync.Mutex // guards status fields for non-blocking reads
	cmd        *exec.Cmd
	doneCh     chan error
	running    bool
	lastErr    string
	sigKey     string
	restartKey string
}

func (d *managedDaemon) isProcessAliveLocked() bool {
	if !d.running || d.cmd == nil || d.cmd.Process == nil {
		return false
	}
	if err := syscall.Kill(d.cmd.Process.Pid, 0); err != nil {
		return false
	}
	return true
}

func (d *managedDaemon) status() (bool, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.running && !d.isProcessAliveLocked() {
		d.running = false
	}
	return d.running, d.lastErr
}

func (d *managedDaemon) isRunning() bool {
	running, _ := d.status()
	return running
}

func (d *managedDaemon) stop() {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	d.stopLocked(true)
}

func (d *managedDaemon) stopLocked(clearErr bool) {
	d.mu.Lock()
	cmd := d.cmd
	doneCh := d.doneCh
	d.cmd = nil
	d.doneCh = nil
	d.running = false
	d.sigKey = ""
	d.restartKey = ""
	if clearErr {
		d.lastErr = ""
	}
	d.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		pgid, err := syscall.Getpgid(cmd.Process.Pid)
		if err == nil && pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
		} else {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		exited := false
		if doneCh != nil {
			select {
			case <-doneCh:
				exited = true
			case <-time.After(1500 * time.Millisecond):
			}
		} else {
			time.Sleep(150 * time.Millisecond)
		}
		if !exited {
			if err == nil && pgid > 0 {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			} else {
				_ = cmd.Process.Kill()
			}
			if doneCh != nil {
				select {
				case <-doneCh:
				case <-time.After(500 * time.Millisecond):
				}
			}
		}
	}
}

func formatDaemonStartError(binBase, logExcerpt string, waitErr error) string {
	msg := strings.TrimSpace(logExcerpt)
	if msg == "" {
		msg = fmt.Sprintf("%s exited immediately: %v", binBase, waitErr)
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "address already in use") ||
		strings.Contains(lower, "cannot bind any address") ||
		strings.Contains(lower, "error opening specified endpoint") {
		if strings.Contains(binBase, "sshd") {
			msg += " — Hint: port is already in use; choose a different SSH port (e.g. 2222 if SFTP occupies 22) or stop the conflicting service."
		} else if strings.Contains(binBase, "snmpd") {
			msg += " — Hint: UDP port 161 is already in use; stop the conflicting SNMP agent."
		}
	}
	return msg
}

func readLogSince(path string, offset int64, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	size := info.Size()
	if offset < 0 || offset > size {
		offset = 0
	}
	if size-offset > maxBytes {
		offset = size - maxBytes
	}
	if _, err := f.Seek(offset, 0); err != nil {
		return readLogTail(path, maxBytes)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return readLogTail(path, maxBytes)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return strings.TrimSpace(strings.Join(lines, " | "))
}

func (d *managedDaemon) startOrReload(bin string, args []string, logFile string, restartKey string, sigKey string) error {
	d.opMu.Lock()
	defer d.opMu.Unlock()

	d.mu.Lock()
	alive := d.isProcessAliveLocked()
	curSig := d.sigKey
	curRestart := d.restartKey
	curCmd := d.cmd
	curDone := d.doneCh
	d.mu.Unlock()

	if alive && curSig == sigKey {
		return nil
	}
	if alive && restartKey != "" && curRestart == restartKey && curCmd != nil && curCmd.Process != nil {
		if err := curCmd.Process.Signal(syscall.SIGHUP); err == nil {
			reloaded := true
			if curDone != nil {
				select {
				case <-curDone:
					reloaded = false
				case <-time.After(150 * time.Millisecond):
				}
			} else {
				time.Sleep(100 * time.Millisecond)
			}
			if reloaded && syscall.Kill(curCmd.Process.Pid, 0) == nil {
				d.mu.Lock()
				if d.cmd == curCmd {
					d.sigKey = sigKey
					d.lastErr = ""
				}
				d.mu.Unlock()
				return nil
			}
		}
	}

	d.stopLocked(false)

	_ = os.MkdirAll(filepath.Dir(logFile), 0o755)
	var logOffset int64
	if st, err := os.Stat(logFile); err == nil {
		logOffset = st.Size()
	}
	lf, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		d.mu.Lock()
		d.lastErr = err.Error()
		d.mu.Unlock()
		return err
	}

	cmd := exec.Command(bin, args...)
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		d.mu.Lock()
		d.lastErr = err.Error()
		d.mu.Unlock()
		return err
	}

	doneCh := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		_ = lf.Close()
		doneCh <- waitErr
		close(doneCh)
		d.mu.Lock()
		if d.cmd == cmd {
			d.running = false
			d.cmd = nil
			d.doneCh = nil
			d.sigKey = ""
			d.restartKey = ""
			if waitErr != nil {
				d.lastErr = waitErr.Error()
			}
		}
		d.mu.Unlock()
	}()

	// Wait briefly to catch immediate bind/config failures (e.g., port already in use).
	select {
	case waitErr := <-doneCh:
		excerpt := readLogSince(logFile, logOffset, 1024)
		if excerpt == "" {
			excerpt = readLogTail(logFile, 400)
		}
		msg := formatDaemonStartError(filepath.Base(bin), excerpt, waitErr)
		d.mu.Lock()
		d.cmd = nil
		d.doneCh = nil
		d.running = false
		d.sigKey = ""
		d.restartKey = ""
		d.lastErr = msg
		d.mu.Unlock()
		return errors.New(msg)
	case <-time.After(250 * time.Millisecond):
	}

	d.mu.Lock()
	d.cmd = cmd
	d.doneCh = doneCh
	d.running = true
	d.lastErr = ""
	d.sigKey = sigKey
	d.restartKey = restartKey
	d.mu.Unlock()
	return nil
}

func readLogTail(path string, maxBytes int64) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if int64(len(b)) > maxBytes {
		b = b[len(b)-int(maxBytes):]
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) == 0 {
		return ""
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

func defaultTerminalSNMPConfig(hostname string) TerminalSNMPConfig {
	h := strings.TrimSpace(hostname)
	if h == "" {
		h = "puqnas"
	}
	return TerminalSNMPConfig{
		SSHEnabled:          false,
		SSHPort:             22,
		SSHCipherProfile:    "high",
		SSHCiphers:          "chacha20-poly1305@openssh.com,aes256-gcm@openssh.com,aes128-gcm@openssh.com",
		SSHKexAlgorithms:    "curve25519-sha256,curve25519-sha256@libssh.org,diffie-hellman-group-exchange-sha256",
		SSHMACs:             "hmac-sha2-512-etm@openssh.com,hmac-sha2-256-etm@openssh.com",
		ProhibitConsolePort: false,
		SNMPEnabled:         false,
		SNMPv1v2Enabled:     false,
		SNMPCommunity:       "public",
		SNMPv3Enabled:       false,
		SNMPv3AuthProtocol:  "SHA256",
		SNMPv3PrivProtocol:  "AES",
		DeviceName:          h,
	}
}

var (
	openSSHTokenRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+@=-]*$`)
	sshQueryCacheMu     sync.Mutex
	sshQueryCacheByKind = map[string]map[string]bool{}
)

func querySupportedSSHAlgorithms(kind string) map[string]bool {
	sshQueryCacheMu.Lock()
	if cached, ok := sshQueryCacheByKind[kind]; ok {
		sshQueryCacheMu.Unlock()
		return cached
	}
	sshQueryCacheMu.Unlock()

	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		return nil
	}
	out, err := exec.Command(sshBin, "-Q", kind).CombinedOutput()
	if err != nil {
		return nil
	}
	set := make(map[string]bool)
	for _, ln := range strings.Split(string(out), "\n") {
		tok := strings.TrimSpace(ln)
		if tok != "" {
			set[tok] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	sshQueryCacheMu.Lock()
	sshQueryCacheByKind[kind] = set
	sshQueryCacheMu.Unlock()
	return set
}

func validateOpenSSHAlgorithmList(field, raw, queryKind string, enforceQuery bool) (string, error) {
	cleaned, err := ValidateSingleLineField(field, raw, 1024)
	if err != nil {
		return "", err
	}
	if cleaned == "" {
		return "", nil
	}
	supported := querySupportedSSHAlgorithms(queryKind)
	parts := strings.Split(cleaned, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s contains an empty algorithm entry", field)}
		}
		if !openSSHTokenRe.MatchString(tok) {
			return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s contains invalid OpenSSH algorithm token %q", field, tok)}
		}
		if enforceQuery && len(supported) > 0 && !supported[tok] {
			return "", &FieldValidationError{Field: field, Message: fmt.Sprintf("%s contains unsupported OpenSSH %s %q", field, queryKind, tok)}
		}
		out = append(out, tok)
	}
	return strings.Join(out, ","), nil
}

func hasAnySpaceOrQuote(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || r == '"' || r == '\'' {
			return true
		}
	}
	return false
}

// ValidateTerminalSNMPConfig validates and normalizes SSH and SNMP settings.
func ValidateTerminalSNMPConfig(in TerminalSNMPConfig) (TerminalSNMPConfig, error) {
	cfg := in
	if cfg.SSHPort == 0 {
		cfg.SSHPort = 22
	}
	if cfg.SSHPort < 1 || cfg.SSHPort > 65535 {
		return cfg, &FieldValidationError{Field: "ssh_port", Message: "SSH port must be between 1 and 65535"}
	}
	if ContainsControlChars(cfg.SSHCipherProfile) {
		return cfg, &FieldValidationError{Field: "ssh_cipher_profile", Message: "ssh_cipher_profile must not contain control characters"}
	}
	switch strings.ToLower(strings.TrimSpace(cfg.SSHCipherProfile)) {
	case "", "high":
		cfg.SSHCipherProfile = "high"
	case "medium", "custom":
		cfg.SSHCipherProfile = strings.ToLower(strings.TrimSpace(cfg.SSHCipherProfile))
	default:
		return cfg, &FieldValidationError{Field: "ssh_cipher_profile", Message: fmt.Sprintf("invalid SSH security level %q", cfg.SSHCipherProfile)}
	}

	var err error
	enforceSSHQ := cfg.SSHCipherProfile == "custom"
	if cfg.SSHCiphers, err = validateOpenSSHAlgorithmList("ssh_ciphers", cfg.SSHCiphers, "cipher", enforceSSHQ); err != nil {
		return cfg, err
	}
	if cfg.SSHKexAlgorithms, err = validateOpenSSHAlgorithmList("ssh_kex_algorithms", cfg.SSHKexAlgorithms, "kex", enforceSSHQ); err != nil {
		return cfg, err
	}
	if cfg.SSHMACs, err = validateOpenSSHAlgorithmList("ssh_macs", cfg.SSHMACs, "mac", enforceSSHQ); err != nil {
		return cfg, err
	}

	if cfg.SNMPCommunity, err = ValidateSingleLineField("snmp_community", cfg.SNMPCommunity, 128); err != nil {
		return cfg, err
	}
	if cfg.SNMPCommunity != "" && hasAnySpaceOrQuote(cfg.SNMPCommunity) {
		return cfg, &FieldValidationError{Field: "snmp_community", Message: "SNMP community must not contain spaces or quotes"}
	}
	if cfg.SNMPv3Username, err = ValidateSingleLineField("snmp_v3_username", cfg.SNMPv3Username, 128); err != nil {
		return cfg, err
	}
	if cfg.SNMPv3Username != "" && hasAnySpaceOrQuote(cfg.SNMPv3Username) {
		return cfg, &FieldValidationError{Field: "snmp_v3_username", Message: "SNMPv3 username must not contain spaces or quotes"}
	}
	if ContainsControlChars(cfg.SNMPv3AuthProtocol) {
		return cfg, &FieldValidationError{Field: "snmp_v3_auth_protocol", Message: "snmp_v3_auth_protocol must not contain control characters"}
	}
	if ContainsControlChars(cfg.SNMPv3AuthPassword) {
		return cfg, &FieldValidationError{Field: "snmp_v3_auth_password", Message: "SNMPv3 authentication password must not contain control characters"}
	}
	if ContainsControlChars(cfg.SNMPv3PrivProtocol) {
		return cfg, &FieldValidationError{Field: "snmp_v3_priv_protocol", Message: "snmp_v3_priv_protocol must not contain control characters"}
	}
	if ContainsControlChars(cfg.SNMPv3PrivPassword) {
		return cfg, &FieldValidationError{Field: "snmp_v3_priv_password", Message: "SNMPv3 privacy password must not contain control characters"}
	}
	if cfg.DeviceName, err = ValidateSingleLineField("device_name", cfg.DeviceName, 128); err != nil {
		return cfg, err
	}
	if cfg.DeviceLocation, err = ValidateSingleLineField("device_location", cfg.DeviceLocation, 255); err != nil {
		return cfg, err
	}
	if cfg.DeviceContact, err = ValidateSingleLineField("device_contact", cfg.DeviceContact, 255); err != nil {
		return cfg, err
	}

	if cfg.SNMPEnabled {
		if !cfg.SNMPv1v2Enabled && !cfg.SNMPv3Enabled {
			return cfg, &FieldValidationError{Field: "snmp_enabled", Message: "enable at least one SNMP protocol version (v1/v2c or v3)"}
		}
		if cfg.SNMPv1v2Enabled && cfg.SNMPCommunity == "" {
			return cfg, &FieldValidationError{Field: "snmp_community", Message: "SNMPv1/v2c community string is required"}
		}
		if cfg.SNMPv3Enabled {
			if cfg.SNMPv3Username == "" {
				return cfg, &FieldValidationError{Field: "snmp_v3_username", Message: "SNMPv3 username is required"}
			}
			switch strings.ToUpper(strings.TrimSpace(cfg.SNMPv3AuthProtocol)) {
			case "", "SHA256":
				cfg.SNMPv3AuthProtocol = "SHA256"
			case "MD5", "SHA1":
				cfg.SNMPv3AuthProtocol = strings.ToUpper(strings.TrimSpace(cfg.SNMPv3AuthProtocol))
			default:
				return cfg, &FieldValidationError{Field: "snmp_v3_auth_protocol", Message: fmt.Sprintf("unsupported SNMPv3 auth protocol %q", cfg.SNMPv3AuthProtocol)}
			}
			if len(cfg.SNMPv3AuthPassword) < 8 {
				return cfg, &FieldValidationError{Field: "snmp_v3_auth_password", Message: "SNMPv3 authentication password must be at least 8 characters"}
			}
			if cfg.SNMPv3PrivacyEnabled {
				switch strings.ToUpper(strings.TrimSpace(cfg.SNMPv3PrivProtocol)) {
				case "", "AES":
					cfg.SNMPv3PrivProtocol = "AES"
				case "DES":
					cfg.SNMPv3PrivProtocol = "DES"
				default:
					return cfg, &FieldValidationError{Field: "snmp_v3_priv_protocol", Message: fmt.Sprintf("unsupported SNMPv3 privacy protocol %q", cfg.SNMPv3PrivProtocol)}
				}
				if len(cfg.SNMPv3PrivPassword) < 8 {
					return cfg, &FieldValidationError{Field: "snmp_v3_priv_password", Message: "SNMPv3 privacy password must be at least 8 characters"}
				}
			}
		}
	}
	return cfg, nil
}

// RenderSSHConfig builds an isolated sshd_config enforcing PermitRootLogin no and AppSSH allowlist.
func RenderSSHConfig(cfg TerminalSNMPConfig, allowedUsers []string) string {
	return RenderSSHConfigWithRoot(cfg, allowedUsers, false)
}

// RenderSSHConfigWithRoot builds an isolated sshd_config with optional key-only root login and AuthorizedKeysFile.
func RenderSSHConfigWithRoot(cfg TerminalSNMPConfig, allowedUsers []string, hasRootKeys bool) string {
	var ciphers, kex, macs string
	switch cfg.SSHCipherProfile {
	case "medium":
		ciphers = "chacha20-poly1305@openssh.com,aes256-gcm@openssh.com,aes128-gcm@openssh.com,aes256-ctr,aes128-ctr"
		kex = "curve25519-sha256,curve25519-sha256@libssh.org,diffie-hellman-group-exchange-sha256,diffie-hellman-group14-sha256"
		macs = "hmac-sha2-512-etm@openssh.com,hmac-sha2-256-etm@openssh.com,hmac-sha2-256"
	case "custom":
		ciphers = cfg.SSHCiphers
		kex = cfg.SSHKexAlgorithms
		macs = cfg.SSHMACs
	default: // high
		ciphers = "chacha20-poly1305@openssh.com,aes256-gcm@openssh.com,aes128-gcm@openssh.com"
		kex = "curve25519-sha256,curve25519-sha256@libssh.org"
		macs = "hmac-sha2-512-etm@openssh.com,hmac-sha2-256-etm@openssh.com"
	}

	var sb strings.Builder
	sb.WriteString("# Managed by PUQ-NAS Terminal Service\n")
	sb.WriteString("Port " + strconv.Itoa(cfg.SSHPort) + "\n")
	sb.WriteString("PidFile " + filepath.Join(sshRunDir, "sshd.pid") + "\n")
	sb.WriteString("HostKey " + sshHostKeyPath + "\n")
	allowRoot := cfg.RootSSHKeyLogin && hasRootKeys
	if allowRoot {
		sb.WriteString("PermitRootLogin prohibit-password\n")
	} else {
		sb.WriteString("PermitRootLogin no\n")
	}
	if cfg.SSHDisablePasswordAuth {
		sb.WriteString("PasswordAuthentication no\n")
	} else {
		sb.WriteString("PasswordAuthentication yes\n")
	}
	sb.WriteString("PubkeyAuthentication yes\n")
	sb.WriteString("AuthorizedKeysFile /run/puqnas/ssh/authorized_keys/%u\n")
	sb.WriteString("KbdInteractiveAuthentication no\n")
	sb.WriteString("UsePAM no\n")
	sb.WriteString("AllowTcpForwarding yes\n")
	sb.WriteString("X11Forwarding no\n")
	sb.WriteString("Subsystem sftp internal-sftp\n")
	if ciphers != "" {
		sb.WriteString("Ciphers " + ciphers + "\n")
	}
	if kex != "" {
		sb.WriteString("KexAlgorithms " + kex + "\n")
	}
	if macs != "" {
		sb.WriteString("MACs " + macs + "\n")
	}
	effAllowed := append([]string(nil), allowedUsers...)
	if allowRoot && !slices.Contains(effAllowed, "root") {
		effAllowed = append(effAllowed, "root")
	}
	if len(effAllowed) > 0 {
		sb.WriteString("AllowUsers " + strings.Join(effAllowed, " ") + "\n")
	} else {
		sb.WriteString("DenyUsers *\n")
	}
	return sb.String()
}

// RenderSNMPConfig generates an isolated snmpd.conf supporting v1/v2c and v3 with authentication and privacy.
func RenderSNMPConfig(cfg TerminalSNMPConfig) string {
	var sb strings.Builder
	sb.WriteString("# Managed by PUQ-NAS SNMP Service\n")
	sb.WriteString("agentAddress udp:161\n")
	if cfg.DeviceName != "" {
		sb.WriteString("sysName " + cfg.DeviceName + "\n")
	}
	if cfg.DeviceLocation != "" {
		sb.WriteString("sysLocation " + cfg.DeviceLocation + "\n")
	}
	if cfg.DeviceContact != "" {
		sb.WriteString("sysContact " + cfg.DeviceContact + "\n")
	}
	if cfg.SNMPv1v2Enabled && cfg.SNMPCommunity != "" {
		sb.WriteString("rocommunity " + cfg.SNMPCommunity + " default\n")
	}
	if cfg.SNMPv3Enabled && cfg.SNMPv3Username != "" {
		authProto := cfg.SNMPv3AuthProtocol
		if authProto == "SHA1" {
			// Net-SNMP createUser expects the legacy protocol token without the trailing digit.
			authProto = strings.TrimSuffix(authProto, "1")
		}
		if cfg.SNMPv3PrivacyEnabled {
			sb.WriteString(fmt.Sprintf("createUser %s %s %q %s %q\n",
				cfg.SNMPv3Username, authProto, cfg.SNMPv3AuthPassword, cfg.SNMPv3PrivProtocol, cfg.SNMPv3PrivPassword))
			sb.WriteString(fmt.Sprintf("rouser %s priv\n", cfg.SNMPv3Username))
		} else {
			sb.WriteString(fmt.Sprintf("createUser %s %s %q\n",
				cfg.SNMPv3Username, authProto, cfg.SNMPv3AuthPassword))
			sb.WriteString(fmt.Sprintf("rouser %s auth\n", cfg.SNMPv3Username))
		}
	}
	return sb.String()
}

// RenderPUQNASMIB returns a clean-room SMIv2 MIB definition for PUQ-NAS appliances.
func RenderPUQNASMIB() string {
	return `PUQ-NAS-MIB DEFINITIONS ::= BEGIN

IMPORTS
    MODULE-IDENTITY, OBJECT-TYPE, Integer32, Unsigned32, enterprises
        FROM SNMPv2-SMI
    DisplayString
        FROM SNMPv2-TC;

puqnasMIB MODULE-IDENTITY
    LAST-UPDATED "202612150000Z"
    ORGANIZATION "PUQ Software"
    CONTACT-INFO "https://puqsoftware.com/"
    DESCRIPTION  "Clean-room MIB definitions for PUQ-NAS storage appliances (GNU GPL v3.0)."
    REVISION     "202612150000Z"
    DESCRIPTION  "Initial PUQ-NAS platform MIB release."
    ::= { enterprises 61900 }

puqnasSystem      OBJECT IDENTIFIER ::= { puqnasMIB 1 }
puqnasStorage     OBJECT IDENTIFIER ::= { puqnasMIB 2 }

puqnasHostname OBJECT-TYPE
    SYNTAX      DisplayString (SIZE (0..64))
    MAX-ACCESS  read-only
    STATUS      current
    DESCRIPTION "Configured PUQ-NAS appliance hostname."
    ::= { puqnasSystem 1 }

puqnasOSVersion OBJECT-TYPE
    SYNTAX      DisplayString (SIZE (0..32))
    MAX-ACCESS  read-only
    STATUS      current
    DESCRIPTION "Active PUQ-NAS RO root operating system version."
    ::= { puqnasSystem 2 }

puqnasPoolCount OBJECT-TYPE
    SYNTAX      Integer32
    MAX-ACCESS  read-only
    STATUS      current
    DESCRIPTION "Number of configured PUQ-HR / RAID encrypted storage pools."
    ::= { puqnasStorage 1 }

puqnasVolumeCount OBJECT-TYPE
    SYNTAX      Integer32
    MAX-ACCESS  read-only
    STATUS      current
    DESCRIPTION "Number of configured LUKS2 + Btrfs encrypted volumes."
    ::= { puqnasStorage 2 }

END
`
}

func (m *Manager) loadTerminalSNMPConfigLocked() TerminalSNMPConfig {
	if m.termSNMPCfg != nil {
		return *m.termSNMPCfg
	}
	cfg := defaultTerminalSNMPConfig(m.hostname)
	shouldCache := false
	if !m.locked && (m.masterKey != "" || m.vaultReadHook != nil) {
		data, err := m.readVaultFileLocked(terminalSNMPVaultFile)
		if err == nil {
			var parsed TerminalSNMPConfig
			if json.Unmarshal(data, &parsed) == nil {
				if parsed.SSHPort == 0 {
					parsed.SSHPort = 22
				}
				if parsed.SSHCipherProfile == "" {
					parsed.SSHCipherProfile = "high"
				}
				if parsed.DeviceName == "" {
					parsed.DeviceName = m.hostname
				}
				if norm, vErr := ValidateTerminalSNMPConfig(parsed); vErr == nil {
					cfg = norm
				} else {
					log.Printf("[WARN] puqnas-system: migrating invalid persisted terminal/SNMP config (%v)", vErr)
					parsed.DeviceName = stripControlChars(parsed.DeviceName)
					parsed.DeviceLocation = stripControlChars(parsed.DeviceLocation)
					parsed.DeviceContact = stripControlChars(parsed.DeviceContact)
					parsed.SNMPCommunity = stripControlChars(parsed.SNMPCommunity)
					if parsed.SNMPCommunity == "" || hasAnySpaceOrQuote(parsed.SNMPCommunity) {
						parsed.SNMPCommunity = "public"
					}
					parsed.SNMPv3Username = stripControlChars(parsed.SNMPv3Username)
					parsed.SSHCiphers = stripControlChars(parsed.SSHCiphers)
					parsed.SSHKexAlgorithms = stripControlChars(parsed.SSHKexAlgorithms)
					parsed.SSHMACs = stripControlChars(parsed.SSHMACs)
					if parsed.SSHCipherProfile != "high" && parsed.SSHCipherProfile != "medium" && parsed.SSHCipherProfile != "custom" {
						parsed.SSHCipherProfile = "high"
					}
					cfg = parsed
				}
			}
			shouldCache = true
		} else if errors.Is(err, os.ErrNotExist) {
			shouldCache = true
		}
	}
	cp := cfg
	if shouldCache {
		m.termSNMPCfg = &cp
	}
	return cp
}

func (m *Manager) allowedSSHUsersLocked() []string {
	users := make([]string, 0, len(m.usersCfg.Users))
	for _, u := range m.usersCfg.Users {
		if u.Username == "" || u.Username == "root" || u.Username == "guest" || u.IsDeactivatedAt(time.Now().UTC()) {
			continue
		}
		groups := m.groupsForUserLocked(u.Username)
		if ResolveAppPermission(u, groups, AppSSH) == AppPermAllow {
			users = append(users, u.Username)
		}
	}
	sort.Strings(users)
	return users
}

// GetTerminalSNMPStatus returns persisted SSH/SNMP settings alongside live daemon runtime status.
func (m *Manager) GetTerminalSNMPStatus() (TerminalSNMPStatus, error) {
	_ = m.ensureIdentityLoaded()

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return TerminalSNMPStatus{}, errors.New("system is locked")
	}
	cfg := m.loadTerminalSNMPConfigLocked()
	allowed := m.allowedSSHUsersLocked()
	sshProc := m.sshProc
	snmpProc := m.snmpProc
	m.mu.Unlock()

	st := TerminalSNMPStatus{
		Config:          cfg,
		AllowedSSHUsers: allowed,
		RootSSHKeyCount: len(m.listRootKeysBestEffort()),
	}
	if sshProc != nil {
		st.SSHRunning, st.SSHError = sshProc.status()
	}
	if snmpProc != nil {
		st.SNMPRunning, st.SNMPError = snmpProc.status()
	}
	return st, nil
}

// SaveTerminalSNMPConfig validates, persists in vault.luks, and reconciles sshd and snmpd processes.
func (m *Manager) SaveTerminalSNMPConfig(raw TerminalSNMPConfig) (TerminalSNMPStatus, error) {
	cfg, err := ValidateTerminalSNMPConfig(raw)
	if err != nil {
		return TerminalSNMPStatus{}, err
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return TerminalSNMPStatus{}, err
	}

	m.termSNMPOpMu.Lock()
	defer m.termSNMPOpMu.Unlock()

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return TerminalSNMPStatus{}, errors.New("system is locked")
	}
	allowed := m.allowedSSHUsersLocked()
	usersSnap := cloneUsersConfig(m.usersCfg).Users
	groupsSnap := cloneGroupsConfig(m.groupsCfg).Groups
	hook := m.applyTerminalSNMPHook
	if m.sshProc == nil {
		m.sshProc = &managedDaemon{}
	}
	if m.snmpProc == nil {
		m.snmpProc = &managedDaemon{}
	}
	sshProc := m.sshProc
	snmpProc := m.snmpProc
	m.mu.Unlock()

	if cfg.SSHDisablePasswordAuth {
		checkAccts := append([]string(nil), allowed...)
		if cfg.RootSSHKeyLogin {
			checkAccts = append(checkAccts, "root")
		}
		if !m.HasAnySSHKeyForAccounts(checkAccts) {
			return TerminalSNMPStatus{}, errors.New("cannot disable SSH password authentication before adding at least one SSH public key for an allowed admin or root")
		}
	}

	hasRootKeys := m.HasAnySSHKeyForAccounts([]string{"root"})
	if hook == nil {
		_ = m.MaterializeAuthorizedKeys()
		SyncPasswdShadowFiles(usersSnap, groupsSnap)
		if cfg.SSHEnabled || cfg.SSHCipherProfile == "custom" {
			if err := m.ensureSSHHostKey(); err != nil {
				return TerminalSNMPStatus{}, err
			}
			if sshdBin, err := exec.LookPath("sshd"); err == nil {
				_ = os.MkdirAll("/run/sshd", 0o755)
				tmpConf := sshConfPath + ".validate"
				if wErr := os.WriteFile(tmpConf, []byte(RenderSSHConfigWithRoot(cfg, allowed, hasRootKeys)), 0o600); wErr == nil {
					out, tErr := exec.Command(sshdBin, "-t", "-f", tmpConf).CombinedOutput()
					_ = os.Remove(tmpConf)
					if tErr != nil {
						return TerminalSNMPStatus{}, &FieldValidationError{
							Field:   "ssh_cipher_profile",
							Message: fmt.Sprintf("invalid sshd_config: %s", strings.TrimSpace(string(out))),
						}
					}
				}
			}
		}
	}

	var sshRun, snmpRun bool
	var sshErrMsg, snmpErrMsg string
	if hook != nil {
		sshRun, sshErrMsg, snmpRun, snmpErrMsg = hook(cfg, allowed)
	} else {
		var applyErr error
		sshRun, sshErrMsg, snmpRun, snmpErrMsg, applyErr = applyTerminalSNMPToOS(cfg, allowed, hasRootKeys, sshProc, snmpProc)
		if applyErr != nil {
			return TerminalSNMPStatus{}, applyErr
		}
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return TerminalSNMPStatus{}, err
	}
	if err := m.WriteVaultFile(terminalSNMPVaultFile, data); err != nil {
		return TerminalSNMPStatus{}, err
	}

	m.mu.Lock()
	cp := cfg
	m.termSNMPCfg = &cp
	m.mu.Unlock()

	return TerminalSNMPStatus{
		Config:          cfg,
		SSHRunning:      sshRun,
		SNMPRunning:     snmpRun,
		SSHError:        sshErrMsg,
		SNMPError:       snmpErrMsg,
		AllowedSSHUsers: allowed,
		RootSSHKeyCount: len(m.listRootKeysBestEffort()),
	}, nil
}

func (m *Manager) applyPersistedTerminalSNMPOnUnlock() {
	m.termSNMPOpMu.Lock()
	defer func() {
		m.terminalUnlockApplied.Store(true)
		m.termSNMPOpMu.Unlock()
	}()

	_ = m.ensureIdentityLoaded()
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return
	}
	cfg := m.loadTerminalSNMPConfigLocked()
	allowed := m.allowedSSHUsersLocked()
	usersSnap := cloneUsersConfig(m.usersCfg).Users
	groupsSnap := cloneGroupsConfig(m.groupsCfg).Groups
	hook := m.applyTerminalSNMPHook
	if m.sshProc == nil {
		m.sshProc = &managedDaemon{}
	}
	if m.snmpProc == nil {
		m.snmpProc = &managedDaemon{}
	}
	sshProc := m.sshProc
	snmpProc := m.snmpProc
	m.mu.Unlock()

	_ = m.MaterializeAuthorizedKeys()
	if hook == nil {
		SyncPasswdShadowFiles(usersSnap, groupsSnap)
	}
	if !cfg.SSHEnabled && !cfg.SNMPEnabled {
		return
	}
	if hook != nil {
		_, _, _, _ = hook(cfg, allowed)
		return
	}
	if cfg.SSHEnabled {
		if err := m.ensureSSHHostKey(); err != nil {
			log.Printf("puqnas-system: ensure SSH host key on unlock failed: %v", err)
		}
	}
	hasRootKeys := m.HasAnySSHKeyForAccounts([]string{"root"})
	if _, _, _, _, err := applyTerminalSNMPToOS(cfg, allowed, hasRootKeys, sshProc, snmpProc); err != nil {
		log.Printf("puqnas-system: restore terminal/snmp on unlock failed: %v", err)
	}
}

// ReconcileTerminalSNMPIfEnabled refreshes /etc/passwd + sshd_config + sshd whenever user/group SSH permissions change.
func (m *Manager) ReconcileTerminalSNMPIfEnabled() error {
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	if !m.terminalUnlockApplied.Load() {
		m.mu.Lock()
		hasHook := m.applyTerminalSNMPHook != nil
		m.mu.Unlock()
		if !hasHook {
			return nil
		}
	}
	m.termSNMPOpMu.Lock()
	defer m.termSNMPOpMu.Unlock()
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return nil
	}
	cfg := m.loadTerminalSNMPConfigLocked()
	if !cfg.SSHEnabled {
		m.mu.Unlock()
		return nil
	}
	allowed := m.allowedSSHUsersLocked()
	usersSnap := cloneUsersConfig(m.usersCfg).Users
	groupsSnap := cloneGroupsConfig(m.groupsCfg).Groups
	hook := m.applyTerminalSNMPHook
	if m.sshProc == nil {
		m.sshProc = &managedDaemon{}
	}
	if m.snmpProc == nil {
		m.snmpProc = &managedDaemon{}
	}
	sshProc := m.sshProc
	snmpProc := m.snmpProc
	m.mu.Unlock()

	if hook != nil {
		_, _, _, _ = hook(cfg, allowed)
		return nil
	}
	_ = m.MaterializeAuthorizedKeys()
	SyncPasswdShadowFiles(usersSnap, groupsSnap)
	if cfg.SSHEnabled {
		if err := m.ensureSSHHostKey(); err != nil {
			return err
		}
	}
	hasRootKeys := m.HasAnySSHKeyForAccounts([]string{"root"})
	_, _, _, _, err := applyTerminalSNMPToOS(cfg, allowed, hasRootKeys, sshProc, snmpProc)
	return err
}

func (m *Manager) listRootKeysBestEffort() []SSHKeyRecord {
	keys, _ := m.ListSSHKeys("root")
	return keys
}

// SyncPasswdShadowFiles atomically updates /etc/passwd, /etc/group, and /etc/shadow with SSH login shells for AppSSH users.
func SyncPasswdShadowFiles(users []IdentityUser, groups []IdentityGroup) {
	if os.Geteuid() != 0 {
		return
	}
	systemPasswd := readPreservedLines("/etc/passwd", func(line string) bool {
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			return false
		}
		uid, err := strconv.Atoi(parts[2])
		return err == nil && (uid < 1000 || uid == 65534)
	})
	if len(systemPasswd) == 0 {
		systemPasswd = []string{
			"root:x:0:0:root:/root:/bin/sh",
			"sshd:x:100:65534::/run/sshd:/usr/sbin/nologin",
			"_rpc:x:101:65534::/run/rpcbind:/usr/sbin/nologin",
			"statd:x:102:65534::/var/lib/nfs:/usr/sbin/nologin",
			"nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin",
		}
	}
	systemShadow := readPreservedLines("/etc/shadow", func(line string) bool {
		parts := strings.Split(line, ":")
		if len(parts) < 2 {
			return false
		}
		for _, u := range users {
			if u.Username == parts[0] {
				return false
			}
		}
		return true
	})
	if len(systemShadow) == 0 {
		systemShadow = []string{
			"root:!:19000:0:99999:7:::",
			"sshd:*:19000:0:99999:7:::",
			"_rpc:*:19000:0:99999:7:::",
			"statd:*:19000:0:99999:7:::",
			"nobody:*:19000:0:99999:7:::",
		}
	}
	systemGroup := readPreservedLines("/etc/group", func(line string) bool {
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			return false
		}
		gid, err := strconv.Atoi(parts[2])
		return err == nil && (gid < 1000 || gid == 65534)
	})
	if len(systemGroup) == 0 {
		systemGroup = []string{"root:x:0:", "tty:x:5:", "nogroup:x:65534:"}
	}

	sshShell := PreferredSSHShell()
	now := time.Now().UTC()
	passwdLines := append([]string(nil), systemPasswd...)
	shadowLines := append([]string(nil), systemShadow...)
	seenU := make(map[string]bool)
	for _, u := range users {
		if u.Username == "" || u.Username == "guest" || seenU[u.Username] {
			continue
		}
		seenU[u.Username] = true
		var uGroups []IdentityGroup
		for _, g := range groups {
			if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
				uGroups = append(uGroups, g)
			}
		}
		shell := "/usr/sbin/nologin"
		homeDir := "/tmp"
		if ResolveAppPermission(u, uGroups, AppSSH) == AppPermAllow {
			shell = sshShell
		}
		passwdLines = append(passwdLines, fmt.Sprintf("%s:x:%d:1001:%s:%s:%s",
			u.Username, u.UID, strings.ReplaceAll(u.Description, ":", " "), homeDir, shell))
		sh := "!"
		if !u.IsDeactivatedAt(now) && strings.HasPrefix(u.ShadowHash, "$") {
			sh = u.ShadowHash
		}
		shadowLines = append(shadowLines, fmt.Sprintf("%s:%s:19000:0:99999:7:::", u.Username, sh))
	}

	groupLines := append([]string(nil), systemGroup...)
	seenG := make(map[string]bool)
	for _, g := range groups {
		if g.Name == "" || seenG[g.Name] {
			continue
		}
		seenG[g.Name] = true
		groupLines = append(groupLines, fmt.Sprintf("%s:x:%d:%s", g.Name, g.GID, strings.Join(g.Members, ",")))
	}

	writeFileTempReplace("/etc/passwd", []byte(strings.Join(passwdLines, "\n")+"\n"), 0o644)
	writeFileTempReplace("/etc/group", []byte(strings.Join(groupLines, "\n")+"\n"), 0o644)
	writeFileTempReplace("/etc/shadow", []byte(strings.Join(shadowLines, "\n")+"\n"), 0o600)
	ensureAdminSudoers()
}

func ensureAdminSudoers() {
	if os.Geteuid() != 0 {
		return
	}
	if _, err := os.Stat("/etc/sudoers.d"); err == nil {
		_ = os.WriteFile("/etc/sudoers.d/puqnas-admins", []byte("%administrators ALL=(ALL:ALL) NOPASSWD: ALL\n"), 0o440)
	}
}

func readPreservedLines(path string, keep func(line string) bool) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && keep(line) {
			out = append(out, line)
		}
	}
	return out
}

func writeFileTempReplace(path string, data []byte, perm os.FileMode) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func applyTerminalSNMPToOS(cfg TerminalSNMPConfig, allowedUsers []string, hasRootKeys bool, sshProc, snmpProc *managedDaemon) (bool, string, bool, string, error) {
	ensureAdminSudoers()

	var sshErr, snmpErr string
	if cfg.SSHEnabled {
		if os.Geteuid() == 0 {
			if mountsRaw, err := os.ReadFile("/proc/mounts"); err == nil && !strings.Contains(string(mountsRaw), " /dev/pts ") {
				_ = os.MkdirAll("/dev/pts", 0o755)
				_ = exec.Command("mount", "-t", "devpts", "-o", "gid=5,mode=620,ptmxmode=0666", "devpts", "/dev/pts").Run()
				_ = os.Chmod("/dev/ptmx", 0o666)
			}
		}
		sshdBin, err := exec.LookPath("sshd")
		if err != nil {
			return false, "", false, "", errors.New("openssh-server (sshd) is not installed in this OS image")
		}
		for _, dir := range []string{"/run/sshd", sshRunDir, "/var/log/puqnas"} {
			_ = os.MkdirAll(dir, 0o755)
		}
		if _, err := os.Stat(sshHostKeyPath); os.IsNotExist(err) {
			if out, keyErr := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", sshHostKeyPath).CombinedOutput(); keyErr != nil {
				return false, "", false, "", fmt.Errorf("generate SSH host key: %w (%s)", keyErr, strings.TrimSpace(string(out)))
			}
		}
		confText := RenderSSHConfigWithRoot(cfg, allowedUsers, hasRootKeys)
		tmpConf := sshConfPath + ".tmp"
		if err := os.WriteFile(tmpConf, []byte(confText), 0o600); err != nil {
			return false, "", false, "", err
		}
		if out, tErr := exec.Command(sshdBin, "-t", "-f", tmpConf).CombinedOutput(); tErr != nil {
			_ = os.Remove(tmpConf)
			return false, "", false, "", fmt.Errorf("invalid sshd_config: %w (%s)", tErr, strings.TrimSpace(string(out)))
		}
		if err := os.Rename(tmpConf, sshConfPath); err != nil {
			_ = os.Remove(tmpConf)
			return false, "", false, "", err
		}
		hostKeyDigest := ""
		if kb, kErr := os.ReadFile(sshHostKeyPath); kErr == nil && len(kb) > 0 {
			sum := sha256.Sum256(kb)
			hostKeyDigest = hex.EncodeToString(sum[:8])
		}
		restartKey := fmt.Sprintf("ssh:%s:%d:%s", sshdBin, cfg.SSHPort, hostKeyDigest)
		sigKey := fmt.Sprintf("%s:%s", restartKey, confText)
		if err := sshProc.startOrReload(sshdBin, []string{"-D", "-e", "-f", sshConfPath}, sshLogPath, restartKey, sigKey); err != nil {
			sshRun, sshErr := sshProc.status()
			snmpRun, snmpErr := snmpProc.status()
			return sshRun, sshErr, snmpRun, snmpErr, fmt.Errorf("failed to start SSH daemon on port %d: %w", cfg.SSHPort, err)
		}
	} else {
		sshProc.stop()
	}

	if cfg.SNMPEnabled {
		snmpdBin, err := exec.LookPath("snmpd")
		if err != nil {
			sshRun, sshErr := sshProc.status()
			return sshRun, sshErr, false, "", errors.New("snmpd is not installed in this OS image")
		}
		for _, dir := range []string{snmpRunDir, "/var/lib/snmp", "/var/log/puqnas"} {
			_ = os.MkdirAll(dir, 0o755)
		}
		confText := RenderSNMPConfig(cfg)
		if err := os.WriteFile(snmpConfPath, []byte(confText), 0o600); err != nil {
			sshRun, sshErr := sshProc.status()
			return sshRun, sshErr, false, "", err
		}
		restartKey := fmt.Sprintf("snmp:%s:%v:%s:%s:%s:%v:%s:%s",
			snmpdBin, cfg.SNMPv3Enabled, cfg.SNMPv3Username, cfg.SNMPv3AuthProtocol,
			cfg.SNMPv3AuthPassword, cfg.SNMPv3PrivacyEnabled, cfg.SNMPv3PrivProtocol, cfg.SNMPv3PrivPassword)
		sigKey := restartKey + ":" + confText
		if err := snmpProc.startOrReload(snmpdBin, []string{"-f", "-Lo", "-C", "-c", snmpConfPath}, snmpLogPath, restartKey, sigKey); err != nil {
			sshRun, sshErr := sshProc.status()
			snmpRun, snmpErr := snmpProc.status()
			return sshRun, sshErr, snmpRun, snmpErr, fmt.Errorf("failed to start SNMP daemon: %w", err)
		}
	} else {
		snmpProc.stop()
	}

	if cfg.ProhibitConsolePort {
		_ = exec.Command("systemctl", "mask", "serial-getty@ttyS0.service").Run()
	}

	sshRun, sshErr := sshProc.status()
	snmpRun, snmpErr := snmpProc.status()
	return sshRun, sshErr, snmpRun, snmpErr, nil
}
