// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/boot"
	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
)

const (
	poolsVaultFile  = "pools.json"
	volumesMountDir = "/mnt/volumes"
	foreignMountDir = "/mnt/foreign"
)

// MDLayerRecord persists metadata for one mdadm slice layer in a storage pool.
type MDLayerRecord struct {
	Index      int      `json:"index"`
	MDDev      string   `json:"md_dev"`
	UUID       string   `json:"uuid"`
	MDLevel    string   `json:"md_level"`
	SliceBytes uint64   `json:"slice_bytes"`
	Partitions []string `json:"partitions"`
	PartUUIDs  []string `json:"part_uuids,omitempty"`
	PVUUIDs    []string `json:"pv_uuids,omitempty"`
}

// PoolRecord persists a configured LVM + mdadm Storage Pool inside vault.luks.
type PoolRecord struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Description      string          `json:"description,omitempty"`
	RAIDType         string          `json:"raid_type"`
	StripeCacheSize  string          `json:"stripe_cache_size,omitempty"`
	AllowDiscards    bool            `json:"allow_discards"`
	Disks            []string        `json:"disks"`
	DiskIDs          []string        `json:"disk_ids,omitempty"`
	VGName           string          `json:"vg_name"`
	Layers           []MDLayerRecord `json:"layers"`
	TotalUsableBytes uint64          `json:"total_usable_bytes"`
	DRBDReserveBytes uint64          `json:"drbd_reserve_bytes"`
	CreatedAt        string          `json:"created_at"`
	LastScrubAt      string          `json:"last_scrub_at,omitempty"`
	LastScrubResult  string          `json:"last_scrub_result,omitempty"`
}

// VolumeRecord persists an encrypted Btrfs volume backed by a pool LV.
type VolumeRecord struct {
	ID                      string `json:"id"`
	PoolID                  string `json:"pool_id"`
	Name                    string `json:"name"`
	Description             string `json:"description,omitempty"`
	AtimeMode               string `json:"atime_mode,omitempty"`
	CommitIntervalSec       int    `json:"commit_interval_sec,omitempty"`
	LowCapacityThresholdPct int    `json:"low_capacity_threshold_pct"`
	LVName                  string `json:"lv_name"`
	LVPath                  string `json:"lv_path"`
	MapperName              string `json:"mapper_name"`
	MountPath               string `json:"mount_path"`
	SizeBytes               uint64 `json:"size_bytes"`
	FSType                  string `json:"fs_type"`
	Encryption              string `json:"encryption"`
	CreatedAt               string `json:"created_at"`
	LastScrubAt             string `json:"last_scrub_at,omitempty"`
	LastScrubResult         string `json:"last_scrub_result,omitempty"`
	ScrubRecommended        bool   `json:"scrub_recommended,omitempty"`
	UncleanCacheDiscardAt   string `json:"unclean_cache_discard_at,omitempty"`
}

// ScrubSchedule describes automatic periodic Data Scrubbing policy.
type ScrubSchedule struct {
	Enabled     bool     `json:"enabled"`
	Frequency   string   `json:"frequency"`
	NextRun     string   `json:"next_run"`
	TargetPools []string `json:"target_pools"`
	UseTimeGrid bool     `json:"use_time_grid,omitempty"`
	TimeGrid    [][]bool `json:"time_grid,omitempty"`
}

// MaintenanceSchedule describes automatic periodic volume maintenance policy.
type MaintenanceSchedule struct {
	Enabled       bool     `json:"enabled"`
	Frequency     string   `json:"frequency"`
	NextRun       string   `json:"next_run"`
	TargetVolumes []string `json:"target_volumes,omitempty"`
	UseTimeGrid   bool     `json:"use_time_grid,omitempty"`
	TimeGrid      [][]bool `json:"time_grid,omitempty"`
}

// StorageSettings persists global RAID resync throttle, maintenance schedules, and repair policy.
type StorageSettings struct {
	ScrubSchedule               ScrubSchedule       `json:"scrub_schedule"`
	SpaceReclamationEnabled     bool                `json:"space_reclamation_enabled"`
	SpaceReclamationTimeGrid    [][]bool            `json:"space_reclamation_time_grid,omitempty"`
	DefragSchedule              MaintenanceSchedule `json:"defrag_schedule"`
	BalanceSchedule             MaintenanceSchedule `json:"balance_schedule"`
	ResyncMode                  string              `json:"resync_mode"`
	SpeedLimitMinKB             uint64              `json:"speed_limit_min_kb"`
	SpeedLimitMaxKB             uint64              `json:"speed_limit_max_kb"`
	FastRepairEnabled           *bool               `json:"fast_repair_enabled,omitempty"`
	AutoRepairEnabled           *bool               `json:"auto_repair_enabled,omitempty"`
	HotSpareAutoReplacePools    *bool               `json:"hot_spare_auto_replace_pools,omitempty"`
	HotSpareAutoReplaceCaches   *bool               `json:"hot_spare_auto_replace_caches,omitempty"`
	HotSpareAutoReplaceDegraded *bool               `json:"hot_spare_auto_replace_degraded,omitempty"`
	HotSpareAllowGlobal         *bool               `json:"hot_spare_allow_global,omitempty"`
}

// HotSpareRecord assigns a standby drive to one or more pools and/or SSD caches.
type HotSpareRecord struct {
	DiskDev   string   `json:"disk_dev"`
	DiskID    string   `json:"disk_id,omitempty"`
	PoolID    string   `json:"pool_id,omitempty"` // legacy single-target field
	PoolIDs   []string `json:"pool_ids,omitempty"`
	CacheIDs  []string `json:"cache_ids,omitempty"`
	CreatedAt string   `json:"created_at"`
}

// HotSpareView enriches a hot spare with disk identity and target names.
type HotSpareView struct {
	DiskDev        string   `json:"disk_dev"`
	DiskID         string   `json:"disk_id,omitempty"`
	DiskName       string   `json:"disk_name"`
	Model          string   `json:"model,omitempty"`
	Serial         string   `json:"serial,omitempty"`
	MediaType      string   `json:"media_type,omitempty"`
	BusType        string   `json:"bus_type,omitempty"`
	SizeBytes      uint64   `json:"size_bytes"`
	AvailableBytes uint64   `json:"available_bytes"`
	Status         string   `json:"status"`
	PoolIDs        []string `json:"pool_ids,omitempty"`
	PoolNames      []string `json:"pool_names,omitempty"`
	CacheIDs       []string `json:"cache_ids,omitempty"`
	CacheLabels    []string `json:"cache_labels,omitempty"`
	CreatedAt      string   `json:"created_at"`
}

// PoolsConfig is stored encrypted at config-enc/pools.json.
type PoolsConfig struct {
	Pools            []PoolRecord      `json:"pools"`
	Volumes          []VolumeRecord    `json:"volumes"`
	HotSpares        []HotSpareRecord  `json:"hot_spares,omitempty"`
	Caches           []SSDCacheRecord  `json:"ssd_caches,omitempty"`
	DeactivatedDisks map[string]string `json:"deactivated_disks,omitempty"`
	InternalUSBDisks map[string]bool   `json:"internal_usb_disks,omitempty"`
	Settings         StorageSettings   `json:"settings,omitempty"`
}

// PoolView enriches PoolRecord with live LVM VG capacity, health, repair eligibility, and background job telemetry.
type PoolView struct {
	PoolRecord
	VGTotalBytes       uint64         `json:"vg_total_bytes"`
	VGFreeBytes        uint64         `json:"vg_free_bytes"`
	State              string         `json:"state"`
	HealthStatus       string         `json:"health_status"`
	HealthSummary      string         `json:"health_summary"`
	InsufficientDrives      int            `json:"insufficient_drives"`
	UnassignedMissingDrives int            `json:"unassigned_missing_drives,omitempty"`
	DegradedDrives          []string       `json:"degraded_drives,omitempty"`
	RebuildingDrives        []string       `json:"rebuilding_drives,omitempty"`
	RemainingTolerance int            `json:"remaining_tolerance"`
	CanRepair          bool           `json:"can_repair"`
	MinRepairDiskBytes uint64         `json:"min_repair_disk_bytes,omitempty"`
	RequiredSpareBytes uint64         `json:"required_spare_bytes,omitempty"`
	MissingDriveSlots  int            `json:"missing_drive_slots,omitempty"`
	DisconnectedDisks  []string       `json:"disconnected_disks,omitempty"`
	ActiveJob          *PoolJobStatus `json:"active_job,omitempty"`
	AllowedRAIDTargets []string       `json:"allowed_raid_targets"`
	ExpandableBytes    uint64         `json:"expandable_bytes,omitempty"`
	CanExpandCapacity  bool           `json:"can_expand_capacity,omitempty"`
}

// VolumeView enriches VolumeRecord with live Btrfs mount, parent pool health, and usage telemetry.
type VolumeView struct {
	VolumeRecord
	Mounted            bool                             `json:"mounted"`
	ReadOnly           bool                             `json:"read_only,omitempty"`
	TotalBytes         uint64                           `json:"total_bytes"`
	UsedBytes          uint64                           `json:"used_bytes"`
	FreeBytes          uint64                           `json:"free_bytes"`
	LowCapacityWarning bool                             `json:"low_capacity_warning"`
	State              string                           `json:"state"`
	PoolHealthStatus   string                           `json:"pool_health_status"`
	Expanding          bool                             `json:"expanding,omitempty"`
	ActiveJob          *PoolJobStatus                   `json:"active_job,omitempty"`
	ScrubState         string                           `json:"scrub_state"`
	ScrubNote          string                           `json:"scrub_note,omitempty"`
	DefragState        string                           `json:"defrag_state"`
	DefragNote         string                           `json:"defrag_note,omitempty"`
	BalanceState       string                           `json:"balance_state,omitempty"`
	BalanceNote        string                           `json:"balance_note,omitempty"`
	DedupState         string                           `json:"dedup_state,omitempty"`
	DedupNote          string                           `json:"dedup_note,omitempty"`
	DedupSavedBytes    uint64                           `json:"dedup_saved_bytes,omitempty"`
	LastDedupAt        string                           `json:"last_dedup_at,omitempty"`
	LastOperations     map[string]VolumeOperationRecord `json:"last_operations,omitempty"`
}

// StorageDiskView classifies each physical disk by pool membership, USB mode, and 12 GiB initialization state.
type StorageDiskView struct {
	system.DiskInfo
	BayNumber      int    `json:"bay_number"`
	Status         string `json:"status"`
	AllocationRole string `json:"allocation_role"`
	PoolID         string `json:"pool_id,omitempty"`
	PoolName       string `json:"pool_name,omitempty"`
	FreeDataBytes  uint64 `json:"free_data_bytes"`
	InSystemRAID   bool           `json:"in_system_raid"`
	USBMode        string         `json:"usb_mode,omitempty"`
	ConflictReason string         `json:"conflict_reason,omitempty"`
	ActiveJob      *PoolJobStatus `json:"active_job,omitempty"`
}

// VolumeUsageCategory summarizes disk space consumed by a top-level volume directory.
type VolumeUsageCategory struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Bytes     uint64 `json:"bytes"`
	Subvolume string `json:"subvolume,omitempty"`
}

// VolumeUsageInfo summarizes structured `btrfs filesystem usage -b` output and subvolumes.
type VolumeUsageInfo struct {
	VolumeID           string                `json:"volume_id"`
	DeviceSizeBytes    uint64                `json:"device_size_bytes"`
	AllocatedBytes     uint64                `json:"allocated_bytes"`
	UnallocatedBytes   uint64                `json:"unallocated_bytes"`
	DataUsedBytes      uint64                `json:"data_used_bytes"`
	MetadataUsedBytes  uint64                `json:"metadata_used_bytes"`
	SystemUsedBytes    uint64                `json:"system_used_bytes"`
	FreeEstimatedBytes uint64                `json:"free_estimated_bytes"`
	Subvolumes         []string              `json:"subvolumes"`
	TopLevelSubvolumes []string              `json:"top_level_subvolumes"`
	SnapshotCount      int                   `json:"snapshot_count"`
	Categories         []VolumeUsageCategory `json:"categories,omitempty"`
	RawOutput          string                `json:"raw_output"`
}

// ForeignVolume describes an unimported LUKS2 block device from another NAS.
type ForeignVolume struct {
	Device    string `json:"device"`
	UUID      string `json:"uuid"`
	Label     string `json:"label"`
	Mounted   bool   `json:"mounted"`
	MountPath string `json:"mount_path,omitempty"`
}

// ScrubStatus tracks an ongoing or completed 2-phase Data Scrubbing task.
type ScrubStatus struct {
	VolumeID  string `json:"volume_id"`
	State     string `json:"state"`
	Note      string `json:"note"`
	StartedAt string `json:"started_at"`
}

// SMARTAttribute summarizes one S.M.A.R.T. health attribute.
type SMARTAttribute struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Raw  string `json:"raw"`
}

// SMARTInfo holds S.M.A.R.T. query results for one drive.
type SMARTInfo struct {
	Device      string           `json:"device"`
	Supported   bool             `json:"supported"`
	Healthy     bool             `json:"healthy"`
	Model       string           `json:"model"`
	Serial      string           `json:"serial"`
	TempCelsius int              `json:"temp_celsius"`
	PowerOnHrs  int              `json:"power_on_hours"`
	Message     string           `json:"message"`
	Attributes  []SMARTAttribute `json:"attributes"`
}

// StorageOverview aggregates pools, volumes, disks, arrays, hot spares, and global settings.
type StorageOverview struct {
	State               string                    `json:"state"`
	HealthStatus        string                    `json:"health_status"`
	HealthSummary       string                    `json:"health_summary"`
	Pools               []PoolView                `json:"pools"`
	Volumes             []VolumeView              `json:"volumes"`
	Disks               []StorageDiskView         `json:"disks"`
	Arrays              []system.MDArrayInfo      `json:"arrays"`
	ForeignVolumes      []ForeignVolume           `json:"foreign_volumes"`
	ExternalDrives      []ExternalDriveView       `json:"external_drives"`
	UnsyncedSystemDisks []string                  `json:"unsynced_system_disks"`
	HotSpares           []HotSpareRecord          `json:"hot_spares"`
	HotSpareViews       []HotSpareView            `json:"hot_spare_views"`
	SSDCaches           []SSDCacheStatus          `json:"ssd_caches"`
	Settings            StorageSettings           `json:"settings"`
	SystemStorage       system.SystemStorageStats `json:"system_storage"`
	SystemSyncJob       *PoolJobStatus            `json:"system_sync_job,omitempty"`
	LocationWarnings    []SystemLocationWarning   `json:"location_warnings"`
	Initializing        bool                      `json:"initializing,omitempty"`
	InitPhase           string                    `json:"init_phase,omitempty"`
	Degraded            bool                      `json:"degraded,omitempty"`
	Stale               bool                      `json:"stale,omitempty"`
	StaleWarning        string                    `json:"stale_warning,omitempty"`
	CollectedAt         string                    `json:"collected_at,omitempty"`
	SnapshotAgeMs       int64                     `json:"snapshot_age_ms,omitempty"`
	LVMLocked           bool                      `json:"lvm_locked"`
	LVMOperation        string                    `json:"lvm_operation,omitempty"`
	CollectorLastError  string                    `json:"collector_last_error,omitempty"`
}

// CreatePoolRequest defines parameters to provision a new encrypted storage pool and optional initial volume.
type CreatePoolRequest struct {
	Name                string   `json:"name"`
	RAIDType            string   `json:"raid_type"`
	AllowDiscards       bool     `json:"allow_discards"`
	Disks               []string `json:"disks"`
	CreateInitialVolume bool     `json:"create_initial_volume"`
	VolumeName          string   `json:"volume_name"`
	VolumeSizeMiB       uint64   `json:"volume_size_mib"`
}

// CreateVolumeRequest defines parameters for creating an additional Btrfs volume inside an existing pool.
type CreateVolumeRequest struct {
	PoolID  string `json:"pool_id"`
	Name    string `json:"name"`
	SizeMiB uint64 `json:"size_mib"`
	UseMax  bool   `json:"use_max"`
}

// Manager coordinates real mdadm, LVM2, LUKS2, Btrfs, and S.M.A.R.T. operations.
type Manager struct {
	mu             sync.Mutex
	cfgMu          sync.Mutex
	rt             *runtime.Manager
	scrubs         map[string]*ScrubStatus
	defrags        map[string]*ScrubStatus
	balances       map[string]*ScrubStatus
	jobs           map[string]*PoolJobStatus
	expandingVols  map[string]bool
	activeErases   map[string]bool
	sysSyncJob     *PoolJobStatus
	sysSyncDisks   []string
	lowCapNotified map[string]bool
	foreignMnts    map[string]ForeignVolume
	upsOnBattery   bool
	onChange       func(reason, severity, title, detail string)

	benchmarkMu            sync.Mutex
	benchmarkJobs          map[string]*DriveBenchmarkJob
	benchmarkQueue         []string
	benchmarkRunning       int
	benchmarkMaxConcurrent int
	benchmarkRecords       map[string]DriveBenchmarkRecord
	benchmarkRecordsLoaded bool

	volBenchmarkMu            sync.Mutex
	volBenchmarkJobs          map[string]*VolumeBenchmarkJob
	volBenchmarkQueue         []string
	volBenchmarkRunning       int
	volBenchmarkMaxConcurrent int
	volBenchmarkRecords       map[string]VolumeBenchmarkRecord

	advisorMu                 sync.Mutex
	advisorPrevIO             map[string]advisorIOSample
	volBenchmarkRecordsLoaded bool

	locMu            sync.Mutex
	activeMigration  *LocationMigrationJob
	migrationCancel  context.CancelFunc
	appsEngineNotify func(ctx context.Context, action, volumeID string, detached bool) error
	vmEngineNotify   func(ctx context.Context, volumeID string) error

	autoReplaceMu      sync.Mutex
	autoReplaceRunning bool
	autoReplaceLastErr map[string]string
	externalMonitor    bool

	sfMu         sync.Mutex
	sfCacheMu    sync.Mutex
	sfHookMu     sync.Mutex
	sfUsageCache    map[string]cachedUserUsage
	sfUsageInFlight map[string]chan struct{}
	dirSizeCacheMu  sync.Mutex
	dirSizeCache    map[string]cachedDirSize
	btrfsCmdHook func(args []string) error
	aclCmdHook   func(args []string) error
	volumesHook  func() ([]VolumeView, error)

	ftMu            sync.Mutex
	fileTasks       map[string]*FileTask
	fileTaskCancels map[string]context.CancelFunc

	logMu                   sync.Mutex
	logSyncOffsets          map[string]int64
	logLastKernelLine       string
	logSourceDirsHook       func() (string, []string)
	dockerContainersDirHook func() string

	fsMu          sync.Mutex
	fsRuntime     *fileServicesRuntime
	fsRole        string
	filesPeerSock string

	dedupMu             sync.Mutex
	dedupReports        map[string]*VolumeDedupReport
	volOpsMu            sync.Mutex
	volOpsHistory       map[string]map[string]VolumeOperationRecord
	volOpsHistoryLoaded bool
	wipeMu              sync.Mutex
	wipeJobs            map[string]*WipeJob
	wipeCancels         map[string]context.CancelFunc
	dedupCancels        map[string]context.CancelFunc
	dedupLoaded         bool
	dedupRangeHook      dedupRangeFunc

	lvmMu             sync.Mutex
	lvmActiveOp       string
	lvmActiveVG       string
	lvmActiveSince    time.Time
	lvmCacheMu        sync.Mutex
	vgBytesCache      map[string]vgBytesEntry
	ssdCacheTelemetry map[string]ssdCacheTelemetryEntry
	foreignProbeCache map[string]foreignProbeEntry
	livePVProbeHook   func() map[string]livePVInfo

	autoMountMu  sync.Mutex
	deletingVols map[string]bool

	ovCacheMu           sync.Mutex
	ovCached            *StorageOverview
	ovCachedAt          time.Time
	ovInFlight          bool
	ovWaitCh            chan struct{}
	ovWakeCh            chan struct{}
	ovLastErr           string
	reconcilePending    bool
	corePeerSock        string
	peerOvCached        *StorageOverview
	peerOvCachedAt      time.Time
	collectOverviewHook func() (StorageOverview, error)

	locCfgMu       sync.Mutex
	locCfgCached   *StorageLocationsConfig
	locCfgCachedAt time.Time

	logWorkerActive     int32
	lastLogSyncAt       atomic.Value
	logDmesgSkipCounter int
	logRateWindows      map[string]*logRateWindow
	logLastManualSync   time.Time

	logCacheMu         sync.Mutex
	logDiscoveredCache []discoveredLogFile
	logDiscoveredBase  string
	logDiscoveredAt    time.Time
	logParsedFiles     map[string]*cachedParsedLogFile
	logStateCache      cachedLogStorageState
	logStateCacheAt    time.Time
}

