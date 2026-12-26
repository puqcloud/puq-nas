<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Activity, Trash2 } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import PuqConfirmModal from '../PuqConfirmModal.vue'
import { pushSuccess } from '../../desktop/useToastStore'
import type { VMMetricPoint, VMMetricsResponse } from '../../desktop/vmmTypes'

const props = defineProps<{
  vmUuid: string
  vmName: string
  isAdmin: boolean
  statsMode?: string
}>()

const emit = defineEmits<{
  (e: 'update-stats-mode', mode: 'inherit' | 'enabled' | 'disabled'): void
}>()

type Timeframe = 'hour' | 'day' | 'week' | 'month' | 'year'
type Aggregation = 'avg' | 'max'

const timeframe = ref<Timeframe>('hour')
const aggregation = ref<Aggregation>('avg')
const metricsData = ref<VMMetricsResponse | null>(null)
const loading = ref(false)
const clearing = ref(false)
const confirmClearOpen = ref(false)
const errMsg = ref('')
const hoverIdx = ref<number | null>(null)
const hoverChartKey = ref<string | null>(null)
const chartWidths = ref<Record<string, number>>({})
const chartElMap = new Map<string, HTMLElement>()
let chartResizeObserver: ResizeObserver | null = null

function bindChartContainer(chartId: string, el: unknown) {
  const htmlEl = el as HTMLElement | null
  const prev = chartElMap.get(chartId)
  if (prev === htmlEl) return
  if (prev && chartResizeObserver) {
    chartResizeObserver.unobserve(prev)
  }
  if (!htmlEl) {
    chartElMap.delete(chartId)
    return
  }
  chartElMap.set(chartId, htmlEl)
  const w = Math.round(htmlEl.clientWidth)
  if (w > 0 && chartWidths.value[chartId] !== w) {
    chartWidths.value = { ...chartWidths.value, [chartId]: w }
  }
  if (chartResizeObserver) {
    chartResizeObserver.observe(htmlEl)
  }
}

let pollTimer: number | null = null

const TIMEFRAMES: Array<{ id: Timeframe; label: string }> = [
  { id: 'hour', label: 'Hour' },
  { id: 'day', label: 'Day' },
  { id: 'week', label: 'Week' },
  { id: 'month', label: 'Month' },
  { id: 'year', label: 'Year' },
]

async function fetchMetrics(silent = false) {
  if (!props.vmUuid) return
  if (!silent) loading.value = true
  try {
    const res = await fetch(
      `/api/v1/vms/${encodeURIComponent(props.vmUuid)}/metrics?timeframe=${encodeURIComponent(timeframe.value)}`,
      { credentials: 'include', cache: 'no-store' },
    )
    if (!res.ok) {
      const body = await res.json().catch(() => ({}))
      throw new Error(body.error || `HTTP ${res.status}`)
    }
    metricsData.value = (await res.json()) as VMMetricsResponse
    errMsg.value = ''
  } catch (err) {
    if (!silent) {
      errMsg.value = err instanceof Error ? err.message : 'Failed to load VM metrics'
    }
  } finally {
    loading.value = false
  }
}

