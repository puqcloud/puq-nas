// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/installer"
)

const (
	certsVaultFile          = "certificates-store.json"
	DefaultRunWebUICertPath = "/run/puqnas/tls/webui.crt"
	DefaultRunWebUIKeyPath  = "/run/puqnas/tls/webui.key"
	DefaultRunFTPSCertPath  = "/run/puqnas/tls.crt"
	DefaultRunFTPSKeyPath   = "/run/puqnas/tls.key"
	letsEncryptDirectory    = "https://acme-v02.api.letsencrypt.org/directory"
)

// CertificateServiceBinding maps a NAS service ID to an installed certificate ID.
type CertificateServiceBinding struct {
	ServiceID   string `json:"service_id"`
	ServiceName string `json:"service_name"`
	CertID      string `json:"cert_id"`
}

// CertificateInfo is the public (non-secret) metadata returned to the Web UI.
type CertificateInfo struct {
	ID                string   `json:"id"`
	Description       string   `json:"description"`
	IsDefault         bool     `json:"is_default"`
	Source            string   `json:"source"`
	SubjectCN         string   `json:"subject_cn"`
	Issuer            string   `json:"issuer"`
	SANs              []string `json:"sans"`
	NotBefore         string   `json:"not_before"`
	NotAfter          string   `json:"not_after"`
	FingerprintSHA256 string   `json:"fingerprint_sha256"`
	KeyAlgorithm      string   `json:"key_algorithm"`
	Services          []string `json:"services"`
	Domain            string   `json:"domain,omitempty"`
	Email             string   `json:"email,omitempty"`
}

type storedCertificate struct {
	CertificateInfo
	CertPEM  string `json:"cert_pem"`
	ChainPEM string `json:"chain_pem,omitempty"`
	KeyPEM   string `json:"key_pem"`
}

type certificatesStore struct {
	Certificates []storedCertificate `json:"certificates"`
	Bindings     map[string]string   `json:"bindings"`
}

// CertificateImportRequest carries X.509 certificate, optional chain, and private key data.
type CertificateImportRequest struct {
	Mode        string `json:"mode"`
	TargetID    string `json:"target_id"`
	Description string `json:"description"`
	SetDefault  bool   `json:"set_default"`
	CertBytes   []byte `json:"-"`
	ChainBytes  []byte `json:"-"`
	KeyBytes    []byte `json:"-"`
	CertPEM     string `json:"cert_pem"`
	ChainPEM    string `json:"chain_pem"`
	KeyPEM      string `json:"key_pem"`
}

// LetsEncryptRequest carries parameters for ACME HTTP-01 issuance.
type LetsEncryptRequest struct {
	Mode        string   `json:"mode"`
	TargetID    string   `json:"target_id"`
	Description string   `json:"description"`
	SetDefault  bool     `json:"set_default"`
	Domain      string   `json:"domain"`
	Email       string   `json:"email"`
	SANs        []string `json:"sans"`
}

// CertificatesListResponse is returned by GET /api/v1/system/security/certificates.
type CertificatesListResponse struct {
	Certificates    []CertificateInfo           `json:"certificates"`
	ServiceBindings []CertificateServiceBinding `json:"service_bindings"`
}

func supportedCertificateServices() []struct {
	ID   string
	Name string
} {
	return []struct {
		ID   string
		Name string
	}{
		{ID: "web_ui", Name: "System default (PUQ-NAS Web UI)"},
		{ID: "ftps", Name: "FTPS"},
	}
}

func (m *Manager) ensureCertificatesLoaded() error {
	m.certsLoadMu.Lock()
	defer m.certsLoadMu.Unlock()

	m.mu.Lock()
	if m.certsLoaded || m.locked || (m.masterKey == "" && m.vaultReadHook == nil) {
		m.mu.Unlock()
		return nil
	}
	md0Dir := m.MD0Dir
	hostname := m.hostname
	m.mu.Unlock()

	var store certificatesStore
	loadedFromVault := false
	if raw, err := m.ReadVaultFile(certsVaultFile); err == nil && len(raw) > 0 {
		if json.Unmarshal(raw, &store) == nil && len(store.Certificates) > 0 {
			loadedFromVault = true
		}
	}

	if !loadedFromVault {
		seed, err := seedDefaultCertificate(md0Dir, hostname)
		if err != nil {
			return err
		}
		store = certificatesStore{
			Certificates: []storedCertificate{seed},
			Bindings: map[string]string{
				"web_ui": seed.ID,
				"ftps":   seed.ID,
			},
		}
		if data, mErr := json.MarshalIndent(store, "", "  "); mErr == nil {
			_ = m.WriteVaultFile(certsVaultFile, append(data, '\n'))
		}
	}
	store = normalizeCertificatesStore(store)

	m.mu.Lock()
	m.certsStore = &store
	m.certsLoaded = true
	m.mu.Unlock()
	m.syncActiveCertFiles(store)
	return nil
}

