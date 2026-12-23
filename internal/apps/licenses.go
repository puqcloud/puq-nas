// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/drivers"
)

const licenseAcceptancesVaultFile = "license-acceptances.json"

// ComputeEULASHA256 returns the lowercase hex SHA-256 digest of a license text.
func ComputeEULASHA256(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:])
}

func synthesizeProprietaryEULA(mf AppManifest) string {
	spdx := "Proprietary"
	eulaURL := ""
	if mf.License != nil {
		if strings.TrimSpace(mf.License.SPDX) != "" {
			spdx = strings.TrimSpace(mf.License.SPDX)
		}
		eulaURL = strings.TrimSpace(mf.License.EULAURL)
	}
	dev := strings.TrimSpace(mf.Developer)
	if dev == "" {
		dev = "Third-Party Developer"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "END-USER LICENSE AGREEMENT (%s)\n", spdx)
	fmt.Fprintf(&b, "Application: %s (%s) v%s\n", mf.Name, mf.ID, mf.Version)
	fmt.Fprintf(&b, "Developer: %s\n\n", dev)
	b.WriteString("This application is distributed under proprietary / non-GPL terms separate from PUQ-NAS OS.\n")
	if eulaURL != "" {
		fmt.Fprintf(&b, "Full license terms: %s\n", eulaURL)
	}
	b.WriteString("\nBy accepting, you acknowledge that you have reviewed and agree to the developer's license terms.")
	return b.String()
}

// ListAcceptedLicenses reads the shared driver/application license audit log from vault.luks.
func (m *Manager) ListAcceptedLicenses() ([]drivers.LicenseAcceptance, error) {
	m.licenseMu.Lock()
	defer m.licenseMu.Unlock()
	return m.loadAcceptancesLocked()
}

func (m *Manager) loadAcceptancesLocked() ([]drivers.LicenseAcceptance, error) {
	if m.systemClient == nil {
		return []drivers.LicenseAcceptance{}, nil
	}
	raw, err := m.systemClient.ReadVaultFile(licenseAcceptancesVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(strings.ToLower(err.Error()), "locked") {
			return []drivers.LicenseAcceptance{}, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return []drivers.LicenseAcceptance{}, nil
	}
	var list []drivers.LicenseAcceptance
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse %s: %w", licenseAcceptancesVaultFile, err)
	}
	if list == nil {
		list = []drivers.LicenseAcceptance{}
	}
	return list, nil
}

func (m *Manager) saveAcceptancesLocked(list []drivers.LicenseAcceptance) error {
	if m.systemClient == nil {
		return nil
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return m.systemClient.WriteVaultFile(licenseAcceptancesVaultFile, append(raw, '\n'))
}

// HasAcceptedAppLicense reports whether an admin already accepted this package version & EULA hash.
func (m *Manager) HasAcceptedAppLicense(pkgID, version, eulaSHA256 string) bool {
	m.licenseMu.Lock()
	defer m.licenseMu.Unlock()
	list, err := m.loadAcceptancesLocked()
	if err != nil {
		return false
	}
	return hasAcceptedLicenseRecord(list, pkgID, version, eulaSHA256)
}

func hasAcceptedLicenseRecord(list []drivers.LicenseAcceptance, pkgID, version, eulaSHA256 string) bool {
	for _, a := range list {
		if a.PackageID == pkgID && a.Version == version && a.EULASHA256 == eulaSHA256 {
			return true
		}
	}
	return false
}

// AcceptAppLicense records an explicit EULA acceptance for a PUQ App in shared vault.luks audit storage.
func (m *Manager) AcceptAppLicense(pkgID, pkgName, version, spdx, eulaText, username, clientIP string) (drivers.LicenseAcceptance, error) {
	pkgID = strings.TrimSpace(pkgID)
	version = strings.TrimSpace(version)
	if !validAppIDRe.MatchString(pkgID) {
		return drivers.LicenseAcceptance{}, fmt.Errorf("invalid package id %q", pkgID)
	}
	if version == "" {
		return drivers.LicenseAcceptance{}, errors.New("version is required")
	}
	if strings.TrimSpace(pkgName) == "" {
		pkgName = pkgID
	}
	if strings.TrimSpace(spdx) == "" {
		spdx = "Proprietary"
	}
	if strings.TrimSpace(username) == "" {
		username = "admin"
	}
	if strings.TrimSpace(clientIP) == "" {
		clientIP = "127.0.0.1"
	}

	eulaHash := ComputeEULASHA256(eulaText)

	m.licenseMu.Lock()
	defer m.licenseMu.Unlock()
	list, err := m.loadAcceptancesLocked()
	if err != nil {
		return drivers.LicenseAcceptance{}, err
	}
	for _, existing := range list {
		if existing.PackageID == pkgID && existing.Version == version && existing.EULASHA256 == eulaHash {
			return existing, nil
		}
	}

	var idBytes [6]byte
	_, _ = rand.Read(idBytes[:])
	rec := drivers.LicenseAcceptance{
		ID:          "lic-" + hex.EncodeToString(idBytes[:]),
		PackageID:   pkgID,
		PackageName: pkgName,
		Version:     version,
		SPDXLicense: spdx,
		EULASHA256:  eulaHash,
		Username:    username,
		ClientIP:    clientIP,
		AcceptedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	list = append(list, rec)
	if err := m.saveAcceptancesLocked(list); err != nil {
		return drivers.LicenseAcceptance{}, err
	}
	return rec, nil
}
