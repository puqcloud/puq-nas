<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { AlertTriangle, CheckCircle2, Info, X, XCircle } from 'lucide-vue-next'
import { useToastStore } from '../desktop/useToastStore'

const { toasts, dismissToast } = useToastStore()

function handleAction(id: string, cb?: () => void) {
  dismissToast(id)
  cb?.()
}
</script>

<template>
  <div
    class="fixed bottom-4 right-4 z-[120] flex flex-col-reverse gap-2.5 w-80 max-w-[calc(100vw-2rem)] pointer-events-none"
  >
    <TransitionGroup name="puq-toast">
      <div
        v-for="t in toasts"
        :key="t.id"
        class="pointer-events-auto flex items-start gap-2.5 rounded-xl border px-3.5 py-3 shadow-2xl text-xs backdrop-blur-md"
        style="
          background-color: var(--puq-bg-window);
          border-color: var(--puq-border-strong);
          color: var(--puq-text);
        "
      >
        <XCircle
          v-if="t.kind === 'error'"
          class="h-4 w-4 shrink-0 text-rose-500 mt-0.5"
        />
        <AlertTriangle
          v-else-if="t.kind === 'warning'"
          class="h-4 w-4 shrink-0 text-amber-500 mt-0.5"
        />
        <Info
          v-else-if="t.kind === 'info'"
          class="h-4 w-4 shrink-0 text-[#0077e6] mt-0.5"
        />
        <CheckCircle2
          v-else
          class="h-4 w-4 shrink-0 text-emerald-500 mt-0.5"
        />

        <div class="min-w-0 flex-1 space-y-0.5">
          <div v-if="t.title" class="font-semibold truncate">{{ t.title }}</div>
          <div class="text-[11px] leading-snug break-words" style="color: var(--puq-text-muted);">
            {{ t.message }}
          </div>
          <button
            v-if="t.actionLabel && t.onAction"
            type="button"
            class="mt-1 inline-flex items-center text-[11px] font-semibold text-[#0077e6] hover:underline cursor-pointer"
            @click="handleAction(t.id, t.onAction)"
          >
            {{ t.actionLabel }}
          </button>
        </div>

        <button
          type="button"
          title="Dismiss"
          class="rounded p-0.5 hover:bg-black/10 transition cursor-pointer shrink-0"
          style="color: var(--puq-text-muted);"
          @click="dismissToast(t.id)"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    </TransitionGroup>
  </div>
</template>

<style scoped>
.puq-toast-enter-active,
.puq-toast-leave-active {
  transition: all 0.2s ease;
}
.puq-toast-enter-from,
.puq-toast-leave-to {
  opacity: 0;
  transform: translateY(10px) scale(0.97);
}
</style>
