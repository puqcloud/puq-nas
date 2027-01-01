<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  Activity,
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Box,
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Database,
  Expand,
  ExternalLink,
  FolderOpen,
  HardDrive,
  History,
  KeyRound,
  Layers,
  LayoutList,
  Lock,
  LogOut,
  MoreHorizontal,
  Plus,
  Power,
  RefreshCw,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Table2,
  Trash2,
  Unlock,
  Wrench,
  X,
} from 'lucide-vue-next'
import PuqLoader from '../components/PuqLoader.vue'
import ActionButton from '../components/ActionButton.vue'
import StorageCreationWizard from '../components/StorageCreationWizard.vue'
import AddDriveWizard from '../components/AddDriveWizard.vue'
import ReplaceDriveWizard from '../components/ReplaceDriveWizard.vue'
import ChangeRAIDWizard from '../components/ChangeRAIDWizard.vue'
import RepairWizard from '../components/RepairWizard.vue'
import TimeGridModal from '../components/TimeGridModal.vue'
import RemoveStorageModal, { type BlockingSystemRole, type RemoveStorageTarget } from '../components/RemoveStorageModal.vue'
import BaseTaskMonitor from '../components/BaseTaskMonitor.vue'
import PoolTopologyModal from '../components/PoolTopologyModal.vue'
import { useTaskStore } from '../desktop/useTaskStore'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import DriveChassisGrid from '../components/DriveChassisGrid.vue'
import BenchmarkResultCards from '../components/BenchmarkResultCards.vue'
import { onServerEvent } from '../desktop/useEventStream'
import { formatStorageSpeed } from '../desktop/format'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import type {
  AppId,
  DiskWriteCacheStatus,
  DriveBenchmarkState,
  ExternalDriveView,
  HotSpareView,
  PoolView,
  RuntimeState,
  SMARTInfo,
  SSDCacheAdvisor,
  SSDCacheStatus,
  StorageDiskView,
  StorageLocationsOverview,
  StorageOverview,
  StorageSettings,
  SystemInfo,
  VolumeBenchmarkState,
  WipeJob,
  VolumeDedupReport,
  VolumeUsageInfo,
  VolumeView,
  CacheAdvisorReport,
  CacheAdvisorStatus,
} from '../desktop/types'

const props = defineProps<{
  state: RuntimeState
  sysInfo: SystemInfo | null
  overviewProp?: StorageOverview | null
  initialSection?: string
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  (e: 'selectSection', section: string): void
  (e: 'open-app', appId: AppId, section?: string): void
}>()

type NavSection = 'overview' | 'storage' | 'drives' | 'foreign' | 'cache' | 'hotspare'

const activeSection = ref<NavSection>('overview')
const storageTreeOpen = ref(true)
const overview = ref<StorageOverview | null>(props.overviewProp || null)
const initialLoading = ref(props.overviewProp ? false : true)
const isRefreshingOverview = ref(false)
const postMutationRefreshing = ref(false)
const loadErr = ref<string | null>(null)
const lastOverviewSuccessAt = ref<string>('')
const bgPollError = ref<string | null>(null)
let bgPollFailCount = 0
let overviewInFlight: Promise<void> | null = null
let lastOverviewSSEAt = 0
const busyAction = ref<string | null>(null)
const actionErr = ref<string | null>(null)
const actionMsg = ref<string | null>(null)
watch(actionMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Storage Manager')
    actionMsg.value = null
  }
})
const volumeActionErrors = ref<Record<string, string>>({})

// Pool / Volume / Drive UI expansion state (preserved across live polls).
const expandedPools = ref<Record<string, boolean>>({})
const expandedVols = ref<Record<string, boolean>>({})
const expandedDrives = ref<Record<string, boolean>>({})
const selectedPoolFocus = ref<string>('')
const openPoolMenu = ref<string | null>(null)
const openVolMenu = ref<string | null>(null)

// Overview filters & options.
const overviewPoolFilter = ref<string>('all')
const showChassisOverlays = ref<boolean>(true)

// Toolbar dropdowns.
const showCreateMenu = ref(false)
const showDriveActionMenu = ref(false)
const driveMediaFilter = ref<'all' | 'HDD' | 'SSD' | 'USB'>('all')
const driveViewMode = ref<'list' | 'table'>('list')
const selectedDriveName = ref<string>('')

// Create Pool Wizard modal.
const showCreatePool = ref(false)
const modalErr = ref<string | null>(null)

// Create Volume modal.
const addVolPool = ref<PoolView | null>(null)
const addVolName = ref('Volume 2')
const addVolSizeMiB = ref<number>(0)

// Add Drive / Replace Drive / Change RAID / Repair Wizards.
const addDriveWizardPool = ref<PoolView | null>(null)
const replaceDriveWizardPool = ref<PoolView | null>(null)
const changeRAIDWizardPool = ref<PoolView | null>(null)
const repairWizardPool = ref<PoolView | null>(null)
const sidebarRepairMenuPool = ref<string | null>(null)

// Pool Settings modal.
const poolSettingsModal = ref<{
  pool: PoolView
  name: string
  description: string
  stripeCacheSize: 'default' | 'smaller'
  allowDiscards: boolean
} | null>(null)

// Usage Details modal.
const usageModal = ref<{ volume: VolumeView; usage: VolumeUsageInfo } | null>(null)
const showUsageRaw = ref(false)
const showUsageSubvolumes = ref(false)
const usageSubvolFilter = ref('')

// Btrfs Data Deduplication modal.
const volumeDedupModal = ref<{ volume: VolumeView; report: VolumeDedupReport | null; loading: boolean; error: string | null } | null>(null)
let dedupPollTimer: number | null = null

function clearDedupPoll() {
  if (dedupPollTimer !== null) {
    window.clearInterval(dedupPollTimer)
    dedupPollTimer = null
  }
}

async function refreshVolumeDedupState(volId: string) {
  try {
    const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(volId)}/dedup`)
    const data = (await res.json()) as VolumeDedupReport & { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    if (volumeDedupModal.value && volumeDedupModal.value.volume.id === volId) {
      volumeDedupModal.value.report = data
      if (data.state !== 'running') {
        clearDedupPoll()
        void loadOverview(true)
      }
    }
  } catch (e) {
    if (volumeDedupModal.value && volumeDedupModal.value.volume.id === volId) {
      volumeDedupModal.value.error = e instanceof Error ? e.message : 'Failed to fetch deduplication status'
    }
  }
}

async function openVolumeDedupModal(vol: VolumeView) {
  openVolMenu.value = null
  clearDedupPoll()
  volumeDedupModal.value = { volume: vol, report: null, loading: true, error: null }
  await refreshVolumeDedupState(vol.id)
  if (volumeDedupModal.value) {
    volumeDedupModal.value.loading = false
    if (volumeDedupModal.value.report?.state === 'running') {
      dedupPollTimer = window.setInterval(() => {
        if (volumeDedupModal.value) void refreshVolumeDedupState(volumeDedupModal.value.volume.id)
      }, 1000)
    }
  }
}

function closeVolumeDedupModal() {
  clearDedupPoll()
  volumeDedupModal.value = null
}

async function startVolumeDedup() {
  const m = volumeDedupModal.value
  if (!m) return
  m.loading = true
  m.error = null
  try {
    const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(m.volume.id)}/dedup`, { method: 'POST' })
    const data = (await res.json()) as VolumeDedupReport & { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    m.report = data
    clearDedupPoll()
    dedupPollTimer = window.setInterval(() => {
      if (volumeDedupModal.value) void refreshVolumeDedupState(volumeDedupModal.value.volume.id)
    }, 1000)
    void loadOverview(true)
  } catch (e) {
    m.error = e instanceof Error ? e.message : 'Failed to start data deduplication'
  } finally {
    m.loading = false
  }
}

async function cancelVolumeDedup() {
  const m = volumeDedupModal.value
  if (!m) return
  m.loading = true
  m.error = null
  try {
    const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(m.volume.id)}/dedup/cancel`, { method: 'POST' })
    const data = (await res.json()) as VolumeDedupReport & { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    m.report = data
    await refreshVolumeDedupState(m.volume.id)
  } catch (e) {
    m.error = e instanceof Error ? e.message : 'Failed to cancel deduplication'
  } finally {
    m.loading = false
  }
}

// Volume Settings / Modify Size modal.
const volSettingsModal = ref<{
  volume: VolumeView
  name: string
  description: string
  atimeMode: 'noatime' | 'relatime' | 'strictatime'
  commitIntervalSec: 30 | 60 | 120
  lowCapThreshold: number
  currentAllocMiB: number
  maxAllocMiB: number
  targetSizeMiB: number
  useMax: boolean
} | null>(null)

// Drive activate / deactivate / initialize / USB mode confirmation modals.
const confirmDeactivateDisk = ref<StorageDiskView | null>(null)
const confirmActivateDisk = ref<StorageDiskView | null>(null)
const confirmInitDisk = ref<StorageDiskView | null>(null)
const confirmInitAll = ref(false)
const confirmUSBInternal = ref<StorageDiskView | null>(null)

// Time Grid modal for Data Scrubbing.
const showTimeGrid = ref(false)

// Remove Confirm modal (volume or pool with 3-step Enter Password).
const confirmRemove = ref<RemoveStorageTarget | null>(null)
const locationsOverview = ref<StorageLocationsOverview | null>(null)

const confirmRemoveBlockingRoles = computed<BlockingSystemRole[]>(() => {
  const target = confirmRemove.value
  const roles = locationsOverview.value?.roles || []
  if (!target || roles.length === 0) return []
  const targetVolIDs = new Set<string>()
  if (target.kind === 'volume') {
    targetVolIDs.add(target.id)
  } else {
    for (const v of poolVolumes(target.id)) {
      targetVolIDs.add(v.id)
    }
  }
  return roles
    .filter((r) => Boolean(r.volume_id) && targetVolIDs.has(r.volume_id!))
    .map((r) => ({
      role: r.role,
      label: r.label,
      subvolume: r.subvolume,
      volume_id: r.volume_id,
      volume_name: r.volume_name,
    }))
})

async function loadLocationsOverview() {
  try {
    const res = await fetch('/api/v1/storage/locations', { cache: 'no-store' })
    if (res.ok) {
      locationsOverview.value = (await res.json()) as StorageLocationsOverview
    }
  } catch {
    // Non-fatal: backend still enforces 409 Conflict on deletion.
  }
}

const isConfirmRemoveCrashed = computed(() => {
  const target = confirmRemove.value
  if (!target || !overview.value) return false
  if (target.kind === 'pool') {
    const p = overview.value.pools.find((x) => x.id === target.id)
    return p?.health_status === 'crashed' || p?.state === 'critical'
  }
  const v = overview.value.volumes.find((x) => x.id === target.id)
  if (!v) return false
  if (v.state === 'critical' || v.pool_health_status === 'crashed' || Boolean(v.read_only)) return true
  const parent = overview.value.pools.find((x) => x.id === v.pool_id)
  return parent?.health_status === 'crashed' || parent?.state === 'critical'
})

const taskStore = useTaskStore('storage')
const showTaskMonitor = ref(false)
const topologyPool = ref<PoolView | null>(null)
const activeStorageTaskCount = computed(() => taskStore.activeTasks.value.length)

function openRemoveStorageModal(target: RemoveStorageTarget) {
  confirmRemove.value = target
  void loadLocationsOverview()
}

// Schedule Data Scrubbing / Global Settings modal.
const showSettingsModal = ref<'scrub' | 'global' | null>(null)
const timeGridTarget = ref<'scrub' | 'reclamation' | 'defrag' | 'balance'>('scrub')
const openAccordions = ref<Record<string, boolean>>({
  reclamation: true,
  vault: false,
  resync: true,
  repair: true,
  maintenance: false,
})
const confirmDefragVolume = ref<VolumeView | null>(null)
const volumeOpsHistoryId = ref<string | null>(null)
const activeOpsHistoryVolume = computed(() => {
  if (!volumeOpsHistoryId.value) return null
  return (overview.value?.volumes || []).find((v) => v.id === volumeOpsHistoryId.value) || null
})
const writeCacheModal = ref<{
  disk: StorageDiskView
  loading: boolean
  saving: boolean
  error: string | null
  status: DiskWriteCacheStatus | null
  enabled: boolean
  confirmRisk: boolean
} | null>(null)

async function openWriteCacheModal(d: StorageDiskView) {
  showDriveActionMenu.value = false
  writeCacheModal.value = {
    disk: d,
    loading: true,
    saving: false,
    error: null,
    status: null,
    enabled: false,
    confirmRisk: false,
  }
  try {
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(d.name)}/write-cache`)
    const payload = (await res.json()) as DiskWriteCacheStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (writeCacheModal.value) {
      writeCacheModal.value.status = payload
      writeCacheModal.value.enabled = payload.enabled
    }
  } catch (err) {
    if (writeCacheModal.value) {
      writeCacheModal.value.error = err instanceof Error ? err.message : 'Failed to query write cache'
    }
  } finally {
    if (writeCacheModal.value) writeCacheModal.value.loading = false
  }
}

async function applyWriteCache() {
  const m = writeCacheModal.value
  if (!m || !m.status?.supported) return
  if (m.enabled && !m.confirmRisk) {
    m.error = 'Please confirm the power-loss risk acknowledgement before enabling writeback cache.'
    return
  }
  m.saving = true
  m.error = null
  try {
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(m.disk.name)}/write-cache`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled: m.enabled, confirm_risk: m.confirmRisk }),
    })
    const payload = (await res.json()) as DiskWriteCacheStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    writeCacheModal.value = null
    actionMsg.value = `Write cache ${payload.enabled ? 'enabled' : 'disabled'} on ${driveLabel(m.disk)}.`
    await loadOverview(true)
  } catch (err) {
    m.error = err instanceof Error ? err.message : 'Failed to update write cache'
  } finally {
    m.saving = false
  }
}

function openVolumeOpsHistory(vol: VolumeView) {
  volumeOpsHistoryId.value = vol.id
}
function openDedupFromHistory() {
  const vol = activeOpsHistoryVolume.value
  volumeOpsHistoryId.value = null
  if (vol) void openVolumeDedupModal(vol)
}
function openBenchmarkFromHistory() {
  const vol = activeOpsHistoryVolume.value
  volumeOpsHistoryId.value = null
  if (vol) openVolumeBenchmarkModal(vol)
}
function formatOpDuration(sec?: number): string {
  if (!sec || sec <= 0) return '< 1s'
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return m > 0 ? `${m}m ${s}s` : `${s}s`
}
const opDisplayMeta: Array<{ key: 'dedup' | 'defrag' | 'balance' | 'scrub' | 'benchmark'; label: string }> = [
  { key: 'dedup', label: 'Data Deduplication' },
  { key: 'defrag', label: 'Defragmentation' },
  { key: 'balance', label: 'Btrfs Balance' },
  { key: 'scrub', label: 'Data Scrub' },
  { key: 'benchmark', label: 'Volume Benchmark' },
]
const draftSettings = ref<StorageSettings>({
  scrub_schedule: { enabled: false, frequency: 'monthly', next_run: '', target_pools: [], use_time_grid: false },
  space_reclamation_enabled: false,
  defrag_schedule: { enabled: false, frequency: 'monthly', next_run: '', use_time_grid: false },
  balance_schedule: { enabled: false, frequency: 'monthly', next_run: '', use_time_grid: false },
  resync_mode: 'default',
  speed_limit_min_kb: 1000,
  speed_limit_max_kb: 50000,
  fast_repair_enabled: true,
  auto_repair_enabled: true,
})

// Hot Spare tab (inline creation, editing, removal and settings).
type HotSpareTab = 'general' | 'settings'
const hotSpareTab = ref<HotSpareTab>('general')
const hotSpareAddDisk = ref('')
const hotSpareAddPools = ref<string[]>([])
const hotSpareAddCaches = ref<string[]>([])
const hotSpareEditDisk = ref<string | null>(null)
const hotSpareEditPools = ref<string[]>([])
const hotSpareEditCaches = ref<string[]>([])
const hotSpareRemoveConfirm = ref<string | null>(null)
const hotSpareAutoReplacePools = ref(true)
const hotSpareAutoReplaceCaches = ref(true)
const hotSpareAutoReplaceDegraded = ref(true)
const hotSpareAllowGlobal = ref(true)

const activeHotSpareViews = computed(() => overview.value?.hot_spare_views || [])
const cacheCreateTarget = computed(() => (overview.value?.volumes || []).find((v) => !cacheForVolume(v.id)) || null)

interface TopStorageIssue {
  key: string
  tone: 'rose' | 'amber'
  title: string
  message: string
  actionLabel?: string
  targetKind: 'pool' | 'cache' | 'volume'
  targetId?: string
}

const topStorageIssues = computed<TopStorageIssue[]>(() => {
  const issues: TopStorageIssue[] = []
  const data = overview.value
  if (!data) return issues
  for (const pool of data.pools || []) {
    if (pool.health_status !== 'degraded' && pool.health_status !== 'crashed') continue
    const fullRepair = pool.state === 'repairing' && (pool.unassigned_missing_drives ?? 0) === 0
    issues.push({
      key: `pool-${pool.id}`,
      tone: fullRepair ? 'amber' : 'rose',
      title: `${pool.name}: ${pool.health_status === 'crashed' ? 'Crashed' : fullRepair ? 'Repairing' : 'Degraded'}`,
      message: pool.health_summary || 'Storage pool needs attention. Open Storage for details and repair options.',
      actionLabel: 'Open Storage',
      targetKind: 'pool',
      targetId: pool.id,
    })
  }
  for (const cache of data.ssd_caches || []) {
    const transientBusyOrSync =
      (cache.missing_slots || 0) === 0 &&
      (cache.status === 'Busy' || cache.status === 'Resyncing' || cache.status === 'Locked') &&
      cache.active_job?.operation !== 'repair'
    const bad = !transientBusyOrSync && cache.status !== 'Healthy' && cache.status !== 'Saving cached data'
    if (!bad && !cache.active_job?.busy) continue
    issues.push({
      key: `cache-${cache.id}`,
      tone: bad ? 'rose' : 'amber',
      title: `SSD Cache ${cacheGroupLabel(cache.pool_id, cache.id)}: ${cache.status}${cache.state && cache.state !== 'healthy' ? ' · ' + storageStateLabel(cache.state) : ''}`,
      message: cache.message || `${cache.missing_slots || 0} SSD slot(s) missing. Use Repair Cache or Force Remove Cache.`,
      actionLabel: 'Open SSD Cache',
      targetKind: 'cache',
    })
  }
  for (const vol of data.volumes || []) {
    if (vol.mounted && vol.pool_health_status !== 'crashed') continue
    issues.push({
      key: `vol-${vol.id}`,
      tone: 'rose',
      title: `Volume ${vol.name}: ${volumeStateLabel(vol)}`,
      message: vol.mounted
        ? 'Volume inherits a degraded storage status. See the storage/cache message above.'
        : 'Encrypted volume is not mounted. Try Unlock & Mount; if the cache is broken, repair it or use Force Remove Cache.',
      actionLabel: 'Open Volume',
      targetKind: 'volume',
      targetId: vol.id,
    })
  }
  return issues
})
const hotSpareCreateNeedsTarget = computed(
  () => !hotSpareAllowGlobal.value && hotSpareAddPools.value.length === 0 && hotSpareAddCaches.value.length === 0,
)
const hotSpareEditNeedsTarget = computed(
  () => !hotSpareAllowGlobal.value && hotSpareEditPools.value.length === 0 && hotSpareEditCaches.value.length === 0,
)

// S.M.A.R.T. Health Info modal.
const smartModal = ref<SMARTInfo | null>(null)

// Drive tools modals.
const driveToolErr = ref<string | null>(null)
const benchmarkModal = ref<{
  disk: StorageDiskView
  sizeGiB: number
  state: DriveBenchmarkState | null
  loading: boolean
  running: boolean
} | null>(null)
const volumeBenchmarkErr = ref<string | null>(null)
const volumeBenchmarkModal = ref<{
  volume: VolumeView
  sizeGiB: number
  state: VolumeBenchmarkState | null
  loading: boolean
  running: boolean
} | null>(null)
const secureEraseModal = ref<{
  disk: StorageDiskView
  mode: 'hardware' | 'software'
  method: 'zero' | 'one' | 'random' | 'dod_5220_22_m'
  verify: boolean
  password: string
  confirmText: string
  running: boolean
} | null>(null)
const wipeJobs = ref<WipeJob[]>([])
let wipePollTimer: number | null = null

async function fetchWipeJobs() {
  try {
    const res = await fetch('/api/v1/storage/wipe/jobs')
    if (!res.ok) return
    const payload = (await res.json()) as { jobs?: WipeJob[] }
    wipeJobs.value = payload.jobs || []
    const hasRunning = wipeJobs.value.some((j) => j.status === 'running')
    if (hasRunning && wipePollTimer === null) {
      wipePollTimer = window.setInterval(() => {
        void fetchWipeJobs()
      }, 1000)
    } else if (!hasRunning && wipePollTimer !== null) {
      window.clearInterval(wipePollTimer)
      wipePollTimer = null
    }
  } catch {
    // Ignore transient failure.
  }
}

async function cancelWipeJob(id: string) {
  try {
    const res = await fetch(`/api/v1/storage/wipe/jobs/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
    if (res.ok) {
      actionMsg.value = 'Cancellation requested for software disk wipe.'
      await fetchWipeJobs()
    }
  } catch {
    // Ignore transient failure.
  }
}

// SSD Cache modals.
const cacheAdvisorModal = ref<{
  volumeId: string
  windowDays: number
  loading: boolean
  analyzing: boolean
  error: string
  status: CacheAdvisorStatus | null
  report: CacheAdvisorReport | null
} | null>(null)

async function openCacheAdvisorModal(volumeId?: string) {
  const vols = overview.value?.volumes || []
  const targetId = volumeId || vols[0]?.id || ''
  if (!targetId) return
  cacheAdvisorModal.value = {
    volumeId: targetId,
    windowDays: 7,
    loading: true,
    analyzing: false,
    error: '',
    status: null,
    report: null,
  }
  await loadCacheAdvisorStatus()
}

async function loadCacheAdvisorStatus() {
  const m = cacheAdvisorModal.value
  if (!m || !m.volumeId) return
  m.loading = true
  m.error = ''
  try {
    const res = await fetch(`/api/v1/storage/cache/advisor/status?volume_id=${encodeURIComponent(m.volumeId)}`)
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload?.error || 'Failed to load advisor status')
    m.status = payload as CacheAdvisorStatus
    m.report = (payload as CacheAdvisorStatus).latest_report || null
    if ((payload as CacheAdvisorStatus).window_days) {
      m.windowDays = (payload as CacheAdvisorStatus).window_days
    }
  } catch (err: any) {
    m.error = err?.message || 'Failed to load advisor status'
  } finally {
    m.loading = false
  }
}

async function runCacheAdvisorAnalysis() {
  const m = cacheAdvisorModal.value
  if (!m || !m.volumeId) return
  m.analyzing = true
  m.error = ''
  try {
    const res = await fetch('/api/v1/storage/cache/advisor/analyze?async=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ volume_id: m.volumeId, window_days: m.windowDays }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload?.error || 'Failed to run advisor analysis')
    if (res.status === 202) {
      actionMsg.value = 'SSD Cache Advisor analysis queued in Task Queue.'
      cacheAdvisorModal.value = null
      return
    }
    m.report = payload as CacheAdvisorReport
    await loadCacheAdvisorStatus()
    m.report = payload as CacheAdvisorReport
  } catch (err: any) {
    m.error = err?.message || 'Failed to run advisor analysis'
  } finally {
    m.analyzing = false
  }
}

function exportCacheAdvisorCSV() {
  const m = cacheAdvisorModal.value
  if (!m?.volumeId) return
  window.open(`/api/v1/storage/cache/advisor/report?volume_id=${encodeURIComponent(m.volumeId)}&format=csv`, '_blank')
}

const ssdCacheModal = ref<{
  volume: VolumeView
  mode: 'readonly' | 'readwrite'
  raidType: 'raid0' | 'raid1' | 'raid5' | 'raid6' | 'raid10'
  disks: string[]
  sizeGiB: number
  advisor: SSDCacheAdvisor | null
  riskAck: boolean
  loading: boolean
} | null>(null)

const ssdCacheMaxGiB = computed(() => {
  const modal = ssdCacheModal.value
  if (!modal || modal.disks.length === 0) return 0
  const selected = freeSSDs.value.filter((d) => modal.disks.includes(d.dev_path))
  if (selected.length === 0) return 0
  const overhead = 64 * 1024 * 1024
  let minFree = Infinity
  for (const d of selected) {
    const avail = Math.max(0, (d.free_data_bytes || d.size_bytes) - overhead)
    if (avail < minFree) minFree = avail
  }
  if (!Number.isFinite(minFree) || minFree <= 0) return 0
  let stripes = selected.length
  if (modal.mode === 'readwrite') {
    if (modal.raidType === 'raid1') stripes = 1
    else if (modal.raidType === 'raid5') stripes = Math.max(1, selected.length - 1)
    else if (modal.raidType === 'raid6') stripes = Math.max(1, selected.length - 2)
    else if (modal.raidType === 'raid10') stripes = Math.max(1, Math.floor(selected.length / 2))
  }
  return Math.max(0, Math.floor((minFree * stripes) / (1024 * 1024 * 1024)))
})
const ssdCacheRemove = ref<{ cache: SSDCacheStatus; password: string; force: boolean; loading: boolean } | null>(null)
const ssdCacheRepair = ref<{ cache: SSDCacheStatus; diskDev: string; loading: boolean } | null>(null)
const ssdCacheErr = ref<string | null>(null)
const locatedDriveName = ref<string | null>(null)
let locatedDriveTimer: number | null = null
let benchmarkPollTimer: number | null = null
let volumeBenchmarkPollTimer: number | null = null

// Foreign LUKS2 unlock / adopt modal.
const foreignDevice = ref<string | null>(null)
const foreignPass = ref('')

let pollTimer: number | null = null
let unsubSSE: (() => void) | null = null
let unsubJobSSE: (() => void) | null = null

function syncSectionFromProp(sec?: string) {
  if (!sec) return
  if (sec.startsWith('pool-')) {
    const pid = sec.slice(5)
    activeSection.value = 'storage'
    expandedPools.value[pid] = true
    selectedPoolFocus.value = pid
    return
  }
  if (sec === 'overview' || sec === 'storage' || sec === 'drives' || sec === 'foreign' || sec === 'cache' || sec === 'hotspare') {
    activeSection.value = sec
  } else if (sec === 'settings') {
    activeSection.value = 'storage'
    openSettingsModal('global')
  }
}

watch(
  () => props.initialSection,
  (sec) => syncSectionFromProp(sec),
  { immediate: true },
)

watch(
  () => props.overviewProp,
  (val) => {
    if (val) applyOverviewPayload(val)
  },
)


function applyOverviewPayload(data: StorageOverview) {
  overview.value = data
  lastOverviewSuccessAt.value = data.collected_at || new Date().toISOString()
  bgPollError.value = null
  bgPollFailCount = 0
  if (data.pools.length > 0 && Object.keys(expandedPools.value).length === 0) {
    expandedPools.value[data.pools[0].id] = true
  }
  if (!selectedDriveName.value) {
    const firstNonUSB = data.disks.find((d) => !d.is_boot_usb)
    if (firstNonUSB) selectedDriveName.value = firstNonUSB.name
  }
  scheduleNextPoll()
}

function scheduleNextPoll() {
  if (pollTimer !== null) {
    window.clearTimeout(pollTimer)
    pollTimer = null
  }
  const activeVols = (overview.value?.volumes || []).some(
    (v) =>
      v.scrub_state === 'running' ||
      v.defrag_state === 'running' ||
      v.balance_state === 'running' ||
      v.dedup_state === 'running' ||
      v.expanding,
  )
  const activePools = (overview.value?.pools || []).some(
    (p) => Boolean(p.active_job?.busy) || p.health_status === 'syncing',
  )
  const activeCaches = (overview.value?.ssd_caches || []).some(
    (c) => Boolean(c.active_job?.busy) || c.status === 'Busy' || c.status === 'Resyncing',
  )
  const activeSysSync = Boolean(overview.value?.system_sync_job?.busy)
  const transientState = Boolean(
    overview.value?.initializing ||
      overview.value?.lvm_locked ||
      overview.value?.stale ||
      bgPollError.value,
  )
  if (activeVols || activePools || activeCaches || activeSysSync || transientState) {
    pollTimer = window.setTimeout(() => loadOverview(true), 3500)
  }
}

function setActiveSection(sec: NavSection) {
  activeSection.value = sec
  openPoolMenu.value = null
  openVolMenu.value = null
  showCreateMenu.value = false
  showDriveActionMenu.value = false
  if (sec === 'hotspare') {
    syncHotSpareSettings()
    ensureHotSpareAddDisk()
  }
  emit('selectSection', sec)
}

function openStorageIssue(issue: TopStorageIssue) {
  if (issue.targetKind === 'pool') {
    activeSection.value = 'storage'
    if (issue.targetId) {
      expandedPools.value[issue.targetId] = true
      selectedPoolFocus.value = issue.targetId
    }
    emit('selectSection', 'storage')
    return
  }
  if (issue.targetKind === 'cache') {
    activeSection.value = 'cache'
    emit('selectSection', 'cache')
    return
  }
  const vol = (overview.value?.volumes || []).find((v) => v.id === issue.targetId)
  if (vol) focusVolumeInTree(vol)
}

function focusPoolInTree(poolId: string) {
  activeSection.value = 'storage'
  expandedPools.value[poolId] = true
  selectedPoolFocus.value = poolId
  openPoolMenu.value = null
  openVolMenu.value = null
  emit('selectSection', 'storage')
}

function focusVolumeInTree(vol: VolumeView) {
  activeSection.value = 'storage'
  expandedPools.value[vol.pool_id] = true
  expandedVols.value[vol.id] = true
  selectedPoolFocus.value = vol.pool_id
  openPoolMenu.value = null
  openVolMenu.value = null
  emit('selectSection', 'storage')
}

function formatSize(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const kib = 1024
  const mib = kib * 1024
  const gib = mib * 1024
  const tib = gib * 1024
  if (bytes >= tib) return `${(bytes / tib).toFixed(2)} TiB`
  if (bytes >= gib) return `${(bytes / gib).toFixed(1)} GiB`
  if (bytes >= mib) return `${(bytes / mib).toFixed(bytes < 10 * mib ? 1 : 0)} MiB`
  if (bytes >= kib) return `${Math.max(1, Math.round(bytes / kib))} KiB`
  return `${bytes} B`
}

function formatRAIDLabel(raidType: string): string {
  switch (raidType) {
    case 'puq-hr1':
      return 'PUQ Hybrid RAID (PUQ-HR1) [With data protection for 1-drive fault tolerance]'
    case 'puq-hr2':
      return 'PUQ Hybrid RAID 2 (PUQ-HR2) [With data protection for 2-drive fault tolerance]'
    case 'raid1':
      return 'RAID 1 (Mirror) [1-drive fault tolerance]'
    case 'raid5':
      return 'RAID 5 (Parity Stripe) [1-drive fault tolerance]'
    case 'raid6':
      return 'RAID 6 (Dual Parity) [2-drive fault tolerance]'
    case 'raid10':
      return 'RAID 10 (Mirrored Stripe) [High IOPS + fault tolerance]'
    case 'raid0':
      return 'RAID 0 (Stripe) [No redundancy]'
    case 'basic':
      return 'Basic (Single Drive) [No redundancy]'
    case 'jbod':
      return 'JBOD (Linear Span) [No redundancy]'
    default:
      return raidType.toUpperCase()
  }
}

function formatTimestamp(iso?: string): string {
  if (!iso) return 'Never'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleString()
}

function isFlashMedia(mediaType: string): boolean {
  const mt = (mediaType || '').trim().toUpperCase()
  return mt === 'SSD' || mt === 'NVME' || mt === 'USB'
}

const eligibleFreeDrives = computed(() =>
  (overview.value?.disks || []).filter(
    (d) =>
      !d.is_boot_usb &&
      !d.read_only &&
      !d.pool_id &&
      d.usb_mode !== 'external' &&
      d.in_system_raid &&
      d.status !== 'Hot Spare' &&
      d.status !== 'SSD Cache' &&
      d.status !== 'Deactivated' &&
      d.status !== 'Not Initialized' &&
      d.status !== 'Initializing' &&
      d.free_data_bytes >= 256 * 1024 * 1024,
  ),
)

const chassisDrives = computed(() =>
  (overview.value?.disks || []).filter((d) => !d.is_boot_usb && d.usb_mode !== 'external'),
)

const filteredOverviewVolumes = computed(() => {
  const vols = overview.value?.volumes || []
  if (overviewPoolFilter.value === 'all') return vols
  return vols.filter((v) => v.pool_id === overviewPoolFilter.value)
})

function cacheSupportsHotSpare(cache: SSDCacheStatus): boolean {
  if (typeof cache.supports_hot_spare === 'boolean') return cache.supports_hot_spare
  return cache.raid_type?.toLowerCase() !== 'raid0' && cache.mode?.toLowerCase() !== 'readonly'
}

function cacheRequiredSpareBytes(cache: SSDCacheStatus): number {
  if (cache.required_spare_bytes && cache.required_spare_bytes > 0) return cache.required_spare_bytes
  if (!cache.size_bytes) return 0
  const totalMiB = Math.ceil(cache.size_bytes / (1024 * 1024))
  const count = Math.max(cache.expected_disks || 0, cache.disks?.length || 0, ssdCacheMinDisks(cache.raid_type), 1)
  let stripes = count
  const mode = (cache.mode || '').toLowerCase()
  const rt = (cache.raid_type || '').toLowerCase()
  if (mode === 'readwrite') {
    if (rt === 'raid1') stripes = 1
    else if (rt === 'raid5') stripes = Math.max(1, count - 1)
    else if (rt === 'raid6') stripes = Math.max(1, count - 2)
    else if (rt === 'raid10') stripes = Math.max(1, Math.floor(count / 2))
  }
  const perDiskDataMiB = Math.ceil((Math.ceil(totalMiB / stripes)) / 4) * 4
  return (perDiskDataMiB + 64) * 1024 * 1024
}

function requiredSpareBytesForTargets(poolIDs: string[], cacheIDs: string[]): number {
  let req = 0
  for (const id of poolIDs) {
    const p = (overview.value?.pools || []).find((x) => x.id === id)
    if (p) req = Math.max(req, p.required_spare_bytes || p.min_repair_disk_bytes || 0)
  }
  for (const id of cacheIDs) {
    const c = (overview.value?.ssd_caches || []).find((x) => x.id === id)
    if (c) req = Math.max(req, cacheRequiredSpareBytes(c))
  }
  return req
}

const hotSpareAddDrive = computed(() => eligibleFreeDrives.value.find((d) => d.dev_path === hotSpareAddDisk.value) || null)
const hotSpareAddRequiredBytes = computed(() => requiredSpareBytesForTargets(hotSpareAddPools.value, hotSpareAddCaches.value))
function spareClassMismatch(mediaType: string | undefined, busType: string | undefined, poolIDs: string[], cacheIDs: string[]): string {
  const flash = isFlashMedia(mediaType || '') || busType === 'NVMe'
  if (cacheIDs.length > 0 && !flash) return 'SSD Cache Group requires an SSD/NVMe Hot Spare.'
  for (const id of poolIDs) {
    const p = (overview.value?.pools || []).find((x) => x.id === id)
    const pd = p ? poolDrives(p)[0] : null
    if (!p || !pd) continue
    const poolFlash = isFlashMedia(pd.media_type) || pd.bus_type === 'NVMe'
    if (poolFlash !== flash) return `Drive class does not match pool ${p.name} (${poolFlash ? 'SSD/NVMe' : 'HDD'} required).`
  }
  return ''
}

const hotSpareAddClassError = computed(() => {
  const d = hotSpareAddDrive.value
  if (!d) return ''
  return spareClassMismatch(d.media_type, d.bus_type, hotSpareAddPools.value, hotSpareAddCaches.value)
})
const hotSpareAddSizeError = computed(() => {
  const d = hotSpareAddDrive.value
  return Boolean(d && hotSpareAddRequiredBytes.value > 0 && d.free_data_bytes < hotSpareAddRequiredBytes.value)
})
const hotSpareAddBlocked = computed(
  () => hotSpareCreateNeedsTarget.value || Boolean(hotSpareAddClassError.value) || hotSpareAddSizeError.value,
)

const hotSpareEditView = computed(() => activeHotSpareViews.value.find((hs) => hs.disk_dev === hotSpareEditDisk.value) || null)
const hotSpareEditRequiredBytes = computed(() => requiredSpareBytesForTargets(hotSpareEditPools.value, hotSpareEditCaches.value))
const hotSpareEditClassError = computed(() => {
  const hs = hotSpareEditView.value
  if (!hs) return ''
  return spareClassMismatch(hs.media_type, hs.bus_type, hotSpareEditPools.value, hotSpareEditCaches.value)
})
const hotSpareEditSizeError = computed(() => {
  const hs = hotSpareEditView.value
  return Boolean(hs && hotSpareEditRequiredBytes.value > 0 && hs.available_bytes < hotSpareEditRequiredBytes.value)
})
const hotSpareEditBlocked = computed(
  () => hotSpareEditNeedsTarget.value || Boolean(hotSpareEditClassError.value) || hotSpareEditSizeError.value,
)

watch(eligibleFreeDrives, (list) => {
  if (!list.some((d) => d.dev_path === hotSpareAddDisk.value)) {
    hotSpareAddDisk.value = list[0]?.dev_path || ''
  }
})

const filteredDrives = computed(() => {
  const list = (overview.value?.disks || []).filter((d) => !d.is_boot_usb)
  if (driveMediaFilter.value === 'all') return list
  if (driveMediaFilter.value === 'SSD') return list.filter((d) => isFlashMedia(d.media_type))
  if (driveMediaFilter.value === 'USB') return list.filter((d) => d.bus_type === 'USB')
  return list.filter((d) => d.media_type === driveMediaFilter.value)
})

const selectedDriveObj = computed(() =>
  (overview.value?.disks || []).find((d) => d.name === selectedDriveName.value) || null,
)

function poolVolumes(poolId: string): VolumeView[] {
  return (overview.value?.volumes || []).filter((v) => v.pool_id === poolId)
}

function poolAllocatedBytes(pool: PoolView): number {
  if (pool.vg_total_bytes <= pool.vg_free_bytes) return 0
  return pool.vg_total_bytes - pool.vg_free_bytes
}

function poolDrives(pool: PoolView): StorageDiskView[] {
  const set = new Set(pool.disks ?? [])
  return (overview.value?.disks || []).filter((d) => set.has(d.dev_path))
}

function poolNameByID(poolID: string): string {
  return (overview.value?.pools || []).find((p) => p.id === poolID)?.name || 'Pool'
}

function storageStateLabel(state: string): string {
  switch (state) {
    case 'scrubbing':
      return 'Scrubbing'
    case 'defragmenting':
      return 'Defragmenting'
    case 'expanding':
      return 'Expanding'
    case 'repairing':
      return 'Repairing'
    case 'replacing':
      return 'Replacing'
    case 'resyncing':
      return 'Resyncing'
    case 'syncing':
      return 'Syncing'
    case 'reshaping':
      return 'Reshaping'
    case 'synchronizing':
      return 'Synchronizing'
    case 'creating':
      return 'Creating'
    case 'removing':
      return 'Removing'
    case 'degraded':
      return 'Degraded'
    case 'warning':
      return 'System Swap Degraded'
    case 'critical':
      return 'Crashed'
    default:
      return 'Healthy'
  }
}

function isPoolFullyRepairing(pool: PoolView): boolean {
  return pool.health_status === 'degraded' && Boolean(pool.active_job?.busy) && (pool.unassigned_missing_drives ?? 0) === 0
}

function poolStateLabel(pool: PoolView): string {
  return storageStateLabel(pool.state)
}

function volumeStateLabel(vol: VolumeView): string {
  if (vol.pool_health_status === 'crashed' || vol.state === 'critical') return 'Critical'
  if (!vol.mounted) return 'Locked'
  switch (vol.state) {
    case 'scrubbing':
      return 'Scrubbing'
    case 'defragmenting':
      return 'Defragmenting'
    case 'expanding':
      return 'Expanding'
    case 'repairing':
      return 'Repairing'
    case 'replacing':
      return 'Replacing'
    case 'resyncing':
      return 'Resyncing'
    case 'synchronizing':
      return 'Synchronizing'
    case 'locked':
      return 'Locked'
    default:
      return vol.mounted ? 'Healthy' : 'Locked'
  }
}

async function loadOverview(silent = false) {
  if (overviewInFlight) {
    return overviewInFlight
  }
  if (!silent) {
    initialLoading.value = true
    loadErr.value = null
    isRefreshingOverview.value = true
  }
  overviewInFlight = (async () => {
    try {
      const res = await fetchWithTimeout('/api/v1/storage/overview', { cache: 'no-store' }, 8000)
      if (!res.ok) throw new Error(`Storage overview HTTP ${res.status}`)
      const data = (await res.json()) as StorageOverview
      loadErr.value = null
      applyOverviewPayload(data)
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Failed to load storage overview'
      if (!silent || overview.value === null) {
        loadErr.value = msg
        actionErr.value = msg
      } else {
        bgPollFailCount++
        bgPollError.value = msg
        const delay = Math.min(15000, 3500 * Math.max(1, bgPollFailCount))
        if (pollTimer !== null) window.clearTimeout(pollTimer)
        pollTimer = window.setTimeout(() => void loadOverview(true), delay)
      }
    } finally {
      if (!silent) initialLoading.value = false
      isRefreshingOverview.value = false
      overviewInFlight = null
    }
  })()
  return overviewInFlight
}

async function runMutation<T>(actionKey: string, fn: () => Promise<T>, successMsg?: string): Promise<T | null> {
  busyAction.value = actionKey
  actionErr.value = null
  if (successMsg) actionMsg.value = null
  try {
    const result = await fn()
    if (successMsg) actionMsg.value = successMsg
    await loadOverview(true)
    emit('refresh')
    return result
  } catch (err) {
    actionErr.value = err instanceof Error ? err.message : 'Operation failed'
    return null
  } finally {
    busyAction.value = null
  }
}

function openCreatePoolModal() {
  showCreateMenu.value = false
  actionErr.value = null
  showCreatePool.value = true
}

async function onWizardCreated(message: string) {
  showCreatePool.value = false
  actionMsg.value = message
  activeSection.value = 'storage'
  postMutationRefreshing.value = true
  try {
    await loadOverview(true)
    for (const p of overview.value?.pools || []) {
      if (expandedPools.value[p.id] === undefined) {
        expandedPools.value[p.id] = true
      }
    }
  } finally {
    postMutationRefreshing.value = false
  }
  emit('refresh')
}

async function onRemoveCompleted(message: string) {
  confirmRemove.value = null
  actionMsg.value = message
  postMutationRefreshing.value = true
  try {
    await loadOverview(true)
  } finally {
    postMutationRefreshing.value = false
  }
  emit('refresh')
}

function openCreateVolumeModal(targetPool?: PoolView) {
  showCreateMenu.value = false
  openPoolMenu.value = null
  modalErr.value = null
  const pool = targetPool || (overview.value?.pools || []).find((p) => p.vg_free_bytes > 400 * 1024 * 1024) || overview.value?.pools[0]
  if (!pool) {
    actionErr.value = 'Create a Storage Pool before adding a Volume.'
    return
  }
  addVolPool.value = pool
  addVolName.value = `Volume ${(overview.value?.volumes.length ?? 0) + 1}`
  addVolSizeMiB.value = Math.max(0, Math.floor((pool.vg_free_bytes > 128 * 1024 * 1024 ? pool.vg_free_bytes - 128 * 1024 * 1024 : 0) / (1024 * 1024)))
}

async function runModalMutation<T>(actionKey: string, fn: () => Promise<T>, successMsg?: string): Promise<T | null> {
  busyAction.value = actionKey
  modalErr.value = null
  if (successMsg) actionMsg.value = null
  try {
    const result = await fn()
    if (successMsg) actionMsg.value = successMsg
    await loadOverview(true)
    emit('refresh')
    return result
  } catch (err) {
    modalErr.value = err instanceof Error ? err.message : 'Operation failed'
    return null
  } finally {
    busyAction.value = null
  }
}

async function submitCreateVolume() {
  if (!addVolPool.value) return
  const targetPoolID = addVolPool.value.id
  await runModalMutation(
    'create-vol',
    async () => {
      const res = await fetch('/api/v1/storage/volumes?async=1', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          pool_id: targetPoolID,
          name: addVolName.value,
          size_mib: Number(addVolSizeMiB.value) || 0,
          use_max: Number(addVolSizeMiB.value) <= 0,
        }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      addVolPool.value = null
      expandedPools.value[targetPoolID] = true
    },
    `Encrypted Btrfs volume "${addVolName.value}" created.`,
  )
}

async function expandPoolCapacity(pool: PoolView) {
  openPoolMenu.value = null
  void runMutation(
    `expand-pool-${pool.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/pools/${encodeURIComponent(pool.id)}/expand?async=1`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ auto_expand_volume: poolVolumes(pool.id).length === 1 }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Capacity expansion started on ${pool.name}.`,
  )
}

async function triggerPoolScrub(pool: PoolView) {
  openPoolMenu.value = null
  await runMutation(
    `scrub-pool-${pool.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/pools/${pool.id}/scrub`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `2-phase Data Scrubbing started for ${pool.name}.`,
  )
}

async function triggerVolumeScrub(vol: VolumeView) {
  openVolMenu.value = null
  await runMutation(
    `scrub-vol-${vol.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/volumes/${vol.id}/scrub`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `2-phase Data Scrubbing started on ${vol.name}.`,
  )
}

async function triggerVolumeDefrag(vol: VolumeView) {
  openVolMenu.value = null
  await runMutation(
    `defrag-vol-${vol.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/volumes/${vol.id}/defrag`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Btrfs File System Defragmentation started on ${vol.name}.`,
  )
}

async function openUsageDetails(vol: VolumeView) {
  openVolMenu.value = null
  showUsageRaw.value = false
  await runMutation(`usage-${vol.id}`, async () => {
    const res = await fetch(`/api/v1/storage/volumes/${vol.id}/usage`)
    const payload = (await res.json()) as VolumeUsageInfo & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    usageModal.value = { volume: vol, usage: payload }
  })
}

const usageDonut = computed(() => {
  if (!usageModal.value) return null
  const u = usageModal.value.usage
  const devTotal = Math.max(1, u.device_size_bytes || usageModal.value.volume.total_bytes || 1)
  const dataUsed = u.data_used_bytes || 0
  const metaSys = (u.metadata_used_bytes || 0) + (u.system_used_bytes || 0)
  const usedTot = Math.min(devTotal, dataUsed + metaSys)
  const freeEst = Math.max(0, devTotal - usedTot)
  const pct = Math.min(100, Math.round((usedTot * 100) / devTotal))
  const circ = 2 * Math.PI * 44
  const dataArc = (Math.min(devTotal, dataUsed) / devTotal) * circ
  const metaArc = (Math.min(devTotal - Math.min(devTotal, dataUsed), metaSys) / devTotal) * circ
  return {
    pct,
    circ,
    dataUsed,
    metaSys,
    freeEst,
    dataDash: `${dataArc.toFixed(2)} ${(circ - dataArc).toFixed(2)}`,
    metaDash: `${metaArc.toFixed(2)} ${(circ - metaArc).toFixed(2)}`,
    metaOffset: `${(-dataArc).toFixed(2)}`,
  }
})

function openPoolSettings(pool: PoolView) {
  openPoolMenu.value = null
  modalErr.value = null
  poolSettingsModal.value = {
    pool,
    name: pool.name,
    description: pool.description || '',
    stripeCacheSize: pool.stripe_cache_size === 'smaller' ? 'smaller' : 'default',
    allowDiscards: Boolean(pool.allow_discards),
  }
}

async function submitPoolSettings() {
  if (!poolSettingsModal.value) return
  const m = poolSettingsModal.value
  await runModalMutation(
    `save-pool-${m.pool.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/pools/${m.pool.id}/settings?async=1`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: m.name,
          description: m.description,
          stripe_cache_size: m.stripeCacheSize,
          allow_discards: m.allowDiscards,
        }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      poolSettingsModal.value = null
    },
    `Pool "${m.name}" settings saved.`,
  )
}

function openVolumeSettings(vol: VolumeView) {
  openVolMenu.value = null
  modalErr.value = null
  const atime = vol.atime_mode === 'relatime' || vol.atime_mode === 'strictatime' ? vol.atime_mode : 'noatime'
  const commitSec = vol.commit_interval_sec === 60 || vol.commit_interval_sec === 120 ? vol.commit_interval_sec : 30
  const currentAllocMiB = Math.max(0, Math.round((vol.total_bytes || vol.size_bytes) / (1024 * 1024)))
  const freeMiB = maxExpandableMiBForVol(vol)
  const maxAllocMiB = currentAllocMiB + freeMiB
  volSettingsModal.value = {
    volume: vol,
    name: vol.name,
    description: vol.description || '',
    atimeMode: atime,
    commitIntervalSec: commitSec,
    lowCapThreshold: typeof vol.low_capacity_threshold_pct === 'number' ? vol.low_capacity_threshold_pct : 20,
    currentAllocMiB,
    maxAllocMiB,
    targetSizeMiB: currentAllocMiB,
    useMax: false,
  }
}

function maxExpandableMiBForVol(vol: VolumeView): number {
  const pool = (overview.value?.pools || []).find((p) => p.id === vol.pool_id)
  if (!pool) return 0
  const reserve = 128 * 1024 * 1024
  if (pool.vg_free_bytes <= reserve) return 0
  return Math.floor((pool.vg_free_bytes - reserve) / (1024 * 1024))
}

async function submitVolumeSettings() {
  if (!volSettingsModal.value) return
  const m = volSettingsModal.value
  const deltaMiB = Math.max(0, Math.round(Number(m.targetSizeMiB) || m.currentAllocMiB) - m.currentAllocMiB)
  const freeMiB = Math.max(0, m.maxAllocMiB - m.currentAllocMiB)
  const useMax = Boolean(m.useMax || (freeMiB > 0 && Number(m.targetSizeMiB) >= m.maxAllocMiB))
  await runModalMutation(
    `save-vol-${m.volume.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/volumes/${m.volume.id}?async=1`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: m.name,
          description: m.description,
          atime_mode: m.atimeMode,
          commit_interval_sec: m.commitIntervalSec,
          low_capacity_threshold_pct: Number(m.lowCapThreshold) || 0,
          add_mib: useMax ? 0 : deltaMiB,
          use_max: useMax,
        }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      volSettingsModal.value = null
    },
    deltaMiB > 0 || useMax ? 'Volume settings updated & online expansion applied.' : 'Volume settings updated.',
  )
}

