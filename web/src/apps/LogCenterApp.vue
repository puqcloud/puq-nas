<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AlertTriangle,
  Archive,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  FileText,
  Folder,
  HardDrive,
  RefreshCw,
  ScrollText,
  Search,
  Settings,
  ShieldCheck,
  X,
} from 'lucide-vue-next'
import ActionButton from '../components/ActionButton.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import type { LogCenterEntry, LogOverview, LogSourceMeta } from '../desktop/types'

const emit = defineEmits<{
  (e: 'open-settings'): void
  (e: 'open-storage-locations'): void
}>()

const overview = ref<LogOverview | null>(null)
const entries = ref<LogCenterEntry[]>([])
const sources = ref<string[]>([])
const sourceGroups = ref<LogSourceMeta[]>([])
const sourceFilter = ref('')
const expandedGroups = ref<Record<string, boolean>>({
  vmm_guests: false,
  cm_containers: false,
  apps_packages: false,
})
const totalMatches = ref(0)
const loading = ref(true)
const refreshing = ref(false)
const syncing = ref(false)
const err = ref('')
let activeFetchSeq = 0

const activeCategory = ref<string>('all')
const activeSource = ref<string>('')
const activeLevel = ref<string>('ALL')
const searchQuery = ref('')
const includeArchived = ref(false)
const autoRefresh = ref(false)
const selectedEntry = ref<LogCenterEntry | null>(null)
const copied = ref(false)

let refreshTimer: number | undefined
let searchDebounce: number | undefined

const CATEGORIES = [
  { id: 'all', label: 'All Logs' },
  { id: 'system', label: 'System & Kernel' },
  { id: 'storage', label: 'Storage & File Services' },
  { id: 'vms', label: 'Virtual Machine Manager' },
  { id: 'docker', label: 'Container Manager' },
  { id: 'apps', label: 'App Center & Packages' },
  { id: 'audit', label: 'Audit & Security' },
]

const groupedSources = computed(() => {
  const q = sourceFilter.value.trim().toLowerCase()
  const metas: LogSourceMeta[] =
    sourceGroups.value.length > 0
      ? sourceGroups.value
      : sources.value.map((s) => ({ source: s, category: 'system', group: 'system' }))

  const catMatch = (m: LogSourceMeta) => activeCategory.value === 'all' || m.category === activeCategory.value
  const textMatch = (m: LogSourceMeta) => !q || m.source.toLowerCase().includes(q)

  const filtered = metas.filter((m) => catMatch(m) && textMatch(m))
  const core: LogSourceMeta[] = []
  const vmGuests: LogSourceMeta[] = []
  const containers: LogSourceMeta[] = []
  const appPackages: LogSourceMeta[] = []

  for (const m of filtered) {
    if (m.group === 'vmm_guests') vmGuests.push(m)
    else if (m.group === 'cm_containers') containers.push(m)
    else if (m.group === 'apps_packages') appPackages.push(m)
    else core.push(m)
  }

  return { core, vmGuests, containers, appPackages }
})

function toggleGroup(key: string) {
  expandedGroups.value = { ...expandedGroups.value, [key]: !expandedGroups.value[key] }
}

function fmtBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`
}

const usedPct = computed(() => {
  const used = overview.value?.used_bytes ?? 0
  const maxB = overview.value?.max_total_bytes ?? 0
  if (!maxB || used <= 0) return 0
  return Math.min(100, (used / maxB) * 100)
})

const barColor = computed(() => {
  if (usedPct.value >= 90) return 'bg-rose-500'
  if (usedPct.value >= 75) return 'bg-amber-500'
  return 'bg-sky-500'
})

function levelClass(lvl: string): string {
  switch (lvl.toUpperCase()) {
    case 'ERROR':
      return 'bg-rose-500/15 text-rose-400 border-rose-500/30'
    case 'WARN':
      return 'bg-amber-500/15 text-amber-400 border-amber-500/30'
    case 'DEBUG':
      return 'bg-indigo-500/15 text-indigo-400 border-indigo-500/30'
    default:
      return 'bg-emerald-500/15 text-emerald-400 border-emerald-500/30'
  }
}

async function fetchAll(quiet = false) {
  const seq = ++activeFetchSeq
  if (!quiet && overview.value === null) loading.value = true
  refreshing.value = true
  err.value = ''
  try {
    const qs = new URLSearchParams({
      category: activeCategory.value,
      level: activeLevel.value,
      limit: '400',
    })
    if (activeSource.value) qs.set('source', activeSource.value)
    if (searchQuery.value.trim()) qs.set('q', searchQuery.value.trim())
    if (includeArchived.value) qs.set('include_archived', 'true')

    const [ovRes, entRes] = await Promise.all([
      fetchWithTimeout('/api/v1/logs/overview', { cache: 'no-store' }, 8000),
      fetchWithTimeout(`/api/v1/logs/entries?${qs.toString()}`, { cache: 'no-store' }, 8000),
    ])
    const ovJson = (await ovRes.json()) as LogOverview & { error?: string }
    const entJson = (await entRes.json()) as {
      entries: LogCenterEntry[]
      total: number
      sources: string[]
      source_groups?: LogSourceMeta[]
      error?: string
    }
    if (seq !== activeFetchSeq) return
    if (!ovRes.ok) throw new Error(ovJson.error || `Overview HTTP ${ovRes.status}`)
    if (!entRes.ok) throw new Error(entJson.error || `Entries HTTP ${entRes.status}`)

    overview.value = ovJson
    entries.value = entJson.entries ?? []
    totalMatches.value = entJson.total ?? entries.value.length
    sources.value = entJson.sources ?? []
    sourceGroups.value = entJson.source_groups ?? []
  } catch (e) {
    if (seq === activeFetchSeq) {
      err.value = e instanceof Error ? e.message : 'Failed to load logs'
    }
  } finally {
    if (seq === activeFetchSeq) {
      loading.value = false
      refreshing.value = false
    }
  }
}

async function syncNow() {
  if (syncing.value) return
  syncing.value = true
  err.value = ''
  try {
    await fetchWithTimeout('/api/v1/logs/sync', { method: 'POST' }, 8000)
    await fetchAll(true)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to synchronize logs'
  } finally {
    syncing.value = false
  }
}

function selectCategory(id: string) {
  activeCategory.value = id
  activeSource.value = ''
  void fetchAll()
}

function selectSource(src: string) {
  activeSource.value = activeSource.value === src ? '' : src
  void fetchAll()
}

function exportLogs() {
  const qs = new URLSearchParams()
  if (activeCategory.value !== 'all') qs.set('category', activeCategory.value)
  window.open(`/api/v1/logs/export?${qs.toString()}`, '_blank')
}

function copyEntry(entry: LogCenterEntry) {
  const line = `${entry.timestamp} [${entry.level}] [${entry.category}/${entry.source}] ${entry.message}`
  navigator.clipboard?.writeText(line)
  copied.value = true
  window.setTimeout(() => {
    copied.value = false
  }, 1500)
}

watch([activeLevel, includeArchived], () => {
  void fetchAll()
})

watch(searchQuery, () => {
  if (searchDebounce) window.clearTimeout(searchDebounce)
  searchDebounce = window.setTimeout(() => {
    void fetchAll()
  }, 240)
})

watch(autoRefresh, (enabled) => {
  if (refreshTimer) window.clearInterval(refreshTimer)
  refreshTimer = undefined
  if (enabled) {
    refreshTimer = window.setInterval(() => {
      void fetchAll(true)
    }, 4000)
  }
})

onMounted(() => {
  void fetchAll()
})

onBeforeUnmount(() => {
  if (refreshTimer) window.clearInterval(refreshTimer)
  if (searchDebounce) window.clearTimeout(searchDebounce)
})
</script>

<template>
  <div class="relative flex h-full flex-col overflow-hidden bg-slate-900 text-slate-100 select-none">
    <!-- Top Toolbar -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 bg-slate-950/60 px-3 py-2">
      <div class="flex flex-wrap items-center gap-2">
        <div class="flex items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1 text-xs">
          <span class="text-slate-400">Level:</span>
          <select v-model="activeLevel" class="bg-transparent font-medium text-slate-100 outline-none">
            <option value="ALL">All Levels</option>
            <option value="ERROR">Error</option>
            <option value="WARN">Warning+</option>
            <option value="INFO">Info+</option>
            <option value="DEBUG">Debug+</option>
          </select>
        </div>

        <div class="relative w-56">
          <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
          <input
            v-model="searchQuery"
            type="text"
            placeholder="Search logs..."
            class="w-full rounded-lg border border-slate-800 bg-slate-900 py-1 pr-7 pl-8 text-xs text-slate-100 placeholder-slate-500 outline-none focus:border-sky-500"
          />
          <button
            v-if="searchQuery"
            type="button"
            class="absolute top-1/2 right-2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
            @click="searchQuery = ''"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>

        <label class="flex cursor-pointer items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1 text-xs text-slate-300">
          <input v-model="includeArchived" type="checkbox" class="rounded" />
          <Archive class="h-3.5 w-3.5 text-slate-400" />
          <span>Include .gz archives</span>
        </label>
      </div>

      <div class="flex items-center gap-1.5">
        <label class="flex cursor-pointer items-center gap-1.5 rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1 text-xs text-slate-300">
          <input v-model="autoRefresh" type="checkbox" class="rounded" />
          <span>Auto-refresh</span>
        </label>
        <ActionButton size="xs" :loading="syncing || refreshing" @click="syncNow()">
          <RefreshCw class="h-3.5 w-3.5" />
          Refresh
        </ActionButton>
        <ActionButton size="xs" @click="exportLogs">
          <Download class="h-3.5 w-3.5" />
          Export (.tar.gz)
        </ActionButton>
        <ActionButton size="xs" variant="primary" @click="emit('open-settings')">
          <Settings class="h-3.5 w-3.5" />
          Log Settings
        </ActionButton>
      </div>
    </div>

    <!-- Split Body -->
    <div class="relative flex min-h-0 flex-1 overflow-hidden">
      <!-- Left Categories & Files Sidebar -->
      <aside class="flex w-60 shrink-0 flex-col justify-between overflow-y-auto border-r border-slate-800 bg-slate-950/40 p-2.5">
        <div class="space-y-4">
          <div class="space-y-1">
            <div class="px-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">Categories</div>
            <button
              v-for="c in CATEGORIES"
              :key="c.id"
              type="button"
              class="flex w-full items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs transition"
              :class="activeCategory === c.id ? 'bg-sky-500/20 text-sky-300 font-medium' : 'text-slate-300 hover:bg-slate-800/70'"
              @click="selectCategory(c.id)"
            >
              <span class="flex items-center gap-2 truncate">
                <ScrollText class="h-3.5 w-3.5 shrink-0 text-sky-400" />
                <span class="truncate">{{ c.label }}</span>
              </span>
              <span
                v-if="c.id !== 'all'"
                class="text-[10px] font-mono text-slate-400"
              >
                {{ overview?.categories.find((x) => x.category === c.id)?.file_count ?? 0 }}
              </span>
            </button>
          </div>

          <div v-if="sources.length > 0" class="space-y-1.5">
            <div class="flex items-center justify-between px-2">
              <span class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">Log Sources</span>
              <button
                v-if="activeSource"
                type="button"
                class="text-[10px] text-sky-400 hover:underline cursor-pointer"
                @click="activeSource = ''; void fetchAll()"
              >
                Clear
              </button>
            </div>

            <div v-if="sources.length > 10" class="px-1">
              <input
                v-model="sourceFilter"
                type="text"
                placeholder="Filter sources..."
                class="w-full rounded border border-slate-800 bg-slate-900 px-2 py-1 text-[11px] text-slate-200 placeholder-slate-500 outline-none focus:border-sky-500"
              />
            </div>

            <!-- Core Service Sources -->
            <button
              v-for="m in groupedSources.core"
              :key="m.source"
              type="button"
              class="flex w-full items-center gap-2 rounded-lg px-2.5 py-1 text-left text-xs transition cursor-pointer"
              :class="activeSource === m.source ? 'bg-sky-500/20 text-sky-300 font-medium' : 'text-slate-400 hover:bg-slate-800/70 hover:text-slate-200'"
              @click="selectSource(m.source)"
            >
              <FileText class="h-3 w-3 shrink-0" />
              <span class="truncate font-mono">{{ m.source }}</span>
            </button>

            <!-- Collapsible Virtual Machines Group -->
            <div v-if="groupedSources.vmGuests.length > 0" class="pt-1">
              <button
                type="button"
                class="flex w-full items-center justify-between rounded-lg px-2 py-1 text-left text-[11px] font-medium text-slate-300 hover:bg-slate-800/70 cursor-pointer"
                @click="toggleGroup('vmm_guests')"
              >
                <span class="flex items-center gap-1.5 truncate">
                  <ChevronDown v-if="expandedGroups.vmm_guests || sourceFilter.trim()" class="h-3.5 w-3.5 shrink-0 text-slate-400" />
                  <ChevronRight v-else class="h-3.5 w-3.5 shrink-0 text-slate-400" />
                  <Folder class="h-3.5 w-3.5 shrink-0 text-indigo-400" />
                  <span class="truncate">Virtual Machines</span>
                </span>
                <span class="text-[10px] font-mono text-slate-500">{{ groupedSources.vmGuests.length }}</span>
              </button>
              <div v-if="expandedGroups.vmm_guests || sourceFilter.trim()" class="mt-0.5 space-y-0.5 pl-3">
                <button
                  v-for="m in groupedSources.vmGuests"
                  :key="m.source"
                  type="button"
                  class="flex w-full items-center gap-2 rounded-lg px-2 py-1 text-left text-[11px] transition cursor-pointer"
                  :class="activeSource === m.source ? 'bg-sky-500/20 text-sky-300 font-medium' : 'text-slate-400 hover:bg-slate-800/70 hover:text-slate-200'"
                  @click="selectSource(m.source)"
                >
                  <FileText class="h-3 w-3 shrink-0" />
                  <span class="truncate font-mono">{{ m.source }}</span>
                </button>
              </div>
            </div>

            <!-- Collapsible Containers Group -->
            <div v-if="groupedSources.containers.length > 0" class="pt-1">
              <button
                type="button"
                class="flex w-full items-center justify-between rounded-lg px-2 py-1 text-left text-[11px] font-medium text-slate-300 hover:bg-slate-800/70 cursor-pointer"
                @click="toggleGroup('cm_containers')"
              >
                <span class="flex items-center gap-1.5 truncate">
                  <ChevronDown v-if="expandedGroups.cm_containers || sourceFilter.trim()" class="h-3.5 w-3.5 shrink-0 text-slate-400" />
                  <ChevronRight v-else class="h-3.5 w-3.5 shrink-0 text-slate-400" />
                  <Folder class="h-3.5 w-3.5 shrink-0 text-sky-400" />
                  <span class="truncate">Containers</span>
                </span>
                <span class="text-[10px] font-mono text-slate-500">{{ groupedSources.containers.length }}</span>
              </button>
              <div v-if="expandedGroups.cm_containers || sourceFilter.trim()" class="mt-0.5 space-y-0.5 pl-3">
                <button
                  v-for="m in groupedSources.containers"
                  :key="m.source"
                  type="button"
                  class="flex w-full items-center gap-2 rounded-lg px-2 py-1 text-left text-[11px] transition cursor-pointer"
                  :class="activeSource === m.source ? 'bg-sky-500/20 text-sky-300 font-medium' : 'text-slate-400 hover:bg-slate-800/70 hover:text-slate-200'"
                  @click="selectSource(m.source)"
                >
                  <FileText class="h-3 w-3 shrink-0" />
                  <span class="truncate font-mono">{{ m.source }}</span>
                </button>
              </div>
            </div>

            <!-- Collapsible Installed Apps Group -->
            <div v-if="groupedSources.appPackages.length > 0" class="pt-1">
              <button
                type="button"
                class="flex w-full items-center justify-between rounded-lg px-2 py-1 text-left text-[11px] font-medium text-slate-300 hover:bg-slate-800/70 cursor-pointer"
                @click="toggleGroup('apps_packages')"
              >
                <span class="flex items-center gap-1.5 truncate">
                  <ChevronDown v-if="expandedGroups.apps_packages || sourceFilter.trim()" class="h-3.5 w-3.5 shrink-0 text-slate-400" />
                  <ChevronRight v-else class="h-3.5 w-3.5 shrink-0 text-slate-400" />
                  <Folder class="h-3.5 w-3.5 shrink-0 text-emerald-400" />
                  <span class="truncate">Installed Apps</span>
                </span>
                <span class="text-[10px] font-mono text-slate-500">{{ groupedSources.appPackages.length }}</span>
              </button>
              <div v-if="expandedGroups.apps_packages || sourceFilter.trim()" class="mt-0.5 space-y-0.5 pl-3">
                <button
                  v-for="m in groupedSources.appPackages"
                  :key="m.source"
                  type="button"
                  class="flex w-full items-center gap-2 rounded-lg px-2 py-1 text-left text-[11px] transition cursor-pointer"
                  :class="activeSource === m.source ? 'bg-sky-500/20 text-sky-300 font-medium' : 'text-slate-400 hover:bg-slate-800/70 hover:text-slate-200'"
                  @click="selectSource(m.source)"
                >
                  <FileText class="h-3 w-3 shrink-0" />
                  <span class="truncate font-mono">{{ m.source }}</span>
                </button>
              </div>
            </div>
          </div>
        </div>

        <!-- Log Quota Bar (Windows-style) -->
        <div
          v-if="overview"
          class="mt-4 rounded-lg border border-slate-800 bg-slate-900/80 p-2.5 space-y-1.5 text-[11px]"
          :title="`Used: ${fmtBytes(overview.used_bytes)} / Limit: ${fmtBytes(overview.max_total_bytes)} (${usedPct.toFixed(1)}%) — Path: ${overview.storage_path}`"
        >
          <div class="flex items-center justify-between text-slate-300">
            <span class="flex items-center gap-1 font-medium">
              <HardDrive class="h-3 w-3 text-sky-400" />
              Log Storage
            </span>
            <span class="font-mono text-[10px]">{{ usedPct.toFixed(0) }}%</span>
          </div>
          <div class="h-2 w-full overflow-hidden rounded-full bg-slate-800">
            <div class="h-full transition-all" :class="barColor" :style="{ width: `${usedPct.toFixed(1)}%` }" />
          </div>
          <div class="flex justify-between text-[10px] text-slate-400">
            <span>{{ fmtBytes(overview.used_bytes) }} used</span>
            <span>{{ fmtBytes(overview.max_total_bytes) }} cap</span>
          </div>
        </div>
      </aside>

      <!-- Main Log Table -->
      <main class="relative flex min-w-0 flex-1 flex-col overflow-hidden">
        <WindowLoaderOverlay :loading="loading && overview === null" label="Querying centralized logs..." />

        <div
          v-if="overview?.fallback_active || overview?.storage_warning"
          class="m-3 mb-0 flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
          :class="
            overview?.storage_status === 'offline'
              ? 'border-rose-500/40 bg-rose-500/10 text-rose-200'
              : 'border-amber-500/35 bg-amber-500/10 text-amber-200'
          "
        >
          <div class="flex items-center gap-2">
            <AlertTriangle class="h-4 w-4 shrink-0" :class="overview?.storage_status === 'offline' ? 'text-rose-400' : 'text-amber-400'" />
            <span>
              {{
                overview?.storage_warning ||
                'Log Center is using temporary volatile storage. Assign @puq-logs to a volume for persistent retention.'
              }}
            </span>
          </div>
          <ActionButton size="xs" @click="emit('open-storage-locations')">Open Storage Locations</ActionButton>
        </div>

        <div v-if="err" class="p-3 pb-0">
          <InlineErrorAlert :message="err" />
        </div>

        <div v-if="!loading && entries.length === 0" class="flex flex-1 flex-col items-center justify-center p-8 text-center">
          <ScrollText class="mb-2 h-10 w-10 text-slate-600" />
          <p class="text-sm font-medium text-slate-300">No matching log entries</p>
          <p class="mt-1 text-xs text-slate-500">Adjust your level filter, search term, or enable Archived (.gz) logs.</p>
        </div>

        <div v-else class="min-h-0 flex-1 overflow-auto p-3">
          <table class="w-full border-collapse text-left text-xs">
            <thead class="puq-table-head sticky top-0 z-10 border-b border-slate-800 text-[11px] uppercase">
              <tr>
                <th class="w-40 px-2.5 py-2">Time</th>
                <th class="w-20 px-2.5 py-2">Level</th>
                <th class="w-28 px-2.5 py-2">Source</th>
                <th class="px-2.5 py-2">Message</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/60 select-text">
              <tr
                v-for="(entry, idx) in entries"
                :key="idx"
                class="cursor-pointer transition hover:bg-slate-800/50"
                @click="selectedEntry = entry"
              >
                <td class="px-2.5 py-1.5 font-mono text-[11px] text-slate-400 whitespace-nowrap">
                  {{ entry.timestamp || '--' }}
                </td>
                <td class="px-2.5 py-1.5 whitespace-nowrap">
                  <span class="rounded border px-1.5 py-0.5 text-[10px] font-semibold" :class="levelClass(entry.level)">
                    {{ entry.level }}
                  </span>
                </td>
                <td class="px-2.5 py-1.5 whitespace-nowrap font-mono text-[11px] text-sky-400">
                  {{ entry.source }}
                </td>
                <td class="px-2.5 py-1.5 font-mono text-[11px] text-slate-200 break-all">
                  {{ entry.message }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </main>
    </div>

    <!-- Footer Status Bar -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-800 bg-slate-950/60 px-3 py-1.5 text-[11px] text-slate-400">
      <span>Showing {{ entries.length }} of {{ totalMatches }} matching line(s)</span>
      <span v-if="overview" class="flex items-center gap-2">
        <ShieldCheck v-if="overview.configured" class="h-3.5 w-3.5 text-emerald-400" />
        <span>{{ overview.configured ? `@puq-logs on ${overview.volume_name || overview.volume_id}` : 'Volatile /var/log/puqnas' }}</span>
        <span v-if="overview.last_sync_at" class="text-slate-500">· Synced {{ overview.last_sync_at }}</span>
        <span v-if="overview.settings.syslog.enabled" class="text-sky-400">· Syslog → {{ overview.settings.syslog.host }}:{{ overview.settings.syslog.port }}</span>
      </span>
    </div>

    <!-- Detail Inspector Modal -->
    <div
      v-if="selectedEntry"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-[1px]"
      @click.self="selectedEntry = null"
    >
      <div class="w-full max-w-xl overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl text-xs">
        <div class="puq-wizard-header flex items-center justify-between border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Log Event Details</h3>
          <button type="button" class="text-slate-400 hover:text-slate-100" @click="selectedEntry = null">
            <X class="h-4 w-4" />
          </button>
        </div>
        <div class="space-y-2.5 p-5 select-text">
          <div class="grid grid-cols-4 gap-2"><span class="text-slate-400">Timestamp</span><span class="col-span-3 font-mono text-slate-200">{{ selectedEntry.timestamp || '--' }}</span></div>
          <div class="grid grid-cols-4 gap-2"><span class="text-slate-400">Level</span><span class="col-span-3 font-semibold text-slate-200">{{ selectedEntry.level }}</span></div>
          <div class="grid grid-cols-4 gap-2"><span class="text-slate-400">Category</span><span class="col-span-3 text-slate-200">{{ selectedEntry.category }}</span></div>
          <div class="grid grid-cols-4 gap-2"><span class="text-slate-400">Source</span><span class="col-span-3 font-mono text-sky-400">{{ selectedEntry.source }}</span></div>
          <div class="grid grid-cols-4 gap-2"><span class="text-slate-400">File</span><span class="col-span-3 font-mono text-slate-300">{{ selectedEntry.file }}</span></div>
          <div class="rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-[11px] text-slate-200 whitespace-pre-wrap break-all">
            {{ selectedEntry.message }}
          </div>
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton size="xs" @click="copyEntry(selectedEntry)">
            <Check v-if="copied" class="h-3.5 w-3.5 text-emerald-400" />
            <Copy v-else class="h-3.5 w-3.5" />
            {{ copied ? 'Copied' : 'Copy Line' }}
          </ActionButton>
          <ActionButton size="xs" variant="primary" @click="selectedEntry = null">Close</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
