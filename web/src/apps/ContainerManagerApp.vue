<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  LayoutDashboard, FolderKanban, Box, HardDrive, Layers, Globe, Network, ScrollText,
  Settings, Play, Square, RotateCw, Trash2, Plus, Terminal, Download, Upload,
  ExternalLink, Search, AlertTriangle, RefreshCw, X, ChevronDown, ChevronRight,
  Loader2, Archive, Scissors, FolderInput, CheckCircle2
} from 'lucide-vue-next'
import VisualComposeEditor, { type VisualModel } from '../components/container-manager/VisualComposeEditor.vue'
import ContainerTerminalModal from '../components/container-manager/ContainerTerminalModal.vue'
import QuotaVolumeModal from '../components/container-manager/QuotaVolumeModal.vue'
import VolumePickerModal from '../components/container-manager/VolumePickerModal.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import { useDockerTaskStore, type DockerTaskFilterTab } from '../desktop/useDockerTaskStore'
import type { CMTaskItem } from '../desktop/types'

type NavSection = 'overview' | 'project' | 'container' | 'quota-volumes' | 'image' | 'registry' | 'network' | 'log'

const props = defineProps<{
  isAdmin: boolean
  initialSection?: string
  taskMonitorVisible?: boolean
}>()

const emit = defineEmits<{
  (e: 'open-task-monitor', tab?: DockerTaskFilterTab): void
}>()

const activeSection = ref<NavSection>('overview')
const initialLoaded = ref(false)
const loading = ref(true)
const refreshing = ref(false)
const loadingLabel = ref('Loading Container Manager...')
const bannerError = ref('')
const bannerSuccess = ref('')
const bannerTaskTab = ref<DockerTaskFilterTab | null>(null)

// Granular per-button / per-row busy map
const busyMap = ref<Record<string, boolean>>({})

function isBusy(key: string): boolean {
  return Boolean(busyMap.value[key])
}

async function withBusy<T>(key: string, fn: () => Promise<T>, minMs = 220): Promise<T> {
  busyMap.value = { ...busyMap.value, [key]: true }
  const started = performance.now()
  try {
    return await fn()
  } finally {
    const elapsed = performance.now() - started
    if (elapsed < minMs) {
      await new Promise((r) => window.setTimeout(r, minMs - elapsed))
    }
    const next = { ...busyMap.value }
    delete next[key]
    busyMap.value = next
  }
}

function openTaskMonitor(tab?: DockerTaskFilterTab) {
  dockerTaskStore.openMonitor(tab)
  emit('open-task-monitor', tab)
}

function setTaskQueuedBanner(msg: string, tab: DockerTaskFilterTab) {
  bannerError.value = ''
  bannerSuccess.value = msg
  bannerTaskTab.value = tab
}

function setSimpleSuccess(msg: string) {
  bannerError.value = ''
  bannerSuccess.value = msg
  bannerTaskTab.value = null
}

// Overview
const overview = ref<any>({
  engine: { state: 'unknown' },
  projects: { total: 0, running: 0, stopped: 0 },
  containers: { total: 0, running: 0, stopped: 0, unhealthy: 0 },
  images: { count: 0, size_bytes: 0 },
  telemetry: { cpu_percent: 0, memory_used: 0, memory_limit: 0, net_rx_bytes: 0, net_tx_bytes: 0 },
})
const cpuHistory = ref<number[]>([0, 0, 0, 0, 0, 0, 0, 0, 0, 0])
const memHistory = ref<number[]>([0, 0, 0, 0, 0, 0, 0, 0, 0, 0])

// Projects
const projects = ref<any[]>([])
const selectedProject = ref<any | null>(null)
const projectTab = ref<'containers' | 'logs' | 'visual' | 'yaml' | 'settings'>('containers')
const projectLogsText = ref('')
const projectLogService = ref('')
const projectLogSearch = ref('')
const yamlDraft = ref('')
const envDraft = ref('')
const visualDraft = ref<VisualModel>({ services: [] })
const yamlValidationMsg = ref('')
const showCreateProject = ref(false)
const createProjMode = ref<'visual' | 'yaml' | 'existing'>('visual')
const createProjName = ref('')
const createProjPathMode = ref<'default' | 'share'>('default')
const createProjCustomPath = ref('')
const createProjAutoDirs = ref(true)
const createProjStartNow = ref(true)
const createProjYAML = ref("services:\n  web:\n    image: nginx:alpine\n    restart: unless-stopped\n    ports:\n      - \"8088:80/tcp\"\n")
const createProjEnv = ref('')
const createProjVisual = ref<VisualModel>({
  services: [{ name: 'web', image: 'nginx:alpine', restart: 'unless-stopped', ports: [{ host_port: '8088', container_port: '80', protocol: 'tcp' }], volumes: [], environment: {}, labels: {}, networks: [], gpu_ids: [], devices: [] }],
})
const showCreateProjDirPicker = ref(false)

// Background Container Task Monitor Store
const dockerTaskStore = useDockerTaskStore()
const dockerActiveCount = dockerTaskStore.activeCount
const latestFloatingDockerTask = dockerTaskStore.latestFloatingTask
const latestFloatingDockerImport = dockerTaskStore.latestFloatingImport

function isTaskActive(t: CMTaskItem): boolean {
  return t.status === 'running' || t.status === 'queued'
}

function runningOpForProject(projectId: string): CMTaskItem | null {
  return dockerTaskStore.tasks.value.find((o) => o.kind === 'compose' && o.project_id === projectId && isTaskActive(o)) || null
}

function runningOpForContainer(c: { id?: string; name?: string; short_id?: string }): CMTaskItem | null {
  return (
    dockerTaskStore.tasks.value.find(
      (o) =>
        o.kind === 'container' &&
        isTaskActive(o) &&
        ((c.id && o.source_path === c.id) || (c.name && o.target === c.name) || (c.short_id && o.target === c.short_id)),
    ) || null
  )
}

function runningOpForVDisk(v: { id: string; name: string }): CMTaskItem | null {
  return (
    dockerTaskStore.tasks.value.find(
      (o) =>
        o.kind.startsWith('vdisk_') &&
        isTaskActive(o) &&
        (o.target === v.id || o.target === v.name || (o.kind === 'vdisk_trim' && o.target === 'all')),
    ) || null
  )
}

const isTrimAllRunning = computed(() =>
  dockerTaskStore.tasks.value.some((o) => o.kind === 'vdisk_trim' && o.target === 'all' && isTaskActive(o)),
)

const isImagePruneRunning = computed(() =>
  dockerTaskStore.tasks.value.some((o) => o.kind === 'image_prune' && isTaskActive(o)),
)

function runningPullForImage(imageRef?: string): CMTaskItem | null {
  const clean = (imageRef || '').trim()
  return (
    dockerTaskStore.tasks.value.find(
      (o) => o.kind === 'image_pull' && isTaskActive(o) && (!clean || o.target === clean),
    ) || null
  )
}

const projectLogsLoading = ref(false)
const containerStatsLoading = ref(false)
const containerLogsLoading = ref(false)
const createProjectError = ref('')
const createNetworkError = ref('')
const registryModalError = ref('')
const settingsModalError = ref('')
const deleteProjectError = ref('')
const deleteQuotaError = ref('')
const projectSavedFlash = ref(false)

const confirmModal = ref<{
  open: boolean
  title: string
  message: string
  confirmLabel: string
  danger: boolean
  busy: boolean
  error: string
  onConfirm: (() => Promise<void>) | null
}>({
  open: false,
  title: '',
  message: '',
  confirmLabel: 'Confirm',
  danger: true,
  busy: false,
  error: '',
  onConfirm: null,
})

function openConfirmModal(opts: {
  title: string
  message: string
  confirmLabel?: string
  danger?: boolean
  onConfirm: () => Promise<void>
}) {
  confirmModal.value = {
    open: true,
    title: opts.title,
    message: opts.message,
    confirmLabel: opts.confirmLabel || 'Confirm',
    danger: opts.danger !== false,
    busy: false,
    error: '',
    onConfirm: opts.onConfirm,
  }
}

async function runConfirmModal() {
  const fn = confirmModal.value.onConfirm
  if (!fn || confirmModal.value.busy) return
  confirmModal.value.busy = true
  confirmModal.value.error = ''
  try {
    await fn()
    confirmModal.value.open = false
  } catch (e: unknown) {
    confirmModal.value.error = e instanceof Error ? e.message : 'Action failed'
  } finally {
    confirmModal.value.busy = false
  }
}

const projectLogPreRef = ref<HTMLPreElement | null>(null)
const containerLogPreRef = ref<HTMLPreElement | null>(null)
const projectLogsFollow = ref(true)
const containerLogsFollow = ref(true)
let logPollTimer: number | null = null

// Containers
const containers = ref<any[]>([])
const selectedContainer = ref<any | null>(null)
const containerTab = ref<'general' | 'stats' | 'log'>('general')
const containerInspect = ref<any | null>(null)
const containerStats = ref<any | null>(null)
const containerLogsText = ref('')
const containerLogSearch = ref('')
const terminalTarget = ref<{ id: string; name: string } | null>(null)

// Quota Volumes
const quotaVolumes = ref<any[]>([])
const quotaModal = ref<{ open: boolean; mode: 'create' | 'resize' | 'move' | 'import' | 'relink'; existing: any | null }>({ open: false, mode: 'create', existing: null })
const deleteQuotaModal = ref<{ open: boolean; volume: any | null; deleteFile: boolean; busy: boolean }>({ open: false, volume: null, deleteFile: true, busy: false })
const dockerTrimTask = ref<any | null>(null)
const dockerTrimDraft = ref<{
  enabled: boolean
  frequency: 'daily' | 'weekly' | 'monthly'
  weekday: number
  day_of_month: number
  start_time: string
}>({ enabled: true, frequency: 'weekly', weekday: 0, day_of_month: 1, start_time: '04:15' })
const dockerTrimSaving = ref(false)
const dockerTrimNotice = ref('')

// Delete Project Confirmation Modal
const deleteProjectModal = ref<{
  open: boolean
  project: { id: string; name: string } | null
  deleteFiles: boolean
  vdisks: any[]
  deleteVDiskIds: string[]
  busy: boolean
}>({ open: false, project: null, deleteFiles: false, vdisks: [], deleteVDiskIds: [], busy: false })

// Images & Prune Schedule
const images = ref<any[]>([])
const pullImageInput = ref('')
const pullProgress = ref<{ active: boolean; image: string; percent: number; status: string }>({ active: false, image: '', percent: 0, status: '' })
const imageDetailsTarget = ref<any | null>(null)
const tarInputRef = ref<HTMLInputElement | null>(null)
const dockerPruneTask = ref<any | null>(null)
const dockerPruneDraft = ref<{
  enabled: boolean
  frequency: 'daily' | 'weekly' | 'monthly'
  weekday: number
  day_of_month: number
  start_time: string
}>({ enabled: true, frequency: 'weekly', weekday: 0, day_of_month: 2, start_time: '04:00' })
const dockerPruneSaving = ref(false)
const dockerPruneNotice = ref('')

// Registry
const registries = ref<any[]>([])
const registryQuery = ref('nginx')
const registryResults = ref<any[]>([])
const registrySearching = ref(false)
const downloadTagModal = ref<{ open: boolean; repo: string; tag: string }>({ open: false, repo: '', tag: 'latest' })
const showRegistrySettings = ref(false)
const regForm = ref<any>({ id: '', name: '', url: '', username: '', password: '', mirror_url: '', trust_ssl: false, active: true })

// Networks
const networks = ref<any[]>([])
const expandedNetworks = ref<Record<string, boolean>>({})
const showCreateNetwork = ref(false)
const netForm = ref({ name: '', driver: 'bridge', subnet: '', ip_range: '', gateway: '', enable_ipv6: false, internal: false, disable_masquerade: false })

// Logs & Settings
const cmLogs = ref<any[]>([])
const logLevelFilter = ref('')
const logProjectFilter = ref('')
const logSearch = ref('')
const showSettingsModal = ref(false)
const cmSettings = ref({ default_log_driver: 'json-file', default_log_max_size: '50m', default_log_max_file: '3', tmpfs_limit_mb: 256, warn_threshold_pct: 85, crit_threshold_pct: 95 })

let pollTimer: number | null = null

const navItems: Array<{ id: NavSection; label: string; icon: any }> = [
  { id: 'overview', label: 'Overview', icon: LayoutDashboard },
  { id: 'project', label: 'Project', icon: FolderKanban },
  { id: 'container', label: 'Container', icon: Box },
  { id: 'quota-volumes', label: 'Quota Volumes', icon: HardDrive },
  { id: 'image', label: 'Image', icon: Layers },
  { id: 'registry', label: 'Registry', icon: Globe },
  { id: 'network', label: 'Network', icon: Network },
  { id: 'log', label: 'Log', icon: ScrollText },
]

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, { credentials: 'include', ...init })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
  return data as T
}

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function portLink(hostPort: string): string {
  const p = String(hostPort || '').trim()
  const proto = p === '443' || p === '8443' ? 'https' : 'http'
  return `${proto}://${window.location.hostname}:${p}`
}

