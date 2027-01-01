<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Activity,
  AlertTriangle,
  Archive,
  Bell,
  Box,
  Cpu,
  Download,
  ExternalLink,
  FolderOpen,
  HardDrive,
  HeartHandshake,
  Info,
  LogOut,
  MinusCircle,
  Package,
  PanelRight,
  Plus,
  Power,
  RefreshCw,
  RotateCcw,
  ScrollText,
  Settings,
  ShieldAlert,
  ShieldCheck,
  Terminal,
  Thermometer,
  Trash2,
  User,
  Users,
  CheckCircle2,
  WifiOff,
  X,
} from 'lucide-vue-next'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'
import DesktopWindow from '../desktop/DesktopWindow.vue'
import { DESKTOP_APPS, getAppDef, useWindowManager } from '../desktop/useWindowManager'
import { useTheme, type ThemeMode } from '../desktop/useTheme'
import { onServerEvent, closeEventSource } from '../desktop/useEventStream'
import { clearToasts, pushToast } from '../desktop/useToastStore'
import { useConnectionWatchdog } from '../desktop/useConnectionWatchdog'
import { useFileTaskStore } from '../desktop/useFileTaskStore'
import { useDockerTaskStore, type DockerTaskFilterTab } from '../desktop/useDockerTaskStore'
import { useVMTaskStore } from '../desktop/useVMTaskStore'
import { useTaskStore } from '../desktop/useTaskStore'
import { useVMDetailWindows } from '../desktop/useVMDetailWindows'
import { PAYPAL_DONATE_URL, PUQ_GITHUB_URL, PUQ_WEBSITE_URL } from '../desktop/links'
import { generateQRCodeDataURL } from '../utils/qrcode'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import {
  deriveServiceHealthOverride,
  deriveStorageHealthTone,
  type ServiceHealthItem,
} from '../desktop/healthStatus'
import type {
  AppId,
  DesktopShortcut,
  FanControllerStatus,
  NotificationItem,
  OnlineUpdateStatus,
  PowerBlockerTask,
  PowerPreflight,
  RuntimeState,
  SensorsSnapshot,
  SessionSummary,
  StorageOverview,
  SystemInfo,
  TelemetrySnapshot,
  UserPreferences,
  VolumeView,
  WidgetKey,
} from '../desktop/types'
import ControlPanelApp from '../apps/ControlPanelApp.vue'
import StorageManagerApp from '../apps/StorageManagerApp.vue'
import ResourceMonitorApp from '../apps/ResourceMonitorApp.vue'
import FileManagerApp from '../apps/FileManagerApp.vue'
import LogCenterApp from '../apps/LogCenterApp.vue'
import AppCenterApp from '../apps/AppCenterApp.vue'
import ContainerManagerApp from '../apps/ContainerManagerApp.vue'
import VirtualMachineManagerApp from '../apps/VirtualMachineManagerApp.vue'
import WebShellApp from '../apps/WebShellApp.vue'
import PlaceholderApp from '../apps/PlaceholderApp.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import PowerStateOverlay from '../components/PowerStateOverlay.vue'
import PersonalModal, { type PersonalTabId } from '../components/PersonalModal.vue'
import NotificationDrawer from '../components/NotificationDrawer.vue'
import NotificationsHistoryModal from '../components/NotificationsHistoryModal.vue'
import AppTrayBar from '../components/AppTrayBar.vue'
import FileTaskMonitor from '../components/FileTaskMonitor.vue'
import ContainerTaskMonitor from '../components/ContainerTaskMonitor.vue'
import VMTaskMonitor from '../components/VMTaskMonitor.vue'
import BaseTaskMonitor from '../components/BaseTaskMonitor.vue'
import VMDetailWindow from '../components/vmm/VMDetailWindow.vue'

const props = defineProps<{ state: RuntimeState }>()
const emit = defineEmits<{ (e: 'refresh'): void; (e: 'auth-expired'): void }>()

const { theme, setTheme } = useTheme()
const vmTaskStore = useVMTaskStore()
const unifiedTaskStore = useTaskStore('all')
const {
  vmWindows,
  closeVMWindow,
  closeAllVMWindows,
  focusVMWindow,
  minimizeVMWindow,
  maximizeVMWindow,
  moveVMWindow,
  resizeVMWindow,
} = useVMDetailWindows()

const {
  windows,
  allocateTopZ,
  openApp: rawOpenApp,
  focusWindow,
  minimizeWindow,
  toggleMaximize,
  closeWindow,
  moveWindow,
  resizeWindow,
  setWindowSection,
} = useWindowManager()

const APP_PERM_KEY: Record<AppId, string> = {
  'control-panel': 'control_panel',
  'storage-manager': 'storage_manager',
  'resource-monitor': 'resource_monitor',
  'file-manager': 'file_manager',
  'app-center': 'app_center',
  'container-manager': 'container_manager',
  'virtual-machine-manager': 'virtual_machine_manager',
  'log-center': 'log_center',
  personal: 'web_ui',
  notifications: 'web_ui',
  'file-tasks': 'file_manager',
  'docker-tasks': 'container_manager',
  'vm-tasks': 'virtual_machine_manager',
  'system-tasks': 'web_ui',
  about: 'web_ui',
  'web-shell': 'ssh',
}

const isAdmin = computed(() =>
  Boolean(props.state.is_admin || props.state.groups?.includes('administrators')),
)

function canUsePerm(permId: string): boolean {
  if (isAdmin.value) return true
  return props.state.effective_app_perms?.[permId] === 'allow'
}

function canUseApp(appId: AppId): boolean {
  if (appId === 'personal' || appId === 'about') return true
  if (appId === 'notifications') return canSeeNotifications.value
  return canUsePerm(APP_PERM_KEY[appId])
}

function openApp(appId: AppId, section?: string) {
  if (!canUseApp(appId)) return
  rawOpenApp(appId, section)
}

function closeDesktopWindow(w: { id: string; appId: AppId }) {
  closeWindow(w.id)
  if (w.appId === 'file-tasks') {
    fileTaskStore.closeMonitor()
  } else if (w.appId === 'docker-tasks') {
    dockerTaskStore.closeMonitor()
  }
}

function toggleFileTaskMonitorWindow() {
  const existing = windows.value.find((w) => w.appId === 'file-tasks')
  if (existing) {
    handleTaskbarClick(existing.id)
    return
  }
  fileTaskStore.openMonitor()
  openApp('file-tasks', fileTaskStore.monitorTab.value)
}

function toggleDockerTaskMonitorWindow() {
  const existing = windows.value.find((w) => w.appId === 'docker-tasks')
  if (existing) {
    handleTaskbarClick(existing.id)
    return
  }
  dockerTaskStore.openMonitor()
  openApp('docker-tasks', dockerTaskStore.monitorFilter.value)
}

const canUseWidgets = computed(() => canUsePerm('widgets'))
const canSeeNotifications = computed(
  () => isAdmin.value || canUsePerm('control_panel') || canUsePerm('storage_manager') || canUsePerm('widgets'),
)
const canFetchTelemetry = computed(
  () =>
    isAdmin.value ||
    canUsePerm('resource_monitor') ||
    canUsePerm('widgets') ||
    canUsePerm('control_panel') ||
    canUsePerm('storage_manager'),
)
const canFetchStorage = computed(
  () =>
    isAdmin.value ||
    canUsePerm('storage_manager') ||
    canUsePerm('widgets') ||
    canUsePerm('control_panel') ||
    canUsePerm('resource_monitor'),
)
const canFetchServices = computed(
  () => isAdmin.value || canUsePerm('control_panel') || canUsePerm('resource_monitor'),
)

const telemetry = ref<TelemetrySnapshot | null>(null)
const history = ref<TelemetrySnapshot[]>([])
const sessions = ref<SessionSummary[]>([])
const sysInfo = ref<SystemInfo | null>(null)
const storageOverview = ref<StorageOverview | null>(null)
const onlineUpdate = ref<OnlineUpdateStatus | null>(null)
interface OutdatedAppTrayItem {
  id: string
  name: string
  installedVersion: string
  latestVersion: string
}
const appUpdatesAvailable = ref<OutdatedAppTrayItem[]>([])
let appUpdatesTimer: number | null = null
let lastAppUpdatesFetchAt = 0
const appUpdatesTooltip = computed(() => {
  const list = appUpdatesAvailable.value
  if (list.length === 0) return ''
  if (list.length === 1) {
    const u = list[0]
    return `App update available: ${u.name} (${u.installedVersion || '?'} -> ${u.latestVersion}) — click to open App Center`
  }
  const preview = list
    .slice(0, 3)
    .map((u) => `${u.name} (${u.installedVersion || '?'} -> ${u.latestVersion})`)
    .join(', ')
  const extra = list.length > 3 ? ` +${list.length - 3} more` : ''
  return `App updates available (${list.length}): ${preview}${extra} — click to open App Center`
})
const storageLoadAttempted = ref(false)
const serverNotifications = ref<NotificationItem[]>([])
const nowTick = ref(Date.now())
const uptimeAnchor = ref<{ baseSec: number; atMs: number } | null>(null)
const liveUptimeSeconds = computed(() => {
  if (!uptimeAnchor.value) return telemetry.value?.uptime_seconds ?? 0
  const delta = Math.max(0, Math.floor((nowTick.value - uptimeAnchor.value.atMs) / 1000))
  return uptimeAnchor.value.baseSec + delta
})

const showMainMenu = ref(false)
const showWidgets = ref(true)
const widgetsZIndex = ref(10)
const showWidgetPicker = ref(false)
const enabledWidgets = ref<Record<string, boolean>>({
  users: true,
  storage: true,
  health: true,
  resources: true,
  thermal: true,
})
const storageFetchError = ref(false)
let storageConsecutiveErrors = 0
let lastStorageFetchAt = 0
const servicesHealth = ref<ServiceHealthItem[]>([])
const servicesFetchError = ref(false)
const thermalSensors = ref<SensorsSnapshot | null>(null)
const fanCtrlStatus = ref<FanControllerStatus | null>(null)

interface AppWidgetItem {
  app_id: string
  app_name: string
  title: string
  status: string
  refresh_sec: number
  data?: Record<string, unknown>
}
const appWidgets = ref<AppWidgetItem[]>([])
const desktopShortcuts = ref<DesktopShortcut[]>([{ app_id: 'control-panel', col: 0, row: 0 }])

const selectedLanNIC = ref('')
const selectedNetMetricNIC = ref('total')
const revokingSessionID = ref<string | null>(null)

const showNotifications = ref(false)
const showUserMenu = ref(false)

const showDonateModal = ref(false)
const donateQrDataUrl = ref('')
const donateQrLoading = ref(false)
const donateQrError = ref('')

async function openDonateModal() {
  showDonateModal.value = true
  if (donateQrDataUrl.value || donateQrLoading.value) return
  donateQrLoading.value = true
  donateQrError.value = ''
  try {
    donateQrDataUrl.value = await generateQRCodeDataURL(PAYPAL_DONATE_URL)
  } catch (err) {
    donateQrError.value = err instanceof Error ? err.message : 'Failed to generate QR code'
  } finally {
    donateQrLoading.value = false
  }
}

function closeDonateModal() {
  showDonateModal.value = false
}
const menuFilter = ref('')

// Personal window initial tab + UserPreferences
const personalInitialTab = ref<PersonalTabId>('account')
const userPrefs = ref<UserPreferences | null>(null)

const desktopWallpaperStyle = computed(() => {
  const p = userPrefs.value
  if (!p?.custom_background) return undefined
  if (p.background_preset === 'custom' && p.background_image_data) {
    let size = 'cover'
    let repeat = 'no-repeat'
    if (p.background_fit === 'fit') size = 'contain'
    else if (p.background_fit === 'stretch') size = '100% 100%'
    else if (p.background_fit === 'center') size = 'auto'
    else if (p.background_fit === 'tile') {
      size = 'auto'
      repeat = 'repeat'
    }
    return {
      backgroundImage: `url("${p.background_image_data}")`,
      backgroundSize: size,
      backgroundPosition: 'center',
      backgroundRepeat: repeat,
    }
  }
  const presets: Record<string, string> = {
    puq: 'radial-gradient(ellipse 65% 55% at 50% 48%, rgba(116, 38, 204, 0.28), transparent 68%), linear-gradient(135deg, #050814 0%, #0f172a 50%, #090d1f 100%)',
    ocean: 'linear-gradient(135deg, #082f49 0%, #0369a1 52%, #0f172a 100%)',
    aurora: 'linear-gradient(135deg, #064e3b 0%, #0e7490 50%, #1e1b4b 100%)',
    slate: 'linear-gradient(135deg, #0f172a 0%, #1e293b 55%, #334155 100%)',
    sunset: 'linear-gradient(135deg, #3b0764 0%, #9a3412 52%, #1e293b 100%)',
  }
  const bg = presets[p.background_preset || '']
  return bg ? { background: bg } : undefined
})

const iconBoxSizeClass = computed(() => (userPrefs.value?.desktop_icon_size === 'small' ? 'h-9 w-9' : 'h-12 w-12'))
const iconGlyphSizeClass = computed(() => (userPrefs.value?.desktop_icon_size === 'small' ? 'h-5 w-5' : 'h-6 w-6'))
const iconLabelStyle = computed(() => ({
  color: userPrefs.value?.icon_text_color || '#ffffff',
}))

// Desktop & Main Menu Context Menu
const contextMenu = ref<{
  x: number
  y: number
  source: 'desktop' | 'menu'
  appId: string
} | null>(null)
const desktopCtxMenu = ref<{ x: number; y: number } | null>(null)
const fileTaskStore = useFileTaskStore()
const dockerTaskStore = useDockerTaskStore()

watch(
  () => [fileTaskStore.monitorOpen.value, fileTaskStore.monitorTab.value, fileTaskStore.focusSeq.value] as const,
  ([isOpen, tab]) => {
    if (isOpen) {
      openApp('file-tasks', tab)
    }
  },
)

watch(
  () => [dockerTaskStore.monitorOpen.value, dockerTaskStore.monitorFilter.value, dockerTaskStore.focusSeq.value] as const,
  ([isOpen, filter]) => {
    if (isOpen) {
      openApp('docker-tasks', filter)
    }
  },
)

function onDesktopRootContextMenu(evt: MouseEvent) {
  const el = evt.target as HTMLElement | null
  if (el?.closest('input, textarea, [contenteditable="true"]')) {
    return
  }
  evt.preventDefault()
  contextMenu.value = null
  desktopCtxMenu.value = null
  if (!el?.closest('header, aside, .puq-themed-surface, [role="dialog"]')) {
    desktopCtxMenu.value = {
      x: Math.min(evt.clientX, window.innerWidth - 220),
      y: Math.min(evt.clientY, window.innerHeight - 250),
    }
  }
}

// Drag-and-drop for desktop shortcuts
const desktopCanvasRef = ref<HTMLElement | null>(null)
const draggingShortcut = ref<{
  appId: string
  startX: number
  startY: number
  origLeft: number
  origTop: number
  curLeft: number
  curTop: number
  moved: boolean
} | null>(null)

// Power confirmation & active reboot/shutdown overlays
const confirmPowerAction = ref<'restart' | 'shutdown' | null>(null)
const powerSending = ref(false)
const powerErr = ref<string | null>(null)
const powerPreflight = ref<PowerPreflight | null>(null)
const powerPreflightLoading = ref(false)
const powerForceAck = ref(false)
const activePowerMode = ref<'restarting' | 'reconnecting' | 'shutting_down' | 'powered_off' | null>(null)
const rebootCountdown = ref(600)
const powerStatusNote = ref('')

const {
  connectionLost,
  checkingNow: watchdogChecking,
  reconnectNote,
  authRequired,
  authReason,
  authNote,
  retryNow: retryConnectionNow,
} = useConnectionWatchdog({
  isPowerOverlayActive: () => activePowerMode.value !== null,
  onReconnected: () => {
    fetchTelemetry()
    fetchSystemAndStorage()
    void fetchNotifications()
  },
})

const redirectingToSignIn = ref(false)

function goToSignIn() {
  if (redirectingToSignIn.value) return
  redirectingToSignIn.value = true
  emit('auth-expired')
}

let lastJobFetchAt = 0

let fastTimer: number | null = null
let tickTimer: number | null = null
let servicesTimer: number | null = null
let servicesInFlight = false
let powerTimer: number | null = null
let powerCountdownTimer: number | null = null
const sseUnsubs: Array<() => void> = []

const GRID_PAD_X = 18
const GRID_PAD_Y = 18
const GRID_CELL_W = 100
const GRID_CELL_H = 104

const APP_ICONS: Record<AppId, typeof Settings> = {
  'control-panel': Settings,
  'storage-manager': HardDrive,
  'resource-monitor': Activity,
  'file-manager': FolderOpen,
  'app-center': Package,
  'container-manager': Box,
  'virtual-machine-manager': Cpu,
  'log-center': ScrollText,
  personal: User,
  notifications: Bell,
  'file-tasks': Archive,
  'docker-tasks': Box,
  'vm-tasks': Cpu,
  'system-tasks': Activity,
  about: Info,
  'web-shell': Terminal,
}

const topWindowID = computed(() => {
  const visible = [
    ...windows.value.filter((w) => !w.minimized).map((w) => ({ id: w.id, zIndex: w.zIndex })),
    ...iframeAppWindows.value.filter((w) => !w.minimized).map((w) => ({ id: w.id, zIndex: w.zIndex })),
    ...vmWindows.filter((w) => !w.minimized).map((w) => ({ id: w.id, zIndex: w.zIndex })),
  ]
  if (visible.length === 0) return ''
  return visible.reduce((a, b) => (a.zIndex > b.zIndex ? a : b)).id
})

const maxWindowZIndex = computed(() => {
  const visible = [
    ...windows.value.filter((w) => !w.minimized).map((w) => w.zIndex),
    ...iframeAppWindows.value.filter((w) => !w.minimized).map((w) => w.zIndex),
  ]
  if (visible.length === 0) return 0
  return Math.max(...visible)
})

const widgetsAreOnTop = computed(() => canUseWidgets.value && showWidgets.value && widgetsZIndex.value > maxWindowZIndex.value)

