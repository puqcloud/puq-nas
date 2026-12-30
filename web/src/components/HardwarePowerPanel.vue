<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  Activity,
  AlertTriangle,
  Cpu,
  Download,
  Fan,
  HardDrive,
  Network,
  Plus,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  SlidersHorizontal,
  Trash2,
  Upload,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import PuqModal from './ui/PuqModal.vue'
import { pushSuccess } from '../desktop/useToastStore'
import { onServerEvent } from '../desktop/useEventStream'
import type {
  BackendCapabilities,
  CoolingZone,
  CurvePoint,
  FanControlConfig,
  FanControllerStatus,
  HardwarePowerConfig,
  HardwarePowerStatus,
  IPMISELEntry,
  SensorsSnapshot,
  ZoneHeatRule,
  ZoneRuntimeStatus,
} from '../desktop/types'

const activeTab = ref<'cooling' | 'general' | 'schedule' | 'ups' | 'ipmi'>('cooling')
const loading = ref(true)
const err = ref<string | null>(null)

// --- Cooling & Fan Control state ---
const capabilities = ref<BackendCapabilities | null>(null)
const sensorsSnap = ref<SensorsSnapshot | null>(null)
const fanStatus = ref<FanControllerStatus | null>(null)
const fanDraft = ref<FanControlConfig | null>(null)
const savingFans = ref(false)
const identifyingId = ref<string | null>(null)
const showFailSafeModal = ref(false)
const selectedRuleByZone = ref<Record<string, string>>({})

// Add Heat Source Modal
const addRuleZoneId = ref<string | null>(null)
const newRuleLabel = ref('CPU')
const newRuleSourceType = ref<ZoneHeatRule['source_type']>('sensor')
const newRuleSensorId = ref('')
const newRuleFallbackId = ref('')
const newRuleDiskIds = ref<string[]>([])
const newRuleSmoothing = ref(4)

// Dry-Run Simulator
const simValues = ref<Record<string, number>>({})
const simResult = ref<ZoneRuntimeStatus[]>([])
const simRunning = ref(false)

// SVG Curve Dragging
const draggingVertex = ref<{ zoneId: string; ruleId: string; idx: number; minX: number; maxX: number } | null>(null)
const svgRefs = ref<Record<string, SVGSVGElement | null>>({})

// --- General (WoL, HDD Hibernation, Chassis LEDs) state ---
const hwStatus = ref<HardwarePowerStatus | null>(null)
const hwDraft = ref<HardwarePowerConfig | null>(null)
const savingHW = ref(false)

// --- IPMI SEL state ---
const selEntries = ref<IPMISELEntry[]>([])
const selLoading = ref(false)
const sdrFilter = ref('')

let unsubSensors: (() => void) | null = null
let unsubFans: (() => void) | null = null
let simTimer: number | null = null

const SPINDOWN_OPTIONS = [
  { value: 0, label: 'Disabled (Always Active)' },
  { value: 10, label: '10 minutes' },
  { value: 15, label: '15 minutes' },
  { value: 20, label: '20 minutes' },
  { value: 30, label: '30 minutes' },
  { value: 60, label: '1 hour' },
  { value: 120, label: '2 hours' },
  { value: 180, label: '3 hours' },
  { value: 300, label: '5 hours' },
]

const allNumericHeatSensors = computed(() => {
  const s = sensorsSnap.value
  if (!s) return []
  return [...(s.temperatures || []), ...(s.power || [])].filter((r) => r.has_numeric || r.standby)
})

const driveSensors = computed(() => (sensorsSnap.value?.temperatures || []).filter((t) => t.category === 'drive'))

const filteredIPMISDR = computed(() => {
  const s = sensorsSnap.value
  if (!s) return []
  const all = [...(s.temperatures || []), ...(s.fans || []), ...(s.power || []), ...(s.voltages || []), ...(s.psus || [])].filter(
    (r) => r.source === 'ipmi',
  )
  const q = sdrFilter.value.trim().toLowerCase()
  if (!q) return all
  return all.filter((r) => r.name.toLowerCase().includes(q) || r.category.toLowerCase().includes(q))
})

function cloneCfg<T>(v: T): T {
  return JSON.parse(JSON.stringify(v)) as T
}

async function loadAll() {
  loading.value = true
  err.value = null
  try {
    const [capRes, cfgRes, stRes, hwRes] = await Promise.all([
      fetch('/api/v1/system/fans/capabilities', { cache: 'no-store' }),
      fetch('/api/v1/system/fans/config', { cache: 'no-store' }),
      fetch('/api/v1/system/fans/status', { cache: 'no-store' }),
      fetch('/api/v1/system/hardware-power', { cache: 'no-store' }),
    ])
    if (capRes.ok) {
      const capPayload = (await capRes.json()) as { capabilities: BackendCapabilities; sensors: SensorsSnapshot }
      capabilities.value = capPayload.capabilities
      sensorsSnap.value = capPayload.sensors
    }
    if (cfgRes.ok) {
      fanDraft.value = (await cfgRes.json()) as FanControlConfig
      syncSelectedRules()
      seedSimulatorValues()
    }
    if (stRes.ok) {
      fanStatus.value = (await stRes.json()) as FanControllerStatus
    }
    if (hwRes.ok) {
      const hws = (await hwRes.json()) as HardwarePowerStatus
      hwStatus.value = hws
      const d = cloneCfg(hws.config)
      d.power_recovery_mode = d.power_recovery_mode || 'last_state'
      d.beep = d.beep || { muted: false, system_boot: false, storage_degraded: true, thermal_critical: true, ups_on_battery: true }
      d.power_schedule = d.power_schedule || []
      d.ups = d.ups || { enabled: false, mode: 'disabled', ups_name: 'ups', safe_mode_policy: 'low_battery', safe_mode_wait_sec: 300, shutdown_ups_on_safe_mode: false, network_server_enabled: false }
      hwDraft.value = d
    }
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load Hardware & Power settings'
  } finally {
    loading.value = false
  }
}

function syncSelectedRules() {
  if (!fanDraft.value) return
  for (const z of fanDraft.value.zones) {
    const cur = selectedRuleByZone.value[z.id]
    if (!cur || !z.rules.some((r) => r.id === cur)) {
      selectedRuleByZone.value[z.id] = z.rules[0]?.id || ''
    }
  }
}

function seedSimulatorValues() {
  if (!fanDraft.value) return
  const next: Record<string, number> = { ...simValues.value }
  for (const z of fanDraft.value.zones) {
    for (const r of z.rules) {
      if (r.source_type === 'sensor' && r.sensor_id && next[r.sensor_id] === undefined) {
        const live = allNumericHeatSensors.value.find((s) => s.id === r.sensor_id)
        next[r.sensor_id] = live ? Math.round(live.value) : r.points[0]?.value ?? 45
      } else if (r.source_type === 'all_internal_disks_max' && next['group:all_internal_disks'] === undefined) {
        next['group:all_internal_disks'] = Math.round(sensorsSnap.value?.summary.max_drive_temp_c ?? 40)
      } else if (r.source_type === 'all_gpus_max' && next['group:all_gpus'] === undefined) {
        next['group:all_gpus'] = Math.round(sensorsSnap.value?.summary.max_gpu_temp_c ?? 55)
      } else if (r.source_type === 'disk_group_max') {
        for (const did of r.disk_ids || []) {
          if (next[did] === undefined) next[did] = 40
        }
      }
    }
  }
  simValues.value = next
}

async function applyPreset(preset: string) {
  err.value = null
  try {
    const res = await fetch('/api/v1/system/fans/preset', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ preset }),
    })
    const payload = (await res.json()) as { config?: FanControlConfig; error?: string }
    if (!res.ok || !payload.config) throw new Error(payload.error || `HTTP ${res.status}`)
    fanDraft.value = payload.config
    syncSelectedRules()
    seedSimulatorValues()
    void runSimulation()
    pushSuccess(`Loaded "${preset}" cooling preset into editor. Click Save & Apply to activate.`, 'Cooling & Fan Control')
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load cooling preset'
  }
}

async function saveFanConfig() {
  if (!fanDraft.value) return
  savingFans.value = true
  err.value = null
  try {
    const res = await fetch('/api/v1/system/fans/config', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(fanDraft.value),
    })
    const payload = (await res.json()) as { config?: FanControlConfig; status?: FanControllerStatus; error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (payload.config) fanDraft.value = payload.config
    if (payload.status) fanStatus.value = payload.status
    syncSelectedRules()
    pushSuccess('Cooling & fan control configuration saved and applied.', 'Cooling & Fan Control')
    return true
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to save fan configuration'
    return false
  } finally {
    savingFans.value = false
  }
}

