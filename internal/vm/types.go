// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Canonical schema version for vm.json.
const CurrentVMSchemaVersion = 1

// VMConfig is the canonical, cluster-ready definition of a virtual machine (stored in vault.luks and <vm_dir>/vm.json).
type VMConfig struct {
	SchemaVersion int                  `json:"schema_version"`
	VMID          int                  `json:"vmid,omitempty"`
	UUID          string               `json:"uuid"`
	Name          string               `json:"name"`
	Description   string               `json:"description,omitempty"`
	Tags          []string             `json:"tags,omitempty"`
	Generation    uint64               `json:"generation"`
	OwnerNodeID        string               `json:"owner_node_id,omitempty"`
	Template           bool                 `json:"template,omitempty"`
	TemplateParentUUID string               `json:"template_parent_uuid,omitempty"`
	PoolID             string               `json:"pool_id,omitempty"`
	Lock               string               `json:"lock,omitempty"` // "" | "creating" | "snapshot" | "rollback" | "backup" | "restore" | "migrating"
	PathMode      string               `json:"path_mode"`      // "datastore" | "share" | "custom"
	StorageID     string               `json:"storage_id"`
	StorageGroup  string               `json:"storage_group,omitempty"`
	VMDirRel      string               `json:"vm_dir_rel,omitempty"`
	CustomDir     string               `json:"custom_dir,omitempty"`
	Hardware      VMHardware           `json:"hardware"`
	Options       VMOptions            `json:"options"`
	Permissions   VMPermissions        `json:"permissions"`
	Firewall      VMFirewallConfig     `json:"firewall"`
	Snapshots     []VMSnapshotRecord   `json:"snapshots,omitempty"`
	HAPolicy      *VMHAPolicy          `json:"ha_policy,omitempty"`
	Replication   *VMReplicationPolicy `json:"replication,omitempty"`
	CreatedAt     string               `json:"created_at"`
	UpdatedAt     string               `json:"updated_at"`
}

// VMHardware models all Proxmox-compatible virtual hardware devices attached to a VM.
type VMHardware struct {
	MemoryMB        int           `json:"memory_mb"`
	BalloonEnabled  bool          `json:"balloon_enabled,omitempty"`
	BalloonMinMB    int           `json:"balloon_min_mb,omitempty"`
	Sockets         int               `json:"sockets"`
	Cores           int               `json:"cores"`
	VCPUs           int               `json:"vcpus,omitempty"`
	CPUType         string            `json:"cpu_type"` // "host" | "x86-64-v2-AES" | "x86-64-v3" | "kvm64" | "qemu64" | "qemu32"
	CompatMode      bool              `json:"compat_mode,omitempty"`
	HyperV          bool              `json:"hyperv,omitempty"`
	NUMA            bool              `json:"numa,omitempty"`
	CPUUnits        int               `json:"cpu_units,omitempty"`
	CPULimit        float64           `json:"cpu_limit,omitempty"`
	CPUWeight       string            `json:"cpu_weight,omitempty"` // "low" | "below_normal" | "normal" | "above_normal" | "high"
	ReservedThreads int               `json:"reserved_threads,omitempty"`
	CPUPinning      string            `json:"cpu_pinning,omitempty"`
	CPUFlags        map[string]string `json:"cpu_flags,omitempty"` // flag -> "on" | "off"
	MemoryShares    int               `json:"memory_shares,omitempty"`
	AllowKSM        *bool             `json:"allow_ksm,omitempty"`
	BIOS            string        `json:"bios"`      // "seabios" | "ovmf"
	Machine         string        `json:"machine"`   // "i440fx" | "q35"
	SCSIHW          string        `json:"scsi_hw"`   // "virtio-scsi-single" | "virtio-scsi-pci" | "lsi"
	EFIDisk         *VMEFIDisk    `json:"efi_disk,omitempty"`
	TPM             *VMTPMState   `json:"tpm,omitempty"`
	Display         VMDisplay      `json:"display"`
	Disks           []VMDisk       `json:"disks"`
	UnusedDisks     []VMUnusedDisk `json:"unused_disks,omitempty"`
	CDROMs          []VMCDROM      `json:"cdroms,omitempty"`
	Networks        []VMNIC       `json:"networks,omitempty"`
	USBController   string        `json:"usb_controller,omitempty"` // "disabled" | "usb2" | "usb3"
	USBDevices      []VMUSBDevice `json:"usb_devices,omitempty"`
	PCIDevices      []VMPCIDevice `json:"pci_devices,omitempty"`
	SerialPorts     []int         `json:"serial_ports,omitempty"`
	Audio           *VMAudio      `json:"audio,omitempty"`
	RNG             *VMRNG        `json:"rng,omitempty"`
	VirtioFS        []VMVirtioFS  `json:"virtiofs,omitempty"`
	CloudInit       *VMCloudInit  `json:"cloud_init,omitempty"`
}

// VMEFIDisk stores OVMF NVRAM variable state settings.
type VMEFIDisk struct {
	StorageID       string `json:"storage_id,omitempty"`
	VolumeRef       string `json:"volume_ref,omitempty"`
	PreEnrolledKeys bool   `json:"pre_enrolled_keys,omitempty"`
}

// VMTPMState configures virtual TPM 2.0 via swtpm.
type VMTPMState struct {
	StorageID string `json:"storage_id,omitempty"`
	Version   string `json:"version"` // "2.0"
}

// VMDisplay configures guest video adapter and keymap.
type VMDisplay struct {
	Type   string `json:"type"` // "vmvga" | "std" | "virtio-gpu" | "qxl" | "cirrus" | "none"
	VRAMMB int    `json:"vram_mb,omitempty"`
	Keymap string `json:"keymap,omitempty"`
}

