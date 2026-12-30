export interface VMDisk {
  id: string
  disk_uuid?: string
  storage_id?: string
  storage_group?: string
  volume_ref?: string
  custom_path?: string
  format: 'qcow2' | 'raw' | string
  size_bytes: number
  controller: string
  discard?: boolean
  iothread?: boolean
  ssd_emulation?: boolean
  cache?: string
  aio?: string
  readonly?: boolean
  backup: boolean
  min_iops?: number
  max_iops?: number
  read_mbps?: number
  write_mbps?: number
  read_max_burst_mb?: number
  write_max_burst_mb?: number
  read_iops?: number
  write_iops?: number
  read_max_burst_iops?: number
  write_max_burst_iops?: number
}

export interface VMUnusedDisk {
  id: string
  disk_uuid?: string
  storage_id?: string
  storage_group?: string
  volume_ref?: string
  custom_path?: string
  format: 'qcow2' | 'raw' | string
  size_bytes: number
}

export interface VMCDROM {
  slot: string
  storage_id?: string
  iso_path?: string
  role?: string
}

export interface VMNIC {
  id: string
  bridge: string
  vlan_tag?: number
  model: string
  mac: string
  disconnected?: boolean
  firewall?: boolean
  rate_limit_mbps?: number
  mtu?: number
  multiqueues?: number
  sriov?: boolean
}

export interface VMUSBDevice {
  id: string
  mode: 'spice' | 'vendor_product' | 'port' | string
  vendor_product?: string
  host_bus_port?: string
  usb3?: boolean
  label?: string
}

export interface VMHostDevice {
  kind: 'usb' | 'pci' | string
  id: string
  label: string
  class_name?: string
  vendor_name?: string
  device_name?: string
  driver?: string
  vendor_product?: string
  manufacturer?: string
  product?: string
  speed?: string
  bus_port?: string
  iommu_group?: string
  claimed_by?: string
}

export interface VMPCIDevice {
  id: string
  bdf: string
  all_functions?: boolean
  rom_bar: boolean
  primary_gpu?: boolean
  pci_express?: boolean
  label?: string
}

export interface VMCloudInit {
  enabled: boolean
  slot?: string
  storage_id?: string
  hostname?: string
  username?: string
  password_set?: boolean
  ssh_public_keys?: string
  package_upgrade?: boolean
  dns_domain?: string
  dns_servers?: string
  ip_configs?: Record<string, string>
  custom_user_data?: string
}

export interface VMLogEntry {
  id: string
  level: string
  time: string
  user: string
  vm_uuid?: string
  vm_name?: string
  vmid?: number
  event: string
}

export interface VMFirewallRule {
  id: string
  enabled: boolean
  direction: 'IN' | 'OUT' | string
  action: 'ACCEPT' | 'DROP' | 'REJECT' | string
  interface?: string
  protocol?: string
  source?: string
  dest?: string
  sport?: string
  dport?: string
  log?: boolean
  comment?: string
}

export interface VMFirewallConfig {
  options: {
    enabled: boolean
    dhcp: boolean
    ndp: boolean
    radv?: boolean
    mac_filter: boolean
    ip_filter?: boolean
    input_policy: string
    output_policy: string
  }
  rules?: VMFirewallRule[]
  ipsets?: { name: string; cidrs: string[]; comment?: string }[]
  aliases?: { name: string; cidr: string; comment?: string }[]
}

export interface VMSnapshotRecord {
  id: string
  name: string
  description?: string
  parent_id?: string
  include_ram: boolean
  backend: string
  created_at: string
}

