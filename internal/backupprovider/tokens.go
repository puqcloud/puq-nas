// SPDX-License-Identifier: GPL-3.0-or-later

package backupprovider

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const tokensVaultFile = "backup-provider-tokens.json"

// VaultStore abstracts encrypted vault.luks file persistence.
type VaultStore interface {
	ReadVaultFile(relPath string) ([]byte, error)
	WriteVaultFile(relPath string, data []byte) error
}

type storedToken struct {
	BackupTokenInfo
	TokenHash string `json:"token_hash"`
}

type tokenVaultPayload struct {
	Tokens []storedToken `json:"tokens"`
}

// TokenStore manages SHA-256 hashed Bearer API tokens for remote_puqnas_api access.
type TokenStore struct {
	mu           sync.Mutex
	vault        VaultStore
	certPath     string
	loaded       bool
	cached       tokenVaultPayload
	lastSavedAt  time.Time
	saveInFlight bool
}

// NewTokenStore creates a TokenStore backed by VaultStore and an optional TLS cert file path.
func NewTokenStore(vault VaultStore, certPath string) *TokenStore {
	if strings.TrimSpace(certPath) == "" {
		certPath = "/mnt/md0/config/tls/server.crt"
	}
	return &TokenStore{vault: vault, certPath: certPath}
}

// ServerTLSSHA256 reads the active gateway leaf certificate and returns "SHA256:<hex>".
func (ts *TokenStore) ServerTLSSHA256() string {
	raw, err := os.ReadFile(ts.certPath)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return "SHA256:" + strings.ToUpper(hex.EncodeToString(sum[:]))
}

func (ts *TokenStore) loadLocked() (tokenVaultPayload, error) {
	if ts.loaded {
		return tokenVaultPayload{Tokens: append([]storedToken(nil), ts.cached.Tokens...)}, nil
	}
	if ts.vault == nil {
		return tokenVaultPayload{}, errors.New("vault store unavailable")
	}
	raw, err := ts.vault.ReadVaultFile(tokensVaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "no such file") {
			ts.loaded = true
			ts.cached = tokenVaultPayload{}
			return tokenVaultPayload{}, nil
		}
		return tokenVaultPayload{}, err
	}
	var payload tokenVaultPayload
	if len(raw) == 0 {
		ts.loaded = true
		ts.cached = payload
		return payload, nil
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return tokenVaultPayload{}, err
	}
	ts.loaded = true
	ts.cached = tokenVaultPayload{Tokens: append([]storedToken(nil), payload.Tokens...)}
	return payload, nil
}

func (ts *TokenStore) saveLocked(payload tokenVaultPayload) error {
	if ts.vault == nil {
		return errors.New("vault store unavailable")
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if err := ts.vault.WriteVaultFile(tokensVaultFile, raw); err != nil {
		return err
	}
	ts.loaded = true
	ts.cached = tokenVaultPayload{Tokens: append([]storedToken(nil), payload.Tokens...)}
	ts.lastSavedAt = time.Now()
	return nil
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// IssueToken creates a new long-lived Bearer token, persists its SHA-256 hash, and returns the plaintext token once.
func (ts *TokenStore) IssueToken(clientName, createdBy string) (BackupTokenInfo, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return BackupTokenInfo{}, "", err
	}
	plain := "puqbp_" + hex.EncodeToString(raw[:])
	var idBytes [6]byte
	_, _ = rand.Read(idBytes[:])
	id := "bpt-" + hex.EncodeToString(idBytes[:])

	cn := strings.TrimSpace(clientName)
	if cn == "" {
		cn = "Backup Center"
	}
	cb := strings.TrimSpace(createdBy)
	if cb == "" {
		cb = "admin"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec := storedToken{
		BackupTokenInfo: BackupTokenInfo{
			ID:          id,
			ClientName:  cn,
			CreatedBy:   cb,
			TokenPrefix: plain[:14] + "...",
			CreatedAt:   now,
		},
		TokenHash: hashToken(plain),
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	payload, err := ts.loadLocked()
	if err != nil {
		return BackupTokenInfo{}, "", err
	}
	payload.Tokens = append(payload.Tokens, rec)
	if err := ts.saveLocked(payload); err != nil {
		return BackupTokenInfo{}, "", err
	}
	return rec.BackupTokenInfo, plain, nil
}

// ListTokens returns all issued tokens without secret hashes.
func (ts *TokenStore) ListTokens() ([]BackupTokenInfo, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	payload, err := ts.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make([]BackupTokenInfo, 0, len(payload.Tokens))
	for _, t := range payload.Tokens {
		out = append(out, t.BackupTokenInfo)
	}
	return out, nil
}

// RevokeToken deletes a token by ID.
func (ts *TokenStore) RevokeToken(id string) error {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return errors.New("token id is required")
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	payload, err := ts.loadLocked()
	if err != nil {
		return err
	}
	filtered := make([]storedToken, 0, len(payload.Tokens))
	found := false
	for _, t := range payload.Tokens {
		if t.ID == cleanID {
			found = true
			continue
		}
		filtered = append(filtered, t)
	}
	if !found {
		return fmt.Errorf("token %q not found", cleanID)
	}
	payload.Tokens = filtered
	return ts.saveLocked(payload)
}

// ValidateBearer verifies an Authorization Bearer token and updates last_used_at.
func (ts *TokenStore) ValidateBearer(rawToken string) (BackupTokenInfo, bool) {
	tok := strings.TrimSpace(rawToken)
	if !strings.HasPrefix(tok, "puqbp_") || len(tok) < 20 {
		return BackupTokenInfo{}, false
	}
	wantHash := hashToken(tok)

	ts.mu.Lock()
	defer ts.mu.Unlock()
	payload, err := ts.loadLocked()
	if err != nil {
		return BackupTokenInfo{}, false
	}
	matchedIdx := -1
	for i, t := range payload.Tokens {
		if subtle.ConstantTimeCompare([]byte(t.TokenHash), []byte(wantHash)) == 1 {
			matchedIdx = i
			break
		}
	}
	if matchedIdx < 0 {
		return BackupTokenInfo{}, false
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ts.cached.Tokens[matchedIdx].LastUsedAt = now
	info := ts.cached.Tokens[matchedIdx].BackupTokenInfo
	// Persist last_used_at asynchronously at most once every 5 minutes so ValidateBearer stays sub-millisecond.
	if !ts.saveInFlight && (ts.lastSavedAt.IsZero() || time.Since(ts.lastSavedAt) > 5*time.Minute) {
		ts.saveInFlight = true
		snapshot := tokenVaultPayload{Tokens: append([]storedToken(nil), ts.cached.Tokens...)}
		go func() {
			ts.mu.Lock()
			defer func() {
				ts.saveInFlight = false
				ts.mu.Unlock()
			}()
			_ = ts.saveLocked(snapshot)
		}()
	}
	return info, true
}
