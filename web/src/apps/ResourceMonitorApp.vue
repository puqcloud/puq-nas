<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  Activity,
  Bell,
  Cpu,
  Gauge,
  HardDrive,
  ListChecks,
  Plus,
  RefreshCw,
  Settings,
  SlidersHorizontal,
  Star,
  Thermometer,
  Trash2,
  Users,
  X,
} from 'lucide-vue-next'
import ActionButton from '../components/ActionButton.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import PuqModal from '../components/ui/PuqModal.vue'
import PuqConfirmModal from '../components/PuqConfirmModal.vue'
import { onServerEvent } from '../desktop/useEventStream'
import type {
  AppId,
  DiskIORate,
  MonitorSettings,
  ProcessInfo,
  SensorAlarmSettings,
  SensorReading,
  SensorsSnapshot,
  SessionSummary,
  StorageDiskView,
  StorageOverview,
  TelemetrySnapshot,
} from '../desktop/types'

interface ServiceEntry {
  id: string
  name: string
  state: string
  pid: number
  uptime_sec: number
  rss_bytes: number
}

const props = defineProps<{
  telemetry: TelemetrySnapshot | null
  history: TelemetrySnapshot[]
  sessions: SessionSummary[]
  initialSection?: string
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  (e: 'open-app', appId: AppId, section?: string): void
}>()

const activeSection = ref<'performance' | 'sensors' | 'tasks' | 'connections' | 'speed_limit' | 'alarms' | 'settings'>(
  props.initialSection === 'sensors' ? 'sensors' : 'performance',
)

watch(
  () => props.initialSection,
  (sec) => {
    if (sec === 'sensors') activeSection.value = 'sensors'
  },
)
const perfTab = ref<'overview' | 'cpu' | 'memory' | 'gpu' | 'network' | 'disk' | 'volume' | 'nfs' | 'lun' | 'wifi'>('overview')
const selectedGPUId = ref<string>('')
const taskTab = ref<'processes' | 'services'>('processes')
const connTab = ref<'connected' | 'advanced'>('connected')

const selectedNetIface = ref<string>('__all__')
const selectedDiskName = ref<string>('__all__')
const showDiskCustomModal = ref(false)
const customDiskSelection = ref<string[]>([])
const showVolCustomModal = ref(false)
const customVolSelection = ref<string[]>([])

const storageOv = ref<StorageOverview | null>(null)
const storageLoading = ref(false)
const processes = ref<ProcessInfo[]>([])
const procLoading = ref(false)
const procSearch = ref('')
const procSortBy = ref<'rss' | 'cpu' | 'pid' | 'name'>('rss')
const confirmEndPID = ref<ProcessInfo | null>(null)
const endingTask = ref(false)

const servicesList = ref<ServiceEntry[]>([])
const svcSearch = ref('')
const svcSortBy = ref<'rss' | 'name'>('rss')
const actingSvcId = ref<string | null>(null)

const connSearch = ref('')
const connProtoFilter = ref('ALL')
const connIPFilter = ref('')
const confirmKickSession = ref<SessionSummary | null>(null)
const kickingSession = ref(false)

const settings = ref<MonitorSettings>({
  usage_history_enabled: true,
  history_minutes: 15,
  rate_unit: 'auto',
  poll_interval_sec: 2,
  speed_limits: [],
  alarms: [],
})
const newRuleTarget = ref('admin')
const newRuleProto = ref('SMB')
const newRuleUp = ref(50)
const newRuleDown = ref(100)
const newAlarmMetric = ref('cpu')
const newAlarmThreshold = ref(85)
const savingSettings = ref(false)
const monitorMsg = ref<string | null>(null)
watch(monitorMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Resource Monitor')
    monitorMsg.value = null
  }
})
const monitorErr = ref<string | null>(null)

const sensorsSnap = ref<SensorsSnapshot | null>(null)
const sensorsLoading = ref(false)
const sensorAlarmCfg = ref<SensorAlarmSettings | null>(null)
const savingSensorAlarms = ref(false)
const selectedSensorId = ref<string>('')
const editingSensorModal = ref<SensorReading | null>(null)
const editSensorWarn = ref<string>('')
const editSensorCrit = ref<string>('')
const editSensorMinRPM = ref<string>('')
const editSensorEnabled = ref<boolean>(true)
let unsubSensorSSE: (() => void) | null = null

async function loadSensorsAndSettings(refresh = false) {
  sensorsLoading.value = true
  try {
    const [sRes, cfgRes] = await Promise.all([
      fetch(`/api/v1/system/sensors?history=1${refresh ? '&refresh=1' : ''}`, { cache: 'no-store' }),
      fetch('/api/v1/system/sensors/settings', { cache: 'no-store' }),
    ])
    if (sRes.ok) {
      sensorsSnap.value = (await sRes.json()) as SensorsSnapshot
      if (!selectedSensorId.value) {
        const first = sensorsSnap.value.temperatures.find((t) => t.has_numeric && !t.standby) || sensorsSnap.value.fans[0]
        if (first) selectedSensorId.value = first.id
      }
    }
    if (cfgRes.ok) {
      sensorAlarmCfg.value = (await cfgRes.json()) as SensorAlarmSettings
    }
  } catch {
    // Non-fatal.
  } finally {
    sensorsLoading.value = false
  }
}

async function saveSensorAlarmSettings(cfgToSave?: SensorAlarmSettings, successMsg = 'Sensor alarm thresholds saved.') {
  const target = cfgToSave || sensorAlarmCfg.value
  if (!target) return
  savingSensorAlarms.value = true
  monitorErr.value = null
  try {
    const res = await fetch('/api/v1/system/sensors/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(target),
    })
    const payload = (await res.json()) as SensorAlarmSettings & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    sensorAlarmCfg.value = payload
    monitorMsg.value = successMsg
    await loadSensorsAndSettings(false)
  } catch (e) {
    monitorErr.value = e instanceof Error ? e.message : 'Failed to save sensor alarm settings'
  } finally {
    savingSensorAlarms.value = false
  }
}

async function toggleSensorPin(sr: SensorReading) {
  if (!sensorAlarmCfg.value) return
  const next = JSON.parse(JSON.stringify(sensorAlarmCfg.value)) as SensorAlarmSettings
  const cur = next.overrides[sr.id] || { pinned_to_widget: false }
  cur.pinned_to_widget = !sr.pinned_to_widget
  next.overrides[sr.id] = cur
  await saveSensorAlarmSettings(next, cur.pinned_to_widget ? `Pinned ${sr.name} to Desktop Widget.` : `Unpinned ${sr.name} from Desktop Widget.`)
}

function openSensorThresholdModal(sr: SensorReading) {
  editingSensorModal.value = sr
  const ov = sensorAlarmCfg.value?.overrides?.[sr.id]
  editSensorWarn.value = ov?.warning_c !== undefined ? String(ov.warning_c) : ''
  editSensorCrit.value = ov?.critical_c !== undefined ? String(ov.critical_c) : ''
  editSensorMinRPM.value = ov?.min_rpm !== undefined ? String(ov.min_rpm) : ''
  editSensorEnabled.value = ov?.alarm_enabled ?? true
}

async function saveSensorThresholdModal() {
  if (!editingSensorModal.value || !sensorAlarmCfg.value) return
  const sr = editingSensorModal.value
  const next = JSON.parse(JSON.stringify(sensorAlarmCfg.value)) as SensorAlarmSettings
  const cur = next.overrides[sr.id] || { pinned_to_widget: sr.pinned_to_widget }
  if (sr.unit === 'RPM') {
    const mr = Number(editSensorMinRPM.value)
    cur.min_rpm = editSensorMinRPM.value.trim() !== '' && Number.isFinite(mr) && mr >= 0 ? Math.round(mr) : undefined
  } else {
    const wv = Number(editSensorWarn.value)
    const cv = Number(editSensorCrit.value)
    cur.warning_c = editSensorWarn.value.trim() !== '' && Number.isFinite(wv) ? wv : undefined
    cur.critical_c = editSensorCrit.value.trim() !== '' && Number.isFinite(cv) ? cv : undefined
  }
  cur.alarm_enabled = editSensorEnabled.value
  next.overrides[sr.id] = cur
  await saveSensorAlarmSettings(next, `Updated thresholds for ${sr.name}.`)
  if (!monitorErr.value) {
    editingSensorModal.value = null
  }
}

const selectedSensorReading = computed(() => {
  const s = sensorsSnap.value
  if (!s) return null
  return [...s.temperatures, ...s.fans, ...s.power, ...s.voltages].find((r) => r.id === selectedSensorId.value) || null
})

const selectedSensorSeries = computed(() => {
  const pts = sensorsSnap.value?.history?.[selectedSensorId.value] || []
  const vals = pts.map((p) => p.value)
  const maxV = vals.length > 0 ? Math.max(10, ...vals) * 1.15 : 100
  return buildSeries(vals, maxV)
})

let bgPollTimer: number | null = null

const HISTORY_WINDOW = 30

function clearPollTimer() {
  if (bgPollTimer !== null) {
    window.clearInterval(bgPollTimer)
    bgPollTimer = null
  }
}

function formatRate(bytesSec: number): string {
  const unit = settings.value.rate_unit || 'auto'
  const kb = bytesSec / 1024
  if (unit === 'kbps') return `${kb.toFixed(1)} KB/s`
  if (unit === 'mbps' || kb >= 1024) return `${(kb / 1024).toFixed(2)} MB/s`
  return `${kb.toFixed(1)} KB/s`
}

function formatSysBytes(bytes: number | undefined): string {
  if (!bytes || bytes <= 0) return '0 B'
  const gib = 1024 * 1024 * 1024
  if (bytes >= gib) return `${(bytes / gib).toFixed(2)} GiB`
  if (bytes >= 1024 * 1024) return `${Math.round(bytes / (1024 * 1024))} MiB`
  return `${Math.round(bytes / 1024)} KiB`
}

function formatCount(value: number | undefined): string {
  return Math.round(Number(value || 0)).toLocaleString()
}

function sysPct(used: number | undefined, total: number | undefined): number {
  if (!used || !total || total <= 0) return 0
  return Math.min(100, Math.max(0, (used * 100) / total))
}

function buildSeries(rawVals: number[], maxVal: number): { line: string; area: string } {
  const padded = new Array<number>(Math.max(0, HISTORY_WINDOW - rawVals.length)).fill(0).concat(rawVals.slice(-HISTORY_WINDOW))
  const cap = Math.max(1, maxVal)
  const step = 100 / (padded.length - 1)
  const pts = padded.map((v, i) => {
    const x = (i * step).toFixed(2)
    const ratio = Math.min(1, Math.max(0, v / cap))
    const y = (96 - ratio * 88).toFixed(2)
    return `${x},${y}`
  })
  return {
    line: pts.join(' '),
    area: `0,98 ${pts.join(' ')} 100,98`,
  }
}

const cpuSeries = computed(() => buildSeries(props.history.map((h) => h.cpu_percent), 100))
const memSeries = computed(() => buildSeries(props.history.map((h) => h.mem_percent), 100))

const gpusList = computed(() => props.telemetry?.gpus || [])
const perfTabsList = computed(() => {
  const base: Array<'overview' | 'cpu' | 'memory' | 'gpu' | 'network' | 'disk' | 'volume' | 'nfs' | 'lun' | 'wifi'> = [
    'overview',
    'cpu',
    'memory',
  ]
  if (gpusList.value.length > 0) base.push('gpu')
  base.push('network', 'disk', 'volume', 'nfs', 'lun', 'wifi')
  return base
})
const activeGPU = computed(() => {
  const list = gpusList.value
  if (list.length === 0) return null
  return list.find((g) => g.id === selectedGPUId.value) || list[0]
})
const gpuUtilSeries = computed(() => {
  const gid = activeGPU.value?.id
  return buildSeries(
    props.history.map((h) => h.gpus?.find((g) => g.id === gid)?.util_percent ?? 0),
    100,
  )
})
const gpuMemSeries = computed(() => {
  const gid = activeGPU.value?.id
  return buildSeries(
    props.history.map((h) => h.gpus?.find((g) => g.id === gid)?.mem_percent ?? 0),
    100,
  )
})

// Memory Composition segments (MiB).
const memComp = computed(() => {
  const t = props.telemetry
  const total = Math.max(1, t?.mem_total_mib || 0)
  const reserved = t?.mem_reserved_mib ?? 0
  const used = t?.mem_used_mib ?? 0
  const cached = (t?.mem_cached_mib ?? 0) + (t?.mem_buffers_mib ?? 0)
  const free = t?.mem_free_mib ?? Math.max(0, total - reserved - used - cached)
  return {
    total,
    reserved,
    used,
    cached,
    free,
    reservedPct: (reserved * 100) / total,
    usedPct: (used * 100) / total,
    cachedPct: (cached * 100) / total,
    freePct: (free * 100) / total,
  }
})

// Network charts (all interfaces or selected interface).
const showVirtualNetIfaces = ref(false)
const procGrouped = ref(true)
const collapsedProcGroups = ref<Record<string, boolean>>({})

const netIfaces = computed(() => {
  const rates = props.telemetry?.net_rates || []
  return rates
    .filter((n) => showVirtualNetIfaces.value || !n.virtual)
    .map((n) => n.name)
})