// VMDisk represents an attached virtual disk (datastore-managed or folder-based).
type VMDisk struct {
	ID              string `json:"id"` // "scsi0", "virtio0", "sata0", "ide0"
	DiskUUID        string `json:"disk_uuid,omitempty"`
	StorageID       string `json:"storage_id,omitempty"`
	StorageGroup    string `json:"storage_group,omitempty"`
	VolumeRef       string `json:"volume_ref,omitempty"`  // relative to datastore root, e.g. "vms/100-alpine/disks/disk-0.qcow2"
	CustomPath      string `json:"custom_path,omitempty"` // for NAS folder / custom dir disks
	Format          string `json:"format"`                // "qcow2" | "raw"
	SizeBytes       uint64 `json:"size_bytes"`
	Controller      string `json:"controller"` // "virtio-scsi-single" | "virtio-scsi" | "virtio-blk" | "sata" | "ide"
	Discard         bool   `json:"discard,omitempty"`
	IOThread        bool   `json:"iothread,omitempty"`
	SSDEmulation    bool   `json:"ssd_emulation,omitempty"`
	Cache            string  `json:"cache,omitempty"` // "none" | "directsync" | "writeback" | "writethrough" | "unsafe"
	AIO              string  `json:"aio,omitempty"`   // "io_uring" | "threads" | "native"
	ReadOnly         bool    `json:"readonly,omitempty"`
	Backup           bool    `json:"backup"`
	SkipReplication  bool    `json:"skip_replication,omitempty"`
	MinIOPS          int     `json:"min_iops,omitempty"`
	MaxIOPS          int     `json:"max_iops,omitempty"`
	ReadMBps         float64 `json:"read_mbps,omitempty"`
	WriteMBps        float64 `json:"write_mbps,omitempty"`
	ReadMaxBurstMB   float64 `json:"read_max_burst_mb,omitempty"`
	WriteMaxBurstMB  float64 `json:"write_max_burst_mb,omitempty"`
	ReadIOPS         int     `json:"read_iops,omitempty"`
	WriteIOPS        int     `json:"write_iops,omitempty"`
	ReadMaxBurstIOPS int     `json:"read_max_burst_iops,omitempty"`
	WriteMaxBurstIOPS int    `json:"write_max_burst_iops,omitempty"`
	Order            int     `json:"order,omitempty"`
}

// VMUnusedDisk represents a detached virtual disk retained on storage for later re-attach, move, or physical removal.
type VMUnusedDisk struct {
	ID           string `json:"id"` // "unused0", "unused1", ...
	DiskUUID     string `json:"disk_uuid,omitempty"`
	StorageID    string `json:"storage_id,omitempty"`
	StorageGroup string `json:"storage_group,omitempty"`
	VolumeRef    string `json:"volume_ref,omitempty"`
	CustomPath   string `json:"custom_path,omitempty"`
	Format       string `json:"format"`
	SizeBytes    uint64 `json:"size_bytes"`
}

// VMCDROM represents an optical drive with an optional ISO image.
type VMCDROM struct {
	Slot      string `json:"slot"` // "ide2" | "ide3" | "sata2"
	StorageID string `json:"storage_id,omitempty"`
	ISOPath   string `json:"iso_path,omitempty"` // datastore-relative or validated NAS share path
	Role      string `json:"role,omitempty"`     // "boot" | "driver" | "extra"
}

// VMNIC represents a virtual network adapter bridged onto a Linux bridge with optional 802.1Q VLAN tag.
type VMNIC struct {
	ID            string  `json:"id"`     // "net0", "net1", ...
	Bridge        string  `json:"bridge"` // "vmbr0", "vmbr1", ... or "" (disconnected)
	VLANTag       int     `json:"vlan_tag,omitempty"`
	Model         string  `json:"model"` // "virtio" | "e1000" | "e1000e" | "rtl8139" | "vmxnet3"
	MAC           string  `json:"mac"`
	Disconnected  bool    `json:"disconnected,omitempty"`
	Firewall      bool    `json:"firewall,omitempty"`
	RateLimitMBps float64 `json:"rate_limit_mbps,omitempty"`
	MTU           int     `json:"mtu,omitempty"`
	Multiqueues   int     `json:"multiqueues,omitempty"`
	SRIOV         bool    `json:"sriov,omitempty"`
}

// VMUSBDevice represents a physical USB device or port passed into the VM.
type VMUSBDevice struct {
	ID            string `json:"id"`   // "usb0"..
	Mode          string `json:"mode"` // "vendor_product" | "port"
	VendorProduct string `json:"vendor_product,omitempty"`
	HostBusPort   string `json:"host_bus_port,omitempty"`
	USB3          bool   `json:"usb3,omitempty"`
	Label         string `json:"label,omitempty"`
}

// VMPCIDevice represents a VFIO PCIe passthrough device.
type VMPCIDevice struct {
	ID           string `json:"id"` // "hostpci0"..
	BDF          string `json:"bdf"`
	AllFunctions bool   `json:"all_functions,omitempty"`
	ROMBar       bool   `json:"rom_bar"`
	PrimaryGPU   bool   `json:"primary_gpu,omitempty"`
	PCIExpress   bool   `json:"pci_express,omitempty"`
	Label        string `json:"label,omitempty"`
}

// VMAudio configures emulated audio hardware.
type VMAudio struct {
	Controller string `json:"controller"` // "ich9-intel-hda" | "intel-hda" | "ac97"
	Driver     string `json:"driver"`     // "none" | "spice"
}

