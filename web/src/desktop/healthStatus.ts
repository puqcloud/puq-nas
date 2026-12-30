// SPDX-License-Identifier: GPL-3.0-or-later

export interface ServiceHealthItem {
  id: string
  name?: string
  state?: string
  enabled?: boolean
  critical?: boolean
  health_detail?: string
}

export interface NasHealthSummary {
  tone: 'healthy' | 'syncing' | 'warn' | 'degraded'
  label: string
  summary: string
  unhealthyServiceIds: string[]
}

export function findUnhealthyServices(services: ServiceHealthItem[]): ServiceHealthItem[] {
  return services.filter((s) => {
    if (s.enabled === false) return false
    const st = (s.state || '').toLowerCase()
    if (st && st !== 'running') return true
    const detail = (s.health_detail || '').toLowerCase()
    if (
      detail.includes('degraded') ||
      detail.includes('unresponsive') ||
      detail.includes('unhealthy') ||
      detail.includes('stalled') ||
      detail.includes('failed')
    ) {
      return true
    }
    return false
  })
}

export function deriveStorageHealthTone(
  storageOverview: { state?: string; health_status?: string; health_summary?: string; pools?: Array<{ health_status?: string; state?: string }>; volumes?: Array<{ state?: string; pool_health_status?: string; read_only?: boolean }> } | null,
  storageFetchError: boolean,
  storageLoadAttempted: boolean,
  md0RO: boolean,
): 'healthy' | 'syncing' | 'warn' | 'degraded' {
  if (storageFetchError || (!storageOverview && storageLoadAttempted)) return 'degraded'
  if (storageOverview?.pools?.some((p) => p.health_status === 'crashed' || p.state === 'critical')) return 'degraded'
  if (storageOverview?.volumes?.some((v) => v.state === 'critical' || v.pool_health_status === 'crashed' || Boolean(v.read_only))) return 'degraded'
  const st = storageOverview?.state || storageOverview?.health_status || ''
  if (st === 'critical' || st === 'crashed' || st === 'degraded') return 'degraded'
  if (['syncing', 'synchronizing', 'scrubbing', 'defragmenting', 'resyncing', 'repairing', 'replacing', 'expanding', 'reshaping', 'creating', 'removing'].includes(st)) {
    return 'syncing'
  }
  if (st === 'warning' || st === 'locked' || !md0RO) return 'warn'
  return 'healthy'
}

export function deriveServiceHealthOverride(
  services: ServiceHealthItem[],
  servicesError: boolean,
): { tone: 'warn' | 'degraded'; label: string; summary: string; ids: string[] } | null {
  if (servicesError && services.length === 0) {
    return {
      tone: 'degraded',
      label: 'Services Unreachable',
      summary: 'Unable to query system service health.',
      ids: [],
    }
  }
  const unhealthy = findUnhealthyServices(services)
  if (unhealthy.length === 0) return null
  const names = unhealthy.map((s) => s.name || s.id).join(', ')
  const initializingOnly = unhealthy.every((s) =>
    (s.health_detail || '').toLowerCase().startsWith('initializing:') || (s.state || '').toLowerCase() === 'starting',
  )
  return {
    tone: initializingOnly ? 'warn' : 'degraded',
    label: initializingOnly ? 'Starting Services' : 'Service Degraded',
    summary: initializingOnly
      ? `Services initializing: ${names}.`
      : `Service issue detected: ${names}.`,
    ids: unhealthy.map((s) => s.id),
  }
}
