<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { Database, Edit3, Plus, RefreshCw, Search, Trash2, CheckCircle2, XCircle } from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import PuqOccupancyBar from './ui/PuqOccupancyBar.vue'

interface RemoteStorageItem {
  id: string
  name: string
  type: 'nfs' | 'pbs' | 'smb' | 'sftp' | 's3'
  enabled: boolean
  scopes?: string[]
  vmm_content_types?: string[]
  cm_content_types?: string[]
  file_access?: 'admin_rw' | 'admin_ro' | 'all_rw' | 'all_ro' | string
  server: string
  export?: string
  nfs_version?: string
  datastore?: string
  namespace?: string
  auth_id?: string
  fingerprint?: string
  share?: string
  domain?: string
  port?: number
  username?: string
  bucket?: string
  prefix?: string
  region?: string
  endpoint?: string
  use_ssl?: boolean
  mount_path?: string
  has_secret?: boolean
  online: boolean
  mounted: boolean
  total_bytes: number
  used_bytes: number
  free_bytes: number
  error?: string
  last_checked_at?: string
}

const items = ref<RemoteStorageItem[]>([])
const loading = ref(false)
const err = ref('')
const modalErr = ref('')
const notice = ref('')
const testing = ref(false)
const saving = ref(false)
const scanningNFS = ref(false)
const nfsExports = ref<string[]>([])
const testResult = ref<{ ok: boolean; msg: string } | null>(null)
const showModal = ref(false)
const modalMode = ref<'add' | 'edit'>('add')
const editingId = ref('')
const editingHasSecret = ref(false)
const busyId = ref('')
const installingPbs = ref(false)

const form = ref({
  name: '',
  type: 'nfs' as 'nfs' | 'pbs' | 'smb' | 'sftp' | 's3',
  enabled: true,
  scopes: ['files'] as string[],
  vmm_content_types: ['images', 'iso', 'backup'] as string[],
  cm_content_types: ['projects', 'volumes', 'backup'] as string[],
  file_access: 'admin_rw' as 'admin_rw' | 'admin_ro' | 'all_rw' | 'all_ro',
  server: '',
  export: '/export/backups',
  nfs_version: 'auto',
  datastore: '',
  namespace: '',
  auth_id: '',
  secret: '',
  fingerprint: '',
  share: '',
  domain: '',
  port: 0,
  username: '',
  bucket: '',
  prefix: '',
  region: 'us-east-1',
  endpoint: '',
  use_ssl: true,
})

watch(
  () => form.value.type,
  (t) => {
    if (modalMode.value !== 'add') return
    if (t === 'pbs') {
      form.value.scopes = form.value.scopes.filter((s) => s !== 'files')
      if (form.value.scopes.length === 0) form.value.scopes = ['vmm']
      form.value.vmm_content_types = ['backup']
      form.value.cm_content_types = ['backup']
    } else if (t === 's3' || t === 'sftp') {
      form.value.scopes = ['backup']
    } else {
      if (form.value.scopes.length === 0) form.value.scopes = ['files']
      if (form.value.vmm_content_types.length === 0) form.value.vmm_content_types = ['images', 'iso', 'backup']
      if (form.value.cm_content_types.length === 0) form.value.cm_content_types = ['projects', 'volumes', 'backup']
    }
  },
)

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

function scopeLabel(scope: string): string {
  switch (scope) {
    case 'files':
      return 'File Manager'
    case 'vmm':
      return 'VM Manager'
    case 'containers':
      return 'Container Manager'
    case 'backup':
      return 'Backups'
    default:
      return scope
  }
}

function fileAccessLabel(access?: string): string {
  switch (access) {
    case 'admin_ro':
      return 'Admins (RO)'
    case 'all_rw':
      return 'All Users (RW)'
    case 'all_ro':
      return 'All Users (RO)'
    default:
      return 'Admins (RW)'
  }
}

