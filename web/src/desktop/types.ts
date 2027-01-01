export interface RuntimeState {
  stage: string
  locked: boolean
  authenticated: boolean
  username?: string
  uid?: number
  role?: string
  is_admin?: boolean
  groups?: string[]
  allowed_apps?: string[]
  effective_app_perms?: Record<string, string>
  disallow_password_change?: boolean
  must_change_password: boolean
  two_fa_setup_required?: boolean
  hostname: string
  node_id: string
  os_version: string
  boot_version: string
  min_boot_version?: string
  active_slot: string
  pending_slot: string
  pending_version?: string
  running_slot: string
  boot_attempts: number
  last_rollback_reason?: string
  swap_active: boolean
  md0_ro: boolean
  startup_initializing?: boolean
  startup_phase?: string
}

export interface NetRate {
  name: string
  rx_bytes_sec: number
  tx_bytes_sec: number
  virtual?: boolean
}

export interface SystemStorageStats {
  md0_total_bytes: number
  md0_used_bytes: number
  md0_free_bytes: number
  slot_a_bytes: number
  slot_b_bytes: number
  config_bytes: number
  vault_bytes: number
  md0_sync_status?: string
  swap_total_bytes: number
  swap_used_bytes: number
  swap_free_bytes: number
  swap_active: boolean
  md1_sync_status?: string
}

export interface DiskIORate {
  name: string
  read_bytes_sec: number
  write_bytes_sec: number
  read_iops: number
  write_iops: number
  util_percent: number
  mapper_name?: string
  volume_id?: string
}

export interface ProcessInfo {
  pid: number
  name: string
  command?: string
  user: string
  status: string
  cpu_time_sec: number
  rss_bytes: number
  protected: boolean
  group?: string
  group_label?: string
}

export interface SpeedLimitRule {
  id: string
  target: string
  protocol: string
  upload_mbps: number
  download_mbps: number
  enabled: boolean
}

export interface PerformanceAlarmRule {
  id: string
  metric: string
  threshold_pct: number
  enabled: boolean
}

export interface MonitorSettings {
  usage_history_enabled: boolean
  history_minutes: number
  rate_unit: 'auto' | 'kbps' | 'mbps' | string
  poll_interval_sec: number
  speed_limits: SpeedLimitRule[]
  alarms: PerformanceAlarmRule[]
}

export interface NFSOperationRate {
  name: string
  calls_sec: number
  percent: number
}

export interface NFSExport {
  path: string
  clients: string
  enabled: boolean
}

export interface NFSMonitoring {
  available: boolean
  enabled: boolean
  running: boolean
  rpc_calls_sec: number
  read_bytes_sec: number
  write_bytes_sec: number
  read_ops_sec: number
  write_ops_sec: number
  threads_total: number
  threads_busy: number
  operations: NFSOperationRate[]
  exports: NFSExport[]
}

export interface TelemetrySnapshot {
  timestamp: string
  uptime_seconds: number
  load_avg: [number, number, number]
  cpu_percent: number
  mem_total_mib: number
  mem_used_mib: number
  mem_available_mib: number
  mem_cached_mib?: number
  mem_buffers_mib?: number
  mem_reserved_mib?: number
  mem_free_mib?: number
  mem_percent: number
  swap_total_mib: number
  swap_used_mib: number
  swap_percent: number
  net_rx_bytes_sec: number
  net_tx_bytes_sec: number
  net_rates: NetRate[]
  disk_rates?: DiskIORate[]
  gpus?: GPUTelemetry[]
  system_storage?: SystemStorageStats
  nfs?: NFSMonitoring
}

export interface SessionSummary {
  id: string
  username: string
  client_ip: string
  protocol: string
  connected_at: string
  is_current: boolean
}

export interface DiskInfo {
  name: string
  dev_path: string
  disk_uuid?: string
  by_path: string
  path_label: string
  size_bytes: number
  media_type: string
  bus_type?: 'NVMe' | 'SATA' | 'SAS' | 'USB' | 'VirtIO' | string
  rotational: boolean
  read_only: boolean
  is_boot_usb: boolean
  model: string
  vendor: string
  firmware: string
  serial: string
  logical_block_size: number
  physical_block_size: number
  four_k_native: boolean
  temp_celsius: number
}

export interface NICDetail {
  name: string
  mac: string
  state: string
  ipv4: string[]
  ipv6?: string[]
  subnet_mask?: string
  duplex?: string
  method?: string
  mtu: number
  speed_mbps: number
}

export interface RouteEntry {
  interface: string
  destination: string
  gateway: string
  netmask: string
  flags: string
  metric: number
}

export interface MDArrayInfo {
  name: string
  state: string
  raid_level: string
  blocks: number
  sync_status: string
  members: string[]
}

export interface USBDeviceInfo {
  bus_path: string
  vendor_id: string
  product_id: string
  manufacturer?: string
  product: string
}

export interface ServicePortInfo {
  name: string
  category?: string
  protocol: string
  port: number
  enabled: boolean
  firewall_status?: string
}

export interface SystemInfo {
  cpu_model: string
  cpu_clock_mhz?: number
  cpu_cores: number
  kernel_release: string
  arch: string
  uptime_seconds: number
  total_ram_bytes?: number
  total_ram_mib: number
  boot_version: string
  serial_number?: string
  hardware_vendor?: string
  hardware_model?: string
  board_vendor?: string
  board_name?: string
  bios_version?: string
  thermal_status?: string
  cpu_temp_c?: number
  fan_speed_mode?: string
  usb_devices?: USBDeviceInfo[]
  default_gateway?: string
  dns_servers?: string[]
  workgroup?: string
  ntp_server?: string
  timezone?: string
  system_time?: string
  interfaces: NICDetail[]
  routes: RouteEntry[]
  disks: DiskInfo[]
  arrays: MDArrayInfo[]
  services: ServicePortInfo[]
}

export type AppId =
  | 'control-panel'
  | 'storage-manager'
  | 'resource-monitor'
  | 'file-manager'
  | 'app-center'
  | 'container-manager'
  | 'virtual-machine-manager'
  | 'log-center'
  | 'personal'
  | 'notifications'
  | 'file-tasks'
  | 'docker-tasks'
  | 'vm-tasks'
  | 'system-tasks'
  | 'about'
  | 'web-shell'

export interface CMTaskLayerProgress {
  id: string
  status: string
  detail?: string
  percent: number
}

export interface CMTaskItem {
  id: string
  kind:
    | 'compose'
    | 'vdisk_create'
    | 'vdisk_move'
    | 'vdisk_resize'
    | 'vdisk_trim'
    | 'vdisk_import'
    | 'image_pull'
    | 'image_prune'
    | 'image_import'
    | 'container'
    | string
  title: string
  project_id?: string
  project_name?: string
  action: string
  target?: string
  source_path?: string
  dest_path?: string
  status: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled'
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
  started_at: string
  finished_at?: string
  error?: string
  layers?: CMTaskLayerProgress[]
  lines?: string[]
}

export interface ClientImageImportItem {
  id: string
  name: string
  sizeBytes: number
  loadedBytes: number
  percent: number
  speedBytesSec: number
  etaSeconds: number
  status: 'uploading' | 'completed' | 'failed' | 'cancelled'
  error?: string
  xhr?: XMLHttpRequest
}

export interface DesktopAppDef {
  id: AppId
  title: string
  subtitle: string
  accent: string
  defaultWidth: number
  defaultHeight: number
  inMainMenu?: boolean
  minWidth?: number
  minHeight?: number
  maximizable?: boolean
  resizable?: boolean
  defaultPosition?: 'cascade' | 'top-right' | 'center'
}

export interface WindowState {
  id: string
  appId: AppId
  title: string
  x: number
  y: number
  w: number
  h: number
  zIndex: number
  minimized: boolean
  maximized: boolean
  section?: string
  minWidth?: number
  minHeight?: number
  maximizable?: boolean
  resizable?: boolean
}

export interface SearchTarget {
  label: string
  category: string
  appId: AppId
  section?: string
}

export interface LayerPlan {
  index: number
  md_level: string
  slice_bytes: number
  disks: string[]
  usable_bytes: number
}

