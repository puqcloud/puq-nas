// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	sshKeysVaultFile     = "ssh-keys.json"
	sshAuthorizedKeysDir = "/run/puqnas/ssh/authorized_keys"
)

var allowedSSHKeyTypes = map[string]bool{
	"ssh-ed25519":                        true,
	"ecdsa-sha2-nistp256":                true,
	"ecdsa-sha2-nistp384":                true,
	"ecdsa-sha2-nistp521":                true,
	"sk-ssh-ed25519@openssh.com":         true,
	"sk-ecdsa-sha2-nistp256@openssh.com": true,
	"ssh-rsa":                            true,
}

// SSHKeyRecord stores one validated OpenSSH public key in vault.luks.
type SSHKeyRecord struct {
	ID          string `json:"id"`
	Account     string `json:"account"`
	Label       string `json:"label"`
	KeyType     string `json:"key_type"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	AddedBy     string `json:"added_by"`
	CreatedAt   string `json:"created_at"`
}

func newSSHKeyID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "sshk-" + hex.EncodeToString(b[:])
}

// ValidateSSHPublicKey validates a single-line OpenSSH public key using ssh-keygen -lf -.
func ValidateSSHPublicKey(raw string) (keyType, cleanKey, fingerprint string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", "", errors.New("SSH public key cannot be empty")
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", "", "", errors.New("SSH public key must be a single line without newlines or null bytes")
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return "", "", "", errors.New("invalid SSH public key format (expected '<type> <base64> [comment]')")
	}
	kt := fields[0]
	if !allowedSSHKeyTypes[kt] {
		return "", "", "", fmt.Errorf("unsupported or unsafe SSH key type/prefix %q", kt)
	}
	clean := kt + " " + fields[1]
	if len(fields) >= 3 {
		comment := strings.Join(fields[2:], " ")
		if len(comment) > 128 {
			comment = comment[:128]
		}
		clean += " " + comment
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command("ssh-keygen", "-lf", "-")
	cmd.Stdin = strings.NewReader(clean + "\n")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = runErr.Error()
		}
		return "", "", "", fmt.Errorf("invalid SSH public key: %s", msg)
	}

	outFields := strings.Fields(stdout.String())
	if len(outFields) < 2 {
		return "", "", "", errors.New("unable to parse ssh-keygen fingerprint output")
	}
	bits, _ := strconv.Atoi(outFields[0])
	if kt == "ssh-rsa" && bits < 2048 {
		return "", "", "", fmt.Errorf("RSA SSH keys must be at least 2048 bits (got %d)", bits)
	}
	fp := outFields[1]
	if !strings.HasPrefix(fp, "SHA256:") {
		return "", "", "", errors.New("unexpected SSH key fingerprint format")
	}
	return kt, clean, fp, nil
}

func (m *Manager) authorizedKeysDirPath() string {
	if strings.TrimSpace(m.sshAuthKeysDir) != "" {
		return m.sshAuthKeysDir
	}
	return sshAuthorizedKeysDir
}

func (m *Manager) loadSSHKeysLocked() []SSHKeyRecord {
	if m.sshKeysLoaded {
		return m.sshKeys
	}
	raw, err := m.ReadVaultFile(sshKeysVaultFile)
	if err == nil && len(raw) > 0 {
		var list []SSHKeyRecord
		if json.Unmarshal(raw, &list) == nil {
			m.sshKeys = list
		}
	}
	m.sshKeysLoaded = true
	return m.sshKeys
}

func (m *Manager) saveSSHKeysLocked() error {
	data, err := json.MarshalIndent(m.sshKeys, "", "  ")
	if err != nil {
		return err
	}
	return m.WriteVaultFile(sshKeysVaultFile, data)
}

// MaterializeAuthorizedKeys writes /run/puqnas/ssh/authorized_keys/<account> from vault.luks.
// Directories /run/puqnas/ssh and /run/puqnas/ssh/authorized_keys are set to 0755 root:root so sshd
// can traverse them after dropping privileges to non-root accounts under StrictModes yes.
func (m *Manager) MaterializeAuthorizedKeys() error {
	m.sshKeysMu.Lock()
	keys := append([]SSHKeyRecord(nil), m.loadSSHKeysLocked()...)
	m.sshKeysMu.Unlock()

	dir := m.authorizedKeysDirPath()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	parentDir := filepath.Dir(dir)
	if parentDir != "" && parentDir != "." && parentDir != "/" {
		if os.Geteuid() == 0 {
			_ = os.Chown(parentDir, 0, 0)
		}
		if err := os.Chmod(parentDir, 0o755); err != nil {
			return err
		}
	}
	if os.Geteuid() == 0 {
		_ = os.Chown(dir, 0, 0)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}

	byAcct := make(map[string][]string)
	for _, k := range keys {
		acct := strings.TrimSpace(k.Account)
		if acct == "" || strings.ContainsAny(acct, "/\\") {
			continue
		}
		byAcct[acct] = append(byAcct[acct], k.PublicKey)
	}

	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if _, keep := byAcct[e.Name()]; !keep {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}

	for acct, lines := range byAcct {
		content := strings.Join(lines, "\n") + "\n"
		dst := filepath.Join(dir, acct)
		perm := os.FileMode(0o644)
		if acct == "root" {
			perm = 0o600
		}
		tmp := dst + ".tmp"
		if err := os.WriteFile(tmp, []byte(content), perm); err != nil {
			return err
		}
		if os.Geteuid() == 0 {
			_ = os.Chown(tmp, 0, 0)
		}
		if err := os.Chmod(tmp, perm); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return nil
}

// ListSSHKeys returns persisted public keys for a single account ("root" or username).
func (m *Manager) ListSSHKeys(account string) ([]SSHKeyRecord, error) {
	acct := strings.TrimSpace(account)
	if acct == "" {
		return nil, errors.New("account is required")
	}
	m.sshKeysMu.Lock()
	defer m.sshKeysMu.Unlock()
	all := m.loadSSHKeysLocked()
	out := make([]SSHKeyRecord, 0)
	for _, k := range all {
		if k.Account == acct {
			out = append(out, k)
		}
	}
	return out, nil
}

// HasAnySSHKeyForAccounts returns true if at least one listed account has >=1 persisted SSH key.
func (m *Manager) HasAnySSHKeyForAccounts(accounts []string) bool {
	m.sshKeysMu.Lock()
	defer m.sshKeysMu.Unlock()
	for _, k := range m.loadSSHKeysLocked() {
		if slices.Contains(accounts, k.Account) {
			return true
		}
	}
	return false
}

// AddSSHKey validates and persists an OpenSSH public key for the target account.
func (m *Manager) AddSSHKey(account, label, rawKey, addedBy string) (SSHKeyRecord, error) {
	acct := strings.TrimSpace(account)
	if acct == "" || strings.ContainsAny(acct, "/\\ \t\r\n") {
		return SSHKeyRecord{}, errors.New("invalid account name")
	}
	kt, cleanKey, fp, err := ValidateSSHPublicKey(rawKey)
	if err != nil {
		return SSHKeyRecord{}, err
	}
	lbl := strings.TrimSpace(label)
	if lbl == "" {
		lbl = kt
	}

	m.sshKeysMu.Lock()
	all := m.loadSSHKeysLocked()
	for _, existing := range all {
		if existing.Account == acct && existing.Fingerprint == fp {
			m.sshKeysMu.Unlock()
			return SSHKeyRecord{}, fmt.Errorf("SSH key with fingerprint %s is already added for %s", fp, acct)
		}
	}
	rec := SSHKeyRecord{
		ID:          newSSHKeyID(),
		Account:     acct,
		Label:       lbl,
		KeyType:     kt,
		PublicKey:   cleanKey,
		Fingerprint: fp,
		AddedBy:     addedBy,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	m.sshKeys = append(m.sshKeys, rec)
	saveErr := m.saveSSHKeysLocked()
	m.sshKeysMu.Unlock()
	if saveErr != nil {
		return SSHKeyRecord{}, saveErr
	}

	_ = m.MaterializeAuthorizedKeys()
	if acct == "root" {
		m.ReconcileTerminalSNMPIfEnabled()
	}
	return rec, nil
}

// DeleteSSHKey removes a persisted SSH public key by ID for the given account.
func (m *Manager) DeleteSSHKey(account, id string) (SSHKeyRecord, error) {
	acct := strings.TrimSpace(account)
	m.sshKeysMu.Lock()
	all := m.loadSSHKeysLocked()
	idx := -1
	var removed SSHKeyRecord
	for i, k := range all {
		if k.Account == acct && k.ID == id {
			idx = i
			removed = k
			break
		}
	}
	if idx < 0 {
		m.sshKeysMu.Unlock()
		return SSHKeyRecord{}, fmt.Errorf("SSH key %q not found", id)
	}
	m.sshKeys = append(m.sshKeys[:idx], m.sshKeys[idx+1:]...)
	saveErr := m.saveSSHKeysLocked()
	m.sshKeysMu.Unlock()
	if saveErr != nil {
		return SSHKeyRecord{}, saveErr
	}

	_ = m.MaterializeAuthorizedKeys()
	if acct == "root" {
		m.ReconcileTerminalSNMPIfEnabled()
	}
	return removed, nil
}

// PurgeUserSSHKeys removes all SSH keys belonging to a deleted user.
func (m *Manager) PurgeUserSSHKeys(username string) {
	acct := strings.TrimSpace(username)
	if acct == "" || acct == "root" {
		return
	}
	m.sshKeysMu.Lock()
	all := m.loadSSHKeysLocked()
	kept := all[:0]
	changed := false
	for _, k := range all {
		if k.Account == acct {
			changed = true
			continue
		}
		kept = append(kept, k)
	}
	m.sshKeys = kept
	if changed {
		_ = m.saveSSHKeysLocked()
	}
	m.sshKeysMu.Unlock()
	if changed {
		_ = m.MaterializeAuthorizedKeys()
	}
}
