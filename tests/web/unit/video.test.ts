import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, api, newRequestRef, type RequestRef } from '../../../web/src/api'
import { operationFixture } from '../fixtures/operation-fixture'
import {
  createVideoFavorite,
  deleteVideoFavorite,
  getVideoSources,
  isVideoFavorite,
  listVideoFavorites,
  normalizeVideoTitle,
  normalizeVideoURL,
  updateVideoFavorite,
  type VideoFavorite,
} from '../../../web/src/video'

const source = {
  id: 'missav', name: 'MissAV', url: 'https://missav.ai/', account_mode: 'external_only', favorites_mode: 'local', remote_sync: false,
}
const favorite: VideoFavorite = {
  id: `fav_${'a'.repeat(32)}`, source_id: 'missav', url: 'https://missav.ai/synthetic-video',
  title: '合成收藏', revision: 1, created_at: '2026-12-10T00:00:00Z', updated_at: '2026-12-10T00:00:00Z',
}
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })
const page = (items: VideoFavorite[] = [favorite], pageNumber = 1, total = items.length) => ({ items, page: pageNumber, page_size: 20, total })
const headers = (options: RequestInit) => options.headers as Headers
const op = (reference: RequestRef, result: unknown, status = 200, kind = 'video_favorites.create', requestId = reference.request_id) => ok(operationFixture({
  request_id: reference.request_id, kind, resource_type: 'video_favorite', resource_id: favorite.id, result,
}), status, requestId)

beforeEach(() => { api.csrf = '1'.repeat(64) })
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.csrf = null
  localStorage.clear()
  sessionStorage.clear()
})

describe('safe video URL normalization', () => {
  it('accepts one to three plain path segments and removes one trailing slash', () => {
    expect(normalizeVideoURL('https://missav.ai/abc')).toBe('https://missav.ai/abc')
    expect(normalizeVideoURL('https://missav.ai/abc_def-123/part_2/end-3/')).toBe('https://missav.ai/abc_def-123/part_2/end-3')
    expect(normalizeVideoURL(`https://missav.ai/${'a'.repeat(180)}`)).toBe(`https://missav.ai/${'a'.repeat(180)}`)
  })

  it('rejects unsafe hosts, credentials, ports, query data, encoded paths and reserved pages', () => {
    const invalid = [
      'http://missav.ai/video', 'https://www.missav.ai/video', 'https://missav.ai.evil.test/video',
      'https://user@missav.ai/video', 'https://missav.ai:443/video', 'https://missav.ai/video?q=secret',
      'https://missav.ai/video#part', 'https://missav.ai/%76ideo', 'https://missav.ai\\video',
      'https://missav.ai/', 'https://missav.ai', 'https://missav.ai/login', 'https://missav.ai/SEARCH',
      'https://missav.ai/account/profile', 'https://missav.ai/favorites/item', 'https://missav.ai/a/b/c/d',
      'https://missav.ai/a//b', 'https://missav.ai/a.b', 'https://missav.ai/a b', `https://missav.ai/${'a'.repeat(181)}`,
    ]
    invalid.forEach(value => expect(normalizeVideoURL(value), value).toBeNull())
  })
})

describe('favorite title normalization', () => {
  it('trims, counts Unicode code points, and accepts exactly 200 points', () => {
    expect(normalizeVideoTitle('  合成收藏  ')).toBe('合成收藏')
    expect(normalizeVideoTitle('😀'.repeat(200))).toBe('😀'.repeat(200))
    expect(normalizeVideoTitle('😀'.repeat(201))).toBeNull()
    expect(normalizeVideoTitle('   ')).toBeNull()
  })

  it('rejects controls, NUL, and malformed UTF-16', () => {
    expect(normalizeVideoTitle('标题\n第二行')).toBeNull()
    expect(normalizeVideoTitle('标题\u0000')).toBeNull()
    expect(normalizeVideoTitle('标题\u007f')).toBeNull()
    expect(normalizeVideoTitle('标题\uD800')).toBeNull()
  })
})

describe('video source and favorite responses', () => {
  it('accepts only the complete local-only MissAV capability', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ items: [source] })))
    await expect(getVideoSources()).resolves.toEqual(source)

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ items: [{ ...source, remote_sync: true }] })))
    await expect(getVideoSources()).rejects.toMatchObject({ kind: 'read_error' })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ items: [{ ...source, account_mode: 'panel' }] })))
    await expect(getVideoSources()).rejects.toMatchObject({ kind: 'read_error' })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ items: [{ ...source, extra: true }] })))
    await expect(getVideoSources()).rejects.toMatchObject({ kind: 'read_error' })
  })

  it('loads an empty page, rejects non-JSON, and never stores the query', async () => {
    const fetcher = vi.fn().mockResolvedValue(ok(page([], 1, 0)))
    vi.stubGlobal('fetch', fetcher)
    await expect(listVideoFavorites({ page: 1, pageSize: 20, q: '' })).resolves.toEqual(page([], 1, 0))
    expect(fetcher.mock.calls[0]![0]).toBe('/api/v1/video/favorites?page=1&page_size=20')
    expect((fetcher.mock.calls[0]![1] as RequestInit).cache).toBe('no-store')
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('<html>no</html>', { status: 200, headers: { 'Content-Type': 'text/html' } })))
    await expect(listVideoFavorites({ page: 1, pageSize: 20, q: '' })).rejects.toMatchObject({ kind: 'read_error' })
  })

  it('rejects malformed favorites, duplicate IDs, and inconsistent page sizes', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(page([{ ...favorite, title: ' title ' }]))))
    await expect(listVideoFavorites({ page: 1, pageSize: 20, q: '' })).rejects.toMatchObject({ kind: 'read_error' })
    expect(isVideoFavorite(favorite)).toBe(true)

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(page([favorite, favorite]))))
    await expect(listVideoFavorites({ page: 1, pageSize: 20, q: '' })).rejects.toMatchObject({ kind: 'read_error' })

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ ...page(), page_size: 10 })))
    await expect(listVideoFavorites({ page: 1, pageSize: 20, q: '' })).rejects.toMatchObject({ kind: 'read_error' })
  })
})

