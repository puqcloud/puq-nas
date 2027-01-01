<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess, pushToast } from '../desktop/useToastStore'
import {
  AlertTriangle,
  Box,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Download,
  ExternalLink,
  Globe,
  HardDrive,
  LayoutGrid,
  Lock,
  Package,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Settings,
  ShieldAlert,
  Sparkles,
  Trash2,
  Users,
  Wrench,
  X,
} from 'lucide-vue-next'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import PuqLoader from '../components/PuqLoader.vue'
import BaseTaskMonitor from '../components/BaseTaskMonitor.vue'
import AppConfigModal from '../components/app-center/AppConfigModal.vue'
import AppPortsModal from '../components/app-center/AppPortsModal.vue'
import AppLightboxModal from '../components/app-center/AppLightboxModal.vue'
import { onServerEvent } from '../desktop/useEventStream'
import type { UserPreferences } from '../desktop/types'

interface WindowSpec {
  id: string
  title: string
  path: string
  role: 'user' | 'admin'
  icon?: string
  main_menu?: boolean
  open_mode?: 'window' | 'new_tab' | 'both'
  default_open_mode?: 'window' | 'new_tab'
  default_width?: number
  default_height?: number
}

interface ServiceContainerView {
  name: string
  role: string
  image: string
  container_id?: string
  state: string
  status?: string
}

interface UserInstanceView {
  username: string
  slug: string
  project: string
  status: string
  health: string
  container_id?: string
  data_path?: string
  has_data: boolean
  started_at?: string
  last_active_at?: string
  idle_seconds: number
}

interface AssignedPort {
  id: string
  protocol: string
  container_port: number
  host_port: number
  description?: string
}

interface PortSpec {
  id: string
  protocol: string
  container_port: number
  default_host_port: number
  configurable?: boolean
  description?: string
}

interface StorageSlotSpec {
  id: string
  label: string
  container_path: string
  tier_hint: string
  required: boolean
}

interface ConfigFieldSpec {
  key: string
  label: string
  description?: string
  type: 'string' | 'number' | 'boolean' | 'password' | 'select'
  required?: boolean
  default?: string | number | boolean
  options?: string[]
}

interface LicenseSpec {
  spdx: string
  proprietary?: boolean
  eula_file?: string
  eula_url?: string
}

interface InstalledAppView {
  id: string
  name: string
  version: string
  category: string
  developer: string
  description: string
  execution_mode: string
  status: string
  health: string
  docker_access: string
  has_icon?: boolean
  icon_url?: string
  windows: WindowSpec[]
  window_open_modes?: Record<string, string>
  auto_update_mode?: string
  idle_sleep_minutes?: number
  services?: ServiceContainerView[]
  storage_slots?: StorageSlotSpec[]
  slot_volume_ids?: Record<string, string>
  assigned_ports?: Record<string, AssignedPort>
  assigned_gpus?: string[]
  has_rollback?: boolean
  hardware_bindings?: HardwareBindingsView
  permissions?: string[]
  config_schema?: ConfigFieldSpec[]
  config_values?: Record<string, string | number | boolean>
  screenshot_urls?: string[]
  release_notes?: string[]
  beta?: boolean
  source?: string
  source_type?: string
  installed_at: string
  last_error?: string
  data_missing?: boolean
  repair_needed?: boolean
  repair_reason?: string
  storage_broken?: boolean
  storage_read_only?: boolean
  storage_error?: string
}

interface CatalogAppInfo {
  id: string
  name: string
  version: string
  category: string
  developer: string
  description: string
  source: string
  source_type?: string
  beta: boolean
  important_update?: boolean
  release_notes?: string[]
  has_icon?: boolean
  icon_url?: string
  installed: boolean
  installed_version?: string
  update_available: boolean
  important_update_available?: boolean
  docker_access: string
  windows: WindowSpec[]
  storage_slots?: StorageSlotSpec[]
  ports?: PortSpec[]
  config_schema?: ConfigFieldSpec[]
  screenshot_urls?: string[]
  license?: LicenseSpec
  eula_sha256?: string
  license_accepted?: boolean
}

interface AcceptedLicenseRecord {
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

interface EngineStatus {
  state: string
  phase?: string
  volume_id?: string
  volume_name?: string
  data_root?: string
  version?: string
  storage_driver?: string
  last_error?: string
}

interface VolumeItem {
  volume_id: string
  name: string
  pool_name: string
  mounted: boolean
  free_bytes: number
}

interface PackageSource {
  id: string
  name: string
  url: string
  enabled?: boolean
}

interface AppCenterSettings {
  default_apps_volume_id?: string
  notify_email: boolean
  notify_desktop: boolean
  show_beta_packages: boolean
  developer_mode: boolean
  auto_update_enabled: boolean
  auto_update_policy: 'important' | 'all' | 'selected'
  package_auto_update: Record<string, string>
  package_sources: PackageSource[]
}

interface AppImageView {
  id: string
  short_id: string
  repo_tags: string[]
  size_bytes: number
  created_at?: string
  scope: 'app' | 'user' | 'unscoped'
  app_id?: string
  app_name?: string
  used_by_apps?: string[]
  active_containers: number
  dangling: boolean
  in_use: boolean
  protected_user: boolean
  deletable: boolean
  status_reason: string
}

interface AppImagesOverview {
  images: AppImageView[]
  total_count: number
  total_bytes: number
  reclaimable_count: number
  reclaimable_bytes: number
}

interface PruneScheduleTask {
  id: string
  name: string
  type: string
  enabled: boolean
  schedule: {
    frequency: string
    weekdays?: number[]
    day_of_month?: number
    start_time: string
  }
  next_run_at?: string
  last_run_at?: string
  last_status?: string
  running?: boolean
}

interface AppGarbageItem {
  id: string
  app_id: string
  kind: string
  reason: string
  slot_id?: string
  label: string
  host_path: string
  volume_id?: string
  volume_name?: string
  size_bytes: number
  subvolume_count: number
  deletable: boolean
  protected_note?: string
  mod_time?: string
}

interface AppGarbageGroup {
  app_id: string
  app_name: string
  developer?: string
  last_version?: string
  app_installed: boolean
  uninstalled_at?: string
  reclaimable_bytes: number
  reclaimable_count: number
  items: AppGarbageItem[]
}

interface AppGarbageOverview {
  groups: AppGarbageGroup[]
  orphan_apps_count: number
  reclaimable_items_count: number
  reclaimable_bytes: number
  protected_refs_count: number
  tracked_apps_count: number
}

type NavTab = 'installed' | 'all' | 'beta' | 'community' | 'images' | 'garbage'
interface NavState {
  tab: NavTab
  detailId: string | null
}

const props = defineProps<{
  isAdmin: boolean
  initialSection?: string
  effectiveAppPerms?: Record<string, string>
  userPrefs?: UserPreferences | null
  onSaveUserPrefs?: (overrides: Partial<UserPreferences>) => Promise<void>
}>()

const emit = defineEmits<{
  (e: 'open-app-window', payload: { appId: string; title: string; path: string; iconUrl?: string; openMode?: 'window' | 'new_tab' | 'both'; width?: number; height?: number }): void
  (e: 'open-system-app', appId: string, section?: string): void
  (e: 'apps-updated'): void
}>()

const loading = ref(true)
const busy = ref(false)
const busyLabel = ref('Applying app operation...')
const errorMsg = ref<string | null>(null)
const busyMap = ref<Record<string, boolean>>({})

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

const engine = ref<EngineStatus>({ state: 'running' })
const volumes = ref<VolumeItem[]>([])
const installedApps = ref<InstalledAppView[]>([])
const catalogApps = ref<CatalogAppInfo[]>([])
const settings = ref<AppCenterSettings>({
  default_apps_volume_id: '',
  notify_email: false,
  notify_desktop: true,
  show_beta_packages: false,
  developer_mode: false,
  auto_update_enabled: false,
  auto_update_policy: 'important',
  package_auto_update: {},
  package_sources: [],
})

// Navigation history (< and >)
const navHistory = ref<NavState[]>([{ tab: 'installed', detailId: null }])
const navIndex = ref(0)
const currentNav = computed(() => navHistory.value[navIndex.value] || { tab: 'installed', detailId: null })
const activeTab = computed(() => currentNav.value.tab)
const detailAppId = computed(() => currentNav.value.detailId)
const canGoBack = computed(() => navIndex.value > 0)
const canGoForward = computed(() => navIndex.value < navHistory.value.length - 1)

function navigateTo(tab: NavTab, detailId: string | null = null) {
  const cur = currentNav.value
  if (cur.tab === tab && cur.detailId === detailId) return
  const next = navHistory.value.slice(0, navIndex.value + 1)
  next.push({ tab, detailId })
  navHistory.value = next
  navIndex.value = next.length - 1
  detailMenuOpen.value = false
}

function goBack() {
  if (!canGoBack.value) return
  navIndex.value -= 1
  detailMenuOpen.value = false
}

function goForward() {
  if (!canGoForward.value) return
  navIndex.value += 1
  detailMenuOpen.value = false
}

watch(
  () => props.initialSection,
  (sec) => {
    const raw = (sec || '').trim().toLowerCase()
    if (!raw) return
    const mapped = raw === 'updates' ? 'installed' : raw
    if (['installed', 'all', 'beta', 'community', 'images', 'garbage'].includes(mapped)) {
      navigateTo(mapped as NavTab, null)
    }
  },
  { immediate: true },
)

// Filters & Sorting
const searchQuery = ref('')
const selectedCategory = ref('all')
const sortBy = ref<'name' | 'category'>('name')
const detailMenuOpen = ref(false)
const installingAppId = ref<string | null>(null)

// Manual Install + Confirm Settings Wizard
const wizardOpen = ref(false)
const wizardStep = ref<'upload' | 'confirm' | 'installing'>('upload')
const wizardSourceKind = ref<'catalog' | 'manual'>('catalog')
const wizardFile = ref<File | null>(null)
const wizardFileInput = ref<HTMLInputElement | null>(null)
const wizardManifest = ref<{
  id: string
  name: string
  version: string
  developer: string
  category: string
  description: string
  docker_access: string
  windows: WindowSpec[]
  storage_slots?: StorageSlotSpec[]
  ports?: PortSpec[]
  config_schema?: ConfigFieldSpec[]
  license?: LicenseSpec
} | null>(null)
const wizardEulaText = ref('')
const wizardEulaAccepted = ref(true)
const wizardRunAfter = ref(true)
const wizardSlotVolumes = ref<Record<string, string>>({})
const wizardPorts = ref<Record<string, number>>({})
const wizardConfigValues = ref<Record<string, string | number | boolean>>({})
const wizardGPUs = ref<string[]>([])
const wizardWindowModes = ref<Record<string, 'window' | 'new_tab'>>({})
const wizardConfirmPassword = ref('')
const wizardError = ref<string | null>(null)
const wizardNotice = ref<string | null>(null)
const cancellingAppIds = ref<string[]>([])
const activeInstallXhr = ref<XMLHttpRequest | null>(null)
const activeInstallAbort = ref<AbortController | null>(null)
const activeUpdateAbort = ref<AbortController | null>(null)

// Settings Modal (4 tabs)
const showSettingsModal = ref(false)
const settingsTab = ref<'general' | 'auto-update' | 'sources' | 'licenses'>('general')
const acceptedLicenses = ref<AcceptedLicenseRecord[]>([])
const licensesLoading = ref(false)
const updateEulaModal = ref<{
  appIds: string[]
  appName: string
  version: string
  spdx: string
  eulaText: string
  accepted: boolean
} | null>(null)
const licenseViewerModal = ref<{
  appName: string
  version: string
  spdx: string
  eulaText: string
  accepted: boolean
} | null>(null)
const updatingAppIds = ref<string[]>([])
const updateError = ref<string | null>(null)
const draftSettings = ref<AppCenterSettings>({
  default_apps_volume_id: '',
  notify_email: false,
  notify_desktop: true,
  show_beta_packages: false,
  developer_mode: false,
  auto_update_enabled: false,
  auto_update_policy: 'important',
  package_auto_update: {},
  package_sources: [],
})
const selectedSourceIdx = ref<number | null>(null)
const sourceEditor = ref<{ mode: 'add' | 'edit'; idx: number; name: string; url: string } | null>(null)
const settingsError = ref<string | null>(null)

// Uninstall & Ports & Per-User Instances
interface AppOperationProgress {
  app_id: string
  app_name?: string
  operation: 'install' | 'uninstall' | 'repair' | 'update' | 'start' | 'stop' | 'restart' | 'move_storage' | 'rollback' | string
  state: 'running' | 'completed' | 'failed' | 'cancelled'
  stage: string
  message: string
  percent: number
  step_index: number
  step_total: number
  can_cancel?: boolean
  current_image?: string
  downloaded_bytes?: number
  total_bytes?: number
  error?: string
  updated_at: string
}

const opProgressByApp = ref<Record<string, AppOperationProgress>>({})
const uninstallTarget = ref<InstalledAppView | null>(null)
const uninstallDeleteData = ref(false)
const uninstalling = ref(false)
const uninstallError = ref<string | null>(null)
const repairingAppId = ref<string | null>(null)
const portsModalApp = ref<InstalledAppView | null>(null)
const portsDraft = ref<Record<string, number>>({})
const configModalApp = ref<InstalledAppView | null>(null)
const configDraft = ref<Record<string, string | number | boolean>>({})
const configError = ref<string | null>(null)
const screenshotPreviewUrl = ref<string | null>(null)
const gpusModalApp = ref<InstalledAppView | null>(null)
const gpusDraft = ref<string[]>([])

interface HardwareBindingsView {
  display_mode: string
  connectors?: string[]
  input_ids?: string[]
  usb_keys?: string[]
  audio_sinks?: string[]
}

interface HardwareInventoryView {
  displays: Array<{ id: string; card: string; connector: string; status: string; claimed_by?: string }>
  inputs: Array<{ id: string; path: string; kind: string }>
  audio: string[]
  bluetooth: string[]
  usb: string[]
}

const hardwareModalApp = ref<InstalledAppView | null>(null)
const hardwareInventory = ref<HardwareInventoryView | null>(null)
const hardwareLoading = ref(false)
const hardwareDraft = ref<HardwareBindingsView>({
  display_mode: 'none',
  connectors: [],
  input_ids: [],
  usb_keys: [],
  audio_sinks: [],
})

const moveStorageModalApp = ref<InstalledAppView | null>(null)
const moveSlotId = ref('')
const moveTargetVolumeId = ref('')

interface AppGPUTargetItem {
  cdi_device: string
  vendor: string
  index: number
  is_all?: boolean
  label: string
  pci_slot?: string
  device_nodes?: string[]
  shared_ready: boolean
  assigned_apps?: string[]
}

interface LocationRoleSummary {
  role: string
  label: string
  subvolume: string
  status: string
  volume_id?: string
}

const availableGPUs = ref<AppGPUTargetItem[]>([])
const locationRoles = ref<LocationRoleSummary[]>([])
const dockerRoleConfigured = computed(() => {
  const role = locationRoles.value.find((r) => r.role === 'docker_engine')
  if (role) {
    return role.status === 'configured' || role.status === 'migrating'
  }
  return Boolean(engine.value?.volume_id)
})
const unconfiguredAppRoles = computed(() =>
  locationRoles.value.filter(
    (r) =>
      (r.role === 'docker_engine' || r.role === 'default_apps' || r.role === 'temp_storage') &&
      r.status === 'unassigned',
  ),
)
const userInstances = ref<UserInstanceView[]>([])
const instancesLoading = ref(false)
const instanceIdleMinutes = ref(15)

// Container Images & Scheduled Cleanup
const imagesOverview = ref<AppImagesOverview>({
  images: [],
  total_count: 0,
  total_bytes: 0,
  reclaimable_count: 0,
  reclaimable_bytes: 0,
})
const imagesLoading = ref(false)
const garbageOverview = ref<AppGarbageOverview>({
  groups: [],
  orphan_apps_count: 0,
  reclaimable_items_count: 0,
  reclaimable_bytes: 0,
  protected_refs_count: 0,
  tracked_apps_count: 0,
})
const garbageLoading = ref(false)
const garbageConfirmModal = ref<{
  title: string
  label: string
  itemIds?: string[]
  appIds?: string[]
  all?: boolean
} | null>(null)
const pruneNotice = ref<string | null>(null)
watch(pruneNotice, (v) => {
  if (v) {
    pushSuccess(v, 'App Center')
    pruneNotice.value = null
  }
})
const pruneTask = ref<PruneScheduleTask | null>(null)
const pruneTaskDraft = ref<{
  enabled: boolean
  frequency: 'daily' | 'weekly' | 'monthly'
  weekday: number
  day_of_month: number
  start_time: string
}>({
  enabled: true,
  frequency: 'weekly',
  weekday: 0,
  day_of_month: 1,
  start_time: '03:30',
})

const updatesAvailable = computed(() => catalogApps.value.filter((c) => c.installed && c.update_available))

const availableCategories = computed(() => {
  const cats = new Set<string>()
  for (const c of catalogApps.value) {
    if (c.category) cats.add(c.category)
  }
  return Array.from(cats).sort()
})

function activeAppOp(appId?: string | null): AppOperationProgress | null {
  const id = (appId || '').trim()
  if (!id) return null
  const op = opProgressByApp.value[id]
  if (op && op.state === 'running') return op
  if (installingAppId.value === id) {
    return {
      app_id: id,
      operation: 'install',
      state: 'running',
      stage: 'validating',
      message: 'Installing application...',
      percent: 5,
      step_index: 1,
      step_total: 6,
      can_cancel: true,
      updated_at: new Date().toISOString(),
    }
  }
  return null
}

function appOpStatusLabel(op: AppOperationProgress): string {
  switch (op.operation) {
    case 'install': return 'Installing'
    case 'uninstall': return 'Uninstalling'
    case 'update': return 'Updating'
    case 'start': return 'Starting'
    case 'stop': return 'Stopping'
    case 'restart': return 'Restarting'
    case 'repair': return 'Repairing'
    case 'move_storage': return 'Moving Storage'
    case 'rollback': return 'Rolling Back'
    case 'configure':
    case 'update_ports':
    case 'update_gpus':
    case 'update_hardware':
      return 'Applying Settings'
    default:
      return op.operation ? op.operation.replace(/_/g, ' ') : 'Working'
  }
}

function appOpTextClass(op: AppOperationProgress): string {
  if (op.operation === 'uninstall') return 'text-rose-500'
  if (op.operation === 'update') return 'text-emerald-600'
  if (op.operation === 'stop' || op.operation === 'repair' || op.operation === 'rollback') return 'text-amber-600'
  return 'text-[#0077e6]'
}

function appOpBarClass(op: AppOperationProgress): string {
  if (op.operation === 'uninstall') return 'bg-rose-500'
  if (op.operation === 'update') return 'bg-emerald-600'
  if (op.operation === 'stop' || op.operation === 'repair' || op.operation === 'rollback') return 'bg-amber-500'
  return 'bg-[#0077e6]'
}

const installingPlaceholderApps = computed(() => {
  const installedIds = new Set(installedApps.value.map((a) => a.id))
  const out: Array<{ id: string; name: string; icon_url?: string; has_icon?: boolean; op: AppOperationProgress }> = []
  for (const op of Object.values(opProgressByApp.value)) {
    if (op.state !== 'running' || op.operation !== 'install' || installedIds.has(op.app_id)) continue
    const cat = catalogApps.value.find((c) => c.id === op.app_id)
    out.push({
      id: op.app_id,
      name: cat?.name || op.app_name || op.app_id,
      icon_url: cat?.icon_url,
      has_icon: cat?.has_icon,
      op,
    })
  }
  return out
})

const filteredInstalled = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  const list = installedApps.value.filter((a) => {
    if (!q) return true
    return (
      a.name.toLowerCase().includes(q) ||
      a.id.toLowerCase().includes(q) ||
      a.category.toLowerCase().includes(q) ||
      a.developer.toLowerCase().includes(q)
    )
  })
  return [...list].sort((a, b) =>
    sortBy.value === 'category' ? a.category.localeCompare(b.category) || a.name.localeCompare(b.name) : a.name.localeCompare(b.name),
  )
})

const wizardSourceName = ref('PUQ Software Official')
const wizardSourceType = ref('official')

function getRepoBadge(sourceType?: string, sourceName?: string): { label: string; fullName: string; classes: string } {
  const st = (sourceType || '').toLowerCase()
  const sn = (sourceName || '').trim()
  if (st === 'dev' || sn.toLowerCase().includes('dev')) {
    return {
      label: 'Dev',
      fullName: sn || 'PUQ Software Dev',
      classes: 'border-amber-500/35 bg-amber-500/12 text-amber-600 dark:text-amber-400',
    }
  }
  if (st === 'manual' || sn.toLowerCase().includes('manual')) {
    return {
      label: 'Manual',
      fullName: sn || 'Manual (.puqapp)',
      classes: 'border-slate-500/30 bg-slate-500/10 text-slate-600 dark:text-slate-300',
    }
  }
  if (st === 'custom' || (sn !== '' && st !== 'official' && sn.toLowerCase() !== 'official' && sn.toLowerCase() !== 'puq software official')) {
    return {
      label: sn || 'Custom',
      fullName: sn || 'Custom Repository',
      classes: 'border-indigo-500/35 bg-indigo-500/12 text-indigo-600 dark:text-indigo-400',
    }
  }
  return {
    label: 'Official',
    fullName: 'PUQ Software Official',
    classes: 'border-sky-500/35 bg-sky-500/12 text-[#0077e6]',
  }
}

const filteredCatalog = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  const list = catalogApps.value.filter((c) => {
    if (activeTab.value === 'beta' && !c.beta) return false
    if (activeTab.value === 'community' && c.source_type !== 'custom') return false
    if (activeTab.value === 'all' && c.beta && !settings.value.show_beta_packages && c.source_type !== 'dev') return false
    if (selectedCategory.value !== 'all' && c.category !== selectedCategory.value) return false
    if (!q) return true
    return (
      c.name.toLowerCase().includes(q) ||
      c.id.toLowerCase().includes(q) ||
      c.category.toLowerCase().includes(q) ||
      c.developer.toLowerCase().includes(q)
    )
  })
  return [...list].sort((a, b) =>
    sortBy.value === 'category' ? a.category.localeCompare(b.category) || a.name.localeCompare(b.name) : a.name.localeCompare(b.name),
  )
})

const detailInstalled = computed(() => installedApps.value.find((a) => a.id === detailAppId.value) || null)
const detailCatalog = computed(() => catalogApps.value.find((c) => c.id === detailAppId.value) || null)
const detailScreenshots = computed(() => detailInstalled.value?.screenshot_urls || detailCatalog.value?.screenshot_urls || [])
const recommendedPackages = computed(() => {
  const curId = detailAppId.value
  const curCat = detailInstalled.value?.category || detailCatalog.value?.category || ''
  if (!curId) return []
  const candidates = catalogApps.value.filter(
    (c) => c.id !== curId && (!c.beta || settings.value.show_beta_packages || c.source_type === 'dev'),
  )
  const sameCat = candidates.filter((c) => c.category === curCat)
  const others = candidates.filter((c) => c.category !== curCat)
  return [...sameCat, ...others].slice(0, 4)
})

function formatDateUS(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const mm = String(d.getMonth() + 1).padStart(2, '0')
  const dd = String(d.getDate()).padStart(2, '0')
  const yyyy = d.getFullYear()
  return `${mm}/${dd}/${yyyy}`
}

function getVolumeName(volId?: string): string {
  if (!volId) return 'System Default'
  return volumes.value.find((v) => v.volume_id === volId)?.name || volId
}

function canOpenWindow(app: { id: string }, w: WindowSpec): boolean {
  if (props.isAdmin) return true
  const perms = props.effectiveAppPerms
  if (!perms) return w.role !== 'admin'
  const epKey = `app:${app.id}:${w.id}`
  if (perms[epKey] === 'allow') return true
  if (perms[epKey] === 'deny') return false
  const prefix = `app:${app.id}:`
  const hasPerWindow = Object.keys(perms).some((k) => k.startsWith(prefix))
  if (!hasPerWindow && w.role !== 'admin') {
    return perms[`app:${app.id}`] === 'allow'
  }
  return false
}

