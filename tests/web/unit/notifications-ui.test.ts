import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { isChannel, isDelivery, type Channel, type NotifyDefinition } from '../../../web/src/notifications'
import { listReferences } from '../../../web/src/references'
import { operationFixture, jobFixture } from '../fixtures/operation-fixture'

afterEach(() => { localStorage.clear(); sessionStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); api.invalidateSession(); api.onUnauthorized = null })

it('manages defaults, sends and binds explicit retries, never caches secrets, and preserves unknown writes after remount', async () => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 'n'.repeat(32)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }; api.csrf = session.session.csrf_token
  const schema: NotifyDefinition[] = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook'].map(id => ({ id, name: id, fields: id === 'webhook' ? ['WEBHOOK_URL', 'WEBHOOK_HEADERS'].map(key => ({ key, label: key, sensitive: true, kind: 'secret', options: [], multiline: key === 'WEBHOOK_HEADERS', max_length: 4096 })) : [] }))
  const channel: Channel = { id: `notify_${'a'.repeat(32)}`, name: 'Webhook', channel: 'webhook', enabled: true, log_mode: 'full', revision: 1, fields: {}, secret_set: { WEBHOOK_URL: true, WEBHOOK_HEADERS: false }, auth_bound: false, task_count: 0, default: false, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
  expect(isChannel({ ...channel, fields: { WEBHOOK_URL: 'secret' } })).toBe(false)
  const snapshot = { id: channel.id, name: channel.name, channel: channel.channel, revision: 1 }
  const job = jobFixture({ kind: 'notifications.test', status: 'unknown', resource_type: 'notification_delivery', resource_id: channel.id, code: 'delivery_unknown' })
  const event = { run_id: `run_${'c'.repeat(32)}`, status: 'success', retry_attempt: 1 }
  const eventJob = jobFixture({ ...job, id: `job_${'b'.repeat(32)}`, kind: 'notifications.event', version: 'b'.repeat(64) })
  expect(isDelivery({ job: eventJob, snapshot, retry_of: '', event })).toBe(true)
  expect(isDelivery({ job: { ...eventJob, result: { snapshot, retry_of: '', event, cipher: 'secret' } }, snapshot, retry_of: '', event })).toBe(false)
  expect(isDelivery({ job: eventJob, snapshot, retry_of: '', event: { ...event, run_id: 'bad' } })).toBe(false)
  let created = false, submitted = false, defaults: string[] = [], writes = 0
  const bodies: Record<string, unknown>[] = []
  const ok = (data: unknown, status = 200, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url === '/api/v1/notifications/schema') return ok(schema)
    if (options.method === 'POST' || options.method === 'PUT') {
      writes++; const body = JSON.parse(options.body as string); bodies.push(body)
      const request = (options.headers as Headers).get('X-Request-ID')!
      expect(listReferences(instance, 'admin').find(r => r.request_id === request)).toBeDefined()
      const receipt = (kind: string, type: string, resource: string, result: unknown, state: 'accepted' | 'succeeded' = 'succeeded') => operationFixture({ id: `op_${writes.toString(16).padStart(32, '0')}`, request_id: request, kind, resource_type: type, resource_id: resource, result, state })
      if (url === '/api/v1/notifications') {
        expect(body.fields.WEBHOOK_URL).toEqual({ mode: 'replace', value: 'http://127.0.0.1/hook?secret=private' }); created = true
        return ok(receipt('notifications.create', 'notification', channel.id, { channel }), 201)
      }
      if (url === '/api/v1/notifications/defaults') { defaults = body.ids; expect(body.revision).toBe(1); expect(body.revisions).toEqual({ [channel.id]: 1 }); return ok(receipt('notifications.defaults', 'notification_policy', 'default', { ids: defaults, revision: 2 })) }
      if (url.endsWith('/test') || url.endsWith('/retry')) {
        const currentJob = url.includes(eventJob.id) ? eventJob : job
        if (url.endsWith('/retry')) expect(body).toEqual({ expected_version: currentJob.version, channel_revision: 2 })
        else expect(body).toEqual({ revision: 1 })
        submitted = true
        const operation = receipt(currentJob.kind, 'notification_delivery', currentJob.id, { job_id: currentJob.id }, 'accepted')
        return ok({ operation, job: { ...currentJob, status: 'queued', code: '', operation_id: operation.id, result: {} } }, 202, request)
      }
      throw new Error('lost channel update response')
    }
    if (url === '/api/v1/notifications/defaults') return ok({ ids: defaults, revision: defaults.length ? 2 : 1 })
    if (url === `/api/v1/notifications/${channel.id}`) return ok({ ...channel, revision: 2 })
    if (url.startsWith('/api/v1/notifications?')) return ok({ items: created ? [{ ...channel, default: Boolean(defaults.length) }] : [], page: 1, page_size: 20, total: created ? 1 : 0 })
    if (url.startsWith('/api/v1/notification-deliveries?')) return ok({ items: submitted ? [{ job, snapshot, retry_of: '' }, { job: eventJob, snapshot, retry_of: '', event }] : [], page: 1, page_size: 20, total: submitted ? 2 : 0, pending_count: 3 })
    if (url.includes(`/api/v1/notification-deliveries/${eventJob.id}`)) return ok({ job: eventJob, snapshot, retry_of: '', event })
    if (url.startsWith('/api/v1/notification-deliveries/')) return ok({ job, snapshot, retry_of: '' })
    return Response.json({ ok: false, error: { code: 'not_found' } }, { status: 404 })
  }))
  const router = createPanelRouter(pinia, createMemoryHistory()), root = document.createElement('div'); document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router); app.mount(root)
  const button = (text: string, container: ParentNode = root) => [...container.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes(text))!
  const input = (selector: string, value: string, event = 'input') => { const el = root.querySelector<HTMLInputElement>(selector)!; el.value = value; el.dispatchEvent(new Event(event, { bubbles: true })) }
  try {
    await router.push('/notifications'); await vi.waitFor(() => expect(root.textContent).toContain('暂无符合条件的渠道'))
    button('新建渠道').click(); await nextTick(); input('#notify-name', 'Webhook'); input('#notify-WEBHOOK_URL-mode', 'replace', 'change'); await nextTick(); input('#notify-WEBHOOK_URL', 'http://127.0.0.1/hook?secret=private')
    root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(root.querySelector('[aria-label="测试 Webhook"]')).not.toBeNull())
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('secret=private')
    const checkbox = root.querySelector<HTMLInputElement>('.channel-list .checkbox-field input')!; checkbox.checked = true; checkbox.dispatchEvent(new Event('change', { bubbles: true }))
    await vi.waitFor(() => expect(defaults).toEqual([channel.id])); await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('[aria-label="测试 Webhook"]')!.disabled).toBe(false))
    root.querySelector<HTMLButtonElement>('[aria-label="测试 Webhook"]')!.click(); await vi.waitFor(() => expect(root.textContent).toContain('结果未知'))
    root.querySelector<HTMLButtonElement>(`[aria-label="读取投递 ${job.id}"]`)!.click(); await vi.waitFor(() => expect(button('显式重试')).toBeDefined())
    button('显式重试').click(); await vi.waitFor(() => expect(document.body.textContent).toContain('再次发送可能重复送达'))
    button('确认新建投递', document.body).click(); await vi.waitFor(() => expect(writes).toBe(4)); await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('[aria-label="编辑 Webhook"]')!.disabled).toBe(false))
    expect(root.textContent).toContain('3 项通知待认领')
    root.querySelector<HTMLButtonElement>(`[aria-label="读取投递 ${eventJob.id}"]`)!.click(); await vi.waitFor(() => expect(root.querySelector(`a[href="/runs/${event.run_id}"]`)).not.toBeNull())
    button('显式重试').click(); await vi.waitFor(() => expect(document.body.textContent).toContain('再次发送可能重复送达'))
    button('确认新建投递', document.body).click(); await vi.waitFor(() => expect(writes).toBe(5)); await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('[aria-label="编辑 Webhook"]')!.disabled).toBe(false))
    root.querySelector<HTMLButtonElement>('[aria-label="编辑 Webhook"]')!.click(); await nextTick(); input('#notify-name', 'Changed')
    root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); await vi.waitFor(() => expect(root.textContent).toContain('原通知操作结果待核对'))
    expect(bodies.at(-1)).toMatchObject({ fields: { WEBHOOK_URL: { mode: 'keep' } }, revision: 1 })
    await router.push('/service'); await router.push('/notifications'); await vi.waitFor(() => expect(button('新建渠道').disabled).toBe(true))
    button('新建渠道').click(); expect(writes).toBe(6)
  } finally { app.unmount(); root.remove(); session.clear() }
})
