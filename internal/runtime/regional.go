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

var (
	validDisplayLanguages      = map[string]bool{"browser": true, "en": true}
	validNotificationLanguages = map[string]bool{"en": true}
	validCodepages             = map[string]bool{
		"English":                           true,
		"UTF-8":                             true,
		"Cyrillic (Windows-1251)":           true,
		"Central European (Windows-1250)":   true,
		"Japanese (Shift-JIS)":              true,
	}
)

func normalizeRegionalOptions(in RegionalOptions) (RegionalOptions, error) {
	def := defaultRegionalOptions()

	if ContainsControlChars(in.DateFormat) {
		return RegionalOptions{}, &FieldValidationError{Field: "date_format", Message: "date_format must not contain control characters"}
	}
	switch strings.TrimSpace(in.DateFormat) {
	case "", "MM/dd/YYYY":
		in.DateFormat = "MM/dd/YYYY"
	case "DD/MM/YYYY", "YYYY-MM-DD":
		in.DateFormat = strings.TrimSpace(in.DateFormat)
	default:
		return RegionalOptions{}, &FieldValidationError{Field: "date_format", Message: fmt.Sprintf("unsupported date_format %q", in.DateFormat)}
	}

	if ContainsControlChars(in.TimeFormat) {
		return RegionalOptions{}, &FieldValidationError{Field: "time_format", Message: "time_format must not contain control characters"}
	}
	switch strings.TrimSpace(in.TimeFormat) {
	case "", "24h":
		in.TimeFormat = "24h"
	case "12h":
		in.TimeFormat = "12h"
	default:
		return RegionalOptions{}, &FieldValidationError{Field: "time_format", Message: fmt.Sprintf("unsupported time_format %q", in.TimeFormat)}
	}

	if ContainsControlChars(in.Timezone) {
		return RegionalOptions{}, &FieldValidationError{Field: "timezone", Message: "timezone must not contain control characters"}
	}
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = def.Timezone
	}
	if strings.Contains(tz, "..") || strings.HasPrefix(tz, "/") || strings.HasPrefix(tz, "-") || strings.Contains(tz, "\\") {
		return RegionalOptions{}, &FieldValidationError{Field: "timezone", Message: fmt.Sprintf("invalid timezone %q", tz)}
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return RegionalOptions{}, &FieldValidationError{Field: "timezone", Message: fmt.Sprintf("invalid timezone %q: %v", tz, err)}
	}
	in.Timezone = tz

	if ContainsControlChars(in.TimeMode) {
		return RegionalOptions{}, &FieldValidationError{Field: "time_mode", Message: "time_mode must not contain control characters"}
	}
	switch strings.TrimSpace(in.TimeMode) {
	case "", "ntp":
		in.TimeMode = "ntp"
	case "manual":
		in.TimeMode = "manual"
	default:
		return RegionalOptions{}, &FieldValidationError{Field: "time_mode", Message: fmt.Sprintf("unsupported time_mode %q", in.TimeMode)}
	}

	if ContainsControlChars(in.NTPServer) {
		return RegionalOptions{}, &FieldValidationError{Field: "ntp_server", Message: "ntp_server must not contain control characters"}
	}
	ntpTrimmed := strings.TrimSpace(in.NTPServer)
	if ntpTrimmed == "" {
		in.NTPServer = def.NTPServer
	} else {
		validatedNTP, err := ValidateHostOrIP("ntp_server", in.NTPServer, 128, true)
		if err != nil {
			return RegionalOptions{}, err
		}
		in.NTPServer = validatedNTP
	}

	dispLang, err := ValidateSingleLineField("display_language", in.DisplayLanguage, 32)
	if err != nil {
		return RegionalOptions{}, err
	}
	if dispLang == "" {
		dispLang = def.DisplayLanguage
	} else if !validDisplayLanguages[dispLang] {
		return RegionalOptions{}, &FieldValidationError{Field: "display_language", Message: fmt.Sprintf("unsupported display_language %q", dispLang)}
	}
	in.DisplayLanguage = dispLang

	notifLang, err := ValidateSingleLineField("notification_language", in.NotificationLanguage, 32)
	if err != nil {
		return RegionalOptions{}, err
	}
	if notifLang == "" {
		notifLang = def.NotificationLanguage
	} else if !validNotificationLanguages[notifLang] {
		return RegionalOptions{}, &FieldValidationError{Field: "notification_language", Message: fmt.Sprintf("unsupported notification_language %q", notifLang)}
	}
	in.NotificationLanguage = notifLang

	cp, err := ValidateSingleLineField("codepage", in.Codepage, 64)
	if err != nil {
		return RegionalOptions{}, err
	}
	if cp == "" {
		cp = def.Codepage
	} else if !validCodepages[cp] {
		return RegionalOptions{}, &FieldValidationError{Field: "codepage", Message: fmt.Sprintf("unsupported codepage %q", cp)}
	}
	in.Codepage = cp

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
		log.Printf("[WARN] puqnas-system: migrating invalid persisted regional options (%v)", err)
		migrated := def
		if !ContainsControlChars(parsed.DateFormat) {
			if f := strings.TrimSpace(parsed.DateFormat); f == "MM/dd/YYYY" || f == "DD/MM/YYYY" || f == "YYYY-MM-DD" {
				migrated.DateFormat = f
			}
		}
		if !ContainsControlChars(parsed.TimeFormat) {
			if f := strings.TrimSpace(parsed.TimeFormat); f == "24h" || f == "12h" {
				migrated.TimeFormat = f
			}
		}
		if !ContainsControlChars(parsed.Timezone) {
			if tz := strings.TrimSpace(parsed.Timezone); tz != "" && !strings.Contains(tz, "..") {
				if _, tzErr := time.LoadLocation(tz); tzErr == nil {
					migrated.Timezone = tz
				}
			}
		}
		if !ContainsControlChars(parsed.TimeMode) {
			if m := strings.TrimSpace(parsed.TimeMode); m == "ntp" || m == "manual" {
				migrated.TimeMode = m
			}
		}
		if srv, ntpErr := ValidateHostOrIP("ntp_server", parsed.NTPServer, 128, true); ntpErr == nil {
			migrated.NTPServer = srv
		}
		if dl := strings.TrimSpace(parsed.DisplayLanguage); validDisplayLanguages[dl] {
			migrated.DisplayLanguage = dl
		}
		if nl := strings.TrimSpace(parsed.NotificationLanguage); validNotificationLanguages[nl] {
			migrated.NotificationLanguage = nl
		}
		if cp := strings.TrimSpace(parsed.Codepage); validCodepages[cp] {
			migrated.Codepage = cp
		}
		migrated.NTPServiceEnabled = parsed.NTPServiceEnabled
		return migrated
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

	if ContainsControlChars(req.ManualDate) {
		return RegionalStatus{}, &FieldValidationError{Field: "manual_date", Message: "manual_date must not contain control characters"}
	}
	if ContainsControlChars(req.ManualTime) {
		return RegionalStatus{}, &FieldValidationError{Field: "manual_time", Message: "manual_time must not contain control characters"}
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
	if ContainsControlChars(serverOverride) {
		return m.GetRegionalStatus(), &FieldValidationError{Field: "ntp_server", Message: "ntp_server must not contain control characters"}
	}
	server := strings.TrimSpace(serverOverride)
	if server == "" {
		server = opts.NTPServer
	} else if validated, err := ValidateHostOrIP("ntp_server", server, 128, true); err != nil {
		return m.GetRegionalStatus(), err
	} else {
		server = validated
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
