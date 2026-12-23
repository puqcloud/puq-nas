// SPDX-License-Identifier: GPL-3.0-or-later

package update

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	vaultStateFile = "online-updates.json"
	PolicyNotice   = "Automatic OS updates are intentionally disabled. Updates are always reviewed and triggered manually by the administrator."
)

// VaultStore abstracts encrypted vault persistence.
type VaultStore interface {
	ReadVaultFile(relPath string) ([]byte, error)
	WriteVaultFile(relPath string, data []byte) error
}

// VersionSnapshot describes currently running OS and Boot USB versions.
type VersionSnapshot struct {
	OSVersion      string
	BootVersion    string
	RunningSlot    string
	PendingSlot    string
	PendingVersion string
}

// Config holds persisted online update check preferences.
type Config struct {
	Enabled        bool   `json:"enabled"`
	Channel        string `json:"channel"` // "stable" | "beta"
	ManifestURL    string `json:"manifest_url"`
	CheckStartTime string `json:"check_start_time"`
	CheckOffsetSec int    `json:"check_offset_sec"`
}

// Status is the full UI/API view of online update state.
type Status struct {
	PolicyNotice           string            `json:"policy_notice"`
	Config                 Config            `json:"config"`
	CurrentOSVersion       string            `json:"current_os_version"`
	CurrentBootVersion     string            `json:"current_boot_version"`
	RunningSlot            string            `json:"running_slot"`
	PendingSlot            string            `json:"pending_slot,omitempty"`
	PendingVersion         string            `json:"pending_version,omitempty"`
	LastCheckedAt          string            `json:"last_checked_at,omitempty"`
	NextCheckAt            string            `json:"next_check_at,omitempty"`
	LastError              string            `json:"last_error,omitempty"`
	ETag                   string            `json:"etag,omitempty"`
	Latest                 *Manifest         `json:"latest,omitempty"`
	UpdateAvailable        bool              `json:"update_available"`
	BootUSBUpdateAvailable bool              `json:"boot_usb_update_available"`
	SignatureVerified      bool              `json:"signature_verified"`
	LastNotifiedVersion    string            `json:"last_notified_version,omitempty"`
	Download               *DownloadProgress `json:"download,omitempty"`
}

type persistedState struct {
	Config              Config    `json:"config"`
	LastCheckedAt       string    `json:"last_checked_at,omitempty"`
	LastError           string    `json:"last_error,omitempty"`
	ETag                string    `json:"etag,omitempty"`
	Latest              *Manifest `json:"latest,omitempty"`
	SignatureVerified   bool      `json:"signature_verified"`
	LastNotifiedVersion string    `json:"last_notified_version,omitempty"`
}

// ManagerOptions configures the online update manager.
type ManagerOptions struct {
	Vault             VaultStore
	HTTPClient        *http.Client
	PublicKeyHex      string
	NodeIDFn          func() string
	CurrentVersionsFn func() VersionSnapshot
	ResolveTempDirFn  func() string
	StageOSBundleFn   func(bundlePath, origFilename string) error
	FlashBootUSBFn    func(imgPath string) (string, error)
	OnNotifyFn        func(version, title, message, details string)
	OnEventFn         func(payload any)
	NowFn             func() time.Time
}

// Manager coordinates manual-only GitHub Release checks, notifications, and downloads.
type Manager struct {
	mu      sync.Mutex
	opts    ManagerOptions
	state   persistedState
	dl      *DownloadProgress
	dlCancel context.CancelFunc
	loaded  bool
}

// NewManager creates an online update Manager.
func NewManager(opts ManagerOptions) *Manager {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 30 * time.Minute}
	}
	if opts.NowFn == nil {
		opts.NowFn = time.Now
	}
	m := &Manager{opts: opts}
	m.initDefaultsLocked()
	return m
}

func (m *Manager) initDefaultsLocked() {
	nodeID := ""
	if m.opts.NodeIDFn != nil {
		nodeID = m.opts.NodeIDFn()
	}
	startTime, _, offsetSec := ComputeCheckSchedule(nodeID)
	m.state.Config = Config{
		Enabled:        true,
		Channel:        "stable",
		ManifestURL:    DefaultManifestURL,
		CheckStartTime: startTime,
		CheckOffsetSec: offsetSec,
	}
}

