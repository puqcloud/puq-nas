// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/bundle"
	"github.com/puqcloud/puq-nas/internal/installer"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/version"
)

const (
	sessionTTL          = 12 * time.Hour
	staySignedInSessTTL = 7 * 24 * time.Hour
)

// vaultOpMu serializes all direct opens/mounts of the shared /dev/mapper/puq_vault device across goroutines.
var vaultOpMu sync.Mutex

// UserRecord stores one authenticated account inside encrypted config-enc/auth.json.
type UserRecord struct {
	Username           string `json:"username"`
	Role               string `json:"role"`
	PasswordHash       string `json:"password_hash"`
	MustChangePassword bool   `json:"must_change_password"`
	Enabled            bool   `json:"enabled"`
}

// AuthConfig models config-enc/auth.json inside vault.luks.
type AuthConfig struct {
	Users []UserRecord `json:"users"`
}

// SessionInfo tracks an active authenticated Web UI session in RAM.
type SessionInfo struct {
	Username     string
	ClientIP     string
	CreatedAt    time.Time
	LastActiveAt time.Time
	ExpiresAt    time.Time
	StaySignedIn bool
}

// SessionSummary describes a live active Web UI connection for the Connected Users widget.
type SessionSummary struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	ClientIP    string `json:"client_ip"`
	Protocol    string `json:"protocol"`
	ConnectedAt string `json:"connected_at"`
	IsCurrent   bool   `json:"is_current"`
}

// LoginHistoryEntry records a Web UI authentication event in RAM for Account Activity inspection.
type LoginHistoryEntry struct {
	Timestamp string `json:"timestamp"`
	Username  string `json:"username"`
	ClientIP  string `json:"client_ip"`
	Protocol  string `json:"protocol"`
	Success   bool   `json:"success"`
	Detail    string `json:"detail,omitempty"`
}

// SystemState describes the current Stage 1/2 runtime state returned to the Web UI.
type SystemState struct {
	Stage                  string            `json:"stage"`
	Locked                 bool              `json:"locked"`
	Authenticated          bool              `json:"authenticated"`
	Username               string            `json:"username,omitempty"`
	UID                    int               `json:"uid,omitempty"`
	Role                   string            `json:"role,omitempty"`
	IsAdmin                bool              `json:"is_admin"`
	Groups                 []string          `json:"groups,omitempty"`
	AllowedApps            []string          `json:"allowed_apps,omitempty"`
	EffectiveAppPerms      map[string]string `json:"effective_app_perms,omitempty"`
	DisallowPasswordChange bool              `json:"disallow_password_change"`
	MustChangePassword     bool              `json:"must_change_password"`
	TwoFASetupRequired     bool              `json:"two_fa_setup_required"`
	Hostname               string            `json:"hostname"`
	NodeID                 string            `json:"node_id,omitempty"`
	OSVersion              string            `json:"os_version,omitempty"`
	BootVersion            string            `json:"boot_version,omitempty"`
	MinBootVersion         string            `json:"min_boot_version,omitempty"`
	ActiveSlot             string            `json:"active_slot,omitempty"`
	PendingSlot            string            `json:"pending_slot,omitempty"`
	PendingVersion         string            `json:"pending_version,omitempty"`
	RunningSlot            string            `json:"running_slot,omitempty"`
	BootAttempts           int               `json:"boot_attempts,omitempty"`
	LastRollbackReason     string            `json:"last_rollback_reason,omitempty"`
	SwapActive             bool              `json:"swap_active,omitempty"`
	MD0ReadOnly            bool              `json:"md0_ro,omitempty"`
	StartupInitializing    bool              `json:"startup_initializing,omitempty"`
	StartupPhase           string            `json:"startup_phase,omitempty"`
}

// SanitizeForPublic strips internal version, slot, and node fields when Stage 2 is active and the caller is not an administrator.
func (st SystemState) SanitizeForPublic() SystemState {
	if !st.Locked && !st.IsAdmin {
		st.NodeID = ""
		st.OSVersion = ""
		st.BootVersion = ""
		st.MinBootVersion = ""
		st.ActiveSlot = ""
		st.PendingSlot = ""
		st.PendingVersion = ""
		st.RunningSlot = ""
		st.BootAttempts = 0
		st.LastRollbackReason = ""
		st.SwapActive = false
		st.MD0ReadOnly = false
	}
	return st
}

// Manager coordinates Stage 1/2 unlock, auth sessions, encrypted swap, and A/B updates.
type Manager struct {
	mu            sync.Mutex
	vaultMu       sync.Mutex
	remoteWriteMu sync.Mutex

	MD0Dir        string
	VaultMountDir string
	UpdateDir     string

	locked                  bool
	remoteMode              bool
	purgeFolderPermsHook    func(deletedID string, validFolderIDs []string) error
	seedAppPermsHook        func(appID string, endpoints []AppEndpointSeed) error
	purgeAppPermsHook       func(appID string) error
	masterKey               string
	hostname                string
	nodeID                  string
	bootVersion             string
	runningSlot             string
	bootState               boot.BootState
	authCfg                 AuthConfig
	swapActive              bool
	sessions                map[string]SessionInfo
	loginHistory            []LoginHistoryEntry
	pendingTOTPSecrets      map[string]string
	userPrefs               map[string]UserPreferences
	vaultCache              map[string][]byte
	vaultMissing            map[string]bool
	vaultCacheComplete      bool
	vaultReadHook           func(relPath string) ([]byte, error)
	vaultWriteHook          func(relPath string, data []byte) error
	vaultWriteBatchHook     func(files map[string][]byte) error
	masterKeyHook           func() (string, bool)
	validateSessionHook     func(token string) (string, bool, bool)
	validateSessionInfoHook func(token string) ValidatedSession
	verifyPasswordHook      func(username, password string) bool
	startupInitializing     bool
	startupPhase            string
	startupStatusProbe      func() (bool, string)
	netCfg                  *NetworkConfig
	pendingNet              *pendingNetworkApply
	lastConfirmedNetID      string
	networkRollbackDelay    time.Duration
	applyNetworkHook        func(cfg NetworkConfig) error
	deleteIfaceHook         func(name string) error
	termSNMPCfg             *TerminalSNMPConfig
	termSNMPOpMu            sync.Mutex
	terminalUnlockApplied   atomic.Bool
	sshProc                 *managedDaemon
	snmpProc                *managedDaemon
	applyTerminalSNMPHook   func(cfg TerminalSNMPConfig, allowedUsers []string) (bool, string, bool, string)
	sshKeysMu               sync.Mutex
	sshKeysLoaded           bool
	sshKeys                 []SSHKeyRecord
	sshAuthKeysDir          string
	osSyncHook              func(users []IdentityUser, groups []IdentityGroup)
	onUnlock                func(passphrase string)

	identityLoadMu sync.Mutex
	identityLoaded bool
	usersCfg       UsersConfig
	groupsCfg      GroupsConfig
	authPolicy     AuthPolicy

	securityLoadMu       sync.Mutex
	securityLoaded       bool
	securityCfg          *SecurityConfig
	securityPublicPath   string
	applyFirewallHook    func(fw FirewallConfig, dos DoSConfig) error
	failedLoginsByIP     map[string][]time.Time
	failedUnlockByIP     map[string][]time.Time
	failedVerifyByKey    map[string][]time.Time
	failedAccountLogins  map[string][]time.Time
	blockedAccountsUntil map[string]time.Time

	certsLoadMu sync.Mutex
	certsLoaded bool
	certsStore  *certificatesStore

	regionalMu    sync.Mutex
	ntpServer     *system.NTPServer
	ntpLastStatus string
	ntpLastSyncAt string
	ntpLastError  string
	ntpLastOffset int64
}

// NewManager constructs a Stage 1 runtime Manager loading only unencrypted Stage 1 metadata.
func NewManager(md0Dir, runningSlot string) *Manager {
	if md0Dir == "" {
		md0Dir = "/mnt/md0"
	}
	if runningSlot == "" {
		runningSlot = readCmdlineParam("puqnas.slot")
	}
	bootVer := readCmdlineParam("puqnas.boot_ver")
	if bootVer == "" {
		bootVer = version.BootVersion
	}

	m := &Manager{
		MD0Dir:        md0Dir,
		VaultMountDir: "/mnt/vault",
		UpdateDir:     "/tmp/puqnas-update",
		locked:        true,
		hostname:      "puq-nas",
		bootVersion:   bootVer,
		runningSlot:   runningSlot,
		sessions:      make(map[string]SessionInfo),
		userPrefs:     make(map[string]UserPreferences),
		vaultCache:    make(map[string][]byte),
		vaultMissing:  make(map[string]bool),
	}
	m.loadStage1Metadata()
	return m
}

func (m *Manager) loadStage1Metadata() {
	sysPath := filepath.Join(m.MD0Dir, "config", "system.json")
	if data, err := os.ReadFile(sysPath); err == nil {
		var sysCfg struct {
			NodeID   string `json:"node_id"`
			Hostname string `json:"hostname"`
		}
		if json.Unmarshal(data, &sysCfg) == nil {
			if sysCfg.Hostname != "" {
				m.hostname = sysCfg.Hostname
			}
			m.nodeID = sysCfg.NodeID
		}
	}

	if st, err := boot.ReadBootState(m.MD0Dir); err == nil {
		m.bootState = st
		if m.runningSlot == "" {
			m.runningSlot = st.ActiveSlot
		}
	} else if m.runningSlot == "" {
		m.runningSlot = "slot-a"
	}

	slotManifest := filepath.Join(m.MD0Dir, m.runningSlot, "manifest.json")
	if data, err := os.ReadFile(slotManifest); err == nil {
		var mf bundle.Manifest
		if json.Unmarshal(data, &mf) == nil && mf.OSVersion != "" {
			m.bootState.OSVersion = mf.OSVersion
			m.bootState.MinBootVersion = mf.MinBootVersion
		}
	}
	syncSystemHostnameToOS(m.hostname)
}