// VMRNG configures VirtIO entropy source.
type VMRNG struct {
	Source   string `json:"source"` // "/dev/urandom" | "/dev/random" | "/dev/hwrng"
	MaxBytes int    `json:"max_bytes,omitempty"`
	PeriodMs int    `json:"period_ms,omitempty"`
}

// VMVirtioFS shares a host NAS folder into the guest via virtiofsd.
type VMVirtioFS struct {
	ID       string `json:"id"`
	HostPath string `json:"host_path"`
	MountTag string `json:"mount_tag"`
	Cache    string `json:"cache,omitempty"` // "auto" | "always" | "never"
}

// VMCloudInit configures NoCloud ISO9660 cloud-init drive settings.
type VMCloudInit struct {
	Enabled        bool               `json:"enabled"`
	Slot           string             `json:"slot,omitempty"`
	StorageID      string             `json:"storage_id,omitempty"`
	Hostname       string             `json:"hostname,omitempty"`
	Username       string             `json:"username,omitempty"`
	PasswordSet    bool               `json:"password_set,omitempty"`
	SSHPublicKeys  string             `json:"ssh_public_keys,omitempty"`
	PackageUpgrade bool               `json:"package_upgrade,omitempty"`
	DNSDomain      string             `json:"dns_domain,omitempty"`
	DNSServers     string             `json:"dns_servers,omitempty"`
	IPConfigs      map[string]string  `json:"ip_configs,omitempty"` // e.g. "net0": "ip=dhcp" or "ip=10.0.0.10/24,gw=10.0.0.1"
	CustomUserData string             `json:"custom_user_data,omitempty"`
	ExtraMeta      map[string]string  `json:"extra_meta,omitempty"`
}

// VMOptions captures all Proxmox-compatible VM runtime options + TASK-086 boot splash.
type VMOptions struct {
	Autostart           string           `json:"autostart"` // "no" | "yes" | "last_state"
	LastRunning         bool             `json:"last_running,omitempty"`
	StartOrder          int              `json:"start_order,omitempty"`
	ShutdownOrder       int              `json:"shutdown_order,omitempty"`
	StartupDelaySec     int              `json:"startup_delay_sec,omitempty"`
	ShutdownTimeoutSec  int              `json:"shutdown_timeout_sec,omitempty"`
	IgnoreMissingMedia  bool             `json:"ignore_missing_media,omitempty"`
	OSType              string           `json:"os_type"` // "linux" | "win11" | "win10" | "other"
	BootOrder           []VMBootEntry    `json:"boot_order,omitempty"`
	TabletPointer       bool             `json:"tablet_pointer"`
	Hotplug             []string         `json:"hotplug,omitempty"` // "disk", "network", "usb"
	ACPI                bool             `json:"acpi"`
	KVM                 bool             `json:"kvm"`
	FreezeCPU           bool             `json:"freeze_cpu,omitempty"`
	LocalTimeRTC        *bool            `json:"local_time_rtc,omitempty"`
	RTCStartDate        string           `json:"rtc_start_date,omitempty"`
	SMBIOS              VMSMBIOS         `json:"smbios"`
	GuestAgent          VMGuestAgentOpts `json:"guest_agent"`
	Protection          bool             `json:"protection,omitempty"`
	StateStorageID      string           `json:"state_storage_id,omitempty"`
	StatsMode           string           `json:"stats_mode,omitempty"` // "" / "inherit" | "enabled" | "disabled"
	BootSplash          string           `json:"boot_splash"`          // "puq-lockup" | "puq-cube" | "standard"
	BootSplashTimeoutMs int              `json:"boot_splash_timeout_ms"`
}

// VMBootEntry defines one boot device priority item.
type VMBootEntry struct {
	Device  string `json:"device"` // "scsi0", "ide2", "net0", ...
	Enabled bool   `json:"enabled"`
}

