// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, reactive, ref } from 'vue'
import type { ClientDownloadItem, ClientUploadItem, FileTask } from './types'

export interface FileTaskChangeEvent {
  seq: number
  kind: 'upload' | 'task'
  affectedPaths: string[]
  removedOrMovedPaths: string[]
}

const MAX_CONCURRENT_UPLOADS = 2

const uploads = ref<ClientUploadItem[]>([])
const downloads = ref<ClientDownloadItem[]>([])
const tasks = ref<FileTask[]>([])
const monitorOpen = ref(false)
const monitorTab = ref<'upload' | 'download' | 'background'>('background')
const focusSeq = ref(0)
const lastChange = reactive<FileTaskChangeEvent>({
  seq: 0,
  kind: 'task',
  affectedPaths: [],
  removedOrMovedPaths: [],
})

let activeUsername = ''
let runningUploads = 0
let pollTimer: number | undefined
let pollingEnabled = false
const prevRunningTasks = new Map<string, FileTask>()
const pendingUploadPayloads = new Map<
  string,
  { file: File; relativePath: string; dest: string; policy: 'overwrite' | 'skip' | 'keep_both' }
>()

function parentVPath(vp: string): string {
  const clean = vp.replace(/\/+$/, '')
  const idx = clean.lastIndexOf('/')
  if (idx <= 0) return clean || '/'
  return clean.slice(0, idx)
}

function rootVPath(vp: string): string {
  const parts = vp.split('/').filter(Boolean)
  return parts.length > 0 ? `/${parts[0]}` : ''
}

function emitChange(kind: 'upload' | 'task', affectedPaths: string[], removedOrMovedPaths: string[] = []) {
  lastChange.kind = kind
  lastChange.affectedPaths = Array.from(new Set(affectedPaths.filter(Boolean)))
  lastChange.removedOrMovedPaths = Array.from(new Set(removedOrMovedPaths.filter(Boolean)))
  lastChange.seq++
}

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init)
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

function formatServerError(rawText: string, status: number): string {
  try {
    const parsed = JSON.parse(rawText)
    if (parsed && typeof parsed.error === 'string' && parsed.error.trim()) {
      return parsed.error.trim()
    }
  } catch {
    // not JSON
  }
  const trimmed = rawText.trim()
  if (trimmed && !trimmed.startsWith('<')) return trimmed
  if (status === 404) return 'The requested file or folder no longer exists on storage.'
  if (status === 403) return 'Permission denied.'
  return `Download failed (HTTP ${status}).`
}

async function loadTasks() {
  if (!pollingEnabled) return
  try {
    const data = await apiJson<{ tasks: FileTask[] }>('/api/v1/storage/files/tasks')
    const list = data.tasks ?? []
    tasks.value = list

    const currentActive = new Map<string, FileTask>()
    const listById = new Map<string, FileTask>()
    for (const t of list) {
      listById.set(t.id, t)
      if (t.status === 'running' || t.status === 'queued') {
        currentActive.set(t.id, t)
      }
    }

    const affected: string[] = []
    const removedOrMoved: string[] = []
    let completedAny = false

    for (const [id, prev] of prevRunningTasks.entries()) {
      const curr = listById.get(id)
      if (!curr || (curr.status !== 'running' && curr.status !== 'queued')) {
        const finalTask = curr ?? prev
        if (!curr || curr.status === 'completed') {
          completedAny = true
          if (finalTask.destination) affected.push(finalTask.destination)
          for (const src of finalTask.sources ?? []) {
            affected.push(parentVPath(src))
            if (finalTask.kind === 'delete' || finalTask.kind === 'move') {
              removedOrMoved.push(src)
              const root = rootVPath(src)
              if (finalTask.kind === 'delete' && root) {
                affected.push(`${root}/#recycle`)
              }
            }
          }
        }
      }
    }

    prevRunningTasks.clear()
    for (const [id, t] of currentActive.entries()) {
      prevRunningTasks.set(id, t)
    }

    if (completedAny) {
      emitChange('task', affected, removedOrMoved)
    }
    schedulePoll(currentActive.size > 0)
  } catch {
    schedulePoll(false)
  }
}

function schedulePoll(fast: boolean) {
  if (!pollingEnabled) return
  if (pollTimer) window.clearTimeout(pollTimer)
  pollTimer = window.setTimeout(loadTasks, fast ? 750 : 5000)
}

function startPolling(username: string) {
  if (activeUsername && activeUsername !== username) {
    for (const u of uploads.value) {
      if (u.xhr) u.xhr.abort()
    }
    pendingUploadPayloads.clear()
    uploads.value = []
    downloads.value = []
    tasks.value = []
    prevRunningTasks.clear()
    monitorOpen.value = false
  }
  activeUsername = username
  pollingEnabled = true
  loadTasks()
}

function stopPolling() {
  pollingEnabled = false
  if (pollTimer) {
    window.clearTimeout(pollTimer)
    pollTimer = undefined
  }
}

