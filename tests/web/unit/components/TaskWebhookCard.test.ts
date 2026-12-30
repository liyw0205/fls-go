import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../../web/src/api'
import { createPanelRouter } from '../../../../web/src/router'
import { useSessionStore } from '../../../../web/src/session'
import TaskWebhookCard from '../../../../web/src/components/TaskWebhookCard.vue'

const token = 'a'.repeat(64)
const apps: App[] = []
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })

function handler(state: { configured: boolean; calls: string[] }): typeof fetch {
  return (async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), 'http://localhost').pathname
    const method = init?.method ?? 'GET'
    state.calls.push(`${method} ${path}`)
    if (path === '/api/v1/settings/auth') return ok({ username: 'admin', credentials_version: 2, revision: 3, totp_enabled: false, notification_configured: false, notification_enabled: false })
    if (path.endsWith('/webhook') && method === 'GET') return ok({ configured: state.configured, trigger_count: state.configured ? 2 : 0, ...(state.configured ? { created_at: '2026-12-30T00:00:00Z', last_used_at: '2026-12-30T01:00:00Z' } : {}) })
    if (path.endsWith('/webhook') && method === 'POST') { state.configured = true; return ok({ token }, 201) }
    if (path.endsWith('/webhook') && method === 'DELETE') { state.configured = false; return ok({ revoked: true }) }
    return ok({ error: { code: 'not_found', message: 'no' } }, 404)
  }) as typeof fetch
}

const flush = async () => { for (let round = 0; round < 6; round += 1) { await new Promise(resolve => setTimeout(resolve, 0)); await nextTick() } }
async function mount(state: { configured: boolean; calls: string[] }) {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'test-instance'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  session.status = 'ready'
  api.csrf = session.session.csrf_token
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push('/tasks')
  vi.stubGlobal('fetch', handler(state))
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(TaskWebhookCard, { taskId: 'c'.repeat(32) })
  app.use(pinia).use(router).mount(root)
  apps.push(app)
  await flush()
  return root
}

beforeEach(() => { vi.unstubAllGlobals() })
afterEach(() => { while (apps.length) apps.pop()?.unmount(); document.body.innerHTML = ''; api.csrf = null })

it('issues a token after password confirmation and shows the full URL once', async () => {
  const state = { configured: false, calls: [] as string[] }
  const root = await mount(state)
  expect(root.textContent).toContain('当前未配置')
  const pass = root.querySelector<HTMLInputElement>('#webhook-password')!
  pass.value = 'secret-pass'
  pass.dispatchEvent(new Event('input'))
  ;(root.querySelector('button.primary-button') as HTMLButtonElement).click()
  await flush()
  const urlInput = root.querySelector<HTMLInputElement>('#webhook-url')
  expect(urlInput?.value).toBe(`${location.origin}/api/v1/webhooks/${token}`)
  expect(state.calls).toContain('POST /api/v1/tasks/' + 'c'.repeat(32) + '/webhook')
})

it('reports configured state and revokes with the password', async () => {
  const state = { configured: true, calls: [] as string[] }
  const root = await mount(state)
  expect(root.textContent).toContain('累计 2 次')
  const buttons = [...root.querySelectorAll<HTMLButtonElement>('button')]
  const revoke = buttons.find(button => button.textContent?.includes('删除'))!
  const pass = root.querySelector<HTMLInputElement>('#webhook-password')!
  pass.value = 'secret-pass'
  pass.dispatchEvent(new Event('input'))
  revoke.click()
  await flush()
  expect(state.calls).toContain('DELETE /api/v1/tasks/' + 'c'.repeat(32) + '/webhook')
  expect(root.textContent).toContain('当前未配置')
})

it('surfaces authentication failure text without clearing the page', async () => {
  vi.stubGlobal('fetch', (async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), 'http://localhost').pathname
    if (path === '/api/v1/settings/auth') return ok({ username: 'admin', credentials_version: 2, revision: 3, totp_enabled: false, notification_configured: false, notification_enabled: false })
    if ((init?.method ?? 'GET') === 'POST') return Response.json({ ok: false, error: { code: 'unauthenticated', message: 'gone' } }, { status: 401 })
    return ok({ configured: false, trigger_count: 0 })
  }) as typeof fetch)
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'test-instance'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  session.status = 'ready'
  api.csrf = session.session.csrf_token
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push('/tasks')
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(TaskWebhookCard, { taskId: 'c'.repeat(32) })
  app.use(pinia).use(router).mount(root)
  apps.push(app)
  await flush()
  const pass = root.querySelector<HTMLInputElement>('#webhook-password')!
  pass.value = 'x'.repeat(12)
  pass.dispatchEvent(new Event('input'))
  ;(root.querySelector('button.primary-button') as HTMLButtonElement).click()
  await flush()
  expect(root.textContent).toContain('登录状态已失效')
})
