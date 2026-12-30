<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { Archive, ArrowRightLeft, Lock, Plus, RefreshCw, Unlock } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'
import type { CMTaskItem } from '../../desktop/types'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

export interface CMBackupItem {
  id: string
  backup_uri: string
  project_id?: string
  project_uuid?: string
  project_name: string
  storage_id: string
  storage_name: string
  storage_type: string
  format: string
  consistency_mode?: string
  size_bytes: number
  protected: boolean
  notes?: string
  created_at: string
}

export interface CMBackupJobItem {
  id: string
  name: string
  enabled: boolean
  all_projects: boolean
  project_ids?: string[]
  storage_id: string
  consistency_mode: string
  include_images: boolean
  schedule_type: string
  schedule_time: string
  weekday: number
  retention: {
    keep_last: number
    keep_daily: number
    keep_weekly: number
    keep_monthly: number
  }
  last_run_at?: string
  last_status?: string
  last_error?: string
  running?: boolean
  active_op_id?: string
}

const props = defineProps<{
  backups: CMBackupItem[]
  jobs: CMBackupJobItem[]
  projects: Array<{ id: string; name: string }>
  storages: CMStoragePoolItem[]
  loading: boolean
}>()

const emit = defineEmits<{
  refresh: []
  backupNow: []
  restore: [bkp: CMBackupItem]
  moveBackup: [bkp: CMBackupItem]
  toggleProtect: [bkp: CMBackupItem]
  deleteBackup: [bkp: CMBackupItem]
  addJob: []
  editJob: [job: CMBackupJobItem]
  runJob: [job: CMBackupJobItem]
  cancelJob: [job: CMBackupJobItem]
  deleteJob: [job: CMBackupJobItem]
}>()

const dockerTaskStore = useDockerTaskStore()
const subTab = ref<'jobs' | 'archives'>('jobs')
const filterProject = ref('')
const filterStorage = ref('')

const movableLocalBackupPoolsCount = computed(() =>
  props.storages.filter((s) => s.online && s.type !== 'pbs' && s.content_types?.includes('backup')).length,
)

function backupMatchesOp(b: CMBackupItem, op: CMTaskItem): boolean {
  if (op.kind === 'backup_move') {
    const fileName = (op.target || '').split('/').pop() || ''
    return Boolean(fileName && b.backup_uri.endsWith('/' + fileName) && (!op.dest_path || b.storage_id === op.dest_path))
  }
  if (op.kind === 'project_backup') {
    if (op.project_id && b.project_id === op.project_id && (!op.dest_path || b.storage_id === op.dest_path)) {
      const bTs = Date.parse(b.created_at || '')
      const opTs = Date.parse(op.started_at || '')
      if (!Number.isNaN(bTs) && !Number.isNaN(opTs) && Math.abs(bTs - opTs) <= 15000) {
        return true
      }
    }
  }
  return false
}

const filteredBackups = computed(() =>
  props.backups.filter((b) => {
    if (dockerTaskStore.isTargetRecentlyDeleted(b.backup_uri)) return false
    if (filterProject.value && b.project_id !== filterProject.value) return false
    if (filterStorage.value && b.storage_id !== filterStorage.value) return false
    return true
  }),
)

const incomingBackups = computed(() =>
  dockerTaskStore.activeTasks.value.filter((op) => {
    if (op.kind !== 'project_backup' && op.kind !== 'backup_move') return false
    if (filterProject.value && op.project_id !== filterProject.value) return false
    if (filterStorage.value && op.dest_path && op.dest_path !== filterStorage.value) return false
    return !filteredBackups.value.some((b) => backupMatchesOp(b, op))
  }),
)

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}
</script>