// ReconcileSummary reports hardware/pool health and whether auto-replacement is needed.
type ReconcileSummary struct {
	HealthStatus     string   `json:"health_status"`
	DiskCount        int      `json:"disk_count"`
	DegradedPools    []string `json:"degraded_pools,omitempty"`
	DegradedCaches   []string `json:"degraded_caches,omitempty"`
	NeedsAutoReplace bool     `json:"needs_auto_replace"`
	Summary          string   `json:"summary,omitempty"`
}

// SetExternalMonitor disables duplicate in-process auto-replace polling when puqnas-monitor drives scans.
func (m *Manager) SetExternalMonitor(enabled bool) {
	m.mu.Lock()
	m.externalMonitor = enabled
	m.mu.Unlock()
}

func (m *Manager) isExternalMonitor() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.externalMonitor
}

// RunAutoReplacePass triggers one hot-spare auto-replacement evaluation pass.
func (m *Manager) RunAutoReplacePass() {
	m.tryAutoReplace()
}

// ReconcileSummary reconciles live hardware state and summarizes degraded pools/caches.
func (m *Manager) ReconcileSummary() (ReconcileSummary, error) {
	ov, err := m.OverviewCached(context.Background())
	if err != nil {
		return ReconcileSummary{HealthStatus: "unknown"}, err
	}
	var degradedPools []string
	for _, p := range ov.Pools {
		if p.HealthStatus == "degraded" || p.HealthStatus == "crashed" {
			degradedPools = append(degradedPools, p.ID)
		}
	}
	var degradedCaches []string
	for _, c := range ov.SSDCaches {
		st := strings.ToLower(strings.TrimSpace(c.State))
		if st == "degraded" || st == "critical" || st == "offline" || st == "missing" {
			degradedCaches = append(degradedCaches, c.ID)
		}
	}
	return ReconcileSummary{
		HealthStatus:     ov.HealthStatus,
		DiskCount:        len(ov.Disks),
		DegradedPools:    degradedPools,
		DegradedCaches:   degradedCaches,
		NeedsAutoReplace: (len(degradedPools) > 0 || len(degradedCaches) > 0) && len(ov.HotSpares) > 0,
		Summary:          ov.HealthSummary,
	}, nil
}

// SetOnChangeHook registers a callback triggered when asynchronous storage jobs update state.
func (m *Manager) SetOnChangeHook(fn func(reason, severity, title, detail string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onChange = fn
}

func (m *Manager) emitChange(reason, severity, title, detail string) {
	m.mu.Lock()
	fn := m.onChange
	m.mu.Unlock()
	if fn != nil {
		fn(reason, severity, title, detail)
	}
}

// NewManager constructs a Storage Manager bound to a Stage 1/2 runtime Manager.
func NewManager(rt *runtime.Manager) *Manager {
	return &Manager{
		rt:                        rt,
		scrubs:                    make(map[string]*ScrubStatus),
		defrags:                   make(map[string]*ScrubStatus),
		balances:                  make(map[string]*ScrubStatus),
		jobs:                      make(map[string]*PoolJobStatus),
		expandingVols:             make(map[string]bool),
		deletingVols:              make(map[string]bool),
		activeErases:              make(map[string]bool),
		lowCapNotified:            make(map[string]bool),
		foreignMnts:               make(map[string]ForeignVolume),
		benchmarkJobs:             make(map[string]*DriveBenchmarkJob),
		benchmarkRecords:          make(map[string]DriveBenchmarkRecord),
		benchmarkMaxConcurrent:    2,
		volBenchmarkJobs:          make(map[string]*VolumeBenchmarkJob),
		volBenchmarkRecords:       make(map[string]VolumeBenchmarkRecord),
		volBenchmarkMaxConcurrent: 2,
		logSyncOffsets:            make(map[string]int64),
	}
}

func (m *Manager) loadConfig() (PoolsConfig, error) {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	return m.loadConfigUnlocked()
}

func (m *Manager) loadConfigUnlocked() (PoolsConfig, error) {
	if m.rt == nil {
		return PoolsConfig{}, errors.New("runtime manager unavailable")
	}
	data, err := m.rt.ReadVaultFile(poolsVaultFile)
	if err != nil {
		return PoolsConfig{}, err
	}
	var cfg PoolsConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return PoolsConfig{}, fmt.Errorf("parse pools.json: %w", err)
	}
	if cfg.Pools == nil {
		cfg.Pools = []PoolRecord{}
	}
	if cfg.Volumes == nil {
		cfg.Volumes = []VolumeRecord{}
	} else {
		for i := range cfg.Volumes {
			if cfg.Volumes[i].AtimeMode == "" {
				cfg.Volumes[i].AtimeMode = "noatime"
			}
		}
	}
	if cfg.HotSpares == nil {
		cfg.HotSpares = []HotSpareRecord{}
	}
	for i := range cfg.HotSpares {
		if len(cfg.HotSpares[i].PoolIDs) == 0 && cfg.HotSpares[i].PoolID != "" {
			cfg.HotSpares[i].PoolIDs = []string{cfg.HotSpares[i].PoolID}
		}
		if cfg.HotSpares[i].PoolIDs == nil {
			cfg.HotSpares[i].PoolIDs = []string{}
		}
		if cfg.HotSpares[i].CacheIDs == nil {
			cfg.HotSpares[i].CacheIDs = []string{}
		}
	}
	if cfg.Caches == nil {
		cfg.Caches = []SSDCacheRecord{}
	}
	if cfg.DeactivatedDisks == nil {
		cfg.DeactivatedDisks = map[string]string{}
	}
	if cfg.InternalUSBDisks == nil {
		cfg.InternalUSBDisks = map[string]bool{}
	}
	cfg.Settings = normalizeStorageSettings(cfg.Settings, cfg.Pools)
	return cfg, nil
}