// VMSMBIOS defines SMBIOS Type 1 fields.
type VMSMBIOS struct {
	UUID         string `json:"uuid,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Product      string `json:"product,omitempty"`
	Version      string `json:"version,omitempty"`
	Serial       string `json:"serial,omitempty"`
	SKU          string `json:"sku,omitempty"`
	Family       string `json:"family,omitempty"`
}

// VMGuestAgentOpts configures QEMU Guest Agent behavior.
type VMGuestAgentOpts struct {
	Enabled          bool `json:"enabled"`
	RunTrim          bool `json:"run_trim,omitempty"`
	FreezeOnSnapshot bool `json:"freeze_on_snapshot"`
}

// VMPermissions controls per-VM access for non-admin users and groups.
type VMPermissions struct {
	AllowedUsers  []string `json:"allowed_users,omitempty"`
	AllowedGroups []string `json:"allowed_groups,omitempty"`
}

// VMSnapshotRecord stores a point-in-time snapshot with frozen hardware & options.
type VMSnapshotRecord struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	ParentID    string     `json:"parent_id,omitempty"`
	IncludeRAM  bool       `json:"include_ram"`
	Backend     string     `json:"backend"` // "qcow2" | "btrfs"
	StateFile   string     `json:"state_file,omitempty"`
	Hardware    VMHardware `json:"hardware"`
	Options     VMOptions  `json:"options"`
	CreatedAt   string     `json:"created_at"`
}

// VMFirewallConfig defines Proxmox-compatible per-VM nftables firewall configuration.
type VMFirewallConfig struct {
	Options VMFirewallOptions `json:"options"`
	Rules   []VMFirewallRule  `json:"rules,omitempty"`
	IPSets  []VMFirewallIPSet `json:"ipsets,omitempty"`
	Aliases []VMFirewallAlias `json:"aliases,omitempty"`
}

// VMFirewallOptions holds per-VM firewall policy flags.
type VMFirewallOptions struct {
	Enabled      bool   `json:"enabled"`
	DHCP         bool   `json:"dhcp"`
	NDP          bool   `json:"ndp"`
	RAdv         bool   `json:"radv,omitempty"`
	MACFilter    bool   `json:"mac_filter"`
	IPFilter     bool   `json:"ip_filter,omitempty"`
	InputPolicy  string `json:"input_policy"`  // "DROP" | "ACCEPT" | "REJECT"
	OutputPolicy string `json:"output_policy"` // "ACCEPT" | "DROP" | "REJECT"
	LogLevelIn   string `json:"log_level_in,omitempty"`
	LogLevelOut  string `json:"log_level_out,omitempty"`
}

// VMFirewallRule defines one IN/OUT packet filter rule for a VM.
type VMFirewallRule struct {
	ID        string `json:"id"`
	Enabled   bool   `json:"enabled"`
	Direction string `json:"direction"` // "IN" | "OUT"
	Action    string `json:"action"`    // "ACCEPT" | "DROP" | "REJECT"
	Interface string `json:"interface,omitempty"`
	Protocol  string `json:"protocol,omitempty"` // "tcp" | "udp" | "icmp" | ""
	Source    string `json:"source,omitempty"`
	Dest      string `json:"dest,omitempty"`
	SPort      string `json:"sport,omitempty"`
	DPort      string `json:"dport,omitempty"`
	SourcePort string `json:"source_port,omitempty"`
	DestPort   string `json:"dest_port,omitempty"`
	Log       bool   `json:"log,omitempty"`
	Comment   string `json:"comment,omitempty"`
}

// VMFirewallIPSet defines a named CIDR list.
type VMFirewallIPSet struct {
	Name    string   `json:"name"`
	CIDRs   []string `json:"cidrs"`
	Comment string   `json:"comment,omitempty"`
}

// VMFirewallAlias defines a named IP/CIDR alias.
type VMFirewallAlias struct {
	Name    string `json:"name"`
	CIDR    string `json:"cidr"`
	Comment string `json:"comment,omitempty"`
}

// VMHAPolicy is reserved for future TASK-085 VM Cluster HA failover.
type VMHAPolicy struct {
	Enabled  bool   `json:"enabled"`
	Priority int    `json:"priority,omitempty"`
	Group    string `json:"group,omitempty"`
}

// VMReplicationPolicy is reserved for future TASK-085 incremental Btrfs replication.
type VMReplicationPolicy struct {
	Enabled     bool   `json:"enabled"`
	Schedule    string `json:"schedule,omitempty"`
	TargetNode  string `json:"target_node,omitempty"`
	LastSyncAt  string `json:"last_sync_at,omitempty"`
}

// VMBackupRetention configures Proxmox-compatible GFS backup pruning rules.
type VMBackupRetention struct {
	KeepAll     bool `json:"keep_all,omitempty"`
	KeepLast    int  `json:"keep_last,omitempty"`
	KeepHourly  int  `json:"keep_hourly,omitempty"`
	KeepDaily   int  `json:"keep_daily,omitempty"`
	KeepWeekly  int  `json:"keep_weekly,omitempty"`
	KeepMonthly int  `json:"keep_monthly,omitempty"`
	KeepYearly  int  `json:"keep_yearly,omitempty"`
}

// UnmarshalJSON accepts cleared empty-string or null numeric fields without failing.
func (r *VMBackupRetention) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parseFlexInt := func(b json.RawMessage) int {
		s := strings.TrimSpace(string(b))
		if s == "" || s == "null" || s == `""` {
			return 0
		}
		s = strings.Trim(s, `"`)
		if s == "" {
			return 0
		}
		v, _ := strconv.Atoi(s)
		if v < 0 {
			return 0
		}
		return v
	}
	if b, ok := raw["keep_all"]; ok {
		var ka bool
		_ = json.Unmarshal(b, &ka)
		r.KeepAll = ka
	}
	r.KeepLast = parseFlexInt(raw["keep_last"])
	r.KeepHourly = parseFlexInt(raw["keep_hourly"])
	r.KeepDaily = parseFlexInt(raw["keep_daily"])
	r.KeepWeekly = parseFlexInt(raw["keep_weekly"])
	r.KeepMonthly = parseFlexInt(raw["keep_monthly"])
	r.KeepYearly = parseFlexInt(raw["keep_yearly"])
	return nil
}

