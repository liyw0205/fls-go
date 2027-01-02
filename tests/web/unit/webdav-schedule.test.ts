import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { getWebDAVSchedule, saveWebDAVSchedule } from '../../../web/src/webdav-backups'

afterEach(() => { vi.unstubAllGlobals(); api.invalidateSession() })

it('reads an extensible result and sends only schedule fields with the request identity', async () => {
  const reference = { request_id: '1'.repeat(32), idempotency_key: '2'.repeat(32) }
  const input = { enabled: true, daily_at: '03:05', keep_count: 3, revision: 2 }
  const data = { ...input, timezone: 'UTC+8', last_result: { at: '2027-01-01T00:00:00Z', ok: false, code: 'upload_failed', message: 'Retry', name: '', detail: 1 } }
  const fetcher = vi.fn(async (_url: string, init?: RequestInit) => Response.json({ ok: true, data, request_id: init?.method === 'PUT' ? reference.request_id : undefined }))
  vi.stubGlobal('fetch', fetcher)
  expect((await getWebDAVSchedule()).last_result?.code).toBe('upload_failed')
  await saveWebDAVSchedule(data, reference)
  const [url, init] = fetcher.mock.calls[1]!
  expect(url).toContain('/api/v1/backups/webdav/schedule')
  expect(init?.method).toBe('PUT')
  expect(new Headers(init?.headers).get('X-Request-ID')).toBe(reference.request_id)
  expect(JSON.parse(String(init?.body))).toEqual(input)
  await expect(saveWebDAVSchedule({ ...input, keep_count: 0 }, reference)).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(saveWebDAVSchedule({ ...input, daily_at: '24:00' }, reference)).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).toHaveBeenCalledTimes(2)
})