func seedDefaultCertificate(md0Dir, hostname string) (storedCertificate, error) {
	if md0Dir != "" {
		certPath := filepath.Join(md0Dir, "config", "tls", "server.crt")
		keyPath := filepath.Join(md0Dir, "config", "tls", "server.key")
		if certRaw, err1 := os.ReadFile(certPath); err1 == nil {
			if keyRaw, err2 := os.ReadFile(keyPath); err2 == nil {
				if parsed, pErr := parseAndValidateCertPair("cert-default", "PUQ-NAS Default Certificate", true, "self_signed", certRaw, nil, keyRaw); pErr == nil {
					return parsed, nil
				}
			}
		}
	}
	certPEM, keyPEM, err := installer.GenerateSelfSignedTLS(hostname)
	if err != nil {
		return storedCertificate{}, err
	}
	return parseAndValidateCertPair("cert-default", "PUQ-NAS Default Certificate", true, "self_signed", certPEM, nil, keyPEM)
}

func normalizeCertificatesStore(store certificatesStore) certificatesStore {
	if store.Bindings == nil {
		store.Bindings = make(map[string]string)
	}
	defaultID := ""
	for i := range store.Certificates {
		c := &store.Certificates[i]
		c.Issuer = formatCleanIssuer(c.Issuer, c.Source)
		if c.IsDefault && defaultID == "" {
			defaultID = c.ID
		}
	}
	if defaultID == "" && len(store.Certificates) > 0 {
		store.Certificates[0].IsDefault = true
		defaultID = store.Certificates[0].ID
	}
	for _, svcMeta := range supportedCertificateServices() {
		boundID := store.Bindings[svcMeta.ID]
		found := false
		for _, c := range store.Certificates {
			if c.ID == boundID {
				found = true
				break
			}
		}
		if !found && defaultID != "" {
			store.Bindings[svcMeta.ID] = defaultID
		}
	}
	for i := range store.Certificates {
		id := store.Certificates[i].ID
		var svcs []string
		for _, svcMeta := range supportedCertificateServices() {
			if store.Bindings[svcMeta.ID] == id {
				svcs = append(svcs, svcMeta.Name)
			}
		}
		store.Certificates[i].Services = svcs
	}
	return store
}

func formatCleanIssuer(rawIssuer, source string) string {
	trimmed := strings.TrimSpace(rawIssuer)
	if source == "self_signed" || trimmed == "" || strings.EqualFold(trimmed, "PUQ Software") || strings.EqualFold(trimmed, "PUQcloud") || strings.Contains(trimmed, "PUQ-NAS Local CA") {
		return "PUQ-NAS Local CA (Self-signed certificate)"
	}
	return trimmed
}

func parseAndValidateCertPair(id, description string, isDefault bool, source string, certInput, chainInput, keyInput []byte) (storedCertificate, error) {
	certPEM, leaf, extraChainPEM, err := normalizeCertInput(certInput)
	if err != nil {
		return storedCertificate{}, fmt.Errorf("invalid certificate: %w", err)
	}
	var chainPEM string
	if len(bytes.TrimSpace(chainInput)) > 0 {
		cp, _, more, cErr := normalizeCertInput(chainInput)
		if cErr != nil {
			return storedCertificate{}, fmt.Errorf("invalid intermediate certificate: %w", cErr)
		}
		chainPEM = strings.TrimSpace(cp + "\n" + more)
	} else if extraChainPEM != "" {
		chainPEM = extraChainPEM
	}

	keyPEM, keyAlgo, err := normalizePrivateKeyInput(keyInput)
	if err != nil {
		return storedCertificate{}, fmt.Errorf("invalid private key: %w", err)
	}

	fullChain := certPEM
	if chainPEM != "" {
		fullChain = strings.TrimSpace(certPEM) + "\n" + strings.TrimSpace(chainPEM) + "\n"
	}
	if _, err := tls.X509KeyPair([]byte(fullChain), []byte(keyPEM)); err != nil {
		return storedCertificate{}, fmt.Errorf("certificate and private key do not match: %w", err)
	}

	sum := sha256.Sum256(leaf.Raw)
	fp := strings.ToUpper(hex.EncodeToString(sum[:]))
	sans := append([]string(nil), leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		sans = append(sans, ip.String())
	}
	issuerName := leaf.Issuer.CommonName
	if len(leaf.Issuer.Organization) > 0 {
		if issuerName == "" || strings.Contains(leaf.Issuer.Organization[0], "PUQ-NAS Local CA") || strings.EqualFold(leaf.Issuer.Organization[0], "PUQ Software") || strings.EqualFold(leaf.Issuer.Organization[0], "PUQcloud") {
			issuerName = leaf.Issuer.Organization[0]
		} else {
			issuerName = fmt.Sprintf("%s (%s)", leaf.Issuer.Organization[0], issuerName)
		}
	}
	if source == "self_signed" || bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		if source == "" {
			source = "self_signed"
		}
		issuerName = formatCleanIssuer(issuerName, "self_signed")
	}
	subjCN := leaf.Subject.CommonName
	if subjCN == "" && len(sans) > 0 {
		subjCN = sans[0]
	}
	if strings.TrimSpace(description) == "" {
		description = subjCN
		if description == "" {
			description = "Certificate"
		}
	}

	return storedCertificate{
		CertificateInfo: CertificateInfo{
			ID:                id,
			Description:       strings.TrimSpace(description),
			IsDefault:         isDefault,
			Source:            source,
			SubjectCN:         subjCN,
			Issuer:            issuerName,
			SANs:              sans,
			NotBefore:         leaf.NotBefore.UTC().Format(time.RFC3339),
			NotAfter:          leaf.NotAfter.UTC().Format(time.RFC3339),
			FingerprintSHA256: fp,
			KeyAlgorithm:      keyAlgo,
			Services:          []string{},
		},
		CertPEM:  certPEM,
		ChainPEM: chainPEM,
		KeyPEM:   keyPEM,
	}, nil
}

