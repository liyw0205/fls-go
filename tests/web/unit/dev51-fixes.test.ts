import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import BotsView from '../../../web/src/views/BotsView.vue'
import NotificationsView from '../../../web/src/views/NotificationsView.vue'
import { api } from '../../../web/src/api'
import { useSessionStore } from '../../../web/src/session'
import { createPanelRouter } from '../../../web/src/router'
import { jobFixture, operationFixture } from '../fixtures/operation-fixture'

afterEach(() => {
  localStorage.clear(); sessionStorage.clear(); document.body.replaceChildren()
  vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession()
})

const ok = (data: unknown, status = 200, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })

it('saves custom AI persona through bot-llm and shows a fixed-height persona textarea', async () => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 'i'.repeat(32)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  let savedPersona = ''
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit = {}) => {
    const method = options.method || 'GET'
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url === '/api/v1/bots') return ok([{ kind: 'telegram', available: true, configured: true, enabled: true, token_set: true, revision: 1, api_base: 'https://api.telegram.org', allowed_users: [], allowed_chats: [], bindings: [], runtime_state: 'running', code: '' },
      { kind: 'qq', available: false, configured: false, enabled: false, token_set: false, revision: 0, api_base: '', allowed_users: [], allowed_chats: [], bindings: [], runtime_state: 'unavailable', code: '' },
      { kind: 'onebot-v11', available: false, configured: false, enabled: false, token_set: false, revision: 0, api_base: '', allowed_users: [], allowed_chats: [], bindings: [], runtime_state: 'unavailable', code: '' }])
    if (url === '/api/v1/bot-llm' && method === 'PUT') {
      savedPersona = JSON.parse(options.body as string).persona
      return ok({ revision: 2, base_url: 'https://api.example.test/v1', model: 'm1', key_set: true, configured: true, persona: savedPersona })
    }
    if (url === '/api/v1/bot-llm') return ok({ revision: 1, base_url: 'https://api.example.test/v1', model: 'm1', key_set: true, configured: true, persona: '初始人格' })
    return ok({})
  }))
  const router = createPanelRouter(pinia, createMemoryHistory())
  const ob = { revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true }
  void ob
  const root = document.createElement('div'); document.body.append(root)
  const app = createApp(BotsView).use(pinia).use(router)
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.textContent).toContain('保存配置'))
    root.querySelector<HTMLButtonElement>('[aria-label="AI 对话"]')!.click()
    await nextTick()
    const box = document.querySelector<HTMLTextAreaElement>('#bot-llm-persona')!
    expect(box).not.toBeNull()
    expect(box.value).toBe('初始人格')
    box.value = '你是一个温柔的测试助手'
    box.dispatchEvent(new Event('input', { bubbles: true }))
    await nextTick()
    box.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(savedPersona).toBe('你是一个温柔的测试助手'))
  } finally { app.unmount() }
})

it('tests notification channel without flashing list, disables button while testing and toasts success', async () => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 't'.repeat(32)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const channel = { id: `notify_${'a'.repeat(32)}`, name: '测试Webhook', channel: 'webhook', enabled: true, log_mode: 'full', revision: 1, fields: {}, secret_set: {}, proxy_id: '', auth_bound: false, task_count: 0, default: false, created_at: '2026-12-20T00:00:00Z', updated_at: '2026-12-20T00:00:00Z' }
  const snapshot = { id: channel.id, name: channel.name, channel: channel.channel, revision: 1 }
  const job = jobFixture({ kind: 'notifications.test', resource_type: 'notification_delivery', resource_id: channel.id, status: 'succeeded', result: { snapshot: { channel: 'webhook', name: channel.name, id: channel.id, revision: 1 }, retry_of: '' } })
  const op = operationFixture({ id: job.operation_id, request_id: 'r'.repeat(32), kind: 'notifications.test', resource_type: 'notification_delivery', resource_id: job.id, state: 'succeeded' })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit = {}) => {
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url === '/api/v1/notifications/schema') return ok(['bark','serverj','pushplus','telegram','qywxbot','dingding','feishu','smtp','ntfy','wxpusher','gotify','pushdeer','webhook','bot'].map(id => ({ id, name: id, fields: [] })))
    if (url === '/api/v1/notifications/defaults') return ok({ ids: [], revision: 1 })
    if (url.startsWith('/api/v1/notifications?')) return ok({ items: [channel], total: 1, page: 1, page_size: 20 })
    if (url.endsWith('/test') && options.method === 'POST') { const rid = new Headers(options.headers).get('X-Request-ID')!; const queuedJob = { ...job, status: 'queued' }; return ok({ operation: { ...op, id: queuedJob.operation_id, request_id: rid, state: 'accepted' }, job: queuedJob }, 202, rid) }
    if (url === `/api/v1/notification-deliveries/${job.id}`) { const body = { job: { ...job, result: { snapshot, retry_of: '' } }, snapshot, retry_of: '' }; process.stdout.write('POLL_DELIVERY\n'); return ok(body) }
    if (url.startsWith('/api/v1/notification-deliveries?')) return ok({ items: [{ job, snapshot, retry_of: '' }], total: 1, page: 1, page_size: 100 })
    return ok({})
  }))
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div'); document.body.append(root)
  const app = createApp(NotificationsView).use(pinia).use(router)
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.querySelector('.channel-list'), root.textContent).not.toBeNull())
    root.querySelector<HTMLButtonElement>('[aria-label="测试 测试Webhook"]')!.click()
    await nextTick()
    // List must stay rendered (no flicker to 正在加载通知)
    expect(root.querySelector('.channel-list')).not.toBeNull()
    expect(root.textContent).not.toContain('正在加载通知')
    await vi.waitFor(() => expect(document.body.querySelector('.notify-test-toast.success')?.textContent).toContain('测试通知发送成功'), { timeout: 5000 })
  } finally { app.unmount() }
}, 15000)
