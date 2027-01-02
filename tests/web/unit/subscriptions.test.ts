import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { setLocale } from '../../../web/src/i18n'
import { safeReturnPath } from '../../../web/src/router'
import {
  createSubscription, deleteSubscription, emptySubscriptionInput, listSubscriptionHistory, listSubscriptions, listSubscriptionTasks, syncSubscription, updateSubscription,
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
    const job = jobFixture({ kind: 'subscriptions.sync', resource_type: 'subscription', resource_id: subscription.id })
    return ok({ operation: operationFixture({ request_id: reference.request_id, kind: 'subscriptions.sync', resource_type: 'subscription', resource_id: job.id }), job }, 202)
  }))
  await expect(updateSubscription(subscription, { ...emptySubscriptionInput() }, reference)).rejects.toMatchObject({ kind: 'unknown' })
  await expect(syncSubscription(subscription.id, reference)).resolves.toMatchObject({ job: { kind: 'subscriptions.sync' } })
  await expect(syncSubscription(`sub_${'f'.repeat(32)}`, reference)).rejects.toMatchObject({ kind: 'unknown' })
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

it('reads paged scheduled history and rejects results belonging to a different subscription', async () => {
  const row = { id: `job_${'a'.repeat(32)}`, trigger: 'scheduled', status: 'succeeded', progress: null,
    code: '', message: '', cancel_requested: false, created_at: timestamp, updated_at: timestamp }
  const result = { path: 'demo', head: '', source: 'scan', found: 2, matched: 1, created: 1, updated: 0, deleted: 0,
    skipped: 0, unchanged: 0, busy_skipped: 0, dependence: 1, dependence_files: ['lib.py'], future: true }
  const page = (subscription_id: string) => ok({ items: [{ ...row, result: { ...result, subscription_id } }], page: 2, page_size: 20, total: 21 })
  const fetch = vi.fn().mockResolvedValueOnce(page(subscription.id)).mockResolvedValueOnce(page(`sub_${'b'.repeat(32)}`))
  vi.stubGlobal('fetch', fetch)
  await expect(listSubscriptionHistory(subscription.id, 2, 20)).resolves.toMatchObject({ items: [{ result: { dependence_files: ['lib.py'] } }] })
  expect(fetch.mock.calls[0]![0]).toBe(`/api/v1/subscriptions/${subscription.id}/history?page=2&page_size=20`)
  await expect(listSubscriptionHistory(subscription.id, 2, 20)).rejects.toMatchObject({ kind: 'read_error' })
})

it('shows manual and scheduled history with warnings, busy tasks and a second page in both languages', async () => {
  const { createApp, nextTick } = await import('vue')
  const { createMemoryHistory, createRouter } = await import('vue-router')
  const { default: History } = await import('../../../web/src/components/SubscriptionHistory.vue')
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/operations', component: History }] })
  await router.push('/operations')
  const scheduled = { id: `job_${'a'.repeat(32)}`, trigger: 'scheduled', status: 'partial', progress: null,
    code: '', message: '', cancel_requested: false, created_at: timestamp, updated_at: timestamp,
    result: { subscription_id: subscription.id, path: 'demo', head: '', source: 'scan', found: 1, matched: 1, created: 0,
      updated: 0, deleted: 0, unchanged: 1, busy_skipped: 1, skipped: 0, busy_names: ['keep-me'], warnings: ['invalid cron'] } }
  const manual = { ...scheduled, id: `job_${'b'.repeat(32)}`, trigger: 'manual', request_id: reference.request_id,
    status: 'failed', message: '仓库不存在或无权访问', code: 'sync_failed', result: null }
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    const page = Number(new URL(url, 'http://localhost').searchParams.get('page'))
    return ok({ page, page_size: 10, total: 11, items: page === 1 ? [scheduled] : [manual] })
  }))
  setLocale('zh-CN')
  const root = document.createElement('div')
  const app = createApp(History, { subscription, revision: 0 }).use(router)
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.textContent).toContain('定时同步'))
    expect(root.querySelector('a')).toBeNull()
    expect(root.textContent).toContain('告警：invalid cron')
    root.querySelector('summary')!.click()
    expect(root.querySelector('details[open]')?.textContent).toContain('占用跳过：keep-me')
    root.querySelector<HTMLButtonElement>('button[aria-label="下一页"]')!.click()
    await vi.waitFor(() => expect(root.textContent).toContain('仓库不存在或无权访问'))
    expect(root.textContent).not.toContain('keep-me')
    expect(root.querySelector('a')?.getAttribute('href')).toBe(`/operations?request_id=${reference.request_id}`)
    setLocale('en-US'); await nextTick()
    expect(root.textContent).toContain('Manual sync')
    expect(root.textContent).toContain('Repository not found or access denied')
    expect(root.textContent).toContain('page 2 of 2')
  } finally { app.unmount(); setLocale('zh-CN') }
})

