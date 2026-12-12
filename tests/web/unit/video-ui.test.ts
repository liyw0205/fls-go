import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App as VueApp } from 'vue'
import { createMemoryHistory } from 'vue-router'
import { createPinia } from 'pinia'
import { api, type RequestRef } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { operationFixture } from '../fixtures/operation-fixture'
import PanelApp from '../../../web/src/App.vue'
import type { VideoFavorite } from '../../../web/src/video'

const instance = 'i'.repeat(32)
const favorite: VideoFavorite = {
  id: `fav_${'a'.repeat(32)}`,
  source_id: 'missav',
  url: 'https://missav.ai/synthetic-video',
  title: '合成收藏',
  revision: 1,
  created_at: '2026-12-10T00:00:00Z',
  updated_at: '2026-12-10T00:00:00Z',
}
const source = {
  id: 'missav', name: 'MissAV', url: 'https://missav.ai/', account_mode: 'external_only', favorites_mode: 'local', remote_sync: false,
}
const sessionRecord = () => ({
  subject: 'admin', verification: 'verified' as const, csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString(),
})
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })
const page = (items: VideoFavorite[] = []) => ({ items, page: 1, page_size: 20, total: items.length })
const headers = (options: RequestInit) => options.headers as Headers
const referenceOf = (options: RequestInit): RequestRef => ({
  request_id: headers(options).get('X-Request-ID')!, idempotency_key: headers(options).get('Idempotency-Key')!,
})
const receipt = (options: RequestInit, kind: string, result: unknown, status = 200) => {
  const reference = referenceOf(options)
  return ok(operationFixture({
    request_id: reference.request_id, kind, resource_type: 'video_favorite', resource_id: favorite.id, result,
  }), status, reference.request_id)
}
const apps: VueApp[] = []
const stores: ReturnType<typeof useSessionStore>[] = []

async function mount(fetcher: ReturnType<typeof vi.fn>) {
  const pinia = createPinia()
  const store = useSessionStore(pinia)
  store.initialized = true
  store.instanceId = instance
  store.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  store.session = sessionRecord()
  store.status = 'ready'
  api.csrf = store.session.csrf_token
  api.onUnauthorized = () => { store.clear(); store.error = '登录已失效，请重新登录。' }
  stores.push(store)
  vi.stubGlobal('fetch', fetcher)
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  app.mount(root)
  apps.push(app)
  await router.push('/videos')
  await nextTick()
  return { root, store, router }
}

const button = (root: ParentNode, label: string) =>
  Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(item => item.getAttribute('aria-label') === label || item.textContent?.includes(label))
const input = (root: ParentNode, selector: string, value: string) => {
  const element = root.querySelector<HTMLInputElement>(selector)!
  element.value = value
  element.dispatchEvent(new Event('input', { bubbles: true }))
}
const submit = (root: ParentNode) => root.querySelector<HTMLFormElement>('.favorite-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
const tick = () => new Promise(resolve => setTimeout(resolve, 0))

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  api.csrf = null
})
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  stores.splice(0).forEach(store => store.clear())
  document.body.replaceChildren()
  localStorage.clear()
  sessionStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.onUnauthorized = null
})

it('renders the strict local-only source, empty state, safe links and code-point title input', async () => {
  const writes: RequestInit[] = []
  const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
    if (url.endsWith('/video/sources')) return ok({ items: [source] })
    if (options.method === 'POST') {
      writes.push(options)
      return receipt(options, 'video_favorites.create', { favorite: { ...favorite, title: '😀'.repeat(200) } }, 201)
    }
    return ok(page())
  })
  const view = await mount(fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('还没有面板收藏'))
  expect(view.root.textContent).toContain('面板收藏')
  expect(view.root.textContent).toContain('未同步到官网')
  const official = view.root.querySelector<HTMLAnchorElement>('a.source-link')!
  expect(official.getAttribute('href')).toBe('https://missav.ai/')
  expect(official.target).toBe('_blank')
  expect(official.rel).toBe('noopener noreferrer')
  const title = view.root.querySelector<HTMLInputElement>('#favorite-title')!
  expect(title.hasAttribute('maxlength')).toBe(false)
  input(view.root, '#favorite-title', '😀'.repeat(200))
  input(view.root, '#favorite-url', favorite.url)
  submit(view.root)
  await vi.waitFor(() => expect(writes).toHaveLength(1))
  expect(JSON.parse(writes[0]!.body as string).title).toBe('😀'.repeat(200))
})