export interface VMConfig {
  schema_version?: number
  vmid?: number
  uuid: string
  name: string
  description?: string
  tags?: string[]
  template?: boolean
  template_parent_uuid?: string
  pool_id?: string
  lock?: string
  path_mode: 'datastore' | 'share' | 'custom' | string
  storage_id: string
  storage_group?: string
  vm_dir_rel?: string
  custom_dir?: string
  hardware: {
    memory_mb: number
    balloon_enabled?: boolean
    balloon_min_mb?: number
    memory_shares?: number
    allow_ksm?: boolean
    sockets: number
    cores: number
    vcpus?: number
    cpu_type: string
    compat_mode?: boolean
    hyperv?: boolean
    numa?: boolean
    cpu_units?: number
    cpu_limit?: number
    cpu_weight?: string
    reserved_threads?: number
    cpu_pinning?: string
    cpu_flags?: Record<string, 'on' | 'off' | string>
    bios: 'seabios' | 'ovmf' | string
    machine: 'i440fx' | 'q35' | string
    scsi_hw: string
    efi_disk?: { storage_id?: string; pre_enrolled_keys?: boolean }
    tpm?: { storage_id?: string; version: string }
    display: { type: string; vram_mb?: number; keymap?: string }
    disks: VMDisk[]
    unused_disks?: VMUnusedDisk[]
    cdroms?: VMCDROM[]
    networks?: VMNIC[]
    usb_controller?: string
    usb_devices?: VMUSBDevice[]
    pci_devices?: VMPCIDevice[]
    serial_ports?: number[]
    audio?: { controller: string; driver: string }
    rng?: { source: string; max_bytes?: number; period_ms?: number }
    virtiofs?: { id: string; host_path: string; mount_tag: string; cache?: string }[]
    cloud_init?: VMCloudInit
  }
  options: {
    autostart: 'no' | 'yes' | 'last_state' | string
    start_order?: number
    shutdown_order?: number
    startup_delay_sec?: number
    shutdown_timeout_sec?: number
    ignore_missing_media?: boolean
    os_type: 'linux' | 'win11' | 'win10' | 'other' | string
    boot_order?: { device: string; enabled: boolean }[]
    tablet_pointer: boolean
    hotplug?: string[]
    acpi: boolean
    kvm: boolean
    freeze_cpu?: boolean
    local_time_rtc?: boolean
    rtc_start_date?: string
    smbios: {
      uuid?: string
      manufacturer?: string
      product?: string
      version?: string
      serial?: string
      sku?: string
      family?: string
    }
    guest_agent: { enabled: boolean; run_trim?: boolean; freeze_on_snapshot: boolean }
    protection?: boolean
    stats_mode?: 'inherit' | 'enabled' | 'disabled' | string
    boot_splash?: 'puq-lockup' | 'puq-cube' | 'standard' | string
    boot_splash_timeout_ms?: number
  }
  permissions: {
    allowed_users?: string[]
    allowed_groups?: string[]
  }
  firewall: VMFirewallConfig
  snapshots?: VMSnapshotRecord[]
  created_at?: string
  updated_at?: string
}

export interface VMStatusView {
  config: VMConfig
  node_id?: string
  node_name?: string
  status: 'stopped' | 'starting' | 'running' | 'shutting_down' | 'paused' | 'suspended' | 'backing_up' | 'restoring' | 'cloning' | 'migrating' | 'deleting' | string
  power_state?: 'stopped' | 'starting' | 'running' | 'shutting_down' | 'paused' | 'suspended' | string
  active_lock?: string
  pid?: number
  host_cpu_percent: number
  host_mem_bytes: number
  host_mem_limit: number
  guest_ips?: string[]
  guest_agent_state: string
  disk_read_bytes_sec?: number
  disk_write_bytes_sec?: number
  disk_read_iops?: number
  disk_write_iops?: number
  net_rx_bytes_sec?: number
  net_tx_bytes_sec?: number
  disk_stats?: Record<string, { id: string; read_bytes_sec: number; write_bytes_sec: number; read_iops?: number; write_iops?: number }>
  nic_stats?: Record<string, { id: string; tap_name: string; connected: boolean; rx_bytes_sec: number; tx_bytes_sec: number }>
  uptime_sec?: number
  last_error?: string
  storage_broken?: boolean
  storage_read_only?: boolean
  storage_error?: string
}

export interface VMBackupRetention {
  keep_all?: boolean
  keep_last?: number
  keep_hourly?: number
  keep_daily?: number
  keep_weekly?: number
  keep_monthly?: number
  keep_yearly?: number
}

export interface VMDatastore {
  id: string
  node_id?: string
  node_name?: string
  name: string
  type: 'local_btrfs' | 'folder' | 'nfs' | 'pbs' | string
  scope: string
  storage_group?: string
  enabled?: boolean
  content_types?: string[]
  preallocation?: string
  is_default?: boolean
  volume_id?: string
  volume_name?: string
  path?: string
  nfs_server?: string
  nfs_export?: string
  nfs_version?: string
  nfs_active_version?: string
  pbs_server?: string
  pbs_datastore?: string
  pbs_namespace?: string
  pbs_auth_id?: string
  pbs_fingerprint?: string
  retention?: VMBackupRetention
  status: string
  mounted: boolean
  read_only?: boolean
  status_reason?: string
  total_bytes: number
  used_bytes: number
  free_bytes: number
  allocated_vdisks: number
  vm_count: number
  disk_count?: number
}