const netRxHistory = computed(() =>
  props.history.map((h) => {
    if (selectedNetIface.value === '__all__') return h.net_rx_bytes_sec
    return h.net_rates.find((r) => r.name === selectedNetIface.value)?.rx_bytes_sec || 0
  }),
)
const netTxHistory = computed(() =>
  props.history.map((h) => {
    if (selectedNetIface.value === '__all__') return h.net_tx_bytes_sec
    return h.net_rates.find((r) => r.name === selectedNetIface.value)?.tx_bytes_sec || 0
  }),
)
const netMax = computed(() => {
  const peak = Math.max(0, ...netRxHistory.value, ...netTxHistory.value)
  return Math.max(10240, Math.ceil(peak * 1.25))
})
const rxSeries = computed(() => buildSeries(netRxHistory.value, netMax.value))
const txSeries = computed(() => buildSeries(netTxHistory.value, netMax.value))
const currentNetRx = computed(() => {
  if (!props.telemetry) return 0
  if (selectedNetIface.value === '__all__') return props.telemetry.net_rx_bytes_sec
  return props.telemetry.net_rates.find((r) => r.name === selectedNetIface.value)?.rx_bytes_sec || 0
})
const currentNetTx = computed(() => {
  if (!props.telemetry) return 0
  if (selectedNetIface.value === '__all__') return props.telemetry.net_tx_bytes_sec
  return props.telemetry.net_rates.find((r) => r.name === selectedNetIface.value)?.tx_bytes_sec || 0
})

// Eligible disks (exclude Boot USB RO and Deactivated disks per TASK-030).
const monitoredDisks = computed(() => {
  const ratesByName = new Map((props.telemetry?.disk_rates || []).map((r) => [r.name, r]))
  const disks = (storageOv.value?.disks || []).filter(
    (d) => !d.is_boot_usb && !d.read_only && d.status !== 'Deactivated',
  )
  return disks.map((d) => {
    const rate = ratesByName.get(d.name)
    return {
      disk: d,
      readBytesSec: rate?.read_bytes_sec || 0,
      writeBytesSec: rate?.write_bytes_sec || 0,
      readIOPS: rate?.read_iops || 0,
      writeIOPS: rate?.write_iops || 0,
      utilPercent: rate?.util_percent || 0,
    }
  })
})

const visibleCustomDisks = computed(() => {
  if (customDiskSelection.value.length === 0) return monitoredDisks.value
  const set = new Set(customDiskSelection.value)
  return monitoredDisks.value.filter((d) => set.has(d.disk.name))
})

const diskReadHistory = computed(() =>
  props.history.map((h) => {
    const rates = h.disk_rates || []
    if (selectedDiskName.value === '__all__') {
      const allowed = new Set(monitoredDisks.value.map((d) => d.disk.name))
      return rates.filter((r) => allowed.has(r.name)).reduce((acc, r) => acc + r.read_bytes_sec, 0)
    }
    return rates.find((r) => r.name === selectedDiskName.value)?.read_bytes_sec || 0
  }),
)
const diskWriteHistory = computed(() =>
  props.history.map((h) => {
    const rates = h.disk_rates || []
    if (selectedDiskName.value === '__all__') {
      const allowed = new Set(monitoredDisks.value.map((d) => d.disk.name))
      return rates.filter((r) => allowed.has(r.name)).reduce((acc, r) => acc + r.write_bytes_sec, 0)
    }
    return rates.find((r) => r.name === selectedDiskName.value)?.write_bytes_sec || 0
  }),
)
const diskMax = computed(() => Math.max(10240, Math.ceil(Math.max(0, ...diskReadHistory.value, ...diskWriteHistory.value) * 1.25)))
const diskReadSeries = computed(() => buildSeries(diskReadHistory.value, diskMax.value))
const diskWriteSeries = computed(() => buildSeries(diskWriteHistory.value, diskMax.value))
const totalDiskSummary = computed(() => ({
  read: monitoredDisks.value.reduce((a, d) => a + d.readBytesSec, 0),
  write: monitoredDisks.value.reduce((a, d) => a + d.writeBytesSec, 0),
  readIOPS: monitoredDisks.value.reduce((a, d) => a + d.readIOPS, 0),
  writeIOPS: monitoredDisks.value.reduce((a, d) => a + d.writeIOPS, 0),
  util: monitoredDisks.value.length > 0 ? Math.max(...monitoredDisks.value.map((d) => d.utilPercent)) : 0,
}))

const selectedVolumeId = ref<string>('__all__')

const visibleVolumes = computed(() => {
  const vols = storageOv.value?.volumes || []
  if (customVolSelection.value.length === 0) return vols
  const set = new Set(customVolSelection.value)
  return vols.filter((v) => set.has(v.id))
})

function poolNameById(poolId: string): string {
  return (storageOv.value?.pools || []).find((p) => p.id === poolId)?.name || poolId || '—'
}

function findVolumeRate(rates: DiskIORate[], volId: string): DiskIORate | undefined {
  const mapper = `puqvol_${volId}`
  return rates.find((r) => r.volume_id === volId || r.mapper_name === mapper)
}

const monitoredVolumes = computed(() => {
  const rates = props.telemetry?.disk_rates || []
  const disks = storageOv.value?.disks || []
  return visibleVolumes.value.map((vol) => {
    const rate = findVolumeRate(rates, vol.id)
    let util = rate?.util_percent || 0
    if (util <= 0) {
      const poolDiskNames = new Set(disks.filter((d) => d.pool_id === vol.pool_id).map((d) => d.name))
      const poolUtils = rates.filter((r) => poolDiskNames.has(r.name)).map((r) => r.util_percent || 0)
      if (poolUtils.length > 0) {
        util = Math.max(...poolUtils)
      }
    }
    return {
      vol,
      poolName: poolNameById(vol.pool_id),
      readBytesSec: rate?.read_bytes_sec || 0,
      writeBytesSec: rate?.write_bytes_sec || 0,
      readIOPS: rate?.read_iops || 0,
      writeIOPS: rate?.write_iops || 0,
      utilPercent: util,
    }
  })
})

const dmVolumeRates = computed(() => (props.telemetry?.disk_rates || []).filter((r) => Boolean(r.volume_id) || r.name.startsWith('dm-')))

const nfsStats = computed(() => props.telemetry?.nfs || null)
const nfsReadSeries = computed(() => {
  const vals = props.history.map((h) => h.nfs?.read_bytes_sec || 0)
  return buildSeries(vals, Math.max(1, ...vals))
})
const nfsWriteSeries = computed(() => {
  const vals = props.history.map((h) => h.nfs?.write_bytes_sec || 0)
  return buildSeries(vals, Math.max(1, ...vals))
})
const nfsRpcSeries = computed(() => {
  const vals = props.history.map((h) => h.nfs?.rpc_calls_sec || 0)
  return buildSeries(vals, Math.max(1, ...vals))
})

function pickVolumeRatesForHistory(rates: DiskIORate[]): DiskIORate[] {
  if (selectedVolumeId.value !== '__all__') {
    const found = findVolumeRate(rates, selectedVolumeId.value)
    return found ? [found] : []
  }
  const byVol = rates.filter((r) => Boolean(r.volume_id))
  if (byVol.length > 0) return byVol
  return rates.filter((r) => r.name.startsWith('dm-'))
}

const volReadHistory = computed(() =>
  props.history.map((h) => pickVolumeRatesForHistory(h.disk_rates || []).reduce((a, r) => a + r.read_bytes_sec, 0)),
)
const volWriteHistory = computed(() =>
  props.history.map((h) => pickVolumeRatesForHistory(h.disk_rates || []).reduce((a, r) => a + r.write_bytes_sec, 0)),
)
const volMax = computed(() => Math.max(10240, Math.ceil(Math.max(0, ...volReadHistory.value, ...volWriteHistory.value) * 1.25)))
const volReadSeries = computed(() => buildSeries(volReadHistory.value, volMax.value))
const volWriteSeries = computed(() => buildSeries(volWriteHistory.value, volMax.value))

const totalVolumeSummary = computed(() => {
  const list = selectedVolumeId.value === '__all__'
    ? monitoredVolumes.value
    : monitoredVolumes.value.filter((m) => m.vol.id === selectedVolumeId.value)
  return {
    read: list.reduce((a, m) => a + m.readBytesSec, 0),
    write: list.reduce((a, m) => a + m.writeBytesSec, 0),
    readIOPS: list.reduce((a, m) => a + m.readIOPS, 0),
    writeIOPS: list.reduce((a, m) => a + m.writeIOPS, 0),
    util: list.length > 0 ? Math.max(...list.map((m) => m.utilPercent)) : 0,
  }
})

function driveLabel(d: Pick<StorageDiskView, 'bay_number' | 'name' | 'dev_path' | 'is_boot_usb'>): string {
  if (d.is_boot_usb) return 'Boot USB'
  if (d.bay_number && d.bay_number > 0) return `Drive ${d.bay_number}`
  return d.name || (d.dev_path ? d.dev_path.split('/').pop() || d.dev_path : '')
}

function driveLabelForDev(devPath: string): string {
  const found = (storageOv.value?.disks || []).find((d) => d.dev_path === devPath)
  if (found) return `${driveLabel(found)} (${devPath})`
  return devPath
}

function cacheForVolume(volumeId: string) {
  return (storageOv.value?.ssd_caches || []).find((c) => c.volume_id === volumeId) || null
}

function volumeNameById(volumeId: string): string {
  return (storageOv.value?.volumes || []).find((v) => v.id === volumeId)?.name || volumeId
}

const cacheRateMap = computed(() => {
  const rates = props.telemetry?.disk_rates || []
  const byName = new Map(rates.map((r) => [r.name, r]))
  const out = new Map<string, { readBytesSec: number; writeBytesSec: number; utilPercent: number }>()
  for (const cache of storageOv.value?.ssd_caches || []) {
    let readBytesSec = 0
    let writeBytesSec = 0
    let utilPercent = 0
    for (const devPath of cache.disks || []) {
      const shortName = devPath.startsWith('/dev/') ? devPath.slice(5) : devPath
      const r = byName.get(shortName)
      if (!r) continue
      readBytesSec += r.read_bytes_sec
      writeBytesSec += r.write_bytes_sec
      if (r.util_percent > utilPercent) utilPercent = r.util_percent
    }
    out.set(cache.volume_id, { readBytesSec, writeBytesSec, utilPercent })
  }
  return out
})

const allCacheDiskNames = computed(() => {
  const names = new Set<string>()
  for (const cache of storageOv.value?.ssd_caches || []) {
    for (const devPath of cache.disks || []) {
      names.add(devPath.startsWith('/dev/') ? devPath.slice(5) : devPath)
    }
  }
  return names
})

const totalCacheRates = computed(() => {
  let readBytesSec = 0
  let writeBytesSec = 0
  let utilPercent = 0
  for (const stats of cacheRateMap.value.values()) {
    readBytesSec += stats.readBytesSec
    writeBytesSec += stats.writeBytesSec
    if (stats.utilPercent > utilPercent) utilPercent = stats.utilPercent
  }
  return { readBytesSec, writeBytesSec, utilPercent }
})

const cacheReadHistory = computed(() =>
  props.history.map((h) =>
    (h.disk_rates || []).filter((r) => allCacheDiskNames.value.has(r.name)).reduce((a, r) => a + r.read_bytes_sec, 0),
  ),
)
const cacheWriteHistory = computed(() =>
  props.history.map((h) =>
    (h.disk_rates || []).filter((r) => allCacheDiskNames.value.has(r.name)).reduce((a, r) => a + r.write_bytes_sec, 0),
  ),
)
const cacheMax = computed(() => Math.max(10240, Math.ceil(Math.max(0, ...cacheReadHistory.value, ...cacheWriteHistory.value) * 1.25)))
const cacheReadSeries = computed(() => buildSeries(cacheReadHistory.value, cacheMax.value))
const cacheWriteSeries = computed(() => buildSeries(cacheWriteHistory.value, cacheMax.value))

// Processes & Services filtering/sorting.
const filteredProcesses = computed(() => {
  const q = procSearch.value.trim().toLowerCase()
  let list = processes.value
  if (q) {
    list = list.filter((p) => p.name.toLowerCase().includes(q) || (p.command || '').toLowerCase().includes(q) || String(p.pid).includes(q))
  }
  return [...list].sort((a, b) => {
    if (procSortBy.value === 'cpu') return b.cpu_time_sec - a.cpu_time_sec
    if (procSortBy.value === 'pid') return a.pid - b.pid
    if (procSortBy.value === 'name') return a.name.localeCompare(b.name)
    return b.rss_bytes - a.rss_bytes
  })
})

const groupedProcesses = computed(() => {
  const defs: Array<{ key: string; title: string; items: ProcessInfo[]; totalCpuSec: number; totalRss: number }> = [
    { key: 'vm', title: 'Virtual Machines', items: [], totalCpuSec: 0, totalRss: 0 },
    { key: 'container', title: 'Containers', items: [], totalCpuSec: 0, totalRss: 0 },
    { key: 'system', title: 'PUQ-NAS & System Services', items: [], totalCpuSec: 0, totalRss: 0 },
  ]
  const map = new Map(defs.map((d) => [d.key, d]))
  for (const p of filteredProcesses.value) {
    const key = p.group === 'vm' || p.group === 'container' ? p.group : 'system'
    const bucket = map.get(key)!
    bucket.items.push(p)
    bucket.totalCpuSec += p.cpu_time_sec
    bucket.totalRss += p.rss_bytes
  }
  return defs.filter((d) => d.items.length > 0)
})