// State returns a snapshot of the Stage 1/2 state tailored to the caller's session token.
func (m *Manager) State(sessionToken string) SystemState {
	return m.StateWithIP(sessionToken, "")
}

// StateWithIP returns a snapshot of the Stage 1/2 state validating sessionToken against clientIP.
func (m *Manager) StateWithIP(sessionToken, clientIP string) SystemState {
	_ = m.ensureIdentityLoaded()
	_ = m.ensureSecurityLoaded()

	m.mu.Lock()
	defer m.mu.Unlock()

	st := SystemState{
		Stage:               "1",
		Locked:              m.locked,
		Hostname:            m.hostname,
		NodeID:              m.nodeID,
		OSVersion:           version.OSVersion,
		BootVersion:         m.bootVersion,
		MinBootVersion:      m.bootState.MinBootVersion,
		ActiveSlot:          m.bootState.ActiveSlot,
		PendingSlot:         m.bootState.PendingSlot,
		PendingVersion:      m.bootState.PendingVersion,
		RunningSlot:         m.runningSlot,
		BootAttempts:        m.bootState.BootAttempts,
		LastRollbackReason:  m.bootState.LastRollbackReason,
		SwapActive:          m.swapActive || isSwapActive("/proc/swaps"),
		MD0ReadOnly:         effectiveMD0ReadOnly(m.MD0Dir),
		StartupInitializing: !m.locked && m.startupInitializing,
		StartupPhase:        m.startupPhase,
	}
	if st.OSVersion == "" {
		st.OSVersion = m.bootState.OSVersion
	}

	if !m.locked {
		st.Stage = "2"
		vs := m.resolveSessionWithIPLocked(sessionToken, clientIP)
		if vs.Authenticated {
			st.Authenticated = true
			st.Username = vs.Username
			st.UID = vs.UID
			st.Role = vs.Role
			st.IsAdmin = vs.IsAdmin
			st.Groups = vs.Groups
			st.AllowedApps = vs.AllowedApps
			st.EffectiveAppPerms = vs.EffectiveAppPerms
			st.DisallowPasswordChange = vs.DisallowPasswordChange
			st.MustChangePassword = vs.MustChangePassword
			st.TwoFASetupRequired = vs.TwoFASetupRequired
		}
	}
	return st
}

// IsLocked reports whether the server is still in Stage 1 (pre-unlock).
func (m *Manager) IsLocked() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.locked
}

// Unlock opens vault.luks read-only, activates encrypted md1 swap, and promotes pending A/B slot if healthy.
func (m *Manager) Unlock(passphrase string) error {
	passphrase = strings.TrimSpace(passphrase)
	if passphrase == "" {
		return errors.New("master encryption passphrase is required")
	}

	m.mu.Lock()
	if !m.locked {
		mk := m.masterKey
		m.mu.Unlock()
		if mk != "" {
			if subtle.ConstantTimeCompare([]byte(passphrase), []byte(mk)) == 1 {
				return nil
			}
			return errors.New("invalid LUKS2 master key or damaged vault")
		}
		if _, err := readAuthFromVaultRO(m.MD0Dir, m.VaultMountDir, passphrase); err != nil {
			return errors.New("invalid LUKS2 master key or damaged vault")
		}
		return nil
	}
	md0Dir := m.MD0Dir
	vaultDir := m.VaultMountDir
	runningSlot := m.runningSlot
	bootState := m.bootState
	m.mu.Unlock()

	allFiles, err := readAllVaultFilesRO(md0Dir, vaultDir, passphrase)
	if err != nil {
		return err
	}
	authData, hasAuth := allFiles["auth.json"]
	if !hasAuth {
		return errors.New("read config-enc/auth.json: file does not exist")
	}
	var authCfg AuthConfig
	if err := json.Unmarshal(authData, &authCfg); err != nil {
		return fmt.Errorf("parse config-enc/auth.json: %w", err)
	}
	loadedPrefs := parseUserPrefsBytes(allFiles[userPrefsVaultFile])

	// Activate 2 GiB encrypted swap (md1 -> dm-crypt plain) with an ephemeral random key.
	swapOK := activateEncryptedSwap()

	// Promote pending slot to active slot cleanly once Stage 2 unlock succeeds.
	if promoted, changed := boot.CommitHealthyBoot(bootState, runningSlot); changed {
		if err := withMD0RW(md0Dir, func() error {
			return boot.AtomicWriteBootState(md0Dir, promoted)
		}); err == nil {
			bootState = promoted
		}
	}

	m.mu.Lock()
	m.authCfg = authCfg
	m.userPrefs = loadedPrefs
	m.vaultCache = allFiles
	m.vaultMissing = make(map[string]bool)
	m.vaultCacheComplete = true
	m.masterKey = passphrase
	m.bootState = bootState
	m.swapActive = swapOK || isSwapActive("/proc/swaps")
	m.identityLoaded = false
	m.locked = false
	m.terminalUnlockApplied.Store(false)
	m.startupInitializing = true
	m.startupPhase = "Applying system, network, security & SSH settings..."
	hook := m.onUnlock
	probe := m.startupStatusProbe
	m.mu.Unlock()

	if err := m.ensureIdentityLoaded(); err == nil {
		m.mu.Lock()
		uCopy := append([]IdentityUser(nil), m.usersCfg.Users...)
		gCopy := append([]IdentityGroup(nil), m.groupsCfg.Groups...)
		m.mu.Unlock()
		go m.syncOSIdentityOnUnlock(uCopy, gCopy)
	}

	if hook != nil {
		hook(passphrase)
	}
	go func() {
		m.SetStartupPhase(true, "Applying regional & time settings...")
		m.applyRegionalAfterUnlock()
		m.SetStartupPhase(true, "Restoring network & firewall configuration...")
		m.applyPersistedNetworkOnUnlock()
		m.SetStartupPhase(true, "Starting SSH & SNMP services...")
		m.applyPersistedTerminalSNMPOnUnlock()
		m.applyPersistedSecurityOnUnlock()
		m.SetStartupPhase(true, "Applying hardware & kernel tuning profile...")
		m.applyPersistedKernelTuningOnUnlock()
		m.applyPersistedHardwarePowerOnUnlock()

		if probe != nil {
			deadline := time.Now().Add(300 * time.Second)
			// Brief initial grace window so Stage 2 services spawned by supervisor register their UDS endpoints.
			time.Sleep(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if m.IsLocked() {
					return
				}
				active, phase := probe()
				if !active {
					break
				}
				if phase == "" {
					phase = "Starting Stage 2 storage & application services..."
				}
				m.SetStartupPhase(true, phase)
				time.Sleep(600 * time.Millisecond)
			}
		}
		if !m.IsLocked() {
			m.applyPersistedKernelTuningOnUnlock()
		}
		m.SetStartupPhase(false, "")
	}()
	return nil
}

