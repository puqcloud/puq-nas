<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  AlertTriangle,
  Archive,
  CheckCircle2,
  Download,
  ExternalLink,
  HardDrive,
  RefreshCw,
  Send,
  Settings2,
  Trash2,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import type { LogOverview, LogRotateResult, LogSettings } from '../desktop/types'

const emit = defineEmits<{
  (e: 'open-storage-locations'): void
  (e: 'open-log-center'): void
}>()

const loading = ref(true)
const saving = ref(false)
const rotating = ref(false)
const syslogTesting = ref(false)
const clearing = ref(false)
const err = ref<string | null>(null)
const notice = ref<string | null>(null)
watch(notice, (v) => {
  if (v) {
    pushSuccess(v, 'Log Settings')
    notice.value = null
  }
})
const modalErr = ref<string | null>(null)

const overview = ref<LogOverview | null>(null)
const newMutedSource = ref('')
const form = reactive<LogSettings>({
  max_total_mb: 256,
  max_file_size_mb: 5,
  max_retention_days: 14,
  max_archives: 5,
  compress_rotated: true,
  min_level: 'INFO',
  docker_min_level: 'INFO',
  rate_limit_per_min: 600,
  muted_sources: [],
  categories: {
    services: true,
    system: true,
    storage: true,
    audit: true,
    apps: true,
    docker: true,
    vms: true,
  },
  syslog: {
    enabled: false,
    protocol: 'udp',
    host: '',
    port: 514,
    format: 'rfc5424',
    min_level: 'WARN',
  },
})

const clearModal = reactive({
  open: false,
  category: 'all',
})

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

function applySettings(s: LogSettings) {
  form.max_total_mb = s.max_total_mb
  form.max_file_size_mb = s.max_file_size_mb
  form.max_retention_days = s.max_retention_days
  form.max_archives = s.max_archives ?? 5
  form.compress_rotated = s.compress_rotated
  form.min_level = s.min_level
  form.docker_min_level = s.docker_min_level || 'INFO'
  form.rate_limit_per_min = s.rate_limit_per_min ?? 600
  form.muted_sources = Array.isArray(s.muted_sources) ? [...s.muted_sources] : []
  form.categories = { ...s.categories, storage: s.categories?.storage ?? true, vms: s.categories?.vms ?? true }
  form.syslog = { ...s.syslog }
}

function addMutedSource() {
  const clean = newMutedSource.value.trim()
  if (!clean) return
  const list = form.muted_sources ?? []
  if (!list.some((x) => x.toLowerCase() === clean.toLowerCase())) {
    form.muted_sources = [...list, clean]
  }
  newMutedSource.value = ''
}

function removeMutedSource(src: string) {
  form.muted_sources = (form.muted_sources ?? []).filter((x) => x !== src)
}

async function loadOverview() {
  loading.value = true
  err.value = null
  try {
    const res = await fetchWithTimeout('/api/v1/logs/overview', { cache: 'no-store' }, 8000)
    const payload = (await res.json()) as LogOverview & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    overview.value = payload
    applySettings(payload.settings)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load log settings'
  } finally {
    loading.value = false
  }
}

async function saveSettings() {
  saving.value = true
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/logs/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(form),
    })
    const payload = (await res.json()) as LogSettings & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    applySettings(payload)
    notice.value = 'Log rotation, retention limits, and Syslog settings saved.'
    await loadOverview()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to save log settings'
  } finally {
    saving.value = false
  }
}

async function rotateNow() {
  rotating.value = true
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/logs/rotate', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const payload = (await res.json()) as LogRotateResult & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    notice.value = `Rotation finished: ${payload.rotated_count} rotated, ${payload.pruned_count} pruned (${fmtBytes(payload.freed_bytes)} freed).`
    await loadOverview()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to run log rotation'
  } finally {
    rotating.value = false
  }
}

async function sendSyslogTest() {
  syslogTesting.value = true
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/logs/syslog/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(form.syslog),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    notice.value = `Test Syslog packet sent to ${form.syslog.host}:${form.syslog.port} (${form.syslog.protocol.toUpperCase()}).`
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Syslog test failed'
  } finally {
    syslogTesting.value = false
  }
}

