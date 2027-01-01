<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RefreshCw, ChevronDown, ChevronRight, Trash2 } from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import { formatRate, formatDuration, formatPercent } from '../utils/format'
import {
  useTaskStore,
  type TaskZone,
  type UnifiedTask,
} from '../desktop/useTaskStore'

const props = withDefaults(
  defineProps<{
    open?: boolean
    initialZone?: TaskZone
    isAdmin?: boolean
    effectiveAppPerms?: Record<string, string>
  }>(),
  {
    open: true,
    initialZone: 'all',
    isAdmin: true,
    effectiveAppPerms: undefined,
  },
)

const emit = defineEmits<{
  (e: 'close'): void
}>()

const activeZone = ref<TaskZone>(props.initialZone)
const expandedIds = ref<Record<string, boolean>>({})
const store = useTaskStore('all')

watch(
  () => props.initialZone,
  (z) => {
    if (z) activeZone.value = z
  },
)

const ALL_ZONES: Array<{ id: TaskZone; label: string }> = [
  { id: 'all', label: 'All' },
  { id: 'vmm', label: 'VMM' },
  { id: 'containers', label: 'Containers' },
  { id: 'apps', label: 'Apps' },
  { id: 'storage', label: 'Storage' },
  { id: 'files', label: 'Files' },
  { id: 'backup', label: 'Backup' },
  { id: 'system', label: 'System' },
]

const ZONES = computed(() => {
  if (props.isAdmin) return ALL_ZONES
  const perms = props.effectiveAppPerms || {}
  return ALL_ZONES.filter((z) => {
    if (z.id === 'all' || z.id === 'apps' || z.id === 'files') return true
    if (z.id === 'vmm') return perms.virtual_machine_manager === 'allow'
    if (z.id === 'containers') return perms.container_manager === 'allow'
    if (z.id === 'storage') return perms.storage_manager === 'allow'
    return false
  })
})

const filteredTasks = computed(() =>
  activeZone.value === 'all'
    ? store.state.tasks
    : store.state.tasks.filter((t) => (t.zone || t.service || '') === activeZone.value),
)

function toggleExpand(id: string) {
  expandedIds.value[id] = !expandedIds.value[id]
}

function zoneActiveCount(z: TaskZone): number {
  return store.state.tasks.filter(
    (t) =>
      (z === 'all' || (t.zone || t.service || '') === z) &&
      (t.status === 'running' || t.status === 'queued' || t.status === 'cancelling'),
  ).length
}

function statusBadgeClass(st: UnifiedTask['status']): string {
  switch (st) {
    case 'running':
      return 'bg-sky-500/15 text-sky-600'
    case 'queued':
      return 'bg-amber-500/15 text-amber-600'
    case 'cancelling':
      return 'bg-amber-500/20 text-amber-600'
    case 'completed':
      return 'bg-emerald-500/15 text-emerald-600'
    case 'failed':
      return 'bg-rose-500/15 text-rose-600'
    default:
      return 'bg-slate-500/15 text-slate-500'
  }
}

onMounted(() => store.startTaskStream())
onBeforeUnmount(() => store.stopTaskStream())
</script>