func acquirePoolsConfigFlock() func() {
	if _, err := os.Stat("/run/puqnas"); err != nil {
		return func() {}
	}
	f, err := os.OpenFile("/run/puqnas/pools-config.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return func() {}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

func (m *Manager) saveConfig(cfg PoolsConfig) error {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	unlockFlock := acquirePoolsConfigFlock()
	defer unlockFlock()
	return m.saveConfigUnlocked(cfg)
}

func (m *Manager) saveConfigUnlocked(cfg PoolsConfig) error {
	if m.rt == nil {
		return errors.New("runtime manager unavailable")
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return m.rt.WriteVaultFile(poolsVaultFile, data)
}

func (m *Manager) updateConfig(fn func(*PoolsConfig) error) error {
	m.cfgMu.Lock()
	unlockFlock := acquirePoolsConfigFlock()
	cfg, err := m.loadConfigUnlocked()
	if err != nil {
		unlockFlock()
		m.cfgMu.Unlock()
		return err
	}
	beforeRaw, _ := json.Marshal(cfg)
	if err := fn(&cfg); err != nil {
		unlockFlock()
		m.cfgMu.Unlock()
		return err
	}
	afterRaw, _ := json.Marshal(cfg)
	if len(beforeRaw) > 0 && bytes.Equal(beforeRaw, afterRaw) {
		unlockFlock()
		m.cfgMu.Unlock()
		return nil
	}
	err = m.saveConfigUnlocked(cfg)
	unlockFlock()
	m.cfgMu.Unlock()
	if err == nil {
		m.InvalidateOverviewCache()
	}
	return err
}

// Plan previews horizontal RAID slicing for selected disks without modifying disk state.
func (m *Manager) Plan(raidType string, diskDevs []string) (*PoolPlan, error) {
	pre := system.CollectPreflight()
	byDev := make(map[string]system.DiskInfo, len(pre.Disks))
	for _, d := range pre.Disks {
		byDev[d.DevPath] = d
	}

	cands := make([]DiskCandidate, 0, len(diskDevs))
	for _, dev := range diskDevs {
		info, ok := byDev[dev]
		if !ok {
			return nil, fmt.Errorf("unknown disk %s", dev)
		}
		if info.IsBootUSB || info.ReadOnly {
			return nil, fmt.Errorf("disk %s is protected/read-only", dev)
		}
		cands = append(cands, DiskCandidate{
			DevPath:   info.DevPath,
			SizeBytes: info.SizeBytes,
			MediaType: info.MediaType,
		})
	}
	return PlanPool(raidType, cands)
}

type livePVInfo struct {
	PVName   string
	PVUUID   string
	VGName   string
	SizeByte uint64
	FreeByte uint64
}

func parseLiveLVMPVs(out string) map[string]livePVInfo {
	res := make(map[string]livePVInfo)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 5 {
			continue
		}
		pvName := strings.TrimSpace(fields[0])
		if pvName == "" || strings.Contains(strings.ToLower(pvName), "unknown") {
			continue
		}
		pvName = filepath.Clean(pvName)
		pvUUID := strings.TrimSpace(fields[1])
		vgName := strings.TrimSpace(fields[2])
		sz, _ := strconv.ParseUint(strings.Split(strings.TrimSpace(fields[3]), ".")[0], 10, 64)
		fr, _ := strconv.ParseUint(strings.Split(strings.TrimSpace(fields[4]), ".")[0], 10, 64)
		res[pvName] = livePVInfo{
			PVName:   pvName,
			PVUUID:   pvUUID,
			VGName:   vgName,
			SizeByte: sz,
			FreeByte: fr,
		}
	}
	return res
}

func (m *Manager) probeLiveLVMPVs() map[string]livePVInfo {
	if m != nil && m.livePVProbeHook != nil {
		return m.livePVProbeHook()
	}
	if m != nil {
		if locked, _ := m.lvmLockState(); locked {
			return nil
		}
	}
	out, err := runCmdOutputTimeout(2500*time.Millisecond, "lvm", "pvs", "--readonly", "--noheadings", "--nosuffix", "--units", "b", "--separator", "|", "-o", "pv_name,pv_uuid,vg_name,pv_size,pv_free")
	if err != nil {
		return nil
	}
	return parseLiveLVMPVs(out)
}

func isReservedCacheOrSpareLabel(label string) bool {
	return strings.HasPrefix(label, "PUQNAS-CACHE") || strings.HasPrefix(label, "PUQNAS-SPARE")
}

func isPartitionPresentInSysfs(partDev, sysRoot string, checkSysfs bool, byDev map[string]system.DiskInfo) bool {
	if partDev == "" {
		return false
	}
	diskDev, _ := partitionDiskAndNumber(partDev)
	if len(byDev) > 0 && diskDev != "" {
		if _, ok := byDev[diskDev]; !ok {
			return false
		}
	}
	if checkSysfs {
		if sysRoot == "" {
			sysRoot = "/sys"
		}
		if _, err := os.Stat(filepath.Join(sysRoot, "class", "block")); err == nil {
			if _, err := os.Stat(filepath.Join(sysRoot, "class", "block", filepath.Base(partDev))); err != nil {
				return false
			}
		}
	}
	return true
}

// reconcilePoolsWithLiveStorage updates stored pool/layer disk membership when kernel /dev/sdX
// device letters shift across reboots or hotplug events — covering both MD RAID layers and
// MD-less basic/jbod layers via live LVM PVs, dm-slave dependencies, GPT PARTLABEL/PARTUUID,
// and canonical DiskUUIDs. It also reports any split-brain disk conflicts.
func reconcilePoolsWithLiveStorage(cfg *PoolsConfig, disks []system.DiskInfo, arrays []system.MDArrayInfo, livePVs map[string]livePVInfo, sysRoot string) (bool, map[string]string) {
	if cfg == nil || len(cfg.Pools) == 0 {
		return false, nil
	}
	hasSysRoot := sysRoot != "" || len(disks) > 0
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	arrByName := make(map[string]system.MDArrayInfo, len(arrays))
	arrByUUID := make(map[string]system.MDArrayInfo, len(arrays))
	for _, arr := range arrays {
		arrByName[arr.Name] = arr
		if strings.TrimSpace(arr.UUID) != "" {
			arrByUUID[strings.TrimSpace(arr.UUID)] = arr
		}
	}

	_, byDev := diskLookupMaps(disks)
	byPartLabel := make(map[string][]gptPartitionEntry)
	byPartUUID := make(map[string]gptPartitionEntry)
	entryByPath := make(map[string]gptPartitionEntry)
	for _, d := range disks {
		if d.IsBootUSB || d.DevPath == "" {
			continue
		}
		for _, e := range readAllGPTPartitionsWithSysRoot(d.DevPath, sysRoot) {
			if e.PartNum < 3 {
				continue
			}
			entryByPath[e.PartPath] = e
			if e.PartUUID != "" {
				byPartUUID[e.PartUUID] = e
			}
			if e.Label != "" {
				byPartLabel[e.Label] = append(byPartLabel[e.Label], e)
			}
		}
	}

	pvsByVG := make(map[string][]livePVInfo)
	pvByUUID := make(map[string]livePVInfo)
	for _, pv := range livePVs {
		if pv.PVUUID != "" {
			pvByUUID[pv.PVUUID] = pv
		}
		if pv.VGName == "" {
			continue
		}
		if ent, ok := entryByPath[pv.PVName]; ok && isReservedCacheOrSpareLabel(ent.Label) {
			continue
		}
		pvsByVG[pv.VGName] = append(pvsByVG[pv.VGName], pv)
	}

	changed := false
	liveActiveDataDisks := make(map[string]bool)
	diskConflicts := make(map[string]string)

	for pi := range cfg.Pools {
		p := &cfg.Pools[pi]
		poolHasLiveLayer := false
		poolDiskSet := make(map[string]bool)

		dmPartsForPool := dmSlavePartitionsForVG(sysRoot, p.VGName)
		vgPartSet := make(map[string]bool)
		var vgDataParts []string
		for _, pv := range pvsByVG[p.VGName] {
			if _, pNum := partitionDiskAndNumber(pv.PVName); pNum >= 3 {
				if !vgPartSet[pv.PVName] {
					vgPartSet[pv.PVName] = true
					vgDataParts = append(vgDataParts, pv.PVName)
				}
			}
		}
		for _, dp := range dmPartsForPool {
			if ent, ok := entryByPath[dp]; ok && isReservedCacheOrSpareLabel(ent.Label) {
				continue
			}
			if !vgPartSet[dp] {
				vgPartSet[dp] = true
				vgDataParts = append(vgDataParts, dp)
			}
		}
		sort.Strings(vgDataParts)

		for li := range p.Layers {
			layer := &p.Layers[li]
			if layer.MDDev != "" {
				arr, ok := arrByName[filepath.Base(layer.MDDev)]
				if !ok && strings.TrimSpace(layer.UUID) != "" {
					arr, ok = arrByUUID[strings.TrimSpace(layer.UUID)]
					if ok && layer.MDDev != "/dev/"+arr.Name {
						layer.MDDev = "/dev/" + arr.Name
						changed = true
					}
				}
				if !ok {
					continue
				}
				partSet := make(map[string]bool, len(arr.Members))
				liveParts := make([]string, 0, len(arr.Members))
				for _, member := range arr.Members {
					if strings.Contains(member, "(F)") {
						continue
					}
					partName := member
					if idx := strings.Index(member, "["); idx > 0 {
						partName = member[:idx]
					}
					if partName == "" {
						continue
					}
					partDev := filepath.Join("/dev", partName)
					if !isPartitionPresentInSysfs(partDev, sysRoot, hasSysRoot, byDev) {
						continue
					}
					if !partSet[partDev] {
						partSet[partDev] = true
						liveParts = append(liveParts, partDev)
					}
					if diskDev, _ := partitionDiskAndNumber(partDev); diskDev != "" {
						poolDiskSet[diskDev] = true
					}
				}
				sort.Strings(liveParts)
				if !equalStringSlice(layer.Partitions, liveParts) {
					layer.Partitions = liveParts
					changed = true
				}
				if len(liveParts) > 0 {
					poolHasLiveLayer = true
					var partUUIDs []string
					for _, lp := range liveParts {
						if ent, ok := entryByPath[lp]; ok && ent.PartUUID != "" {
							partUUIDs = append(partUUIDs, ent.PartUUID)
						}
					}
					if len(partUUIDs) > 0 && !equalStringSlice(layer.PartUUIDs, partUUIDs) {
						layer.PartUUIDs = partUUIDs
						changed = true
					}
				}
				continue
			}

			// MD-less layer (MDLevel == "basic", used by both single-disk basic and multi-disk jbod pools).
			expectedLabel := fmt.Sprintf("PUQ-%s-L%d", p.ID, layer.Index)
			var matchedParts []string
			matchedSet := make(map[string]bool)
			addMatch := func(part string) {
				if part == "" || matchedSet[part] {
					return
				}
				matchedSet[part] = true
				matchedParts = append(matchedParts, part)
			}

			// 1. Match by persisted PVUUID against live LVM PVs.
			for _, pvu := range layer.PVUUIDs {
				if pv, ok := pvByUUID[pvu]; ok && (pv.VGName == "" || pv.VGName == p.VGName) {
					addMatch(pv.PVName)
				}
			}
			// 2. Match within VG's live data PVs/dm-slaves by PartUUID, GPT label, or single-layer identity.
			if len(matchedParts) == 0 && len(vgDataParts) > 0 {
				partUUIDSet := make(map[string]bool, len(layer.PartUUIDs))
				for _, u := range layer.PartUUIDs {
					partUUIDSet[u] = true
				}
				for _, vp := range vgDataParts {
					if ent, ok := entryByPath[vp]; ok {
						if partUUIDSet[ent.PartUUID] || ent.Label == expectedLabel {
							addMatch(vp)
						}
					}
				}
				if len(matchedParts) == 0 && len(p.Layers) == 1 && len(vgDataParts) == 1 {
					addMatch(vgDataParts[0])
				}
			}
			// 3. Fallback when LVM VG is not yet activated: match by persisted PartUUID or GPT PARTLABEL.
			if len(matchedParts) == 0 {
				for _, u := range layer.PartUUIDs {
					if ent, ok := byPartUUID[u]; ok {
						addMatch(ent.PartPath)
					}
				}
			}
			if len(matchedParts) == 0 {
				if ents := byPartLabel[expectedLabel]; len(ents) == 1 {
					addMatch(ents[0].PartPath)
				} else if len(ents) > 1 {
					msg := fmt.Sprintf("Duplicate GPT label %s found across multiple drives for pool %s", expectedLabel, p.Name)
					for _, ent := range ents {
						if dd, _ := partitionDiskAndNumber(ent.PartPath); dd != "" {
							diskConflicts[dd] = msg
						}
					}
				}
			}

			// Detect split-brain: another drive holds active kernel/LVM ownership for the same pool label
			// while a different drive actually backs p.VGName.
			if len(matchedParts) > 0 {
				for _, ent := range byPartLabel[expectedLabel] {
					if !matchedSet[ent.PartPath] {
						if holders := kernelPartitionHolders(sysRoot, ent.PartPath); len(holders) > 0 {
							msg := fmt.Sprintf("Conflicting active partitions with label %s for pool %s", expectedLabel, p.Name)
							if dd, _ := partitionDiskAndNumber(ent.PartPath); dd != "" {
								diskConflicts[dd] = msg
							}
							for _, mp := range matchedParts {
								if dd, _ := partitionDiskAndNumber(mp); dd != "" {
									diskConflicts[dd] = msg
								}
							}
						}
					}
				}
				poolHasLiveLayer = true
				sort.Strings(matchedParts)
				if !equalStringSlice(layer.Partitions, matchedParts) {
					layer.Partitions = matchedParts
					changed = true
				}
				var partUUIDs []string
				var pvUUIDs []string
				for _, mp := range matchedParts {
					diskDev, _ := partitionDiskAndNumber(mp)
					if diskDev != "" {
						poolDiskSet[diskDev] = true
					}
					if ent, ok := entryByPath[mp]; ok && ent.PartUUID != "" {
						partUUIDs = append(partUUIDs, ent.PartUUID)
					}
					if pv, ok := livePVs[mp]; ok && pv.PVUUID != "" {
						pvUUIDs = append(pvUUIDs, pv.PVUUID)
					}
				}
				if len(partUUIDs) > 0 && !equalStringSlice(layer.PartUUIDs, partUUIDs) {
					layer.PartUUIDs = partUUIDs
					changed = true
				}
				if len(pvUUIDs) > 0 && !equalStringSlice(layer.PVUUIDs, pvUUIDs) {
					layer.PVUUIDs = pvUUIDs
					changed = true
				}
			}
		}

		if len(poolDiskSet) > 0 || poolHasLiveLayer {
			liveDisks := make([]string, 0, len(poolDiskSet))
			for d := range poolDiskSet {
				liveDisks = append(liveDisks, d)
				liveActiveDataDisks[d] = true
			}
			sort.Strings(liveDisks)
			if !equalStringSlice(p.Disks, liveDisks) {
				p.Disks = liveDisks
				changed = true
			}
		} else if len(disks) > 0 && len(p.Disks) > 0 {
			var present []string
			for _, dPath := range p.Disks {
				if _, ok := byDev[dPath]; ok {
					present = append(present, dPath)
				}
			}
			if !equalStringSlice(p.Disks, present) {
				p.Disks = present
				changed = true
			}
		}
		if len(disks) > 0 && len(p.Disks) > 0 {
			var diskIDs []string
			for _, dPath := range p.Disks {
				if d, ok := byDev[dPath]; ok && d.DiskUUID != "" {
					diskIDs = append(diskIDs, canonicalHotSpareDiskID(d.DiskUUID))
				}
			}
			if len(diskIDs) > 0 && !equalStringSlice(p.DiskIDs, diskIDs) {
				p.DiskIDs = diskIDs
				changed = true
			}
		}
	}

	if len(cfg.DeactivatedDisks) > 0 {
		for d := range liveActiveDataDisks {
			if _, exists := cfg.DeactivatedDisks[d]; exists {
				delete(cfg.DeactivatedDisks, d)
				changed = true
			}
		}
	}
	return changed, diskConflicts
}

// reconcilePoolsWithLiveMD preserves compatibility for callers/tests without disk inventory or LVM PV map.
func reconcilePoolsWithLiveMD(cfg *PoolsConfig, arrays []system.MDArrayInfo) bool {
	changed, _ := reconcilePoolsWithLiveStorage(cfg, nil, arrays, nil, "")
	return changed
}

func verifyDiskDataPartitionsFree(diskDev string, cfg PoolsConfig, livePVs map[string]livePVInfo, sysRoot string) error {
	if diskDev == "" {
		return nil
	}
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if part, holders := diskActiveDataHolders(sysRoot, diskDev); len(holders) > 0 {
		return fmt.Errorf("drive %s partition %s has active kernel holder(s) (%s)", diskDev, part, strings.Join(holders, ", "))
	}
	poolByLabel := make(map[string]string, len(cfg.Pools)*2)
	for _, p := range cfg.Pools {
		for _, l := range p.Layers {
			poolByLabel[fmt.Sprintf("PUQ-%s-L%d", p.ID, l.Index)] = p.Name
		}
		poolByLabel["PUQ-"+p.ID+"-L"] = p.Name
	}
	cacheByLabel := make(map[string]string, len(cfg.Caches))
	for _, c := range cfg.Caches {
		cacheByLabel[cachePartitionLabel(c.ID)] = c.ID
	}

	checkedParts := make(map[string]bool)
	for _, ent := range readAllGPTPartitionsWithSysRoot(diskDev, sysRoot) {
		if ent.PartNum < 3 {
			continue
		}
		checkedParts[ent.PartPath] = true
		if pv, ok := livePVs[ent.PartPath]; ok && pv.VGName != "" {
			return fmt.Errorf("drive %s partition %s is an active LVM physical volume in %s", diskDev, ent.PartPath, pv.VGName)
		}
		if pName, ok := poolByLabel[ent.Label]; ok {
			return fmt.Errorf("drive %s partition %s carries active pool label %s (%s)", diskDev, ent.PartPath, ent.Label, pName)
		}
		if cID, ok := cacheByLabel[ent.Label]; ok {
			return fmt.Errorf("drive %s partition %s carries active SSD cache label %s (%s)", diskDev, ent.PartPath, ent.Label, cID)
		}
	}
	for pvPath, pv := range livePVs {
		if pv.VGName == "" || checkedParts[pvPath] {
			continue
		}
		if pDisk, pNum := partitionDiskAndNumber(pvPath); pNum >= 3 && pDisk == diskDev {
			return fmt.Errorf("drive %s partition %s is an active LVM physical volume in %s", diskDev, pvPath, pv.VGName)
		}
	}
	return nil
}

func (m *Manager) verifyDiskFreeForAllocation(diskDev string, cfg PoolsConfig) error {
	livePVs := m.probeLiveLVMPVs()
	return verifyDiskDataPartitionsFree(diskDev, cfg, livePVs, "/sys")
}

func poolDataPVPaths(p PoolRecord) []string {
	var out []string
	seen := make(map[string]bool)
	for _, layer := range p.Layers {
		if layer.MDDev != "" {
			if !seen[layer.MDDev] {
				seen[layer.MDDev] = true
				out = append(out, layer.MDDev)
			}
			continue
		}
		for _, part := range layer.Partitions {
			if part != "" && !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

func existingBlockPaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func computePoolDataVGBytesFromPVS(p PoolRecord, caches []SSDCacheRecord, livePVs map[string]livePVInfo) (total, free uint64, ok bool) {
	if p.VGName == "" || len(livePVs) == 0 {
		return 0, 0, false
	}
	dataSet := make(map[string]bool)
	for _, pv := range poolDataPVPaths(p) {
		dataSet[filepath.Clean(pv)] = true
	}
	cacheSet := make(map[string]bool)
	for _, c := range caches {
		if c.PoolID != p.ID && c.VGName != p.VGName {
			continue
		}
		for _, part := range c.Partitions {
			cacheSet[filepath.Clean(part)] = true
		}
	}

	matched := 0
	for pvPath, pv := range livePVs {
		if pv.VGName != p.VGName {
			continue
		}
		cleanPV := filepath.Clean(pvPath)
		if cacheSet[cleanPV] {
			continue
		}
		if !dataSet[cleanPV] {
			// If dataSet is non-empty and this PV is a partition not listed as data, skip cache/spare partitions.
			if _, pNum := partitionDiskAndNumber(cleanPV); pNum >= 3 {
				if dPath, _ := partitionDiskAndNumber(cleanPV); dPath != "" {
					skip := false
					for _, ent := range readAllGPTPartitions(dPath) {
						if ent.PartPath == cleanPV && isReservedCacheOrSpareLabel(ent.Label) {
							skip = true
							break
						}
					}
					if skip {
						continue
					}
				}
			}
			if len(dataSet) > 0 && !strings.HasPrefix(filepath.Base(cleanPV), "md") {
				continue
			}
		}
		total += pv.SizeByte
		free += pv.FreeByte
		matched++
	}
	return total, free, matched > 0
}

func (m *Manager) queryPoolDataVGBytes(p PoolRecord, caches []SSDCacheRecord) (total, free uint64) {
	livePVs := m.probeLiveLVMPVs()
	if tot, fr, ok := computePoolDataVGBytesFromPVS(p, caches, livePVs); ok {
		return tot, fr
	}
	return queryVGBytes(p.VGName)
}

func canonicalHotSpareDiskID(id string) string {
	if !strings.HasPrefix(id, "path:") {
		return id
	}
	return "path:" + system.DiskPathFingerprint(strings.TrimPrefix(id, "path:"))
}

func diskLookupMaps(disks []system.DiskInfo) (map[string]system.DiskInfo, map[string]system.DiskInfo) {
	byID := make(map[string]system.DiskInfo, len(disks)*3)
	byDev := make(map[string]system.DiskInfo, len(disks))
	for _, d := range disks {
		byDev[d.DevPath] = d
		if d.DiskUUID != "" {
			byID[d.DiskUUID] = d
			byID[canonicalHotSpareDiskID(d.DiskUUID)] = d
		}
		if d.ByPath != "" {
			pathKey := "path:" + system.DiskPathFingerprint(d.ByPath)
			if _, exists := byID[pathKey]; !exists {
				byID[pathKey] = d
			}
		}
	}
	return byID, byDev
}

func resolveHotSpareDisk(hs HotSpareRecord, byID, byDev map[string]system.DiskInfo) (system.DiskInfo, bool) {
	if hs.DiskID != "" {
		if d, ok := byID[hs.DiskID]; ok {
			return d, true
		}
		d, ok := byID[canonicalHotSpareDiskID(hs.DiskID)]
		return d, ok
	}
	d, ok := byDev[hs.DiskDev]
	return d, ok
}

// resolveHotSpareRecords rebinds Hot Spare records through their stable
// PARTUUID and upgrades legacy path:/empty IDs when a real GPT UUID is present.
func resolveHotSpareRecords(cfg *PoolsConfig, disks []system.DiskInfo) bool {
	if cfg == nil || len(cfg.HotSpares) == 0 {
		return false
	}
	byID, byDev := diskLookupMaps(disks)
	changed := false
	for i := range cfg.HotSpares {
		hs := &cfg.HotSpares[i]
		if hs.DiskID != "" {
			canon := canonicalHotSpareDiskID(hs.DiskID)
			if canon != hs.DiskID {
				hs.DiskID = canon
				changed = true
			}
		}
		d, ok := resolveHotSpareDisk(*hs, byID, byDev)
		if !ok {
			continue
		}
		canonDiskID := canonicalHotSpareDiskID(d.DiskUUID)
		if canonDiskID != "" && (hs.DiskID == "" || (strings.HasPrefix(hs.DiskID, "path:") && !strings.HasPrefix(canonDiskID, "path:"))) {
			hs.DiskID = canonDiskID
			changed = true
		}
		if hs.DiskDev != d.DevPath {
			hs.DiskDev = d.DevPath
			changed = true
		}
	}
	return changed
}

// reconcileHotSpares enforces the Hot Spare invariant: a disk cannot be both a
// pool/cache member and a spare, and Boot USB devices are never valid spares.
// This also heals stale configs left by older device-letter shifts or races.
func reconcileHotSpares(cfg *PoolsConfig, disks []system.DiskInfo) bool {
	if cfg == nil || len(cfg.HotSpares) == 0 {
		return false
	}
	inUse := make(map[string]bool)
	for _, p := range cfg.Pools {
		for _, d := range p.Disks {
			inUse[d] = true
		}
	}
	for _, c := range cfg.Caches {
		for _, d := range c.Disks {
			inUse[d] = true
		}
	}
	bootUSB := make(map[string]bool)
	for _, d := range disks {
		if d.IsBootUSB {
			bootUSB[d.DevPath] = true
		}
	}
	kept := make([]HotSpareRecord, 0, len(cfg.HotSpares))
	for _, hs := range cfg.HotSpares {
		if inUse[hs.DiskDev] || bootUSB[hs.DiskDev] {
			continue
		}
		kept = append(kept, hs)
	}
	if len(kept) == len(cfg.HotSpares) {
		return false
	}
	cfg.HotSpares = kept
	return true
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func diskDeactivatedKey(d system.DiskInfo) string {
	if d.DiskUUID != "" {
		return d.DiskUUID
	}
	return d.DevPath
}

func isDiskDeactivated(cfg PoolsConfig, d system.DiskInfo) (string, bool) {
	if len(cfg.DeactivatedDisks) == 0 {
		return "", false
	}
	if d.DiskUUID != "" {
		if reason, ok := cfg.DeactivatedDisks[d.DiskUUID]; ok {
			return reason, true
		}
		if canon := canonicalHotSpareDiskID(d.DiskUUID); canon != d.DiskUUID {
			if reason, ok := cfg.DeactivatedDisks[canon]; ok {
				return reason, true
			}
		}
	}
	if d.DevPath != "" {
		if reason, ok := cfg.DeactivatedDisks[d.DevPath]; ok {
			return reason, true
		}
	}
	return "", false
}

func deleteDeactivatedDisk(cfg *PoolsConfig, d system.DiskInfo) bool {
	if cfg == nil || len(cfg.DeactivatedDisks) == 0 {
		return false
	}
	changed := false
	for _, k := range []string{d.DiskUUID, canonicalHotSpareDiskID(d.DiskUUID), d.DevPath} {
		if k == "" {
			continue
		}
		if _, ok := cfg.DeactivatedDisks[k]; ok {
			delete(cfg.DeactivatedDisks, k)
			changed = true
		}
	}
	return changed
}

// reconcileDeactivatedDisks migrates legacy /dev/sdX keys to stable DiskUUID keys
// and clears stale entries for disks actively serving online pools.
func reconcileDeactivatedDisks(cfg *PoolsConfig, disks []system.DiskInfo) bool {
	if cfg == nil || len(cfg.DeactivatedDisks) == 0 {
		return false
	}
	changed := false
	byDev := make(map[string]system.DiskInfo, len(disks))
	for _, d := range disks {
		byDev[d.DevPath] = d
		if d.DiskUUID != "" {
			if reason, ok := cfg.DeactivatedDisks[d.DevPath]; ok {
				if _, hasUUID := cfg.DeactivatedDisks[d.DiskUUID]; !hasUUID {
					cfg.DeactivatedDisks[d.DiskUUID] = reason
				}
				delete(cfg.DeactivatedDisks, d.DevPath)
				changed = true
			}
		}
	}
	for _, p := range cfg.Pools {
		for _, pd := range p.Disks {
			if d, ok := byDev[pd]; ok {
				if deleteDeactivatedDisk(cfg, d) {
					changed = true
				}
			} else if _, ok := cfg.DeactivatedDisks[pd]; ok {
				delete(cfg.DeactivatedDisks, pd)
				changed = true
			}
		}
	}
	for _, c := range cfg.Caches {
		for _, cd := range c.Disks {
			if d, ok := byDev[cd]; ok {
				if deleteDeactivatedDisk(cfg, d) {
					changed = true
				}
			} else if _, ok := cfg.DeactivatedDisks[cd]; ok {
				delete(cfg.DeactivatedDisks, cd)
				changed = true
			}
		}
		for _, cid := range c.DiskIDs {
			canon := canonicalHotSpareDiskID(cid)
			for _, k := range []string{cid, canon} {
				if k != "" {
					if _, ok := cfg.DeactivatedDisks[k]; ok {
						delete(cfg.DeactivatedDisks, k)
						changed = true
					}
				}
			}
		}
	}
	return changed
}

func deactivatedReasonCacheID(reason string) (string, bool) {
	const prefix = "Disconnected from SSD Cache ("
	if strings.HasPrefix(reason, prefix) && strings.HasSuffix(reason, ")") {
		id := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(reason, prefix), ")"))
		if id != "" {
			return id, true
		}
	}
	return "", false
}

func deactivatedReasonPoolName(reason string) (poolName string, kind string, ok bool) {
	if strings.HasPrefix(reason, "Disconnected from SSD Cache (") {
		return "", "", false
	}
	if strings.HasPrefix(reason, "Disconnected from ") {
		name := strings.TrimSpace(strings.TrimPrefix(reason, "Disconnected from "))
		return name, "disconnected", name != ""
	}
	if strings.HasPrefix(reason, "Replaced in ") {
		name := strings.TrimSpace(strings.TrimPrefix(reason, "Replaced in "))
		return name, "replaced", name != ""
	}
	if strings.HasPrefix(reason, "Failed in ") {
		rest := strings.TrimSpace(strings.TrimPrefix(reason, "Failed in "))
		if idx := strings.LastIndex(rest, " (md"); idx > 0 && strings.HasSuffix(rest, ")") {
			rest = strings.TrimSpace(rest[:idx])
		}
		return rest, "failed", rest != ""
	}
	return "", "", false
}

func isDeactivatedKeyPresent(key string, disks []system.DiskInfo) bool {
	if key == "" {
		return false
	}
	for _, d := range disks {
		if d.DevPath == key {
			return true
		}
		if d.DiskUUID != "" && (d.DiskUUID == key || canonicalHotSpareDiskID(d.DiskUUID) == key) {
			return true
		}
		if d.ByPath != "" && ("path:"+system.DiskPathFingerprint(d.ByPath)) == key {
			return true
		}
	}
	return false
}

// pruneResolvedDeactivatedDisks removes stale DeactivatedDisks entries for physically absent
// drives once their pool or SSD cache slots have been filled or the owning pool/cache was removed.
// Physically present drives remain marked Deactivated until unplugged or manually activated.
func pruneResolvedDeactivatedDisks(cfg *PoolsConfig, disks []system.DiskInfo, arrays []system.MDArrayInfo) bool {
	if cfg == nil {
		return false
	}
	changed := reconcileDeactivatedDisks(cfg, disks)
	if len(cfg.DeactivatedDisks) == 0 {
		return changed
	}

	byDev := make(map[string]system.DiskInfo, len(disks))
	for _, d := range disks {
		byDev[d.DevPath] = d
	}

	poolByName := make(map[string]PoolRecord, len(cfg.Pools))
	for _, p := range cfg.Pools {
		poolByName[p.Name] = p
	}
	cacheByID := make(map[string]SSDCacheRecord, len(cfg.Caches))
	for _, c := range cfg.Caches {
		cacheByID[c.ID] = c
	}

	poolUnassigned := make(map[string]int, len(cfg.Pools))
	poolKnown := make(map[string]bool, len(cfg.Pools))
	for _, p := range cfg.Pools {
		hasMD := false
		for _, l := range p.Layers {
			if l.MDDev != "" {
				hasMD = true
				break
			}
		}
		if len(arrays) == 0 && hasMD {
			continue
		}
		_, _, _, unassigned, _, _, _, _, _ := evaluatePoolHealthViewFull(p, arrays, byDev, nil, cfg.DeactivatedDisks)
		poolUnassigned[p.Name] = unassigned
		poolKnown[p.Name] = true
	}

	absentByPool := make(map[string][]string)
	for key, reason := range cfg.DeactivatedDisks {
		if isDeactivatedKeyPresent(key, disks) {
			continue
		}
		if cacheID, ok := deactivatedReasonCacheID(reason); ok {
			c, exists := cacheByID[cacheID]
			if !exists || len(c.Disks) >= cacheExpectedDiskCount(c) {
				delete(cfg.DeactivatedDisks, key)
				changed = true
			}
			continue
		}
		if poolName, _, ok := deactivatedReasonPoolName(reason); ok {
			if _, exists := poolByName[poolName]; !exists {
				delete(cfg.DeactivatedDisks, key)
				changed = true
				continue
			}
			if !poolKnown[poolName] {
				continue
			}
			if poolUnassigned[poolName] <= 0 {
				delete(cfg.DeactivatedDisks, key)
				changed = true
				continue
			}
			absentByPool[poolName] = append(absentByPool[poolName], key)
		}
	}

	for poolName, keys := range absentByPool {
		limit := poolUnassigned[poolName]
		if len(keys) <= limit {
			continue
		}
		sort.Strings(keys)
		for _, k := range keys[:len(keys)-limit] {
			delete(cfg.DeactivatedDisks, k)
			changed = true
		}
	}
	return changed
}

func computePoolDisconnectedDisks(p PoolRecord, unassignedMissing int, deactivated map[string]string, byUUID map[string]system.DiskInfo) []string {
	if unassignedMissing <= 0 || len(deactivated) == 0 {
		return nil
	}
	liveSet := make(map[string]bool, len(p.Disks))
	for _, pd := range p.Disks {
		liveSet[pd] = true
	}
	var absent []string
	var present []string
	for key, reason := range deactivated {
		poolName, kind, ok := deactivatedReasonPoolName(reason)
		if !ok || poolName != p.Name || (kind != "disconnected" && kind != "failed") {
			continue
		}
		if d, hasDisk := byUUID[key]; hasDisk {
			if liveSet[d.DevPath] {
				continue
			}
			present = append(present, d.DevPath)
		} else {
			if liveSet[key] {
				continue
			}
			absent = append(absent, key)
		}
	}
	sort.Strings(absent)
	sort.Strings(present)
	out := append(absent, present...)
	if len(out) > unassignedMissing {
		out = out[:unassignedMissing]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (m *Manager) setActiveErase(devPath string, active bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeErases == nil {
		m.activeErases = make(map[string]bool)
	}
	if active {
		m.activeErases[devPath] = true
	} else {
		delete(m.activeErases, devPath)
	}
}

func (m *Manager) isDiskBusy(cfg PoolsConfig, devPath, diskID string) (string, bool) {
	return m.isDiskBusyEx(cfg, devPath, diskID, false)
}

func (m *Manager) isDiskBusyEx(cfg PoolsConfig, devPath, diskID string, ignoreBenchmark bool) (string, bool) {
	m.mu.Lock()
	eraseActive := m.activeErases[devPath]
	var busyCacheLabel string
	for _, c := range cfg.Caches {
		if cacheRecordUsesDisk(c, devPath, diskID) {
			if job := m.jobs["cache:"+c.ID]; job != nil && job.Busy {
				busyCacheLabel = job.Label
				break
			}
		}
	}
	m.mu.Unlock()
	if eraseActive {
		return "Secure Erase", true
	}
	if busyCacheLabel != "" {
		return busyCacheLabel, true
	}
	if ignoreBenchmark {
		return "", false
	}

	m.benchmarkMu.Lock()
	defer m.benchmarkMu.Unlock()
	for _, job := range m.benchmarkJobs {
		if job == nil || (job.Status != benchmarkStatusQueued && job.Status != benchmarkStatusRunning) {
			continue
		}
		if job.Device == devPath || (diskID != "" && job.DiskID == diskID) {
			return "Drive Benchmark", true
		}
	}
	return "", false
}

// Overview returns live status of pools, encrypted Btrfs volumes, disks, MD arrays, and foreign volumes.
func (m *Manager) Overview() (StorageOverview, error) {
	return m.collectOverview()
}

func (m *Manager) collectOverview() (StorageOverview, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return StorageOverview{}, err
	}

	sysInfo := system.CollectSystemInfo()
	livePVs := m.probeLiveLVMPVs()
	var diskConflicts map[string]string
	reconcileCfg := func(target *PoolsConfig) bool {
		changed, conflicts := reconcilePoolsWithLiveStorage(target, sysInfo.Disks, sysInfo.Arrays, livePVs, "/sys")
		if len(conflicts) > 0 {
			diskConflicts = conflicts
		}
		// Reconcile SSD caches BEFORE hot spares so shifted cache disks are not
		// falsely misread during hot spare deduplication.
		if !m.isCacheMutationActive() {
			changed = m.reconcileCacheDevices(target, sysInfo.Disks) || changed
		}
		changed = resolveHotSpareRecords(target, sysInfo.Disks) || changed
		changed = reconcileHotSpares(target, sysInfo.Disks) || changed
		changed = pruneResolvedDeactivatedDisks(target, sysInfo.Disks, sysInfo.Arrays) || changed
		return changed
	}
	cfgChanged := reconcileCfg(&cfg)
	diskPool := make(map[string]PoolRecord)
	for _, p := range cfg.Pools {
		for _, d := range p.Disks {
			diskPool[d] = p
		}
	}

	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	md1Members := extractMDMemberDisks(sysInfo.Arrays, "md1")
	hasMD1 := hasMD1Array(sysInfo.Arrays)
	poolNamesByID := make(map[string]string, len(cfg.Pools))
	for _, p := range cfg.Pools {
		poolNamesByID[p.ID] = p.Name
	}
	hotSpareByDisk := make(map[string]HotSpareRecord, len(cfg.HotSpares))
	for _, hs := range cfg.HotSpares {
		hotSpareByDisk[hs.DiskDev] = hs
	}
	cacheByDisk := make(map[string]SSDCacheRecord)
	cacheGroupByDisk := make(map[string]string)
	cacheGroupByID := make(map[string]string)
	cacheGroupSeq := make(map[string]int)
	for _, cache := range cfg.Caches {
		cacheGroupSeq[cache.PoolID]++
		group := fmt.Sprintf("SSD Cache Group %d", cacheGroupSeq[cache.PoolID])
		cacheGroupByID[cache.ID] = group
		for _, dev := range cache.Disks {
			cacheByDisk[dev] = cache
			cacheGroupByDisk[dev] = group
		}
	}

	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}

	// Detect kernel-failed/evicted RAID members and auto-record as Deactivated BEFORE pruning resolved absent entries.
	failedDisks := extractFailedMDDisks(sysInfo.Arrays, cfg.Pools)
	var newDeactivated []struct {
		key     string
		devPath string
		reason  string
	}
	for devPath, reason := range failedDisks {
		d, hasDisk := byDev[devPath]
		if hasDisk {
			if _, exists := isDiskDeactivated(cfg, d); exists {
				continue
			}
			key := diskDeactivatedKey(d)
			cfg.DeactivatedDisks[key] = reason
			newDeactivated = append(newDeactivated, struct {
				key     string
				devPath string
				reason  string
			}{key: key, devPath: devPath, reason: reason})
		} else if _, exists := cfg.DeactivatedDisks[devPath]; !exists {
			cfg.DeactivatedDisks[devPath] = reason
			newDeactivated = append(newDeactivated, struct {
				key     string
				devPath string
				reason  string
			}{key: devPath, devPath: devPath, reason: reason})
		}
	}
	if len(newDeactivated) > 0 {
		for _, item := range newDeactivated {
			go m.emitChange("disk_deactivated", "warning", fmt.Sprintf("Drive %s deactivated", item.devPath), item.reason)
		}
	}
	if pruneResolvedDeactivatedDisks(&cfg, sysInfo.Disks, sysInfo.Arrays) {
		cfgChanged = true
	}

	// Auto-promote any USB disk that is already part of system RAID (md0/md1) or pools/caches/hotspares to Internal Storage.
	usbInternalDirty := false
	for _, d := range sysInfo.Disks {
		if d.IsBootUSB || d.BusType != "USB" {
			continue
		}
		if md0Members[d.Name] || md1Members[d.Name] || isUSBInternal(d, cfg) {
			if cfg.InternalUSBDisks == nil {
				cfg.InternalUSBDisks = make(map[string]bool)
			}
			if !cfg.InternalUSBDisks[d.DevPath] {
				cfg.InternalUSBDisks[d.DevPath] = true
				usbInternalDirty = true
			}
			if d.ByPath != "" && !cfg.InternalUSBDisks[d.ByPath] {
				cfg.InternalUSBDisks[d.ByPath] = true
				usbInternalDirty = true
			}
			if d.DiskUUID != "" && !cfg.InternalUSBDisks[d.DiskUUID] {
				cfg.InternalUSBDisks[d.DiskUUID] = true
				usbInternalDirty = true
			}
		}
	}
	if cfgChanged || len(newDeactivated) > 0 || usbInternalDirty {
		m.scheduleReconcileSave()
	}

	externalDrives := probeExternalDrives(sysInfo.Disks, cfg)
	extMountedByDev := make(map[string]bool, len(externalDrives))
	for _, ed := range externalDrives {
		extMountedByDev[ed.DevPath] = ed.Mounted
	}

	unsynced := []string{}
	diskViews := make([]StorageDiskView, 0, len(sysInfo.Disks))
	bayNum := 0
	for _, d := range sysInfo.Disks {
		if d.IsBootUSB {
			continue
		}
		dv := StorageDiskView{
			DiskInfo:     d,
			InSystemRAID: isDiskFullyInSystemRAID(d.Name, md0Members, md1Members, hasMD1),
		}
		if d.BusType == "USB" {
			if isUSBInternal(d, cfg) {
				dv.USBMode = "internal"
			} else {
				dv.USBMode = "external"
			}
		}
		bayNum++
		dv.BayNumber = bayNum
		if dv.USBMode == "external" {
			dv.Status = "External USB"
			if extMountedByDev[d.DevPath] {
				dv.AllocationRole = "External Device (Mounted)"
			} else {
				dv.AllocationRole = "External Device"
			}
			dv.FreeDataBytes = 0
		} else if reason, hasConflict := diskConflicts[d.DevPath]; hasConflict {
			dv.Status = "Conflict"
			dv.ConflictReason = reason
			dv.AllocationRole = "Storage Conflict"
			dv.FreeDataBytes = 0
		} else if reason, deact := isDiskDeactivated(cfg, d); deact {
			dv.Status = "Deactivated"
			dv.AllocationRole = "Deactivated (" + reason + ")"
			dv.FreeDataBytes = 0
		} else if p, ok := diskPool[d.DevPath]; ok {
			dv.Status = "Healthy"
			dv.PoolID = p.ID
			dv.PoolName = p.Name
			dv.AllocationRole = p.Name
		} else if hs, ok := hotSpareByDisk[d.DevPath]; ok {
			dv.Status = "Hot Spare"
			dv.FreeDataBytes = AvailableDataBytes(d.SizeBytes)
			labels := make([]string, 0, len(hs.PoolIDs)+len(hs.CacheIDs))
			for _, pid := range hs.PoolIDs {
				if pName, ok := poolNamesByID[pid]; ok {
					labels = append(labels, pName)
				}
			}
			for _, cid := range hs.CacheIDs {
				if label, ok := cacheGroupByID[cid]; ok {
					labels = append(labels, label)
				}
			}
			if len(labels) == 0 {
				dv.AllocationRole = "Hot Spare (Global)"
			} else {
				dv.AllocationRole = "Hot Spare (" + strings.Join(labels, ", ") + ")"
			}
		} else if cache, ok := cacheByDisk[d.DevPath]; ok {
			dv.Status = "SSD Cache"
			dv.PoolID = cache.PoolID
			dv.PoolName = poolNamesByID[cache.PoolID]
			dv.AllocationRole = cacheGroupByDisk[d.DevPath]
			dv.FreeDataBytes = 0
		} else if freeErr := verifyDiskDataPartitionsFree(d.DevPath, cfg, livePVs, "/sys"); freeErr != nil {
			dv.Status = "Conflict"
			dv.ConflictReason = freeErr.Error()
			dv.AllocationRole = "In Use (LVM/DM Conflict)"
			dv.FreeDataBytes = 0
		} else {
			dv.FreeDataBytes = AvailableDataBytes(d.SizeBytes)
			dv.AllocationRole = "-"
			if dv.InSystemRAID {
				dv.Status = "Initialized"
			} else if d.SizeBytes >= 14*1024*1024*1024 && !d.ReadOnly {
				dv.Status = "Not Initialized"
				unsynced = append(unsynced, d.DevPath)
			} else {
				dv.Status = "Small / Reserved"
			}
		}
		if dv.USBMode != "external" && !dv.InSystemRAID && md0Members[d.Name] && hasMD1 && !md1Members[d.Name] && dv.Status != "Deactivated" && dv.Status != "Not Initialized" {
			unsynced = append(unsynced, d.DevPath)
		}
		diskViews = append(diskViews, dv)
	}

	var collectorErrors []string
	var collectorDegraded bool
	cacheViews := make([]SSDCacheStatus, 0, len(cfg.Caches))
	for _, rec := range cfg.Caches {
		cs, deg, errTxt := m.cacheStatusCached(rec)
		if deg {
			collectorDegraded = true
		}
		if errTxt != "" {
			collectorErrors = append(collectorErrors, errTxt)
		}
		cacheViews = append(cacheViews, *cs)
	}
	mdProg := readMDStatProgress()

	// Snapshot in-memory job/scrub/defrag/foreign maps under m.mu without blocking
	// other goroutines during external lvm/btrfs/cryptsetup subprocess calls.
	m.mu.Lock()
	sysSyncJob, sysSyncDisks := m.resolveSystemSyncJobLocked(mdProg)
	poolJobs := make(map[string]*PoolJobStatus, len(cfg.Pools))
	for _, p := range cfg.Pools {
		if job := m.poolLiveJobLocked(p, mdProg); job != nil {
			poolJobs[p.ID] = job
		}
	}
	scrubSnap := make(map[string]ScrubStatus, len(m.scrubs))
	for k, v := range m.scrubs {
		if v != nil {
			scrubSnap[k] = *v
		}
	}
	defragSnap := make(map[string]ScrubStatus, len(m.defrags))
	for k, v := range m.defrags {
		if v != nil {
			defragSnap[k] = *v
		}
	}
	balanceSnap := make(map[string]ScrubStatus, len(m.balances))
	for k, v := range m.balances {
		if v != nil {
			balanceSnap[k] = *v
		}
	}
	expandingSnap := make(map[string]bool, len(m.expandingVols))
	for k, v := range m.expandingVols {
		expandingSnap[k] = v
	}
	foreignSnap := make(map[string]ForeignVolume, len(m.foreignMnts))
	for k, v := range m.foreignMnts {
		foreignSnap[k] = v
	}
	m.mu.Unlock()

	if sysSyncJob != nil && sysSyncJob.Busy && len(sysSyncDisks) > 0 {
		syncSet := make(map[string]bool, len(sysSyncDisks))
		for _, sd := range sysSyncDisks {
			syncSet[sd] = true
		}
		for i := range diskViews {
			if syncSet[diskViews[i].DevPath] && (diskViews[i].Status == "Not Initialized" || diskViews[i].Status == "Initialized") {
				diskViews[i].Status = "Initializing"
				diskViews[i].AllocationRole = "Initializing 12 GiB System RAID"
			}
		}
	}

	byUUID := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		if d.DiskUUID != "" {
			byUUID[d.DiskUUID] = d
		}
	}

	poolViews := make([]PoolView, 0, len(cfg.Pools))
	poolViewByID := make(map[string]PoolView, len(cfg.Pools))
	for _, p := range cfg.Pools {
		var tot, free uint64
		var deg bool
		var errTxt string
		if pTot, pFree, ok := computePoolDataVGBytesFromPVS(p, cfg.Caches, livePVs); ok {
			tot, free = pTot, pFree
		} else {
			tot, free, deg, errTxt = m.queryVGBytesCached(p.VGName)
		}
		if deg {
			collectorDegraded = true
		}
		if errTxt != "" {
			collectorErrors = append(collectorErrors, errTxt)
		}
		liveJob := poolJobs[p.ID]
		hSt, hSum, insuff, unassignedMissing, degDrives, rebDrives, remTol, canRep, minRepBytes := evaluatePoolHealthViewFull(p, sysInfo.Arrays, byDev, liveJob, cfg.DeactivatedDisks)
		disconnected := computePoolDisconnectedDisks(p, unassignedMissing, cfg.DeactivatedDisks, byUUID)
		var expBytes uint64
		if hSt == "healthy" && (liveJob == nil || !liveJob.Busy) {
			expBytes = computePoolExpandableBytes(p, byDev)
		}
		pv := PoolView{
			PoolRecord:              p,
			VGTotalBytes:            tot,
			VGFreeBytes:             free,
			State:                   poolDisplayState(hSt, liveJob),
			HealthStatus:            hSt,
			HealthSummary:           hSum,
			InsufficientDrives:      insuff,
			UnassignedMissingDrives: unassignedMissing,
			DegradedDrives:          degDrives,
			RebuildingDrives:        rebDrives,
			RemainingTolerance:      remTol,
			CanRepair:               canRep,
			MinRepairDiskBytes:      minRepBytes,
			RequiredSpareBytes:      requiredSpareBytes(p, byDev),
			MissingDriveSlots:       unassignedMissing,
			DisconnectedDisks:       disconnected,
			ActiveJob:               liveJob,
			AllowedRAIDTargets:      AllowedRAIDTransitions(p),
			ExpandableBytes:         expBytes,
			CanExpandCapacity:       expBytes >= MinSliceBytes,
		}
		for _, cv := range cacheViews {
			if cv.PoolID != p.ID {
				continue
			}
			if (cv.Status == "Locked" || cv.Status == "Busy") && cv.MissingSlots == 0 {
				continue
			}
			cacheJobBusy := cv.ActiveJob != nil && cv.ActiveJob.Busy
			cacheResyncing := cv.Status == "Resyncing" && cv.MissingSlots == 0
			cacheBroken := cv.MissingSlots > 0 || (cv.Status != "Healthy" && cv.Status != "Saving cached data" && !cacheResyncing)
			if !cacheBroken && !cacheJobBusy && !cacheResyncing {
				continue
			}
			effectiveMissing := cv.MissingSlots
			if cacheJobBusy && cv.ActiveJob.Operation == "repair" && effectiveMissing > 0 {
				effectiveMissing--
			}
			cacheFullRepair := (cacheResyncing || cacheJobBusy) && effectiveMissing == 0 && cv.Status != "Inactive" && cv.Status != "Offline" && cv.Status != "Crashed"
			if cacheFullRepair {
				if pv.HealthStatus == "healthy" || pv.HealthStatus == "warning" {
					pv.HealthStatus = "syncing"
				}
			} else {
				if pv.HealthStatus == "healthy" || pv.HealthStatus == "warning" || pv.HealthStatus == "syncing" {
					pv.HealthStatus = "degraded"
				}
				miss := effectiveMissing
				if miss <= 0 {
					miss = 1
				}
				pv.UnassignedMissingDrives += miss
			}
			desc := fmt.Sprintf("SSD Cache Group is %s", cv.Status)
			if cv.MissingSlots > 0 {
				desc += fmt.Sprintf(" (%d missing SSD slot(s))", cv.MissingSlots)
			}
			if cv.Message != "" {
				desc += " — " + cv.Message
			}
			if pv.HealthSummary == "" {
				pv.HealthSummary = desc
			} else if !strings.Contains(pv.HealthSummary, desc) {
				pv.HealthSummary = desc + "; " + pv.HealthSummary
			}
			if pv.ActiveJob == nil && cacheJobBusy {
				jobCopy := *cv.ActiveJob
				pv.ActiveJob = &jobCopy
			}
		}
		pv.State = poolDisplayState(pv.HealthStatus, pv.ActiveJob)
		poolViews = append(poolViews, pv)
		poolViewByID[p.ID] = pv
	}

	volViews := make([]VolumeView, 0, len(cfg.Volumes))
	dedupSnap := m.snapshotDedupStates()
	opsHistSnap := m.snapshotVolumeOpsHistory()
	nativeDevs := make(map[string]bool)
	var lowCapAlerts []VolumeView
	type volMountCheck struct {
		vol        VolumeRecord
		mounted    bool
		tot, free  uint64
		lowCapWarn bool
	}
	mountResults := make([]volMountCheck, 0, len(cfg.Volumes))
	for _, v := range cfg.Volumes {
		nativeDevs[v.LVPath] = true
		nativeDevs[filepath.Join("/dev/mapper", v.MapperName)] = true
		mounted, tot, used, free := inspectBtrfsMount(v.MountPath)
		lowCapWarn := false
		if mounted && tot > 0 && v.LowCapacityThresholdPct > 0 {
			lowCapWarn = free*100 < tot*uint64(v.LowCapacityThresholdPct)
		}
		mountResults = append(mountResults, volMountCheck{
			vol:        v,
			mounted:    mounted,
			tot:        tot,
			free:       free,
			lowCapWarn: lowCapWarn,
		})
		scState, scNote := "idle", ""
		if st, ok := scrubSnap[v.ID]; ok {
			scState = st.State
			scNote = st.Note
		}
		dfState, dfNote := "idle", ""
		if dst, ok := defragSnap[v.ID]; ok {
			dfState = dst.State
			dfNote = dst.Note
		}
		balState, balNote := "idle", ""
		if bst, ok := balanceSnap[v.ID]; ok {
			balState = bst.State
			balNote = bst.Note
		}
		dedupState, dedupNote, dedupSaved, lastDedupAt := "idle", "", uint64(0), ""
		if dst, ok := dedupSnap[v.ID]; ok {
			dedupState = dst.State
			dedupNote = dst.Note
			dedupSaved = dst.CumulativeSaved
			lastDedupAt = dst.FinishedAt
		}
		parentPV := poolViewByID[v.PoolID]
		parentHealth := parentPV.HealthStatus
		if parentHealth == "" {
			parentHealth = "healthy"
		}
		lastOps := make(map[string]VolumeOperationRecord)
		for opKey, rec := range opsHistSnap[v.ID] {
			lastOps[opKey] = rec
		}
		if _, hasBench := lastOps["benchmark"]; !hasBench {
			m.volBenchmarkMu.Lock()
			if !m.volBenchmarkRecordsLoaded {
				m.loadVolumeBenchmarkRecordsLocked()
			}
			if rec, ok := m.volBenchmarkRecords[v.ID]; ok && len(rec.Results) > 0 {
				var rMBps, wMBps, rIOPS, wIOPS float64
				for _, res := range rec.Results {
					if res.TestType == "read" {
						rMBps = res.Read.ThroughputMBps
						rIOPS = res.Read.IOPS
					} else if res.TestType == "write" {
						wMBps = res.Write.ThroughputMBps
						wIOPS = res.Write.IOPS
					}
				}
				lastOps["benchmark"] = VolumeOperationRecord{
					Op:         "benchmark",
					Status:     "completed",
					StartedAt:  rec.RunAt,
					FinishedAt: rec.RunAt,
					Summary:    fmt.Sprintf("Read %.1f MB/s · Write %.1f MB/s", rMBps, wMBps),
					Details:    fmt.Sprintf("Size: %d GiB · Read: %.0f IOPS · Write: %.0f IOPS", rec.SizeGiB, rIOPS, wIOPS),
				}
			}
			m.volBenchmarkMu.Unlock()
		}
		var lastOpsOut map[string]VolumeOperationRecord
		if len(lastOps) > 0 {
			lastOpsOut = lastOps
		}
		volViews = append(volViews, VolumeView{
			VolumeRecord:       v,
			Mounted:            mounted,
			TotalBytes:         tot,
			UsedBytes:          used,
			FreeBytes:          free,
			LowCapacityWarning: lowCapWarn,
			PoolHealthStatus:   parentHealth,
			Expanding:          expandingSnap[v.ID],
			ActiveJob:          parentPV.ActiveJob,
			ScrubState:         scState,
			ScrubNote:          scNote,
			DefragState:        dfState,
			DefragNote:         dfNote,
			BalanceState:       balState,
			BalanceNote:        balNote,
			DedupState:         dedupState,
			DedupNote:          dedupNote,
			DedupSavedBytes:    dedupSaved,
			LastDedupAt:        lastDedupAt,
			LastOperations:     lastOpsOut,
		})
	}
	m.mu.Lock()
	for _, mr := range mountResults {
		if mr.lowCapWarn && !m.lowCapNotified[mr.vol.ID] {
			m.lowCapNotified[mr.vol.ID] = true
			lowCapAlerts = append(lowCapAlerts, VolumeView{
				VolumeRecord: mr.vol,
				TotalBytes:   mr.tot,
				FreeBytes:    mr.free,
			})
		} else if !mr.lowCapWarn {
			delete(m.lowCapNotified, mr.vol.ID)
		}
	}
	m.mu.Unlock()

	for i := range volViews {
		volViews[i].State = volumeDisplayState(volViews[i])
	}
	// A volume-level scrub/defrag/balance/expansion is visible as a pool operation too.
	for i := range poolViews {
		if poolViews[i].ActiveJob == nil || !poolViews[i].ActiveJob.Busy {
			for _, v := range volViews {
				if v.PoolID != poolViews[i].ID {
					continue
				}
				if v.DefragState == "running" {
					poolViews[i].ActiveJob = &PoolJobStatus{
						Operation: "defrag",
						Label:     "Analyzing",
						Busy:      true,
					}
					break
				}
				if v.BalanceState == "running" {
					poolViews[i].ActiveJob = &PoolJobStatus{
						Operation: "balance",
						Label:     "Balancing",
						Busy:      true,
					}
					break
				}
				if v.DedupState == "running" {
					poolViews[i].ActiveJob = &PoolJobStatus{
						Operation: "dedup",
						Label:     "Deduplicating",
						Busy:      true,
					}
					break
				}
			}
		}
		if isActiveState(poolViews[i].State) {
			continue
		}
		for _, v := range volViews {
			if v.PoolID != poolViews[i].ID {
				continue
			}
			if isActiveState(v.State) {
				poolViews[i].State = v.State
				break
			}
		}
	}

	foreignList := m.discoverForeignVolumesCached(sysInfo.Disks, diskPool, nativeDevs, foreignSnap)

	for _, lv := range lowCapAlerts {
		pct := 0
		if lv.TotalBytes > 0 {
			pct = int((lv.FreeBytes * 100) / lv.TotalBytes)
		}
		go m.emitChange(
			"volume_low_capacity",
			"warning",
			fmt.Sprintf("Low capacity on %s", lv.Name),
			fmt.Sprintf("Only %d%% free capacity remaining (threshold: %d%%).", pct, lv.LowCapacityThresholdPct),
		)
	}

	md0Dir := "/mnt/md0"
	if m.rt != nil && m.rt.MD0Dir != "" {
		md0Dir = m.rt.MD0Dir
	}
	sysStorage := system.CollectSystemStorageStats(md0Dir)

	sysSyncBusy := sysSyncJob != nil && sysSyncJob.Busy
	healthStatus, healthSummary := evaluateStorageHealth(sysInfo.Arrays, poolViews, volViews, unsynced, sysSyncBusy)
	overviewState := overviewDisplayState(healthStatus, poolViews, volViews, sysSyncBusy)
	hotSpareViews := buildHotSpareViews(cfg, sysInfo.Disks)

	lvmLocked, lvmOp := m.lvmLockState()
	lastErr := strings.Join(collectorErrors, "; ")
	var staleWarn string
	if collectorDegraded {
		staleWarn = "LVM telemetry probe timed out or is busy; showing cached pool/cache capacity."
	}

	ov := StorageOverview{
		State:               overviewState,
		HealthStatus:        healthStatus,
		HealthSummary:       healthSummary,
		Pools:               poolViews,
		Volumes:             volViews,
		Disks:               diskViews,
		Arrays:              sysInfo.Arrays,
		ForeignVolumes:      foreignList,
		ExternalDrives:      externalDrives,
		UnsyncedSystemDisks: unsynced,
		HotSpares:           cfg.HotSpares,
		HotSpareViews:       hotSpareViews,
		SSDCaches:           cacheViews,
		Settings:            normalizeStorageSettings(cfg.Settings, cfg.Pools),
		SystemStorage:       sysStorage,
		SystemSyncJob:       sysSyncJob,
		LocationWarnings:    m.SystemLocationWarnings(volViews),
		Degraded:            collectorDegraded,
		Stale:               collectorDegraded,
		StaleWarning:        staleWarn,
		LVMLocked:           lvmLocked,
		LVMOperation:        lvmOp,
		CollectorLastError:  lastErr,
	}
	normalizeOverviewSlices(&ov)
	return ov, nil
}

func (m *Manager) requireInitializedActiveDisk(devPath string, cfg PoolsConfig, md0Members map[string]bool, byDev map[string]system.DiskInfo) (system.DiskInfo, error) {
	return m.requireInitializedActiveDiskEx(devPath, cfg, md0Members, byDev, false)
}

func (m *Manager) requireInitializedActiveDiskEx(devPath string, cfg PoolsConfig, md0Members map[string]bool, byDev map[string]system.DiskInfo, allowHotSpare bool) (system.DiskInfo, error) {
	info, ok := byDev[devPath]
	if !ok {
		return system.DiskInfo{}, fmt.Errorf("unknown disk %s", devPath)
	}
	if info.IsBootUSB || info.ReadOnly {
		return system.DiskInfo{}, fmt.Errorf("disk %s is read-only/protected", devPath)
	}
	if info.BusType == "USB" && !isUSBInternal(info, cfg) {
		return system.DiskInfo{}, fmt.Errorf("USB drive %s is in External Device mode; convert it to Internal Storage first", devPath)
	}
	for _, p := range cfg.Pools {
		for _, d := range p.Disks {
			if d == devPath {
				return system.DiskInfo{}, fmt.Errorf("disk %s already belongs to pool %s", devPath, p.Name)
			}
		}
	}
	if c := cacheForDisk(cfg, devPath, info.DiskUUID); c != nil {
		return system.DiskInfo{}, fmt.Errorf("disk %s is used by SSD cache %s", devPath, c.ID)
	}
	if !allowHotSpare {
		for _, hs := range cfg.HotSpares {
			if hs.DiskDev == devPath || (hs.DiskID != "" && info.DiskUUID != "" && canonicalHotSpareDiskID(hs.DiskID) == canonicalHotSpareDiskID(info.DiskUUID)) {
				return system.DiskInfo{}, fmt.Errorf("disk %s is assigned as a Hot Spare", devPath)
			}
		}
	}
	if _, deact := isDiskDeactivated(cfg, info); deact {
		return system.DiskInfo{}, fmt.Errorf("drive %s is deactivated; activate it first", devPath)
	}
	if !md0Members[info.Name] {
		return system.DiskInfo{}, fmt.Errorf("drive %s is not initialized; initialize its 12 GiB system RAID first", devPath)
	}
	if busyOp, busy := m.isDiskBusy(cfg, info.DevPath, info.DiskUUID); busy {
		return system.DiskInfo{}, fmt.Errorf("drive %s is currently busy (%s)", devPath, busyOp)
	}
	if err := m.verifyDiskFreeForAllocation(info.DevPath, cfg); err != nil {
		return system.DiskInfo{}, err
	}
	return info, nil
}

func rollbackCreatedPool(vgName string, layers []MDLayerRecord, disks []string) {
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	if vgName != "" {
		_ = runCmd("", noUdevEnv, "lvm", "vgremove", "-f", "-y", vgName)
	}
	for _, layer := range layers {
		if layer.MDDev != "" {
			_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", layer.MDDev)
			_ = runCmd("", nil, "mdadm", "--stop", layer.MDDev)
		} else {
			for _, part := range layer.Partitions {
				_ = runCmd("", noUdevEnv, "lvm", "pvremove", "-ff", "-y", part)
			}
		}
	}
	for _, d := range disks {
		_ = wipeDataPartitions(d)
	}
}

// CreatePool partitions selected disks past 12 GiB, builds mdadm RAID layer(s) + LVM VG (reserving DRBD space),
// and optionally creates the first mandatory LUKS2 + Btrfs volume.
func (m *Manager) CreatePool(req CreatePoolRequest) (*PoolRecord, *VolumeRecord, error) {
	passphrase, ok := m.rt.MasterKey()
	if !ok {
		return nil, nil, errors.New("system is locked in Stage 1")
	}

	poolName := strings.TrimSpace(req.Name)
	if poolName == "" {
		poolName = "Pool 1"
	}

	cfg, err := m.loadConfig()
	if err != nil {
		return nil, nil, err
	}

	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	for _, d := range req.Disks {
		if _, err := m.requireInitializedActiveDisk(d, cfg, md0Members, byDev); err != nil {
			return nil, nil, err
		}
	}

	plan, err := m.Plan(req.RAIDType, req.Disks)
	if err != nil {
		return nil, nil, err
	}

	// Clean any residual GPT data partitions (>= 3) on verified free disks before slicing.
	releaseLVM, err := m.beginLVMOp("", "Creating Storage Pool")
	if err != nil {
		return nil, nil, err
	}
	defer releaseLVM()

	for _, diskDev := range req.Disks {
		if err := wipeDataPartitions(diskDev); err != nil {
			return nil, nil, err
		}
	}

	poolID := shortRandomID("p")
	vgName := "puqvg_" + poolID
	layers := make([]MDLayerRecord, 0, len(plan.Layers))
	pvDevs := make([]string, 0, len(plan.Layers))
	var syncingMDs []string
	nextMD := nextFreeMDNumber()
	rolledBack := false
	rollback := func() {
		if !rolledBack {
			rolledBack = true
			rollbackCreatedPool(vgName, layers, req.Disks)
		}
	}

	for _, lp := range plan.Layers {
		sliceMiB := lp.SliceBytes / (1024 * 1024)
		parts := make([]string, 0, len(lp.Disks))
		for _, diskDev := range lp.Disks {
			partPath, err := appendGPTPartition(diskDev, sliceMiB, fmt.Sprintf("PUQ-%s-L%d", poolID, lp.Index))
			if err != nil {
				rollback()
				return nil, nil, fmt.Errorf("partition %s for layer %d: %w", diskDev, lp.Index, err)
			}
			parts = append(parts, partPath)
		}

		if lp.MDLevel == "basic" {
			pvDevs = append(pvDevs, parts[0])
			layers = append(layers, MDLayerRecord{
				Index:      lp.Index,
				MDLevel:    lp.MDLevel,
				SliceBytes: lp.SliceBytes,
				Partitions: parts,
			})
			continue
		}

		mdDev := fmt.Sprintf("/dev/md%d", nextMD)
		nextMD++
		mdName := fmt.Sprintf("%s_l%d", poolID, lp.Index)
		isRedundant := len(parts) >= 2 && (lp.MDLevel == "raid1" || lp.MDLevel == "raid5" || lp.MDLevel == "raid6" || lp.MDLevel == "raid10")
		args := []string{
			"--create", mdDev,
			"--level=" + lp.MDLevel,
			fmt.Sprintf("--raid-devices=%d", len(parts)),
			"--metadata=1.2",
			"--homehost=puqnas",
			"--name=" + mdName,
		}
		if !isRedundant {
			args = append(args, "--assume-clean")
		}
		args = append(args, "--force", "--run")
		if isRedundant {
			args = append(args, "--bitmap=internal")
			syncingMDs = append(syncingMDs, mdDev)
		}
		args = append(args, parts...)
		if err := runCmd("", nil, "mdadm", args...); err != nil {
			rollback()
			return nil, nil, fmt.Errorf("create MD layer %s: %w", mdDev, err)
		}
		uuid := inspectMDUUID(mdDev)
		pvDevs = append(pvDevs, mdDev)
		layers = append(layers, MDLayerRecord{
			Index:      lp.Index,
			MDDev:      mdDev,
			UUID:       uuid,
			MDLevel:    lp.MDLevel,
			SliceBytes: lp.SliceBytes,
			Partitions: parts,
		})
	}

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	for _, pv := range pvDevs {
		if err := runCmd("", noUdevEnv, "lvm", "pvcreate", "-ff", "-y", pv); err != nil {
			rollback()
			return nil, nil, fmt.Errorf("pvcreate %s: %w", pv, err)
		}
	}
	vgArgs := append([]string{"vgcreate", vgName}, pvDevs...)
	if err := runCmd("", noUdevEnv, "lvm", vgArgs...); err != nil {
		rollback()
		return nil, nil, fmt.Errorf("vgcreate %s: %w", vgName, err)
	}

	diskIDs := make([]string, 0, len(req.Disks))
	for _, dPath := range req.Disks {
		if d, ok := byDev[dPath]; ok && d.DiskUUID != "" {
			diskIDs = append(diskIDs, canonicalHotSpareDiskID(d.DiskUUID))
		}
	}
	poolRec := PoolRecord{
		ID:               poolID,
		Name:             poolName,
		RAIDType:         plan.RAIDType,
		AllowDiscards:    req.AllowDiscards,
		Disks:            append([]string(nil), req.Disks...),
		DiskIDs:          diskIDs,
		VGName:           vgName,
		Layers:           layers,
		TotalUsableBytes: plan.TotalUsableBytes,
		DRBDReserveBytes: DRBDReserveBytes,
		CreatedAt:        time.Now().UTC().Format(time.RFC3339),
	}

	var volRec *VolumeRecord
	if req.CreateInitialVolume {
		vName := strings.TrimSpace(req.VolumeName)
		if vName == "" {
			vName = "Volume 1"
		}
		vol, err := m.provisionEncryptedBtrfsVolume(poolRec, nil, vName, req.VolumeSizeMiB, req.VolumeSizeMiB == 0, passphrase)
		if err != nil {
			rollback()
			return nil, nil, err
		}
		volRec = vol
	}

	if err := m.updateConfig(func(latest *PoolsConfig) error {
		latest.Pools = append(latest.Pools, poolRec)
		if volRec != nil {
			latest.Volumes = append(latest.Volumes, *volRec)
		}
		return nil
	}); err != nil {
		rollback()
		return nil, nil, fmt.Errorf("persist pools.json: %w", err)
	}
	if len(syncingMDs) > 0 {
		m.watchMDProgressAsync(poolRec.ID, poolRec.Name, "resync", "Resyncing RAID array", 1, 1, syncingMDs, nil)
	}
	return &poolRec, volRec, nil
}

// CreateVolume creates an additional mandatory LUKS2 + Btrfs volume inside an existing Pool.
func (m *Manager) CreateVolume(req CreateVolumeRequest) (*VolumeRecord, error) {
	passphrase, ok := m.rt.MasterKey()
	if !ok {
		return nil, errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var pool *PoolRecord
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == req.PoolID {
			pool = &cfg.Pools[i]
			break
		}
	}
	if pool == nil {
		return nil, fmt.Errorf("pool %q not found", req.PoolID)
	}

	releaseLVM, err := m.beginLVMOp(pool.VGName, "Creating Volume")
	if err != nil {
		return nil, err
	}
	defer releaseLVM()

	vName := strings.TrimSpace(req.Name)
	if vName == "" {
		vName = fmt.Sprintf("Volume %d", len(cfg.Volumes)+1)
	}
	vol, err := m.provisionEncryptedBtrfsVolume(*pool, cfg.Caches, vName, req.SizeMiB, req.UseMax || req.SizeMiB == 0, passphrase)
	if err != nil {
		return nil, err
	}
	if err := m.updateConfig(func(latest *PoolsConfig) error {
		latest.Volumes = append(latest.Volumes, *vol)
		return nil
	}); err != nil {
		return nil, err
	}
	return vol, nil
}

func (m *Manager) provisionEncryptedBtrfsVolume(pool PoolRecord, caches []SSDCacheRecord, name string, sizeMiB uint64, useMax bool, passphrase string) (*VolumeRecord, error) {
	_, freeBytes := m.queryPoolDataVGBytes(pool, caches)
	if freeBytes <= pool.DRBDReserveBytes+MinSliceBytes {
		return nil, errors.New("insufficient free VG space after 128 MiB DRBD metadata reserve")
	}
	maxUsable := alignDown(freeBytes-pool.DRBDReserveBytes, SliceAlignBytes)
	targetBytes := maxUsable
	if !useMax && sizeMiB > 0 {
		reqBytes := alignDown(sizeMiB*1024*1024, SliceAlignBytes)
		if reqBytes < MinSliceBytes {
			return nil, errors.New("minimum volume size is 256 MiB")
		}
		if reqBytes > maxUsable {
			// Tolerate up to 64 MiB rounding delta from MD superblock/bitmap and LVM VG extent overhead.
			if reqBytes-maxUsable <= 64*1024*1024 {
				reqBytes = maxUsable
			} else {
				return nil, fmt.Errorf("requested %d MiB exceeds pool free space (%d MiB available after DRBD reserve)",
					sizeMiB, maxUsable/(1024*1024))
			}
		}
		targetBytes = reqBytes
	}

	volID := shortRandomID("v")
	lvName := "lv_" + volID
	lvPath := fmt.Sprintf("/dev/%s/%s", pool.VGName, lvName)
	mapperName := "puqvol_" + volID
	mapperPath := filepath.Join("/dev/mapper", mapperName)
	mountPath := filepath.Join(volumesMountDir, volID)
	sizeMBArg := fmt.Sprintf("%dM", targetBytes/(1024*1024))

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	lvArgs := []string{"lvcreate", "-y", "-L", sizeMBArg, "-n", lvName, pool.VGName}
	lvArgs = append(lvArgs, existingBlockPaths(poolDataPVPaths(pool))...)
	if err := runCmd("", noUdevEnv, "lvm", lvArgs...); err != nil {
		return nil, fmt.Errorf("lvcreate %s: %w", lvPath, err)
	}
	_ = runCmd("", noUdevEnv, "lvm", "vgchange", "-ay", pool.VGName)

	if err := runCmd(passphrase, noUdevEnv, "cryptsetup",
		"luksFormat",
		"--type", "luks2",
		"--batch-mode",
		"--cipher", "aes-xts-plain64",
		"--key-size", "512",
		"--hash", "sha256",
		"--pbkdf", "argon2id",
		"--pbkdf-memory", "262144",
		"--pbkdf-parallel", "2",
		"--label", "PUQ-"+volID,
		"--key-file=-",
		lvPath,
	); err != nil {
		return nil, fmt.Errorf("luksFormat %s: %w", lvPath, err)
	}

	if err := openLUKS2Volume(passphrase, noUdevEnv, lvPath, mapperName, pool.AllowDiscards); err != nil {
		return nil, fmt.Errorf("cryptsetup open %s: %w", lvPath, err)
	}

	if err := runCmd("", nil, "mkfs.btrfs", "-f", "-L", "PUQ-"+volID, mapperPath); err != nil {
		return nil, fmt.Errorf("mkfs.btrfs %s: %w", mapperPath, err)
	}
	if err := os.MkdirAll(mountPath, 0o755); err != nil {
		return nil, err
	}
	mountOpts := btrfsMountOptions("noatime", 30, pool.AllowDiscards)
	if err := runCmd("", nil, "mount", "-t", "btrfs", "-o", mountOpts, mapperPath, mountPath); err != nil {
		return nil, fmt.Errorf("mount btrfs %s: %w", mountPath, err)
	}
	if err := runCmd("", nil, "btrfs", "subvolume", "create", filepath.Join(mountPath, "@shares")); err != nil {
		return nil, fmt.Errorf("create @shares subvolume: %w", err)
	}

	return &VolumeRecord{
		ID:                      volID,
		PoolID:                  pool.ID,
		Name:                    name,
		AtimeMode:               "noatime",
		CommitIntervalSec:       30,
		LowCapacityThresholdPct: 20,
		LVName:                  lvName,
		LVPath:                  lvPath,
		MapperName:              mapperName,
		MountPath:               mountPath,
		SizeBytes:               targetBytes,
		FSType:                  "btrfs",
		Encryption:              "luks2",
		CreatedAt:               time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// ExpandVolume grows an existing volume online (lvextend -> cryptsetup resize -> btrfs resize max)
// while keeping DRBDReserveBytes unallocated in its VG.
func (m *Manager) ExpandVolume(volID string, addMiB uint64, useMax bool) error {
	if !useMax && addMiB == 0 {
		return errors.New("specify add_mib > 0 or use_max: true")
	}
	passphrase, ok := m.rt.MasterKey()
	if !ok {
		return errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}

	var volIdx = -1
	var pool *PoolRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			volIdx = i
			break
		}
	}
	if volIdx < 0 {
		return fmt.Errorf("volume %q not found", volID)
	}
	vol := cfg.Volumes[volIdx]
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == vol.PoolID {
			pool = &cfg.Pools[i]
			break
		}
	}
	if pool == nil {
		return errors.New("parent pool not found")
	}
	if busy, lbl := m.isPoolBusy(*pool); busy {
		return fmt.Errorf("cannot expand volume while pool is busy (%s)", lbl)
	}

	releaseLVM, err := m.beginLVMOp(pool.VGName, "Expanding Volume")
	if err != nil {
		return err
	}
	defer releaseLVM()

	_, freeBytes := m.queryPoolDataVGBytes(*pool, cfg.Caches)
	if freeBytes <= pool.DRBDReserveBytes+SliceAlignBytes {
		return errors.New("no expandable capacity left above 128 MiB DRBD reserve")
	}
	maxAdd := alignDown(freeBytes-pool.DRBDReserveBytes, SliceAlignBytes)
	addBytes := maxAdd
	if !useMax && addMiB > 0 {
		reqAdd := alignDown(addMiB*1024*1024, SliceAlignBytes)
		if reqAdd > maxAdd {
			reqAdd = maxAdd
		}
		addBytes = reqAdd
	}
	if addBytes < SliceAlignBytes {
		return errors.New("expand delta too small")
	}

	m.mu.Lock()
	m.expandingVols[vol.ID] = true
	m.mu.Unlock()
	m.emitJobProgress(pool.ID)
	defer func() {
		m.mu.Lock()
		delete(m.expandingVols, vol.ID)
		m.mu.Unlock()
		m.emitJobProgress(pool.ID)
	}()

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	extArgs := []string{"lvextend", "-y", fmt.Sprintf("-L+%dM", addBytes/(1024*1024)), vol.LVPath}
	extArgs = append(extArgs, existingBlockPaths(poolDataPVPaths(*pool))...)
	if err := runCmd("", noUdevEnv, "lvm", extArgs...); err != nil {
		return fmt.Errorf("lvextend: %w", err)
	}
	if err := runCmd(passphrase, noUdevEnv, "cryptsetup", "resize", vol.MapperName); err != nil {
		return fmt.Errorf("cryptsetup resize: %w", err)
	}
	if err := runCmd("", nil, "btrfs", "filesystem", "resize", "max", vol.MountPath); err != nil {
		return fmt.Errorf("btrfs resize max: %w", err)
	}

	if err := m.updateConfig(func(latest *PoolsConfig) error {
		for i := range latest.Volumes {
			if latest.Volumes[i].ID == volID {
				latest.Volumes[i].SizeBytes += addBytes
				break
			}
		}
		return nil
	}); err != nil {
		return err
	}
	m.emitChange("volume_expanded", "info", fmt.Sprintf("Storage — Expanded %s", vol.Name), fmt.Sprintf("The system successfully expanded %s.", vol.Name))
	return nil
}

func (m *Manager) setDeletingVolume(volID string, deleting bool) {
	if m == nil || volID == "" {
		return
	}
	m.mu.Lock()
	if m.deletingVols == nil {
		m.deletingVols = make(map[string]bool)
	}
	if deleting {
		m.deletingVols[volID] = true
	} else {
		delete(m.deletingVols, volID)
	}
	m.mu.Unlock()
}

func (m *Manager) isDeletingVolume(volID string) bool {
	if m == nil || volID == "" {
		return false
	}
	m.mu.Lock()
	v := m.deletingVols[volID]
	m.mu.Unlock()
	return v
}

func mdArrayActiveInMDStat(mdDev string) (present bool, inactive bool) {
	base := filepath.Base(mdDev)
	raw, err := os.ReadFile("/proc/mdstat")
	if err != nil {
		return false, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && strings.TrimSuffix(fields[0], ":") == base {
			return true, strings.EqualFold(fields[2], "inactive")
		}
	}
	return false, false
}

func normalizeMDUUID(u string) string {
	u = strings.TrimSpace(strings.ToLower(u))
	u = strings.ReplaceAll(u, ":", "")
	u = strings.ReplaceAll(u, "-", "")
	return u
}

func stopInactiveMDConflicts(targetUUID string, partitions []string) bool {
	wantUUID := normalizeMDUUID(targetUUID)
	partBases := make(map[string]bool, len(partitions))
	for _, p := range partitions {
		if b := filepath.Base(strings.TrimSpace(p)); b != "" {
			partBases[b] = true
		}
	}
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return false
	}
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "md") {
			continue
		}
		mdBaseDir := filepath.Join("/sys/block", name, "md")
		stateRaw, err := os.ReadFile(filepath.Join(mdBaseDir, "array_state"))
		if err != nil {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(string(stateRaw)))
		uuidRaw, _ := os.ReadFile(filepath.Join(mdBaseDir, "uuid"))
		gotUUID := normalizeMDUUID(string(uuidRaw))

		matches := wantUUID != "" && gotUUID == wantUUID
		if !matches && len(partBases) > 0 {
			if devs, derr := os.ReadDir(mdBaseDir); derr == nil {
				for _, de := range devs {
					if strings.HasPrefix(de.Name(), "dev-") && partBases[strings.TrimPrefix(de.Name(), "dev-")] {
						matches = true
						break
					}
				}
			}
		}
		if !matches {
			continue
		}
		if st != "" && st != "inactive" && st != "clear" {
			return true
		}
		devPath := filepath.Join("/dev", name)
		if runCmd("", nil, "mdadm", "--run", devPath) == nil {
			if st2Raw, rerr := os.ReadFile(filepath.Join(mdBaseDir, "array_state")); rerr == nil {
				st2 := strings.ToLower(strings.TrimSpace(string(st2Raw)))
				if st2 != "" && st2 != "inactive" && st2 != "clear" {
					return true
				}
			}
		}
		_ = runCmd("", nil, "mdadm", "--stop", devPath)
	}
	return false
}

