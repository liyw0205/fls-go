import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '../../../web/src/api'
import { listReferences, saveReference } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import OnlineScriptsView from '../../../web/src/views/OnlineScriptsView.vue'
import { jobFixture, operationFixture } from '../fixtures/operation-fixture'

const instance = 'online-history-instance'
const requestID = '1'.repeat(32)
const operationID = `op_${'2'.repeat(32)}`
const jobID = `job_${'3'.repeat(32)}`
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const catalog = {
  source: { id: 'default', url: 'https://example.test/scripts.json', version: 'a'.repeat(64), sync_status: 'succeeded', sync_message: '', last_synced_at: null },
  items: [{ id: 'demo', name: 'Demo script', type: 'raw', category: '签到', link_name: 'demo.sh', install: '', doc_link: '', task_count: 1,
    tasks: [{ name: 'Demo task', cron: '', command: 'sh demo.sh', remark: '', config_path: '', variable_keys: [] }] }],
  categories: [{ name: '签到', count: 1 }],
  page: 1, page_size: 20, total: 1,
}
const installJob = jobFixture({ id: jobID, operation_id: operationID, kind: 'scripts.online_install', resource_type: 'online_script', resource_id: 'demo' })
const installOperation = operationFixture({ id: operationID, request_id: requestID, kind: installJob.kind, resource_type: 'online_script', resource_id: jobID, result: { job_id: jobID } })
const page = (items: unknown[] = [], pageNumber = 1, total = items.length) => ({ items, page: pageNumber, page_size: 20, total })
const mounted: Array<() => void> = []

beforeEach(() => localStorage.clear())
afterEach(() => {
  mounted.splice(0).forEach(close => close())
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.invalidateSession()
})

async function mount() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instance
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/online-scripts', component: OnlineScriptsView }] })
  await router.push('/online-scripts')
  await router.isReady()
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(OnlineScriptsView).use(pinia).use(router)
  app.mount(root)
  let closed = false
  const close = () => { if (!closed) { closed = true; app.unmount(); root.remove(); session.clear() } }
  mounted.push(close)
  return { root, session, close }
}

function button(root: ParentNode, text: string) {
  const result = [...root.querySelectorAll<HTMLButtonElement>('button')].find(item => item.textContent?.trim() === text)
  expect(result, `button ${text}`).toBeTruthy()
  return result!
}

function fetchReads() {
  return vi.fn(async (input: string, options: RequestInit) => {
    expect(options.method).toBe('GET')
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/online-scripts') return ok(catalog)
    if (url.pathname === '/api/v1/jobs') return ok(page(url.searchParams.get('kind') === installJob.kind ? [installJob] : []))
    if (url.pathname === `/api/v1/operations/${operationID}` || url.pathname === `/api/v1/operations/by-request/${requestID}`) return ok(installOperation)
    if (url.pathname === `/api/v1/jobs/${jobID}`) return ok(installJob)
    if (url.pathname === `/api/v1/online-scripts/installs/${jobID}/log`) return ok({ job_id: jobID, status: 'succeeded', text: 'existing install log', truncated: false })
    throw new Error(`unexpected request ${url.pathname}`)
  })
}

