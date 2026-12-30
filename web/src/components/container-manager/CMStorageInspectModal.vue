<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ArrowRightLeft, HardDrive, RefreshCw, Trash2, X } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

const props = defineProps<{
  open: boolean
  pool?: CMStoragePoolItem | null
  storages?: CMStoragePoolItem[]
}>()

const emit = defineEmits<{
  close: []
  cleaned: []
  openProject: [projectId: string]
  relocateProject: [projectId: string]
  moveBackup: [backupUri: string, sourcePoolId: string]
}>()

const dockerTaskStore = useDockerTaskStore()
const loading = ref(false)
const cleaning = ref(false)
const error = ref('')
const activeTab = ref<'projects' | 'volumes' | 'data' | 'backups' | 'orphans'>('projects')
const inspectData = ref<any>(null)

function poolSupports(tab: 'projects' | 'volumes' | 'data' | 'backups' | 'orphans'): boolean {
  const pool = props.pool
  if (!pool) return false
  if (pool.type === 'pbs') return tab === 'backups'
  const cts = pool.content_types || []
  if (cts.length === 0) return true
  if (tab === 'projects' || tab === 'data') return cts.includes('projects')
  if (tab === 'volumes') return cts.includes('volumes')
  if (tab === 'backups') return cts.includes('backup')
  return true
}

const availableTabs = computed(() => {
  const defs: Array<{ id: 'projects' | 'volumes' | 'data' | 'backups' | 'orphans'; label: string }> = [
    { id: 'projects', label: `Compose Projects (${visibleRowsForTab('projects').length + incomingRowsForTab('projects').length})` },
    { id: 'volumes', label: `Quota Volumes (${visibleRowsForTab('volumes').length + incomingRowsForTab('volumes').length})` },
    { id: 'data', label: `Auto Data (${visibleRowsForTab('data').length})` },
    { id: 'backups', label: `Backups (${visibleRowsForTab('backups').length + incomingRowsForTab('backups').length})` },
    { id: 'orphans', label: `Orphans & Temp (${visibleRowsForTab('orphans').length})` },
  ]
  return defs.filter((d) => poolSupports(d.id))
})

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function formatTime(iso?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
}

function visibleRowsForTab(tab: 'projects' | 'volumes' | 'data' | 'backups' | 'orphans') {
  if (!inspectData.value) return []
  let rows: any[] = []
  switch (tab) {
    case 'projects':
      rows = inspectData.value.projects || []
      break
    case 'volumes':
      rows = inspectData.value.volumes || []
      break
    case 'data':
      rows = inspectData.value.data_dirs || []
      break
    case 'backups':
      rows = inspectData.value.backups || []
      break
    default:
      rows = inspectData.value.orphans || []
      break
  }
  return rows.filter((item) => !dockerTaskStore.isTargetRecentlyDeleted(item.path) && !dockerTaskStore.isTargetRecentlyDeleted(item.id))
}

function incomingRowsForTab(tab: 'projects' | 'volumes' | 'data' | 'backups' | 'orphans') {
  const poolId = props.pool?.id
  if (!poolId) return []
  const poolPath = (props.pool?.path || '').replace(/\/+$/, '')
  const existing = visibleRowsForTab(tab)
  return dockerTaskStore.activeTasks.value.filter((op) => {
    if (tab === 'projects') {
      if (op.kind !== 'project_relocate' && op.kind !== 'project_restore' && op.kind !== 'project_create') return false
      if (op.dest_path && op.dest_path !== poolId) return false
      if (op.kind === 'project_relocate' && op.dest_path !== poolId) return false
      return !existing.some((x) => (op.project_id && x.id === op.project_id) || (op.project_name && x.name === op.project_name))
    }
    if (tab === 'volumes') {
      const isRelocateAll = op.kind === 'project_relocate' && op.action === 'relocate_all' && op.dest_path === poolId
      const isVDiskMoveIn = op.kind === 'vdisk_move' && poolPath && op.dest_path?.startsWith(poolPath + '/')
      const isVDiskCreateIn = op.kind === 'vdisk_create' && op.dest_path === poolId
      if (!isRelocateAll && !isVDiskMoveIn && !isVDiskCreateIn) return false
      if (op.kind === 'vdisk_move') {
        return !existing.some((x) => x.id === op.target)
      }
      return true
    }
    if (tab === 'backups') {
      if (op.kind !== 'project_backup' && op.kind !== 'backup_move') return false
      if (op.dest_path !== poolId) return false
      if (op.kind === 'backup_move') {
        const fn = (op.target || '').split('/').pop() || ''
        return !existing.some((x) => x.name === fn)
      }
      return true
    }
    return false
  })
}

