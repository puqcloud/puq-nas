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
} from 'lucide-vue-next'
import CreateVMWizard from '../components/vmm/CreateVMWizard.vue'
import ImportVMWizard from '../components/vmm/ImportVMWizard.vue'
import NasFilePickerModal from '../components/vmm/NasFilePickerModal.vue'
import DeleteVMModal from '../components/vmm/DeleteVMModal.vue'
import VMMOverviewPanel from '../components/vmm/VMMOverviewPanel.vue'
import PuqLoader from '../components/PuqLoader.vue'
import PuqConfirmModal from '../components/PuqConfirmModal.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import PuqOccupancyBar from '../components/ui/PuqOccupancyBar.vue'
import { useVMTaskStore } from '../desktop/useVMTaskStore'
import { useVMDetailWindows } from '../desktop/useVMDetailWindows'
import { pushSuccess } from '../desktop/useToastStore'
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
})
const settingsInitialized = ref(false)
const pbsStatus = ref<{ installed?: boolean; running?: boolean; url?: string; version?: string }>({})
const hostNICs = ref<{ name: string; state: string; speed_mbps: number }[]>([])

const selectedVMUUID = ref<string | null>(null)
const vmSearch = ref('')
const errMsg = ref('')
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
  vmTaskStore.activeOperations.value.filter((o) => o.kind === 'vm_backup'),
)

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
    (o) => o.kind === 'iso_upload' || o.action === 'import_iso'
  )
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
    return v.config.name.toLowerCase().includes(q) || (v.guest_ips || []).some((ip) => ip.includes(q))
  })
})

const selectedVM = computed(() => vms.value.find((v) => v.config.uuid === selectedVMUUID.value) || null)

function dsNameById(id?: string, fallback = ''): string {
  if (!id) return fallback
  return formatStorageName(datastores.value, id, fallback)
}

const imageCapableDatastores = computed(() =>
  datastores.value.filter(
    (d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('images'))
  )
)

function isVMRowLocked(v: VMStatusView): boolean {
  return Boolean(v.active_lock || v.config.lock) || v.status === 'backing_up' || v.status === 'restoring' || v.status === 'cloning'
}

function isVMRowRunning(v: VMStatusView): boolean {
  const s = v.power_state || v.status
  return s === 'running' || s === 'paused' || s === 'starting' || s === 'shutting_down'
}

function vmRowStatusBadgeClass(status: string): string {
  if (status === 'backing_up') return 'bg-indigo-500/20 text-indigo-300'
  if (status === 'restoring') return 'bg-amber-500/20 text-amber-300'
  if (status === 'cloning') return 'bg-cyan-500/20 text-cyan-300'
  if (status === 'running') return 'bg-emerald-500/20 text-emerald-400'
  return 'bg-slate-500/20 text-slate-400'
}

function vmRowStatusLabel(status: string): string {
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
  start_after: false,
})

function openRestoreBackupModal(b: VMBackupRecord) {
  restoreBackupModal.value = {
    open: true,
    backup: b,
    target_vm_uuid: '',
    storage_id: imageCapableDatastores.value[0]?.id || '',
    start_after: false,
  }
}

