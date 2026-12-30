// SPDX-License-Identifier: GPL-3.0-or-later

import { reactive } from 'vue'

export interface DesktopToast {
  id: string
  title?: string
  message: string
  kind: 'success' | 'info' | 'warning' | 'error'
  actionLabel?: string
  onAction?: () => void
  createdAt: number
}

const state = reactive<{
  toasts: DesktopToast[]
}>({
  toasts: [],
})

const timers = new Map<string, number>()

export function pushToast(opts: {
  id?: string
  title?: string
  message: string
  kind?: 'success' | 'info' | 'warning' | 'error'
  actionLabel?: string
  onAction?: () => void
  durationMs?: number
}) {
  const msg = (opts.message || '').trim()
  if (!msg) return
  const id = opts.id || `toast-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`
  if (state.toasts.some((t) => t.id === id)) return

  state.toasts.push({
    id,
    title: opts.title,
    message: msg,
    kind: opts.kind || 'success',
    actionLabel: opts.actionLabel,
    onAction: opts.onAction,
    createdAt: Date.now(),
  })

  if (state.toasts.length > 5) {
    const removed = state.toasts.shift()
    if (removed) {
      const tm = timers.get(removed.id)
      if (tm !== undefined) {
        window.clearTimeout(tm)
        timers.delete(removed.id)
      }
    }
  }

  const ms = opts.durationMs ?? 4500
  if (ms > 0 && typeof window !== 'undefined') {
    const tm = window.setTimeout(() => {
      dismissToast(id)
    }, ms)
    timers.set(id, tm)
  }
}

export function pushSuccess(
  message: string,
  title?: string,
  opts?: { actionLabel?: string; onAction?: () => void; durationMs?: number },
) {
  pushToast({
    title,
    message,
    kind: 'success',
    actionLabel: opts?.actionLabel,
    onAction: opts?.onAction,
    durationMs: opts?.durationMs,
  })
}

export function dismissToast(id: string) {
  const tm = timers.get(id)
  if (tm !== undefined && typeof window !== 'undefined') {
    window.clearTimeout(tm)
    timers.delete(id)
  }
  const idx = state.toasts.findIndex((t) => t.id === id)
  if (idx >= 0) state.toasts.splice(idx, 1)
}

export function clearToasts() {
  if (typeof window !== 'undefined') {
    for (const tm of timers.values()) {
      window.clearTimeout(tm)
    }
  }
  timers.clear()
  state.toasts.splice(0, state.toasts.length)
}

export function useToastStore() {
  return {
    toasts: state.toasts,
    pushToast,
    pushSuccess,
    dismissToast,
    clearToasts,
  }
}