const filteredServices = computed(() => {
  const q = svcSearch.value.trim().toLowerCase()
  let list = servicesList.value
  if (q) list = list.filter((s) => s.id.toLowerCase().includes(q) || s.name.toLowerCase().includes(q))
  return [...list].sort((a, b) => (svcSortBy.value === 'name' ? a.name.localeCompare(b.name) : b.rss_bytes - a.rss_bytes))
})

// Connections filtering.
const filteredSessions = computed(() => {
  const q = connSearch.value.trim().toLowerCase()
  const ip = connIPFilter.value.trim().toLowerCase()
  return props.sessions.filter((s) => {
    if (connProtoFilter.value !== 'ALL' && s.protocol.toUpperCase() !== connProtoFilter.value) return false
    if (ip && !s.client_ip.toLowerCase().includes(ip)) return false
    if (q && !s.username.toLowerCase().includes(q) && !s.client_ip.toLowerCase().includes(q) && !s.protocol.toLowerCase().includes(q)) return false
    return true
  })
})

const triggeredAlarms = computed(() => {
  const t = props.telemetry
  if (!t) return [] as string[]
  const out: string[] = []
  for (const r of settings.value.alarms) {
    if (!r.enabled) continue
    if (r.metric === 'cpu' && t.cpu_percent >= r.threshold_pct) out.push(`CPU ${t.cpu_percent.toFixed(1)}% >= ${r.threshold_pct}%`)
    if (r.metric === 'memory' && t.mem_percent >= r.threshold_pct) out.push(`Memory ${t.mem_percent.toFixed(1)}% >= ${r.threshold_pct}%`)
    if (r.metric === 'swap' && t.swap_percent >= r.threshold_pct) out.push(`Swap ${t.swap_percent.toFixed(1)}% >= ${r.threshold_pct}%`)
  }
  return out
})

const sysStorage = computed(() => props.telemetry?.system_storage)

async function loadStorageOverview() {
  storageLoading.value = true
  try {
    const res = await fetch('/api/v1/storage/overview', { cache: 'no-store' })
    if (res.ok) storageOv.value = (await res.json()) as StorageOverview
  } catch {
    // Non-fatal if storage service is restarting.
  } finally {
    storageLoading.value = false
  }
}

async function loadTasksAndServices(quiet = false) {
  if (!quiet) procLoading.value = true
  try {
    const [tRes, sRes] = await Promise.all([
      fetch('/api/v1/system/tasks', { cache: 'no-store' }),
      fetch('/api/v1/services', { cache: 'no-store' }),
    ])
    if (tRes.ok) {
      const payload = (await tRes.json()) as { processes?: ProcessInfo[] }
      processes.value = payload.processes || []
    }
    if (sRes.ok) {
      const payload = (await sRes.json()) as { services?: ServiceEntry[] }
      servicesList.value = payload.services || []
    }
  } finally {
    if (!quiet) procLoading.value = false
  }
}