it('serializes double submits, preserves an unknown request across refresh failures, then unlocks on a successful explicit reread', async () => {
  let postCount = 0
  let listFails = false
  let finish!: (value: Response) => void
  const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
    if (url.endsWith('/video/sources')) return ok({ items: [source] })
    if (options.method === 'POST') {
      postCount++
      if (postCount === 1) return new Promise<Response>(resolve => { finish = resolve })
      throw new TypeError('private transport detail')
    }
    if (listFails) throw new TypeError('still offline')
    return ok(page())
  })
  const view = await mount(fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('还没有面板收藏'))
  input(view.root, '#favorite-title', '第一次')
  input(view.root, '#favorite-url', favorite.url)
  submit(view.root)
  submit(view.root)
  await tick()
  expect(postCount).toBe(1)
  finish(receipt(fetcher.mock.calls.find(call => (call[1] as RequestInit).method === 'POST')![1] as RequestInit, 'video_favorites.create', { favorite }, 201))
  await vi.waitFor(() => expect(view.root.textContent).toContain('已加入面板收藏'))

  input(view.root, '#favorite-title', '未知写入')
  input(view.root, '#favorite-url', favorite.url)
  submit(view.root)
  await vi.waitFor(() => expect(view.root.textContent).toContain('写入结果不确定'))
  expect(view.root.textContent).toContain('查询原请求')
  const requestId = view.root.querySelector('.request-id')!.textContent!
  expect(requestId).toMatch(/^[0-9a-f]{32}$/)
  expect(view.root.querySelector<HTMLButtonElement>('.favorite-form button[type="submit"]')!.disabled).toBe(true)
  listFails = true
  button(view.root, '刷新当前页面')!.click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('无法读取服务响应'))
  expect(view.root.textContent).toContain(requestId)
  expect(view.root.querySelector<HTMLButtonElement>('.favorite-form button[type="submit"]')!.disabled).toBe(true)

  listFails = false
  button(view.root, '重新读取收藏')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('.write-error')).toBeNull())
  expect(view.root.querySelector<HTMLButtonElement>('.favorite-form button[type="submit"]')!.disabled).toBe(false)
  expect(postCount).toBe(2)
})

it('keeps a 409 conflict locked until a successful reread', async () => {
  const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
    if (url.endsWith('/video/sources')) return ok({ items: [source] })
    if (options.method === 'POST') return Response.json({ ok: false, error: { code: 'favorite_exists', message: 'private' } }, { status: 409 })
    return ok(page())
  })
  const view = await mount(fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('还没有面板收藏'))
  input(view.root, '#favorite-title', '重复')
  input(view.root, '#favorite-url', favorite.url)
  submit(view.root)
  await vi.waitFor(() => expect(view.root.textContent).toContain('已在面板收藏中'))
  expect(view.root.textContent).not.toContain('查询原请求')
  expect(view.root.querySelector<HTMLButtonElement>('.favorite-form button[type="submit"]')!.disabled).toBe(true)
  button(view.root, '重新读取收藏')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('.write-error')).toBeNull())
  expect(view.root.querySelector<HTMLButtonElement>('.favorite-form button[type="submit"]')!.disabled).toBe(false)
})

it('clears private favorites on 401 and ignores a late write response after auth loss', async () => {
  let finish!: (value: Response) => void
  let unauthorized = false
  const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
    if (url.endsWith('/video/sources')) {
      if (unauthorized) return Response.json({ ok: false, error: { code: 'unauthenticated', message: 'private' } }, { status: 401 })
      return ok({ items: [source] })
    }
    if (options.method === 'POST') return new Promise<Response>(resolve => { finish = resolve })
    if (unauthorized) return Response.json({ ok: false, error: { code: 'unauthenticated', message: 'private' } }, { status: 401 })
    return ok(page([favorite]))
  })
  const view = await mount(fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain(favorite.title))
  unauthorized = true
  button(view.root, '刷新视频源')!.click()
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  expect(view.root.textContent).not.toContain(favorite.title)

  unauthorized = false
  const late = await mount(fetcher)
  await vi.waitFor(() => expect(late.root.textContent).toContain(favorite.title))
  input(late.root, '#favorite-title', '迟到响应')
  input(late.root, '#favorite-url', favorite.url)
  submit(late.root)
  await vi.waitFor(() => expect(fetcher.mock.calls.some(call => (call[1] as RequestInit).method === 'POST')).toBe(true))
  const writeOptions = fetcher.mock.calls.find(call => (call[1] as RequestInit).method === 'POST')![1] as RequestInit
  late.store.clear()
  await nextTick()
  finish(receipt(writeOptions, 'video_favorites.create', { favorite: { ...favorite, title: '迟到响应' } }, 201))
  await tick()
  expect(late.root.textContent).not.toContain('迟到响应')
})

it('traps dialog focus, marks the layout inert and restores the delete trigger on cancel', async () => {
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.endsWith('/video/sources')) return ok({ items: [source] })
    return ok(page([favorite]))
  })
  const view = await mount(fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain(favorite.title))
  const trigger = button(view.root, `删除收藏 ${favorite.title}`)!
  trigger.focus()
  trigger.click()
  await nextTick()
  const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!
  expect(dialog).not.toBeNull()
  expect(document.querySelector<HTMLElement>('.app-layout')!.inert).toBe(true)
  expect(document.activeElement?.getAttribute('aria-label')).toBe('关闭删除确认')
  button(dialog, '取消')!.click()
  await nextTick()
  await nextTick()
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  expect(document.querySelector<HTMLElement>('.app-layout')!.inert).toBe(false)
  expect(document.activeElement).toBe(trigger)
})
