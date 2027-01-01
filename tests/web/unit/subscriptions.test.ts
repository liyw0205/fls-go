import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { safeReturnPath } from '../../../web/src/router'
import {
  createSubscription, deleteSubscription, emptySubscriptionInput, listSubscriptions, listSubscriptionTasks, syncSubscription, updateSubscription,
  type Subscription,
} from '../../../web/src/subscriptions'
import { jobFixture, operationFixture, timestamp } from '../fixtures/operation-fixture'

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession() })
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const reference = { request_id: '1'.repeat(32), idempotency_key: '2'.repeat(32) }
const subscription: Subscription = {
  ...emptySubscriptionInput(), name: 'sub', repository_url: 'https://example.com/r.git', target_dir: 'demo', id: `sub_${'a'.repeat(32)}`, revision: 1,
  last_synced_at: null, last_status: '', last_message: '', next_run_at: null, task_count: 0,
  created_at: timestamp, updated_at: timestamp,
}

it('keeps only the subscriptions return path with a valid page query', () => {
  expect(safeReturnPath('/subscriptions')).toBe('/subscriptions')
  expect(safeReturnPath('/subscriptions?page=2')).toBe('/subscriptions?page=2')
  expect(safeReturnPath('/subscriptions?page=0')).toBe('/subscriptions')
  expect(safeReturnPath('/subscriptions?secret=1')).toBe('/subscriptions')
})

it('validates subscription pages and rejects malformed rows', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ items: [subscription], page: 1, page_size: 20, total: 1 }))
    .mockResolvedValueOnce(ok({ items: [{ ...subscription, id: 'bad' }], page: 1, page_size: 20, total: 1 })))
  await expect(listSubscriptions(1, 20)).resolves.toMatchObject({ total: 1 })
  await expect(listSubscriptions(1, 20)).rejects.toMatchObject({ kind: 'read_error' })
})

it('sends flat input on create and revision on update', async () => {
  let createBody = ''
  let updateBody = ''
  vi.stubGlobal('fetch', vi.fn(async (_url: string, options: RequestInit) => {
    const headers = options.headers as Headers
    if (options.method === 'POST') {
      createBody = options.body as string
      expect(headers.get('X-Request-ID')).toBe(reference.request_id)
      expect(headers.get('Idempotency-Key')).toBe(reference.idempotency_key)
      return ok(operationFixture({ request_id: reference.request_id, kind: 'subscriptions.create', resource_type: 'subscription', resource_id: subscription.id, result: { subscription } }), 201)
    }
    updateBody = options.body as string
    return ok(operationFixture({ request_id: reference.request_id, kind: 'subscriptions.update', resource_type: 'subscription', resource_id: subscription.id, result: { subscription: { ...subscription, revision: 2, name: 'new' } } }))
  }))
  const input = { ...emptySubscriptionInput(), name: 'sub', repository_url: 'https://example.com/r.git', target_dir: 'demo' }
  await expect(createSubscription(input, reference)).resolves.toMatchObject({ id: subscription.id, revision: 1 })
  expect(JSON.parse(createBody)).toEqual(input)
  expect(JSON.parse(createBody)).not.toHaveProperty('revision')
  await expect(updateSubscription(subscription, { ...input, name: 'new' }, reference)).resolves.toMatchObject({ revision: 2, name: 'new' })
  expect(JSON.parse(updateBody)).toMatchObject({ name: 'new', revision: 1 })
})

it('requires the receipt revision to advance and rejects unrelated sync results', async () => {
  vi.stubGlobal('fetch', vi.fn(async (_url: string, options: RequestInit) => {
    if (options.method === 'PUT') return ok(operationFixture({ kind: 'subscriptions.update', resource_type: 'subscription', resource_id: subscription.id, result: { subscription } }))
    return ok({ operation: operationFixture({ kind: 'subscriptions.sync', resource_type: 'subscription', resource_id: subscription.id }), job: jobFixture({ kind: 'subscriptions.sync' }) }, 202)
  }))
  await expect(updateSubscription(subscription, { ...emptySubscriptionInput() }, reference)).rejects.toMatchObject({ kind: 'unknown' })
  await expect(syncSubscription(subscription.id, reference)).resolves.toMatchObject({ job: { kind: 'subscriptions.sync' } })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ operation: operationFixture({ kind: 'tasks.run' }), job: jobFixture({ kind: 'tasks.run' }) }, 202)))
  await expect(syncSubscription(subscription.id, reference)).rejects.toMatchObject({ kind: 'unknown' })
})

