import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App as VueApp } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import { createPanelRouter, safeReturnPath } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { useOnboardingStore } from '../../../web/src/onboarding'
import { runFixture } from '../fixtures/run-fixture'
import type { Run } from '../../../web/src/runs'

const instance = 'i'.repeat(32)
const sessionRecord = () => ({ subject: 'admin', verification: 'verified' as const, csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() })
const ok = (data: unknown) => Response.json({ ok: true, data })
const page = (items: Run[] = [runFixture()], pageNumber = 1, pageSize = 20, total = items.length) => ({ items, page: pageNumber, page_size: pageSize, total })
const apps: VueApp[] = []
const stores: ReturnType<typeof useSessionStore>[] = []
const tick = () => new Promise(resolve => setTimeout(resolve, 0))

async function mount(path: string, fetcher: ReturnType<typeof vi.fn>, authenticated = true) {
  const pinia = createPinia()
  const store = useSessionStore(pinia)
  store.initialized = true
  store.instanceId = instance
  store.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  store.session = authenticated ? sessionRecord() : null
  store.status = authenticated ? 'ready' : 'anonymous'
  api.csrf = store.session?.csrf_token ?? null
  api.onUnauthorized = () => { store.clear(); store.error = '登录已失效，请重新登录。' }
  stores.push(store)
  const onboarding = useOnboardingStore(pinia)
  onboarding.state = { revision: 3, complete: true, next_step: '', notification: { status: 'skipped', configuration_available: false }, bots: { status: 'skipped', configuration_available: false } }
  onboarding.phase = 'ready'
  vi.stubGlobal('fetch', fetcher)
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push(path)
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  app.mount(root)
  apps.push(app)
  await nextTick()
  return { root, store, router, app }
}

function button(root: ParentNode, name: string) {
  return Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(value => value.getAttribute('aria-label') === name || value.textContent?.trim() === name)!
}
function input(root: ParentNode, label: string, value: string) {
  const field = Array.from(root.querySelectorAll<HTMLLabelElement>('label')).find(item => item.textContent?.trim() === label)?.control as HTMLInputElement | HTMLSelectElement | undefined
  expect(field).toBeDefined()
  field!.value = value
  field!.dispatchEvent(new Event(field!.tagName === 'SELECT' ? 'change' : 'input', { bubbles: true }))
}

beforeEach(() => { localStorage.clear(); sessionStorage.clear(); api.csrf = null })
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  stores.splice(0).forEach(store => store.clear())
  document.body.replaceChildren()
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.onUnauthorized = null
})

it('keeps only valid bounded history return paths through login', async () => {
  const path = '/runs?q=%E5%90%8C%E6%AD%A5&status=failed&source=retry&slot_released=true&page=2&page_size=50'
  const safe = safeReturnPath(path)
  expect(new URL(safe, 'http://panel.invalid').searchParams.toString()).toBe(new URL(path, 'http://panel.invalid').searchParams.toString())
  for (const invalid of ['/runs?q=a&q=b', '/runs?status=invented', '/runs?slot_released=', '/runs?page=1000001', '/runs?page_size=101', '/runs?q=%00', '/runs?token=synthetic', '/runs?__proto__=synthetic']) expect(safeReturnPath(invalid)).toBe('/runs')
  const fetcher = vi.fn()
  const view = await mount(path, fetcher, false)
  expect(view.router.currentRoute.value.name).toBe('login')
  expect(view.router.currentRoute.value.query.return).toBe(safe)
  expect(fetcher).not.toHaveBeenCalled()
})

