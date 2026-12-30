// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, reactive, ref } from 'vue'
import { onServerEvent } from './useEventStream'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import type { ClientImageImportItem, CMTaskItem } from './types'

export type DockerTaskFilterTab = 'all' | 'active' | 'disks' | 'projects' | 'storage' | 'backups' | 'images'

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
const recentlyDeletedTargets = ref<Record<string, number>>({})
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

function markTargetDeleted(key?: string) {
  if (!key) return
  recentlyDeletedTargets.value[key] = Date.now() + 10000
  window.setTimeout(() => {
    if ((recentlyDeletedTargets.value[key] || 0) <= Date.now()) {
      delete recentlyDeletedTargets.value[key]
    }
  }, 10500)
}

function isTargetRecentlyDeleted(key?: string): boolean {
  if (!key) return false
  const exp = recentlyDeletedTargets.value[key]
  if (!exp) return false
  if (exp <= Date.now()) {
    delete recentlyDeletedTargets.value[key]
    return false
  }
  return true
}

function emitCompleted(completed: CMTaskItem[]) {
  if (completed.length === 0) return
  for (const t of completed) {
    if (t.status !== 'completed') continue
    if (t.action === 'delete' && t.target) {
      markTargetDeleted(t.target)
    }
    if (t.kind === 'storage_cleanup' && t.dest_path && t.dest_path !== '*') {
      for (const p of t.dest_path.split('\n')) {
        if (p.trim()) markTargetDeleted(p.trim())
      }
    }
  }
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

async function enqueueAsyncDelete(url: string): Promise<CMTaskItem> {
  const sep = url.includes('?') ? '&' : '?'
  const data = await apiJson<{ operation: CMTaskItem }>(`${url}${sep}async=1`, { method: 'DELETE' })
  if (data?.operation) {
    prevRunning.set(data.operation.id, data.operation)
    const idx = tasks.value.findIndex((t) => t.id === data.operation.id)
    if (idx >= 0) tasks.value[idx] = data.operation
    else tasks.value.unshift(data.operation)
  }
  void loadTasks()
  return data.operation
}

function isTaskActive(t: CMTaskItem): boolean {
  return t.status === 'running' || t.status === 'queued'
}

function getProjectActiveOp(projectId?: string, projectName?: string): CMTaskItem | null {
  return activeTasks.value.find((t) =>
    (projectId && t.project_id === projectId)
    || (projectName && t.project_name?.toLowerCase() === projectName.toLowerCase()),
  ) ?? null
}

function getVDiskActiveOp(vdiskId?: string, vdiskName?: string): CMTaskItem | null {
  return activeTasks.value.find((t) =>
    t.kind.startsWith('vdisk_') && ((vdiskId && t.target === vdiskId) || (vdiskName && t.target === vdiskName)),
  ) ?? null
}

function getContainerActiveOp(cid?: string, name?: string): CMTaskItem | null {
  return activeTasks.value.find((t) =>
    t.kind === 'container' && ((cid && t.source_path === cid) || (name && t.target === name)),
  ) ?? null
}

function formatCMOpLabel(op: CMTaskItem): string {
  if (op.status === 'queued') {
    const pos = op.queue_position ? `#${op.queue_position}` : ''
    return `Queued ${pos}`.trim()
  }
  const cleanPhase = (op.phase || op.title || 'Working').replace(/\s*\(\d+(?:\.\d+)?%\)\s*$/g, '').trim()
  const pct = Math.round(op.percent || 0)
  return `${cleanPhase} (${pct}%)`
}

function activeOpsForStorage(storageId?: string, poolPath?: string): CMTaskItem[] {
  if (!storageId) return []
  const normPath = poolPath ? poolPath.replace(/\/+$/, '') : ''
  return activeTasks.value.filter((t) => {
    if (t.source_path === storageId || t.dest_path === storageId) return true
    if (t.kind === 'storage_cleanup' && t.target === storageId) return true
    if (normPath && t.kind === 'vdisk_move') {
      if (t.source_path?.startsWith(normPath + '/') || t.dest_path?.startsWith(normPath + '/')) return true
    }
    return false
  })
}

function getStorageActiveOp(storageId?: string): CMTaskItem | null {
  return activeOpsForStorage(storageId)[0] ?? null
}

function getBackupActiveOp(backupUri?: string): CMTaskItem | null {
  if (!backupUri) return null
  return (
    activeTasks.value.find(
      (t) => (t.kind === 'backup_delete' || t.kind === 'backup_move') && t.target === backupUri,
    ) ?? null
  )
}

function getOrphanCleanupOp(poolId?: string, orphanPath?: string): CMTaskItem | null {
  if (!poolId || !orphanPath) return null
  return (
    activeTasks.value.find((t) => {
      if (t.kind !== 'storage_cleanup') return false
      if (t.target !== poolId && t.source_path !== poolId) return false
      if (!t.dest_path || t.dest_path === '*') return true
      return t.dest_path.split('\n').includes(orphanPath)
    }) ?? null
  )
}

function normalizeImageRef(ref: string): string {
  const s = ref.trim().toLowerCase()
  if (!s) return ''
  return s.includes(':') ? s : `${s}:latest`
}

function getImageActiveOp(imOrId?: string | { id: string; repository?: string; tag?: string; in_use?: boolean }): CMTaskItem | null {
  if (!imOrId) return null
  if (typeof imOrId === 'string') {
    return (
      activeTasks.value.find(
        (t) => (t.kind === 'image_pull' || t.kind === 'image_delete') && t.target === imOrId,
      ) ?? null
    )
  }
  const id = imOrId.id
  const repoTag =
    imOrId.repository && imOrId.tag && imOrId.repository !== '<none>'
      ? normalizeImageRef(`${imOrId.repository}:${imOrId.tag}`)
      : ''
  return (
    activeTasks.value.find((t) => {
      if (t.kind === 'image_delete' && t.target === id) return true
      if (t.kind === 'image_pull' && repoTag) {
        const tgt = normalizeImageRef(t.target || '')
        if (tgt === repoTag || tgt === `library/${repoTag}` || `library/${tgt}` === repoTag) return true
      }
      if (t.kind === 'image_prune' && !imOrId.in_use) return true
      return false
    }) ?? null
  )
}

function projectOpStatusBadge(op: CMTaskItem): { label: string; tone: 'rose' | 'sky' | 'amber' } {
  if (op.status === 'queued') return { label: 'QUEUED', tone: 'amber' }
  if (op.kind === 'project_delete' || op.action === 'delete') return { label: 'DELETING', tone: 'rose' }
  if (op.kind === 'project_backup') return { label: 'BACKING UP', tone: 'sky' }
  if (op.kind === 'project_restore') return { label: 'RESTORING', tone: 'sky' }
  if (op.kind === 'project_relocate') return { label: 'MIGRATING', tone: 'sky' }
  if (op.kind === 'project_create') return { label: 'CREATING', tone: 'sky' }
  if (op.kind === 'project_import') return { label: 'IMPORTING', tone: 'sky' }
  if (op.action === 'up') return { label: 'STARTING', tone: 'sky' }
  if (op.action === 'down' || op.action === 'stop') return { label: 'STOPPING', tone: 'sky' }
  if (op.action === 'pull') return { label: 'PULLING', tone: 'sky' }
  if (op.action === 'restart') return { label: 'RESTARTING', tone: 'sky' }
  return { label: op.action ? op.action.toUpperCase() : 'WORKING', tone: 'sky' }
}

function getNetworkActiveOp(nameOrId?: string): CMTaskItem | null {
  if (!nameOrId) return null
  const low = nameOrId.toLowerCase()
  return activeTasks.value.find((t) =>
    (t.kind === 'network_create' || t.kind === 'network_delete') && t.target?.toLowerCase() === low,
  ) ?? null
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
  xhr.open('POST', `/api/v1/docker/images/import?async=1&name=${encodeURIComponent(file.name)}`, true)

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
      let op: CMTaskItem | null = null
      try {
        const parsed = JSON.parse(xhr.responseText || '{}')
        if (parsed?.operation?.id) op = parsed.operation
      } catch {
        // ignore
      }
      if (op) {
        imports.value = imports.value.filter((i) => i.id !== id)
        prevRunning.set(op.id, op)
        const idx = tasks.value.findIndex((t) => t.id === op!.id)
        if (idx >= 0) tasks.value[idx] = op
        else tasks.value.unshift(op)
        void loadTasks()
      } else {
        item.status = 'completed'
        item.loadedBytes = item.sizeBytes
        item.percent = 100
        item.etaSeconds = 0
        lastChange.completedKinds = ['image_import']
        lastChange.completedTasks = []
        lastChange.seq++
      }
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
    enqueueAsyncDelete,
    enqueueImageTarImport,
    getProjectActiveOp,
    getVDiskActiveOp,
    getContainerActiveOp,
    getStorageActiveOp,
    activeOpsForStorage,
    getBackupActiveOp,
    getOrphanCleanupOp,
    formatCMOpLabel,
    markTargetDeleted,
    isTargetRecentlyDeleted,
    getImageActiveOp,
    projectOpStatusBadge,
    getNetworkActiveOp,
    isTaskActive,
    cancelImageImport,
    removeImageImport,
    cancelTask,
    removeTask,
    clearCompleted,
    openMonitor,
    closeMonitor,
  }
}