func normalizeCertInput(raw []byte) (leafPEM string, leaf *x509.Certificate, extraChainPEM string, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", nil, "", errors.New("empty certificate data")
	}
	var certs []*x509.Certificate
	var pems []string
	rest := trimmed
	for len(rest) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, pErr := x509.ParseCertificate(block.Bytes)
		if pErr != nil {
			return "", nil, "", pErr
		}
		certs = append(certs, c)
		pems = append(pems, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})))
	}
	if len(certs) == 0 {
		// Try raw DER format.
		c, pErr := x509.ParseCertificate(trimmed)
		if pErr != nil {
			return "", nil, "", errors.New("unable to parse X.509 PEM or DER certificate")
		}
		certs = []*x509.Certificate{c}
		pems = []string{string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))}
	}
	extra := ""
	if len(pems) > 1 {
		extra = strings.Join(pems[1:], "")
	}
	return pems[0], certs[0], extra, nil
}

func normalizePrivateKeyInput(raw []byte) (keyPEM string, algo string, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", "", errors.New("empty private key data")
	}
	block, _ := pem.Decode(trimmed)
	var der []byte
	var blockType string
	if block != nil {
		if strings.Contains(strings.ToUpper(block.Type), "ENCRYPTED") || block.Headers["Proc-Type"] != "" {
			return "", "", errors.New("encrypted private keys with passphrases are not supported")
		}
		der = block.Bytes
		blockType = block.Type
	} else {
		der = trimmed
	}

	if k, pErr := x509.ParsePKCS1PrivateKey(der); pErr == nil {
		out := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
		return string(out), fmt.Sprintf("RSA-%d", k.N.BitLen()), nil
	}
	if k, pErr := x509.ParseECPrivateKey(der); pErr == nil {
		b, mErr := x509.MarshalECPrivateKey(k)
		if mErr != nil {
			return "", "", mErr
		}
		out := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})
		return string(out), fmt.Sprintf("ECDSA-%s", k.Curve.Params().Name), nil
	}
	if k, pErr := x509.ParsePKCS8PrivateKey(der); pErr == nil {
		b, mErr := x509.MarshalPKCS8PrivateKey(k)
		if mErr != nil {
			return "", "", mErr
		}
		out := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})
		return string(out), describePublicKeyAlgo(k), nil
	}
	if blockType != "" {
		return "", "", fmt.Errorf("unsupported PEM key type %q", blockType)
	}
	return "", "", errors.New("unable to parse unencrypted RSA/ECC/PKCS8 private key")
}

func describePublicKeyAlgo(k any) string {
	switch key := k.(type) {
	case *ecdsa.PrivateKey:
		return fmt.Sprintf("ECDSA-%s", key.Curve.Params().Name)
	default:
		return "RSA/PKCS8"
	}
}

