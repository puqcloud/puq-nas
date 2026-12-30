// SPDX-License-Identifier: GPL-3.0-or-later

import { fetchWithTimeout } from '../utils/fetchWithTimeout'

export class ApiError extends Error {
  status: number
  code?: string
  requestId?: string

  constructor(message: string, status: number, code?: string, requestId?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.requestId = requestId
  }
}

export interface ApiRequestOptions extends RequestInit {
  timeoutMs?: number
}

function buildHeaders(init?: RequestInit): Headers {
  const headers = new Headers(init?.headers || {})
  const method = (init?.method || 'GET').toUpperCase()
  if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS') {
    if (!headers.has('X-PUQ-CSRF')) {
      headers.set('X-PUQ-CSRF', '1')
    }
    if (init?.body && typeof init.body === 'string' && !headers.has('Content-Type')) {
      headers.set('Content-Type', 'application/json')
    }
  }
  return headers
}

export async function apiRequest(url: string, options: ApiRequestOptions = {}): Promise<Response> {
  const { timeoutMs, ...init } = options
  const method = (init.method || 'GET').toUpperCase()
  const isMutation = method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS'
  const effectiveTimeout = timeoutMs ?? (isMutation ? 30000 : 12000)

  return fetchWithTimeout(
    url,
    {
      credentials: 'include',
      cache: isMutation ? undefined : 'no-store',
      ...init,
      headers: buildHeaders(init),
    },
    effectiveTimeout,
  )
}

export async function apiJson<T = unknown>(url: string, options: ApiRequestOptions = {}): Promise<T> {
  const res = await apiRequest(url, options)
  const text = await res.text()
  let parsed: Record<string, unknown> = {}
  if (text.trim()) {
    try {
      parsed = JSON.parse(text) as Record<string, unknown>
    } catch {
      if (!res.ok) {
        throw new ApiError(text.trim() || `HTTP ${res.status}`, res.status)
      }
      return text as unknown as T
    }
  }
  if (!res.ok) {
    const msg =
      (typeof parsed.error === 'string' && parsed.error) ||
      (typeof parsed.message === 'string' && parsed.message) ||
      `HTTP ${res.status}`
    throw new ApiError(
      msg,
      res.status,
      typeof parsed.code === 'string' ? parsed.code : undefined,
      typeof parsed.request_id === 'string' ? parsed.request_id : undefined,
    )
  }
  return parsed as T
}
