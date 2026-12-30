// SPDX-License-Identifier: GPL-3.0-or-later

package backupprovider

import (
	"encoding/json"
	"net/http"
	"time"
)

// ProviderType identifies the PUQ-NAS subsystem providing backup targets.
type ProviderType string

const (
	ProviderShares ProviderType = "shares"
	ProviderVMM    ProviderType = "vmm"
	ProviderCM     ProviderType = "cm"
	ProviderApps   ProviderType = "apps"
	ProviderAll    ProviderType = "all"
)

// ConsistencyMode defines how a source is quiesced prior to snapshot export.
type ConsistencyMode string

const (
	ModeSnapshot ConsistencyMode = "snapshot"
	ModeStop     ConsistencyMode = "stop"
	ModeSuspend  ConsistencyMode = "suspend"
	ModeCrash    ConsistencyMode = "crash_consistent"
)

// RestoreMode defines target placement behavior during restore.
type RestoreMode string

const (
	RestoreInPlace  RestoreMode = "in_place"
	RestoreAltPath  RestoreMode = "alt_path"
	RestoreNewClone RestoreMode = "new_clone"
)

// CommitReleaseAction ends a prepared snapshot transaction.
type CommitReleaseAction string

const (
	ActionCommit  CommitReleaseAction = "commit"
	ActionRelease CommitReleaseAction = "release"
)

// Machine-readable error codes returned by Backup Provider API v1.
const (
	ErrCodeEnospcPreflight   = "ENOSPC_PREFLIGHT"
	ErrCodeSnapshotTimeout   = "SNAPSHOT_TIMEOUT"
	ErrCodeInvalidAPIVersion = "INVALID_API_VERSION"
	ErrCodeRBACDenied        = "RBAC_DENIED"
	ErrCodeTLSCertMismatch   = "TLS_CERT_PIN_MISMATCH"
	ErrCodePairingAuthFailed = "PAIRING_AUTH_FAILED"
	ErrCodeNotFound          = "TARGET_NOT_FOUND"
)

const (
	APIVersion           = "1.0"
	MinCompatibleVersion = "1.0"
)

// Capabilities advertises supported Backup Provider v1 modes and limits.
type Capabilities struct {
	ProviderType           ProviderType `json:"provider_type"`
	APIVersion             string       `json:"api_version"`
	MinCompatibleVersion   string       `json:"min_compatible_version"`
	SupportedModes         []string     `json:"supported_modes"`
	MaxConcurrentSnapshots int          `json:"max_concurrent_snapshots"`
}

// Target describes one backupable or restorable resource on a PUQ-NAS host.
type Target struct {
	TargetID         string            `json:"target_id"`
	Provider         ProviderType      `json:"provider"`
	Kind             string            `json:"kind"` // share | vm | cm_project | cm_backup | puq_app_slot
	Name             string            `json:"name"`
	VolumeID         string            `json:"volume_id"`
	SizeBytes        int64             `json:"size_bytes"`
	OwnerUID         uint32            `json:"owner_uid"`
	BtrfsCapable     bool              `json:"btrfs_capable"`
	ConsistencyModes []ConsistencyMode `json:"consistency_modes"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
}

// PrepareRequest starts a snapshot/quiesce transaction.
type PrepareRequest struct {
	Provider          ProviderType    `json:"provider"`
	TargetID          string          `json:"target_id"`
	ConsistencyMode   ConsistencyMode `json:"consistency_mode"`
	ParentSnapshotRef string          `json:"parent_snapshot_ref,omitempty"`
	TTLSec            int             `json:"ttl_sec,omitempty"`
	RunID             string          `json:"run_id,omitempty"`
	JobID             string          `json:"job_id,omitempty"`
	PreHook           string          `json:"pre_hook,omitempty"`
}

// PrepareResponse returns the prepared snapshot handle and export format hint.
type PrepareResponse struct {
	SnapshotRef     string         `json:"snapshot_ref"`
	ExpiresAt       time.Time      `json:"expires_at"`
	FormatHint      string         `json:"format_hint"` // btrfs_send | delta_stream
	ParentMatched   bool           `json:"parent_matched"`
	ManifestPreview map[string]any `json:"manifest_preview,omitempty"`
}

// CommitReleaseRequest finalizes or releases a prepared snapshot.
type CommitReleaseRequest struct {
	Action     CommitReleaseAction `json:"action"`
	PostHook   string              `json:"post_hook,omitempty"`
	ChecksumOK bool                `json:"checksum_ok"`
}

// RestoreRequestHeader is passed via X-PUQ-Restore-Meta JSON header on POST /restore.
type RestoreRequestHeader struct {
	Provider         ProviderType   `json:"provider"`
	Mode             RestoreMode    `json:"mode"`
	TargetVolumeID   string         `json:"target_volume_id,omitempty"`
	TargetPathOrName string         `json:"target_path_or_name,omitempty"`
	SourceMeta       map[string]any `json:"source_meta,omitempty"`
	StartAfter       bool           `json:"start_after,omitempty"`
	ExpectedBytes    int64          `json:"expected_bytes,omitempty"`
}

// ProviderStoragePool describes a VMM datastore or CM storage pool available for backup/restore.
type ProviderStoragePool struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Path       string `json:"path"`
	VolumeID   string `json:"volume_id"`
	TotalBytes uint64 `json:"total_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	IsDefault  bool   `json:"is_default"`
	Status     string `json:"status"`
}

