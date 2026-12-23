<script setup lang="ts">
import { computed, ref } from 'vue'
import { Terminal as TerminalIcon, RotateCw } from 'lucide-vue-next'
import XtermConsole from '../components/XtermConsole.vue'

defineProps<{
  isAdmin?: boolean
  username?: string
}>()

const connected = ref(false)
const termRef = ref<InstanceType<typeof XtermConsole> | null>(null)

const wsUrl = computed(() => {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${window.location.host}/api/v1/system/terminal`
})
</script>

<template>
  <div class="flex h-full w-full flex-col overflow-hidden bg-[#0b1120] text-slate-200">
    <div class="flex items-center justify-between px-3 py-2 border-b border-slate-800 bg-slate-900/90 text-xs shrink-0">
      <div class="flex items-center gap-2 font-semibold">
        <TerminalIcon class="w-4 h-4 text-sky-400" />
        <span>PUQ-NAS Host Shell ({{ username || 'user' }})</span>
        <span v-if="isAdmin" class="px-1.5 py-0.5 rounded bg-amber-500/20 text-amber-300 text-[10px] font-mono">sudo</span>
        <span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[10px]" :class="connected ? 'bg-emerald-500/20 text-emerald-300' : 'bg-slate-700 text-slate-300'">
          <span class="w-1.5 h-1.5 rounded-full" :class="connected ? 'bg-emerald-400' : 'bg-slate-400'" />
          {{ connected ? 'Connected' : 'Disconnected' }}
        </span>
      </div>
      <div class="flex items-center gap-1.5">
        <button type="button" class="px-2 py-1 rounded bg-slate-800 hover:bg-slate-700 text-[11px] cursor-pointer" @click="termRef?.sendInput('\x03')">Ctrl+C</button>
        <button type="button" class="px-2 py-1 rounded bg-slate-800 hover:bg-slate-700 text-[11px] cursor-pointer" @click="termRef?.sendInput('\x04')">Ctrl+D</button>
        <button type="button" class="px-2 py-1 rounded bg-slate-800 hover:bg-slate-700 text-[11px] cursor-pointer" @click="termRef?.sendInput('\x0c')">Ctrl+L</button>
        <button type="button" class="flex items-center gap-1 px-2.5 py-1 rounded bg-sky-600/20 border border-sky-500/40 text-sky-300 hover:bg-sky-600/30 text-[11px] cursor-pointer" @click="termRef?.reconnect()">
          <RotateCw class="w-3 h-3" /> Reconnect
        </button>
      </div>
    </div>
    <div class="flex-1 min-h-0">
      <XtermConsole ref="termRef" :ws-url="wsUrl" :active="true" @status-change="(v) => (connected = v)" />
    </div>
  </div>
</template>