it('mounts browser references immediately and selects job/request receipts without submitting a write', async () => {
  saveReference(instance, 'admin', { request_id: requestID, idempotency_key: '4'.repeat(32), target: 'scripts.online_tasks_import', status: 'succeeded' })
  const fetcher = fetchReads()
  vi.stubGlobal('fetch', fetcher)
  const { root } = await mount()
  await vi.waitFor(() => expect(root.textContent).toContain('Demo script'))
  const histories = root.querySelectorAll('.job-history')
  expect(histories[1]!.textContent).toContain(requestID)
  button(root, '脚本安装').click()
  await vi.waitFor(() => expect(histories[0]!.querySelector('.history-entry')).toBeTruthy())
  const entry = histories[0]!.querySelector<HTMLButtonElement>('.history-entry')!
  entry.click()
  await vi.waitFor(() => expect(histories[0]!.textContent).toContain('existing install log'))
  expect(histories[0]!.textContent).toContain(operationID)
  expect(entry.getAttribute('aria-expanded')).toBe('true')
  entry.click()
  await nextTick()
  expect(histories[0]!.querySelector('.operation-panel')).toBeNull()
  histories[1]!.querySelector<HTMLButtonElement>('.history-entry')!.click()
  await vi.waitFor(() => expect(histories[1]!.textContent).toContain(operationID))
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it('clears stale history entries and selection while another kind or page is loading', async () => {
  let release: ((value: Response) => void) | undefined
  const fetcher = fetchReads()
  vi.stubGlobal('fetch', vi.fn((input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/jobs') {
      if (url.searchParams.get('kind') === 'scripts.online_refresh') return Promise.resolve(ok(page([jobFixture({ ...installJob, kind: 'scripts.online_refresh' })], 1, 21)))
      return new Promise<Response>(resolve => { release = resolve })
    }
    return fetcher(input, options)
  }))
  const { root } = await mount()
  const history = root.querySelector('.job-history')!
  await vi.waitFor(() => expect(history.querySelector('.history-entry')).toBeTruthy())
  history.querySelector<HTMLButtonElement>('.history-entry')!.click()
  await vi.waitFor(() => expect(history.querySelector('.operation-panel')).toBeTruthy())
  button(root, '脚本安装').click()
  await nextTick()
  expect(history.querySelector('.history-entry')).toBeNull()
  expect(history.querySelector('.operation-panel')).toBeNull()
  expect(history.textContent).toContain('正在加载在线脚本处理记录')
  release!(ok(page([installJob], 1, 21)))
  await vi.waitFor(() => expect(history.querySelector('.history-entry')).toBeTruthy())
  button(history, '下一页').click()
  await nextTick()
  expect(history.querySelector('.history-entry')).toBeNull()
  release!(ok(page([installJob], 2, 21)))
  await vi.waitFor(() => expect(history.querySelector('nav span')?.textContent).toBe('2'))
})

it('drops selected receipts and old pages across a same-account session replacement and logout', async () => {
  saveReference(instance, 'admin', { request_id: requestID, idempotency_key: '4'.repeat(32), target: 'scripts.online_tasks_import', status: 'succeeded' })
  const fetcher = fetchReads()
  let delay = false
  let release: ((value: Response) => void) | undefined
  let oldSignal: AbortSignal | undefined
  vi.stubGlobal('fetch', vi.fn((input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (delay && url.pathname === '/api/v1/jobs') {
      oldSignal = options.signal as AbortSignal
      return new Promise<Response>(resolve => { release = resolve })
    }
    return fetcher(input, options)
  }))
  const { root, session } = await mount()
  button(root, '脚本安装').click()
  const histories = root.querySelectorAll('.job-history')
  await vi.waitFor(() => expect(histories[0]!.querySelector('.history-entry')).toBeTruthy())
  histories[0]!.querySelector<HTMLButtonElement>('.history-entry')!.click()
  histories[1]!.querySelector<HTMLButtonElement>('.history-entry')!.click()
  await vi.waitFor(() => expect(root.querySelectorAll('.operation-panel')).toHaveLength(2))
  delay = true
  button(root, '脚本安装').click()
  await nextTick()
  delay = false
  session.session = { ...session.session!, csrf_token: 'b'.repeat(64) }
  await nextTick()
  expect(oldSignal?.aborted).toBe(true)
  expect(root.querySelectorAll('.operation-panel')).toHaveLength(0)
  expect(button(root, '目录刷新').getAttribute('aria-pressed')).toBe('true')
  release!(ok(page([installJob])))
  await vi.waitFor(() => expect(histories[0]!.textContent).toContain('暂无在线脚本处理记录'))
  expect(histories[0]!.querySelector('.history-entry')).toBeNull()
  session.clear()
  await nextTick()
  expect(histories[1]!.textContent).not.toContain(requestID)
  expect(root.querySelectorAll('.operation-panel')).toHaveLength(0)
})

it('aborts catalog, history and runtime reads on unmount without follow-up requests', async () => {
  const pending: Array<{ input: string; resolve: (response: Response) => void; signal: AbortSignal }> = []
  const fetcher = vi.fn((input: string, options: RequestInit) => new Promise<Response>(resolve => pending.push({ input, resolve, signal: options.signal as AbortSignal })))
  vi.stubGlobal('fetch', fetcher)
  const { close } = await mount()
  expect(pending).toHaveLength(3)
  close()
  expect(pending.every(item => item.signal.aborted)).toBe(true)
  for (const item of pending) {
    const result = item.input === '/api/v1/runners' ? { items: [] } : item.input.startsWith('/api/v1/jobs?') ? page([installJob]) : catalog
    item.resolve(ok(result))
  }
  await nextTick()
  await Promise.resolve()
  expect(fetcher).toHaveBeenCalledTimes(3)
})

it('records a task import immediately and updates local request history from the actual receipt', async () => {
  let release: ((response: Response) => void) | undefined
  let submittedID = ''
  const fetcher = fetchReads()
  vi.stubGlobal('fetch', vi.fn((input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/online-scripts/tasks/import') {
      expect(options.method).toBe('POST')
      submittedID = (options.headers as Headers).get('X-Request-ID')!
      expect(JSON.parse(options.body as string)).toMatchObject({ script_id: 'demo', task_indexes: [1], enabled: false })
      return new Promise<Response>(resolve => { release = resolve })
    }
    if (url.pathname.startsWith('/api/v1/operations/by-request/')) return Promise.resolve(Response.json({ ok: false, error: { code: 'not_found', message: '' } }, { status: 404 }))
    return fetcher(input, options)
  }))
  const { root } = await mount()
  await vi.waitFor(() => expect(root.querySelector('.task-choice input')).toBeTruthy())
  root.querySelector<HTMLInputElement>('.task-choice input')!.click()
  await nextTick()
  button(root, '导入所选任务').click()
  await vi.waitFor(() => expect(submittedID).not.toBe(''))
  const localHistory = root.querySelectorAll('.job-history')[1]!
  expect(localHistory.textContent).toContain(submittedID)
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ target: 'scripts.online_tasks_import', status: 'unknown' })
  release!(ok(operationFixture({ request_id: submittedID, kind: 'online_scripts.tasks.import', resource_type: 'online_script', resource_id: 'demo', result: {
    script_id: 'demo', version: catalog.source.version, imported: 1, skipped: 0, enabled: false, tasks: [{ name: 'Demo task', state: 'imported', task_id: `task_${'5'.repeat(32)}` }],
  } })))
  await vi.waitFor(() => expect(root.textContent).toContain('已导入 1 个任务'))
  expect(localHistory.textContent).toContain('已完成')
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ request_id: submittedID, status: 'succeeded' })
})
