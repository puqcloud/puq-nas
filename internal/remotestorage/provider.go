// SPDX-License-Identifier: GPL-3.0-or-later

package remotestorage

import "context"

// Type identifies a supported remote storage backend.
type Type string

const (
	TypeNFS  Type = "nfs"
	TypePBS  Type = "pbs"
	TypeSMB  Type = "smb"
	TypeSFTP Type = "sftp"
	TypeS3   Type = "s3"
)

const (
	ScopeFiles      = "files"      // Mount in host OS and expose in File Manager
	ScopeVMM        = "vmm"        // Register as Virtual Machine Manager storage pool
	ScopeContainers = "containers" // Register as Container Manager storage pool
	ScopeBackup     = "backup"     // Expose as System / App backup target

	FileAccessAdminRW = "admin_rw"
	FileAccessAdminRO = "admin_ro"
	FileAccessAllRW   = "all_rw"
	FileAccessAllRO   = "all_ro"
)

// Config stores non-secret configuration for a remote storage target.
// Credentials (passwords, API tokens, encryption keys) live exclusively in internal/secrets.
type Config struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Type            Type     `json:"type"`
	Enabled         bool     `json:"enabled"`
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
	HasSecret       bool     `json:"has_secret,omitempty"`
	CreatedAt       string   `json:"created_at,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
}

// Usage describes capacity telemetry reported by a remote storage provider.
type Usage struct {
	Online     bool   `json:"online"`
	Mounted    bool   `json:"mounted"`
	TotalBytes uint64 `json:"total_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	Error      string `json:"error,omitempty"`
}

// Status combines persisted Config with live cached health and usage.
type Status struct {
	Config
	Usage
	LastCheckedAt string `json:"last_checked_at,omitempty"`
}

// Provider defines the contract implemented by remote storage backends (NFS, PBS, etc.).
type Provider interface {
	Type() Type
	TestConnection(ctx context.Context, cfg Config, secret string) (Usage, error)
	Mount(ctx context.Context, cfg Config) error
	Unmount(ctx context.Context, cfg Config) error
	Usage(ctx context.Context, cfg Config, secret string) (Usage, error)
}

// SecretMountProvider is an optional interface for providers that require a secret when mounting (e.g. SMB/SFTP).
type SecretMountProvider interface {
	MountWithSecret(ctx context.Context, cfg Config, secret string) error
}
