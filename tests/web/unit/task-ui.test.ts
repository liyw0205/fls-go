import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App as VueApp } from 'vue'
import { createMemoryHistory } from 'vue-router'
import { api, type RequestRef } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { listReferences, saveReference } from '../../../web/src/references'
import { taskRunTarget } from '../../../web/src/runs'
import { runFixture } from '../fixtures/run-fixture'
import { operationFixture } from '../fixtures/operation-fixture'
import { readTaskDraft, saveTaskDraft, createTaskDraft } from '../../../web/src/task-drafts'
import { taskFixture, receiptFixture } from '../fixtures/task-fixture'
import PanelApp from '../../../web/src/App.vue'

const taskId = `task_${'a'.repeat(32)}`
const otherId = `task_${'b'.repeat(32)}`
const instance = 'i'.repeat(32)
const sessionRecord = () => ({ subject: 'admin', verification: 'verified' as const, csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() })
const task = taskFixture({ id: taskId, revision: 3, collection_id: 'collection-1', proxy_id: 'proxy-1', env_set: { TOKEN: true }, notify: { mode: 'custom', ids: ['channel-1'] }, random_delay: { mode: 'custom', seconds: 5 }, retry: { attempts: 2, interval_seconds: 30 } })
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })
const page = (items = [task], pageNumber = 1, total = items.length) => ({ items, page: pageNumber, page_size: 20, total })
const apps: VueApp[] = []
const stores: ReturnType<typeof useSessionStore>[] = []

async function mount(path: string, options: { fetcher?: ReturnType<typeof vi.fn>; runs?: boolean } = {}) {
  const pinia = (await import('pinia')).createPinia()
  const store = useSessionStore(pinia)
  store.initialized = true
  store.instanceId = instance
  store.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  store.session = sessionRecord()
  store.status = 'ready'
  api.csrf = store.session.csrf_token
  api.onUnauthorized = () => { store.clear(); store.error = '登录已失效，请重新登录。' }
  stores.push(store)
  const router = createPanelRouter(pinia, createMemoryHistory())
  if (options.fetcher) {
    const fetcher = options.fetcher as unknown as (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url
      if (url === '/api/v1/onboarding') {
        return Promise.resolve(ok({
          revision: 3,
          notification: { status: 'not_required', configuration_available: false },
          bots: { status: 'not_required', configuration_available: false },
          next_step: '',
          complete: true,
        }))
      }
      if (!options.runs && url.startsWith('/api/v1/runs?')) {
        return Promise.resolve(ok({ items: [], page: 1, page_size: 20, total: 0 }))
      }
      return fetcher(input, init)
    })
  }
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  app.mount(root)
  apps.push(app)
  await router.push(path)
  await nextTick()
  return { root, store, router, app }
}

const input = (root: ParentNode, selector: string, value: string) => {
  const element = root.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector)!
  element.value = value
  element.dispatchEvent(new Event('input', { bubbles: true }))
}
const submit = (root: ParentNode) => root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
const button = (root: ParentNode, label: string) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(item => item.textContent?.includes(label))
const tick = () => new Promise(resolve => setTimeout(resolve, 0))
const writeHeaders = (options: RequestInit) => options.headers as Headers

beforeEach(() => { localStorage.clear(); sessionStorage.clear(); api.csrf = null })
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  stores.splice(0).forEach(store => store.clear())
  document.body.replaceChildren()
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.onUnauthorized = null
})

