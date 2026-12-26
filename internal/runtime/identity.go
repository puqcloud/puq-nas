// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/puqcloud/puq-nas/internal/installer"
)

const (
	usersVaultFile         = "users.json"
	groupsVaultFile        = "groups.json"
	authPolicyVaultFile    = "auth_policy.json"
	maxPasswordHistoryKeep = 20

	FolderPermNoAccess  = "no_access"
	FolderPermReadWrite = "read_write"
	FolderPermReadOnly  = "read_only"

	AppPermAllow = "allow"
	AppPermDeny  = "deny"

	AppWebUI            = "web_ui"
	AppFileManager      = "file_manager"
	AppWidgets          = "widgets"
	AppResourceMonitor  = "resource_monitor"
	AppLogCenter        = "log_center"
	AppStorageManager   = "storage_manager"
	AppControlPanel     = "control_panel"
	AppAppCenter             = "app_center"
	AppContainerManager      = "container_manager"
	AppVirtualMachineManager = "virtual_machine_manager"
	AppSMB                   = "smb"
	AppSFTP             = "sftp"
	AppFTP              = "ftp"
	AppRsync            = "rsync"
	AppWebDAV           = "webdav"
	AppSSH              = "ssh"

	SpeedModeGroup    = "group"
	SpeedModeCap      = "cap"
	SpeedModeAdvanced = "advanced"

	GroupAdministrators = "administrators"
	GroupUsers          = "users"
	GroupHTTP           = "http"
)

// SupportedAppIDs lists all UI applications, desktop widgets, and file protocols controllable per user/group.
var SupportedAppIDs = []string{
	AppWebUI,
	AppFileManager,
	AppWidgets,
	AppResourceMonitor,
	AppLogCenter,
	AppStorageManager,
	AppControlPanel,
	AppAppCenter,
	AppContainerManager,
	AppVirtualMachineManager,
	AppSMB,
	AppSFTP,
	AppFTP,
	AppRsync,
	AppWebDAV,
	AppSSH,
}

// DefaultUserAllowedAppIDs lists the non-privileged applications/protocols granted by default to the standard "users" group.
var DefaultUserAllowedAppIDs = []string{
	AppWebUI,
	AppFileManager,
	AppSMB,
	AppSFTP,
	AppFTP,
	AppRsync,
	AppWebDAV,
}

// SupportedSpeedServices lists the file transfer services supporting MB/s bandwidth limits.
var SupportedSpeedServices = []string{
	AppFileManager,
	AppFTP,
	AppRsync,
	AppWebDAV,
}

var (
	validUsernameRe    = regexp.MustCompile(`^[a-z_][a-z0-9._-]{0,31}$`)
	validGroupNameRe   = regexp.MustCompile(`^[a-z_][a-z0-9._-]{0,31}$`)
	validDomainLabelRe = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	validDynamicAppRe  = regexp.MustCompile(`^app:[a-z][a-z0-9-]{1,48}(:[a-z][a-z0-9_-]{0,31})?$`)
	validAppIDPartRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,48}$`)
	validWinIDPartRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	commonPasswords    = map[string]struct{}{
		"123456": {}, "12345678": {}, "123456789": {}, "1234567890": {},
		"password": {}, "passw0rd": {}, "qwerty": {}, "qwertyuiop": {},
		"admin": {}, "administrator": {}, "puq-nas": {}, "puqnas": {}, "nasadmin": {},
		"letmein": {}, "welcome": {}, "abc123": {}, "00000000": {},
		"monkey": {}, "dragon": {}, "master": {}, "iloveyou": {},
		"sunshine": {}, "princess": {}, "football": {}, "baseball": {},
		"trustno1": {}, "changeme": {}, "1q2w3e4r": {}, "zaq12wsx": {},
	}
)

// QuotaSpec defines a storage capacity quota in MB, GB, or TB.
type QuotaSpec struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"` // "MB" | "GB" | "TB"
	Bytes uint64  `json:"bytes"`
}

// SpeedLimitSpec defines per-service upload/download rate caps strictly in MB/s.
type SpeedLimitSpec struct {
	Mode         string  `json:"mode"` // "group" | "cap" | "advanced"
	UploadMBps   float64 `json:"upload_mbps"`
	DownloadMBps float64 `json:"download_mbps"`
}

// IdentityUser stores full account metadata, group memberships, permissions, quotas, and speed limits in vault.luks.
type IdentityUser struct {
	UID                    int                       `json:"uid"`
	Username               string                    `json:"username"`
	Description            string                    `json:"description,omitempty"`
	Email                  string                    `json:"email,omitempty"`
	Role                   string                    `json:"role"` // "admin" | "user"
	PasswordHash           string                    `json:"password_hash"`
	NTHash                 string                    `json:"nt_hash,omitempty"`
	ShadowHash             string                    `json:"shadow_hash,omitempty"`
	PasswordChangedAt      string                    `json:"password_changed_at,omitempty"`
	PasswordHistory        []string                  `json:"password_history,omitempty"`
	MustChangePassword     bool                      `json:"must_change_password"`
	DisallowPasswordChange bool                      `json:"disallow_password_change"`
	Deactivated            bool                      `json:"deactivated"`
	DeactivateAfter        string                    `json:"deactivate_after,omitempty"`
	TwoFAEnabled           bool                      `json:"two_fa_enabled"`
	TwoFASecret            string                    `json:"two_fa_secret,omitempty"`
	TwoFALastUsedStep      int64                     `json:"two_fa_last_used_step,omitempty"`
	Trusted2FAGen          int64                     `json:"trusted_2fa_gen,omitempty"`
	IsSystem               bool                      `json:"is_system,omitempty"`
	Groups                 []string                  `json:"groups"`
	FolderPerms            map[string]string         `json:"folder_perms,omitempty"`
	Quotas                 map[string]QuotaSpec      `json:"quotas,omitempty"`
	AppPerms               map[string]string         `json:"app_perms,omitempty"`
	SpeedLimits            map[string]SpeedLimitSpec `json:"speed_limits,omitempty"`
	CreatedAt              string                    `json:"created_at,omitempty"`
}

// IsDeactivatedAt reports whether the account is explicitly deactivated or past its scheduled deactivation timestamp.
func (u IdentityUser) IsDeactivatedAt(now time.Time) bool {
	if u.Deactivated {
		return true
	}
	if strings.TrimSpace(u.DeactivateAfter) == "" {
		return false
	}
	t, err := parseFlexibleTime(u.DeactivateAfter)
	if err != nil {
		return false
	}
	return !now.Before(t)
}

// IdentityUserView is the sanitized API projection of IdentityUser (never includes password hashes).
type IdentityUserView struct {
	UID                    int                       `json:"uid"`
	Username               string                    `json:"username"`
	Description            string                    `json:"description,omitempty"`
	Email                  string                    `json:"email,omitempty"`
	Role                   string                    `json:"role"`
	PasswordChangedAt      string                    `json:"password_changed_at,omitempty"`
	MustChangePassword     bool                      `json:"must_change_password"`
	DisallowPasswordChange bool                      `json:"disallow_password_change"`
	Deactivated            bool                      `json:"deactivated"`
	DeactivateAfter        string                    `json:"deactivate_after,omitempty"`
	Status                 string                    `json:"status"` // "Normal" | "Deactivated"
	TwoFAEnabled           bool                      `json:"two_fa_enabled"`
	TwoFASecret            string                    `json:"two_fa_secret,omitempty"`
	TwoFALastUsedStep      int64                     `json:"two_fa_last_used_step,omitempty"`
	Trusted2FAGen          int64                     `json:"trusted_2fa_gen,omitempty"`
	IsSystem               bool                      `json:"is_system,omitempty"`
	Groups                 []string                  `json:"groups"`
	FolderPerms            map[string]string         `json:"folder_perms"`
	EffectiveFolderPerms   map[string]string         `json:"effective_folder_perms"`
	Quotas                 map[string]QuotaSpec      `json:"quotas"`
	EffectiveQuotas        map[string]EffectiveQuota `json:"effective_quotas"`
	AppPerms               map[string]string         `json:"app_perms"`
	EffectiveAppPerms      map[string]string         `json:"effective_app_perms"`
	SpeedLimits            map[string]SpeedLimitSpec `json:"speed_limits"`
	EffectiveSpeedLimits   map[string]SpeedLimitSpec `json:"effective_speed_limits"`
	CreatedAt              string                    `json:"created_at,omitempty"`
}

// UsersConfig is stored as config-enc/users.json.
type UsersConfig struct {
	Users []IdentityUser `json:"users"`
}

// IdentityGroup stores a local group, members, permissions, per-member quotas, and speed limits.
type IdentityGroup struct {
	GID         int                       `json:"gid"`
	Name        string                    `json:"name"`
	Description string                    `json:"description,omitempty"`
	IsSystem    bool                      `json:"is_system,omitempty"`
	Members     []string                  `json:"members"`
	FolderPerms map[string]string         `json:"folder_perms,omitempty"`
	Quotas      map[string]QuotaSpec      `json:"quotas,omitempty"`
	AppPerms    map[string]string         `json:"app_perms,omitempty"`
	SpeedLimits map[string]SpeedLimitSpec `json:"speed_limits,omitempty"`
	CreatedAt   string                    `json:"created_at,omitempty"`
}

// GroupsConfig is stored as config-enc/groups.json.
type GroupsConfig struct {
	Groups []IdentityGroup `json:"groups"`
}

// PasswordSettings models Control Panel -> User & Group -> Advanced -> Password Settings.
type PasswordSettings struct {
	AllowNonAdminEmailReset    bool `json:"allow_non_admin_email_reset"`
	ForceChangeAfterAdminReset bool `json:"force_change_after_admin_reset"`
	ApplyStrengthRules         bool `json:"apply_strength_rules"`
	ExcludeNameAndDescription  bool `json:"exclude_name_and_description"`
	RequireMixedCase           bool `json:"require_mixed_case"`
	RequireNumeric             bool `json:"require_numeric"`
	RequireSpecialChar         bool `json:"require_special_char"`
	ExcludeCommonPasswords     bool `json:"exclude_common_passwords"`
	MinLength                  int  `json:"min_length"`
	EnablePasswordHistory      bool `json:"enable_password_history"`
	PasswordHistoryCount       int  `json:"password_history_count"`
}