export interface VMBridge {
  name: string
  node_id?: string
  node_name?: string
  display_name: string
  type: 'external' | 'internal' | string
  slaves?: string[]
  vlan_filtering: boolean
  default_vlan?: number
  mtu?: number
  ipv4_mode?: string
  ipv4_address?: string
  state: string
  speed_mbps: number
  rx_bytes_sec: number
  tx_bytes_sec: number
  vm_count: number
  comment?: string
}

export interface VMImage {
  id: string
  name: string
  kind: 'iso' | 'disk' | string
  storage_id: string
  storage_name?: string
  rel_path: string
  full_path: string
  format?: string
  size_bytes: number
  used_by_vms?: string[]
  used_by?: { vm_uuid: string; vm_name: string }[]
  created_at: string
}

export interface VMSettings {
  reserved_host_memory_mb: number
  default_storage_id?: string
  default_bridge?: string
  default_boot_splash: string
  default_boot_splash_timeout_ms: number
  cpu_alert_percent?: number
  mem_alert_percent?: number
  stats_enabled?: boolean
  stats_retention_days?: number
  max_concurrent_migrations?: number
  max_concurrent_backups?: number
  next_vmid: number
}

export interface VMNodeSummary {
  node_id: string
  node_name: string
  online: boolean
  kvm_ready: boolean
  cpu_model?: string
  cpu_cores: number
  cpu_percent: number
  mem_total_mb: number
  mem_used_mb: number
  mem_avail_mb: number
  mem_percent: number
  running_vms: number
  total_vms: number
}

export interface VMMOverview {
  status: string
  message: string
  node_id?: string
  node_name?: string
  hostname: string
  kernel_version?: string
  qemu_version?: string
  uptime_sec?: number
  kvm_ready: boolean
  iommu_ready: boolean
  iommu_group_count: number
  host_count: number
  total_vms: number
  running_vms: number
  paused_vms?: number
  stopped_vms?: number
  allocated_vcpus?: number
  allocated_mem_mb?: number
  total_datastores: number
  healthy_stores: number
  vm_disk_rx_per_sec?: number
  vm_disk_tx_per_sec?: number
  vm_disk_read_iops?: number
  vm_disk_write_iops?: number
  vm_net_rx_per_sec?: number
  vm_net_tx_per_sec?: number
  host_cpu_model?: string
  host_cpu_cores: number
  host_cpu_percent: number
  host_mem_total_mb: number
  host_mem_used_mb: number
  host_mem_avail_mb: number
  host_mem_percent: number
  nodes?: VMNodeSummary[]
  host_lans?: { name: string; rx_bytes_sec: number; tx_bytes_sec: number }[]
}

export interface VMOperation {
  id: string
  node_id?: string
  node_name?: string
  kind: string
  title: string
  vm_uuid?: string
  vmid?: number
  vm_name?: string
  storage_id?: string
  target_type?: string
  target_id?: string
  target_storage_id?: string
  action: string
  status: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled' | string
  queue_position?: number
  phase?: string
  percent: number
  bytes_done?: number
  bytes_total?: number
  speed_bytes_sec?: number
  eta_seconds?: number
  can_cancel: boolean
  actor?: string
  result_summary?: string
  error?: string
  started_at: string
  finished_at?: string
  lines: string[]
}

export interface VMBackupRecord {
  id: string
  node_id?: string
  node_name?: string
  vm_uuid?: string
  vmid?: number
  vm_name: string
  vm_exists?: boolean
  storage_id?: string
  storage_name?: string
  storage_type?: string
  file_name: string
  file_path: string
  format?: string
  size_bytes: number
  mode: string
  protected: boolean
  notes?: string
  created_at: string
}

export interface VMDatastoreDiskItem {
  vm_uuid?: string
  vmid?: number
  vm_name?: string
  vm_status?: string
  disk_id?: string
  raw_disk_id?: string
  disk_uuid?: string
  is_unused?: boolean
  file_name: string
  file_path: string
  format: string
  provisioned_bytes: number
  actual_bytes: number
  orphan?: boolean
}

export interface VMDatastoreVMItem {
  vm_uuid: string
  vm_name: string
  vm_status: string
  disks_on_store: number
  total_disks: number
  total_disk_bytes: number
  bios?: string
  has_tpm?: boolean
}

