<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Archive,
  Box,
  ChevronDown,
  ChevronRight,
  FolderKanban,
  HardDrive,
  Layers,
  RefreshCw,
  Scissors,
  Upload,
  XCircle,
} from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import type { ClientImageImportItem, CMTaskItem } from '../desktop/types'
import type { DockerTaskFilterTab } from '../desktop/useDockerTaskStore'

const props = defineProps<{
  open: boolean
  tasks: CMTaskItem[]
  imports: ClientImageImportItem[]
  initialTab?: DockerTaskFilterTab
  focusSeq?: number
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'refresh'): void
  (e: 'cancel-task', id: string): void
  (e: 'remove-task', id: string): void
  (e: 'cancel-import', id: string): void
  (e: 'remove-import', id: string): void
  (e: 'clear-completed'): void
}>()

const activeTab = ref<DockerTaskFilterTab>(props.initialTab ?? 'all')
const expandedIds = ref<Record<string, boolean>>({})
const refreshing = ref(false)
const clearingBusy = ref(false)
const busyIds = ref<Record<string, boolean>>({})

function triggerRefresh() {
  refreshing.value = true
  emit('refresh')
  window.setTimeout(() => {
    refreshing.value = false
  }, 300)
}

function triggerClearCompleted() {
  if (clearingBusy.value || !hasCompleted.value) return
  clearingBusy.value = true
  emit('clear-completed')
  window.setTimeout(() => {
    clearingBusy.value = false
  }, 350)
}

function triggerTaskAction(kind: 'cancel-task' | 'remove-task', id: string) {
  if (busyIds.value[id]) return
  busyIds.value = { ...busyIds.value, [id]: true }
  if (kind === 'cancel-task') emit('cancel-task', id)
  else emit('remove-task', id)
  window.setTimeout(() => {
    const next = { ...busyIds.value }
    delete next[id]
    busyIds.value = next
  }, 600)
}

watch(
  () => [props.initialTab, props.focusSeq] as const,
  ([val]) => {
    if (val) activeTab.value = val
  },
)

function handleEscape(e: KeyboardEvent) {
  if (e.key === 'Escape' && props.open) emit('close')
}

