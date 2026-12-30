<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { CheckCircle2, ChevronDown, ChevronRight, RefreshCw, Trash2, XCircle } from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import PuqConfirmModal from './PuqConfirmModal.vue'
import { useVMTaskStore } from '../desktop/useVMTaskStore'
import type { VMOperation } from '../desktop/vmmTypes'

const emit = defineEmits<{ (e: 'close'): void }>()

const vmTaskStore = useVMTaskStore()
const filter = ref<'all' | 'active' | 'completed' | 'failed'>('all')
const expanded = ref<Record<string, boolean>>({})
const refreshing = ref(false)
const clearingBusy = ref(false)
const confirmClearOpen = ref(false)
const removeTarget = ref<VMOperation | null>(null)
const busyIds = ref<Record<string, boolean>>({})

const filteredOps = computed(() => {
  const list = vmTaskStore.state.operations
  if (filter.value === 'active') return list.filter((o) => o.status === 'running' || o.status === 'queued')
  if (filter.value === 'completed') return list.filter((o) => o.status === 'completed')
  if (filter.value === 'failed') return list.filter((o) => o.status === 'failed' || o.status === 'cancelled')
  return list
})

const hasCompleted = computed(() =>
  vmTaskStore.state.operations.some((o) => o.status !== 'running' && o.status !== 'queued'),
)

function toggleExpand(id: string) {
  expanded.value[id] = !expanded.value[id]
}

async function handleRefresh() {
  if (refreshing.value) return
  refreshing.value = true
  try {
    await vmTaskStore.refreshOperations()
  } finally {
    refreshing.value = false
  }
}

async function handleCancel(id: string) {
  if (busyIds.value[id]) return
  busyIds.value = { ...busyIds.value, [id]: true }
  try {
    await vmTaskStore.cancelOperation(id)
  } finally {
    const next = { ...busyIds.value }
    delete next[id]
    busyIds.value = next
  }
}

async function handleConfirmRemove() {
  if (!removeTarget.value) return
  const id = removeTarget.value.id
  busyIds.value = { ...busyIds.value, [id]: true }
  try {
    await vmTaskStore.deleteOperation(id)
    removeTarget.value = null
  } finally {
    const next = { ...busyIds.value }
    delete next[id]
    busyIds.value = next
  }
}

async function handleConfirmClearCompleted() {
  if (clearingBusy.value) return
  clearingBusy.value = true
  try {
    await vmTaskStore.clearCompleted()
    confirmClearOpen.value = false
  } finally {
    clearingBusy.value = false
  }
}

function statusPillClass(status: string): string {
  switch (status) {
    case 'running':
      return 'bg-sky-500/20 text-sky-400 border-sky-500/40'
    case 'queued':
      return 'bg-amber-500/20 text-amber-400 border-amber-500/40'
    case 'completed':
      return 'bg-emerald-500/20 text-emerald-400 border-emerald-500/40'
    case 'cancelled':
      return 'bg-amber-500/20 text-amber-400 border-amber-500/40'
    default:
      return 'bg-rose-500/20 text-rose-400 border-rose-500/40'
  }
}
</script>

