// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestTOTPReplayProtectionAndConcurrency(t *testing.T) {
	mgr, vaultFiles := newUnlockedIdentityTestManager(t)
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "totpuser",
		Password: "StrongPass!2026",
		Groups:   []string{GroupUsers},
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	setup, err := mgr.SetupPersonal2FA("totpuser")
	if err != nil {
		t.Fatalf("SetupPersonal2FA: %v", err)
	}
	now := time.Now().UTC()
	setupCode, err := ComputeTOTPCode(setup.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.VerifyAndEnablePersonal2FA("totpuser", setupCode); err != nil {
		t.Fatalf("VerifyAndEnablePersonal2FA: %v", err)
	}

	// Setup code cannot be reused for login.
	if _, _, _, err := mgr.LoginWithSecurity("totpuser", "StrongPass!2026", setupCode, "10.0.0.10", "", false); err == nil {
		t.Fatal("expected setup code to be rejected on login")
	}

	// Next step code is accepted once, and concurrent attempts allow at most 1 success.
	nextCode, err := ComputeTOTPCode(setup.Secret, now.Add(totpPeriodSec*time.Second))
	if err != nil {
		t.Fatal(err)
	}

	const workers = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ip := "10.0.1." + string(rune('1'+idx))
			tok, _, _, lErr := mgr.LoginWithSecurity("totpuser", "StrongPass!2026", nextCode, ip, "", false)
			if lErr == nil && tok != "" {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if successes != 1 {
		t.Fatalf("expected exactly 1 concurrent login to succeed for the same TOTP step, got %d", successes)
	}

	// Verify TwoFALastUsedStep persisted into vault users.json.
	rawUsers := vaultFiles[usersVaultFile]
	var persisted UsersConfig
	if err := json.Unmarshal(rawUsers, &persisted); err != nil {
		t.Fatalf("unmarshal persisted users: %v", err)
	}
	u := findUserInSlice(persisted.Users, "totpuser")
	if u == nil || u.TwoFALastUsedStep == 0 {
		t.Fatalf("expected persisted TwoFALastUsedStep > 0, got %+v", u)
	}

	// Disabling and re-enabling resets step.
	if err := mgr.AdminDisableUser2FA("totpuser"); err != nil {
		t.Fatalf("AdminDisableUser2FA: %v", err)
	}
	uAfter := mgr.findIdentityUserLocked("totpuser")
	if uAfter == nil || uAfter.TwoFALastUsedStep != 0 {
		t.Fatalf("expected TwoFALastUsedStep reset to 0 after disable, got %+v", uAfter)
	}
}

func TestPasswordChangeSessionRotationTOTPAndWebUIRevocation(t *testing.T) {
	mgr, _ := newUnlockedIdentityTestManager(t)
	if _, err := mgr.CreateUser(CreateUserRequest{
		Username: "rotuser",
		Password: "StrongPass!2026",
		Groups:   []string{GroupUsers},
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	setup, err := mgr.SetupPersonal2FA("rotuser")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	code0, err := ComputeTOTPCode(setup.Secret, now.Add(-totpPeriodSec*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.VerifyAndEnablePersonal2FA("rotuser", code0); err != nil {
		t.Fatal(err)
	}

	code1, _ := ComputeTOTPCode(setup.Secret, now)
	tokA, _, _, err := mgr.LoginWithSecurity("rotuser", "StrongPass!2026", code1, "10.0.0.21", "", false)
	if err != nil || tokA == "" {
		t.Fatalf("login A failed: %v", err)
	}
	trustTok, ok := mgr.BuildTrusted2FATokenForUser("rotuser")
	if !ok || trustTok == "" {
		t.Fatal("expected trusted 2FA token to be generated")
	}
	tokB, _, _, err := mgr.LoginWithSecurity("rotuser", "StrongPass!2026", "", "10.0.0.22", trustTok, false)
	if err != nil || tokB == "" {
		t.Fatalf("login B with trusted cookie failed: %v", err)
	}

	// ChangePasswordWithTOTP requires TOTP when 2FA is enabled.
	if err := mgr.ChangePasswordWithTOTP("rotuser", "StrongPass!2026", "NewStrong!2027", ""); err == nil {
		t.Fatal("expected ChangePasswordWithTOTP without TOTP to fail when 2FA enabled")
	}
	code2, _ := ComputeTOTPCode(setup.Secret, now.Add(totpPeriodSec*time.Second))
	if err := mgr.ChangePasswordWithTOTP("rotuser", "StrongPass!2026", "NewStrong!2027", code2); err != nil {
		t.Fatalf("ChangePasswordWithTOTP with valid TOTP failed: %v", err)
	}

	// Rotate session A and revoke session B.
	newTokA, _, revoked, err := mgr.RotateSessionAndRevokeOthers("rotuser", tokA, "10.0.0.21")
	if err != nil || newTokA == "" || newTokA == tokA || revoked != 1 {
		t.Fatalf("unexpected rotation result: newTokA=%q revoked=%d err=%v", newTokA, revoked, err)
	}
	if vs := mgr.ResolveSessionInfo(tokA); vs.Authenticated {
		t.Fatal("expected old session token A to be invalidated")
	}
	if vs := mgr.ResolveSessionInfo(tokB); vs.Authenticated {
		t.Fatal("expected session B to be revoked")
	}
	if vs := mgr.ResolveSessionInfo(newTokA); !vs.Authenticated {
		t.Fatal("expected rotated session token A to be authenticated")
	}

	// Prior trusted-device cookie must now fail validation because Trusted2FAGen incremented.
	iu := mgr.findIdentityUserLocked("rotuser")
	if mgr.ValidateTrusted2FAToken(trustTok, "rotuser", trusted2FASecretMaterial(iu)) {
		t.Fatal("expected trusted 2FA token to be invalidated after password change")
	}

	// Revoking web_ui permission immediately invalidates active session.
	if _, err := mgr.UpdateUser("rotuser", UpdateUserRequest{
		AppPerms: map[string]string{AppWebUI: AppPermDeny},
	}); err != nil {
		t.Fatalf("UpdateUser deny web_ui: %v", err)
	}
	if vs := mgr.ResolveSessionInfo(newTokA); vs.Authenticated {
		t.Fatal("expected session to be invalidated after web_ui permission revoked")
	}
	if _, _, ok := mgr.ValidateSession(newTokA); ok {
		t.Fatal("expected ValidateSession to return false after web_ui permission revoked")
	}
}