// VMDatastore represents a configured VM storage backend (local Btrfs, NAS folder, remote NFS, or PBS).
type VMDatastore struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Type            string            `json:"type"`            // "local_btrfs" | "folder" | "nfs" | "pbs"
	Scope           string            `json:"scope"`           // "local" | "shared"
	NodeID          string            `json:"node_id,omitempty"`
	NodeName        string            `json:"node_name,omitempty"`
	Enabled         bool              `json:"enabled"`
	ContentTypes    []string          `json:"content_types"` // "images", "iso", "backup"
	Preallocation   string            `json:"preallocation,omitempty"` // "default" | "off" | "metadata" | "full"
	Retention       VMBackupRetention `json:"retention"`
	StorageGroup    string            `json:"storage_group,omitempty"`
	IsDefault       bool              `json:"is_default,omitempty"`
	VolumeID        string            `json:"volume_id,omitempty"`
	VolumeName      string            `json:"volume_name,omitempty"`
	Path            string            `json:"path,omitempty"` // host path (for local_btrfs / folder) or mount point (for nfs)
	NFSServer        string            `json:"nfs_server,omitempty"`
	NFSExport        string            `json:"nfs_export,omitempty"`
	NFSVersion       string            `json:"nfs_version,omitempty"`        // "auto" | "4.2" | "4.1" | "4.0" | "3"
	NFSActiveVersion string            `json:"nfs_active_version,omitempty"` // negotiated version from /proc/mounts ("4.2" | "4.1" | "4.0" | "3")
	PBSServer       string            `json:"pbs_server,omitempty"`
	PBSDatastore    string            `json:"pbs_datastore,omitempty"`
	PBSNamespace    string            `json:"pbs_namespace,omitempty"`
	PBSAuthID       string            `json:"pbs_auth_id,omitempty"`
	PBSFingerprint  string            `json:"pbs_fingerprint,omitempty"`
	PBSEncrypt      bool              `json:"pbs_encrypt,omitempty"`
	RAIDType        string            `json:"raid_type,omitempty"`
	Status          string            `json:"status"` // "healthy" | "offline" | "locked" | "error" | "disabled" | "crashed" | "missing" | "read_only"
	Mounted         bool              `json:"mounted"`
	ReadOnly        bool              `json:"read_only,omitempty"`
	StatusReason    string            `json:"status_reason,omitempty"`
	TotalBytes      uint64            `json:"total_bytes"`
	UsedBytes       uint64 `json:"used_bytes"`
	FreeBytes       uint64 `json:"free_bytes"`
	AllocatedVDisks uint64 `json:"allocated_vdisks"`
	VMCount         int    `json:"vm_count"`
	DiskCount       int    `json:"disk_count"`
	Note            string `json:"note,omitempty"`
	CreatedAt       string `json:"created_at"`
}

// VMBridge represents a Proxmox-style VLAN-aware Linux bridge managed by VMM & Control Panel.
type VMBridge struct {
	Name          string   `json:"name"` // "vmbr0", "br0", ...
	DisplayName   string   `json:"display_name"`
	NodeID        string   `json:"node_id,omitempty"`
	NodeName      string   `json:"node_name,omitempty"`
	Type          string   `json:"type"` // "external" | "internal"
	Slaves        []string `json:"slaves,omitempty"`
	VLANFiltering bool     `json:"vlan_filtering"`
	DefaultVLAN   int      `json:"default_vlan,omitempty"`
	IPv4Mode      string   `json:"ipv4_mode,omitempty"` // "none" | "dhcp" | "manual"
	IPv4Address   string   `json:"ipv4_address,omitempty"`
	MTU           int      `json:"mtu,omitempty"`
	State         string   `json:"state"` // "up" | "down" | "missing"
	SpeedMbps     int      `json:"speed_mbps"`
	RxBytesPerSec uint64   `json:"rx_bytes_sec"`
	TxBytesPerSec uint64   `json:"tx_bytes_sec"`
	VMCount       int      `json:"vm_count"`
	Comment       string   `json:"comment,omitempty"`
}

// VMRef identifies a VM by UUID and display name for clickable UI links.
type VMRef struct {
	VMUUID string `json:"vm_uuid"`
	VMName string `json:"vm_name"`
}

// VMImage represents a cataloged ISO or importable disk image.
type VMImage struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // "iso" | "disk"
	StorageID   string   `json:"storage_id"`
	StorageName string   `json:"storage_name,omitempty"`
	RelPath     string   `json:"rel_path"`
	FullPath    string   `json:"full_path"`
	Format      string   `json:"format,omitempty"`
	SizeBytes   uint64   `json:"size_bytes"`
	UsedByVMs   []string `json:"used_by_vms,omitempty"`
	UsedBy      []VMRef  `json:"used_by,omitempty"`
	CreatedAt   string   `json:"created_at"`
}

// VMSettings stores global VMM configuration in vault.luks.
type VMSettings struct {
	ReservedHostMemoryMB       int    `json:"reserved_host_memory_mb"` // default 1024
	DefaultStorageID           string `json:"default_storage_id,omitempty"`
	DefaultBridge              string `json:"default_bridge,omitempty"`
	DefaultBootSplash          string `json:"default_boot_splash"`            // "puq-lockup"
	DefaultBootSplashTimeoutMs int    `json:"default_boot_splash_timeout_ms"` // 3000
	CPUAlertPercent            int    `json:"cpu_alert_percent"`              // default 90
	MemAlertPercent            int    `json:"mem_alert_percent"`              // default 90
	StatsEnabled               *bool  `json:"stats_enabled,omitempty"`        // nil -> true
	StatsRetentionDays         int    `json:"stats_retention_days,omitempty"` // default 30
	MaxConcurrentMigrations    int    `json:"max_concurrent_migrations,omitempty"` // default 2
	MaxConcurrentBackups       int    `json:"max_concurrent_backups,omitempty"`    // default 2
	NextVMID                   int    `json:"next_vmid"`                      // starts at 100
}

// EffectiveMaxConcurrentMigrations returns the clamped concurrency limit for storage migrations (1..16, default 2).
func (s VMSettings) EffectiveMaxConcurrentMigrations() int {
	if s.MaxConcurrentMigrations <= 0 {
		return 2
	}
	if s.MaxConcurrentMigrations > 16 {
		return 16
	}
	return s.MaxConcurrentMigrations
}

// EffectiveMaxConcurrentBackups returns the clamped concurrency limit for VM backups (1..16, default 2).
func (s VMSettings) EffectiveMaxConcurrentBackups() int {
	if s.MaxConcurrentBackups <= 0 {
		return 2
	}
	if s.MaxConcurrentBackups > 16 {
		return 16
	}
	return s.MaxConcurrentBackups
}

