<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import {
  AlertTriangle,
  ArrowRight,
  Box,
  CheckCircle2,
  Cpu,
  Download,
  FileText,
  HardDrive,
  Home,
  Package,
  RefreshCw,
  ShieldCheck,
  Trash2,
  X,
} from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import { onServerEvent } from '../desktop/useEventStream'
import type {
  LocationMigrationJob,
  StorageLocationRoleView,
  StorageLocationVolumeView,
  StorageLocationsOverview,
} from '../desktop/types'

const emit = defineEmits<{
  (e: 'open-users'): void
  (e: 'open-cleanup'): void
}>()

const data = ref<StorageLocationsOverview | null>(null)
const loading = ref(true)
const err = ref<string | null>(null)
const modalErr = ref<string | null>(null)
const notice = ref<string | null>(null)
watch(notice, (v) => {
  if (v) {
    pushSuccess(v, 'Storage Locations')
    notice.value = null
  }
})
const showLogs = ref(false)
const cancelling = ref(false)
const assigningAll = ref(false)
const recoveringVol = ref<string | null>(null)

async function recoverVolumeSpace(volumeID: string) {
  if (!volumeID) return
  recoveringVol.value = volumeID
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/storage/locations/recover?async=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ volume_id: volumeID, remount_rw: true }),
    })
    const body = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(body.error || 'Recovery failed')
    notice.value = res.status === 202
      ? 'Volume space recovery queued in Task Queue.'
      : `Recovered ${fmtBytes(body.freed_bytes || 0)} from temporary/log files.`
    await loadLocations(true)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Recovery failed'
  } finally {
    recoveringVol.value = null
  }
}

const changeModal = ref<{
  role: StorageLocationRoleView
  targetVolumeID: string
  submitting: boolean
} | null>(null)

const detachModal = ref<{
  role: StorageLocationRoleView
  deleteData: boolean
  submitting: boolean
} | null>(null)

let pollTimer: number | null = null
let unsubStorageSSE: (() => void) | null = null
let unsubJobSSE: (() => void) | null = null

const PHASES = ['preparing', 'copying', 'verifying', 'switching', 'cleanup', 'completed'] as const

function fmtBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function fmtSpeed(bytesPerSec?: number): string {
  if (!bytesPerSec || bytesPerSec <= 0) return '-'
  const mb = bytesPerSec / (1024 * 1024)
  if (mb >= 1) return `${mb.toFixed(1)} MB/s`
  return `${(bytesPerSec / 1024).toFixed(1)} KB/s`
}

function fmtETA(sec?: number): string {
  if (!sec || sec <= 0) return '-'
  if (sec < 60) return `${sec}s`
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return `${m}m ${s}s`
}

function fmtTimestamp(iso?: string): string {
  if (!iso) return '-'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
}

function roleIcon(role: string) {
  if (role === 'user_home') return Home
  if (role === 'system_apps') return Cpu
  if (role === 'docker_engine') return Box
  if (role === 'virtual_machines') return Cpu
  if (role === 'system_logs') return FileText
  if (role === 'temp_storage') return Download
  return Package
}

function roleLabel(role: string): string {
  return data.value?.roles.find((r) => r.role === role)?.label || role
}

const activeMigration = computed<LocationMigrationJob | null>(() => data.value?.active_migration || null)
const migrationRunning = computed(() => activeMigration.value?.status === 'running')

const sharedVolumesNotice = computed(() => {
  const shared = (data.value?.volumes || []).filter((v) => (v.assigned_roles?.length || 0) > 1)
  return shared.map((v) => `${v.name} hosts ${(v.assigned_roles || []).map((r) => roleLabel(r)).join(', ')}`)
})

const unconfiguredRoles = computed(() =>
  (data.value?.roles || []).filter((r) => r.status === 'unassigned'),
)

const unhealthyRoles = computed(() =>
  (data.value?.roles || []).filter(
    (r) => r.status !== 'configured' && r.status !== 'migrating' && r.status !== 'unassigned' && r.status !== 'disabled',
  ),
)

const defaultEligibleVolume = computed<StorageLocationVolumeView | null>(() => {
  const eligible = (data.value?.volumes || []).filter((v) => v.eligible)
  return eligible[0] || null
})

