<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  Activity,
  AlertTriangle,
  Bell,
  CalendarClock,
  CheckCircle2,
  Cpu,
  Database,
  Download,
  FileText,
  FolderOpen,
  HardDrive,
  History,
  Info,
  Layers,
  Network,
  Play,
  RefreshCw,
  RotateCw,
  Search,
  ServerCog,
  Share2,
  Shield,
  ShieldCheck,
  SlidersHorizontal,
  Square,
  Terminal,
  Trash2,
  Upload,
  Users,
  X,
} from 'lucide-vue-next'
import StorageLocationsPanel from '../components/StorageLocationsPanel.vue'
import SystemCleanupPanel from '../components/SystemCleanupPanel.vue'
import LogSettingsPanel from '../components/LogSettingsPanel.vue'
import RegionalOptionsPanel from '../components/RegionalOptionsPanel.vue'
import KernelTuningPanel from '../components/KernelTuningPanel.vue'
import HardwarePowerPanel from '../components/HardwarePowerPanel.vue'
import SharedFolderPanel from '../components/SharedFolderPanel.vue'
import FileServicesPanel from '../components/FileServicesPanel.vue'
import TaskSchedulerPanel from '../components/TaskSchedulerPanel.vue'
import UserGroupPanel from '../components/UserGroupPanel.vue'
import NetworkPanel from '../components/NetworkPanel.vue'
import RemoteStoragePanel from '../components/RemoteStoragePanel.vue'
import SecurityPanel from '../components/SecurityPanel.vue'
import NotificationSettingsPanel from '../components/NotificationSettingsPanel.vue'
import TerminalSNMPPanel from '../components/TerminalSNMPPanel.vue'
import DeviceManagerPanel from '../components/DeviceManagerPanel.vue'
import DriverManagerPanel from '../components/DriverManagerPanel.vue'
import ABUpdateWorkflow from '../components/ABUpdateWorkflow.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'
import { useTaskStore } from '../desktop/useTaskStore'
import { onServerEvent } from '../desktop/useEventStream'
import type { AppId, BootUSBFlashProgress, DiskInfo, OnlineUpdateDownloadProgress, OnlineUpdateStatus, RuntimeState, StorageDiskView, StorageOverview, SystemInfo, TelemetrySnapshot } from '../desktop/types'

const props = defineProps<{
  state: RuntimeState
  sysInfo: SystemInfo | null
  telemetry?: TelemetrySnapshot | null
  initialSection?: string
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  (e: 'select-section', sec: string): void
  (e: 'open-app', appId: AppId, section?: string): void
}>()

const sysTaskStore = useTaskStore('system')
const activeSystemTaskCount = computed(() => sysTaskStore.activeTasks.value.length)
const activeSection = ref(props.initialSection && props.initialSection !== 'overview' ? props.initialSection : 'info-center')
const filterText = ref('')
const infoTab = ref<'general' | 'network' | 'storage' | 'service'>('general')

const usbImgFile = ref<File | null>(null)
const usbUpdating = ref(false)
const usbMsg = ref<string | null>(null)
watch(usbMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Boot USB Update')
    usbMsg.value = null
  }
})
const usbErr = ref<string | null>(null)
const usbProgress = ref<BootUSBFlashProgress | null>(null)
let usbPollTimer: number | null = null
let unsubUSBProgressEvent: (() => void) | null = null

const onlineUpdate = ref<OnlineUpdateStatus | null>(null)
const onlineLoading = ref(false)
const onlineChecking = ref(false)
const onlineError = ref<string | null>(null)
const showReleaseNotes = ref(false)
const confirmOnlineOS = ref(false)
const confirmClearPending = ref(false)
const clearingPending = ref(false)
const clearPendingMsg = ref<string | null>(null)
let unsubUpdateEvent: (() => void) | null = null
let onlinePollTimer: number | null = null

const ONLINE_ACTIVE_STATES = ['downloading', 'verifying', 'decompressing', 'staging', 'verifying_image', 'flashing', 'verifying_flash', 'syncing_metadata']
const ONLINE_CANCELLABLE_STATES = ['downloading', 'verifying', 'decompressing', 'staging', 'verifying_image']

function isOnlineDownloadActive(dl: OnlineUpdateDownloadProgress | null | undefined): boolean {
  return Boolean(dl && ONLINE_ACTIVE_STATES.includes(dl.state))
}

const onlineDownloadActive = computed(() => isOnlineDownloadActive(onlineUpdate.value?.download))
const onlineDownloadCancellable = computed(() =>
  Boolean(onlineUpdate.value?.download && ONLINE_CANCELLABLE_STATES.includes(onlineUpdate.value.download.state)),
)

const onlineDownloadStageLabel = computed(() => {
  const dl = onlineUpdate.value?.download
  if (!dl) return ''
  const prefix =
    dl.operation === 'combined_boot_usb'
      ? '[Step 1/2 · Boot USB] '
      : dl.operation === 'combined_os_bundle'
        ? '[Step 2/2 · OS Slot] '
        : ''
  switch (dl.state) {
    case 'downloading':
      return `${prefix}Downloading ${dl.filename}...`
    case 'verifying':
      return `${prefix}Verifying SHA-256...`
    case 'decompressing':
      return `${prefix}Decompressing ${dl.filename}...`
    case 'staging':
      return dl.operation === 'boot_usb' || dl.operation === 'combined_boot_usb'
        ? `${prefix}Preparing Boot USB image...`
        : `${prefix}Staging OS update...`
    case 'verifying_image':
      return `${prefix}Verifying Boot USB image...`
    case 'flashing':
      return `${prefix}Writing Boot USB...`
    case 'verifying_flash':
      return `${prefix}Verifying flash...`
    case 'syncing_metadata':
      return `${prefix}Refreshing Boot USB version...`
    case 'completed':
      return `${prefix}Done`
    default:
      return `${prefix}${dl.state}`
  }
})

const onlineBootUSBStatusLabel = computed(() => {
  switch (onlineUpdate.value?.boot_usb_status) {
    case 'up_to_date':
      return 'Up to date'
    case 'update_available':
      return `Update available (${onlineUpdate.value?.boot_usb_current_version || onlineUpdate.value?.current_boot_version || 'current'} → ${onlineUpdate.value?.boot_usb_latest_version || onlineUpdate.value?.latest?.boot_usb?.version || 'latest'})`
    case 'update_required':
      return `Update required by OS (min ${onlineUpdate.value?.boot_usb_min_required || 'newer'})`
    case 'no_boot_usb':
      return 'No Boot USB detected'
    case 'read_only':
      return 'Read-only media'
    default:
      return 'Unknown'
  }
})

const onlineBootUSBStatusTone = computed(() => {
  switch (onlineUpdate.value?.boot_usb_status) {
    case 'up_to_date':
      return 'bg-emerald-500/15 text-emerald-300'
    case 'update_available':
      return 'bg-amber-500/15 text-amber-300'
    case 'update_required':
      return 'bg-rose-500/15 text-rose-300'
    default:
      return 'bg-slate-700/60 text-slate-300'
  }
})

function startOnlinePolling() {
  if (onlinePollTimer !== null) return
  onlinePollTimer = window.setInterval(() => {
    void fetchOnlineUpdate(true)
  }, 1000)
}

function stopOnlinePolling() {
  if (onlinePollTimer !== null) {
    window.clearInterval(onlinePollTimer)
    onlinePollTimer = null
  }
}

const storageDisks = ref<StorageDiskView[]>([])
const storageOverview = ref<StorageOverview | null>(null)
const localSysInfo = ref<SystemInfo | null>(null)
const sysInfo = computed(() => localSysInfo.value ?? props.sysInfo)

const liveTickNowMs = ref(Date.now())
const uptimeAnchor = ref<{ baseSec: number; atMs: number } | null>(null)
const timeAnchor = ref<{ wallUtcMs: number; tzLabel: string; atMs: number } | null>(null)
let liveTickerTimer: number | null = null
let infoPollTimer: number | null = null

function syncTimeAnchor(rawTime?: string) {
  if (!rawTime) return
  const m = rawTime.trim().match(/^(\d{4})-(\d{2})-(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\s+(.+))?$/)
  if (!m) return
  const wallUtcMs = Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5]), Number(m[6]))
  timeAnchor.value = { wallUtcMs, tzLabel: (m[7] || '').trim(), atMs: Date.now() }
}

function syncUptimeAnchor(sec?: number) {
  if (typeof sec !== 'number' || !Number.isFinite(sec) || sec < 0) return
  uptimeAnchor.value = { baseSec: sec, atMs: Date.now() }
}

async function fetchLiveSysInfo() {
  try {
    const res = await fetch('/api/v1/system/info')
    if (!res.ok) return
    const data = (await res.json()) as SystemInfo
    localSysInfo.value = data
    syncUptimeAnchor(data.uptime_seconds)
    syncTimeAnchor(data.system_time)
  } catch {
    // Ignore transient failure.
  }
}

const liveUptimeSeconds = computed(() => {
  if (!uptimeAnchor.value) return sysInfo.value?.uptime_seconds ?? 0
  const delta = Math.max(0, Math.floor((liveTickNowMs.value - uptimeAnchor.value.atMs) / 1000))
  return uptimeAnchor.value.baseSec + delta
})

