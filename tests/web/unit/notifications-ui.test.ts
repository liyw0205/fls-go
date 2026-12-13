import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { installPageNotifications } from '../../../web/src/page-notifications'
import { useSessionStore } from '../../../web/src/session'
import { isChannel, isDelivery, type Channel, type NotifyDefinition } from '../../../web/src/notifications'
import { listReferences, saveReference } from '../../../web/src/references'
import { operationFixture, jobFixture } from '../fixtures/operation-fixture'
import { derivedNextStep, type OnboardingState } from '../../../web/src/onboarding'
import NotificationsView from '../../../web/src/views/NotificationsView.vue'
import type { BotState } from '../../../web/src/bots'

afterEach(() => { localStorage.clear(); sessionStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); api.invalidateSession(); api.onUnauthorized = null })

it.each(['telegram', 'qq', 'onebot-v11'] as const)('manages a %s notification target with explicit revisions and unknown-request recovery', async kind => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = `bot-target-${kind}`
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }; api.csrf = session.session.csrf_token
  const binding = { id: `binding_${'b'.repeat(32)}`, user_id: kind === 'qq' ? 'c2c:alice' : '7', chat_id: kind === 'qq' ? 'c2c:alice' : kind === 'onebot-v11' ? 'group:10' : '10', created_at: '2026-12-14T00:00:00Z' }
  const bots: BotState[] = (['telegram', 'qq', 'onebot-v11'] as const).map(k => ({ kind: k, available: true, configured: k === kind, enabled: k === kind, token_set: k === kind, revision: 4, allowed_users: k === kind ? [binding.user_id] : [], allowed_chats: k === kind ? [binding.chat_id] : [], bindings: k === kind ? [binding] : [], runtime_state: k === kind ? 'running' : 'disabled', code: '', api_base: k === 'telegram' ? 'https://api.telegram.org' : k === 'qq' ? 'https://api.bot.qq.com' : '', ...(k === 'qq' ? { app_id: k === kind ? '123456' : '', sandbox: false } : {}), ...(k === 'onebot-v11' ? { self_id: k === kind ? '600' : '', allowed_sources: ['127.0.0.1/32'] } : {}) }))
  const schema: NotifyDefinition[] = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot'].map(id => ({ id, name: id, fields: id === 'bot' ? ['BOT_KIND', 'BOT_BINDING_ID', 'BOT_REVISION'].map(key => ({ key, label: key, sensitive: false, kind: 'text', options: [], multiline: false, max_length: 40 })) : [] }))
  let channel: Channel | null = null, creates = 0, updates = 0
  const ok = (data: unknown, status = 200, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (options.method === 'POST' || options.method === 'PUT') {
      const input = JSON.parse(options.body as string), request = new Headers(options.headers).get('X-Request-ID')!
      expect(listReferences(instance, 'admin').find(r => r.request_id === request)).toBeDefined()
      expect(input.channel).toBe('bot'); expect(input.fields).toEqual({ BOT_KIND: { mode: 'replace', value: kind }, BOT_BINDING_ID: { mode: 'replace', value: binding.id }, BOT_REVISION: { mode: 'replace', value: options.method === 'POST' ? '4' : '5' } })
      if (options.method === 'POST') {
        creates++; channel = { id: `notify_${'a'.repeat(32)}`, name: input.name, channel: 'bot', enabled: true, log_mode: 'full', revision: 1, fields: { BOT_KIND: kind, BOT_BINDING_ID: binding.id, BOT_REVISION: '4' }, secret_set: {}, auth_bound: false, task_count: 0, default: false, created_at: '2026-12-14T00:00:00Z', updated_at: '2026-12-14T00:00:00Z' }
        expect(isChannel(channel)).toBe(true); expect(isChannel({ ...channel, fields: { ...channel.fields, BOT_REVISION: '04' } })).toBe(false); expect(isChannel({ ...channel, secret_set: { BOT_TOKEN: true } })).toBe(false)
        return ok(operationFixture({ request_id: request, kind: 'notifications.create', resource_type: 'notification', resource_id: channel.id, result: { channel } }), 201, request)
      }
      updates++; throw new TypeError('lost update response')
    }
    if (url === '/api/v1/bots') return ok(bots)
    if (url === '/api/v1/notifications/schema') return ok(schema)
    if (url === '/api/v1/notifications/defaults') return ok({ ids: [], revision: 1 })
    if (url.startsWith('/api/v1/notifications?')) return ok({ items: channel ? [channel] : [], total: channel ? 1 : 0, page: 1, page_size: 20 })
    if (url.startsWith('/api/v1/notification-deliveries?')) return ok({ items: [], total: 0, page: 1, page_size: 20 })
    return Response.json({ ok: false, error: { code: 'not_found', message: 'missing' } }, { status: 404 })
  }))
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', redirect: '/notifications' }, { path: '/notifications', component: NotificationsView }, { path: '/bots', component: { render: () => null } }, { path: '/operations', name: 'operations', component: { render: () => null } }] })
  const root = document.createElement('div'); document.body.append(root)
  let app = createApp(NotificationsView).use(pinia).use(router); app.mount(root)
  const button = (label: string) => [...root.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes(label))!
  const input = (selector: string, value: string, event = 'change') => { const el = root.querySelector<HTMLInputElement>(selector)!; el.value = value; el.dispatchEvent(new Event(event, { bubbles: true })) }
  try {
    await vi.waitFor(() => expect(button('新建 Bot 目标')?.disabled).toBe(false)); button('新建 Bot 目标').click()
    await vi.waitFor(() => expect(root.querySelector<HTMLSelectElement>('#notify-BOT_KIND')?.disabled).toBe(false))
    input('#notify-name', 'Bound Bot', 'input'); input('#notify-BOT_KIND', kind); await nextTick(); input('#notify-BOT_BINDING_ID', binding.id); await nextTick()
    expect(root.textContent).toContain('绑定修订 4'); root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(root.querySelector('[aria-label="编辑 Bound Bot"]')).not.toBeNull()); expect(creates).toBe(1)
    bots.find(b => b.kind === kind)!.revision = 5
    root.querySelector<HTMLButtonElement>('[aria-label="编辑 Bound Bot"]')!.click(); await vi.waitFor(() => expect(root.textContent).toContain('当前修订 5'))
    expect(root.textContent).toContain('绑定修订 4'); root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); await nextTick(); expect(updates).toBe(0)
    root.querySelector<HTMLButtonElement>('[aria-label="重读 Bot 绑定"]')!.click(); await nextTick(); await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('[aria-label="绑定当前配置修订"]')?.disabled).toBe(false)); expect(root.textContent).toContain('绑定修订 4')
    root.querySelector<HTMLButtonElement>('[aria-label="绑定当前配置修订"]')!.click(); await nextTick(); root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(root.textContent).toContain('原通知操作结果待核对')); expect(updates).toBe(1)
    app.unmount(); app = createApp(NotificationsView).use(pinia).use(router); app.mount(root)
    await vi.waitFor(() => expect(root.textContent).toContain('原通知操作结果待核对')); expect(button('新建 Bot 目标').disabled).toBe(true); expect(updates).toBe(1)
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toMatch(/BOT_KIND|BOT_BINDING_ID|BOT_REVISION|sdk-token|csrf_token/)
  } finally { app.unmount(); root.remove(); session.clear() }
})