onMounted(() => window.addEventListener('keydown', handleEscape))
onBeforeUnmount(() => window.removeEventListener('keydown', handleEscape))

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`
}

function formatSpeed(bps?: number): string {
  if (!bps || bps <= 0) return ''
  return `${formatBytes(bps)}/s`
}

function formatEta(sec?: number): string {
  if (!sec || sec <= 0) return ''
  if (sec < 60) return `${sec}s left`
  const mins = Math.floor(sec / 60)
  const rem = sec % 60
  if (mins < 60) return `${mins}m ${rem}s left`
  const hrs = Math.floor(mins / 60)
  return `${hrs}h ${mins % 60}m left`
}

function taskIcon(kind: string) {
  if (kind === 'vdisk_trim') return Scissors
  if (kind.startsWith('vdisk_') || kind.startsWith('storage_')) return HardDrive
  if (kind === 'compose' || kind.startsWith('project_')) return FolderKanban
  if (kind.startsWith('backup_') || kind.startsWith('restore_')) return Archive
  if (kind.startsWith('image_')) return Layers
  return Box
}

function statusBadgeClass(status: string): string {
  switch (status) {
    case 'running':
    case 'uploading':
      return 'bg-sky-500/15 text-sky-500 border-sky-500/30'
    case 'queued':
      return 'bg-amber-500/15 text-amber-500 border-amber-500/30'
    case 'completed':
      return 'bg-emerald-500/15 text-emerald-500 border-emerald-500/30'
    case 'failed':
      return 'bg-rose-500/15 text-rose-500 border-rose-500/30'
    default:
      return 'bg-slate-500/15 text-slate-400 border-slate-500/30'
  }
}

const activeCount = computed(
  () =>
    props.tasks.filter((t) => t.status === 'running' || t.status === 'queued').length +
    props.imports.filter((i) => i.status === 'uploading').length,
)

const filteredTasks = computed(() => {
  switch (activeTab.value) {
    case 'active':
      return props.tasks.filter((t) => t.status === 'running' || t.status === 'queued')
    case 'disks':
      return props.tasks.filter((t) => t.kind.startsWith('vdisk_'))
    case 'projects':
      return props.tasks.filter((t) => t.kind === 'compose' || t.kind === 'container' || t.kind.startsWith('project_'))
    case 'storage':
      return props.tasks.filter((t) => t.kind.startsWith('storage_') || t.kind === 'project_relocate')
    case 'backups':
      return props.tasks.filter((t) => t.kind.startsWith('backup_') || t.kind.startsWith('restore_'))
    case 'images':
      return props.tasks.filter((t) => t.kind.startsWith('image_'))
    default:
      return props.tasks
  }
})

const filteredImports = computed(() => {
  if (activeTab.value === 'all' || activeTab.value === 'images') return props.imports
  if (activeTab.value === 'active') return props.imports.filter((i) => i.status === 'uploading')
  return []
})

const hasCompleted = computed(
  () =>
    props.tasks.some((t) => t.status !== 'running' && t.status !== 'queued') ||
    props.imports.some((i) => i.status !== 'uploading'),
)
</script>

<template>
  <div
    v-if="open"
    class="flex h-full w-full flex-col overflow-hidden text-xs"
    style="background-color: var(--puq-bg-window); color: var(--puq-text);"
  >
    <!-- Tabs + Refresh -->
    <div
      class="flex items-center justify-between border-b px-3 pt-1.5"
      style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);"
    >
      <div class="flex items-center gap-1 overflow-x-auto">
        <button
          v-for="tab in ([
            { id: 'all', label: 'All', count: tasks.length + imports.length },
            { id: 'active', label: 'Active', count: activeCount },
            { id: 'disks', label: 'Quota Disks', count: tasks.filter((t) => t.kind.startsWith('vdisk_')).length },
            { id: 'projects', label: 'Projects', count: tasks.filter((t) => t.kind === 'compose' || t.kind === 'container' || t.kind.startsWith('project_')).length },
            { id: 'storage', label: 'Storage', count: tasks.filter((t) => t.kind.startsWith('storage_') || t.kind === 'project_relocate').length },
            { id: 'backups', label: 'Backups', count: tasks.filter((t) => t.kind.startsWith('backup_') || t.kind.startsWith('restore_')).length },
            { id: 'images', label: 'Images', count: tasks.filter((t) => t.kind.startsWith('image_')).length + imports.length },
          ] as const)"
          :key="tab.id"
          type="button"
          class="flex items-center gap-1.5 whitespace-nowrap border-b-2 px-2.5 py-2 text-xs font-medium transition cursor-pointer"
          :class="activeTab === tab.id ? 'border-sky-500 text-sky-500' : 'border-transparent hover:opacity-80'"
          :style="activeTab === tab.id ? undefined : { color: 'var(--puq-text-muted)' }"
          @click="activeTab = tab.id"
        >
          <span>{{ tab.label }}</span>
          <span
            v-if="tab.count > 0"
            class="rounded-full px-1.5 py-0.5 text-[10px] font-semibold"
            style="background-color: var(--puq-bg-muted);"
          >
            {{ tab.count }}
          </span>
        </button>
      </div>
      <button
        type="button"
        :disabled="refreshing"
        class="shrink-0 ml-2 rounded-md p-1.5 transition hover:opacity-80 cursor-pointer disabled:opacity-50"
        style="color: var(--puq-text-muted);"
        title="Refresh tasks"
        @click="triggerRefresh"
      >
        <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': refreshing }" />
      </button>
    </div>

    <!-- Toolbar -->
    <div
      class="flex items-center justify-between border-b px-4 py-2 text-xs"
      style="border-color: var(--puq-border);"
    >
      <span style="color: var(--puq-text-muted);">
        {{ filteredTasks.length + filteredImports.length }} task(s)
      </span>
      <button
        type="button"
        class="inline-flex items-center gap-1.5 rounded border px-2.5 py-1 text-xs font-medium transition disabled:cursor-not-allowed disabled:opacity-40 cursor-pointer"
        style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);"
        :disabled="!hasCompleted || clearingBusy"
        @click="triggerClearCompleted"
      >
        <PuqLoader variant="spinner" v-if="clearingBusy" class="h-3 w-3" />
        <span>{{ clearingBusy ? 'Clearing...' : 'Clear completed items' }}</span>
      </button>
    </div>

    <!-- Body -->
    <div class="min-h-[240px] flex-1 space-y-2.5 overflow-y-auto p-4" style="background-color: var(--puq-bg-window);">
      <div
        v-if="filteredTasks.length === 0 && filteredImports.length === 0"
        class="flex flex-col items-center justify-center py-12 text-center"
      >
        <Box class="mb-2 h-8 w-8" style="color: var(--puq-text-subtle);" />
        <p class="text-sm font-medium">No container background tasks</p>
        <p class="mt-1 text-xs" style="color: var(--puq-text-muted);">
          Compose deployments, quota disk moves/resizes/TRIMs, and image pulls appear here with live progress.
        </p>
      </div>

      <!-- Client Tar Image Uploads -->
      <div
        v-for="im in filteredImports"
        :key="im.id"
        class="rounded-xl border p-3 shadow-sm"
        style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"
      >
        <div class="flex items-start justify-between gap-2">
          <div class="flex min-w-0 flex-1 items-start gap-2.5">
            <div class="mt-0.5 rounded-lg p-1.5 text-sky-500" style="background-color: var(--puq-bg-muted);">
              <Upload class="h-4 w-4" />
            </div>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate text-xs font-semibold">Import Image Archive: {{ im.name }}</span>
                <span class="rounded border px-1.5 py-0.5 text-[10px] font-medium capitalize" :class="statusBadgeClass(im.status)">
                  {{ im.status }}
                </span>
              </div>
            </div>
          </div>
          <button
            v-if="im.status === 'uploading'"
            type="button"
            class="shrink-0 rounded px-2 py-1 text-[11px] font-medium text-rose-500 hover:bg-rose-500/15 cursor-pointer"
            @click="emit('cancel-import', im.id)"
          >
            Cancel
          </button>
          <button
            v-else
            type="button"
            class="shrink-0 rounded p-1 hover:opacity-80 cursor-pointer"
            style="color: var(--puq-text-muted);"
            title="Remove"
            @click="emit('remove-import', im.id)"
          >
            <XCircle class="h-3.5 w-3.5" />
          </button>
        </div>
        <div class="mt-2 flex items-center gap-2">
          <PuqLoader v-if="im.status === 'uploading'" variant="wave" class="h-4 w-4" />
          <div class="h-1.5 flex-1 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full transition-all duration-150"
              :class="im.status === 'failed' ? 'bg-rose-500' : im.status === 'completed' ? 'bg-emerald-500' : 'bg-sky-500'"
              :style="{ width: `${Math.min(100, Math.max(0, im.percent)).toFixed(1)}%` }"
            />
          </div>
        </div>
        <div class="mt-1.5 flex items-center justify-between text-[11px]" style="color: var(--puq-text-muted);">
          <span>{{ formatBytes(im.loadedBytes) }} / {{ formatBytes(im.sizeBytes) }}</span>
          <span>
            <template v-if="im.status === 'uploading'">
              {{ formatSpeed(im.speedBytesSec) }} {{ formatEta(im.etaSeconds) ? `· ${formatEta(im.etaSeconds)}` : '' }}
            </template>
            <template v-else>{{ im.percent.toFixed(0) }}%</template>
          </span>
        </div>
        <p v-if="im.error" class="mt-1 text-[11px] text-rose-500">{{ im.error }}</p>
      </div>

      <!-- Server-Tracked Container Manager Tasks -->
      <div
        v-for="task in filteredTasks"
        :key="task.id"
        class="rounded-xl border p-3 shadow-sm"
        style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);"
      >
        <div class="flex items-start justify-between gap-2">
          <div class="flex min-w-0 flex-1 items-start gap-2.5">
            <div class="mt-0.5 rounded-lg p-1.5 text-sky-500" style="background-color: var(--puq-bg-muted);">
              <PuqLoader variant="spinner" v-if="task.status === 'running' && task.percent === 0" class="h-4 w-4" />
              <component :is="taskIcon(task.kind)" v-else class="h-4 w-4" />
            </div>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate text-xs font-semibold">{{ task.title }}</span>
                <span
                  class="rounded border px-1.5 py-0.5 text-[10px] font-medium capitalize"
                  :class="statusBadgeClass(task.status)"
                >
                  {{ task.status }}
                </span>
                <span
                  v-if="task.project_name"
                  class="rounded px-1.5 py-0.5 text-[10px] bg-sky-500/15 text-sky-500 font-medium"
                >
                  {{ task.project_name }}
                </span>
              </div>
              <div v-if="task.source_path && task.dest_path" class="mt-0.5 truncate font-mono text-[10px]" style="color: var(--puq-text-muted);">
                {{ task.source_path }} → {{ task.dest_path }}
              </div>
              <div v-else-if="task.dest_path || task.source_path" class="mt-0.5 truncate font-mono text-[10px]" style="color: var(--puq-text-muted);">
                {{ task.dest_path || task.source_path }}
              </div>
              <div v-if="task.phase && task.status === 'running'" class="mt-0.5 truncate text-[11px] text-sky-500">
                {{ task.phase }}
              </div>
              <div v-else-if="task.result_summary && task.status === 'completed'" class="mt-0.5 truncate text-[11px] text-emerald-500">
                {{ task.result_summary }}
              </div>
            </div>
          </div>

          <div class="flex items-center gap-1 shrink-0">
            <button
              v-if="(task.layers?.length || 0) > 0 || (task.lines?.length || 0) > 0"
              type="button"
              class="flex items-center gap-0.5 rounded px-2 py-1 text-[11px] hover:opacity-80 cursor-pointer"
              style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
              @click="expandedIds[task.id] = !expandedIds[task.id]"
            >
              <component :is="expandedIds[task.id] ? ChevronDown : ChevronRight" class="h-3 w-3" />
              <span>Details</span>
            </button>
            <button
              v-if="(task.status === 'running' || task.status === 'queued') && task.can_cancel"
              type="button"
              :disabled="Boolean(busyIds[task.id])"
              class="inline-flex items-center gap-1 rounded px-2 py-1 text-[11px] font-medium text-rose-500 transition hover:bg-rose-500/15 cursor-pointer disabled:opacity-50"
              @click="triggerTaskAction('cancel-task', task.id)"
            >
              <PuqLoader variant="spinner" v-if="busyIds[task.id]" class="h-3 w-3" />
              <span>{{ busyIds[task.id] ? 'Cancelling...' : 'Cancel' }}</span>
            </button>
            <button
              v-else-if="task.status !== 'running' && task.status !== 'queued'"
              type="button"
              :disabled="Boolean(busyIds[task.id])"
              class="rounded p-1 transition hover:opacity-80 cursor-pointer disabled:opacity-50"
              style="color: var(--puq-text-muted);"
              title="Remove"
              @click="triggerTaskAction('remove-task', task.id)"
            >
              <PuqLoader variant="spinner" v-if="busyIds[task.id]" class="h-3.5 w-3.5" />
              <XCircle v-else class="h-3.5 w-3.5" />
            </button>
          </div>
        </div>

        <div class="mt-2 flex items-center gap-2">
          <PuqLoader v-if="task.status === 'running' || task.status === 'queued'" variant="wave" class="h-4 w-4" />
          <div class="h-1.5 flex-1 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full transition-all duration-200"
              :class="
                task.status === 'failed'
                  ? 'bg-rose-500'
                  : task.status === 'completed'
                    ? 'bg-emerald-500'
                    : task.status === 'cancelled'
                      ? 'bg-amber-500'
                      : task.percent === 0
                        ? 'w-1/2 bg-sky-500 animate-pulse'
                        : 'bg-sky-500'
              "
              :style="
                task.status === 'running' && task.percent === 0
                  ? undefined
                  : { width: `${Math.min(100, Math.max(0, task.percent)).toFixed(1)}%` }
              "
            />
          </div>
        </div>

        <div class="mt-1.5 flex flex-wrap items-center justify-between gap-2 text-[11px]" style="color: var(--puq-text-muted);">
          <span>
            <template v-if="task.bytes_total && task.bytes_total > 0">
              {{ formatBytes(task.bytes_done || 0) }} / {{ formatBytes(task.bytes_total) }}
            </template>
            <template v-else-if="task.layers?.length">
              {{ task.layers.filter((l) => l.percent >= 100).length }}/{{ task.layers.length }} layers
            </template>
            <template v-else>{{ task.kind.replace('_', ' ') }}</template>
          </span>
          <span>
            <template v-if="task.status === 'running'">
              {{ task.percent.toFixed(0) }}%
              <template v-if="formatSpeed(task.speed_bytes_sec)"> · {{ formatSpeed(task.speed_bytes_sec) }}</template>
              <template v-if="formatEta(task.eta_seconds)"> · {{ formatEta(task.eta_seconds) }}</template>
            </template>
            <template v-else>{{ task.percent.toFixed(0) }}%</template>
          </span>
        </div>

        <p v-if="task.error" class="mt-1.5 text-[11px] text-rose-500">{{ task.error }}</p>

        <!-- Expandable Layer Progress + Output Lines -->
        <div
          v-if="expandedIds[task.id]"
          class="mt-2.5 space-y-2 rounded-lg border p-2.5"
          style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
        >
          <div v-if="task.layers?.length" class="space-y-1.5 max-h-40 overflow-y-auto pr-1">
            <div v-for="ly in task.layers" :key="ly.id" class="space-y-0.5 text-[10px]">
              <div class="flex items-center justify-between gap-2 font-mono">
                <span class="text-sky-500">{{ ly.id }}</span>
                <span>{{ ly.status }}</span>
                <span class="truncate max-w-[140px]" style="color: var(--puq-text-muted);">{{ ly.detail || `${ly.percent}%` }}</span>
              </div>
              <div class="h-1 rounded-full overflow-hidden" style="background-color: var(--puq-bg-card);">
                <div
                  class="h-full transition-all"
                  :class="ly.percent >= 100 ? 'bg-emerald-500' : 'bg-sky-500'"
                  :style="{ width: ly.percent + '%' }"
                />
              </div>
            </div>
          </div>
          <pre
            v-if="task.lines?.length"
            class="max-h-36 overflow-y-auto rounded p-2 font-mono text-[10px] whitespace-pre-wrap"
            style="background-color: #0b1120; color: #e2e8f0;"
          >{{ task.lines.join('\n') }}</pre>
        </div>
      </div>
    </div>
  </div>
</template>
