<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import type { CMBackupJobItem } from './CMBackupPanel.vue'
import type { CMStoragePoolItem } from './CMStoragePanel.vue'

const props = defineProps<{
  open: boolean
  job?: CMBackupJobItem | null
  projects: Array<{ id: string; name: string }>
  storages: CMStoragePoolItem[]
}>()

const emit = defineEmits<{
  close: []
  saved: []
}>()

const form = ref({
  id: '',
  name: '',
  enabled: true,
  all_projects: true,
  project_ids: [] as string[],
  storage_id: '',
  consistency_mode: 'stop',
  include_images: false,
  schedule_type: 'daily',
  schedule_time: '03:00',
  weekday: 0,
  retention: { keep_last: 7, keep_daily: 0, keep_weekly: 0, keep_monthly: 0 },
})
const error = ref('')
const saving = ref(false)

const backupPools = computed(() =>
  props.storages.filter((s) => s.enabled && s.content_types?.includes('backup')),
)

watch(
  () => [props.open, props.job],
  () => {
    error.value = ''
    if (props.job) {
      form.value = {
        ...props.job,
        project_ids: [...(props.job.project_ids || [])],
        retention: { ...props.job.retention },
      }
    } else {
      form.value = {
        id: '',
        name: 'Daily Container Backups',
        enabled: true,
        all_projects: true,
        project_ids: [],
        storage_id: backupPools.value[0]?.id || '',
        consistency_mode: 'stop',
        include_images: false,
        schedule_type: 'daily',
        schedule_time: '03:00',
        weekday: 0,
        retention: { keep_last: 7, keep_daily: 0, keep_weekly: 0, keep_monthly: 0 },
      }
    }
  },
  { immediate: true },
)

async function save() {
  if (saving.value) return
  saving.value = true
  error.value = ''
  try {
    const isEdit = Boolean(form.value.id)
    const url = isEdit ? `/api/v1/docker/backup-jobs/${encodeURIComponent(form.value.id)}` : '/api/v1/docker/backup-jobs'
    const res = await fetch(url, {
      method: isEdit ? 'PUT' : 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(form.value),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    emit('saved')
    emit('close')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to save backup job'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div v-if="open" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <h3 class="text-sm font-semibold">{{ form.id ? 'Edit Backup Job' : 'Create Container Backup Job' }}</h3>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs">
        <InlineErrorAlert v-if="error" :message="error" />
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Job Name</label>
          <input v-model="form.name" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" />
        </div>
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Target Storage Pool</label>
          <select v-model="form.storage_id" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
            <option v-for="s in backupPools" :key="s.id" :value="s.id">{{ s.name }} ({{ s.type.toUpperCase() }})</option>
          </select>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Schedule</label>
            <select v-model="form.schedule_type" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <option value="hourly">Hourly</option>
              <option value="daily">Daily</option>
              <option value="weekly">Weekly</option>
            </select>
          </div>
          <div v-if="form.schedule_type !== 'hourly'">
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Time (UTC)</label>
            <input v-model="form.schedule_time" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="03:00" />
          </div>
        </div>
        <div>
          <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Keep Last Snapshots</label>
          <input v-model.number="form.retention.keep_last" type="number" min="0" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" />
        </div>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="form.all_projects" type="checkbox" />
          <span>Backup all Compose projects</span>
        </label>
        <div v-if="!form.all_projects" class="max-h-28 overflow-y-auto rounded-lg border p-2 space-y-1" style="border-color: var(--puq-border);">
          <label v-for="p in projects" :key="p.id" class="flex items-center gap-2 cursor-pointer">
            <input v-model="form.project_ids" type="checkbox" :value="p.id" />
            <span>{{ p.name }}</span>
          </label>
        </div>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer" :disabled="saving || !form.name.trim() || !form.storage_id" @click="save">
          Save Job
        </button>
      </div>
    </div>
  </div>
</template>
