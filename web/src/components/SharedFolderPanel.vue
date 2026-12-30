<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  ChevronDown,
  ChevronRight,
  Download,
  FolderOpen,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  X,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  IdentityGroup,
  IdentityUserView,
  NFSRule,
  SharedFolderView,
  StorageOverview,
} from '../desktop/types'

const folders = ref<SharedFolderView[]>([])
const storageOv = ref<StorageOverview | null>(null)
const users = ref<IdentityUserView[]>([])
const groups = ref<IdentityGroup[]>([])

const loading = ref(true)
const initialized = ref(false)
const actionBusy = ref(false)
const err = ref<string | null>(null)
const modalErr = ref<string | null>(null)
const notice = ref<string | null>(null)
watch(notice, (v) => {
  if (v) {
    pushSuccess(v, 'Shared Folders')
    notice.value = null
  }
})

const filterText = ref('')
const selectedId = ref<string | null>(null)
const expandedId = ref<string | null>(null)
const showCreateMenu = ref(false)
const showActionMenu = ref(false)

// Creation Wizard (4 steps per TASK-006).
const createWizard = ref<{
  step: 1 | 2 | 3 | 4
  name: string
  description: string
  volume_id: string
  hide_in_network_places: boolean
  hide_unreadable: boolean
  recycle_bin_enabled: boolean
  recycle_bin_admin_only: boolean
  checksum_enabled: boolean
  compression: 'zstd' | 'lzo' | 'none'
  enable_quota: boolean
  quota_value: number
  quota_unit: 'MB' | 'GB' | 'TB'
  permScope: 'users' | 'groups'
  permSearch: string
  userPerms: Record<string, string>
  groupPerms: Record<string, string>
  saving: boolean
} | null>(null)

// Edit Modal.
const editModal = ref<{
  folder: SharedFolderView
  tab: 'general' | 'permissions' | 'advanced' | 'nfs'
  description: string
  hide_in_network_places: boolean
  hide_unreadable: boolean
  recycle_bin_enabled: boolean
  recycle_bin_admin_only: boolean
  checksum_enabled: boolean
  compression: 'zstd' | 'lzo' | 'none'
  enable_quota: boolean
  quota_value: number
  quota_unit: 'MB' | 'GB' | 'TB'
  permScope: 'users' | 'groups'
  permSearch: string
  userPerms: Record<string, string>
  groupPerms: Record<string, string>
  nfsRules: NFSRule[]
  selectedNfsIdx: number | null
  saving: boolean
} | null>(null)

const nfsRuleModal = ref<{
  editIdx: number | null
  host: string
  privilege: 'rw' | 'ro'
  squash: 'no_mapping' | 'root_to_admin' | 'root_to_guest' | 'all_to_admin' | 'all_to_guest'
  security: 'sys'
  async: boolean
  non_privileged_port: boolean
  cross_mount: boolean
  error: string | null
} | null>(null)

// Delete Modal.
const deleteModal = ref<{
  folder: SharedFolderView
  confirmed: boolean
  deleting: boolean
} | null>(null)

const selectedFolder = computed(() => folders.value.find((f) => f.id === selectedId.value) || null)

const filteredFolders = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  if (!q) return folders.value
  return folders.value.filter(
    (f) =>
      f.name.toLowerCase().includes(q) ||
      (f.description || '').toLowerCase().includes(q) ||
      f.volume_name.toLowerCase().includes(q),
  )
})