// PasswordExpirationSettings models Control Panel -> User & Group -> Advanced -> Password Expiration.
type PasswordExpirationSettings struct {
	Enabled                bool `json:"enabled"`
	MaxValidDays           int  `json:"max_valid_days"`
	EnableMinValidDays     bool `json:"enable_min_valid_days"`
	MinValidDays           int  `json:"min_valid_days"`
	EnablePromptDays       bool `json:"enable_prompt_days"`
	PromptDaysBefore       int  `json:"prompt_days_before"`
	AllowChangeAfterExpiry bool `json:"allow_change_after_expiry"`
	SendExpiryEmails       bool `json:"send_expiry_emails"`
	SendAtHour             int  `json:"send_at_hour"`
	SendAtMinute           int  `json:"send_at_minute"`
	DaysBeforeNotify       int  `json:"days_before_notify"`
}

// AuthPolicy stores organization-wide password strength and expiration rules.
type AuthPolicy struct {
	PasswordSettings   PasswordSettings           `json:"password_settings"`
	PasswordExpiration PasswordExpirationSettings `json:"password_expiration"`
}

// EffectiveQuota summarizes resolved user, group, and applied quotas for a storage target.
type EffectiveQuota struct {
	UserBytes      uint64 `json:"user_bytes"`
	GroupBytes     uint64 `json:"group_bytes"`
	EffectiveBytes uint64 `json:"effective_bytes"`
}

// CreateUserRequest carries parameters for creating a local NAS user.
type CreateUserRequest struct {
	Username               string                    `json:"username"`
	Description            string                    `json:"description,omitempty"`
	Email                  string                    `json:"email,omitempty"`
	Password               string                    `json:"password"`
	DisallowPasswordChange bool                      `json:"disallow_password_change"`
	SendNotificationMail   bool                      `json:"send_notification_mail,omitempty"`
	Groups                 []string                  `json:"groups,omitempty"`
	FolderPerms            map[string]string         `json:"folder_perms,omitempty"`
	Quotas                 map[string]QuotaSpec      `json:"quotas,omitempty"`
	AppPerms               map[string]string         `json:"app_perms,omitempty"`
	SpeedLimits            map[string]SpeedLimitSpec `json:"speed_limits,omitempty"`
}

// UpdateUserRequest updates profile, group membership, permissions, quotas, speed limits, and status.
type UpdateUserRequest struct {
	Description            *string                   `json:"description,omitempty"`
	Email                  *string                   `json:"email,omitempty"`
	DisallowPasswordChange *bool                     `json:"disallow_password_change,omitempty"`
	Deactivated            *bool                     `json:"deactivated,omitempty"`
	DeactivateAfter        *string                   `json:"deactivate_after,omitempty"`
	Groups                 []string                  `json:"groups,omitempty"`
	HasGroups              bool                      `json:"-"`
	FolderPerms            map[string]string         `json:"folder_perms,omitempty"`
	Quotas                 map[string]QuotaSpec      `json:"quotas,omitempty"`
	AppPerms               map[string]string         `json:"app_perms,omitempty"`
	SpeedLimits            map[string]SpeedLimitSpec `json:"speed_limits,omitempty"`
}

// CreateGroupRequest carries parameters for creating a local NAS group.
type CreateGroupRequest struct {
	Name        string                    `json:"name"`
	Description string                    `json:"description,omitempty"`
	Members     []string                  `json:"members,omitempty"`
	FolderPerms map[string]string         `json:"folder_perms,omitempty"`
	Quotas      map[string]QuotaSpec      `json:"quotas,omitempty"`
	AppPerms    map[string]string         `json:"app_perms,omitempty"`
	SpeedLimits map[string]SpeedLimitSpec `json:"speed_limits,omitempty"`
}

// UpdateGroupRequest carries edits to a local NAS group.
type UpdateGroupRequest struct {
	Description *string                   `json:"description,omitempty"`
	Members     []string                  `json:"members,omitempty"`
	FolderPerms map[string]string         `json:"folder_perms,omitempty"`
	Quotas      map[string]QuotaSpec      `json:"quotas,omitempty"`
	AppPerms    map[string]string         `json:"app_perms,omitempty"`
	SpeedLimits map[string]SpeedLimitSpec `json:"speed_limits,omitempty"`
}

// DefaultAuthPolicy returns standard password strength and expiration defaults matching ref-025.
func DefaultAuthPolicy() AuthPolicy {
	return AuthPolicy{
		PasswordSettings: PasswordSettings{
			AllowNonAdminEmailReset:    false,
			ForceChangeAfterAdminReset: false,
			ApplyStrengthRules:         true,
			ExcludeNameAndDescription:  true,
			RequireMixedCase:           true,
			RequireNumeric:             true,
			RequireSpecialChar:         false,
			ExcludeCommonPasswords:     false,
			MinLength:                  8,
			EnablePasswordHistory:      false,
			PasswordHistoryCount:       1,
		},
		PasswordExpiration: PasswordExpirationSettings{
			Enabled:                false,
			MaxValidDays:           30,
			EnableMinValidDays:     false,
			MinValidDays:           1,
			EnablePromptDays:       false,
			PromptDaysBefore:       7,
			AllowChangeAfterExpiry: true,
			SendExpiryEmails:       false,
			SendAtHour:             0,
			SendAtMinute:           0,
			DaysBeforeNotify:       7,
		},
	}
}

// NormalizeQuotaSpec validates and converts MB/GB/TB into exact bytes.
func NormalizeQuotaSpec(val float64, unit string) (QuotaSpec, error) {
	if val <= 0 {
		return QuotaSpec{}, nil
	}
	u := strings.ToUpper(strings.TrimSpace(unit))
	if u == "" {
		u = "GB"
	}
	var mult float64
	switch u {
	case "MB":
		mult = 1024 * 1024
	case "GB":
		mult = 1024 * 1024 * 1024
	case "TB":
		mult = 1024 * 1024 * 1024 * 1024
	default:
		return QuotaSpec{}, fmt.Errorf("invalid quota unit %q (must be MB, GB, or TB)", unit)
	}
	return QuotaSpec{
		Value: val,
		Unit:  u,
		Bytes: uint64(val * mult),
	}, nil
}

