import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App as VueApp } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import App from './App.vue'
import { createPanelRouter, safeReturnPath } from './router'
import { useSessionStore } from './session'
import { api } from './api'
import type { Challenge } from './models'
import { record } from './test/health-fixture'

const apps: VueApp[] = []
const stores: ReturnType<typeof useSessionStore>[] = []
const sessionRecord = () => ({ subject: 'admin', verification: 'verified' as const, csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 60000).toISOString() })
const challengeRecord = (extra: Partial<Challenge> = {}): Challenge => ({ challenge_id: 'b'.repeat(64), method: 'totp', expires_at: new Date(Date.now() + 60000).toISOString(), ...extra })
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })

async function mountPanel(path = '/login', options: { required?: boolean; challenge?: Challenge; authenticated?: boolean; initialize?: boolean } = {}) {
  const pinia = createPinia()
  const store = useSessionStore(pinia)
  store.initialized = !options.initialize
  store.instanceId = record.instance_id
  store.setup = { required: options.required ?? false, bootstrap_ready: options.required ?? false }
  store.status = 'anonymous'
  if (options.challenge) { store.challenge = options.challenge; store.status = 'challenge' }
  if (options.authenticated) { store.session = sessionRecord(); store.status = 'ready'; api.csrf = store.session.csrf_token }
  stores.push(store)
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push(path)
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(App).use(pinia).use(router)
  app.mount(root)
  apps.push(app)
  await nextTick()
  return { root, store, router, app }
}

function input(root: HTMLElement, selector: string, value: string) {
  const element = root.querySelector<HTMLInputElement>(selector)!
  element.value = value
  element.dispatchEvent(new Event('input', { bubbles: true }))
}
function submit(root: HTMLElement) { root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })) }
function checkStoredSecrets(...secrets: string[]) {
  const stored = JSON.stringify({ local: { ...localStorage }, session: { ...sessionStorage } })
  for (const secret of secrets) expect(stored).not.toContain(secret)
  // Vue Router stores only scroll positions; no application secrets may enter this cache.
  expect(Object.keys(sessionStorage).filter(key => key !== 'vue-router:scroll')).toEqual([])
  expect(localStorage.length).toBe(0)
}

afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  stores.splice(0).forEach(store => store.clear())
  document.body.replaceChildren()
  document.body.style.overflow = ''
  localStorage.clear()
  sessionStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('allows only registered internal return paths and ID-only original request queries', () => {
  expect(safeReturnPath('/operations/op_' + 'a'.repeat(32))).toBe('/operations/op_' + 'a'.repeat(32))
  expect(safeReturnPath('/operations?request_id=' + 'a'.repeat(32))).toBe('/operations?request_id=' + 'a'.repeat(32))
  for (const value of ['https://other.invalid/service', '//other.invalid/service', '/\\other.invalid/service', '/service#secret', '/login', '/operations?admin_token=secret', '/operations?request_id=' + 'a'.repeat(32) + '&request_id=' + 'b'.repeat(32), ['service'], null]) expect(safeReturnPath(value)).toBe('/service')
})

it('restores only bounded task-list filters without duplicates or secret parameters', () => {
  expect(safeReturnPath('/tasks/new')).toBe('/tasks/new')
  expect(safeReturnPath('/tasks/task_' + 'b'.repeat(32) + '/edit')).toBe('/tasks/task_' + 'b'.repeat(32) + '/edit')
  expect(safeReturnPath('/tasks?page=1000000&enabled=false&q=test')).toBe('/tasks?page=1000000&enabled=false&q=test')
  for (const value of ['/tasks?page=1&page=2', '/tasks?q=a&q=b', '/tasks?token=synthetic', '/tasks?page=1000001', '/tasks?q=%00', '/tasks?q=' + encodeURIComponent('中'.repeat(67))]) expect(safeReturnPath(value)).toBe('/tasks')
})

it('initializes with real setup request and clears both secret fields before navigating to login', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ initialized: true }, 201))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/setup', { required: true })
  input(view.root, '#bootstrap', 'synthetic-bootstrap-secret')
  input(view.root, '#new-admin', 'synthetic-admin-secret')
  submit(view.root)
  await nextTick()
  expect(view.root.querySelector<HTMLInputElement>('#bootstrap')?.value ?? '').toBe('')
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  const options = fetcher.mock.calls[0]![1] as RequestInit
  expect(JSON.parse(options.body as string)).toEqual({ bootstrap_token: 'synthetic-bootstrap-secret', admin_token: 'synthetic-admin-secret' })
  expect(view.store.authenticated).toBe(false)
  expect(localStorage.length).toBe(0)
  checkStoredSecrets('synthetic-bootstrap-secret', 'synthetic-admin-secret')
})

