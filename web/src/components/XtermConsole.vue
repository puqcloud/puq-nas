<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'

const props = withDefaults(
  defineProps<{
    wsUrl: string
    active?: boolean
  }>(),
  {
    active: true,
  },
)

const emit = defineEmits<{
  statusChange: [connected: boolean]
}>()

const containerRef = ref<HTMLElement | null>(null)
let term: Terminal | null = null
let fitAddon: FitAddon | null = null
let ws: WebSocket | null = null
let resizeObserver: ResizeObserver | null = null
let disposed = false

function sendResize() {
  if (!term || !fitAddon) return
  try {
    fitAddon.fit()
  } catch {
    return
  }
  if (ws && ws.readyState === WebSocket.OPEN && term.cols > 0 && term.rows > 0) {
    ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
  }
}

function connect() {
  if (disposed || !props.wsUrl) return
  if (ws) {
    try {
      ws.close()
    } catch {
      // ignore
    }
    ws = null
  }
  emit('statusChange', false)
  const socket = new WebSocket(props.wsUrl)
  socket.binaryType = 'arraybuffer'
  ws = socket

  socket.onopen = () => {
    emit('statusChange', true)
    sendResize()
    term?.focus()
  }
  socket.onmessage = (ev) => {
    if (!term) return
    if (typeof ev.data === 'string') {
      term.write(ev.data)
    } else if (ev.data instanceof ArrayBuffer) {
      term.write(new Uint8Array(ev.data))
    }
  }
  socket.onclose = () => {
    emit('statusChange', false)
    term?.writeln('\r\n\x1b[90m[Connection closed]\x1b[0m')
  }
  socket.onerror = () => {
    emit('statusChange', false)
    term?.writeln('\r\n\x1b[31m[WebSocket connection error]\x1b[0m')
  }
}

function sendInput(data: string) {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(data)
    term?.focus()
  }
}

function focus() {
  term?.focus()
}

function reconnect() {
  term?.clear()
  connect()
}

defineExpose({ sendInput, focus, fit: sendResize, reconnect })

watch(
  () => props.active,
  (isActive) => {
    if (isActive) {
      window.setTimeout(() => {
        sendResize()
        term?.focus()
      }, 30)
    }
  },
)

onMounted(() => {
  if (!containerRef.value) return
  term = new Terminal({
    cursorBlink: true,
    fontSize: 13,
    fontFamily: "'JetBrains Mono', 'Fira Code', ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
    scrollback: 5000,
    convertEol: false,
    theme: {
      background: '#0b1120',
      foreground: '#e2e8f0',
      cursor: '#38bdf8',
      selectionBackground: 'rgba(56, 189, 248, 0.3)',
    },
  })
  fitAddon = new FitAddon()
  term.loadAddon(fitAddon)
  term.open(containerRef.value)
  window.requestAnimationFrame(() => {
    sendResize()
  })

  term.onData((data) => {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(data)
    }
  })

  resizeObserver = new ResizeObserver(() => {
    if (props.active) {
      window.requestAnimationFrame(() => {
        sendResize()
      })
    }
  })
  resizeObserver.observe(containerRef.value)

  connect()
})

onBeforeUnmount(() => {
  disposed = true
  resizeObserver?.disconnect()
  resizeObserver = null
  if (ws) {
    try {
      ws.close()
    } catch {
      // ignore
    }
    ws = null
  }
  term?.dispose()
  term = null
  fitAddon = null
})
</script>

<template>
  <div class="h-full w-full overflow-hidden bg-[#0b1120] p-1.5 box-border" @click="focus">
    <div ref="containerRef" class="h-full w-full overflow-hidden" />
  </div>
</template>