// SetOnUnlockHook registers a callback invoked once Stage 2 unlocks (e.g. to mount native storage pools).
func (m *Manager) SetOnUnlockHook(fn func(passphrase string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onUnlock = fn
}

// SetStartupStatusProbe registers an optional probe polling Stage 2 peer services (storage, apps) during post-unlock initialization.
func (m *Manager) SetStartupStatusProbe(fn func() (initializing bool, phase string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startupStatusProbe = fn
}

// SetStartupPhase updates the live post-unlock initialization status reported in SystemState.
func (m *Manager) SetStartupPhase(initializing bool, phase string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startupInitializing = initializing
	if !initializing {
		m.startupPhase = ""
	} else {
		m.startupPhase = phase
	}
}

// MasterKey returns the active in-RAM LUKS2 master passphrase when Stage 2 is unlocked.
func (m *Manager) MasterKey() (string, bool) {
	m.mu.Lock()
	hook := m.masterKeyHook
	if hook == nil {
		defer m.mu.Unlock()
		if m.locked || m.masterKey == "" {
			return "", false
		}
		return m.masterKey, true
	}
	m.mu.Unlock()
	return hook()
}

// ReadVaultFile reads a file from config-enc/<relPath> inside vault.luks while keeping md0 read-only.
// Cached Stage 2 reads (including authoritative negative-cache lookups after Unlock) avoid repeated LUKS2 Argon2id opens.
func (m *Manager) ReadVaultFile(relPath string) ([]byte, error) {
	cleanRel, err := sanitizeVaultRelPath(relPath)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if (!m.remoteMode && m.locked) || (m.masterKey == "" && m.vaultReadHook == nil) {
		m.mu.Unlock()
		return nil, errors.New("system is locked")
	}
	if !m.remoteMode {
		if cached, ok := m.vaultCache[cleanRel]; ok {
			out := append([]byte(nil), cached...)
			m.mu.Unlock()
			return out, nil
		}
		if m.vaultReadHook == nil && (m.vaultCacheComplete || m.vaultMissing[cleanRel]) {
			m.mu.Unlock()
			return nil, &os.PathError{Op: "open", Path: cleanRel, Err: os.ErrNotExist}
		}
	}
	md0Dir, vaultDir, key, readHook, remote := m.MD0Dir, m.VaultMountDir, m.masterKey, m.vaultReadHook, m.remoteMode
	m.mu.Unlock()

	if readHook != nil {
		data, err := readHook(cleanRel)
		if err != nil {
			return nil, err
		}
		if !remote {
			m.mu.Lock()
			if !m.locked {
				if m.vaultCache == nil {
					m.vaultCache = make(map[string][]byte)
				}
				m.vaultCache[cleanRel] = append([]byte(nil), data...)
				delete(m.vaultMissing, cleanRel)
			}
			m.mu.Unlock()
		}
		return append([]byte(nil), data...), nil
	}

	m.vaultMu.Lock()
	defer m.vaultMu.Unlock()

	// Re-check cache after acquiring vaultMu to coalesce concurrent cold reads.
	m.mu.Lock()
	if (!remote && m.locked) || (m.masterKey == "" && m.vaultReadHook == nil) {
		m.mu.Unlock()
		return nil, errors.New("system is locked")
	}
	if !remote {
		if cached, ok := m.vaultCache[cleanRel]; ok {
			out := append([]byte(nil), cached...)
			m.mu.Unlock()
			return out, nil
		}
		if m.vaultReadHook == nil && (m.vaultCacheComplete || m.vaultMissing[cleanRel]) {
			m.mu.Unlock()
			return nil, &os.PathError{Op: "open", Path: cleanRel, Err: os.ErrNotExist}
		}
	}
	m.mu.Unlock()

	data, err := readVaultBytesRO(md0Dir, vaultDir, key, cleanRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.mu.Lock()
			if !m.locked && !m.remoteMode {
				if m.vaultMissing == nil {
					m.vaultMissing = make(map[string]bool)
				}
				m.vaultMissing[cleanRel] = true
			}
			m.mu.Unlock()
		}
		return nil, err
	}

	m.mu.Lock()
	if !m.locked && !m.remoteMode {
		if m.vaultCache == nil {
			m.vaultCache = make(map[string][]byte)
		}
		m.vaultCache[cleanRel] = append([]byte(nil), data...)
		delete(m.vaultMissing, cleanRel)
	}
	m.mu.Unlock()
	return append([]byte(nil), data...), nil
}

// readVaultFileLocked reads config-enc/<relPath> when the caller already holds m.mu.
// In Stage 2 after Unlock(), vaultCacheComplete is true so both hits and os.ErrNotExist return immediately in RAM without I/O.
func (m *Manager) readVaultFileLocked(relPath string) ([]byte, error) {
	cleanRel, err := sanitizeVaultRelPath(relPath)
	if err != nil {
		return nil, err
	}
	if !m.remoteMode {
		if cached, ok := m.vaultCache[cleanRel]; ok {
			return append([]byte(nil), cached...), nil
		}
		if m.vaultReadHook == nil && (m.vaultCacheComplete || m.vaultMissing[cleanRel]) {
			return nil, &os.PathError{Op: "open", Path: cleanRel, Err: os.ErrNotExist}
		}
	}
	if m.vaultReadHook != nil {
		data, err := m.vaultReadHook(cleanRel)
		if err == nil && !m.locked && !m.remoteMode {
			if m.vaultCache == nil {
				m.vaultCache = make(map[string][]byte)
			}
			m.vaultCache[cleanRel] = append([]byte(nil), data...)
		}
		return data, err
	}
	data, err := readVaultBytesRO(m.MD0Dir, m.VaultMountDir, m.masterKey, cleanRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !m.locked && !m.remoteMode {
			if m.vaultMissing == nil {
				m.vaultMissing = make(map[string]bool)
			}
			m.vaultMissing[cleanRel] = true
		}
		return nil, err
	}
	if !m.locked && !m.remoteMode {
		if m.vaultCache == nil {
			m.vaultCache = make(map[string][]byte)
		}
		m.vaultCache[cleanRel] = append([]byte(nil), data...)
		delete(m.vaultMissing, cleanRel)
	}
	return append([]byte(nil), data...), nil
}

// WriteVaultFile atomically writes config-enc/<relPath> inside vault.luks, updates the in-RAM cache, and restores md0 read-only.
func (m *Manager) WriteVaultFile(relPath string, data []byte) error {
	return m.WriteVaultFiles(map[string][]byte{relPath: data})
}

// WriteVaultFiles atomically writes multiple config-enc/<relPath> files inside a single vault.luks unlock/mount cycle.
func (m *Manager) WriteVaultFiles(files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}
	cleanFiles := make(map[string][]byte, len(files))
	for relPath, data := range files {
		cleanRel, err := sanitizeVaultRelPath(relPath)
		if err != nil {
			return err
		}
		cleanFiles[cleanRel] = data
	}

	m.mu.Lock()
	if (!m.remoteMode && m.locked) || (m.masterKey == "" && m.vaultWriteHook == nil && m.vaultWriteBatchHook == nil) {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	md0Dir, vaultDir, key, writeHook, writeBatchHook := m.MD0Dir, m.VaultMountDir, m.masterKey, m.vaultWriteHook, m.vaultWriteBatchHook
	m.mu.Unlock()

	if writeBatchHook != nil || writeHook != nil {
		m.remoteWriteMu.Lock()
		defer m.remoteWriteMu.Unlock()
		if writeBatchHook != nil {
			if err := writeBatchHook(cleanFiles); err != nil {
				return err
			}
		} else {
			for cleanRel, data := range cleanFiles {
				if err := writeHook(cleanRel, data); err != nil {
					return err
				}
			}
		}
	} else {
		m.vaultMu.Lock()
		defer m.vaultMu.Unlock()
		m.mu.Lock()
		dirtyFiles := make(map[string][]byte, len(cleanFiles))
		for cleanRel, data := range cleanFiles {
			if existing, ok := m.vaultCache[cleanRel]; ok && bytes.Equal(existing, data) {
				continue
			}
			dirtyFiles[cleanRel] = data
		}
		m.mu.Unlock()
		if len(dirtyFiles) == 0 {
			return nil
		}
		if err := writeVaultFilesBatch(md0Dir, vaultDir, key, dirtyFiles); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if !m.locked && !m.remoteMode {
		if m.vaultCache == nil {
			m.vaultCache = make(map[string][]byte)
		}
		for cleanRel, data := range cleanFiles {
			m.vaultCache[cleanRel] = append([]byte(nil), data...)
			delete(m.vaultMissing, cleanRel)
		}
	}
	m.mu.Unlock()
	return nil
}

func sanitizeVaultRelPath(relPath string) (string, error) {
	if strings.HasPrefix(relPath, "/") {
		return "", errors.New("vault path must be relative")
	}
	clean := filepath.Clean(relPath)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid vault relative path")
	}
	return clean, nil
}

// Login authenticates an admin user in Stage 2 and returns a new session token.
func (m *Manager) Login(username, password, clientIP string) (token string, mustChange bool, err error) {
	return m.LoginWithOptions(username, password, clientIP, false)
}

// LoginWithOptions authenticates a user in Stage 2 with optional extended session lifetime.
func (m *Manager) LoginWithOptions(username, password, clientIP string, staySignedIn bool) (token string, mustChange bool, err error) {
	tok, mc, _, err := m.LoginWithAuth(username, password, "", clientIP, staySignedIn)
	return tok, mc, err
}

// LoginWithAuth authenticates a user in Stage 2, enforcing Web UI permission, password expiry, optional TOTP, and recording login history.
func (m *Manager) LoginWithAuth(username, password, totpCode, clientIP string, staySignedIn bool) (token string, mustChange bool, twoFARequired bool, err error) {
	return m.LoginWithSecurity(username, password, totpCode, clientIP, "", staySignedIn)
}

// LoginWithSecurity authenticates a user in Stage 2 while enforcing Auto Block, Account Protection, and trusted 2FA device policies.
func (m *Manager) LoginWithSecurity(username, password, totpCode, clientIP, trusted2FACookie string, staySignedIn bool) (token string, mustChange bool, twoFARequired bool, err error) {
	_ = m.ensureIdentityLoaded()
	_ = m.ensureSecurityLoaded()

	tok, mc, tfa, backfillUsers, persistSec, err := m.loginWithSecurityLocked(username, password, totpCode, clientIP, trusted2FACookie, staySignedIn)
	if persistSec != nil {
		if data, mErr := json.MarshalIndent(persistSec, "", "  "); mErr == nil {
			_ = m.WriteVaultFile(securityVaultFile, append(data, '\n'))
		}
	}
	if backfillUsers != nil {
		if data, mErr := json.MarshalIndent(backfillUsers, "", "  "); mErr == nil {
			_ = m.WriteVaultFile(usersVaultFile, append(data, '\n'))
		}
	}
	return tok, mc, tfa, err
}

func (m *Manager) loginWithSecurityLocked(username, password, totpCode, clientIP, trusted2FACookie string, staySignedIn bool) (token string, mustChange bool, twoFARequired bool, backfillUsers *UsersConfig, persistSec *SecurityConfig, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	uname := strings.TrimSpace(username)
	if m.locked {
		return "", false, false, nil, nil, errors.New("system is locked in Stage 1; unlock vault first")
	}

	now := time.Now().UTC()
	secCfg := m.securityConfigLocked()
	if m.isIPBlockedLocked(clientIP, now) {
		m.recordLoginHistoryLocked(uname, clientIP, false, "blocked by Auto Block")
		return "", false, false, nil, nil, ErrIPAutoBlocked
	}
	if m.isAccountBlockedLocked(uname, now) {
		m.recordLoginHistoryLocked(uname, clientIP, false, "account temporarily blocked")
		return "", false, false, nil, nil, ErrAccountAutoBlocked
	}

	user := m.findUserLocked(uname)
	if user == nil || !user.Enabled {
		m.recordLoginHistoryLocked(uname, clientIP, false, "invalid username or password")
		if newlyBlocked, updatedCfg := m.recordFailedIPAttemptLocked(clientIP, now); newlyBlocked {
			return "", false, false, nil, updatedCfg, ErrIPAutoBlocked
		}
		return "", false, false, nil, nil, errors.New("invalid username or password")
	}
	if !installer.VerifyPasswordPBKDF2(password, user.PasswordHash) {
		m.recordLoginHistoryLocked(uname, clientIP, false, "invalid password")
		m.recordFailedAccountAttemptLocked(user.Username, now)
		if newlyBlocked, updatedCfg := m.recordFailedIPAttemptLocked(clientIP, now); newlyBlocked {
			return "", false, false, nil, updatedCfg, ErrIPAutoBlocked
		}
		return "", false, false, nil, nil, errors.New("invalid username or password")
	}
	mustChangeOut := user.MustChangePassword
	if iu := m.findIdentityUserLocked(user.Username); iu != nil {
		if iu.IsDeactivatedAt(now) {
			m.recordLoginHistoryLocked(user.Username, clientIP, false, "account is deactivated")
			return "", false, false, nil, nil, errors.New("account is deactivated")
		}
		if ResolveAppPermission(*iu, m.groupsForUserLocked(iu.Username), AppWebUI) != AppPermAllow {
			m.recordLoginHistoryLocked(user.Username, clientIP, false, "web access denied")
			return "", false, false, nil, nil, errors.New("web access is denied for this user")
		}
		if iu.TwoFAEnabled && iu.TwoFASecret != "" {
			trustedOK := secCfg.General.Allow2FATrustedDevices && m.ValidateTrusted2FAToken(trusted2FACookie, user.Username, trusted2FASecretMaterial(iu))
			if secCfg.Account.EnableAdaptiveMFA && (strings.EqualFold(user.Role, "admin") || slices.Contains(iu.Groups, GroupAdministrators)) {
				// Adaptive MFA still permits trusted browser cookies on matching IP, otherwise prompts for TOTP.
				if !trustedOK {
					trustedOK = false
				}
			}
			if !trustedOK {
				if strings.TrimSpace(totpCode) == "" {
					return "", false, true, nil, nil, errors.New("two-factor authentication code required")
				}
				matchedStep, isReplay, totpOK := VerifyTOTPCodeStep(iu.TwoFASecret, totpCode, now, iu.TwoFALastUsedStep)
				if !totpOK {
					reason := "invalid 2FA code"
					if isReplay {
						reason = "replayed 2FA code"
					}
					m.recordLoginHistoryLocked(user.Username, clientIP, false, reason)
					m.recordFailedAccountAttemptLocked(user.Username, now)
					if newlyBlocked, updatedCfg := m.recordFailedIPAttemptLocked(clientIP, now); newlyBlocked {
						return "", false, false, nil, updatedCfg, ErrIPAutoBlocked
					}
					return "", false, false, nil, nil, errors.New("invalid two-factor authentication code")
				}
				iu.TwoFALastUsedStep = matchedStep
				if m.masterKey != "" || m.vaultWriteHook != nil {
					cp := cloneUsersConfig(m.usersCfg)
					backfillUsers = &cp
				}
			}
		}
		if m.authPolicy.PasswordExpiration.Enabled && iu.PasswordChangedAt != "" {
			if expired := isPasswordExpired(iu.PasswordChangedAt, m.authPolicy.PasswordExpiration.MaxValidDays, now); expired {
				if !m.authPolicy.PasswordExpiration.AllowChangeAfterExpiry {
					m.recordLoginHistoryLocked(user.Username, clientIP, false, "password expired")
					return "", false, false, nil, nil, errors.New("password has expired; contact an administrator")
				}
				mustChangeOut = true
			}
		}
		if iu.NTHash == "" || iu.ShadowHash == "" {
			if iu.NTHash == "" {
				iu.NTHash = ComputeNTHash(password)
			}
			if iu.ShadowHash == "" {
				if sh, shErr := ComputeShadowSHA512(password); shErr == nil {
					iu.ShadowHash = sh
				}
			}
			if m.masterKey != "" {
				cp := cloneUsersConfig(m.usersCfg)
				backfillUsers = &cp
			}
		}
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", false, false, nil, nil, fmt.Errorf("generate session token: %w", err)
	}
	tok := hex.EncodeToString(raw)
	if !secCfg.General.AllowStaySignedIn {
		staySignedIn = false
	}
	ttl := sessionTTL
	if staySignedIn {
		ttl = staySignedInSessTTL
	}
	for oldTok, existing := range m.sessions {
		if !now.Before(existing.ExpiresAt) || (existing.Username == user.Username && existing.ClientIP == clientIP) {
			delete(m.sessions, oldTok)
		}
	}
	m.sessions[tok] = SessionInfo{
		Username:     user.Username,
		ClientIP:     clientIP,
		CreatedAt:    now,
		LastActiveAt: now,
		ExpiresAt:    now.Add(ttl),
		StaySignedIn: staySignedIn,
	}
	if m.failedLoginsByIP != nil && clientIP != "" {
		delete(m.failedLoginsByIP, strings.TrimSpace(clientIP))
	}
	if m.failedAccountLogins != nil {
		delete(m.failedAccountLogins, strings.ToLower(user.Username))
	}
	m.recordLoginHistoryLocked(user.Username, clientIP, true, "signed in")
	return tok, mustChangeOut, false, backfillUsers, nil, nil
}

func (m *Manager) recordLoginHistoryLocked(username, clientIP string, success bool, detail string) {
	if username == "" {
		return
	}
	ip := strings.TrimSpace(clientIP)
	if ip == "" {
		ip = "unknown"
	}
	entry := LoginHistoryEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Username:  username,
		ClientIP:  ip,
		Protocol:  "HTTPS",
		Success:   success,
		Detail:    detail,
	}
	m.loginHistory = append([]LoginHistoryEntry{entry}, m.loginHistory...)
	if len(m.loginHistory) > 100 {
		m.loginHistory = m.loginHistory[:100]
	}
}

