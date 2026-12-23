// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/installer"
)

func TestSessionLoginLogoutAndPasswordPolicy(t *testing.T) {
	md0 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(md0, "config"), 0o755)
	_ = boot.AtomicWriteBootState(md0, boot.BootState{
		ActiveSlot: "slot-a",
		OSVersion:  "0.1.0-dev",
	})

	mgr := NewManager(md0, "slot-a")

	// Stage 1 (locked) rejects login.
	if _, _, err := mgr.Login("admin", "puq-nas", "127.0.0.1"); err == nil {
		t.Fatal("expected Login to fail while Stage 1 locked")
	}

	// Simulate unlocked Stage 2 state with PBKDF2 admin user.
	hash, err := installer.HashPasswordPBKDF2("puq-nas")
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.locked = false
	mgr.authCfg = AuthConfig{
		Users: []UserRecord{{
			Username:           "admin",
			Role:               "admin",
			PasswordHash:       hash,
			MustChangePassword: true,
			Enabled:            true,
		}},
	}
	mgr.mu.Unlock()

	if _, _, err := mgr.Login("admin", "wrong", "127.0.0.1"); err == nil {
		t.Fatal("expected wrong password rejection")
	}

	tok, mustChange, err := mgr.Login("admin", "puq-nas", "10.0.0.5")
	if err != nil || tok == "" || !mustChange {
		t.Fatalf("unexpected login result: tok=%q mustChange=%v err=%v", tok, mustChange, err)
	}
	if sessions := mgr.ActiveSessions(tok); len(sessions) != 1 || sessions[0].ClientIP != "10.0.0.5" || !sessions[0].IsCurrent || sessions[0].ID == "" {
		t.Fatalf("unexpected ActiveSessions: %+v", sessions)
	}
	if err := mgr.RevokeSessionByID(mgr.ActiveSessions(tok)[0].ID, tok); err == nil {
		t.Fatal("expected error revoking current session")
	}
	tok2, _, err := mgr.Login("admin", "puq-nas", "10.0.0.99")
	if err != nil {
		t.Fatalf("second login failed: %v", err)
	}
	for _, s := range mgr.ActiveSessions(tok) {
		if !s.IsCurrent {
			if err := mgr.RevokeSessionByID(s.ID, tok); err != nil {
				t.Fatalf("revoke other session failed: %v", err)
			}
		}
	}
	if _, _, ok := mgr.ValidateSession(tok2); ok {
		t.Fatal("expected revoked session to be invalid")
	}

	user, mc, ok := mgr.ValidateSession(tok)
	if !ok || user != "admin" || !mc {
		t.Fatalf("unexpected session state: user=%q mc=%v ok=%v", user, mc, ok)
	}

	if err := mgr.ChangePassword("admin", "puq-nas", "short"); err == nil {
		t.Fatal("expected short password rejection")
	}
	if err := mgr.ChangePassword("admin", "puq-nas", "puq-nas"); err == nil {
		t.Fatal("expected default password reuse rejection")
	}

	mgr.Logout(tok)
	if _, _, ok := mgr.ValidateSession(tok); ok {
		t.Fatal("expected session invalid after Logout")
	}
}

