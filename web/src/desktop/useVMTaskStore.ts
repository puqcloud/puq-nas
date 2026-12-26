import { computed, reactive } from 'vue'
import type { VMOperation } from './vmmTypes'
import { pushToast } from './useToastStore'
import { onServerEvent, useEventStreamStatus } from './useEventStream'

const state = reactive<{
  operations: VMOperation[]
  datastoreNames: Record<string, string>
  loaded: boolean
  sseConnected: boolean
  lastCompletedSeq: number
  recentlyDeletedVMs: Record<string, number>
}>({
  operations: [],
  datastoreNames: {},
  loaded: false,
  sseConnected: false,
  lastCompletedSeq: 0,
  recentlyDeletedVMs: {},
})

let datastoresLoadedAt = 0
async function refreshDatastoreNames(force = false) {
  if (!force && Date.now() - datastoresLoadedAt < 15000 && Object.keys(state.datastoreNames).length > 0) {
    return
  }
  try {
    const res = await fetch('/api/v1/vms/datastores', { credentials: 'include' })
    if (!res.ok) return
    const data = await res.json()
    const map: Record<string, string> = {}
    for (const ds of data.datastores || []) {
      if (ds?.id && ds?.name) map[ds.id] = ds.name
    }
    state.datastoreNames = map
    datastoresLoadedAt = Date.now()
  } catch {
    // ignore
  }
}

export function storageNameById(id?: string): string {
  if (!id) return ''
  return state.datastoreNames[id] || id
}

const finishedListeners = new Set<(op: VMOperation) => void>()

export function onVMOperationFinished(cb: (op: VMOperation) => void): () => void {
  finishedListeners.add(cb)
  return () => {
    finishedListeners.delete(cb)
  }
}

export function markVMRecentlyDeleted(vmUuid: string) {
  if (!vmUuid) return
  state.recentlyDeletedVMs[vmUuid] = Date.now()
  window.setTimeout(() => {
    delete state.recentlyDeletedVMs[vmUuid]
  }, 8000)
}

export function formatVMOpLabel(op: VMOperation): string {
  const cleanPhase = (op.phase || op.title || 'Working').replace(/\s*\(\d+(?:\.\d+)?%\)\s*$/g, '').trim()
  const pct = Math.round(op.percent || 0)
  return `${cleanPhase} (${pct}%)`
}

let unsubscribeStream: (() => void) | null = null
let pollTimer: number | null = null
let refreshInFlight = false
let refreshQueued = false
const seenFinished = new Set<string>()
let initialLoadDone = false
const uploadXhrs = new Map<string, XMLHttpRequest>()
const uploadXhrsByTarget = new Map<string, { clientOpId: string; xhr: XMLHttpRequest }>()

function deduplicateClientISOUploads(ops: VMOperation[]): VMOperation[] {
  const activeServerTargets = new Set<string>()
  for (const op of ops) {
    if (!op.id.startsWith('iso-upload-') && op.kind === 'iso_upload' && op.target_id) {
      const targetKey = `${op.storage_id || op.target_storage_id || ''}:${op.target_id}`
      activeServerTargets.add(targetKey)
      const tracked = uploadXhrsByTarget.get(targetKey)
      if (tracked && tracked.clientOpId !== op.id) {
        uploadXhrs.delete(tracked.clientOpId)
        uploadXhrs.set(op.id, tracked.xhr)
        tracked.clientOpId = op.id
      }
    }
  }
  return ops.filter((op) => {
    if (op.id.startsWith('iso-upload-') && op.kind === 'iso_upload' && op.target_id) {
      const targetKey = `${op.storage_id || op.target_storage_id || ''}:${op.target_id}`
      if (activeServerTargets.has(targetKey)) {
        return false
      }
    }
    return true
  })
}

function reconcileTransitions(ops: VMOperation[]) {
  if (!initialLoadDone) {
    for (const op of ops) {
      if (op.status !== 'running' && op.status !== 'queued') {
        seenFinished.add(op.id)
      }
    }
    initialLoadDone = true
    return
  }
  let anyCompleted = false
  for (const op of ops) {
    if (op.status === 'running' || op.status === 'queued') continue
    if (seenFinished.has(op.id)) continue
    seenFinished.add(op.id)
    anyCompleted = true
    if (op.status === 'completed') {
      if (op.kind === 'vm_delete' && op.vm_uuid) {
        markVMRecentlyDeleted(op.vm_uuid)
      }
      for (const cb of finishedListeners) {
        try {
          cb(op)
        } catch {
          // ignore listener errors
        }
      }
      pushToast({
        id: `vmop-done-${op.id}`,
        title: op.title,
        message: op.result_summary || 'Task completed.',
        kind: 'success',
      })
    } else if (op.status === 'failed') {
      for (const cb of finishedListeners) {
        try {
          cb(op)
        } catch {
          // ignore listener errors
        }
      }
      pushToast({
        id: `vmop-fail-${op.id}`,
        title: op.title,
        message: op.error || 'Task failed.',
        kind: 'warning',
        durationMs: 7000,
      })
    }
  }
  if (anyCompleted) {
    state.lastCompletedSeq += 1
  }
}

