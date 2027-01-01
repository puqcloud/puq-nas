import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import AppCenterApp from '../apps/AppCenterApp.vue'

describe('AppCenterApp', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.includes('/api/v1/apps/catalog')) {
          return new Response(JSON.stringify({ apps: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/settings')) {
          return new Response(JSON.stringify({ package_sources: [], developer_mode: false }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/updates/check')) {
          return new Response(JSON.stringify({ updates: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/apps')) {
          return new Response(JSON.stringify({ apps: [] }), { status: 200 })
        }
        return new Response(JSON.stringify({}), { status: 200 })
      }),
    )
  })

  it('renders App Center without blocking window overlay after initial load', async () => {
    const wrapper = mount(AppCenterApp, {
      props: { isAdmin: true, allowedApps: ['app_center'] },
      global: { stubs: { PuqLoader: true, WindowLoaderOverlay: true } },
    })
    await new Promise((r) => setTimeout(r, 20))
    expect(wrapper.text()).toContain('All Packages')
    const overlay = wrapper.findComponent({ name: 'WindowLoaderOverlay' })
    expect(overlay.exists()).toBe(true)
    expect(overlay.props('loading')).toBe(false)
  })

  it('shows live Uninstalling status on app card and detail view while operation runs', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.includes('/api/v1/apps/operations')) {
          return new Response(
            JSON.stringify({
              operations: [
                {
                  job_id: 'app-demo-1',
                  app_id: 'demo-app',
                  app_name: 'Demo App',
                  operation: 'uninstall',
                  state: 'running',
                  stage: 'stopping_containers',
                  message: 'Stopping containers...',
                  percent: 35,
                  step_index: 1,
                  step_total: 4,
                  updated_at: '2026-12-30T12:00:00Z',
                },
              ],
            }),
            { status: 200 },
          )
        }
        if (url.includes('/api/v1/apps/catalog')) {
          return new Response(JSON.stringify({ packages: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/settings')) {
          return new Response(JSON.stringify({ package_sources: [], developer_mode: false }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/engine')) {
          return new Response(JSON.stringify({ engine: { state: 'running', volume_id: 'v1' }, volumes: [], roles: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/images')) {
          return new Response(JSON.stringify({ images: [], total_count: 0, total_bytes: 0, reclaimable_count: 0, reclaimable_bytes: 0 }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/gpus')) {
          return new Response(JSON.stringify({ gpus: [] }), { status: 200 })
        }
        if (url === '/api/v1/apps') {
          return new Response(
            JSON.stringify({
              apps: [
                {
                  id: 'demo-app',
                  name: 'Demo App',
                  version: '1.0.0',
                  category: 'Utilities',
                  developer: 'PUQ',
                  description: 'Demo',
                  execution_mode: 'shared-service',
                  status: 'running',
                  health: 'ok',
                  docker_access: 'none',
                  windows: [],
                  installed_at: '2026-12-30T10:00:00Z',
                },
              ],
            }),
            { status: 200 },
          )
        }
        return new Response(JSON.stringify({}), { status: 200 })
      }),
    )

    const wrapper = mount(AppCenterApp, {
      props: { isAdmin: true },
      global: { stubs: { PuqLoader: true, WindowLoaderOverlay: true } },
    })
    await new Promise((r) => setTimeout(r, 30))
    expect(wrapper.text()).toContain('Uninstalling')
    expect(wrapper.text()).toContain('35%')
    wrapper.unmount()
  })

  it('honors initialSection and surfaces available catalog updates', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.includes('/api/v1/apps/operations')) {
          return new Response(JSON.stringify({ operations: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/catalog')) {
          return new Response(
            JSON.stringify({
              packages: [
                {
                  id: 'puq-nas-app-backup-center',
                  name: 'Backup Center',
                  version: '1.1.0',
                  category: 'Backup',
                  developer: 'PUQ Software',
                  description: 'Backup platform',
                  installed: true,
                  installed_version: '1.1.0-dev',
                  update_available: true,
                },
              ],
            }),
            { status: 200 },
          )
        }
        if (url.includes('/api/v1/apps/settings')) {
          return new Response(JSON.stringify({ package_sources: [], developer_mode: false }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/engine')) {
          return new Response(JSON.stringify({ engine: { state: 'running', volume_id: 'v1' }, volumes: [], roles: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/images')) {
          return new Response(JSON.stringify({ images: [], total_count: 0, total_bytes: 0, reclaimable_count: 0, reclaimable_bytes: 0 }), { status: 200 })
        }
        if (url.includes('/api/v1/apps/gpus')) {
          return new Response(JSON.stringify({ gpus: [] }), { status: 200 })
        }
        if (url === '/api/v1/apps') {
          return new Response(
            JSON.stringify({
              apps: [
                {
                  id: 'puq-nas-app-backup-center',
                  name: 'Backup Center',
                  version: '1.1.0-dev',
                  category: 'Backup',
                  developer: 'PUQ Software',
                  description: 'Backup platform',
                  execution_mode: 'shared-service',
                  status: 'running',
                  health: 'ok',
                  docker_access: 'readonly',
                  windows: [],
                  installed_at: '2026-12-30T10:00:00Z',
                },
              ],
            }),
            { status: 200 },
          )
        }
        return new Response(JSON.stringify({}), { status: 200 })
      }),
    )

    const wrapper = mount(AppCenterApp, {
      props: { isAdmin: true, initialSection: 'installed' },
      global: { stubs: { PuqLoader: true, WindowLoaderOverlay: true } },
    })
    await new Promise((r) => setTimeout(r, 30))
    expect(wrapper.text()).toContain('Backup Center')
    expect(wrapper.text()).toContain('Update Available')
    wrapper.unmount()
  })
})