const inspectRows = computed(() => visibleRowsForTab(activeTab.value))
const incomingRows = computed(() => incomingRowsForTab(activeTab.value))

function rowActiveOp(item: any) {
  const poolId = props.pool?.id
  if (!poolId) return null
  if (activeTab.value === 'projects') {
    return dockerTaskStore.getProjectActiveOp(item.id, item.name)
  }
  if (activeTab.value === 'volumes') {
    return (
      dockerTaskStore.getVDiskActiveOp(item.id, item.name) ||
      dockerTaskStore.activeTasks.value.find(
        (t) =>
          t.kind === 'project_relocate' &&
          t.action === 'relocate_all' &&
          t.source_path === poolId &&
          item.project &&
          t.project_name?.toLowerCase() === item.project.toLowerCase(),
      ) ||
      null
    )
  }
  if (activeTab.value === 'backups') {
    return dockerTaskStore.getBackupActiveOp(item.path)
  }
  if (activeTab.value === 'orphans') {
    return dockerTaskStore.getOrphanCleanupOp(poolId, item.path)
  }
  return null
}

async function loadInspect(silent = false) {
  if (!props.pool?.id) return
  if (!silent) loading.value = true
  error.value = ''
  try {
    const res = await fetch(`/api/v1/docker/storages/${encodeURIComponent(props.pool.id)}/inspect`, { cache: 'no-store' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    inspectData.value = data
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to inspect storage pool'
  } finally {
    if (!silent) loading.value = false
  }
}

watch(
  () => [props.open, props.pool?.id],
  () => {
    if (props.open && props.pool?.id) {
      inspectData.value = null
      const first = (['projects', 'volumes', 'data', 'backups', 'orphans'] as const).find((t) => poolSupports(t))
      activeTab.value = first || 'projects'
      void loadInspect()
    }
  },
  { immediate: true },
)

watch(
  () => dockerTaskStore.lastChange.seq,
  () => {
    if (props.open && props.pool?.id) {
      void loadInspect(true)
    }
  },
)

async function deleteVolumeItem(item: any) {
  if (!item?.id) return
  error.value = ''
  try {
    await dockerTaskStore.enqueueAsyncDelete(`/api/v1/docker/volumes/quota/${encodeURIComponent(item.id)}`)
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Delete quota volume failed'
  }
}

async function deleteBackupItem(item: any) {
  if (!item?.path) return
  error.value = ''
  try {
    await dockerTaskStore.enqueueAsyncDelete(`/api/v1/docker/backups?backup_uri=${encodeURIComponent(item.path)}`)
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Delete backup failed'
  }
}

async function cleanupOrphans(paths: string[]) {
  if (!props.pool?.id || cleaning.value) return
  cleaning.value = true
  error.value = ''
  try {
    await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/storages/${encodeURIComponent(props.pool.id)}/cleanup`, { paths })
    emit('cleaned')
    window.setTimeout(() => void loadInspect(), 600)
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Cleanup failed'
  } finally {
    cleaning.value = false
  }
}
</script>

<template>
  <Teleport to="body">
    <div v-if="open && pool" class="fixed inset-x-0 top-11 bottom-0 z-[85] flex items-center justify-center bg-black/60 p-4" @click.self="emit('close')">
      <div
        class="flex h-[640px] max-h-[calc(100vh-76px)] w-full max-w-5xl flex-col overflow-hidden rounded-xl border shadow-2xl"
        style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);"
      >
      <!-- Header (VMM-style) -->
      <div class="flex items-center justify-between gap-4 border-b px-5 py-3.5 shrink-0" style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);">
        <div class="min-w-0 space-y-1">
          <div class="flex items-center gap-2 font-semibold text-sm">
            <HardDrive class="h-4 w-4 text-[#0077e6] shrink-0" />
            <span class="truncate">{{ pool.name }}</span>
            <span class="rounded px-1.5 py-0.5 font-mono text-[10px] uppercase" style="background-color: var(--puq-bg-muted);">
              {{ pool.type === 'local' ? 'local_btrfs' : pool.type }}
            </span>
            <span
              class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
              :class="
                pool.status === 'healthy' || pool.online
                  ? 'bg-emerald-500/15 text-emerald-500'
                  : 'bg-rose-500/15 text-rose-500'
              "
            >
              {{ pool.status || (pool.online ? 'healthy' : 'offline') }}
            </span>
            <PuqLoader v-if="loading && inspectData" variant="spinner" size="xs" />
          </div>
          <div class="text-[11px] font-mono truncate" style="color: var(--puq-text-muted);">{{ pool.path || '—' }}</div>
          <div v-if="pool.total_bytes > 0" class="flex items-center gap-3 text-[11px]" style="color: var(--puq-text-muted);">
            <div class="h-1.5 w-36 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
              <div
                class="h-full bg-[#0077e6]"
                :style="{ width: `${Math.min(100, Math.round((pool.used_bytes / pool.total_bytes) * 100))}%` }"
              />
            </div>
            <span class="font-mono">
              {{ formatBytes(pool.used_bytes) }} used · {{ formatBytes(pool.free_bytes) }} free · {{ formatBytes(pool.total_bytes) }} total
            </span>
          </div>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
            :disabled="loading"
            @click="loadInspect(false)"
          >
            <RefreshCw class="h-3.5 w-3.5" :class="loading ? 'animate-spin' : ''" />
            <span>Refresh</span>
          </button>
          <button
            type="button"
            class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
            @click="emit('close')"
          >
            <X class="h-3.5 w-3.5" />
            <span>Close</span>
          </button>
        </div>
      </div>

      <!-- Clickable Summary Cards + Tabs -->
      <div class="border-b px-5 py-2.5 space-y-2.5 shrink-0" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <div v-if="inspectData" class="grid gap-2 text-xs" :style="{ gridTemplateColumns: `repeat(${Math.max(1, availableTabs.length)}, minmax(0, 1fr))` }">
          <button v-if="poolSupports('projects')" type="button" class="rounded-lg border p-2 text-left hover:border-[#0077e6]/50 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-window);" @click="activeTab = 'projects'">
            <div class="text-[10px]" style="color: var(--puq-text-muted);">Compose Projects</div>
            <div class="font-semibold font-mono mt-0.5">{{ formatBytes(inspectData.projects_bytes) }}</div>
          </button>
          <button v-if="poolSupports('volumes')" type="button" class="rounded-lg border p-2 text-left hover:border-[#0077e6]/50 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-window);" @click="activeTab = 'volumes'">
            <div class="text-[10px]" style="color: var(--puq-text-muted);">Quota Volumes</div>
            <div class="font-semibold font-mono mt-0.5">{{ formatBytes(inspectData.volumes_bytes) }}</div>
          </button>
          <button v-if="poolSupports('data')" type="button" class="rounded-lg border p-2 text-left hover:border-[#0077e6]/50 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-window);" @click="activeTab = 'data'">
            <div class="text-[10px]" style="color: var(--puq-text-muted);">Auto Data Dirs</div>
            <div class="font-semibold font-mono mt-0.5">{{ formatBytes(inspectData.data_bytes) }}</div>
          </button>
          <button v-if="poolSupports('backups')" type="button" class="rounded-lg border p-2 text-left hover:border-[#0077e6]/50 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-window);" @click="activeTab = 'backups'">
            <div class="text-[10px]" style="color: var(--puq-text-muted);">Backup Archives</div>
            <div class="font-semibold font-mono mt-0.5">{{ formatBytes(inspectData.backups_bytes) }}</div>
          </button>
          <button v-if="poolSupports('orphans')" type="button" class="rounded-lg border p-2 text-left hover:border-amber-500/50 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-window);" @click="activeTab = 'orphans'">
            <div class="text-[10px]" style="color: var(--puq-text-muted);">Orphans / Temp</div>
            <div class="font-semibold font-mono mt-0.5 text-amber-500">{{ formatBytes(inspectData.orphans_bytes) }}</div>
          </button>
        </div>

        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap gap-1.5">
            <button
              v-for="t in availableTabs"
              :key="t.id"
              type="button"
              class="rounded-lg px-3 py-1.5 text-xs font-semibold cursor-pointer"
              :class="activeTab === t.id ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'"
              @click="activeTab = t.id"
            >
              {{ t.label }}
            </button>
          </div>
          <button
            v-if="activeTab === 'orphans' && (inspectData?.orphans?.length || 0) > 0"
            type="button"
            :disabled="cleaning"
            class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-rose-600 hover:bg-rose-500 text-white text-xs font-semibold cursor-pointer disabled:opacity-50"
            @click="cleanupOrphans([])"
          >
            <Trash2 class="w-3.5 h-3.5" />
            <span>Clean Up All Orphans</span>
          </button>
        </div>
      </div>

      <!-- Body -->
      <div class="flex-1 overflow-y-auto p-5 text-xs space-y-3">
        <InlineErrorAlert v-if="error" :message="error" />
        <div v-if="loading && !inspectData" class="p-10 flex flex-col items-center justify-center gap-2" style="color: var(--puq-text-muted);">
          <PuqLoader variant="spinner" size="md" />
          <span>Scanning container storage contents...</span>
        </div>

        <div v-else-if="inspectData" class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
          <table class="w-full text-left text-xs">
            <thead class="puq-table-head">
              <tr>
                <th class="px-3 py-2">Name / ID</th>
                <th v-if="activeTab === 'volumes'" class="px-3 py-2">Project</th>
                <th v-if="activeTab === 'projects' || activeTab === 'volumes' || activeTab === 'orphans'" class="px-3 py-2">Status / Reason</th>
                <th class="px-3 py-2">Path</th>
                <th class="px-3 py-2">Modified</th>
                <th class="px-3 py-2 text-right">Size</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody class="divide-y" style="border-color: var(--puq-border);">
              <tr v-for="op in incomingRows" :key="op.id" class="bg-sky-500/[0.06]">
                <td class="px-3 py-2.5 font-semibold whitespace-nowrap">
                  <div class="text-sky-500">{{ op.project_name || (op.target && op.target.includes('/') ? op.target.split('/').pop() : op.target) || op.title }}</div>
                  <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-normal text-sky-400">
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ dockerTaskStore.formatCMOpLabel(op) }}</span>
                  </div>
                </td>
                <td v-if="activeTab === 'volumes'" class="px-3 py-2.5">{{ op.project_name || '—' }}</td>
                <td v-if="activeTab === 'projects' || activeTab === 'volumes' || activeTab === 'orphans'" class="px-3 py-2.5">
                  <span class="rounded-full bg-sky-500/20 px-2 py-0.5 text-[10px] font-semibold uppercase text-sky-400">Receiving</span>
                </td>
                <td class="px-3 py-2.5 font-mono text-[11px] truncate max-w-[320px]" style="color: var(--puq-text-muted);">{{ op.dest_path || '—' }}</td>
                <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap" style="color: var(--puq-text-muted);">Transferring...</td>
                <td class="px-3 py-2.5 text-right font-mono whitespace-nowrap">{{ op.bytes_total ? formatBytes(op.bytes_total) : '—' }}</td>
                <td class="px-3 py-2.5 text-right whitespace-nowrap">
                  <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="dockerTaskStore.cancelTask(op.id)">Cancel</button>
                  <span v-else class="text-[11px]" style="color: var(--puq-text-muted);">—</span>
                </td>
              </tr>

              <tr v-if="inspectRows.length === 0 && incomingRows.length === 0">
                <td :colspan="activeTab === 'volumes' ? 7 : activeTab === 'projects' || activeTab === 'orphans' ? 6 : 5" class="px-4 py-8 text-center" style="color: var(--puq-text-muted);">
                  No items in this category.
                </td>
              </tr>

              <tr v-for="item in inspectRows" :key="item.path" class="puq-table-row">
                <td class="px-3 py-2.5 font-semibold whitespace-nowrap">
                  <button
                    v-if="activeTab === 'projects' || activeTab === 'data'"
                    type="button"
                    class="text-sky-500 hover:underline cursor-pointer text-left"
                    @click="emit('openProject', item.id); emit('close')"
                  >
                    {{ item.name }}
                  </button>
                  <span v-else>{{ item.name }}</span>
                  <div
                    v-if="rowActiveOp(item)"
                    class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-normal ml-1.5"
                    :class="rowActiveOp(item)?.action === 'delete' || rowActiveOp(item)?.kind === 'storage_cleanup' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                  >
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ dockerTaskStore.formatCMOpLabel(rowActiveOp(item)!) }}</span>
                  </div>
                </td>
                <td v-if="activeTab === 'volumes'" class="px-3 py-2.5">{{ item.project || '—' }}</td>
                <td v-if="activeTab === 'projects' || activeTab === 'volumes' || activeTab === 'orphans'" class="px-3 py-2.5 whitespace-nowrap">
                  <span v-if="item.reason" class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-amber-500">
                    {{ item.reason }}
                  </span>
                  <span
                    v-else
                    class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                    :class="
                      item.status === 'running' || item.status === 'mounted'
                        ? 'bg-emerald-500/15 text-emerald-500'
                        : 'bg-slate-500/15 text-slate-500'
                    "
                  >
                    {{ item.status || 'stopped' }}
                  </span>
                </td>
                <td class="px-3 py-2.5 font-mono text-[11px] truncate max-w-[320px]" :title="item.path">{{ item.path }}</td>
                <td class="px-3 py-2.5 font-mono text-[11px] whitespace-nowrap" style="color: var(--puq-text-muted);">{{ formatTime(item.modified_at) }}</td>
                <td class="px-3 py-2.5 text-right font-mono whitespace-nowrap">
                  <div>{{ formatBytes(item.size_bytes) }}</div>
                  <div v-if="item.provisioned_bytes" class="text-[10px]" style="color: var(--puq-text-muted);">
                    of {{ formatBytes(item.provisioned_bytes) }}
                  </div>
                </td>
                <td class="px-3 py-2.5 text-right whitespace-nowrap">
                  <div class="inline-flex items-center justify-end gap-1">
                    <button
                      v-if="rowActiveOp(item)?.can_cancel"
                      type="button"
                      class="rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-400 cursor-pointer"
                      @click="dockerTaskStore.cancelTask(rowActiveOp(item)!.id)"
                    >
                      Cancel
                    </button>
                    <button
                      v-if="activeTab === 'projects'"
                      type="button"
                      :disabled="Boolean(rowActiveOp(item))"
                      class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                      style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                      @click="emit('relocateProject', item.id)"
                    >
                      <ArrowRightLeft class="h-3 w-3" />
                      <span>Relocate</span>
                    </button>
                    <button
                      v-else-if="activeTab === 'volumes'"
                      type="button"
                      :disabled="Boolean(rowActiveOp(item))"
                      class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-500 hover:bg-rose-500/10 cursor-pointer disabled:opacity-40"
                      @click="deleteVolumeItem(item)"
                    >
                      <Trash2 class="h-3 w-3" />
                      <span>Delete</span>
                    </button>
                    <template v-else-if="activeTab === 'backups'">
                      <button
                        v-if="pool?.type !== 'pbs' && (storages || []).filter((s) => s.online && s.type !== 'pbs' && s.content_types?.includes('backup')).length > 1"
                        type="button"
                        :disabled="Boolean(rowActiveOp(item))"
                        class="inline-flex items-center gap-1 rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer"
                        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                        @click="emit('moveBackup', item.path, pool!.id)"
                      >
                        <ArrowRightLeft class="h-3 w-3" />
                        <span>Move</span>
                      </button>
                      <button
                        type="button"
                        :disabled="Boolean(rowActiveOp(item))"
                        class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-500 hover:bg-rose-500/10 cursor-pointer disabled:opacity-40"
                        @click="deleteBackupItem(item)"
                      >
                        <Trash2 class="h-3 w-3" />
                        <span>Delete</span>
                      </button>
                    </template>
                    <button
                      v-else-if="activeTab === 'orphans'"
                      type="button"
                      :disabled="cleaning || Boolean(rowActiveOp(item))"
                      class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-1 text-[11px] text-rose-500 hover:bg-rose-500/10 cursor-pointer disabled:opacity-45"
                      @click="cleanupOrphans([item.path])"
                    >
                      <Trash2 class="h-3 w-3" />
                      <span>Delete</span>
                    </button>
                    <span v-else class="text-[11px]" style="color: var(--puq-text-muted);">—</span>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
      </div>
    </div>
  </Teleport>
</template>