it('configures and tests inside the guarded onboarding route, confirms only a successful test, and leaves Bot explicit', async () => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 'onboarding-ui'
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now()+3600000).toISOString() }; api.csrf = session.session.csrf_token
  let current: OnboardingState = { revision: 1, notification: { status: 'pending', configuration_available: true }, bots: { status: 'pending', configuration_available: false }, next_step: 'notification', complete: false }
  const schema: NotifyDefinition[] = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot'].map(id => ({ id, name: id, fields: id === 'webhook' ? [{ key: 'WEBHOOK_URL', label: 'Webhook 地址', sensitive: true, kind: 'secret', options: [], multiline: false, max_length: 4096 }] : [] }))
  const channel: Channel = { id: `notify_${'a'.repeat(32)}`, name: 'First channel', channel: 'webhook', enabled: true, log_mode: 'full', revision: 1, fields: {}, secret_set: { WEBHOOK_URL: true }, auth_bound: false, task_count: 0, default: false, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
  const snapshot = { id: channel.id, name: channel.name, channel: channel.channel, revision: 1 }
  const job = jobFixture({ kind: 'notifications.test', resource_type: 'notification_delivery', resource_id: channel.id })
  const systemJob = { ...job, id: `job_${'d'.repeat(32)}`, kind: 'notifications.event' }
  const system_event = { event_id: 'e'.repeat(32), type: 'page_open', page: 'onboarding' }
  let created = false, tested = false, writes = 0
  const ok = (data: unknown, status = 200, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) }, { status })
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (options.method === 'POST' || options.method === 'PUT') {
      writes++; const body = JSON.parse(options.body as string), request = new Headers(options.headers).get('X-Request-ID')!
      expect(listReferences(instance, 'admin').find(r => r.request_id === request)).toBeDefined()
      const receipt = (kind: string, type: string, resource: string, result: unknown) => operationFixture({ request_id: request, kind, resource_type: type, resource_id: resource, result })
      if (url === '/api/v1/notifications') {
        expect(body.fields.WEBHOOK_URL).toEqual({ mode: 'replace', value: 'http://127.0.0.1/hook?private=secret' }); created = true
        return ok(receipt('notifications.create', 'notification', channel.id, { channel }), 201, request)
      }
      if (url.endsWith('/test')) {
        tested = true; const operation = { ...receipt('notifications.test', 'notification_delivery', job.id, {}), state: 'accepted' as const }
        return ok({ operation, job: { ...job, status: 'queued', operation_id: operation.id } }, 202, request)
      }
      if (url === '/api/v1/onboarding') {
        expect(body.revision).toBe(current.revision)
        if (body.action === 'configure') {
          expect(body).toEqual({ step: 'notification', action: 'configure', revision: 1, configuration: { channel_id: channel.id, channel_revision: 1, delivery_id: job.id, delivery_version: job.version } })
          current = { ...current, notification: { status: 'configured', configuration_available: true, configuration: body.configuration }, revision: 2, next_step: 'bots' }
        } else {
          expect(body.step).toBe('bots'); current = { ...current, bots: { status: 'skipped', configuration_available: false }, revision: 3, next_step: '', complete: true }
        }
        expect(current.next_step).toBe(derivedNextStep(current))
        return ok(receipt(`onboarding.${body.action}`, 'onboarding', 'panel', { onboarding: current }), 200, request)
      }
      throw new Error(`unexpected write ${url}`)
    }
    if (url === '/api/v1/onboarding') return ok(current)
    if (url === '/api/v1/bots') {
      const base = { configured: false, enabled: false, token_set: false, allowed_users: [], allowed_chats: [], bindings: [], code: '' }
      return ok([{ ...base, kind: 'telegram', available: true, revision: 1, api_base: 'https://api.telegram.org', runtime_state: 'disabled' }, ...['qq', 'onebot-v11'].map(kind => ({ ...base, kind, available: false, revision: 0, api_base: '', runtime_state: 'unavailable' }))])
    }
    if (url === '/api/v1/notifications/schema') return ok(schema)
    if (url === '/api/v1/notifications/defaults') return ok({ ids: [], revision: 1 })
    if (url.startsWith('/api/v1/notifications?')) return ok({ items: created ? [channel] : [], total: created ? 1 : 0, page: 1, page_size: 20 })
    if (url.startsWith('/api/v1/notification-deliveries?')) return ok({ items: tested ? [{ job, snapshot, retry_of: '' }, { job: systemJob, snapshot, retry_of: '', system_event }] : [], total: tested ? 2 : 0, page: 1, page_size: 20 })
    if (url.endsWith(`/notification-deliveries/${systemJob.id}`)) return ok({ job: systemJob, snapshot, retry_of: '', system_event })
    if (url.endsWith(`/notification-deliveries/${job.id}`)) return ok({ job, snapshot, retry_of: '' })
    return Response.json({ ok: false, error: { code: 'not_found', message: 'missing' } }, { status: 404 })
  }))
  const router = createPanelRouter(pinia, createMemoryHistory()), root = document.createElement('div'); document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router); app.mount(root)
  const button = (label: string) => [...root.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes(label))!
  const input = (selector: string, value: string, event = 'input') => { const el = root.querySelector<HTMLInputElement>(selector)!; el.value = value; el.dispatchEvent(new Event(event, { bubbles: true })) }
  try {
    await router.push('/service'); await vi.waitFor(() => expect(button('新建渠道')?.disabled).toBe(false))
    expect(router.currentRoute.value.path).toBe('/onboarding'); expect(root.querySelectorAll('h1')).toHaveLength(1)
    button('新建渠道').click(); await nextTick(); input('#notify-name', channel.name); input('#notify-WEBHOOK_URL-mode', 'replace', 'change'); await nextTick(); input('#notify-WEBHOOK_URL', 'http://127.0.0.1/hook?private=secret')
    root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(root.querySelector<HTMLButtonElement>('[aria-label="测试 First channel"]')?.disabled).toBe(false))
    root.querySelector<HTMLButtonElement>('[aria-label="测试 First channel"]')!.click(); await vi.waitFor(() => expect(root.querySelector(`[aria-label="读取投递 ${systemJob.id}"]`)).not.toBeNull())
    root.querySelector<HTMLButtonElement>(`[aria-label="读取投递 ${systemJob.id}"]`)!.click(); await vi.waitFor(() => expect(root.querySelector('.delivery-detail')?.textContent).toContain('页面打开'))
    expect(button('确认通知配置并继续')).toBeUndefined()
    root.querySelector<HTMLButtonElement>(`[aria-label="读取投递 ${job.id}"]`)!.click(); await vi.waitFor(() => expect(button('确认通知配置并继续')?.disabled).toBe(false))
    button('确认通知配置并继续').click(); button('确认通知配置并继续').click()
    await vi.waitFor(() => expect(root.querySelector('h1')?.textContent).toBe('机器人接入'))
    expect(writes).toBe(3); expect(current.bots.status).toBe('pending'); expect(root.textContent).toContain('已配置')
    await router.push('/notifications'); expect(router.currentRoute.value.path).toBe('/onboarding')
    button('跳过并完成').click(); await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/notifications'))
    expect(current.complete).toBe(true); expect(writes).toBe(4)
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toMatch(/private=secret|csrf_token|channel_revision/)
  } finally { app.unmount(); root.remove(); session.clear() }
})

