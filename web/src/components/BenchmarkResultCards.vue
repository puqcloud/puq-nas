<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed } from 'vue'
import type { BenchmarkRunResult } from '../desktop/types'

const props = defineProps<{
  results?: BenchmarkRunResult[] | null
  previousResults?: BenchmarkRunResult[] | null
  activeJob?: {
    status?: string
    current_test?: string
    results?: BenchmarkRunResult[]
  } | null
}>()

const isActiveRun = computed(() => {
  const st = props.activeJob?.status
  return st === 'queued' || st === 'running'
})

const displayResults = computed(() => (isActiveRun.value ? props.activeJob?.results || [] : props.results))
const comparedResults = computed(() => (isActiveRun.value ? props.results : props.previousResults))

function findResult(list: BenchmarkRunResult[] | null | undefined, type: 'read' | 'write' | 'rw') {
  return list?.find((r) => r.test_type === type) || null
}

function fmtMetric(value: number | undefined, digits = 1): string {
  return value && value > 0 ? value.toFixed(digits) : 'N/A'
}

function phaseBadge(type: 'read' | 'write' | 'rw'): { label: string; cls: string } | null {
  if (!isActiveRun.value) return null
  if (findResult(displayResults.value, type)) {
    return { label: 'Done', cls: 'text-emerald-400' }
  }
  if (props.activeJob?.status === 'running' && (props.activeJob.current_test || 'read') === type) {
    return { label: 'Running...', cls: 'text-sky-400 animate-pulse' }
  }
  return { label: 'Pending', cls: 'text-slate-400' }
}
</script>

<template>
  <div class="space-y-3">
    <div class="flex items-center justify-between">
      <div class="text-xs font-semibold text-sky-300">Read Performance</div>
      <span v-if="phaseBadge('read')" class="text-[11px] font-mono" :class="phaseBadge('read')!.cls">
        {{ phaseBadge('read')!.label }}
      </span>
    </div>
    <div class="grid gap-2 sm:grid-cols-3">
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-center">
        <div class="text-[11px] uppercase tracking-wider text-slate-500">IOPS</div>
        <div class="mt-1 font-mono text-base text-slate-100">{{ fmtMetric(findResult(displayResults, 'read')?.read?.iops, 0) }}</div>
      </div>
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-center">
        <div class="text-[11px] uppercase tracking-wider text-slate-500">Throughput</div>
        <div class="mt-1 font-mono text-base text-slate-100">{{ fmtMetric(findResult(displayResults, 'read')?.read?.throughput_mbps, 1) }} <span class="text-[11px] text-slate-400">MB/s</span></div>
      </div>
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-center">
        <div class="text-[11px] uppercase tracking-wider text-slate-500">Latency</div>
        <div class="mt-1 font-mono text-base text-slate-100">{{ fmtMetric(findResult(displayResults, 'read')?.read?.latency_ms, 2) }} <span class="text-[11px] text-slate-400">ms</span></div>
      </div>
    </div>
    <div v-if="findResult(comparedResults, 'read')?.read" class="text-[11px] font-mono text-slate-500">
      Previous: {{ fmtMetric(findResult(comparedResults, 'read')?.read?.iops, 0) }} IOPS · {{ fmtMetric(findResult(comparedResults, 'read')?.read?.throughput_mbps, 1) }} MB/s · {{ fmtMetric(findResult(comparedResults, 'read')?.read?.latency_ms, 2) }} ms
    </div>

    <div class="flex items-center justify-between">
      <div class="text-xs font-semibold text-emerald-300">Write Performance</div>
      <span v-if="phaseBadge('write')" class="text-[11px] font-mono" :class="phaseBadge('write')!.cls">
        {{ phaseBadge('write')!.label }}
      </span>
    </div>
    <div class="grid gap-2 sm:grid-cols-3">
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-center">
        <div class="text-[11px] uppercase tracking-wider text-slate-500">IOPS</div>
        <div class="mt-1 font-mono text-base text-slate-100">{{ fmtMetric(findResult(displayResults, 'write')?.write?.iops, 0) }}</div>
      </div>
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-center">
        <div class="text-[11px] uppercase tracking-wider text-slate-500">Throughput</div>
        <div class="mt-1 font-mono text-base text-slate-100">{{ fmtMetric(findResult(displayResults, 'write')?.write?.throughput_mbps, 1) }} <span class="text-[11px] text-slate-400">MB/s</span></div>
      </div>
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-center">
        <div class="text-[11px] uppercase tracking-wider text-slate-500">Latency</div>
        <div class="mt-1 font-mono text-base text-slate-100">{{ fmtMetric(findResult(displayResults, 'write')?.write?.latency_ms, 2) }} <span class="text-[11px] text-slate-400">ms</span></div>
      </div>
    </div>
    <div v-if="findResult(comparedResults, 'write')?.write" class="text-[11px] font-mono text-slate-500">
      Previous: {{ fmtMetric(findResult(comparedResults, 'write')?.write?.iops, 0) }} IOPS · {{ fmtMetric(findResult(comparedResults, 'write')?.write?.throughput_mbps, 1) }} MB/s · {{ fmtMetric(findResult(comparedResults, 'write')?.write?.latency_ms, 2) }} ms
    </div>

    <div class="flex items-center justify-between">
      <div class="text-xs font-semibold text-amber-300">Mixed Performance</div>
      <span v-if="phaseBadge('rw')" class="text-[11px] font-mono" :class="phaseBadge('rw')!.cls">
        {{ phaseBadge('rw')!.label }}
      </span>
    </div>
    <div class="grid gap-2 sm:grid-cols-2">
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
        <div class="text-[11px] uppercase tracking-wider text-slate-500 mb-1">Read side</div>
        <div class="flex justify-between text-xs"><span class="text-slate-400">IOPS</span><span class="font-mono">{{ fmtMetric(findResult(displayResults, 'rw')?.read?.iops, 0) }}</span></div>
        <div class="flex justify-between text-xs"><span class="text-slate-400">Throughput</span><span class="font-mono">{{ fmtMetric(findResult(displayResults, 'rw')?.read?.throughput_mbps, 1) }} MB/s</span></div>
        <div class="flex justify-between text-xs"><span class="text-slate-400">Latency</span><span class="font-mono">{{ fmtMetric(findResult(displayResults, 'rw')?.read?.latency_ms, 2) }} ms</span></div>
      </div>
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3">
        <div class="text-[11px] uppercase tracking-wider text-slate-500 mb-1">Write side</div>
        <div class="flex justify-between text-xs"><span class="text-slate-400">IOPS</span><span class="font-mono">{{ fmtMetric(findResult(displayResults, 'rw')?.write?.iops, 0) }}</span></div>
        <div class="flex justify-between text-xs"><span class="text-slate-400">Throughput</span><span class="font-mono">{{ fmtMetric(findResult(displayResults, 'rw')?.write?.throughput_mbps, 1) }} MB/s</span></div>
        <div class="flex justify-between text-xs"><span class="text-slate-400">Latency</span><span class="font-mono">{{ fmtMetric(findResult(displayResults, 'rw')?.write?.latency_ms, 2) }} ms</span></div>
      </div>
    </div>
    <div v-if="findResult(comparedResults, 'rw')?.read" class="text-[11px] font-mono text-slate-500">
      Previous Mixed: Read {{ fmtMetric(findResult(comparedResults, 'rw')?.read?.throughput_mbps, 1) }} MB/s · Write {{ fmtMetric(findResult(comparedResults, 'rw')?.write?.throughput_mbps, 1) }} MB/s
    </div>
  </div>
</template>