// ListCertificates returns all installed certificate metadata and service bindings.
func (m *Manager) ListCertificates() (CertificatesListResponse, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return CertificatesListResponse{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.certsStore == nil {
		return CertificatesListResponse{
			Certificates:    []CertificateInfo{},
			ServiceBindings: []CertificateServiceBinding{},
		}, nil
	}
	certs := make([]CertificateInfo, len(m.certsStore.Certificates))
	for i, c := range m.certsStore.Certificates {
		ci := c.CertificateInfo
		ci.SANs = append([]string(nil), c.SANs...)
		ci.Services = append([]string(nil), c.Services...)
		certs[i] = ci
	}
	var bindings []CertificateServiceBinding
	for _, svcMeta := range supportedCertificateServices() {
		bindings = append(bindings, CertificateServiceBinding{
			ServiceID:   svcMeta.ID,
			ServiceName: svcMeta.Name,
			CertID:      m.certsStore.Bindings[svcMeta.ID],
		})
	}
	return CertificatesListResponse{
		Certificates:    certs,
		ServiceBindings: bindings,
	}, nil
}

// ImportCertificate validates and stores an imported certificate in add or replace mode.
func (m *Manager) ImportCertificate(req CertificateImportRequest) (CertificateInfo, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return CertificateInfo{}, err
	}
	certRaw := req.CertBytes
	if len(certRaw) == 0 && req.CertPEM != "" {
		certRaw = []byte(req.CertPEM)
	}
	chainRaw := req.ChainBytes
	if len(chainRaw) == 0 && req.ChainPEM != "" {
		chainRaw = []byte(req.ChainPEM)
	}
	keyRaw := req.KeyBytes
	if len(keyRaw) == 0 && req.KeyPEM != "" {
		keyRaw = []byte(req.KeyPEM)
	}

	id := "cert-" + randomHexID(4)
	isReplace := strings.EqualFold(strings.TrimSpace(req.Mode), "replace")
	if isReplace && strings.TrimSpace(req.TargetID) != "" {
		id = strings.TrimSpace(req.TargetID)
	}
	rec, err := parseAndValidateCertPair(id, req.Description, req.SetDefault, "imported", certRaw, chainRaw, keyRaw)
	if err != nil {
		return CertificateInfo{}, err
	}
	return m.saveStoredCertificate(rec, isReplace)
}

// CreateSelfSignedCertificate creates or replaces a PUQ-NAS Local CA self-signed certificate.
func (m *Manager) CreateSelfSignedCertificate(mode, targetID, description string, setDefault bool) (CertificateInfo, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return CertificateInfo{}, err
	}
	m.mu.Lock()
	hostname := m.hostname
	m.mu.Unlock()

	certPEM, keyPEM, err := installer.GenerateSelfSignedTLS(hostname)
	if err != nil {
		return CertificateInfo{}, err
	}
	id := "cert-" + randomHexID(4)
	isReplace := strings.EqualFold(strings.TrimSpace(mode), "replace")
	if isReplace && strings.TrimSpace(targetID) != "" {
		id = strings.TrimSpace(targetID)
	}
	if strings.TrimSpace(description) == "" {
		description = "PUQ-NAS Self-Signed Certificate"
	}
	rec, err := parseAndValidateCertPair(id, description, setDefault, "self_signed", certPEM, nil, keyPEM)
	if err != nil {
		return CertificateInfo{}, err
	}
	return m.saveStoredCertificate(rec, isReplace)
}

// EditCertificate updates description or default status for a certificate.
func (m *Manager) EditCertificate(id, description string, setDefault bool) (CertificateInfo, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return CertificateInfo{}, err
	}
	id = strings.TrimSpace(id)
	m.mu.Lock()
	if m.certsStore == nil {
		m.mu.Unlock()
		return CertificateInfo{}, errors.New("certificate store unavailable")
	}
	store := cloneCertificatesStore(*m.certsStore)
	m.mu.Unlock()

	idx := -1
	for i := range store.Certificates {
		if store.Certificates[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return CertificateInfo{}, fmt.Errorf("certificate %q not found", id)
	}
	if strings.TrimSpace(description) != "" {
		store.Certificates[idx].Description = strings.TrimSpace(description)
	}
	if setDefault {
		for i := range store.Certificates {
			store.Certificates[i].IsDefault = (i == idx)
		}
	}
	store = normalizeCertificatesStore(store)
	if err := m.persistCertificatesStore(store); err != nil {
		return CertificateInfo{}, err
	}
	return store.Certificates[idx].CertificateInfo, nil
}

// DeleteCertificate deletes a non-default certificate and rebinds any bound service to the default certificate.
func (m *Manager) DeleteCertificate(id string) error {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	m.mu.Lock()
	if m.certsStore == nil {
		m.mu.Unlock()
		return errors.New("certificate store unavailable")
	}
	store := cloneCertificatesStore(*m.certsStore)
	m.mu.Unlock()

	idx := -1
	defaultID := ""
	for i := range store.Certificates {
		if store.Certificates[i].IsDefault {
			defaultID = store.Certificates[i].ID
		}
		if store.Certificates[i].ID == id {
			idx = i
		}
	}
	if idx < 0 {
		return fmt.Errorf("certificate %q not found", id)
	}
	if store.Certificates[idx].IsDefault {
		return errors.New("cannot delete the default certificate; set another certificate as default first")
	}
	store.Certificates = slices.Delete(store.Certificates, idx, idx+1)
	for svcID, boundID := range store.Bindings {
		if boundID == id {
			store.Bindings[svcID] = defaultID
		}
	}
	store = normalizeCertificatesStore(store)
	return m.persistCertificatesStore(store)
}