it('manages defaults, sends and binds explicit retries, never caches secrets, and preserves unknown writes after remount', async () => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 'n'.repeat(32)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }; api.csrf = session.session.csrf_token
  saveReference(instance, 'admin', { request_id: 'e'.repeat(32), idempotency_key: 'e'.repeat(32), target: 'notifications.page_open.notifications', status: 'unknown' })
  const schema: NotifyDefinition[] = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot'].map(id => ({ id, name: id, fields: id === 'webhook' ? ['WEBHOOK_URL', 'WEBHOOK_HEADERS'].map(key => ({ key, label: key, sensitive: true, kind: 'secret', options: [], multiline: key === 'WEBHOOK_HEADERS', max_length: 4096 })) : [] }))
  const channel: Channel = { id: `notify_${'a'.repeat(32)}`, name: 'Webhook', channel: 'webhook', enabled: true, log_mode: 'full', revision: 1, fields: {}, secret_set: { WEBHOOK_URL: true, WEBHOOK_HEADERS: false }, auth_bound: false, task_count: 0, default: false, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
  expect(isChannel({ ...channel, fields: { WEBHOOK_URL: 'secret' } })).toBe(false)
  const snapshot = { id: channel.id, name: channel.name, channel: channel.channel, revision: 1 }
  const job = jobFixture({ kind: 'notifications.test', status: 'unknown', resource_type: 'notification_delivery', resource_id: channel.id, code: 'delivery_unknown' })
  const event = { run_id: `run_${'c'.repeat(32)}`, status: 'success', retry_attempt: 1 }
  const eventJob = jobFixture({ ...job, id: `job_${'b'.repeat(32)}`, kind: 'notifications.event', version: 'b'.repeat(64) })
  const system_event = { event_id: 'f'.repeat(32), type: 'page_open', page: 'tasks' }
  const systemJob = jobFixture({ ...eventJob, id: `job_${'f'.repeat(32)}` })
  expect(isDelivery({ job: systemJob, snapshot, retry_of: '', system_event })).toBe(true)
  expect(isDelivery({ job: systemJob, snapshot, retry_of: '', system_event, event })).toBe(false)
  expect(isDelivery({ job: systemJob, snapshot, retry_of: '', system_event: { ...system_event, page: 'login' } })).toBe(false)
  expect(isDelivery({ job: { ...systemJob, result: { snapshot, retry_of: '', system_event: { ...system_event, page: 'scripts' } } }, snapshot, retry_of: '', system_event })).toBe(false)
  expect(isDelivery({ job: { ...systemJob, result: { snapshot, retry_of: '', system_event, cipher: 'private' } }, snapshot, retry_of: '', system_event })).toBe(false)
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
    if (url.startsWith('/api/v1/notification-deliveries?')) return ok({ items: submitted ? [{ job, snapshot, retry_of: '' }, { job: eventJob, snapshot, retry_of: '', event }, { job: systemJob, snapshot, retry_of: '', system_event }] : [], page: 1, page_size: 20, total: submitted ? 3 : 0, pending_count: 3 })
    if (url.includes(`/api/v1/notification-deliveries/${systemJob.id}`)) return ok({ job: systemJob, snapshot, retry_of: '', system_event })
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
    expect(button('新建渠道').disabled).toBe(false)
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
    root.querySelector<HTMLButtonElement>(`[aria-label="读取投递 ${systemJob.id}"]`)!.click(); await vi.waitFor(() => expect(root.querySelector('.delivery-detail')?.textContent).toContain('页面打开 · 任务'))
    expect(root.querySelector('.delivery-detail a[href^="/runs/"]')).toBeNull()
    root.querySelector<HTMLButtonElement>('[aria-label="编辑 Webhook"]')!.click(); await nextTick(); input('#notify-name', 'Changed')
    root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); await vi.waitFor(() => expect(root.textContent).toContain('原通知操作结果待核对'))
    expect(bodies.at(-1)).toMatchObject({ fields: { WEBHOOK_URL: { mode: 'keep' } }, revision: 1 })
    await router.push('/service'); await router.push('/notifications'); await vi.waitFor(() => expect(button('新建渠道').disabled).toBe(true))
    button('新建渠道').click(); expect(writes).toBe(6)
  } finally { app.unmount(); root.remove(); session.clear() }
})

