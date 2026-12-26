<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import RFB from '@novnc/novnc'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { Maximize2, Minimize2, Settings, Keyboard, ExternalLink, TerminalSquare, Monitor } from 'lucide-vue-next'

const props = withDefaults(
  defineProps<{
    vmUuid: string
    vmName: string
    standalone?: boolean
    hasSerial?: boolean
  }>(),
  {
    standalone: false,
    hasSerial: false,
  }
)

const containerRef = ref<HTMLElement | null>(null)
const vncCanvasRef = ref<HTMLElement | null>(null)
const serialRef = ref<HTMLElement | null>(null)

const consoleKind = ref<'vnc' | 'serial'>('vnc')
const statusText = ref<'connecting' | 'connected' | 'disconnected' | 'error'>('connecting')
const errorMsg = ref('')
const dockOpen = ref(false)
const activeSubPanel = ref<'none' | 'keys' | 'settings'>('none')
const isFullscreen = ref(false)
const scaleMode = ref<'local' | 'remote' | 'none'>('local')
const viewOnly = ref(false)
const clipboardText = ref('')

let rfb: RFB | null = null
let term: Terminal | null = null
let fitAddon: FitAddon | null = null
let serialWS: WebSocket | null = null

const wsBase = computed(() => {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${window.location.host}`
})

function connectVNC() {
  disconnectVNC()
  if (!vncCanvasRef.value) return
  statusText.value = 'connecting'
  errorMsg.value = ''
  try {
    const url = `${wsBase.value}/api/v1/vms/${encodeURIComponent(props.vmUuid)}/console/ws`
    rfb = new RFB(vncCanvasRef.value, url, { wsProtocols: ['binary'] })
    applyScaleSettings()
    rfb.viewOnly = viewOnly.value
    rfb.focusOnClick = true
    rfb.addEventListener('connect', () => {
      statusText.value = 'connected'
    })
    rfb.addEventListener('disconnect', (e: any) => {
      statusText.value = e?.detail?.clean ? 'disconnected' : 'error'
      if (!e?.detail?.clean) {
        errorMsg.value = 'VNC connection lost.'
      }
    })
  } catch (e: any) {
    statusText.value = 'error'
    errorMsg.value = e?.message || 'Failed to connect VNC.'
  }
}

function disconnectVNC() {
  if (rfb) {
    try {
      rfb.disconnect()
    } catch {}
    rfb = null
  }
}

function applyScaleSettings() {
  if (!rfb) return
  if (scaleMode.value === 'local') {
    rfb.scaleViewport = true
    rfb.resizeSession = false
  } else if (scaleMode.value === 'remote') {
    rfb.scaleViewport = false
    rfb.resizeSession = true
  } else {
    rfb.scaleViewport = false
    rfb.resizeSession = false
  }
}

watch(scaleMode, applyScaleSettings)
watch(viewOnly, (v) => {
  if (rfb) rfb.viewOnly = v
})

function connectSerial() {
  disconnectSerial()
  if (!serialRef.value) return
  term = new Terminal({ cursorBlink: true, fontSize: 13, theme: { background: '#1e1e1e' } })
  fitAddon = new FitAddon()
  term.loadAddon(fitAddon)
  term.open(serialRef.value)
  fitAddon.fit()
  serialWS = new WebSocket(`${wsBase.value}/api/v1/vms/${encodeURIComponent(props.vmUuid)}/serial/ws`)
  serialWS.onmessage = (ev) => {
    if (typeof ev.data === 'string') {
      term?.write(ev.data)
    } else if (ev.data instanceof Blob) {
      ev.data.text().then((t) => term?.write(t))
    }
  }
  term.onData((data) => {
    if (serialWS?.readyState === WebSocket.OPEN) {
      serialWS.send(data)
    }
  })
}

function disconnectSerial() {
  if (serialWS) {
    try {
      serialWS.close()
    } catch {}
    serialWS = null
  }
  if (term) {
    term.dispose()
    term = null
  }
}

watch(consoleKind, (next) => {
  if (next === 'vnc') {
    disconnectSerial()
    setTimeout(connectVNC, 50)
  } else {
    disconnectVNC()
    setTimeout(connectSerial, 50)
  }
})

watch(() => props.vmUuid, () => {
  if (consoleKind.value === 'vnc') connectVNC()
  else connectSerial()
})

function sendCtrlAltDel() {
  rfb?.sendCtrlAltDel()
  activeSubPanel.value = 'none'
}

function sendSingleKey(keysym: number) {
  rfb?.sendKey(keysym, null, true)
  rfb?.sendKey(keysym, null, false)
  activeSubPanel.value = 'none'
}

function pasteClipboard() {
  if (clipboardText.value && rfb) {
    rfb.clipboardPasteFrom(clipboardText.value)
  }
}

function toggleFullscreen() {
  if (!containerRef.value) return
  if (!document.fullscreenElement) {
    containerRef.value.requestFullscreen().catch(() => {})
    isFullscreen.value = true
  } else {
    document.exitFullscreen().catch(() => {})
    isFullscreen.value = false
  }
}

function openStandaloneTab() {
  const url = `/?novnc=${encodeURIComponent(props.vmUuid)}&title=${encodeURIComponent(props.vmName)}`
  window.open(url, '_blank', 'noopener')
}

onMounted(() => {
  connectVNC()
})

onBeforeUnmount(() => {
  disconnectVNC()
  disconnectSerial()
})
</script>

<template>
  <div ref="containerRef" class="relative w-full h-full min-h-[380px] bg-[#282828] text-white select-none overflow-hidden flex flex-col">
    <div v-if="!standalone" class="flex items-center justify-between px-3 py-1.5 bg-[#1f242b] border-b border-white/10 text-xs">
      <div class="flex items-center gap-2">
        <span class="font-semibold text-white">{{ vmName }}</span>
        <span
          class="px-2 py-0.5 rounded-full text-[11px]"
          :class="statusText === 'connected' ? 'bg-emerald-500/20 text-emerald-300' : statusText === 'connecting' ? 'bg-amber-500/20 text-amber-300' : 'bg-rose-500/20 text-rose-300'"
        >
          {{ statusText }}
        </span>
      </div>
      <div class="flex items-center gap-1.5">
        <button
          type="button"
          class="px-2 py-1 rounded text-xs flex items-center gap-1"
          :class="consoleKind === 'vnc' ? 'bg-blue-600 text-white' : 'bg-white/10 text-slate-300 hover:bg-white/20'"
          @click="consoleKind = 'vnc'"
        >
          <Monitor class="w-3.5 h-3.5" /> noVNC
        </button>
        <button
          v-if="hasSerial"
          type="button"
          class="px-2 py-1 rounded text-xs flex items-center gap-1"
          :class="consoleKind === 'serial' ? 'bg-blue-600 text-white' : 'bg-white/10 text-slate-300 hover:bg-white/20'"
          @click="consoleKind = 'serial'"
        >
          <TerminalSquare class="w-3.5 h-3.5" /> Serial
        </button>
        <button
          type="button"
          class="px-2 py-1 rounded bg-white/10 hover:bg-white/20 text-xs flex items-center gap-1"
          title="Open console in a new browser tab"
          @click="openStandaloneTab"
        >
          <ExternalLink class="w-3.5 h-3.5" /> Pop out
        </button>
      </div>
    </div>

    <div class="relative flex-1 w-full h-full flex items-center justify-center overflow-hidden">
      <div v-show="consoleKind === 'vnc'" ref="vncCanvasRef" class="w-full h-full flex items-center justify-center" />
      <div v-show="consoleKind === 'serial'" ref="serialRef" class="w-full h-full p-2" />

      <div v-if="consoleKind === 'vnc' && statusText !== 'connected'" class="absolute inset-0 pointer-events-none flex items-center justify-center">
        <div class="px-4 py-2 rounded-lg bg-black/70 text-xs text-slate-200">
          {{ errorMsg || (statusText === 'connecting' ? 'Connecting to VM console...' : 'Console disconnected') }}
        </div>
      </div>

      <!-- Floating collapsible left dock matching ref-647 & ref-648 -->
      <div v-if="consoleKind === 'vnc'" class="absolute left-0 top-1/2 -translate-y-1/2 z-30 flex items-center">
        <div
          v-if="dockOpen"
          class="flex flex-col items-center gap-2 py-2.5 px-1.5 bg-[#5b6f82]/95 rounded-r-xl shadow-xl border border-l-0 border-white/20"
        >
          <button
            type="button"
            class="p-2 rounded-lg hover:bg-white/15 transition"
            title="Send Keys (Ctrl+Alt+Del, Esc, Super)"
            @click="activeSubPanel = activeSubPanel === 'keys' ? 'none' : 'keys'"
          >
            <Keyboard class="w-4 h-4" />
          </button>
          <button
            type="button"
            class="p-2 rounded-lg hover:bg-white/15 transition"
            title="Toggle Fullscreen"
            @click="toggleFullscreen"
          >
            <Minimize2 v-if="isFullscreen" class="w-4 h-4" />
            <Maximize2 v-else class="w-4 h-4" />
          </button>
          <button
            type="button"
            class="p-2 rounded-lg hover:bg-white/15 transition"
            title="Console Settings & Clipboard"
            @click="activeSubPanel = activeSubPanel === 'settings' ? 'none' : 'settings'"
          >
            <Settings class="w-4 h-4" />
          </button>
        </div>

        <button
          type="button"
          class="w-3.5 h-10 bg-[#5b6f82]/85 hover:bg-[#5b6f82] rounded-r-md flex flex-col items-center justify-center text-[10px] text-white/90 border border-l-0 border-white/20 shadow"
          :title="dockOpen ? 'Collapse toolbar' : 'Expand console toolbar'"
          @click="dockOpen = !dockOpen; if (!dockOpen) activeSubPanel = 'none'"
        >
          <span>{{ dockOpen ? '◂' : '▸' }}</span>
        </button>

        <!-- Sub-panels -->
        <div
          v-if="dockOpen && activeSubPanel === 'keys'"
          class="ml-2 p-2.5 rounded-lg bg-[#2f3a46] border border-white/15 shadow-2xl text-xs flex flex-col gap-1.5 min-w-[160px]"
        >
          <button type="button" class="px-2.5 py-1.5 rounded bg-white/10 hover:bg-white/20 text-left font-medium" @click="sendCtrlAltDel">
            Ctrl + Alt + Del
          </button>
          <button type="button" class="px-2.5 py-1.5 rounded bg-white/10 hover:bg-white/20 text-left" @click="sendSingleKey(0xff1b)">
            Send Esc (Boot Menu)
          </button>
          <button type="button" class="px-2.5 py-1.5 rounded bg-white/10 hover:bg-white/20 text-left" @click="sendSingleKey(0xff09)">
            Send Tab
          </button>
          <button type="button" class="px-2.5 py-1.5 rounded bg-white/10 hover:bg-white/20 text-left" @click="sendSingleKey(0xffeb)">
            Send Super / Win
          </button>
        </div>

        <div
          v-if="dockOpen && activeSubPanel === 'settings'"
          class="ml-2 p-3 rounded-lg bg-[#2f3a46] border border-white/15 shadow-2xl text-xs flex flex-col gap-2.5 w-[240px]"
        >
          <div>
            <label class="block text-slate-300 mb-1">Scaling Mode</label>
            <select v-model="scaleMode" class="w-full rounded bg-[#1f262e] border border-white/15 px-2 py-1 text-white">
              <option value="local">Local Scaling</option>
              <option value="remote">Remote Resizing</option>
              <option value="none">None (1:1)</option>
            </select>
          </div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="viewOnly" type="checkbox" class="rounded" />
            <span>View Only</span>
          </label>
          <div>
            <label class="block text-slate-300 mb-1">Clipboard Paste to Guest</label>
            <textarea v-model="clipboardText" rows="2" class="w-full rounded bg-[#1f262e] border border-white/15 px-2 py-1 text-white" placeholder="Paste text here..." />
            <button type="button" class="mt-1 w-full py-1 rounded bg-blue-600 hover:bg-blue-500 font-medium" @click="pasteClipboard">
              Send Clipboard
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
