// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"
	"time"
)

func TestAppIsolationAdminVsUserAndPersonal2FA(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)

	// 1. Admin session has IsAdmin=true and Allow across every SupportedAppIDs entry.
	adminTok, _, err := mgr.Login("admin", "AdminPass123!", "10.0.0.1")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	adminVS := mgr.ResolveSessionInfo(adminTok)
	if !adminVS.Authenticated || !adminVS.IsAdmin || adminVS.Role != "admin" {
		t.Fatalf("unexpected admin ValidatedSession: %+v", adminVS)
	}
	for _, id := range SupportedAppIDs {
		if !adminVS.HasApp(id) {
			t.Fatalf("admin expected Allow for %s", id)
		}
	}

	// 2. Standard non-admin user defaults to DefaultUserAllowedAppIDs only, and denies privileged apps & widgets.
	_, err = mgr.CreateUser(CreateUserRequest{
		Username: "bob",
		Password: "StrongVault99!",
	})
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	bobTok, _, err := mgr.Login("bob", "StrongVault99!", "10.0.0.2")
	if err != nil {
		t.Fatalf("bob login: %v", err)
	}
	bobVS := mgr.ResolveSessionInfo(bobTok)
	if bobVS.IsAdmin || bobVS.Role != "user" {
		t.Fatalf("expected non-admin bob, got %+v", bobVS)
	}
	if !bobVS.HasApp(AppWebUI) || !bobVS.HasApp(AppFileManager) {
		t.Fatalf("expected web_ui and file_manager allowed by default for bob: %+v", bobVS.EffectiveAppPerms)
	}
	for _, priv := range []string{AppWidgets, AppControlPanel, AppStorageManager, AppResourceMonitor, AppLogCenter, AppAppCenter, AppContainerManager} {
		if bobVS.HasApp(priv) {
			t.Fatalf("expected non-admin bob denied %s by default", priv)
		}
	}

	// 3. Granting widgets & resource_monitor to bob unlocks only those; removing administrators strips admin.
	if _, err := mgr.UpdateUser("bob", UpdateUserRequest{
		Groups:    []string{GroupAdministrators, GroupUsers},
		HasGroups: true,
	}); err != nil {
		t.Fatalf("promote bob: %v", err)
	}
	if !mgr.ResolveSessionInfo(bobTok).IsAdmin || !mgr.ResolveSessionInfo(bobTok).HasApp(AppControlPanel) {
		t.Fatal("expected administrators group to grant full admin access")
	}
	if _, err := mgr.UpdateUser("bob", UpdateUserRequest{
		Groups:    []string{GroupUsers},
		HasGroups: true,
		AppPerms:  map[string]string{AppWidgets: AppPermAllow, AppResourceMonitor: AppPermAllow},
	}); err != nil {
		t.Fatalf("demote bob: %v", err)
	}
	bobVS = mgr.ResolveSessionInfo(bobTok)
	if bobVS.IsAdmin || !bobVS.HasApp(AppWidgets) || !bobVS.HasApp(AppResourceMonitor) || bobVS.HasApp(AppControlPanel) {
		t.Fatalf("unexpected bob permissions after demotion + selective grants: %+v", bobVS)
	}

	// 4. Personal profile update + login history + preferences.
	updatedProfile, err := mgr.UpdateOwnProfile("bob", "Storage Operator", "bob@example.org")
	if err != nil {
		t.Fatalf("UpdateOwnProfile: %v", err)
	}
	if updatedProfile.Description != "Storage Operator" || updatedProfile.Email != "bob@example.org" {
		t.Fatalf("unexpected updated profile: %+v", updatedProfile)
	}
	hist := mgr.ListUserLoginHistory("bob")
	if len(hist) == 0 || !hist[0].Success {
		t.Fatalf("expected recorded login history for bob, got %+v", hist)
	}

	// 5. Personal TOTP 2FA setup -> verify -> login enforcement -> disable.
	setup, err := mgr.SetupPersonal2FA("bob")
	if err != nil || setup.Secret == "" || setup.OtpauthURL == "" {
		t.Fatalf("SetupPersonal2FA failed: setup=%+v err=%v", setup, err)
	}
	if err := mgr.VerifyAndEnablePersonal2FA("bob", "000000"); err == nil {
		// Wait: 1 in 1,000,000 chance 000000 happens to be valid, compute exact instead for negative check.
		codeNow, _ := ComputeTOTPCode(setup.Secret, time.Now().UTC())
		if codeNow != "000000" {
			t.Fatal("expected invalid TOTP code to be rejected")
		}
	}
	codeNow, err := ComputeTOTPCode(setup.Secret, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.VerifyAndEnablePersonal2FA("bob", codeNow); err != nil {
		t.Fatalf("VerifyAndEnablePersonal2FA: %v", err)
	}
	if _, _, twoFAReq, lErr := mgr.LoginWithAuth("bob", "StrongVault99!", "", "10.0.0.2", false); lErr == nil || !twoFAReq {
		t.Fatalf("expected LoginWithAuth without TOTP to request 2FA, got twoFAReq=%v err=%v", twoFAReq, lErr)
	}
	if _, _, _, lErr := mgr.LoginWithAuth("bob", "StrongVault99!", codeNow, "10.0.0.2", false); lErr == nil {
		t.Fatal("expected setup TOTP code to be rejected on subsequent login")
	}
	nextCode, err := ComputeTOTPCode(setup.Secret, time.Now().UTC().Add(totpPeriodSec*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if tok2, _, _, lErr := mgr.LoginWithAuth("bob", "StrongVault99!", nextCode, "10.0.0.2", false); lErr != nil || tok2 == "" {
		t.Fatalf("expected LoginWithAuth with next-step TOTP to succeed, got err=%v", lErr)
	}
	if err := mgr.DisablePersonal2FA("bob", "StrongVault99!"); err != nil {
		t.Fatalf("DisablePersonal2FA: %v", err)
	}
}

func TestValidateEmailAndAdmin2FA(t *testing.T) {
	for _, valid := range []string{"", "  alice@example.com  ", "ops+nas@sub.domain.org", "alice@nas.local"} {
		if _, err := ValidateEmail(valid); err != nil {
			t.Fatalf("expected valid email for %q, got %v", valid, err)
		}
	}
	for _, bad := range []string{"notanemail", "user@localhost", "user name@example.com", "Alice <alice@example.com>", "a..b@example.com", "a@b..com", "a@b.c"} {
		if _, err := ValidateEmail(bad); err == nil {
			t.Fatalf("expected invalid email error for %q, got nil", bad)
		}
	}

	mgr, _ := newUnlockedIdentityTestManager(t)
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "carol",
		Email:    "not-an-email",
		Password: "StrongVault99!",
	}); err == nil {
		t.Fatal("expected CreateUser to reject invalid email")
	}
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "carol",
		Email:    "carol@example.com",
		Password: "StrongVault99!",
	}); err != nil {
		t.Fatalf("CreateUser carol: %v", err)
	}
	bad := "bad-email"
	if _, err := mgr.UpdateUser("carol", UpdateUserRequest{Email: &bad}); err == nil {
		t.Fatal("expected UpdateUser to reject invalid email")
	}
	if _, err := mgr.UpdateOwnProfile("carol", "Operator", "invalid"); err == nil {
		t.Fatal("expected UpdateOwnProfile to reject invalid email")
	}
	prefs := DefaultUserPreferences()
	prefs.EmailAccounts = []PersonalEmailAccount{{Email: "invalid-email"}}
	if _, err := mgr.UpdateUserPreferences("carol", prefs); err == nil {
		t.Fatal("expected UpdateUserPreferences to reject invalid email account")
	}

	setup, err := mgr.SetupPersonal2FA("carol")
	if err != nil {
		t.Fatalf("SetupPersonal2FA: %v", err)
	}
	code, err := ComputeTOTPCode(setup.Secret, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	// Verify spacing normalization in VerifyTOTPCode as well.
	spaced := code[:3] + " " + code[3:]
	if err := mgr.VerifyAndEnablePersonal2FA("carol", spaced); err != nil {
		t.Fatalf("VerifyAndEnablePersonal2FA with space: %v", err)
	}
	if err := mgr.AdminDisableUser2FA("carol"); err != nil {
		t.Fatalf("AdminDisableUser2FA: %v", err)
	}
	view, err := mgr.GetUser("carol", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.TwoFAEnabled {
		t.Fatal("expected TwoFAEnabled to be false after AdminDisableUser2FA")
	}
}

func TestValidateSessionDynamicAppPerms(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "appuser",
		Password: "StrongPass!2026",
		Groups:   []string{GroupUsers},
		AppPerms: map[string]string{
			AppWebUI:              AppPermAllow,
			"app:hello-puq-app":   AppPermAllow,
			"app:blocked-puq-app": AppPermDeny,
		},
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	tok, _, err := mgr.Login("appuser", "StrongPass!2026", "10.0.0.5")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	vs := mgr.ResolveSessionInfo(tok)
	if !vs.Authenticated || !vs.HasAnyApp("app:hello-puq-app") {
		t.Fatalf("expected HasAnyApp(app:hello-puq-app)=true, got %+v", vs)
	}
	if vs.HasAnyApp("app:blocked-puq-app") || vs.HasAnyApp("app:unknown-app") {
		t.Fatalf("expected denied/unknown dynamic apps to return false, got %+v", vs.EffectiveAppPerms)
	}
}

func TestSeedAndPurgeAppEndpointPermissions(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "alice",
		Password: "StrongPass!2026",
		Groups:   []string{GroupUsers},
		AppPerms: map[string]string{
			AppWebUI:            AppPermAllow,
			"app:hello-puq-app": AppPermAllow,
		},
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	endpoints := []AppEndpointSeed{
		{WindowID: "main", Role: "user"},
		{WindowID: "admin", Role: "admin"},
	}
	if err := mgr.SeedAppEndpointPermissions("hello-puq-app", endpoints); err != nil {
		t.Fatalf("SeedAppEndpointPermissions: %v", err)
	}

	// Verify group defaults: users -> :main allow only; administrators -> :admin allow only.
	groups, err := mgr.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	var usersG, adminsG *IdentityGroup
	for i := range groups {
		if groups[i].Name == GroupUsers {
			usersG = &groups[i]
		} else if groups[i].Name == GroupAdministrators {
			adminsG = &groups[i]
		}
	}
	if usersG == nil || usersG.AppPerms["app:hello-puq-app:main"] != AppPermAllow || usersG.AppPerms["app:hello-puq-app:admin"] != "" {
		t.Fatalf("unexpected users group perms: %+v", usersG)
	}
	if adminsG == nil || adminsG.AppPerms["app:hello-puq-app:admin"] != AppPermAllow || adminsG.AppPerms["app:hello-puq-app:main"] != "" {
		t.Fatalf("unexpected administrators group perms: %+v", adminsG)
	}

	// Verify legacy app:hello-puq-app on alice migrated to :main and legacy key removed.
	alice, err := mgr.GetUser("alice", nil, nil)
	if err != nil {
		t.Fatalf("GetUser(alice): %v", err)
	}
	if alice.AppPerms["app:hello-puq-app"] != "" || alice.AppPerms["app:hello-puq-app:main"] != AppPermAllow {
		t.Fatalf("expected legacy app perm migrated on alice, got %+v", alice.AppPerms)
	}

	// Delegate :admin to alice while denying :main.
	if _, err := mgr.UpdateUser("alice", UpdateUserRequest{
		AppPerms: map[string]string{
			AppWebUI:                  AppPermAllow,
			"app:hello-puq-app:main":  AppPermDeny,
			"app:hello-puq-app:admin": AppPermAllow,
		},
	}); err != nil {
		t.Fatalf("UpdateUser(alice): %v", err)
	}
	tok, _, err := mgr.Login("alice", "StrongPass!2026", "10.0.0.5")
	if err != nil {
		t.Fatalf("Login(alice): %v", err)
	}
	vs := mgr.ResolveSessionInfo(tok)
	if vs.HasApp("app:hello-puq-app:main") || !vs.HasApp("app:hello-puq-app:admin") {
		t.Fatalf("expected alice :main=deny and :admin=allow, got %+v", vs.EffectiveAppPerms)
	}

	// Re-seeding must not overwrite existing group/user choices.
	if _, err := mgr.UpdateGroup(GroupUsers, UpdateGroupRequest{
		AppPerms: map[string]string{
			AppWebUI:                 AppPermAllow,
			"app:hello-puq-app:main": AppPermDeny,
		},
	}); err != nil {
		t.Fatalf("UpdateGroup(users): %v", err)
	}
	if err := mgr.SeedAppEndpointPermissions("hello-puq-app", endpoints); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	groups2, _ := mgr.ListGroups()
	for _, g := range groups2 {
		if g.Name == GroupUsers && g.AppPerms["app:hello-puq-app:main"] != AppPermDeny {
			t.Fatalf("re-seed overwrote explicit Deny on users group: %+v", g.AppPerms)
		}
	}

	// Purge removes all app:hello-puq-app* keys.
	if err := mgr.PurgeAppEndpointPermissions("hello-puq-app"); err != nil {
		t.Fatalf("PurgeAppEndpointPermissions: %v", err)
	}
	alice2, _ := mgr.GetUser("alice", nil, nil)
	if _, ok := alice2.AppPerms["app:hello-puq-app:admin"]; ok {
		t.Fatalf("expected purged app perms on alice, got %+v", alice2.AppPerms)
	}
}
