<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'
import type { CMBackupItem } from './CMBackupPanel.vue'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

const props = defineProps<{
  open: boolean
  backup?: CMBackupItem | null
  storages: CMStoragePoolItem[]
}>()

const emit = defineEmits<{
  close: []
  queued: [message: string]
}>()

const dockerTaskStore = useDockerTaskStore()
const loading = ref(false)
const error = ref('')
const inspect = ref<any>(null)
const mode = ref<'in_place' | 'clone'>('clone')
const targetStorageId = ref('')
const projectName = ref('')
const startAfter = ref(false)

const projectPools = computed(() =>
  props.storages.filter((s) => s.enabled && s.type !== 'pbs' && s.content_types?.includes('projects')),
)

watch(
  () => [props.open, props.backup?.backup_uri],
  async () => {
    if (!props.open || !props.backup?.backup_uri) return
    loading.value = true
    error.value = ''
    inspect.value = null
    targetStorageId.value = projectPools.value[0]?.id || ''
    projectName.value = `${props.backup.project_name}-restored`
    mode.value = props.backup.project_id ? 'in_place' : 'clone'
    startAfter.value = false
    try {
      const res = await fetch(`/api/v1/docker/backups/inspect?backup_uri=${encodeURIComponent(props.backup.backup_uri)}`)
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      inspect.value = data
      if (!data.existing_project_id) mode.value = 'clone'
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Failed to inspect backup'
    } finally {
      loading.value = false
    }
  },
  { immediate: true },
)

async function startRestore() {
  if (!props.backup?.backup_uri) return
  error.value = ''
  try {
    await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/backups/restore', {
      backup_uri: props.backup.backup_uri,
      mode: mode.value,
      target_storage_id: targetStorageId.value,
      project_name: mode.value === 'clone' ? projectName.value : undefined,
      start_after: startAfter.value,
    })
    emit('queued', 'Container project restore queued.')
    emit('close')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to start restore'
  }
}
</script>

<template>
  <div v-if="open && backup" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <h3 class="text-sm font-semibold">Restore Backup: {{ backup.project_name }}</h3>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs">
        <InlineErrorAlert v-if="error" :message="error" />
        <div v-if="loading" class="flex justify-center py-4">
          <PuqLoader variant="spinner" class="w-5 h-5" />
        </div>
        <template v-else>
          <div v-if="inspect?.missing_networks?.length" class="rounded-lg border px-2.5 py-2 text-[11px] bg-amber-500/10 border-amber-500/30 text-amber-300">
            Missing external networks on this host: {{ inspect.missing_networks.join(', ') }}
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Restore Mode</label>
            <select v-model="mode" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <option value="clone">Restore as Clone (new UUID &amp; project name)</option>
              <option value="in_place">Restore In-Place (overwrite existing project)</option>
            </select>
          </div>
          <div v-if="mode === 'clone'">
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">New Project Name</label>
            <input v-model="projectName" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" />
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Target Storage Pool</label>
            <select v-model="targetStorageId" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <option v-for="s in projectPools" :key="s.id" :value="s.id">{{ s.name }} ({{ s.type.toUpperCase() }})</option>
            </select>
          </div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="startAfter" type="checkbox" />
            <span>Start project containers after restore</span>
          </label>
        </template>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer disabled:opacity-50" :disabled="loading || !targetStorageId" @click="startRestore">
          Start Restore
        </button>
      </div>
    </div>
  </div>
</template>