async function mountVolume(vol: VolumeView) {
  busyAction.value = `mount-${vol.id}`
  actionErr.value = null
  volumeActionErrors.value[vol.id] = ''
  try {
    const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(vol.id)}/mount?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    actionMsg.value = `${vol.name} unlocked and mounted.`
    await loadOverview(true)
    emit('refresh')
  } catch (err) {
    const msg = err instanceof Error ? err.message : 'Failed to unlock and mount volume'
    volumeActionErrors.value[vol.id] = msg
    actionErr.value = msg
  } finally {
    busyAction.value = null
  }
}

async function expandVolumeMax(vol: VolumeView) {
  openVolMenu.value = null
  await runMutation(
    `expand-${vol.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/volumes/${vol.id}/expand?async=1`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ use_max: true }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Volume "${vol.name}" expanded online cleanly (128 MiB DRBD reserve preserved).`,
  )
}

function openAddDriveModal(pool: PoolView) {
  openPoolMenu.value = null
  actionErr.value = null
  addDriveWizardPool.value = pool
}

function openReplaceDriveModal(pool: PoolView) {
  openPoolMenu.value = null
  actionErr.value = null
  replaceDriveWizardPool.value = pool
}

function openChangeRAIDModal(pool: PoolView) {
  openPoolMenu.value = null
  actionErr.value = null
  changeRAIDWizardPool.value = pool
}

function openRepairModal(pool: PoolView) {
  openPoolMenu.value = null
  actionErr.value = null
  repairWizardPool.value = pool
}

function onPoolWizardDone(message: string) {
  addDriveWizardPool.value = null
  replaceDriveWizardPool.value = null
  changeRAIDWizardPool.value = null
  repairWizardPool.value = null
  actionMsg.value = message
  void loadOverview(true)
  emit('refresh')
}

function moveScrubPool(idx: number, delta: number) {
  const arr = [...(draftSettings.value.scrub_schedule.target_pools || [])]
  const next = idx + delta
  if (next < 0 || next >= arr.length) return
  const tmp = arr[idx]
  arr[idx] = arr[next]
  arr[next] = tmp
  draftSettings.value.scrub_schedule.target_pools = arr
}

const activeTimeGrid = computed(() => {
  switch (timeGridTarget.value) {
    case 'reclamation':
      return draftSettings.value.space_reclamation_time_grid
    case 'defrag':
      return draftSettings.value.defrag_schedule?.time_grid
    case 'balance':
      return draftSettings.value.balance_schedule?.time_grid
    default:
      return draftSettings.value.scrub_schedule.time_grid
  }
})

function openTimeGridFor(target: 'scrub' | 'reclamation' | 'defrag' | 'balance') {
  timeGridTarget.value = target
  showTimeGrid.value = true
}

function onApplyTimeGrid(grid: boolean[][]) {
  switch (timeGridTarget.value) {
    case 'reclamation':
      draftSettings.value.space_reclamation_time_grid = grid
      break
    case 'defrag':
      if (!draftSettings.value.defrag_schedule) {
        draftSettings.value.defrag_schedule = { enabled: false, frequency: 'monthly', next_run: '' }
      }
      draftSettings.value.defrag_schedule.time_grid = grid
      break
    case 'balance':
      if (!draftSettings.value.balance_schedule) {
        draftSettings.value.balance_schedule = { enabled: false, frequency: 'monthly', next_run: '' }
      }
      draftSettings.value.balance_schedule.time_grid = grid
      break
    default:
      draftSettings.value.scrub_schedule.time_grid = grid
      break
  }
  showTimeGrid.value = false
}

async function runDefragVolume(vol: VolumeView) {
  confirmDefragVolume.value = null
  await runModalMutation(
    `defrag-vol-${vol.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(vol.id)}/defrag`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Defragmentation started on ${vol.name}.`,
  )
}

async function runBalanceVolume(vol: VolumeView) {
  await runModalMutation(
    `balance-vol-${vol.id}`,
    async () => {
      const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(vol.id)}/balance`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Btrfs balance started on ${vol.name}.`,
  )
}

async function executeDeactivateDisk() {
  const d = confirmDeactivateDisk.value
  if (!d) return
  await runModalMutation(
    `deact-${d.name}`,
    async () => {
      const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(d.name)}/deactivate?async=1`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      confirmDeactivateDisk.value = null
    },
    `${driveLabel(d)} deactivated cleanly.`,
  )
}

async function executeActivateDisk() {
  const d = confirmActivateDisk.value
  if (!d) return
  await runModalMutation(
    `act-${d.name}`,
    async () => {
      const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(d.name)}/activate?async=1`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      confirmActivateDisk.value = null
    },
    `${driveLabel(d)} activated cleanly.`,
  )
}

async function setUSBMode(d: StorageDiskView, mode: 'external' | 'internal') {
  showDriveActionMenu.value = false
  if (mode === 'internal') {
    await runModalMutation(
      `usb-mode-${d.name}`,
      async () => {
        const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(d.name)}/usb-mode?async=1`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mode }),
        })
        const payload = (await res.json()) as { error?: string }
        if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
        confirmUSBInternal.value = null
      },
      `${driveLabel(d)} converted to Internal Storage mode.`,
    )
    return
  }
  await runMutation(
    `usb-mode-${d.name}`,
    async () => {
      const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(d.name)}/usb-mode?async=1`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `${driveLabel(d)} returned to External Device mode.`,
  )
}

async function mountExternalDrive(ext: ExternalDriveView) {
  await runMutation(
    `ext-mnt-${ext.name}`,
    async () => {
      const res = await fetch(`/api/v1/storage/external/${encodeURIComponent(ext.name)}/mount?async=1`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Mounted removable USB device ${ext.dev_path}.`,
  )
}

async function ejectExternalDrive(ext: ExternalDriveView) {
  await runMutation(
    `ext-eject-${ext.name}`,
    async () => {
      const res = await fetch(`/api/v1/storage/external/${encodeURIComponent(ext.name)}/eject?async=1`, { method: 'POST' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Safely unmounted / ejected USB device ${ext.dev_path}.`,
  )
}

function openSettingsModal(tab: 'scrub' | 'global') {
  modalErr.value = null
  if (overview.value?.settings) {
    const parsed = JSON.parse(JSON.stringify(overview.value.settings)) as StorageSettings
    if (!parsed.defrag_schedule) {
      parsed.defrag_schedule = { enabled: false, frequency: 'monthly', next_run: '', use_time_grid: false }
    }
    if (!parsed.balance_schedule) {
      parsed.balance_schedule = { enabled: false, frequency: 'monthly', next_run: '', use_time_grid: false }
    }
    if (parsed.fast_repair_enabled === undefined) parsed.fast_repair_enabled = true
    if (parsed.auto_repair_enabled === undefined) parsed.auto_repair_enabled = true
    draftSettings.value = parsed
  }
  showSettingsModal.value = tab
}

async function saveStorageSettings() {
  await runModalMutation(
    'save-settings',
    async () => {
      const res = await fetch('/api/v1/storage/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(draftSettings.value),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      showSettingsModal.value = null
    },
    'Storage settings & scrub schedule saved.',
  )
}

function hotSpareView(diskDev: string): HotSpareView | null {
  return (overview.value?.hot_spare_views || []).find((hs) => hs.disk_dev === diskDev) || null
}

function syncHotSpareSettings() {
  const s = overview.value?.settings
  hotSpareAutoReplacePools.value = s?.hot_spare_auto_replace_pools !== false
  hotSpareAutoReplaceCaches.value = s?.hot_spare_auto_replace_caches !== false
  hotSpareAutoReplaceDegraded.value = s?.hot_spare_auto_replace_degraded !== false
  hotSpareAllowGlobal.value = s?.hot_spare_allow_global !== false
}

function ensureHotSpareAddDisk() {
  const list = eligibleFreeDrives.value
  if (!hotSpareAddDisk.value || !list.some((d) => d.dev_path === hotSpareAddDisk.value)) {
    hotSpareAddDisk.value = list[0]?.dev_path || ''
  }
}

function openHotSparePage(preselectDev?: string) {
  showDriveActionMenu.value = false
  actionErr.value = null
  activeSection.value = 'hotspare'
  hotSpareTab.value = 'general'
  syncHotSpareSettings()
  if (preselectDev) hotSpareAddDisk.value = preselectDev
  ensureHotSpareAddDisk()
  emit('selectSection', 'hotspare')
}

async function refreshHotSpareTab() {
  await loadOverview(true)
  syncHotSpareSettings()
  ensureHotSpareAddDisk()
}

function setHotSpareTab(tab: HotSpareTab) {
  hotSpareTab.value = tab
  if (tab === 'settings') syncHotSpareSettings()
  if (tab === 'general') ensureHotSpareAddDisk()
}

function toggleHotSpareAddPool(id: string) {
  if (hotSpareAddPools.value.includes(id)) hotSpareAddPools.value = hotSpareAddPools.value.filter((x) => x !== id)
  else hotSpareAddPools.value.push(id)
}

function toggleHotSpareAddCache(id: string) {
  if (hotSpareAddCaches.value.includes(id)) hotSpareAddCaches.value = hotSpareAddCaches.value.filter((x) => x !== id)
  else hotSpareAddCaches.value.push(id)
}

function toggleHotSpareEditPool(id: string) {
  if (hotSpareEditPools.value.includes(id)) hotSpareEditPools.value = hotSpareEditPools.value.filter((x) => x !== id)
  else hotSpareEditPools.value.push(id)
}

function toggleHotSpareEditCache(id: string) {
  if (hotSpareEditCaches.value.includes(id)) hotSpareEditCaches.value = hotSpareEditCaches.value.filter((x) => x !== id)
  else hotSpareEditCaches.value.push(id)
}

function startEditHotSpare(hs: HotSpareView) {
  hotSpareEditDisk.value = hs.disk_dev
  hotSpareEditPools.value = [...(hs.pool_ids || [])]
  hotSpareEditCaches.value = [...(hs.cache_ids || [])]
  hotSpareRemoveConfirm.value = null
}

function cancelEditHotSpare() {
  hotSpareEditDisk.value = null
  hotSpareEditPools.value = []
  hotSpareEditCaches.value = []
}

async function createHotSpare() {
  const diskDev = hotSpareAddDisk.value
  if (!diskDev) return
  if (hotSpareAddBlocked.value) {
    actionErr.value = hotSpareAddClassError.value
      ? hotSpareAddClassError.value
      : hotSpareAddSizeError.value
        ? `Selected drive is too small; requires at least ${formatSize(hotSpareAddRequiredBytes.value)}.`
        : 'Global Hot Spare is disabled in Settings. Select at least one pool or SSD cache group.'
    return
  }
  await runMutation(
    'hotspare-create',
    async () => {
      const res = await fetch('/api/v1/storage/hot-spares?async=1', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          disk_dev: diskDev,
          pool_ids: [...hotSpareAddPools.value],
          cache_ids: [...hotSpareAddCaches.value],
        }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      hotSpareAddPools.value = []
      hotSpareAddCaches.value = []
    },
    `Hot spare created: ${diskDev}.`,
  )
  ensureHotSpareAddDisk()
}

async function saveHotSpareEdit() {
  const diskDev = hotSpareEditDisk.value
  if (!diskDev) return
  if (hotSpareEditBlocked.value) {
    actionErr.value = hotSpareEditClassError.value
      ? hotSpareEditClassError.value
      : hotSpareEditSizeError.value
        ? `Hot Spare is too small; requires at least ${formatSize(hotSpareEditRequiredBytes.value)}.`
        : 'Global Hot Spare is disabled in Settings. Select at least one target.'
    return
  }
  const name = diskDev.split('/').pop() || diskDev
  await runMutation(
    'hotspare-update',
    async () => {
      const res = await fetch(`/api/v1/storage/hot-spares/${encodeURIComponent(name)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          pool_ids: [...hotSpareEditPools.value],
          cache_ids: [...hotSpareEditCaches.value],
        }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      cancelEditHotSpare()
    },
    `Hot Spare targets updated for ${diskDev}.`,
  )
}

async function removeHotSpare(diskDev: string) {
  const name = diskDev.split('/').pop() || diskDev
  await runMutation(
    'hotspare-remove',
    async () => {
      const res = await fetch(`/api/v1/storage/hot-spares/${encodeURIComponent(name)}?async=1`, { method: 'DELETE' })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      if (hotSpareEditDisk.value === diskDev) cancelEditHotSpare()
      hotSpareRemoveConfirm.value = null
    },
    `Released Hot Spare ${diskDev}.`,
  )
  ensureHotSpareAddDisk()
}

async function saveHotSpareSettings() {
  const current = overview.value?.settings
  if (!current) return
  const next = JSON.parse(JSON.stringify(current)) as StorageSettings
  next.hot_spare_auto_replace_pools = hotSpareAutoReplacePools.value
  next.hot_spare_auto_replace_caches = hotSpareAutoReplaceCaches.value
  next.hot_spare_auto_replace_degraded = hotSpareAutoReplaceDegraded.value
  next.hot_spare_allow_global = hotSpareAllowGlobal.value
  const updated = await runMutation(
    'hotspare-settings',
    async () => {
      const res = await fetch('/api/v1/storage/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(next),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      return true
    },
    'Hot Spare settings saved.',
  )
  if (updated) syncHotSpareSettings()
}

function resetHotSpareSettings() {
  syncHotSpareSettings()
}

async function inspectSMART(diskName: string) {
  showDriveActionMenu.value = false
  await runMutation(`smart-${diskName}`, async () => {
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(diskName)}/smart`)
    const payload = (await res.json()) as SMARTInfo & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    smartModal.value = payload
  })
}

function isFreeDriveForTools(d: StorageDiskView): boolean {
  return (
    !d.is_boot_usb &&
    !d.read_only &&
    !d.pool_id &&
    d.status !== 'Hot Spare' &&
    d.status !== 'SSD Cache' &&
    d.status !== 'Deactivated' &&
    d.usb_mode !== 'external'
  )
}

function cacheForVolume(volumeID: string): SSDCacheStatus | null {
  return (overview.value?.ssd_caches || []).find((c) => c.volume_id === volumeID) || null
}

function cachesForPool(poolID: string): SSDCacheStatus[] {
  return (overview.value?.ssd_caches || []).filter((c) => c.pool_id === poolID)
}

function cacheGroupLabel(poolID: string, cacheID: string): string {
  const list = cachesForPool(poolID)
  const idx = list.findIndex((c) => c.id === cacheID)
  const volumeName = (overview.value?.volumes || []).find((v) => v.id === list[idx]?.volume_id)?.name
  return `SSD Cache Group ${idx + 1}${volumeName ? ` — ${volumeName}` : ''}`
}

function diskByPath(devPath: string): StorageDiskView | null {
  return (overview.value?.disks || []).find((d) => d.dev_path === devPath) || null
}

function driveLabel(d: Pick<StorageDiskView, 'bay_number' | 'name' | 'dev_path' | 'is_boot_usb'>): string {
  if (d.is_boot_usb) return 'Boot USB'
  const name = d.name || (d.dev_path ? d.dev_path.split('/').pop() || d.dev_path : '')
  return d.bay_number ? `Drive ${d.bay_number} (${name})` : name
}

function driveLabelForDev(devPath: string, fallbackName?: string): string {
  const d = diskByPath(devPath)
  if (d) return driveLabel(d)
  const name = fallbackName || devPath.split('/').pop() || devPath
  return name
}

function poolDisconnectedSlots(pool: PoolView): string[] {
  const missing = pool.unassigned_missing_drives ?? pool.missing_drive_slots ?? 0
  if (missing <= 0) return []
  return (pool.disconnected_disks || []).slice(0, missing)
}

function extraMissingSlots(pool: PoolView): number {
  const missing = pool.unassigned_missing_drives ?? pool.missing_drive_slots ?? 0
  if (missing <= 0) return 0
  return Math.max(0, missing - poolDisconnectedSlots(pool).length)
}

function isPoolDriveRebuilding(pool: PoolView, devPath: string): boolean {
  return Boolean((pool.rebuilding_drives || []).includes(devPath))
}

function missingDriveLabel(devPath: string): string {
  return `Missing drive (${devPath.split('/').pop() || devPath})`
}

function cacheModeLabel(mode: string): string {
  return mode === 'readwrite' ? 'Read-write cache' : 'Read-only cache'
}

function sparesForPool(poolID: string): HotSpareView[] {
  const allowGlobal = overview.value?.settings?.hot_spare_allow_global !== false
  return (overview.value?.hot_spare_views || []).filter((hs) => {
    const pools = hs.pool_ids || []
    const caches = hs.cache_ids || []
    return pools.includes(poolID) || (allowGlobal && pools.length === 0 && caches.length === 0)
  })
}

function sparesForCache(cacheID: string): HotSpareView[] {
  const allowGlobal = overview.value?.settings?.hot_spare_allow_global !== false
  return (overview.value?.hot_spare_views || []).filter((hs) => {
    const pools = hs.pool_ids || []
    const caches = hs.cache_ids || []
    return caches.includes(cacheID) || (allowGlobal && pools.length === 0 && caches.length === 0)
  })
}

function compatibleSparesForPool(pool: PoolView): HotSpareView[] {
  const firstPoolDrive = poolDrives(pool)[0]
  const poolFlash = firstPoolDrive ? isFlashMedia(firstPoolDrive.media_type) || firstPoolDrive.bus_type === 'NVMe' : false
  const required = pool.required_spare_bytes || pool.min_repair_disk_bytes || 0
  return sparesForPool(pool.id).filter((hs) => {
    if (hs.status !== 'Healthy') return false
    const spareFlash = isFlashMedia(hs.media_type || '') || hs.bus_type === 'NVMe'
    if (firstPoolDrive && spareFlash !== poolFlash) return false
    return (hs.available_bytes || 0) >= required
  })
}

function compatibleSparesForCache(cache: SSDCacheStatus): HotSpareView[] {
  if (!cacheSupportsHotSpare(cache)) return []
  const required = cacheRequiredSpareBytes(cache)
  return sparesForCache(cache.id).filter((hs) => {
    if (hs.status !== 'Healthy') return false
    if (!(isFlashMedia(hs.media_type || '') || hs.bus_type === 'NVMe')) return false
    return (hs.available_bytes || 0) >= required
  })
}

function cacheComposition(cache: SSDCacheStatus): string {
  const chunk = cache.chunk_size_bytes || 64 * 1024
  const used = (cache.used_blocks || 0) * chunk
  const total = (cache.total_blocks || 0) * chunk
  return `${formatSize(used)} / ${formatSize(total)}`
}

const freeSSDs = computed(() =>
  (overview.value?.disks || []).filter((d) =>
    !d.is_boot_usb &&
    !d.read_only &&
    !d.pool_id &&
    d.in_system_raid &&
    d.status !== 'Hot Spare' &&
    d.status !== 'SSD Cache' &&
    d.status !== 'Deactivated' &&
    d.status !== 'Conflict' &&
    d.usb_mode !== 'external' &&
    (d.media_type?.toUpperCase().includes('SSD') || d.bus_type === 'NVMe'),
  ),
)

function focusCacheVolume(cache: SSDCacheStatus) {
  const vol = (overview.value?.volumes || []).find((v) => v.id === cache.volume_id)
  if (vol) focusVolumeInTree(vol)
}

function openSSDCacheModal(vol: VolumeView) {
  ssdCacheErr.value = null
  ssdCacheModal.value = {
    volume: vol,
    mode: 'readonly',
    raidType: 'raid0',
    disks: freeSSDs.value.length > 0 ? [freeSSDs.value[0].dev_path] : [],
    sizeGiB: 5,
    advisor: null,
    riskAck: false,
    loading: false,
  }
}

function setSSDCacheMode(mode: 'readonly' | 'readwrite') {
  const m = ssdCacheModal.value
  if (!m) return
  m.mode = mode
  m.raidType = mode === 'readonly' ? 'raid0' : 'raid1'
  m.riskAck = false
}

function ssdCacheMinDisks(raidType: string): number {
  switch (raidType) {
    case 'raid1': return 2
    case 'raid5': return 3
    case 'raid6': return 4
    case 'raid10': return 4
    default: return 1
  }
}

function toggleSSDCacheDisk(devPath: string) {
  const m = ssdCacheModal.value
  if (!m) return
  if (m.disks.includes(devPath)) m.disks = m.disks.filter((d) => d !== devPath)
  else m.disks.push(devPath)
}

async function runSSDCacheAdvisor() {
  const m = ssdCacheModal.value
  if (!m) return
  ssdCacheErr.value = null
  try {
    const res = await fetch('/api/v1/storage/cache/advisor', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ volume_id: m.volume.id }),
    })
    const payload = (await res.json()) as SSDCacheAdvisor & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    m.advisor = payload
    if (payload.recommended_bytes > 0) m.sizeGiB = Math.max(1, Math.ceil(payload.recommended_bytes / (1024 * 1024 * 1024)))
  } catch (err) {
    ssdCacheErr.value = err instanceof Error ? err.message : 'Advisor failed'
  }
}

async function createSSDCache() {
  const m = ssdCacheModal.value
  if (!m) return
  if (m.mode === 'readwrite' && !m.riskAck) {
    ssdCacheErr.value = 'Confirm the read-write cache data-loss risk.'
    return
  }
  if (m.disks.length < ssdCacheMinDisks(m.raidType)) {
    ssdCacheErr.value = `${m.raidType.toUpperCase()} cache requires at least ${ssdCacheMinDisks(m.raidType)} SSDs.`
    return
  }
  if (m.raidType === 'raid10' && m.disks.length % 2 !== 0) {
    ssdCacheErr.value = 'RAID 10 cache requires an even number of SSDs (at least 4).'
    return
  }
  m.loading = true
  ssdCacheErr.value = null
  try {
    const res = await fetch('/api/v1/storage/cache?async=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ volume_id: m.volume.id, mode: m.mode, raid_type: m.raidType, disks: m.disks, size_gib: m.sizeGiB, confirm_risk: m.riskAck }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    actionMsg.value = res.status === 202
      ? `SSD cache creation queued in Task Queue for ${m.volume.name}.`
      : `${m.mode === 'readwrite' ? 'Read-write' : 'Read-only'} SSD cache created for ${m.volume.name}.`
    ssdCacheModal.value = null
    await loadOverview(true)
    emit('refresh')
  } catch (err) {
    ssdCacheErr.value = err instanceof Error ? err.message : 'Failed to create SSD cache'
  } finally {
    m.loading = false
  }
}

function openSSDCacheRemove(cache: SSDCacheStatus, force = false) {
  ssdCacheErr.value = null
  ssdCacheRemove.value = { cache, password: '', force, loading: false }
}

function cacheRepairCandidates(cache: SSDCacheStatus): StorageDiskView[] {
  if (!cacheSupportsHotSpare(cache)) return []
  const required = cacheRequiredSpareBytes(cache)
  const allowGlobal = overview.value?.settings?.hot_spare_allow_global !== false
  return (overview.value?.disks || []).filter((d) => {
    if (d.is_boot_usb || d.read_only || d.pool_id || d.usb_mode === 'external') return false
    if (!d.in_system_raid) return false
    if (d.status === 'Deactivated' || d.status === 'SSD Cache' || d.status === 'Conflict') return false
    if ((cache.disks ?? []).includes(d.dev_path)) return false
    if (!(isFlashMedia(d.media_type) || d.bus_type === 'NVMe')) return false
    if ((d.free_data_bytes || 0) < required) return false
    if (d.status === 'Hot Spare') {
      const hs = (overview.value?.hot_spare_views || []).find((h) => h.disk_dev === d.dev_path)
      if (!hs || hs.status !== 'Healthy') return false
      const pools = hs.pool_ids || []
      const caches = hs.cache_ids || []
      if (caches.includes(cache.id)) return true
      return pools.length === 0 && caches.length === 0 && allowGlobal
    }
    return d.status === 'Initialized' || d.status === 'Healthy'
  })
}

function cacheNeedsRepair(cache: SSDCacheStatus | null | undefined): boolean {
  if (!cache) return false
  if (cache.active_job?.busy) return true
  if ((cache.missing_slots || 0) > 0) return true
  if (cache.status === 'Busy' || cache.status === 'Resyncing' || cache.status === 'Locked') return false
  if (cache.status !== 'Healthy' && cache.status !== 'Saving cached data') return true
  const st = (cache.state || '').toLowerCase()
  return st === 'degraded' || st === 'critical' || st === 'offline' || st === 'missing' || st === 'crashed'
}

function poolCachesNeedingRepair(poolID: string): SSDCacheStatus[] {
  return cachesForPool(poolID).filter((c) => cacheNeedsRepair(c))
}

function poolArrayNeedsRepair(pool: PoolView): boolean {
  if (pool.can_repair) return true
  if ((pool.insufficient_drives || 0) > 0 || (pool.missing_drive_slots || 0) > 0) return true
  if ((pool.degraded_drives?.length || 0) > 0) return true
  const unhealthy = pool.health_status === 'degraded' || pool.health_status === 'crashed'
  return unhealthy && poolCachesNeedingRepair(pool.id).length === 0
}

function poolRepairTooltip(pool: PoolView): string {
  if (pool.active_job?.busy) {
    const pct = (pool.active_job.percent || 0).toFixed(0)
    return `${pool.active_job.label || 'Repair in progress'} (${pct}%)`
  }
  if (!pool.can_repair) {
    if (pool.min_repair_disk_bytes) {
      return `Cannot repair pool yet: insert or activate an initialized drive (>= ${formatSize(pool.min_repair_disk_bytes)})`
    }
    return pool.health_summary || 'Cannot repair storage pool: no eligible replacement drive available'
  }
  return 'Repair storage pool'
}

function cacheRepairTooltip(cache: SSDCacheStatus): string {
  if (cache.active_job?.busy) {
    const pct = (cache.active_job.percent || 0).toFixed(0)
    return `${cache.active_job.label || 'Repairing SSD cache'} (${pct}%)`
  }
  if (cacheRepairCandidates(cache).length === 0) {
    return 'Repair SSD cache (click for details; requires a compatible SSD/NVMe drive or Hot Spare)'
  }
  return 'Repair SSD cache'
}

function openSSDCacheRepair(cache: SSDCacheStatus) {
  ssdCacheErr.value = null
  const candidates = cacheRepairCandidates(cache)
  ssdCacheRepair.value = { cache, diskDev: candidates[0]?.dev_path || '', loading: false }
}

async function repairSSDCache() {
  const m = ssdCacheRepair.value
  if (!m) return
  if (!m.diskDev) {
    ssdCacheErr.value = 'Select a compatible SSD/NVMe Hot Spare or free drive.'
    return
  }
  m.loading = true
  ssdCacheErr.value = null
  try {
    const res = await fetch(`/api/v1/storage/cache/${encodeURIComponent(m.cache.id)}/repair?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ disk_dev: m.diskDev }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    actionMsg.value = 'SSD cache repair started.'
    ssdCacheRepair.value = null
    await loadOverview(true)
    emit('refresh')
  } catch (err) {
    ssdCacheErr.value = err instanceof Error ? err.message : 'Failed to repair SSD cache'
  } finally {
    m.loading = false
  }
}

async function removeSSDCache() {
  const m = ssdCacheRemove.value
  if (!m || !m.password) {
    ssdCacheErr.value = 'Account password is required.'
    return
  }
  m.loading = true
  ssdCacheErr.value = null
  try {
    const res = await fetch(`/api/v1/storage/cache/${encodeURIComponent(m.cache.id)}?async=1`, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ confirm_password: m.password, force: m.force }),
    })
    const payload = (await res.json()) as { error?: string; accepted?: boolean }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (res.status === 202 || payload.accepted) {
      actionMsg.value = m.force
        ? 'Force removal of SSD cache started in the background.'
        : 'SSD cache flush and removal started in the background.'
    } else {
      actionMsg.value = m.force ? 'SSD cache force-removed (dirty cache discarded).' : 'SSD cache flushed and removed.'
    }
    ssdCacheRemove.value = null
    await loadOverview(true)
    emit('refresh')
  } catch (err) {
    ssdCacheErr.value = err instanceof Error ? err.message : 'Failed to remove SSD cache'
  } finally {
    m.loading = false
  }
}

function canLocateDrive(d: StorageDiskView): boolean {
  return !d.is_boot_usb && d.usb_mode !== 'external'
}

function canBenchmarkDisk(d: StorageDiskView): boolean {
  return isFreeDriveForTools(d) && (d.in_system_raid || d.status === 'Initialized')
}

function clearBenchmarkPoll() {
  if (benchmarkPollTimer !== null) {
    window.clearTimeout(benchmarkPollTimer)
    benchmarkPollTimer = null
  }
}

async function refreshBenchmarkState(diskName: string) {
  try {
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(diskName)}/benchmark`, { cache: 'no-store' })
    const payload = (await res.json()) as DriveBenchmarkState & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    const m = benchmarkModal.value
    if (!m || m.disk.name !== diskName) return
    m.state = payload
    m.loading = false
    clearBenchmarkPoll()
    const status = payload.job?.status
    if (status === 'queued' || status === 'running') {
      benchmarkPollTimer = window.setTimeout(() => void refreshBenchmarkState(diskName), 1500)
    }
  } catch (err) {
    const m = benchmarkModal.value
    if (m && m.disk.name === diskName) {
      m.loading = false
      driveToolErr.value = err instanceof Error ? err.message : 'Failed to load benchmark state'
    }
  }
}

function openBenchmarkModal(d: StorageDiskView) {
  showDriveActionMenu.value = false
  driveToolErr.value = null
  clearBenchmarkPoll()
  benchmarkModal.value = { disk: d, sizeGiB: 5, state: null, loading: true, running: false }
  void refreshBenchmarkState(d.name)
}

function closeBenchmarkModal() {
  clearBenchmarkPoll()
  benchmarkModal.value = null
}

async function runBenchmark() {
  const m = benchmarkModal.value
  if (!m || m.running) return
  if (!Number.isInteger(m.sizeGiB) || m.sizeGiB < 1 || m.sizeGiB > 100) {
    driveToolErr.value = 'Benchmark size must be an integer between 1 and 100 GiB.'
    return
  }
  m.running = true
  driveToolErr.value = null
  try {
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(m.disk.name)}/benchmark`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ size_gib: m.sizeGiB }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    await refreshBenchmarkState(m.disk.name)
  } catch (err) {
    driveToolErr.value = err instanceof Error ? err.message : 'Benchmark failed'
  } finally {
    m.running = false
  }
}

function benchmarkFreeLabel(): string {
  const job = benchmarkModal.value?.state?.job
  if (job?.status === 'queued' || job?.status === 'running') return 'Reserved by active benchmark'
  const free = benchmarkModal.value?.state?.free_bytes || 0
  return free > 0 ? `${(free / (1024 * 1024 * 1024)).toFixed(1)} GiB` : '-'
}

function benchmarkSizeError(): string {
  const m = benchmarkModal.value
  if (!m) return ''
  const job = m.state?.job
  if (job?.status === 'queued' || job?.status === 'running') return ''
  if (!Number.isInteger(m.sizeGiB) || m.sizeGiB < 1 || m.sizeGiB > 100) {
    return 'Test size must be an integer between 1 and 100 GiB.'
  }
  const free = m.state?.free_bytes || 0
  if (free > 0 && m.sizeGiB * 1024 * 1024 * 1024 + 64 * 1024 * 1024 > free) {
    return `Requested ${m.sizeGiB} GiB exceeds free space (${(free / (1024 * 1024 * 1024)).toFixed(1)} GiB on this drive).`
  }
  return ''
}

function clearVolumeBenchmarkPoll() {
  if (volumeBenchmarkPollTimer !== null) {
    window.clearTimeout(volumeBenchmarkPollTimer)
    volumeBenchmarkPollTimer = null
  }
}

async function refreshVolumeBenchmarkState(volID: string) {
  try {
    const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(volID)}/benchmark`, { cache: 'no-store' })
    const payload = (await res.json()) as VolumeBenchmarkState & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    const m = volumeBenchmarkModal.value
    if (!m || m.volume.id !== volID) return
    m.state = payload
    m.loading = false
    clearVolumeBenchmarkPoll()
    const status = payload.job?.status
    if (status === 'queued' || status === 'running') {
      volumeBenchmarkPollTimer = window.setTimeout(() => void refreshVolumeBenchmarkState(volID), 1500)
    }
  } catch (err) {
    const m = volumeBenchmarkModal.value
    if (m && m.volume.id === volID) {
      m.loading = false
      volumeBenchmarkErr.value = err instanceof Error ? err.message : 'Failed to load volume benchmark state'
    }
  }
}