it('renders immutable execution evidence, deleted-task nulls and real links without storing records', async () => {
  const run = runFixture({ task_id: null, status: 'failed', return_code: 7, slot_released: true, duration_seconds: 1.25,
    log_id: `log_${'c'.repeat(32)}`, retry_of: `run_${'d'.repeat(32)}` })
  const fetcher = vi.fn().mockResolvedValue(ok(page([run])))
  const view = await mount('/runs', fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')?.textContent).toContain(run.task_name))
  const row = view.root.querySelector('.run-row')!
  expect(row.textContent).not.toContain(run.id)
  expect(row.textContent).toContain('7')
  expect(row.textContent).toContain(run.retry_of)
  expect(row.querySelector(`a[href="/api/v1/logs/${run.log_id}/download"]`)).not.toBeNull()
  expect(row.querySelector('button[aria-label*="查看运行"]')).not.toBeNull()
  expect(row.querySelector('a[href^="/tasks/"]')).toBeNull()
  row.querySelector<HTMLButtonElement>('button[aria-label*="详情"]')!.click()
  await nextTick()
  const dialog = document.querySelector('.dialog-card')!
  expect(dialog.textContent).toContain(run.id)
  expect(dialog.textContent).toContain(run.command)
  expect(dialog.textContent).toContain('结束时间')
  const detailLink = dialog.querySelector<HTMLAnchorElement>('a[href^="/runs/"]')
  expect(detailLink).not.toBeNull()
  expect(new URL(detailLink!.href).pathname).toBe(`/runs/${run.id}`)
  expect(new URL(detailLink!.href).searchParams.get('return')).toBe('/runs')
  expect(view.root.querySelector('.section-tabs')).toBeNull()
  expect(localStorage.length).toBe(0)
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it('does not offer a reserved log without process-start evidence or display a fabricated exit code', async () => {
  const run = runFixture({ status: 'stopped', slot_released: true, start_at: null, return_code: null,
    duration_seconds: null, log_id: `log_${'c'.repeat(32)}` })
  const view = await mount('/runs', vi.fn().mockResolvedValue(ok(page([run]))))
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')?.textContent).toContain(run.task_name))
  expect(view.root.querySelector('.run-row a[href*="/logs/"]')).toBeNull()
  expect(view.root.querySelector('.run-row')?.textContent).not.toMatch(/退出码\s*0/)
})

it('restores route filters, resets the page on search, and exports the same complete condition', async () => {
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    const query = new URL(url, 'http://panel.invalid').searchParams
    const number = Number(query.get('page') ?? 1)
    return ok(page([runFixture({ status: 'failed', slot_released: true })], number, Number(query.get('page_size') ?? 20), number === 2 ? 21 : 1))
  })
  const view = await mount('/runs?q=old&status=failed&slot_released=true&page=2', fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')).not.toBeNull())
  input(view.root, '搜索记录', ' 同步 & # ')
  button(view.root, '搜索').click()
  await vi.waitFor(() => expect(view.router.currentRoute.value.query.q).toBe('同步 & #'))
  expect(view.router.currentRoute.value.query.page).toBeUndefined()
  expect(view.router.currentRoute.value.query.status).toBe('failed')
  await vi.waitFor(() => expect(view.root.querySelector('a[aria-label="导出 CSV"]')?.getAttribute('href')).toContain('/api/v1/runs/export'))
  const url = new URL(view.root.querySelector('a[aria-label="导出 CSV"]')!.getAttribute('href')!, 'http://panel.invalid')
  expect(url.searchParams.get('q')).toBe('同步 & #')
  expect(url.searchParams.get('status')).toBe('failed')
  expect(url.searchParams.get('slot_released')).toBe('true')
  expect(url.searchParams.has('page')).toBe(false)
  expect(url.searchParams.has('page_size')).toBe(false)
  expect(view.root.querySelector('a[aria-label="导出 CSV"] svg')).not.toBeNull()
  expect(view.root.textContent).not.toContain('导出成功')
})

it('corrects a now-empty final page explicitly and refreshes through the shared header', async () => {
  let reads = 0
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    reads++
    const query = new URL(url, 'http://panel.invalid').searchParams
    return ok(query.get('page') === '4' ? page([], 4, 20, 41) : page([runFixture()], 3, 20, 41))
  })
  const view = await mount('/runs?page=4', fetcher)
  await vi.waitFor(() => expect(view.router.currentRoute.value.query.page).toBe('3'))
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')).not.toBeNull())
  const before = reads
  view.root.querySelector<HTMLButtonElement>('[aria-label="刷新运行记录"]')!.click()
  await vi.waitFor(() => expect(reads).toBe(before + 1))
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')).not.toBeNull())
  expect(view.router.currentRoute.value.query.page).toBe('3')
})