function primaryWindow(app: InstalledAppView): WindowSpec | null {
  const wins = (app.windows || []).filter((w) => canOpenWindow(app, w))
  return wins.find((w) => w.role === 'user') || wins[0] || null
}

function effectiveWindowMode(app: InstalledAppView, win: WindowSpec): 'window' | 'new_tab' {
  if (win.open_mode === 'window') return 'window'
  if (win.open_mode === 'new_tab') return 'new_tab'
  const entryId = `puqapp:${app.id}:${win.id}`
  const userMode = props.userPrefs?.app_open_modes?.[entryId]
  if (userMode === 'window' || userMode === 'new_tab') return userMode
  const adminMode = app.window_open_modes?.[win.id]
  if (adminMode === 'window' || adminMode === 'new_tab') return adminMode
  return win.default_open_mode === 'new_tab' ? 'new_tab' : 'window'
}

function openAppWindow(app: InstalledAppView, win: WindowSpec, forcedMode?: 'window' | 'new_tab') {
  const mode = forcedMode || effectiveWindowMode(app, win)
  const appPath = `/app/${app.id}${win.path}`
  if (mode === 'new_tab') {
    window.open(appPath, '_blank', 'noopener')
    return
  }
  emit('open-app-window', {
    appId: app.id,
    title: win.title || app.name,
    path: appPath,
    iconUrl: win.icon || app.has_icon ? `/api/v1/apps/${app.id}/icon?window=${encodeURIComponent(win.id)}` : undefined,
    openMode: win.open_mode || 'both',
    width: win.default_width,
    height: win.default_height,
  })
}

async function setDetailWindowMode(app: InstalledAppView, win: WindowSpec, mode: 'window' | 'new_tab') {
  if (win.open_mode && win.open_mode !== 'both') return
  errorMsg.value = null
  try {
    if (props.isAdmin) {
      const nextModes = { ...(app.window_open_modes || {}), [win.id]: mode }
      const res = await fetch(`/api/v1/apps/${encodeURIComponent(app.id)}/preferences`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ window_open_modes: nextModes }),
      })
      if (!res.ok) {
        const d = (await res.json().catch(() => ({}))) as { error?: string }
        throw new Error(d.error || `HTTP ${res.status}`)
      }
    }
    if (props.onSaveUserPrefs) {
      const entryId = `puqapp:${app.id}:${win.id}`
      await props.onSaveUserPrefs({
        app_open_modes: { ...(props.userPrefs?.app_open_modes || {}), [entryId]: mode },
      })
    }
    await loadAll(true)
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to update open mode'
  }
}

async function loadAll(quiet = false) {
  if (!quiet) loading.value = true
  errorMsg.value = null
  try {
    const catalogUrl = quiet ? '/api/v1/apps/catalog' : '/api/v1/apps/catalog?refresh=1'
    const reqs: Promise<Response>[] = [
      fetch('/api/v1/apps', { cache: 'no-store' }),
      fetch(catalogUrl, { cache: 'no-store' }),
    ]
    if (props.isAdmin) {
      reqs.push(fetch('/api/v1/apps/engine', { cache: 'no-store' }))
      reqs.push(fetch('/api/v1/apps/settings', { cache: 'no-store' }))
      reqs.push(fetch('/api/v1/apps/images', { cache: 'no-store' }))
      reqs.push(fetch('/api/v1/apps/gpus', { cache: 'no-store' }))
      reqs.push(fetch('/api/v1/apps/operations', { cache: 'no-store' }))
      reqs.push(fetch('/api/v1/apps/garbage', { cache: 'no-store' }))
    }
    const results = await Promise.all(reqs)
    if (results[0].ok) {
      const data = (await results[0].json()) as { apps?: InstalledAppView[] }
      installedApps.value = data.apps || []
    }
    if (results[1].ok) {
      const data = (await results[1].json()) as { packages?: CatalogAppInfo[] }
      catalogApps.value = data.packages || []
    }
    if (props.isAdmin && results[2]?.ok) {
      const data = (await results[2].json()) as {
        engine?: EngineStatus
        volumes?: VolumeItem[]
        roles?: LocationRoleSummary[]
      }
      engine.value = data.engine || { state: 'awaiting_storage' }
      volumes.value = (data.volumes || []).filter((v) => v.mounted)
      locationRoles.value = data.roles || []
    }
    if (props.isAdmin && results[3]?.ok) {
      const data = (await results[3].json()) as AppCenterSettings
      settings.value = {
        default_apps_volume_id: data.default_apps_volume_id || '',
        notify_email: Boolean(data.notify_email),
        notify_desktop: data.notify_desktop ?? true,
        show_beta_packages: Boolean(data.show_beta_packages),
        developer_mode: Boolean(data.developer_mode),
        auto_update_enabled: Boolean(data.auto_update_enabled),
        auto_update_policy: data.auto_update_policy || 'important',
        package_auto_update: data.package_auto_update || {},
        package_sources: (data.package_sources || []).map((s) => ({ ...s, enabled: s.enabled !== false })),
      }
    }
    if (props.isAdmin && results[4]?.ok) {
      imagesOverview.value = (await results[4].json()) as AppImagesOverview
    }
    if (props.isAdmin && results[5]?.ok) {
      const data = (await results[5].json()) as { gpus?: AppGPUTargetItem[] }
      availableGPUs.value = data.gpus || []
    }
    if (props.isAdmin && results[6]?.ok) {
      const data = (await results[6].json()) as { operations?: AppOperationProgress[] }
      const nextOps: Record<string, AppOperationProgress> = {}
      for (const op of data.operations || []) {
        if (op.state === 'running') {
          nextOps[op.app_id] = op
        }
      }
      opProgressByApp.value = nextOps
    }
    if (props.isAdmin && results[7]?.ok) {
      garbageOverview.value = (await results[7].json()) as AppGarbageOverview
    }
    emit('apps-updated')
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to load App Center'
  } finally {
    loading.value = false
  }
}

function openCatalogInstallWizard(cat: CatalogAppInfo) {
  wizardError.value = null
  wizardSourceKind.value = 'catalog'
  wizardSourceName.value = cat.source || 'PUQ Software Official'
  wizardSourceType.value = cat.source_type || 'official'
  wizardFile.value = null
  wizardManifest.value = {
    id: cat.id,
    name: cat.name,
    version: cat.version,
    developer: cat.developer,
    category: cat.category,
    description: cat.description,
    docker_access: cat.docker_access,
    windows: cat.windows || [],
    storage_slots: cat.storage_slots || [],
    ports: cat.ports || [],
    config_schema: cat.config_schema || [],
    license: cat.license,
  }
  wizardEulaText.value = ''
  wizardEulaAccepted.value = !cat.license?.proprietary
  wizardRunAfter.value = true
  wizardConfirmPassword.value = ''
  initWizardDefaults()
  wizardStep.value = 'confirm'
  wizardOpen.value = true
  if (cat.license?.proprietary) {
    void (async () => {
      try {
        const res = await fetch(`/api/v1/apps/catalog/${encodeURIComponent(cat.id)}/eula`, { cache: 'no-store' })
        if (res.ok) {
          const data = (await res.json()) as { eula_text?: string; accepted?: boolean }
          wizardEulaText.value = data.eula_text || ''
          wizardEulaAccepted.value = Boolean(data.accepted)
        }
      } catch {
        // fallback to checkbox
      }
    })()
  }
}

function openManualInstallWizard() {
  wizardError.value = null
  wizardSourceKind.value = 'manual'
  wizardSourceName.value = 'Manual (.puqapp)'
  wizardSourceType.value = 'manual'
  wizardFile.value = null
  wizardManifest.value = null
  wizardEulaText.value = ''
  wizardEulaAccepted.value = true
  wizardRunAfter.value = true
  wizardConfirmPassword.value = ''
  wizardStep.value = 'upload'
  wizardOpen.value = true
}

function resolveDefaultAppsVolumeId(): string {
  const validIds = new Set(volumes.value.map((v) => v.volume_id))
  const candidates = [
    settings.value.default_apps_volume_id,
    locationRoles.value.find((r) => r.role === 'default_apps')?.volume_id,
    engine.value?.volume_id,
    volumes.value[0]?.volume_id,
  ]
  for (const id of candidates) {
    const trimmed = (id || '').trim()
    if (trimmed && validIds.has(trimmed)) {
      return trimmed
    }
  }
  return ''
}

watch(volumes, () => {
  if (!wizardOpen.value) return
  const defVol = resolveDefaultAppsVolumeId()
  if (!defVol) return
  const validIds = new Set(volumes.value.map((v) => v.volume_id))
  for (const s of wizardManifest.value?.storage_slots || []) {
    const cur = (wizardSlotVolumes.value[s.id] || '').trim()
    if (!cur || !validIds.has(cur)) {
      wizardSlotVolumes.value[s.id] = defVol
    }
  }
})

function initWizardDefaults() {
  const defVol = resolveDefaultAppsVolumeId()
  const sv: Record<string, string> = {}
  for (const s of wizardManifest.value?.storage_slots || []) {
    sv[s.id] = defVol
  }
  wizardSlotVolumes.value = sv
  const wp: Record<string, number> = {}
  for (const p of wizardManifest.value?.ports || []) {
    wp[p.id] = p.default_host_port
  }
  wizardPorts.value = wp
  wizardGPUs.value = []
  const wm: Record<string, 'window' | 'new_tab'> = {}
  for (const w of wizardManifest.value?.windows || []) {
    if ((w.open_mode || 'both') === 'both') {
      wm[w.id] = w.default_open_mode === 'new_tab' ? 'new_tab' : 'window'
    }
  }
  wizardWindowModes.value = wm
  const cfg: Record<string, string | number | boolean> = {}
  for (const f of wizardManifest.value?.config_schema || []) {
    if (f.default !== undefined && f.default !== null) {
      cfg[f.key] = f.default
    } else if (f.type === 'boolean') {
      cfg[f.key] = false
    } else {
      cfg[f.key] = ''
    }
  }
  wizardConfigValues.value = cfg
  wizardNotice.value = null
}

async function inspectUploadedPackage() {
  if (!wizardFile.value) return
  wizardError.value = null
  busy.value = true
  busyLabel.value = 'Inspecting package...'
  try {
    const fd = new FormData()
    fd.append('package', wizardFile.value)
    const res = await fetch('/api/v1/apps/inspect', { method: 'POST', body: fd })
    const data = (await res.json()) as {
      error?: string
      manifest?: typeof wizardManifest.value
      eula_text?: string
      already_installed?: boolean
    }
    if (!res.ok || !data.manifest) {
      throw new Error(data.error || `Inspect HTTP ${res.status}`)
    }
    if (data.already_installed) {
      throw new Error(`Application "${data.manifest.name}" (${data.manifest.id}) is already installed.`)
    }
    wizardManifest.value = data.manifest
    wizardEulaText.value = data.eula_text || ''
    wizardEulaAccepted.value = !data.manifest.license?.proprietary
    initWizardDefaults()
    wizardStep.value = 'confirm'
  } catch (err) {
    wizardError.value = err instanceof Error ? err.message : 'Package inspection failed'
  } finally {
    busy.value = false
  }
}

function formatProgressBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx += 1
  }
  return `${val >= 10 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`
}

const activeInstallProgress = computed<AppOperationProgress | null>(() => {
  const id = installingAppId.value || wizardManifest.value?.id || ''
  if (!id) return null
  return opProgressByApp.value[id] || null
})

const activeUninstallProgress = computed<AppOperationProgress | null>(() => {
  const id = uninstallTarget.value?.id || ''
  if (!id) return null
  return opProgressByApp.value[id] || null
})

const installStages = [
  { key: 'validating', step: 1, label: 'Validate package manifest & permissions' },
  { key: 'engine', step: 2, label: 'Prepare Docker Engine (@puq-docker)' },
  { key: 'pulling_images', step: 3, label: 'Download / load container images' },
  { key: 'storage_slots', step: 4, label: 'Provision Btrfs storage slots & ports' },
  { key: 'starting_containers', step: 5, label: 'Create & start Docker container stack' },
  { key: 'healthcheck', step: 6, label: 'Verify application health & permissions' },
]

function startOperationPoll(appId: string): () => void {
  let stopped = false
  const poll = async () => {
    if (stopped) return
    try {
      const res = await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/operation`, { cache: 'no-store' })
      if (res.ok) {
        const op = (await res.json()) as AppOperationProgress
        opProgressByApp.value = { ...opProgressByApp.value, [appId]: op }
        if (repairingAppId.value === appId && op.state === 'running') {
          busyLabel.value = `Repairing application (${op.percent}%) — ${op.message}`
        }
      }
    } catch {
      // ignore transient network errors during poll
    }
  }
  void poll()
  return () => {
    stopped = true
  }
}

function uploadArchiveWithProgress(
  fd: FormData,
  onUploadProgress: (loaded: number, total: number) => void,
): Promise<{ status: number; body: { error?: string; cancelled?: boolean } }> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    activeInstallXhr.value = xhr
    xhr.open('POST', '/api/v1/apps/install')
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable && ev.total > 0) {
        onUploadProgress(ev.loaded, ev.total)
      }
    }
    xhr.onload = () => {
      activeInstallXhr.value = null
      let body: { error?: string; cancelled?: boolean } = {}
      try {
        body = JSON.parse(xhr.responseText || '{}') as { error?: string; cancelled?: boolean }
      } catch {
        body = {}
      }
      resolve({ status: xhr.status, body })
    }
    xhr.onabort = () => {
      activeInstallXhr.value = null
      resolve({ status: 409, body: { error: 'Installation cancelled by administrator.', cancelled: true } })
    }
    xhr.onerror = () => {
      activeInstallXhr.value = null
      reject(new Error('Network error while uploading package'))
    }
    xhr.send(fd)
  })
}

async function submitInstallWizard() {
  if (!wizardManifest.value) return
  for (const f of wizardManifest.value.config_schema || []) {
    if (f.required) {
      const val = wizardConfigValues.value[f.key]
      if (val === undefined || val === null || String(val).trim() === '') {
        wizardError.value = `Configuration field "${f.label || f.key}" is required.`
        return
      }
    }
  }
  if (wizardManifest.value.license?.proprietary && !wizardEulaAccepted.value) {
    wizardError.value = 'Please accept the license agreement to continue.'
    return
  }
  if (wizardManifest.value.docker_access === 'raw' && !wizardConfirmPassword.value) {
    wizardError.value = 'Administrator password is required for raw Docker socket access.'
    return
  }
  const appId = wizardManifest.value.id
  const appName = wizardManifest.value.name
  wizardError.value = null
  wizardNotice.value = null
  wizardStep.value = 'installing'
  installingAppId.value = appId
  opProgressByApp.value = {
    ...opProgressByApp.value,
    [appId]: {
      app_id: appId,
      app_name: appName,
      operation: 'install',
      state: 'running',
      stage: 'validating',
      message:
        wizardSourceKind.value === 'manual'
          ? 'Uploading .puqapp package to NAS...'
          : 'Validating package manifest and preparing installation...',
      percent: 5,
      step_index: 1,
      step_total: 6,
      can_cancel: true,
      updated_at: new Date().toISOString(),
    },
  }
  const stopPoll = startOperationPoll(appId)
  try {
    const options = {
      slot_volume_ids: wizardSlotVolumes.value,
      ports: wizardPorts.value,
      assigned_gpus: wizardGPUs.value.length > 0 ? wizardGPUs.value : undefined,
      config_values: wizardManifest.value.config_schema?.length ? wizardConfigValues.value : undefined,
      window_open_modes: wizardWindowModes.value,
      run_after_install: wizardRunAfter.value,
      confirm_password: wizardConfirmPassword.value || undefined,
      accept_eula: wizardEulaAccepted.value,
    }
    if (wizardSourceKind.value === 'manual' && wizardFile.value) {
      const fd = new FormData()
      fd.append('package', wizardFile.value)
      fd.append('options', JSON.stringify(options))
      const up = await uploadArchiveWithProgress(fd, (loaded, total) => {
        const cur = opProgressByApp.value[appId]
        if (cur && cur.step_index <= 1 && cur.percent <= 12) {
          const uploadPct = Math.min(12, Math.max(4, Math.round((loaded / total) * 12)))
          opProgressByApp.value = {
            ...opProgressByApp.value,
            [appId]: {
              ...cur,
              message: `Uploading .puqapp package (${formatProgressBytes(loaded)} / ${formatProgressBytes(total)})...`,
              percent: uploadPct,
              downloaded_bytes: loaded,
              total_bytes: total,
            },
          }
        }
      })
      if (up.body.cancelled || cancellingAppIds.value.includes(appId)) {
        wizardStep.value = 'confirm'
        wizardNotice.value = 'Installation cancelled.'
        return
      }
      if (up.status < 200 || up.status >= 300) {
        throw new Error(up.body.error || `Install HTTP ${up.status}`)
      }
    } else {
      const ctrl = new AbortController()
      activeInstallAbort.value = ctrl
      const res = await fetch('/api/v1/apps/install?async=1', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ catalog_id: appId, ...options }),
        signal: ctrl.signal,
      })
      const data = (await res.json().catch(() => ({}))) as { error?: string; cancelled?: boolean; job_id?: string }
      if (data.cancelled || cancellingAppIds.value.includes(appId)) {
        wizardStep.value = 'confirm'
        wizardNotice.value = 'Installation cancelled.'
        return
      }
      if (!res.ok) throw new Error(data.error || `Install HTTP ${res.status}`)
      if (res.status === 202) {
        // Accepted into background Task Queue: instant-close wizard and track inline.
        wizardOpen.value = false
        installingAppId.value = null
        activeInstallAbort.value = null
        return
      }
    }
    wizardOpen.value = false
    await loadAll(true)
  } catch (err) {
    if ((err instanceof DOMException && err.name === 'AbortError') || cancellingAppIds.value.includes(appId)) {
      wizardStep.value = 'confirm'
      wizardNotice.value = 'Installation cancelled.'
    } else {
      wizardStep.value = 'confirm'
      wizardError.value = err instanceof Error ? err.message : 'Installation failed'
    }
  } finally {
    stopPoll()
    activeInstallAbort.value = null
    activeInstallXhr.value = null
    cancellingAppIds.value = cancellingAppIds.value.filter((x) => x !== appId)
    installingAppId.value = null
  }
}

async function cancelAppOperation(appId: string) {
  if (!appId) return
  if (updatingAppIds.value.includes(appId) && updatingAppIds.value[0] !== appId) {
    updatingAppIds.value = updatingAppIds.value.filter((x) => x !== appId)
    return
  }
  if (!cancellingAppIds.value.includes(appId)) {
    cancellingAppIds.value = [...cancellingAppIds.value, appId]
  }
  try {
    await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/cancel`, { method: 'POST' })
  } catch {
    // ignore network error while aborting
  }
  if (installingAppId.value === appId) {
    if (activeInstallXhr.value) {
      activeInstallXhr.value.abort()
    }
    if (activeInstallAbort.value) {
      activeInstallAbort.value.abort()
    }
  }
  if (updatingAppIds.value[0] === appId && activeUpdateAbort.value) {
    activeUpdateAbort.value.abort()
  }
}

async function appAction(appId: string, action: 'start' | 'stop' | 'restart' | 'repair') {
  errorMsg.value = null
  detailMenuOpen.value = false
  opProgressByApp.value = {
    ...opProgressByApp.value,
    [appId]: {
      app_id: appId,
      operation: action,
      state: 'running',
      stage: action,
      message: `${action.charAt(0).toUpperCase() + action.slice(1)}ing application...`,
      percent: 15,
      step_index: 1,
      step_total: 4,
      updated_at: new Date().toISOString(),
    },
  }
  const stopPoll = startOperationPoll(appId)
  if (action === 'repair') {
    repairingAppId.value = appId
  }
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/${action}?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `Action HTTP ${res.status}`)
    if (res.status === 202) {
      // Wait for operation poll to finish & refresh.
      const waitDone = setInterval(() => {
        const cur = opProgressByApp.value[appId]
        if (!cur || cur.state !== 'running') {
          clearInterval(waitDone)
          stopPoll()
          repairingAppId.value = null
          if (cur?.state === 'failed' && cur.error) {
            errorMsg.value = cur.error
          }
          void loadAll(true)
        }
      }, 600)
      return
    }
    stopPoll()
    repairingAppId.value = null
    await loadAll(true)
  } catch (err) {
    stopPoll()
    repairingAppId.value = null
    const nextOps = { ...opProgressByApp.value }
    delete nextOps[appId]
    opProgressByApp.value = nextOps
    errorMsg.value = err instanceof Error ? err.message : `Failed to ${action} app`
  }
}

function openUninstallModal(app: InstalledAppView) {
  detailMenuOpen.value = false
  uninstallError.value = null
  uninstallDeleteData.value = false
  uninstallTarget.value = app
}

async function confirmUninstall() {
  const target = uninstallTarget.value
  if (!target || uninstalling.value) return
  const targetId = target.id
  const targetName = target.name
  uninstalling.value = true
  uninstallError.value = null
  errorMsg.value = null
  opProgressByApp.value = {
    ...opProgressByApp.value,
    [targetId]: {
      app_id: targetId,
      app_name: targetName,
      operation: 'uninstall',
      state: 'running',
      stage: 'stopping_containers',
      message: 'Stopping and removing application containers...',
      percent: 15,
      step_index: 1,
      step_total: 4,
      updated_at: new Date().toISOString(),
    },
  }
  const stopPoll = startOperationPoll(targetId)
  try {
    const q = uninstallDeleteData.value ? '?delete_data=true&async=1' : '?delete_data=false&async=1'
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(targetId)}${q}`, {
      method: 'DELETE',
    })
    if (!res.ok && res.status !== 404) {
      const data = (await res.json().catch(() => ({}))) as { error?: string }
      throw new Error(data.error || `Uninstall HTTP ${res.status}`)
    }
    if (res.status === 202) {
      uninstallTarget.value = null
      uninstallDeleteData.value = false
      uninstalling.value = false
      const waitDone = setInterval(() => {
        const cur = opProgressByApp.value[targetId]
        if (!cur || cur.state !== 'running') {
          clearInterval(waitDone)
          stopPoll()
          if (cur?.state === 'failed' && cur.error) {
            errorMsg.value = cur.error
          } else {
            installedApps.value = installedApps.value.filter((a) => a.id !== targetId)
            if (detailAppId.value === targetId) {
              navigateTo('installed', null)
            }
          }
          void loadAll(true)
        }
      }, 600)
      return
    }
    installedApps.value = installedApps.value.filter((a) => a.id !== targetId)
    const nextOps = { ...opProgressByApp.value }
    delete nextOps[targetId]
    opProgressByApp.value = nextOps
    uninstallTarget.value = null
    uninstallDeleteData.value = false
    if (detailAppId.value === targetId) {
      navigateTo('installed', null)
    }
    void loadAll(true)
  } catch (err) {
    uninstallError.value = err instanceof Error ? err.message : 'Uninstall failed'
  } finally {
    stopPoll()
    uninstalling.value = false
  }
}

function openGPUsModal(app: InstalledAppView) {
  detailMenuOpen.value = false
  gpusModalApp.value = app
  gpusDraft.value = [...(app.assigned_gpus || [])]
}

function toggleStringItem(list: string[], val: string): string[] {
  return list.includes(val) ? list.filter((x) => x !== val) : [...list, val]
}

async function saveGPUsModal() {
  if (!gpusModalApp.value) return
  busy.value = true
  busyLabel.value = 'Updating shared GPU container passthrough...'
  errorMsg.value = null
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(gpusModalApp.value.id)}/gpus`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ gpus: gpusDraft.value }),
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `GPU assignment HTTP ${res.status}`)
    gpusModalApp.value = null
    await loadAll(true)
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to update GPU assignment'
  } finally {
    busy.value = false
  }
}