func collectMatchingMDPartitions(targetUUID string, hintPartitions []string) []string {
	wantUUID := normalizeMDUUID(targetUUID)
	if wantUUID == "" {
		return nil
	}
	seen := make(map[string]bool)
	var cands []string
	addCand := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			cands = append(cands, p)
		}
	}
	for _, p := range hintPartitions {
		addCand(p)
	}
	for _, pat := range []string{"/dev/sd*[0-9]", "/dev/vd*[0-9]", "/dev/nvme*p[0-9]"} {
		matches, _ := filepath.Glob(pat)
		for _, m := range matches {
			addCand(m)
		}
	}
	var members []boot.MDMemberMeta
	for _, part := range cands {
		out, err := boot.ExaminePartitionFull(part)
		if err != nil {
			continue
		}
		meta, ok := boot.ParseExamineFull(part, out)
		if !ok || normalizeMDUUID(meta.UUID) != wantUUID {
			continue
		}
		members = append(members, meta)
	}
	if len(members) == 0 {
		return nil
	}
	var maxEvents uint64
	var bestRD int
	for i, m := range members {
		if i == 0 || m.Events > maxEvents || (m.Events == maxEvents && m.RaidDevices > bestRD) {
			maxEvents = m.Events
			bestRD = m.RaidDevices
		}
	}
	var bestParts []string
	for _, m := range members {
		if m.RaidDevices == bestRD && m.Events == maxEvents {
			bestParts = append(bestParts, m.PartPath)
		}
	}
	if len(bestParts) == 0 {
		for _, m := range members {
			bestParts = append(bestParts, m.PartPath)
		}
	}
	return bestParts
}

