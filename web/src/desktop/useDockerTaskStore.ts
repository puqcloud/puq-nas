// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, reactive, ref } from 'vue'
import { onServerEvent } from './useEventStream'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import type { ClientImageImportItem, CMTaskItem } from './types'

export type DockerTaskFilterTab = 'all' | 'active' | 'disks' | 'projects' | 'images'

export interface DockerTaskChangeEvent {
  seq: number
  completedKinds: string[]
  completedTasks: CMTaskItem[]
}

const tasks = ref<CMTaskItem[]>([])
const imports = ref<ClientImageImportItem[]>([])
const monitorOpen = ref(false)
const monitorFilter = ref<DockerTaskFilterTab>('all')
const focusSeq = ref(0)
const lastChange = reactive<DockerTaskChangeEvent>({
  seq: 0,
  completedKinds: [],
  completedTasks: [],
})

let activeUsername = ''
let pollTimer: number | undefined
let pollingEnabled = false
let unsubSSE: (() => void) | null = null
const prevRunning = new Map<string, CMTaskItem>()

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetchWithTimeout(url, { credentials: 'include', ...init }, 10000)
  const text = await res.text()
  let parsed: any = null
  try {
    parsed = text ? JSON.parse(text) : {}
  } catch {
    parsed = { error: text }
  }
  if (!res.ok) {
    throw new Error(parsed?.error || `HTTP ${res.status}`)
  }
  return parsed as T
}

function emitCompleted(completed: CMTaskItem[]) {
  if (completed.length === 0) return
  lastChange.completedKinds = Array.from(new Set(completed.map((t) => t.kind)))
  lastChange.completedTasks = completed
  lastChange.seq++
}

async function loadTasks() {
  if (!pollingEnabled) return
  try {
    const data = await apiJson<{ operations: CMTaskItem[] }>('/api/v1/docker/operations')
    const list = data.operations ?? []
    tasks.value = list

    const currentActive = new Map<string, CMTaskItem>()
    const byId = new Map<string, CMTaskItem>()
    for (const t of list) {
      byId.set(t.id, t)
      if (t.status === 'running' || t.status === 'queued') {
        currentActive.set(t.id, t)
      }
    }

    const completed: CMTaskItem[] = []
    for (const [id, prev] of prevRunning.entries()) {
      const curr = byId.get(id)
      if (!curr || (curr.status !== 'running' && curr.status !== 'queued')) {
        completed.push(curr ?? prev)
      }
    }

    prevRunning.clear()
    for (const [id, t] of currentActive.entries()) {
      prevRunning.set(id, t)
    }

    if (completed.length > 0) {
      emitCompleted(completed)
    }
    schedulePoll(currentActive.size > 0)
  } catch {
    schedulePoll(false)
  }
}

function schedulePoll(fast: boolean) {
  if (!pollingEnabled) return
  if (pollTimer) window.clearTimeout(pollTimer)
  pollTimer = window.setTimeout(loadTasks, fast ? 800 : 8000)
}

function startPolling(username: string) {
  if (activeUsername && activeUsername !== username) {
    for (const im of imports.value) {
      if (im.xhr) im.xhr.abort()
    }
    imports.value = []
    tasks.value = []
    prevRunning.clear()
    monitorOpen.value = false
  }
  activeUsername = username
  pollingEnabled = true
  if (!unsubSSE) {
    unsubSSE = onServerEvent('docker.tasks', () => {
      if (pollingEnabled) {
        void loadTasks()
      }
    })
  }
  void loadTasks()
}

function stopPolling() {
  pollingEnabled = false
  if (pollTimer) {
    window.clearTimeout(pollTimer)
    pollTimer = undefined
  }
  if (unsubSSE) {
    unsubSSE()
    unsubSSE = null
  }
}

async function enqueueAsyncPost(url: string, body?: unknown): Promise<CMTaskItem> {
  const init: RequestInit = { method: 'POST' }
  if (body !== undefined) {
    init.headers = { 'Content-Type': 'application/json' }
    init.body = JSON.stringify(body)
  }
  const sep = url.includes('?') ? '&' : '?'
  const data = await apiJson<{ operation: CMTaskItem }>(`${url}${sep}async=1`, init)
  if (data?.operation) {
    prevRunning.set(data.operation.id, data.operation)
    const idx = tasks.value.findIndex((t) => t.id === data.operation.id)
    if (idx >= 0) tasks.value[idx] = data.operation
    else tasks.value.unshift(data.operation)
  }
  void loadTasks()
  return data.operation
}