function stripAnsiFrontend(text: string): string {
  return (text || '').replace(/\x1b\[[0-9;?]*[a-zA-Z]/g, '').replace(/\r/g, '')
}

function scrollLogToBottom(el: HTMLPreElement | null) {
  if (!el) return
  el.scrollTop = el.scrollHeight
}

function onProjectLogScroll() {
  const el = projectLogPreRef.value
  if (!el) return
  projectLogsFollow.value = el.scrollHeight - el.scrollTop - el.clientHeight <= 40
}

function onContainerLogScroll() {
  const el = containerLogPreRef.value
  if (!el) return
  containerLogsFollow.value = el.scrollHeight - el.scrollTop - el.clientHeight <= 40
}

function svgPolyline(vals: number[], maxVal = 100): string {
  if (!vals.length) return ''
  const w = 260
  const h = 60
  const step = w / Math.max(1, vals.length - 1)
  return vals.map((v, i) => {
    const clamped = Math.min(maxVal, Math.max(0, v))
    const y = h - (clamped / Math.max(1, maxVal)) * (h - 8) - 4
    return `${Math.round(i * step)},${Math.round(y)}`
  }).join(' ')
}

async function loadOverview() {
  const data = await apiJson<any>('/api/v1/docker/overview')
  overview.value = data
  cpuHistory.value = [...cpuHistory.value.slice(1), Math.round((data.telemetry?.cpu_percent || 0) * 10) / 10]
  const memMB = Math.round((data.telemetry?.memory_used || 0) / (1024 * 1024))
  memHistory.value = [...memHistory.value.slice(1), memMB]
}

async function loadProjects() {
  const data = await apiJson<{ projects: any[] }>('/api/v1/docker/projects')
  projects.value = data.projects || []
}

async function openProjectDetail(id: string) {
  await withBusy(`proj-open:${id}`, async () => {
    loading.value = true
    loadingLabel.value = 'Loading project details...'
    try {
      const detail = await apiJson<any>(`/api/v1/docker/projects/${encodeURIComponent(id)}`)
      selectedProject.value = detail
      projectTab.value = 'containers'
      yamlDraft.value = detail.compose_yaml || ''
      envDraft.value = detail.env_text || ''
      visualDraft.value = detail.visual && detail.visual.services?.length ? JSON.parse(JSON.stringify(detail.visual)) : { services: [] }
      yamlValidationMsg.value = ''
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Failed to load project'
    } finally {
      loading.value = false
    }
  })
}

async function loadProjectLogs(id: string, service = '', silent = false) {
  if (!silent) {
    projectLogsLoading.value = true
    projectLogsFollow.value = true
  }
  try {
    const qs = new URLSearchParams({ tail: '400' })
    if (service) qs.set('service', service)
    const data = await apiJson<{ logs: string }>(`/api/v1/docker/projects/${encodeURIComponent(id)}/logs?${qs.toString()}`)
    projectLogsText.value = stripAnsiFrontend(data.logs || '')
    if (projectLogsFollow.value) {
      void nextTick(() => scrollLogToBottom(projectLogPreRef.value))
    }
  } catch (e: unknown) {
    if (!silent) {
      bannerError.value = e instanceof Error ? e.message : 'Failed to load project logs'
    }
  } finally {
    if (!silent) {
      projectLogsLoading.value = false
    }
  }
}

function downloadProjectLogs() {
  if (!selectedProject.value?.project?.name) return
  const blob = new Blob([projectLogsText.value || ''], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `${selectedProject.value.project.name}-logs.txt`
  a.click()
  URL.revokeObjectURL(url)
}

async function loadContainers() {
  const data = await apiJson<{ containers: any[] }>('/api/v1/docker/containers')
  containers.value = data.containers || []
}

async function openContainerDetail(c: any) {
  selectedContainer.value = c
  containerTab.value = 'general'
  try {
    containerInspect.value = await apiJson<any>(`/api/v1/docker/containers/${encodeURIComponent(c.id)}/inspect`)
  } catch {
    containerInspect.value = null
  }
}

async function loadContainerStats(id: string) {
  containerStatsLoading.value = true
  try {
    containerStats.value = await apiJson<any>(`/api/v1/docker/containers/${encodeURIComponent(id)}/stats`)
  } finally {
    containerStatsLoading.value = false
  }
}

async function loadContainerLogs(id: string, silent = false) {
  if (!silent) {
    containerLogsLoading.value = true
    containerLogsFollow.value = true
  }
  try {
    const data = await apiJson<{ logs: string }>(`/api/v1/docker/containers/${encodeURIComponent(id)}/logs?tail=400`)
    containerLogsText.value = stripAnsiFrontend(data.logs || '')
    if (containerLogsFollow.value) {
      void nextTick(() => scrollLogToBottom(containerLogPreRef.value))
    }
  } catch (e: unknown) {
    if (!silent) {
      bannerError.value = e instanceof Error ? e.message : 'Failed to load container logs'
    }
  } finally {
    if (!silent) {
      containerLogsLoading.value = false
    }
  }
}

async function loadQuotaVolumes() {
  const [data, tasksRes] = await Promise.all([
    apiJson<{ volumes: any[] }>('/api/v1/docker/volumes/quota'),
    fetch('/api/v1/jobs/tasks', { credentials: 'include', cache: 'no-store' }).then((r) => (r.ok ? r.json() : null)).catch(() => null),
  ])
  quotaVolumes.value = data.volumes || []
  const tasks = (tasksRes?.tasks || []) as any[]
  const found = tasks.find((t) => t.id === 'sys-docker-volume-trim') || tasks.find((t) => t.type === 'docker_volume_trim') || null
  dockerTrimTask.value = found
  if (found) {
    const freq = found.schedule?.frequency
    dockerTrimDraft.value = {
      enabled: Boolean(found.enabled),
      frequency: freq === 'daily' || freq === 'monthly' ? freq : 'weekly',
      weekday: found.schedule?.weekdays?.[0] ?? 0,
      day_of_month: found.schedule?.day_of_month || 1,
      start_time: found.schedule?.start_time || '04:15',
    }
  }
}

async function saveDockerTrimSchedule() {
  if (!dockerTrimTask.value) return
  dockerTrimSaving.value = true
  dockerTrimNotice.value = ''
  bannerError.value = ''
  try {
    const payload = {
      ...dockerTrimTask.value,
      enabled: dockerTrimDraft.value.enabled,
      schedule: {
        frequency: dockerTrimDraft.value.frequency,
        weekdays: dockerTrimDraft.value.frequency === 'weekly' ? [dockerTrimDraft.value.weekday] : [],
        day_of_month: dockerTrimDraft.value.frequency === 'monthly' ? dockerTrimDraft.value.day_of_month : 1,
        start_time: dockerTrimDraft.value.start_time || '04:15',
      },
    }
    const res = await apiJson<{ task?: any }>(`/api/v1/jobs/tasks/${encodeURIComponent(dockerTrimTask.value.id)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    if (res?.task) dockerTrimTask.value = res.task
    dockerTrimNotice.value = dockerTrimDraft.value.enabled
      ? `Scheduled Quota Volumes TRIM saved (${dockerTrimDraft.value.frequency} at ${dockerTrimDraft.value.start_time}).`
      : 'Scheduled Quota Volumes TRIM disabled.'
  } catch (e: unknown) {
    bannerError.value = e instanceof Error ? e.message : 'Failed to save TRIM schedule'
  } finally {
    dockerTrimSaving.value = false
  }
}

async function loadImages() {
  const [data, tasksRes] = await Promise.all([
    apiJson<{ images: any[] }>('/api/v1/docker/images'),
    fetch('/api/v1/jobs/tasks', { credentials: 'include', cache: 'no-store' }).then((r) => (r.ok ? r.json() : null)).catch(() => null),
  ])
  images.value = data.images || []
  const tasks = (tasksRes?.tasks || []) as any[]
  const found = tasks.find((t) => t.id === 'sys-docker-image-prune') || tasks.find((t) => t.type === 'docker_image_prune') || null
  dockerPruneTask.value = found
  if (found) {
    const freq = found.schedule?.frequency
    dockerPruneDraft.value = {
      enabled: Boolean(found.enabled),
      frequency: freq === 'daily' || freq === 'monthly' ? freq : 'weekly',
      weekday: found.schedule?.weekdays?.[0] ?? 0,
      day_of_month: found.schedule?.day_of_month || 2,
      start_time: found.schedule?.start_time || '04:00',
    }
  }
}

async function saveDockerPruneSchedule() {
  if (!dockerPruneTask.value) return
  dockerPruneSaving.value = true
  dockerPruneNotice.value = ''
  bannerError.value = ''
  try {
    const payload = {
      ...dockerPruneTask.value,
      enabled: dockerPruneDraft.value.enabled,
      schedule: {
        frequency: dockerPruneDraft.value.frequency,
        weekdays: dockerPruneDraft.value.frequency === 'weekly' ? [dockerPruneDraft.value.weekday] : [],
        day_of_month: dockerPruneDraft.value.frequency === 'monthly' ? dockerPruneDraft.value.day_of_month : 1,
        start_time: dockerPruneDraft.value.start_time || '04:00',
      },
    }
    const res = await apiJson<{ task?: any }>(`/api/v1/jobs/tasks/${encodeURIComponent(dockerPruneTask.value.id)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    if (res?.task) dockerPruneTask.value = res.task
    dockerPruneNotice.value = dockerPruneDraft.value.enabled
      ? `Scheduled unused image cleanup saved (${dockerPruneDraft.value.frequency} at ${dockerPruneDraft.value.start_time}).`
      : 'Scheduled unused image cleanup disabled.'
  } catch (e: unknown) {
    bannerError.value = e instanceof Error ? e.message : 'Failed to save cleanup schedule'
  } finally {
    dockerPruneSaving.value = false
  }
}

async function loadRegistries() {
  const data = await apiJson<{ registries: any[] }>('/api/v1/docker/registries')
  registries.value = data.registries || []
}

async function loadNetworks() {
  const data = await apiJson<{ networks: any[] }>('/api/v1/docker/networks')
  networks.value = data.networks || []
}

async function loadLogs() {
  const data = await apiJson<{ logs: any[] }>('/api/v1/docker/logs')
  cmLogs.value = data.logs || []
}

async function refreshActive(silent = false) {
  if (!silent) {
    if (!initialLoaded.value) {
      loading.value = true
      loadingLabel.value = `Loading ${navItems.find((i) => i.id === activeSection.value)?.label || 'data'}...`
    } else {
      refreshing.value = true
    }
  }
  if (!silent) bannerError.value = ''
  try {
    switch (activeSection.value) {
      case 'overview':
        await loadOverview()
        break
      case 'project':
        await loadProjects()
        if (selectedProject.value?.project?.id) {
          const detail = await apiJson<any>(`/api/v1/docker/projects/${encodeURIComponent(selectedProject.value.project.id)}`)
          selectedProject.value = detail
        }
        break
      case 'container':
        await loadContainers()
        if (selectedContainer.value) {
          if (containerTab.value === 'stats') await loadContainerStats(selectedContainer.value.id)
          if (containerTab.value === 'log') await loadContainerLogs(selectedContainer.value.id)
        }
        break
      case 'quota-volumes':
        await loadQuotaVolumes()
        break
      case 'image':
        await loadImages()
        break
      case 'registry':
        await loadRegistries()
        if (registryResults.value.length === 0 && registryQuery.value.trim()) {
          void searchRegistry()
        }
        break
      case 'network':
        await loadNetworks()
        break
      case 'log':
        await loadLogs()
        break
    }
    initialLoaded.value = true
  } catch (e: unknown) {
    bannerError.value = e instanceof Error ? e.message : 'Failed to refresh data'
  } finally {
    if (!silent) {
      loading.value = false
      refreshing.value = false
    }
  }
}

async function submitCreateProject() {
  createProjectError.value = ''
  await withBusy('proj-create', async () => {
    try {
      const payload: any = {
        name: createProjName.value.trim(),
        path_mode: createProjMode.value === 'existing' ? 'existing' : createProjPathMode.value,
        custom_path: createProjCustomPath.value.trim(),
        auto_create_dirs: createProjAutoDirs.value,
        start_now: false,
      }
      if (createProjMode.value === 'visual') {
        payload.visual = createProjVisual.value
      } else if (createProjMode.value === 'yaml') {
        payload.compose_yaml = createProjYAML.value
        payload.env_text = createProjEnv.value
      }
      const created = await apiJson<any>('/api/v1/docker/projects', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      })
      showCreateProject.value = false
      createProjName.value = ''
      await loadProjects()
      if (createProjStartNow.value && created?.project?.id) {
        await runProjectActionSSE(created.project.id, created.project.name, 'up')
      } else {
        setSimpleSuccess(`Project ${created?.project?.name || ''} created.`)
      }
    } catch (e: unknown) {
      createProjectError.value = e instanceof Error ? e.message : 'Failed to create project'
    }
  })
}

async function runProjectActionSSE(id: string, name: string, action: string) {
  bannerError.value = ''
  await withBusy(`proj-action:${id}:${action}`, async () => {
    try {
      await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/projects/${encodeURIComponent(id)}/${encodeURIComponent(action)}`)
      setTaskQueuedBanner(`Compose ${action.toUpperCase()} started for ${name}.`, 'projects')
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Failed to start compose operation'
    }
  })
}

async function exportProject(id: string, name: string) {
  bannerError.value = ''
  await withBusy(`proj-export:${id}`, async () => {
    try {
      const res = await fetch(`/api/v1/docker/projects/${encodeURIComponent(id)}/export`, { credentials: 'include' })
      if (!res.ok) {
        const data = await res.json().catch(() => ({}))
        throw new Error(data.error || `HTTP ${res.status}`)
      }
      const blob = await res.blob()
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `${name || 'project'}.tar`
      document.body.appendChild(a)
      a.click()
      a.remove()
      URL.revokeObjectURL(url)
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Failed to export project'
    }
  })
}

async function validateYAML(id?: string) {
  yamlValidationMsg.value = ''
  await withBusy('yaml-validate', async () => {
    try {
      const res = await apiJson<any>('/api/v1/docker/projects/validate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: selectedProject.value?.project?.name || 'project', compose_yaml: yamlDraft.value, env_text: envDraft.value }),
      })
      yamlValidationMsg.value = `Valid Compose configuration (${res.visual?.services?.length || 0} service(s)).`
      if (id && res.visual?.services?.length) {
        visualDraft.value = res.visual
      }
    } catch (e: unknown) {
      yamlValidationMsg.value = 'Error: ' + (e instanceof Error ? e.message : 'Invalid YAML')
    }
  })
}

async function saveProjectConfig(fromVisual: boolean, redeploy: boolean) {
  if (!selectedProject.value?.project?.id) return
  const id = selectedProject.value.project.id
  const busyKey = redeploy ? 'proj-redeploy' : 'proj-save'
  await withBusy(busyKey, async () => {
    try {
      const body = fromVisual
        ? { visual: visualDraft.value, env_text: envDraft.value }
        : { compose_yaml: yamlDraft.value, env_text: envDraft.value }
      const updated = await apiJson<any>(`/api/v1/docker/projects/${encodeURIComponent(id)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      })
      selectedProject.value = updated
      yamlDraft.value = updated.compose_yaml
      if (updated.visual && updated.visual.services?.length) {
        visualDraft.value = JSON.parse(JSON.stringify(updated.visual))
      }
      if (redeploy) {
        await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/projects/${encodeURIComponent(id)}/up`)
        setTaskQueuedBanner(`Configuration saved & redeploy task started for ${updated.project.name}.`, 'projects')
      } else {
        setSimpleSuccess('Project configuration saved.')
        projectSavedFlash.value = true
        window.setTimeout(() => {
          projectSavedFlash.value = false
        }, 2500)
      }
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Failed to save project'
    }
  })
}

async function openDeleteProjectModal(proj: { id: string; name: string }, defaultDeleteFiles = false) {
  deleteProjectError.value = ''
  await withBusy(`proj-del-open:${proj.id}`, async () => {
    let matchingVDisks: any[] = []
    try {
      const data = await apiJson<{ volumes: any[] }>('/api/v1/docker/volumes/quota')
      matchingVDisks = (data.volumes || []).filter((v) =>
        v.project_name === proj.name
        || v.project_id === proj.id
        || (v.attached_containers || []).some((ac: any) => ac.project === proj.name || ac.project_id === proj.id),
      )
    } catch {
      matchingVDisks = []
    }
    deleteProjectModal.value = {
      open: true,
      project: { id: proj.id, name: proj.name },
      deleteFiles: defaultDeleteFiles,
      vdisks: matchingVDisks,
      deleteVDiskIds: [],
      busy: false,
    }
  })
}

async function confirmDeleteProject() {
  const proj = deleteProjectModal.value.project
  if (!proj) return
  deleteProjectModal.value.busy = true
  deleteProjectError.value = ''
  try {
    const qs = new URLSearchParams({ delete_files: String(deleteProjectModal.value.deleteFiles) })
    if (deleteProjectModal.value.deleteVDiskIds.length > 0) {
      qs.set('delete_vdisks', deleteProjectModal.value.deleteVDiskIds.join(','))
    }
    await apiJson(`/api/v1/docker/projects/${encodeURIComponent(proj.id)}?${qs.toString()}`, { method: 'DELETE' })
    deleteProjectModal.value.open = false
    if (selectedProject.value?.project?.id === proj.id) selectedProject.value = null
    await loadProjects()
    setSimpleSuccess(`Project ${proj.name} deleted.`)
  } catch (e: unknown) {
    deleteProjectError.value = e instanceof Error ? e.message : 'Failed to delete project'
  } finally {
    deleteProjectModal.value.busy = false
  }
}

async function runContainerAction(id: string, action: string, name?: string) {
  const execAction = async () => {
    bannerError.value = ''
    await withBusy(`cont:${id}:${action}`, async () => {
      try {
        await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/containers/${encodeURIComponent(id)}/${encodeURIComponent(action)}`)
        if (action === 'delete' && selectedContainer.value?.id === id) selectedContainer.value = null
        setTaskQueuedBanner(`Container ${action} started for ${name || id.slice(0, 12)}.`, 'projects')
      } catch (e: unknown) {
        bannerError.value = e instanceof Error ? e.message : `Container ${action} failed`
        throw e
      }
    })
  }
  if (action === 'delete') {
    openConfirmModal({
      title: `Delete Container: ${name || id.slice(0, 12)}`,
      message: 'This will permanently remove the container and its writable layer.',
      confirmLabel: 'Delete Container',
      onConfirm: execAction,
    })
    return
  }
  await execAction().catch(() => {})
}

async function openContainerInSection(c: any, tab: 'general' | 'stats' | 'log' = 'general') {
  activeSection.value = 'container'
  selectedProject.value = null
  selectedContainer.value = c
  containerTab.value = tab
  loading.value = true
  loadingLabel.value = `Loading ${c.name}...`
  try {
    containerInspect.value = await apiJson<any>(`/api/v1/docker/containers/${encodeURIComponent(c.id)}/inspect`)
    if (tab === 'log') await loadContainerLogs(c.id)
    if (tab === 'stats') await loadContainerStats(c.id)
  } finally {
    loading.value = false
  }
}

async function navigateToProject(projectId?: string, projectName?: string) {
  activeSection.value = 'project'
  selectedContainer.value = null
  if (projectId) {
    await openProjectDetail(projectId)
    return
  }
  await loadProjects()
  const match = projects.value.find((p) => p.name?.toLowerCase() === (projectName || '').toLowerCase())
  if (match?.id) {
    await openProjectDetail(match.id)
  }
}

async function pullImageSSE(imageRef: string) {
  const refStr = imageRef.trim()
  if (!refStr) return
  bannerError.value = ''
  await withBusy('img-pull', async () => {
    try {
      await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/images', { image: refStr })
      pullImageInput.value = ''
      setTaskQueuedBanner(`Pulling image ${refStr}...`, 'images')
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Image pull failed'
    }
  })
}

async function handleTarUpload(ev: Event) {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  dockerTaskStore.enqueueImageTarImport(file)
  setTaskQueuedBanner(`Importing image archive ${file.name}...`, 'images')
  input.value = ''
}

async function pruneImages() {
  bannerError.value = ''
  await withBusy('img-prune', async () => {
    try {
      await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/images/prune')
      setTaskQueuedBanner('Pruning unused Docker images...', 'images')
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Prune failed'
    }
  })
}

function requestDeleteImage(im: any) {
  openConfirmModal({
    title: `Delete Image: ${im.repository}:${im.tag}`,
    message: 'Are you sure you want to remove this Docker image from local storage?',
    confirmLabel: 'Delete Image',
    onConfirm: async () => {
      await withBusy(`img-del:${im.id}`, async () => {
        await apiJson(`/api/v1/docker/images/${encodeURIComponent(im.id)}?force=1`, { method: 'DELETE' })
        await loadImages()
        setSimpleSuccess(`Image ${im.repository}:${im.tag} deleted.`)
      })
    },
  })
}

async function searchRegistry() {
  registrySearching.value = true
  try {
    const data = await apiJson<{ results: any[] }>(`/api/v1/docker/registries/search?q=${encodeURIComponent(registryQuery.value)}`)
    registryResults.value = data.results || []
  } catch (e: unknown) {
    bannerError.value = e instanceof Error ? e.message : 'Registry search failed'
  } finally {
    registrySearching.value = false
  }
}

async function saveRegistry() {
  registryModalError.value = ''
  await withBusy('reg-save', async () => {
    try {
      await apiJson('/api/v1/docker/registries', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(regForm.value),
      })
      regForm.value = { id: '', name: '', url: '', username: '', password: '', mirror_url: '', trust_ssl: false, active: true }
      await loadRegistries()
    } catch (e: unknown) {
      registryModalError.value = e instanceof Error ? e.message : 'Failed to save registry'
    }
  })
}