interface InstalledAppWindowSpec {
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

interface InstalledAppSummary {
  id: string
  name: string
  category: string
  status: string
  has_icon?: boolean
  icon_url?: string
  windows: InstalledAppWindowSpec[]
  window_open_modes?: Record<string, string>
}

interface MenuLauncherEntry {
  id: string
  kind: 'builtin' | 'puqapp'
  title: string
  subtitle: string
  accent?: string
  builtinId?: AppId
  appId?: string
  winId?: string
  path?: string
  iconUrl?: string
  width?: number
  height?: number
  openMode: 'window' | 'new_tab' | 'both'
  effectiveMode: 'window' | 'new_tab'
  running: boolean
}

const installedApps = ref<InstalledAppSummary[]>([])

async function fetchInstalledApps() {
  if (authRequired.value || connectionLost.value || activePowerMode.value !== null) return
  try {
    const res = await fetch('/api/v1/apps', { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as { apps?: InstalledAppSummary[] }
      installedApps.value = data.apps || []
    }
  } catch {
    // Ignore transient failure.
  }
}

const allowedDesktopApps = computed(() =>
  DESKTOP_APPS.filter((a) => a.inMainMenu !== false && canUseApp(a.id)),
)

function canUseAppWindow(appId: string, w: { id: string; role?: string }): boolean {
  if (isAdmin.value) return true
  const perms = props.state.effective_app_perms || {}
  const epKey = `app:${appId}:${w.id}`
  if (perms[epKey] === 'allow') return true
  if (perms[epKey] === 'deny') return false
  const prefix = `app:${appId}:`
  const hasPerWindow = Object.keys(perms).some((k) => k.startsWith(prefix))
  if (!hasPerWindow && w.role !== 'admin') {
    return perms[`app:${appId}`] === 'allow'
  }
  return false
}

const installedMenuEntries = computed<MenuLauncherEntry[]>(() => {
  const out: MenuLauncherEntry[] = []
  for (const app of installedApps.value) {
    for (const w of app.windows || []) {
      if (w.main_menu === false) continue
      const permitted = canUseAppWindow(app.id, w)
      if (!permitted) continue
      const entryId = `puqapp:${app.id}:${w.id}`
      const openMode: 'window' | 'new_tab' | 'both' =
        w.open_mode === 'window' || w.open_mode === 'new_tab' || w.open_mode === 'both' ? w.open_mode : 'both'
      let effectiveMode: 'window' | 'new_tab' = 'window'
      if (openMode === 'window') {
        effectiveMode = 'window'
      } else if (openMode === 'new_tab') {
        effectiveMode = 'new_tab'
      } else {
        const userPref = userPrefs.value?.app_open_modes?.[entryId]
        const adminPref = app.window_open_modes?.[w.id]
        if (userPref === 'window' || userPref === 'new_tab') {
          effectiveMode = userPref
        } else if (adminPref === 'window' || adminPref === 'new_tab') {
          effectiveMode = adminPref
        } else if (w.default_open_mode === 'new_tab') {
          effectiveMode = 'new_tab'
        }
      }
      out.push({
        id: entryId,
        kind: 'puqapp',
        title: w.title || app.name,
        subtitle: w.role === 'admin' ? `${app.category} · Admin` : app.category,
        appId: app.id,
        winId: w.id,
        path: `/app/${app.id}${w.path}`,
        iconUrl: w.icon || app.has_icon ? `/api/v1/apps/${app.id}/icon?window=${encodeURIComponent(w.id)}` : '',
        width: w.default_width,
        height: w.default_height,
        openMode,
        effectiveMode,
        running: app.status === 'running',
      })
    }
  }
  return out
})

const allMenuEntries = computed<MenuLauncherEntry[]>(() => [
  ...allowedDesktopApps.value.map((a) => ({
    id: a.id,
    kind: 'builtin' as const,
    title: a.title,
    subtitle: a.subtitle,
    accent: a.accent,
    builtinId: a.id,
    openMode: 'window' as const,
    effectiveMode: 'window' as const,
    running: true,
  })),
  ...installedMenuEntries.value,
])

const filteredMenuApps = computed(() => {
  const q = menuFilter.value.trim().toLowerCase()
  const base = allMenuEntries.value
  if (!q) return base
  return base.filter((a) => a.title.toLowerCase().includes(q) || a.subtitle.toLowerCase().includes(q))
})

function findMenuEntry(id: string): MenuLauncherEntry | undefined {
  return allMenuEntries.value.find((e) => e.id === id)
}

const visibleDesktopShortcuts = computed(() =>
  desktopShortcuts.value.filter((s) => {
    if (s.app_id.startsWith('puqapp:')) {
      return Boolean(findMenuEntry(s.app_id))
    }
    return canUseApp(s.app_id as AppId)
  }),
)

const shortcutSet = computed(() => new Set(visibleDesktopShortcuts.value.map((s) => s.app_id)))

function formatDeviceRefs(text?: string): string {
  if (!text) return ''
  const disks = storageOverview.value?.disks || []
  return text.replace(/\/dev\/(?:sd[a-z]+|nvme\d+n\d+|vd[a-z]+)(?![0-9p])/g, (match) => {
    const disk = disks.find((d) => d.dev_path === match || d.name === match.slice(5))
    if (!disk) return match
    return disk.bay_number ? `Drive ${disk.bay_number} (${disk.name})` : disk.name
  })
}

const displayNotifications = computed(() =>
  serverNotifications.value.map((item) => ({
    ...item,
    title: formatDeviceRefs(item.title),
    message: formatDeviceRefs(item.message),
    details: formatDeviceRefs(item.details),
  })),
)

const unreadNotificationCount = computed(() => serverNotifications.value.filter((n) => !n.read).length)
const hasErrorOrWarnNotification = computed(() =>
  serverNotifications.value.some((n) => !n.read && (n.severity === 'error' || n.severity === 'warning')),
)

const activeLanNIC = computed(() => {
  const nics = sysInfo.value?.interfaces || []
  if (nics.length === 0) return null
  return nics.find((n) => n.name === selectedLanNIC.value) || nics[0]
})

const lanPrimaryIP = computed(() => {
  const direct = activeLanNIC.value?.ipv4?.[0] || ''
  if (direct) return direct.split('/')[0]
  const nics = sysInfo.value?.interfaces || []
  const withIP = nics.filter((n) => Array.isArray(n.ipv4) && n.ipv4.length > 0)
  const preferred =
    withIP.find((n) => /^(vmbr|br|bond)/i.test(n.name)) ||
    withIP.find((n) => n.name !== 'lo') ||
    withIP[0]
  const ip = preferred?.ipv4?.[0] || ''
  return ip ? ip.split('/')[0] : 'No IP'
})

const WIDGET_ORDER_KEY = 'puqnas.desktop.widgetOrder.v1'
const DEFAULT_WIDGET_ORDER: string[] = ['users', 'storage', 'health', 'resources', 'thermal']
const widgetOrder = ref<string[]>(loadWidgetOrder())
const draggingWidget = ref<string | null>(null)
const widgetDropTarget = ref<{ key: string; position: 'before' | 'after' } | null>(null)

function appWidgetKey(aw: AppWidgetItem): string {
  return `app:${aw.app_id}`
}

function isWidgetEnabled(key: string): boolean {
  return enabledWidgets.value[key] !== false
}

function getWidgetOrder(key: string): number {
  const idx = widgetOrder.value.indexOf(key)
  if (idx >= 0) return idx
  return widgetOrder.value.length + 1
}

function syncAppWidgetsIntoOrder(items: AppWidgetItem[]) {
  const next = [...widgetOrder.value]
  let changed = false
  for (const aw of items) {
    const k = appWidgetKey(aw)
    if (!next.includes(k)) {
      next.push(k)
      changed = true
    }
  }
  if (changed) {
    widgetOrder.value = next
  }
}

function loadWidgetOrder(): string[] {
  try {
    const raw = localStorage.getItem(WIDGET_ORDER_KEY)
    if (!raw) return [...DEFAULT_WIDGET_ORDER]
    const parsed = JSON.parse(raw) as string[]
    if (!Array.isArray(parsed)) return [...DEFAULT_WIDGET_ORDER]
    const valid = parsed.filter(
      (k): k is string =>
        typeof k === 'string' && (DEFAULT_WIDGET_ORDER.includes(k) || k.startsWith('app:')),
    )
    for (const k of DEFAULT_WIDGET_ORDER) {
      if (!valid.includes(k)) valid.push(k)
    }
    return valid
  } catch {
    return [...DEFAULT_WIDGET_ORDER]
  }
}

function onWidgetDragStart(key: string) {
  draggingWidget.value = key
  widgetDropTarget.value = null
}

function onWidgetDragOver(evt: DragEvent, targetKey: string) {
  if (!draggingWidget.value || draggingWidget.value === targetKey) return
  const el = evt.currentTarget as HTMLElement | null
  if (!el) return
  const rect = el.getBoundingClientRect()
  const pos: 'before' | 'after' = evt.clientY < rect.top + rect.height / 2 ? 'before' : 'after'
  widgetDropTarget.value = { key: targetKey, position: pos }
}

function clearWidgetDragState() {
  draggingWidget.value = null
  widgetDropTarget.value = null
}

function onWidgetDrop(targetKey: string) {
  const src = draggingWidget.value
  const pos = widgetDropTarget.value?.key === targetKey ? widgetDropTarget.value.position : 'before'
  clearWidgetDragState()
  if (!src || src === targetKey) return
  const next = [...widgetOrder.value]
  if (!next.includes(src)) next.push(src)
  if (!next.includes(targetKey)) next.push(targetKey)
  const fromIdx = next.indexOf(src)
  if (fromIdx < 0) return
  next.splice(fromIdx, 1)
  const toIdx = next.indexOf(targetKey)
  if (toIdx < 0) return
  const insertAt = pos === 'after' ? toIdx + 1 : toIdx
  next.splice(insertAt, 0, src)
  widgetOrder.value = next
  try {
    localStorage.setItem(WIDGET_ORDER_KEY, JSON.stringify(next))
  } catch {
    // ignore quota errors
  }
  void savePreferences({ widget_order: next } as Partial<UserPreferences>).catch(() => {})
}

const widgetNetSeries = computed(() => {
  const txVals = history.value.map((h) => {
    if (selectedNetMetricNIC.value === 'total') return h.net_tx_bytes_sec
    return h.net_rates.find((n) => n.name === selectedNetMetricNIC.value)?.tx_bytes_sec ?? 0
  })
  const rxVals = history.value.map((h) => {
    if (selectedNetMetricNIC.value === 'total') return h.net_rx_bytes_sec
    return h.net_rates.find((n) => n.name === selectedNetMetricNIC.value)?.rx_bytes_sec ?? 0
  })
  const pad = Math.max(0, 24 - txVals.length)
  const txPad = new Array<number>(pad).fill(0).concat(txVals.slice(-24))
  const rxPad = new Array<number>(pad).fill(0).concat(rxVals.slice(-24))
  const rawMaxKB = Math.max(4, ...txPad.map((v) => v / 1024), ...rxPad.map((v) => v / 1024))
  const niceMaxKB = rawMaxKB <= 12 ? 12 : Math.ceil((rawMaxKB * 1.15) / 4) * 4

  const toPoints = (arr: number[]) =>
    arr
      .map((bytes, i) => {
        const x = ((i / (arr.length - 1)) * 100).toFixed(2)
        const y = (94 - Math.min(1, bytes / 1024 / niceMaxKB) * 84).toFixed(2)
        return `${x},${y}`
      })
      .join(' ')

  return {
    txLine: toPoints(txPad),
    rxLine: toPoints(rxPad),
    ticks: [niceMaxKB, Math.round((niceMaxKB * 2) / 3), Math.round(niceMaxKB / 3), 0],
    curTx: txVals[txVals.length - 1] ?? 0,
    curRx: rxVals[rxVals.length - 1] ?? 0,
  }
})

const hasCrashedPoolOrVolume = computed(() => {
  const ov = storageOverview.value
  if (!ov) return false
  if (ov.pools?.some((p) => p.health_status === 'crashed' || p.state === 'critical')) return true
  if (ov.volumes?.some((v) => v.state === 'critical' || v.pool_health_status === 'crashed' || Boolean(v.read_only))) return true
  return false
})

const storageDisplayState = computed(() => storageOverview.value?.state || storageOverview.value?.health_status || '')

const serviceHealthOverride = computed(() =>
  deriveServiceHealthOverride(servicesHealth.value, servicesFetchError.value),
)

const storageStartingDuringBoot = computed(() => {
  if (storageOverview.value) return false
  if (props.state.startup_initializing) return true
  return servicesHealth.value.some((s) => s.id === 'storage' && (s.state === 'starting' || s.state === 'stopped'))
})

const healthOverallTone = computed<'healthy' | 'syncing' | 'warn' | 'degraded'>(() => {
  if (!isAdmin.value) return 'healthy'
  if (storageStartingDuringBoot.value) return 'syncing'
  const storageTone = deriveStorageHealthTone(
    storageOverview.value,
    storageFetchError.value,
    storageLoadAttempted.value,
    props.state.md0_ro,
  )
  const svcOv = serviceHealthOverride.value
  if (storageTone === 'degraded' || svcOv?.tone === 'degraded') return 'degraded'
  if (storageTone === 'syncing') return 'syncing'
  if (storageTone === 'warn' || svcOv?.tone === 'warn') return 'warn'
  return 'healthy'
})

const healthOverallLabel = computed(() => {
  if (storageStartingDuringBoot.value) {
    return 'Starting Storage…'
  }
  if (storageFetchError.value || (!storageOverview.value && storageLoadAttempted.value)) {
    return 'Storage Unavailable'
  }
  if (storageOverview.value?.pools?.some((p) => p.health_status === 'crashed' || p.state === 'critical')) {
    return 'Storage Crashed'
  }
  if (storageOverview.value?.volumes?.some((v) => Boolean(v.read_only))) {
    return 'Volume Read-Only'
  }
  const st = storageDisplayState.value
  if (st === 'degraded') return 'Degraded'
  if (st === 'critical' || st === 'crashed') return 'Critical'
  if (st === 'synchronizing' || st === 'syncing') return 'Synchronizing'
  if (st === 'scrubbing') return 'Scrubbing'
  if (st === 'defragmenting') return 'Defragmenting'
  if (st === 'resyncing') return 'Resyncing'
  if (st === 'repairing') return 'Repairing'
  if (st === 'replacing') return 'Replacing'
  if (st === 'expanding') return 'Expanding'
  if (st === 'reshaping') return 'Reshaping'
  if (st === 'creating') return 'Creating'
  if (st === 'removing') return 'Removing'
  if (st === 'warning') return 'Attention'
  if (st === 'locked') return 'Locked'
  if (serviceHealthOverride.value) return serviceHealthOverride.value.label
  return !props.state.md0_ro ? 'Attention' : 'Healthy'
})

const healthOverallSummary = computed(() => {
  if (storageStartingDuringBoot.value) {
    return 'Storage service is starting up…'
  }
  if (storageFetchError.value || (!storageOverview.value && storageLoadAttempted.value)) {
    return 'Storage service did not respond or is recovering.'
  }
  if (serviceHealthOverride.value) {
    return serviceHealthOverride.value.summary
  }
  if (healthOverallTone.value === 'healthy') {
    const h = (props.state.hostname || '').trim()
    return h ? `${h} is working well.` : 'Your PUQ-NAS is working well.'
  }
  if (!props.state.md0_ro && (!storageOverview.value?.health_summary || storageOverview.value.health_status === 'healthy')) {
    return 'System partition (md0) is mounted read-write.'
  }
  return storageOverview.value?.health_summary || 'Check system alerts.'
})

function volWidgetStatus(vol: VolumeView): { label: string; textClass: string; badgeClass: string; spinning: boolean; degraded: boolean } {
  const st = vol.state || ''
  if (st === 'critical' || vol.pool_health_status === 'crashed') {
    return { label: 'Critical', textClass: 'text-rose-600', badgeClass: 'bg-rose-500', spinning: false, degraded: true }
  }
  if (st === 'locked' || !vol.mounted) {
    return { label: 'Locked', textClass: 'text-amber-600', badgeClass: 'bg-amber-500', spinning: false, degraded: false }
  }
  if (st === 'expanding') {
    return { label: 'Expanding', textClass: 'text-[#0077e6]', badgeClass: 'bg-[#0077e6]', spinning: true, degraded: false }
  }
  if (st === 'scrubbing') {
    return { label: 'Scrubbing', textClass: 'text-[#0077e6]', badgeClass: 'bg-[#0077e6]', spinning: true, degraded: false }
  }
  if (st === 'defragmenting') {
    return { label: 'Defragmenting', textClass: 'text-[#0077e6]', badgeClass: 'bg-[#0077e6]', spinning: true, degraded: false }
  }
  if (st === 'repairing' || st === 'replacing' || st === 'resyncing' || st === 'synchronizing' || st === 'reshaping' || vol.active_job?.busy) {
    return { label: st === 'replacing' ? 'Replacing' : st === 'repairing' ? 'Repairing' : st === 'resyncing' ? 'Resyncing' : st === 'reshaping' ? 'Reshaping' : 'Syncing', textClass: 'text-[#0077e6]', badgeClass: 'bg-[#0077e6]', spinning: true, degraded: false }
  }
  return { label: 'Healthy', textClass: 'text-emerald-600', badgeClass: 'bg-emerald-500', spinning: false, degraded: false }
}

function formatClockUptime(secs: number): string {
  const s = Math.max(0, Math.floor(secs))
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  const rem = s % 60
  const pad2 = (n: number) => String(n).padStart(2, '0')
  if (d > 0) return `${d}d ${pad2(h)}:${pad2(m)}:${pad2(rem)}`
  return `${pad2(h)}:${pad2(m)}:${pad2(rem)}`
}

function formatSessionDuration(iso: string): string {
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) return '00:00:00'
  return formatClockUptime(Math.max(0, (nowTick.value - ts) / 1000))
}

function formatRateCompact(bytesSec: number): string {
  const kb = bytesSec / 1024
  if (kb >= 1024) return `${(kb / 1024).toFixed(1)} MB/s`
  return `${kb.toFixed(1)} KB/s`
}

function formatBytesGiB(bytes: number): string {
  const gib = 1024 * 1024 * 1024
  if (bytes < gib) return `${Math.round(bytes / (1024 * 1024))} MiB`
  return `${(bytes / gib).toFixed(1)} GiB`
}

async function loadUserPreferences() {
  try {
    const res = await fetch('/api/v1/user/preferences')
    if (!res.ok) return
    const prefs = (await res.json()) as UserPreferences
    userPrefs.value = prefs
    setTheme(prefs.theme === 'dark' ? 'dark' : 'light')
    if (Array.isArray(prefs.desktop_shortcuts)) {
      desktopShortcuts.value = prefs.desktop_shortcuts
    }
    if (prefs.enabled_widgets) {
      enabledWidgets.value = {
        ...prefs.enabled_widgets,
        users: prefs.enabled_widgets.users ?? true,
        storage: prefs.enabled_widgets.storage ?? true,
        health: prefs.enabled_widgets.health ?? true,
        resources: prefs.enabled_widgets.resources ?? true,
        thermal: prefs.enabled_widgets.thermal ?? true,
      }
    }
    const savedOrder = (prefs as UserPreferences & { widget_order?: string[] }).widget_order
    if (Array.isArray(savedOrder) && savedOrder.length > 0) {
      const merged = savedOrder.filter((k) => DEFAULT_WIDGET_ORDER.includes(k) || k.startsWith('app:'))
      for (const k of DEFAULT_WIDGET_ORDER) {
        if (!merged.includes(k)) merged.push(k)
      }
      widgetOrder.value = merged
    }
    showWidgets.value = prefs.show_widgets ?? true
  } catch {
    // Keep defaults if offline.
  }
}

async function savePreferences(overrides?: Partial<UserPreferences>): Promise<void> {
  const base = userPrefs.value || {
    theme: theme.value,
    desktop_shortcuts: desktopShortcuts.value,
    enabled_widgets: enabledWidgets.value,
    show_widgets: showWidgets.value,
  }
  const payload: UserPreferences = {
    ...base,
    ...overrides,
    theme: overrides?.theme ?? base.theme ?? theme.value,
    desktop_shortcuts: overrides?.desktop_shortcuts ?? desktopShortcuts.value,
    enabled_widgets: overrides?.enabled_widgets ?? enabledWidgets.value,
    show_widgets: overrides?.show_widgets ?? showWidgets.value,
  }
  const res = await fetch('/api/v1/user/preferences', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
  if (!res.ok) {
    const errBody = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(errBody.error || `Failed to save preferences (HTTP ${res.status})`)
  }
  const saved = (await res.json()) as UserPreferences
  userPrefs.value = saved
  setTheme(saved.theme === 'dark' ? 'dark' : 'light')
  desktopShortcuts.value = saved.desktop_shortcuts
  enabledWidgets.value = saved.enabled_widgets
  showWidgets.value = saved.show_widgets
}

async function handleThemeChange(next: ThemeMode) {
  setTheme(next)
  await savePreferences({ theme: next })
}

async function handleResetShortcuts() {
  const def: DesktopShortcut[] = canUseApp('control-panel')
    ? [{ app_id: 'control-panel', col: 0, row: 0 }]
    : canUseApp('file-manager')
      ? [{ app_id: 'file-manager', col: 0, row: 0 }]
      : []
  await savePreferences({ desktop_shortcuts: def })
}

let telemetryInFlight = false
let systemStorageInFlight = false
let lastTelemetryAt = 0

async function fetchTelemetry() {
  nowTick.value = Date.now()
  if (!canFetchTelemetry.value || authRequired.value || connectionLost.value || activePowerMode.value !== null) return
  if (telemetryInFlight) return
  telemetryInFlight = true
  try {
    const res = await fetchWithTimeout('/api/v1/system/telemetry', { cache: 'no-store' }, 8000)
    if (!res.ok) return
    const payload = (await res.json()) as {
      telemetry: TelemetrySnapshot
      sessions: SessionSummary[]
    }
    telemetry.value = payload.telemetry
    if (
      typeof payload.telemetry?.uptime_seconds === 'number' &&
      Number.isFinite(payload.telemetry.uptime_seconds) &&
      payload.telemetry.uptime_seconds >= 0
    ) {
      uptimeAnchor.value = { baseSec: payload.telemetry.uptime_seconds, atMs: Date.now() }
    }
    sessions.value = payload.sessions || []
    history.value = [...history.value.slice(-29), payload.telemetry]
  } catch {
    // Transient polling failure.
  } finally {
    telemetryInFlight = false
    lastTelemetryAt = Date.now()
  }
}

async function fetchSystemAndStorage() {
  if (authRequired.value || connectionLost.value || activePowerMode.value !== null) return
  if (!canFetchStorage.value) {
    return
  }
  if (systemStorageInFlight) return
  systemStorageInFlight = true
  try {
    const [infoOutcome, stOutcome] = await Promise.allSettled([
      fetchWithTimeout('/api/v1/system/info', { cache: 'no-store' }, 12000),
      fetchWithTimeout('/api/v1/storage/overview', { cache: 'no-store' }, 12000),
    ])
    if (infoOutcome.status === 'fulfilled' && infoOutcome.value.ok) {
      sysInfo.value = (await infoOutcome.value.json()) as SystemInfo
      if (!selectedLanNIC.value && sysInfo.value.interfaces.length > 0) {
        selectedLanNIC.value = sysInfo.value.interfaces[0].name
      }
    }
    if (stOutcome.status === 'fulfilled' && stOutcome.value.ok) {
      storageOverview.value = (await stOutcome.value.json()) as StorageOverview
      storageFetchError.value = false
      storageConsecutiveErrors = 0
      lastStorageFetchAt = Date.now()
    } else {
      storageConsecutiveErrors += 1
      if (storageOverview.value !== null && storageConsecutiveErrors < 2) {
        storageFetchError.value = false
      } else {
        storageFetchError.value = true
      }
    }
  } catch {
    storageConsecutiveErrors += 1
    if (storageOverview.value === null || storageConsecutiveErrors >= 2) {
      storageFetchError.value = true
    }
  } finally {
    systemStorageInFlight = false
    storageLoadAttempted.value = true
  }
}

async function fetchServicesHealth() {
  if (!canFetchServices.value || authRequired.value || connectionLost.value || activePowerMode.value !== null) return
  if (servicesInFlight) return
  servicesInFlight = true
  try {
    const res = await fetchWithTimeout('/api/v1/services', { cache: 'no-store' }, 4000)
    if (!res.ok) {
      servicesFetchError.value = true
      return
    }
    const body = (await res.json()) as { services?: ServiceHealthItem[] }
    servicesHealth.value = body.services || []
    servicesFetchError.value = false
  } catch {
    servicesFetchError.value = true
  } finally {
    servicesInFlight = false
  }
}

async function fetchNotifications() {
  if (authRequired.value || connectionLost.value || activePowerMode.value !== null) return
  if (!canSeeNotifications.value) {
    serverNotifications.value = []
    return
  }
  try {
    const res = await fetch('/api/v1/notifications')
    if (!res.ok) return
    const payload = (await res.json()) as { items?: NotificationItem[] }
    serverNotifications.value = payload.items || []
  } catch {
    // Ignore transient failure.
  }
}

async function fetchOnlineUpdate() {
  if (!props.state.is_admin || authRequired.value || connectionLost.value || activePowerMode.value !== null) return
  try {
    const res = await fetch('/api/v1/system/update/online')
    if (!res.ok) return
    onlineUpdate.value = (await res.json()) as OnlineUpdateStatus
  } catch {
    // Ignore transient failure.
  }
}

async function fetchAppUpdates() {
  if (!props.state.is_admin || !canUseApp('app-center')) {
    appUpdatesAvailable.value = []
    return
  }
  if (authRequired.value || connectionLost.value || activePowerMode.value !== null || props.state.startup_initializing) return
  try {
    const res = await fetch('/api/v1/apps/catalog', { cache: 'no-store' })
    if (!res.ok) return
    lastAppUpdatesFetchAt = Date.now()
    const body = (await res.json()) as {
      packages?: Array<{
        id: string
        name: string
        version: string
        installed?: boolean
        installed_version?: string
        update_available?: boolean
      }>
    }
    appUpdatesAvailable.value = (body.packages || [])
      .filter((p) => Boolean(p.installed && p.update_available))
      .map((p) => ({
        id: p.id,
        name: p.name || p.id,
        installedVersion: p.installed_version || '',
        latestVersion: p.version || '',
      }))
  } catch {
    // Ignore transient failure.
  }
}

async function openNotificationsDrawer() {
  showNotifications.value = !showNotifications.value
  showUserMenu.value = false
  showMainMenu.value = false
  contextMenu.value = null
  if (showNotifications.value && unreadNotificationCount.value > 0) {
    await fetch('/api/v1/notifications/read', { method: 'POST' }).catch(() => {})
    await fetchNotifications()
  }
}

async function clearAllNotifications() {
  const res = await fetch('/api/v1/notifications', { method: 'DELETE' })
  if (!res.ok) {
    const body = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(body.error || `Failed to clear notifications (HTTP ${res.status})`)
  }
  await fetchNotifications()
}

function refreshAll() {
  fetchSystemAndStorage()
  fetchTelemetry()
  fetchNotifications()
  emit('refresh')
}

async function revokeSession(sess: SessionSummary) {
  if (sess.is_current || revokingSessionID.value) return
  revokingSessionID.value = sess.id
  try {
    const res = await fetch(`/api/v1/auth/sessions/${encodeURIComponent(sess.id)}`, { method: 'DELETE' })
    if (res.ok) {
      await fetchTelemetry()
    }
  } finally {
    revokingSessionID.value = null
  }
}

function launchFromMenu(id: string, forcedMode?: 'window' | 'new_tab', section?: string) {
  showMainMenu.value = false
  contextMenu.value = null
  const entry = findMenuEntry(id)
  if (!entry) {
    openApp(id as AppId, section)
    return
  }
  if (entry.kind === 'builtin' && entry.builtinId) {
    openApp(entry.builtinId, section)
    return
  }
  if (!entry.running) {
    openApp('app-center')
    return
  }
  const mode = forcedMode || entry.effectiveMode
  const appPath = entry.path || `/app/${entry.appId}/`
  if (mode === 'new_tab') {
    window.open(appPath, '_blank', 'noopener')
    return
  }
  openInstalledAppWindow({
    appId: entry.appId || entry.id,
    title: entry.title,
    path: appPath,
    iconUrl: entry.iconUrl,
    openMode: entry.openMode,
    width: entry.width,
    height: entry.height,
  })
}

async function setUserAppOpenMode(entryId: string, mode: 'window' | 'new_tab') {
  const next = { ...(userPrefs.value?.app_open_modes || {}), [entryId]: mode }
  await savePreferences({ app_open_modes: next }).catch(() => {})
}

interface IframeAppWindow {
  id: string
  appId: string
  title: string
  path: string
  iconUrl?: string
  openMode?: 'window' | 'new_tab' | 'both'
  x: number
  y: number
  w: number
  h: number
  zIndex: number
  minimized: boolean
  maximized: boolean
}

const iframeAppWindows = ref<IframeAppWindow[]>([])

function handleTrayLaunchApp(payload: { appId: string; windowId?: string; route?: string; title?: string; iconUrl?: string }) {
  const base = `/app/${encodeURIComponent(payload.appId)}`
  const route = payload.route ? (payload.route.startsWith('/') ? payload.route : `/${payload.route}`) : '/'
  openInstalledAppWindow({
    appId: payload.appId,
    title: payload.title || payload.appId,
    path: `${base}${route}`,
    iconUrl: payload.iconUrl,
  })
}

function openInstalledAppWindow(payload: {
  appId: string
  title: string
  path: string
  iconUrl?: string
  openMode?: 'window' | 'new_tab' | 'both'
  width?: number
  height?: number
}) {
  const existing = iframeAppWindows.value.find((w) => w.appId === payload.appId && w.path === payload.path)
  if (existing) {
    existing.minimized = false
    existing.zIndex = allocateTopZ()
    return
  }
  const offset = iframeAppWindows.value.length * 24
  iframeAppWindows.value.push({
    id: `puqapp-${payload.appId}-${Date.now()}`,
    appId: payload.appId,
    title: payload.title,
    path: payload.path,
    iconUrl: payload.iconUrl,
    openMode: payload.openMode || 'both',
    x: 110 + offset,
    y: 68 + offset,
    w: payload.width || 880,
    h: payload.height || 600,
    zIndex: allocateTopZ(),
    minimized: false,
    maximized: false,
  })
}

function focusIframeAppWindow(id: string) {
  const w = iframeAppWindows.value.find((x) => x.id === id)
  if (w) {
    w.minimized = false
    w.zIndex = allocateTopZ()
  }
}

function closeIframeAppWindow(id: string) {
  iframeAppWindows.value = iframeAppWindows.value.filter((x) => x.id !== id)
}

function bringWidgetsToFront() {
  if (!showWidgets.value) {
    showWidgets.value = true
  }
  widgetsZIndex.value = allocateTopZ()
}

function toggleWidgetsButton() {
  showMainMenu.value = false
  showNotifications.value = false
  showUserMenu.value = false
  if (!showWidgets.value) {
    showWidgets.value = true
    widgetsZIndex.value = allocateTopZ()
    void savePreferences({ show_widgets: true }).catch(() => {})
    return
  }
  if (!widgetsAreOnTop.value && maxWindowZIndex.value > 0) {
    widgetsZIndex.value = allocateTopZ()
    return
  }
  showWidgets.value = false
  void savePreferences({ show_widgets: false }).catch(() => {})
}

function hideWidgetsPanel() {
  showWidgets.value = false
  showWidgetPicker.value = false
  void savePreferences({ show_widgets: false }).catch(() => {})
}

function toggleWidgetItem(key: string) {
  enabledWidgets.value[key] = !isWidgetEnabled(key)
  void savePreferences({ enabled_widgets: { ...enabledWidgets.value } }).catch(() => {})
}

async function fetchThermalSensors() {
  if (!canUseWidgets.value) return
  try {
    const res = await fetch('/api/v1/system/sensors', { cache: 'no-store' })
    if (res.ok) {
      thermalSensors.value = (await res.json()) as SensorsSnapshot
    }
  } catch {
    // Non-fatal.
  }
}

async function fetchAppWidgets() {
  if (!canUseWidgets.value) return
  try {
    const res = await fetch('/api/v1/apps/widgets', { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as { widgets?: AppWidgetItem[] }
      appWidgets.value = data.widgets || []
      syncAppWidgetsIntoOrder(appWidgets.value)
    }
  } catch {
    // Non-fatal.
  }
}

function handleTaskbarClick(winId: string) {
  const w = windows.value.find((item) => item.id === winId)
  if (w) {
    if (!w.minimized && topWindowID.value === w.id && !widgetsAreOnTop.value) {
      minimizeWindow(w.id)
    } else {
      focusWindow(w.id)
    }
    return
  }
  const aw = iframeAppWindows.value.find((item) => item.id === winId)
  if (aw) {
    if (!aw.minimized && topWindowID.value === aw.id && !widgetsAreOnTop.value) {
      aw.minimized = true
    } else {
      focusIframeAppWindow(aw.id)
    }
    return
  }
  const vw = vmWindows.find((item) => item.id === winId)
  if (vw) {
    if (!vw.minimized && topWindowID.value === vw.id && !widgetsAreOnTop.value) {
      minimizeVMWindow(vw.vmUuid)
    } else {
      focusVMWindow(vw.vmUuid, allocateTopZ)
    }
  }
}

function shortcutStyle(sc: DesktopShortcut) {
  if (draggingShortcut.value && draggingShortcut.value.appId === sc.app_id) {
    return {
      left: `${draggingShortcut.value.curLeft}px`,
      top: `${draggingShortcut.value.curTop}px`,
      zIndex: 18,
    }
  }
  return {
    left: `${GRID_PAD_X + sc.col * GRID_CELL_W}px`,
    top: `${GRID_PAD_Y + sc.row * GRID_CELL_H}px`,
    zIndex: 5,
  }
}

function onShortcutPointerDown(evt: PointerEvent, sc: DesktopShortcut) {
  if (evt.button !== 0) return
  contextMenu.value = null
  const origLeft = GRID_PAD_X + sc.col * GRID_CELL_W
  const origTop = GRID_PAD_Y + sc.row * GRID_CELL_H
  draggingShortcut.value = {
    appId: sc.app_id,
    startX: evt.clientX,
    startY: evt.clientY,
    origLeft,
    origTop,
    curLeft: origLeft,
    curTop: origTop,
    moved: false,
  }
  window.addEventListener('pointermove', onShortcutPointerMove)
  window.addEventListener('pointerup', onShortcutPointerUp)
}

function onShortcutPointerMove(evt: PointerEvent) {
  const drag = draggingShortcut.value
  if (!drag) return
  const dx = evt.clientX - drag.startX
  const dy = evt.clientY - drag.startY
  if (!drag.moved && Math.hypot(dx, dy) < 6) return
  drag.moved = true

  const canvas = desktopCanvasRef.value
  const maxW = canvas ? Math.max(120, canvas.clientWidth - GRID_CELL_W) : 900
  const maxH = canvas ? Math.max(120, canvas.clientHeight - GRID_CELL_H) : 600
  drag.curLeft = Math.max(0, Math.min(maxW, drag.origLeft + dx))
  drag.curTop = Math.max(0, Math.min(maxH, drag.origTop + dy))
}

function onShortcutPointerUp() {
  window.removeEventListener('pointermove', onShortcutPointerMove)
  window.removeEventListener('pointerup', onShortcutPointerUp)
  const drag = draggingShortcut.value
  draggingShortcut.value = null
  if (!drag) return

  if (!drag.moved) {
    launchFromMenu(drag.appId)
    return
  }

  const canvas = desktopCanvasRef.value
  const maxCols = canvas ? Math.max(1, Math.floor((canvas.clientWidth - GRID_PAD_X) / GRID_CELL_W)) : 10
  const maxRows = canvas ? Math.max(1, Math.floor((canvas.clientHeight - GRID_PAD_Y) / GRID_CELL_H)) : 6

  let targetCol = Math.max(0, Math.min(maxCols - 1, Math.round((drag.curLeft - GRID_PAD_X) / GRID_CELL_W)))
  let targetRow = Math.max(0, Math.min(maxRows - 1, Math.round((drag.curTop - GRID_PAD_Y) / GRID_CELL_H)))

  const isOccupied = (c: number, r: number) =>
    desktopShortcuts.value.some((item) => item.app_id !== drag.appId && item.col === c && item.row === r)

  if (isOccupied(targetCol, targetRow)) {
    outer: for (let c = 0; c < maxCols; c++) {
      for (let r = 0; r < maxRows; r++) {
        if (!isOccupied(c, r)) {
          targetCol = c
          targetRow = r
          break outer
        }
      }
    }
  }

  const updated = desktopShortcuts.value.map((item) =>
    item.app_id === drag.appId ? { ...item, col: targetCol, row: targetRow } : item,
  )
  desktopShortcuts.value = updated
  void savePreferences({ desktop_shortcuts: updated }).catch(() => {})
}

function openShortcutContextMenu(evt: MouseEvent, source: 'desktop' | 'menu', appId: string) {
  contextMenu.value = {
    x: Math.min(evt.clientX, window.innerWidth - 220),
    y: Math.min(evt.clientY, window.innerHeight - 180),
    source,
    appId,
  }
}

async function addShortcutToDesktop(appId: string) {
  contextMenu.value = null
  if (shortcutSet.value.has(appId)) return
  const canvas = desktopCanvasRef.value
  const maxRows = canvas ? Math.max(4, Math.floor((canvas.clientHeight - GRID_PAD_Y) / GRID_CELL_H)) : 6
  const isOccupied = (c: number, r: number) => desktopShortcuts.value.some((s) => s.col === c && s.row === r)
  let freeCol = 0
  let freeRow = 0
  outer: for (let c = 0; c < 16; c++) {
    for (let r = 0; r < maxRows; r++) {
      if (!isOccupied(c, r)) {
        freeCol = c
        freeRow = r
        break outer
      }
    }
  }
  const updated = [...desktopShortcuts.value, { app_id: appId, col: freeCol, row: freeRow }]
  desktopShortcuts.value = updated
  await savePreferences({ desktop_shortcuts: updated }).catch(() => {})
}

async function removeShortcutFromDesktop(appId: string) {
  contextMenu.value = null
  const updated = desktopShortcuts.value.filter((s) => s.app_id !== appId)
  desktopShortcuts.value = updated
  await savePreferences({ desktop_shortcuts: updated }).catch(() => {})
}

function teardownDesktopSession() {
  fileTaskStore.stopPolling()
  dockerTaskStore.stopPolling()
  vmTaskStore.stopStream(true)
  unifiedTaskStore.stopTaskStream()
  unifiedTaskStore.resetTaskStore()
  closeAllVMWindows()
  closeEventSource()
  clearToasts()
}

async function signOut() {
  showUserMenu.value = false
  teardownDesktopSession()
  await fetch('/api/v1/auth/logout', { method: 'POST' })
  emit('refresh')
}

function openPersonal(tab: PersonalTabId = 'account') {
  showUserMenu.value = false
  personalInitialTab.value = tab
  openApp('personal', tab)
}

async function requestPowerConfirm(action: 'restart' | 'shutdown') {
  if (!isAdmin.value) return
  showUserMenu.value = false
  powerErr.value = null
  powerForceAck.value = false
  powerPreflight.value = null
  confirmPowerAction.value = action
  powerPreflightLoading.value = true
  try {
    const res = await fetch('/api/v1/system/power/preflight', { cache: 'no-store' })
    if (res.ok) {
      powerPreflight.value = (await res.json()) as PowerPreflight
    }
  } catch {
    // Keep confirmation open even if preflight failed transiently.
  } finally {
    powerPreflightLoading.value = false
  }
}

async function probeHealth(timeoutMs = 2000): Promise<{ ok: boolean; bootID?: string }> {
  const ctrl = new AbortController()
  const tid = window.setTimeout(() => ctrl.abort(), timeoutMs)
  try {
    const res = await fetch('/healthz', { cache: 'no-store', signal: ctrl.signal })
    if (!res.ok) return { ok: false }
    const data = (await res.json()) as { status?: string; boot_id?: string }
    return { ok: data.status === 'ok', bootID: data.boot_id }
  } catch {
    return { ok: false }
  } finally {
    window.clearTimeout(tid)
  }
}

function clearPowerTimers() {
  if (powerTimer !== null) {
    window.clearInterval(powerTimer)
    powerTimer = null
  }
  if (powerCountdownTimer !== null) {
    window.clearInterval(powerCountdownTimer)
    powerCountdownTimer = null
  }
}

async function executePowerAction() {
  const action = confirmPowerAction.value
  if (!action || powerSending.value) return
  if ((powerPreflight.value?.critical_tasks.length ?? 0) > 0 && !powerForceAck.value) return
  powerErr.value = null
  powerSending.value = true

  try {
    const reqInit: RequestInit = {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ force: powerForceAck.value }),
    }
    if (action === 'restart') {
      const preHealth = await probeHealth(2000)
      const initialBootID = preHealth.bootID || ''
      const res = await fetch('/api/v1/system/reboot', reqInit)
      if (!res.ok) {
        const body = (await res.json().catch(() => ({}))) as {
          error?: string
          critical_tasks?: PowerBlockerTask[]
          warning_tasks?: PowerBlockerTask[]
        }
        if (body.critical_tasks || body.warning_tasks) {
          powerPreflight.value = {
            can_power_action: (body.critical_tasks?.length ?? 0) === 0,
            critical_tasks: body.critical_tasks || [],
            warning_tasks: body.warning_tasks || [],
          }
        }
        throw new Error(body.error || `Restart HTTP ${res.status}`)
      }
      confirmPowerAction.value = null
      activePowerMode.value = 'restarting'
      rebootCountdown.value = 600
      powerStatusNote.value = 'Waiting for system reboot...'

      let sawOffline = false
      let elapsed = 0
      clearPowerTimers()
      powerCountdownTimer = window.setInterval(() => {
        if (rebootCountdown.value > 0) rebootCountdown.value -= 1
      }, 1000)

      powerTimer = window.setInterval(async () => {
        elapsed += 1
        const probe = await probeHealth(2200)
        if (!probe.ok) {
          sawOffline = true
          powerStatusNote.value = `Server offline (${elapsed}s) - polling every 1s...`
          return
        }
        if (sawOffline || (initialBootID && probe.bootID && probe.bootID !== initialBootID)) {
          clearPowerTimers()
          activePowerMode.value = 'reconnecting'
          powerStatusNote.value = 'Services reachable'
          window.setTimeout(() => {
            window.location.reload()
          }, 900)
        } else {
          powerStatusNote.value = `Initiating reboot (${elapsed}s)...`
        }
      }, 1000)
    } else {
      const res = await fetch('/api/v1/system/poweroff', reqInit)
      if (!res.ok) {
        const body = (await res.json().catch(() => ({}))) as {
          error?: string
          critical_tasks?: PowerBlockerTask[]
          warning_tasks?: PowerBlockerTask[]
        }
        if (body.critical_tasks || body.warning_tasks) {
          powerPreflight.value = {
            can_power_action: (body.critical_tasks?.length ?? 0) === 0,
            critical_tasks: body.critical_tasks || [],
            warning_tasks: body.warning_tasks || [],
          }
        }
        throw new Error(body.error || `Shutdown HTTP ${res.status}`)
      }
      confirmPowerAction.value = null
      activePowerMode.value = 'shutting_down'
      powerStatusNote.value = 'Synchronizing disks and stopping services...'

      let consecutiveFailures = 0
      let elapsed = 0
      clearPowerTimers()
      powerTimer = window.setInterval(async () => {
        elapsed += 1
        const intervalSec = activePowerMode.value === 'powered_off' ? 5 : 1
        if (activePowerMode.value === 'powered_off' && elapsed % intervalSec !== 0) {
          return
        }
        const probe = await probeHealth(1800)
        if (!probe.ok) {
          consecutiveFailures += 1
          if (consecutiveFailures >= 3) {
            activePowerMode.value = 'powered_off'
            powerStatusNote.value = 'Web interface unreachable'
          } else {
            powerStatusNote.value = `Shutting down (${consecutiveFailures}/3 checks)...`
          }
        } else if (activePowerMode.value === 'powered_off') {
          clearPowerTimers()
          activePowerMode.value = 'reconnecting'
          powerStatusNote.value = 'Server powered back on'
          window.setTimeout(() => {
            window.location.reload()
          }, 800)
        } else {
          consecutiveFailures = 0
        }
      }, 1000)
    }
  } catch (err) {
    powerErr.value = err instanceof Error ? err.message : 'Power command failed'
  } finally {
    powerSending.value = false
  }
}

async function checkPoweredOffConnectionNow() {
  const probe = await probeHealth(2000)
  if (probe.ok) {
    clearPowerTimers()
    activePowerMode.value = 'reconnecting'
    powerStatusNote.value = 'Server is back online'
    window.setTimeout(() => {
      window.location.reload()
    }, 600)
  }
}

function onKeyDown(evt: KeyboardEvent) {
  if (evt.key === 'Escape') {
    showMainMenu.value = false
    showNotifications.value = false
    showUserMenu.value = false
    showWidgetPicker.value = false
    showDonateModal.value = false
    contextMenu.value = null
    desktopCtxMenu.value = null
  }
}

watch(
  () => props.state.startup_initializing,
  (initializing, wasInitializing) => {
    if (wasInitializing && !initializing) {
      fetchSystemAndStorage()
      void fetchInstalledApps()
      void fetchNotifications()
      void fetchAppUpdates()
    }
  },
)

watch(
  () => props.state.effective_app_perms,
  () => {
    for (const w of [...windows.value]) {
      if (!canUseApp(w.appId)) {
        closeDesktopWindow(w)
      }
    }
    void fetchInstalledApps()
  },
  { deep: true },
)

onMounted(() => {
  void loadUserPreferences()
  void fetchInstalledApps()
  fetchTelemetry()
  fetchSystemAndStorage()
  void fetchNotifications()
  void fetchServicesHealth()
  void fetchOnlineUpdate()
  void fetchAppUpdates()
  if (canUseWidgets.value) {
    void fetchThermalSensors()
    void fetchAppWidgets()
  }
  if (canUseApp('file-manager')) {
    fileTaskStore.startPolling(props.state.username || 'admin')
  }
  if (canUseApp('container-manager')) {
    dockerTaskStore.startPolling(props.state.username || 'admin')
  }
  if (canUseApp('virtual-machine-manager')) {
    vmTaskStore.startStream()
  }
  unifiedTaskStore.configureTaskStoreUser({
    username: props.state.username || '',
    uid: props.state.uid || 0,
    isAdmin: isAdmin.value,
  })
  unifiedTaskStore.startTaskStream()
  fastTimer = window.setInterval(() => {
    const storageBusy = Boolean(
      storageOverview.value?.system_sync_job?.busy ||
      storageOverview.value?.pools?.some((p) => Boolean(p.active_job?.busy)),
    )
    if (
      !systemStorageInFlight &&
      (storageFetchError.value ||
        !storageOverview.value ||
        Boolean(storageOverview.value?.initializing) ||
        Date.now() - lastStorageFetchAt >= 15000)
    ) {
      void fetchSystemAndStorage()
    }
    if (storageBusy && Date.now() - lastTelemetryAt < 4000) return
    void fetchTelemetry()
  }, 3000)
  tickTimer = window.setInterval(() => {
    nowTick.value = Date.now()
  }, 1000)
  servicesTimer = window.setInterval(() => {
    void fetchServicesHealth()
  }, 10000)
  appUpdatesTimer = window.setInterval(() => {
    if (document.visibilityState === 'visible') {
      void fetchAppUpdates()
    }
  }, 15 * 60 * 1000)
  window.setTimeout(() => {
    emit('refresh')
  }, 3000)
  const onVisibilityChange = () => {
    if (document.visibilityState === 'visible') {
      void fetchTelemetry()
      void fetchSystemAndStorage()
      if (canUseWidgets.value) {
        void fetchThermalSensors()
        void fetchAppWidgets()
      }
      if (Date.now() - lastAppUpdatesFetchAt >= 5 * 60 * 1000) {
        void fetchAppUpdates()
      }
    }
  }
  document.addEventListener('visibilitychange', onVisibilityChange)
  sseUnsubs.push(() => document.removeEventListener('visibilitychange', onVisibilityChange))
  sseUnsubs.push(
    onServerEvent('network.changed', () => {
      void fetchSystemAndStorage()
      void fetchTelemetry()
    }),
    onServerEvent('storage.changed', () => {
      const now = Date.now()
      if (now - lastJobFetchAt >= 3000) {
        lastJobFetchAt = now
        void fetchSystemAndStorage()
      }
      emit('refresh')
    }),
    onServerEvent('job.progress', () => {
      const now = Date.now()
      if (now - lastJobFetchAt >= 4000) {
        lastJobFetchAt = now
        void fetchSystemAndStorage()
      }
    }),
    onServerEvent('notifications.updated', () => {
      void fetchNotifications()
    }),
    onServerEvent('sessions.changed', () => {
      void fetchTelemetry()
    }),
    onServerEvent('user.preferences', () => {
      void loadUserPreferences()
    }),
    onServerEvent('apps.changed', () => {
      void fetchInstalledApps()
      void fetchAppUpdates()
      emit('refresh')
    }),
    onServerEvent('apps.catalog.updated', () => {
      void fetchAppUpdates()
    }),
    onServerEvent('users.changed', () => {
      emit('refresh')
      void fetchInstalledApps()
    }),
    onServerEvent('system.update', (payload) => {
      if (payload && typeof payload === 'object') {
        onlineUpdate.value = payload as OnlineUpdateStatus
      } else {
        void fetchOnlineUpdate()
      }
    }),
    onServerEvent('system.sensors', (payload) => {
      if (payload && typeof payload === 'object') {
        thermalSensors.value = payload as SensorsSnapshot
      }
    }),
    onServerEvent('system.fans', (payload) => {
      if (payload && typeof payload === 'object') {
        fanCtrlStatus.value = payload as FanControllerStatus
      }
    }),
  )
  window.addEventListener('keydown', onKeyDown)
  window.addEventListener('message', onAppBridgeMessage)
  sseUnsubs.push(() => window.removeEventListener('message', onAppBridgeMessage))
})

const activeStartupBanner = computed<{ active: boolean; kind: 'docker' | 'vm' | 'system'; phase: string }>(() => {
  const rawPhase = props.state.startup_phase || ''
  if (props.state.startup_initializing) {
    const kind = /docker|container/i.test(rawPhase) ? 'docker' : /virtual machine|\bvm\b/i.test(rawPhase) ? 'vm' : 'system'
    return { active: true, kind, phase: rawPhase || 'Mounting encrypted storage pools and starting Stage 2 services...' }
  }
  const startingVM = servicesHealth.value.find(
    (s) => s.id === 'vm' && ((s.state || '').toLowerCase() === 'starting' || (s.health_detail || '').toLowerCase().startsWith('initializing:')),
  )
  if (startingVM) {
    return { active: true, kind: 'vm', phase: startingVM.health_detail || 'Starting Virtual Machine Manager...' }
  }
  const startingApps = servicesHealth.value.find(
    (s) => s.id === 'apps' && ((s.state || '').toLowerCase() === 'starting' || (s.health_detail || '').toLowerCase().startsWith('initializing:')),
  )
  if (startingApps) {
    return { active: true, kind: 'docker', phase: startingApps.health_detail || 'Starting Docker Engine & applications...' }
  }
  return { active: false, kind: 'system', phase: '' }
})

function onAppBridgeMessage(ev: MessageEvent) {
  if (ev.origin !== window.location.origin) return
  const data = ev.data
  if (!data || typeof data !== 'object') return
  if (data.type === 'puq:toast' && typeof data.message === 'string') {
    pushToast({
      title: typeof data.title === 'string' ? data.title : undefined,
      message: data.message,
      kind:
        data.kind === 'error' || data.kind === 'warning' || data.kind === 'info' || data.kind === 'success'
          ? data.kind
          : 'info',
      durationMs: typeof data.durationMs === 'number' ? data.durationMs : 4500,
    })
  } else if (data.type === 'puq:open-file-manager' || (data.type === 'puq:open-window' && data.appId === 'file-manager')) {
    if (canUseApp('file-manager')) {
      const sec = typeof data.path === 'string' && data.path.trim() && data.path.trim() !== '/' ? data.path.trim() : undefined
      openApp('file-manager', sec)
    }
    window.dispatchEvent(new CustomEvent('puq:close-tray'))
  } else if (data.type === 'puq:open-window' && typeof data.appId === 'string') {
    if (DESKTOP_APPS.some((a) => a.id === data.appId)) {
      const sec = typeof data.section === 'string' ? data.section : typeof data.path === 'string' && data.path !== '/' ? data.path : undefined
      openApp(data.appId as AppId, sec)
      window.dispatchEvent(new CustomEvent('puq:close-tray'))
      return
    }
    const base = `/app/${encodeURIComponent(data.appId)}`
    const rawPath = typeof data.path === 'string' ? data.path.trim() : '/'
    let normPath = `${base}/`
    if (rawPath === base || rawPath.startsWith(`${base}/`)) {
      normPath = rawPath
    } else if (rawPath && rawPath !== '/') {
      normPath = `${base}${rawPath.startsWith('/') ? rawPath : `/${rawPath}`}`
    }
    const menuEntry = findMenuEntry(data.appId)
    openInstalledAppWindow({
      appId: data.appId,
      title: typeof data.title === 'string' && data.title ? data.title : menuEntry?.title || data.appId,
      path: normPath,
      iconUrl: menuEntry?.iconUrl,
      openMode: menuEntry?.openMode,
      width: typeof data.width === 'number' ? data.width : menuEntry?.width,
      height: typeof data.height === 'number' ? data.height : menuEntry?.height,
    })
    window.dispatchEvent(new CustomEvent('puq:close-tray'))
  }
}

onBeforeUnmount(() => {
  teardownDesktopSession()
  if (fastTimer !== null) window.clearInterval(fastTimer)
  if (tickTimer !== null) {
    window.clearInterval(tickTimer)
    tickTimer = null
  }
  if (servicesTimer !== null) {
    window.clearInterval(servicesTimer)
    servicesTimer = null
  }
  if (appUpdatesTimer !== null) {
    window.clearInterval(appUpdatesTimer)
    appUpdatesTimer = null
  }
  while (sseUnsubs.length > 0) {
    sseUnsubs.pop()?.()
  }
  clearPowerTimers()
  window.removeEventListener('pointermove', onShortcutPointerMove)
  window.removeEventListener('pointerup', onShortcutPointerUp)
  window.removeEventListener('keydown', onKeyDown)
})
</script>

<template>
  <div
    class="h-screen w-screen overflow-hidden flex flex-col puq-wallpaper select-none"
    :style="desktopWallpaperStyle"
    @contextmenu="onDesktopRootContextMenu"
    @click="desktopCtxMenu = null"
  >
    <!-- Top Taskbar (isolated above all desktop windows, menus, and widgets) -->
    <header
      class="relative z-[60] h-11 shrink-0 flex items-center justify-between border-b border-white/10 px-3 backdrop-blur-md text-slate-100"
      style="background-color: var(--puq-topbar-bg);"
    >
      <div class="flex items-center gap-2 min-w-0">
        <button
          type="button"
          title="Main Menu"
          aria-label="Main Menu"
          class="group flex h-9 w-9 items-center justify-center rounded-lg transition cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-violet-400/80"
          :class="showMainMenu ? 'bg-violet-500/25 ring-1 ring-violet-400/60 shadow-sm' : 'hover:bg-white/10'"
          @click="showMainMenu = !showMainMenu; showNotifications = false; showUserMenu = false; contextMenu = null"
        >
          <img
            src="/branding/puq-cube-64.webp"
            alt="PUQ-NAS Menu"
            draggable="false"
            class="h-7 w-7 object-contain drop-shadow-sm transition-transform group-hover:scale-105 select-none"
          />
        </button>