async function submitRestoreBackupModal() {
  const b = restoreBackupModal.value.backup
  if (!b) return
  await withBusy('restore-backup', async () => {
    try {
      const res = await fetch('/api/v1/vms/backups/restore', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          file_path: b.file_path,
          target_vm_uuid: restoreBackupModal.value.target_vm_uuid,
          storage_id: restoreBackupModal.value.storage_id,
          start_after: restoreBackupModal.value.start_after,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Restore failed')
      if (data.operation) {
        vmTaskStore.upsertOperation(data.operation)
      }
      restoreBackupModal.value.open = false
      await Promise.all([refreshAll(), vmTaskStore.refreshOperations()])
      pushSuccess('Restore queued in Task Queue.', 'Virtual Machine Manager')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Restore failed'
    }
  })
}

function formatStorageOpSummary(op: VMOperation, currentStorageId?: string): string {
  const label = vmTaskStore.formatVMOpLabel(op)
  const targetName = op.vm_name || op.target_id || op.title
  if (op.target_storage_id && op.storage_id && op.target_storage_id !== op.storage_id) {
    const dir =
      currentStorageId && op.target_storage_id === currentStorageId
        ? `From ${dsNameById(op.storage_id)}`
        : `-> ${dsNameById(op.target_storage_id)}`
    return `${targetName} (${dir}) · ${label}`
  }
  return `${targetName} · ${label}`
}

const inspectActiveOps = computed(() => {
  const dsId = inspectContents.value?.datastore.id
  if (!dsId) return []
  return vmTaskStore.runningOpsForStorage(dsId)
})

const inspectVMMigrationOps = computed(() =>
  inspectActiveOps.value.filter((o) => o.kind === 'vm_move_storage')
)

const inspectDiskMigrationOps = computed(() =>
  inspectActiveOps.value.filter((o) => o.kind === 'disk_move')
)

const inspectContentMoveOps = computed(() =>
  inspectActiveOps.value.filter((o) => o.kind === 'content_move')
)

let pollTimer: number | null = null

async function refreshAll() {
  try {
    const tasks: Array<Promise<unknown>> = [
      fetch('/api/v1/vms/overview', { credentials: 'include' }).then(async (r) => {
        if (r.ok) overview.value = await r.json()
      }),
      fetch('/api/v1/vms', { credentials: 'include' }).then(async (r) => {
        if (r.ok) {
          const list = ((await r.json()).vms || []) as VMStatusView[]
          const deleted = vmTaskStore.state.recentlyDeletedVMs
          vms.value = list.filter((v) => !deleted[v.config.uuid])
        }
      }),
      fetch('/api/v1/vms/datastores', { credentials: 'include' }).then(async (r) => {
        if (r.ok) datastores.value = (await r.json()).datastores || []
      }),
      fetch('/api/v1/vms/networks', { credentials: 'include' }).then(async (r) => {
        if (r.ok) bridges.value = (await r.json()).networks || []
      }),
      fetch('/api/v1/vms/images', { credentials: 'include' }).then(async (r) => {
        if (r.ok) images.value = (await r.json()).images || []
      }),
      fetch('/api/v1/vms/backup-jobs', { credentials: 'include' }).then(async (r) => {
        if (r.ok) backupJobs.value = (await r.json()).jobs || []
      }),
      fetch('/api/v1/vms/backups', { credentials: 'include' }).then(async (r) => {
        if (r.ok) allBackups.value = (await r.json()).backups || []
      }),
      fetch('/api/v1/vms/logs', { credentials: 'include' }).then(async (r) => {
        if (r.ok) logs.value = (await r.json()).logs || []
      }),
      fetch('/api/v1/vms/settings', { credentials: 'include' }).then(async (r) => {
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
            }
            settingsInitialized.value = true
          }
        }
      }),
      fetch('/api/v1/vms/pbs/status', { credentials: 'include' }).then(async (r) => {
        if (r.ok) pbsStatus.value = await r.json()
      }),
      fetch('/api/v1/vms/host-nics', { credentials: 'include' }).then(async (r) => {
        if (r.ok) hostNICs.value = (await r.json()).nics || []
      }),
    ]
    if (props.isAdmin) {
      tasks.push(
        fetch('/api/v1/system/network', { credentials: 'include' })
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
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to refresh VMM state'
  }
}