func assembleMDLayerOperable(layer MDLayerRecord) {
	if layer.MDDev == "" || layer.UUID == "" {
		return
	}
	if stopInactiveMDConflicts(layer.UUID, layer.Partitions) {
		return
	}
	present, inactive := mdArrayActiveInMDStat(layer.MDDev)
	if present && !inactive {
		return
	}
	if inactive {
		if err := runCmd("", nil, "mdadm", "--run", layer.MDDev); err == nil {
			if p2, in2 := mdArrayActiveInMDStat(layer.MDDev); p2 && !in2 {
				return
			}
		}
		_ = runCmd("", nil, "mdadm", "--stop", layer.MDDev)
	}
	if err := runCmd("", nil, "mdadm", "--assemble", layer.MDDev, "--uuid="+layer.UUID, "--run"); err == nil {
		return
	}
	if err := runCmd("", nil, "mdadm", "--assemble", layer.MDDev, "--uuid="+layer.UUID, "--force", "--run"); err == nil {
		return
	}
	if parts := collectMatchingMDPartitions(layer.UUID, layer.Partitions); len(parts) > 0 {
		args := append([]string{"--assemble", layer.MDDev, "--force", "--run"}, parts...)
		if err := runCmd("", nil, "mdadm", args...); err == nil {
			return
		}
	}
	_ = runCmd("", nil, "mdadm", "--assemble", layer.MDDev, "--uuid="+layer.UUID, "--force", "--run", "--scan")
}

