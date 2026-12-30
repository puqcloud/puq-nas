<script setup lang="ts">
import { computed } from 'vue'
import { PowerOff, RefreshCw } from 'lucide-vue-next'
import PuqLogo from './PuqLogo.vue'
import PuqLoader from './PuqLoader.vue'

const props = defineProps<{
  mode: 'restarting' | 'reconnecting' | 'shutting_down' | 'powered_off'
  hostname: string
  remainingSeconds: number
  statusNote: string
}>()

const emit = defineEmits<{ (e: 'check-now'): void }>()

const formattedCountdown = computed(() => {
  const s = Math.max(0, Math.floor(props.remainingSeconds))
  const m = Math.floor(s / 60)
  const rem = s % 60
  return `${String(m).padStart(2, '0')}:${String(rem).padStart(2, '0')}`
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="mode === 'restarting' || mode === 'reconnecting'"
      data-no-modal-drag="true"
      class="fixed inset-0 z-[9999] pointer-events-auto flex flex-col items-center justify-center puq-reboot-wave text-white p-6 text-center select-none"
    >
    <div class="max-w-md space-y-5">
      <PuqLogo variant="lockup" surface="dark" class="h-12 mx-auto" />

      <div v-if="mode === 'restarting'" class="flex flex-col items-center gap-2">
        <PuqLoader variant="float" class="h-16 w-16" />
        <div class="text-6xl font-light tracking-wider tabular-nums">
          {{ formattedCountdown }}
        </div>
      </div>
      <div v-else class="flex items-center justify-center">
        <PuqLoader variant="float" class="h-16 w-16" />
      </div>

      <h1 class="text-2xl font-semibold tracking-tight">
        {{ mode === 'reconnecting' ? `Starting ${hostname} interface...` : `Restarting ${hostname}` }}
      </h1>

      <p class="text-sm text-white/90 leading-relaxed">
        {{
          mode === 'reconnecting'
            ? 'Connection restored. Opening the PUQ-NAS management interface...'
            : 'Please do not turn off the power during this process. Checking connection every second and opening the interface automatically once ready.'
        }}
      </p>

      <div class="inline-flex items-center gap-2 rounded-full bg-white/15 px-4 py-1.5 text-xs font-mono text-white/95 backdrop-blur-sm">
        <PuqLoader variant="spinner" class="h-4 w-4" />
        <span>{{ statusNote }}</span>
      </div>
    </div>
  </div>

  <div
    v-else-if="mode === 'shutting_down'"
    data-no-modal-drag="true"
    class="fixed inset-0 z-[9999] pointer-events-auto flex items-center justify-center puq-wallpaper p-6 select-none"
  >
    <div
      class="w-full max-w-sm rounded-2xl border p-7 text-center shadow-2xl space-y-4"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <PuqLogo variant="lockup" surface="auto" class="h-10 mx-auto" />
      <PuqLoader variant="float" class="h-14 w-14 mx-auto" />
      <h2 class="text-base font-semibold">{{ hostname }} will soon power off.</h2>
      <p class="text-xs" style="color: var(--puq-text-muted);">{{ statusNote }}</p>
    </div>
  </div>

  <div
    v-else
    data-no-modal-drag="true"
    class="fixed inset-0 z-[9999] pointer-events-auto flex items-center justify-center puq-wallpaper p-6 select-none"
  >
    <div
      class="w-full max-w-md rounded-2xl border p-8 text-center shadow-2xl space-y-5"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <PuqLogo variant="lockup" surface="auto" class="h-10 mx-auto" />
      <div class="mx-auto flex h-14 w-14 items-center justify-center rounded-full bg-rose-500/15 text-rose-600">
        <PowerOff class="h-7 w-7" />
      </div>
      <div class="space-y-2">
        <h2 class="text-lg font-semibold">{{ hostname }} is powered off</h2>
        <p class="text-xs leading-relaxed" style="color: var(--puq-text-muted);">
          The system has completed shutdown and the web interface is unavailable. Power the server back on to resume access; this page will reconnect automatically when available.
        </p>
      </div>
      <div class="flex items-center justify-center gap-3 pt-1">
        <button
          type="button"
          class="inline-flex items-center gap-2 rounded-full bg-[#0077e6] px-5 py-2 text-xs font-semibold text-white hover:bg-[#0066cc] transition cursor-pointer"
          @click="emit('check-now')"
        >
          <RefreshCw class="h-3.5 w-3.5" />
          <span>Check Connection</span>
        </button>
      </div>
    </div>
  </div>
  </Teleport>
</template>