        <div class="h-5 w-px bg-white/15 mx-0.5" />

        <!-- Open / Minimized Window Tabs -->
        <div class="flex items-center gap-1 overflow-x-auto">
          <button
            v-for="w in windows"
            :key="w.id"
            type="button"
            class="flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs transition max-w-44 truncate cursor-pointer"
            :class="
              !w.minimized && topWindowID === w.id && !widgetsAreOnTop
                ? 'bg-[#0077e6]/45 text-white border border-sky-400/50'
                : w.minimized
                  ? 'bg-white/5 text-slate-400 border border-white/10 hover:text-slate-200'
                  : 'bg-white/10 text-slate-200 hover:bg-white/20'
            "
            @click="handleTaskbarClick(w.id)"
          >
            <component :is="APP_ICONS[w.appId]" class="h-3.5 w-3.5 shrink-0" />
            <span class="truncate">{{ w.title }}</span>
          </button>
          <button
            v-for="aw in iframeAppWindows"
            :key="aw.id"
            type="button"
            class="flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs transition max-w-44 truncate cursor-pointer"
            :class="
              !aw.minimized && topWindowID === aw.id && !widgetsAreOnTop
                ? 'bg-[#0077e6]/45 text-white border border-sky-400/50'
                : aw.minimized
                  ? 'bg-white/5 text-slate-400 border border-white/10 hover:text-slate-200'
                  : 'bg-white/10 text-slate-200 hover:bg-white/20'
            "
            @click="handleTaskbarClick(aw.id)"
          >
            <img v-if="aw.iconUrl" :src="aw.iconUrl" alt="" class="h-3.5 w-3.5 rounded shrink-0 object-contain" />
            <Box v-else class="h-3.5 w-3.5 shrink-0" />
            <span class="truncate">{{ aw.title }}</span>
          </button>
          <button
            v-for="vw in vmWindows"
            :key="vw.id"
            type="button"
            class="flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs transition max-w-44 truncate cursor-pointer"
            :class="
              !vw.minimized && topWindowID === vw.id && !widgetsAreOnTop
                ? 'bg-[#0077e6]/45 text-white border border-sky-400/50'
                : vw.minimized
                  ? 'bg-white/5 text-slate-400 border border-white/10 hover:text-slate-200'
                  : 'bg-white/10 text-slate-200 hover:bg-white/20'
            "
            @click="handleTaskbarClick(vw.id)"
          >
            <Cpu class="h-3.5 w-3.5 shrink-0" />
            <span class="truncate">{{ vw.title }}</span>
          </button>
        </div>
      </div>

