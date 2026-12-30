<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  CheckCircle2,
  Copy,
  Cpu,
  Download,
  Globe,
  HardDrive,
  KeyRound,
  Lock,
  Network,
  PackageCheck,
  Power,
  RefreshCw,
  ShieldCheck,
  Upload,
  Usb,
} from 'lucide-vue-next'
import PowerStateOverlay from '../components/PowerStateOverlay.vue'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'

interface DiskInfo {
  name: string
  dev_path: string
  by_path: string
  path_label: string
  size_bytes: number
  bus_type?: string
  media_type: string
  rotational: boolean
  read_only: boolean
  is_boot_usb: boolean
  model: string
  vendor: string
  serial?: string
}

interface NetInterface {
  name: string
  mac: string
  state: string
  ipv4: string[]
}

interface PreflightInfo {
  hostname: string
  arch: string
  boot_version: string
  total_ram_bytes: number
  total_ram_mib: number
  min_ram_mib: number
  ram_warning: boolean
  disks: DiskInfo[]
  interfaces: NetInterface[]
  existing_arrays: string[]
}

interface USBBundleInfo {
  name: string
  path: string
  size_bytes: number
}

interface BundleManifest {
  os_version: string
  min_boot_version: string
  build_date: string
  arch: string
}

interface InspectResult {
  bundle_path: string
  bundle_name: string
  size_bytes: number
  manifest: BundleManifest
  sha256_verified: boolean
  compatibility: string
  compat_message: string
}

interface SourcesInfo {
  usb_bundles: USBBundleInfo[]
  official_repo_url: string
  uploaded_bundle?: InspectResult
}

interface OnlineManifestAsset {
  version?: string
  filename: string
  size_bytes: number
  sha256: string
  url: string
}

interface OnlineManifest {
  version: string
  channel: string
  published_at: string
  min_upgrade_from?: string
  changelog: string
  os_bundle?: OnlineManifestAsset
}

interface OnlineManifestResult {
  online: boolean
  manifest?: OnlineManifest
  signature_verified: boolean
  error?: string
}

interface MasterKeyInfo {
  passphrase: string
  key_id: string
  node_id: string
  generated_at: string
}

interface StepLog {
  time: string
  message: string
}

interface InstallStatus {
  state: 'idle' | 'running' | 'completed' | 'failed'
  progress: number
  current_step: string
  steps: StepLog[]
  error?: string
  installed_os_version?: string
  installed_disks?: string[]
  node_id?: string
  download_percent?: number
  download_bytes?: number
  download_total?: number
  download_speed_bps?: number
}

const MIN_TARGET_DISK_BYTES = 14 * 1024 * 1024 * 1024

const preflight = ref<PreflightInfo | null>(null)
const sources = ref<SourcesInfo | null>(null)
const onlineManifest = ref<OnlineManifestResult | null>(null)
const onlineManifestLoading = ref(false)
const masterKey = ref<MasterKeyInfo | null>(null)
const status = ref<InstallStatus>({
  state: 'idle',
  progress: 0,
  current_step: 'Ready to install',
  steps: [],
})

const loading = ref(true)
const errorText = ref<string | null>(null)
const actionError = ref<string | null>(null)

const hostname = ref('puq-nas')
const selectedDisks = ref<string[]>([])
const confirmWipe = ref(false)
const confirmKeySaved = ref(false)
const copiedKey = ref(false)

const sourceType = ref<'usb' | 'upload' | 'official' | 'url'>('upload')
const selectedUSBBundle = ref('')
const customURL = ref('')
const selectedFile = ref<File | null>(null)
const uploading = ref(false)
const uploadPercent = ref(0)
const uploadLoadedBytes = ref(0)
const uploadTotalBytes = ref(0)
const uploadSpeedBps = ref(0)
const uploadVerifying = ref(false)
const uploadError = ref<string | null>(null)
const uploadedInspect = ref<InspectResult | null>(null)
const rebooting = ref(false)
const powerOverlayMode = ref<'restarting' | 'reconnecting' | null>(null)
const powerRemainingSec = ref(600)
const powerStatusNote = ref('')
let powerCountdownTimer: number | null = null
let powerHealthTimer: number | null = null

function clearPowerTimers() {
  if (powerCountdownTimer !== null) {
    window.clearInterval(powerCountdownTimer)
    powerCountdownTimer = null
  }
  if (powerHealthTimer !== null) {
    window.clearInterval(powerHealthTimer)
    powerHealthTimer = null
  }
}

let pollTimer: number | null = null

function diskTypeLabel(disk: DiskInfo): string {
  if (disk.is_boot_usb) return 'Boot USB'
  if (disk.bus_type === 'USB') {
    if (disk.media_type === 'SSD' || disk.media_type === 'NVMe') return 'USB SSD'
    if (disk.media_type === 'HDD') return 'USB HDD'
    return 'USB'
  }
  return disk.media_type
}

function formatSize(bytes: number): string {
  const gib = 1024 * 1024 * 1024
  if (bytes < gib) {
    return `${Math.round(bytes / (1024 * 1024))} MiB`
  }
  return `${(bytes / gib).toFixed(1)} GiB`
}

function formatModel(disk: DiskInfo): string {
  const vendor = disk.vendor.trim()
  const model = disk.model.trim()
  if (!vendor && !model) return '-'
  if (!vendor) return model
  if (!model) return vendor
  if (model.toLowerCase().startsWith(vendor.toLowerCase())) return model
  return `${vendor} ${model}`
}

function installerDriveLabel(disk: DiskInfo, idx: number): string {
  if (disk.is_boot_usb) return 'Boot USB'
  const nonBootIdx = (preflight.value?.disks || []).slice(0, idx + 1).filter((d) => !d.is_boot_usb).length
  return nonBootIdx > 0 ? `Drive ${nonBootIdx}` : disk.name
}

