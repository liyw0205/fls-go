import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { afterEach, expect, it, vi } from 'vitest'
import { setLocale } from '../../../web/src/i18n'
import { api } from '../../../web/src/api'
import { jobFixture, operationFixture } from '../fixtures/operation-fixture'
import { useSessionStore } from '../../../web/src/session'
import { saveCachedBinding, invalidateProxyCache } from '../../../web/src/service-proxy-cache'
import { systemEventLabel } from '../../../web/src/notifications'
import NotificationsView from '../../../web/src/views/NotificationsView.vue'
import APITokenCard from '../../../web/src/components/APITokenCard.vue'
import ProxyScopeSelect from '../../../web/src/components/ProxyScopeSelect.vue'

const ok = (data: unknown) => Response.json({ ok: true, data })
const date = '2026-12-02T16:25:00Z'

afterEach(() => {
  setLocale('zh-CN')
  api.invalidateSession()
  localStorage.clear()
  invalidateProxyCache()
  vi.unstubAllGlobals()
})

it('confirms cancellation once, uses the displayed job version and shows the actual outcome', async () => {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'notify-cancel'
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  api.csrf = session.session.csrf_token
  const snapshot = { id: 'channel1', name: 'Webhook', channel: 'webhook', revision: 2 }
  const job = jobFixture({ kind: 'notifications.test', status: 'running', resource_type: 'notification_delivery', resource_id: snapshot.id })
  const version = job.version
  const delivery = { job, snapshot, retry_of: '' }
  const schema = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot'].map(id => ({ id, name: id, fields: [] }))
  const writes: unknown[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init: RequestInit) => {
    switch (new URL(input, 'http://panel.test').pathname) {
      case '/api/v1/notifications/schema': return ok(schema)
      case '/api/v1/notifications/defaults': return ok({ ids: [], revision: 1 })
      case '/api/v1/notifications': return ok({ items: [], page: 1, page_size: 20, total: 0 })
      case '/api/v1/notification-deliveries': return ok({ items: [delivery], page: 1, page_size: 100, total: 1 })
      case `/api/v1/notification-deliveries/${job.id}`: return ok(delivery)
      case `/api/v1/jobs/${job.id}/cancel`: {
        writes.push(JSON.parse(String(init.body)))
        job.cancel_requested = true
        job.version = 'b'.repeat(64)
        const request_id = new Headers(init.headers).get('X-Request-ID')!
        const data = operationFixture({ kind: 'jobs.cancel', resource_type: 'job', resource_id: job.id, request_id, result: { job_id: job.id, cancel_requested: true } })
        return Response.json({ ok: true, data, request_id }, { status: 202 })
      }
      default: throw new Error(input)
    }
  }))
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(NotificationsView, { show: 'deliveries' }).use(pinia)
  app.component('RouterLink', { template: '<a><slot /></a>' })
  app.mount(root)
  const button = (name: string) => [...document.querySelectorAll('button')].find(b => b.textContent?.trim() === name)
  try {
    await vi.waitFor(() => expect(root.querySelector('.delivery-card button')).toBeTruthy())
    root.querySelector<HTMLButtonElement>('.delivery-card button')!.click()
    await vi.waitFor(() => expect(button('取消发送')).toBeTruthy())
    button('取消发送')!.click()
    await nextTick()
    expect(writes).toHaveLength(0)
    const confirm = button('确认取消')!
    confirm.click()
    confirm.click()
    await vi.waitFor(() => expect(root.querySelector('.delivery-detail')?.textContent).toContain('已请求取消'))
    expect(writes).toEqual([{ expected_version: version }])
    expect(button('取消发送')).toBeUndefined()
    job.status = 'unknown'
    job.code = 'delivery_unknown'
    root.querySelector<HTMLButtonElement>('[aria-label="刷新记录"]')!.click()
    await vi.waitFor(() => expect(root.querySelector('.delivery-detail')?.textContent).toContain('无法确认发送结果'))
    expect(root.querySelector('.delivery-detail')?.textContent).not.toContain('已取消')
  } finally { app.unmount(); root.remove(); session.clear() }
})

