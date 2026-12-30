<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed } from 'vue'
import { Eye, RefreshCw, Plus, Star } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import PuqOccupancyBar from '../ui/PuqOccupancyBar.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'

export interface CMStoragePoolItem {
  id: string
  name: string
  type: 'local' | 'nfs' | 'pbs'
  is_default: boolean
  enabled: boolean
  content_types: string[]
  path?: string
  volume_id?: string
  nfs_server?: string
  nfs_export?: string
  nfs_version?: string
  pbs_server?: string
  pbs_datastore?: string
  pbs_namespace?: string
  pbs_auth_id?: string
  pbs_fingerprint?: string
  has_secret?: boolean
  online: boolean
  total_bytes: number
  used_bytes: number
  free_bytes: number
  project_count: number
  volume_count: number
  backup_count: number
  status: string
  read_only?: boolean
  status_reason?: string
  error?: string
}

const props = defineProps<{
  storages: CMStoragePoolItem[]
  loading: boolean
}>()

const emit = defineEmits<{
  refresh: []
  add: []
  edit: [pool: CMStoragePoolItem]
  inspect: [pool: CMStoragePoolItem]
  setDefault: [pool: CMStoragePoolItem]
  remove: [pool: CMStoragePoolItem]
}>()

const dockerTaskStore = useDockerTaskStore()

function typeLabel(p: CMStoragePoolItem): string {
  if (p.type === 'local') return 'local_btrfs'
  if (p.type === 'nfs') return p.nfs_version && p.nfs_version !== 'auto' ? `NFSv${p.nfs_version}` : 'NFS'
  return p.type
}

function targetLabel(p: CMStoragePoolItem): string {
  if (p.type === 'pbs') {
    const ns = p.pbs_namespace ? ` (ns:${p.pbs_namespace})` : ''
    return `${p.pbs_server || ''}/${p.pbs_datastore || ''}${ns}`
  }
  if (p.type === 'nfs') {
    return `${p.nfs_server || ''}:${p.nfs_export || ''}`
  }
  return p.path || '—'
}

const sortedStorages = computed(() => [...props.storages])
</script>

