// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminalSNMPValidationConfigRenderingAndCleanRoomMIB(t *testing.T) {
	// 1. Validate rejects invalid ports & short SNMPv3 passwords.
	if _, err := ValidateTerminalSNMPConfig(TerminalSNMPConfig{SSHEnabled: true, SSHPort: 70000}); err == nil {
		t.Fatal("expected invalid SSH port 70000 to be rejected")
	}
	if _, err := ValidateTerminalSNMPConfig(TerminalSNMPConfig{
		SNMPEnabled:        true,
		SNMPv3Enabled:      true,
		SNMPv3Username:     "monitor",
		SNMPv3AuthProtocol: "SHA256",
		SNMPv3AuthPassword: "short",
	}); err == nil {
		t.Fatal("expected SNMPv3 password < 8 chars to be rejected")
	}

	// 2. RenderSSHConfig enforces PermitRootLogin no and AllowUsers without Telnet.
	cfg := TerminalSNMPConfig{
		SSHEnabled:       true,
		SSHPort:          2222,
		SSHCipherProfile: "high",
	}
	sshConf := RenderSSHConfig(cfg, []string{"admin", "ops"})
	if !strings.Contains(sshConf, "PermitRootLogin no") {
		t.Fatalf("expected PermitRootLogin no in sshd_config:\n%s", sshConf)
	}
	if !strings.Contains(sshConf, "AllowUsers admin ops") {
		t.Fatalf("expected AllowUsers admin ops in sshd_config:\n%s", sshConf)
	}
	if !strings.Contains(sshConf, "Port 2222") {
		t.Fatalf("expected Port 2222 in sshd_config:\n%s", sshConf)
	}

	// 3. RenderSNMPConfig renders v1/v2c + v3 auth+priv directives cleanly.
	snmpCfg := TerminalSNMPConfig{
		SNMPEnabled:          true,
		SNMPv1v2Enabled:      true,
		SNMPCommunity:        "puq-ro",
		SNMPv3Enabled:        true,
		SNMPv3Username:       "snmpops",
		SNMPv3AuthProtocol:   "SHA256",
		SNMPv3AuthPassword:   "AuthSecret99!",
		SNMPv3PrivacyEnabled: true,
		SNMPv3PrivProtocol:   "AES",
		SNMPv3PrivPassword:   "PrivSecret99!",
		DeviceName:           "puqnas-core-01",
		DeviceLocation:       "Rack A1",
		DeviceContact:        "ops@puqnas.local",
	}
	snmpText := RenderSNMPConfig(snmpCfg)
	for _, want := range []string{"rocommunity puq-ro default", "createUser snmpops SHA256", "rouser snmpops priv", "sysName puqnas-core-01", "sysLocation Rack A1"} {
		if !strings.Contains(snmpText, want) {
			t.Fatalf("expected %q in snmpd.conf:\n%s", want, snmpText)
		}
	}

	// 4. Clean-room MIB includes PUQ-NAS definitions.
	mib := RenderPUQNASMIB()
	if !strings.Contains(mib, "PUQ-NAS-MIB DEFINITIONS") || !strings.Contains(mib, "puqnasHostname") {
		t.Fatalf("unexpected PUQ-NAS-MIB content:\n%s", mib)
	}

	// 5. SaveTerminalSNMPConfig persists settings + filters AllowedSSHUsers by AppSSH RBAC.
	mgr, _ := newUnlockedIdentityTestManager(t)
	mgr.mu.Lock()
	mgr.applyTerminalSNMPHook = func(c TerminalSNMPConfig, allowed []string) (bool, string, bool, string) {
		return c.SSHEnabled, "", c.SNMPEnabled, ""
	}
	mgr.mu.Unlock()

	if _, err := mgr.CreateUser(CreateUserRequest{Username: "sshuser", Password: "StrongVault99!", AppPerms: map[string]string{AppSSH: AppPermAllow}}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CreateUser(CreateUserRequest{Username: "webonly", Password: "StrongVault99!"}); err != nil {
		t.Fatal(err)
	}

	st, err := mgr.SaveTerminalSNMPConfig(TerminalSNMPConfig{
		SSHEnabled:          true,
		SSHPort:             2222,
		SSHCipherProfile:    "medium",
		ProhibitConsolePort: true,
		SNMPEnabled:         true,
		SNMPv1v2Enabled:     true,
		SNMPCommunity:       "puq-mon",
	})
	if err != nil {
		t.Fatalf("SaveTerminalSNMPConfig: %v", err)
	}
	if !st.SSHRunning || !st.SNMPRunning {
		t.Fatalf("expected both daemons reported running, got %+v", st)
	}
	joined := strings.Join(st.AllowedSSHUsers, ",")
	if !strings.Contains(joined, "admin") || !strings.Contains(joined, "sshuser") || strings.Contains(joined, "webonly") {
		t.Fatalf("expected admin+sshuser only in AllowedSSHUsers, got %v", st.AllowedSSHUsers)
	}

	// 6. Granting AppSSH to group "users" dynamically admits webonly and triggers ReconcileTerminalSNMPIfEnabled.
	var lastReconciled []string
	mgr.mu.Lock()
	mgr.applyTerminalSNMPHook = func(c TerminalSNMPConfig, allowed []string) (bool, string, bool, string) {
		lastReconciled = append([]string(nil), allowed...)
		return c.SSHEnabled, "", c.SNMPEnabled, ""
	}
	mgr.mu.Unlock()

	if _, err := mgr.UpdateGroup(GroupUsers, UpdateGroupRequest{
		AppPerms: map[string]string{AppSSH: AppPermAllow},
	}); err != nil {
		t.Fatalf("UpdateGroup users AppSSH: %v", err)
	}
	if err := mgr.ReconcileTerminalSNMPIfEnabled(); err != nil {
		t.Fatalf("ReconcileTerminalSNMPIfEnabled: %v", err)
	}
	if !strings.Contains(strings.Join(lastReconciled, ","), "webonly") {
		t.Fatalf("expected webonly in AllowedSSHUsers after granting AppSSH to group users, got %v", lastReconciled)
	}

	// 7. PreferredSSHShell returns a valid shell path, and ensureSSHHostKeyAt restores persisted key from vault.
	shell := PreferredSSHShell()
	if shell != "/bin/bash" && shell != "/bin/sh" {
		t.Fatalf("unexpected PreferredSSHShell %q", shell)
	}
	seedKey := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\ntest-persisted-host-key\n-----END OPENSSH PRIVATE KEY-----\n")
	if err := mgr.WriteVaultFile(sshHostKeyVaultFile, seedKey); err != nil {
		t.Fatalf("WriteVaultFile host key: %v", err)
	}
	tmpSSH := filepath.Join(t.TempDir(), "ssh")
	tmpKeyPath := filepath.Join(tmpSSH, "ssh_host_ed25519_key")
	if err := mgr.ensureSSHHostKeyAt(tmpSSH, tmpKeyPath); err != nil {
		t.Fatalf("ensureSSHHostKeyAt restore: %v", err)
	}
	gotKey, err := os.ReadFile(tmpKeyPath)
	if err != nil || string(gotKey) != string(seedKey) {
		t.Fatalf("expected restored host key %q, got %q (err=%v)", seedKey, gotKey, err)
	}

	// 8. Transient vault read error must not poison m.termSNMPCfg cache.
	mgr2, vault2 := newUnlockedIdentityTestManager(t)
	vault2[terminalSNMPVaultFile] = []byte(`{"ssh_enabled":true,"ssh_port":2222,"ssh_cipher_profile":"high"}`)
	origRead := mgr2.vaultReadHook
	failOnce := true
	mgr2.mu.Lock()
	mgr2.vaultReadHook = func(relPath string) ([]byte, error) {
		if relPath == terminalSNMPVaultFile && failOnce {
			failOnce = false
			return nil, errors.New("transient puq_vault busy")
		}
		return origRead(relPath)
	}
	mgr2.mu.Unlock()

	stErrRead, err := mgr2.GetTerminalSNMPStatus()
	if err != nil {
		t.Fatalf("first GetTerminalSNMPStatus: %v", err)
	}
	if stErrRead.Config.SSHEnabled {
		t.Fatal("expected fallback default SSHEnabled=false on transient read error")
	}
	stRecovered, err := mgr2.GetTerminalSNMPStatus()
	if err != nil {
		t.Fatalf("second GetTerminalSNMPStatus: %v", err)
	}
	if !stRecovered.Config.SSHEnabled || stRecovered.Config.SSHPort != 2222 {
		t.Fatalf("expected persisted config SSHEnabled=true SSHPort=2222 after transient error clears, got %+v", stRecovered.Config)
	}
}