export function upsertVMOperation(op: VMOperation) {
  if (!op || !op.id) return
  const idx = state.operations.findIndex((o) => o.id === op.id)
  if (idx >= 0) {
    state.operations[idx] = op
  } else {
    state.operations.unshift(op)
  }
  state.operations = deduplicateClientISOUploads(state.operations)
  state.operations.sort((a, b) => (a.started_at < b.started_at ? 1 : -1))
  reconcileTransitions(state.operations)
}

export function useVMTaskStore() {
  const { sseConnected } = useEventStreamStatus()

  async function refreshOperations() {
    if (refreshInFlight) {
      refreshQueued = true
      return
    }
    refreshInFlight = true
    try {
      const res = await fetch('/api/v1/vms/operations', { credentials: 'include' })
      if (res.status === 401 || res.status === 403) {
        stopStream(true)
        return
      }
      if (!res.ok) return
      const data = await res.json()
      if (Array.isArray(data.operations)) {
        state.operations = deduplicateClientISOUploads(data.operations)
        state.loaded = true
        reconcileTransitions(state.operations)
      }
    } catch {
      // ignore transient poll errors
    } finally {
      refreshInFlight = false
      if (refreshQueued) {
        refreshQueued = false
        void refreshOperations()
      }
    }
  }

  function startStream() {
    if (!state.loaded) {
      void refreshOperations()
    }
    void refreshDatastoreNames()
    if (!unsubscribeStream) {
      unsubscribeStream = onServerEvent('vm.tasks', (payload: any) => {
        state.sseConnected = sseConnected.value
        const op = payload?.operation
        if (op && op.id) {
          upsertVMOperation(op)
        } else {
          void refreshOperations()
        }
      })
    }
    if (!pollTimer) {
      pollTimer = window.setInterval(() => {
        state.sseConnected = sseConnected.value
        if (activeCount.value > 0 || !sseConnected.value) {
          void refreshOperations()
        }
      }, 1500)
    }
  }

  function stopStream(reset = false) {
    if (pollTimer !== null) {
      window.clearInterval(pollTimer)
      pollTimer = null
    }
    if (unsubscribeStream) {
      unsubscribeStream()
      unsubscribeStream = null
    }
    state.sseConnected = false
    if (reset) {
      for (const xhr of uploadXhrs.values()) {
        try {
          xhr.abort()
        } catch {
          // ignore
        }
      }
      uploadXhrs.clear()
      uploadXhrsByTarget.clear()
      state.operations = []
      state.loaded = false
      initialLoadDone = false
      seenFinished.clear()
    }
  }

  async function cancelOperation(id: string) {
    const xhr = uploadXhrs.get(id)
    if (xhr) {
      uploadXhrs.delete(id)
      for (const [tk, val] of uploadXhrsByTarget.entries()) {
        if (val.clientOpId === id || val.xhr === xhr) {
          uploadXhrsByTarget.delete(tk)
        }
      }
      xhr.abort()
      if (!id.startsWith('iso-upload-')) {
        await fetch(`/api/v1/vms/operations/${encodeURIComponent(id)}/cancel`, {
          method: 'POST',
          credentials: 'include',
        }).catch(() => {})
        await refreshOperations()
      } else {
        const idx = state.operations.findIndex((o) => o.id === id)
        if (idx >= 0) {
          state.operations[idx] = {
            ...state.operations[idx],
            status: 'cancelled',
            phase: 'Cancelled',
            finished_at: new Date().toISOString(),
          }
        }
      }
      return
    }
    await fetch(`/api/v1/vms/operations/${encodeURIComponent(id)}/cancel`, {
      method: 'POST',
      credentials: 'include',
    })
    await refreshOperations()
  }

  function enqueueISOUpload(files: File[], storageId: string, storageName: string, onDone?: () => void) {
    for (const file of files) {
      const clientOpId = `iso-upload-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
      const targetKey = `${storageId}:${file.name}`
      const op: VMOperation = {
        id: clientOpId,
        kind: 'iso_upload',
        title: `Upload ISO ${file.name} -> ${storageName || storageId}`,
        action: 'upload',
        storage_id: storageId,
        target_type: 'iso',
        target_id: file.name,
        target_storage_id: storageId,
        status: 'running',
        phase: 'Uploading...',
        percent: 0,
        bytes_done: 0,
        bytes_total: file.size,
        speed_bytes_sec: 0,
        eta_seconds: -1,
        can_cancel: true,
        started_at: new Date().toISOString(),
        lines: [],
      }
      upsertVMOperation(op)

      const fd = new FormData()
      fd.append('file', file)
      const xhr = new XMLHttpRequest()
      const tracker = { clientOpId, xhr }
      uploadXhrs.set(clientOpId, xhr)
      uploadXhrsByTarget.set(targetKey, tracker)
      const startedAt = Date.now()
      xhr.open(
        'POST',
        `/api/v1/vms/images/upload?storage_id=${encodeURIComponent(storageId)}&kind=iso&size=${encodeURIComponent(String(file.size))}`,
        true,
      )
      xhr.withCredentials = true

      xhr.upload.onprogress = (ev) => {
        if (!ev.lengthComputable) return
        const elapsed = Math.max(0.1, (Date.now() - startedAt) / 1000)
        const speed = Math.round(ev.loaded / elapsed)
        const eta = speed > 0 ? Math.max(0, Math.round((ev.total - ev.loaded) / speed)) : -1
        const pct = Math.min(99, Math.round((ev.loaded / ev.total) * 100))
        const activeId = tracker.clientOpId
        const existing = state.operations.find((o) => o.id === activeId)
        upsertVMOperation({
          ...(existing || op),
          id: activeId,
          percent: pct,
          bytes_done: ev.loaded,
          bytes_total: ev.total,
          speed_bytes_sec: speed,
          eta_seconds: eta,
          phase: `Uploading ${file.name}`,
        })
      }

      xhr.onload = () => {
        uploadXhrs.delete(tracker.clientOpId)
        uploadXhrs.delete(clientOpId)
        uploadXhrsByTarget.delete(targetKey)
        if (xhr.status >= 200 && xhr.status < 300) {
          seenFinished.add(clientOpId)
          state.operations = state.operations.filter((o) => o.id !== clientOpId)
          state.lastCompletedSeq += 1
          void refreshOperations()
          if (onDone) onDone()
        } else {
          let errMsg = `HTTP ${xhr.status}`
          try {
            const parsed = JSON.parse(xhr.responseText)
            if (parsed?.error) errMsg = parsed.error
          } catch {
            // ignore
          }
          const activeId = tracker.clientOpId
          const existing = state.operations.find((o) => o.id === activeId)
          upsertVMOperation({
            ...(existing || op),
            id: activeId,
            status: 'failed',
            phase: 'Failed',
            error: errMsg,
            can_cancel: false,
            finished_at: new Date().toISOString(),
          })
        }
      }

      xhr.onerror = () => {
        uploadXhrs.delete(tracker.clientOpId)
        uploadXhrs.delete(clientOpId)
        uploadXhrsByTarget.delete(targetKey)
        const activeId = tracker.clientOpId
        const existing = state.operations.find((o) => o.id === activeId)
        upsertVMOperation({
          ...(existing || op),
          id: activeId,
          status: 'failed',
          phase: 'Failed',
          error: 'Network error during upload',
          can_cancel: false,
          finished_at: new Date().toISOString(),
        })
      }

      xhr.onabort = () => {
        uploadXhrs.delete(tracker.clientOpId)
        uploadXhrs.delete(clientOpId)
        uploadXhrsByTarget.delete(targetKey)
      }

      xhr.send(fd)
    }
  }

  async function deleteOperation(id: string) {
    await fetch(`/api/v1/vms/operations/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      credentials: 'include',
    })
    await refreshOperations()
  }

  async function clearCompleted() {
    await fetch('/api/v1/vms/operations/clear-completed', {
      method: 'POST',
      credentials: 'include',
    })
    await refreshOperations()
  }

  const activeOperations = computed(() =>
    state.operations.filter((o) => o.status === 'running' || o.status === 'queued')
  )
  const activeCount = computed(() => activeOperations.value.length)

  function runningOpsForVM(vmUuid: string): VMOperation[] {
    return activeOperations.value.filter((o) => o.vm_uuid === vmUuid)
  }

  function runningOpForTarget(targetType: string, targetId: string, vmUuid?: string): VMOperation | undefined {
    return activeOperations.value.find(
      (o) =>
        o.target_type === targetType &&
        o.target_id === targetId &&
        (vmUuid === undefined || o.vm_uuid === vmUuid)
    )
  }

  function runningOpsForStorage(storageId: string): VMOperation[] {
    return activeOperations.value.filter(
      (o) => o.storage_id === storageId || o.target_storage_id === storageId
    )
  }

  return {
    state,
    activeOperations,
    activeCount,
    runningOpsForVM,
    runningOpForTarget,
    runningOpsForStorage,
    storageNameById,
    refreshDatastoreNames,
    refreshOperations,
    upsertOperation: upsertVMOperation,
    onOperationFinished: onVMOperationFinished,
    markVMRecentlyDeleted,
    formatVMOpLabel,
    startStream,
    stopStream,
    cancelOperation,
    enqueueISOUpload,
    deleteOperation,
    clearCompleted,
  }
}