it('omits the all-occupancy filter when submitting a search and clearing filters', async () => {
  const fetcher = vi.fn().mockImplementation(async () => ok(page()))
  const view = await mount('/runs', fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')).not.toBeNull())
  input(view.root, '搜索记录', '同步')
  button(view.root, '搜索').click()
  await vi.waitFor(() => expect(view.router.currentRoute.value.query.q).toBe('同步'))
  expect(view.router.currentRoute.value.query.slot_released).toBeUndefined()
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')).not.toBeNull())
  expect(view.root.querySelector('#run-history-filter-error')).toBeNull()
  button(view.root, '清除筛选').click()
  await vi.waitFor(() => expect(view.router.currentRoute.value.fullPath).toBe('/runs'))
  expect(new URL(view.root.querySelector('a[aria-label="导出 CSV"]')!.getAttribute('href')!, 'http://panel.invalid').search).toBe('')
})

it('reports read failures with a recoverable refresh instead of an empty successful list', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'busy', message: 'Synthetic private detail' } }, { status: 503 }))
    .mockResolvedValue(ok(page()))
  const view = await mount('/runs', fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(view.root.querySelector('.run-row')).toBeNull()
  expect(view.root.textContent).not.toContain('Synthetic private detail')
  button(view.root, '刷新运行记录').click()
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')).not.toBeNull())
  expect(view.root.querySelector('[role="alert"]')).toBeNull()
})

it.each(['/runs', '/runs?q=missing'])('renders an empty or unmatched history with no fabricated records: %s', async path => {
  const view = await mount(path, vi.fn().mockResolvedValue(ok(page([]))))
  await vi.waitFor(() => expect(view.root.querySelector('[aria-busy="true"]')).toBeNull())
  expect(view.root.querySelector('.run-row')).toBeNull()
  expect(view.root.querySelector('[role="alert"]')).toBeNull()
  expect(view.root.textContent).toMatch(/没有|还没有|暂无/)
  expect(view.root.querySelector('a[aria-label="导出 CSV"]')?.getAttribute('href')).toContain('/api/v1/runs/export')
})

it.each(['/runs?q=a&q=b', '/runs?__proto__=synthetic', '/runs?q=%FF'])('rejects invalid route filters with no history read and no unfiltered CSV exit: %s', async path => {
  const fetcher = vi.fn()
  const view = await mount(path, fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(fetcher).not.toHaveBeenCalled()
  expect(view.root.querySelector('a[href^="/api/v1/runs/export"]')).toBeNull()
  expect(view.root.querySelector('.run-row')).toBeNull()
})

it.each(['success', 'error'] as const)('ignores a stale %s after the same subject starts a new session', async outcome => {
  const old = runFixture({ id: `run_${'d'.repeat(32)}`, task_name: '旧会话执行' })
  const fresh = runFixture({ id: `run_${'e'.repeat(32)}`, task_name: '新会话执行' })
  let resolveOld!: (response: Response) => void
  let rejectOld!: (cause: Error) => void
  const fetcher = vi.fn().mockImplementationOnce(() => new Promise<Response>((resolve, reject) => { resolveOld = resolve; rejectOld = reject }))
    .mockResolvedValue(ok(page([fresh])))
  const view = await mount('/runs', fetcher)
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledOnce())
  view.store.session = { ...sessionRecord(), csrf_token: '2'.repeat(64) }
  await vi.waitFor(() => expect(view.root.querySelector('.run-row')?.textContent).toContain(fresh.task_name))
  if (outcome === 'success') resolveOld(ok(page([old])))
  else rejectOld(new TypeError('Synthetic old response'))
  await tick()
  await nextTick()
  expect(view.root.textContent).not.toContain(old.id)
  expect(view.root.textContent).not.toContain(old.task_name)
  expect(view.root.querySelector('.run-row')?.textContent).toContain(fresh.task_name)
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it('aborts old reads when the view leaves and never persists or writes their results', async () => {
  let resolveOld!: (response: Response) => void
  const fetcher = vi.fn().mockImplementationOnce(() => new Promise<Response>(resolve => { resolveOld = resolve }))
  const view = await mount('/runs', fetcher)
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledOnce())
  const signal = fetcher.mock.calls[0]![1].signal as AbortSignal
  view.app.unmount()
  expect(signal.aborted).toBe(true)
  resolveOld(ok(page()))
  await tick()
  expect(localStorage.length).toBe(0)
  expect(fetcher).toHaveBeenCalledOnce()
})