// RenewCertificate renews a self-signed or Let's Encrypt certificate in place.
func (m *Manager) RenewCertificate(id string) (CertificateInfo, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return CertificateInfo{}, err
	}
	id = strings.TrimSpace(id)
	m.mu.Lock()
	if m.certsStore == nil {
		m.mu.Unlock()
		return CertificateInfo{}, errors.New("certificate store unavailable")
	}
	var target *storedCertificate
	for i := range m.certsStore.Certificates {
		if m.certsStore.Certificates[i].ID == id {
			cp := m.certsStore.Certificates[i]
			target = &cp
			break
		}
	}
	m.mu.Unlock()
	if target == nil {
		return CertificateInfo{}, fmt.Errorf("certificate %q not found", id)
	}
	switch target.Source {
	case "self_signed":
		return m.CreateSelfSignedCertificate("replace", target.ID, target.Description, target.IsDefault)
	case "lets_encrypt":
		if target.Domain == "" {
			return CertificateInfo{}, errors.New("certificate lacks Let's Encrypt domain metadata")
		}
		return m.RequestLetsEncryptCertificate(LetsEncryptRequest{
			Mode:        "replace",
			TargetID:    target.ID,
			Description: target.Description,
			SetDefault:  target.IsDefault,
			Domain:      target.Domain,
			Email:       target.Email,
			SANs:        target.SANs,
		})
	default:
		return CertificateInfo{}, errors.New("imported certificates must be replaced manually with new files")
	}
}

// UpdateCertificateBindings assigns installed certificates to NAS services and hot-syncs TLS files.
func (m *Manager) UpdateCertificateBindings(bindings map[string]string) ([]CertificateServiceBinding, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.certsStore == nil {
		m.mu.Unlock()
		return nil, errors.New("certificate store unavailable")
	}
	store := cloneCertificatesStore(*m.certsStore)
	m.mu.Unlock()

	validCerts := make(map[string]bool, len(store.Certificates))
	for _, c := range store.Certificates {
		validCerts[c.ID] = true
	}
	for svcID, certID := range bindings {
		if !validCerts[certID] {
			return nil, fmt.Errorf("unknown certificate %q for service %s", certID, svcID)
		}
		store.Bindings[svcID] = certID
	}
	store = normalizeCertificatesStore(store)
	if err := m.persistCertificatesStore(store); err != nil {
		return nil, err
	}
	var out []CertificateServiceBinding
	for _, svcMeta := range supportedCertificateServices() {
		out = append(out, CertificateServiceBinding{
			ServiceID:   svcMeta.ID,
			ServiceName: svcMeta.Name,
			CertID:      store.Bindings[svcMeta.ID],
		})
	}
	return out, nil
}