it('uses cookie login and remember, then returns to the original internal page', async () => {
  const fetcher = vi.fn().mockImplementation((url: string) => Promise.resolve(ok(url.endsWith('/auth/login') ? { session: sessionRecord() } : record)))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/login?return=%2Fservice')
  input(view.root, '#admin-token', 'synthetic-admin-secret')
  const remember = view.root.querySelector<HTMLInputElement>('input[type="checkbox"]')!
  remember.checked = true
  remember.dispatchEvent(new Event('change', { bubbles: true }))
  submit(view.root)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('service'))
  expect(view.store.authenticated).toBe(true)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ admin_token: 'synthetic-admin-secret', remember: true, mode: 'cookie' })
  expect(view.root.textContent).not.toContain('synthetic-admin-secret')
  expect(localStorage.length).toBe(0)
})

it('treats 202 as an unverified challenge, never as an authenticated session', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({ verification_required: true, challenge: challengeRecord() }, 202)))
  const view = await mountPanel('/login')
  input(view.root, '#admin-token', 'synthetic-admin-secret')
  submit(view.root)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('verify'))
  expect(view.store.authenticated).toBe(false)
  expect(view.root.textContent).toContain('动态验证码')
  expect(view.root.textContent).not.toContain('重新发送')
  expect(view.root.querySelector<HTMLInputElement>('#verification-code')?.value).toBe('')
})

it('verifies a challenge with a code, clears the input, and establishes the session', async () => {
  const fetcher = vi.fn().mockImplementation((url: string) => Promise.resolve(ok(url.endsWith('/auth/verify') ? { session: sessionRecord() } : record)))
  vi.stubGlobal('fetch', fetcher)
  const challenge = challengeRecord()
  const view = await mountPanel('/verify', { challenge })
  input(view.root, '#verification-code', '123456')
  submit(view.root)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('service'))
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ challenge_id: challenge.challenge_id, code: '123456' })
  expect(view.store.challenge).toBeNull()
  checkStoredSecrets(challenge.challenge_id, '123456', sessionRecord().csrf_token)
})

it('disables resend during cooldown or unknown delivery and never sends automatically', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/verify', { challenge: challengeRecord({ method: 'notification', delivery_status: 'sent', resend_at: new Date(Date.now() + 30000).toISOString() }) })
  const resend = () => Array.from(view.root.querySelectorAll('button')).find(button => button.textContent?.includes('重发') || button.textContent?.includes('重新发送'))!
  expect(resend().disabled).toBe(true)
  expect(resend().textContent).toContain('秒后重发')
  view.store.challenge = challengeRecord({ method: 'notification', delivery_status: 'unknown' })
  await nextTick()
  expect(view.root.textContent).toContain('发送结果未知')
  expect(resend().disabled).toBe(true)
  resend().click()
  expect(fetcher).not.toHaveBeenCalled()
})

it('manually resends a notification challenge only after cooldown', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ verification_required: true, challenge: challengeRecord({ method: 'notification', delivery_status: 'sent', resend_at: new Date(Date.now() + 30000).toISOString() }) }, 202))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/verify', { challenge: challengeRecord({ method: 'notification', delivery_status: 'failed' }) })
  const resend = Array.from(view.root.querySelectorAll('button')).find(button => button.textContent?.includes('重新发送'))!
  expect(resend.disabled).toBe(false)
  expect(fetcher).not.toHaveBeenCalled()
  resend.click()
  await vi.waitFor(() => expect(view.store.challenge?.delivery_status).toBe('sent'))
  expect(fetcher).toHaveBeenCalledTimes(1)
  expect(fetcher.mock.calls[0]![0]).toBe('/api/v1/auth/resend-code')
})

it('returns to login after a refresh loses its memory-only challenge', async () => {
  const view = await mountPanel('/verify')
  expect(view.router.currentRoute.value.name).toBe('login')
  expect(view.root.textContent).toContain('管理员登录')
})

it('does not let a late login response revive an unmounted authentication view', async () => {
  let complete!: (response: Response) => void
  vi.stubGlobal('fetch', vi.fn().mockImplementation(() => new Promise<Response>(resolve => { complete = resolve })))
  const view = await mountPanel('/login')
  input(view.root, '#admin-token', 'synthetic-admin-secret')
  submit(view.root)
  await nextTick()
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  complete(ok({ session: sessionRecord() }))
  await vi.waitFor(() => expect(view.store.status).toBe('anonymous'))
  expect(view.store.authenticated).toBe(false)
  expect(api.csrf).toBeNull()
})

it('preserves the ID-only original request on session invalidation without replaying writes', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/operations?request_id=' + 'c'.repeat(32), { authenticated: true })
  view.store.clear()
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  expect(view.router.currentRoute.value.query.return).toBe('/operations?request_id=' + 'c'.repeat(32))
  expect(fetcher.mock.calls.every(call => !call[1]?.method || call[1].method === 'GET')).toBe(true)
})