<template>
  <div class="space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="font-semibold text-sm">Container Storage Pools</div>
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
          <span>Scan Storages</span>
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] px-3 py-1.5 text-white font-semibold cursor-pointer"
          @click="emit('add')"
        >
          <Plus class="h-3.5 w-3.5" />
          <span>Add Storage</span>
        </button>
      </div>
    </div>

    <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
      <table class="w-full text-xs">
        <thead class="puq-table-head">
          <tr>
            <th class="px-3 py-2 text-left">ID</th>
            <th class="px-3 py-2 text-left">Name</th>
            <th class="px-3 py-2 text-left">Type</th>
            <th class="px-3 py-2 text-left">Content</th>
            <th class="px-3 py-2 text-left">Path / Target</th>
            <th class="px-3 py-2 text-left">Usage</th>
            <th class="px-3 py-2 text-left">Status</th>
            <th class="px-3 py-2 text-right">Actions</th>
          </tr>
        </thead>
        <tbody class="divide-y" style="border-color: var(--puq-border);">
          <tr v-for="pool in sortedStorages" :key="pool.id" class="puq-table-row">
            <td class="px-3 py-2 font-mono font-bold whitespace-nowrap">{{ pool.id }}</td>
            <td class="px-3 py-2 font-semibold">
              <div class="flex items-center gap-1.5">
                <span>{{ pool.name }}</span>
                <span v-if="pool.is_default" class="rounded px-1.5 py-0.5 text-[10px] font-medium bg-[#0077e6]/15 text-[#0077e6]">DEFAULT</span>
              </div>
              <div class="text-[10px] font-normal" style="color: var(--puq-text-muted);">
                {{ pool.project_count }} project(s) · {{ pool.volume_count }} disk(s) · {{ pool.backup_count }} backup(s)
              </div>
              <div
                v-for="op in dockerTaskStore.activeOpsForStorage(pool.id, pool.path)"
                :key="op.id"
                class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-normal mr-1"
                :class="op.action === 'delete' || op.kind === 'storage_cleanup' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
              >
                <PuqLoader variant="spinner" size="xs" />
                <span>
                  {{ op.project_name || (op.target && op.target.includes('/') ? op.target.split('/').pop() : op.target) || op.title }} · {{ dockerTaskStore.formatCMOpLabel(op) }}
                </span>
              </div>
            </td>
            <td class="px-3 py-2 font-mono whitespace-nowrap">
              <div class="flex items-center gap-1.5">
                <span>{{ typeLabel(pool) }}</span>
                <span
                  v-if="pool.type === 'nfs' && (!pool.nfs_version || pool.nfs_version === 'auto')"
                  class="rounded px-1 py-0.5 text-[10px]"
                  style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
                >
                  auto
                </span>
              </div>
            </td>
            <td class="px-3 py-2">
              <div class="flex flex-wrap gap-1">
                <span
                  v-for="ct in pool.content_types"
                  :key="ct"
                  class="rounded px-1.5 py-0.5 text-[10px] font-mono"
                  style="background-color: var(--puq-bg-muted);"
                >
                  {{ ct }}
                </span>
              </div>
            </td>
            <td class="px-3 py-2 font-mono text-[11px] truncate max-w-52" :title="targetLabel(pool)">
              {{ targetLabel(pool) }}
            </td>
            <td class="px-3 py-2 min-w-[190px]">
              <PuqOccupancyBar
                v-if="pool.total_bytes > 0"
                :used-bytes="pool.used_bytes"
                :total-bytes="pool.total_bytes"
                :free-bytes="pool.free_bytes"
              />
              <span v-else class="text-[11px]" style="color: var(--puq-text-muted);">—</span>
            </td>
            <td class="px-3 py-2 whitespace-nowrap">
              <span
                class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                :class="
                  pool.status === 'healthy'
                    ? 'bg-emerald-500/20 text-emerald-400'
                    : pool.status === 'crashed' || pool.status === 'missing'
                      ? 'bg-rose-500/20 text-rose-400'
                      : pool.status === 'read_only'
                        ? 'bg-amber-500/20 text-amber-400'
                        : pool.online
                          ? 'bg-emerald-500/20 text-emerald-400'
                          : 'bg-rose-500/20 text-rose-400'
                "
                :title="pool.status_reason || pool.error"
              >
                {{ pool.status || (pool.online ? 'healthy' : 'offline') }}
              </span>
            </td>
            <td class="px-3 py-2 text-right space-x-1 whitespace-nowrap">
              <button
                type="button"
                class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer disabled:opacity-40"
                style="border-color: var(--puq-border);"
                :disabled="!pool.online || pool.type === 'pbs'"
                title="Inspect pool contents and orphans"
                @click="emit('inspect', pool)"
              >
                <Eye class="h-3 w-3" />
                <span>Inspect</span>
              </button>
              <button
                v-if="!pool.is_default && pool.type !== 'pbs'"
                type="button"
                class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                style="border-color: var(--puq-border);"
                title="Set as default pool"
                @click="emit('setDefault', pool)"
              >
                <Star class="h-3 w-3" />
                <span>Default</span>
              </button>
              <button
                type="button"
                class="rounded border px-2 py-0.5 text-[11px] cursor-pointer"
                style="border-color: var(--puq-border);"
                @click="emit('edit', pool)"
              >
                Edit
              </button>
              <button
                v-if="!pool.is_default || pool.status === 'crashed' || pool.status === 'missing' || pool.status === 'read_only'"
                type="button"
                class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed"
                :disabled="Boolean(dockerTaskStore.getStorageActiveOp(pool.id))"
                @click="emit('remove', pool)"
              >
                {{ pool.status === 'crashed' || pool.status === 'missing' || pool.status === 'read_only' ? 'Force Remove' : 'Remove' }}
              </button>
            </td>
          </tr>
          <tr v-if="sortedStorages.length === 0">
            <td colspan="8" class="px-4 py-8 text-center text-xs" style="color: var(--puq-text-muted);">
              No Container Manager storage pools configured.
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>
