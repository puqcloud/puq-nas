// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	regionalVaultFile   = "regional-options.json"
	regionalNTPSyncFreq = 30 * time.Minute
)

// RegionalOptions stores timezone, time synchronization, language, and built-in NTP server settings.
type RegionalOptions struct {
	DateFormat           string `json:"date_format"`
	TimeFormat           string `json:"time_format"`
	Timezone             string `json:"timezone"`
	TimeMode             string `json:"time_mode"`
	NTPServer            string `json:"ntp_server"`
	DisplayLanguage      string `json:"display_language"`
	NotificationLanguage string `json:"notification_language"`
	Codepage             string `json:"codepage"`
	NTPServiceEnabled    bool   `json:"ntp_service_enabled"`
}

// UpdateRegionalRequest updates RegionalOptions and optionally sets a manual date/time.
type UpdateRegionalRequest struct {
	RegionalOptions
	ManualDate string `json:"manual_date,omitempty"`
	ManualTime string `json:"manual_time,omitempty"`
}

// RegionalStatus exposes persisted settings alongside live localized clock and NTP status.
type RegionalStatus struct {
	Options              RegionalOptions `json:"options"`
	CurrentTimeISO       string          `json:"current_time_iso"`
	CurrentTimeFormatted string          `json:"current_time_formatted"`
	CurrentDateInput     string          `json:"current_date_input"`
	CurrentHour          int             `json:"current_hour"`
	CurrentMinute        int             `json:"current_minute"`
	CurrentSecond        int             `json:"current_second"`
	NTPStatus            string          `json:"ntp_status"`
	NTPLastSyncAt        string          `json:"ntp_last_sync_at,omitempty"`
	NTPLastError         string          `json:"ntp_last_error,omitempty"`
	NTPOffsetMs          int64           `json:"ntp_offset_ms,omitempty"`
	NTPServiceRunning    bool            `json:"ntp_service_running"`
}

func defaultRegionalOptions() RegionalOptions {
	return RegionalOptions{
		DateFormat:           "MM/dd/YYYY",
		TimeFormat:           "24h",
		Timezone:             "UTC",
		TimeMode:             "ntp",
		NTPServer:            "time.google.com",
		DisplayLanguage:      "browser",
		NotificationLanguage: "en",
		Codepage:             "English",
		NTPServiceEnabled:    false,
	}
}

func normalizeRegionalOptions(in RegionalOptions) (RegionalOptions, error) {
	def := defaultRegionalOptions()

	switch strings.TrimSpace(in.DateFormat) {
	case "", "MM/dd/YYYY":
		in.DateFormat = "MM/dd/YYYY"
	case "DD/MM/YYYY", "YYYY-MM-DD":
	default:
		return RegionalOptions{}, fmt.Errorf("unsupported date_format %q", in.DateFormat)
	}

	switch strings.TrimSpace(in.TimeFormat) {
	case "", "24h":
		in.TimeFormat = "24h"
	case "12h":
	default:
		return RegionalOptions{}, fmt.Errorf("unsupported time_format %q", in.TimeFormat)
	}

	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = def.Timezone
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return RegionalOptions{}, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	in.Timezone = tz

	switch strings.TrimSpace(in.TimeMode) {
	case "", "ntp":
		in.TimeMode = "ntp"
	case "manual":
	default:
		return RegionalOptions{}, fmt.Errorf("unsupported time_mode %q", in.TimeMode)
	}

	in.NTPServer = strings.TrimSpace(in.NTPServer)
	if in.NTPServer == "" {
		in.NTPServer = def.NTPServer
	}
	if len(in.NTPServer) > 128 {
		return RegionalOptions{}, errors.New("ntp_server must be 128 characters or fewer")
	}

	in.DisplayLanguage = strings.TrimSpace(in.DisplayLanguage)
	if in.DisplayLanguage == "" {
		in.DisplayLanguage = def.DisplayLanguage
	}
	in.NotificationLanguage = strings.TrimSpace(in.NotificationLanguage)
	if in.NotificationLanguage == "" {
		in.NotificationLanguage = def.NotificationLanguage
	}
	in.Codepage = strings.TrimSpace(in.Codepage)
	if in.Codepage == "" {
		in.Codepage = def.Codepage
	}

	return in, nil
}

func formatLocalizedTime(now time.Time, opts RegionalOptions) (string, string, int, int, int) {
	loc, err := time.LoadLocation(opts.Timezone)
	if err != nil {
		loc = time.UTC
	}
	local := now.In(loc)

	dateLayout := "01/02/2006"
	switch opts.DateFormat {
	case "DD/MM/YYYY":
		dateLayout = "02/01/2006"
	case "YYYY-MM-DD":
		dateLayout = "2006-01-02"
	}

	timeLayout := "15:04"
	if opts.TimeFormat == "12h" {
		timeLayout = "03:04 PM"
	}
	return local.Format(dateLayout + " " + timeLayout), local.Format("2006-01-02"), local.Hour(), local.Minute(), local.Second()
}