it('selects a real paginated proxy without changing other task policies or caching the choice', async () => {
  let body: Record<string, unknown> | null = null
  const proxy = { id: 'proxy-2', name: 'Selected proxy', type: 'http', host: '127.0.0.1', port: 8080, username: '', password_set: false, url: '', enabled: true, revision: 1, task_count: 0, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
  const fetcher = vi.fn().mockImplementation(async (url: string, options: RequestInit) => {
    if (url.startsWith('/api/v1/proxies?')) return ok({ items: [proxy], page: 1, page_size: 20, total: 1 })
    if (options.method === 'PUT') {
      body = JSON.parse(options.body as string)
      const reference = { request_id: writeHeaders(options).get('X-Request-ID')!, idempotency_key: writeHeaders(options).get('Idempotency-Key')! }
      return ok(receiptFixture(reference, { ...task, proxy_id: proxy.id, revision: 4 }), 200, reference.request_id)
    }
    return ok(task)
  })
  const view = await mount(`/tasks/${taskId}/edit`, { fetcher })
  await vi.waitFor(() => expect(view.root.querySelector('.proxy-picker')).not.toBeNull())
  const picker = view.root.querySelector<HTMLDetailsElement>('.proxy-picker')!
  picker.open = true
  picker.dispatchEvent(new Event('toggle'))
  await vi.waitFor(() => expect(picker.textContent).toContain(proxy.name))
  const radio = picker.querySelector<HTMLInputElement>('input[type="radio"]')!
  radio.checked = true
  radio.dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  submit(view.root)
  await vi.waitFor(() => expect(body).not.toBeNull())
  expect(body).toMatchObject({ proxy_id: proxy.id, collection_id: task.collection_id, notify: task.notify, retry: task.retry })
  expect(Object.keys(localStorage).map(key => localStorage.getItem(key)).join()).not.toContain(proxy.id)
})

it('creates with a persisted request reference, preserves advanced fields, and shows scheduler pending', async () => {
  let body: Record<string, unknown> | null = null
  let ref: RequestRef | null = null
  let created = false
  const createdTask = taskFixture({ id: otherId, name: '新任务', command: 'echo 1\necho 2', cron: '0 8 * * 0', revision: 1 })
  const fetcher = vi.fn().mockImplementation(async (_url: string, options: RequestInit) => {
    if (options.method !== 'POST') return ok(createdTask)
    body = JSON.parse(options.body as string)
    ref = { request_id: writeHeaders(options).get('X-Request-ID')!, idempotency_key: writeHeaders(options).get('Idempotency-Key')! }
    expect(listReferences(instance, 'admin').some(item => item.request_id === ref!.request_id)).toBe(true)
    created = true
    return ok(receiptFixture(ref, createdTask), 201, ref.request_id)
  })
  const view = await mount('/tasks/new', { fetcher })
  input(view.root, '#task-name', '新任务')
  input(view.root, '#task-remark', '多行\n备注')
  input(view.root, '#task-command', 'echo 1\necho 2')
  input(view.root, '#task-cron', '0 8 * * 0')
  await vi.waitFor(() => expect(readTaskDraft(instance, 'admin', 'new')?.fields.remark).toBe('多行\n备注'))
  submit(view.root)
  await vi.waitFor(() => expect(view.root.textContent).toContain('已保存，调度尚未可用'))
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('task-edit'))
  expect(created).toBe(true)
  expect(body).toMatchObject({ name: '新任务', remark: '多行\n备注', command: 'echo 1\necho 2', cron: '0 8 * * 0', enabled: true, pinned: false, notify: { mode: 'none', ids: [] } })
  expect(body).not.toHaveProperty('env')
  expect(view.router.currentRoute.value.params.id).toBe(otherId)
  expect(listReferences(instance, 'admin').find(item => item.request_id === ref!.request_id)?.status).toBe('succeeded')
})

it('blocks a duplicate submit and storage failure before any API write', async () => {
  const fetcher = vi.fn()
  const view = await mount('/tasks/new', { fetcher })
  input(view.root, '#task-name', '重复')
  input(view.root, '#task-command', 'echo')
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota') })
  submit(view.root)
  await tick()
  expect(fetcher).not.toHaveBeenCalled()
  expect(view.root.textContent).toContain('未发送业务写入')
  vi.restoreAllMocks()
  let finish!: (value: Response) => void
  fetcher.mockReturnValue(new Promise<Response>(resolve => { finish = resolve }))
  submit(view.root)
  submit(view.root)
  await tick()
  expect(fetcher).toHaveBeenCalledOnce()
  const options = fetcher.mock.calls[0]![1] as RequestInit
  const ref: RequestRef = { request_id: writeHeaders(options).get('X-Request-ID')!, idempotency_key: writeHeaders(options).get('Idempotency-Key')! }
  finish(ok(receiptFixture(ref, taskFixture({ id: otherId })), 201, ref.request_id))
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('task-edit'))
})

it('keeps an unknown original request visible and never generates a second request ID', async () => {
  const fetcher = vi.fn().mockRejectedValue(new TypeError('transport detail'))
  const view = await mount('/tasks/new', { fetcher })
  input(view.root, '#task-name', '未知')
  input(view.root, '#task-command', 'echo secret-command')
  submit(view.root)
  await vi.waitFor(() => expect(view.root.textContent).toContain('写入结果不确定'))
  expect(view.root.textContent).toContain('查询原请求')
  const firstId = listReferences(instance, 'admin')[0]!.request_id
  expect(view.root.textContent).toContain(firstId)
  submit(view.root)
  await tick()
  expect(fetcher).toHaveBeenCalledOnce()
  expect(listReferences(instance, 'admin')).toHaveLength(1)
  expect(JSON.stringify({ ...localStorage })).not.toContain('echo secret-command')
})

