<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { AlertTriangle, CheckCircle2, History, Lock, RefreshCw, ShieldCheck, Trash2 } from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import { onServerEvent } from '../desktop/useEventStream'
import { pushSuccess } from '../desktop/useToastStore'

interface SystemGCPolicy {
  auto_enabled: boolean
  min_age_minutes: number
  clean_on_startup: boolean
  auto_clean_low_space: boolean
  last_run_at?: string
  last_freed_bytes?: number
  last_removed_count?: number
}

interface SystemGCItem {
  id: string
  path: string
  subsystem: string
  volume_id?: string
  volume_name?: string
  reason: string
  size_bytes: number
  modified_at?: string
  age_seconds: number
  locked_by_active_op: boolean
}

interface SystemGCReport {
  scanned_at: string
  min_age_minutes: number
  total_bytes: number
  reclaimable_bytes: number
  locked_bytes: number
  item_count: number
  items: SystemGCItem[]
  removed_count?: number
  freed_bytes?: number
  subsystem_totals: Record<string, number>
}

const emit = defineEmits<{
  (e: 'open-task-monitor'): void
}>()

const loading = ref(true)
const savingPolicy = ref(false)
const cleaning = ref(false)
const err = ref('')
const policy = ref<SystemGCPolicy>({
  auto_enabled: true,
  min_age_minutes: 360,
  clean_on_startup: true,
  auto_clean_low_space: true,
})
const report = ref<SystemGCReport | null>(null)
const scanAgeOverride = ref<number | null>(null)
const activeSubsystem = ref<string>('all')
const selectedPaths = ref<Record<string, boolean>>({})

let unsubStorage: (() => void) | null = null
let unsubJobs: (() => void) | null = null

function fmtBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function fmtAge(sec: number): string {
  if (!sec || sec < 60) return `${Math.max(0, sec)}s`
  if (sec < 3600) return `${Math.floor(sec / 60)}m`
  if (sec < 86400) return `${Math.floor(sec / 3600)}h`
  return `${Math.floor(sec / 86400)}d`
}

function fmtTime(iso?: string): string {
  if (!iso) return 'Never'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
}

function subsystemLabel(sub: string): string {
  switch (sub) {
    case 'storage':
      return 'Storage & @puq-temp'
    case 'files':
      return 'File Manager'
    case 'vmm':
      return 'Virtual Machines'
    case 'containers':
      return 'Containers'
    case 'apps':
      return 'App Center'
    case 'updates':
      return 'Updates & Drivers'
    default:
      return sub
  }
}

const filteredItems = computed(() => {
  const list = report.value?.items || []
  if (activeSubsystem.value === 'all') return list
  return list.filter((it) => it.subsystem === activeSubsystem.value)
})

const selectedCleanablePaths = computed(() =>
  filteredItems.value
    .filter((it) => !it.locked_by_active_op && selectedPaths.value[it.path])
    .map((it) => it.path),
)

const cleanableCount = computed(() =>
  filteredItems.value.filter((it) => !it.locked_by_active_op).length,
)

