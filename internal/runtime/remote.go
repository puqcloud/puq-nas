// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

// DefaultSystemSocket is the Unix domain socket exposed by the system service.
const DefaultSystemSocket = "/run/puqnas/sockets/system.sock"

// SystemClient talks to puqnas-system over a Unix domain socket for vault, key, and session operations.
type SystemClient struct {
	httpClient *http.Client
	socketPath string
}

// NewSystemClient constructs a SystemClient targeting socketPath.
func NewSystemClient(socketPath string) *SystemClient {
	if socketPath == "" {
		socketPath = DefaultSystemSocket
	}
	return &SystemClient{
		httpClient: svc.NewUnixHTTPClient(socketPath, 90*time.Second),
		socketPath: socketPath,
	}
}

// ValidateSessionInfo verifies a session token with puqnas-system and returns full RBAC session metadata.
func (c *SystemClient) ValidateSessionInfo(token string) ValidatedSession {
	return c.ValidateSessionInfoWithIP(token, "")
}

// ValidateSessionInfoWithIP verifies a session token and optional client IP with puqnas-system.
func (c *SystemClient) ValidateSessionInfoWithIP(token, clientIP string) ValidatedSession {
	if token == "" {
		return ValidatedSession{}
	}
	req, err := http.NewRequest(http.MethodGet, "http://unix/internal/v1/session/validate", nil)
	if err != nil {
		return ValidatedSession{}
	}
	req.Header.Set("X-Session-Token", token)
	if clientIP != "" {
		req.Header.Set("X-PUQ-Client-IP", clientIP)
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return ValidatedSession{}
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return ValidatedSession{}
	}
	var payload ValidatedSession
	if json.NewDecoder(io.LimitReader(res.Body, 32*1024)).Decode(&payload) != nil || !payload.Authenticated {
		return ValidatedSession{}
	}
	return payload
}

// ResolvePeerUIDSession maps a local SO_PEERCRED UID to a PUQ-NAS RBAC session via puqnas-system.
func (c *SystemClient) ResolvePeerUIDSession(uid int) ValidatedSession {
	if uid < 0 {
		return ValidatedSession{}
	}
	req, err := http.NewRequest(http.MethodGet, "http://unix/internal/v1/session/peer-uid?uid="+strconv.Itoa(uid), nil)
	if err != nil {
		return ValidatedSession{}
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return ValidatedSession{}
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return ValidatedSession{}
	}
	var payload ValidatedSession
	if json.NewDecoder(io.LimitReader(res.Body, 32*1024)).Decode(&payload) != nil || !payload.Authenticated {
		return ValidatedSession{}
	}
	return payload
}

// ValidateSession verifies a session token with puqnas-system.
func (c *SystemClient) ValidateSession(token string) (username string, mustChange bool, ok bool) {
	vs := c.ValidateSessionInfo(token)
	return vs.Username, vs.MustChangePassword, vs.Authenticated
}

// VerifyPassword verifies a user's password via puqnas-system.
func (c *SystemClient) VerifyPassword(username, password string) bool {
	body, _ := json.Marshal(map[string]string{
		"username": username,
		"password": password,
	})
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/auth/verify-password", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return false
	}
	var payload struct {
		Valid bool `json:"valid"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4*1024)).Decode(&payload) != nil {
		return false
	}
	return payload.Valid
}

// MasterKey retrieves the Stage 2 master key from puqnas-system.
func (c *SystemClient) MasterKey() (string, bool) {
	req, err := http.NewRequest(http.MethodGet, "http://unix/internal/v1/vault/key", nil)
	if err != nil {
		return "", false
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", false
	}
	var payload struct {
		Locked    bool   `json:"locked"`
		MasterKey string `json:"master_key"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 16*1024)).Decode(&payload) != nil {
		return "", false
	}
	if payload.Locked || payload.MasterKey == "" {
		return "", false
	}
	return payload.MasterKey, true
}