async function activateRegistry(id: string) {
  registryModalError.value = ''
  await withBusy(`reg-use:${id}`, async () => {
    try {
      await apiJson(`/api/v1/docker/registries/${encodeURIComponent(id)}/activate`, { method: 'POST' })
      await loadRegistries()
    } catch (e: unknown) {
      registryModalError.value = e instanceof Error ? e.message : 'Failed to activate registry'
    }
  })
}

function requestDeleteRegistry(r: any) {
  openConfirmModal({
    title: `Delete Registry: ${r.name}`,
    message: `Remove registry configuration ${r.url}?`,
    confirmLabel: 'Delete Registry',
    onConfirm: async () => {
      await withBusy(`reg-del:${r.id}`, async () => {
        await apiJson(`/api/v1/docker/registries/${encodeURIComponent(r.id)}`, { method: 'DELETE' })
        await loadRegistries()
      })
    },
  })
}

async function createNetwork() {
  createNetworkError.value = ''
  await withBusy('net-create', async () => {
    try {
      await apiJson('/api/v1/docker/networks', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(netForm.value),
      })
      showCreateNetwork.value = false
      netForm.value = { name: '', driver: 'bridge', subnet: '', ip_range: '', gateway: '', enable_ipv6: false, internal: false, disable_masquerade: false }
      await loadNetworks()
      setSimpleSuccess('Docker network created.')
    } catch (e: unknown) {
      createNetworkError.value = e instanceof Error ? e.message : 'Failed to create network'
    }
  })
}

function requestDeleteNetwork(n: any) {
  openConfirmModal({
    title: `Delete Network: ${n.name}`,
    message: 'Containers attached to this network will be disconnected. Delete this Docker network?',
    confirmLabel: 'Delete Network',
    onConfirm: async () => {
      await withBusy(`net-del:${n.id}`, async () => {
        await apiJson(`/api/v1/docker/networks/${encodeURIComponent(n.id)}`, { method: 'DELETE' })
        await loadNetworks()
        setSimpleSuccess(`Network ${n.name} deleted.`)
      })
    },
  })
}

