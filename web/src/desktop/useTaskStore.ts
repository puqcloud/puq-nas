// SPDX-License-Identifier: GPL-3.0-or-later

import { computed, reactive } from 'vue'
import { pushToast, pushSuccess } from './useToastStore'

export type TaskZone = 'all' | 'vmm' | 'containers' | 'apps' | 'storage' | 'files' | 'backup' | 'system'

export interface UnifiedTask {
  id: string
  zone?: string
  title?: string
  phase?: string
  owner?: string
  owner_uid?: number
  type: string
  service?: string
  target: string
  status: 'queued' | 'running' | 'cancelling' | 'completed' | 'failed' | 'cancelled'
  progress: number
  speed_bps?: number
  eta_sec?: number
  cancellable?: boolean
  logs?: string[]
  error?: string
  created_at?: string
  started_at?: string
  finished_at?: string
  updated_at?: string
}

const state = reactive({
  tasks: [] as UnifiedTask[],
  loading: false,
  streamConnected: false,
  lastUpdatedAt: '',
})

let refCount = 0
let es: EventSource | null = null
const prevStatusById = new Map<string, string>()
const currentUser = reactive({
  username: '',
  uid: 0,
  isAdmin: false,
})

function taskBelongsToCurrentUser(task: Partial<UnifiedTask>): boolean {
  if (currentUser.isAdmin) return true
  if (task.owner && task.owner.trim() !== '') {
    return currentUser.username !== '' && task.owner.trim().toLowerCase() === currentUser.username.toLowerCase()
  }
  if (typeof task.owner_uid === 'number' && task.owner_uid > 0) {
    return currentUser.uid > 0 && task.owner_uid === currentUser.uid
  }
  return false
}

export function resetTaskStore() {
  state.tasks = []
  prevStatusById.clear()
}

export function configureTaskStoreUser(user: { username: string; uid: number; isAdmin: boolean }) {
  const changed =
    currentUser.username !== user.username ||
    currentUser.uid !== user.uid ||
    currentUser.isAdmin !== user.isAdmin
  currentUser.username = user.username
  currentUser.uid = user.uid
  currentUser.isAdmin = user.isAdmin
  if (changed) {
    resetTaskStore()
  }
}

function notifyStatusTransition(task: UnifiedTask) {
  const prev = prevStatusById.get(task.id)
  prevStatusById.set(task.id, task.status)
  if (prev === task.status) return
  const label = task.title || task.type || task.target
  if (!prev) {
    if (task.status === 'queued') {
      pushToast({ title: 'Task Queue', message: `${label} queued.`, kind: 'info' })
    }
    return
  }
  if (task.status === 'completed') {
    pushSuccess(`${label} completed.`, 'Task Queue')
  } else if (task.status === 'failed') {
    pushToast({ title: 'Task Queue', message: `${label} failed${task.error ? `: ${task.error}` : '.'}`, kind: 'warning' })
  } else if (task.status === 'cancelled') {
    pushToast({ title: 'Task Queue', message: `${label} cancelled.`, kind: 'info' })
  }
}

export async function refreshTasks(zone?: string): Promise<void> {
  state.loading = true
  try {
    const q = zone && zone !== 'all' ? `?zone=${encodeURIComponent(zone)}` : ''
    const res = await fetch(`/api/v1/jobs${q}`, { cache: 'no-store' })
    if (!res.ok) return
    const data = (await res.json().catch(() => ({}))) as { jobs?: UnifiedTask[] }
    const list = Array.isArray(data.jobs) ? data.jobs : []
    for (const t of list) notifyStatusTransition(t)
    state.tasks = list
    state.lastUpdatedAt = new Date().toISOString()
  } catch {
    // non-fatal
  } finally {
    state.loading = false
  }
}

export function upsertTask(task: UnifiedTask) {
  if (!taskBelongsToCurrentUser(task)) return
  notifyStatusTransition(task)
  const idx = state.tasks.findIndex((t) => t.id === task.id)
  if (idx >= 0) {
    state.tasks[idx] = { ...state.tasks[idx], ...task }
  } else {
    state.tasks = [task, ...state.tasks]
  }
}

export async function cancelTask(id: string): Promise<void> {
  const existing = state.tasks.find((t) => t.id === id)
  if (existing && existing.status === 'running') {
    existing.status = 'cancelling'
  }
  const res = await fetch(`/api/v1/jobs/${encodeURIComponent(id)}/cancel`, {
    method: 'POST',
    credentials: 'include',
  })
  if (res.ok) {
    const data = (await res.json().catch(() => ({}))) as { job?: UnifiedTask }
    if (data.job) upsertTask(data.job)
  }
}

export async function clearFinishedTasks(zone?: string): Promise<void> {
  const res = await fetch('/api/v1/jobs/clear', {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ zone: zone && zone !== 'all' ? zone : '' }),
  })
  if (res.ok) {
    await refreshTasks(zone)
  }
}

export function startTaskStream() {
  refCount++
  if (es || typeof EventSource === 'undefined') {
    void refreshTasks()
    return
  }
  void refreshTasks()
  es = new EventSource('/api/v1/events')
  es.onopen = () => {
    state.streamConnected = true
  }
  es.onerror = () => {
    state.streamConnected = false
  }
  es.addEventListener('job.deleted', (ev) => {
    try {
      const parsed = JSON.parse((ev as MessageEvent).data) as { id?: string }
      if (parsed?.id) {
        state.tasks = state.tasks.filter((t) => t.id !== parsed.id)
        prevStatusById.delete(parsed.id)
        return
      }
    } catch {
      // ignore
    }
    void refreshTasks()
  })
  for (const evName of ['job.updated', 'jobs.changed', 'docker.tasks', 'vms.operations', 'apps.progress']) {
    es.addEventListener(evName, (ev) => {
      try {
        const parsed = JSON.parse((ev as MessageEvent).data) as UnifiedTask
        if (parsed && parsed.id && parsed.status) {
          upsertTask(parsed)
          return
        }
      } catch {
        // fallback refresh
      }
      void refreshTasks()
    })
  }
}

export function stopTaskStream() {
  refCount = Math.max(0, refCount - 1)
  if (refCount === 0 && es) {
    es.close()
    es = null
    state.streamConnected = false
  }
}

export function useTaskStore(zone: TaskZone = 'all') {
  const tasks = computed(() =>
    zone === 'all' ? state.tasks : state.tasks.filter((t) => (t.zone || t.service || '') === zone),
  )
  const activeTasks = computed(() =>
    tasks.value.filter((t) => t.status === 'running' || t.status === 'queued' || t.status === 'cancelling'),
  )
  const isTargetLocked = (target: string) =>
    activeTasks.value.some((t) => t.target === target)

  return {
    state,
    tasks,
    activeTasks,
    isTargetLocked,
    refreshTasks,
    upsertTask,
    cancelTask,
    clearFinishedTasks,
    configureTaskStoreUser,
    resetTaskStore,
    startTaskStream,
    stopTaskStream,
  }
}