// ListUserLoginHistory returns recent authentication events for username (newest first).
func (m *Manager) ListUserLoginHistory(username string) []LoginHistoryEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]LoginHistoryEntry, 0, 16)
	for _, entry := range m.loginHistory {
		if entry.Username == username {
			out = append(out, entry)
		}
	}
	return out
}

// ListUserSessions returns active Web UI sessions belonging to username.
func (m *Manager) ListUserSessions(username, currentToken string) []SessionSummary {
	all := m.ActiveSessions(currentToken)
	out := make([]SessionSummary, 0, len(all))
	for _, s := range all {
		if s.Username == username {
			out = append(out, s)
		}
	}
	return out
}

// VerifyUserPassword verifies whether password matches username's stored PBKDF2 hash.
func (m *Manager) VerifyUserPassword(username, password string) bool {
	m.mu.Lock()
	hook := m.verifyPasswordHook
	if hook != nil {
		m.mu.Unlock()
		return hook(username, password)
	}
	defer m.mu.Unlock()
	if m.locked {
		return false
	}
	user := m.findUserLocked(strings.TrimSpace(username))
	if user == nil || !user.Enabled {
		return false
	}
	return installer.VerifyPasswordPBKDF2(password, user.PasswordHash)
}

func sessionPublicID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:6])
}

// ActiveSessions returns currently valid Stage 2 sessions for monitoring widgets.
func (m *Manager) ActiveSessions(currentToken string) []SessionSummary {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	out := make([]SessionSummary, 0, len(m.sessions))
	for tok, sess := range m.sessions {
		if now.After(sess.ExpiresAt) {
			continue
		}
		ip := sess.ClientIP
		if ip == "" {
			ip = "unknown"
		}
		out = append(out, SessionSummary{
			ID:          sessionPublicID(tok),
			Username:    sess.Username,
			ClientIP:    ip,
			Protocol:    "HTTPS",
			ConnectedAt: sess.CreatedAt.Format(time.RFC3339),
			IsCurrent:   currentToken != "" && tok == currentToken,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ConnectedAt == out[j].ConnectedAt {
			return out[i].ID < out[j].ID
		}
		return out[i].ConnectedAt > out[j].ConnectedAt
	})
	return out
}

// RevokeSessionByID terminates another active session identified by its public ID.
// Non-admin callers may only revoke their own sessions.
func (m *Manager) RevokeSessionByID(sessionID, currentToken string) error {
	return m.RevokeSessionScoped(sessionID, currentToken, "", true)
}

// RevokeSessionScoped terminates an active session, enforcing ownership when allowAnyUser is false.
func (m *Manager) RevokeSessionScoped(sessionID, currentToken, callerUsername string, allowAnyUser bool) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("session ID is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for tok, sess := range m.sessions {
		if sessionPublicID(tok) == sessionID {
			if tok == currentToken {
				return errors.New("cannot disconnect your current session")
			}
			if !allowAnyUser && sess.Username != callerUsername {
				return errors.New("cannot disconnect another user's session")
			}
			delete(m.sessions, tok)
			return nil
		}
	}
	return fmt.Errorf("session %q not found", sessionID)
}