function isDiskEligible(disk: DiskInfo): boolean {
  return !disk.is_boot_usb && !disk.read_only && disk.size_bytes >= MIN_TARGET_DISK_BYTES
}

function toggleDisk(devPath: string) {
  if (isLocked.value) return
  if (selectedDisks.value.includes(devPath)) {
    selectedDisks.value = selectedDisks.value.filter((d) => d !== devPath)
  } else {
    selectedDisks.value = [...selectedDisks.value, devPath]
  }
}

const isLocked = computed(() => status.value.state === 'running' || status.value.state === 'completed')
const installableDisks = computed(() => (preflight.value?.disks || []).filter(isDiskEligible))

const keyFilename = computed(() => {
  const safeHost = hostname.value.trim().replace(/[^a-zA-Z0-9-]/g, '') || 'puq-nas'
  const nid = status.value.node_id || masterKey.value?.node_id || 'unknown'
  return `puqnas-${safeHost}-${nid}.key`
})

const keyDownloadHref = computed(() => {
  const host = encodeURIComponent(hostname.value.trim() || 'puq-nas')
  return `/api/v1/installer/key/download?hostname=${host}`
})

const sourceReady = computed(() => {
  if (sourceType.value === 'usb') return selectedUSBBundle.value.trim().length > 0
  if (sourceType.value === 'upload') {
    return (
      uploadedInspect.value !== null &&
      uploadedInspect.value.sha256_verified &&
      uploadedInspect.value.compatibility !== 'incompatible'
    )
  }
  if (sourceType.value === 'official') {
    return onlineManifest.value === null || (onlineManifest.value.online && onlineManifest.value.signature_verified && !!onlineManifest.value.manifest?.os_bundle)
  }
  return /^https?:\/\/.+/.test(customURL.value.trim())
})

const canInstall = computed(() => {
  return (
    !isLocked.value &&
    hostname.value.trim().length > 0 &&
    selectedDisks.value.length > 0 &&
    confirmWipe.value &&
    confirmKeySaved.value &&
    masterKey.value !== null &&
    sourceReady.value
  )
})

async function loadAll() {
  loading.value = true
  errorText.value = null
  try {
    const [preRes, srcRes, stRes] = await Promise.all([
      fetch('/api/v1/installer/preflight'),
      fetch('/api/v1/installer/sources'),
      fetch('/api/v1/installer/status'),
    ])
    if (!preRes.ok) throw new Error(`Preflight HTTP ${preRes.status}`)
    preflight.value = (await preRes.json()) as PreflightInfo

    if (selectedDisks.value.length === 0 && preflight.value.disks) {
      selectedDisks.value = preflight.value.disks.filter(isDiskEligible).map((d) => d.dev_path)
    }

    if (srcRes.ok) {
      sources.value = (await srcRes.json()) as SourcesInfo
      if (sources.value.uploaded_bundle) {
        uploadedInspect.value = sources.value.uploaded_bundle
      }
      if (sources.value.usb_bundles.length > 0 && !selectedUSBBundle.value) {
        selectedUSBBundle.value = sources.value.usb_bundles[0].path
        sourceType.value = 'usb'
      }
    }

    if (stRes.ok) {
      status.value = (await stRes.json()) as InstallStatus
      if (status.value.state === 'running') {
        startPolling()
      }
    }

    if (!masterKey.value) {
      await generateKey(false)
    }
    void loadOnlineManifest()
  } catch (err) {
    errorText.value = err instanceof Error ? err.message : 'Failed to load installer data'
  } finally {
    loading.value = false
  }
}

async function loadOnlineManifest() {
  onlineManifestLoading.value = true
  try {
    const res = await fetch('/api/v1/installer/online-manifest')
    if (res.ok) {
      onlineManifest.value = (await res.json()) as OnlineManifestResult
    } else {
      onlineManifest.value = { online: false, signature_verified: false, error: `HTTP ${res.status}` }
    }
  } catch {
    onlineManifest.value = { online: false, signature_verified: false, error: 'Offline — unable to reach GitHub Releases' }
  } finally {
    onlineManifestLoading.value = false
  }
}

async function generateKey(force: boolean) {
  actionError.value = null
  try {
    const res = await fetch('/api/v1/installer/key/generate', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ force }),
    })
    if (!res.ok) {
      const payload = (await res.json()) as { error?: string }
      throw new Error(payload.error || `HTTP ${res.status}`)
    }
    masterKey.value = (await res.json()) as MasterKeyInfo
    if (force) {
      confirmKeySaved.value = false
    }
  } catch (err) {
    actionError.value = err instanceof Error ? err.message : 'Failed to generate master key'
  }
}

async function copyMasterKey() {
  if (!masterKey.value) return
  const text = masterKey.value.passphrase
  let copied = false
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      copied = true
    }
  } catch {
    // Fall back to execCommand below for HTTP or restricted clipboard contexts.
  }
  if (!copied) {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.top = '-9999px'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    try {
      ta.focus()
      ta.select()
      ta.setSelectionRange(0, text.length)
      copied = document.execCommand('copy')
    } catch {
      copied = false
    } finally {
      document.body.removeChild(ta)
    }
  }
  if (copied) {
    actionError.value = null
    copiedKey.value = true
    window.setTimeout(() => {
      copiedKey.value = false
    }, 2000)
    return
  }
  actionError.value = 'Clipboard copy unavailable in this browser context; use Download Key instead'
}

function onFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  selectedFile.value = input.files?.[0] ?? null
  uploadError.value = null
}