function toggleScope(scope: string) {
  const idx = form.value.scopes.indexOf(scope)
  if (idx >= 0) form.value.scopes.splice(idx, 1)
  else form.value.scopes.push(scope)
}

function toggleVMMContent(kind: string) {
  const idx = form.value.vmm_content_types.indexOf(kind)
  if (idx >= 0) form.value.vmm_content_types.splice(idx, 1)
  else form.value.vmm_content_types.push(kind)
}

function toggleCMContent(kind: string) {
  const idx = form.value.cm_content_types.indexOf(kind)
  if (idx >= 0) form.value.cm_content_types.splice(idx, 1)
  else form.value.cm_content_types.push(kind)
}

function openAddModal() {
  modalMode.value = 'add'
  editingId.value = ''
  editingHasSecret.value = false
  testResult.value = null
  modalErr.value = ''
  nfsExports.value = []
  form.value = {
    name: '',
    type: 'nfs',
    enabled: true,
    scopes: ['files'],
    vmm_content_types: ['images', 'iso', 'backup'],
    cm_content_types: ['projects', 'volumes', 'backup'],
    file_access: 'admin_rw',
    server: '',
    export: '/export/backups',
    nfs_version: 'auto',
    datastore: '',
    namespace: '',
    auth_id: '',
    secret: '',
    fingerprint: '',
    share: '',
    domain: '',
    port: 0,
    username: '',
    bucket: '',
    prefix: '',
    region: 'us-east-1',
    endpoint: '',
    use_ssl: true,
  }
  showModal.value = true
}

function openEditModal(item: RemoteStorageItem) {
  modalMode.value = 'edit'
  editingId.value = item.id
  editingHasSecret.value = Boolean(item.has_secret)
  testResult.value = null
  modalErr.value = ''
  nfsExports.value = []
  form.value = {
    name: item.name,
    type: item.type,
    enabled: item.enabled !== false,
    scopes: item.scopes?.length ? [...item.scopes] : [item.type === 'pbs' ? 'vmm' : 'files'],
    vmm_content_types:
      item.type === 'pbs'
        ? ['backup']
        : item.vmm_content_types?.length
          ? [...item.vmm_content_types]
          : ['images', 'iso', 'backup'],
    cm_content_types:
      item.type === 'pbs'
        ? ['backup']
        : item.cm_content_types?.length
          ? [...item.cm_content_types]
          : ['projects', 'volumes', 'backup'],
    file_access: (item.file_access as any) || 'admin_rw',
    server: item.server || '',
    export: item.export || '/export/backups',
    nfs_version: item.nfs_version || 'auto',
    datastore: item.datastore || '',
    namespace: item.namespace || '',
    auth_id: item.auth_id || '',
    secret: '',
    fingerprint: item.fingerprint || '',
    share: item.share || '',
    domain: item.domain || '',
    port: item.port || 0,
    username: item.username || '',
    bucket: item.bucket || '',
    prefix: item.prefix || '',
    region: item.region || 'us-east-1',
    endpoint: item.endpoint || '',
    use_ssl: item.use_ssl !== false,
  }
  showModal.value = true
}