async function assignAllUnconfiguredToDefault() {
  const vol = defaultEligibleVolume.value
  const pending = unconfiguredRoles.value
  if (!vol || pending.length === 0 || assigningAll.value || migrationRunning.value) return
  assigningAll.value = true
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/storage/locations/assign-all?async=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ volume_id: vol.volume_id, roles: pending.map((r) => r.role) }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `Failed assigning storage locations`)
    await loadLocations(true)
    notice.value = res.status === 202
      ? `Assigning ${pending.length} unconfigured director${pending.length === 1 ? 'y' : 'ies'} to ${vol.name} in Task Queue.`
      : `Assigned ${pending.length} unconfigured director${pending.length === 1 ? 'y' : 'ies'} to ${vol.name}.`
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to assign unconfigured storage locations'
  } finally {
    assigningAll.value = false
  }
}

function clearPoll() {
  if (pollTimer !== null) {
    window.clearTimeout(pollTimer)
    pollTimer = null
  }
}

function schedulePoll() {
  clearPoll()
  if (migrationRunning.value) {
    pollTimer = window.setTimeout(() => void loadLocations(true), 1500)
  }
}

let locationsInFlight: Promise<void> | null = null

async function loadLocations(quiet = false) {
  if (locationsInFlight) return locationsInFlight
  if (!quiet && !data.value) loading.value = true
  locationsInFlight = (async () => {
    try {
      const res = await fetchWithTimeout('/api/v1/storage/locations', { cache: 'no-store' }, 8000)
      const payload = (await res.json()) as StorageLocationsOverview & { error?: string }
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      data.value = payload
      err.value = null
      schedulePoll()
    } catch (e) {
      err.value = e instanceof Error ? e.message : 'Failed to load storage locations'
    } finally {
      loading.value = false
      locationsInFlight = null
    }
  })()
  return locationsInFlight
}

function openChangeModal(role: StorageLocationRoleView) {
  err.value = null
  modalErr.value = null
  notice.value = null
  const eligible = (data.value?.volumes || []).filter((v) => v.eligible)
  const defaultTarget =
    eligible.find((v) => v.volume_id !== role.volume_id)?.volume_id ||
    eligible[0]?.volume_id ||
    role.volume_id ||
    ''
  changeModal.value = {
    role,
    targetVolumeID: defaultTarget,
    submitting: false,
  }
}

function detachImpactText(role: string): string {
  switch (role) {
    case 'user_home':
      return 'User Home service will be turned off and personal home directories (/home) will be unavailable until a volume is re-assigned.'
    case 'system_logs':
      return 'Persistent log archiving and automated rotation (@puq-logs) will be disabled. Only temporary RAM logs remain available until re-assigned.'
    case 'system_apps':
      return 'System drivers and runtime packages storage (@puq-system) will be unavailable until a volume is re-assigned.'
    case 'docker_engine':
      return 'Docker Engine (@puq-docker) and all running PUQ Apps / containers will be stopped until a volume is re-assigned.'
    case 'virtual_machines':
      return 'Virtual Machine Manager (@puq-vms) and all running KVM virtual machines on this volume will be stopped until a volume is re-assigned.'
    case 'temp_storage':
      return 'Temporary downloads, online NVIDIA driver builds, and large package staging (@puq-temp) will be unavailable until a volume is re-assigned.'
    default:
      return 'Default PUQ Apps and container stacks storage (@puq-apps) will be unavailable until a volume is re-assigned.'
  }
}

function openDetachModal(role: StorageLocationRoleView) {
  err.value = null
  modalErr.value = null
  notice.value = null
  detachModal.value = {
    role,
    deleteData: false,
    submitting: false,
  }
}

async function confirmDetachRole() {
  const m = detachModal.value
  if (!m || m.submitting) return
  m.submitting = true
  modalErr.value = null
  notice.value = null
  try {
    const res = await fetch(`/api/v1/storage/locations/${encodeURIComponent(m.role.role)}?async=1`, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ confirm: true, delete_data: m.deleteData }),
    })
    const payload = (await res.json()) as StorageLocationsOverview & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (res.status === 202) {
      notice.value = `Detaching ${m.role.label} (${m.role.subvolume}) in Task Queue.`
      detachModal.value = null
      void loadLocations(true)
    } else {
      data.value = payload
      notice.value = `${m.role.label} (${m.role.subvolume}) disabled and detached.`
      detachModal.value = null
    }
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to detach storage location'
  } finally {
    if (detachModal.value) detachModal.value.submitting = false
  }
}

function selectedTargetVolume(): StorageLocationVolumeView | null {
  const id = changeModal.value?.targetVolumeID
  if (!id) return null
  return (data.value?.volumes || []).find((v) => v.volume_id === id) || null
}