it('persists an allowed draft and lets 401 leave without a dirty confirmation', async () => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'unauthenticated', message: 'private' } }, { status: 401 }))
  const view = await mount('/tasks/new', { fetcher })
  input(view.root, '#task-name', '认证草稿')
  input(view.root, '#task-command', 'echo secret-command')
  submit(view.root)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  expect(view.router.currentRoute.value.query.return).toBe('/tasks/new')
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  const draft = readTaskDraft(instance, 'admin', 'new')
  expect(draft?.fields.name).toBe('认证草稿')
  expect(JSON.stringify({ ...localStorage })).not.toContain('echo secret-command')
  expect(fetcher).toHaveBeenCalledOnce()
})

it('loads the latest task on stale revision without overwriting the draft, then applies it only explicitly', async () => {
  saveTaskDraft(instance, 'admin', createTaskDraft(taskId, task, { name: '本地草稿', remark: '保留', cron: task.cron, config_path: null, enabled: true, pinned: false }))
  const latest = { ...task, revision: 5, name: '服务端最新' }
  let puts = 0
  let gets = 0
  const fetcher = vi.fn().mockImplementation(async (_url: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      puts++
      return Response.json({ ok: false, error: { code: 'stale_revision', message: 'stale' } }, { status: 409 })
    }
    return ok(++gets === 1 ? task : latest)
  })
  const view = await mount(`/tasks/${taskId}/edit`, { fetcher })
  await vi.waitFor(() => expect((view.root.querySelector<HTMLInputElement>('#task-name')?.value)).toBe('本地草稿'))
  input(view.root, '#task-command', 'echo changed')
  submit(view.root)
  await vi.waitFor(() => expect(view.root.textContent).toContain('服务端版本已变化'))
  expect(puts).toBe(1)
  expect(view.root.textContent).toContain('当前服务端修订：5')
  expect(view.root.querySelector<HTMLInputElement>('#task-name')?.value).toBe('本地草稿')
  await vi.waitFor(() => expect(view.root.textContent).toContain('保留草稿并以新版本继续编辑'))
  button(view.root, '保留草稿并以新版本继续编辑')!.click()
  await tick()
  expect(view.root.querySelector<HTMLInputElement>('#task-name')?.value).toBe('本地草稿')
  expect(view.root.textContent).toContain('已基于服务端新版本继续编辑')
  expect(view.root.textContent).not.toContain('服务端版本已变化')
  expect(puts).toBe(1)
})

it('keeps the dirty form when a background refresh finishes and does not overwrite it', async () => {
  let resolveFirst!: (value: Response) => void
  let reads = 0
  const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => {
    reads++
    if (reads === 1) resolveFirst = resolve
  }))
  const view = await mount(`/tasks/${taskId}/edit`, { fetcher })
  await tick()
  input(view.root, '#task-name', '正在编辑')
  input(view.root, '#task-command', 'echo local-only')
  resolveFirst(ok(task))
  await vi.waitFor(() => expect(view.root.querySelector<HTMLInputElement>('#task-name')?.value).toBe('正在编辑'))
  view.root.querySelector<HTMLButtonElement>('[aria-label="刷新当前页面"]')!.click()
  await tick()
  expect(fetcher).toHaveBeenCalledOnce()
  expect(view.root.querySelector<HTMLInputElement>('#task-name')?.value).toBe('正在编辑')
  expect(view.root.querySelector<HTMLTextAreaElement>('#task-command')?.value).toBe('echo local-only')
})

it('lists tasks with search, pagination and clears stale rows on auth scope change', async () => {
  const fetcher = vi.fn().mockImplementation(async (url: string) => url.includes('q=') ? ok(page([task], 2, 21)) : ok(page([], 1, 0)))
  const view = await mount('/tasks?page=2&q=%E5%90%8C%E6%AD%A5&enabled=true', { fetcher })
  await vi.waitFor(() => expect(view.root.textContent).toContain('每日同步'))
  expect(fetcher.mock.calls[0]![0]).toBe('/api/v1/tasks?page=2&page_size=20&q=%E5%90%8C%E6%AD%A5&enabled=true')
  expect(view.root.textContent).toContain('共 21 项')
  expect(view.root.textContent).toContain('编辑')
  button(view.root, '清除筛选')?.click()
  await vi.waitFor(() => expect(view.router.currentRoute.value.query).toEqual({}))
  view.store.session = null
  await tick()
  expect(view.root.textContent).not.toContain('每日同步')
})

