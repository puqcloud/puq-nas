<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { onBeforeUnmount, onMounted } from 'vue'
import { X } from 'lucide-vue-next'
import WindowLoaderOverlay from '../WindowLoaderOverlay.vue'

const props = withDefaults(
  defineProps<{
    open: boolean
    title?: string
    subtitle?: string
    busy?: boolean
    busyLabel?: string
    maxWidth?: string
    zIndex?: string
    closeOnBackdrop?: boolean
  }>(),
  {
    title: '',
    subtitle: '',
    busy: false,
    busyLabel: 'Saving...',
    maxWidth: 'max-w-lg',
    zIndex: 'z-[75]',
    closeOnBackdrop: true,
  },
)

const emit = defineEmits<{
  (e: 'close'): void
}>()

function handleBackdropClick() {
  if (!props.busy && props.closeOnBackdrop) {
    emit('close')
  }
}

function handleKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && props.open && !props.busy) {
    emit('close')
  }
}

onMounted(() => window.addEventListener('keydown', handleKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', handleKeydown))
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 flex items-center justify-center p-4 puq-modal-backdrop"
    :class="zIndex"
    @click.self="handleBackdropClick"
  >
    <div
      class="relative w-full overflow-hidden puq-modal-card"
      :class="maxWidth"
    >
      <WindowLoaderOverlay :loading="busy" :label="busyLabel" />

      <div :inert="busy">
        <div
          v-if="title || $slots.header"
          class="flex items-start justify-between gap-3 border-b px-5 py-3.5"
          style="border-color: var(--puq-border);"
        >
          <slot name="header">
            <div class="min-w-0">
              <h4 class="text-sm font-semibold truncate">{{ title }}</h4>
              <p v-if="subtitle" class="mt-0.5 text-[11px]" style="color: var(--puq-text-muted);">
                {{ subtitle }}
              </p>
            </div>
          </slot>
          <button
            type="button"
            :disabled="busy"
            class="rounded-lg p-1 transition hover:opacity-80 disabled:opacity-40 cursor-pointer"
            style="color: var(--puq-text-muted);"
            @click="!busy && emit('close')"
          >
            <X class="h-4 w-4" />
          </button>
        </div>

        <div class="p-5">
          <slot />
        </div>

        <div
          v-if="$slots.footer"
          class="flex items-center justify-end gap-2 border-t px-5 py-3.5"
          style="border-color: var(--puq-border);"
        >
          <slot name="footer" />
        </div>
      </div>
    </div>
  </div>
</template>
