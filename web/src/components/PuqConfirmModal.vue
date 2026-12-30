<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'
import { AlertTriangle, Trash2, X } from 'lucide-vue-next'
import PuqLoader from './PuqLoader.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'

const props = withDefaults(
  defineProps<{
    open: boolean
    title: string
    message: string
    confirmLabel?: string
    cancelLabel?: string
    variant?: 'danger' | 'warning' | 'primary'
    loading?: boolean
    disabled?: boolean
    defaultCancel?: boolean
  }>(),
  {
    confirmLabel: 'Confirm',
    cancelLabel: 'Cancel',
    variant: 'danger',
    loading: false,
    disabled: false,
    defaultCancel: false,
  },
)

const cancelBtnRef = ref<HTMLButtonElement | null>(null)

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen && props.defaultCancel) {
      void nextTick(() => cancelBtnRef.value?.focus())
    }
  },
)

const emit = defineEmits<{
  (e: 'confirm'): void
  (e: 'cancel'): void
}>()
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
      <WindowLoaderOverlay :loading="Boolean(loading)" label="Applying..." />
      <div :inert="Boolean(loading)" class="space-y-4">
      <div class="flex items-start justify-between gap-3">
        <div class="flex items-start gap-3">
          <div
            class="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl"
            :class="
              variant === 'danger'
                ? 'bg-rose-500/15 text-rose-400'
                : variant === 'warning'
                  ? 'bg-amber-500/15 text-amber-400'
                  : 'bg-[#0077e6]/15 text-[#0077e6]'
            "
          >
            <Trash2 v-if="variant === 'danger'" class="h-4 w-4" />
            <AlertTriangle v-else class="h-4 w-4" />
          </div>
          <div class="space-y-1">
            <h4 class="text-sm font-semibold">{{ title }}</h4>
            <p class="leading-relaxed" style="color: var(--puq-text-muted);">{{ message }}</p>
          </div>
        </div>
        <button
          ref="cancelBtnRef"
          type="button"
          :disabled="loading"
          class="rounded p-1 hover:opacity-80 disabled:opacity-40 cursor-pointer"
          @click="emit('cancel')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>

      <slot />

      <div class="flex justify-end gap-2 border-t pt-3" style="border-color: var(--puq-border);">
        <button
          ref="cancelBtnRef"
          type="button"
          :disabled="loading"
          class="rounded-lg border px-3.5 py-1.5 font-medium transition hover:opacity-85 disabled:opacity-40 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          @click="emit('cancel')"
        >
          {{ cancelLabel }}
        </button>
        <button
          type="button"
          :disabled="loading || disabled"
          class="inline-flex items-center gap-1.5 rounded-lg px-4 py-1.5 font-semibold text-white transition disabled:opacity-50 cursor-pointer"
          :class="
            variant === 'danger'
              ? 'bg-rose-600 hover:bg-rose-500'
              : variant === 'warning'
                ? 'bg-amber-600 hover:bg-amber-500'
                : 'bg-[#0077e6] hover:bg-[#0066cc]'
          "
          @click="emit('confirm')"
        >
          <PuqLoader v-if="loading" variant="spinner" size="xs" />
          <span>{{ confirmLabel }}</span>
        </button>
      </div>
      </div>
    </div>
  </div>
</template>