export interface PoolPlan {
  raid_type: string
  disk_count: number
  layers: LayerPlan[]
  total_raw_bytes: number
  total_usable_bytes: number
  drbd_reserve_bytes: number
  max_volume_bytes: number
  unallocated_bytes: number
  notes: string
}

export interface MDLayerRecord {
  index: number
  md_dev: string
  uuid: string
  md_level: string
  slice_bytes: number
  partitions: string[]
}

export interface PoolJobStatus {
  operation: string
  label: string
  percent: number
  eta_text?: string
  speed?: string
  speed_kbps?: number
  step?: number
  total_steps?: number
  busy: boolean
}

export interface PoolView {
  id: string
  name: string
  description?: string
  raid_type: string
  stripe_cache_size?: 'default' | 'smaller' | string
  allow_discards?: boolean
  disks: string[]
  vg_name: string
  layers: MDLayerRecord[]
  total_usable_bytes: number
  drbd_reserve_bytes: number
  created_at: string
  last_scrub_at?: string
  last_scrub_result?: string
  scrub_recommended?: boolean
  unclean_cache_discard_at?: string
  vg_total_bytes: number
  vg_free_bytes: number
  state: string
  health_status: 'healthy' | 'syncing' | 'degraded' | 'crashed' | string
  health_summary: string
  insufficient_drives: number
  unassigned_missing_drives?: number
  degraded_drives?: string[]
  rebuilding_drives?: string[]
  remaining_tolerance: number
  can_repair: boolean
  min_repair_disk_bytes?: number
  required_spare_bytes?: number
  missing_drive_slots?: number
  disconnected_disks?: string[]
  active_job?: PoolJobStatus | null
  allowed_raid_targets?: string[]
  expandable_bytes?: number
  can_expand_capacity?: boolean
}

export interface WipeJob {
  id: string
  disk_name: string
  dev_path: string
  model?: string
  serial?: string
  size_bytes: number
  method: 'zero' | 'one' | 'random' | 'dod_5220_22_m' | string
  verify: boolean
  status: 'running' | 'completed' | 'cancelled' | 'failed' | string
  pass_index: number
  pass_total: number
  pass_label: string
  pass_percent: number
  overall_percent: number
  bytes_written: number
  speed_mbps: number
  eta_sec: number
  verified: boolean
  started_at: string
  finished_at?: string
  error?: string
}

export interface DiskWriteCacheStatus {
  device: string
  dev_path: string
  disk_uuid?: string
  bus_type: string
  supported: boolean
  enabled: boolean
  persisted?: boolean
  tool?: string
  message: string
}

export interface VolumeOperationRecord {
  op: string
  status: 'running' | 'completed' | 'failed' | 'cancelled' | string
  started_at?: string
  finished_at?: string
  duration_sec?: number
  summary?: string
  details?: string
  error?: string
}

export interface VolumeView {
  id: string
  pool_id: string
  name: string
  description?: string
  atime_mode?: 'noatime' | 'relatime' | 'strictatime' | string
  commit_interval_sec?: number
  low_capacity_threshold_pct: number
  low_capacity_warning: boolean
  lv_name: string
  lv_path: string
  mapper_name: string
  mount_path: string
  size_bytes: number
  fs_type: string
  encryption: string
  created_at: string
  last_scrub_at?: string
  last_scrub_result?: string
  scrub_recommended?: boolean
  unclean_cache_discard_at?: string
  mounted: boolean
  read_only?: boolean
  total_bytes: number
  used_bytes: number
  free_bytes: number
  state: string
  pool_health_status?: 'healthy' | 'syncing' | 'degraded' | 'crashed' | string
  expanding?: boolean
  active_job?: PoolJobStatus | null
  scrub_state: string
  scrub_note?: string
  defrag_state: string
  defrag_note?: string
  balance_state?: string
  balance_note?: string
  dedup_state?: string
  dedup_note?: string
  dedup_saved_bytes?: number
  last_dedup_at?: string
  last_operations?: Record<string, VolumeOperationRecord>
}

export interface VolumeDedupReport {
  volume_id: string
  volume_name: string
  state: 'idle' | 'running' | 'completed' | 'cancelled' | 'failed' | string
  phase?: string
  percent: number
  current_file?: string
  files_total: number
  files_scanned: number
  bytes_total: number
  bytes_scanned: number
  duplicate_extents: number
  bytes_saved: number
  already_shared_bytes: number
  cumulative_saved_bytes: number
  started_at?: string
  finished_at?: string
  duration_ms?: number
  note?: string
  error?: string
}

export interface StorageDiskView extends DiskInfo {
  bay_number: number
  status: string
  allocation_role: string
  pool_id?: string
  pool_name?: string
  free_data_bytes: number
  in_system_raid: boolean
  usb_mode?: 'external' | 'internal' | ''
  active_job?: PoolJobStatus
}

export interface BenchmarkMetrics {
  iops?: number
  throughput_mbps?: number
  latency_ms?: number
}

export interface BenchmarkRunResult {
  test_type: 'read' | 'write' | 'rw' | string
  started_at: string
  duration_ms: number
  read?: BenchmarkMetrics
  write?: BenchmarkMetrics
  error?: string
}

export interface DriveBenchmarkRecord {
  disk_key: string
  device: string
  model?: string
  serial?: string
  by_path?: string
  size_gib: number
  run_at: string
  results: BenchmarkRunResult[]
  previous_run_at?: string
  previous_results?: BenchmarkRunResult[]
}

export interface DriveBenchmarkJob {
  id: string
  disk_key: string
  disk_name: string
  device: string
  size_gib: number
  status: 'queued' | 'running' | 'completed' | 'failed' | string
  current_test?: string
  completed_tests: number
  total_tests: number
  queue_position?: number
  started_at?: string
  finished_at?: string
  error?: string
  results?: BenchmarkRunResult[]
}

export interface DriveBenchmarkState {
  disk_key: string
  disk_name: string
  device: string
  size_bytes: number
  free_bytes: number
  job?: DriveBenchmarkJob | null
  record?: DriveBenchmarkRecord | null
  queue_position?: number
}

export interface VolumeBenchmarkRecord {
  volume_id: string
  volume_name: string
  pool_id: string
  mount_path: string
  fs_type: string
  encryption: string
  has_ssd_cache: boolean
  cache_mode?: string
  size_gib: number
  run_at: string
  results: BenchmarkRunResult[]
  previous_run_at?: string
  previous_results?: BenchmarkRunResult[]
}

export interface VolumeBenchmarkJob {
  id: string
  volume_id: string
  volume_name: string
  mount_path: string
  size_gib: number
  status: 'queued' | 'running' | 'completed' | 'failed' | string
  current_test?: string
  completed_tests: number
  total_tests: number
  queue_position?: number
  started_at?: string
  finished_at?: string
  error?: string
  results?: BenchmarkRunResult[]
}

export interface VolumeBenchmarkState {
  volume_id: string
  volume_name: string
  pool_id: string
  mount_path: string
  fs_type: string
  encryption: string
  mounted: boolean
  health_status: string
  has_ssd_cache: boolean
  cache_mode?: string
  total_bytes: number
  free_bytes: number
  blocked_reason?: string
  queue_position?: number
  job?: VolumeBenchmarkJob | null
  record?: VolumeBenchmarkRecord | null
}

export interface SSDCacheRecord {
  expected_disks?: number
  id: string
  pool_id: string
  volume_id: string
  vg_name: string
  origin_lv: string
  cachevol_name: string
  mode: 'readonly' | 'readwrite' | string
  raid_type: string
  disks: string[]
  partitions: string[]
  size_bytes: number
  chunk_size_bytes?: number
  created_at: string
}

export interface SSDCacheStatus extends SSDCacheRecord {
  status: string
  hit_rate: number
  dirty_blocks?: number
  used_blocks?: number
  total_blocks?: number
  missing_slots?: number
  required_spare_bytes?: number
  supports_hot_spare?: boolean
  state?: string
  active_job?: PoolJobStatus
  message?: string
}

export interface SSDCacheAdvisor {
  volume_id: string
  volume_name: string
  available_bytes: number
  recommended_bytes: number
  recommended_mode: string
  recommended_raid?: string
  expected_hit_rate_pct?: number
  confidence?: string
  sample_hours?: number
  status?: string
  message: string
}