async function confirmClearLogs() {
  clearing.value = true
  modalErr.value = null
  try {
    const res = await fetch('/api/v1/logs/clear', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ category: clearModal.category, confirm: true }),
    })
    const payload = (await res.json()) as { cleared?: number; error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    clearModal.open = false
    notice.value = `Cleared/truncated ${payload.cleared ?? 0} log file(s).`
    await loadOverview()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to clear logs'
  } finally {
    clearing.value = false
  }
}

function exportLogs() {
  window.open('/api/v1/logs/export', '_blank')
}

onMounted(() => {
  void loadOverview()
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-5">
    <WindowLoaderOverlay
      :loading="(loading && !overview) || saving || rotating || syslogTesting"
      :label="rotating ? 'Rotating & archiving logs...' : syslogTesting ? 'Testing Syslog forwarding...' : saving ? 'Saving Log Center settings...' : 'Loading Log Center configuration...'"
    />

    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h3 class="text-sm font-semibold text-slate-100">Logs &amp; Rotation</h3>
        <p class="text-xs text-slate-400">
          Centralized storage (@puq-logs), automatic size/age pruning (logrotate), and remote Syslog forwarding for system, services, apps, and Docker.
        </p>
      </div>
      <div class="flex items-center gap-2">
        <ActionButton size="sm" @click="emit('open-log-center')">
          <ExternalLink class="h-3.5 w-3.5" />
          Open Log Center
        </ActionButton>
        <ActionButton size="sm" :loading="loading" @click="loadOverview">
          <RefreshCw class="h-3.5 w-3.5" />
          Refresh
        </ActionButton>
      </div>
    </div>

    <InlineErrorAlert :message="err" />

    <!-- Storage Location & Windows-style Quota Bar -->
    <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex items-center gap-2">
          <HardDrive class="h-4 w-4 text-sky-400" />
          <span class="font-semibold text-slate-100">Central Log Repository (@puq-logs)</span>
          <span
            class="rounded px-1.5 py-0.5 text-[10px]"
            :class="
              overview?.storage_status === 'ready' || (!overview?.storage_status && overview?.configured)
                ? 'bg-emerald-500/15 text-emerald-300'
                : overview?.storage_status === 'offline'
                  ? 'bg-rose-500/15 text-rose-300'
                  : 'bg-amber-500/15 text-amber-300'
            "
          >
            {{
              overview?.storage_status === 'offline'
                ? `Offline (${overview?.volume_name || overview?.volume_id || 'missing'})`
                : overview?.configured
                  ? overview.volume_name || overview.volume_id
                  : 'Disabled · Temporary RAM (/var/log/puqnas)'
            }}
          </span>
        </div>
        <ActionButton size="xs" @click="emit('open-storage-locations')">
          Configure in Storage Locations
        </ActionButton>
      </div>

      <div
        v-if="overview?.fallback_active || overview?.storage_warning"
        class="rounded-lg border px-3 py-2 text-[11px] flex items-center gap-2"
        :class="
          overview?.storage_status === 'offline'
            ? 'border-rose-500/40 bg-rose-500/10 text-rose-200'
            : 'border-amber-500/30 bg-amber-500/10 text-amber-200'
        "
      >
        <AlertTriangle class="h-4 w-4 shrink-0" :class="overview?.storage_status === 'offline' ? 'text-rose-400' : 'text-amber-400'" />
        <span>
          {{
            overview?.storage_warning ||
            'System Logs role is not assigned to a persistent data volume yet. Logs currently reside in volatile tmpfs and rotation is disabled until assigned under Storage Locations.'
          }}
        </span>
      </div>

      <div class="space-y-1.5" :title="`Used: ${fmtBytes(overview?.used_bytes)} / Limit: ${fmtBytes(overview?.max_total_bytes)} (${usedPct.toFixed(1)}%)`">
        <div class="flex items-center justify-between text-[11px] text-slate-300">
          <span>Path: <code class="font-mono text-slate-200">{{ overview?.storage_path }}</code></span>
          <span class="font-mono">
            {{ fmtBytes(overview?.used_bytes) }} / {{ fmtBytes(overview?.max_total_bytes) }}
            <span class="text-slate-400">({{ overview?.file_count ?? 0 }} files, {{ overview?.rotated_count ?? 0 }} rotated)</span>
          </span>
        </div>
        <div class="h-2.5 w-full overflow-hidden rounded-full bg-slate-800">
          <div class="h-full transition-all" :class="barColor" :style="{ width: `${usedPct.toFixed(1)}%` }" />
        </div>
      </div>
    </div>

    <!-- Rotation & Retention Limits -->
    <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-4 text-xs">
      <div class="flex items-center gap-2 font-semibold text-slate-100">
        <Settings2 class="h-4 w-4 text-sky-400" />
        <span>Log Rotation &amp; Limits (Auto-Pruning)</span>
      </div>

      <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <label class="space-y-1">
          <span class="text-slate-300">Max Total Size (MB)</span>
          <input v-model.number="form.max_total_mb" type="number" min="32" max="1048576" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100" />
          <span class="block text-[10px] text-slate-500">Oldest logs deleted above cap</span>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Max File Size (MB)</span>
          <input v-model.number="form.max_file_size_mb" type="number" min="1" max="10240" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100" />
          <span class="block text-[10px] text-slate-500">Rotates single file at size</span>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Retention (Days)</span>
          <input v-model.number="form.max_retention_days" type="number" min="0" max="3650" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100" />
          <span class="block text-[10px] text-slate-500">0 = keep until size limit</span>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Minimum Level</span>
          <select v-model="form.min_level" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
            <option value="DEBUG">DEBUG</option>
            <option value="INFO">INFO</option>
            <option value="WARN">WARN</option>
            <option value="ERROR">ERROR</option>
          </select>
        </label>
      </div>

      <label class="flex items-center gap-2 cursor-pointer text-slate-200">
        <input v-model="form.compress_rotated" type="checkbox" class="rounded" />
        <span>Compress rotated log files with gzip (.gz)</span>
      </label>

      <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3 border-t border-slate-800/80 pt-3">
        <label class="space-y-1">
          <span class="text-slate-300">Max Archives / Source</span>
          <input v-model.number="form.max_archives" type="number" min="1" max="200" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100" />
          <span class="block text-[10px] text-slate-500">Rotated archives kept per log file</span>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Docker Container Min Level</span>
          <select v-model="form.docker_min_level" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
            <option value="DEBUG">DEBUG</option>
            <option value="INFO">INFO</option>
            <option value="WARN">WARN</option>
            <option value="ERROR">ERROR</option>
          </select>
          <span class="block text-[10px] text-slate-500">Filter noisy container stdout logs</span>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Container Rate Limit (lines/min)</span>
          <input v-model.number="form.rate_limit_per_min" type="number" min="0" max="100000" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100" />
          <span class="block text-[10px] text-slate-500">0 = unlimited; caps chatty containers</span>
        </label>
      </div>

      <div class="space-y-2 border-t border-slate-800/80 pt-3">
        <div class="text-[11px] font-semibold uppercase text-slate-400">Muted Noisy Sources</div>
        <div class="flex flex-wrap items-center gap-2">
          <input
            v-model="newMutedSource"
            type="text"
            placeholder="e.g. noisy-container-1"
            class="w-60 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100"
            @keydown.enter.prevent="addMutedSource"
          />
          <ActionButton size="xs" @click="addMutedSource">Mute Source</ActionButton>
        </div>
        <div v-if="form.muted_sources && form.muted_sources.length > 0" class="flex flex-wrap gap-1.5">
          <span
            v-for="src in form.muted_sources"
            :key="src"
            class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-slate-200"
          >
            {{ src }}
            <button type="button" class="text-slate-400 hover:text-rose-400" @click="removeMutedSource(src)">&times;</button>
          </span>
        </div>
      </div>

      <div class="border-t border-slate-800/80 pt-3">
        <div class="mb-2 text-[11px] font-semibold uppercase text-slate-400">Collected Sources</div>
        <div class="flex flex-wrap gap-4 text-slate-200">
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="form.categories.system" type="checkbox" class="rounded" /><span>System &amp; Kernel (dmesg)</span></label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="form.categories.storage" type="checkbox" class="rounded" /><span>Storage &amp; File Services</span></label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="form.categories.audit" type="checkbox" class="rounded" /><span>Audit &amp; Security</span></label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="form.categories.apps" type="checkbox" class="rounded" /><span>App Center &amp; Packages</span></label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="form.categories.docker" type="checkbox" class="rounded" /><span>Container Manager</span></label>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="form.categories.vms" type="checkbox" class="rounded" /><span>Virtual Machine Manager</span></label>
        </div>
      </div>
    </div>

    <!-- Remote Syslog Forwarding -->
    <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-4 text-xs">
      <div class="flex items-center justify-between">
        <span class="font-semibold text-slate-100">Remote Syslog Forwarding</span>
        <label class="flex items-center gap-2 cursor-pointer text-slate-200">
          <input v-model="form.syslog.enabled" type="checkbox" class="rounded" />
          <span>Enable Syslog forwarding</span>
        </label>
      </div>

      <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-5" :class="!form.syslog.enabled ? 'opacity-60' : ''">
        <label class="space-y-1">
          <span class="text-slate-300">Server Host / IP</span>
          <input v-model="form.syslog.host" type="text" placeholder="192.168.1.50" :disabled="!form.syslog.enabled" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100" />
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Port</span>
          <input v-model.number="form.syslog.port" type="number" min="1" max="65535" :disabled="!form.syslog.enabled" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100" />
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Protocol</span>
          <select v-model="form.syslog.protocol" :disabled="!form.syslog.enabled" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
            <option value="udp">UDP</option>
            <option value="tcp">TCP</option>
          </select>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Format</span>
          <select v-model="form.syslog.format" :disabled="!form.syslog.enabled" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
            <option value="rfc5424">IETF (RFC 5424)</option>
            <option value="bsd">BSD (RFC 3164)</option>
          </select>
        </label>
        <label class="space-y-1">
          <span class="text-slate-300">Forward Level ≥</span>
          <select v-model="form.syslog.min_level" :disabled="!form.syslog.enabled" class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
            <option value="ERROR">ERROR</option>
            <option value="WARN">WARN</option>
            <option value="INFO">INFO</option>
            <option value="DEBUG">DEBUG</option>
          </select>
        </label>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-800/80 pt-3">
        <ActionButton size="xs" :disabled="!form.syslog.host.trim()" :loading="syslogTesting" @click="sendSyslogTest">
          <Send class="h-3.5 w-3.5" />
          Send Test Message
        </ActionButton>
        <ActionButton variant="primary" size="sm" :loading="saving" @click="saveSettings">
          Save Settings
        </ActionButton>
      </div>
    </div>

    <!-- Maintenance Actions -->
    <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 flex flex-wrap items-center justify-between gap-3 text-xs">
      <div class="text-slate-400">Run immediate rotation/pruning or export archived logs for troubleshooting.</div>
      <div class="flex flex-wrap items-center gap-2">
        <ActionButton
          size="xs"
          :loading="rotating"
          :disabled="!overview?.configured || (overview?.storage_status !== undefined && overview.storage_status !== 'ready')"
          @click="rotateNow"
        >
          <Archive class="h-3.5 w-3.5" />
          Rotate &amp; Prune Now
        </ActionButton>
        <ActionButton size="xs" @click="exportLogs">
          <Download class="h-3.5 w-3.5" />
          Export All (.tar.gz)
        </ActionButton>
        <ActionButton size="xs" variant="danger" @click="modalErr = null; clearModal.open = true">
          <Trash2 class="h-3.5 w-3.5" />
          Clear Logs...
        </ActionButton>
      </div>
    </div>

    <!-- Clear Logs Confirmation Modal -->
    <div
      v-if="clearModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/70 p-4"
      @click.self="!clearing && (clearModal.open = false)"
    >
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border border-rose-500/40 bg-slate-900 shadow-2xl text-xs">
        <WindowLoaderOverlay :loading="clearing" label="Clearing log files..." />
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Clear Logs</h3>
        </div>
        <div class="space-y-3 p-5">
          <p class="text-slate-300">Select which log category to truncate and remove rotated archives from:</p>
          <select v-model="clearModal.category" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            <option value="all">All Categories</option>
            <option value="services">PUQ-NAS Services</option>
            <option value="system">System &amp; Kernel</option>
            <option value="audit">Audit &amp; Security</option>
            <option value="apps">PUQ Applications</option>
            <option value="docker">Docker Containers</option>
            <option value="vms">Virtual Machines</option>
          </select>
          <InlineErrorAlert v-if="modalErr" :message="modalErr" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton size="sm" @click="clearModal.open = false">Cancel</ActionButton>
          <ActionButton size="sm" variant="danger" :loading="clearing" @click="confirmClearLogs">Clear Logs</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
