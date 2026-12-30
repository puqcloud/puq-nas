// SPDX-License-Identifier: GPL-3.0-or-later

package apps

// CMProject represents a user-managed Compose project persisted in vault.luks.
type CMProject struct {
	ID             string `json:"id"`
	UUID           string `json:"uuid"`
	Name           string `json:"name"`
	StorageID      string `json:"storage_id,omitempty"`
	StorageName    string `json:"storage_name,omitempty"`
	VolumeID       string `json:"volume_id,omitempty"`
	Path           string `json:"path"`         // Directory containing compose.yaml
	ComposeFile    string `json:"compose_file"` // Full path to compose.yaml
	EnvFile        string `json:"env_file"`     // Full path to .env
	PathMode       string `json:"path_mode"`    // "default" | "pool" | "share" | "custom"
	LegacyPath     bool   `json:"legacy_path,omitempty"`
	AutoCreateDirs bool   `json:"auto_create_dirs"`
	Status         string `json:"status"` // "running" | "partial" | "stopped" | "error"
	RunningCount    int    `json:"running_count"`
	TotalCount      int    `json:"total_count"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	LastError       string `json:"last_error,omitempty"`
	StorageBroken   bool   `json:"storage_broken,omitempty"`
	StorageReadOnly bool   `json:"storage_read_only,omitempty"`
	StorageStatus   string `json:"storage_status,omitempty"`
	StorageError    string `json:"storage_error,omitempty"`
}

// CMProjectDetail returns full project metadata, raw YAML/.env, and parsed visual model.
type CMProjectDetail struct {
	Project     CMProject        `json:"project"`
	ComposeYAML string           `json:"compose_yaml"`
	EnvText     string           `json:"env_text"`
	Visual      CMVisualModel    `json:"visual"`
	Containers  []CMContainerRow `json:"containers"`
}

// CMVisualModel is the structured GUI representation of a Compose stack.
type CMVisualModel struct {
	Name     string                     `json:"name,omitempty"`
	Services []CMVisualService          `json:"services"`
	Networks map[string]CMVisualNetwork `json:"networks,omitempty"`
	Volumes  map[string]CMVisualVolume  `json:"volumes,omitempty"`
}

// CMVisualNetwork describes a project-level Compose network.
type CMVisualNetwork struct {
	External bool   `json:"external,omitempty"`
	Internal bool   `json:"internal,omitempty"`
	Driver   string `json:"driver,omitempty"`
	Name     string `json:"name,omitempty"`
}

// CMVisualVolume describes a project-level named Docker volume.
type CMVisualVolume struct {
	External bool   `json:"external,omitempty"`
	Driver   string `json:"driver,omitempty"`
}

// CMVisualPort describes a published container port.
type CMVisualPort struct {
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      string `json:"host_port"`
	ContainerPort string `json:"container_port"`
	Protocol      string `json:"protocol,omitempty"` // "tcp" | "udp"
}

// CMVisualMount describes a bind mount, named volume, or quota volume mount.
type CMVisualMount struct {
	MountID    string `json:"mount_id,omitempty"`
	VolumeUUID string `json:"volume_uuid,omitempty"`
	StorageID  string `json:"storage_id,omitempty"`
	Source     string `json:"source"`
	Target     string `json:"target"`
	ReadOnly   bool   `json:"read_only,omitempty"`
	Type       string `json:"type,omitempty"` // "bind" | "volume" | "quota"
	Backup     *bool  `json:"backup,omitempty"`
}

// CMVisualDependsOn describes a service dependency.
type CMVisualDependsOn struct {
	Service   string `json:"service"`
	Condition string `json:"condition,omitempty"` // "" | "service_started" | "service_healthy"
}

// CMVisualHealthcheck describes container healthcheck settings.
type CMVisualHealthcheck struct {
	Disable       bool   `json:"disable,omitempty"`
	Test          string `json:"test,omitempty"`
	Interval      string `json:"interval,omitempty"`
	Timeout       string `json:"timeout,omitempty"`
	Retries       int    `json:"retries,omitempty"`
	StartPeriod   string `json:"start_period,omitempty"`
	StartInterval string `json:"start_interval,omitempty"`
}

// CMVisualBlkioDevice describes per-device block I/O throttling.
type CMVisualBlkioDevice struct {
	Path string `json:"path"`
	Rate string `json:"rate"`
}

// CMVisualUlimit describes a container ulimit entry.
type CMVisualUlimit struct {
	Name string `json:"name"`
	Soft int64  `json:"soft"`
	Hard int64  `json:"hard"`
}

// CMVisualService represents a single service inside a Compose project.
type CMVisualService struct {
	ServiceUUID        string                `json:"service_uuid,omitempty"`
	Name               string                `json:"name"`
	Image              string                `json:"image"`
	ContainerName      string                `json:"container_name,omitempty"`
	Restart            string                `json:"restart,omitempty"`
	MountTimezone      bool                  `json:"mount_timezone,omitempty"`
	Ports              []CMVisualPort        `json:"ports,omitempty"`
	Volumes            []CMVisualMount       `json:"volumes,omitempty"`
	Environment        map[string]string     `json:"environment,omitempty"`
	Labels             map[string]string     `json:"labels,omitempty"`
	NetworkMode        string                `json:"network_mode,omitempty"`
	Networks           []string              `json:"networks,omitempty"`
	DependsOn          []CMVisualDependsOn   `json:"depends_on,omitempty"`
	Command            string                `json:"command,omitempty"`
	Entrypoint         string                `json:"entrypoint,omitempty"`
	Healthcheck        *CMVisualHealthcheck  `json:"healthcheck,omitempty"`
	GPUIDs             []string              `json:"gpu_ids,omitempty"`
	Devices            []string              `json:"devices,omitempty"` // "host:container:rwm"
	GroupAdd           []string              `json:"group_add,omitempty"`
	CPULimit           float64               `json:"cpu_limit,omitempty"`
	CPUShares          int64                 `json:"cpu_shares,omitempty"`
	MemLimit           string                `json:"mem_limit,omitempty"`
	CPUSet             string                `json:"cpuset,omitempty"`
	MemReservation     string                `json:"mem_reservation,omitempty"`
	MemSwapLimit       string                `json:"memswap_limit,omitempty"`
	ShmSize            string                `json:"shm_size,omitempty"`
	PidsLimit          int64                 `json:"pids_limit,omitempty"`
	BlkioWeight        int                   `json:"blkio_weight,omitempty"`
	BlkioReadBps       []CMVisualBlkioDevice `json:"blkio_read_bps,omitempty"`
	BlkioWriteBps      []CMVisualBlkioDevice `json:"blkio_write_bps,omitempty"`
	Ulimits            []CMVisualUlimit      `json:"ulimits,omitempty"`
	OOMKillDisable     bool                  `json:"oom_kill_disable,omitempty"`
	OOMScoreAdj        int                   `json:"oom_score_adj,omitempty"`
	CapAdd             []string              `json:"cap_add,omitempty"`
	CapDrop            []string              `json:"cap_drop,omitempty"`
	Privileged         bool                  `json:"privileged,omitempty"`
	SecurityOpt        []string              `json:"security_opt,omitempty"`
	Sysctls            map[string]string     `json:"sysctls,omitempty"`
	ReadOnlyRoot       bool                  `json:"read_only,omitempty"`
	PidMode            string                `json:"pid,omitempty"`
	IpcMode            string                `json:"ipc,omitempty"`
	User               string                `json:"user,omitempty"`
	LogDriver          string                `json:"log_driver,omitempty"`
	LogMaxSize         string                `json:"log_max_size,omitempty"`
	LogMaxFile         string                `json:"log_max_file,omitempty"`
	ExtraYAMLPreserved map[string]any        `json:"extra_yaml_preserved,omitempty"`
}

// CMHealthLogEntry is one Docker healthcheck probe result exposed to the UI.
type CMHealthLogEntry struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
}

// CMContainerRow summarizes a user-scoped Docker container.
type CMContainerRow struct {
	ID                  string             `json:"id"`
	ShortID             string             `json:"short_id"`
	Name                string             `json:"name"`
	Image               string             `json:"image"`
	ImageID             string             `json:"image_id,omitempty"`
	ProjectID           string             `json:"project_id,omitempty"`
	Project             string             `json:"project,omitempty"`
	Service             string             `json:"service,omitempty"`
	State               string             `json:"state"`
	Status              string             `json:"status"`
	Health              string             `json:"health,omitempty"`
	EffectiveStatus     string             `json:"effective_status,omitempty"`
	Restarting          bool               `json:"restarting,omitempty"`
	Paused              bool               `json:"paused,omitempty"`
	Dead                bool               `json:"dead,omitempty"`
	RestartCount        int                `json:"restart_count"`
	ExitCode            int                `json:"exit_code"`
	StartedAt           string             `json:"started_at,omitempty"`
	FinishedAt          string             `json:"finished_at,omitempty"`
	Created             string             `json:"created,omitempty"`
	HealthFailingStreak int                `json:"health_failing_streak,omitempty"`
	HealthLog           []CMHealthLogEntry `json:"health_log,omitempty"`
	HasHealthcheck      bool               `json:"has_healthcheck,omitempty"`
	CPUPercent          float64            `json:"cpu_percent"`
	MemoryUsed          uint64             `json:"memory_used"`
	MemoryLim           uint64             `json:"memory_limit"`
	MemoryPercent       float64            `json:"memory_percent"`
	NetRxBytes          uint64             `json:"net_rx_bytes"`
	NetTxBytes          uint64             `json:"net_tx_bytes"`
	NetRxBps            float64            `json:"net_rx_bps"`
	NetTxBps            float64            `json:"net_tx_bps"`
	BlockRead           uint64             `json:"block_read"`
	BlockWrite          uint64             `json:"block_write"`
	BlockReadBps        float64            `json:"block_read_bps"`
	BlockWriteBps       float64            `json:"block_write_bps"`
	PIDs                uint64             `json:"pids"`
	Ports               []CMVisualPort     `json:"ports,omitempty"`
	Networks            []string           `json:"networks,omitempty"`
	Labels              map[string]string  `json:"labels,omitempty"`
}

// CMContainerLiveStats is a lightweight live-metrics row returned by the batch stats endpoint.
type CMContainerLiveStats struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Project         string  `json:"project,omitempty"`
	Service         string  `json:"service,omitempty"`
	State           string  `json:"state"`
	EffectiveStatus string  `json:"effective_status,omitempty"`
	Health          string  `json:"health,omitempty"`
	Restarting      bool    `json:"restarting,omitempty"`
	RestartCount    int     `json:"restart_count,omitempty"`
	ExitCode        int     `json:"exit_code,omitempty"`
	HasHealthcheck  bool    `json:"has_healthcheck,omitempty"`
	Running         bool    `json:"running"`
	CPUPercent      float64 `json:"cpu_percent"`
	MemoryUsed      uint64  `json:"memory_used"`
	MemoryLimit     uint64  `json:"memory_limit"`
	MemoryPercent   float64 `json:"memory_percent"`
	NetRxBytes      uint64  `json:"net_rx_bytes"`
	NetTxBytes      uint64  `json:"net_tx_bytes"`
	NetRxBps        float64 `json:"net_rx_bps"`
	NetTxBps        float64 `json:"net_tx_bps"`
	BlockRead       uint64  `json:"block_read"`
	BlockWrite      uint64  `json:"block_write"`
	BlockReadBps    float64 `json:"block_read_bps"`
	BlockWriteBps   float64 `json:"block_write_bps"`
	PIDs            uint64  `json:"pids"`
}

// CMImportRequest describes a project import source and destination options.
type CMImportRequest struct {
	Name           string `json:"name"`
	ComposeYAML    string `json:"compose_yaml,omitempty"`
	EnvText        string `json:"env_text,omitempty"`
	ArchiveName    string `json:"archive_name,omitempty"`
	ArchiveData    []byte `json:"-"`
	SourcePath     string `json:"path,omitempty"`
	PathMode       string `json:"path_mode,omitempty"`
	CustomPath     string `json:"custom_path,omitempty"`
	AutoCreateDirs bool   `json:"auto_create_dirs"`
	StartNow       bool   `json:"start_now,omitempty"`
}

// CMImportPreview describes the result of inspecting an import source before creation.
type CMImportPreview struct {
	Source       string        `json:"source"`
	DetectedName string        `json:"detected_name"`
	ComposeFile  string        `json:"compose_file,omitempty"`
	ComposeYAML  string        `json:"compose_yaml"`
	EnvText      string        `json:"env_text"`
	HasEnv       bool          `json:"has_env"`
	Visual       CMVisualModel `json:"visual"`
	Warnings     []string      `json:"warnings,omitempty"`
}

// CMServiceMigrationError describes a project that could not be migrated.
type CMServiceMigrationError struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Error       string `json:"error"`
}

// CMServiceMigrationStatus reports the one-time service-name migration state.
type CMServiceMigrationStatus struct {
	Status           string                    `json:"status"` // "" | "running" | "completed" | "failed"
	MigratedProjects int                       `json:"migrated_projects"`
	MigratedServices int                       `json:"migrated_services"`
	Errors           []CMServiceMigrationError `json:"errors"`
	StartedAt        string                    `json:"started_at,omitempty"`
	FinishedAt       string                    `json:"finished_at,omitempty"`
}

// CMImageRow summarizes a Docker image visible to Container Manager.
type CMImageRow struct {
	ID         string   `json:"id"`
	ShortID    string   `json:"short_id"`
	Repository string   `json:"repository"`
	Tag        string   `json:"tag"`
	RepoTags   []string `json:"repo_tags"`
	Size       int64    `json:"size"`
	Created    int64    `json:"created"`
	InUse      bool     `json:"in_use"`
}

// CMRegistry configures a container image registry.
type CMRegistry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	MirrorURL string `json:"mirror_url,omitempty"`
	TrustSSL  bool   `json:"trust_ssl"`
	Active    bool   `json:"active"`
	BuiltIn   bool   `json:"built_in,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// CMRegistrySearchItem represents a search result from a registry.
type CMRegistrySearchItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	StarCount   int    `json:"star_count"`
	IsOfficial  bool   `json:"is_official"`
	IsAutomated bool   `json:"is_automated"`
}

