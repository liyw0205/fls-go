import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '../../../web/src/api'
import { listOnlineScripts } from '../../../web/src/online-scripts'
import { useSessionStore } from '../../../web/src/session'
import OnlineScriptsView from '../../../web/src/views/OnlineScriptsView.vue'

const instance = 'online-category-instance'
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const script = (id: string, name: string, category: string) => ({
  id, version: 'd'.repeat(64), name, type: 'raw', category, link_name: `${id}.sh`, install: '', doc_link: '', task_count: 0, tasks: [],
})
const catalogBody = (overrides: Record<string, unknown> = {}) => ({
  source: { id: 'default', url: 'https://example.test/index.json', version: 'c'.repeat(64), sync_status: 'succeeded', sync_message: '', last_synced_at: null },
  items: [script('checkin', '每日签到', '签到'), script('cloud', '网盘转存', '网盘'), script('plain', '无分类脚本', '')],
  categories: [{ name: '网盘', count: 1 }, { name: '签到', count: 1 }, { name: '', count: 1 }],
  page: 1, page_size: 20, total: 3,
  ...overrides,
})

const mounted: Array<() => void> = []
beforeEach(() => localStorage.clear())
afterEach(() => {
  mounted.splice(0).forEach(close => close())
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.invalidateSession()
})

async function mount() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instance
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'd'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/online-scripts', component: OnlineScriptsView }] })
  await router.push('/online-scripts')
  await router.isReady()
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(OnlineScriptsView).use(pinia).use(router)
  app.mount(root)
  let closed = false
  mounted.push(() => { if (!closed) { closed = true; app.unmount(); root.remove(); session.clear() } })
  return { root, router, session }
}

const cardNames = (root: ParentNode) => [...root.querySelectorAll('.online-card .script-heading h2')].map(node => node.textContent?.trim() ?? '')
const chip = (root: ParentNode, label: string) => [...root.querySelectorAll<HTMLButtonElement>('.category-chip')].find(item => item.textContent?.trim().startsWith(label))!

it('sends the category filter and refuses malformed values before any request', async () => {
  const fetcher = vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(catalogBody()) })
  vi.stubGlobal('fetch', fetcher)
  await listOnlineScripts(1, 20, '', '网盘')
  expect(String(fetcher.mock.calls[0]![0])).toContain('category=%E7%BD%91%E7%9B%98')
  fetcher.mockClear()
  await listOnlineScripts(1, 20, '签到')
  expect(String(fetcher.mock.calls[0]![0])).toContain('q=%E7%AD%BE%E5%88%B0')
  expect(String(fetcher.mock.calls[0]![0])).not.toContain('category=')
  fetcher.mockClear()
  await expect(listOnlineScripts(1, 20, '', '分类\n换行')).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(listOnlineScripts(1, 20, '', '分'.repeat(120))).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})

it('rejects catalog payloads that drop or corrupt the category field', async () => {
  vi.stubGlobal('fetch', vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(catalogBody()) }))
  const listed = await listOnlineScripts(1, 20, '')
  expect(listed.items[0].category).toBe('签到')
  expect(listed.items[0].version).toBe('d'.repeat(64))
  expect(listed.items[0].version).not.toBe(listed.source.version)

  const missing = catalogBody({ items: catalogBody().items.map(({ category: _category, ...rest }) => rest) })
  vi.stubGlobal('fetch', vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(missing) }))
  await expect(listOnlineScripts(1, 20, '')).rejects.toMatchObject({ kind: 'read_error' })

  vi.stubGlobal('fetch', vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(catalogBody({ items: [script('a', 'A', '带\n换行的分类')], categories: [] })) }))
  await expect(listOnlineScripts(1, 20, '')).rejects.toMatchObject({ kind: 'read_error' })

  vi.stubGlobal('fetch', vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(catalogBody({ items: [script('a', 'A', '分类'.repeat(30))], categories: [] })) }))
  await expect(listOnlineScripts(1, 20, '')).rejects.toMatchObject({ kind: 'read_error' })

  vi.stubGlobal('fetch', vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(catalogBody({ categories: undefined })) }))
  await expect(listOnlineScripts(1, 20, '')).rejects.toMatchObject({ kind: 'read_error' })
})

it('renders category chips from the catalog and filters through the URL', async () => {
  const seen: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    seen.push(String(input))
    const category = new URL(String(input), 'http://panel.invalid').searchParams.get('category') ?? ''
    const items = catalogBody().items.filter(item => {
      if (!category) return true
      if (category === '未分类') return item.category === ''
      return item.category === category
    })
    return ok(catalogBody({ items, total: items.length }))
  }))
  const { root, router } = await mount()
  await vi.waitFor(() => expect(root.textContent).toContain('每日签到'))
  expect(chip(root, '全部').getAttribute('aria-pressed')).toBe('true')
  expect(chip(root, '签到').textContent).toContain('1')
  // 后端把未分类计数放在 name 为空的那一项，界面显示为「未分类」。
  expect(chip(root, '未分类')).toBeTruthy()
  expect(root.querySelector('.script-category')?.textContent).toBe('签到')

  chip(root, '网盘').click()
  await nextTick()
  await vi.waitFor(() => expect(router.currentRoute.value.query.category).toBe('网盘'))
  await vi.waitFor(() => expect(seen.some(url => url.includes('category=%E7%BD%91%E7%9B%98'))).toBe(true))
  // 只剩网盘分类里的脚本，chip 保持选中状态（v-show 的详情面板不参与列表断言）。
  await vi.waitFor(() => expect(cardNames(root)).toEqual(['网盘转存']))
  expect(chip(root, '网盘').getAttribute('aria-pressed')).toBe('true')

  chip(root, '全部').click()
  await nextTick()
  await vi.waitFor(() => expect(router.currentRoute.value.query.category).toBeUndefined())

  chip(root, '未分类').click()
  await nextTick()
  await vi.waitFor(() => expect(cardNames(root)).toEqual(['无分类脚本']))
})

it('keeps the category while paging and rejects a tampered URL query', async () => {
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(String(input), 'http://panel.invalid')
    const category = url.searchParams.get('category') ?? ''
    const items = catalogBody().items.filter(item => !category || item.category === category)
    return ok(catalogBody({ items, total: items.length, page: Number(url.searchParams.get('page') ?? 1) }))
  }))
  const { root, router } = await mount()
  await vi.waitFor(() => expect(cardNames(root)).toContain('每日签到'))
  chip(root, '签到').click()
  await nextTick()
  await vi.waitFor(() => expect(cardNames(root)).toEqual(['每日签到']))
  await router.replace({ path: '/online-scripts', query: { page: '2', category: '签到', unknown: '1' } })
  await vi.waitFor(() => expect(root.textContent).toContain('在线脚本的筛选条件无效'))

  await router.replace({ path: '/online-scripts', query: { category: '非法分类' } })
  await vi.waitFor(() => expect(root.textContent).toContain('没有符合条件的在线脚本'))
})
