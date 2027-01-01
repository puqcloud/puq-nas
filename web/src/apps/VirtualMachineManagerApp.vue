<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Activity,
  AlertTriangle,
  Archive,
  ArrowRightLeft,
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  Copy,
  Cpu,
  Disc,
  Download,
  Edit3,
  Eye,
  FolderOpen,
  HardDrive,
  History,
  Lock,
  Monitor,
  Network,
  Play,
  Plus,
  Power,
  RefreshCw,
  RotateCcw,
  ScrollText,
  Server,
  Settings,
  Square,
  Trash2,
  Unlock,
  Upload,
  X,
} from 'lucide-vue-next'
import CreateVMWizard from '../components/vmm/CreateVMWizard.vue'
import ImportVMWizard from '../components/vmm/ImportVMWizard.vue'
import NasFilePickerModal from '../components/vmm/NasFilePickerModal.vue'
import DeleteVMModal from '../components/vmm/DeleteVMModal.vue'
import VMMOverviewPanel from '../components/vmm/VMMOverviewPanel.vue'
import PuqLoader from '../components/PuqLoader.vue'
import PuqConfirmModal from '../components/PuqConfirmModal.vue'
import PuqOccupancyBar from '../components/ui/PuqOccupancyBar.vue'
import { useVMTaskStore } from '../desktop/useVMTaskStore'
import { useVMDetailWindows } from '../desktop/useVMDetailWindows'
import { onServerEvent } from '../desktop/useEventStream'
import { pushSuccess, pushToast } from '../desktop/useToastStore'
import { validateVMName } from '../utils/vmName'
import {
  areNormalizedInterfacesEqual,
  buildEnslavedMap,
  buildNormalizedNetworkBaseline,
  cloneNormalizedNetworkConfig,
  diffNetworkConfigs,
} from '../desktop/networkUtils'
import type {
  NetworkApplyResult,
  NetworkConfig,
  NetworkOverview,
} from '../desktop/types'
import { formatNFSTypeLabel, formatStorageName } from '../desktop/vmmTypes'
import type {
  VMBackupRecord,
  VMBackupScheduleJob,
  VMBridge,
  VMDatastore,
  VMDatastoreContents,
  VMDatastoreDiskItem,
  VMDatastoreVMItem,
  VMImage,
  VMLogEntry,
  VMMOverview,
  VMOperation,
  VMPool,
  VMSettings,
  VMStatusView,
} from '../desktop/vmmTypes'

const props = defineProps<{
  isAdmin: boolean
  initialSection?: string
}>()

const emit = defineEmits<{
  (e: 'open-app', appId: string, section?: string): void
  (e: 'open-task-monitor'): void
}>()

type SectionId = 'overview' | 'vms' | 'backup' | 'storage' | 'network' | 'image' | 'settings' | 'log'

const vmTaskStore = useVMTaskStore()
const { openVMWindow } = useVMDetailWindows()

const activeSection = ref<SectionId>(
  props.initialSection === 'iso' ? 'image' : ((props.initialSection as SectionId) || 'overview')
)
const overview = ref<VMMOverview | null>(null)
const vms = ref<VMStatusView[]>([])
const datastores = ref<VMDatastore[]>([])
const bridges = ref<VMBridge[]>([])
const images = ref<VMImage[]>([])
const backupJobs = ref<VMBackupScheduleJob[]>([])
const allBackups = ref<VMBackupRecord[]>([])
const logs = ref<VMLogEntry[]>([])
const serverSettings = ref<VMSettings>({
  reserved_host_memory_mb: 1024,
  default_boot_splash: 'puq-lockup',
  default_boot_splash_timeout_ms: 3000,
  cpu_alert_percent: 90,
  mem_alert_percent: 90,
  next_vmid: 100,
  stats_enabled: true,
  stats_retention_days: 30,
  max_concurrent_migrations: 2,
  max_concurrent_backups: 2,
})
const settingsForm = ref<VMSettings>({
  reserved_host_memory_mb: 1024,
  default_boot_splash: 'puq-lockup',
  default_boot_splash_timeout_ms: 3000,
  cpu_alert_percent: 90,
  mem_alert_percent: 90,
  next_vmid: 100,
  stats_enabled: true,
  stats_retention_days: 30,
  max_concurrent_migrations: 2,
  max_concurrent_backups: 2,
})
const settingsInitialized = ref(false)
const pbsStatus = ref<{ installed?: boolean; running?: boolean; url?: string; version?: string }>({})
const hostNICs = ref<{ name: string; state: string; speed_mbps: number }[]>([])

const selectedVMUUID = ref<string | null>(null)
const vmSearch = ref('')
const errMsg = ref('')
const telemetryError = ref('')
const initialLoading = ref(true)
const hasLoadedOnce = ref(false)
const restartingVMService = ref(false)
const busyMap = ref<Record<string, boolean>>({})
const btrfsVolumes = ref<{ volume_id: string; name: string; mount_path: string; free_bytes?: number; total_bytes?: number }[]>([])
const btrfsVolumesLoading = ref(false)

function isBusy(key: string): boolean {
  return Boolean(busyMap.value[key])
}

async function withBusy<T>(key: string, fn: () => Promise<T>): Promise<T> {
  busyMap.value = { ...busyMap.value, [key]: true }
  try {
    return await fn()
  } finally {
    const next = { ...busyMap.value }
    delete next[key]
    busyMap.value = next
  }
}

const cpuAlertThreshold = computed(() => serverSettings.value.cpu_alert_percent ?? 90)
const memAlertThreshold = computed(() => serverSettings.value.mem_alert_percent ?? 90)

function barColorClass(pct: number, threshold: number, normalClass: string): string {
  if (pct >= threshold) return 'bg-rose-500'
  if (pct >= Math.max(50, threshold - 15)) return 'bg-amber-500'
  return normalClass
}

function pctTextClass(pct: number, threshold: number): string {
  if (pct >= threshold) return 'text-rose-400 font-semibold'
  if (pct >= Math.max(50, threshold - 15)) return 'text-amber-400'
  return ''
}

// Storage-to-Storage Content Move modal
const moveContentOpen = ref(false)
const moveContentForm = ref({
  kind: 'iso' as 'disk' | 'iso' | 'backup',
  vm_uuid: '',
  disk_id: '',
  source_storage_id: '',
  source_format: 'qcow2',
  file_path: '',
  file_name: '',
  target_storage_id: '',
  target_format: 'qcow2' as 'qcow2' | 'raw',
  delete_source: true,
})

const moveTargetDatastores = computed(() => {
  const req = moveContentForm.value.kind === 'iso' ? 'iso' : moveContentForm.value.kind === 'backup' ? 'backup' : 'images'
  return datastores.value.filter(
    (d) =>
      d.enabled !== false &&
      d.type !== 'pbs' &&
      (moveContentForm.value.kind === 'disk' || d.id !== moveContentForm.value.source_storage_id) &&
      (!d.content_types?.length || d.content_types.includes(req))
  )
})

const moveDiskSameTarget = computed(() => {
  if (moveContentForm.value.kind !== 'disk') return false
  const srcFmt = moveContentForm.value.source_format === 'raw' ? 'raw' : 'qcow2'
  return (
    moveContentForm.value.target_storage_id === moveContentForm.value.source_storage_id &&
    moveContentForm.value.target_format === srcFmt
  )
})

// Reassign Unused / Orphan Disk modal (from Storage Content Inspector)
const reassignDiskItem = ref<VMDatastoreDiskItem | null>(null)
const reassignDiskForm = ref({
  target_vm_uuid: '',
  attach: true,
  controller: 'virtio-scsi-single',
  backup: true,
})

// Delete VM & System Confirm modals
const deleteVMModalOpen = ref(false)
const confirmAction = ref<{
  title: string
  message: string
  confirmLabel: string
  variant: 'danger' | 'warning' | 'primary'
  run: () => Promise<void>
} | null>(null)
const confirmBusy = ref(false)

async function runConfirmModal() {
  if (!confirmAction.value || confirmBusy.value) return
  confirmBusy.value = true
  try {
    await confirmAction.value.run()
    confirmAction.value = null
  } finally {
    confirmBusy.value = false
  }
}

const activeBackupOpsAll = computed(() =>
  vmTaskStore.activeOperations.value.filter(
    (o) => o.kind === 'vm_backup' || (o.kind === 'storage_move' && o.target_type === 'backup'),
  ),
)

function backupMatchesOp(b: VMBackupRecord, op: VMOperation): boolean {
  if (!b || !op) return false
  if (op.kind === 'storage_move') {
    const targetName = (op.target_id || '').split('/').pop() || op.target_id || ''
    const dstId = op.target_storage_id || op.storage_id
    return Boolean(targetName && b.file_name === targetName && (!dstId || b.storage_id === dstId))
  }
  if (op.target_id && (b.file_name === op.target_id || b.file_path === op.target_id || b.file_path.endsWith('/' + op.target_id))) {
    return true
  }
  if (op.kind === 'vm_backup' && op.vm_uuid && b.vm_uuid === op.vm_uuid) {
    const dstId = op.target_storage_id || op.storage_id
    if (!dstId || b.storage_id === dstId) {
      const bTs = Date.parse(b.created_at || '')
      const opTs = Date.parse(op.started_at || '')
      if (!Number.isNaN(bTs) && !Number.isNaN(opTs) && Math.abs(bTs - opTs) <= 15000) {
        return true
      }
    }
  }
  return false
}

// Wizards
const createWizardOpen = ref(false)
const importWizardOpen = ref(false)

// Backup sub-tab
const backupSubTab = ref<'jobs' | 'archives'>('jobs')
const jobModalOpen = ref(false)
const jobModalTab = ref<'general' | 'retention' | 'notes' | 'advanced'>('general')
const scheduleDropdownOpen = ref(false)
const jobVmSearch = ref('')
const jobModalErr = ref('')
const BACKUP_SCHEDULE_PRESETS: Array<{ label: string; value: string }> = [
  { label: 'Every 30 minutes', value: '*:00/30' },
  { label: 'Every two hours', value: '00/2:00' },
  { label: 'Every day 21:00', value: '21:00' },
  { label: 'Every day 02:30, 22:30', value: '02:30, 22:30' },
  { label: 'Monday to Friday 00:00', value: 'mon..fri 00:00' },
  { label: 'Monday to Friday: hourly', value: 'mon..fri 00/1:00' },
  { label: 'Monday to Friday, 07:00 to 18:45: Every 15 minutes', value: 'mon..fri 07..18:00/15' },
  { label: 'Sunday 01:00', value: 'sun 01:00' },
  { label: 'Every first day of the Month 00:00', value: '*-01 00:00' },
  { label: 'First Saturday each month 15:00', value: 'sat *-1..7 15:00' },
  { label: 'First day of the year 00:00', value: '*-01-01 00:00' },
]
const filteredJobVMs = computed(() => {
  const q = jobVmSearch.value.trim().toLowerCase()
  if (!q) return vms.value
  return vms.value.filter(
    (v) =>
      (v.config.name || '').toLowerCase().includes(q) ||
      (v.status || '').toLowerCase().includes(q)
  )
})
const jobForm = ref<VMBackupScheduleJob>({
  id: '',
  enabled: true,
  node: '',
  storage_id: '',
  schedule: '03:00',
  selection_mode: 'all',
  vm_uuids: [],
  vmids: [],
  mode: 'snapshot',
  compress: 'zstd',
  comment: '',
  use_storage_default: false,
  retention: { keep_all: false, keep_last: 3, keep_daily: 7, keep_weekly: 4 },
  note_template: '{{guestname}}',
  bandwidth_limit_mbps: 0,
  zstd_threads: 0,
  repeat_missed: false,
  created_at: '',
})

// Storage Add / Edit / Inspect modals
const storageAddMenuOpen = ref(false)
const storageModalOpen = ref(false)
const storageModalMode = ref<'add' | 'edit'>('add')
const storageForm = ref({
  id: '',
  name: '',
  type: 'folder' as 'folder' | 'local_btrfs' | 'nfs' | 'pbs',
  enabled: true,
  volume_id: '',
  path: '',
  nfs_server: '',
  nfs_export: '',
  nfs_version: 'auto',
  pbs_server: '',
  pbs_datastore: '',
  pbs_namespace: '',
  pbs_auth_id: '',
  pbs_secret: '',
  pbs_fingerprint: '',
  pbs_encrypt: false,
  content_types: ['images', 'iso', 'backup'] as string[],
})
const nfsExports = ref<string[]>([])
const nfsScanning = ref(false)
const storagePickerOpen = ref(false)

const inspectModalOpen = ref(false)
const inspectContents = ref<VMDatastoreContents | null>(null)
const inspectTab = ref<'vms' | 'disks' | 'isos' | 'backups'>('disks')
const inspectLoading = ref(false)

const moveVMStorageModal = ref({
  open: false,
  vm_uuid: '',
  vm_name: '',
  source_storage_id: '',
  target_storage_id: '',
  move_disks: true,
})
const confirmClearAllMetricsOpen = ref(false)
const clearingAllMetrics = ref(false)

// Staged System Network & Bridge state (unified with Control Panel -> Network)
const sysNetOverview = ref<NetworkOverview | null>(null)
const sysNetBaseline = ref<NetworkConfig | null>(null)
const sysNetDraft = ref<NetworkConfig | null>(null)
const netPendingModal = ref<{
  pending_id: string
  remaining_sec: number
  deadline_ms: number
  status: 'checking' | 'reachable' | 'reconnecting'
} | null>(null)
const confirmingNetPending = ref(false)
const revertingNetPending = ref(false)
let netCountdownTimer: number | null = null
let netProbeTimer: number | null = null

const bridgeModalOpen = ref(false)
const bridgeModalMode = ref<'add' | 'edit'>('add')
const bridgeForm = ref({
  name: '',
  type: 'external' as 'external' | 'internal',
  slaves: [] as string[],
  vlan_filtering: true,
  move_ip_from_slave: true,
  mtu: 1500,
  comment: '',
})

// Image Upload, Rename & NAS Import modals
const isoUploadOpen = ref(false)
const isoUploadStorageID = ref('')
const isoUploadFile = ref<File | null>(null)
const isoUploading = ref(false)
const isoUploadProgress = ref<{ loaded: number; total: number; percent: number } | null>(null)
const isoFileInputRef = ref<HTMLInputElement | null>(null)
const isoDragOver = ref(false)

const activeISOUploadOps = computed(() =>
  vmTaskStore.activeOperations.value.filter(
    (o) =>
      o.kind === 'iso_upload' ||
      o.kind === 'iso_download' ||
      o.action === 'import_iso' ||
      (o.kind === 'storage_move' && (o.target_type === 'iso' || o.target_type === 'image')),
  ),
)

const isoStorageFilter = ref('')
const isoSearch = ref('')

const renameIsoModal = ref({
  open: false,
  file_path: '',
  current_name: '',
  new_name: '',
})

const importNasIsoModal = ref({
  open: false,
  pickerOpen: false,
  source_path: '',
  target_storage_id: '',
  delete_source: false,
})

const isoCapableDatastores = computed(() =>
  datastores.value.filter(
    (d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('iso'))
  )
)

const filteredISOs = computed(() => {
  const st = isoStorageFilter.value
  const q = isoSearch.value.trim().toLowerCase()
  return images.value.filter((i) => {
    if (i.kind !== 'iso') return false
    if (st && i.storage_id !== st) return false
    if (q && !i.name.toLowerCase().includes(q) && !(i.storage_name || i.storage_id).toLowerCase().includes(q)) return false
    return true
  })
})

const backupCapableDatastores = computed(() =>
  datastores.value.filter(
    (d) => d.enabled !== false && (!d.content_types?.length || d.content_types.includes('backup'))
  )
)

const filteredVMs = computed(() => {
  const deleted = vmTaskStore.state.recentlyDeletedVMs
  const q = vmSearch.value.trim().toLowerCase()
  return vms.value.filter((v) => {
    if (deleted[v.config.uuid]) return false
    if (!q) return true
    if (q.startsWith('tag:')) {
      const tq = q.slice(4).trim()
      return (v.config.tags || []).some((t) => t.toLowerCase().includes(tq))
    }
    return (
      v.config.name.toLowerCase().includes(q) ||
      (v.guest_ips || []).some((ip) => ip.includes(q)) ||
      (v.config.tags || []).some((t) => t.toLowerCase().includes(q))
    )
  })
})

const pools = ref<VMPool[]>([])
const vmViewMode = ref<'flat' | 'pools'>((localStorage.getItem('puq_vmm_view_mode') as 'flat' | 'pools') || 'flat')
function setVMViewMode(mode: 'flat' | 'pools') {
  vmViewMode.value = mode
  localStorage.setItem('puq_vmm_view_mode', mode)
}
const poolModalOpen = ref(false)
const poolForm = ref<{ id: string; name: string; comment: string; color: string; max_vms: number; max_vcpu: number; max_ram_mb: number; max_storage_gb: number }>({
  id: '',
  name: '',
  comment: '',
  color: '#0077e6',
  max_vms: 0,
  max_vcpu: 0,
  max_ram_mb: 0,
  max_storage_gb: 0,
})
const poolSaving = ref(false)

function openCreatePool() {
  poolForm.value = { id: '', name: '', comment: '', color: '#0077e6', max_vms: 0, max_vcpu: 0, max_ram_mb: 0, max_storage_gb: 0 }
  poolModalOpen.value = true
}

function openEditPool(p: VMPool) {
  poolForm.value = {
    id: p.id,
    name: p.name,
    comment: p.comment || '',
    color: p.color || '#0077e6',
    max_vms: p.quotas?.max_vms || 0,
    max_vcpu: p.quotas?.max_vcpu || 0,
    max_ram_mb: p.quotas?.max_ram_mb || 0,
    max_storage_gb: p.quotas?.max_storage_gb || 0,
  }
  poolModalOpen.value = true
}

