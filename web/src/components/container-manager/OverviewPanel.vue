<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  Activity, AlertTriangle, Box, CheckCircle2, Clock, Cpu, Database, FolderKanban,
  Gauge, HardDrive, HeartPulse, Image as ImageIcon, Layers, ListChecks, MemoryStick, Network, RefreshCw, Server, Timer, Wifi, XCircle,
} from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import { formatBps } from '../../composables/useContainerLiveStats'

const props = defineProps<{
  overview: any
  cpuHistory: number[]
  memHistory: number[]
  netRxHistory: number[]
  netTxHistory: number[]
  updatedAgo: string
  refreshing?: boolean
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  (e: 'navigate', section: string): void
  (e: 'open-project', project: { id?: string; name?: string }): void
  (e: 'open-container', container: { id: string; name: string }): void
  (e: 'open-task-monitor', tab?: string): void
}>()

const topMode = ref<'cpu' | 'memory'>('cpu')

function formatBytes(bytes: number): string {
  const n = Number(bytes || 0)
  if (!n || n <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(n) / Math.log(1024)))
  return `${(n / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function formatDuration(totalSeconds: number): string {
  const s = Math.max(0, Math.floor(Number(totalSeconds || 0)))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${s % 60}s`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h ${m % 60}m`
  const d = Math.floor(h / 24)
  return `${d}d ${h % 24}h`
}

function svgPolyline(vals: number[], maxVal = 100): string {
  if (!vals.length) return ''
  const w = 260
  const h = 56
  const step = w / Math.max(1, vals.length - 1)
  return vals
    .map((v, i) => {
      const clamped = Math.min(maxVal, Math.max(0, v))
      const y = h - (clamped / Math.max(1, maxVal)) * (h - 8) - 4
      return `${Math.round(i * step)},${Math.round(y)}`
    })
    .join(' ')
}

function timeAgo(iso?: string): string {
  if (!iso) return '—'
  const t = new Date(iso).getTime()
  if (!Number.isFinite(t)) return '—'
  const diff = Math.max(0, Math.round((Date.now() - t) / 1000))
  if (diff < 5) return 'just now'
  if (diff < 60) return `${diff}s ago`
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`
  return `${Math.floor(diff / 86400)}d ago`
}

const engine = computed(() => props.overview?.engine || {})
const engineState = computed(() => String(engine.value?.state || '').toLowerCase())
const engineRunning = computed(() => engineState.value === 'running')
const engineStarting = computed(() => engineState.value === 'starting' || engineState.value === 'awaiting_storage')
const engineTone = computed(() => {
  const s = String(engine.value?.state || '').toLowerCase()
  if (s === 'running') return 'bg-emerald-500/15 text-emerald-500'
  if (s === 'starting') return 'bg-sky-500/15 text-sky-500'
  if (s === 'awaiting_storage') return 'bg-amber-500/15 text-amber-500'
  if (s === 'error') return 'bg-rose-500/15 text-rose-500'
  return 'bg-slate-500/15 text-slate-400'
})

const telemetry = computed(() => props.overview?.telemetry || {})
const projectStats = computed(() => props.overview?.projects || {})
const containerStats = computed(() => props.overview?.containers || {})
const imageStats = computed(() => props.overview?.images || {})
const quotaStats = computed(() => props.overview?.quota_volumes || {})

const quotaPercent = computed(() => {
  const q = Number(quotaStats.value.quota_bytes || 0)
  if (q <= 0) return 0
  return Math.min(100, (Number(quotaStats.value.used_bytes || 0) / q) * 100)
})

const memoryPercent = computed(() => {
  const p = Number(telemetry.value.memory_percent || 0)
  return Math.min(100, Math.max(0, p))
})

const netMax = computed(() => Math.max(1, ...props.netRxHistory, ...props.netTxHistory) * 1.15)
const netChartPointsRx = computed(() => svgPolyline(props.netRxHistory, netMax.value))
const netChartPointsTx = computed(() => svgPolyline(props.netTxHistory, netMax.value))
const cpuChartPoints = computed(() => svgPolyline(props.cpuHistory, 100))
const memChartPoints = computed(() => svgPolyline(props.memHistory, 100))

const issues = computed<any[]>(() => props.overview?.issues || [])
const recentOperations = computed<any[]>(() => props.overview?.recent_operations || [])
const recentErrors = computed<any[]>(() => props.overview?.recent_errors || [])
const topContainers = computed<any[]>(() => {
  const list = topMode.value === 'cpu' ? props.overview?.top_containers : props.overview?.top_memory_containers
  return (list || []).slice(0, 6)
})