      <!-- Right System Tray (No Search Icon) -->
      <div class="flex items-center gap-1.5 shrink-0">
        <AppTrayBar @launch-app="handleTrayLaunchApp" />

        <button
          v-if="props.state.is_admin && onlineUpdate?.update_available && onlineUpdate.latest"
          type="button"
          :title="`Update available: v${onlineUpdate.latest.version} — click to open Update & Restore`"
          class="inline-flex items-center gap-1.5 rounded-md border border-amber-400/40 bg-amber-500/20 px-2 py-1 text-[11px] font-medium text-amber-200 hover:bg-amber-500/30 transition cursor-pointer"
          @click="openApp('control-panel', 'update')"
        >
          <Download class="h-3.5 w-3.5 text-amber-300" />
          <span class="hidden md:inline">v{{ onlineUpdate.latest.version }}</span>
        </button>

        <button
          v-if="props.state.is_admin && (onlineUpdate?.boot_usb_update_available || onlineUpdate?.boot_usb_status === 'update_required') && onlineUpdate?.latest?.boot_usb"
          type="button"
          :title="`Boot USB ${onlineUpdate.boot_usb_status === 'update_required' ? 'update required' : 'update available'}: v${onlineUpdate.latest.boot_usb.version} — click to open Update & Restore`"
          class="inline-flex items-center gap-1.5 rounded-md border border-sky-400/40 bg-sky-500/20 px-2 py-1 text-[11px] font-medium text-sky-200 hover:bg-sky-500/30 transition cursor-pointer"
          @click="openApp('control-panel', 'update')"
        >
          <HardDrive class="h-3.5 w-3.5 text-sky-300" />
          <span class="hidden md:inline">Boot USB</span>
        </button>

