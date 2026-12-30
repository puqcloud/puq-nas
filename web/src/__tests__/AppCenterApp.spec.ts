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
})