// ResolveFolderPermission calculates effective shared folder access with strict NA > RW > RO precedence.
func ResolveFolderPermission(user IdentityUser, groups []IdentityGroup, folderID string) string {
	candidates := make([]string, 0, len(groups)+1)
	if p := normalizeFolderPerm(user.FolderPerms[folderID]); p != "" {
		candidates = append(candidates, p)
	}
	for _, g := range groups {
		if p := normalizeFolderPerm(g.FolderPerms[folderID]); p != "" {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		return FolderPermNoAccess
	}
	hasRW := false
	hasRO := false
	for _, p := range candidates {
		switch p {
		case FolderPermNoAccess:
			return FolderPermNoAccess
		case FolderPermReadWrite:
			hasRW = true
		case FolderPermReadOnly:
			hasRO = true
		}
	}
	if hasRW {
		return FolderPermReadWrite
	}
	if hasRO {
		return FolderPermReadOnly
	}
	return FolderPermNoAccess
}

// ResolveAppPermission calculates effective application permission:
// administrators always have full Allow; standard users follow strict Deny > Allow > DefaultDeny.
func ResolveAppPermission(user IdentityUser, groups []IdentityGroup, appID string) string {
	if user.Username == "admin" || strings.EqualFold(user.Role, "admin") || slices.Contains(user.Groups, GroupAdministrators) {
		return AppPermAllow
	}
	for _, g := range groups {
		if g.Name == GroupAdministrators {
			return AppPermAllow
		}
	}
	candidates := make([]string, 0, len(groups)+1)
	if p := normalizeAppPerm(user.AppPerms[appID]); p != "" {
		candidates = append(candidates, p)
	}
	for _, g := range groups {
		if p := normalizeAppPerm(g.AppPerms[appID]); p != "" {
			candidates = append(candidates, p)
		}
	}
	hasAllow := false
	for _, p := range candidates {
		if p == AppPermDeny {
			return AppPermDeny
		}
		if p == AppPermAllow {
			hasAllow = true
		}
	}
	if hasAllow {
		return AppPermAllow
	}
	return AppPermDeny
}

// ResolveEffectiveQuota calculates user vs group quotas for a target key (volume or shared folder or user_home).
// User quota overrides group quota when > 0; among multiple groups, the smallest non-zero quota applies.
func ResolveEffectiveQuota(user IdentityUser, groups []IdentityGroup, targetKey string) EffectiveQuota {
	var groupMin uint64
	for _, g := range groups {
		q := g.Quotas[targetKey]
		if q.Bytes > 0 && (groupMin == 0 || q.Bytes < groupMin) {
			groupMin = q.Bytes
		}
	}
	userBytes := user.Quotas[targetKey].Bytes
	effective := groupMin
	if userBytes > 0 {
		effective = userBytes
	}
	return EffectiveQuota{
		UserBytes:      userBytes,
		GroupBytes:     groupMin,
		EffectiveBytes: effective,
	}
}

// ResolveSpeedLimit computes effective upload/download rate caps strictly in MB/s.
func ResolveSpeedLimit(user IdentityUser, groups []IdentityGroup, service string) SpeedLimitSpec {
	if sl, ok := user.SpeedLimits[service]; ok && (sl.Mode == SpeedModeCap || sl.Mode == SpeedModeAdvanced) {
		return SpeedLimitSpec{
			Mode:         sl.Mode,
			UploadMBps:   sl.UploadMBps,
			DownloadMBps: sl.DownloadMBps,
		}
	}
	var upMin, downMin float64
	for _, g := range groups {
		sl, ok := g.SpeedLimits[service]
		if !ok || sl.Mode == "" {
			continue
		}
		if sl.UploadMBps > 0 && (upMin == 0 || sl.UploadMBps < upMin) {
			upMin = sl.UploadMBps
		}
		if sl.DownloadMBps > 0 && (downMin == 0 || sl.DownloadMBps < downMin) {
			downMin = sl.DownloadMBps
		}
	}
	return SpeedLimitSpec{
		Mode:         SpeedModeGroup,
		UploadMBps:   upMin,
		DownloadMBps: downMin,
	}
}

// ValidatePasswordAgainstPolicy checks password length, complexity, username/description exclusion, and reuse history.
func ValidatePasswordAgainstPolicy(policy AuthPolicy, username, description, password string, historyHashes []string) error {
	ps := policy.PasswordSettings
	minLen := ps.MinLength
	if minLen < 8 {
		minLen = 8
	}
	if len(password) < minLen {
		return fmt.Errorf("password must be at least %d characters long", minLen)
	}
	if ps.ApplyStrengthRules {
		lowPass := strings.ToLower(password)
		if ps.ExcludeNameAndDescription {
			if u := strings.ToLower(strings.TrimSpace(username)); u != "" && strings.Contains(lowPass, u) {
				return errors.New("password cannot contain username")
			}
			for _, tok := range strings.Fields(strings.ToLower(description)) {
				if len(tok) >= 3 && strings.Contains(lowPass, tok) {
					return errors.New("password cannot contain words from description")
				}
			}
		}
		if ps.RequireMixedCase {
			hasUpper := false
			hasLower := false
			for _, r := range password {
				if r >= 'A' && r <= 'Z' {
					hasUpper = true
				} else if r >= 'a' && r <= 'z' {
					hasLower = true
				}
			}
			if !hasUpper || !hasLower {
				return errors.New("password must include both uppercase and lowercase letters")
			}
		}
		if ps.RequireNumeric {
			hasDigit := false
			for _, r := range password {
				if r >= '0' && r <= '9' {
					hasDigit = true
					break
				}
			}
			if !hasDigit {
				return errors.New("password must include at least one numeric character")
			}
		}
		if ps.RequireSpecialChar {
			hasSpec := false
			for _, r := range password {
				if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
					hasSpec = true
					break
				}
			}
			if !hasSpec {
				return errors.New("password must include at least one special character")
			}
		}
		if ps.ExcludeCommonPasswords {
			trimmed := strings.Trim(lowPass, "0123456789!@#$%^&*()-_=+[]{};:'\",.<>/?\\|~`")
			leet := strings.NewReplacer("0", "o", "1", "i", "3", "e", "4", "a", "5", "s", "@", "a", "$", "s").Replace(trimmed)
			_, c1 := commonPasswords[lowPass]
			_, c2 := commonPasswords[trimmed]
			_, c3 := commonPasswords[leet]
			if c1 || c2 || c3 {
				return errors.New("password is too common")
			}
		}
	}
	if ps.EnablePasswordHistory && ps.PasswordHistoryCount > 0 {
		limit := min(ps.PasswordHistoryCount, len(historyHashes))
		recent := historyHashes[len(historyHashes)-limit:]
		for _, prev := range recent {
			if prev != "" && installer.VerifyPasswordPBKDF2(password, prev) {
				return fmt.Errorf("password cannot reuse any of the last %d passwords", ps.PasswordHistoryCount)
			}
		}
	}
	return nil
}

// GenerateRandomPassword creates a policy-friendly random password using crypto/rand.
func GenerateRandomPassword(length int) (string, error) {
	if length < 12 {
		length = 12
	}
	if length > 64 {
		length = 64
	}
	const (
		lower   = "abcdefghijkmnopqrstuvwxyz"
		upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		digits  = "23456789"
		special = "!@#$%^&*-_=+"
		all     = lower + upper + digits + special
	)
	out := make([]byte, length)
	required := []string{lower, upper, digits, special}
	for i, set := range required {
		ch, err := pickRandChar(set)
		if err != nil {
			return "", err
		}
		out[i] = ch
	}
	for i := len(required); i < length; i++ {
		ch, err := pickRandChar(all)
		if err != nil {
			return "", err
		}
		out[i] = ch
	}
	// Fisher-Yates shuffle with crypto/rand.
	for i := len(out) - 1; i > 0; i-- {
		jBig, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := int(jBig.Int64())
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

func pickRandChar(charset string) (byte, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
	if err != nil {
		return 0, err
	}
	return charset[n.Int64()], nil
}

func (m *Manager) ensureIdentityLoaded() error {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	if m.identityLoaded {
		m.mu.Unlock()
		return nil
	}
	canReadVault := m.masterKey != "" || m.vaultReadHook != nil
	authSnapshot := cloneAuthConfig(m.authCfg)
	m.mu.Unlock()

	m.identityLoadMu.Lock()
	defer m.identityLoadMu.Unlock()

	m.mu.Lock()
	if m.identityLoaded {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	var usersCfg UsersConfig
	var groupsCfg GroupsConfig
	policy := DefaultAuthPolicy()

	if canReadVault {
		if data, err := m.ReadVaultFile(usersVaultFile); err == nil {
			_ = json.Unmarshal(data, &usersCfg)
		}
		if data, err := m.ReadVaultFile(groupsVaultFile); err == nil {
			_ = json.Unmarshal(data, &groupsCfg)
		}
		if data, err := m.ReadVaultFile(authPolicyVaultFile); err == nil {
			_ = json.Unmarshal(data, &policy)
			normalizeAuthPolicy(&policy)
		}
		if len(authSnapshot.Users) == 0 {
			if data, err := m.ReadVaultFile("auth.json"); err == nil {
				_ = json.Unmarshal(data, &authSnapshot)
			}
		}
	}

	reconcileDefaultIdentity(&usersCfg, &groupsCfg, authSnapshot)

	m.mu.Lock()
	if !m.identityLoaded {
		m.usersCfg = usersCfg
		m.groupsCfg = groupsCfg
		m.authPolicy = policy
		m.identityLoaded = true
	}
	m.mu.Unlock()
	return nil
}

func reconcileDefaultIdentity(usersCfg *UsersConfig, groupsCfg *GroupsConfig, authCfg AuthConfig) {
	nowStr := time.Now().UTC().Format(time.RFC3339)

	// Ensure system groups exist.
	systemGroups := []IdentityGroup{
		{GID: 1000, Name: GroupAdministrators, Description: "System default group", IsSystem: true, Members: []string{"admin"}},
		{GID: 1001, Name: GroupUsers, Description: "System default group", IsSystem: true, Members: []string{"admin"}, AppPerms: defaultUsersAppPerms()},
		{GID: 1002, Name: GroupHTTP, Description: "System default group", IsSystem: true, Members: []string{}},
	}
	for _, sg := range systemGroups {
		found := false
		for i := range groupsCfg.Groups {
			if groupsCfg.Groups[i].Name == sg.Name {
				groupsCfg.Groups[i].IsSystem = true
				if groupsCfg.Groups[i].GID == 0 {
					groupsCfg.Groups[i].GID = sg.GID
				}
				found = true
				break
			}
		}
		if !found {
			sg.CreatedAt = nowStr
			groupsCfg.Groups = append(groupsCfg.Groups, sg)
		}
	}

	// Ensure any users present in auth.json exist in users.json.
	adminHash := ""
	adminMustChange := false
	for _, au := range authCfg.Users {
		if au.Username == "admin" {
			adminHash = au.PasswordHash
			adminMustChange = au.MustChangePassword
		}
		if findUserInSlice(usersCfg.Users, au.Username) == nil {
			uid := 1000
			groups := []string{GroupUsers}
			isSys := false
			desc := ""
			if au.Username == "admin" {
				uid = 1000
				groups = []string{GroupAdministrators, GroupUsers}
				isSys = true
				desc = "System default user"
			} else {
				uid = nextAvailableUID(usersCfg.Users)
			}
			usersCfg.Users = append(usersCfg.Users, IdentityUser{
				UID:                uid,
				Username:           au.Username,
				Description:        desc,
				Role:               au.Role,
				PasswordHash:       au.PasswordHash,
				PasswordChangedAt:  nowStr,
				MustChangePassword: au.MustChangePassword,
				Deactivated:        !au.Enabled,
				IsSystem:           isSys,
				Groups:             groups,
				CreatedAt:          nowStr,
			})
		}
	}
	if admin := findUserInSlice(usersCfg.Users, "admin"); admin != nil {
		admin.IsSystem = true
		admin.Role = "admin"
		if adminHash != "" && admin.PasswordHash == "" {
			admin.PasswordHash = adminHash
			admin.MustChangePassword = adminMustChange
		}
		ensureSliceContains(&admin.Groups, GroupAdministrators)
		ensureSliceContains(&admin.Groups, GroupUsers)
	}
	if findUserInSlice(usersCfg.Users, "guest") == nil {
		usersCfg.Users = append(usersCfg.Users, IdentityUser{
			UID:         65534,
			Username:    "guest",
			Description: "Guest",
			Role:        "user",
			Deactivated: true,
			IsSystem:    true,
			Groups:      []string{GroupUsers},
			CreatedAt:   nowStr,
		})
	}
	syncMembershipLinks(usersCfg, groupsCfg)
}

func defaultUsersAppPerms() map[string]string {
	out := make(map[string]string, len(DefaultUserAllowedAppIDs))
	for _, id := range DefaultUserAllowedAppIDs {
		out[id] = AppPermAllow
	}
	return out
}

func syncMembershipLinks(usersCfg *UsersConfig, groupsCfg *GroupsConfig) {
	// Keep IdentityUser.Groups and IdentityGroup.Members bi-directionally consistent.
	validUsers := make(map[string]bool, len(usersCfg.Users))
	for _, u := range usersCfg.Users {
		validUsers[u.Username] = true
	}
	memberMap := make(map[string]map[string]bool, len(groupsCfg.Groups))
	for i := range groupsCfg.Groups {
		g := &groupsCfg.Groups[i]
		mset := make(map[string]bool)
		cleaned := make([]string, 0, len(g.Members))
		for _, u := range g.Members {
			if validUsers[u] && !mset[u] {
				mset[u] = true
				cleaned = append(cleaned, u)
			}
		}
		g.Members = cleaned
		memberMap[g.Name] = mset
	}
	for i := range usersCfg.Users {
		u := &usersCfg.Users[i]
		gset := make(map[string]bool)
		cleaned := make([]string, 0, len(u.Groups))
		for _, gName := range u.Groups {
			if mset, ok := memberMap[gName]; ok && !gset[gName] {
				gset[gName] = true
				cleaned = append(cleaned, gName)
				if !mset[u.Username] {
					mset[u.Username] = true
					for j := range groupsCfg.Groups {
						if groupsCfg.Groups[j].Name == gName {
							groupsCfg.Groups[j].Members = append(groupsCfg.Groups[j].Members, u.Username)
							break
						}
					}
				}
			}
		}
		u.Groups = cleaned
	}
}

// ConfigureMemoryAuth unlocks a Manager instance with an in-memory admin hash and vault hooks (useful for tests).
func (m *Manager) ConfigureMemoryAuth(adminHash string, readHook func(relPath string) ([]byte, error), writeHook func(relPath string, data []byte) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.locked = false
	m.terminalUnlockApplied.Store(true)
	m.identityLoaded = false
	m.authCfg = AuthConfig{
		Users: []UserRecord{{
			Username:     "admin",
			Role:         "admin",
			PasswordHash: adminHash,
			Enabled:      true,
		}},
	}
	m.vaultReadHook = readHook
	m.vaultWriteHook = writeHook
	m.osSyncHook = func(_ []IdentityUser, _ []IdentityGroup) {}
}

// IsAdmin reports whether username has administrator role or belongs to administrators group.
func (m *Manager) IsAdmin(username string) bool {
	if username == "" {
		return false
	}
	m.mu.Lock()
	if m.remoteMode {
		m.identityLoaded = false
	}
	m.mu.Unlock()
	_ = m.ensureIdentityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	if iu := m.findIdentityUserLocked(username); iu != nil {
		if iu.Role == "admin" || slices.Contains(iu.Groups, GroupAdministrators) {
			return true
		}
		return false
	}
	if au := m.findUserLocked(username); au != nil {
		return au.Role == "admin"
	}
	return false
}

// ListUsers returns all users projected with resolved effective permissions, quotas, and speed limits.
func (m *Manager) ListUsers(folderIDs, targetKeys []string) ([]IdentityUserView, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	out := make([]IdentityUserView, 0, len(m.usersCfg.Users))
	for _, u := range m.usersCfg.Users {
		out = append(out, projectUserView(u, m.groupsForUserLocked(u.Username), folderIDs, targetKeys, now))
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username)
	})
	return out, nil
}

// GetUser returns a single projected user view.
func (m *Manager) GetUser(username string, folderIDs, targetKeys []string) (IdentityUserView, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityUserView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	u := m.findIdentityUserLocked(username)
	if u == nil {
		return IdentityUserView{}, fmt.Errorf("user %q not found", username)
	}
	return projectUserView(*u, m.groupsForUserLocked(u.Username), folderIDs, targetKeys, time.Now().UTC()), nil
}

// PreviewUser computes effective permissions, quotas, and speed limits for a candidate user profile before saving.
func (m *Manager) PreviewUser(groupNames []string, folderPerms map[string]string, quotas map[string]QuotaSpec, appPerms map[string]string, speedLimits map[string]SpeedLimitSpec, folderIDs, targetKeys []string) (IdentityUserView, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityUserView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	tempUser := IdentityUser{
		Groups:      groupNames,
		FolderPerms: cloneStringMap(folderPerms),
		Quotas:      cloneQuotaMap(quotas),
		AppPerms:    cloneStringMap(appPerms),
		SpeedLimits: cloneSpeedMap(speedLimits),
	}
	var groups []IdentityGroup
	for _, gn := range groupNames {
		if g := m.findGroupLocked(gn); g != nil {
			groups = append(groups, *g)
		}
	}
	return projectUserView(tempUser, groups, folderIDs, targetKeys, time.Now().UTC()), nil
}

// ValidateEmail validates an optional email address and returns the normalized trimmed form.
// Empty input returns "", nil so optional email fields may remain blank.
func ValidateEmail(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 254 {
		return "", errors.New("invalid email address: exceeds 254 characters")
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) {
			return "", errors.New("invalid email address: whitespace is not allowed")
		}
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return "", errors.New("invalid email address format")
	}
	at := strings.LastIndex(trimmed, "@")
	if at <= 0 || at >= len(trimmed)-1 {
		return "", errors.New("invalid email address format")
	}
	local := trimmed[:at]
	domain := trimmed[at+1:]
	if len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", errors.New("invalid email address local part")
	}
	if strings.Contains(domain, "..") || !strings.Contains(domain, ".") {
		return "", errors.New("invalid email address domain")
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 || len(labels[len(labels)-1]) < 2 {
		return "", errors.New("invalid email address domain")
	}
	for _, lbl := range labels {
		if !validDomainLabelRe.MatchString(lbl) {
			return "", errors.New("invalid email address domain")
		}
	}
	return trimmed, nil
}