        <button
          v-if="props.state.is_admin && canUseApp('app-center') && appUpdatesAvailable.length > 0"
          type="button"
          data-testid="tray-app-updates-btn"
          :title="appUpdatesTooltip"
          class="inline-flex items-center gap-1.5 rounded-md border border-emerald-400/40 bg-emerald-500/20 px-2 py-1 text-[11px] font-medium text-emerald-200 hover:bg-emerald-500/30 transition cursor-pointer"
          @click="openApp('app-center', 'installed')"
        >
          <Package class="h-3.5 w-3.5 text-emerald-300" />
          <span class="hidden md:inline">
            {{ appUpdatesAvailable.length === 1 ? '1 App Update' : `${appUpdatesAvailable.length} App Updates` }}
          </span>
          <span class="md:hidden">{{ appUpdatesAvailable.length }}</span>
        </button>

        <button
          v-if="isAdmin"
          type="button"
          :title="`${healthOverallLabel}: ${healthOverallSummary}`"
          class="hidden lg:inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[11px] font-mono transition cursor-pointer"
          :class="
            healthOverallTone === 'degraded'
              ? 'border-rose-400/50 bg-rose-500/25 text-rose-100 hover:bg-rose-500/35'
              : healthOverallTone === 'warn'
                ? 'border-amber-400/45 bg-amber-500/20 text-amber-100 hover:bg-amber-500/30'
                : healthOverallTone === 'syncing'
                  ? 'border-sky-400/40 bg-sky-500/20 text-sky-100 hover:bg-sky-500/30'
                  : 'border-white/10 bg-black/25 text-slate-200 hover:bg-black/40'
          "
          @click="openApp('control-panel', serviceHealthOverride ? 'services' : 'info')"
        >
          <ShieldAlert v-if="healthOverallTone === 'degraded'" class="h-3.5 w-3.5 text-rose-400" />
          <AlertTriangle v-else-if="healthOverallTone === 'warn'" class="h-3.5 w-3.5 text-amber-300" />
          <PuqLoader v-else-if="healthOverallTone === 'syncing'" variant="spinner" class="h-3.5 w-3.5 text-sky-300" />
          <ShieldCheck v-else class="h-3.5 w-3.5 text-emerald-400" />
          <span>{{ state.hostname }} &middot; {{ state.os_version }} ({{ state.running_slot }})</span>
          <span
            v-if="healthOverallTone !== 'healthy'"
            class="rounded px-1 py-0.2 text-[9px] font-sans font-semibold uppercase"
            :class="
              healthOverallTone === 'degraded'
                ? 'bg-rose-500/40 text-rose-100'
                : healthOverallTone === 'warn'
                  ? 'bg-amber-500/35 text-amber-100'
                  : 'bg-sky-500/35 text-sky-100'
            "
          >
            {{ healthOverallLabel }}
          </span>
        </button>
        <div
          v-else
          data-testid="nonadmin-nas-badge"
          :title="state.hostname || 'PUQ-NAS'"
          class="hidden lg:inline-flex items-center gap-1.5 rounded-md border border-white/10 bg-black/25 px-2.5 py-1 text-[11px] font-mono text-slate-200 select-none"
        >
          <ShieldCheck class="h-3.5 w-3.5 text-emerald-400" />
          <span>{{ state.hostname || 'PUQ-NAS' }}</span>
        </div>

        <button
          v-if="canUseApp('file-manager') && (fileTaskStore.hasItems.value || fileTaskStore.monitorOpen.value)"
          type="button"
          title="File Task Monitor"
          class="relative flex h-8 items-center gap-1.5 rounded-lg px-2 text-xs transition cursor-pointer"
          :class="windows.some((w) => w.appId === 'file-tasks' && !w.minimized) ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
          @click.stop="toggleFileTaskMonitorWindow()"
        >
          <PuqLoader v-if="fileTaskStore.activeCount.value > 0" variant="spinner" class="h-4 w-4" />
          <Archive v-else class="h-4 w-4" />
          <span
            v-if="fileTaskStore.activeCount.value > 0"
            class="rounded-full bg-sky-500 px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
          >
            {{ fileTaskStore.activeCount.value }}
          </span>
        </button>

        <button
          v-if="canUseApp('container-manager') && (dockerTaskStore.hasItems.value || dockerTaskStore.monitorOpen.value)"
          type="button"
          title="Container Task Monitor"
          class="relative flex h-8 items-center gap-1.5 rounded-lg px-2 text-xs transition cursor-pointer"
          :class="windows.some((w) => w.appId === 'docker-tasks' && !w.minimized) ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
          @click.stop="toggleDockerTaskMonitorWindow()"
        >
          <PuqLoader v-if="dockerTaskStore.activeCount.value > 0" variant="spinner" class="h-4 w-4" />
          <Box v-else class="h-4 w-4" />
          <span
            v-if="dockerTaskStore.activeCount.value > 0"
            class="rounded-full bg-cyan-500 px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
          >
            {{ dockerTaskStore.activeCount.value }}
          </span>
        </button>

        <button
          v-if="canUseApp('virtual-machine-manager') && (vmTaskStore.activeCount.value > 0 || windows.some((w) => w.appId === 'vm-tasks'))"
          type="button"
          title="VM Task Monitor"
          class="relative flex h-8 items-center gap-1.5 rounded-lg px-2 text-xs transition cursor-pointer"
          :class="windows.some((w) => w.appId === 'vm-tasks' && !w.minimized) ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
          @click.stop="openApp('vm-tasks')"
        >
          <PuqLoader v-if="vmTaskStore.activeCount.value > 0" variant="spinner" class="h-4 w-4" />
          <Cpu v-else class="h-4 w-4" />
          <span
            v-if="vmTaskStore.activeCount.value > 0"
            class="rounded-full bg-indigo-500 px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
          >
            {{ vmTaskStore.activeCount.value }}
          </span>
        </button>

        <button
          v-if="unifiedTaskStore.state.tasks.length > 0 || windows.some((w) => w.appId === 'system-tasks')"
          type="button"
          title="Task Monitor (Storage, Apps &amp; System)"
          class="relative flex h-8 items-center gap-1.5 rounded-lg px-2 text-xs transition cursor-pointer"
          :class="windows.some((w) => w.appId === 'system-tasks' && !w.minimized) ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
          @click.stop="openApp('system-tasks', 'all')"
        >
          <PuqLoader v-if="unifiedTaskStore.activeTasks.value.length > 0" variant="spinner" class="h-4 w-4" />
          <Activity v-else class="h-4 w-4" />
          <span
            v-if="unifiedTaskStore.activeTasks.value.length > 0"
            class="rounded-full bg-emerald-500 px-1.5 py-0.5 text-[10px] font-bold leading-none text-white"
          >
            {{ unifiedTaskStore.activeTasks.value.length }}
          </span>
        </button>

        <button
          v-if="canUseApp('web-shell')"
          type="button"
          title="NAS Web Shell (Host Console)"
          class="flex h-8 w-8 items-center justify-center rounded-lg transition cursor-pointer"
          :class="windows.some((w) => w.appId === 'web-shell' && !w.minimized) ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
          @click="openApp('web-shell')"
        >
          <Terminal class="h-4 w-4" />
        </button>

        <div v-if="canSeeNotifications" class="relative">
          <button
            type="button"
            title="Notifications"
            class="relative flex h-8 w-8 items-center justify-center rounded-lg transition cursor-pointer"
            :class="showNotifications ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
            @click.stop="openNotificationsDrawer"
          >
            <Bell class="h-4 w-4" />
            <span
              v-if="unreadNotificationCount > 0"
              class="absolute right-1.5 top-1.5 h-2 w-2 rounded-full"
              :class="hasErrorOrWarnNotification ? 'bg-rose-500' : 'bg-sky-400'"
            />
          </button>
        </div>

        <div class="relative">
          <button
            type="button"
            title="User &amp; Power"
            class="flex h-8 items-center gap-1.5 rounded-lg px-2 text-xs transition cursor-pointer"
            :class="showUserMenu ? 'bg-[#0077e6] text-white' : 'text-slate-100 hover:bg-white/15'"
            @click="showUserMenu = !showUserMenu; showNotifications = false; showMainMenu = false; contextMenu = null"
          >
            <User class="h-4 w-4" />
            <span class="hidden sm:inline font-mono">{{ state.username || 'admin' }}</span>
          </button>

          <div
            v-if="showUserMenu"
            class="absolute right-0 mt-2 w-52 rounded-xl border p-1.5 shadow-2xl text-xs z-[75]"
            style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
          >
            <div class="px-3 py-2 text-center font-semibold border-b mb-1" style="border-color: var(--puq-border);">
              {{ state.username || 'admin' }}
            </div>

            <button
              type="button"
              class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
              @click="openPersonal('account')"
            >
              <Settings class="h-3.5 w-3.5" style="color: var(--puq-text-muted);" />
              <span>Personal</span>
            </button>

            <template v-if="isAdmin">
              <div class="my-1 border-t" style="border-color: var(--puq-border);" />

              <button
                type="button"
                class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
                @click="requestPowerConfirm('restart')"
              >
                <RotateCcw class="h-3.5 w-3.5 text-amber-600" />
                <span>Restart</span>
              </button>
              <button
                type="button"
                class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left hover:bg-rose-500/10 text-rose-600 transition cursor-pointer"
                @click="requestPowerConfirm('shutdown')"
              >
                <Power class="h-3.5 w-3.5" />
                <span>Shut Down</span>
              </button>
            </template>

            <div class="my-1 border-t" style="border-color: var(--puq-border);" />

            <button
              type="button"
              class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
              @click="showUserMenu = false; openApp('about')"
            >
              <Info class="h-3.5 w-3.5" style="color: var(--puq-text-muted);" />
              <span>About</span>
            </button>
            <button
              type="button"
              class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
              @click="signOut"
            >
              <LogOut class="h-3.5 w-3.5" style="color: var(--puq-text-muted);" />
              <span>Sign Out</span>
            </button>
          </div>
        </div>

        <button
          v-if="canUseWidgets"
          type="button"
          title="Widgets Panel (click to show, bring above windows, or hide)"
          class="hidden lg:flex h-8 w-8 items-center justify-center rounded-lg transition cursor-pointer"
          :class="showWidgets ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
          @click="toggleWidgetsButton"
        >
          <PanelRight class="h-4 w-4" />
        </button>
      </div>
    </header>

    <!-- Post-Unlock Stage 2 Initialization Banner -->
    <div
      v-if="activeStartupBanner.active"
      class="relative z-[55] shrink-0 flex items-center justify-center gap-2.5 border-b border-sky-400/30 bg-sky-950/90 px-4 py-1.5 text-xs text-sky-100 backdrop-blur-md"
    >
      <PuqLoader variant="wave" class="h-5 w-5" />
      <span class="font-semibold text-white">System startup in progress:</span>
      <span
        v-if="activeStartupBanner.kind === 'docker'"
        class="rounded-full bg-sky-500/25 border border-sky-400/40 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-sky-200 shrink-0"
      >
        Docker Engine
      </span>
      <span
        v-else-if="activeStartupBanner.kind === 'vm'"
        class="rounded-full bg-indigo-500/25 border border-indigo-400/40 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-indigo-200 shrink-0"
      >
        Virtual Machine Manager
      </span>
      <span class="text-sky-200 truncate">
        {{ activeStartupBanner.phase }}
      </span>
      <span class="hidden md:inline text-[11px] text-sky-300/80">
        &mdash; Please wait a moment while background services finish loading.
      </span>
    </div>

    <!-- Main Desktop Area (shared stacking context so windows & widgets layer cleanly by z-index) -->
    <div
      ref="desktopCanvasRef"
      class="relative z-10 isolate flex-1 overflow-hidden"
      @click="showNotifications = false; showUserMenu = false; showWidgetPicker = false; contextMenu = null"
    >
      <!-- Desktop Wallpaper Brand Watermark -->
      <div
        v-if="!(userPrefs?.custom_background && userPrefs?.background_preset === 'custom' && userPrefs?.background_image_data)"
        class="pointer-events-none select-none absolute inset-0 z-0 flex items-center justify-center"
      >
        <div
          class="rounded-full px-14 py-10"
          style="background: radial-gradient(ellipse 55% 50% at 50% 50%, rgba(2, 6, 23, 0.62) 0%, rgba(2, 6, 23, 0.22) 52%, transparent 78%);"
        >
          <img
            src="/branding/puq-nas-lockup-dark.webp"
            alt=""
            draggable="false"
            class="w-64 sm:w-80 max-w-[55vw] opacity-90 drop-shadow-[0_10px_28px_rgba(0,0,0,0.6)]"
          />
        </div>
      </div>