it('records only authenticated route path changes, preserves unknown originals, and stops stale-session requests', async () => {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 'p'.repeat(32)
  session.initialized = true; session.instanceId = instance
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  const ready = () => { session.status = 'ready'; session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }; api.csrf = session.session.csrf_token }
  let lost = false, hold = false, heldSignal: AbortSignal | undefined
  const pages: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/onboarding') return Response.json({ ok: true, data: { revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true } })
    if (url !== '/api/v1/notifications/page-open') throw new Error(`unexpected ${url}`)
    const { page } = JSON.parse(options.body as string), id = (options.headers as Headers).get('X-Request-ID')!
    expect(Object.keys(JSON.parse(options.body as string))).toEqual(['page'])
    expect(listReferences(instance, 'admin').find(ref => ref.request_id === id)?.status).toBe('pending')
    pages.push(page)
    if (lost) throw new Error('lost response')
    if (hold) { heldSignal = options.signal as AbortSignal; return new Promise<Response>(() => {}) }
    return Response.json({ ok: true, data: operationFixture({ request_id: id, kind: 'notifications.page_open', resource_type: 'notification_event', resource_id: id, result: { system_event: { event_id: id, type: 'page_open', page }, channel_count: 2 } }) })
  }))
  const router = createPanelRouter(pinia, createMemoryHistory()), stop = installPageNotifications(router, pinia)
  try {
    await router.push('/login'); expect(pages).toEqual([])
    ready(); await router.push('/tasks'); await vi.waitFor(() => expect(listReferences(instance, 'admin').at(-1)?.status).toBe('succeeded'))
    await router.push('/tasks?q=alpha'); await router.replace('/tasks?q=beta'); expect(pages).toEqual(['tasks'])
    lost = true; await router.push('/scripts'); await vi.waitFor(() => expect(listReferences(instance, 'admin').at(-1)?.status).toBe('unknown'))
    lost = false; await router.push('/tasks'); await vi.waitFor(() => expect(pages).toHaveLength(3))
    await router.push('/scripts'); expect(pages).toEqual(['tasks', 'scripts', 'tasks'])
    hold = true; await router.push('/notifications'); await vi.waitFor(() => expect(heldSignal).toBeDefined())
    session.session = { ...session.session!, csrf_token: '2'.repeat(64) }; await nextTick(); expect(heldSignal!.aborted).toBe(true)
    const old = listReferences(instance, 'admin').find(ref => ref.target === 'notifications.page_open.notifications')!
    expect(['pending', 'unknown']).toContain(old.status)
    hold = false
    const writing = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('storage denied') })
    await router.push('/proxies'); expect(pages).toHaveLength(4); writing.mockRestore()
    session.clear(); await router.push('/service'); expect(pages).toHaveLength(4)
    expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain('csrf_token')
  } finally { stop(); session.clear() }
})
