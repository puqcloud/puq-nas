// SPDX-License-Identifier: GPL-3.0-or-later

package remotestorage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/fsutil"
	"github.com/puqcloud/puq-nas/internal/secrets"
)

// AddRequest creates or updates a remote storage entry.
type AddRequest struct {
	ID              string   `json:"id,omitempty"`
	Name            string   `json:"name"`
	Type            Type     `json:"type"`
	Enabled         *bool    `json:"enabled,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	VMMContentTypes []string `json:"vmm_content_types,omitempty"`
	CMContentTypes  []string `json:"cm_content_types,omitempty"`
	FileAccess      string   `json:"file_access,omitempty"`
	Server          string   `json:"server"`
	Export          string   `json:"export,omitempty"`
	NFSVersion      string   `json:"nfs_version,omitempty"`
	Datastore       string   `json:"datastore,omitempty"`
	Namespace       string   `json:"namespace,omitempty"`
	AuthID          string   `json:"auth_id,omitempty"`
	Secret          string   `json:"secret,omitempty"`
	Fingerprint     string   `json:"fingerprint,omitempty"`
	Share           string   `json:"share,omitempty"`
	Domain          string   `json:"domain,omitempty"`
	Port            int      `json:"port,omitempty"`
	Username        string   `json:"username,omitempty"`
	Bucket          string   `json:"bucket,omitempty"`
	Prefix          string   `json:"prefix,omitempty"`
	Region          string   `json:"region,omitempty"`
	Endpoint        string   `json:"endpoint,omitempty"`
	UseSSL          *bool    `json:"use_ssl,omitempty"`
	MountPath       string   `json:"mount_path,omitempty"`
}

func isMountableRemoteType(t Type) bool {
	return t == TypeNFS || t == TypeSMB
}

func isValidRemoteType(t Type) bool {
	return t == TypeNFS || t == TypePBS || t == TypeSMB || t == TypeSFTP || t == TypeS3
}

// NormalizeScopes returns deduplicated valid consumer scopes for t.
func NormalizeScopes(t Type, in []string) []string {
	seen := make(map[string]bool, 3)
	out := make([]string, 0, 3)
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case ScopeFiles:
			if t == TypePBS || t == TypeS3 {
				continue
			}
		case ScopeVMM, ScopeContainers:
			if t != TypeNFS && t != TypePBS {
				continue
			}
		case ScopeBackup:
		default:
			continue
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		if t == TypePBS {
			return []string{ScopeVMM}
		}
		if t == TypeS3 || t == TypeSFTP {
			return []string{ScopeBackup}
		}
		return []string{ScopeFiles}
	}
	return out
}

// NormalizeVMMContentTypes returns valid VMM content types for t.
func NormalizeVMMContentTypes(t Type, in []string) []string {
	if t == TypePBS {
		return []string{"backup"}
	}
	seen := make(map[string]bool, 3)
	out := make([]string, 0, 3)
	for _, c := range in {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "images" && c != "iso" && c != "backup" {
			continue
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return []string{"images", "iso", "backup"}
	}
	return out
}

// NormalizeCMContentTypes returns valid Container Manager content types for t.
func NormalizeCMContentTypes(t Type, in []string) []string {
	if t == TypePBS {
		return []string{"backup"}
	}
	seen := make(map[string]bool, 3)
	out := make([]string, 0, 3)
	for _, c := range in {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "projects" && c != "volumes" && c != "backup" {
			continue
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return []string{"projects", "volumes", "backup"}
	}
	return out
}

// NormalizeFileAccess returns a valid File Manager permission mode for remote NFS shares.
func NormalizeFileAccess(in string) string {
	switch strings.ToLower(strings.TrimSpace(in)) {
	case FileAccessAdminRO:
		return FileAccessAdminRO
	case FileAccessAllRW:
		return FileAccessAllRW
	case FileAccessAllRO:
		return FileAccessAllRO
	default:
		return FileAccessAdminRW
	}
}

// Manager manages registered remote storage targets, credentials, and cached health telemetry.
type Manager struct {
	mu        sync.RWMutex
	cfgPath   string
	mountRoot string
	readHook  func() ([]byte, error)
	writeHook func([]byte) error
	secrets   *secrets.Store
	providers map[Type]Provider
	configs   map[string]Config
	health    map[string]Usage
	checkedAt map[string]string
}

// NewManager initializes the remote storage registry backed by cfgPath and secStore.
func NewManager(cfgPath, mountRoot string, secStore *secrets.Store, providers ...Provider) (*Manager, error) {
	return NewManagerWithVault(cfgPath, mountRoot, secStore, nil, nil, providers...)
}

// NewManagerWithVault initializes the remote storage registry backed by vault read/write hooks or cfgPath fallback.
func NewManagerWithVault(cfgPath, mountRoot string, secStore *secrets.Store, readHook func() ([]byte, error), writeHook func([]byte) error, providers ...Provider) (*Manager, error) {
	if strings.TrimSpace(cfgPath) == "" && readHook == nil {
		return nil, errors.New("remotestorage config path is required")
	}
	if strings.TrimSpace(mountRoot) == "" {
		mountRoot = "/mnt/puq-remote"
	}
	m := &Manager{
		cfgPath:   filepath.Clean(cfgPath),
		mountRoot: filepath.Clean(mountRoot),
		readHook:  readHook,
		writeHook: writeHook,
		secrets:   secStore,
		providers: make(map[Type]Provider),
		configs:   make(map[string]Config),
		health:    make(map[string]Usage),
		checkedAt: make(map[string]string),
	}
	for _, p := range providers {
		if p != nil {
			m.providers[p.Type()] = p
		}
	}
	var raw []byte
	if readHook != nil {
		var err error
		raw, err = readHook()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read remote storage vault: %w", err)
		}
	} else if m.cfgPath != "" && m.cfgPath != "." {
		var err error
		raw, err = os.ReadFile(m.cfgPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read remote storage config: %w", err)
		}
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		var list []Config
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("parse remote storage config JSON: %w", err)
		}
		for _, c := range list {
			if c.ID != "" {
				c.Scopes = NormalizeScopes(c.Type, c.Scopes)
				c.VMMContentTypes = NormalizeVMMContentTypes(c.Type, c.VMMContentTypes)
				c.CMContentTypes = NormalizeCMContentTypes(c.Type, c.CMContentTypes)
				c.FileAccess = NormalizeFileAccess(c.FileAccess)
				m.configs[c.ID] = c
			}
		}
	}
	return m, nil
}

// List returns all configured remote storage targets paired with their latest non-blocking cached health.
func (m *Manager) List() []Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Status, 0, len(m.configs))
	for _, c := range m.configs {
		if m.secrets != nil {
			_, c.HasSecret = m.secrets.Get(secretKey(c.ID))
		}
		out = append(out, Status{
			Config:        c,
			Usage:         m.health[c.ID],
			LastCheckedAt: m.checkedAt[c.ID],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns a single remote storage target and its cached status.
func (m *Manager) Get(id string) (Status, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.configs[id]
	if !ok {
		return Status{}, false
	}
	if m.secrets != nil {
		_, c.HasSecret = m.secrets.Get(secretKey(c.ID))
	}
	return Status{
		Config:        c,
		Usage:         m.health[c.ID],
		LastCheckedAt: m.checkedAt[c.ID],
	}, true
}

// Add registers a new remote storage target (NFS or PBS), stores its secret safely, and mounts if enabled.
func (m *Manager) Add(ctx context.Context, req AddRequest) (Status, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return Status{}, errors.New("name is required")
	}
	if !isValidRemoteType(req.Type) {
		return Status{}, fmt.Errorf("unsupported remote storage type %q", req.Type)
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = newID("rs")
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	mountPath := strings.TrimSpace(req.MountPath)
	if isMountableRemoteType(req.Type) && mountPath == "" {
		mountPath = filepath.Join(m.mountRoot, id)
	}
	server := strings.TrimSpace(req.Server)
	if server == "" && req.Type == TypeS3 {
		server = strings.TrimSpace(req.Endpoint)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	cfg := Config{
		ID:              id,
		Name:            name,
		Type:            req.Type,
		Enabled:         enabled,
		Scopes:          NormalizeScopes(req.Type, req.Scopes),
		VMMContentTypes: NormalizeVMMContentTypes(req.Type, req.VMMContentTypes),
		CMContentTypes:  NormalizeCMContentTypes(req.Type, req.CMContentTypes),
		FileAccess:      NormalizeFileAccess(req.FileAccess),
		Server:          server,
		Export:          strings.TrimSpace(req.Export),
		NFSVersion:      strings.TrimSpace(req.NFSVersion),
		Datastore:       strings.TrimSpace(req.Datastore),
		Namespace:       strings.TrimSpace(req.Namespace),
		AuthID:          strings.TrimSpace(req.AuthID),
		Fingerprint:     strings.TrimSpace(req.Fingerprint),
		Share:           strings.TrimSpace(req.Share),
		Domain:          strings.TrimSpace(req.Domain),
		Port:            req.Port,
		Username:        strings.TrimSpace(req.Username),
		Bucket:          strings.TrimSpace(req.Bucket),
		Prefix:          strings.TrimSpace(req.Prefix),
		Region:          strings.TrimSpace(req.Region),
		Endpoint:        strings.TrimSpace(req.Endpoint),
		UseSSL:          req.UseSSL,
		MountPath:       mountPath,
		HasSecret:       strings.TrimSpace(req.Secret) != "",
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if m.secrets != nil && strings.TrimSpace(req.Secret) != "" {
		if err := m.secrets.Set(secretKey(id), req.Secret); err != nil {
			return Status{}, err
		}
	}

	m.mu.Lock()
	m.configs[id] = cfg
	err := m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return Status{}, err
	}

	if cfg.Enabled && isMountableRemoteType(cfg.Type) {
		_ = m.mountProvider(ctx, cfg)
	}
	m.RefreshOne(ctx, id)
	st, _ := m.Get(id)
	return st, nil
}

// Update modifies an existing remote storage target, handling NFS remounting when connection settings change.
func (m *Manager) Update(ctx context.Context, id string, req AddRequest) (Status, error) {
	m.mu.RLock()
	prev, ok := m.configs[id]
	m.mu.RUnlock()
	if !ok {
		return Status{}, os.ErrNotExist
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return Status{}, errors.New("name is required")
	}
	srv := strings.TrimSpace(req.Server)
	if srv == "" && prev.Type != TypeS3 {
		return Status{}, errors.New("server is required")
	}
	if srv == "" && prev.Type == TypeS3 {
		srv = strings.TrimSpace(req.Endpoint)
	}
	enabled := prev.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	mountPath := prev.MountPath
	if isMountableRemoteType(prev.Type) && mountPath == "" {
		mountPath = filepath.Join(m.mountRoot, id)
	}
	if strings.TrimSpace(req.Secret) != "" && m.secrets != nil {
		if err := m.secrets.Set(secretKey(id), req.Secret); err != nil {
			return Status{}, err
		}
	}
	hasSecret := prev.HasSecret
	if m.secrets != nil {
		_, hasSecret = m.secrets.Get(secretKey(id))
	}

	next := Config{
		ID:              id,
		Name:            name,
		Type:            prev.Type,
		Enabled:         enabled,
		Scopes:          NormalizeScopes(prev.Type, req.Scopes),
		VMMContentTypes: NormalizeVMMContentTypes(prev.Type, req.VMMContentTypes),
		CMContentTypes:  NormalizeCMContentTypes(prev.Type, req.CMContentTypes),
		FileAccess:      NormalizeFileAccess(req.FileAccess),
		Server:          srv,
		Export:          strings.TrimSpace(req.Export),
		NFSVersion:      strings.TrimSpace(req.NFSVersion),
		Datastore:       strings.TrimSpace(req.Datastore),
		Namespace:       strings.TrimSpace(req.Namespace),
		AuthID:          strings.TrimSpace(req.AuthID),
		Fingerprint:     strings.TrimSpace(req.Fingerprint),
		Share:           strings.TrimSpace(req.Share),
		Domain:          strings.TrimSpace(req.Domain),
		Port:            req.Port,
		Username:        strings.TrimSpace(req.Username),
		Bucket:          strings.TrimSpace(req.Bucket),
		Prefix:          strings.TrimSpace(req.Prefix),
		Region:          strings.TrimSpace(req.Region),
		Endpoint:        strings.TrimSpace(req.Endpoint),
		UseSSL:          req.UseSSL,
		MountPath:       mountPath,
		HasSecret:       hasSecret,
		CreatedAt:       prev.CreatedAt,
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
	}

	needRemount := isMountableRemoteType(prev.Type) && (prev.Server != next.Server || prev.Export != next.Export || prev.Share != next.Share || prev.NFSVersion != next.NFSVersion || prev.Enabled != next.Enabled)
	if needRemount {
		if prov := m.providers[prev.Type]; prov != nil {
			_ = prov.Unmount(ctx, prev)
		}
	}

	m.mu.Lock()
	m.configs[id] = next
	err := m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return Status{}, err
	}

	if next.Enabled && isMountableRemoteType(next.Type) {
		_ = m.mountProvider(ctx, next)
	}
	m.RefreshOne(ctx, id)
	st, _ := m.Get(id)
	return st, nil
}

// UpsertFromExternal imports or updates a remote storage target originating from VMM without clobbering existing non-VMM scopes.
func (m *Manager) UpsertFromExternal(ctx context.Context, req AddRequest, skipMount bool) (Status, bool, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return Status{}, false, errors.New("external remote storage id is required")
	}
	if req.Type != TypeNFS && req.Type != TypePBS {
		return Status{}, false, fmt.Errorf("unsupported remote storage type %q", req.Type)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = id
	}
	if strings.TrimSpace(req.Secret) != "" && m.secrets != nil {
		if err := m.secrets.Set(secretKey(id), req.Secret); err != nil {
			return Status{}, false, err
		}
	}

	m.mu.Lock()
	prev, exists := m.configs[id]
	now := time.Now().UTC().Format(time.RFC3339)
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	var mergedScopes []string
	if exists {
		mergedScopes = append([]string(nil), prev.Scopes...)
		if !slices.Contains(mergedScopes, ScopeVMM) {
			mergedScopes = append(mergedScopes, ScopeVMM)
		}
	} else {
		if len(req.Scopes) > 0 {
			mergedScopes = NormalizeScopes(req.Type, req.Scopes)
		} else {
			mergedScopes = []string{ScopeVMM}
		}
	}

	mountPath := strings.TrimSpace(req.MountPath)
	if exists && prev.MountPath != "" {
		if _, mounted := IsMountPoint(prev.MountPath); mounted || mountPath == "" {
			mountPath = prev.MountPath
		}
	}
	if req.Type == TypeNFS && mountPath == "" {
		mountPath = filepath.Join(m.mountRoot, id)
	}

	hasSecret := strings.TrimSpace(req.Secret) != ""
	if m.secrets != nil {
		if _, ok := m.secrets.Get(secretKey(id)); ok {
			hasSecret = true
		}
	}

	fileAccess := NormalizeFileAccess(req.FileAccess)
	if exists && strings.TrimSpace(req.FileAccess) == "" {
		fileAccess = NormalizeFileAccess(prev.FileAccess)
	}
	createdAt := now
	if exists && prev.CreatedAt != "" {
		createdAt = prev.CreatedAt
	}

	next := Config{
		ID:              id,
		Name:            name,
		Type:            req.Type,
		Enabled:         enabled,
		Scopes:          NormalizeScopes(req.Type, mergedScopes),
		VMMContentTypes: NormalizeVMMContentTypes(req.Type, req.VMMContentTypes),
		CMContentTypes:  NormalizeCMContentTypes(req.Type, req.CMContentTypes),
		FileAccess:      fileAccess,
		Server:          strings.TrimSpace(req.Server),
		Export:          strings.TrimSpace(req.Export),
		NFSVersion:      strings.TrimSpace(req.NFSVersion),
		Datastore:       strings.TrimSpace(req.Datastore),
		Namespace:       strings.TrimSpace(req.Namespace),
		AuthID:          strings.TrimSpace(req.AuthID),
		Fingerprint:     strings.TrimSpace(req.Fingerprint),
		MountPath:       mountPath,
		HasSecret:       hasSecret,
		CreatedAt:       createdAt,
		UpdatedAt:       now,
	}

	changed := !exists ||
		prev.Name != next.Name ||
		prev.Enabled != next.Enabled ||
		!slices.Equal(prev.Scopes, next.Scopes) ||
		!slices.Equal(prev.VMMContentTypes, next.VMMContentTypes) ||
		!slices.Equal(prev.CMContentTypes, next.CMContentTypes) ||
		prev.FileAccess != next.FileAccess ||
		prev.Server != next.Server ||
		prev.Export != next.Export ||
		prev.NFSVersion != next.NFSVersion ||
		prev.Datastore != next.Datastore ||
		prev.Namespace != next.Namespace ||
		prev.AuthID != next.AuthID ||
		prev.Fingerprint != next.Fingerprint ||
		prev.MountPath != next.MountPath ||
		prev.HasSecret != next.HasSecret

	if changed {
		m.configs[id] = next
		if err := m.saveLocked(); err != nil {
			m.mu.Unlock()
			return Status{}, false, err
		}
	}
	m.mu.Unlock()

	if !skipMount && next.Enabled && next.Type == TypeNFS {
		if prov := m.providers[next.Type]; prov != nil {
			_ = prov.Mount(ctx, next)
		}
	}
	if changed {
		m.RefreshOne(ctx, id)
	}
	st, _ := m.Get(id)
	return st, changed, nil
}

// DetachScope removes a consumer scope; if no scopes remain, it deletes the target.
func (m *Manager) DetachScope(ctx context.Context, id, scope string) (bool, Status, error) {
	m.mu.Lock()
	cfg, ok := m.configs[id]
	if !ok {
		m.mu.Unlock()
		return false, Status{}, os.ErrNotExist
	}
	remaining := make([]string, 0, len(cfg.Scopes))
	for _, s := range cfg.Scopes {
		if !strings.EqualFold(s, scope) {
			remaining = append(remaining, s)
		}
	}
	if len(remaining) == 0 {
		m.mu.Unlock()
		if err := m.Delete(ctx, id); err != nil {
			return false, Status{}, err
		}
		return true, Status{}, nil
	}
	cfg.Scopes = remaining
	cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.configs[id] = cfg
	err := m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return false, Status{}, err
	}
	st, _ := m.Get(id)
	return false, st, nil
}

// Secret returns the stored secret for id (or empty string if none).
func (m *Manager) Secret(id string) string {
	if m.secrets == nil {
		return ""
	}
	val, _ := m.secrets.Get(secretKey(id))
	return val
}

// MountAllEnabled mounts all enabled NFS remote storage targets that are not yet mounted.
func (m *Manager) MountAllEnabled(ctx context.Context) {
	m.mu.RLock()
	var targets []Config
	for _, c := range m.configs {
		if c.Enabled && c.Type == TypeNFS {
			targets = append(targets, c)
		}
	}
	m.mu.RUnlock()
	for _, cfg := range targets {
		if prov := m.providers[TypeNFS]; prov != nil {
			_ = prov.Mount(ctx, cfg)
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		m.RefreshOne(cctx, cfg.ID)
		cancel()
	}
}

// Delete unmounts, removes secret, and deletes the remote storage entry.
func (m *Manager) Delete(ctx context.Context, id string) error {
	m.mu.RLock()
	cfg, ok := m.configs[id]
	m.mu.RUnlock()
	if !ok {
		return os.ErrNotExist
	}
	if prov := m.providers[cfg.Type]; prov != nil {
		_ = prov.Unmount(ctx, cfg)
	}
	if m.secrets != nil {
		_ = m.secrets.Delete(secretKey(id))
	}
	m.mu.Lock()
	delete(m.configs, id)
	delete(m.health, id)
	delete(m.checkedAt, id)
	err := m.saveLocked()
	m.mu.Unlock()
	return err
}

// TestConnection tests connectivity to an existing or unsaved remote storage target.
func (m *Manager) TestConnection(ctx context.Context, req AddRequest) (Usage, error) {
	prov := m.providers[req.Type]
	if prov == nil {
		return Usage{}, fmt.Errorf("provider %q is not registered", req.Type)
	}
	secret := req.Secret
	if secret == "" && req.ID != "" && m.secrets != nil {
		secret, _ = m.secrets.Get(secretKey(req.ID))
	}
	cfg := Config{
		ID:          req.ID,
		Name:        req.Name,
		Type:        req.Type,
		Server:      strings.TrimSpace(req.Server),
		Export:      strings.TrimSpace(req.Export),
		NFSVersion:  strings.TrimSpace(req.NFSVersion),
		Datastore:   strings.TrimSpace(req.Datastore),
		Namespace:   strings.TrimSpace(req.Namespace),
		AuthID:      strings.TrimSpace(req.AuthID),
		Fingerprint: strings.TrimSpace(req.Fingerprint),
		Share:       strings.TrimSpace(req.Share),
		Domain:      strings.TrimSpace(req.Domain),
		Port:        req.Port,
		Username:    strings.TrimSpace(req.Username),
		Bucket:      strings.TrimSpace(req.Bucket),
		Prefix:      strings.TrimSpace(req.Prefix),
		Region:      strings.TrimSpace(req.Region),
		Endpoint:    strings.TrimSpace(req.Endpoint),
		UseSSL:      req.UseSSL,
		MountPath:   strings.TrimSpace(req.MountPath),
	}
	return prov.TestConnection(ctx, cfg, secret)
}

func (m *Manager) mountProvider(ctx context.Context, cfg Config) error {
	prov := m.providers[cfg.Type]
	if prov == nil {
		return fmt.Errorf("provider %q unavailable", cfg.Type)
	}
	if sp, ok := prov.(SecretMountProvider); ok {
		var secret string
		if m.secrets != nil {
			secret, _ = m.secrets.Get(secretKey(cfg.ID))
		}
		return sp.MountWithSecret(ctx, cfg, secret)
	}
	return prov.Mount(ctx, cfg)
}

// Mount activates the remote storage mount (no-op for PBS).
func (m *Manager) Mount(ctx context.Context, id string) (Status, error) {
	m.mu.RLock()
	cfg, ok := m.configs[id]
	m.mu.RUnlock()
	if !ok {
		return Status{}, os.ErrNotExist
	}
	if err := m.mountProvider(ctx, cfg); err != nil {
		return Status{}, err
	}
	m.RefreshOne(ctx, id)
	st, _ := m.Get(id)
	return st, nil
}

// Unmount deactivates the remote storage mount.
func (m *Manager) Unmount(ctx context.Context, id string) (Status, error) {
	m.mu.RLock()
	cfg, ok := m.configs[id]
	m.mu.RUnlock()
	if !ok {
		return Status{}, os.ErrNotExist
	}
	prov := m.providers[cfg.Type]
	if prov == nil {
		return Status{}, fmt.Errorf("provider %q unavailable", cfg.Type)
	}
	if err := prov.Unmount(ctx, cfg); err != nil {
		return Status{}, err
	}
	m.RefreshOne(ctx, id)
	st, _ := m.Get(id)
	return st, nil
}

// RefreshOne updates cached health/usage for id without blocking callers of List().
func (m *Manager) RefreshOne(ctx context.Context, id string) {
	m.mu.RLock()
	cfg, ok := m.configs[id]
	m.mu.RUnlock()
	if !ok {
		return
	}
	prov := m.providers[cfg.Type]
	if prov == nil {
		return
	}
	var secret string
	if m.secrets != nil {
		secret, _ = m.secrets.Get(secretKey(id))
	}
	u, err := prov.Usage(ctx, cfg, secret)
	if err != nil && u.Error == "" {
		u.Error = err.Error()
	}
	m.mu.Lock()
	if cfg.Type == TypeNFS && u.Mounted && !u.Online && strings.Contains(strings.ToLower(u.Error), "timed out") {
		if prev, ok := m.health[id]; ok && prev.Online {
			u = prev
			u.Mounted = true
			u.Online = true
			u.Error = ""
		} else {
			u.Online = true
			u.Mounted = true
			u.Error = ""
		}
	}
	m.health[id] = u
	m.checkedAt[id] = time.Now().UTC().Format(time.RFC3339)
	m.mu.Unlock()
}

// RefreshMissing probes any enabled remote storage targets that have not yet been checked.
func (m *Manager) RefreshMissing(ctx context.Context, perTargetTimeout time.Duration) {
	if perTargetTimeout <= 0 {
		perTargetTimeout = 3 * time.Second
	}
	m.mu.RLock()
	var missing []string
	for id, c := range m.configs {
		if c.Enabled && m.checkedAt[id] == "" {
			missing = append(missing, id)
		}
	}
	m.mu.RUnlock()
	if len(missing) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, id := range missing {
		wg.Add(1)
		go func(targetID string) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, perTargetTimeout)
			defer cancel()
			m.RefreshOne(cctx, targetID)
		}(id)
	}
	wg.Wait()
}

// StartHealthLoop refreshes all configured remote storage targets periodically in the background.
func (m *Manager) StartHealthLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			m.mu.RLock()
			ids := make([]string, 0, len(m.configs))
			for id, c := range m.configs {
				if c.Enabled {
					ids = append(ids, id)
				}
			}
			m.mu.RUnlock()
			for _, id := range ids {
				if ctx.Err() != nil {
					return
				}
				cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				m.RefreshOne(cctx, id)
				cancel()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (m *Manager) saveLocked() error {
	list := make([]Config, 0, len(m.configs))
	for _, c := range m.configs {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if m.writeHook != nil {
		return m.writeHook(raw)
	}
	return fsutil.WriteFileAtomic(m.cfgPath, raw, 0o600)
}

func secretKey(id string) string { return "remotestorage:" + id }

func newID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
