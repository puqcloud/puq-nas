<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { X } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'

interface AssignedPort {
  id: string
  protocol: string
  container_port: number
  host_port: number
  description?: string
}

defineProps<{
  app: { name: string; assigned_ports?: Record<string, AssignedPort> } | null
  draft: Record<string, number>
  saving?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'save'): void
}>()
</script>

<template>
  <div v-if="app" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
    <div class="flex max-h-[85vh] w-full max-w-md flex-col rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
      <div class="shrink-0 flex items-center justify-between font-semibold text-sm">
        <span>Configure Ports &mdash; {{ app.name }}</span>
        <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="emit('close')"><X class="h-4 w-4" /></button>
      </div>
      <div class="flex-1 min-h-0 overflow-y-auto space-y-2.5 pr-1">
        <div v-for="(p, pid) in app.assigned_ports" :key="pid" class="flex items-center justify-between gap-3">
          <div>
            <div class="font-medium">{{ pid }} ({{ p.protocol.toUpperCase() }})</div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Container port {{ p.container_port }}</div>
          </div>
          <input v-model.number="draft[pid]" type="number" min="1" max="65535" class="w-28 rounded border bg-transparent px-2.5 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
        </div>
      </div>
      <div class="shrink-0 flex justify-end gap-2">
        <button type="button" :disabled="saving" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer disabled:opacity-50" style="border-color: var(--puq-border-strong);" @click="emit('close')">Cancel</button>
        <button type="button" :disabled="saving" class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white cursor-pointer disabled:opacity-60" @click="emit('save')">
          <PuqLoader v-if="saving" variant="spinner" class="h-3.5 w-3.5" />
          <span>{{ saving ? 'Saving...' : 'Save' }}</span>
        </button>
      </div>
    </div>
  </div>
</template>
