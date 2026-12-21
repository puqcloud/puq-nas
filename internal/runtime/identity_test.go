// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/installer"
)

func newUnlockedIdentityTestManager(t *testing.T) (*Manager, map[string][]byte) {
	t.Helper()
	md0 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(md0, "config"), 0o755)
	_ = boot.AtomicWriteBootState(md0, boot.BootState{ActiveSlot: "slot-a", OSVersion: "0.9.0-dev"})

	mgr := NewManager(md0, "slot-a")
	hash, err := installer.HashPasswordPBKDF2("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}

	var vMu sync.Mutex
	vaultFiles := map[string][]byte{}

	mgr.mu.Lock()
	mgr.locked = false
	mgr.authCfg = AuthConfig{
		Users: []UserRecord{{
			Username: "admin",
			Role:     "admin",
			PasswordHash: hash,
			Enabled:  true,
		}},
	}
	mgr.vaultReadHook = func(relPath string) ([]byte, error) {
		vMu.Lock()
		defer vMu.Unlock()
		b, ok := vaultFiles[relPath]
		if !ok {
			return nil, os.ErrNotExist
		}
		return append([]byte(nil), b...), nil
	}
	mgr.vaultWriteHook = func(relPath string, data []byte) error {
		vMu.Lock()
		defer vMu.Unlock()
		vaultFiles[relPath] = append([]byte(nil), data...)
		return nil
	}
	mgr.osSyncHook = func(_ []IdentityUser, _ []IdentityGroup) {}
	mgr.mu.Unlock()
	return mgr, vaultFiles
}

func TestPermissionQuotaAndSpeedResolutionPrecedence(t *testing.T) {
	// NA > RW > RO
	gRW := IdentityGroup{
		Name:        "editors",
		FolderPerms: map[string]string{"share-1": FolderPermReadWrite, "share-2": FolderPermReadOnly},
		AppPerms:    map[string]string{AppSMB: AppPermAllow, AppFTP: AppPermAllow},
		Quotas:      map[string]QuotaSpec{"share-1": {Value: 50, Unit: "GB", Bytes: 50 << 30}},
		SpeedLimits: map[string]SpeedLimitSpec{AppFTP: {Mode: SpeedModeCap, UploadMBps: 25, DownloadMBps: 60}},
	}
	gDeny := IdentityGroup{
		Name:        "restricted",
		FolderPerms: map[string]string{"share-1": FolderPermNoAccess, "share-2": FolderPermReadWrite},
		AppPerms:    map[string]string{AppFTP: AppPermDeny},
		Quotas:      map[string]QuotaSpec{"share-1": {Value: 10, Unit: "GB", Bytes: 10 << 30}},
		SpeedLimits: map[string]SpeedLimitSpec{AppFTP: {Mode: SpeedModeCap, UploadMBps: 10, DownloadMBps: 20}},
	}
	u := IdentityUser{
		Username:    "alice",
		Role:        "user",
		FolderPerms: map[string]string{"share-1": FolderPermReadWrite, "share-2": FolderPermReadOnly},
		Quotas:      map[string]QuotaSpec{"share-2": {Value: 512, Unit: "MB", Bytes: 512 << 20}},
		SpeedLimits: map[string]SpeedLimitSpec{AppFileManager: {Mode: SpeedModeCap, UploadMBps: 120, DownloadMBps: 200}},
	}

	if got := ResolveFolderPermission(u, []IdentityGroup{gRW, gDeny}, "share-1"); got != FolderPermNoAccess {
		t.Fatalf("expected NA > RW for share-1, got %q", got)
	}
	if got := ResolveFolderPermission(u, []IdentityGroup{gRW, gDeny}, "share-2"); got != FolderPermReadWrite {
		t.Fatalf("expected RW > RO for share-2, got %q", got)
	}
	if got := ResolveFolderPermission(u, []IdentityGroup{gRW}, "unknown"); got != FolderPermNoAccess {
		t.Fatalf("expected default no_access for unspecified folder, got %q", got)
	}

	// Deny > Allow
	if got := ResolveAppPermission(u, []IdentityGroup{gRW, gDeny}, AppFTP); got != AppPermDeny {
		t.Fatalf("expected Deny > Allow for FTP, got %q", got)
	}
	if got := ResolveAppPermission(u, []IdentityGroup{gRW, gDeny}, AppSMB); got != AppPermAllow {
		t.Fatalf("expected Allow for SMB, got %q", got)
	}

	// Quota: smallest group limit wins when user quota is unset; user quota overrides group quota when > 0.
	q1 := ResolveEffectiveQuota(u, []IdentityGroup{gRW, gDeny}, "share-1")
	if q1.GroupBytes != 10<<30 || q1.EffectiveBytes != 10<<30 {
		t.Fatalf("unexpected effective quota for share-1: %+v", q1)
	}
	q2 := ResolveEffectiveQuota(u, []IdentityGroup{gRW, gDeny}, "share-2")
	if q2.UserBytes != 512<<20 || q2.EffectiveBytes != 512<<20 {
		t.Fatalf("unexpected effective quota for share-2: %+v", q2)
	}

	// Speed limits strictly in MB/s.
	slFTP := ResolveSpeedLimit(u, []IdentityGroup{gRW, gDeny}, AppFTP)
	if slFTP.UploadMBps != 10 || slFTP.DownloadMBps != 20 {
		t.Fatalf("expected tightest group cap for FTP, got %+v", slFTP)
	}
	slFM := ResolveSpeedLimit(u, []IdentityGroup{gRW, gDeny}, AppFileManager)
	if slFM.Mode != SpeedModeCap || slFM.UploadMBps != 120 || slFM.DownloadMBps != 200 {
		t.Fatalf("expected user cap for File Manager, got %+v", slFM)
	}
}

