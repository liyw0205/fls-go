import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, h, nextTick, reactive, type App } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import TaskRunControls from '../../../../web/src/components/TaskRunControls.vue'
import { api } from '../../../../web/src/api'
import { createPanelRouter } from '../../../../web/src/router'
import { listReferences } from '../../../../web/src/references'
import { useSessionStore } from '../../../../web/src/session'
import { useOnboardingStore } from '../../../../web/src/onboarding'
import { operationFixture } from '../../fixtures/operation-fixture'
import { runFixture } from '../../fixtures/run-fixture'
import { taskFixture } from '../../fixtures/task-fixture'
import type { Run } from '../../../../web/src/runs'
import type { StoredReference } from '../../../../web/src/references'

const instance = 'i'.repeat(32)
const session = { subject: 'admin', verification: 'verified' as const, csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })
const apps: App[] = []

async function mount(run: Run | null = runFixture(), blocked = false, readError = false) {
  const pinia = createPinia()
  const store = useSessionStore(pinia)
  store.initialized = true
  store.instanceId = instance
  store.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  store.session = session
  store.status = 'ready'
  api.csrf = session.csrf_token
  const onboarding = useOnboardingStore(pinia)
  onboarding.state = { revision: 3, complete: true, next_step: '', notification: { status: 'skipped', configuration_available: false }, bots: { status: 'skipped', configuration_available: false } }
  onboarding.phase = 'ready'
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push('/operations')
  const root = document.createElement('div')
  document.body.append(root)
  const state = reactive({ task: taskFixture(), run, blocked, readError })
  const changes: unknown[] = []
  const pending: StoredReference[] = []
  const app = createApp({ render: () => h(TaskRunControls, {
    ...state, operation: null, reference: null,
    onChanged: value => { changes.push(value); state.run = value.run },
    onPending: value => { pending.push(value); if (value.status !== 'rejected') state.blocked = true },
  }) })
  app.use(pinia).use(router)
  app.mount(root)
  apps.push(app)
  return { root, store, state, changes, pending, app }
}

const click = (root: ParentNode, label: string) => root.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)!.click()

beforeEach(() => { localStorage.clear(); api.csrf = null })
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('does not send a business POST when the original request cannot be stored', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(runFixture({ slot_released: true, status: 'success' }))
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota') })
  click(view.root, '运行任务')
  await nextTick()
  expect(fetcher).not.toHaveBeenCalled()
  expect(view.root.textContent).toContain('本次没有开始运行')
})