export interface CacheAdvisorDailyPoint {
  date: string
  read_bytes: number
  write_bytes: number
  read_ios: number
  write_ios: number
}

export interface CacheAdvisorReport {
  analyzed_at: string
  volume_id: string
  volume_name: string
  window_days: number
  status: 'no_details' | 'collecting' | 'ready' | string
  confidence: 'none' | 'low' | 'medium' | 'high' | string
  sample_hours: number
  total_read_bytes: number
  total_write_bytes: number
  hot_working_set_bytes: number
  available_bytes: number
  free_ssd_count: number
  recommended_bytes: number
  recommended_mode: string
  recommended_raid: string
  expected_hit_rate_pct: number
  message: string
  daily_series?: CacheAdvisorDailyPoint[]
}

export interface CacheAdvisorStatus {
  volume_id: string
  volume_name: string
  collecting: boolean
  window_days: number
  sample_hours: number
  first_sample_at?: string
  last_sample_at?: string
  status: 'no_details' | 'collecting' | 'ready' | string
  has_results: boolean
  last_analyzed_at?: string
  latest_report?: CacheAdvisorReport
  history?: CacheAdvisorReport[]
}

export interface ScrubSchedule {
  enabled: boolean
  frequency: string
  next_run: string
  target_pools: string[]
  use_time_grid?: boolean
  time_grid?: boolean[][]
}

export interface MaintenanceSchedule {
  enabled: boolean
  frequency: string
  next_run: string
  target_volumes?: string[]
  use_time_grid?: boolean
  time_grid?: boolean[][]
}

export interface StorageSettings {
  scrub_schedule: ScrubSchedule
  space_reclamation_enabled?: boolean
  space_reclamation_time_grid?: boolean[][]
  defrag_schedule?: MaintenanceSchedule
  balance_schedule?: MaintenanceSchedule
  resync_mode: string
  speed_limit_min_kb: number
  speed_limit_max_kb: number
  fast_repair_enabled?: boolean
  auto_repair_enabled?: boolean
  hot_spare_auto_replace_pools?: boolean
  hot_spare_auto_replace_caches?: boolean
  hot_spare_auto_replace_degraded?: boolean
  hot_spare_allow_global?: boolean
}

export interface HotSpareRecord {
  disk_dev: string
  disk_id?: string
  pool_id?: string
  pool_ids?: string[]
  cache_ids?: string[]
  created_at: string
}

export interface HotSpareView {
  disk_dev: string
  disk_id?: string
  disk_name: string
  model?: string
  serial?: string
  media_type?: string
  bus_type?: string
  size_bytes: number
  available_bytes: number
  status: string
  pool_ids?: string[]
  pool_names?: string[]
  cache_ids?: string[]
  cache_labels?: string[]
  created_at: string
}

export interface VolumeUsageCategory {
  name: string
  label: string
  bytes: number
  subvolume?: string
}

export interface VolumeUsageInfo {
  volume_id: string
  device_size_bytes: number
  allocated_bytes: number
  unallocated_bytes: number
  data_used_bytes: number
  metadata_used_bytes: number
  system_used_bytes: number
  free_estimated_bytes: number
  subvolumes: string[]
  top_level_subvolumes?: string[]
  snapshot_count?: number
  categories?: VolumeUsageCategory[]
  raw_output: string
}

export interface ForeignVolume {
  device: string
  uuid: string
  label: string
  mounted: boolean
  mount_path?: string
}

export interface SMARTInfo {
  device: string
  supported: boolean
  healthy: boolean
  model: string
  serial: string
  temp_celsius: number
  power_on_hours: number
  message: string
  attributes: Array<{ id: number; name: string; raw: string }>
}

export interface ExternalPartition {
  part_dev: string
  name: string
  fs_type: string
  label?: string
  uuid?: string
  is_luks?: boolean
  mounted: boolean
  mount_path?: string
  total_bytes?: number
  used_bytes?: number
  free_bytes?: number
}

export interface ExternalDriveView {
  dev_path: string
  name: string
  by_path: string
  model: string
  vendor: string
  size_bytes: number
  media_type: string
  mounted: boolean
  partitions: ExternalPartition[]
}

export interface PowerBlockerTask {
  scope: string
  target: string
  operation: string
  label: string
  percent: number
  severity: 'critical' | 'warning'
}

export interface PowerPreflight {
  can_power_action: boolean
  critical_tasks: PowerBlockerTask[]
  warning_tasks: PowerBlockerTask[]
}

export interface SystemLocationWarning {
  role: string
  label: string
  subvolume: string
  severity: 'warning' | 'critical' | string
  status: 'unassigned' | 'locked' | 'missing' | 'degraded' | string
  volume_id?: string
  volume_name?: string
  message: string
}

export interface StorageOverview {
  state: string
  health_status: 'healthy' | 'syncing' | 'warning' | 'degraded' | 'crashed' | string
  health_summary: string
  pools: PoolView[]
  volumes: VolumeView[]
  disks: StorageDiskView[]
  arrays: MDArrayInfo[]
  foreign_volumes: ForeignVolume[]
  external_drives?: ExternalDriveView[]
  unsynced_system_disks: string[]
  hot_spares: HotSpareRecord[]
  hot_spare_views?: HotSpareView[]
  ssd_caches?: SSDCacheStatus[]
  settings: StorageSettings
  system_storage?: SystemStorageStats
  system_sync_job?: PoolJobStatus | null
  location_warnings?: SystemLocationWarning[]
  initializing?: boolean
  init_phase?: string
  degraded?: boolean
  stale?: boolean
  stale_warning?: string
  collected_at?: string
  snapshot_age_ms?: number
  lvm_locked?: boolean
  lvm_operation?: string
  collector_last_error?: string
}

export interface DesktopShortcut {
  app_id: string
  col: number
  row: number
}

export interface PersonalEmailAccount {
  id: string
  email: string
  sender_name?: string
  provider?: string
  smtp_host?: string
  smtp_port?: number
  use_tls?: boolean
}

export type WidgetKey = 'users' | 'storage' | 'health' | 'resources' | 'thermal'

export interface UserPreferences {
  theme: 'light' | 'dark'
  desktop_shortcuts: DesktopShortcut[]
  enabled_widgets: Record<string, boolean>
  widget_order?: string[]
  show_widgets: boolean
  display_language?: 'system' | 'en' | string
  date_format?: string
  time_format?: string
  main_menu_style?: 'fullscreen' | 'compact' | string
  desktop_icon_size?: 'normal' | 'small' | string
  icon_text_color?: string
  custom_background?: boolean
  background_preset?: string
  background_fit?: string
  background_image_data?: string
  email_accounts?: PersonalEmailAccount[]
  resume_previous_session?: boolean
  taskbar_instant_preview?: boolean
  desktop_keyboard_shortcuts?: boolean
  disable_accessibility?: boolean
  browser_notifications?: boolean
  app_open_modes?: Record<string, 'window' | 'new_tab'>
}

export interface LoginHistoryEntry {
  timestamp: string
  username: string
  client_ip: string
  protocol: string
  success: boolean
  detail?: string
}

export interface PersonalProfileResponse {
  profile: {
    uid: number
    username: string
    description?: string
    email?: string
    role: string
    is_admin: boolean
    groups: string[]
    password_changed_at?: string
    disallow_password_change: boolean
    two_fa_enabled: boolean
  }
  preferences: UserPreferences
  active_sessions: SessionSummary[]
  login_history: LoginHistoryEntry[]
  system_regional: {
    language: string
    date_format: string
    time_format: string
    timezone: string
  }
}

export interface PersonalQuotaRow {
  volume_id: string
  volume_name: string
  share_id?: string
  share_name: string
  kind: 'shared_folder' | 'user_home' | 'volume' | string
  permission?: string
  folder_quota_bytes: number
  folder_used_bytes: number
  user_quota_bytes: number
  user_used_bytes: number
}

export interface NotificationItem {
  id: string
  category: string
  group_key: string
  event_key?: string
  severity: 'info' | 'warning' | 'error'
  title: string
  message: string
  details?: string
  metadata?: Record<string, string>
  action_app?: AppId | ''
  action_section?: string
  created_at: string
  read: boolean
}