async function savePool() {
  if (!poolForm.value.name.trim()) return
  poolSaving.value = true
  try {
    const isEdit = Boolean(poolForm.value.id)
    const url = isEdit ? `/api/v1/vmm/pools/${encodeURIComponent(poolForm.value.id)}` : '/api/v1/vmm/pools'
    const res = await fetch(url, {
      method: isEdit ? 'PUT' : 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: poolForm.value.name.trim(),
        comment: poolForm.value.comment.trim(),
        color: poolForm.value.color || '#0077e6',
        quotas: {
          max_vms: poolForm.value.max_vms || 0,
          max_vcpu: poolForm.value.max_vcpu || 0,
          max_ram_mb: poolForm.value.max_ram_mb || 0,
          max_storage_gb: poolForm.value.max_storage_gb || 0,
        },
      }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to save resource pool')
    poolModalOpen.value = false
    pushSuccess(isEdit ? 'Resource Pool Updated' : 'Resource Pool Created', poolForm.value.name.trim())
    await refreshAll()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  } finally {
    poolSaving.value = false
  }
}

async function deletePoolById(p: VMPool) {
  try {
    const res = await fetch(`/api/v1/vmm/pools/${encodeURIComponent(p.id)}?force_detach_resources=true`, {
      method: 'DELETE',
      credentials: 'include',
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to delete pool')
    pushSuccess('Resource Pool Deleted', p.name)
    await refreshAll()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function runPoolBatchAction(p: VMPool, action: 'start' | 'shutdown') {
  try {
    const res = await fetch(`/api/v1/vmm/pools/${encodeURIComponent(p.id)}/action`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ action }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `Pool ${action} failed`)
    if (data.operation) vmTaskStore.upsertOperation(data.operation)
    pushSuccess(`Pool ${action} queued`, p.name)
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function runOrphanGC() {
  await withBusy('orphan-gc', async () => {
    try {
      const res = await fetch('/api/v1/vms/maintenance/gc', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ min_age_hours: 24, dry_run: false }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Orphan GC failed')
      pushSuccess('Orphan GC Completed', `Removed ${(data.removed_paths || []).length} stale item(s), checked ${data.checked_disks || 0} qcow2 disks.`)
    } catch (e: unknown) {
      errMsg.value = e instanceof Error ? e.message : String(e)
    }
  })
}

async function verifyBackupArchive(b: VMBackupRecord) {
  await withBusy(`verify-bkp-${b.file_path}`, async () => {
    try {
      const res = await fetch('/api/v1/vms/backups/verify', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file_path: b.file_path }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok || data.error) throw new Error(data.error || 'Verification failed')
      pushSuccess('Backup Verified', `${b.file_name}: archive=${data.archive_valid ? 'OK' : 'FAIL'}, VMA disks=${data.disk_count || 0}`)
    } catch (e: unknown) {
      errMsg.value = e instanceof Error ? e.message : String(e)
    }
  })
}

const selectedVM = computed(() => vms.value.find((v) => v.config.uuid === selectedVMUUID.value) || null)

function dsNameById(id?: string, fallback = ''): string {
  if (!id) return fallback
  return formatStorageName(datastores.value, id, fallback)
}

const imageCapableDatastores = computed(() =>
  datastores.value.filter(
    (d) => d.enabled !== false && d.status !== 'offline' && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('images'))
  )
)

function effectiveVMRowStatus(v: VMStatusView): string {
  const ops = vmTaskStore.runningOpsForVM(v.config.uuid)
  if (ops.some((op) => op.kind === 'vm_delete')) return 'deleting'
  if (ops.some((op) => op.kind === 'vm_backup' || op.kind === 'vm_backup_stream')) return 'backing_up'
  if (ops.some((op) => op.kind === 'vm_restore')) return 'restoring'
  if (ops.some((op) => op.kind === 'vm_clone')) return 'cloning'
  if (ops.some((op) => op.kind === 'vm_migrate' || op.kind === 'vm_storage_move')) return 'migrating'
  if (
    (v.status === 'backing_up' || v.status === 'restoring' || v.status === 'cloning' || v.status === 'migrating' || v.status === 'deleting') &&
    vmTaskStore.state.loaded &&
    !v.config.lock &&
    !v.active_lock
  ) {
    return v.power_state || 'stopped'
  }
  return v.status
}

function isVMRowLocked(v: VMStatusView): boolean {
  const eff = effectiveVMRowStatus(v)
  return (
    Boolean(v.active_lock || v.config.lock) ||
    eff === 'backing_up' ||
    eff === 'restoring' ||
    eff === 'cloning' ||
    eff === 'migrating' ||
    eff === 'deleting'
  )
}

function isVMRowRunning(v: VMStatusView): boolean {
  const s = v.power_state || effectiveVMRowStatus(v)
  return s === 'running' || s === 'paused' || s === 'starting' || s === 'shutting_down'
}

function vmRowStatusBadgeClass(status: string): string {
  if (status === 'deleting') return 'bg-rose-500/15 text-rose-500'
  if (status === 'migrating') return 'bg-sky-500/15 text-sky-400'
  if (status === 'backing_up') return 'bg-indigo-500/20 text-indigo-300'
  if (status === 'restoring') return 'bg-amber-500/20 text-amber-300'
  if (status === 'cloning') return 'bg-cyan-500/20 text-cyan-300'
  if (status === 'running') return 'bg-emerald-500/20 text-emerald-400'
  return 'bg-slate-500/20 text-slate-400'
}

function vmRowStatusLabel(status: string): string {
  if (status === 'deleting') return 'Deleting'
  if (status === 'migrating') return 'Migrating'
  if (status === 'backing_up') return 'Backing Up'
  if (status === 'restoring') return 'Restoring'
  if (status === 'cloning') return 'Cloning'
  return status
}

const cloneVMModal = ref({
  open: false,
  source_uuid: '',
  source_name: '',
  source_running: false,
  name: '',
  target_storage_id: '',
  disk_format: 'same' as 'same' | 'qcow2' | 'raw',
  regenerate_macs: true,
  start_after: false,
})

function openCloneVMModal(v: VMStatusView) {
  cloneVMModal.value = {
    open: true,
    source_uuid: v.config.uuid,
    source_name: v.config.name,
    source_running: isVMRowRunning(v),
    name: `${v.config.name}-clone`,
    target_storage_id: v.config.storage_id || imageCapableDatastores.value[0]?.id || '',
    disk_format: 'same',
    regenerate_macs: true,
    start_after: false,
  }
}

async function submitCloneVMModal() {
  if (!cloneVMModal.value.name.trim() || !cloneVMModal.value.source_uuid) return
  await withBusy(`vm-clone-${cloneVMModal.value.source_uuid}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(cloneVMModal.value.source_uuid)}/clone`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: cloneVMModal.value.name.trim(),
          target_storage_id: cloneVMModal.value.target_storage_id,
          disk_format: cloneVMModal.value.disk_format,
          regenerate_macs: cloneVMModal.value.regenerate_macs,
          start_after: cloneVMModal.value.start_after,
          async: true,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Clone failed')
      if (data.operation) {
        vmTaskStore.upsertOperation(data.operation)
      }
      cloneVMModal.value.open = false
      await Promise.all([refreshAll(), vmTaskStore.refreshOperations()])
      pushSuccess(`Cloning "${cloneVMModal.value.source_name}" started.`, 'Virtual Machine Manager')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Clone failed'
    }
  })
}

const restoreBackupModal = ref({
  open: false,
  backup: null as VMBackupRecord | null,
  target_vm_uuid: '',
  storage_id: '',
  name: '',
  start_after: false,
})

function openRestoreBackupModal(b: VMBackupRecord) {
  restoreBackupModal.value = {
    open: true,
    backup: b,
    target_vm_uuid: '',
    storage_id: imageCapableDatastores.value[0]?.id || '',
    name: b.vm_name && b.vm_name !== 'restored-vm' ? `${b.vm_name}-restored` : '',
    start_after: false,
  }
}

async function submitRestoreBackupModal() {
  const b = restoreBackupModal.value.backup
  if (!b) return
  restoreBackupModal.value.open = false
  try {
    const res = await fetch('/api/v1/vms/backups/restore', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        file_path: b.file_path,
        target_vm_uuid: restoreBackupModal.value.target_vm_uuid,
        storage_id: restoreBackupModal.value.storage_id,
        name: restoreBackupModal.value.name.trim(),
        start_after: restoreBackupModal.value.start_after,
        async: true,
      }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Restore failed')
    if (data.operation) {
      vmTaskStore.upsertOperation(data.operation)
    }
    await Promise.all([refreshAll(), vmTaskStore.refreshOperations()])
    pushSuccess('Restore queued in Task Queue.', 'Virtual Machine Manager')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Restore failed'
  }
}

const backupConfigModal = ref({
  open: false,
  loading: false,
  error: '',
  fileName: '',
  data: null as null | {
    version?: number
    created_at?: number
    configs?: Record<string, string>
    devices?: Array<{ dev_id: number; name: string; size: number }>
    parsed_vm?: { name?: string; hardware?: { cores?: number; sockets?: number; memory_mb?: number; bios?: string; machine?: string }; os_type?: string }
  },
})

async function openBackupConfigModal(b: VMBackupRecord) {
  backupConfigModal.value = { open: true, loading: true, error: '', fileName: b.file_name, data: null }
  try {
    const res = await fetch(`/api/v1/vms/backups/inspect?file_path=${encodeURIComponent(b.file_path)}`, { credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to inspect backup configuration')
    backupConfigModal.value.data = data
  } catch (err) {
    backupConfigModal.value.error = err instanceof Error ? err.message : 'Failed to inspect backup configuration'
  } finally {
    backupConfigModal.value.loading = false
  }
}

const isoDownloadModal = ref({
  open: false,
  datastore_id: '',
  url: '',
  filename: '',
  error: '',
})

function openDownloadISOModal() {
  isoDownloadModal.value = {
    open: true,
    datastore_id: isoCapableDatastores.value[0]?.id || '',
    url: '',
    filename: '',
    error: '',
  }
}

function prefillVirtioWinISO() {
  isoDownloadModal.value.url = 'https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso'
  isoDownloadModal.value.filename = 'virtio-win.iso'
  isoDownloadModal.value.error = ''
}

async function submitDownloadISOModal() {
  const url = isoDownloadModal.value.url.trim()
  if (!url.startsWith('https://')) {
    isoDownloadModal.value.error = 'Only https:// URLs are allowed.'
    return
  }
  const datastoreId = isoDownloadModal.value.datastore_id
  const filename = isoDownloadModal.value.filename.trim()
  isoDownloadModal.value.open = false
  try {
    const res = await fetch('/api/v1/vms/isos/download-url', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        datastore_id: datastoreId,
        url,
        filename,
      }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'ISO download failed')
    if (data.operation) {
      vmTaskStore.upsertOperation(data.operation)
    }
    void vmTaskStore.refreshOperations()
    pushSuccess(`Downloading ISO in background (track progress in Task Queue).`, 'ISO Images')
  } catch (err) {
    const msg = err instanceof Error ? err.message : 'ISO download failed'
    errMsg.value = msg
    pushToast({ title: 'ISO Images', message: msg, kind: 'warning' })
  }
}

const storageCleanupModal = ref({
  open: false,
  loading: false,
  running: false,
  error: '',
  report: null as null | {
    orphans: Array<{ path: string; size_bytes: number; kind: string }>
    total_orphan_bytes: number
    removed_count: number
    freed_bytes: number
    categories: Record<string, number>
  },
})

async function openStorageCleanupModal() {
  storageCleanupModal.value = { open: true, loading: true, running: false, error: '', report: null }
  try {
    const res = await fetch('/api/v1/vms/storage-cleanup/preview', { credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to scan storage cache')
    storageCleanupModal.value.report = data
  } catch (err) {
    storageCleanupModal.value.error = err instanceof Error ? err.message : 'Failed to scan storage cache'
  } finally {
    storageCleanupModal.value.loading = false
  }
}

async function confirmRunStorageCleanup() {
  storageCleanupModal.value.running = true
  storageCleanupModal.value.error = ''
  try {
    const res = await fetch('/api/v1/vms/storage-cleanup', {
      method: 'POST',
      credentials: 'include',
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Cleanup failed')
    storageCleanupModal.value.open = false
    await refreshAll()
    pushSuccess(`Cleaned up ${data.removed_count || 0} orphaned cache items (${formatBytes(data.freed_bytes || 0)} freed).`, 'Virtual Machine Manager')
  } catch (err) {
    storageCleanupModal.value.error = err instanceof Error ? err.message : 'Cleanup failed'
  } finally {
    storageCleanupModal.value.running = false
  }
}

function cleanOpTargetName(op: VMOperation): string {
  if (op.vm_name) return op.vm_name
  const raw = (op.target_id || '').trim()
  if (raw) {
    if (raw.startsWith('pbs://')) {
      const parts = raw.replace(/^pbs:\/\/[^/]+\//, '').split('/')
      return parts.slice(-2).join('-') || raw
    }
    if (raw.includes('/')) {
      return raw.split('/').pop() || raw
    }
    return raw
  }
  return op.title
}

function formatStorageOpSummary(op: VMOperation, currentStorageId?: string): string {
  const label = vmTaskStore.formatVMOpLabel(op)
  const targetName = cleanOpTargetName(op)
  if (op.target_storage_id && op.storage_id && op.target_storage_id !== op.storage_id) {
    const dir =
      currentStorageId && op.target_storage_id === currentStorageId
        ? `From ${dsNameById(op.storage_id)}`
        : `-> ${dsNameById(op.target_storage_id)}`
    return `${targetName} (${dir}) · ${label}`
  }
  return `${targetName} · ${label}`
}

const inspectTargetDatastore = ref<VMDatastore | null>(null)
const activeInspectDatastore = computed(() => inspectContents.value?.datastore || inspectTargetDatastore.value)

const inspectActiveOps = computed(() => {
  const dsId = activeInspectDatastore.value?.id
  if (!dsId) return []
  return vmTaskStore.runningOpsForStorage(dsId)
})

const inspectVMMigrationOps = computed(() =>
  inspectActiveOps.value.filter((o) => o.kind === 'vm_move_storage' || o.kind === 'vm_clone' || o.kind === 'vm_restore')
)

const inspectDiskMigrationOps = computed(() =>
  inspectActiveOps.value.filter(
    (o) =>
      o.kind === 'disk_move' ||
      (o.kind === 'storage_move' && o.target_type === 'disk') ||
      (o.kind === 'vm_move_storage' && o.action === 'move_storage_all')
  )
)

const visibleInspectVMs = computed(() =>
  (inspectContents.value?.vms || []).filter((v) => !vmTaskStore.isTargetRecentlyDeleted(v.vm_uuid))
)

const incomingInspectVMs = computed(() => {
  const dsId = activeInspectDatastore.value?.id
  if (!dsId) return []
  const existing = new Set(visibleInspectVMs.value.map((v) => v.vm_uuid))
  return inspectVMMigrationOps.value.filter((o) => {
    const dst = o.target_storage_id || o.storage_id
    if (dst !== dsId) return false
    if (o.kind === 'vm_move_storage' && existing.has(o.vm_uuid || '')) return false
    if (o.kind === 'vm_clone' && existing.has(o.target_id || '')) return false
    return true
  })
})

const visibleInspectDisks = computed(() =>
  (inspectContents.value?.disks || []).filter((d) => {
    if (vmTaskStore.isTargetRecentlyDeleted(d.file_path)) return false
    const rawId = d.raw_disk_id || d.disk_id?.replace(' (unused)', '') || ''
    if (d.vm_uuid && rawId && vmTaskStore.isTargetRecentlyDeleted(`${d.vm_uuid}:${rawId}`)) return false
    return true
  })
)

interface IncomingDiskPlaceholder {
  key: string
  op: VMOperation
  vmName: string
  diskLabel: string
  fileLabel: string
  formatLabel: string
}

const incomingInspectDisks = computed<IncomingDiskPlaceholder[]>(() => {
  const dsId = activeInspectDatastore.value?.id
  if (!dsId) return []
  const out: IncomingDiskPlaceholder[] = []
  const existingDiskKeys = new Set(
    visibleInspectDisks.value.map((d) => `${d.vm_uuid || ''}:${d.raw_disk_id || d.disk_id || d.file_name}`),
  )
  for (const op of inspectDiskMigrationOps.value) {
    const dst = op.target_storage_id || op.storage_id
    if (dst !== dsId) continue
    if (op.kind === 'vm_move_storage' && op.action === 'move_storage_all') {
      const vm = vms.value.find((v) => v.config.uuid === op.vm_uuid)
      const disks = vm?.config?.hardware?.disks || []
      if (disks.length > 0) {
        for (const d of disks) {
          const dStore = d.storage_id || vm?.config.storage_id
          if (dStore === dsId) continue
          if (existingDiskKeys.has(`${op.vm_uuid}:${d.id}`)) continue
          out.push({
            key: `${op.id}-${d.id}`,
            op,
            vmName: op.vm_name || vm?.config.name || op.vm_uuid || 'VM',
            diskLabel: d.id,
            fileLabel: `Receiving (${d.format || 'qcow2'})`,
            formatLabel: d.format || 'qcow2',
          })
        }
      } else {
        out.push({
          key: op.id,
          op,
          vmName: op.vm_name || op.vm_uuid || 'VM',
          diskLabel: 'disks',
          fileLabel: 'Receiving VM disks',
          formatLabel: '—',
        })
      }
      continue
    }
    const rawTarget = (op.target_id || '').split('/').pop() || op.target_id || 'disk'
    if (op.vm_uuid && existingDiskKeys.has(`${op.vm_uuid}:${rawTarget}`)) continue
    out.push({
      key: op.id,
      op,
      vmName: op.vm_name || 'Unattached',
      diskLabel: op.vm_uuid ? rawTarget : 'Unattached',
      fileLabel: rawTarget,
      formatLabel: '—',
    })
  }
  return out
})

const visibleInspectISOs = computed(() =>
  (inspectContents.value?.isos || []).filter((iso) => !vmTaskStore.isTargetRecentlyDeleted(iso.full_path))
)

const incomingInspectISOs = computed(() => {
  const dsId = activeInspectDatastore.value?.id
  if (!dsId) return []
  const existingNames = new Set(visibleInspectISOs.value.map((i) => i.name))
  return activeISOUploadOps.value.filter((o) => {
    const dst = o.target_storage_id || o.storage_id
    if (dst !== dsId) return false
    const name = cleanOpTargetName(o)
    return !existingNames.has(name)
  })
})

const visibleInspectBackups = computed(() =>
  (inspectContents.value?.backups || []).filter((b) => !vmTaskStore.isTargetRecentlyDeleted(b.file_path))
)

const incomingInspectBackups = computed(() => {
  const dsId = activeInspectDatastore.value?.id
  if (!dsId) return []
  return activeBackupOpsAll.value.filter((o) => {
    const dst = o.target_storage_id || o.storage_id
    if (dst && dst !== dsId) return false
    return !visibleInspectBackups.value.some((b) => backupMatchesOp(b, o))
  })
})

const visibleAllBackups = computed(() =>
  allBackups.value.filter((b) => !vmTaskStore.isTargetRecentlyDeleted(b.file_path))
)

const incomingAllBackups = computed(() =>
  activeBackupOpsAll.value.filter((o) => !visibleAllBackups.value.some((b) => backupMatchesOp(b, o)))
)

const visibleFilteredISOs = computed(() =>
  filteredISOs.value.filter((img) => !vmTaskStore.isTargetRecentlyDeleted(img.full_path))
)

const incomingTopISOs = computed(() => {
  const existing = new Set(
    visibleFilteredISOs.value.map((img) => `${img.storage_id}:${img.name}`),
  )
  return activeISOUploadOps.value.filter((o) => {
    const dst = o.target_storage_id || o.storage_id
    if (isoStorageFilter.value && dst !== isoStorageFilter.value) return false
    const name = cleanOpTargetName(o)
    return !existing.has(`${dst}:${name}`)
  })
})

let pollTimer: number | null = null
let refreshInFlight: Promise<void> | null = null

async function fetchWithTimeout(url: string, init: RequestInit = {}, timeoutMs = 15000): Promise<Response> {
  const ctrl = new AbortController()
  const timer = window.setTimeout(() => ctrl.abort(), timeoutMs)
  try {
    return await fetch(url, { credentials: 'include', cache: 'no-store', ...init, signal: ctrl.signal })
  } finally {
    window.clearTimeout(timer)
  }
}

async function restartVMService() {
  if (!props.isAdmin || restartingVMService.value) return
  restartingVMService.value = true
  try {
    const res = await fetchWithTimeout('/api/v1/services/vm/restart', { method: 'POST' }, 10000)
    if (!res.ok) {
      const body = await res.json().catch(() => ({}))
      errMsg.value = body.error || `Failed to restart VM service (HTTP ${res.status})`
      return
    }
    telemetryError.value = ''
    await refreshAll()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to restart VM service'
  } finally {
    restartingVMService.value = false
  }
}

let refreshPending = false

async function refreshAll() {
  if (refreshInFlight) {
    refreshPending = true
    return refreshInFlight
  }
  refreshInFlight = (async () => {
    let coreFailures = 0
    let coreFailureDetail = ''
    const trackCore = async (label: string, fn: () => Promise<void>) => {
      try {
        await fn()
      } catch (err) {
        coreFailures++
        if (!coreFailureDetail) {
          coreFailureDetail = `${label}: ${err instanceof Error ? err.message : 'request failed'}`
        }
      }
    }
    try {
      const tasks: Array<Promise<unknown>> = [
        trackCore('overview', async () => {
          const r = await fetchWithTimeout('/api/v1/vms/overview')
          if (!r.ok) throw new Error(`HTTP ${r.status}`)
          overview.value = await r.json()
        }),
        trackCore('vms', async () => {
          const r = await fetchWithTimeout('/api/v1/vms')
          if (!r.ok) throw new Error(`HTTP ${r.status}`)
          const list = ((await r.json()).vms || []) as VMStatusView[]
          const deleted = vmTaskStore.state.recentlyDeletedVMs
          vms.value = list.filter((v) => !deleted[v.config.uuid])
        }),
        trackCore('datastores', async () => {
          const r = await fetchWithTimeout('/api/v1/vms/datastores')
          if (!r.ok) throw new Error(`HTTP ${r.status}`)
          datastores.value = (await r.json()).datastores || []
        }),
        fetchWithTimeout('/api/v1/vms/networks').then(async (r) => {
          if (r.ok) bridges.value = (await r.json()).networks || []
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/images').then(async (r) => {
          if (r.ok) images.value = (await r.json()).images || []
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/backup-jobs').then(async (r) => {
          if (r.ok) backupJobs.value = (await r.json()).jobs || []
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/backups').then(async (r) => {
          if (r.ok) allBackups.value = (await r.json()).backups || []
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vmm/pools').then(async (r) => {
          if (r.ok) pools.value = (await r.json()).pools || []
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/logs').then(async (r) => {
          if (r.ok) logs.value = (await r.json()).logs || []
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/settings').then(async (r) => {
          if (r.ok) {
            const s = await r.json()
            serverSettings.value = s
            if (!settingsInitialized.value) {
              settingsForm.value = {
                ...s,
                cpu_alert_percent: s.cpu_alert_percent ?? 90,
                mem_alert_percent: s.mem_alert_percent ?? 90,
                stats_enabled: s.stats_enabled ?? true,
                stats_retention_days: s.stats_retention_days ?? 30,
                max_concurrent_migrations: s.max_concurrent_migrations ?? 2,
                max_concurrent_backups: s.max_concurrent_backups ?? 2,
              }
              settingsInitialized.value = true
            }
          }
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/pbs/status').then(async (r) => {
          if (r.ok) pbsStatus.value = await r.json()
        }).catch(() => null),
        fetchWithTimeout('/api/v1/vms/host-nics').then(async (r) => {
          if (r.ok) hostNICs.value = (await r.json()).nics || []
        }).catch(() => null),
      ]
      if (props.isAdmin) {
        tasks.push(
          fetchWithTimeout('/api/v1/system/network')
            .then(async (snR) => {
              if (!snR.ok) return
              const snData = (await snR.json()) as NetworkOverview
              sysNetOverview.value = snData
              if (!sysNetDirty.value || !sysNetDraft.value) {
                seedSysNetDraft(snData)
              }
              if (snData.pending_confirm && snData.pending_id && !netPendingModal.value) {
                startNetRollbackCountdown(snData.pending_id, snData.rollback_seconds || 30)
              }
            })
            .catch(() => null),
        )
      }
      await Promise.all(tasks)
      if (coreFailures > 0) {
        telemetryError.value = `Virtual Machine service telemetry is unavailable (${coreFailureDetail}).`
      } else {
        telemetryError.value = ''
        hasLoadedOnce.value = true
      }
    } catch (err) {
      telemetryError.value = err instanceof Error ? err.message : 'Failed to refresh VMM state'
    } finally {
      initialLoading.value = false
      refreshInFlight = null
      if (refreshPending) {
        refreshPending = false
        void refreshAll()
      }
    }
  })()
  return refreshInFlight
}

async function runVmPowerAction(vmUuid: string, action: 'start' | 'shutdown' | 'stop' | 'reboot', vmName?: string) {
  errMsg.value = ''
  await withBusy(`vm-${action}-${vmUuid}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(vmUuid)}/${action}`, { method: 'POST', credentials: 'include' })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || `VM ${action} failed`)
      await Promise.all([refreshAll(), vmTaskStore.refreshOperations()])
      pushSuccess(`${vmName || 'Virtual Machine'}: ${action} executed.`, 'Virtual Machine Manager')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : `VM ${action} failed`
    }
  })
}

async function vmPowerAction(vmUuid: string, action: 'start' | 'shutdown' | 'stop' | 'reboot', vmName?: string) {
  if (action === 'start') {
    await runVmPowerAction(vmUuid, action, vmName)
    return
  }
  const label = vmName || 'Virtual Machine'
  const meta: Record<'shutdown' | 'stop' | 'reboot', { title: string; confirm: string; msg: string; variant: 'danger' | 'warning' }> = {
    shutdown: { title: `Shutdown "${label}"`, confirm: 'Shutdown', msg: `Send ACPI shutdown signal to "${label}"?`, variant: 'warning' },
    stop: { title: `Force Stop "${label}"`, confirm: 'Force Stop', msg: `Force power off "${label}" immediately? Unsaved guest data may be lost.`, variant: 'danger' },
    reboot: { title: `Reboot "${label}"`, confirm: 'Reboot', msg: `Restart "${label}"? Active guest sessions will be interrupted.`, variant: 'warning' },
  }
  const m = meta[action]
  confirmAction.value = {
    title: m.title,
    message: m.msg,
    confirmLabel: m.confirm,
    variant: m.variant,
    run: async () => {
      await runVmPowerAction(vmUuid, action, vmName)
    },
  }
}

function deleteSelectedVM() {
  if (!selectedVM.value) return
  deleteVMModalOpen.value = true
}

async function executeDeleteSelectedVM(opts: { purgeDisks: boolean; purgeBackups: boolean; force?: boolean }) {
  if (!selectedVM.value) return
  const vmUuid = selectedVM.value.config.uuid
  const vmName = selectedVM.value.config.name
  const force = Boolean(opts.force || selectedVM.value.storage_broken)
  deleteVMModalOpen.value = false
  try {
    const res = await fetch(
      `/api/v1/vms/${encodeURIComponent(vmUuid)}?purge=${opts.purgeDisks ? 'true' : 'false'}&purge_backups=${opts.purgeBackups ? 'true' : 'false'}${force ? '&force=1' : ''}&async=1`,
      {
        method: 'DELETE',
        credentials: 'include',
      },
    )
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Delete failed')
    if (data.operation) {
      vmTaskStore.upsertOperation(data.operation)
      void vmTaskStore.refreshOperations()
      void refreshAll()
      return
    }
    vmTaskStore.markVMRecentlyDeleted(vmUuid)
    vms.value = vms.value.filter((v) => v.config.uuid !== vmUuid)
    if (selectedVMUUID.value === vmUuid) selectedVMUUID.value = null
    pushSuccess(
      opts.purgeDisks ? `Deleted "${vmName}" and its disks.` : `Deleted "${vmName}" (disks preserved in storage).`,
      'Virtual Machine Manager',
    )
    void refreshAll()
    void vmTaskStore.refreshOperations()
  } catch (err) {
    const msg = err instanceof Error ? err.message : 'Delete failed'
    errMsg.value = msg
    pushToast({ title: 'Virtual Machine Manager', message: msg, kind: 'warning' })
  }
}

async function loadEligibleBtrfsVolumes() {
  btrfsVolumesLoading.value = true
  try {
    const res = await fetch('/api/v1/vms/btrfs-volumes', { credentials: 'include' })
    if (res.ok) {
      const data = await res.json()
      btrfsVolumes.value = data.volumes || []
    }
  } catch {
    // ignore
  } finally {
    btrfsVolumesLoading.value = false
  }
}

// Storage CRUD & Content Inspector
function openAddStorage(type: 'folder' | 'local_btrfs' | 'nfs' | 'pbs') {
  storageAddMenuOpen.value = false
  storageModalMode.value = 'add'
  nfsExports.value = []
  if (type === 'local_btrfs') {
    void loadEligibleBtrfsVolumes()
  }
  storageForm.value = {
    id: '',
    name: '',
    type,
    enabled: true,
    volume_id: btrfsVolumes.value[0]?.volume_id || '',
    path: '',
    nfs_server: '',
    nfs_export: '',
    nfs_version: 'auto',
    pbs_server: '',
    pbs_datastore: '',
    pbs_namespace: '',
    pbs_auth_id: '',
    pbs_secret: '',
    pbs_fingerprint: '',
    pbs_encrypt: false,
    content_types: type === 'pbs' ? ['backup'] : ['images', 'iso', 'backup'],
  }
  storageModalOpen.value = true
}

function openEditStorage(ds: VMDatastore) {
  storageModalMode.value = 'edit'
  storageForm.value = {
    id: ds.id,
    name: ds.name,
    type: (ds.type as any) || 'folder',
    enabled: ds.enabled !== false,
    volume_id: ds.volume_id || '',
    path: ds.path || '',
    nfs_server: ds.nfs_server || '',
    nfs_export: ds.nfs_export || '',
    nfs_version: ds.nfs_version || 'auto',
    pbs_server: ds.pbs_server || '',
    pbs_datastore: ds.pbs_datastore || '',
    pbs_namespace: ds.pbs_namespace || '',
    pbs_auth_id: ds.pbs_auth_id || '',
    pbs_secret: '',
    pbs_fingerprint: ds.pbs_fingerprint || '',
    pbs_encrypt: false,
    content_types: ds.content_types?.length ? [...ds.content_types] : ['images', 'iso', 'backup'],
  }
  storageModalOpen.value = true
}

function toggleStorageContent(kind: string) {
  const arr = storageForm.value.content_types
  const i = arr.indexOf(kind)
  if (i >= 0) arr.splice(i, 1)
  else arr.push(kind)
}

async function scanNFS() {
  if (!storageForm.value.nfs_server.trim()) return
  nfsScanning.value = true
  errMsg.value = ''
  try {
    const res = await fetch('/api/v1/vms/datastores/nfs-scan', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ server: storageForm.value.nfs_server.trim() }),
    })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || 'NFS scan failed')
    nfsExports.value = data.exports || []
    if (nfsExports.value.length > 0 && !storageForm.value.nfs_export) {
      storageForm.value.nfs_export = nfsExports.value[0]
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'NFS scan failed'
  } finally {
    nfsScanning.value = false
  }
}

async function saveStorage() {
  errMsg.value = ''
  await withBusy('save-storage', async () => {
    try {
      const isEdit = storageModalMode.value === 'edit'
      const url = isEdit ? `/api/v1/vms/datastores/${encodeURIComponent(storageForm.value.id)}` : '/api/v1/vms/datastores'
      const res = await fetch(url, {
        method: isEdit ? 'PUT' : 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(storageForm.value),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Save storage failed')
      storageModalOpen.value = false
      pushSuccess(`Storage "${data.name || storageForm.value.name}" saved.`, 'VM Storage')
      await refreshAll()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Save storage failed'
    }
  })
}

function isDatastoreBroken(ds: VMDatastore): boolean {
  return ds.status === 'crashed' || ds.status === 'missing' || ds.status === 'read_only'
}

function removeStorage(ds: VMDatastore) {
  const broken = isDatastoreBroken(ds)
  confirmAction.value = {
    title: `${broken ? 'Force Remove' : 'Remove'} Storage "${ds.name}"`,
    message: broken
      ? `Storage pool "${ds.name}" is ${ds.status}. Force remove it from Virtual Machine Manager?`
      : `Remove storage pool "${ds.name}" (${ds.id}) from Virtual Machine Manager?`,
    confirmLabel: broken ? 'Force Remove' : 'Remove Storage',
    variant: 'danger',
    run: async () => {
      await withBusy(`rm-storage-${ds.id}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/datastores/${encodeURIComponent(ds.id)}${broken ? '?force=1' : ''}`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) {
            const msg = data.error || 'Remove storage failed'
            if (res.status === 409 && !broken && msg.includes('still contains VM folders or disk images on disk')) {
              confirmAction.value = {
                title: `Force Detach Storage "${ds.name}"`,
                message: `Storage pool "${ds.name}" still contains VM folders or disk images on disk. Detach the pool entry from Virtual Machine Manager anyway (files on disk will not be deleted)?`,
                confirmLabel: 'Force Detach Storage Pool',
                variant: 'danger',
                run: async () => {
                  await withBusy(`rm-storage-force-${ds.id}`, async () => {
                    try {
                      const fRes = await fetch(`/api/v1/vms/datastores/${encodeURIComponent(ds.id)}?force=1`, {
                        method: 'DELETE',
                        credentials: 'include',
                      })
                      const fData = await fRes.json().catch(() => ({}))
                      if (!fRes.ok) throw new Error(fData.error || 'Force remove storage failed')
                      datastores.value = datastores.value.filter((item) => item.id !== ds.id)
                      pushSuccess(`Detached storage "${ds.name}".`, 'VM Storage')
                      void refreshAll()
                    } catch (fErr) {
                      errMsg.value = fErr instanceof Error ? fErr.message : 'Force remove storage failed'
                    }
                  })
                },
              }
              return
            }
            throw new Error(msg)
          }
          datastores.value = datastores.value.filter((item) => item.id !== ds.id)
          pushSuccess(`Removed storage "${ds.name}".`, 'VM Storage')
          void refreshAll()
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Remove storage failed'
        }
      })
    },
  }
}

