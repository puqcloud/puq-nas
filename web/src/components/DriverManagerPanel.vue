<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import {
  AlertTriangle,
  Box,
  CheckCircle2,
  Cpu,
  Download,
  ExternalLink,
  FileCheck2,
  HardDrive,
  Link2,
  Play,
  RefreshCw,
  RotateCcw,
  Share2,
  ShieldCheck,
  Square,
  Trash2,
  Upload,
  X,
} from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import { onServerEvent } from '../desktop/useEventStream'
import type {
  DriverOperationProgress,
  DriversOverviewResponse,
  DriverStatusView,
  DriverVersionOption,
  HostGPUTarget,
} from '../desktop/types'

interface AppGPUSummary {
  id: string
  name: string
  status: string
  assigned_gpus?: string[]
}

const props = defineProps<{
  isAdmin?: boolean
}>()

const emit = defineEmits<{
  (e: 'open-storage-locations'): void
  (e: 'open-device-manager'): void
}>()

const overview = ref<DriversOverviewResponse | null>(null)
const loading = ref(true)
const acting = ref<string | null>(null)
const errMsg = ref<string | null>(null)
const okMsg = ref<string | null>(null)
watch(okMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Driver Manager')
    okMsg.value = null
  }
})
const activeTab = ref<'drivers' | 'cdi' | 'licenses'>('drivers')

// Selected version per catalog driver (e.g. NVIDIA stable branches)
const selectedVersions = reactive<Record<string, string>>({})
// Live operations keyed by driver_id
const operations = reactive<Record<string, DriverOperationProgress>>({})
const expandedOpLogs = reactive<Record<string, boolean>>({})

// Per-app GPU sharing overview & quick assignment
const installedApps = ref<AppGPUSummary[]>([])
const appGPUDrafts = reactive<Record<string, string[]>>({})
const savingAppGPU = ref<string | null>(null)

// EULA Modal
const eulaDriver = ref<DriverStatusView | null>(null)
const eulaTargetVersion = ref('')
const eulaInstallAfterAccept = ref(false)
const eulaAgreed = ref(false)

// Upload .puqdrv Modal
const showUploadModal = ref(false)
const uploadFile = ref<File | null>(null)
const uploadAcceptEula = ref(false)
const uploading = ref(false)

// Repository Modal
const showRepoModal = ref(false)
const repoDraft = ref('')

let pollTimer: number | null = null
let unsubProgressSSE: (() => void) | null = null
let unsubStorageSSE: (() => void) | null = null
let unsubAppsSSE: (() => void) | null = null

const driversList = computed(() => overview.value?.drivers || [])
const cdiSpecs = computed(() => overview.value?.cdi_specs || [])
const acceptedLicenses = computed(() => overview.value?.accepted_licenses || [])
const gpuTargets = computed<HostGPUTarget[]>(() => overview.value?.gpu_targets || [])
const gpuTools = computed(() => overview.value?.gpu_tools)
const igpuBiosHint = computed(() => overview.value?.igpu_bios_hint || null)

function findDriverById(id?: string): DriverStatusView | null {
  if (!id) return null
  return driversList.value.find((d) => d.id === id) || null
}

const hasRunningOperation = computed(() =>
  Object.values(operations).some((op) => op && op.state === 'running'),
)

function fmtBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i <= 1 ? 0 : 1)} ${units[i]}`
}

function fmtSpeed(bps?: number): string {
  if (!bps || bps <= 0) return ''
  const mb = bps / (1024 * 1024)
  if (mb >= 1) return `${mb.toFixed(1)} MB/s`
  return `${(bps / 1024).toFixed(0)} KB/s`
}

function selectedVersionOption(drv: DriverStatusView): DriverVersionOption | null {
  if (!drv.available_versions || drv.available_versions.length === 0) return null
  const sel = selectedVersions[drv.id]
  return (
    drv.available_versions.find((v) => v.version === sel) ||
    drv.available_versions.find((v) => v.recommended) ||
    drv.available_versions[0] ||
    null
  )
}

function effectiveTargetVersion(drv: DriverStatusView): string {
  const opt = selectedVersionOption(drv)
  return opt ? opt.version : drv.version
}

function hasLegacyMatchedNVIDIA(drv: DriverStatusView): boolean {
  if (drv.id !== 'nvidia-gpu-driver') return false
  return drv.matched_devices.some((d) => {
    const n = d.name.toLowerCase()
    return (
      n.includes('gp10') ||
      n.includes('gm10') ||
      n.includes('gm20') ||
      n.includes('gv100') ||
      n.includes('pascal') ||
      n.includes('maxwell') ||
      n.includes('quadro p') ||
      n.includes('quadro m') ||
      n.includes('gtx 10') ||
      n.includes('gtx 9') ||
      n.includes('gtx 750') ||
      n.includes('tesla p') ||
      n.includes('tesla m')
    )
  })
}

function isOnlineInstallBlockedReason(drv: DriverStatusView): string {
  if (!overview.value?.system_apps_ready) {
    return 'Configure System Applications (@puq-system) in Storage Locations first.'
  }
  if (drv.install_mode === 'package_or_repo' && (drv.available_versions?.length || 0) > 0) {
    if (!overview.value?.temp_storage_ready) {
      return 'Configure Temporary Storage (@puq-temp) in Storage Locations to download and compile NVIDIA drivers.'
    }
    if (!overview.value?.docker_engine_ready) {
      return 'Configure Docker Engine (@puq-docker) in Storage Locations so the isolated kernel module builder can run.'
    }
  }
  return ''
}

function clearPoll() {
  if (pollTimer !== null) {
    window.clearTimeout(pollTimer)
    pollTimer = null
  }
}

function schedulePoll() {
  clearPoll()
  if (hasRunningOperation.value) {
    pollTimer = window.setTimeout(() => void pollOperations(), 1500)
  }
}

async function pollOperations() {
  try {
    const res = await fetch('/api/v1/drivers/operations', { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as { operations?: DriverOperationProgress[] }
      let finishedAny = false
      for (const op of data.operations || []) {
        const prev = operations[op.driver_id]
        operations[op.driver_id] = op
        if (prev?.state === 'running' && op.state !== 'running') {
          finishedAny = true
        }
      }
      if (finishedAny) {
        await fetchOverview(true)
      }
    }
  } catch {
    // ignore transient poll errors
  } finally {
    schedulePoll()
  }
}

async function fetchAppsForGPU() {
  if (!props.isAdmin) return
  try {
    const res = await fetch('/api/v1/apps', { cache: 'no-store' })
    if (!res.ok) return
    const data = (await res.json()) as { apps?: AppGPUSummary[] }
    installedApps.value = data.apps || []
    for (const a of installedApps.value) {
      appGPUDrafts[a.id] = [...(a.assigned_gpus || [])]
    }
  } catch {
    // apps daemon might still be starting
  }
}

function appsUsingGPUTarget(cdiDevice: string): string[] {
  return installedApps.value
    .filter((a) => (a.assigned_gpus || []).includes(cdiDevice))
    .map((a) => a.name)
}

function toggleAppGPUDraft(appId: string, cdiDevice: string) {
  const cur = appGPUDrafts[appId] || []
  const idx = cur.indexOf(cdiDevice)
  if (idx >= 0) {
    appGPUDrafts[appId] = cur.filter((x) => x !== cdiDevice)
  } else {
    appGPUDrafts[appId] = [...cur, cdiDevice]
  }
}

function appGPUDraftDirty(app: AppGPUSummary): boolean {
  const a = [...(app.assigned_gpus || [])].sort().join(',')
  const b = [...(appGPUDrafts[app.id] || [])].sort().join(',')
  return a !== b
}

async function saveAppGPUs(app: AppGPUSummary) {
  savingAppGPU.value = app.id
  errMsg.value = null
  okMsg.value = null
  try {
    const gpus = appGPUDrafts[app.id] || []
    const res = await fetch(`/api/v1/apps/${encodeURIComponent(app.id)}/gpus`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ gpus }),
    })
    const payload = (await res.json().catch(() => ({}))) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    okMsg.value =
      gpus.length > 0
        ? `Assigned ${gpus.join(', ')} to ${app.name}.`
        : `Cleared GPU passthrough for ${app.name}.`
    await fetchAppsForGPU()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to update application GPU assignment'
  } finally {
    savingAppGPU.value = null
  }
}

let driversInFlight: Promise<void> | null = null

async function fetchOverview(quiet = false) {
  if (driversInFlight) return driversInFlight
  if (!quiet && !overview.value) loading.value = true
  errMsg.value = null
  driversInFlight = (async () => {
    try {
      const [res] = await Promise.all([
        fetchWithTimeout('/api/v1/drivers', { cache: 'no-store' }, 8000),
        fetchAppsForGPU(),
      ])
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
      overview.value = payload as DriversOverviewResponse
      repoDraft.value = overview.value.repository_url || ''

      for (const drv of overview.value.drivers || []) {
        if (drv.available_versions && drv.available_versions.length > 0 && !selectedVersions[drv.id]) {
          const matchInstalled = drv.installed
            ? drv.available_versions.find((v) => v.version === drv.version)
            : null
          const def =
            matchInstalled ||
            drv.available_versions.find((v) => v.recommended) ||
            drv.available_versions[0]
          if (def) selectedVersions[drv.id] = def.version
        }
      }
      for (const op of overview.value.active_operations || []) {
        operations[op.driver_id] = op
      }
      schedulePoll()
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Failed to load Driver Manager'
    } finally {
      loading.value = false
      driversInFlight = null
    }
  })()
  return driversInFlight
}

function openLicenseModal(drv: DriverStatusView, installAfter = false) {
  eulaDriver.value = drv
  eulaTargetVersion.value = effectiveTargetVersion(drv)
  eulaInstallAfterAccept.value = installAfter
  eulaAgreed.value = false
}

async function confirmAcceptLicense() {
  if (!eulaDriver.value || !eulaAgreed.value) return
  const drv = eulaDriver.value
  const targetVer = eulaTargetVersion.value || effectiveTargetVersion(drv)
  const shouldInstall = eulaInstallAfterAccept.value
  acting.value = drv.id
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/drivers/licenses/accept', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ package_id: drv.id, version: targetVer }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    eulaDriver.value = null
    await fetchOverview(true)
    if (shouldInstall) {
      await startOnlineInstall(drv, targetVer)
    } else {
      okMsg.value = `License accepted for ${drv.name} (${targetVer}).`
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to accept license'
  } finally {
    acting.value = null
  }
}

function handleInstallClick(drv: DriverStatusView) {
  if (drv.install_mode === 'package_or_repo' && !(drv.available_versions && drv.available_versions.length > 0)) {
    showUploadModal.value = true
    return
  }
  const blocked = isOnlineInstallBlockedReason(drv)
  if (blocked) {
    errMsg.value = blocked
    return
  }
  const targetVer = effectiveTargetVersion(drv)
  if (drv.requires_eula && !drv.license_accepted) {
    openLicenseModal(drv, true)
    return
  }
  void startOnlineInstall(drv, targetVer)
}

async function startOnlineInstall(drv: DriverStatusView, version: string) {
  acting.value = drv.id
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch(`/api/v1/drivers/${encodeURIComponent(drv.id)}/install`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ version, async: true }),
    })
    const payload = (await res.json().catch(() => ({}))) as DriverOperationProgress & { error?: string }
    if (res.status === 428) {
      openLicenseModal(drv, true)
      return
    }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    operations[drv.id] = payload
    schedulePoll()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Driver installation failed to start'
  } finally {
    acting.value = null
  }
}

async function cancelDriverOperation(driverId: string) {
  errMsg.value = null
  try {
    const res = await fetch(`/api/v1/drivers/${encodeURIComponent(driverId)}/cancel`, { method: 'POST' })
    const payload = (await res.json().catch(() => ({}))) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to cancel driver operation'
  }
}

async function runDriverAction(id: string, action: 'enable' | 'disable' | 'rollback' | 'remove', successText: string) {
  acting.value = id
  errMsg.value = null
  okMsg.value = null
  try {
    const method = action === 'remove' ? 'DELETE' : 'POST'
    const url = action === 'remove' ? `/api/v1/drivers/${encodeURIComponent(id)}` : `/api/v1/drivers/${encodeURIComponent(id)}/${action}`
    const res = await fetch(url, { method })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    if (action === 'remove') {
      delete operations[id]
    }
    okMsg.value = successText
    await fetchOverview(true)
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : `Driver ${action} failed`
  } finally {
    acting.value = null
  }
}

async function submitUpload() {
  if (!uploadFile.value) return
  uploading.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const fd = new FormData()
    fd.append('package', uploadFile.value)
    const q = uploadAcceptEula.value ? '?accept_license=1' : ''
    const res = await fetch(`/api/v1/drivers/upload${q}`, {
      method: 'POST',
      body: fd,
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    showUploadModal.value = false
    uploadFile.value = null
    uploadAcceptEula.value = false
    okMsg.value = 'Driver package uploaded and activated on @puq-system.'
    await fetchOverview(true)
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Driver package upload failed'
  } finally {
    uploading.value = false
  }
}

async function saveRepository() {
  acting.value = 'repo'
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/drivers/repository', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ repository_url: repoDraft.value.trim() }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    showRepoModal.value = false
    okMsg.value = 'Driver repository URL saved.'
    await fetchOverview(true)
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to save repository URL'
  } finally {
    acting.value = null
  }
}

function statusPill(drv: DriverStatusView): { label: string; cls: string } {
  switch (drv.status) {
    case 'loaded':
      if (drv.matched_devices.length === 0 && igpuBiosHint.value?.driver_id === drv.id) {
        return { label: 'Loaded · Waiting for BIOS iGPU', cls: 'border-sky-500/40 bg-sky-500/15 text-sky-300' }
      }
      return { label: 'Loaded & Active', cls: 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' }
    case 'installed':
      return { label: 'Installed', cls: 'border-sky-500/40 bg-sky-500/15 text-sky-300' }
    case 'disabled':
      return { label: 'Disabled', cls: 'border-slate-600 bg-slate-800 text-slate-300' }
    case 'incompatible_kernel':
      return { label: 'Incompatible Kernel', cls: 'border-amber-500/40 bg-amber-500/15 text-amber-300' }
    case 'quarantined':
      return { label: 'Quarantined', cls: 'border-rose-500/40 bg-rose-500/15 text-rose-300' }
    case 'error':
      return { label: 'Attention', cls: 'border-amber-500/40 bg-amber-500/15 text-amber-300' }
    default:
      return { label: 'Not Installed', cls: 'border-slate-700 bg-slate-900/70 text-slate-400' }
  }
}

onMounted(() => {
  void fetchOverview(false)
  unsubProgressSSE = onServerEvent('drivers.progress', (payload) => {
    const op = payload as DriverOperationProgress | undefined
    if (!op || !op.driver_id) return
    const wasRunning = operations[op.driver_id]?.state === 'running'
    operations[op.driver_id] = op
    if (op.state === 'completed') {
      okMsg.value = op.message || `${op.driver_name} (${op.version}) installed.`
      void fetchOverview(true)
    } else if (wasRunning && (op.state === 'failed' || op.state === 'cancelled')) {
      if (op.state === 'failed' && op.error) {
        errMsg.value = op.error
      }
      void fetchOverview(true)
    }
    schedulePoll()
  })
  unsubStorageSSE = onServerEvent('storage.changed', () => {
    void fetchOverview(true)
  })
  unsubAppsSSE = onServerEvent('apps.changed', () => {
    void fetchAppsForGPU()
  })
})

onBeforeUnmount(() => {
  clearPoll()
  unsubProgressSSE?.()
  unsubStorageSSE?.()
  unsubAppsSSE?.()
})
</script>

<template>
  <div class="puq-themed-surface relative flex-1 min-h-full p-5 space-y-4">
    <WindowLoaderOverlay :loading="loading" label="Loading Driver Manager..." />

    <!-- Header -->
    <div class="flex flex-wrap items-start justify-between gap-3 border-b border-slate-800 pb-3">
      <div class="min-w-0">
        <div class="flex flex-wrap items-center gap-2">
          <h3 class="text-sm font-semibold text-slate-100">Driver Manager</h3>
          <span class="rounded-full border border-slate-700 bg-slate-900/60 px-2.5 py-0.5 text-[11px] font-mono text-slate-300">
            {{ overview?.kernel_release || '6.12.x' }} ({{ overview?.arch || 'amd64' }})
          </span>
        </div>
        <p class="text-xs text-slate-400 mt-0.5">
          Download, compile, and manage GPU (NVIDIA multi-branch, Intel, AMD, VirtIO) &amp; hardware drivers on @puq-system with @puq-temp staging and shared multi-GPU Docker CDI.
        </p>
      </div>

      <div class="flex flex-wrap items-center gap-2 shrink-0">
        <ActionButton size="sm" @click="fetchOverview(false)">
          <RefreshCw class="w-3.5 h-3.5" />
          Refresh
        </ActionButton>
        <ActionButton v-if="isAdmin" size="sm" @click="showRepoModal = true">
          <Link2 class="w-3.5 h-3.5" />
          Repository
        </ActionButton>
        <ActionButton v-if="isAdmin" size="sm" :disabled="!overview?.system_apps_ready" @click="showUploadModal = true">
          <Upload class="w-3.5 h-3.5" />
          Upload Offline (.puqdrv)
        </ActionButton>
      </div>
    </div>

    <!-- Storage Locations Warning Banners -->
    <div
      v-if="overview && (!overview.system_apps_ready || !overview.temp_storage_ready)"
      class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3.5 flex flex-wrap items-center justify-between gap-3 text-xs"
    >
      <div class="flex items-start gap-2.5 min-w-0 flex-1">
        <AlertTriangle class="w-4 h-4 text-amber-400 shrink-0 mt-0.5" />
        <div class="space-y-1">
          <div class="font-semibold text-amber-200">Storage Locations configuration required for full driver downloads &amp; builds</div>
          <ul class="text-amber-100/85 space-y-0.5 text-[11px]">
            <li v-if="!overview.system_apps_ready">
              &bull; <strong>System Applications (@puq-system)</strong> is not configured. Assign an encrypted Btrfs volume before installing drivers.
            </li>
            <li v-if="!overview.temp_storage_ready">
              &bull; <strong>Temporary Storage (@puq-temp)</strong> is not configured. Assign a volume in Storage Locations for large driver downloads and NVIDIA kernel module compilation.
            </li>
            <li v-if="!overview.docker_engine_ready">
              &bull; <strong>Docker Engine (@puq-docker)</strong> is not running yet (required for isolated NVIDIA kernel module compilation).
            </li>
          </ul>
        </div>
      </div>
      <ActionButton size="sm" variant="primary" @click="emit('open-storage-locations')">
        Configure Storage Locations
        <ExternalLink class="w-3.5 h-3.5" />
      </ActionButton>
    </div>

    <div
      v-else-if="overview?.system_apps_ready"
      class="rounded-xl border border-slate-800 bg-slate-950/50 px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-3 text-xs"
    >
      <div class="flex flex-wrap items-center gap-x-5 gap-y-1 text-slate-300">
        <div class="flex items-center gap-1.5">
          <HardDrive class="w-3.5 h-3.5 text-sky-400 shrink-0" />
          <span>Drivers (@puq-system):</span>
          <span class="font-mono text-sky-300">{{ overview.system_apps_path }}</span>
        </div>
        <div class="flex items-center gap-1.5">
          <Download class="w-3.5 h-3.5 text-emerald-400 shrink-0" />
          <span>Download Cache (@puq-temp):</span>
          <span class="font-mono text-emerald-300">{{ overview.temp_storage_path }}</span>
        </div>
      </div>
      <button
        type="button"
        class="text-sky-400 hover:underline inline-flex items-center gap-1 cursor-pointer"
        @click="emit('open-device-manager')"
      >
        Inspect in Device Manager
        <ExternalLink class="w-3 h-3" />
      </button>
    </div>

    <!-- Host VA-API / QuickSync / OpenCL / NVML Runtime Tooling Bar -->
    <div
      v-if="gpuTools"
      class="rounded-xl border border-slate-800 bg-slate-950/40 px-3.5 py-2 flex flex-wrap items-center justify-between gap-2 text-[11px]"
    >
      <div class="font-semibold text-slate-300">Host Media Transcode &amp; GPU Runtime Tools:</div>
      <div class="flex flex-wrap items-center gap-1.5">
        <span
          class="rounded-full border px-2 py-0.5 font-mono"
          :class="gpuTools.vainfo_available ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300' : 'border-slate-700 text-slate-500'"
        >
          VA-API (vainfo): {{ gpuTools.vainfo_available ? 'Ready' : 'Missing' }}
        </span>
        <span
          v-if="(gpuTools.installed_va_drivers || []).length > 0"
          class="rounded-full border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 font-mono text-sky-300"
        >
          QuickSync / VA Drivers: {{ (gpuTools.installed_va_drivers || []).join(', ') }}
        </span>
        <span
          class="rounded-full border px-2 py-0.5 font-mono"
          :class="gpuTools.intel_gpu_top_available ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300' : 'border-slate-700 text-slate-500'"
        >
          intel_gpu_top: {{ gpuTools.intel_gpu_top_available ? 'Ready' : 'Missing' }}
        </span>
        <span
          class="rounded-full border px-2 py-0.5 font-mono"
          :class="gpuTools.clinfo_available ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300' : 'border-slate-700 text-slate-500'"
        >
          OpenCL (clinfo): {{ gpuTools.clinfo_available ? 'Ready' : 'Missing' }}
        </span>
        <span
          v-if="gpuTools.nvidia_smi_available"
          class="rounded-full border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 font-mono text-emerald-300"
        >
          NVML (nvidia-smi): Ready
        </span>
      </div>
    </div>

    <!-- CPU Integrated Graphics Hidden by BIOS / Discrete Mux Hint -->
    <div
      v-if="igpuBiosHint"
      class="rounded-xl border border-sky-500/40 bg-sky-500/10 p-3.5 flex flex-wrap items-start justify-between gap-3 text-xs"
    >
      <div class="flex items-start gap-2.5 min-w-0 flex-1">
        <Cpu class="w-4 h-4 text-sky-400 shrink-0 mt-0.5" />
        <div class="space-y-1">
          <div class="flex flex-wrap items-center gap-2">
            <span class="font-semibold text-sky-200">
              CPU Integrated Graphics Available ({{ igpuBiosHint.expected_gpu_name }}) — Currently Hidden by BIOS
            </span>
            <span
              v-if="igpuBiosHint.driver_installed"
              class="rounded-full border border-emerald-500/40 bg-emerald-500/15 px-2 py-0.5 text-[10px] font-semibold text-emerald-300"
            >
              iGPU Driver Pre-Staged &amp; Ready
            </span>
          </div>
          <p class="text-slate-200/90 text-[11px] leading-relaxed">{{ igpuBiosHint.summary }}</p>
          <p class="text-sky-200/90 text-[11px] leading-relaxed">
            <strong>How to enable both CPU iGPU &amp; Discrete GPU simultaneously:</strong> {{ igpuBiosHint.bios_instruction }}
          </p>
        </div>
      </div>
      <ActionButton
        v-if="isAdmin && !igpuBiosHint.driver_installed && findDriverById(igpuBiosHint.driver_id)"
        size="sm"
        variant="primary"
        :disabled="Boolean(isOnlineInstallBlockedReason(findDriverById(igpuBiosHint.driver_id)!)) || operations[igpuBiosHint.driver_id]?.state === 'running'"
        @click="handleInstallClick(findDriverById(igpuBiosHint.driver_id)!)"
      >
        <Download class="w-3.5 h-3.5" />
        Pre-Install iGPU Driver
      </ActionButton>
    </div>

    <InlineErrorAlert :message="errMsg" />

    <!-- Tabs -->
    <div class="flex items-center gap-1 border-b border-slate-800">
      <button
        v-for="t in ([
          ['drivers', `Drivers (${driversList.length})`],
          ['cdi', `Multi-GPU Container Passthrough (${gpuTargets.filter((g) => !g.is_all).length || cdiSpecs.length})`],
          ['licenses', `Accepted Licenses (${acceptedLicenses.length})`],
        ] as const)"
        :key="t[0]"
        type="button"
        class="px-3.5 py-2 text-xs font-semibold border-b-2 -mb-px transition cursor-pointer"
        :class="activeTab === t[0] ? 'border-sky-500 text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
        @click="activeTab = t[0]"
      >
        {{ t[1] }}
      </button>
    </div>

    <!-- TAB 1: DRIVERS -->
    <div v-if="activeTab === 'drivers'" class="space-y-3">
      <div
        v-for="drv in driversList"
        :key="drv.id"
        class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3"
      >
        <div class="flex flex-wrap items-start justify-between gap-3">
          <div class="space-y-1 min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-2">
              <Cpu class="w-4 h-4 text-sky-400 shrink-0" />
              <h3 class="text-sm font-semibold text-slate-100">{{ drv.name }}</h3>
              <span :class="statusPill(drv).cls" class="rounded-full border px-2 py-0.5 text-[10px] font-semibold">
                {{ statusPill(drv).label }}
              </span>
              <span
                v-if="drv.matched_devices.length > 0"
                class="rounded-full border border-sky-500/40 bg-sky-500/15 px-2 py-0.5 text-[10px] font-semibold text-sky-300"
              >
                Detected on this NAS ({{ drv.matched_devices.length }})
              </span>
            </div>
            <p class="text-xs text-slate-400 leading-relaxed">{{ drv.description }}</p>
          </div>

          <div class="flex flex-wrap items-center gap-2 shrink-0">
            <ActionButton size="sm" @click="openLicenseModal(drv, false)">
              <FileCheck2 class="w-3.5 h-3.5" />
              View License
            </ActionButton>

            <template v-if="isAdmin">
              <ActionButton
                v-if="!drv.installed || (drv.available_versions?.length && selectedVersions[drv.id] && selectedVersions[drv.id] !== drv.version)"
                variant="primary"
                size="sm"
                :disabled="Boolean(isOnlineInstallBlockedReason(drv)) || acting === drv.id || operations[drv.id]?.state === 'running'"
                :title="isOnlineInstallBlockedReason(drv)"
                @click="handleInstallClick(drv)"
              >
                <PuqLoader variant="spinner" v-if="operations[drv.id]?.state === 'running'" class="w-3.5 h-3.5" />
                <Download v-else class="w-3.5 h-3.5" />
                {{
                  operations[drv.id]?.state === 'running'
                    ? 'Installing...'
                    : drv.installed
                      ? `Switch to ${selectedVersions[drv.id]}`
                      : 'Download & Install'
                }}
              </ActionButton>

              <ActionButton
                v-if="drv.install_mode === 'package_or_repo'"
                size="sm"
                :disabled="!overview?.system_apps_ready || operations[drv.id]?.state === 'running'"
                @click="showUploadModal = true"
              >
                <Upload class="w-3.5 h-3.5" />
                Upload .puqdrv
              </ActionButton>

              <template v-if="drv.installed">
                <ActionButton
                  v-if="!drv.enabled"
                  variant="primary"
                  size="sm"
                  :disabled="acting === drv.id || operations[drv.id]?.state === 'running'"
                  @click="runDriverAction(drv.id, 'enable', `${drv.name} enabled.`)"
                >
                  <Play class="w-3.5 h-3.5" />
                  Enable
                </ActionButton>
                <ActionButton
                  v-else
                  size="sm"
                  :disabled="acting === drv.id || operations[drv.id]?.state === 'running'"
                  @click="runDriverAction(drv.id, 'disable', `${drv.name} disabled.`)"
                >
                  <Square class="w-3.5 h-3.5" />
                  Disable
                </ActionButton>
                <ActionButton
                  v-if="drv.previous_version"
                  size="sm"
                  :disabled="acting === drv.id || operations[drv.id]?.state === 'running'"
                  @click="runDriverAction(drv.id, 'rollback', `${drv.name} rolled back to ${drv.previous_version}.`)"
                >
                  <RotateCcw class="w-3.5 h-3.5" />
                  Rollback ({{ drv.previous_version }})
                </ActionButton>
                <ActionButton
                  size="sm"
                  variant="danger"
                  :disabled="acting === drv.id || operations[drv.id]?.state === 'running'"
                  @click="runDriverAction(drv.id, 'remove', `${drv.name} removed.`)"
                >
                  <Trash2 class="w-3.5 h-3.5" />
                  Remove
                </ActionButton>
              </template>
            </template>
          </div>
        </div>

        <!-- Selectable Stable NVIDIA Driver Version Branches -->
        <div
          v-if="drv.available_versions && drv.available_versions.length > 0"
          class="rounded-xl border border-slate-800 bg-slate-900/60 p-3 space-y-2 text-xs"
        >
          <div class="flex flex-wrap items-center justify-between gap-3">
            <label class="font-semibold text-slate-200">Select Stable NVIDIA Driver Branch:</label>
            <select
              v-model="selectedVersions[drv.id]"
              :disabled="operations[drv.id]?.state === 'running'"
              class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs font-medium text-slate-100 focus:border-sky-500 focus:outline-none min-w-[280px] flex-1 max-w-xl"
            >
              <option v-for="v in drv.available_versions" :key="v.version" :value="v.version">
                {{ v.label }} ({{ fmtBytes(v.size_bytes) }})
              </option>
            </select>
          </div>

          <div v-if="selectedVersionOption(drv)" class="flex flex-wrap items-center justify-between gap-2 text-[11px] text-slate-400">
            <div>
              <span class="text-slate-500">Supported GPUs:</span>
              <span class="text-slate-200 ml-1">{{ selectedVersionOption(drv)?.arch_support }}</span>
            </div>
            <div class="font-mono">
              Module flavor:
              <span class="text-sky-300">{{ selectedVersionOption(drv)?.kernel_flavor }}</span>
              <span v-if="selectedVersionOption(drv)?.size_bytes"> · Archive: {{ fmtBytes(selectedVersionOption(drv)?.size_bytes) }}</span>
            </div>
          </div>

          <div
            v-if="hasLegacyMatchedNVIDIA(drv) && selectedVersionOption(drv) && !selectedVersionOption(drv)?.legacy_gpu_ok"
            class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-200 flex items-start gap-2"
          >
            <AlertTriangle class="w-4 h-4 text-amber-400 shrink-0 mt-0.5" />
            <span>
              <strong>GPU compatibility warning:</strong> Detected Pascal/Maxwell NVIDIA hardware on this NAS requires a branch with proprietary kernel module support (select <strong>550.163.01</strong>, <strong>535.274.02</strong>, or <strong>570.195.03</strong>). Open-kernel-only branches (580+ / 620+) support Turing (RTX 20) and newer GPUs only.
            </span>
          </div>

          <div
            v-if="isOnlineInstallBlockedReason(drv)"
            class="rounded-lg border border-amber-500/35 bg-amber-500/10 px-3 py-1.5 text-[11px] text-amber-200 flex flex-wrap items-center justify-between gap-2"
          >
            <span>{{ isOnlineInstallBlockedReason(drv) }}</span>
            <button type="button" class="text-sky-300 font-semibold hover:underline cursor-pointer" @click="emit('open-storage-locations')">
              Open Storage Locations &rarr;
            </button>
          </div>
        </div>

        <!-- Live Download / Compilation / Installation Progress Bar -->
        <div
          v-if="operations[drv.id] && (operations[drv.id].state === 'running' || operations[drv.id].state === 'failed')"
          class="rounded-xl border p-3.5 space-y-2.5 text-xs"
          :class="
            operations[drv.id].state === 'failed'
              ? 'border-rose-500/40 bg-rose-500/10'
              : 'border-sky-500/40 bg-slate-900/90'
          "
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <PuqLoader variant="spinner" v-if="operations[drv.id].state === 'running'" class="w-4 h-4 shrink-0" />
              <AlertTriangle v-else class="w-4 h-4 text-rose-400 shrink-0" />
              <span class="font-semibold text-slate-100 truncate">
                {{ operations[drv.id].message }}
              </span>
              <span class="rounded-full border border-sky-500/30 bg-sky-500/15 px-2 py-0.5 text-[10px] font-mono text-sky-300 uppercase shrink-0">
                Step {{ operations[drv.id].step_index }}/{{ operations[drv.id].step_total }} · {{ operations[drv.id].phase }}
              </span>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <button
                v-if="operations[drv.id].logs?.length"
                type="button"
                class="rounded-lg border border-slate-700 px-2 py-0.5 text-[11px] text-slate-300 hover:bg-slate-800 cursor-pointer"
                @click="expandedOpLogs[drv.id] = !expandedOpLogs[drv.id]"
              >
                {{ expandedOpLogs[drv.id] ? 'Hide Log' : 'Show Log' }}
              </button>
              <ActionButton
                v-if="operations[drv.id].state === 'running' && operations[drv.id].can_cancel"
                size="xs"
                variant="danger"
                @click="cancelDriverOperation(drv.id)"
              >
                Cancel
              </ActionButton>
              <button
                v-if="operations[drv.id].state !== 'running'"
                type="button"
                class="text-slate-400 hover:text-slate-200 cursor-pointer"
                @click="delete operations[drv.id]"
              >
                <X class="w-3.5 h-3.5" />
              </button>
            </div>
          </div>

          <div class="space-y-1">
            <div class="flex flex-wrap items-center justify-between gap-2 text-[11px] font-mono text-slate-300">
              <span>
                {{ operations[drv.id].percent }}%
                <template v-if="(operations[drv.id].downloaded_bytes || 0) > 0">
                  · {{ fmtBytes(operations[drv.id].downloaded_bytes) }}
                  <template v-if="(operations[drv.id].total_bytes || 0) > 0">
                    / {{ fmtBytes(operations[drv.id].total_bytes) }}
                  </template>
                </template>
              </span>
              <span v-if="(operations[drv.id].speed_bytes_per_sec || 0) > 0" class="text-sky-300">
                {{ fmtSpeed(operations[drv.id].speed_bytes_per_sec) }}
              </span>
            </div>
            <div class="h-2 w-full rounded-full bg-slate-800 overflow-hidden">
              <div
                class="h-full transition-all duration-200"
                :class="operations[drv.id].state === 'failed' ? 'bg-rose-500' : 'bg-sky-500'"
                :style="{ width: `${Math.max(3, Math.min(100, operations[drv.id].percent || 0))}%` }"
              />
            </div>
          </div>

          <div
            v-if="expandedOpLogs[drv.id] && operations[drv.id].logs?.length"
            class="max-h-36 overflow-y-auto rounded-lg bg-slate-950 p-2.5 font-mono text-[11px] text-slate-300 space-y-0.5"
          >
            <div v-for="(line, idx) in operations[drv.id].logs" :key="idx">{{ line }}</div>
          </div>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2 text-[11px] text-slate-400 border-t border-slate-800/70 pt-2.5">
          <div><span class="text-slate-500">Vendor:</span> <span class="text-slate-200">{{ drv.vendor }}</span></div>
          <div><span class="text-slate-500">Installed / Default:</span> <span class="font-mono text-slate-200">{{ drv.version }}</span></div>
          <div><span class="text-slate-500">License:</span> <span class="font-mono text-slate-200">{{ drv.spdx_license }}</span></div>
          <div v-if="drv.cdi_device"><span class="text-slate-500">Docker CDI:</span> <span class="font-mono text-sky-300">{{ drv.cdi_device }}</span></div>
        </div>

        <div v-if="drv.matched_devices.length > 0" class="rounded-lg border border-slate-800 bg-slate-900/50 p-2.5 space-y-1 text-[11px]">
          <div class="font-semibold text-slate-300">Matched Hardware on This NAS ({{ drv.matched_devices.length }})</div>
          <div v-for="(md, mIdx) in drv.matched_devices" :key="md.id" class="flex flex-wrap items-center justify-between gap-2 text-slate-400">
            <span>
              <span class="font-mono text-sky-300 mr-1.5">[GPU {{ mIdx }}]</span>
              {{ md.name }}
              <span class="font-mono text-slate-500">({{ md.slot }} · {{ md.vendor_id }}:{{ md.device_id }})</span>
            </span>
            <span class="font-mono" :class="md.driver ? 'text-emerald-300' : 'text-amber-300'">{{ md.driver || 'No driver loaded' }}</span>
          </div>
        </div>

        <div v-if="drv.last_error" class="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-200">
          {{ drv.last_error }}
        </div>
        <div v-if="!drv.installed && drv.upload_hint" class="text-[11px] text-slate-400">
          {{ drv.upload_hint }}
        </div>
      </div>
    </div>

    <!-- TAB 2: MULTI-GPU CONTAINER PASSTHROUGH (CDI) -->
    <div v-else-if="activeTab === 'cdi'" class="space-y-4 text-xs">
      <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2">
        <div class="flex items-center gap-2 font-semibold text-slate-200">
          <Share2 class="w-4 h-4 text-sky-400" />
          Multi-GPU Per-Card Selection &amp; Non-Exclusive Container Sharing (Docker CDI)
        </div>
        <p class="text-slate-400 leading-relaxed">
          PUQ-NAS publishes per-card Container Device Interface definitions (<span class="font-mono text-sky-300">nvidia.com/gpu=0</span>,
          <span class="font-mono text-sky-300">nvidia.com/gpu=1</span>, <span class="font-mono text-sky-300">intel.com/gpu=0</span>,
          <span class="font-mono text-sky-300">amd.com/gpu=0</span>) alongside <span class="font-mono text-sky-300">=all</span>.
          <strong>GPU passthrough is non-exclusive:</strong> multiple Docker containers and PUQ Apps can share the same GPU simultaneously, or you can route GPU 0 to one application and GPU 1 to another on multi-GPU servers.
        </p>
        <div class="pt-1 text-[11px] text-slate-400">
          Detected host GPU character nodes:
          <span v-if="(overview?.detected_gpu_nodes || []).length > 0" class="font-mono text-emerald-300">
            {{ overview?.detected_gpu_nodes.join(', ') }}
          </span>
          <span v-else class="text-slate-500">none active yet (install and enable a GPU driver pack first)</span>
        </div>
      </div>

      <!-- Individual GPU Targets -->
      <div v-if="gpuTargets.length === 0" class="rounded-xl border border-slate-800 bg-slate-950/40 p-6 text-center text-slate-400">
        No Docker CDI GPU targets are active yet. Install and enable a GPU driver pack on the Drivers tab to publish per-card CDI targets.
      </div>
      <div v-else class="grid gap-3 md:grid-cols-2">
        <div
          v-for="gt in gpuTargets"
          :key="gt.cdi_device"
          class="rounded-xl border border-slate-800 bg-slate-950/60 p-3.5 space-y-2"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="font-semibold text-slate-100">{{ gt.label }}</div>
            <span class="rounded-full border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 text-[10px] font-semibold text-emerald-300">
              Shared Multi-Container Ready
            </span>
          </div>
          <div class="flex flex-wrap items-center justify-between gap-2 text-[11px]">
            <span class="text-slate-400">CDI Target: <span class="font-mono text-sky-300">{{ gt.cdi_device }}</span></span>
            <span v-if="gt.pci_slot" class="font-mono text-slate-400">PCI {{ gt.pci_slot }}</span>
          </div>
          <div class="text-[11px] text-slate-400">
            Device nodes: <span class="font-mono text-slate-300">{{ (gt.device_nodes || []).join(', ') }}</span>
          </div>
          <div v-if="gt.render_node || gt.vaapi_driver" class="text-[11px] text-slate-400 space-y-0.5">
            <div v-if="gt.render_node">
              VA-API Render Node: <span class="font-mono text-emerald-300">{{ gt.render_node }}</span>
              <span class="text-slate-500 ml-1">(non-root 0666 multi-container shared)</span>
            </div>
            <div v-if="gt.vaapi_driver">
              Media Driver: <span class="font-mono text-slate-200">{{ gt.vaapi_driver }}</span>
            </div>
          </div>
          <div v-if="(gt.encode_codecs || []).length > 0 || (gt.decode_codecs || []).length > 0" class="rounded-lg border border-slate-800/80 bg-slate-900/50 p-2 space-y-1 text-[11px]">
            <div v-if="(gt.encode_codecs || []).length > 0" class="flex flex-wrap items-center gap-1">
              <span class="text-slate-400 font-medium mr-1">HW Encode:</span>
              <span
                v-for="c in gt.encode_codecs"
                :key="'enc-' + c"
                class="rounded border border-emerald-500/35 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[10px] text-emerald-300"
              >
                {{ c }}
              </span>
            </div>
            <div v-if="(gt.decode_codecs || []).length > 0" class="flex flex-wrap items-center gap-1">
              <span class="text-slate-400 font-medium mr-1">HW Decode:</span>
              <span
                v-for="c in gt.decode_codecs"
                :key="'dec-' + c"
                class="rounded border border-sky-500/35 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-300"
              >
                {{ c }}
              </span>
            </div>
          </div>
          <div class="text-[11px] border-t border-slate-800/80 pt-1.5 flex flex-wrap items-center gap-1.5">
            <span class="text-slate-500">Active apps sharing this target:</span>
            <template v-if="appsUsingGPUTarget(gt.cdi_device).length > 0">
              <span
                v-for="appName in appsUsingGPUTarget(gt.cdi_device)"
                :key="appName"
                class="rounded bg-sky-500/15 border border-sky-500/30 px-1.5 py-0.5 text-[10px] font-medium text-sky-200"
              >
                {{ appName }}
              </span>
            </template>
            <span v-else class="text-slate-500 italic">None assigned yet</span>
          </div>
        </div>
      </div>

      <!-- Per-Application Multi-GPU Assignment Matrix -->
      <div v-if="isAdmin && gpuTargets.length > 0 && installedApps.length > 0" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
        <div>
          <div class="font-semibold text-slate-100">Assign GPUs to Installed PUQ Apps (Many-to-Many Shared Passthrough)</div>
          <p class="text-[11px] text-slate-400 mt-0.5">
            Select one or more GPUs for each application. Multiple applications can select and share the same GPU at the same time.
          </p>
        </div>
        <div class="divide-y divide-slate-800/80">
          <div
            v-for="app in installedApps"
            :key="app.id"
            class="py-2.5 flex flex-wrap items-center justify-between gap-3"
          >
            <div class="min-w-[180px]">
              <div class="font-semibold text-slate-200">{{ app.name }}</div>
              <div class="text-[11px] text-slate-500 font-mono">{{ app.id }} · {{ app.status }}</div>
            </div>
            <div class="flex flex-wrap items-center gap-2 flex-1">
              <label
                v-for="gt in gpuTargets"
                :key="gt.cdi_device"
                class="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-[11px] cursor-pointer transition"
                :class="
                  (appGPUDrafts[app.id] || []).includes(gt.cdi_device)
                    ? 'border-sky-500/60 bg-sky-500/15 text-sky-200'
                    : 'border-slate-800 bg-slate-900/70 text-slate-400 hover:text-slate-200'
                "
              >
                <input
                  type="checkbox"
                  class="accent-sky-500"
                  :checked="(appGPUDrafts[app.id] || []).includes(gt.cdi_device)"
                  @change="toggleAppGPUDraft(app.id, gt.cdi_device)"
                />
                <span class="font-mono">{{ gt.is_all ? `${gt.vendor}:all` : `GPU ${gt.index} (${gt.vendor})` }}</span>
              </label>
            </div>
            <ActionButton
              size="xs"
              variant="primary"
              :disabled="!appGPUDraftDirty(app) || savingAppGPU === app.id"
              :loading="savingAppGPU === app.id"
              @click="saveAppGPUs(app)"
            >
              Apply GPUs
            </ActionButton>
          </div>
        </div>
      </div>

      <!-- Multi-Container Docker CLI & Compose QuickSync / VA-API / NVENC Reference -->
      <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2.5">
        <div class="flex items-center gap-2 font-semibold text-slate-200">
          <Box class="w-4 h-4 text-emerald-400" />
          Sharing Integrated (Intel QuickSync / AMD VCN) &amp; Discrete GPUs Across Multiple Docker Containers
        </div>
        <p class="text-[11px] text-slate-400 leading-relaxed">
          Every CDI target (<span class="font-mono text-sky-300">intel.com/gpu=0</span>, <span class="font-mono text-sky-300">amd.com/gpu=0</span>,
          <span class="font-mono text-sky-300">nvidia.com/gpu=0</span>) exposes non-exclusive character device nodes (<span class="font-mono text-slate-300">/dev/dri/renderD*</span>,
          <span class="font-mono text-slate-300">/dev/nvidia*</span>) with non-root permissions so Jellyfin, Plex, Frigate, Immich, and custom FFmpeg transcoding containers can encode and decode in parallel on the same GPU or across hybrid CPU iGPU + discrete GPU setups.
        </p>
        <div class="grid gap-2.5 md:grid-cols-2 text-[11px]">
          <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5 space-y-1">
            <div class="font-semibold text-sky-300">Intel iGPU / AMD APU (VA-API / QuickSync Multi-Container)</div>
            <pre class="overflow-x-auto font-mono text-[10px] text-slate-300 leading-relaxed">docker run --rm --device intel.com/gpu=0 \
  jellyfin/jellyfin:latest
# FFmpeg VA-API / QSV hardware encode inside any container:
ffmpeg -vaapi_device /dev/dri/renderD128 -i in.mp4 \
  -vf 'format=nv12,hwupload' -c:v h264_vaapi out.mp4</pre>
          </div>
          <div class="rounded-lg border border-slate-800 bg-slate-900/70 p-2.5 space-y-1">
            <div class="font-semibold text-emerald-300">Docker Compose CDI (Simultaneous Shared iGPU + dGPU)</div>
            <pre class="overflow-x-auto font-mono text-[10px] text-slate-300 leading-relaxed">services:
  transcoder:
    deploy:
      resources:
        reservations:
          devices:
            - driver: cdi
              device_ids: ["intel.com/gpu=0"]
              capabilities: ["gpu"]</pre>
          </div>
        </div>
      </div>

      <!-- Raw CDI JSON Files -->
      <div v-if="cdiSpecs.length > 0" class="space-y-2">
        <div class="text-[11px] font-semibold text-slate-400 uppercase tracking-wider">Generated CDI Specification Files</div>
        <div v-for="sp in cdiSpecs" :key="sp.filename" class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-1">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="font-mono font-semibold text-sky-300">{{ sp.device_names.join(', ') }}</span>
            <span class="font-mono text-[11px] text-slate-400">{{ sp.path }}</span>
          </div>
          <div class="text-[11px] text-slate-400">
            Host device nodes: <span class="font-mono text-slate-200">{{ sp.host_nodes.join(', ') || 'none' }}</span>
          </div>
        </div>
      </div>
    </div>

    <!-- TAB 3: ACCEPTED LICENSES AUDIT -->
    <div v-else class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
      <table class="w-full text-left border-collapse text-xs">
        <thead class="puq-table-head">
          <tr>
            <th class="px-3 py-2">Package</th>
            <th class="px-3 py-2">Version</th>
            <th class="px-3 py-2">SPDX / License</th>
            <th class="px-3 py-2">Accepted By</th>
            <th class="px-3 py-2">Timestamp</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="lic in acceptedLicenses" :key="lic.id" class="border-t border-slate-800/70">
            <td class="px-3 py-2 font-medium text-slate-200">{{ lic.package_name }}</td>
            <td class="px-3 py-2 font-mono text-slate-300">{{ lic.version }}</td>
            <td class="px-3 py-2 font-mono text-[11px] text-slate-400">{{ lic.spdx_license }}</td>
            <td class="px-3 py-2 font-mono text-slate-300">{{ lic.username }} ({{ lic.client_ip }})</td>
            <td class="px-3 py-2 font-mono text-[11px] text-slate-400">{{ lic.accepted_at }}</td>
          </tr>
          <tr v-if="acceptedLicenses.length === 0">
            <td colspan="5" class="px-3 py-6 text-center text-slate-400">No licenses accepted yet.</td>
          </tr>
        </tbody>
      </table>
    </div>

    <!-- MODAL: EULA / LICENSE -->
    <div v-if="eulaDriver" class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4 text-xs">
      <div class="w-full max-w-xl rounded-2xl border border-slate-700 bg-slate-950 p-5 shadow-2xl space-y-3">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2 font-bold text-sm text-slate-100">
            <ShieldCheck class="w-4 h-4 text-sky-400" />
            License Agreement — {{ eulaDriver.name }} ({{ eulaTargetVersion || eulaDriver.version }})
          </div>
          <button type="button" class="cursor-pointer text-slate-400 hover:text-slate-200" @click="eulaDriver = null"><X class="w-4 h-4" /></button>
        </div>
        <div class="text-[11px] font-mono text-slate-400">SPDX: {{ eulaDriver.spdx_license }}</div>
        <pre class="max-h-60 overflow-y-auto rounded-lg border border-slate-800 bg-slate-900 p-3 text-[11px] text-slate-200 whitespace-pre-wrap font-sans leading-relaxed">{{ eulaDriver.eula_text }}</pre>
        <label v-if="isAdmin && (!eulaDriver.license_accepted || eulaInstallAfterAccept)" class="flex items-center gap-2 cursor-pointer text-slate-200">
          <input v-model="eulaAgreed" type="checkbox" class="accent-sky-500" />
          <span>I have read and accept the license terms for this external driver package.</span>
        </label>
        <div class="flex justify-end gap-2 pt-1">
          <ActionButton size="sm" @click="eulaDriver = null">Close</ActionButton>
          <ActionButton
            v-if="isAdmin && (!eulaDriver.license_accepted || eulaInstallAfterAccept)"
            variant="primary"
            size="sm"
            :disabled="!eulaAgreed || acting === eulaDriver.id"
            @click="confirmAcceptLicense"
          >
            <CheckCircle2 class="w-3.5 h-3.5" />
            {{ eulaInstallAfterAccept ? 'Accept & Download' : 'Accept License' }}
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: UPLOAD .puqdrv -->
    <div v-if="showUploadModal" class="fixed inset-0 z-50 flex items-center justify-center p-4 text-xs puq-modal-backdrop" @click.self="!uploading && (showUploadModal = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-2xl border border-slate-700 bg-slate-950 p-5 shadow-2xl space-y-3">
        <WindowLoaderOverlay :loading="uploading" label="Installing offline driver..." />
        <div :inert="uploading" class="space-y-3">
        <div class="flex items-center justify-between">
          <div class="font-bold text-sm text-slate-100">Upload Offline Driver Package (.puqdrv)</div>
          <button type="button" :disabled="uploading" class="cursor-pointer text-slate-400 hover:text-slate-200 disabled:opacity-40" @click="showUploadModal = false"><X class="w-4 h-4" /></button>
        </div>
        <p class="text-slate-400 leading-relaxed">
          Select a pre-built <span class="font-mono text-slate-200">.puqdrv</span> driver archive for offline installation onto
          <span class="font-mono text-sky-300">@puq-system</span>.
        </p>
        <input
          type="file"
          accept=".puqdrv,.tar.gz,.tgz"
          :disabled="uploading"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 p-2 text-xs text-slate-200"
          @change="(e) => { uploadFile = (e.target as HTMLInputElement).files?.[0] || null }"
        />
        <label class="flex items-center gap-2 cursor-pointer text-slate-200">
          <input v-model="uploadAcceptEula" type="checkbox" :disabled="uploading" class="accent-sky-500" />
          <span>Accept the bundled package EULA / LICENSE.txt and record in audit log</span>
        </label>
        <div class="flex justify-end gap-2 pt-1">
          <ActionButton size="sm" :disabled="uploading" @click="showUploadModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :disabled="!uploadFile || uploading" :loading="uploading" @click="submitUpload">
            {{ uploading ? 'Installing...' : 'Upload & Install' }}
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: REPOSITORY URL -->
    <div v-if="showRepoModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4 text-xs">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-950 p-5 shadow-2xl space-y-3">
        <div class="flex items-center justify-between">
          <div class="font-bold text-sm text-slate-100">External Driver Repository</div>
          <button type="button" class="cursor-pointer text-slate-400 hover:text-slate-200" @click="showRepoModal = false"><X class="w-4 h-4" /></button>
        </div>
        <p class="text-slate-400">Optional HTTPS index URL for external or local mirror driver bundles.</p>
        <input
          v-model="repoDraft"
          type="url"
          placeholder="https://drivers.example.com/puqnas/index.json"
          class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-2 font-mono text-slate-100"
        />
        <div class="flex justify-end gap-2 pt-1">
          <ActionButton size="sm" @click="showRepoModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :disabled="acting === 'repo'" @click="saveRepository">Save</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