it('locks duplicate start clicks to one POST', async () => {
  let finish!: (response: Response) => void
  const fetcher = vi.fn().mockReturnValue(new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const run = runFixture()
  const view = await mount(runFixture({ slot_released: true, status: 'success' }))
  click(view.root, '运行任务')
  click(view.root, '运行任务')
  await nextTick()
  expect(fetcher).toHaveBeenCalledOnce()
  const requestId = (fetcher.mock.calls[0]![1].headers as Headers).get('X-Request-ID')!
  const operation = operationFixture({ request_id: requestId, kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'accepted' })
  finish(ok({ operation, run }, 202, requestId))
  await vi.waitFor(() => expect(listReferences(instance, 'admin')[0]?.operation_id).toBe(operation.id))
})

it('shows stop pending, never claims stopped from a 202, and keeps an unknown request queryable', async () => {
  const run = runFixture({ stop_requested: false })
  const fetcher = vi.fn().mockImplementation((_url: string, options: RequestInit) => {
    const requestId = (options.headers as Headers).get('X-Request-ID')!
    const operation = operationFixture({ request_id: requestId, kind: 'tasks.stop', resource_type: 'run', resource_id: run.id, state: 'succeeded' })
    return ok({ operation, run: { ...run, stop_requested: true, stop_reason: 'stop_requested' } }, 202, requestId)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(run)
  click(view.root, '停止运行')
  await vi.waitFor(() => expect(view.root.textContent).toContain('停止中'))
  expect(view.root.textContent).not.toContain('已停止')

  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(true)
  expect(listReferences(instance, 'admin')[0]!.status).toBe('running')
})

it('persists task attribution before a lost response and keeps the original request queryable', async () => {
  const fetcher = vi.fn().mockRejectedValue(new TypeError('network lost'))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(null)
  click(view.root, '运行任务')
  await vi.waitFor(() => expect(view.pending).toHaveLength(1))
  const stored = listReferences(instance, 'admin')[0]!
  expect(stored.target).toBe(`tasks.run.${view.state.task.id}`)
  expect(stored.status).toBe('unknown')
  expect(view.root.textContent).toContain('无法确认是否保存成功')
  expect(view.root.querySelector('a')!.getAttribute('href')).toContain(stored.request_id)
  expect(JSON.stringify({ ...localStorage })).not.toContain(view.state.task.command)
  click(view.root, '运行任务')
  expect(fetcher.mock.calls.filter(([, options]) => options.method === 'POST')).toHaveLength(1)
})

it('resets the stop lock when a new Run is displayed', async () => {
  const fetcher = vi.fn().mockImplementation((_url: string, options: RequestInit) => {
    const id = _url.split('/')[4]!
    const requestId = (options.headers as Headers).get('X-Request-ID')!
    const run = runFixture({ id, stop_requested: true, stop_reason: 'stop_requested' })
    const operation = operationFixture({ request_id: requestId, kind: 'tasks.stop', resource_type: 'run', resource_id: id, state: 'succeeded' })
    return ok({ operation, run }, 202, requestId)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = await mount()
  click(view.root, '停止运行')
  await vi.waitFor(() => expect(view.changes).toHaveLength(1))
  const next = runFixture({ id: `run_${'d'.repeat(32)}` })
  view.state.run = next
  await nextTick()
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="停止运行"]')!.disabled).toBe(false)
  click(view.root, '停止运行')
  await vi.waitFor(() => expect(view.changes).toHaveLength(2))
  expect(fetcher.mock.calls[1]![0]).toBe(`/api/v1/runs/${next.id}/stop`)
})

it.each(['success', 'error'] as const)('ignores an old %s response after the same subject starts a new session', async outcome => {
  let finish!: (value: Response) => void
  let fail!: (error: unknown) => void
  const fetcher = vi.fn().mockReturnValue(new Promise<Response>((resolve, reject) => { finish = resolve; fail = reject }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(null)
  click(view.root, '运行任务')
  await nextTick()
  const requestId = (fetcher.mock.calls[0]![1].headers as Headers).get('X-Request-ID')!
  view.store.session = { ...session, csrf_token: '2'.repeat(64) }
  await nextTick()
  if (outcome === 'success') {
    const run = runFixture()
    finish(ok({ run, operation: operationFixture({ request_id: requestId, kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'accepted' }) }, 202, requestId))
  } else fail(new TypeError('stale network failure'))
  await new Promise(resolve => setTimeout(resolve, 10))
  await nextTick()
  expect(view.changes).toHaveLength(0)
  expect(view.pending).toHaveLength(0)
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ request_id: requestId, status: 'unknown' })
  expect(listReferences(instance, 'admin')[0]).not.toHaveProperty('operation_id')
  expect(view.root.textContent).not.toContain('无法确认是否保存成功')
})

it('does not write an old receipt into a different instance', async () => {
  let finish!: (value: Response) => void
  const fetcher = vi.fn().mockReturnValue(new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(null)
  click(view.root, '运行任务')
  await nextTick()
  const requestId = (fetcher.mock.calls[0]![1].headers as Headers).get('X-Request-ID')!
  view.store.instanceId = 'different-instance'
  await nextTick()
  const run = runFixture()
  finish(ok({ run, operation: operationFixture({ request_id: requestId, kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'accepted' }) }, 202, requestId))
  await new Promise(resolve => setTimeout(resolve, 10))
  expect(view.changes).toHaveLength(0)
  expect(listReferences('different-instance', 'admin')).toEqual([])
  expect(listReferences(instance, 'admin')[0]).not.toHaveProperty('operation_id')
})

it('retains an uncertain reference for 503 instead of marking the write rejected', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code: 'busy', message: 'Synthetic unavailable' } }, { status: 503 })))
  const view = await mount(null)
  click(view.root, '运行任务')
  await vi.waitFor(() => expect(view.pending).toHaveLength(1))
  expect(listReferences(instance, 'admin')[0]!.status).toBe('unknown')
  expect(view.pending[0]!.status).toBe('unknown')
  expect(view.root.textContent).toContain('服务正忙，请稍后重试。')
  expect(view.root.textContent).toContain('查看操作记录')
})