function openMoveContentModal(opts: {
  kind: 'disk' | 'iso' | 'backup'
  vm_uuid?: string
  disk_id?: string
  source_storage_id: string
  source_format?: string
  file_path: string
  file_name: string
  delete_source?: boolean
}) {
  const srcFmt = (opts.source_format || 'qcow2') === 'raw' ? 'raw' : 'qcow2'
  moveContentForm.value = {
    kind: opts.kind,
    vm_uuid: opts.vm_uuid || '',
    disk_id: opts.disk_id || '',
    source_storage_id: opts.source_storage_id,
    source_format: srcFmt,
    file_path: opts.file_path,
    file_name: opts.file_name,
    target_storage_id: '',
    target_format: srcFmt,
    delete_source: opts.delete_source ?? true,
  }
  const alt = moveTargetDatastores.value.find((d) => d.id !== opts.source_storage_id)
  if (alt) {
    moveContentForm.value.target_storage_id = alt.id
  } else if (moveTargetDatastores.value.length > 0) {
    moveContentForm.value.target_storage_id = moveTargetDatastores.value[0].id
    if (opts.kind === 'disk') {
      moveContentForm.value.target_format = srcFmt === 'raw' ? 'qcow2' : 'raw'
    }
  }
  moveContentOpen.value = true
}

async function submitMoveContent() {
  if (!moveContentForm.value.target_storage_id || moveDiskSameTarget.value) return
  errMsg.value = ''
  await withBusy('move-content', async () => {
    try {
      const res = await fetch('/api/v1/vms/storage-content/move', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(moveContentForm.value),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Move failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      moveContentOpen.value = false
      pushSuccess(`Started transfer of ${moveContentForm.value.file_name}.`, 'Task Queue', {
        actionLabel: 'View Task Queue',
        onAction: () => emit('open-task-monitor'),
      })
      await vmTaskStore.refreshOperations()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Move failed'
    }
  })
}

function forceDetachAndDeleteDisk(d: VMDatastoreDiskItem) {
  if (d.vm_status === 'running') return
  confirmAction.value = {
    title: 'Detach & Delete VM Disk',
    message: `Detach disk "${d.raw_disk_id || d.disk_id}" from stopped VM "${d.vm_name || d.vm_uuid}" and permanently delete "${d.file_name}" (${formatBytes(d.provisioned_bytes)})? This action cannot be undone.`,
    confirmLabel: 'Detach & Delete',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-disk-${d.file_path}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/images?path=${encodeURIComponent(d.file_path)}&force=1`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Detach & delete disk failed')
          if (data.operation) {
            vmTaskStore.upsertOperation(data.operation)
            void vmTaskStore.refreshOperations()
          } else {
            vmTaskStore.markTargetRecentlyDeleted(d.file_path)
            if (inspectContents.value) {
              inspectContents.value.disks = inspectContents.value.disks.filter((item) => item.file_path !== d.file_path)
            }
            void refreshAll()
          }
          pushSuccess(`Detaching and deleting ${d.file_name}...`, 'VM Storage')
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Detach & delete disk failed'
        }
      })
    },
  }
}

function deleteInspectDisk(d: VMDatastoreDiskItem) {
  if (!d.orphan && !d.is_unused) {
    forceDetachAndDeleteDisk(d)
    return
  }
  confirmAction.value = {
    title: 'Delete Unattached Disk',
    message: `Permanently delete disk "${d.file_name}" (${formatBytes(d.provisioned_bytes)}) from storage? This action cannot be undone.`,
    confirmLabel: 'Delete Disk',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-disk-${d.file_path}`, async () => {
        try {
          let res: Response
          if (d.is_unused && d.vm_uuid && d.raw_disk_id) {
            res = await fetch(
              `/api/v1/vms/${encodeURIComponent(d.vm_uuid)}/unused-disks/${encodeURIComponent(d.raw_disk_id)}`,
              { method: 'DELETE', credentials: 'include' }
            )
          } else {
            res = await fetch(`/api/v1/vms/images?path=${encodeURIComponent(d.file_path)}`, {
              method: 'DELETE',
              credentials: 'include',
            })
          }
          const data = await res.json().catch(() => ({}))
          if (!res.ok) {
            if (res.status === 409 && data.in_use && !data.vm_running) {
              confirmAction.value = {
                title: 'Disk Reference Held by Stopped VM',
                message: `Disk "${d.file_name}" is still referenced by stopped VM "${data.vm_name || data.vm_uuid}" (${data.disk_id || 'disk'}). Unblock by detaching it from that VM and permanently deleting the disk file?`,
                confirmLabel: 'Unblock & Force Delete',
                variant: 'danger',
                run: async () => {
                  await withBusy(`del-disk-${d.file_path}`, async () => {
                    try {
                      const fRes = await fetch(`/api/v1/vms/images?path=${encodeURIComponent(d.file_path)}&force=1`, {
                        method: 'DELETE',
                        credentials: 'include',
                      })
                      const fData = await fRes.json().catch(() => ({}))
                      if (!fRes.ok) throw new Error(fData.error || 'Force delete disk failed')
                      if (fData.operation) {
                        vmTaskStore.upsertOperation(fData.operation)
                        void vmTaskStore.refreshOperations()
                      } else {
                        vmTaskStore.markTargetRecentlyDeleted(d.file_path)
                        if (inspectContents.value) {
                          inspectContents.value.disks = inspectContents.value.disks.filter((item) => item.file_path !== d.file_path)
                        }
                        void refreshAll()
                      }
                      pushSuccess(`Unblocked and deleting ${d.file_name}...`, 'VM Storage')
                    } catch (fErr) {
                      errMsg.value = fErr instanceof Error ? fErr.message : 'Force delete disk failed'
                    }
                  })
                },
              }
              return
            }
            throw new Error(data.error || 'Delete disk failed')
          }
          if (data.operation) {
            vmTaskStore.upsertOperation(data.operation)
            void vmTaskStore.refreshOperations()
          } else {
            vmTaskStore.markTargetRecentlyDeleted(d.file_path)
            if (inspectContents.value) {
              inspectContents.value.disks = inspectContents.value.disks.filter((item) => item.file_path !== d.file_path)
            }
            void refreshAll()
          }
          pushSuccess(`Deleting unattached disk ${d.file_name}...`, 'VM Storage')
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Delete disk failed'
        }
      })
    },
  }
}

function openReassignFromInspect(d: VMDatastoreDiskItem) {
  reassignDiskItem.value = d
  const cands = vms.value.filter((v) => v.config.uuid !== d.vm_uuid)
  reassignDiskForm.value = {
    target_vm_uuid: cands[0]?.config.uuid || '',
    attach: true,
    controller: 'virtio-scsi-single',
    backup: true,
  }
}

async function submitReassignFromInspect() {
  if (!reassignDiskItem.value || !reassignDiskForm.value.target_vm_uuid) return
  const item = reassignDiskItem.value
  const targetName = vms.value.find((v) => v.config.uuid === reassignDiskForm.value.target_vm_uuid)?.config.name || 'target VM'
  await withBusy('reassign-inspect', async () => {
    try {
      const res = await fetch('/api/v1/vms/disks/reassign', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          source_vm_uuid: item.vm_uuid || '',
          unused_id: item.is_unused ? item.raw_disk_id : '',
          source_storage_id: inspectContents.value?.datastore.id || '',
          file_path: item.file_path,
          target_vm_uuid: reassignDiskForm.value.target_vm_uuid,
          attach: reassignDiskForm.value.attach,
          controller: reassignDiskForm.value.controller,
          backup: reassignDiskForm.value.backup,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Reassign disk failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([refreshAll(), vmTaskStore.refreshOperations()])
      if (inspectModalOpen.value && inspectContents.value) {
        await openInspectStorage(inspectContents.value.datastore, true)
      }
      reassignDiskItem.value = null
      pushSuccess(`Reassigning ${item.file_name} to "${targetName}".`, 'Task Queue')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Reassign disk failed'
    }
  })
}

function inspectSupports(content: 'images' | 'iso' | 'backup'): boolean {
  const ds = activeInspectDatastore.value
  if (!ds) return false
  if (ds.type === 'pbs') return content === 'backup'
  return !ds.content_types?.length || ds.content_types.includes(content)
}

async function openInspectStorage(ds: VMDatastore, preserveTab = false) {
  const sameStore = inspectModalOpen.value && activeInspectDatastore.value?.id === ds.id
  inspectTargetDatastore.value = ds
  if (!preserveTab && !sameStore) {
    const allowed = ds.type === 'pbs' ? ['backup'] : (ds.content_types?.length ? ds.content_types : ['images', 'iso', 'backup'])
    if (allowed.includes('images')) inspectTab.value = 'disks'
    else if (allowed.includes('iso')) inspectTab.value = 'isos'
    else inspectTab.value = 'backups'
    inspectContents.value = null
  }
  inspectModalOpen.value = true
  inspectLoading.value = true
  try {
    const res = await fetch(`/api/v1/vms/datastores/${encodeURIComponent(ds.id)}/contents`, { credentials: 'include' })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || 'Inspect storage failed')
    inspectContents.value = data
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Inspect storage failed'
  } finally {
    inspectLoading.value = false
  }
}

// Staged System Network & Bridges
function cloneSysNetConfig(c: NetworkConfig): NetworkConfig {
  return cloneNormalizedNetworkConfig(c)
}

function seedSysNetDraft(ov: NetworkOverview) {
  const base = buildNormalizedNetworkBaseline(ov)
  sysNetBaseline.value = base
  sysNetDraft.value = cloneNormalizedNetworkConfig(base)
}

const sysNetDirty = computed(() => diffNetworkConfigs(sysNetBaseline.value, sysNetDraft.value).dirty)

const displayBridges = computed<VMBridge[]>(() => {
  if (!sysNetDraft.value) return bridges.value
  const liveMap = new Map(bridges.value.map((b) => [b.name, b]))
  const baseBridgeNames = new Set((sysNetOverview.value?.config.interfaces || []).filter((i) => i.kind === 'bridge').map((i) => i.name))
  const out: VMBridge[] = []
  for (const cfg of sysNetDraft.value.interfaces || []) {
    if (cfg.kind !== 'bridge') continue
    const live = liveMap.get(cfg.name)
    out.push({
      name: cfg.name,
      display_name: cfg.name,
      node_id: live?.node_id,
      node_name: live?.node_name,
      type: (cfg.slaves?.length || 0) > 0 ? 'external' : 'internal',
      slaves: [...(cfg.slaves || [])],
      vlan_filtering: cfg.vlan_filtering !== false,
      mtu: cfg.mtu || live?.mtu || 1500,
      ipv4_mode: cfg.ipv4_mode,
      ipv4_address: cfg.ipv4_address || live?.ipv4_address || '',
      state: live?.state || (baseBridgeNames.has(cfg.name) ? 'down' : 'staged'),
      speed_mbps: live?.speed_mbps || 0,
      rx_bytes_sec: live?.rx_bytes_sec || 0,
      tx_bytes_sec: live?.tx_bytes_sec || 0,
      vm_count: live?.vm_count || 0,
    })
  }
  return out.sort((a, b) => a.name.localeCompare(b.name))
})

function bridgeStageBadge(name: string): '' | 'new' | 'modified' {
  const baseIfaces = sysNetBaseline.value?.interfaces || []
  const draftIfaces = sysNetDraft.value?.interfaces || []
  const base = baseIfaces.find((i) => i.name === name && i.kind === 'bridge')
  const draft = draftIfaces.find((i) => i.name === name && i.kind === 'bridge')
  if (!base && draft) return 'new'
  if (base && draft) {
    const baseEnslaved = buildEnslavedMap(baseIfaces)
    const draftEnslaved = buildEnslavedMap(draftIfaces)
    if (!areNormalizedInterfacesEqual(base, draft, baseEnslaved, draftEnslaved)) return 'modified'
  }
  return ''
}

function stopNetRollbackTimers() {
  if (netCountdownTimer !== null) {
    window.clearInterval(netCountdownTimer)
    netCountdownTimer = null
  }
  if (netProbeTimer !== null) {
    window.clearInterval(netProbeTimer)
    netProbeTimer = null
  }
}

function startNetRollbackCountdown(pendingId: string, seconds: number) {
  stopNetRollbackTimers()
  const sec = Math.max(1, seconds)
  netPendingModal.value = {
    pending_id: pendingId,
    remaining_sec: sec,
    deadline_ms: Date.now() + sec * 1000,
    status: 'checking',
  }
  netCountdownTimer = window.setInterval(() => {
    if (!netPendingModal.value) {
      stopNetRollbackTimers()
      return
    }
    const rem = Math.max(0, Math.ceil((netPendingModal.value.deadline_ms - Date.now()) / 1000))
    netPendingModal.value.remaining_sec = rem
    if (rem <= 0) {
      stopNetRollbackTimers()
      netPendingModal.value = null
      errMsg.value = 'Network confirmation timed out (30s). Settings were automatically rolled back.'
      void refreshAll()
    }
  }, 250)
  netProbeTimer = window.setInterval(async () => {
    if (!netPendingModal.value || confirmingNetPending.value || revertingNetPending.value) return
    try {
      const res = await fetch('/api/v1/system/network', { cache: 'no-store', credentials: 'include' })
      if (!res.ok) {
        if (netPendingModal.value) netPendingModal.value.status = 'reconnecting'
        return
      }
      const body = (await res.json()) as NetworkOverview
      if (!netPendingModal.value) return
      if (!body.pending_confirm) {
        stopNetRollbackTimers()
        netPendingModal.value = null
        await refreshAll()
        return
      }
      netPendingModal.value.status = 'reachable'
      if (body.pending_id === netPendingModal.value.pending_id && body.rollback_seconds && body.rollback_seconds > 0) {
        netPendingModal.value.deadline_ms = Date.now() + body.rollback_seconds * 1000
      }
    } catch {
      if (netPendingModal.value) netPendingModal.value.status = 'reconnecting'
    }
  }, 2000)
}

function openAddBridge() {
  bridgeModalMode.value = 'add'
  const existing = new Set(displayBridges.value.map((b) => b.name))
  let idx = 0
  while (existing.has(`vmbr${idx}`)) idx++
  bridgeForm.value = {
    name: `vmbr${idx}`,
    type: 'external',
    slaves: [],
    vlan_filtering: true,
    move_ip_from_slave: true,
    mtu: 1500,
    comment: '',
  }
  bridgeModalOpen.value = true
}

function openEditBridge(br: VMBridge) {
  bridgeModalMode.value = 'edit'
  bridgeForm.value = {
    name: br.name,
    type: (br.type as 'external' | 'internal') || 'external',
    slaves: [...(br.slaves || [])],
    vlan_filtering: br.vlan_filtering,
    move_ip_from_slave: false,
    mtu: br.mtu || 1500,
    comment: br.comment || '',
  }
  bridgeModalOpen.value = true
}

function saveBridge() {
  if (!sysNetDraft.value) return
  errMsg.value = ''
  const next = cloneSysNetConfig(sysNetDraft.value)
  const name = bridgeForm.value.name.trim() || 'vmbr0'
  const slaves = bridgeForm.value.type === 'external' ? [...bridgeForm.value.slaves] : []
  if (bridgeModalMode.value === 'add') {
    let ipv4Mode: 'none' | 'dhcp' | 'manual' = 'none'
    let ipv4Addr = ''
    let ipv4Mask = ''
    let ipv4GW = ''
    let setDefGW = false
    if (bridgeForm.value.move_ip_from_slave && slaves.length > 0) {
      for (const sName of slaves) {
        const sIface = next.interfaces.find((i) => i.name === sName)
        if (sIface) {
          if (sIface.ipv4_mode === 'manual' && sIface.ipv4_address) {
            ipv4Mode = 'manual'
            ipv4Addr = sIface.ipv4_address
            ipv4Mask = sIface.ipv4_netmask || '255.255.255.0'
            ipv4GW = sIface.ipv4_gateway || ''
          } else if (ipv4Mode === 'none') {
            ipv4Mode = 'dhcp'
          }
          if (sIface.set_default_gateway || next.default_gateway_interface === sName) {
            setDefGW = true
            sIface.set_default_gateway = false
          }
          sIface.ipv4_mode = 'none'
          sIface.ipv4_address = ''
          sIface.ipv4_netmask = ''
          sIface.ipv4_gateway = ''
        }
      }
      if (setDefGW) next.default_gateway_interface = name
    }
    next.interfaces.push({
      name,
      kind: 'bridge',
      slaves,
      vlan_filtering: bridgeForm.value.vlan_filtering,
      ipv4_mode: ipv4Mode,
      ipv4_address: ipv4Addr,
      ipv4_netmask: ipv4Mask,
      ipv4_gateway: ipv4GW,
      set_default_gateway: setDefGW,
      mtu: bridgeForm.value.mtu || 1500,
      ipv6_mode: 'off',
    })
  } else {
    const idx = next.interfaces.findIndex((i) => i.name === name)
    if (idx >= 0) {
      next.interfaces[idx] = {
        ...next.interfaces[idx],
        slaves,
        vlan_filtering: bridgeForm.value.vlan_filtering,
        mtu: bridgeForm.value.mtu || 1500,
      }
    }
  }
  sysNetDraft.value = next
  bridgeModalOpen.value = false
}

function deleteBridge(br: VMBridge) {
  if ((br.vm_count || 0) > 0) {
    errMsg.value = `Bridge ${br.name} is attached to ${br.vm_count} VM(s). Remove it from VM hardware first.`
    return
  }
  if (!sysNetDraft.value) return
  const next = cloneSysNetConfig(sysNetDraft.value)
  const target = next.interfaces.find((i) => i.name === br.name)
  if (target && target.slaves?.length) {
    const firstSlave = next.interfaces.find((i) => i.name === target.slaves![0])
    if (firstSlave && (target.ipv4_mode === 'manual' || target.set_default_gateway)) {
      firstSlave.ipv4_mode = target.ipv4_mode
      firstSlave.ipv4_address = target.ipv4_address
      firstSlave.ipv4_netmask = target.ipv4_netmask
      firstSlave.ipv4_gateway = target.ipv4_gateway
      firstSlave.set_default_gateway = target.set_default_gateway
      if (next.default_gateway_interface === target.name) {
        next.default_gateway_interface = firstSlave.name
      }
    }
  }
  next.interfaces = next.interfaces.filter((i) => i.name !== br.name)
  if (next.default_gateway_interface === br.name) next.default_gateway_interface = ''
  sysNetDraft.value = next
}

function revertStagedNetwork() {
  if (sysNetOverview.value) {
    seedSysNetDraft(sysNetOverview.value)
  }
}

async function applyStagedNetwork() {
  if (!sysNetDraft.value) return
  errMsg.value = ''
  await withBusy('apply-network', async () => {
    try {
      let body: (NetworkApplyResult & { error?: string }) | null = null
      try {
        const res = await fetch('/api/v1/system/network', {
          method: 'PUT',
          credentials: 'include',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ config: sysNetDraft.value, require_confirm: true }),
        })
        body = (await res.json()) as NetworkApplyResult & { error?: string }
        if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
      } catch (netErr) {
        if (netErr instanceof TypeError) {
          for (let attempt = 0; attempt < 5; attempt++) {
            await new Promise((r) => window.setTimeout(r, 1000))
            try {
              const ovRes = await fetch('/api/v1/system/network', { cache: 'no-store', credentials: 'include' })
              if (ovRes.ok) {
                const ov = (await ovRes.json()) as NetworkOverview
                if (ov.pending_confirm && ov.pending_id) {
                  startNetRollbackCountdown(ov.pending_id, ov.rollback_seconds || 30)
                  return
                }
              }
            } catch {
              // keep polling during bridge/DHCP switchover
            }
          }
        }
        throw netErr
      }
      if (body?.pending_confirm && body.pending_id) {
        startNetRollbackCountdown(body.pending_id, body.rollback_seconds || 30)
      } else {
        pushSuccess('Network configuration applied.', 'VM Network')
        await refreshAll()
      }
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Apply network failed'
    }
  })
}

async function confirmNetChange() {
  if (!netPendingModal.value || confirmingNetPending.value || revertingNetPending.value) return
  const pid = netPendingModal.value.pending_id
  confirmingNetPending.value = true
  try {
    const res = await fetch('/api/v1/system/network/confirm', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pending_id: pid }),
    })
    if (!res.ok) throw new Error('Confirm network failed')
    stopNetRollbackTimers()
    netPendingModal.value = null
    pushSuccess('Network reachability verified and saved.', 'VM Network')
    await refreshAll()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Confirm network failed'
  } finally {
    confirmingNetPending.value = false
  }
}

async function rollbackNetChange() {
  if (!netPendingModal.value || confirmingNetPending.value || revertingNetPending.value) return
  const pid = netPendingModal.value.pending_id
  revertingNetPending.value = true
  try {
    const res = await fetch('/api/v1/system/network/rollback', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pending_id: pid }),
    })
    if (!res.ok) throw new Error('Rollback network failed')
    stopNetRollbackTimers()
    netPendingModal.value = null
    pushSuccess('Network configuration reverted.', 'VM Network')
    await refreshAll()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Rollback network failed'
  } finally {
    revertingNetPending.value = false
  }
}

// Image Upload, Rename, Import from NAS
function openUploadISO() {
  isoUploadStorageID.value = isoStorageFilter.value || isoCapableDatastores.value[0]?.id || ''
  isoUploadFile.value = null
  isoUploadProgress.value = null
  isoDragOver.value = false
  isoUploadOpen.value = true
}

function onISOFilePicked(e: Event) {
  const input = e.target as HTMLInputElement | null
  const f = input?.files?.[0] || null
  if (f) {
    isoUploadFile.value = f
  }
  if (input) input.value = ''
}

function onISODrop(e: DragEvent) {
  isoDragOver.value = false
  const f = e.dataTransfer?.files?.[0] || null
  if (f) {
    isoUploadFile.value = f
  }
}

function navigateToVM(vmUuid?: string, fallbackName?: string, tab = 'summary', closeInspect = false) {
  if (!vmUuid) return
  const live = vms.value.find((v) => v.config.uuid === vmUuid)
  if (!live) return
  if (closeInspect) {
    inspectModalOpen.value = false
  }
  openVMWindow(live.config.uuid, live.config.name || fallbackName, tab)
}