function enqueueImageTarImport(file: File) {
  const id = `tar-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`
  const item: ClientImageImportItem = {
    id,
    name: file.name,
    sizeBytes: file.size,
    loadedBytes: 0,
    percent: 0,
    speedBytesSec: 0,
    etaSeconds: 0,
    status: 'uploading',
  }
  imports.value.unshift(item)
  const startedMs = performance.now()
  const xhr = new XMLHttpRequest()
  item.xhr = xhr
  xhr.open('POST', '/api/v1/docker/images/import', true)

  xhr.upload.onprogress = (ev) => {
    if (!ev.lengthComputable) return
    item.loadedBytes = ev.loaded
    item.percent = ev.total > 0 ? (ev.loaded / ev.total) * 100 : 100
    const elapsed = Math.max(0.1, (performance.now() - startedMs) / 1000)
    item.speedBytesSec = ev.loaded / elapsed
    const rem = Math.max(0, ev.total - ev.loaded)
    item.etaSeconds = item.speedBytesSec > 0 ? Math.ceil(rem / item.speedBytesSec) : 0
  }

  xhr.onload = () => {
    if (xhr.status >= 200 && xhr.status < 300) {
      item.status = 'completed'
      item.loadedBytes = item.sizeBytes
      item.percent = 100
      item.etaSeconds = 0
      lastChange.completedKinds = ['image_import']
      lastChange.completedTasks = []
      lastChange.seq++
    } else {
      item.status = 'failed'
      try {
        const parsed = JSON.parse(xhr.responseText || '{}')
        item.error = parsed.error || `HTTP ${xhr.status}`
      } catch {
        item.error = `Import failed (HTTP ${xhr.status})`
      }
    }
  }

  xhr.onerror = () => {
    item.status = 'failed'
    item.error = 'Network error during image archive upload.'
  }

  xhr.onabort = () => {
    item.status = 'cancelled'
  }

  xhr.send(file)
}

function cancelImageImport(id: string) {
  const item = imports.value.find((i) => i.id === id)
  if (item?.xhr && item.status === 'uploading') {
    item.xhr.abort()
  }
}

function removeImageImport(id: string) {
  imports.value = imports.value.filter((i) => i.id !== id)
}

async function cancelTask(id: string) {
  await apiJson(`/api/v1/docker/operations/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
  await loadTasks()
}

async function removeTask(id: string) {
  await apiJson(`/api/v1/docker/operations/${encodeURIComponent(id)}`, { method: 'DELETE' })
  await loadTasks()
}

async function clearCompleted() {
  imports.value = imports.value.filter((i) => i.status === 'uploading')
  await apiJson('/api/v1/docker/operations/clear-completed', { method: 'POST' })
  await loadTasks()
}

function openMonitor(tab?: DockerTaskFilterTab) {
  if (tab) monitorFilter.value = tab
  monitorOpen.value = true
  focusSeq.value++
}

function closeMonitor() {
  monitorOpen.value = false
}

const activeTasks = computed(() => tasks.value.filter((t) => t.status === 'running' || t.status === 'queued'))
const activeImports = computed(() => imports.value.filter((i) => i.status === 'uploading'))
const activeCount = computed(() => activeTasks.value.length + activeImports.value.length)
const hasItems = computed(() => tasks.value.length > 0 || imports.value.length > 0)
const latestFloatingTask = computed<CMTaskItem | null>(
  () => tasks.value.find((t) => t.status === 'running' || t.status === 'queued') ?? null,
)
const latestFloatingImport = computed<ClientImageImportItem | null>(
  () => imports.value.find((i) => i.status === 'uploading') ?? null,
)

export function useDockerTaskStore() {
  return {
    tasks,
    imports,
    monitorOpen,
    monitorFilter,
    focusSeq,
    lastChange,
    activeTasks,
    activeImports,
    activeCount,
    hasItems,
    latestFloatingTask,
    latestFloatingImport,
    startPolling,
    stopPolling,
    loadTasks,
    enqueueAsyncPost,
    enqueueImageTarImport,
    cancelImageImport,
    removeImageImport,
    cancelTask,
    removeTask,
    clearCompleted,
    openMonitor,
    closeMonitor,
  }
}
