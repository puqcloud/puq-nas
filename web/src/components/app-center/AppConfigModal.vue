<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { X } from 'lucide-vue-next'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import PuqLoader from '../PuqLoader.vue'

interface ConfigFieldSpec {
  key: string
  label: string
  description?: string
  type: 'string' | 'number' | 'boolean' | 'password' | 'select'
  required?: boolean
  default?: string | number | boolean
  options?: string[]
}

defineProps<{
  app: { name: string; config_schema?: ConfigFieldSpec[] } | null
  draft: Record<string, string | number | boolean>
  error: string | null
  saving?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'save'): void
}>()
</script>

<template>
  <div v-if="app" class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4">
    <div class="flex max-h-[85vh] w-full max-w-lg flex-col rounded-xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
      <div class="shrink-0 flex items-center justify-between font-semibold text-sm">
        <span>Configure Settings &mdash; {{ app.name }}</span>
        <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="emit('close')"><X class="h-4 w-4" /></button>
      </div>
      <InlineErrorAlert :message="error" />
      <div class="flex-1 min-h-0 space-y-3 overflow-y-auto pr-1">
        <div v-for="cf in app.config_schema || []" :key="cf.key" class="space-y-1">
          <label class="block font-medium">
            {{ cf.label || cf.key }}<span v-if="cf.required" class="text-rose-500"> *</span>
          </label>
          <div v-if="cf.description" class="text-[11px]" style="color: var(--puq-text-muted);">{{ cf.description }}</div>
          <label v-if="cf.type === 'boolean'" class="flex items-center gap-2 cursor-pointer pt-0.5">
            <input v-model="draft[cf.key]" type="checkbox" class="accent-[#0077e6]" />
            <span>Enabled</span>
          </label>
          <select
            v-else-if="cf.type === 'select'"
            v-model="draft[cf.key]"
            class="w-full rounded border bg-transparent px-2.5 py-1.5 text-xs"
            style="border-color: var(--puq-border-strong);"
          >
            <option v-for="opt in cf.options || []" :key="opt" :value="opt">{{ opt }}</option>
          </select>
          <input
            v-else-if="cf.type === 'number'"
            v-model.number="draft[cf.key]"
            type="number"
            class="w-full rounded border bg-transparent px-2.5 py-1.5 text-xs"
            style="border-color: var(--puq-border-strong);"
          />
          <input
            v-else
            v-model="draft[cf.key]"
            :type="cf.type === 'password' ? 'password' : 'text'"
            class="w-full rounded border bg-transparent px-2.5 py-1.5 text-xs"
            style="border-color: var(--puq-border-strong);"
          />
        </div>
      </div>
      <div class="shrink-0 flex justify-end gap-2 pt-1">
        <button type="button" :disabled="saving" class="rounded-full border px-4 py-1.5 text-xs cursor-pointer disabled:opacity-50" style="border-color: var(--puq-border-strong);" @click="emit('close')">Cancel</button>
        <button type="button" :disabled="saving" class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer disabled:opacity-60" @click="emit('save')">
          <PuqLoader v-if="saving" variant="spinner" class="h-3.5 w-3.5" />
          <span>{{ saving ? 'Saving...' : 'Save & Apply' }}</span>
        </button>
      </div>
    </div>
  </div>
</template>
