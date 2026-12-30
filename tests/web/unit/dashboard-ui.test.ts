import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import type { Dashboard, SchedulerSnapshot } from '../../../web/src/dashboard'
import { createPanelRouter, safeReturnPath } from '../../../web/src/router'
import { runStatuses } from '../../../web/src/runs'
import { useOnboardingStore } from '../../../web/src/onboarding'
import { useSessionStore } from '../../../web/src/session'
import { runFixture } from '../fixtures/run-fixture'

const taskId = `task_${'a'.repeat(32)}`
const unknownRunId = `run_${'b'.repeat(32)}`
const runningRunId = `run_${'c'.repeat(32)}`
const successRunId = `run_${'d'.repeat(32)}`
const timestamp = '2026-12-12T00:00:00Z'

const ok = (data: unknown) => Response.json({ ok: true, data })
const error = (status: number, code: string) => Response.json({
  ok: false,
  error: { code, message: 'Synthetic read failure' },
}, { status })

function scheduler(overrides: Partial<SchedulerSnapshot> = {}): SchedulerSnapshot {
  return {
    state: 'ready',
    revision: 3,
    last_reload_at: timestamp,
    task_count: 2,
    scheduled_count: 1,
    entries: [{
      task_id: taskId,
      task_revision: 2,
      task_name: '每日同步',
      cron: '0 8 * * *',
      next_virtual: '2026-12-12T08:00:00Z',
      next_real: '2026-12-12T08:00:00+08:00',
    }],
    failures: [{
      task_id: 'legacy-failure-id',
      task_name: '历史诊断',
      code: 'invalid_cron',
      error: 'legacy diagnostic text',
    }],
    timezone: 'Asia/Shanghai',
    panel_offset_seconds: 28800,
    dispatch_enabled: true,
    dispatches: Array.from({ length: 11 }, (_, index) => ({
      task_id: index === 0 ? 'legacy-dispatch-id' : taskId,
      scheduled_at: `2026-12-12T00:${String(index).padStart(2, '0')}:00Z`,
      scheduled_virtual_at: `2026-12-12T00:${String(index).padStart(2, '0')}:00Z`,
      attempted_at: `2026-12-12T00:${String(index).padStart(2, '0')}:01Z`,
      state: 'skipped' as const,
      code: 'resource_busy' as const,
      run_id: '',
      operation_id: '',
    })),
    ...overrides,
  }
}

function dashboard(overrides: Partial<Dashboard> = {}): Dashboard {
  return {
    tasks: { total: 2, enabled: 1, disabled: 1 },
    runs: {
      total: 3,
      occupied: 1,
      by_status: Object.fromEntries(runStatuses.map(status => [
        status,
        status === 'unknown' ? 1 : status === 'running' ? 1 : status === 'success' ? 1 : 0,
      ])) as Dashboard['runs']['by_status'],
    },
    recent_runs: [
      runFixture({
        id: unknownRunId,
        task_id: null,
        task_name: '身份未记录',
        status: 'unknown',
        start_at: null,
        return_code: null,
        slot_released: true,
      }),
      runFixture({ id: runningRunId, task_id: 'a'.repeat(32), status: 'running', slot_released: false }),
      runFixture({ id: successRunId, status: 'success', slot_released: true, start_at: timestamp }),
    ],
    scheduler: scheduler(),
    ...overrides,
  }
}

const apps: App[] = []
const stores: ReturnType<typeof useSessionStore>[] = []

async function mount(path: string, fetcher: ReturnType<typeof vi.fn>, authenticated = true) {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'i'.repeat(32)
  session.setup = {
    required: false,
    bootstrap_ready: false,
    credentials_version: 2,
    migration_required: false,
    flow_version: 2,
  }
  session.session = authenticated ? {
    subject: 'admin',
    verification: 'verified',
    csrf_token: '1'.repeat(64),
    expires_at: '2099-01-01T00:00:00Z',
  } : null
  session.status = authenticated ? 'ready' : 'anonymous'
  api.csrf = session.session?.csrf_token ?? null
  api.onUnauthorized = () => session.clear()
  stores.push(session)

  const onboarding = useOnboardingStore(pinia)
  onboarding.phase = 'ready'
  onboarding.state = {
    revision: 3,
    complete: true,
    next_step: '',
    notification: { status: 'skipped', configuration_available: false },
    bots: { status: 'skipped', configuration_available: false },
  }
  vi.stubGlobal('fetch', fetcher)
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push(path)
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  apps.push(app)
  app.mount(root)
  await nextTick()
  return { root, router, session, app }
}

