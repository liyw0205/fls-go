import { afterEach, expect, it, vi } from 'vitest'
import { ApiClient, ApiError, newRequestRef } from '../../../web/src/api'

const object = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value)
afterEach(() => vi.unstubAllGlobals())

it('sends same-origin credentials, CSRF and a stable business request identity', async () => {
  const client = new ApiClient()
  client.csrf = 'a'.repeat(64)
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, data: { status: 'accepted' } }))
  vi.stubGlobal('fetch', fetcher)
  const reference = newRequestRef()
  await client.request('operations/id/reconcile', object, { method: 'POST', body: { action: 'verify' }, reference })
  const [url, options] = fetcher.mock.calls[0]!
  expect(url).toBe('/api/v1/operations/id/reconcile')
  expect(options).toMatchObject({ credentials: 'same-origin', cache: 'no-store', redirect: 'error', method: 'POST' })
  const headers = new Headers(options.headers)
  expect(headers.get('X-CSRF-Token')).toBe(client.csrf)
  expect(headers.get('X-Request-ID')).toBe(reference.request_id)
  expect(headers.get('Idempotency-Key')).toBe(reference.idempotency_key)
})

it.each(['https://example.test', '//example.test', '../health', 'health#fragment', 'health\\path', 'health%2f..'])('rejects non-local API paths: %s', async path => {
  const client = new ApiClient()
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(client.request(path, object)).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})

it.each([new Response('<html>secret</html>'), Response.json({ ok: true, data: null }), Response.json({ ok: false, error: { code: 'broken', message: 'secret' } })])('does not treat invalid successful responses as success', async response => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
  await expect(new ApiClient().request('health', object)).rejects.toMatchObject({ kind: 'read_error' })
})

it.each([409, 429, 503])('classifies structured HTTP %i without rendering server secrets', async status => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'storage_busy', message: 'private server value' } }, { status })))
  try { await new ApiClient().request('operations/id', object) } catch (error) {
    expect(error).toBeInstanceOf(ApiError)
    expect(String(error)).not.toContain('private server value')
    expect(error).toMatchObject({ status, kind: status === 409 ? 'conflict' : 'busy' })
  }
})

it('notifies session expiry and never automatically retries a write', async () => {
  const client = new ApiClient()
  client.onUnauthorized = vi.fn()
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'unauthenticated', message: 'Authentication required' } }, { status: 401 }))
  vi.stubGlobal('fetch', fetcher)
  await expect(client.request('operations/id/reconcile', object, { method: 'POST', reference: newRequestRef(), body: {} })).rejects.toMatchObject({ kind: 'unauthenticated' })
  expect(client.onUnauthorized).toHaveBeenCalledOnce()
  expect(fetcher).toHaveBeenCalledOnce()
})

it('preserves uncertainty after a business write loses its response', async () => {
  const fetcher = vi.fn().mockRejectedValue(new TypeError('synthetic private transport detail'))
  vi.stubGlobal('fetch', fetcher)
  const reference = newRequestRef()
  await expect(new ApiClient().request('operations/id/reconcile', object, { method: 'POST', body: {}, reference })).rejects.toMatchObject({ kind: 'unknown', reference })
  expect(fetcher).toHaveBeenCalledOnce()
})

it('cancels a read without submitting a business action', async () => {
  const controller = new AbortController()
  controller.abort()
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(new ApiClient().request('health', object, { signal: controller.signal })).rejects.toMatchObject({ kind: 'cancelled' })
  expect(fetcher).not.toHaveBeenCalled()
})

it('rejects oversized responses and marks only business writes unknown', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('x'.repeat(2 * 1024 * 1024 + 1))))
  await expect(new ApiClient().request('health', object)).rejects.toMatchObject({ kind: 'read_error' })
})

it('requires a saved identity before dispatching a business write', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(new ApiClient().request('jobs/id/cancel', object, { method: 'POST', body: {} })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})

it('preserves the reference when a business response is invalid JSON or has a different identity', async () => {
  const reference = newRequestRef()
  const fetcher = vi.fn()
    .mockResolvedValueOnce(new Response('{private', { headers: { 'Content-Type': 'application/json' } }))
    .mockResolvedValueOnce(Response.json({ ok: true, request_id: 'f'.repeat(32), data: {} }))
  vi.stubGlobal('fetch', fetcher)
  const client = new ApiClient()
  await expect(client.request('jobs/id/cancel', object, { method: 'POST', body: {}, reference })).rejects.toMatchObject({ kind: 'unknown', reference })
  await expect(client.request('jobs/id/cancel', object, { method: 'POST', body: {}, reference })).rejects.toMatchObject({ kind: 'unknown', reference })
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('enforces byte limits on streamed JSON without a content-length header', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(`{"ok":true,"data":{"x":"${'x'.repeat(2 * 1024 * 1024)}"}}`, { headers: { 'Content-Type': 'application/json' } })))
  await expect(new ApiClient().request('health', object)).rejects.toMatchObject({ kind: 'read_error' })
})