async function scanStorages() {
  errMsg.value = ''
  await withBusy('scan-storages', async () => {
    try {
      const res = await fetch('/api/v1/vms/datastores/scan', {
        method: 'POST',
        credentials: 'include',
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Storage scan failed')
      const imported = Number(data.imported_count || 0)
      pushSuccess(
        imported > 0 ? `Discovered and imported ${imported} VM(s).` : 'Storage scan complete. No new VMs found.',
        'Storage Discovery'
      )
      await refreshAll()
      if (inspectModalOpen.value && inspectContents.value) {
        await openInspectStorage(inspectContents.value.datastore, true)
      }
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Storage scan failed'
    }
  })
}

function openMoveVMStorage(vmItem: VMDatastoreVMItem) {
  const srcId =
    vms.value.find((x) => x.config.uuid === vmItem.vm_uuid)?.config.storage_id ||
    inspectContents.value?.datastore.id ||
    ''
  const target = datastores.value.find(
    (d) =>
      d.enabled !== false &&
      d.type !== 'pbs' &&
      d.id !== srcId &&
      (!d.content_types?.length || d.content_types.includes('images'))
  )
  moveVMStorageModal.value = {
    open: true,
    vm_uuid: vmItem.vm_uuid,
    vm_name: vmItem.vm_name || vmItem.vm_uuid,
    source_storage_id: srcId,
    target_storage_id: target?.id || '',
    move_disks: true,
  }
}

async function submitMoveVMStorage() {
  if (!moveVMStorageModal.value.vm_uuid || !moveVMStorageModal.value.target_storage_id) return
  errMsg.value = ''
  await withBusy('move-vm-storage', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(moveVMStorageModal.value.vm_uuid)}/move-storage`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          target_storage_id: moveVMStorageModal.value.target_storage_id,
          move_disks: moveVMStorageModal.value.move_disks,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Failed to relocate VM storage')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      moveVMStorageModal.value.open = false
      pushSuccess(`Relocating ${moveVMStorageModal.value.vm_name} in background.`, 'Task Queue', {
        actionLabel: 'View Task Queue',
        onAction: () => emit('open-task-monitor'),
      })
      await vmTaskStore.refreshOperations()
      await refreshAll()
      if (inspectModalOpen.value && inspectContents.value) {
        await openInspectStorage(inspectContents.value.datastore, true)
      }
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Failed to relocate VM storage'
    }
  })
}

async function clearAllVMMetrics() {
  clearingAllMetrics.value = true
  errMsg.value = ''
  try {
    const res = await fetch('/api/v1/vms/metrics', {
      method: 'DELETE',
      credentials: 'include',
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to clear statistics')
    confirmClearAllMetricsOpen.value = false
    pushSuccess('Cleared all VM historical statistics.', 'VMM Telemetry')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to clear statistics'
  } finally {
    clearingAllMetrics.value = false
  }
}

function submitISOUpload() {
  if (!isoUploadFile.value || !isoUploadStorageID.value) return
  const file = isoUploadFile.value
  const storageID = isoUploadStorageID.value
  const ds = datastores.value.find((d) => d.id === storageID)
  vmTaskStore.enqueueISOUpload([file], storageID, ds?.name || storageID, () => {
    void refreshAll()
  })
  isoUploadOpen.value = false
  isoUploadFile.value = null
  isoUploadProgress.value = null
  pushSuccess(`Uploading ${file.name} in background (track progress in Task Manager).`, 'ISO Upload')
}

function openRenameISO(img: VMImage) {
  renameIsoModal.value = {
    open: true,
    file_path: img.full_path,
    current_name: img.name,
    new_name: img.name,
  }
}

async function submitRenameISO() {
  const newName = renameIsoModal.value.new_name.trim()
  if (!newName || !renameIsoModal.value.file_path) return
  errMsg.value = ''
  await withBusy('rename-iso', async () => {
    try {
      const res = await fetch('/api/v1/vms/images/rename', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          file_path: renameIsoModal.value.file_path,
          new_name: newName,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Rename ISO failed')
      renameIsoModal.value.open = false
      pushSuccess(`Renamed ISO to ${newName}.`, 'ISO Images')
      await refreshAll()
      if (inspectModalOpen.value && inspectContents.value) {
        await openInspectStorage(inspectContents.value.datastore, true)
      }
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Rename ISO failed'
    }
  })
}

function openImportNASISO() {
  importNasIsoModal.value = {
    open: true,
    pickerOpen: false,
    source_path: '',
    target_storage_id: isoStorageFilter.value || isoCapableDatastores.value[0]?.id || '',
    delete_source: false,
  }
}

async function submitImportNASISO() {
  if (!importNasIsoModal.value.source_path || !importNasIsoModal.value.target_storage_id) return
  errMsg.value = ''
  await withBusy('import-nas-iso', async () => {
    try {
      const res = await fetch('/api/v1/vms/images/import-nas', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          source_path: importNasIsoModal.value.source_path,
          target_storage_id: importNasIsoModal.value.target_storage_id,
          delete_source: importNasIsoModal.value.delete_source,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Import ISO failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      importNasIsoModal.value.open = false
      pushSuccess(
        `${importNasIsoModal.value.delete_source ? 'Moving' : 'Copying'} ISO from NAS to storage.`,
        'Task Queue',
        { actionLabel: 'View Task Queue', onAction: () => emit('open-task-monitor') }
      )
      await vmTaskStore.refreshOperations()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Import ISO failed'
    }
  })
}

function deleteImage(img: VMImage) {
  confirmAction.value = {
    title: 'Delete ISO Image',
    message: `Permanently delete "${img.name}" from storage "${img.storage_name || img.storage_id}"?`,
    confirmLabel: 'Delete ISO',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-img-${img.id}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/images?path=${encodeURIComponent(img.full_path)}`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Delete ISO failed')
          if (data.operation) {
            vmTaskStore.upsertOperation(data.operation)
            void vmTaskStore.refreshOperations()
          } else {
            vmTaskStore.markTargetRecentlyDeleted(img.full_path)
            images.value = images.value.filter((item) => item.full_path !== img.full_path && item.id !== img.id)
            if (inspectContents.value) {
              inspectContents.value.isos = inspectContents.value.isos.filter((item) => item.full_path !== img.full_path)
            }
            void refreshAll()
          }
          pushSuccess(`Deleting ISO ${img.name}...`, 'ISO Images')
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Delete ISO failed'
        }
      })
    },
  }
}

// Backup Scheduler
function openAddBackupJob() {
  jobModalTab.value = 'general'
  scheduleDropdownOpen.value = false
  jobVmSearch.value = ''
  jobModalErr.value = ''
  jobForm.value = {
    id: '',
    enabled: true,
    node: '',
    storage_id: backupCapableDatastores.value[0]?.id || '',
    schedule: '03:00',
    selection_mode: 'all',
    vm_uuids: [],
    vmids: [],
    mode: 'snapshot',
    compress: 'zstd',
    comment: '',
    use_storage_default: false,
    retention: { keep_all: false, keep_last: 3, keep_daily: 7, keep_weekly: 4 },
    note_template: '{{guestname}}',
    bandwidth_limit_mbps: 0,
    zstd_threads: 0,
    repeat_missed: false,
    created_at: '',
  }
  jobModalOpen.value = true
}

function openEditBackupJob(j: VMBackupScheduleJob) {
  jobModalTab.value = 'general'
  scheduleDropdownOpen.value = false
  jobVmSearch.value = ''
  jobModalErr.value = ''
  jobForm.value = JSON.parse(JSON.stringify(j))
  if (!jobForm.value.retention) jobForm.value.retention = {}
  if (!Array.isArray(jobForm.value.vm_uuids)) jobForm.value.vm_uuids = []
  if (!Array.isArray(jobForm.value.vmids)) jobForm.value.vmids = []
  jobModalOpen.value = true
}

async function saveBackupJob() {
  errMsg.value = ''
  jobModalErr.value = ''
  await withBusy('save-job', async () => {
    try {
      const payload = JSON.parse(JSON.stringify(jobForm.value))
      if (payload.retention) {
        for (const k of ['keep_last', 'keep_hourly', 'keep_daily', 'keep_weekly', 'keep_monthly', 'keep_yearly']) {
          payload.retention[k] = Number(payload.retention[k]) || 0
        }
      }
      const isEdit = Boolean(payload.id)
      const url = isEdit ? `/api/v1/vms/backup-jobs/${encodeURIComponent(payload.id)}` : '/api/v1/vms/backup-jobs'
      const res = await fetch(url, {
        method: isEdit ? 'PUT' : 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Save backup job failed')
      jobModalOpen.value = false
      pushSuccess('Backup schedule saved.', 'Backup Scheduler')
      await refreshAll()
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Save backup job failed'
      jobModalErr.value = msg
      errMsg.value = msg
    }
  })
}

async function runBackupJobNow(j: VMBackupScheduleJob) {
  await withBusy(`run-job-${j.id}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/backup-jobs/${encodeURIComponent(j.id)}/run`, {
        method: 'POST',
        credentials: 'include',
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Run job failed')
      pushSuccess(`Backup job ${j.id} started in task queue.`, 'Task Queue', {
        actionLabel: 'View Task Queue',
        onAction: () => emit('open-task-monitor'),
      })
      void vmTaskStore.refreshOperations()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Run job failed'
    }
  })
}

function deleteBackupJob(j: VMBackupScheduleJob) {
  confirmAction.value = {
    title: 'Delete Backup Schedule',
    message: `Delete backup schedule job "${j.id}"?`,
    confirmLabel: 'Delete Schedule',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-job-${j.id}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/backup-jobs/${encodeURIComponent(j.id)}`, {
            method: 'DELETE',
            credentials: 'include',
          })
          if (!res.ok) throw new Error('Delete backup job failed')
          backupJobs.value = backupJobs.value.filter((item) => item.id !== j.id)
          pushSuccess(`Deleted backup schedule ${j.id}.`, 'Backup Scheduler')
          void refreshAll()
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Delete backup job failed'
        }
      })
    },
  }
}

async function toggleBackupProtect(b: VMBackupRecord) {
  await withBusy(`protect-bkp-${b.file_path}`, async () => {
    try {
      const res = await fetch('/api/v1/vms/backups/protect', {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file_path: b.file_path, protected: !b.protected }),
      })
      if (!res.ok) throw new Error('Toggle protect failed')
      await refreshAll()
      if (inspectModalOpen.value && inspectContents.value) {
        await openInspectStorage(inspectContents.value.datastore, true)
      }
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Toggle protect failed'
    }
  })
}

function deleteBackupArchive(b: VMBackupRecord) {
  if (b.protected) return
  confirmAction.value = {
    title: 'Delete Backup Archive',
    message: `Permanently delete backup "${b.file_name}"?`,
    confirmLabel: 'Delete Backup',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-bkp-${b.file_path}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/backups?file_path=${encodeURIComponent(b.file_path)}`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Delete backup failed')
          if (data.operation) {
            vmTaskStore.upsertOperation(data.operation)
            void vmTaskStore.refreshOperations()
          } else {
            vmTaskStore.markTargetRecentlyDeleted(b.file_path)
            allBackups.value = allBackups.value.filter((item) => item.file_path !== b.file_path)
            if (inspectContents.value) {
              inspectContents.value.backups = inspectContents.value.backups.filter((item) => item.file_path !== b.file_path)
            }
            void refreshAll()
          }
          pushSuccess(`Deleting backup ${b.file_name}...`, 'VM Backups')
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Delete backup failed'
        }
      })
    },
  }
}