function unmount(view: Awaited<ReturnType<typeof mount>>) {
  const index = apps.indexOf(view.app)
  if (index >= 0) apps.splice(index, 1)
  view.app.unmount()
}

afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  stores.splice(0).forEach(store => store.clear())
  document.body.replaceChildren()
  localStorage.clear()
  sessionStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.csrf = null
  api.onUnauthorized = null
})

it('renders real counts, all Run states, null-safe evidence, and bounded diagnostics without writes', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok(dashboard()))
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('身份未记录'))

  const text = view.root.textContent ?? ''
  expect(text).toContain('共 2 项')
  expect(text).toContain('未释放占位 1 个')
  for (const label of ['排队中', '等待重试', '延迟中', '启动中', '运行中', '成功', '失败', '超时', '已停止', '启动失败', '未知']) {
    expect(text).toContain(label)
  }
  expect(text).toContain('未知与占用状态不表示任务成功')
  const unknownRow = view.root.querySelector('.run-list li')
  expect(unknownRow?.textContent).toContain('身份未记录')
  expect(unknownRow?.textContent).toContain('未记录')
  expect(unknownRow?.querySelector('a[href^="/tasks/"]')).toBeNull()
  expect(text).not.toMatch(/退出码\s*0/)
  expect(text).toContain('面板时间偏移 +28800 秒')
  expect(text).not.toContain('UTC+08:00')
  expect(view.root.querySelector(`a[href="/runs/${runningRunId}"]`)).not.toBeNull()
  expect(view.root.querySelector(`a[href="/tasks/${'a'.repeat(32)}/edit"]`)).not.toBeNull()
  expect(view.root.querySelectorAll('.dispatch-list > li')).toHaveLength(10)
  expect(text).toContain('共 11 条')
  expect(text).toContain('显示 10 / 11 条启动记录')
  expect(view.root.querySelector('a[href*="legacy-dispatch-id"]')).toBeNull()
  expect(view.root.querySelector('a[href*="legacy-failure-id"]')).toBeNull()
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
  // The dashboard must not write storage itself; only the i18n locale seed set by unit/setup.ts may exist.
  expect(localStorage.length).toBe(1)
  expect(localStorage.getItem('fls-go.locale')).toBe('zh-CN')
  expect(Object.fromEntries(Object.entries(sessionStorage))).toEqual({ 'vue-router:scroll': '{}' })
})

it.each(['pending', 'degraded'] as const)('does not turn an empty %s plan into an assurance of no scheduled tasks', async state => {
  const fetcher = vi.fn().mockResolvedValue(ok(dashboard({ scheduler: scheduler({ state, scheduled_count: 0, entries: [], panel_offset_seconds: -9223372036 }) })))
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('暂时没有显示计划'))
  expect(view.root.textContent).not.toContain('当前没有定时任务')
  expect(view.root.textContent).toContain('面板时间偏移 -9223372036 秒')
  if (state === 'degraded') expect(view.root.textContent).toContain('当前显示的可能是之前的计划')
})

