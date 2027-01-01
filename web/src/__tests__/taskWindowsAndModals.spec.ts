// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, it, expect, vi, afterEach } from 'vitest'
import { DESKTOP_APPS } from '../desktop/useWindowManager'
import { useFileTaskStore } from '../desktop/useFileTaskStore'

describe('Task Monitor Window Uniform Sizing', () => {
  it('sets all task monitor windows to uniform wide dimensions (820x540, min 680x360)', () => {
    const taskIds = ['file-tasks', 'docker-tasks', 'vm-tasks', 'system-tasks'] as const
    for (const id of taskIds) {
      const def = DESKTOP_APPS.find((a) => a.id === id)
      expect(def, `missing app def for ${id}`).toBeTruthy()
      expect(def?.defaultWidth).toBe(820)
      expect(def?.defaultHeight).toBe(540)
      expect(def?.minWidth).toBe(680)
      expect(def?.minHeight).toBe(360)
      expect(def?.defaultPosition).toBe('top-right')
    }
  })
})

describe('useFileTaskStore download completion reactivity', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('drops activeDownloadCount back to 0 when triggerDownload finishes', async () => {
    const blob = new Blob(['hello world'], { type: 'text/plain' })
    const fetchMock = vi.fn().mockImplementation((_url: string, init?: RequestInit) => {
      if (init?.method === 'HEAD') {
        return Promise.resolve(
          new Response(null, {
            status: 200,
            headers: { 'Content-Length': String(blob.size) },
          }),
        )
      }
      return Promise.resolve(
        new Response(blob, {
          status: 200,
          headers: { 'Content-Length': String(blob.size) },
        }),
      )
    })
    vi.stubGlobal('fetch', fetchMock)
    if (!URL.createObjectURL) {
      Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), writable: true })
    }
    if (!URL.revokeObjectURL) {
      Object.defineProperty(URL, 'revokeObjectURL', { value: vi.fn(), writable: true })
    }

    const store = useFileTaskStore()
    store.clearDownloads()
    await store.triggerDownload(['/home/test/hello.txt'], 'hello.txt')

    expect(store.activeDownloads.value.length).toBe(0)
    expect(store.downloads.value[0]?.status).toBe('completed')
  })
})