async function vmPowerAction(vmUuid: string, action: 'start' | 'shutdown' | 'stop' | 'reboot', vmName?: string) {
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

function deleteSelectedVM() {
  if (!selectedVM.value) return
  deleteVMModalOpen.value = true
}

async function executeDeleteSelectedVM(opts: { purgeDisks: boolean; purgeBackups: boolean }) {
  if (!selectedVM.value) return
  const vmUuid = selectedVM.value.config.uuid
  const vmName = selectedVM.value.config.name
  await withBusy(`vm-delete-${vmUuid}`, async () => {
    try {
      const res = await fetch(
        `/api/v1/vms/${encodeURIComponent(vmUuid)}?purge=${opts.purgeDisks ? 'true' : 'false'}&purge_backups=${opts.purgeBackups ? 'true' : 'false'}`,
        {
          method: 'DELETE',
          credentials: 'include',
        },
      )
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Delete failed')
      vmTaskStore.markVMRecentlyDeleted(vmUuid)
      vms.value = vms.value.filter((v) => v.config.uuid !== vmUuid)
      deleteVMModalOpen.value = false
      selectedVMUUID.value = null
      pushSuccess(
        opts.purgeDisks ? `Deleted "${vmName}" and its disks.` : `Deleted "${vmName}" (disks preserved in storage).`,
        'Virtual Machine Manager',
      )
      void refreshAll()
      void vmTaskStore.refreshOperations()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Delete failed'
    }
  })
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

function removeStorage(ds: VMDatastore) {
  confirmAction.value = {
    title: `Remove Storage "${ds.name}"`,
    message: `Remove storage pool "${ds.name}" (${ds.id}) from Virtual Machine Manager?`,
    confirmLabel: 'Remove Storage',
    variant: 'danger',
    run: async () => {
      await withBusy(`rm-storage-${ds.id}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/datastores/${encodeURIComponent(ds.id)}`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Remove storage failed')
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

function deleteInspectDisk(d: VMDatastoreDiskItem) {
  if (!d.orphan && !d.is_unused) return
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
          if (!res.ok) throw new Error(data.error || 'Delete disk failed')
          if (inspectContents.value) {
            inspectContents.value.disks = inspectContents.value.disks.filter((item) => item.file_path !== d.file_path)
          }
          pushSuccess(`Deleted unattached disk ${d.file_name}.`, 'VM Storage')
          void refreshAll()
          if (inspectModalOpen.value && inspectContents.value) {
            void openInspectStorage(inspectContents.value.datastore, true)
          }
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

async function openInspectStorage(ds: VMDatastore, preserveTab = false) {
  const sameStore = inspectModalOpen.value && inspectContents.value?.datastore.id === ds.id
  inspectModalOpen.value = true
  if (!preserveTab && !sameStore) {
    inspectTab.value = 'disks'
    inspectContents.value = null
  }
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
          images.value = images.value.filter((item) => item.full_path !== img.full_path && item.id !== img.id)
          if (inspectContents.value) {
            inspectContents.value.isos = inspectContents.value.isos.filter((item) => item.full_path !== img.full_path)
          }
          pushSuccess(`Deleted ISO ${img.name}.`, 'ISO Images')
          void refreshAll()
          if (inspectModalOpen.value && inspectContents.value) {
            void openInspectStorage(inspectContents.value.datastore, true)
          }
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
      const isEdit = Boolean(jobForm.value.id)
      const url = isEdit ? `/api/v1/vms/backup-jobs/${encodeURIComponent(jobForm.value.id)}` : '/api/v1/vms/backup-jobs'
      const res = await fetch(url, {
        method: isEdit ? 'PUT' : 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(jobForm.value),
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
          allBackups.value = allBackups.value.filter((item) => item.file_path !== b.file_path)
          if (inspectContents.value) {
            inspectContents.value.backups = inspectContents.value.backups.filter((item) => item.file_path !== b.file_path)
          }
          pushSuccess(`Deleted backup ${b.file_name}.`, 'VM Backups')
          void refreshAll()
          if (inspectModalOpen.value && inspectContents.value) {
            void openInspectStorage(inspectContents.value.datastore, true)
          }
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
      pushSuccess('Proxmox Backup Server container deployment started.', 'VMM Settings')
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

onMounted(() => {
  vmTaskStore.startStream()
  void refreshAll()
  pollTimer = window.setInterval(() => void refreshAll(), 4000)
  unsubOpFinished = vmTaskStore.onOperationFinished((op) => {
    if (op.status !== 'completed') return
    if (op.kind === 'vm_delete' && op.vm_uuid) {
      vms.value = vms.value.filter((v) => v.config.uuid !== op.vm_uuid)
      if (selectedVMUUID.value === op.vm_uuid) selectedVMUUID.value = null
    }
    if (op.kind === 'disk_delete' && op.target_id && inspectContents.value) {
      inspectContents.value.disks = inspectContents.value.disks.filter(
        (d) => d.raw_disk_id !== op.target_id && d.file_path !== op.target_id,
      )
    }
  })
})

onBeforeUnmount(() => {
  if (pollTimer) window.clearInterval(pollTimer)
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
              :disabled="!selectedVM || isVMRowRunning(selectedVM) || isVMRowLocked(selectedVM) || isBusy(`vm-start-${selectedVM?.config.uuid}`)"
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
              :disabled="!selectedVM || isVMRowRunning(selectedVM) || isVMRowLocked(selectedVM) || isBusy(`vm-delete-${selectedVM?.config.uuid}`)"
              class="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 px-2.5 py-1.5 text-rose-400 font-medium disabled:opacity-40 cursor-pointer"
              @click="deleteSelectedVM"
            >
              <PuqLoader v-if="isBusy(`vm-delete-${selectedVM?.config.uuid}`)" variant="spinner" size="xs" />
              <Trash2 v-else class="h-3.5 w-3.5" />
              <span>Delete</span>
            </button>
          </div>
          <input
            v-model="vmSearch"
            type="text"
            placeholder="Search VM or IP..."
            class="w-48 rounded-lg border px-2.5 py-1.5 text-xs"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
          />
        </div>

        <div class="flex-1 overflow-y-auto p-4">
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
                <tr v-if="filteredVMs.length === 0">
                  <td colspan="7" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
                    No virtual machines found. Click Create to provision one.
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
                      class="mt-1 inline-flex items-center gap-1.5 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span class="truncate max-w-44">{{ op.phase || op.title }} ({{ Math.round(op.percent) }}%)</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5">
                    <span
                      class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                      :class="vmRowStatusBadgeClass(v.status)"
                    >
                      {{ vmRowStatusLabel(v.status) }}
                    </span>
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
                <td class="px-3 py-2 text-[11px]">{{ j.last_status || '—' }}</td>
                <td class="px-3 py-2">{{ j.comment || '—' }}</td>
                <td class="px-3 py-2 text-right space-x-1">
                  <button type="button" :disabled="isBusy(`run-job-${j.id}`)" class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="runBackupJobNow(j)">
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
              <tr v-for="op in activeBackupOpsAll" :key="op.id" class="bg-sky-500/[0.06]">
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
                  <div class="flex items-center gap-1.5 text-sky-300 font-semibold">
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ op.target_id || op.title }}</span>
                  </div>
                  <div class="mt-1 flex items-center gap-2">
                    <div class="h-1 flex-1 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
                      <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, op.percent || 0)}%` }" />
                    </div>
                    <span class="text-[10px] text-sky-400">{{ op.phase }} ({{ Math.round(op.percent || 0) }}%)</span>
                  </div>
                </td>
                <td class="px-3 py-2">{{ dsNameById(op.storage_id, 'auto') }}</td>
                <td class="px-3 py-2 font-mono">—</td>
                <td class="px-3 py-2 text-sky-400">{{ op.status.toUpperCase() }}</td>
                <td class="px-3 py-2 text-center">—</td>
                <td class="px-3 py-2 text-right">
                  <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                </td>
              </tr>
              <tr v-for="b in allBackups" :key="b.file_path">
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
                    v-if="vmTaskStore.runningOpForTarget('backup', b.file_path)"
                    class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ vmTaskStore.runningOpForTarget('backup', b.file_path)?.phase }} ({{ Math.round(vmTaskStore.runningOpForTarget('backup', b.file_path)?.percent || 0) }}%)</span>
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
                    class="rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="openRestoreBackupModal(b)"
                  >
                    Restore
                  </button>
                  <button
                    v-if="isAdmin && b.storage_type !== 'pbs'"
                    type="button"
                    class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="openMoveContentModal({ kind: 'backup', vm_uuid: b.vm_uuid, source_storage_id: b.storage_id || '', file_path: b.file_path, file_name: b.file_name })"
                  >
                    <ArrowRightLeft class="h-3 w-3" />
                    <span>Move</span>
                  </button>
                  <button type="button" :disabled="b.protected || isBusy(`del-bkp-${b.file_path}`)" class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 disabled:opacity-35 cursor-pointer" @click="deleteBackupArchive(b)">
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
                  <span class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase" :class="ds.status === 'healthy' ? 'bg-emerald-500/20 text-emerald-400' : 'bg-amber-500/20 text-amber-400'">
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
                    :disabled="Boolean((ds.vm_count || 0) > 0 || (ds.disk_count || 0) > 0 || isBusy('rm-storage-' + ds.id))"
                    :title="((ds.vm_count || 0) > 0 || (ds.disk_count || 0) > 0) ? 'Relocate or delete all VM configs and disks on this storage before removing it' : 'Remove storage pool'"
                    class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed"
                    @click="removeStorage(ds)"
                  >
                    Remove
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
                v-for="op in activeISOUploadOps.filter((o) => !isoStorageFilter || (o.target_storage_id || o.storage_id) === isoStorageFilter)"
                :key="op.id"
                class="bg-sky-500/[0.06]"
              >
                <td class="px-3 py-2 font-mono font-semibold">
                  <div class="flex items-center gap-1.5 text-sky-300">
                    <PuqLoader variant="spinner" size="xs" />
                    <span class="truncate max-w-[260px]" :title="op.target_id || op.title">{{ op.target_id || op.title }}</span>
                  </div>
                  <div class="mt-1 flex items-center gap-2">
                    <div class="h-1 flex-1 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
                      <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, op.percent || 0)}%` }" />
                    </div>
                    <span class="text-[10px] text-sky-400 whitespace-nowrap">{{ op.phase || 'Uploading' }} ({{ Math.round(op.percent || 0) }}%)</span>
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
              <tr v-if="filteredISOs.length === 0 && activeISOUploadOps.filter((o) => !isoStorageFilter || (o.target_storage_id || o.storage_id) === isoStorageFilter).length === 0">
                <td colspan="6" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">No ISO images found across storages.</td>
              </tr>
              <tr v-for="img in filteredISOs" :key="img.id" class="puq-table-row">
                <td class="px-3 py-2 font-mono font-semibold">
                  <div class="truncate max-w-[280px]" :title="img.full_path">{{ img.name }}</div>
                  <div
                    v-if="vmTaskStore.runningOpForTarget('image', img.full_path)"
                    class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ vmTaskStore.runningOpForTarget('image', img.full_path)?.phase }} ({{ Math.round(vmTaskStore.runningOpForTarget('image', img.full_path)?.percent || 0) }}%)</span>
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
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click="openRenameISO(img)"
                    >
                      <Edit3 class="h-3 w-3" />
                      <span>Rename</span>
                    </button>
                    <button
                      type="button"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click="openMoveContentModal({ kind: 'iso', source_storage_id: img.storage_id, source_format: img.format, file_path: img.full_path, file_name: img.name, delete_source: false })"
                    >
                      <Copy class="h-3 w-3" />
                      <span>Copy</span>
                    </button>
                    <button
                      type="button"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                      style="border-color: var(--puq-border);"
                      @click="openMoveContentModal({ kind: 'iso', source_storage_id: img.storage_id, source_format: img.format, file_path: img.full_path, file_name: img.name, delete_source: true })"
                    >
                      <ArrowRightLeft class="h-3 w-3" />
                      <span>Move</span>
                    </button>
                    <button type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 hover:bg-rose-500/10 cursor-pointer" @click="deleteImage(img)">Delete</button>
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
          <div class="font-semibold text-sm">Proxmox Backup Server (Local Container)</div>
          <div class="text-xs" style="color: var(--puq-text-muted);">
            Status: {{ pbsStatus.installed ? (pbsStatus.running ? 'Running' : 'Installed (stopped)') : 'Not installed' }}
            <span v-if="pbsStatus.url"> · {{ pbsStatus.url }}</span>
          </div>
          <button
            v-if="isAdmin && !pbsStatus.installed"
            type="button"
            :disabled="isBusy('install-pbs')"
            class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium disabled:opacity-55 cursor-pointer"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
            @click="installPBS"
          >
            <PuqLoader v-if="isBusy('install-pbs')" variant="spinner" size="xs" />
            <span>Deploy Local PBS Container</span>
          </button>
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
    <div v-if="storageModalOpen" class="fixed inset-0 z-[60] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('save-storage') && (storageModalOpen = false)">
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <WindowLoaderOverlay :loading="isBusy('save-storage')" label="Saving storage..." />
        <div :inert="isBusy('save-storage')" class="space-y-3">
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

        <div class="space-y-1">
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
              <span class="truncate">{{ inspectContents?.datastore.name || '...' }}</span>
              <span v-if="inspectContents?.datastore.type" class="rounded px-1.5 py-0.5 font-mono text-[10px] uppercase" style="background-color: var(--puq-bg-muted);">
                {{ formatNFSTypeLabel(inspectContents.datastore) }}
              </span>
              <PuqLoader v-if="inspectLoading && inspectContents" variant="spinner" size="xs" />
            </div>
            <div v-if="inspectContents?.datastore.total_bytes" class="flex items-center gap-3 text-[11px]" style="color: var(--puq-text-muted);">
              <div class="h-1.5 w-32 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
                <div
                  class="h-full bg-[#0077e6]"
                  :style="{ width: `${Math.min(100, Math.round((inspectContents.datastore.used_bytes / inspectContents.datastore.total_bytes) * 100))}%` }"
                />
              </div>
              <span class="font-mono">
                {{ formatBytes(inspectContents.datastore.used_bytes) }} used · {{ formatBytes(inspectContents.datastore.free_bytes) }} free · {{ formatBytes(inspectContents.datastore.total_bytes) }} total
              </span>
            </div>
          </div>
          <button type="button" class="rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);" @click="inspectModalOpen = false">Close</button>
        </div>
        <div v-if="inspectActiveOps.length > 0" class="border-b px-5 py-2 space-y-1.5 bg-sky-500/[0.06]" style="border-color: var(--puq-border);">
          <div class="text-[11px] font-semibold text-sky-400 flex items-center gap-1.5">
            <PuqLoader variant="spinner" size="xs" />
            <span>Active Storage Operations ({{ inspectActiveOps.length }})</span>
          </div>
          <div class="grid grid-cols-1 md:grid-cols-2 gap-1.5">
            <div v-for="op in inspectActiveOps" :key="op.id" class="rounded-lg border border-sky-500/30 bg-sky-500/10 px-2.5 py-1.5 text-[11px]">
              <div class="flex items-center justify-between gap-2 font-medium">
                <span class="truncate">{{ formatStorageOpSummary(op, inspectContents?.datastore.id) }}</span>
              </div>
              <div class="mt-1 h-1 w-full overflow-hidden rounded-full bg-black/20">
                <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, Math.round(op.percent || 0))}%` }" />
              </div>
            </div>
          </div>
        </div>
        <div class="flex gap-1.5 border-b px-5 py-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'vms' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'vms'">
            VM Configs ({{ (inspectContents?.vms?.length || 0) + inspectVMMigrationOps.filter((o) => o.target_storage_id === inspectContents?.datastore.id && !(inspectContents?.vms || []).some((v) => v.vm_uuid === o.vm_uuid)).length }})
          </button>
          <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'disks' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'disks'">
            VM Disks ({{ (inspectContents?.disks.length || 0) + inspectDiskMigrationOps.filter((o) => o.target_storage_id === inspectContents?.datastore.id).length }})
          </button>
          <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'isos' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'isos'">
            ISO Images ({{ inspectContents?.isos.length || 0 }})
          </button>
          <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer" :class="inspectTab === 'backups' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'" @click="inspectTab = 'backups'">
            Backups ({{ inspectContents?.backups.length || 0 }})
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
                  v-for="op in inspectVMMigrationOps.filter((o) => o.target_storage_id === inspectContents?.datastore.id && !(inspectContents?.vms || []).some((v) => v.vm_uuid === o.vm_uuid))"
                  :key="op.id"
                  class="bg-sky-500/[0.06]"
                >
                  <td class="px-3 py-2.5 font-semibold whitespace-nowrap">
                    <div class="flex items-center gap-1.5 text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ op.vm_name || op.vm_uuid }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5">
                    <span class="rounded-full bg-sky-500/20 px-2 py-0.5 text-[10px] font-semibold uppercase text-sky-400">Migrating In</span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px]" colspan="2">
                    <div>{{ formatStorageOpSummary(op, inspectContents?.datastore.id) }}</div>
                    <div class="mt-1 h-1 w-full overflow-hidden rounded-full bg-black/20">
                      <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, Math.round(op.percent || 0))}%` }" />
                    </div>
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="(inspectContents?.vms || []).length === 0 && inspectVMMigrationOps.filter((o) => o.target_storage_id === inspectContents?.datastore.id).length === 0">
                  <td colspan="5" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No VM configurations stored on this pool.</td>
                </tr>
                <tr v-for="vmItem in (inspectContents?.vms || [])" :key="vmItem.vm_uuid" class="puq-table-row">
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
                    <button
                      v-if="isAdmin"
                      type="button"
                      class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer"
                      style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                      @click="openMoveVMStorage(vmItem)"
                    >
                      <ArrowRightLeft class="h-3 w-3" />
                      <span>Move VM / Config</span>
                    </button>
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
                  v-for="op in inspectDiskMigrationOps"
                  :key="op.id"
                  class="bg-sky-500/[0.06]"
                >
                  <td class="px-3 py-2.5 font-semibold whitespace-nowrap text-sky-400">
                    <div class="flex items-center gap-1.5">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ op.vm_name || op.vm_uuid || 'Disk Migration' }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <span class="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-sky-400">
                      {{ op.target_storage_id === inspectContents?.datastore.id ? 'Migrating In' : 'Migrating Out' }}
                    </span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px]" colspan="3">
                    <div>{{ formatStorageOpSummary(op, inspectContents?.datastore.id) }}</div>
                    <div class="mt-1 h-1 w-full overflow-hidden rounded-full bg-black/20">
                      <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, Math.round(op.percent || 0))}%` }" />
                    </div>
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="(inspectContents?.disks || []).length === 0 && inspectDiskMigrationOps.length === 0">
                  <td colspan="6" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No virtual disks in this storage.</td>
                </tr>
                <tr v-for="d in (inspectContents?.disks || [])" :key="d.file_path" class="puq-table-row">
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
                      v-if="vmTaskStore.runningOpForTarget('disk', d.raw_disk_id || d.disk_id?.replace(' (unused)', '') || d.file_path, d.vm_uuid)"
                      class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForTarget('disk', d.raw_disk_id || d.disk_id?.replace(' (unused)', '') || d.file_path, d.vm_uuid)!) }}</span>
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
                        v-if="isAdmin && (d.is_unused || d.orphan)"
                        type="button"
                        class="rounded border px-2 py-1 text-[11px] hover:opacity-85 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openReassignFromInspect(d)"
                      >
                        Reassign
                      </button>
                      <button
                        v-if="isAdmin"
                        type="button"
                        :disabled="Boolean(vmTaskStore.runningOpForTarget('disk', d.raw_disk_id || d.disk_id?.replace(' (unused)', '') || d.file_path, d.vm_uuid))"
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
                        :disabled="isBusy(`del-disk-${d.file_path}`)"
                        class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 hover:bg-rose-500/10 disabled:opacity-45 cursor-pointer"
                        @click="deleteInspectDisk(d)"
                      >
                        <PuqLoader v-if="isBusy(`del-disk-${d.file_path}`)" variant="spinner" size="xs" />
                        <Trash2 v-else class="h-3 w-3" />
                        <span>Delete</span>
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
                  v-for="op in activeISOUploadOps.filter((o) => (o.target_storage_id || o.storage_id) === inspectContents?.datastore.id)"
                  :key="op.id"
                  class="bg-sky-500/[0.06]"
                >
                  <td class="px-3 py-2.5 font-mono font-medium max-w-[280px]">
                    <div class="flex items-center gap-1.5 text-sky-300">
                      <PuqLoader variant="spinner" size="xs" />
                      <span class="truncate" :title="op.target_id || op.title">{{ op.target_id || op.title }}</span>
                    </div>
                    <div class="mt-1 flex items-center gap-2">
                      <div class="h-1 flex-1 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
                        <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, op.percent || 0)}%` }" />
                      </div>
                      <span class="text-[10px] text-sky-400">{{ Math.round(op.percent || 0) }}%</span>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">
                    <span v-if="op.bytes_total">{{ formatBytes(op.bytes_done || 0) }} / {{ formatBytes(op.bytes_total) }}</span>
                    <span v-else>—</span>
                  </td>
                  <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap text-sky-400">
                    {{ op.speed_bytes_sec ? `${formatBytes(op.speed_bytes_sec)}/s` : 'Uploading' }}
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="(inspectContents?.isos || []).length === 0 && activeISOUploadOps.filter((o) => (o.target_storage_id || o.storage_id) === inspectContents?.datastore.id).length === 0">
                  <td colspan="4" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No ISO images in this storage.</td>
                </tr>
                <tr v-for="iso in (inspectContents?.isos || [])" :key="iso.full_path" class="puq-table-row">
                  <td class="px-3 py-2.5 font-mono font-medium max-w-[280px] truncate" :title="iso.full_path">{{ iso.name }}</td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">{{ formatBytes(iso.size_bytes) }}</td>
                  <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap">{{ iso.created_at }}</td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <div v-if="isAdmin" class="inline-flex items-center justify-end gap-1">
                      <button
                        type="button"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openRenameISO(iso)"
                      >
                        <Edit3 class="h-3 w-3" />
                        <span>Rename</span>
                      </button>
                      <button
                        type="button"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'iso', source_storage_id: inspectContents!.datastore.id, file_path: iso.full_path, file_name: iso.name, delete_source: false })"
                      >
                        <Copy class="h-3 w-3" />
                        <span>Copy</span>
                      </button>
                      <button
                        type="button"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'iso', source_storage_id: inspectContents!.datastore.id, file_path: iso.full_path, file_name: iso.name, delete_source: true })"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Move</span>
                      </button>
                      <button
                        type="button"
                        class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 hover:bg-rose-500/10 cursor-pointer"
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
                <tr v-for="op in activeBackupOpsAll.filter((o) => !o.storage_id || o.storage_id === inspectContents?.datastore.id)" :key="op.id" class="bg-sky-500/[0.06]">
                  <td class="px-3 py-2.5 font-medium">{{ op.vm_name || '—' }}</td>
                  <td class="px-3 py-2.5 font-mono text-[11px]">
                    <div class="flex items-center gap-1.5 text-sky-300 font-semibold">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ op.target_id || op.title }}</span>
                    </div>
                    <div class="text-[10px] text-sky-400">{{ op.phase }} ({{ Math.round(op.percent || 0) }}%)</div>
                  </td>
                  <td class="px-3 py-2.5 font-mono">—</td>
                  <td class="px-3 py-2.5">—</td>
                  <td class="px-3 py-2.5 text-right">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-if="(inspectContents?.backups || []).length === 0 && activeBackupOpsAll.filter((o) => !o.storage_id || o.storage_id === inspectContents?.datastore.id).length === 0">
                  <td colspan="5" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">No backup archives in this storage.</td>
                </tr>
                <tr v-for="b in (inspectContents?.backups || [])" :key="b.file_path" class="puq-table-row">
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
                  <td class="px-3 py-2.5 font-mono text-[11px] max-w-[260px] truncate" :title="b.file_path">{{ b.file_name }}</td>
                  <td class="px-3 py-2.5 font-mono whitespace-nowrap">{{ formatBytes(b.size_bytes) }}</td>
                  <td class="px-3 py-2.5 whitespace-nowrap">{{ b.protected ? 'Yes' : 'No' }}</td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap">
                    <div class="inline-flex items-center justify-end gap-1">
                      <button
                        v-if="isAdmin && inspectContents?.datastore.type !== 'pbs'"
                        type="button"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="openMoveContentModal({ kind: 'backup', vm_uuid: b.vm_uuid, source_storage_id: inspectContents!.datastore.id, file_path: b.file_path, file_name: b.file_name })"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Move</span>
                      </button>
                      <button type="button" class="rounded border px-2 py-1 text-[11px] cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="toggleBackupProtect(b)">{{ b.protected ? 'Unprotect' : 'Protect' }}</button>
                      <button type="button" :disabled="b.protected" class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 disabled:opacity-35 cursor-pointer" @click="deleteBackupArchive(b)">Delete</button>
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
        <WindowLoaderOverlay :loading="isBusy('rename-iso')" label="Renaming ISO..." />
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
        <WindowLoaderOverlay :loading="isBusy('import-nas-iso')" label="Importing ISO..." />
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
              <option v-for="ds in backupCapableDatastores" :key="ds.id" :value="ds.id">{{ ds.name }}</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Compression</label>
            <select v-model="jobForm.compress" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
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
        <WindowLoaderOverlay :loading="isBusy('move-content')" label="Starting migration..." />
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
        <WindowLoaderOverlay :loading="isBusy('reassign-inspect')" label="Reassigning disk..." />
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
      :loading="Boolean(selectedVM && isBusy(`vm-delete-${selectedVM.config.uuid}`))"
      @cancel="deleteVMModalOpen = false"
      @confirm="executeDeleteSelectedVM"
    />

    <!-- MODAL: Relocate VM Config / Storage -->
    <div v-if="moveVMStorageModal.open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('move-vm-storage') && (moveVMStorageModal.open = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <WindowLoaderOverlay :loading="isBusy('move-vm-storage')" label="Relocating VM storage..." />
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
        <WindowLoaderOverlay :loading="isBusy(`vm-clone-${cloneVMModal.source_uuid}`)" label="Starting clone..." />
        <div :inert="isBusy(`vm-clone-${cloneVMModal.source_uuid}`)" class="space-y-3">
          <div class="font-semibold text-sm">Clone "{{ cloneVMModal.source_name }}"</div>
          <label class="block">New VM Name:
            <input v-model="cloneVMModal.name" type="text" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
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
            <button type="button" :disabled="isBusy(`vm-clone-${cloneVMModal.source_uuid}`) || !cloneVMModal.name.trim()" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitCloneVMModal">
              <PuqLoader v-if="isBusy(`vm-clone-${cloneVMModal.source_uuid}`)" variant="spinner" size="xs" />
              <span>Clone VM</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Restore Backup -->
    <div v-if="restoreBackupModal.open && restoreBackupModal.backup" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('restore-backup') && (restoreBackupModal.open = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <WindowLoaderOverlay :loading="isBusy('restore-backup')" label="Starting restore..." />
        <div :inert="isBusy('restore-backup')" class="space-y-3">
          <div class="font-semibold text-sm">Restore Backup: {{ restoreBackupModal.backup.file_name }}</div>
          <label class="block">Restore Destination:
            <select v-model="restoreBackupModal.target_vm_uuid" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="">Create new Virtual Machine</option>
              <option v-for="v in vms" :key="v.config.uuid" :value="v.config.uuid" :disabled="isVMRowLocked(v)">
                Overwrite: {{ v.config.name }} ({{ vmRowStatusLabel(v.status) }})
              </option>
            </select>
          </label>
          <label class="block">Target Storage:
            <select v-model="restoreBackupModal.storage_id" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option v-for="ds in imageCapableDatastores" :key="ds.id" :value="ds.id">
                {{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free
              </option>
            </select>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="restoreBackupModal.start_after" type="checkbox" />
            <span>Start VM after restore</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" :disabled="isBusy('restore-backup')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="restoreBackupModal.open = false">Cancel</button>
            <button type="button" :disabled="isBusy('restore-backup')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitRestoreBackupModal">
              <PuqLoader v-if="isBusy('restore-backup')" variant="spinner" size="xs" />
              <span>Restore</span>
            </button>
          </div>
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
