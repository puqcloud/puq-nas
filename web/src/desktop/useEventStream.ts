import { ref } from 'vue'

type EventHandler = (payload: unknown) => void

const listeners = new Map<string, Set<EventHandler>>()
const boundEventTypes = new Set<string>()
const sseConnected = ref(false)
let source: EventSource | null = null
let activeSubscribers = 0

function bindEventType(es: EventSource, evtType: string) {
  if (boundEventTypes.has(evtType)) return
  boundEventTypes.add(evtType)
  es.addEventListener(evtType, (raw: MessageEvent) => {
    let parsed: unknown = null
    try {
      const outer = JSON.parse(raw.data) as { payload?: unknown }
      parsed = outer.payload ?? outer
    } catch {
      parsed = null
    }
    const set = listeners.get(evtType)
    if (set) {
      set.forEach((fn) => fn(parsed))
    }
  })
}

function ensureEventSource() {
  if (typeof window === 'undefined' || typeof EventSource === 'undefined' || source) return

  const es = new EventSource('/api/v1/events')
  source = es
  boundEventTypes.clear()

  es.addEventListener('connected', () => {
    sseConnected.value = true
  })

  es.onerror = () => {
    sseConnected.value = false
  }

  for (const evtType of [
    'storage.changed',
    'job.progress',
    'notifications.updated',
    'sessions.changed',
    'user.preferences',
    'system.power',
    'system.update',
    'apps.changed',
    'apps.progress',
    'apps.tray.updated',
    'vm.tasks',
    ...listeners.keys(),
  ]) {
    bindEventType(es, evtType)
  }
}

function teardownIfUnused() {
  if (activeSubscribers <= 0 && source) {
    source.close()
    source = null
    boundEventTypes.clear()
    sseConnected.value = false
  }
}

export function onServerEvent(eventType: string, handler: EventHandler): () => void {
  activeSubscribers += 1
  let set = listeners.get(eventType)
  if (!set) {
    set = new Set<EventHandler>()
    listeners.set(eventType, set)
  }
  set.add(handler)
  ensureEventSource()
  if (source) {
    bindEventType(source, eventType)
  }

  return () => {
    set?.delete(handler)
    activeSubscribers = Math.max(0, activeSubscribers - 1)
    teardownIfUnused()
  }
}

export function closeEventSource() {
  if (source) {
    source.close()
    source = null
  }
  sseConnected.value = false
}

export function reconnectEventSource() {
  if (activeSubscribers > 0) {
    ensureEventSource()
  }
}

export function useEventStreamStatus() {
  return { sseConnected }
}