// LoadFromVault loads persisted update metadata after Stage 2 vault unlock.
func (m *Manager) LoadFromVault() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadLocked()
}

func (m *Manager) loadLocked() error {
	if m.loaded {
		return nil
	}
	m.initDefaultsLocked()
	if m.opts.Vault == nil {
		m.loaded = true
		return nil
	}
	raw, err := m.opts.Vault.ReadVaultFile(vaultStateFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.loaded = true
			return m.saveLocked()
		}
		return err
	}
	var loaded persistedState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return fmt.Errorf("parse %s: %w", vaultStateFile, err)
	}
	if loaded.Config.Channel == "" {
		loaded.Config.Channel = "stable"
	}
	if loaded.Config.ManifestURL == "" {
		loaded.Config.ManifestURL = DefaultManifestURL
	}
	if loaded.Config.CheckStartTime == "" {
		loaded.Config.CheckStartTime = m.state.Config.CheckStartTime
		loaded.Config.CheckOffsetSec = m.state.Config.CheckOffsetSec
	}
	m.state = loaded
	m.loaded = true
	return nil
}

func (m *Manager) saveLocked() error {
	if m.opts.Vault == nil {
		return nil
	}
	raw, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	return m.opts.Vault.WriteVaultFile(vaultStateFile, raw)
}

// Status returns a snapshot of the online update state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.loadLocked()
	return m.buildStatusLocked()
}

func (m *Manager) buildStatusLocked() Status {
	var vers VersionSnapshot
	if m.opts.CurrentVersionsFn != nil {
		vers = m.opts.CurrentVersionsFn()
	}
	var latestCopy *Manifest
	updateAvail := false
	bootAvail := false
	if m.state.Latest != nil {
		cp := *m.state.Latest
		latestCopy = &cp
		if vers.OSVersion != "" && CompareSemVer(cp.Version, vers.OSVersion) > 0 {
			updateAvail = true
		}
		if cp.BootUSB != nil && cp.BootUSB.Version != "" && vers.BootVersion != "" &&
			CompareSemVer(cp.BootUSB.Version, vers.BootVersion) > 0 {
			bootAvail = true
		}
	}
	var dlCopy *DownloadProgress
	if m.dl != nil {
		cp := *m.dl
		dlCopy = &cp
	}
	nextCheck := ""
	if m.state.Config.Enabled && m.state.Config.CheckStartTime != "" {
		nextCheck = computeNextCheckISO(m.opts.NowFn(), m.state.Config.CheckStartTime, m.state.Config.CheckOffsetSec)
	}
	return Status{
		PolicyNotice:           PolicyNotice,
		Config:                 m.state.Config,
		CurrentOSVersion:       vers.OSVersion,
		CurrentBootVersion:     vers.BootVersion,
		RunningSlot:            vers.RunningSlot,
		PendingSlot:            vers.PendingSlot,
		PendingVersion:         vers.PendingVersion,
		LastCheckedAt:          m.state.LastCheckedAt,
		NextCheckAt:            nextCheck,
		LastError:              m.state.LastError,
		ETag:                   m.state.ETag,
		Latest:                 latestCopy,
		UpdateAvailable:        updateAvail,
		BootUSBUpdateAvailable: bootAvail,
		SignatureVerified:      m.state.SignatureVerified,
		LastNotifiedVersion:    m.state.LastNotifiedVersion,
		Download:               dlCopy,
	}
}

func computeNextCheckISO(now time.Time, startTime string, offsetSec int) string {
	parts := strings.Split(startTime, ":")
	if len(parts) != 2 {
		return ""
	}
	var hh, mm int
	if _, err := fmt.Sscanf(startTime, "%d:%d", &hh, &mm); err != nil {
		return ""
	}
	nowUTC := now.UTC()
	base := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), hh, mm, offsetSec, 0, time.UTC)
	for slot := 0; slot < 4; slot++ {
		cand := base.Add(time.Duration(slot) * 8 * time.Hour)
		if cand.After(nowUTC) {
			return cand.Format(time.RFC3339)
		}
	}
	return base.Add(24 * time.Hour).Format(time.RFC3339)
}

