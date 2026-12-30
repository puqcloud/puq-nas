// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import CMDeleteProjectModal from '../components/container-manager/CMDeleteProjectModal.vue'

describe('CMDeleteProjectModal', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows removable images and hides quota volume section when no vdisks exist', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        json: async () => ({
          vdisks: [],
          removable_images: [{ id: 'img-1', reference: 'nginx:alpine', size_bytes: 20 * 1024 * 1024 }],
          shared_images: [{ id: 'img-2', reference: 'postgres:16', used_by: ['other-stack'] }],
          reclaimable_bytes: 20 * 1024 * 1024,
        }),
      }),
    )

    const wrapper = mount(CMDeleteProjectModal, {
      props: {
        open: true,
        project: { id: 'p-1', name: 'my-stack' },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('Delete Project: my-stack')
    expect(wrapper.text()).toContain('1 image(s), 20.0 MiB')
    expect(wrapper.text()).toContain('1 shared image(s) used by other containers/projects will be kept safely.')
    expect(wrapper.text()).not.toContain('Quota Volumes attached to this project')
  })

  it('shows Quota Volumes section when vdisks exist and emits queued on async delete', async () => {
    const fetchMock = vi.fn().mockImplementation((url: string) => {
      if (url.includes('/delete-preview')) {
        const body = {
          vdisks: [{ id: 'vd-1', name: 'pgdata', image_path: '/mnt/pool/volumes/vd-1/disk.img', quota_bytes: 1024 * 1024 * 1024 }],
          removable_images: [],
          shared_images: [],
          reclaimable_bytes: 0,
        }
        return Promise.resolve({
          ok: true,
          json: async () => body,
          text: async () => JSON.stringify(body),
        })
      }
      const delBody = { operation: { id: 'op-del-1', kind: 'project_delete', status: 'queued' } }
      return Promise.resolve({
        ok: true,
        json: async () => delBody,
        text: async () => JSON.stringify(delBody),
      })
    })
    vi.stubGlobal('fetch', fetchMock)

    const wrapper = mount(CMDeleteProjectModal, {
      props: {
        open: true,
        project: { id: 'p-1', name: 'my-stack' },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('Quota Volumes attached to this project')
    expect(wrapper.text()).toContain('pgdata')

    const confirmBtn = wrapper.findAll('button').find((b) => b.text().includes('Confirm Delete'))
    expect(confirmBtn).toBeTruthy()
    await confirmBtn!.trigger('click')
    await flushPromises()

    expect(wrapper.emitted('queued')).toBeTruthy()
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/docker/projects/p-1?'),
      expect.objectContaining({ method: 'DELETE' }),
    )
  })
})
