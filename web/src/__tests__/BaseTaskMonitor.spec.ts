import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import BaseTaskMonitor from '../components/BaseTaskMonitor.vue'

describe('BaseTaskMonitor', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        new Response(
          JSON.stringify({
            jobs: [
              {
                id: 'job-000001',
                zone: 'vmm',
                title: 'Migrate VM 101',
                type: 'vm_migrate',
                target: 'vm-101',
                status: 'running',
                progress: 42,
                cancellable: true,
              },
            ],
          }),
          { status: 200 },
        ),
      ),
    )
  })

  it('renders zone tabs and active task progress', async () => {
    const wrapper = mount(BaseTaskMonitor, { props: { open: true } })
    await new Promise((r) => setTimeout(r, 20))
    expect(wrapper.text()).toContain('Clear Finished')
    expect(wrapper.text()).toContain('1 active')
    expect(wrapper.text()).toContain('Migrate VM 101')
    expect(wrapper.text()).toContain('42%')
  })
})