async function endProcess(proc: ProcessInfo) {
  endingTask.value = true
  monitorErr.value = null
  monitorMsg.value = null
  try {
    const res = await fetch(`/api/v1/system/tasks/${proc.pid}/end`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    monitorMsg.value = `Sent SIGTERM to ${proc.name} (PID ${proc.pid}).`
    confirmEndPID.value = null
    await loadTasksAndServices(true)
  } catch (e) {
    monitorErr.value = e instanceof Error ? e.message : 'Failed to end task'
    confirmEndPID.value = null
  } finally {
    endingTask.value = false
  }
}

async function runServiceAction(svc: ServiceEntry, action: 'start' | 'stop' | 'restart') {
  actingSvcId.value = svc.id
  monitorErr.value = null
  try {
    const res = await fetch(`/api/v1/services/${encodeURIComponent(svc.id)}/${action}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    await loadTasksAndServices(true)
  } catch (e) {
    monitorErr.value = e instanceof Error ? e.message : `Failed to ${action} ${svc.id}`
  } finally {
    actingSvcId.value = null
  }
}

async function kickSession(sess: SessionSummary) {
  kickingSession.value = true
  monitorErr.value = null
  monitorMsg.value = null
  try {
    const res = await fetch(`/api/v1/auth/sessions/${encodeURIComponent(sess.id)}`, { method: 'DELETE' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    monitorMsg.value = `Disconnected ${sess.username} (${sess.client_ip}).`
    confirmKickSession.value = null
    emit('refresh')
  } catch (e) {
    monitorErr.value = e instanceof Error ? e.message : 'Failed to disconnect session'
    confirmKickSession.value = null
  } finally {
    kickingSession.value = false
  }
}

async function loadMonitorSettings() {
  try {
    const res = await fetch('/api/v1/system/monitor/settings', { cache: 'no-store' })
    if (res.ok) {
      settings.value = (await res.json()) as MonitorSettings
    }
  } catch {
    // Ignore transient errors on startup.
  }
}

async function saveMonitorSettings(msg = 'Resource Monitor settings saved to vault.') {
  savingSettings.value = true
  monitorErr.value = null
  monitorMsg.value = null
  try {
    const res = await fetch('/api/v1/system/monitor/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(settings.value),
    })
    const payload = (await res.json()) as MonitorSettings & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    settings.value = payload
    monitorMsg.value = msg
  } catch (e) {
    monitorErr.value = e instanceof Error ? e.message : 'Failed to save monitor settings'
  } finally {
    savingSettings.value = false
  }
}

function addSpeedLimitRule() {
  if (!newRuleTarget.value.trim()) return
  settings.value.speed_limits.push({
    id: `sl-${Date.now()}`,
    target: newRuleTarget.value.trim(),
    protocol: newRuleProto.value,
    upload_mbps: Math.max(1, Number(newRuleUp.value) || 1),
    download_mbps: Math.max(1, Number(newRuleDown.value) || 1),
    enabled: true,
  })
  void saveMonitorSettings('Speed limit rule saved.')
}

function removeSpeedLimitRule(id: string) {
  settings.value.speed_limits = settings.value.speed_limits.filter((r) => r.id !== id)
  void saveMonitorSettings('Speed limit rule removed.')
}

function addAlarmRule() {
  settings.value.alarms.push({
    id: `alm-${Date.now()}`,
    metric: newAlarmMetric.value,
    threshold_pct: Math.min(99, Math.max(10, Number(newAlarmThreshold.value) || 85)),
    enabled: true,
  })
  void saveMonitorSettings('Performance alarm rule saved.')
}

function removeAlarmRule(id: string) {
  settings.value.alarms = settings.value.alarms.filter((a) => a.id !== id)
  void saveMonitorSettings('Performance alarm rule removed.')
}

watch(activeSection, (sec) => {
  monitorErr.value = null
  monitorMsg.value = null
  if (sec === 'tasks') void loadTasksAndServices()
  if (sec === 'sensors') void loadSensorsAndSettings()
  if (sec === 'performance' && (perfTab.value === 'disk' || perfTab.value === 'volume')) void loadStorageOverview()
})

watch(perfTab, (tab) => {
  if (tab === 'disk' || tab === 'volume') void loadStorageOverview()
})

onMounted(() => {
  void loadMonitorSettings()
  void loadStorageOverview()
  void loadTasksAndServices(true)
  if (activeSection.value === 'sensors') {
    void loadSensorsAndSettings()
  }
  unsubSensorSSE = onServerEvent('system.sensors', (payload) => {
    if (!payload || typeof payload !== 'object') return
    const next = payload as SensorsSnapshot
    const prevHist = sensorsSnap.value?.history ? { ...sensorsSnap.value.history } : {}
    const ts = Math.floor(Date.now() / 1000)
    for (const r of [...(next.temperatures || []), ...(next.fans || []), ...(next.power || [])]) {
      if (!r.has_numeric || r.standby) continue
      const arr = [...(prevHist[r.id] || []), { timestamp: ts, value: r.value }].slice(-180)
      prevHist[r.id] = arr
    }
    sensorsSnap.value = { ...next, history: prevHist }
  })
  bgPollTimer = window.setInterval(() => {
    if (activeSection.value === 'tasks') {
      void loadTasksAndServices(true)
    }
  }, 3000)
})

onBeforeUnmount(clearPollTimer)
onBeforeUnmount(() => {
  clearPollTimer()
  unsubSensorSSE?.()
  unsubSensorSSE = null
})
</script>

<template>
  <div class="flex h-full bg-slate-900 text-slate-100">
    <!-- Left Sidebar -->
    <aside class="w-48 shrink-0 border-r border-slate-800 bg-slate-950/60 p-2.5 space-y-1">
      <button
        v-for="item in [
          { id: 'performance', label: 'Performance', icon: Activity },
          { id: 'sensors', label: 'Sensors & Thermal', icon: Thermometer },
          { id: 'tasks', label: 'Task Manager', icon: ListChecks },
          { id: 'connections', label: `Connections (${sessions.length})`, icon: Users },
          { id: 'speed_limit', label: 'Speed Limit', icon: Gauge },
          { id: 'alarms', label: 'Performance Alarm', icon: Bell },
          { id: 'settings', label: 'Settings', icon: Settings },
        ] as const"
        :key="item.id"
        type="button"
        class="w-full flex items-center gap-2.5 rounded-lg px-3 py-2 text-xs text-left transition"
        :class="activeSection === item.id ? 'bg-indigo-600/20 text-indigo-300 font-medium' : 'text-slate-300 hover:bg-slate-800/60'"
        @click="activeSection = item.id"
      >
        <component :is="item.icon" class="h-3.5 w-3.5 shrink-0" />
        <span class="truncate">{{ item.label }}</span>
      </button>
    </aside>

    <!-- Main Content -->
    <div class="relative flex-1 min-w-0 flex flex-col overflow-hidden">
      <WindowLoaderOverlay
        :loading="
          (activeSection === 'performance' && (perfTab === 'disk' || perfTab === 'volume') && storageLoading && !storageOv) ||
          (activeSection === 'tasks' && procLoading && processes.length === 0 && servicesList.length === 0)
        "
        :label="activeSection === 'tasks' ? 'Loading processes and services...' : 'Loading storage telemetry...'"
      />
      <div class="flex-1 min-h-0 overflow-y-auto p-5 space-y-4">
      <InlineErrorAlert :message="monitorErr" />
      <div v-if="triggeredAlarms.length > 0" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
        Performance Alarm active: {{ triggeredAlarms.join(' · ') }}
      </div>

      <!-- 1. PERFORMANCE -->
      <template v-if="activeSection === 'performance'">
        <div class="flex flex-wrap gap-1.5 border-b border-slate-800 pb-3">
          <button
            v-for="t in perfTabsList"
            :key="t"
            type="button"
            class="rounded-lg px-3 py-1.5 text-xs font-medium uppercase"
            :class="perfTab === t ? 'bg-indigo-600 text-white' : 'bg-slate-800/70 text-slate-300 hover:bg-slate-700'"
            @click="perfTab = t"
          >
            {{ t }}
          </button>
        </div>

        <!-- Overview / CPU / Memory / Network -->
        <div v-if="perfTab === 'overview' || perfTab === 'cpu' || perfTab === 'memory' || perfTab === 'network'" class="grid gap-4" :class="perfTab === 'overview' ? 'md:grid-cols-2' : 'grid-cols-1'">
          <!-- CPU -->
          <div v-if="perfTab === 'overview' || perfTab === 'cpu'" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5 min-w-0">
            <div class="flex items-center justify-between text-xs">
              <span class="font-semibold text-slate-300 uppercase inline-flex items-center gap-1.5"><Cpu class="h-3.5 w-3.5 text-sky-400" /> CPU Utilization</span>
              <span class="font-mono text-sky-300 font-semibold">{{ (telemetry?.cpu_percent ?? 0).toFixed(1) }}%</span>
            </div>
            <div class="relative h-32 w-full rounded-lg bg-slate-900/80 border border-slate-800/80 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <line x1="0" y1="25" x2="100" y2="25" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                <line x1="0" y1="50" x2="100" y2="50" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                <line x1="0" y1="75" x2="100" y2="75" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                <polyline :points="cpuSeries.line" fill="none" stroke="#38bdf8" stroke-width="2" vector-effect="non-scaling-stroke" stroke-linejoin="round" />
              </svg>
              <span class="absolute left-2 top-1 text-[10px] font-mono text-slate-500">100%</span>
              <span class="absolute left-2 bottom-1 text-[10px] font-mono text-slate-500">0%</span>
            </div>
            <div class="text-[11px] font-mono text-slate-400">
              Load Average: {{ telemetry ? telemetry.load_avg.map((v) => v.toFixed(2)).join(' / ') : '-' }}
            </div>
          </div>

          <!-- Memory + Composition -->
          <div v-if="perfTab === 'overview' || perfTab === 'memory'" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5 min-w-0">
            <div class="flex items-center justify-between text-xs">
              <span class="font-semibold text-slate-300 uppercase">Memory &amp; Composition</span>
              <span class="font-mono text-amber-300 font-semibold">{{ (telemetry?.mem_percent ?? 0).toFixed(1) }}%</span>
            </div>
            <div class="relative h-32 w-full rounded-lg bg-slate-900/80 border border-slate-800/80 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <line x1="0" y1="25" x2="100" y2="25" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                <line x1="0" y1="50" x2="100" y2="50" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                <line x1="0" y1="75" x2="100" y2="75" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                <polyline :points="memSeries.line" fill="none" stroke="#f59e0b" stroke-width="2" vector-effect="non-scaling-stroke" stroke-linejoin="round" />
              </svg>
              <span class="absolute left-2 top-1 text-[10px] font-mono text-slate-500">100%</span>
              <span class="absolute left-2 bottom-1 text-[10px] font-mono text-slate-500">0%</span>
            </div>
            <div class="space-y-1.5">
              <div class="text-[11px] font-semibold text-slate-300">Memory Composition</div>
              <div class="h-2.5 w-full rounded-full bg-slate-800 overflow-hidden flex">
                <div class="bg-slate-500" :style="{ width: `${memComp.reservedPct}%` }" title="Reserved" />
                <div class="bg-amber-400" :style="{ width: `${memComp.usedPct}%` }" title="Used" />
                <div class="bg-sky-400" :style="{ width: `${memComp.cachedPct}%` }" title="Cached & Buffers" />
                <div class="bg-emerald-500/40" :style="{ width: `${memComp.freePct}%` }" title="Free" />
              </div>
              <div class="flex flex-wrap gap-3 text-[11px] font-mono text-slate-400">
                <span>Reserved: {{ memComp.reserved }} MiB</span>
                <span class="text-amber-300">Used: {{ memComp.used }} MiB</span>
                <span class="text-sky-300">Cached: {{ memComp.cached }} MiB</span>
                <span class="text-emerald-300">Free: {{ memComp.free }} MiB</span>
                <span>Swap: {{ telemetry?.swap_used_mib ?? 0 }} / {{ telemetry?.swap_total_mib ?? 0 }} MiB</span>
              </div>
            </div>
          </div>

          <!-- System Storage & Swap Breakdown -->
          <div v-if="(perfTab === 'overview' || perfTab === 'memory') && sysStorage" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3 md:col-span-2 min-w-0">
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span class="font-semibold text-slate-300 uppercase">System Storage (10 GiB md0) &amp; Encrypted Swap (2 GiB md1)</span>
              <span class="font-mono text-[11px] text-slate-400">md0: {{ sysStorage.md0_sync_status || 'active' }} &middot; md1: {{ sysStorage.md1_sync_status || 'active' }}</span>
            </div>
            <div class="grid gap-3 sm:grid-cols-2 text-xs">
              <div class="rounded-lg border border-slate-800/80 bg-slate-900/60 p-3 space-y-2">
                <div class="flex items-center justify-between">
                  <span class="text-slate-300 font-medium">System Mirror (md0)</span>
                  <span class="font-mono text-sky-300">{{ formatSysBytes(sysStorage.md0_used_bytes) }} / {{ formatSysBytes(sysStorage.md0_total_bytes) }}</span>
                </div>
                <div class="h-2 w-full rounded-full bg-slate-800 overflow-hidden">
                  <div class="h-full bg-sky-400" :style="{ width: `${sysPct(sysStorage.md0_used_bytes, sysStorage.md0_total_bytes).toFixed(1)}%` }" />
                </div>
              </div>
              <div class="rounded-lg border border-slate-800/80 bg-slate-900/60 p-3 space-y-2">
                <div class="flex items-center justify-between">
                  <span class="text-slate-300 font-medium">Encrypted Swap (md1)</span>
                  <span class="font-mono text-amber-300">{{ sysStorage.swap_active ? 'Active' : 'Inactive' }}</span>
                </div>
                <div class="h-2 w-full rounded-full bg-slate-800 overflow-hidden">
                  <div class="h-full bg-amber-400" :style="{ width: `${sysPct(sysStorage.swap_used_bytes, sysStorage.swap_total_bytes).toFixed(1)}%` }" />
                </div>
              </div>
            </div>
          </div>

          <!-- GPU Overview Summary (when GPUs present) -->
          <div v-if="perfTab === 'overview' && gpusList.length > 0" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5 md:col-span-2 min-w-0">
            <div class="flex items-center justify-between text-xs">
              <span class="font-semibold text-slate-300 uppercase">Graphics &amp; Compute GPUs ({{ gpusList.length }})</span>
              <button type="button" class="text-sky-400 hover:underline text-[11px]" @click="perfTab = 'gpu'">Details</button>
            </div>
            <div class="grid gap-3 sm:grid-cols-2">
              <div v-for="g in gpusList" :key="g.id" class="rounded-lg border border-slate-800/80 bg-slate-900/60 p-3 space-y-1.5 text-xs">
                <div class="flex items-center justify-between gap-2">
                  <span class="font-semibold text-slate-200 truncate">{{ g.name }}</span>
                  <span class="font-mono text-emerald-300 shrink-0">{{ g.util_percent.toFixed(1) }}%</span>
                </div>
                <div class="h-1.5 w-full rounded-full bg-slate-800 overflow-hidden">
                  <div class="h-full bg-emerald-400" :style="{ width: `${Math.min(100, g.util_percent)}%` }" />
                </div>
                <div class="flex flex-wrap gap-3 text-[11px] font-mono text-slate-400">
                  <span>{{ g.driver }}</span>
                  <span v-if="g.mem_total_mib > 0">VRAM: {{ g.mem_used_mib }}/{{ g.mem_total_mib }} MiB</span>
                  <span v-if="g.temp_celsius">{{ g.temp_celsius.toFixed(1) }}°C</span>
                  <span v-if="g.power_watts">{{ g.power_watts.toFixed(1) }}W</span>
                </div>
              </div>
            </div>
          </div>

          <!-- Network (Separate Receive / Transmit + Interface Selector) -->
          <div v-if="perfTab === 'overview' || perfTab === 'network'" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3 md:col-span-2 min-w-0">
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span class="font-semibold text-slate-300 uppercase">Network Throughput (LAN)</span>
              <div class="flex items-center gap-3">
                <select v-model="selectedNetIface" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1 text-xs font-mono">
                  <option value="__all__">All Physical Interfaces</option>
                  <option v-for="iface in netIfaces" :key="iface" :value="iface">{{ iface }}</option>
                </select>
                <label class="inline-flex items-center gap-1.5 text-[11px] text-slate-400 cursor-pointer">
                  <input v-model="showVirtualNetIfaces" type="checkbox" class="accent-indigo-500" />
                  <span>Show virtual interfaces</span>
                </label>
                <span class="font-mono text-[11px] text-emerald-300">Rx {{ formatRate(currentNetRx) }}</span>
                <span class="font-mono text-[11px] text-indigo-300">Tx {{ formatRate(currentNetTx) }}</span>
              </div>
            </div>
            <div class="grid gap-3 md:grid-cols-2">
              <div class="relative h-32 w-full rounded-lg bg-slate-900/80 border border-slate-800/80 overflow-hidden">
                <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                  <polyline :points="rxSeries.line" fill="none" stroke="#34d399" stroke-width="2" vector-effect="non-scaling-stroke" />
                </svg>
                <span class="absolute left-2 top-1 text-[10px] font-mono text-emerald-300">Receive · {{ formatRate(currentNetRx) }}</span>
              </div>
              <div class="relative h-32 w-full rounded-lg bg-slate-900/80 border border-slate-800/80 overflow-hidden">
                <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                  <polyline :points="txSeries.line" fill="none" stroke="#818cf8" stroke-width="2" vector-effect="non-scaling-stroke" />
                </svg>
                <span class="absolute left-2 top-1 text-[10px] font-mono text-indigo-300">Transmit · {{ formatRate(currentNetTx) }}</span>
              </div>
            </div>
          </div>
        </div>

        <!-- GPU (Multi-GPU: NVIDIA, Intel QuickSync, AMD, VirtIO) -->
        <div v-else-if="perfTab === 'gpu'" class="space-y-4">
          <div v-if="gpusList.length === 0" class="rounded-xl border border-slate-800 bg-slate-950/70 p-6 text-center text-xs text-slate-400">
            No active GPU devices detected. Enable a GPU driver pack in Control Panel → Drivers.
          </div>
          <template v-else-if="activeGPU">
            <div class="flex flex-wrap items-center gap-2">
              <button
                v-for="g in gpusList"
                :key="g.id"
                type="button"
                class="rounded-lg border px-3 py-1.5 text-xs font-medium transition"
                :class="activeGPU.id === g.id ? 'border-emerald-500/60 bg-emerald-500/15 text-emerald-200' : 'border-slate-700 bg-slate-900/70 text-slate-300 hover:bg-slate-800'"
                @click="selectedGPUId = g.id"
              >
                GPU {{ g.index }}: {{ g.name }} ({{ g.util_percent.toFixed(0) }}%)
              </button>
            </div>

            <div class="grid gap-4 md:grid-cols-2">
              <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5">
                <div class="flex items-center justify-between text-xs">
                  <span class="font-semibold text-slate-300 uppercase">GPU Utilization (3D / Compute)</span>
                  <span class="font-mono text-emerald-300 font-semibold">{{ activeGPU.util_percent.toFixed(1) }}%</span>
                </div>
                <div class="relative h-32 w-full rounded-lg bg-slate-900/80 border border-slate-800/80 overflow-hidden">
                  <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                    <line x1="0" y1="50" x2="100" y2="50" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                    <polyline :points="gpuUtilSeries.line" fill="none" stroke="#34d399" stroke-width="2" vector-effect="non-scaling-stroke" stroke-linejoin="round" />
                  </svg>
                  <span class="absolute left-2 top-1 text-[10px] font-mono text-slate-500">100%</span>
                  <span class="absolute left-2 bottom-1 text-[10px] font-mono text-slate-500">0%</span>
                </div>
                <div v-if="activeGPU.encoder_percent !== undefined || activeGPU.decoder_percent !== undefined" class="flex gap-4 text-[11px] font-mono text-slate-400">
                  <span v-if="activeGPU.encoder_percent !== undefined">Video Enc: {{ activeGPU.encoder_percent.toFixed(1) }}%</span>
                  <span v-if="activeGPU.decoder_percent !== undefined">Video Dec: {{ activeGPU.decoder_percent.toFixed(1) }}%</span>
                </div>
              </div>

              <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5">
                <div class="flex items-center justify-between text-xs">
                  <span class="font-semibold text-slate-300 uppercase">{{ activeGPU.shared_memory ? 'Shared GPU Memory' : 'Dedicated VRAM' }}</span>
                  <span class="font-mono text-sky-300 font-semibold">
                    {{ activeGPU.mem_total_mib > 0 ? `${activeGPU.mem_used_mib} / ${activeGPU.mem_total_mib} MiB (${activeGPU.mem_percent.toFixed(1)}%)` : 'Shared System RAM' }}
                  </span>
                </div>
                <div class="relative h-32 w-full rounded-lg bg-slate-900/80 border border-slate-800/80 overflow-hidden">
                  <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                    <line x1="0" y1="50" x2="100" y2="50" stroke="#1e293b" stroke-width="1" vector-effect="non-scaling-stroke" stroke-dasharray="3,3" />
                    <polyline :points="gpuMemSeries.line" fill="none" stroke="#38bdf8" stroke-width="2" vector-effect="non-scaling-stroke" stroke-linejoin="round" />
                  </svg>
                  <span class="absolute left-2 top-1 text-[10px] font-mono text-slate-500">100%</span>
                  <span class="absolute left-2 bottom-1 text-[10px] font-mono text-slate-500">0%</span>
                </div>
              </div>
            </div>

            <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 grid grid-cols-2 sm:grid-cols-4 gap-3 text-xs">
              <div><div class="text-slate-500">Driver</div><div class="font-mono text-slate-200">{{ activeGPU.driver }} {{ activeGPU.driver_version || '' }}</div></div>
              <div><div class="text-slate-500">PCI Slot</div><div class="font-mono text-slate-200">{{ activeGPU.pci_slot || '—' }}</div></div>
              <div><div class="text-slate-500">Device / Render</div><div class="font-mono text-slate-200">{{ activeGPU.device_node }} {{ activeGPU.render_node || '' }}</div></div>
              <div><div class="text-slate-500">Docker CDI</div><div class="font-mono text-sky-300">{{ activeGPU.cdi_device || '—' }}</div></div>
              <div><div class="text-slate-500">Temperature</div><div class="font-mono text-slate-200">{{ activeGPU.temp_celsius ? `${activeGPU.temp_celsius.toFixed(1)} °C` : '—' }}</div></div>
              <div><div class="text-slate-500">Power Draw</div><div class="font-mono text-slate-200">{{ activeGPU.power_watts ? `${activeGPU.power_watts.toFixed(1)} W` : '—' }}</div></div>
              <div><div class="text-slate-500">Clock</div><div class="font-mono text-slate-200">{{ activeGPU.clock_mhz ? `${activeGPU.clock_mhz}${activeGPU.max_clock_mhz ? ' / ' + activeGPU.max_clock_mhz : ''} MHz` : '—' }}</div></div>
              <div><div class="text-slate-500">Fan</div><div class="font-mono text-slate-200">{{ activeGPU.fan_percent ? `${activeGPU.fan_percent}%` : '—' }}</div></div>
            </div>
          </template>
        </div>

        <!-- DISK -->
        <div v-else-if="perfTab === 'disk'" class="space-y-4">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2 text-xs min-w-0">
              <select v-model="selectedDiskName" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono max-w-full">
                <option value="__all__">All Active Disks</option>
                <option v-for="d in monitoredDisks" :key="d.disk.name" :value="d.disk.name">
                  {{ driveLabel(d.disk) }} — {{ formatSysBytes(d.disk.size_bytes) }} ({{ d.disk.dev_path }}, {{ d.disk.media_type }})
                </option>
              </select>
              <span class="font-mono text-sky-300">Read: {{ formatRate(totalDiskSummary.read) }}</span>
              <span class="font-mono text-emerald-300">Write: {{ formatRate(totalDiskSummary.write) }}</span>
              <span class="font-mono text-sky-300">Read IOPS: {{ Math.round(totalDiskSummary.readIOPS) }}</span>
              <span class="font-mono text-emerald-300">Write IOPS: {{ Math.round(totalDiskSummary.writeIOPS) }}</span>
              <span class="font-mono text-amber-300">Peak Util: {{ totalDiskSummary.util.toFixed(1) }}%</span>
            </div>
            <ActionButton size="xs" class="shrink-0" @click="showDiskCustomModal = true">
              <SlidersHorizontal class="h-3.5 w-3.5" /> Custom View
            </ActionButton>
          </div>
          <div class="grid gap-3 md:grid-cols-2">
            <div class="relative h-32 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="diskReadSeries.line" fill="none" stroke="#38bdf8" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-sky-300">Read Speed</span>
            </div>
            <div class="relative h-32 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="diskWriteSeries.line" fill="none" stroke="#34d399" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-emerald-300">Write Speed</span>
            </div>
          </div>
          <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
            <table class="w-full text-left text-xs">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr>
                  <th class="px-3 py-2">Drive</th>
                  <th class="px-3 py-2">Size</th>
                  <th class="px-3 py-2">Serial</th>
                  <th class="px-3 py-2">Type</th>
                  <th class="px-3 py-2">Utilization</th>
                  <th class="px-3 py-2">Read Speed</th>
                  <th class="px-3 py-2">Write Speed</th>
                  <th class="px-3 py-2">Read IOPS</th>
                  <th class="px-3 py-2">Write IOPS</th>
                  <th class="px-3 py-2">Temp</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="item in visibleCustomDisks" :key="item.disk.name">
                  <td class="px-3 py-2 whitespace-nowrap">
                    <div class="font-semibold text-slate-100">{{ driveLabel(item.disk) }}</div>
                    <div class="font-mono text-[11px] text-slate-400">
                      {{ item.disk.dev_path }}<span v-if="item.disk.pool_name" class="ml-1.5 text-sky-400">&middot; {{ item.disk.pool_name }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2 font-mono whitespace-nowrap">{{ formatSysBytes(item.disk.size_bytes) }}</td>
                  <td class="px-3 py-2 font-mono text-slate-400 max-w-[160px] truncate" :title="item.disk.serial || ''">{{ item.disk.serial || '—' }}</td>
                  <td class="px-3 py-2 whitespace-nowrap">{{ item.disk.media_type }}</td>
                  <td class="px-3 py-2 font-mono">{{ item.utilPercent.toFixed(1) }}%</td>
                  <td class="px-3 py-2 font-mono text-sky-300 whitespace-nowrap">{{ formatRate(item.readBytesSec) }}</td>
                  <td class="px-3 py-2 font-mono text-emerald-300 whitespace-nowrap">{{ formatRate(item.writeBytesSec) }}</td>
                  <td class="px-3 py-2 font-mono text-sky-300 whitespace-nowrap">{{ Math.round(item.readIOPS) }}</td>
                  <td class="px-3 py-2 font-mono text-emerald-300 whitespace-nowrap">{{ Math.round(item.writeIOPS) }}</td>
                  <td class="px-3 py-2 font-mono whitespace-nowrap">{{ item.disk.temp_celsius && item.disk.temp_celsius > 0 ? `${item.disk.temp_celsius} °C` : 'N/A' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- VOLUME -->
        <div v-else-if="perfTab === 'volume'" class="space-y-4">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2 text-xs min-w-0">
              <select v-model="selectedVolumeId" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono max-w-full">
                <option value="__all__">All Volumes ({{ monitoredVolumes.length }})</option>
                <option v-for="m in monitoredVolumes" :key="m.vol.id" :value="m.vol.id">
                  {{ m.vol.name }} ({{ m.poolName }})
                </option>
              </select>
              <span class="font-mono text-sky-300">Read: {{ formatRate(totalVolumeSummary.read) }}</span>
              <span class="font-mono text-emerald-300">Write: {{ formatRate(totalVolumeSummary.write) }}</span>
              <span class="font-mono text-sky-300">Read IOPS: {{ Math.round(totalVolumeSummary.readIOPS) }}</span>
              <span class="font-mono text-emerald-300">Write IOPS: {{ Math.round(totalVolumeSummary.writeIOPS) }}</span>
              <span class="font-mono text-amber-300">Util: {{ totalVolumeSummary.util.toFixed(1) }}%</span>
            </div>
            <ActionButton size="xs" class="shrink-0" @click="showVolCustomModal = true">
              <SlidersHorizontal class="h-3.5 w-3.5" /> Custom View
            </ActionButton>
          </div>
          <div class="text-[11px] text-slate-400">Encrypted Btrfs volumes (LUKS2 + Btrfs dm-crypt devices)</div>
          <div class="grid gap-3 md:grid-cols-2">
            <div class="relative h-32 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="volReadSeries.line" fill="none" stroke="#38bdf8" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-sky-300">Volume Read · {{ formatRate(totalVolumeSummary.read) }} ({{ dmVolumeRates.length }} mapper dev)</span>
            </div>
            <div class="relative h-32 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="volWriteSeries.line" fill="none" stroke="#34d399" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-emerald-300">Volume Write · {{ formatRate(totalVolumeSummary.write) }}</span>
            </div>
          </div>

          <!-- SSD Cache Load -->
          <div v-if="(storageOv?.ssd_caches?.length || 0) > 0" class="rounded-xl border border-slate-800 bg-slate-950/70 p-3.5 space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span class="font-semibold text-slate-200 uppercase">SSD Cache Load</span>
              <div class="flex flex-wrap items-center gap-3 font-mono text-[11px]">
                <span class="text-sky-300">Cache Read: {{ formatRate(totalCacheRates.readBytesSec) }}</span>
                <span class="text-emerald-300">Cache Write: {{ formatRate(totalCacheRates.writeBytesSec) }}</span>
                <span class="text-amber-300">Peak Util: {{ totalCacheRates.utilPercent.toFixed(1) }}%</span>
              </div>
            </div>
            <div class="grid gap-3 md:grid-cols-2">
              <div class="relative h-24 rounded-lg border border-slate-800 bg-slate-900/70 overflow-hidden">
                <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                  <polyline :points="cacheReadSeries.line" fill="none" stroke="#38bdf8" stroke-width="2" vector-effect="non-scaling-stroke" />
                </svg>
                <span class="absolute left-2.5 top-1.5 text-[11px] font-mono text-sky-300">Cache Read · {{ formatRate(totalCacheRates.readBytesSec) }}</span>
              </div>
              <div class="relative h-24 rounded-lg border border-slate-800 bg-slate-900/70 overflow-hidden">
                <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                  <polyline :points="cacheWriteSeries.line" fill="none" stroke="#34d399" stroke-width="2" vector-effect="non-scaling-stroke" />
                </svg>
                <span class="absolute left-2.5 top-1.5 text-[11px] font-mono text-emerald-300">Cache Write · {{ formatRate(totalCacheRates.writeBytesSec) }}</span>
              </div>
            </div>
            <div class="space-y-1.5">
              <div
                v-for="cache in storageOv?.ssd_caches || []"
                :key="cache.id"
                class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800/80 bg-slate-900/50 px-3 py-2 text-xs"
              >
                <div class="flex flex-wrap items-center gap-2 min-w-0">
                  <span class="font-semibold text-slate-100">{{ volumeNameById(cache.volume_id) }}</span>
                  <span class="rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-mono text-sky-300 uppercase">
                    {{ cache.mode === 'readwrite' ? 'RW Cache' : 'RO Cache' }}
                  </span>
                  <span class="rounded px-1.5 py-0.5 text-[10px]" :class="cache.status === 'Healthy' || cache.status === 'Saving cached data' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-amber-500/15 text-amber-300'">
                    {{ cache.status }}
                  </span>
                  <span class="font-mono text-[11px] text-slate-400">
                    Drives: {{ (cache.disks || []).map(driveLabelForDev).join(', ') }}
                  </span>
                </div>
                <div class="flex flex-wrap items-center gap-3 font-mono text-[11px] text-slate-300">
                  <span>Hit: <strong class="text-sky-300">{{ (cache.hit_rate ?? 0).toFixed(1) }}%</strong></span>
                  <span v-if="cache.total_blocks">
                    Used: {{ (((cache.used_blocks || 0) * 100) / cache.total_blocks).toFixed(1) }}%
                  </span>
                  <span v-if="cache.dirty_blocks">Dirty: <strong class="text-amber-300">{{ cache.dirty_blocks }} blk</strong></span>
                  <span class="text-sky-300">R: {{ formatRate(cacheRateMap.get(cache.volume_id)?.readBytesSec || 0) }}</span>
                  <span class="text-emerald-300">W: {{ formatRate(cacheRateMap.get(cache.volume_id)?.writeBytesSec || 0) }}</span>
                  <span class="text-amber-300">Util: {{ (cacheRateMap.get(cache.volume_id)?.utilPercent || 0).toFixed(1) }}%</span>
                </div>
              </div>
            </div>
          </div>

          <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
            <table class="w-full text-left text-xs">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr>
                  <th class="px-3 py-2">Volume</th>
                  <th class="px-3 py-2">Pool</th>
                  <th class="px-3 py-2">Status</th>
                  <th class="px-3 py-2">Utilization</th>
                  <th class="px-3 py-2">Read Speed</th>
                  <th class="px-3 py-2">Write Speed</th>
                  <th class="px-3 py-2">Read IOPS</th>
                  <th class="px-3 py-2">Write IOPS</th>
                  <th class="px-3 py-2">Used</th>
                  <th class="px-3 py-2">Free</th>
                  <th class="px-3 py-2">SSD Cache</th>
                  <th class="px-3 py-2">Mount Path</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="item in monitoredVolumes" :key="item.vol.id">
                  <td class="px-3 py-2 font-semibold whitespace-nowrap">{{ item.vol.name }}</td>
                  <td class="px-3 py-2 text-slate-300 whitespace-nowrap">{{ item.poolName }}</td>
                  <td class="px-3 py-2 whitespace-nowrap">{{ item.vol.mounted ? item.vol.pool_health_status || 'healthy' : 'locked' }}</td>
                  <td class="px-3 py-2 font-mono whitespace-nowrap">{{ item.utilPercent.toFixed(1) }}%</td>
                  <td class="px-3 py-2 font-mono text-sky-300 whitespace-nowrap">{{ formatRate(item.readBytesSec) }}</td>
                  <td class="px-3 py-2 font-mono text-emerald-300 whitespace-nowrap">{{ formatRate(item.writeBytesSec) }}</td>
                  <td class="px-3 py-2 font-mono text-sky-300 whitespace-nowrap">{{ Math.round(item.readIOPS) }}</td>
                  <td class="px-3 py-2 font-mono text-emerald-300 whitespace-nowrap">{{ Math.round(item.writeIOPS) }}</td>
                  <td class="px-3 py-2 font-mono whitespace-nowrap">{{ formatSysBytes(item.vol.used_bytes) }}</td>
                  <td class="px-3 py-2 font-mono whitespace-nowrap">{{ formatSysBytes(item.vol.free_bytes) }}</td>
                  <td class="px-3 py-2 font-mono text-[11px] whitespace-nowrap">
                    <template v-if="cacheForVolume(item.vol.id)">
                      <span class="text-sky-300">{{ cacheForVolume(item.vol.id)?.mode === 'readwrite' ? 'RW' : 'RO' }}</span>
                      &middot; Hit {{ (cacheForVolume(item.vol.id)?.hit_rate ?? 0).toFixed(1) }}%
                      &middot; <span class="text-sky-300">R {{ formatRate(cacheRateMap.get(item.vol.id)?.readBytesSec || 0) }}</span>
                      / <span class="text-emerald-300">W {{ formatRate(cacheRateMap.get(item.vol.id)?.writeBytesSec || 0) }}</span>
                      &middot; <span class="text-amber-300">{{ (cacheRateMap.get(item.vol.id)?.utilPercent || 0).toFixed(1) }}%</span>
                    </template>
                    <span v-else class="text-slate-500">—</span>
                  </td>
                  <td class="px-3 py-2 font-mono text-slate-400">{{ item.vol.mount_path }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- NFS -->
        <div v-else-if="perfTab === 'nfs'" class="space-y-4">
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <Activity class="h-4 w-4 text-sky-400" />
                <span class="font-semibold text-slate-200">NFS Server Load</span>
                <span
                  class="px-2 py-0.5 rounded-full text-[10px] font-semibold"
                  :class="nfsStats?.running ? 'bg-emerald-500/15 text-emerald-300' : 'bg-amber-500/15 text-amber-300'"
                >
                  {{ nfsStats?.running ? 'Running' : nfsStats?.available ? 'Stopped' : 'Unavailable' }}
                </span>
              </div>
              <span class="text-[11px] text-slate-400">Aggregate kernel NFS server statistics (/proc/net/rpc/nfsd)</span>
            </div>
            <div v-if="!nfsStats || !nfsStats.available || !nfsStats.running" class="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-300">
              NFS service is disabled or not running. Enable NFS in Control Panel &rarr; File Services &rarr; NFS to monitor server load.
            </div>
            <div class="flex flex-wrap gap-x-5 gap-y-1.5 font-mono text-xs">
              <span>RPC/s: <strong class="text-sky-300">{{ formatCount(nfsStats?.rpc_calls_sec) }}</strong></span>
              <span class="text-sky-300">Read: {{ formatRate(nfsStats?.read_bytes_sec || 0) }}</span>
              <span class="text-emerald-300">Write: {{ formatRate(nfsStats?.write_bytes_sec || 0) }}</span>
              <span class="text-sky-300">Read IOPS: {{ formatCount(nfsStats?.read_ops_sec) }}</span>
              <span class="text-emerald-300">Write IOPS: {{ formatCount(nfsStats?.write_ops_sec) }}</span>
              <span class="text-amber-300">Threads (busy / total): {{ nfsStats?.threads_busy ?? 0 }} / {{ nfsStats?.threads_total ?? 0 }}</span>
            </div>
          </div>

          <div class="grid gap-3 md:grid-cols-3">
            <div class="relative h-28 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="nfsReadSeries.line" fill="none" stroke="#38bdf8" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-sky-300">Read Speed</span>
              <span class="absolute right-3 top-2 text-xs font-mono text-slate-300">{{ formatRate(nfsStats?.read_bytes_sec || 0) }}</span>
            </div>
            <div class="relative h-28 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="nfsWriteSeries.line" fill="none" stroke="#34d399" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-emerald-300">Write Speed</span>
              <span class="absolute right-3 top-2 text-xs font-mono text-slate-300">{{ formatRate(nfsStats?.write_bytes_sec || 0) }}</span>
            </div>
            <div class="relative h-28 rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
              <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-full w-full block">
                <polyline :points="nfsRpcSeries.line" fill="none" stroke="#818cf8" stroke-width="2" vector-effect="non-scaling-stroke" />
              </svg>
              <span class="absolute left-3 top-2 text-xs font-mono text-indigo-300">RPC Calls / s</span>
              <span class="absolute right-3 top-2 text-xs font-mono text-slate-300">{{ formatCount(nfsStats?.rpc_calls_sec) }}</span>
            </div>
          </div>

          <div class="grid gap-4 lg:grid-cols-2">
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
              <div class="px-4 py-2.5 border-b border-slate-800 flex items-center justify-between">
                <span class="font-semibold text-slate-200">NFS Operations</span>
                <span class="text-[11px] text-slate-400">{{ nfsStats?.operations?.length || 0 }} active</span>
              </div>
              <div v-if="nfsStats?.operations?.length" class="overflow-x-auto">
                <table class="w-full text-left text-xs">
                  <thead class="bg-slate-900 text-slate-400 uppercase">
                    <tr>
                      <th class="px-3 py-2">Operation</th>
                      <th class="px-3 py-2">Calls / s</th>
                      <th class="px-3 py-2 w-32">Share</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y divide-slate-800/70">
                    <tr v-for="op in nfsStats.operations" :key="op.name">
                      <td class="px-3 py-2 font-mono text-slate-200">{{ op.name }}</td>
                      <td class="px-3 py-2 font-mono text-sky-300">{{ formatCount(op.calls_sec) }}</td>
                      <td class="px-3 py-2">
                        <div class="flex items-center gap-2">
                          <div class="h-1.5 flex-1 rounded-full overflow-hidden bg-slate-800">
                            <div class="h-full bg-indigo-400" :style="{ width: `${Math.min(100, Math.max(0, op.percent))}%` }" />
                          </div>
                          <span class="font-mono text-[10px] text-slate-400 w-12 text-right">{{ op.percent.toFixed(1) }}%</span>
                        </div>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <div v-else class="px-4 py-8 text-center text-xs text-slate-400">
                No NFS operations recorded in the current interval.
              </div>
            </div>

            <div class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
              <div class="px-4 py-2.5 border-b border-slate-800 flex items-center justify-between">
                <span class="font-semibold text-slate-200">NFS Exports</span>
                <span class="text-[11px] text-slate-400">{{ nfsStats?.exports?.length || 0 }} configured</span>
              </div>
              <div v-if="nfsStats?.exports?.length" class="overflow-x-auto">
                <table class="w-full text-left text-xs">
                  <thead class="bg-slate-900 text-slate-400 uppercase">
                    <tr>
                      <th class="px-3 py-2">Mount Path</th>
                      <th class="px-3 py-2">Clients / Options</th>
                      <th class="px-3 py-2">State</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y divide-slate-800/70">
                    <tr v-for="exp in nfsStats.exports" :key="exp.path + exp.clients">
                      <td class="px-3 py-2 font-mono text-sky-300 whitespace-nowrap">{{ exp.path }}</td>
                      <td class="px-3 py-2 font-mono text-[11px] text-slate-300 break-all">{{ exp.clients || '—' }}</td>
                      <td class="px-3 py-2 whitespace-nowrap">
                        <span
                          class="px-2 py-0.5 rounded-full text-[10px] font-semibold"
                          :class="exp.enabled ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-700/60 text-slate-300'"
                        >
                          {{ exp.enabled ? 'Enabled' : 'No clients' }}
                        </span>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <div v-else class="px-4 py-8 text-center text-xs text-slate-400">
                No NFS exports configured.
              </div>
            </div>
          </div>
        </div>

        <!-- LUN -->
        <div v-else-if="perfTab === 'lun'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-8 text-center space-y-2">
          <HardDrive class="h-7 w-7 mx-auto text-slate-500" />
          <div class="text-sm font-semibold text-slate-200">No Connected LUNs</div>
          <p class="text-xs text-slate-400">No iSCSI/Fibre Channel LUN targets are connected. Provision SAN targets in SAN Manager when available.</p>
        </div>

        <!-- WIFI -->
        <div v-else class="rounded-xl border border-slate-800 bg-slate-950/60 p-8 text-center space-y-2">
          <Activity class="h-7 w-7 mx-auto text-slate-500" />
          <div class="text-sm font-semibold text-slate-200">No Wi-Fi Adapter Detected</div>
          <p class="text-xs text-slate-400">Wired Ethernet NICs appear under Network.</p>
        </div>
      </template>

      <!-- 1B. SENSORS & THERMAL -->
      <template v-else-if="activeSection === 'sensors'">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 class="text-sm font-semibold">Hardware Sensors &amp; Thermal Telemetry</h2>
            <p class="text-[11px] text-slate-400">Live hwmon, GPU, non-waking drive temperatures, power meters, and IPMI/BMC sensors.</p>
          </div>
          <div class="flex items-center gap-2">
            <ActionButton size="xs" @click="emit('open-app', 'control-panel', 'hardware-power')">
              <SlidersHorizontal class="h-3.5 w-3.5" />
              <span>Cooling &amp; Fan Control</span>
            </ActionButton>
            <ActionButton size="xs" :loading="sensorsLoading" @click="loadSensorsAndSettings(true)">
              <RefreshCw class="h-3.5 w-3.5" />
              <span>Refresh</span>
            </ActionButton>
          </div>
        </div>

        <!-- Summary Cards -->
        <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-5 text-xs">
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
            <div class="text-slate-400">Overall Status</div>
            <div
              class="mt-1 text-base font-semibold uppercase"
              :class="sensorsSnap?.overall_status === 'critical' ? 'text-rose-400' : sensorsSnap?.overall_status === 'warning' ? 'text-amber-400' : 'text-emerald-400'"
            >
              {{ sensorsSnap?.overall_status || 'normal' }}
            </div>
          </div>
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
            <div class="text-slate-400">CPU Temp</div>
            <div class="mt-1 text-base font-semibold font-mono tabular-nums">
              {{ sensorsSnap?.summary.cpu_temp_c !== undefined ? `${sensorsSnap.summary.cpu_temp_c.toFixed(1)} °C` : '—' }}
            </div>
          </div>
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
            <div class="text-slate-400">Max Drive Temp</div>
            <div class="mt-1 text-base font-semibold font-mono tabular-nums">
              {{ sensorsSnap?.summary.max_drive_temp_c !== undefined ? `${sensorsSnap.summary.max_drive_temp_c.toFixed(1)} °C` : '—' }}
            </div>
          </div>
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
            <div class="text-slate-400">Power / Inlet</div>
            <div class="mt-1 text-base font-semibold font-mono tabular-nums">
              <template v-if="sensorsSnap?.summary.total_power_w !== undefined">{{ sensorsSnap.summary.total_power_w.toFixed(1) }} W</template>
              <template v-else-if="sensorsSnap?.summary.inlet_temp_c !== undefined">{{ sensorsSnap.summary.inlet_temp_c.toFixed(1) }} °C</template>
              <template v-else>No data</template>
            </div>
            <div v-if="sensorsSnap?.summary.power_source" class="mt-0.5 text-[10px] text-slate-400 truncate">
              {{ sensorsSnap.summary.power_source }}
            </div>
          </div>
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
            <div class="text-slate-400">Cooling Mode</div>
            <div class="mt-1 text-sm font-semibold truncate">{{ sensorsSnap?.summary.fan_mode || 'Hardware Auto' }}</div>
          </div>
        </div>

        <!-- Selected Sensor History Chart -->
        <div v-if="selectedSensorReading" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2 text-xs">
          <div class="flex items-center justify-between gap-2">
            <div>
              <span class="font-semibold">{{ selectedSensorReading.name }}</span>
              <span class="ml-2 font-mono text-[11px] text-slate-400">{{ selectedSensorReading.id }}</span>
            </div>
            <div class="font-mono text-sm font-semibold text-sky-400">
              {{ selectedSensorReading.standby ? 'Standby' : `${selectedSensorReading.value} ${selectedSensorReading.unit}` }}
            </div>
          </div>
          <svg viewBox="0 0 100 100" preserveAspectRatio="none" class="h-28 w-full rounded-lg border border-slate-800 bg-slate-900/70 block">
            <line v-for="y in [25, 50, 75]" :key="y" x1="0" :y1="y" x2="100" :y2="y" stroke="rgba(148,163,184,0.2)" stroke-width="0.6" vector-effect="non-scaling-stroke" />
            <polygon :points="selectedSensorSeries.area" fill="rgba(56,189,248,0.18)" />
            <polyline :points="selectedSensorSeries.line" fill="none" stroke="#38bdf8" stroke-width="1.6" vector-effect="non-scaling-stroke" />
          </svg>
        </div>

        <!-- Temperature Sensors Table -->
        <div class="rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden text-xs">
          <div class="px-4 py-2.5 border-b border-slate-800 font-semibold">Temperatures &amp; Drives</div>
          <table class="w-full text-left">
            <thead class="bg-slate-900/80 text-[11px] text-slate-400">
              <tr>
                <th class="px-3 py-2">Pin</th>
                <th class="px-3 py-2">Sensor</th>
                <th class="px-3 py-2">Source</th>
                <th class="px-3 py-2">Value</th>
                <th class="px-3 py-2">Thresholds (W / C)</th>
                <th class="px-3 py-2">Status</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/80">
              <tr
                v-for="sr in sensorsSnap?.temperatures || []"
                :key="sr.id"
                class="hover:bg-slate-900/60 cursor-pointer"
                :class="selectedSensorId === sr.id ? 'bg-indigo-500/10' : ''"
                @click="selectedSensorId = sr.id"
              >
                <td class="px-3 py-2">
                  <button type="button" title="Pin to Desktop Widget" class="cursor-pointer" @click.stop="toggleSensorPin(sr)">
                    <Star class="h-3.5 w-3.5" :class="sr.pinned_to_widget ? 'text-amber-400 fill-amber-400' : 'text-slate-600 hover:text-slate-300'" />
                  </button>
                </td>
                <td class="px-3 py-2 font-medium">{{ sr.name }}</td>
                <td class="px-3 py-2 font-mono text-[11px] text-slate-400">{{ sr.source }} / {{ sr.category }}</td>
                <td class="px-3 py-2 font-mono tabular-nums font-semibold">
                  {{ sr.standby ? 'Standby' : `${sr.value.toFixed(1)} °C` }}
                </td>
                <td class="px-3 py-2 font-mono text-[11px] text-slate-400">
                  {{ sr.warning_threshold !== undefined ? `${sr.warning_threshold}° / ${sr.critical_threshold}°` : '—' }}
                </td>
                <td class="px-3 py-2">
                  <span
                    class="rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase"
                    :class="sr.status === 'critical' ? 'bg-rose-500/20 text-rose-300' : sr.status === 'warning' ? 'bg-amber-500/20 text-amber-300' : sr.status === 'standby' ? 'bg-slate-700 text-slate-300' : 'bg-emerald-500/15 text-emerald-300'"
                  >{{ sr.status }}</span>
                </td>
                <td class="px-3 py-2 text-right">
                  <button type="button" class="text-sky-400 hover:underline text-[11px]" @click.stop="openSensorThresholdModal(sr)">Thresholds</button>
                </td>
              </tr>
              <tr v-if="(sensorsSnap?.temperatures.length ?? 0) === 0">
                <td colspan="7" class="px-3 py-4 text-center text-slate-500">No temperature sensors detected.</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- Fans & Power Tables -->
        <div class="grid gap-4 lg:grid-cols-2 text-xs">
          <div class="rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
            <div class="px-4 py-2.5 border-b border-slate-800 font-semibold">Cooling Fans</div>
            <table class="w-full text-left">
              <thead class="bg-slate-900/80 text-[11px] text-slate-400">
                <tr>
                  <th class="px-3 py-2">Pin</th>
                  <th class="px-3 py-2">Fan</th>
                  <th class="px-3 py-2">Speed</th>
                  <th class="px-3 py-2">PWM</th>
                  <th class="px-3 py-2 text-right">Limit</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/80">
                <tr v-for="f in sensorsSnap?.fans || []" :key="f.id" class="hover:bg-slate-900/60 cursor-pointer" @click="selectedSensorId = f.id">
                  <td class="px-3 py-2"><button type="button" @click.stop="toggleSensorPin(f)"><Star class="h-3.5 w-3.5" :class="f.pinned_to_widget ? 'text-amber-400 fill-amber-400' : 'text-slate-600'" /></button></td>
                  <td class="px-3 py-2 font-medium">{{ f.name }}</td>
                  <td class="px-3 py-2 font-mono tabular-nums">{{ f.has_numeric ? `${f.value} ${f.unit}` : f.text_state || '—' }}</td>
                  <td class="px-3 py-2 font-mono text-slate-400">{{ f.pwm_percent !== undefined ? `${f.pwm_percent}%` : '—' }}</td>
                  <td class="px-3 py-2 text-right"><button type="button" class="text-sky-400 hover:underline text-[11px]" @click.stop="openSensorThresholdModal(f)">Min RPM</button></td>
                </tr>
                <tr v-if="(sensorsSnap?.fans.length ?? 0) === 0"><td colspan="5" class="px-3 py-4 text-center text-slate-500">No fan RPM sensors exposed.</td></tr>
              </tbody>
            </table>
          </div>

          <div class="rounded-xl border border-slate-800 bg-slate-950/70 overflow-hidden">
            <div class="px-4 py-2.5 border-b border-slate-800 font-semibold">Power, Voltages &amp; PSUs</div>
            <table class="w-full text-left">
              <thead class="bg-slate-900/80 text-[11px] text-slate-400">
                <tr>
                  <th class="px-3 py-2">Pin</th>
                  <th class="px-3 py-2">Sensor</th>
                  <th class="px-3 py-2">Source</th>
                  <th class="px-3 py-2 text-right">Reading</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/80">
                <tr v-for="p in [...(sensorsSnap?.power || []), ...(sensorsSnap?.voltages || []), ...(sensorsSnap?.psus || [])]" :key="p.id" class="hover:bg-slate-900/60 cursor-pointer" @click="selectedSensorId = p.id">
                  <td class="px-3 py-2"><button type="button" @click.stop="toggleSensorPin(p)"><Star class="h-3.5 w-3.5" :class="p.pinned_to_widget ? 'text-amber-400 fill-amber-400' : 'text-slate-600'" /></button></td>
                  <td class="px-3 py-2 font-medium">{{ p.name }}</td>
                  <td class="px-3 py-2 font-mono text-[11px] text-slate-400">{{ p.source }}</td>
                  <td class="px-3 py-2 text-right font-mono tabular-nums">{{ p.has_numeric ? `${p.value} ${p.unit}` : p.text_state || p.status }}</td>
                </tr>
                <tr v-if="(sensorsSnap?.power.length ?? 0) + (sensorsSnap?.voltages.length ?? 0) + (sensorsSnap?.psus.length ?? 0) === 0">
                  <td colspan="4" class="px-3 py-4 text-center text-slate-500">No power/voltage sensors reported.</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- Global Category Thresholds & Cooldown -->
        <div v-if="sensorAlarmCfg" class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3 text-xs">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div class="font-semibold">Thermal &amp; Fan Alarm Thresholds</div>
              <div class="text-[11px] text-slate-400">Notifications route through Control Panel &rarr; Notification (UI, Email, Webhook).</div>
            </div>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="sensorAlarmCfg.enabled" type="checkbox" />
              <span>Enable Thermal &amp; Fan Alarms</span>
            </label>
          </div>
          <div class="grid gap-3 sm:grid-cols-5">
            <div v-for="(th, cat) in sensorAlarmCfg.categories" :key="cat" class="rounded-lg border border-slate-800 p-2.5 space-y-1.5">
              <div class="font-semibold uppercase text-[11px] text-slate-300">{{ cat }}</div>
              <label class="flex items-center justify-between gap-1 text-[11px]">
                <span class="text-amber-300">Warn °C</span>
                <input v-model.number="th.warning_c" type="number" class="w-16 rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-right" />
              </label>
              <label class="flex items-center justify-between gap-1 text-[11px]">
                <span class="text-rose-300">Crit °C</span>
                <input v-model.number="th.critical_c" type="number" class="w-16 rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-right" />
              </label>
            </div>
          </div>
          <div class="grid gap-3 sm:grid-cols-3">
            <label class="space-y-1"><span class="block text-slate-400">Default Fan Min RPM (0 = off)</span><input v-model.number="sensorAlarmCfg.default_fan_min_rpm" type="number" min="0" max="5000" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
            <label class="space-y-1"><span class="block text-slate-400">Recovery Hysteresis (°C)</span><input v-model.number="sensorAlarmCfg.hysteresis_c" type="number" step="0.5" min="0.5" max="15" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
            <label class="space-y-1"><span class="block text-slate-400">Alert Cooldown (sec)</span><input v-model.number="sensorAlarmCfg.cooldown_sec" type="number" min="30" max="86400" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
          </div>
          <div class="flex justify-end gap-2">
            <ActionButton size="xs" @click="loadSensorsAndSettings(false)">Reset</ActionButton>
            <ActionButton size="xs" variant="primary" :loading="savingSensorAlarms" @click="saveSensorAlarmSettings()">Save Alarm Settings</ActionButton>
          </div>
        </div>
      </template>

      <!-- 2. TASK MANAGER -->
      <template v-else-if="activeSection === 'tasks'">
        <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-3">
          <div class="flex gap-2">
            <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-medium" :class="taskTab === 'processes' ? 'bg-indigo-600 text-white' : 'bg-slate-800/70 text-slate-300'" @click="taskTab = 'processes'">Processes ({{ filteredProcesses.length }})</button>
            <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-medium" :class="taskTab === 'services' ? 'bg-indigo-600 text-white' : 'bg-slate-800/70 text-slate-300'" @click="taskTab = 'services'">Services ({{ filteredServices.length }})</button>
          </div>
          <ActionButton size="xs" :loading="procLoading" @click="loadTasksAndServices()">
            <RefreshCw class="h-3.5 w-3.5" /> Refresh
          </ActionButton>
        </div>

        <div v-if="taskTab === 'processes'" class="space-y-3">
          <div class="flex flex-wrap items-center gap-2">
            <input v-model="procSearch" type="text" placeholder="Search process or PID..." class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs" />
            <select v-model="procSortBy" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs">
              <option value="rss">Sort by Memory</option>
              <option value="cpu">Sort by CPU Time</option>
              <option value="pid">Sort by PID</option>
              <option value="name">Sort by Name</option>
            </select>
            <button
              type="button"
              class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800 cursor-pointer"
              @click="procGrouped = !procGrouped"
            >
              {{ procGrouped ? 'View: Grouped' : 'View: Flat' }}
            </button>
          </div>
          <div v-if="procGrouped" class="space-y-2.5">
            <div v-for="grp in groupedProcesses" :key="grp.key" class="overflow-hidden rounded-xl border border-slate-800 bg-slate-950/60">
              <button
                type="button"
                class="flex w-full items-center justify-between bg-slate-900/90 px-3 py-2 text-left text-xs font-semibold text-slate-200 hover:bg-slate-900 cursor-pointer"
                @click="collapsedProcGroups[grp.key] = !collapsedProcGroups[grp.key]"
              >
                <span>{{ collapsedProcGroups[grp.key] ? '▸' : '▾' }} {{ grp.title }} ({{ grp.items.length }})</span>
                <span class="font-mono text-[11px] font-normal text-slate-400">
                  CPU {{ grp.totalCpuSec.toFixed(1) }}s · RAM {{ formatSysBytes(grp.totalRss) }}
                </span>
              </button>
              <div v-if="!collapsedProcGroups[grp.key]" class="overflow-x-auto">
                <table class="w-full text-left text-xs">
                  <thead class="bg-slate-900/50 text-slate-400 uppercase">
                    <tr>
                      <th class="px-3 py-2">PID</th>
                      <th class="px-3 py-2">Process / Label</th>
                      <th class="px-3 py-2">User</th>
                      <th class="px-3 py-2">CPU Time</th>
                      <th class="px-3 py-2">Memory</th>
                      <th class="px-3 py-2">Status</th>
                      <th class="px-3 py-2 text-right">Action</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y divide-slate-800/70">
                    <tr v-for="p in grp.items" :key="p.pid">
                      <td class="px-3 py-2 font-mono text-slate-400">{{ p.pid }}</td>
                      <td class="px-3 py-2 font-medium" :title="p.command">
                        <span>{{ p.name }}</span>
                        <span v-if="p.group_label && p.group === 'vm'" class="ml-1.5 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300">{{ p.group_label }}</span>
                      </td>
                      <td class="px-3 py-2 font-mono text-slate-400">{{ p.user }}</td>
                      <td class="px-3 py-2 font-mono">{{ p.cpu_time_sec.toFixed(1) }}s</td>
                      <td class="px-3 py-2 font-mono">{{ formatSysBytes(p.rss_bytes) }}</td>
                      <td class="px-3 py-2 font-mono">{{ p.status }}</td>
                      <td class="px-3 py-2 text-right">
                        <ActionButton size="xs" variant="danger" :disabled="p.protected" :title="p.protected ? 'Protected system process' : 'Terminate process'" @click="confirmEndPID = p">
                          End Task
                        </ActionButton>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
          </div>
          <div v-else class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
            <table class="w-full text-left text-xs">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr>
                  <th class="px-3 py-2">PID</th>
                  <th class="px-3 py-2">Process</th>
                  <th class="px-3 py-2">User</th>
                  <th class="px-3 py-2">CPU Time</th>
                  <th class="px-3 py-2">Memory</th>
                  <th class="px-3 py-2">Status</th>
                  <th class="px-3 py-2 text-right">Action</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="p in filteredProcesses" :key="p.pid">
                  <td class="px-3 py-2 font-mono text-slate-400">{{ p.pid }}</td>
                  <td class="px-3 py-2 font-medium" :title="p.command">{{ p.name }}</td>
                  <td class="px-3 py-2 font-mono text-slate-400">{{ p.user }}</td>
                  <td class="px-3 py-2 font-mono">{{ p.cpu_time_sec.toFixed(1) }}s</td>
                  <td class="px-3 py-2 font-mono">{{ formatSysBytes(p.rss_bytes) }}</td>
                  <td class="px-3 py-2 font-mono">{{ p.status }}</td>
                  <td class="px-3 py-2 text-right">
                    <ActionButton size="xs" variant="danger" :disabled="p.protected" :title="p.protected ? 'Protected system process' : 'Terminate process'" @click="confirmEndPID = p">
                      End Task
                    </ActionButton>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div v-else class="space-y-3">
          <div class="flex flex-wrap gap-2">
            <input v-model="svcSearch" type="text" placeholder="Filter service..." class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs" />
            <select v-model="svcSortBy" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs">
              <option value="rss">Sort by Memory</option>
              <option value="name">Sort by Name</option>
            </select>
          </div>
          <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
            <table class="w-full text-left text-xs">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr>
                  <th class="px-3 py-2">Service</th>
                  <th class="px-3 py-2">State</th>
                  <th class="px-3 py-2">PID</th>
                  <th class="px-3 py-2">Memory</th>
                  <th class="px-3 py-2 text-right">Control</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="svc in filteredServices" :key="svc.id">
                  <td class="px-3 py-2 font-medium">{{ svc.name }} <span class="font-mono text-slate-500">({{ svc.id }})</span></td>
                  <td class="px-3 py-2 font-mono" :class="svc.state === 'running' ? 'text-emerald-300' : 'text-amber-300'">{{ svc.state }}</td>
                  <td class="px-3 py-2 font-mono text-slate-400">{{ svc.pid || '-' }}</td>
                  <td class="px-3 py-2 font-mono">{{ formatSysBytes(svc.rss_bytes) }}</td>
                  <td class="px-3 py-2 text-right space-x-1.5">
                    <ActionButton size="xs" :loading="actingSvcId === svc.id" @click="runServiceAction(svc, svc.state === 'running' ? 'restart' : 'start')">
                      {{ svc.state === 'running' ? 'Restart' : 'Start' }}
                    </ActionButton>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </template>

      <!-- 3. CONNECTIONS -->
      <template v-else-if="activeSection === 'connections'">
        <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-3">
          <div class="flex gap-2">
            <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-medium" :class="connTab === 'connected' ? 'bg-indigo-600 text-white' : 'bg-slate-800/70 text-slate-300'" @click="connTab = 'connected'">Connected Users</button>
            <button type="button" class="rounded-lg px-3 py-1.5 text-xs font-medium" :class="connTab === 'advanced' ? 'bg-indigo-600 text-white' : 'bg-slate-800/70 text-slate-300'" @click="connTab = 'advanced'">Advanced Mode</button>
          </div>
        </div>

        <div v-if="connTab === 'advanced'" class="flex flex-wrap gap-2">
          <input v-model="connSearch" type="text" placeholder="Search user or IP..." class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs" />
          <input v-model="connIPFilter" type="text" placeholder="Filter IP address..." class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs" />
          <select v-model="connProtoFilter" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs">
            <option value="ALL">All Protocols</option>
            <option value="HTTPS">HTTPS</option>
            <option value="SMB">SMB</option>
            <option value="NFS">NFS</option>
          </select>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
          <table class="w-full text-left text-xs">
            <thead class="bg-slate-900 text-slate-400 uppercase">
              <tr>
                <th class="px-4 py-2.5">Username</th>
                <th class="px-4 py-2.5">IP Address</th>
                <th class="px-4 py-2.5">Connection Type</th>
                <th class="px-4 py-2.5">Connected At</th>
                <th class="px-4 py-2.5 text-right">Action</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/80">
              <tr v-for="s in filteredSessions" :key="s.id">
                <td class="px-4 py-2.5 font-mono text-slate-200">{{ s.username }} <span v-if="s.is_current" class="text-[10px] text-emerald-400">(current)</span></td>
                <td class="px-4 py-2.5 font-mono text-sky-300">{{ s.client_ip }}</td>
                <td class="px-4 py-2.5 font-mono">{{ s.protocol }}</td>
                <td class="px-4 py-2.5 font-mono text-slate-400">{{ s.connected_at }}</td>
                <td class="px-4 py-2.5 text-right">
                  <ActionButton size="xs" variant="danger" :disabled="s.is_current" @click="confirmKickSession = s">Disconnect</ActionButton>
                </td>
              </tr>
              <tr v-if="filteredSessions.length === 0">
                <td colspan="5" class="px-4 py-6 text-center text-slate-400">No matching connected sessions.</td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>

      <!-- 4. SPEED LIMIT -->
      <template v-else-if="activeSection === 'speed_limit'">
        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3">
          <div class="text-sm font-semibold">Transfer Speed Limits (MB/s)</div>
          <div class="flex flex-wrap items-end gap-2 text-xs">
            <label class="space-y-1"><span class="block text-slate-400">User / Group</span><input v-model="newRuleTarget" type="text" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5" /></label>
            <label class="space-y-1"><span class="block text-slate-400">Protocol</span><select v-model="newRuleProto" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5"><option>SMB</option><option>NFS</option><option>FTP</option><option>HTTPS</option></select></label>
            <label class="space-y-1"><span class="block text-slate-400">Upload (MB/s)</span><input v-model.number="newRuleUp" type="number" min="1" class="w-24 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
            <label class="space-y-1"><span class="block text-slate-400">Download (MB/s)</span><input v-model.number="newRuleDown" type="number" min="1" class="w-24 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
            <ActionButton size="xs" variant="primary" :loading="savingSettings" @click="addSpeedLimitRule"><Plus class="h-3.5 w-3.5" /> Add Rule</ActionButton>
          </div>
          <div class="overflow-x-auto rounded-lg border border-slate-800">
            <table class="w-full text-left text-xs">
              <thead class="bg-slate-900 text-slate-400 uppercase">
                <tr><th class="px-3 py-2">Target</th><th class="px-3 py-2">Protocol</th><th class="px-3 py-2">Upload</th><th class="px-3 py-2">Download</th><th class="px-3 py-2 text-right">Remove</th></tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="r in settings.speed_limits" :key="r.id">
                  <td class="px-3 py-2 font-mono">{{ r.target }}</td>
                  <td class="px-3 py-2">{{ r.protocol }}</td>
                  <td class="px-3 py-2 font-mono">{{ r.upload_mbps }} MB/s</td>
                  <td class="px-3 py-2 font-mono">{{ r.download_mbps }} MB/s</td>
                  <td class="px-3 py-2 text-right"><button type="button" class="text-rose-400 hover:text-rose-300" @click="removeSpeedLimitRule(r.id)"><Trash2 class="h-3.5 w-3.5 inline" /></button></td>
                </tr>
                <tr v-if="settings.speed_limits.length === 0"><td colspan="5" class="px-3 py-4 text-center text-slate-500">No speed limit rules configured.</td></tr>
              </tbody>
            </table>
          </div>
        </div>
      </template>

      <!-- 5. PERFORMANCE ALARM -->
      <template v-else-if="activeSection === 'alarms'">
        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3">
          <div class="text-sm font-semibold">Performance Threshold Alarms</div>
          <div class="flex flex-wrap items-end gap-2 text-xs">
            <label class="space-y-1"><span class="block text-slate-400">Metric</span><select v-model="newAlarmMetric" class="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5"><option value="cpu">CPU Utilization</option><option value="memory">Memory Utilization</option><option value="swap">Swap Utilization</option></select></label>
            <label class="space-y-1"><span class="block text-slate-400">Threshold (%)</span><input v-model.number="newAlarmThreshold" type="number" min="10" max="99" class="w-24 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
            <ActionButton size="xs" variant="primary" :loading="savingSettings" @click="addAlarmRule"><Plus class="h-3.5 w-3.5" /> Add Alarm</ActionButton>
          </div>
          <div class="space-y-2">
            <div v-for="alm in settings.alarms" :key="alm.id" class="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-900/60 px-3 py-2 text-xs">
              <span><strong class="uppercase">{{ alm.metric }}</strong> utilization &ge; <span class="font-mono text-amber-300">{{ alm.threshold_pct }}%</span></span>
              <div class="flex items-center gap-3">
                <input v-model="alm.enabled" type="checkbox" @change="saveMonitorSettings('Alarm rule updated.')" />
                <button type="button" class="text-rose-400 hover:text-rose-300" @click="removeAlarmRule(alm.id)"><Trash2 class="h-3.5 w-3.5" /></button>
              </div>
            </div>
          </div>
        </div>
      </template>

      <!-- 6. SETTINGS -->
      <template v-else>
        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-4 text-xs">
          <div class="text-sm font-semibold">Resource Monitor Settings</div>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="settings.usage_history_enabled" type="checkbox" />
            <span>Enable usage history (stores telemetry timeline across intervals)</span>
          </label>
          <div class="grid gap-3 sm:grid-cols-3">
            <label class="space-y-1"><span class="block text-slate-400">History Retention (minutes)</span><input v-model.number="settings.history_minutes" type="number" min="5" max="1440" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
            <label class="space-y-1"><span class="block text-slate-400">Throughput Units</span><select v-model="settings.rate_unit" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5"><option value="auto">Auto (KB/s &rarr; MB/s)</option><option value="kbps">Always KB/s</option><option value="mbps">Always MB/s</option></select></label>
            <label class="space-y-1"><span class="block text-slate-400">Sampling Interval (sec)</span><input v-model.number="settings.poll_interval_sec" type="number" min="1" max="30" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono" /></label>
          </div>
          <div class="flex justify-end gap-2">
            <ActionButton size="xs" @click="loadMonitorSettings">Cancel</ActionButton>
            <ActionButton size="xs" variant="primary" :loading="savingSettings" @click="saveMonitorSettings()">Apply</ActionButton>
          </div>
        </div>
      </template>
      </div>
    </div>

    <!-- Custom Disk View Modal -->
    <div v-if="showDiskCustomModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="showDiskCustomModal = false">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl">
        <div class="flex items-center justify-between"><h3 class="font-semibold">Custom Disk View</h3><button type="button" @click="showDiskCustomModal = false"><X class="h-4 w-4" /></button></div>
        <div class="max-h-[60vh] overflow-y-auto space-y-2 pr-1">
          <label v-for="item in monitoredDisks" :key="item.disk.name" class="flex items-center justify-between gap-3 rounded-lg border border-slate-800 p-2 cursor-pointer">
            <span class="min-w-0 truncate">
              <strong>{{ driveLabel(item.disk) }}</strong> &middot; {{ formatSysBytes(item.disk.size_bytes) }} &middot;
              <span class="font-mono text-slate-400">{{ item.disk.serial || '—' }}</span>
              <span class="font-mono text-slate-500"> ({{ item.disk.dev_path }}, {{ item.disk.media_type }})</span>
            </span>
            <input v-model="customDiskSelection" type="checkbox" :value="item.disk.name" />
          </label>
        </div>
        <div class="flex justify-end gap-2"><ActionButton size="xs" @click="customDiskSelection = []; showDiskCustomModal = false">Show All</ActionButton><ActionButton size="xs" variant="primary" @click="showDiskCustomModal = false">OK</ActionButton></div>
      </div>
    </div>

    <!-- Custom Volume View Modal -->
    <div v-if="showVolCustomModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="showVolCustomModal = false">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl">
        <div class="flex items-center justify-between"><h3 class="font-semibold">Custom Volume View</h3><button type="button" @click="showVolCustomModal = false"><X class="h-4 w-4" /></button></div>
        <label v-for="vol in storageOv?.volumes || []" :key="vol.id" class="flex items-center justify-between rounded-lg border border-slate-800 p-2 cursor-pointer">
          <span>{{ vol.name }}</span>
          <input v-model="customVolSelection" type="checkbox" :value="vol.id" />
        </label>
        <div class="flex justify-end gap-2"><ActionButton size="xs" @click="customVolSelection = []; showVolCustomModal = false">Show All</ActionButton><ActionButton size="xs" variant="primary" @click="showVolCustomModal = false">OK</ActionButton></div>
      </div>
    </div>

    <PuqConfirmModal
      :open="Boolean(confirmEndPID)"
      :title="`End process ${confirmEndPID?.name || ''} (PID ${confirmEndPID?.pid || ''})?`"
      message="Sending SIGTERM gracefully requests this process to exit."
      confirm-label="End Task"
      variant="danger"
      :loading="endingTask"
      :default-cancel="true"
      @cancel="confirmEndPID = null"
      @confirm="confirmEndPID && endProcess(confirmEndPID)"
    />

    <!-- Per-Sensor Threshold Override Modal -->
    <PuqModal
      v-if="editingSensorModal"
      :open="Boolean(editingSensorModal)"
      :title="`Thresholds: ${editingSensorModal.name}`"
      :busy="savingSensorAlarms"
      busy-label="Saving sensor thresholds..."
      max-width="max-w-sm"
      @close="editingSensorModal = null"
    >
      <div class="space-y-3 text-xs">
        <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ editingSensorModal.id }}</div>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="editSensorEnabled" type="checkbox" />
          <span>Enable alarms for this sensor</span>
        </label>
        <div v-if="editingSensorModal.unit === 'RPM'" class="space-y-1">
          <label class="block" style="color: var(--puq-text-muted);">Minimum Fan RPM Override (leave blank for category default)</label>
          <input v-model="editSensorMinRPM" type="number" min="0" max="10000" class="puq-input w-full px-2.5 py-1.5 font-mono" />
        </div>
        <div v-else class="grid grid-cols-2 gap-3">
          <div class="space-y-1">
            <label class="block" style="color: var(--puq-text-muted);">Warning °C</label>
            <input v-model="editSensorWarn" type="number" class="puq-input w-full px-2.5 py-1.5 font-mono" />
          </div>
          <div class="space-y-1">
            <label class="block" style="color: var(--puq-text-muted);">Critical °C</label>
            <input v-model="editSensorCrit" type="number" class="puq-input w-full px-2.5 py-1.5 font-mono" />
          </div>
        </div>
      </div>
      <template #footer>
        <div class="flex justify-end gap-2">
          <ActionButton size="xs" :disabled="savingSensorAlarms" @click="editingSensorModal = null">Cancel</ActionButton>
          <ActionButton size="xs" variant="primary" :loading="savingSensorAlarms" @click="saveSensorThresholdModal">Save</ActionButton>
        </div>
      </template>
    </PuqModal>

    <!-- Confirm Disconnect Session -->
    <div v-if="confirmKickSession" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!kickingSession && (confirmKickSession = null)">
      <div class="relative w-full max-w-sm rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="kickingSession" label="Disconnecting session..." />
        <div class="font-semibold">Disconnect {{ confirmKickSession.username }} ({{ confirmKickSession.client_ip }})?</div>
        <div class="flex justify-end gap-2"><ActionButton size="xs" :disabled="kickingSession" @click="confirmKickSession = null">Cancel</ActionButton><ActionButton size="xs" variant="danger" :loading="kickingSession" @click="kickSession(confirmKickSession)">Disconnect</ActionButton></div>
      </div>
    </div>
  </div>
</template>