export interface VMDatastoreContents {
  datastore: VMDatastore
  vms?: VMDatastoreVMItem[]
  disks: VMDatastoreDiskItem[]
  isos: VMImage[]
  backups: VMBackupRecord[]
}

export interface VMMetricPoint {
  ts: number
  cpu_avg: number
  cpu_max: number
  mem_used_avg: number
  mem_used_max: number
  mem_limit: number
  net_rx_avg: number
  net_rx_max: number
  net_tx_avg: number
  net_tx_max: number
  disk_read_avg: number
  disk_read_max: number
  disk_write_avg: number
  disk_write_max: number
  disk_read_iops_avg: number
  disk_read_iops_max: number
  disk_write_iops_avg: number
  disk_write_iops_max: number
}

export interface VMMetricsResponse {
  vm_uuid: string
  timeframe: 'hour' | 'day' | 'week' | 'month' | 'year' | string
  enabled: boolean
  global_enabled: boolean
  stats_mode: 'inherit' | 'enabled' | 'disabled' | string
  retention_days: number
  step_seconds: number
  points: VMMetricPoint[]
}

export interface VMBackupScheduleJob {
  id: string
  enabled: boolean
  node?: string
  storage_id: string
  schedule: string
  selection_mode: 'all' | 'include' | 'exclude' | string
  vm_uuids?: string[]
  vmids?: number[]
  mode: 'snapshot' | 'suspend' | 'stop' | string
  compress: 'zstd' | 'gzip' | 'none' | string
  comment?: string
  use_storage_default: boolean
  retention: VMBackupRetention
  note_template?: string
  bandwidth_limit_mbps?: number
  zstd_threads?: number
  repeat_missed?: boolean
  last_run_at?: string
  last_status?: string
  next_run_at?: string
  created_at: string
}

export function deduplicateVMName(desired: string, existingNames: string[]): string {
  const base = (desired || '').trim() || 'puq-vm'
  const taken = new Set(existingNames.map((n) => (n || '').trim().toLowerCase()).filter(Boolean))
  if (!taken.has(base.toLowerCase())) return base
  let root = base
  const m = base.match(/^(.*)-(\d+)$/)
  if (m && m[1]) {
    root = m[1]
  }
  for (let i = 1; ; i++) {
    const candidate = `${root}-${i}`
    if (!taken.has(candidate.toLowerCase())) return candidate
  }
}

export function parsePortableRef(refValue: string): { storage_id: string; rel_path: string } {
  const raw = (refValue || '').trim()
  if (!raw) return { storage_id: '', rel_path: '' }
  const colonIdx = raw.indexOf(':')
  if (colonIdx > 0 && !raw.startsWith('/')) {
    return {
      storage_id: raw.slice(0, colonIdx),
      rel_path: raw.slice(colonIdx + 1),
    }
  }
  return { storage_id: '', rel_path: raw }
}

export function formatNFSTypeLabel(ds: Pick<VMDatastore, 'type' | 'nfs_version' | 'nfs_active_version'>): string {
  if (ds.type !== 'nfs') return ds.type
  const active = (ds.nfs_active_version || '').trim()
  if (active) return `NFSv${active}`
  const cfg = (ds.nfs_version || '').trim()
  if (cfg && cfg !== 'auto') return `NFSv${cfg}`
  return 'NFS'
}

export function formatStorageName(
  datastores: Array<Pick<VMDatastore, 'id' | 'name'>>,
  id?: string,
  fallback = 'Default Storage',
): string {
  const trimmed = (id || '').trim()
  if (!trimmed) return fallback
  const found = datastores.find((d) => d.id === trimmed)
  return found?.name || trimmed
}

export interface VMPoolQuotas {
  max_vms?: number
  max_vcpu?: number
  max_ram_mb?: number
  max_storage_gb?: number
}

export interface VMPoolRBACBinding {
  principal: string
  is_group?: boolean
  role: 'viewer' | 'operator' | 'admin' | string
}

export interface VMPool {
  id: string
  name: string
  comment?: string
  color?: string
  vm_uuids?: string[]
  storage_ids?: string[]
  quotas: VMPoolQuotas
  backup_policy_id?: string
  rbac_bindings?: VMPoolRBACBinding[]
  created_at?: string
  updated_at?: string
}

export interface VMCloudInitSnippet {
  id: string
  name: string
  kind: 'user-data' | 'network-config' | 'meta-data' | string
  description?: string
  content: string
  built_in?: boolean
  updated_at?: string
}