func poolLVsPresent(expectedLVs []string) bool {
	if len(expectedLVs) == 0 {
		return true
	}
	for _, lv := range expectedLVs {
		if strings.TrimSpace(lv) == "" {
			continue
		}
		if _, err := os.Stat(lv); err != nil {
			return false
		}
	}
	return true
}

func activatePoolVGOperable(vgName string, noUdevEnv []string, expectedLVs ...string) error {
	if vgName == "" {
		return nil
	}
	_ = runCmd("", noUdevEnv, "lvm", "vgscan")
	if err := runCmd("", noUdevEnv, "lvm", "vgchange", "-ay", vgName); err == nil && poolLVsPresent(expectedLVs) {
		return nil
	}
	if err := runCmd("", noUdevEnv, "lvm", "vgchange", "-ay", "--activationmode", "degraded", vgName); err == nil && poolLVsPresent(expectedLVs) {
		return nil
	}
	err := runCmd("", noUdevEnv, "lvm", "vgchange", "-ay", "--activationmode", "partial", vgName)
	if !poolLVsPresent(expectedLVs) {
		_ = runCmd("", noUdevEnv, "lvm", "vgmknodes", vgName)
	}
	return err
}

func ensureLUKSMappedOperable(passphrase string, noUdevEnv []string, lvPath, mapperName string, allowDiscards bool) error {
	mapperPath := filepath.Join("/dev/mapper", mapperName)
	if _, err := os.Stat(mapperPath); err == nil {
		if runCmd("", noUdevEnv, "cryptsetup", "status", mapperName) == nil {
			return nil
		}
		_ = runCmd("", noUdevEnv, "cryptsetup", "close", mapperName)
	}
	for i := 0; i < 10; i++ {
		if _, err := os.Stat(lvPath); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	return openLUKS2Volume(passphrase, noUdevEnv, lvPath, mapperName, allowDiscards)
}

func btrfsMountFallbackOptions(atimeMode string, commitSec int, allowDiscards bool) []string {
	primary := btrfsMountOptions(atimeMode, commitSec, allowDiscards)
	atimeOpt := normalizeAtimeMode(atimeMode)
	return []string{
		primary,
		"degraded," + primary,
		fmt.Sprintf("clear_cache,space_cache=v2,%s", atimeOpt),
		"usebackuproot," + primary,
		fmt.Sprintf("degraded,usebackuproot,clear_cache,space_cache=v2,%s", atimeOpt),
	}
}

func mountBtrfsOperable(mapperPath, mountPath, atimeMode string, commitSec int, allowDiscards bool) error {
	if mounted, _, _, _ := inspectBtrfsMount(mountPath); mounted {
		return nil
	}
	if err := os.MkdirAll(mountPath, 0o755); err != nil {
		return err
	}
	var lastErr error
	for i, opts := range btrfsMountFallbackOptions(atimeMode, commitSec, allowDiscards) {
		if err := runCmd("", nil, "mount", "-t", "btrfs", "-o", opts, mapperPath, mountPath); err == nil {
			if i > 0 {
				log.Printf("mounted %s at %s using resilient fallback options (%s)", mapperPath, mountPath, opts)
			}
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

// EnsureNativePoolsMounted checks if any configured encrypted volume is unmounted and mounts
// all operable pools/volumes in the background (even while degraded or resyncing).
func (m *Manager) EnsureNativePoolsMounted() bool {
	if m == nil || m.rt == nil {
		return false
	}
	key, ok := m.rt.MasterKey()
	if !ok || key == "" {
		return false
	}
	cfg, err := m.loadConfig()
	if err != nil || len(cfg.Volumes) == 0 {
		return false
	}
	needMount := false
	for _, v := range cfg.Volumes {
		if m.isDeletingVolume(v.ID) || m.isPoolCrashed(v.PoolID, cfg) {
			continue
		}
		if mounted, _, _, _ := inspectBtrfsMount(v.MountPath); !mounted {
			needMount = true
			break
		}
	}
	if !needMount {
		return false
	}
	mountedNow := m.autoMountNativePoolsCount(key)
	if mountedNow > 0 {
		_ = m.ReconcileFileServices()
		m.InvalidateOverviewCache()
		m.emitChange("volume_auto_mounted", "info", "Storage — Encrypted volume(s) mounted", fmt.Sprintf("Mounted %d storage volume(s).", mountedNow))
		return true
	}
	return false
}

// AutoMountNativePools runs upon Stage 2 unlock to assemble pools, activate LVM VGs,
// unlock native LUKS2 volumes, and mount Btrfs filesystems cleanly.
func (m *Manager) AutoMountNativePools(passphrase string) {
	_ = m.autoMountNativePoolsCount(passphrase)
}

func (m *Manager) autoMountNativePoolsCount(passphrase string) int {
	m.autoMountMu.Lock()
	defer m.autoMountMu.Unlock()

	cfg, err := m.loadConfig()
	if err != nil {
		return 0
	}
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")

	expectedLVsByPool := make(map[string][]string, len(cfg.Pools))
	for _, v := range cfg.Volumes {
		if v.PoolID != "" && v.LVPath != "" {
			expectedLVsByPool[v.PoolID] = append(expectedLVsByPool[v.PoolID], v.LVPath)
		}
	}
	for _, p := range cfg.Pools {
		for _, layer := range p.Layers {
			assembleMDLayerOperable(layer)
		}
		applyPoolStripeCache(p)
		_ = activatePoolVGOperable(p.VGName, noUdevEnv, expectedLVsByPool[p.ID]...)
	}

	poolAllowDiscards := make(map[string]bool, len(cfg.Pools))
	for _, p := range cfg.Pools {
		poolAllowDiscards[p.ID] = p.AllowDiscards
	}
	mountedCount := 0
	for _, v := range cfg.Volumes {
		if m.isDeletingVolume(v.ID) || m.isPoolCrashed(v.PoolID, cfg) {
			continue
		}
		if mounted, _, _, _ := inspectBtrfsMount(v.MountPath); mounted {
			continue
		}
		allowDiscards := poolAllowDiscards[v.PoolID]
		if err := ensureLUKSMappedOperable(passphrase, noUdevEnv, v.LVPath, v.MapperName, allowDiscards); err != nil {
			log.Printf("auto-mount unlock failed for %s (%s): %v", v.Name, v.LVPath, err)
			continue
		}
		mapperPath := filepath.Join("/dev/mapper", v.MapperName)
		if err := mountBtrfsOperable(mapperPath, v.MountPath, v.AtimeMode, m.effectiveCommitSec(v.CommitIntervalSec), allowDiscards); err != nil {
			log.Printf("auto-mount btrfs failed for %s (%s): %v", v.Name, v.MountPath, err)
			continue
		}
		mountedCount++
	}
	applyRAIDSpeedLimits(cfg.Settings.SpeedLimitMinKB, cfg.Settings.SpeedLimitMaxKB)
	if os.Geteuid() == 0 {
		system.TuneBlockDevices(system.DefaultTuningOptions())
	}
	m.cleanupHotSpareDrives(cfg)
	m.purgeSharedFoldersNotInVolumes(cfg.Volumes)
	return mountedCount
}

func (m *Manager) cleanupHotSpareDrives(cfg PoolsConfig) {
	if len(cfg.HotSpares) == 0 {
		return
	}
	sysInfo := system.CollectSystemInfo()
	byID, byDev := diskLookupMaps(sysInfo.Disks)
	for _, hs := range cfg.HotSpares {
		d, ok := resolveHotSpareDisk(hs, byID, byDev)
		if !ok || d.IsBootUSB || d.ReadOnly {
			continue
		}
		if poolForDisk(cfg, d.DevPath) != nil || cacheForDisk(cfg, d.DevPath, d.DiskUUID) != nil {
			continue
		}
		cleanupOrphanCacheAndBenchPartitions(cfg, d.DevPath)
	}
}

func (m *Manager) mountVolumeRecord(cfg PoolsConfig, vol VolumeRecord, key string) error {
	m.autoMountMu.Lock()
	defer m.autoMountMu.Unlock()

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	allowDiscards := false
	for _, p := range cfg.Pools {
		if p.ID != vol.PoolID {
			continue
		}
		allowDiscards = p.AllowDiscards
		for _, layer := range p.Layers {
			assembleMDLayerOperable(layer)
		}
		applyPoolStripeCache(p)
		if err := activatePoolVGOperable(p.VGName, noUdevEnv, vol.LVPath); err != nil {
			return fmt.Errorf("activate pool %s: %w", p.Name, err)
		}
	}
	if err := ensureLUKSMappedOperable(key, noUdevEnv, vol.LVPath, vol.MapperName, allowDiscards); err != nil {
		return fmt.Errorf("unlock volume %s: %w", vol.Name, err)
	}
	mapperPath := filepath.Join("/dev/mapper", vol.MapperName)
	if err := mountBtrfsOperable(mapperPath, vol.MountPath, vol.AtimeMode, m.effectiveCommitSec(vol.CommitIntervalSec), allowDiscards); err != nil {
		return fmt.Errorf("mount volume %s: %w", vol.Name, err)
	}
	return nil
}

// MountVolume unlocks and mounts an encrypted native volume using the master key.
func (m *Manager) MountVolume(id string) error {
	key, ok := m.rt.MasterKey()
	if !ok {
		return errors.New("system is locked in Stage 1")
	}
	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	for _, vol := range cfg.Volumes {
		if vol.ID == id {
			return m.mountVolumeRecord(cfg, vol, key)
		}
	}
	return fmt.Errorf("volume %q not found", id)
}

// StartScrub runs a 2-phase Data Scrubbing job (Phase 1: btrfs scrub; Phase 2: mdadm parity check).
func (m *Manager) StartScrub(volID string) (*ScrubStatus, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return nil, err
	}
	var vol *VolumeRecord
	var pool *PoolRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("volume %q not found", volID)
	}
	for i := range cfg.Pools {
		if cfg.Pools[i].ID == vol.PoolID {
			pool = &cfg.Pools[i]
			break
		}
	}
	if pool != nil {
		if busy, _ := m.isPoolBusy(*pool); busy {
			return nil, errors.New("Unable to run data scrubbing because the storage pool is busy")
		}
	}

	m.mu.Lock()
	if cur, ok := m.scrubs[volID]; ok && cur.State == "running" {
		m.mu.Unlock()
		cp := *cur
		return &cp, nil
	}
	st := &ScrubStatus{
		VolumeID:  volID,
		State:     "running",
		Note:      "Phase 1: running btrfs scrub",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	m.scrubs[volID] = st
	m.mu.Unlock()
	m.recordVolumeOp(volID, "scrub", "running", st.StartedAt, "", "Phase 1: running btrfs scrub", "", "")
	jobs.MirrorJob(jobs.Job{
		ID:        "storage-scrub-" + volID,
		Zone:      jobs.ZoneStorage,
		Title:     "Data Scrubbing (" + vol.Name + ")",
		Phase:     st.Note,
		Type:      "storage_scrub",
		Service:   "storage",
		Target:    vol.Name,
		Status:    jobs.StatusRunning,
		Progress:  10,
		CreatedAt: st.StartedAt,
		StartedAt: st.StartedAt,
	})

	go func(v VolumeRecord, p *PoolRecord, startedAt string) {
		if err := runCmd("", nil, "btrfs", "scrub", "start", "-B", v.MountPath); err != nil {
			errMsg := "Phase 1 btrfs scrub failed: " + err.Error()
			m.setScrubState(v.ID, "failed", errMsg)
			m.recordVolumeOp(v.ID, "scrub", "failed", startedAt, time.Now().UTC().Format(time.RFC3339), "Data Scrub failed", "", errMsg)
			m.emitChange("scrub_failed", "error", "Data Scrubbing failed on "+v.Name, err.Error())
			return
		}
		checkedLayers := 0
		activeLayers := 0
		if p != nil {
			m.setScrubState(v.ID, "running", "Phase 2: verifying RAID parity / mirrors")
			for _, layer := range p.Layers {
				if layer.MDDev == "" || len(layer.Partitions) < 2 || layer.MDLevel == "raid0" || layer.MDLevel == "linear" {
					continue
				}
				mdName := filepath.Base(layer.MDDev)
				syncPath := filepath.Join("/sys/block", mdName, "md", "sync_action")
				curRaw, _ := os.ReadFile(syncPath)
				curAction := strings.TrimSpace(string(curRaw))
				if curAction == "idle" || curAction == "" {
					if os.WriteFile(syncPath, []byte("check\n"), 0o644) == nil {
						checkedLayers++
					}
				} else {
					activeLayers++
				}
			}
		}
		note := formatScrubCompletionNote(checkedLayers, activeLayers)
		m.setScrubState(v.ID, "completed", note)
		finishedAt := time.Now().UTC().Format(time.RFC3339)
		m.recordVolumeOp(v.ID, "scrub", "completed", startedAt, finishedAt, note, fmt.Sprintf("Checked RAID layers: %d, already active: %d", checkedLayers, activeLayers), "")
		poolID := ""
		if p != nil {
			poolID = p.ID
		}
		m.persistScrubResult(v.ID, poolID, finishedAt, note)
		m.emitChange("scrub_completed", "info", "Data Scrubbing completed on "+v.Name, note)
	}(*vol, pool, st.StartedAt)

	cp := *st
	return &cp, nil
}

func (m *Manager) setScrubState(volID, state, note string) {
	m.mu.Lock()
	if cur, ok := m.scrubs[volID]; ok {
		cur.State = state
		cur.Note = note
	}
	m.mu.Unlock()
	jStatus := jobs.StatusRunning
	pct := 55
	switch state {
	case "completed":
		jStatus = jobs.StatusCompleted
		pct = 100
	case "failed":
		jStatus = jobs.StatusFailed
	case "cancelled":
		jStatus = jobs.StatusCancelled
	}
	jobs.MirrorJob(jobs.Job{
		ID:       "storage-scrub-" + volID,
		Zone:     jobs.ZoneStorage,
		Title:    "Data Scrubbing (" + volID + ")",
		Phase:    note,
		Type:     "storage_scrub",
		Service:  "storage",
		Target:   volID,
		Status:   jStatus,
		Progress: pct,
	})
}

// ReadSMART runs `smartctl -j -i -H -A` on a physical disk safely.
func (m *Manager) ReadSMART(diskName string) (*SMARTInfo, error) {
	pre := system.CollectPreflight()
	var found *system.DiskInfo
	for i := range pre.Disks {
		if pre.Disks[i].Name == diskName {
			found = &pre.Disks[i]
			break
		}
	}
	if found == nil {
		return nil, fmt.Errorf("unknown disk %q", diskName)
	}
	if found.IsBootUSB {
		return nil, errors.New("SMART is not available for Boot USB")
	}

	var stdout bytes.Buffer
	cmd := exec.Command("smartctl", "-j", "-i", "-H", "-A", found.DevPath)
	cmd.Stdout = &stdout
	cmd.Stderr = &stdout
	_ = cmd.Run()

	info := &SMARTInfo{
		Device:     found.DevPath,
		Model:      found.Model,
		Attributes: []SMARTAttribute{},
	}

	var parsed struct {
		ModelName   string `json:"model_name"`
		Serial      string `json:"serial_number"`
		SmartStatus struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temperature struct {
			Current int `json:"current"`
		} `json:"temperature"`
		PowerOnTime struct {
			Hours int `json:"hours"`
		} `json:"power_on_time"`
		ATAAttributes struct {
			Table []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
				Raw  struct {
					String string `json:"string"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
		Smartctl struct {
			Messages []struct {
				String string `json:"string"`
			} `json:"messages"`
		} `json:"smartctl"`
	}

	if json.Unmarshal(stdout.Bytes(), &parsed) == nil {
		if parsed.ModelName != "" {
			info.Model = parsed.ModelName
		}
		info.Serial = parsed.Serial
		info.TempCelsius = parsed.Temperature.Current
		info.PowerOnHrs = parsed.PowerOnTime.Hours
		info.Healthy = parsed.SmartStatus.Passed
		if parsed.Serial != "" || len(parsed.ATAAttributes.Table) > 0 || parsed.SmartStatus.Passed {
			info.Supported = true
		}
		for _, a := range parsed.ATAAttributes.Table {
			info.Attributes = append(info.Attributes, SMARTAttribute{
				ID:   a.ID,
				Name: a.Name,
				Raw:  a.Raw.String,
			})
		}
		if len(parsed.Smartctl.Messages) > 0 {
			info.Message = parsed.Smartctl.Messages[0].String
		}
	}
	if info.Message == "" {
		if info.Supported {
			info.Message = "S.M.A.R.T. health telemetry available"
		} else {
			info.Message = "Drive controller or virtual disk does not expose S.M.A.R.T. registers"
		}
	}
	return info, nil
}

// UnlockForeign opens an unimported LUKS2 volume with a user-supplied different passphrase and mounts it.
func (m *Manager) UnlockForeign(device, passphrase string) (*ForeignVolume, error) {
	device = filepath.Clean(strings.TrimSpace(device))
	if !strings.HasPrefix(device, "/dev/") || strings.TrimSpace(passphrase) == "" {
		return nil, errors.New("valid /dev/ device and passphrase are required")
	}

	mapperName := "puq_foreign_" + shortRandomID("f")
	mapperPath := filepath.Join("/dev/mapper", mapperName)
	mountPath := filepath.Join(foreignMountDir, filepath.Base(device))
	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")

	if err := openLUKS2Volume(passphrase, noUdevEnv, device, mapperName, false); err != nil {
		return nil, errors.New("invalid passphrase for foreign LUKS2 volume")
	}
	if err := os.MkdirAll(mountPath, 0o755); err != nil {
		return nil, err
	}
	if err := runCmd("", nil, "mount", "-o", "ro", mapperPath, mountPath); err != nil {
		_ = runCmd("", noUdevEnv, "cryptsetup", "close", mapperName)
		return nil, fmt.Errorf("mount foreign volume %s: %w", device, err)
	}

	fv := ForeignVolume{
		Device:    device,
		UUID:      readLUKSField(device, "UUID"),
		Label:     readLUKSField(device, "Label"),
		Mounted:   true,
		MountPath: mountPath,
	}
	m.mu.Lock()
	m.foreignMnts[device] = fv
	m.mu.Unlock()
	return &fv, nil
}

// AdoptForeign adds this server's native master key to a foreign LUKS2 header keyslot without re-encrypting data.
func (m *Manager) AdoptForeign(device, foreignPassphrase string) error {
	nativeKey, ok := m.rt.MasterKey()
	if !ok {
		return errors.New("system is locked in Stage 1")
	}
	device = filepath.Clean(strings.TrimSpace(device))
	if !strings.HasPrefix(device, "/dev/") || strings.TrimSpace(foreignPassphrase) == "" {
		return errors.New("valid /dev/ device and foreign passphrase are required")
	}

	// Pass existing passphrase via stdin and new native key via ephemeral 0600 tmpfile removed immediately via defer.
	tmpKeyFile, err := os.CreateTemp("", "puq-adopt-*.key")
	if err != nil {
		return err
	}
	tmpPath := tmpKeyFile.Name()
	defer os.Remove(tmpPath)
	_ = tmpKeyFile.Chmod(0o600)
	if _, err := tmpKeyFile.WriteString(nativeKey); err != nil {
		tmpKeyFile.Close()
		return err
	}
	tmpKeyFile.Close()

	noUdevEnv := append(os.Environ(), "DM_DISABLE_UDEV=1")
	if err := runCmd(foreignPassphrase, noUdevEnv, "cryptsetup",
		"luksAddKey", "--batch-mode", "--key-file=-", device, tmpPath,
	); err != nil {
		return fmt.Errorf("adopt foreign LUKS2 keyslot: %w", err)
	}
	return nil
}

// SyncSystemRAID partitions ONLY the first 12 GiB on one unsynced drive and adds it into md0 and md1.
func (m *Manager) SyncSystemRAID(diskDev string) error {
	return m.SyncSystemRAIDBatch([]string{diskDev})
}

// SyncSystemRAIDBatch initializes one or more uninitialized drives (or all uninitialized drives if diskDevs is empty)
// into md0 (10 GiB OS) and md1 (2 GiB swap) in a single parallel RAID grow pass with live SSE progress.
func (m *Manager) SyncSystemRAIDBatch(diskDevs []string) error {
	if m.isSystemSyncActive() {
		return errors.New("System RAID synchronization is already in progress")
	}

	cfg, err := m.loadConfig()
	if err != nil {
		return err
	}
	sysInfo := system.CollectSystemInfo()
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	md1Members := extractMDMemberDisks(sysInfo.Arrays, "md1")
	hasMD1 := hasMD1Array(sysInfo.Arrays)
	byDev := make(map[string]system.DiskInfo, len(sysInfo.Disks))
	for _, d := range sysInfo.Disks {
		byDev[d.DevPath] = d
	}
	inUseDisk := make(map[string]bool)
	for _, p := range cfg.Pools {
		for _, pd := range p.Disks {
			inUseDisk[pd] = true
		}
	}
	for _, c := range cfg.Caches {
		for _, cd := range c.Disks {
			inUseDisk[cd] = true
		}
	}
	for _, hs := range cfg.HotSpares {
		if hs.DiskDev != "" {
			inUseDisk[hs.DiskDev] = true
		}
	}

	var targets []string
	if len(diskDevs) == 0 {
		for _, d := range sysInfo.Disks {
			if d.IsBootUSB || d.ReadOnly || d.SizeBytes < 14*1024*1024*1024 {
				continue
			}
			if !isUSBInternal(d, cfg) {
				continue
			}
			if _, deact := isDiskDeactivated(cfg, d); deact {
				continue
			}
			if !isDiskFullyInSystemRAID(d.Name, md0Members, md1Members, hasMD1) {
				targets = append(targets, d.DevPath)
			}
		}
		if len(targets) == 0 {
			if healed, hErr := m.healMissingMD1Members(sysInfo, true); hErr != nil {
				return hErr
			} else if healed {
				return nil
			}
			return errors.New("no uninitialized drives found")
		}
	} else {
		seen := make(map[string]bool, len(diskDevs))
		for _, raw := range diskDevs {
			dev := filepath.Clean(strings.TrimSpace(raw))
			if seen[dev] {
				continue
			}
			seen[dev] = true
			info, ok := byDev[dev]
			if !ok {
				return fmt.Errorf("unknown disk %s", dev)
			}
			if info.IsBootUSB || info.ReadOnly || info.SizeBytes < 14*1024*1024*1024 {
				return fmt.Errorf("disk %s cannot participate in system RAID", dev)
			}
			if !isUSBInternal(info, cfg) {
				return fmt.Errorf("USB drive %s is in External Device mode; convert it to Internal Storage first", dev)
			}
			if _, deact := isDiskDeactivated(cfg, info); deact {
				return fmt.Errorf("drive %s is deactivated; activate it first", dev)
			}
			if isDiskFullyInSystemRAID(info.Name, md0Members, md1Members, hasMD1) {
				return fmt.Errorf("drive %s is already synchronized with system RAID", dev)
			}
			targets = append(targets, dev)
		}
	}

	m.setSystemSyncJob(targets, &PoolJobStatus{
		Operation:  "sys_sync",
		Label:      fmt.Sprintf("Partitioning 12 GiB system area on %d drive(s)", len(targets)),
		Percent:    2,
		Step:       1,
		TotalSteps: 2,
		Busy:       true,
	})
	m.emitJobProgress("system")

	p1List := make([]string, 0, len(targets))
	p2List := make([]string, 0, len(targets))
	for _, diskDev := range targets {
		info := byDev[diskDev]
		p1 := boot.PartitionPath(diskDev, 1)
		p2 := boot.PartitionPath(diskDev, 2)
		needMD0 := !md0Members[info.Name]
		needMD1 := hasMD1 && !md1Members[info.Name]

		if needMD0 && !inUseDisk[diskDev] && !hasValidPUQSystemLayout(diskDev) {
			for pNum := 1; pNum <= 8; pNum++ {
				part := boot.PartitionPath(diskDev, pNum)
				if _, err := os.Stat(part); err == nil {
					_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", part)
					_ = runCmd("", nil, "wipefs", "-a", part)
				}
			}
			_ = runCmd("", nil, "partx", "-d", "--nr", "1:128", diskDev)
			_ = runCmd("", nil, "wipefs", "-a", diskDev)
			_ = runCmd("", nil, "sgdisk", "--zap-all", diskDev)
			if err := runCmd("", nil, "sgdisk",
				"-n", "1:2048:+10G", "-t", "1:FD00", "-c", "1:PUQ-SYS",
				"-n", "2:0:+2G", "-t", "2:FD00", "-c", "2:PUQ-SWAP",
				diskDev,
			); err != nil {
				m.setSystemSyncJob(nil, nil)
				return fmt.Errorf("partition 12 GiB system area on %s: %w", diskDev, err)
			}
			if err := runCmd("", nil, "partx", "-a", "--nr", "1:2", diskDev); err != nil {
				_ = runCmd("", nil, "partx", "-u", diskDev)
			}
			if err := waitDeviceExists(p1, 5*time.Second); err != nil {
				m.setSystemSyncJob(nil, nil)
				return err
			}
			if err := waitDeviceExists(p2, 5*time.Second); err != nil {
				m.setSystemSyncJob(nil, nil)
				return err
			}
		} else {
			if needMD0 {
				if err := runCmd("", nil, "partx", "-a", "--nr", "1:1", diskDev); err != nil {
					_ = runCmd("", nil, "partx", "-u", diskDev)
				}
				if err := waitDeviceExists(p1, 5*time.Second); err != nil {
					m.setSystemSyncJob(nil, nil)
					return err
				}
			}
			if needMD1 {
				if err := runCmd("", nil, "partx", "-a", "--nr", "2:2", diskDev); err != nil {
					_ = runCmd("", nil, "partx", "-u", diskDev)
				}
				if err := waitDeviceExists(p2, 5*time.Second); err != nil {
					m.setSystemSyncJob(nil, nil)
					return err
				}
			}
		}
		if needMD0 {
			_ = runCmd("", nil, "wipefs", "-a", p1)
			_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p1)
			p1List = append(p1List, p1)
		}
		if needMD1 {
			_ = runCmd("", nil, "wipefs", "-a", p2)
			_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
			p2List = append(p2List, p2)
		}
	}

	if err := growAndAddMDMany("/dev/md0", p1List); err != nil {
		m.setSystemSyncJob(nil, nil)
		return fmt.Errorf("sync md0: %w", err)
	}
	if err := growAndAddMDMany("/dev/md1", p2List); err != nil {
		m.setSystemSyncJob(nil, nil)
		return fmt.Errorf("sync md1: %w", err)
	}

	m.InvalidateOverviewCache()
	m.watchSystemMDProgressAsync(targets)
	return nil
}

func readSysfsRAIDDisks(mdDev string) int {
	raw, err := os.ReadFile(filepath.Join("/sys/block", filepath.Base(mdDev), "md", "raid_disks"))
	if err == nil {
		if n, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && n > 0 {
			return n
		}
	}
	return parseMDCount(mdDev)
}

func computeSystemMDTargetDevices(curSlots, liveCount, addCount int) int {
	base := liveCount
	if base <= 0 {
		base = curSlots
	}
	if base <= 0 {
		base = 1
	}
	return base + addCount
}

func countLiveMDMembers(mdDev string) int {
	name := filepath.Base(mdDev)
	for _, a := range system.CollectSystemInfo().Arrays {
		if a.Name != name {
			continue
		}
		live := 0
		for _, member := range a.Members {
			if !strings.Contains(member, "(F)") {
				live++
			}
		}
		return live
	}
	return 0
}

func growAndAddMDMany(mdDev string, parts []string) error {
	if len(parts) == 0 {
		return nil
	}
	_ = runCmd("", nil, "mdadm", "--readwrite", mdDev)
	_ = runCmd("", nil, "mdadm", "--grow", mdDev, "--bitmap=internal")
	_ = runCmd("", nil, "mdadm", mdDev, "--fail", "detached")
	_ = runCmd("", nil, "mdadm", mdDev, "--remove", "detached")
	curSlots := readSysfsRAIDDisks(mdDev)
	liveCount := countLiveMDMembers(mdDev)
	targetSlots := computeSystemMDTargetDevices(curSlots, liveCount, len(parts))
	for _, p := range parts {
		var addErr error
		for attempt := 0; attempt < 5; attempt++ {
			if addErr = runCmd("", nil, "mdadm", mdDev, "--add", p); addErr == nil {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if addErr != nil {
			return fmt.Errorf("add %s to %s: %w", p, mdDev, addErr)
		}
	}
	if targetSlots != curSlots {
		args := []string{"--grow", mdDev, fmt.Sprintf("--raid-devices=%d", targetSlots)}
		if targetSlots < curSlots {
			args = append(args, "--force")
		}
		if err := runCmd("", nil, "mdadm", args...); err != nil {
			return err
		}
	}
	return nil
}

func parseMDCount(mdDev string) int {
	name := filepath.Base(mdDev)
	for _, a := range system.CollectSystemInfo().Arrays {
		if a.Name == name {
			return len(a.Members)
		}
	}
	return 0
}

func discoverForeignVolumes(disks []system.DiskInfo, poolDisks map[string]PoolRecord, nativeDevs map[string]bool, foreignSnap map[string]ForeignVolume) []ForeignVolume {
	candidates := []string{}
	for _, d := range disks {
		if d.IsBootUSB || d.ReadOnly {
			continue
		}
		if _, inPool := poolDisks[d.DevPath]; inPool {
			continue
		}
		for pNum := 3; pNum <= 8; pNum++ {
			part := boot.PartitionPath(d.DevPath, pNum)
			if _, err := os.Stat(part); err == nil {
				candidates = append(candidates, part)
			}
		}
	}

	out := []ForeignVolume{}
	for _, dev := range candidates {
		if nativeDevs[dev] {
			continue
		}
		if err := runCmd("", nil, "cryptsetup", "isLuks", dev); err == nil {
			if existing, ok := foreignSnap[dev]; ok {
				out = append(out, existing)
				continue
			}
			out = append(out, ForeignVolume{
				Device: dev,
				UUID:   readLUKSField(dev, "UUID"),
				Label:  readLUKSField(dev, "Label"),
			})
		}
	}
	return out
}

func readLUKSField(dev, fieldName string) string {
	out, err := runCmdOutput("cryptsetup", "luksDump", dev)
	if err != nil {
		return ""
	}
	prefix := fieldName + ":"
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func waitDeviceExists(dev string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(dev); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("device %s did not appear within %s", dev, timeout)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func nextFreeMDNumber() int {
	for n := 10; n < 128; n++ {
		if _, err := os.Stat(fmt.Sprintf("/dev/md%d", n)); err != nil {
			return n
		}
	}
	return 10
}

func inspectMDUUID(mdDev string) string {
	out, err := runCmdOutput("mdadm", "--detail", "--brief", mdDev)
	if err != nil {
		return ""
	}
	uuid, _, ok := boot.ParseExamineScan(out)
	if ok {
		return uuid
	}
	return ""
}

func queryVGBytes(vgName string) (total, free uint64) {
	out, err := runCmdOutput("lvm", "vgs", "--noheadings", "--nosuffix", "--units", "b", "-o", "vg_size,vg_free", vgName)
	if err != nil {
		return 0, 0
	}
	fields := strings.Fields(out)
	if len(fields) >= 2 {
		total, _ = strconv.ParseUint(strings.Split(fields[0], ".")[0], 10, 64)
		free, _ = strconv.ParseUint(strings.Split(fields[1], ".")[0], 10, 64)
	}
	return total, free
}

func inspectBtrfsMount(mountPath string) (mounted bool, total, used, free uint64) {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false, 0, 0, 0
	}
	cleanTarget := filepath.Clean(mountPath)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && filepath.Clean(fields[1]) == cleanTarget {
			mounted = true
			break
		}
	}
	if !mounted {
		return false, 0, 0, 0
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(cleanTarget, &st); err != nil {
		return true, 0, 0, 0
	}
	total = st.Blocks * uint64(st.Bsize)
	free = st.Bavail * uint64(st.Bsize)
	if total >= free {
		used = total - free
	}
	return true, total, used, free
}

func hasMD1Array(arrays []system.MDArrayInfo) bool {
	for _, a := range arrays {
		if a.Name == "md1" {
			return true
		}
	}
	if _, err := os.Stat("/sys/block/md1/md"); err == nil {
		return true
	}
	return false
}

func isDiskFullyInSystemRAID(diskName string, md0Members, md1Members map[string]bool, hasMD1 bool) bool {
	if !md0Members[diskName] {
		return false
	}
	if hasMD1 && !md1Members[diskName] {
		return false
	}
	return true
}

func extractMDMemberDisks(arrays []system.MDArrayInfo, target string) map[string]bool {
	res := make(map[string]bool)
	for _, a := range arrays {
		if a.Name != target {
			continue
		}
		for _, m := range a.Members {
			if strings.Contains(m, "(F)") {
				continue
			}
			if idx := strings.Index(m, "["); idx > 0 {
				part := m[:idx]
				if diskDev, _ := partitionDiskAndNumber(filepath.Join("/dev", part)); diskDev != "" {
					res[filepath.Base(diskDev)] = true
				}
			}
		}
	}
	return res
}

func shortRandomID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func runCmd(stdinText string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func runCmdOutput(name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func openLUKS2Volume(passphrase string, env []string, lvPath, mapperName string, allowDiscards bool) error {
	args := []string{"open", "--type", "luks2"}
	if allowDiscards {
		args = append(args, "--allow-discards")
	}
	args = append(args, "--key-file=-", lvPath, mapperName)
	return runCmd(passphrase, env, "cryptsetup", args...)
}

func refreshLUKS2Volume(passphrase string, env []string, mapperName string, allowDiscards bool) error {
	args := []string{"refresh", "--key-file=-"}
	if allowDiscards {
		args = append(args, "--allow-discards")
	}
	args = append(args, mapperName)
	return runCmd(passphrase, env, "cryptsetup", args...)
}

// HealDegradedSystemMD1 non-destructively re-adds missing p2 swap partitions of active md0 members into md1.
func (m *Manager) HealDegradedSystemMD1() {
	if m == nil || m.isSystemSyncActive() {
		return
	}
	_, _ = m.healMissingMD1Members(system.CollectSystemInfo(), false)
}

func (m *Manager) healMissingMD1Members(sysInfo system.SystemInfo, withJob bool) (bool, error) {
	if _, err := os.Stat("/dev/md1"); err != nil {
		return false, nil
	}
	md0Members := extractMDMemberDisks(sysInfo.Arrays, "md0")
	md1Members := make(map[string]bool)
	for _, arr := range sysInfo.Arrays {
		if arr.Name != "md1" {
			continue
		}
		for _, member := range arr.Members {
			if strings.Contains(member, "(F)") {
				continue
			}
			if idx := strings.Index(member, "["); idx > 0 {
				md1Members[member[:idx]] = true
			}
		}
	}

	var missingP2 []string
	var targetDisks []string
	for _, d := range sysInfo.Disks {
		if d.IsBootUSB || d.ReadOnly || !md0Members[d.Name] {
			continue
		}
		p2 := boot.PartitionPath(d.DevPath, 2)
		if md1Members[filepath.Base(p2)] {
			continue
		}
		if _, err := os.Stat(p2); err != nil && hasValidPUQSystemLayout(d.DevPath) {
			_ = runCmd("", nil, "partx", "-a", "--nr", "2:2", d.DevPath)
		}
		if _, err := os.Stat(p2); err == nil {
			missingP2 = append(missingP2, p2)
			targetDisks = append(targetDisks, d.DevPath)
		}
	}
	if len(missingP2) == 0 {
		return false, nil
	}

	if withJob {
		m.setSystemSyncJob(targetDisks, &PoolJobStatus{
			Operation:  "sys_sync",
			Label:      fmt.Sprintf("Repairing system swap mirror (md1) across %d drive(s)", len(missingP2)),
			Percent:    15,
			Step:       1,
			TotalSteps: 2,
			Busy:       true,
		})
		m.emitJobProgress("system")
	}

	var addFresh []string
	for _, p2 := range missingP2 {
		if err := runCmd("", nil, "mdadm", "--manage", "/dev/md1", "--re-add", p2); err == nil {
			continue
		}
		_ = runCmd("", nil, "wipefs", "-a", p2)
		_ = runCmd("", nil, "mdadm", "--zero-superblock", "--force", p2)
		addFresh = append(addFresh, p2)
	}
	if len(addFresh) > 0 {
		if err := growAndAddMDMany("/dev/md1", addFresh); err != nil {
			if withJob {
				m.setSystemSyncJob(nil, nil)
			}
			return false, fmt.Errorf("re-add /dev/md1 members: %w", err)
		}
	}
	if withJob {
		m.watchSystemMDProgressAsync(targetDisks)
	}
	return true, nil
}