func parseManualDateTime(dateStr, timeStr, tz string) (time.Time, error) {
	dateStr = strings.TrimSpace(dateStr)
	timeStr = strings.TrimSpace(timeStr)
	if dateStr == "" || timeStr == "" {
		return time.Time{}, errors.New("manual_date and manual_time are required in manual mode")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	if len(strings.Split(timeStr, ":")) == 2 {
		timeStr += ":00"
	}
	combined := dateStr + " " + timeStr
	for _, layout := range []string{"2006-01-02 15:04:05", "01/02/2006 15:04:05", "02/01/2006 15:04:05"} {
		if parsed, parseErr := time.ParseInLocation(layout, combined, loc); parseErr == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid manual date/time %q", combined)
}

func applySystemTimezone(tz string) {
	_ = os.Setenv("TZ", tz)
	if tz == "" || strings.Contains(tz, "..") {
		return
	}
	zoneFile := filepath.Join("/usr/share/zoneinfo", filepath.FromSlash(tz))
	if info, err := os.Stat(zoneFile); err == nil && !info.IsDir() {
		_ = os.RemoveAll("/etc/localtime")
		_ = os.Symlink(zoneFile, "/etc/localtime")
	}
	_ = os.WriteFile("/etc/timezone", []byte(tz+"\n"), 0o644)
}

func (m *Manager) loadRegionalOptions() RegionalOptions {
	def := defaultRegionalOptions()
	data, err := m.ReadVaultFile(regionalVaultFile)
	if err != nil {
		if tz := system.DetectDHCPTimezone("/run/dhcp_timezone", "/run/dhcp_tz_posix"); tz != "" {
			def.Timezone = tz
		}
		return def
	}
	var parsed RegionalOptions
	if err := json.Unmarshal(data, &parsed); err != nil {
		return def
	}
	norm, err := normalizeRegionalOptions(parsed)
	if err != nil {
		return def
	}
	return norm
}

func (m *Manager) reconcileNTPServerLocked(enabled bool) error {
	if m.ntpServer == nil {
		m.ntpServer = &system.NTPServer{}
	}
	if enabled {
		return m.ntpServer.Start(":123")
	}
	m.ntpServer.Stop()
	return nil
}

// GetRegionalStatus returns persisted regional configuration, localized current clock, and NTP status.
func (m *Manager) GetRegionalStatus() RegionalStatus {
	opts := m.loadRegionalOptions()

	m.regionalMu.Lock()
	ntpStatus := m.ntpLastStatus
	ntpLastSync := m.ntpLastSyncAt
	ntpLastErr := m.ntpLastError
	ntpOffset := m.ntpLastOffset
	srvRunning := m.ntpServer != nil && m.ntpServer.Running()
	m.regionalMu.Unlock()

	if opts.TimeMode != "ntp" {
		ntpStatus = "disabled"
	} else if ntpStatus == "" {
		ntpStatus = "normal"
	}

	now := time.Now()
	formatted, dateInput, hh, mm, ss := formatLocalizedTime(now, opts)
	loc, err := time.LoadLocation(opts.Timezone)
	if err != nil {
		loc = time.UTC
	}

	return RegionalStatus{
		Options:              opts,
		CurrentTimeISO:       now.In(loc).Format(time.RFC3339),
		CurrentTimeFormatted: formatted,
		CurrentDateInput:     dateInput,
		CurrentHour:          hh,
		CurrentMinute:        mm,
		CurrentSecond:        ss,
		NTPStatus:            ntpStatus,
		NTPLastSyncAt:        ntpLastSync,
		NTPLastError:         ntpLastErr,
		NTPOffsetMs:          ntpOffset,
		NTPServiceRunning:    srvRunning,
	}
}

// SaveRegionalOptions validates and persists timezone, formatting, language, time source, and NTP server settings.
func (m *Manager) SaveRegionalOptions(req UpdateRegionalRequest) (RegionalStatus, error) {
	norm, err := normalizeRegionalOptions(req.RegionalOptions)
	if err != nil {
		return RegionalStatus{}, err
	}

	var manualTarget time.Time
	if norm.TimeMode == "manual" && (strings.TrimSpace(req.ManualDate) != "" || strings.TrimSpace(req.ManualTime) != "") {
		parsed, pErr := parseManualDateTime(req.ManualDate, req.ManualTime, norm.Timezone)
		if pErr != nil {
			return RegionalStatus{}, pErr
		}
		manualTarget = parsed
	}

	raw, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return RegionalStatus{}, err
	}
	if err := m.WriteVaultFile(regionalVaultFile, raw); err != nil {
		return RegionalStatus{}, err
	}

	applySystemTimezone(norm.Timezone)

	m.regionalMu.Lock()
	srvErr := m.reconcileNTPServerLocked(norm.NTPServiceEnabled)
	if norm.TimeMode != "ntp" {
		m.ntpLastStatus = "disabled"
		m.ntpLastError = ""
	}
	m.regionalMu.Unlock()
	if srvErr != nil {
		return RegionalStatus{}, fmt.Errorf("apply NTP service setting: %w", srvErr)
	}

	if !manualTarget.IsZero() {
		if cErr := system.SetSystemClock(manualTarget); cErr != nil {
			return RegionalStatus{}, fmt.Errorf("apply manual date/time: %w", cErr)
		}
	} else if norm.TimeMode == "ntp" {
		if _, syncErr := m.SyncRegionalNTPNow(norm.NTPServer); syncErr != nil {
			// Save succeeds while exposing NTP error state on status, matching admin expectation.
			log.Printf("regional options saved, immediate NTP sync warning: %v", syncErr)
		}
	}

	return m.GetRegionalStatus(), nil
}

// SyncRegionalNTPNow performs an immediate SNTP query against serverOverride (or configured server) and sets OS clock.
func (m *Manager) SyncRegionalNTPNow(serverOverride string) (RegionalStatus, error) {
	opts := m.loadRegionalOptions()
	server := strings.TrimSpace(serverOverride)
	if server == "" {
		server = opts.NTPServer
	}

	remoteTime, offset, err := system.QueryNTP(server, 4*time.Second)
	if err != nil {
		m.regionalMu.Lock()
		m.ntpLastStatus = "error"
		m.ntpLastError = err.Error()
		m.regionalMu.Unlock()
		return m.GetRegionalStatus(), err
	}

	if setErr := system.SetSystemClock(remoteTime); setErr != nil {
		m.regionalMu.Lock()
		m.ntpLastStatus = "error"
		m.ntpLastError = setErr.Error()
		m.regionalMu.Unlock()
		return m.GetRegionalStatus(), setErr
	}

	m.regionalMu.Lock()
	m.ntpLastStatus = "normal"
	m.ntpLastSyncAt = time.Now().UTC().Format(time.RFC3339)
	m.ntpLastError = ""
	m.ntpLastOffset = offset.Milliseconds()
	m.regionalMu.Unlock()

	return m.GetRegionalStatus(), nil
}

func (m *Manager) applyRegionalAfterUnlock() {
	if _, err := m.ReadVaultFile(regionalVaultFile); errors.Is(err, os.ErrNotExist) {
		if tz := system.DetectDHCPTimezone("/run/dhcp_timezone", "/run/dhcp_tz_posix"); tz != "" {
			def := defaultRegionalOptions()
			def.Timezone = tz
			if raw, mErr := json.MarshalIndent(def, "", "  "); mErr == nil {
				_ = m.WriteVaultFile(regionalVaultFile, raw)
			}
		}
	}
	opts := m.loadRegionalOptions()
	applySystemTimezone(opts.Timezone)

	m.regionalMu.Lock()
	if err := m.reconcileNTPServerLocked(opts.NTPServiceEnabled); err != nil {
		log.Printf("regional NTP server start error: %v", err)
	}
	m.regionalMu.Unlock()

	if opts.TimeMode == "ntp" {
		_, _ = m.SyncRegionalNTPNow(opts.NTPServer)
	}
}

// StartRegionalSyncLoop maintains periodic SNTP synchronization and shuts down the NTP server on stop.
func (m *Manager) StartRegionalSyncLoop(stopCh <-chan struct{}) {
	// Initial quick sync attempt even in Stage 1 (default pool) so TLS/logs start with accurate UTC.
	go func() {
		opts := m.loadRegionalOptions()
		if opts.TimeMode == "ntp" {
			_, _ = m.SyncRegionalNTPNow(opts.NTPServer)
		}
	}()

	ticker := time.NewTicker(regionalNTPSyncFreq)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			m.regionalMu.Lock()
			if m.ntpServer != nil {
				m.ntpServer.Stop()
			}
			m.regionalMu.Unlock()
			return
		case <-ticker.C:
			opts := m.loadRegionalOptions()
			if opts.TimeMode == "ntp" {
				_, _ = m.SyncRegionalNTPNow(opts.NTPServer)
			}
		}
	}
}
