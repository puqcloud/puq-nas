<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    usedBytes: number
    totalBytes: number
    freeBytes?: number
    compact?: boolean
    showHeader?: boolean
    showFooter?: boolean
  }>(),
  {
    freeBytes: undefined,
    compact: false,
    showHeader: true,
    showFooter: true,
  },
)

const pct = computed(() => {
  if (!props.totalBytes || props.totalBytes <= 0) return 0
  return Math.min(100, Math.max(0, Math.round((props.usedBytes / props.totalBytes) * 100)))
})

const computedFree = computed(() => {
  if (props.freeBytes !== undefined) return Math.max(0, props.freeBytes)
  return Math.max(0, (props.totalBytes || 0) - (props.usedBytes || 0))
})

const barColorClass = computed(() => {
  if (pct.value >= 90) return 'bg-rose-500'
  if (pct.value >= 75) return 'bg-amber-500'
  return 'bg-[#0077e6]'
})

const pctTextClass = computed(() => {
  if (pct.value >= 90) return 'text-rose-500'
  if (pct.value >= 75) return 'text-amber-500'
  return 'text-[#0ea5e9]'
})

function fmtBytes(b: number): string {
  if (!b || b <= 0) return '0 B'
  const u = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  const i = Math.min(u.length - 1, Math.floor(Math.log(b) / Math.log(1024)))
  const v = b / Math.pow(1024, i)
  return `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} ${u[i]}`
}
</script>

<template>
  <div class="w-full space-y-1">
    <div v-if="showHeader" class="flex items-center justify-between text-[11px]">
      <span class="font-medium" style="color: var(--puq-text-muted);">
        {{ fmtBytes(usedBytes) }} / {{ fmtBytes(totalBytes) }}
      </span>
      <span class="font-semibold tabular-nums" :class="pctTextClass">
        {{ pct }}%
      </span>
    </div>

    <div
      class="relative w-full overflow-hidden rounded-full"
      :class="compact ? 'h-1.5' : 'h-2.5'"
      style="background-color: var(--puq-bg-muted);"
    >
      <div
        class="h-full rounded-full transition-all duration-300"
        :class="barColorClass"
        :style="{ width: `${pct}%` }"
      />
      <div
        v-if="!compact && pct > 0 && pct < 100"
        class="absolute top-1/2 h-3 w-3 -translate-y-1/2 -translate-x-1/2 rounded-full border-2 shadow-sm transition-all duration-300"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
        :style="{ left: `${pct}%` }"
      />
    </div>

    <div v-if="showFooter && !compact" class="flex items-center justify-between text-[10px]" style="color: var(--puq-text-subtle);">
      <span>Used: {{ fmtBytes(usedBytes) }}</span>
      <span>Free: {{ fmtBytes(computedFree) }}</span>
    </div>
  </div>
</template>