it('moves past an empty final page and reports read errors with retry', async () => {
  let calls = 0
  const fetcher = vi.fn().mockImplementation(async () => {
    calls++
    if (calls === 1) return ok(page([], 4, 41))
    if (calls === 2) return ok(page([task], 3, 41))
    return Response.json({ ok: false, error: { code: 'unavailable', message: 'private' } }, { status: 500 })
  })
  const view = await mount('/tasks?page=4', { fetcher })
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
  await vi.waitFor(() => expect(view.root.textContent).toContain('每日同步'))
  view.root.querySelector<HTMLButtonElement>('[aria-label="刷新任务"]')!.click()
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('无法读取服务响应'))
  expect(view.root.textContent).not.toContain('private')
  expect(button(view.root, '重试')).toBeDefined()
})

it('restores terminal execution evidence twice without another business write', async () => {
  const run = runFixture({ status: 'failed', return_code: 7, slot_released: true, duration_seconds: 1.25, log_id: `log_${'c'.repeat(32)}` })
  const operation = operationFixture({ kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'failed' })
  saveReference(instance, 'admin', { request_id: operation.request_id, idempotency_key: 'e'.repeat(32),
    operation_id: operation.id, target: taskRunTarget('tasks.run', taskId), status: 'failed' })
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.startsWith('/api/v1/tasks?')) return ok(page())
    if (url === `/api/v1/operations/${operation.id}`) return ok(operation)
    if (url === `/api/v1/runs/${run.id}`) return ok(run)
    throw new Error(`Unexpected request: ${url}`)
  })
  const view = await mount('/tasks', { fetcher })
  for (let attempt = 0; attempt < 3; attempt++) {
    await vi.waitFor(() => {
      expect(view.root.textContent).toContain('退出码 7')
      expect(view.root.textContent).toContain(run.id)
      expect(view.root.querySelector(`a[href="/api/v1/logs/${run.log_id}/download"]`)).not.toBeNull()
      expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(false)
    })
    if (attempt < 2) {
      view.root.querySelector<HTMLButtonElement>('[aria-label="刷新任务"]')!.click()
      await tick()
    }
  }
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ operation_id: operation.id, status: 'failed' })
})

it('keeps an unacknowledged original request attached to its task after a 404', async () => {
  const requestId = 'a'.repeat(32)
  saveReference(instance, 'admin', { request_id: requestId, idempotency_key: 'e'.repeat(32),
    target: taskRunTarget('tasks.run', taskId), status: 'unknown' })
  const fetcher = vi.fn().mockImplementation(async (url: string) => url.startsWith('/api/v1/tasks?')
    ? ok(page()) : Response.json({ ok: false, error: { code: 'not_found', message: 'Synthetic missing receipt' } }, { status: 404 }))
  const view = await mount('/tasks', { fetcher })
  await vi.waitFor(() => expect(view.root.querySelector('.task-row')?.textContent).toContain('查询原请求'))
  expect(view.root.querySelector(`.task-row a[href*="request_id=${requestId}"]`)).not.toBeNull()
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(true)
  expect(view.root.querySelector('.task-row')?.textContent).not.toContain('退出码')
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it.each(['success', 'error'] as const)('ignores an old list recovery %s after the same subject logs in again', async outcome => {
  const requestId = 'a'.repeat(32)
  const run = runFixture({ status: 'failed', return_code: 7, slot_released: true })
  const operation = operationFixture({ request_id: requestId, kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'failed' })
  saveReference(instance, 'admin', { request_id: requestId, idempotency_key: 'e'.repeat(32),
    target: taskRunTarget('tasks.run', taskId), status: 'unknown' })
  let resolveOld!: (response: Response) => void
  let rejectOld!: (error: Error) => void
  let receiptReads = 0
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.startsWith('/api/v1/tasks?')) return ok(page())
    if (url.includes('/operations/by-request/')) {
      if (++receiptReads === 1) return new Promise<Response>((resolve, reject) => { resolveOld = resolve; rejectOld = reject })
      return Response.json({ ok: false, error: { code: 'not_found', message: 'Synthetic missing receipt' } }, { status: 404 })
    }
    if (url === `/api/v1/runs/${run.id}`) return ok(run)
    throw new Error(`Unexpected request: ${url}`)
  })
  const view = await mount('/tasks', { fetcher })
  await vi.waitFor(() => expect(receiptReads).toBe(1))
  view.store.session = { ...sessionRecord(), csrf_token: '2'.repeat(64) }
  await vi.waitFor(() => expect(receiptReads).toBe(2))
  if (outcome === 'success') resolveOld(ok(operation))
  else rejectOld(new TypeError('Synthetic stale read'))
  await tick()
  await tick()
  await vi.waitFor(() => expect(view.root.querySelector('.task-row')?.textContent).toContain('查询原请求'))
  expect(view.root.textContent).not.toContain(run.id)
  expect(view.root.textContent).not.toContain('退出码 7')
  expect(listReferences(instance, 'admin')[0]).not.toHaveProperty('operation_id')
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it('locks controls and exposes storage failure when a recovered receipt cannot be saved', async () => {
  const run = runFixture({ status: 'failed', return_code: 7, slot_released: true })
  const operation = operationFixture({ kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'failed' })
  saveReference(instance, 'admin', { request_id: operation.request_id, idempotency_key: 'e'.repeat(32),
    target: taskRunTarget('tasks.run', taskId), status: 'unknown' })
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('Synthetic quota') })
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.startsWith('/api/v1/tasks?')) return ok(page())
    if (url.includes('/operations/by-request/')) return ok(operation)
    if (url === `/api/v1/runs/${run.id}`) return ok(run)
    throw new Error(`Unexpected request: ${url}`)
  })
  const view = await mount('/tasks', { fetcher })
  await vi.waitFor(() => expect(view.root.textContent).toContain('无法更新原请求记录'))
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(true)
  expect(listReferences(instance, 'admin')[0]).not.toHaveProperty('operation_id')
})