// ProviderStoragesResponse returns mounted volumes, VMM datastores, and CM storage pools.
type ProviderStoragesResponse struct {
	Volumes    []BtrfsVolumeInfo     `json:"volumes"`
	VMStorages []ProviderStoragePool `json:"vm_storages"`
	CMStorages []ProviderStoragePool `json:"cm_storages"`
}

// RestoreResponse reports the outcome of a restore stream.
type RestoreResponse struct {
	Status           string `json:"status"`
	RestoredTargetID string `json:"restored_target_id"`
	AllocatedBytes   int64  `json:"allocated_bytes"`
}

// PairRequest exchanges admin credentials for a scoped Backup Provider Bearer token.
type PairRequest struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	OTPCode    string `json:"otp_code,omitempty"`
	ClientName string `json:"client_name,omitempty"`
}

// PairResponse returns the newly issued token and server TLS pin.
type PairResponse struct {
	TokenID       string `json:"token_id"`
	Token         string `json:"token"`
	Hostname      string `json:"hostname"`
	Version       string `json:"version"`
	TLSCertSHA256 string `json:"tls_cert_sha256"`
}

// BackupTokenInfo is the sanitized token record stored in vault.luks and shown in Control Panel -> Security.
type BackupTokenInfo struct {
	ID          string `json:"id"`
	ClientName  string `json:"client_name"`
	CreatedBy   string `json:"created_by"`
	TokenPrefix string `json:"token_prefix"`
	CreatedAt   string `json:"created_at"`
	LastUsedAt  string `json:"last_used_at,omitempty"`
}

// BtrfsVolumeInfo summarizes one mounted Btrfs volume available for local_btrfs backup destinations.
type BtrfsVolumeInfo struct {
	VolumeID   string `json:"volume_id"`
	Name       string `json:"name"`
	MountPath  string `json:"mount_path"`
	TotalBytes uint64 `json:"total_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	ReadOnly   bool   `json:"read_only"`
}

// ErrorBody is the standard error envelope returned by Backup Provider API v1.
type ErrorBody struct {
	Error     string `json:"error"`
	ErrorCode string `json:"error_code,omitempty"`
}

// SnapshotIndexEntry represents one file, directory, or symlink in a prepared source snapshot.
type SnapshotIndexEntry struct {
	Path      string `json:"path"`
	Type      string `json:"type"` // dir | reg | symlink
	Mode      uint32 `json:"mode"`
	Size      int64  `json:"size"`
	MtimeSec  int64  `json:"mtime_sec"`
	MtimeNsec int64  `json:"mtime_nsec"`
	Linkname  string `json:"linkname,omitempty"`
}

// DeltaFileRequest requests chunk-level comparison for one regular file against parent chunk hashes.
type DeltaFileRequest struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	ChunkSize int64  `json:"chunk_size"`
	HashesB64 string `json:"hashes_b64"`
}

// ExportDeltaRequest selects which files and chunks must be streamed from a prepared snapshot.
type ExportDeltaRequest struct {
	FullFiles  []string           `json:"full_files"`
	DeltaFiles []DeltaFileRequest `json:"delta_files"`
	Compress   bool               `json:"compress"`
}

// BtrfsDeltaPlanRequest compares a source index against a prepared .in-progress CoW snapshot.
type BtrfsDeltaPlanRequest struct {
	DestRoot        string               `json:"dest_root"`
	JobID           string               `json:"job_id"`
	RunID           string               `json:"run_id"`
	Subprefix       string               `json:"subprefix,omitempty"`
	DeleteMissing   bool                 `json:"delete_missing"`
	ExcludePatterns []string             `json:"exclude_patterns,omitempty"`
	Entries         []SnapshotIndexEntry `json:"entries"`
}

// BtrfsDeltaPlanResponse summarizes what is already identical on disk vs what must be transferred.
type BtrfsDeltaPlanResponse struct {
	LogicalBytes   int64              `json:"logical_bytes"`
	UnchangedBytes int64              `json:"unchanged_bytes"`
	UnchangedFiles int                `json:"unchanged_files"`
	DeletedEntries int                `json:"deleted_entries"`
	NeedFullFiles  []string           `json:"need_full_files"`
	NeedDeltaFiles []DeltaFileRequest `json:"need_delta_files"`
}

// BtrfsBaselineEntry describes one existing file or directory in an .in-progress snapshot.
type BtrfsBaselineEntry struct {
	Path      string `json:"path"`
	IsDir     bool   `json:"is_dir"`
	Size      int64  `json:"size"`
	MtimeSec  int64  `json:"mtime_sec"`
	MtimeNsec int64  `json:"mtime_nsec"`
}

// BtrfsInProgressItem represents a staged .in-progress run directory on a Btrfs backup destination.
type BtrfsInProgressItem struct {
	JobID     string `json:"job_id"`
	RunID     string `json:"run_id"`
	ModTime   string `json:"mod_time"`
	AgeSec    int64  `json:"age_sec"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// BtrfsInventory lists on-disk job snapshots and in-progress runs for consistency verification and GC.
type BtrfsInventory struct {
	DestRoot   string                `json:"dest_root"`
	Jobs       map[string][]string   `json:"jobs"`
	InProgress []BtrfsInProgressItem `json:"in_progress"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, ErrorBody{
		Error:     msg,
		ErrorCode: code,
	})
}