// SetConfig updates online check enablement and release channel.
func (m *Manager) SetConfig(enabled bool, channel string) (Status, error) {
	channel = strings.ToLower(strings.TrimSpace(channel))
	if channel == "" {
		channel = "stable"
	}
	if channel != "stable" && channel != "beta" {
		return Status{}, fmt.Errorf("invalid channel %q (expected stable or beta)", channel)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadLocked(); err != nil {
		return Status{}, err
	}
	m.state.Config.Enabled = enabled
	m.state.Config.Channel = channel
	if err := m.saveLocked(); err != nil {
		return Status{}, err
	}
	st := m.buildStatusLocked()
	m.emitEvent(st)
	return st, nil
}

// CheckNow queries the configured manifest URL (honoring ETag), verifies signature, and notifies once per new version.
func (m *Manager) CheckNow(ctx context.Context, trigger string) (Status, error) {
	m.mu.Lock()
	if err := m.loadLocked(); err != nil {
		m.mu.Unlock()
		return Status{}, err
	}
	if trigger == "scheduled" && !m.state.Config.Enabled {
		st := m.buildStatusLocked()
		m.mu.Unlock()
		return st, nil
	}
	manifestURL := m.state.Config.ManifestURL
	if manifestURL == "" {
		manifestURL = DefaultManifestURL
	}
	etag := m.state.ETag
	pubKey := m.opts.PublicKeyHex
	m.mu.Unlock()

	manifest, newETag, notModified, err := FetchManifest(ctx, m.opts.HTTPClient, manifestURL, etag)

	m.mu.Lock()
	m.state.LastCheckedAt = m.opts.NowFn().UTC().Format(time.RFC3339)
	if err != nil {
		m.state.LastError = err.Error()
		_ = m.saveLocked()
		st := m.buildStatusLocked()
		m.mu.Unlock()
		m.emitEvent(st)
		return st, err
	}
	if notModified {
		m.state.LastError = ""
		if newETag != "" {
			m.state.ETag = newETag
		}
		_ = m.saveLocked()
		st := m.buildStatusLocked()
		m.mu.Unlock()
		m.emitEvent(st)
		return st, nil
	}

	sigErr := VerifyManifestSignature(*manifest, pubKey)
	if sigErr != nil {
		m.state.SignatureVerified = false
		m.state.LastError = sigErr.Error()
		_ = m.saveLocked()
		st := m.buildStatusLocked()
		m.mu.Unlock()
		m.emitEvent(st)
		return st, sigErr
	}

	m.state.Latest = manifest
	m.state.SignatureVerified = true
	m.state.LastError = ""
	if newETag != "" {
		m.state.ETag = newETag
	}

	st := m.buildStatusLocked()
	var notifyVer, notifyTitle, notifyMsg, notifyDetails string
	if st.UpdateAvailable && manifest.Version != m.state.LastNotifiedVersion {
		m.state.LastNotifiedVersion = manifest.Version
		notifyVer = manifest.Version
		notifyTitle = fmt.Sprintf("PUQ-NAS OS %s Available", manifest.Version)
		notifyMsg = fmt.Sprintf("A new PUQ-NAS OS release (%s) is available for manual review and installation.", manifest.Version)
		notifyDetails = manifest.Changelog
	}
	_ = m.saveLocked()
	st = m.buildStatusLocked()
	m.mu.Unlock()

	if notifyVer != "" && m.opts.OnNotifyFn != nil {
		m.opts.OnNotifyFn(notifyVer, notifyTitle, notifyMsg, notifyDetails)
	}
	m.emitEvent(st)
	return st, nil
}

// StartOSDownloadAndStage downloads the latest OS bundle to temp storage and stages it into the inactive A/B slot.
func (m *Manager) StartOSDownloadAndStage(ctx context.Context) error {
	m.mu.Lock()
	if err := m.loadLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	if m.dl != nil && (m.dl.State == "downloading" || m.dl.State == "verifying" || m.dl.State == "staging") {
		m.mu.Unlock()
		return errors.New("an online update download is already in progress")
	}
	if m.state.Latest == nil || m.state.Latest.OSBundle == nil {
		m.mu.Unlock()
		return errors.New("no release manifest with an OS bundle has been fetched yet")
	}
	asset := *m.state.Latest.OSBundle
	if strings.TrimSpace(asset.URL) == "" {
		m.mu.Unlock()
		return errors.New("manifest OS bundle URL is empty")
	}

	dlCtx, cancel := context.WithCancel(context.Background())
	m.dlCancel = cancel
	nowISO := m.opts.NowFn().UTC().Format(time.RFC3339)
	m.dl = &DownloadProgress{
		Operation:  "os_bundle",
		State:      "downloading",
		Filename:   asset.Filename,
		TotalBytes: asset.SizeBytes,
		StartedAt:  nowISO,
		UpdatedAt:  nowISO,
	}
	m.mu.Unlock()
	m.emitEvent(m.Status())

	go func() {
		defer cancel()
		tmpDir := "/tmp/puqnas-update"
		if m.opts.ResolveTempDirFn != nil {
			if d := strings.TrimSpace(m.opts.ResolveTempDirFn()); d != "" {
				tmpDir = filepath.Join(d, "puqnas-online-update")
			}
		}
		dstPath := filepath.Join(tmpDir, filepath.Base(asset.Filename))
		err := DownloadResumable(dlCtx, m.opts.HTTPClient, asset.URL, dstPath, asset.SizeBytes, asset.SHA256, func(p DownloadProgress) {
			p.Operation = "os_bundle"
			m.setProgress(&p)
		})
		if err != nil {
			m.finishProgress("os_bundle", asset.Filename, err)
			return
		}
		defer os.Remove(dstPath)

		m.setStageState("os_bundle", asset.Filename, "staging", asset.SizeBytes)
		if m.opts.StageOSBundleFn == nil {
			m.finishProgress("os_bundle", asset.Filename, errors.New("OS staging callback is not configured"))
			return
		}
		if err := m.opts.StageOSBundleFn(dstPath, asset.Filename); err != nil {
			m.finishProgress("os_bundle", asset.Filename, err)
			return
		}
		m.finishProgress("os_bundle", asset.Filename, nil)
	}()

	return nil
}

// StartBootUSBDownloadAndFlash downloads the latest Boot USB image, verifies SHA-256, gunzips if .gz, and flashes it.
func (m *Manager) StartBootUSBDownloadAndFlash(ctx context.Context) error {
	m.mu.Lock()
	if err := m.loadLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	if m.dl != nil && (m.dl.State == "downloading" || m.dl.State == "verifying" || m.dl.State == "staging") {
		m.mu.Unlock()
		return errors.New("an online update download is already in progress")
	}
	if m.state.Latest == nil || m.state.Latest.BootUSB == nil {
		m.mu.Unlock()
		return errors.New("no Boot USB release asset is available in the manifest")
	}
	asset := *m.state.Latest.BootUSB
	if strings.TrimSpace(asset.URL) == "" {
		m.mu.Unlock()
		return errors.New("manifest Boot USB URL is empty")
	}

	dlCtx, cancel := context.WithCancel(context.Background())
	m.dlCancel = cancel
	nowISO := m.opts.NowFn().UTC().Format(time.RFC3339)
	m.dl = &DownloadProgress{
		Operation:  "boot_usb",
		State:      "downloading",
		Filename:   asset.Filename,
		TotalBytes: asset.SizeBytes,
		StartedAt:  nowISO,
		UpdatedAt:  nowISO,
	}
	m.mu.Unlock()
	m.emitEvent(m.Status())

	go func() {
		defer cancel()
		tmpDir := "/tmp/puqnas-update"
		if m.opts.ResolveTempDirFn != nil {
			if d := strings.TrimSpace(m.opts.ResolveTempDirFn()); d != "" {
				tmpDir = filepath.Join(d, "puqnas-online-update")
			}
		}
		dstPath := filepath.Join(tmpDir, filepath.Base(asset.Filename))
		err := DownloadResumable(dlCtx, m.opts.HTTPClient, asset.URL, dstPath, asset.SizeBytes, asset.SHA256, func(p DownloadProgress) {
			p.Operation = "boot_usb"
			m.setProgress(&p)
		})
		if err != nil {
			m.finishProgress("boot_usb", asset.Filename, err)
			return
		}
		defer os.Remove(dstPath)

		imgPath := dstPath
		if strings.HasSuffix(strings.ToLower(dstPath), ".gz") {
			m.setStageState("boot_usb", asset.Filename, "staging", asset.SizeBytes)
			unpacked := strings.TrimSuffix(dstPath, ".gz")
			if err := gunzipFile(dstPath, unpacked); err != nil {
				m.finishProgress("boot_usb", asset.Filename, fmt.Errorf("decompress Boot USB image: %w", err))
				return
			}
			defer os.Remove(unpacked)
			imgPath = unpacked
		}

		m.setStageState("boot_usb", asset.Filename, "staging", asset.SizeBytes)
		if m.opts.FlashBootUSBFn == nil {
			m.finishProgress("boot_usb", asset.Filename, errors.New("Boot USB flash callback is not configured"))
			return
		}
		if _, err := m.opts.FlashBootUSBFn(imgPath); err != nil {
			m.finishProgress("boot_usb", asset.Filename, err)
			return
		}
		m.finishProgress("boot_usb", asset.Filename, nil)
	}()

	return nil
}

// CancelDownload aborts an active online update download.
func (m *Manager) CancelDownload() bool {
	m.mu.Lock()
	cancel := m.dlCancel
	m.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// ClearDownloadStatus clears finished/failed download telemetry and notifies listeners.
func (m *Manager) ClearDownloadStatus() {
	m.mu.Lock()
	if m.dl != nil && (m.dl.State == "downloading" || m.dl.State == "verifying" || m.dl.State == "staging") {
		m.mu.Unlock()
		return
	}
	m.dl = nil
	st := m.buildStatusLocked()
	m.mu.Unlock()
	m.emitEvent(st)
}

func (m *Manager) setProgress(p *DownloadProgress) {
	m.mu.Lock()
	m.dl = p
	st := m.buildStatusLocked()
	m.mu.Unlock()
	m.emitEvent(st)
}

func (m *Manager) setStageState(op, filename, state string, total int64) {
	m.mu.Lock()
	started := m.opts.NowFn().UTC().Format(time.RFC3339)
	if m.dl != nil && m.dl.StartedAt != "" {
		started = m.dl.StartedAt
	}
	m.dl = &DownloadProgress{
		Operation:       op,
		State:           state,
		Filename:        filename,
		DownloadedBytes: total,
		TotalBytes:      total,
		Percent:         100,
		StartedAt:       started,
		UpdatedAt:       m.opts.NowFn().UTC().Format(time.RFC3339),
	}
	st := m.buildStatusLocked()
	m.mu.Unlock()
	m.emitEvent(st)
}

func (m *Manager) finishProgress(op, filename string, err error) {
	m.mu.Lock()
	started := m.opts.NowFn().UTC().Format(time.RFC3339)
	var total int64
	if m.dl != nil {
		if m.dl.StartedAt != "" {
			started = m.dl.StartedAt
		}
		total = m.dl.TotalBytes
	}
	state := "completed"
	errMsg := ""
	pct := 100
	if err != nil {
		if errors.Is(err, context.Canceled) {
			state = "cancelled"
			errMsg = "Download cancelled by administrator"
		} else {
			state = "failed"
			errMsg = err.Error()
		}
		pct = 0
	}
	m.dl = &DownloadProgress{
		Operation:       op,
		State:           state,
		Filename:        filename,
		DownloadedBytes: total,
		TotalBytes:      total,
		Percent:         pct,
		Error:           errMsg,
		StartedAt:       started,
		UpdatedAt:       m.opts.NowFn().UTC().Format(time.RFC3339),
	}
	m.dlCancel = nil
	st := m.buildStatusLocked()
	m.mu.Unlock()
	m.emitEvent(st)
}

func (m *Manager) emitEvent(st Status) {
	if m.opts.OnEventFn != nil {
		m.opts.OnEventFn(st)
	}
}

func gunzipFile(srcPath, dstPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	gz, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer gz.Close()
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(gz, 2<<30)); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	return out.Close()
}