func stopProcessByPIDFile(pidPath string, wait time.Duration) {
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		return
	}
	if syscall.Kill(pid, 0) != nil {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func stopDockerBeforeUnmount() {
	stopProcessByPIDFile("/run/puqnas/docker/dockerd.pid", 12*time.Second)
	if out, err := exec.Command("pidof", "containerd").Output(); err == nil {
		for _, f := range strings.Fields(string(out)) {
			if pid, pErr := strconv.Atoi(f); pErr == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if err := exec.Command("pidof", "containerd").Run(); err != nil {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
}

func stopVMsBeforeUnmount() {
	vmSock := "/run/puqnas/sockets/vm.sock"
	if _, err := os.Stat(vmSock); err != nil {
		return
	}
	client := &http.Client{
		Timeout: 50 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", vmSock)
			},
		},
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/power/shutdown", nil)
	if err == nil {
		if res, derr := client.Do(req); derr == nil {
			_ = res.Body.Close()
		}
	}
	for i := 0; i < 40; i++ {
		if exec.Command("pidof", "qemu-system-x86_64").Run() != nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func prepareCleanShutdown(md0Dir string) {
	ExecuteCleanHostShutdown(md0Dir, "")
}

// TriggerReboot schedules a clean system reboot shortly after sending the HTTP response.
func (m *Manager) TriggerReboot() {
	md0Dir := m.MD0Dir
	go func() {
		time.Sleep(1500 * time.Millisecond)
		ExecuteCleanHostShutdown(md0Dir, "reboot")
	}()
}

// TriggerPoweroff schedules a clean system power-off shortly after sending the HTTP response.
func (m *Manager) TriggerPoweroff() {
	md0Dir := m.MD0Dir
	go func() {
		time.Sleep(1500 * time.Millisecond)
		ExecuteCleanHostShutdown(md0Dir, "poweroff")
	}()
}

// Logout invalidates a session token.
func (m *Manager) Logout(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, token)
}

// ResolveSessionInfo verifies a session token and returns full resolved identity and app permissions.
func (m *Manager) ResolveSessionInfo(token string) ValidatedSession {
	if token == "" {
		m.mu.Lock()
		locked := m.locked
		m.mu.Unlock()
		return ValidatedSession{Locked: locked}
	}
	m.mu.Lock()
	infoHook := m.validateSessionInfoHook
	valHook := m.validateSessionHook
	m.mu.Unlock()

	if infoHook != nil {
		return infoHook(token)
	}
	if valHook != nil {
		user, mustChange, ok := valHook(token)
		if !ok {
			return ValidatedSession{}
		}
		isAdmin := m.IsAdmin(user)
		eff := make(map[string]string, len(SupportedAppIDs))
		var allowed []string
		for _, id := range SupportedAppIDs {
			if isAdmin {
				eff[id] = AppPermAllow
				allowed = append(allowed, id)
			} else {
				eff[id] = AppPermDeny
			}
		}
		return ValidatedSession{
			Authenticated:      true,
			Username:           user,
			Role:               map[bool]string{true: "admin", false: "user"}[isAdmin],
			IsAdmin:            isAdmin,
			EffectiveAppPerms:  eff,
			AllowedApps:        allowed,
			MustChangePassword: mustChange,
		}
	}

	_ = m.ensureIdentityLoaded()
	_ = m.ensureSecurityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.resolveSessionWithIPLocked(token, "")
}

// ResolveSessionInfoWithIP verifies a session token against optional clientIP (for IP checking) and inactivity timeout.
func (m *Manager) ResolveSessionInfoWithIP(token, clientIP string) ValidatedSession {
	if token == "" || m.validateSessionInfoHook != nil || m.validateSessionHook != nil {
		return m.ResolveSessionInfo(token)
	}
	_ = m.ensureIdentityLoaded()
	_ = m.ensureSecurityLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.resolveSessionWithIPLocked(token, clientIP)
}

func (m *Manager) resolveSessionLocked(token string) ValidatedSession {
	return m.resolveSessionWithIPLocked(token, "")
}

func (m *Manager) resolveSessionWithIPLocked(token, clientIP string) ValidatedSession {
	out := ValidatedSession{Locked: m.locked}
	if m.locked || token == "" {
		return out
	}
	now := time.Now().UTC()
	sess, exists := m.sessions[token]
	if !exists || now.After(sess.ExpiresAt) {
		delete(m.sessions, token)
		return out
	}
	secCfg := m.securityConfigLocked()
	if !sess.StaySignedIn && secCfg.General.LogoutTimerMinutes > 0 && !sess.LastActiveAt.IsZero() {
		if now.Sub(sess.LastActiveAt) > time.Duration(secCfg.General.LogoutTimerMinutes)*time.Minute {
			delete(m.sessions, token)
			return out
		}
	}
	if !secCfg.General.SkipIPCheck && clientIP != "" && sess.ClientIP != "" &&
		clientIP != "unix" && sess.ClientIP != "unix" &&
		clientIP != "unknown" && sess.ClientIP != "unknown" &&
		clientIP != sess.ClientIP {
		return out
	}
	sess.LastActiveAt = now
	m.sessions[token] = sess

	return m.buildValidatedSessionForUsernameLocked(sess.Username, now)
}

func (m *Manager) buildValidatedSessionForUsernameLocked(username string, now time.Time) ValidatedSession {
	out := ValidatedSession{Locked: m.locked}
	user := m.findUserLocked(username)
	if user == nil || !user.Enabled {
		return out
	}

	out.Authenticated = true
	out.Username = user.Username
	out.MustChangePassword = user.MustChangePassword
	out.Role = user.Role
	if out.Role == "" {
		out.Role = "user"
	}

	if iu := m.findIdentityUserLocked(user.Username); iu != nil {
		if iu.IsDeactivatedAt(now) {
			return ValidatedSession{Locked: m.locked}
		}
		out.UID = iu.UID
		out.DisallowPasswordChange = iu.DisallowPasswordChange
		out.TwoFASetupRequired = m.is2FAEnforcedForUserLocked(user, iu) && (!iu.TwoFAEnabled || iu.TwoFASecret == "")
		groups := m.groupsForUserLocked(iu.Username)
		out.Groups = slices.Clone(iu.Groups)
		isAdmin := iu.Username == "admin" || strings.EqualFold(iu.Role, "admin") || slices.Contains(iu.Groups, GroupAdministrators)
		if !isAdmin && ResolveAppPermission(*iu, groups, AppWebUI) != AppPermAllow {
			return ValidatedSession{Locked: m.locked}
		}
		if isAdmin {
			out.Role = "admin"
		} else {
			out.Role = "user"
		}
		out.IsAdmin = isAdmin
		eff := make(map[string]string, len(SupportedAppIDs))
		var allowed []string
		for _, appID := range SupportedAppIDs {
			p := ResolveAppPermission(*iu, groups, appID)
			eff[appID] = p
			if p == AppPermAllow {
				allowed = append(allowed, appID)
			}
		}
		dynKeys := make(map[string]bool)
		for k := range iu.AppPerms {
			if validDynamicAppRe.MatchString(k) {
				dynKeys[k] = true
			}
		}
		for _, g := range groups {
			for k := range g.AppPerms {
				if validDynamicAppRe.MatchString(k) {
					dynKeys[k] = true
				}
			}
		}
		for k := range dynKeys {
			p := ResolveAppPermission(*iu, groups, k)
			eff[k] = p
			if p == AppPermAllow {
				allowed = append(allowed, k)
			}
		}
		out.EffectiveAppPerms = eff
		out.AllowedApps = allowed
		return out
	}

	out.TwoFASetupRequired = m.is2FAEnforcedForUserLocked(user, nil)
	isAdmin := strings.EqualFold(user.Role, "admin") || user.Username == "admin"
	out.IsAdmin = isAdmin
	if isAdmin {
		out.Role = "admin"
		out.Groups = []string{GroupAdministrators, GroupUsers}
	} else {
		out.Role = "user"
		out.Groups = []string{GroupUsers}
	}
	eff := make(map[string]string, len(SupportedAppIDs))
	var allowed []string
	defaultAllowed := make(map[string]bool, len(DefaultUserAllowedAppIDs))
	for _, id := range DefaultUserAllowedAppIDs {
		defaultAllowed[id] = true
	}
	for _, appID := range SupportedAppIDs {
		if isAdmin || defaultAllowed[appID] {
			eff[appID] = AppPermAllow
			allowed = append(allowed, appID)
		} else {
			eff[appID] = AppPermDeny
		}
	}
	out.EffectiveAppPerms = eff
	out.AllowedApps = allowed
	return out
}

// ResolvePeerUIDSession maps a local Unix SO_PEERCRED UID to a PUQ-NAS RBAC session.
// UID 0 (root) always receives full administrator privileges; non-root UIDs map to their
// configured PUQ-NAS identity account with full RBAC enforcement.
func (m *Manager) ResolvePeerUIDSession(uid int) ValidatedSession {
	if uid == 0 {
		eff := make(map[string]string, len(SupportedAppIDs))
		for _, appID := range SupportedAppIDs {
			eff[appID] = AppPermAllow
		}
		return ValidatedSession{
			Authenticated:     true,
			Locked:            m.IsLocked(),
			Username:          "root",
			UID:               0,
			Role:              "admin",
			IsAdmin:           true,
			Groups:            []string{GroupAdministrators, GroupUsers},
			EffectiveAppPerms: eff,
			AllowedApps:       slices.Clone(SupportedAppIDs),
		}
	}
	if uid < 0 {
		return ValidatedSession{Locked: m.IsLocked()}
	}
	_ = m.ensureIdentityLoaded()
	_ = m.ensureSecurityLoaded()

	var osUsername string
	if osUsr, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		osUsername = strings.TrimSpace(osUsr.Username)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return ValidatedSession{Locked: true}
	}
	now := time.Now().UTC()
	for _, iu := range m.usersCfg.Users {
		if iu.UID == uid || (iu.UID == 0 && osUsername != "" && strings.EqualFold(iu.Username, osUsername)) {
			return m.buildValidatedSessionForUsernameLocked(iu.Username, now)
		}
	}
	if osUsername != "" {
		return m.buildValidatedSessionForUsernameLocked(osUsername, now)
	}
	return ValidatedSession{Locked: m.locked}
}

// ValidateSession verifies a session token and returns user metadata.
func (m *Manager) ValidateSession(token string) (username string, mustChange bool, ok bool) {
	if token == "" {
		return "", false, false
	}
	m.mu.Lock()
	hook := m.validateSessionHook
	infoHook := m.validateSessionInfoHook
	m.mu.Unlock()
	if hook != nil {
		return hook(token)
	}
	if infoHook != nil {
		vs := infoHook(token)
		return vs.Username, vs.MustChangePassword, vs.Authenticated
	}

	vs := m.ResolveSessionInfo(token)
	return vs.Username, vs.MustChangePassword, vs.Authenticated
}

// RotateSessionAndRevokeOthers replaces oldToken with a fresh token for username and
// invalidates all other active sessions of username.
func (m *Manager) RotateSessionAndRevokeOthers(username, oldToken, fallbackClientIP string) (newToken string, staySignedIn bool, revokedOther int, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", false, 0, fmt.Errorf("generate session token: %w", err)
	}
	newToken = hex.EncodeToString(raw)

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return "", false, 0, errors.New("system is locked")
	}
	now := time.Now().UTC()
	secCfg := m.securityConfigLocked()
	clientIP := fallbackClientIP
	if oldSess, ok := m.sessions[oldToken]; ok {
		if oldSess.ClientIP != "" {
			clientIP = oldSess.ClientIP
		}
		staySignedIn = oldSess.StaySignedIn && secCfg.General.AllowStaySignedIn
	}
	for tok, sess := range m.sessions {
		if sess.Username == username {
			if tok != oldToken {
				revokedOther++
			}
			delete(m.sessions, tok)
		}
	}
	ttl := sessionTTL
	if staySignedIn {
		ttl = staySignedInSessTTL
	}
	m.sessions[newToken] = SessionInfo{
		Username:     username,
		ClientIP:     clientIP,
		CreatedAt:    now,
		LastActiveAt: now,
		ExpiresAt:    now.Add(ttl),
		StaySignedIn: staySignedIn,
	}
	return newToken, staySignedIn, revokedOther, nil
}

// ChangePassword enforces password policy and atomically persists the new PBKDF2 hash inside vault.luks.
func (m *Manager) ChangePassword(username, currentPass, newPass string) error {
	return m.ChangePasswordWithTOTP(username, currentPass, newPass, "")
}

// ChangePasswordWithTOTP enforces password policy, verifies 2FA TOTP when enabled,
// invalidates prior trusted-device cookies, and persists the updated credentials inside vault.luks.
func (m *Manager) ChangePasswordWithTOTP(username, currentPass, newPass, totpCode string) error {
	if len(newPass) < 8 {
		return errors.New("new password must be at least 8 characters long")
	}
	if newPass == "puq-nas" {
		return errors.New("new password cannot be the default 'puq-nas' password")
	}

	_ = m.ensureIdentityLoaded()

	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	user := m.findUserLocked(username)
	if user == nil {
		m.mu.Unlock()
		return errors.New("user not found")
	}
	if !installer.VerifyPasswordPBKDF2(currentPass, user.PasswordHash) {
		m.mu.Unlock()
		return errors.New("current password is incorrect")
	}
	iu := m.findIdentityUserLocked(username)
	if iu != nil && iu.DisallowPasswordChange {
		m.mu.Unlock()
		return errors.New("account policy prohibits changing your own password")
	}
	if iu != nil {
		if err := ValidatePasswordAgainstPolicy(m.authPolicy, iu.Username, iu.Description, newPass, iu.PasswordHistory); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	var usedStep int64
	if iu != nil && iu.TwoFAEnabled && iu.TwoFASecret != "" {
		if strings.TrimSpace(totpCode) == "" {
			m.mu.Unlock()
			return errors.New("two-factor authentication code is required")
		}
		matchedStep, _, ok := VerifyTOTPCodeStep(iu.TwoFASecret, totpCode, time.Now().UTC(), iu.TwoFALastUsedStep)
		if !ok {
			m.mu.Unlock()
			return errors.New("invalid two-factor authentication code")
		}
		usedStep = matchedStep
	}
	md0Dir := m.MD0Dir
	vaultDir := m.VaultMountDir
	key := m.masterKey
	updatedAuth := cloneAuthConfig(m.authCfg)
	m.mu.Unlock()

	newHash, err := installer.HashPasswordPBKDF2(newPass)
	if err != nil {
		return err
	}
	newNT := ComputeNTHash(newPass)
	newShadow, err := ComputeShadowSHA512(newPass)
	if err != nil {
		return err
	}
	for i := range updatedAuth.Users {
		if updatedAuth.Users[i].Username == username {
			updatedAuth.Users[i].PasswordHash = newHash
			updatedAuth.Users[i].MustChangePassword = false
			break
		}
	}

	authRaw, err := json.MarshalIndent(updatedAuth, "", "  ")
	if err != nil {
		return err
	}
	authRaw = append(authRaw, '\n')

	m.mu.Lock()
	hasWriteHook := m.vaultWriteHook != nil
	m.mu.Unlock()

	if hasWriteHook || key != "" {
		if err := m.WriteVaultFile("auth.json", authRaw); err != nil {
			return err
		}
	} else {
		if err := writeAuthToVault(md0Dir, vaultDir, key, updatedAuth); err != nil {
			return err
		}
	}

	m.mu.Lock()
	m.authCfg = updatedAuth
	if iuLocked := m.findIdentityUserLocked(username); iuLocked != nil {
		iuLocked.PasswordHash = newHash
		iuLocked.NTHash = newNT
		iuLocked.ShadowHash = newShadow
		iuLocked.MustChangePassword = false
		iuLocked.PasswordChangedAt = time.Now().UTC().Format(time.RFC3339)
		iuLocked.PasswordHistory = appendPasswordHistory(iuLocked.PasswordHistory, newHash, maxPasswordHistoryKeep)
		iuLocked.Trusted2FAGen++
		if usedStep > 0 {
			iuLocked.TwoFALastUsedStep = usedStep
		} else {
			iuLocked.TwoFALastUsedStep = 0
		}
	}
	usersCopy := cloneUsersConfig(m.usersCfg)
	m.mu.Unlock()
	if key != "" || hasWriteHook {
		if data, mErr := json.MarshalIndent(usersCopy, "", "  "); mErr == nil {
			_ = m.WriteVaultFile(usersVaultFile, append(data, '\n'))
		}
	}
	return nil
}

// StageAndApplyABUpdate verifies an uploaded .puqos bundle, extracts it into the inactive A/B slot,
// and sets boot.state to trial-boot that slot on next reboot.
func (m *Manager) StageAndApplyABUpdate(r io.Reader, origFilename string) (*bundle.InspectResult, error) {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return nil, errors.New("system is locked")
	}
	md0Dir := m.MD0Dir
	updateDir := m.UpdateDir
	bootVer := m.bootVersion
	curBootState := m.bootState
	m.mu.Unlock()

	if err := os.MkdirAll(updateDir, 0o700); err != nil {
		return nil, err
	}
	tmpPath := filepath.Join(updateDir, "update.puqos")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, installer.MaxBundleBytes+1))
	closeErr := f.Close()
	defer os.Remove(tmpPath)

	if copyErr != nil {
		return nil, fmt.Errorf("save update bundle: %w", copyErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if n > installer.MaxBundleBytes {
		return nil, errors.New("update bundle exceeds maximum allowed size")
	}

	inspected, err := bundle.InspectAndVerify(tmpPath, bootVer)
	if err != nil {
		return nil, fmt.Errorf("verify update bundle: %w", err)
	}
	if origFilename != "" {
		inspected.BundleName = filepath.Base(origFilename)
	}
	if inspected.Compatibility == bundle.CompatIncompatible {
		return nil, errors.New(inspected.CompatMessage)
	}

	targetSlot := boot.InactiveSlot(curBootState.ActiveSlot)
	targetDir := filepath.Join(md0Dir, targetSlot)
	newBootState := boot.StagePendingSlot(curBootState, targetSlot, inspected.Manifest.OSVersion, inspected.Manifest.MinBootVersion)

	if err := withMD0RW(md0Dir, func() error {
		if err := os.RemoveAll(targetDir); err != nil {
			return fmt.Errorf("clean %s: %w", targetSlot, err)
		}
		if err := bundle.ExtractToSlot(tmpPath, targetDir); err != nil {
			return fmt.Errorf("extract to %s: %w", targetSlot, err)
		}
		if err := boot.AtomicWriteBootState(md0Dir, newBootState); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.bootState = newBootState
	m.mu.Unlock()
	return inspected, nil
}

// ClearPendingUpdate removes a staged update from the inactive A/B slot and clears pending_slot in boot.state.
func (m *Manager) ClearPendingUpdate() error {
	m.mu.Lock()
	if m.locked {
		m.mu.Unlock()
		return errors.New("system is locked")
	}
	md0Dir := m.MD0Dir
	curBootState := m.bootState
	runningSlot := m.runningSlot
	pendingSlot := curBootState.PendingSlot
	m.mu.Unlock()

	if pendingSlot != "slot-a" && pendingSlot != "slot-b" {
		return errors.New("no pending A/B update to clear")
	}
	if pendingSlot == runningSlot {
		return fmt.Errorf("cannot clear active running slot %s", pendingSlot)
	}

	targetDir := filepath.Join(md0Dir, pendingSlot)
	newBootState := boot.ClearPendingSlot(curBootState)
	if err := withMD0RW(md0Dir, func() error {
		if err := os.RemoveAll(targetDir); err != nil {
			return fmt.Errorf("clean %s: %w", pendingSlot, err)
		}
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return fmt.Errorf("recreate %s: %w", pendingSlot, err)
		}
		return boot.AtomicWriteBootState(md0Dir, newBootState)
	}); err != nil {
		return err
	}

	m.mu.Lock()
	m.bootState = newBootState
	m.mu.Unlock()
	return nil
}

// ResetAdminPasswordInVault unlocks vault.luks with the master passphrase and resets `admin` to `puq-nas`.
func ResetAdminPasswordInVault(md0Dir, vaultDir, passphrase string) error {
	passphrase = strings.TrimSpace(passphrase)
	if passphrase == "" {
		return errors.New("master encryption passphrase is required")
	}
	if md0Dir == "" {
		md0Dir = "/mnt/md0"
	}
	if vaultDir == "" {
		vaultDir = "/mnt/vault"
	}

	authCfg, err := readAuthFromVaultRO(md0Dir, vaultDir, passphrase)
	if err != nil {
		return err
	}

	defaultHash, err := installer.HashPasswordPBKDF2("puq-nas")
	if err != nil {
		return err
	}

	found := false
	for i := range authCfg.Users {
		if authCfg.Users[i].Username == "admin" {
			authCfg.Users[i].PasswordHash = defaultHash
			authCfg.Users[i].MustChangePassword = true
			authCfg.Users[i].Enabled = true
			found = true
			break
		}
	}
	if !found {
		authCfg.Users = append(authCfg.Users, UserRecord{
			Username:           "admin",
			Role:               "admin",
			PasswordHash:       defaultHash,
			MustChangePassword: true,
			Enabled:            true,
		})
	}

	return writeAuthToVault(md0Dir, vaultDir, passphrase, authCfg)
}

func (m *Manager) findUserLocked(username string) *UserRecord {
	for i := range m.authCfg.Users {
		if m.authCfg.Users[i].Username == username {
			return &m.authCfg.Users[i]
		}
	}
	return nil
}

func cloneAuthConfig(in AuthConfig) AuthConfig {
	out := AuthConfig{Users: make([]UserRecord, len(in.Users))}
	copy(out.Users, in.Users)
	return out
}

var (
	md0WriteMu       sync.Mutex
	md0TransientRW   atomic.Int32
	md0RemountFailed atomic.Bool
)

func effectiveMD0ReadOnly(md0Dir string) bool {
	if isMountReadOnly("/proc/mounts", md0Dir) {
		return true
	}
	return md0TransientRW.Load() > 0 && !md0RemountFailed.Load()
}

func withMD0RW(md0Dir string, fn func() error) error {
	md0WriteMu.Lock()
	defer md0WriteMu.Unlock()

	wasRO := isMountReadOnly("/proc/mounts", md0Dir)
	if wasRO {
		md0TransientRW.Add(1)
		_ = runSimple("", nil, "mdadm", "--readwrite", "/dev/md0")
		if err := runSimple("", nil, "mount", "-o", "remount,rw", md0Dir); err != nil {
			md0TransientRW.Add(-1)
			return fmt.Errorf("remount %s rw: %w", md0Dir, err)
		}
		defer func() {
			var roErr error
			for i := 0; i < 15; i++ {
				_ = syncFilesystemPath(md0Dir)
				roErr = runSimple("", nil, "mount", "-o", "remount,ro", md0Dir)
				if roErr == nil {
					break
				}
				if i == 4 {
					noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
					cleanupStaleVaultAttachments(filepath.Join(md0Dir, "vault.luks"), "/mnt/vault", noUdevEnv)
				}
				time.Sleep(100 * time.Millisecond)
			}
			md0RemountFailed.Store(roErr != nil)
			md0TransientRW.Add(-1)
			if roErr != nil {
				log.Printf("WARNING: failed to remount %s read-only after write: %v", md0Dir, roErr)
			}
		}()
	}
	err := fn()
	_ = syncFilesystemPath(md0Dir)
	return err
}

func readAuthFromVaultRO(md0Dir, vaultDir, passphrase string) (AuthConfig, error) {
	data, err := readVaultBytesRO(md0Dir, vaultDir, passphrase, "auth.json")
	if err != nil {
		return AuthConfig{}, err
	}
	var cfg AuthConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return AuthConfig{}, fmt.Errorf("parse config-enc/auth.json: %w", err)
	}
	return cfg, nil
}

func writeAuthToVault(md0Dir, vaultDir, passphrase string, cfg AuthConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeVaultBytes(md0Dir, vaultDir, passphrase, "auth.json", data)
}

func readAllVaultFilesFromDir(configEncDir string) (map[string][]byte, error) {
	out := make(map[string][]byte)
	info, err := os.Stat(configEncDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return out, nil
	}
	err = filepath.WalkDir(configEncDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".tmp") || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(configEncDir, path)
		if err != nil {
			return err
		}
		cleanRel, err := sanitizeVaultRelPath(rel)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[cleanRel] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func cleanupStaleVaultAttachments(vaultImg, vaultDir string, noUdevEnv []string) {
	if vaultDir != "" {
		for i := 0; i < 10; i++ {
			if !isMountPresent("/proc/mounts", vaultDir) {
				break
			}
			_ = syncFilesystemPath(vaultDir)
			if runSimple("", nil, "umount", vaultDir) == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if isMountPresent("/proc/mounts", vaultDir) {
			_ = runSimple("", nil, "umount", "-l", vaultDir)
		}
	}

	if _, err := os.Stat("/dev/mapper/puq_vault"); err == nil {
		for i := 0; i < 15; i++ {
			if err := runSimple("", noUdevEnv, "cryptsetup", "close", "puq_vault"); err == nil {
				break
			}
			if _, statErr := os.Stat("/dev/mapper/puq_vault"); os.IsNotExist(statErr) {
				break
			}
			if i >= 10 {
				_ = runSimple("", noUdevEnv, "dmsetup", "remove", "--retry", "puq_vault")
			}
			time.Sleep(80 * time.Millisecond)
		}
	}

	cleanVaultImg := filepath.Clean(vaultImg)
	if cleanVaultImg == "" || cleanVaultImg == "." {
		return
	}
	if entries, err := os.ReadDir("/sys/block"); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if !strings.HasPrefix(name, "loop") {
				continue
			}
			raw, rerr := os.ReadFile(filepath.Join("/sys/block", name, "loop/backing_file"))
			if rerr != nil {
				continue
			}
			bf := filepath.Clean(strings.TrimSpace(string(raw)))
			if bf == cleanVaultImg {
				_ = runSimple("", nil, "losetup", "-d", "/dev/"+name)
			}
		}
	}
}

func teardownVaultMount(loopDev, vaultDir string, rw bool, noUdevEnv []string) {
	if vaultDir != "" {
		for i := 0; i < 15; i++ {
			if rw {
				_ = syncFilesystemPath(vaultDir)
			}
			if err := runSimple("", nil, "umount", vaultDir); err == nil || !isMountPresent("/proc/mounts", vaultDir) {
				break
			}
			time.Sleep(80 * time.Millisecond)
		}
		if isMountPresent("/proc/mounts", vaultDir) {
			_ = runSimple("", nil, "umount", "-l", vaultDir)
		}
	}

	for i := 0; i < 20; i++ {
		if _, err := os.Stat("/dev/mapper/puq_vault"); os.IsNotExist(err) {
			break
		}
		if err := runSimple("", noUdevEnv, "cryptsetup", "close", "puq_vault"); err == nil {
			break
		}
		if i >= 14 {
			_ = runSimple("", noUdevEnv, "dmsetup", "remove", "--retry", "puq_vault")
		}
		time.Sleep(80 * time.Millisecond)
	}

	if loopDev != "" {
		loopBase := filepath.Base(loopDev)
		bfPath := filepath.Join("/sys/block", loopBase, "loop/backing_file")
		for i := 0; i < 10; i++ {
			_ = runSimple("", nil, "losetup", "-d", loopDev)
			if _, err := os.Stat(bfPath); os.IsNotExist(err) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func isMountPresent(mountsPath, targetMount string) bool {
	data, err := os.ReadFile(mountsPath)
	if err != nil {
		return false
	}
	cleanTarget := filepath.Clean(targetMount)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && filepath.Clean(fields[1]) == cleanTarget {
			return true
		}
	}
	return false
}

func readAllVaultFilesRO(md0Dir, vaultDir, passphrase string) (map[string][]byte, error) {
	vaultOpMu.Lock()
	defer vaultOpMu.Unlock()

	vaultImg := filepath.Join(md0Dir, "vault.luks")
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	cleanupStaleVaultAttachments(vaultImg, vaultDir, noUdevEnv)

	loopDev, err := runCmdOutput("losetup", "-f", "--show", "-r", vaultImg)
	if err != nil {
		return nil, fmt.Errorf("attach vault loop: %w", err)
	}
	loopDev = strings.TrimSpace(loopDev)

	if err := runSimple(passphrase, noUdevEnv, "cryptsetup",
		"open", "--readonly", "--type", "luks2", "--key-file=-", loopDev, "puq_vault",
	); err != nil {
		teardownVaultMount(loopDev, "", false, noUdevEnv)
		log.Printf("vault readAll open error: %v", err)
		return nil, errors.New("invalid LUKS2 master key or damaged vault")
	}

	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		teardownVaultMount(loopDev, "", false, noUdevEnv)
		return nil, err
	}
	if err := runSimple("", nil, "mount", "-o", "ro", "-t", "ext4", "/dev/mapper/puq_vault", vaultDir); err != nil {
		teardownVaultMount(loopDev, "", false, noUdevEnv)
		return nil, fmt.Errorf("mount vault ro: %w", err)
	}
	defer teardownVaultMount(loopDev, vaultDir, false, noUdevEnv)

	return readAllVaultFilesFromDir(filepath.Join(vaultDir, "config-enc"))
}

func readVaultBytesRO(md0Dir, vaultDir, passphrase, relPath string) ([]byte, error) {
	vaultOpMu.Lock()
	defer vaultOpMu.Unlock()

	vaultImg := filepath.Join(md0Dir, "vault.luks")
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	cleanupStaleVaultAttachments(vaultImg, vaultDir, noUdevEnv)

	loopDev, err := runCmdOutput("losetup", "-f", "--show", "-r", vaultImg)
	if err != nil {
		return nil, fmt.Errorf("attach vault loop: %w", err)
	}
	loopDev = strings.TrimSpace(loopDev)

	if err := runSimple(passphrase, noUdevEnv, "cryptsetup",
		"open", "--readonly", "--type", "luks2", "--key-file=-", loopDev, "puq_vault",
	); err != nil {
		teardownVaultMount(loopDev, "", false, noUdevEnv)
		log.Printf("vault readBytes open error: %v", err)
		return nil, errors.New("invalid LUKS2 master key or damaged vault")
	}

	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		teardownVaultMount(loopDev, "", false, noUdevEnv)
		return nil, err
	}
	if err := runSimple("", nil, "mount", "-o", "ro", "-t", "ext4", "/dev/mapper/puq_vault", vaultDir); err != nil {
		teardownVaultMount(loopDev, "", false, noUdevEnv)
		return nil, fmt.Errorf("mount vault ro: %w", err)
	}
	defer teardownVaultMount(loopDev, vaultDir, false, noUdevEnv)

	data, err := os.ReadFile(filepath.Join(vaultDir, "config-enc", relPath))
	if err != nil {
		return nil, fmt.Errorf("read config-enc/%s: %w", relPath, err)
	}
	return data, nil
}

func writeVaultBytes(md0Dir, vaultDir, passphrase, relPath string, data []byte) error {
	return writeVaultFilesBatch(md0Dir, vaultDir, passphrase, map[string][]byte{relPath: data})
}

func writeVaultFilesBatch(md0Dir, vaultDir, passphrase string, files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}
	vaultOpMu.Lock()
	defer vaultOpMu.Unlock()

	return withMD0RW(md0Dir, func() error {
		vaultImg := filepath.Join(md0Dir, "vault.luks")
		noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
		cleanupStaleVaultAttachments(vaultImg, vaultDir, noUdevEnv)

		loopDev, err := runCmdOutput("losetup", "-f", "--show", vaultImg)
		if err != nil {
			return fmt.Errorf("attach vault loop rw: %w", err)
		}
		loopDev = strings.TrimSpace(loopDev)

		if err := runSimple(passphrase, noUdevEnv, "cryptsetup",
			"open", "--type", "luks2", "--key-file=-", loopDev, "puq_vault",
		); err != nil {
			teardownVaultMount(loopDev, "", false, noUdevEnv)
			log.Printf("vault write open error: %v", err)
			return errors.New("failed to unlock vault for writing")
		}

		if err := os.MkdirAll(vaultDir, 0o700); err != nil {
			teardownVaultMount(loopDev, "", false, noUdevEnv)
			return err
		}
		if err := runSimple("", nil, "mount", "-t", "ext4", "/dev/mapper/puq_vault", vaultDir); err != nil {
			teardownVaultMount(loopDev, "", false, noUdevEnv)
			return fmt.Errorf("mount vault rw: %w", err)
		}
		defer teardownVaultMount(loopDev, vaultDir, true, noUdevEnv)

		for relPath, data := range files {
			targetPath := filepath.Join(vaultDir, "config-enc", relPath)
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
				return err
			}
			tmpPath := targetPath + ".tmp"
			f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			if _, err := f.Write(data); err != nil {
				f.Close()
				_ = os.Remove(tmpPath)
				return err
			}
			if err := f.Sync(); err != nil {
				f.Close()
				_ = os.Remove(tmpPath)
				return err
			}
			if err := f.Close(); err != nil {
				_ = os.Remove(tmpPath)
				return err
			}
			if err := os.Rename(tmpPath, targetPath); err != nil {
				return err
			}
			_ = fsyncDir(filepath.Dir(targetPath))
		}
		return nil
	})
}