it('clears obsolete run notices when a refreshed task query becomes empty', async () => {
  saveReference(instance, 'admin', { request_id: 'a'.repeat(32), idempotency_key: 'e'.repeat(32),
    target: taskRunTarget('tasks.run', taskId), status: 'unknown' })
  let empty = false
  const fetcher = vi.fn().mockImplementation(async (url: string) => url.startsWith('/api/v1/tasks?')
    ? ok(page(empty ? [] : [task])) : Response.json({ ok: false, error: { code: 'not_found', message: 'Synthetic missing receipt' } }, { status: 404 }))
  const view = await mount('/tasks', { fetcher })
  await vi.waitFor(() => expect(view.root.textContent).toContain('每日同步'))
  empty = true
  view.root.querySelector<HTMLButtonElement>('[aria-label="刷新任务"]')!.click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('还没有任务'))
  expect(view.root.querySelector('.run-notice')).toBeNull()
  expect(listReferences(instance, 'admin')).toHaveLength(1)
})

it('does not query or retain a global lock for a definitively rejected reference', async () => {
  saveReference(instance, 'admin', { request_id: 'a'.repeat(32), idempotency_key: 'e'.repeat(32),
    target: taskRunTarget('tasks.run', taskId), status: 'rejected' })
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.startsWith('/api/v1/tasks?')) return ok(page())
    throw new Error(`Unexpected request: ${url}`)
  })
  const view = await mount('/tasks', { fetcher })
  await vi.waitFor(() => expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')?.disabled).toBe(false))
  expect(view.root.querySelector('.run-notice')).toBeNull()
  expect(fetcher).toHaveBeenCalledOnce()
  expect(listReferences(instance, 'admin')[0]?.status).toBe('rejected')
})

it('limits original-reference recovery and slot discovery to four concurrent reads', async () => {
  const run = runFixture({ status: 'success', slot_released: true, return_code: 0 })
  const requestIds = Array.from({ length: 6 }, (_, index) => (index + 1).toString(16).repeat(32))
  for (const requestId of requestIds) saveReference(instance, 'admin', { request_id: requestId,
    idempotency_key: 'e'.repeat(32), target: taskRunTarget('tasks.run', taskId), status: 'unknown' })
  let active = 0
  let maximum = 0
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.startsWith('/api/v1/tasks?')) return ok(page())
    active++
    maximum = Math.max(maximum, active)
    await new Promise(resolve => setTimeout(resolve, 10))
    active--
    if (url.startsWith('/api/v1/runs?')) return ok({ items: [], page: 1, page_size: 20, total: 0 })
    if (url.includes('/operations/by-request/')) {
      const requestId = url.split('/').at(-1)!
      return ok(operationFixture({ id: `op_${requestId}`, request_id: requestId, kind: 'tasks.run',
        resource_type: 'run', resource_id: run.id, state: 'succeeded' }))
    }
    if (url === `/api/v1/runs/${run.id}`) return ok(run)
    throw new Error(`Unexpected request: ${url}`)
  })
  const view = await mount('/tasks', { fetcher, runs: true })
  await vi.waitFor(() => expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')?.disabled).toBe(false))
  expect(maximum).toBe(4)
  expect(active).toBe(0)
  expect(listReferences(instance, 'admin').every(reference => reference.status === 'succeeded')).toBe(true)
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})
