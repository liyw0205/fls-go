import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { validateChannel, type Channel, type NotifyDefinition } from '../../../web/src/notifications'

afterEach(() => { localStorage.clear(); sessionStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); api.invalidateSession(); api.onUnauthorized = null })

const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const instance = 'v'.repeat(32)
const channel: Channel = { id: `notify_${'a'.repeat(32)}`, name: 'Hook', channel: 'webhook', enabled: true, log_mode: 'full', revision: 1, fields: {}, secret_set: { WEBHOOK_URL: true }, proxy_id: '', auth_bound: false, task_count: 0, default: false, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
const schema: NotifyDefinition[] = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot'].map(id => ({ id, name: id, fields: id === 'webhook' ? [{ key: 'WEBHOOK_URL', label: 'Webhook 地址', sensitive: true, kind: 'secret', options: [], multiline: false, max_length: 4096 }] : [] }))

async function mount() {
  const pinia = createPinia(), session = useSessionStore(pinia)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }; api.csrf = session.session.csrf_token
  const router = createPanelRouter(pinia, createMemoryHistory()), root = document.createElement('div'); document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  app.mount(root)
  await router.push('/notifications')
  await nextTick()
  return { root, router, close: () => { app.unmount(); root.remove(); session.clear() } }
}

it('validates a saved channel without sending and shows field-level issues', async () => {
  let validated = 0
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url.pathname === '/api/v1/notifications/schema') return ok(schema)
    if (url.pathname === '/api/v1/notifications/defaults') return ok({ ids: [], revision: 1 })
    if (url.pathname === '/api/v1/notifications') return ok({ items: [channel], total: 1, page: 1, page_size: 20 })
    if (url.pathname === '/api/v1/notification-deliveries') return ok({ items: [], total: 0, page: 1, page_size: 100 })
    if (url.pathname === `/api/v1/notifications/${channel.id}/validate`) {
      validated++
      return ok({ id: channel.id, channel: 'webhook', valid: false, issues: [{ field: 'WEBHOOK_URL', message: '请求地址必须是有效的 http(s) URL' }] })
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const view = await mount()
  try {
    await new Promise(resolve => setTimeout(resolve, 300))
    view.root.querySelector<HTMLButtonElement>('[aria-label="校验 Hook"]')!.click()
    await vi.waitFor(() => expect(view.root.querySelector('.validation-result')?.textContent).toContain('WEBHOOK_URL'))
    expect(view.root.querySelector('.validation-result')?.textContent).toContain('未发送任何消息')
    expect(validated).toBe(1)
    // Validation is a read-only request; no test-send operation was started.
    expect(view.root.textContent).not.toContain('测试通知发送成功')
  } finally { view.close() }
})

it('accepts a lenient validation payload but rejects a mismatched channel id', async () => {
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    if (input.endsWith('/validate')) return ok({ id: channel.id, channel: 'webhook', valid: true, issues: [], future_field: true })
    throw new Error('unexpected')
  }))
  const result = await validateChannel(channel.id)
  expect(result.valid).toBe(true)
  vi.stubGlobal('fetch', vi.fn(async () => ok({ id: 'notify_' + 'b'.repeat(32), channel: 'webhook', valid: true, issues: [] })))
  await expect(validateChannel(channel.id)).rejects.toThrow()
})
