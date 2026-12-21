<script setup lang="ts">
import { Loader2 } from 'lucide-vue-next'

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
    class="absolute inset-0 z-40 flex items-center justify-center backdrop-blur-[1px]"
    style="background-color: var(--puq-loader-backdrop);"
    @pointerdown.stop
    @click.stop
  >
    <div
      class="flex items-center gap-2.5 rounded-xl border px-4 py-2.5 text-xs font-medium shadow-lg"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <Loader2 class="h-4 w-4 animate-spin text-[#0077e6]" />
      <span>{{ label }}</span>
    </div>
  </div>
</template>
