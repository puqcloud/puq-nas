<script setup lang="ts">
import { AlertCircle } from 'lucide-vue-next'

defineProps<{
  message: string | null
  items?: string[]
}>()
</script>

<template>
  <div
    v-if="message"
    role="alert"
    class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-700 dark:text-rose-200 space-y-1"
    style="color: inherit;"
  >
    <div class="flex items-start gap-2 text-rose-600 font-medium">
      <AlertCircle class="h-4 w-4 shrink-0 mt-0.5" />
      <span>{{ message }}</span>
    </div>
    <ul v-if="items && items.length > 0" class="list-disc pl-6 text-[11px] text-rose-600/90 space-y-0.5">
      <li v-for="(item, idx) in items" :key="idx">{{ item }}</li>
    </ul>
  </div>
</template>