// EffectiveStatsEnabled returns whether global VM statistics collection is enabled.
func (s VMSettings) EffectiveStatsEnabled() bool {
	if s.StatsEnabled == nil {
		return true
	}
	return *s.StatsEnabled
}

// EffectiveStatsRetentionDays returns the clamped retention window (1..365 days, default 30).
func (s VMSettings) EffectiveStatsRetentionDays() int {
	if s.StatsRetentionDays <= 0 {
		return 30
	}
	if s.StatsRetentionDays > 365 {
		return 365
	}
	return s.StatsRetentionDays
}

// VMLogEntry records an operational event for VMM -> Log.
type VMLogEntry struct {
	ID     string `json:"id"`
	Level  string `json:"level"` // "Information" | "Warning" | "Error"
	Time   string `json:"time"`
	User   string `json:"user"`
	VMUUID string `json:"vm_uuid,omitempty"`
	VMName string `json:"vm_name,omitempty"`
	VMID   int    `json:"vmid,omitempty"`
	Event  string `json:"event"`
}

// VMStatusView combines persistent VMConfig with live runtime state and telemetry.
type VMStatusView struct {
	Config            VMConfig               `json:"config"`
	NodeID            string                 `json:"node_id,omitempty"`
	NodeName          string                 `json:"node_name,omitempty"`
	Status            string                 `json:"status"` // "stopped" | "starting" | "running" | "shutting_down" | "paused" | "suspended" | "backing_up" | "restoring" | "cloning"
	PowerState        string                 `json:"power_state,omitempty"` // "stopped" | "starting" | "running" | "shutting_down" | "paused" | "suspended"
	ActiveLock        string                 `json:"active_lock,omitempty"` // "" | "backup" | "restore" | "cloning" | "snapshot" | "rollback" | "migrating"
	PID               int                    `json:"pid,omitempty"`
	HostCPUPercent    float64                `json:"host_cpu_percent"`
	HostMemBytes      uint64                 `json:"host_mem_bytes"`
	HostMemLimit      uint64                 `json:"host_mem_limit"`
	GuestIPs          []string               `json:"guest_ips,omitempty"`
	GuestAgentState   string                 `json:"guest_agent_state"` // "not_configured" | "not_running" | "running"
	DiskReadBytesSec  uint64                 `json:"disk_read_bytes_sec"`
	DiskWriteBytesSec uint64                 `json:"disk_write_bytes_sec"`
	DiskReadIOPS      uint64                 `json:"disk_read_iops"`
	DiskWriteIOPS     uint64                 `json:"disk_write_iops"`
	NetRxBytesSec     uint64                 `json:"net_rx_bytes_sec"`
	NetTxBytesSec     uint64                 `json:"net_tx_bytes_sec"`
	DiskStats         map[string]VMDiskRate  `json:"disk_stats,omitempty"`
	NICStats          map[string]VMNICRate   `json:"nic_stats,omitempty"`
	PendingChanges    []string               `json:"pending_changes,omitempty"`
	UptimeSec         int64                  `json:"uptime_sec,omitempty"`
	LastError         string                 `json:"last_error,omitempty"`
	StorageBroken     bool                   `json:"storage_broken,omitempty"`
	StorageReadOnly   bool                   `json:"storage_read_only,omitempty"`
	StorageError      string                 `json:"storage_error,omitempty"`
}

// VMDiskRate reports live read/write throughput and IOPS for one virtual disk.
type VMDiskRate struct {
	ID            string `json:"id"`
	ReadBytesSec  uint64 `json:"read_bytes_sec"`
	WriteBytesSec uint64 `json:"write_bytes_sec"`
	ReadIOPS      uint64 `json:"read_iops"`
	WriteIOPS     uint64 `json:"write_iops"`
	ActualBytes   uint64 `json:"actual_bytes"`
}

// VMNICRate reports live TX/RX throughput and link state for one VM NIC.
type VMNICRate struct {
	ID            string `json:"id"`
	TapName       string `json:"tap_name"`
	Connected     bool   `json:"connected"`
	RxBytesPerSec uint64 `json:"rx_bytes_sec"`
	TxBytesPerSec uint64 `json:"tx_bytes_sec"`
}