async function saveFailSafeFromModal() {
  const ok = await saveFanConfig()
  if (ok) showFailSafeModal.value = false
}

async function resetToHardwareAuto() {
  savingFans.value = true
  err.value = null
  try {
    const res = await fetch('/api/v1/system/fans/failsafe/reset', { method: 'POST' })
    const payload = (await res.json()) as FanControllerStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    fanStatus.value = payload
    if (fanDraft.value) fanDraft.value.enabled = false
    pushSuccess('Restored BIOS/BMC Hardware Auto mode.', 'Cooling & Fan Control')
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to reset fan controller'
  } finally {
    savingFans.value = false
  }
}

async function identifyFan(channelId: string) {
  identifyingId.value = channelId
  err.value = null
  try {
    const res = await fetch('/api/v1/system/fans/identify', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ fan_id: channelId, pwm_pct: 70, duration_sec: 8 }),
    })
    const payload = (await res.json()) as FanControllerStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    fanStatus.value = payload
    pushSuccess(`Spinning ${channelId} at 70% for 8s to identify.`, 'Fan Identify')
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to identify fan'
  } finally {
    identifyingId.value = null
  }
}

function scheduleSimulation() {
  if (simTimer !== null) window.clearTimeout(simTimer)
  simTimer = window.setTimeout(() => {
    void runSimulation()
  }, 150)
}

async function runSimulation() {
  if (!fanDraft.value) return
  simRunning.value = true
  try {
    const res = await fetch('/api/v1/system/fans/simulate', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ config: fanDraft.value, virtual_values: simValues.value }),
    })
    if (res.ok) {
      const payload = (await res.json()) as { zones?: ZoneRuntimeStatus[] }
      simResult.value = payload.zones || []
    }
  } catch {
    // Non-fatal.
  } finally {
    simRunning.value = false
  }
}

function exportFanProfile() {
  window.open('/api/v1/system/fans/export', '_blank')
}

async function importFanProfile(evt: Event) {
  const input = evt.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  err.value = null
  try {
    const text = await file.text()
    const res = await fetch('/api/v1/system/fans/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: text,
    })
    const payload = (await res.json()) as { config?: FanControlConfig; status?: FanControllerStatus; error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (payload.config) fanDraft.value = payload.config
    if (payload.status) fanStatus.value = payload.status
    syncSelectedRules()
    seedSimulatorValues()
    pushSuccess('Cooling profile imported and applied.', 'Cooling & Fan Control')
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to import cooling profile'
  }
}

function addZone() {
  if (!fanDraft.value) return
  const idx = fanDraft.value.zones.length + 1
  const id = `zone-${Date.now()}`
  fanDraft.value.zones.push({
    id,
    name: `Zone ${idx}`,
    mode: 'curve',
    fixed_pwm: 25,
    fans: [],
    min_pwm: 15,
    max_pwm: 85,
    min_step_pct: 2,
    hold_down_sec: 40,
    ramp_up_pct_per_tick: 4,
    ramp_down_pct_per_tick: 2,
    rules: [],
  })
  syncSelectedRules()
}

function removeZone(zoneId: string) {
  if (!fanDraft.value) return
  fanDraft.value.zones = fanDraft.value.zones.filter((z) => z.id !== zoneId)
}

function openAddRuleModal(zoneId: string) {
  addRuleZoneId.value = zoneId
  newRuleLabel.value = 'CPU'
  newRuleSourceType.value = 'sensor'
  newRuleSensorId.value = allNumericHeatSensors.value[0]?.id || ''
  newRuleFallbackId.value = ''
  newRuleDiskIds.value = []
  newRuleSmoothing.value = 4
}

function confirmAddRule() {
  if (!fanDraft.value || !addRuleZoneId.value) return
  const z = fanDraft.value.zones.find((item) => item.id === addRuleZoneId.value)
  if (!z) return
  const ruleId = `rule-${Date.now()}`
  const isPower = newRuleSourceType.value === 'sensor' && (newRuleSensorId.value.includes('power') || newRuleSensorId.value.includes('Pwr'))
  const pts: CurvePoint[] = isPower
    ? [
        { value: 80, pwm: z.min_pwm },
        { value: 200, pwm: Math.round((z.min_pwm + z.max_pwm) / 2) },
        { value: 320, pwm: z.max_pwm },
      ]
    : [
        { value: 45, pwm: z.min_pwm },
        { value: 65, pwm: Math.round((z.min_pwm + z.max_pwm) / 2) },
        { value: 80, pwm: z.max_pwm },
      ]
  z.rules.push({
    id: ruleId,
    label: newRuleLabel.value.trim() || 'Heat Source',
    source_type: newRuleSourceType.value,
    sensor_id: newRuleSourceType.value === 'sensor' ? newRuleSensorId.value : undefined,
    fallback_sensor_id: newRuleSourceType.value === 'sensor' && newRuleFallbackId.value ? newRuleFallbackId.value : undefined,
    disk_ids: newRuleSourceType.value === 'disk_group_max' ? [...newRuleDiskIds.value] : [],
    smoothing_samples: Math.max(1, Math.min(30, Number(newRuleSmoothing.value) || 4)),
    points: pts,
  })
  selectedRuleByZone.value[z.id] = ruleId
  addRuleZoneId.value = null
  seedSimulatorValues()
  void runSimulation()
}

function removeRule(z: CoolingZone, ruleId: string) {
  z.rules = z.rules.filter((r) => r.id !== ruleId)
  if (selectedRuleByZone.value[z.id] === ruleId) {
    selectedRuleByZone.value[z.id] = z.rules[0]?.id || ''
  }
}

function activeRuleForZone(z: CoolingZone): ZoneHeatRule | null {
  const id = selectedRuleByZone.value[z.id]
  return z.rules.find((r) => r.id === id) || z.rules[0] || null
}

function zoneRuntime(zoneId: string): ZoneRuntimeStatus | null {
  return fanStatus.value?.zones?.find((z) => z.id === zoneId) || null
}

function ruleDomainBounds(rule: ZoneHeatRule): { minX: number; maxX: number; unit: string } {
  const isPower =
    rule.source_type === 'sensor' &&
    Boolean(rule.sensor_id && (rule.sensor_id.toLowerCase().includes('power') || rule.sensor_id.toLowerCase().includes('pwr')))
  if (isPower) {
    const maxPt = Math.max(300, ...rule.points.map((p) => p.value + 40))
    return { minX: 0, maxX: maxPt, unit: 'W' }
  }
  const minPt = Math.min(20, ...rule.points.map((p) => p.value - 10))
  const maxPt = Math.max(95, ...rule.points.map((p) => p.value + 10))
  return { minX: minPt, maxX: maxPt, unit: '°C' }
}

function curveSvgPoints(rule: ZoneHeatRule): string {
  const { minX, maxX } = ruleDomainBounds(rule)
  const span = Math.max(1, maxX - minX)
  return rule.points
    .map((p) => {
      const x = 10 + ((p.value - minX) / span) * 280
      const y = 110 - (p.pwm / 100) * 100
      return `${x.toFixed(1)},${y.toFixed(1)}`
    })
    .join(' ')
}

function pointToSvgXY(val: number, pwm: number, minX: number, maxX: number) {
  const span = Math.max(1, maxX - minX)
  return {
    x: 10 + ((val - minX) / span) * 280,
    y: 110 - (pwm / 100) * 100,
  }
}

function startDragVertex(zoneId: string, rule: ZoneHeatRule, idx: number, evt: PointerEvent) {
  evt.preventDefault()
  const { minX, maxX } = ruleDomainBounds(rule)
  draggingVertex.value = { zoneId, ruleId: rule.id, idx, minX, maxX }
  window.addEventListener('pointermove', onWindowPointerMove)
  window.addEventListener('pointerup', onWindowPointerUp)
}

