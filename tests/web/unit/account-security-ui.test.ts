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

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  api.invalidateSession()
})

afterEach(() => {
  api.onUnauthorized = null
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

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
  const input = root.querySelector<HTMLInputElement>(selector)
  if (!input) throw new Error(`missing input: ${selector}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

function expectSecretsNotPersisted() {
  const values = [localStorage, sessionStorage].flatMap(storage =>
    Array.from({ length: storage.length }, (_, index) => storage.getItem(storage.key(index) ?? '') ?? ''),
  )
  for (const secret of ['old-pass-123', 'new-pass-456']) expect(values.join('\n')).not.toContain(secret)
}

it('rotates the password through the existing auth API and returns to login after session revocation', async () => {
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    if (input === '/api/v1/settings/auth') return ok(authState)
    if (input === '/api/v1/settings/api-tokens') return ok({ items: [], max: 64 })
    if (input === '/api/v1/settings/password') {
      expect(options.method).toBe('POST')
      expect(new Headers(options.headers).get('X-CSRF-Token')).toBe(sessionValue.csrf_token)
      expect(new Headers(options.headers).has('X-Request-ID')).toBe(false)
      expect(new Headers(options.headers).has('Idempotency-Key')).toBe(false)
      expect(JSON.parse(options.body as string)).toEqual({ current_password: 'old-pass-123', new_password: 'new-pass-456', revision: 7 })
      return ok({ revoked: true })
    }
    throw new Error(`unexpected request ${input}`)
  })
  vi.stubGlobal('fetch', fetcher)
  const mounted = await mount()
  try {
    await vi.waitFor(() => expect(mounted.root.querySelector('#current-password')).not.toBeNull())
    setInput(mounted.root, '#current-password', 'old-pass-123')
    setInput(mounted.root, '#new-password', 'new-pass-456')
    setInput(mounted.root, '#confirm-password', 'new-pass-456')
    const form = mounted.root.querySelector('#current-password')?.closest('form')
    if (!form) throw new Error('password form is missing')
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(mounted.router.currentRoute.value.name).toBe('login'))
    expect(fetcher.mock.calls.filter(([input]) => input === '/api/v1/settings/auth' || input === '/api/v1/settings/password')).toHaveLength(2)
    expect(mounted.session.authenticated).toBe(false)
    expectSecretsNotPersisted()
  } finally { mounted.close() }
})

it('keeps an uncertain revoking write locked instead of sending a second password change', async () => {
  let attempts = 0
  const fetcher = vi.fn(async (input: string) => {
    if (input === '/api/v1/settings/auth') return ok(authState)
    if (input === '/api/v1/settings/api-tokens') return ok({ items: [], max: 64 })
    if (input === '/api/v1/settings/password') { attempts++; throw new Error('response lost') }
    throw new Error(`unexpected request ${input}`)
  })
  vi.stubGlobal('fetch', fetcher)
  const mounted = await mount()
  try {
    await vi.waitFor(() => expect(mounted.root.querySelector('#current-password')).not.toBeNull())
    setInput(mounted.root, '#current-password', 'old-pass-123')
    setInput(mounted.root, '#new-password', 'new-pass-456')
    setInput(mounted.root, '#confirm-password', 'new-pass-456')
    const form = mounted.root.querySelector('#current-password')?.closest('form')
    if (!form) throw new Error('password form is missing')
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(mounted.root.textContent).toContain('确认登录状态'))
    expect(attempts).toBe(1)
    expect(mounted.root.querySelector<HTMLButtonElement>('#current-password')?.disabled).toBe(true)
    expectSecretsNotPersisted()
  } finally { mounted.close() }
})
