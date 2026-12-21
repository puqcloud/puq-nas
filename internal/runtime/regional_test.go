// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
)

func newTestRegionalManager(t *testing.T) *Manager {
	t.Helper()
	m := NewManager(t.TempDir(), "slot-a")
	hash, _ := installer.HashPasswordPBKDF2("AdminPass123!")
	var mu sync.Mutex
	vault := map[string][]byte{}
	m.ConfigureMemoryAuth(
		hash,
		func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			b, ok := vault[rel]
			if !ok {
				return nil, os.ErrNotExist
			}
			return append([]byte(nil), b...), nil
		},
		func(rel string, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			vault[rel] = append([]byte(nil), data...)
			return nil
		},
	)
	return m
}

func TestRegionalOptionsValidationAndFormatting(t *testing.T) {
	if _, err := normalizeRegionalOptions(RegionalOptions{Timezone: "Invalid/Zone"}); err == nil {
		t.Fatal("expected invalid timezone to fail")
	}
	if _, err := normalizeRegionalOptions(RegionalOptions{DateFormat: "BAD"}); err == nil {
		t.Fatal("expected unsupported date_format to fail")
	}

	opts := RegionalOptions{
		DateFormat: "DD/MM/YYYY",
		TimeFormat: "12h",
		Timezone:   "America/Chicago",
	}
	ref := time.Date(2026, 12, 15, 19, 5, 0, 0, time.UTC) // 13:05 CST (UTC-6)
	formatted, dateInput, hh, mm, ss := formatLocalizedTime(ref, opts)
	if formatted != "15/12/2026 01:05 PM" || dateInput != "2026-12-15" || hh != 13 || mm != 5 || ss != 0 {
		t.Fatalf("unexpected formatted output: formatted=%q dateInput=%q %02d:%02d:%02d", formatted, dateInput, hh, mm, ss)
	}
}

func TestRegionalOptionsVaultPersistence(t *testing.T) {
	m := newTestRegionalManager(t)

	def := m.GetRegionalStatus()
	if def.Options.Timezone != "UTC" || def.Options.DateFormat != "MM/dd/YYYY" || def.Options.NTPServer != "time.google.com" {
		t.Fatalf("unexpected defaults: %+v", def.Options)
	}

	// Save with manual mode & without changing OS clock (no manual_date/manual_time provided)
	updated, err := m.SaveRegionalOptions(UpdateRegionalRequest{
		RegionalOptions: RegionalOptions{
			DateFormat:           "YYYY-MM-DD",
			TimeFormat:           "24h",
			Timezone:             "Europe/Warsaw",
			TimeMode:             "manual",
			NTPServer:            "pool.ntp.org",
			DisplayLanguage:      "en",
			NotificationLanguage: "en",
			Codepage:             "UTF-8",
			NTPServiceEnabled:    false,
		},
	})
	if err != nil {
		t.Fatalf("SaveRegionalOptions: %v", err)
	}
	if updated.Options.Timezone != "Europe/Warsaw" || updated.Options.DateFormat != "YYYY-MM-DD" || updated.NTPStatus != "disabled" {
		t.Fatalf("unexpected updated regional status: %+v", updated)
	}

	reloaded := m.GetRegionalStatus()
	if reloaded.Options.Timezone != "Europe/Warsaw" || reloaded.Options.NTPServer != "pool.ntp.org" || reloaded.Options.Codepage != "UTF-8" {
		t.Fatalf("expected persisted regional options, got %+v", reloaded.Options)
	}
}