      <!-- Draggable Desktop Shortcut Grid (filtered strictly by user's allowed apps) -->
      <button
        v-for="sc in visibleDesktopShortcuts"
        :key="sc.app_id"
        type="button"
        :style="shortcutStyle(sc)"
        class="group absolute flex w-24 flex-col items-center gap-1.5 rounded-xl p-2.5 text-center transition-colors hover:bg-white/15 cursor-pointer"
        @pointerdown="onShortcutPointerDown($event, sc)"
        @contextmenu.prevent.stop="openShortcutContextMenu($event, 'desktop', sc.app_id)"
      >
        <template v-if="sc.app_id.startsWith('puqapp:')">
          <div
            class="flex items-center justify-center rounded-2xl overflow-hidden shadow-lg group-hover:scale-105 transition-transform bg-slate-800/80 text-white"
            :class="iconBoxSizeClass"
          >
            <img
              v-if="findMenuEntry(sc.app_id)?.iconUrl"
              :src="findMenuEntry(sc.app_id)?.iconUrl"
              :alt="findMenuEntry(sc.app_id)?.title || ''"
              class="h-full w-full object-contain"
            />
            <Box v-else :class="iconGlyphSizeClass" />
          </div>
          <span class="text-[11px] font-medium leading-tight drop-shadow line-clamp-2" :style="iconLabelStyle">{{ findMenuEntry(sc.app_id)?.title || sc.app_id }}</span>
        </template>
        <template v-else>
          <div
            class="flex items-center justify-center rounded-2xl bg-gradient-to-br text-white shadow-lg group-hover:scale-105 transition-transform"
            :class="[getAppDef(sc.app_id as AppId).accent, iconBoxSizeClass]"
          >
            <component :is="APP_ICONS[sc.app_id as AppId]" :class="iconGlyphSizeClass" />
          </div>
          <span class="text-[11px] font-medium leading-tight drop-shadow" :style="iconLabelStyle">{{ getAppDef(sc.app_id as AppId).title }}</span>
        </template>
      </button>

      <!-- Floating Windows (unmounted immediately when authRequired so WS/terminals close & DOM clears) -->
      <DesktopWindow
        v-for="w in (authRequired ? [] : windows)"
        :key="w.id"
        :win="w"
        :is-top="w.id === topWindowID && !widgetsAreOnTop"
        @focus="focusWindow(w.id)"
        @minimize="minimizeWindow(w.id)"
        @maximize="toggleMaximize(w.id)"
        @close="closeDesktopWindow(w)"
        @move="(x, y) => moveWindow(w.id, x, y)"
        @resize="(width, height) => resizeWindow(w.id, width, height)"
      >
        <ControlPanelApp
          v-if="w.appId === 'control-panel'"
          :state="state"
          :sys-info="sysInfo"
          :telemetry="telemetry"
          :initial-section="w.section"
          @refresh="refreshAll"
          @select-section="(sec) => setWindowSection(w.id, sec)"
          @open-app="(appId, section) => openApp(appId, section)"
        />
        <StorageManagerApp
          v-else-if="w.appId === 'storage-manager'"
          :state="state"
          :sys-info="sysInfo"
          :overview-prop="storageOverview"
          :initial-section="w.section"
          @refresh="refreshAll"
          @select-section="(sec) => setWindowSection(w.id, sec)"
          @open-app="(appId, section) => openApp(appId, section)"
        />
        <ResourceMonitorApp
          v-else-if="w.appId === 'resource-monitor'"
          :telemetry="telemetry"
          :history="history"
          :sessions="sessions"
          :initial-section="w.section"
          @refresh="refreshAll"
          @open-app="(appId, section) => openApp(appId, section)"
        />
        <FileManagerApp
          v-else-if="w.appId === 'file-manager'"
          :state="state"
          :initial-section="w.section"
        />
        <AppCenterApp
          v-else-if="w.appId === 'app-center'"
          :is-admin="isAdmin"
          :initial-section="w.section"
          :effective-app-perms="state.effective_app_perms"
          :user-prefs="userPrefs"
          :on-save-user-prefs="savePreferences"
          @open-app-window="openInstalledAppWindow"
          @open-system-app="(id, sec) => openApp(id as AppId, sec)"
          @apps-updated="() => { fetchInstalledApps(); fetchAppUpdates() }"
        />
        <ContainerManagerApp
          v-else-if="w.appId === 'container-manager'"
          :is-admin="isAdmin"
          :initial-section="w.section"
          :task-monitor-visible="windows.some((dw) => dw.appId === 'docker-tasks' && !dw.minimized && dw.zIndex > w.zIndex)"
          @open-task-monitor="(tab) => { dockerTaskStore.openMonitor(tab); openApp('docker-tasks', tab || dockerTaskStore.monitorFilter.value) }"
        />
        <VirtualMachineManagerApp
          v-else-if="w.appId === 'virtual-machine-manager'"
          :is-admin="isAdmin"
          :initial-section="w.section"
          @open-app="(id, sec) => openApp(id as AppId, sec)"
          @open-task-monitor="openApp('vm-tasks')"
        />
        <WebShellApp
          v-else-if="w.appId === 'web-shell'"
          :is-admin="isAdmin"
          :username="state.username || 'admin'"
        />
        <PersonalModal
          v-else-if="w.appId === 'personal'"
          :open="true"
          :initial-tab="(w.section as PersonalTabId) || personalInitialTab"
          :username="state.username || 'admin'"
          :theme="theme"
          :shortcut-count="visibleDesktopShortcuts.length"
          :on-save-theme="handleThemeChange"
          :on-save-preferences="savePreferences"
          :on-reset-shortcuts="handleResetShortcuts"
          @close="closeDesktopWindow(w)"
        />
        <NotificationsHistoryModal
          v-else-if="w.appId === 'notifications'"
          :open="true"
          :items="displayNotifications"
          @close="closeDesktopWindow(w)"
          @refresh="void fetchNotifications()"
          @clear-all="clearAllNotifications"
          @navigate="(appId, section) => openApp(appId, section)"
        />
        <FileTaskMonitor
          v-else-if="w.appId === 'file-tasks'"
          :open="true"
          :uploads="fileTaskStore.uploads.value"
          :downloads="fileTaskStore.downloads.value"
          :tasks="fileTaskStore.tasks.value"
          :initial-tab="(w.section as 'upload' | 'download' | 'background') || fileTaskStore.monitorTab.value"
          @close="closeDesktopWindow(w)"
          @refresh="fileTaskStore.loadTasks()"
          @cancel-upload="fileTaskStore.cancelUpload"
          @remove-upload="fileTaskStore.removeUpload"
          @clear-uploads="fileTaskStore.clearUploads()"
          @remove-download="fileTaskStore.removeDownload"
          @clear-downloads="fileTaskStore.clearDownloads()"
          @cancel-task="fileTaskStore.cancelTask"
          @remove-task="fileTaskStore.removeTask"
          @clear-tasks="fileTaskStore.clearTasks()"
        />
        <ContainerTaskMonitor
          v-else-if="w.appId === 'docker-tasks'"
          :open="true"
          :tasks="dockerTaskStore.tasks.value"
          :imports="dockerTaskStore.imports.value"
          :initial-tab="(w.section as DockerTaskFilterTab) || dockerTaskStore.monitorFilter.value"
          :focus-seq="dockerTaskStore.focusSeq.value"
          @close="closeDesktopWindow(w)"
          @refresh="dockerTaskStore.loadTasks()"
          @cancel-task="dockerTaskStore.cancelTask"
          @remove-task="dockerTaskStore.removeTask"
          @cancel-import="dockerTaskStore.cancelImageImport"
          @remove-import="dockerTaskStore.removeImageImport"
          @clear-completed="dockerTaskStore.clearCompleted()"
        />
        <VMTaskMonitor
          v-else-if="w.appId === 'vm-tasks'"
          @close="closeDesktopWindow(w)"
        />
        <BaseTaskMonitor
          v-else-if="w.appId === 'system-tasks'"
          :open="true"
          :initial-zone="(w.section as any) || 'all'"
          :is-admin="isAdmin"
          :effective-app-perms="state.effective_app_perms"
          @close="closeDesktopWindow(w)"
        />
        <div
          v-else-if="w.appId === 'about'"
          class="flex h-full flex-col justify-between text-xs"
          style="background-color: var(--puq-bg-window); color: var(--puq-text);"
        >
          <div
            class="flex items-center gap-3.5 px-6 py-4 text-white"
            style="background: linear-gradient(135deg, #090d1f 0%, #4c1d95 55%, #0077e6 100%);"
          >
            <PuqLogo variant="lockup" surface="dark" class="h-9" />
            <div class="border-l border-white/25 pl-3.5">
              <div class="text-sm font-bold tracking-tight">Operating System<span v-if="state.hostname" class="font-mono font-normal text-white/85"> · {{ state.hostname }}</span></div>
              <div v-if="isAdmin" class="font-mono text-[11px] text-white/85">
                Version {{ state.os_version }} &middot; Boot {{ state.boot_version }} ({{ state.running_slot }})
              </div>
            </div>
          </div>
          <div class="flex-1 p-6 space-y-2.5">
            <div>
              <span style="color: var(--puq-text-muted);">License: </span>
              <span class="font-semibold">GNU GPL v3.0 (SPDX: GPL-3.0-or-later)</span>
            </div>
            <div>
              <span style="color: var(--puq-text-muted);">Project: </span>
              <a
                :href="PUQ_GITHUB_URL"
                target="_blank"
                rel="noopener noreferrer"
                class="text-[#0077e6] hover:underline"
              >
                {{ PUQ_GITHUB_URL }}
              </a>
            </div>
            <div v-if="isAdmin">
              <span style="color: var(--puq-text-muted);">Node ID: </span>
              <span class="font-mono">{{ state.node_id }}</span>
            </div>
            <div class="pt-1.5">
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-xl bg-[#0077e6] px-3.5 py-2 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
                @click="openDonateModal"
              >
                <HeartHandshake class="h-4 w-4" />
                <span>Support PUQ-NAS</span>
              </button>
            </div>
          </div>
          <div class="border-t px-6 py-3 flex items-center justify-between text-[11px]" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
            <span>Copyright &copy; 2026 PUQ Software. All rights reserved.</span>
            <a :href="PUQ_WEBSITE_URL" target="_blank" rel="noopener noreferrer" class="font-bold text-[#0077e6] hover:underline">PUQ Software</a>
          </div>
        </div>
        <LogCenterApp
          v-else
          @open-settings="openApp('control-panel', 'logs')"
          @open-storage-locations="openApp('control-panel', 'storage-locations')"
        />
      </DesktopWindow>

      <DesktopWindow
        v-for="aw in (authRequired ? [] : iframeAppWindows)"
        :key="aw.id"
        :win="(aw as any)"
        :is-top="aw.id === topWindowID && !widgetsAreOnTop"
        @focus="focusIframeAppWindow(aw.id)"
        @minimize="aw.minimized = true"
        @maximize="aw.maximized = !aw.maximized"
        @close="closeIframeAppWindow(aw.id)"
        @move="(x, y) => { aw.x = x; aw.y = y }"
        @resize="(w, h) => { aw.w = w; aw.h = h }"
      >
        <div class="flex h-full flex-col">
          <div class="flex items-center justify-between border-b px-3 py-1 text-[11px]" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel); color: var(--puq-text-muted);">
            <span class="font-mono">{{ aw.path }}</span>
            <a v-if="aw.openMode !== 'window'" :href="aw.path" target="_blank" rel="noopener" class="inline-flex items-center gap-1 text-[#0077e6] hover:underline">
              <ExternalLink class="h-3 w-3" />
              Open in New Tab
            </a>
          </div>
          <iframe
            :src="aw.path"
            :title="aw.title"
            class="h-full w-full flex-1 border-0 bg-white dark:bg-slate-950"
          />
        </div>
      </DesktopWindow>

      <DesktopWindow
        v-for="vw in (authRequired ? [] : vmWindows)"
        :key="vw.id"
        :win="(vw as any)"
        :is-top="vw.id === topWindowID && !widgetsAreOnTop"
        @focus="focusVMWindow(vw.vmUuid, allocateTopZ)"
        @minimize="minimizeVMWindow(vw.vmUuid)"
        @maximize="maximizeVMWindow(vw.vmUuid)"
        @close="closeVMWindow(vw.vmUuid)"
        @move="(x, y) => moveVMWindow(vw.vmUuid, x, y)"
        @resize="(w, h) => resizeVMWindow(vw.vmUuid, w, h)"
      >
        <VMDetailWindow
          :vm-uuid="vw.vmUuid"
          :initial-tab="vw.initialTab"
          :is-admin="isAdmin"
          @updated="vmTaskStore.state.lastCompletedSeq++"
          @close="closeVMWindow(vw.vmUuid)"
        />
      </DesktopWindow>

      <!-- Collapsible Right Widgets Sidebar (gated by widgets app permission) -->
      <aside
        v-if="canUseWidgets && showWidgets"
        :style="{
          zIndex: widgetsZIndex,
          backgroundColor: 'var(--puq-widget-panel-bg)',
          borderColor: 'var(--puq-widget-panel-border)',
          color: 'var(--puq-text)',
        }"
        class="hidden lg:flex absolute top-0 right-0 bottom-0 w-80 flex-col border-l backdrop-blur-md shadow-xl transition-shadow"
        @pointerdown="bringWidgetsToFront"
      >
        <!-- Widget Header Toolbar (+ picker & collapse) -->
        <div
          class="relative flex items-center justify-between border-b px-3 py-1.5"
          style="border-color: var(--puq-border); color: var(--puq-text-muted);"
        >
          <button
            type="button"
            title="Configure widgets"
            class="flex items-center gap-1 rounded px-2 py-0.5 text-[11px] font-medium hover:bg-black/5 transition cursor-pointer"
            @click.stop="bringWidgetsToFront(); showWidgetPicker = !showWidgetPicker"
          >
            <Plus class="h-3.5 w-3.5" />
            <span>Widgets</span>
          </button>
          <button
            type="button"
            title="Hide widgets panel"
            class="rounded p-1 hover:bg-black/5 transition cursor-pointer"
            @click.stop="hideWidgetsPanel"
          >
            <PanelRight class="h-3.5 w-3.5" />
          </button>

          <div
            v-if="showWidgetPicker"
            class="absolute left-3 top-8 z-30 w-52 rounded-xl border p-2 shadow-xl text-xs space-y-1"
            style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
            @click.stop
          >
            <label
              v-for="(label, key) in ({ users: 'Connected Users', storage: 'Storage', health: 'System Health', resources: 'Resource Monitor', thermal: 'Thermal & Sensors' } as Record<WidgetKey, string>)"
              :key="key"
              class="flex items-center justify-between rounded px-2 py-1 hover:bg-[#e8f3ff] hover:text-[#0077e6] cursor-pointer"
            >
              <span>{{ label }}</span>
              <input
                :checked="enabledWidgets[key]"
                type="checkbox"
                class="accent-[#0077e6]"
                @change="toggleWidgetItem(key)"
              />
            </label>
            <template v-if="appWidgets.length > 0">
              <div class="border-t my-1 pt-1 px-2 text-[10px] font-semibold uppercase tracking-wide" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
                App Widgets
              </div>
              <label
                v-for="aw in appWidgets"
                :key="appWidgetKey(aw)"
                class="flex items-center justify-between rounded px-2 py-1 hover:bg-[#e8f3ff] hover:text-[#0077e6] cursor-pointer"
              >
                <span class="truncate">{{ aw.title || aw.app_name }}</span>
                <input
                  :checked="isWidgetEnabled(appWidgetKey(aw))"
                  type="checkbox"
                  class="accent-[#0077e6]"
                  @change="toggleWidgetItem(appWidgetKey(aw))"
                />
              </label>
            </template>
          </div>
        </div>

        <div class="flex-1 overflow-y-auto overflow-x-hidden p-3 flex flex-col gap-3" @dragleave.self="widgetDropTarget = null">
          <!-- 1. Connected Users Widget -->
          <div
            v-if="enabledWidgets.users && widgetDropTarget?.key === 'users' && widgetDropTarget.position === 'before'"
            :style="{ order: getWidgetOrder('users') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('users')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.users"
            draggable="true"
            :style="{ order: getWidgetOrder('users'), backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
            class="rounded-xl border p-3 text-xs space-y-2.5 min-w-0 shadow-sm cursor-grab active:cursor-grabbing transition"
            :class="draggingWidget === 'users' ? 'opacity-45 scale-[0.98] border-dashed ring-2 ring-[#0077e6]/40' : ''"
            @dragstart="onWidgetDragStart('users')"
            @dragover.prevent="onWidgetDragOver($event, 'users')"
            @dragend="clearWidgetDragState"
            @drop="onWidgetDrop('users')"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-1.5 min-w-0">
                <span class="text-[10px] opacity-40 select-none" title="Drag to reorder">&#8942;&#8942;</span>
                <Users class="h-4 w-4 text-[#0077e6] shrink-0" />
                <span class="font-semibold truncate">Connected Users</span>
              </div>
              <span class="font-mono text-[11px] shrink-0" style="color: var(--puq-text-muted);">{{ sessions.length }}</span>
            </div>
            <div class="max-h-36 overflow-y-auto space-y-1.5 pr-0.5">
              <div
                v-for="sess in sessions"
                :key="sess.id"
                class="flex items-center gap-2 rounded-lg px-1.5 py-1 hover:bg-black/5 text-[11px]"
              >
                <User class="h-3.5 w-3.5 shrink-0" style="color: var(--puq-text-muted);" />
                <div class="min-w-0 flex-1 grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-2">
                  <span class="font-medium truncate" :title="`${sess.username} @ ${sess.client_ip}`">
                    {{ sess.username }} · {{ sess.client_ip }}
                  </span>
                  <span style="color: var(--puq-text-muted);">{{ sess.protocol }}</span>
                  <span class="font-mono tabular-nums" style="color: var(--puq-text-muted);">{{ formatSessionDuration(sess.connected_at) }}</span>
                </div>
                <button
                  v-if="!sess.is_current"
                  type="button"
                  title="Disconnect session"
                  class="text-rose-500 hover:text-rose-600 shrink-0 cursor-pointer"
                  :disabled="revokingSessionID === sess.id"
                  @click.stop="revokeSession(sess)"
                >
                  <PuqLoader v-if="revokingSessionID === sess.id" variant="spinner" class="h-3.5 w-3.5" />
                  <MinusCircle v-else class="h-3.5 w-3.5" />
                </button>
                <span v-else class="text-[10px] text-[#0077e6] font-mono shrink-0" title="Current session">you</span>
              </div>
              <div v-if="sessions.length === 0" class="text-[11px] py-1" style="color: var(--puq-text-muted);">No active sessions.</div>
            </div>
          </div>

          <!-- 2. Storage Widget -->
          <div
            v-if="enabledWidgets.users && widgetDropTarget?.key === 'users' && widgetDropTarget.position === 'after'"
            :style="{ order: getWidgetOrder('users') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('users')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.storage && widgetDropTarget?.key === 'storage' && widgetDropTarget.position === 'before'"
            :style="{ order: getWidgetOrder('storage') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('storage')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.storage"
            draggable="true"
            :style="{ order: getWidgetOrder('storage'), backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
            class="rounded-xl border p-3 text-xs space-y-3 cursor-pointer shadow-sm hover:border-[#0077e6]/50 transition min-w-0"
            :class="draggingWidget === 'storage' ? 'opacity-45 scale-[0.98] border-dashed ring-2 ring-[#0077e6]/40' : ''"
            @dragstart="onWidgetDragStart('storage')"
            @dragover.prevent="onWidgetDragOver($event, 'storage')"
            @dragend="clearWidgetDragState"
            @drop="onWidgetDrop('storage')"
            @click="openApp('storage-manager', 'overview')"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-1.5 min-w-0">
                <span class="text-[10px] opacity-40 select-none" title="Drag to reorder">&#8942;&#8942;</span>
                <HardDrive class="h-4 w-4 text-amber-500 shrink-0" />
                <span class="font-semibold truncate">Storage</span>
              </div>
              <span class="font-mono text-[11px] text-emerald-600 shrink-0">{{ storageOverview ? `${storageOverview.volumes.length} vol(s)` : storageLoadAttempted ? 'n/a' : '...' }}</span>
            </div>