// CMNetworkContainerRef links a Docker container attached to a network with its Compose project.
type CMNetworkContainerRef struct {
	ID        string `json:"id"`
	ShortID   string `json:"short_id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	ProjectID string `json:"project_id,omitempty"`
	Project   string `json:"project,omitempty"`
}

// CMNetworkRow represents a user-visible Docker network (excluding puqapp-*).
type CMNetworkRow struct {
	ID                 string                  `json:"id"`
	ShortID            string                  `json:"short_id"`
	Name               string                  `json:"name"`
	Driver             string                  `json:"driver"`
	Scope              string                  `json:"scope"`
	Internal           bool                    `json:"internal"`
	EnableIPv6         bool                    `json:"enable_ipv6"`
	IPMasquerade       bool                    `json:"ip_masquerade"`
	Subnet             string                  `json:"subnet,omitempty"`
	Gateway            string                  `json:"gateway,omitempty"`
	IPRange            string                  `json:"ip_range,omitempty"`
	ParentInterface    string                  `json:"parent_interface,omitempty"`
	HostInterface      string                  `json:"host_interface,omitempty"`
	HostBindingIPv4    string                  `json:"host_binding_ipv4,omitempty"`
	BridgeName         string                  `json:"bridge_name,omitempty"`
	Containers         []string                `json:"containers,omitempty"`
	AttachedContainers []CMNetworkContainerRef `json:"attached_containers"`
	System             bool                    `json:"system"`
}

// CMQuotaVolume represents a virtual block disk backing a quota-enforced container mount.
type CMQuotaVolume struct {
	ID                 string                  `json:"id"`
	UUID               string                  `json:"uuid"`
	Name               string                  `json:"name"`
	StorageID          string                  `json:"storage_id,omitempty"`
	StorageName        string                  `json:"storage_name,omitempty"`
	ProjectID          string                  `json:"project_id,omitempty"`
	ProjectName        string                  `json:"project_name"`
	VolumeID           string                  `json:"volume_id"`
	VolumeName         string                  `json:"volume_name,omitempty"`
	ImagePath          string                  `json:"image_path"`
	MountPoint         string                  `json:"mount_point"`
	FSType             string                  `json:"fs_type"`      // "btrfs" | "ext4"
	Provisioning       string                  `json:"provisioning"` // "thin" | "thick"
	Backup             *bool                   `json:"backup,omitempty"`
	QuotaBytes         uint64                  `json:"quota_bytes"`
	UsedBytes          uint64                  `json:"used_bytes"`
	ActualPoolBytes    uint64                  `json:"actual_pool_bytes"`
	Mounted            bool                    `json:"mounted"`
	Status             string                  `json:"status"` // "mounted" | "unmounted" | "missing" | "orphaned_mount" | "volume_locked" | "busy" | "crashed" | "read_only"
	StatusMessage      string                  `json:"status_message,omitempty"`
	ImageExists        bool                    `json:"image_exists"`
	StorageBroken      bool                    `json:"storage_broken,omitempty"`
	ReadOnly           bool                    `json:"read_only,omitempty"`
	UserUnmounted      bool                    `json:"user_unmounted,omitempty"`
	LoopDevice         string                  `json:"loop_device,omitempty"`
	AttachedContainers []CMNetworkContainerRef `json:"attached_containers"`
	CreatedAt          string                  `json:"created_at"`
	UpdatedAt          string                  `json:"updated_at"`
}

// CMDeviceItem describes a host device available for passthrough.
type CMDeviceItem struct {
	ID            string   `json:"id"`
	Category      string   `json:"category"` // "gpu" | "input" | "bluetooth" | "usb" | "serial" | "video" | "audio" | "optical" | "virtual"
	Name          string   `json:"name"`
	HostPath      string   `json:"host_path"`
	ContainerPath string   `json:"container_path"`
	Vendor        string   `json:"vendor,omitempty"`
	Details       string   `json:"details,omitempty"`
	GroupAdd      []string `json:"group_add,omitempty"`
	CDITarget     string   `json:"cdi_target,omitempty"`
	InUseBy       []string `json:"in_use_by,omitempty"`
}

// CMLogEntry represents an audit/operational log line for Container Manager.
type CMLogEntry struct {
	ID        string `json:"id"`
	Time      string `json:"time"`
	Level     string `json:"level"` // "INFO" | "WARN" | "ERROR"
	User      string `json:"user"`
	Project   string `json:"project,omitempty"`
	Container string `json:"container,omitempty"`
	Event     string `json:"event"`
}

// CMLayerProgress tracks per-layer pull/extract progress for a detached Compose operation.
type CMLayerProgress struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Detail  string `json:"detail,omitempty"`
	Percent int    `json:"percent"`
}

// CMOperation tracks a detached background Container Manager lifecycle or disk/image action.
type CMOperation struct {
	ID            string            `json:"id"`
	Kind          string            `json:"kind"` // "compose" | "vdisk_create" | "vdisk_move" | "vdisk_resize" | "vdisk_trim" | "vdisk_import" | "image_pull" | "image_prune" | "image_import" | "container"
	Title         string            `json:"title"`
	ProjectID     string            `json:"project_id,omitempty"`
	ProjectName   string            `json:"project_name,omitempty"`
	Action        string            `json:"action"`
	Target        string            `json:"target,omitempty"`
	SourcePath    string            `json:"source_path,omitempty"`
	DestPath      string            `json:"dest_path,omitempty"`
	Status        string            `json:"status"` // "queued" | "running" | "completed" | "failed" | "cancelled"
	QueuePosition int               `json:"queue_position,omitempty"`
	QueueSeq      uint64            `json:"-"`
	Phase         string            `json:"phase,omitempty"`
	Percent       float64           `json:"percent"`
	BytesDone     int64             `json:"bytes_done,omitempty"`
	BytesTotal    int64             `json:"bytes_total,omitempty"`
	SpeedBytesSec int64             `json:"speed_bytes_sec,omitempty"`
	ETASeconds    int64             `json:"eta_seconds,omitempty"`
	CanCancel     bool              `json:"can_cancel"`
	Actor         string            `json:"actor,omitempty"`
	ResultSummary string            `json:"result_summary,omitempty"`
	StartedAt     string            `json:"started_at"`
	FinishedAt    string            `json:"finished_at,omitempty"`
	Error         string            `json:"error,omitempty"`
	LockKeys      []string          `json:"lock_keys,omitempty"`
	Layers        []CMLayerProgress `json:"layers"`
	Lines         []string          `json:"lines"`
}

// CMSettings stores global Container Manager defaults.
type CMSettings struct {
	DefaultLogDriver        string `json:"default_log_driver"`
	DefaultLogMaxSize       string `json:"default_log_max_size"`
	DefaultLogMaxFile       string `json:"default_log_max_file"`
	TmpfsLimitMB            int    `json:"tmpfs_limit_mb"`
	WarnThresholdPct        int    `json:"warn_threshold_pct"`
	CritThresholdPct        int    `json:"crit_threshold_pct"`
	MaxConcurrentMigrations int    `json:"max_concurrent_migrations"`
	MaxConcurrentBackups    int    `json:"max_concurrent_backups"`
}
