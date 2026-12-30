<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { ref, watch } from 'vue'
import { AlertTriangle, Trash2, X } from 'lucide-vue-next'

const props = defineProps<{
  open: boolean
  vmUuid?: string
  vmName: string
  loading?: boolean
  storageBroken?: boolean
  storageError?: string
}>()

const emit = defineEmits<{
  (e: 'cancel'): void
  (e: 'confirm', opts: { purgeDisks: boolean; purgeBackups: boolean; force?: boolean }): void
}>()

const purgeDisks = ref(true)
const purgeBackups = ref(false)

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      purgeDisks.value = true
      purgeBackups.value = false
    }
  },
)
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 z-[75] flex items-center justify-center bg-black/65 p-4 backdrop-blur-[1px]"
    @click.self="!loading && emit('cancel')"
  >
    <div
      class="relative w-full max-w-md overflow-hidden rounded-2xl border p-5 shadow-2xl space-y-4 text-xs"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <div class="space-y-4">
      <div class="flex items-start justify-between gap-3">
        <div class="flex items-start gap-3">
          <div class="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-rose-500/15 text-rose-400">
            <Trash2 class="h-4 w-4" />
          </div>
          <div class="space-y-1">
            <h4 class="text-sm font-semibold">Delete Virtual Machine "{{ vmName }}"</h4>
            <p class="leading-relaxed" style="color: var(--puq-text-muted);">
              This will permanently remove the virtual machine configuration, snapshots, and TPM/UEFI state.
            </p>
          </div>
        </div>
        <button
          type="button"
          :disabled="loading"
          class="rounded p-1 hover:opacity-80 disabled:opacity-40 cursor-pointer"
          @click="emit('cancel')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>

      <div
        v-if="storageBroken"
        class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs space-y-1 text-rose-300"
      >
        <div class="flex items-center gap-1.5 font-semibold text-rose-400">
          <AlertTriangle class="h-4 w-4 shrink-0" />
          <span>Backing Storage Crashed / Unavailable</span>
        </div>
        <p class="text-[11px] leading-relaxed" style="color: var(--puq-text-muted);">
          {{ storageError || 'The storage volume hosting this VM is crashed or read-only.' }}
          Force Delete will remove the VM configuration and best-effort clean up remaining files, bypassing protection and running locks.
        </p>
      </div>

      <label
        class="flex items-start gap-2.5 rounded-xl border p-3 cursor-pointer transition"
        :class="purgeDisks ? 'border-rose-500/40 bg-rose-500/10' : 'border-emerald-500/30 bg-emerald-500/10'"
      >
        <input v-model="purgeDisks" type="checkbox" :disabled="loading" class="mt-0.5 accent-rose-500" />
        <div class="space-y-0.5">
          <div class="font-semibold">Delete virtual disks permanently</div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">
            <template v-if="purgeDisks">
              All managed disk image files belonging to "{{ vmName }}" will be deleted from storage.
            </template>
            <template v-else>
              Disk image files will be preserved in your datastore's <span class="font-mono">images/</span> directory so you can attach or reassign them to another VM later.
            </template>
          </div>
        </div>
      </label>

      <label
        class="flex items-start gap-2.5 rounded-xl border p-3 cursor-pointer transition"
        :class="purgeBackups ? 'border-rose-500/40 bg-rose-500/10' : 'border-[var(--puq-border)] bg-[var(--puq-bg-card)]'"
      >
        <input v-model="purgeBackups" type="checkbox" :disabled="loading" class="mt-0.5 accent-rose-500" />
        <div class="space-y-0.5">
          <div class="font-semibold">Delete VM backups</div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">
            <template v-if="purgeBackups">
              All unprotected backup archives of "{{ vmName }}" will be permanently deleted (Protected backups are kept).
            </template>
            <template v-else>
              Backup archives of "{{ vmName }}" will be kept in backup storage.
            </template>
          </div>
        </div>
      </label>

      <div
        v-if="purgeDisks || purgeBackups"
        class="flex items-center gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-300"
      >
        <AlertTriangle class="h-3.5 w-3.5 shrink-0" />
        <span v-if="purgeDisks && purgeBackups">This action cannot be undone. Virtual disks and unprotected backups will be deleted.</span>
        <span v-else-if="purgeDisks">This action cannot be undone. Backups are not affected.</span>
        <span v-else>This action cannot be undone. Unprotected backups will be deleted.</span>
      </div>

      <div class="flex justify-end gap-2 border-t pt-3" style="border-color: var(--puq-border);">
        <button
          type="button"
          :disabled="loading"
          class="rounded-lg border px-3.5 py-1.5 font-medium transition hover:opacity-85 disabled:opacity-40 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          @click="emit('cancel')"
        >
          Cancel
        </button>
        <button
          type="button"
          :disabled="loading"
          class="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 px-4 py-1.5 font-semibold text-white hover:bg-rose-500 disabled:opacity-50 cursor-pointer"
          @click="emit('confirm', { purgeDisks, purgeBackups, force: Boolean(storageBroken) })"
        >
          <span>{{ storageBroken ? 'Force Delete VM' : 'Delete VM' }}</span>
        </button>
      </div>
      </div>
    </div>
  </div>
</template>
