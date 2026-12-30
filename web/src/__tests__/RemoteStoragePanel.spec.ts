// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RemoteStoragePanel from '../components/RemoteStoragePanel.vue'

describe('RemoteStoragePanel', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        json: async () => ({ items: [] }),
      }),
    )
  })

  it('shows File Manager and VMM consumer scopes for NFS and hides File Manager scope for PBS', async () => {
    const wrapper = mount(RemoteStoragePanel)
    await flushPromises()

    const addBtn = wrapper.findAll('button').find((b) => b.text().includes('Add Remote Storage'))
    expect(addBtn).toBeTruthy()
    await addBtn!.trigger('click')

    expect(wrapper.text()).toContain('Usage & Integration (Target Consumers)')
    expect(wrapper.text()).toContain('File Manager (Mount in system')
    expect(wrapper.text()).toContain('Container Manager')
    expect(wrapper.text()).toContain('File Manager Access')

    const select = wrapper.find('select')
    await select.setValue('pbs')
    await flushPromises()

    expect(wrapper.text()).toContain('cannot be mounted as a POSIX folder in File Manager')
    expect(wrapper.text()).not.toContain('File Manager Access')
    expect(wrapper.text()).toContain('Container Manager')
  })

  it('shows Install PBS Client button when a PBS target reports missing binary', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        json: async () => ({
          items: [
            {
              id: 'pbs-1',
              name: 'pbs',
              type: 'pbs',
              pbs_server: '192.168.131.8:8007',
              pbs_datastore: '1000',
              online: false,
              error: 'proxmox-backup-client is not installed',
              scopes: ['vm_manager', 'containers'],
            },
          ],
        }),
      }),
    )

    const wrapper = mount(RemoteStoragePanel)
    await flushPromises()

    expect(wrapper.text()).toContain('proxmox-backup-client is not installed')
    expect(wrapper.text()).toContain('Install PBS Client')
  })
})