func isMD1ActiveInMDStat() bool {
	raw, err := os.ReadFile("/proc/mdstat")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && strings.TrimSuffix(fields[0], ":") == "md1" {
			return !strings.EqualFold(fields[2], "inactive")
		}
	}
	return false
}

func activateEncryptedSwap() bool {
	if isSwapActive("/proc/swaps") {
		go healSystemSwapMirror(nil)
		return true
	}
	var staleParts []string
	if _, err := os.Stat("/dev/md1"); err != nil || !isMD1ActiveInMDStat() {
		preflight := system.CollectPreflight()
		swapUUID := boot.DiscoverSwapUUID(preflight.Disks, boot.ExaminePartition)
		if swapUUID == "" {
			log.Printf("swap activation skipped: no md1/puqnas:swap UUID discovered")
			return false
		}
		var err error
		staleParts, err = boot.AssembleSystemMD("/dev/md1", 2, swapUUID, false, preflight.Disks)
		if err != nil {
			log.Printf("swap activation failed: AssembleSystemMD /dev/md1: %v", err)
			return false
		}
	}

	swapKey := make([]byte, 64)
	if _, err := rand.Read(swapKey); err != nil {
		log.Printf("swap activation failed: rand.Read: %v", err)
		return false
	}
	defer func() {
		for i := range swapKey {
			swapKey[i] = 0
		}
	}()

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	_ = runSimple("", noUdevEnv, "cryptsetup", "close", "puq_swap")

	cmd := exec.Command("cryptsetup",
		"open", "--type", "plain", "--cipher", "aes-xts-plain64",
		"--key-size", "512", "--hash", "plain", "--keyfile-size", "64",
		"--key-file=-", "/dev/md1", "puq_swap",
	)
	cmd.Env = noUdevEnv
	cmd.Stdin = bytes.NewReader(swapKey)
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("swap activation failed: cryptsetup open puq_swap: %v (%s)",
			err, strings.TrimSpace(string(out)))
		return false
	}

	if err := runSimple("", nil, "mkswap", "/dev/mapper/puq_swap"); err != nil {
		log.Printf("swap activation failed: mkswap: %v", err)
		return false
	}
	if err := runSimple("", nil, "swapon", "/dev/mapper/puq_swap"); err != nil {
		log.Printf("swap activation failed: swapon: %v", err)
		return false
	}
	go healSystemSwapMirror(staleParts)
	return true
}