const healthyMountedVolumes = computed(() =>
  (storageOv.value?.volumes || []).filter(
    (v) => v.mounted && v.pool_health_status !== 'crashed',
  ),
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

function formatPermLabel(p: string): string {
  if (p === 'read_write') return 'Read/Write'
  if (p === 'read_only') return 'Read Only'
  return 'No Access'
}

function formatCompressionLabel(comp?: string): string {
  if (comp === 'zstd') return 'Enabled — Zstandard (zstd)'
  if (comp === 'lzo') return 'Enabled — Fast LZO (lzo)'
  return 'Disabled (none)'
}

function normalizeCompressionMode(comp?: string): 'zstd' | 'lzo' | 'none' {
  if (comp === 'zstd' || comp === 'lzo') return comp
  return 'none'
}

function quotaPercent(used: number, total?: number): number {
  if (!total || total <= 0 || used <= 0) return 0
  return Math.min(100, (used / total) * 100)
}

function quotaBarColor(pct: number): string {
  if (pct >= 90) return 'bg-rose-500'
  if (pct >= 75) return 'bg-amber-500'
  return 'bg-sky-500'
}

function shareQuotaTooltip(sf: SharedFolderView): string {
  if (!sf.quota_bytes || sf.quota_bytes <= 0) {
    return `Used: ${fmtBytes(sf.size_bytes)} (Unlimited quota)`
  }
  const rem = Math.max(0, sf.quota_bytes - sf.size_bytes)
  const pct = quotaPercent(sf.size_bytes, sf.quota_bytes).toFixed(1)
  return `Used: ${fmtBytes(sf.size_bytes)} · Free: ${fmtBytes(rem)} · Quota: ${fmtBytes(sf.quota_bytes)} (${pct}%)`
}

function permClass(p: string): string {
  if (p === 'read_write') return 'text-emerald-300'
  if (p === 'read_only') return 'text-amber-300'
  return 'text-rose-300'
}

function resolveGroupOnlyPerm(user: IdentityUserView, folderId: string, groupPermsMap: Record<string, string>): string {
  const candidates: string[] = []
  for (const gn of user.groups || []) {
    const p = groupPermsMap[gn] ?? groups.value.find((g) => g.name === gn)?.folder_perms?.[folderId]
    if (p) candidates.push(p)
  }
  if (candidates.includes('no_access')) return 'no_access'
  if (candidates.includes('read_write')) return 'read_write'
  if (candidates.includes('read_only')) return 'read_only'
  return ''
}

function resolvePreviewPerm(
  user: IdentityUserView,
  folderId: string,
  userPermsMap: Record<string, string>,
  groupPermsMap: Record<string, string>,
): string {
  const cands: string[] = []
  const up = userPermsMap[user.username]
  if (up) cands.push(up)
  const gp = resolveGroupOnlyPerm(user, folderId, groupPermsMap)
  if (gp) cands.push(gp)
  if (cands.length === 0) return 'no_access'
  if (cands.includes('no_access')) return 'no_access'
  if (cands.includes('read_write')) return 'read_write'
  if (cands.includes('read_only')) return 'read_only'
  return 'no_access'
}

async function loadAll() {
  loading.value = true
  err.value = null
  try {
    const [sfRes, stRes, uRes, gRes] = await Promise.all([
      fetch('/api/v1/storage/shared-folders', { cache: 'no-store' }),
      fetch('/api/v1/storage/overview', { cache: 'no-store' }),
      fetch('/api/v1/users', { cache: 'no-store' }),
      fetch('/api/v1/groups', { cache: 'no-store' }),
    ])
    if (sfRes.ok) {
      const payload = (await sfRes.json()) as { folders?: SharedFolderView[] }
      folders.value = payload.folders || []
    } else {
      const p = (await sfRes.json()) as { error?: string }
      throw new Error(p.error || `Shared Folders HTTP ${sfRes.status}`)
    }
    if (stRes.ok) storageOv.value = (await stRes.json()) as StorageOverview
    if (uRes.ok) {
      const up = (await uRes.json()) as { users?: IdentityUserView[] }
      users.value = up.users || []
    }
    if (gRes.ok) {
      const gp = (await gRes.json()) as { groups?: IdentityGroup[] }
      groups.value = gp.groups || []
    }
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load shared folders'
  } finally {
    loading.value = false
    initialized.value = true
  }
}

function openCreateWizard() {
  showCreateMenu.value = false
  err.value = null
  modalErr.value = null
  notice.value = null
  const firstVol = healthyMountedVolumes.value[0]?.id || ''
  createWizard.value = {
    step: 1,
    name: '',
    description: '',
    volume_id: firstVol,
    hide_in_network_places: false,
    hide_unreadable: false,
    recycle_bin_enabled: true,
    recycle_bin_admin_only: false,
    checksum_enabled: true,
    compression: 'zstd',
    enable_quota: false,
    quota_value: 100,
    quota_unit: 'GB',
    permScope: 'users',
    permSearch: '',
    userPerms: { admin: 'read_write' },
    groupPerms: { administrators: 'read_write' },
    saving: false,
  }
}

function togglePermEntry(map: Record<string, string>, key: string, perm: string) {
  if (map[key] === perm) {
    delete map[key]
  } else {
    map[key] = perm
  }
}

async function applyPermissionChanges(
  folderId: string,
  userPerms: Record<string, string>,
  groupPerms: Record<string, string>,
) {
  const permRes = await fetch(`/api/v1/users/folder-permissions/${encodeURIComponent(folderId)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ user_perms: userPerms, group_perms: groupPerms }),
  })
  if (!permRes.ok) {
    const pPayload = (await permRes.json().catch(() => ({}))) as { error?: string }
    throw new Error(pPayload.error || `Failed to save permissions (HTTP ${permRes.status})`)
  }
  await fetch(`/api/v1/storage/shared-folders/${encodeURIComponent(folderId)}/apply-acls`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ user_perms: userPerms, group_perms: groupPerms }),
  })
}

async function submitCreateWizard() {
  const wiz = createWizard.value
  if (!wiz) return
  wiz.saving = true
  modalErr.value = null
  try {
    const res = await fetch('/api/v1/storage/shared-folders', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: wiz.name.trim(),
        description: wiz.description.trim(),
        volume_id: wiz.volume_id,
        hide_in_network_places: wiz.hide_in_network_places,
        hide_unreadable: wiz.hide_unreadable,
        recycle_bin_enabled: wiz.recycle_bin_enabled,
        recycle_bin_admin_only: wiz.recycle_bin_admin_only,
        checksum_enabled: wiz.checksum_enabled,
        enable_compression: wiz.checksum_enabled && wiz.compression !== 'none',
        compression: wiz.checksum_enabled ? wiz.compression : 'none',
        enable_quota: wiz.enable_quota,
        quota_value: wiz.enable_quota ? wiz.quota_value : 0,
        quota_unit: wiz.quota_unit,
      }),
    })
    const created = (await res.json()) as SharedFolderView & { error?: string }
    if (!res.ok) throw new Error(created.error || `HTTP ${res.status}`)

    await applyPermissionChanges(created.id, wiz.userPerms, wiz.groupPerms)
    createWizard.value = null
    selectedId.value = created.id
    expandedId.value = created.id
    notice.value = `Shared folder "${created.name}" created on ${created.volume_name}.`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to create shared folder'
  } finally {
    if (createWizard.value) createWizard.value.saving = false
  }
}

function openEditModal(folder: SharedFolderView) {
  err.value = null
  modalErr.value = null
  notice.value = null
  const uPerms: Record<string, string> = {}
  for (const u of users.value) {
    if (u.folder_perms?.[folder.id]) uPerms[u.username] = u.folder_perms[folder.id]
  }
  const gPerms: Record<string, string> = {}
  for (const g of groups.value) {
    if (g.folder_perms?.[folder.id]) gPerms[g.name] = g.folder_perms[folder.id]
  }
  editModal.value = {
    folder,
    tab: 'general',
    description: folder.description || '',
    hide_in_network_places: folder.hide_in_network_places,
    hide_unreadable: folder.hide_unreadable,
    recycle_bin_enabled: folder.recycle_bin_enabled,
    recycle_bin_admin_only: folder.recycle_bin_admin_only,
    checksum_enabled: folder.checksum_enabled,
    compression: folder.checksum_enabled ? normalizeCompressionMode(folder.compression) : 'none',
    enable_quota: Boolean(folder.quota_bytes && folder.quota_bytes > 0),
    quota_value: folder.quota_value || 100,
    quota_unit: (folder.quota_unit as 'MB' | 'GB' | 'TB') || 'GB',
    permScope: 'users',
    permSearch: '',
    userPerms: uPerms,
    groupPerms: gPerms,
    nfsRules: (folder.nfs_rules || []).map((r) => ({ ...r })),
    selectedNfsIdx: (folder.nfs_rules?.length || 0) > 0 ? 0 : null,
    saving: false,
  }
}

function formatNfsSquash(sq: string): string {
  switch (sq) {
    case 'root_to_admin':
      return 'Map root to admin'
    case 'root_to_guest':
      return 'Map root to guest'
    case 'all_to_admin':
      return 'Map all users to admin'
    case 'all_to_guest':
      return 'Map all users to guest'
    default:
      return 'No mapping'
  }
}

function openCreateNfsRule() {
  nfsRuleModal.value = {
    editIdx: null,
    host: '',
    privilege: 'rw',
    squash: 'no_mapping',
    security: 'sys',
    async: true,
    non_privileged_port: false,
    cross_mount: false,
    error: null,
  }
}

function openEditNfsRule() {
  const modal = editModal.value
  if (!modal || modal.selectedNfsIdx === null) return
  const r = modal.nfsRules[modal.selectedNfsIdx]
  if (!r) return
  nfsRuleModal.value = {
    editIdx: modal.selectedNfsIdx,
    host: r.host,
    privilege: (r.privilege === 'ro' ? 'ro' : 'rw'),
    squash: (r.squash as 'no_mapping' | 'root_to_admin' | 'root_to_guest' | 'all_to_admin' | 'all_to_guest') || 'no_mapping',
    security: 'sys',
    async: Boolean(r.async),
    non_privileged_port: Boolean(r.non_privileged_port),
    cross_mount: Boolean(r.cross_mount),
    error: null,
  }
}

function deleteSelectedNfsRule() {
  const modal = editModal.value
  if (!modal || modal.selectedNfsIdx === null) return
  modal.nfsRules.splice(modal.selectedNfsIdx, 1)
  modal.selectedNfsIdx = modal.nfsRules.length > 0 ? Math.min(modal.selectedNfsIdx, modal.nfsRules.length - 1) : null
}

function saveNfsRuleModal() {
  const modal = editModal.value
  const ruleM = nfsRuleModal.value
  if (!modal || !ruleM) return
  const host = ruleM.host.trim()
  if (!host || /[\s()]/.test(host)) {
    ruleM.error = 'Hostname, IP, or CIDR (e.g. 192.168.131.0/24 or *) is required without spaces.'
    return
  }
  const entry: NFSRule = {
    host,
    privilege: ruleM.privilege,
    squash: ruleM.squash,
    security: 'sys',
    async: ruleM.async,
    non_privileged_port: ruleM.non_privileged_port,
    cross_mount: ruleM.cross_mount,
  }
  if (ruleM.editIdx !== null && modal.nfsRules[ruleM.editIdx]) {
    modal.nfsRules[ruleM.editIdx] = entry
  } else {
    modal.nfsRules.push(entry)
    modal.selectedNfsIdx = modal.nfsRules.length - 1
  }
  nfsRuleModal.value = null
}

async function saveEditModal() {
  const modal = editModal.value
  if (!modal) return
  modal.saving = true
  modalErr.value = null
  try {
    const res = await fetch(`/api/v1/storage/shared-folders/${encodeURIComponent(modal.folder.id)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        description: modal.description,
        hide_in_network_places: modal.hide_in_network_places,
        hide_unreadable: modal.hide_unreadable,
        recycle_bin_enabled: modal.recycle_bin_enabled,
        recycle_bin_admin_only: modal.recycle_bin_admin_only,
        checksum_enabled: modal.checksum_enabled,
        enable_compression: modal.checksum_enabled && modal.compression !== 'none',
        compression: modal.checksum_enabled ? modal.compression : 'none',
        enable_quota: modal.enable_quota,
        quota_value: modal.enable_quota ? modal.quota_value : 0,
        quota_unit: modal.quota_unit,
        nfs_rules: modal.nfsRules,
      }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)

    await applyPermissionChanges(modal.folder.id, modal.userPerms, modal.groupPerms)
    editModal.value = null
    notice.value = `Updated shared folder "${modal.folder.name}".`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to update shared folder'
  } finally {
    if (editModal.value) editModal.value.saving = false
  }
}

