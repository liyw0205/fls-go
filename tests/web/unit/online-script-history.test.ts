import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { listOnlineScriptJobs } from '../../../web/src/online-scripts'

const job = (id: string, kind: string) => ({
  id: `job_${id.repeat(32)}`, kind, operation_id: `op_${id.repeat(32)}`, status: 'succeeded',
  resource_type: kind === 'scripts.online_install' ? 'online_script' : 'online_source', resource_id: null,
  progress: null, result: {}, code: '', message: '', cancel_requested: false,
  version: 'a'.repeat(64), created_at: '2026-12-20T00:00:00Z', updated_at: '2026-12-20T00:00:01Z',
})

afterEach(() => { vi.unstubAllGlobals(); api.invalidateSession() })

it('reads a subject-scoped online refresh history page by exact Job kind', async () => {
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    expect(url.pathname).toBe('/api/v1/jobs')
    expect(options.method).toBe('GET')
    expect(url.searchParams.get('kind')).toBe('scripts.online_refresh')
    expect(url.searchParams.get('page')).toBe('2')
    expect(url.searchParams.get('page_size')).toBe('20')
    return Response.json({ ok: true, data: { items: [job('b', 'scripts.online_refresh')], page: 2, page_size: 20, total: 21 } })
  })
  vi.stubGlobal('fetch', fetcher)
  const result = await listOnlineScriptJobs('scripts.online_refresh', 2)
  expect(result).toMatchObject({ page: 2, page_size: 20, total: 21 })
  expect(result.items).toHaveLength(1)
})

it('rejects a job of a different kind and invalid history pages', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { items: [job('c', 'scripts.online_install')], page: 1, page_size: 20, total: 1 } })))
  await expect(listOnlineScriptJobs('scripts.online_refresh', 1)).rejects.toBeTruthy()
  await expect(listOnlineScriptJobs('scripts.online_install', 0)).rejects.toThrow()
})

it.each([
  { page: 2 },
  { page_size: 10 },
  { total: -1 },
  { total: 0.5 },
  { items: Array.from({ length: 21 }, () => job('c', 'scripts.online_install')) },
  { items: [{ ...job('c', 'scripts.online_install'), operation_id: 'invalid' }] },
])('rejects malformed history metadata or job identity: %j', async patch => {
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: {
    items: [job('c', 'scripts.online_install')], page: 1, page_size: 20, total: 1, ...patch,
  } })))
  await expect(listOnlineScriptJobs('scripts.online_install', 1)).rejects.toMatchObject({ kind: 'read_error' })
})

it('cancels a history read through its supplied signal without any write request', async () => {
  let signal: AbortSignal | undefined
  const fetcher = vi.fn((_input: string, options: RequestInit) => {
    expect(options.method).toBe('GET')
    signal = options.signal as AbortSignal
    return new Promise<Response>(() => undefined)
  })
  vi.stubGlobal('fetch', fetcher)
  const controller = new AbortController()
  const pending = listOnlineScriptJobs('scripts.online_install', 1, controller.signal)
  controller.abort()
  await expect(pending).rejects.toMatchObject({ kind: 'cancelled' })
  expect(signal?.aborted).toBe(true)
  expect(fetcher).toHaveBeenCalledTimes(1)
})