async function loadGC(quiet = false) {
  if (!quiet) loading.value = true
  err.value = ''
  try {
    const q = scanAgeOverride.value !== null ? `?min_age_minutes=${scanAgeOverride.value}` : ''
    const res = await fetch(`/api/v1/storage/gc${q}`, { cache: 'no-store' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    if (data.policy) {
      policy.value = data.policy
      if (scanAgeOverride.value === null) {
        scanAgeOverride.value = data.policy.min_age_minutes
      }
    }
    if (data.report) {
      report.value = data.report
    }
    selectedPaths.value = {}
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to scan temporary files'
  } finally {
    loading.value = false
  }
}

async function savePolicy() {
  savingPolicy.value = true
  err.value = ''
  try {
    const res = await fetch('/api/v1/storage/gc/policy', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(policy.value),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    policy.value = data
    scanAgeOverride.value = data.min_age_minutes
    pushSuccess('Garbage collector policy saved.', 'Temp & Garbage Cleanup')
    await loadGC(true)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to save policy'
  } finally {
    savingPolicy.value = false
  }
}

async function runClean(paths: string[]) {
  cleaning.value = true
  err.value = ''
  try {
    const res = await fetch('/api/v1/storage/gc/clean?async=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        paths,
        min_age_minutes: scanAgeOverride.value ?? policy.value.min_age_minutes,
      }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    pushSuccess(
      res.status === 202
        ? 'System garbage cleanup queued in Task Queue.'
        : `Cleaned ${data.removed_count || 0} artifact(s) (${fmtBytes(data.freed_bytes)}).`,
      'Temp & Garbage Cleanup',
    )
    window.setTimeout(() => void loadGC(true), 800)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Cleanup failed'
  } finally {
    cleaning.value = false
  }
}

function toggleSelectAll() {
  const allSelected =
    cleanableCount.value > 0 &&
    filteredItems.value.every((it) => it.locked_by_active_op || selectedPaths.value[it.path])
  const next = { ...selectedPaths.value }
  for (const it of filteredItems.value) {
    if (!it.locked_by_active_op) {
      next[it.path] = !allSelected
    }
  }
  selectedPaths.value = next
}

onMounted(() => {
  void loadGC()
  unsubStorage = onServerEvent('storage.changed', () => void loadGC(true))
  unsubJobs = onServerEvent('job.updated', (payload: any) => {
    if (payload?.type === 'system_gc' && payload?.status === 'completed') {
      void loadGC(true)
    }
  })
})

onBeforeUnmount(() => {
  unsubStorage?.()
  unsubJobs?.()
})
</script>

<template>
  <div class="p-5 space-y-5 text-xs" style="color: var(--puq-text);">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h3 class="text-sm font-semibold">Temp &amp; Garbage Cleanup (System GC)</h3>
        <p class="text-[11px]" style="color: var(--puq-text-muted);">
          Monitors and safely removes leftover temporary, partial (.part / .puqtmp), backup staging, migration, and update files across all NAS subsystems without touching active tasks.
        </p>
      </div>
      <div class="flex items-center gap-2">
        <ActionButton size="sm" @click="emit('open-task-monitor')">
          <History class="h-3.5 w-3.5 text-[#0077e6]" />
          <span>Task Queue</span>
        </ActionButton>
        <ActionButton size="sm" :loading="loading" @click="loadGC()">
          <RefreshCw class="h-3.5 w-3.5" />
          <span>Scan Now</span>
        </ActionButton>
      </div>
    </div>

    <InlineErrorAlert v-if="err" :message="err" />

    <!-- 4 Summary Cards -->
    <div class="grid grid-cols-2 lg:grid-cols-4 gap-3">
      <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Reclaimable Temp Space</div>
        <div class="text-lg font-bold text-amber-500 mt-0.5">{{ fmtBytes(report?.reclaimable_bytes) }}</div>
        <div class="text-[10px]" style="color: var(--puq-text-muted);">
          {{ report?.locked_bytes ? `${fmtBytes(report.locked_bytes)} locked by active ops` : 'Ready for safe removal' }}
        </div>
      </div>
      <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Detected Artifacts</div>
        <div class="text-lg font-bold mt-0.5">{{ report?.item_count ?? 0 }}</div>
        <div class="text-[10px]" style="color: var(--puq-text-muted);">
          Last scanned: {{ fmtTime(report?.scanned_at) }}
        </div>
      </div>
      <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Auto-Cleanup Policy</div>
        <div class="text-sm font-bold mt-1 flex items-center gap-1.5" :class="policy.auto_enabled ? 'text-emerald-500' : 'text-slate-500'">
          <ShieldCheck class="h-4 w-4 shrink-0" />
          <span>{{ policy.auto_enabled ? 'Enabled' : 'Disabled' }}</span>
        </div>
        <div class="text-[10px] mt-0.5" style="color: var(--puq-text-muted);">
          Min age: {{ policy.min_age_minutes === 0 ? 'All inactive' : `${policy.min_age_minutes} min` }}
        </div>
      </div>
      <div class="rounded-xl border p-3.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Last GC Run</div>
        <div class="text-lg font-bold text-emerald-500 mt-0.5">{{ fmtBytes(policy.last_freed_bytes) }}</div>
        <div class="text-[10px]" style="color: var(--puq-text-muted);">
          {{ policy.last_removed_count || 0 }} item(s) · {{ fmtTime(policy.last_run_at) }}
        </div>
      </div>
    </div>

    <!-- Policy Card -->
    <div class="rounded-xl border p-4 space-y-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="font-semibold">Automatic Garbage Collection Policy</div>
        <ActionButton size="xs" variant="primary" :loading="savingPolicy" @click="savePolicy">
          Save Policy
        </ActionButton>
      </div>
      <div class="grid gap-3 md:grid-cols-2 lg:grid-cols-4 items-center">
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="policy.auto_enabled" type="checkbox" class="accent-[#0077e6]" />
          <span>Enable automatic scheduled cleanup</span>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="policy.clean_on_startup" type="checkbox" class="accent-[#0077e6]" />
          <span>Clean stale artifacts on startup</span>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="policy.auto_clean_low_space" type="checkbox" class="accent-[#0077e6]" />
          <span>Auto-clean when free space &lt; 10%</span>
        </label>
        <div class="flex items-center gap-2">
          <span style="color: var(--puq-text-muted);">Min age:</span>
          <select
            v-model.number="policy.min_age_minutes"
            class="puq-select px-2 py-1 text-xs flex-1"
            @change="scanAgeOverride = policy.min_age_minutes; void loadGC(true)"
          >
            <option :value="0">All inactive temp files (0m)</option>
            <option :value="15">15 minutes</option>
            <option :value="60">1 hour</option>
            <option :value="360">6 hours (Default)</option>
            <option :value="1440">24 hours</option>
            <option :value="10080">7 days</option>
          </select>
        </div>
      </div>
    </div>

    <!-- Filter Bar & Actions -->
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap gap-1.5">
        <button
          v-for="sub in ['all', 'storage', 'files', 'vmm', 'containers', 'apps', 'updates']"
          :key="sub"
          type="button"
          class="rounded-lg px-3 py-1.5 text-[11px] font-medium cursor-pointer border"
          :class="activeSubsystem === sub ? 'bg-[#0077e6] text-white border-[#0077e6]' : ''"
          :style="activeSubsystem === sub ? undefined : { borderColor: 'var(--puq-border)', backgroundColor: 'var(--puq-bg-card)' }"
          @click="activeSubsystem = sub"
        >
          {{ sub === 'all' ? 'All Subsystems' : subsystemLabel(sub) }}
        </button>
      </div>
      <div class="flex items-center gap-2">
        <button
          v-if="selectedCleanablePaths.length > 0"
          type="button"
          :disabled="cleaning"
          class="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 px-3 py-1.5 text-rose-500 font-semibold hover:bg-rose-500/10 cursor-pointer disabled:opacity-50"
          @click="runClean(selectedCleanablePaths)"
        >
          <Trash2 class="h-3.5 w-3.5" />
          <span>Clean Selected ({{ selectedCleanablePaths.length }})</span>
        </button>
        <button
          type="button"
          :disabled="cleaning || cleanableCount === 0"
          class="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 hover:bg-rose-500 px-3 py-1.5 text-white font-semibold cursor-pointer disabled:opacity-45"
          @click="runClean(activeSubsystem === 'all' ? [] : filteredItems.filter((i) => !i.locked_by_active_op).map((i) => i.path))"
        >
          <PuqLoader v-if="cleaning" variant="spinner" size="xs" />
          <Trash2 v-else class="h-3.5 w-3.5" />
          <span>Clean All Safe ({{ cleanableCount }})</span>
        </button>
      </div>
    </div>

    <!-- Artifact Table -->
    <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
      <table class="w-full text-left text-xs">
        <thead class="puq-table-head">
          <tr>
            <th class="px-3 py-2 w-8">
              <input
                type="checkbox"
                class="accent-[#0077e6]"
                :checked="cleanableCount > 0 && filteredItems.every((it) => it.locked_by_active_op || selectedPaths[it.path])"
                @change="toggleSelectAll"
              />
            </th>
            <th class="px-3 py-2">Artifact / Path</th>
            <th class="px-3 py-2">Subsystem</th>
            <th class="px-3 py-2">Location</th>
            <th class="px-3 py-2">Age</th>
            <th class="px-3 py-2">Status</th>
            <th class="px-3 py-2 text-right">Size</th>
            <th class="px-3 py-2 text-right">Action</th>
          </tr>
        </thead>
        <tbody class="divide-y" style="border-color: var(--puq-border);">
          <tr v-if="loading && !report">
            <td colspan="8" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
              <div class="inline-flex items-center gap-2">
                <PuqLoader variant="spinner" size="sm" />
                <span>Scanning volumes, containers, VMs, and temp directories...</span>
              </div>
            </td>
          </tr>
          <tr v-else-if="filteredItems.length === 0">
            <td colspan="8" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
              <div class="inline-flex items-center gap-1.5 text-emerald-500 font-medium">
                <CheckCircle2 class="h-4 w-4" />
                <span>No temporary garbage artifacts found matching this filter.</span>
              </div>
            </td>
          </tr>
          <tr v-for="item in filteredItems" :key="item.path" class="puq-table-row">
            <td class="px-3 py-2.5">
              <input
                v-model="selectedPaths[item.path]"
                type="checkbox"
                :disabled="item.locked_by_active_op"
                class="accent-[#0077e6]"
              />
            </td>
            <td class="px-3 py-2.5 max-w-[340px]">
              <div class="font-mono text-[11px] truncate" :title="item.path">{{ item.path }}</div>
              <div class="text-[10px]" style="color: var(--puq-text-muted);">{{ item.reason }}</div>
            </td>
            <td class="px-3 py-2.5 whitespace-nowrap">
              <span class="rounded px-1.5 py-0.5 text-[10px] font-medium" style="background-color: var(--puq-bg-muted);">
                {{ subsystemLabel(item.subsystem) }}
              </span>
            </td>
            <td class="px-3 py-2.5 whitespace-nowrap font-mono text-[11px]">{{ item.volume_name || '—' }}</td>
            <td class="px-3 py-2.5 whitespace-nowrap font-mono text-[11px]">{{ fmtAge(item.age_seconds) }}</td>
            <td class="px-3 py-2.5 whitespace-nowrap">
              <span
                v-if="item.locked_by_active_op"
                class="inline-flex items-center gap-1 rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-semibold text-amber-500"
              >
                <Lock class="h-2.5 w-2.5" />
                <span>Active Task</span>
              </span>
              <span
                v-else
                class="inline-flex items-center gap-1 rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-semibold text-emerald-500"
              >
                <AlertTriangle v-if="item.age_seconds < 60" class="h-2.5 w-2.5" />
                <span>Safe to Clean</span>
              </span>
            </td>
            <td class="px-3 py-2.5 text-right font-mono whitespace-nowrap">{{ fmtBytes(item.size_bytes) }}</td>
            <td class="px-3 py-2.5 text-right whitespace-nowrap">
              <button
                type="button"
                :disabled="item.locked_by_active_op || cleaning"
                class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-500 hover:bg-rose-500/10 cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed"
                @click="runClean([item.path])"
              >
                Clean
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>
