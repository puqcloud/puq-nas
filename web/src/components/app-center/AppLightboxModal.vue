<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { X } from 'lucide-vue-next'

defineProps<{
  url: string | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()
</script>

<template>
  <div v-if="url" class="fixed inset-0 z-50 flex items-center justify-center bg-black/75 p-6" @click="emit('close')">
    <div class="relative max-w-5xl max-h-full" @click.stop>
      <button
        type="button"
        class="absolute -top-3 -right-3 rounded-full bg-black/80 p-1.5 text-white hover:bg-black cursor-pointer"
        @click="emit('close')"
      >
        <X class="h-4 w-4" />
      </button>
      <img :src="url" alt="Screenshot preview" class="max-h-[85vh] rounded-xl border shadow-2xl object-contain" style="border-color: var(--puq-border-strong);" />
    </div>
  </div>
</template>