it.each([
  ['stale_revision', '内容已在别处更新，请刷新后重试。'],
  ['notification_disabled', '通知渠道已停用'],
  ['auth_channel_protected', '仅用于登录验证的渠道不能作为任务通知'],
])('allows a definite %s rejection to recover only after a fresh Task is read', async (code, expected) => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: false, error: { code, message: 'Synthetic conflict' } }, { status: 409 }))
  vi.stubGlobal('fetch', fetcher)
  const view = await mount(null)
  click(view.root, '运行任务')
  await vi.waitFor(() => expect(view.pending).toHaveLength(1))
  expect(listReferences(instance, 'admin')[0]!.status).toBe('rejected')
  expect(view.root.textContent).toContain(expected)
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(true)
  view.state.task = { ...view.state.task, revision: view.state.task.revision + 1 }
  await nextTick()
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(false)
  expect(fetcher).toHaveBeenCalledOnce()
})

it.each([false, true])('locks after receipt storage failure even when slot release is %s', async slotReleased => {
  const originalSet = Storage.prototype.setItem
  let stores = 0
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, key, value) {
    if (++stores > 1) throw new Error('quota')
    return originalSet.call(this, key, value)
  })
  vi.stubGlobal('fetch', vi.fn().mockImplementation((_url: string, options: RequestInit) => {
    const requestId = (options.headers as Headers).get('X-Request-ID')!
    const run = runFixture({ slot_released: slotReleased, status: slotReleased ? 'success' : 'running' })
    return ok({ run, operation: operationFixture({ request_id: requestId, kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'accepted' }) }, 202, requestId)
  }))
  const view = await mount(null)
  click(view.root, '运行任务')
  await vi.waitFor(() => expect(view.changes).toHaveLength(1))
  expect(view.root.textContent).toContain('无法更新本机记录')
  expect(view.root.textContent).toContain('查看操作记录')
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ status: 'unknown', target: `tasks.run.${view.state.task.id}` })
  expect(listReferences(instance, 'admin')[0]).not.toHaveProperty('operation_id')
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(true)
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="停止运行"]')!.disabled).toBe(true)
})

it('does not turn an unknown occupied Run into stopped or permit another execution', async () => {
  vi.stubGlobal('fetch', vi.fn())
  const view = await mount(runFixture({ status: 'unknown', stop_requested: true, stop_reason: 'stop_requested' }))
  expect(view.root.textContent).toContain('状态未知')
  expect(view.root.textContent).not.toContain('已停止')
  expect(view.root.querySelector<HTMLButtonElement>('[aria-label="运行任务"]')!.disabled).toBe(true)
})

it('does not expose a reserved log ID before there is process-start evidence', async () => {
  vi.stubGlobal('fetch', vi.fn())
  const view = await mount(runFixture({ status: 'stopped', slot_released: true, start_at: null,
    log_id: `log_${'c'.repeat(32)}`, return_code: null }))
  expect(view.root.querySelector('a[href*="/logs/"]')).toBeNull()
  expect(view.root.textContent).toContain('退出码未知')
})