func healSystemSwapMirror(staleParts []string) {
	if _, err := os.Stat("/dev/md1"); err != nil {
		return
	}
	_ = runSimple("", nil, "mdadm", "--readwrite", "/dev/md1")
	_ = runSimple("", nil, "mdadm", "--grow", "/dev/md1", "--bitmap=internal")

	sysInfo := system.CollectSystemInfo()
	md0Members := make(map[string]bool)
	md1Members := make(map[string]bool)
	for _, arr := range sysInfo.Arrays {
		switch arr.Name {
		case "md0":
			for _, m := range arr.Members {
				if idx := strings.Index(m, "["); idx > 0 {
					md0Members[m[:idx]] = true
				}
			}
		case "md1":
			for _, m := range arr.Members {
				if idx := strings.Index(m, "["); idx > 0 {
					if !strings.Contains(m, "(F)") {
						md1Members[m[:idx]] = true
					}
				}
			}
		}
	}

	candidates := make(map[string]bool)
	for _, p := range staleParts {
		if strings.TrimSpace(p) != "" {
			candidates[p] = true
		}
	}
	for _, d := range sysInfo.Disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		p1 := boot.PartitionPath(d.DevPath, 1)
		p2 := boot.PartitionPath(d.DevPath, 2)
		if !md0Members[filepath.Base(p1)] || md1Members[filepath.Base(p2)] {
			continue
		}
		if _, err := os.Stat(p2); err == nil {
			candidates[p2] = true
		}
	}
	if len(candidates) == 0 {
		return
	}

	_ = runSimple("", nil, "mdadm", "/dev/md1", "--fail", "detached")
	_ = runSimple("", nil, "mdadm", "/dev/md1", "--remove", "detached")
	for p2 := range candidates {
		if err := runSimple("", nil, "mdadm", "--manage", "/dev/md1", "--re-add", p2); err == nil {
			log.Printf("swap mirror md1 re-added %s", p2)
			continue
		}
		_ = runSimple("", nil, "mdadm", "--zero-superblock", "--force", p2)
		if err := runSimple("", nil, "mdadm", "--manage", "/dev/md1", "--add", p2); err != nil {
			log.Printf("swap mirror md1 failed to add %s: %v", p2, err)
		} else {
			log.Printf("swap mirror md1 added %s", p2)
		}
	}
}

func isMountReadOnly(mountsPath, targetMount string) bool {
	data, err := os.ReadFile(mountsPath)
	if err != nil {
		return false
	}
	cleanTarget := filepath.Clean(targetMount)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && filepath.Clean(fields[1]) == cleanTarget {
			opts := "," + fields[3] + ","
			return strings.Contains(opts, ",ro,")
		}
	}
	return false
}

func isSwapActive(swapsPath string) bool {
	data, err := os.ReadFile(swapsPath)
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return len(lines) > 1
}

func readCmdlineParam(key string) string {
	data, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return ""
	}
	prefix := key + "="
	for _, field := range strings.Fields(string(data)) {
		if strings.HasPrefix(field, prefix) {
			return strings.TrimPrefix(field, prefix)
		}
	}
	return ""
}

func runSimple(stdinText string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func runCmdOutput(name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}