// CreateUser creates a new local account in vault.luks, updates auth.json, and syncs Linux OS identity.
func (m *Manager) CreateUser(req CreateUserRequest) (IdentityUserView, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityUserView{}, err
	}
	username := strings.TrimSpace(req.Username)
	if !validUsernameRe.MatchString(username) {
		return IdentityUserView{}, errors.New("username must be 1-32 lowercase letters, digits, '.', '_' or '-'")
	}
	if username == "root" {
		return IdentityUserView{}, errors.New("username 'root' is reserved")
	}
	normEmail, err := ValidateEmail(req.Email)
	if err != nil {
		return IdentityUserView{}, err
	}

	m.mu.Lock()
	if m.findIdentityUserLocked(username) != nil {
		m.mu.Unlock()
		return IdentityUserView{}, fmt.Errorf("user %q already exists", username)
	}
	policy := m.authPolicy
	m.mu.Unlock()

	if err := ValidatePasswordAgainstPolicy(policy, username, req.Description, req.Password, nil); err != nil {
		return IdentityUserView{}, err
	}
	normQuotas, err := normalizeQuotaMap(req.Quotas)
	if err != nil {
		return IdentityUserView{}, err
	}
	hash, err := installer.HashPasswordPBKDF2(req.Password)
	if err != nil {
		return IdentityUserView{}, err
	}
	ntHash := ComputeNTHash(req.Password)
	shadowHash, err := ComputeShadowSHA512(req.Password)
	if err != nil {
		return IdentityUserView{}, err
	}

	m.mu.Lock()
	if m.findIdentityUserLocked(username) != nil {
		m.mu.Unlock()
		return IdentityUserView{}, fmt.Errorf("user %q already exists", username)
	}
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)

	groups := slices.Clone(req.Groups)
	ensureSliceContains(&groups, GroupUsers)
	role := "user"
	if slices.Contains(groups, GroupAdministrators) {
		role = "admin"
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	newUser := IdentityUser{
		UID:                    nextAvailableUID(usersNext.Users),
		Username:               username,
		Description:            strings.TrimSpace(req.Description),
		Email:                  normEmail,
		Role:                   role,
		PasswordHash:           hash,
		NTHash:                 ntHash,
		ShadowHash:             shadowHash,
		PasswordChangedAt:      nowStr,
		PasswordHistory:        []string{hash},
		DisallowPasswordChange: req.DisallowPasswordChange,
		Groups:                 groups,
		FolderPerms:            sanitizeFolderPermMap(req.FolderPerms),
		Quotas:                 normQuotas,
		AppPerms:               sanitizeAppPermMap(req.AppPerms),
		SpeedLimits:            sanitizeSpeedMap(req.SpeedLimits),
		CreatedAt:              nowStr,
	}
	usersNext.Users = append(usersNext.Users, newUser)
	syncMembershipLinks(&usersNext, &groupsNext)
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return IdentityUserView{}, err
	}
	m.mu.Lock()
	groupsResolved := m.groupsForUserLocked(username)
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	m.mu.Unlock()

	m.syncOSIdentity(uCopy, gCopy)
	return projectUserView(newUser, groupsResolved, nil, nil, time.Now().UTC()), nil
}