            <div class="space-y-3">
              <div
                v-for="vol in storageOverview?.volumes || []"
                :key="vol.id"
                class="flex items-start gap-2.5 rounded-lg p-1 -mx-1 hover:bg-black/5 transition"
                @click.stop="openApp('storage-manager', `pool-${vol.pool_id}`)"
              >
                <div
                  class="relative flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border text-[#0077e6]"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
                >
                  <Box class="h-4 w-4" />
                  <span
                    class="absolute -bottom-1 -right-1 flex h-3.5 w-3.5 items-center justify-center rounded-full text-[9px] text-white font-bold"
                    :class="volWidgetStatus(vol).badgeClass"
                  >
                    <PuqLoader v-if="volWidgetStatus(vol).spinning" variant="spinner" class="h-2.5 w-2.5" />
                    <template v-else-if="volWidgetStatus(vol).degraded">!</template>
                    <template v-else>&#10003;</template>
                  </span>
                </div>
                <div class="min-w-0 flex-1 space-y-1">
                  <div class="text-xs font-medium truncate">
                    {{ vol.name }}
                    <span :class="volWidgetStatus(vol).textClass">({{ volWidgetStatus(vol).label }})</span>
                  </div>
                  <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                    <div
                      class="h-full bg-[#0077e6] transition-all"
                      :style="{ width: `${vol.total_bytes ? Math.max(3, (vol.used_bytes * 100) / vol.total_bytes) : 3}%` }"
                    />
                  </div>
                  <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">
                    <span class="text-[#0077e6]">{{ formatBytesGiB(vol.used_bytes) }}</span>
                    <span> | {{ formatBytesGiB(vol.free_bytes) }} free</span>
                  </div>
                </div>
              </div>
              <div v-if="storageOverview && storageOverview.volumes.length === 0" class="text-[11px]" style="color: var(--puq-text-muted);">
                No encrypted Btrfs volumes created yet. Click to open Storage Manager.
              </div>
              <div v-else-if="!storageOverview && storageLoadAttempted" class="text-[11px] text-amber-600">
                Storage overview is unavailable. Click to retry.
              </div>
              <div v-else-if="!storageOverview" class="text-[11px]" style="color: var(--puq-text-muted);">
                Loading storage overview...
              </div>
            </div>
          </div>

