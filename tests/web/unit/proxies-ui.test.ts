import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { listReferences } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import type { ProxyConfig } from '../../../web/src/proxies'
import { operationFixture, jobFixture } from '../fixtures/operation-fixture'
import { isProxyCheck, type ProxyCheck } from '../../../web/src/proxy-checks'
import PanelApp from '../../../web/src/App.vue'

afterEach(() => { localStorage.clear(); sessionStorage.clear(); document.body.replaceChildren(); vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession(); api.onUnauthorized = null })

it('detects an unsaved draft without caching its secret, binds retries, and locks unknown diagnostic writes across remounts', async () => {
  localStorage.clear()
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  const instance = 'q'.repeat(32)
  session.initialized = true
  session.instanceId = instance
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  session.status = 'ready'; api.csrf = session.session.csrf_token
  const proxy: ProxyConfig = { id: `proxy_${'a'.repeat(32)}`, name: 'Saved', type: 'http', host: '127.0.0.1', port: 8080, username: 'user', password_set: true, url: '', enabled: true, revision: 2, task_count: 0, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
  const snapshot = { origin: 'draft' as const, proxy_id: '', revision: 0, name: 'Draft', type: 'http' as const, host: '127.0.0.1', port: 8080, url: '', enabled: true, password_set: true }
  const sample = { snapshot, mode: 'test', retry_of: '', items: [{ target: 'http://target.invalid/sample', attempt: 1, mode: 'test', http_status: 200, duration_ms: 12, bytes: 6, reachable: true, complete: true, code: '' }] }
  const check: ProxyCheck = { snapshot, mode: 'test', targets: ['http://target.invalid/sample'], retry_of: '', job: jobFixture({ kind: 'proxies.check', resource_type: 'proxy_check', result: sample }) }
  expect(isProxyCheck(check)).toBe(true)
  expect(isProxyCheck({ ...check, job: { ...check.job, input: { password: 'leak' } } })).toBe(false)
  expect(isProxyCheck({ ...check, snapshot: { ...snapshot, revision: 1 } })).toBe(false)
  let created = false
  let writes = 0
  const bodies: Record<string, unknown>[] = []
  const ok = (data: unknown, status = 200, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    process.stdout.write(`METH=${options?.method} url=${url}\n`);
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (options.method === 'POST') {
      writes++; bodies.push(JSON.parse(options.body as string))
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences(instance, 'admin').find(ref => ref.request_id === id)).toBeDefined()
      if (writes >= 3) throw new Error('lost diagnostic response')
      if (writes === 1) expect(bodies[0]).toMatchObject({ configuration: { password_mode: 'replace', password: 'draft-secret' }, revision: 0 })
      created = true
      const queuedJob = { ...check.job, status: 'queued', result: {} }
      return ok({ operation: operationFixture({ id: queuedJob.operation_id, request_id: id, kind: 'proxies.check', resource_type: 'proxy_check', resource_id: check.job.id, state: 'accepted', result: { job_id: check.job.id } }), job: queuedJob }, 202, id)
    }
    if (url.startsWith('/api/v1/proxy-checks?')) return ok({ items: created ? [check] : [], page: 1, page_size: 20, total: created ? 1 : 0 })
    if (url.startsWith('/api/v1/proxy-checks/')) return ok(check)
    if (url.startsWith('/api/v1/operations/')) return Response.json({ ok: false, error: { code: 'not_found' } }, { status: 404 })
    return ok({ items: [proxy], page: 1, page_size: 20, total: 1 })
  }))
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div'); document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router); app.mount(root)
  const button = (text: string, container: ParentNode = root) => Array.from(container.querySelectorAll<HTMLButtonElement>('button')).find(value => value.textContent?.includes(text))!
  const checkDialog = () => Array.from(document.body.querySelectorAll<HTMLElement>('.check-dialog')).at(-1)!
  const input = (selector: string, value: string, event = 'input') => { const element = (root.querySelector(selector) || document.body.querySelector(selector)) as HTMLInputElement; element.value = value; element.dispatchEvent(new Event(event, { bubbles: true })) }
  try {
    await router.push('/proxies'); await vi.waitFor(() => expect(root.querySelectorAll('.page-tabs [role="tab"]').length).toBe(2))
    ;(Array.from(root.querySelectorAll<HTMLButtonElement>('.page-tabs [role="tab"]')).find(t => t.textContent === '代理列表'))!.click()
    await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('.proxies-page > .section-heading button[title="新建代理"]')).not.toBeNull())
    root.querySelector<HTMLButtonElement>('.proxies-page > .section-heading button[title="新建代理"]')!.click()
    await vi.waitFor(() => expect(document.body.querySelector('#proxy-name')).not.toBeNull())
    input('#proxy-name', 'Draft');     input('#proxy-host', '127.0.0.1'); input('#proxy-user', 'user'); const noSecret = document.body.querySelector<HTMLInputElement>('#proxy-password-empty')!; noSecret.checked = false; noSecret.dispatchEvent(new Event('change', { bubbles: true })); await nextTick(); input('#proxy-password', 'draft-secret')
    await vi.waitFor(() => expect(Array.from(document.body.querySelectorAll('button')).some(b => b.textContent?.includes('检测当前填写内容'))).toBe(true))
    button('检测当前填写内容', document.body).click()
    await vi.waitFor(() => expect(checkDialog()).not.toBeUndefined())
    expect(writes).toBe(0)
    button('开始检测', checkDialog()).click(); button('开始检测', checkDialog()).click()
    await new Promise(r => setTimeout(r, 600))
    process.stdout.write(`REAL_WAIT writes=${writes} lines=${document.body.innerHTML.length}\n`)
    await vi.waitFor(() => expect(checkDialog().textContent).toContain('HTTP 200'))
    process.stdout.write(`CHECK_TXT writes=${writes} txt=${checkDialog().textContent}\n`)
    expect(writes).toBe(1)
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('draft-secret')
    expect(document.body.querySelector<HTMLInputElement>('#proxy-password')?.value ?? '').toBe('')
    document.querySelector<HTMLButtonElement>('[aria-label="关闭代理检测浮窗"]')!.click()
    await vi.waitFor(() => expect(document.body.querySelector('.check-dialog')).toBeNull())
    root.querySelector<HTMLButtonElement>('[aria-label="检测 Saved"]')!.click()
    await vi.waitFor(() => expect(checkDialog()?.querySelector('h3')?.textContent).toContain('Saved'))
    await vi.waitFor(() => expect(button('开始检测', checkDialog()).disabled).toBe(false))
    button('开始检测', checkDialog()).click()
    await vi.waitFor(() => expect(writes).toBe(2))
    await vi.waitFor(() => expect(button('重新检测', checkDialog()).disabled).toBe(false))
    button('重新检测', checkDialog()).click()
    await vi.waitFor(() => expect(writes).toBe(3))
    await vi.waitFor(() => expect(document.body.textContent).toContain('上次检测操作结果待确认'))
    await router.push('/service'); await router.push('/proxies?tab=proxies')
    await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('[aria-label="检测 Saved"]')).not.toBeNull())
  } finally { app.unmount(); root.remove(); session.clear() }
})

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
  const input = (selector: string, value: string, event = 'input') => { const element = (root.querySelector(selector) || document.body.querySelector(selector)) as HTMLInputElement; element.value = value; element.dispatchEvent(new Event(event, { bubbles: true })) }
  try {
    await router.push('/proxies?tab=proxies')
    await vi.waitFor(() => expect(root.textContent).toContain('暂无代理'))
    const newButton = () => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(button => button.textContent?.includes('新建代理'))!
    newButton().click()
    await nextTick()
    input('#proxy-name', proxy.name)
    input('#proxy-host', proxy.host)
    input('#proxy-user', proxy.username)
    const noSecret = document.body.querySelector<HTMLInputElement>('#proxy-password-empty')!; noSecret.checked = false; noSecret.dispatchEvent(new Event('change', { bubbles: true })); await nextTick()
    input('#proxy-password', 'first-secret')
    const submit = () => document.body.querySelector<HTMLFormElement>('.proxy-editor')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    submit(); submit()
    await vi.waitFor(() => expect(writes).toBe(1))
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('first-secret')
    await nextTick()
    expect(document.body.querySelector<HTMLInputElement>('#proxy-password')?.value ?? '').toBe('')
    created = true
    release!(ok(operationFixture({ request_id: requestID, kind: 'proxies.create', resource_type: 'proxy', resource_id: proxy.id, result: { proxy } }), 201, requestID))
    await vi.waitFor(() => expect(root.textContent).toContain('代理已保存'))
    await vi.waitFor(() => expect(root.querySelector(`[aria-label="编辑 ${proxy.name}"]`)).not.toBeNull())
    root.querySelector<HTMLButtonElement>(`[aria-label="编辑 ${proxy.name}"]`)!.click()
    await nextTick()
    input('#proxy-password', 'unknown-secret')
    submit()
    await vi.waitFor(() => expect(writes).toBe(2))
    await vi.waitFor(() => expect(listReferences(instance, 'admin').some(item => item.target === 'proxies.update' && item.status === 'unknown')).toBe(true))
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('unknown-secret')
    await router.push('/service')
    await router.push('/proxies?tab=proxies')
    await vi.waitFor(() => expect(root.textContent).toContain('上次代理操作结果尚未确认'))
    await vi.waitFor(() => expect(newButton().disabled).toBe(true))
    newButton().click()
    expect(writes).toBe(2)
    session.clear()
    await nextTick()
    expect(document.body.querySelector('#proxy-password')).toBeNull()
    expect(root.textContent).not.toContain(proxy.name)
  } finally { app.unmount(); root.remove(); session.clear() }
})