// UpdateUser updates an existing user's profile, groups, permissions, quotas, speed limits, and status.
func (m *Manager) UpdateUser(username string, req UpdateUserRequest) (IdentityUserView, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityUserView{}, err
	}
	normQuotas, err := normalizeQuotaMap(req.Quotas)
	if err != nil {
		return IdentityUserView{}, err
	}
	var normEmail *string
	if req.Email != nil {
		v, emailErr := ValidateEmail(*req.Email)
		if emailErr != nil {
			return IdentityUserView{}, emailErr
		}
		normEmail = &v
	}

	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	target := findUserInSlice(usersNext.Users, username)
	if target == nil {
		m.mu.Unlock()
		return IdentityUserView{}, fmt.Errorf("user %q not found", username)
	}
	if req.Description != nil {
		target.Description = strings.TrimSpace(*req.Description)
	}
	if normEmail != nil {
		target.Email = *normEmail
	}
	if req.DisallowPasswordChange != nil {
		target.DisallowPasswordChange = *req.DisallowPasswordChange
	}
	if req.Deactivated != nil {
		if target.Username == "admin" && *req.Deactivated {
			m.mu.Unlock()
			return IdentityUserView{}, errors.New("system admin account cannot be deactivated")
		}
		target.Deactivated = *req.Deactivated
	}
	if req.DeactivateAfter != nil {
		val := strings.TrimSpace(*req.DeactivateAfter)
		if val != "" {
			if _, parseErr := parseFlexibleTime(val); parseErr != nil {
				m.mu.Unlock()
				return IdentityUserView{}, fmt.Errorf("invalid deactivate_after date %q", val)
			}
		}
		target.DeactivateAfter = val
	}
	if req.HasGroups {
		groups := slices.Clone(req.Groups)
		ensureSliceContains(&groups, GroupUsers)
		if target.Username == "admin" {
			ensureSliceContains(&groups, GroupAdministrators)
		}
		// Remove from groups not in new list.
		gSet := make(map[string]bool, len(groups))
		for _, gn := range groups {
			gSet[gn] = true
		}
		for i := range groupsNext.Groups {
			if !gSet[groupsNext.Groups[i].Name] {
				groupsNext.Groups[i].Members = removeString(groupsNext.Groups[i].Members, target.Username)
			}
		}
		target.Groups = groups
	}
	if slices.Contains(target.Groups, GroupAdministrators) || target.Username == "admin" {
		target.Role = "admin"
	} else {
		target.Role = "user"
	}
	if req.FolderPerms != nil {
		target.FolderPerms = sanitizeFolderPermMap(req.FolderPerms)
	}
	if req.Quotas != nil {
		target.Quotas = normQuotas
	}
	if req.AppPerms != nil {
		target.AppPerms = sanitizeAppPermMap(req.AppPerms)
	}
	if req.SpeedLimits != nil {
		target.SpeedLimits = sanitizeSpeedMap(req.SpeedLimits)
	}
	syncMembershipLinks(&usersNext, &groupsNext)
	authNext := buildAuthConfigFromUsers(usersNext)
	updatedSnap := *target
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return IdentityUserView{}, err
	}
	m.mu.Lock()
	groupsResolved := m.groupsForUserLocked(username)
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	m.mu.Unlock()

	isAdminAfter := updatedSnap.Username == "admin" || strings.EqualFold(updatedSnap.Role, "admin") || slices.Contains(updatedSnap.Groups, GroupAdministrators)
	if updatedSnap.Deactivated || (!isAdminAfter && ResolveAppPermission(updatedSnap, groupsResolved, AppWebUI) != AppPermAllow) {
		m.RevokeUserSessions(username)
	}

	m.syncOSIdentity(uCopy, gCopy)
	return projectUserView(updatedSnap, groupsResolved, nil, nil, time.Now().UTC()), nil
}

// UpdateOwnProfile updates the caller's own Description and Email without requiring admin privileges.
func (m *Manager) UpdateOwnProfile(username, description, email string) (IdentityUserView, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return IdentityUserView{}, errors.New("username is required")
	}
	normEmail, err := ValidateEmail(email)
	if err != nil {
		return IdentityUserView{}, err
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityUserView{}, err
	}

	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	target := findUserInSlice(usersNext.Users, username)
	if target == nil {
		m.mu.Unlock()
		return IdentityUserView{}, fmt.Errorf("user %q not found", username)
	}
	target.Description = strings.TrimSpace(description)
	target.Email = normEmail
	authNext := buildAuthConfigFromUsers(usersNext)
	updatedSnap := *target
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return IdentityUserView{}, err
	}

	m.mu.Lock()
	groupsResolved := m.groupsForUserLocked(username)
	m.mu.Unlock()

	return projectUserView(updatedSnap, groupsResolved, nil, nil, time.Now().UTC()), nil
}

// ValidatedSession describes an authenticated session with resolved RBAC role and effective app permissions.
type ValidatedSession struct {
	Authenticated          bool              `json:"authenticated"`
	Username               string            `json:"username,omitempty"`
	UID                    int               `json:"uid,omitempty"`
	Role                   string            `json:"role,omitempty"`
	IsAdmin                bool              `json:"is_admin"`
	Groups                 []string          `json:"groups,omitempty"`
	EffectiveAppPerms      map[string]string `json:"effective_app_perms,omitempty"`
	AllowedApps            []string          `json:"allowed_apps,omitempty"`
	DisallowPasswordChange bool              `json:"disallow_password_change"`
	MustChangePassword     bool              `json:"must_change_password"`
	TwoFASetupRequired     bool              `json:"two_fa_setup_required"`
	Locked                 bool              `json:"locked"`
}

// HasApp reports whether the validated session grants access to appID (admins always have access).
func (v ValidatedSession) HasApp(appID string) bool {
	if !v.Authenticated {
		return false
	}
	if v.IsAdmin {
		return true
	}
	return normalizeAppPerm(v.EffectiveAppPerms[appID]) == AppPermAllow
}

// HasAnyApp reports whether the validated session grants access to at least one listed appID.
func (v ValidatedSession) HasAnyApp(appIDs ...string) bool {
	if !v.Authenticated {
		return false
	}
	if v.IsAdmin {
		return true
	}
	for _, id := range appIDs {
		if normalizeAppPerm(v.EffectiveAppPerms[id]) == AppPermAllow {
			return true
		}
	}
	return false
}

// AdminResetUserPassword updates another user's password directly by an administrator.
func (m *Manager) AdminResetUserPassword(username, newPass string) error {
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	m.mu.Lock()
	policy := m.authPolicy
	target := m.findIdentityUserLocked(username)
	if target == nil {
		m.mu.Unlock()
		return fmt.Errorf("user %q not found", username)
	}
	desc := target.Description
	history := slices.Clone(target.PasswordHistory)
	m.mu.Unlock()

	if err := ValidatePasswordAgainstPolicy(policy, username, desc, newPass, history); err != nil {
		return err
	}
	hash, err := installer.HashPasswordPBKDF2(newPass)
	if err != nil {
		return err
	}
	ntHash := ComputeNTHash(newPass)
	shadowHash, err := ComputeShadowSHA512(newPass)
	if err != nil {
		return err
	}

	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	u := findUserInSlice(usersNext.Users, username)
	if u == nil {
		m.mu.Unlock()
		return fmt.Errorf("user %q not found", username)
	}
	u.PasswordHash = hash
	u.NTHash = ntHash
	u.ShadowHash = shadowHash
	u.PasswordChangedAt = time.Now().UTC().Format(time.RFC3339)
	u.PasswordHistory = appendPasswordHistory(u.PasswordHistory, hash, maxPasswordHistoryKeep)
	u.TwoFALastUsedStep = 0
	u.Trusted2FAGen++
	if policy.PasswordSettings.ForceChangeAfterAdminReset {
		u.MustChangePassword = true
	}
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return err
	}
	m.RevokeUserSessions(username)

	m.mu.Lock()
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	m.mu.Unlock()
	m.syncOSIdentity(uCopy, gCopy)
	return nil
}

// ReloadIdentity forces a fresh read of users.json and groups.json from vault.luks (or remote puqnas-system).
func (m *Manager) ReloadIdentity() error {
	m.mu.Lock()
	if !m.remoteMode && m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	m.identityLoaded = false
	m.mu.Unlock()
	return m.ensureIdentityLoaded()
}

// IdentitySnapshot returns fresh copies of all configured users and groups.
// In remoteMode it always refreshes from puqnas-system so services like SMB/FTP/SFTP see recent changes.
func (m *Manager) IdentitySnapshot() ([]IdentityUser, []IdentityGroup, error) {
	if m.remoteMode {
		if err := m.ReloadIdentity(); err != nil {
			return nil, nil, err
		}
	} else if err := m.ensureIdentityLoaded(); err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneUsersConfig(m.usersCfg).Users, cloneGroupsConfig(m.groupsCfg).Groups, nil
}

// VerifyUserCredentials authenticates a non-web service user (FTP/FTPS, etc.) against users.json/groups.json
// and rejects deactivated accounts or invalid credentials.
func (m *Manager) VerifyUserCredentials(username, password string) (IdentityUser, []IdentityGroup, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return IdentityUser{}, nil, errors.New("username is required")
	}
	users, groups, err := m.IdentitySnapshot()
	if err != nil {
		return IdentityUser{}, nil, err
	}
	u := findUserInSlice(users, username)
	if u == nil {
		return IdentityUser{}, nil, errors.New("invalid username or password")
	}
	if u.IsDeactivatedAt(time.Now().UTC()) {
		return IdentityUser{}, nil, errors.New("account is deactivated")
	}
	if u.PasswordHash == "" {
		return IdentityUser{}, nil, errors.New("invalid username or password")
	}
	if !installer.VerifyPasswordPBKDF2(password, u.PasswordHash) {
		return IdentityUser{}, nil, errors.New("invalid username or password")
	}
	var userGroups []IdentityGroup
	for _, g := range groups {
		if slices.Contains(g.Members, u.Username) || slices.Contains(u.Groups, g.Name) {
			userGroups = append(userGroups, g)
		}
	}
	return *u, userGroups, nil
}

// RevokeUserSessions disconnects every active Web UI session belonging to username.
func (m *Manager) RevokeUserSessions(username string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for tok, sess := range m.sessions {
		if sess.Username == username {
			delete(m.sessions, tok)
			removed++
		}
	}
	return removed
}

// RevokeOtherUserSessions disconnects all active Web UI sessions belonging to username except keepToken.
func (m *Manager) RevokeOtherUserSessions(username, keepToken string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for tok, sess := range m.sessions {
		if sess.Username == username && tok != keepToken {
			delete(m.sessions, tok)
			removed++
		}
	}
	return removed
}

