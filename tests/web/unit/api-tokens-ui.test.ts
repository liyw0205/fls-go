import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { useSessionStore } from '../../../web/src/session'
import AccountSecurityView from '../../../web/src/views/AccountSecurityView.vue'

const authState = {
  username: 'admin',
  credentials_version: 2,
  revision: 7,
  totp_enabled: false,
  notification_configured: false,
  notification_enabled: false,
}
const sessionValue = {
  subject: 'admin' as const,
  verification: 'not_configured' as const,
  csrf_token: 'a'.repeat(64),
  expires_at: '2099-01-01T00:00:00Z',
}
const ok = (data: unknown) => Response.json({ ok: true, data })
// The security page also mounts the proxy scope selector; answer its bindings read.
const bindings = () => ok({ bindings: {} })
const failed = (status: number, code: string) => Response.json({ ok: false, error: { code, message: code } }, { status })
const record = {
  id: 'tok_' + '1'.repeat(32),
  name: 'deploy',
  scope: 'read' as const,
  created_at: new Date('2026-12-01T00:00:00Z').toISOString(),
  use_count: 3,
  last_used_at: new Date('2026-12-02T00:00:00Z').toISOString(),
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  api.invalidateSession()
})
afterEach(() => { api.onUnauthorized = null; vi.unstubAllGlobals(); vi.restoreAllMocks() })

async function mount() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'security-instance'
  session.status = 'ready'
  session.session = sessionValue
  api.csrf = sessionValue.csrf_token
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/security', component: AccountSecurityView },
      { path: '/login', name: 'login', component: { template: '<main>login</main>' } },
    ],
  })
  await router.push('/security')
  await router.isReady()
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(AccountSecurityView).use(pinia).use(router)
  app.mount(root)
  return { root, router, session, close: () => { app.unmount(); root.remove(); session.clear() } }
}

function setInput(root: HTMLElement, selector: string, value: string) {
  const input = root.querySelector<HTMLInputElement | HTMLSelectElement>(selector)
  if (!input) throw new Error(`missing input: ${selector}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

it('lists tokens, creates a one-time token with the password and revokes it', async () => {
  let list: unknown[] = []
  let issued = ''
  vi.stubGlobal('fetch', vi.fn(async (input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/settings/auth') return ok(authState)
    if (url.pathname === '/api/v1/service-proxies') return bindings()
    if (url.pathname === '/api/v1/proxies') return ok({ items: [], page: 1, page_size: 20, total: 0 })
    if (url.pathname === '/api/v1/settings/api-tokens' && (options.method ?? 'GET') === 'GET') return ok({ items: list, max: 64 })
    if (url.pathname === '/api/v1/settings/api-tokens' && (options.method ?? 'GET') === 'POST') {
      const body = JSON.parse(options.body as string)
      expect(body).toMatchObject({ name: 'deploy', scope: 'read', current_password: 'old-pass-123', revision: 7 })
      issued = 'b'.repeat(64)
      list = [record]
      return Response.json({ ok: true, data: { token: issued, record } }, { status: 201 })
    }
    if (url.pathname === `/api/v1/settings/api-tokens/${record.id}` && options.method === 'DELETE') {
      expect(JSON.parse(options.body as string)).toEqual({ current_password: 'old-pass-123', revision: 7 })
      list = []
      return ok({ revoked: true })
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const mounted = await mount()
  try {
    await vi.waitFor(() => expect(mounted.root.textContent).toContain('还没有 API 令牌'))
    setInput(mounted.root, '#api-token-name', 'deploy')
    setInput(mounted.root, '#api-token-scope', 'read')
    setInput(mounted.root, '#api-token-password', 'old-pass-123')
    mounted.root.querySelector('#api-token-name')!.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(mounted.root.querySelector<HTMLInputElement>('#api-token-value')?.value).toBe(issued))
    expect(mounted.root.textContent).toContain('已使用 1 / 64')
    expect(mounted.root.textContent).toContain('deploy')
    expect(mounted.root.querySelector<HTMLInputElement>('#api-token-password')?.value).toBe('')
    // The plaintext token never lands in browser storage.
    const stored = [localStorage, sessionStorage].flatMap(storage => Array.from({ length: storage.length }, (_, index) => storage.getItem(storage.key(index) ?? '') ?? '')).join('\n')
    expect(stored).not.toContain(issued)
    mounted.root.querySelector<HTMLButtonElement>('[aria-label="删除令牌 deploy"]')!.click()
    setInput(mounted.root, '#api-token-password', 'old-pass-123')
    await vi.waitFor(() => expect([...mounted.root.querySelectorAll<HTMLButtonElement>('button')].some(button => button.textContent?.includes('确认删除'))).toBe(true))
    const confirm = [...mounted.root.querySelectorAll<HTMLButtonElement>('button')].find(button => button.textContent?.includes('确认删除'))!
    confirm.click()
    await vi.waitFor(() => expect(mounted.root.textContent).toContain('还没有 API 令牌'))
    expect(mounted.root.textContent).toContain('令牌已删除')
  } finally { mounted.close() }
})

it('keeps a stale revision and a capacity error visible without issuing a token', async () => {
  let created = 0
  vi.stubGlobal('fetch', vi.fn(async (input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/settings/auth') return ok(authState)
    if (url.pathname === '/api/v1/service-proxies') return bindings()
    if (url.pathname === '/api/v1/proxies') return ok({ items: [], page: 1, page_size: 20, total: 0 })
    if (url.pathname === '/api/v1/settings/api-tokens' && (options.method ?? 'GET') === 'GET') return ok({ items: [], max: 64 })
    if (url.pathname === '/api/v1/settings/api-tokens' && (options.method ?? 'GET') === 'POST') {
      created++
      return failed(409, created === 1 ? 'stale_revision' : 'token_limit')
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const mounted = await mount()
  try {
    await vi.waitFor(() => expect(mounted.root.textContent).toContain('还没有 API 令牌'))
    setInput(mounted.root, '#api-token-name', 'deploy')
    setInput(mounted.root, '#api-token-password', 'old-pass-123')
    mounted.root.querySelector('#api-token-name')!.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(mounted.root.textContent).toContain('账户信息已变化'))
    expect(mounted.root.querySelector('#api-token-value')).toBeNull()
    mounted.root.querySelector('#api-token-name')!.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(mounted.root.textContent).toContain('数量已达上限'))
    expect(created).toBe(2)
    expect(mounted.root.querySelector('#api-token-value')).toBeNull()
  } finally { mounted.close() }
})
