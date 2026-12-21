<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Archive,
  ArrowDownToLine,
  ArrowUpFromLine,
  CheckCircle2,
  Copy,
  FolderInput,
  Loader2,
  PackageOpen,
  RefreshCw,
  Trash2,
  X,
  XCircle,
} from 'lucide-vue-next'
import type { ClientDownloadItem, ClientUploadItem, FileTask } from '../desktop/types'

const props = defineProps<{
  open: boolean
  uploads: ClientUploadItem[]
  downloads: ClientDownloadItem[]
  tasks: FileTask[]
  initialTab?: 'upload' | 'download' | 'background'
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'refresh'): void
  (e: 'cancel-upload', id: string): void
  (e: 'remove-upload', id: string): void
  (e: 'clear-uploads'): void
  (e: 'remove-download', id: string): void
  (e: 'clear-downloads'): void
  (e: 'cancel-task', id: string): void
  (e: 'remove-task', id: string): void
  (e: 'clear-tasks'): void
}>()

const activeTab = ref<'upload' | 'download' | 'background'>(props.initialTab ?? 'background')

watch(
  () => props.initialTab,
  (val) => {
    if (val) activeTab.value = val
  }
)

watch(
  () => [props.uploads.length, props.downloads.length, props.tasks.length] as const,
  ([uLen, dLen, tLen]) => {
    if (props.open) return
    if (props.uploads.some((u) => u.status === 'uploading' || u.status === 'queued')) {
      activeTab.value = 'upload'
    } else if (props.downloads.some((d) => d.status === 'downloading' || d.status === 'failed')) {
      activeTab.value = 'download'
    } else if (props.tasks.some((t) => t.status === 'running' || t.status === 'queued')) {
      activeTab.value = 'background'
    } else if (uLen > 0 && tLen === 0 && dLen === 0) {
      activeTab.value = 'upload'
    }
  }
)

function handleEscape(e: KeyboardEvent) {
  if (e.key === 'Escape' && props.open) emit('close')
}

