import { afterEach, describe, expect, it, vi } from 'vitest'
import { fetchHealth } from './health'
import { record } from './test/health-fixture'
afterEach(() => vi.unstubAllGlobals())
describe('health reader', () => {
  it('reads the real envelope without caching', async () => {
    const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, data: record }))
    vi.stubGlobal('fetch', fetcher)
    expect(await fetchHealth(new AbortController().signal)).toEqual(record)
    expect(fetcher).toHaveBeenCalledWith('/api/v1/health', expect.objectContaining({ cache: 'no-store', credentials: 'same-origin' }))
  })
  it.each([401, 409, 503])('does not invent success on HTTP %i', async status => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('failed', { status })))
    await expect(fetchHealth(new AbortController().signal)).rejects.toMatchObject({ kind: 'read_error', message: `Health check returned HTTP ${status}.` })
  })
  it.each(['<html>wrong server</html>', JSON.stringify({ ok: true, data: { status: 'ok' } }), JSON.stringify({ ok: false, data: record })])('rejects invalid payload %s', async body => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body)))
    await expect(fetchHealth(new AbortController().signal)).rejects.toMatchObject({ kind: 'read_error' })
  })
  it('distinguishes offline', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('network')))
    await expect(fetchHealth(new AbortController().signal)).rejects.toMatchObject({ kind: 'offline' })
  })
  it('distinguishes timeout', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new DOMException('timeout', 'TimeoutError')))
    await expect(fetchHealth(new AbortController().signal)).rejects.toMatchObject({ kind: 'read_error', message: 'Health check timed out.' })
  })
  it('preserves external cancellation', async () => {
    const controller = new AbortController()
    controller.abort()
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(controller.signal.reason))
    await expect(fetchHealth(controller.signal)).rejects.toBe(controller.signal.reason)
  })
})
