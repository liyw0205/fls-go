import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { listRunHistory, parseRunHistoryQuery, parseRunHistorySearch, runHistoryExportURL, type RunHistoryQuery } from '../../../web/src/run-history'
import { runFixture } from '../fixtures/run-fixture'

const taskId = `task_${'a'.repeat(32)}`
const defaults: RunHistoryQuery = { q: '', taskId: '', status: '', source: '', slotReleased: '', page: 1, pageSize: 20 }
const ok = (data: unknown) => Response.json({ ok: true, data })
const page = (items = [runFixture()], pageNumber = 1, pageSize = 20, total = items.length) => ({ items, page: pageNumber, page_size: pageSize, total })

afterEach(() => { vi.unstubAllGlobals(); api.csrf = null })

it('parses missing filters and every contracted route filter without changing the search text', () => {
  expect(parseRunHistoryQuery({})).toEqual(defaults)
  expect(parseRunHistoryQuery({ task_id: 'a'.repeat(32) })).toEqual({ ...defaults, taskId: 'a'.repeat(32) })
  expect(parseRunHistoryQuery({ q: ' 同步 & # ', task_id: taskId, status: 'failed', source: 'retry', slot_released: 'false', page: '1000000', page_size: '100' }))
    .toEqual({ q: ' 同步 & # ', taskId, status: 'failed', source: 'retry', slotReleased: 'false', page: 1000000, pageSize: 100 })
  expect(parseRunHistoryQuery({ q: '中'.repeat(66) + 'ab' }).q).toHaveLength(68)
})

it.each([
  { q: ['a', 'b'] }, { status: ['failed'] }, { page: null }, { page: 2 }, { q: true },
  { page: '0' }, { page: '1000001' }, { page: '1.5' }, { page: '1e2' }, { page: ' 1' },
  { page_size: '0' }, { page_size: '101' }, { page_size: '-1' }, { page_size: '' },
  { q: '中'.repeat(67) }, { q: '\u0000' }, { task_id: 'task_invalid' }, { source: 'invented' },
  { status: 'invented' }, { slot_released: '' }, { slot_released: '0' }, { token: 'synthetic' },
])('rejects invalid raw route filters instead of silently reading or exporting all history: %j', query => {
  expect(() => parseRunHistoryQuery(query)).toThrowError(expect.objectContaining({ kind: 'invalid_request' }))
})

it('generates a complete same-filter CSV URL with no pagination or injectable query structure', () => {
  const query: RunHistoryQuery = { ...defaults, q: ' 同步 &status=success# ', taskId, status: 'failed', source: 'manual', slotReleased: 'true', page: 8, pageSize: 100 }
  const url = new URL(runHistoryExportURL(query), 'http://panel.invalid')
  expect(url.pathname).toBe('/api/v1/runs/export')
  expect(url.hash).toBe('')
  expect([...url.searchParams.keys()].sort()).toEqual(['q', 'slot_released', 'source', 'status', 'task_id'])
  expect(url.searchParams.get('q')).toBe(query.q)
  expect(url.searchParams.get('task_id')).toBe(taskId)
  expect(url.searchParams.get('status')).toBe('failed')
  expect(url.searchParams.get('source')).toBe('manual')
  expect(url.searchParams.get('slot_released')).toBe('true')
  expect(runHistoryExportURL(defaults)).toBe('/api/v1/runs/export')
})

it('parses the original encoded search without losing reserved keys or duplicate filters', () => {
  expect(parseRunHistorySearch('?q=%E5%90%8C%E6%AD%A5+%26+%23&slot_released=false')).toEqual({ ...defaults, q: '同步 & #', slotReleased: 'false' })
  for (const search of ['?__proto__=synthetic', '?q=a&q=b', '?status=failed&status=failed', '?q=%', '?q=%FF', '?q=%E0%A4', '?slot_released=']) {
    expect(() => parseRunHistorySearch(search)).toThrowError(expect.objectContaining({ kind: 'invalid_request' }))
  }
})

it.each([{ page: 0 }, { pageSize: 101 }, { q: '\u0000' }, { status: 'invented' }, { source: 'invented' }, { slotReleased: '0' }, { taskId: 'invalid' }])
  ('revalidates a typed query before reads or CSV links: %j', async patch => {
    const fetcher = vi.fn()
    vi.stubGlobal('fetch', fetcher)
    const query = { ...defaults, ...patch } as RunHistoryQuery
    await expect(listRunHistory(query)).rejects.toMatchObject({ kind: 'invalid_request' })
    expect(() => runHistoryExportURL(query)).toThrowError(expect.objectContaining({ kind: 'invalid_request' }))
    expect(fetcher).not.toHaveBeenCalled()
  })

it('reads only one requested page and validates its exact shape without storing records', async () => {
  const query: RunHistoryQuery = { ...defaults, q: '同步', taskId, status: 'failed', source: 'manual', slotReleased: 'true', page: 2, pageSize: 1 }
  const run = runFixture({ status: 'failed', slot_released: true, return_code: 7, duration_seconds: 1.25 })
  const fetcher = vi.fn().mockResolvedValue(ok(page([run], 2, 1, 3)))
  vi.stubGlobal('fetch', fetcher)
  const store = vi.spyOn(Storage.prototype, 'setItem')
  expect((await listRunHistory(query)).items).toEqual([run])
  const url = new URL(fetcher.mock.calls[0]![0], 'http://panel.invalid')
  expect(Object.fromEntries(url.searchParams)).toEqual({ q: '同步', task_id: taskId, status: 'failed', source: 'manual', slot_released: 'true', page: '2', page_size: '1' })
  expect(fetcher.mock.calls[0]![1].method).toBe('GET')
  expect(fetcher).toHaveBeenCalledOnce()
  expect(store).not.toHaveBeenCalled()
})

it.each(['page', 'size', 'short', 'duplicate', 'total', 'extra'] as const)('rejects %s response inconsistency instead of rendering misleading history', async failure => {
  const run = runFixture()
  const value = failure === 'page' ? page([run], 2) : failure === 'size' ? page([run], 1, 10)
    : failure === 'short' ? page([run], 1, 20, 2) : failure === 'duplicate' ? page([run, run])
      : failure === 'total' ? page([run], 1, 20, 0) : { ...page(), extra: true }
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(value)))
  await expect(listRunHistory(defaults)).rejects.toMatchObject({ kind: 'read_error' })
})

it('accepts an empty page beyond the last page so the view can explicitly correct its route', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(page([], 4, 20, 21))))
  expect((await listRunHistory({ ...defaults, page: 4 })).total).toBe(21)
})

it('cancels an abandoned read without writing or generating a new request reference', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const controller = new AbortController()
  controller.abort()
  await expect(listRunHistory(defaults, controller.signal)).rejects.toMatchObject({ kind: 'cancelled' })
  expect(fetcher).not.toHaveBeenCalled()
})

it('retains 503 and malformed-response failures rather than treating them as empty history', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'busy', message: 'Synthetic unavailable' } }, { status: 503 }))
    .mockResolvedValueOnce(new Response('<html>synthetic</html>', { headers: { 'Content-Type': 'text/html' } })))
  await expect(listRunHistory(defaults)).rejects.toMatchObject({ kind: 'busy', status: 503 })
  await expect(listRunHistory(defaults)).rejects.toMatchObject({ kind: 'read_error' })
})
