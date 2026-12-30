<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

const props = defineProps<{
  open: boolean
  project?: { id: string; name: string; storage_id?: string; path?: string } | null
  storages: CMStoragePoolItem[]
}>()

const emit = defineEmits<{
  close: []
  queued: [message: string]
}>()

const dockerTaskStore = useDockerTaskStore()
const targetStorageId = ref('')
const includeVolumes = ref(true)
const error = ref('')

const targetPools = computed(() =>
  props.storages.filter((s) => s.enabled && s.type !== 'pbs' && s.content_types?.includes('projects')),
)

watch(
  () => [props.open, props.project?.id],
  () => {
    if (!props.open) return
    error.value = ''
    includeVolumes.value = true
    const other = targetPools.value.find((s) => s.id !== props.project?.storage_id)
    targetStorageId.value = other?.id || targetPools.value[0]?.id || ''
  },
  { immediate: true },
)

async function startRelocate() {
  if (!props.project || !targetStorageId.value) return
  error.value = ''
  try {
    await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/projects/${encodeURIComponent(props.project.id)}/relocate`, {
      target_storage_id: targetStorageId.value,
      include_volumes: includeVolumes.value,
    })
    emit('queued', `Relocating ${props.project.name} to storage pool...`)
    emit('close')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to start relocation'
  }
}
</script>

<template>
  <div v-if="open && project" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <h3 class="text-sm font-semibold">Relocate Project: {{ project.name }}</h3>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs">
        <InlineErrorAlert v-if="error" :message="error" />
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          Current path: <span class="font-mono">{{ project.path }}</span>
        </div>
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Target Storage Pool</label>
          <select v-model="targetStorageId" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
            <option v-for="s in targetPools" :key="s.id" :value="s.id">{{ s.name }} ({{ s.type.toUpperCase() }})</option>
          </select>
        </div>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="includeVolumes" type="checkbox" />
          <span>Also relocate attached Quota Volumes to target pool</span>
        </label>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer" :disabled="!targetStorageId" @click="startRelocate">
          Start Relocate
        </button>
      </div>
    </div>
  </div>
</template>
