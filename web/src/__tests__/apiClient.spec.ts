// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiJson } from '../api/client'

describe('apiJson client', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('adds X-PUQ-CSRF and JSON Content-Type for mutating requests', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ ok: true }),
    })
    vi.stubGlobal('fetch', fetchMock)

    const res = await apiJson<{ ok: boolean }>('/api/v1/system/test', {
      method: 'POST',
      body: JSON.stringify({ name: 'demo' }),
    })

    expect(res.ok).toBe(true)
    const [, init] = fetchMock.mock.calls[0]
    const headers = new Headers(init.headers)
    expect(headers.get('X-PUQ-CSRF')).toBe('1')
    expect(headers.get('Content-Type')).toBe('application/json')
  })

  it('throws ApiError with status and message on error response', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: false,
        status: 409,
        text: async () => JSON.stringify({ error: 'pool is busy', code: 'CONFLICT', request_id: 'req-1' }),
      }),
    )

    await expect(apiJson('/api/v1/docker/storages')).rejects.toMatchObject({
      name: 'ApiError',
      status: 409,
      message: 'pool is busy',
      code: 'CONFLICT',
      requestId: 'req-1',
    })
    expect(new ApiError('x', 400)).toBeInstanceOf(Error)
  })
})