export interface NotificationEventCatalogItem {
  key: string
  category: string
  title: string
  default_level: 'info' | 'warning' | 'critical'
  default_template: string
}

export interface NotificationEventOverride {
  level: 'info' | 'warning' | 'critical' | 'disabled'
  message_template?: string
}

export interface NotificationRule {
  id: string
  name: string
  is_default: boolean
  levels: Array<'info' | 'warning' | 'critical'>
  event_keys?: string[]
}

export interface EmailRecipientProfile {
  id: string
  email: string
  rule_id: string
  enabled: boolean
}

export interface NotificationEmailSettings {
  sender_enabled: boolean
  smtp_server: string
  smtp_port: number
  encryption: 'none' | 'starttls' | 'ssl_tls'
  auth_enabled: boolean
  username: string
  password?: string
  password_set?: boolean
  sender_email: string
  sender_name: string
  recipients: EmailRecipientProfile[]
  subject_prefix: string
  send_welcome_email: boolean
}

export interface NotificationWebhookConfig {
  id: string
  name: string
  url: string
  method: 'POST' | 'PUT'
  content_type: string
  headers?: Record<string, string>
  secret?: string
  secret_set?: boolean
  payload_template: string
  rule_id: string
  enabled: boolean
}

export interface NotificationSettings {
  rules: NotificationRule[]
  event_overrides: Record<string, NotificationEventOverride>
  variables: Record<string, string>
  email: NotificationEmailSettings
  webhooks: NotificationWebhookConfig[]
}

export interface NotificationSettingsResponse {
  settings: NotificationSettings
  event_catalog: NotificationEventCatalogItem[]
}

export interface StorageLocationRoleView {
  role: 'user_home' | 'system_apps' | 'default_apps' | string
  label: string
  description: string
  subvolume: string
  volume_id?: string
  volume_name?: string
  mount_path?: string
  full_path?: string
  used_bytes: number
  free_bytes: number
  status: 'configured' | 'unassigned' | 'degraded' | 'locked' | 'migrating' | 'missing' | string
  user_home_enabled?: boolean
}

export interface StorageLocationVolumeView {
  volume_id: string
  name: string
  pool_id: string
  pool_name: string
  mount_path: string
  fs_type: string
  encryption: string
  mounted: boolean
  health_status: string
  has_ssd_cache: boolean
  cache_mode?: string
  total_bytes: number
  used_bytes: number
  free_bytes: number
  assigned_roles?: string[]
  eligible: boolean
  ineligible_reason?: string
}

export interface LocationMigrationJob {
  id: string
  role: string
  role_label: string
  subvolume: string
  source_volume_id: string
  source_volume_name: string
  source_path: string
  target_volume_id: string
  target_volume_name: string
  target_path: string
  phase: 'preparing' | 'copying' | 'verifying' | 'switching' | 'cleanup' | 'completed' | 'failed' | 'cancelled' | string
  status: 'running' | 'completed' | 'failed' | 'cancelled' | string
  percent: number
  bytes_copied: number
  total_bytes: number
  files_copied: number
  total_files: number
  speed_bytes_per_sec: number
  eta_seconds: number
  started_at: string
  finished_at?: string
  duration_ms?: number
  error?: string
  cleanup_warning?: string
  can_cancel: boolean
  logs?: string[]
}

export interface LocationMigrationRecord {
  id: string
  role: string
  role_label: string
  source_volume_id: string
  source_volume_name: string
  target_volume_id: string
  target_volume_name: string
  status: string
  bytes_transferred: number
  started_at: string
  finished_at: string
  duration_ms: number
  error?: string
  cleanup_warning?: string
}

export interface StorageLocationsOverview {
  roles: StorageLocationRoleView[]
  volumes: StorageLocationVolumeView[]
  user_home_enabled: boolean
  active_migration?: LocationMigrationJob | null
  history: LocationMigrationRecord[]
}

export interface QuotaSpec {
  value: number
  unit: 'MB' | 'GB' | 'TB' | string
  bytes: number
}

export interface SpeedLimitSpec {
  mode: 'group' | 'cap' | 'advanced' | string
  upload_mbps: number
  download_mbps: number
}

export interface EffectiveQuota {
  user_bytes: number
  group_bytes: number
  effective_bytes: number
}

export interface IdentityUserView {
  uid: number
  username: string
  description?: string
  email?: string
  role: 'admin' | 'user' | string
  password_changed_at?: string
  must_change_password: boolean
  disallow_password_change: boolean
  deactivated: boolean
  deactivate_after?: string
  status: 'Normal' | 'Deactivated' | string
  two_fa_enabled: boolean
  is_system?: boolean
  groups: string[]
  folder_perms: Record<string, string>
  effective_folder_perms: Record<string, string>
  quotas: Record<string, QuotaSpec>
  effective_quotas: Record<string, EffectiveQuota>
  app_perms: Record<string, string>
  effective_app_perms: Record<string, string>
  speed_limits: Record<string, SpeedLimitSpec>
  effective_speed_limits: Record<string, SpeedLimitSpec>
  created_at?: string
}

export interface IdentityGroup {
  gid: number
  name: string
  description?: string
  is_system?: boolean
  members: string[]
  folder_perms?: Record<string, string>
  quotas?: Record<string, QuotaSpec>
  app_perms?: Record<string, string>
  speed_limits?: Record<string, SpeedLimitSpec>
  created_at?: string
}

export interface AuthPolicy {
  password_settings: {
    allow_non_admin_email_reset: boolean
    force_change_after_admin_reset: boolean
    apply_strength_rules: boolean
    exclude_name_and_description: boolean
    require_mixed_case: boolean
    require_numeric: boolean
    require_special_char: boolean
    exclude_common_passwords: boolean
    min_length: number
    enable_password_history: boolean
    password_history_count: number
  }
  password_expiration: {
    enabled: boolean
    max_valid_days: number
    enable_min_valid_days: boolean
    min_valid_days: number
    enable_prompt_days: boolean
    prompt_days_before: number
    allow_change_after_expiry: boolean
    send_expiry_emails: boolean
    send_at_hour: number
    send_at_minute: number
    days_before_notify: number
  }
}

export interface NFSRule {
  host: string
  privilege: 'rw' | 'ro' | string
  squash: 'no_mapping' | 'root_to_admin' | 'root_to_guest' | 'all_to_admin' | 'all_to_guest' | string
  security: 'sys' | string
  async: boolean
  non_privileged_port: boolean
  cross_mount: boolean
}

export interface SharedFolderView {
  id: string
  name: string
  description?: string
  volume_id: string
  subvolume_path: string
  hide_in_network_places: boolean
  hide_unreadable: boolean
  recycle_bin_enabled: boolean
  recycle_bin_admin_only: boolean
  checksum_enabled: boolean
  compression: 'zstd' | 'lzo' | 'none' | string
  quota_value?: number
  quota_unit?: 'MB' | 'GB' | 'TB' | string
  quota_bytes?: number
  nfs_rules?: NFSRule[]
  created_at: string
  volume_name: string
  mount_path: string
  nfs_export_path?: string
  size_bytes: number
  recycle_size_bytes: number
  status: 'healthy' | 'locked' | 'degraded' | 'missing' | string
  user_usage?: Record<string, number>
}

export interface FileRoot {
  id: string
  name: string
  kind: 'shared_folder' | 'user_home' | 'homes_root' | 'remote' | 'external' | 'volume_root' | string
  virtual_path: string
  real_path: string
  permission: 'read_write' | 'read_only' | string
  recycle_bin_enabled: boolean
  folder_id?: string
  volume_id?: string
  used_bytes?: number
  quota_bytes?: number
  free_bytes?: number
  volume_free_bytes?: number
  quota_source?: string
}

export interface FileEntry {
  name: string
  path: string
  is_dir: boolean
  size_bytes: number
  file_type: string
  modified_at: string
  created_at: string
  accessed_at: string
  mode: string
  owner: string
  group: string
  is_archive?: boolean
  is_system?: boolean
}

export interface FileProperties {
  name: string
  path: string
  location: string
  is_dir: boolean
  size_bytes: number
  file_count: number
  folder_count: number
  modified_at: string
  created_at: string
  accessed_at: string
  owner: string
  group: string
  mode: string
  permission: string
  access_link: string
  quota_used_bytes?: number
  quota_bytes?: number
  quota_free_bytes?: number
  volume_free_bytes?: number
  quota_source?: string
}