it('updates notification actions, offline validation and system events without translating channel names', async () => {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'notify-i18n'
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  const channel = { id: 'channel1', name: '新建渠道', channel: 'feishu', enabled: true, log_mode: 'full', revision: 1, fields: {}, secret_set: {}, proxy_id: '', auth_bound: false, task_count: 0, default: false, created_at: date, updated_at: date }
  const schema = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot'].map(id => ({ id, name: id, fields: [] }))
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    switch (new URL(input, 'http://panel.test').pathname) {
      case '/api/v1/notifications/schema': return ok(schema)
      case '/api/v1/notifications/defaults': return ok({ ids: [], revision: 1 })
      case '/api/v1/notifications': return ok({ items: [channel], page: 1, page_size: 20, total: 1 })
      case '/api/v1/notification-deliveries': return ok({ items: [], page: 1, page_size: 100, total: 0 })
      case '/api/v1/notifications/channel1/validate': return ok({ id: channel.id, channel: channel.channel, valid: false, issues: [{ field: 'FSKEY', message: '必填项不能为空' }] })
      default: throw new Error(input)
    }
  }))
  const root = document.createElement('div')
  const app = createApp(NotificationsView).use(pinia)
  app.component('RouterLink', { template: '<a><slot /></a>' })
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.querySelector('[aria-label="校验 新建渠道"]')).toBeTruthy())
    root.querySelector<HTMLButtonElement>('[aria-label="校验 新建渠道"]')!.click()
    await vi.waitFor(() => expect(root.textContent).toContain('必填项不能为空'))
    setLocale('en-US')
    await nextTick()
    expect(root.querySelector('[aria-label="Validate 新建渠道"]')).toBeTruthy()
    expect(root.textContent).toContain('Feishu')
    expect(root.textContent).toContain('This field is required')
    expect(root.textContent).toContain('No channel deliveries yet')
    expect(systemEventLabel({ event_id: '1', type: 'page_open', page: 'notifications' })).toBe('Page opened · Notifications')
    expect(systemEventLabel({ event_id: '2', type: 'webdav_backup_failed' })).toContain('WebDAV')
    setLocale('zh-CN')
    await nextTick()
    expect(root.textContent).toContain('必填项不能为空')
  } finally { app.unmount(); session.clear() }
})

it('updates token dates, permissions and confirmation copy while keeping user text intact', async () => {
  const name = '关闭'
  vi.stubGlobal('fetch', vi.fn(async () => ok({ items: [{ id: 'tok_' + '1'.repeat(32), name, scope: 'read', created_at: date, use_count: 1, last_used_at: date }], max: 64 })))
  const root = document.createElement('div')
  const app = createApp(APITokenCard, { revision: 1 })
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.textContent).toContain(new Date(date).toLocaleString('zh-CN')))
    root.querySelector<HTMLButtonElement>('[aria-label="删除令牌 关闭"]')!.click()
    setLocale('en-US')
    await nextTick()
    expect(root.textContent).toContain(new Date(date).toLocaleString('en-US'))
    expect(root.textContent).toContain('Read only')
    expect(root.querySelector('[aria-label="Delete token 关闭"]')).toBeTruthy()
    expect(root.textContent).toContain('Deleting “关闭”')
  } finally { app.unmount() }
})

it('saves a WebDAV proxy, preserves it across unrelated edits and clears it on direct connection', async () => {
  const proxy = { id: 'proxy_' + '1'.repeat(32), name: '通知', type: 'http', host: 'example.org', port: 8080, username: '', password_set: false, url: '', enabled: true, revision: 1, task_count: 0, created_at: date, updated_at: date }
  let bindings: Record<string, string> = { panel_update: 'builtin:ghfast' }
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    if (input.startsWith('/api/v1/proxies')) return ok({ items: [proxy], page: 1, page_size: 20, total: 1 })
    if (input !== '/api/v1/service-proxies') throw new Error(input)
    if (init?.method === 'PUT') bindings = JSON.parse(String(init.body)).bindings
    return ok({ bindings })
  }))
  setLocale('en-US')
  const root = document.createElement('div')
  const app = createApp(ProxyScopeSelect, { scope: 'backup' }).use(createPinia())
  app.mount(root)
  try {
    root.querySelector<HTMLButtonElement>('[aria-haspopup="dialog"]')!.click()
    await vi.waitFor(() => expect(document.querySelector('[aria-label="Test connection latency for 通知"]')).toBeTruthy())
    document.querySelector<HTMLInputElement>('.proxy-option-label input')!.click()
    await vi.waitFor(() => expect(bindings.backup).toBe(proxy.id))
    expect(root.textContent).toContain('通知')
    await saveCachedBinding('bots', proxy.id)
    expect(bindings).toMatchObject({ backup: proxy.id, bots: proxy.id, panel_update: 'builtin:ghfast' })
    root.querySelector<HTMLButtonElement>('[aria-haspopup="dialog"]')!.click()
    await nextTick()
    document.querySelector<HTMLInputElement>('.direct-option input')!.click()
    await vi.waitFor(() => expect(bindings.backup).toBeUndefined())
    expect(bindings.bots).toBe(proxy.id)
    expect(root.querySelector('[role="status"]')?.textContent).toContain('direct connection')
    setLocale('zh-CN')
    await nextTick()
    expect(root.textContent).toContain('已切换为直连')
  } finally { app.unmount() }
})
