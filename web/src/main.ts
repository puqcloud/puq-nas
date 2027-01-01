// SPDX-License-Identifier: GPL-3.0-or-later
import { createApp } from 'vue'
import './style.css'
import App from './App.vue'
import { installDraggableModals } from './desktop/draggableModals'

declare const __PUQNAS_UI_VERSION__: string

const uiVersion = typeof __PUQNAS_UI_VERSION__ === 'string' ? __PUQNAS_UI_VERSION__ : 'dev'

const cspMeta = document.querySelector('meta[name="puqnas-csp-nonce"]')
const cspNonce = cspMeta?.getAttribute('content')?.trim() || ''
if (cspMeta) {
  cspMeta.remove()
}
if (cspNonce) {
  const origCreateElement = document.createElement.bind(document)
  document.createElement = ((tagName: string, options?: ElementCreationOptions): HTMLElement => {
    const el = origCreateElement(tagName, options)
    if (typeof tagName === 'string' && tagName.toLowerCase() === 'style' && !el.hasAttribute('nonce')) {
      el.setAttribute('nonce', cspNonce)
    }
    return el
  }) as typeof document.createElement

  const origCreateElementNS = document.createElementNS.bind(document)
  document.createElementNS = ((
    namespaceURI: string | null,
    qualifiedName: string,
    options?: ElementCreationOptions | string,
  ): Element => {
    const el = origCreateElementNS(namespaceURI, qualifiedName, options as ElementCreationOptions)
    if (typeof qualifiedName === 'string' && qualifiedName.toLowerCase() === 'style' && !el.hasAttribute('nonce')) {
      el.setAttribute('nonce', cspNonce)
    }
    return el
  }) as typeof document.createElementNS
}

window.addEventListener('vite:preloadError', () => {
  window.location.reload()
})

const nativeFetch = window.fetch.bind(window)
let sessionCSRFToken = ''

function maybeReloadOnVersionMismatch(serverVer?: string) {
  const cleanServer = typeof serverVer === 'string' ? serverVer.trim() : ''
  if (!cleanServer || !uiVersion || uiVersion === 'dev' || cleanServer === uiVersion) return
  try {
    if (window.sessionStorage.getItem('puqnas_ui_ver_reload') === cleanServer) return
    window.sessionStorage.setItem('puqnas_ui_ver_reload', cleanServer)
  } catch {
    return
  }
  window.location.reload()
}

window.fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
  if (url.startsWith('/api/')) {
    const headers = new Headers(init?.headers || (input instanceof Request ? input.headers : undefined))
    if (!headers.has('X-PUQ-UI')) {
      headers.set('X-PUQ-UI', '1')
    }
    if (sessionCSRFToken && !headers.has('X-PUQ-CSRF')) {
      headers.set('X-PUQ-CSRF', sessionCSRFToken)
    }
    const resp = await nativeFetch(input, { ...init, headers })
    if (resp.ok && (url.startsWith('/api/v1/auth/login') || url.startsWith('/api/v1/system/state'))) {
      resp
        .clone()
        .json()
        .then((data: { csrf_token?: string; os_version?: string; version?: string } | null) => {
          if (data && typeof data.csrf_token === 'string' && data.csrf_token) {
            sessionCSRFToken = data.csrf_token
          }
          if (url.startsWith('/api/v1/system/state') && data) {
            maybeReloadOnVersionMismatch(data.os_version || data.version)
          }
        })
        .catch(() => {})
    } else if (url.startsWith('/api/v1/auth/logout')) {
      sessionCSRFToken = ''
    }
    return resp
  }
  const resp = await nativeFetch(input, init)
  if (resp.ok && url.startsWith('/healthz')) {
    resp
      .clone()
      .json()
      .then((data: { version?: string } | null) => {
        if (data?.version) maybeReloadOnVersionMismatch(data.version)
      })
      .catch(() => {})
  }
  return resp
}

installDraggableModals()
createApp(App).mount('#app')
