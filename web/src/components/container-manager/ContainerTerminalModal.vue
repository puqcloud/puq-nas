<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { Terminal, Plus, X, Trash2, RotateCw } from 'lucide-vue-next'
import XtermConsole from '../XtermConsole.vue'

interface TermTab {
  id: string
  title: string
  wsUrl: string
  connected: boolean
}

const props = defineProps<{
  containerId: string
  containerName: string
}>()

const emit = defineEmits<{
  close: []
}>()

const tabs = ref<TermTab[]>([])
const activeTabId = ref('')
const customCmd = ref('')
const showCustomPrompt = ref(false)
const termRefs = ref<Record<string, InstanceType<typeof XtermConsole> | null>>({})

function buildWsUrl(shell: string): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${window.location.host}/api/v1/docker/containers/${encodeURIComponent(props.containerId)}/terminal?shell=${encodeURIComponent(shell)}`
}

function createTab(shell = '/bin/sh', title?: string) {
  const id = 'tab-' + Math.random().toString(36).slice(2, 8)
  tabs.value.push({
    id,
    title: title || (shell === '/bin/bash' ? 'bash' : shell === '/bin/sh' ? 'sh' : shell),
    wsUrl: buildWsUrl(shell),
    connected: false,
  })
  activeTabId.value = id
}

function sendHotKey(code: string) {
  const inst = termRefs.value[activeTabId.value]
  inst?.sendInput(code)
}

function reconnectActive() {
  const inst = termRefs.value[activeTabId.value]
  inst?.reconnect()
}

function closeTab(id: string) {
  const idx = tabs.value.findIndex((t) => t.id === id)
  if (idx === -1) return
  delete termRefs.value[id]
  tabs.value.splice(idx, 1)
  if (tabs.value.length > 0 && activeTabId.value === id) {
    activeTabId.value = tabs.value[0].id
  } else if (tabs.value.length === 0) {
    emit('close')
  }
}

onMounted(() => {
  createTab('/bin/sh', 'sh')
})
</script>

<template>
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4" @click.self="emit('close')">
    <div class="w-full max-w-5xl h-[80vh] rounded-2xl border shadow-2xl flex flex-col overflow-hidden"
      style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;">
      <div class="flex items-center justify-between px-4 py-2.5 border-b border-slate-800 bg-slate-900/90">
        <div class="flex items-center gap-2 text-xs font-semibold">
          <Terminal class="w-4 h-4 text-sky-400" />
          <span>Terminal · {{ containerName }}</span>
        </div>
        <div class="flex items-center gap-1.5">
          <button type="button" class="px-2 py-1 rounded bg-slate-800 hover:bg-slate-700 text-[11px] cursor-pointer" @click="sendHotKey('\x03')">Ctrl+C</button>
          <button type="button" class="px-2 py-1 rounded bg-slate-800 hover:bg-slate-700 text-[11px] cursor-pointer" @click="sendHotKey('\x04')">Ctrl+D</button>
          <button type="button" class="px-2 py-1 rounded bg-slate-800 hover:bg-slate-700 text-[11px] cursor-pointer" @click="sendHotKey('\x0c')">Ctrl+L</button>
          <button type="button" class="flex items-center gap-1 px-2 py-1 rounded bg-sky-600/20 border border-sky-500/40 text-sky-300 hover:bg-sky-600/30 text-[11px] cursor-pointer" @click="reconnectActive">
            <RotateCw class="w-3 h-3" /> Reconnect
          </button>
          <button type="button" class="ml-2 text-slate-400 hover:text-white cursor-pointer" @click="emit('close')">
            <X class="w-4 h-4" />
          </button>
        </div>
      </div>

      <div class="flex items-center gap-1 px-3 py-1.5 border-b border-slate-800 bg-slate-900/60 overflow-x-auto text-xs">
        <div
          v-for="t in tabs"
          :key="t.id"
          class="flex items-center gap-1.5 px-2.5 py-1 rounded-lg cursor-pointer transition"
          :class="activeTabId === t.id ? 'bg-sky-600/25 text-sky-300 border border-sky-500/40' : 'text-slate-400 hover:bg-slate-800'"
          @click="activeTabId = t.id"
        >
          <span class="w-1.5 h-1.5 rounded-full" :class="t.connected ? 'bg-emerald-400' : 'bg-slate-500'" />
          <span>{{ t.title }}</span>
          <Trash2 class="w-3 h-3 hover:text-rose-400" @click.stop="closeTab(t.id)" />
        </div>
        <button type="button" class="flex items-center gap-1 px-2 py-1 rounded-lg text-slate-300 hover:bg-slate-800 cursor-pointer" @click="createTab('/bin/sh', 'sh')">
          <Plus class="w-3.5 h-3.5" />
          <span>sh</span>
        </button>
        <button type="button" class="flex items-center gap-1 px-2 py-1 rounded-lg text-slate-300 hover:bg-slate-800 cursor-pointer" @click="createTab('/bin/bash', 'bash')">
          <Plus class="w-3.5 h-3.5" />
          <span>bash</span>
        </button>
        <button type="button" class="px-2 py-1 rounded-lg text-slate-300 hover:bg-slate-800 cursor-pointer" @click="showCustomPrompt = !showCustomPrompt">
          Custom
        </button>
      </div>

      <div v-if="showCustomPrompt" class="flex items-center gap-2 px-3 py-2 bg-slate-900 border-b border-slate-800 text-xs">
        <input v-model="customCmd" type="text" placeholder="/bin/ash or python3" class="flex-1 rounded bg-slate-950 border border-slate-700 px-2.5 py-1 font-mono" />
        <button type="button" class="px-3 py-1 rounded bg-sky-600 text-white cursor-pointer" @click="createTab(customCmd || '/bin/sh', customCmd || 'cmd'); showCustomPrompt = false">
          Launch
        </button>
      </div>

      <div class="relative flex-1 min-h-0">
        <div
          v-for="t in tabs"
          :key="t.id"
          v-show="activeTabId === t.id"
          class="absolute inset-0"
        >
          <XtermConsole
            :ref="(el) => { if (el) termRefs[t.id] = el as InstanceType<typeof XtermConsole> }"
            :ws-url="t.wsUrl"
            :active="activeTabId === t.id"
            @status-change="(v) => (t.connected = v)"
          />
        </div>
      </div>
    </div>
  </div>
</template>