// Settings
async function saveSettings() {
  errMsg.value = ''
  await withBusy('save-settings', async () => {
    try {
      const res = await fetch('/api/v1/vms/settings', {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(settingsForm.value),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Save settings failed')
      serverSettings.value = data
      settingsForm.value = { ...data }
      pushSuccess('VMM global settings saved. Boot Splash changes take effect on next VM start or reboot.', 'VMM Settings')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Save settings failed'
    }
  })
}

async function installPBS() {
  await withBusy('install-pbs', async () => {
    try {
      const res = await fetch('/api/v1/vms/pbs/install', { method: 'POST', credentials: 'include' })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'PBS install failed')
      pbsStatus.value = data
      pushSuccess(`Installed proxmox-backup-client${data.version ? ` (${data.version})` : ''}.`, 'VMM Settings')
      await refreshAll()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'PBS install failed'
    }
  })
}

watch(
  () => vmTaskStore.state.lastCompletedSeq,
  () => {
    void refreshAll()
    if (inspectModalOpen.value && inspectContents.value) {
      void openInspectStorage(inspectContents.value.datastore, true)
    }
  }
)

function formatBytes(b: number): string {
  if (!b) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let i = 0
  let v = b
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

let unsubOpFinished: (() => void) | null = null
let unsubVMsChanged: (() => void) | null = null

const restoreBackupTargetVM = computed(() =>
  restoreBackupModal.value.target_vm_uuid
    ? vms.value.find((v) => v.config.uuid === restoreBackupModal.value.target_vm_uuid) || null
    : null,
)
const restoreBackupMustStop = computed(() =>
  Boolean(restoreBackupTargetVM.value && restoreBackupTargetVM.value.status !== 'stopped'),
)

onMounted(() => {
  vmTaskStore.startStream()
  void refreshAll()
  let storageTick = 0
  pollTimer = window.setInterval(() => {
    storageTick++
    if (!vmTaskStore.state.sseConnected || telemetryError.value !== '' || !hasLoadedOnce.value || storageTick % 2 === 0) {
      void refreshAll()
    }
  }, 4000)
  unsubVMsChanged = onServerEvent('vms.changed', () => {
    void refreshAll()
  })
  unsubOpFinished = vmTaskStore.onOperationFinished((op) => {
    if (op.kind === 'vm_delete' && op.vm_uuid && op.status === 'completed') {
      vms.value = vms.value.filter((v) => v.config.uuid !== op.vm_uuid)
      if (selectedVMUUID.value === op.vm_uuid) selectedVMUUID.value = null
    }
    if (op.kind === 'disk_delete' && op.target_id && inspectContents.value && op.status === 'completed') {
      inspectContents.value.disks = inspectContents.value.disks.filter(
        (d) => d.raw_disk_id !== op.target_id && d.file_path !== op.target_id,
      )
    }
    void refreshAll()
  })
})

onBeforeUnmount(() => {
  if (pollTimer) window.clearInterval(pollTimer)
  if (unsubVMsChanged) {
    unsubVMsChanged()
    unsubVMsChanged = null
  }
  if (unsubOpFinished) {
    unsubOpFinished()
    unsubOpFinished = null
  }
  stopNetRollbackTimers()
})
</script>

<template>
  <div
    class="flex h-full text-xs"
    style="background-color: var(--puq-bg-window); color: var(--puq-text);"
  >
    <!-- Left Navigation Sidebar -->
    <aside
      class="w-48 shrink-0 border-r p-2.5 flex flex-col justify-between"
      style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
    >
      <div class="space-y-1">
        <div class="px-2.5 py-1.5 text-[10px] font-bold uppercase tracking-wider" style="color: var(--puq-text-muted);">
          Virtualization
        </div>
        <button
          v-for="nav in [
            { id: 'overview', label: 'Overview', icon: Activity },
            { id: 'vms', label: 'Virtual Machine', icon: Cpu },
            { id: 'storage', label: 'Storage', icon: HardDrive },
            { id: 'backup', label: 'Backup', icon: CalendarClock },
            { id: 'network', label: 'Network', icon: Network },
            { id: 'image', label: 'ISO', icon: Disc },
            { id: 'settings', label: 'Settings', icon: Settings },
            { id: 'log', label: 'Log', icon: ScrollText },
          ]"
          :key="nav.id"
          type="button"
          class="flex w-full items-center gap-2.5 rounded-lg px-3 py-2 text-left font-medium transition cursor-pointer"
          :class="activeSection === nav.id ? 'bg-[#0077e6] text-white' : 'hover:opacity-85'"
          @click="activeSection = nav.id as SectionId"
        >
          <component :is="nav.icon" class="h-4 w-4 shrink-0" />
          <span>{{ nav.label }}</span>
        </button>
      </div>

      <div class="space-y-1.5 pt-2 border-t" style="border-color: var(--puq-border);">
        <button
          type="button"
          class="flex w-full items-center justify-between rounded-lg border px-3 py-2 text-xs font-medium cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="emit('open-task-monitor')"
        >
          <span class="flex items-center gap-2">
            <History class="h-3.5 w-3.5 text-[#0077e6]" />
            <span>Task Queue</span>
          </span>
          <span
            v-if="vmTaskStore.activeCount.value > 0"
            class="rounded-full bg-[#0077e6] px-1.5 py-0.5 text-[10px] font-bold text-white"
          >
            {{ vmTaskStore.activeCount.value }}
          </span>
        </button>
      </div>
    </aside>

    <!-- Main Content Area -->
    <div class="flex-1 flex flex-col min-w-0">
      <div v-if="telemetryError" class="border-b border-amber-500/40 bg-amber-500/15 px-4 py-2 text-amber-200 flex flex-wrap items-center justify-between gap-2">
        <span>{{ telemetryError }}</span>
        <div class="flex items-center gap-2">
          <button
            type="button"
            class="rounded border border-amber-400/40 px-2.5 py-0.5 text-[11px] font-medium hover:bg-amber-500/20 cursor-pointer"
            @click="void refreshAll()"
          >
            Retry
          </button>
          <button
            v-if="isAdmin"
            type="button"
            :disabled="restartingVMService"
            class="rounded bg-amber-500/25 border border-amber-400/50 px-2.5 py-0.5 text-[11px] font-semibold hover:bg-amber-500/35 disabled:opacity-50 cursor-pointer"
            @click="void restartVMService()"
          >
            {{ restartingVMService ? 'Restarting...' : 'Restart VM Service' }}
          </button>
        </div>
      </div>

      <div v-if="errMsg" class="border-b border-rose-500/30 bg-rose-500/15 px-4 py-2 text-rose-300 flex justify-between">
        <span>{{ errMsg }}</span>
        <button type="button" class="underline cursor-pointer" @click="errMsg = ''">Dismiss</button>
      </div>

      <!-- OVERVIEW -->
      <div v-if="activeSection === 'overview'" class="flex-1 overflow-y-auto p-5">
        <VMMOverviewPanel
          :overview="overview"
          :vms="vms"
          :datastores="datastores"
          :settings="serverSettings"
          :active-task-count="vmTaskStore.activeCount.value"
          :refreshing="isBusy('ov-refresh')"
          :loading="initialLoading && !hasLoadedOnce"
          :telemetry-error="telemetryError"
          :is-admin="isAdmin"
          @refresh="withBusy('ov-refresh', () => refreshAll())"
          @navigate="(tab) => activeSection = tab as SectionId"
          @open-create="createWizardOpen = true"
          @open-import="importWizardOpen = true"
          @open-tasks="emit('open-task-monitor')"
          @open-vm="(v) => openVMWindow(v.config.uuid, v.config.name, 'summary')"
        />
      </div>

      <!-- VIRTUAL MACHINES -->
      <div v-else-if="activeSection === 'vms'" class="flex-1 flex flex-col min-h-0">
        <div
          class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
        >
          <div class="flex flex-wrap items-center gap-1.5">
            <button
              v-if="isAdmin"
              type="button"
              class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-semibold hover:bg-[#0066cc] cursor-pointer"
              @click="createWizardOpen = true"
            >
              <Plus class="h-3.5 w-3.5" />
              <span>Create</span>
            </button>
            <button
              v-if="isAdmin"
              type="button"
              class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="importWizardOpen = true"
            >
              <span>Import</span>
            </button>
            <button
              type="button"
              :disabled="!selectedVM"
              class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 font-medium disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click.stop="selectedVM && openVMWindow(selectedVM.config.uuid, selectedVM.config.name, 'summary')"
            >
              <Edit3 class="h-3.5 w-3.5" />
              <span>Manage / Edit</span>
            </button>
            <button
              type="button"
              :disabled="!selectedVM"
              class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 font-medium disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click.stop="selectedVM && openVMWindow(selectedVM.config.uuid, selectedVM.config.name, 'console')"
            >
              <Monitor class="h-3.5 w-3.5" />
              <span>Console</span>
            </button>
            <button
              type="button"
              :disabled="!selectedVM || selectedVM.storage_broken || isVMRowRunning(selectedVM) || isVMRowLocked(selectedVM) || isBusy(`vm-start-${selectedVM?.config.uuid}`)"
              :title="selectedVM?.storage_broken ? (selectedVM.storage_error || 'Backing storage is broken') : ''"
              class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 font-medium disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border);"
              @click="selectedVM && vmPowerAction(selectedVM.config.uuid, 'start', selectedVM.config.name)"
            >
              <PuqLoader v-if="isBusy(`vm-start-${selectedVM?.config.uuid}`)" variant="spinner" size="xs" />
              <Play v-else class="h-3.5 w-3.5 text-emerald-400" />
              <span>Start</span>
            </button>
            <button
              type="button"
              :disabled="!selectedVM || !isVMRowRunning(selectedVM) || isVMRowLocked(selectedVM) || isBusy(`vm-shutdown-${selectedVM?.config.uuid}`)"
              class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 font-medium disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border);"
              @click="selectedVM && vmPowerAction(selectedVM.config.uuid, 'shutdown', selectedVM.config.name)"
            >
              <PuqLoader v-if="isBusy(`vm-shutdown-${selectedVM?.config.uuid}`)" variant="spinner" size="xs" />
              <Power v-else class="h-3.5 w-3.5 text-amber-400" />
              <span>Shutdown</span>
            </button>
            <button
              type="button"
              :disabled="!selectedVM || !isVMRowRunning(selectedVM) || isVMRowLocked(selectedVM) || isBusy(`vm-stop-${selectedVM?.config.uuid}`)"
              class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 font-medium disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border);"
              @click="selectedVM && vmPowerAction(selectedVM.config.uuid, 'stop', selectedVM.config.name)"
            >
              <PuqLoader v-if="isBusy(`vm-stop-${selectedVM?.config.uuid}`)" variant="spinner" size="xs" />
              <Square v-else class="h-3.5 w-3.5 text-rose-400" />
              <span>Stop</span>
            </button>
            <button
              v-if="isAdmin"
              type="button"
              :disabled="!selectedVM || isVMRowLocked(selectedVM) || isBusy(`vm-clone-${selectedVM?.config.uuid}`)"
              class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 font-medium disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border);"
              @click="selectedVM && openCloneVMModal(selectedVM)"
            >
              <PuqLoader v-if="isBusy(`vm-clone-${selectedVM?.config.uuid}`)" variant="spinner" size="xs" />
              <span>Clone</span>
            </button>
            <button
              v-if="isAdmin"
              type="button"
              :disabled="!selectedVM || (!selectedVM.storage_broken && (isVMRowRunning(selectedVM) || isVMRowLocked(selectedVM))) || isBusy(`vm-delete-${selectedVM?.config.uuid}`)"
              class="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 px-2.5 py-1.5 text-rose-400 font-medium disabled:opacity-40 cursor-pointer"
              @click="deleteSelectedVM"
            >
              <PuqLoader v-if="isBusy(`vm-delete-${selectedVM?.config.uuid}`)" variant="spinner" size="xs" />
              <Trash2 v-else class="h-3.5 w-3.5" />
              <span>{{ selectedVM?.storage_broken ? 'Force Delete' : 'Delete' }}</span>
            </button>
          </div>
          <div class="flex items-center gap-2">
            <div class="inline-flex rounded-lg border overflow-hidden text-[11px]" style="border-color: var(--puq-border);">
              <button type="button" class="px-2.5 py-1 cursor-pointer" :class="vmViewMode === 'flat' ? 'bg-[#0077e6] text-white font-semibold' : ''" @click="setVMViewMode('flat')">List</button>
              <button type="button" class="px-2.5 py-1 cursor-pointer" :class="vmViewMode === 'pools' ? 'bg-[#0077e6] text-white font-semibold' : ''" @click="setVMViewMode('pools')">Pools ({{ pools.length }})</button>
            </div>
            <button v-if="isAdmin" type="button" class="rounded-lg border px-2.5 py-1.5 text-[11px] font-medium cursor-pointer" style="border-color: var(--puq-border);" @click="openCreatePool">+ Pool</button>
            <input
              v-model="vmSearch"
              type="text"
              placeholder="Search VM, IP, or tag:..."
              class="w-48 rounded-lg border px-2.5 py-1.5 text-xs"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
            />
          </div>
        </div>

        <div class="flex-1 overflow-y-auto p-4">
          <div v-if="vmViewMode === 'pools'" class="mb-4 space-y-2.5">
            <div v-for="p in pools" :key="p.id" class="rounded-xl border p-3 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2">
                  <span class="h-2.5 w-2.5 rounded-full" :style="{ backgroundColor: p.color || '#0077e6' }" />
                  <span class="font-semibold text-xs">{{ p.name }}</span>
                  <span class="text-[11px]" style="color: var(--puq-text-muted);">{{ filteredVMs.filter((v) => v.config.pool_id === p.id).length }} VM(s)</span>
                  <span v-if="p.quotas?.max_vms" class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">Max VMs: {{ p.quotas.max_vms }}</span>
                </div>
                <div v-if="isAdmin" class="flex items-center gap-1.5 text-[11px]">
                  <button type="button" class="rounded border px-2 py-0.5 cursor-pointer" style="border-color: var(--puq-border);" @click="runPoolBatchAction(p, 'start')">Start Pool</button>
                  <button type="button" class="rounded border px-2 py-0.5 cursor-pointer" style="border-color: var(--puq-border);" @click="runPoolBatchAction(p, 'shutdown')">Shutdown Pool</button>
                  <button type="button" class="rounded border px-2 py-0.5 cursor-pointer" style="border-color: var(--puq-border);" @click="openEditPool(p)">Edit</button>
                  <button type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-rose-400 cursor-pointer" @click="deletePoolById(p)">Delete</button>
                </div>
              </div>
              <div v-if="filteredVMs.filter((v) => v.config.pool_id === p.id).length > 0" class="flex flex-wrap gap-1.5">
                <button v-for="pv in filteredVMs.filter((v) => v.config.pool_id === p.id)" :key="pv.config.uuid" type="button" class="rounded-lg border px-2.5 py-1 text-[11px] hover:border-[#0077e6] cursor-pointer" style="border-color: var(--puq-border);" @click="openVMWindow(pv.config.uuid, pv.config.name, 'summary')">
                  {{ pv.config.name }} <span class="opacity-65">({{ pv.status }})</span>
                </button>
              </div>
            </div>
            <div class="rounded-xl border p-3 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="font-semibold text-xs">Unassigned ({{ filteredVMs.filter((v) => !v.config.pool_id).length }})</div>
              <div class="flex flex-wrap gap-1.5">
                <button v-for="uv in filteredVMs.filter((v) => !v.config.pool_id)" :key="uv.config.uuid" type="button" class="rounded-lg border px-2.5 py-1 text-[11px] hover:border-[#0077e6] cursor-pointer" style="border-color: var(--puq-border);" @click="openVMWindow(uv.config.uuid, uv.config.name, 'summary')">
                  {{ uv.config.name }} <span class="opacity-65">({{ uv.status }})</span>
                </button>
              </div>
            </div>
          </div>
          <div class="mb-2 text-[11px]" style="color: var(--puq-text-muted);">
            Tip: Double-click any virtual machine row to open its full management window (Console, Hardware, Snapshots, Backups).
          </div>
          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2 text-left">Name</th>
                  <th class="px-3 py-2 text-left">Status</th>
                  <th class="px-3 py-2 text-left">CPU</th>
                  <th class="px-3 py-2 text-left">Memory</th>
                  <th class="px-3 py-2 text-left">Disk I/O</th>
                  <th class="px-3 py-2 text-left">IP Address</th>
                  <th class="px-3 py-2 text-right">Manage</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-if="!hasLoadedOnce && initialLoading">
                  <td colspan="7" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
                    <div class="inline-flex items-center gap-2">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>Loading virtual machines...</span>
                    </div>
                  </td>
                </tr>
                <tr v-else-if="filteredVMs.length === 0">
                  <td colspan="7" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
                    {{ telemetryError ? 'Virtual machine list unavailable while VM service is not responding.' : 'No virtual machines found. Click Create to provision one.' }}
                  </td>
                </tr>
                <tr
                  v-for="v in filteredVMs"
                  :key="v.config.uuid"
                  class="cursor-pointer transition"
                  :class="selectedVMUUID === v.config.uuid ? 'bg-[#0077e6]/15' : 'puq-table-row'"
                  @click="selectedVMUUID = v.config.uuid"
                  @dblclick.stop="openVMWindow(v.config.uuid, v.config.name, 'summary')"
                >
                  <td class="px-3 py-2.5">
                    <div class="font-semibold">{{ v.config.name }}</div>
                    <div
                      v-for="op in vmTaskStore.runningOpsForVM(v.config.uuid)"
                      :key="op.id"
                      class="mt-1 inline-flex items-center gap-1.5 rounded px-1.5 py-0.5 text-[10px]"
                      :class="op.action === 'delete' || op.kind === 'vm_delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span class="truncate max-w-44">{{ op.phase || op.title }} ({{ Math.round(op.percent) }}%)</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5">
                    <div class="flex flex-wrap items-center gap-1">
                      <span
                        class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                        :class="vmRowStatusBadgeClass(effectiveVMRowStatus(v))"
                      >
                        {{ vmRowStatusLabel(effectiveVMRowStatus(v)) }}
                      </span>
                      <span
                        v-if="v.storage_broken"
                        :title="v.storage_error || 'Backing storage is crashed or read-only'"
                        class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                        :class="v.storage_read_only ? 'bg-amber-500/20 text-amber-400' : 'bg-rose-500/20 text-rose-400'"
                      >
                        {{ v.storage_read_only ? 'Storage RO' : 'Storage Broken' }}
                      </span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 min-w-[140px]">
                    <div class="flex items-center justify-between font-mono text-[11px] mb-1">
                      <span :class="isVMRowRunning(v) ? pctTextClass(v.host_cpu_percent || 0, cpuAlertThreshold) : ''">
                        {{ isVMRowRunning(v) ? `${(v.host_cpu_percent || 0).toFixed(1)}%` : '0.0%' }}
                      </span>
                      <span style="color: var(--puq-text-muted);">{{ (v.config.hardware.sockets || 1) * (v.config.hardware.cores || 1) }} vCPU</span>
                    </div>
                    <div class="h-1.5 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                      <div
                        class="h-full transition-all duration-300"
                        :class="barColorClass(isVMRowRunning(v) ? (v.host_cpu_percent || 0) : 0, cpuAlertThreshold, 'bg-[#0077e6]')"
                        :style="{ width: `${isVMRowRunning(v) ? Math.min(100, v.host_cpu_percent || 0) : 0}%` }"
                      />
                    </div>
                  </td>
                  <td class="px-3 py-2.5 min-w-[160px]">
                    <div class="flex items-center justify-between font-mono text-[11px] mb-1">
                      <span
                        :class="isVMRowRunning(v) ? pctTextClass(((v.host_mem_bytes || 0) / ((v.config.hardware.memory_mb || 1) * 1024 * 1024)) * 100, memAlertThreshold) : ''"
                      >
                        {{ isVMRowRunning(v) ? `${Math.round((v.host_mem_bytes || 0) / (1024 * 1024))} MiB` : '0 MiB' }}
                      </span>
                      <span style="color: var(--puq-text-muted);">/ {{ v.config.hardware.memory_mb }} MiB</span>
                    </div>
                    <div class="h-1.5 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                      <div
                        class="h-full transition-all duration-300"
                        :class="barColorClass(isVMRowRunning(v) ? ((v.host_mem_bytes || 0) / ((v.config.hardware.memory_mb || 1) * 1024 * 1024)) * 100 : 0, memAlertThreshold, 'bg-emerald-500')"
                        :style="{ width: `${isVMRowRunning(v) ? Math.min(100, ((v.host_mem_bytes || 0) / ((v.config.hardware.memory_mb || 1) * 1024 * 1024)) * 100) : 0}%` }"
                      />
                    </div>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap">
                    <template v-if="isVMRowRunning(v)">
                      <div class="flex items-center gap-2">
                        <span class="text-sky-400">R {{ formatBytes(v.disk_read_bytes_sec || 0) }}/s</span>
                        <span class="text-amber-400">W {{ formatBytes(v.disk_write_bytes_sec || 0) }}/s</span>
                      </div>
                      <div class="text-[10px]" style="color: var(--puq-text-muted);">
                        {{ Math.round((v.disk_read_iops || 0) + (v.disk_write_iops || 0)) }} IOPS
                      </div>
                    </template>
                    <span v-else style="color: var(--puq-text-muted);">—</span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px]">
                    {{ v.guest_ips?.length ? v.guest_ips.join(', ') : '—' }}
                  </td>
                  <td class="px-3 py-2.5 text-right space-x-1">
                    <button
                      type="button"
                      class="rounded border px-2 py-0.5 text-[11px] hover:bg-[#0077e6] hover:text-white cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click.stop="openVMWindow(v.config.uuid, v.config.name, 'summary')"
                    >
                      Open
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <!-- BACKUP SCHEDULER & ARCHIVES -->
      <div v-else-if="activeSection === 'backup'" class="flex-1 overflow-y-auto p-5 space-y-4">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="rounded-lg px-3 py-1.5 font-semibold cursor-pointer"
              :class="backupSubTab === 'jobs' ? 'bg-[#0077e6] text-white' : ''"
              :style="backupSubTab !== 'jobs' ? { backgroundColor: 'var(--puq-bg-card)' } : undefined"
              @click="backupSubTab = 'jobs'"
            >
              Backup Schedule Jobs
            </button>
            <button
              type="button"
              class="rounded-lg px-3 py-1.5 font-semibold cursor-pointer"
              :class="backupSubTab === 'archives' ? 'bg-[#0077e6] text-white' : ''"
              :style="backupSubTab !== 'archives' ? { backgroundColor: 'var(--puq-bg-card)' } : undefined"
              @click="backupSubTab = 'archives'"
            >
              All Backups ({{ allBackups.length }})
            </button>
          </div>
          <button
            v-if="isAdmin && backupSubTab === 'jobs'"
            type="button"
            class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-semibold cursor-pointer"
            @click="openAddBackupJob"
          >
            <Plus class="h-3.5 w-3.5" />
            <span>Add Backup Job</span>
          </button>
        </div>

        <div v-if="backupSubTab === 'jobs'" class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2 text-left">Enabled</th>
                <th class="px-3 py-2 text-left">Storage</th>
                <th class="px-3 py-2 text-left">Schedule</th>
                <th class="px-3 py-2 text-left">Next Run</th>
                <th class="px-3 py-2 text-left">Virtual Machines</th>
                <th class="px-3 py-2 text-left">Last Status</th>
                <th class="px-3 py-2 text-left">Comment</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr v-if="backupJobs.length === 0">
                <td colspan="8" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">No scheduled backup jobs configured.</td>
              </tr>
              <tr v-for="j in backupJobs" :key="j.id">
                <td class="px-3 py-2">{{ j.enabled ? 'Yes' : 'No' }}</td>
                <td class="px-3 py-2">{{ dsNameById(j.storage_id, j.storage_id) }}</td>
                <td class="px-3 py-2 font-mono">{{ j.schedule }}</td>
                <td class="px-3 py-2 font-mono text-[11px]">{{ j.next_run_at || '—' }}</td>
                <td class="px-3 py-2">
                  <span v-if="j.selection_mode === 'all'" class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-400">
                    All VMs ({{ vms.length }})
                  </span>
                  <div v-else class="flex flex-wrap items-center gap-1">
                    <span class="text-[10px] uppercase font-semibold" style="color: var(--puq-text-muted);">
                      {{ j.selection_mode === 'exclude' ? 'Exclude:' : 'Include:' }}
                    </span>
                    <button
                      v-for="uid in (j.vm_uuids || [])"
                      :key="uid"
                      type="button"
                      class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300 hover:bg-sky-500/30 cursor-pointer"
                      @pointerdown.stop
                      @click.stop="navigateToVM(uid, vms.find((x) => x.config.uuid === uid)?.config.name || uid, 'backup')"
                    >
                      {{ vms.find((x) => x.config.uuid === uid)?.config.name || uid.slice(0, 8) }}
                    </button>
                    <span v-if="!j.vm_uuids?.length" class="text-[11px]" style="color: var(--puq-text-muted);">—</span>
                  </div>
                </td>
                <td class="px-3 py-2 text-[11px]">
                  <span
                    v-if="vmTaskStore.activeOperations.value.some((o) => o.kind === 'vm_backup_job' && o.target_id === j.id)"
                    class="inline-flex items-center gap-1 rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-sky-300"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>Running</span>
                  </span>
                  <span v-else>{{ j.last_status || '—' }}</span>
                </td>
                <td class="px-3 py-2">{{ j.comment || '—' }}</td>
                <td class="px-3 py-2 text-right space-x-1">
                  <button
                    v-if="vmTaskStore.activeOperations.value.find((o) => o.kind === 'vm_backup_job' && o.target_id === j.id)"
                    type="button"
                    class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer"
                    @click="vmTaskStore.cancelOperation(vmTaskStore.activeOperations.value.find((o) => o.kind === 'vm_backup_job' && o.target_id === j.id)!.id)"
                  >
                    Cancel
                  </button>
                  <button v-else type="button" :disabled="isBusy(`run-job-${j.id}`)" class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="runBackupJobNow(j)">
                    <PuqLoader v-if="isBusy(`run-job-${j.id}`)" variant="spinner" size="xs" />
                    <span>Run now</span>
                  </button>
                  <button type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="openEditBackupJob(j)">Edit</button>
                  <button type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer" @click="deleteBackupJob(j)">Remove</button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <div v-else class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2 text-left">VM</th>
                <th class="px-3 py-2 text-left">File</th>
                <th class="px-3 py-2 text-left">Storage</th>
                <th class="px-3 py-2 text-left">Size</th>
                <th class="px-3 py-2 text-left">Notes</th>
                <th class="px-3 py-2 text-center">Protected</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr v-for="op in incomingAllBackups" :key="op.id" class="bg-sky-500/[0.06]">
                <td class="px-3 py-2 font-semibold">
                  <button
                    v-if="op.vm_uuid && vms.some((x) => x.config.uuid === op.vm_uuid)"
                    type="button"
                    class="inline-flex items-center gap-1.5 text-sky-400 hover:underline cursor-pointer text-left"
                    @pointerdown.stop
                    @click.stop="navigateToVM(op.vm_uuid, op.vm_name, 'backup')"
                  >
                    <span>{{ op.vm_name || op.vm_uuid }}</span>
                  </button>
                  <span v-else>{{ op.vm_name || '—' }}</span>
                </td>
                <td class="px-3 py-2 font-mono text-[11px]">
                  <div class="truncate max-w-[260px]" :title="op.target_id || op.title">{{ cleanOpTargetName(op) }}</div>
                  <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ vmTaskStore.formatVMOpLabel(op) }}</span>
                  </div>
                </td>
                <td class="px-3 py-2">{{ dsNameById(op.target_storage_id || op.storage_id, 'auto') }}</td>
                <td class="px-3 py-2 font-mono">{{ op.bytes_total ? formatBytes(op.bytes_total) : '—' }}</td>
                <td class="px-3 py-2">{{ op.vm_name || '—' }}</td>
                <td class="px-3 py-2 text-center">—</td>
                <td class="px-3 py-2 text-right">
                  <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                </td>
              </tr>
              <tr v-for="b in visibleAllBackups" :key="b.file_path">
                <td class="px-3 py-2 font-semibold">
                  <button
                    v-if="b.vm_uuid && (b.vm_exists !== false && vms.some((x) => x.config.uuid === b.vm_uuid))"
                    type="button"
                    class="inline-flex items-center gap-1.5 text-sky-400 hover:underline cursor-pointer text-left"
                    @pointerdown.stop
                    @click.stop="navigateToVM(b.vm_uuid, b.vm_name, 'backup')"
                  >
                    <span
                      class="h-1.5 w-1.5 rounded-full shrink-0"
                      :class="vms.find((x) => x.config.uuid === b.vm_uuid)?.status === 'running' ? 'bg-emerald-400' : 'bg-slate-400'"
                    />
                    <span>{{ b.vm_name || b.vm_uuid }}</span>
                  </button>
                  <span v-else class="inline-flex items-center gap-1" style="color: var(--puq-text-muted);">
                    <span>{{ b.vm_name || '—' }}</span>
                    <span v-if="b.vm_name" class="text-[10px]">(removed)</span>
                  </span>
                </td>
                <td class="px-3 py-2 font-mono text-[11px]">
                  <div>{{ b.file_name }}</div>
                  <div
                    v-if="vmTaskStore.runningOpForBackupPath(b.file_path)"
                    class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px]"
                    :class="vmTaskStore.runningOpForBackupPath(b.file_path)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForBackupPath(b.file_path)!) }}</span>
                  </div>
                </td>
                <td class="px-3 py-2">{{ b.storage_name || dsNameById(b.storage_id, 'local') }}</td>
                <td class="px-3 py-2 font-mono">{{ formatBytes(b.size_bytes) }}</td>
                <td class="px-3 py-2">{{ b.notes || '—' }}</td>
                <td class="px-3 py-2 text-center">
                  <button type="button" :disabled="isBusy(`protect-bkp-${b.file_path}`)" class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-45 cursor-pointer" :class="b.protected ? 'border-amber-500/50 bg-amber-500/20 text-amber-300' : ''" @click="toggleBackupProtect(b)">
                    <PuqLoader v-if="isBusy(`protect-bkp-${b.file_path}`)" variant="spinner" size="xs" />
                    <Lock v-else-if="b.protected" class="h-3 w-3" />
                    <Unlock v-else class="h-3 w-3" />
                    <span>{{ b.protected ? 'Protected' : 'Protect' }}</span>
                  </button>
                </td>
                <td class="px-3 py-2 text-right space-x-1">
                  <button
                    v-if="isAdmin"
                    type="button"
                    :disabled="isBusy(`verify-bkp-${b.file_path}`)"
                    class="rounded border px-2 py-0.5 text-[11px] disabled:opacity-45 cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="verifyBackupArchive(b)"
                  >
                    {{ isBusy(`verify-bkp-${b.file_path}`) ? 'Verifying...' : 'Verify' }}
                  </button>
                  <button
                    v-if="isAdmin"
                    type="button"
                    class="rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="openBackupConfigModal(b)"
                  >
                    View Config
                  </button>
                  <button
                    v-if="isAdmin"
                    type="button"
                    class="rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="openRestoreBackupModal(b)"
                  >
                    Restore
                  </button>
                  <button
                    v-if="isAdmin && b.storage_type !== 'pbs'"
                    type="button"
                    :disabled="Boolean(vmTaskStore.runningOpForBackupPath(b.file_path))"
                    class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-35 cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="openMoveContentModal({ kind: 'backup', vm_uuid: b.vm_uuid, source_storage_id: b.storage_id || '', file_path: b.file_path, file_name: b.file_name })"
                  >
                    <ArrowRightLeft class="h-3 w-3" />
                    <span>Move</span>
                  </button>
                  <button type="button" :disabled="b.protected || isBusy(`del-bkp-${b.file_path}`) || Boolean(vmTaskStore.runningOpForBackupPath(b.file_path))" class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 disabled:opacity-35 cursor-pointer" @click="deleteBackupArchive(b)">
                    <PuqLoader v-if="isBusy(`del-bkp-${b.file_path}`)" variant="spinner" size="xs" />
                    <span>Delete</span>
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- STORAGE -->
      <div v-else-if="activeSection === 'storage'" class="flex-1 overflow-y-auto p-5 space-y-4">
        <div class="flex items-center justify-between">
          <div class="font-semibold text-sm">VM Storage Pools</div>
          <div v-if="isAdmin" class="relative flex items-center gap-2">
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="openStorageCleanupModal"
            >
              <Trash2 class="h-3.5 w-3.5" />
              <span>Clean Up Cache</span>
            </button>
            <button
              type="button"
              :disabled="isBusy('orphan-gc')"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium disabled:opacity-50 cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="runOrphanGC"
            >
              <span>{{ isBusy('orphan-gc') ? 'Cleaning...' : 'Orphan GC' }}</span>
            </button>
            <button
              type="button"
              :disabled="isBusy('scan-storages')"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium disabled:opacity-50 cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="scanStorages"
            >
              <PuqLoader v-if="isBusy('scan-storages')" variant="spinner" size="xs" />
              <RefreshCw v-else class="h-3.5 w-3.5" />
              <span>Scan Storages</span>
            </button>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-semibold cursor-pointer"
              @click="storageAddMenuOpen = !storageAddMenuOpen"
            >
              <Plus class="h-3.5 w-3.5" />
              <span>Add Storage</span>
            </button>
            <div
              v-if="storageAddMenuOpen"
              class="absolute right-0 top-9 z-40 w-56 rounded-lg border py-1 shadow-2xl"
              style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
            >
              <button type="button" class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer" @click="openAddStorage('folder')">Directory / NAS Folder</button>
              <button type="button" class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer" @click="openAddStorage('local_btrfs')">Local Btrfs Volume</button>
              <button type="button" class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer" @click="openAddStorage('nfs')">NFS Share</button>
              <button type="button" class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer" @click="openAddStorage('pbs')">Proxmox Backup Server (PBS)</button>
            </div>
          </div>
        </div>

        <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2 text-left">ID</th>
                <th class="px-3 py-2 text-left">Name</th>
                <th class="px-3 py-2 text-left">Type</th>
                <th class="px-3 py-2 text-left">Content</th>
                <th class="px-3 py-2 text-left">Path / Target</th>
                <th class="px-3 py-2 text-left">Usage</th>
                <th class="px-3 py-2 text-left">Status</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr v-for="ds in datastores" :key="ds.id">
                <td class="px-3 py-2 font-mono font-bold">{{ ds.id }}</td>
                <td class="px-3 py-2 font-semibold">
                  <div>{{ ds.name }}</div>
                  <div
                    v-for="op in vmTaskStore.runningOpsForStorage(ds.id)"
                    :key="op.id"
                    class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ formatStorageOpSummary(op, ds.id) }}</span>
                  </div>
                </td>
                <td class="px-3 py-2 font-mono">
                  <div class="flex items-center gap-1.5">
                    <span>{{ formatNFSTypeLabel(ds) }}</span>
                    <span
                      v-if="ds.type === 'nfs' && (!ds.nfs_version || ds.nfs_version === 'auto')"
                      class="rounded px-1 py-0.5 text-[10px]"
                      style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
                    >
                      auto
                    </span>
                  </div>
                </td>
                <td class="px-3 py-2">
                  <div class="flex flex-wrap gap-1">
                    <span
                      v-for="ct in (ds.content_types?.length ? ds.content_types : ['images', 'iso', 'backup'])"
                      :key="ct"
                      class="rounded px-1.5 py-0.5 text-[10px] font-mono"
                      style="background-color: var(--puq-bg-muted);"
                    >
                      {{ ct }}
                    </span>
                  </div>
                </td>
                <td class="px-3 py-2 font-mono text-[11px] truncate max-w-52">
                  {{ ds.type === 'pbs' ? `${ds.pbs_server}/${ds.pbs_datastore}` : ds.type === 'nfs' ? `${ds.nfs_server}:${ds.nfs_export}` : ds.path }}
                </td>
                <td class="px-3 py-2 min-w-[190px]">
                  <PuqOccupancyBar
                    v-if="ds.total_bytes > 0"
                    :used-bytes="ds.used_bytes"
                    :total-bytes="ds.total_bytes"
                    :free-bytes="ds.free_bytes"
                  />
                  <span v-else class="text-[11px]" style="color: var(--puq-text-muted);">—</span>
                </td>
                <td class="px-3 py-2">
                  <span
                    class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                    :title="ds.status_reason || ''"
                    :class="ds.status === 'healthy' ? 'bg-emerald-500/20 text-emerald-400' : isDatastoreBroken(ds) ? 'bg-rose-500/20 text-rose-400' : 'bg-amber-500/20 text-amber-400'"
                  >
                    {{ ds.status }}
                  </span>
                </td>
                <td class="px-3 py-2 text-right space-x-1">
                  <button type="button" class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="openInspectStorage(ds)">
                    <Eye class="h-3 w-3" />
                    <span>Inspect</span>
                  </button>
                  <button v-if="isAdmin" type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="openEditStorage(ds)">Edit</button>
                  <button
                    v-if="isAdmin && !ds.is_default"
                    type="button"
                    :disabled="Boolean((!isDatastoreBroken(ds) && ((ds.vm_count || 0) > 0 || (ds.disk_count || 0) > 0)) || isBusy('rm-storage-' + ds.id))"
                    :title="(!isDatastoreBroken(ds) && ((ds.vm_count || 0) > 0 || (ds.disk_count || 0) > 0)) ? 'Relocate or delete all VM configs and disks on this storage before removing it' : (isDatastoreBroken(ds) ? 'Force remove broken storage pool' : 'Remove storage pool')"
                    class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed"
                    @click="removeStorage(ds)"
                  >
                    {{ isDatastoreBroken(ds) ? 'Force Remove' : 'Remove' }}
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- NETWORK (Staged Bridge & Switch Configuration) -->
      <div v-else-if="activeSection === 'network'" class="flex-1 overflow-y-auto p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div class="font-semibold text-sm">Virtual Machine Bridges (Unified with System Network)</div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              Changes are staged locally first. Click <strong>Apply Changes</strong> to commit with the 30s Safe Auto-Rollback Guard.
            </div>
          </div>
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
              @click="emit('open-app', 'control-panel', 'network')"
            >
              Open System Network Settings
            </button>
            <button
              v-if="isAdmin"
              type="button"
              class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-semibold cursor-pointer"
              @click="openAddBridge"
            >
              <Plus class="h-3.5 w-3.5" />
              <span>Create Bridge</span>
            </button>
          </div>
        </div>

        <div
          v-if="sysNetDirty"
          class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs"
        >
          <div class="flex items-center gap-2 text-amber-200 font-semibold">
            <AlertTriangle class="h-4 w-4 text-amber-400 shrink-0" />
            <span>Unapplied network bridge changes are staged. Apply to activate or Revert to discard.</span>
          </div>
          <div class="flex items-center gap-2">
            <button type="button" :disabled="isBusy('apply-network')" class="rounded-lg border px-3 py-1 font-medium cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);" @click="revertStagedNetwork">Revert Changes</button>
            <button type="button" :disabled="isBusy('apply-network')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3.5 py-1 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="applyStagedNetwork">
              <PuqLoader v-if="isBusy('apply-network')" variant="spinner" size="xs" />
              <span>Apply Changes</span>
            </button>
          </div>
        </div>

        <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2 text-left">Bridge</th>
                <th class="px-3 py-2 text-left">Type</th>
                <th class="px-3 py-2 text-left">Ports / Slaves</th>
                <th class="px-3 py-2 text-left">IPv4</th>
                <th class="px-3 py-2 text-left">VLAN Aware</th>
                <th class="px-3 py-2 text-left">State</th>
                <th class="px-3 py-2 text-left">VMs</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr v-for="b in displayBridges" :key="b.name">
                <td class="px-3 py-2 font-mono font-bold">
                  <div class="flex items-center gap-1.5">
                    <span>{{ b.name }}</span>
                    <span v-if="bridgeStageBadge(b.name) === 'new'" class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[9px] text-amber-300">STAGED NEW</span>
                    <span v-else-if="bridgeStageBadge(b.name) === 'modified'" class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[9px] text-amber-300">STAGED</span>
                  </div>
                </td>
                <td class="px-3 py-2">{{ b.type }}</td>
                <td class="px-3 py-2 font-mono">{{ b.slaves?.length ? b.slaves.join(', ') : '—' }}</td>
                <td class="px-3 py-2 font-mono">{{ b.ipv4_address || (b.ipv4_mode === 'dhcp' ? 'DHCP' : '—') }}</td>
                <td class="px-3 py-2">{{ b.vlan_filtering ? 'Yes' : 'No' }}</td>
                <td class="px-3 py-2 font-mono">{{ b.state }}</td>
                <td class="px-3 py-2 font-mono">{{ b.vm_count }}</td>
                <td class="px-3 py-2 text-right space-x-1">
                  <button v-if="isAdmin" type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="openEditBridge(b)">Edit</button>
                  <button v-if="isAdmin" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer" @click="deleteBridge(b)">Delete</button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- ISO -->
      <div v-else-if="activeSection === 'image'" class="flex-1 overflow-y-auto p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-2">
            <div class="font-semibold text-sm mr-1">ISO Images</div>
            <select
              v-model="isoStorageFilter"
              class="rounded-lg border px-2.5 py-1.5 text-xs"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
            >
              <option value="">All Storages ({{ images.filter((i) => i.kind === 'iso').length }})</option>
              <option v-for="ds in isoCapableDatastores" :key="ds.id" :value="ds.id">
                {{ ds.name }}
              </option>
            </select>
            <input
              v-model="isoSearch"
              type="text"
              placeholder="Search ISO..."
              class="rounded-lg border px-2.5 py-1.5 text-xs w-48"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
            />
          </div>
          <div v-if="isAdmin" class="flex items-center gap-2">
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="openDownloadISOModal"
            >
              <Download class="h-3.5 w-3.5" />
              <span>Download from URL</span>
            </button>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="openImportNASISO"
            >
              <FolderOpen class="h-3.5 w-3.5" />
              <span>Import from NAS</span>
            </button>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-semibold cursor-pointer"
              @click="openUploadISO"
            >
              <Upload class="h-3.5 w-3.5" />
              <span>Upload ISO</span>
            </button>
          </div>
        </div>
        <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2 text-left">Name</th>
                <th class="px-3 py-2 text-left">Storage</th>
                <th class="px-3 py-2 text-left">Size</th>
                <th class="px-3 py-2 text-left">In Use By</th>
                <th class="px-3 py-2 text-left">Created</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr
                v-for="op in incomingTopISOs"
                :key="op.id"
                class="bg-sky-500/[0.06]"
              >
                <td class="px-3 py-2 font-mono font-semibold">
                  <div class="truncate max-w-[260px]" :title="op.target_id || op.title">{{ cleanOpTargetName(op) }}</div>
                  <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ vmTaskStore.formatVMOpLabel(op) }}</span>
                  </div>
                </td>
                <td class="px-3 py-2">{{ datastores.find((d) => d.id === (op.target_storage_id || op.storage_id))?.name || op.target_storage_id || op.storage_id || '—' }}</td>
                <td class="px-3 py-2 font-mono whitespace-nowrap text-[11px]">
                  <span v-if="op.bytes_total">{{ formatBytes(op.bytes_done || 0) }} / {{ formatBytes(op.bytes_total) }}</span>
                  <span v-else>—</span>
                </td>
                <td class="px-3 py-2 text-[11px] text-sky-400">
                  {{ op.speed_bytes_sec ? `${formatBytes(op.speed_bytes_sec)}/s` : 'In progress' }}
                </td>
                <td class="px-3 py-2 font-mono text-[11px]">Now</td>
                <td class="px-3 py-2 text-right">
                  <button
                    v-if="op.can_cancel"
                    type="button"
                    class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer"
                    @click="vmTaskStore.cancelOperation(op.id)"
                  >
                    Cancel
                  </button>
                </td>
              </tr>
              <tr v-if="visibleFilteredISOs.length === 0 && incomingTopISOs.length === 0">
                <td colspan="6" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">No ISO images found across storages.</td>
              </tr>
              <tr v-for="img in visibleFilteredISOs" :key="img.id" class="puq-table-row">
                <td class="px-3 py-2 font-mono font-semibold">
                  <div class="truncate max-w-[280px]" :title="img.full_path">{{ img.name }}</div>
                  <div
                    v-if="vmTaskStore.runningOpForISOPath(img.full_path)"
                    class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px]"
                    :class="vmTaskStore.runningOpForISOPath(img.full_path)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForISOPath(img.full_path)!) }}</span>
                  </div>
                </td>
                <td class="px-3 py-2">{{ img.storage_name || img.storage_id }}</td>
                <td class="px-3 py-2 font-mono whitespace-nowrap">{{ formatBytes(img.size_bytes) }}</td>
                <td class="px-3 py-2">
                  <span v-if="img.used_by?.length" class="inline-flex flex-wrap gap-1">
                    <button
                      v-for="ref in img.used_by"
                      :key="ref.vm_uuid"
                      type="button"
                      class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300 font-medium hover:bg-sky-500/30 cursor-pointer"
                      @pointerdown.stop
                      @click.stop="navigateToVM(ref.vm_uuid, ref.vm_name, 'hardware')"
                    >
                      {{ ref.vm_name || ref.vm_uuid }}
                    </button>
                  </span>
                  <span v-else-if="img.used_by_vms?.length" class="inline-flex flex-wrap gap-1">
                    <span v-for="vmName in img.used_by_vms" :key="vmName" class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300 font-medium">
                      {{ vmName }}
                    </span>
                  </span>
                  <span v-else style="color: var(--puq-text-muted);">—</span>
                </td>
                <td class="px-3 py-2 font-mono text-[11px] whitespace-nowrap">{{ img.created_at }}</td>
                <td class="px-3 py-2 text-right whitespace-nowrap">
                  <div v-if="isAdmin" class="inline-flex items-center justify-end gap-1">
                    <button
                      type="button"
                      :disabled="Boolean(vmTaskStore.runningOpForISOPath(img.full_path))"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click="openRenameISO(img)"
                    >
                      <Edit3 class="h-3 w-3" />
                      <span>Rename</span>
                    </button>
                    <button
                      type="button"
                      :disabled="Boolean(vmTaskStore.runningOpForISOPath(img.full_path))"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click="openMoveContentModal({ kind: 'iso', source_storage_id: img.storage_id, source_format: img.format, file_path: img.full_path, file_name: img.name, delete_source: false })"
                    >
                      <Copy class="h-3 w-3" />
                      <span>Copy</span>
                    </button>
                    <button
                      type="button"
                      :disabled="Boolean(vmTaskStore.runningOpForISOPath(img.full_path))"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click="openMoveContentModal({ kind: 'iso', source_storage_id: img.storage_id, source_format: img.format, file_path: img.full_path, file_name: img.name, delete_source: true })"
                    >
                      <ArrowRightLeft class="h-3 w-3" />
                      <span>Move</span>
                    </button>
                    <button
                      type="button"
                      :disabled="Boolean(vmTaskStore.runningOpForISOPath(img.full_path))"
                      class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 hover:bg-rose-500/10 disabled:opacity-40 cursor-pointer"
                      @click="deleteImage(img)"
                    >
                      Delete
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- SETTINGS (Global Boot Splash & Memory Reserve & Alert Thresholds & Local PBS) -->
      <div v-else-if="activeSection === 'settings'" class="flex-1 overflow-y-auto p-5 space-y-4">
        <div class="rounded-xl border p-5 space-y-4 max-w-2xl" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <div class="font-semibold text-sm">Global Virtualization Settings</div>
          <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div>
              <label class="block font-medium mb-1">Reserved Host Memory (MB)</label>
              <input
                v-model.number="settingsForm.reserved_host_memory_mb"
                type="number"
                min="256"
                step="256"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
              <div class="mt-1 text-[11px]" style="color: var(--puq-text-muted);">
                VMs will refuse to start if host free memory would drop below this reserve.
              </div>
            </div>
            <div>
              <label class="block font-medium mb-1">Global VM Boot Splash (POST)</label>
              <select
                v-model="settingsForm.default_boot_splash"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              >
                <option value="puq-lockup">PUQ-NAS Logo</option>
                <option value="puq-cube">PUQ Cube Icon</option>
                <option value="standard">Standard Firmware</option>
              </select>
              <div class="mt-1 text-[11px]" style="color: var(--puq-text-muted);">
                Applied to all VMs on next Start or Reboot.
              </div>
            </div>
            <div>
              <label class="block font-medium mb-1">Boot Splash Timeout (ms)</label>
              <input
                v-model.number="settingsForm.default_boot_splash_timeout_ms"
                type="number"
                min="0"
                max="15000"
                step="500"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
            </div>
            <div />
            <div>
              <label class="block font-medium mb-1">CPU High-Load Alert Threshold (%)</label>
              <input
                v-model.number="settingsForm.cpu_alert_percent"
                type="number"
                min="50"
                max="100"
                step="5"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
              <div class="mt-1 text-[11px]" style="color: var(--puq-text-muted);">
                Node and VM CPU bars turn red at or above this percentage (default 90%).
              </div>
            </div>
            <div>
              <label class="block font-medium mb-1">Memory High-Usage Alert Threshold (%)</label>
              <input
                v-model.number="settingsForm.mem_alert_percent"
                type="number"
                min="50"
                max="100"
                step="5"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
              <div class="mt-1 text-[11px]" style="color: var(--puq-text-muted);">
                Node and VM Memory bars turn red at or above this percentage (default 90%).
              </div>
            </div>
            <div>
              <label class="block font-medium mb-1">Max Concurrent Migrations</label>
              <input
                v-model.number="settingsForm.max_concurrent_migrations"
                type="number"
                min="1"
                max="16"
                step="1"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
              <div class="mt-1 text-[11px]" style="color: var(--puq-text-muted);">
                FIFO queue concurrency limit for storage/VM migrations (1–16, default 2).
              </div>
            </div>
            <div>
              <label class="block font-medium mb-1">Max Concurrent Backups</label>
              <input
                v-model.number="settingsForm.max_concurrent_backups"
                type="number"
                min="1"
                max="16"
                step="1"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
              <div class="mt-1 text-[11px]" style="color: var(--puq-text-muted);">
                FIFO queue concurrency limit for VM backups (1–16, default 2).
              </div>
            </div>
          </div>
          <div class="flex justify-end">
            <button v-if="isAdmin" type="button" :disabled="isBusy('save-settings')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveSettings">
              <PuqLoader v-if="isBusy('save-settings')" variant="spinner" size="xs" />
              <span>Save Global Settings</span>
            </button>
          </div>
        </div>

        <div class="rounded-xl border p-5 space-y-4 max-w-2xl" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <div class="flex items-center justify-between">
            <div>
              <div class="font-semibold text-sm">Historical Telemetry & Charts</div>
              <div class="text-[11px]" style="color: var(--puq-text-muted);">
                Lightweight 4-tier RRD telemetry stored alongside each VM config so metrics migrate with the VM.
              </div>
            </div>
          </div>
          <div class="space-y-3 text-xs">
            <label class="flex items-center gap-2 cursor-pointer">
              <input
                v-model="settingsForm.stats_enabled"
                type="checkbox"
                class="rounded border"
              />
              <span>Collect historical VM resource charts by default (can be overridden per VM in Options)</span>
            </label>
            <div class="max-w-xs">
              <label class="block mb-1 font-medium">Retention Period (days)</label>
              <select
                v-model.number="settingsForm.stats_retention_days"
                class="w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              >
                <option :value="1">1 day</option>
                <option :value="7">7 days</option>
                <option :value="30">30 days</option>
                <option :value="90">90 days</option>
                <option :value="180">180 days</option>
                <option :value="365">365 days</option>
              </select>
            </div>
            <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
              <button
                v-if="isAdmin"
                type="button"
                :disabled="clearingAllMetrics"
                class="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 px-3 py-1.5 text-rose-400 font-medium hover:bg-rose-500/10 disabled:opacity-50 cursor-pointer"
                @click="confirmClearAllMetricsOpen = true"
              >
                <Trash2 class="h-3.5 w-3.5" />
                <span>Clear All VM Statistics</span>
              </button>
              <button
                v-if="isAdmin"
                type="button"
                :disabled="isBusy('save-settings')"
                class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer"
                @click="saveSettings"
              >
                <PuqLoader v-if="isBusy('save-settings')" variant="spinner" size="xs" />
                <span>Save Global Settings</span>
              </button>
            </div>
          </div>
        </div>

        <div class="rounded-xl border p-5 space-y-3 max-w-2xl" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <div class="flex items-center justify-between gap-3">
            <div class="font-semibold text-sm">External Proxmox Backup Server (PBS) Client</div>
            <span
              class="inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
              :class="pbsStatus.installed ? 'bg-emerald-500/15 text-emerald-500' : 'bg-amber-500/15 text-amber-500'"
            >
              {{ pbsStatus.installed ? (pbsStatus.version ? `Installed (${pbsStatus.version})` : 'Installed') : 'Not Installed' }}
            </span>
          </div>
          <div class="text-xs" style="color: var(--puq-text-muted);">
            Configure external PBS targets in <span class="font-semibold">Control Panel → Remote Storage</span> or <span class="font-semibold">VMM → Storage → Add Storage (PBS)</span>.
          </div>
          <div v-if="!pbsStatus.installed" class="flex items-center gap-2">
            <button
              type="button"
              :disabled="!!busyMap['install-pbs']"
              class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-xs font-semibold text-white cursor-pointer disabled:opacity-50"
              @click="installPBS"
            >
              <PuqLoader v-if="busyMap['install-pbs']" variant="spinner" size="xs" />
              <span>{{ busyMap['install-pbs'] ? 'Installing...' : 'Install PBS Client' }}</span>
            </button>
          </div>
        </div>
      </div>

      <!-- LOG -->
      <div v-else-if="activeSection === 'log'" class="flex-1 overflow-y-auto p-5 space-y-3">
        <div class="flex items-center justify-between">
          <div class="font-semibold text-sm">Virtualization Audit Log</div>
          <button
            type="button"
            class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
            @click="emit('open-task-monitor')"
          >
            <History class="h-3.5 w-3.5" />
            <span>Open Task Queue Monitor</span>
          </button>
        </div>
        <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2 text-left">Time</th>
                <th class="px-3 py-2 text-left">Level</th>
                <th class="px-3 py-2 text-left">User</th>
                <th class="px-3 py-2 text-left">VM</th>
                <th class="px-3 py-2 text-left">Event</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr v-for="l in logs" :key="l.id">
                <td class="px-3 py-2 font-mono text-[11px]">{{ l.time }}</td>
                <td class="px-3 py-2">{{ l.level }}</td>
                <td class="px-3 py-2">{{ l.user }}</td>
                <td class="px-3 py-2 font-medium">{{ l.vm_name || '—' }}</td>
                <td class="px-3 py-2">{{ l.event }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </div>

    <!-- WIZARDS -->
    <CreateVMWizard
      :open="createWizardOpen"
      :datastores="datastores"
      :bridges="bridges"
      :images="images"
      :existing-names="vms.map((v) => v.config.name)"
      @close="createWizardOpen = false"
      @datastores-changed="refreshAll()"
      @created="() => { createWizardOpen = false; void refreshAll() }"
    />
    <ImportVMWizard
      :open="importWizardOpen"
      :datastores="datastores"
      :bridges="bridges"
      :existing-names="vms.map((v) => v.config.name)"
      @close="importWizardOpen = false"
      @imported="() => { importWizardOpen = false; void refreshAll() }"
    />

    <!-- MODAL: Add / Edit Storage -->
    <div v-if="storageModalOpen" class="fixed inset-0 z-[60] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="storageModalOpen = false">
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="space-y-3">
        <div class="font-semibold text-sm">
          {{ storageModalMode === 'add' ? `Add Storage (${storageForm.type})` : `Edit Storage: ${storageForm.name || storageForm.id}` }}
        </div>
        <div class="grid grid-cols-2 gap-3 text-xs">
          <div v-if="storageModalMode === 'add'">
            <label class="block mb-1 font-medium">ID (optional slug)</label>
            <input v-model="storageForm.id" placeholder="auto" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          </div>
          <div>
            <label class="block mb-1 font-medium">Name</label>
            <input v-model="storageForm.name" placeholder="VM Pool" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          </div>
          <label class="flex items-center gap-2 col-span-2 cursor-pointer">
            <input v-model="storageForm.enabled" type="checkbox" />
            <span>Enabled</span>
          </label>
        </div>

        <div v-if="storageForm.type !== 'pbs'" class="space-y-1">
          <div class="font-medium">Content Types (what this storage holds):</div>
          <div class="flex flex-wrap gap-3">
            <label v-for="opt in [
              { id: 'images', label: 'Disk image' },
              { id: 'iso', label: 'ISO image' },
              { id: 'backup', label: 'VZDump backup file' },
            ]" :key="opt.id" class="flex items-center gap-1.5 cursor-pointer">
              <input type="checkbox" :checked="storageForm.content_types.includes(opt.id)" @change="toggleStorageContent(opt.id)" />
              <span>{{ opt.label }}</span>
            </label>
          </div>
        </div>

        <div v-if="storageForm.type === 'local_btrfs'" class="space-y-1">
          <label class="block font-medium">Btrfs Storage Volume</label>
          <div v-if="btrfsVolumesLoading" class="flex items-center gap-2 py-2 text-xs" style="color: var(--puq-text-muted);">
            <PuqLoader variant="spinner" size="xs" />
            <span>Scanning mounted Btrfs volumes...</span>
          </div>
          <select
            v-else-if="btrfsVolumes.length > 0"
            v-model="storageForm.volume_id"
            class="w-full rounded border px-2 py-1.5"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
          >
            <option v-for="v in btrfsVolumes" :key="v.volume_id" :value="v.volume_id">
              {{ v.name }} ({{ v.mount_path }})
            </option>
          </select>
          <div v-else class="text-[11px] text-amber-300">
            No mounted Btrfs volumes found. Create or unlock a Btrfs volume in Storage Manager first.
          </div>
        </div>

        <div v-else-if="storageForm.type === 'folder'" class="space-y-1">
          <label class="block font-medium">Directory Path</label>
          <div class="flex gap-2">
            <input v-model="storageForm.path" placeholder="/mnt/volumes/.../vms" class="flex-1 rounded border px-2 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <button type="button" class="inline-flex items-center gap-1 rounded border px-2.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="storagePickerOpen = true">
              <FolderOpen class="h-3.5 w-3.5" />
              <span>Browse</span>
            </button>
          </div>
        </div>

        <div v-else-if="storageForm.type === 'nfs'" class="space-y-2">
          <div class="flex gap-2 items-end">
            <div class="flex-1">
              <label class="block mb-1 font-medium">NFS Server</label>
              <input v-model="storageForm.nfs_server" placeholder="192.168.1.10" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            </div>
            <button type="button" :disabled="nfsScanning" class="rounded border px-3 py-1.5 font-medium cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="scanNFS">
              {{ nfsScanning ? 'Scanning...' : 'Scan Exports' }}
            </button>
          </div>
          <div>
            <label class="block mb-1 font-medium">Export</label>
            <select v-if="nfsExports.length > 0" v-model="storageForm.nfs_export" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option v-for="exp in nfsExports" :key="exp" :value="exp">{{ exp }}</option>
            </select>
            <input v-else v-model="storageForm.nfs_export" placeholder="/export/vms" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          </div>
          <div>
            <label class="block mb-1 font-medium">NFS Protocol Version</label>
            <select v-model="storageForm.nfs_version" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="auto">Auto (Highest supported: NFSv4.2 -> v3)</option>
              <option value="4.2">NFSv4.2</option>
              <option value="4.1">NFSv4.1</option>
              <option value="4.0">NFSv4.0</option>
              <option value="3">NFSv3</option>
            </select>
            <div
              v-if="storageModalMode === 'edit' && datastores.find((d) => d.id === storageForm.id)?.nfs_active_version"
              class="mt-1 text-[11px] text-emerald-400"
            >
              Active negotiated protocol: NFSv{{ datastores.find((d) => d.id === storageForm.id)?.nfs_active_version }}
            </div>
          </div>
        </div>

        <div v-else-if="storageForm.type === 'pbs'" class="grid grid-cols-2 gap-2">
          <div><label class="block mb-1 font-medium">PBS Server (host:8007)</label><input v-model="storageForm.pbs_server" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></div>
          <div><label class="block mb-1 font-medium">Datastore</label><input v-model="storageForm.pbs_datastore" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></div>
          <div><label class="block mb-1 font-medium">Namespace (optional)</label><input v-model="storageForm.pbs_namespace" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></div>
          <div><label class="block mb-1 font-medium">Auth ID (user@pbs!token)</label><input v-model="storageForm.pbs_auth_id" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></div>
          <div><label class="block mb-1 font-medium">Token Secret / Password</label><input v-model="storageForm.pbs_secret" type="password" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></div>
          <div><label class="block mb-1 font-medium">Fingerprint (optional)</label><input v-model="storageForm.pbs_fingerprint" class="w-full rounded border px-2 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></div>
        </div>

        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isBusy('save-storage')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="storageModalOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('save-storage')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveStorage">
            <PuqLoader v-if="isBusy('save-storage')" variant="spinner" size="xs" />
            <span>Save Storage</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Storage Content Inspector -->
    <div v-if="inspectModalOpen" class="fixed inset-0 z-[60] flex items-center justify-center bg-black/60 p-4" @click.self="inspectModalOpen = false">
      <div class="flex h-[600px] w-full max-w-5xl flex-col overflow-hidden rounded-xl border shadow-2xl" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between gap-4 border-b px-5 py-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);">
          <div class="min-w-0 space-y-1">
            <div class="flex items-center gap-2 font-semibold text-sm">
              <HardDrive class="h-4 w-4 text-[#0077e6] shrink-0" />
              <span class="truncate">{{ activeInspectDatastore?.name || '...' }}</span>
              <span v-if="activeInspectDatastore?.type" class="rounded px-1.5 py-0.5 font-mono text-[10px] uppercase" style="background-color: var(--puq-bg-muted);">
                {{ formatNFSTypeLabel(activeInspectDatastore) }}
              </span>
              <PuqLoader v-if="inspectLoading && inspectContents" variant="spinner" size="xs" />
            </div>
            <div v-if="activeInspectDatastore?.total_bytes" class="flex items-center gap-3 text-[11px]" style="color: var(--puq-text-muted);">
              <div class="h-1.5 w-32 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
                <div
                  class="h-full bg-[#0077e6]"
                  :style="{ width: `${Math.min(100, Math.round((activeInspectDatastore.used_bytes / activeInspectDatastore.total_bytes) * 100))}%` }"
                />
              </div>
              <span class="font-mono">
                {{ formatBytes(activeInspectDatastore.used_bytes) }} used · {{ formatBytes(activeInspectDatastore.free_bytes) }} free · {{ formatBytes(activeInspectDatastore.total_bytes) }} total
              </span>
            </div>
          </div>
          <button type="button" class="rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);" @click="inspectModalOpen = false">Close</button>
        </div>
        <div class="flex gap-1.5 border-b px-5 py-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <button v-if="inspectSupports('images')" type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'vms' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'vms'">
            VM Configs ({{ visibleInspectVMs.length + incomingInspectVMs.length }})
          </button>
          <button v-if="inspectSupports('images')" type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'disks' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'disks'">
            VM Disks ({{ visibleInspectDisks.length + incomingInspectDisks.length }})
          </button>
          <button v-if="inspectSupports('iso')" type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'isos' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'isos'">
            ISO Images ({{ visibleInspectISOs.length + incomingInspectISOs.length }})
          </button>
          <button v-if="inspectSupports('backup')" type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'backups' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'backups'">
            Backups ({{ visibleInspectBackups.length + incomingInspectBackups.length }})
          </button>
        </div>
        <div class="flex-1 overflow-y-auto p-5">
          <div v-if="inspectLoading && !inspectContents" class="p-10 flex flex-col items-center justify-center gap-2" style="color: var(--puq-text-muted);">
            <PuqLoader variant="spinner" size="md" />
            <span>Scanning storage contents...</span>
          </div>

          <div v-else-if="inspectTab === 'vms'" class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2 text-left">Virtual Machine</th>
                  <th class="px-3 py-2 text-left">Status</th>
                  <th class="px-3 py-2 text-left">Disks (This Pool / Total)</th>
                  <th class="px-3 py-2 text-left">Provisioned</th>
                  <th class="px-3 py-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr
                  v-for="op in incomingInspectVMs"
                  :key="op.id"
                  class="bg-sky-500/[0.06]"
                >
                  <td class="px-3 py-2.5 font-semibold whitespace-nowrap">
                    <div class="text-sky-400">{{ op.vm_name || op.vm_uuid || cleanOpTargetName(op) }}</div>
                    <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-medium text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(op) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5">
                    <span class="rounded-full bg-sky-500/20 px-2 py-0.5 text-[10px] font-semibold uppercase text-sky-400">Receiving</span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px]" style="color: var(--puq-text-muted);">
                    {{ op.action === 'move_storage_config' ? 'Config Only' : 'Config + Disks' }}
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px]" style="color: var(--puq-text-muted);">
                    {{ op.bytes_total ? formatBytes(op.bytes_total) : '—' }}
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="visibleInspectVMs.length === 0 && incomingInspectVMs.length === 0">
                  <td colspan="5" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No VM configurations stored on this pool.</td>
                </tr>
                <tr v-for="vmItem in visibleInspectVMs" :key="vmItem.vm_uuid" class="puq-table-row">
                  <td class="px-3 py-2.5 font-semibold whitespace-nowrap">
                    <button
                      type="button"
                      class="inline-flex items-center gap-1.5 text-sky-400 hover:underline cursor-pointer text-left"
                      @pointerdown.stop
                      @click.stop="navigateToVM(vmItem.vm_uuid, vmItem.vm_name, 'summary', true)"
                    >
                      <span
                        class="h-2 w-2 rounded-full shrink-0"
                        :class="vmItem.vm_status === 'running' ? 'bg-emerald-400' : 'bg-slate-400'"
                      />
                      <span>{{ vmItem.vm_name || vmItem.vm_uuid }}</span>
                    </button>
                    <div
                      v-if="vmTaskStore.runningOpForVMStorage(vmItem.vm_uuid)"
                      class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium"
                      :class="vmTaskStore.runningOpForVMStorage(vmItem.vm_uuid)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForVMStorage(vmItem.vm_uuid)!) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5">
                    <span
                      class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                      :class="vmItem.vm_status === 'running' ? 'bg-emerald-500/20 text-emerald-400' : 'bg-slate-500/20 text-slate-400'"
                    >
                      {{ vmItem.vm_status }}
                    </span>
                  </td>
                  <td class="px-3 py-2.5 font-mono">{{ vmItem.disks_on_store }} / {{ vmItem.total_disks }}</td>
                  <td class="px-3 py-2.5 font-mono text-[11px]">
                    {{ formatBytes(vmItem.total_disk_bytes || 0) }}
                    <span v-if="vmItem.bios" class="ml-2 uppercase text-[10px]" style="color: var(--puq-text-muted);">
                      {{ vmItem.bios }}{{ vmItem.has_tpm ? ' · TPM' : '' }}
                    </span>
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <div v-if="isAdmin" class="inline-flex items-center justify-end gap-1">
                      <button
                        v-if="vmTaskStore.runningOpForVMStorage(vmItem.vm_uuid)?.can_cancel"
                        type="button"
                        class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 cursor-pointer"
                        @click="vmTaskStore.cancelOperation(vmTaskStore.runningOpForVMStorage(vmItem.vm_uuid)!.id)"
                      >
                        Cancel
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForVMStorage(vmItem.vm_uuid))"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveVMStorage(vmItem)"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Move VM / Config</span>
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-else-if="inspectTab === 'disks'" class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2 text-left">Owner VM</th>
                  <th class="px-3 py-2 text-left">Disk / State</th>
                  <th class="px-3 py-2 text-left">File</th>
                  <th class="px-3 py-2 text-left">Format</th>
                  <th class="px-3 py-2 text-left">Size</th>
                  <th class="px-3 py-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr
                  v-for="inc in incomingInspectDisks"
                  :key="inc.key"
                  class="bg-sky-500/[0.06]"
                >
                  <td class="px-3 py-2.5 font-semibold whitespace-nowrap text-sky-400">
                    {{ inc.vmName }}
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <span class="rounded bg-sky-500/20 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-sky-400">
                      {{ inc.diskLabel }}
                    </span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px] max-w-[240px]">
                    <div class="truncate">{{ inc.fileLabel }}</div>
                    <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(inc.op) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 uppercase font-mono text-[11px]">{{ inc.formatLabel }}</td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap" style="color: var(--puq-text-muted);">
                    {{ inc.op.bytes_total ? formatBytes(inc.op.bytes_total) : '—' }}
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <button v-if="inc.op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(inc.op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="visibleInspectDisks.length === 0 && incomingInspectDisks.length === 0">
                  <td colspan="6" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No virtual disks in this storage.</td>
                </tr>
                <tr v-for="d in visibleInspectDisks" :key="d.file_path" class="puq-table-row">
                  <td class="px-3 py-2.5 font-semibold whitespace-nowrap">
                    <button
                      v-if="!d.orphan && d.vm_uuid"
                      type="button"
                      class="inline-flex items-center gap-1.5 text-sky-400 hover:underline cursor-pointer text-left"
                      @pointerdown.stop
                      @click.stop="navigateToVM(d.vm_uuid, d.vm_name, 'hardware', true)"
                    >
                      <span
                        class="h-2 w-2 rounded-full shrink-0"
                        :class="d.vm_status === 'running' ? 'bg-emerald-400' : 'bg-slate-400'"
                      />
                      <span>{{ d.vm_name || d.vm_uuid }}</span>
                    </button>
                    <div v-else class="flex items-center gap-1.5" style="color: var(--puq-text-muted);">
                      <span>{{ d.vm_name || 'Unattached' }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <span
                      v-if="d.orphan"
                      class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300"
                    >
                      Unattached
                    </span>
                    <span
                      v-else-if="d.is_unused"
                      class="rounded bg-amber-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-amber-300"
                    >
                      {{ d.disk_id }}
                    </span>
                    <span v-else class="font-mono text-[11px]">{{ d.disk_id || '—' }}</span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px] max-w-[240px]">
                    <div class="truncate" :title="d.file_path">{{ d.file_name }}</div>
                    <div
                      v-if="vmTaskStore.runningOpForDiskItem(d)"
                      class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px]"
                      :class="vmTaskStore.runningOpForDiskItem(d)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForDiskItem(d)!) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 uppercase font-mono text-[11px]">{{ d.format }}</td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">
                    <div>{{ formatBytes(d.provisioned_bytes) }}</div>
                    <div class="text-[10px]" style="color: var(--puq-text-muted);">{{ formatBytes(d.actual_bytes) }} used</div>
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <div class="inline-flex items-center justify-end gap-1">
                      <button
                        v-if="isAdmin && vmTaskStore.runningOpForDiskItem(d)?.can_cancel && vmTaskStore.runningOpForDiskItem(d)?.kind === 'disk_move'"
                        type="button"
                        class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 cursor-pointer"
                        @click="vmTaskStore.cancelOperation(vmTaskStore.runningOpForDiskItem(d)!.id)"
                      >
                        Cancel
                      </button>
                      <button
                        v-if="isAdmin && (d.is_unused || d.orphan)"
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForDiskItem(d))"
                        class="rounded border px-2 py-1 text-[11px] hover:opacity-85 disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openReassignFromInspect(d)"
                      >
                        Reassign
                      </button>
                      <button
                        v-if="isAdmin"
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForDiskItem(d))"
                        :title="d.vm_status === 'running' ? 'Live storage migration via QMP drive-mirror' : 'Migrate disk to another storage or format'"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'disk', vm_uuid: d.vm_uuid, disk_id: d.raw_disk_id || d.disk_id?.replace(' (unused)', ''), source_storage_id: inspectContents!.datastore.id, source_format: d.format, file_path: d.file_path, file_name: d.file_name })"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Migrate</span>
                      </button>
                      <button
                        v-if="isAdmin && (d.orphan || d.is_unused)"
                        type="button"
                        :disabled="isBusy(`del-disk-${d.file_path}`) || Boolean(vmTaskStore.runningOpForDiskItem(d))"
                        class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 hover:bg-rose-500/10 disabled:opacity-45 cursor-pointer"
                        @click="deleteInspectDisk(d)"
                      >
                        <PuqLoader v-if="isBusy(`del-disk-${d.file_path}`)" variant="spinner" size="xs" />
                        <Trash2 v-else class="h-3 w-3" />
                        <span>Delete</span>
                      </button>
                      <button
                        v-else-if="isAdmin && d.vm_status !== 'running'"
                        type="button"
                        :disabled="isBusy(`del-disk-${d.file_path}`) || Boolean(vmTaskStore.runningOpForDiskItem(d))"
                        class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 hover:bg-rose-500/10 disabled:opacity-45 cursor-pointer"
                        @click="forceDetachAndDeleteDisk(d)"
                      >
                        <PuqLoader v-if="isBusy(`del-disk-${d.file_path}`)" variant="spinner" size="xs" />
                        <Trash2 v-else class="h-3 w-3" />
                        <span>Detach &amp; Delete</span>
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-else-if="inspectTab === 'isos'" class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr><th class="px-3 py-2 text-left">Name</th><th class="px-3 py-2 text-left">Size</th><th class="px-3 py-2 text-left">Created</th><th class="px-3 py-2 text-right">Actions</th></tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr
                  v-for="op in incomingInspectISOs"
                  :key="op.id"
                  class="bg-sky-500/[0.06]"
                >
                  <td class="px-3 py-2.5 font-mono font-medium max-w-[280px]">
                    <div class="truncate" :title="op.target_id || op.title">{{ cleanOpTargetName(op) }}</div>
                    <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(op) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">
                    <span v-if="op.bytes_total">{{ formatBytes(op.bytes_done || 0) }} / {{ formatBytes(op.bytes_total) }}</span>
                    <span v-else>—</span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap text-sky-400">
                    {{ op.speed_bytes_sec ? `${formatBytes(op.speed_bytes_sec)}/s` : 'Transferring...' }}
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="visibleInspectISOs.length === 0 && incomingInspectISOs.length === 0">
                  <td colspan="4" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No ISO images in this storage.</td>
                </tr>
                <tr v-for="iso in visibleInspectISOs" :key="iso.full_path" class="puq-table-row">
                  <td class="px-3 py-2.5 font-mono font-medium max-w-[280px]" :title="iso.full_path">
                    <div class="truncate">{{ iso.name }}</div>
                    <div
                      v-if="vmTaskStore.runningOpForISOPath(iso.full_path)"
                      class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px]"
                      :class="vmTaskStore.runningOpForISOPath(iso.full_path)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForISOPath(iso.full_path)!) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">{{ formatBytes(iso.size_bytes) }}</td>
                  <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap">{{ iso.created_at }}</td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <div v-if="isAdmin" class="inline-flex items-center justify-end gap-1">
                      <button
                        v-if="vmTaskStore.runningOpForISOPath(iso.full_path)?.can_cancel"
                        type="button"
                        class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 cursor-pointer"
                        @click="vmTaskStore.cancelOperation(vmTaskStore.runningOpForISOPath(iso.full_path)!.id)"
                      >
                        Cancel
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForISOPath(iso.full_path))"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openRenameISO(iso)"
                      >
                        <Edit3 class="h-3 w-3" />
                        <span>Rename</span>
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForISOPath(iso.full_path))"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'iso', source_storage_id: inspectContents!.datastore.id, file_path: iso.full_path, file_name: iso.name, delete_source: false })"
                      >
                        <Copy class="h-3 w-3" />
                        <span>Copy</span>
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForISOPath(iso.full_path))"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'iso', source_storage_id: inspectContents!.datastore.id, file_path: iso.full_path, file_name: iso.name, delete_source: true })"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Move</span>
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForISOPath(iso.full_path))"
                        class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 hover:bg-rose-500/10 disabled:opacity-40 cursor-pointer"
                        @click="deleteImage(iso)"
                      >
                        <Trash2 class="h-3 w-3" />
                        <span>Delete</span>
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-else class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr><th class="px-3 py-2 text-left">VM</th><th class="px-3 py-2 text-left">File</th><th class="px-3 py-2 text-left">Size</th><th class="px-3 py-2 text-left">Protected</th><th class="px-3 py-2 text-right">Actions</th></tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-for="op in incomingInspectBackups" :key="op.id" class="bg-sky-500/[0.06]">
                  <td class="px-3 py-2.5 font-medium">{{ op.vm_name || '—' }}</td>
                  <td class="px-3 py-2.5 font-mono text-[11px] max-w-[260px]">
                    <div class="truncate" :title="op.target_id || op.title">{{ cleanOpTargetName(op) }}</div>
                    <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(op) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 font-mono">{{ op.bytes_total ? formatBytes(op.bytes_total) : '—' }}</td>
                  <td class="px-3 py-2.5">—</td>
                  <td class="px-3 py-2.5 text-right">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="visibleInspectBackups.length === 0 && incomingInspectBackups.length === 0">
                  <td colspan="5" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No backup archives in this storage.</td>
                </tr>
                <tr v-for="b in visibleInspectBackups" :key="b.file_path" class="puq-table-row">
                  <td class="px-3 py-2.5 font-medium whitespace-nowrap">
                    <button
                      v-if="b.vm_uuid && (b.vm_exists !== false && vms.some((x) => x.config.uuid === b.vm_uuid))"
                      type="button"
                      class="inline-flex items-center gap-1.5 text-sky-400 hover:underline cursor-pointer text-left"
                      @pointerdown.stop
                      @click.stop="navigateToVM(b.vm_uuid, b.vm_name, 'backup', true)"
                    >
                      <span>{{ b.vm_name || b.vm_uuid }}</span>
                    </button>
                    <span v-else style="color: var(--puq-text-muted);">
                      {{ b.vm_name || '—' }}<span v-if="b.vm_name" class="ml-1 text-[10px]">(removed)</span>
                    </span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px] max-w-[260px]" :title="b.file_path">
                    <div class="truncate">{{ b.file_name }}</div>
                    <div
                      v-if="vmTaskStore.runningOpForBackupPath(b.file_path)"
                      class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px]"
                      :class="vmTaskStore.runningOpForBackupPath(b.file_path)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForBackupPath(b.file_path)!) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">{{ formatBytes(b.size_bytes) }}</td>
                  <td class="px-3 py-2.5 whitespace-nowrap">{{ b.protected ? 'Yes' : 'No' }}</td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <div class="inline-flex items-center justify-end gap-1">
                      <button
                        v-if="vmTaskStore.runningOpForBackupPath(b.file_path)?.can_cancel"
                        type="button"
                        class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 cursor-pointer"
                        @click="vmTaskStore.cancelOperation(vmTaskStore.runningOpForBackupPath(b.file_path)!.id)"
                      >
                        Cancel
                      </button>
                      <button
                        v-if="isAdmin && inspectContents?.datastore.type !== 'pbs'"
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForBackupPath(b.file_path))"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'backup', vm_uuid: b.vm_uuid, source_storage_id: inspectContents!.datastore.id, file_path: b.file_path, file_name: b.file_name })"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Move</span>
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForBackupPath(b.file_path))"
                        class="rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="toggleBackupProtect(b)"
                      >
                        {{ b.protected ? 'Unprotect' : 'Protect' }}
                      </button>
                      <button
                        type="button"
                        :disabled="b.protected || Boolean(vmTaskStore.runningOpForBackupPath(b.file_path))"
                        class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 disabled:opacity-35 cursor-pointer"
                        @click="deleteBackupArchive(b)"
                      >
                        Delete
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Upload ISO (asks Target Storage filtered to 'iso' with progress) -->
    <div v-if="isoUploadOpen" class="fixed inset-0 z-[60] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isoUploading && (isoUploadOpen = false)">
      <div class="w-full max-w-md rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="font-semibold text-sm">Upload ISO Image</div>
        <label class="block">Target Storage (ISO-enabled):
          <select v-model="isoUploadStorageID" :disabled="isoUploading" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in isoCapableDatastores" :key="ds.id" :value="ds.id">{{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free</option>
          </select>
        </label>
        <div class="space-y-1.5">
          <div class="font-medium">ISO File (.iso, .img):</div>
          <input
            ref="isoFileInputRef"
            type="file"
            accept=".iso,.img"
            class="hidden"
            :disabled="isoUploading"
            @change="onISOFilePicked"
          />
          <div
            class="rounded-xl border-2 border-dashed p-4 text-center transition cursor-pointer"
            :class="isoDragOver ? 'border-[#0077e6] bg-[#0077e6]/10' : ''"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
            @click="isoFileInputRef?.click()"
            @dragover.prevent="isoDragOver = true"
            @dragleave.prevent="isoDragOver = false"
            @drop.prevent="onISODrop"
          >
            <div v-if="isoUploadFile" class="space-y-1">
              <div class="font-mono font-semibold truncate" :title="isoUploadFile.name">{{ isoUploadFile.name }}</div>
              <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ formatBytes(isoUploadFile.size) }}</div>
            </div>
            <div v-else class="space-y-1" style="color: var(--puq-text-muted);">
              <Upload class="h-5 w-5 mx-auto opacity-80" />
              <div>Drop an ISO image here or click below to browse</div>
            </div>
            <button
              type="button"
              :disabled="isoUploading"
              class="mt-3 inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium hover:opacity-90 cursor-pointer"
              style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
              @click.stop="isoFileInputRef?.click()"
            >
              <FolderOpen class="h-3.5 w-3.5" />
              <span>{{ isoUploadFile ? 'Change ISO File...' : 'Browse ISO File...' }}</span>
            </button>
          </div>
        </div>
        <div v-if="isoUploadProgress" class="space-y-1">
          <div class="flex justify-between text-[11px]" style="color: var(--puq-text-muted);">
            <span>Uploading {{ isoUploadFile?.name }}</span>
            <span class="font-mono">{{ isoUploadProgress.percent }}% ({{ formatBytes(isoUploadProgress.loaded) }} / {{ formatBytes(isoUploadProgress.total) }})</span>
          </div>
          <div class="h-2 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
            <div class="h-full bg-[#0077e6] transition-all" :style="{ width: isoUploadProgress.percent + '%' }" />
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isoUploading" class="rounded-lg border px-3 py-1.5 disabled:opacity-50 cursor-pointer" style="border-color: var(--puq-border);" @click="isoUploadOpen = false">Cancel</button>
          <button type="button" :disabled="isoUploading || !isoUploadFile || !isoUploadStorageID" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitISOUpload">
            <PuqLoader v-if="isoUploading" variant="spinner" size="xs" />
            <span>{{ isoUploading ? 'Uploading...' : 'Upload' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- MODAL: Rename ISO -->
    <div v-if="renameIsoModal.open" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('rename-iso') && (renameIsoModal.open = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('rename-iso')" class="space-y-3">
        <div class="font-semibold text-sm">Rename ISO Image</div>
        <div class="text-[11px] font-mono truncate" style="color: var(--puq-text-muted);">{{ renameIsoModal.current_name }}</div>
        <label class="block text-xs">New File Name (.iso / .img):
          <input v-model="renameIsoModal.new_name" class="mt-1 w-full rounded border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @keydown.enter.prevent="submitRenameISO" />
        </label>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isBusy('rename-iso')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="renameIsoModal.open = false">Cancel</button>
          <button type="button" :disabled="isBusy('rename-iso') || !renameIsoModal.new_name.trim()" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitRenameISO">
            <PuqLoader v-if="isBusy('rename-iso')" variant="spinner" size="xs" />
            <span>Rename</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Import ISO from NAS -->
    <div v-if="importNasIsoModal.open" class="fixed inset-0 z-[60] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('import-nas-iso') && (importNasIsoModal.open = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('import-nas-iso')" class="space-y-3">
        <div class="font-semibold text-sm">Import ISO from NAS Folder</div>
        <div class="space-y-1 text-xs">
          <label class="block font-medium">Source ISO File:</label>
          <div class="flex gap-2">
            <input v-model="importNasIsoModal.source_path" readonly placeholder="Select .iso or .img from NAS..." class="flex-1 rounded border px-2 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <button type="button" class="inline-flex items-center gap-1 rounded border px-2.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="importNasIsoModal.pickerOpen = true">
              <FolderOpen class="h-3.5 w-3.5" />
              <span>Browse</span>
            </button>
          </div>
        </div>
        <label class="block text-xs">Target Storage (ISO-enabled):
          <select v-model="importNasIsoModal.target_storage_id" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in isoCapableDatastores" :key="ds.id" :value="ds.id">{{ ds.name }}</option>
          </select>
        </label>
        <label class="flex items-center gap-2 text-xs cursor-pointer">
          <input v-model="importNasIsoModal.delete_source" type="checkbox" />
          <span>Move (delete original file after import)</span>
        </label>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isBusy('import-nas-iso')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="importNasIsoModal.open = false">Cancel</button>
          <button type="button" :disabled="isBusy('import-nas-iso') || !importNasIsoModal.source_path || !importNasIsoModal.target_storage_id" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitImportNASISO">
            <PuqLoader v-if="isBusy('import-nas-iso')" variant="spinner" size="xs" />
            <span>{{ importNasIsoModal.delete_source ? 'Move ISO' : 'Copy ISO' }}</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <NasFilePickerModal
      :open="importNasIsoModal.pickerOpen"
      mode="file"
      :extensions="['.iso', '.img']"
      title="Select ISO Image from NAS"
      @close="importNasIsoModal.pickerOpen = false"
      @select="(p) => { importNasIsoModal.source_path = p; importNasIsoModal.pickerOpen = false }"
    />

    <!-- MODAL: Bridge Create / Edit -->
    <div v-if="bridgeModalOpen" class="fixed inset-0 z-[60] flex items-center justify-center bg-black/60 p-4">
      <div class="w-full max-w-md rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="font-semibold text-sm">{{ bridgeModalMode === 'add' ? 'Create Linux Bridge' : `Edit Bridge ${bridgeForm.name}` }}</div>
        <div v-if="bridgeModalMode === 'add'">
          <label class="block mb-1 font-medium">Bridge Name (optional, e.g. vmbr1)</label>
          <input v-model="bridgeForm.name" placeholder="auto" class="w-full rounded border px-2 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        </div>
        <div>
          <label class="block mb-1 font-medium">Type</label>
          <select v-model="bridgeForm.type" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="external">External (uplink NIC / bond)</option>
            <option value="internal">Internal (isolated VM switch)</option>
          </select>
        </div>
        <div v-if="bridgeForm.type === 'external'" class="space-y-1">
          <div class="font-medium">Bridge Ports / Uplink NICs:</div>
          <label v-for="nic in hostNICs" :key="nic.name" class="flex items-center gap-2 cursor-pointer">
            <input type="checkbox" :value="nic.name" v-model="bridgeForm.slaves" />
            <span class="font-mono">{{ nic.name }} ({{ nic.state }})</span>
          </label>
        </div>
        <label class="flex items-center gap-2"><input v-model="bridgeForm.vlan_filtering" type="checkbox" /><span>VLAN Aware (802.1Q filtering)</span></label>
        <label v-if="bridgeModalMode === 'add' && bridgeForm.type === 'external' && bridgeForm.slaves.length > 0" class="flex items-center gap-2 text-sky-300 cursor-pointer">
          <input v-model="bridgeForm.move_ip_from_slave" type="checkbox" />
          <span>Move IPv4 &amp; Default Gateway from {{ bridgeForm.slaves[0] }} to {{ bridgeForm.name || 'bridge' }}</span>
        </label>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="bridgeModalOpen = false">Cancel</button>
          <button type="button" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer" @click="saveBridge">
            <span>Stage Bridge</span>
          </button>
        </div>
      </div>
    </div>

    <!-- MODAL: 4-Tab Proxmox Backup Job Scheduler -->
    <div v-if="jobModalOpen" class="fixed inset-0 z-[60] flex items-center justify-center bg-black/60 p-4" @click="scheduleDropdownOpen = false">
      <div class="w-full max-w-2xl rounded-xl border p-5 shadow-2xl space-y-4" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);" @click.stop="scheduleDropdownOpen = false">
        <div class="font-semibold text-sm">{{ jobForm.id ? `Edit: Backup Job (${jobForm.id})` : 'Add: Backup Job' }}</div>
        <div class="flex gap-1 border-b pb-2" style="border-color: var(--puq-border);">
          <button v-for="t in ([
            { id: 'general', label: 'General' },
            { id: 'retention', label: 'Retention' },
            { id: 'notes', label: 'Note Template' },
            { id: 'advanced', label: 'Advanced' },
          ] as const)" :key="t.id" type="button" class="rounded px-3 py-1 font-medium cursor-pointer" :class="jobModalTab === t.id ? 'bg-[#0077e6] text-white' : ''" @click="jobModalTab = t.id">
            {{ t.label }}
          </button>
        </div>

        <div v-if="jobModalErr" class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">
          {{ jobModalErr }}
        </div>

        <div v-if="jobModalTab === 'general'" class="grid grid-cols-2 gap-3 text-xs">
          <div>
            <label class="block mb-1 font-medium">Storage</label>
            <select v-model="jobForm.storage_id" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option v-for="ds in backupCapableDatastores" :key="ds.id" :value="ds.id">{{ ds.name }}{{ ds.type === 'pbs' ? ' (PBS)' : '' }}</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Compression</label>
            <input
              v-if="backupCapableDatastores.find((d) => d.id === jobForm.storage_id)?.type === 'pbs'"
              type="text"
              value="Chunked ZSTD (PBS)"
              disabled
              class="w-full rounded border px-2 py-1.5 opacity-70"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
            />
            <select v-else v-model="jobForm.compress" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="zstd">ZSTD (fast &amp; good)</option>
              <option value="gzip">GZIP</option>
              <option value="none">None</option>
            </select>
          </div>
          <div class="relative" @click.stop>
            <label class="block mb-1 font-medium">Schedule</label>
            <div class="relative flex items-center">
              <input
                v-model="jobForm.schedule"
                type="text"
                placeholder="mon..fri 00:00"
                class="w-full rounded border py-1.5 pl-2 pr-8 font-mono"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                @focus="scheduleDropdownOpen = true"
                @keydown.escape.stop="scheduleDropdownOpen = false"
              />
              <button
                type="button"
                class="absolute right-1.5 rounded p-0.5 hover:opacity-80 cursor-pointer"
                style="color: var(--puq-text-muted);"
                title="Select schedule preset"
                @mousedown.stop.prevent="scheduleDropdownOpen = !scheduleDropdownOpen"
              >
                <ChevronDown class="h-3.5 w-3.5" />
              </button>
            </div>
            <div
              v-if="scheduleDropdownOpen"
              class="absolute left-0 right-0 z-30 mt-1 max-h-64 overflow-y-auto rounded-lg border py-1 shadow-2xl"
              style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
            >
              <button
                v-for="p in BACKUP_SCHEDULE_PRESETS"
                :key="p.value"
                type="button"
                class="flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left text-xs transition hover:bg-[#0077e6] hover:text-white cursor-pointer"
                :class="jobForm.schedule === p.value ? 'bg-[#0077e6]/20 font-semibold' : ''"
                @mousedown.stop.prevent="jobForm.schedule = p.value; scheduleDropdownOpen = false"
              >
                <span class="truncate">{{ p.label }}</span>
                <span class="shrink-0 font-mono text-[10px] opacity-75">{{ p.value }}</span>
              </button>
            </div>
          </div>
          <div>
            <label class="block mb-1 font-medium">Mode</label>
            <select v-model="jobForm.mode" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="snapshot">Snapshot</option>
              <option value="suspend">Suspend</option>
              <option value="stop">Stop</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Selection mode</label>
            <select v-model="jobForm.selection_mode" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="include">Include selected VMs</option>
              <option value="all">All</option>
              <option value="exclude">Exclude selected VMs</option>
            </select>
          </div>
          <div class="flex items-end pb-1.5">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="jobForm.enabled" type="checkbox" />
              <span class="font-medium">Enable</span>
            </label>
          </div>
          <div class="col-span-2">
            <label class="block mb-1 font-medium">Job Comment</label>
            <input v-model="jobForm.comment" placeholder="Optional comment" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          </div>
          <div class="col-span-2 rounded-lg border overflow-hidden" style="border-color: var(--puq-border);">
            <div class="flex items-center justify-between gap-2 border-b px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <span class="text-[11px] font-medium" style="color: var(--puq-text-muted);">
                {{ jobForm.selection_mode === 'all' ? 'All Virtual Machines included' : jobForm.selection_mode === 'exclude' ? 'Select VMs to exclude' : 'Select VMs to back up' }}
              </span>
              <div class="flex items-center gap-1.5">
                <span class="text-[11px]" style="color: var(--puq-text-muted);">Search:</span>
                <input
                  v-model="jobVmSearch"
                  type="text"
                  placeholder="Search VM name"
                  class="w-40 rounded border px-2 py-0.5 text-[11px]"
                  style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                />
              </div>
            </div>
            <div class="max-h-44 overflow-y-auto">
              <table class="w-full text-[11px]">
                <thead class="sticky top-0" style="background-color: var(--puq-bg-sidebar);">
                  <tr class="border-b" style="border-color: var(--puq-border);">
                    <th class="w-8 px-2 py-1.5 text-center"></th>
                    <th class="px-2 py-1.5 text-left">Name</th>
                    <th class="px-2 py-1.5 text-left">Status</th>
                    <th class="px-2 py-1.5 text-left">Type</th>
                  </tr>
                </thead>
                <tbody class="divide-y" style="border-color: var(--puq-border);">
                  <tr v-if="filteredJobVMs.length === 0">
                    <td colspan="4" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">No matching virtual machines.</td>
                  </tr>
                  <tr
                    v-for="v in filteredJobVMs"
                    :key="v.config.uuid"
                    class="puq-table-row"
                  >
                    <td class="px-2 py-1 text-center">
                      <input
                        v-if="jobForm.selection_mode === 'all'"
                        type="checkbox"
                        checked
                        disabled
                        class="opacity-60"
                      />
                      <input
                        v-else
                        type="checkbox"
                        :value="v.config.uuid"
                        v-model="jobForm.vm_uuids"
                      />
                    </td>
                    <td class="px-2 py-1 font-medium">{{ v.config.name }}</td>
                    <td class="px-2 py-1">{{ v.status }}</td>
                    <td class="px-2 py-1" style="color: var(--puq-text-muted);">Virtual Machine</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="border-t px-2.5 py-1 text-[11px]" style="border-color: var(--puq-border); background-color: var(--puq-bg-card); color: var(--puq-text-muted);">
              Selected ({{ jobForm.selection_mode === 'all' ? vms.length : (jobForm.vm_uuids || []).length }})
            </div>
          </div>
        </div>

        <div v-else-if="jobModalTab === 'retention'" class="grid grid-cols-2 gap-3 text-xs">
          <label class="flex items-center gap-2 col-span-2"><input v-model="jobForm.retention.keep_all" type="checkbox" /><span>Keep All Backups</span></label>
          <label>Keep Last: <input v-model.number="jobForm.retention.keep_last" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label>Keep Hourly: <input v-model.number="jobForm.retention.keep_hourly" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label>Keep Daily: <input v-model.number="jobForm.retention.keep_daily" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label>Keep Weekly: <input v-model.number="jobForm.retention.keep_weekly" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label>Keep Monthly: <input v-model.number="jobForm.retention.keep_monthly" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label>Keep Yearly: <input v-model.number="jobForm.retention.keep_yearly" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
        </div>

        <div v-else-if="jobModalTab === 'notes'" class="space-y-2 text-xs">
          <div class="flex flex-wrap gap-1.5">
            <button v-for="tok in ['{{guestname}}', '{{uuid}}']" :key="tok" type="button" class="rounded border px-2 py-0.5 font-mono text-[11px] cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="jobForm.note_template = (jobForm.note_template || '') + ' ' + tok">
              + {{ tok }}
            </button>
          </div>
          <textarea v-model="jobForm.note_template" rows="4" class="w-full rounded border p-2 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        </div>

        <div v-else class="grid grid-cols-2 gap-3 text-xs">
          <label>Bandwidth Limit (MB/s): <input v-model.number="jobForm.bandwidth_limit_mbps" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label>Zstd Threads (0 = auto): <input v-model.number="jobForm.zstd_threads" type="number" min="0" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
          <label class="flex items-center gap-2 col-span-2"><input v-model="jobForm.repeat_missed" type="checkbox" /><span>Repeat missed</span></label>
        </div>

        <div class="flex justify-end gap-2 pt-2">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="jobModalOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('save-job')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveBackupJob">
            <PuqLoader v-if="isBusy('save-job')" variant="spinner" size="xs" />
            <span>Save Job</span>
          </button>
        </div>
      </div>
    </div>

    <!-- MODAL: Move / Convert Storage Content -->
    <div v-if="moveContentOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('move-content') && (moveContentOpen = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('move-content')" class="space-y-3">
        <div class="font-semibold text-sm">
          {{ moveContentForm.kind === 'disk' ? 'Migrate / Convert Disk' : (moveContentForm.delete_source ? 'Move Content to Another Storage' : 'Copy Content to Another Storage') }}
        </div>
        <div class="text-xs" style="color: var(--puq-text-muted);">
          File: <span class="font-mono font-semibold" style="color: var(--puq-text);">{{ moveContentForm.file_name }}</span>
          <span v-if="moveContentForm.kind === 'disk'" class="ml-1 font-mono uppercase">({{ moveContentForm.source_format }})</span>
        </div>
        <label class="block">Target Storage:
          <select v-model="moveContentForm.target_storage_id" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-if="moveTargetDatastores.length === 0" value="" disabled>No compatible target storage available</option>
            <option v-for="ds in moveTargetDatastores" :key="ds.id" :value="ds.id">{{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free</option>
          </select>
        </label>
        <label v-if="moveContentForm.kind === 'disk'" class="block">Target Format:
          <select v-model="moveContentForm.target_format" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="qcow2">qcow2 (Thin + Snapshots)</option>
            <option value="raw">raw (Max IOPS)</option>
          </select>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="moveContentForm.delete_source" type="checkbox" />
          <span>Delete source file after transfer completes</span>
        </label>
        <div
          v-if="moveContentForm.kind === 'disk' && moveContentForm.vm_uuid && vms.find((x) => x.config.uuid === moveContentForm.vm_uuid)?.status === 'running'"
          class="rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-[11px] text-sky-300"
        >
          VM is running: live storage migration will stream blocks via QEMU QMP <span class="font-mono">drive-mirror</span> without shutting down the guest.
        </div>
        <div v-if="moveDiskSameTarget" class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-300">
          Select a different storage or change the disk format to migrate.
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isBusy('move-content')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="moveContentOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('move-content') || !moveContentForm.target_storage_id || moveDiskSameTarget" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitMoveContent">
            <PuqLoader v-if="isBusy('move-content')" variant="spinner" size="xs" />
            <span>{{ moveContentForm.delete_source ? 'Move' : 'Copy' }}</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Reassign Unused / Orphan Disk to VM -->
    <div v-if="reassignDiskItem" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('reassign-inspect') && (reassignDiskItem = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('reassign-inspect')" class="space-y-3">
        <div class="font-semibold text-sm">Reassign Disk to Virtual Machine</div>
        <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">
          {{ reassignDiskItem.file_name }} · {{ formatBytes(reassignDiskItem.provisioned_bytes) }}
        </div>
        <label class="block">Target Virtual Machine:
          <select v-model="reassignDiskForm.target_vm_uuid" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="v in vms.filter((x) => x.config.uuid !== reassignDiskItem?.vm_uuid)" :key="v.config.uuid" :value="v.config.uuid">
              {{ v.config.name }} — {{ v.status }}
            </option>
          </select>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="reassignDiskForm.attach" type="checkbox" />
          <span>Attach directly to target VM</span>
        </label>
        <div v-if="reassignDiskForm.attach" class="grid grid-cols-2 gap-2">
          <label class="block">Controller:
            <select v-model="reassignDiskForm.controller" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="virtio-scsi-single">VirtIO SCSI Single</option>
              <option value="virtio-blk">VirtIO Block</option>
              <option value="sata">SATA</option>
              <option value="ide">IDE</option>
            </select>
          </label>
          <label class="flex items-center gap-2 mt-5 cursor-pointer">
            <input v-model="reassignDiskForm.backup" type="checkbox" />
            <span>Include in Backups</span>
          </label>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isBusy('reassign-inspect')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="reassignDiskItem = null">Cancel</button>
          <button type="button" :disabled="isBusy('reassign-inspect') || !reassignDiskForm.target_vm_uuid" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitReassignFromInspect">
            <PuqLoader v-if="isBusy('reassign-inspect')" variant="spinner" size="xs" />
            <span>Reassign Disk</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: 30-Second Network Safe Rollback Confirmation -->
    <Teleport to="body">
      <div v-if="netPendingModal" class="fixed inset-0 z-[120] flex items-center justify-center bg-slate-950/80 backdrop-blur-[1px] p-4">
        <div :inert="confirmingNetPending || revertingNetPending" class="w-full max-w-md rounded-2xl border border-amber-500/50 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
          <div class="flex items-start gap-3">
            <AlertTriangle class="h-5 w-5 text-amber-400 shrink-0 mt-0.5" />
            <div class="space-y-1.5">
              <h4 class="text-sm font-semibold text-amber-200">Confirm Network Connectivity</h4>
              <p class="text-slate-300 leading-relaxed">
                Network bridge changes were applied. Confirm reachability within
                <span class="font-mono font-bold text-amber-300">{{ netPendingModal.remaining_sec }}s</span>
                or PUQ-NAS will automatically revert to the previous working network configuration.
              </p>
              <div
                class="inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-[11px] font-medium"
                :class="netPendingModal.status === 'reachable'
                  ? 'bg-emerald-500/15 text-emerald-300'
                  : netPendingModal.status === 'reconnecting'
                    ? 'bg-amber-500/15 text-amber-300'
                    : 'bg-slate-800 text-slate-300'"
              >
                <span
                  class="h-1.5 w-1.5 rounded-full"
                  :class="netPendingModal.status === 'reachable' ? 'bg-emerald-400' : netPendingModal.status === 'reconnecting' ? 'bg-amber-400 animate-pulse' : 'bg-slate-400 animate-pulse'"
                />
                <span>
                  {{
                    netPendingModal.status === 'reachable'
                      ? 'Host reachable — click Confirm & Keep Settings to save'
                      : netPendingModal.status === 'reconnecting'
                        ? 'Reconnecting to host...'
                        : 'Checking host reachability...'
                  }}
                </span>
              </div>
            </div>
          </div>
          <div class="flex justify-end gap-2 border-t border-slate-800 pt-3">
            <button type="button" :disabled="confirmingNetPending || revertingNetPending" class="inline-flex items-center gap-1 rounded-lg border border-slate-700 px-3 py-1.5 text-slate-200 cursor-pointer disabled:opacity-50" @click="rollbackNetChange">
              <PuqLoader v-if="revertingNetPending" variant="spinner" size="xs" />
              <RotateCcw v-else class="h-3.5 w-3.5" />
              <span>Revert Now</span>
            </button>
            <button type="button" :disabled="confirmingNetPending || revertingNetPending" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer disabled:opacity-50" @click="confirmNetChange">
              <PuqLoader v-if="confirmingNetPending" variant="spinner" size="xs" />
              <span>Confirm &amp; Keep Settings</span>
            </button>
          </div>
        </div>
      </div>
    </Teleport>

    <DeleteVMModal
      :open="deleteVMModalOpen"
      :vm-uuid="selectedVM?.config.uuid || ''"
      :vm-name="selectedVM?.config.name || ''"
      :storage-broken="Boolean(selectedVM?.storage_broken)"
      :storage-error="selectedVM?.storage_error || ''"
      :loading="Boolean(selectedVM && isBusy(`vm-delete-${selectedVM.config.uuid}`))"
      @cancel="deleteVMModalOpen = false"
      @confirm="executeDeleteSelectedVM"
    />

    <!-- MODAL: Relocate VM Config / Storage -->
    <div v-if="moveVMStorageModal.open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('move-vm-storage') && (moveVMStorageModal.open = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('move-vm-storage')" class="space-y-3">
          <div class="font-semibold text-sm">Relocate VM Storage</div>
          <div style="color: var(--puq-text-muted);">
            VM: <span class="font-semibold" style="color: var(--puq-text);">{{ moveVMStorageModal.vm_name }}</span>
          </div>
          <label class="block">Target Storage Pool:
            <select v-model="moveVMStorageModal.target_storage_id" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="" disabled>Select target storage...</option>
              <option
                v-for="ds in datastores.filter((d) => d.enabled !== false && d.type !== 'pbs' && d.id !== moveVMStorageModal.source_storage_id && (!d.content_types?.length || d.content_types.includes('images')))"
                :key="ds.id"
                :value="ds.id"
              >
                {{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free
              </option>
            </select>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="moveVMStorageModal.move_disks" type="checkbox" />
            <span>Also migrate attached virtual disks to target storage</span>
          </label>
          <div class="text-[11px] rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
            Running VMs (including UEFI / TPM 2.0) migrate online without stopping.
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" :disabled="isBusy('move-vm-storage')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="moveVMStorageModal.open = false">Cancel</button>
            <button type="button" :disabled="isBusy('move-vm-storage') || !moveVMStorageModal.target_storage_id" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitMoveVMStorage">
              <PuqLoader v-if="isBusy('move-vm-storage')" variant="spinner" size="xs" />
              <span>Relocate VM</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Clone VM -->
    <div v-if="cloneVMModal.open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy(`vm-clone-${cloneVMModal.source_uuid}`) && (cloneVMModal.open = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy(`vm-clone-${cloneVMModal.source_uuid}`)" class="space-y-3">
          <div class="font-semibold text-sm">Clone "{{ cloneVMModal.source_name }}"</div>
          <label class="block">New VM Name:
            <input v-model="cloneVMModal.name" type="text" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <div v-if="cloneVMModal.name.trim() && validateVMName(cloneVMModal.name)" class="mt-1 text-[10px] text-rose-400">
              {{ validateVMName(cloneVMModal.name) }}
            </div>
          </label>
          <label class="block">Target Storage:
            <select v-model="cloneVMModal.target_storage_id" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option v-for="ds in imageCapableDatastores" :key="ds.id" :value="ds.id">
                {{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free
              </option>
            </select>
          </label>
          <label class="block">Disk Format:
            <select v-model="cloneVMModal.disk_format" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="same">Same as source</option>
              <option value="qcow2">QCOW2</option>
              <option value="raw">RAW</option>
            </select>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="cloneVMModal.regenerate_macs" type="checkbox" />
            <span>Regenerate network MAC addresses</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="cloneVMModal.start_after" type="checkbox" />
            <span>Start cloned VM after completion</span>
          </label>
          <div v-if="cloneVMModal.source_running" class="rounded-lg border border-sky-500/35 bg-sky-500/10 px-3 py-2 text-[11px] text-sky-300">
            Live online cloning will copy running disks without stopping the source VM.
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" :disabled="isBusy(`vm-clone-${cloneVMModal.source_uuid}`)" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="cloneVMModal.open = false">Cancel</button>
            <button type="button" :disabled="isBusy(`vm-clone-${cloneVMModal.source_uuid}`) || Boolean(validateVMName(cloneVMModal.name))" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitCloneVMModal">
              <PuqLoader v-if="isBusy(`vm-clone-${cloneVMModal.source_uuid}`)" variant="spinner" size="xs" />
              <span>Clone VM</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Restore Backup -->
    <div v-if="restoreBackupModal.open && restoreBackupModal.backup" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="restoreBackupModal.open = false">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="space-y-3">
          <div class="font-semibold text-sm">Restore Backup: {{ restoreBackupModal.backup.file_name }}</div>
          <label class="block">Restore Destination:
            <select v-model="restoreBackupModal.target_vm_uuid" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="">Create new Virtual Machine</option>
              <option v-for="v in vms" :key="v.config.uuid" :value="v.config.uuid" :disabled="isVMRowLocked(v)">
                Overwrite: {{ v.config.name }} ({{ vmRowStatusLabel(v.status) }})
              </option>
            </select>
          </label>
          <label v-if="!restoreBackupModal.target_vm_uuid" class="block">VM Name (optional):
            <input v-model="restoreBackupModal.name" type="text" placeholder="Auto-detected from backup metadata" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <div v-if="restoreBackupModal.name.trim() && validateVMName(restoreBackupModal.name)" class="mt-1 text-[10px] text-rose-400">
              {{ validateVMName(restoreBackupModal.name) }}
            </div>
          </label>
          <label class="block">Target Storage:
            <select v-model="restoreBackupModal.storage_id" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option v-for="ds in imageCapableDatastores" :key="ds.id" :value="ds.id">
                {{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free
              </option>
            </select>
          </label>
          <div v-if="restoreBackupMustStop && restoreBackupTargetVM" class="rounded-lg border border-amber-500/40 bg-amber-500/15 px-3 py-2 text-[11px] text-amber-200 flex items-center justify-between gap-2">
            <span>Virtual machine "{{ restoreBackupTargetVM.config.name }}" is {{ restoreBackupTargetVM.status }}. It must be stopped before restoring over it.</span>
            <button type="button" :disabled="isBusy(`vm-stop-${restoreBackupTargetVM.config.uuid}`)" class="shrink-0 rounded bg-amber-600 px-2.5 py-1 font-semibold text-white hover:bg-amber-500 disabled:opacity-50 cursor-pointer" @click="runVmPowerAction(restoreBackupTargetVM.config.uuid, 'stop', restoreBackupTargetVM.config.name)">
              Stop VM
            </button>
          </div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="restoreBackupModal.start_after" type="checkbox" />
            <span>Start VM after restore</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="restoreBackupModal.open = false">Cancel</button>
            <button type="button" :disabled="restoreBackupMustStop || (!restoreBackupModal.target_vm_uuid && Boolean(restoreBackupModal.name.trim() && validateVMName(restoreBackupModal.name)))" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer disabled:opacity-50" @click="submitRestoreBackupModal">
              <span>Restore</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Download ISO from HTTPS URL -->
    <div v-if="isoDownloadModal.open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="isoDownloadModal.open = false">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <div class="font-semibold text-sm">Download ISO from URL</div>
          <button
            type="button"
            class="rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-medium text-sky-300 hover:bg-sky-500/20 cursor-pointer"
            @click="prefillVirtioWinISO"
          >
            VirtIO Drivers (virtio-win.iso)
          </button>
        </div>
        <label class="block">Target Datastore:
          <select v-model="isoDownloadModal.datastore_id" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in isoCapableDatastores" :key="ds.id" :value="ds.id">
              {{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free
            </option>
          </select>
        </label>
        <label class="block">HTTPS URL:
          <input v-model="isoDownloadModal.url" type="url" placeholder="https://example.com/image.iso" class="mt-1 w-full rounded border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        </label>
        <label class="block">Filename (optional):
          <input v-model="isoDownloadModal.filename" type="text" placeholder="Auto-detected from URL (.iso)" class="mt-1 w-full rounded border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        </label>
        <div v-if="isoDownloadModal.error" class="text-[11px] text-rose-400">{{ isoDownloadModal.error }}</div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="isoDownloadModal.open = false">Cancel</button>
          <button type="button" :disabled="!isoDownloadModal.url.trim() || !isoDownloadModal.datastore_id" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitDownloadISOModal">
            <Download class="h-3.5 w-3.5" />
            <span>Download</span>
          </button>
        </div>
      </div>
    </div>

    <!-- MODAL: Backup Config Preview -->
    <div v-if="backupConfigModal.open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="backupConfigModal.open = false">
      <div class="relative w-full max-w-2xl overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <div class="font-semibold text-sm">Backup Configuration: {{ backupConfigModal.fileName }}</div>
          <button type="button" class="rounded p-1 hover:opacity-80 cursor-pointer" @click="backupConfigModal.open = false">
            <X class="h-4 w-4" />
          </button>
        </div>
        <div v-if="backupConfigModal.loading" class="flex items-center gap-2 py-4" style="color: var(--puq-text-muted);">
          <PuqLoader variant="spinner" size="sm" />
          <span>Inspecting archive header...</span>
        </div>
        <div v-else-if="backupConfigModal.error" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-3 text-rose-300">
          {{ backupConfigModal.error }}
        </div>
        <div v-else-if="backupConfigModal.data" class="space-y-3 max-h-[70vh] overflow-y-auto">
          <div v-if="backupConfigModal.data.parsed_vm" class="grid grid-cols-2 sm:grid-cols-4 gap-2 rounded-lg border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <div><span style="color: var(--puq-text-muted);">Name:</span> <span class="font-semibold">{{ backupConfigModal.data.parsed_vm.name || '—' }}</span></div>
            <div><span style="color: var(--puq-text-muted);">CPU:</span> <span class="font-mono">{{ (backupConfigModal.data.parsed_vm.hardware?.sockets || 1) * (backupConfigModal.data.parsed_vm.hardware?.cores || 1) }} vCPU</span></div>
            <div><span style="color: var(--puq-text-muted);">RAM:</span> <span class="font-mono">{{ backupConfigModal.data.parsed_vm.hardware?.memory_mb || 0 }} MiB</span></div>
            <div><span style="color: var(--puq-text-muted);">BIOS:</span> <span class="font-mono">{{ backupConfigModal.data.parsed_vm.hardware?.bios || 'ovmf' }}</span></div>
          </div>
          <div v-if="backupConfigModal.data.devices?.length" class="space-y-1">
            <div class="font-semibold">Archived Disks ({{ backupConfigModal.data.devices.length }})</div>
            <div class="rounded-lg border divide-y" style="border-color: var(--puq-border);">
              <div v-for="d in backupConfigModal.data.devices" :key="d.dev_id" class="flex items-center justify-between px-3 py-1.5 font-mono">
                <span>{{ d.name }}</span>
                <span>{{ formatBytes(d.size) }}</span>
              </div>
            </div>
          </div>
          <div v-if="backupConfigModal.data.configs && Object.keys(backupConfigModal.data.configs).length" class="space-y-2">
            <div v-for="(val, key) in backupConfigModal.data.configs" :key="key" class="space-y-1">
              <div class="font-mono font-semibold text-[11px]" style="color: var(--puq-text-muted);">{{ key }}</div>
              <pre class="max-h-56 overflow-auto rounded-lg border p-2.5 font-mono text-[11px] whitespace-pre-wrap" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">{{ val }}</pre>
            </div>
          </div>
        </div>
        <div class="flex justify-end pt-1">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="backupConfigModal.open = false">Close</button>
        </div>
      </div>
    </div>

    <!-- MODAL: Storage Cache & Orphaned Temp Cleanup -->
    <div v-if="storageCleanupModal.open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!storageCleanupModal.running && (storageCleanupModal.open = false)">
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="font-semibold text-sm">Clean Up Backup Cache &amp; Orphaned Temp Files</div>
        <div v-if="storageCleanupModal.loading" class="flex items-center gap-2 py-4" style="color: var(--puq-text-muted);">
          <PuqLoader variant="spinner" size="sm" />
          <span>Scanning datastores for orphaned backup temporary files...</span>
        </div>
        <div v-else-if="storageCleanupModal.error" class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-rose-300">
          {{ storageCleanupModal.error }}
        </div>
        <div v-else-if="storageCleanupModal.report" class="space-y-3">
          <div class="grid grid-cols-2 gap-2 rounded-lg border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div>VM Disks: <span class="font-semibold">{{ formatBytes(storageCleanupModal.report.categories?.vms || 0) }}</span></div>
            <div>Backups: <span class="font-semibold">{{ formatBytes(storageCleanupModal.report.categories?.backups || 0) }}</span></div>
            <div>ISO Images: <span class="font-semibold">{{ formatBytes(storageCleanupModal.report.categories?.isos || 0) }}</span></div>
            <div>Orphaned Temp: <span class="font-semibold text-amber-400">{{ formatBytes(storageCleanupModal.report.total_orphan_bytes || 0) }}</span></div>
          </div>
          <div v-if="storageCleanupModal.report.orphans.length === 0" class="py-2" style="color: var(--puq-text-muted);">
            No orphaned backup cache or temporary files found.
          </div>
          <div v-else class="max-h-44 overflow-y-auto rounded border divide-y font-mono text-[11px]" style="border-color: var(--puq-border);">
            <div v-for="o in storageCleanupModal.report.orphans" :key="o.path" class="flex items-center justify-between gap-2 px-2.5 py-1.5">
              <span class="truncate">{{ o.path }}</span>
              <span class="shrink-0">{{ formatBytes(o.size_bytes) }}</span>
            </div>
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="storageCleanupModal.running" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="storageCleanupModal.open = false">Close</button>
          <button v-if="storageCleanupModal.report && storageCleanupModal.report.orphans.length > 0" type="button" :disabled="storageCleanupModal.running" class="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="confirmRunStorageCleanup">
            <PuqLoader v-if="storageCleanupModal.running" variant="spinner" size="xs" />
            <span>Delete {{ storageCleanupModal.report.orphans.length }} Orphaned Items</span>
          </button>
        </div>
      </div>
    </div>

    <div v-if="poolModalOpen" class="fixed inset-0 z-[70] flex items-center justify-center bg-black/60 p-4" @click.self="poolModalOpen = false">
      <div class="w-full max-w-md rounded-xl border p-4 space-y-3 text-xs" style="border-color: var(--puq-border); background-color: var(--puq-bg-card); color: var(--puq-text);">
        <div class="flex items-center justify-between">
          <div class="font-semibold text-sm">{{ poolForm.id ? 'Edit Resource Pool' : 'Create Resource Pool' }}</div>
          <button type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="poolModalOpen = false">Close</button>
        </div>
        <div class="space-y-2">
          <div class="grid grid-cols-4 gap-2">
            <div class="col-span-3">
              <label class="block mb-1 font-medium">Pool Name</label>
              <input v-model="poolForm.name" type="text" class="w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Color</label>
              <input v-model="poolForm.color" type="color" class="h-8 w-full rounded border p-0.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </div>
          </div>
          <div>
            <label class="block mb-1 font-medium">Comment</label>
            <input v-model="poolForm.comment" type="text" class="w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
          </div>
          <div class="grid grid-cols-2 gap-2">
            <div><label class="block mb-1">Max VMs (0 = unlimited)</label><input v-model.number="poolForm.max_vms" type="number" min="0" class="w-full rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" /></div>
            <div><label class="block mb-1">Max vCPU</label><input v-model.number="poolForm.max_vcpu" type="number" min="0" class="w-full rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" /></div>
            <div><label class="block mb-1">Max RAM (MB)</label><input v-model.number="poolForm.max_ram_mb" type="number" min="0" step="512" class="w-full rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" /></div>
            <div><label class="block mb-1">Max Storage (GB)</label><input v-model.number="poolForm.max_storage_gb" type="number" min="0" class="w-full rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" /></div>
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-1">
          <button type="button" class="rounded border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="poolModalOpen = false">Cancel</button>
          <button type="button" :disabled="poolSaving || !poolForm.name.trim()" class="rounded bg-[#0077e6] px-3 py-1.5 font-semibold text-white disabled:opacity-45 cursor-pointer" @click="savePool">
            {{ poolSaving ? 'Saving...' : 'Save Pool' }}
          </button>
        </div>
      </div>
    </div>

    <PuqConfirmModal
      :open="confirmClearAllMetricsOpen"
      title="Clear All VM Statistics"
      message="Delete historical CPU, memory, disk, IOPS, and network telemetry files for all virtual machines? Live monitoring continues unaffected."
      confirm-label="Clear All Statistics"
      variant="danger"
      :loading="clearingAllMetrics"
      @cancel="confirmClearAllMetricsOpen = false"
      @confirm="clearAllVMMetrics"
    />

    <PuqConfirmModal
      :open="Boolean(confirmAction)"
      :title="confirmAction?.title || ''"
      :message="confirmAction?.message || ''"
      :confirm-label="confirmAction?.confirmLabel || 'Confirm'"
      :variant="confirmAction?.variant || 'danger'"
      :loading="confirmBusy"
      :default-cancel="true"
      @cancel="confirmAction = null"
      @confirm="runConfirmModal"
    />

    <NasFilePickerModal
      :open="storagePickerOpen"
      mode="dir"
      title="Select Directory for VM Storage"
      @close="storagePickerOpen = false"
      @select="(p) => { storageForm.path = p; storagePickerOpen = false }"
    />
  </div>
</template>