it('keeps the last dashboard as explicitly stale after 503 and reads scheduler independently until recovery', async () => {
  let dashboardCalls = 0
  const updatedScheduler = scheduler({ revision: 4, state: 'degraded', timezone: 'Asia/Tokyo' })
  const recovered = dashboard({ tasks: { total: 5, enabled: 4, disabled: 1 } })
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.endsWith('/dashboard')) {
      dashboardCalls++
      if (dashboardCalls === 1) return ok(dashboard())
      if (dashboardCalls === 2) return error(503, 'storage_busy')
      return ok(recovered)
    }
    return ok(updatedScheduler)
  })
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('每日同步'))

  view.root.querySelector<HTMLButtonElement>('button[aria-label="刷新仪表盘"]')?.click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('Asia/Tokyo'))
  let text = view.root.textContent ?? ''
  expect(text).toContain('共 2 项')
  expect(text).toContain('可能不是最新')
  expect(view.root.querySelector('.dashboard-state .error')).not.toBeNull()
  expect(text).toContain('单独刷新')

  view.root.querySelector<HTMLButtonElement>('button[aria-label="刷新仪表盘"]')?.click()
  await vi.waitFor(() => expect(view.root.textContent).toContain('共 5 项'))
  text = view.root.textContent ?? ''
  expect(text).not.toContain('可能不是最新')
  expect(view.root.querySelector('.dashboard-state .error')).toBeNull()
  expect(text).toContain('Asia/Shanghai')
  expect(fetcher.mock.calls.map(call => call[0])).toEqual([
    '/api/v1/dashboard',
    '/api/v1/dashboard',
    '/api/v1/scheduler',
    '/api/v1/dashboard',
  ])
})

it('re-reads on visible visibilitychange and pageshow without background polling', async () => {
  let calls = 0
  const fetcher = vi.fn().mockImplementation(async () => {
    calls++
    return ok(dashboard())
  })
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(calls).toBe(1))

  document.dispatchEvent(new Event('visibilitychange'))
  await vi.waitFor(() => expect(calls).toBe(2))
  window.dispatchEvent(new Event('pageshow'))
  await vi.waitFor(() => expect(calls).toBe(3))

  await new Promise(resolve => setTimeout(resolve, 25))
  expect(calls).toBe(3)
  unmount(view)
  expect(fetcher).toHaveBeenCalledTimes(3)
})

it('aborts the active dashboard read on unmount', async () => {
  let finish: (value: Response) => void = () => { throw new Error('read did not start') }
  const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => { finish = resolve }))
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledOnce())
  const signal = fetcher.mock.calls[0]![1].signal as AbortSignal
  unmount(view)
  expect(signal.aborted).toBe(true)
  finish(ok(dashboard()))
  await new Promise(resolve => setTimeout(resolve, 20))
  expect(view.root.textContent).not.toContain('共 2 项')
})

it('isolates an old instance read when the subject changes before it completes', async () => {
  let finishOld: (value: Response) => void = () => { throw new Error('old read did not start') }
  let calls = 0
  const fetcher = vi.fn().mockImplementation(async () => {
    calls++
    if (calls === 1) return new Promise<Response>(resolve => { finishOld = resolve })
    return ok(dashboard({ tasks: { total: 9, enabled: 8, disabled: 1 } }))
  })
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(calls).toBe(1))
  const oldSignal = fetcher.mock.calls[0]![1].signal as AbortSignal

  view.session.instanceId = 'j'.repeat(32)
  await vi.waitFor(() => expect(view.root.textContent).toContain('共 9 项'))
  expect(oldSignal.aborted).toBe(true)
  finishOld(ok(dashboard({ tasks: { total: 7, enabled: 6, disabled: 1 } })))

  await new Promise(resolve => setTimeout(resolve, 20))
  expect(view.root.textContent).not.toContain('共 7 项')
  expect(view.root.textContent).toContain('共 9 项')
})

it('returns a root 401 to login with only the exact root return path', async () => {
  expect(safeReturnPath('/')).toBe('/')
  for (const value of ['/?token=x', '/#fragment', '//external.invalid', 'https://external.invalid/', 1]) {
    expect(safeReturnPath(value)).toBe('/service')
  }

  const fetcher = vi.fn().mockResolvedValue(error(401, 'unauthenticated'))
  const view = await mount('/', fetcher)
  await vi.waitFor(() => expect(view.router.currentRoute.value.name).toBe('login'))
  expect(view.router.currentRoute.value.query.return).toBe('/')
  expect(fetcher).toHaveBeenCalledWith('/api/v1/dashboard', expect.objectContaining({ method: 'GET' }))
})
