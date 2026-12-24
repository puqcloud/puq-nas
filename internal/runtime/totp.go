// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpPeriodSec = 30
	totpDigits    = 6
)

// TOTPSetupInfo holds provisioning metadata when enabling 2-Factor Authentication for a user.
type TOTPSetupInfo struct {
	Secret     string `json:"secret"`
	OtpauthURL string `json:"otpauth_url"`
	Issuer     string `json:"issuer"`
	Account    string `json:"account"`
}

func generateTOTPSecret() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw), nil
}

// ComputeTOTPCode calculates a 6-digit RFC 6238 TOTP code for secret at timestamp now.
func ComputeTOTPCode(secret string, now time.Time) (string, error) {
	return ComputeTOTPCodeForStep(secret, now.UTC().Unix()/totpPeriodSec)
}

// ComputeTOTPCodeForStep calculates a 6-digit RFC 6238 TOTP code for secret at the given 30-second step.
func ComputeTOTPCodeForStep(secret string, step int64) (string, error) {
	cleaned := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(cleaned)
	if err != nil {
		return "", fmt.Errorf("invalid TOTP secret: %w", err)
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	codeInt := (int(sum[offset]&0x7f) << 24) |
		(int(sum[offset+1]&0xff) << 16) |
		(int(sum[offset+2]&0xff) << 8) |
		int(sum[offset+3]&0xff)
	otp := codeInt % 1000000
	return fmt.Sprintf("%06d", otp), nil
}

// VerifyTOTPCode verifies a 6-digit TOTP code allowing a +/- 1 time-step (30s) clock drift window.
func VerifyTOTPCode(secret, code string, now time.Time) bool {
	_, _, ok := VerifyTOTPCodeStep(secret, code, now, 0)
	return ok
}

// VerifyTOTPCodeStep verifies a 6-digit TOTP code within +/- 1 time-step while rejecting
// any step <= lastUsedStep when lastUsedStep > 0.
func VerifyTOTPCodeStep(secret, code string, now time.Time, lastUsedStep int64) (matchedStep int64, replayed bool, ok bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != totpDigits {
		return 0, false, false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return 0, false, false
		}
	}
	baseStep := now.UTC().Unix() / totpPeriodSec
	for _, offset := range []int64{-1, 0, 1} {
		step := baseStep + offset
		expected, err := ComputeTOTPCodeForStep(secret, step)
		if err == nil && hmac.Equal([]byte(expected), []byte(code)) {
			if lastUsedStep > 0 && step <= lastUsedStep {
				return step, true, false
			}
			return step, false, true
		}
	}
	return 0, false, false
}

// SetupPersonal2FA generates a pending TOTP secret and otpauth provisioning URI for username.
func (m *Manager) SetupPersonal2FA(username string) (TOTPSetupInfo, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return TOTPSetupInfo{}, errors.New("username is required")
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return TOTPSetupInfo{}, err
	}
	secret, err := generateTOTPSecret()
	if err != nil {
		return TOTPSetupInfo{}, err
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return TOTPSetupInfo{}, errors.New("system is locked")
	}
	if m.findIdentityUserLocked(username) == nil {
		m.mu.Unlock()
		return TOTPSetupInfo{}, fmt.Errorf("user %q not found", username)
	}
	if m.pendingTOTPSecrets == nil {
		m.pendingTOTPSecrets = make(map[string]string)
	}
	m.pendingTOTPSecrets[username] = secret
	issuer := m.hostname
	if strings.TrimSpace(issuer) == "" {
		issuer = "PUQ-NAS"
	}
	m.mu.Unlock()

	label := url.PathEscape(issuer + ":" + username)
	otpURL := fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s&algorithm=SHA1&digits=%d&period=%d",
		label, secret, url.QueryEscape(issuer), totpDigits, totpPeriodSec)

	return TOTPSetupInfo{
		Secret:     secret,
		OtpauthURL: otpURL,
		Issuer:     issuer,
		Account:    username,
	}, nil
}

// VerifyAndEnablePersonal2FA confirms a TOTP code against the user's pending secret and enables 2FA in vault.luks.
func (m *Manager) VerifyAndEnablePersonal2FA(username, code string) error {
	return m.VerifyAndEnablePersonal2FAWithSession(username, code, "")
}

// VerifyAndEnablePersonal2FAWithSession confirms a TOTP code, records the setup time-step to prevent reuse,
// invalidates prior trusted devices, and revokes all other active sessions of username.
func (m *Manager) VerifyAndEnablePersonal2FAWithSession(username, code, keepSessionToken string) error {
	username = strings.TrimSpace(username)
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	secret := m.pendingTOTPSecrets[username]
	if secret == "" {
		m.mu.Unlock()
		return errors.New("no pending 2FA setup found; restart setup")
	}
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	target := findUserInSlice(usersNext.Users, username)
	if target == nil {
		m.mu.Unlock()
		return fmt.Errorf("user %q not found", username)
	}
	matchedStep, _, ok := VerifyTOTPCodeStep(secret, code, time.Now().UTC(), target.TwoFALastUsedStep)
	if !ok {
		m.mu.Unlock()
		return errors.New("invalid 6-digit verification code")
	}
	target.TwoFAEnabled = true
	target.TwoFASecret = secret
	target.TwoFALastUsedStep = matchedStep
	target.Trusted2FAGen++
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return err
	}

	m.mu.Lock()
	delete(m.pendingTOTPSecrets, username)
	m.mu.Unlock()
	m.RevokeOtherUserSessions(username, keepSessionToken)
	return nil
}

// DisablePersonal2FA disables 2FA for username after confirming their current account password.
func (m *Manager) DisablePersonal2FA(username, currentPassword string) error {
	username = strings.TrimSpace(username)
	if !m.VerifyUserPassword(username, currentPassword) {
		return errors.New("current password is incorrect")
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	target := findUserInSlice(usersNext.Users, username)
	if target == nil {
		m.mu.Unlock()
		return fmt.Errorf("user %q not found", username)
	}
	target.TwoFAEnabled = false
	target.TwoFASecret = ""
	target.TwoFALastUsedStep = 0
	target.Trusted2FAGen++
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	return m.persistIdentityState(usersNext, groupsNext, authNext)
}

// AdminDisableUser2FA disables 2FA for any target user as an administrator without requiring the user's password.
func (m *Manager) AdminDisableUser2FA(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return errors.New("username is required")
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	target := findUserInSlice(usersNext.Users, username)
	if target == nil {
		m.mu.Unlock()
		return fmt.Errorf("user %q not found", username)
	}
	target.TwoFAEnabled = false
	target.TwoFASecret = ""
	target.TwoFALastUsedStep = 0
	target.Trusted2FAGen++
	delete(m.pendingTOTPSecrets, username)
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	return m.persistIdentityState(usersNext, groupsNext, authNext)
}