const healthChips = computed(() => {
  const c = containerStats.value
  const chips: Array<{ key: string; label: string; count: number; tone: string }> = [
    { key: 'healthy', label: 'Healthy', count: Number(c.healthy || 0), tone: 'text-emerald-500' },
    { key: 'unhealthy', label: 'Unhealthy', count: Number(c.unhealthy || 0), tone: 'text-rose-500' },
    { key: 'starting', label: 'Starting', count: Number(c.starting || 0), tone: 'text-sky-500' },
    { key: 'restarting', label: 'Restarting', count: Number(c.restarting || 0), tone: 'text-amber-500' },
    { key: 'paused', label: 'Paused', count: Number(c.paused || 0), tone: 'text-amber-500' },
    { key: 'dead', label: 'Dead', count: Number(c.dead || 0), tone: 'text-rose-500' },
    { key: 'stopped', label: 'Stopped', count: Number(c.stopped || 0), tone: 'opacity-70' },
  ]
  return chips.filter((ch) => ch.count > 0)
})

function opStatusTone(status: string): string {
  switch (String(status || '').toLowerCase()) {
    case 'completed':
      return 'bg-emerald-500/15 text-emerald-500'
    case 'failed':
      return 'bg-rose-500/15 text-rose-500'
    case 'cancelled':
      return 'bg-slate-500/15 text-slate-400'
    case 'running':
      return 'bg-sky-500/15 text-sky-500'
    case 'queued':
      return 'bg-amber-500/15 text-amber-500'
    default:
      return 'bg-slate-500/15 text-slate-400'
  }
}

function openIssue(issue: any) {
  if (issue.kind === 'project') {
    emit('open-project', { id: issue.project_id || issue.id, name: issue.name })
    return
  }
  emit('open-container', { id: issue.id, name: issue.name })
}

function openTopContainer(entry: any) {
  emit('open-container', { id: entry.id, name: entry.name })
}
</script>