async function openHardwareModal(app: InstalledAppView) {
  detailMenuOpen.value = false
  hardwareModalApp.value = app
  hardwareDraft.value = {
    display_mode: app.hardware_bindings?.display_mode || 'none',
    connectors: [...(app.hardware_bindings?.connectors || [])],
    input_ids: [...(app.hardware_bindings?.input_ids || [])],
    usb_keys: [...(app.hardware_bindings?.usb_keys || [])],
    audio_sinks: [...(app.hardware_bindings?.audio_sinks || [])],
  }
  hardwareLoading.value = true
  try {
    const res = await fetch('/api/v1/apps/hardware/inventory', { cache: 'no-store' })
    if (res.ok) {
      hardwareInventory.value = (await res.json()) as HardwareInventoryView
    }
  } catch {
    // non-fatal
  } finally {
    hardwareLoading.value = false
  }
}

async function saveHardwareModal() {
  if (!hardwareModalApp.value) return
  busy.value = true
  busyLabel.value = 'Applying PUQ Seat Broker hardware bindings...'
  errorMsg.value = null
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(hardwareModalApp.value.id)}/hardware`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(hardwareDraft.value),
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `Hardware bindings HTTP ${res.status}`)
    hardwareModalApp.value = null
    await loadAll(true)
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to update hardware bindings'
  } finally {
    busy.value = false
  }
}

function openMoveStorageModal(app: InstalledAppView) {
  detailMenuOpen.value = false
  moveStorageModalApp.value = app
  const firstSlot = app.storage_slots?.[0]?.id || ''
  moveSlotId.value = firstSlot
  const curVol = (firstSlot && app.slot_volume_ids?.[firstSlot]) || ''
  moveTargetVolumeId.value = volumes.value.find((v) => v.volume_id !== curVol)?.volume_id || volumes.value[0]?.volume_id || ''
}

async function saveMoveStorageModal() {
  if (!moveStorageModalApp.value || !moveSlotId.value || !moveTargetVolumeId.value) return
  const appId = moveStorageModalApp.value.id
  errorMsg.value = null
  const stopPoll = startOperationPoll(appId)
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/move-storage?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        slot_id: moveSlotId.value,
        target_volume_id: moveTargetVolumeId.value,
      }),
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `Move storage HTTP ${res.status}`)
    moveStorageModalApp.value = null
    if (res.status === 202) {
      const waitDone = setInterval(() => {
        const cur = opProgressByApp.value[appId]
        if (!cur || cur.state !== 'running') {
          clearInterval(waitDone)
          stopPoll()
          void loadAll(true)
        }
      }, 600)
      return
    }
    stopPoll()
    await loadAll(true)
  } catch (err) {
    stopPoll()
    errorMsg.value = err instanceof Error ? err.message : 'Failed to move storage slot'
  }
}

async function rollbackAppUpdate(app: InstalledAppView) {
  detailMenuOpen.value = false
  errorMsg.value = null
  const stopPoll = startOperationPoll(app.id)
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(app.id)}/rollback?async=1`, {
      method: 'POST',
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `Rollback HTTP ${res.status}`)
    if (res.status === 202) {
      const waitDone = setInterval(() => {
        const cur = opProgressByApp.value[app.id]
        if (!cur || cur.state !== 'running') {
          clearInterval(waitDone)
          stopPoll()
          void loadAll(true)
        }
      }, 600)
      return
    }
    stopPoll()
    await loadAll(true)
  } catch (err) {
    stopPoll()
    errorMsg.value = err instanceof Error ? err.message : 'Failed to roll back update'
  }
}

function openPortsModal(app: InstalledAppView) {
  portsModalApp.value = app
  const d: Record<string, number> = {}
  for (const [k, p] of Object.entries(app.assigned_ports || {})) {
    d[k] = p.host_port
  }
  portsDraft.value = d
}

async function savePortsModal() {
  if (!portsModalApp.value) return
  busy.value = true
  busyLabel.value = 'Updating application ports...'
  errorMsg.value = null
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(portsModalApp.value.id)}/ports`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ports: portsDraft.value }),
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `Ports HTTP ${res.status}`)
    portsModalApp.value = null
    await loadAll(true)
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to update ports'
  } finally {
    busy.value = false
  }
}

function openConfigModal(app: InstalledAppView) {
  detailMenuOpen.value = false
  configError.value = null
  configModalApp.value = app
  const draft: Record<string, string | number | boolean> = {}
  for (const f of app.config_schema || []) {
    const existing = app.config_values?.[f.key]
    if (existing !== undefined && existing !== null) {
      draft[f.key] = existing
    } else if (f.default !== undefined && f.default !== null) {
      draft[f.key] = f.default
    } else if (f.type === 'boolean') {
      draft[f.key] = false
    } else {
      draft[f.key] = ''
    }
  }
  configDraft.value = draft
}

async function saveConfigModal() {
  if (!configModalApp.value) return
  for (const f of configModalApp.value.config_schema || []) {
    if (f.required) {
      const val = configDraft.value[f.key]
      if (val === undefined || val === null || String(val).trim() === '') {
        configError.value = `Configuration field "${f.label || f.key}" is required.`
        return
      }
    }
  }
  busy.value = true
  busyLabel.value = 'Applying application configuration...'
  configError.value = null
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(configModalApp.value.id)}/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ config_values: configDraft.value }),
    })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `Configuration HTTP ${res.status}`)
    configModalApp.value = null
    await loadAll(true)
  } catch (err) {
    configError.value = err instanceof Error ? err.message : 'Failed to update configuration'
  } finally {
    busy.value = false
  }
}

async function toggleDetailAutoUpdate(app: InstalledAppView) {
  const next = app.auto_update_mode === 'all' ? 'none' : 'all'
  detailMenuOpen.value = false
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(app.id)}/preferences`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ auto_update_mode: next }),
    })
    if (res.ok) await loadAll(true)
  } catch {
    // ignore
  }
}

function openSettingsDialog() {
  settingsError.value = null
  settingsTab.value = 'general'
  selectedSourceIdx.value = null
  sourceEditor.value = null
  const validIds = new Set(volumes.value.map((v) => v.volume_id))
  const savedVol = (settings.value.default_apps_volume_id || '').trim()
  draftSettings.value = {
    default_apps_volume_id: savedVol && validIds.has(savedVol) ? savedVol : '',
    notify_email: settings.value.notify_email,
    notify_desktop: settings.value.notify_desktop,
    show_beta_packages: settings.value.show_beta_packages,
    developer_mode: settings.value.developer_mode,
    auto_update_enabled: settings.value.auto_update_enabled,
    auto_update_policy: settings.value.auto_update_policy || 'important',
    package_auto_update: { ...(settings.value.package_auto_update || {}) },
    package_sources: settings.value.package_sources.map((s) => ({ ...s, enabled: s.enabled !== false })),
  }
  devRowRevealed.value = settings.value.developer_mode
  showSettingsModal.value = true
  void loadAcceptedLicenses()
}

async function loadAcceptedLicenses() {
  licensesLoading.value = true
  try {
    const res = await fetch('/api/v1/apps/licenses', { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as { licenses?: AcceptedLicenseRecord[] }
      acceptedLicenses.value = data.licenses || []
    }
  } catch {
    // ignore
  } finally {
    licensesLoading.value = false
  }
}

async function openLicenseViewer(appId: string, fallbackName: string, fallbackVer: string, fallbackSpdx: string) {
  licenseViewerModal.value = {
    appName: fallbackName,
    version: fallbackVer,
    spdx: fallbackSpdx || 'Proprietary',
    eulaText: 'Loading license text...',
    accepted: false,
  }
  try {
    const res = await fetch(`/api/v1/apps/catalog/${encodeURIComponent(appId)}/eula`, { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as {
        app_name?: string
        version?: string
        spdx?: string
        eula_text?: string
        accepted?: boolean
      }
      licenseViewerModal.value = {
        appName: data.app_name || fallbackName,
        version: data.version || fallbackVer,
        spdx: data.spdx || fallbackSpdx || 'Proprietary',
        eulaText: data.eula_text || 'No additional license text provided.',
        accepted: Boolean(data.accepted),
      }
    }
  } catch {
    if (licenseViewerModal.value) {
      licenseViewerModal.value.eulaText = 'Unable to load remote license text.'
    }
  }
}

async function updateSingleApp(pkg: CatalogAppInfo) {
  if (!props.isAdmin || updatingAppIds.value.includes(pkg.id)) return
  updateError.value = null
  if (pkg.license?.proprietary && !pkg.license_accepted) {
    try {
      const res = await fetch(`/api/v1/apps/catalog/${encodeURIComponent(pkg.id)}/eula`, { cache: 'no-store' })
      if (res.ok) {
        const data = (await res.json()) as {
          app_name?: string
          version?: string
          spdx?: string
          eula_text?: string
          accepted?: boolean
        }
        if (!data.accepted) {
          updateEulaModal.value = {
            appIds: [pkg.id],
            appName: data.app_name || pkg.name,
            version: data.version || pkg.version,
            spdx: data.spdx || pkg.license?.spdx || 'Proprietary',
            eulaText: data.eula_text || '',
            accepted: false,
          }
          return
        }
      }
    } catch {
      // fall through
    }
  }
  await executeAppUpdates([pkg.id], Boolean(pkg.license?.proprietary))
}

async function updateAllApps() {
  if (!props.isAdmin || updatesAvailable.value.length === 0 || updatingAppIds.value.length > 0) return
  updateError.value = null
  const pendingEula = updatesAvailable.value.find((u) => u.license?.proprietary && !u.license_accepted)
  if (pendingEula) {
    try {
      const res = await fetch(`/api/v1/apps/catalog/${encodeURIComponent(pendingEula.id)}/eula`, { cache: 'no-store' })
      if (res.ok) {
        const data = (await res.json()) as { eula_text?: string; accepted?: boolean; spdx?: string }
        if (!data.accepted) {
          updateEulaModal.value = {
            appIds: updatesAvailable.value.map((u) => u.id),
            appName: `${updatesAvailable.value.length} packages (includes ${pendingEula.name})`,
            version: pendingEula.version,
            spdx: data.spdx || pendingEula.license?.spdx || 'Proprietary',
            eulaText: data.eula_text || '',
            accepted: false,
          }
          return
        }
      }
    } catch {
      // continue
    }
  }
  await executeAppUpdates(updatesAvailable.value.map((u) => u.id), false)
}

async function confirmUpdateEulaAndRun() {
  if (!updateEulaModal.value || !updateEulaModal.value.accepted) return
  const ids = [...updateEulaModal.value.appIds]
  updateEulaModal.value = null
  await executeAppUpdates(ids, true)
}

async function executeAppUpdates(appIds: string[], acceptEula: boolean) {
  if (appIds.length === 0) return
  updatingAppIds.value = [...appIds]
  try {
    while (updatingAppIds.value.length > 0) {
      const id = updatingAppIds.value[0]
      const stopPoll = startOperationPoll(id)
      const ctrl = new AbortController()
      activeUpdateAbort.value = ctrl
      try {
        const res = await fetch(`/api/v1/apps/${encodeURIComponent(id)}/update`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ accept_eula: acceptEula }),
          signal: ctrl.signal,
        })
        const data = (await res.json().catch(() => ({}))) as { error?: string; cancelled?: boolean }
        if (data.cancelled || cancellingAppIds.value.includes(id)) {
          break
        }
        if (!res.ok) {
          throw new Error(data.error || `Update HTTP ${res.status}`)
        }
      } catch (err) {
        if ((err instanceof DOMException && err.name === 'AbortError') || cancellingAppIds.value.includes(id)) {
          break
        }
        throw err
      } finally {
        stopPoll()
        activeUpdateAbort.value = null
        cancellingAppIds.value = cancellingAppIds.value.filter((x) => x !== id)
        updatingAppIds.value = updatingAppIds.value.filter((x) => x !== id)
      }
    }
    await loadAll(true)
  } catch (err) {
    updateError.value = err instanceof Error ? err.message : 'Application update failed'
  } finally {
    activeUpdateAbort.value = null
    updatingAppIds.value = []
  }
}

const devRowRevealed = ref(false)

function toggleDraftDeveloperMode() {
  draftSettings.value.developer_mode = !draftSettings.value.developer_mode
  if (draftSettings.value.developer_mode) {
    devRowRevealed.value = true
  }
}

function setPackageAutoUpdate(appId: string, mode: 'all' | 'important') {
  const cur = draftSettings.value.package_auto_update[appId]
  if (cur === mode) {
    delete draftSettings.value.package_auto_update[appId]
  } else {
    draftSettings.value.package_auto_update[appId] = mode
  }
}

function openAddSource() {
  settingsError.value = null
  sourceEditor.value = { mode: 'add', idx: -1, name: '', url: 'https://' }
}

function openEditSourceAt(idx: number) {
  const s = draftSettings.value.package_sources[idx]
  if (!s) return
  settingsError.value = null
  selectedSourceIdx.value = idx
  sourceEditor.value = { mode: 'edit', idx, name: s.name, url: s.url }
}

function deleteSourceAt(idx: number) {
  draftSettings.value.package_sources.splice(idx, 1)
  if (selectedSourceIdx.value === idx) {
    selectedSourceIdx.value = null
  }
}

function toggleSourceEnabled(idx: number) {
  const s = draftSettings.value.package_sources[idx]
  if (!s) return
  s.enabled = s.enabled === false
}

function saveSourceEditor() {
  if (!sourceEditor.value) return
  const name = sourceEditor.value.name.trim()
  const url = sourceEditor.value.url.trim()
  if (!name || !url.startsWith('https://')) {
    settingsError.value = 'Repository requires a name and an https:// URL.'
    return
  }
  if (url.toLowerCase() === 'https://raw.githubusercontent.com/puqcloud/puq-nas-apps/dev/index.json') {
    draftSettings.value.developer_mode = true
    devRowRevealed.value = true
    settingsError.value = null
    sourceEditor.value = null
    return
  }
  if (url.toLowerCase() === 'https://raw.githubusercontent.com/puqcloud/puq-nas-apps/main/index.json') {
    settingsError.value = null
    sourceEditor.value = null
    return
  }
  settingsError.value = null
  if (sourceEditor.value.mode === 'add') {
    draftSettings.value.package_sources.push({ id: `src-${Date.now()}`, name, url, enabled: true })
  } else if (sourceEditor.value.idx >= 0) {
    draftSettings.value.package_sources[sourceEditor.value.idx] = {
      ...draftSettings.value.package_sources[sourceEditor.value.idx],
      name,
      url,
    }
  }
  sourceEditor.value = null
}

async function saveSettingsDialog() {
  settingsError.value = null
  await withBusy('save-settings', async () => {
    busy.value = true
    busyLabel.value = 'Saving settings...'
    try {
      const res = await fetch('/api/v1/apps/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(draftSettings.value),
      })
      const data = (await res.json()) as { error?: string } & AppCenterSettings
      if (!res.ok) throw new Error(data.error || `Settings HTTP ${res.status}`)
      showSettingsModal.value = false
      pushSuccess('App Center settings saved.', 'App Center')
      await loadAll(false)
    } catch (err) {
      settingsError.value = err instanceof Error ? err.message : 'Failed to save settings'
    } finally {
      busy.value = false
    }
  })
}

function closeMenusOnOutsideClick() {
  detailMenuOpen.value = false
}

async function loadAppInstances(appId: string) {
  if (!props.isAdmin) return
  instancesLoading.value = true
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/instances`, { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as { instances?: UserInstanceView[]; idle_sleep_minutes?: number }
      userInstances.value = data.instances || []
      instanceIdleMinutes.value = data.idle_sleep_minutes ?? 15
    }
  } finally {
    instancesLoading.value = false
  }
}

async function instanceAction(appId: string, username: string, action: 'start' | 'stop' | 'restart' | 'purge') {
  busy.value = true
  busyLabel.value = `${action} instance for ${username}...`
  errorMsg.value = null
  try {
    const url =
      action === 'purge'
        ? `/api/v1/apps/${encodeURIComponent(appId)}/instances/${encodeURIComponent(username)}?delete_data=true`
        : `/api/v1/apps/${encodeURIComponent(appId)}/instances/${encodeURIComponent(username)}/${action}`
    const res = await fetch(url, { method: action === 'purge' ? 'DELETE' : 'POST' })
    const data = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    await loadAppInstances(appId)
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Instance action failed'
  } finally {
    busy.value = false
  }
}

async function restartAllInstances(appId: string) {
  busy.value = true
  busyLabel.value = 'Restarting all user instances...'
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/instances-restart-all`, { method: 'POST' })
    if (!res.ok) {
      const d = (await res.json().catch(() => ({}))) as { error?: string }
      throw new Error(d.error || `HTTP ${res.status}`)
    }
    await loadAppInstances(appId)
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to restart all instances'
  } finally {
    busy.value = false
  }
}

async function saveIdleSleepPolicy(appId: string, mins: number) {
  instanceIdleMinutes.value = mins
  try {
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(appId)}/instance-policy`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ idle_sleep_minutes: mins }),
    })
    if (res.ok) {
      await loadAll(true)
    }
  } catch {
    // ignore
  }
}

watch(detailInstalled, (app) => {
  if (app && app.execution_mode === 'per-user-instance' && props.isAdmin) {
    void loadAppInstances(app.id)
  } else {
    userInstances.value = []
  }
})

watch(activeTab, (tab) => {
  if (tab === 'images' && props.isAdmin) {
    void loadImagesAndSchedule()
  } else if (tab === 'garbage' && props.isAdmin) {
    void loadGarbage()
  }
})

async function loadGarbage() {
  if (!props.isAdmin) return
  garbageLoading.value = true
  errorMsg.value = null
  try {
    const res = await fetch('/api/v1/apps/garbage', { cache: 'no-store' })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    garbageOverview.value = data as AppGarbageOverview
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to scan orphaned app data'
  } finally {
    garbageLoading.value = false
  }
}

async function confirmCleanGarbage() {
  if (!garbageConfirmModal.value) return
  const target = garbageConfirmModal.value
  garbageConfirmModal.value = null
  await withBusy('clean-garbage', async () => {
    busyLabel.value = 'Cleaning orphaned application data...'
    errorMsg.value = null
    try {
      const res = await fetch('/api/v1/apps/garbage/clean', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          item_ids: target.itemIds || [],
          app_ids: target.appIds || [],
          clean_all: Boolean(target.all),
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      pushSuccess(
        `Removed ${data.removed_count ?? 0} orphaned path(s), reclaimed ${fmtBytes(data.reclaimed_bytes ?? 0)}.`,
        'App Center',
      )
      await Promise.all([loadGarbage(), loadImagesAndSchedule()])
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Failed to clean orphaned data'
      errorMsg.value = msg
      pushToast({ title: 'App Center', message: msg, kind: 'error' })
    }
  })
}

async function dismissGarbageRefs(itemIds: string[], appIds: string[]) {
  await withBusy('dismiss-garbage', async () => {
    errorMsg.value = null
    try {
      const res = await fetch('/api/v1/apps/garbage/dismiss', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ item_ids: itemIds, app_ids: appIds }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      pushSuccess('Protected folder notice dismissed.', 'App Center')
      await loadGarbage()
    } catch (err) {
      errorMsg.value = err instanceof Error ? err.message : 'Failed to dismiss notice'
    }
  })
}

function fmtBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`
}

async function loadImagesAndSchedule() {
  if (!props.isAdmin) return
  imagesLoading.value = true
  errorMsg.value = null
  try {
    const [imgRes, taskRes] = await Promise.all([
      fetch('/api/v1/apps/images', { cache: 'no-store' }),
      fetch('/api/v1/jobs/tasks', { cache: 'no-store' }),
    ])
    if (imgRes.ok) {
      imagesOverview.value = (await imgRes.json()) as AppImagesOverview
    }
    if (taskRes.ok) {
      const tPayload = (await taskRes.json()) as { tasks?: PruneScheduleTask[] }
      const found =
        (tPayload.tasks || []).find((t) => t.id === 'sys-app-image-prune') ||
        (tPayload.tasks || []).find((t) => t.type === 'app_image_prune') ||
        null
      pruneTask.value = found
      if (found) {
        const freq = found.schedule?.frequency
        pruneTaskDraft.value = {
          enabled: found.enabled,
          frequency: freq === 'daily' || freq === 'monthly' ? freq : 'weekly',
          weekday: found.schedule?.weekdays?.[0] ?? 0,
          day_of_month: found.schedule?.day_of_month || 1,
          start_time: found.schedule?.start_time || '03:30',
        }
      }
    }
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to load container images'
  } finally {
    imagesLoading.value = false
  }
}

async function deleteAppImage(img: AppImageView) {
  await withBusy(`delete-img-${img.id}`, async () => {
    busy.value = true
    busyLabel.value = `Deleting image ${img.short_id}...`
    errorMsg.value = null
    pruneNotice.value = null
    try {
      const res = await fetch(`/api/v1/apps/images/${encodeURIComponent(img.id)}`, { method: 'DELETE' })
      const data = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      pruneNotice.value = `Deleted unused image ${img.repo_tags[0] || img.short_id}.`
      await Promise.all([loadImagesAndSchedule(), loadGarbage()])
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Failed to delete image'
      errorMsg.value = msg
      pushToast({ title: 'App Center', message: msg, kind: 'error' })
    } finally {
      busy.value = false
    }
  })
}

async function pruneUnusedAppImages() {
  await withBusy('prune-images', async () => {
    busy.value = true
    busyLabel.value = 'Pruning unused PUQ App container images...'
    errorMsg.value = null
    pruneNotice.value = null
    try {
      const res = await fetch('/api/v1/apps/images/prune', { method: 'POST' })
      const data = (await res.json()) as { removed_count?: number; reclaimed_bytes?: number; error?: string }
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      pruneNotice.value = `Pruned ${data.removed_count ?? 0} unused PUQ App image(s), reclaimed ${fmtBytes(data.reclaimed_bytes)}.`
      await Promise.all([loadImagesAndSchedule(), loadGarbage()])
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Failed to prune images'
      errorMsg.value = msg
      pushToast({ title: 'App Center', message: msg, kind: 'error' })
    } finally {
      busy.value = false
    }
  })
}