// ExportCertificateTarGz packages cert.pem, optional chain.pem, and optionally privkey.pem as a .tar.gz archive.
func (m *Manager) ExportCertificateTarGz(id string, includePrivateKey bool) ([]byte, string, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return nil, "", err
	}
	id = strings.TrimSpace(id)
	m.mu.Lock()
	var target *storedCertificate
	if m.certsStore != nil {
		for i := range m.certsStore.Certificates {
			if m.certsStore.Certificates[i].ID == id {
				cp := m.certsStore.Certificates[i]
				target = &cp
				break
			}
		}
	}
	m.mu.Unlock()
	if target == nil {
		return nil, "", fmt.Errorf("certificate %q not found", id)
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	addFile := func(name, content string, mode int64) error {
		hdr := &tar.Header{
			Name: name,
			Mode: mode,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write([]byte(content))
		return err
	}
	if err := addFile("cert.pem", target.CertPEM, 0o644); err != nil {
		return nil, "", err
	}
	if includePrivateKey {
		if err := addFile("privkey.pem", target.KeyPEM, 0o600); err != nil {
			return nil, "", err
		}
	}
	if strings.TrimSpace(target.ChainPEM) != "" {
		if err := addFile("chain.pem", target.ChainPEM, 0o644); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gz.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), fmt.Sprintf("puqnas-%s.tar.gz", id), nil
}

func (m *Manager) saveStoredCertificate(rec storedCertificate, isReplace bool) (CertificateInfo, error) {
	m.mu.Lock()
	if m.certsStore == nil {
		m.mu.Unlock()
		return CertificateInfo{}, errors.New("certificate store unavailable")
	}
	store := cloneCertificatesStore(*m.certsStore)
	m.mu.Unlock()

	if isReplace {
		replaced := false
		for i := range store.Certificates {
			if store.Certificates[i].ID == rec.ID {
				if store.Certificates[i].IsDefault {
					rec.IsDefault = true
				}
				store.Certificates[i] = rec
				replaced = true
				break
			}
		}
		if !replaced {
			return CertificateInfo{}, fmt.Errorf("target certificate %q not found", rec.ID)
		}
	} else {
		store.Certificates = append(store.Certificates, rec)
	}

	if rec.IsDefault {
		for i := range store.Certificates {
			store.Certificates[i].IsDefault = (store.Certificates[i].ID == rec.ID)
		}
	}
	store = normalizeCertificatesStore(store)
	if err := m.persistCertificatesStore(store); err != nil {
		return CertificateInfo{}, err
	}
	for _, c := range store.Certificates {
		if c.ID == rec.ID {
			return c.CertificateInfo, nil
		}
	}
	return rec.CertificateInfo, nil
}

func (m *Manager) persistCertificatesStore(store certificatesStore) error {
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	if err := m.WriteVaultFile(certsVaultFile, append(data, '\n')); err != nil {
		return err
	}
	m.mu.Lock()
	m.certsStore = &store
	m.certsLoaded = true
	m.mu.Unlock()
	m.syncActiveCertFiles(store)
	return nil
}

func (m *Manager) syncActiveCertFiles(store certificatesStore) {
	findCert := func(id string) *storedCertificate {
		for i := range store.Certificates {
			if store.Certificates[i].ID == id {
				return &store.Certificates[i]
			}
		}
		if len(store.Certificates) > 0 {
			return &store.Certificates[0]
		}
		return nil
	}
	fullChain := func(c *storedCertificate) string {
		if strings.TrimSpace(c.ChainPEM) != "" {
			return strings.TrimSpace(c.CertPEM) + "\n" + strings.TrimSpace(c.ChainPEM) + "\n"
		}
		return c.CertPEM
	}

	if webCert := findCert(store.Bindings["web_ui"]); webCert != nil {
		_ = os.MkdirAll(filepath.Dir(DefaultRunWebUICertPath), 0o755)
		_ = writeCertFileAtomic(DefaultRunWebUICertPath, []byte(fullChain(webCert)), 0o644)
		_ = writeCertFileAtomic(DefaultRunWebUIKeyPath, []byte(webCert.KeyPEM), 0o600)
		m.mu.Lock()
		md0Dir := m.MD0Dir
		m.mu.Unlock()
		if md0Dir != "" {
			_ = withMD0RW(md0Dir, func() error {
				tlsDir := filepath.Join(md0Dir, "config", "tls")
				if err := os.MkdirAll(tlsDir, 0o755); err != nil {
					return err
				}
				if err := writeCertFileAtomic(filepath.Join(tlsDir, "server.crt"), []byte(fullChain(webCert)), 0o644); err != nil {
					return err
				}
				return writeCertFileAtomic(filepath.Join(tlsDir, "server.key"), []byte(webCert.KeyPEM), 0o600)
			})
		}
	}

	if ftpCert := findCert(store.Bindings["ftps"]); ftpCert != nil {
		_ = os.MkdirAll(filepath.Dir(DefaultRunFTPSCertPath), 0o755)
		_ = writeCertFileAtomic(DefaultRunFTPSCertPath, []byte(fullChain(ftpCert)), 0o644)
		_ = writeCertFileAtomic(DefaultRunFTPSKeyPath, []byte(ftpCert.KeyPEM), 0o600)
	}
}

func writeCertFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func cloneCertificatesStore(s certificatesStore) certificatesStore {
	out := certificatesStore{
		Certificates: append([]storedCertificate(nil), s.Certificates...),
		Bindings:     make(map[string]string, len(s.Bindings)),
	}
	for k, v := range s.Bindings {
		out.Bindings[k] = v
	}
	return out
}

func randomHexID(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// RequestLetsEncryptCertificate issues a certificate from Let's Encrypt using ACMEv2 HTTP-01.
func (m *Manager) RequestLetsEncryptCertificate(req LetsEncryptRequest) (CertificateInfo, error) {
	if err := m.ensureCertificatesLoaded(); err != nil {
		return CertificateInfo{}, err
	}
	domain := strings.TrimSpace(strings.ToLower(req.Domain))
	if domain == "" {
		return CertificateInfo{}, errors.New("domain name is required")
	}
	email := strings.TrimSpace(req.Email)
	if email == "" || !strings.Contains(email, "@") {
		return CertificateInfo{}, errors.New("valid email address is required")
	}
	domains := []string{domain}
	for _, san := range req.SANs {
		s := strings.TrimSpace(strings.ToLower(san))
		if s != "" && !slices.Contains(domains, s) {
			domains = append(domains, s)
		}
	}

	certPEM, keyPEM, err := issueACMECertificateHTTP01(letsEncryptDirectory, email, domains)
	if err != nil {
		return CertificateInfo{}, err
	}
	id := "cert-" + randomHexID(4)
	isReplace := strings.EqualFold(strings.TrimSpace(req.Mode), "replace")
	if isReplace && strings.TrimSpace(req.TargetID) != "" {
		id = strings.TrimSpace(req.TargetID)
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = domain
	}
	rec, err := parseAndValidateCertPair(id, desc, req.SetDefault, "lets_encrypt", certPEM, nil, keyPEM)
	if err != nil {
		return CertificateInfo{}, err
	}
	rec.Domain = domain
	rec.Email = email
	return m.saveStoredCertificate(rec, isReplace)
}

type acmeDirectory struct {
	NewNonce   string `json:"newNonce"`
	NewAccount string `json:"newAccount"`
	NewOrder   string `json:"newOrder"`
}

func issueACMECertificateHTTP01(dirURL, email string, domains []string) (certPEM, keyPEM []byte, err error) {
	client := &http.Client{Timeout: 20 * time.Second}
	dirResp, err := client.Get(dirURL)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to Let's Encrypt ACME directory: %w (ensure public internet and TCP port 80 reachability)", err)
	}
	defer func() { _ = dirResp.Body.Close() }()
	var dir acmeDirectory
	if err := json.NewDecoder(io.LimitReader(dirResp.Body, 1<<20)).Decode(&dir); err != nil || dir.NewOrder == "" {
		return nil, nil, errors.New("invalid ACME directory response")
	}

	acctKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}

	tokensMu := sync.Mutex{}
	tokens := make(map[string]string)
	ln, err := net.Listen("tcp", ":80")
	if err != nil {
		return nil, nil, fmt.Errorf("ACME HTTP-01 requires TCP port 80 listener: %w", err)
	}
	httpSrv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			const prefix = "/.well-known/acme-challenge/"
			if !strings.HasPrefix(r.URL.Path, prefix) {
				http.NotFound(w, r)
				return
			}
			tok := strings.TrimPrefix(r.URL.Path, prefix)
			tokensMu.Lock()
			authz, ok := tokens[tok]
			tokensMu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, authz)
		}),
	}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = httpSrv.Shutdown(ctx)
		cancel()
	}()

	fetchNonce := func() (string, error) {
		resp, nErr := client.Head(dir.NewNonce)
		if nErr != nil {
			return "", nErr
		}
		_ = resp.Body.Close()
		return resp.Header.Get("Replay-Nonce"), nil
	}

	nonce, err := fetchNonce()
	if err != nil || nonce == "" {
		return nil, nil, fmt.Errorf("fetch ACME nonce: %v", err)
	}

	acctURL, nonce, err := acmeRegisterAccount(client, dir.NewAccount, nonce, acctKey, email)
	if err != nil {
		return nil, nil, err
	}

	var idents []map[string]string
	for _, d := range domains {
		idents = append(idents, map[string]string{"type": "dns", "value": d})
	}
	orderBody, orderRespHdr, nonce, err := acmeSignedPost(client, dir.NewOrder, nonce, acctURL, acctKey, map[string]any{
		"identifiers": idents,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create ACME order: %w", err)
	}
	orderURL := orderRespHdr.Get("Location")
	var order struct {
		Status         string   `json:"status"`
		Authorizations []string `json:"authorizations"`
		Finalize       string   `json:"finalize"`
		Certificate    string   `json:"certificate"`
	}
	if err := json.Unmarshal(orderBody, &order); err != nil {
		return nil, nil, err
	}

	thumbprint := acmeJWKThumbprint(&acctKey.PublicKey)
	for _, authURL := range order.Authorizations {
		authBody, _, nextNonce, aErr := acmeSignedPost(client, authURL, nonce, acctURL, acctKey, nil)
		nonce = nextNonce
		if aErr != nil {
			return nil, nil, aErr
		}
		var authObj struct {
			Status     string `json:"status"`
			Challenges []struct {
				Type   string `json:"type"`
				URL    string `json:"url"`
				Token  string `json:"token"`
				Status string `json:"status"`
			} `json:"challenges"`
		}
		if err := json.Unmarshal(authBody, &authObj); err != nil {
			return nil, nil, err
		}
		if authObj.Status == "valid" {
			continue
		}
		var httpChalURL, httpChalTok string
		for _, ch := range authObj.Challenges {
			if ch.Type == "http-01" {
				httpChalURL = ch.URL
				httpChalTok = ch.Token
				break
			}
		}
		if httpChalURL == "" {
			return nil, nil, errors.New("ACME authorization lacks http-01 challenge")
		}
		tokensMu.Lock()
		tokens[httpChalTok] = httpChalTok + "." + thumbprint
		tokensMu.Unlock()
		_, _, nonce, err = acmeSignedPost(client, httpChalURL, nonce, acctURL, acctKey, map[string]any{})
		if err != nil {
			return nil, nil, fmt.Errorf("trigger http-01 challenge: %w", err)
		}
		for i := 0; i < 15; i++ {
			time.Sleep(2 * time.Second)
			pollBody, _, nextN, pErr := acmeSignedPost(client, authURL, nonce, acctURL, acctKey, nil)
			nonce = nextN
			if pErr != nil {
				return nil, nil, pErr
			}
			var st struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(pollBody, &st)
			if st.Status == "valid" {
				break
			}
			if st.Status == "invalid" {
				return nil, nil, errors.New("Let's Encrypt domain HTTP-01 validation failed; verify DNS and public port 80 forwarding")
			}
		}
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: domains[0]},
		DNSNames: domains,
	}, leafKey)
	if err != nil {
		return nil, nil, err
	}
	finBody, _, nonce, err := acmeSignedPost(client, order.Finalize, nonce, acctURL, acctKey, map[string]any{
		"csr": base64.RawURLEncoding.EncodeToString(csrDER),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("finalize ACME order: %w", err)
	}
	_ = json.Unmarshal(finBody, &order)
	for i := 0; i < 15 && order.Certificate == ""; i++ {
		time.Sleep(2 * time.Second)
		pollBody, _, nextN, pErr := acmeSignedPost(client, orderURL, nonce, acctURL, acctKey, nil)
		nonce = nextN
		if pErr != nil {
			return nil, nil, pErr
		}
		_ = json.Unmarshal(pollBody, &order)
	}
	if order.Certificate == "" {
		return nil, nil, errors.New("ACME order did not yield certificate URL")
	}
	certBytes, _, _, err := acmeSignedPost(client, order.Certificate, nonce, acctURL, acctKey, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("download ACME certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return nil, nil, err
	}
	keyOut := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certBytes, keyOut, nil
}

func acmeJWK(pub *ecdsa.PublicKey) map[string]string {
	xBytes := pub.X.FillBytes(make([]byte, 32))
	yBytes := pub.Y.FillBytes(make([]byte, 32))
	return map[string]string{
		"crv": "P-256",
		"kty": "EC",
		"x":   base64.RawURLEncoding.EncodeToString(xBytes),
		"y":   base64.RawURLEncoding.EncodeToString(yBytes),
	}
}

func acmeJWKThumbprint(pub *ecdsa.PublicKey) string {
	jwk := acmeJWK(pub)
	canon := fmt.Sprintf(`{"crv":%q,"kty":%q,"x":%q,"y":%q}`, jwk["crv"], jwk["kty"], jwk["x"], jwk["y"])
	sum := sha256.Sum256([]byte(canon))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func acmeRegisterAccount(client *http.Client, url, nonce string, key *ecdsa.PrivateKey, email string) (acctURL, nextNonce string, err error) {
	body, hdr, nextNonce, err := acmeSignedPost(client, url, nonce, "", key, map[string]any{
		"termsOfServiceAgreed": true,
		"contact":              []string{"mailto:" + email},
	})
	_ = body
	if err != nil {
		return "", nextNonce, fmt.Errorf("register ACME account: %w", err)
	}
	acctURL = hdr.Get("Location")
	if acctURL == "" {
		return "", nextNonce, errors.New("ACME account registration returned no Location header")
	}
	return acctURL, nextNonce, nil
}

func acmeSignedPost(client *http.Client, targetURL, nonce, kid string, key *ecdsa.PrivateKey, payload any) ([]byte, http.Header, string, error) {
	prot := map[string]any{
		"alg":   "ES256",
		"nonce": nonce,
		"url":   targetURL,
	}
	if kid != "" {
		prot["kid"] = kid
	} else {
		prot["jwk"] = acmeJWK(&key.PublicKey)
	}
	protJSON, _ := json.Marshal(prot)
	protB64 := base64.RawURLEncoding.EncodeToString(protJSON)

	payloadB64 := ""
	if payload != nil {
		pJSON, _ := json.Marshal(payload)
		payloadB64 = base64.RawURLEncoding.EncodeToString(pJSON)
	}
	signingInput := protB64 + "." + payloadB64
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, nil, nonce, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])

	jws, _ := json.Marshal(map[string]string{
		"protected": protB64,
		"payload":   payloadB64,
		"signature": base64.RawURLEncoding.EncodeToString(sig),
	})
	req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(jws))
	if err != nil {
		return nil, nil, nonce, err
	}
	req.Header.Set("Content-Type", "application/jose+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, nonce, err
	}
	defer func() { _ = resp.Body.Close() }()
	nextNonce := resp.Header.Get("Replay-Nonce")
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 300 {
		return raw, resp.Header, nextNonce, fmt.Errorf("ACME HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, resp.Header, nextNonce, nil
}

// Keep unused math/big import guard satisfied if needed.
var _ = big.NewInt
var _ crypto.Signer = (*ecdsa.PrivateKey)(nil)