export interface FileConflictItem {
  name: string
  source_path: string
  dest_path: string
  is_dir: boolean
  source_size: number
  dest_size: number
  source_modified_at: string
  dest_modified_at: string
  proposed_keep_both: string
}

export interface FileTask {
  id: string
  kind: 'copy' | 'move' | 'compress' | 'extract' | 'delete' | string
  username: string
  title: string
  sources: string[]
  destination?: string
  archive_format?: 'zip' | 'tar.gz' | string
  archive_name?: string
  conflict_policy?: 'overwrite' | 'skip' | 'keep_both' | string
  status: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled' | string
  percent: number
  bytes_done: number
  bytes_total: number
  files_done: number
  files_total: number
  speed_bytes_sec: number
  eta_seconds: number
  current_item?: string
  error?: string
  started_at: string
  finished_at?: string
  can_cancel: boolean
}

export interface ClientUploadItem {
  id: string
  name: string
  dest: string
  relativePath?: string
  sizeBytes: number
  loadedBytes: number
  percent: number
  speedBytesSec: number
  etaSeconds: number
  status: 'queued' | 'uploading' | 'completed' | 'failed' | 'cancelled'
  error?: string
  xhr?: XMLHttpRequest
}

export interface ClientDownloadItem {
  id: string
  name: string
  paths: string[]
  status: 'downloading' | 'completed' | 'failed'
  sizeBytes: number
  loadedBytes: number
  startedAt: string
  error?: string
}

export interface SyslogConfig {
  enabled: boolean
  protocol: 'udp' | 'tcp' | string
  host: string
  port: number
  format: 'rfc5424' | 'bsd' | string
  min_level: 'ERROR' | 'WARN' | 'INFO' | 'DEBUG' | string
}

export interface LogCategoryToggles {
  services: boolean
  system: boolean
  storage?: boolean
  audit: boolean
  apps: boolean
  docker: boolean
  vms?: boolean
}

export interface LogSettings {
  max_total_mb: number
  max_file_size_mb: number
  max_retention_days: number
  max_archives?: number
  compress_rotated: boolean
  min_level: 'ERROR' | 'WARN' | 'INFO' | 'DEBUG' | string
  docker_min_level?: 'ERROR' | 'WARN' | 'INFO' | 'DEBUG' | string
  vms_min_level?: 'ERROR' | 'WARN' | 'INFO' | 'DEBUG' | string
  rate_limit_per_min?: number
  muted_sources?: string[]
  categories: LogCategoryToggles
  syslog: SyslogConfig
}

export interface LogFileInfo {
  name: string
  category: string
  source: string
  rel_path: string
  size_bytes: number
  modified_at: string
  compressed: boolean
}

export interface LogCategoryStats {
  category: string
  label: string
  file_count: number
  size_bytes: number
}

export interface LogSourceMeta {
  source: string
  category: string
  group: string
  label?: string
}

export interface LogOverview {
  configured: boolean
  storage_status?: 'ready' | 'disabled' | 'offline' | string
  storage_warning?: string
  volume_id?: string
  volume_name?: string
  storage_path: string
  fallback_active: boolean
  used_bytes: number
  max_total_bytes: number
  file_count: number
  rotated_count: number
  categories: LogCategoryStats[]
  files: LogFileInfo[]
  settings: LogSettings
  last_sync_at?: string
}

export interface LogCenterEntry {
  timestamp: string
  level: string
  category: string
  source: string
  message: string
  file: string
}

export interface LogRotateResult {
  rotated_count: number
  pruned_count: number
  freed_bytes: number
  used_bytes: number
}

export interface RegionalOptions {
  date_format: 'MM/dd/YYYY' | 'DD/MM/YYYY' | 'YYYY-MM-DD' | string
  time_format: '24h' | '12h' | string
  timezone: string
  time_mode: 'ntp' | 'manual' | string
  ntp_server: string
  display_language: string
  notification_language: string
  codepage: string
  ntp_service_enabled: boolean
}

export interface RegionalStatus {
  options: RegionalOptions
  current_time_iso: string
  current_time_formatted: string
  current_date_input: string
  current_hour: number
  current_minute: number
  current_second: number
  ntp_status: 'normal' | 'error' | 'disabled' | string
  ntp_last_sync_at?: string
  ntp_last_error?: string
  ntp_offset_ms?: number
  ntp_service_running: boolean
}

export interface SMBConfig {
  enabled: boolean
  workgroup: string
  disallow_previous_versions: boolean
  hide_unreadable: boolean
  transfer_log_enabled: boolean
  ws_discovery_enabled: boolean
  min_protocol: 'SMB2' | 'SMB2_10' | 'SMB3' | string
  max_protocol: 'SMB2' | 'SMB3' | string
  transport_encryption: 'auto' | 'desired' | 'required' | 'off' | string
  server_signing: 'default' | 'desired' | 'required' | 'disabled' | string
  opportunistic_locking: boolean
  enable_smb2_leases: boolean
  enable_durable_handles: boolean
  enable_acl_xattr?: boolean
  enable_ntlmv1: boolean
  enable_macos_fruit?: boolean
  disable_btrfs_fast_clone?: boolean
}

export interface NFSConfig {
  enabled: boolean
  max_protocol: 'NFSv3' | 'NFSv4' | 'NFSv4.1' | string
  apply_default_unix_perms: boolean
  custom_ports: boolean
  statd_port: number
  lockd_port: number
  read_packet_kb: number
  write_packet_kb: number
  nfsv4_domain: string
}

export interface FTPConfig {
  enabled: boolean
  ftps_enabled: boolean
  timeout_sec: number
  port: number
  use_default_pasv_range: boolean
  pasv_min_port: number
  pasv_max_port: number
  report_external_ip: boolean
  external_ip: string
  enable_fxp: boolean
  support_ascii: boolean
  utf8_mode: 'auto' | 'force' | 'disable' | string
  time_display: 'utc' | 'local' | string
  max_connections_per_ip: number
  max_connections: number
  transfer_log_enabled: boolean
  change_user_roots_enabled: boolean
  user_root_overrides?: Record<string, string>
  anonymous_enabled: boolean
  anonymous_root_share: string
  apply_default_unix_perms: boolean
}

export interface SFTPConfig {
  enabled: boolean
  port: number
}

export interface RsyncConfig {
  enabled: boolean
  port: number
  ssh_enabled: boolean
  max_connections: number
  bw_limit_kbps: number
  use_chroot: boolean
}

export interface FileServicesConfig {
  smb: SMBConfig
  nfs: NFSConfig
  ftp: FTPConfig
  sftp: SFTPConfig
  rsync: RsyncConfig
}

export interface ServiceRuntimeStatus {
  enabled: boolean
  running: boolean
  port?: number
  detail?: string
  last_error?: string
}

export interface FileServicesStatus {
  config: FileServicesConfig
  hostname: string
  ipv4_addrs?: string[]
  status: Record<'smb' | 'wsdd' | 'nfs' | 'ftp' | 'sftp' | 'rsync' | string, ServiceRuntimeStatus>
}

export interface SchedulerSettings {
  save_output_results: boolean
  save_output_path: string
}

export interface TaskSchedule {
  frequency: 'daily' | 'weekly' | 'monthly' | 'once' | string
  weekdays?: number[]
  day_of_month?: number
  run_date?: string
  start_time: string
  repeat_within_day: boolean
  repeat_interval_min?: number
  last_run_time?: string
}

export interface ScheduledTask {
  id: string
  name: string
  category: 'scheduled' | 'triggered' | string
  type:
    | 'user_script'
    | 'recycle_bin'
    | 'beep_control'
    | 'service'
    | 'log_rotation'
    | 'data_scrubbing'
    | 'volume_defrag'
    | 'btrfs_balance'
    | 'ssd_trim'
    | string
  owner: string
  enabled: boolean
  system_builtin?: boolean
  schedule: TaskSchedule
  trigger_event?: 'boot_up' | 'shutdown' | string
  pre_task_id?: string
  script?: string
  notify_email?: boolean
  email?: string
  notify_on_error_only?: boolean
  recycle_scope?: 'all' | 'selected' | string
  recycle_folder_ids?: string[]
  recycle_policy?: 'delete_all' | 'older_than_days' | 'limit_size_mb' | string
  recycle_retention_days?: number
  recycle_max_size_mb?: number
  recycle_size_order?: 'largest_first' | 'oldest_first' | string
  beep_duration_sec?: number
  service_action?: 'start' | 'stop' | string
  services?: string[]
  target_id?: string
  created_at?: string
  updated_at?: string
  action_summary?: string
  next_run_at?: string
  last_run_at?: string
  last_status?: string
  last_exit_code?: number
  running?: boolean
}

