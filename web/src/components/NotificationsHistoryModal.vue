<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, ref, watch } from 'vue'
import {
  AlertCircle,
  AlertTriangle,
  ChevronLeft,
  ChevronRight,
  ChevronsLeft,
  ChevronsRight,
  Filter,
  Info,
  Maximize2,
  Minimize2,
  RefreshCw,
  Trash2,
  X,
} from 'lucide-vue-next'
import type { AppId, NotificationItem } from '../desktop/types'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'

const props = defineProps<{
  open: boolean
  items: NotificationItem[]
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'refresh'): void
  (e: 'clear-all'): Promise<void>
  (e: 'navigate', appId: AppId, section?: string): void
}>()

const maximized = ref(false)
const showFilterBar = ref(false)
const levelFilter = ref<'all' | 'info' | 'warning' | 'error'>('all')
const categoryFilter = ref('all')
const searchText = ref('')
const selectedIDs = ref<string[]>([])
const activeDetail = ref<NotificationItem | null>(null)
const showConfirmClear = ref(false)
const busy = ref(false)
const errMsg = ref<string | null>(null)
const currentPage = ref(1)
const pageSize = 50

const categories = computed(() => {
  const set = new Set<string>()
  for (const item of props.items) {
    if (item.category) set.add(item.category)
  }
  return Array.from(set).sort()
})