<template>
  <div v-if="open" class="flex flex-col h-full text-xs" style="background-color: var(--puq-bg-window); color: var(--puq-text);">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-panel);">
      <div class="flex flex-wrap items-center gap-1">
        <button
          v-for="z in ZONES"
          :key="z.id"
          type="button"
          class="inline-flex items-center gap-1 rounded-md px-2.5 py-1 text-[11px] font-medium cursor-pointer"
          :class="activeZone === z.id ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'"
          @click="activeZone = z.id"
        >
          <span>{{ z.label }}</span>
          <span
            v-if="zoneActiveCount(z.id) > 0"
            class="rounded-full px-1.5 py-0 text-[10px] font-bold"
            :class="activeZone === z.id ? 'bg-white/20 text-white' : 'bg-[#0077e6]/15 text-[#0077e6]'"
          >
            {{ zoneActiveCount(z.id) }}
          </span>
        </button>
      </div>
      <div class="flex items-center gap-1.5 shrink-0">
        <span v-if="store.activeTasks.value.length > 0" class="rounded-full bg-[#0077e6] px-2 py-0.5 text-[10px] font-semibold text-white">
          {{ store.activeTasks.value.length }} active
        </span>
        <button
          type="button"
          class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] cursor-pointer hover:opacity-80"
          style="border-color: var(--puq-border);"
          title="Clear completed, failed and cancelled tasks"
          @click="store.clearFinishedTasks(activeZone)"
        >
          <Trash2 class="h-3 w-3" />
          <span>Clear Finished</span>
        </button>
        <button
          type="button"
          class="rounded border p-1 cursor-pointer"
          style="border-color: var(--puq-border);"
          title="Refresh tasks"
          @click="store.refreshTasks(activeZone)"
        >
          <RefreshCw class="h-3.5 w-3.5" />
        </button>
      </div>
    </div>

    <div class="flex-1 overflow-y-auto p-3 space-y-2">
      <div v-if="filteredTasks.length === 0" class="py-8 text-center" style="color: var(--puq-text-muted);">
        No background tasks in this zone.
      </div>
      <div
        v-for="task in filteredTasks"
        :key="task.id"
        class="rounded-lg border p-3 space-y-2"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 min-w-0">
            <PuqLoader v-if="task.status === 'running' || task.status === 'cancelling'" variant="spinner" size="xs" />
            <span class="font-semibold truncate">{{ task.title || task.type }}</span>
            <span v-if="task.zone" class="rounded px-1.5 py-0.5 text-[10px] uppercase bg-slate-500/15" style="color: var(--puq-text-muted);">{{ task.zone }}</span>
          </div>
          <div class="flex items-center gap-2 shrink-0">
            <span class="rounded px-2 py-0.5 text-[10px] font-semibold uppercase" :class="statusBadgeClass(task.status)">
              {{ task.status }}
            </span>
            <button
              v-if="task.cancellable && (task.status === 'running' || task.status === 'queued')"
              type="button"
              class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-500 hover:bg-rose-500/15 cursor-pointer"
              @click="store.cancelTask(task.id)"
            >
              Cancel
            </button>
          </div>
        </div>

        <div v-if="task.status === 'running' || task.status === 'cancelling'" class="space-y-1">
          <div class="flex justify-between text-[11px]" style="color: var(--puq-text-muted);">
            <span>{{ task.phase || 'Running...' }}</span>
            <span>
              {{ formatPercent(task.progress) }}
              <template v-if="task.speed_bps"> · {{ formatRate(task.speed_bps) }}</template>
              <template v-if="task.eta_sec"> · ETA {{ formatDuration(task.eta_sec) }}</template>
            </span>
          </div>
          <div class="h-1.5 w-full overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
            <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.max(0, Math.min(100, task.progress || 0))}%` }" />
          </div>
        </div>

        <div v-if="task.error" class="text-[11px] text-rose-500">{{ task.error }}</div>

        <div v-if="task.logs && task.logs.length > 0">
          <button type="button" class="inline-flex items-center gap-1 text-[11px] hover:underline cursor-pointer" style="color: var(--puq-text-muted);" @click="toggleExpand(task.id)">
            <ChevronDown v-if="expandedIds[task.id]" class="h-3 w-3" />
            <ChevronRight v-else class="h-3 w-3" />
            <span>Logs ({{ task.logs.length }})</span>
          </button>
          <pre v-if="expandedIds[task.id]" class="mt-1 max-h-32 overflow-y-auto rounded p-2 font-mono text-[10px]" style="background-color: var(--puq-bg-muted); color: var(--puq-text);">{{ task.logs.join('\n') }}</pre>
        </div>
      </div>
    </div>
  </div>
</template>