async function trimQuotaVolume(v: any) {
  bannerError.value = ''
  await withBusy(`vdisk-trim:${v.id}`, async () => {
    try {
      await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/volumes/quota/${encodeURIComponent(v.id)}/trim`)
      setTaskQueuedBanner(`TRIM started for quota volume ${v.name}.`, 'disks')
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'TRIM failed'
    }
  })
}

async function trimAllQuotaVolumes() {
  bannerError.value = ''
  await withBusy('vdisk-trim-all', async () => {
    try {
      await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/volumes/quota/trim-all')
      setTaskQueuedBanner('Batch TRIM started for all mounted quota volumes.', 'disks')
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Batch TRIM failed'
    }
  })
}

async function mountQuotaVolume(id: string) {
  bannerError.value = ''
  await withBusy(`vdisk-mount:${id}`, async () => {
    try {
      await apiJson(`/api/v1/docker/volumes/quota/${encodeURIComponent(id)}/mount`, { method: 'POST' })
      setSimpleSuccess('Quota volume mounted.')
      await loadQuotaVolumes()
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Mount quota volume failed'
    }
  })
}

async function unmountQuotaVolume(id: string) {
  bannerError.value = ''
  await withBusy(`vdisk-unmount:${id}`, async () => {
    try {
      await apiJson(`/api/v1/docker/volumes/quota/${encodeURIComponent(id)}/unmount`, { method: 'POST' })
      setSimpleSuccess('Quota volume unmounted.')
      await loadQuotaVolumes()
    } catch (e: unknown) {
      bannerError.value = e instanceof Error ? e.message : 'Unmount quota volume failed'
    }
  })
}

function openDeleteQuotaModal(v: any) {
  deleteQuotaError.value = ''
  deleteQuotaModal.value = {
    open: true,
    volume: v,
    deleteFile: v.image_exists !== false,
    busy: false,
  }
}

async function confirmDeleteQuotaVolume() {
  const v = deleteQuotaModal.value.volume
  if (!v) return
  deleteQuotaModal.value.busy = true
  deleteQuotaError.value = ''
  try {
    const keepFile = !deleteQuotaModal.value.deleteFile
    await apiJson(`/api/v1/docker/volumes/quota/${encodeURIComponent(v.id)}?keep_file=${keepFile ? '1' : '0'}`, { method: 'DELETE' })
    deleteQuotaModal.value.open = false
    await loadQuotaVolumes()
    setSimpleSuccess(
      keepFile
        ? `Removed ${v.name} from Container Manager (kept .img file at ${v.image_path}).`
        : `Deleted quota volume ${v.name}.`,
    )
  } catch (e: unknown) {
    deleteQuotaError.value = e instanceof Error ? e.message : 'Delete quota volume failed'
  } finally {
    deleteQuotaModal.value.busy = false
  }
}

function requestClearLogs() {
  openConfirmModal({
    title: 'Clear Container Manager Logs',
    message: 'Are you sure you want to clear all recorded Container Manager audit logs?',
    confirmLabel: 'Clear Logs',
    onConfirm: async () => {
      await withBusy('logs-clear', async () => {
        await apiJson('/api/v1/docker/logs', { method: 'DELETE' })
        await loadLogs()
        setSimpleSuccess('Container Manager logs cleared.')
      })
    },
  })
}

async function openSettingsModal() {
  settingsModalError.value = ''
  await withBusy('settings-open', async () => {
    try {
      cmSettings.value = await apiJson('/api/v1/docker/settings')
    } catch {
      // ignore
    }
    showSettingsModal.value = true
  })
}

async function saveSettings() {
  settingsModalError.value = ''
  await withBusy('settings-save', async () => {
    try {
      cmSettings.value = await apiJson('/api/v1/docker/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(cmSettings.value),
      })
      showSettingsModal.value = false
      setSimpleSuccess('Container Manager settings saved.')
    } catch (e: unknown) {
      settingsModalError.value = e instanceof Error ? e.message : 'Failed to save settings'
    }
  })
}

const filteredProjectLogs = computed(() => {
  const q = projectLogSearch.value.trim().toLowerCase()
  if (!q) return projectLogsText.value
  return projectLogsText.value.split('\n').filter((l) => l.toLowerCase().includes(q)).join('\n')
})

const filteredContainerLogs = computed(() => {
  const q = containerLogSearch.value.trim().toLowerCase()
  if (!q) return containerLogsText.value
  return containerLogsText.value.split('\n').filter((l) => l.toLowerCase().includes(q)).join('\n')
})

const logProjectOptions = computed(() => {
  const set = new Set<string>()
  for (const p of projects.value) {
    if (p.name) set.add(p.name)
  }
  for (const l of cmLogs.value) {
    if (l.project) set.add(l.project)
  }
  return Array.from(set).sort()
})

const filteredCMLogs = computed(() => {
  return cmLogs.value.filter((l) => {
    if (logLevelFilter.value && l.level !== logLevelFilter.value) return false
    if (logProjectFilter.value && l.project !== logProjectFilter.value) return false
    if (logSearch.value.trim() && !`${l.event} ${l.user} ${l.project || ''} ${l.container || ''}`.toLowerCase().includes(logSearch.value.trim().toLowerCase())) return false
    return true
  })
})

watch(activeSection, () => {
  bannerError.value = ''
  bannerSuccess.value = ''
  bannerTaskTab.value = null
  void refreshActive()
})

watch(
  () => dockerTaskStore.lastChange.seq,
  () => {
    void refreshActive(true)
  },
)

onMounted(() => {
  if (props.initialSection && navItems.some((n) => n.id === props.initialSection)) {
    activeSection.value = props.initialSection as NavSection
  }
  void refreshActive()
  void dockerTaskStore.loadTasks()
  pollTimer = window.setInterval(() => {
    if (activeSection.value === 'overview' || (activeSection.value === 'container' && selectedContainer.value && containerTab.value === 'stats')) {
      void refreshActive(true)
    }
  }, 5000)
  logPollTimer = window.setInterval(() => {
    if (activeSection.value === 'project' && selectedProject.value?.project?.id && projectTab.value === 'logs') {
      void loadProjectLogs(selectedProject.value.project.id, projectLogService.value, true)
    } else if (activeSection.value === 'container' && selectedContainer.value?.id && containerTab.value === 'log') {
      void loadContainerLogs(selectedContainer.value.id, true)
    }
  }, 2000)
})

onBeforeUnmount(() => {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
  if (logPollTimer !== null) {
    window.clearInterval(logPollTimer)
    logPollTimer = null
  }
})
</script>

<template>
  <div class="flex h-full w-full overflow-hidden text-xs" style="background-color: var(--puq-bg-window); color: var(--puq-text);">
    <!-- Sidebar -->
    <aside class="w-48 shrink-0 border-r flex flex-col justify-between p-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);">
      <div class="space-y-1">
        <button
          v-for="item in navItems"
          :key="item.id"
          type="button"
          class="w-full flex items-center gap-2.5 px-3 py-2 rounded-xl text-left transition cursor-pointer"
          :class="activeSection === item.id ? 'bg-sky-500/15 text-sky-500 font-semibold border border-sky-500/30' : 'hover:bg-sky-500/10'"
          :style="activeSection === item.id ? undefined : { color: 'var(--puq-text)' }"
          @click="activeSection = item.id; selectedProject = null; selectedContainer = null"
        >
          <component :is="item.icon" class="w-4 h-4 shrink-0" />
          <span class="truncate">{{ item.label }}</span>
        </button>
      </div>

      <button
        type="button"
        :disabled="isBusy('settings-open')"
        class="w-full flex items-center gap-2.5 px-3 py-2 rounded-xl text-left transition hover:bg-sky-500/10 cursor-pointer disabled:opacity-50"
        style="color: var(--puq-text);"
        @click="openSettingsModal"
      >
        <Loader2 v-if="isBusy('settings-open')" class="w-4 h-4 shrink-0 animate-spin text-sky-500" />
        <Settings v-else class="w-4 h-4 shrink-0" />
        <span>Settings</span>
      </button>
    </aside>

    <!-- Main Content -->
    <main class="relative flex-1 flex flex-col min-w-0 overflow-hidden">
      <WindowLoaderOverlay :loading="loading" :label="loadingLabel" />
      <div class="flex items-center justify-between px-5 py-3 border-b shrink-0" style="border-color: var(--puq-border);">
        <div class="flex items-center gap-2 font-semibold text-sm">
          <span>{{ navItems.find((i) => i.id === activeSection)?.label }}</span>
          <span v-if="!loading && overview.engine?.state && overview.engine.state !== 'running' && overview.engine.state !== 'unknown'" class="px-2 py-0.5 rounded-full text-[11px] bg-amber-500/20 text-amber-500">
            Docker Engine: {{ overview.engine.state }}
          </span>
        </div>
        <div class="flex items-center gap-2">
          <button
            type="button"
            class="flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border transition cursor-pointer"
            :class="
              dockerActiveCount > 0
                ? 'bg-sky-500/20 border-sky-500/40 text-sky-500 hover:bg-sky-500/30 font-medium'
                : 'hover:border-sky-500'
            "
            :style="dockerActiveCount > 0 ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }"
            @pointerdown.stop
            @click="openTaskMonitor()"
          >
            <Loader2 v-if="dockerActiveCount > 0" class="w-3.5 h-3.5 animate-spin text-sky-500" />
            <Archive v-else class="w-3.5 h-3.5" />
            <span>Task Monitor</span>
            <span
              v-if="dockerActiveCount > 0"
              class="rounded-full bg-sky-500 px-1.5 py-0.5 text-[10px] font-bold text-white leading-none"
            >
              {{ dockerActiveCount }}
            </span>
          </button>
          <button
            type="button"
            :disabled="refreshing || loading"
            class="flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border transition hover:border-sky-500 cursor-pointer disabled:opacity-50"
            style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
            @click="refreshActive()"
          >
            <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': refreshing || loading }" />
            <span>Refresh</span>
          </button>
        </div>
      </div>

      <div v-if="bannerError" class="mx-5 mt-3 px-3.5 py-2 rounded-xl border border-rose-500/40 bg-rose-500/15 text-rose-500 flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 min-w-0">
          <AlertTriangle class="w-4 h-4 shrink-0" />
          <span class="truncate">{{ bannerError }}</span>
        </div>
        <button type="button" class="cursor-pointer shrink-0" @click="bannerError = ''"><X class="w-3.5 h-3.5" /></button>
      </div>
      <div v-if="bannerSuccess" class="mx-5 mt-3 px-3.5 py-2 rounded-xl border border-emerald-500/40 bg-emerald-500/15 text-emerald-500 flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 min-w-0">
          <CheckCircle2 class="w-4 h-4 shrink-0" />
          <span class="truncate">{{ bannerSuccess }}</span>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <button
            v-if="bannerTaskTab"
            type="button"
            class="px-2 py-0.5 rounded-md bg-sky-500/20 text-sky-500 hover:bg-sky-500/30 font-semibold text-[11px] cursor-pointer"
            @pointerdown.stop
            @click="openTaskMonitor(bannerTaskTab)"
          >
            Open Task Monitor
          </button>
          <button type="button" class="cursor-pointer" @click="bannerSuccess = ''; bannerTaskTab = null"><X class="w-3.5 h-3.5" /></button>
        </div>
      </div>

      <div class="flex-1 overflow-y-auto p-5 space-y-4" style="background-color: var(--puq-bg-canvas);">
        <!-- OVERVIEW -->
        <template v-if="activeSection === 'overview'">
          <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
            <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <div class="text-slate-400 font-medium">Compose Projects</div>
              <div class="text-2xl font-bold">{{ overview.projects?.total || 0 }}</div>
              <div class="flex gap-3 text-[11px]">
                <span class="text-emerald-400">Running: {{ overview.projects?.running || 0 }}</span>
                <span class="text-slate-400">Stopped: {{ overview.projects?.stopped || 0 }}</span>
              </div>
            </div>
            <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <div class="text-slate-400 font-medium">User Containers</div>
              <div class="text-2xl font-bold">{{ overview.containers?.total || 0 }}</div>
              <div class="flex gap-3 text-[11px]">
                <span class="text-emerald-400">Running: {{ overview.containers?.running || 0 }}</span>
                <span class="text-slate-400">Stopped: {{ overview.containers?.stopped || 0 }}</span>
                <span v-if="overview.containers?.unhealthy" class="text-rose-400">Unhealthy: {{ overview.containers.unhealthy }}</span>
              </div>
            </div>
            <div class="rounded-2xl border p-4 space-y-2 shadow-sm cursor-pointer hover:border-sky-500/40" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);" @click="activeSection = 'image'">
              <div class="text-slate-400 font-medium">Images</div>
              <div class="text-2xl font-bold">{{ overview.images?.count || 0 }}</div>
              <div class="text-[11px] text-slate-400">Total Size: {{ formatBytes(overview.images?.size_bytes || 0) }}</div>
            </div>
          </div>

          <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <div class="flex justify-between">
                <span class="font-semibold">Total CPU Usage (%)</span>
                <span class="font-mono text-sky-400">{{ (overview.telemetry?.cpu_percent || 0).toFixed(1) }}%</span>
              </div>
              <svg viewBox="0 0 260 60" class="w-full h-16">
                <polyline fill="none" stroke="#38bdf8" stroke-width="2" :points="svgPolyline(cpuHistory, 100)" />
              </svg>
            </div>
            <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <div class="flex justify-between">
                <span class="font-semibold">Total Memory Usage</span>
                <span class="font-mono text-emerald-400">{{ formatBytes(overview.telemetry?.memory_used || 0) }}</span>
              </div>
              <svg viewBox="0 0 260 60" class="w-full h-16">
                <polyline fill="none" stroke="#34d399" stroke-width="2" :points="svgPolyline(memHistory, Math.max(256, ...memHistory))" />
              </svg>
            </div>
          </div>
        </template>

        <!-- PROJECT -->
        <template v-else-if="activeSection === 'project'">
          <div v-if="!selectedProject" class="space-y-3">
            <div class="flex justify-between items-center">
              <p class="text-slate-400">Compose-first stacks stored as standard <code class="font-mono text-sky-300">compose.yaml</code> on disk.</p>
              <button type="button" class="flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer" @click="showCreateProject = true">
                <Plus class="w-4 h-4" /> Create Project
              </button>
            </div>

            <div v-if="projects.length === 0" class="rounded-2xl border p-10 text-center space-y-3" style="border-color: var(--puq-border);">
              <FolderKanban class="w-10 h-10 mx-auto text-slate-500" />
              <div class="text-sm font-semibold">No Compose Projects</div>
              <div class="text-slate-400">Create a single-container or multi-service stack using the Visual Builder or compose.yaml.</div>
            </div>

            <div v-else class="rounded-2xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <table class="w-full text-left">
                <thead class="puq-table-head">
                  <tr>
                    <th class="px-3.5 py-2.5">Status</th>
                    <th class="px-3.5 py-2.5">Name</th>
                    <th class="px-3.5 py-2.5">Path</th>
                    <th class="px-3.5 py-2.5">Containers</th>
                    <th class="px-3.5 py-2.5 text-right">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="p in projects" :key="p.id" class="border-t transition hover:bg-sky-500/5" style="border-color: var(--puq-border);">
                    <td class="px-3.5 py-2.5 whitespace-nowrap">
                      <button
                        v-if="runningOpForProject(p.id)"
                        type="button"
                        class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] bg-sky-500/15 text-sky-500 font-medium cursor-pointer hover:bg-sky-500/25"
                        @pointerdown.stop
                        @click="openTaskMonitor('projects')"
                      >
                        <Loader2 class="w-3 h-3 animate-spin" />
                        <span>{{ runningOpForProject(p.id)!.action }}...</span>
                      </button>
                      <span
                        v-else
                        class="px-2 py-0.5 rounded-full text-[11px] font-medium"
                        :class="p.status === 'running' ? 'bg-emerald-500/15 text-emerald-500' : p.status === 'partial' ? 'bg-amber-500/15 text-amber-500' : ''"
                        :style="p.status === 'running' || p.status === 'partial' ? undefined : { backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' }"
                      >
                        {{ p.status }}
                      </span>
                    </td>
                    <td class="px-3.5 py-2.5 font-semibold text-sky-500 cursor-pointer hover:underline" @click="openProjectDetail(p.id)">{{ p.name }}</td>
                    <td class="px-3.5 py-2.5 font-mono text-[11px] truncate max-w-xs" style="color: var(--puq-text-muted);">{{ p.path }}</td>
                    <td class="px-3.5 py-2.5">{{ p.running_count }} / {{ p.total_count }}</td>
                    <td class="px-3.5 py-2.5 text-right space-x-1.5 whitespace-nowrap">
                      <button
                        type="button"
                        :disabled="Boolean(runningOpForProject(p.id)) || isBusy(`proj-action:${p.id}:up`)"
                        class="inline-flex items-center gap-1 px-2 py-1 rounded bg-emerald-500/15 text-emerald-500 hover:bg-emerald-500/25 cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                        @click="runProjectActionSSE(p.id, p.name, 'up')"
                      >
                        <Loader2 v-if="isBusy(`proj-action:${p.id}:up`) || runningOpForProject(p.id)?.action === 'up'" class="w-3 h-3 animate-spin" />
                        <span>Up</span>
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(runningOpForProject(p.id)) || isBusy(`proj-action:${p.id}:stop`)"
                        class="inline-flex items-center gap-1 px-2 py-1 rounded border hover:border-sky-500 cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                        style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                        @click="runProjectActionSSE(p.id, p.name, 'stop')"
                      >
                        <Loader2 v-if="isBusy(`proj-action:${p.id}:stop`) || runningOpForProject(p.id)?.action === 'stop'" class="w-3 h-3 animate-spin" />
                        <span>Stop</span>
                      </button>
                      <button
                        type="button"
                        :disabled="isBusy(`proj-open:${p.id}`)"
                        class="inline-flex items-center gap-1 px-2 py-1 rounded bg-sky-500/15 text-sky-500 hover:bg-sky-500/25 cursor-pointer disabled:opacity-45"
                        @click="openProjectDetail(p.id)"
                      >
                        <Loader2 v-if="isBusy(`proj-open:${p.id}`)" class="w-3 h-3 animate-spin" />
                        <span>Edit</span>
                      </button>
                      <button
                        type="button"
                        :disabled="isBusy(`proj-del-open:${p.id}`)"
                        class="inline-flex items-center gap-1 px-2 py-1 rounded bg-rose-500/15 text-rose-500 hover:bg-rose-500/25 cursor-pointer disabled:opacity-45"
                        @click="openDeleteProjectModal(p, false)"
                      >
                        <Loader2 v-if="isBusy(`proj-del-open:${p.id}`)" class="w-3 h-3 animate-spin" />
                        <span>Delete</span>
                      </button>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>

          <!-- Project Detail -->
          <div v-else class="space-y-4">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <button type="button" class="px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="selectedProject = null">← Back</button>
                <span class="text-sm font-bold">{{ selectedProject.project.name }}</span>
                <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ selectedProject.project.compose_file }}</span>
              </div>
              <div class="flex flex-wrap items-center gap-1.5">
                <button
                  v-if="runningOpForProject(selectedProject.project.id)"
                  type="button"
                  class="flex items-center gap-1.5 px-2.5 py-1 rounded-lg bg-sky-500/20 border border-sky-500/40 text-sky-500 font-medium cursor-pointer hover:bg-sky-500/30"
                  @pointerdown.stop
                  @click="openTaskMonitor('projects')"
                >
                  <Loader2 class="w-3.5 h-3.5 animate-spin" />
                  <span>Running ({{ runningOpForProject(selectedProject.project.id)!.action }})...</span>
                </button>
                <button
                  type="button"
                  :disabled="Boolean(runningOpForProject(selectedProject.project.id)) || isBusy(`proj-action:${selectedProject.project.id}:up`)"
                  class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg bg-emerald-600 hover:bg-emerald-500 text-white font-medium cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                  @click="runProjectActionSSE(selectedProject.project.id, selectedProject.project.name, 'up')"
                >
                  <Loader2 v-if="isBusy(`proj-action:${selectedProject.project.id}:up`) || runningOpForProject(selectedProject.project.id)?.action === 'up'" class="w-3.5 h-3.5 animate-spin" />
                  <span>Build / Up</span>
                </button>
                <button
                  type="button"
                  :disabled="Boolean(runningOpForProject(selectedProject.project.id)) || isBusy(`proj-action:${selectedProject.project.id}:restart`)"
                  class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="runProjectActionSSE(selectedProject.project.id, selectedProject.project.name, 'restart')"
                >
                  <Loader2 v-if="isBusy(`proj-action:${selectedProject.project.id}:restart`) || runningOpForProject(selectedProject.project.id)?.action === 'restart'" class="w-3.5 h-3.5 animate-spin" />
                  <span>Restart</span>
                </button>
                <button
                  type="button"
                  :disabled="Boolean(runningOpForProject(selectedProject.project.id)) || isBusy(`proj-action:${selectedProject.project.id}:pull`)"
                  class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="runProjectActionSSE(selectedProject.project.id, selectedProject.project.name, 'pull')"
                >
                  <Loader2 v-if="isBusy(`proj-action:${selectedProject.project.id}:pull`) || runningOpForProject(selectedProject.project.id)?.action === 'pull'" class="w-3.5 h-3.5 animate-spin" />
                  <span>Pull</span>
                </button>
                <button
                  type="button"
                  :disabled="Boolean(runningOpForProject(selectedProject.project.id)) || isBusy(`proj-action:${selectedProject.project.id}:down`)"
                  class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="runProjectActionSSE(selectedProject.project.id, selectedProject.project.name, 'down')"
                >
                  <Loader2 v-if="isBusy(`proj-action:${selectedProject.project.id}:down`) || runningOpForProject(selectedProject.project.id)?.action === 'down'" class="w-3.5 h-3.5 animate-spin" />
                  <span>Down</span>
                </button>
                <button
                  type="button"
                  :disabled="isBusy(`proj-export:${selectedProject.project.id}`)"
                  class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-45"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="exportProject(selectedProject.project.id, selectedProject.project.name)"
                >
                  <Loader2 v-if="isBusy(`proj-export:${selectedProject.project.id}`)" class="w-3.5 h-3.5 animate-spin" />
                  <span>Export</span>
                </button>
              </div>
            </div>

            <div class="flex gap-2 border-b pb-2" style="border-color: var(--puq-border);">
              <button v-for="t in (['containers', 'logs', 'visual', 'yaml', 'settings'] as const)" :key="t" type="button"
                class="px-3 py-1.5 rounded-lg capitalize cursor-pointer transition"
                :class="projectTab === t ? 'bg-sky-500/15 text-sky-500 font-semibold' : 'hover:bg-sky-500/10'"
                :style="projectTab === t ? undefined : { color: 'var(--puq-text-muted)' }"
                @click="projectTab = t; if (t === 'logs') loadProjectLogs(selectedProject.project.id, projectLogService)">
                {{ t === 'yaml' ? 'YAML Configurations' : t === 'visual' ? 'Visual Editor' : t }}
              </button>
            </div>

            <div v-if="projectTab === 'containers'">
              <table class="w-full text-left border rounded-xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
                <thead class="puq-table-head">
                  <tr>
                    <th class="px-3 py-2.5">Status</th>
                    <th class="px-3 py-2.5">Container</th>
                    <th class="px-3 py-2.5">Image</th>
                    <th class="px-3 py-2.5">CPU / RAM</th>
                    <th class="px-3 py-2.5">Ports</th>
                    <th class="px-3 py-2.5 text-right">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="c in selectedProject.containers" :key="c.id" class="border-t hover:bg-sky-500/5" style="border-color: var(--puq-border);">
                    <td class="px-3 py-2.5 whitespace-nowrap">
                      <button
                        v-if="runningOpForContainer(c)"
                        type="button"
                        class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] bg-sky-500/15 text-sky-500 font-medium cursor-pointer"
                        @pointerdown.stop
                        @click="openTaskMonitor('projects')"
                      >
                        <Loader2 class="w-3 h-3 animate-spin" />
                        <span>{{ runningOpForContainer(c)!.action }}...</span>
                      </button>
                      <span
                        v-else
                        class="px-2 py-0.5 rounded-full text-[11px] font-medium"
                        :class="c.state === 'running' ? 'bg-emerald-500/15 text-emerald-500' : ''"
                        :style="c.state === 'running' ? undefined : { backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' }"
                      >{{ c.state }}</span>
                    </td>
                    <td class="px-3 py-2.5 font-semibold text-sky-500 cursor-pointer hover:underline" @click="openContainerInSection(c, 'general')">{{ c.name }}</td>
                    <td class="px-3 py-2.5 font-mono text-[11px]">{{ c.image }}</td>
                    <td class="px-3 py-2.5 font-mono text-[11px]">{{ (c.cpu_percent || 0).toFixed(1) }}% · {{ formatBytes(c.memory_used || 0) }}</td>
                    <td class="px-3 py-2.5">
                      <template v-for="(pt, idx) in c.ports" :key="idx">
                        <a
                          v-if="pt.host_port"
                          :href="portLink(pt.host_port)"
                          target="_blank"
                          rel="noopener noreferrer"
                          class="inline-flex items-center gap-0.5 mr-2 text-sky-500 hover:underline"
                        >
                          {{ pt.host_port }}→{{ pt.container_port }} <ExternalLink class="w-3 h-3" />
                        </a>
                        <span
                          v-else
                          class="inline-flex items-center px-1.5 py-0.5 mr-1.5 rounded text-[10px] font-mono"
                          style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
                          title="Internal container port (not published to host)"
                        >
                          {{ pt.container_port }}/{{ pt.protocol || 'tcp' }}
                        </span>
                      </template>
                    </td>
                    <td class="px-3 py-2.5 text-right space-x-1 whitespace-nowrap">
                      <button
                        v-if="c.state !== 'running'"
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:start`)"
                        class="p-1 rounded hover:bg-emerald-500/15 text-emerald-500 cursor-pointer disabled:opacity-45"
                        title="Start"
                        @click="runContainerAction(c.id, 'start', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:start`) || runningOpForContainer(c)?.action === 'start'" class="w-3.5 h-3.5 animate-spin" />
                        <Play v-else class="w-3.5 h-3.5" />
                      </button>
                      <button
                        v-else
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:stop`)"
                        class="p-1 rounded hover:bg-amber-500/15 text-amber-500 cursor-pointer disabled:opacity-45"
                        title="Stop"
                        @click="runContainerAction(c.id, 'stop', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:stop`) || runningOpForContainer(c)?.action === 'stop'" class="w-3.5 h-3.5 animate-spin" />
                        <Square v-else class="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:restart`)"
                        class="p-1 rounded hover:bg-sky-500/15 text-sky-500 cursor-pointer disabled:opacity-45"
                        title="Restart"
                        @click="runContainerAction(c.id, 'restart', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:restart`) || runningOpForContainer(c)?.action === 'restart'" class="w-3.5 h-3.5 animate-spin" />
                        <RotateCw v-else class="w-3.5 h-3.5" />
                      </button>
                      <button type="button" class="p-1 rounded hover:bg-sky-500/15 cursor-pointer" style="color: var(--puq-text-muted);" title="Container Logs" @click="openContainerInSection(c, 'log')"><ScrollText class="w-3.5 h-3.5" /></button>
                      <button v-if="c.state === 'running'" type="button" class="p-1 rounded hover:bg-indigo-500/15 text-indigo-500 cursor-pointer" title="Terminal" @click="terminalTarget = { id: c.id, name: c.name }"><Terminal class="w-3.5 h-3.5" /></button>
                      <button
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:delete`)"
                        class="p-1 rounded hover:bg-rose-500/15 text-rose-500 cursor-pointer disabled:opacity-45"
                        title="Delete"
                        @click="runContainerAction(c.id, 'delete', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:delete`) || runningOpForContainer(c)?.action === 'delete'" class="w-3.5 h-3.5 animate-spin" />
                        <Trash2 v-else class="w-3.5 h-3.5" />
                      </button>
                    </td>
                  </tr>
                  <tr v-if="!selectedProject.containers?.length">
                    <td colspan="6" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">No containers running for this project yet.</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div v-else-if="projectTab === 'logs'" class="space-y-3">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2">
                  <select
                    v-model="projectLogService"
                    class="rounded-lg border px-2.5 py-1.5"
                    style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);"
                    @change="loadProjectLogs(selectedProject.project.id, projectLogService)"
                  >
                    <option value="">All Services</option>
                    <option v-for="s in selectedProject.visual?.services" :key="s.name" :value="s.name">{{ s.name }}</option>
                  </select>
                  <input v-model="projectLogSearch" type="text" placeholder="Filter log lines..." class="rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
                </div>
                <div class="flex items-center gap-2">
                  <button
                    type="button"
                    class="flex items-center gap-1 px-2.5 py-1.5 rounded-lg border cursor-pointer"
                    :class="projectLogsFollow ? 'border-emerald-500/50 bg-emerald-500/15 text-emerald-500' : 'hover:border-sky-500'"
                    :style="projectLogsFollow ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' }"
                    @click="projectLogsFollow = !projectLogsFollow; if (projectLogsFollow) scrollLogToBottom(projectLogPreRef)"
                  >
                    <span>{{ projectLogsFollow ? '● Live Follow' : 'Paused' }}</span>
                  </button>
                  <button
                    v-if="!projectLogsFollow"
                    type="button"
                    class="px-2.5 py-1.5 rounded-lg border border-sky-500/40 text-sky-500 hover:bg-sky-500/10 cursor-pointer"
                    @click="projectLogsFollow = true; scrollLogToBottom(projectLogPreRef)"
                  >
                    ↓ Bottom
                  </button>
                  <button
                    type="button"
                    :disabled="projectLogsLoading"
                    class="flex items-center gap-1 px-3 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-50"
                    style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                    @click="loadProjectLogs(selectedProject.project.id, projectLogService)"
                  >
                    <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': projectLogsLoading }" /> Refresh
                  </button>
                  <button type="button" class="flex items-center gap-1 px-3 py-1.5 rounded-lg border border-sky-500/40 text-sky-500 hover:bg-sky-500/10 cursor-pointer" @click="downloadProjectLogs">
                    <Download class="w-3.5 h-3.5" /> Download .log
                  </button>
                </div>
              </div>
              <pre
                ref="projectLogPreRef"
                class="rounded-xl border p-3.5 font-mono text-[11px] max-h-[55vh] overflow-y-auto whitespace-pre-wrap"
                style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;"
                @scroll="onProjectLogScroll"
              >{{ filteredProjectLogs || 'No log output for this project.' }}</pre>
            </div>

            <div v-else-if="projectTab === 'visual'" class="space-y-3">
              <VisualComposeEditor v-model="visualDraft" :project-name="selectedProject.project.name" :project-path="selectedProject.project.path" />
              <div class="flex flex-wrap items-center justify-end gap-2">
                <button
                  v-if="runningOpForProject(selectedProject.project.id)"
                  type="button"
                  class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-sky-500/15 border border-sky-500/40 text-sky-500 font-medium cursor-pointer hover:bg-sky-500/25"
                  @pointerdown.stop
                  @click="openTaskMonitor('projects')"
                >
                  <Loader2 class="w-3.5 h-3.5 animate-spin" />
                  <span>Task Running ({{ runningOpForProject(selectedProject.project.id)!.action }} {{ runningOpForProject(selectedProject.project.id)!.percent.toFixed(0) }}%) — View</span>
                </button>
                <span v-else-if="projectSavedFlash" class="inline-flex items-center gap-1 text-emerald-500 font-medium">
                  <CheckCircle2 class="w-3.5 h-3.5" /> Saved
                </span>
                <button
                  type="button"
                  :disabled="isBusy('proj-save') || isBusy('proj-redeploy')"
                  class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg border border-sky-500/40 text-sky-500 hover:bg-sky-500/10 font-medium cursor-pointer disabled:opacity-50"
                  @click="saveProjectConfig(true, false)"
                >
                  <Loader2 v-if="isBusy('proj-save')" class="w-3.5 h-3.5 animate-spin" />
                  <span>{{ isBusy('proj-save') ? 'Saving...' : 'Save' }}</span>
                </button>
                <button
                  type="button"
                  :disabled="isBusy('proj-save') || isBusy('proj-redeploy') || Boolean(runningOpForProject(selectedProject.project.id))"
                  class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50"
                  @click="saveProjectConfig(true, true)"
                >
                  <Loader2 v-if="isBusy('proj-redeploy') || Boolean(runningOpForProject(selectedProject.project.id))" class="w-3.5 h-3.5 animate-spin" />
                  <span>{{
                    isBusy('proj-redeploy')
                      ? 'Saving & Queuing...'
                      : runningOpForProject(selectedProject.project.id)
                        ? 'Redeploying...'
                        : 'Save & Redeploy'
                  }}</span>
                </button>
              </div>
            </div>

            <div v-else-if="projectTab === 'yaml'" class="space-y-3">
              <div class="grid grid-cols-1 lg:grid-cols-3 gap-3">
                <div class="lg:col-span-2 space-y-1">
                  <label class="font-semibold" style="color: var(--puq-text-muted);">compose.yaml</label>
                  <textarea v-model="yamlDraft" rows="18" class="w-full rounded-xl border p-3 font-mono text-xs" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;" />
                </div>
                <div class="space-y-1">
                  <label class="font-semibold" style="color: var(--puq-text-muted);">.env (optional)</label>
                  <textarea v-model="envDraft" rows="18" class="w-full rounded-xl border p-3 font-mono text-xs" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;" />
                </div>
              </div>
              <div v-if="yamlValidationMsg" class="text-xs px-3 py-2 rounded-lg border" :class="yamlValidationMsg.startsWith('Error') ? 'border-rose-500/40 text-rose-500 bg-rose-500/10' : 'border-emerald-500/40 text-emerald-500 bg-emerald-500/10'">
                {{ yamlValidationMsg }}
              </div>
              <div class="flex flex-wrap items-center justify-end gap-2">
                <button
                  v-if="runningOpForProject(selectedProject.project.id)"
                  type="button"
                  class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-sky-500/15 border border-sky-500/40 text-sky-500 font-medium cursor-pointer hover:bg-sky-500/25"
                  @pointerdown.stop
                  @click="openTaskMonitor('projects')"
                >
                  <Loader2 class="w-3.5 h-3.5 animate-spin" />
                  <span>Task Running ({{ runningOpForProject(selectedProject.project.id)!.action }} {{ runningOpForProject(selectedProject.project.id)!.percent.toFixed(0) }}%) — View</span>
                </button>
                <span v-else-if="projectSavedFlash" class="inline-flex items-center gap-1 text-emerald-500 font-medium">
                  <CheckCircle2 class="w-3.5 h-3.5" /> Saved
                </span>
                <button
                  type="button"
                  class="px-3 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="yamlDraft = selectedProject.compose_yaml; envDraft = selectedProject.env_text"
                >
                  Reset
                </button>
                <button
                  type="button"
                  :disabled="isBusy('yaml-validate')"
                  class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-emerald-500/40 text-emerald-500 hover:bg-emerald-500/10 cursor-pointer disabled:opacity-50"
                  @click="validateYAML(selectedProject.project.id)"
                >
                  <Loader2 v-if="isBusy('yaml-validate')" class="w-3.5 h-3.5 animate-spin" />
                  <span>{{ isBusy('yaml-validate') ? 'Validating...' : 'Validate' }}</span>
                </button>
                <button
                  type="button"
                  :disabled="isBusy('proj-save') || isBusy('proj-redeploy')"
                  class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg border border-sky-500/40 text-sky-500 hover:bg-sky-500/10 font-medium cursor-pointer disabled:opacity-50"
                  @click="saveProjectConfig(false, false)"
                >
                  <Loader2 v-if="isBusy('proj-save')" class="w-3.5 h-3.5 animate-spin" />
                  <span>{{ isBusy('proj-save') ? 'Saving...' : 'Save' }}</span>
                </button>
                <button
                  type="button"
                  :disabled="isBusy('proj-save') || isBusy('proj-redeploy') || Boolean(runningOpForProject(selectedProject.project.id))"
                  class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50"
                  @click="saveProjectConfig(false, true)"
                >
                  <Loader2 v-if="isBusy('proj-redeploy') || Boolean(runningOpForProject(selectedProject.project.id))" class="w-3.5 h-3.5 animate-spin" />
                  <span>{{
                    isBusy('proj-redeploy')
                      ? 'Saving & Queuing...'
                      : runningOpForProject(selectedProject.project.id)
                        ? 'Redeploying...'
                        : 'Save & Redeploy'
                  }}</span>
                </button>
              </div>
            </div>

            <div v-else class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <div><span style="color: var(--puq-text-muted);">Directory:</span> <span class="font-mono">{{ selectedProject.project.path }}</span></div>
              <div><span style="color: var(--puq-text-muted);">Auto-create missing bind directories:</span> {{ selectedProject.project.auto_create_dirs ? 'Enabled' : 'Disabled' }}</div>
              <div class="pt-2 flex gap-2">
                <button
                  type="button"
                  :disabled="isBusy(`proj-del-open:${selectedProject.project.id}`)"
                  class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-rose-500/15 border border-rose-500/40 text-rose-500 hover:bg-rose-500/25 cursor-pointer disabled:opacity-50"
                  @click="openDeleteProjectModal(selectedProject.project, false)"
                >
                  <Loader2 v-if="isBusy(`proj-del-open:${selectedProject.project.id}`)" class="w-3.5 h-3.5 animate-spin" />
                  <span>Delete Stack Only</span>
                </button>
                <button
                  type="button"
                  :disabled="isBusy(`proj-del-open:${selectedProject.project.id}`)"
                  class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-rose-600 hover:bg-rose-500 text-white cursor-pointer disabled:opacity-50"
                  @click="openDeleteProjectModal(selectedProject.project, true)"
                >
                  <Loader2 v-if="isBusy(`proj-del-open:${selectedProject.project.id}`)" class="w-3.5 h-3.5 animate-spin" />
                  <span>Delete Stack &amp; Files</span>
                </button>
              </div>
            </div>
          </div>
        </template>

        <!-- CONTAINER -->
        <template v-else-if="activeSection === 'container'">
          <div v-if="!selectedContainer" class="space-y-3">
            <div class="flex justify-between items-center">
              <span class="text-slate-400">User-scoped containers (<code class="font-mono">App Center</code> containers are isolated and hidden).</span>
              <button type="button" class="flex items-center gap-1.5 px-3 py-1.5 rounded-xl bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer" @click="activeSection = 'project'; showCreateProject = true">
                <Plus class="w-4 h-4" /> Create Container
              </button>
            </div>
            <div class="rounded-2xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <table class="w-full text-left">
                <thead class="puq-table-head">
                  <tr>
                    <th class="px-3 py-2.5">Status</th>
                    <th class="px-3 py-2.5">Name</th>
                    <th class="px-3 py-2.5">Image</th>
                    <th class="px-3 py-2.5">CPU / RAM</th>
                    <th class="px-3 py-2.5">Ports</th>
                    <th class="px-3 py-2.5 text-right">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="c in containers" :key="c.id" class="border-t hover:bg-sky-500/5" style="border-color: var(--puq-border);">
                    <td class="px-3 py-2.5 whitespace-nowrap">
                      <button
                        v-if="runningOpForContainer(c)"
                        type="button"
                        class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] bg-sky-500/15 text-sky-500 font-medium cursor-pointer"
                        @pointerdown.stop
                        @click="openTaskMonitor('projects')"
                      >
                        <Loader2 class="w-3 h-3 animate-spin" />
                        <span>{{ runningOpForContainer(c)!.action }}...</span>
                      </button>
                      <span
                        v-else
                        class="px-2 py-0.5 rounded-full text-[11px] font-medium"
                        :class="c.state === 'running' ? 'bg-emerald-500/15 text-emerald-500' : ''"
                        :style="c.state === 'running' ? undefined : { backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' }"
                      >{{ c.state }}</span>
                    </td>
                    <td class="px-3 py-2.5 font-semibold text-sky-500 cursor-pointer hover:underline" @click="openContainerDetail(c)">{{ c.name }}</td>
                    <td class="px-3 py-2.5 font-mono text-[11px]">{{ c.image }}</td>
                    <td class="px-3 py-2.5 font-mono text-[11px]">{{ (c.cpu_percent || 0).toFixed(1) }}% · {{ formatBytes(c.memory_used || 0) }}</td>
                    <td class="px-3 py-2.5">
                      <template v-for="(pt, idx) in c.ports" :key="idx">
                        <a
                          v-if="pt.host_port"
                          :href="portLink(pt.host_port)"
                          target="_blank"
                          rel="noopener noreferrer"
                          class="inline-flex items-center gap-0.5 mr-2 text-sky-500 hover:underline"
                        >
                          {{ pt.host_port }} <ExternalLink class="w-3 h-3" />
                        </a>
                        <span
                          v-else
                          class="inline-flex items-center px-1.5 py-0.5 mr-1.5 rounded text-[10px] font-mono"
                          style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
                          title="Internal container port (not published to host)"
                        >
                          {{ pt.container_port }}/{{ pt.protocol || 'tcp' }}
                        </span>
                      </template>
                    </td>
                    <td class="px-3 py-2.5 text-right space-x-1 whitespace-nowrap">
                      <button
                        v-if="c.state !== 'running'"
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:start`)"
                        class="p-1 rounded hover:bg-emerald-500/15 text-emerald-500 cursor-pointer disabled:opacity-45"
                        title="Start"
                        @click="runContainerAction(c.id, 'start', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:start`) || runningOpForContainer(c)?.action === 'start'" class="w-3.5 h-3.5 animate-spin" />
                        <Play v-else class="w-3.5 h-3.5" />
                      </button>
                      <button
                        v-else
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:stop`)"
                        class="p-1 rounded hover:bg-amber-500/15 text-amber-500 cursor-pointer disabled:opacity-45"
                        title="Stop"
                        @click="runContainerAction(c.id, 'stop', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:stop`) || runningOpForContainer(c)?.action === 'stop'" class="w-3.5 h-3.5 animate-spin" />
                        <Square v-else class="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:restart`)"
                        class="p-1 rounded hover:bg-sky-500/15 text-sky-500 cursor-pointer disabled:opacity-45"
                        title="Restart"
                        @click="runContainerAction(c.id, 'restart', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:restart`) || runningOpForContainer(c)?.action === 'restart'" class="w-3.5 h-3.5 animate-spin" />
                        <RotateCw v-else class="w-3.5 h-3.5" />
                      </button>
                      <button v-if="c.state === 'running'" type="button" class="p-1 rounded hover:bg-indigo-500/15 text-indigo-500 cursor-pointer" title="Terminal" @click="terminalTarget = { id: c.id, name: c.name }"><Terminal class="w-3.5 h-3.5" /></button>
                      <button
                        type="button"
                        :disabled="Boolean(runningOpForContainer(c)) || isBusy(`cont:${c.id}:delete`)"
                        class="p-1 rounded hover:bg-rose-500/15 text-rose-500 cursor-pointer disabled:opacity-45"
                        title="Delete"
                        @click="runContainerAction(c.id, 'delete', c.name)"
                      >
                        <Loader2 v-if="isBusy(`cont:${c.id}:delete`) || runningOpForContainer(c)?.action === 'delete'" class="w-3.5 h-3.5 animate-spin" />
                        <Trash2 v-else class="w-3.5 h-3.5" />
                      </button>
                    </td>
                  </tr>
                  <tr v-if="containers.length === 0">
                    <td colspan="6" class="px-3 py-8 text-center" style="color: var(--puq-text-muted);">No user containers found.</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>

          <!-- Container Detail -->
          <div v-else class="space-y-4">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <button type="button" class="px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="selectedContainer = null">← Back</button>
                <span class="text-sm font-bold">{{ selectedContainer.name }}</span>
              </div>
              <div class="flex flex-wrap items-center gap-1.5">
                <button
                  v-if="selectedContainer.state !== 'running'"
                  type="button"
                  :disabled="Boolean(runningOpForContainer(selectedContainer)) || isBusy(`cont:${selectedContainer.id}:start`)"
                  class="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg bg-emerald-600 text-white cursor-pointer disabled:opacity-45"
                  @click="runContainerAction(selectedContainer.id, 'start', selectedContainer.name)"
                >
                  <Loader2 v-if="isBusy(`cont:${selectedContainer.id}:start`) || runningOpForContainer(selectedContainer)?.action === 'start'" class="w-3.5 h-3.5 animate-spin" />
                  <Play v-else class="w-3.5 h-3.5" />
                  <span>Start</span>
                </button>
                <button
                  v-else
                  type="button"
                  :disabled="Boolean(runningOpForContainer(selectedContainer)) || isBusy(`cont:${selectedContainer.id}:stop`)"
                  class="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg border hover:border-amber-500 text-amber-500 cursor-pointer disabled:opacity-45"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);"
                  @click="runContainerAction(selectedContainer.id, 'stop', selectedContainer.name)"
                >
                  <Loader2 v-if="isBusy(`cont:${selectedContainer.id}:stop`) || runningOpForContainer(selectedContainer)?.action === 'stop'" class="w-3.5 h-3.5 animate-spin" />
                  <Square v-else class="w-3.5 h-3.5" />
                  <span>Stop</span>
                </button>
                <button
                  type="button"
                  :disabled="Boolean(runningOpForContainer(selectedContainer)) || isBusy(`cont:${selectedContainer.id}:restart`)"
                  class="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-45"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="runContainerAction(selectedContainer.id, 'restart', selectedContainer.name)"
                >
                  <Loader2 v-if="isBusy(`cont:${selectedContainer.id}:restart`) || runningOpForContainer(selectedContainer)?.action === 'restart'" class="w-3.5 h-3.5 animate-spin" />
                  <RotateCw v-else class="w-3.5 h-3.5" />
                  <span>Restart</span>
                </button>
                <button v-if="selectedContainer.state === 'running'" type="button" class="flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-indigo-600 hover:bg-indigo-500 text-white cursor-pointer" @click="terminalTarget = { id: selectedContainer.id, name: selectedContainer.name }">
                  <Terminal class="w-3.5 h-3.5" /> Open Terminal
                </button>
              </div>
            </div>
            <div class="flex gap-2 border-b pb-2" style="border-color: var(--puq-border);">
              <button type="button" class="px-3 py-1 rounded-lg cursor-pointer transition" :class="containerTab === 'general' ? 'bg-sky-500/15 text-sky-500 font-semibold' : 'hover:bg-sky-500/10'" :style="containerTab === 'general' ? undefined : { color: 'var(--puq-text-muted)' }" @click="containerTab = 'general'">General</button>
              <button type="button" class="px-3 py-1 rounded-lg cursor-pointer transition" :class="containerTab === 'stats' ? 'bg-sky-500/15 text-sky-500 font-semibold' : 'hover:bg-sky-500/10'" :style="containerTab === 'stats' ? undefined : { color: 'var(--puq-text-muted)' }" @click="containerTab = 'stats'; loadContainerStats(selectedContainer.id)">Statistics</button>
              <button type="button" class="px-3 py-1 rounded-lg cursor-pointer transition" :class="containerTab === 'log' ? 'bg-sky-500/15 text-sky-500 font-semibold' : 'hover:bg-sky-500/10'" :style="containerTab === 'log' ? undefined : { color: 'var(--puq-text-muted)' }" @click="containerTab = 'log'; loadContainerLogs(selectedContainer.id)">Log</button>
            </div>

            <div v-if="containerTab === 'general' && containerInspect" class="grid grid-cols-1 md:grid-cols-2 gap-3">
              <div class="rounded-xl border p-3.5 space-y-1.5" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
                <div><span style="color: var(--puq-text-muted);">ID:</span> <span class="font-mono">{{ containerInspect.Id?.slice(0, 12) }}</span></div>
                <div><span style="color: var(--puq-text-muted);">Image:</span> <span class="font-mono">{{ containerInspect.Config?.Image }}</span></div>
                <div><span style="color: var(--puq-text-muted);">Status:</span> {{ containerInspect.State?.Status }}</div>
                <div><span style="color: var(--puq-text-muted);">Restart:</span> {{ containerInspect.HostConfig?.RestartPolicy?.Name }}</div>
              </div>
              <div class="rounded-xl border p-3.5 space-y-1.5" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
                <div class="font-semibold">Mounts</div>
                <div v-for="(m, i) in containerInspect.Mounts" :key="i" class="font-mono text-[11px] truncate">{{ m.Source }} → {{ m.Destination }} ({{ m.RW ? 'rw' : 'ro' }})</div>
              </div>
            </div>

            <div v-else-if="containerTab === 'stats'" class="space-y-3">
              <div v-if="containerStatsLoading && !containerStats" class="flex items-center gap-2 py-6 justify-center" style="color: var(--puq-text-muted);">
                <Loader2 class="w-4 h-4 animate-spin text-sky-500" />
                <span>Loading container statistics...</span>
              </div>
              <template v-else-if="containerStats">
                <div class="grid grid-cols-3 gap-3">
                  <div class="rounded-xl border p-3" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"><div style="color: var(--puq-text-muted);">CPU</div><div class="text-lg font-bold">{{ (containerStats.stats?.cpu_percent || 0).toFixed(2) }}%</div></div>
                  <div class="rounded-xl border p-3" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"><div style="color: var(--puq-text-muted);">RAM</div><div class="text-lg font-bold">{{ formatBytes(containerStats.stats?.memory_bytes || 0) }}</div></div>
                  <div class="rounded-xl border p-3" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"><div style="color: var(--puq-text-muted);">Network RX / TX</div><div class="text-sm font-bold">{{ formatBytes(containerStats.stats?.net_rx_bytes || 0) }} / {{ formatBytes(containerStats.stats?.net_tx_bytes || 0) }}</div></div>
                </div>
                <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
                  <table class="w-full text-left">
                    <thead class="puq-table-head"><tr><th v-for="t in containerStats.processes?.Titles" :key="t" class="px-3 py-2">{{ t }}</th></tr></thead>
                    <tbody><tr v-for="(row, ri) in containerStats.processes?.Processes" :key="ri" class="border-t" style="border-color: var(--puq-border);"><td v-for="(cell, ci) in row" :key="ci" class="px-3 py-1.5 font-mono text-[11px]">{{ cell }}</td></tr></tbody>
                  </table>
                </div>
              </template>
            </div>

            <div v-else-if="containerTab === 'log'" class="space-y-2">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <input v-model="containerLogSearch" type="text" placeholder="Filter logs..." class="w-full max-w-sm rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
                <div class="flex items-center gap-2">
                  <button
                    type="button"
                    class="flex items-center gap-1 px-2.5 py-1.5 rounded-lg border cursor-pointer"
                    :class="containerLogsFollow ? 'border-emerald-500/50 bg-emerald-500/15 text-emerald-500' : 'hover:border-sky-500'"
                    :style="containerLogsFollow ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' }"
                    @click="containerLogsFollow = !containerLogsFollow; if (containerLogsFollow) scrollLogToBottom(containerLogPreRef)"
                  >
                    <span>{{ containerLogsFollow ? '● Live Follow' : 'Paused' }}</span>
                  </button>
                  <button
                    v-if="!containerLogsFollow"
                    type="button"
                    class="px-2.5 py-1.5 rounded-lg border border-sky-500/40 text-sky-500 hover:bg-sky-500/10 cursor-pointer"
                    @click="containerLogsFollow = true; scrollLogToBottom(containerLogPreRef)"
                  >
                    ↓ Bottom
                  </button>
                  <button
                    type="button"
                    :disabled="containerLogsLoading"
                    class="flex items-center gap-1 px-3 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-50"
                    style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                    @click="loadContainerLogs(selectedContainer.id)"
                  >
                    <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': containerLogsLoading }" /> Refresh
                  </button>
                </div>
              </div>
              <pre
                ref="containerLogPreRef"
                class="rounded-xl border p-3 font-mono text-[11px] max-h-96 overflow-y-auto whitespace-pre-wrap"
                style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;"
                @scroll="onContainerLogScroll"
              >{{ filteredContainerLogs || 'No log output.' }}</pre>
            </div>
          </div>
        </template>

        <!-- QUOTA VOLUMES -->
        <template v-else-if="activeSection === 'quota-volumes'">
          <div class="flex flex-wrap justify-between items-center gap-2">
            <span style="color: var(--puq-text-muted);">Quota-enforced NOCOW virtual block disks (<code class="font-mono">df -h</code> inside containers matches exact quota).</span>
            <div class="flex flex-wrap items-center gap-2">
              <button
                type="button"
                :disabled="isBusy('vdisk-trim-all') || isTrimAllRunning"
                class="flex items-center gap-1.5 px-3 py-1.5 rounded-xl border border-emerald-500/40 bg-emerald-500/10 text-emerald-500 hover:bg-emerald-500/20 font-medium cursor-pointer disabled:opacity-50"
                @click="trimAllQuotaVolumes"
              >
                <Loader2 v-if="isBusy('vdisk-trim-all') || isTrimAllRunning" class="w-3.5 h-3.5 animate-spin" />
                <Scissors v-else class="w-3.5 h-3.5" />
                <span>{{ isTrimAllRunning ? 'Trimming All...' : 'TRIM All' }}</span>
              </button>
              <button type="button" class="flex items-center gap-1.5 px-3 py-1.5 rounded-xl border border-sky-500/40 bg-sky-500/10 text-sky-500 hover:bg-sky-500/20 font-medium cursor-pointer" @click="quotaModal = { open: true, mode: 'import', existing: null }">
                <FolderInput class="w-3.5 h-3.5" /> Import Existing Disk
              </button>
              <button type="button" class="flex items-center gap-1.5 px-3 py-1.5 rounded-xl bg-emerald-600 hover:bg-emerald-500 text-white font-semibold cursor-pointer" @click="quotaModal = { open: true, mode: 'create', existing: null }">
                <Plus class="w-4 h-4" /> Create Quota Volume
              </button>
            </div>
          </div>

          <div v-if="dockerTrimTask" class="rounded-2xl border p-4 space-y-3 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div class="font-semibold text-xs">Scheduled Quota Volumes TRIM (fstrim)</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Automatically reclaim unused blocks in sparse virtual disk images on schedule (synced with Task Scheduler).</div>
              </div>
              <label class="flex items-center gap-2 cursor-pointer font-medium">
                <input v-model="dockerTrimDraft.enabled" type="checkbox" class="accent-emerald-500" />
                <span>Enable schedule</span>
              </label>
            </div>
            <div class="flex flex-wrap items-end gap-3">
              <div>
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Frequency</label>
                <select v-model="dockerTrimDraft.frequency" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
                  <option value="daily">Daily</option>
                  <option value="weekly">Weekly</option>
                  <option value="monthly">Monthly</option>
                </select>
              </div>
              <div v-if="dockerTrimDraft.frequency === 'weekly'">
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Day of Week</label>
                <select v-model.number="dockerTrimDraft.weekday" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
                  <option :value="0">Sunday</option>
                  <option :value="1">Monday</option>
                  <option :value="2">Tuesday</option>
                  <option :value="3">Wednesday</option>
                  <option :value="4">Thursday</option>
                  <option :value="5">Friday</option>
                  <option :value="6">Saturday</option>
                </select>
              </div>
              <div v-else-if="dockerTrimDraft.frequency === 'monthly'">
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Day of Month</label>
                <input v-model.number="dockerTrimDraft.day_of_month" type="number" min="1" max="28" class="w-20 rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              </div>
              <div>
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Run Time</label>
                <input v-model="dockerTrimDraft.start_time" type="time" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              </div>
              <button type="button" :disabled="dockerTrimSaving" class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-emerald-600 hover:bg-emerald-500 text-white font-semibold cursor-pointer disabled:opacity-60" @click="saveDockerTrimSchedule">
                <Loader2 v-if="dockerTrimSaving" class="w-3.5 h-3.5 animate-spin" />
                <span>{{ dockerTrimSaving ? 'Saving...' : 'Save Schedule' }}</span>
              </button>
            </div>
            <div v-if="dockerTrimNotice" class="text-[11px] text-emerald-500">{{ dockerTrimNotice }}</div>
          </div>

          <div class="rounded-2xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <table class="w-full text-left">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2.5">Status</th>
                  <th class="px-3 py-2.5">Name &amp; Path</th>
                  <th class="px-3 py-2.5">Project</th>
                  <th class="px-3 py-2.5">Attached Containers</th>
                  <th class="px-3 py-2.5">FS / Mode</th>
                  <th class="px-3 py-2.5">Quota</th>
                  <th class="px-3 py-2.5">Used</th>
                  <th class="px-3 py-2.5">Actual on Pool</th>
                  <th class="px-3 py-2.5 text-right">Actions</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="v in quotaVolumes" :key="v.id" class="border-t" style="border-color: var(--puq-border);">
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <button
                      v-if="runningOpForVDisk(v)"
                      type="button"
                      class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[10px] font-semibold bg-sky-500/15 text-sky-500 cursor-pointer hover:bg-sky-500/25"
                      @pointerdown.stop
                      @click="openTaskMonitor('disks')"
                    >
                      <Loader2 class="w-3 h-3 animate-spin" />
                      <span>{{ runningOpForVDisk(v)!.action }} {{ runningOpForVDisk(v)!.percent.toFixed(0) }}%</span>
                    </button>
                    <span
                      v-else
                      class="px-2 py-0.5 rounded-full text-[10px] font-semibold"
                      :title="v.status_message || v.status"
                      :class="
                        v.status === 'mounted'
                          ? 'bg-emerald-500/15 text-emerald-500'
                          : v.status === 'missing' || v.status === 'orphaned_mount'
                            ? 'bg-rose-500/15 text-rose-500'
                            : 'bg-amber-500/15 text-amber-500'
                      "
                    >
                      {{
                        v.status === 'mounted'
                          ? 'Mounted'
                          : v.status === 'unmounted'
                            ? 'Unmounted'
                            : v.status === 'missing'
                              ? 'Missing (.img)'
                              : v.status === 'orphaned_mount'
                                ? 'Orphaned'
                                : v.status === 'volume_locked'
                                  ? 'Vol Locked'
                                  : v.mounted
                                    ? 'Mounted'
                                    : 'Unmounted'
                      }}
                    </span>
                  </td>
                  <td class="px-3 py-2.5">
                    <div class="font-semibold">{{ v.name }}</div>
                    <div class="font-mono text-[10px] truncate max-w-[200px]" style="color: var(--puq-text-muted);" :title="v.image_path">{{ v.image_path }}</div>
                  </td>
                  <td class="px-3 py-2.5">
                    <button
                      v-if="v.project_name && v.project_name !== 'shared'"
                      type="button"
                      class="px-2 py-0.5 rounded bg-sky-500/15 text-sky-500 hover:bg-sky-500/25 font-medium text-[11px] cursor-pointer"
                      @click="navigateToProject(v.project_id, v.project_name)"
                    >
                      {{ v.project_name }}
                    </button>
                    <span v-else class="px-2 py-0.5 rounded text-[11px]" style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);">{{ v.project_name || 'shared' }}</span>
                  </td>
                  <td class="px-3 py-2.5">
                    <div v-if="v.attached_containers?.length" class="flex flex-wrap gap-1">
                      <span
                        v-for="ac in v.attached_containers"
                        :key="ac.id"
                        class="inline-flex items-center gap-1 px-2 py-0.5 rounded border text-[10px]"
                        style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);"
                      >
                        <span class="w-1.5 h-1.5 rounded-full" :class="ac.state === 'running' ? 'bg-emerald-500' : 'bg-slate-400'" />
                        <span class="font-mono">{{ ac.name }}</span>
                      </span>
                    </div>
                    <span v-else class="text-[11px]" style="color: var(--puq-text-subtle);">Unused</span>
                  </td>
                  <td class="px-3 py-2.5 uppercase">{{ v.fs_type }} · {{ v.provisioning }}</td>
                  <td class="px-3 py-2.5 font-mono">{{ formatBytes(v.quota_bytes) }}</td>
                  <td class="px-3 py-2.5 font-mono">{{ formatBytes(v.used_bytes) }}</td>
                  <td class="px-3 py-2.5 font-mono">{{ formatBytes(v.actual_pool_bytes) }}</td>
                  <td class="px-3 py-2.5 text-right space-x-1 whitespace-nowrap">
                    <button
                      v-if="v.status === 'missing' || v.status === 'orphaned_mount'"
                      type="button"
                      class="px-2 py-1 rounded bg-amber-500/15 text-amber-500 hover:bg-amber-500/25 cursor-pointer"
                      @click="quotaModal = { open: true, mode: 'relink', existing: v }"
                    >
                      Locate .img
                    </button>
                    <button
                      v-else-if="!v.mounted"
                      type="button"
                      :disabled="isBusy(`vdisk-mount:${v.id}`) || Boolean(runningOpForVDisk(v))"
                      class="inline-flex items-center gap-1 px-2 py-1 rounded bg-emerald-500/15 text-emerald-500 hover:bg-emerald-500/25 cursor-pointer disabled:opacity-50"
                      @click="mountQuotaVolume(v.id)"
                    >
                      <Loader2 v-if="isBusy(`vdisk-mount:${v.id}`)" class="w-3 h-3 animate-spin" />
                      <span>{{ isBusy(`vdisk-mount:${v.id}`) ? 'Mounting...' : 'Mount' }}</span>
                    </button>
                    <button
                      v-else
                      type="button"
                      :disabled="isBusy(`vdisk-unmount:${v.id}`) || Boolean(runningOpForVDisk(v))"
                      class="inline-flex items-center gap-1 px-2 py-1 rounded bg-amber-500/15 text-amber-500 hover:bg-amber-500/25 cursor-pointer disabled:opacity-50"
                      @click="unmountQuotaVolume(v.id)"
                    >
                      <Loader2 v-if="isBusy(`vdisk-unmount:${v.id}`)" class="w-3 h-3 animate-spin" />
                      <span>{{ isBusy(`vdisk-unmount:${v.id}`) ? 'Unmounting...' : 'Unmount' }}</span>
                    </button>
                    <button
                      v-if="v.image_exists !== false"
                      type="button"
                      :disabled="isBusy(`vdisk-mount:${v.id}`) || isBusy(`vdisk-unmount:${v.id}`) || Boolean(runningOpForVDisk(v))"
                      class="inline-flex items-center gap-1 px-2 py-1 rounded bg-indigo-500/15 text-indigo-500 hover:bg-indigo-500/25 cursor-pointer disabled:opacity-50"
                      @click="quotaModal = { open: true, mode: 'move', existing: v }"
                    >
                      <Loader2 v-if="runningOpForVDisk(v)?.kind === 'vdisk_move'" class="w-3 h-3 animate-spin" />
                      <span>Move</span>
                    </button>
                    <button
                      v-if="v.mounted && v.image_exists !== false"
                      type="button"
                      :disabled="isBusy(`vdisk-mount:${v.id}`) || isBusy(`vdisk-unmount:${v.id}`) || Boolean(runningOpForVDisk(v))"
                      class="inline-flex items-center gap-1 px-2 py-1 rounded bg-sky-500/15 text-sky-500 hover:bg-sky-500/25 cursor-pointer disabled:opacity-50"
                      @click="quotaModal = { open: true, mode: 'resize', existing: v }"
                    >
                      <Loader2 v-if="runningOpForVDisk(v)?.kind === 'vdisk_resize'" class="w-3 h-3 animate-spin" />
                      <span>Resize</span>
                    </button>
                    <button
                      v-if="v.mounted && v.image_exists !== false"
                      type="button"
                      :disabled="isBusy(`vdisk-trim:${v.id}`) || Boolean(runningOpForVDisk(v))"
                      class="inline-flex items-center gap-1 px-2 py-1 rounded bg-emerald-500/15 text-emerald-500 hover:bg-emerald-500/25 cursor-pointer disabled:opacity-50"
                      @click="trimQuotaVolume(v)"
                    >
                      <Loader2 v-if="isBusy(`vdisk-trim:${v.id}`) || runningOpForVDisk(v)?.kind === 'vdisk_trim'" class="w-3 h-3 animate-spin" />
                      <span>TRIM</span>
                    </button>
                    <button
                      type="button"
                      :disabled="Boolean(runningOpForVDisk(v))"
                      class="px-2 py-1 rounded bg-rose-500/15 text-rose-500 hover:bg-rose-500/25 cursor-pointer disabled:opacity-50"
                      @click="openDeleteQuotaModal(v)"
                    >
                      Delete
                    </button>
                  </td>
                </tr>
                <tr v-if="quotaVolumes.length === 0">
                  <td colspan="9" class="px-3 py-8 text-center" style="color: var(--puq-text-muted);">No quota volumes created yet.</td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>

        <!-- IMAGE -->
        <template v-else-if="activeSection === 'image'">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 flex-1 max-w-md">
              <input v-model="pullImageInput" type="text" placeholder="e.g. nginx:alpine or ghcr.io/org/app:latest" class="flex-1 rounded-lg border px-3 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" @keyup.enter="pullImageSSE(pullImageInput)" />
              <button
                type="button"
                :disabled="isBusy('img-pull') || !pullImageInput.trim()"
                class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-medium cursor-pointer disabled:opacity-50"
                @click="pullImageSSE(pullImageInput)"
              >
                <Loader2 v-if="isBusy('img-pull') || Boolean(runningPullForImage(pullImageInput))" class="w-3.5 h-3.5 animate-spin" />
                <Download v-else class="w-3.5 h-3.5" />
                <span>{{ isBusy('img-pull') ? 'Pulling...' : 'Pull' }}</span>
              </button>
            </div>
            <div class="flex items-center gap-2">
              <input ref="tarInputRef" type="file" accept=".tar,.tar.gz,.tgz" class="hidden" @change="handleTarUpload" />
              <button
                type="button"
                class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer"
                style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                @click="tarInputRef?.click()"
              >
                <Loader2 v-if="dockerTaskStore.activeImports.value.length > 0" class="w-3.5 h-3.5 animate-spin text-emerald-500" />
                <Upload v-else class="w-3.5 h-3.5" />
                <span>Import .tar</span>
              </button>
              <button
                type="button"
                :disabled="isBusy('img-prune') || isImagePruneRunning"
                class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 text-amber-500 hover:bg-amber-500/20 font-medium cursor-pointer disabled:opacity-50"
                @click="pruneImages"
              >
                <Loader2 v-if="isBusy('img-prune') || isImagePruneRunning" class="w-3.5 h-3.5 animate-spin" />
                <span>{{ isImagePruneRunning ? 'Removing...' : 'Remove Unused' }}</span>
              </button>
            </div>
          </div>

          <div v-if="pullProgress.active" class="rounded-xl border p-3 space-y-1.5" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <div class="flex justify-between"><span>Pulling {{ pullProgress.image }} · {{ pullProgress.status }}</span><span>{{ pullProgress.percent }}%</span></div>
            <div class="h-2 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);"><div class="h-full bg-sky-500 transition-all" :style="{ width: pullProgress.percent + '%' }" /></div>
          </div>

          <div v-if="dockerPruneTask" class="rounded-2xl border p-4 space-y-3 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div class="font-semibold text-xs">Scheduled Unused Image Cleanup</div>
                <div class="text-[11px]" style="color: var(--puq-text-muted);">Automatically prune dangling / unused container images on schedule (synced with Task Scheduler).</div>
              </div>
              <label class="flex items-center gap-2 cursor-pointer font-medium">
                <input v-model="dockerPruneDraft.enabled" type="checkbox" class="accent-sky-500" />
                <span>Enable schedule</span>
              </label>
            </div>
            <div class="flex flex-wrap items-end gap-3">
              <div>
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Frequency</label>
                <select v-model="dockerPruneDraft.frequency" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
                  <option value="daily">Daily</option>
                  <option value="weekly">Weekly</option>
                  <option value="monthly">Monthly</option>
                </select>
              </div>
              <div v-if="dockerPruneDraft.frequency === 'weekly'">
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Day of Week</label>
                <select v-model.number="dockerPruneDraft.weekday" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
                  <option :value="0">Sunday</option>
                  <option :value="1">Monday</option>
                  <option :value="2">Tuesday</option>
                  <option :value="3">Wednesday</option>
                  <option :value="4">Thursday</option>
                  <option :value="5">Friday</option>
                  <option :value="6">Saturday</option>
                </select>
              </div>
              <div v-else-if="dockerPruneDraft.frequency === 'monthly'">
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Day of Month</label>
                <input v-model.number="dockerPruneDraft.day_of_month" type="number" min="1" max="28" class="w-20 rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              </div>
              <div>
                <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Run Time</label>
                <input v-model="dockerPruneDraft.start_time" type="time" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              </div>
              <button type="button" :disabled="dockerPruneSaving" class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-60" @click="saveDockerPruneSchedule">
                <Loader2 v-if="dockerPruneSaving" class="w-3.5 h-3.5 animate-spin" />
                <span>{{ dockerPruneSaving ? 'Saving...' : 'Save Schedule' }}</span>
              </button>
            </div>
            <div v-if="dockerPruneNotice" class="text-[11px] text-emerald-500">{{ dockerPruneNotice }}</div>
          </div>

          <div class="rounded-2xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <table class="w-full text-left">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2.5">Status</th>
                  <th class="px-3 py-2.5">Repository</th>
                  <th class="px-3 py-2.5">Tag</th>
                  <th class="px-3 py-2.5">ID</th>
                  <th class="px-3 py-2.5">Size</th>
                  <th class="px-3 py-2.5 text-right">Actions</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="im in images" :key="im.id" class="border-t hover:bg-sky-500/5" style="border-color: var(--puq-border);">
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <span
                      class="px-2 py-0.5 rounded-full text-[10px] font-semibold"
                      :class="im.in_use ? 'bg-emerald-500/15 text-emerald-500' : ''"
                      :style="im.in_use ? undefined : { backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' }"
                    >{{ im.in_use ? 'In Use' : 'Unused' }}</span>
                  </td>
                  <td class="px-3 py-2.5 font-semibold">{{ im.repository }}</td>
                  <td class="px-3 py-2.5 font-mono">{{ im.tag }}</td>
                  <td class="px-3 py-2.5 font-mono" style="color: var(--puq-text-muted);">{{ im.short_id }}</td>
                  <td class="px-3 py-2.5">{{ formatBytes(im.size) }}</td>
                  <td class="px-3 py-2.5 text-right space-x-1.5 whitespace-nowrap">
                    <button
                      type="button"
                      class="px-2 py-1 rounded border hover:border-sky-500 cursor-pointer"
                      style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                      @click="imageDetailsTarget = im"
                    >
                      Details
                    </button>
                    <button
                      type="button"
                      :disabled="isBusy(`img-del:${im.id}`)"
                      class="inline-flex items-center gap-1 px-2 py-1 rounded bg-rose-500/15 text-rose-500 hover:bg-rose-500/25 cursor-pointer disabled:opacity-50"
                      @click="requestDeleteImage(im)"
                    >
                      <Loader2 v-if="isBusy(`img-del:${im.id}`)" class="w-3 h-3 animate-spin" />
                      <span>Delete</span>
                    </button>
                  </td>
                </tr>
                <tr v-if="images.length === 0">
                  <td colspan="6" class="px-3 py-8 text-center" style="color: var(--puq-text-muted);">No user images stored yet.</td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>

        <!-- REGISTRY -->
        <template v-else-if="activeSection === 'registry'">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 flex-1 max-w-md">
              <input v-model="registryQuery" type="text" placeholder="Search Docker Hub..." class="flex-1 rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" @keyup.enter="searchRegistry" />
              <button type="button" :disabled="registrySearching" class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-medium cursor-pointer disabled:opacity-50" @click="searchRegistry">
                <Loader2 v-if="registrySearching" class="w-3.5 h-3.5 animate-spin" />
                <Search v-else class="w-3.5 h-3.5" />
                <span>{{ registrySearching ? 'Searching...' : 'Search' }}</span>
              </button>
            </div>
            <button type="button" class="px-3 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="registryModalError = ''; showRegistrySettings = true">Registry Settings</button>
          </div>

          <div class="rounded-2xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <table class="w-full text-left">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2.5">Image</th>
                  <th class="px-3 py-2.5">Description</th>
                  <th class="px-3 py-2.5">Stars</th>
                  <th class="px-3 py-2.5 text-right">Download</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="r in registryResults" :key="r.name" class="border-t hover:bg-sky-500/5" style="border-color: var(--puq-border);">
                  <td class="px-3 py-2.5 font-semibold">
                    {{ r.name }}
                    <span v-if="r.is_official" class="ml-1.5 px-1.5 py-0.5 rounded bg-sky-500/15 text-sky-500 text-[10px]">Official</span>
                  </td>
                  <td class="px-3 py-2.5 truncate max-w-md" style="color: var(--puq-text-muted);">{{ r.description }}</td>
                  <td class="px-3 py-2.5">★ {{ r.star_count }}</td>
                  <td class="px-3 py-2.5 text-right">
                    <button type="button" class="px-2.5 py-1 rounded bg-sky-600 hover:bg-sky-500 text-white font-medium cursor-pointer" @click="downloadTagModal = { open: true, repo: r.name, tag: 'latest' }">Download</button>
                  </td>
                </tr>
                <tr v-if="registryResults.length === 0">
                  <td colspan="4" class="px-3 py-8 text-center" style="color: var(--puq-text-muted);">
                    {{ registrySearching ? 'Searching registry...' : 'Enter a query and click Search to browse container images.' }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>

        <!-- NETWORK -->
        <template v-else-if="activeSection === 'network'">
          <div class="flex justify-between items-center">
            <span style="color: var(--puq-text-muted);">User-accessible Docker networks (<code class="font-mono">puqapp-*</code> networks are isolated).</span>
            <button type="button" class="flex items-center gap-1.5 px-3 py-1.5 rounded-xl bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer" @click="createNetworkError = ''; showCreateNetwork = true">
              <Plus class="w-4 h-4" /> Add Network
            </button>
          </div>
          <div v-if="networks.length === 0" class="rounded-2xl border p-8 text-center" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong); color: var(--puq-text-muted);">
            No user Docker networks found.
          </div>
          <div v-else class="space-y-2">
            <div v-for="n in networks" :key="n.id" class="rounded-xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
              <div class="flex items-center justify-between px-4 py-2.5 cursor-pointer hover:bg-sky-500/5" @click="expandedNetworks[n.id] = !expandedNetworks[n.id]">
                <div class="flex items-center gap-2">
                  <component :is="expandedNetworks[n.id] ? ChevronDown : ChevronRight" class="w-4 h-4" style="color: var(--puq-text-muted);" />
                  <span class="font-semibold">{{ n.name }}</span>
                  <span class="px-2 py-0.5 rounded text-[10px] font-mono" style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);">{{ n.name === 'none' && n.driver === 'null' ? 'none' : n.driver }}</span>
                  <span v-if="n.internal" class="px-2 py-0.5 rounded bg-amber-500/15 text-amber-500 text-[10px]">internal</span>
                </div>
                <button
                  v-if="!n.system"
                  type="button"
                  :disabled="isBusy(`net-del:${n.id}`)"
                  class="inline-flex items-center gap-1 px-2 py-1 rounded bg-rose-500/15 text-rose-500 hover:bg-rose-500/25 cursor-pointer disabled:opacity-50"
                  @click.stop="requestDeleteNetwork(n)"
                >
                  <Loader2 v-if="isBusy(`net-del:${n.id}`)" class="w-3 h-3 animate-spin" />
                  <span>Delete</span>
                </button>
              </div>
              <div v-if="expandedNetworks[n.id]" class="px-6 py-3 border-t text-[11px] space-y-2.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
                <div class="grid grid-cols-2 sm:grid-cols-4 gap-2">
                  <div><span style="color: var(--puq-text-muted);">Subnet:</span> {{ n.subnet || '—' }}</div>
                  <div><span style="color: var(--puq-text-muted);">Gateway:</span> {{ n.gateway || '—' }}</div>
                  <div><span style="color: var(--puq-text-muted);">IPv6:</span> {{ n.enable_ipv6 ? 'Yes' : 'No' }}</div>
                  <div><span style="color: var(--puq-text-muted);">Masquerade:</span> {{ n.ip_masquerade ? 'Yes' : 'No' }}</div>
                </div>
                <div>
                  <div class="mb-1" style="color: var(--puq-text-muted);">Attached Containers & Projects ({{ n.attached_containers?.length || 0 }}):</div>
                  <div v-if="!n.attached_containers?.length" style="color: var(--puq-text-subtle);">No running containers attached.</div>
                  <div v-else class="flex flex-wrap gap-2">
                    <div v-for="ac in n.attached_containers" :key="ac.id" class="inline-flex items-center gap-2 px-2.5 py-1 rounded-lg border" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
                      <span class="w-1.5 h-1.5 rounded-full" :class="ac.state === 'running' ? 'bg-emerald-500' : 'bg-slate-400'" />
                      <span class="font-medium">{{ ac.name }}</span>
                      <button
                        v-if="ac.project || ac.project_id"
                        type="button"
                        class="px-1.5 py-0.5 rounded bg-sky-500/15 text-sky-500 hover:bg-sky-500/25 cursor-pointer"
                        title="Open Project"
                        @click.stop="navigateToProject(ac.project_id, ac.project)"
                      >
                        Project: {{ ac.project }} →
                      </button>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </template>

        <!-- LOG -->
        <template v-else-if="activeSection === 'log'">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <select v-model="logLevelFilter" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
                <option value="">All Levels</option>
                <option value="INFO">INFO</option>
                <option value="WARN">WARN</option>
                <option value="ERROR">ERROR</option>
              </select>
              <select v-model="logProjectFilter" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
                <option value="">All Projects</option>
                <option v-for="pname in logProjectOptions" :key="pname" :value="pname">{{ pname }}</option>
              </select>
              <input v-model="logSearch" type="text" placeholder="Search logs, project, container..." class="rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
            </div>
            <button
              type="button"
              :disabled="isBusy('logs-clear') || cmLogs.length === 0"
              class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 text-rose-500 hover:bg-rose-500/20 cursor-pointer disabled:opacity-45"
              @click="requestClearLogs"
            >
              <Loader2 v-if="isBusy('logs-clear')" class="w-3.5 h-3.5 animate-spin" />
              <span>Clear</span>
            </button>
          </div>
          <div class="rounded-2xl border overflow-hidden shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
            <table class="w-full text-left">
              <thead class="puq-table-head"><tr><th class="px-3 py-2">Time</th><th class="px-3 py-2">Level</th><th class="px-3 py-2">Project</th><th class="px-3 py-2">Container</th><th class="px-3 py-2">User</th><th class="px-3 py-2">Event</th></tr></thead>
              <tbody>
                <tr v-for="l in filteredCMLogs" :key="l.id" class="border-t hover:bg-sky-500/5" style="border-color: var(--puq-border);">
                  <td class="px-3 py-2 font-mono text-[11px] whitespace-nowrap" style="color: var(--puq-text-muted);">{{ l.time }}</td>
                  <td class="px-3 py-2 whitespace-nowrap">
                    <span class="px-1.5 py-0.5 rounded text-[10px] font-semibold" :class="l.level === 'ERROR' ? 'bg-rose-500/15 text-rose-500' : l.level === 'WARN' ? 'bg-amber-500/15 text-amber-500' : 'bg-sky-500/15 text-sky-500'">{{ l.level }}</span>
                  </td>
                  <td class="px-3 py-2 whitespace-nowrap">
                    <button
                      v-if="l.project"
                      type="button"
                      class="px-2 py-0.5 rounded bg-sky-500/15 text-sky-500 hover:bg-sky-500/25 font-mono text-[11px] cursor-pointer"
                      @click="navigateToProject(undefined, l.project)"
                    >
                      {{ l.project }}
                    </button>
                    <span v-else style="color: var(--puq-text-subtle);">—</span>
                  </td>
                  <td class="px-3 py-2 font-mono text-[11px] whitespace-nowrap" style="color: var(--puq-text-muted);">{{ l.container || '—' }}</td>
                  <td class="px-3 py-2 whitespace-nowrap">{{ l.user }}</td>
                  <td class="px-3 py-2 break-words">{{ l.event }}</td>
                </tr>
                <tr v-if="filteredCMLogs.length === 0">
                  <td colspan="6" class="px-3 py-8 text-center" style="color: var(--puq-text-muted);">No log entries match the current filter.</td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </div>

      <!-- Compact Floating Background Task Pill -->
      <div
        v-if="(latestFloatingDockerTask || latestFloatingDockerImport) && !taskMonitorVisible"
        class="absolute right-4 bottom-4 z-20 w-72 cursor-pointer rounded-xl border p-3 shadow-2xl transition hover:border-sky-500/60"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
        @pointerdown.stop
        @click="openTaskMonitor(latestFloatingDockerImport ? 'images' : 'active')"
      >
        <template v-if="latestFloatingDockerTask">
          <div class="flex items-center justify-between gap-2 text-xs">
            <span class="truncate font-semibold">{{ latestFloatingDockerTask.title }}</span>
            <span class="shrink-0 font-mono text-sky-500">{{ latestFloatingDockerTask.percent.toFixed(0) }}%</span>
          </div>
          <div class="mt-1.5 h-1.5 w-full overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full bg-sky-500 transition-all"
              :style="{ width: `${Math.min(100, Math.max(5, latestFloatingDockerTask.percent)).toFixed(1)}%` }"
            />
          </div>
          <div class="mt-1 flex items-center justify-between text-[11px]" style="color: var(--puq-text-muted);">
            <span class="truncate">{{ latestFloatingDockerTask.phase || 'Running...' }}</span>
            <span class="shrink-0">{{ dockerActiveCount }} active</span>
          </div>
        </template>
        <template v-else-if="latestFloatingDockerImport">
          <div class="flex items-center justify-between gap-2 text-xs">
            <span class="truncate font-semibold">Importing {{ latestFloatingDockerImport.name }}</span>
            <span class="shrink-0 font-mono text-emerald-500">{{ latestFloatingDockerImport.percent.toFixed(0) }}%</span>
          </div>
          <div class="mt-1.5 h-1.5 w-full overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full bg-emerald-500 transition-all"
              :style="{ width: `${Math.min(100, latestFloatingDockerImport.percent).toFixed(1)}%` }"
            />
          </div>
        </template>
      </div>
    </main>

    <!-- Create Project Modal -->
    <div v-if="showCreateProject" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="!isBusy('proj-create') && (showCreateProject = false)">
      <div class="w-full max-w-4xl max-h-[88vh] rounded-2xl border shadow-2xl flex flex-col overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold text-sm">Create Compose Project</span>
          <button type="button" :disabled="isBusy('proj-create')" class="cursor-pointer disabled:opacity-40" style="color: var(--puq-text-muted);" @click="showCreateProject = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-4 overflow-y-auto flex-1">
          <InlineErrorAlert :message="createProjectError || null" />
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Project Name</label>
              <input v-model="createProjName" type="text" :disabled="isBusy('proj-create')" placeholder="e.g. immich-stack" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Storage Location</label>
              <select v-model="createProjPathMode" :disabled="isBusy('proj-create')" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);">
                <option value="default">Default (@puq-docker-user)</option>
                <option value="share">Custom Shared Folder</option>
              </select>
            </div>
            <div v-if="createProjPathMode === 'share'">
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Folder Path</label>
              <div class="flex gap-1.5">
                <input v-model="createProjCustomPath" type="text" :disabled="isBusy('proj-create')" class="flex-1 rounded-lg border px-2.5 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
                <button type="button" :disabled="isBusy('proj-create')" class="px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="showCreateProjDirPicker = true">Browse</button>
              </div>
            </div>
          </div>

          <div class="flex gap-2">
            <button type="button" class="px-3 py-1.5 rounded-lg cursor-pointer transition" :class="createProjMode === 'visual' ? 'bg-sky-500/15 border border-sky-500 text-sky-500 font-semibold' : 'border hover:border-sky-500'" :style="createProjMode === 'visual' ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }" @click="createProjMode = 'visual'">Visual Builder</button>
            <button type="button" class="px-3 py-1.5 rounded-lg cursor-pointer transition" :class="createProjMode === 'yaml' ? 'bg-sky-500/15 border border-sky-500 text-sky-500 font-semibold' : 'border hover:border-sky-500'" :style="createProjMode === 'yaml' ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }" @click="createProjMode = 'yaml'">Upload / Paste compose.yaml</button>
            <button type="button" class="px-3 py-1.5 rounded-lg cursor-pointer transition" :class="createProjMode === 'existing' ? 'bg-sky-500/15 border border-sky-500 text-sky-500 font-semibold' : 'border hover:border-sky-500'" :style="createProjMode === 'existing' ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }" @click="createProjMode = 'existing'; createProjPathMode = 'share'">Use Existing on NAS</button>
          </div>

          <VisualComposeEditor v-if="createProjMode === 'visual'" v-model="createProjVisual" :project-name="createProjName" />
          <div v-else-if="createProjMode === 'yaml'" class="grid grid-cols-1 md:grid-cols-3 gap-3">
            <textarea v-model="createProjYAML" rows="12" class="md:col-span-2 rounded-xl border p-3 font-mono text-xs" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;" />
            <textarea v-model="createProjEnv" rows="12" placeholder="# .env variables" class="rounded-xl border p-3 font-mono text-xs" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;" />
          </div>

          <div class="flex flex-wrap gap-4 pt-1">
            <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="createProjAutoDirs" type="checkbox" /> Auto-create missing bind-mount folders</label>
            <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="createProjStartNow" type="checkbox" /> Build &amp; Start immediately</label>
          </div>
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" :disabled="isBusy('proj-create')" class="px-3 py-1.5 rounded-lg border cursor-pointer disabled:opacity-45" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);" @click="showCreateProject = false">Cancel</button>
          <button type="button" :disabled="isBusy('proj-create')" class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50" @click="submitCreateProject">
            <Loader2 v-if="isBusy('proj-create')" class="w-3.5 h-3.5 animate-spin" />
            <span>{{ isBusy('proj-create') ? 'Creating...' : 'Create Project' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Create Network Modal -->
    <div v-if="showCreateNetwork" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="!isBusy('net-create') && (showCreateNetwork = false)">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold text-sm">Create Docker Network</span>
          <button type="button" :disabled="isBusy('net-create')" class="cursor-pointer disabled:opacity-40" style="color: var(--puq-text-muted);" @click="showCreateNetwork = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3">
          <InlineErrorAlert :message="createNetworkError || null" />
          <input v-model="netForm.name" type="text" placeholder="Network Name" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
          <select v-model="netForm.driver" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);">
            <option value="bridge">bridge</option>
            <option value="macvlan">macvlan</option>
            <option value="ipvlan">ipvlan</option>
          </select>
          <input v-model="netForm.subnet" type="text" placeholder="Subnet (optional, e.g. 172.28.0.0/16)" class="w-full rounded-lg border px-3 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
          <input v-model="netForm.gateway" type="text" placeholder="Gateway (optional)" class="w-full rounded-lg border px-3 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="netForm.internal" type="checkbox" /> Internal network (isolated)</label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="netForm.enable_ipv6" type="checkbox" /> Enable IPv6</label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="netForm.disable_masquerade" type="checkbox" /> Disable IP Masquerade</label>
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" :disabled="isBusy('net-create')" class="px-3 py-1.5 rounded-lg border cursor-pointer disabled:opacity-45" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);" @click="showCreateNetwork = false">Cancel</button>
          <button type="button" :disabled="isBusy('net-create')" class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50" @click="createNetwork">
            <Loader2 v-if="isBusy('net-create')" class="w-3.5 h-3.5 animate-spin" />
            <span>{{ isBusy('net-create') ? 'Creating...' : 'Create' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Registry Tag Download Modal -->
    <div v-if="downloadTagModal.open" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="downloadTagModal.open = false">
      <div class="w-full max-w-sm rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold text-sm truncate">Download {{ downloadTagModal.repo }}</span>
          <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="downloadTagModal.open = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3">
          <input v-model="downloadTagModal.tag" type="text" placeholder="latest" class="w-full rounded-lg border px-3 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" class="px-3 py-1.5 rounded-lg border cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);" @click="downloadTagModal.open = false">Cancel</button>
          <button type="button" class="px-4 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer" @click="downloadTagModal.open = false; activeSection = 'image'; pullImageSSE(`${downloadTagModal.repo}:${downloadTagModal.tag || 'latest'}`)">Download</button>
        </div>
      </div>
    </div>

    <!-- Registry Settings Modal -->
    <div v-if="showRegistrySettings" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="showRegistrySettings = false">
      <div class="w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex justify-between items-center px-5 py-3.5 border-b font-semibold text-sm" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span>Registry Settings</span>
          <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="showRegistrySettings = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3">
          <InlineErrorAlert :message="registryModalError || null" />
          <div class="space-y-1.5 max-h-40 overflow-y-auto">
            <div v-for="r in registries" :key="r.id" class="flex items-center justify-between px-3 py-2 rounded-lg border" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
              <div><span class="font-semibold">{{ r.name }}</span> <span class="font-mono" style="color: var(--puq-text-muted);">{{ r.url }}</span></div>
              <div class="flex items-center gap-2">
                <span v-if="r.active" class="text-emerald-500 font-medium">Active</span>
                <button
                  v-else
                  type="button"
                  :disabled="isBusy(`reg-use:${r.id}`)"
                  class="inline-flex items-center gap-1 text-sky-500 hover:underline cursor-pointer disabled:opacity-50"
                  @click="activateRegistry(r.id)"
                >
                  <Loader2 v-if="isBusy(`reg-use:${r.id}`)" class="w-3 h-3 animate-spin" />
                  <span>Use</span>
                </button>
                <button
                  v-if="!r.built_in"
                  type="button"
                  :disabled="isBusy(`reg-del:${r.id}`)"
                  class="inline-flex items-center gap-1 text-rose-500 hover:underline cursor-pointer disabled:opacity-50"
                  @click="requestDeleteRegistry(r)"
                >
                  <Loader2 v-if="isBusy(`reg-del:${r.id}`)" class="w-3 h-3 animate-spin" />
                  <span>Delete</span>
                </button>
              </div>
            </div>
          </div>
          <div class="border-t pt-3 space-y-2" style="border-color: var(--puq-border);">
            <div class="font-semibold">Add Private Registry / Mirror</div>
            <div class="grid grid-cols-2 gap-2">
              <input v-model="regForm.name" type="text" placeholder="Name" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              <input v-model="regForm.url" type="text" placeholder="https://ghcr.io" class="rounded-lg border px-2.5 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              <input v-model="regForm.username" type="text" placeholder="Username (optional)" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
              <input v-model="regForm.password" type="password" placeholder="Password / Token" class="rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" />
            </div>
            <label class="flex items-center gap-2 cursor-pointer"><input v-model="regForm.trust_ssl" type="checkbox" /> Trust SSL Self-Signed Certificate</label>
            <button
              type="button"
              :disabled="isBusy('reg-save')"
              class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50"
              @click="saveRegistry"
            >
              <Loader2 v-if="isBusy('reg-save')" class="w-3.5 h-3.5 animate-spin" />
              <span>{{ isBusy('reg-save') ? 'Saving...' : 'Save Registry' }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- Settings Modal -->
    <div v-if="showSettingsModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="!isBusy('settings-save') && (showSettingsModal = false)">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold text-sm">Container Manager Global Settings</span>
          <button type="button" :disabled="isBusy('settings-save')" class="cursor-pointer disabled:opacity-40" style="color: var(--puq-text-muted);" @click="showSettingsModal = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3">
          <InlineErrorAlert :message="settingsModalError || null" />
          <div class="grid grid-cols-2 gap-3">
            <div><label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Default Log Driver</label><input v-model="cmSettings.default_log_driver" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" /></div>
            <div><label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Max Log Size</label><input v-model="cmSettings.default_log_max_size" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" /></div>
            <div><label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Max Log Files</label><input v-model="cmSettings.default_log_max_file" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" /></div>
            <div><label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Quota Disk Warn (%)</label><input v-model.number="cmSettings.warn_threshold_pct" type="number" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong);" /></div>
          </div>
          <div class="rounded-xl border p-3 space-y-2 text-[11px]" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);">
            <div class="font-semibold">Scheduled Unused Image Cleanup</div>
            <div style="color: var(--puq-text-muted);">Weekly cron task <code class="font-mono text-sky-500">Unused User Container Images Cleanup</code> runs automatically (configurable in <strong>Control Panel → Task Scheduler</strong>).</div>
            <button
              type="button"
              :disabled="isBusy('img-prune') || isImagePruneRunning"
              class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border border-amber-500/40 bg-amber-500/10 text-amber-500 hover:bg-amber-500/20 cursor-pointer disabled:opacity-50"
              @click="pruneImages"
            >
              <Loader2 v-if="isBusy('img-prune') || isImagePruneRunning" class="w-3 h-3 animate-spin" />
              <span>{{ isImagePruneRunning ? 'Pruning...' : 'Prune Unused Images Now' }}</span>
            </button>
          </div>
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" :disabled="isBusy('settings-save')" class="px-3 py-1.5 rounded-lg border cursor-pointer disabled:opacity-45" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);" @click="showSettingsModal = false">Cancel</button>
          <button type="button" :disabled="isBusy('settings-save')" class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50" @click="saveSettings">
            <Loader2 v-if="isBusy('settings-save')" class="w-3.5 h-3.5 animate-spin" />
            <span>{{ isBusy('settings-save') ? 'Saving...' : 'Save' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Image Details Modal -->
    <div v-if="imageDetailsTarget" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="imageDetailsTarget = null">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold text-sm">{{ imageDetailsTarget.repository }}:{{ imageDetailsTarget.tag }}</span>
          <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="imageDetailsTarget = null"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-2 text-xs">
          <div class="font-mono text-[11px] break-all" style="color: var(--puq-text-muted);">{{ imageDetailsTarget.id }}</div>
          <div>Size: <strong>{{ formatBytes(imageDetailsTarget.size) }}</strong></div>
          <div>Tags: {{ imageDetailsTarget.repo_tags?.join(', ') || 'none' }}</div>
        </div>
        <div class="flex justify-end px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" class="px-3 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer" @click="imageDetailsTarget = null">Close</button>
        </div>
      </div>
    </div>

    <ContainerTerminalModal
      v-if="terminalTarget"
      :container-id="terminalTarget.id"
      :container-name="terminalTarget.name"
      @close="terminalTarget = null"
    />

    <QuotaVolumeModal
      v-if="quotaModal.open"
      :mode="quotaModal.mode"
      :existing="quotaModal.existing"
      :projects="projects"
      @close="quotaModal.open = false"
      @done="quotaModal.open = false; loadQuotaVolumes()"
    />

    <!-- Delete Project Confirmation Modal -->
    <div v-if="deleteProjectModal.open && deleteProjectModal.project" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="!deleteProjectModal.busy && (deleteProjectModal.open = false)">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold text-sm text-rose-500">
            <AlertTriangle class="w-4 h-4" />
            <span>Delete Project: {{ deleteProjectModal.project.name }}</span>
          </div>
          <button type="button" :disabled="deleteProjectModal.busy" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="deleteProjectModal.open = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3.5 text-xs">
          <InlineErrorAlert :message="deleteProjectError || null" />
          <p style="color: var(--puq-text-muted);">
            Containers in this stack will be stopped and removed. Choose what to do with project files and Quota Volumes:
          </p>
          <label class="flex items-center gap-2 cursor-pointer p-2.5 rounded-xl border" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);">
            <input v-model="deleteProjectModal.deleteFiles" type="checkbox" />
            <span>Also delete project files (<code class="font-mono">compose.yaml</code> &amp; <code class="font-mono">.env</code>)</span>
          </label>
          <div v-if="deleteProjectModal.vdisks.length > 0" class="space-y-2">
            <div class="font-semibold" style="color: var(--puq-text-muted);">Associated Quota Volumes (unchecked disks are kept and moved to <code class="font-mono">shared</code>):</div>
            <label
              v-for="vd in deleteProjectModal.vdisks"
              :key="vd.id"
              class="flex items-center justify-between gap-2 p-2.5 rounded-xl border cursor-pointer"
              style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);"
            >
              <div class="flex items-center gap-2 min-w-0">
                <input v-model="deleteProjectModal.deleteVDiskIds" type="checkbox" :value="vd.id" />
                <div class="min-w-0">
                  <div class="font-semibold truncate">Delete disk: {{ vd.name }}</div>
                  <div class="font-mono text-[10px] truncate" style="color: var(--puq-text-muted);">{{ vd.image_path }}</div>
                </div>
              </div>
              <span class="font-mono text-[11px] shrink-0">{{ formatBytes(vd.quota_bytes) }}</span>
            </label>
          </div>
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" :disabled="deleteProjectModal.busy" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="deleteProjectModal.open = false">Cancel</button>
          <button type="button" :disabled="deleteProjectModal.busy" class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-rose-600 hover:bg-rose-500 text-white text-xs font-semibold cursor-pointer disabled:opacity-50" @click="confirmDeleteProject">
            <Loader2 v-if="deleteProjectModal.busy" class="w-3.5 h-3.5 animate-spin" />
            <span>{{ deleteProjectModal.busy ? 'Deleting...' : 'Confirm Delete' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Delete Quota Volume Confirmation Modal -->
    <div v-if="deleteQuotaModal.open && deleteQuotaModal.volume" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="!deleteQuotaModal.busy && (deleteQuotaModal.open = false)">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold text-sm text-rose-500">
            <AlertTriangle class="w-4 h-4" />
            <span>Delete Quota Volume: {{ deleteQuotaModal.volume.name }}</span>
          </div>
          <button type="button" :disabled="deleteQuotaModal.busy" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="deleteQuotaModal.open = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3 text-xs">
          <InlineErrorAlert :message="deleteQuotaError || null" />
          <p style="color: var(--puq-text-muted);">
            Unmounts and removes <strong style="color: var(--puq-text);">{{ deleteQuotaModal.volume.name }}</strong> from Container Manager.
          </p>
          <label
            class="flex items-center gap-2 p-2.5 rounded-xl border"
            :class="deleteQuotaModal.volume.image_exists === false ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'"
            style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);"
          >
            <input v-model="deleteQuotaModal.deleteFile" type="checkbox" :disabled="deleteQuotaModal.volume.image_exists === false" />
            <span>Also delete <code class="font-mono">.img</code> disk file from NAS folder</span>
          </label>
          <div class="font-mono text-[10px] truncate" style="color: var(--puq-text-muted);">{{ deleteQuotaModal.volume.image_path }}</div>
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" :disabled="deleteQuotaModal.busy" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="deleteQuotaModal.open = false">Cancel</button>
          <button type="button" :disabled="deleteQuotaModal.busy" class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-rose-600 hover:bg-rose-500 text-white text-xs font-semibold cursor-pointer disabled:opacity-50" @click="confirmDeleteQuotaVolume">
            <Loader2 v-if="deleteQuotaModal.busy" class="w-3.5 h-3.5 animate-spin" />
            <span>{{ deleteQuotaModal.busy ? 'Deleting...' : 'Delete' }}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Reusable Confirmation Modal -->
    <div v-if="confirmModal.open" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="!confirmModal.busy && (confirmModal.open = false)">
      <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
        <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold text-sm" :class="confirmModal.danger ? 'text-rose-500' : 'text-sky-500'">
            <AlertTriangle class="w-4 h-4" />
            <span>{{ confirmModal.title }}</span>
          </div>
          <button type="button" :disabled="confirmModal.busy" class="cursor-pointer disabled:opacity-40" style="color: var(--puq-text-muted);" @click="confirmModal.open = false"><X class="w-4 h-4" /></button>
        </div>
        <div class="p-5 space-y-3 text-xs">
          <InlineErrorAlert :message="confirmModal.error || null" />
          <p style="color: var(--puq-text-muted);">{{ confirmModal.message }}</p>
        </div>
        <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <button type="button" :disabled="confirmModal.busy" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer disabled:opacity-45" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);" @click="confirmModal.open = false">Cancel</button>
          <button
            type="button"
            :disabled="confirmModal.busy"
            class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg text-white text-xs font-semibold cursor-pointer disabled:opacity-50"
            :class="confirmModal.danger ? 'bg-rose-600 hover:bg-rose-500' : 'bg-sky-600 hover:bg-sky-500'"
            @click="runConfirmModal"
          >
            <Loader2 v-if="confirmModal.busy" class="w-3.5 h-3.5 animate-spin" />
            <span>{{ confirmModal.busy ? 'Working...' : confirmModal.confirmLabel }}</span>
          </button>
        </div>
      </div>
    </div>

    <VolumePickerModal
      v-if="showCreateProjDirPicker"
      mode="directory"
      @close="showCreateProjDirPicker = false"
      @select="(p) => { createProjCustomPath = p.hostPath; showCreateProjDirPicker = false }"
    />
  </div>
</template>
