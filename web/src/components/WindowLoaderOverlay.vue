<script setup lang="ts">
import PuqLoader from './PuqLoader.vue'

withDefaults(
  defineProps<{
    loading: boolean
    label?: string
  }>(),
  {
    label: 'Loading...',
  },
)
</script>

<template>
  <div
    v-if="loading"
    role="status"
    aria-live="polite"
    class="absolute inset-0 z-[60] flex items-center justify-center backdrop-blur-[1px]"
    style="background-color: var(--puq-loader-backdrop);"
    @pointerdown.stop
    @click.stop
    @keydown.stop
  >
    <div
      class="flex items-center gap-3 rounded-2xl border px-5 py-3.5 text-xs font-medium shadow-xl"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <PuqLoader variant="float" class="h-10 w-10" />
      <span>{{ label }}</span>
    </div>
  </div>
</template>