// DeleteUser removes a non-system user from vault.luks and OS identity.
func (m *Manager) DeleteUser(username string) error {
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	idx := -1
	for i := range usersNext.Users {
		if usersNext.Users[i].Username == username {
			if usersNext.Users[i].IsSystem || username == "admin" || username == "guest" {
				m.mu.Unlock()
				return fmt.Errorf("system user %q cannot be deleted", username)
			}
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("user %q not found", username)
	}
	usersNext.Users = append(usersNext.Users[:idx], usersNext.Users[idx+1:]...)
	for i := range groupsNext.Groups {
		groupsNext.Groups[i].Members = removeString(groupsNext.Groups[i].Members, username)
	}
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return err
	}
	m.PurgeUserSSHKeys(username)
	m.RevokeUserSessions(username)

	m.mu.Lock()
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	m.mu.Unlock()
	m.syncOSIdentity(uCopy, gCopy)
	return nil
}

// ListGroups returns all configured groups sorted alphabetically.
func (m *Manager) ListGroups() ([]IdentityGroup, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := cloneGroupsConfig(m.groupsCfg).Groups
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// CreateGroup creates a new local group with member assignments, permissions, per-member quotas, and speed limits.
func (m *Manager) CreateGroup(req CreateGroupRequest) (IdentityGroup, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityGroup{}, err
	}
	name := strings.TrimSpace(req.Name)
	if !validGroupNameRe.MatchString(name) {
		return IdentityGroup{}, errors.New("group name must be 1-32 lowercase letters, digits, '.', '_' or '-'")
	}
	normQuotas, err := normalizeQuotaMap(req.Quotas)
	if err != nil {
		return IdentityGroup{}, err
	}

	m.mu.Lock()
	if m.findGroupLocked(name) != nil {
		m.mu.Unlock()
		return IdentityGroup{}, fmt.Errorf("group %q already exists", name)
	}
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)

	g := IdentityGroup{
		GID:         nextAvailableGID(groupsNext.Groups),
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Members:     slices.Clone(req.Members),
		FolderPerms: sanitizeFolderPermMap(req.FolderPerms),
		Quotas:      normQuotas,
		AppPerms:    sanitizeAppPermMap(req.AppPerms),
		SpeedLimits: sanitizeSpeedMap(req.SpeedLimits),
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	groupsNext.Groups = append(groupsNext.Groups, g)
	for _, member := range g.Members {
		if u := findUserInSlice(usersNext.Users, member); u != nil {
			ensureSliceContains(&u.Groups, g.Name)
			if g.Name == GroupAdministrators {
				u.Role = "admin"
			}
		}
	}
	syncMembershipLinks(&usersNext, &groupsNext)
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return IdentityGroup{}, err
	}
	m.mu.Lock()
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	saved := *m.findGroupLocked(name)
	var revokeUsers []string
	for _, u := range m.usersCfg.Users {
		isAdm := u.Username == "admin" || strings.EqualFold(u.Role, "admin") || slices.Contains(u.Groups, GroupAdministrators)
		if !isAdm && ResolveAppPermission(u, m.groupsForUserLocked(u.Username), AppWebUI) != AppPermAllow {
			revokeUsers = append(revokeUsers, u.Username)
		}
	}
	m.mu.Unlock()
	for _, uname := range revokeUsers {
		m.RevokeUserSessions(uname)
	}
	m.syncOSIdentity(uCopy, gCopy)
	return saved, nil
}

// UpdateGroup modifies an existing group's description, members, permissions, quotas, or speed limits.
func (m *Manager) UpdateGroup(name string, req UpdateGroupRequest) (IdentityGroup, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return IdentityGroup{}, err
	}
	normQuotas, err := normalizeQuotaMap(req.Quotas)
	if err != nil {
		return IdentityGroup{}, err
	}

	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	var target *IdentityGroup
	for i := range groupsNext.Groups {
		if groupsNext.Groups[i].Name == name {
			target = &groupsNext.Groups[i]
			break
		}
	}
	if target == nil {
		m.mu.Unlock()
		return IdentityGroup{}, fmt.Errorf("group %q not found", name)
	}
	if req.Description != nil {
		target.Description = strings.TrimSpace(*req.Description)
	}
	if req.Members != nil {
		members := slices.Clone(req.Members)
		if name == GroupAdministrators || name == GroupUsers {
			ensureSliceContains(&members, "admin")
		}
		mSet := make(map[string]bool, len(members))
		for _, member := range members {
			mSet[member] = true
		}
		for i := range usersNext.Users {
			u := &usersNext.Users[i]
			if mSet[u.Username] {
				ensureSliceContains(&u.Groups, name)
			} else if !target.IsSystem || (name != GroupUsers && !(name == GroupAdministrators && u.Username == "admin")) {
				u.Groups = removeString(u.Groups, name)
			}
			if slices.Contains(u.Groups, GroupAdministrators) || u.Username == "admin" {
				u.Role = "admin"
			} else {
				u.Role = "user"
			}
		}
		target.Members = members
	}
	if req.FolderPerms != nil {
		target.FolderPerms = sanitizeFolderPermMap(req.FolderPerms)
	}
	if req.Quotas != nil {
		target.Quotas = normQuotas
	}
	if req.AppPerms != nil {
		target.AppPerms = sanitizeAppPermMap(req.AppPerms)
	}
	if req.SpeedLimits != nil {
		target.SpeedLimits = sanitizeSpeedMap(req.SpeedLimits)
	}
	syncMembershipLinks(&usersNext, &groupsNext)
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return IdentityGroup{}, err
	}
	m.mu.Lock()
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	saved := *m.findGroupLocked(name)
	var revokeUsers []string
	for _, u := range m.usersCfg.Users {
		isAdm := u.Username == "admin" || strings.EqualFold(u.Role, "admin") || slices.Contains(u.Groups, GroupAdministrators)
		if !isAdm && ResolveAppPermission(u, m.groupsForUserLocked(u.Username), AppWebUI) != AppPermAllow {
			revokeUsers = append(revokeUsers, u.Username)
		}
	}
	m.mu.Unlock()
	for _, uname := range revokeUsers {
		m.RevokeUserSessions(uname)
	}
	m.syncOSIdentity(uCopy, gCopy)
	return saved, nil
}

// DeleteGroup deletes a non-system group.
func (m *Manager) DeleteGroup(name string) error {
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)
	idx := -1
	for i := range groupsNext.Groups {
		if groupsNext.Groups[i].Name == name {
			if groupsNext.Groups[i].IsSystem {
				m.mu.Unlock()
				return fmt.Errorf("system group %q cannot be deleted", name)
			}
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("group %q not found", name)
	}
	groupsNext.Groups = append(groupsNext.Groups[:idx], groupsNext.Groups[idx+1:]...)
	for i := range usersNext.Users {
		usersNext.Users[i].Groups = removeString(usersNext.Users[i].Groups, name)
	}
	authNext := buildAuthConfigFromUsers(usersNext)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return err
	}
	m.mu.Lock()
	uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
	gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
	m.mu.Unlock()
	m.syncOSIdentity(uCopy, gCopy)
	return nil
}

// GetAuthPolicy returns the password strength and expiration policy.
func (m *Manager) GetAuthPolicy() (AuthPolicy, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return AuthPolicy{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.authPolicy
	normalizeAuthPolicy(&p)
	return p, nil
}

// UpdateAuthPolicy validates and persists password policy updates inside vault.luks.
func (m *Manager) UpdateAuthPolicy(policy AuthPolicy) (AuthPolicy, error) {
	if err := m.ensureIdentityLoaded(); err != nil {
		return AuthPolicy{}, err
	}
	normalizeAuthPolicy(&policy)
	data, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		return AuthPolicy{}, err
	}
	data = append(data, '\n')

	m.mu.Lock()
	hasVault := m.masterKey != "" || m.vaultWriteHook != nil
	m.mu.Unlock()
	if hasVault {
		if err := m.WriteVaultFile(authPolicyVaultFile, data); err != nil {
			return AuthPolicy{}, err
		}
	}

	m.mu.Lock()
	m.authPolicy = policy
	m.mu.Unlock()
	return policy, nil
}

func (m *Manager) persistIdentityState(usersCfg UsersConfig, groupsCfg GroupsConfig, authCfg AuthConfig) error {
	m.mu.Lock()
	hasVault := m.masterKey != "" || m.vaultWriteHook != nil
	m.mu.Unlock()

	if hasVault {
		uBytes, err := json.MarshalIndent(usersCfg, "", "  ")
		if err != nil {
			return err
		}
		gBytes, err := json.MarshalIndent(groupsCfg, "", "  ")
		if err != nil {
			return err
		}
		aBytes, err := json.MarshalIndent(authCfg, "", "  ")
		if err != nil {
			return err
		}
		if err := m.WriteVaultFiles(map[string][]byte{
			usersVaultFile:  append(uBytes, '\n'),
			groupsVaultFile: append(gBytes, '\n'),
			"auth.json":     append(aBytes, '\n'),
		}); err != nil {
			return err
		}
	}

	m.mu.Lock()
	m.usersCfg = usersCfg
	m.groupsCfg = groupsCfg
	m.authCfg = authCfg
	m.identityLoaded = true
	m.mu.Unlock()
	return nil
}

// SetFolderPermissionsBatch updates permissions for one shared folder across all users and groups in a single vault write.
func (m *Manager) SetFolderPermissionsBatch(folderID string, userPerms, groupPerms map[string]string) error {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return errors.New("folder id is required")
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}

	m.mu.Lock()
	usersNext := cloneUsersConfig(m.usersCfg)
	groupsNext := cloneGroupsConfig(m.groupsCfg)

	for i := range usersNext.Users {
		u := &usersNext.Users[i]
		if u.Username == "guest" {
			continue
		}
		if u.FolderPerms == nil {
			u.FolderPerms = make(map[string]string)
		}
		perm := normalizeFolderPerm(userPerms[u.Username])
		if perm == "" {
			delete(u.FolderPerms, folderID)
		} else {
			u.FolderPerms[folderID] = perm
		}
	}
	for i := range groupsNext.Groups {
		g := &groupsNext.Groups[i]
		if g.FolderPerms == nil {
			g.FolderPerms = make(map[string]string)
		}
		perm := normalizeFolderPerm(groupPerms[g.Name])
		if perm == "" {
			delete(g.FolderPerms, folderID)
		} else {
			g.FolderPerms[folderID] = perm
		}
	}
	authNext := buildAuthConfigFromUsers(usersNext)
	uSnap := append([]IdentityUser(nil), usersNext.Users...)
	gSnap := append([]IdentityGroup(nil), groupsNext.Groups...)
	m.mu.Unlock()

	if err := m.persistIdentityState(usersNext, groupsNext, authNext); err != nil {
		return err
	}
	m.syncOSIdentity(uSnap, gSnap)
	return nil
}