const liveSystemTime = computed(() => {
  if (!timeAnchor.value) return sysInfo.value?.system_time || '-'
  const elapsedSec = Math.max(0, Math.floor((liveTickNowMs.value - timeAnchor.value.atMs) / 1000))
  const d = new Date(timeAnchor.value.wallUtcMs + elapsedSec * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  const base = `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())} ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}:${pad(d.getUTCSeconds())}`
  return timeAnchor.value.tzLabel ? `${base} ${timeAnchor.value.tzLabel}` : base
})

watch(
  () => props.sysInfo,
  (val) => {
    if (!val) return
    if (!localSysInfo.value) {
      syncUptimeAnchor(val.uptime_seconds)
      syncTimeAnchor(val.system_time)
    }
  },
  { immediate: true },
)

watch(
  () => props.telemetry?.uptime_seconds,
  (sec) => {
    if (typeof sec === 'number' && sec >= 0) {
      syncUptimeAnchor(sec)
    }
  },
)

interface SupervisedServiceStatus {
  id: string
  name: string
  description?: string
  state: string
  stage: number
  critical: boolean
  enabled: boolean
  pid: number
  version?: string
  uptime_sec: number
  restart_count: number
  depends_on?: string[]
  last_error?: string
  health_detail?: string
  rss_bytes: number
  started_at?: string
  updated_at: string
}

interface ServiceLogEntry {
  seq: number
  timestamp: string
  level: string
  stream: string
  message: string
}

const servicesMode = ref<'supervised' | 'standalone'>('standalone')
const servicesList = ref<SupervisedServiceStatus[]>([])
const servicesFetchedAtMs = ref(Date.now())
const servicesLoading = ref(false)
const servicesErr = ref<string | null>(null)
const servicesNotice = ref<string | null>(null)
const actingServiceId = ref<string | null>(null)
const pendingStopService = ref<SupervisedServiceStatus | null>(null)
const selectedLogService = ref<string | null>(null)
const logEntries = ref<ServiceLogEntry[]>([])
const logsLoading = ref(false)
const logsErr = ref<string | null>(null)
const logLevelFilter = ref<'ALL' | 'ERROR' | 'WARN' | 'INFO'>('ALL')
const logTextFilter = ref('')
let servicesPollTimer: number | null = null

watch(
  () => props.initialSection,
  (sec) => {
    if (sec && sec !== 'overview') activeSection.value = sec
  },
)

interface PanelItem {
  id: string
  label: string
  group: 'File Sharing' | 'Connectivity' | 'System' | 'Services'
  desc: string
  live: boolean
  icon: typeof Info
}

const ITEMS: PanelItem[] = [
  { id: 'shared-folder', label: 'Shared Folder', group: 'File Sharing', desc: 'Btrfs subvolumes, quotas & NFS/SMB access', live: true, icon: FolderOpen },
  { id: 'file-services', label: 'File Services', group: 'File Sharing', desc: 'SMB, NFS, FTP/FTPS & SFTP', live: true, icon: Share2 },
  { id: 'users', label: 'User & Group', group: 'File Sharing', desc: 'User Home service, local accounts & quotas', live: true, icon: Users },
  { id: 'network', label: 'Network', group: 'Connectivity', desc: 'Interfaces, Bond/Bridge, VLAN, DNS & static routes', live: true, icon: Network },
  { id: 'remote-storage', label: 'Remote Storage', group: 'Connectivity', desc: 'External NFS mounts & Proxmox Backup Server (PBS) targets', live: true, icon: Database },
  { id: 'security', label: 'Security', group: 'Connectivity', desc: 'nftables firewall, Auto Block & TLS certificates', live: true, icon: Shield },
  { id: 'terminal', label: 'Terminal & SNMP', group: 'Connectivity', desc: 'SSH access policy & SNMP v1/v2c/v3 monitoring', live: true, icon: Terminal },
  { id: 'info-center', label: 'Info Center', group: 'System', desc: 'CPU, RAM, OS/Boot versions, NICs & services', live: true, icon: Info },
  { id: 'device-manager', label: 'Device Manager', group: 'System', desc: 'Hardware tree, kernel drivers, PCI/USB IDs & diagnostics', live: true, icon: Cpu },
  { id: 'drivers', label: 'Drivers', group: 'System', desc: 'GPU (NVIDIA, Intel, AMD, VirtIO) & firmware drivers with EULA and Docker CDI', live: true, icon: Layers },
  { id: 'storage-locations', label: 'Storage Locations', group: 'System', desc: 'Assign volumes for User Home, System Apps, Default Apps, Docker Engine, System Logs & Temporary Storage', live: true, icon: HardDrive },
  { id: 'system-cleanup', label: 'Temp & Garbage Cleanup', group: 'System', desc: 'Scan, auto-clean, and manage leftover temporary, backup, archive, and staging files', live: true, icon: Trash2 },
  { id: 'logs', label: 'Logs & Rotation', group: 'System', desc: 'Log storage (@puq-logs), size/day limits, logrotate & remote Syslog', live: true, icon: FileText },
  { id: 'regional', label: 'Regional Options', group: 'System', desc: 'Timezone, NTP sync & date format', live: true, icon: ServerCog },
  { id: 'performance', label: 'Performance & Kernel', group: 'System', desc: 'Adaptive kernel profiles, NIC queues & KVM virtualization tuning', live: true, icon: Cpu },
  { id: 'hardware-power', label: 'Hardware & Power', group: 'System', desc: 'Zone fan control, thermal curves, IPMI/BMC, Wake-on-LAN & HDD hibernation', live: true, icon: SlidersHorizontal },
  { id: 'notification', label: 'Notification', group: 'System', desc: 'Notification rules, event levels, Email (SMTP) & Webhooks', live: true, icon: Bell },
  { id: 'update', label: 'Update & Restore', group: 'System', desc: 'A/B OS slot updates, rollback & config backup', live: true, icon: RefreshCw },
  { id: 'services', label: 'Services', group: 'Services', desc: 'System services, healthchecks, restart & live logs', live: true, icon: Activity },
  { id: 'scheduler', label: 'Task Scheduler', group: 'Services', desc: 'Scheduled scripts, Recycle Bin cleanup, service toggles & Btrfs maintenance', live: true, icon: CalendarClock },
]

const filteredItems = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  if (!q) return ITEMS
  return ITEMS.filter((i) => i.label.toLowerCase().includes(q) || i.desc.toLowerCase().includes(q))
})

const groups: Array<PanelItem['group']> = ['File Sharing', 'Connectivity', 'System', 'Services']

function selectSection(id: string) {
  activeSection.value = id
  emit('select-section', id)
}

async function fetchStorageDisks() {
  try {
    const res = await fetch('/api/v1/storage/overview', { cache: 'no-store' })
    if (res.ok) {
      const payload = (await res.json()) as StorageOverview
      storageOverview.value = payload
      storageDisks.value = payload.disks || []
    }
  } catch {
    // Non-fatal if Stage 2 storage is locked or reloading.
  }
}

const bootUSBDisk = computed(() => (props.sysInfo?.disks || []).find((d) => d.is_boot_usb) || null)
const nonBootDisks = computed(() => (props.sysInfo?.disks || []).filter((d) => !d.is_boot_usb))

const hardwareDisplayName = computed(() => {
  const s = props.sysInfo
  if (!s) return '-'
  const parts = [s.hardware_vendor, s.hardware_model].filter((v) => v && v.trim())
  if (parts.length > 0) return parts.join(' ')
  const board = [s.board_vendor, s.board_name].filter((v) => v && v.trim())
  return board.length > 0 ? board.join(' ') : '-'
})

function formatMemoryGiB(info: SystemInfo | null): string {
  if (!info) return '-'
  const gib = info.total_ram_bytes
    ? info.total_ram_bytes / (1024 * 1024 * 1024)
    : info.total_ram_mib / 1024
  return `${gib.toFixed(1)} GiB (${info.total_ram_mib} MiB)`
}

function infoDriveLabel(d: DiskInfo, idx: number): string {
  if (d.is_boot_usb) return 'Boot USB'
  const matched = storageDisks.value.find(
    (sd) => (d.disk_uuid && sd.disk_uuid === d.disk_uuid) || sd.dev_path === d.dev_path || sd.name === d.name,
  )
  if (matched?.bay_number && matched.bay_number > 0) return `Drive ${matched.bay_number}`
  const nonBootIdx = (props.sysInfo?.disks || []).slice(0, idx + 1).filter((item) => !item.is_boot_usb).length
  return nonBootIdx > 0 ? `Drive ${nonBootIdx}` : d.name
}

async function fetchServices(quiet = false) {
  if (!quiet) servicesLoading.value = true
  servicesErr.value = null
  try {
    const res = await fetch('/api/v1/services')
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `Services HTTP ${res.status}`)
    }
    servicesMode.value = (payload as { mode?: 'supervised' | 'standalone' }).mode || 'standalone'
    servicesList.value = (payload as { services?: SupervisedServiceStatus[] }).services || []
    servicesFetchedAtMs.value = Date.now()
  } catch (err) {
    servicesErr.value = err instanceof Error ? err.message : 'Failed to load services'
  } finally {
    if (!quiet) servicesLoading.value = false
  }
}

async function fetchServiceLogs(serviceId: string) {
  selectedLogService.value = serviceId
  logsLoading.value = true
  logsErr.value = null
  try {
    const levelParam = logLevelFilter.value === 'ALL' ? '' : `&level=${encodeURIComponent(logLevelFilter.value)}`
    const res = await fetch(`/api/v1/services/${encodeURIComponent(serviceId)}/logs?limit=200${levelParam}`)
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `Logs HTTP ${res.status}`)
    }
    logEntries.value = (payload as { entries?: ServiceLogEntry[] }).entries || []
  } catch (err) {
    logsErr.value = err instanceof Error ? err.message : 'Failed to load logs'
  } finally {
    logsLoading.value = false
  }
}