async function confirmDeleteFolder() {
  const modal = deleteModal.value
  if (!modal || !modal.confirmed) return
  modal.deleting = true
  modalErr.value = null
  try {
    const res = await fetch(`/api/v1/storage/shared-folders/${encodeURIComponent(modal.folder.id)}?async=1`, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ confirm: true }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (res.status !== 202) {
      folders.value = folders.value.filter((f) => f.id !== modal.folder.id)
      if (selectedId.value === modal.folder.id) selectedId.value = null
      if (expandedId.value === modal.folder.id) expandedId.value = null
    }
    notice.value = res.status === 202
      ? `Deleting shared folder "${modal.folder.name}" in Task Queue.`
      : `Deleted shared folder "${modal.folder.name}".`
    deleteModal.value = null
    void loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to delete shared folder'
  } finally {
    if (deleteModal.value) deleteModal.value.deleting = false
  }
}

async function emptyRecycle(folder?: SharedFolderView | null) {
  showActionMenu.value = false
  actionBusy.value = true
  err.value = null
  try {
    const url = folder
      ? `/api/v1/storage/shared-folders/${encodeURIComponent(folder.id)}/empty-recycle?async=1`
      : '/api/v1/storage/shared-folders/empty-all-recycle?async=1'
    const res = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    notice.value = res.status === 202
      ? 'Recycle Bin cleanup queued in Task Queue.'
      : folder ? `Emptied Recycle Bin for "${folder.name}".` : 'Emptied all shared folder Recycle Bins.'
    await loadAll()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to empty Recycle Bin'
  } finally {
    actionBusy.value = false
  }
}

