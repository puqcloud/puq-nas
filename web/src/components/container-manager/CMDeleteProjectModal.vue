<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { ref, watch } from 'vue'
import { X, AlertTriangle } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'

const props = defineProps<{
  open: boolean
  project?: { id: string; name: string } | null
  defaultDeleteFiles?: boolean
}>()

const emit = defineEmits<{
  close: []
  queued: [projectId: string, projectName: string]
}>()

const dockerTaskStore = useDockerTaskStore()
const loading = ref(false)
const error = ref('')
const deleteFiles = ref(false)
const removeImages = ref(false)
const deleteVDiskIds = ref<string[]>([])
const preview = ref<{
  vdisks: any[]
  removable_images: Array<{ id: string; reference: string; size_bytes: number }>
  shared_images: Array<{ id: string; reference: string; used_by?: string[] }>
  reclaimable_bytes: number
}>({
  vdisks: [],
  removable_images: [],
  shared_images: [],
  reclaimable_bytes: 0,
})

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

watch(
  () => [props.open, props.project?.id],
  async () => {
    if (!props.open || !props.project?.id) return
    error.value = ''
    deleteFiles.value = Boolean(props.defaultDeleteFiles)
    removeImages.value = false
    deleteVDiskIds.value = []
    preview.value = { vdisks: [], removable_images: [], shared_images: [], reclaimable_bytes: 0 }
    loading.value = true
    try {
      const res = await fetch(`/api/v1/docker/projects/${encodeURIComponent(props.project.id)}/delete-preview`)
      const data = await res.json().catch(() => ({}))
      if (res.ok) {
        preview.value = {
          vdisks: data.vdisks || [],
          removable_images: data.removable_images || [],
          shared_images: data.shared_images || [],
          reclaimable_bytes: data.reclaimable_bytes || 0,
        }
      }
    } catch {
      // ignore preview fetch error and allow standard delete
    } finally {
      loading.value = false
    }
  },
  { immediate: true },
)

async function confirmDelete() {
  if (!props.project) return
  const proj = props.project
  const qs = new URLSearchParams({
    delete_files: String(deleteFiles.value),
    remove_images: String(removeImages.value),
  })
  if (deleteVDiskIds.value.length > 0) {
    qs.set('delete_vdisks', deleteVDiskIds.value.join(','))
  }
  emit('close')
  try {
    await dockerTaskStore.enqueueAsyncDelete(`/api/v1/docker/projects/${encodeURIComponent(proj.id)}?${qs.toString()}`)
    emit('queued', proj.id, proj.name)
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to queue project deletion'
  }
}
</script>

<template>
  <div v-if="open && project" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <div class="flex items-center gap-2 text-rose-400">
          <AlertTriangle class="w-4 h-4" />
          <h3 class="text-sm font-semibold">Delete Project: {{ project.name }}</h3>
        </div>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs">
        <InlineErrorAlert v-if="error" :message="error" />
        <p style="color: var(--puq-text-muted);">
          Containers in this stack will be stopped and removed.<template v-if="preview.vdisks.length > 0"> Choose what to do with project files and Quota Volumes:</template>
        </p>

        <div v-if="loading" class="flex items-center gap-2 text-[11px]" style="color: var(--puq-text-muted);">
          <PuqLoader variant="spinner" class="w-3.5 h-3.5" />
          <span>Checking dependencies and unused images...</span>
        </div>

        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="deleteFiles" type="checkbox" />
          <span>Also delete project files (compose.yaml &amp; .env)</span>
        </label>

        <div class="space-y-1">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="removeImages" type="checkbox" />
            <span>
              Also remove unused project Docker images
              <span v-if="preview.removable_images.length > 0" class="text-[11px]" style="color: var(--puq-text-muted);">
                ({{ preview.removable_images.length }} image(s), {{ formatBytes(preview.reclaimable_bytes) }})
              </span>
              <span v-else-if="!loading" class="text-[11px]" style="color: var(--puq-text-muted);">
                (0 unused)
              </span>
            </span>
          </label>
          <p v-if="preview.shared_images.length > 0" class="pl-5 text-[11px] text-amber-400">
            {{ preview.shared_images.length }} shared image(s) used by other containers/projects will be kept safely.
          </p>
        </div>

        <div v-if="preview.vdisks.length > 0" class="space-y-2 pt-1">
          <div class="text-[11px] font-semibold" style="color: var(--puq-text-muted);">
            Quota Volumes attached to this project (unchecked disks will be kept under "shared"):
          </div>
          <label
            v-for="vd in preview.vdisks"
            :key="vd.id"
            class="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 cursor-pointer"
            style="border-color: var(--puq-border);"
          >
            <div class="flex items-center gap-2">
              <input v-model="deleteVDiskIds" type="checkbox" :value="vd.id" />
              <span class="font-medium">{{ vd.name }}</span>
            </div>
            <span class="text-[11px]" style="color: var(--puq-text-muted);">{{ formatBytes(vd.quota_bytes) }}</span>
          </label>
        </div>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-rose-600 hover:bg-rose-500 text-white text-xs font-semibold cursor-pointer" @click="confirmDelete">
          Confirm Delete
        </button>
      </div>
    </div>
  </div>
</template>