export interface TaskRunResult {
  run_id: string
  task_id: string
  task_name: string
  trigger: string
  status: 'running' | 'completed' | 'failed' | string
  exit_code: number
  started_at: string
  finished_at?: string
  duration_ms: number
  stdout?: string
  stderr?: string
  output_file?: string
  error?: string
}

export interface TaskListResponse {
  tasks: ScheduledTask[]
  settings: SchedulerSettings
}

export interface NetworkInterfaceConfig {
  name: string
  kind: 'physical' | 'bond' | 'bridge' | string
  bond_mode?: string
  bond_xmit_hash_policy?: string
  bond_lacp_rate?: string
  slaves?: string[]
  ipv4_mode: 'dhcp' | 'manual' | string
  ipv4_address?: string
  ipv4_netmask?: string
  ipv4_gateway?: string
  ipv4_dns?: string
  set_default_gateway?: boolean
  manual_mtu?: boolean
  mtu?: number
  vlan_enabled?: boolean
  vlan_id?: number
  vlan_filtering?: boolean
  ipv6_mode?: 'off' | 'auto' | 'manual' | string
  ipv6_address?: string
  ipv6_prefix_len?: number
  ipv6_gateway?: string
  ipv6_dns?: string
  ipv6_default_gateway?: boolean
  dot1x_enabled?: boolean
  dot1x_auth?: string
  dot1x_username?: string
  dot1x_password?: string
}

export interface StaticRouteConfig {
  id: string
  destination: string
  netmask: string
  gateway: string
  interface: string
  metric: number
  enabled: boolean
}

export interface NetworkConfig {
  hostname: string
  default_gateway_interface?: string
  manual_dns?: boolean
  preferred_dns?: string
  alternative_dns?: string
  proxy_enabled?: boolean
  proxy_address?: string
  proxy_port?: number
  proxy_bypass_local?: boolean
  interfaces: NetworkInterfaceConfig[]
  static_routes: StaticRouteConfig[]
}

export interface LiveInterfaceInfo {
  name: string
  index: number
  mac: string
  state: string
  mtu: number
  speed_mbps: number
  duplex?: string
  kind: string
  ipv4: string[]
  ipv6: string[]
  netmask?: string
  gateway?: string
  is_default_gw: boolean
  configured: boolean
  bond_hash_policy?: string
  bond_lacp_rate?: string
  lacp_partner_count?: number
  dhcp_lease_active?: boolean
  config: NetworkInterfaceConfig
}

export interface NetworkOverview {
  config: NetworkConfig
  interfaces: LiveInterfaceInfo[]
  routes: RouteEntry[]
  default_gateway?: string
  default_gw_dev?: string
  ipv6_default_gateway?: string
  pending_confirm: boolean
  pending_id?: string
  rollback_deadline?: string
  rollback_seconds?: number
}

export interface NetworkApplyResult {
  applied: boolean
  pending_confirm: boolean
  pending_id?: string
  rollback_deadline?: string
  rollback_seconds?: number
  message: string
}

export interface SSHKeyRecord {
  id: string
  account: string
  label: string
  key_type: string
  public_key: string
  fingerprint: string
  added_by: string
  created_at: string
}

export interface TerminalSNMPConfig {
  ssh_enabled: boolean
  ssh_port: number
  ssh_cipher_profile: 'high' | 'medium' | 'custom' | string
  ssh_ciphers?: string
  ssh_kex_algorithms?: string
  ssh_macs?: string
  prohibit_console_port: boolean
  root_ssh_key_login?: boolean
  allow_user_ssh_keys?: boolean
  ssh_disable_password_auth?: boolean
  snmp_enabled: boolean
  snmp_v1v2_enabled: boolean
  snmp_community?: string
  snmp_v3_enabled: boolean
  snmp_v3_username?: string
  snmp_v3_auth_protocol?: 'MD5' | 'SHA1' | 'SHA256' | string
  snmp_v3_auth_password?: string
  snmp_v3_privacy_enabled: boolean
  snmp_v3_priv_protocol?: 'DES' | 'AES' | string
  snmp_v3_priv_password?: string
  device_name?: string
  device_location?: string
  device_contact?: string
}

export interface TerminalSNMPStatus {
  config: TerminalSNMPConfig
  ssh_running: boolean
  snmp_running: boolean
  ssh_error?: string
  snmp_error?: string
  allowed_ssh_users: string[]
  root_ssh_key_count?: number
}



export interface SecurityGeneralConfig {
  skip_ip_check: boolean
  enable_csrf_protection: boolean
  enable_csp_header: boolean
  iframe_policy: 'disallow' | 'allow_list'
  allowed_frame_websites: string[]
  clear_sessions_on_restart: boolean
  logout_timer_minutes: number
  allow_stay_signed_in: boolean
  allow_2fa_trusted_devices: boolean
  trusted_proxies: string[]
}

export interface SecurityAccountConfig {
  enforce_2fa: boolean
  enforce_2fa_scope: 'administrators' | 'all' | 'specific'
  enforce_2fa_users: string[]
  enforce_2fa_groups: string[]
  enable_adaptive_mfa: boolean
  enable_account_protection: boolean
  account_untrusted_attempts: number
  account_untrusted_within_minutes: number
  account_untrusted_block_minutes: number
  account_trusted_attempts: number
  account_trusted_within_minutes: number
  account_trusted_block_minutes: number
}

export interface FirewallRule {
  id: string
  name: string
  enabled: boolean
  ports: string
  services?: string[]
  protocol: 'tcp' | 'udp' | 'all' | 'icmp'
  source_ip: string
  interface: string
  action: 'allow' | 'deny'
}

export interface FirewallProfile {
  name: string
  default_policy: 'allow' | 'deny'
  rules: FirewallRule[]
}

export interface FirewallConfig {
  enabled: boolean
  enable_notifications: boolean
  active_profile: string
  profiles: FirewallProfile[]
}

export interface IPListEntry {
  ip: string
  description?: string
  created_at: string
  expires_at?: string
  source?: string
}

export interface AutoBlockConfig {
  enabled: boolean
  login_attempts: number
  within_minutes: number
  enable_expiration: boolean
  unblock_after_days: number
  allow_list: IPListEntry[]
  block_list: IPListEntry[]
}

export interface DoSConfig {
  enabled: boolean
  enable_icmp_flood_protection: boolean
  enable_syn_flood_protection: boolean
}

export interface ProtectionConfig {
  auto_block: AutoBlockConfig
  dos: DoSConfig
}

export interface AdvancedSecurityConfig {
  enable_http_compression: boolean
  tls_profile: 'modern' | 'intermediate' | 'old' | 'custom'
  custom_ciphers?: string[]
  spectre_meltdown_protection: boolean
}

export interface SecurityBuiltinService {
  id: string
  name: string
  protocol: string
  ports: string
}

export interface SecurityStateResponse {
  general: SecurityGeneralConfig
  account: SecurityAccountConfig
  firewall: FirewallConfig
  protection: ProtectionConfig
  advanced: AdvancedSecurityConfig
  kernel_vulnerabilities?: Record<string, string>
  interfaces?: string[]
  current_client_ip?: string
  builtin_services?: SecurityBuiltinService[]
}

export interface CertificateInfo {
  id: string
  description: string
  is_default: boolean
  source: 'self_signed' | 'imported' | 'lets_encrypt'
  subject_cn: string
  issuer: string
  sans: string[]
  not_before: string
  not_after: string
  fingerprint_sha256: string
  key_algorithm: string
  services: string[]
  domain?: string
  email?: string
}

export interface CertificateServiceBinding {
  service_id: string
  service_name: string
  cert_id: string
}