<template>
  <div class="space-y-4">
    <!-- Header strip with live indicator -->
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex items-center gap-2 text-[11px]" style="color: var(--puq-text-muted);">
        <span class="relative flex h-2 w-2">
          <span class="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-60" />
          <span class="relative inline-flex h-2 w-2 rounded-full bg-emerald-500" />
        </span>
        <span class="font-medium text-emerald-500">Live</span>
        <span>·</span>
        <span>Updated {{ updatedAgo }}</span>
        <span v-if="overview.cached || overview.stale" class="px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-500 font-medium">Cached snapshot</span>
        <span v-if="overview.updated_at" class="hidden sm:inline">· {{ new Date(overview.updated_at).toLocaleTimeString() }}</span>
      </div>
      <button
        type="button"
        :disabled="refreshing"
        class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer disabled:opacity-50"
        style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
        @click="emit('refresh')"
      >
        <PuqLoader variant="spinner" v-if="refreshing" class="w-3.5 h-3.5" />
        <RefreshCw v-else class="w-3.5 h-3.5" />
        <span>{{ refreshing ? 'Refreshing...' : 'Refresh' }}</span>
      </button>
    </div>

    <!-- Core summary cards -->
    <div class="grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-4 gap-4">
      <!-- Docker Engine -->
      <div class="rounded-2xl border p-4 space-y-3 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 font-semibold">
            <Server class="w-4 h-4 text-sky-500" />
            <span>Docker Engine</span>
          </div>
          <span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-medium" :class="engineTone">
            <PuqLoader variant="spinner" v-if="engineStarting" class="w-3 h-3" />
            <span v-else class="w-1.5 h-1.5 rounded-full bg-current" />
            <span v-if="engineState === 'starting'">Starting · {{ formatDuration(engine.starting_seconds || 0) }}</span>
            <span v-else class="capitalize">{{ engine.state || 'unknown' }}</span>
          </span>
        </div>
        <div class="grid grid-cols-2 gap-x-3 gap-y-1.5 text-[11px]">
          <div>
            <div style="color: var(--puq-text-muted);">Version</div>
            <div class="font-mono font-semibold">{{ engine.version || '—' }}</div>
          </div>
          <div>
            <div style="color: var(--puq-text-muted);">Uptime</div>
            <div class="font-mono font-semibold">{{ engine.uptime_seconds ? formatDuration(engine.uptime_seconds) : '—' }}</div>
          </div>
          <div>
            <div style="color: var(--puq-text-muted);">Storage Driver</div>
            <div class="font-mono font-semibold truncate">{{ engine.storage_driver || '—' }}</div>
          </div>
          <div>
            <div style="color: var(--puq-text-muted);">Volume</div>
            <div class="font-mono font-semibold truncate" :title="engine.volume_name || ''">{{ engine.volume_name || '—' }}</div>
          </div>
        </div>
        <div v-if="engineStarting" class="rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1.5 text-[11px] text-sky-500 break-words">
          {{ engine.phase || 'Initializing Docker Engine...' }}
        </div>
        <div v-else-if="engine.last_error" class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-[11px] text-rose-500 break-words">
          {{ engine.last_error }}
        </div>
        <div v-if="!engineRunning && !engineStarting" class="flex items-center gap-1.5 text-[11px] text-amber-500">
          <AlertTriangle class="w-3.5 h-3.5 shrink-0" />
          <span>Container workloads are unavailable until the engine is running.</span>
        </div>
      </div>

      <!-- Projects -->
      <button
        type="button"
        class="text-left rounded-2xl border p-4 space-y-3 shadow-sm transition hover:border-sky-500/50 cursor-pointer"
        style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"
        @click="emit('navigate', 'project')"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 font-semibold">
            <FolderKanban class="w-4 h-4 text-sky-500" />
            <span>Compose Projects</span>
          </div>
          <span class="text-2xl font-bold leading-none">{{ projectStats.total || 0 }}</span>
        </div>
        <div class="grid grid-cols-2 gap-1.5 text-[11px]">
          <span class="inline-flex items-center gap-1.5 text-emerald-500"><span class="w-1.5 h-1.5 rounded-full bg-emerald-500" />Running {{ projectStats.running || 0 }}</span>
          <span class="inline-flex items-center gap-1.5 text-amber-500"><span class="w-1.5 h-1.5 rounded-full bg-amber-500" />Partial {{ projectStats.partial || 0 }}</span>
          <span class="inline-flex items-center gap-1.5" style="color: var(--puq-text-muted);"><span class="w-1.5 h-1.5 rounded-full bg-slate-400" />Stopped {{ projectStats.stopped || 0 }}</span>
          <span class="inline-flex items-center gap-1.5 text-rose-500"><span class="w-1.5 h-1.5 rounded-full bg-rose-500" />Error {{ projectStats.error || 0 }}</span>
        </div>
        <div class="h-1.5 w-full rounded-full overflow-hidden flex" style="background-color: var(--puq-bg-muted);">
          <div v-if="projectStats.running" class="h-full bg-emerald-500" :style="{ width: `${((projectStats.running || 0) / Math.max(1, projectStats.total || 1)) * 100}%` }" />
          <div v-if="projectStats.partial" class="h-full bg-amber-500" :style="{ width: `${((projectStats.partial || 0) / Math.max(1, projectStats.total || 1)) * 100}%` }" />
          <div v-if="projectStats.error" class="h-full bg-rose-500" :style="{ width: `${((projectStats.error || 0) / Math.max(1, projectStats.total || 1)) * 100}%` }" />
        </div>
      </button>

      <!-- Containers -->
      <button
        type="button"
        class="text-left rounded-2xl border p-4 space-y-3 shadow-sm transition hover:border-sky-500/50 cursor-pointer"
        style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"
        @click="emit('navigate', 'container')"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 font-semibold">
            <Box class="w-4 h-4 text-sky-500" />
            <span>User Containers</span>
          </div>
          <span class="text-2xl font-bold leading-none">{{ containerStats.total || 0 }}</span>
        </div>
        <div class="flex flex-wrap gap-1.5 text-[10px]">
          <span class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded-full bg-sky-500/10 text-sky-500">
            <Activity class="w-3 h-3" />Running {{ containerStats.running || 0 }}
          </span>
          <span v-for="chip in healthChips" :key="chip.key" class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded-full" :class="chip.tone" style="background-color: var(--puq-bg-muted);">
            <HeartPulse v-if="chip.key === 'healthy' || chip.key === 'unhealthy'" class="w-3 h-3" />
            <span>{{ chip.label }} {{ chip.count }}</span>
          </span>
          <span v-if="healthChips.length === 0" class="text-[11px]" style="color: var(--puq-text-muted);">No running containers</span>
        </div>
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          {{ containerStats.no_health || 0 }} without healthcheck
        </div>
      </button>

      <!-- Images -->
      <button
        type="button"
        class="text-left rounded-2xl border p-4 space-y-3 shadow-sm transition hover:border-sky-500/50 cursor-pointer"
        style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"
        @click="emit('navigate', 'image')"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 font-semibold">
            <ImageIcon class="w-4 h-4 text-sky-500" />
            <span>Images</span>
          </div>
          <span class="text-2xl font-bold leading-none">{{ imageStats.count || 0 }}</span>
        </div>
        <div class="space-y-1 text-[11px]">
          <div class="flex justify-between gap-2">
            <span style="color: var(--puq-text-muted);">Total size</span>
            <span class="font-mono font-semibold">{{ formatBytes(imageStats.size_bytes || 0) }}</span>
          </div>
          <div class="flex justify-between gap-2">
            <span style="color: var(--puq-text-muted);">Unused images</span>
            <span class="font-mono font-semibold" :class="(imageStats.unused_count || 0) > 0 ? 'text-amber-500' : ''">
              {{ imageStats.unused_count || 0 }} · {{ formatBytes(imageStats.unused_size_bytes || 0) }}
            </span>
          </div>
        </div>
        <div class="inline-flex items-center gap-1 text-[11px] text-sky-500">
          <Layers class="w-3 h-3" /> Manage images
        </div>
      </button>
    </div>

    <!-- Telemetry cards -->
    <div class="grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-5 gap-4">
      <!-- CPU -->
      <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between gap-2">
          <span class="inline-flex items-center gap-1.5 font-semibold"><Cpu class="w-4 h-4 text-sky-500" />CPU</span>
          <span class="font-mono text-sm font-bold text-sky-500">{{ Number(telemetry.cpu_percent || 0).toFixed(1) }}%</span>
        </div>
        <svg viewBox="0 0 260 56" class="w-full h-14" preserveAspectRatio="none">
          <polyline fill="none" stroke="#38bdf8" stroke-width="2" :points="cpuChartPoints" />
        </svg>
        <div class="flex justify-between text-[10px]" style="color: var(--puq-text-muted);">
          <span>All running containers</span>
          <span>{{ cpuHistory.length }} samples</span>
        </div>
      </div>

      <!-- Memory -->
      <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between gap-2">
          <span class="inline-flex items-center gap-1.5 font-semibold"><MemoryStick class="w-4 h-4 text-emerald-500" />Memory</span>
          <span class="font-mono text-sm font-bold text-emerald-500">{{ formatBytes(telemetry.memory_used || 0) }}</span>
        </div>
        <svg viewBox="0 0 260 56" class="w-full h-14" preserveAspectRatio="none">
          <polyline fill="none" stroke="#34d399" stroke-width="2" :points="memChartPoints" />
        </svg>
        <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
          <div class="h-full bg-emerald-500 transition-all" :style="{ width: `${memoryPercent}%` }" />
        </div>
        <div class="flex justify-between text-[10px] font-mono" style="color: var(--puq-text-muted);">
          <span>{{ memoryPercent.toFixed(1) }}%</span>
          <span>limit {{ formatBytes(telemetry.memory_limit || 0) }}</span>
        </div>
      </div>

      <!-- Network -->
      <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between gap-2">
          <span class="inline-flex items-center gap-1.5 font-semibold"><Network class="w-4 h-4 text-indigo-400" />Network</span>
          <span class="font-mono text-[11px] text-indigo-400">RX / TX</span>
        </div>
        <svg viewBox="0 0 260 56" class="w-full h-14" preserveAspectRatio="none">
          <polyline fill="none" stroke="#818cf8" stroke-width="2" :points="netChartPointsRx" />
          <polyline fill="none" stroke="#f472b6" stroke-width="1.5" stroke-dasharray="4 3" :points="netChartPointsTx" />
        </svg>
        <div class="grid grid-cols-2 gap-2 text-[10px]">
          <div>
            <div style="color: var(--puq-text-muted);">↓ RX</div>
            <div class="font-mono font-semibold text-indigo-400">{{ formatBps(telemetry.net_rx_bps || 0) }}</div>
            <div class="font-mono" style="color: var(--puq-text-subtle);">{{ formatBytes(telemetry.net_rx_bytes || 0) }} total</div>
          </div>
          <div>
            <div style="color: var(--puq-text-muted);">↑ TX</div>
            <div class="font-mono font-semibold text-pink-400">{{ formatBps(telemetry.net_tx_bps || 0) }}</div>
            <div class="font-mono" style="color: var(--puq-text-subtle);">{{ formatBytes(telemetry.net_tx_bytes || 0) }} total</div>
          </div>
        </div>
      </div>

      <!-- Block I/O -->
      <div class="rounded-2xl border p-4 space-y-2 shadow-sm" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between gap-2">
          <span class="inline-flex items-center gap-1.5 font-semibold"><Database class="w-4 h-4 text-amber-500" />Block I/O</span>
          <span class="font-mono text-[11px] text-amber-500">R / W</span>
        </div>
        <div class="space-y-2 pt-1">
          <div>
            <div class="flex justify-between text-[10px]">
              <span style="color: var(--puq-text-muted);">Read</span>
              <span class="font-mono font-semibold text-amber-500">{{ formatBps(telemetry.block_read_bps || 0) }}</span>
            </div>
            <div class="font-mono text-[10px]" style="color: var(--puq-text-subtle);">{{ formatBytes(telemetry.block_read || 0) }} total</div>
          </div>
          <div class="h-px" style="background-color: var(--puq-border);" />
          <div>
            <div class="flex justify-between text-[10px]">
              <span style="color: var(--puq-text-muted);">Write</span>
              <span class="font-mono font-semibold text-orange-400">{{ formatBps(telemetry.block_write_bps || 0) }}</span>
            </div>
            <div class="font-mono text-[10px]" style="color: var(--puq-text-subtle);">{{ formatBytes(telemetry.block_write || 0) }} total</div>
          </div>
        </div>
        <div class="text-[10px]" style="color: var(--puq-text-muted);">Aggregated over running containers</div>
      </div>

      <!-- Quota Volumes -->
      <button
        type="button"
        class="text-left rounded-2xl border p-4 space-y-2 shadow-sm transition hover:border-sky-500/50 cursor-pointer"
        style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"
        @click="emit('navigate', 'quota-volumes')"
      >
        <div class="flex items-center justify-between gap-2">
          <span class="inline-flex items-center gap-1.5 font-semibold"><HardDrive class="w-4 h-4 text-sky-500" />Quota Volumes</span>
          <span class="font-mono text-sm font-bold">{{ quotaStats.count || 0 }}</span>
        </div>
        <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
          <div class="h-full transition-all" :class="quotaPercent >= 90 ? 'bg-rose-500' : quotaPercent >= 75 ? 'bg-amber-500' : 'bg-sky-500'" :style="{ width: `${quotaPercent}%` }" />
        </div>
        <div class="flex justify-between text-[10px] font-mono" style="color: var(--puq-text-muted);">
          <span>{{ formatBytes(quotaStats.used_bytes || 0) }} used</span>
          <span>of {{ formatBytes(quotaStats.quota_bytes || 0) }}</span>
        </div>
        <div class="text-[10px]" style="color: var(--puq-text-muted);">{{ quotaStats.mounted || 0 }} mounted · {{ Number(quotaPercent).toFixed(1) }}%</div>
      </button>
    </div>

    <!-- Issues and top containers -->
    <div class="grid grid-cols-1 xl:grid-cols-2 gap-4">
      <!-- Attention required -->
      <div class="rounded-2xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-4 py-3 border-b flex items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold">
            <AlertTriangle class="w-4 h-4" :class="issues.length ? 'text-amber-500' : 'text-emerald-500'" />
            <span>Attention Required</span>
            <span class="px-1.5 py-0.5 rounded-full text-[10px]" :class="issues.length ? 'bg-amber-500/15 text-amber-500' : 'bg-emerald-500/15 text-emerald-500'">{{ issues.length }}</span>
          </div>
          <span class="text-[10px]" style="color: var(--puq-text-muted);">Click to inspect</span>
        </div>
        <div v-if="issues.length === 0" class="px-4 py-8 text-center space-y-2">
          <CheckCircle2 class="w-8 h-8 mx-auto text-emerald-500" />
          <div class="font-semibold text-emerald-500">All systems nominal</div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">No unhealthy, restarting, dead or failed containers/projects.</div>
        </div>
        <div v-else class="divide-y max-h-72 overflow-y-auto" style="border-color: var(--puq-border);">
          <button
            v-for="(issue, idx) in issues"
            :key="`${issue.kind}-${issue.id || idx}`"
            type="button"
            class="w-full text-left px-4 py-2.5 flex items-start gap-2.5 hover:bg-sky-500/5 cursor-pointer transition"
            style="border-color: var(--puq-border);"
            @click="openIssue(issue)"
          >
            <XCircle v-if="issue.status === 'unhealthy' || issue.status === 'dead' || issue.status === 'error' || issue.status === 'exited'" class="w-4 h-4 mt-0.5 shrink-0 text-rose-500" />
            <AlertTriangle v-else class="w-4 h-4 mt-0.5 shrink-0 text-amber-500" />
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <span class="font-semibold truncate">{{ issue.name }}</span>
                <span class="px-1.5 py-0.5 rounded text-[10px] uppercase" :class="issue.kind === 'project' ? 'bg-sky-500/15 text-sky-500' : 'bg-amber-500/15 text-amber-500'">{{ issue.kind }}</span>
                <span v-if="issue.project && issue.kind === 'container'" class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ issue.project }}</span>
              </div>
              <div class="text-[11px] mt-0.5 truncate" :title="issue.message">{{ issue.message }}</div>
            </div>
            <span class="text-[10px] shrink-0 mt-0.5" style="color: var(--puq-text-subtle);">{{ issue.status }}</span>
          </button>
        </div>
      </div>

      <!-- Top containers -->
      <div class="rounded-2xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-4 py-3 border-b flex items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold">
            <Gauge class="w-4 h-4 text-sky-500" />
            <span>Top Containers</span>
          </div>
          <div class="flex rounded-lg border overflow-hidden text-[11px]" style="border-color: var(--puq-border-strong);">
            <button type="button" class="px-2 py-0.5 cursor-pointer" :class="topMode === 'cpu' ? 'bg-sky-500/20 text-sky-500 font-semibold' : ''" @click="topMode = 'cpu'">CPU</button>
            <button type="button" class="px-2 py-0.5 cursor-pointer border-l" :class="topMode === 'memory' ? 'bg-emerald-500/20 text-emerald-500 font-semibold' : ''" style="border-color: var(--puq-border-strong);" @click="topMode = 'memory'">Memory</button>
          </div>
        </div>
        <div v-if="topContainers.length === 0" class="px-4 py-8 text-center text-[11px]" style="color: var(--puq-text-muted);">No running containers.</div>
        <div v-else class="divide-y" style="border-color: var(--puq-border);">
          <button
            v-for="entry in topContainers"
            :key="entry.id"
            type="button"
            class="w-full text-left px-4 py-2.5 flex items-center gap-3 hover:bg-sky-500/5 cursor-pointer transition"
            style="border-color: var(--puq-border);"
            @click="openTopContainer(entry)"
          >
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1.5">
                <span class="font-semibold truncate">{{ entry.name }}</span>
                <span v-if="entry.effective_status" class="px-1.5 py-0.5 rounded-full text-[10px]" :class="entry.effective_status === 'healthy' || entry.effective_status === 'running' ? 'bg-emerald-500/15 text-emerald-500' : entry.effective_status === 'unhealthy' ? 'bg-rose-500/15 text-rose-500' : 'bg-amber-500/15 text-amber-500'">{{ entry.effective_status }}</span>
              </div>
              <div v-if="entry.project" class="font-mono text-[10px] truncate" style="color: var(--puq-text-muted);">{{ entry.project }}<span v-if="entry.service"> · {{ entry.service }}</span></div>
              <div v-if="topMode === 'cpu'" class="mt-1.5 h-1 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                <div class="h-full bg-sky-500" :style="{ width: `${Math.min(100, Number(entry.cpu_percent || 0))}%` }" />
              </div>
              <div v-else class="mt-1.5 h-1 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                <div class="h-full bg-emerald-500" :style="{ width: `${Math.min(100, Number(entry.memory_percent || 0))}%` }" />
              </div>
            </div>
            <div class="text-right shrink-0">
              <template v-if="topMode === 'cpu'">
                <div class="font-mono text-sm font-bold text-sky-500">{{ Number(entry.cpu_percent || 0).toFixed(1) }}%</div>
                <div class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ formatBytes(entry.memory_used || 0) }} RAM</div>
              </template>
              <template v-else>
                <div class="font-mono text-sm font-bold text-emerald-500">{{ formatBytes(entry.memory_used || 0) }}</div>
                <div class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ Number(entry.memory_percent || 0).toFixed(1) }}% · {{ Number(entry.cpu_percent || 0).toFixed(1) }}% CPU</div>
              </template>
            </div>
          </button>
        </div>
      </div>
    </div>

    <!-- Recent operations and errors -->
    <div class="grid grid-cols-1 xl:grid-cols-2 gap-4">
      <div class="rounded-2xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-4 py-3 border-b flex items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold">
            <ListChecks class="w-4 h-4 text-sky-500" />
            <span>Recent Operations</span>
          </div>
          <button type="button" class="inline-flex items-center gap-1 text-[11px] text-sky-500 hover:underline cursor-pointer" @click="emit('open-task-monitor', 'active')">
            <Timer class="w-3 h-3" /> Task Monitor
          </button>
        </div>
        <div v-if="recentOperations.length === 0" class="px-4 py-8 text-center text-[11px]" style="color: var(--puq-text-muted);">No recent background operations.</div>
        <div v-else class="divide-y max-h-72 overflow-y-auto" style="border-color: var(--puq-border);">
          <div v-for="op in recentOperations" :key="op.id" class="px-4 py-2.5 space-y-1.5" style="border-color: var(--puq-border);">
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-2 min-w-0">
                <PuqLoader variant="spinner" v-if="op.status === 'running' || op.status === 'queued'" class="w-3.5 h-3.5 shrink-0" />
                <CheckCircle2 v-else-if="op.status === 'completed'" class="w-3.5 h-3.5 text-emerald-500 shrink-0" />
                <XCircle v-else-if="op.status === 'failed'" class="w-3.5 h-3.5 text-rose-500 shrink-0" />
                <Clock v-else class="w-3.5 h-3.5 shrink-0" style="color: var(--puq-text-muted);" />
                <span class="font-semibold truncate">{{ op.title || `${op.kind} ${op.action}` }}</span>
              </div>
              <span class="px-1.5 py-0.5 rounded-full text-[10px] font-medium shrink-0" :class="opStatusTone(op.status)">{{ op.status }}</span>
            </div>
            <div v-if="op.status === 'running' || op.status === 'queued'" class="h-1 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
              <div class="h-full bg-sky-500 transition-all" :style="{ width: `${Math.min(100, Math.max(2, Number(op.percent || 0)))}%` }" />
            </div>
            <div class="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[10px]" style="color: var(--puq-text-muted);">
              <span>{{ timeAgo(op.started_at) }}</span>
              <span v-if="op.project_name" class="font-mono">{{ op.project_name }}</span>
              <span v-if="op.actor">by {{ op.actor }}</span>
              <span v-if="op.error" class="text-rose-500 truncate">{{ op.error }}</span>
              <span v-else-if="op.result_summary" class="truncate">{{ op.result_summary }}</span>
            </div>
          </div>
        </div>
      </div>

      <div class="rounded-2xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-4 py-3 border-b flex items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <div class="flex items-center gap-2 font-semibold">
            <AlertTriangle class="w-4 h-4 text-amber-500" />
            <span>Recent Warnings &amp; Errors</span>
          </div>
          <button type="button" class="inline-flex items-center gap-1 text-[11px] text-sky-500 hover:underline cursor-pointer" @click="emit('navigate', 'log')">
            <Wifi class="w-3 h-3" /> Audit Log
          </button>
        </div>
        <div v-if="recentErrors.length === 0" class="px-4 py-8 text-center text-[11px]" style="color: var(--puq-text-muted);">No warnings or errors recorded.</div>
        <div v-else class="divide-y max-h-72 overflow-y-auto" style="border-color: var(--puq-border);">
          <div v-for="entry in recentErrors" :key="entry.id" class="px-4 py-2.5 space-y-1">
            <div class="flex items-center gap-2">
              <span class="px-1.5 py-0.5 rounded text-[10px] font-semibold shrink-0" :class="entry.level === 'ERROR' ? 'bg-rose-500/15 text-rose-500' : 'bg-amber-500/15 text-amber-500'">{{ entry.level }}</span>
              <span v-if="entry.project" class="font-mono text-[10px] text-sky-500 truncate">{{ entry.project }}</span>
              <span class="ml-auto text-[10px] shrink-0" style="color: var(--puq-text-subtle);">{{ timeAgo(entry.time) }}</span>
            </div>
            <div class="text-[11px] break-words">{{ entry.event }}</div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