func TestNormalizeQuotaUnitsAndPasswordPolicy(t *testing.T) {
	for _, tc := range []struct {
		unit string
		want uint64
	}{
		{"MB", 2 << 20},
		{"GB", 2 << 30},
		{"TB", 2 << 40},
	} {
		q, err := NormalizeQuotaSpec(2, tc.unit)
		if err != nil || q.Bytes != tc.want {
			t.Fatalf("NormalizeQuotaSpec(2, %s) = (%+v, %v), want %d", tc.unit, q, err, tc.want)
		}
	}
	if _, err := NormalizeQuotaSpec(5, "PB"); err == nil {
		t.Fatal("expected unsupported unit PB to fail")
	}

	pol := DefaultAuthPolicy()
	pol.PasswordSettings.RequireSpecialChar = true
	pol.PasswordSettings.ExcludeCommonPasswords = true
	pol.PasswordSettings.EnablePasswordHistory = true
	pol.PasswordSettings.PasswordHistoryCount = 2

	if err := ValidatePasswordAgainstPolicy(pol, "alice", "backup operator", "Alice123!", nil); err == nil {
		t.Fatal("expected password containing username to fail")
	}
	if err := ValidatePasswordAgainstPolicy(pol, "alice", "backup operator", "Backup99!", nil); err == nil {
		t.Fatal("expected password containing description word to fail")
	}
	if err := ValidatePasswordAgainstPolicy(pol, "alice", "user", "NoSpecial1", nil); err == nil {
		t.Fatal("expected password missing special char to fail")
	}
	oldHash, err := installer.HashPasswordPBKDF2("Str0ng!Pass#1")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePasswordAgainstPolicy(pol, "alice", "user", "Str0ng!Pass#1", []string{oldHash}); err == nil {
		t.Fatal("expected reused password in history to fail")
	}
	gen, err := GenerateRandomPassword(14)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePasswordAgainstPolicy(pol, "alice", "user", gen, []string{oldHash}); err != nil {
		t.Fatalf("generated password failed policy: %v", err)
	}
}