func (m *Manager) syncOSIdentity(users []IdentityUser, groups []IdentityGroup) {
	m.syncOSIdentityInternal(users, groups, true)
}

func (m *Manager) syncOSIdentityOnUnlock(users []IdentityUser, groups []IdentityGroup) {
	m.syncOSIdentityInternal(users, groups, false)
}

func (m *Manager) syncOSIdentityInternal(users []IdentityUser, groups []IdentityGroup, reconcileTerminal bool) {
	m.mu.Lock()
	hook := m.osSyncHook
	m.mu.Unlock()
	if hook != nil {
		hook(users, groups)
		return
	}
	SyncPasswdShadowFiles(users, groups)
	if reconcileTerminal {
		m.ReconcileTerminalSNMPIfEnabled()
	}
	if os.Geteuid() != 0 {
		return
	}
	if _, err := exec.LookPath("groupadd"); err != nil {
		return
	}
	for _, g := range groups {
		gidArg := strconv.Itoa(g.GID)
		_ = exec.Command("groupadd", "-f", "-g", gidArg, g.Name).Run()
	}
	for _, u := range users {
		if u.Username == "guest" {
			continue
		}
		uidArg := strconv.Itoa(u.UID)
		homeDir := "/tmp"
		if err := exec.Command("id", u.Username).Run(); err != nil {
			_ = exec.Command("useradd", "-M", "-d", homeDir, "-s", "/usr/sbin/nologin", "-u", uidArg, "-g", GroupUsers, u.Username).Run()
		}
		var secGroups []string
		for _, gn := range u.Groups {
			if gn != GroupUsers {
				secGroups = append(secGroups, gn)
			}
		}
		_ = exec.Command("usermod", "-g", GroupUsers, "-G", strings.Join(secGroups, ","), u.Username).Run()
	}
}

func (m *Manager) findIdentityUserLocked(username string) *IdentityUser {
	return findUserInSlice(m.usersCfg.Users, username)
}

func (m *Manager) findGroupLocked(name string) *IdentityGroup {
	for i := range m.groupsCfg.Groups {
		if m.groupsCfg.Groups[i].Name == name {
			return &m.groupsCfg.Groups[i]
		}
	}
	return nil
}

func (m *Manager) groupsForUserLocked(username string) []IdentityGroup {
	u := m.findIdentityUserLocked(username)
	var out []IdentityGroup
	for _, g := range m.groupsCfg.Groups {
		if slices.Contains(g.Members, username) || (u != nil && slices.Contains(u.Groups, g.Name)) {
			out = append(out, g)
		}
	}
	return out
}

func projectUserView(u IdentityUser, groups []IdentityGroup, folderIDs, targetKeys []string, now time.Time) IdentityUserView {
	status := "Normal"
	if u.IsDeactivatedAt(now) {
		status = "Deactivated"
	}

	allFolderIDs := collectMapKeys(folderIDs, u.FolderPerms, groups)
	effFolders := make(map[string]string, len(allFolderIDs))
	for _, fid := range allFolderIDs {
		effFolders[fid] = ResolveFolderPermission(u, groups, fid)
	}

	allTargets := collectQuotaKeys(targetKeys, u.Quotas, groups)
	effQuotas := make(map[string]EffectiveQuota, len(allTargets))
	for _, tk := range allTargets {
		effQuotas[tk] = ResolveEffectiveQuota(u, groups, tk)
	}

	effApps := make(map[string]string, len(SupportedAppIDs))
	for _, appID := range SupportedAppIDs {
		effApps[appID] = ResolveAppPermission(u, groups, appID)
	}
	for k := range u.AppPerms {
		if validDynamicAppRe.MatchString(k) {
			effApps[k] = ResolveAppPermission(u, groups, k)
		}
	}
	for _, g := range groups {
		for k := range g.AppPerms {
			if validDynamicAppRe.MatchString(k) {
				if _, ok := effApps[k]; !ok {
					effApps[k] = ResolveAppPermission(u, groups, k)
				}
			}
		}
	}

	effSpeeds := make(map[string]SpeedLimitSpec, len(SupportedSpeedServices))
	for _, svc := range SupportedSpeedServices {
		effSpeeds[svc] = ResolveSpeedLimit(u, groups, svc)
	}

	return IdentityUserView{
		UID:                    u.UID,
		Username:               u.Username,
		Description:            u.Description,
		Email:                  u.Email,
		Role:                   u.Role,
		PasswordChangedAt:      u.PasswordChangedAt,
		MustChangePassword:     u.MustChangePassword,
		DisallowPasswordChange: u.DisallowPasswordChange,
		Deactivated:            u.Deactivated,
		DeactivateAfter:        u.DeactivateAfter,
		Status:                 status,
		TwoFAEnabled:           u.TwoFAEnabled,
		IsSystem:               u.IsSystem,
		Groups:                 nonNilSlice(u.Groups),
		FolderPerms:            nonNilStringMap(u.FolderPerms),
		EffectiveFolderPerms:   effFolders,
		Quotas:                 nonNilQuotaMap(u.Quotas),
		EffectiveQuotas:        effQuotas,
		AppPerms:               nonNilStringMap(u.AppPerms),
		EffectiveAppPerms:      effApps,
		SpeedLimits:            nonNilSpeedMap(u.SpeedLimits),
		EffectiveSpeedLimits:   effSpeeds,
		CreatedAt:              u.CreatedAt,
	}
}

func buildAuthConfigFromUsers(usersCfg UsersConfig) AuthConfig {
	out := AuthConfig{Users: make([]UserRecord, 0, len(usersCfg.Users))}
	for _, u := range usersCfg.Users {
		if u.PasswordHash == "" && u.Username == "guest" {
			continue
		}
		out.Users = append(out.Users, UserRecord{
			Username:           u.Username,
			Role:               u.Role,
			PasswordHash:       u.PasswordHash,
			MustChangePassword: u.MustChangePassword,
			Enabled:            !u.Deactivated,
		})
	}
	return out
}

func findUserInSlice(users []IdentityUser, username string) *IdentityUser {
	for i := range users {
		if users[i].Username == username {
			return &users[i]
		}
	}
	return nil
}

func nextAvailableUID(users []IdentityUser) int {
	maxUID := 1000
	for _, u := range users {
		if u.UID >= maxUID && u.UID < 65000 {
			maxUID = u.UID
		}
	}
	return maxUID + 1
}

func nextAvailableGID(groups []IdentityGroup) int {
	maxGID := 1002
	for _, g := range groups {
		if g.GID >= maxGID && g.GID < 65000 {
			maxGID = g.GID
		}
	}
	return maxGID + 1
}

func normalizeFolderPerm(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case FolderPermNoAccess, "na":
		return FolderPermNoAccess
	case FolderPermReadWrite, "rw":
		return FolderPermReadWrite
	case FolderPermReadOnly, "ro":
		return FolderPermReadOnly
	default:
		return ""
	}
}

func normalizeAppPerm(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case AppPermAllow:
		return AppPermAllow
	case AppPermDeny:
		return AppPermDeny
	default:
		return ""
	}
}

func sanitizeFolderPermMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, v := range in {
		if nv := normalizeFolderPerm(v); nv != "" {
			out[k] = nv
		}
	}
	return out
}

func sanitizeAppPermMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, v := range in {
		if !slices.Contains(SupportedAppIDs, k) && !validDynamicAppRe.MatchString(k) {
			continue
		}
		if nv := normalizeAppPerm(v); nv != "" {
			out[k] = nv
		}
	}
	return out
}

func sanitizeSpeedMap(in map[string]SpeedLimitSpec) map[string]SpeedLimitSpec {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]SpeedLimitSpec)
	for k, v := range in {
		if !slices.Contains(SupportedSpeedServices, k) {
			continue
		}
		mode := strings.ToLower(strings.TrimSpace(v.Mode))
		if mode != SpeedModeCap && mode != SpeedModeAdvanced {
			mode = SpeedModeGroup
		}
		up := max(0, v.UploadMBps)
		down := max(0, v.DownloadMBps)
		out[k] = SpeedLimitSpec{Mode: mode, UploadMBps: up, DownloadMBps: down}
	}
	return out
}

func normalizeQuotaMap(in map[string]QuotaSpec) (map[string]QuotaSpec, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]QuotaSpec)
	for k, q := range in {
		if q.Value <= 0 {
			continue
		}
		norm, err := NormalizeQuotaSpec(q.Value, q.Unit)
		if err != nil {
			return nil, err
		}
		out[k] = norm
	}
	return out, nil
}

func normalizeAuthPolicy(p *AuthPolicy) {
	if p.PasswordSettings.MinLength < 8 {
		p.PasswordSettings.MinLength = 8
	}
	if p.PasswordSettings.PasswordHistoryCount < 1 {
		p.PasswordSettings.PasswordHistoryCount = 1
	}
	if p.PasswordExpiration.MaxValidDays < 1 {
		p.PasswordExpiration.MaxValidDays = 30
	}
	if p.PasswordExpiration.MinValidDays < 1 {
		p.PasswordExpiration.MinValidDays = 1
	}
	if p.PasswordExpiration.PromptDaysBefore < 1 {
		p.PasswordExpiration.PromptDaysBefore = 7
	}
	if p.PasswordExpiration.DaysBeforeNotify < 1 {
		p.PasswordExpiration.DaysBeforeNotify = 7
	}
}

