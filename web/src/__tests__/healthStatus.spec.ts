// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest'
import { deriveServiceHealthOverride, deriveStorageHealthTone, findUnhealthyServices } from '../desktop/healthStatus'

describe('healthStatus', () => {
  it('flags non-running or degraded enabled services', () => {
    const items = [
      { id: 'system', name: 'System', state: 'running', enabled: true, health_detail: 'stage=2' },
      { id: 'vm', name: 'Virtual Machine Manager', state: 'running', enabled: true, health_detail: 'vm manager lock unresponsive (degraded)' },
      { id: 'disabled-svc', name: 'Disabled', state: 'stopped', enabled: false },
    ]
    const bad = findUnhealthyServices(items)
    expect(bad.map((s) => s.id)).toEqual(['vm'])

    const ov = deriveServiceHealthOverride(items, false)
    expect(ov?.tone).toBe('degraded')
    expect(ov?.label).toBe('Service Degraded')
    expect(ov?.summary).toContain('Virtual Machine Manager')
  })

  it('reports warn when services are still initializing', () => {
    const items = [
      { id: 'vm', name: 'VM Service', state: 'running', enabled: true, health_detail: 'initializing: mounting_datastores' },
    ]
    expect(findUnhealthyServices(items)).toEqual([])
    expect(deriveServiceHealthOverride(items, false)).toBeNull()
  })

  it('reflects crashed or read-only storage as degraded', () => {
    expect(deriveStorageHealthTone({ pools: [{ health_status: 'crashed' }] }, false, true, true)).toBe('degraded')
    expect(deriveStorageHealthTone({ volumes: [{ read_only: true }] }, false, true, true)).toBe('degraded')
    expect(deriveStorageHealthTone(null, true, true, true)).toBe('degraded')
    expect(deriveStorageHealthTone({ health_status: 'healthy' }, false, true, true)).toBe('healthy')
  })
})
