<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed } from 'vue'
import { AlertTriangle, PauseCircle, Play, RotateCw } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'

const props = defineProps<{
  container: Record<string, any>
}>()

const health = computed(() => String(props.container?.health || '').toLowerCase())
const state = computed(() => String(props.container?.state || '').toLowerCase())
const effective = computed(() => {
  const e = String(props.container?.effective_status || '').toLowerCase()
  if (e) return e
  return health.value || state.value || 'unknown'
})

const statusKey = computed(() => {
  if (props.container?.restarting || state.value === 'restarting' || effective.value === 'restarting') return 'restarting'
  if (props.container?.paused || state.value === 'paused' || effective.value === 'paused') return 'paused'
  if (props.container?.dead || state.value === 'dead' || effective.value === 'dead') return 'dead'
  if (health.value === 'unhealthy') return 'unhealthy'
  if (health.value === 'starting') return 'starting'
  if (health.value === 'healthy') return 'healthy'
  return effective.value || state.value || 'unknown'
})

const label = computed(() => {
  switch (statusKey.value) {
    case 'exited':
      return 'exited'
    case 'stopped':
      return 'stopped'
    default:
      return statusKey.value
  }
})

const toneClass = computed(() => {
  switch (statusKey.value) {
    case 'healthy':
    case 'running':
      return 'bg-emerald-500/15 text-emerald-500'
    case 'unhealthy':
    case 'dead':
      return 'bg-rose-500/15 text-rose-500'
    case 'restarting':
    case 'paused':
      return 'bg-amber-500/15 text-amber-500'
    case 'starting':
      return 'bg-sky-500/15 text-sky-500'
    case 'exited':
      return (props.container?.exit_code || 0) !== 0 ? 'bg-rose-500/15 text-rose-500' : 'bg-slate-500/15 text-slate-400'
    default:
      return 'bg-slate-500/15 text-slate-400'
  }
})

const iconComponent = computed(() => {
  switch (statusKey.value) {
    case 'unhealthy':
    case 'dead':
      return AlertTriangle
    case 'restarting':
      return RotateCw
    case 'starting':
      return null
    case 'running':
    case 'healthy':
      return null
    case 'paused':
      return PauseCircle
    case 'exited':
    case 'stopped':
      return Play
    default:
      return null
  }
})

const tooltip = computed(() => {
  const parts: string[] = []
  const key = statusKey.value
  if (key === 'unhealthy') {
    const streak = Number(props.container?.health_failing_streak || 0)
    parts.push(streak > 0 ? `Unhealthy (${streak} consecutive failure${streak === 1 ? '' : 's'})` : 'Unhealthy: healthcheck is failing')
  } else if (key === 'starting') {
    parts.push('Healthcheck is starting')
  } else if (key === 'restarting') {
    const exit = Number(props.container?.exit_code || 0)
    const count = Number(props.container?.restart_count || 0)
    parts.push(`Restarting (exit code ${exit}, restarts ${count})`)
  } else if (key === 'paused') {
    parts.push('Container is paused')
  } else if (key === 'dead') {
    parts.push('Container is dead')
  } else if (key === 'exited') {
    const exit = Number(props.container?.exit_code || 0)
    parts.push(exit !== 0 ? `Exited with code ${exit}` : 'Exited cleanly')
  } else if (key === 'healthy') {
    parts.push('Running and healthy')
  } else if (key === 'running') {
    parts.push('Running')
  } else {
    parts.push(label.value)
  }
  if (props.container?.status) parts.push(String(props.container.status))
  return parts.join(' · ')
})
</script>

<template>
  <span
    class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-medium whitespace-nowrap"
    :class="toneClass"
    :title="tooltip"
    :data-status="statusKey"
  >
    <PuqLoader v-if="statusKey === 'starting'" variant="spinner" class="w-3 h-3 shrink-0" />
    <component
      :is="iconComponent"
      v-else-if="iconComponent"
      class="w-3 h-3 shrink-0"
      :class="{ 'animate-spin': statusKey === 'restarting' }"
    />
    <span
      v-else
      class="w-1.5 h-1.5 rounded-full bg-current"
      :class="{ 'animate-pulse': statusKey === 'running' || statusKey === 'healthy' }"
    />
    <span>{{ label }}</span>
  </span>
</template>