async function uploadBundle() {
  const file = selectedFile.value
  if (!file) return
  uploading.value = true
  uploadPercent.value = 0
  uploadLoadedBytes.value = 0
  uploadTotalBytes.value = file.size
  uploadSpeedBps.value = 0
  uploadVerifying.value = false
  uploadError.value = null
  const startedAt = Date.now()

  try {
    const payload = await new Promise<InspectResult>((resolve, reject) => {
      const fd = new FormData()
      fd.append('image', file)
      const xhr = new XMLHttpRequest()
      xhr.open('POST', '/api/v1/installer/upload', true)
      xhr.upload.onprogress = (evt) => {
        if (!evt.lengthComputable) return
        uploadLoadedBytes.value = evt.loaded
        uploadTotalBytes.value = evt.total
        const pct = evt.total > 0 ? Math.min(100, Math.round((evt.loaded / evt.total) * 100)) : 0
        uploadPercent.value = pct
        const elapsedSec = Math.max(0.1, (Date.now() - startedAt) / 1000)
        uploadSpeedBps.value = evt.loaded / elapsedSec
        if (evt.loaded >= evt.total) {
          uploadVerifying.value = true
        }
      }
      xhr.upload.onload = () => {
        uploadPercent.value = 100
        uploadVerifying.value = true
      }
      xhr.onload = () => {
        let parsed: Record<string, unknown> = {}
        try {
          parsed = JSON.parse(xhr.responseText || '{}') as Record<string, unknown>
        } catch {
          // Ignore JSON parse error and fall back to status text.
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          resolve(parsed as unknown as InspectResult)
        } else {
          reject(new Error(typeof parsed.error === 'string' && parsed.error ? parsed.error : `Upload HTTP ${xhr.status}`))
        }
      }
      xhr.onerror = () => reject(new Error('Network error during bundle upload'))
      xhr.onabort = () => reject(new Error('Bundle upload aborted'))
      xhr.send(fd)
    })
    uploadedInspect.value = payload
  } catch (err) {
    uploadedInspect.value = null
    uploadError.value = err instanceof Error ? err.message : 'Upload verification failed'
  } finally {
    uploading.value = false
    uploadVerifying.value = false
  }
}

async function startInstall() {
  actionError.value = null
  const refVal =
    sourceType.value === 'usb'
      ? selectedUSBBundle.value
      : sourceType.value === 'url'
        ? customURL.value.trim()
        : ''

  try {
    const res = await fetch('/api/v1/installer/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        hostname: hostname.value.trim(),
        target_disks: selectedDisks.value,
        source_type: sourceType.value,
        source_ref: refVal,
        confirm_wipe: confirmWipe.value,
        confirm_key_saved: confirmKeySaved.value,
      }),
    })
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `Start HTTP ${res.status}`)
    }
    status.value = payload as InstallStatus
    startPolling()
  } catch (err) {
    actionError.value = err instanceof Error ? err.message : 'Failed to start installation'
  }
}

function startPolling() {
  if (pollTimer !== null) return
  pollTimer = window.setInterval(async () => {
    try {
      const res = await fetch('/api/v1/installer/status')
      if (!res.ok) return
      status.value = (await res.json()) as InstallStatus
      if (status.value.state !== 'running' && pollTimer !== null) {
        window.clearInterval(pollTimer)
        pollTimer = null
      }
    } catch {
      // Transient polling error.
    }
  }, 1000)
}

async function triggerReboot() {
  if (rebooting.value) return
  rebooting.value = true
  actionError.value = null
  let oldBootID = ''
  try {
    const pre = await fetch('/healthz', { cache: 'no-store' })
    if (pre.ok) {
      const data = (await pre.json()) as { boot_id?: string }
      oldBootID = data.boot_id || ''
    }
  } catch {
    // ignore pre-probe errors
  }

  try {
    const res = await fetch('/api/v1/installer/reboot', { method: 'POST' })
    if (!res.ok) {
      const payload = (await res.json()) as { error?: string }
      throw new Error(payload.error || `HTTP ${res.status}`)
    }
  } catch (err) {
    rebooting.value = false
    actionError.value = err instanceof Error ? err.message : 'Failed to trigger reboot'
    return
  }

  clearPowerTimers()
  powerOverlayMode.value = 'restarting'
  powerRemainingSec.value = 600
  powerStatusNote.value = 'Rebooting into installed PUQ-NAS OS...'

  powerCountdownTimer = window.setInterval(() => {
    if (powerRemainingSec.value > 0) {
      powerRemainingSec.value -= 1
    }
  }, 1000)

  let sawOffline = false
  let checking = false
  powerHealthTimer = window.setInterval(async () => {
    if (checking) return
    checking = true
    const ctrl = new AbortController()
    const tid = window.setTimeout(() => ctrl.abort(), 2200)
    try {
      const h = await fetch('/healthz', { cache: 'no-store', signal: ctrl.signal })
      if (!h.ok) {
        sawOffline = true
        return
      }
      const data = (await h.json()) as { boot_id?: string; stage?: string; https_required?: boolean }
      const newBootID = data.boot_id || ''
      const transitioned =
        data.https_required === true ||
        (newBootID !== '' && oldBootID !== '' && newBootID !== oldBootID) ||
        (data.stage !== undefined && data.stage !== 'installer' && data.stage !== 'recovery') ||
        sawOffline
      if (transitioned) {
        clearPowerTimers()
        powerOverlayMode.value = 'reconnecting'
        powerStatusNote.value = 'System online — switching to HTTPS...'
        window.setTimeout(() => {
          window.location.replace(`https://${window.location.host}/`)
        }, 600)
      }
    } catch {
      sawOffline = true
    } finally {
      window.clearTimeout(tid)
      checking = false
    }
  }, 1000)
}

onMounted(loadAll)
onBeforeUnmount(() => {
  clearPowerTimers()
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
})
</script>