function onWindowPointerMove(evt: PointerEvent) {
  const drag = draggingVertex.value
  if (!drag || !fanDraft.value) return
  const svg = svgRefs.value[drag.zoneId]
  if (!svg) return
  const rect = svg.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return

  const relX = ((evt.clientX - rect.left) / rect.width) * 300
  const relY = ((evt.clientY - rect.top) / rect.height) * 125
  const normX = Math.max(0, Math.min(1, (relX - 10) / 280))
  const normY = Math.max(0, Math.min(1, (110 - relY) / 100))

  const z = fanDraft.value.zones.find((item) => item.id === drag.zoneId)
  const r = z?.rules.find((item) => item.id === drag.ruleId)
  if (!r || !r.points[drag.idx]) return

  let nextVal = Math.round(drag.minX + normX * (drag.maxX - drag.minX))
  if (drag.idx > 0) nextVal = Math.max(nextVal, r.points[drag.idx - 1].value + 1)
  if (drag.idx < r.points.length - 1) nextVal = Math.min(nextVal, r.points[drag.idx + 1].value - 1)

  r.points[drag.idx].value = nextVal
  r.points[drag.idx].pwm = Math.round(normY * 100)
}

function onWindowPointerUp() {
  draggingVertex.value = null
  window.removeEventListener('pointermove', onWindowPointerMove)
  window.removeEventListener('pointerup', onWindowPointerUp)
  void runSimulation()
}

function addCurvePoint(r: ZoneHeatRule) {
  if (r.points.length >= 12) return
  const last = r.points[r.points.length - 1] || { value: 50, pwm: 50 }
  r.points.push({ value: last.value + 5, pwm: Math.min(100, last.pwm + 10) })
  void runSimulation()
}

function removeCurvePoint(r: ZoneHeatRule, idx: number) {
  if (r.points.length <= 2) return
  r.points.splice(idx, 1)
  void runSimulation()
}

// --- General (WoL, HDD Hibernation, LEDs, Power Recovery, Beep, Schedule, UPS) handlers ---
const testingBeep = ref(false)
const newSchedAction = ref<'startup' | 'shutdown' | 'reboot'>('startup')
const newSchedTime = ref('08:00')
const newSchedCheckTasks = ref(true)

async function triggerTestBeep() {
  testingBeep.value = true
  try {
    const res = await fetch('/api/v1/system/hardware-power/test-beep', { method: 'POST' })
    const data = (await res.json()) as { supported?: boolean; triggered?: boolean; detail?: string }
    pushSuccess(data.triggered ? 'Test beep triggered.' : `Beep test: ${data.detail || 'not supported on this host'}`, 'Beep Control')
  } catch {
    // ignore
  } finally {
    testingBeep.value = false
  }
}

function addPowerScheduleRule() {
  if (!hwDraft.value) return
  const [hh, mm] = newSchedTime.value.split(':').map((n) => Number(n) || 0)
  hwDraft.value.power_schedule = [
    ...(hwDraft.value.power_schedule || []),
    {
      id: `ps-${Date.now()}`,
      enabled: true,
      action: newSchedAction.value,
      days: [],
      hour: Math.max(0, Math.min(23, hh)),
      minute: Math.max(0, Math.min(59, mm)),
      check_critical_tasks: newSchedCheckTasks.value,
    },
  ]
}

function removePowerScheduleRule(id: string) {
  if (!hwDraft.value) return
  hwDraft.value.power_schedule = (hwDraft.value.power_schedule || []).filter((r) => r.id !== id)
}

function toggleWoLIface(iface: string) {
  if (!hwDraft.value) return
  const list = hwDraft.value.wol_enabled_interfaces || []
  if (list.includes(iface)) {
    hwDraft.value.wol_enabled_interfaces = list.filter((n) => n !== iface)
  } else {
    hwDraft.value.wol_enabled_interfaces = [...list, iface]
  }
}

async function saveHardwarePower() {
  if (!hwDraft.value) return
  savingHW.value = true
  err.value = null
  try {
    const res = await fetch('/api/v1/system/hardware-power', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(hwDraft.value),
    })
    const payload = (await res.json()) as HardwarePowerStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    hwStatus.value = payload
    hwDraft.value = cloneCfg(payload.config)
    pushSuccess('Hardware & Power settings saved and applied.', 'Hardware & Power')
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to save Hardware & Power settings'
  } finally {
    savingHW.value = false
  }
}

function resetHardwarePower() {
  if (hwStatus.value) {
    hwDraft.value = cloneCfg(hwStatus.value.config)
  }
}

async function loadIPMISEL() {
  selLoading.value = true
  try {
    const res = await fetch('/api/v1/system/ipmi/sel', { cache: 'no-store' })
    if (res.ok) {
      const payload = (await res.json()) as { entries?: IPMISELEntry[] }
      selEntries.value = payload.entries || []
    }
  } catch {
    // Non-fatal.
  } finally {
    selLoading.value = false
  }
}

onMounted(() => {
  void loadAll().then(() => {
    void loadIPMISEL()
    void runSimulation()
  })
  unsubSensors = onServerEvent('system.sensors', (payload) => {
    if (payload && typeof payload === 'object') {
      sensorsSnap.value = payload as SensorsSnapshot
    }
  })
  unsubFans = onServerEvent('system.fans', (payload) => {
    if (payload && typeof payload === 'object') {
      fanStatus.value = payload as FanControllerStatus
    }
  })
})

onBeforeUnmount(() => {
  unsubSensors?.()
  unsubFans?.()
  onWindowPointerUp()
  if (simTimer !== null) window.clearTimeout(simTimer)
})
</script>