async function enqueueTask(payload: {
  kind: 'copy' | 'move' | 'compress' | 'extract' | 'delete'
  sources: string[]
  destination?: string
  archive_format?: 'zip' | 'tar.gz'
  archive_name?: string
  conflict_policy?: 'overwrite' | 'skip' | 'keep_both'
  permanent?: boolean
}) {
  const task = await apiJson<FileTask>('/api/v1/storage/files/tasks', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
  prevRunningTasks.set(task.id, task)
  await loadTasks()
  return task
}

async function cancelTask(id: string) {
  await apiJson(`/api/v1/storage/files/tasks/${id}/cancel`, { method: 'POST' })
  await loadTasks()
}

async function removeTask(id: string) {
  await apiJson(`/api/v1/storage/files/tasks/${id}`, { method: 'DELETE' })
  await loadTasks()
}

async function clearTasks() {
  await apiJson('/api/v1/storage/files/tasks/clear-completed', { method: 'POST' })
  await loadTasks()
}

function startSingleUpload(
  item: ClientUploadItem,
  payload: { file: File; relativePath: string; dest: string; policy: 'overwrite' | 'skip' | 'keep_both' }
) {
  runningUploads++
  item.status = 'uploading'
  const startedMs = performance.now()

  const qs = new URLSearchParams({
    dest: payload.dest,
    conflict_policy: payload.policy,
    size: String(payload.file.size),
  })
  if (payload.relativePath) qs.set('relative_path', payload.relativePath)

  const form = new FormData()
  form.append('dest', payload.dest)
  form.append('conflict_policy', payload.policy)
  form.append('size', String(payload.file.size))
  if (payload.relativePath) form.append('relative_path', payload.relativePath)
  form.append('file', payload.file, payload.file.name)

  const xhr = new XMLHttpRequest()
  item.xhr = xhr
  xhr.open('POST', `/api/v1/storage/files/upload?${qs.toString()}`, true)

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
    runningUploads = Math.max(0, runningUploads - 1)
    if (xhr.status >= 200 && xhr.status < 300) {
      item.status = 'completed'
      item.loadedBytes = item.sizeBytes
      item.percent = 100
      item.etaSeconds = 0
      const targetAffected = [payload.dest]
      if (payload.relativePath.includes('/')) {
        const parts = payload.relativePath.split('/').slice(0, -1)
        let cur = payload.dest
        for (const p of parts) {
          cur = `${cur}/${p}`
          targetAffected.push(cur)
        }
      }
      emitChange('upload', targetAffected)
    } else {
      item.status = 'failed'
      item.error = formatServerError(xhr.responseText || '', xhr.status)
    }
    drainUploadQueue()
  }

  xhr.onerror = () => {
    runningUploads = Math.max(0, runningUploads - 1)
    item.status = 'failed'
    item.error = 'Network error during upload.'
    drainUploadQueue()
  }

  xhr.onabort = () => {
    runningUploads = Math.max(0, runningUploads - 1)
    item.status = 'cancelled'
    drainUploadQueue()
  }

  xhr.send(form)
}

function drainUploadQueue() {
  while (runningUploads < MAX_CONCURRENT_UPLOADS) {
    const next = [...uploads.value]
      .reverse()
      .find((u) => u.status === 'queued' && pendingUploadPayloads.has(u.id))
    if (!next) break
    const payload = pendingUploadPayloads.get(next.id)!
    pendingUploadPayloads.delete(next.id)
    startSingleUpload(next, payload)
  }
}

async function createNestedEmptyDirs(dest: string, dirs: string[]) {
  if (dirs.length === 0) return
  const sorted = [...dirs].sort((a, b) => a.split('/').length - b.split('/').length)
  for (const rel of sorted) {
    const cleanRel = rel.replace(/^\/+|\/+$/g, '')
    if (!cleanRel) continue
    const parts = cleanRel.split('/').filter(Boolean)
    const name = parts.pop()
    if (!name) continue
    const parent = parts.length > 0 ? `${dest}/${parts.join('/')}` : dest
    try {
      await fetch('/api/v1/storage/files/mkdir', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ parent_path: parent, name }),
      })
    } catch {
      // ignore mkdir collision on already-existing directory
    }
  }
  emitChange('upload', [dest])
}

async function enqueueUploads(
  items: { file: File; relativePath: string }[],
  dest: string,
  policy: 'overwrite' | 'skip' | 'keep_both',
  emptyDirs: string[] = []
) {
  if (!dest) return
  if (emptyDirs.length > 0) {
    await createNestedEmptyDirs(dest, emptyDirs)
  }
  for (const it of items) {
    const id = `up-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`
    const rawRel = (it.relativePath || it.file.name).replace(/\\/g, '/')
    const rel = rawRel && rawRel !== it.file.name ? rawRel : ''
    const item = reactive<ClientUploadItem>({
      id,
      name: it.file.name,
      dest,
      relativePath: rel,
      sizeBytes: it.file.size,
      loadedBytes: 0,
      percent: 0,
      speedBytesSec: 0,
      etaSeconds: 0,
      status: 'queued',
    })
    uploads.value.unshift(item)
    pendingUploadPayloads.set(id, { file: it.file, relativePath: rel, dest, policy })
  }
  drainUploadQueue()
}