async function savePruneSchedule() {
  if (!pruneTask.value) return
  await withBusy('save-prune-schedule', async () => {
    busy.value = true
    busyLabel.value = 'Saving image cleanup schedule...'
    errorMsg.value = null
    pruneNotice.value = null
    try {
      const payload = {
        ...pruneTask.value,
        enabled: pruneTaskDraft.value.enabled,
        schedule: {
          frequency: pruneTaskDraft.value.frequency,
          weekdays: pruneTaskDraft.value.frequency === 'weekly' ? [pruneTaskDraft.value.weekday] : [],
          day_of_month: pruneTaskDraft.value.frequency === 'monthly' ? pruneTaskDraft.value.day_of_month : 1,
          start_time: pruneTaskDraft.value.start_time || '03:30',
        },
      }
      const res = await fetch(`/api/v1/jobs/tasks/${encodeURIComponent(pruneTask.value!.id)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      })
      const data = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      pruneNotice.value = 'Automatic image cleanup schedule saved.'
      await loadImagesAndSchedule()
    } catch (err) {
      errorMsg.value = err instanceof Error ? err.message : 'Failed to save schedule'
    } finally {
      busy.value = false
    }
  })
}

async function runPruneTaskNow() {
  if (!pruneTask.value) return
  await withBusy('run-prune-now', async () => {
    busy.value = true
    busyLabel.value = 'Running scheduled image cleanup task...'
    errorMsg.value = null
    pruneNotice.value = null
    try {
      const res = await fetch(`/api/v1/jobs/tasks/${encodeURIComponent(pruneTask.value!.id)}/run`, { method: 'POST' })
      const data = (await res.json()) as { error?: string }
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      pruneNotice.value = 'Triggered Task Scheduler image cleanup job.'
      void loadImagesAndSchedule()
    } catch (err) {
      errorMsg.value = err instanceof Error ? err.message : 'Failed to trigger cleanup task'
    } finally {
      busy.value = false
    }
  })
}

function appHostPortURL(hostPort: number): string {
  return `${window.location.protocol}//${window.location.hostname}:${hostPort}/`
}

const showTaskMonitor = ref(false)
let unsubAppsProgress: (() => void) | null = null
let unsubAppsChanged: (() => void) | null = null
let activeOpsPollTimer: number | null = null

async function pollRunningAppOperations() {
  if (!props.isAdmin) return
  try {
    const res = await fetch('/api/v1/apps/operations', { cache: 'no-store' })
    if (!res.ok) return
    const data = (await res.json()) as { operations?: AppOperationProgress[] }
    const ops = data.operations || []
    const prevRunning = Object.values(opProgressByApp.value).some((o) => o.state === 'running')
    const nextOps: Record<string, AppOperationProgress> = {}
    for (const op of ops) {
      if (op.state === 'running') {
        nextOps[op.app_id] = op
      }
    }
    opProgressByApp.value = nextOps
    const stillRunning = Object.keys(nextOps).length > 0
    if (prevRunning && !stillRunning) {
      await loadAll(true)
    }
  } catch {
    // ignore transient poll errors
  }
}

watch(
  () => Object.values(opProgressByApp.value).some((o) => o.state === 'running'),
  (hasRunning) => {
    if (hasRunning && activeOpsPollTimer === null) {
      activeOpsPollTimer = window.setInterval(() => {
        void pollRunningAppOperations()
      }, 1200)
    } else if (!hasRunning && activeOpsPollTimer !== null) {
      window.clearInterval(activeOpsPollTimer)
      activeOpsPollTimer = null
    }
  },
  { immediate: true },
)

onMounted(() => {
  void loadAll()
  window.addEventListener('click', closeMenusOnOutsideClick)
  unsubAppsProgress = onServerEvent('apps.progress', (payload) => {
    const op = payload as AppOperationProgress | null
    if (op && op.app_id) {
      opProgressByApp.value = { ...opProgressByApp.value, [op.app_id]: op }
      if (repairingAppId.value === op.app_id && op.state === 'running') {
        busyLabel.value = `Repairing application (${op.percent}%) — ${op.message}`
      }
      if (op.state !== 'running') {
        void loadAll(true)
      }
    }
  })
  unsubAppsChanged = onServerEvent('apps.changed', () => {
    if (!uninstalling.value && !installingAppId.value) {
      void loadAll(true)
    }
  })
})

onBeforeUnmount(() => {
  window.removeEventListener('click', closeMenusOnOutsideClick)
  if (unsubAppsProgress) unsubAppsProgress()
  if (unsubAppsChanged) unsubAppsChanged()
  if (activeOpsPollTimer !== null) {
    window.clearInterval(activeOpsPollTimer)
    activeOpsPollTimer = null
  }
})
</script>

<template>
  <div class="relative flex h-full flex-col overflow-hidden text-xs" style="background-color: var(--puq-bg-window); color: var(--puq-text);">
    <WindowLoaderOverlay :loading="loading && installedApps.length === 0 && catalogApps.length === 0" label="Loading App Center..." />

    <!-- Top Toolbar (ref-189) -->
    <div class="flex items-center gap-2 border-b px-3 py-2 shrink-0" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
      <div class="flex items-center gap-1 shrink-0">
        <button
          type="button"
          title="Back"
          :disabled="!canGoBack"
          class="flex h-7 w-7 items-center justify-center rounded border hover:bg-black/5 disabled:opacity-35 cursor-pointer disabled:cursor-default"
          style="border-color: var(--puq-border-strong);"
          @click="goBack"
        >
          <ChevronLeft class="h-4 w-4" />
        </button>
        <button
          type="button"
          title="Forward"
          :disabled="!canGoForward"
          class="flex h-7 w-7 items-center justify-center rounded border hover:bg-black/5 disabled:opacity-35 cursor-pointer disabled:cursor-default"
          style="border-color: var(--puq-border-strong);"
          @click="goForward"
        >
          <ChevronRight class="h-4 w-4" />
        </button>
        <button
          type="button"
          title="Refresh"
          :disabled="loading"
          class="flex h-7 w-7 items-center justify-center rounded border hover:bg-black/5 cursor-pointer disabled:opacity-60"
          style="border-color: var(--puq-border-strong);"
          @click="loadAll()"
        >
          <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': loading }" />
        </button>
      </div>

      <div class="relative flex-1 min-w-0">
        <Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2" style="color: var(--puq-text-muted);" />
        <input
          v-model="searchQuery"
          type="search"
          placeholder="Search"
          class="h-7 w-full rounded border bg-transparent pl-8 pr-3 text-xs focus:border-[#0077e6] focus:outline-none"
          style="border-color: var(--puq-border-strong);"
        />
      </div>

      <div v-if="isAdmin" class="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          class="h-7 rounded border px-3 text-xs font-medium hover:bg-black/5 cursor-pointer"
          style="border-color: var(--puq-border-strong);"
          @click="emit('open-system-app', 'system-tasks', 'apps')"
        >
          Task Queue
        </button>
        <button
          type="button"
          class="h-7 rounded border px-3 text-xs font-medium hover:bg-black/5 cursor-pointer"
          style="border-color: var(--puq-border-strong);"
          @click="openManualInstallWizard"
        >
          Manual Install
        </button>
        <button
          type="button"
          class="h-7 rounded border px-3 text-xs font-medium hover:bg-black/5 cursor-pointer"
          style="border-color: var(--puq-border-strong);"
          @click="openSettingsDialog"
        >
          Settings
        </button>
      </div>
    </div>

    <!-- Main Split Body -->
    <div class="flex flex-1 min-h-0 overflow-hidden">
      <!-- Left Sidebar (ref-189..191) -->
      <aside class="w-48 shrink-0 border-r p-2 space-y-1 overflow-y-auto" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
        <button
          type="button"
          class="w-full flex items-center justify-between rounded-lg px-3 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === 'installed' && !detailAppId ? 'bg-[#0077e6]/12 text-[#0077e6] font-semibold' : 'hover:bg-black/5'"
          @click="navigateTo('installed', null)"
        >
          <span class="flex items-center gap-2.5">
            <Download class="h-4 w-4 shrink-0" />
            <span>Installed</span>
          </span>
          <span
            v-if="updatesAvailable.length > 0"
            class="rounded-full bg-[#0077e6] px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
          >
            {{ updatesAvailable.length }}
          </span>
        </button>

        <button
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === 'all' && !detailAppId ? 'bg-[#0077e6]/12 text-[#0077e6] font-semibold' : 'hover:bg-black/5'"
          @click="navigateTo('all', null)"
        >
          <LayoutGrid class="h-4 w-4 shrink-0" />
          <span>All Packages</span>
        </button>

        <button
          v-if="settings.show_beta_packages"
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === 'beta' && !detailAppId ? 'bg-[#0077e6]/12 text-[#0077e6] font-semibold' : 'hover:bg-black/5'"
          @click="navigateTo('beta', null)"
        >
          <Sparkles class="h-4 w-4 shrink-0" />
          <span>Beta Packages</span>
        </button>

        <button
          v-if="settings.package_sources.length > 0"
          type="button"
          class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === 'community' && !detailAppId ? 'bg-[#0077e6]/12 text-[#0077e6] font-semibold' : 'hover:bg-black/5'"
          @click="navigateTo('community', null)"
        >
          <Users class="h-4 w-4 shrink-0" />
          <span>Community</span>
        </button>

        <button
          v-if="isAdmin"
          type="button"
          class="w-full flex items-center justify-between rounded-lg px-3 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === 'images' && !detailAppId ? 'bg-[#0077e6]/12 text-[#0077e6] font-semibold' : 'hover:bg-black/5'"
          @click="navigateTo('images', null)"
        >
          <span class="flex items-center gap-2.5">
            <Package class="h-4 w-4 shrink-0" />
            <span>Container Images</span>
          </span>
          <span
            v-if="imagesOverview.reclaimable_count > 0"
            class="rounded-full bg-amber-500 px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
            title="Unused PUQ App images ready to prune"
          >
            {{ imagesOverview.reclaimable_count }}
          </span>
        </button>

        <button
          v-if="isAdmin"
          type="button"
          class="w-full flex items-center justify-between rounded-lg px-3 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === 'garbage' && !detailAppId ? 'bg-[#0077e6]/12 text-[#0077e6] font-semibold' : 'hover:bg-black/5'"
          @click="navigateTo('garbage', null)"
        >
          <span class="flex items-center gap-2.5">
            <HardDrive class="h-4 w-4 shrink-0" />
            <span>Orphaned Data</span>
          </span>
          <span
            v-if="garbageOverview.reclaimable_items_count > 0"
            class="rounded-full bg-amber-500 px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
            title="Orphaned application directories on disk"
          >
            {{ garbageOverview.reclaimable_items_count }}
          </span>
        </button>
      </aside>

      <!-- Right Content Area -->
      <main class="flex-1 overflow-y-auto p-5 space-y-5">
        <InlineErrorAlert :message="errorMsg" />

        <div
          v-if="isAdmin && activeTab !== 'garbage' && !detailAppId && garbageOverview.reclaimable_items_count > 0"
          class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-3.5 py-2.5 text-xs"
        >
          <div class="flex items-center gap-2.5 text-amber-700 dark:text-amber-300 min-w-0 flex-1">
            <AlertTriangle class="h-4 w-4 shrink-0" />
            <span>
              <strong>{{ garbageOverview.orphan_apps_count }} uninstalled/stale app(s)</strong> left
              <strong>{{ fmtBytes(garbageOverview.reclaimable_bytes) }}</strong> of orphaned data across {{ garbageOverview.reclaimable_items_count }} path(s) on disk.
            </span>
          </div>
          <button
            type="button"
            class="rounded-lg bg-amber-500 px-3 py-1 text-[11px] font-semibold text-white hover:bg-amber-600 cursor-pointer"
            @click="navigateTo('garbage', null)"
          >
            Review &amp; Clean
          </button>
        </div>

        <!-- Docker Engine starting status banner (when @puq-docker is already configured) -->
        <div
          v-if="isAdmin && (engine.state === 'starting' || (engine.state === 'awaiting_storage' && dockerRoleConfigured)) && unconfiguredAppRoles.length === 0"
          class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-sky-500/40 bg-sky-500/10 px-3.5 py-2.5 text-xs"
        >
          <div class="flex items-center gap-2.5 text-sky-700 dark:text-sky-300 min-w-0 flex-1">
            <PuqLoader variant="spinner" class="h-5 w-5 shrink-0" />
            <div class="font-semibold truncate">
              Docker Engine (@puq-docker) is starting{{ engine.phase ? ' — ' + engine.phase : '...' }}
            </div>
          </div>
        </div>

        <!-- Warning when Docker Engine or Storage Locations roles (@puq-docker, @puq-apps, @puq-temp) are unconfigured -->
        <div
          v-else-if="isAdmin && (engine.state !== 'running' || unconfiguredAppRoles.length > 0)"
          class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-3.5 py-2.5 text-xs"
        >
          <div class="flex items-start gap-2 text-amber-600 dark:text-amber-300 min-w-0 flex-1">
            <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" />
            <div class="space-y-0.5">
              <div v-if="engine.state !== 'running'" class="font-semibold">
                Docker Engine (@puq-docker) is {{ engine.state }}. Assign a volume in Storage Locations to run applications.
              </div>
              <div v-if="unconfiguredAppRoles.length > 0">
                Unconfigured storage director{{ unconfiguredAppRoles.length === 1 ? 'y' : 'ies' }}:
                <strong>{{ unconfiguredAppRoles.map((r) => `${r.label} (${r.subvolume})`).join(', ') }}</strong>.
                Configure them in Control Panel &rarr; Storage Locations.
              </div>
            </div>
          </div>
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-[11px] font-semibold text-white hover:bg-[#0066cc] cursor-pointer shrink-0"
            @click="emit('open-system-app', 'control-panel', 'storage-locations')"
          >
            <HardDrive class="h-3.5 w-3.5" />
            Open Storage Locations
          </button>
        </div>

        <!-- DETAIL VIEW (ref-195, ref-196) -->
        <template v-if="detailAppId && (detailInstalled || detailCatalog)">
          <div class="space-y-6 max-w-5xl">
            <div class="flex items-start gap-6">
              <div class="flex h-24 w-24 shrink-0 items-center justify-center rounded-2xl border shadow-md overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <img
                  v-if="(detailInstalled?.has_icon || detailCatalog?.has_icon)"
                  :src="detailInstalled?.icon_url || detailCatalog?.icon_url"
                  :alt="detailInstalled?.name || detailCatalog?.name"
                  class="h-20 w-20 object-contain"
                />
                <Box v-else class="h-12 w-12 text-[#0077e6]" />
              </div>

              <div class="space-y-2 min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2 text-xs" style="color: var(--puq-text-muted);">
                  <span>{{ detailInstalled?.developer || detailCatalog?.developer }}</span>
                  <span
                    class="inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium"
                    :class="getRepoBadge(detailInstalled?.source_type || detailCatalog?.source_type, detailInstalled?.source || detailCatalog?.source).classes"
                  >
                    {{ getRepoBadge(detailInstalled?.source_type || detailCatalog?.source_type, detailInstalled?.source || detailCatalog?.source).fullName }}
                  </span>
                </div>
                <h2 class="text-xl font-bold tracking-tight">
                  {{ detailInstalled?.name || detailCatalog?.name }}
                </h2>
                <div class="text-xs font-medium space-y-1.5">
                  <template v-if="activeAppOp(detailAppId)">
                    <div class="flex items-center gap-2" :class="appOpTextClass(activeAppOp(detailAppId)!)">
                      <PuqLoader variant="spinner" class="h-3.5 w-3.5 shrink-0" />
                      <span>
                        {{ appOpStatusLabel(activeAppOp(detailAppId)!) }} ({{ activeAppOp(detailAppId)!.percent }}%)
                        <template v-if="activeAppOp(detailAppId)!.message"> &mdash; {{ activeAppOp(detailAppId)!.message }}</template>
                      </span>
                    </div>
                    <div class="h-1.5 w-64 max-w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                      <div
                        class="h-full transition-all duration-300"
                        :class="appOpBarClass(activeAppOp(detailAppId)!)"
                        :style="{ width: `${Math.max(8, activeAppOp(detailAppId)!.percent)}%` }"
                      />
                    </div>
                  </template>
                  <span v-else-if="detailInstalled?.storage_broken" class="text-rose-500 font-semibold">
                    {{ detailInstalled.storage_read_only ? 'Storage Read-Only' : 'Storage Broken' }}{{ detailInstalled.storage_error ? ` — ${detailInstalled.storage_error}` : '' }}
                  </span>
                  <span v-else-if="detailInstalled?.repair_needed" class="text-amber-600">
                    {{ detailInstalled.data_missing ? 'Data Missing (Repair Required)' : 'Needs Repair' }}
                  </span>
                  <span v-else-if="detailCatalog?.update_available" class="text-emerald-600">Update Available</span>
                  <span v-else-if="detailInstalled?.status === 'running'" class="text-emerald-600">Running ({{ detailInstalled.health }})</span>
                  <span v-else-if="detailInstalled" style="color: var(--puq-text-muted);">Stopped</span>
                  <span v-else style="color: var(--puq-text-muted);">Available</span>
                </div>

                <!-- Action Split Button + Dropdown (ref-196) -->
                <div class="relative inline-flex items-center pt-1" @click.stop>
                  <template v-if="activeAppOp(detailAppId)">
                    <button
                      type="button"
                      disabled
                      class="inline-flex items-center gap-1.5 rounded-full border px-4 py-1 text-xs font-medium opacity-75 cursor-not-allowed"
                      :class="appOpTextClass(activeAppOp(detailAppId)!)"
                      style="border-color: var(--puq-border-strong);"
                    >
                      <PuqLoader variant="spinner" class="h-3.5 w-3.5" />
                      <span>{{ appOpStatusLabel(activeAppOp(detailAppId)!) }}...</span>
                    </button>
                    <button
                      v-if="activeAppOp(detailAppId)!.can_cancel && isAdmin"
                      type="button"
                      :disabled="cancellingAppIds.includes(detailAppId!)"
                      class="ml-1.5 rounded-full border px-4 py-1 text-xs font-medium hover:bg-black/5 disabled:opacity-50 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="cancelAppOperation(detailAppId!)"
                    >
                      {{ cancellingAppIds.includes(detailAppId!) ? 'Cancelling...' : 'Cancel' }}
                    </button>
                  </template>
                  <template v-else-if="detailInstalled">
                    <button
                      v-if="detailInstalled.status === 'running' && primaryWindow(detailInstalled)"
                      type="button"
                      class="rounded-l-full border px-5 py-1 text-xs font-medium hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="openAppWindow(detailInstalled, primaryWindow(detailInstalled)!)"
                    >
                      Open
                    </button>
                    <button
                      v-else-if="isAdmin"
                      type="button"
                      class="rounded-l-full border px-5 py-1 text-xs font-medium hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="appAction(detailInstalled.id, 'start')"
                    >
                      Run
                    </button>
                    <button
                      v-else
                      type="button"
                      disabled
                      class="rounded-l-full border px-5 py-1 text-xs font-medium opacity-50"
                      style="border-color: var(--puq-border-strong);"
                    >
                      Stopped
                    </button>

                    <button
                      type="button"
                      class="rounded-r-full border border-l-0 px-2 py-1 hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="detailMenuOpen = !detailMenuOpen"
                    >
                      <ChevronDown class="h-3.5 w-3.5" />
                    </button>

                    <div
                      v-if="detailMenuOpen"
                      class="absolute left-0 top-full mt-1 z-30 w-48 rounded-lg border py-1 shadow-xl text-xs"
                      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
                    >
                      <template v-for="w in detailInstalled.windows" :key="w.id">
                        <template v-if="detailInstalled.status === 'running' && canOpenWindow(detailInstalled, w)">
                          <button
                            v-if="w.open_mode !== 'new_tab'"
                            type="button"
                            class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 hover:text-[#0077e6] cursor-pointer"
                            @click="detailMenuOpen = false; openAppWindow(detailInstalled, w, 'window')"
                          >
                            {{ w.role === 'admin' ? `${w.title} (Window)` : 'Open in Window' }}
                          </button>
                          <button
                            v-if="w.open_mode !== 'window'"
                            type="button"
                            class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 hover:text-[#0077e6] cursor-pointer"
                            @click="detailMenuOpen = false; openAppWindow(detailInstalled, w, 'new_tab')"
                          >
                            {{ w.role === 'admin' ? `${w.title} (New Tab)` : 'Open in New Tab' }}
                          </button>
                        </template>
                      </template>
                      <template v-if="isAdmin">
                        <div class="my-1 border-t" style="border-color: var(--puq-border);" />
                        <button
                          v-if="detailInstalled.status === 'running'"
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="appAction(detailInstalled.id, 'stop')"
                        >
                          Stop
                        </button>
                        <button
                          v-else
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="appAction(detailInstalled.id, 'start')"
                        >
                          Run
                        </button>
                        <button
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="appAction(detailInstalled.id, 'restart')"
                        >
                          Restart
                        </button>
                        <button
                          type="button"
                          class="w-full px-3 py-1.5 text-left text-amber-600 hover:bg-amber-500/10 cursor-pointer"
                          @click="appAction(detailInstalled.id, 'repair')"
                        >
                          Repair / Reinstall
                        </button>
                        <button
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="toggleDetailAutoUpdate(detailInstalled)"
                        >
                          Auto-update ({{ detailInstalled.auto_update_mode === 'all' ? 'On' : 'Default' }})
                        </button>
                        <button
                          v-if="detailInstalled.config_schema && detailInstalled.config_schema.length > 0"
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="openConfigModal(detailInstalled)"
                        >
                          Configure Settings
                        </button>
                        <button
                          v-if="detailInstalled.assigned_ports && Object.keys(detailInstalled.assigned_ports).length > 0"
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="detailMenuOpen = false; openPortsModal(detailInstalled)"
                        >
                          Configure Ports
                        </button>
                        <button
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="openGPUsModal(detailInstalled)"
                        >
                          Configure GPUs ({{ detailInstalled.assigned_gpus?.length || 0 }})
                        </button>
                        <button
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="openHardwareModal(detailInstalled)"
                        >
                          Hardware &amp; Seat Broker
                        </button>
                        <button
                          v-if="detailInstalled.storage_slots?.length"
                          type="button"
                          class="w-full px-3 py-1.5 text-left hover:bg-[#0077e6]/10 cursor-pointer"
                          @click="openMoveStorageModal(detailInstalled)"
                        >
                          Move Storage Slot
                        </button>
                        <button
                          v-if="detailInstalled.has_rollback"
                          type="button"
                          class="w-full px-3 py-1.5 text-left text-amber-500 hover:bg-amber-500/10 cursor-pointer"
                          @click="rollbackAppUpdate(detailInstalled)"
                        >
                          Rollback Update
                        </button>
                        <div class="my-1 border-t" style="border-color: var(--puq-border);" />
                        <button
                          type="button"
                          class="w-full px-3 py-1.5 text-left text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                          @click="openUninstallModal(detailInstalled)"
                        >
                          Uninstall
                        </button>
                      </template>
                    </div>
                  </template>

                  <button
                    v-else-if="detailCatalog && isAdmin"
                    type="button"
                    class="rounded-full bg-[#0077e6] px-6 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
                    @click="openCatalogInstallWizard(detailCatalog)"
                  >
                    Install
                  </button>
                  <button
                    v-if="detailCatalog?.update_available && isAdmin"
                    type="button"
                    :disabled="updatingAppIds.includes(detailCatalog.id)"
                    class="ml-2 rounded-full bg-emerald-600 px-5 py-1.5 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-60 cursor-pointer"
                    @click="updateSingleApp(detailCatalog)"
                  >
                    {{ updatingAppIds[0] === detailCatalog.id ? `Updating ${opProgressByApp[detailCatalog.id]?.percent ?? 0}%` : updatingAppIds.includes(detailCatalog.id) ? 'Waiting...' : `Update to v${detailCatalog.version}` }}
                  </button>
                  <button
                    v-if="detailCatalog && updatingAppIds.includes(detailCatalog.id) && isAdmin"
                    type="button"
                    :disabled="cancellingAppIds.includes(detailCatalog.id)"
                    class="ml-1.5 rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 disabled:opacity-50 cursor-pointer"
                    style="border-color: var(--puq-border-strong);"
                    @click="cancelAppOperation(detailCatalog.id)"
                  >
                    {{ cancellingAppIds.includes(detailCatalog.id) ? 'Cancelling...' : 'Cancel' }}
                  </button>
                </div>
              </div>
            </div>

            <div class="border-t pt-4 space-y-4" style="border-color: var(--puq-border);">
              <div
                v-if="detailInstalled?.repair_needed && isAdmin"
                class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-xs"
              >
                <div class="flex items-start gap-2.5 text-amber-700 dark:text-amber-300">
                  <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" />
                  <div>
                    <div class="font-semibold">Application integrity issue detected</div>
                    <div class="text-[11px] opacity-90">{{ detailInstalled.repair_reason || 'Storage directories or containers are missing.' }}</div>
                  </div>
                </div>
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-lg bg-amber-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-amber-700 cursor-pointer"
                  @click="appAction(detailInstalled.id, 'repair')"
                >
                  <Wrench class="h-3.5 w-3.5" />
                  Repair / Reinstall
                </button>
              </div>

              <p class="text-xs leading-relaxed">
                {{ detailInstalled?.description || detailCatalog?.description }}
              </p>

              <div v-if="(detailInstalled?.release_notes || detailCatalog?.release_notes)?.length" class="space-y-1.5">
                <div class="font-semibold">What's new in version {{ detailCatalog?.version || detailInstalled?.version }}</div>
                <ul class="list-disc pl-5 space-y-0.5 text-xs" style="color: var(--puq-text-muted);">
                  <li v-for="(note, idx) in (detailInstalled?.release_notes || detailCatalog?.release_notes)" :key="idx">{{ note }}</li>
                </ul>
              </div>

              <!-- Screenshots Gallery (ref-195) -->
              <div v-if="detailScreenshots.length > 0" class="space-y-2">
                <div class="font-semibold text-xs">Screenshots</div>
                <div class="flex gap-3 overflow-x-auto pb-1">
                  <button
                    v-for="(scUrl, idx) in detailScreenshots"
                    :key="scUrl"
                    type="button"
                    class="group relative shrink-0 overflow-hidden rounded-xl border transition hover:border-[#0077e6] cursor-pointer"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                    @click="screenshotPreviewUrl = scUrl"
                  >
                    <img :src="scUrl" :alt="`Screenshot ${idx + 1}`" class="h-36 w-60 object-cover" />
                  </button>
                </div>
              </div>

              <!-- Launch Mode Configuration when installed -->
              <div v-if="detailInstalled && detailInstalled.windows.length > 0" class="rounded-xl border p-3.5 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="font-semibold text-xs">Main Menu &amp; Launch Behavior</div>
                <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div
                    v-for="w in detailInstalled.windows"
                    :key="w.id"
                    class="flex items-center justify-between gap-3 rounded-lg border px-3 py-2"
                    style="border-color: var(--puq-border);"
                  >
                    <div class="flex items-center gap-2.5 min-w-0">
                      <img
                        v-if="w.icon || detailInstalled.has_icon"
                        :src="`/api/v1/apps/${detailInstalled.id}/icon?window=${encodeURIComponent(w.id)}`"
                        :alt="w.title"
                        class="h-8 w-8 rounded-lg shrink-0 object-contain border"
                        style="border-color: var(--puq-border);"
                      />
                      <div class="min-w-0">
                        <div class="font-medium truncate">{{ w.title }}</div>
                        <div class="text-[11px]" style="color: var(--puq-text-muted);">
                          {{ w.role === 'admin' ? 'Administrator window' : 'User window' }} &middot; {{ w.path }}
                        </div>
                      </div>
                    </div>
                    <select
                      v-if="(w.open_mode || 'both') === 'both'"
                      :value="effectiveWindowMode(detailInstalled, w)"
                      class="rounded border bg-transparent px-2 py-1 text-xs"
                      style="border-color: var(--puq-border-strong);"
                      @change="setDetailWindowMode(detailInstalled, w, ($event.target as HTMLSelectElement).value as 'window' | 'new_tab')"
                    >
                      <option value="window">Desktop Window</option>
                      <option value="new_tab">New Browser Tab</option>
                    </select>
                    <span v-else class="rounded-full border px-2.5 py-0.5 text-[11px]" style="border-color: var(--puq-border-strong); color: var(--puq-text-muted);">
                      {{ w.open_mode === 'new_tab' ? 'New Tab only' : 'Window only' }}
                    </span>
                  </div>
                </div>
              </div>

              <!-- Assigned Host Network Ports -->
              <div
                v-if="detailInstalled?.assigned_ports && Object.keys(detailInstalled.assigned_ports).length > 0"
                class="rounded-xl border p-3.5 space-y-2"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
              >
                <div class="flex items-center justify-between gap-2">
                  <div class="font-semibold text-xs">Forwarded Host Ports</div>
                  <button
                    v-if="isAdmin"
                    type="button"
                    class="rounded border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer"
                    style="border-color: var(--puq-border-strong);"
                    @click="openPortsModal(detailInstalled)"
                  >
                    Configure Ports
                  </button>
                </div>
                <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                  <div
                    v-for="(p, pid) in detailInstalled.assigned_ports"
                    :key="pid"
                    class="flex items-center justify-between gap-3 rounded-lg border px-3 py-2"
                    style="border-color: var(--puq-border);"
                  >
                    <div class="min-w-0">
                      <div class="font-medium">{{ pid }} ({{ p.protocol.toUpperCase() }})</div>
                      <div class="text-[11px]" style="color: var(--puq-text-muted);">
                        Host :{{ p.host_port }} &rarr; Container :{{ p.container_port }}
                      </div>
                    </div>
                    <a
                      v-if="p.protocol === 'tcp' && detailInstalled.status === 'running'"
                      :href="appHostPortURL(p.host_port)"
                      target="_blank"
                      rel="noopener"
                      class="inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11px] font-medium text-[#0077e6] hover:bg-[#0077e6]/10"
                      style="border-color: var(--puq-border-strong);"
                    >
                      <ExternalLink class="h-3 w-3" /> Open :{{ p.host_port }}
                    </a>
                  </div>
                </div>
              </div>

              <!-- Compose Services Topology -->
              <div v-if="detailInstalled?.services?.length" class="rounded-xl border p-3.5 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="font-semibold text-xs">Containers ({{ detailInstalled.services.length }})</div>
                <div class="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                  <div
                    v-for="svc in detailInstalled.services"
                    :key="svc.name"
                    class="rounded-lg border px-3 py-2 space-y-0.5"
                    style="border-color: var(--puq-border);"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span class="font-semibold">{{ svc.name }}</span>
                      <span class="rounded-full px-2 py-0.5 text-[10px] font-medium" :class="svc.state === 'running' ? 'bg-emerald-500/15 text-emerald-600' : 'bg-slate-500/15 text-slate-500'">
                        {{ svc.state }}
                      </span>
                    </div>
                    <div class="text-[11px] truncate" style="color: var(--puq-text-muted);">{{ svc.role }} &middot; {{ svc.container_id || 'on-demand' }}</div>
                    <div class="text-[10px] font-mono truncate" style="color: var(--puq-text-muted);">{{ svc.image }}</div>
                  </div>
                </div>
              </div>

              <!-- Multi-User Instances & Auto-Sleep (per-user-instance) -->
              <div v-if="detailInstalled && detailInstalled.execution_mode === 'per-user-instance' && isAdmin" class="rounded-xl border p-3.5 space-y-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <div class="font-semibold text-xs">Per-User Container Instances</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">Isolated container &amp; storage per user, with automatic idle sleep.</div>
                  </div>
                  <div class="flex flex-wrap items-center gap-2">
                    <label class="flex items-center gap-1.5 text-[11px]">
                      <span>Auto-Sleep:</span>
                      <select
                        :value="instanceIdleMinutes"
                        class="rounded border bg-transparent px-2 py-1 text-xs"
                        style="border-color: var(--puq-border-strong);"
                        @change="saveIdleSleepPolicy(detailInstalled.id, Number(($event.target as HTMLSelectElement).value))"
                      >
                        <option :value="0">Never</option>
                        <option :value="1">1 min</option>
                        <option :value="5">5 min</option>
                        <option :value="15">15 min</option>
                        <option :value="30">30 min</option>
                        <option :value="60">60 min</option>
                      </select>
                    </label>
                    <button
                      type="button"
                      class="rounded border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="restartAllInstances(detailInstalled.id)"
                    >
                      Restart All
                    </button>
                    <button
                      type="button"
                      class="rounded border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="loadAppInstances(detailInstalled.id)"
                    >
                      Refresh
                    </button>
                  </div>
                </div>
                <div class="rounded border overflow-hidden" style="border-color: var(--puq-border);">
                  <table class="w-full text-left text-xs">
                    <thead class="border-b" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
                      <tr>
                        <th class="px-3 py-1.5 font-medium">User</th>
                        <th class="px-3 py-1.5 font-medium">Status</th>
                        <th class="px-3 py-1.5 font-medium">Container ID</th>
                        <th class="px-3 py-1.5 font-medium">Idle</th>
                        <th class="px-3 py-1.5 font-medium text-right">Actions</th>
                      </tr>
                    </thead>
                    <tbody class="divide-y" style="border-color: var(--puq-border);">
                      <tr v-for="inst in userInstances" :key="inst.username">
                        <td class="px-3 py-1.5 font-medium">{{ inst.username }}</td>
                        <td class="px-3 py-1.5">
                          <span class="rounded-full px-2 py-0.5 text-[10px] font-medium" :class="inst.status === 'running' ? 'bg-emerald-500/15 text-emerald-600' : 'bg-slate-500/15 text-slate-500'">
                            {{ inst.status }}
                          </span>
                        </td>
                        <td class="px-3 py-1.5 font-mono text-[11px]">{{ inst.container_id || '-' }}</td>
                        <td class="px-3 py-1.5 text-[11px]">{{ inst.status === 'running' ? `${inst.idle_seconds}s` : '-' }}</td>
                        <td class="px-3 py-1.5 text-right space-x-1.5">
                          <button v-if="inst.status !== 'running'" type="button" class="text-[#0077e6] hover:underline cursor-pointer" @click="instanceAction(detailInstalled.id, inst.username, 'start')">Wake</button>
                          <button v-else type="button" class="hover:underline cursor-pointer" @click="instanceAction(detailInstalled.id, inst.username, 'stop')">Sleep</button>
                          <button v-if="inst.status === 'running'" type="button" class="hover:underline cursor-pointer" @click="instanceAction(detailInstalled.id, inst.username, 'restart')">Restart</button>
                          <button type="button" class="text-rose-500 hover:underline cursor-pointer" @click="instanceAction(detailInstalled.id, inst.username, 'purge')">Purge</button>
                        </td>
                      </tr>
                      <tr v-if="userInstances.length === 0">
                        <td colspan="5" class="px-3 py-3 text-center" style="color: var(--puq-text-muted);">
                          {{ instancesLoading ? 'Loading instances...' : 'No user instances spawned yet. Open the app to launch a dedicated container.' }}
                        </td>
                      </tr>
                    </tbody>
                  </table>
                </div>
              </div>

              <!-- Other Information Table (ref-195) -->
              <div class="space-y-3 pt-2 border-t" style="border-color: var(--puq-border);">
                <div class="font-semibold">Other Information</div>
                <div class="grid grid-cols-2 sm:grid-cols-4 gap-4 text-xs">
                  <div>
                    <div style="color: var(--puq-text-muted);">Developer:</div>
                    <div class="font-medium text-[#0077e6]">{{ detailInstalled?.developer || detailCatalog?.developer }}</div>
                  </div>
                  <div>
                    <div style="color: var(--puq-text-muted);">Repository:</div>
                    <span
                      class="inline-flex items-center mt-0.5 rounded-full border px-2 py-0.5 text-[10px] font-medium"
                      :class="getRepoBadge(detailInstalled?.source_type || detailCatalog?.source_type, detailInstalled?.source || detailCatalog?.source).classes"
                    >
                      {{ getRepoBadge(detailInstalled?.source_type || detailCatalog?.source_type, detailInstalled?.source || detailCatalog?.source).fullName }}
                    </span>
                  </div>
                  <div>
                    <div style="color: var(--puq-text-muted);">Installed version:</div>
                    <div class="font-medium">{{ detailInstalled?.version || 'Not installed' }}</div>
                  </div>
                  <div>
                    <div style="color: var(--puq-text-muted);">Installed volume:</div>
                    <div class="font-medium">
                      {{ detailInstalled ? getVolumeName(Object.values(detailInstalled.slot_volume_ids || {})[0]) : '-' }}
                    </div>
                  </div>
                  <div>
                    <div style="color: var(--puq-text-muted);">Newest online version:</div>
                    <div class="font-medium">{{ detailCatalog?.version || detailInstalled?.version }}</div>
                  </div>
                  <div>
                    <div style="color: var(--puq-text-muted);">Category:</div>
                    <span class="inline-block mt-0.5 rounded border px-2 py-0.5 text-[11px]" style="border-color: var(--puq-border-strong);">
                      {{ detailInstalled?.category || detailCatalog?.category }}
                    </span>
                  </div>
                  <div>
                    <div style="color: var(--puq-text-muted);">Execution mode:</div>
                    <div class="font-medium">{{ detailInstalled?.execution_mode || 'shared-personal' }}</div>
                  </div>
                  <div v-if="detailCatalog?.license || detailInstalled?.version">
                    <div style="color: var(--puq-text-muted);">License:</div>
                    <div class="flex flex-wrap items-center gap-1.5 font-medium">
                      <span
                        v-if="detailCatalog?.license?.proprietary"
                        class="inline-flex items-center rounded-full border border-amber-500/40 bg-amber-500/15 px-2 py-0.5 text-[10px] font-semibold text-amber-600 dark:text-amber-300"
                      >
                        Proprietary ({{ detailCatalog.license.spdx || 'EULA' }})
                      </span>
                      <span v-else>{{ detailCatalog?.license?.spdx || 'Open Source' }}</span>
                      <button
                        v-if="detailCatalog?.license?.proprietary"
                        type="button"
                        class="text-[#0077e6] hover:underline cursor-pointer"
                        @click="openLicenseViewer(detailCatalog.id, detailCatalog.name, detailCatalog.version, detailCatalog.license?.spdx || 'Proprietary')"
                      >
                        View License
                      </button>
                    </div>
                  </div>
                  <div v-if="detailInstalled">
                    <div style="color: var(--puq-text-muted);">GPU acceleration (shared CDI):</div>
                    <div class="font-mono text-[11px] font-medium flex flex-wrap items-center gap-1.5">
                      <span>{{ detailInstalled.assigned_gpus?.length ? detailInstalled.assigned_gpus.join(', ') : 'None' }}</span>
                      <button
                        v-if="isAdmin"
                        type="button"
                        class="text-[#0077e6] hover:underline cursor-pointer font-sans"
                        @click="openGPUsModal(detailInstalled)"
                      >
                        (Configure)
                      </button>
                    </div>
                  </div>
                  <div v-if="detailInstalled?.config_schema?.length">
                    <div style="color: var(--puq-text-muted);">Configuration:</div>
                    <div class="font-medium flex flex-wrap items-center gap-1.5">
                      <span>{{ detailInstalled.config_schema.length }} field(s)</span>
                      <button
                        v-if="isAdmin"
                        type="button"
                        class="text-[#0077e6] hover:underline cursor-pointer"
                        @click="openConfigModal(detailInstalled)"
                      >
                        (Configure Settings)
                      </button>
                    </div>
                  </div>
                </div>
              </div>

              <!-- Recommended Packages (ref-195) -->
              <div v-if="recommendedPackages.length > 0" class="space-y-2.5 pt-3 border-t" style="border-color: var(--puq-border);">
                <div class="font-semibold text-xs">Recommended Packages</div>
                <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
                  <div
                    v-for="rec in recommendedPackages"
                    :key="rec.id"
                    class="flex items-start gap-3 rounded-xl border p-3 hover:bg-[#0077e6]/[0.04] transition cursor-pointer"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                    @click="navigateTo(activeTab, rec.id)"
                  >
                    <div class="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg border overflow-hidden" style="border-color: var(--puq-border);">
                      <img v-if="rec.has_icon" :src="rec.icon_url" :alt="rec.name" class="h-8 w-8 object-contain" />
                      <Package v-else class="h-5 w-5 text-[#0077e6]" />
                    </div>
                    <div class="min-w-0 flex-1 space-y-1">
                      <div class="font-semibold text-xs truncate">{{ rec.name }}</div>
                      <div class="text-[11px] truncate" style="color: var(--puq-text-muted);">{{ rec.category }}</div>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </template>

        <!-- INSTALLED VIEW (ref-189) -->
        <template v-else-if="activeTab === 'installed'">
          <section v-if="updatesAvailable.length > 0" class="space-y-2.5">
            <div class="flex items-center justify-between">
              <h3 class="text-xs font-medium" style="color: var(--puq-text-muted);">Updates available</h3>
              <button
                v-if="isAdmin"
                type="button"
                :disabled="updatingAppIds.length > 0"
                class="text-xs font-semibold text-emerald-600 hover:underline disabled:opacity-50 cursor-pointer"
                @click="updateAllApps"
              >
                {{ updatingAppIds.length > 0 ? 'Updating...' : 'Update All' }}
              </button>
            </div>
            <InlineErrorAlert :message="updateError" />
            <div class="rounded-xl border divide-y overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
              <div
                v-for="u in updatesAvailable"
                :key="u.id"
                class="flex items-center gap-4 p-3.5 hover:bg-black/[0.02] cursor-pointer"
                @click="navigateTo('installed', u.id)"
              >
                <div class="flex h-12 w-12 shrink-0 items-center justify-center rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
                  <img v-if="u.has_icon" :src="u.icon_url" :alt="u.name" class="h-10 w-10 object-contain" />
                  <Box v-else class="h-6 w-6 text-[#0077e6]" />
                </div>
                <div class="w-44 shrink-0">
                  <div class="font-semibold text-sm">{{ u.name }}</div>
                  <div class="text-[11px] font-medium text-emerald-600">
                    {{ updatingAppIds[0] === u.id ? `Updating (${opProgressByApp[u.id]?.percent ?? 0}%)...` : updatingAppIds.includes(u.id) ? 'Waiting...' : 'Update Available' }}
                  </div>
                </div>
                <div class="flex-1 min-w-0 text-[11px]" style="color: var(--puq-text-muted);">
                  <div>Newest online version: {{ u.version }}</div>
                  <div v-if="updatingAppIds[0] === u.id" class="mt-1 flex items-center gap-2">
                    <PuqLoader variant="wave" class="h-4 w-4" />
                    <div class="h-1.5 w-48 overflow-hidden rounded-full bg-black/10 dark:bg-white/10">
                      <div class="h-full rounded-full bg-emerald-600 transition-all duration-300" :style="{ width: `${Math.max(8, opProgressByApp[u.id]?.percent ?? 10)}%` }" />
                    </div>
                  </div>
                  <div v-else-if="u.release_notes?.length" class="truncate">{{ u.release_notes[0] }}</div>
                </div>
                <div v-if="isAdmin" class="flex items-center gap-1.5 shrink-0">
                  <button
                    type="button"
                    :disabled="updatingAppIds.includes(u.id)"
                    class="rounded-full bg-emerald-600 px-4 py-1 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-55 cursor-pointer"
                    @click.stop="updateSingleApp(u)"
                  >
                    {{ updatingAppIds[0] === u.id ? `${opProgressByApp[u.id]?.percent ?? 0}%` : updatingAppIds.includes(u.id) ? 'Waiting...' : 'Update' }}
                  </button>
                  <button
                    v-if="updatingAppIds.includes(u.id)"
                    type="button"
                    :disabled="cancellingAppIds.includes(u.id)"
                    class="rounded-full border px-3 py-1 text-xs font-medium hover:bg-black/5 disabled:opacity-50 cursor-pointer"
                    style="border-color: var(--puq-border-strong);"
                    @click.stop="cancelAppOperation(u.id)"
                  >
                    {{ cancellingAppIds.includes(u.id) ? 'Cancelling...' : 'Cancel' }}
                  </button>
                </div>
              </div>
            </div>
          </section>

          <section class="space-y-2.5">
            <h3 class="text-xs font-medium" style="color: var(--puq-text-muted);">Installed</h3>
            <div
              v-if="filteredInstalled.length === 0 && installingPlaceholderApps.length === 0"
              class="rounded-xl border p-8 text-center text-xs"
              style="border-color: var(--puq-border); color: var(--puq-text-muted);"
            >
              No PUQ Apps installed yet. Open <button type="button" class="text-[#0077e6] hover:underline cursor-pointer" @click="navigateTo('all', null)">All Packages</button> to install an application.
            </div>
            <div v-else class="grid border-t border-l rounded-xl overflow-hidden" style="grid-template-columns: repeat(auto-fill, minmax(235px, 1fr)); border-color: var(--puq-border);">
              <div
                v-for="item in installingPlaceholderApps"
                :key="`inst-${item.id}`"
                class="flex items-start gap-3.5 border-r border-b p-4 hover:bg-[#0077e6]/[0.04] transition cursor-pointer"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                @click="navigateTo('installed', item.id)"
              >
                <div class="flex h-12 w-12 shrink-0 items-center justify-center rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
                  <img v-if="item.has_icon" :src="item.icon_url" :alt="item.name" class="h-10 w-10 object-contain" />
                  <Box v-else class="h-6 w-6 text-[#0077e6]" />
                </div>
                <div class="min-w-0 flex-1 space-y-1.5">
                  <div class="font-semibold text-xs leading-snug line-clamp-2 break-words">{{ item.name }}</div>
                  <div class="space-y-1 pt-0.5">
                    <div class="flex items-center justify-between gap-2 text-[10px] font-medium text-[#0077e6]">
                      <span class="inline-flex items-center gap-1 truncate">
                        <PuqLoader variant="spinner" class="h-3 w-3 shrink-0" />
                        <span class="truncate">{{ appOpStatusLabel(item.op) }}</span>
                      </span>
                      <span class="font-mono shrink-0">{{ item.op.percent }}%</span>
                    </div>
                    <div class="text-[10px] truncate" style="color: var(--puq-text-muted);">{{ item.op.message }}</div>
                    <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                      <div class="h-full bg-[#0077e6] transition-all duration-300" :style="{ width: `${Math.max(8, item.op.percent)}%` }" />
                    </div>
                  </div>
                </div>
              </div>
              <div
                v-for="app in filteredInstalled"
                :key="app.id"
                class="flex items-start gap-3.5 border-r border-b p-4 hover:bg-[#0077e6]/[0.04] transition cursor-pointer"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                @click="navigateTo('installed', app.id)"
              >
                <div class="flex h-12 w-12 shrink-0 items-center justify-center rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
                  <img v-if="app.has_icon" :src="app.icon_url" :alt="app.name" class="h-10 w-10 object-contain" />
                  <Box v-else class="h-6 w-6 text-[#0077e6]" />
                </div>
                <div class="min-w-0 flex-1 space-y-1.5">
                  <div class="font-semibold text-xs leading-snug line-clamp-2 break-words">{{ app.name }}</div>
                  <div class="flex flex-wrap items-center gap-1.5 text-[11px]" style="color: var(--puq-text-muted);">
                    <span>{{ formatDateUS(app.installed_at) }}</span>
                    <span
                      class="inline-flex items-center rounded-full border px-1.5 py-0.5 text-[10px] font-medium leading-none"
                      :class="getRepoBadge(app.source_type, app.source).classes"
                      :title="getRepoBadge(app.source_type, app.source).fullName"
                    >
                      {{ getRepoBadge(app.source_type, app.source).label }}
                    </span>
                  </div>
                  <div v-if="activeAppOp(app.id)" class="space-y-1 pt-0.5">
                    <div class="flex items-center justify-between gap-2 text-[10px] font-medium" :class="appOpTextClass(activeAppOp(app.id)!)">
                      <span class="inline-flex items-center gap-1 truncate">
                        <PuqLoader variant="spinner" class="h-3 w-3 shrink-0" />
                        <span class="truncate">{{ appOpStatusLabel(activeAppOp(app.id)!) }}</span>
                      </span>
                      <span class="font-mono shrink-0">{{ activeAppOp(app.id)!.percent }}%</span>
                    </div>
                    <div class="text-[10px] truncate" style="color: var(--puq-text-muted);">{{ activeAppOp(app.id)!.message }}</div>
                    <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                      <div class="h-full transition-all duration-300" :class="appOpBarClass(activeAppOp(app.id)!)" :style="{ width: `${Math.max(8, activeAppOp(app.id)!.percent)}%` }" />
                    </div>
                  </div>
                  <div v-else class="flex flex-wrap items-center gap-1.5">
                    <button
                      v-if="app.repair_needed && isAdmin"
                      type="button"
                      class="inline-flex items-center gap-1 rounded-full border border-amber-500/40 bg-amber-500/15 px-3 py-0.5 text-[11px] font-medium text-amber-600 hover:bg-amber-500/25 cursor-pointer"
                      @click.stop="appAction(app.id, 'repair')"
                    >
                      <Wrench class="h-3 w-3" /> Repair
                    </button>
                    <button
                      v-else-if="app.status === 'running' && primaryWindow(app)"
                      type="button"
                      class="rounded-full border px-3.5 py-0.5 text-[11px] font-medium text-[#0077e6] hover:bg-[#0077e6]/10 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click.stop="openAppWindow(app, primaryWindow(app)!)"
                    >
                      Open
                    </button>
                    <button
                      v-else-if="app.status !== 'running' && isAdmin"
                      type="button"
                      class="rounded-full border px-3.5 py-0.5 text-[11px] font-medium hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click.stop="appAction(app.id, 'start')"
                    >
                      Run
                    </button>
                    <span
                      v-else
                      class="inline-block rounded-full border px-3.5 py-0.5 text-[11px]"
                      style="border-color: var(--puq-border); color: var(--puq-text-muted);"
                    >
                      Installed
                    </span>
                  </div>
                </div>
              </div>
            </div>
          </section>
        </template>

        <!-- CONTAINER IMAGES MANAGER VIEW -->
        <template v-else-if="activeTab === 'images' && isAdmin">
          <div class="space-y-4 max-w-6xl">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 class="text-base font-bold">Application Container Images</h2>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">
                  Inspect container images in @puq-docker, reclaim disk space from uninstalled apps, and configure scheduled cleanup.
                </div>
              </div>
              <div class="flex items-center gap-2">
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
                  style="border-color: var(--puq-border-strong);"
                  @click="loadImagesAndSchedule"
                >
                  <PuqLoader v-if="imagesLoading" variant="spinner" class="h-3.5 w-3.5" />
                  <RefreshCw v-else class="h-3.5 w-3.5" />
                  Refresh
                </button>
                <button
                  type="button"
                  :disabled="imagesOverview.reclaimable_count === 0 || isBusy('prune-images')"
                  class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-45 cursor-pointer"
                  @click="pruneUnusedAppImages"
                >
                  <PuqLoader v-if="isBusy('prune-images')" variant="spinner" class="h-3.5 w-3.5" />
                  <Trash2 v-else class="h-3.5 w-3.5" />
                  {{ isBusy('prune-images') ? 'Pruning...' : `Prune Unused App Images (${imagesOverview.reclaimable_count})` }}
                </button>
              </div>
            </div>

            <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Total Stored Images</div>
                <div class="text-lg font-bold">{{ imagesOverview.total_count }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ fmtBytes(imagesOverview.total_bytes) }}</div>
              </div>
              <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Reclaimable App Images</div>
                <div class="text-lg font-bold text-amber-600">{{ imagesOverview.reclaimable_count }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ fmtBytes(imagesOverview.reclaimable_bytes) }} reclaimable</div>
              </div>
              <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">User Docker Protection</div>
                <div class="text-sm font-semibold text-emerald-600 mt-1">puqnas.scope=user Protected</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Never deleted by App Center cleanup</div>
              </div>
            </div>

            <!-- Scheduled Cleanup Panel (Task Scheduler Integration) -->
            <div
              v-if="pruneTask"
              class="rounded-xl border p-4 space-y-3"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
            >
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <div class="font-semibold text-xs">Scheduled Unused Image Cleanup (Task Scheduler)</div>
                  <div class="text-[11px]" style="color: var(--puq-text-muted);">
                    Next run: {{ pruneTaskDraft.enabled ? (pruneTask.next_run_at || 'Pending') : 'Disabled' }}
                    <span v-if="pruneTask.last_status"> &middot; Last status: {{ pruneTask.last_status }}</span>
                  </div>
                </div>
                <div class="flex items-center gap-2">
                  <button
                    type="button"
                    :disabled="isBusy('run-prune-now')"
                    class="inline-flex items-center gap-1.5 rounded border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer disabled:opacity-55"
                    style="border-color: var(--puq-border-strong);"
                    @click="runPruneTaskNow"
                  >
                    <PuqLoader v-if="isBusy('run-prune-now')" variant="spinner" class="h-3 w-3" />
                    <span>{{ isBusy('run-prune-now') ? 'Running...' : 'Run Task Now' }}</span>
                  </button>
                  <button
                    type="button"
                    class="inline-flex items-center gap-1 text-[11px] text-[#0077e6] hover:underline cursor-pointer"
                    @click="emit('open-system-app', 'control-panel', 'task-scheduler')"
                  >
                    <ExternalLink class="h-3 w-3" /> Open Task Scheduler
                  </button>
                </div>
              </div>

              <div class="flex flex-wrap items-center gap-3 text-xs">
                <label class="flex items-center gap-1.5 cursor-pointer">
                  <input v-model="pruneTaskDraft.enabled" type="checkbox" class="accent-[#0077e6]" />
                  <span>Enable automatic cleanup</span>
                </label>
                <select
                  v-model="pruneTaskDraft.frequency"
                  :disabled="!pruneTaskDraft.enabled"
                  class="rounded border bg-transparent px-2.5 py-1 text-xs disabled:opacity-50"
                  style="border-color: var(--puq-border-strong);"
                >
                  <option value="daily">Daily</option>
                  <option value="weekly">Weekly</option>
                  <option value="monthly">Monthly</option>
                </select>
                <select
                  v-if="pruneTaskDraft.frequency === 'weekly'"
                  v-model.number="pruneTaskDraft.weekday"
                  :disabled="!pruneTaskDraft.enabled"
                  class="rounded border bg-transparent px-2.5 py-1 text-xs disabled:opacity-50"
                  style="border-color: var(--puq-border-strong);"
                >
                  <option :value="0">Sunday</option>
                  <option :value="1">Monday</option>
                  <option :value="2">Tuesday</option>
                  <option :value="3">Wednesday</option>
                  <option :value="4">Thursday</option>
                  <option :value="5">Friday</option>
                  <option :value="6">Saturday</option>
                </select>
                <input
                  v-if="pruneTaskDraft.frequency === 'monthly'"
                  v-model.number="pruneTaskDraft.day_of_month"
                  type="number"
                  min="1"
                  max="31"
                  :disabled="!pruneTaskDraft.enabled"
                  class="w-16 rounded border bg-transparent px-2 py-1 text-xs disabled:opacity-50"
                  style="border-color: var(--puq-border-strong);"
                />
                <input
                  v-model="pruneTaskDraft.start_time"
                  type="time"
                  :disabled="!pruneTaskDraft.enabled"
                  class="rounded border bg-transparent px-2 py-1 text-xs font-mono disabled:opacity-50"
                  style="border-color: var(--puq-border-strong);"
                />
                <button
                  type="button"
                  :disabled="isBusy('save-prune-schedule')"
                  class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-4 py-1 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer disabled:opacity-60"
                  @click="savePruneSchedule"
                >
                  <PuqLoader v-if="isBusy('save-prune-schedule')" variant="spinner" class="h-3.5 w-3.5" />
                  <span>{{ isBusy('save-prune-schedule') ? 'Saving...' : 'Save Schedule' }}</span>
                </button>
              </div>
            </div>

            <!-- Images Table -->
            <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
              <table class="w-full text-left text-xs">
                <thead class="border-b" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
                  <tr>
                    <th class="px-3.5 py-2 font-medium">Repository : Tag</th>
                    <th class="px-3.5 py-2 font-medium">Image ID</th>
                    <th class="px-3.5 py-2 font-medium">Size</th>
                    <th class="px-3.5 py-2 font-medium">Scope / Usage</th>
                    <th class="px-3.5 py-2 font-medium">Status</th>
                    <th class="px-3.5 py-2 font-medium text-right">Action</th>
                  </tr>
                </thead>
                <tbody class="divide-y" style="border-color: var(--puq-border);">
                  <tr v-for="img in imagesOverview.images" :key="img.id">
                    <td class="px-3.5 py-2 font-medium">
                      <span v-if="img.repo_tags.length">{{ img.repo_tags.join(', ') }}</span>
                      <span v-else class="italic" style="color: var(--puq-text-muted);">&lt;none&gt;:&lt;none&gt;</span>
                    </td>
                    <td class="px-3.5 py-2 font-mono text-[11px]">{{ img.short_id }}</td>
                    <td class="px-3.5 py-2">{{ fmtBytes(img.size_bytes) }}</td>
                    <td class="px-3.5 py-2 text-[11px]" style="color: var(--puq-text-muted);">
                      {{ img.status_reason }}
                    </td>
                    <td class="px-3.5 py-2">
                      <span
                        v-if="img.protected_user"
                        class="rounded-full bg-indigo-500/15 px-2 py-0.5 text-[10px] font-medium text-indigo-500"
                      >
                        User Docker (Protected)
                      </span>
                      <span
                        v-else-if="img.in_use"
                        class="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-medium text-emerald-600"
                      >
                        In Use
                      </span>
                      <span
                        v-else
                        class="rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-medium text-amber-600"
                      >
                        Unused (Deletable)
                      </span>
                    </td>
                    <td class="px-3.5 py-2 text-right">
                      <button
                        v-if="img.deletable"
                        type="button"
                        :disabled="isBusy(`delete-img-${img.id}`)"
                        class="inline-flex items-center gap-1 text-rose-500 hover:underline cursor-pointer disabled:opacity-50"
                        @click="deleteAppImage(img)"
                      >
                        <PuqLoader v-if="isBusy(`delete-img-${img.id}`)" variant="spinner" class="h-3 w-3" />
                        <Trash2 v-else class="h-3 w-3" /> {{ isBusy(`delete-img-${img.id}`) ? 'Deleting...' : 'Delete' }}
                      </button>
                      <span v-else class="text-[11px]" style="color: var(--puq-text-muted);">-</span>
                    </td>
                  </tr>
                  <tr v-if="imagesOverview.images.length === 0">
                    <td colspan="6" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
                      {{ imagesLoading ? 'Loading container images...' : 'No container images stored in @puq-docker.' }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </template>

        <!-- ORPHANED APPLICATION DATA & STORAGE FOOTPRINT -->
        <template v-else-if="activeTab === 'garbage' && isAdmin">
          <div class="space-y-4 max-w-6xl">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 class="text-base font-bold">Orphaned Application Data &amp; Storage Footprint</h2>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">
                  Monitors every application slot, snapshot, and configured path so leftover data from uninstalled or third-party apps can be safely reclaimed.
                </div>
              </div>
              <div class="flex items-center gap-2">
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
                  style="border-color: var(--puq-border-strong);"
                  @click="loadGarbage"
                >
                  <PuqLoader v-if="garbageLoading" variant="spinner" class="h-3.5 w-3.5" />
                  <RefreshCw v-else class="h-3.5 w-3.5" />
                  Scan Volumes
                </button>
                <button
                  type="button"
                  :disabled="garbageOverview.reclaimable_items_count === 0 || isBusy('clean-garbage')"
                  class="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-rose-700 disabled:opacity-45 cursor-pointer"
                  @click="garbageConfirmModal = { title: 'Clean All Orphaned App Data', label: `all ${garbageOverview.reclaimable_items_count} orphaned directory/snapshot item(s) (${fmtBytes(garbageOverview.reclaimable_bytes)})`, all: true }"
                >
                  <PuqLoader v-if="isBusy('clean-garbage')" variant="spinner" class="h-3.5 w-3.5" />
                  <Trash2 v-else class="h-3.5 w-3.5" />
                  Clean All Orphaned Data ({{ garbageOverview.reclaimable_items_count }})
                </button>
              </div>
            </div>

            <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Orphaned Applications</div>
                <div class="text-lg font-bold">{{ garbageOverview.orphan_apps_count }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ garbageOverview.reclaimable_items_count }} reclaimable path(s)</div>
              </div>
              <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Reclaimable Space</div>
                <div class="text-lg font-bold text-amber-600">{{ fmtBytes(garbageOverview.reclaimable_bytes) }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Shared folders (@shares/@homes) protected</div>
              </div>
              <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Monitored Apps in Ledger</div>
                <div class="text-lg font-bold text-emerald-600">{{ garbageOverview.tracked_apps_count }}</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Persistent footprint tracking active</div>
              </div>
            </div>

            <div
              v-if="garbageOverview.groups.length === 0"
              class="rounded-xl border border-emerald-500/30 bg-emerald-500/10 p-6 text-center text-xs text-emerald-700 dark:text-emerald-300"
            >
              No orphaned application directories or leftover snapshots detected across mounted volumes.
            </div>

            <div v-else class="space-y-3">
              <div
                v-for="grp in garbageOverview.groups"
                :key="grp.app_id"
                class="rounded-xl border overflow-hidden"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
              >
                <div class="flex flex-wrap items-center justify-between gap-2 px-4 py-3 border-b" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                  <div class="flex flex-wrap items-center gap-2 min-w-0">
                    <strong class="text-xs">{{ grp.app_name }}</strong>
                    <span class="rounded px-1.5 py-0.5 text-[10px] font-mono bg-slate-500/15">{{ grp.app_id }}</span>
                    <span v-if="grp.last_version" class="rounded px-1.5 py-0.5 text-[10px] bg-slate-500/15">v{{ grp.last_version }}</span>
                    <span
                      class="rounded-full px-2 py-0.5 text-[10px] font-semibold"
                      :class="grp.app_installed ? 'bg-sky-500/15 text-sky-600' : 'bg-amber-500/15 text-amber-600'"
                    >
                      {{ grp.app_installed ? 'Installed — Stale Data' : 'Uninstalled' }}
                    </span>
                  </div>
                  <div class="flex items-center gap-2 text-xs">
                    <span v-if="grp.reclaimable_count > 0" class="font-mono font-semibold text-amber-600">{{ fmtBytes(grp.reclaimable_bytes) }}</span>
                    <button
                      v-if="grp.reclaimable_count > 0"
                      type="button"
                      :disabled="isBusy('clean-garbage')"
                      class="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-rose-700 disabled:opacity-45 cursor-pointer"
                      @click="garbageConfirmModal = { title: `Clean ${grp.app_name}`, label: `all ${grp.reclaimable_count} orphaned path(s) for ${grp.app_name} (${fmtBytes(grp.reclaimable_bytes)})`, appIds: [grp.app_id] }"
                    >
                      <Trash2 class="h-3 w-3" /> Clean App Data
                    </button>
                  </div>
                </div>

                <div class="divide-y" style="border-color: var(--puq-border);">
                  <div v-for="item in grp.items" :key="item.id" class="px-4 py-2.5 flex flex-wrap items-center justify-between gap-3 text-xs">
                    <div class="min-w-0 space-y-0.5">
                      <div class="flex flex-wrap items-center gap-2">
                        <span class="font-medium">{{ item.label }}</span>
                        <span class="rounded px-1.5 py-0.5 text-[10px] bg-slate-500/15">{{ item.kind }}</span>
                        <span v-if="item.subvolume_count > 0" class="rounded px-1.5 py-0.5 text-[10px] bg-[#0077e6]/15 text-[#0077e6]">{{ item.subvolume_count }} Btrfs subvol(s)</span>
                        <span v-if="!item.deletable" class="rounded px-1.5 py-0.5 text-[10px] bg-emerald-500/15 text-emerald-600">Protected Reference</span>
                      </div>
                      <div class="text-[11px] font-mono truncate" style="color: var(--puq-text-muted);" :title="item.host_path">
                        {{ item.host_path }}
                        <span v-if="item.volume_name || item.volume_id" class="font-sans"> · {{ item.volume_name || item.volume_id }}</span>
                      </div>
                      <div v-if="item.protected_note" class="text-[11px] text-emerald-600">{{ item.protected_note }}</div>
                    </div>
                    <div class="flex items-center gap-2 shrink-0">
                      <span v-if="item.deletable" class="font-mono font-semibold">{{ fmtBytes(item.size_bytes) }}</span>
                      <button
                        v-if="item.deletable"
                        type="button"
                        :disabled="isBusy('clean-garbage')"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] text-rose-500 hover:bg-rose-500/10 cursor-pointer disabled:opacity-45"
                        style="border-color: var(--puq-border-strong);"
                        @click="garbageConfirmModal = { title: 'Delete Orphaned Path', label: `${item.host_path} (${fmtBytes(item.size_bytes)})`, itemIds: [item.id] }"
                      >
                        <Trash2 class="h-3 w-3" /> Delete
                      </button>
                      <button
                        v-else
                        type="button"
                        :disabled="isBusy('dismiss-garbage')"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] hover:bg-black/5 cursor-pointer disabled:opacity-45"
                        style="border-color: var(--puq-border-strong);"
                        @click="dismissGarbageRefs([item.id], [])"
                      >
                        Dismiss Notice
                      </button>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>

          <div v-if="garbageConfirmModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4" @click.self="garbageConfirmModal = null">
            <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
              <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
                <h3 class="text-sm font-semibold">{{ garbageConfirmModal.title }}</h3>
                <button type="button" class="text-white/80 hover:text-white cursor-pointer" @click="garbageConfirmModal = null"><X class="h-4 w-4" /></button>
              </header>
              <div class="p-5 space-y-4 text-xs">
                <p style="color: var(--puq-text-muted);">
                  Permanently delete <strong>{{ garbageConfirmModal.label }}</strong> (including any nested read-only Btrfs subvolumes)? This cannot be undone.
                </p>
                <div class="flex justify-end gap-2">
                  <button type="button" class="rounded-lg border px-3 py-1.5 font-semibold cursor-pointer" style="border-color: var(--puq-border-strong);" @click="garbageConfirmModal = null">Cancel</button>
                  <button type="button" class="rounded-lg bg-rose-600 px-4 py-1.5 font-semibold text-white hover:bg-rose-700 cursor-pointer" @click="confirmCleanGarbage">Delete Permanently</button>
                </div>
              </div>
            </div>
          </div>
        </template>

        <!-- ALL PACKAGES / BETA / COMMUNITY VIEWS (ref-190, ref-191) -->
        <template v-else>
          <div class="flex flex-wrap items-center gap-2.5">
            <select
              v-model="selectedCategory"
              class="h-7 rounded border bg-transparent px-2.5 text-xs"
              style="border-color: var(--puq-border-strong);"
            >
              <option value="all">All Packages</option>
              <option v-for="cat in availableCategories" :key="cat" :value="cat">{{ cat }}</option>
            </select>
            <select
              v-model="sortBy"
              class="h-7 rounded border bg-transparent px-2.5 text-xs"
              style="border-color: var(--puq-border-strong);"
            >
              <option value="name">Sort by name</option>
              <option value="category">Sort by category</option>
            </select>
          </div>

          <section class="space-y-2.5">
            <h3 class="text-xs font-medium" style="color: var(--puq-text-muted);">
              {{ activeTab === 'community' ? 'Community Repositories' : activeTab === 'beta' ? 'Beta Packages' : 'All Packages' }}
            </h3>
            <div
              v-if="filteredCatalog.length === 0"
              class="rounded-xl border p-8 text-center text-xs"
              style="border-color: var(--puq-border); color: var(--puq-text-muted);"
            >
              No packages found in this catalog. Use <strong>Manual Install</strong> to install a <code>.puqapp</code> package.
            </div>
            <div v-else class="grid border-t border-l rounded-xl overflow-hidden" style="grid-template-columns: repeat(auto-fill, minmax(235px, 1fr)); border-color: var(--puq-border);">
              <div
                v-for="pkg in filteredCatalog"
                :key="pkg.id"
                class="flex items-start gap-3.5 border-r border-b p-4 hover:bg-[#0077e6]/[0.04] transition cursor-pointer"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                @click="navigateTo(activeTab, pkg.id)"
              >
                <div class="flex h-12 w-12 shrink-0 items-center justify-center rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
                  <img v-if="pkg.has_icon" :src="pkg.icon_url" :alt="pkg.name" class="h-10 w-10 object-contain" />
                  <Package v-else class="h-6 w-6 text-[#0077e6]" />
                </div>
                <div class="min-w-0 flex-1 space-y-1.5">
                  <div class="font-semibold text-xs leading-snug line-clamp-2 break-words">{{ pkg.name }}</div>
                  <div class="flex flex-wrap items-center gap-1.5 text-[11px]" style="color: var(--puq-text-muted);">
                    <span class="truncate">{{ pkg.category }}</span>
                    <span
                      class="inline-flex items-center rounded-full border px-1.5 py-0.5 text-[10px] font-medium leading-none shrink-0"
                      :class="getRepoBadge(pkg.source_type, pkg.source).classes"
                      :title="getRepoBadge(pkg.source_type, pkg.source).fullName"
                    >
                      {{ getRepoBadge(pkg.source_type, pkg.source).label }}
                    </span>
                    <span
                      v-if="pkg.license?.proprietary"
                      class="inline-flex items-center rounded-full border border-amber-500/40 bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium leading-none text-amber-600 dark:text-amber-300 shrink-0"
                    >
                      EULA
                    </span>
                  </div>
                  <div>
                    <template v-if="activeAppOp(pkg.id)">
                      <div class="space-y-1">
                        <div class="flex items-center justify-between gap-2 text-[10px] font-medium" :class="appOpTextClass(activeAppOp(pkg.id)!)">
                          <span class="inline-flex items-center gap-1 truncate">
                            <PuqLoader variant="spinner" class="h-3 w-3 shrink-0" />
                            <span class="truncate">{{ appOpStatusLabel(activeAppOp(pkg.id)!) }}</span>
                          </span>
                          <span class="font-mono shrink-0">{{ activeAppOp(pkg.id)!.percent }}%</span>
                        </div>
                        <div class="text-[10px] truncate" style="color: var(--puq-text-muted);">{{ activeAppOp(pkg.id)!.message }}</div>
                        <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                          <div class="h-full transition-all duration-300" :class="appOpBarClass(activeAppOp(pkg.id)!)" :style="{ width: `${Math.max(8, activeAppOp(pkg.id)!.percent)}%` }" />
                        </div>
                        <button
                          v-if="activeAppOp(pkg.id)!.can_cancel && isAdmin"
                          type="button"
                          :disabled="cancellingAppIds.includes(pkg.id)"
                          class="rounded-full border px-2.5 py-0.5 text-[11px] hover:bg-black/5 disabled:opacity-50 cursor-pointer"
                          style="border-color: var(--puq-border-strong);"
                          @click.stop="cancelAppOperation(pkg.id)"
                        >
                          Cancel
                        </button>
                      </div>
                    </template>
                    <template v-else-if="pkg.installed">
                      <button
                        v-if="pkg.update_available && isAdmin"
                        type="button"
                        :disabled="updatingAppIds.includes(pkg.id)"
                        class="rounded-full bg-emerald-600 px-3.5 py-0.5 text-[11px] font-semibold text-white hover:bg-emerald-700 disabled:opacity-55 cursor-pointer"
                        @click.stop="updateSingleApp(pkg)"
                      >
                        {{ updatingAppIds.includes(pkg.id) ? 'Updating...' : 'Update' }}
                      </button>
                      <button
                        v-else-if="installedApps.find((a) => a.id === pkg.id)?.status === 'running' && primaryWindow(installedApps.find((a) => a.id === pkg.id)!)"
                        type="button"
                        class="rounded-full border px-3.5 py-0.5 text-[11px] font-medium text-[#0077e6] hover:bg-[#0077e6]/10 cursor-pointer"
                        style="border-color: var(--puq-border-strong);"
                        @click.stop="openAppWindow(installedApps.find((a) => a.id === pkg.id)!, primaryWindow(installedApps.find((a) => a.id === pkg.id)!)!)"
                      >
                        Open
                      </button>
                      <span
                        v-else
                        class="inline-block rounded-full border px-3.5 py-0.5 text-[11px]"
                        style="border-color: var(--puq-border); color: var(--puq-text-muted);"
                      >
                        Installed
                      </span>
                    </template>
                    <template v-else-if="isAdmin">
                      <div v-if="installingAppId === pkg.id || opProgressByApp[pkg.id]?.state === 'running'" class="space-y-1">
                        <div class="flex items-center justify-between gap-2 text-[10px] font-medium text-[#0077e6]">
                          <span class="truncate">
                            {{ opProgressByApp[pkg.id]?.message || ((opProgressByApp[pkg.id]?.percent ?? 0) >= 80 ? 'Installing...' : `Downloading ${opProgressByApp[pkg.id]?.percent ?? 5}%`) }}
                          </span>
                          <span class="font-mono shrink-0">{{ opProgressByApp[pkg.id]?.percent ?? 5 }}%</span>
                        </div>
                        <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                          <div class="h-full bg-[#0077e6] transition-all duration-300" :style="{ width: `${Math.max(8, opProgressByApp[pkg.id]?.percent ?? 5)}%` }" />
                        </div>
                        <button
                          type="button"
                          :disabled="cancellingAppIds.includes(pkg.id)"
                          class="rounded-full border px-2.5 py-0.5 text-[11px] hover:bg-black/5 disabled:opacity-50 cursor-pointer"
                          style="border-color: var(--puq-border-strong);"
                          @click.stop="cancelAppOperation(pkg.id)"
                        >
                          Cancel
                        </button>
                      </div>
                      <button
                        v-else
                        type="button"
                        class="rounded-full border px-3.5 py-0.5 text-[11px] font-medium hover:bg-black/5 cursor-pointer"
                        style="border-color: var(--puq-border-strong);"
                        @click.stop="openCatalogInstallWizard(pkg)"
                      >
                        Install
                      </button>
                    </template>
                  </div>
                </div>
              </div>
            </div>
          </section>
        </template>
      </main>
    </div>

    <!-- MANUAL INSTALL / CONFIRM SETTINGS WIZARD (ref-192, ref-199, ref-200) -->
    <div
      v-if="wizardOpen"
      class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 sm:p-6"
      @click.self="wizardStep !== 'installing' && (wizardOpen = false)"
    >
      <div class="relative flex w-full max-w-lg max-h-[85vh] flex-col rounded-xl border shadow-2xl overflow-hidden text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <!-- Blue Wizard Header -->
        <div class="shrink-0 bg-[#0077e6] px-5 py-3.5 text-white">
          <div class="flex items-center justify-between text-[11px] opacity-90 mb-1.5">
            <span>{{ wizardSourceKind === 'manual' ? 'Manual Install' : `${wizardManifest?.name || 'Application'} - Install` }}</span>
            <button type="button" class="rounded p-0.5 hover:bg-white/20 cursor-pointer" :disabled="wizardStep === 'installing'" @click="wizardOpen = false">
              <X class="h-4 w-4" />
            </button>
          </div>
          <h3 class="text-base font-semibold">
            {{ wizardStep === 'upload' ? 'Upload a package' : wizardStep === 'installing' ? 'Installing package...' : 'Confirm settings' }}
          </h3>
        </div>

        <!-- Step 1: Upload a package (ref-192) -->
        <div v-if="wizardStep === 'upload'" class="flex flex-1 min-h-0 flex-col">
          <div class="flex-1 min-h-0 overflow-y-auto p-6 space-y-5">
            <InlineErrorAlert :message="wizardError" />
            <div class="space-y-3">
              <div>Please select a file.</div>
              <div class="flex items-center gap-3">
                <span class="w-14 shrink-0" style="color: var(--puq-text-muted);">File:</span>
                <input
                  :value="wizardFile?.name || ''"
                  type="text"
                  readonly
                  placeholder="Choose a .puqapp package..."
                  class="flex-1 rounded border bg-transparent px-2.5 py-1.5 text-xs"
                  style="border-color: var(--puq-border-strong);"
                />
                <input
                  ref="wizardFileInput"
                  type="file"
                  accept=".puqapp,.tar.gz,.tgz"
                  class="hidden"
                  @change="(e) => wizardFile = (e.target as HTMLInputElement).files?.[0] || null"
                />
                <button
                  type="button"
                  class="rounded border px-3 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
                  style="border-color: var(--puq-border-strong);"
                  @click="wizardFileInput?.click()"
                >
                  Browse
                </button>
              </div>
            </div>
          </div>
          <div class="shrink-0 flex justify-end gap-2 border-t px-6 py-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
            <button type="button" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer" style="border-color: var(--puq-border-strong);" @click="wizardOpen = false">Cancel</button>
            <button
              type="button"
              :disabled="!wizardFile || busy"
              class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white disabled:opacity-45 cursor-pointer"
              @click="inspectUploadedPackage"
            >
              <PuqLoader v-if="busy" variant="spinner" class="h-3.5 w-3.5" />
              <span>{{ busy ? 'Inspecting...' : 'Next' }}</span>
            </button>
          </div>
        </div>

        <!-- Step 3: Live Installation Progress -->
        <div v-else-if="wizardStep === 'installing'" class="flex flex-1 min-h-0 flex-col">
          <div class="flex-1 min-h-0 overflow-y-auto p-6 space-y-4">
            <div class="flex items-center justify-between gap-3">
              <div class="flex items-center gap-3 min-w-0">
                <PuqLoader variant="wave" class="h-8 w-8" />
                <div class="min-w-0">
                  <div class="font-semibold text-sm truncate">{{ wizardManifest?.name }}</div>
                  <div class="text-[11px]" style="color: var(--puq-text-muted);">
                    Version {{ wizardManifest?.version }} &middot; {{ wizardManifest?.developer }}
                  </div>
                </div>
              </div>
              <span class="shrink-0 rounded-full bg-[#0077e6]/12 px-2.5 py-0.5 text-[11px] font-semibold text-[#0077e6]">
                {{ activeInstallProgress?.percent ?? 5 }}%
              </span>
            </div>

            <div class="space-y-1.5">
              <div class="h-2.5 w-full overflow-hidden rounded-full bg-black/10 dark:bg-white/10">
                <div
                  class="h-full rounded-full bg-[#0077e6] transition-all duration-300"
                  :style="{ width: `${Math.max(4, activeInstallProgress?.percent ?? 5)}%` }"
                />
              </div>
              <div class="flex items-center justify-between gap-2 text-[11px]" style="color: var(--puq-text-muted);">
                <span class="truncate">{{ activeInstallProgress?.message || 'Preparing installation...' }}</span>
                <span class="shrink-0 font-mono">
                  Step {{ activeInstallProgress?.step_index ?? 1 }}/{{ activeInstallProgress?.step_total ?? 6 }}
                </span>
              </div>
              <div
                v-if="activeInstallProgress?.total_bytes && activeInstallProgress.total_bytes > 0"
                class="flex items-center justify-between text-[11px] font-mono text-[#0077e6]"
              >
                <span class="truncate">{{ activeInstallProgress.current_image || 'Image data' }}</span>
                <span class="shrink-0">
                  {{ formatProgressBytes(activeInstallProgress.downloaded_bytes) }} / {{ formatProgressBytes(activeInstallProgress.total_bytes) }}
                </span>
              </div>
            </div>

            <div class="rounded-lg border p-3 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
              <div
                v-for="st in installStages"
                :key="st.key"
                class="flex items-center gap-2 text-[11px]"
                :style="{
                  color:
                    (activeInstallProgress?.step_index ?? 1) >= st.step
                      ? 'var(--puq-text)'
                      : 'var(--puq-text-muted)',
                }"
              >
                <CheckCircle2
                  v-if="(activeInstallProgress?.step_index ?? 1) > st.step || activeInstallProgress?.state === 'completed'"
                  class="h-3.5 w-3.5 shrink-0 text-emerald-500"
                />
                <PuqLoader
                  v-else-if="(activeInstallProgress?.step_index ?? 1) === st.step"
                  variant="spinner"
                  class="h-4 w-4"
                />
                <span v-else class="inline-block h-3.5 w-3.5 shrink-0 rounded-full border" style="border-color: var(--puq-border-strong);" />
                <span :class="(activeInstallProgress?.step_index ?? 1) === st.step ? 'font-semibold' : ''">{{ st.label }}</span>
              </div>
            </div>

            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              Docker image download and container startup may take a few moments. Please keep this window open until installation finishes.
            </div>
          </div>

          <div class="shrink-0 flex justify-end border-t px-6 py-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
            <button
              type="button"
              :disabled="!installingAppId || cancellingAppIds.includes(installingAppId)"
              class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 disabled:opacity-50 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="installingAppId && cancelAppOperation(installingAppId)"
            >
              {{ installingAppId && cancellingAppIds.includes(installingAppId) ? 'Cancelling...' : 'Cancel' }}
            </button>
          </div>
        </div>

        <!-- Step 2: Confirm settings (ref-199, ref-200) -->
        <div v-else class="flex flex-1 min-h-0 flex-col">
          <div class="flex-1 min-h-0 overflow-y-auto p-5 space-y-4">

          <InlineErrorAlert :message="wizardError" />
          <div
            v-if="wizardNotice"
            class="rounded-lg border border-sky-500/35 bg-sky-500/10 px-3 py-2 text-xs text-sky-600 dark:text-sky-300"
          >
            {{ wizardNotice }}
          </div>
          <div>The wizard will apply the following settings and start to install the package.</div>

          <div class="rounded border overflow-hidden" style="border-color: var(--puq-border);">
            <table class="w-full text-left text-xs">
              <thead class="border-b" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel); color: var(--puq-text-muted);">
                <tr>
                  <th class="px-3 py-2 font-medium w-40">Item</th>
                  <th class="px-3 py-2 font-medium">Value</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">Package name</td>
                  <td class="px-3 py-2 font-medium">{{ wizardManifest?.name }}</td>
                </tr>
                <tr>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">Newest online version</td>
                  <td class="px-3 py-2">{{ wizardManifest?.version }}</td>
                </tr>
                <tr>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">Developer</td>
                  <td class="px-3 py-2">{{ wizardManifest?.developer }}</td>
                </tr>
                <tr>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">Repository</td>
                  <td class="px-3 py-2">
                    <span
                      class="inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium"
                      :class="getRepoBadge(wizardSourceType, wizardSourceName).classes"
                    >
                      {{ getRepoBadge(wizardSourceType, wizardSourceName).fullName }}
                    </span>
                  </td>
                </tr>
                <tr v-for="slot in wizardManifest?.storage_slots || []" :key="slot.id">
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">{{ slot.label }}</td>
                  <td class="px-3 py-2">
                    <select v-model="wizardSlotVolumes[slot.id]" class="w-full rounded border bg-transparent px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);">
                      <option v-for="v in volumes" :key="v.volume_id" :value="v.volume_id">{{ v.name }} ({{ v.pool_name }})</option>
                    </select>
                  </td>
                </tr>
                <tr v-for="p in wizardManifest?.ports || []" :key="p.id">
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">Port: {{ p.id }} ({{ p.protocol.toUpperCase() }})</td>
                  <td class="px-3 py-2 flex items-center gap-2">
                    <input
                      v-model.number="wizardPorts[p.id]"
                      type="number"
                      min="1"
                      max="65535"
                      :disabled="!p.configurable"
                      class="w-24 rounded border bg-transparent px-2 py-1 text-xs disabled:opacity-50"
                      style="border-color: var(--puq-border-strong);"
                    />
                    <span class="text-[11px]" style="color: var(--puq-text-muted);">&rarr; container :{{ p.container_port }}</span>
                  </td>
                </tr>
                <tr v-for="w in (wizardManifest?.windows || []).filter((x) => (x.open_mode || 'both') === 'both')" :key="w.id">
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">Open mode ({{ w.title }})</td>
                  <td class="px-3 py-2">
                    <select v-model="wizardWindowModes[w.id]" class="w-full rounded border bg-transparent px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);">
                      <option value="window">Desktop Window</option>
                      <option value="new_tab">New Browser Tab</option>
                    </select>
                  </td>
                </tr>
                <tr v-if="availableGPUs.length > 0">
                  <td class="px-3 py-2 align-top" style="color: var(--puq-text-muted);">GPU Acceleration (Shared CDI)</td>
                  <td class="px-3 py-2 space-y-1.5">
                    <label
                      v-for="g in availableGPUs"
                      :key="g.cdi_device"
                      class="flex items-center gap-2 cursor-pointer text-xs"
                    >
                      <input
                        type="checkbox"
                        class="accent-[#0077e6]"
                        :checked="wizardGPUs.includes(g.cdi_device)"
                        @change="wizardGPUs = toggleStringItem(wizardGPUs, g.cdi_device)"
                      />
                      <span>{{ g.label }} <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">({{ g.cdi_device }})</span></span>
                    </label>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">
                      Non-exclusive: multiple apps and Docker containers can share the same GPU simultaneously.
                    </div>
                  </td>
                </tr>
                <tr v-for="cf in wizardManifest?.config_schema || []" :key="cf.key">
                  <td class="px-3 py-2 align-top" style="color: var(--puq-text-muted);">
                    <div>{{ cf.label || cf.key }}<span v-if="cf.required" class="text-rose-500"> *</span></div>
                    <div v-if="cf.description" class="text-[10px] opacity-80 mt-0.5">{{ cf.description }}</div>
                  </td>
                  <td class="px-3 py-2">
                    <label v-if="cf.type === 'boolean'" class="flex items-center gap-2 cursor-pointer">
                      <input v-model="wizardConfigValues[cf.key]" type="checkbox" class="accent-[#0077e6]" />
                      <span>Enabled</span>
                    </label>
                    <select
                      v-else-if="cf.type === 'select'"
                      v-model="wizardConfigValues[cf.key]"
                      class="w-full rounded border bg-transparent px-2 py-1 text-xs"
                      style="border-color: var(--puq-border-strong);"
                    >
                      <option v-for="opt in cf.options || []" :key="opt" :value="opt">{{ opt }}</option>
                    </select>
                    <input
                      v-else-if="cf.type === 'number'"
                      v-model.number="wizardConfigValues[cf.key]"
                      type="number"
                      class="w-full rounded border bg-transparent px-2 py-1 text-xs"
                      style="border-color: var(--puq-border-strong);"
                    />
                    <input
                      v-else
                      v-model="wizardConfigValues[cf.key]"
                      :type="cf.type === 'password' ? 'password' : 'text'"
                      class="w-full rounded border bg-transparent px-2 py-1 text-xs"
                      style="border-color: var(--puq-border-strong);"
                    />
                  </td>
                </tr>
                <tr>
                  <td class="px-3 py-2 align-top" style="color: var(--puq-text-muted);">Description</td>
                  <td class="px-3 py-2 leading-relaxed">{{ wizardManifest?.description }}</td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="wizardManifest?.license?.proprietary" class="space-y-2 rounded-lg border p-3" style="border-color: var(--puq-border);">
            <div class="font-semibold">End-User License Agreement</div>
            <div v-if="wizardEulaText" class="max-h-24 overflow-y-auto whitespace-pre-wrap text-[11px]" style="color: var(--puq-text-muted);">{{ wizardEulaText }}</div>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="wizardEulaAccepted" type="checkbox" class="accent-[#0077e6]" />
              <span>I accept the license agreement</span>
            </label>
          </div>

          <div v-if="wizardManifest?.docker_access === 'raw'" class="space-y-2 rounded-lg border border-rose-500/40 bg-rose-500/10 p-3">
            <div class="flex items-center gap-1.5 font-semibold text-rose-500">
              <ShieldAlert class="h-4 w-4 shrink-0" />
              <span>Raw docker.sock access requested (full host container privileges)</span>
            </div>
            <input
              v-model="wizardConfirmPassword"
              type="password"
              placeholder="Confirm administrator password"
              class="w-full rounded border bg-transparent px-2.5 py-1.5 text-xs"
              style="border-color: var(--puq-border-strong);"
            />
          </div>
          </div>

          <div class="shrink-0 flex flex-wrap items-center justify-between gap-3 border-t px-5 py-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="wizardRunAfter" type="checkbox" class="accent-[#0077e6]" />
              <span>Run after installation</span>
            </label>
            <div class="flex items-center gap-2">
              <button type="button" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer" style="border-color: var(--puq-border-strong);" @click="wizardOpen = false">Cancel</button>
              <button type="button" class="rounded-full bg-[#0077e6] px-6 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="submitInstallWizard">Done</button>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- SETTINGS MODAL (3 Tabs: ref-192b, ref-193, ref-194) -->
    <div v-if="showSettingsModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="flex max-h-[85vh] w-full max-w-2xl flex-col rounded-xl border shadow-2xl overflow-hidden text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="shrink-0 flex items-center justify-between px-5 pt-4 pb-2">
          <h3 class="text-sm font-semibold">Settings</h3>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="showSettingsModal = false">
            <X class="h-4 w-4" />
          </button>
        </div>

        <!-- Tabs -->
        <div class="shrink-0 flex items-center gap-5 border-b px-5" style="border-color: var(--puq-border);">
          <button
            type="button"
            class="pb-2 text-xs font-medium border-b-2 transition cursor-pointer"
            :class="settingsTab === 'general' ? 'border-[#0077e6] text-[#0077e6]' : 'border-transparent hover:text-[#0077e6]'"
            @click="settingsTab = 'general'"
          >
            General
          </button>
          <button
            type="button"
            class="pb-2 text-xs font-medium border-b-2 transition cursor-pointer"
            :class="settingsTab === 'auto-update' ? 'border-[#0077e6] text-[#0077e6]' : 'border-transparent hover:text-[#0077e6]'"
            @click="settingsTab = 'auto-update'"
          >
            Auto-update
          </button>
          <button
            type="button"
            class="pb-2 text-xs font-medium border-b-2 transition cursor-pointer"
            :class="settingsTab === 'sources' ? 'border-[#0077e6] text-[#0077e6]' : 'border-transparent hover:text-[#0077e6]'"
            @click="settingsTab = 'sources'"
          >
            Package Sources
          </button>
          <button
            type="button"
            class="pb-2 text-xs font-medium border-b-2 transition cursor-pointer"
            :class="settingsTab === 'licenses' ? 'border-[#0077e6] text-[#0077e6]' : 'border-transparent hover:text-[#0077e6]'"
            @click="settingsTab = 'licenses'; loadAcceptedLicenses()"
          >
            Licenses
          </button>
        </div>

        <div class="flex-1 min-h-0 overflow-y-auto p-5 space-y-5">
          <InlineErrorAlert :message="settingsError" />

          <!-- Tab 1: General (ref-192b) -->
          <template v-if="settingsTab === 'general'">
            <div class="space-y-2.5">
              <div class="font-semibold text-[#0077e6]">Notification</div>
              <div style="color: var(--puq-text-muted);">An email or desktop notification will be sent or displayed when updates are available.</div>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.notify_email" type="checkbox" class="accent-[#0077e6]" />
                <span>Enable email notification</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.notify_desktop" type="checkbox" class="accent-[#0077e6]" />
                <span>Enable desktop notification</span>
              </label>
            </div>

            <div class="space-y-2">
              <div class="font-semibold text-[#0077e6]">Default Volume</div>
              <div class="flex flex-wrap items-center gap-2">
                <select v-model="draftSettings.default_apps_volume_id" class="flex-1 min-w-[200px] rounded border bg-transparent px-2.5 py-1.5 text-xs" style="border-color: var(--puq-border-strong);">
                  <option value="">System Default (Storage Locations)</option>
                  <option v-for="v in volumes" :key="v.volume_id" :value="v.volume_id">{{ v.name }} ({{ v.pool_name }})</option>
                </select>
                <button
                  type="button"
                  class="inline-flex items-center gap-1 text-xs text-[#0077e6] hover:underline cursor-pointer"
                  @click="showSettingsModal = false; emit('open-system-app', 'control-panel', 'storage-locations')"
                >
                  <ExternalLink class="h-3 w-3" />
                  Storage Locations
                </button>
              </div>
            </div>

            <div class="space-y-2">
              <div class="font-semibold text-[#0077e6]">Beta Packages</div>
              <div style="color: var(--puq-text-muted);">Beta versions allow you to try out brand new features of PUQ-NAS packages before their official release.</div>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.show_beta_packages" type="checkbox" class="accent-[#0077e6]" />
                <span>Yes, I want to see beta versions!</span>
              </label>
              <div class="text-[11px]" style="color: var(--puq-text-muted);">
                <span class="text-[#0077e6] font-medium">Note:</span> This option does not uninstall or hide the installed Beta packages.
              </div>
            </div>

            <div class="space-y-2 border-t pt-3" style="border-color: var(--puq-border);">
              <div class="font-semibold text-[#0077e6]">Developer Options</div>
              <div style="color: var(--puq-text-muted);">
                Exposes reference example applications and internal development builds from the PUQ Software Dev repository. Hidden by default on production appliances.
              </div>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.developer_mode" type="checkbox" class="accent-[#0077e6]" />
                <span>Enable PUQ Software Developer Repository</span>
              </label>
            </div>
          </template>

          <!-- Tab 2: Auto-update (ref-193) -->
          <template v-else-if="settingsTab === 'auto-update'">
            <label class="flex items-center gap-2 cursor-pointer font-medium">
              <input v-model="draftSettings.auto_update_enabled" type="checkbox" class="accent-[#0077e6]" />
              <span>Update packages automatically</span>
            </label>
            <div class="pl-5 space-y-2" :class="{ 'opacity-45 pointer-events-none': !draftSettings.auto_update_enabled }">
              <div style="color: var(--puq-text-muted);">All or specified packages will be updated according to the policy you select below.</div>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.auto_update_policy" type="radio" value="important" class="accent-[#0077e6]" />
                <span>Auto-update to important versions of all packages (Recommended)</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.auto_update_policy" type="radio" value="all" class="accent-[#0077e6]" />
                <span>Auto-update all packages</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draftSettings.auto_update_policy" type="radio" value="selected" class="accent-[#0077e6]" />
                <span>Only packages below</span>
              </label>

              <div class="rounded border overflow-hidden mt-2" :class="{ 'opacity-50 pointer-events-none': draftSettings.auto_update_policy !== 'selected' }" style="border-color: var(--puq-border);">
                <table class="w-full text-left text-xs">
                  <thead class="border-b" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel); color: var(--puq-text-muted);">
                    <tr>
                      <th class="px-3 py-1.5 font-medium">Name</th>
                      <th class="px-3 py-1.5 font-medium text-center">All Versions</th>
                      <th class="px-3 py-1.5 font-medium text-center">Important Versions</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y" style="border-color: var(--puq-border);">
                    <tr v-for="app in installedApps" :key="app.id">
                      <td class="px-3 py-1.5">{{ app.name }}</td>
                      <td class="px-3 py-1.5 text-center">
                        <input
                          type="checkbox"
                          :checked="draftSettings.package_auto_update[app.id] === 'all'"
                          class="accent-[#0077e6]"
                          @change="setPackageAutoUpdate(app.id, 'all')"
                        />
                      </td>
                      <td class="px-3 py-1.5 text-center">
                        <input
                          type="checkbox"
                          :checked="draftSettings.package_auto_update[app.id] === 'important'"
                          class="accent-[#0077e6]"
                          @change="setPackageAutoUpdate(app.id, 'important')"
                        />
                      </td>
                    </tr>
                    <tr v-if="installedApps.length === 0">
                      <td colspan="3" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">No installed packages.</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
          </template>

          <!-- Tab 3: Package Sources (ref-194) -->
          <template v-else-if="settingsTab === 'sources'">
            <div class="space-y-4">
              <!-- Built-in System Repositories -->
              <div class="space-y-2">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <div class="font-semibold text-[#0077e6]">Built-in System Repositories</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">Protected &middot; Cannot be deleted</div>
                  </div>
                  <label class="flex items-center gap-2 rounded-lg border px-2.5 py-1 text-[11px] cursor-pointer hover:bg-black/5" style="border-color: var(--puq-border-strong);">
                    <input
                      type="checkbox"
                      :checked="draftSettings.developer_mode"
                      class="accent-[#0077e6]"
                      @change="toggleDraftDeveloperMode"
                    />
                    <span class="font-medium">Developer Mode</span>
                  </label>
                </div>

                <div class="space-y-2">
                  <div class="flex items-center justify-between gap-3 rounded-xl border px-3.5 py-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
                    <div class="min-w-0 flex-1 space-y-0.5">
                      <div class="flex items-center gap-2">
                        <Lock class="h-3.5 w-3.5 shrink-0 text-[#0077e6]" />
                        <span class="font-semibold">PUQ Software Official</span>
                        <span class="inline-flex items-center rounded-full border border-sky-500/35 bg-sky-500/12 px-2 py-0.5 text-[10px] font-medium text-[#0077e6]">
                          Official
                        </span>
                      </div>
                      <div class="truncate font-mono text-[11px]" style="color: var(--puq-text-muted);" title="https://raw.githubusercontent.com/puqcloud/puq-nas-apps/main/index.json">
                        https://raw.githubusercontent.com/puqcloud/puq-nas-apps/main/index.json
                      </div>
                    </div>
                    <span class="shrink-0 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2.5 py-0.5 text-[10px] font-semibold text-emerald-600 dark:text-emerald-400">
                      Active
                    </span>
                  </div>

                  <div
                    v-if="draftSettings.developer_mode || devRowRevealed"
                    class="flex items-center justify-between gap-3 rounded-xl border px-3.5 py-2.5 transition"
                    :class="{ 'opacity-60': !draftSettings.developer_mode }"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                  >
                    <div class="min-w-0 flex-1 space-y-0.5">
                      <div class="flex items-center gap-2">
                        <Lock class="h-3.5 w-3.5 shrink-0 text-amber-500" />
                        <span class="font-semibold">PUQ Software Dev</span>
                        <span class="inline-flex items-center rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                          Dev
                        </span>
                        <span
                          v-if="!draftSettings.developer_mode"
                          class="inline-flex items-center rounded-full border px-2 py-0.5 text-[10px]"
                          style="border-color: var(--puq-border); color: var(--puq-text-muted);"
                        >
                          Disabled
                        </span>
                      </div>
                      <div class="truncate font-mono text-[11px]" style="color: var(--puq-text-muted);" title="https://raw.githubusercontent.com/puqcloud/puq-nas-apps/dev/index.json">
                        https://raw.githubusercontent.com/puqcloud/puq-nas-apps/dev/index.json
                      </div>
                    </div>
                    <button
                      type="button"
                      title="Toggle Developer Repository"
                      class="inline-flex h-5 w-9 shrink-0 items-center rounded-full p-0.5 transition cursor-pointer"
                      :class="draftSettings.developer_mode ? 'bg-[#0077e6] justify-end' : 'bg-slate-400/50 justify-start'"
                      @click="toggleDraftDeveloperMode"
                    >
                      <span class="h-4 w-4 rounded-full bg-white shadow" />
                    </button>
                  </div>
                </div>
              </div>

              <!-- Custom Repositories -->
              <div class="space-y-2.5 border-t pt-3" style="border-color: var(--puq-border);">
                <div class="flex items-center justify-between gap-2">
                  <div>
                    <div class="font-semibold text-[#0077e6]">Custom Repositories</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">
                      Add third-party HTTPS <code>index.json</code> package repositories.
                    </div>
                  </div>
                  <button
                    type="button"
                    class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer shrink-0"
                    @click="openAddSource"
                  >
                    <Plus class="h-3.5 w-3.5" />
                    Add Repository
                  </button>
                </div>

                <div v-if="sourceEditor" class="rounded-xl border p-3.5 space-y-2.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-panel);">
                  <div class="font-semibold">{{ sourceEditor.mode === 'add' ? 'Add Custom Repository' : 'Edit Custom Repository' }}</div>
                  <div class="space-y-2">
                    <div>
                      <label class="block mb-1 text-[11px]" style="color: var(--puq-text-muted);">Repository Name</label>
                      <input
                        v-model="sourceEditor.name"
                        type="text"
                        placeholder="e.g. Community Apps"
                        class="w-full rounded-lg border bg-transparent px-3 py-1.5 text-xs"
                        style="border-color: var(--puq-border-strong);"
                      />
                    </div>
                    <div>
                      <label class="block mb-1 text-[11px]" style="color: var(--puq-text-muted);">Index URL (HTTPS)</label>
                      <input
                        v-model="sourceEditor.url"
                        type="url"
                        placeholder="https://example.com/puq-nas-apps/index.json"
                        class="w-full rounded-lg border bg-transparent px-3 py-1.5 text-xs font-mono"
                        style="border-color: var(--puq-border-strong);"
                      />
                    </div>
                  </div>
                  <div class="flex justify-end gap-2 pt-1">
                    <button type="button" class="rounded-lg border px-3 py-1 text-xs hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="sourceEditor = null">Cancel</button>
                    <button type="button" class="rounded-lg bg-[#0077e6] px-3.5 py-1 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="saveSourceEditor">Apply</button>
                  </div>
                </div>

                <div class="space-y-2">
                  <div
                    v-for="(src, idx) in draftSettings.package_sources"
                    :key="src.id"
                    class="flex items-center justify-between gap-3 rounded-xl border px-3.5 py-2.5"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
                  >
                    <div class="min-w-0 flex-1 space-y-0.5">
                      <div class="flex items-center gap-2">
                        <Globe class="h-3.5 w-3.5 shrink-0 text-indigo-500" />
                        <span class="font-semibold truncate">{{ src.name }}</span>
                        <span class="inline-flex items-center rounded-full border border-indigo-500/35 bg-indigo-500/12 px-2 py-0.5 text-[10px] font-medium text-indigo-600 dark:text-indigo-400">
                          Custom
                        </span>
                      </div>
                      <div class="truncate font-mono text-[11px]" style="color: var(--puq-text-muted);" :title="src.url">{{ src.url }}</div>
                    </div>
                    <div class="flex items-center gap-2 shrink-0">
                      <button
                        type="button"
                        :title="src.enabled !== false ? 'Enabled (click to disable)' : 'Disabled (click to enable)'"
                        class="inline-flex h-5 w-9 items-center rounded-full p-0.5 transition cursor-pointer"
                        :class="src.enabled !== false ? 'bg-[#0077e6] justify-end' : 'bg-slate-400/50 justify-start'"
                        @click="toggleSourceEnabled(idx)"
                      >
                        <span class="h-4 w-4 rounded-full bg-white shadow" />
                      </button>
                      <button
                        type="button"
                        title="Edit repository"
                        class="rounded-lg border p-1.5 hover:bg-black/5 cursor-pointer"
                        style="border-color: var(--puq-border-strong);"
                        @click="openEditSourceAt(idx)"
                      >
                        <Pencil class="h-3.5 w-3.5" />
                      </button>
                      <button
                        type="button"
                        title="Delete repository"
                        class="rounded-lg border p-1.5 text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                        style="border-color: var(--puq-border-strong);"
                        @click="deleteSourceAt(idx)"
                      >
                        <Trash2 class="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </div>

                  <div
                    v-if="draftSettings.package_sources.length === 0"
                    class="rounded-xl border border-dashed px-4 py-5 text-center text-xs"
                    style="border-color: var(--puq-border); color: var(--puq-text-muted);"
                  >
                    No custom third-party repositories configured.
                  </div>
                </div>
              </div>
            </div>
          </template>

          <!-- Tab 4: Accepted Licenses Audit Log (TASK-040 Stage 2) -->
          <template v-else-if="settingsTab === 'licenses'">
            <div class="space-y-3">
              <div class="flex items-center justify-between">
                <div>
                  <div class="font-semibold text-[#0077e6]">Accepted Licenses Audit Log</div>
                  <div class="text-[11px]" style="color: var(--puq-text-muted);">
                    Shared vault.luks audit trail of proprietary software and hardware driver EULA acceptances.
                  </div>
                </div>
                <button
                  type="button"
                  :disabled="licensesLoading"
                  class="inline-flex items-center gap-1.5 rounded border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer disabled:opacity-55"
                  style="border-color: var(--puq-border-strong);"
                  @click="loadAcceptedLicenses"
                >
                  <RefreshCw class="h-3 w-3" :class="{ 'animate-spin': licensesLoading }" />
                  <span>Refresh</span>
                </button>
              </div>
              <div class="max-h-64 overflow-auto rounded-lg border" style="border-color: var(--puq-border);">
                <table class="w-full text-left text-[11px]">
                  <thead class="border-b" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel); color: var(--puq-text-muted);">
                    <tr>
                      <th class="px-3 py-1.5 font-medium">Package</th>
                      <th class="px-3 py-1.5 font-medium">Version</th>
                      <th class="px-3 py-1.5 font-medium">License</th>
                      <th class="px-3 py-1.5 font-medium">Accepted By</th>
                      <th class="px-3 py-1.5 font-medium">Date</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y" style="border-color: var(--puq-border);">
                    <tr v-if="licensesLoading">
                      <td colspan="5" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">Loading license records...</td>
                    </tr>
                    <tr v-else-if="acceptedLicenses.length === 0">
                      <td colspan="5" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">No proprietary EULA acceptances recorded yet.</td>
                    </tr>
                    <tr v-for="lic in acceptedLicenses" v-else :key="lic.id">
                      <td class="px-3 py-1.5 font-medium">{{ lic.package_name || lic.package_id }}</td>
                      <td class="px-3 py-1.5 font-mono">{{ lic.version }}</td>
                      <td class="px-3 py-1.5">{{ lic.spdx_license }}</td>
                      <td class="px-3 py-1.5">{{ lic.username }}</td>
                      <td class="px-3 py-1.5 font-mono">{{ formatDateUS(lic.accepted_at) }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
          </template>
        </div>

        <div class="shrink-0 flex justify-end gap-2 border-t px-5 py-3" style="border-color: var(--puq-border);">
          <button type="button" :disabled="isBusy('save-settings')" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer disabled:opacity-50" style="border-color: var(--puq-border-strong);" @click="showSettingsModal = false">Cancel</button>
          <button type="button" :disabled="isBusy('save-settings')" class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer disabled:opacity-60" @click="saveSettingsDialog">
            <PuqLoader v-if="isBusy('save-settings')" variant="spinner" class="h-3.5 w-3.5" />
            <span>{{ isBusy('save-settings') ? 'Saving...' : 'OK' }}</span>
          </button>
        </div>
      </div>
    </div>

    <AppConfigModal
      :app="configModalApp"
      :draft="configDraft"
      :error="configError"
      :saving="busy"
      @close="configModalApp = null"
      @save="saveConfigModal"
    />

    <AppLightboxModal
      :url="screenshotPreviewUrl"
      @close="screenshotPreviewUrl = null"
    />

    <AppPortsModal
      :app="portsModalApp"
      :draft="portsDraft"
      :saving="busy"
      @close="portsModalApp = null"
      @save="savePortsModal"
    />

    <!-- GPU Passthrough Configuration Modal -->
    <div v-if="gpusModalApp" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="w-full max-w-lg max-h-[85vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <div class="text-sm font-semibold">GPU Acceleration — {{ gpusModalApp.name }}</div>
          <button type="button" class="cursor-pointer opacity-70 hover:opacity-100" @click="gpusModalApp = null">✕</button>
        </div>
        <p style="color: var(--puq-text-muted);">
          Select which host GPUs to expose to <strong>{{ gpusModalApp.name }}</strong> via Docker CDI.
          <strong>GPU sharing is enabled:</strong> the same GPU can be assigned to multiple PUQ Apps and Docker containers simultaneously, or you can assign different GPUs to different apps.
        </p>

        <div v-if="availableGPUs.length === 0" class="rounded-lg border p-3.5 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
          <div class="font-medium">No active Docker CDI GPU targets detected on this NAS.</div>
          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Open <strong>Control Panel &rarr; Drivers</strong> to download and activate an NVIDIA, Intel, AMD, or VirtIO GPU driver pack first.
          </p>
          <button
            type="button"
            class="rounded-lg bg-[#0077e6] px-3 py-1.5 text-[11px] font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="gpusModalApp = null; emit('open-system-app', 'control-panel', 'drivers')"
          >
            Open Driver Manager
          </button>
        </div>

        <div v-else class="space-y-2 max-h-64 overflow-y-auto">
          <label
            v-for="g in availableGPUs"
            :key="g.cdi_device"
            class="flex items-start gap-2.5 rounded-lg border p-3 cursor-pointer"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
          >
            <input
              type="checkbox"
              class="mt-0.5 accent-[#0077e6]"
              :checked="gpusDraft.includes(g.cdi_device)"
              @change="gpusDraft = toggleStringItem(gpusDraft, g.cdi_device)"
            />
            <div class="min-w-0 flex-1 space-y-0.5">
              <div class="font-semibold">{{ g.label }}</div>
              <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                {{ g.cdi_device }}
                <template v-if="g.device_nodes?.length"> · {{ g.device_nodes.join(', ') }}</template>
              </div>
              <div v-if="g.assigned_apps?.length" class="text-[11px] text-[#0077e6]">
                Currently shared by: {{ g.assigned_apps.join(', ') }}
              </div>
            </div>
          </label>
        </div>

        <div class="flex justify-end gap-2 pt-1">
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="gpusModalApp = null"
          >
            Cancel
          </button>
          <button
            v-if="availableGPUs.length > 0 || (gpusModalApp.assigned_gpus?.length || 0) > 0"
            type="button"
            :disabled="busy"
            class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer disabled:opacity-60"
            @click="saveGPUsModal"
          >
            <PuqLoader v-if="busy" variant="spinner" class="h-3.5 w-3.5" />
            <span>{{ busy ? 'Saving...' : 'Save & Apply' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Hardware & Seat Broker Modal (TASK-084) -->
    <div v-if="hardwareModalApp" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="w-full max-w-lg max-h-[85vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <div class="text-sm font-semibold">Hardware &amp; Seat Broker — {{ hardwareModalApp.name }}</div>
          <button type="button" class="cursor-pointer opacity-70 hover:opacity-100" @click="hardwareModalApp = null">✕</button>
        </div>
        <div v-if="hardwareLoading" class="py-6 text-center" style="color: var(--puq-text-muted);">
          Discovering host DRM connectors, input devices, USB &amp; audio sinks...
        </div>
        <div v-else class="space-y-3 max-h-[60vh] overflow-y-auto pr-1">
          <div>
            <label class="block text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">Display Mode</label>
            <select v-model="hardwareDraft.display_mode" class="w-full rounded-lg border px-2.5 py-1.5 text-xs" style="background-color: var(--puq-bg-surface); border-color: var(--puq-border-strong);">
              <option value="none">None (Headless)</option>
              <option value="wayland-seat">Wayland Seat (Shared / Isolated Seat)</option>
              <option value="exclusive-kms">Exclusive KMS / DRM Output</option>
            </select>
          </div>
          <div v-if="hardwareInventory?.displays?.length">
            <div class="text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">DRM Display Connectors</div>
            <div class="space-y-1">
              <label v-for="d in hardwareInventory.displays" :key="d.id" class="flex items-center justify-between rounded border px-2.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border);">
                <span class="flex items-center gap-2">
                  <input type="checkbox" :checked="hardwareDraft.connectors?.includes(d.id)" @change="hardwareDraft.connectors = toggleStringItem(hardwareDraft.connectors || [], d.id)" />
                  <span class="font-mono">{{ d.id }}</span>
                  <span class="text-[10px]" style="color: var(--puq-text-muted);">({{ d.status }})</span>
                </span>
                <span v-if="d.claimed_by" class="text-[10px] text-amber-500">claimed by {{ d.claimed_by }}</span>
              </label>
            </div>
          </div>
          <div v-if="hardwareInventory?.inputs?.length">
            <div class="text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">Input Devices</div>
            <div class="space-y-1">
              <label v-for="inp in hardwareInventory.inputs" :key="inp.id" class="flex items-center gap-2 rounded border px-2.5 py-1 cursor-pointer" style="border-color: var(--puq-border);">
                <input type="checkbox" :checked="hardwareDraft.input_ids?.includes(inp.id)" @change="hardwareDraft.input_ids = toggleStringItem(hardwareDraft.input_ids || [], inp.id)" />
                <span class="truncate font-mono">{{ inp.id }}</span>
                <span class="text-[10px]" style="color: var(--puq-text-muted);">[{{ inp.kind }}]</span>
              </label>
            </div>
          </div>
          <div v-if="hardwareInventory?.usb?.length">
            <div class="text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">USB Devices</div>
            <div class="space-y-1">
              <label v-for="u in hardwareInventory.usb" :key="u" class="flex items-center gap-2 rounded border px-2.5 py-1 cursor-pointer" style="border-color: var(--puq-border);">
                <input type="checkbox" :checked="hardwareDraft.usb_keys?.includes(u)" @change="hardwareDraft.usb_keys = toggleStringItem(hardwareDraft.usb_keys || [], u)" />
                <span class="truncate font-mono">{{ u }}</span>
              </label>
            </div>
          </div>
          <div v-if="hardwareInventory?.audio?.length">
            <div class="text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">Audio Sinks</div>
            <div class="space-y-1">
              <label v-for="a in hardwareInventory.audio" :key="a" class="flex items-center gap-2 rounded border px-2.5 py-1 cursor-pointer" style="border-color: var(--puq-border);">
                <input type="checkbox" :checked="hardwareDraft.audio_sinks?.includes(a)" @change="hardwareDraft.audio_sinks = toggleStringItem(hardwareDraft.audio_sinks || [], a)" />
                <span class="truncate font-mono">{{ a }}</span>
              </label>
            </div>
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-1">
          <button type="button" :disabled="busy" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer disabled:opacity-50" style="border-color: var(--puq-border-strong);" @click="hardwareModalApp = null">Cancel</button>
          <button type="button" :disabled="busy" class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer disabled:opacity-60" @click="saveHardwareModal">
            <PuqLoader v-if="busy" variant="spinner" class="h-3.5 w-3.5" />
            <span>{{ busy ? 'Saving...' : 'Save & Apply' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Move Storage Slot Modal (TASK-084) -->
    <div v-if="moveStorageModalApp" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="w-full max-w-md max-h-[85vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <div class="text-sm font-semibold">Move Storage Slot — {{ moveStorageModalApp.name }}</div>
          <button type="button" class="cursor-pointer opacity-70 hover:opacity-100" @click="moveStorageModalApp = null">✕</button>
        </div>
        <div class="space-y-3">
          <div>
            <label class="block text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">Storage Slot</label>
            <select v-model="moveSlotId" class="w-full rounded-lg border px-2.5 py-1.5 text-xs" style="background-color: var(--puq-bg-surface); border-color: var(--puq-border-strong);">
              <option v-for="s in moveStorageModalApp.storage_slots || []" :key="s.id" :value="s.id">
                {{ s.id }} ({{ getVolumeName(moveStorageModalApp.slot_volume_ids?.[s.id]) }})
              </option>
            </select>
          </div>
          <div>
            <label class="block text-[11px] font-semibold mb-1" style="color: var(--puq-text-muted);">Target Volume</label>
            <select v-model="moveTargetVolumeId" class="w-full rounded-lg border px-2.5 py-1.5 text-xs" style="background-color: var(--puq-bg-surface); border-color: var(--puq-border-strong);">
              <option v-for="v in volumes" :key="v.volume_id" :value="v.volume_id">
                {{ v.name }} ({{ v.pool_name }})
              </option>
            </select>
          </div>
          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Migrates the Btrfs subvolume cleanly, remaps bind mounts, and restarts the application if it was running.
          </p>
        </div>
        <div class="flex justify-end gap-2 pt-1">
          <button type="button" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer" style="border-color: var(--puq-border-strong);" @click="moveStorageModalApp = null">Cancel</button>
          <button type="button" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" :disabled="!moveSlotId || !moveTargetVolumeId" @click="saveMoveStorageModal">Move Slot</button>
        </div>
      </div>
    </div>

    <!-- Uninstall Modal -->
    <div v-if="uninstallTarget" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="w-full max-w-md max-h-[85vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center gap-2 text-sm font-semibold text-rose-500">
          <ShieldAlert class="h-4 w-4" /> Uninstall {{ uninstallTarget.name }}
        </div>
        <InlineErrorAlert :message="uninstallError" />
        <p style="color: var(--puq-text-muted);">
          Choose whether to preserve persistent application subvolumes (@puq-apps/{{ uninstallTarget.id }}) or delete all data permanently.
        </p>
        <label class="flex items-center gap-2" :class="uninstalling ? 'opacity-50 pointer-events-none' : 'cursor-pointer'">
          <input v-model="uninstallDeleteData" type="checkbox" class="accent-rose-600" :disabled="uninstalling" />
          <span>Delete all application data permanently</span>
        </label>
        <div
          v-if="uninstalling"
          class="rounded-lg border p-3 space-y-2"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);"
        >
          <div class="flex items-center justify-between gap-2 text-[11px] font-medium">
            <span class="flex items-center gap-2 truncate">
              <PuqLoader variant="wave" class="h-5 w-5" />
              <span class="truncate">{{ activeUninstallProgress?.message || 'Uninstalling application...' }}</span>
            </span>
            <span class="shrink-0 font-mono text-rose-500">{{ activeUninstallProgress?.percent ?? 15 }}%</span>
          </div>
          <div class="h-2 w-full overflow-hidden rounded-full bg-black/10 dark:bg-white/10">
            <div
              class="h-full rounded-full bg-rose-500 transition-all duration-300"
              :style="{ width: `${Math.max(8, activeUninstallProgress?.percent ?? 15)}%` }"
            />
          </div>
        </div>
        <div class="flex justify-end gap-2">
          <button
            type="button"
            :disabled="uninstalling"
            class="rounded-full border px-4 py-1.5 text-xs disabled:opacity-45 cursor-pointer disabled:cursor-not-allowed"
            style="border-color: var(--puq-border-strong);"
            @click="uninstallTarget = null; uninstallError = null"
          >
            Cancel
          </button>
          <button
            type="button"
            :disabled="uninstalling"
            class="inline-flex items-center gap-1.5 rounded-full bg-rose-600 px-5 py-1.5 text-xs font-semibold text-white hover:bg-rose-700 disabled:opacity-60 cursor-pointer disabled:cursor-not-allowed"
            @click="confirmUninstall"
          >
            <PuqLoader v-if="uninstalling" variant="spinner" class="h-3.5 w-3.5" />
            <span>{{ uninstalling ? 'Uninstalling...' : 'Uninstall' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Update EULA Confirmation Modal -->
    <div v-if="updateEulaModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="w-full max-w-lg max-h-[85vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between font-semibold text-sm">
          <span>License Agreement &mdash; {{ updateEulaModal.appName }}</span>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="updateEulaModal = null"><X class="h-4 w-4" /></button>
        </div>
        <div style="color: var(--puq-text-muted);">
          Version {{ updateEulaModal.version }} ({{ updateEulaModal.spdx }}) requires acceptance of its license terms before updating.
        </div>
        <pre v-if="updateEulaModal.eulaText" class="max-h-44 overflow-auto rounded-lg border p-3 text-[11px] whitespace-pre-wrap" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">{{ updateEulaModal.eulaText }}</pre>
        <label class="flex items-center gap-2 cursor-pointer font-medium">
          <input v-model="updateEulaModal.accepted" type="checkbox" class="accent-[#0077e6]" />
          <span>I accept the license agreement</span>
        </label>
        <div class="flex justify-end gap-2">
          <button type="button" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer" style="border-color: var(--puq-border-strong);" @click="updateEulaModal = null">Cancel</button>
          <button
            type="button"
            :disabled="!updateEulaModal.accepted"
            class="rounded-full bg-emerald-600 px-5 py-1.5 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-50 cursor-pointer"
            @click="confirmUpdateEulaAndRun"
          >
            Accept &amp; Update
          </button>
        </div>
      </div>
    </div>

    <!-- License Viewer Modal -->
    <div v-if="licenseViewerModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
      <div class="w-full max-w-lg max-h-[85vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between font-semibold text-sm">
          <span>{{ licenseViewerModal.appName }} v{{ licenseViewerModal.version }} &mdash; {{ licenseViewerModal.spdx }}</span>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="licenseViewerModal = null"><X class="h-4 w-4" /></button>
        </div>
        <pre class="max-h-64 overflow-auto rounded-lg border p-3 text-[11px] whitespace-pre-wrap" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">{{ licenseViewerModal.eulaText }}</pre>
        <div class="flex items-center justify-between">
          <span class="text-[11px]" :class="licenseViewerModal.accepted ? 'text-emerald-600' : 'text-amber-600'">
            {{ licenseViewerModal.accepted ? 'Accepted in vault.luks audit log' : 'Not yet accepted' }}
          </span>
          <button type="button" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white cursor-pointer" @click="licenseViewerModal = null">Close</button>
        </div>
      </div>
    </div>

    <!-- App Center Task Monitor Drawer/Modal -->
    <div v-if="showTaskMonitor" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="showTaskMonitor = false">
      <div class="w-full max-w-3xl h-[70vh] rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window);">
        <BaseTaskMonitor :open="showTaskMonitor" initial-zone="apps" @close="showTaskMonitor = false" />
      </div>
    </div>
  </div>
</template>