          <!-- 3. System Health Widget -->
          <div
            v-if="enabledWidgets.storage && widgetDropTarget?.key === 'storage' && widgetDropTarget.position === 'after'"
            :style="{ order: getWidgetOrder('storage') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('storage')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.health && widgetDropTarget?.key === 'health' && widgetDropTarget.position === 'before'"
            :style="{ order: getWidgetOrder('health') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('health')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.health"
            draggable="true"
            :style="{ order: getWidgetOrder('health'), backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
            class="rounded-xl border p-3 text-xs space-y-3 min-w-0 shadow-sm cursor-grab active:cursor-grabbing transition"
            :class="draggingWidget === 'health' ? 'opacity-45 scale-[0.98] border-dashed ring-2 ring-[#0077e6]/40' : ''"
            @dragstart="onWidgetDragStart('health')"
            @dragover.prevent="onWidgetDragOver($event, 'health')"
            @dragend="clearWidgetDragState"
            @drop="onWidgetDrop('health')"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-1.5 min-w-0">
                <span class="text-[10px] opacity-40 select-none" title="Drag to reorder">&#8942;&#8942;</span>
                <ShieldCheck class="h-4 w-4 text-[#0077e6] shrink-0" />
                <span class="font-semibold truncate">System Health</span>
              </div>
              <span class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ state.os_version }}</span>
            </div>

            <div class="flex items-center gap-3 py-1">
              <PuqLoader v-if="healthOverallTone === 'syncing'" variant="spinner" class="h-11 w-11 shrink-0" />
              <div
                v-else
                class="flex h-11 w-11 shrink-0 items-center justify-center rounded-full"
                :class="
                  healthOverallTone === 'healthy'
                    ? 'bg-emerald-500 text-white'
                    : healthOverallTone === 'warn'
                      ? 'bg-amber-500 text-white'
                      : 'bg-rose-500 text-white'
                "
              >
                <CheckCircle2 v-if="healthOverallTone === 'healthy'" class="h-6 w-6" />
                <AlertTriangle v-else class="h-6 w-6" />
              </div>
              <div class="min-w-0">
                <div
                  class="text-base font-semibold leading-tight"
                  :class="
                    healthOverallTone === 'healthy'
                      ? 'text-emerald-600'
                      : healthOverallTone === 'syncing'
                        ? 'text-[#0077e6]'
                        : healthOverallTone === 'warn'
                          ? 'text-amber-600'
                          : 'text-rose-600'
                  "
                >
                  {{ healthOverallLabel }}
                </div>
                <div class="text-[11px] leading-snug" style="color: var(--puq-text-muted);">
                  {{ healthOverallSummary }}
                </div>
              </div>
            </div>

            <div class="space-y-1.5 text-[11px] border-t pt-2" style="border-color: var(--puq-border);">
              <div class="flex items-center justify-between gap-2">
                <span style="color: var(--puq-text-muted);">Server name</span>
                <span class="font-mono font-medium truncate">{{ state.hostname }}</span>
              </div>
              <div class="flex items-center justify-between gap-2">
                <select
                  v-model="selectedLanNIC"
                  class="bg-transparent font-medium focus:outline-none cursor-pointer"
                  style="color: var(--puq-text-muted);"
                >
                  <option
                    v-for="(nic, idx) in sysInfo?.interfaces || []"
                    :key="nic.name"
                    :value="nic.name"
                    :style="{ backgroundColor: 'var(--puq-bg-window)', color: 'var(--puq-text)' }"
                  >
                    LAN {{ idx + 1 }} ({{ nic.name }})
                  </option>
                  <option v-if="(sysInfo?.interfaces.length ?? 0) === 0" value="">LAN 1</option>
                </select>
                <span class="font-mono text-[#0077e6] truncate">{{ lanPrimaryIP }}</span>
              </div>
              <div class="flex items-center justify-between gap-2">
                <span style="color: var(--puq-text-muted);">Uptime</span>
                <span class="font-mono tabular-nums">{{ telemetry ? formatClockUptime(liveUptimeSeconds) : '00:00:00' }}</span>
              </div>
            </div>
          </div>

          <!-- 4. Resource Monitor Widget -->
          <div
            v-if="enabledWidgets.health && widgetDropTarget?.key === 'health' && widgetDropTarget.position === 'after'"
            :style="{ order: getWidgetOrder('health') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('health')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.resources && widgetDropTarget?.key === 'resources' && widgetDropTarget.position === 'before'"
            :style="{ order: getWidgetOrder('resources') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('resources')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.resources"
            draggable="true"
            :style="{ order: getWidgetOrder('resources'), backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
            class="rounded-xl border p-3 text-xs space-y-2.5 cursor-pointer shadow-sm hover:border-[#0077e6]/50 transition min-w-0"
            :class="draggingWidget === 'resources' ? 'opacity-45 scale-[0.98] border-dashed ring-2 ring-[#0077e6]/40' : ''"
            @dragstart="onWidgetDragStart('resources')"
            @dragover.prevent="onWidgetDragOver($event, 'resources')"
            @dragend="clearWidgetDragState"
            @drop="onWidgetDrop('resources')"
            @click="openApp('resource-monitor')"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-1.5 min-w-0">
                <span class="text-[10px] opacity-40 select-none" title="Drag to reorder">&#8942;&#8942;</span>
                <Activity class="h-4 w-4 text-[#0077e6] shrink-0" />
                <span class="font-semibold truncate">Resource Monitor</span>
              </div>
              <span class="font-mono text-[10px]" style="color: var(--puq-text-muted);">Live</span>
            </div>

            <div class="space-y-1.5 text-[11px]">
              <div class="flex items-center gap-2">
                <span class="w-8 shrink-0" style="color: var(--puq-text-muted);">CPU</span>
                <div class="h-2 flex-1 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                  <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, telemetry?.cpu_percent ?? 0)}%` }" />
                </div>
                <span class="w-10 text-right font-mono tabular-nums">{{ (telemetry?.cpu_percent ?? 0).toFixed(0) }}%</span>
              </div>
              <div class="flex items-center gap-2">
                <span class="w-8 shrink-0" style="color: var(--puq-text-muted);">RAM</span>
                <div class="h-2 flex-1 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                  <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, telemetry?.mem_percent ?? 0)}%` }" />
                </div>
                <span class="w-10 text-right font-mono tabular-nums">{{ (telemetry?.mem_percent ?? 0).toFixed(0) }}%</span>
              </div>
              <div v-for="g in (telemetry?.gpus || [])" :key="g.id" class="flex items-center gap-2">
                <span class="w-8 shrink-0 truncate" :title="g.name" style="color: var(--puq-text-muted);">GPU{{ g.index }}</span>
                <div class="h-2 flex-1 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                  <div class="h-full bg-emerald-500 transition-all" :style="{ width: `${Math.min(100, g.util_percent ?? 0)}%` }" />
                </div>
                <span class="w-10 text-right font-mono tabular-nums">{{ (g.util_percent ?? 0).toFixed(0) }}%</span>
              </div>
            </div>

            <div class="flex items-center justify-between gap-2 text-[11px] pt-0.5" @click.stop>
              <select
                v-model="selectedNetMetricNIC"
                class="bg-transparent font-medium focus:outline-none cursor-pointer"
                style="color: var(--puq-text-muted);"
              >
                <option value="total" :style="{ backgroundColor: 'var(--puq-bg-window)', color: 'var(--puq-text)' }">Total</option>
                <option
                  v-for="nic in sysInfo?.interfaces || []"
                  :key="nic.name"
                  :value="nic.name"
                  :style="{ backgroundColor: 'var(--puq-bg-window)', color: 'var(--puq-text)' }"
                >
                  {{ nic.name }}
                </option>
              </select>
              <div class="flex items-center gap-2 font-mono text-[11px]">
                <span class="text-[#0077e6]">&uarr; {{ formatRateCompact(widgetNetSeries.curTx) }}</span>
                <span class="text-emerald-600">&darr; {{ formatRateCompact(widgetNetSeries.curRx) }}</span>
              </div>
            </div>

            <div class="flex items-stretch gap-1.5 h-20">
              <div class="flex flex-col justify-between text-[9px] font-mono py-0.5 text-right w-7 shrink-0" style="color: var(--puq-text-subtle);">
                <span v-for="t in widgetNetSeries.ticks" :key="t">{{ t }}</span>
              </div>
              <svg
                viewBox="0 0 100 100"
                preserveAspectRatio="none"
                class="flex-1 h-full rounded border block"
                style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
              >
                <line v-for="y in [20, 45, 70]" :key="y" x1="0" :y1="y" x2="100" :y2="y" stroke="rgba(148,163,184,0.25)" stroke-width="0.8" vector-effect="non-scaling-stroke" />
                <polyline :points="widgetNetSeries.txLine" fill="none" stroke="#0077e6" stroke-width="1.6" stroke-linejoin="round" vector-effect="non-scaling-stroke" />
                <polyline :points="widgetNetSeries.rxLine" fill="none" stroke="#16a34a" stroke-width="1.6" stroke-linejoin="round" vector-effect="non-scaling-stroke" />
              </svg>
            </div>
          </div>

          <!-- 5. Thermal & Sensors Widget -->
          <div
            v-if="enabledWidgets.resources && widgetDropTarget?.key === 'resources' && widgetDropTarget.position === 'after'"
            :style="{ order: getWidgetOrder('resources') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('resources')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.thermal && widgetDropTarget?.key === 'thermal' && widgetDropTarget.position === 'before'"
            :style="{ order: getWidgetOrder('thermal') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('thermal')"
          >
            Drop widget here
          </div>
          <div
            v-if="enabledWidgets.thermal"
            draggable="true"
            :style="{ order: getWidgetOrder('thermal'), backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
            class="rounded-xl border p-3 text-xs space-y-2.5 cursor-pointer shadow-sm hover:border-[#0077e6]/50 transition min-w-0"
            :class="draggingWidget === 'thermal' ? 'opacity-45 scale-[0.98] border-dashed ring-2 ring-[#0077e6]/40' : ''"
            @dragstart="onWidgetDragStart('thermal')"
            @dragover.prevent="onWidgetDragOver($event, 'thermal')"
            @dragend="clearWidgetDragState"
            @drop="onWidgetDrop('thermal')"
            @click="openApp('resource-monitor', 'sensors')"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-1.5 min-w-0">
                <span class="text-[10px] opacity-40 select-none" title="Drag to reorder">&#8942;&#8942;</span>
                <Thermometer class="h-4 w-4 text-amber-500 shrink-0" />
                <span class="font-semibold truncate">Thermal &amp; Sensors</span>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                <span
                  class="rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase"
                  :class="
                    thermalSensors?.overall_status === 'critical'
                      ? 'bg-rose-500/15 text-rose-500'
                      : thermalSensors?.overall_status === 'warning'
                        ? 'bg-amber-500/15 text-amber-500'
                        : 'bg-emerald-500/15 text-emerald-500'
                  "
                >
                  {{ thermalSensors?.overall_status || 'normal' }}
                </span>
                <button
                  type="button"
                  title="Cooling & Fan Control"
                  class="rounded p-0.5 hover:bg-black/5 transition cursor-pointer"
                  style="color: var(--puq-text-muted);"
                  @click.stop="openApp('control-panel', 'hardware-power')"
                >
                  <Settings class="h-3.5 w-3.5" />
                </button>
              </div>
            </div>

            <div class="space-y-1.5 text-[11px]">
              <div
                v-for="sr in thermalSensors?.widget_sensors || []"
                :key="sr.id"
                class="flex items-center justify-between gap-2"
              >
                <span class="truncate" :title="sr.name" style="color: var(--puq-text-muted);">{{ sr.name }}</span>
                <span
                  class="font-mono tabular-nums font-medium shrink-0"
                  :class="
                    sr.status === 'critical'
                      ? 'text-rose-500'
                      : sr.status === 'warning'
                        ? 'text-amber-500'
                        : ''
                  "
                >
                  {{ sr.standby ? 'Standby' : sr.unit === 'C' ? `${sr.value.toFixed(1)}°C` : `${sr.value} ${sr.unit}` }}
                </span>
              </div>
              <div
                v-if="!thermalSensors || (thermalSensors.widget_sensors || []).length === 0"
                class="text-[11px]"
                style="color: var(--puq-text-muted);"
              >
                No hardware sensors detected on this host.
              </div>
            </div>

            <div
              class="flex items-center justify-between gap-2 text-[10px] border-t pt-1.5"
              style="border-color: var(--puq-border); color: var(--puq-text-muted);"
            >
              <span class="truncate">Fan: {{ fanCtrlStatus?.state === 'MANUAL' ? 'Zone Controller' : fanCtrlStatus?.state === 'FAILSAFE' ? 'Fail-Safe' : (thermalSensors?.summary?.fan_mode || 'Hardware Auto') }}</span>
              <span v-if="(thermalSensors?.active_alarms?.length ?? 0) > 0" class="text-rose-500 font-semibold shrink-0">
                {{ thermalSensors?.active_alarms?.length }} alarm(s)
              </span>
              <span v-else-if="thermalSensors?.summary?.active_fan_count" class="font-mono tabular-nums shrink-0">
                {{ thermalSensors.summary.active_fan_count }} fan(s)
              </span>
            </div>
          </div>

          <!-- 6. App Widgets (TASK-084) -->
          <div
            v-if="enabledWidgets.thermal && widgetDropTarget?.key === 'thermal' && widgetDropTarget.position === 'after'"
            :style="{ order: getWidgetOrder('thermal') }"
            class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
            @dragover.prevent
            @drop="onWidgetDrop('thermal')"
          >
            Drop widget here
          </div>
          <template v-for="aw in appWidgets" :key="aw.app_id">
            <div
              v-if="isWidgetEnabled(appWidgetKey(aw)) && widgetDropTarget?.key === appWidgetKey(aw) && widgetDropTarget.position === 'before'"
              :style="{ order: getWidgetOrder(appWidgetKey(aw)) }"
              class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
              @dragover.prevent
              @drop="onWidgetDrop(appWidgetKey(aw))"
            >
              Drop widget here
            </div>
            <div
              v-show="isWidgetEnabled(appWidgetKey(aw))"
              draggable="true"
              :style="{ order: getWidgetOrder(appWidgetKey(aw)), backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
              class="rounded-xl border p-3 text-xs space-y-2.5 min-w-0 shadow-sm cursor-grab active:cursor-grabbing transition"
              :class="draggingWidget === appWidgetKey(aw) ? 'opacity-45 scale-[0.98] border-dashed ring-2 ring-[#0077e6]/40' : ''"
              @dragstart="onWidgetDragStart(appWidgetKey(aw))"
              @dragover.prevent="onWidgetDragOver($event, appWidgetKey(aw))"
              @dragend="clearWidgetDragState"
              @drop="onWidgetDrop(appWidgetKey(aw))"
            >
              <div class="flex items-center justify-between gap-2">
                <div class="flex items-center gap-1.5 min-w-0">
                  <span class="text-[10px] opacity-40 select-none" title="Drag to reorder">&#8942;&#8942;</span>
                  <span class="font-semibold truncate">{{ aw.title || aw.app_name }}</span>
                </div>
                <div class="flex items-center gap-1.5 shrink-0">
                  <span
                    class="rounded-full px-2 py-0.5 text-[10px] font-medium"
                    :class="aw.status === 'running' || aw.status === 'ok' ? 'bg-emerald-500/15 text-emerald-500' : 'bg-amber-500/15 text-amber-500'"
                  >
                    {{ aw.status }}
                  </span>
                  <button
                    type="button"
                    title="Hide widget"
                    class="rounded p-0.5 opacity-60 hover:opacity-100 hover:bg-black/5 cursor-pointer"
                    @click.stop="toggleWidgetItem(appWidgetKey(aw))"
                  >
                    <X class="h-3 w-3" />
                  </button>
                </div>
              </div>
              <div v-if="aw.data && Object.keys(aw.data).length > 0" class="space-y-1.5 text-[11px] rounded-lg border p-2" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border); color: var(--puq-text-muted);">
                <div v-for="(val, key) in aw.data" :key="String(key)" class="flex items-center justify-between gap-2">
                  <span class="truncate capitalize">{{ String(key).replace(/_/g, ' ') }}</span>
                  <span class="font-mono tabular-nums truncate" style="color: var(--puq-text);">{{ val }}</span>
                </div>
              </div>
              <div v-else class="text-[11px]" style="color: var(--puq-text-muted);">
                {{ aw.app_name }} widget active
              </div>
            </div>
            <div
              v-if="isWidgetEnabled(appWidgetKey(aw)) && widgetDropTarget?.key === appWidgetKey(aw) && widgetDropTarget.position === 'after'"
              :style="{ order: getWidgetOrder(appWidgetKey(aw)) }"
              class="h-12 rounded-xl border-2 border-dashed border-[#0077e6] bg-[#0077e6]/15 flex items-center justify-center text-[11px] font-semibold text-[#0077e6] shadow-inner transition-all"
              @dragover.prevent
              @drop="onWidgetDrop(appWidgetKey(aw))"
            >
              Drop widget here
            </div>
          </template>
        </div>
      </aside>
    </div>

    <!-- Main Menu Overlay (Fullscreen or Compact Launcher based on user Display Preferences) -->
    <div
      v-if="showMainMenu"
      data-no-modal-drag="true"
      :class="userPrefs?.main_menu_style === 'compact'
        ? 'fixed inset-0 top-11 z-[70] bg-slate-950/35 p-3'
        : 'fixed inset-0 top-11 z-[70] flex flex-col items-center justify-center bg-slate-950/75 backdrop-blur-lg p-6'"
      @click.self="showMainMenu = false; contextMenu = null"
    >
      <div
        :class="userPrefs?.main_menu_style === 'compact'
          ? 'w-full max-w-3xl rounded-2xl border border-white/15 bg-slate-900/95 p-4 shadow-2xl space-y-4 backdrop-blur-xl'
          : 'w-full max-w-[90rem] px-4 sm:px-10 space-y-6'"
      >
        <div class="flex justify-center">
          <PuqLogo variant="lockup" surface="dark" :class="userPrefs?.main_menu_style === 'compact' ? 'h-8' : 'h-10'" />
        </div>
        <div class="max-w-lg mx-auto">
          <input
            v-model="menuFilter"
            type="text"
            autofocus
            placeholder="Search applications..."
            class="w-full rounded-xl border border-white/20 bg-slate-900/90 px-4 py-2.5 text-sm text-slate-100 placeholder:text-slate-400 focus:border-[#0077e6] focus:outline-none"
          />
        </div>

        <div
          v-if="filteredMenuApps.length === 0"
          class="rounded-2xl border border-white/10 bg-slate-900/75 p-6 text-center text-xs text-slate-300"
        >
          No applications available for this account. Contact an administrator if access is required.
        </div>

        <div v-else :class="userPrefs?.main_menu_style === 'compact' ? 'grid grid-cols-2 sm:grid-cols-4 gap-3' : 'grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6 gap-4 sm:gap-5'">
          <button
            v-for="app in filteredMenuApps"
            :key="app.id"
            type="button"
            class="relative flex flex-col items-center gap-2 rounded-2xl border border-white/10 bg-slate-900/75 px-5 py-4 text-center hover:border-[#0077e6]/70 hover:bg-slate-800/85 transition cursor-pointer"
            @click="launchFromMenu(app.id)"
            @contextmenu.prevent.stop="openShortcutContextMenu($event, 'menu', app.id)"
          >
            <span
              v-if="shortcutSet.has(app.id)"
              class="absolute right-2.5 top-2.5 rounded-full bg-white/15 px-1.5 py-0.5 text-[9px] font-medium text-sky-200"
              title="Pinned on Desktop"
            >
              Desktop
            </span>
            <div v-if="app.kind === 'puqapp'" class="flex h-14 w-14 items-center justify-center rounded-2xl overflow-hidden bg-slate-800/80 text-white shadow-lg">
              <img v-if="app.iconUrl" :src="app.iconUrl" :alt="app.title" class="h-full w-full object-contain" />
              <Box v-else class="h-7 w-7" />
            </div>
            <div v-else class="flex h-14 w-14 items-center justify-center rounded-2xl bg-gradient-to-br text-white shadow-lg" :class="app.accent">
              <component :is="APP_ICONS[app.builtinId!]" class="h-7 w-7" />
            </div>
            <span class="text-xs font-semibold text-slate-100 leading-snug line-clamp-2 break-words">{{ app.title }}</span>
            <span class="text-[10px] text-slate-400 line-clamp-2">{{ app.subtitle }}</span>
            <span v-if="app.kind === 'puqapp' && app.effectiveMode === 'new_tab'" class="text-[9px] text-sky-300/80 flex items-center gap-0.5">
              <ExternalLink class="h-2.5 w-2.5" /> New Tab
            </span>
          </button>
        </div>
      </div>
    </div>

    <!-- Shortcut Right-Click Context Menu -->
    <div
      v-if="contextMenu"
      :style="{
        left: `${contextMenu.x}px`,
        top: `${contextMenu.y}px`,
        backgroundColor: 'var(--puq-bg-window)',
        borderColor: 'var(--puq-border-strong)',
        color: 'var(--puq-text)',
      }"
      class="fixed z-[90] w-56 rounded-xl border p-1.5 shadow-2xl text-xs"
      @click.stop
    >
      <template v-if="findMenuEntry(contextMenu.appId)?.kind === 'puqapp'">
        <button
          v-if="findMenuEntry(contextMenu.appId)?.openMode !== 'new_tab'"
          type="button"
          class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
          @click="launchFromMenu(contextMenu.appId, 'window')"
        >
          <Box class="h-3.5 w-3.5" />
          <span>Open in Window</span>
        </button>
        <button
          v-if="findMenuEntry(contextMenu.appId)?.openMode !== 'window'"
          type="button"
          class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
          @click="launchFromMenu(contextMenu.appId, 'new_tab')"
        >
          <ExternalLink class="h-3.5 w-3.5" />
          <span>Open in New Tab</span>
        </button>
        <template v-if="findMenuEntry(contextMenu.appId)?.openMode === 'both'">
          <div class="my-1 border-t" style="border-color: var(--puq-border);" />
          <button
            type="button"
            class="w-full flex items-center justify-between rounded-lg px-3 py-1.5 text-left text-[11px] hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
            @click="setUserAppOpenMode(contextMenu.appId, 'window'); contextMenu = null"
          >
            <span>Default: Desktop Window</span>
            <span v-if="findMenuEntry(contextMenu.appId)?.effectiveMode === 'window'" class="text-[#0077e6] font-bold">&#10003;</span>
          </button>
          <button
            type="button"
            class="w-full flex items-center justify-between rounded-lg px-3 py-1.5 text-left text-[11px] hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
            @click="setUserAppOpenMode(contextMenu.appId, 'new_tab'); contextMenu = null"
          >
            <span>Default: New Tab</span>
            <span v-if="findMenuEntry(contextMenu.appId)?.effectiveMode === 'new_tab'" class="text-[#0077e6] font-bold">&#10003;</span>
          </button>
        </template>
      </template>
      <button
        v-else
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="launchFromMenu(contextMenu.appId)"
      >
        <component :is="APP_ICONS[contextMenu.appId as AppId]" class="h-3.5 w-3.5" />
        <span>Open {{ getAppDef(contextMenu.appId as AppId).title }}</span>
      </button>

      <button
        v-if="contextMenu.source === 'desktop' || shortcutSet.has(contextMenu.appId)"
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left text-rose-600 hover:bg-rose-500/10 transition cursor-pointer"
        @click="removeShortcutFromDesktop(contextMenu.appId)"
      >
        <Trash2 class="h-3.5 w-3.5" />
        <span>Remove Shortcut</span>
      </button>

      <button
        v-else
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="addShortcutToDesktop(contextMenu.appId)"
      >
        <Plus class="h-3.5 w-3.5" />
        <span>Add to Desktop</span>
      </button>
    </div>

    <!-- Desktop Background Context Menu -->
    <div
      v-if="desktopCtxMenu"
      :style="{ left: `${desktopCtxMenu.x}px`, top: `${desktopCtxMenu.y}px`, backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border-strong)', color: 'var(--puq-text)' }"
      class="fixed z-[90] w-52 rounded-xl border p-1.5 shadow-2xl text-xs"
      @click.stop
    >
      <button
        v-if="canUseApp('file-manager')"
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="openApp('file-manager'); desktopCtxMenu = null"
      >
        <FolderOpen class="h-3.5 w-3.5 text-sky-500" />
        <span>Open File Manager</span>
      </button>
      <button
        v-if="canUseApp('control-panel')"
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="openApp('control-panel'); desktopCtxMenu = null"
      >
        <Settings class="h-3.5 w-3.5 text-slate-500" />
        <span>Open Control Panel</span>
      </button>
      <button
        v-if="canUseApp('storage-manager')"
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="openApp('storage-manager'); desktopCtxMenu = null"
      >
        <HardDrive class="h-3.5 w-3.5 text-emerald-500" />
        <span>Open Storage Manager</span>
      </button>
      <button
        v-if="canUseApp('resource-monitor')"
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="openApp('resource-monitor'); desktopCtxMenu = null"
      >
        <Activity class="h-3.5 w-3.5 text-amber-500" />
        <span>Open Resource Monitor</span>
      </button>
      <div
        v-if="canUseApp('file-manager') || canUseApp('control-panel') || canUseApp('storage-manager') || canUseApp('resource-monitor')"
        class="my-1 border-t"
        style="border-color: var(--puq-border);"
      />
      <button
        v-if="canUseWidgets"
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="toggleWidgetsButton(); desktopCtxMenu = null"
      >
        <PanelRight class="h-3.5 w-3.5" />
        <span>{{ showWidgets ? 'Hide Widgets Panel' : 'Show Widgets Panel' }}</span>
      </button>
      <button
        type="button"
        class="w-full flex items-center gap-2 rounded-lg px-3 py-2 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
        @click="openPersonal('account'); desktopCtxMenu = null"
      >
        <User class="h-3.5 w-3.5" />
        <span>Personal Settings</span>
      </button>
    </div>

    <!-- Centralized Notification Center Slide-over -->
    <NotificationDrawer
      :open="showNotifications"
      :items="displayNotifications"
      :on-clear-all="clearAllNotifications"
      @close="showNotifications = false"
      @refresh="void fetchNotifications()"
      @show-all="showNotifications = false; openApp('notifications')"
      @navigate="(appId, section) => openApp(appId, section)"
    />

    <!-- Restart / Shut Down Confirmation Dialog -->
    <div
      v-if="confirmPowerAction"
      class="fixed inset-0 z-[85] flex items-center justify-center bg-slate-950/35 p-4"
      @click.self="!powerSending && (confirmPowerAction = null)"
    >
      <div
        class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <WindowLoaderOverlay :loading="powerSending || powerPreflightLoading" :label="powerPreflightLoading ? 'Checking active storage tasks...' : 'Sending command...'" />
        <header
          data-drag-handle="true"
          class="flex items-center justify-between border-b px-5 py-3 text-sm font-semibold"
          style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
        >
          <span>{{ confirmPowerAction === 'restart' ? 'Restart System' : 'Shut Down System' }}</span>
          <button
            type="button"
            class="rounded p-1 hover:bg-black/5 cursor-pointer"
            style="color: var(--puq-text-muted);"
            @click="!powerSending && (confirmPowerAction = null)"
          >
            <X class="h-4 w-4" />
          </button>
        </header>
        <div class="p-6 space-y-4">
          <div class="text-sm font-medium leading-relaxed">
            {{ confirmPowerAction === 'restart' ? 'Are you sure you want to restart?' : 'Are you sure you want to shut down?' }}
          </div>

        <div
          v-if="(powerPreflight?.critical_tasks.length ?? 0) > 0"
          class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs space-y-2"
        >
          <div class="flex items-center gap-1.5 font-semibold text-rose-600">
            <AlertTriangle class="h-4 w-4 shrink-0" />
            <span>Critical storage tasks running</span>
          </div>
          <ul class="space-y-1 text-[11px]">
            <li v-for="(t, i) in powerPreflight?.critical_tasks || []" :key="i" class="flex items-center justify-between gap-2">
              <span class="truncate"><strong>{{ t.target }}</strong> &mdash; {{ t.label }}</span>
              <span v-if="t.percent > 0" class="font-mono shrink-0">{{ t.percent.toFixed(1) }}%</span>
            </li>
          </ul>
          <label class="flex items-start gap-2 pt-1 text-[11px] cursor-pointer select-none">
            <input v-model="powerForceAck" type="checkbox" class="mt-0.5 accent-rose-600" />
            <span>I understand interrupting active RAID/volume modifications may cause corruption — proceed anyway.</span>
          </label>
        </div>

        <div
          v-if="(powerPreflight?.warning_tasks.length ?? 0) > 0"
          class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs space-y-1.5"
        >
          <div class="font-semibold text-amber-700">Background storage tasks active (will resume on boot):</div>
          <ul class="space-y-1 text-[11px]">
            <li v-for="(t, i) in powerPreflight?.warning_tasks || []" :key="i" class="flex items-center justify-between gap-2">
              <span class="truncate"><strong>{{ t.target }}</strong> &mdash; {{ t.label }}</span>
              <span v-if="t.percent > 0" class="font-mono shrink-0">{{ t.percent.toFixed(1) }}%</span>
            </li>
          </ul>
        </div>

        <InlineErrorAlert :message="powerErr" />

        <div class="flex justify-end gap-2.5 pt-1">
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="confirmPowerAction = null"
          >
            Cancel
          </button>
          <button
            type="button"
            class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer"
            :disabled="(powerPreflight?.critical_tasks.length ?? 0) > 0 && !powerForceAck"
            @click="executePowerAction"
          >
            OK
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- Support PUQ-NAS Donation Modal -->
    <div
      v-if="showDonateModal"
      data-no-modal-drag="true"
      class="fixed inset-0 z-[100] flex items-center justify-center bg-slate-950/60 backdrop-blur-sm p-4"
      @click.self="closeDonateModal"
    >
      <div
        class="w-full max-w-sm rounded-2xl border shadow-2xl overflow-hidden"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <div
          class="flex items-center justify-between px-5 py-3.5 text-white"
          style="background: linear-gradient(135deg, #090d1f 0%, #4c1d95 55%, #0077e6 100%);"
        >
          <div class="flex items-center gap-2 font-semibold text-sm">
            <PuqLogo variant="cube" class="h-6 w-6" />
            <span>Support PUQ-NAS</span>
          </div>
          <button type="button" class="cursor-pointer text-white/80 hover:text-white" aria-label="Close" @click="closeDonateModal">
            <X class="h-4 w-4" />
          </button>
        </div>
        <div class="p-5 space-y-4 text-center">
          <p class="text-xs leading-relaxed" style="color: var(--puq-text-muted);">
            If you find PUQ-NAS useful, you can support its development with a donation via PayPal.
          </p>
          <div class="mx-auto flex min-h-[200px] w-[200px] items-center justify-center rounded-xl border p-2" style="border-color: var(--puq-border-strong); background-color: #ffffff;">
            <PuqLoader v-if="donateQrLoading" variant="float" class="h-12 w-12" />
            <div v-else-if="donateQrError" class="px-3 text-[11px] text-rose-600">{{ donateQrError }}</div>
            <img v-else-if="donateQrDataUrl" :src="donateQrDataUrl" alt="PayPal donation QR code" class="h-48 w-48" />
          </div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">
            Scan the QR code with your phone or use the button below.
          </div>
          <a
            :href="PAYPAL_DONATE_URL"
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex w-full items-center justify-center gap-2 rounded-xl bg-[#0077e6] px-4 py-2.5 text-xs font-semibold text-white hover:bg-[#0066cc]"
          >
            <HeartHandshake class="h-4 w-4" />
            <span>Donate via PayPal</span>
            <ExternalLink class="h-3.5 w-3.5" />
          </a>
          <button
            type="button"
            class="w-full rounded-xl border px-4 py-2 text-xs font-medium cursor-pointer hover:border-[#0077e6]"
            style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
            @click="closeDonateModal"
          >
            Close
          </button>
        </div>
      </div>
    </div>

    <!-- Active Reboot / Shutdown / Offline Overlay -->
    <PowerStateOverlay
      v-if="activePowerMode"
      :mode="activePowerMode"
      :hostname="state.hostname"
      :remaining-seconds="rebootCountdown"
      :status-note="powerStatusNote"
      @check-now="checkPoweredOffConnectionNow"
    />

    <!-- Unexpected Connection Loss Watchdog Overlay -->
    <div
      v-else-if="connectionLost"
      data-no-modal-drag="true"
      class="fixed inset-0 z-[95] flex items-center justify-center bg-slate-950/65 backdrop-blur-sm p-6 select-none"
    >
      <div
        class="w-full max-w-md rounded-2xl border p-7 text-center shadow-2xl space-y-4"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <PuqLogo variant="cube" class="h-12 w-12 mx-auto" />
        <h2 class="text-base font-semibold flex items-center justify-center gap-2">
          <WifiOff class="h-4 w-4 text-rose-500" />
          <span>Connection to {{ state.hostname }} lost</span>
        </h2>
        <p class="text-xs leading-relaxed" style="color: var(--puq-text-muted);">
          {{ reconnectNote }}
        </p>
        <div class="inline-flex items-center gap-2 rounded-full border px-3.5 py-1.5 text-[11px] font-mono" style="border-color: var(--puq-border);">
          <PuqLoader variant="chase" class="h-4 w-4" />
          <span>Monitoring link &amp; boot state</span>
        </div>
        <div>
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-4 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-50 cursor-pointer"
            :disabled="watchdogChecking"
            @click="retryConnectionNow"
          >
            <PuqLoader v-if="watchdogChecking" variant="spinner" class="h-3.5 w-3.5" />
            <RefreshCw v-else class="h-3.5 w-3.5" />
            <span>Check Connection Now</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Session Expired / Server Restart Authentication Overlay -->
    <div
      v-else-if="authRequired"
      data-no-modal-drag="true"
      class="fixed inset-0 z-[95] flex items-center justify-center bg-slate-950/95 backdrop-blur-md p-6 select-none"
    >
      <div
        class="w-full max-w-md rounded-2xl border p-7 text-center shadow-2xl space-y-4"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <PuqLogo variant="cube" class="h-12 w-12 mx-auto" />
        <h2 class="text-base font-semibold">
          {{ authReason === 'locked' ? `Vault locked on ${state.hostname}` : 'Authentication required' }}
        </h2>
        <p class="text-xs leading-relaxed" style="color: var(--puq-text-muted);">
          {{ authNote }}
        </p>
        <div>
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-2 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-70 cursor-pointer"
            :disabled="redirectingToSignIn"
            @click="goToSignIn"
          >
            <PuqLoader v-if="redirectingToSignIn" variant="spinner" class="h-3.5 w-3.5" />
            <LogOut v-else class="h-3.5 w-3.5" />
            <span>{{ redirectingToSignIn ? 'Opening Sign In...' : (authReason === 'locked' ? 'Unlock & Sign In' : 'Sign In') }}</span>
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