export interface CertificatesListResponse {
  certificates: CertificateInfo[]
  service_bindings: CertificateServiceBinding[]
}

export type DeviceCategoryKey =
  | 'system'
  | 'storage_controllers'
  | 'disk_drives'
  | 'network_adapters'
  | 'display_gpu'
  | 'usb_devices'
  | 'pci_devices'
  | 'other_devices'

export interface DeviceDriverInfo {
  name: string
  module?: string
  version: string
  srcversion?: string
  origin?: string
  state?: string
  sysfs_driver_path?: string
  parameters?: Record<string, string>
}

export interface DeviceHardwareIDs {
  vendor_id?: string
  vendor_name?: string
  device_id?: string
  device_name?: string
  subsystem_vendor_id?: string
  subsystem_device_id?: string
  subsystem_name?: string
  class_id?: string
  class_name?: string
  revision?: string
  modalias?: string
}

export interface DeviceResources {
  irq?: string
  numa_node?: string
  iommu_group?: string
  pcie_current_speed?: string
  pcie_max_speed?: string
  pcie_current_width?: string
  pcie_max_width?: string
  usb_speed?: string
  usb_version?: string
  io_ports?: string[]
  memory_regions?: string[]
}

export interface DeviceAttribute {
  label: string
  value: string
}

export interface DeviceRelatedLink {
  app_id?: AppId | ''
  section?: string
  label?: string
  note?: string
}

export interface SystemDeviceItem {
  id: string
  category: DeviceCategoryKey | string
  name: string
  vendor?: string
  model?: string
  status: 'working' | 'no_driver' | 'error' | 'disabled' | string
  status_label: string
  has_problem: boolean
  problem_reason?: string
  bus: string
  slot: string
  sysfs_path?: string
  by_path?: string
  stable_id?: string
  driver: DeviceDriverInfo
  hardware_ids: DeviceHardwareIDs
  resources: DeviceResources
  attributes?: DeviceAttribute[]
  related?: DeviceRelatedLink | null
}

export interface DeviceCategoryGroup {
  key: DeviceCategoryKey | string
  label: string
  count: number
  problem_count: number
  devices: SystemDeviceItem[]
}

export interface DeviceInventoryResponse {
  hostname: string
  kernel_release: string
  arch: string
  collected_at: string
  total_devices: number
  problem_devices: number
  drivers_loaded: number
  categories: DeviceCategoryGroup[]
}

export interface GPUTelemetry {
  id: string
  index: number
  name: string
  vendor: 'nvidia' | 'intel' | 'amd' | 'virtio' | string
  driver: string
  driver_version?: string
  pci_slot?: string
  device_node?: string
  render_node?: string
  cdi_device?: string
  util_percent: number
  encoder_percent?: number
  decoder_percent?: number
  mem_used_mib: number
  mem_total_mib: number
  mem_percent: number
  shared_memory?: boolean
  temp_celsius?: number
  power_watts?: number
  clock_mhz?: number
  max_clock_mhz?: number
  fan_percent?: number
}

export interface MatchedHardwareDevice {
  id: string
  name: string
  slot: string
  vendor_id: string
  device_id: string
  driver: string
  has_problem: boolean
}

export interface CDISpecSummary {
  filename: string
  path: string
  kind: string
  device_names: string[]
  host_nodes: string[]
}

export interface LicenseAcceptance {
  id: string
  package_id: string
  package_name: string
  version: string
  spdx_license: string
  eula_sha256: string
  username: string
  client_ip: string
  accepted_at: string
}

export interface DriverVersionOption {
  version: string
  branch: string
  label: string
  arch_support: string
  kernel_flavor: 'proprietary' | 'open' | string
  download_url: string
  size_bytes?: number
  recommended?: boolean
  legacy_gpu_ok: boolean
}

export interface HostGPUTarget {
  cdi_device: string
  vendor: string
  index: number
  is_all?: boolean
  label: string
  pci_slot?: string
  render_node?: string
  vaapi_driver?: string
  decode_codecs?: string[]
  encode_codecs?: string[]
  device_nodes?: string[]
  shared_ready: boolean
  assigned_apps?: string[]
}

export interface HostGPUToolsStatus {
  vainfo_available: boolean
  intel_gpu_top_available: boolean
  clinfo_available: boolean
  nvidia_smi_available: boolean
  installed_va_drivers?: string[]
}

export interface IntegratedGPUBIOSHint {
  cpu_model: string
  expected_vendor: string
  driver_id: string
  expected_gpu_name: string
  hardware_model?: string
  driver_installed: boolean
  summary: string
  bios_instruction: string
}

export interface DriverOperationProgress {
  driver_id: string
  driver_name: string
  version: string
  operation: string
  state: 'running' | 'completed' | 'failed' | 'cancelled' | string
  phase: string
  step_index: number
  step_total: number
  percent: number
  downloaded_bytes?: number
  total_bytes?: number
  speed_bytes_per_sec?: number
  message: string
  logs?: string[]
  error?: string
  can_cancel: boolean
  started_at: string
  updated_at: string
}

export interface DriverStatusView {
  id: string
  name: string
  version: string
  available_versions?: DriverVersionOption[]
  category: string
  vendor: string
  description: string
  spdx_license: string
  requires_eula: boolean
  eula_text: string
  install_mode: string
  cdi_device?: string
  upload_hint?: string
  status: 'not_installed' | 'installed' | 'loaded' | 'disabled' | 'incompatible_kernel' | 'quarantined' | 'error' | string
  installed: boolean
  enabled: boolean
  loaded: boolean
  license_accepted: boolean
  previous_version?: string
  installed_kernel?: string
  source?: string
  install_path?: string
  cdi_spec_path?: string
  last_error?: string
  matched_devices: MatchedHardwareDevice[]
}

export interface DriversOverviewResponse {
  kernel_release: string
  arch: string
  system_apps_ready: boolean
  system_apps_path?: string
  temp_storage_ready?: boolean
  temp_storage_path?: string
  docker_engine_ready?: boolean
  location_warnings?: string[]
  repository_url?: string
  drivers: DriverStatusView[]
  cdi_specs: CDISpecSummary[]
  gpu_targets?: HostGPUTarget[]
  gpu_tools?: HostGPUToolsStatus
  igpu_bios_hint?: IntegratedGPUBIOSHint
  accepted_licenses: LicenseAcceptance[]
  detected_gpu_nodes: string[]
  active_operations?: DriverOperationProgress[]
}

export interface OnlineUpdateAsset {
  version?: string
  filename: string
  size_bytes: number
  sha256: string
  url: string
}

export interface OnlineUpdateManifest {
  version: string
  channel: string
  published_at: string
  min_upgrade_from?: string
  min_boot_version?: string
  changelog: string
  os_bundle?: OnlineUpdateAsset
  boot_usb?: OnlineUpdateAsset
  signature?: string
}

export interface OnlineUpdateDownloadProgress {
  operation: 'os_bundle' | 'boot_usb' | 'combined_boot_usb' | 'combined_os_bundle'
  state: 'downloading' | 'verifying' | 'decompressing' | 'verifying_image' | 'flashing' | 'verifying_flash' | 'syncing_metadata' | 'staging' | 'completed' | 'failed' | 'cancelled'
  filename: string
  downloaded_bytes: number
  total_bytes: number
  percent: number
  speed_bps: number
  eta_sec: number
  error?: string
  started_at: string
  updated_at: string
}

export interface OnlineUpdateStatus {
  policy_notice: string
  config: {
    enabled: boolean
    channel: string
    manifest_url: string
    check_start_time: string
    check_offset_sec: number
  }
  current_os_version: string
  current_boot_version: string
  running_slot: string
  pending_slot?: string
  pending_version?: string
  last_checked_at?: string
  next_check_at?: string
  last_error?: string
  etag?: string
  latest?: OnlineUpdateManifest
  update_available: boolean
  boot_usb_update_available: boolean
  boot_usb_status?: 'up_to_date' | 'update_available' | 'update_required' | 'no_boot_usb' | 'read_only' | string
  boot_usb_current_version?: string
  boot_usb_latest_version?: string
  boot_usb_min_required?: string
  boot_usb_read_only?: boolean
  boot_usb_device?: string
  signature_verified: boolean
  last_notified_version?: string
  last_notified_boot_usb_version?: string
  download?: OnlineUpdateDownloadProgress
}