async function runServiceAction(svc: SupervisedServiceStatus, action: 'start' | 'stop' | 'restart', confirmCritical = false) {
  if (action === 'stop' && svc.critical && !confirmCritical) {
    pendingStopService.value = svc
    return
  }
  pendingStopService.value = null
  actingServiceId.value = svc.id
  servicesErr.value = null
  servicesNotice.value = null
  try {
    const body = action === 'stop' ? JSON.stringify({ confirm: confirmCritical, force: confirmCritical }) : '{}'
    const res = await fetch(`/api/v1/services/${encodeURIComponent(svc.id)}/${action}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body,
    })
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `Action HTTP ${res.status}`)
    }
    if (res.status === 202 || svc.id === 'core') {
      servicesNotice.value = (payload as { message?: string }).message || `Service ${svc.id} is restarting; reconnecting shortly...`
      window.setTimeout(() => {
        void fetchServices(true)
        if (selectedLogService.value === svc.id) {
          void fetchServiceLogs(svc.id)
        }
      }, 1800)
    } else {
      servicesNotice.value = `Service ${svc.name} (${svc.id}) ${action} completed.`
      await fetchServices(true)
      if (selectedLogService.value === svc.id) {
        await fetchServiceLogs(svc.id)
      }
    }
  } catch (err) {
    servicesErr.value = err instanceof Error ? err.message : `Failed to ${action} ${svc.id}`
  } finally {
    actingServiceId.value = null
  }
}

const filteredLogEntries = computed(() => {
  const q = logTextFilter.value.trim().toLowerCase()
  const entries = logEntries.value
  if (!q) return entries
  return entries.filter(
    (e) =>
      e.message.toLowerCase().includes(q) ||
      e.level.toLowerCase().includes(q) ||
      e.timestamp.toLowerCase().includes(q),
  )
})

const unhealthyServices = computed(() =>
  servicesList.value.filter((s) => s.state === 'degraded' || s.state === 'failed'),
)

function serviceBadgeClass(state: string): string {
  switch (state) {
    case 'running':
      return 'bg-emerald-500/15 text-emerald-300 border-emerald-500/30'
    case 'starting':
    case 'stopping':
      return 'bg-amber-500/15 text-amber-300 border-amber-500/30'
    case 'degraded':
      return 'bg-orange-500/20 text-orange-300 border-orange-500/40'
    case 'failed':
      return 'bg-rose-500/20 text-rose-300 border-rose-500/40'
    default:
      return 'bg-slate-800 text-slate-400 border-slate-700'
  }
}

function serviceStateLabel(state: string): string {
  switch (state) {
    case 'running':
      return 'Running'
    case 'starting':
      return 'Starting'
    case 'stopping':
      return 'Stopping'
    case 'degraded':
      return 'Degraded'
    case 'failed':
      return 'Crash Loop'
    default:
      return 'Stopped'
  }
}

function stopServicesPolling() {
  if (servicesPollTimer !== null) {
    window.clearInterval(servicesPollTimer)
    servicesPollTimer = null
  }
}

function stopInfoPolling() {
  if (infoPollTimer !== null) {
    window.clearInterval(infoPollTimer)
    infoPollTimer = null
  }
}

function startInfoPolling() {
  stopInfoPolling()
  void fetchStorageDisks()
  void fetchLiveSysInfo()
  infoPollTimer = window.setInterval(() => {
    void fetchLiveSysInfo()
    void fetchStorageDisks()
  }, 30000)
}

watch(activeSection, (sec) => {
  stopServicesPolling()
  stopInfoPolling()
  if (sec === 'info-center') {
    startInfoPolling()
  }
  if (sec === 'services') {
    void fetchServices()
    servicesPollTimer = window.setInterval(() => {
      void fetchServices(true)
    }, 10000)
  }
})

watch(logLevelFilter, () => {
  if (selectedLogService.value) {
    void fetchServiceLogs(selectedLogService.value)
  }
})

function formatUptimeLong(secs: number): string {
  const s = Math.floor(secs)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  const sec = s % 60
  return `${d} day(s) ${h} hour(s) ${m} minute(s) ${sec} second(s)`
}

function formatCPUClock(mhz?: number): string {
  if (!mhz || mhz <= 0) return '-'
  if (mhz >= 1000) return `${(mhz / 1000).toFixed(2)} GHz (${Math.round(mhz)} MHz)`
  return `${Math.round(mhz)} MHz`
}

function formatTemp(c?: number): string {
  if (!c || c <= 0) return '—'
  const f = Math.round((c * 9) / 5 + 32)
  return `${Math.round(c)} °C / ${f} °F`
}

function formatUptime(secs: number): string {
  const s = Math.floor(secs)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (d > 0) return `${d}d ${h}h ${m}m`
  if (h > 0) return `${h}h ${m}m`
  return `${m}m ${s % 60}s`
}

function liveServiceUptimeSec(svc: SupervisedServiceStatus): number {
  if (!svc.pid || svc.state !== 'running') return Math.max(0, svc.uptime_sec || 0)
  const delta = Math.max(0, Math.floor((liveTickNowMs.value - servicesFetchedAtMs.value) / 1000))
  return Math.max(0, (svc.uptime_sec || 0) + delta)
}

function formatSize(bytes: number): string {
  const gib = 1024 * 1024 * 1024
  if (bytes < gib) return `${Math.round(bytes / (1024 * 1024))} MiB`
  return `${(bytes / gib).toFixed(1)} GiB`
}

function onUSBFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  usbImgFile.value = input.files?.[0] ?? null
  usbMsg.value = null
  usbErr.value = null
}

function stopUSBPolling() {
  if (usbPollTimer !== null) {
    window.clearInterval(usbPollTimer)
    usbPollTimer = null
  }
}

function handleUSBProgressUpdate(p: BootUSBFlashProgress) {
  usbProgress.value = p
  if (p.active) {
    usbUpdating.value = true
    return
  }
  stopUSBPolling()
  usbUpdating.value = false
  if (p.stage === 'completed') {
    usbMsg.value = p.message || 'Boot USB updated cleanly.'
    usbErr.value = null
    emit('refresh')
    void fetchOnlineUpdate(true)
  } else if (p.stage === 'failed' && p.error) {
    usbErr.value = p.error
  }
}

async function pollUSBProgressOnce() {
  try {
    const res = await fetch('/api/v1/system/boot-usb/progress', { cache: 'no-store' })
    if (!res.ok) return
    const p = (await res.json()) as BootUSBFlashProgress
    if (p && p.stage) {
      handleUSBProgressUpdate(p)
    }
  } catch {
    // Ignore transient polling failure.
  }
}

function startUSBPolling() {
  if (usbPollTimer !== null) return
  usbPollTimer = window.setInterval(() => {
    void pollUSBProgressOnce()
  }, 400)
}

const usbStepIndex = computed(() => {
  switch (usbProgress.value?.stage) {
    case 'uploading':
      return 0
    case 'decompressing':
    case 'verifying_image':
      return 1
    case 'flashing':
      return 2
    case 'verifying_flash':
    case 'syncing_metadata':
    case 'completed':
      return 3
    default:
      return 0
  }
})

async function applyBootUSBUpdate() {
  const file = usbImgFile.value
  if (!file || usbUpdating.value) return
  usbUpdating.value = true
  usbMsg.value = null
  usbErr.value = null
  usbProgress.value = {
    active: true,
    stage: 'uploading',
    stage_label: 'Uploading Boot USB image...',
    filename: file.name,
    written_bytes: 0,
    total_bytes: file.size,
    percent: 0,
    speed_bps: 0,
    eta_sec: 0,
  }
  try {
    const fd = new FormData()
    fd.append('image', file)
    await new Promise<void>((resolve, reject) => {
      const xhr = new XMLHttpRequest()
      xhr.open('POST', '/api/v1/system/boot-usb/update?async=1')
      const startedAt = Date.now()
      xhr.upload.onprogress = (ev) => {
        if (!ev.lengthComputable || ev.total <= 0) return
        const pct = Math.min(100, Math.round((ev.loaded * 100) / ev.total))
        const elapsed = Math.max(0.1, (Date.now() - startedAt) / 1000)
        const speed = Math.round(ev.loaded / elapsed)
        const eta = speed > 0 && ev.loaded < ev.total ? Math.round((ev.total - ev.loaded) / speed) : 0
        usbProgress.value = {
          active: true,
          stage: 'uploading',
          stage_label: 'Uploading Boot USB image...',
          filename: file.name,
          written_bytes: ev.loaded,
          total_bytes: ev.total,
          percent: pct,
          speed_bps: speed,
          eta_sec: eta,
        }
      }
      xhr.onload = () => {
        let payload: BootUSBFlashProgress & { error?: string; message?: string } = {
          active: false,
          stage: '',
          written_bytes: 0,
          total_bytes: 0,
          percent: 0,
          speed_bps: 0,
          eta_sec: 0,
        }
        try {
          payload = JSON.parse(xhr.responseText || '{}')
        } catch {
          // ignore
        }
        if (xhr.status < 200 || xhr.status >= 300) {
          reject(new Error(payload.error || `Boot USB HTTP ${xhr.status}`))
          return
        }
        if (payload.stage) {
          handleUSBProgressUpdate(payload)
        }
        if (xhr.status === 202 || payload.active) {
          startUSBPolling()
        } else if (payload.message) {
          usbMsg.value = payload.message
          usbUpdating.value = false
          emit('refresh')
          void fetchOnlineUpdate(true)
        }
        resolve()
      }
      xhr.onerror = () => reject(new Error('Network error while uploading Boot USB image'))
      xhr.send(fd)
    })
  } catch (err) {
    stopUSBPolling()
    usbUpdating.value = false
    usbProgress.value = null
    usbErr.value = err instanceof Error ? err.message : 'Boot USB update failed'
  }
}

async function fetchOnlineUpdate(silent = false) {
  if (!silent) onlineLoading.value = true
  try {
    const res = await fetch('/api/v1/system/update/online')
    if (!res.ok) return
    const st = (await res.json()) as OnlineUpdateStatus
    const prevState = onlineUpdate.value?.download?.state
    onlineUpdate.value = st
    const dlState = st.download?.state
    if (isOnlineDownloadActive(st.download)) {
      startOnlinePolling()
    } else {
      stopOnlinePolling()
      if (prevState && prevState !== 'completed' && dlState === 'completed') {
        emit('refresh')
      }
    }
  } catch {
    // Ignore transient failure.
  } finally {
    if (!silent) onlineLoading.value = false
  }
}

async function toggleOnlineCheck(enabled: boolean) {
  onlineError.value = null
  try {
    const channel = onlineUpdate.value?.config.channel || 'stable'
    const res = await fetch('/api/v1/system/update/online/config', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled, channel }),
    })
    const payload = await res.json()
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    onlineUpdate.value = payload as OnlineUpdateStatus
  } catch (err) {
    onlineError.value = err instanceof Error ? err.message : 'Failed to update online check settings'
  }
}

async function checkOnlineUpdateNow() {
  onlineChecking.value = true
  onlineError.value = null
  try {
    const res = await fetch('/api/v1/system/update/online/check', { method: 'POST' })
    const payload = (await res.json()) as OnlineUpdateStatus & { error?: string; status?: OnlineUpdateStatus }
    if (!res.ok) {
      if (payload.status) onlineUpdate.value = payload.status
      throw new Error(payload.error || `HTTP ${res.status}`)
    }
    onlineUpdate.value = payload
  } catch (err) {
    onlineError.value = err instanceof Error ? err.message : 'Online update check failed'
  } finally {
    onlineChecking.value = false
  }
}

async function downloadAndStageOS() {
  onlineError.value = null
  confirmOnlineOS.value = false
  clearPendingMsg.value = null
  try {
    const res = await fetch('/api/v1/system/update/online/download-os', { method: 'POST' })
    const payload = await res.json()
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    onlineUpdate.value = payload as OnlineUpdateStatus
    startOnlinePolling()
  } catch (err) {
    onlineError.value = err instanceof Error ? err.message : 'Failed to start OS download'
  }
}

async function downloadAndFlashBootUSB() {
  onlineError.value = null
  try {
    const res = await fetch('/api/v1/system/update/online/download-boot-usb', { method: 'POST' })
    const payload = await res.json()
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    onlineUpdate.value = payload as OnlineUpdateStatus
    startOnlinePolling()
  } catch (err) {
    onlineError.value = err instanceof Error ? err.message : 'Failed to start Boot USB download'
  }
}

async function downloadAllUpdates() {
  onlineError.value = null
  confirmOnlineOS.value = false
  clearPendingMsg.value = null
  try {
    const res = await fetch('/api/v1/system/update/online/download-all', { method: 'POST' })
    const payload = await res.json()
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    onlineUpdate.value = payload as OnlineUpdateStatus
    startOnlinePolling()
  } catch (err) {
    onlineError.value = err instanceof Error ? err.message : 'Failed to start combined Boot USB + OS update'
  }
}

async function clearPendingSlot() {
  clearingPending.value = true
  onlineError.value = null
  clearPendingMsg.value = null
  try {
    const res = await fetch('/api/v1/system/update/pending', { method: 'DELETE' })
    const payload = (await res.json()) as { error?: string; online?: OnlineUpdateStatus }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (payload.online) onlineUpdate.value = payload.online
    confirmClearPending.value = false
    clearPendingMsg.value = 'Pending slot cleared. No update will be applied on reboot.'
    emit('refresh')
  } catch (err) {
    onlineError.value = err instanceof Error ? err.message : 'Failed to clear pending slot'
  } finally {
    clearingPending.value = false
  }
}

async function cancelOnlineDownload() {
  try {
    const res = await fetch('/api/v1/system/update/online/cancel', { method: 'POST' })
    if (res.ok) {
      const payload = (await res.json()) as { status?: OnlineUpdateStatus }
      if (payload.status) onlineUpdate.value = payload.status
    }
  } catch {
    // Ignore transient failure.
  }
}

onMounted(() => {
  if (!props.sysInfo) {
    emit('refresh')
  }
  liveTickerTimer = window.setInterval(() => {
    liveTickNowMs.value = Date.now()
  }, 1000)
  if (activeSection.value === 'services') {
    void fetchServices()
    servicesPollTimer = window.setInterval(() => {
      void fetchServices(true)
    }, 10000)
  } else if (activeSection.value === 'info-center') {
    startInfoPolling()
  } else if (activeSection.value === 'update') {
    void fetchOnlineUpdate()
  }
  unsubUpdateEvent = onServerEvent('system.update', (payload) => {
    if (payload && typeof payload === 'object') {
      const st = payload as OnlineUpdateStatus
      onlineUpdate.value = st
      if (st.download?.state === 'completed') {
        emit('refresh')
      }
    }
  })
  unsubUSBProgressEvent = onServerEvent('system.boot_usb_progress', (payload) => {
    if (payload && typeof payload === 'object') {
      handleUSBProgressUpdate(payload as BootUSBFlashProgress)
    }
  })
})

onBeforeUnmount(() => {
  stopServicesPolling()
  stopInfoPolling()
  stopOnlinePolling()
  stopUSBPolling()
  if (unsubUpdateEvent) {
    unsubUpdateEvent()
    unsubUpdateEvent = null
  }
  if (unsubUSBProgressEvent) {
    unsubUSBProgressEvent()
    unsubUSBProgressEvent = null
  }
  if (liveTickerTimer !== null) {
    window.clearInterval(liveTickerTimer)
    liveTickerTimer = null
  }
})
</script>

<template>
  <div class="flex h-full bg-slate-900 text-slate-100">
    <!-- Left Category Tree -->
    <aside class="w-56 shrink-0 border-r border-slate-800 bg-slate-950/60 flex flex-col">
      <div class="p-3 border-b border-slate-800">
        <div class="relative">
          <Search class="h-3.5 w-3.5 text-slate-500 absolute left-2.5 top-2" />
          <input
            v-model="filterText"
            type="text"
            placeholder="Filter settings..."
            class="w-full rounded-lg border border-slate-800 bg-slate-900 pl-8 pr-2.5 py-1 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
          />
        </div>
      </div>

      <nav class="flex-1 overflow-y-auto p-2 space-y-3">
        <div v-for="grp in groups" :key="grp">
          <div class="px-2 py-1 text-[10px] font-semibold uppercase tracking-wider text-slate-500">{{ grp }}</div>
          <button
            v-for="item in filteredItems.filter((i) => i.group === grp)"
            :key="item.id"
            type="button"
            class="w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs transition"
            :class="activeSection === item.id ? 'bg-sky-600/20 text-sky-200 font-medium' : 'text-slate-300 hover:bg-slate-800/50'"
            @click="selectSection(item.id)"
          >
            <span class="flex items-center gap-2 truncate">
              <component :is="item.icon" class="h-3.5 w-3.5 shrink-0 text-slate-400" />
              <span class="truncate">{{ item.label }}</span>
            </span>
            <span v-if="!item.live" class="text-[9px] rounded bg-slate-800 px-1 py-0.5 text-slate-500">Planned</span>
          </button>
        </div>
      </nav>

      <div class="p-2 border-t border-slate-800">
        <button
          type="button"
          class="flex w-full items-center justify-between rounded-lg border border-slate-800 bg-slate-900/80 px-3 py-2 text-xs font-medium text-slate-200 hover:bg-slate-800 cursor-pointer"
          @click="emit('open-app', 'system-tasks', 'system')"
        >
          <span class="flex items-center gap-2">
            <PuqLoader v-if="activeSystemTaskCount > 0" variant="spinner" size="xs" />
            <History v-else class="h-3.5 w-3.5 text-sky-400" />
            <span>Task Queue</span>
          </span>
          <span
            v-if="activeSystemTaskCount > 0"
            class="rounded-full bg-[#0077e6] px-1.5 py-0.5 text-[10px] font-bold text-white"
          >
            {{ activeSystemTaskCount }}
          </span>
        </button>
      </div>
    </aside>

    <!-- Main Content -->
    <div class="flex-1 min-w-0 overflow-y-auto flex flex-col">
      <!-- Info Center (Default landing page & first item in System) -->
      <div v-if="activeSection === 'info-center'" class="relative flex-1 min-h-full p-5 flex flex-col space-y-4">
        <WindowLoaderOverlay :loading="!sysInfo" label="Loading system information..." />
        <div class="flex items-center justify-between border-b border-slate-800 pb-3">
          <div class="flex gap-2">
            <button
              v-for="tab in (['general', 'network', 'storage', 'service'] as const)"
              :key="tab"
              type="button"
              class="rounded-lg px-3 py-1.5 text-xs font-medium capitalize"
              :class="infoTab === tab ? 'bg-sky-600 text-white' : 'bg-slate-800/70 text-slate-300 hover:bg-slate-700'"
              @click="infoTab = tab"
            >
              {{ tab }}
            </button>
          </div>
          <span class="inline-flex items-center gap-1.5 rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-0.5 text-[11px] font-medium text-emerald-400">
            <span class="h-1.5 w-1.5 rounded-full bg-emerald-400 animate-pulse" />
            Live
          </span>
        </div>

        <div
          v-if="state.is_admin && (storageOverview?.location_warnings || []).length > 0"
          class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 flex flex-wrap items-center justify-between gap-3 text-xs"
        >
          <div class="flex items-start gap-2.5 min-w-0 flex-1">
            <AlertTriangle class="h-4 w-4 shrink-0 text-amber-400 mt-0.5" />
            <div class="space-y-0.5 min-w-0">
              <div class="font-semibold text-amber-200">
                Storage Locations require configuration ({{ storageOverview?.location_warnings?.length }})
              </div>
              <p class="text-[11px] text-amber-100/85">
                {{
                  (storageOverview?.location_warnings || [])
                    .map((w) => `${w.label} (${w.subvolume})`)
                    .join(', ')
                }}
                {{ (storageOverview?.location_warnings?.length || 0) === 1 ? 'is' : 'are' }} not configured yet.
              </p>
            </div>
          </div>
          <button
            type="button"
            class="rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer shrink-0"
            @click="selectSection('storage-locations')"
          >
            Configure Storage Locations
          </button>
        </div>

        <div v-if="infoTab === 'general'" class="space-y-3 text-xs">
          <div class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-950/60 px-4 py-3">
            <PuqLogo variant="lockup" surface="auto" class="h-9" />
            <div class="text-right font-mono text-[11px] text-slate-400">
              <div class="text-slate-200 font-semibold">{{ state.hostname }}</div>
              <div>PUQ-NAS v{{ state.os_version }} &middot; {{ state.running_slot }}</div>
            </div>
          </div>
          <div class="grid gap-3 sm:grid-cols-2">
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
              <div class="font-semibold text-slate-300 uppercase tracking-wider">Basic Information</div>
              <div class="flex justify-between items-center gap-2">
                <span class="text-slate-400">Server Name</span>
                <span class="font-mono flex items-center gap-2">
                  {{ state.hostname }}
                  <button type="button" class="text-[11px] text-sky-400 hover:underline cursor-pointer" @click="selectSection('network')">(Edit)</button>
                </span>
              </div>
              <div class="flex justify-between"><span class="text-slate-400">Node ID</span><span class="font-mono">{{ state.node_id }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">PUQ-NAS Version</span><span class="font-mono text-sky-300">{{ state.os_version }} ({{ state.running_slot }}{{ state.md0_ro ? ', md0 RO' : '' }})</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Boot USB Version</span><span class="font-mono">{{ state.boot_version }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Kernel</span><span class="font-mono">{{ sysInfo?.kernel_release || '-' }}</span></div>
              <div v-if="sysInfo?.bios_version" class="flex justify-between"><span class="text-slate-400">BIOS</span><span class="font-mono">{{ sysInfo.bios_version }}</span></div>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
              <div class="font-semibold text-slate-300 uppercase tracking-wider">Hardware</div>
              <div v-if="sysInfo?.serial_number" class="flex justify-between gap-2"><span class="text-slate-400 shrink-0">Serial Number</span><span class="font-mono truncate">{{ sysInfo.serial_number }}</span></div>
              <div class="flex justify-between gap-2"><span class="text-slate-400 shrink-0">Model Name</span><span class="font-mono truncate" :title="hardwareDisplayName">{{ hardwareDisplayName }}</span></div>
              <div v-if="sysInfo?.board_name" class="flex justify-between gap-2"><span class="text-slate-400 shrink-0">Motherboard</span><span class="font-mono truncate" :title="`${sysInfo.board_vendor || ''} ${sysInfo.board_name}`.trim()">{{ [sysInfo.board_vendor, sysInfo.board_name].filter(Boolean).join(' ') }}</span></div>
              <div class="flex justify-between gap-2"><span class="text-slate-400 shrink-0">CPU</span><span class="font-mono truncate" :title="sysInfo?.cpu_model || '-'">{{ sysInfo?.cpu_model || '-' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">CPU Clock Rate</span><span class="font-mono">{{ formatCPUClock(sysInfo?.cpu_clock_mhz) }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">CPU Cores</span><span class="font-mono">{{ sysInfo?.cpu_cores ?? '-' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Total Physical Memory</span><span class="font-mono">{{ formatMemoryGiB(sysInfo) }}</span></div>
              <div class="flex justify-between items-center">
                <span class="text-slate-400">Thermal Status</span>
                <span class="inline-flex items-center gap-1.5 font-mono" :class="sysInfo?.thermal_status === 'Critical' ? 'text-rose-400' : sysInfo?.thermal_status === 'Warning' ? 'text-amber-300' : 'text-emerald-300'">
                  <span class="h-2 w-2 rounded-full" :class="sysInfo?.thermal_status === 'Critical' ? 'bg-rose-400' : sysInfo?.thermal_status === 'Warning' ? 'bg-amber-300' : 'bg-emerald-400'" />
                  {{ sysInfo?.thermal_status || 'Normal' }}<template v-if="(sysInfo?.cpu_temp_c || 0) > 0"> ({{ Math.round(sysInfo!.cpu_temp_c!) }} °C)</template>
                </span>
              </div>
              <div class="flex justify-between"><span class="text-slate-400">Fan Speed Mode</span><span class="font-mono">{{ sysInfo?.fan_speed_mode || 'Auto' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Encrypted Swap</span><span class="font-mono text-emerald-300">{{ state.swap_active ? 'md1 Active (2 GiB)' : 'Inactive' }}</span></div>
            </div>
          </div>

          <div class="grid gap-3 sm:grid-cols-2">
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
              <div class="font-semibold text-slate-300 uppercase tracking-wider">Time</div>
              <div class="flex justify-between"><span class="text-slate-400">NTP Server</span><span class="font-mono">{{ sysInfo?.ntp_server || 'pool.ntp.org' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Time Zone</span><span class="font-mono">{{ sysInfo?.timezone || 'UTC' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">System Time</span><span class="font-mono">{{ liveSystemTime }}</span></div>
              <div class="flex justify-between gap-2"><span class="text-slate-400 shrink-0">Uptime</span><span class="font-mono text-right">{{ sysInfo ? formatUptimeLong(liveUptimeSeconds) : '-' }}</span></div>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
              <div class="font-semibold text-slate-300 uppercase tracking-wider">USB Devices</div>
              <div v-if="(sysInfo?.usb_devices || []).length === 0" class="text-slate-500">No external USB peripherals detected.</div>
              <div v-else class="space-y-1.5 max-h-28 overflow-y-auto">
                <div v-for="u in sysInfo?.usb_devices || []" :key="u.bus_path" class="flex justify-between gap-2">
                  <span class="truncate text-slate-200" :title="`${u.manufacturer || ''} ${u.product}`.trim()">{{ [u.manufacturer, u.product].filter(Boolean).join(' ') }}</span>
                  <span class="font-mono text-[11px] text-slate-400 shrink-0">{{ u.vendor_id }}:{{ u.product_id }}</span>
                </div>
              </div>
            </div>
          </div>

          <div v-if="bootUSBDisk" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
            <div class="flex items-center justify-between gap-2">
              <div class="font-semibold text-slate-300 uppercase tracking-wider">Boot USB Media (Read-Only)</div>
              <button
                type="button"
                class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1 text-[11px] font-medium text-sky-300 hover:bg-slate-800"
                @click="activeSection = 'update'"
              >
                Update in Update &amp; Restore
              </button>
            </div>
            <div class="grid gap-x-6 gap-y-1.5 sm:grid-cols-3">
              <div class="flex justify-between"><span class="text-slate-400">Device</span><span class="font-mono">{{ bootUSBDisk.dev_path }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Model</span><span class="font-mono truncate" :title="`${bootUSBDisk.vendor} ${bootUSBDisk.model}`.trim()">{{ `${bootUSBDisk.vendor} ${bootUSBDisk.model}`.trim() || 'Boot USB' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Capacity</span><span class="font-mono">{{ formatSize(bootUSBDisk.size_bytes) }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Boot Version</span><span class="font-mono">{{ state.boot_version }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Serial</span><span class="font-mono truncate" :title="bootUSBDisk.serial || ''">{{ bootUSBDisk.serial || '—' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Physical Path</span><span class="font-mono truncate" :title="bootUSBDisk.by_path">{{ bootUSBDisk.path_label || bootUSBDisk.by_path }}</span></div>
            </div>
          </div>
        </div>

        <div v-else-if="infoTab === 'network'" class="space-y-3 text-xs">
          <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
            <div class="font-semibold text-slate-300 uppercase tracking-wider">Basic Information</div>
            <div class="grid gap-x-6 gap-y-1.5 sm:grid-cols-2">
              <div class="flex justify-between"><span class="text-slate-400">Server Name</span><span class="font-mono">{{ state.hostname }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">DNS</span><span class="font-mono">{{ sysInfo?.dns_servers?.length ? sysInfo.dns_servers.join(', ') : '—' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Default Gateway</span><span class="font-mono">{{ sysInfo?.default_gateway || '—' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Workgroup</span><span class="font-mono">{{ sysInfo?.workgroup || 'WORKGROUP' }}</span></div>
            </div>
          </div>

          <div v-for="nic in sysInfo?.interfaces || []" :key="nic.name" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
            <div class="flex items-center justify-between">
              <span class="font-mono font-semibold text-slate-200">{{ nic.name }}</span>
              <span class="rounded px-2 py-0.5 text-[11px]" :class="nic.state === 'up' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'">
                {{ nic.state === 'up' ? 'Connected' : 'Disconnected' }}
              </span>
            </div>
            <div class="grid gap-x-6 gap-y-1.5 sm:grid-cols-2">
              <div class="flex justify-between"><span class="text-slate-400">MAC Address</span><span class="font-mono">{{ nic.mac || '—' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">IP Address</span><span class="font-mono text-sky-300">{{ nic.ipv4?.length ? nic.ipv4.join(', ') : '—' }} <span v-if="nic.method" class="text-slate-400">({{ nic.method }})</span></span></div>
              <div class="flex justify-between"><span class="text-slate-400">Subnet Mask</span><span class="font-mono">{{ nic.subnet_mask || '—' }}</span></div>
              <div class="flex justify-between"><span class="text-slate-400">Network Status</span><span class="font-mono">{{ nic.speed_mbps > 0 ? `${nic.speed_mbps} Mbps` : 'Auto' }}, {{ nic.duplex ? `${nic.duplex} duplex` : 'Full duplex' }}, MTU {{ nic.mtu }}</span></div>
              <div v-if="nic.ipv6?.length" class="flex justify-between sm:col-span-2"><span class="text-slate-400">IPv6 Address</span><span class="font-mono">{{ nic.ipv6.join(', ') }}</span></div>
            </div>
          </div>
        </div>

        <div v-else-if="infoTab === 'storage'" class="space-y-4 text-xs">
          <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
            <div class="px-4 py-2.5 border-b border-slate-800 font-semibold text-slate-300 uppercase tracking-wider">Volume</div>
            <table class="w-full text-left">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr>
                  <th class="px-4 py-2">Name</th>
                  <th class="px-4 py-2">Description</th>
                  <th class="px-4 py-2">Used Capacity (%)</th>
                  <th class="px-4 py-2">Used</th>
                  <th class="px-4 py-2">Total</th>
                  <th class="px-4 py-2">Status</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/80">
                <tr v-if="(storageOverview?.volumes || []).length === 0">
                  <td colspan="6" class="px-4 py-3 text-slate-500">No volumes created yet.</td>
                </tr>
                <tr v-for="vol in storageOverview?.volumes || []" :key="vol.id">
                  <td class="px-4 py-2 font-medium text-slate-100">{{ vol.name }}</td>
                  <td class="px-4 py-2 text-slate-400">{{ vol.description || '—' }}</td>
                  <td class="px-4 py-2 min-w-[140px]">
                    <div class="flex items-center gap-2">
                      <div class="h-1.5 flex-1 rounded-full bg-slate-800 overflow-hidden">
                        <div class="h-full bg-sky-500" :style="{ width: `${vol.total_bytes > 0 ? Math.min(100, Math.round((vol.used_bytes / vol.total_bytes) * 100)) : 0}%` }" />
                      </div>
                      <span class="font-mono text-[11px] w-9 text-right">{{ vol.total_bytes > 0 ? Math.round((vol.used_bytes / vol.total_bytes) * 100) : 0 }}%</span>
                    </div>
                  </td>
                  <td class="px-4 py-2 font-mono whitespace-nowrap">{{ formatSize(vol.used_bytes) }}</td>
                  <td class="px-4 py-2 font-mono whitespace-nowrap">{{ formatSize(vol.total_bytes || vol.size_bytes) }}</td>
                  <td class="px-4 py-2"><span class="rounded px-1.5 py-0.5 bg-emerald-500/15 text-emerald-300">{{ vol.state || 'healthy' }}</span></td>
                </tr>
              </tbody>
            </table>
          </div>

          <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
            <div class="px-4 py-2.5 border-b border-slate-800 font-semibold text-slate-300 uppercase tracking-wider">Drive</div>
            <table class="w-full text-left">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr>
                  <th class="px-4 py-2">Drive ID</th>
                  <th class="px-4 py-2">Model</th>
                  <th class="px-4 py-2">Temperature</th>
                  <th class="px-4 py-2">Drive Size</th>
                  <th class="px-4 py-2">Status</th>
                  <th class="px-4 py-2">Allocation Role</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/80">
                <tr v-for="(d, idx) in nonBootDisks" :key="d.name">
                  <td class="px-4 py-2 whitespace-nowrap">
                    <span class="font-semibold text-slate-100">{{ infoDriveLabel(d, idx) }}</span>
                    <span class="ml-1.5 font-mono text-[11px] text-slate-400">({{ d.dev_path }})</span>
                  </td>
                  <td class="px-4 py-2 text-slate-300 max-w-[180px] truncate" :title="`${d.vendor} ${d.model}`.trim()">{{ `${d.vendor} ${d.model}`.trim() || d.media_type }}</td>
                  <td class="px-4 py-2 font-mono whitespace-nowrap">{{ formatTemp(storageDisks.find((sd) => sd.dev_path === d.dev_path)?.temp_celsius ?? d.temp_celsius) }}</td>
                  <td class="px-4 py-2 font-mono whitespace-nowrap">{{ formatSize(d.size_bytes) }}</td>
                  <td class="px-4 py-2">
                    <span class="rounded px-1.5 py-0.5 bg-emerald-500/15 text-emerald-300">
                      {{ storageDisks.find((sd) => sd.dev_path === d.dev_path)?.status || 'Healthy' }}
                    </span>
                  </td>
                  <td class="px-4 py-2 text-slate-300">{{ storageDisks.find((sd) => sd.dev_path === d.dev_path)?.allocation_role || 'Not Initialized' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div v-else class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
          <table class="w-full text-left text-xs">
            <thead class="bg-slate-900 text-slate-400 uppercase">
              <tr>
                <th class="px-4 py-2.5">Enabled Service</th>
                <th class="px-4 py-2.5">Protocol</th>
                <th class="px-4 py-2.5">Local Port</th>
                <th class="px-4 py-2.5">Status</th>
                <th class="px-4 py-2.5">Allow through firewall</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/80">
              <tr v-for="svc in sysInfo?.services || []" :key="svc.name">
                <td class="px-4 py-2.5 font-medium">{{ svc.name }}</td>
                <td class="px-4 py-2.5 font-mono text-slate-400">{{ svc.protocol }}</td>
                <td class="px-4 py-2.5 font-mono">{{ svc.port }}</td>
                <td class="px-4 py-2.5">
                  <span class="rounded px-1.5 py-0.5" :class="svc.enabled ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'">
                    {{ svc.enabled ? 'Active' : 'Disabled' }}
                  </span>
                </td>
                <td class="px-4 py-2.5">
                  <span class="rounded px-1.5 py-0.5" :class="svc.firewall_status === 'Blocked' ? 'bg-rose-500/15 text-rose-300' : 'bg-emerald-500/15 text-emerald-300'">
                    {{ svc.firewall_status || 'Allowed' }}
                  </span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Network (TASK-009) -->
      <div v-else-if="activeSection === 'network'" class="flex-1 min-h-full flex flex-col">
        <NetworkPanel @refresh="emit('refresh')" />
      </div>

      <!-- Remote Storage -->
      <div v-else-if="activeSection === 'remote-storage'" class="flex-1 min-h-full flex flex-col">
        <RemoteStoragePanel />
      </div>

      <!-- Security (TASK-016) -->
      <div v-else-if="activeSection === 'security'" class="flex-1 min-h-full flex flex-col">
        <SecurityPanel @refresh="emit('refresh')" />
      </div>

      <!-- Terminal & SNMP (TASK-012) -->
      <div v-else-if="activeSection === 'terminal'" class="flex-1 min-h-full flex flex-col">
        <TerminalSNMPPanel />
      </div>

      <!-- Notification (TASK-014) -->
      <div v-else-if="activeSection === 'notification'" class="flex-1 min-h-full flex flex-col">
        <NotificationSettingsPanel @open-section="selectSection" />
      </div>

      <!-- Update & Restore -->
      <div v-else-if="activeSection === 'update'" class="relative flex-1 min-h-full p-5 pb-8 flex flex-col space-y-4">
        <div class="grid gap-3 sm:grid-cols-2 text-xs">
          <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-1.5">
            <div class="flex items-center gap-2 font-semibold text-slate-200">
              <HardDrive class="h-4 w-4 text-sky-400" />
              <span>A/B System Slots</span>
            </div>
            <div class="flex justify-between"><span class="text-slate-400">Running Slot</span><span class="font-mono text-sky-300">{{ state.running_slot }}</span></div>
            <div class="flex justify-between"><span class="text-slate-400">Active Slot</span><span class="font-mono">{{ state.active_slot }}</span></div>
            <div class="flex items-center justify-between gap-2">
              <span class="text-slate-400">Pending Slot</span>
              <div class="flex items-center gap-2">
                <span v-if="state.pending_slot" class="font-mono text-amber-300">
                  {{ state.pending_slot }}<template v-if="state.pending_version || onlineUpdate?.pending_version"> (v{{ state.pending_version || onlineUpdate?.pending_version }})</template>
                </span>
                <span v-else class="font-mono text-slate-500">none</span>
                <template v-if="state.pending_slot">
                  <button
                    v-if="!confirmClearPending"
                    type="button"
                    class="rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[10px] font-medium text-rose-200 hover:bg-rose-500/20"
                    @click="confirmClearPending = true"
                  >
                    Clear Pending
                  </button>
                  <template v-else>
                    <button
                      type="button"
                      :disabled="clearingPending"
                      class="rounded bg-rose-600 px-2 py-0.5 text-[10px] font-semibold text-white hover:bg-rose-500 disabled:opacity-50"
                      @click="clearPendingSlot"
                    >
                      {{ clearingPending ? 'Clearing...' : 'Confirm' }}
                    </button>
                    <button
                      type="button"
                      :disabled="clearingPending"
                      class="rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[10px] text-slate-300 hover:bg-slate-700"
                      @click="confirmClearPending = false"
                    >
                      Cancel
                    </button>
                  </template>
                </template>
              </div>
            </div>
            <div v-if="clearPendingMsg" class="text-[11px] text-emerald-300 pt-1">{{ clearPendingMsg }}</div>
          </div>
          <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-1.5">
            <div class="font-semibold text-slate-200">Installed Versions</div>
            <div class="flex justify-between"><span class="text-slate-400">PUQ-NAS OS</span><span class="font-mono text-emerald-300">{{ state.os_version }}</span></div>
            <div class="flex justify-between"><span class="text-slate-400">Boot USB</span><span class="font-mono">{{ state.boot_version }}</span></div>
            <div class="flex justify-between"><span class="text-slate-400">Boot Attempts</span><span class="font-mono">{{ state.boot_attempts }}</span></div>
          </div>
        </div>

        <!-- Online Updates (Manual Only) -->
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <ShieldCheck class="h-4 w-4 text-sky-400" />
              <span class="text-sm font-medium text-slate-100">Online Updates (Manual Only)</span>
              <span
                v-if="onlineUpdate?.update_available && onlineUpdate.latest"
                class="rounded-full border border-amber-400/40 bg-amber-500/20 px-2 py-0.5 text-[11px] font-semibold text-amber-200"
              >
                Update Available: v{{ onlineUpdate.latest.version }}
              </span>
              <span
                v-else-if="onlineUpdate?.latest && !onlineUpdate.update_available"
                class="inline-flex items-center gap-1 rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 text-[11px] font-medium text-emerald-300"
              >
                <CheckCircle2 class="h-3 w-3" />
                Up to date
              </span>
            </div>
            <div class="flex items-center gap-2">
              <button
                type="button"
                :disabled="onlineChecking || onlineLoading"
                class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
                @click="checkOnlineUpdateNow"
              >
                <PuqLoader v-if="onlineChecking" variant="spinner" class="h-3.5 w-3.5" />
                <RefreshCw v-else class="h-3.5 w-3.5" />
                {{ onlineChecking ? 'Checking...' : 'Check Now' }}
              </button>
            </div>
          </div>

          <div class="rounded-lg border border-sky-500/30 bg-sky-500/10 px-3 py-2 text-xs text-sky-200">
            {{ onlineUpdate?.policy_notice || 'Automatic OS updates are intentionally disabled. Updates are always reviewed and triggered manually by the administrator.' }}
          </div>

          <div class="flex flex-wrap items-center justify-between gap-3 text-xs text-slate-300">
            <label class="inline-flex items-center gap-2 cursor-pointer">
              <input
                type="checkbox"
                :checked="onlineUpdate?.config.enabled ?? true"
                class="accent-sky-500"
                @change="toggleOnlineCheck(($event.target as HTMLInputElement).checked)"
              />
              <span>Enable periodic online update checks (3&times;/day, staggered)</span>
            </label>
            <div class="text-[11px] text-slate-400 font-mono space-x-3">
              <span v-if="onlineUpdate?.last_checked_at">Last: {{ onlineUpdate.last_checked_at }}</span>
              <span v-if="onlineUpdate?.next_check_at">Next: {{ onlineUpdate.next_check_at }}</span>
            </div>
          </div>

          <div v-if="onlineError || onlineUpdate?.last_error" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
            {{ onlineError || onlineUpdate?.last_error }}
          </div>

          <div v-if="onlineUpdate && !onlineUpdate.latest" class="rounded-lg border border-slate-800 bg-slate-900/60 p-3 space-y-2 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="font-semibold text-slate-200">Boot USB Update Status</span>
              <span class="rounded-full px-2 py-0.5 text-[10px] font-semibold" :class="onlineBootUSBStatusTone">
                {{ onlineBootUSBStatusLabel }}
              </span>
            </div>
            <div class="grid gap-1 sm:grid-cols-2 font-mono text-[11px] text-slate-300">
              <div>Current: {{ onlineUpdate.boot_usb_current_version || onlineUpdate.current_boot_version || state.boot_version || '—' }}</div>
              <div v-if="onlineUpdate.boot_usb_device">Device: {{ onlineUpdate.boot_usb_device }}</div>
              <div v-if="onlineUpdate.boot_usb_min_required">Minimum required: {{ onlineUpdate.boot_usb_min_required }}</div>
            </div>
          </div>

          <div v-if="onlineUpdate?.latest" class="rounded-lg border border-slate-800 bg-slate-900/60 p-3 space-y-2.5 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="space-x-2">
                <span class="font-semibold text-slate-100">Latest Release: v{{ onlineUpdate.latest.version }}</span>
                <span class="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-300">{{ onlineUpdate.latest.channel }}</span>
                <span
                  class="rounded px-1.5 py-0.5 font-mono text-[10px]"
                  :class="onlineUpdate.signature_verified ? 'bg-emerald-500/15 text-emerald-300' : 'bg-rose-500/15 text-rose-300'"
                >
                  {{ onlineUpdate.signature_verified ? 'Ed25519 Signed' : 'Signature Unverified' }}
                </span>
              </div>
              <button
                type="button"
                class="text-sky-400 hover:underline text-[11px]"
                @click="showReleaseNotes = !showReleaseNotes"
              >
                {{ showReleaseNotes ? 'Hide Release Notes' : 'Release Notes' }}
              </button>
            </div>

            <pre v-if="showReleaseNotes && onlineUpdate.latest.changelog" class="max-h-64 overflow-y-auto rounded-lg border border-slate-800 bg-slate-950 p-2.5 text-[11px] text-slate-300 whitespace-pre-wrap font-sans">{{ onlineUpdate.latest.changelog }}</pre>

            <div
              v-if="onlineDownloadActive && onlineUpdate.download"
              class="space-y-1.5 rounded-lg border border-slate-800 bg-slate-950 p-2.5"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="inline-flex items-center gap-2 font-medium text-sky-300">
                  <PuqLoader variant="wave" class="h-6 w-6" />
                  <span>{{ onlineDownloadStageLabel }}</span>
                </span>
                <div class="flex items-center gap-2">
                  <span class="font-mono text-slate-300">
                    {{ onlineUpdate.download.percent }}% &middot; {{ (onlineUpdate.download.downloaded_bytes / (1024 * 1024)).toFixed(1) }} / {{ (onlineUpdate.download.total_bytes / (1024 * 1024)).toFixed(1) }} MiB
                    <template v-if="onlineUpdate.download.speed_bps > 0 && (onlineUpdate.download.state === 'downloading' || onlineUpdate.download.state === 'flashing')">
                      &middot; {{ (onlineUpdate.download.speed_bps / (1024 * 1024)).toFixed(2) }} MB/s
                    </template>
                    <template v-if="onlineUpdate.download.eta_sec > 0 && (onlineUpdate.download.state === 'downloading' || onlineUpdate.download.state === 'flashing')">
                      &middot; ETA {{ Math.floor(Math.max(0, Math.floor(onlineUpdate.download.eta_sec)) / 60) }}m {{ Math.max(0, Math.floor(onlineUpdate.download.eta_sec)) % 60 }}s
                    </template>
                  </span>
                  <button v-if="onlineDownloadCancellable" type="button" class="text-rose-300 hover:text-rose-200" title="Cancel download" @click="cancelOnlineDownload">
                    <X class="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
              <div class="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
                <div class="h-full bg-sky-500 transition-all duration-150" :style="{ width: `${onlineUpdate.download.percent}%` }" />
              </div>
            </div>
            <div v-else-if="onlineUpdate.download?.state === 'failed' && onlineUpdate.download.error" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2 text-rose-200">
              {{ onlineUpdate.download.error }}
            </div>
            <div v-else-if="onlineUpdate.download?.state === 'completed'" class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 p-2 text-emerald-200">
              {{
                onlineUpdate.download.operation === 'boot_usb'
                  ? 'Boot USB image downloaded, verified, and flashed.'
                  : onlineUpdate.download.operation === 'combined_os_bundle'
                    ? 'Boot USB updated and OS update staged to pending slot. Reboot manually when ready.'
                    : 'OS update downloaded, verified, and staged to pending slot. Reboot manually when ready.'
              }}
            </div>

            <div class="rounded-lg border border-slate-800 bg-slate-900/60 p-3 space-y-2 text-xs">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="font-semibold text-slate-200">Boot USB Update Status</span>
                <span class="rounded-full px-2 py-0.5 text-[10px] font-semibold" :class="onlineBootUSBStatusTone">
                  {{ onlineBootUSBStatusLabel }}
                </span>
              </div>
              <div class="grid gap-1 sm:grid-cols-2 font-mono text-[11px] text-slate-300">
                <div>Current: {{ onlineUpdate.boot_usb_current_version || onlineUpdate.current_boot_version || state.boot_version || '—' }}</div>
                <div>Available: {{ onlineUpdate.boot_usb_latest_version || onlineUpdate.latest.boot_usb?.version || '—' }}</div>
                <div v-if="onlineUpdate.boot_usb_min_required">Minimum required: {{ onlineUpdate.boot_usb_min_required }}</div>
                <div v-if="onlineUpdate.boot_usb_device">Device: {{ onlineUpdate.boot_usb_device }}</div>
              </div>
              <div v-if="onlineUpdate.boot_usb_status === 'read_only'" class="text-[11px] text-amber-300">
                Boot USB is read-only media; in-place flashing is not available.
              </div>
              <div v-if="onlineUpdate.latest.boot_usb" class="text-[11px] text-slate-400">
                Image: <span class="font-mono">{{ onlineUpdate.latest.boot_usb.filename }}</span> ({{ formatSize(onlineUpdate.latest.boot_usb.size_bytes) }})
              </div>
            </div>

            <div class="flex flex-wrap items-center gap-2 pt-1">
              <button
                v-if="onlineUpdate.update_available && onlineUpdate.boot_usb_update_available && onlineUpdate.latest.os_bundle && onlineUpdate.latest.boot_usb && !onlineUpdate.boot_usb_read_only && onlineUpdate.boot_usb_status !== 'no_boot_usb'"
                type="button"
                :disabled="!onlineUpdate.signature_verified || onlineDownloadActive"
                class="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-40"
                @click="downloadAllUpdates"
              >
                <Download class="h-3.5 w-3.5" />
                Download &amp; Update Boot USB (v{{ onlineUpdate.latest.boot_usb.version }}) + OS (v{{ onlineUpdate.latest.version }})
              </button>

              <template v-if="onlineUpdate.update_available && onlineUpdate.latest.os_bundle">
                <button
                  v-if="!confirmOnlineOS"
                  type="button"
                  :disabled="!onlineUpdate.signature_verified || onlineDownloadActive || onlineUpdate.boot_usb_status === 'update_required'"
                  :title="onlineUpdate.boot_usb_status === 'update_required' ? 'Update Boot USB first before staging this OS release' : ''"
                  class="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40"
                  @click="confirmOnlineOS = true"
                >
                  <Download class="h-3.5 w-3.5" />
                  Download &amp; Stage A/B Update ({{ formatSize(onlineUpdate.latest.os_bundle.size_bytes) }})
                </button>
                <div v-else class="flex flex-wrap items-center gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1.5">
                  <span class="text-amber-200">Confirm downloading &amp; staging v{{ onlineUpdate.latest.version }}?</span>
                  <button
                    type="button"
                    class="rounded bg-sky-600 px-2.5 py-1 text-xs font-semibold text-white hover:bg-sky-500"
                    @click="downloadAndStageOS"
                  >
                    Confirm &amp; Stage
                  </button>
                  <button
                    type="button"
                    class="rounded border border-slate-700 bg-slate-800 px-2.5 py-1 text-xs text-slate-200 hover:bg-slate-700"
                    @click="confirmOnlineOS = false"
                  >
                    Cancel
                  </button>
                </div>
              </template>

              <button
                v-if="(onlineUpdate.boot_usb_update_available || onlineUpdate.boot_usb_status === 'update_required' || onlineUpdate.boot_usb_status === 'update_available') && onlineUpdate.latest.boot_usb"
                type="button"
                :disabled="!onlineUpdate.signature_verified || onlineDownloadActive || onlineUpdate.boot_usb_status === 'read_only' || onlineUpdate.boot_usb_status === 'no_boot_usb'"
                class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-semibold text-slate-100 hover:bg-slate-700 disabled:opacity-40"
                @click="downloadAndFlashBootUSB"
              >
                <Download class="h-3.5 w-3.5" />
                <span v-if="onlineUpdate.boot_usb_status === 'update_required'">Update Boot USB (required: v{{ onlineUpdate.latest.boot_usb.version }})</span>
                <span v-else>Download &amp; Update Boot USB (v{{ onlineUpdate.latest.boot_usb.version }})</span>
              </button>
            </div>
          </div>
        </div>

        <ABUpdateWorkflow :state="props.state" @refresh="emit('refresh')" />

        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
          <div class="text-sm font-medium text-slate-200">Update Boot USB Image (Local .img or .img.gz)</div>
          <p class="text-xs text-slate-400">
            Verifies GPT + PUQBOOT partition and refreshes the physical Boot USB drive in-place via <span class="font-mono">puqnas-usb</span>.
          </p>
          <div v-if="usbErr" class="mb-1 rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs leading-relaxed text-rose-200">{{ usbErr }}</div>
          <div v-if="usbProgress && usbProgress.active" class="space-y-2 rounded-lg border border-slate-800 bg-slate-900/70 p-3 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="inline-flex items-center gap-2 font-medium text-sky-300">
                <PuqLoader :variant="usbProgress.stage === 'verifying_image' || usbProgress.stage === 'verifying_flash' ? 'chase' : 'wave'" class="h-6 w-6" />
                <span>{{ usbProgress.stage_label || 'Updating Boot USB...' }}</span>
              </span>
              <span class="font-mono text-slate-300">
                {{ usbProgress.percent }}%
                <template v-if="usbProgress.total_bytes > 0">
                  &middot; {{ (usbProgress.written_bytes / (1024 * 1024)).toFixed(1) }} / {{ (usbProgress.total_bytes / (1024 * 1024)).toFixed(1) }} MiB
                </template>
                <template v-if="usbProgress.speed_bps > 0">
                  &middot; {{ (usbProgress.speed_bps / (1024 * 1024)).toFixed(2) }} MB/s
                </template>
                <template v-if="usbProgress.eta_sec > 0">
                  &middot; ETA {{ Math.floor(usbProgress.eta_sec / 60) }}m {{ usbProgress.eta_sec % 60 }}s
                </template>
              </span>
            </div>
            <div class="h-2 w-full overflow-hidden rounded-full bg-slate-800">
              <div
                class="h-full bg-sky-500 transition-all duration-150"
                :style="{ width: `${usbProgress.stage === 'uploading' || usbProgress.stage === 'flashing' || usbProgress.stage === 'verifying_flash' || usbProgress.stage === 'syncing_metadata' ? Math.max(3, usbProgress.percent) : 100}%` }"
              />
            </div>
            <div class="grid grid-cols-4 gap-1.5 text-[10px] font-medium">
              <span :class="usbStepIndex >= 0 ? 'text-sky-300' : 'text-slate-500'">1. Upload</span>
              <span :class="usbStepIndex >= 1 ? 'text-sky-300' : 'text-slate-500'">2. Verify Image</span>
              <span :class="usbStepIndex >= 2 ? 'text-sky-300' : 'text-slate-500'">3. Write USB</span>
              <span :class="usbStepIndex >= 3 ? 'text-emerald-300' : 'text-slate-500'">4. Verify &amp; Sync</span>
            </div>
          </div>
          <div class="flex flex-wrap items-center gap-3 pt-0.5">
            <input
              type="file"
              accept=".img,.gz,.img.gz"
              :disabled="usbUpdating"
              class="text-xs text-slate-300 file:mr-3 file:rounded-lg file:border-0 file:bg-slate-800 file:px-3 file:py-1.5 file:text-xs file:font-medium file:text-slate-200 hover:file:bg-slate-700"
              @change="onUSBFileChange"
            />
            <button
              type="button"
              :disabled="!usbImgFile || usbUpdating"
              class="inline-flex items-center gap-2 rounded-lg border border-slate-700 bg-slate-800 px-3.5 py-1.5 text-xs font-semibold text-slate-100 hover:bg-slate-700 disabled:opacity-40"
              @click="applyBootUSBUpdate"
            >
              <PuqLoader v-if="usbUpdating" variant="spinner" class="h-3.5 w-3.5" />
              <Upload v-else class="h-3.5 w-3.5" />
              {{ usbUpdating ? 'Verifying & Flashing...' : 'Verify & Update Boot USB' }}
            </button>
          </div>
        </div>
      </div>

      <!-- Services -->
      <div v-else-if="activeSection === 'services'" class="relative flex-1 min-h-full p-5 flex flex-col space-y-3">
        <WindowLoaderOverlay :loading="servicesLoading && servicesList.length === 0" label="Loading system services..." />
        <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2.5">
          <div class="min-w-0">
            <div class="text-sm font-semibold text-slate-100">System Services</div>
            <div class="text-xs text-slate-400">
              Monitor daemon health, resource usage, restart crashed workers, and inspect redacted logs.
            </div>
          </div>
          <div class="flex flex-wrap items-center gap-2 shrink-0">
            <span
              class="rounded-full border px-2 py-0.5 text-[11px] font-medium"
              :class="servicesMode === 'supervised' ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300' : 'border-amber-500/30 bg-amber-500/10 text-amber-300'"
            >
              {{ servicesMode === 'supervised' ? 'Supervisor Active' : 'Standalone Mode' }}
            </span>
            <button
              type="button"
              :disabled="servicesLoading"
              class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
              @click="fetchServices()"
            >
              <PuqLoader v-if="servicesLoading" variant="spinner" class="h-3.5 w-3.5" />
              <RefreshCw v-else class="h-3.5 w-3.5" />
              Refresh
            </button>
          </div>
        </div>

        <div
          v-if="unhealthyServices.length > 0"
          class="flex items-start gap-2.5 rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs text-rose-200"
        >
          <AlertTriangle class="h-4 w-4 shrink-0 text-rose-400 mt-0.5" />
          <div>
            <div class="font-semibold">Service Health Alert</div>
            <div class="text-rose-200/90 mt-0.5">
              {{ unhealthyServices.map((s) => `${s.name} (${serviceStateLabel(s.state)}${s.last_error ? ': ' + s.last_error : ''})`).join('; ') }}
            </div>
          </div>
        </div>

        <div v-if="servicesErr" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
          {{ servicesErr }}
        </div>
        <div v-if="servicesNotice" class="rounded-lg border border-sky-500/40 bg-sky-500/10 p-2.5 text-xs text-sky-200">
          {{ servicesNotice }}
        </div>

        <div
          v-if="pendingStopService"
          class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-100"
        >
          <div>
            <span class="font-semibold">Confirm critical service stop:</span>
            Stopping <span class="font-mono font-semibold">{{ pendingStopService.id }}</span> may disconnect the Web UI or active storage mounts.
          </div>
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1 text-xs text-slate-200 hover:bg-slate-700"
              @click="pendingStopService = null"
            >
              Cancel
            </button>
            <button
              type="button"
              class="rounded-lg bg-rose-600 px-3 py-1 text-xs font-semibold text-white hover:bg-rose-500"
              @click="runServiceAction(pendingStopService, 'stop', true)"
            >
              Confirm Stop
            </button>
          </div>
        </div>

        <div class="space-y-1.5">
          <div
            v-for="svc in servicesList"
            :key="svc.id"
            class="rounded-lg border border-slate-800 bg-slate-950/70 px-3 py-2 space-y-1.5"
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="min-w-0 flex-1 space-y-0.5">
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="text-xs font-semibold text-slate-100">{{ svc.name }}</span>
                  <span class="font-mono text-[11px] text-slate-400">{{ svc.id }}</span>
                  <span class="rounded border px-1.5 py-0 text-[10px] font-medium leading-4" :class="serviceBadgeClass(svc.state)">
                    {{ serviceStateLabel(svc.state) }}
                  </span>
                  <span class="rounded bg-slate-800 px-1.5 py-0 text-[10px] text-slate-300 leading-4">Stage {{ svc.stage }}</span>
                  <span v-if="svc.critical" title="Essential system service (confirmation required to stop)" class="rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0 text-[10px] font-medium text-sky-400 leading-4">Core Service</span>
                </div>
                <p v-if="svc.description" class="text-[11px] text-slate-400 truncate" :title="svc.description">{{ svc.description }}</p>
              </div>

              <div class="flex flex-wrap items-center gap-1 shrink-0">
                <button
                  v-if="servicesMode === 'supervised' && (svc.state === 'stopped' || svc.state === 'failed')"
                  type="button"
                  :disabled="actingServiceId === svc.id"
                  class="inline-flex items-center gap-1 rounded-md bg-emerald-600/90 px-2 py-0.5 text-[11px] font-medium text-white hover:bg-emerald-500 disabled:opacity-40"
                  @click="runServiceAction(svc, 'start')"
                >
                  <PuqLoader v-if="actingServiceId === svc.id" variant="spinner" class="h-3 w-3" />
                  <Play v-else class="h-3 w-3" />
                  Start
                </button>
                <button
                  v-if="servicesMode === 'supervised'"
                  type="button"
                  :disabled="actingServiceId === svc.id"
                  class="inline-flex items-center gap-1 rounded-md border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-40"
                  @click="runServiceAction(svc, 'restart')"
                >
                  <PuqLoader v-if="actingServiceId === svc.id" variant="spinner" class="h-3 w-3" />
                  <RotateCw v-else class="h-3 w-3" />
                  Restart
                </button>
                <button
                  v-if="servicesMode === 'supervised' && svc.state !== 'stopped'"
                  type="button"
                  :disabled="actingServiceId === svc.id"
                  class="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-[11px] font-medium text-rose-200 hover:bg-rose-500/20 disabled:opacity-40"
                  @click="runServiceAction(svc, 'stop')"
                >
                  <PuqLoader v-if="actingServiceId === svc.id" variant="spinner" class="h-3 w-3" />
                  <Square v-else class="h-3 w-3" />
                  Stop
                </button>
                <button
                  type="button"
                  :disabled="logsLoading && selectedLogService === svc.id"
                  class="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] font-medium transition disabled:opacity-50"
                  :class="selectedLogService === svc.id ? 'border-sky-500/50 bg-sky-500/20 text-sky-200' : 'border-slate-700 bg-slate-800/80 text-slate-200 hover:bg-slate-700'"
                  @click="fetchServiceLogs(svc.id)"
                >
                  <PuqLoader v-if="logsLoading && selectedLogService === svc.id" variant="spinner" class="h-3 w-3" />
                  <FileText v-else class="h-3 w-3" />
                  Logs
                </button>
              </div>
            </div>

            <div class="flex flex-wrap items-center gap-x-3 gap-y-0.5 border-t border-slate-800/70 pt-1 text-[11px] text-slate-400">
              <span>PID: <span class="font-mono text-slate-200">{{ svc.pid || '-' }}</span></span>
              <span>Uptime: <span class="font-mono text-slate-200">{{ svc.pid ? formatUptime(liveServiceUptimeSec(svc)) : '-' }}</span></span>
              <span>Memory: <span class="font-mono text-slate-200">{{ svc.rss_bytes > 0 ? formatSize(svc.rss_bytes) : '-' }}</span></span>
              <span>Restarts: <span class="font-mono text-slate-200">{{ svc.restart_count }}</span></span>
              <span>Version: <span class="font-mono text-sky-300">{{ svc.version || state.os_version }}</span></span>
              <span v-if="svc.depends_on?.length">Deps: <span class="font-mono text-slate-300">{{ svc.depends_on.join(', ') }}</span></span>
              <span v-if="svc.health_detail">Health: <span class="font-mono text-slate-300">{{ svc.health_detail }}</span></span>
              <span v-if="svc.last_error" class="text-rose-300 font-mono break-all">Last error: {{ svc.last_error }}</span>
            </div>
          </div>
        </div>

        <!-- Log Viewer -->
        <div v-if="selectedLogService" class="relative rounded-xl border border-slate-800 bg-slate-950/90 p-4 space-y-3 overflow-hidden">
          <WindowLoaderOverlay :loading="logsLoading" label="Loading service logs..." />
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2.5">
            <div class="flex items-center gap-2 text-xs font-semibold text-slate-200">
              <FileText class="h-4 w-4 text-sky-400" />
              <span>Logs: <span class="font-mono text-sky-300">{{ selectedLogService }}</span></span>
            </div>
            <div class="flex flex-wrap items-center gap-2">
              <select
                v-model="logLevelFilter"
                class="rounded-lg border border-slate-700 bg-slate-900 px-2 py-1 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
              >
                <option value="ALL">All Levels</option>
                <option value="ERROR">ERROR</option>
                <option value="WARN">WARN</option>
                <option value="INFO">INFO</option>
              </select>
              <input
                v-model="logTextFilter"
                type="text"
                placeholder="Filter text or X-Request-ID..."
                class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
              />
              <button
                type="button"
                :disabled="logsLoading"
                class="rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1 text-xs text-slate-200 hover:bg-slate-700"
                @click="fetchServiceLogs(selectedLogService)"
              >
                Reload
              </button>
              <button
                type="button"
                class="rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1 text-xs text-slate-400 hover:text-slate-200"
                @click="selectedLogService = null"
              >
                Close
              </button>
            </div>
          </div>

          <div v-if="logsErr" class="text-xs text-rose-300">{{ logsErr }}</div>
          <div class="max-h-72 overflow-y-auto rounded-lg bg-slate-900/90 p-2.5 font-mono text-[11px] space-y-1">
            <div v-if="filteredLogEntries.length === 0" class="text-slate-500 py-4 text-center">
              No matching log entries recorded.
            </div>
            <div
              v-for="entry in filteredLogEntries"
              :key="entry.seq"
              class="flex gap-2 leading-relaxed border-b border-slate-800/40 pb-0.5"
            >
              <span class="text-slate-500 shrink-0">{{ entry.timestamp }}</span>
              <span
                class="shrink-0 font-semibold w-12"
                :class="
                  entry.level === 'ERROR'
                    ? 'text-rose-400'
                    : entry.level === 'WARN'
                      ? 'text-amber-300'
                      : 'text-sky-300'
                "
              >
                {{ entry.level }}
              </span>
              <span class="text-slate-200 break-all">{{ entry.message }}</span>
            </div>
          </div>
        </div>
      </div>

      <!-- Shared Folder -->
      <div v-else-if="activeSection === 'shared-folder'" class="flex-1 min-h-full flex flex-col">
        <SharedFolderPanel />
      </div>

      <!-- File Services (SMB, NFS, FTP/FTPS, SFTP) -->
      <div v-else-if="activeSection === 'file-services'" class="flex-1 min-h-full flex flex-col">
        <FileServicesPanel
          @open-shared-folder="selectSection('shared-folder')"
          @open-log-center="emit('open-app', 'log-center')"
        />
      </div>

      <!-- Storage Locations & Migrator -->
      <div v-else-if="activeSection === 'storage-locations'" class="flex-1 min-h-full flex flex-col">
        <StorageLocationsPanel @open-users="selectSection('users')" @open-cleanup="selectSection('system-cleanup')" />
      </div>

      <!-- Temp & Garbage Cleanup -->
      <div v-else-if="activeSection === 'system-cleanup'" class="flex-1 min-h-full flex flex-col">
        <SystemCleanupPanel @open-task-monitor="emit('open-app', 'system-tasks', 'system')" />
      </div>

      <!-- Logs & Rotation -->
      <div v-else-if="activeSection === 'logs'" class="flex-1 min-h-full flex flex-col">
        <LogSettingsPanel
          @open-storage-locations="selectSection('storage-locations')"
          @open-log-center="emit('open-app', 'log-center')"
        />
      </div>

      <!-- Regional Options -->
      <div v-else-if="activeSection === 'regional'" class="flex-1 min-h-full flex flex-col">
        <RegionalOptionsPanel />
      </div>

      <!-- Performance & Kernel -->
      <div v-else-if="activeSection === 'performance'" class="flex-1 min-h-full flex flex-col">
        <KernelTuningPanel />
      </div>
      <div v-else-if="activeSection === 'hardware-power'" class="flex-1 min-h-full flex flex-col">
        <HardwarePowerPanel />
      </div>

      <!-- User & Group -->
      <div v-else-if="activeSection === 'users'" class="flex-1 min-h-full flex flex-col">
        <UserGroupPanel @open-storage-locations="selectSection('storage-locations')" />
      </div>

      <!-- Task Scheduler -->
      <div v-else-if="activeSection === 'scheduler'" class="flex-1 min-h-full flex flex-col">
        <TaskSchedulerPanel />
      </div>

      <!-- Device Manager -->
      <div v-else-if="activeSection === 'device-manager'" class="flex-1 min-h-full flex flex-col">
        <DeviceManagerPanel
          :storage-disks="storageDisks"
          :is-admin="Boolean(state.is_admin)"
          @open-storage="emit('open-app', 'storage-manager', 'hdd-ssd')"
          @open-network="selectSection('network')"
          @open-drivers="selectSection('drivers')"
        />
      </div>

      <!-- Driver Manager -->
      <div v-else-if="activeSection === 'drivers'" class="flex-1 min-h-full flex flex-col">
        <DriverManagerPanel
          :is-admin="Boolean(state.is_admin)"
          @open-storage-locations="selectSection('storage-locations')"
          @open-device-manager="selectSection('device-manager')"
        />
      </div>

      <!-- Upcoming Control Panel Sections -->
      <div v-else class="flex-1 min-h-full p-5 flex flex-col">
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-6 space-y-2">
          <div class="text-sm font-semibold text-slate-200">
            {{ ITEMS.find((i) => i.id === activeSection)?.label || 'Settings' }}
          </div>
          <p class="text-xs text-slate-400">
            {{ ITEMS.find((i) => i.id === activeSection)?.desc }}
          </p>
          <p class="text-xs text-sky-300/90 pt-2">
            Planned for an upcoming PUQ-NAS update.
          </p>
        </div>
      </div>
    </div>
  </div>
</template>