it('persists the original request before writes and blocks resubmission until recovery', async () => {
  setLocale('zh-CN')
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
    await vi.waitFor(() => expect(document.body.querySelector('[role="dialog"]')).toBeNull())
    expect(root.querySelector(`a[href="/operations?request_id=${stored.request_id}"]`)).toBeTruthy()
    setLocale('en-US'); await nextTick()
    expect(root.textContent).toContain('New subscription')
    expect(root.textContent).toContain('View original request')
    setLocale('zh-CN')
  } finally { app.unmount(); root.remove(); session.clear(); localStorage.clear() }
})

it('does not query a new sync before submission returns when another original request resolves', async () => {
  const { createApp, nextTick } = await import('vue')
  const { createPinia } = await import('pinia')
  const { createMemoryHistory, createRouter } = await import('vue-router')
  const { saveReference } = await import('../../../web/src/references')
  const { useSessionStore } = await import('../../../web/src/session')
  const { default: SubscriptionsView } = await import('../../../web/src/views/SubscriptionsView.vue')
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true; session.instanceId = 'sync-test'; session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  setLocale('zh-CN')
  saveReference('sync-test', 'admin', { ...reference, target: `subscriptions.sync.${subscription.id}`, status: 'unknown' })
  const second = { ...subscription, id: `sub_${'f'.repeat(32)}`, name: 'second' }
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/subscriptions', component: SubscriptionsView }, { path: '/operations', component: SubscriptionsView }] })
  await router.push('/subscriptions')
  let finishOriginal!: (value: Response) => void
  let loseSubmission!: (reason: Error) => void
  const original = new Promise<Response>(resolve => { finishOriginal = resolve })
  const submitting = new Promise<Response>((_, reject) => { loseSubmission = reject })
  const reads: string[] = []
  let posts = 0
  let requestID = ''
  let lists = 0
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url.startsWith('/api/v1/subscriptions?')) {
      lists++
      return ok({ items: [subscription, second], page: 1, page_size: 20, total: 2 })
    }
    if (url.endsWith(`/${second.id}/sync`)) {
      posts++
      requestID = (options.headers as Headers).get('X-Request-ID')!
      return submitting
    }
    if (url.includes('/operations/by-request/')) {
      const id = url.split('/').at(-1)!
      reads.push(id)
      if (id === reference.request_id) return original
      return ok(operationFixture({ request_id: id, kind: 'subscriptions.sync' }))
    }
    throw new Error(`unexpected ${url}`)
  }))
  const root = document.createElement('div')
  const app = createApp(SubscriptionsView).use(pinia).use(router)
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.textContent).toContain('second'))
    const buttons = [...root.querySelectorAll('button')].filter(item => item.textContent?.includes('立即同步'))
    expect(buttons[0]!.disabled).toBe(true)
    buttons[1]!.click(); buttons[1]!.click(); await nextTick()
    expect(posts).toBe(1)
    const before = lists
    finishOriginal(ok(operationFixture({ request_id: reference.request_id, kind: 'subscriptions.sync' })))
    await vi.waitFor(() => expect(lists).toBeGreaterThan(before))
    expect(reads).toEqual([reference.request_id])
    loseSubmission(new Error('response lost'))
    await vi.waitFor(() => expect(reads).toEqual([reference.request_id, requestID]))
    await vi.waitFor(() => expect(buttons[1]!.disabled).toBe(false))
    expect(posts).toBe(1)
  } finally { app.unmount(); session.clear(); localStorage.clear() }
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