func extractRemoteErrorMessage(raw []byte, statusCode int) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return http.StatusText(statusCode)
	}
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &payload) == nil && strings.TrimSpace(payload.Error) != "" {
		return strings.TrimSpace(payload.Error)
	}
	return trimmed
}

// ReadVaultFile reads config-enc/<relPath> via puqnas-system.
func (c *SystemClient) ReadVaultFile(relPath string) ([]byte, error) {
	target := "http://unix/internal/v1/vault/file?path=" + url.QueryEscape(relPath)
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return nil, &os.PathError{Op: "open", Path: relPath, Err: os.ErrNotExist}
	}
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return nil, fmt.Errorf("remote vault read %s HTTP %d: %s", relPath, res.StatusCode, extractRemoteErrorMessage(raw, res.StatusCode))
	}
	return io.ReadAll(io.LimitReader(res.Body, 16<<20))
}

// WriteVaultFile writes config-enc/<relPath> via puqnas-system.
func (c *SystemClient) WriteVaultFile(relPath string, data []byte) error {
	target := "http://unix/internal/v1/vault/file?path=" + url.QueryEscape(relPath)
	req, err := http.NewRequest(http.MethodPut, target, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return errors.New(extractRemoteErrorMessage(raw, res.StatusCode))
	}
	return nil
}

// WriteVaultFiles atomically writes multiple config-enc/<relPath> files in a single vault.luks mount cycle.
func (c *SystemClient) WriteVaultFiles(files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}
	body, err := json.Marshal(files)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPut, "http://unix/internal/v1/vault/files", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		for k, v := range files {
			if werr := c.WriteVaultFile(k, v); werr != nil {
				return werr
			}
		}
		return nil
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8*1024))
		return errors.New(extractRemoteErrorMessage(raw, res.StatusCode))
	}
	return nil
}

// NewRemoteManager builds a runtime.Manager facade delegating vault, key, and auth checks to puqnas-system over UDS.
func NewRemoteManager(md0Dir, systemSock string) *Manager {
	if md0Dir == "" {
		md0Dir = "/mnt/md0"
	}
	client := NewSystemClient(systemSock)
	return &Manager{
		MD0Dir:              md0Dir,
		VaultMountDir:       "/mnt/vault",
		locked:              false,
		remoteMode:           true,
		purgeFolderPermsHook: client.PurgeSharedFolderPermissions,
		seedAppPermsHook:     client.SeedAppEndpointPermissions,
		purgeAppPermsHook:    client.PurgeAppEndpointPermissions,
		masterKeyHook:           client.MasterKey,
		vaultReadHook:           client.ReadVaultFile,
		vaultWriteHook:          client.WriteVaultFile,
		vaultWriteBatchHook:     client.WriteVaultFiles,
		validateSessionHook:     client.ValidateSession,
		validateSessionInfoHook: client.ValidateSessionInfo,
		verifyPasswordHook:      client.VerifyPassword,
	}
}

// PurgeSharedFolderPermissions asks puqnas-system over UDS to purge deleted/stale shared folder permissions.
func (c *SystemClient) PurgeSharedFolderPermissions(deletedID string, validFolderIDs []string) error {
	body, err := json.Marshal(map[string]any{
		"deleted_id":       deletedID,
		"valid_folder_ids": validFolderIDs,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/identity/purge-folder-perms", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("internal purge folder perms failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// SeedAppEndpointPermissions asks puqnas-system over UDS to seed default per-endpoint permissions for appID.
func (c *SystemClient) SeedAppEndpointPermissions(appID string, endpoints []AppEndpointSeed) error {
	body, err := json.Marshal(map[string]any{
		"app_id":    appID,
		"endpoints": endpoints,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/identity/seed-app-perms", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("internal seed app perms failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// PurgeAppEndpointPermissions asks puqnas-system over UDS to remove all per-endpoint permissions for appID.
func (c *SystemClient) PurgeAppEndpointPermissions(appID string) error {
	body, err := json.Marshal(map[string]any{
		"app_id": appID,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix/internal/v1/identity/purge-app-perms", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("internal purge app perms failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}