func TestIsMountReadOnly(t *testing.T) {
	dir := t.TempDir()
	mountsFile := filepath.Join(dir, "mounts")
	content := "/dev/md0 /mnt/md0 ext4 ro,relatime 0 0\n/dev/sda1 /tmp/rw ext4 rw,relatime 0 0\n"
	if err := os.WriteFile(mountsFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isMountReadOnly(mountsFile, "/mnt/md0") {
		t.Fatal("expected /mnt/md0 to report ro=true")
	}
	if isMountReadOnly(mountsFile, "/tmp/rw") {
		t.Fatal("expected /tmp/rw to report ro=false")
	}
}

func TestUserPreferencesAndExtendedSession(t *testing.T) {
	mgr := NewManager(t.TempDir(), "slot-a")
	hash, err := installer.HashPasswordPBKDF2("StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}

	var persisted map[string]UserPreferences
	mgr.mu.Lock()
	mgr.locked = false
	mgr.authCfg = AuthConfig{
		Users: []UserRecord{{
			Username:     "admin",
			Role:         "admin",
			PasswordHash: hash,
			Enabled:      true,
		}},
	}
	mgr.vaultWriteHook = func(relPath string, data []byte) error {
		if relPath != userPrefsVaultFile {
			t.Fatalf("unexpected vault file: %s", relPath)
		}
		return json.Unmarshal(data, &persisted)
	}
	mgr.mu.Unlock()

	if !mgr.VerifyUserPassword("admin", "StrongPass123!") {
		t.Fatal("expected VerifyUserPassword to succeed")
	}
	if mgr.VerifyUserPassword("admin", "wrong-pass") {
		t.Fatal("expected VerifyUserPassword to reject wrong password")
	}

	def := mgr.GetUserPreferences("admin")
	if def.Theme != "light" || len(def.DesktopShortcuts) != 1 || def.DesktopShortcuts[0].AppID != "control-panel" || !def.ShowWidgets {
		t.Fatalf("unexpected default prefs: %+v", def)
	}

	updated, err := mgr.UpdateUserPreferences("admin", UserPreferences{
		Theme: "dark",
		DesktopShortcuts: []DesktopShortcut{
			{AppID: "control-panel", Col: 1, Row: 2},
			{AppID: "control-panel", Col: 9, Row: 9}, // duplicate ignored
			{AppID: "invalid-app", Col: 0, Row: 0},   // invalid ignored
			{AppID: "storage-manager", Col: -3, Row: 42},
		},
		EnabledWidgets: map[string]bool{"users": false, "storage": true},
		ShowWidgets:    false,
	})
	if err != nil {
		t.Fatalf("UpdateUserPreferences failed: %v", err)
	}
	if updated.Theme != "dark" || updated.ShowWidgets {
		t.Fatalf("unexpected updated theme/show_widgets: %+v", updated)
	}
	if len(updated.DesktopShortcuts) != 2 {
		t.Fatalf("expected 2 deduplicated shortcuts, got %+v", updated.DesktopShortcuts)
	}
	if updated.DesktopShortcuts[1].Col != 0 || updated.DesktopShortcuts[1].Row != 20 {
		t.Fatalf("expected clamped coordinates (0,20), got %+v", updated.DesktopShortcuts[1])
	}
	if updated.EnabledWidgets["users"] || !updated.EnabledWidgets["storage"] {
		t.Fatalf("unexpected widget flags: %+v", updated.EnabledWidgets)
	}
	if persisted["admin"].Theme != "dark" {
		t.Fatalf("expected persisted vault payload, got %+v", persisted)
	}

	// Clearing all shortcuts preserves empty slice rather than restoring defaults.
	cleared, err := mgr.UpdateUserPreferences("admin", UserPreferences{
		Theme:            "invalid-falls-back-light",
		DesktopShortcuts: []DesktopShortcut{},
		ShowWidgets:      true,
	})
	if err != nil || cleared.Theme != "light" || len(cleared.DesktopShortcuts) != 0 {
		t.Fatalf("unexpected cleared result: %+v err=%v", cleared, err)
	}

	tok, _, err := mgr.LoginWithOptions("admin", "StrongPass123!", "192.168.1.10", true)
	if err != nil || tok == "" {
		t.Fatalf("LoginWithOptions failed: %v", err)
	}
	mgr.mu.Lock()
	sess := mgr.sessions[tok]
	mgr.mu.Unlock()
	if sess.ExpiresAt.Sub(sess.CreatedAt) < 6*24*time.Hour {
		t.Fatalf("expected extended stay_signed_in session TTL, got %v", sess.ExpiresAt.Sub(sess.CreatedAt))
	}
}

func TestVaultFileCacheHitIsolationAndWriteThrough(t *testing.T) {
	mgr := NewManager(t.TempDir(), "slot-a")

	// Locked Stage 1 must reject ReadVaultFile and WriteVaultFile.
	if _, err := mgr.ReadVaultFile("pools.json"); err == nil {
		t.Fatal("expected ReadVaultFile to fail while locked")
	}
	if err := mgr.WriteVaultFile("pools.json", []byte("{}")); err == nil {
		t.Fatal("expected WriteVaultFile to fail while locked")
	}

	readCount := 0
	disk := map[string][]byte{
		"pools.json": []byte(`{"pools":[{"id":"p1"}]}`),
	}
	mgr.mu.Lock()
	mgr.locked = false
	mgr.vaultReadHook = func(relPath string) ([]byte, error) {
		readCount++
		return append([]byte(nil), disk[relPath]...), nil
	}
	mgr.vaultWriteHook = func(relPath string, data []byte) error {
		disk[relPath] = append([]byte(nil), data...)
		return nil
	}
	mgr.mu.Unlock()

	// Cold read populates cache; second read must hit cache.
	first, err := mgr.ReadVaultFile("pools.json")
	if err != nil {
		t.Fatalf("first ReadVaultFile failed: %v", err)
	}
	if readCount != 1 {
		t.Fatalf("expected 1 backing read on cold access, got %d", readCount)
	}
	// Mutate caller slice to verify defensive copy isolation.
	first[0] = 'X'

	second, err := mgr.ReadVaultFile("pools.json")
	if err != nil {
		t.Fatalf("second ReadVaultFile failed: %v", err)
	}
	if readCount != 1 {
		t.Fatalf("expected cache hit with readCount=1, got %d", readCount)
	}
	if string(second) != `{"pools":[{"id":"p1"}]}` {
		t.Fatalf("cache corrupted by caller slice mutation: %q", string(second))
	}

	// Write-through updates cache immediately without needing another backing read.
	updatedPayload := []byte(`{"pools":[{"id":"p2"}]}`)
	if err := mgr.WriteVaultFile("pools.json", updatedPayload); err != nil {
		t.Fatalf("WriteVaultFile failed: %v", err)
	}
	updatedPayload[0] = 'Z'

	third, err := mgr.ReadVaultFile("pools.json")
	if err != nil {
		t.Fatalf("third ReadVaultFile failed: %v", err)
	}
	if readCount != 1 {
		t.Fatalf("expected write-through cache hit with readCount=1, got %d", readCount)
	}
	if string(third) != `{"pools":[{"id":"p2"}]}` {
		t.Fatalf("unexpected cached payload after WriteVaultFile: %q", string(third))
	}
}

func TestLoginDeduplicatesSameIPSession(t *testing.T) {
	mgr := NewManager(t.TempDir(), "slot-a")
	hash, err := installer.HashPasswordPBKDF2("StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.locked = false
	mgr.authCfg = AuthConfig{
		Users: []UserRecord{{
			Username:     "admin",
			Role:         "admin",
			PasswordHash: hash,
			Enabled:      true,
		}},
	}
	mgr.mu.Unlock()

	tokA, _, err := mgr.Login("admin", "StrongPass123!", "192.168.131.50")
	if err != nil {
		t.Fatal(err)
	}
	tokB, _, err := mgr.Login("admin", "StrongPass123!", "192.168.131.50")
	if err != nil {
		t.Fatal(err)
	}
	tokOther, _, err := mgr.Login("admin", "StrongPass123!", "192.168.131.99")
	if err != nil {
		t.Fatal(err)
	}

	if _, _, ok := mgr.ValidateSession(tokA); ok {
		t.Fatal("expected older session from same IP to be replaced on re-login")
	}
	if _, _, ok := mgr.ValidateSession(tokB); !ok {
		t.Fatal("expected newest session from 192.168.131.50 to remain valid")
	}
	if _, _, ok := mgr.ValidateSession(tokOther); !ok {
		t.Fatal("expected session from distinct IP 192.168.131.99 to remain valid")
	}
	if got := len(mgr.ActiveSessions(tokB)); got != 2 {
		t.Fatalf("expected exactly 2 deduplicated sessions across distinct IPs, got %d", got)
	}
}

func TestWriteVaultFilesAndBatchFolderPermissions(t *testing.T) {
	mgr := NewManager(t.TempDir(), "slot-a")
	hash, err := installer.HashPasswordPBKDF2("StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	store := map[string][]byte{}
	mgr.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			b, ok := store[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			store[rel] = append([]byte(nil), data...)
			return nil
		},
	)

	if err := mgr.WriteVaultFiles(map[string][]byte{
		"a.json": []byte(`{"a":1}`),
		"b.json": []byte(`{"b":2}`),
	}); err != nil {
		t.Fatalf("WriteVaultFiles failed: %v", err)
	}
	if string(store["a.json"]) != `{"a":1}` || string(store["b.json"]) != `{"b":2}` {
		t.Fatalf("unexpected batch vault contents: %+v", store)
	}
	if err := mgr.WriteVaultFiles(map[string][]byte{"../escape": []byte("bad")}); err == nil {
		t.Fatal("expected traversal path in WriteVaultFiles to fail")
	}

	if err := mgr.SetFolderPermissionsBatch("sf-projects", map[string]string{"admin": FolderPermReadWrite}, map[string]string{"users": FolderPermReadOnly}); err != nil {
		t.Fatalf("SetFolderPermissionsBatch failed: %v", err)
	}
	users, groups, err := mgr.IdentitySnapshot()
	if err != nil {
		t.Fatal(err)
	}
	var adminPerm, usersPerm string
	for _, u := range users {
		if u.Username == "admin" {
			adminPerm = u.FolderPerms["sf-projects"]
		}
	}
	for _, g := range groups {
		if g.Name == "users" {
			usersPerm = g.FolderPerms["sf-projects"]
		}
	}
	if adminPerm != FolderPermReadWrite || usersPerm != FolderPermReadOnly {
		t.Fatalf("unexpected batch folder perms: admin=%q users=%q", adminPerm, usersPerm)
	}
}

func TestReadAllVaultFilesFromDirAndNegativeCache(t *testing.T) {
	dir := t.TempDir()
	encDir := filepath.Join(dir, "config-enc")
	if err := os.MkdirAll(filepath.Join(encDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(encDir, "auth.json"), []byte(`{"users":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(encDir, "nested", "key.pem"), []byte("KEYDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(encDir, "pools.json.tmp"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	files, err := readAllVaultFilesFromDir(encDir)
	if err != nil {
		t.Fatalf("readAllVaultFilesFromDir: %v", err)
	}
	if len(files) != 2 || string(files["auth.json"]) != `{"users":[]}` || string(files[filepath.Join("nested", "key.pem")]) != "KEYDATA" {
		t.Fatalf("unexpected preloaded vault files: %+v", files)
	}
	if _, hasTmp := files["pools.json.tmp"]; hasTmp {
		t.Fatal("expected .tmp files to be excluded from preloaded vault cache")
	}

	// Simulate an unlocked Stage 2 manager with vaultCacheComplete=true and non-existentmd0 vault.luks:
	// reading missing files must return os.ErrNotExist immediately from RAM without invoking losetup/cryptsetup.
	mgr := NewManager(t.TempDir(), "slot-a")
	mgr.mu.Lock()
	mgr.locked = false
	mgr.masterKey = "DUMMY-MASTER-KEY"
	mgr.vaultCache = files
	mgr.vaultCacheComplete = true
	mgr.mu.Unlock()

	for _, missing := range []string{"pools.json", "caches.json", "hot-spares.json", "storage-locations.json", "drivers.json"} {
		if _, err := mgr.ReadVaultFile(missing); !os.IsNotExist(err) {
			t.Fatalf("expected instant os.ErrNotExist for %s, got %v", missing, err)
		}
	}

	// loadNetworkConfigLocked and loadTerminalSNMPConfigLocked must also avoid readVaultBytesRO under m.mu.
	mgr.mu.Lock()
	netCfg := mgr.loadNetworkConfigLocked()
	termCfg := mgr.loadTerminalSNMPConfigLocked()
	mgr.mu.Unlock()
	if netCfg.Hostname == "" || termCfg.SSHPort == 0 {
		t.Fatalf("unexpected default configs from negative cache: net=%+v term=%+v", netCfg, termCfg)
	}

	// Format /etc/hosts with custom hostname.
	hosts := formatEtcHosts("hp-zbook")
	if hosts != "127.0.0.1\tlocalhost hp-zbook\n::1\t\tlocalhost hp-zbook\n" {
		t.Fatalf("unexpected formatEtcHosts output: %q", hosts)
	}

	// Idempotent WriteVaultFile with identical cached bytes must short-circuit without invoking losetup/cryptsetup.
	if err := mgr.WriteVaultFile("auth.json", []byte(`{"users":[]}`)); err != nil {
		t.Fatalf("expected idempotent WriteVaultFile to short-circuit cleanly, got %v", err)
	}

	// Startup status fields propagate into State() while unlocked and clear when finished.
	mgr.SetStartupPhase(true, "Unlocking & mounting encrypted storage pools...")
	st := mgr.State("")
	if !st.StartupInitializing || st.StartupPhase != "Unlocking & mounting encrypted storage pools..." {
		t.Fatalf("unexpected startup state: %+v", st)
	}
	mgr.SetStartupPhase(false, "")
	stDone := mgr.State("")
	if stDone.StartupInitializing || stDone.StartupPhase != "" {
		t.Fatalf("expected cleared startup state, got %+v", stDone)
	}
}

func TestClearPendingUpdate(t *testing.T) {
	md0 := t.TempDir()
	slotB := filepath.Join(md0, "slot-b")
	if err := os.MkdirAll(slotB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slotB, "rootfs.squashfs"), []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := boot.StagePendingSlot(boot.BootState{ActiveSlot: "slot-a", OSVersion: "0.12.1000"}, "slot-b", "0.12.0-beta", "0.1.0-dev")
	if err := boot.AtomicWriteBootState(md0, st); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(md0, "slot-a")
	mgr.mu.Lock()
	mgr.locked = false
	mgr.mu.Unlock()

	if cur := mgr.State(""); cur.PendingSlot != "slot-b" || cur.PendingVersion != "0.12.0-beta" {
		t.Fatalf("unexpected initial pending state: %+v", cur)
	}
	if err := mgr.ClearPendingUpdate(); err != nil {
		t.Fatalf("ClearPendingUpdate: %v", err)
	}
	after := mgr.State("")
	if after.PendingSlot != "" || after.PendingVersion != "" {
		t.Fatalf("expected pending slot cleared, got %+v", after)
	}
	if _, err := os.Stat(filepath.Join(slotB, "rootfs.squashfs")); !os.IsNotExist(err) {
		t.Fatalf("expected staged rootfs.squashfs to be removed, got err=%v", err)
	}
}