it('deletes with the current revision and keeps managed tasks', async () => {
  let body = ''
  vi.stubGlobal('fetch', vi.fn(async (_url: string, options: RequestInit) => {
    body = options.body as string
    return ok(operationFixture({ kind: 'subscriptions.delete', resource_type: 'subscription', resource_id: subscription.id, result: { id: subscription.id, deleted: true, tasks_retained: true } }))
  }))
  await expect(deleteSubscription(subscription, reference)).resolves.toEqual({ id: subscription.id, deleted: true, tasks_retained: true })
  expect(JSON.parse(body)).toEqual({ revision: 1 })
})

it('reads managed tasks for a subscription', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ items: [{ task_id: `task_${'b'.repeat(32)}`, name: '签到', remote_name: 'checkin', source_file: 'a.py', enabled: true, revision: 1, cron: '' }], total: 1 })))
  await expect(listSubscriptionTasks(subscription.id)).resolves.toMatchObject({ total: 1 })
})

it('persists the original request before writes and blocks resubmission until recovery', async () => {
  const { createApp, nextTick } = await import('vue')
  const { createPinia } = await import('pinia')
  const { createMemoryHistory, createRouter } = await import('vue-router')
  const { listReferences } = await import('../../../web/src/references')
  const { useSessionStore } = await import('../../../web/src/session')
  const { api } = await import('../../../web/src/api')
  const { default: SubscriptionsView } = await import('../../../web/src/views/SubscriptionsView.vue')
  const instance = 'subscription-instance'
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/subscriptions', component: SubscriptionsView }] })
  await router.push('/subscriptions'); await router.isReady()
  const root = document.createElement('div'); document.body.append(root)
  const page = { items: [subscription], page: 1, page_size: 20, total: 1 }
  let posts = 0
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url.startsWith('/api/v1/subscriptions?') && (!options.method || options.method === 'GET')) return Response.json({ ok: true, data: page })
    if (url === '/api/v1/subscriptions' && options.method === 'POST') { posts++; throw new Error('lost response') }
    if (url.startsWith('/api/v1/operations/by-request/') && (!options.method || options.method === 'GET')) {
      const requestID = url.split('/').at(-1)!
      return Response.json({ ok: true, data: operationFixture({ id: 'op_' + 'd'.repeat(32), request_id: requestID, kind: 'subscriptions.create', state: 'unknown', result: {} }) })
    }
    throw new Error(`unexpected ${options.method} ${url}`)
  }))
  const app = createApp(SubscriptionsView).use(pinia).use(router); app.mount(root)
  try {
    await vi.waitFor(() => expect(root.textContent).toContain('订阅管理'))
    ;[...root.querySelectorAll<HTMLButtonElement>('button')].find(item => item.textContent?.includes('新建订阅'))!.click(); await nextTick()
    for (const [selector, value] of [
      ['input[placeholder="例如：签到脚本合集"]', 'sub'],
      ['input[placeholder="https://github.com/user/repo.git"]', 'https://example.com/r.git'],
      ['input[placeholder="例如：demo"]', 'demo'],
    ] as const) {
      const input = document.body.querySelector<HTMLInputElement>(selector)!
      input.value = value; input.dispatchEvent(new Event('input', { bubbles: true }))
    }
    document.body.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(posts).toBe(1))
    await vi.waitFor(() => expect(listReferences(instance, 'admin').find(ref => ref.target === 'subscriptions.create')?.status).not.toBe('succeeded'))
    const stored = listReferences(instance, 'admin').find(ref => ref.target === 'subscriptions.create')!
    expect(stored.status).toBe('unknown')
    await vi.waitFor(() => expect(root.textContent).toContain('上次订阅操作结果尚未确认'))
    expect([...root.querySelectorAll<HTMLButtonElement>('button')].find(item => item.textContent?.includes('新建订阅'))?.disabled).toBe(true)
    expect(document.body.querySelector<HTMLButtonElement>('button[aria-label="关闭"]')?.disabled).toBe(true)
  } finally { app.unmount(); root.remove(); session.clear(); localStorage.clear() }
})

it('carries the dependence pattern and rejects rows missing it', async () => {
  let body = ''
  vi.stubGlobal('fetch', vi.fn(async (_url: string, options: RequestInit) => {
    body = options.body as string
    return ok(operationFixture({ request_id: reference.request_id, kind: 'subscriptions.create', resource_type: 'subscription', resource_id: subscription.id, result: { subscription: { ...subscription, dependence: 'notify|utils' } } }), 201)
  }))
  const input = { ...emptySubscriptionInput(), name: 'sub', repository_url: 'https://example.com/r.git', target_dir: 'demo', dependence: 'notify|utils' }
  await expect(createSubscription(input, reference)).resolves.toMatchObject({ dependence: 'notify|utils' })
  expect(JSON.parse(body)).toMatchObject({ dependence: 'notify|utils' })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ items: [{ ...subscription, dependence: undefined }], page: 1, page_size: 20, total: 1 })))
  await expect(listSubscriptions(1, 20)).rejects.toMatchObject({ kind: 'read_error' })
})