onMounted(() => window.addEventListener('keydown', handleEscape))
onBeforeUnmount(() => window.removeEventListener('keydown', handleEscape))

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`
}

function formatSpeed(bps: number): string {
  if (!bps || bps <= 0) return '0 B/s'
  return `${formatBytes(bps)}/s`
}

function formatEta(sec: number): string {
  if (!sec || sec <= 0) return '--'
  if (sec < 60) return `${sec}s left`
  const mins = Math.floor(sec / 60)
  const rem = sec % 60
  if (mins < 60) return `${mins}m ${rem}s left`
  const hrs = Math.floor(mins / 60)
  return `${hrs}h ${mins % 60}m left`
}

function taskIcon(kind: string) {
  switch (kind) {
    case 'copy':
      return Copy
    case 'move':
      return FolderInput
    case 'compress':
      return Archive
    case 'extract':
      return PackageOpen
    case 'delete':
      return Trash2
    default:
      return RefreshCw
  }
}

function statusBadgeClass(status: string): string {
  switch (status) {
    case 'running':
    case 'uploading':
    case 'downloading':
      return 'bg-sky-500/15 text-sky-400 border-sky-500/30'
    case 'queued':
      return 'bg-amber-500/15 text-amber-400 border-amber-500/30'
    case 'completed':
      return 'bg-emerald-500/15 text-emerald-400 border-emerald-500/30'
    case 'failed':
      return 'bg-rose-500/15 text-rose-400 border-rose-500/30'
    default:
      return 'bg-slate-500/15 text-slate-400 border-slate-500/30'
  }
}

const activeUploadCount = computed(
  () => props.uploads.filter((u) => u.status === 'uploading' || u.status === 'queued').length
)
const activeDownloadCount = computed(
  () => props.downloads.filter((d) => d.status === 'downloading').length
)
const activeTaskCount = computed(
  () => props.tasks.filter((t) => t.status === 'running' || t.status === 'queued').length
)

const hasCompletedUploads = computed(() =>
  props.uploads.some((u) => u.status !== 'uploading' && u.status !== 'queued')
)
const hasCompletedDownloads = computed(() =>
  props.downloads.some((d) => d.status !== 'downloading')
)
const hasCompletedTasks = computed(() =>
  props.tasks.some((t) => t.status !== 'running' && t.status !== 'queued')
)

function clearActiveTab() {
  if (activeTab.value === 'upload') emit('clear-uploads')
  else if (activeTab.value === 'download') emit('clear-downloads')
  else if (activeTab.value === 'background') emit('clear-tasks')
}
</script>

<template>
  <!-- Desktop window interior for file upload/download/background tasks -->
  <div
    v-if="open"
    class="flex h-full w-full flex-col overflow-hidden bg-slate-900"
  >
    <!-- Tabs + Refresh -->
    <div class="flex items-center justify-between border-b border-slate-800 bg-slate-950/40 px-3 pt-1.5">
      <div class="flex items-center gap-1 overflow-x-auto">
        <button
          type="button"
          class="flex items-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-2 text-xs font-medium transition cursor-pointer"
          :class="
            activeTab === 'upload'
              ? 'border-sky-500 text-sky-400'
              : 'border-transparent text-slate-400 hover:text-slate-200'
          "
          @click="activeTab = 'upload'"
        >
          <ArrowUpFromLine class="h-3.5 w-3.5" />
          <span>Upload Queue</span>
          <span
            v-if="uploads.length"
            class="rounded-full bg-slate-800 px-1.5 py-0.5 text-[10px] font-semibold"
          >
            {{ activeUploadCount || uploads.length }}
          </span>
        </button>

        <button
          type="button"
          class="flex items-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-2 text-xs font-medium transition cursor-pointer"
          :class="
            activeTab === 'download'
              ? 'border-sky-500 text-sky-400'
              : 'border-transparent text-slate-400 hover:text-slate-200'
          "
          @click="activeTab = 'download'"
        >
          <ArrowDownToLine class="h-3.5 w-3.5" />
          <span>Download Queue</span>
          <span
            v-if="downloads.length"
            class="rounded-full bg-slate-800 px-1.5 py-0.5 text-[10px] font-semibold"
          >
            {{ activeDownloadCount || downloads.length }}
          </span>
        </button>

        <button
          type="button"
          class="flex items-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-2 text-xs font-medium transition cursor-pointer"
          :class="
            activeTab === 'background'
              ? 'border-sky-500 text-sky-400'
              : 'border-transparent text-slate-400 hover:text-slate-200'
          "
          @click="activeTab = 'background'"
        >
          <Copy class="h-3.5 w-3.5" />
          <span>Background Task</span>
          <span
            v-if="tasks.length"
            class="rounded-full bg-slate-800 px-1.5 py-0.5 text-[10px] font-semibold"
          >
            {{ activeTaskCount || tasks.length }}
          </span>
        </button>
      </div>
      <button
        type="button"
        class="rounded-md p-1.5 text-slate-400 transition hover:bg-slate-800 hover:text-slate-100 cursor-pointer"
        title="Refresh tasks"
        @click="emit('refresh')"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>

    <!-- Toolbar -->
    <div
      class="flex items-center justify-between border-b border-slate-800/80 px-4 py-2 text-xs"
    >
      <span class="text-slate-400">
        <template v-if="activeTab === 'upload'">{{ uploads.length }} upload item(s)</template>
        <template v-else-if="activeTab === 'download'">{{ downloads.length }} download item(s)</template>
        <template v-else>{{ tasks.length }} background task(s)</template>
      </span>
      <button
        type="button"
        class="rounded border border-slate-700/80 px-2.5 py-1 text-xs font-medium text-slate-300 transition hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
        :disabled="
          (activeTab === 'upload' && !hasCompletedUploads) ||
          (activeTab === 'download' && !hasCompletedDownloads) ||
          (activeTab === 'background' && !hasCompletedTasks)
        "
        @click="clearActiveTab"
      >
        Clear completed items
      </button>
    </div>

    <!-- Body -->
    <div class="min-h-[240px] flex-1 space-y-2.5 overflow-y-auto p-4">
      <!-- Upload Queue -->
      <template v-if="activeTab === 'upload'">
        <div v-if="uploads.length === 0" class="flex flex-col items-center justify-center py-10 text-center">
          <ArrowUpFromLine class="mb-2 h-8 w-8 text-slate-500" />
          <p class="text-sm font-medium text-slate-300">No uploads in queue</p>
          <p class="mt-1 text-xs text-slate-500">Use Upload or drag files into the file list to upload.</p>
        </div>
        <div
          v-for="item in uploads"
          :key="item.id"
          class="rounded-lg border border-slate-800 bg-slate-950/40 p-3"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2">
                <span class="truncate text-xs font-semibold text-slate-100">{{ item.name }}</span>
                <span
                  class="rounded border px-1.5 py-0.5 text-[10px] font-medium capitalize"
                  :class="statusBadgeClass(item.status)"
                >
                  {{ item.status }}
                </span>
              </div>
              <div class="mt-0.5 truncate text-[11px] text-slate-400">
                To: {{ item.dest }}{{ item.relativePath ? ` (${item.relativePath})` : '' }}
              </div>
            </div>
            <button
              v-if="item.status === 'uploading' || item.status === 'queued'"
              type="button"
              class="rounded px-2 py-1 text-[11px] font-medium text-rose-400 transition hover:bg-rose-500/15"
              @click="emit('cancel-upload', item.id)"
            >
              Cancel
            </button>
            <button
              v-else
              type="button"
              class="rounded p-1 text-slate-400 transition hover:bg-slate-800 hover:text-slate-200"
              title="Remove"
              @click="emit('remove-upload', item.id)"
            >
              <XCircle class="h-3.5 w-3.5" />
            </button>
          </div>
          <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
            <div
              class="h-full transition-all duration-150"
              :class="
                item.status === 'failed'
                  ? 'bg-rose-500'
                  : item.status === 'completed'
                    ? 'bg-emerald-500'
                    : 'bg-sky-500'
              "
              :style="{ width: `${Math.min(100, Math.max(0, item.percent)).toFixed(1)}%` }"
            />
          </div>
          <div class="mt-1.5 flex items-center justify-between text-[11px] text-slate-400">
            <span>{{ formatBytes(item.loadedBytes) }} / {{ formatBytes(item.sizeBytes) }}</span>
            <span>
              <template v-if="item.status === 'uploading'">
                {{ formatSpeed(item.speedBytesSec) }} · {{ formatEta(item.etaSeconds) }}
              </template>
              <template v-else>{{ item.percent.toFixed(0) }}%</template>
            </span>
          </div>
          <p v-if="item.error" class="mt-1 text-[11px] text-rose-400">{{ item.error }}</p>
        </div>
      </template>

      <!-- Download Queue -->
      <template v-else-if="activeTab === 'download'">
        <div v-if="downloads.length === 0" class="flex flex-col items-center justify-center py-10 text-center">
          <ArrowDownToLine class="mb-2 h-8 w-8 text-slate-500" />
          <p class="text-sm font-medium text-slate-300">No downloads yet</p>
          <p class="mt-1 text-xs text-slate-500">Selected files and folders will appear here when downloaded.</p>
        </div>
        <div
          v-for="item in downloads"
          :key="item.id"
          class="rounded-lg border border-slate-800 bg-slate-950/40 p-3"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2">
                <span class="truncate text-xs font-semibold text-slate-100">{{ item.name }}</span>
                <span
                  class="rounded border px-1.5 py-0.5 text-[10px] font-medium capitalize"
                  :class="statusBadgeClass(item.status)"
                >
                  {{ item.status }}
                </span>
              </div>
              <div class="mt-0.5 text-[11px] text-slate-400">
                {{ item.paths.length }} item(s) · {{ formatBytes(item.loadedBytes || item.sizeBytes) }}
              </div>
            </div>
            <button
              v-if="item.status !== 'downloading'"
              type="button"
              class="rounded p-1 text-slate-400 transition hover:bg-slate-800 hover:text-slate-200"
              title="Remove"
              @click="emit('remove-download', item.id)"
            >
              <XCircle class="h-3.5 w-3.5" />
            </button>
          </div>
          <p v-if="item.error" class="mt-1.5 text-[11px] text-rose-400">{{ item.error }}</p>
        </div>
      </template>

      <!-- Background Tasks -->
      <template v-else-if="activeTab === 'background'">
        <div v-if="tasks.length === 0" class="flex flex-col items-center justify-center py-10 text-center">
          <Copy class="mb-2 h-8 w-8 text-slate-500" />
          <p class="text-sm font-medium text-slate-300">No background tasks</p>
          <p class="mt-1 text-xs text-slate-500">
            Copy, Move, Archive, Extract, and Delete operations run in the background with live progress.
          </p>
        </div>
        <div
          v-for="task in tasks"
          :key="task.id"
          class="rounded-lg border border-slate-800 bg-slate-950/40 p-3"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="flex min-w-0 flex-1 items-start gap-2.5">
              <div class="mt-0.5 rounded-lg bg-slate-800/80 p-1.5 text-sky-400">
                <component :is="taskIcon(task.kind)" class="h-4 w-4" />
              </div>
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="truncate text-xs font-semibold text-slate-100">{{ task.title }}</span>
                  <span
                    class="rounded border px-1.5 py-0.5 text-[10px] font-medium capitalize"
                    :class="statusBadgeClass(task.status)"
                  >
                    {{ task.status }}
                  </span>
                </div>
                <div v-if="task.destination" class="mt-0.5 truncate text-[11px] text-slate-400">
                  Destination: {{ task.destination }}
                </div>
                <div v-if="task.current_item && task.status === 'running'" class="mt-0.5 truncate text-[11px] text-sky-400">
                  Processing: {{ task.current_item }}
                </div>
              </div>
            </div>
            <button
              v-if="(task.status === 'running' || task.status === 'queued') && task.can_cancel"
              type="button"
              class="shrink-0 rounded px-2 py-1 text-[11px] font-medium text-rose-400 transition hover:bg-rose-500/15"
              @click="emit('cancel-task', task.id)"
            >
              Cancel
            </button>
            <button
              v-else-if="task.status !== 'running' && task.status !== 'queued'"
              type="button"
              class="shrink-0 rounded p-1 text-slate-400 transition hover:bg-slate-800 hover:text-slate-200"
              title="Remove"
              @click="emit('remove-task', task.id)"
            >
              <XCircle class="h-3.5 w-3.5" />
            </button>
          </div>

          <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
            <div
              class="h-full transition-all duration-200"
              :class="
                task.status === 'failed'
                  ? 'bg-rose-500'
                  : task.status === 'completed'
                    ? 'bg-emerald-500'
                    : task.status === 'cancelled'
                      ? 'bg-amber-500'
                      : 'bg-sky-500'
              "
              :style="{ width: `${Math.min(100, Math.max(0, task.percent)).toFixed(1)}%` }"
            />
          </div>

          <div class="mt-1.5 flex flex-wrap items-center justify-between gap-2 text-[11px] text-slate-400">
            <span>
              {{ task.files_done }}/{{ task.files_total }} files
              <template v-if="task.bytes_total > 0">
                · {{ formatBytes(task.bytes_done) }} / {{ formatBytes(task.bytes_total) }}
              </template>
            </span>
            <span>
              <template v-if="task.status === 'running'">
                {{ task.percent.toFixed(1) }}% · {{ formatSpeed(task.speed_bytes_sec) }} ·
                {{ formatEta(task.eta_seconds) }}
              </template>
              <template v-else>{{ task.percent.toFixed(0) }}%</template>
            </span>
          </div>
          <p v-if="task.error" class="mt-1.5 text-[11px] text-rose-400">{{ task.error }}</p>
        </div>
      </template>
    </div>
  </div>
</template>
