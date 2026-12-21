<script setup lang="ts">
import { Sparkles } from 'lucide-vue-next'

defineProps<{
  title: string
  subtitle: string
  milestone: string
}>()
</script>

<template>
  <div class="flex h-full flex-col items-center justify-center bg-slate-900 p-8 text-center">
    <div class="rounded-2xl border border-slate-800 bg-slate-950/70 p-8 max-w-md space-y-3">
      <div class="mx-auto flex h-12 w-12 items-center justify-center rounded-xl bg-sky-500/15 text-sky-400">
        <Sparkles class="h-6 w-6" />
      </div>
      <h2 class="text-base font-semibold text-slate-100">{{ title }}</h2>
      <p class="text-xs text-slate-400">{{ subtitle }}</p>
      <div class="inline-block rounded-lg border border-slate-700 bg-slate-900 px-3 py-1 text-[11px] font-mono text-sky-300">
        Scheduled for {{ milestone }}
      </div>
    </div>
  </div>
</template>
