<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

const props = defineProps<{
  open: boolean
  projects: Array<{ id: string; name: string }>
  storages: CMStoragePoolItem[]
  initialProjectId?: string
}>()

const emit = defineEmits<{
  close: []
  queued: [message: string]
}>()

const dockerTaskStore = useDockerTaskStore()
const projectId = ref('')
const storageId = ref('')
const consistencyMode = ref<'stop' | 'snapshot'>('stop')
const protectedFlag = ref(false)
const notes = ref('')
const error = ref('')

const backupPools = computed(() =>
  props.storages.filter((s) => s.enabled && s.content_types?.includes('backup')),
)

watch(
  () => props.open,
  (v) => {
    if (!v) return
    error.value = ''
    projectId.value = props.initialProjectId || props.projects[0]?.id || ''
    storageId.value = backupPools.value[0]?.id || ''
    consistencyMode.value = 'stop'
    protectedFlag.value = false
    notes.value = ''
  },
)

async function startBackup() {
  if (!projectId.value || !storageId.value) return
  error.value = ''
  try {
    await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/backups', {
      project_id: projectId.value,
      storage_id: storageId.value,
      consistency_mode: consistencyMode.value,
      protected: protectedFlag.value,
      notes: notes.value,
    })
    emit('queued', 'Container project backup queued.')
    emit('close')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to start backup'
  }
}
</script>

<template>
  <div v-if="open" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <h3 class="text-sm font-semibold">Backup Container Project</h3>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs">
        <InlineErrorAlert v-if="error" :message="error" />
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Project</label>
          <select v-model="projectId" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
            <option v-for="p in projects" :key="p.id" :value="p.id">{{ p.name }}</option>
          </select>
        </div>
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Target Storage Pool</label>
          <select v-model="storageId" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
            <option v-for="s in backupPools" :key="s.id" :value="s.id">
              {{ s.name }} ({{ s.type.toUpperCase() }})
            </option>
          </select>
        </div>
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Consistency Mode</label>
          <select v-model="consistencyMode" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
            <option value="stop">Stop-Backup-Start (Recommended for databases)</option>
            <option value="snapshot">Online Snapshot (No downtime)</option>
          </select>
        </div>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="protectedFlag" type="checkbox" />
          <span>Protected (lock against deletion)</span>
        </label>
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Notes (optional)</label>
          <input v-model="notes" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="Pre-upgrade backup" />
        </div>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer disabled:opacity-50" :disabled="!projectId || !storageId" @click="startBackup">
          Start Backup
        </button>
      </div>
    </div>
  </div>
</template>