const filteredItems = computed(() => {
  const q = searchText.value.trim().toLowerCase()
  return props.items.filter((item) => {
    if (levelFilter.value !== 'all' && item.severity !== levelFilter.value) return false
    if (categoryFilter.value !== 'all' && item.category !== categoryFilter.value) return false
    if (q) {
      const hay = `${item.category} ${item.title} ${item.message} ${item.details || ''}`.toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
})

const totalPages = computed(() => Math.max(1, Math.ceil(filteredItems.value.length / pageSize)))

const pagedItems = computed(() => {
  const page = Math.min(currentPage.value, totalPages.value)
  const start = (page - 1) * pageSize
  return filteredItems.value.slice(start, start + pageSize)
})

const selectedItem = computed(() => {
  if (selectedIDs.value.length !== 1) return null
  return props.items.find((i) => i.id === selectedIDs.value[0]) || null
})

watch(
  () => [levelFilter.value, categoryFilter.value, searchText.value],
  () => {
    currentPage.value = 1
  },
)

function toggleSelectRow(id: string, multi: boolean) {
  if (!multi) {
    selectedIDs.value = [id]
    return
  }
  const idx = selectedIDs.value.indexOf(id)
  if (idx >= 0) selectedIDs.value.splice(idx, 1)
  else selectedIDs.value.push(id)
}

function formatDateTime(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getDate())}/${pad(d.getMonth() + 1)}/${d.getFullYear()} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

function levelLabel(sev: NotificationItem['severity']): string {
  if (sev === 'error') return 'Critical'
  if (sev === 'warning') return 'Warning'
  return 'Info'
}

function parsedMetadataRows(item: NotificationItem): Array<[string, string]> {
  const rows: Array<[string, string]> = []
  if (item.metadata) {
    for (const [k, v] of Object.entries(item.metadata)) {
      rows.push([k, v])
    }
  }
  if (rows.length === 0 && item.details) {
    for (const line of item.details.split('\n')) {
      const idx = line.indexOf(':')
      if (idx > 0 && idx < 40) {
        const key = line.slice(0, idx).trim()
        const val = line.slice(idx + 1).trim()
        if (key && val) rows.push([key, val])
      }
    }
  }
  return rows
}

async function deleteSelected() {
  if (selectedIDs.value.length === 0 || busy.value) return
  busy.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/notifications/delete', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ids: selectedIDs.value }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    selectedIDs.value = []
    emit('refresh')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to delete selected notifications'
  } finally {
    busy.value = false
  }
}

async function confirmClearAll() {
  if (busy.value) return
  busy.value = true
  errMsg.value = null
  try {
    await emit('clear-all')
    selectedIDs.value = []
    showConfirmClear.value = false
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to clear notifications'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div
    v-if="open"
    class="relative flex h-full w-full flex-col overflow-hidden"
    style="background-color: var(--puq-bg-window); color: var(--puq-text);"
  >
    <WindowLoaderOverlay :loading="busy" label="Updating notifications..." />

        <!-- Toolbar -->
        <div class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5 text-xs shrink-0" style="border-color: var(--puq-border);">
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium hover:bg-black/5 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="emit('refresh')"
            >
              <RefreshCw class="h-3.5 w-3.5" />
              Refresh
            </button>
            <button
              type="button"
              :disabled="selectedIDs.length === 0 || busy"
              class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium hover:bg-black/5 disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="deleteSelected"
            >
              <Trash2 class="h-3.5 w-3.5" />
              Delete
            </button>
            <button
              type="button"
              :disabled="items.length === 0 || busy"
              class="rounded-lg border px-3 py-1.5 font-medium hover:bg-black/5 disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="showConfirmClear = true"
            >
              Clear All
            </button>
            <button
              type="button"
              :disabled="!selectedItem"
              class="rounded-lg border px-3 py-1.5 font-medium hover:bg-black/5 disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="selectedItem && (activeDetail = selectedItem)"
            >
              View
            </button>
          </div>

          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 cursor-pointer"
            :class="showFilterBar ? 'bg-[#0077e6]/10 border-[#0077e6] text-[#0077e6]' : 'hover:bg-black/5'"
            :style="!showFilterBar ? { borderColor: 'var(--puq-border-strong)' } : undefined"
            title="Filter notifications"
            @click="showFilterBar = !showFilterBar"
          >
            <Filter class="h-3.5 w-3.5" />
            <span>Filter</span>
          </button>
        </div>

        <!-- Optional Filter Bar -->
        <div
          v-if="showFilterBar"
          class="flex flex-wrap items-center gap-3 border-b px-4 py-2 text-xs shrink-0"
          style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
        >
          <select v-model="levelFilter" class="rounded-lg border px-2.5 py-1" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
            <option value="all">All levels</option>
            <option value="info">Info</option>
            <option value="warning">Warning</option>
            <option value="error">Critical</option>
          </select>
          <select v-model="categoryFilter" class="rounded-lg border px-2.5 py-1" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
            <option value="all">All categories</option>
            <option v-for="cat in categories" :key="cat" :value="cat">{{ cat }}</option>
          </select>
          <input
            v-model="searchText"
            type="text"
            placeholder="Search subject or details..."
            class="flex-1 min-w-[180px] rounded-lg border px-2.5 py-1"
            style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
          />
        </div>

        <InlineErrorAlert v-if="errMsg" :message="errMsg" class="mx-4 mt-2" />

        <!-- Table -->
        <div class="flex-1 overflow-auto text-xs">
          <table class="w-full text-left border-collapse">
            <thead class="sticky top-0 border-b z-10" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <tr>
                <th class="px-4 py-2 w-28">Level</th>
                <th class="px-4 py-2 w-40">Category</th>
                <th class="px-4 py-2">Subject</th>
                <th class="px-4 py-2 w-44">Time</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="item in pagedItems"
                :key="item.id"
                class="border-b cursor-pointer transition-colors"
                :class="selectedIDs.includes(item.id) ? 'bg-[#0077e6]/12' : 'hover:bg-black/5'"
                style="border-color: var(--puq-border);"
                @click="(e) => toggleSelectRow(item.id, e.ctrlKey || e.metaKey)"
                @dblclick="activeDetail = item"
              >
                <td class="px-4 py-2">
                  <span class="inline-flex items-center gap-1.5 font-medium">
                    <AlertTriangle v-if="item.severity === 'error'" class="h-3.5 w-3.5 text-rose-600" />
                    <AlertCircle v-else-if="item.severity === 'warning'" class="h-3.5 w-3.5 text-amber-500" />
                    <Info v-else class="h-3.5 w-3.5 text-[#0077e6]" />
                    {{ levelLabel(item.severity) }}
                  </span>
                </td>
                <td class="px-4 py-2 truncate max-w-[160px]">{{ item.category }}</td>
                <td class="px-4 py-2 truncate max-w-[380px]">{{ item.title }} — {{ item.message }}</td>
                <td class="px-4 py-2 font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ formatDateTime(item.created_at) }}</td>
              </tr>
              <tr v-if="pagedItems.length === 0">
                <td colspan="4" class="px-4 py-12 text-center" style="color: var(--puq-text-muted);">
                  No matching notifications.
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- Pagination & Close Footer -->
        <div
          class="flex flex-wrap items-center justify-between gap-2 border-t px-4 py-2.5 text-xs shrink-0"
          style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
        >
          <div class="flex items-center gap-1">
            <button type="button" :disabled="currentPage <= 1" class="p-1 rounded hover:bg-black/5 disabled:opacity-35 cursor-pointer" @click="currentPage = 1">
              <ChevronsLeft class="h-4 w-4" />
            </button>
            <button type="button" :disabled="currentPage <= 1" class="p-1 rounded hover:bg-black/5 disabled:opacity-35 cursor-pointer" @click="currentPage = Math.max(1, currentPage - 1)">
              <ChevronLeft class="h-4 w-4" />
            </button>
            <span class="px-2 font-mono font-semibold">{{ currentPage }} / {{ totalPages }}</span>
            <button type="button" :disabled="currentPage >= totalPages" class="p-1 rounded hover:bg-black/5 disabled:opacity-35 cursor-pointer" @click="currentPage = Math.min(totalPages, currentPage + 1)">
              <ChevronRight class="h-4 w-4" />
            </button>
            <button type="button" :disabled="currentPage >= totalPages" class="p-1 rounded hover:bg-black/5 disabled:opacity-35 cursor-pointer" @click="currentPage = totalPages">
              <ChevronsRight class="h-4 w-4" />
            </button>
          </div>

          <div class="flex items-center gap-3">
            <span style="color: var(--puq-text-muted);">{{ filteredItems.length }} items</span>
            <button type="button" class="p-1 rounded hover:bg-black/5 cursor-pointer" title="Refresh" @click="emit('refresh')">
              <RefreshCw class="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              class="rounded-full border px-4 py-1.5 font-medium hover:bg-black/5 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="emit('close')"
            >
              Close
            </button>
          </div>
        </div>

      <!-- Event Detail Modal (ref-004) -->
      <div
        v-if="activeDetail"
        class="fixed inset-0 z-[85] flex items-center justify-center bg-slate-950/35 p-4"
        @click.self="activeDetail = null"
      >
        <div
          class="w-full max-w-lg rounded-2xl border p-5 shadow-2xl space-y-4 text-xs"
          style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
        >
          <div class="flex items-center justify-between border-b pb-2.5" style="border-color: var(--puq-border);">
            <h3 class="text-sm font-semibold">Event Detail</h3>
            <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="activeDetail = null">
              <X class="h-4 w-4" />
            </button>
          </div>

          <div class="grid gap-1.5 sm:grid-cols-[100px_1fr]">
            <span style="color: var(--puq-text-muted);">Category:</span>
            <span class="font-medium">{{ activeDetail.category }}</span>
            <span style="color: var(--puq-text-muted);">Subject:</span>
            <span class="font-medium">{{ activeDetail.title }}</span>
            <span style="color: var(--puq-text-muted);">Time:</span>
            <span class="font-mono">{{ formatDateTime(activeDetail.created_at) }}</span>
          </div>

          <div class="border-t pt-3 space-y-2" style="border-color: var(--puq-border);">
            <p class="leading-relaxed">{{ activeDetail.message }}</p>
            <div v-if="parsedMetadataRows(activeDetail).length > 0" class="rounded-lg border p-2.5 space-y-1" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <div v-for="[k, v] in parsedMetadataRows(activeDetail)" :key="k" class="flex gap-2">
                <span class="font-semibold">{{ k }}:</span>
                <span class="font-mono">{{ v }}</span>
              </div>
            </div>
            <pre
              v-else-if="activeDetail.details"
              class="rounded-lg border p-2.5 text-[11px] font-mono whitespace-pre-wrap"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
            >{{ activeDetail.details }}</pre>
          </div>

          <div class="flex justify-end gap-2 pt-2">
            <button
              v-if="activeDetail.action_app"
              type="button"
              class="rounded-full bg-[#0077e6] px-4 py-1.5 font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
              @click="emit('navigate', activeDetail.action_app, activeDetail.action_section || undefined); activeDetail = null; emit('close')"
            >
              Open {{ activeDetail.action_app }}
            </button>
            <button
              type="button"
              class="rounded-full border px-4 py-1.5 font-medium hover:bg-black/5 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="activeDetail = null"
            >
              Close
            </button>
          </div>
        </div>
      </div>

      <!-- Clear All Confirmation -->
      <div
        v-if="showConfirmClear"
        class="fixed inset-0 z-[85] flex items-center justify-center bg-slate-950/35 p-4"
        @click.self="!busy && (showConfirmClear = false)"
      >
        <div
          class="w-full max-w-sm rounded-2xl border p-6 shadow-2xl space-y-4 text-xs"
          style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
        >
          <p class="leading-relaxed">All desktop notifications will be cleared. Are you sure you want to continue?</p>
          <div class="flex justify-end gap-2">
            <button type="button" class="rounded-full border px-4 py-1.5 font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="showConfirmClear = false">Cancel</button>
            <button type="button" class="rounded-full bg-[#cc2929] px-5 py-1.5 font-semibold text-white hover:bg-[#b52222] cursor-pointer" @click="confirmClearAll">Clear All</button>
          </div>
        </div>
      </div>
  </div>
</template>
