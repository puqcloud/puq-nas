import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { closeEventSource, useEventStreamStatus } from './useEventStream'

export interface WatchdogOptions {
  isPowerOverlayActive: () => boolean
  onReconnected?: () => void
}

async function fetchHealth(timeoutMs = 2000): Promise<{ ok: boolean; systemAvailable: boolean; bootID: string; locked: boolean }> {
  const ctrl = new AbortController()
  const tid = window.setTimeout(() => ctrl.abort(), timeoutMs)
  try {
    const res = await fetch('/healthz', { cache: 'no-store', signal: ctrl.signal })
    if (!res.ok) return { ok: false, systemAvailable: false, bootID: '', locked: false }
    const data = (await res.json()) as { status?: string; system_available?: boolean; boot_id?: string; locked?: boolean }
    return {
      ok: data.status === 'ok',
      systemAvailable: data.system_available !== false,
      bootID: data.boot_id || '',
      locked: Boolean(data.locked),
    }
  } catch {
    return { ok: false, systemAvailable: false, bootID: '', locked: false }
  } finally {
    window.clearTimeout(tid)
  }
}

const AUTH_EXEMPT_PATHS = [
  '/api/v1/auth/login',
  '/api/v1/auth/verify-password',
  '/api/v1/stage1/unlock',
  '/api/v1/storage/foreign/unlock',
]

function isProtectedAPIPath(input: RequestInfo | URL): boolean {
  let raw = ''
  if (typeof input === 'string') {
    raw = input
  } else if (input instanceof URL) {
    raw = input.pathname
  } else if (input && typeof input.url === 'string') {
    raw = input.url
  }
  let pathname = raw
  if (raw.startsWith('http://') || raw.startsWith('https://')) {
    try {
      const u = new URL(raw)
      if (u.origin !== window.location.origin) return false
      pathname = u.pathname
    } catch {
      return false
    }
  }
  if (!pathname.startsWith('/api/v1/')) return false
  return !AUTH_EXEMPT_PATHS.some((ex) => pathname.startsWith(ex))
}

export function useConnectionWatchdog(opts: WatchdogOptions) {
  const { sseConnected } = useEventStreamStatus()
  const connectionLost = ref(false)
  const checkingNow = ref(false)
  const reconnectNote = ref('Connection to PUQ-NAS server interrupted. Checking every second...')

  const authRequired = ref(false)
  const authReason = ref<'expired' | 'restarted' | 'locked'>('expired')
  const authNote = ref('Your login session has expired. Sign in again to continue managing PUQ-NAS.')

  let initialBootID = ''
  let consecutiveFailures = 0
  let pollTimer: number | null = null
  let inFlight = false
  let origFetch: typeof window.fetch | null = null

  function stopPolling() {
    if (pollTimer !== null) {
      window.clearInterval(pollTimer)
      pollTimer = null
    }
  }

  function triggerAuthRequired(reason: 'expired' | 'restarted' | 'locked', note: string) {
    if (opts.isPowerOverlayActive()) return
    connectionLost.value = false
    consecutiveFailures = 0
    authReason.value = reason
    authNote.value = note
    authRequired.value = true
    stopPolling()
    closeEventSource()
  }

  async function runCheck(manual = false) {
    if (opts.isPowerOverlayActive()) {
      consecutiveFailures = 0
      connectionLost.value = false
      return
    }
    if (authRequired.value) {
      stopPolling()
      return
    }
    if (inFlight && !manual) return
    inFlight = true
    if (manual) checkingNow.value = true

    try {
      const h = await fetchHealth(2000)
      if (!h.ok || !h.systemAvailable) {
        consecutiveFailures += 1
        if (consecutiveFailures >= 2) {
          connectionLost.value = true
          reconnectNote.value = !h.ok
            ? `Server unreachable (${consecutiveFailures} checks). Waiting for network or reboot recovery...`
            : `System service (puqnas-system) is unavailable or restarting (${consecutiveFailures} checks). Waiting for recovery...`
        }
        return
      }

      if (h.locked) {
        triggerAuthRequired(
          'locked',
          'The appliance restarted and the encrypted Stage 1 vault is locked. Unlock and sign in to continue.',
        )
        return
      }

      if (initialBootID && h.bootID && h.bootID !== initialBootID) {
        triggerAuthRequired(
          'restarted',
          'The server has restarted. Sign in again to resume your session.',
        )
        return
      }

      if (connectionLost.value || !sseConnected.value) {
        const stRes = await (origFetch ? origFetch('/api/v1/system/state', { cache: 'no-store' }) : fetch('/api/v1/system/state', { cache: 'no-store' })).catch(() => null)
        if (stRes) {
          if (stRes.status === 401) {
            triggerAuthRequired(
              'expired',
              'Your login session has expired. Sign in again to continue.',
            )
            return
          }
          if (stRes.ok) {
            const st = (await stRes.json()) as { authenticated?: boolean; locked?: boolean }
            if (st.locked) {
              triggerAuthRequired(
                'locked',
                'The system vault is locked. Unlock and sign in to continue.',
              )
              return
            }
            if (!st.authenticated) {
              triggerAuthRequired(
                'expired',
                'Your session has expired or the system service restarted. Sign in again to continue.',
              )
              return
            }
          }
        }
        if (connectionLost.value) {
          connectionLost.value = false
          consecutiveFailures = 0
          opts.onReconnected?.()
        }
      } else {
        consecutiveFailures = 0
      }

      if (!initialBootID && h.bootID) {
        initialBootID = h.bootID
      }

      if (sseConnected.value && !connectionLost.value) {
        stopPolling()
      }
    } finally {
      inFlight = false
      if (manual) checkingNow.value = false
    }
  }

  function ensurePolling() {
    if (pollTimer !== null || authRequired.value) return
    void runCheck()
    pollTimer = window.setInterval(() => {
      void runCheck()
    }, 1000)
  }

  watch(sseConnected, (connected) => {
    if (opts.isPowerOverlayActive() || authRequired.value) return
    if (!connected) {
      ensurePolling()
    } else if (!connectionLost.value) {
      consecutiveFailures = 0
      stopPolling()
    }
  })

  function onOffline() {
    if (!opts.isPowerOverlayActive() && !authRequired.value) {
      ensurePolling()
    }
  }

  function onOnline() {
    if (!opts.isPowerOverlayActive() && !authRequired.value) {
      void runCheck()
    }
  }

  onMounted(() => {
    origFetch = window.fetch.bind(window)
    window.fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const res = await origFetch!(input, init)
      if (res.status === 401 && isProtectedAPIPath(input)) {
        triggerAuthRequired(
          'expired',
          'Your login session has expired or was signed out. Please sign in again to continue.',
        )
      }
      return res
    }

    void fetchHealth(2500).then((h) => {
      if (h.ok && h.bootID) {
        initialBootID = h.bootID
      }
    })
    window.addEventListener('offline', onOffline)
    window.addEventListener('online', onOnline)
    if (!sseConnected.value) {
      ensurePolling()
    }
  })

  onBeforeUnmount(() => {
    stopPolling()
    if (origFetch) {
      window.fetch = origFetch
      origFetch = null
    }
    window.removeEventListener('offline', onOffline)
    window.removeEventListener('online', onOnline)
  })

  return {
    connectionLost,
    checkingNow,
    reconnectNote,
    authRequired,
    authReason,
    authNote,
    retryNow: () => runCheck(true),
  }
}