// VMNodeSummary describes one hypervisor node (1 node in single-node mode, N in TASK-085 cluster).
type VMNodeSummary struct {
	NodeID        string  `json:"node_id"`
	NodeName      string  `json:"node_name"`
	Online        bool    `json:"online"`
	KVMReady      bool    `json:"kvm_ready"`
	CPUModel      string  `json:"cpu_model,omitempty"`
	CPUCores      int     `json:"cpu_cores"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemTotalMB    uint64  `json:"mem_total_mb"`
	MemUsedMB     uint64  `json:"mem_used_mb"`
	MemAvailMB    uint64  `json:"mem_avail_mb"`
	MemPercent    float64 `json:"mem_percent"`
	RunningVMs    int     `json:"running_vms"`
	TotalVMs      int     `json:"total_vms"`
}

// VMMOverview summarizes host health, VM counts, datastore health, and host CPU/RAM/node metrics.
type VMMOverview struct {
	Status          string           `json:"status"` // "healthy" | "warning" | "error"
	Message         string           `json:"message"`
	NodeID          string           `json:"node_id,omitempty"`
	NodeName        string           `json:"node_name,omitempty"`
	Hostname        string           `json:"hostname"`
	KernelVersion   string           `json:"kernel_version,omitempty"`
	QEMUVersion     string           `json:"qemu_version,omitempty"`
	UptimeSec       int64            `json:"uptime_sec,omitempty"`
	KVMReady        bool             `json:"kvm_ready"`
	IOMMUReady      bool             `json:"iommu_ready"`
	IOMMUGroupCount int              `json:"iommu_group_count"`
	HostCount       int              `json:"host_count"`
	TotalVMs        int              `json:"total_vms"`
	RunningVMs      int              `json:"running_vms"`
	PausedVMs       int              `json:"paused_vms"`
	StoppedVMs      int              `json:"stopped_vms"`
	AllocatedVCPUs  int              `json:"allocated_vcpus"`
	AllocatedMemMB  int              `json:"allocated_mem_mb"`
	TotalDatastores int              `json:"total_datastores"`
	HealthyStores   int              `json:"healthy_stores"`
	VMDiskRxPerSec  uint64           `json:"vm_disk_rx_per_sec"`
	VMDiskTxPerSec  uint64           `json:"vm_disk_tx_per_sec"`
	VMDiskReadIOPS  uint64           `json:"vm_disk_read_iops"`
	VMDiskWriteIOPS uint64           `json:"vm_disk_write_iops"`
	VMNetRxPerSec   uint64           `json:"vm_net_rx_per_sec"`
	VMNetTxPerSec   uint64           `json:"vm_net_tx_per_sec"`
	HostCPUModel    string           `json:"host_cpu_model,omitempty"`
	HostCPUCores    int              `json:"host_cpu_cores"`
	HostCPUPercent  float64          `json:"host_cpu_percent"`
	HostMemTotalMB  uint64           `json:"host_mem_total_mb"`
	HostMemUsedMB   uint64           `json:"host_mem_used_mb"`
	HostMemAvailMB  uint64           `json:"host_mem_avail_mb"`
	HostMemPercent  float64          `json:"host_mem_percent"`
	Nodes           []VMNodeSummary  `json:"nodes,omitempty"`
	HostLANs        []VMHostLANRate  `json:"host_lans,omitempty"`
}

// VMOperation tracks a background VMM task in the unified queue (similar to Container Manager operations).
type VMOperation struct {
	ID            string   `json:"id"`
	NodeID        string   `json:"node_id,omitempty"`
	NodeName      string   `json:"node_name,omitempty"`
	Kind          string   `json:"kind"` // "vm_backup" | "vm_backup_job" | "vm_restore" | "vm_import" | "vm_snapshot" | "vm_rollback" | "disk_move" | "disk_resize" | "vm_clone" | "pbs_install"
	Title           string   `json:"title"`
	VMUUID          string   `json:"vm_uuid,omitempty"`
	VMID            int      `json:"vmid,omitempty"`
	VMName          string   `json:"vm_name,omitempty"`
	StorageID       string   `json:"storage_id,omitempty"`
	TargetType      string   `json:"target_type,omitempty"`
	TargetID        string   `json:"target_id,omitempty"`
	TargetStorageID string   `json:"target_storage_id,omitempty"`
	Action          string   `json:"action"`
	Status          string   `json:"status"` // "queued" | "running" | "completed" | "failed" | "cancelled"
	QueuePosition   int      `json:"queue_position,omitempty"`
	QueueSeq        uint64   `json:"-"`
	Phase           string   `json:"phase,omitempty"`
	Percent       float64  `json:"percent"`
	BytesDone     int64    `json:"bytes_done,omitempty"`
	BytesTotal    int64    `json:"bytes_total,omitempty"`
	SpeedBytesSec int64    `json:"speed_bytes_sec,omitempty"`
	ETASeconds    int64    `json:"eta_seconds,omitempty"`
	CanCancel     bool     `json:"can_cancel"`
	Actor         string   `json:"actor,omitempty"`
	ResultSummary string   `json:"result_summary,omitempty"`
	Error         string   `json:"error,omitempty"`
	StartedAt     string   `json:"started_at"`
	FinishedAt    string   `json:"finished_at,omitempty"`
	Lines         []string `json:"lines"`
}

// VMDatastoreDiskItem describes a virtual disk stored in a datastore for the Content Inspector.
type VMDatastoreDiskItem struct {
	VMUUID           string `json:"vm_uuid,omitempty"`
	VMID             int    `json:"vmid,omitempty"`
	VMName           string `json:"vm_name,omitempty"`
	VMStatus         string `json:"vm_status,omitempty"`
	DiskID           string `json:"disk_id,omitempty"`
	RawDiskID        string `json:"raw_disk_id,omitempty"`
	DiskUUID         string `json:"disk_uuid,omitempty"`
	IsUnused         bool   `json:"is_unused,omitempty"`
	FileName         string `json:"file_name"`
	FilePath         string `json:"file_path"`
	Format           string `json:"format"`
	ProvisionedBytes uint64 `json:"provisioned_bytes"`
	ActualBytes      uint64 `json:"actual_bytes"`
	Orphan           bool   `json:"orphan,omitempty"`
}

// VMDatastoreVMItem describes a VM whose configuration folder resides on a datastore.
type VMDatastoreVMItem struct {
	VMUUID           string `json:"vm_uuid"`
	VMName           string `json:"vm_name"`
	VMStatus         string `json:"vm_status"`
	DisksOnStore     int    `json:"disks_on_store"`
	TotalDisks       int    `json:"total_disks"`
	TotalDiskBytes   uint64 `json:"total_disk_bytes"`
	BIOS             string `json:"bios,omitempty"`
	HasTPM           bool   `json:"has_tpm,omitempty"`
}

// VMDatastoreContents holds all VM configs, disks, ISOs, and backups residing on one datastore.
type VMDatastoreContents struct {
	Datastore VMDatastore           `json:"datastore"`
	VMs       []VMDatastoreVMItem   `json:"vms"`
	Disks     []VMDatastoreDiskItem `json:"disks"`
	ISOs      []VMImage             `json:"isos"`
	Backups   []VMBackupRecord      `json:"backups"`
}

// VMHostDevice describes a physical host USB or PCI device available for passthrough.
type VMHostDevice struct {
	Kind          string `json:"kind"` // "usb" | "pci"
	ID            string `json:"id"`   // "vendor:product" or BDF "0000:01:00.0"
	Label         string `json:"label"`
	ClassName     string `json:"class_name,omitempty"`
	VendorName    string `json:"vendor_name,omitempty"`
	DeviceName    string `json:"device_name,omitempty"`
	Driver        string `json:"driver,omitempty"`
	VendorProduct string `json:"vendor_product,omitempty"`
	Manufacturer  string `json:"manufacturer,omitempty"`
	Product       string `json:"product,omitempty"`
	Speed         string `json:"speed,omitempty"`
	BusPort       string `json:"bus_port,omitempty"`
	IOMMUGroup    string `json:"iommu_group,omitempty"`
	ClaimedBy     string `json:"claimed_by,omitempty"`
}

// VMBackupScheduleJob represents a Proxmox-style scheduled backup job.
type VMBackupScheduleJob struct {
	ID                 string            `json:"id"`
	Enabled            bool              `json:"enabled"`
	Node               string            `json:"node,omitempty"` // "" = -- All --
	StorageID          string            `json:"storage_id"`
	Schedule           string            `json:"schedule"` // "03:00", "sun 04:00", "hourly", "every 6h"
	SelectionMode      string            `json:"selection_mode"` // "include" | "all" | "exclude"
	VMUUIDs            []string          `json:"vm_uuids,omitempty"`
	PoolIDs            []string          `json:"pool_ids,omitempty"`
	VMIDs              []int             `json:"vmids,omitempty"`
	Mode               string            `json:"mode"` // "snapshot" | "suspend" | "stop"
	Compress           string            `json:"compress"` // "zstd" | "gzip" | "none"
	Comment            string            `json:"comment,omitempty"`
	UseStorageDefault  bool              `json:"use_storage_default"`
	Retention          VMBackupRetention `json:"retention"`
	NoteTemplate       string            `json:"note_template,omitempty"`
	BandwidthLimitMBps int               `json:"bandwidth_limit_mbps,omitempty"`
	ZstdThreads        int               `json:"zstd_threads,omitempty"`
	RepeatMissed       bool              `json:"repeat_missed,omitempty"`
	LastRunAt          string            `json:"last_run_at,omitempty"`
	LastStatus         string            `json:"last_status,omitempty"`
	NextRunAt          string            `json:"next_run_at,omitempty"`
	CreatedAt          string            `json:"created_at"`
}

// VMHostLANRate reports live host NIC throughput for Overview selector.
type VMHostLANRate struct {
	Name          string `json:"name"`
	RxBytesPerSec uint64 `json:"rx_bytes_sec"`
	TxBytesPerSec uint64 `json:"tx_bytes_sec"`
}

// PBSRepository stores Proxmox Backup Server repository settings (secret encrypted separately).
type PBSRepository struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Server      string `json:"server"` // host:port
	Datastore   string `json:"datastore"`
	Namespace   string `json:"namespace,omitempty"`
	AuthID      string `json:"auth_id"` // user@pbs!token
	Fingerprint string `json:"fingerprint,omitempty"`
	Encrypt     bool   `json:"encrypt,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// VMSecrets stores sensitive per-VM & PBS secrets in vault.luks (never written to plaintext vm.json).
type VMSecrets struct {
	CloudInitPasswords map[string]string `json:"cloud_init_passwords,omitempty"` // vm_uuid -> plaintext/hashed secret
	PBSSecrets         map[string]string `json:"pbs_secrets,omitempty"`          // repo_id -> token secret/password
	PBSEncryptKeys     map[string]string `json:"pbs_encrypt_keys,omitempty"`     // repo_id -> encryption key JSON
}

// VMPoolQuotas defines resource caps enforced for VMs within a Resource Pool.
type VMPoolQuotas struct {
	MaxVMs       int `json:"max_vms,omitempty"`
	MaxVCPU      int `json:"max_vcpu,omitempty"`
	MaxRAMMB     int `json:"max_ram_mb,omitempty"`
	MaxStorageGB int `json:"max_storage_gb,omitempty"`
}

// VMPoolRBACBinding grants a user or group a role within a Resource Pool.
type VMPoolRBACBinding struct {
	Principal string `json:"principal"`
	IsGroup   bool   `json:"is_group,omitempty"`
	Role      string `json:"role"` // "viewer" | "operator" | "admin"
}

// VMPool models a Proxmox-style Resource Pool persisted in vault.luks (vm-pools.json).
type VMPool struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Comment        string              `json:"comment,omitempty"`
	Color          string              `json:"color,omitempty"`
	VMUUIDs        []string            `json:"vm_uuids,omitempty"`
	StorageIDs     []string            `json:"storage_ids,omitempty"`
	Quotas         VMPoolQuotas        `json:"quotas"`
	BackupPolicyID string              `json:"backup_policy_id,omitempty"`
	RBACBindings   []VMPoolRBACBinding `json:"rbac_bindings,omitempty"`
	CreatedAt      string              `json:"created_at"`
	UpdatedAt      string              `json:"updated_at"`
}

// VMCloudInitSnippet stores a reusable Cloud-Init template (user-data, network-config, meta-data).
type VMCloudInitSnippet struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"` // "user-data" | "network-config" | "meta-data"
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
	BuiltIn     bool   `json:"built_in,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}