<template>
  <div class="relative p-5 space-y-4 text-xs" style="color: var(--puq-text);">
    <WindowLoaderOverlay :loading="loading && !fanDraft" label="Loading Hardware & Power telemetry..." />

    <!-- Header & Sub-tabs -->
    <div class="flex flex-wrap items-center justify-between gap-3 border-b pb-3" style="border-color: var(--puq-border);">
      <div>
        <h2 class="text-base font-semibold">Hardware &amp; Power</h2>
        <p class="text-[11px]" style="color: var(--puq-text-muted);">
          Zone-based acoustic fan controller, thermal curves, IPMI/BMC telemetry, Wake-on-LAN, HDD hibernation &amp; chassis LEDs.
        </p>
      </div>
      <div class="flex items-center gap-1 rounded-lg border p-0.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
        <button
          v-for="tab in [
            { id: 'cooling', label: 'Cooling & Fan Control', icon: Fan },
            { id: 'general', label: 'General', icon: SlidersHorizontal },
            { id: 'schedule', label: 'Power Schedule', icon: Activity },
            { id: 'ups', label: 'UPS (NUT)', icon: ShieldAlert },
            { id: 'ipmi', label: 'IPMI / BMC', icon: Cpu },
          ] as const"
          :key="tab.id"
          type="button"
          class="flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition cursor-pointer"
          :class="activeTab === tab.id ? 'bg-[#0077e6] text-white shadow-sm' : 'hover:bg-black/5'"
          @click="activeTab = tab.id; if (tab.id === 'ipmi') loadIPMISEL()"
        >
          <component :is="tab.icon" class="h-3.5 w-3.5" />
          <span>{{ tab.label }}</span>
        </button>
      </div>
    </div>

    <InlineErrorAlert :message="err" />

    <!-- TAB 1: COOLING & FAN CONTROL -->
    <template v-if="activeTab === 'cooling' && fanDraft">
      <!-- Platform & Controller Header Card -->
      <div class="puq-card p-4 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div class="space-y-1">
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-semibold text-sm">{{ capabilities?.platform || 'Host Platform' }}</span>
              <span class="puq-badge font-mono" style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);">
                {{ capabilities?.detected_backend || 'read-only' }}
              </span>
              <span
                class="puq-badge uppercase"
                :class="
                  fanStatus?.state === 'FAILSAFE'
                    ? 'bg-rose-500/20 text-rose-500'
                    : fanStatus?.state === 'MANUAL'
                      ? 'bg-emerald-500/20 text-emerald-500'
                      : fanStatus?.state === 'IDENTIFY'
                        ? 'bg-amber-500/20 text-amber-500'
                        : 'bg-sky-500/15 text-sky-500'
                "
              >
                {{ fanStatus?.state || 'AUTO' }}
              </span>
            </div>
            <p v-if="!capabilities?.controllable" class="text-[11px] text-amber-500 flex items-center gap-1.5">
              <AlertTriangle class="h-3.5 w-3.5 shrink-0" />
              <span>Monitoring Only: {{ capabilities?.reason || 'No controllable fan PWM hardware detected.' }} You can still design curves and test the Dry-Run Simulator.</span>
            </p>
            <p v-else-if="capabilities?.warning" class="text-[11px] text-amber-500 flex items-center gap-1.5">
              <AlertTriangle class="h-3.5 w-3.5 shrink-0" />
              <span>{{ capabilities.warning }}</span>
            </p>
            <p v-if="fanStatus?.state === 'FAILSAFE' && fanStatus.failsafe_reason" class="text-[11px] text-rose-500 font-medium">
              Fail-Safe Active: {{ fanStatus.failsafe_reason }}
            </p>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <label class="flex items-center gap-2 rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);">
              <input v-model="fanDraft.enabled" type="checkbox" :disabled="!capabilities?.controllable" />
              <span class="font-medium">Enable Zone Fan Controller</span>
            </label>
            <ActionButton size="xs" @click="showFailSafeModal = true">
              <ShieldAlert class="h-3.5 w-3.5" />
              <span>Fail-Safe</span>
            </ActionButton>
            <ActionButton size="xs" @click="exportFanProfile">
              <Download class="h-3.5 w-3.5" />
              <span>Export</span>
            </ActionButton>
            <label class="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 font-medium cursor-pointer hover:bg-black/5" style="border-color: var(--puq-border-strong);">
              <Upload class="h-3.5 w-3.5" />
              <span>Import</span>
              <input type="file" accept=".json,application/json" class="hidden" @change="importFanProfile" />
            </label>
            <ActionButton v-if="fanStatus?.state === 'FAILSAFE' || fanStatus?.state === 'MANUAL'" size="xs" variant="danger" :loading="savingFans" @click="resetToHardwareAuto">
              <RotateCcw class="h-3.5 w-3.5" />
              <span>Hardware Auto</span>
            </ActionButton>
            <ActionButton size="xs" variant="primary" :loading="savingFans" @click="saveFanConfig">
              <span>Save &amp; Apply</span>
            </ActionButton>
          </div>
        </div>

        <!-- Presets Bar -->
        <div class="flex flex-wrap items-center gap-2 pt-2 border-t" style="border-color: var(--puq-border);">
          <span class="font-medium" style="color: var(--puq-text-muted);">Presets:</span>
          <ActionButton size="xs" @click="applyPreset('whisper_quiet')">Whisper Quiet / Office</ActionButton>
          <ActionButton size="xs" @click="applyPreset('balanced')">Balanced</ActionButton>
          <ActionButton size="xs" @click="applyPreset('cool_rack')">Cool / Rack</ActionButton>
          <ActionButton size="xs" @click="applyPreset('hardware_auto')">Hardware Auto</ActionButton>
          <div class="ml-auto flex items-center gap-2">
            <span style="color: var(--puq-text-muted);">Backend:</span>
            <select v-model="fanDraft.backend" class="puq-select px-2 py-1 text-xs">
              <option value="auto">Auto ({{ capabilities?.detected_backend || 'detect' }})</option>
              <option value="hwmon-pwm">hwmon-pwm</option>
              <option value="ipmi-dell">ipmi-dell</option>
              <option value="ipmi-supermicro">ipmi-supermicro</option>
              <option value="ipmi-asrock">ipmi-asrock</option>
            </select>
            <ActionButton size="xs" variant="primary" @click="addZone">
              <Plus class="h-3.5 w-3.5" />
              <span>Add Zone</span>
            </ActionButton>
          </div>
        </div>
      </div>

      <!-- Zones List -->
      <div v-if="fanDraft.zones.length === 0" class="puq-card p-6 text-center space-y-2" style="color: var(--puq-text-muted);">
        <p>No cooling zones configured yet. Choose a Preset above or click <strong>Add Zone</strong> to create one.</p>
      </div>

      <div v-for="z in fanDraft.zones" :key="z.id" class="puq-card p-4 space-y-4">
        <!-- Zone Header -->
        <div class="flex flex-wrap items-center justify-between gap-3 border-b pb-3" style="border-color: var(--puq-border);">
          <div class="flex flex-wrap items-center gap-2">
            <input v-model="z.name" type="text" class="puq-input px-2.5 py-1 font-semibold w-52" />
            <select v-model="z.mode" class="puq-select px-2.5 py-1">
              <option value="curve">Smart Curve</option>
              <option value="fixed">Fixed PWM %</option>
              <option value="auto">Hardware Auto</option>
            </select>
            <input
              v-if="z.mode === 'fixed'"
              v-model.number="z.fixed_pwm"
              type="number"
              min="0"
              max="100"
              class="puq-input w-20 px-2 py-1 font-mono text-right"
            />
          </div>
          <div class="flex flex-wrap items-center gap-2">
            <span v-if="zoneRuntime(z.id)" class="puq-badge bg-sky-500/15 text-sky-500">
              Active Driver: {{ zoneRuntime(z.id)?.active_reason }}
              <template v-if="(zoneRuntime(z.id)?.hold_down_remaining_sec ?? 0) > 0">
                (hold {{ zoneRuntime(z.id)?.hold_down_remaining_sec }}s)
              </template>
            </span>
            <span v-if="zoneRuntime(z.id)" class="font-mono font-semibold text-[#0077e6]">
              PWM: {{ zoneRuntime(z.id)?.current_pwm }}%
            </span>
            <button type="button" class="text-rose-500 hover:text-rose-600 p-1 cursor-pointer" title="Delete Zone" @click="removeZone(z.id)">
              <Trash2 class="h-4 w-4" />
            </button>
          </div>
        </div>

        <!-- Fan Channels & Acoustic Smoothing -->
        <div class="grid gap-4 lg:grid-cols-2">
          <div class="puq-panel p-3 space-y-2">
            <div class="font-semibold">Assigned Fan Channels</div>
            <div v-if="(capabilities?.channels.length ?? 0) === 0" class="text-[11px]" style="color: var(--puq-text-muted);">
              No controllable fan channels detected on this host.
            </div>
            <div v-for="ch in capabilities?.channels || []" :key="ch.id" class="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border);">
              <label class="flex items-center gap-2 min-w-0 cursor-pointer">
                <input v-model="z.fans" type="checkbox" :value="ch.id" :disabled="!ch.controllable" />
                <span class="truncate font-medium">{{ ch.name }}</span>
                <span class="font-mono text-[10px]" style="color: var(--puq-text-muted);">
                  {{ ch.current_rpm !== undefined ? `${ch.current_rpm} RPM` : '' }}
                  {{ ch.current_pwm !== undefined ? `(${ch.current_pwm}%)` : '' }}
                </span>
              </label>
              <ActionButton
                v-if="ch.controllable"
                size="xs"
                :loading="identifyingId === ch.id"
                @click="identifyFan(ch.id)"
              >
                Identify
              </ActionButton>
            </div>
          </div>

          <div class="puq-panel p-3 space-y-2">
            <div class="font-semibold">Acoustic Smoothing &amp; Limits</div>
            <div class="grid grid-cols-3 gap-2 text-[11px]">
              <label class="space-y-1"><span style="color: var(--puq-text-muted);">Min PWM %</span><input v-model.number="z.min_pwm" type="number" min="0" max="100" class="puq-input w-full px-2 py-1 font-mono" /></label>
              <label class="space-y-1"><span style="color: var(--puq-text-muted);">Max PWM %</span><input v-model.number="z.max_pwm" type="number" min="10" max="100" class="puq-input w-full px-2 py-1 font-mono" /></label>
              <label class="space-y-1"><span style="color: var(--puq-text-muted);">Deadband %</span><input v-model.number="z.min_step_pct" type="number" min="0" max="15" class="puq-input w-full px-2 py-1 font-mono" /></label>
              <label class="space-y-1"><span style="color: var(--puq-text-muted);">Hold-Down (s)</span><input v-model.number="z.hold_down_sec" type="number" min="0" max="300" class="puq-input w-full px-2 py-1 font-mono" /></label>
              <label class="space-y-1"><span style="color: var(--puq-text-muted);">Ramp Up (%/tick)</span><input v-model.number="z.ramp_up_pct_per_tick" type="number" min="0" max="100" class="puq-input w-full px-2 py-1 font-mono" /></label>
              <label class="space-y-1"><span style="color: var(--puq-text-muted);">Ramp Down (%/tick)</span><input v-model.number="z.ramp_down_pct_per_tick" type="number" min="0" max="100" class="puq-input w-full px-2 py-1 font-mono" /></label>
            </div>
          </div>
        </div>

        <!-- Heat Sources & Interactive SVG Curve Editor -->
        <div v-if="z.mode === 'curve'" class="space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5">
              <button
                v-for="r in z.rules"
                :key="r.id"
                type="button"
                class="flex items-center gap-1.5 rounded-lg border px-2.5 py-1 font-medium cursor-pointer transition"
                :class="selectedRuleByZone[z.id] === r.id ? 'bg-[#0077e6] text-white border-[#0077e6]' : 'hover:bg-black/5'"
                :style="selectedRuleByZone[z.id] === r.id ? undefined : { borderColor: 'var(--puq-border-strong)' }"
                @click="selectedRuleByZone[z.id] = r.id"
              >
                <span>{{ r.label }}</span>
                <span class="font-mono text-[10px] opacity-80">
                  ({{ zoneRuntime(z.id)?.rule_evaluations.find((e) => e.rule_id === r.id)?.computed_pwm ?? z.min_pwm }}%)
                </span>
              </button>
              <ActionButton size="xs" @click="openAddRuleModal(z.id)">
                <Plus class="h-3.5 w-3.5" />
                <span>Add Heat Source</span>
              </ActionButton>
            </div>
          </div>

          <div v-if="activeRuleForZone(z)" class="grid gap-4 lg:grid-cols-12 items-start">
            <!-- SVG Draggable Curve -->
            <div class="lg:col-span-7 puq-panel p-3 space-y-2">
              <div class="flex items-center justify-between">
                <span class="font-semibold">{{ activeRuleForZone(z)?.label }} Curve (drag points to adjust)</span>
                <button
                  type="button"
                  class="text-rose-500 hover:underline text-[11px] cursor-pointer"
                  @click="removeRule(z, activeRuleForZone(z)!.id)"
                >
                  Remove Rule
                </button>
              </div>
              <svg
                :ref="(el) => { svgRefs[z.id] = el as SVGSVGElement | null }"
                viewBox="0 0 300 125"
                class="w-full h-48 rounded-lg border select-none touch-none block"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border);"
              >
                <!-- Grid lines -->
                <line v-for="pct in [0, 25, 50, 75, 100]" :key="pct" x1="10" :y1="110 - pct" x2="290" :y2="110 - pct" stroke="rgba(148,163,184,0.22)" stroke-width="0.7" />
                <text v-for="pct in [0, 50, 100]" :key="`lbl-${pct}`" x="12" :y="108 - pct" font-size="7" fill="currentColor" opacity="0.5">{{ pct }}%</text>

                <!-- Piecewise-linear curve -->
                <polyline
                  :points="curveSvgPoints(activeRuleForZone(z)!)"
                  fill="none"
                  stroke="#0077e6"
                  stroke-width="2"
                  stroke-linejoin="round"
                />

                <!-- Live operating point dot -->
                <template v-for="ev in [zoneRuntime(z.id)?.rule_evaluations.find((e) => e.rule_id === activeRuleForZone(z)!.id)]" :key="'live'">
                  <circle
                    v-if="ev && ev.has_value"
                    :cx="pointToSvgXY(ev.smoothed_value, ev.computed_pwm, ruleDomainBounds(activeRuleForZone(z)!).minX, ruleDomainBounds(activeRuleForZone(z)!).maxX).x"
                    :cy="pointToSvgXY(ev.smoothed_value, ev.computed_pwm, ruleDomainBounds(activeRuleForZone(z)!).minX, ruleDomainBounds(activeRuleForZone(z)!).maxX).y"
                    r="5.5"
                    fill="#10b981"
                    fill-opacity="0.3"
                    stroke="#10b981"
                    stroke-width="1.5"
                  />
                </template>

                <!-- Draggable vertices -->
                <circle
                  v-for="(pt, pi) in activeRuleForZone(z)!.points"
                  :key="pi"
                  :cx="pointToSvgXY(pt.value, pt.pwm, ruleDomainBounds(activeRuleForZone(z)!).minX, ruleDomainBounds(activeRuleForZone(z)!).maxX).x"
                  :cy="pointToSvgXY(pt.value, pt.pwm, ruleDomainBounds(activeRuleForZone(z)!).minX, ruleDomainBounds(activeRuleForZone(z)!).maxX).y"
                  r="4.5"
                  fill="#0077e6"
                  stroke="#ffffff"
                  stroke-width="1.5"
                  class="cursor-grab active:cursor-grabbing"
                  @pointerdown="startDragVertex(z.id, activeRuleForZone(z)!, pi, $event)"
                />
              </svg>
            </div>

            <!-- Exact Numeric Curve Table -->
            <div class="lg:col-span-5 puq-panel p-3 space-y-2">
              <div class="flex items-center justify-between">
                <span class="font-semibold">Curve Vertices ({{ ruleDomainBounds(activeRuleForZone(z)!).unit }} &rarr; PWM %)</span>
                <ActionButton size="xs" @click="addCurvePoint(activeRuleForZone(z)!)">+ Point</ActionButton>
              </div>
              <table class="w-full text-left">
                <thead class="puq-table-head text-[10px]">
                  <tr>
                    <th class="px-2 py-1">Value ({{ ruleDomainBounds(activeRuleForZone(z)!).unit }})</th>
                    <th class="px-2 py-1">PWM %</th>
                    <th class="px-2 py-1 text-right">Del</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="(pt, pi) in activeRuleForZone(z)!.points" :key="pi" class="puq-table-row">
                    <td class="px-2 py-1"><input v-model.number="pt.value" type="number" class="puq-input w-20 px-1.5 py-0.5 font-mono" @change="runSimulation" /></td>
                    <td class="px-2 py-1"><input v-model.number="pt.pwm" type="number" min="0" max="100" class="puq-input w-16 px-1.5 py-0.5 font-mono" @change="runSimulation" /></td>
                    <td class="px-2 py-1 text-right">
                      <button type="button" class="text-rose-500 disabled:opacity-30 cursor-pointer" :disabled="activeRuleForZone(z)!.points.length <= 2" @click="removeCurvePoint(activeRuleForZone(z)!, pi)">&times;</button>
                    </td>
                  </tr>
                </tbody>
              </table>
              <label class="flex items-center justify-between gap-2 pt-1 text-[11px]">
                <span style="color: var(--puq-text-muted);">Smoothing Window (samples)</span>
                <input v-model.number="activeRuleForZone(z)!.smoothing_samples" type="number" min="1" max="30" class="puq-input w-16 px-1.5 py-0.5 font-mono text-right" />
              </label>
            </div>
          </div>
        </div>
      </div>

      <!-- Dry-Run Simulator Card -->
      <div v-if="fanDraft.zones.length > 0" class="puq-card p-4 space-y-3">
        <div class="flex items-center justify-between">
          <div>
            <div class="font-semibold flex items-center gap-1.5">
              <Activity class="h-4 w-4 text-[#0077e6]" />
              <span>Dry-Run Curve Simulator</span>
            </div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Test virtual temperatures or power load to preview Target PWM and Active Driver without touching real fans.</div>
          </div>
          <ActionButton size="xs" :loading="simRunning" @click="runSimulation">Simulate</ActionButton>
        </div>
        <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <div v-for="(val, key) in simValues" :key="key" class="puq-panel p-2.5 space-y-1">
            <div class="flex items-center justify-between text-[11px]">
              <span class="font-mono truncate" :title="key">{{ key }}</span>
              <span class="font-mono font-semibold text-[#0077e6]">{{ val }}</span>
            </div>
            <input
              v-model.number="simValues[key]"
              type="range"
              :min="key.toLowerCase().includes('power') ? 0 : 20"
              :max="key.toLowerCase().includes('power') ? 500 : 100"
              class="w-full accent-[#0077e6]"
              @input="scheduleSimulation"
            />
          </div>
        </div>
        <div v-if="simResult.length > 0" class="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
          <div v-for="sz in simResult" :key="sz.id" class="rounded-lg border px-3 py-2 flex items-center justify-between" style="border-color: var(--puq-border);">
            <div>
              <div class="font-semibold">{{ sz.name }}</div>
              <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ sz.active_reason }}</div>
            </div>
            <div class="font-mono text-sm font-bold text-[#0077e6]">{{ sz.target_pwm }}%</div>
          </div>
        </div>
      </div>
    </template>

    <!-- TAB 2: GENERAL (Wake-on-LAN, HDD Hibernation, Chassis LEDs) -->
    <template v-else-if="activeTab === 'general' && hwDraft">
      <div class="grid gap-4 lg:grid-cols-2">
        <!-- Wake on LAN -->
        <div class="puq-card p-4 space-y-3">
          <div class="flex items-center gap-2 font-semibold">
            <Network class="h-4 w-4 text-[#0077e6]" />
            <span>Wake on LAN (WoL)</span>
          </div>
          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Enable MagicPacket (<code>wol g</code>) wake support on physical network adapters. Settings persist in <code>vault.luks</code> and re-apply on network changes.
          </p>
          <table class="w-full text-left">
            <thead class="puq-table-head text-[10px]">
              <tr>
                <th class="px-2.5 py-1.5">Interface</th>
                <th class="px-2.5 py-1.5">MAC</th>
                <th class="px-2.5 py-1.5">Mode</th>
                <th class="px-2.5 py-1.5 text-right">Enable</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="nic in hwStatus?.nics || []" :key="nic.name" class="puq-table-row">
                <td class="px-2.5 py-2 font-mono font-medium">{{ nic.name }}</td>
                <td class="px-2.5 py-2 font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ nic.mac || '—' }}</td>
                <td class="px-2.5 py-2 font-mono text-[11px]">{{ nic.supports_wol ? `wol=${nic.current_mode || 'd'}` : 'Unsupported' }}</td>
                <td class="px-2.5 py-2 text-right">
                  <input
                    type="checkbox"
                    :disabled="!nic.supports_wol"
                    :checked="hwDraft.wol_enabled_interfaces.includes(nic.name)"
                    @change="toggleWoLIface(nic.name)"
                  />
                </td>
              </tr>
              <tr v-if="(hwStatus?.nics.length ?? 0) === 0">
                <td colspan="4" class="px-2.5 py-3 text-center" style="color: var(--puq-text-muted);">No physical NICs found.</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- HDD Hibernation -->
        <div class="puq-card p-4 space-y-3">
          <div class="flex items-center gap-2 font-semibold">
            <HardDrive class="h-4 w-4 text-amber-500" />
            <span>HDD Hibernation (Spindown)</span>
          </div>
          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Configure idle standby timeouts for rotational HDDs via <code>hdparm -S</code>. FLASH (SSD/NVMe) drives and Boot USB are automatically excluded, and sensor polling never wakes sleeping drives.
          </p>
          <div class="grid gap-3 sm:grid-cols-2">
            <label class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">Internal HDD Spindown</span>
              <select v-model.number="hwDraft.internal_hdd_spindown_min" class="puq-select w-full px-2.5 py-1.5">
                <option v-for="opt in SPINDOWN_OPTIONS" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
              </select>
            </label>
            <label class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">External USB HDD Spindown</span>
              <select v-model.number="hwDraft.external_hdd_spindown_min" class="puq-select w-full px-2.5 py-1.5">
                <option v-for="opt in SPINDOWN_OPTIONS" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
              </select>
            </label>
          </div>
          <div v-if="hwStatus?.hibernation" class="flex flex-wrap gap-2 text-[11px] pt-1">
            <span class="puq-badge" style="background-color: var(--puq-bg-muted);">Internal HDDs: {{ hwStatus.hibernation.internal_eligible_hdd_count }}</span>
            <span class="puq-badge" style="background-color: var(--puq-bg-muted);">External HDDs: {{ hwStatus.hibernation.external_eligible_hdd_count }}</span>
            <span class="puq-badge bg-sky-500/15 text-sky-500">Protected FLASH: {{ hwStatus.hibernation.flash_protected_count }}</span>
            <span v-if="hwStatus.hibernation.active_sync_paused" class="puq-badge bg-amber-500/20 text-amber-500">Paused during RAID resync</span>
          </div>
        </div>
      </div>

      <!-- Power Recovery & Beep Control -->
      <div class="grid gap-4 lg:grid-cols-2">
        <div class="puq-card p-4 space-y-3">
          <div class="flex items-center justify-between">
            <span class="font-semibold">Power Recovery (AC Loss)</span>
            <span class="puq-badge" style="background-color: var(--puq-bg-muted);">
              {{ hwStatus?.power_recovery_supported ? hwStatus.power_recovery_backend : 'OS / BIOS' }}
            </span>
          </div>
          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Configure automatic power-on behavior after an unexpected AC power failure (applied via BMC/IPMI chassis policy when available).
          </p>
          <select v-model="hwDraft.power_recovery_mode" class="puq-select w-full px-2.5 py-1.5">
            <option value="last_state">Restore previous power state (Last State)</option>
            <option value="always_on">Always power on automatically</option>
            <option value="always_off">Stay powered off</option>
          </select>
        </div>

        <div v-if="hwDraft.beep" class="puq-card p-4 space-y-3">
          <div class="flex items-center justify-between">
            <span class="font-semibold">Beep Control (System Speaker)</span>
            <ActionButton size="xs" :loading="testingBeep" @click="triggerTestBeep">Test Beep</ActionButton>
          </div>
          <div class="grid grid-cols-2 gap-2 text-[11px]">
            <label class="flex items-center gap-2"><input v-model="hwDraft.beep.muted" type="checkbox" /><span>Mute all beeps</span></label>
            <label class="flex items-center gap-2"><input v-model="hwDraft.beep.system_boot" type="checkbox" :disabled="hwDraft.beep.muted" /><span>System boot ready</span></label>
            <label class="flex items-center gap-2"><input v-model="hwDraft.beep.storage_degraded" type="checkbox" :disabled="hwDraft.beep.muted" /><span>RAID / Storage degraded</span></label>
            <label class="flex items-center gap-2"><input v-model="hwDraft.beep.thermal_critical" type="checkbox" :disabled="hwDraft.beep.muted" /><span>Thermal critical</span></label>
            <label class="flex items-center gap-2"><input v-model="hwDraft.beep.ups_on_battery" type="checkbox" :disabled="hwDraft.beep.muted" /><span>UPS on battery</span></label>
          </div>
        </div>
      </div>

      <!-- Chassis LEDs -->
      <div class="puq-card p-4 space-y-3">
        <div class="font-semibold">Chassis &amp; Status LED Brightness</div>
        <div v-if="(hwStatus?.leds.length ?? 0) === 0" class="text-[11px]" style="color: var(--puq-text-muted);">
          No controllable chassis LEDs detected on this host.
        </div>
        <div v-else class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <div v-for="led in hwStatus?.leds || []" :key="led.id" class="puq-panel p-3 space-y-1.5">
            <div class="flex items-center justify-between">
              <span class="font-medium truncate">{{ led.name }}</span>
              <span class="font-mono text-[11px]">{{ hwDraft.led_brightness[led.id] ?? led.brightness }} / {{ led.max_brightness }}</span>
            </div>
            <input
              type="range"
              min="0"
              :max="led.max_brightness"
              :value="hwDraft.led_brightness[led.id] ?? led.brightness"
              class="w-full accent-[#0077e6]"
              @input="hwDraft.led_brightness[led.id] = Number(($event.target as HTMLInputElement).value)"
            />
          </div>
        </div>
      </div>

      <div class="flex justify-end gap-2">
        <ActionButton size="xs" @click="resetHardwarePower">Reset</ActionButton>
        <ActionButton size="xs" variant="primary" :loading="savingHW" @click="saveHardwarePower">Save &amp; Apply</ActionButton>
      </div>
    </template>

    <!-- TAB 3: POWER SCHEDULE -->
    <template v-else-if="activeTab === 'schedule' && hwDraft">
      <div class="puq-card p-4 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div class="font-semibold">Power Schedule (RTC Wake &amp; Safe Shutdown)</div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              RTC Wake Alarm: {{ hwStatus?.rtc_wake_supported ? 'Supported' : 'Not detected' }}
              <span v-if="hwStatus?.next_scheduled_wake"> · Next Wake: <span class="font-mono">{{ hwStatus.next_scheduled_wake }}</span></span>
            </div>
          </div>
          <div class="flex items-center gap-2">
            <select v-model="newSchedAction" class="puq-select px-2 py-1">
              <option value="startup">Startup (RTC Wake)</option>
              <option value="shutdown">Safe Shutdown</option>
              <option value="reboot">Reboot</option>
            </select>
            <input v-model="newSchedTime" type="time" class="puq-input px-2 py-1" />
            <ActionButton size="xs" @click="addPowerScheduleRule">Add Rule</ActionButton>
          </div>
        </div>
        <table class="w-full text-left">
          <thead class="puq-table-head text-[10px]">
            <tr>
              <th class="px-2.5 py-1.5">Enabled</th>
              <th class="px-2.5 py-1.5">Action</th>
              <th class="px-2.5 py-1.5">Time</th>
              <th class="px-2.5 py-1.5">Preflight Guard</th>
              <th class="px-2.5 py-1.5 text-right">Remove</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="rule in hwDraft.power_schedule || []" :key="rule.id" class="puq-table-row">
              <td class="px-2.5 py-2"><input v-model="rule.enabled" type="checkbox" /></td>
              <td class="px-2.5 py-2 uppercase font-semibold">{{ rule.action }}</td>
              <td class="px-2.5 py-2 font-mono">{{ String(rule.hour).padStart(2, '0') }}:{{ String(rule.minute).padStart(2, '0') }}</td>
              <td class="px-2.5 py-2"><label class="flex items-center gap-1.5"><input v-model="rule.check_critical_tasks" type="checkbox" /><span>Defer if scrub/backup active</span></label></td>
              <td class="px-2.5 py-2 text-right"><button type="button" class="text-rose-400 hover:underline cursor-pointer" @click="removePowerScheduleRule(rule.id)">Delete</button></td>
            </tr>
            <tr v-if="(hwDraft.power_schedule || []).length === 0">
              <td colspan="5" class="px-2.5 py-4 text-center" style="color: var(--puq-text-muted);">No power schedule rules configured.</td>
            </tr>
          </tbody>
        </table>
        <div class="flex justify-end gap-2">
          <ActionButton size="xs" variant="primary" :loading="savingHW" @click="saveHardwarePower">Save &amp; Apply</ActionButton>
        </div>
      </div>
    </template>

    <!-- TAB 4: UPS (NUT) -->
    <template v-else-if="activeTab === 'ups' && hwDraft && hwDraft.ups">
      <div class="grid gap-4 lg:grid-cols-2">
        <div class="puq-card p-4 space-y-3">
          <div class="font-semibold">Network UPS Tools (NUT) Configuration</div>
          <div class="grid gap-3 sm:grid-cols-2">
            <label class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">UPS Mode</span>
              <select v-model="hwDraft.ups.mode" class="puq-select w-full px-2.5 py-1.5" @change="hwDraft.ups.enabled = hwDraft.ups.mode !== 'disabled'">
                <option value="disabled">Disabled</option>
                <option value="usb_local">Local USB UPS (usbhid-ups)</option>
                <option value="net_client">Remote NUT Client (upsmon)</option>
                <option value="snmp">SNMP UPS (snmp-ups)</option>
              </select>
            </label>
            <label class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">UPS Identifier</span>
              <input v-model="hwDraft.ups.ups_name" type="text" class="puq-input w-full px-2.5 py-1.5 font-mono" />
            </label>
            <label v-if="hwDraft.ups.mode === 'net_client' || hwDraft.ups.mode === 'snmp'" class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">Remote Host / IP</span>
              <input v-model="hwDraft.ups.remote_host" type="text" placeholder="192.168.131.10" class="puq-input w-full px-2.5 py-1.5 font-mono" />
            </label>
            <label class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">Safe Mode Policy</span>
              <select v-model="hwDraft.ups.safe_mode_policy" class="puq-select w-full px-2.5 py-1.5">
                <option value="low_battery">When UPS reports Low Battery (LB)</option>
                <option value="time">After Wait Timer on Battery</option>
              </select>
            </label>
            <label v-if="hwDraft.ups.safe_mode_policy === 'time'" class="space-y-1">
              <span class="block" style="color: var(--puq-text-muted);">Wait Seconds</span>
              <input v-model.number="hwDraft.ups.safe_mode_wait_sec" type="number" min="30" class="puq-input w-full px-2.5 py-1.5" />
            </label>
          </div>
          <div class="flex flex-wrap gap-4 text-[11px]">
            <label class="flex items-center gap-2"><input v-model="hwDraft.ups.shutdown_ups_on_safe_mode" type="checkbox" /><span>Shut down UPS when NAS enters Safe Mode</span></label>
            <label class="flex items-center gap-2"><input v-model="hwDraft.ups.network_server_enabled" type="checkbox" /><span>Enable Network NUT Server (port 3493)</span></label>
          </div>
          <div class="flex justify-end gap-2">
            <ActionButton size="xs" variant="primary" :loading="savingHW" @click="saveHardwarePower">Save &amp; Apply</ActionButton>
          </div>
        </div>

        <div class="puq-card p-4 space-y-3">
          <div class="flex items-center justify-between">
            <span class="font-semibold">Live UPS Telemetry</span>
            <span class="puq-badge" :class="hwStatus?.ups_status?.connected ? 'bg-emerald-500/20 text-emerald-400' : 'bg-slate-500/20 text-slate-400'">
              {{ hwStatus?.ups_status?.connected ? hwStatus.ups_status.status || 'OL' : 'OFFLINE' }}
            </span>
          </div>
          <div class="grid grid-cols-2 gap-2 text-[11px]">
            <div><span style="color: var(--puq-text-muted);">Model:</span> <span class="font-medium">{{ hwStatus?.ups_status?.model || '—' }}</span></div>
            <div><span style="color: var(--puq-text-muted);">Battery:</span> <span class="font-mono">{{ hwStatus?.ups_status?.battery_charge_pct ?? '—' }}%</span></div>
            <div><span style="color: var(--puq-text-muted);">Runtime:</span> <span class="font-mono">{{ hwStatus?.ups_status?.runtime_sec ?? '—' }}s</span></div>
            <div><span style="color: var(--puq-text-muted);">Load:</span> <span class="font-mono">{{ hwStatus?.ups_status?.load_pct ?? '—' }}%</span></div>
          </div>
          <div v-if="hwStatus?.ups_status?.error" class="text-[11px] text-amber-400">{{ hwStatus.ups_status.error }}</div>
        </div>
      </div>
    </template>

    <!-- TAB 5: IPMI / BMC -->
    <template v-else-if="activeTab === 'ipmi'">
      <div v-if="!sensorsSnap?.ipmi_available" class="puq-card p-6 text-center space-y-1.5">
        <div class="font-semibold">No IPMI / BMC Controller Detected</div>
        <p class="text-[11px]" style="color: var(--puq-text-muted);">
          No local <code>/dev/ipmi0</code> device was found on this host. Enterprise SDR sensors and IPMI System Event Log are shown automatically on IPMI-capable servers.
        </p>
      </div>
      <template v-else>
        <div v-if="sensorsSnap.bmc" class="puq-card p-4 grid gap-3 sm:grid-cols-3 lg:grid-cols-6">
          <div><div class="text-[10px]" style="color: var(--puq-text-muted);">Manufacturer</div><div class="font-semibold">{{ sensorsSnap.bmc.manufacturer || '—' }}</div></div>
          <div><div class="text-[10px]" style="color: var(--puq-text-muted);">Product</div><div class="font-semibold">{{ sensorsSnap.bmc.product_name || '—' }}</div></div>
          <div><div class="text-[10px]" style="color: var(--puq-text-muted);">Firmware</div><div class="font-mono font-semibold">{{ sensorsSnap.bmc.firmware_version || '—' }}</div></div>
          <div><div class="text-[10px]" style="color: var(--puq-text-muted);">BMC IP</div><div class="font-mono font-semibold">{{ sensorsSnap.bmc.ip_address || '—' }}</div></div>
          <div><div class="text-[10px]" style="color: var(--puq-text-muted);">BMC MAC</div><div class="font-mono">{{ sensorsSnap.bmc.mac_address || '—' }}</div></div>
          <div><div class="text-[10px]" style="color: var(--puq-text-muted);">IP Source</div><div>{{ sensorsSnap.bmc.ip_source || '—' }}</div></div>
        </div>

        <div class="puq-card overflow-hidden">
          <div class="flex items-center justify-between px-4 py-2.5 border-b" style="border-color: var(--puq-border);">
            <span class="font-semibold">IPMI SDR Sensors</span>
            <input v-model="sdrFilter" type="text" placeholder="Filter SDR sensors..." class="puq-input px-2.5 py-1 w-52" />
          </div>
          <table class="w-full text-left">
            <thead class="puq-table-head text-[10px]">
              <tr>
                <th class="px-3 py-1.5">Sensor</th>
                <th class="px-3 py-1.5">Category</th>
                <th class="px-3 py-1.5">Reading</th>
                <th class="px-3 py-1.5">Status</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in filteredIPMISDR" :key="r.id" class="puq-table-row">
                <td class="px-3 py-1.5 font-medium">{{ r.name }}</td>
                <td class="px-3 py-1.5 font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ r.category }}</td>
                <td class="px-3 py-1.5 font-mono tabular-nums">{{ r.has_numeric ? `${r.value} ${r.unit}` : r.text_state }}</td>
                <td class="px-3 py-1.5 uppercase text-[10px] font-semibold">{{ r.status }}</td>
              </tr>
            </tbody>
          </table>
        </div>

        <div class="puq-card overflow-hidden">
          <div class="flex items-center justify-between px-4 py-2.5 border-b" style="border-color: var(--puq-border);">
            <span class="font-semibold">IPMI System Event Log (SEL)</span>
            <ActionButton size="xs" :loading="selLoading" @click="loadIPMISEL">
              <RefreshCw class="h-3.5 w-3.5" />
              <span>Refresh SEL</span>
            </ActionButton>
          </div>
          <table class="w-full text-left">
            <thead class="puq-table-head text-[10px]">
              <tr>
                <th class="px-3 py-1.5">ID</th>
                <th class="px-3 py-1.5">Timestamp</th>
                <th class="px-3 py-1.5">Sensor</th>
                <th class="px-3 py-1.5">Event</th>
                <th class="px-3 py-1.5">Severity</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="e in selEntries" :key="e.id" class="puq-table-row">
                <td class="px-3 py-1.5 font-mono">{{ e.id }}</td>
                <td class="px-3 py-1.5 font-mono text-[11px]">{{ e.timestamp }}</td>
                <td class="px-3 py-1.5 font-medium">{{ e.sensor }}</td>
                <td class="px-3 py-1.5">{{ e.message }}</td>
                <td class="px-3 py-1.5 uppercase text-[10px] font-semibold">{{ e.severity }}</td>
              </tr>
              <tr v-if="selEntries.length === 0">
                <td colspan="5" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">No SEL entries recorded.</td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>
    </template>

    <!-- Fail-Safe Settings Modal -->
    <PuqModal
      v-if="showFailSafeModal && fanDraft"
      :open="showFailSafeModal"
      title="Fan Controller Fail-Safe Settings"
      :busy="savingFans"
      busy-label="Saving Fail-Safe thresholds..."
      max-width="max-w-lg"
      @close="showFailSafeModal = false"
    >
      <div class="space-y-3 text-xs">
        <p style="color: var(--puq-text-muted);">
          If any temperature reaches critical limits or sensor reads fail consecutively, control immediately reverts to Hardware Auto (or 100%).
        </p>
        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span style="color: var(--puq-text-muted);">Emergency Action</span>
            <select v-model="fanDraft.failsafe.action" class="puq-select w-full px-2 py-1">
              <option value="hardware_auto">Restore Hardware Auto</option>
              <option value="full_100">Force 100% Full Speed</option>
            </select>
          </label>
          <label class="space-y-1">
            <span style="color: var(--puq-text-muted);">Max Read Failures</span>
            <input v-model.number="fanDraft.failsafe.max_read_failures" type="number" min="1" max="20" class="puq-input w-full px-2 py-1 font-mono" />
          </label>
          <label class="space-y-1"><span style="color: var(--puq-text-muted);">CPU Avg Crit (°C)</span><input v-model.number="fanDraft.failsafe.cpu_avg_crit_c" type="number" class="puq-input w-full px-2 py-1 font-mono" /></label>
          <label class="space-y-1"><span style="color: var(--puq-text-muted);">CPU Raw Peak Crit (°C)</span><input v-model.number="fanDraft.failsafe.cpu_raw_crit_c" type="number" class="puq-input w-full px-2 py-1 font-mono" /></label>
          <label class="space-y-1"><span style="color: var(--puq-text-muted);">CPU Recovery (°C)</span><input v-model.number="fanDraft.failsafe.cpu_recovery_c" type="number" class="puq-input w-full px-2 py-1 font-mono" /></label>
          <label class="space-y-1"><span style="color: var(--puq-text-muted);">Inlet Crit / Recov (°C)</span>
            <div class="flex gap-1.5">
              <input v-model.number="fanDraft.failsafe.inlet_crit_c" type="number" class="puq-input w-1/2 px-2 py-1 font-mono" />
              <input v-model.number="fanDraft.failsafe.inlet_recovery_c" type="number" class="puq-input w-1/2 px-2 py-1 font-mono" />
            </div>
          </label>
          <label class="space-y-1"><span style="color: var(--puq-text-muted);">Drive Crit / Recov (°C)</span>
            <div class="flex gap-1.5">
              <input v-model.number="fanDraft.failsafe.disk_crit_c" type="number" class="puq-input w-1/2 px-2 py-1 font-mono" />
              <input v-model.number="fanDraft.failsafe.disk_recovery_c" type="number" class="puq-input w-1/2 px-2 py-1 font-mono" />
            </div>
          </label>
          <label class="space-y-1"><span style="color: var(--puq-text-muted);">GPU Crit / Recov (°C)</span>
            <div class="flex gap-1.5">
              <input v-model.number="fanDraft.failsafe.gpu_crit_c" type="number" class="puq-input w-1/2 px-2 py-1 font-mono" />
              <input v-model.number="fanDraft.failsafe.gpu_recovery_c" type="number" class="puq-input w-1/2 px-2 py-1 font-mono" />
            </div>
          </label>
        </div>
      </div>
      <template #footer>
        <div class="flex justify-end gap-2">
          <ActionButton size="xs" :disabled="savingFans" @click="showFailSafeModal = false">Cancel</ActionButton>
          <ActionButton size="xs" variant="primary" :loading="savingFans" @click="saveFailSafeFromModal">Save &amp; Apply</ActionButton>
        </div>
      </template>
    </PuqModal>

    <!-- Add Heat Source Modal -->
    <PuqModal
      v-if="addRuleZoneId"
      :open="Boolean(addRuleZoneId)"
      title="Add Zone Heat Source"
      max-width="max-w-md"
      @close="addRuleZoneId = null"
    >
      <div class="space-y-3 text-xs">
        <label class="block space-y-1">
          <span style="color: var(--puq-text-muted);">Rule Label</span>
          <input v-model="newRuleLabel" type="text" class="puq-input w-full px-2.5 py-1.5" />
        </label>
        <label class="block space-y-1">
          <span style="color: var(--puq-text-muted);">Source Type</span>
          <select v-model="newRuleSourceType" class="puq-select w-full px-2.5 py-1.5">
            <option value="sensor">Single Sensor (Temperature or Power W)</option>
            <option value="all_internal_disks_max">All Internal Drives (Max)</option>
            <option value="disk_group_max">Selected Drives (Max)</option>
            <option value="all_gpus_max">All GPUs (Max)</option>
          </select>
        </label>
        <template v-if="newRuleSourceType === 'sensor'">
          <label class="block space-y-1">
            <span style="color: var(--puq-text-muted);">Primary Sensor</span>
            <select v-model="newRuleSensorId" class="puq-select w-full px-2.5 py-1.5">
              <option v-for="s in allNumericHeatSensors" :key="s.id" :value="s.id">{{ s.name }} ({{ s.id }})</option>
            </select>
          </label>
          <label class="block space-y-1">
            <span style="color: var(--puq-text-muted);">Fallback Sensor (optional)</span>
            <select v-model="newRuleFallbackId" class="puq-select w-full px-2.5 py-1.5">
              <option value="">None</option>
              <option v-for="s in allNumericHeatSensors" :key="`fb-${s.id}`" :value="s.id">{{ s.name }} ({{ s.id }})</option>
            </select>
          </label>
        </template>
        <div v-if="newRuleSourceType === 'disk_group_max'" class="space-y-1 max-h-40 overflow-y-auto border rounded-lg p-2" style="border-color: var(--puq-border);">
          <label v-for="d in driveSensors" :key="d.id" class="flex items-center gap-2 py-0.5 cursor-pointer">
            <input v-model="newRuleDiskIds" type="checkbox" :value="d.disk_id || d.id" />
            <span>{{ d.name }}</span>
          </label>
        </div>
        <label class="block space-y-1">
          <span style="color: var(--puq-text-muted);">Rolling Average Window (samples)</span>
          <input v-model.number="newRuleSmoothing" type="number" min="1" max="30" class="puq-input w-full px-2.5 py-1.5 font-mono" />
        </label>
      </div>
      <template #footer>
        <div class="flex justify-end gap-2">
          <ActionButton size="xs" @click="addRuleZoneId = null">Cancel</ActionButton>
          <ActionButton size="xs" variant="primary" @click="confirmAddRule">Add Rule</ActionButton>
        </div>
      </template>
    </PuqModal>
  </div>
</template>
