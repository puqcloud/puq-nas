// SPDX-License-Identifier: GPL-3.0-or-later

import { onBeforeUnmount, onMounted, ref } from 'vue'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'

export interface ContainerLiveStats {
  id: string
  name: string
  project?: string
  service?: string
  state: string
  effective_status?: string
  health?: string
  restarting?: boolean
  restart_count?: number
  exit_code?: number
  has_healthcheck?: boolean
  running: boolean
  cpu_percent: number
  memory_used: number
  memory_limit: number
  memory_percent: number
  net_rx_bytes: number
  net_tx_bytes: number
  net_rx_bps: number
  net_tx_bps: number
  block_read: number
  block_write: number
  block_read_bps: number
  block_write_bps: number
  pids: number
}

const LIVE_FIELDS = [
  'cpu_percent',
  'memory_used',
  'memory_limit',
  'memory_percent',
  'net_rx_bytes',
  'net_tx_bytes',
  'net_rx_bps',
  'net_tx_bps',
  'block_read',
  'block_write',
  'block_read_bps',
  'block_write_bps',
  'pids',
] as const

const STATUS_FIELDS = [
  'state',
  'effective_status',
  'health',
  'restarting',
  'restart_count',
  'exit_code',
  'has_healthcheck',
] as const

/** Merge a live stats row into a container row without clobbering static fields. */
export function mergeLiveStats<T extends Record<string, any>>(target: T, stat: ContainerLiveStats): T {
  for (const field of LIVE_FIELDS) {
    const value = (stat as Record<string, any>)[field]
    if (typeof value === 'number') {
      ;(target as Record<string, any>)[field] = value
    }
  }
  for (const field of STATUS_FIELDS) {
    const value = (stat as Record<string, any>)[field]
    if (value !== undefined && value !== null) {
      ;(target as Record<string, any>)[field] = value
    }
  }
  return target
}

export function formatBps(bytesPerSec: number): string {
  const v = Number(bytesPerSec || 0)
  if (!v || v <= 0) return '0 B/s'
  if (v < 1024) return `${v.toFixed(0)} B/s`
  if (v < 1024 * 1024) return `${(v / 1024).toFixed(1)} KiB/s`
  if (v < 1024 * 1024 * 1024) return `${(v / (1024 * 1024)).toFixed(2)} MiB/s`
  return `${(v / (1024 * 1024 * 1024)).toFixed(2)} GiB/s`
}

export interface UseContainerLiveStatsOptions {
  /** Return true when polling should be active (current section needs live metrics). */
  active: () => boolean
  intervalMs?: number
  onUpdate?: (rows: ContainerLiveStats[]) => void
}

/**
 * Polls the batch container stats endpoint. Polling pauses while the browser tab is hidden
 * and resumes immediately when it becomes visible again.
 */
export function useContainerLiveStats(options: UseContainerLiveStatsOptions) {
  const statsById = ref<Record<string, ContainerLiveStats>>({})
  const updatedAt = ref('')
  const loading = ref(false)
  const error = ref('')
  let timer: number | null = null
  let inflight = false

  async function refresh(): Promise<void> {
    if (!options.active()) return
    if (typeof document !== 'undefined' && document.hidden) return
    if (inflight) return
    inflight = true
    loading.value = true
    try {
      const res = await fetchWithTimeout('/api/v1/docker/containers/stats', { credentials: 'include', cache: 'no-store' }, 8000)
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      const data = await res.json()
      const rows = (data.stats || []) as ContainerLiveStats[]
      const map: Record<string, ContainerLiveStats> = {}
      for (const row of rows) {
        if (row?.id) map[row.id] = row
      }
      statsById.value = map
      updatedAt.value = data.updated_at || new Date().toISOString()
      error.value = ''
      options.onUpdate?.(rows)
    } catch (e: unknown) {
      error.value = e instanceof Error ? e.message : 'Failed to load container stats'
    } finally {
      inflight = false
      loading.value = false
    }
  }

  function onVisibilityChange() {
    if (!document.hidden) void refresh()
  }

  onMounted(() => {
    document.addEventListener('visibilitychange', onVisibilityChange)
    timer = window.setInterval(() => {
      void refresh()
    }, options.intervalMs || 2500)
  })

  onBeforeUnmount(() => {
    document.removeEventListener('visibilitychange', onVisibilityChange)
    if (timer !== null) {
      window.clearInterval(timer)
      timer = null
    }
  })

  return { statsById, updatedAt, loading, error, refresh }
}