async function loadItems() {
  loading.value = true
  err.value = ''
  try {
    const res = await fetch('/api/v1/system/remote-storage', { cache: 'no-store' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to load remote storage')
    items.value = Array.isArray(data.items) ? data.items : []
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load remote storage'
  } finally {
    loading.value = false
  }
}

async function scanNFSExports() {
  if (!form.value.server.trim()) return
  scanningNFS.value = true
  modalErr.value = ''
  try {
    const res = await fetch('/api/v1/system/remote-storage/nfs-scan', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ server: form.value.server.trim() }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to scan NFS exports')
    nfsExports.value = Array.isArray(data.exports) ? data.exports : []
    if (nfsExports.value.length > 0 && (!form.value.export || form.value.export === '/export/backups')) {
      form.value.export = nfsExports.value[0]
    }
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to scan NFS exports'
  } finally {
    scanningNFS.value = false
  }
}

async function testConnection() {
  testing.value = true
  testResult.value = null
  try {
    const payload = {
      ...form.value,
      server: form.value.type === 's3' && !form.value.server.trim() ? form.value.endpoint.trim() : form.value.server.trim(),
      id: modalMode.value === 'edit' ? editingId.value : undefined,
    }
    const res = await fetch('/api/v1/system/remote-storage/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok || data.online === false) {
      testResult.value = { ok: false, msg: data.error || 'Connection failed' }
    } else {
      testResult.value = {
        ok: true,
        msg: data.total_bytes > 0 ? `Connected (${fmtBytes(data.free_bytes)} free)` : 'Connected successfully',
      }
    }
  } catch (e) {
    testResult.value = { ok: false, msg: e instanceof Error ? e.message : 'Connection failed' }
  } finally {
    testing.value = false
  }
}

async function saveRemoteStorage() {
  if (saving.value || form.value.scopes.length === 0) return
  saving.value = true
  modalErr.value = ''
  err.value = ''
  notice.value = ''
  const payload = {
    ...form.value,
    server: form.value.type === 's3' && !form.value.server.trim() ? form.value.endpoint.trim() : form.value.server.trim(),
  }
  try {
    const isEdit = modalMode.value === 'edit'
    const url = isEdit
      ? `/api/v1/system/remote-storage/${encodeURIComponent(editingId.value)}`
      : '/api/v1/system/remote-storage?async=1'
    const res = await fetch(url, {
      method: isEdit ? 'PUT' : 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to save remote storage')
    showModal.value = false
    notice.value = res.status === 202
      ? `Adding remote storage "${payload.name}" in Task Queue.`
      : isEdit
        ? `Updated remote storage "${payload.name}".`
        : `Added remote storage "${payload.name}".`
    await loadItems()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to save remote storage'
  } finally {
    saving.value = false
  }
}

async function toggleMount(item: RemoteStorageItem) {
  busyId.value = item.id
  err.value = ''
  try {
    const act = item.mounted ? 'unmount' : 'mount'
    const res = await fetch(`/api/v1/system/remote-storage/${encodeURIComponent(item.id)}/${act}?async=1`, {
      method: 'POST',
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `Failed to ${act}`)
    await loadItems()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Mount operation failed'
  } finally {
    busyId.value = ''
  }
}

async function installPbsClient() {
  installingPbs.value = true
  err.value = ''
  notice.value = ''
  try {
    const res = await fetch('/api/v1/system/remote-storage/pbs-client/install', { method: 'POST', credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to install proxmox-backup-client')
    notice.value = `Installed proxmox-backup-client${data.version ? ` (${data.version})` : ''}.`
    await loadItems()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to install proxmox-backup-client'
  } finally {
    installingPbs.value = false
  }
}

async function deleteItem(item: RemoteStorageItem) {
  busyId.value = item.id
  err.value = ''
  try {
    const res = await fetch(`/api/v1/system/remote-storage/${encodeURIComponent(item.id)}`, {
      method: 'DELETE',
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to remove remote storage')
    items.value = items.value.filter((x) => x.id !== item.id)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to remove remote storage'
  } finally {
    busyId.value = ''
  }
}

onMounted(loadItems)
</script>

<template>
  <div class="p-5 space-y-4 text-xs">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold flex items-center gap-2">
          <Database class="h-4 w-4 text-sky-400" />
          <span>Remote Storage</span>
        </h2>
        <p class="mt-0.5" style="color: var(--puq-text-muted);">
          Centralized NFS shares and external Proxmox Backup Server (PBS) targets shared across File Manager, VM Manager, Container Manager, and Backups.
        </p>
      </div>
      <div class="flex items-center gap-2">
        <button
          type="button"
          :disabled="loading"
          class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 font-medium cursor-pointer disabled:opacity-50"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          @click="loadItems"
        >
          <PuqLoader v-if="loading" variant="spinner" size="xs" />
          <RefreshCw v-else class="h-3.5 w-3.5" />
          <span>Refresh</span>
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-semibold cursor-pointer"
          @click="openAddModal"
        >
          <Plus class="h-3.5 w-3.5" />
          <span>Add Remote Storage</span>
        </button>
      </div>
    </div>

    <div v-if="err" class="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-rose-300">{{ err }}</div>
    <div v-if="notice" class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-emerald-300">{{ notice }}</div>

    <div v-if="items.length === 0 && !loading" class="rounded-xl border p-6 text-center" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
      No remote storage targets configured yet. Click "Add Remote Storage" to connect an NFS share or external PBS server.
    </div>

    <div v-else class="grid grid-cols-1 lg:grid-cols-2 gap-3">
      <div
        v-for="item in items"
        :key="item.id"
        class="rounded-xl border p-4 space-y-2.5"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
      >
        <div class="flex items-start justify-between gap-2">
          <div class="min-w-0">
            <div class="font-semibold text-sm flex items-center gap-2">
              <span class="truncate">{{ item.name }}</span>
              <span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-sky-300">{{ item.type }}</span>
            </div>
            <div class="font-mono text-[11px] mt-0.5 truncate" style="color: var(--puq-text-muted);">
              <template v-if="item.type === 'nfs'">{{ item.server }}:{{ item.export }}</template>
              <template v-else-if="item.type === 'smb'">//{{ item.server }}/{{ item.share || item.export }}</template>
              <template v-else-if="item.type === 'sftp'">sftp://{{ item.username || 'user' }}@{{ item.server }}:{{ item.port || 22 }}</template>
              <template v-else-if="item.type === 's3'">{{ item.endpoint || item.server }}/{{ item.bucket }}</template>
              <template v-else>{{ item.auth_id }}@{{ item.server }}:{{ item.datastore }}<span v-if="item.namespace"> ({{ item.namespace }})</span></template>
            </div>
          </div>
          <span
            class="inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
            :class="item.online ? 'bg-emerald-500/15 text-emerald-300' : 'bg-rose-500/15 text-rose-300'"
          >
            <CheckCircle2 v-if="item.online" class="h-3 w-3" />
            <XCircle v-else class="h-3 w-3" />
            <span>{{ item.online ? 'Online' : 'Offline' }}</span>
          </span>
        </div>

        <div class="flex flex-wrap items-center gap-1.5 text-[10px]">
          <span
            v-for="sc in (item.scopes?.length ? item.scopes : [item.type === 'pbs' ? 'vmm' : 'files'])"
            :key="sc"
            class="rounded border px-1.5 py-0.5 font-medium"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          >
            {{ scopeLabel(sc) }}
            <template v-if="sc === 'files'"> ({{ fileAccessLabel(item.file_access) }})</template>
            <template v-else-if="sc === 'vmm' && item.vmm_content_types?.length"> ({{ item.vmm_content_types.join(', ') }})</template>
            <template v-else-if="sc === 'containers' && item.cm_content_types?.length"> ({{ item.cm_content_types.join(', ') }})</template>
          </span>
        </div>

        <PuqOccupancyBar
          v-if="item.total_bytes > 0"
          :used-bytes="item.used_bytes"
          :total-bytes="item.total_bytes"
          :free-bytes="item.free_bytes"
          compact
        />
        <div v-if="item.error" class="text-[11px] text-amber-300 truncate">{{ item.error }}</div>

        <div class="flex items-center justify-end gap-2 pt-1">
          <button
            v-if="item.type === 'pbs' && !item.online && (item.error || '').toLowerCase().includes('proxmox-backup-client')"
            type="button"
            :disabled="installingPbs || busyId === item.id"
            class="inline-flex items-center gap-1 rounded bg-[#0077e6] px-2.5 py-1 text-[11px] text-white font-medium cursor-pointer disabled:opacity-50"
            @click="installPbsClient"
          >
            <PuqLoader v-if="installingPbs" variant="spinner" size="xs" />
            <span>{{ installingPbs ? 'Installing...' : 'Install PBS Client' }}</span>
          </button>
          <button
            type="button"
            :disabled="busyId === item.id"
            class="inline-flex items-center gap-1 rounded border px-2.5 py-1 text-[11px] cursor-pointer disabled:opacity-50"
            style="border-color: var(--puq-border);"
            @click="openEditModal(item)"
          >
            <Edit3 class="h-3 w-3" />
            <span>Edit</span>
          </button>
          <button
            v-if="item.type === 'nfs' || item.type === 'smb'"
            type="button"
            :disabled="busyId === item.id"
            class="rounded border px-2.5 py-1 text-[11px] cursor-pointer disabled:opacity-50"
            style="border-color: var(--puq-border);"
            @click="toggleMount(item)"
          >
            {{ item.mounted ? 'Unmount' : 'Mount' }}
          </button>
          <button
            type="button"
            :disabled="busyId === item.id"
            class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 cursor-pointer disabled:opacity-50"
            @click="deleteItem(item)"
          >
            <Trash2 class="h-3 w-3" />
            <span>Remove</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Modal: Add / Edit Remote Storage -->
    <div v-if="showModal" class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!saving && (showModal = false)">
      <div class="w-full max-w-lg max-h-[90vh] overflow-y-auto rounded-xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="font-semibold text-sm">
          {{ modalMode === 'edit' ? 'Edit Remote Storage' : 'Add Remote Storage' }}
        </div>

        <label class="block">Name:
          <input v-model="form.name" type="text" placeholder="Backup NAS / External PBS" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
        </label>

        <div class="grid grid-cols-2 gap-2">
          <label class="block">Provider Type:
            <select v-model="form.type" :disabled="modalMode === 'edit'" class="mt-1 w-full rounded border px-2.5 py-1.5 disabled:opacity-60" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);">
              <option value="nfs">NFS Share</option>
              <option value="pbs">Proxmox Backup Server (PBS)</option>
              <option value="smb">SMB / CIFS Share</option>
              <option value="sftp">SFTP / SSH Server</option>
              <option value="s3">S3 / Object Storage</option>
            </select>
          </label>
          <label class="block">Server Host / IP:
            <input v-model="form.server" type="text" placeholder="192.168.1.50" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
          </label>
        </div>

        <template v-if="form.type === 'nfs'">
          <div>
            <div class="flex items-center justify-between">
              <span>Export Path:</span>
              <button
                type="button"
                :disabled="scanningNFS || !form.server.trim()"
                class="inline-flex items-center gap-1 text-[11px] text-sky-400 hover:underline cursor-pointer disabled:opacity-50"
                @click="scanNFSExports"
              >
                <PuqLoader v-if="scanningNFS" variant="spinner" size="xs" />
                <Search v-else class="h-3 w-3" />
                <span>Scan Exports</span>
              </button>
            </div>
            <input v-model="form.export" type="text" placeholder="/export/backups" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            <div v-if="nfsExports.length > 0" class="mt-1.5 flex flex-wrap gap-1">
              <button
                v-for="exp in nfsExports"
                :key="exp"
                type="button"
                class="rounded border px-2 py-0.5 font-mono text-[10px] cursor-pointer"
                :class="form.export === exp ? 'border-sky-500 bg-sky-500/20 text-sky-300' : ''"
                style="border-color: var(--puq-border);"
                @click="form.export = exp"
              >
                {{ exp }}
              </button>
            </div>
          </div>
          <label class="block">NFS Version:
            <select v-model="form.nfs_version" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);">
              <option value="auto">Auto (NFSv4.2 -> v4.1 -> v4.0 -> v3)</option>
              <option value="4.2">NFSv4.2</option>
              <option value="4.1">NFSv4.1</option>
              <option value="4.0">NFSv4.0</option>
              <option value="3">NFSv3</option>
            </select>
          </label>
        </template>

        <template v-else-if="form.type === 'smb'">
          <div class="grid grid-cols-2 gap-2">
            <label class="block">Share Name:
              <input v-model="form.share" type="text" placeholder="backups" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Domain (optional):
              <input v-model="form.domain" type="text" placeholder="WORKGROUP" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
          </div>
          <div class="grid grid-cols-2 gap-2">
            <label class="block">Username:
              <input v-model="form.username" type="text" placeholder="nasuser" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Password:
              <input v-model="form.secret" type="password" :placeholder="editingHasSecret ? '(stored in vault)' : 'Enter password'" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
          </div>
        </template>

        <template v-else-if="form.type === 'sftp'">
          <div class="grid grid-cols-3 gap-2">
            <label class="block">Username:
              <input v-model="form.username" type="text" placeholder="backup" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Port:
              <input v-model.number="form.port" type="number" placeholder="22" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Password / Key:
              <input v-model="form.secret" type="password" :placeholder="editingHasSecret ? '(stored)' : 'Optional'" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
          </div>
        </template>

        <template v-else-if="form.type === 's3'">
          <div class="grid grid-cols-2 gap-2">
            <label class="block">Endpoint URL:
              <input v-model="form.endpoint" type="text" placeholder="https://s3.example.com" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Bucket:
              <input v-model="form.bucket" type="text" placeholder="puq-backups" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
          </div>
          <div class="grid grid-cols-3 gap-2">
            <label class="block">Region:
              <input v-model="form.region" type="text" placeholder="us-east-1" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Access Key ID:
              <input v-model="form.auth_id" type="text" placeholder="AKIA..." class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Secret Key:
              <input v-model="form.secret" type="password" :placeholder="editingHasSecret ? '(stored)' : 'Secret'" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
          </div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="form.use_ssl" type="checkbox" />
            <span>Verify TLS / Use HTTPS</span>
          </label>
        </template>

        <template v-else>
          <div class="grid grid-cols-2 gap-2">
            <label class="block">PBS Datastore:
              <input v-model="form.datastore" type="text" placeholder="backups" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Namespace (optional):
              <input v-model="form.namespace" type="text" placeholder="puq-nas" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
          </div>
          <div class="grid grid-cols-2 gap-2">
            <label class="block">Auth ID / API Token:
              <input v-model="form.auth_id" type="text" placeholder="backup@pbs!token" class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </label>
            <label class="block">Password / Token Secret:
              <input
                v-model="form.secret"
                type="password"
                :placeholder="modalMode === 'edit' && editingHasSecret ? 'Leave blank to keep existing' : ''"
                class="mt-1 w-full rounded border px-2.5 py-1.5"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input);"
              />
            </label>
          </div>
          <label class="block">TLS Fingerprint (optional):
            <input v-model="form.fingerprint" type="text" placeholder="aa:bb:cc:..." class="mt-1 w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
          </label>
        </template>

        <!-- Target Consumers / Usage & Integration -->
        <div class="rounded-lg border p-3 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
          <div class="font-semibold text-[11px]">Usage &amp; Integration (Target Consumers)</div>

          <template v-if="form.type === 'nfs' || form.type === 'smb'">
            <label class="flex items-center gap-2 cursor-pointer">
              <input type="checkbox" :checked="form.scopes.includes('files')" @change="toggleScope('files')" />
              <span>File Manager (Mount in system &amp; show in File Manager)</span>
            </label>
            <div v-if="form.scopes.includes('files')" class="pl-5">
              <label class="block text-[11px]" style="color: var(--puq-text-muted);">File Manager Access:
                <select v-model="form.file_access" class="mt-1 w-full rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);">
                  <option value="admin_rw">Administrators only (Read / Write)</option>
                  <option value="all_rw">All NAS users (Read / Write)</option>
                  <option value="all_ro">All NAS users (Read-Only)</option>
                  <option value="admin_ro">Administrators only (Read-Only)</option>
                </select>
              </label>
            </div>
          </template>
          <div v-else class="text-[11px]" style="color: var(--puq-text-muted);">
            {{ form.type === 'pbs' ? 'PBS provides deduplicated chunked backup repositories and cannot be mounted as a POSIX folder in File Manager.' : 'Object/SFTP backup targets are exposed for system and backup jobs.' }}
          </div>

          <template v-if="form.type === 'nfs' || form.type === 'pbs'">
            <label class="flex items-center gap-2 cursor-pointer">
              <input type="checkbox" :checked="form.scopes.includes('vmm')" @change="toggleScope('vmm')" />
              <span>Virtual Machine Manager ({{ form.type === 'pbs' ? 'VM Backups & Restore' : 'VM Storage Pool' }})</span>
            </label>
            <div v-if="form.type === 'nfs' && form.scopes.includes('vmm')" class="pl-5 flex flex-wrap gap-3 text-[11px]">
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" :checked="form.vmm_content_types.includes('images')" @change="toggleVMMContent('images')" />
                <span>Disk Images (images)</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" :checked="form.vmm_content_types.includes('iso')" @change="toggleVMMContent('iso')" />
                <span>ISO Images (iso)</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" :checked="form.vmm_content_types.includes('backup')" @change="toggleVMMContent('backup')" />
                <span>VM Backups (backup)</span>
              </label>
            </div>

            <label class="flex items-center gap-2 cursor-pointer">
              <input type="checkbox" :checked="form.scopes.includes('containers')" @change="toggleScope('containers')" />
              <span>Container Manager ({{ form.type === 'pbs' ? 'Project Backups & Restore' : 'Container Storage Pool' }})</span>
            </label>
            <div v-if="form.type === 'nfs' && form.scopes.includes('containers')" class="pl-5 flex flex-wrap gap-3 text-[11px]">
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" :checked="form.cm_content_types.includes('projects')" @change="toggleCMContent('projects')" />
                <span>Projects &amp; Data (projects)</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" :checked="form.cm_content_types.includes('volumes')" @change="toggleCMContent('volumes')" />
                <span>Quota Volumes (volumes)</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" :checked="form.cm_content_types.includes('backup')" @change="toggleCMContent('backup')" />
                <span>Project Backups (backup)</span>
              </label>
            </div>
          </template>

          <label class="flex items-center gap-2 cursor-pointer">
            <input type="checkbox" :checked="form.scopes.includes('backup')" @change="toggleScope('backup')" />
            <span>System &amp; App Backups</span>
          </label>
        </div>

        <div v-if="modalErr" class="rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-[11px] text-rose-300">
          {{ modalErr }}
        </div>

        <div v-if="testResult" class="rounded border px-2.5 py-1.5 text-[11px]" :class="testResult.ok ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300' : 'border-rose-500/40 bg-rose-500/10 text-rose-300'">
          {{ testResult.msg }}
        </div>

        <div class="flex items-center justify-between pt-2">
          <button type="button" :disabled="testing || saving" class="inline-flex items-center gap-1 rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-50" style="border-color: var(--puq-border);" @click="testConnection">
            <PuqLoader v-if="testing" variant="spinner" size="xs" />
            <span>Test Connection</span>
          </button>
          <div class="flex gap-2">
            <button type="button" :disabled="saving" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-50" style="border-color: var(--puq-border);" @click="showModal = false">Cancel</button>
            <button
              type="button"
              :disabled="saving || !form.name.trim() || (form.type === 's3' ? !(form.endpoint.trim() || form.server.trim()) : !form.server.trim()) || form.scopes.length === 0"
              class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer disabled:opacity-50"
              @click="saveRemoteStorage"
            >
              <PuqLoader v-if="saving" variant="spinner" size="xs" />
              <span>Save</span>
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
