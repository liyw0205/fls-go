import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { listReferences } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import type { ProxyConfig } from '../../../web/src/proxies'
import { operationFixture } from '../fixtures/operation-fixture'
import PanelApp from '../../../web/src/App.vue'

afterEach(() => { localStorage.clear(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession(); api.onUnauthorized = null })

it('keeps proxy passwords out of browser storage and preserves unknown writes across remounts', async () => {
  localStorage.clear()
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  const instance = 'p'.repeat(32)
  session.initialized = true
  session.instanceId = instance
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  session.status = 'ready'
  api.csrf = session.session.csrf_token
  const proxy: ProxyConfig = { id: `proxy_${'a'.repeat(32)}`, name: 'Authenticated', type: 'http', host: '127.0.0.1', port: 8080, username: 'user', password_set: true, url: '', enabled: true, revision: 1, task_count: 0, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
  const ok = (data: unknown, status = 200, id?: string) => Response.json({ ok: true, data, ...(id ? { request_id: id } : {}) }, { status })
  let created = false
  let release: ((value: Response) => void) | undefined
  let writes = 0
  let requestID = ''
  const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (options.method === 'POST') {
      writes++
      requestID = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences(instance, 'admin').find(item => item.request_id === requestID)?.target).toBe('proxies.create')
      expect(JSON.parse(options.body as string)).toMatchObject({ password_mode: 'replace', password: 'first-secret' })
      return new Promise<Response>(resolve => { release = resolve })
    }
    if (options.method === 'PUT') { writes++; throw new Error('synthetic lost response') }
    if (url.startsWith('/api/v1/operations/')) return Response.json({ ok: false, error: { code: 'not_found' } }, { status: 404 })
    return ok({ items: created ? [proxy] : [], page: 1, page_size: 20, total: created ? 1 : 0 })
  })
  vi.stubGlobal('fetch', fetcher)
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  app.mount(root)
  const input = (selector: string, value: string, event = 'input') => { const element = root.querySelector<HTMLInputElement>(selector)!; element.value = value; element.dispatchEvent(new Event(event, { bubbles: true })) }
  try {
    await router.push('/proxies')
    await vi.waitFor(() => expect(root.textContent).toContain('暂无代理'))
    const newButton = () => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.includes('新建代理'))!
    newButton().click()
    await nextTick()
    input('#proxy-name', proxy.name)
    input('#proxy-host', proxy.host)
    input('#proxy-user', proxy.username)
    input('#proxy-password-mode', 'replace', 'change')
    await nextTick()
    input('#proxy-password', 'first-secret')
    const submit = () => root.querySelector<HTMLFormElement>('.proxy-editor')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    submit(); submit()
    await vi.waitFor(() => expect(writes).toBe(1))
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('first-secret')
    await nextTick()
    expect(root.querySelector<HTMLInputElement>('#proxy-password')?.value).toBe('')
    created = true
    release!(ok(operationFixture({ request_id: requestID, kind: 'proxies.create', resource_type: 'proxy', resource_id: proxy.id, result: { proxy } }), 201, requestID))
    await vi.waitFor(() => expect(root.textContent).toContain('代理已保存'))
    await vi.waitFor(() => expect(root.querySelector(`[aria-label="编辑 ${proxy.name}"]`)).not.toBeNull())
    root.querySelector<HTMLButtonElement>(`[aria-label="编辑 ${proxy.name}"]`)!.click()
    await nextTick()
    input('#proxy-password-mode', 'replace', 'change')
    await nextTick()
    input('#proxy-password', 'unknown-secret')
    submit()
    await vi.waitFor(() => expect(writes).toBe(2))
    await vi.waitFor(() => expect(listReferences(instance, 'admin').some(item => item.target === 'proxies.update' && item.status === 'unknown')).toBe(true))
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('unknown-secret')
    await router.push('/service')
    await router.push('/proxies')
    await vi.waitFor(() => expect(root.textContent).toContain('原代理操作结果待核对'))
    await vi.waitFor(() => expect(newButton().disabled).toBe(true))
    newButton().click()
    expect(writes).toBe(2)
    session.clear()
    await nextTick()
    expect(root.querySelector('#proxy-password')).toBeNull()
    expect(root.textContent).not.toContain(proxy.name)
  } finally { app.unmount(); root.remove(); session.clear() }
})