func isPasswordExpired(changedAt string, maxDays int, now time.Time) bool {
	if maxDays <= 0 {
		return false
	}
	t, err := parseFlexibleTime(changedAt)
	if err != nil {
		return false
	}
	return now.After(t.Add(time.Duration(maxDays) * 24 * time.Hour))
}

func parseFlexibleTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported time format %q", raw)
}

func appendPasswordHistory(hist []string, hash string, maxKeep int) []string {
	hist = append(slices.Clone(hist), hash)
	if len(hist) > maxKeep {
		hist = hist[len(hist)-maxKeep:]
	}
	return hist
}

func ensureSliceContains(slice *[]string, val string) {
	if !slices.Contains(*slice, val) {
		*slice = append(*slice, val)
	}
}

func removeString(slice []string, target string) []string {
	out := make([]string, 0, len(slice))
	for _, s := range slice {
		if s != target {
			out = append(out, s)
		}
	}
	return out
}

func cloneUsersConfig(in UsersConfig) UsersConfig {
	out := UsersConfig{Users: make([]IdentityUser, len(in.Users))}
	for i, u := range in.Users {
		u.PasswordHistory = slices.Clone(u.PasswordHistory)
		u.Groups = slices.Clone(u.Groups)
		u.FolderPerms = cloneStringMap(u.FolderPerms)
		u.Quotas = cloneQuotaMap(u.Quotas)
		u.AppPerms = cloneStringMap(u.AppPerms)
		u.SpeedLimits = cloneSpeedMap(u.SpeedLimits)
		out.Users[i] = u
	}
	return out
}

func cloneGroupsConfig(in GroupsConfig) GroupsConfig {
	out := GroupsConfig{Groups: make([]IdentityGroup, len(in.Groups))}
	for i, g := range in.Groups {
		g.Members = slices.Clone(g.Members)
		g.FolderPerms = cloneStringMap(g.FolderPerms)
		g.Quotas = cloneQuotaMap(g.Quotas)
		g.AppPerms = cloneStringMap(g.AppPerms)
		g.SpeedLimits = cloneSpeedMap(g.SpeedLimits)
		out.Groups[i] = g
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneQuotaMap(in map[string]QuotaSpec) map[string]QuotaSpec {
	if in == nil {
		return nil
	}
	out := make(map[string]QuotaSpec, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneSpeedMap(in map[string]SpeedLimitSpec) map[string]SpeedLimitSpec {
	if in == nil {
		return nil
	}
	out := make(map[string]SpeedLimitSpec, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return slices.Clone(in)
}

func nonNilStringMap(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return cloneStringMap(in)
}

func nonNilQuotaMap(in map[string]QuotaSpec) map[string]QuotaSpec {
	if in == nil {
		return map[string]QuotaSpec{}
	}
	return cloneQuotaMap(in)
}

func nonNilSpeedMap(in map[string]SpeedLimitSpec) map[string]SpeedLimitSpec {
	if in == nil {
		return map[string]SpeedLimitSpec{}
	}
	return cloneSpeedMap(in)
}

func collectMapKeys(explicit []string, userMap map[string]string, groups []IdentityGroup) []string {
	set := make(map[string]bool)
	for _, k := range explicit {
		if k != "" {
			set[k] = true
		}
	}
	for k := range userMap {
		set[k] = true
	}
	for _, g := range groups {
		for k := range g.FolderPerms {
			set[k] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func collectQuotaKeys(explicit []string, userMap map[string]QuotaSpec, groups []IdentityGroup) []string {
	set := make(map[string]bool)
	for _, k := range explicit {
		if k != "" {
			set[k] = true
		}
	}
	for k := range userMap {
		set[k] = true
	}
	for _, g := range groups {
		for k := range g.Quotas {
			set[k] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PurgeSharedFolderPermissions removes deletedID (and any stale folder ID not in validFolderIDs)
// from all users' and groups' FolderPerms and share:<id> quotas.
func (m *Manager) PurgeSharedFolderPermissions(deletedID string, validFolderIDs []string) error {
	if m.remoteMode && m.purgeFolderPermsHook != nil {
		return m.purgeFolderPermsHook(deletedID, validFolderIDs)
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	m.mu.Lock()
	validSet := make(map[string]bool, len(validFolderIDs))
	hasValid := validFolderIDs != nil
	for _, id := range validFolderIDs {
		validSet[id] = true
	}
	shouldDelete := func(id string) bool {
		if id == deletedID {
			return true
		}
		if hasValid && !validSet[id] {
			return true
		}
		return false
	}
	changed := false
	for i := range m.usersCfg.Users {
		u := &m.usersCfg.Users[i]
		for fid := range u.FolderPerms {
			if shouldDelete(fid) {
				delete(u.FolderPerms, fid)
				changed = true
			}
		}
		for qk := range u.Quotas {
			if strings.HasPrefix(qk, "share:") && shouldDelete(strings.TrimPrefix(qk, "share:")) {
				delete(u.Quotas, qk)
				changed = true
			}
		}
	}
	for i := range m.groupsCfg.Groups {
		g := &m.groupsCfg.Groups[i]
		for fid := range g.FolderPerms {
			if shouldDelete(fid) {
				delete(g.FolderPerms, fid)
				changed = true
			}
		}
		for qk := range g.Quotas {
			if strings.HasPrefix(qk, "share:") && shouldDelete(strings.TrimPrefix(qk, "share:")) {
				delete(g.Quotas, qk)
				changed = true
			}
		}
	}
	if !changed {
		m.mu.Unlock()
		return nil
	}
	usersCfg := m.usersCfg
	groupsCfg := m.groupsCfg
	authCfg := m.authCfg
	m.mu.Unlock()
	return m.persistIdentityState(usersCfg, groupsCfg, authCfg)
}

// AppEndpointSeed describes a PUQ App endpoint/window used for default group RBAC seeding.
type AppEndpointSeed struct {
	WindowID string `json:"window_id"`
	Role     string `json:"role"` // "user" | "admin"
}

// SeedAppEndpointPermissions seeds default per-endpoint permissions for an installed PUQ App:
// group "users" gets Allow on user endpoints only, group "administrators" gets Allow on admin endpoints only.
// Unset keys only are seeded so admin overrides are preserved; legacy "app:<id>" keys are migrated.
func (m *Manager) SeedAppEndpointPermissions(appID string, endpoints []AppEndpointSeed) error {
	if !validAppIDPartRe.MatchString(appID) {
		return fmt.Errorf("invalid app id %q", appID)
	}
	for _, ep := range endpoints {
		if !validWinIDPartRe.MatchString(ep.WindowID) {
			return fmt.Errorf("invalid window id %q", ep.WindowID)
		}
	}
	if m.remoteMode && m.seedAppPermsHook != nil {
		return m.seedAppPermsHook(appID, endpoints)
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	m.mu.Lock()
	legacyKey := "app:" + appID
	changed := false

	migrateLegacy := func(perms map[string]string) {
		if perms == nil {
			return
		}
		legacyVal, hasLegacy := perms[legacyKey]
		if !hasLegacy {
			return
		}
		for _, ep := range endpoints {
			if ep.Role == "admin" {
				continue
			}
			epKey := legacyKey + ":" + ep.WindowID
			if perms[epKey] == "" {
				perms[epKey] = legacyVal
			}
		}
		delete(perms, legacyKey)
		changed = true
	}

	for i := range m.usersCfg.Users {
		migrateLegacy(m.usersCfg.Users[i].AppPerms)
	}
	for i := range m.groupsCfg.Groups {
		g := &m.groupsCfg.Groups[i]
		migrateLegacy(g.AppPerms)
		if g.Name != GroupUsers && g.Name != GroupAdministrators {
			continue
		}
		for _, ep := range endpoints {
			wantGroup := GroupUsers
			if ep.Role == "admin" {
				wantGroup = GroupAdministrators
			}
			if g.Name != wantGroup {
				continue
			}
			epKey := legacyKey + ":" + ep.WindowID
			if g.AppPerms == nil {
				g.AppPerms = make(map[string]string)
			}
			if g.AppPerms[epKey] == "" {
				g.AppPerms[epKey] = AppPermAllow
				changed = true
			}
		}
	}
	if !changed {
		m.mu.Unlock()
		return nil
	}
	usersCfg := m.usersCfg
	groupsCfg := m.groupsCfg
	authCfg := m.authCfg
	m.mu.Unlock()
	return m.persistIdentityState(usersCfg, groupsCfg, authCfg)
}

// PurgeAppEndpointPermissions removes all "app:<id>" and "app:<id>:*" permission keys from all users and groups.
func (m *Manager) PurgeAppEndpointPermissions(appID string) error {
	if !validAppIDPartRe.MatchString(appID) {
		return fmt.Errorf("invalid app id %q", appID)
	}
	if m.remoteMode && m.purgeAppPermsHook != nil {
		return m.purgeAppPermsHook(appID)
	}
	if err := m.ensureIdentityLoaded(); err != nil {
		return err
	}
	m.mu.Lock()
	legacyKey := "app:" + appID
	prefix := legacyKey + ":"
	changed := false
	purgeMap := func(perms map[string]string) {
		for k := range perms {
			if k == legacyKey || strings.HasPrefix(k, prefix) {
				delete(perms, k)
				changed = true
			}
		}
	}
	for i := range m.usersCfg.Users {
		purgeMap(m.usersCfg.Users[i].AppPerms)
	}
	for i := range m.groupsCfg.Groups {
		purgeMap(m.groupsCfg.Groups[i].AppPerms)
	}
	if !changed {
		m.mu.Unlock()
		return nil
	}
	usersCfg := m.usersCfg
	groupsCfg := m.groupsCfg
	authCfg := m.authCfg
	m.mu.Unlock()
	return m.persistIdentityState(usersCfg, groupsCfg, authCfg)
}