function downloadPermissionsReport() {
  showActionMenu.value = false
  window.open('/api/v1/storage/shared-folders/permissions-report', '_blank')
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-4">
    <WindowLoaderOverlay :loading="(loading && !initialized) || actionBusy" :label="actionBusy ? 'Applying action...' : 'Loading shared folders...'" />
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-3">
      <div>
        <h3 class="text-sm font-semibold text-slate-100">Shared Folder</h3>
        <p class="text-xs text-slate-400">
          Encrypted Btrfs subvolume shared folders with native volume LUKS2 encryption, qgroup quotas, and POSIX ACLs.
        </p>
      </div>
      <ActionButton size="xs" :loading="loading" @click="loadAll">
        <RefreshCw class="h-3.5 w-3.5" /> Refresh
      </ActionButton>
    </div>

    <InlineErrorAlert :message="err" />

    <!-- Toolbar (ref-005, no Hybrid Share / no Encryption button) -->
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap items-center gap-1.5 relative">
        <div class="relative">
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc]"
            @click="showCreateMenu = !showCreateMenu; showActionMenu = false"
          >
            <Plus class="h-3.5 w-3.5" /> Create <ChevronDown class="h-3 w-3" />
          </button>
          <div
            v-if="showCreateMenu"
            class="absolute left-0 mt-1 w-48 rounded-xl border border-slate-700 bg-slate-900 py-1 shadow-xl z-20 text-xs"
          >
            <button
              type="button"
              class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
              @click="openCreateWizard"
            >
              Create Shared Folder
            </button>
          </div>
        </div>

        <ActionButton size="xs" :disabled="!selectedFolder" @click="selectedFolder && openEditModal(selectedFolder)">
          Edit
        </ActionButton>
        <ActionButton size="xs" variant="danger" :disabled="!selectedFolder" @click="modalErr = null; selectedFolder && (deleteModal = { folder: selectedFolder, confirmed: false, deleting: false })">
          Delete
        </ActionButton>

        <div class="relative">
          <ActionButton size="xs" @click="showActionMenu = !showActionMenu; showCreateMenu = false">
            Action <ChevronDown class="h-3 w-3" />
          </ActionButton>
          <div
            v-if="showActionMenu"
            class="absolute left-0 mt-1 w-56 rounded-xl border border-slate-700 bg-slate-900 py-1 shadow-xl z-20 text-xs"
          >
            <button
              v-if="selectedFolder && selectedFolder.recycle_bin_enabled"
              type="button"
              class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
              @click="emptyRecycle(selectedFolder)"
            >
              Empty Recycle Bin ({{ selectedFolder.name }})
            </button>
            <button
              type="button"
              class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
              @click="emptyRecycle(null)"
            >
              Empty all Recycle Bins
            </button>
            <button
              type="button"
              class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800 flex items-center gap-2"
              @click="downloadPermissionsReport"
            >
              <Download class="h-3.5 w-3.5" /> Export Permissions Report
            </button>
          </div>
        </div>
      </div>

      <div class="relative w-56">
        <Search class="h-3.5 w-3.5 text-slate-500 absolute left-2.5 top-2" />
        <input
          v-model="filterText"
          type="text"
          placeholder="Filter"
          class="w-full rounded-lg border border-slate-700 bg-slate-950 pl-8 pr-2.5 py-1 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
        />
      </div>
    </div>

    <!-- Folder List -->
    <div class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
      <div v-if="loading && !initialized" class="p-10 text-center text-xs text-slate-400">
        Loading shared folders...
      </div>
      <div v-else-if="filteredFolders.length === 0" class="p-10 text-center space-y-2">
        <FolderOpen class="h-8 w-8 mx-auto text-slate-500" />
        <div class="text-xs font-medium text-slate-300">No shared folders</div>
        <p class="text-[11px] text-slate-500">Click Create to provision an encrypted Btrfs shared folder on an active volume.</p>
      </div>

      <div v-else class="divide-y divide-slate-800/80 text-xs">
        <div
          v-for="sf in filteredFolders"
          :key="sf.id"
          class="transition"
          :class="selectedId === sf.id ? 'bg-sky-500/10' : 'hover:bg-slate-900/50'"
        >
          <div
            class="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5 cursor-pointer"
            @click="selectedId = sf.id; expandedId = expandedId === sf.id ? null : sf.id"
          >
            <div class="flex items-center gap-2 min-w-0">
              <component :is="expandedId === sf.id ? ChevronDown : ChevronRight" class="h-3.5 w-3.5 text-slate-400 shrink-0" />
              <FolderOpen class="h-4 w-4 text-sky-400 shrink-0" />
              <span class="font-semibold text-slate-100">{{ sf.name }}</span>
              <span v-if="sf.hide_in_network_places" class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] text-slate-400">Hidden</span>
            </div>
            <div class="flex flex-wrap items-center gap-5 font-mono text-[11px] text-slate-300">
              <span>{{ sf.volume_name || sf.volume_id }}</span>
              <div
                v-if="sf.quota_bytes && sf.quota_bytes > 0"
                class="flex items-center gap-2"
                :title="shareQuotaTooltip(sf)"
              >
                <div class="h-2 w-28 overflow-hidden rounded-full bg-slate-800">
                  <div
                    class="h-full transition-all"
                    :class="quotaBarColor(quotaPercent(sf.size_bytes, sf.quota_bytes))"
                    :style="{ width: `${quotaPercent(sf.size_bytes, sf.quota_bytes).toFixed(1)}%` }"
                  />
                </div>
                <span class="text-[11px]">
                  {{ fmtBytes(sf.size_bytes) }} / {{ fmtBytes(sf.quota_bytes) }}
                  <span class="text-emerald-400">({{ fmtBytes(Math.max(0, sf.quota_bytes - sf.size_bytes)) }} free)</span>
                </span>
              </div>
              <template v-else>
                <span>Quota: Unlimited</span>
                <span>Used: {{ fmtBytes(sf.size_bytes) }}</span>
              </template>
              <span
                class="rounded px-1.5 py-0.5 text-[10px] font-sans"
                :class="sf.status === 'healthy' ? 'bg-emerald-500/15 text-emerald-300' : 'bg-amber-500/15 text-amber-300'"
              >
                {{ sf.status }}
              </span>
            </div>
          </div>

          <!-- Expandable Detail Card (ref-011) -->
          <div v-if="expandedId === sf.id" class="border-t border-slate-800/70 bg-sky-950/20 px-5 py-3 text-[11px] grid gap-2 sm:grid-cols-2">
            <div><span class="text-slate-400">Description:</span> <span class="text-slate-200">{{ sf.description || '—' }}</span></div>
            <div><span class="text-slate-400">Subvolume Path:</span> <span class="font-mono text-slate-300">{{ sf.subvolume_path }}</span></div>
            <div>
              <span class="text-slate-400">Recycle Bin:</span>
              <span class="text-slate-200">
                {{ sf.recycle_bin_enabled ? (sf.recycle_bin_admin_only ? 'Enabled (Administrators only)' : 'Enabled') : 'Disabled' }}
                <template v-if="sf.recycle_bin_enabled"> · {{ fmtBytes(sf.recycle_size_bytes) }}</template>
              </span>
            </div>
            <div>
              <span class="text-slate-400">Shared Folder Quota:</span>
              <span class="font-mono text-slate-200">
                {{ sf.quota_bytes ? `${sf.quota_value} ${sf.quota_unit} (${fmtBytes(Math.max(0, sf.quota_bytes - sf.size_bytes))} free)` : 'Disabled' }}
              </span>
              <div
                v-if="sf.quota_bytes && sf.quota_bytes > 0"
                class="mt-1.5 flex items-center gap-2"
                :title="shareQuotaTooltip(sf)"
              >
                <div class="h-2.5 flex-1 max-w-xs overflow-hidden rounded-full bg-slate-800">
                  <div
                    class="h-full transition-all"
                    :class="quotaBarColor(quotaPercent(sf.size_bytes, sf.quota_bytes))"
                    :style="{ width: `${quotaPercent(sf.size_bytes, sf.quota_bytes).toFixed(1)}%` }"
                  />
                </div>
                <span class="font-mono text-[10px] text-slate-300">
                  {{ quotaPercent(sf.size_bytes, sf.quota_bytes).toFixed(1) }}% used
                </span>
              </div>
            </div>
            <div><span class="text-slate-400">Shared Folder Size:</span> <span class="font-mono text-slate-200">{{ fmtBytes(sf.size_bytes) }}</span></div>
            <div><span class="text-slate-400">File Compression:</span> <span class="text-slate-200">{{ formatCompressionLabel(sf.compression) }}</span></div>
            <div><span class="text-slate-400">Data Integrity &amp; CoW:</span> <span class="text-slate-200">{{ sf.checksum_enabled ? 'Enabled (Btrfs CoW, Fast Clone & checksums)' : 'Disabled (NOCOW)' }}</span></div>
            <div class="flex items-center gap-2">
              <ActionButton v-if="sf.recycle_bin_enabled" size="xs" @click.stop="emptyRecycle(sf)">
                Empty Recycle Bin
              </ActionButton>
            </div>
          </div>
        </div>
      </div>
    </div>

    <div class="flex justify-end text-[11px] text-slate-500">
      {{ filteredFolders.length }} item<template v-if="filteredFolders.length !== 1">s</template>
    </div>

    <!-- MODAL: SHARED FOLDER CREATION WIZARD (4 steps, ref-006..ref-010) -->
    <div v-if="createWizard" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!createWizard.saving && (createWizard = null)">
      <div class="relative w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="createWizard.saving" label="Provisioning Btrfs subvolume & permissions..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/80">Shared Folder Creation Wizard — Step {{ createWizard.step }} of 4</div>
            <h3 class="text-sm font-semibold text-white">
              {{
                createWizard.step === 1
                  ? 'Set up basic information'
                  : createWizard.step === 2
                    ? 'Configure advanced settings'
                    : createWizard.step === 3
                      ? 'Confirm settings'
                      : 'Configure user permissions'
              }}
            </h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white" @click="createWizard = null"><X class="h-4 w-4" /></button>
        </header>

        <div class="p-5 space-y-4 max-h-[70vh] overflow-y-auto">
          <!-- Step 1 -->
          <template v-if="createWizard.step === 1">
            <label class="block space-y-1">
              <span class="text-slate-300">Name <span class="text-rose-400">*</span></span>
              <input v-model="createWizard.name" type="text" placeholder="e.g. Media" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
            </label>
            <label class="block space-y-1">
              <span class="text-slate-300">Description</span>
              <input v-model="createWizard.description" type="text" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
            </label>
            <label class="block space-y-1">
              <span class="text-slate-300">Location</span>
              <select v-model="createWizard.volume_id" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
                <option v-if="healthyMountedVolumes.length === 0" value="">No healthy mounted Btrfs volume available</option>
                <option v-for="v in healthyMountedVolumes" :key="v.id" :value="v.id">
                  {{ v.name }}: Btrfs (Available capacity: {{ fmtBytes(v.free_bytes) }})
                </option>
              </select>
            </label>
            <div class="space-y-2 pt-1">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="createWizard.hide_in_network_places" type="checkbox" />
                <span>Hide this shared folder in "My Network Places"</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="createWizard.hide_unreadable" type="checkbox" />
                <span>Hide sub-folders and files from users without permissions</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="createWizard.recycle_bin_enabled" type="checkbox" />
                <span>Enable Recycle Bin</span>
              </label>
              <label v-if="createWizard.recycle_bin_enabled" class="flex items-center gap-2 pl-6 cursor-pointer text-slate-300">
                <input v-model="createWizard.recycle_bin_admin_only" type="checkbox" />
                <span>Restrict access to administrators only</span>
              </label>
            </div>
          </template>

          <!-- Step 2 -->
          <template v-else-if="createWizard.step === 2">
            <label class="flex items-center gap-2 cursor-pointer font-medium">
              <input
                v-model="createWizard.checksum_enabled"
                type="checkbox"
                @change="!createWizard.checksum_enabled && (createWizard.compression = 'none')"
              />
              <span>Enable Copy-on-Write &amp; data checksum (required for Fast Clone, Deduplication &amp; Compression)</span>
            </label>
            <label class="block space-y-1 pl-6">
              <span class="text-slate-300">Btrfs File Compression</span>
              <select
                v-model="createWizard.compression"
                class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
                @change="createWizard.compression !== 'none' && (createWizard.checksum_enabled = true)"
              >
                <option value="zstd">Enabled — Zstandard (zstd, recommended general purpose)</option>
                <option value="lzo">Enabled — Fast LZO (lzo, lowest CPU overhead)</option>
                <option value="none">Disabled (none — best for ISOs, archives, media &amp; backups)</option>
              </select>
            </label>
            <div class="flex flex-wrap items-center gap-3 pt-1">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="createWizard.enable_quota" type="checkbox" />
                <span>Enable shared folder quota</span>
              </label>
              <template v-if="createWizard.enable_quota">
                <input v-model.number="createWizard.quota_value" type="number" min="1" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono" />
                <select v-model="createWizard.quota_unit" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5">
                  <option value="MB">MB</option>
                  <option value="GB">GB</option>
                  <option value="TB">TB</option>
                </select>
              </template>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-[11px] text-slate-400">
              <strong class="text-sky-300">Note:</strong> Keep Copy-on-Write enabled with compression set to <code>Disabled (none)</code> for ISO/media repositories so Fast Clone and Data Deduplication work without wasting CPU on already-compressed files. Disable Copy-on-Write only for high-churn VM disk images or databases.
            </div>
          </template>

          <!-- Step 3 -->
          <template v-else-if="createWizard.step === 3">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase">
                  <tr><th class="px-3 py-2">Item</th><th class="px-3 py-2">Value</th></tr>
                </thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr><td class="px-3 py-2 text-slate-400">Name</td><td class="px-3 py-2 font-semibold">{{ createWizard.name }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Description</td><td class="px-3 py-2">{{ createWizard.description || '—' }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Location</td><td class="px-3 py-2">{{ healthyMountedVolumes.find((v) => v.id === createWizard?.volume_id)?.name || createWizard.volume_id }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Visibility</td><td class="px-3 py-2">{{ createWizard.hide_in_network_places ? 'Hidden in My Network Places' : 'Visible' }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Recycle Bin</td><td class="px-3 py-2">{{ createWizard.recycle_bin_enabled ? 'Enabled' : 'Disabled' }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Data Integrity &amp; CoW</td><td class="px-3 py-2">{{ createWizard.checksum_enabled ? 'Enabled' : 'Disabled (NOCOW)' }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">File Compression</td><td class="px-3 py-2">{{ createWizard.checksum_enabled ? formatCompressionLabel(createWizard.compression) : 'Disabled (none)' }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Quota</td><td class="px-3 py-2 font-mono">{{ createWizard.enable_quota ? `${createWizard.quota_value} ${createWizard.quota_unit}` : 'Unlimited' }}</td></tr>
                </tbody>
              </table>
            </div>
          </template>

          <!-- Step 4 (ref-010) -->
          <template v-else>
            <div class="flex flex-wrap items-center justify-between gap-2">
              <select v-model="createWizard.permScope" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5">
                <option value="users">Local users</option>
                <option value="groups">Local groups</option>
              </select>
              <input v-model="createWizard.permSearch" type="text" placeholder="Search" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5" />
            </div>

            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table v-if="createWizard.permScope === 'users'" class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase">
                  <tr>
                    <th class="px-3 py-2">Name</th>
                    <th class="px-3 py-2">Preview</th>
                    <th class="px-3 py-2">Group Permissions</th>
                    <th class="px-3 py-2 text-center">No Access</th>
                    <th class="px-3 py-2 text-center">Read/Write</th>
                    <th class="px-3 py-2 text-center">Read Only</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr
                    v-for="u in users.filter((item) => item.username.toLowerCase().includes(createWizard!.permSearch.toLowerCase()))"
                    :key="u.username"
                  >
                    <td class="px-3 py-2 font-medium">{{ u.username }}</td>
                    <td class="px-3 py-2 font-medium" :class="permClass(resolvePreviewPerm(u, '__new__', createWizard.userPerms, createWizard.groupPerms))">
                      {{ formatPermLabel(resolvePreviewPerm(u, '__new__', createWizard.userPerms, createWizard.groupPerms)) }}
                    </td>
                    <td class="px-3 py-2 text-slate-400">
                      {{ resolveGroupOnlyPerm(u, '__new__', createWizard.groupPerms) ? formatPermLabel(resolveGroupOnlyPerm(u, '__new__', createWizard.groupPerms)) : '—' }}
                    </td>
                    <td v-for="perm in ['no_access', 'read_write', 'read_only']" :key="perm" class="px-3 py-2 text-center">
                      <input
                        type="checkbox"
                        :checked="createWizard.userPerms[u.username] === perm"
                        @change="togglePermEntry(createWizard.userPerms, u.username, perm)"
                      />
                    </td>
                  </tr>
                </tbody>
              </table>

              <table v-else class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase">
                  <tr>
                    <th class="px-3 py-2">Group</th>
                    <th class="px-3 py-2 text-center">No Access</th>
                    <th class="px-3 py-2 text-center">Read/Write</th>
                    <th class="px-3 py-2 text-center">Read Only</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr
                    v-for="g in groups.filter((item) => item.name.toLowerCase().includes(createWizard!.permSearch.toLowerCase()))"
                    :key="g.name"
                  >
                    <td class="px-3 py-2 font-medium">{{ g.name }}</td>
                    <td v-for="perm in ['no_access', 'read_write', 'read_only']" :key="perm" class="px-3 py-2 text-center">
                      <input
                        type="checkbox"
                        :checked="createWizard.groupPerms[g.name] === perm"
                        @change="togglePermEntry(createWizard.groupPerms, g.name, perm)"
                      />
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="text-[11px] text-slate-400">Note: Permission precedence is strict: NA &gt; RW &gt; RO.</div>
          </template>
        </div>

        <div v-if="modalErr" class="px-5 py-2 border-t border-slate-800/80">
          <InlineErrorAlert :message="modalErr" />
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton v-if="createWizard.step > 1" @click="createWizard.step = ((createWizard.step - 1) as 1|2|3|4)">Back</ActionButton>
          <ActionButton
            v-if="createWizard.step < 4"
            variant="primary"
            :disabled="createWizard.step === 1 && (!createWizard.name.trim() || !createWizard.volume_id)"
            @click="createWizard.step = ((createWizard.step + 1) as 1|2|3|4)"
          >
            Next
          </ActionButton>
          <ActionButton v-else variant="primary" :loading="createWizard.saving" @click="submitCreateWizard">
            Apply
          </ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: EDIT SHARED FOLDER -->
    <div v-if="editModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!editModal.saving && (editModal = null)">
      <div class="relative w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="editModal.saving" label="Saving shared folder & ACLs..." />
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">Edit Shared Folder — {{ editModal.folder.name }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="editModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="flex gap-2 border-b border-slate-800 px-5 pt-2.5">
          <button
            v-for="tab in ([
              { id: 'general', label: 'General' },
              { id: 'advanced', label: 'Advanced' },
              { id: 'permissions', label: 'Permissions' },
              { id: 'nfs', label: 'NFS Permissions' },
            ] as const)"
            :key="tab.id"
            type="button"
            class="px-3 py-1.5 border-b-2 text-xs font-medium"
            :class="editModal.tab === tab.id ? 'border-sky-500 text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="editModal.tab = tab.id"
          >
            {{ tab.label }}
          </button>
        </div>

        <div class="p-5 space-y-4 max-h-[65vh] overflow-y-auto">
          <template v-if="editModal.tab === 'general'">
            <label class="block space-y-1">
              <span class="text-slate-300">Description</span>
              <input v-model="editModal.description" type="text" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2" />
            </label>
            <div class="space-y-2">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="editModal.hide_in_network_places" type="checkbox" />
                <span>Hide this shared folder in "My Network Places"</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="editModal.hide_unreadable" type="checkbox" />
                <span>Hide sub-folders and files from users without permissions</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="editModal.recycle_bin_enabled" type="checkbox" />
                <span>Enable Recycle Bin</span>
              </label>
              <label v-if="editModal.recycle_bin_enabled" class="flex items-center gap-2 pl-6 cursor-pointer text-slate-300">
                <input v-model="editModal.recycle_bin_admin_only" type="checkbox" />
                <span>Restrict access to administrators only</span>
              </label>
            </div>
          </template>

          <template v-else-if="editModal.tab === 'permissions'">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <select v-model="editModal.permScope" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5">
                <option value="users">Local users</option>
                <option value="groups">Local groups</option>
              </select>
              <input v-model="editModal.permSearch" type="text" placeholder="Search" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5" />
            </div>

            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table v-if="editModal.permScope === 'users'" class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase">
                  <tr>
                    <th class="px-3 py-2">Name</th>
                    <th class="px-3 py-2">Preview</th>
                    <th class="px-3 py-2">Group</th>
                    <th class="px-3 py-2 text-center">NA</th>
                    <th class="px-3 py-2 text-center">RW</th>
                    <th class="px-3 py-2 text-center">RO</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr
                    v-for="u in users.filter((item) => item.username.toLowerCase().includes(editModal!.permSearch.toLowerCase()))"
                    :key="u.username"
                  >
                    <td class="px-3 py-2 font-medium">{{ u.username }}</td>
                    <td class="px-3 py-2 font-medium" :class="permClass(resolvePreviewPerm(u, editModal.folder.id, editModal.userPerms, editModal.groupPerms))">
                      {{ formatPermLabel(resolvePreviewPerm(u, editModal.folder.id, editModal.userPerms, editModal.groupPerms)) }}
                    </td>
                    <td class="px-3 py-2 text-slate-400">
                      {{ resolveGroupOnlyPerm(u, editModal.folder.id, editModal.groupPerms) ? formatPermLabel(resolveGroupOnlyPerm(u, editModal.folder.id, editModal.groupPerms)) : '—' }}
                    </td>
                    <td v-for="perm in ['no_access', 'read_write', 'read_only']" :key="perm" class="px-3 py-2 text-center">
                      <input
                        type="checkbox"
                        :checked="editModal.userPerms[u.username] === perm"
                        @change="togglePermEntry(editModal.userPerms, u.username, perm)"
                      />
                    </td>
                  </tr>
                </tbody>
              </table>

              <table v-else class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase">
                  <tr>
                    <th class="px-3 py-2">Group</th>
                    <th class="px-3 py-2 text-center">NA</th>
                    <th class="px-3 py-2 text-center">RW</th>
                    <th class="px-3 py-2 text-center">RO</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr
                    v-for="g in groups.filter((item) => item.name.toLowerCase().includes(editModal!.permSearch.toLowerCase()))"
                    :key="g.name"
                  >
                    <td class="px-3 py-2 font-medium">{{ g.name }}</td>
                    <td v-for="perm in ['no_access', 'read_write', 'read_only']" :key="perm" class="px-3 py-2 text-center">
                      <input
                        type="checkbox"
                        :checked="editModal.groupPerms[g.name] === perm"
                        @change="togglePermEntry(editModal.groupPerms, g.name, perm)"
                      />
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editModal.tab === 'nfs'">
            <div class="flex items-center gap-2">
              <ActionButton size="xs" @click="openCreateNfsRule">Create</ActionButton>
              <ActionButton size="xs" :disabled="editModal.selectedNfsIdx === null" @click="openEditNfsRule">Edit</ActionButton>
              <ActionButton size="xs" :disabled="editModal.selectedNfsIdx === null" @click="deleteSelectedNfsRule">Delete</ActionButton>
            </div>

            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="puq-table-head uppercase text-[10px]">
                  <tr>
                    <th class="px-3 py-2">Client</th>
                    <th class="px-3 py-2">Privilege</th>
                    <th class="px-3 py-2">Squash</th>
                    <th class="px-3 py-2">Asynchronous</th>
                    <th class="px-3 py-2">Non-privileged port</th>
                    <th class="px-3 py-2">Cross-mount</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-if="editModal.nfsRules.length === 0">
                    <td colspan="6" class="px-3 py-8 text-center text-slate-500">
                      No NFS host rules configured yet. Click Create to add an allowed client IP, subnet, or wildcard.
                    </td>
                  </tr>
                  <tr
                    v-for="(rule, rIdx) in editModal.nfsRules"
                    :key="`${rule.host}-${rIdx}`"
                    class="cursor-pointer transition-colors"
                    :class="editModal.selectedNfsIdx === rIdx ? 'bg-sky-600/20' : 'hover:bg-slate-800/40'"
                    @click="editModal.selectedNfsIdx = rIdx"
                    @dblclick="editModal.selectedNfsIdx = rIdx; openEditNfsRule()"
                  >
                    <td class="px-3 py-2 font-mono">{{ rule.host }}</td>
                    <td class="px-3 py-2">{{ rule.privilege === 'rw' ? 'Read/Write' : 'Read only' }}</td>
                    <td class="px-3 py-2">{{ formatNfsSquash(rule.squash) }}</td>
                    <td class="px-3 py-2">{{ rule.async ? 'Yes' : 'No' }}</td>
                    <td class="px-3 py-2">{{ rule.non_privileged_port ? 'Allowed' : 'Denied' }}</td>
                    <td class="px-3 py-2">{{ rule.cross_mount ? 'Allowed' : 'Denied' }}</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="pt-1 text-[11px] text-slate-400">
              Mount path: <span class="font-mono text-sky-400 select-all">{{ editModal.folder.nfs_export_path || (`/export/${editModal.folder.name}`) }}</span>
            </div>
          </template>

          <template v-else>
            <label class="flex items-center gap-2 cursor-pointer font-medium">
              <input
                v-model="editModal.checksum_enabled"
                type="checkbox"
                @change="!editModal.checksum_enabled && (editModal.compression = 'none')"
              />
              <span>Enable Copy-on-Write &amp; data checksum (required for Fast Clone, Deduplication &amp; Compression)</span>
            </label>
            <label class="block space-y-1">
              <span class="text-slate-300">Btrfs File Compression</span>
              <select
                v-model="editModal.compression"
                class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
                @change="editModal.compression !== 'none' && (editModal.checksum_enabled = true)"
              >
                <option value="zstd">Enabled — Zstandard (zstd, recommended general purpose)</option>
                <option value="lzo">Enabled — Fast LZO (lzo, lowest CPU overhead)</option>
                <option value="none">Disabled (none — best for ISOs, archives, media &amp; backups)</option>
              </select>
            </label>
            <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-[11px] text-slate-400">
              <strong class="text-sky-300">Note:</strong> Compression and Copy-on-Write changes apply immediately to newly written or modified files in this shared folder (explicitly overriding the volume default <code>zstd:3</code> mount option when set to <code>Disabled (none)</code> or <code>lzo</code>).
            </div>
            <div class="flex flex-wrap items-center gap-3">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="editModal.enable_quota" type="checkbox" />
                <span>Enable shared folder quota</span>
              </label>
              <template v-if="editModal.enable_quota">
                <input v-model.number="editModal.quota_value" type="number" min="1" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono" />
                <select v-model="editModal.quota_unit" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5">
                  <option value="MB">MB</option>
                  <option value="GB">GB</option>
                  <option value="TB">TB</option>
                </select>
              </template>
            </div>
          </template>
        </div>

        <div v-if="modalErr" class="px-5 py-2 border-t border-slate-800/80">
          <InlineErrorAlert :message="modalErr" />
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton @click="editModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" :loading="editModal.saving" @click="saveEditModal">Save</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: CREATE / EDIT NFS RULE (matching user screenshots) -->
    <div v-if="nfsRuleModal" class="fixed inset-0 z-[60] flex items-center justify-center bg-slate-950/80 p-4" @click.self="nfsRuleModal = null">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">{{ nfsRuleModal.editIdx !== null ? 'Edit NFS rule' : 'Create an NFS rule' }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="nfsRuleModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3.5">
          <div class="grid gap-2.5 sm:grid-cols-[120px_1fr] items-center">
            <label class="text-slate-300">Hostname or IP:</label>
            <input
              v-model="nfsRuleModal.host"
              type="text"
              placeholder="e.g. 192.168.131.0/24 or *"
              class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100"
            />
            <label class="text-slate-300">Privilege:</label>
            <select v-model="nfsRuleModal.privilege" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="ro">Read only</option>
              <option value="rw">Read/Write</option>
            </select>
            <label class="text-slate-300">Squash:</label>
            <select v-model="nfsRuleModal.squash" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="no_mapping">No mapping</option>
              <option value="root_to_admin">Map root to admin</option>
              <option value="root_to_guest">Map root to guest</option>
              <option value="all_to_admin">Map all users to admin</option>
              <option value="all_to_guest">Map all users to guest</option>
            </select>
            <label class="text-slate-300">Security:</label>
            <select v-model="nfsRuleModal.security" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="sys">sys</option>
            </select>
          </div>
          <div class="space-y-2 pt-2 border-t border-slate-800/80">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="nfsRuleModal.async" type="checkbox" />
              <span>Enable asynchronous</span>
            </label>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="nfsRuleModal.non_privileged_port" type="checkbox" />
              <span>Allow connections from non-privileged ports (ports higher than 1024)</span>
            </label>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="nfsRuleModal.cross_mount" type="checkbox" />
              <span>Allow users to access mounted subfolders</span>
            </label>
          </div>
          <InlineErrorAlert v-if="nfsRuleModal.error" :message="nfsRuleModal.error" />
        </div>
        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton @click="nfsRuleModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" @click="saveNfsRuleModal">Save</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: DELETE SHARED FOLDER (ref-013, ref-014) -->
    <div v-if="deleteModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!deleteModal.deleting && (deleteModal = null)">
      <div class="relative w-full max-w-md rounded-2xl border border-rose-500/40 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
        <WindowLoaderOverlay :loading="deleteModal.deleting" label="Deleting shared folder subvolume..." />
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-rose-300 flex items-center gap-2">
            <Trash2 class="h-4 w-4" /> Delete Shared Folder
          </h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="deleteModal = null"><X class="h-4 w-4" /></button>
        </div>
        <p class="text-rose-200 leading-relaxed">
          Deleting shared folder <strong>{{ deleteModal.folder.name }}</strong> will permanently erase its encrypted Btrfs subvolume and <strong>any snapshots of the shared folder</strong>. This action cannot be undone.
        </p>
        <label class="flex items-start gap-2 cursor-pointer text-slate-200">
          <input v-model="deleteModal.confirmed" type="checkbox" class="mt-0.5 accent-rose-600" />
          <span>I understand all files and snapshots in "{{ deleteModal.folder.name }}" will be permanently deleted.</span>
        </label>
        <InlineErrorAlert v-if="modalErr" :message="modalErr" />
        <div class="flex justify-end gap-2">
          <ActionButton @click="deleteModal = null">Cancel</ActionButton>
          <ActionButton variant="danger" :disabled="!deleteModal.confirmed || deleteModal.deleting" :loading="deleteModal.deleting" @click="confirmDeleteFolder">
            Delete
          </ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
