<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

const props = defineProps<{
  open: boolean
  pool?: CMStoragePoolItem | null
}>()

const emit = defineEmits<{
  close: []
  saved: []
}>()

const form = ref({
  id: '',
  name: '',
  type: 'nfs' as 'local' | 'nfs' | 'pbs',
  is_default: false,
  enabled: true,
  content_types: ['projects', 'volumes', 'backup'] as string[],
  path: '',
  nfs_server: '',
  nfs_export: '/export/containers',
  nfs_version: 'auto',
  pbs_server: '',
  pbs_datastore: '',
  pbs_namespace: '',
  pbs_auth_id: '',
  pbs_fingerprint: '',
  pbs_secret: '',
})
const error = ref('')
const saving = ref(false)

watch(
  () => [props.open, props.pool],
  () => {
    error.value = ''
    if (props.pool) {
      form.value = {
        id: props.pool.id,
        name: props.pool.name,
        type: props.pool.type,
        is_default: props.pool.is_default,
        enabled: props.pool.enabled,
        content_types: [...(props.pool.content_types || ['projects', 'volumes', 'backup'])],
        path: props.pool.path || '',
        nfs_server: props.pool.nfs_server || '',
        nfs_export: props.pool.nfs_export || '/export/containers',
        nfs_version: props.pool.nfs_version || 'auto',
        pbs_server: props.pool.pbs_server || '',
        pbs_datastore: props.pool.pbs_datastore || '',
        pbs_namespace: props.pool.pbs_namespace || '',
        pbs_auth_id: props.pool.pbs_auth_id || '',
        pbs_fingerprint: props.pool.pbs_fingerprint || '',
        pbs_secret: '',
      }
    } else {
      form.value = {
        id: '',
        name: '',
        type: 'nfs',
        is_default: false,
        enabled: true,
        content_types: ['projects', 'volumes', 'backup'],
        path: '',
        nfs_server: '',
        nfs_export: '/export/containers',
        nfs_version: 'auto',
        pbs_server: '',
        pbs_datastore: '',
        pbs_namespace: '',
        pbs_auth_id: '',
        pbs_fingerprint: '',
        pbs_secret: '',
      }
    }
  },
  { immediate: true },
)

function toggleContent(ct: string) {
  const idx = form.value.content_types.indexOf(ct)
  if (idx >= 0) form.value.content_types.splice(idx, 1)
  else form.value.content_types.push(ct)
}

async function submit() {
  if (saving.value) return
  saving.value = true
  error.value = ''
  try {
    const isEdit = Boolean(form.value.id)
    const url = isEdit ? `/api/v1/docker/storages/${encodeURIComponent(form.value.id)}` : '/api/v1/docker/storages'
    const payload = {
      ...form.value,
      content_types: form.value.type === 'pbs' ? ['backup'] : form.value.content_types,
    }
    const res = await fetch(url, {
      method: isEdit ? 'PUT' : 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    emit('saved')
    emit('close')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to save storage pool'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div v-if="open" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <h3 class="text-sm font-semibold">{{ form.id ? `Edit Storage Pool: ${form.name}` : 'Add Container Storage Pool' }}</h3>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs max-h-[75vh] overflow-y-auto">
        <InlineErrorAlert v-if="error" :message="error" />
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Name</label>
            <input v-model="form.name" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="NFS Containers" />
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Type</label>
            <select v-model="form.type" :disabled="Boolean(form.id)" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <option value="local">Local Btrfs / Directory</option>
              <option value="nfs">NFS Share (Synced)</option>
              <option value="pbs">Proxmox Backup Server (PBS)</option>
            </select>
          </div>
        </div>

        <template v-if="form.type === 'local'">
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Directory Path (optional, defaults to primary volume)</label>
            <input v-model="form.path" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="/mnt/volumes/.../@puq-docker-user" />
          </div>
        </template>

        <template v-else-if="form.type === 'nfs'">
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">NFS Server</label>
              <input v-model="form.nfs_server" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="192.168.131.77" />
            </div>
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Export Path</label>
              <input v-model="form.nfs_export" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="/export/containers" />
            </div>
          </div>
        </template>

        <template v-else-if="form.type === 'pbs'">
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">PBS Server (:8007)</label>
              <input v-model="form.pbs_server" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="192.168.131.8:8007" />
            </div>
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Datastore</label>
              <input v-model="form.pbs_datastore" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="1000" />
            </div>
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Namespace (optional)</label>
              <input v-model="form.pbs_namespace" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="puqnas-containers" />
            </div>
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Auth ID</label>
              <input v-model="form.pbs_auth_id" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="root@pam" />
            </div>
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Password / API Token Secret</label>
            <input v-model="form.pbs_secret" type="password" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" :placeholder="form.id ? '(unchanged)' : 'Enter PBS password or token'" />
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">TLS Fingerprint (SHA-256)</label>
            <input v-model="form.pbs_fingerprint" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono text-[11px]" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" />
          </div>
        </template>

        <div v-if="form.type !== 'pbs'" class="space-y-1.5 pt-1">
          <div class="text-[11px] font-medium" style="color: var(--puq-text-muted);">Allowed Content Types</div>
          <div class="flex flex-wrap gap-3">
            <label class="flex items-center gap-1.5 cursor-pointer">
              <input type="checkbox" :checked="form.content_types.includes('projects')" @change="toggleContent('projects')" />
              <span>Projects &amp; Data</span>
            </label>
            <label class="flex items-center gap-1.5 cursor-pointer">
              <input type="checkbox" :checked="form.content_types.includes('volumes')" @change="toggleContent('volumes')" />
              <span>Quota Volumes</span>
            </label>
            <label class="flex items-center gap-1.5 cursor-pointer">
              <input type="checkbox" :checked="form.content_types.includes('backup')" @change="toggleContent('backup')" />
              <span>Project Backups</span>
            </label>
          </div>
        </div>
        <div v-else class="text-[11px] px-2.5 py-1.5 rounded-lg border" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
          PBS pools store container project backups (pxar + manifest) only.
        </div>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer disabled:opacity-50" :disabled="saving || !form.name.trim()" @click="submit">
          Save Pool
        </button>
      </div>
    </div>
  </div>
</template>