it('focuses and traps the mobile drawer, then restores menu focus on Escape', async () => {
  vi.stubGlobal('innerWidth', 390)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(record)))
  const view = await mountPanel('/service', { authenticated: true })
  const menu = view.root.querySelector<HTMLButtonElement>('[aria-label="打开导航"]')!
  menu.click()
  await nextTick(); await nextTick()
  const drawer = view.root.querySelector<HTMLElement>('#panel-navigation')!
  expect(drawer.getAttribute('aria-modal')).toBe('true')
  expect(view.root.querySelector('.workspace')?.hasAttribute('inert')).toBe(true)
  expect(drawer.contains(document.activeElement)).toBe(true)
  const targets = drawer.querySelectorAll<HTMLElement>('a[href],button:not(:disabled)')
  targets[targets.length - 1]!.focus()
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true }))
  expect(document.activeElement).toBe(targets[0])
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
  await nextTick(); await nextTick()
  expect(menu.getAttribute('aria-expanded')).toBe('false')
  expect(document.activeElement).toBe(menu)
  expect(document.body.style.overflow).toBe('')
  expect(view.root.querySelector('.workspace')?.hasAttribute('inert')).toBe(false)
})

it('checks setup and the cookie session before choosing the authenticated route', async () => {
  const fetcher = vi.fn().mockImplementation((url: string) => Promise.resolve(ok(url.endsWith('/auth/setup') ? { required: false, bootstrap_ready: false } : url.endsWith('/auth/session') ? sessionRecord() : record)))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/service', { initialize: true })
  expect(view.router.currentRoute.value.name).toBe('service')
  expect(fetcher.mock.calls.slice(0, 3).map(call => call[0])).toEqual(['/api/v1/health', '/api/v1/auth/setup', '/api/v1/auth/session'])
  expect(view.store.instanceId).toBe(record.instance_id)
})

it('shows an expired challenge and permits only returning to login', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/verify', { challenge: challengeRecord({ expires_at: new Date(Date.now() - 1000).toISOString() }) })
  expect(view.root.textContent).toContain('验证已过期')
  expect(view.root.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(true)
  Array.from(view.root.querySelectorAll('button')).find(button => button.textContent?.includes('返回登录'))!.click()
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  expect(view.store.challenge).toBeNull()
  expect(fetcher).not.toHaveBeenCalled()
})

it('keeps secrets cleared and displays only a safe error after login rejection', async () => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'invalid', message: 'synthetic-admin-secret' } }, { status: 401 }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/login')
  input(view.root, '#admin-token', 'synthetic-admin-secret')
  submit(view.root)
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('登录已失效'))
  expect(view.root.querySelector<HTMLInputElement>('#admin-token')?.value).toBe('')
  expect(view.root.textContent).not.toContain('synthetic-admin-secret')
  expect(fetcher).toHaveBeenCalledTimes(1)
  checkStoredSecrets('synthetic-admin-secret')
})

it('validates the existing login token by UTF-8 bytes rather than character count', async () => {
  const fetcher = vi.fn().mockImplementation((url: string) => Promise.resolve(ok(url.endsWith('/auth/login') ? { session: sessionRecord() } : record)))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel()
  input(view.root, '#admin-token', '中'.repeat(6))
  submit(view.root)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('service'))
  expect(JSON.parse(fetcher.mock.calls[0]![1].body).admin_token).toBe('中'.repeat(6))
  checkStoredSecrets('中'.repeat(6))
})

it('rejects an over-limit UTF-8 login token before sending or persisting it', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel()
  input(view.root, '#admin-token', '中'.repeat(171))
  submit(view.root)
  await nextTick()
  expect(fetcher).not.toHaveBeenCalled()
  expect(view.root.textContent).toContain('512 字节')
  checkStoredSecrets('中'.repeat(171))
})

it('does not duplicate a pending login request', async () => {
  let complete!: (response: Response) => void
  const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => { complete = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/login')
  input(view.root, '#admin-token', 'synthetic-admin-secret')
  submit(view.root)
  submit(view.root)
  expect(fetcher).toHaveBeenCalledTimes(1)
  complete(Response.json({ ok: false, error: { code: 'invalid', message: 'Rejected' } }, { status: 400 }))
  await vi.waitFor(() => expect(view.store.status).toBe('error'))
})

it('logs out through the real revocation endpoint and immediately clears memory', async () => {
  const fetcher = vi.fn().mockImplementation((url: string) => Promise.resolve(ok(url.endsWith('/auth/logout') ? { revoked: true } : record)))
  vi.stubGlobal('fetch', fetcher)
  const view = await mountPanel('/service', { authenticated: true })
  view.root.querySelector<HTMLButtonElement>('[aria-label="退出登录"]')!.click()
  expect(view.store.authenticated).toBe(false)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  expect(fetcher.mock.calls.filter(call => call[0] === '/api/v1/auth/logout')).toHaveLength(1)
  expect(api.csrf).toBeNull()
  expect(view.root.querySelector<HTMLInputElement>('#admin-token')?.value).toBe('')
})