function openVolumeBenchmarkModal(vol: VolumeView) {
  openVolMenu.value = null
  volumeBenchmarkErr.value = null
  clearVolumeBenchmarkPoll()
  volumeBenchmarkModal.value = { volume: vol, sizeGiB: 5, state: null, loading: true, running: false }
  void refreshVolumeBenchmarkState(vol.id)
}

function closeVolumeBenchmarkModal() {
  clearVolumeBenchmarkPoll()
  volumeBenchmarkModal.value = null
}

async function runVolumeBenchmark() {
  const m = volumeBenchmarkModal.value
  if (!m || m.running) return
  if (!Number.isInteger(m.sizeGiB) || m.sizeGiB < 1 || m.sizeGiB > 100) {
    volumeBenchmarkErr.value = 'Benchmark size must be an integer between 1 and 100 GiB.'
    return
  }
  m.running = true
  volumeBenchmarkErr.value = null
  try {
    const res = await fetch(`/api/v1/storage/volumes/${encodeURIComponent(m.volume.id)}/benchmark`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ size_gib: m.sizeGiB }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    await refreshVolumeBenchmarkState(m.volume.id)
  } catch (err) {
    volumeBenchmarkErr.value = err instanceof Error ? err.message : 'Volume benchmark failed'
  } finally {
    m.running = false
  }
}

async function unlockMountForBenchmark(vol: VolumeView) {
  await mountVolume(vol)
  if (volumeBenchmarkModal.value?.volume.id === vol.id) {
    await refreshVolumeBenchmarkState(vol.id)
  }
}

function volumeBenchmarkFreeLabel(): string {
  const m = volumeBenchmarkModal.value
  if (!m) return '-'
  const job = m.state?.job
  if (job?.status === 'queued' || job?.status === 'running') return 'Reserved by active benchmark'
  if (m.state && !m.state.mounted) return 'Locked (not mounted)'
  const free = m.state?.free_bytes ?? m.volume.free_bytes ?? 0
  return free > 0 ? `${(free / (1024 * 1024 * 1024)).toFixed(1)} GiB` : '-'
}

function volumeBenchmarkSizeError(): string {
  const m = volumeBenchmarkModal.value
  if (!m || !m.state) return ''
  if (m.state.blocked_reason) return ''
  const job = m.state.job
  if (job?.status === 'queued' || job?.status === 'running') return ''
  if (!Number.isInteger(m.sizeGiB) || m.sizeGiB < 1 || m.sizeGiB > 100) {
    return 'Test size must be an integer between 1 and 100 GiB.'
  }
  const reserve = 512 * 1024 * 1024
  const free = m.state.free_bytes || 0
  if (m.sizeGiB * 1024 * 1024 * 1024 + reserve > free) {
    return `Requested ${m.sizeGiB} GiB exceeds free space (${(free / (1024 * 1024 * 1024)).toFixed(1)} GiB available, 512 MiB reserve required).`
  }
  return ''
}

async function locateDrive(d: StorageDiskView) {
  showDriveActionMenu.value = false
  await runMutation(`locate-${d.name}`, async () => {
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(d.name)}/locate`, { method: 'POST' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    locatedDriveName.value = d.name
    if (locatedDriveTimer !== null) window.clearTimeout(locatedDriveTimer)
    locatedDriveTimer = window.setTimeout(() => { locatedDriveName.value = null }, 15000)
  }, `Locate LED requested for ${driveLabel(d)}.`)
}

function openSecureEraseModal(d: StorageDiskView) {
  showDriveActionMenu.value = false
  driveToolErr.value = null
  secureEraseModal.value = {
    disk: d,
    mode: 'software',
    method: 'zero',
    verify: false,
    password: '',
    confirmText: '',
    running: false,
  }
}

async function executeSecureErase() {
  const m = secureEraseModal.value
  if (!m || m.running) return
  if (m.confirmText !== 'ERASE') {
    driveToolErr.value = 'Type ERASE to confirm irreversible secure erase.'
    return
  }
  if (!m.password) {
    driveToolErr.value = 'Account password is required.'
    return
  }
  m.running = true
  driveToolErr.value = null
  try {
    const body =
      m.mode === 'software'
        ? {
            mode: 'software',
            method: m.method,
            verify: m.method === 'dod_5220_22_m' ? true : m.verify,
            confirm_password: m.password,
            confirm_text: m.confirmText,
          }
        : {
            mode: 'hardware',
            method: 'ata_nvme',
            confirm_password: m.password,
            confirm_text: m.confirmText,
          }
    const res = await fetch(`/api/v1/storage/disks/${encodeURIComponent(m.disk.name)}/secure-erase?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    actionMsg.value =
      m.mode === 'software'
        ? `Software wipe (${m.method}) started on ${driveLabel(m.disk)}.`
        : `Secure erase completed on ${driveLabel(m.disk)}.`
    secureEraseModal.value = null
    await Promise.all([loadOverview(true), fetchWipeJobs()])
    emit('refresh')
  } catch (err) {
    driveToolErr.value = err instanceof Error ? err.message : 'Secure erase failed'
  } finally {
    m.running = false
  }
}

async function submitForeign(action: 'unlock' | 'adopt') {
  if (!foreignDevice.value || !foreignPass.value) return
  const dev = foreignDevice.value
  await runModalMutation(
    `foreign-${action}`,
    async () => {
      const res = await fetch(`/api/v1/storage/foreign/${action}?async=1`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ device: dev, passphrase: foreignPass.value }),
      })
      const payload = (await res.json()) as { mount_path?: string; error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      foreignDevice.value = null
      foreignPass.value = ''
    },
    action === 'unlock'
      ? `Foreign volume ${dev} unlocked read-only cleanly.`
      : `Foreign volume ${dev} adopted into native master keyslot cleanly.`,
  )
}

async function syncSystemDisk(diskDev: string) {
  showDriveActionMenu.value = false
  await runMutation(
    `sync-${diskDev}`,
    async () => {
      const res = await fetch('/api/v1/storage/system-raid/sync?async=1', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ disk_dev: diskDev }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    },
    `Started 12 GiB system RAID initialization on ${diskDev}.`,
  )
}

async function executeInitDisk() {
  const d = confirmInitDisk.value
  if (!d) return
  await runModalMutation(
    `sync-${d.dev_path}`,
    async () => {
      const res = await fetch('/api/v1/storage/system-raid/sync?async=1', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ disk_dev: d.dev_path }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      confirmInitDisk.value = null
    },
    `Started 12 GiB system RAID initialization on ${driveLabel(d)}.`,
  )
}

async function executeInitAll() {
  await runModalMutation(
    'sync-all',
    async () => {
      const res = await fetch('/api/v1/storage/system-raid/sync?async=1', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ all: true }),
      })
      const payload = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      confirmInitAll.value = false
    },
    'Started parallel 12 GiB system RAID initialization for all uninitialized drives.',
  )
}

onMounted(() => {
  loadOverview(Boolean(overview.value))
  void fetchWipeJobs()
  unsubSSE = onServerEvent('storage.changed', (payload: unknown) => {
    const reason = (payload as { reason?: string } | null)?.reason
    if (reason === 'disk_unplugged') {
      actionMsg.value = 'Drive disconnected — unallocated drive removed cleanly and system RAID adjusted.'
    } else if (reason === 'disk_inserted') {
      actionMsg.value = 'New drive detected — click Initialize to add it to 12 GiB system RAID, or mount removable USB partitions.'
    } else if (reason === 'system_raid_sync_started') {
      actionMsg.value = 'Started 12 GiB system RAID synchronization in background.'
    } else if (reason === 'system_raid_synced') {
      actionMsg.value = '12 GiB system RAID synchronization completed.'
    } else if (reason === 'volume_expanded') {
      actionMsg.value = 'Online Btrfs volume expansion completed.'
    } else if (reason === 'pool_repair_started') {
      actionMsg.value = 'Storage pool RAID repair started in background.'
    } else if (reason === 'external_mounted') {
      actionMsg.value = 'External USB partitions mounted under /mnt/external.'
    } else if (reason === 'external_ejected') {
      actionMsg.value = 'External USB drive safely unmounted for removal.'
    } else if (reason === 'usb_mode_changed') {
      actionMsg.value = 'USB drive operating mode updated.'
    } else if (reason === 'volume_benchmark_completed') {
      actionMsg.value = 'Volume benchmark completed.'
    } else if (reason === 'dedup_completed') {
      actionMsg.value = 'Btrfs volume data deduplication completed.'
    }
    if (volumeBenchmarkModal.value) {
      void refreshVolumeBenchmarkState(volumeBenchmarkModal.value.volume.id)
    }
    if (volumeDedupModal.value) {
      void refreshVolumeDedupState(volumeDedupModal.value.volume.id)
    }
    const now = Date.now()
    if (now - lastOverviewSSEAt >= 2000) {
      lastOverviewSSEAt = now
      void loadOverview(true)
    }
  })
  unsubJobSSE = onServerEvent('job.progress', () => {
    const now = Date.now()
    if (now - lastOverviewSSEAt >= 2500) {
      lastOverviewSSEAt = now
      void loadOverview(true)
    }
    if (activeSection.value === 'drives' || wipeJobs.value.length > 0) {
      void fetchWipeJobs()
    }
  })
})

onBeforeUnmount(() => {
  if (pollTimer !== null) window.clearTimeout(pollTimer)
  if (locatedDriveTimer !== null) window.clearTimeout(locatedDriveTimer)
  if (wipePollTimer !== null) window.clearInterval(wipePollTimer)
  clearBenchmarkPoll()
  clearVolumeBenchmarkPoll()
  clearDedupPoll()
  unsubSSE?.()
  unsubJobSSE?.()
})
</script>