function targetVolumeDisabledReason(vol: StorageLocationVolumeView, role: StorageLocationRoleView): string {
  if (!vol.eligible) return vol.ineligible_reason || 'Unavailable'
  const reserve = 256 * 1024 * 1024
  if (role.volume_id && role.volume_id !== vol.volume_id && role.used_bytes > 0 && vol.free_bytes < role.used_bytes + reserve) {
    return `Insufficient free space (${fmtBytes(vol.free_bytes)} free, need ${fmtBytes(role.used_bytes)} + 256 MiB)`
  }
  return ''
}

async function confirmChangeVolume() {
  const m = changeModal.value
  if (!m || m.submitting || !m.targetVolumeID) return
  m.submitting = true
  modalErr.value = null
  notice.value = null
  try {
    const res = await fetch(`/api/v1/storage/locations/${encodeURIComponent(m.role.role)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ volume_id: m.targetVolumeID }),
    })
    const payload = (await res.json()) as {
      switched?: boolean
      state?: StorageLocationsOverview
      migration?: LocationMigrationJob
      error?: string
    }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (payload.switched && payload.state) {
      data.value = payload.state
      notice.value = `${m.role.label} assigned successfully.`
    } else if (payload.migration) {
      notice.value = `Background migration started for ${m.role.label}.`
      await loadLocations(true)
    }
    changeModal.value = null
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to assign volume'
  } finally {
    if (changeModal.value) changeModal.value.submitting = false
  }
}

async function cancelMigration() {
  const mig = activeMigration.value
  if (!mig || !mig.can_cancel || cancelling.value) return
  cancelling.value = true
  err.value = null
  try {
    const res = await fetch(`/api/v1/storage/migrations/${encodeURIComponent(mig.id)}/cancel`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    await loadLocations(true)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to cancel migration'
  } finally {
    cancelling.value = false
  }
}

function phaseIndex(phase: string): number {
  return PHASES.indexOf(phase as (typeof PHASES)[number])
}

onMounted(() => {
  void loadLocations()
  unsubStorageSSE = onServerEvent('storage.changed', () => void loadLocations(true))
  unsubJobSSE = onServerEvent('job.progress', () => void loadLocations(true))
})

onBeforeUnmount(() => {
  clearPoll()
  unsubStorageSSE?.()
  unsubJobSSE?.()
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-5">
    <WindowLoaderOverlay
      :loading="(loading && !data) || cancelling"
      :label="cancelling ? 'Cancelling migration...' : 'Loading Storage Locations...'"
    />

    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h3 class="text-sm font-semibold text-slate-100">Storage Locations</h3>
        <p class="text-xs text-slate-400">
          Centralized volume assignments for User Home, System Applications/Drivers, Default Applications, Docker Engine, System Logs, and Temporary Storage (@puq-temp). Switching a populated role launches a verified background Migrator; disabling detaches the role so its volume or pool can be removed.
        </p>
      </div>
      <div class="flex items-center gap-2">
        <ActionButton size="sm" @click="emit('open-cleanup')">
          <Trash2 class="h-3.5 w-3.5" />
          Temp &amp; Garbage Cleanup
        </ActionButton>
        <ActionButton size="sm" :loading="loading" @click="loadLocations()">
          <RefreshCw class="h-3.5 w-3.5" />
          Refresh
        </ActionButton>
      </div>
    </div>

    <InlineErrorAlert :message="err" />

    <!-- Unconfigured / Unhealthy Storage Locations Warning Banner -->
    <div
      v-if="data && unconfiguredRoles.length > 0"
      class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3.5 flex flex-wrap items-center justify-between gap-3 text-xs"
    >
      <div class="flex items-start gap-2.5 min-w-0 flex-1">
        <AlertTriangle class="h-4 w-4 shrink-0 text-amber-400 mt-0.5" />
        <div class="space-y-1">
          <div class="font-semibold text-amber-200">
            {{ unconfiguredRoles.length }} storage director{{ unconfiguredRoles.length === 1 ? 'y requires' : 'ies require' }} configuration
          </div>
          <p class="text-amber-100/85 leading-relaxed">
            Unconfigured:
            <span class="font-semibold text-amber-100">
              {{ unconfiguredRoles.map((r) => `${r.label} (${r.subvolume})`).join(', ') }}
            </span>.
            Assign an encrypted Btrfs volume so driver downloads, kernel builds, logs, user homes, and container services have persistent storage instead of limited RAM.
          </p>
        </div>
      </div>
      <ActionButton
        v-if="defaultEligibleVolume"
        size="sm"
        variant="primary"
        :loading="assigningAll"
        :disabled="migrationRunning"
        @click="assignAllUnconfiguredToDefault"
      >
        Assign All to {{ defaultEligibleVolume.name }}
      </ActionButton>
    </div>

    <div
      v-if="data && unhealthyRoles.length > 0"
      class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3.5 flex items-start gap-2.5 text-xs text-rose-200"
    >
      <AlertTriangle class="h-4 w-4 shrink-0 text-rose-400 mt-0.5" />
      <div>
        <div class="font-semibold text-rose-100">Storage directory volume attention required</div>
        <p class="text-rose-200/90 mt-0.5">
          {{ unhealthyRoles.map((r) => `${r.label} (${r.subvolume}: ${r.status})`).join(', ') }}.
          Repair the storage pool or reassign affected directories to a healthy mounted volume.
        </p>
      </div>
    </div>

    <!-- Active / Latest Migrator Card -->
    <div v-if="activeMigration" class="rounded-2xl border border-sky-500/40 bg-slate-900/90 p-4 space-y-3 shadow-lg">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex items-center gap-2">
          <PuqLoader variant="spinner" v-if="activeMigration.status === 'running'" class="h-4 w-4" />
          <CheckCircle2 v-else-if="activeMigration.status === 'completed'" class="h-4 w-4 text-emerald-400" />
          <AlertTriangle v-else class="h-4 w-4 text-amber-400" />
          <span class="text-xs font-semibold text-slate-100">
            Migrator · {{ activeMigration.role_label }}
          </span>
          <span
            class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
            :class="
              activeMigration.status === 'running'
                ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
                : activeMigration.status === 'completed'
                  ? 'bg-emerald-500/20 text-emerald-300 border border-emerald-500/40'
                  : 'bg-amber-500/20 text-amber-300 border border-amber-500/40'
            "
          >
            {{ activeMigration.phase }}
          </span>
        </div>
        <div class="flex items-center gap-2">
          <button
            type="button"
            class="rounded-lg border border-slate-700 px-2.5 py-1 text-[11px] text-slate-300 hover:bg-slate-800"
            @click="showLogs = !showLogs"
          >
            {{ showLogs ? 'Hide Details' : 'Details' }}
          </button>
          <ActionButton
            v-if="activeMigration.status === 'running' && activeMigration.can_cancel"
            size="xs"
            variant="danger"
            :loading="cancelling"
            @click="cancelMigration"
          >
            Cancel Migration
          </ActionButton>
        </div>
      </div>

      <!-- Source -> Target visual flow -->
      <div class="flex flex-wrap items-center gap-3 rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-xs">
        <div class="min-w-0 flex-1">
          <div class="text-[10px] uppercase tracking-wider text-slate-500">Source</div>
          <div class="font-semibold text-slate-200 truncate">{{ activeMigration.source_volume_name }}</div>
          <div class="font-mono text-[11px] text-slate-400 truncate">{{ activeMigration.source_path }}</div>
        </div>
        <div class="flex items-center gap-1 text-sky-400 shrink-0">
          <ArrowRight class="h-4 w-4" :class="{ 'animate-pulse': activeMigration.status === 'running' }" />
        </div>
        <div class="min-w-0 flex-1 text-right">
          <div class="text-[10px] uppercase tracking-wider text-slate-500">Target</div>
          <div class="font-semibold text-slate-200 truncate">{{ activeMigration.target_volume_name }}</div>
          <div class="font-mono text-[11px] text-slate-400 truncate">{{ activeMigration.target_path }}</div>
        </div>
      </div>

      <!-- Progress bar and telemetry -->
      <div class="space-y-1.5">
        <div class="flex flex-wrap justify-between gap-2 text-[11px] font-mono text-slate-300">
          <span>{{ activeMigration.percent.toFixed(1) }}% · {{ fmtBytes(activeMigration.bytes_copied) }} / {{ fmtBytes(activeMigration.total_bytes) }} ({{ activeMigration.files_copied }}/{{ activeMigration.total_files }} items)</span>
          <span>Speed: {{ fmtSpeed(activeMigration.speed_bytes_per_sec) }} · ETA: {{ fmtETA(activeMigration.eta_seconds) }}</span>
        </div>
        <div class="h-2 w-full rounded-full bg-slate-800 overflow-hidden">
          <div
            class="h-full transition-all duration-300"
            :class="activeMigration.status === 'failed' ? 'bg-rose-500' : activeMigration.status === 'cancelled' ? 'bg-amber-500' : 'bg-sky-500'"
            :style="{ width: `${Math.max(3, Math.min(100, activeMigration.percent || 0))}%` }"
          />
        </div>
      </div>

      <!-- Phase pills -->
      <div class="flex flex-wrap gap-1.5">
        <span
          v-for="(ph, idx) in PHASES"
          :key="ph"
          class="rounded px-2 py-0.5 text-[10px] font-mono capitalize border"
          :class="
            activeMigration.phase === ph
              ? 'border-sky-500/60 bg-sky-500/20 text-sky-200 font-semibold'
              : phaseIndex(activeMigration.phase) > idx || activeMigration.status === 'completed'
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                : 'border-slate-800 bg-slate-950/60 text-slate-500'
          "
        >
          {{ ph }}
        </span>
      </div>

      <div v-if="activeMigration.error" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2 text-xs text-rose-200">
        {{ activeMigration.error }}
      </div>
      <div v-if="activeMigration.cleanup_warning" class="rounded-lg border border-amber-500/40 bg-amber-500/10 p-2 text-xs text-amber-200">
        {{ activeMigration.cleanup_warning }}
      </div>

      <div v-if="showLogs && activeMigration.logs?.length" class="max-h-36 overflow-y-auto rounded-lg bg-slate-950 p-2.5 font-mono text-[11px] text-slate-300 space-y-0.5">
        <div v-for="(line, i) in activeMigration.logs" :key="i">{{ line }}</div>
      </div>
    </div>

    <!-- Role Cards -->
    <div class="grid gap-3 md:grid-cols-2">
      <div
        v-for="role in data?.roles || []"
        :key="role.role"
        class="rounded-xl border bg-slate-950/70 p-4 flex flex-col justify-between gap-3"
        :class="
          role.status === 'configured' || role.status === 'migrating' || role.status === 'disabled'
            ? 'border-slate-800'
            : role.status === 'unassigned'
              ? 'border-amber-500/40'
              : 'border-rose-500/50'
        "
      >
        <div class="space-y-2">
          <div class="flex items-start justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-sky-500/10 border border-sky-500/30 text-sky-300">
                <component :is="roleIcon(role.role)" class="h-4 w-4" />
              </div>
              <div class="min-w-0">
                <div class="text-xs font-semibold text-slate-100 truncate">{{ role.label }}</div>
                <div class="font-mono text-[10px] text-slate-500">{{ role.subvolume }}</div>
              </div>
            </div>
            <span
              class="shrink-0 rounded-full px-2 py-0.5 text-[10px] font-medium border"
              :class="
                role.status === 'configured'
                  ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
                  : role.status === 'migrating'
                    ? 'border-sky-500/40 bg-sky-500/10 text-sky-300'
                    : role.status === 'disabled'
                      ? 'border-sky-500/35 bg-sky-500/10 text-sky-300'
                      : role.status === 'unassigned'
                        ? 'border-amber-500/40 bg-amber-500/10 text-amber-300'
                        : 'border-rose-500/40 bg-rose-500/10 text-rose-300'
              "
            >
              {{ role.status === 'unassigned' ? 'Disabled / Unassigned' : role.status === 'disabled' ? 'Configured (Service Off)' : role.status }}
            </span>
          </div>
          <p class="text-[11px] text-slate-400 leading-relaxed">{{ role.description }}</p>

          <div
            v-if="role.status === 'unassigned'"
            class="rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5 text-[11px] text-amber-200 flex items-start gap-1.5"
          >
            <AlertTriangle class="h-3.5 w-3.5 shrink-0 mt-0.5 text-amber-400" />
            <span>Disabled: assign a healthy volume to enable {{ role.subvolume }}.</span>
          </div>
          <div
            v-else-if="role.status === 'disabled'"
            class="rounded-lg border border-sky-500/25 bg-sky-500/10 px-2.5 py-1.5 text-[11px] text-sky-200 flex items-start gap-1.5"
          >
            <ShieldCheck class="h-3.5 w-3.5 shrink-0 mt-0.5 text-sky-400" />
            <span>Volume configured ({{ role.subvolume }} ready). Enable User Home Service in User &amp; Group when you want personal home directories active.</span>
          </div>
          <div
            v-else-if="role.status !== 'configured' && role.status !== 'migrating'"
            class="rounded-lg border border-rose-500/35 bg-rose-500/10 px-2.5 py-1.5 text-[11px] text-rose-200 flex items-start justify-between gap-2"
          >
            <div class="flex items-start gap-1.5">
              <AlertTriangle class="h-3.5 w-3.5 shrink-0 mt-0.5 text-rose-400" />
              <span v-if="role.status === 'degraded_enospc' || role.status === 'read_only'">
                Volume Full / Read-Only (ENOSPC). Clean temporary files or free space on {{ role.volume_name }}.
              </span>
              <span v-else>Assigned volume is {{ role.status }}. Repair the storage pool, reassign, or detach this role.</span>
            </div>
            <button
              v-if="(role.status === 'degraded_enospc' || role.status === 'read_only') && role.volume_id"
              type="button"
              :disabled="recoveringVol === role.volume_id"
              class="shrink-0 rounded border border-rose-400/50 bg-rose-500/20 px-2 py-0.5 text-[10px] font-semibold text-rose-100 hover:bg-rose-500/30 disabled:opacity-50 cursor-pointer"
              @click="recoverVolumeSpace(role.volume_id)"
            >
              {{ recoveringVol === role.volume_id ? 'Cleaning...' : 'Clean Temp & Recover' }}
            </button>
          </div>

          <div class="space-y-1 pt-1 text-[11px]">
            <div class="flex justify-between gap-2">
              <span class="text-slate-500">Assigned Volume</span>
              <span class="font-semibold text-slate-200 truncate">{{ role.volume_name || 'Not configured' }}</span>
            </div>
            <div v-if="role.full_path" class="flex justify-between gap-2">
              <span class="text-slate-500">Path</span>
              <span class="font-mono text-slate-300 truncate">{{ role.full_path }}</span>
            </div>
            <div class="flex justify-between gap-2">
              <span class="text-slate-500">Role Usage</span>
              <span class="font-mono text-slate-200">{{ fmtBytes(role.used_bytes) }}</span>
            </div>
            <div v-if="role.volume_id" class="flex justify-between gap-2">
              <span class="text-slate-500">Volume Free</span>
              <span class="font-mono text-slate-300">{{ fmtBytes(role.free_bytes) }}</span>
            </div>
            <div v-if="role.role === 'user_home'" class="flex items-center justify-between gap-2 pt-1">
              <span class="text-slate-500">User Home Service</span>
              <button
                type="button"
                class="text-sky-300 hover:underline font-medium"
                @click="emit('open-users')"
              >
                {{ data?.user_home_enabled ? 'Enabled' : 'Disabled' }} · User &amp; Group
              </button>
            </div>
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <ActionButton
            size="xs"
            variant="primary"
            class="flex-1"
            :disabled="migrationRunning || (data?.volumes?.length || 0) === 0"
            @click="openChangeModal(role)"
          >
            {{ role.volume_id ? 'Change Volume' : 'Assign Volume' }}
          </ActionButton>
          <ActionButton
            v-if="role.volume_id"
            size="xs"
            variant="danger"
            :disabled="migrationRunning"
            @click="openDetachModal(role)"
          >
            Disable &amp; Detach
          </ActionButton>
        </div>
      </div>
    </div>

    <div v-if="sharedVolumesNotice.length > 0" class="rounded-xl border border-sky-500/30 bg-sky-500/10 p-3 text-xs text-sky-200 flex items-start gap-2">
      <ShieldCheck class="h-4 w-4 shrink-0 text-sky-400 mt-0.5" />
      <span>Shared volume notice: {{ sharedVolumesNotice.join('; ') }}. Multiple roles can safely share one volume via separate Btrfs subvolumes.</span>
    </div>

    <!-- Available Volumes -->
    <div class="space-y-2.5">
      <div class="text-xs font-semibold text-slate-200">Available Volumes</div>
      <div v-if="(data?.volumes?.length || 0) === 0" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 text-xs text-slate-400">
        No volumes found. Create a storage pool and volume in Storage Manager first.
      </div>
      <div v-else class="grid gap-3 sm:grid-cols-2">
        <div
          v-for="vol in data?.volumes || []"
          :key="vol.volume_id"
          class="rounded-xl border border-slate-800 bg-slate-950/60 p-3.5 space-y-2"
        >
          <div class="flex items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <HardDrive class="h-4 w-4 shrink-0 text-sky-300" />
              <div class="min-w-0">
                <div class="text-xs font-semibold text-slate-100 truncate">{{ vol.name }}</div>
                <div class="text-[11px] text-slate-400 truncate">{{ vol.pool_name || vol.pool_id }} · {{ vol.encryption.toUpperCase() }} + {{ vol.fs_type.toUpperCase() }}</div>
              </div>
            </div>
            <div class="flex items-center gap-1.5 shrink-0">
              <span v-if="vol.has_ssd_cache" class="rounded px-1.5 py-0.5 text-[10px] border border-violet-500/40 bg-violet-500/15 text-violet-300">
                SSD Cache
              </span>
              <span
                class="rounded px-1.5 py-0.5 text-[10px] border"
                :class="vol.eligible ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' : 'border-amber-500/40 bg-amber-500/15 text-amber-300'"
              >
                {{ vol.mounted ? vol.health_status : 'locked' }}
              </span>
            </div>
          </div>

          <div class="flex justify-between text-[11px] font-mono text-slate-400">
            <span>Used: {{ fmtBytes(vol.used_bytes) }}</span>
            <span>Free: {{ fmtBytes(vol.free_bytes) }} / {{ fmtBytes(vol.total_bytes) }}</span>
          </div>
          <div v-if="(vol.assigned_roles?.length || 0) > 0" class="flex flex-wrap gap-1 pt-0.5">
            <span
              v-for="r in vol.assigned_roles"
              :key="r"
              class="rounded-md border border-sky-500/30 bg-sky-500/15 px-2 py-0.5 text-[10px] text-sky-200"
            >
              {{ roleLabel(r) }}
            </span>
          </div>
          <div v-if="!vol.eligible && vol.ineligible_reason" class="text-[11px] text-amber-300">
            {{ vol.ineligible_reason }}
          </div>
        </div>
      </div>
    </div>

    <!-- Migration History -->
    <div v-if="(data?.history?.length || 0) > 0" class="space-y-2">
      <div class="text-xs font-semibold text-slate-200">Recent Migrations</div>
      <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
        <table class="w-full text-left text-[11px]">
          <thead class="border-b border-slate-800 text-slate-400">
            <tr>
              <th class="px-3 py-2 font-medium">Role</th>
              <th class="px-3 py-2 font-medium">Route</th>
              <th class="px-3 py-2 font-medium">Transferred</th>
              <th class="px-3 py-2 font-medium">Status</th>
              <th class="px-3 py-2 font-medium">Finished</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/60">
            <tr v-for="rec in data?.history || []" :key="rec.id" class="text-slate-300">
              <td class="px-3 py-2 font-medium">{{ rec.role_label }}</td>
              <td class="px-3 py-2 font-mono">{{ rec.source_volume_name }} &rarr; {{ rec.target_volume_name }}</td>
              <td class="px-3 py-2 font-mono">{{ fmtBytes(rec.bytes_transferred) }}</td>
              <td class="px-3 py-2">
                <span
                  class="rounded px-1.5 py-0.5 text-[10px]"
                  :class="rec.status === 'completed' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-amber-500/15 text-amber-300'"
                >
                  {{ rec.status }}
                </span>
              </td>
              <td class="px-3 py-2 text-slate-400">{{ fmtTimestamp(rec.finished_at) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- Modal: Change Volume & Confirm Migration -->
    <div v-if="changeModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!changeModal.submitting && (changeModal = null)">
      <div class="relative w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="changeModal.submitting" label="Updating storage location..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-slate-100">Change Volume — {{ changeModal.role.label }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="changeModal = null"><X class="h-4 w-4" /></button>
        </div>

        <div class="space-y-2">
          <div class="text-xs text-slate-400">Select target volume for <span class="font-mono text-slate-200">{{ changeModal.role.subvolume }}</span>:</div>
          <div class="space-y-2 max-h-60 overflow-y-auto pr-1">
            <label
              v-for="vol in data?.volumes || []"
              :key="vol.volume_id"
              class="flex items-start gap-2.5 rounded-xl border p-3 text-xs transition"
              :class="[
                changeModal.targetVolumeID === vol.volume_id ? 'border-sky-500 bg-sky-500/10' : 'border-slate-800 bg-slate-950/60',
                targetVolumeDisabledReason(vol, changeModal.role) ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer hover:border-slate-700',
              ]"
            >
              <input
                v-model="changeModal.targetVolumeID"
                type="radio"
                :value="vol.volume_id"
                :disabled="Boolean(targetVolumeDisabledReason(vol, changeModal.role))"
                class="mt-0.5"
              />
              <div class="min-w-0 flex-1">
                <div class="flex items-center justify-between gap-2">
                  <span class="font-semibold text-slate-100">{{ vol.name }}</span>
                  <span class="font-mono text-[11px] text-slate-300">{{ fmtBytes(vol.free_bytes) }} free</span>
                </div>
                <div class="text-[11px] text-slate-400">{{ vol.pool_name || vol.pool_id }} · {{ vol.mount_path }}</div>
                <div v-if="targetVolumeDisabledReason(vol, changeModal.role)" class="text-[11px] text-amber-300 mt-0.5">
                  {{ targetVolumeDisabledReason(vol, changeModal.role) }}
                </div>
              </div>
            </label>
          </div>
        </div>

        <div
          v-if="changeModal.role.volume_id && selectedTargetVolume() && changeModal.role.volume_id !== selectedTargetVolume()?.volume_id && changeModal.role.used_bytes > 0"
          class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200 space-y-1"
        >
          <div class="font-semibold flex items-center gap-1.5">
            <AlertTriangle class="h-4 w-4 shrink-0" />
            Background Data Migration Required
          </div>
          <div>
            Moving <strong>{{ fmtBytes(changeModal.role.used_bytes) }}</strong> from
            <span class="font-mono">{{ changeModal.role.volume_name }}</span> to
            <span class="font-mono">{{ selectedTargetVolume()?.name }}</span>.
            Do not power off or reboot the NAS until verification and switchover finish.
          </div>
        </div>

        <InlineErrorAlert v-if="modalErr" :message="modalErr" />

        <div class="flex justify-end gap-2">
          <ActionButton :disabled="changeModal.submitting" @click="changeModal = null">Cancel</ActionButton>
          <ActionButton
            variant="primary"
            :loading="changeModal.submitting"
            :disabled="!selectedTargetVolume() || Boolean(targetVolumeDisabledReason(selectedTargetVolume()!, changeModal.role))"
            @click="confirmChangeVolume"
          >
            {{ changeModal.role.volume_id && changeModal.role.volume_id !== selectedTargetVolume()?.volume_id && changeModal.role.used_bytes > 0 ? 'Start Migration' : 'Assign Volume' }}
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- Modal: Disable & Detach System Folder -->
    <div v-if="detachModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="!detachModal.submitting && (detachModal = null)">
      <div class="relative w-full max-w-md rounded-2xl border border-rose-500/40 bg-slate-900 p-5 space-y-4 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="detachModal.submitting" label="Detaching system location..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-slate-100">Disable &amp; Detach — {{ detachModal.role.label }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="detachModal = null"><X class="h-4 w-4" /></button>
        </div>

        <div class="rounded-xl border border-amber-500/35 bg-amber-500/10 p-3 text-amber-200 space-y-1.5">
          <div class="flex items-center gap-1.5 font-semibold">
            <AlertTriangle class="h-4 w-4 shrink-0 text-amber-400" />
            <span>Functionality will become unavailable</span>
          </div>
          <p class="leading-relaxed">{{ detachImpactText(detachModal.role.role) }}</p>
        </div>

        <div class="rounded-lg border border-slate-800 bg-slate-950/60 p-3 space-y-1 text-[11px] text-slate-300">
          <div class="flex justify-between gap-2">
            <span class="text-slate-500">Role / Subvolume</span>
            <span class="font-mono">{{ detachModal.role.label }} ({{ detachModal.role.subvolume }})</span>
          </div>
          <div class="flex justify-between gap-2">
            <span class="text-slate-500">Current Volume</span>
            <span class="font-semibold">{{ detachModal.role.volume_name || detachModal.role.volume_id }}</span>
          </div>
          <div v-if="detachModal.role.used_bytes > 0" class="flex justify-between gap-2">
            <span class="text-slate-500">Stored Data</span>
            <span class="font-mono">{{ fmtBytes(detachModal.role.used_bytes) }}</span>
          </div>
        </div>

        <label class="flex items-start gap-2.5 rounded-lg border border-slate-800 bg-slate-950/60 p-3 cursor-pointer text-slate-200">
          <input v-model="detachModal.deleteData" type="checkbox" class="mt-0.5 rounded accent-rose-500" />
          <span>
            Also permanently delete <span class="font-mono">{{ detachModal.role.subvolume }}</span> data from <strong>{{ detachModal.role.volume_name || detachModal.role.volume_id }}</strong> (cannot be undone)
          </span>
        </label>

        <InlineErrorAlert v-if="modalErr" :message="modalErr" />

        <div class="flex justify-end gap-2">
          <ActionButton :disabled="detachModal.submitting" @click="detachModal = null">Cancel</ActionButton>
          <ActionButton variant="danger" :loading="detachModal.submitting" @click="confirmDetachRole">
            Disable &amp; Detach
          </ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