export interface BootUSBFlashProgress {
  active: boolean
  stage: string
  stage_label?: string
  filename?: string
  device?: string
  written_bytes: number
  total_bytes: number
  percent: number
  speed_bps: number
  eta_sec: number
  boot_usb_version?: string
  message?: string
  error?: string
  updated_at?: string
}

export interface SensorReading {
  id: string
  name: string
  category: string
  source: string
  chip?: string
  source_detail?: string
  measured_at?: string
  unit: string
  value: number
  has_numeric: boolean
  text_state?: string
  standby?: boolean
  disk_id?: string
  disk_aliases?: string[]
  dev_name?: string
  pwm_percent?: number
  status: 'normal' | 'warning' | 'critical' | 'standby' | 'info' | string
  warning_threshold?: number
  critical_threshold?: number
  min_rpm_threshold?: number
  pinned_to_widget: boolean
}

export interface SensorHistoryPoint {
  timestamp: number
  value: number
}

export interface SensorSummary {
  cpu_temp_c?: number
  max_drive_temp_c?: number
  max_gpu_temp_c?: number
  system_temp_c?: number
  inlet_temp_c?: number
  total_power_w?: number
  power_source?: string
  power_measured_at?: string
  active_fan_count: number
  min_fan_rpm?: number
  max_fan_rpm?: number
  fan_mode: string
}

export interface ActiveSensorAlarm {
  sensor_id: string
  sensor_name: string
  category: string
  severity: 'warning' | 'critical' | string
  value: number
  threshold: number
  unit: string
  message: string
  triggered_at: string
}

export interface BMCInfo {
  available: boolean
  device_id?: string
  firmware_version?: string
  manufacturer?: string
  product_name?: string
  ip_address?: string
  mac_address?: string
  ip_source?: string
}

export interface IPMISELEntry {
  id: string
  timestamp: string
  sensor: string
  event_type: string
  direction?: string
  message: string
  severity: 'info' | 'warning' | 'critical' | string
}

export interface SensorsSnapshot {
  timestamp: string
  overall_status: 'normal' | 'warning' | 'critical' | string
  summary: SensorSummary
  temperatures: SensorReading[]
  fans: SensorReading[]
  power: SensorReading[]
  voltages: SensorReading[]
  psus: SensorReading[]
  ipmi_available: boolean
  bmc?: BMCInfo
  active_alarms: ActiveSensorAlarm[]
  widget_sensors: SensorReading[]
  history?: Record<string, SensorHistoryPoint[]>
}

export interface SensorCategoryThreshold {
  warning_c: number
  critical_c: number
}

export interface SensorOverride {
  warning_c?: number
  critical_c?: number
  min_rpm?: number
  alarm_enabled?: boolean
  pinned_to_widget: boolean
}

export interface SensorAlarmSettings {
  enabled: boolean
  cooldown_sec: number
  hysteresis_c: number
  default_fan_min_rpm: number
  categories: Record<string, SensorCategoryThreshold>
  overrides: Record<string, SensorOverride>
}

export interface CurvePoint {
  value: number
  pwm: number
}

export interface ZoneHeatRule {
  id: string
  label: string
  source_type: 'sensor' | 'disk_group_max' | 'all_internal_disks_max' | 'all_gpus_max'
  sensor_id?: string
  fallback_sensor_id?: string
  disk_ids?: string[]
  smoothing_samples: number
  points: CurvePoint[]
}

export interface CoolingZone {
  id: string
  name: string
  mode: 'curve' | 'fixed' | 'auto'
  fixed_pwm: number
  fans: string[]
  min_pwm: number
  max_pwm: number
  min_step_pct: number
  hold_down_sec: number
  ramp_up_pct_per_tick: number
  ramp_down_pct_per_tick: number
  rules: ZoneHeatRule[]
}

export interface FailSafeConfig {
  action: 'hardware_auto' | 'full_100'
  max_read_failures: number
  cpu_avg_crit_c: number
  cpu_raw_crit_c: number
  cpu_recovery_c: number
  inlet_crit_c: number
  inlet_recovery_c: number
  disk_crit_c: number
  disk_recovery_c: number
  gpu_crit_c: number
  gpu_recovery_c: number
}

export interface FanControlConfig {
  enabled: boolean
  backend: string
  poll_interval_sec: number
  disk_poll_interval_sec: number
  failsafe: FailSafeConfig
  zones: CoolingZone[]
}

export interface FanChannelInfo {
  id: string
  name: string
  backend: string
  controllable: boolean
  current_pwm?: number
  current_rpm?: number
  hwmon_path?: string
  ipmi_channel?: string
  note?: string
}

export interface BackendCapabilities {
  platform: string
  detected_backend: string
  controllable: boolean
  reason?: string
  warning?: string
  channels: FanChannelInfo[]
}

export interface RuleEvaluation {
  rule_id: string
  label: string
  resolved_id?: string
  raw_value: number
  smoothed_value: number
  unit: string
  has_value: boolean
  standby_only?: boolean
  computed_pwm: number
}

export interface ZoneRuntimeStatus {
  id: string
  name: string
  mode: string
  current_pwm: number
  target_pwm: number
  held_target_pwm: number
  hold_down_remaining_sec: number
  active_reason: string
  fan_rpms: Record<string, number>
  rule_evaluations: RuleEvaluation[]
}

export interface FanControllerStatus {
  state: 'AUTO' | 'MANUAL' | 'FAILSAFE' | 'IDENTIFY' | string
  enabled: boolean
  active_backend: string
  controllable: boolean
  failsafe_reason?: string
  consecutive_read_failures: number
  identify_channel_id?: string
  identify_remaining_sec?: number
  last_applied_at?: string
  last_error?: string
  zones: ZoneRuntimeStatus[]
}

export interface BeepConfig {
  muted: boolean
  system_boot: boolean
  storage_degraded: boolean
  thermal_critical: boolean
  ups_on_battery: boolean
}

export interface PowerScheduleRule {
  id: string
  enabled: boolean
  action: 'startup' | 'shutdown' | 'reboot' | string
  days: number[]
  hour: number
  minute: number
  check_critical_tasks: boolean
}

export interface UPSConfig {
  enabled: boolean
  mode: 'disabled' | 'usb_local' | 'net_client' | 'snmp' | string
  ups_name: string
  driver?: string
  port?: string
  remote_host?: string
  remote_user?: string
  remote_password?: string
  snmp_community?: string
  safe_mode_policy: 'time' | 'low_battery' | string
  safe_mode_wait_sec: number
  shutdown_ups_on_safe_mode: boolean
  network_server_enabled: boolean
  allowed_clients?: string[]
}

export interface UPSLiveStatus {
  supported: boolean
  connected: boolean
  status?: string
  battery_charge_pct?: number
  runtime_sec?: number
  load_pct?: number
  model?: string
  last_updated?: string
  error?: string
}

export interface HardwarePowerConfig {
  wol_enabled_interfaces: string[]
  internal_hdd_spindown_min: number
  external_hdd_spindown_min: number
  led_brightness: Record<string, number>
  power_recovery_mode?: 'last_state' | 'always_on' | 'always_off' | string
  beep?: BeepConfig
  power_schedule?: PowerScheduleRule[]
  ups?: UPSConfig
  updated_at?: string
}

export interface NICWoLStatus {
  name: string
  mac: string
  state: string
  supports_wol: boolean
  supported_modes?: string
  current_mode?: string
  enabled: boolean
}

export interface ChassisLEDStatus {
  id: string
  name: string
  brightness: number
  max_brightness: number
  trigger?: string
}

export interface HibernationStatus {
  internal_eligible_hdd_count: number
  external_eligible_hdd_count: number
  flash_protected_count: number
  active_sync_paused: boolean
  last_applied_at?: string
  last_error?: string
}

export interface HardwarePowerStatus {
  config: HardwarePowerConfig
  nics: NICWoLStatus[]
  leds: ChassisLEDStatus[]
  hibernation: HibernationStatus
  power_recovery_supported?: boolean
  power_recovery_backend?: string
  rtc_wake_supported?: boolean
  next_scheduled_wake?: string
  ups_status?: UPSLiveStatus
}