it('times out even when a transport does not react to its abort signal', async () => {
  vi.stubGlobal('fetch', vi.fn().mockReturnValue(new Promise(() => undefined)))
  await expect(new ApiClient().request('health', object, { timeout: 5 })).rejects.toMatchObject({ kind: 'read_error' })
  const reference = newRequestRef()
  await expect(new ApiClient().request('jobs/id/cancel', object, { method: 'POST', body: {}, reference, timeout: 5 })).rejects.toMatchObject({ kind: 'unknown', reference })
})

it('reads Retry-After safely and does not expose error code or message fields', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'private-code', message: 'private-message' } }, { status: 429, headers: { 'Retry-After': '60' } })))
  await expect(new ApiClient().request('health', object)).rejects.toMatchObject({ kind: 'busy', retryAfter: 60 })
})

it('ignores old unauthorized notifications after the client session generation changes', async () => {
  let finish!: (value: Response) => void
  vi.stubGlobal('fetch', vi.fn().mockReturnValue(new Promise<Response>(resolve => { finish = resolve })))
  const client = new ApiClient()
  client.onUnauthorized = vi.fn()
  const reading = client.request('auth/session', object)
  client.invalidateSession()
  client.csrf = 'b'.repeat(64)
  finish(Response.json({ ok: false, error: { code: 'unauthenticated', message: 'private' } }, { status: 401 }))
  await expect(reading).rejects.toMatchObject({ kind: 'unauthenticated' })
  expect(client.onUnauthorized).not.toHaveBeenCalled()
  expect(client.csrf).toBe('b'.repeat(64))
})

it('encodes query parameters without allowing query syntax inside the API path', async () => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, data: {} }))
  vi.stubGlobal('fetch', fetcher)
  await new ApiClient().request('jobs', object, { query: { kind: 'tasks.bulk', page: 1 } })
  expect(fetcher.mock.calls[0]![0]).toBe('/api/v1/jobs?kind=tasks.bulk&page=1')
  await expect(new ApiClient().request('jobs?kind=private', object)).rejects.toMatchObject({ kind: 'invalid_request' })
})

it('keeps large JSON and long path allowances confined to file contracts', async () => {
  const fetcher = vi.fn().mockImplementation(async () => Response.json({ ok: true, data: {}, request_id: reference.request_id, cleanup_pending: false }))
  const reference = newRequestRef()
  vi.stubGlobal('fetch', fetcher)
  const client = new ApiClient()
  await expect(client.request('tasks', object, { method: 'POST', reference, body: { content: 'x'.repeat(1024 * 1024) } })).rejects.toMatchObject({ kind: 'invalid_request' })
  await client.fileRequest('scripts/file', object, { method: 'PUT', reference, body: { content: '\t'.repeat(2 * 1024 * 1024) } })
  await expect(client.request('health', object, { query: { path: 'x'.repeat(257) } })).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(client.fileRequest('tasks', object, { method: 'POST', reference })).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(client.fileRequest('scripts/file', object, { query: { path: '中'.repeat(334) } })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).toHaveBeenCalledOnce()
})

it('reads large escaped file JSON but retains the normal response limit elsewhere', async () => {
  const data = { content: '\t'.repeat(2 * 1024 * 1024) }
  vi.stubGlobal('fetch', vi.fn().mockImplementation(async () => Response.json({ ok: true, data })))
  const client = new ApiClient()
  expect((await client.fileRequest('scripts/file', object)).data).toEqual(data)
  await expect(client.request('health', object)).rejects.toMatchObject({ kind: 'read_error' })
  await expect(client.fileRequest('scripts/tree', object)).rejects.toMatchObject({ kind: 'read_error' })
})

it.each([{ ok: false, error: { code: 'other', message: 'private' } }, { ok: true }, { ok: false, error: { code: 'file_update_unknown' } }])('rejects unrelated 202 envelopes even on a file write', async fields => {
  const reference = newRequestRef()
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ ...fields, data: {}, request_id: reference.request_id }, { status: 202 })))
  await expect(new ApiClient().fileRequest('scripts/file', object, { method: 'PUT', reference })).rejects.toMatchObject({ kind: 'unknown', reference })
})

it('requires file write cleanup metadata and exact envelope identity', async () => {
  const reference = newRequestRef()
  const fetcher = vi.fn().mockResolvedValueOnce(Response.json({ ok: true, data: {}, request_id: reference.request_id }))
    .mockResolvedValueOnce(Response.json({ ok: true, data: {}, request_id: '0'.repeat(32), cleanup_pending: false }))
  vi.stubGlobal('fetch', fetcher)
  const client = new ApiClient()
  await expect(client.fileRequest('scripts/file', object, { method: 'PUT', reference })).rejects.toMatchObject({ kind: 'unknown' })
  await expect(client.fileRequest('scripts/file', object, { method: 'PUT', reference })).rejects.toMatchObject({ kind: 'unknown' })
})