<template>
  <div
    class="flex h-full flex-col text-xs"
    style="background-color: var(--puq-bg-window); color: var(--puq-text);"
  >
    <div
      class="flex flex-wrap items-center justify-between gap-2 border-b px-3 py-2"
      style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
    >
      <div class="flex items-center gap-1">
        <button
          v-for="tab in (['all', 'active', 'completed', 'failed'] as const)"
          :key="tab"
          type="button"
          class="rounded-md px-2.5 py-1 text-[11px] font-medium capitalize transition cursor-pointer"
          :class="filter === tab ? 'bg-[#0077e6] text-white' : 'hover:opacity-80'"
          :style="filter !== tab ? { backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text-muted)' } : undefined"
          @click="filter = tab"
        >
          {{ tab }}
        </button>
      </div>
      <div class="flex items-center gap-1.5">
        <button
          type="button"
          :disabled="refreshing"
          class="inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[11px] hover:opacity-90 disabled:opacity-50 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="handleRefresh"
        >
          <PuqLoader v-if="refreshing" variant="spinner" size="xs" />
          <RefreshCw v-else class="h-3.5 w-3.5" />
          <span>{{ refreshing ? 'Refreshing...' : 'Refresh' }}</span>
        </button>
        <button
          type="button"
          :disabled="!hasCompleted || clearingBusy"
          class="inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[11px] hover:opacity-90 disabled:opacity-40 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="confirmClearOpen = true"
        >
          <PuqLoader v-if="clearingBusy" variant="spinner" size="xs" />
          <Trash2 v-else class="h-3.5 w-3.5" />
          <span>Clear Completed</span>
        </button>
      </div>
    </div>

    <div class="flex-1 overflow-y-auto p-3 space-y-2">
      <div
        v-if="filteredOps.length === 0"
        class="rounded-lg border p-6 text-center text-xs"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-card); color: var(--puq-text-muted);"
      >
        No VM background tasks in this view.
      </div>

      <div
        v-for="op in filteredOps"
        :key="op.id"
        class="rounded-lg border p-2.5 space-y-1.5"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-1.5 min-w-0">
            <button type="button" class="p-0.5 cursor-pointer" @click="toggleExpand(op.id)">
              <ChevronDown v-if="expanded[op.id]" class="h-3.5 w-3.5" />
              <ChevronRight v-else class="h-3.5 w-3.5" />
            </button>
            <PuqLoader v-if="op.status === 'running' || op.status === 'queued'" variant="spinner" size="xs" />
            <span class="font-semibold truncate">{{ op.title }}</span>
            <span
              v-if="op.vm_name"
              class="rounded px-1.5 py-0.5 font-mono text-[10px]"
              style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
            >
              {{ op.vm_name }}
            </span>
            <span
              v-if="op.storage_id"
              class="rounded px-1.5 py-0.5 font-mono text-[10px]"
              style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
            >
              {{ vmTaskStore.storageNameById(op.storage_id) }}
            </span>
          </div>
          <div class="flex items-center gap-1.5 shrink-0">
            <span class="rounded border px-1.5 py-0.5 text-[10px] font-semibold uppercase" :class="statusPillClass(op.status)">
              {{ op.status }}
            </span>
            <a
              :href="`/api/v1/vms/operations/${encodeURIComponent(op.id)}/bundle`"
              download
              class="rounded border px-1.5 py-0.5 text-[10px] font-medium hover:opacity-80"
              style="border-color: var(--puq-border); color: var(--puq-text-muted);"
              title="Download diagnostic bundle (.tar.gz)"
            >
              Bundle
            </a>
            <button
              v-if="op.can_cancel && (op.status === 'running' || op.status === 'queued')"
              type="button"
              :disabled="Boolean(busyIds[op.id])"
              class="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/15 px-2 py-0.5 text-[10px] font-medium text-rose-400 hover:bg-rose-500/25 disabled:opacity-50 cursor-pointer"
              @click="handleCancel(op.id)"
            >
              <PuqLoader v-if="busyIds[op.id]" variant="spinner" size="xs" />
              <XCircle v-else class="h-3 w-3" />
              <span>{{ busyIds[op.id] ? 'Cancelling...' : 'Cancel' }}</span>
            </button>
            <button
              v-else-if="op.status !== 'running' && op.status !== 'queued'"
              type="button"
              :disabled="Boolean(busyIds[op.id])"
              class="rounded p-1 transition hover:opacity-80 disabled:opacity-50 cursor-pointer"
              style="color: var(--puq-text-muted);"
              title="Remove task from history"
              @click="removeTarget = op"
            >
              <PuqLoader v-if="busyIds[op.id]" variant="spinner" size="xs" />
              <XCircle v-else class="h-3.5 w-3.5" />
            </button>
          </div>
        </div>

        <div class="flex items-center justify-between text-[11px]" style="color: var(--puq-text-muted);">
          <span class="truncate">{{ op.phase || op.result_summary || op.error || op.action }}</span>
          <span class="font-mono">{{ Math.round(op.percent || 0) }}%</span>
        </div>

        <div class="flex items-center gap-2">
          <PuqLoader v-if="op.status === 'running' || op.status === 'queued'" variant="wave" class="h-3.5 w-3.5" />
          <div class="h-1.5 flex-1 overflow-hidden rounded-full" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full transition-all duration-300"
              :class="op.status === 'failed' ? 'bg-rose-500' : op.status === 'completed' ? 'bg-emerald-500' : 'bg-[#0077e6]'"
              :style="{ width: `${Math.min(100, Math.max(0, op.percent || 0))}%` }"
            />
          </div>
        </div>

        <div v-if="op.error" class="text-[11px] text-rose-400 font-mono">
          {{ op.error }}
        </div>
        <div v-else-if="op.result_summary" class="flex items-center gap-1 text-[11px] text-emerald-400">
          <CheckCircle2 class="h-3.5 w-3.5 shrink-0" />
          <span>{{ op.result_summary }}</span>
        </div>

        <div
          v-if="expanded[op.id] && op.lines && op.lines.length > 0"
          class="max-h-36 overflow-y-auto rounded border p-2 font-mono text-[10px] leading-relaxed"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-input);"
        >
          <div v-for="(line, i) in op.lines" :key="i">{{ line }}</div>
        </div>
      </div>
    </div>

    <PuqConfirmModal
      :open="confirmClearOpen"
      title="Clear Completed Tasks"
      message="Remove all completed, failed, and cancelled tasks from the VM Task Monitor history?"
      confirm-label="Clear Completed"
      :loading="clearingBusy"
      @cancel="confirmClearOpen = false"
      @confirm="handleConfirmClearCompleted"
    />

    <PuqConfirmModal
      :open="Boolean(removeTarget)"
      title="Remove Task Entry"
      :message="`Remove '${removeTarget?.title || ''}' from task history?`"
      confirm-label="Remove"
      :loading="Boolean(removeTarget && busyIds[removeTarget.id])"
      @cancel="removeTarget = null"
      @confirm="handleConfirmRemove"
    />
  </div>
</template>