<template>
  <div class="space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex items-center gap-2">
        <button
          type="button"
          class="rounded-lg px-3 py-1.5 font-semibold cursor-pointer"
          :class="subTab === 'jobs' ? 'bg-[#0077e6] text-white' : ''"
          :style="subTab !== 'jobs' ? { backgroundColor: 'var(--puq-bg-card)' } : undefined"
          @click="subTab = 'jobs'"
        >
          Backup Schedule Jobs ({{ jobs.length }})
        </button>
        <button
          type="button"
          class="rounded-lg px-3 py-1.5 font-semibold cursor-pointer"
          :class="subTab === 'archives' ? 'bg-[#0077e6] text-white' : ''"
          :style="subTab !== 'archives' ? { backgroundColor: 'var(--puq-bg-card)' } : undefined"
          @click="subTab = 'archives'"
        >
          All Backups ({{ backups.length }})
        </button>
      </div>
      <div class="flex items-center gap-2">
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium cursor-pointer disabled:opacity-50"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          :disabled="loading"
          @click="emit('refresh')"
        >
          <PuqLoader v-if="loading" variant="spinner" size="xs" />
          <RefreshCw v-else class="h-3.5 w-3.5" />
          <span>Refresh</span>
        </button>
        <button
          v-if="subTab === 'jobs'"
          type="button"
          class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] px-3 py-1.5 text-white font-semibold cursor-pointer"
          @click="emit('addJob')"
        >
          <Plus class="h-3.5 w-3.5" />
          <span>Add Backup Job</span>
        </button>
        <button
          v-else
          type="button"
          class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] px-3 py-1.5 text-white font-semibold cursor-pointer"
          @click="emit('backupNow')"
        >
          <Archive class="h-3.5 w-3.5" />
          <span>Backup Now</span>
        </button>
      </div>
    </div>

    <template v-if="subTab === 'jobs'">
      <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <table class="w-full text-xs">
          <thead class="puq-table-head">
            <tr>
              <th class="px-3 py-2 text-left">Enabled</th>
              <th class="px-3 py-2 text-left">Job Name</th>
              <th class="px-3 py-2 text-left">Storage</th>
              <th class="px-3 py-2 text-left">Schedule</th>
              <th class="px-3 py-2 text-left">Projects</th>
              <th class="px-3 py-2 text-left">Retention</th>
              <th class="px-3 py-2 text-left">Last Status</th>
              <th class="px-3 py-2 text-right">Actions</th>
            </tr>
          </thead>
          <tbody class="divide-y" style="border-color: var(--puq-border);">
            <tr v-if="jobs.length === 0">
              <td colspan="8" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">No scheduled backup jobs configured.</td>
            </tr>
            <tr v-for="j in jobs" :key="j.id" class="puq-table-row">
              <td class="px-3 py-2">{{ j.enabled ? 'Yes' : 'No' }}</td>
              <td class="px-3 py-2 font-semibold">{{ j.name }}</td>
              <td class="px-3 py-2">{{ storages.find((s) => s.id === j.storage_id)?.name || j.storage_id }}</td>
              <td class="px-3 py-2 font-mono">{{ j.schedule_type }} {{ j.schedule_time }}</td>
              <td class="px-3 py-2">
                <span v-if="j.all_projects" class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-400">
                  All Projects ({{ projects.length }})
                </span>
                <span v-else class="text-[11px]" style="color: var(--puq-text-muted);">
                  {{ j.project_ids?.length || 0 }} project(s) · {{ j.consistency_mode }}
                </span>
              </td>
              <td class="px-3 py-2 text-[11px]">Keep last {{ j.retention?.keep_last || 0 }}</td>
              <td class="px-3 py-2 text-[11px]">
                <span
                  v-if="j.running"
                  class="inline-flex items-center gap-1 rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-sky-400"
                >
                  <PuqLoader variant="spinner" size="xs" />
                  <span>Running</span>
                </span>
                <span v-else-if="j.last_status === 'failed'" class="rounded bg-rose-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-rose-400" :title="j.last_error">failed</span>
                <span v-else>{{ j.last_status || '—' }}</span>
              </td>
              <td class="px-3 py-2 text-right space-x-1 whitespace-nowrap">
                <button
                  v-if="j.running"
                  type="button"
                  class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer"
                  @click="emit('cancelJob', j)"
                >
                  Cancel
                </button>
                <button
                  v-else
                  type="button"
                  class="rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                  style="border-color: var(--puq-border);"
                  @click="emit('runJob', j)"
                >
                  Run now
                </button>
                <button
                  type="button"
                  class="rounded border px-2 py-0.5 text-[11px] cursor-pointer disabled:opacity-40"
                  style="border-color: var(--puq-border);"
                  :disabled="j.running"
                  @click="emit('editJob', j)"
                >
                  Edit
                </button>
                <button
                  type="button"
                  class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer disabled:opacity-40"
                  :disabled="j.running"
                  @click="emit('deleteJob', j)"
                >
                  Remove
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>

    <template v-else>
      <div class="flex flex-wrap gap-2 text-xs">
        <select v-model="filterProject" class="rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
          <option value="">All Projects</option>
          <option v-for="p in projects" :key="p.id" :value="p.id">{{ p.name }}</option>
        </select>
        <select v-model="filterStorage" class="rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
          <option value="">All Backup Pools</option>
          <option v-for="s in storages.filter((x) => x.content_types?.includes('backup'))" :key="s.id" :value="s.id">{{ s.name }} ({{ s.type.toUpperCase() }})</option>
        </select>
      </div>

      <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
        <table class="w-full text-xs">
          <thead class="puq-table-head">
            <tr>
              <th class="px-3 py-2 text-left">Project</th>
              <th class="px-3 py-2 text-left">Format / Mode</th>
              <th class="px-3 py-2 text-left">Storage</th>
              <th class="px-3 py-2 text-left">Size</th>
              <th class="px-3 py-2 text-left">Created</th>
              <th class="px-3 py-2 text-left">Notes</th>
              <th class="px-3 py-2 text-center">Protected</th>
              <th class="px-3 py-2 text-right">Actions</th>
            </tr>
          </thead>
          <tbody class="divide-y" style="border-color: var(--puq-border);">
            <tr v-for="op in incomingBackups" :key="op.id" class="bg-sky-500/[0.06]">
              <td class="px-3 py-2 font-semibold">
                <div>{{ op.project_name || op.target || op.title }}</div>
                <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-normal text-sky-400">
                  <PuqLoader variant="spinner" size="xs" />
                  <span>{{ dockerTaskStore.formatCMOpLabel(op) }}</span>
                </div>
              </td>
              <td class="px-3 py-2 font-mono text-[11px]">{{ op.kind === 'backup_move' ? 'tar.zst' : 'backup' }}</td>
              <td class="px-3 py-2">
                <span>{{ storages.find((s) => s.id === op.dest_path)?.name || op.dest_path || 'auto' }}</span>
              </td>
              <td class="px-3 py-2 font-mono">—</td>
              <td class="px-3 py-2 text-[11px]" style="color: var(--puq-text-muted);">{{ op.started_at }}</td>
              <td class="px-3 py-2 text-[11px]">{{ op.project_name || '—' }}</td>
              <td class="px-3 py-2 text-center">—</td>
              <td class="px-3 py-2 text-right whitespace-nowrap">
                <button
                  v-if="op.can_cancel"
                  type="button"
                  class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer"
                  @click="dockerTaskStore.cancelTask(op.id)"
                >
                  Cancel
                </button>
              </td>
            </tr>
            <tr v-if="filteredBackups.length === 0 && incomingBackups.length === 0">
              <td colspan="8" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">No container backups found.</td>
            </tr>
            <tr v-for="b in filteredBackups" :key="b.backup_uri" class="puq-table-row">
              <td class="px-3 py-2 font-semibold">
                <div>{{ b.project_name }}</div>
                <div class="text-[10px] font-mono font-normal" style="color: var(--puq-text-muted);">{{ b.id }}</div>
                <div
                  v-if="dockerTaskStore.getBackupActiveOp(b.backup_uri)"
                  class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-normal"
                  :class="dockerTaskStore.getBackupActiveOp(b.backup_uri)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                >
                  <PuqLoader variant="spinner" size="xs" />
                  <span>{{ dockerTaskStore.formatCMOpLabel(dockerTaskStore.getBackupActiveOp(b.backup_uri)!) }}</span>
                </div>
              </td>
              <td class="px-3 py-2 font-mono text-[11px]">{{ b.format }}{{ b.consistency_mode ? ` (${b.consistency_mode})` : '' }}</td>
              <td class="px-3 py-2">
                <span>{{ b.storage_name }}</span>
                <span class="ml-1 rounded px-1.5 py-0.5 text-[10px] font-mono uppercase" style="background-color: var(--puq-bg-muted);">{{ b.storage_type }}</span>
              </td>
              <td class="px-3 py-2 font-mono">{{ b.size_bytes > 0 ? formatBytes(b.size_bytes) : '—' }}</td>
              <td class="px-3 py-2 text-[11px]" style="color: var(--puq-text-muted);">{{ b.created_at }}</td>
              <td class="px-3 py-2 text-[11px] max-w-[180px] truncate" :title="b.notes">{{ b.notes || '—' }}</td>
              <td class="px-3 py-2 text-center">
                <button
                  type="button"
                  :disabled="Boolean(dockerTaskStore.getBackupActiveOp(b.backup_uri))"
                  class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer"
                  :class="b.protected ? 'border-amber-500/50 bg-amber-500/20 text-amber-400' : ''"
                  :style="!b.protected ? 'border-color: var(--puq-border);' : undefined"
                  @click="emit('toggleProtect', b)"
                >
                  <Lock v-if="b.protected" class="h-3 w-3" />
                  <Unlock v-else class="h-3 w-3" />
                  <span>{{ b.protected ? 'Protected' : 'Protect' }}</span>
                </button>
              </td>
              <td class="px-3 py-2 text-right space-x-1 whitespace-nowrap">
                <button
                  type="button"
                  :disabled="Boolean(dockerTaskStore.getBackupActiveOp(b.backup_uri))"
                  class="rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer"
                  style="border-color: var(--puq-border);"
                  @click="emit('restore', b)"
                >
                  Restore
                </button>
                <button
                  v-if="b.storage_type !== 'pbs' && movableLocalBackupPoolsCount > 1"
                  type="button"
                  :disabled="Boolean(dockerTaskStore.getBackupActiveOp(b.backup_uri))"
                  class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer"
                  style="border-color: var(--puq-border);"
                  @click="emit('moveBackup', b)"
                >
                  <ArrowRightLeft class="h-3 w-3" />
                  <span>Move</span>
                </button>
                <button
                  type="button"
                  class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer disabled:opacity-35"
                  :disabled="b.protected || Boolean(dockerTaskStore.getBackupActiveOp(b.backup_uri))"
                  @click="emit('deleteBackup', b)"
                >
                  Delete
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </div>
</template>