function cancelUpload(id: string) {
  const item = uploads.value.find((u) => u.id === id)
  if (!item) return
  if (item.status === 'queued') {
    pendingUploadPayloads.delete(id)
    item.status = 'cancelled'
  } else if (item.xhr) {
    item.xhr.abort()
  }
}

function removeUpload(id: string) {
  uploads.value = uploads.value.filter((u) => u.id !== id)
}

function clearUploads() {
  uploads.value = uploads.value.filter((u) => u.status === 'uploading' || u.status === 'queued')
}

async function triggerDownload(paths: string[], label?: string, sizeHint = 0) {
  if (paths.length === 0) return
  const dlName =
    label ||
    (paths.length === 1
      ? paths[0].split('/').filter(Boolean).pop() || 'download'
      : `download-${paths.length}-items.zip`)

  const item = reactive<ClientDownloadItem>({
    id: `dl-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
    name: dlName,
    paths: paths.slice(),
    status: 'downloading',
    sizeBytes: sizeHint,
    loadedBytes: 0,
    startedAt: new Date().toISOString(),
  })
  downloads.value.unshift(item)

  const qs = new URLSearchParams()
  for (const p of paths) qs.append('path', p)
  const url = `/api/v1/storage/files/download?${qs.toString()}`

  try {
    const headRes = await fetch(url, { method: 'HEAD' })
    if (!headRes.ok) {
      let msg = formatServerError('', headRes.status)
      try {
        const errRes = await fetch(url, { method: 'GET' })
        if (!errRes.ok) {
          msg = formatServerError(await errRes.text(), errRes.status)
        }
      } catch {
        // use status message
      }
      throw new Error(msg)
    }

    const clHeader = headRes.headers.get('Content-Length')
    const parsedLen = clHeader ? Number.parseInt(clHeader, 10) : 0
    if (Number.isFinite(parsedLen) && parsedLen > 0) {
      item.sizeBytes = parsedLen
      item.loadedBytes = parsedLen
    }

    const a = document.createElement('a')
    a.href = url
    a.download = dlName
    a.style.display = 'none'
    document.body.appendChild(a)
    a.click()
    a.remove()

    item.status = 'completed'
    if (item.loadedBytes === 0 && item.sizeBytes > 0) {
      item.loadedBytes = item.sizeBytes
    }
  } catch (err: any) {
    item.status = 'failed'
    item.error = err?.message || 'Download failed.'
    monitorTab.value = 'download'
    monitorOpen.value = true
    focusSeq.value++
  }
}

function removeDownload(id: string) {
  downloads.value = downloads.value.filter((d) => d.id !== id)
}

function clearDownloads() {
  downloads.value = downloads.value.filter((d) => d.status === 'downloading')
}

function openMonitor(tab?: 'upload' | 'download' | 'background') {
  if (tab) monitorTab.value = tab
  monitorOpen.value = true
  focusSeq.value++
}

function closeMonitor() {
  monitorOpen.value = false
}

const activeUploads = computed(() =>
  uploads.value.filter((u) => u.status === 'uploading' || u.status === 'queued')
)
const activeDownloads = computed(() => downloads.value.filter((d) => d.status === 'downloading'))
const activeTasks = computed(() =>
  tasks.value.filter((t) => t.status === 'running' || t.status === 'queued')
)
const activeCount = computed(
  () => activeUploads.value.length + activeDownloads.value.length + activeTasks.value.length
)
const hasItems = computed(
  () => uploads.value.length > 0 || downloads.value.length > 0 || tasks.value.length > 0
)
const latestFloatingTask = computed<FileTask | null>(
  () => tasks.value.find((t) => t.status === 'running' || t.status === 'queued') ?? null
)
const latestFloatingUpload = computed<ClientUploadItem | null>(
  () => uploads.value.find((u) => u.status === 'uploading' || u.status === 'queued') ?? null
)

export function useFileTaskStore() {
  return {
    uploads,
    downloads,
    tasks,
    monitorOpen,
    monitorTab,
    focusSeq,
    lastChange,
    activeUploads,
    activeDownloads,
    activeTasks,
    activeCount,
    hasItems,
    latestFloatingTask,
    latestFloatingUpload,
    startPolling,
    stopPolling,
    loadTasks,
    enqueueTask,
    cancelTask,
    removeTask,
    clearTasks,
    enqueueUploads,
    cancelUpload,
    removeUpload,
    clearUploads,
    triggerDownload,
    removeDownload,
    clearDownloads,
    openMonitor,
    closeMonitor,
  }
}