func TestUserAndGroupCRUDDeactivateAndPolicyPersistence(t *testing.T) {
	mgr, vault := newUnlockedIdentityTestManager(t)

	users, err := mgr.ListUsers(nil, nil)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(users) != 2 { // admin + guest
		t.Fatalf("expected seeded admin + guest, got %d users", len(users))
	}

	grp, err := mgr.CreateGroup(CreateGroupRequest{
		Name:        "media",
		Description: "Media Team",
		FolderPerms: map[string]string{"movies": FolderPermReadOnly},
		Quotas:      map[string]QuotaSpec{"movies": {Value: 1, Unit: "TB"}},
		SpeedLimits: map[string]SpeedLimitSpec{AppWebDAV: {Mode: SpeedModeCap, UploadMBps: 50, DownloadMBps: 80}},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if grp.GID <= 1002 {
		t.Fatalf("unexpected group GID: %d", grp.GID)
	}

	created, err := mgr.CreateUser(CreateUserRequest{
		Username:    "alice",
		Description: "Media User",
		Email:       "alice@example.org",
		Password:    "StrongPass99",
		Groups:      []string{"media"},
		FolderPerms: map[string]string{"photos": FolderPermReadWrite},
		Quotas:      map[string]QuotaSpec{"user_home": {Value: 20, Unit: "GB"}},
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if created.Status != "Normal" || created.EffectiveFolderPerms["movies"] != FolderPermReadOnly || created.EffectiveQuotas["user_home"].EffectiveBytes != 20<<30 {
		t.Fatalf("unexpected created user view: %+v", created)
	}
	if _, ok := vault[usersVaultFile]; !ok {
		t.Fatal("expected users.json to be written to vault")
	}

	// Verify active user login works and Web UI Deny blocks login.
	tok, _, err := mgr.Login("alice", "StrongPass99", "10.1.1.5")
	if err != nil || tok == "" {
		t.Fatalf("expected alice login to succeed, err=%v", err)
	}

	deact := true
	if _, err := mgr.UpdateUser("alice", UpdateUserRequest{Deactivated: &deact}); err != nil {
		t.Fatalf("deactivate alice: %v", err)
	}
	if _, _, ok := mgr.ValidateSession(tok); ok {
		t.Fatal("expected deactivated user sessions to be revoked")
	}
	if _, _, err := mgr.Login("alice", "StrongPass99", "10.1.1.5"); err == nil {
		t.Fatal("expected deactivated user login to fail")
	}

	// Reactivate, deny Web UI app permission, verify login denied.
	deact = false
	if _, err := mgr.UpdateUser("alice", UpdateUserRequest{
		Deactivated: &deact,
		AppPerms:    map[string]string{AppWebUI: AppPermDeny},
	}); err != nil {
		t.Fatalf("reactivate with web_ui deny: %v", err)
	}
	if _, _, err := mgr.Login("alice", "StrongPass99", "10.1.1.5"); err == nil {
		t.Fatal("expected Web UI Deny to reject login")
	}

	// System guards.
	if err := mgr.DeleteUser("admin"); err == nil {
		t.Fatal("expected DeleteUser('admin') to fail")
	}
	if err := mgr.DeleteUser("guest"); err == nil {
		t.Fatal("expected DeleteUser('guest') to fail")
	}
	if err := mgr.DeleteGroup(GroupAdministrators); err == nil {
		t.Fatal("expected DeleteGroup('administrators') to fail")
	}

	// Password expiration check.
	pol, err := mgr.GetAuthPolicy()
	if err != nil {
		t.Fatal(err)
	}
	pol.PasswordExpiration.Enabled = true
	pol.PasswordExpiration.MaxValidDays = 10
	pol.PasswordExpiration.AllowChangeAfterExpiry = false
	if _, err := mgr.UpdateAuthPolicy(pol); err != nil {
		t.Fatal(err)
	}
	if !isPasswordExpired(time.Now().UTC().Add(-15*24*time.Hour).Format(time.RFC3339), 10, time.Now().UTC()) {
		t.Fatal("expected old password to be marked expired")
	}

	if err := mgr.DeleteUser("alice"); err != nil {
		t.Fatalf("DeleteUser('alice'): %v", err)
	}
	if err := mgr.DeleteGroup("media"); err != nil {
		t.Fatalf("DeleteGroup('media'): %v", err)
	}
}

func TestUpdateUserPasswordRevokesSessions(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "bob",
		Password: "InitialPassword123!",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	tok, _, err := mgr.Login("bob", "InitialPassword123!", "10.1.1.8")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if _, _, ok := mgr.ValidateSession(tok); !ok {
		t.Fatal("expected initial session to be valid")
	}
	if _, err := mgr.UpdateUser("bob", UpdateUserRequest{}); err != nil {
		t.Fatalf("UpdateUser: %v", err)
	}
	if _, _, ok := mgr.ValidateSession(tok); !ok {
		t.Fatal("expected session to remain valid when password is unchanged")
	}
	if err := mgr.AdminResetUserPassword("bob", "AdminResetPass789!"); err != nil {
		t.Fatalf("AdminResetUserPassword: %v", err)
	}
	if _, _, ok := mgr.ValidateSession(tok); ok {
		t.Fatal("expected session to be revoked after AdminResetUserPassword")
	}
}