describe('favorite writes', () => {
  it('creates with canonical fields and both request headers', async () => {
    let reference: RequestRef | null = null
    const fetcher = vi.fn().mockImplementation(async (_url: string, options: RequestInit) => {
      reference = { request_id: headers(options).get('X-Request-ID')!, idempotency_key: headers(options).get('Idempotency-Key')! }
      expect(headers(options).get('X-CSRF-Token')).toBe('1'.repeat(64))
      return op(reference, { favorite }, 201)
    })
    vi.stubGlobal('fetch', fetcher)
    const value = await createVideoFavorite({ source_id: 'missav', url: favorite.url, title: favorite.title }, newRequestRef())
    expect(value.request_id).toBe(reference!.request_id)
    expect(JSON.parse((fetcher.mock.calls[0]![1] as RequestInit).body as string)).toEqual({ source_id: 'missav', url: favorite.url, title: favorite.title })
  })

  it('updates and deletes with the current revision', async () => {
    const calls: Array<{ url: string, body: Record<string, unknown> }> = []
    const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
      const body = JSON.parse(options.body as string) as Record<string, unknown>
      calls.push({ url, body })
      const reference = { request_id: headers(options).get('X-Request-ID')!, idempotency_key: headers(options).get('Idempotency-Key')! }
      if (options.method === 'PUT') return op(reference, { favorite: { ...favorite, title: body.title, revision: 2 } }, 200, 'video_favorites.update')
      return op(reference, { deleted: true, id: favorite.id }, 200, 'video_favorites.delete')
    })
    vi.stubGlobal('fetch', fetcher)
    const updated = await updateVideoFavorite(favorite.id, '新标题', 1, newRequestRef())
    expect(updated.result).toMatchObject({ favorite: { title: '新标题', revision: 2 } })
    await deleteVideoFavorite(favorite.id, 2, newRequestRef())
    expect(calls).toEqual([
      { url: `/api/v1/video/favorites/${favorite.id}`, body: { title: '新标题', revision: 1 } },
      { url: `/api/v1/video/favorites/${favorite.id}`, body: { revision: 2 } },
    ])
  })

  it('keeps server text out of errors and classifies a failed write without retrying', async () => {
    const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'favorite_exists', message: 'private page' } }, { status: 409 }))
    vi.stubGlobal('fetch', fetcher)
    const error = await createVideoFavorite({ source_id: 'missav', url: favorite.url, title: favorite.title }, newRequestRef()).catch(value => value)
    expect(error).toBeInstanceOf(ApiError)
    expect(error).toMatchObject({ kind: 'conflict', code: 'favorite_exists' })
    expect(error.message).not.toContain('private')
    expect(fetcher).toHaveBeenCalledOnce()
  })

  it('keeps the original reference for lost or malformed write responses and never retries', async () => {
    const reference = newRequestRef()
    const lost = vi.fn().mockRejectedValue(new TypeError('network down'))
    vi.stubGlobal('fetch', lost)
    await expect(createVideoFavorite({ source_id: 'missav', url: favorite.url, title: favorite.title }, reference))
      .rejects.toMatchObject({ kind: 'unknown', reference })
    expect(lost).toHaveBeenCalledOnce()

    const malformed = vi.fn().mockImplementation(async (_url: string, options: RequestInit) => op(
      { request_id: headers(options).get('X-Request-ID')!, idempotency_key: headers(options).get('Idempotency-Key')! },
      {},
    ))
    vi.stubGlobal('fetch', malformed)
    await expect(createVideoFavorite({ source_id: 'missav', url: favorite.url, title: favorite.title }, newRequestRef()))
      .rejects.toMatchObject({ kind: 'unknown' })
    expect(malformed).toHaveBeenCalledOnce()
  })

  it('rejects a write receipt with a mismatched request identity without retrying', async () => {
    const fetcher = vi.fn().mockImplementation(async (_url: string, options: RequestInit) => op(
      { request_id: headers(options).get('X-Request-ID')!, idempotency_key: headers(options).get('Idempotency-Key')! },
      { favorite }, 201, 'video_favorites.create', 'f'.repeat(32),
    ))
    vi.stubGlobal('fetch', fetcher)
    await expect(createVideoFavorite({ source_id: 'missav', url: favorite.url, title: favorite.title }, newRequestRef()))
      .rejects.toMatchObject({ kind: 'unknown' })
    expect(fetcher).toHaveBeenCalledOnce()
  })
})