<template>
  <div
    class="relative h-full flex bg-slate-950 text-slate-100 text-xs overflow-hidden"
    @click="openPoolMenu = null; openVolMenu = null; sidebarRepairMenuPool = null; showCreateMenu = false; showDriveActionMenu = false"
  >
    <WindowLoaderOverlay
      v-if="(overview === null && initialLoading) || postMutationRefreshing"
      :loading="true"
      :label="postMutationRefreshing ? 'Refreshing storage pools & volumes...' : 'Loading Storage Manager...'"
    />
    <!-- Left Navigation Sidebar (Storage hierarchy) -->
    <aside class="w-56 shrink-0 border-r border-slate-800/90 bg-slate-950/90 flex flex-col justify-between p-2.5 overflow-y-auto">
      <nav class="space-y-1">
        <button
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left font-medium transition"
          :class="activeSection === 'overview' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800/70'"
          @click="setActiveSection('overview')"
        >
          <Activity class="h-4 w-4 shrink-0" />
          <span>Overview</span>
        </button>

        <!-- Collapsible Storage Tree -->
        <div>
          <div
            class="w-full flex items-center justify-between rounded-lg px-3 py-2 font-medium transition cursor-pointer"
            :class="activeSection === 'storage' && !selectedPoolFocus ? 'bg-sky-500/20 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800/70'"
            @click="selectedPoolFocus = ''; setActiveSection('storage')"
          >
            <span class="flex items-center gap-2.5">
              <Database class="h-4 w-4 shrink-0" />
              <span>Storage</span>
            </span>
            <button type="button" class="p-0.5 rounded hover:bg-slate-700" @click.stop="storageTreeOpen = !storageTreeOpen">
              <ChevronDown v-if="storageTreeOpen" class="h-3.5 w-3.5" />
              <ChevronRight v-else class="h-3.5 w-3.5" />
            </button>
          </div>

          <div v-if="storageTreeOpen" class="mt-1 space-y-0.5 pl-4">
            <div v-for="pool in overview?.pools || []" :key="pool.id" class="space-y-0.5">
              <div class="relative flex items-center gap-1 min-w-0">
                <button
                  type="button"
                  class="min-w-0 flex-1 flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-left transition"
                  :class="activeSection === 'storage' && selectedPoolFocus === pool.id ? 'bg-sky-500/15 text-sky-200 font-medium' : 'text-slate-300 hover:bg-slate-800/60'"
                  @click="focusPoolInTree(pool.id)"
                >
                  <span
                    class="h-1.5 w-1.5 rounded-full shrink-0"
                    :class="
                      isPoolFullyRepairing(pool) || pool.active_job?.busy
                        ? 'bg-[#0077e6] animate-pulse'
                        : pool.health_status === 'degraded' || pool.health_status === 'crashed'
                          ? 'bg-rose-500'
                          : 'bg-emerald-400'
                    "
                  />
                  <span class="truncate">{{ pool.name }}</span>
                </button>

                <!-- Case A: Both pool array and SSD cache need repair -> Repair dropdown -->
                <div
                  v-if="poolArrayNeedsRepair(pool) && poolCachesNeedingRepair(pool.id).length > 0"
                  class="relative shrink-0"
                  @click.stop
                >
                  <button
                    type="button"
                    class="inline-flex items-center gap-1 rounded px-1.5 py-1 text-[10px] font-semibold border border-amber-500/50 bg-amber-500/15 text-amber-300 hover:bg-amber-500/25 focus:outline-none focus:ring-1 focus:ring-amber-400"
                    title="Repair storage pool or SSD cache"
                    aria-label="Repair storage pool or SSD cache"
                    @click="sidebarRepairMenuPool = sidebarRepairMenuPool === pool.id ? null : pool.id"
                  >
                    <PuqLoader
                      v-if="pool.active_job?.busy || poolCachesNeedingRepair(pool.id).some((c) => c.active_job?.busy)"
                      variant="spinner"
                      class="h-2.5 w-2.5"
                    />
                    <Wrench v-else class="h-2.5 w-2.5" />
                    <span>Repair</span>
                    <ChevronDown class="h-2.5 w-2.5" />
                  </button>
                  <div
                    v-if="sidebarRepairMenuPool === pool.id"
                    class="absolute right-0 mt-1 z-30 w-44 rounded-lg border border-slate-700 bg-slate-900 p-1 shadow-2xl text-[11px] space-y-0.5"
                  >
                    <button
                      type="button"
                      :disabled="Boolean(pool.active_job?.busy) || !pool.can_repair"
                      :title="poolRepairTooltip(pool)"
                      class="w-full flex items-center justify-between gap-2 rounded px-2 py-1.5 text-left text-slate-200 hover:bg-slate-800 disabled:opacity-45 disabled:cursor-not-allowed"
                      @click="sidebarRepairMenuPool = null; openRepairModal(pool)"
                    >
                      <span class="truncate">Repair Storage Pool</span>
                      <PuqLoader variant="spinner" v-if="pool.active_job?.busy" class="h-3 w-3 shrink-0" />
                    </button>
                    <button
                      v-for="cache in poolCachesNeedingRepair(pool.id)"
                      :key="cache.id"
                      type="button"
                      :disabled="Boolean(cache.active_job?.busy)"
                      :title="cacheRepairTooltip(cache)"
                      class="w-full flex items-center justify-between gap-2 rounded px-2 py-1.5 text-left text-slate-200 hover:bg-slate-800 disabled:opacity-45 disabled:cursor-not-allowed"
                      @click="sidebarRepairMenuPool = null; openSSDCacheRepair(cache)"
                    >
                      <span class="truncate">Repair SSD Cache</span>
                      <PuqLoader variant="spinner" v-if="cache.active_job?.busy" class="h-3 w-3 shrink-0" />
                    </button>
                  </div>
                </div>

                <!-- Case B: Pool array only needs repair -->
                <button
                  v-else-if="poolArrayNeedsRepair(pool)"
                  type="button"
                  :disabled="Boolean(pool.active_job?.busy) || !pool.can_repair"
                  :title="poolRepairTooltip(pool)"
                  aria-label="Repair storage pool"
                  class="shrink-0 inline-flex items-center gap-1 rounded px-1.5 py-1 text-[10px] font-semibold border transition focus:outline-none focus:ring-1 focus:ring-amber-400"
                  :class="
                    pool.active_job?.busy
                      ? 'border-sky-500/40 bg-sky-500/15 text-sky-300 cursor-wait'
                      : pool.can_repair
                        ? 'border-rose-500/50 bg-rose-500/15 text-rose-200 hover:bg-rose-500/25'
                        : 'border-amber-500/35 bg-amber-500/10 text-amber-300/70 opacity-60 cursor-not-allowed'
                  "
                  @click.stop="openRepairModal(pool)"
                >
                  <PuqLoader v-if="pool.active_job?.busy" variant="spinner" class="h-2.5 w-2.5" />
                  <Wrench v-else class="h-2.5 w-2.5" />
                  <span v-if="pool.active_job?.busy && pool.active_job.percent > 0">{{ pool.active_job.percent.toFixed(0) }}%</span>
                  <span v-else>Repair</span>
                </button>

                <!-- Case C: SSD cache only needs repair -->
                <button
                  v-else-if="poolCachesNeedingRepair(pool.id).length > 0"
                  type="button"
                  :disabled="Boolean(poolCachesNeedingRepair(pool.id)[0].active_job?.busy)"
                  :title="cacheRepairTooltip(poolCachesNeedingRepair(pool.id)[0])"
                  aria-label="Repair SSD cache"
                  class="shrink-0 inline-flex items-center gap-1 rounded px-1.5 py-1 text-[10px] font-semibold border transition focus:outline-none focus:ring-1 focus:ring-amber-400"
                  :class="
                    poolCachesNeedingRepair(pool.id)[0].active_job?.busy
                      ? 'border-sky-500/40 bg-sky-500/15 text-sky-300 cursor-wait'
                      : 'border-amber-500/50 bg-amber-500/15 text-amber-200 hover:bg-amber-500/25'
                  "
                  @click.stop="openSSDCacheRepair(poolCachesNeedingRepair(pool.id)[0])"
                >
                  <PuqLoader v-if="poolCachesNeedingRepair(pool.id)[0].active_job?.busy" variant="spinner" class="h-2.5 w-2.5" />
                  <Wrench v-else class="h-2.5 w-2.5" />
                  <span v-if="poolCachesNeedingRepair(pool.id)[0].active_job?.busy && (poolCachesNeedingRepair(pool.id)[0].active_job?.percent || 0) > 0">
                    {{ (poolCachesNeedingRepair(pool.id)[0].active_job?.percent || 0).toFixed(0) }}%
                  </span>
                  <span v-else>Cache</span>
                </button>
              </div>

              <div
                v-for="vol in poolVolumes(pool.id)"
                :key="vol.id"
                class="flex items-center gap-1 min-w-0"
              >
                <button
                  type="button"
                  class="min-w-0 flex-1 flex items-center gap-1.5 rounded-md pl-6 pr-2 py-1 text-left text-[11px] transition"
                  :class="activeSection === 'storage' && expandedVols[vol.id] ? 'text-sky-300' : 'text-slate-400 hover:bg-slate-800/50 hover:text-slate-200'"
                  @click="focusVolumeInTree(vol)"
                >
                  <span class="truncate">{{ vol.name }}</span>
                </button>
                <button
                  v-if="cacheNeedsRepair(cacheForVolume(vol.id))"
                  type="button"
                  :disabled="Boolean(cacheForVolume(vol.id)?.active_job?.busy)"
                  :title="cacheRepairTooltip(cacheForVolume(vol.id)!)"
                  aria-label="Repair SSD cache"
                  class="shrink-0 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-semibold border transition focus:outline-none focus:ring-1 focus:ring-amber-400"
                  :class="
                    cacheForVolume(vol.id)?.active_job?.busy
                      ? 'border-sky-500/40 bg-sky-500/15 text-sky-300 cursor-wait'
                      : 'border-amber-500/50 bg-amber-500/15 text-amber-200 hover:bg-amber-500/25'
                  "
                  @click.stop="openSSDCacheRepair(cacheForVolume(vol.id)!)"
                >
                  <PuqLoader v-if="cacheForVolume(vol.id)?.active_job?.busy" variant="spinner" class="h-2.5 w-2.5" />
                  <Wrench v-else class="h-2.5 w-2.5" />
                  <span v-if="cacheForVolume(vol.id)?.active_job?.busy && (cacheForVolume(vol.id)?.active_job?.percent || 0) > 0">
                    {{ (cacheForVolume(vol.id)?.active_job?.percent || 0).toFixed(0) }}%
                  </span>
                  <span v-else>Repair</span>
                </button>
              </div>
            </div>
            <div v-if="(overview?.pools.length ?? 0) === 0" class="px-3 py-1 text-[11px] text-slate-500">
              No storage pools
            </div>
          </div>
        </div>

        <button
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left font-medium transition"
          :class="activeSection === 'drives' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800/70'"
          @click="setActiveSection('drives')"
        >
          <HardDrive class="h-4 w-4 shrink-0" />
          <span>HDD/SSD</span>
        </button>
        <button
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left font-medium transition"
          :class="activeSection === 'cache' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800/70'"
          @click="setActiveSection('cache')"
        >
          <Database class="h-4 w-4 shrink-0" />
          <span>SSD Cache</span>
        </button>
        <button
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left font-medium transition"
          :class="activeSection === 'hotspare' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800/70'"
          @click="setActiveSection('hotspare')"
        >
          <ShieldCheck class="h-4 w-4 shrink-0" />
          <span>Hot Spare</span>
        </button>

        <button
          type="button"
          class="w-full flex items-center justify-between rounded-lg px-3 py-2 text-left font-medium transition"
          :class="activeSection === 'foreign' ? 'bg-sky-500/20 text-sky-300 border border-sky-500/30' : 'text-slate-300 hover:bg-slate-800/70'"
          @click="setActiveSection('foreign')"
        >
          <span class="flex items-center gap-2.5">
            <KeyRound class="h-4 w-4 shrink-0" />
            <span>Foreign &amp; Sync</span>
          </span>
          <span
            v-if="(overview?.foreign_volumes?.length ?? 0) + (overview?.unsynced_system_disks?.length ?? 0) > 0"
            class="rounded-full bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-mono text-amber-300"
          >
            {{ (overview?.foreign_volumes?.length ?? 0) + (overview?.unsynced_system_disks?.length ?? 0) }}
          </span>
        </button>
      </nav>

      <div class="border-t border-slate-800/80 pt-2 space-y-1.5">
        <button
          type="button"
          class="flex w-full items-center justify-between rounded-lg border border-slate-800 bg-slate-900/90 px-3 py-2 text-xs font-medium text-slate-200 hover:bg-slate-800 cursor-pointer"
          @click="emit('open-app', 'system-tasks', 'storage')"
        >
          <span class="flex items-center gap-2">
            <PuqLoader v-if="activeStorageTaskCount > 0" variant="spinner" size="xs" />
            <History v-else class="h-3.5 w-3.5 text-sky-400" />
            <span>Task Queue</span>
          </span>
          <span
            v-if="activeStorageTaskCount > 0"
            class="rounded-full bg-[#0077e6] px-1.5 py-0.5 text-[10px] font-bold text-white"
          >
            {{ activeStorageTaskCount }}
          </span>
        </button>
        <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2 text-[10px] text-slate-400 space-y-0.5">
          <div class="font-semibold text-emerald-400 flex items-center gap-1">
            <ShieldCheck class="h-3 w-3" /> Mandatory LUKS2 + Btrfs
          </div>
          <div class="flex items-center gap-1.5">
            <span class="h-1.5 w-1.5 rounded-full bg-emerald-400 animate-pulse" />
            <span>Live SSE Sync &middot; 128 MiB HA reserve</span>
          </div>
        </div>
      </div>
    </aside>

    <!-- Main Workspace -->
    <main class="flex-1 min-w-0 overflow-y-auto p-5 space-y-4">
      <!-- Top-priority storage repair / recovery issues (always first) -->
      <div v-if="topStorageIssues.length" class="space-y-2">
        <div
          v-for="issue in topStorageIssues"
          :key="issue.key"
          class="rounded-xl border px-4 py-3 flex flex-wrap items-start justify-between gap-3"
          :class="issue.tone === 'rose' ? 'border-rose-500/50 bg-rose-500/10 text-rose-100' : 'border-amber-500/50 bg-amber-500/10 text-amber-100'"
        >
          <div class="flex items-start gap-2.5 min-w-0 flex-1">
            <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" :class="issue.tone === 'rose' ? 'text-rose-400' : 'text-amber-300'" />
            <div class="min-w-0 space-y-1">
              <div class="text-xs font-semibold">{{ issue.title }}</div>
              <div class="text-[11px] opacity-90 break-words">{{ issue.message }}</div>
            </div>
          </div>
          <ActionButton v-if="issue.actionLabel" size="xs" @click="openStorageIssue(issue)">{{ issue.actionLabel }}</ActionButton>
        </div>
      </div>
      <div
        v-if="overview && (overview.initializing || Boolean(bgPollError) || Boolean(overview.collector_last_error) || (overview.stale && (overview.snapshot_age_ms ?? 0) > 15000))"
        class="flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3.5 py-2 text-[11px]"
        :class="overview.stale || bgPollError || overview.collector_last_error ? 'border-amber-500/40 bg-amber-500/10 text-amber-200' : 'border-sky-500/30 bg-sky-500/10 text-sky-200'"
      >
        <div class="flex items-center gap-2 min-w-0">
          <PuqLoader variant="spinner" v-if="overview.initializing" class="h-3.5 w-3.5 shrink-0" />
          <AlertTriangle v-else class="h-3.5 w-3.5 shrink-0" />
          <span class="truncate">
            {{
              overview.initializing
                ? (overview.init_phase || 'Initializing storage overview...')
                : bgPollError
                  ? `Live refresh delayed (${bgPollError}) — showing cached snapshot`
                  : (overview.stale_warning || overview.collector_last_error || 'Showing cached storage snapshot.')
            }}
            <template v-if="overview.lvm_locked && overview.lvm_operation">
              ({{ overview.lvm_operation }})
            </template>
            <template v-if="lastOverviewSuccessAt || overview.collected_at">
              · Last updated: {{ formatTimestamp(lastOverviewSuccessAt || overview.collected_at) }}
            </template>
          </span>
        </div>
        <button
          type="button"
          class="shrink-0 rounded-md border border-current/30 px-2 py-0.5 text-[11px] font-medium hover:bg-white/10 cursor-pointer"
          @click="loadOverview(false)"
        >
          Retry
        </button>
      </div>

      <div v-if="actionErr" class="flex items-center justify-between gap-2 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 text-rose-200">
        <span>{{ actionErr }}</span>
        <button type="button" class="text-rose-300 hover:opacity-75 cursor-pointer" @click="actionErr = null"><X class="h-3.5 w-3.5" /></button>
      </div>

      <!-- Global Live System RAID Initialization Banner -->
      <div
        v-if="overview?.system_sync_job?.busy"
        class="rounded-2xl border p-4 space-y-2"
        style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.35);"
      >
        <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
          <div class="flex items-center gap-2 font-semibold text-[#0077e6]">
            <PuqLoader variant="spinner" class="h-4 w-4 shrink-0" />
            <span>
              {{ overview.system_sync_job.label }}... {{ overview.system_sync_job.percent.toFixed(1) }}%
              <template v-if="overview.system_sync_job.total_steps">
                (Step: {{ overview.system_sync_job.step }}/{{ overview.system_sync_job.total_steps }})
              </template>
              <template v-if="overview.system_sync_job.eta_text">
                ({{ overview.system_sync_job.eta_text }})
              </template>
            </span>
          </div>
          <span v-if="overview.system_sync_job.speed_kbps || overview.system_sync_job.speed" class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
            {{ formatStorageSpeed(overview.system_sync_job.speed_kbps, overview.system_sync_job.speed) }}
          </span>
        </div>
        <div class="h-2 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-window);">
          <div class="h-full bg-[#0077e6] transition-all duration-300" :style="{ width: `${Math.max(4, overview.system_sync_job.percent)}%` }" />
        </div>
      </div>

      <!-- Initial load error fallback (never flash "No Storage Pools Created Yet") -->
      <div
        v-if="overview === null && !initialLoading"
        class="rounded-2xl border border-rose-500/40 bg-rose-500/10 p-6 text-center space-y-3"
      >
        <AlertTriangle class="h-8 w-8 text-rose-400 mx-auto" />
        <div class="text-sm font-semibold text-rose-200">Unable to load Storage Manager data</div>
        <p class="text-xs text-rose-300/90">{{ loadErr || 'Storage service temporarily busy or unreachable.' }}</p>
        <ActionButton variant="primary" @click="loadOverview(false)">
          <RefreshCw class="h-3.5 w-3.5" /> Retry
        </ActionButton>
      </div>

      <!-- 1. OVERVIEW TAB -->
      <section v-else-if="activeSection === 'overview' && overview" class="space-y-4">
        <!-- Top System Health Banner -->
        <div class="rounded-2xl border border-slate-800 bg-slate-900/75 p-5 flex flex-wrap items-center justify-between gap-4">
          <div class="flex items-center gap-4">
            <PuqLoader v-if="overview.health_status === 'syncing'" variant="spinner" class="h-12 w-12 shrink-0" />
            <div
              v-else
              class="flex h-12 w-12 shrink-0 items-center justify-center rounded-full"
              :class="
                overview.health_status === 'degraded' || overview.health_status === 'crashed'
                  ? 'bg-rose-500 text-white'
                  : overview.health_status === 'warning'
                    ? 'bg-amber-500 text-slate-950'
                    : 'bg-emerald-500 text-white'
              "
            >
              <CheckCircle2 v-if="overview.health_status === 'healthy'" class="h-7 w-7" />
              <AlertTriangle v-else class="h-7 w-7" />
            </div>
            <div>
              <div
                class="text-lg font-semibold"
                :class="
                  overview.health_status === 'degraded' || overview.health_status === 'crashed'
                    ? 'text-rose-400'
                    : overview.health_status === 'syncing'
                      ? 'text-[#0077e6]'
                      : overview.health_status === 'warning'
                        ? 'text-amber-300'
                        : 'text-emerald-400'
                "
              >
                {{ storageStateLabel(overview.state) }}
              </div>
              <div class="text-xs text-slate-400">{{ overview.health_summary || 'System is healthy.' }}</div>
            </div>
          </div>

          <div class="flex items-center gap-2">
            <ActionButton
              v-if="(overview?.unsynced_system_disks.length ?? 0) > 0"
              variant="emerald"
              :disabled="Boolean(overview?.system_sync_job?.busy)"
              @click="modalErr = null; confirmInitAll = true"
            >
              Initialize All ({{ overview?.unsynced_system_disks.length }})
            </ActionButton>
            <ActionButton
              v-else-if="(overview?.system_storage?.md0_sync_status?.includes('_') || overview?.system_storage?.md1_sync_status?.includes('_')) && !overview?.system_sync_job?.busy"
              variant="primary"
              :loading="busyAction === 'sync-all'"
              @click="executeInitAll"
            >
              Repair System RAID
            </ActionButton>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:bg-slate-800/70 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="emit('open-app', 'control-panel', 'system-cleanup')"
            >
              <Trash2 class="h-3.5 w-3.5 text-amber-400" />
              <span>Temp Cleanup</span>
            </button>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:bg-slate-800/70 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="emit('open-app', 'system-tasks', 'storage')"
            >
              <Layers class="h-3.5 w-3.5 text-sky-400" />
              <span>Task Queue</span>
              <span
                v-if="activeStorageTaskCount > 0"
                class="rounded-full bg-[#0077e6] px-1.5 py-0.2 text-[10px] font-bold text-white"
              >
                {{ activeStorageTaskCount }}
              </span>
            </button>
            <ActionButton variant="primary" @click="openCreatePoolModal">
              <Plus class="h-3.5 w-3.5" /> Create Pool
            </ActionButton>
          </div>
        </div>

        <!-- System Storage Locations Warning Banner (unconfigured or broken/offline volume) -->
        <div
          v-if="(overview.location_warnings?.length ?? 0) > 0"
          class="rounded-2xl border p-4 flex flex-wrap items-start justify-between gap-3 text-xs"
          :class="
            overview.location_warnings?.some((w) => w.severity === 'critical')
              ? 'border-rose-500/40 bg-rose-500/10 text-rose-200'
              : 'border-amber-500/40 bg-amber-500/10 text-amber-200'
          "
        >
          <div class="flex items-start gap-3 min-w-0 flex-1">
            <AlertTriangle
              class="h-5 w-5 shrink-0 mt-0.5"
              :class="overview.location_warnings?.some((w) => w.severity === 'critical') ? 'text-rose-400' : 'text-amber-400'"
            />
            <div class="space-y-1 min-w-0">
              <div class="font-semibold">
                {{
                  overview.location_warnings?.some((w) => w.severity === 'critical')
                    ? 'System Folders Attention Required (Offline / Degraded Volume)'
                    : 'System Folders Need Configuration'
                }}
              </div>
              <ul class="space-y-0.5 text-[11px] opacity-90">
                <li v-for="w in overview.location_warnings" :key="w.role">
                  &bull; {{ w.message }}
                </li>
              </ul>
            </div>
          </div>
          <ActionButton size="xs" @click="emit('open-app', 'control-panel', 'storage-locations')">
            <ExternalLink class="h-3.5 w-3.5" />
            Open Storage Locations
          </ActionButton>
        </div>

        <!-- Pool Filter Selector -->
        <div class="flex items-center justify-between">
          <select
            v-model="overviewPoolFilter"
            class="rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
          >
            <option value="all">All storage pools ({{ overview?.pools.length ?? 0 }})</option>
            <option v-for="p in overview?.pools || []" :key="p.id" :value="p.id">{{ p.name }}</option>
          </select>
        </div>

        <!-- Volume Usage Cards -->
        <div class="rounded-2xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
          <h3 class="text-sm font-semibold text-slate-200">Volume Usage</h3>
          <div class="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3">
            <div
              v-for="vol in filteredOverviewVolumes"
              :key="vol.id"
              class="rounded-xl border border-slate-800 bg-slate-950/75 p-3.5 flex items-center gap-3 cursor-pointer hover:border-sky-500/40 transition"
              @click="focusVolumeInTree(vol)"
            >
              <div class="relative flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-slate-800 border border-slate-700 text-sky-300">
                <Box class="h-5 w-5" />
                <span
                  class="absolute -bottom-1 -right-1 flex h-4 w-4 items-center justify-center rounded-full text-[9px] font-bold text-white"
                  :class="
                    vol.pool_health_status === 'crashed' || vol.state === 'critical'
                      ? 'bg-rose-500'
                      : vol.expanding || vol.active_job?.busy
                        ? 'bg-[#0077e6]'
                        : vol.mounted
                          ? 'bg-emerald-500'
                          : 'bg-amber-500'
                  "
                >
                  <PuqLoader v-if="(vol.expanding || vol.active_job?.busy) && vol.pool_health_status !== 'crashed' && vol.state !== 'critical'" variant="spinner" class="h-2.5 w-2.5" />
                  <template v-else-if="vol.pool_health_status === 'crashed' || vol.state === 'critical'">!</template>
                  <template v-else>&#10003;</template>
                </span>
              </div>
              <div class="min-w-0 flex-1 space-y-1.5">
                <div class="flex items-center justify-between gap-2">
                  <div class="min-w-0">
                    <div class="font-semibold text-slate-100 truncate">{{ vol.name }}</div>
                    <div class="text-[11px] text-slate-400 truncate">{{ poolNameByID(vol.pool_id) }}</div>
                  </div>
                  <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] font-mono text-emerald-300 shrink-0">Btrfs</span>
                </div>
                <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden">
                  <div
                    class="h-full bg-sky-500"
                    :style="{ width: `${vol.total_bytes ? Math.max(3, (vol.used_bytes * 100) / vol.total_bytes) : 3}%` }"
                  />
                </div>
                <div class="text-[11px] font-mono text-slate-400">
                  <span class="text-sky-300">{{ formatSize(vol.used_bytes) }}</span> | {{ formatSize(vol.free_bytes) }} free
                </div>
              </div>
            </div>
            <div v-if="filteredOverviewVolumes.length === 0" class="col-span-full py-4 text-center text-slate-500">
              No encrypted Btrfs volumes in the selected pool filter.
            </div>
          </div>
        </div>

        <!-- Visual Drive Chassis Enclosure -->
        <DriveChassisGrid
          v-model:show-overlays="showChassisOverlays"
          :hostname="state.hostname"
          :drives="chassisDrives"
          :pools="overview.pools || []"
          :caches="overview.ssd_caches || []"
          :hot-spares="activeHotSpareViews"
          @select-drive="
            (d) => {
              selectedDriveName = d.name
              expandedDrives[d.name] = true
              setActiveSection('drives')
            }
          "
        />

        <!-- System Mirror & Encrypted Swap Breakdown -->
        <div
          v-if="overview.system_storage"
          class="rounded-2xl border border-slate-800 bg-slate-900/75 p-4 space-y-3"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="text-sm font-semibold text-slate-200">System Storage (10 GiB md0) &amp; Encrypted Swap (2 GiB md1)</h3>
            <span class="text-[11px] font-mono text-slate-400">
              md0: {{ overview.system_storage.md0_sync_status || 'active' }} &middot; md1: {{ overview.system_storage.md1_sync_status || 'active' }}
            </span>
          </div>
          <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
            <div class="rounded-xl border border-slate-800 bg-slate-950/75 p-3 space-y-2">
              <div class="flex items-center justify-between">
                <span class="font-medium text-slate-200">System OS Mirror (md0 RO + Config)</span>
                <span class="font-mono text-sky-300">
                  {{ formatSize(overview.system_storage.md0_used_bytes) }} / {{ formatSize(overview.system_storage.md0_total_bytes) }}
                </span>
              </div>
              <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden">
                <div
                  class="h-full bg-[#0077e6]"
                  :style="{ width: `${overview.system_storage.md0_total_bytes ? Math.min(100, Math.max(3, (overview.system_storage.md0_used_bytes * 100) / overview.system_storage.md0_total_bytes)) : 3}%` }"
                />
              </div>
              <div class="grid grid-cols-2 sm:grid-cols-4 gap-2 text-[11px] font-mono text-slate-400">
                <span>slot-a: {{ formatSize(overview.system_storage.slot_a_bytes) }}</span>
                <span>slot-b: {{ formatSize(overview.system_storage.slot_b_bytes) }}</span>
                <span>config/: {{ formatSize(overview.system_storage.config_bytes) }}</span>
                <span>vault: {{ formatSize(overview.system_storage.vault_bytes) }}</span>
              </div>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/75 p-3 space-y-2">
              <div class="flex items-center justify-between">
                <span class="font-medium text-slate-200">Encrypted System Swap (md1 dm-crypt)</span>
                <span
                  class="rounded px-1.5 py-0.5 text-[10px] font-mono"
                  :class="overview.system_storage.swap_active ? 'bg-emerald-500/15 text-emerald-300' : 'bg-amber-500/15 text-amber-300'"
                >
                  {{ overview.system_storage.swap_active ? 'Active' : 'Inactive' }}
                </span>
              </div>
              <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden">
                <div
                  class="h-full bg-amber-400"
                  :style="{ width: `${overview.system_storage.swap_total_bytes ? Math.min(100, Math.max(2, (overview.system_storage.swap_used_bytes * 100) / overview.system_storage.swap_total_bytes)) : 0}%` }"
                />
              </div>
              <div class="flex items-center justify-between text-[11px] font-mono text-slate-400">
                <span>Used: {{ formatSize(overview.system_storage.swap_used_bytes) }}</span>
                <span>Total: {{ formatSize(overview.system_storage.swap_total_bytes) }}</span>
                <span>Free: {{ formatSize(overview.system_storage.swap_free_bytes) }}</span>
              </div>
            </div>
          </div>
        </div>

        <!-- Task Schedule Table -->
        <div class="rounded-2xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
          <div class="flex items-center justify-between">
            <h3 class="text-sm font-semibold text-slate-200">Task Schedule</h3>
            <button type="button" class="text-[11px] text-sky-400 hover:underline" @click="openSettingsModal('scrub')">Configure schedule</button>
          </div>
          <div class="overflow-x-auto">
            <table class="w-full text-left text-xs">
              <thead class="border-b border-slate-800 text-[11px] text-slate-400">
                <tr>
                  <th class="py-2 pr-4 font-medium">Task Type</th>
                  <th class="py-2 pr-4 font-medium">Target</th>
                  <th class="py-2 pr-4 font-medium">Status</th>
                  <th class="py-2 font-medium">Next Run Time</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/60">
                <tr>
                  <td class="py-2.5 pr-4 font-medium text-slate-200">Data Scrubbing</td>
                  <td class="py-2.5 pr-4 text-slate-300">
                    {{ (overview?.pools || []).map((p) => p.name).join(', ') || 'All Storage Pools' }}
                  </td>
                  <td class="py-2.5 pr-4">
                    <span
                      class="rounded px-1.5 py-0.5 text-[10px] font-medium"
                      :class="overview?.settings?.scrub_schedule?.enabled ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'"
                    >
                      {{
                        overview?.volumes.some((v) => v.scrub_state === 'running')
                          ? 'Running'
                          : overview?.settings?.scrub_schedule?.enabled
                            ? 'Ready (' + overview.settings.scrub_schedule.frequency + ')'
                            : 'Manual Only'
                      }}
                    </span>
                  </td>
                  <td class="py-2.5 font-mono text-slate-300">
                    {{ overview?.settings?.scrub_schedule?.enabled ? (overview.settings.scrub_schedule.next_run || 'Scheduled') : '-' }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <!-- 2. STORAGE TAB (Hierarchical Pool + Volume Cards & Toolbars) -->
      <section v-else-if="activeSection === 'storage' && overview" class="space-y-4">
        <!-- Storage Action Toolbar -->
        <div class="flex flex-wrap items-center gap-2 rounded-xl border border-slate-800 bg-slate-900/80 p-2.5">
          <div class="relative">
            <ActionButton variant="primary" :loading="busyAction === 'create-pool' || busyAction === 'create-vol'" @click.stop="showCreateMenu = !showCreateMenu">
              <Plus class="h-3.5 w-3.5" /> Create <ChevronDown class="h-3 w-3" />
            </ActionButton>
            <div
              v-if="showCreateMenu"
              class="absolute left-0 mt-1.5 z-30 w-48 rounded-xl border border-slate-700 bg-slate-900 p-1 shadow-2xl"
              @click.stop
            >
              <button type="button" class="w-full rounded-lg px-3 py-2 text-left hover:bg-slate-800 text-slate-200" @click="openCreatePoolModal">
                Create Storage Pool
              </button>
              <button type="button" class="w-full rounded-lg px-3 py-2 text-left hover:bg-slate-800 text-slate-200" @click="openCreateVolumeModal()">
                Create Volume
              </button>
            </div>
          </div>

          <ActionButton @click="openSettingsModal('scrub')">Schedule Data Scrubbing</ActionButton>
          <ActionButton @click="openHotSparePage()">Hot Spare</ActionButton>
          <ActionButton @click="openSettingsModal('global')"><SlidersHorizontal class="h-3.5 w-3.5" /> Global Settings</ActionButton>
        </div>

        <div v-if="overview !== null && !postMutationRefreshing && overview.pools.length === 0" class="rounded-2xl border border-dashed border-slate-700 bg-slate-900/40 p-10 text-center space-y-3">
          <Database class="h-10 w-10 text-slate-600 mx-auto" />
          <div class="text-sm font-medium text-slate-300">No Storage Pools Created Yet</div>
          <p class="text-xs text-slate-400 max-w-md mx-auto">
            Create an encrypted PUQ-HR1, RAID 1/5/6/10, or Basic pool. Volumes are strictly Btrfs over mandatory LUKS2 with 128 MiB HA DRBD metadata reserved.
          </p>
          <ActionButton variant="primary" @click="openCreatePoolModal"><Plus class="h-3.5 w-3.5" /> Create First Pool</ActionButton>
        </div>

        <!-- Hierarchical Collapsible Pool Cards -->
        <div
          v-for="pool in overview?.pools || []"
          :key="pool.id"
          class="rounded-2xl border bg-slate-900/80 transition"
          :class="selectedPoolFocus === pool.id ? 'border-sky-500/50' : 'border-slate-800'"
        >
          <!-- Pool Header -->
          <div
            class="flex flex-wrap items-center justify-between gap-4 p-4 cursor-pointer hover:bg-slate-800/30"
            :class="expandedPools[pool.id] ? 'rounded-t-2xl' : 'rounded-2xl'"
            @click="expandedPools[pool.id] = !expandedPools[pool.id]"
          >
            <div class="flex items-center gap-3">
              <div class="relative flex h-10 w-10 items-center justify-center rounded-xl bg-slate-800 border border-slate-700 text-sky-300">
                <Database class="h-5 w-5" />
                <span
                  class="absolute -bottom-1 -right-1 flex h-4 w-4 items-center justify-center rounded-full text-[9px] font-bold text-white"
                  :class="
                    pool.health_status === 'crashed' || (pool.health_status === 'degraded' && !isPoolFullyRepairing(pool))
                      ? 'bg-rose-500'
                      : pool.active_job?.busy
                        ? 'bg-[#0077e6]'
                        : 'bg-emerald-500'
                  "
                >
                  <PuqLoader v-if="pool.active_job?.busy && pool.health_status !== 'crashed' && (pool.health_status !== 'degraded' || isPoolFullyRepairing(pool))" variant="spinner" class="h-2.5 w-2.5" />
                  <template v-else-if="pool.health_status === 'crashed' || (pool.health_status === 'degraded' && !isPoolFullyRepairing(pool))">!</template>
                  <template v-else>&#10003;</template>
                </span>
              </div>
              <div>
                <div class="font-semibold text-sm text-slate-100">{{ pool.name }}</div>
                <div
                  v-if="pool.health_status === 'crashed' || (pool.health_status === 'degraded' && !isPoolFullyRepairing(pool))"
                  class="text-[11px] font-semibold text-rose-400 flex items-center gap-1.5"
                >
                  <span>{{ pool.health_status === 'crashed' ? 'Crashed' : 'Degraded' }}</span>
                  <span v-if="(pool.unassigned_missing_drives ?? pool.insufficient_drives) > 0" class="font-normal text-rose-300/90">
                    (Missing drives: {{ pool.unassigned_missing_drives ?? pool.insufficient_drives }})
                  </span>
                </div>
                <div v-if="pool.active_job?.busy" class="mt-0.5 space-y-1">
                  <div class="text-[11px] font-medium text-[#0077e6] flex items-center gap-2">
                    <PuqLoader variant="wave" class="h-4 w-4 shrink-0" />
                    <span>
                      {{ pool.active_job.label }}... {{ pool.active_job.percent.toFixed(1) }}%
                      <template v-if="pool.active_job.total_steps && pool.active_job.total_steps > 1">
                        (Step: {{ pool.active_job.step }}/{{ pool.active_job.total_steps }})
                      </template>
                      <template v-if="pool.active_job.eta_text">
                        ({{ pool.active_job.eta_text }})
                      </template>
                    </span>
                    <span v-if="pool.active_job.speed_kbps || pool.active_job.speed" class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ formatStorageSpeed(pool.active_job.speed_kbps, pool.active_job.speed) }}</span>
                  </div>
                  <div class="h-1.5 w-64 max-w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                    <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.max(4, pool.active_job.percent)}%` }" />
                  </div>
                </div>
                <div
                  v-else-if="pool.health_status !== 'degraded' && pool.health_status !== 'crashed'"
                  class="text-[11px] font-medium"
                  :class="pool.state === 'healthy' ? 'text-emerald-400' : 'text-[#0077e6]'"
                >
                  {{ poolStateLabel(pool) }}
                </div>
              </div>
            </div>

            <div class="flex items-center gap-3 ml-auto">
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-[11px] font-semibold text-sky-300 hover:bg-sky-500/20 cursor-pointer"
                title="View graphical RAID layer & drive slice layout"
                @click.stop="topologyPool = pool"
              >
                <Layers class="h-3.5 w-3.5" />
                <span>RAID Layout</span>
              </button>
              <div class="text-right font-mono text-xs">
                <span class="text-sky-300 font-semibold">{{ formatSize(poolAllocatedBytes(pool)) }} allocated</span>
                <span class="text-slate-500"> | </span>
                <span class="text-slate-400">{{ formatSize(pool.vg_free_bytes) }} free</span>
              </div>

              <div class="relative" @click.stop>
                <button
                  type="button"
                  class="rounded-lg border border-slate-700/70 bg-slate-800/70 p-1.5 text-slate-300 hover:bg-slate-700"
                  @click="openPoolMenu = openPoolMenu === pool.id ? null : pool.id"
                >
                  <MoreHorizontal class="h-4 w-4" />
                </button>
                <div
                  v-if="openPoolMenu === pool.id"
                  class="absolute right-0 mt-1.5 z-30 w-52 rounded-xl border border-slate-700 bg-slate-900 p-1 shadow-2xl text-xs"
                >
                  <button
                    v-if="pool.health_status === 'degraded'"
                    type="button"
                    :disabled="!pool.can_repair || Boolean(pool.active_job?.busy)"
                    :title="pool.active_job?.busy ? 'Pool is currently rebuilding' : !pool.can_repair ? 'Add or activate an initialized replacement drive first' : ''"
                    class="w-full rounded-lg px-3 py-1.5 text-left font-semibold text-sky-300 hover:bg-sky-500/15 disabled:opacity-45 cursor-pointer flex items-center gap-2"
                    @click="openRepairModal(pool)"
                  >
                    <Wrench class="h-3.5 w-3.5" /> Repair
                  </button>
                  <button
                    type="button"
                    :disabled="Boolean(pool.active_job?.busy) || pool.health_status === 'degraded' || pool.health_status === 'crashed'"
                    class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 disabled:opacity-45 cursor-pointer"
                    @click="openAddDriveModal(pool)"
                  >
                    Add Drive
                  </button>
                  <button
                    type="button"
                    :disabled="Boolean(pool.active_job?.busy) || ['basic', 'raid0', 'jbod'].includes(pool.raid_type)"
                    class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 disabled:opacity-45 cursor-pointer"
                    @click="openReplaceDriveModal(pool)"
                  >
                    Replace Drive
                  </button>
                  <button
                    type="button"
                    :disabled="Boolean(pool.active_job?.busy) || pool.health_status === 'degraded' || pool.health_status === 'crashed' || !(pool.allowed_raid_targets?.length)"
                    class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 disabled:opacity-45 cursor-pointer"
                    @click="openChangeRAIDModal(pool)"
                  >
                    Change RAID Type
                  </button>
                  <button
                    v-if="pool.can_expand_capacity && (pool.expandable_bytes ?? 0) > 0"
                    type="button"
                    :disabled="Boolean(pool.active_job?.busy) || pool.health_status !== 'healthy'"
                    class="w-full rounded-lg px-3 py-1.5 text-left font-semibold text-emerald-300 hover:bg-emerald-500/15 disabled:opacity-45 cursor-pointer"
                    @click="expandPoolCapacity(pool)"
                  >
                    Expand Capacity (+{{ formatSize(pool.expandable_bytes ?? 0) }})
                  </button>
                  <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 cursor-pointer" @click="openCreateVolumeModal(pool)">Create Volume</button>
                  <button
                    type="button"
                    :disabled="Boolean(pool.active_job?.busy) || pool.health_status === 'degraded' || pool.health_status === 'crashed'"
                    :title="pool.health_status === 'degraded' ? 'Data Scrubbing is unavailable while pool is degraded' : pool.active_job?.busy ? 'Unable to run data scrubbing because the storage pool is busy' : ''"
                    class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 disabled:opacity-45 cursor-pointer"
                    @click="triggerPoolScrub(pool)"
                  >
                    Run Data Scrubbing
                  </button>
                  <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 cursor-pointer" @click="openPoolSettings(pool)">Settings</button>
                  <div class="my-1 border-t border-slate-800" />
                  <button
                    type="button"
                    class="w-full rounded-lg px-3 py-1.5 text-left text-rose-300 hover:bg-rose-500/15 cursor-pointer"
                    @click="openPoolMenu = null; openRemoveStorageModal({ kind: 'pool', id: pool.id, name: pool.name, childVolumes: poolVolumes(pool.id).map((v) => v.name) })"
                  >
                    Remove Pool
                  </button>
                </div>
              </div>

              <ChevronDown v-if="expandedPools[pool.id]" class="h-4 w-4 text-slate-400" />
              <ChevronRight v-else class="h-4 w-4 text-slate-400" />
            </div>
          </div>

          <!-- Expanded Pool Details + Nested Volumes -->
          <div v-if="expandedPools[pool.id]" class="border-t border-slate-800/80 p-4 space-y-4">
            <div v-for="cache in cachesForPool(pool.id)" :key="cache.id" class="rounded-xl border border-violet-500/30 bg-violet-500/5 p-3 space-y-2">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="text-xs font-semibold text-violet-300">{{ cacheGroupLabel(pool.id, cache.id) }}</div>
                <span class="text-[11px] font-medium" :class="cache.status === 'Healthy' ? 'text-emerald-300' : 'text-amber-300'">
                  {{ cache.status }}<span v-if="cache.state && cache.state !== 'healthy'"> · {{ storageStateLabel(cache.state) }}</span>
                </span>
              </div>
              <div v-if="cache.active_job?.busy" class="rounded-lg border border-sky-500/30 bg-sky-500/5 p-2 space-y-1">
                <div class="flex items-center justify-between gap-2 text-[11px] font-medium text-sky-300">
                  <span class="inline-flex items-center gap-1.5"><PuqLoader variant="spinner" class="h-3 w-3" /> {{ cache.active_job.label }}... {{ cache.active_job.percent.toFixed(1) }}%</span>
                  <span v-if="cache.active_job.eta_text" class="font-mono text-[10px]">{{ cache.active_job.eta_text }}</span>
                </div>
                <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden">
                  <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.max(3, cache.active_job.percent)}%` }" />
                </div>
              </div>
              <div v-if="cache.message" class="rounded-lg border border-amber-500/30 bg-amber-500/10 px-2 py-1.5 text-[11px] text-amber-200">{{ cache.message }}</div>
              <div class="grid gap-1 text-[11px] sm:grid-cols-2">
                <div class="flex justify-between gap-3"><span class="text-slate-400">Cache RAID type</span><span class="font-mono text-slate-200">{{ cache.raid_type }}</span></div>
                <div class="flex justify-between gap-3"><span class="text-slate-400">Cache size</span><span class="font-mono text-slate-200">{{ formatSize(cache.size_bytes) }} allocated</span></div>
              </div>
              <div class="overflow-x-auto rounded-lg border border-slate-800">
                <table class="w-full text-left text-[11px]">
                  <thead class="puq-table-head"><tr><th class="px-2 py-1.5">Device</th><th class="px-2 py-1.5">Drive ID / Type</th><th class="px-2 py-1.5">Drive Size</th><th class="px-2 py-1.5">Allocation Role</th><th class="px-2 py-1.5">Drive Status</th></tr></thead>
                  <tbody class="divide-y divide-slate-800/70">
                    <tr v-for="dev in (cache.disks ?? [])" :key="dev">
                      <td class="px-2 py-1.5 font-mono text-slate-300">{{ driveLabelForDev(dev) }}</td>
                      <td class="px-2 py-1.5 text-slate-300">{{ diskByPath(dev)?.bus_type || 'SATA' }} {{ diskByPath(dev)?.media_type || 'SSD' }}</td>
                      <td class="px-2 py-1.5 font-mono text-slate-300">{{ formatSize(diskByPath(dev)?.size_bytes || 0) }}</td>
                      <td class="px-2 py-1.5 text-slate-300">{{ cacheGroupLabel(pool.id, cache.id) }}</td>
                      <td class="px-2 py-1.5" :class="cache.status === 'Healthy' ? 'text-emerald-300' : 'text-amber-300'">{{ cache.status }}<span v-if="cache.state && cache.state !== 'healthy'"> · {{ storageStateLabel(cache.state) }}</span></td>
                    </tr>
                    <tr v-for="i in cache.missing_slots || 0" :key="`cache-missing-${cache.id}-${i}`" class="bg-rose-500/5">
                      <td class="px-2 py-1.5 font-mono text-rose-300">Empty cache slot</td>
                      <td class="px-2 py-1.5 text-slate-500">Missing SSD</td>
                      <td class="px-2 py-1.5 font-mono text-slate-500">—</td>
                      <td class="px-2 py-1.5 text-slate-500">{{ cacheGroupLabel(pool.id, cache.id) }}</td>
                      <td class="px-2 py-1.5 font-medium text-rose-400">Missing / Disconnected</td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <div class="rounded-lg border border-amber-500/30 bg-amber-500/5 p-2.5 space-y-1.5">
                <div class="text-[11px] font-semibold text-amber-300">Available Cache Hot Spare Drives</div>
                <div v-if="!cacheSupportsHotSpare(cache)" class="text-[11px] text-slate-500">
                  Not applicable for Read-only RAID 0 cache (no drive fault tolerance).
                </div>
                <div v-else-if="compatibleSparesForCache(cache).length === 0" class="text-[11px] text-slate-500">
                  No compatible SSD/NVMe Hot Spare assigned (requires ≥ {{ formatSize(cacheRequiredSpareBytes(cache)) }} usable space). Assign a Hot Spare for this cache or use Repair Cache to select a free SSD.
                </div>
                <div v-else class="overflow-x-auto rounded-lg border border-slate-800">
                  <table class="w-full text-left text-[11px]">
                    <thead class="puq-table-head"><tr><th class="px-2 py-1.5">Device</th><th class="px-2 py-1.5">Drive Type</th><th class="px-2 py-1.5">Interface</th><th class="px-2 py-1.5">Drive Size</th><th class="px-2 py-1.5">Status</th></tr></thead>
                    <tbody class="divide-y divide-slate-800/70">
                      <tr v-for="hs in compatibleSparesForCache(cache)" :key="`cache-spare-${cache.id}-${hs.disk_dev}`">
                        <td class="px-2 py-1.5 font-mono text-slate-300">{{ driveLabelForDev(hs.disk_dev, hs.disk_name) }}</td>
                        <td class="px-2 py-1.5 text-slate-300">{{ hs.media_type || 'SSD' }}</td>
                        <td class="px-2 py-1.5 text-slate-300">{{ hs.bus_type || 'SATA' }}</td>
                        <td class="px-2 py-1.5 font-mono text-slate-300">{{ formatSize(hs.size_bytes || hs.available_bytes) }}</td>
                        <td class="px-2 py-1.5 text-emerald-300">{{ hs.status }}</td>
                      </tr>
                    </tbody>
                  </table>
                </div>
              </div>
            </div>
            <!-- Expandable Pool Capacity Banner -->
            <div
              v-if="pool.can_expand_capacity && (pool.expandable_bytes ?? 0) > 0 && pool.health_status === 'healthy' && !pool.active_job?.busy"
              class="rounded-xl border border-emerald-500/35 bg-emerald-500/10 p-3.5 text-xs flex flex-wrap items-center justify-between gap-3"
            >
              <div class="space-y-0.5">
                <div class="font-semibold text-emerald-300">Unallocated Pool Capacity Available (+{{ formatSize(pool.expandable_bytes ?? 0) }})</div>
                <div class="text-slate-300 text-[11px]">
                  Member drives have additional space available for online RAID expansion without downtime.
                </div>
              </div>
              <ActionButton
                variant="emerald"
                size="xs"
                :loading="busyAction === `expand-pool-${pool.id}`"
                @click.stop="expandPoolCapacity(pool)"
              >
                Expand Pool (+{{ formatSize(pool.expandable_bytes ?? 0) }})
              </ActionButton>
            </div>
            <!-- Suggestion Box for Degraded / Crashed Pool (#143-#150) -->
            <div
              v-if="pool.health_status === 'degraded' || pool.health_status === 'crashed'"
              class="rounded-xl border p-3.5 text-xs space-y-1.5"
              :class="isPoolFullyRepairing(pool) ? 'border-sky-500/35 bg-sky-500/10' : 'border-amber-500/40 bg-amber-500/10'"
            >
              <div
                class="font-semibold flex items-center gap-2"
                :class="isPoolFullyRepairing(pool) ? 'text-sky-300' : 'text-amber-300'"
              >
                <PuqLoader v-if="isPoolFullyRepairing(pool)" variant="spinner" class="h-4 w-4 shrink-0" />
                <AlertTriangle v-else class="h-4 w-4 text-rose-400 shrink-0" />
                <span>{{ isPoolFullyRepairing(pool) ? 'Automatic Recovery in Progress' : 'Suggestion' }}</span>
              </div>
              <div class="text-slate-200 leading-relaxed">
                <template v-if="isPoolFullyRepairing(pool)">
                  <span>Automatic / background RAID recovery is rebuilding redundancy across all replaced slots; volumes and services remain fully online.</span>
                </template>
                <template v-else>
                  <span>{{ pool.health_summary }} </span>
                  <template v-if="pool.can_repair && !pool.active_job?.busy">
                    To resolve the issue,
                    <button
                      type="button"
                      class="text-sky-300 underline font-semibold hover:text-sky-200 cursor-pointer"
                      @click.stop="openRepairModal(pool)"
                    >repair</button>
                    this storage pool now.
                  </template>
                  <span v-else-if="pool.active_job?.busy" class="text-sky-300 font-medium">
                    Recovery is currently running in the background; health will remain Degraded until 100% completion.
                  </span>
                  <span v-else-if="pool.min_repair_disk_bytes" class="text-amber-200/90">
                    Insert or activate an initialized replacement drive (&ge; {{ formatSize(pool.min_repair_disk_bytes) }}) to enable repair.
                  </span>
                </template>
              </div>
            </div>

            <div class="rounded-xl border border-slate-800/90 bg-slate-950/60 p-4 space-y-4">
              <!-- Info Grid -->
              <div class="space-y-1.5">
                <div class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">Info</div>
                <div class="grid grid-cols-1 md:grid-cols-2 gap-y-1.5 gap-x-6 text-xs">
                  <div class="flex justify-between gap-4"><span class="text-slate-400">RAID type:</span><span class="text-slate-200 text-right">{{ formatRAIDLabel(pool.raid_type) }}</span></div>
                  <div class="flex justify-between gap-4"><span class="text-slate-400">Total capacity:</span><span class="font-mono text-slate-200">{{ formatSize(pool.vg_total_bytes || pool.total_usable_bytes) }}</span></div>
                  <div class="flex justify-between gap-4"><span class="text-slate-400">Encryption:</span><span class="font-mono text-emerald-300">Mandatory LUKS2 (VG {{ pool.vg_name }})</span></div>
                  <div class="flex justify-between gap-4"><span class="text-slate-400">HA Reserve:</span><span class="font-mono text-slate-300">{{ formatSize(pool.drbd_reserve_bytes) }} DRBD reserve (free: {{ formatSize(pool.vg_free_bytes) }})</span></div>
                  <div v-if="pool.insufficient_drives > 0" class="flex justify-between gap-4"><span class="text-slate-400">Insufficient number of drives:</span><span class="font-mono font-semibold text-rose-400">{{ pool.insufficient_drives }} (remaining fault tolerance: {{ pool.remaining_tolerance }})</span></div>
                  <div v-if="pool.description" class="flex justify-between gap-4"><span class="text-slate-400">Description:</span><span class="text-slate-200 truncate">{{ pool.description }}</span></div>
                  <div class="flex justify-between gap-4"><span class="text-slate-400">Stripe cache size:</span><span class="text-slate-200">{{ pool.stripe_cache_size === 'smaller' ? 'Smaller (1024)' : 'Default (4096)' }}</span></div>
                  <div class="flex justify-between gap-4"><span class="text-slate-400">LUKS2 TRIM / Discard:</span><span class="text-slate-200">{{ pool.allow_discards ? 'Enabled (discard=async)' : 'Disabled' }}</span></div>
                </div>
              </div>

              <!-- Data Scrubbing Section -->
              <div class="border-t border-slate-800/80 pt-3 space-y-2">
                <div class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">Data Scrubbing</div>
                <div class="grid grid-cols-1 md:grid-cols-2 gap-2 items-center">
                  <div class="text-slate-400">Status:</div>
                  <div class="flex flex-wrap items-center gap-3">
                    <span class="text-slate-200">
                      {{ overview?.settings?.scrub_schedule?.enabled ? `Scheduled (${overview.settings.scrub_schedule.next_run})` : 'Manual / On-demand' }}
                    </span>
                    <ActionButton
                      variant="secondary"
                      size="xs"
                      :disabled="Boolean(pool.active_job?.busy) || pool.health_status === 'degraded' || pool.health_status === 'crashed'"
                      :title="pool.health_status === 'degraded' ? 'Data Scrubbing is unavailable while storage pool is degraded' : pool.active_job?.busy ? 'Unable to run data scrubbing because the storage pool is busy' : ''"
                      :loading="busyAction === `scrub-pool-${pool.id}`"
                      @click="triggerPoolScrub(pool)"
                    >
                      <Sparkles class="h-3 w-3 text-amber-300" /> Run Now
                    </ActionButton>
                  </div>
                  <div class="text-slate-400">Completed on:</div>
                  <div class="font-mono text-slate-300">
                    {{ pool.last_scrub_at ? formatTimestamp(pool.last_scrub_at) : 'Never' }}
                    <span v-if="pool.last_scrub_result" class="text-[11px] text-emerald-300 block">{{ pool.last_scrub_result }}</span>
                  </div>
                </div>
              </div>

              <!-- Drive Info Table inside Pool -->
              <div class="border-t border-slate-800/80 pt-3 space-y-2">
                <div class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">Drive Info</div>
                <div class="overflow-x-auto rounded-lg border border-slate-800">
                  <table class="w-full text-left text-xs">
                    <thead class="puq-table-head text-[11px]">
                      <tr>
                        <th class="px-3 py-2 font-medium">Device</th>
                        <th class="px-3 py-2 font-medium">Drive ID / Type</th>
                        <th class="px-3 py-2 font-medium">Drive Size</th>
                        <th class="px-3 py-2 font-medium">Allocation Role</th>
                        <th class="px-3 py-2 font-medium">Drive Status</th>
                      </tr>
                    </thead>
                    <tbody class="divide-y divide-slate-800/70">
                      <tr v-for="d in poolDrives(pool)" :key="d.name" class="hover:bg-slate-800/30">
                        <td class="px-3 py-2 font-mono text-slate-200">{{ driveLabel(d) }}</td>
                        <td class="px-3 py-2 text-slate-300">{{ d.bus_type || 'SATA' }} {{ d.media_type }}</td>
                        <td class="px-3 py-2 font-mono text-slate-200">{{ formatSize(d.size_bytes) }}</td>
                        <td class="px-3 py-2 text-slate-300">{{ d.allocation_role }}</td>
                        <td
                          class="px-3 py-2 font-medium"
                          :class="
                            d.status === 'Deactivated' || (pool.degraded_drives || []).includes(d.dev_path)
                              ? 'text-rose-400'
                              : isPoolDriveRebuilding(pool, d.dev_path)
                                ? 'text-sky-300'
                                : 'text-emerald-400'
                          "
                        >
                          <template v-if="d.status === 'Deactivated' || (pool.degraded_drives || []).includes(d.dev_path)">
                            {{ d.status !== 'Deactivated' ? 'Degraded / Missing' : d.status }}
                          </template>
                          <span v-else-if="isPoolDriveRebuilding(pool, d.dev_path)" class="inline-flex items-center gap-1.5">
                            <PuqLoader variant="spinner" class="h-3 w-3 shrink-0" />
                            <span>Rebuilding</span>
                          </span>
                          <template v-else>{{ d.status }}</template>
                        </td>
                      </tr>
                      <tr v-for="dev in poolDisconnectedSlots(pool)" :key="`missing-${dev}`" class="bg-rose-500/5">
                        <td class="px-3 py-2 font-mono text-rose-300">{{ missingDriveLabel(dev) }}</td>
                        <td class="px-3 py-2 text-slate-500">Empty drive slot</td>
                        <td class="px-3 py-2 font-mono text-slate-500">—</td>
                        <td class="px-3 py-2 text-slate-500">{{ pool.name }}</td>
                        <td class="px-3 py-2 font-medium text-rose-400">Missing / Disconnected</td>
                      </tr>
                      <tr v-for="i in extraMissingSlots(pool)" :key="`empty-${i}`" class="bg-rose-500/5">
                        <td class="px-3 py-2 font-mono text-rose-300">Empty drive slot</td>
                        <td class="px-3 py-2 text-slate-500">Empty drive slot</td>
                        <td class="px-3 py-2 font-mono text-slate-500">—</td>
                        <td class="px-3 py-2 text-slate-500">{{ pool.name }}</td>
                        <td class="px-3 py-2 font-medium text-rose-400">Missing</td>
                      </tr>
                    </tbody>
                  </table>
                </div>
            <div v-if="compatibleSparesForPool(pool).length" class="rounded-xl border border-amber-500/30 bg-amber-500/5 p-3 space-y-2">
              <div class="text-xs font-semibold text-amber-300">Available Hot Spare Drives</div>
              <div class="overflow-x-auto rounded-lg border border-slate-800">
                <table class="w-full text-left text-[11px]">
                  <thead class="puq-table-head"><tr><th class="px-2 py-1.5">Device</th><th class="px-2 py-1.5">Drive Type</th><th class="px-2 py-1.5">Interface</th><th class="px-2 py-1.5">Drive Size</th><th class="px-2 py-1.5">Status</th></tr></thead>
                  <tbody class="divide-y divide-slate-800/70">
                    <tr v-for="hs in compatibleSparesForPool(pool)" :key="hs.disk_dev">
                      <td class="px-2 py-1.5 font-mono text-slate-300">{{ driveLabelForDev(hs.disk_dev, hs.disk_name) }}</td>
                      <td class="px-2 py-1.5 text-slate-300">{{ diskByPath(hs.disk_dev)?.media_type || hs.media_type || 'HDD' }}</td>
                      <td class="px-2 py-1.5 text-slate-300">{{ diskByPath(hs.disk_dev)?.bus_type || hs.bus_type || 'SATA' }}</td>
                      <td class="px-2 py-1.5 font-mono text-slate-300">{{ formatSize(hs.size_bytes || hs.available_bytes) }}</td>
                      <td class="px-2 py-1.5 text-emerald-300">{{ hs.status }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
              </div>
            </div>

            <!-- Nested Volumes under Pool -->
            <div class="space-y-2.5 pl-4 border-l-2 border-slate-800">
              <div
                v-for="vol in poolVolumes(pool.id)"
                :key="vol.id"
                class="rounded-xl border border-slate-800 bg-slate-950/75"
              >
                <div
                  class="flex flex-wrap items-center justify-between gap-4 p-3.5 cursor-pointer hover:bg-slate-800/25"
                  :class="expandedVols[vol.id] ? 'rounded-t-xl' : 'rounded-xl'"
                  @click="expandedVols[vol.id] = !expandedVols[vol.id]"
                >
                  <div class="flex items-center gap-3">
                    <div class="relative flex h-9 w-9 items-center justify-center rounded-lg bg-slate-800 border border-slate-700 text-sky-300">
                      <Box class="h-4 w-4" />
                      <span
                        class="absolute -bottom-1 -right-1 flex h-3.5 w-3.5 items-center justify-center rounded-full text-[9px] font-bold text-white"
                        :class="
                          vol.pool_health_status === 'crashed' || vol.state === 'critical'
                            ? 'bg-rose-500'
                            : vol.expanding || vol.active_job?.busy
                              ? 'bg-[#0077e6]'
                              : vol.mounted
                                ? 'bg-emerald-500'
                                : 'bg-amber-500'
                        "
                      >
                        <PuqLoader v-if="(vol.expanding || vol.active_job?.busy) && vol.pool_health_status !== 'crashed' && vol.state !== 'critical'" variant="spinner" class="h-2.5 w-2.5" />
                        <template v-else-if="vol.pool_health_status === 'crashed' || vol.state === 'critical'">!</template>
                        <template v-else>&#10003;</template>
                      </span>
                    </div>
                    <div>
                      <div class="font-semibold text-slate-100 flex items-center gap-2">
                        <span>{{ vol.name }}</span>
                        <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] font-mono text-sky-300">LUKS2 + Btrfs</span>
                        <span v-if="vol.low_capacity_warning" class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-400">Low Capacity</span>
                      </div>
                      <div class="flex flex-wrap items-center gap-2 text-[11px] font-medium">
                        <span
                          :class="
                            vol.pool_health_status === 'crashed' || vol.state === 'critical'
                              ? 'text-rose-400'
                              : vol.mounted
                                ? 'text-emerald-400'
                                : 'text-amber-300'
                          "
                        >
                          {{ volumeStateLabel(vol) }}
                        </span>
                        <span v-if="vol.expanding" class="text-[#0077e6] inline-flex items-center gap-1.5">
                          <PuqLoader variant="wave" class="h-4 w-4" /> Expanding file system...
                        </span>
                        <span v-else-if="vol.active_job?.busy" class="text-[#0077e6] inline-flex items-center gap-1.5">
                          <PuqLoader variant="wave" class="h-4 w-4" /> {{ vol.active_job.label }}... {{ vol.active_job.percent.toFixed(1) }}%
                        </span>
                      </div>
                    </div>
                  </div>

                  <div class="flex items-center gap-3 ml-auto">
                    <div class="w-44 space-y-1">
                      <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden">
                        <div
                          class="h-full bg-sky-500 transition-all"
                          :style="{ width: `${vol.total_bytes ? Math.max(3, (vol.used_bytes * 100) / vol.total_bytes) : 3}%` }"
                        />
                      </div>
                      <div class="text-[11px] font-mono text-slate-400 text-right">
                        <span class="text-sky-300">{{ formatSize(vol.used_bytes) }}</span> | {{ formatSize(vol.free_bytes) }} free
                      </div>
                    </div>

                    <div class="relative" @click.stop>
                      <button
                        type="button"
                        class="rounded-lg border border-slate-700/70 bg-slate-800/70 p-1.5 text-slate-300 hover:bg-slate-700"
                        @click="openVolMenu = openVolMenu === vol.id ? null : vol.id"
                      >
                        <MoreHorizontal class="h-4 w-4" />
                      </button>
                      <div
                        v-if="openVolMenu === vol.id"
                        class="absolute right-0 mt-1.5 z-30 w-56 rounded-xl border border-slate-700 bg-slate-900 p-1 shadow-2xl text-xs"
                      >
                        <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="openUsageDetails(vol)">Usage Details</button>
                        <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="openVolumeBenchmarkModal(vol)">Benchmark</button>
                        <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="openVolumeDedupModal(vol)">Data Deduplication</button>
                        <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="triggerVolumeDefrag(vol)">File System Defragmentation</button>
                        <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="expandVolumeMax(vol)">Expand Max Capacity</button>
                        <button
                          type="button"
                          :disabled="vol.pool_health_status === 'crashed' || vol.state === 'critical' || Boolean(vol.active_job?.busy)"
                          class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 disabled:opacity-45"
                          @click="triggerVolumeScrub(vol)"
                        >Data Scrubbing</button>
                        <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="openVolumeSettings(vol)">Settings</button>
                        <div class="my-1 border-t border-slate-800" />
                        <button
                          type="button"
                          class="w-full rounded-lg px-3 py-1.5 text-left text-rose-300 hover:bg-rose-500/15"
                          @click="openVolMenu = null; openRemoveStorageModal({ kind: 'volume', id: vol.id, name: vol.name })"
                        >
                          Remove
                        </button>
                      </div>
                    </div>

                    <ChevronDown v-if="expandedVols[vol.id]" class="h-4 w-4 text-slate-400" />
                    <ChevronRight v-else class="h-4 w-4 text-slate-400" />
                  </div>
                </div>

                <!-- Expanded Volume Info -->
                <div v-if="expandedVols[vol.id]" class="border-t border-slate-800/70 px-4 py-3 space-y-2.5 bg-slate-900/40">
                  <div v-if="!vol.mounted" class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200 flex flex-wrap items-center justify-between gap-3">
                    <div class="max-w-2xl">
                      <div class="font-semibold">Volume is locked (not mounted)</div>
                      <div class="text-[11px] text-amber-200/85">The encrypted LUKS2 volume is not active. This can happen after a disk failure, cache repair, or interrupted unlock. Click Unlock &amp; Mount to open LUKS2 with the master key and mount Btrfs.</div>
                    </div>
                    <ActionButton size="xs" variant="primary" :loading="busyAction === `mount-${vol.id}`" @click="mountVolume(vol)">Unlock &amp; Mount</ActionButton>
                    <div v-if="volumeActionErrors[vol.id]" class="w-full rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-[11px] text-rose-200 break-words">{{ volumeActionErrors[vol.id] }}</div>
                  </div>
                  <div class="grid grid-cols-1 md:grid-cols-2 gap-2 text-xs">
                    <div class="flex justify-between gap-4"><span class="text-slate-400">File system:</span><span class="font-mono text-slate-200">Btrfs ({{ vol.mount_path }})</span></div>
                    <div class="flex justify-between gap-4"><span class="text-slate-400">Total capacity:</span><span class="font-mono text-slate-200">{{ formatSize(vol.total_bytes || vol.size_bytes) }}</span></div>
                    <div class="flex justify-between gap-4"><span class="text-slate-400">Encryption:</span><span class="font-mono text-emerald-300">LUKS2 (/dev/mapper/{{ vol.mapper_name }})</span></div>
                    <div class="flex justify-between gap-4"><span class="text-slate-400">Last Scrub:</span><span class="font-mono text-slate-300">{{ vol.last_scrub_at ? formatTimestamp(vol.last_scrub_at) : 'Never' }}</span></div>
                    <div
                      v-if="vol.scrub_recommended"
                      class="col-span-full flex items-center justify-between gap-3 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-200"
                    >
                      <span>
                        Data Scrub recommended: SSD writeback cache was forcefully discarded{{ vol.unclean_cache_discard_at ? ` on ${formatTimestamp(vol.unclean_cache_discard_at)}` : '' }}.
                      </span>
                      <ActionButton
                        size="xs"
                        variant="secondary"
                        :disabled="vol.scrub_state === 'running'"
                        @click="triggerVolumeScrub(vol)"
                      >
                        Run Scrub
                      </ActionButton>
                    </div>
                    <div class="flex justify-between gap-4"><span class="text-slate-400">File Access Time:</span><span class="font-mono text-slate-200">{{ vol.atime_mode || 'noatime' }}</span></div>
                    <div class="flex justify-between gap-4"><span class="text-slate-400">Commit Interval:</span><span class="font-mono text-slate-200">{{ vol.commit_interval_sec || 30 }}s</span></div>
                    <div class="flex justify-between gap-4">
                      <span class="text-slate-400">Deduplicated Space Saved:</span>
                      <span class="font-mono text-emerald-300">{{ vol.dedup_saved_bytes ? formatSize(vol.dedup_saved_bytes) : '0 B' }}{{ vol.last_dedup_at ? ` (${formatTimestamp(vol.last_dedup_at)})` : '' }}</span>
                    </div>
                    <div v-if="vol.description" class="flex justify-between gap-4"><span class="text-slate-400">Description:</span><span class="text-slate-200 truncate">{{ vol.description }}</span></div>
                  </div>
                  <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
                    <div class="flex flex-wrap items-center gap-1.5 text-[11px]">
                      <button
                        v-if="vol.dedup_state === 'running'"
                        type="button"
                        class="inline-flex items-center gap-1 rounded bg-emerald-500/20 px-2 py-0.5 text-emerald-300 font-medium hover:bg-emerald-500/30 cursor-pointer"
                        @click="openVolumeDedupModal(vol)"
                      >
                        <PuqLoader variant="spinner" class="h-3 w-3" /> {{ (vol.dedup_note || 'Deduplicating...').replace(/\.{4,}/g, '...') }}
                      </button>
                      <button
                        v-if="vol.defrag_state === 'running'"
                        type="button"
                        class="inline-flex items-center gap-1 rounded bg-sky-500/20 px-2 py-0.5 text-sky-300 font-medium hover:bg-sky-500/30 cursor-pointer"
                        @click="openVolumeOpsHistory(vol)"
                      >
                        <PuqLoader variant="spinner" class="h-3 w-3" /> Analyzing...
                      </button>
                      <button
                        v-if="vol.balance_state === 'running'"
                        type="button"
                        class="inline-flex items-center gap-1 rounded bg-sky-500/20 px-2 py-0.5 text-sky-300 font-medium hover:bg-sky-500/30 cursor-pointer"
                        @click="openVolumeOpsHistory(vol)"
                      >
                        <PuqLoader variant="spinner" class="h-3 w-3" /> Balancing...
                      </button>
                      <button
                        v-if="vol.scrub_state === 'running'"
                        type="button"
                        class="inline-flex items-center gap-1 rounded bg-amber-500/20 px-2 py-0.5 text-amber-300 font-medium hover:bg-amber-500/30 cursor-pointer"
                        @click="openVolumeOpsHistory(vol)"
                      >
                        <PuqLoader variant="spinner" class="h-3 w-3" /> Scrubbing...
                      </button>
                      <ActionButton size="xs" @click="openVolumeOpsHistory(vol)">
                        <History class="h-3 w-3 text-slate-300" /> Operations / History
                        <span v-if="vol.last_operations && Object.keys(vol.last_operations).length > 0" class="ml-0.5 rounded bg-slate-800 px-1 text-[10px] font-mono text-slate-300">
                          {{ Object.keys(vol.last_operations).length }}
                        </span>
                      </ActionButton>
                    </div>
                    <div class="flex flex-wrap items-center gap-2">
                      <ActionButton size="xs" :loading="busyAction === `usage-${vol.id}`" @click="openUsageDetails(vol)">Usage Details</ActionButton>
                      <ActionButton size="xs" @click="openVolumeBenchmarkModal(vol)">
                        <Activity class="h-3 w-3 text-sky-300" /> Benchmark
                      </ActionButton>
                      <ActionButton
                        size="xs"
                        :disabled="!vol.mounted || vol.pool_health_status === 'crashed' || vol.state === 'critical'"
                        :loading="vol.dedup_state === 'running'"
                        @click="openVolumeDedupModal(vol)"
                      >
                        Data Deduplication
                      </ActionButton>
                      <ActionButton size="xs" :loading="busyAction === `expand-${vol.id}`" @click="expandVolumeMax(vol)">
                        <Expand class="h-3 w-3" /> Expand Max
                      </ActionButton>
                      <ActionButton
                        size="xs"
                        :disabled="!vol.mounted || vol.pool_health_status === 'crashed' || vol.state === 'critical' || (Boolean(vol.active_job?.busy) && vol.defrag_state !== 'running')"
                        :loading="busyAction === `defrag-vol-${vol.id}` || vol.defrag_state === 'running'"
                        @click="vol.defrag_state === 'running' ? openVolumeOpsHistory(vol) : (confirmDefragVolume = vol)"
                      >
                        Defragment
                      </ActionButton>
                      <ActionButton
                        size="xs"
                        :disabled="!vol.mounted || vol.pool_health_status === 'crashed' || vol.state === 'critical' || (Boolean(vol.active_job?.busy) && vol.balance_state !== 'running')"
                        :loading="busyAction === `balance-vol-${vol.id}` || vol.balance_state === 'running'"
                        @click="vol.balance_state === 'running' ? openVolumeOpsHistory(vol) : runBalanceVolume(vol)"
                      >
                        Btrfs Balance
                      </ActionButton>
                      <ActionButton
                        size="xs"
                        :disabled="!vol.mounted || vol.pool_health_status === 'crashed' || vol.state === 'critical' || (Boolean(vol.active_job?.busy) && vol.scrub_state !== 'running')"
                        :loading="busyAction === `scrub-vol-${vol.id}` || vol.scrub_state === 'running'"
                        @click="vol.scrub_state === 'running' ? openVolumeOpsHistory(vol) : triggerVolumeScrub(vol)"
                      >
                        <Sparkles class="h-3 w-3 text-amber-300" /> Data Scrub
                      </ActionButton>
                    </div>
                  </div>
                  <div class="rounded-xl border border-violet-500/30 bg-violet-500/5 p-3 space-y-2">
                    <div class="flex items-center justify-between gap-2">
                      <div class="text-xs font-semibold text-violet-300">SSD Cache</div>
                      <div v-if="!cacheForVolume(vol.id)" class="text-[11px] text-slate-400">Not configured (Read-only / Read-write)</div>
                    </div>
                    <div v-if="cacheForVolume(vol.id)" class="space-y-1 text-[11px]">
                      <div class="flex justify-between"><span class="text-slate-400">Status</span><span class="font-mono" :class="cacheForVolume(vol.id)?.status === 'Healthy' ? 'text-emerald-300' : 'text-amber-300'">{{ cacheForVolume(vol.id)?.status }}<span v-if="cacheForVolume(vol.id)?.state && cacheForVolume(vol.id)?.state !== 'healthy'"> · {{ storageStateLabel(cacheForVolume(vol.id)!.state || '') }}</span></span></div>
                      <div v-if="cacheForVolume(vol.id)?.active_job?.busy" class="rounded-lg border border-sky-500/30 bg-sky-500/5 p-2 space-y-1">
                        <div class="flex justify-between gap-2 text-sky-300"><span class="inline-flex items-center gap-1"><PuqLoader variant="spinner" class="h-3 w-3" /> {{ String(cacheForVolume(vol.id)?.active_job?.label || '').replace(/\.+$/, '') }}... {{ (cacheForVolume(vol.id)?.active_job?.percent || 0).toFixed(1) }}%</span></div>
                        <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden"><div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.max(3, cacheForVolume(vol.id)?.active_job?.percent || 0)}%` }" /></div>
                      </div>
                      <div v-if="cacheForVolume(vol.id)?.message" class="rounded-lg border border-amber-500/30 bg-amber-500/10 px-2 py-1.5 text-[11px] text-amber-200">{{ cacheForVolume(vol.id)?.message }}</div>
                      <div class="flex justify-between"><span class="text-slate-400">SSD cache mode</span><span class="font-mono text-slate-200">{{ cacheModeLabel(cacheForVolume(vol.id)?.mode || '') }}</span></div>
                      <div class="flex justify-between"><span class="text-slate-400">RAID type</span><span class="font-mono text-slate-200">{{ cacheForVolume(vol.id)?.raid_type }}</span></div>
                      <div class="flex justify-between"><span class="text-slate-400">Pin all Btrfs metadata</span><span class="font-mono text-slate-200">Enabled (smq)</span></div>
                      <div class="flex justify-between"><span class="text-slate-400">Encryption</span><span class="font-mono text-emerald-300">LUKS2 ciphertext</span></div>
                      <div class="flex justify-between"><span class="text-slate-400">Cache Hit Rate</span><span class="font-mono text-sky-300">{{ (cacheForVolume(vol.id)?.hit_rate || 0).toFixed(1) }}%</span></div>
                      <div class="flex justify-between"><span class="text-slate-400">Cache composition</span><span class="font-mono text-slate-200">{{ cacheComposition(cacheForVolume(vol.id)!) }}</span></div>
                      <div class="flex justify-between"><span class="text-slate-400">Cache group</span><span class="font-mono text-slate-300">{{ cacheGroupLabel(vol.pool_id, cacheForVolume(vol.id)!.id) }}</span></div>
                      <div v-if="(cacheForVolume(vol.id)?.missing_slots || 0) > 0" class="flex justify-between"><span class="text-slate-400">Missing slots</span><span class="font-mono text-rose-400">{{ cacheForVolume(vol.id)?.missing_slots }}</span></div>
                    </div>
                    <div class="flex justify-end gap-2">
                      <ActionButton v-if="!cacheForVolume(vol.id)" size="xs" @click="openSSDCacheModal(vol)">Create SSD Cache</ActionButton>
                      <ActionButton v-else size="xs" variant="danger" @click="openSSDCacheRemove(cacheForVolume(vol.id)!)">Remove Cache</ActionButton>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- 3. SSD CACHE TAB -->
      <section v-else-if="activeSection === 'cache'" class="space-y-4">
        <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div class="text-sm font-semibold text-slate-200">SSD Cache Overview</div>
              <div class="text-[11px] text-slate-400">{{ (overview?.ssd_caches?.length ?? 0) }} cache group(s) · {{ (overview?.disks || []).filter((d) => d.status === 'SSD Cache').length }} SSD(s) active</div>
            </div>
            <div class="flex flex-wrap items-center gap-2">
              <ActionButton size="xs" :disabled="(overview?.volumes?.length ?? 0) === 0" @click="openCacheAdvisorModal()">
                SSD Cache Advisor
              </ActionButton>
              <ActionButton size="xs" variant="primary" :disabled="!cacheCreateTarget" @click="cacheCreateTarget && openSSDCacheModal(cacheCreateTarget)">
                <Plus class="h-3.5 w-3.5" /> Create Cache
              </ActionButton>
            </div>
          </div>
          <p class="text-xs text-slate-400">Read-only and read-write cache groups attached to volumes. Each cache group uses its own SSD set; a disk can belong to only one cache.</p>
          <div v-if="(overview?.ssd_caches?.length ?? 0) === 0" class="rounded-xl border border-dashed border-slate-700 bg-slate-950/40 p-6 text-center text-xs text-slate-500">
            No SSD cache groups configured. Use Create Cache to attach a cache to a volume.
          </div>
          <div v-else class="overflow-x-auto rounded-xl border border-slate-800">
            <table class="w-full text-left text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2">Group</th>
                  <th class="px-3 py-2">Pool</th>
                  <th class="px-3 py-2">Volume</th>
                  <th class="px-3 py-2">Mode</th>
                  <th class="px-3 py-2">RAID</th>
                  <th class="px-3 py-2">Size</th>
                  <th class="px-3 py-2">Status</th>
                  <th class="px-3 py-2">Hit Rate</th>
                  <th class="px-3 py-2">Disks</th>
                  <th class="px-3 py-2">Hot Spare</th>
                  <th class="px-3 py-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="cache in overview?.ssd_caches || []" :key="cache.id">
                  <td class="px-3 py-2 text-slate-200">{{ cacheGroupLabel(cache.pool_id, cache.id) }}</td>
                  <td class="px-3 py-2 text-slate-300">{{ (overview?.pools || []).find((p) => p.id === cache.pool_id)?.name || '-' }}</td>
                  <td class="px-3 py-2 text-slate-300">{{ (overview?.volumes || []).find((v) => v.id === cache.volume_id)?.name || '-' }}</td>
                  <td class="px-3 py-2 font-mono text-slate-300">{{ cache.mode }}</td>
                  <td class="px-3 py-2 font-mono text-slate-300">{{ cache.raid_type }}</td>
                  <td class="px-3 py-2 font-mono text-slate-300">{{ formatSize(cache.size_bytes) }}</td>
                  <td class="px-3 py-2">
                    <div :class="cache.status === 'Healthy' ? 'text-emerald-300' : 'text-amber-300'">
                      {{ cache.status }}<span v-if="cache.state && cache.state !== 'healthy'"> · {{ storageStateLabel(cache.state) }}</span>
                    </div>
                    <div v-if="cache.active_job?.busy" class="mt-1 space-y-0.5">
                      <div class="text-[10px] font-mono text-sky-300">{{ cache.active_job.label }} {{ cache.active_job.percent.toFixed(1) }}%</div>
                      <div class="h-1 w-24 rounded-full bg-slate-800 overflow-hidden"><div class="h-full bg-[#0077e6]" :style="{ width: `${Math.max(3, cache.active_job.percent)}%` }" /></div>
                    </div>
                    <div v-if="cache.message" class="mt-1 text-[10px] text-amber-300">{{ cache.message }}</div>
                  </td>
                  <td class="px-3 py-2 font-mono text-sky-300">{{ (cache.hit_rate || 0).toFixed(1) }}%</td>
                  <td class="px-3 py-2 font-mono text-slate-300">
                    {{ (cache.disks ?? []).map((dev) => driveLabelForDev(dev)).join(', ') || 'None' }}
                    <span v-if="(cache.missing_slots || 0) > 0" class="text-rose-400"> · {{ cache.missing_slots }} missing slot(s)</span>
                  </td>
                  <td class="px-3 py-2 font-mono text-amber-200">{{ !cacheSupportsHotSpare(cache) ? 'N/A (RAID 0)' : compatibleSparesForCache(cache).map((s) => driveLabelForDev(s.disk_dev, s.disk_name)).join(', ') || 'None' }}</td>
                  <td class="px-3 py-2">
                    <div class="flex items-center justify-end gap-1.5">
                      <ActionButton v-if="(cache.missing_slots || 0) > 0 || cache.status !== 'Healthy'" size="xs" @click="openSSDCacheRepair(cache)">Repair Cache</ActionButton>
                      <ActionButton size="xs" @click="focusCacheVolume(cache)">Go to Volume</ActionButton>
                      <ActionButton size="xs" variant="danger" @click="openSSDCacheRemove(cache)">Remove Cache</ActionButton>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <!-- 3b. HOT SPARE TAB -->
      <section v-else-if="activeSection === 'hotspare' && overview" class="space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-900/80 p-2.5">
          <div class="flex flex-wrap items-center gap-2">
            <div class="flex rounded-lg border border-slate-700 bg-slate-950 p-0.5">
              <button
                type="button"
                class="rounded-md px-3 py-1.5 text-xs font-medium transition"
                :class="hotSpareTab === 'general' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'"
                @click="setHotSpareTab('general')"
              >
                General
              </button>
              <button
                type="button"
                class="rounded-md px-3 py-1.5 text-xs font-medium transition"
                :class="hotSpareTab === 'settings' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'"
                @click="setHotSpareTab('settings')"
              >
                Settings
              </button>
            </div>
            <span class="text-[11px] text-slate-400">{{ activeHotSpareViews.length }} assigned · {{ eligibleFreeDrives.length }} eligible free drive(s)</span>
          </div>
          <div class="flex flex-wrap items-center gap-2">
            <span class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-2.5 py-1 text-[11px] font-medium text-emerald-300">
              Auto Replacement: Always On
            </span>
          </div>
        </div>

        <template v-if="hotSpareTab === 'general'">
          <!-- Inline Add Hot Spare -->
          <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-4">
            <div>
              <div class="text-sm font-semibold text-slate-200">Add Hot Spare</div>
              <p class="text-[11px] text-slate-400">Choose an initialized free drive and the storage pools / SSD cache groups it should protect. Leave all targets empty for a Global Hot Spare (when enabled in Settings).</p>
            </div>
            <div class="grid gap-4 xl:grid-cols-2">
              <div class="rounded-xl border border-slate-800 overflow-hidden">
                <div class="px-3 py-2 border-b border-slate-800 text-xs font-medium text-slate-300">Available Free Drives</div>
                <div v-if="eligibleFreeDrives.length === 0" class="p-3 text-xs text-slate-500">No eligible initialized free drives. Initialize a drive in HDD/SSD first.</div>
                <div v-else class="max-h-72 overflow-auto">
                  <table class="w-full text-left text-xs">
                    <thead class="puq-table-head sticky top-0">
                      <tr><th class="px-2 py-2"></th><th class="px-2 py-2">Device</th><th class="px-2 py-2">Model / Type</th><th class="px-2 py-2">Drive Size</th><th class="px-2 py-2">Status</th></tr>
                    </thead>
                    <tbody class="divide-y divide-slate-800/70">
                      <tr
                        v-for="d in eligibleFreeDrives"
                        :key="d.dev_path"
                        class="cursor-pointer transition"
                        :class="hotSpareAddDisk === d.dev_path ? 'bg-sky-500/10' : 'hover:bg-slate-800/40'"
                        @click="hotSpareAddDisk = d.dev_path"
                      >
                        <td class="px-2 py-2"><input v-model="hotSpareAddDisk" type="radio" name="hot-spare-add-disk" :value="d.dev_path" class="accent-sky-600" /></td>
                        <td class="px-2 py-2 font-mono text-slate-200">{{ driveLabel(d) }}</td>
                        <td class="px-2 py-2 text-slate-300">{{ d.model || '-' }} · {{ d.bus_type || 'SATA' }} / {{ d.media_type }}</td>
                        <td class="px-2 py-2 font-mono text-slate-300">{{ formatSize(d.size_bytes) }}</td>
                        <td class="px-2 py-2 text-emerald-300">{{ d.status }}</td>
                      </tr>
                    </tbody>
                  </table>
                </div>
                <div v-if="hotSpareAddDisk" class="border-t border-slate-800 px-3 py-2 text-[11px] text-slate-400">
                  Selected drive: <span class="font-mono text-slate-200">{{ hotSpareAddDisk }}</span>
                </div>
              </div>
              <div class="space-y-3">
                <div class="rounded-xl border border-slate-800 bg-slate-950/50 p-3 space-y-2">
                  <div class="text-xs font-medium text-slate-300">Protect Storage Pools</div>
                  <div v-if="(overview.pools || []).length === 0" class="text-[11px] text-slate-500">No storage pools configured.</div>
                  <label v-for="p in overview.pools || []" :key="p.id" class="flex items-start gap-2 rounded-lg border border-slate-800 px-2.5 py-2 text-xs cursor-pointer hover:bg-slate-800/40">
                    <input type="checkbox" :checked="hotSpareAddPools.includes(p.id)" @change="toggleHotSpareAddPool(p.id)" class="mt-0.5 accent-sky-600" />
                    <span class="flex-1">
                      <span class="font-medium text-slate-200">{{ p.name }}</span>
                      <span class="ml-1 font-mono text-slate-400">{{ p.raid_type }}</span>
                      <span class="block text-[10px] text-slate-500">Required Hot Spare size: ≥ {{ formatSize(p.required_spare_bytes || p.min_repair_disk_bytes || 0) }}</span>
                    </span>
                  </label>
                </div>
                <div class="rounded-xl border border-slate-800 bg-slate-950/50 p-3 space-y-2">
                  <div class="text-xs font-medium text-slate-300">Protect SSD Cache Groups</div>
                  <div v-if="(overview.ssd_caches || []).length === 0" class="text-[11px] text-slate-500">No SSD cache groups configured.</div>
                  <label v-for="cache in overview.ssd_caches || []" :key="cache.id" class="flex items-start gap-2 rounded-lg border border-slate-800 px-2.5 py-2 text-xs" :class="cacheSupportsHotSpare(cache) ? 'cursor-pointer hover:bg-slate-800/40' : 'opacity-60 cursor-not-allowed'">
                    <input type="checkbox" :disabled="!cacheSupportsHotSpare(cache)" :checked="hotSpareAddCaches.includes(cache.id)" @change="toggleHotSpareAddCache(cache.id)" class="mt-0.5 accent-sky-600" />
                    <span class="flex-1">
                      <span class="font-medium text-slate-200">{{ cacheGroupLabel(cache.pool_id, cache.id) }}</span>
                      <span class="ml-1 text-slate-400">{{ (overview.volumes || []).find((v) => v.id === cache.volume_id)?.name || '' }}</span>
                      <span v-if="!cacheSupportsHotSpare(cache)" class="block text-[10px] text-slate-500">Read-only RAID 0 — no redundancy</span>
                      <span v-else class="block text-[10px] text-slate-500">{{ cache.mode }} / {{ cache.raid_type }} / {{ formatSize(cache.size_bytes) }} — Required Hot Spare: ≥ {{ formatSize(cacheRequiredSpareBytes(cache)) }} usable SSD/NVMe</span>
                    </span>
                  </label>
                </div>
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="text-[11px]" :class="hotSpareAddBlocked ? 'text-rose-300' : 'text-slate-400'">
                    <template v-if="hotSpareCreateNeedsTarget">Global Hot Spare is disabled in Settings — select at least one target.</template>
                    <template v-else-if="hotSpareAddClassError">{{ hotSpareAddClassError }}</template>
                    <template v-else-if="hotSpareAddSizeError">Selected drive is too small: requires at least {{ formatSize(hotSpareAddRequiredBytes) }} (smallest adequate spare is selected automatically).</template>
                    <template v-else-if="hotSpareAddPools.length === 0 && hotSpareAddCaches.length === 0">No targets selected: this will be a Global Hot Spare.</template>
                    <template v-else>{{ hotSpareAddPools.length + hotSpareAddCaches.length }} target(s) selected.<span v-if="hotSpareAddRequiredBytes > 0"> Required size: ≥ {{ formatSize(hotSpareAddRequiredBytes) }}.</span></template>
                  </div>
                  <ActionButton variant="primary" :loading="busyAction === 'hotspare-create'" :disabled="!hotSpareAddDisk || hotSpareAddBlocked" @click="createHotSpare">
                    <Plus class="h-3.5 w-3.5" /> Create Hot Spare
                  </ActionButton>
                </div>
              </div>
            </div>
          </div>

          <!-- Assigned Hot Spares -->
          <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-3">
            <div class="flex items-center justify-between">
              <div class="text-sm font-semibold text-slate-200">Hot Spare Drives</div>
              <span class="text-[11px] text-slate-400">{{ activeHotSpareViews.length }} drive(s)</span>
            </div>
            <div v-if="activeHotSpareViews.length === 0" class="rounded-xl border border-dashed border-slate-700 bg-slate-950/40 p-6 text-center text-xs text-slate-500">
              No Hot Spare drives assigned. Choose a free drive above to add one.
            </div>
            <div v-else class="overflow-x-auto rounded-xl border border-slate-800">
              <table class="w-full text-left text-xs">
                <thead class="puq-table-head">
                  <tr>
                    <th class="px-3 py-2">Type</th>
                    <th class="px-3 py-2">Hot Spare</th>
                    <th class="px-3 py-2">Drive Type</th>
                    <th class="px-3 py-2">Available Capacity</th>
                    <th class="px-3 py-2">Protected Storage Pool / Cache</th>
                    <th class="px-3 py-2">Created</th>
                    <th class="px-3 py-2 text-right">Actions</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/70">
                  <template v-for="hs in activeHotSpareViews" :key="hs.disk_dev">
                    <tr :class="hotSpareEditDisk === hs.disk_dev ? 'bg-sky-500/5' : ''">
                      <td class="px-3 py-2 text-slate-300">{{ (hs.pool_ids?.length || 0) + (hs.cache_ids?.length || 0) === 0 ? 'Global' : (hs.pool_ids?.length || 0) + (hs.cache_ids?.length || 0) > 1 ? 'Multi-target' : 'Dedicated' }}</td>
                      <td class="px-3 py-2">
                        <div class="font-mono text-amber-200">{{ driveLabelForDev(hs.disk_dev, hs.disk_name) }}</div>
                        <div class="text-[10px] text-slate-500">{{ hs.model || '' }} <span v-if="hs.serial">· {{ hs.serial }}</span></div>
                      </td>
                      <td class="px-3 py-2 text-slate-300">{{ hs.bus_type || 'SATA' }} / {{ hs.media_type || 'HDD' }}</td>
                      <td class="px-3 py-2 font-mono text-slate-300">
                        <div>{{ formatSize(hs.size_bytes || hs.available_bytes) }}</div>
                        <div v-if="hs.size_bytes && hs.available_bytes" class="text-[10px] text-slate-500">{{ formatSize(hs.available_bytes) }} usable</div>
                      </td>
                      <td class="px-3 py-2 text-slate-300">{{ [...(hs.pool_names || []), ...(hs.cache_labels || [])].join(', ') || 'Global (any compatible pool/cache)' }}</td>
                      <td class="px-3 py-2 text-slate-400">{{ formatTimestamp(hs.created_at) }}</td>
                      <td class="px-3 py-2">
                        <div class="flex items-center justify-end gap-1.5">
                          <ActionButton v-if="hotSpareEditDisk !== hs.disk_dev" size="xs" @click="startEditHotSpare(hs)">Edit</ActionButton>
                          <template v-if="hotSpareRemoveConfirm === hs.disk_dev">
                            <ActionButton size="xs" variant="danger" :loading="busyAction === 'hotspare-remove'" @click="removeHotSpare(hs.disk_dev)">Delete</ActionButton>
                            <ActionButton size="xs" @click="hotSpareRemoveConfirm = null">Cancel</ActionButton>
                          </template>
                          <ActionButton v-else size="xs" variant="danger" @click="hotSpareRemoveConfirm = hs.disk_dev">Remove</ActionButton>
                        </div>
                      </td>
                    </tr>
                    <tr v-if="hotSpareEditDisk === hs.disk_dev" class="bg-slate-950/70">
                      <td colspan="7" class="px-3 py-3 space-y-3">
                        <div class="flex flex-wrap items-center justify-between gap-2">
                          <div class="text-xs font-semibold text-slate-200">Edit targets for {{ driveLabelForDev(hs.disk_dev, hs.disk_name) }}</div>
                          <div class="text-[11px] text-slate-400">Available capacity: {{ formatSize(hs.available_bytes) }}</div>
                        </div>
                        <div class="grid gap-3 lg:grid-cols-2">
                          <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5 space-y-1.5">
                            <div class="text-[11px] font-medium text-slate-300">Storage Pools</div>
                            <div v-if="(overview.pools || []).length === 0" class="text-[11px] text-slate-500">None</div>
                            <label v-for="p in overview.pools || []" :key="p.id" class="flex items-center gap-2 text-xs">
                              <input type="checkbox" :checked="hotSpareEditPools.includes(p.id)" @change="toggleHotSpareEditPool(p.id)" class="accent-sky-600" />
                              <span class="text-slate-200">{{ p.name }}</span>
                              <span class="font-mono text-slate-500">{{ p.raid_type }} · ≥ {{ formatSize(p.required_spare_bytes || p.min_repair_disk_bytes || 0) }}</span>
                            </label>
                          </div>
                          <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5 space-y-1.5">
                            <div class="text-[11px] font-medium text-slate-300">SSD Cache Groups</div>
                            <div v-if="(overview.ssd_caches || []).length === 0" class="text-[11px] text-slate-500">None</div>
                            <label v-for="cache in overview.ssd_caches || []" :key="cache.id" class="flex items-center gap-2 text-xs" :class="cacheSupportsHotSpare(cache) ? '' : 'opacity-60'">
                              <input type="checkbox" :disabled="!cacheSupportsHotSpare(cache)" :checked="hotSpareEditCaches.includes(cache.id)" @change="toggleHotSpareEditCache(cache.id)" class="accent-sky-600" />
                              <span class="text-slate-200">{{ cacheGroupLabel(cache.pool_id, cache.id) }}</span>
                              <span v-if="!cacheSupportsHotSpare(cache)" class="text-slate-500">Read-only RAID 0 — no redundancy</span>
                              <span v-else class="text-slate-500">{{ cache.mode }} / {{ cache.raid_type }} / {{ formatSize(cache.size_bytes) }} · ≥ {{ formatSize(cacheRequiredSpareBytes(cache)) }}</span>
                            </label>
                          </div>
                        </div>
                        <div class="flex flex-wrap items-center justify-end gap-2">
                          <span v-if="hotSpareEditNeedsTarget" class="text-[11px] text-rose-300">Select at least one target (Global is disabled).</span>
                          <span v-else-if="hotSpareEditClassError" class="text-[11px] text-rose-300">{{ hotSpareEditClassError }}</span>
                          <span v-else-if="hotSpareEditSizeError" class="text-[11px] text-rose-300">Hot Spare is too small: requires at least {{ formatSize(hotSpareEditRequiredBytes) }}.</span>
                          <span v-else-if="hotSpareEditRequiredBytes > 0" class="text-[11px] text-slate-400">Required size: ≥ {{ formatSize(hotSpareEditRequiredBytes) }}.</span>
                          <ActionButton size="xs" @click="cancelEditHotSpare">Cancel</ActionButton>
                          <ActionButton size="xs" variant="primary" :loading="busyAction === 'hotspare-update'" :disabled="hotSpareEditBlocked" @click="saveHotSpareEdit">Save</ActionButton>
                        </div>
                      </td>
                    </tr>
                  </template>
                </tbody>
              </table>
            </div>
          </div>
        </template>

        <template v-else>
          <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-4">
            <div>
              <div class="text-sm font-semibold text-slate-200">Hot Spare Settings</div>
              <p class="text-[11px] text-slate-400">Auto Replacement is always active. Choose which object types it protects; every spare must be at least the required size, and the smallest adequate spare is selected first.</p>
            </div>
            <div class="grid gap-3 lg:grid-cols-2">
              <label class="flex items-start gap-2 rounded-xl border border-slate-800 bg-slate-950/50 p-3 text-xs cursor-pointer">
                <input v-model="hotSpareAllowGlobal" type="checkbox" class="mt-0.5 accent-sky-600" />
                <span><strong>Allow Global Hot Spare</strong><br /><span class="text-slate-400">Allow a Hot Spare with no explicit targets to protect any compatible pool or SSD cache group.</span></span>
              </label>
              <label class="flex items-start gap-2 rounded-xl border border-slate-800 bg-slate-950/50 p-3 text-xs cursor-pointer">
                <input v-model="hotSpareAutoReplacePools" type="checkbox" class="mt-0.5 accent-sky-600" />
                <span><strong>Auto-replace Storage Pools</strong><br /><span class="text-slate-400">Use matching Hot Spares for degraded or failed storage pools.</span></span>
              </label>
              <label class="flex items-start gap-2 rounded-xl border border-slate-800 bg-slate-950/50 p-3 text-xs cursor-pointer">
                <input v-model="hotSpareAutoReplaceCaches" type="checkbox" class="mt-0.5 accent-sky-600" />
                <span><strong>Auto-replace SSD Cache Groups</strong><br /><span class="text-slate-400">Use matching SSD/NVMe Hot Spares for degraded LVM RAID cache volumes.</span></span>
              </label>
              <label class="flex items-start gap-2 rounded-xl border border-slate-800 bg-slate-950/50 p-3 text-xs cursor-pointer">
                <input v-model="hotSpareAutoReplaceDegraded" type="checkbox" class="mt-0.5 accent-sky-600" />
                <span><strong>Also trigger on Degraded</strong><br /><span class="text-slate-400">When unchecked, Auto Replacement only runs on Critical/failed pools. Crashed pools are always eligible.</span></span>
              </label>
            </div>
            <div class="flex flex-wrap items-center justify-end gap-2 border-t border-slate-800 pt-3">
              <ActionButton :disabled="busyAction === 'hotspare-settings'" @click="resetHotSpareSettings">Reset</ActionButton>
              <ActionButton variant="primary" :loading="busyAction === 'hotspare-settings'" @click="saveHotSpareSettings">Apply</ActionButton>
            </div>
          </div>

          <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-3">
            <div class="flex items-center justify-between">
              <div>
                <div class="text-sm font-semibold text-slate-200">Managed Hot Spare Drives</div>
                <p class="text-[11px] text-slate-400">Remove a drive assignment without leaving this tab.</p>
              </div>
              <span class="text-[11px] text-slate-400">{{ activeHotSpareViews.length }} drive(s)</span>
            </div>
            <div v-if="activeHotSpareViews.length === 0" class="text-xs text-slate-500">No Hot Spare drives assigned.</div>
            <div v-else class="space-y-2">
              <div v-for="hs in activeHotSpareViews" :key="hs.disk_dev" class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/50 px-3 py-2">
                <div class="text-xs">
                  <div class="font-mono text-amber-200">{{ driveLabelForDev(hs.disk_dev, hs.disk_name) }}</div>
                  <div class="text-[10px] text-slate-500">{{ hs.bus_type || 'SATA' }} / {{ hs.media_type || 'HDD' }} · {{ formatSize(hs.size_bytes || hs.available_bytes) }} · {{ [...(hs.pool_names || []), ...(hs.cache_labels || [])].join(', ') || 'Global' }}</div>
                </div>
                <div class="flex items-center gap-1.5">
                  <template v-if="hotSpareRemoveConfirm === `settings:${hs.disk_dev}`">
                    <ActionButton size="xs" variant="danger" :loading="busyAction === 'hotspare-remove'" @click="removeHotSpare(hs.disk_dev)">Delete</ActionButton>
                    <ActionButton size="xs" @click="hotSpareRemoveConfirm = null">Cancel</ActionButton>
                  </template>
                  <ActionButton v-else size="xs" variant="danger" @click="hotSpareRemoveConfirm = `settings:${hs.disk_dev}`">Remove</ActionButton>
                </div>
              </div>
            </div>
          </div>
        </template>
      </section>

      <!-- 4. HDD / SSD TAB (Expandable List + Table View matching Screenshots 3, 4, 5) -->
      <section v-else-if="activeSection === 'drives'" class="space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-900/80 p-2.5">
          <div class="flex flex-wrap items-center gap-2">
            <ActionButton
              :disabled="!selectedDriveObj || selectedDriveObj.is_boot_usb"
              :loading="selectedDriveObj ? busyAction === `smart-${selectedDriveObj.name}` : false"
              @click="selectedDriveObj && inspectSMART(selectedDriveObj.name)"
            >
              Health Info
            </ActionButton>

            <div class="relative">
              <ActionButton
                :disabled="!selectedDriveObj || selectedDriveObj.is_boot_usb"
                @click.stop="showDriveActionMenu = !showDriveActionMenu"
              >
                Action <ChevronDown class="h-3 w-3" />
              </ActionButton>
              <div
                v-if="showDriveActionMenu && selectedDriveObj"
                class="absolute left-0 mt-1.5 z-30 w-52 rounded-xl border border-slate-700 bg-slate-900 p-1 shadow-2xl text-xs"
                @click.stop
              >
                <button type="button" class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800" @click="inspectSMART(selectedDriveObj.name)">
                  Run S.M.A.R.T. Check
                </button>
                <button
                  v-if="canLocateDrive(selectedDriveObj)"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800"
                  @click="locateDrive(selectedDriveObj)"
                >
                  Locate Drive
                </button>
                <button
                  v-if="canBenchmarkDisk(selectedDriveObj)"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800"
                  @click="openBenchmarkModal(selectedDriveObj)"
                >
                  Benchmark
                </button>
                <button
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800"
                  @click="openWriteCacheModal(selectedDriveObj)"
                >
                  Configure Write Cache
                </button>
                <button
                  v-if="isFreeDriveForTools(selectedDriveObj)"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-rose-500/15 text-rose-400"
                  @click="openSecureEraseModal(selectedDriveObj)"
                >
                  Secure Erase
                </button>
                <div class="my-1 border-t border-slate-800" />
                <button
                  v-if="selectedDriveObj.status !== 'Hot Spare' && selectedDriveObj.status !== 'Deactivated' && selectedDriveObj.usb_mode !== 'external' && !selectedDriveObj.pool_id && selectedDriveObj.in_system_raid"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800"
                  @click="openHotSparePage(selectedDriveObj.dev_path)"
                >
                  Assign as Hot Spare
                </button>
                <button
                  v-if="selectedDriveObj.status === 'Hot Spare'"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 text-amber-300"
                  @click="showDriveActionMenu = false; removeHotSpare(selectedDriveObj.dev_path)"
                >
                  Release Hot Spare
                </button>
                <button
                  v-if="selectedDriveObj.status === 'Deactivated'"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 text-emerald-400 flex items-center gap-2 cursor-pointer"
                  @click="showDriveActionMenu = false; modalErr = null; confirmActivateDisk = selectedDriveObj"
                >
                  <Power class="h-3.5 w-3.5" /> Activate Drive
                </button>
                <button
                  v-if="selectedDriveObj.status !== 'Deactivated' && !selectedDriveObj.is_boot_usb && selectedDriveObj.usb_mode !== 'external'"
                  type="button"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 text-rose-400 flex items-center gap-2 cursor-pointer"
                  @click="showDriveActionMenu = false; modalErr = null; confirmDeactivateDisk = selectedDriveObj"
                >
                  <Power class="h-3.5 w-3.5" /> Deactivate Drive
                </button>
                <template v-if="selectedDriveObj.bus_type === 'USB' && !selectedDriveObj.is_boot_usb">
                  <div class="my-1 border-t border-slate-800" />
                  <button
                    v-if="selectedDriveObj.usb_mode !== 'internal'"
                    type="button"
                    class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 text-sky-300 cursor-pointer"
                    @click="showDriveActionMenu = false; modalErr = null; confirmUSBInternal = selectedDriveObj"
                  >
                    Convert USB to Internal Storage
                  </button>
                  <button
                    v-else-if="!selectedDriveObj.pool_id"
                    type="button"
                    class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 text-amber-300 cursor-pointer"
                    @click="setUSBMode(selectedDriveObj, 'external')"
                  >
                    Return USB to External Mode
                  </button>
                </template>
                <div class="my-1 border-t border-slate-800" />
                <button
                  v-if="!selectedDriveObj.in_system_raid && !selectedDriveObj.is_boot_usb && selectedDriveObj.status !== 'Deactivated' && selectedDriveObj.usb_mode !== 'external'"
                  type="button"
                  :disabled="Boolean(overview?.system_sync_job?.busy)"
                  class="w-full rounded-lg px-3 py-1.5 text-left hover:bg-slate-800 text-emerald-300 disabled:opacity-45 cursor-pointer"
                  @click="showDriveActionMenu = false; modalErr = null; confirmInitDisk = selectedDriveObj"
                >
                  Initialize Drive (12 GiB System RAID)
                </button>
              </div>
            </div>

            <ActionButton
              v-if="selectedDriveObj && selectedDriveObj.status === 'Deactivated'"
              variant="emerald"
              :disabled="Boolean(busyAction)"
              @click="modalErr = null; confirmActivateDisk = selectedDriveObj"
            >
              <Power class="h-3.5 w-3.5" /> Activate Drive
            </ActionButton>
            <ActionButton
              v-if="selectedDriveObj && !selectedDriveObj.in_system_raid && !selectedDriveObj.is_boot_usb && selectedDriveObj.status !== 'Deactivated' && selectedDriveObj.usb_mode !== 'external'"
              variant="primary"
              :disabled="Boolean(overview?.system_sync_job?.busy)"
              :loading="busyAction === `sync-${selectedDriveObj.dev_path}`"
              @click="modalErr = null; confirmInitDisk = selectedDriveObj"
            >
              Initialize Drive
            </ActionButton>
            <ActionButton
              v-if="(overview?.unsynced_system_disks.length ?? 0) > 0"
              variant="emerald"
              :disabled="Boolean(overview?.system_sync_job?.busy)"
              :loading="busyAction === 'sync-all'"
              @click="modalErr = null; confirmInitAll = true"
            >
              Initialize All ({{ overview?.unsynced_system_disks.length }})
            </ActionButton>
            <ActionButton @click="openCreatePoolModal">Manage Available Drives</ActionButton>
            <ActionButton @click="openSettingsModal('global')">Settings</ActionButton>
          </div>

          <div class="flex items-center gap-2">
            <select
              v-model="driveMediaFilter"
              class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs text-slate-200"
            >
              <option value="all">All Drives</option>
              <option value="HDD">HDD</option>
              <option value="SSD">SSD / NVMe</option>
              <option value="USB">USB Devices</option>
            </select>
            <div class="inline-flex rounded-lg border border-slate-700 overflow-hidden">
              <button
                type="button"
                title="Expandable List View"
                class="p-1.5"
                :class="driveViewMode === 'list' ? 'bg-sky-600 text-white' : 'bg-slate-900 text-slate-400 hover:text-white'"
                @click="driveViewMode = 'list'"
              >
                <LayoutList class="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                title="Table View"
                class="p-1.5"
                :class="driveViewMode === 'table' ? 'bg-sky-600 text-white' : 'bg-slate-900 text-slate-400 hover:text-white'"
                @click="driveViewMode = 'table'"
              >
                <Table2 class="h-3.5 w-3.5" />
              </button>
            </div>
          </div>
        </div>

        <!-- Active / Recent Software Wipe Jobs (TASK-046) -->
        <div v-if="wipeJobs.length > 0" class="rounded-2xl border border-rose-500/35 bg-rose-500/10 p-4 space-y-2.5 text-xs">
          <div class="flex items-center justify-between">
            <span class="font-semibold text-rose-200 uppercase tracking-wider">Disk Wipe Tasks</span>
            <ActionButton size="xs" @click="fetchWipeJobs()">Refresh</ActionButton>
          </div>
          <div v-for="wj in wipeJobs" :key="wj.id" class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 space-y-1.5">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="font-semibold text-slate-100">
                {{ wj.dev_path }} <span class="font-mono text-slate-400">({{ wj.method }})</span>
              </div>
              <div class="flex items-center gap-2">
                <span class="font-mono text-[11px]" :class="wj.status === 'running' ? 'text-amber-300' : wj.status === 'completed' ? 'text-emerald-300' : 'text-rose-300'">
                  {{ wj.pass_label || wj.status }} · {{ wj.overall_percent }}%
                </span>
                <ActionButton v-if="wj.status === 'running'" size="xs" variant="danger" @click="cancelWipeJob(wj.id)">Cancel</ActionButton>
              </div>
            </div>
            <div class="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
              <div class="h-full bg-rose-500 transition-all duration-200" :style="{ width: `${wj.overall_percent}%` }" />
            </div>
            <div class="flex flex-wrap gap-4 font-mono text-[11px] text-slate-400">
              <span>Speed: {{ wj.speed_mbps.toFixed(1) }} MB/s</span>
              <span v-if="wj.status === 'running' && wj.eta_sec > 0">ETA: {{ Math.floor(Math.max(0, Math.floor(wj.eta_sec)) / 60) }}m {{ Math.max(0, Math.floor(wj.eta_sec)) % 60 }}s</span>
              <span v-if="wj.verified" class="text-emerald-300">Verified</span>
              <span v-if="wj.error" class="text-rose-300">{{ wj.error }}</span>
            </div>
          </div>
        </div>

        <!-- Expandable List View -->
        <div v-if="driveViewMode === 'list'" class="rounded-2xl border border-slate-800 bg-slate-900/80 divide-y divide-slate-800/80 overflow-hidden">
          <div
            v-for="d in filteredDrives"
            :key="d.name"
            class="transition"
            :class="[selectedDriveName === d.name ? 'bg-sky-500/10' : 'hover:bg-slate-800/35', locatedDriveName === d.name ? 'ring-1 ring-amber-400' : '']"
          >
            <div
              class="flex flex-wrap items-center justify-between gap-4 px-4 py-3 cursor-pointer"
              @click="selectedDriveName = d.name; expandedDrives[d.name] = !expandedDrives[d.name]"
            >
              <div class="flex items-center gap-3">
                <div class="relative flex h-9 w-9 items-center justify-center rounded-lg bg-slate-800 border border-slate-700 text-slate-300">
                  <HardDrive class="h-4 w-4" />
                  <span
                    class="absolute -bottom-1 -right-1 flex h-3.5 w-3.5 items-center justify-center rounded-full text-[9px] text-white"
                    :class="d.status === 'Not Initialized' ? 'bg-amber-500' : 'bg-emerald-500'"
                  >&#10003;</span>
                </div>
                <div>
                  <div class="font-medium text-slate-100">
                    {{ d.is_boot_usb ? 'Boot USB' : `Drive ${d.bay_number}` }} - {{ d.vendor }} {{ d.model }} ({{ d.media_type }})
                  </div>
                  <div
                    class="text-[11px] font-medium flex items-center gap-1.5"
                    :class="d.status === 'Healthy' || d.status === 'Initialized' ? 'text-emerald-500' : d.status === 'Deactivated' ? 'text-rose-500' : d.status === 'Initializing' ? 'text-[#0077e6]' : d.status === 'Not Initialized' || d.status === 'Hot Spare' ? 'text-amber-500' : 'text-sky-400'"
                  >
                    <PuqLoader variant="spinner" v-if="d.status === 'Initializing'" class="h-3 w-3" />
                    <span>{{ d.status }}</span>
                  </div>
                </div>
              </div>

              <div class="flex items-center gap-4 ml-auto">
                <span class="font-mono text-slate-200">{{ formatSize(d.size_bytes) }}</span>
                <ChevronDown v-if="expandedDrives[d.name]" class="h-4 w-4 text-slate-400" />
                <ChevronRight v-else class="h-4 w-4 text-slate-400" />
              </div>
            </div>

            <!-- Inline Expanded Spec Sheet (Screenshot 4) -->
            <div v-if="expandedDrives[d.name]" class="border-t border-slate-800/70 bg-slate-950/60 px-6 py-3.5 grid grid-cols-1 md:grid-cols-2 gap-x-8 gap-y-1.5 text-xs">
              <div class="flex justify-between gap-4"><span class="text-slate-400">Location:</span><span class="font-mono text-slate-200 truncate">{{ state.hostname }} ({{ d.path_label }})</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">Device path:</span><span class="font-mono text-slate-200">{{ d.dev_path }}</span></div>
              <div v-if="d.disk_uuid" class="flex justify-between gap-4"><span class="text-slate-400">Stable disk ID:</span><span class="font-mono text-[11px] text-slate-300 break-all text-right">{{ d.disk_uuid }}</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">Allocation role:</span><span class="text-slate-200">{{ d.allocation_role }}</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">Drive status:</span><span class="text-emerald-400 font-medium">{{ d.status }}</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">Temperature:</span><span class="font-mono text-slate-200">{{ d.temp_celsius > 0 ? `${d.temp_celsius} °C` : 'Virtual / N/A' }}</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">Serial number:</span><span class="font-mono text-slate-200">{{ d.serial || 'Unavailable (QEMU)' }}</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">Firmware version:</span><span class="font-mono text-slate-200">{{ d.firmware || '2.5+' }}</span></div>
              <div class="flex justify-between gap-4"><span class="text-slate-400">4K native drive:</span><span class="text-slate-200">{{ d.four_k_native ? 'Yes (4096 B)' : `No (${d.logical_block_size || 512} B)` }}</span></div>
            </div>
          </div>
        </div>

        <!-- Compact Table View (Screenshot 5) -->
        <div v-else class="rounded-2xl border border-slate-800 bg-slate-900/80 overflow-x-auto">
          <table class="w-full text-left text-xs">
            <thead class="puq-table-head text-[11px]">
              <tr>
                <th class="px-3 py-2.5 font-medium">Drive ID</th>
                <th class="px-3 py-2.5 font-medium">Vendor</th>
                <th class="px-3 py-2.5 font-medium">Model</th>
                <th class="px-3 py-2.5 font-medium">Drive Size</th>
                <th class="px-3 py-2.5 font-medium">Drive Type</th>
                <th class="px-3 py-2.5 font-medium">Allocation Role</th>
                <th class="px-3 py-2.5 font-medium">Drive Status</th>
                <th class="px-3 py-2.5 font-medium">Temperature</th>
                <th class="px-3 py-2.5 font-medium">Firmware</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/60">
              <tr
                v-for="d in filteredDrives"
                :key="d.name"
                class="cursor-pointer transition"
                :class="[selectedDriveName === d.name ? 'bg-sky-500/15' : 'hover:bg-slate-800/35', locatedDriveName === d.name ? 'ring-1 ring-amber-400' : '']"
                @click="selectedDriveName = d.name"
              >
                <td class="px-3 py-2.5 font-mono text-slate-200">{{ d.is_boot_usb ? 'USB' : `Drive ${d.bay_number}` }} ({{ d.name }})</td>
                <td class="px-3 py-2.5 text-slate-300">{{ d.vendor }}</td>
                <td class="px-3 py-2.5 text-slate-300">{{ d.model }}</td>
                <td class="px-3 py-2.5 font-mono text-slate-200">{{ formatSize(d.size_bytes) }}</td>
                <td class="px-3 py-2.5 text-slate-300">{{ d.bus_type || 'SATA' }} / {{ d.media_type }}</td>
                <td class="px-3 py-2.5 text-slate-300">{{ d.allocation_role }}</td>
                <td
                  class="px-3 py-2.5 font-medium"
                  :class="d.status === 'Deactivated' ? 'text-rose-500' : d.status === 'Initializing' || d.active_job?.busy ? 'text-[#0077e6]' : d.status === 'Not Initialized' ? 'text-amber-500' : 'text-emerald-500'"
                >
                  <div v-if="d.active_job?.busy" class="inline-flex items-center gap-1.5">
                    <PuqLoader variant="spinner" class="h-3 w-3 shrink-0" />
                    <span>{{ d.active_job.label || d.active_job.operation }}</span>
                  </div>
                  <span v-else>{{ d.status }}</span>
                </td>
                <td class="px-3 py-2.5 font-mono text-slate-300">{{ d.temp_celsius > 0 ? `${d.temp_celsius} °C` : 'N/A' }}</td>
                <td class="px-3 py-2.5 font-mono text-slate-300">{{ d.firmware || '2.5+' }}</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- External USB Devices (Dual-Mode Support) -->
        <div
          v-if="(overview?.external_drives?.length ?? 0) > 0"
          class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-3"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 class="text-sm font-semibold text-slate-200">External USB Devices</h3>
              <p class="text-[11px] text-slate-400">
                Mounted read/write under <span class="font-mono">/mnt/external</span> with <span class="font-mono">nodev,nosuid,noexec</span> without modifying partition tables, or convert to Internal Storage (wipes drive &amp; reserves mandatory 12 GiB system RAID).
              </p>
            </div>
          </div>
          <div class="space-y-2.5">
            <div
              v-for="ext in overview?.external_drives || []"
              :key="ext.name"
              class="rounded-xl border border-slate-800 bg-slate-950/75 p-3.5 space-y-2"
            >
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <div class="font-semibold text-slate-100">
                    {{ ext.vendor }} {{ ext.model || 'USB Storage' }}
                    <span class="font-mono text-[11px] text-sky-300">({{ ext.dev_path }})</span>
                  </div>
                  <div class="text-[11px] text-slate-400">
                    {{ formatSize(ext.size_bytes) }} &middot; {{ ext.media_type }} &middot;
                    <span :class="ext.mounted ? 'text-emerald-400 font-medium' : 'text-slate-400'">
                      {{ ext.mounted ? 'Mounted' : 'Unmounted' }}
                    </span>
                  </div>
                </div>
                <div class="flex items-center gap-2">
                  <ActionButton
                    v-if="!ext.mounted"
                    size="xs"
                    variant="primary"
                    :loading="busyAction === `ext-mnt-${ext.name}`"
                    @click="mountExternalDrive(ext)"
                  >
                    <FolderOpen class="h-3 w-3" /> Mount
                  </ActionButton>
                  <ActionButton
                    v-if="ext.mounted"
                    size="xs"
                    variant="emerald"
                    :loading="busyAction === `ext-eject-${ext.name}`"
                    @click="ejectExternalDrive(ext)"
                  >
                    <LogOut class="h-3 w-3" /> Eject
                  </ActionButton>
                  <ActionButton
                    v-if="!ext.mounted"
                    size="xs"
                    @click="(() => { const disk = (overview?.disks || []).find((x) => x.name === ext.name); if (disk) { modalErr = null; confirmUSBInternal = disk } })()"
                  >
                    Use as Internal Storage
                  </ActionButton>
                </div>
              </div>
              <div v-if="(ext.partitions ?? []).length > 0" class="grid grid-cols-1 md:grid-cols-2 gap-2 text-[11px]">
                <div
                  v-for="part in (ext.partitions ?? [])"
                  :key="part.part_dev"
                  class="rounded-lg border border-slate-800/80 bg-slate-900/60 px-3 py-2 flex items-center justify-between gap-2"
                >
                  <div class="min-w-0">
                    <div class="font-mono text-slate-200 truncate">
                      {{ part.part_dev }} <span class="text-sky-300">[{{ part.fs_type || 'unknown' }}]</span>
                      <span v-if="part.label" class="text-slate-400">&middot; {{ part.label }}</span>
                    </div>
                    <div v-if="part.mount_path" class="font-mono text-[10px] text-emerald-300 truncate">
                      {{ part.mount_path }}
                    </div>
                  </div>
                  <span v-if="part.total_bytes" class="font-mono text-slate-400 shrink-0">
                    {{ formatSize(part.used_bytes || 0) }} / {{ formatSize(part.total_bytes) }}
                  </span>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- 4. FOREIGN & SYNC TAB -->
      <section v-else-if="activeSection === 'foreign'" class="space-y-4">
        <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="text-sm font-semibold">12 GiB System RAID Synchronization</h3>
            <ActionButton
              v-if="(overview?.unsynced_system_disks.length ?? 0) > 0"
              variant="primary"
              size="xs"
              :disabled="Boolean(overview?.system_sync_job?.busy)"
              :loading="busyAction === 'sync-all'"
              @click="modalErr = null; confirmInitAll = true"
            >
              Initialize All Drives ({{ overview?.unsynced_system_disks.length }})
            </ActionButton>
          </div>
          <p class="text-xs text-slate-400">
            Partitions only the first 12 GiB (`10 GiB md0 + 2 GiB md1`) on newly inserted drives while leaving data partitions (`p3+`) untouched.
          </p>
          <div v-if="(overview?.unsynced_system_disks.length ?? 0) === 0" class="text-emerald-300 text-xs">
            All eligible physical drives are synced into md0 and md1.
          </div>
          <div v-for="diskDev in overview?.unsynced_system_disks || []" :key="diskDev" class="flex items-center justify-between rounded-xl border border-amber-500/30 bg-amber-500/5 p-3">
            <span class="font-mono text-amber-400">{{ diskDev }} (not initialized in md0/md1)</span>
            <ActionButton
              variant="primary"
              size="xs"
              :disabled="Boolean(overview?.system_sync_job?.busy)"
              :loading="busyAction === `sync-${diskDev}`"
              @click="syncSystemDisk(diskDev)"
            >
              Initialize 12 GiB System RAID
            </ActionButton>
          </div>
        </div>

        <div class="rounded-2xl border border-slate-800 bg-slate-900/80 p-4 space-y-3">
          <h3 class="text-sm font-semibold">Detected Foreign LUKS2 Partitions</h3>
          <p class="text-xs text-slate-400">
            Unlock drives from another PUQ-NAS server using their original passphrase or adopt their keyslot to this server's master key.
          </p>
          <div v-if="(overview?.foreign_volumes.length ?? 0) === 0" class="text-slate-400 text-xs">
            No foreign unimported LUKS2 partitions detected.
          </div>
          <div
            v-for="fv in overview?.foreign_volumes || []"
            :key="fv.device"
            class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/70 p-3"
          >
            <div>
              <div class="font-mono text-slate-100 font-semibold">{{ fv.device }}</div>
              <div class="text-[11px] font-mono text-slate-400">UUID {{ fv.uuid }} · Label {{ fv.label || '-' }}</div>
            </div>
            <ActionButton variant="primary" size="xs" @click="foreignDevice = fv.device; foreignPass = ''">
              <Unlock class="h-3 w-3" /> Unlock / Adopt
            </ActionButton>
          </div>
        </div>
      </section>
    </main>

    <!-- MODAL: 5-STEP STORAGE CREATION WIZARD -->
    <StorageCreationWizard
      :open="showCreatePool"
      :disks="overview?.disks || []"
      :existing-pool-count="overview?.pools.length || 0"
      @close="showCreatePool = false"
      @created="onWizardCreated"
    />

    <!-- MODAL: CREATE VOLUME -->
    <div v-if="addVolPool" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="busyAction !== 'create-vol' && (addVolPool = null)">
      <form class="relative w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 overflow-hidden shadow-2xl" @submit.prevent="submitCreateVolume">
        <WindowLoaderOverlay :loading="busyAction === 'create-vol'" label="Creating LUKS2 + Btrfs volume..." />
        <div class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/85">Volume Creation</div>
            <h3 class="text-sm font-semibold">Create Volume in {{ addVolPool.name }}</h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="addVolPool = null"><X class="h-4 w-4" /></button>
        </div>
        <div class="p-5 space-y-4">
          <InlineErrorAlert :message="modalErr" />
          <div class="text-[11px] font-mono text-slate-400">Free VG space: {{ formatSize(addVolPool.vg_free_bytes) }} (128 MiB DRBD reserve kept)</div>
          <label class="block space-y-1">
            <span class="text-slate-400">Volume Name</span>
            <input v-model="addVolName" type="text" required class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2" />
          </label>
          <label class="block space-y-1">
            <span class="text-slate-400">Allocated Size (MiB)</span>
            <div class="flex items-center gap-2">
              <input v-model.number="addVolSizeMiB" type="number" min="0" class="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono" />
              <ActionButton
                size="xs"
                @click="addVolSizeMiB = Math.max(0, Math.floor((addVolPool.vg_free_bytes > 128 * 1024 * 1024 ? addVolPool.vg_free_bytes - 128 * 1024 * 1024 : 0) / (1024 * 1024)))"
              >
                Max
              </ActionButton>
            </div>
          </label>
          <div class="flex justify-end gap-2 pt-1">
            <ActionButton @click="addVolPool = null">Cancel</ActionButton>
            <ActionButton type="submit" variant="primary" :loading="busyAction === 'create-vol'">Create Volume</ActionButton>
          </div>
        </div>
      </form>
    </div>

    <!-- WIZARDS: ADD DRIVE / REPLACE DRIVE / CHANGE RAID TYPE -->
    <AddDriveWizard
      :pool="addDriveWizardPool"
      :disks="overview?.disks || []"
      :pool-volumes="addDriveWizardPool ? poolVolumes(addDriveWizardPool.id) : []"
      @close="addDriveWizardPool = null"
      @completed="onPoolWizardDone"
    />

    <ReplaceDriveWizard
      :pool="replaceDriveWizardPool"
      :disks="overview?.disks || []"
      @close="replaceDriveWizardPool = null"
      @completed="onPoolWizardDone"
    />

    <ChangeRAIDWizard
      :pool="changeRAIDWizardPool"
      :disks="overview?.disks || []"
      :pool-volumes="changeRAIDWizardPool ? poolVolumes(changeRAIDWizardPool.id) : []"
      @close="changeRAIDWizardPool = null"
      @completed="onPoolWizardDone"
    />

    <RepairWizard
      :pool="repairWizardPool"
      :disks="overview?.disks || []"
      @close="repairWizardPool = null"
      @completed="onPoolWizardDone"
    />

    <!-- MODAL: POOL SETTINGS -->
    <div v-if="poolSettingsModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="busyAction !== `save-pool-${poolSettingsModal.pool.id}` && (poolSettingsModal = null)">
      <form class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);" @submit.prevent="submitPoolSettings">
        <WindowLoaderOverlay :loading="busyAction === `save-pool-${poolSettingsModal.pool.id}`" label="Saving pool settings..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/85">Storage Pool Settings</div>
            <h3 class="text-sm font-semibold">{{ poolSettingsModal.pool.name }}</h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="poolSettingsModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3.5 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <label class="block space-y-1">
            <span class="font-medium" style="color: var(--puq-text-muted);">Storage Pool Name</span>
            <input v-model="poolSettingsModal.name" type="text" required class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
          </label>
          <label class="block space-y-1">
            <span class="font-medium" style="color: var(--puq-text-muted);">Description</span>
            <input v-model="poolSettingsModal.description" type="text" placeholder="Optional note..." class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
          </label>
          <label class="block space-y-1">
            <span class="font-medium" style="color: var(--puq-text-muted);">Stripe Cache Size (RAID 5 / 6 / PUQ-HR)</span>
            <select v-model="poolSettingsModal.stripeCacheSize" class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);">
              <option value="default">Default stripe cache size (4096 pages)</option>
              <option value="smaller">Smaller stripe cache size (1024 pages - Lower RAM usage)</option>
            </select>
          </label>
          <div class="rounded-xl border p-3 space-y-1" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <label class="flex items-start gap-2.5 cursor-pointer font-medium">
              <input v-model="poolSettingsModal.allowDiscards" type="checkbox" class="mt-0.5 rounded accent-[#0077e6]" />
              <span>Allow TRIM / Discard on encrypted SSD pool (LUKS2 --allow-discards)</span>
            </label>
            <p class="pl-6 text-[11px] leading-snug" style="color: var(--puq-text-muted);">
              Applies online via cryptsetup refresh and Btrfs discard=async remount. Keep disabled for HDD pools or strict flash block privacy.
            </p>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <ActionButton @click="poolSettingsModal = null">Cancel</ActionButton>
            <ActionButton type="submit" variant="primary" :loading="busyAction === `save-pool-${poolSettingsModal.pool.id}`">Save</ActionButton>
          </div>
        </div>
      </form>
    </div>

    <!-- MODAL: BTRFS USAGE DETAILS (WITH SVG DONUT CHART) -->
    <div v-if="usageModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="usageModal = null">
      <div class="w-full max-w-2xl max-h-[85vh] flex flex-col rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <header class="puq-wizard-header flex-shrink-0 flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/85">Btrfs Space Analyzer</div>
            <h3 class="text-sm font-semibold">Usage Details — {{ usageModal.volume.name }}</h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="usageModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs overflow-y-auto flex-1 min-h-0">
          <div v-if="usageDonut" class="flex flex-col sm:flex-row items-center gap-6 rounded-xl border p-4" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <svg viewBox="0 0 110 110" class="h-32 w-32 shrink-0 -rotate-90">
              <circle cx="55" cy="55" r="44" fill="none" stroke="rgba(148,163,184,0.28)" stroke-width="14" />
              <circle cx="55" cy="55" r="44" fill="none" stroke="#0077e6" stroke-width="14" :stroke-dasharray="usageDonut.dataDash" stroke-dashoffset="0" />
              <circle cx="55" cy="55" r="44" fill="none" stroke="#f59e0b" stroke-width="14" :stroke-dasharray="usageDonut.metaDash" :stroke-dashoffset="usageDonut.metaOffset" />
              <g transform="rotate(90 55 55)">
                <text x="55" y="54" text-anchor="middle" dominant-baseline="middle" class="fill-current font-bold text-lg">{{ usageDonut.pct }}%</text>
                <text x="55" y="69" text-anchor="middle" class="fill-current opacity-65 text-[9px]">Used</text>
              </g>
            </svg>

            <div class="flex-1 w-full space-y-2">
              <div class="flex items-center justify-between"><span class="inline-flex items-center gap-2"><span class="h-2.5 w-2.5 rounded-full bg-[#0077e6]" /> Data Used</span><span class="font-mono font-semibold">{{ formatSize(usageDonut.dataUsed) }}</span></div>
              <div class="flex items-center justify-between"><span class="inline-flex items-center gap-2"><span class="h-2.5 w-2.5 rounded-full bg-amber-500" /> Metadata &amp; System</span><span class="font-mono font-semibold">{{ formatSize(usageDonut.metaSys) }}</span></div>
              <div class="flex items-center justify-between"><span class="inline-flex items-center gap-2"><span class="h-2.5 w-2.5 rounded-full bg-slate-400/50" /> Available Free</span><span class="font-mono font-semibold">{{ formatSize(usageDonut.freeEst) }}</span></div>
              <div class="border-t pt-1.5 flex items-center justify-between text-[11px]" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
                <span>Subvolumes</span>
                <span class="font-mono font-semibold">{{ usageModal.usage.top_level_subvolumes?.length ?? usageModal.usage.subvolumes.length }} top-level ({{ usageModal.usage.snapshot_count ?? 0 }} snapshots)</span>
              </div>
            </div>
          </div>

          <div v-if="usageModal.usage.categories?.length" class="rounded-xl border p-4 space-y-2.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="text-[11px] font-semibold uppercase tracking-wider" style="color: var(--puq-text-muted);">Space Breakdown by Consumer</div>
            <div v-for="cat in usageModal.usage.categories" :key="cat.name" class="space-y-1">
              <div class="flex items-center justify-between text-[11px]">
                <span class="font-medium">{{ cat.label }} <span v-if="cat.subvolume" class="font-mono opacity-60">({{ cat.subvolume }})</span></span>
                <span class="font-mono font-semibold">{{ formatSize(cat.bytes) }}</span>
              </div>
              <div class="h-1.5 w-full rounded-full overflow-hidden bg-slate-400/20">
                <div class="h-full rounded-full bg-[#0077e6]" :style="{ width: `${Math.min(100, Math.max(2, Math.round((cat.bytes / Math.max(1, usageModal.usage.device_size_bytes)) * 100)))}%` }" />
              </div>
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-4">
            <button type="button" class="text-[11px] text-[#0077e6] underline cursor-pointer" @click="showUsageSubvolumes = !showUsageSubvolumes">
              {{ showUsageSubvolumes ? 'Hide subvolumes' : `Show all subvolumes (${usageModal.usage.subvolumes.length})` }}
            </button>
            <button type="button" class="text-[11px] text-[#0077e6] underline cursor-pointer" @click="showUsageRaw = !showUsageRaw">
              {{ showUsageRaw ? 'Hide raw btrfs output' : 'Show raw btrfs filesystem usage' }}
            </button>
          </div>

          <div v-if="showUsageSubvolumes" class="space-y-2">
            <input
              v-model="usageSubvolFilter"
              type="text"
              placeholder="Filter subvolumes..."
              class="w-full rounded-lg border px-2.5 py-1.5 text-[11px] bg-transparent outline-none"
              style="border-color: var(--puq-border);"
            />
            <div class="max-h-48 overflow-y-auto rounded-lg border p-2.5 space-y-1 font-mono text-[11px]" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <div
                v-for="sub in usageModal.usage.subvolumes.filter((s) => !usageSubvolFilter.trim() || s.toLowerCase().includes(usageSubvolFilter.trim().toLowerCase()))"
                :key="sub"
                class="truncate"
                :title="sub"
              >
                {{ sub }}
              </div>
              <div v-if="usageModal.usage.subvolumes.length === 0" class="opacity-60">No nested subvolumes</div>
            </div>
          </div>

          <pre v-if="showUsageRaw" class="max-h-44 overflow-auto rounded-lg border p-3 text-[11px] font-mono" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">{{ usageModal.usage.raw_output }}</pre>
        </div>
        <div class="flex-shrink-0 flex justify-end px-5 py-3 border-t" style="border-color: var(--puq-border);">
          <ActionButton @click="usageModal = null">Close</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: VOLUME SETTINGS / MODIFY SIZE (#133-#138) -->
    <div v-if="volSettingsModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="busyAction !== `save-vol-${volSettingsModal.volume.id}` && (volSettingsModal = null)">
      <form class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);" @submit.prevent="submitVolumeSettings">
        <WindowLoaderOverlay
          :loading="busyAction === `save-vol-${volSettingsModal.volume.id}`"
          :label="volSettingsModal.targetSizeMiB > volSettingsModal.currentAllocMiB || volSettingsModal.useMax ? 'Expanding volume file system...' : 'Saving volume settings...'"
        />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/85">Volume Settings</div>
            <h3 class="text-sm font-semibold">{{ volSettingsModal.volume.name }}</h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="volSettingsModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3.5 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <label class="block space-y-1">
            <span class="font-medium" style="color: var(--puq-text-muted);">Volume Name</span>
            <input v-model="volSettingsModal.name" type="text" required class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
          </label>
          <label class="block space-y-1">
            <span class="font-medium" style="color: var(--puq-text-muted);">Description</span>
            <input v-model="volSettingsModal.description" type="text" placeholder="Optional note..." class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
          </label>
          <div class="grid grid-cols-2 gap-3">
            <label class="block space-y-1">
              <span class="font-medium" style="color: var(--puq-text-muted);">Record File Access Time</span>
              <select v-model="volSettingsModal.atimeMode" class="w-full rounded-lg border px-2.5 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);">
                <option value="noatime">Never (noatime)</option>
                <option value="relatime">Relative (relatime)</option>
                <option value="strictatime">Always (strictatime)</option>
              </select>
            </label>
            <label class="block space-y-1">
              <span class="font-medium" style="color: var(--puq-text-muted);">Low Capacity Alert (%)</span>
              <input v-model.number="volSettingsModal.lowCapThreshold" type="number" min="0" max="50" class="w-full rounded-lg border px-3 py-2 font-mono focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
          </div>
          <label class="block space-y-1">
            <span class="font-medium" style="color: var(--puq-text-muted);">Btrfs Transaction Commit Interval</span>
            <select v-model.number="volSettingsModal.commitIntervalSec" class="w-full rounded-lg border px-2.5 py-2 focus:border-[#0077e6] focus:outline-none" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);">
              <option :value="30">30 seconds (Default — balanced crash safety)</option>
              <option :value="60">60 seconds (Reduced SSD metadata wear — UPS recommended)</option>
              <option :value="120">120 seconds (Maximum write coalescing — UPS required)</option>
            </select>
            <p class="text-[11px]" style="color: var(--puq-text-muted);">
              Future UPS on-battery events will automatically revert active volumes to 30 seconds.
            </p>
          </label>

          <div class="rounded-xl border p-3.5 space-y-2.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="font-semibold">Modify Size</div>
            <div class="flex justify-between text-[11px]">
              <span style="color: var(--puq-text-muted);">Current allocated size:</span>
              <span class="font-mono font-medium">{{ volSettingsModal.currentAllocMiB }} MiB ({{ formatSize(volSettingsModal.volume.total_bytes || volSettingsModal.volume.size_bytes) }})</span>
            </div>
            <div class="flex justify-between text-[11px]">
              <span style="color: var(--puq-text-muted);">Max. allocatable size:</span>
              <span class="font-mono font-medium text-[#0077e6]">{{ volSettingsModal.maxAllocMiB }} MiB ({{ formatSize(volSettingsModal.maxAllocMiB * 1024 * 1024) }})</span>
            </div>
            <label class="block space-y-1">
              <span class="font-medium" style="color: var(--puq-text-muted);">Modify allocated size (MiB)</span>
              <div class="flex items-center gap-2">
                <input
                  v-model.number="volSettingsModal.targetSizeMiB"
                  type="number"
                  :min="volSettingsModal.currentAllocMiB"
                  :max="volSettingsModal.maxAllocMiB"
                  class="flex-1 rounded-lg border px-3 py-2 font-mono focus:border-[#0077e6] focus:outline-none"
                  style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
                  @input="volSettingsModal.useMax = false"
                />
                <ActionButton
                  size="xs"
                  :disabled="volSettingsModal.maxAllocMiB <= volSettingsModal.currentAllocMiB"
                  @click="volSettingsModal.targetSizeMiB = volSettingsModal.maxAllocMiB; volSettingsModal.useMax = true"
                >
                  Max
                </ActionButton>
              </div>
            </label>
          </div>

          <div class="flex justify-end gap-2 pt-1">
            <ActionButton @click="volSettingsModal = null">Cancel</ActionButton>
            <ActionButton type="submit" variant="primary" :loading="busyAction === `save-vol-${volSettingsModal.volume.id}`">Save</ActionButton>
          </div>
        </div>
      </form>
    </div>

    <!-- MODAL: 3-STEP REMOVE WITH ENTER PASSWORD -->
    <RemoveStorageModal
      :target="confirmRemove"
      :blocking-roles="confirmRemoveBlockingRoles"
      :is-crashed="isConfirmRemoveCrashed"
      @close="confirmRemove = null"
      @removed="onRemoveCompleted"
      @open-storage-locations="emit('open-app', 'control-panel', 'storage-locations')"
    />

    <!-- GRAPHICAL HYBRID RAID LAYOUT VISUALIZER -->
    <PoolTopologyModal
      :open="Boolean(topologyPool)"
      :pool="topologyPool"
      :disks="overview?.disks || []"
      @close="topologyPool = null"
    />

    <!-- UNIFIED STORAGE TASK QUEUE -->
    <div v-if="showTaskMonitor" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="showTaskMonitor = false">
      <div class="w-full max-w-4xl">
        <BaseTaskMonitor :open="showTaskMonitor" initial-zone="storage" @close="showTaskMonitor = false" />
      </div>
    </div>

    <!-- MODAL: SCRUB SCHEDULE & GLOBAL SETTINGS -->
    <div v-if="showSettingsModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="busyAction !== 'save-settings' && (showSettingsModal = null)">
      <form class="relative w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);" @submit.prevent="saveStorageSettings">
        <WindowLoaderOverlay :loading="busyAction === 'save-settings'" label="Saving settings..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">{{ showSettingsModal === 'scrub' ? 'Schedule Data Scrubbing' : 'Global Storage Settings' }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="showSettingsModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3 text-xs max-h-[78vh] overflow-y-auto">
          <InlineErrorAlert :message="modalErr" />

          <!-- SCHEDULE DATA SCRUBBING -->
          <template v-if="showSettingsModal === 'scrub'">
            <div class="space-y-3 rounded-xl border p-3.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <label class="flex items-center gap-2 cursor-pointer font-medium">
                <input v-model="draftSettings.scrub_schedule.enabled" type="checkbox" class="accent-[#0077e6]" />
                <span>Enable data scrubbing schedule</span>
              </label>
              <div v-if="draftSettings.scrub_schedule.enabled" class="space-y-3 pt-1">
                <div v-if="(draftSettings.scrub_schedule.target_pools || []).length > 0" class="space-y-1">
                  <span style="color: var(--puq-text-muted);">Storage Pool Priority</span>
                  <div class="rounded-lg border divide-y" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
                    <div v-for="(pid, idx) in draftSettings.scrub_schedule.target_pools" :key="pid" class="flex items-center justify-between px-3 py-1.5">
                      <span>{{ idx + 1 }}. {{ poolNameByID(pid) }}</span>
                      <div class="flex items-center gap-1">
                        <button type="button" :disabled="idx === 0" class="rounded p-1 hover:bg-black/5 disabled:opacity-30 cursor-pointer" @click="moveScrubPool(idx, -1)"><ArrowUp class="h-3.5 w-3.5" /></button>
                        <button type="button" :disabled="idx === draftSettings.scrub_schedule.target_pools.length - 1" class="rounded p-1 hover:bg-black/5 disabled:opacity-30 cursor-pointer" @click="moveScrubPool(idx, 1)"><ArrowDown class="h-3.5 w-3.5" /></button>
                      </div>
                    </div>
                  </div>
                </div>

                <label class="block space-y-1">
                  <span style="color: var(--puq-text-muted);">Frequency</span>
                  <select v-model="draftSettings.scrub_schedule.frequency" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
                    <option value="weekly">Weekly</option>
                    <option value="monthly">Monthly (Recommended)</option>
                    <option value="quarterly">Quarterly</option>
                    <option value="semiannual">Repeat every six months</option>
                  </select>
                </label>

                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="draftSettings.scrub_schedule.use_time_grid" type="checkbox" class="accent-[#0077e6]" />
                  <span>Run data scrubbing only during specific periods</span>
                </label>

                <div v-if="draftSettings.scrub_schedule.use_time_grid" class="flex items-center justify-between">
                  <span style="color: var(--puq-text-muted);">Allowed execution window</span>
                  <ActionButton size="xs" @click="openTimeGridFor('scrub')">
                    <CalendarClock class="h-3.5 w-3.5" /> Set Time Grid
                  </ActionButton>
                </div>

                <div class="flex items-center justify-between text-[11px]" style="color: var(--puq-text-muted);">
                  <span>Next run time</span>
                  <span class="font-mono">{{ draftSettings.scrub_schedule.next_run || 'On schedule' }}</span>
                </div>
              </div>
            </div>
          </template>

          <!-- GLOBAL SETTINGS (4 ACCORDIONS + SCHEDULED VOLUME MAINTENANCE) -->
          <template v-else>
            <!-- 1. Space Reclamation Schedule -->
            <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <button type="button" class="w-full flex items-center justify-between px-3.5 py-2.5 font-semibold text-left cursor-pointer" @click="openAccordions.reclamation = !openAccordions.reclamation">
                <span>Space Reclamation Schedule</span>
                <span class="text-[10px]" style="color: var(--puq-text-muted);">{{ openAccordions.reclamation ? 'Hide' : 'Show' }}</span>
              </button>
              <div v-if="openAccordions.reclamation" class="px-3.5 pb-3.5 space-y-2.5 border-t pt-2.5" style="border-color: var(--puq-border);">
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="draftSettings.space_reclamation_enabled" type="checkbox" class="accent-[#0077e6]" />
                  <span>Enable space reclamation schedule (SSD TRIM)</span>
                </label>
                <div class="flex items-center justify-between">
                  <span class="text-[11px]" style="color: var(--puq-text-muted);">Only Btrfs volumes support space reclamation.</span>
                  <ActionButton size="xs" @click="openTimeGridFor('reclamation')">
                    <CalendarClock class="h-3.5 w-3.5" /> Set Time Grid
                  </ActionButton>
                </div>
              </div>
            </div>

            <!-- 2. Encryption Key Vault -->
            <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <button type="button" class="w-full flex items-center justify-between px-3.5 py-2.5 font-semibold text-left cursor-pointer" @click="openAccordions.vault = !openAccordions.vault">
                <span>Encryption Key Vault</span>
                <span class="text-[10px]" style="color: var(--puq-text-muted);">{{ openAccordions.vault ? 'Hide' : 'Show' }}</span>
              </button>
              <div v-if="openAccordions.vault" class="px-3.5 pb-3.5 space-y-1.5 border-t pt-2.5 text-[11px]" style="border-color: var(--puq-border);">
                <div class="flex justify-between"><span style="color: var(--puq-text-muted);">Vault Container</span><span class="font-mono text-emerald-400">vault.luks (Unlocked)</span></div>
                <div class="flex justify-between"><span style="color: var(--puq-text-muted);">Protection</span><span class="font-mono">LUKS2 Master Key</span></div>
              </div>
            </div>

            <!-- 3. RAID Resync Speed Limits -->
            <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <button type="button" class="w-full flex items-center justify-between px-3.5 py-2.5 font-semibold text-left cursor-pointer" @click="openAccordions.resync = !openAccordions.resync">
                <span>RAID Resync Speed Limits</span>
                <span class="text-[10px]" style="color: var(--puq-text-muted);">{{ openAccordions.resync ? 'Hide' : 'Show' }}</span>
              </button>
              <div v-if="openAccordions.resync" class="px-3.5 pb-3.5 space-y-2 border-t pt-2.5" style="border-color: var(--puq-border);">
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="draftSettings.resync_mode" type="radio" value="lower" class="accent-[#0077e6]" />
                  <span>Lower impact (1–50 MB/s)</span>
                </label>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="draftSettings.resync_mode" type="radio" value="faster" class="accent-[#0077e6]" />
                  <span>Run faster (50–500 MB/s)</span>
                </label>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="draftSettings.resync_mode" type="radio" value="custom" class="accent-[#0077e6]" />
                  <span>Customize (KB/s)</span>
                </label>
                <div v-if="draftSettings.resync_mode === 'custom'" class="grid grid-cols-2 gap-2 pt-1">
                  <label class="space-y-1">
                    <span class="text-[11px]" style="color: var(--puq-text-muted);">Min KB/s</span>
                    <input v-model.number="draftSettings.speed_limit_min_kb" type="number" min="100" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);" />
                  </label>
                  <label class="space-y-1">
                    <span class="text-[11px]" style="color: var(--puq-text-muted);">Max KB/s</span>
                    <input v-model.number="draftSettings.speed_limit_max_kb" type="number" min="100" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);" />
                  </label>
                </div>
              </div>
            </div>

            <!-- 4. Advanced Repair Settings -->
            <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <button type="button" class="w-full flex items-center justify-between px-3.5 py-2.5 font-semibold text-left cursor-pointer" @click="openAccordions.repair = !openAccordions.repair">
                <span>Advanced Repair Settings</span>
                <span class="text-[10px]" style="color: var(--puq-text-muted);">{{ openAccordions.repair ? 'Hide' : 'Show' }}</span>
              </button>
              <div v-if="openAccordions.repair" class="px-3.5 pb-3.5 space-y-2.5 border-t pt-2.5" style="border-color: var(--puq-border);">
                <label class="flex items-start gap-2 cursor-pointer">
                  <input v-model="draftSettings.fast_repair_enabled" type="checkbox" class="mt-0.5 accent-[#0077e6]" />
                  <div>
                    <div class="font-medium">Enable Fast Repair</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">Skip unused blocks during RAID rebuild to shorten repair time.</div>
                  </div>
                </label>
                <label class="flex items-start gap-2 cursor-pointer">
                  <input v-model="draftSettings.auto_repair_enabled" type="checkbox" class="mt-0.5 accent-[#0077e6]" />
                  <div>
                    <div class="font-medium">Enable Auto Repair</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">Automatically repair degraded pools when a compatible replacement drive is inserted.</div>
                  </div>
                </label>
              </div>
            </div>

            <!-- 5. Scheduled Volume Maintenance (Defragmentation & Btrfs Balance) -->
            <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <button type="button" class="w-full flex items-center justify-between px-3.5 py-2.5 font-semibold text-left cursor-pointer" @click="openAccordions.maintenance = !openAccordions.maintenance">
                <span>Scheduled Volume Maintenance</span>
                <span class="text-[10px]" style="color: var(--puq-text-muted);">{{ openAccordions.maintenance ? 'Hide' : 'Show' }}</span>
              </button>
              <div v-if="openAccordions.maintenance" class="px-3.5 pb-3.5 space-y-3 border-t pt-2.5" style="border-color: var(--puq-border);">
                <div v-if="draftSettings.defrag_schedule" class="space-y-2">
                  <label class="flex items-center gap-2 cursor-pointer font-medium">
                    <input v-model="draftSettings.defrag_schedule.enabled" type="checkbox" class="accent-[#0077e6]" />
                    <span>Enable Btrfs Defragmentation schedule</span>
                  </label>
                  <div v-if="draftSettings.defrag_schedule.enabled" class="flex items-center gap-2">
                    <select v-model="draftSettings.defrag_schedule.frequency" class="flex-1 rounded-lg border px-2.5 py-1" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
                      <option value="weekly">Weekly</option>
                      <option value="monthly">Monthly</option>
                      <option value="quarterly">Quarterly</option>
                      <option value="semiannual">Repeat every six months</option>
                    </select>
                    <ActionButton size="xs" @click="openTimeGridFor('defrag')"><CalendarClock class="h-3.5 w-3.5" /> Time Grid</ActionButton>
                  </div>
                </div>
                <div v-if="draftSettings.balance_schedule" class="space-y-2 pt-1 border-t" style="border-color: var(--puq-border);">
                  <label class="flex items-center gap-2 cursor-pointer font-medium">
                    <input v-model="draftSettings.balance_schedule.enabled" type="checkbox" class="accent-[#0077e6]" />
                    <span>Enable Btrfs Balance schedule</span>
                  </label>
                  <div v-if="draftSettings.balance_schedule.enabled" class="flex items-center gap-2">
                    <select v-model="draftSettings.balance_schedule.frequency" class="flex-1 rounded-lg border px-2.5 py-1" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
                      <option value="weekly">Weekly</option>
                      <option value="monthly">Monthly</option>
                      <option value="quarterly">Quarterly</option>
                      <option value="semiannual">Repeat every six months</option>
                    </select>
                    <ActionButton size="xs" @click="openTimeGridFor('balance')"><CalendarClock class="h-3.5 w-3.5" /> Time Grid</ActionButton>
                  </div>
                </div>
              </div>
            </div>
          </template>

          <div class="flex justify-end gap-2 pt-1">
            <ActionButton @click="showSettingsModal = null">Cancel</ActionButton>
            <ActionButton type="submit" variant="primary" :loading="busyAction === 'save-settings'">Save Settings</ActionButton>
          </div>
        </div>
      </form>
    </div>

    <!-- MODAL: BTRFS VOLUME DATA DEDUPLICATION -->
    <div v-if="volumeDedupModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 p-4" @click.self="closeVolumeDedupModal">
      <div class="relative w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="volumeDedupModal.loading && !volumeDedupModal.report" label="Loading Btrfs deduplication status..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/80">Btrfs Block-Level Data Deduplication (FIDEDUPERANGE)</div>
            <h3 class="text-sm font-semibold">{{ volumeDedupModal.volume.name }} ({{ volumeDedupModal.volume.mount_path }})</h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="closeVolumeDedupModal"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs">
          <InlineErrorAlert :message="volumeDedupModal.error || volumeDedupModal.report?.error || null" />
          <p class="leading-relaxed" style="color: var(--puq-text-muted);">
            Scans shared folders and user homes for identical 1 MiB Btrfs extents (such as duplicate ISOs, VM backups, or copies uploaded via NFS/SMB) and merges them atomically in the Linux kernel with byte-for-byte verification to reclaim disk space.
          </p>

          <div v-if="volumeDedupModal.report" class="space-y-3">
            <div v-if="volumeDedupModal.report.state === 'running'" class="rounded-xl border border-sky-500/40 bg-sky-500/10 p-3.5 space-y-2">
              <div class="flex items-center justify-between font-medium text-sky-200">
                <span class="inline-flex items-center gap-1.5"><PuqLoader variant="spinner" class="h-3.5 w-3.5" /> {{ volumeDedupModal.report.phase || 'Deduplicating...' }}</span>
                <span class="font-mono">{{ volumeDedupModal.report.percent }}%</span>
              </div>
              <div class="h-2 w-full rounded-full bg-slate-800 overflow-hidden">
                <div class="h-full bg-[#0077e6] transition-all duration-300" :style="{ width: `${Math.max(2, volumeDedupModal.report.percent)}%` }" />
              </div>
              <div v-if="volumeDedupModal.report.current_file" class="truncate font-mono text-[11px] text-slate-300">
                {{ volumeDedupModal.report.current_file }}
              </div>
            </div>

            <div class="grid grid-cols-2 gap-2.5">
              <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Reclaimed (Last / Current Run)</div>
                <div class="mt-0.5 text-sm font-mono font-semibold text-emerald-400">{{ formatSize(volumeDedupModal.report.bytes_saved || 0) }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ volumeDedupModal.report.duplicate_extents || 0 }} duplicate extents merged</div>
              </div>
              <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Total Cumulative Space Saved</div>
                <div class="mt-0.5 text-sm font-mono font-semibold text-sky-400">{{ formatSize(volumeDedupModal.report.cumulative_saved_bytes || 0) }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">
                  Already CoW-shared: {{ formatSize(volumeDedupModal.report.already_shared_bytes || 0) }}
                </div>
              </div>
              <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Files Scanned</div>
                <div class="mt-0.5 font-mono font-semibold">{{ volumeDedupModal.report.files_scanned }} / {{ volumeDedupModal.report.files_total }}</div>
                <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">
                  {{ formatSize(volumeDedupModal.report.bytes_scanned || 0) }} / {{ formatSize(volumeDedupModal.report.bytes_total || 0) }}
                </div>
              </div>
              <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Status</div>
                <div class="mt-0.5 font-semibold capitalize">{{ volumeDedupModal.report.state }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">
                  {{ volumeDedupModal.report.finished_at ? formatTimestamp(volumeDedupModal.report.finished_at) : 'Not run yet' }}
                </div>
              </div>
            </div>

            <div v-if="volumeDedupModal.report.note" class="rounded-lg border px-3 py-2 text-[11px]" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
              {{ volumeDedupModal.report.note }}
            </div>
          </div>

          <div class="flex justify-end gap-2 pt-1">
            <ActionButton @click="closeVolumeDedupModal">Close</ActionButton>
            <ActionButton
              v-if="volumeDedupModal.report?.state === 'running'"
              variant="danger"
              :loading="volumeDedupModal.loading"
              @click="cancelVolumeDedup"
            >
              Stop Deduplication
            </ActionButton>
            <ActionButton
              v-else
              variant="primary"
              :loading="volumeDedupModal.loading"
              :disabled="!volumeDedupModal.volume.mounted"
              @click="startVolumeDedup"
            >
              Run Deduplication Now
            </ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CONFIGURE WRITE CACHE (TASK-032) -->
    <div v-if="writeCacheModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="!writeCacheModal.saving && (writeCacheModal = null)">
      <div class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="writeCacheModal.loading || writeCacheModal.saving" :label="writeCacheModal.saving ? 'Applying write cache policy...' : 'Querying drive write cache...'" />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Configure Write Cache — {{ driveLabel(writeCacheModal.disk) }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="writeCacheModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3 text-xs">
          <InlineErrorAlert :message="writeCacheModal.error" />
          <div v-if="writeCacheModal.status" class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-1.5">
            <div class="flex justify-between"><span class="text-slate-400">Device</span><span class="font-mono">{{ writeCacheModal.status.dev_path }}</span></div>
            <div class="flex justify-between"><span class="text-slate-400">Bus / Protocol</span><span class="font-mono">{{ writeCacheModal.status.bus_type || 'SATA' }}</span></div>
            <div class="flex justify-between">
              <span class="text-slate-400">Supported</span>
              <span class="font-mono" :class="writeCacheModal.status.supported ? 'text-emerald-300' : 'text-amber-300'">
                {{ writeCacheModal.status.supported ? `Yes (${writeCacheModal.status.tool || 'auto'})` : 'No' }}
              </span>
            </div>
            <div class="flex justify-between">
              <span class="text-slate-400">Current State</span>
              <span class="font-mono">{{ writeCacheModal.status.supported ? (writeCacheModal.status.enabled ? 'Enabled' : 'Disabled') : 'Unavailable' }}</span>
            </div>
            <div class="flex justify-between">
              <span class="text-slate-400">Persisted Policy</span>
              <span class="font-mono">{{ writeCacheModal.status.persisted === undefined ? 'Default' : (writeCacheModal.status.persisted ? 'Enabled' : 'Disabled') }}</span>
            </div>
            <div class="text-[11px] text-slate-400 pt-1">{{ writeCacheModal.status.message }}</div>
          </div>

          <label v-if="writeCacheModal.status?.supported" class="flex items-start gap-2.5 rounded-xl border border-slate-800 bg-slate-950/50 p-3 cursor-pointer">
            <input v-model="writeCacheModal.enabled" type="checkbox" class="mt-0.5 rounded border-slate-600" />
            <div>
              <div class="font-semibold text-slate-100">Enable drive writeback cache</div>
              <div class="text-[11px] text-slate-400">Improves small synchronous/asynchronous write performance. Disabling slows writes but reduces uncommitted volatile buffer exposure.</div>
            </div>
          </label>

          <label v-if="writeCacheModal.status?.supported && writeCacheModal.enabled" class="flex items-start gap-2.5 rounded-xl border border-amber-500/35 bg-amber-500/10 p-3 text-amber-200 cursor-pointer">
            <input v-model="writeCacheModal.confirmRisk" type="checkbox" class="mt-0.5 rounded border-amber-500" />
            <div class="text-[11px]">
              <strong>Power-loss risk acknowledgement:</strong> Unflushed data in the drive's volatile cache may be lost on unexpected power loss. A UPS is recommended when writeback cache is enabled.
            </div>
          </label>

          <div class="flex justify-end gap-2 pt-2">
            <ActionButton @click="writeCacheModal = null">Cancel</ActionButton>
            <ActionButton
              variant="primary"
              :disabled="!writeCacheModal.status?.supported || writeCacheModal.saving || (writeCacheModal.enabled && !writeCacheModal.confirmRisk)"
              :loading="writeCacheModal.saving"
              @click="applyWriteCache()"
            >
              Apply
            </ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: VOLUME OPERATIONS / HISTORY -->
    <div v-if="activeOpsHistoryVolume" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="volumeOpsHistoryId = null">
      <div class="w-full max-w-2xl rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Operations &amp; History — {{ activeOpsHistoryVolume.name }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="volumeOpsHistoryId = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-2.5 text-xs max-h-[75vh] overflow-y-auto">
          <div
            v-for="meta in opDisplayMeta"
            :key="meta.key"
            class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-1.5"
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="font-semibold text-slate-100">{{ meta.label }}</div>
              <div class="flex items-center gap-2">
                <template v-if="activeOpsHistoryVolume.last_operations?.[meta.key]">
                  <span
                    class="rounded px-2 py-0.5 text-[10px] font-mono uppercase"
                    :class="activeOpsHistoryVolume.last_operations[meta.key].status === 'running'
                      ? 'bg-sky-500/20 text-sky-300'
                      : activeOpsHistoryVolume.last_operations[meta.key].status === 'completed'
                        ? 'bg-emerald-500/20 text-emerald-300'
                        : activeOpsHistoryVolume.last_operations[meta.key].status === 'cancelled'
                          ? 'bg-amber-500/20 text-amber-300'
                          : 'bg-rose-500/20 text-rose-300'"
                  >
                    {{ activeOpsHistoryVolume.last_operations[meta.key].status }}
                  </span>
                </template>
                <span v-else class="text-[11px] text-slate-500">Never run</span>
                <ActionButton
                  v-if="meta.key === 'dedup'"
                  size="xs"
                  @click="openDedupFromHistory()"
                >
                  {{ activeOpsHistoryVolume.dedup_state === 'running' ? 'Live Progress' : 'Open' }}
                </ActionButton>
                <ActionButton
                  v-else-if="meta.key === 'benchmark'"
                  size="xs"
                  @click="openBenchmarkFromHistory()"
                >
                  Open
                </ActionButton>
              </div>
            </div>
            <template v-if="activeOpsHistoryVolume.last_operations?.[meta.key]">
              <div class="text-slate-200">{{ activeOpsHistoryVolume.last_operations[meta.key].summary || '—' }}</div>
              <div v-if="activeOpsHistoryVolume.last_operations[meta.key].details" class="font-mono text-[11px] text-slate-400">
                {{ activeOpsHistoryVolume.last_operations[meta.key].details }}
              </div>
              <div v-if="activeOpsHistoryVolume.last_operations[meta.key].error" class="font-mono text-[11px] text-rose-300">
                {{ activeOpsHistoryVolume.last_operations[meta.key].error }}
              </div>
              <div class="flex flex-wrap gap-3 font-mono text-[10px] text-slate-500">
                <span v-if="activeOpsHistoryVolume.last_operations[meta.key].started_at">Started: {{ formatTimestamp(activeOpsHistoryVolume.last_operations[meta.key].started_at!) }}</span>
                <span v-if="activeOpsHistoryVolume.last_operations[meta.key].finished_at">Finished: {{ formatTimestamp(activeOpsHistoryVolume.last_operations[meta.key].finished_at!) }}</span>
                <span v-if="activeOpsHistoryVolume.last_operations[meta.key].finished_at">Duration: {{ formatOpDuration(activeOpsHistoryVolume.last_operations[meta.key].duration_sec) }}</span>
              </div>
            </template>
          </div>
          <div class="flex justify-end pt-2">
            <ActionButton @click="volumeOpsHistoryId = null">Close</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CONFIRM DEFRAGMENTATION -->
    <div v-if="confirmDefragVolume" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="confirmDefragVolume = null">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Defragment {{ confirmDefragVolume.name }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="confirmDefragVolume = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3 text-xs">
          <p>Are you sure you want to start Btrfs file system defragmentation on <strong>{{ confirmDefragVolume.name }}</strong>?</p>
          <p style="color: var(--puq-text-muted);">System performance may temporarily decrease during defragmentation, and snapshots may consume additional space.</p>
          <div class="flex justify-end gap-2 pt-2">
            <ActionButton @click="confirmDefragVolume = null">No</ActionButton>
            <ActionButton variant="primary" @click="runDefragVolume(confirmDefragVolume)">Yes</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <TimeGridModal
      :open="showTimeGrid"
      :grid="activeTimeGrid"
      @close="showTimeGrid = false"
      @apply="onApplyTimeGrid"
    />

    <!-- MODAL: CONFIRM DEACTIVATE DRIVE -->
    <div v-if="confirmDeactivateDisk" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="!busyAction?.startsWith('deact-') && (confirmDeactivateDisk = null)">
      <div class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="Boolean(busyAction?.startsWith('deact-'))" label="Deactivating drive..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Deactivate {{ driveLabel(confirmDeactivateDisk) }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="confirmDeactivateDisk = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <p class="leading-relaxed">
            Deactivating <strong>Drive {{ confirmDeactivateDisk.bay_number }} ({{ confirmDeactivateDisk.dev_path }})</strong> removes it cleanly from any active storage pool or hot spare role and marks it <strong>Deactivated</strong> until re-activated or replaced.
          </p>
          <div class="flex justify-end gap-2">
            <ActionButton @click="confirmDeactivateDisk = null">Cancel</ActionButton>
            <ActionButton variant="danger" :loading="busyAction === `deact-${confirmDeactivateDisk.name}`" @click="executeDeactivateDisk">Deactivate</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CONFIRM ACTIVATE DRIVE -->
    <div v-if="confirmActivateDisk" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="!busyAction?.startsWith('act-') && (confirmActivateDisk = null)">
      <div class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="Boolean(busyAction?.startsWith('act-'))" label="Activating drive & restoring availability..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Activate {{ driveLabel(confirmActivateDisk) }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="confirmActivateDisk = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <p class="leading-relaxed">
            Activating <strong>Drive {{ confirmActivateDisk.bay_number }} ({{ confirmActivateDisk.dev_path }})</strong> clears failed RAID superblocks/deactivated state so it becomes healthy/available again. Initialize 12 GiB System RAID if needed and use <strong>Repair</strong> or <strong>Create Pool</strong> afterwards. Continue?
          </p>
          <div class="flex justify-end gap-2">
            <ActionButton @click="confirmActivateDisk = null">Cancel</ActionButton>
            <ActionButton variant="emerald" :loading="busyAction === `act-${confirmActivateDisk.name}`" @click="executeActivateDisk">Activate</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CONFIRM CONVERT USB TO INTERNAL STORAGE -->
    <div v-if="confirmUSBInternal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="!busyAction?.startsWith('usb-mode-') && (confirmUSBInternal = null)">
      <div class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="Boolean(busyAction?.startsWith('usb-mode-'))" label="Converting USB drive to Internal Storage..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Use USB Drive as Internal Storage</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="confirmUSBInternal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <p class="leading-relaxed">
            Converting <strong>{{ driveLabel(confirmUSBInternal) }}</strong> to <strong>Internal Storage</strong> will unmount any external partitions, wipe all existing data, and reserve the mandatory <strong>12 GiB System RAID</strong> (<span class="font-mono">md0 + md1</span>) on this drive. Continue?
          </p>
          <div class="flex justify-end gap-2">
            <ActionButton @click="confirmUSBInternal = null">Cancel</ActionButton>
            <ActionButton variant="danger" :loading="busyAction === `usb-mode-${confirmUSBInternal.name}`" @click="setUSBMode(confirmUSBInternal, 'internal')">Erase &amp; Convert</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CONFIRM INITIALIZE DRIVE (12 GiB SYSTEM RAID) -->
    <div v-if="confirmInitDisk" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="!busyAction?.startsWith('sync-') && (confirmInitDisk = null)">
      <div class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="Boolean(busyAction?.startsWith('sync-'))" label="Partitioning & starting 12 GiB system RAID sync..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Initialize {{ driveLabel(confirmInitDisk) }}</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="confirmInitDisk = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <p class="leading-relaxed">
            Initializing <strong>Drive {{ confirmInitDisk.bay_number }} ({{ confirmInitDisk.dev_path }})</strong> partitions the first <strong>12 GiB</strong> (10 GiB OS <span class="font-mono">md0</span> + 2 GiB swap <span class="font-mono">md1</span>) and synchronizes system RAID in the background. Any existing partition table on this drive will be wiped. Continue?
          </p>
          <div class="flex justify-end gap-2">
            <ActionButton @click="confirmInitDisk = null">Cancel</ActionButton>
            <ActionButton variant="primary" :loading="busyAction === `sync-${confirmInitDisk.dev_path}`" @click="executeInitDisk">Initialize</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CONFIRM INITIALIZE ALL DRIVES (BATCH 12 GiB SYSTEM RAID) -->
    <div v-if="confirmInitAll" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="busyAction !== 'sync-all' && (confirmInitAll = false)">
      <div class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <WindowLoaderOverlay :loading="busyAction === 'sync-all'" label="Partitioning & starting parallel system RAID sync..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <h3 class="text-sm font-semibold">Initialize All Uninitialized Drives ({{ overview?.unsynced_system_disks.length ?? 0 }})</h3>
          <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="confirmInitAll = false"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4 text-xs">
          <InlineErrorAlert :message="modalErr" />
          <p class="leading-relaxed">
            The following uninitialized drive(s) will have their first <strong>12 GiB</strong> partitioned (10 GiB OS <span class="font-mono">md0</span> + 2 GiB swap <span class="font-mono">md1</span>) and synchronized into system RAID in one parallel pass:
          </p>
          <div class="rounded-xl border p-3 font-mono text-[11px] space-y-1 max-h-36 overflow-y-auto" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div v-for="diskDev in overview?.unsynced_system_disks || []" :key="diskDev">{{ driveLabelForDev(diskDev) }}</div>
          </div>
          <div class="flex justify-end gap-2">
            <ActionButton @click="confirmInitAll = false">Cancel</ActionButton>
            <ActionButton variant="primary" :loading="busyAction === 'sync-all'" @click="executeInitAll">Initialize All</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: S.M.A.R.T. -->
    <div v-if="smartModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="smartModal = null">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 shadow-2xl">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">S.M.A.R.T. Health Info — {{ driveLabelForDev(smartModal.device) }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="smartModal = null"><X class="h-4 w-4" /></button>
        </div>
        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 space-y-1 font-mono text-[11px]">
          <div>Model: <span class="text-slate-200">{{ smartModal.model || '-' }}</span></div>
          <div>Serial: <span class="text-slate-200">{{ smartModal.serial || 'Unavailable' }}</span></div>
          <div>Temperature: <span class="text-slate-200">{{ smartModal.temp_celsius && smartModal.temp_celsius > 0 ? `${smartModal.temp_celsius} °C` : 'N/A' }}</span></div>
          <div>Status: <span :class="smartModal.supported ? 'text-emerald-300' : 'text-amber-300'">{{ smartModal.message }}</span></div>
        </div>
        <div v-if="smartModal.attributes.length > 0" class="max-h-56 overflow-y-auto border border-slate-800 rounded-lg divide-y divide-slate-800/60">
          <div v-for="attr in smartModal.attributes" :key="attr.id" class="flex justify-between px-3 py-1.5 font-mono text-[11px]">
            <span>{{ attr.id }} · {{ attr.name }}</span>
            <span class="text-sky-300">{{ attr.raw }}</span>
          </div>
        </div>
        <div class="flex justify-end"><ActionButton @click="smartModal = null">Close</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: DRIVE BENCHMARK -->
    <div v-if="benchmarkModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!benchmarkModal.running && closeBenchmarkModal()">
      <div class="relative w-full max-w-3xl max-h-[90vh] overflow-y-auto rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">Benchmark</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="closeBenchmarkModal"><X class="h-4 w-4" /></button>
        </div>
        <div class="flex flex-wrap items-center gap-4 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="flex h-14 w-14 items-center justify-center rounded-xl bg-slate-800 border border-slate-700 text-slate-300">
            <HardDrive class="h-7 w-7" />
          </div>
          <div class="min-w-0 flex-1">
            <div class="font-semibold text-slate-100">{{ driveLabel(benchmarkModal.disk) }} — {{ [benchmarkModal.disk.vendor, benchmarkModal.disk.model].filter(Boolean).join(' ') || benchmarkModal.disk.media_type }}</div>
            <div class="mt-1 grid gap-1 text-[11px] text-slate-400 sm:grid-cols-2">
              <div>Drive size: <span class="font-mono text-slate-200">{{ formatSize(benchmarkModal.state?.size_bytes || benchmarkModal.disk.size_bytes) }}</span></div>
              <div>Free for test: <span class="font-mono text-slate-200">{{ benchmarkFreeLabel() }}</span></div>
              <div>Serial: <span class="font-mono text-slate-200">{{ benchmarkModal.disk.serial || 'Unavailable' }}</span></div>
              <div>Type: <span class="font-mono text-slate-200">{{ benchmarkModal.disk.bus_type || 'SATA' }} / {{ benchmarkModal.disk.media_type }}</span></div>
              <div>Firmware: <span class="font-mono text-slate-200">{{ benchmarkModal.disk.firmware || 'N/A' }}</span></div>
              <div>Path: <span class="font-mono text-slate-200">{{ benchmarkModal.disk.path_label || benchmarkModal.disk.by_path || benchmarkModal.disk.dev_path }}</span></div>
              <div>Latest test: <span class="font-mono text-slate-200">{{ benchmarkModal.state?.record?.run_at ? formatTimestamp(benchmarkModal.state.record.run_at) : '-' }}</span></div>
              <div>Compared test: <span class="font-mono text-slate-200">{{ benchmarkModal.state?.record?.previous_run_at ? formatTimestamp(benchmarkModal.state.record.previous_run_at) : '-' }}</span></div>
              <div>Test type: <span class="font-mono text-slate-200">Read + Write + Mixed</span></div>
              <div>Drive state: <span class="font-mono text-slate-200">{{ benchmarkModal.disk.status }}</span></div>
            </div>
          </div>
        </div>

        <InlineErrorAlert :message="driveToolErr" />
        <div v-if="benchmarkModal.state?.job" class="rounded-xl border border-sky-500/30 bg-sky-500/10 p-3 text-xs text-sky-200 flex items-center gap-2">
          <PuqLoader variant="spinner" v-if="benchmarkModal.state.job.status === 'running'" class="h-4 w-4 shrink-0" />
          <div>
            <template v-if="benchmarkModal.state.job.status === 'queued'">Queued — position {{ benchmarkModal.state.job.queue_position || benchmarkModal.state.queue_position }} in the global benchmark queue.</template>
            <template v-else-if="benchmarkModal.state.job.status === 'running'">Running <span class="font-mono">{{ benchmarkModal.state.job.current_test || 'read' }}</span> ({{ benchmarkModal.state.job.completed_tests }}/{{ benchmarkModal.state.job.total_tests }}) — {{ benchmarkModal.state.job.size_gib || benchmarkModal.sizeGiB }} GiB.</template>
            <template v-else-if="benchmarkModal.state.job.status === 'failed'" class="text-rose-200">{{ benchmarkModal.state.job.error || 'Benchmark failed.' }}</template>
            <template v-else>Completed <span class="font-mono">{{ benchmarkModal.state.job.finished_at ? formatTimestamp(benchmarkModal.state.job.finished_at) : '' }}</span>.</template>
          </div>
        </div>

        <div class="flex flex-wrap items-end gap-3">
          <label class="text-xs space-y-1">
            <span class="block text-slate-400">Test size (GiB)</span>
            <input v-model.number="benchmarkModal.sizeGiB" type="number" min="1" max="100" step="1" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" />
          </label>
          <div class="flex gap-1.5">
            <button v-for="n in [1, 5, 10]" :key="n" type="button" class="rounded-lg border border-slate-700 px-2.5 py-1.5 text-xs hover:bg-slate-800" @click="benchmarkModal.sizeGiB = n">{{ n }} GiB</button>
          </div>
          <ActionButton
            variant="primary"
            :loading="benchmarkModal.running"
            :disabled="benchmarkModal.loading || benchmarkModal.running || Boolean(benchmarkSizeError()) || benchmarkModal.state?.job?.status === 'queued' || benchmarkModal.state?.job?.status === 'running'"
            @click="runBenchmark"
          >
            Run Test Now
          </ActionButton>
          <span class="text-[11px] text-slate-400">Runs Read → Write → Mixed in the background. Max 2 drives run simultaneously; the rest wait in the queue.</span>
        </div>
        <div v-if="benchmarkSizeError()" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
          {{ benchmarkSizeError() }}
        </div>

        <BenchmarkResultCards
          :results="benchmarkModal.state?.record?.results"
          :previous-results="benchmarkModal.state?.record?.previous_results"
          :active-job="benchmarkModal.state?.job"
        />
        <div class="flex justify-end"><ActionButton @click="closeBenchmarkModal">Close</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: VOLUME BENCHMARK -->
    <div v-if="volumeBenchmarkModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!volumeBenchmarkModal.running && closeVolumeBenchmarkModal()">
      <div class="relative w-full max-w-3xl max-h-[90vh] overflow-y-auto rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">Volume Benchmark — {{ volumeBenchmarkModal.volume.name }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="closeVolumeBenchmarkModal"><X class="h-4 w-4" /></button>
        </div>

        <div class="flex flex-wrap items-center gap-4 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="flex h-14 w-14 items-center justify-center rounded-xl bg-slate-800 border border-slate-700 text-sky-300">
            <Database class="h-7 w-7" />
          </div>
          <div class="min-w-0 flex-1">
            <div class="font-semibold text-slate-100">{{ volumeBenchmarkModal.volume.name }} ({{ volumeBenchmarkModal.state?.mount_path || volumeBenchmarkModal.volume.mount_path }})</div>
            <div class="mt-1 grid gap-1 text-[11px] text-slate-400 sm:grid-cols-2">
              <div>Filesystem: <span class="font-mono text-slate-200">{{ (volumeBenchmarkModal.state?.encryption || 'LUKS2').toUpperCase() }} + {{ (volumeBenchmarkModal.state?.fs_type || 'Btrfs').toUpperCase() }}</span></div>
              <div>Total size: <span class="font-mono text-slate-200">{{ formatSize(volumeBenchmarkModal.state?.total_bytes || volumeBenchmarkModal.volume.total_bytes || volumeBenchmarkModal.volume.size_bytes) }}</span></div>
              <div>Free for test: <span class="font-mono text-slate-200">{{ volumeBenchmarkFreeLabel() }}</span></div>
              <div>
                SSD Cache:
                <span class="font-mono font-semibold" :class="volumeBenchmarkModal.state?.has_ssd_cache ? 'text-sky-400' : 'text-slate-300'">
                  {{ volumeBenchmarkModal.state?.has_ssd_cache ? `Attached (${cacheModeLabel(volumeBenchmarkModal.state.cache_mode || '')})` : 'None' }}
                </span>
              </div>
              <div>Latest test: <span class="font-mono text-slate-200">{{ volumeBenchmarkModal.state?.record?.run_at ? formatTimestamp(volumeBenchmarkModal.state.record.run_at) : '-' }}</span></div>
              <div>Compared test: <span class="font-mono text-slate-200">{{ volumeBenchmarkModal.state?.record?.previous_run_at ? formatTimestamp(volumeBenchmarkModal.state.record.previous_run_at) : '-' }}</span></div>
              <div>Test type: <span class="font-mono text-slate-200">Read + Write + Mixed</span></div>
              <div>
                Volume state:
                <span class="font-mono" :class="volumeBenchmarkModal.state?.blocked_reason ? 'text-amber-300' : 'text-emerald-300'">
                  {{ volumeBenchmarkModal.state?.mounted === false ? 'Locked' : (volumeBenchmarkModal.state?.health_status || volumeBenchmarkModal.volume.pool_health_status || 'healthy') }}
                </span>
              </div>
            </div>
          </div>
        </div>

        <InlineErrorAlert :message="volumeBenchmarkErr" />

        <div v-if="volumeBenchmarkModal.state?.blocked_reason" class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200 flex flex-wrap items-center justify-between gap-3">
          <span>{{ volumeBenchmarkModal.state.blocked_reason }}</span>
          <ActionButton
            v-if="!volumeBenchmarkModal.state.mounted"
            size="xs"
            variant="primary"
            :loading="busyAction === `mount-${volumeBenchmarkModal.volume.id}`"
            @click="unlockMountForBenchmark(volumeBenchmarkModal.volume)"
          >
            Unlock &amp; Mount
          </ActionButton>
        </div>

        <div v-if="volumeBenchmarkModal.state?.job" class="rounded-xl border border-sky-500/30 bg-sky-500/10 p-3 text-xs text-sky-200 flex items-center gap-2">
          <PuqLoader variant="spinner" v-if="volumeBenchmarkModal.state.job.status === 'running'" class="h-4 w-4 shrink-0" />
          <div>
            <template v-if="volumeBenchmarkModal.state.job.status === 'queued'">Queued — position {{ volumeBenchmarkModal.state.job.queue_position || volumeBenchmarkModal.state.queue_position }} in the volume benchmark queue.</template>
            <template v-else-if="volumeBenchmarkModal.state.job.status === 'running'">Running <span class="font-mono">{{ volumeBenchmarkModal.state.job.current_test || 'read' }}</span> ({{ volumeBenchmarkModal.state.job.completed_tests }}/{{ volumeBenchmarkModal.state.job.total_tests }}) — {{ volumeBenchmarkModal.state.job.size_gib || volumeBenchmarkModal.sizeGiB }} GiB.</template>
            <template v-else-if="volumeBenchmarkModal.state.job.status === 'failed'" class="text-rose-200">{{ volumeBenchmarkModal.state.job.error || 'Volume benchmark failed.' }}</template>
            <template v-else>Completed <span class="font-mono">{{ volumeBenchmarkModal.state.job.finished_at ? formatTimestamp(volumeBenchmarkModal.state.job.finished_at) : '' }}</span>.</template>
          </div>
        </div>

        <div class="flex flex-wrap items-end gap-3">
          <label class="text-xs space-y-1">
            <span class="block text-slate-400">Test size (GiB)</span>
            <input v-model.number="volumeBenchmarkModal.sizeGiB" type="number" min="1" max="100" step="1" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" />
          </label>
          <div class="flex gap-1.5">
            <button v-for="n in [1, 5, 10]" :key="n" type="button" class="rounded-lg border border-slate-700 px-2.5 py-1.5 text-xs hover:bg-slate-800" @click="volumeBenchmarkModal.sizeGiB = n">{{ n }} GiB</button>
          </div>
          <ActionButton
            variant="primary"
            :loading="volumeBenchmarkModal.running"
            :disabled="volumeBenchmarkModal.loading || volumeBenchmarkModal.running || Boolean(volumeBenchmarkModal.state?.blocked_reason) || Boolean(volumeBenchmarkSizeError()) || volumeBenchmarkModal.state?.job?.status === 'queued' || volumeBenchmarkModal.state?.job?.status === 'running'"
            @click="runVolumeBenchmark"
          >
            Run Test Now
          </ActionButton>
          <span class="text-[11px] text-slate-400">Runs file-based Read → Write → Mixed inside a hidden temporary directory and cleans up automatically.</span>
        </div>

        <div v-if="volumeBenchmarkSizeError()" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
          {{ volumeBenchmarkSizeError() }}
        </div>

        <BenchmarkResultCards
          :results="volumeBenchmarkModal.state?.record?.results"
          :previous-results="volumeBenchmarkModal.state?.record?.previous_results"
          :active-job="volumeBenchmarkModal.state?.job"
        />
        <div class="flex justify-end"><ActionButton @click="closeVolumeBenchmarkModal">Close</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: SSD CACHE ADVISOR -->
    <div v-if="cacheAdvisorModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!cacheAdvisorModal.analyzing && (cacheAdvisorModal = null)">
      <div class="relative w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden max-h-[90vh] overflow-y-auto">
        <WindowLoaderOverlay :loading="cacheAdvisorModal.loading || cacheAdvisorModal.analyzing" :label="cacheAdvisorModal.analyzing ? 'Analyzing working set...' : 'Loading advisor status...'" />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">SSD Cache Advisor (7–30 Days)</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="cacheAdvisorModal = null"><X class="h-4 w-4" /></button>
        </div>
        <InlineErrorAlert :message="cacheAdvisorModal.error" />
        <div class="grid grid-cols-1 sm:grid-cols-3 gap-2 items-end">
          <label class="text-xs space-y-1">
            <span class="text-slate-400">Volume</span>
            <select v-model="cacheAdvisorModal.volumeId" @change="loadCacheAdvisorStatus" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs">
              <option v-for="v in (overview?.volumes || [])" :key="v.id" :value="v.id">{{ v.name }}</option>
            </select>
          </label>
          <label class="text-xs space-y-1">
            <span class="text-slate-400">Analysis Window</span>
            <select v-model.number="cacheAdvisorModal.windowDays" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs">
              <option :value="7">7 days</option>
              <option :value="14">14 days</option>
              <option :value="30">30 days</option>
            </select>
          </label>
          <div class="flex gap-2 justify-end">
            <ActionButton size="xs" @click="exportCacheAdvisorCSV" :disabled="!cacheAdvisorModal.report">Export CSV</ActionButton>
            <ActionButton size="xs" variant="primary" :loading="cacheAdvisorModal.analyzing" @click="runCacheAdvisorAnalysis">Analyze</ActionButton>
          </div>
        </div>

        <div v-if="cacheAdvisorModal.status?.status === 'no_details'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 text-xs text-slate-300">
          <span class="font-semibold text-amber-300">No details available:</span>
          Background I/O sampling has not accumulated hourly buckets yet ({{ cacheAdvisorModal.status.sample_hours }} hours recorded). You can still run an immediate baseline analysis.
        </div>
        <div v-else-if="cacheAdvisorModal.status" class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 text-xs text-slate-300 flex flex-wrap justify-between gap-2">
          <span>Collected: <span class="font-mono text-sky-300">{{ cacheAdvisorModal.status.sample_hours }}</span> hour(s)</span>
          <span v-if="cacheAdvisorModal.status.last_analyzed_at">Last analyzed: <span class="font-mono">{{ new Date(cacheAdvisorModal.status.last_analyzed_at).toLocaleString() }}</span></span>
        </div>

        <div v-if="!cacheAdvisorModal.report && !cacheAdvisorModal.loading" class="rounded-xl border border-dashed border-slate-700 bg-slate-950/40 p-5 text-center text-xs text-slate-400">
          No results yet. Click <span class="text-slate-200 font-semibold">Analyze</span> to generate a cache recommendation.
        </div>

        <div v-if="cacheAdvisorModal.report" class="space-y-3">
          <div class="text-xs text-slate-300">{{ cacheAdvisorModal.report.message }}</div>
          <div class="grid grid-cols-2 sm:grid-cols-4 gap-2 text-xs">
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-2.5">
              <div class="text-[10px] text-slate-400">Recommended Size</div>
              <div class="font-mono text-sm text-sky-300">{{ formatSize(cacheAdvisorModal.report.recommended_bytes) }}</div>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-2.5">
              <div class="text-[10px] text-slate-400">Mode / RAID</div>
              <div class="font-mono text-sm text-slate-200">{{ cacheAdvisorModal.report.recommended_mode }} / {{ cacheAdvisorModal.report.recommended_raid.toUpperCase() }}</div>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-2.5">
              <div class="text-[10px] text-slate-400">Expected Hit Rate</div>
              <div class="font-mono text-sm text-emerald-300">{{ cacheAdvisorModal.report.expected_hit_rate_pct }}%</div>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-2.5">
              <div class="text-[10px] text-slate-400">Confidence</div>
              <div class="font-mono text-sm text-slate-200 capitalize">{{ cacheAdvisorModal.report.confidence }}</div>
            </div>
          </div>

          <div v-if="(cacheAdvisorModal.report.daily_series?.length ?? 0) > 0" class="overflow-x-auto rounded-xl border border-slate-800">
            <table class="w-full text-left text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-1.5">Date (UTC)</th>
                  <th class="px-3 py-1.5">Read</th>
                  <th class="px-3 py-1.5">Write</th>
                  <th class="px-3 py-1.5">Read IOs</th>
                  <th class="px-3 py-1.5">Write IOs</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="d in cacheAdvisorModal.report.daily_series" :key="d.date" class="border-t border-slate-800/70">
                  <td class="px-3 py-1.5 font-mono">{{ d.date }}</td>
                  <td class="px-3 py-1.5 font-mono">{{ formatSize(d.read_bytes) }}</td>
                  <td class="px-3 py-1.5 font-mono">{{ formatSize(d.write_bytes) }}</td>
                  <td class="px-3 py-1.5 font-mono">{{ d.read_ios }}</td>
                  <td class="px-3 py-1.5 font-mono">{{ d.write_ios }}</td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="(cacheAdvisorModal.status?.history?.length ?? 0) > 1" class="space-y-1">
            <div class="text-[11px] font-semibold text-slate-400">Analysis History</div>
            <div class="max-h-28 overflow-y-auto space-y-1">
              <div v-for="(h, idx) in [...(cacheAdvisorModal.status?.history || [])].reverse()" :key="idx" class="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-950/50 px-2.5 py-1 text-[11px]">
                <span class="font-mono text-slate-300">{{ new Date(h.analyzed_at).toLocaleString() }} ({{ h.window_days }}d)</span>
                <span class="font-mono text-sky-300">{{ formatSize(h.recommended_bytes) }} · {{ h.recommended_mode }} · {{ h.expected_hit_rate_pct }}%</span>
              </div>
            </div>
          </div>
        </div>

        <div class="flex justify-end"><ActionButton @click="cacheAdvisorModal = null">Close</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: SSD CACHE CREATE -->
    <div v-if="ssdCacheModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!ssdCacheModal.loading && (ssdCacheModal = null)">
      <div class="relative w-full max-w-xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="ssdCacheModal.loading" label="Creating SSD cache..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">Create SSD Cache — {{ ssdCacheModal.volume.name }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="ssdCacheModal = null"><X class="h-4 w-4" /></button>
        </div>
        <InlineErrorAlert :message="ssdCacheErr" />
        <div class="space-y-1.5 text-xs">
          <label class="flex items-start gap-2"><input type="radio" value="readonly" :checked="ssdCacheModal.mode === 'readonly'" @change="setSSDCacheMode('readonly')" class="mt-0.5 accent-sky-600" /><span><strong>Read-only cache</strong><br /><span class="text-slate-400">RAID 0 on one or more SSD. Losing the cache does not lose volume data.</span></span></label>
          <label class="flex items-start gap-2"><input type="radio" value="readwrite" :checked="ssdCacheModal.mode === 'readwrite'" @change="setSSDCacheMode('readwrite')" class="mt-0.5 accent-sky-600" /><span><strong>Read-write cache</strong><br /><span class="text-slate-400">RAID 1/5/6/10, writeback. Losing the cache may lose dirty data.</span></span></label>
        </div>
        <div class="grid gap-3 sm:grid-cols-2">
          <label class="block text-xs space-y-1">
            <span class="text-slate-400">RAID type</span>
            <select v-model="ssdCacheModal.raidType" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option v-if="ssdCacheModal.mode === 'readonly'" value="raid0">RAID 0 (read-only)</option>
              <template v-if="ssdCacheModal.mode === 'readwrite'">
                <option value="raid1">RAID 1 (min 2 SSD)</option>
                <option value="raid5">RAID 5 (min 3 SSD)</option>
                <option value="raid6">RAID 6 (min 4 SSD)</option>
                <option value="raid10">RAID 10 (min 4 SSD)</option>
              </template>
            </select>
          </label>
          <div class="text-[11px] text-slate-400 self-end">
            Selected {{ ssdCacheModal.disks.length }} SSD; requires {{ ssdCacheMinDisks(ssdCacheModal.raidType) }} for {{ ssdCacheModal.raidType.toUpperCase() }}.
          </div>
        </div>
        <label v-if="ssdCacheModal.mode === 'readwrite'" class="flex items-start gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200">
          <input v-model="ssdCacheModal.riskAck" type="checkbox" class="mt-0.5 accent-amber-500" />
          <span>I understand that data loss may occur if the SSD read-write cache is not removed properly.</span>
        </label>
        <div class="flex flex-wrap items-center gap-2">
          <ActionButton size="xs" @click="runSSDCacheAdvisor">Analyze</ActionButton>
          <span v-if="ssdCacheModal.advisor" class="text-[11px] text-slate-300">{{ ssdCacheModal.advisor.message }} Recommended: {{ formatSize(ssdCacheModal.advisor.recommended_bytes) }}.</span>
        </div>
        <div class="space-y-1.5">
          <div class="text-xs font-medium text-slate-300">Free SSD disks</div>
          <div v-if="freeSSDs.length === 0" class="text-xs text-amber-300">No free SSD/NVMe disks available.</div>
          <label v-for="d in freeSSDs" :key="d.dev_path" class="flex items-center gap-2 text-xs rounded-lg border border-slate-800 bg-slate-950/60 px-3 py-2">
            <input type="checkbox" :checked="ssdCacheModal.disks.includes(d.dev_path)" @change="toggleSSDCacheDisk(d.dev_path)" class="accent-sky-600" />
            <span class="font-mono text-slate-200">{{ driveLabel(d) }}</span>
            <span class="text-slate-400">{{ d.media_type }} · {{ formatSize(d.size_bytes) }} (Free: {{ formatSize(d.free_data_bytes) }})</span>
          </label>
        </div>
        <label class="block text-xs space-y-1">
          <span class="text-slate-400">Allocated cache size (GiB)</span>
          <div class="flex items-center gap-3">
            <input v-model.number="ssdCacheModal.sizeGiB" type="number" min="1" :max="Math.max(1, ssdCacheMaxGiB)" class="w-32 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" />
            <span v-if="ssdCacheMaxGiB > 0" class="text-[11px] text-slate-400">Max: {{ ssdCacheMaxGiB }} GiB</span>
          </div>
        </label>
        <div class="flex justify-end gap-2">
          <ActionButton @click="ssdCacheModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" :loading="ssdCacheModal.loading" :disabled="ssdCacheModal.disks.length < ssdCacheMinDisks(ssdCacheModal.raidType) || (ssdCacheModal.mode === 'readwrite' && !ssdCacheModal.riskAck)" @click="createSSDCache">Apply</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: SSD CACHE REPAIR -->
    <div v-if="ssdCacheRepair" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!ssdCacheRepair.loading && (ssdCacheRepair = null)">
      <div class="relative w-full max-w-xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="ssdCacheRepair.loading" label="Repairing SSD cache..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">Repair SSD Cache — {{ cacheGroupLabel(ssdCacheRepair.cache.pool_id, ssdCacheRepair.cache.id) }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="ssdCacheRepair = null"><X class="h-4 w-4" /></button>
        </div>
        <InlineErrorAlert :message="ssdCacheErr" />
        <div class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200">
          Cache RAID {{ ssdCacheRepair.cache.raid_type.toUpperCase() }} has {{ ssdCacheRepair.cache.missing_slots || 0 }} missing SSD slot(s). Select a compatible free SSD/NVMe or a Hot Spare assigned to this cache/global; the drive is added to the cache RAID and repaired.
        </div>
        <div v-if="cacheRepairCandidates(ssdCacheRepair.cache).length === 0" class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 text-xs text-slate-400">
          No compatible free SSD/NVMe or matching Hot Spare is available. Free up a suitable SSD in HDD/SSD or add a Hot Spare for this cache first.
        </div>
        <div v-else class="space-y-2 max-h-64 overflow-y-auto">
          <label
            v-for="d in cacheRepairCandidates(ssdCacheRepair.cache)"
            :key="d.dev_path"
            class="flex items-start gap-2 rounded-lg border px-3 py-2 text-xs cursor-pointer"
            :class="ssdCacheRepair.diskDev === d.dev_path ? 'border-sky-500/40 bg-sky-500/5' : 'border-slate-800 bg-slate-950/60'"
          >
            <input v-model="ssdCacheRepair.diskDev" type="radio" name="cache-repair-disk" :value="d.dev_path" class="mt-0.5 accent-sky-600" />
            <span>
              <strong class="font-mono text-slate-200">{{ driveLabel(d) }}</strong>
              <span class="ml-1 text-slate-400">{{ d.media_type }} · {{ formatSize(d.size_bytes) }}</span>
              <span class="block text-[10px] text-slate-500">{{ d.status }} · {{ d.bus_type || 'SATA' }}</span>
            </span>
          </label>
        </div>
        <div class="flex justify-end gap-2">
          <ActionButton @click="ssdCacheRepair = null">Cancel</ActionButton>
          <ActionButton variant="primary" :loading="ssdCacheRepair.loading" :disabled="!ssdCacheRepair.diskDev" @click="repairSSDCache">Repair Cache</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: SSD CACHE REMOVE -->
    <div v-if="ssdCacheRemove" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!ssdCacheRemove.loading && (ssdCacheRemove = null)">
      <div class="relative w-full max-w-lg rounded-2xl border border-rose-500/40 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="ssdCacheRemove.loading" :label="ssdCacheRemove.force ? 'Force removing SSD cache...' : 'Saving cached data and removing SSD cache...'" />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-rose-300">Remove SSD Cache</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="ssdCacheRemove = null"><X class="h-4 w-4" /></button>
        </div>
        <InlineErrorAlert :message="ssdCacheErr" />
        <div class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200">
          Flush dirty cache blocks to the volume before detaching. Do not power off during this operation. Removal may take a long time for a read-write cache.
        </div>
        <label class="flex items-start gap-2 rounded-xl border border-slate-800 bg-slate-950/60 p-3 text-xs cursor-pointer">
          <input v-model="ssdCacheRemove.force" type="checkbox" class="mt-0.5 accent-rose-500" />
          <span><strong>Force remove broken cache (discard dirty cache data)</strong><br /><span class="text-slate-400">Use when the cache cannot be flushed or activated after disk failures. Dirty cache blocks may be lost, but data on surviving volume disks is preserved whenever possible; missing cache PVs are cleaned from the VG.</span></span>
        </label>
        <label class="block text-xs space-y-1">
          <span class="text-slate-400">Account password</span>
          <input v-model="ssdCacheRemove.password" type="password" autocomplete="off" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2" />
        </label>
        <div class="flex justify-end gap-2">
          <ActionButton @click="ssdCacheRemove = null">Cancel</ActionButton>
          <ActionButton variant="danger" :loading="ssdCacheRemove.loading" :disabled="!ssdCacheRemove.password" @click="removeSSDCache">{{ ssdCacheRemove.force ? 'Force Remove' : 'Remove Cache' }}</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: SECURE ERASE -->
    <div v-if="secureEraseModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!secureEraseModal.running && (secureEraseModal = null)">
      <div class="relative w-full max-w-lg rounded-2xl border border-rose-500/40 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="secureEraseModal.running" label="Starting drive erase..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-rose-300">Secure Erase — {{ driveLabel(secureEraseModal.disk) }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="secureEraseModal = null"><X class="h-4 w-4" /></button>
        </div>
        <InlineErrorAlert :message="driveToolErr" />
        <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs text-rose-200 space-y-1">
          <div class="font-semibold">This operation is irreversible.</div>
          <div>All data and partition metadata on <strong>{{ driveLabel(secureEraseModal.disk) }}</strong> ({{ secureEraseModal.disk.model || secureEraseModal.disk.dev_path }}, S/N: {{ secureEraseModal.disk.serial || 'N/A' }}, {{ formatSize(secureEraseModal.disk.size_bytes) }}) will be destroyed.</div>
        </div>
        <div class="grid grid-cols-2 gap-2 text-xs">
          <button
            type="button"
            class="rounded-xl border px-3 py-2 text-left transition cursor-pointer"
            :class="secureEraseModal.mode === 'software' ? 'border-rose-500 bg-rose-500/15 text-white' : 'border-slate-700 bg-slate-950 text-slate-300'"
            @click="secureEraseModal.mode = 'software'"
          >
            <div class="font-semibold">Software Overwrite</div>
            <div class="text-[11px] text-slate-400">Zero / One / Random / DoD 3-Pass</div>
          </button>
          <button
            type="button"
            class="rounded-xl border px-3 py-2 text-left transition cursor-pointer"
            :class="secureEraseModal.mode === 'hardware' ? 'border-rose-500 bg-rose-500/15 text-white' : 'border-slate-700 bg-slate-950 text-slate-300'"
            @click="secureEraseModal.mode = 'hardware'"
          >
            <div class="font-semibold">Hardware Secure Erase</div>
            <div class="text-[11px] text-slate-400">ATA / NVMe firmware command</div>
          </button>
        </div>
        <div v-if="secureEraseModal.mode === 'software'" class="space-y-2.5 text-xs rounded-xl border border-slate-800 bg-slate-950/60 p-3">
          <label class="block space-y-1">
            <span class="text-slate-400">Overwrite Method</span>
            <select v-model="secureEraseModal.method" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-2">
              <option value="zero">Zero Fill (1-pass: 0x00)</option>
              <option value="one">One Fill (1-pass: 0xFF)</option>
              <option value="random">Random Data (1-pass)</option>
              <option value="dod_5220_22_m">US DoD 5220.22-M (3-pass: 0x00 → 0xFF → Random + Verification)</option>
            </select>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              :checked="secureEraseModal.method === 'dod_5220_22_m' ? true : secureEraseModal.verify"
              :disabled="secureEraseModal.method === 'dod_5220_22_m'"
              @change="secureEraseModal.verify = ($event.target as HTMLInputElement).checked"
            />
            <span>Verify after wipe (reads entire drive to confirm written pattern)</span>
          </label>
          <div v-if="secureEraseModal.method === 'dod_5220_22_m'" class="text-[11px] text-amber-300">
            US DoD 5220.22-M performs 3 full writes plus 1 full read verification pass and can take several hours on large HDDs.
          </div>
        </div>
        <label class="block text-xs space-y-1">
          <span class="text-slate-400">Account password</span>
          <input v-model="secureEraseModal.password" type="password" autocomplete="off" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2" />
        </label>
        <label class="block text-xs space-y-1">
          <span class="text-slate-400">Type <span class="font-mono text-rose-300">ERASE</span> to confirm</span>
          <input v-model="secureEraseModal.confirmText" type="text" autocomplete="off" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono" />
        </label>
        <div class="flex justify-end gap-2">
          <ActionButton @click="secureEraseModal = null">Cancel</ActionButton>
          <ActionButton variant="danger" :disabled="secureEraseModal.confirmText !== 'ERASE' || !secureEraseModal.password || secureEraseModal.running" :loading="secureEraseModal.running" @click="executeSecureErase">
            {{ secureEraseModal.mode === 'software' ? 'Start Software Wipe' : 'Secure Erase' }}
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: FOREIGN LUKS2 -->
    <div v-if="foreignDevice" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!busyAction?.startsWith('foreign-') && (foreignDevice = null)">
      <div class="relative w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="Boolean(busyAction?.startsWith('foreign-'))" label="Unlocking LUKS2 volume..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">Foreign LUKS2 — {{ foreignDevice }}</h3>
          <button type="button" class="text-slate-400 hover:opacity-75 cursor-pointer" @click="foreignDevice = null"><X class="h-4 w-4" /></button>
        </div>
        <InlineErrorAlert :message="modalErr" />
        <input v-model="foreignPass" type="password" placeholder="Original server master key / passphrase..." class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2" />
        <div class="flex justify-end gap-2">
          <ActionButton :loading="busyAction === 'foreign-unlock'" @click="submitForeign('unlock')"><Lock class="h-3 w-3" /> Unlock Read-Only</ActionButton>
          <ActionButton variant="emerald" :loading="busyAction === 'foreign-adopt'" @click="submitForeign('adopt')">Adopt Native Keyslot</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