<template>
  <main class="min-h-screen bg-slate-950 text-slate-100 p-6 md:p-10">
    <div class="mx-auto max-w-6xl space-y-6">
      <header class="flex flex-wrap items-center justify-between gap-4 rounded-2xl border border-slate-800 bg-slate-900/80 p-6">
        <div class="flex items-center gap-4">
          <PuqLogo variant="lockup" surface="dark" class="h-11" />
          <div class="hidden sm:block h-8 w-px bg-slate-800" />
          <div>
            <h1 class="text-lg font-semibold tracking-tight">Network Installer</h1>
            <p class="text-xs text-slate-400">PUQ Software Storage Appliance &middot; Read-Only Boot USB Environment</p>
          </div>
        </div>
        <div class="flex items-center gap-3">
          <span
            v-if="preflight"
            class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs font-mono text-slate-300"
          >
            boot_version: {{ preflight.boot_version }} ({{ preflight.arch }})
          </span>
          <button
            type="button"
            class="inline-flex items-center gap-2 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
            :disabled="loading"
            @click="loadAll"
          >
            <PuqLoader v-if="loading" variant="spinner" class="h-3.5 w-3.5" />
            <RefreshCw v-else class="h-3.5 w-3.5" />
            Refresh
          </button>
        </div>
      </header>

      <div
        v-if="loading && !preflight"
        class="rounded-2xl border border-slate-800 bg-slate-900/70 p-10 text-center space-y-4"
      >
        <PuqLoader variant="float" class="h-16 w-16 mx-auto" />
        <div class="text-sm font-medium text-slate-200">Scanning hardware, disks, RAID arrays, and network interfaces...</div>
        <div class="text-xs text-slate-400">Preparing PUQ-NAS Network Installer preflight report</div>
      </div>

      <div
        v-if="preflight?.existing_arrays?.length"
        class="flex items-start justify-between gap-3 rounded-xl border border-sky-500/40 bg-sky-500/10 p-4 text-sm text-sky-100"
      >
        <div class="flex items-start gap-3">
          <ShieldCheck class="mt-0.5 h-5 w-5 shrink-0 text-sky-400" />
          <div>
            <p class="font-semibold">Welcome Back! Existing PUQ-NAS installation detected</p>
            <p class="text-xs text-sky-200/85 mt-0.5">
              Found existing RAID metadata ({{ preflight.existing_arrays.join(', ') }}). Reboot without Boot USB or use Boot USB Recovery Mode to restore admin access; proceeding below will perform a fresh installation.
            </p>
          </div>
        </div>
      </div>

      <div
        v-if="preflight && installableDisks.length === 0"
        class="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-rose-500/40 bg-rose-500/10 p-5 text-sm text-rose-100"
      >
        <div class="flex items-start gap-3">
          <HardDrive class="mt-0.5 h-5 w-5 shrink-0 text-rose-400" />
          <div>
            <p class="font-semibold">No drives detected</p>
            <p class="text-xs text-rose-200/85 mt-0.5">
              No eligible internal HDD, SSD, or NVMe drives (&ge; 14 GiB) were found. Verify controller cabling, HBA power, and BIOS AHCI/NVMe visibility, then rescan.
            </p>
          </div>
        </div>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border border-rose-400/50 bg-rose-500/20 px-3 py-1.5 text-xs font-medium text-rose-100 hover:bg-rose-500/30"
          @click="loadAll"
        >
          <RefreshCw class="h-3.5 w-3.5" />
          Rescan Drives
        </button>
      </div>

      <div
        v-if="preflight?.ram_warning"
        class="flex items-start gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 p-4 text-sm text-amber-200"
      >
        <AlertTriangle class="mt-0.5 h-5 w-5 shrink-0 text-amber-400" />
        <div>
          <p class="font-semibold">Low Memory Warning</p>
          <p class="text-amber-200/80">
            Detected {{ preflight.total_ram_mib }} MiB RAM, below recommended {{ preflight.min_ram_mib }} MiB (4 GiB). Stability is not guaranteed.
          </p>
        </div>
      </div>

      <div v-if="errorText || actionError" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-4 text-sm text-rose-200">
        {{ errorText || actionError }}
      </div>

      <section v-if="preflight" class="grid gap-4 md:grid-cols-3">
        <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4">
          <div class="flex items-center gap-2 text-xs uppercase tracking-wider text-slate-400">
            <Cpu class="h-4 w-4 text-sky-400" />
            <span>System Memory</span>
          </div>
          <p class="mt-2 text-2xl font-semibold">{{ (preflight.total_ram_mib / 1024).toFixed(1) }} GiB</p>
          <p class="text-xs text-slate-400">{{ preflight.total_ram_mib }} MiB &middot; Min 4 GiB (&ge; {{ preflight.min_ram_mib }} MiB)</p>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4">
          <div class="flex items-center gap-2 text-xs uppercase tracking-wider text-slate-400">
            <HardDrive class="h-4 w-4 text-emerald-400" />
            <span>Detected Drives</span>
          </div>
          <p class="mt-2 text-2xl font-semibold">{{ preflight.disks?.length ?? 0 }}</p>
          <p class="text-xs text-slate-400">{{ selectedDisks.length }} selected for 12 GiB system RAID1</p>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-900/70 p-4">
          <div class="flex items-center gap-2 text-xs uppercase tracking-wider text-slate-400">
            <Lock class="h-4 w-4 text-emerald-400" />
            <span>Volume Encryption</span>
          </div>
          <p class="mt-2 text-lg font-semibold text-emerald-300">Mandatory LUKS2</p>
          <p class="text-xs text-slate-400">System layout: 10 GiB OS + 2 GiB encrypted swap</p>
        </div>
      </section>

      <section v-if="preflight" class="rounded-2xl border border-slate-800 bg-slate-900/70 overflow-hidden">
        <div class="border-b border-slate-800 px-6 py-4 flex flex-wrap items-center justify-between gap-4">
          <div>
            <h2 class="text-sm font-semibold uppercase tracking-wider text-slate-200">1. Target Disks &amp; Server Identity</h2>
            <p class="text-xs text-slate-400 mt-0.5">
              First 12 GiB on every selected disk becomes md0 (10 GiB OS) + md1 (2 GiB swap); remaining space stays free for Btrfs RAID pools.
            </p>
          </div>
          <div class="flex items-center gap-2">
            <label for="nas-hostname" class="text-xs text-slate-400">Hostname:</label>
            <input
              id="nas-hostname"
              v-model="hostname"
              type="text"
              :disabled="isLocked"
              class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-sm font-mono text-slate-100 focus:border-sky-500 focus:outline-none disabled:opacity-60"
              placeholder="puq-nas"
            />
          </div>
        </div>

        <div class="overflow-x-auto">
          <table class="w-full text-left text-sm">
            <thead class="bg-slate-950/60 text-xs uppercase text-slate-400">
              <tr>
                <th class="px-6 py-3 w-12">Use</th>
                <th class="px-6 py-3">Drive</th>
                <th class="px-6 py-3">Type</th>
                <th class="px-6 py-3">Size</th>
                <th class="px-6 py-3">Serial</th>
                <th class="px-6 py-3">Model</th>
                <th class="px-6 py-3">Physical Path</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/80">
              <tr
                v-for="(disk, idx) in preflight.disks"
                :key="disk.name"
                class="hover:bg-slate-800/30"
                :class="{ 'opacity-65': !isDiskEligible(disk) }"
              >
                <td class="whitespace-nowrap px-6 py-3">
                  <input
                    type="checkbox"
                    :checked="selectedDisks.includes(disk.dev_path)"
                    :disabled="!isDiskEligible(disk) || isLocked"
                    class="h-4 w-4 rounded border-slate-600 bg-slate-900 text-sky-500 focus:ring-sky-500 disabled:opacity-40"
                    @change="toggleDisk(disk.dev_path)"
                  />
                </td>
                <td class="whitespace-nowrap px-6 py-3">
                  <span class="font-semibold text-slate-100">{{ installerDriveLabel(disk, idx) }}</span>
                  <span class="ml-1.5 font-mono text-xs text-slate-400">({{ disk.dev_path }})</span>
                </td>
                <td class="whitespace-nowrap px-6 py-3">
                  <span
                    class="inline-flex items-center whitespace-nowrap rounded-md px-2 py-0.5 text-xs font-medium"
                    :class="
                      disk.media_type === 'SSD' || disk.media_type === 'NVMe'
                        ? 'bg-emerald-500/15 text-emerald-300'
                        : disk.media_type === 'USB' || disk.bus_type === 'USB'
                          ? 'bg-amber-500/15 text-amber-300'
                          : 'bg-sky-500/15 text-sky-300'
                    "
                  >
                    {{ diskTypeLabel(disk) }}<template v-if="disk.read_only"> (RO)</template>
                  </span>
                </td>
                <td class="whitespace-nowrap px-6 py-3 font-mono text-slate-300">{{ formatSize(disk.size_bytes) }}</td>
                <td class="whitespace-nowrap px-6 py-3 font-mono text-xs text-slate-400">{{ disk.serial || '—' }}</td>
                <td class="whitespace-nowrap px-6 py-3 text-slate-300">{{ formatModel(disk) }}</td>
                <td class="whitespace-nowrap px-6 py-3 font-mono text-xs text-slate-300" :title="disk.by_path">
                  {{ disk.path_label || disk.by_path }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <div class="border-t border-slate-800 bg-rose-950/20 px-6 py-4">
          <label class="flex items-start gap-3 cursor-pointer text-sm">
            <input
              v-model="confirmWipe"
              type="checkbox"
              :disabled="isLocked"
              class="mt-0.5 h-4 w-4 rounded border-rose-500/60 bg-slate-950 text-rose-500 focus:ring-rose-500"
            />
            <span class="text-rose-200">
              <strong class="font-semibold">Destructive Action Confirmation:</strong> All existing partition tables, RAID metadata, and data on the
              <span class="font-mono">{{ selectedDisks.length }}</span> selected disks will be permanently erased and formatted.
            </span>
          </label>
        </div>
      </section>

      <section v-if="preflight" class="rounded-2xl border border-slate-800 bg-slate-900/70 p-6 space-y-4">
        <div>
          <h2 class="text-sm font-semibold uppercase tracking-wider text-slate-200">2. OS Image Bundle Source (.puqos)</h2>
          <p class="text-xs text-slate-400 mt-0.5">
            All OS bundles are verified for SHA-256 integrity and Boot USB compatibility before touching any disk.
          </p>
        </div>

        <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <button
            type="button"
            :disabled="isLocked"
            class="flex items-center gap-2.5 rounded-xl border p-3.5 text-left text-sm transition"
            :class="sourceType === 'usb' ? 'border-sky-500 bg-sky-500/10 text-sky-200' : 'border-slate-800 bg-slate-950/60 text-slate-300 hover:border-slate-700'"
            @click="sourceType = 'usb'"
          >
            <Usb class="h-4 w-4 shrink-0 text-amber-400" />
            <div>
              <div class="font-medium">Boot USB</div>
              <div class="text-xs text-slate-400">{{ sources?.usb_bundles.length ?? 0 }} bundle(s) found</div>
            </div>
          </button>

          <button
            type="button"
            :disabled="isLocked"
            class="flex items-center gap-2.5 rounded-xl border p-3.5 text-left text-sm transition"
            :class="sourceType === 'upload' ? 'border-sky-500 bg-sky-500/10 text-sky-200' : 'border-slate-800 bg-slate-950/60 text-slate-300 hover:border-slate-700'"
            @click="sourceType = 'upload'"
          >
            <Upload class="h-4 w-4 shrink-0 text-sky-400" />
            <div>
              <div class="font-medium">Upload from PC</div>
              <div class="text-xs text-slate-400">Local .puqos archive</div>
            </div>
          </button>

          <button
            type="button"
            :disabled="isLocked"
            class="flex items-center gap-2.5 rounded-xl border p-3.5 text-left text-sm transition"
            :class="sourceType === 'official' ? 'border-sky-500 bg-sky-500/10 text-sky-200' : 'border-slate-800 bg-slate-950/60 text-slate-300 hover:border-slate-700'"
            @click="sourceType = 'official'"
          >
            <Globe class="h-4 w-4 shrink-0 text-emerald-400" />
            <div>
              <div class="font-medium">Download from GitHub</div>
              <div class="text-xs text-slate-400">
                <template v-if="onlineManifestLoading">Checking puqcloud/puq-nas...</template>
                <template v-else-if="onlineManifest?.online && onlineManifest.manifest">
                  v{{ onlineManifest.manifest.version }}
                </template>
                <template v-else>puqcloud/puq-nas releases</template>
              </div>
            </div>
          </button>

          <button
            type="button"
            :disabled="isLocked"
            class="flex items-center gap-2.5 rounded-xl border p-3.5 text-left text-sm transition"
            :class="sourceType === 'url' ? 'border-sky-500 bg-sky-500/10 text-sky-200' : 'border-slate-800 bg-slate-950/60 text-slate-300 hover:border-slate-700'"
            @click="sourceType = 'url'"
          >
            <Download class="h-4 w-4 shrink-0 text-indigo-400" />
            <div>
              <div class="font-medium">Custom URL / Mirror</div>
              <div class="text-xs text-slate-400">HTTP / HTTPS mirror</div>
            </div>
          </button>
        </div>

        <div v-if="sourceType === 'usb'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div v-if="sources?.usb_bundles.length" class="space-y-2">
            <label class="text-xs text-slate-400 block">Select OS bundle stored on Boot USB:</label>
            <select
              v-model="selectedUSBBundle"
              :disabled="isLocked"
              class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-2 text-sm font-mono text-slate-100"
            >
              <option v-for="b in sources.usb_bundles" :key="b.path" :value="b.path">
                {{ b.name }} ({{ formatSize(b.size_bytes) }})
              </option>
            </select>
          </div>
          <p v-else class="text-xs text-slate-400">No .puqos bundle detected on Boot USB. Upload from PC or provide a mirror URL.</p>
        </div>

        <div v-if="sourceType === 'upload'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
          <div class="rounded-lg border border-sky-500/30 bg-sky-500/10 px-3 py-2 text-xs text-sky-200">
            <strong>Required before installation:</strong> Select your <span class="font-mono">.puqos</span> OS image file below and click <strong>Upload &amp; Verify</strong> to transfer it to the server and wait for SHA-256 checksum verification to complete.
          </div>
          <div class="flex flex-wrap items-center gap-3">
            <input
              type="file"
              accept=".puqos"
              :disabled="isLocked || uploading"
              class="text-xs text-slate-300 file:mr-3 file:rounded-lg file:border-0 file:bg-slate-800 file:px-3 file:py-1.5 file:text-xs file:font-medium file:text-slate-200 hover:file:bg-slate-700"
              @change="onFileChange"
            />
            <button
              type="button"
              :disabled="!selectedFile || uploading || isLocked"
              class="inline-flex items-center gap-2 rounded-lg bg-sky-600 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-sky-500 disabled:opacity-50"
              @click="uploadBundle"
            >
              <PuqLoader v-if="uploading" variant="spinner" class="h-3.5 w-3.5" />
              <Upload v-else class="h-3.5 w-3.5" />
              {{ uploading ? (uploadVerifying ? 'Verifying SHA-256...' : `Uploading ${uploadPercent}%...`) : 'Upload & Verify' }}
            </button>
          </div>

          <div v-if="uploading" class="space-y-1.5 rounded-lg border border-slate-800 bg-slate-900/70 p-3 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="inline-flex items-center gap-2 font-medium text-sky-300">
                <PuqLoader :variant="uploadVerifying ? 'chase' : 'wave'" class="h-6 w-6" />
                <span>{{ uploadVerifying ? 'Verifying SHA-256 &amp; bundle integrity on server...' : 'Uploading OS bundle to server...' }}</span>
              </span>
              <span class="font-mono text-slate-300">
                {{ uploadPercent }}% &middot; {{ (uploadLoadedBytes / (1024 * 1024)).toFixed(1) }} / {{ (uploadTotalBytes / (1024 * 1024)).toFixed(1) }} MiB
                <template v-if="!uploadVerifying && uploadSpeedBps > 0">
                  &middot; {{ (uploadSpeedBps / (1024 * 1024)).toFixed(1) }} MB/s
                </template>
              </span>
            </div>
            <div class="h-2 w-full overflow-hidden rounded-full bg-slate-800">
              <div
                class="h-full transition-all duration-150"
                :class="uploadVerifying ? 'bg-emerald-500 animate-pulse' : 'bg-sky-500'"
                :style="{ width: `${uploadPercent}%` }"
              />
            </div>
          </div>

          <p v-if="uploadError" class="text-xs text-rose-300">{{ uploadError }}</p>

          <div
            v-if="uploadedInspect"
            class="space-y-1.5 rounded-lg border px-3 py-2 text-xs"
            :class="
              uploadedInspect.compatibility === 'incompatible'
                ? 'border-rose-500/40 bg-rose-500/10 text-rose-200'
                : uploadedInspect.compatibility === 'warning'
                  ? 'border-amber-500/40 bg-amber-500/10 text-amber-200'
                  : 'border-emerald-500/40 bg-emerald-500/10 text-emerald-200'
            "
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <PackageCheck class="h-4 w-4 shrink-0" />
                <span class="font-mono">{{ uploadedInspect.bundle_name }}</span>
                <span>&middot; os_version: <strong>{{ uploadedInspect.manifest.os_version }}</strong></span>
                <span>&middot; min_boot_version: <strong>{{ uploadedInspect.manifest.min_boot_version }}</strong></span>
              </div>
              <span class="font-medium">SHA-256 Verified &middot; {{ uploadedInspect.compat_message }}</span>
            </div>
            <div v-if="uploadedInspect.compatibility === 'incompatible'" class="text-[11px] text-rose-200/90">
              Boot USB version ({{ preflight?.boot_version }}) is incompatible with this bundle. Update your Read-Only Boot USB image first or pick a compatible bundle.
            </div>
          </div>
        </div>

        <div v-if="sourceType === 'official'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-2.5 text-xs text-slate-300">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div>
              Manifest URL: <span class="font-mono text-sky-300">{{ sources?.official_repo_url }}</span>
            </div>
            <button
              type="button"
              :disabled="onlineManifestLoading || isLocked"
              class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
              @click="loadOnlineManifest"
            >
              <PuqLoader v-if="onlineManifestLoading" variant="spinner" class="h-3.5 w-3.5" />
              <RefreshCw v-else class="h-3 w-3" />
              Check GitHub
            </button>
          </div>
          <div
            v-if="onlineManifest?.online && onlineManifest.manifest && onlineManifest.signature_verified"
            class="rounded-lg border border-emerald-500/30 bg-emerald-500/10 p-3 text-emerald-200 space-y-1"
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="font-semibold">
                PUQ-NAS {{ onlineManifest.manifest.version }} ({{ onlineManifest.manifest.channel }})
              </span>
              <span class="font-mono text-[11px] text-emerald-300">
                Ed25519 Signed &middot; {{ onlineManifest.manifest.os_bundle ? formatSize(onlineManifest.manifest.os_bundle.size_bytes) : 'N/A' }}
              </span>
            </div>
            <p v-if="onlineManifest.manifest.changelog" class="max-h-40 overflow-y-auto text-[11px] text-emerald-100/80 whitespace-pre-line">
              {{ onlineManifest.manifest.changelog }}
            </p>
          </div>
          <div
            v-else-if="onlineManifest && !onlineManifestLoading"
            class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-3 text-amber-200"
          >
            Offline — use local .puqos upload or Boot USB bundle.
            <span v-if="onlineManifest.error" class="block text-[11px] text-amber-200/80 mt-0.5">{{ onlineManifest.error }}</span>
          </div>
        </div>

        <div v-if="sourceType === 'url'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <label class="text-xs text-slate-400 block mb-1.5">Local Mirror or Web Server .puqos URL:</label>
          <input
            v-model="customURL"
            type="url"
            :disabled="isLocked"
            placeholder="http://192.168.1.10/puq-nas-os-latest-amd64.puqos"
            class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-2 text-sm font-mono text-slate-100 focus:border-sky-500 focus:outline-none"
          />
        </div>
      </section>

      <section v-if="preflight" class="rounded-2xl border border-slate-800 bg-slate-900/70 p-6 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div class="flex items-center gap-2.5">
            <KeyRound class="h-5 w-5 text-amber-400" />
            <div>
              <h2 class="text-sm font-semibold uppercase tracking-wider text-slate-200">3. Mandatory LUKS2 Master Encryption Key</h2>
              <p class="text-xs text-slate-400">
                Saved as <span class="font-mono text-slate-200">{{ keyFilename }}</span> for device identification. Required on every reboot.
              </p>
            </div>
          </div>
          <div v-if="masterKey" class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700"
              @click="copyMasterKey"
            >
              <Copy class="h-3.5 w-3.5" />
              {{ copiedKey ? 'Copied!' : 'Copy Key' }}
            </button>
            <a
              :href="keyDownloadHref"
              :download="keyFilename"
              class="inline-flex items-center gap-1.5 rounded-lg bg-amber-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-amber-500"
            >
              <Download class="h-3.5 w-3.5" />
              Download .key
            </a>
            <button
              type="button"
              :disabled="isLocked"
              class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
              @click="generateKey(true)"
            >
              <RefreshCw class="h-3.5 w-3.5" />
              Regenerate
            </button>
          </div>
        </div>

        <div v-if="masterKey" class="rounded-xl border border-amber-500/30 bg-slate-950 p-4 font-mono text-sm text-amber-200 break-all">
          <div class="text-xs text-slate-400 mb-1">
            Node ID: {{ masterKey.node_id }} &middot; Key ID: {{ masterKey.key_id }}
          </div>
          <div class="select-all text-base tracking-wide">{{ masterKey.passphrase }}</div>
        </div>

        <div class="flex items-start gap-3 rounded-xl border border-amber-500/30 bg-amber-500/10 p-3.5 text-xs text-amber-200">
          <AlertTriangle class="mt-0.5 h-4 w-4 shrink-0 text-amber-400" />
          <label class="flex items-start gap-2.5 cursor-pointer">
            <input
              v-model="confirmKeySaved"
              type="checkbox"
              :disabled="isLocked"
              class="mt-0.5 h-4 w-4 rounded border-amber-500/60 bg-slate-950 text-amber-500"
            />
            <span>
              I have downloaded and stored this Master Key safely. Without it, the server <strong>cannot boot or unlock data</strong> after reboot.
            </span>
          </label>
        </div>
      </section>

      <section v-if="preflight" class="rounded-2xl border border-slate-800 bg-slate-900/70 p-6 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-4">
          <div class="flex items-center gap-3">
            <PuqLoader v-if="status.state === 'running'" variant="wave" class="h-8 w-8" />
            <div>
              <h2 class="text-sm font-semibold uppercase tracking-wider text-slate-200">4. Execute Installation</h2>
              <p class="text-xs text-slate-400 mt-0.5">{{ status.current_step }}</p>
            </div>
          </div>
          <button
            v-if="status.state !== 'completed'"
            type="button"
            :disabled="!canInstall"
            class="inline-flex items-center gap-2 rounded-xl bg-emerald-600 px-5 py-2.5 text-sm font-semibold text-white hover:bg-emerald-500 disabled:cursor-not-allowed disabled:opacity-40"
            @click="startInstall"
          >
            <PuqLoader v-if="status.state === 'running'" variant="spinner" class="h-4 w-4" />
            <ShieldCheck v-else class="h-4 w-4" />
            {{ status.state === 'running' ? 'Installing...' : 'Format Disks & Install PUQ-NAS' }}
          </button>
        </div>

        <div v-if="status.state !== 'idle'" class="space-y-3">
          <div class="h-2.5 w-full overflow-hidden rounded-full bg-slate-800">
            <div
              class="h-full transition-all duration-300"
              :class="status.state === 'failed' ? 'bg-rose-500' : 'bg-emerald-500'"
              :style="{ width: `${status.progress}%` }"
            />
          </div>

          <div
            v-if="status.state === 'running' && (status.download_total ?? 0) > 0"
            class="space-y-1 rounded-lg border border-slate-800 bg-slate-950/80 p-2.5 text-xs"
          >
            <div class="flex items-center justify-between text-sky-300">
              <span class="inline-flex items-center gap-2">
                <PuqLoader variant="wave" class="h-5 w-5" />
                <span>Downloading OS bundle from GitHub Releases...</span>
              </span>
              <span class="font-mono">
                {{ status.download_percent ?? 0 }}% &middot;
                {{ ((status.download_bytes ?? 0) / (1024 * 1024)).toFixed(1) }} / {{ ((status.download_total ?? 0) / (1024 * 1024)).toFixed(1) }} MiB
                <template v-if="(status.download_speed_bps ?? 0) > 0">
                  &middot; {{ ((status.download_speed_bps ?? 0) / (1024 * 1024)).toFixed(1) }} MB/s
                </template>
              </span>
            </div>
            <div class="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
              <div class="h-full bg-sky-500 transition-all duration-150" :style="{ width: `${status.download_percent ?? 0}%` }" />
            </div>
          </div>

          <div class="max-h-48 overflow-y-auto rounded-xl border border-slate-800 bg-slate-950 p-3 font-mono text-xs space-y-1">
            <div v-for="(step, idx) in status.steps" :key="idx" class="text-slate-300">
              <span class="text-slate-500">[{{ step.time }}]</span> {{ step.message }}
            </div>
          </div>
        </div>

        <div
          v-if="status.state === 'completed'"
          class="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-4"
        >
          <div class="flex items-start gap-3 text-sm text-emerald-200">
            <CheckCircle2 class="mt-0.5 h-5 w-5 shrink-0 text-emerald-400" />
            <div>
              <p class="font-semibold">PUQ-NAS {{ status.installed_os_version }} Installed Successfully</p>
              <p class="text-xs text-emerald-200/80 font-mono">
                Node ID: {{ status.node_id }} &middot; Key File: {{ keyFilename }}
              </p>
            </div>
          </div>
          <div class="flex items-center gap-2">
            <a
              :href="keyDownloadHref"
              :download="keyFilename"
              class="inline-flex items-center gap-1.5 rounded-lg border border-emerald-500/40 bg-slate-900 px-3 py-2 text-xs font-medium text-emerald-200 hover:bg-slate-800"
            >
              <Download class="h-3.5 w-3.5" />
              Save Master Key
            </a>
            <button
              type="button"
              :disabled="rebooting"
              class="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-60"
              @click="triggerReboot"
            >
              <PuqLoader v-if="rebooting" variant="spinner" class="h-3.5 w-3.5" />
              <Power v-else class="h-3.5 w-3.5" />
              {{ rebooting ? 'Rebooting...' : 'Reboot Server' }}
            </button>
          </div>
        </div>
      </section>

      <section v-if="preflight" class="rounded-2xl border border-slate-800 bg-slate-900/70 overflow-hidden">
        <div class="border-b border-slate-800 px-6 py-4 flex items-center gap-2">
          <Network class="h-4 w-4 text-sky-400" />
          <h2 class="text-sm font-semibold uppercase tracking-wider text-slate-300">Network Interfaces</h2>
        </div>
        <div class="divide-y divide-slate-800/80">
          <div
            v-for="iface in preflight.interfaces"
            :key="iface.name"
            class="flex flex-wrap items-center justify-between gap-2 px-6 py-3 text-sm"
          >
            <div class="flex items-center gap-3">
              <span class="font-mono font-medium text-slate-200">{{ iface.name }}</span>
              <span class="font-mono text-xs text-slate-400">{{ iface.mac }}</span>
              <span
                class="rounded px-2 py-0.5 text-xs"
                :class="iface.state === 'up' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'"
              >
                {{ iface.state }}
              </span>
            </div>
            <div class="font-mono text-xs text-slate-300">
              {{ iface.ipv4?.length ? iface.ipv4.join(', ') : 'No IPv4 assigned' }}
            </div>
          </div>
        </div>
      </section>

      <footer class="flex items-center justify-between rounded-xl border border-slate-800 bg-slate-900/50 px-6 py-4 text-xs text-slate-400">
        <div class="flex items-center gap-2.5">
          <PuqLogo variant="cube" class="h-5 w-5" />
          <span>PUQ-NAS Network Installer &middot; 12 GiB RAID1 + Mandatory LUKS2 Vault</span>
        </div>
        <span>GPL-3.0-or-later</span>
      </footer>
    </div>
    <PowerStateOverlay
      v-if="powerOverlayMode"
      :mode="powerOverlayMode"
      :hostname="hostname || preflight?.hostname || 'puq-nas'"
      :remaining-seconds="powerRemainingSec"
      :status-note="powerStatusNote"
    />
  </main>
</template>