async function clearMetrics() {
  if (clearing.value) return
  clearing.value = true
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/metrics`, {
      method: 'DELETE',
      credentials: 'include',
    })
    if (!res.ok) {
      const body = await res.json().catch(() => ({}))
      throw new Error(body.error || `HTTP ${res.status}`)
    }
    confirmClearOpen.value = false
    if (metricsData.value) {
      metricsData.value = { ...metricsData.value, points: [] }
    }
    pushSuccess(`Cleared historical statistics for "${props.vmName}".`, 'VM Telemetry')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Clear failed'
  } finally {
    clearing.value = false
  }
}

const points = computed<VMMetricPoint[]>(() => metricsData.value?.points || [])
const effectiveMode = computed(() => (props.statsMode || metricsData.value?.stats_mode || 'inherit') as 'inherit' | 'enabled' | 'disabled')
const isCollecting = computed(() => {
  if (effectiveMode.value === 'enabled') return true
  if (effectiveMode.value === 'disabled') return false
  return metricsData.value ? metricsData.value.global_enabled : true
})

function formatBytesVal(b: number): string {
  if (!b || b <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let i = 0
  let v = b
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function formatRateVal(bps: number): string {
  if (!bps || bps <= 0) return '0 B/s'
  const units = ['B/s', 'KiB/s', 'MiB/s', 'GiB/s']
  let i = 0
  let v = bps
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function formatIOPSVal(v: number): string {
  if (!v || v <= 0) return '0'
  if (v >= 1000) return `${(v / 1000).toFixed(1)}k`
  return `${Math.round(v)}`
}

function formatTimestamp(tsSec: number): string {
  const d = new Date(tsSec * 1000)
  if (timeframe.value === 'hour' || timeframe.value === 'day') {
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  }
  if (timeframe.value === 'week') {
    return d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' + d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  }
  return d.toLocaleDateString([], { month: 'short', day: 'numeric' })
}

function formatFullTime(tsSec: number): string {
  return new Date(tsSec * 1000).toLocaleString()
}

interface ChartSeries {
  key: string
  label: string
  color: string
  values: number[]
}

interface ChartSpec {
  id: string
  title: string
  unitType: 'pct' | 'bytes' | 'rate' | 'iops'
  fullWidth?: boolean
  fixedMax?: number
  series: ChartSeries[]
}

const charts = computed<ChartSpec[]>(() => {
  const pts = points.value
  const isMax = aggregation.value === 'max'
  return [
    {
      id: 'cpu',
      title: 'CPU Usage',
      unitType: 'pct',
      fixedMax: 100,
      series: [
        {
          key: 'cpu',
          label: isMax ? 'CPU Max' : 'CPU Avg',
          color: '#0077e6',
          values: pts.map((p) => (isMax ? p.cpu_max : p.cpu_avg)),
        },
      ],
    },
    {
      id: 'mem',
      title: 'Memory Usage',
      unitType: 'bytes',
      series: [
        {
          key: 'mem_limit',
          label: 'Allocated',
          color: '#64748b',
          values: pts.map((p) => p.mem_limit),
        },
        {
          key: 'mem_used',
          label: isMax ? 'Used Max' : 'Used Avg',
          color: '#10b981',
          values: pts.map((p) => (isMax ? p.mem_used_max : p.mem_used_avg)),
        },
      ],
    },
    {
      id: 'disk_bw',
      title: 'Disk Throughput',
      unitType: 'rate',
      series: [
        {
          key: 'disk_r',
          label: 'Read',
          color: '#0ea5e9',
          values: pts.map((p) => (isMax ? p.disk_read_max : p.disk_read_avg)),
        },
        {
          key: 'disk_w',
          label: 'Write',
          color: '#f59e0b',
          values: pts.map((p) => (isMax ? p.disk_write_max : p.disk_write_avg)),
        },
      ],
    },
    {
      id: 'disk_iops',
      title: 'Disk IOPS',
      unitType: 'iops',
      series: [
        {
          key: 'iops_r',
          label: 'Read IOPS',
          color: '#8b5cf6',
          values: pts.map((p) => (isMax ? p.disk_read_iops_max : p.disk_read_iops_avg)),
        },
        {
          key: 'iops_w',
          label: 'Write IOPS',
          color: '#ec4899',
          values: pts.map((p) => (isMax ? p.disk_write_iops_max : p.disk_write_iops_avg)),
        },
      ],
    },
    {
      id: 'net',
      title: 'Network Traffic',
      unitType: 'rate',
      fullWidth: true,
      series: [
        {
          key: 'net_rx',
          label: 'Incoming (RX)',
          color: '#10b981',
          values: pts.map((p) => (isMax ? p.net_rx_max : p.net_rx_avg)),
        },
        {
          key: 'net_tx',
          label: 'Outgoing (TX)',
          color: '#0077e6',
          values: pts.map((p) => (isMax ? p.net_tx_max : p.net_tx_avg)),
        },
      ],
    },
  ]
})

const SVG_H = 156
const PAD_L = 50
const PAD_R = 12
const PAD_T = 10
const PAD_B = 22
const PLOT_H = SVG_H - PAD_T - PAD_B

function svgWidthFor(chart: ChartSpec): number {
  const measured = chartWidths.value[chart.id]
  if (measured && measured > 0) return Math.max(320, measured)
  return chart.fullWidth ? 920 : 480
}

function plotWidthFor(chart: ChartSpec): number {
  return Math.max(120, svgWidthFor(chart) - PAD_L - PAD_R)
}

interface XTick {
  x: number
  label: string
  anchor: 'start' | 'middle' | 'end'
}

function xTicksFor(chart: ChartSpec): XTick[] {
  const pts = points.value
  const n = pts.length
  if (n === 0) return []
  const plotW = plotWidthFor(chart)
  const ticks: XTick[] = [{ x: PAD_L, label: formatTimestamp(pts[0].ts), anchor: 'start' }]
  if (n > 2 && plotW >= 320) {
    const mid = Math.floor(n / 2)
    ticks.push({ x: PAD_L + plotW / 2, label: formatTimestamp(pts[mid].ts), anchor: 'middle' })
  }
  if (n > 1) {
    ticks.push({ x: PAD_L + plotW, label: formatTimestamp(pts[n - 1].ts), anchor: 'end' })
  }
  return ticks
}

function chartMax(spec: ChartSpec): number {
  if (spec.fixedMax) return spec.fixedMax
  let peak = 0
  for (const s of spec.series) {
    for (const v of s.values) {
      if (v > peak) peak = v
    }
  }
  if (peak <= 0) {
    if (spec.unitType === 'iops') return 100
    if (spec.unitType === 'bytes') return 512 * 1024 * 1024
    return 1024 * 1024
  }
  return peak * 1.15
}

function formatAxisTick(val: number, unitType: ChartSpec['unitType']): string {
  switch (unitType) {
    case 'pct':
      return `${Math.round(val)}%`
    case 'bytes':
      return formatBytesVal(val)
    case 'rate':
      return formatRateVal(val)
    case 'iops':
      return formatIOPSVal(val)
  }
}

function buildPaths(values: number[], maxVal: number, plotW: number): { line: string; area: string } {
  if (values.length === 0) return { line: '', area: '' }
  const cap = Math.max(1e-6, maxVal)
  const n = values.length
  const coords = values.map((v, i) => {
    const x = n === 1 ? PAD_L + plotW / 2 : PAD_L + (i / (n - 1)) * plotW
    const ratio = Math.min(1, Math.max(0, v / cap))
    const y = PAD_T + PLOT_H - ratio * PLOT_H
    return { x: Number(x.toFixed(1)), y: Number(y.toFixed(1)) }
  })
  const line = coords.map((c, idx) => `${idx === 0 ? 'M' : 'L'}${c.x},${c.y}`).join(' ')
  const baseY = PAD_T + PLOT_H
  const area = `${line} L${coords[coords.length - 1].x},${baseY} L${coords[0].x},${baseY} Z`
  return { line, area }
}

function onChartMouseMove(chart: ChartSpec, evt: MouseEvent) {
  const n = points.value.length
  if (n === 0) return
  const svg = evt.currentTarget as SVGSVGElement | null
  if (!svg) return
  const rect = svg.getBoundingClientRect()
  if (rect.width <= 0) return
  const svgW = svgWidthFor(chart)
  const plotW = plotWidthFor(chart)
  const relX = ((evt.clientX - rect.left) / rect.width) * svgW
  const clamped = Math.max(PAD_L, Math.min(PAD_L + plotW, relX))
  const idx = n === 1 ? 0 : Math.round(((clamped - PAD_L) / plotW) * (n - 1))
  hoverChartKey.value = chart.id
  hoverIdx.value = Math.max(0, Math.min(n - 1, idx))
}

function onChartMouseLeave() {
  hoverChartKey.value = null
  hoverIdx.value = null
}

function hoverX(idx: number, plotW: number): number {
  const n = points.value.length
  if (n <= 1) return PAD_L + plotW / 2
  return PAD_L + (idx / (n - 1)) * plotW
}

function latestVal(values: number[]): number {
  return values.length > 0 ? values[values.length - 1] : 0
}

function peakVal(values: number[]): number {
  let m = 0
  for (const v of values) if (v > m) m = v
  return m
}

watch(
  () => [props.vmUuid, timeframe.value],
  () => {
    void fetchMetrics(false)
  },
)

onMounted(() => {
  void fetchMetrics(false)
  pollTimer = window.setInterval(() => void fetchMetrics(true), 10000)
  if (typeof ResizeObserver !== 'undefined') {
    chartResizeObserver = new ResizeObserver((entries) => {
      let next: Record<string, number> | null = null
      for (const entry of entries) {
        const w = Math.round(entry.contentRect.width)
        if (w <= 0) continue
        for (const [cid, el] of chartElMap.entries()) {
          if (el === entry.target && chartWidths.value[cid] !== w) {
            if (!next) next = { ...chartWidths.value }
            next[cid] = w
          }
        }
      }
      if (next) chartWidths.value = next
    })
    for (const [, el] of chartElMap.entries()) {
      chartResizeObserver.observe(el)
    }
  }
})

onBeforeUnmount(() => {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
  if (chartResizeObserver) {
    chartResizeObserver.disconnect()
    chartResizeObserver = null
  }
  chartElMap.clear()
})
</script>

<template>
  <div class="puq-card p-4 space-y-3">
    <!-- Header Controls -->
    <div class="flex flex-wrap items-center justify-between gap-2.5 border-b pb-2.5" style="border-color: var(--puq-border);">
      <div class="flex items-center gap-2">
        <Activity class="h-4 w-4 text-[#0077e6]" />
        <span class="font-semibold text-sm">Historical Resource Usage</span>
        <PuqLoader v-if="loading" variant="spinner" size="xs" />
        <span
          class="puq-badge"
          :class="isCollecting ? 'bg-emerald-500/15 text-emerald-400' : 'bg-amber-500/15 text-amber-400'"
        >
          {{ isCollecting ? 'Collecting' : 'Stats Paused' }}
        </span>
        <span v-if="metricsData" class="text-[10px]" style="color: var(--puq-text-muted);">
          ({{ metricsData.retention_days }}d retention)
        </span>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <!-- Timeframe Selector -->
        <div class="inline-flex rounded-lg border overflow-hidden text-[11px]" style="border-color: var(--puq-border);">
          <button
            v-for="tf in TIMEFRAMES"
            :key="tf.id"
            type="button"
            class="px-2.5 py-1 font-medium transition cursor-pointer"
            :class="timeframe === tf.id ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'"
            :style="timeframe !== tf.id ? { backgroundColor: 'var(--puq-bg-muted)' } : undefined"
            @click="timeframe = tf.id"
          >
            {{ tf.label }}
          </button>
        </div>

        <!-- Average / Maximum Toggle -->
        <div class="inline-flex rounded-lg border overflow-hidden text-[11px]" style="border-color: var(--puq-border);">
          <button
            type="button"
            class="px-2.5 py-1 font-medium transition cursor-pointer"
            :class="aggregation === 'avg' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'"
            :style="aggregation !== 'avg' ? { backgroundColor: 'var(--puq-bg-muted)' } : undefined"
            @click="aggregation = 'avg'"
          >
            Average
          </button>
          <button
            type="button"
            class="px-2.5 py-1 font-medium transition cursor-pointer"
            :class="aggregation === 'max' ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'"
            :style="aggregation !== 'max' ? { backgroundColor: 'var(--puq-bg-muted)' } : undefined"
            @click="aggregation = 'max'"
          >
            Maximum
          </button>
        </div>

        <!-- Per-VM Stats Mode -->
        <select
          v-if="isAdmin"
          :value="effectiveMode"
          title="Per-VM telemetry collection mode"
          class="rounded-lg border px-2 py-1 text-[11px] puq-select"
          @change="emit('update-stats-mode', ($event.target as HTMLSelectElement).value as 'inherit' | 'enabled' | 'disabled')"
        >
          <option value="inherit">Global ({{ metricsData?.global_enabled !== false ? 'On' : 'Off' }})</option>
          <option value="enabled">Force On</option>
          <option value="disabled">Force Off</option>
        </select>

        <button
          v-if="isAdmin"
          type="button"
          :disabled="clearing"
          title="Clear stored historical charts for this VM"
          class="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] font-medium text-rose-400 hover:bg-rose-500/10 disabled:opacity-45 cursor-pointer"
          @click="confirmClearOpen = true"
        >
          <Trash2 class="h-3 w-3" />
          <span>Clear</span>
        </button>
      </div>
    </div>

    <div v-if="errMsg" class="rounded-lg border border-rose-500/35 bg-rose-500/10 px-3 py-2 text-[11px] text-rose-300">
      {{ errMsg }}
    </div>

    <!-- Disabled Banner -->
    <div
      v-if="!isCollecting && points.length === 0"
      class="rounded-xl border px-4 py-6 text-center space-y-2"
      style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
    >
      <div class="font-semibold text-xs">Historical telemetry collection is currently disabled</div>
      <div class="text-[11px]" style="color: var(--puq-text-muted);">
        Enable statistics globally in VMM → Settings or force-enable it for this VM only.
      </div>
      <button
        v-if="isAdmin"
        type="button"
        class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-[11px] font-semibold text-white cursor-pointer"
        @click="emit('update-stats-mode', 'enabled')"
      >
        Force Enable for {{ vmName }}
      </button>
    </div>

    <!-- Charts Grid -->
    <div v-else class="grid grid-cols-1 lg:grid-cols-2 gap-3">
      <div
        v-for="chart in charts"
        :key="chart.id"
        class="puq-panel p-3 space-y-2 relative"
        :class="chart.fullWidth ? 'lg:col-span-2' : ''"
      >
        <!-- Chart Title & Legend -->
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="font-semibold text-xs">{{ chart.title }}</span>
          <div class="flex flex-wrap items-center gap-3 text-[10px] font-mono">
            <span v-for="s in chart.series" :key="s.key" class="inline-flex items-center gap-1.5">
              <span class="h-2 w-2 rounded-full" :style="{ backgroundColor: s.color }" />
              <span style="color: var(--puq-text-muted);">{{ s.label }}:</span>
              <span class="font-semibold">{{ formatAxisTick(latestVal(s.values), chart.unitType) }}</span>
              <span style="color: var(--puq-text-subtle);">(peak {{ formatAxisTick(peakVal(s.values), chart.unitType) }})</span>
            </span>
          </div>
        </div>

        <div v-if="points.length === 0" class="h-32 flex items-center justify-center text-[11px]" style="color: var(--puq-text-muted);">
          Waiting for telemetry samples (start the VM to record live metrics)...
        </div>

        <div v-else :ref="(el) => bindChartContainer(chart.id, el)" class="relative w-full">
          <svg
            :viewBox="`0 0 ${svgWidthFor(chart)} ${SVG_H}`"
            preserveAspectRatio="none"
            class="w-full h-[156px] block select-none overflow-visible"
            @mousemove="onChartMouseMove(chart, $event)"
            @mouseleave="onChartMouseLeave"
          >
            <defs>
              <linearGradient
                v-for="s in chart.series"
                :id="`grad-${chart.id}-${s.key}`"
                :key="s.key"
                x1="0"
                y1="0"
                x2="0"
                y2="1"
              >
                <stop offset="0%" :stop-color="s.color" stop-opacity="0.28" />
                <stop offset="100%" :stop-color="s.color" stop-opacity="0.02" />
              </linearGradient>
            </defs>

            <!-- Horizontal Gridlines & Y Labels -->
            <g v-for="frac in [0, 0.25, 0.5, 0.75, 1]" :key="frac">
              <line
                :x1="PAD_L"
                :x2="PAD_L + plotWidthFor(chart)"
                :y1="PAD_T + PLOT_H * (1 - frac)"
                :y2="PAD_T + PLOT_H * (1 - frac)"
                stroke="currentColor"
                stroke-opacity="0.12"
                stroke-dasharray="3 3"
              />
              <text
                :x="PAD_L - 6"
                :y="PAD_T + PLOT_H * (1 - frac) + 3"
                text-anchor="end"
                font-size="9"
                fill="currentColor"
                fill-opacity="0.6"
                class="font-mono"
              >
                {{ formatAxisTick(chartMax(chart) * frac, chart.unitType) }}
              </text>
            </g>

            <!-- X-axis Timestamps -->
            <text
              v-for="(xt, xIdx) in xTicksFor(chart)"
              :key="xIdx"
              :x="xt.x"
              :y="SVG_H - 5"
              :text-anchor="xt.anchor"
              font-size="9"
              fill="currentColor"
              fill-opacity="0.55"
              class="font-mono"
            >
              {{ xt.label }}
            </text>

            <!-- Series Areas & Lines -->
            <g v-for="s in chart.series" :key="s.key">
              <path
                v-if="s.key !== 'mem_limit'"
                :d="buildPaths(s.values, chartMax(chart), plotWidthFor(chart)).area"
                :fill="`url(#grad-${chart.id}-${s.key})`"
              />
              <path
                :d="buildPaths(s.values, chartMax(chart), plotWidthFor(chart)).line"
                fill="none"
                :stroke="s.color"
                :stroke-width="s.key === 'mem_limit' ? 1.2 : 1.8"
                :stroke-dasharray="s.key === 'mem_limit' ? '4 3' : undefined"
                stroke-linejoin="round"
                stroke-linecap="round"
              />
            </g>

            <!-- Hover Crosshair -->
            <line
              v-if="hoverIdx !== null && hoverIdx < points.length"
              :x1="hoverX(hoverIdx, plotWidthFor(chart))"
              :x2="hoverX(hoverIdx, plotWidthFor(chart))"
              :y1="PAD_T"
              :y2="PAD_T + PLOT_H"
              stroke="var(--puq-accent)"
              stroke-width="1"
              stroke-opacity="0.7"
            />
          </svg>

          <!-- Floating Hover Tooltip -->
          <div
            v-if="hoverChartKey === chart.id && hoverIdx !== null && points[hoverIdx]"
            class="pointer-events-none absolute top-1 right-2 z-10 rounded-lg border px-2.5 py-1.5 text-[10px] shadow-lg backdrop-blur-sm"
            style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
          >
            <div class="font-mono font-semibold mb-0.5" style="color: var(--puq-text-muted);">
              {{ formatFullTime(points[hoverIdx].ts) }}
            </div>
            <div v-for="s in chart.series" :key="s.key" class="flex items-center justify-between gap-3 font-mono">
              <span class="flex items-center gap-1">
                <span class="h-1.5 w-1.5 rounded-full" :style="{ backgroundColor: s.color }" />
                <span>{{ s.label }}</span>
              </span>
              <span class="font-semibold">{{ formatAxisTick(s.values[hoverIdx] ?? 0, chart.unitType) }}</span>
            </div>
          </div>
        </div>
      </div>
    </div>

    <PuqConfirmModal
      :open="confirmClearOpen"
      title="Clear VM Historical Statistics"
      :message="`Delete all recorded resource graphs for &quot;${vmName}&quot;? This removes the stats/metrics.bin file from the VM directory.`"
      confirm-label="Clear History"
      variant="danger"
      :loading="clearing"
      @cancel="confirmClearOpen = false"
      @confirm="clearMetrics"
    />
  </div>
</template>
