import { afterEach, expect, it, vi } from 'vitest'
import { ApiClient } from '../../../web/src/api'
import {
  fetchDashboard,
  fetchSchedulerSnapshot,
  isDashboard,
  isSchedulerSnapshot,
  type Dashboard,
  type SchedulerSnapshot,
} from '../../../web/src/dashboard'
import { runStatuses } from '../../../web/src/runs'
import { runFixture } from '../fixtures/run-fixture'

function scheduler(): SchedulerSnapshot {
  return {
    state: 'ready',
    revision: 1,
    last_reload_at: '2026-12-12T00:00:00.123456789Z',
    task_count: 1,
    scheduled_count: 1,
    entries: [{
      task_id: `task_${'a'.repeat(32)}`,
      task_revision: 1,
      task_name: 'scheduled',
      cron: '0 8 * * *',
      next_virtual: '2026-12-12T08:00:00Z',
      next_real: '2026-12-12T08:00:00+08:00',
    }],
    failures: [],
    timezone: 'UTC+8',
    panel_offset_seconds: 0,
    dispatch_enabled: true,
    dispatches: [],
  }
}

function dashboard(): Dashboard {
  return {
    tasks: { total: 2, enabled: 1, disabled: 1 },
    runs: {
      total: 1,
      occupied: 1,
      by_status: Object.fromEntries(runStatuses.map(status => [status, status === 'running' ? 1 : 0])) as Dashboard['runs']['by_status'],
    },
    recent_runs: [runFixture({ status: 'running', slot_released: false })],
    scheduler: scheduler(),
  }
}

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('accepts exact dashboard evidence and preserves unknown Run fields', () => {
  const value = dashboard()
  expect(isDashboard(value)).toBe(true)
  expect(value.recent_runs[0]!.status).toBe('running')
  expect(isDashboard({ ...value, maintenance: false })).toBe(false)
})

it('accepts the zero dashboard and the Go RFC3339Nano zero time', () => {
  const value = dashboard()
  value.tasks = { total: 0, enabled: 0, disabled: 0 }
  value.runs = {
    total: 0,
    occupied: 0,
    by_status: Object.fromEntries(runStatuses.map(status => [status, 0])) as Dashboard['runs']['by_status'],
  }
  value.recent_runs = []
  value.scheduler = {
    ...scheduler(),
    state: 'pending',
    revision: 0,
    last_reload_at: '0001-01-01T00:00:00Z',
    task_count: 0,
    scheduled_count: 0,
    entries: [],
    dispatch_enabled: false,
  }
  expect(isDashboard(value)).toBe(true)
})

it.each([
  (value: Dashboard) => { value.tasks.disabled = 2 },
  (value: Dashboard) => { value.tasks.enabled = -1 },
  (value: Dashboard) => { value.runs.occupied = 2 },
  (value: Dashboard) => { value.runs.by_status.running = 0 },
  (value: Dashboard) => { delete (value.runs.by_status as Partial<Dashboard['runs']['by_status']>).queued },
  (value: Dashboard) => { (value.runs.by_status as Record<string, number>).invented = 0 },
  (value: Dashboard) => { value.recent_runs = [] },
  (value: Dashboard) => { value.recent_runs.push(runFixture()) },
  (value: Dashboard) => { value.runs.occupied = 0 },
  (value: Dashboard) => { value.runs.by_status.running = 0; value.runs.by_status.failed = 1 },
])('rejects impossible dashboard counters and recent evidence %#', mutate => {
  const value = dashboard()
  mutate(value)
  expect(isDashboard(value)).toBe(false)
})

it('rejects duplicate recent Run IDs and a missing dashboard key', () => {
  const value = dashboard()
  value.runs.total = 2
  value.runs.by_status.running = 2
  value.runs.occupied = 2
  value.recent_runs.push(runFixture({ status: 'running', slot_released: false }))
  expect(isDashboard(value)).toBe(false)
  expect(isDashboard({ tasks: value.tasks, runs: value.runs, recent_runs: [] })).toBe(false)
})

it('accepts legacy diagnostic IDs and degraded plans without comparing scheduler counts to personal Runs', () => {
  const value = dashboard()
  value.scheduler.state = 'degraded'
  value.scheduler.task_count = 100
  value.scheduler.failures = [{ task_id: 'legacy-id', task_name: 'legacy', code: 'invalid_cron', error: 'synthetic' }]
  value.scheduler.entries[0]!.task_id = 'legacy-task-id'
  expect(isDashboard(value)).toBe(true)
})

it.each([
  (value: SchedulerSnapshot) => { value.scheduled_count = 0 },
  (value: SchedulerSnapshot) => { value.task_count = 0 },
  (value: SchedulerSnapshot) => { value.entries[0]!.task_revision = 0 },
  (value: SchedulerSnapshot) => { value.entries[0]!.next_real = '2026-02-30T00:00:00Z' },
  (value: SchedulerSnapshot) => { value.last_reload_at = 'not-a-date' },
  (value: SchedulerSnapshot) => { value.revision = Number.MAX_SAFE_INTEGER + 1 },
  (value: SchedulerSnapshot) => { value.panel_offset_seconds = 9223372037 },
  (value: SchedulerSnapshot) => { value.state = 'success' as SchedulerSnapshot['state'] },
  (value: SchedulerSnapshot) => { value.dispatch_enabled = 'true' as unknown as boolean },
  (value: SchedulerSnapshot) => { value.timezone = '' },
  (value: SchedulerSnapshot) => { value.failures = [{ code: 'x'.repeat(65), error: 'synthetic' }] },
  (value: SchedulerSnapshot) => { value.failures = [{ code: 'source_error', error: 'x'.repeat(1025) }] },
  (value: SchedulerSnapshot) => { value.dispatches = Array.from({ length: 101 }, () => ({}) as never) },
  (value: SchedulerSnapshot) => { (value as SchedulerSnapshot & { invented: string }).invented = 'value' },
])('rejects malformed scheduler evidence %#', mutate => {
  const value = scheduler()
  mutate(value)
  expect(isSchedulerSnapshot(value)).toBe(false)
})

it('enforces dispatch state and accepted identity evidence', () => {
  const accepted = {
    task_id: 'legacy-task',
    scheduled_at: '2026-12-12T00:00:00Z',
    scheduled_virtual_at: '2026-12-12T00:00:00Z',
    attempted_at: '2026-12-12T00:00:01Z',
    state: 'accepted' as const,
    code: '' as const,
    run_id: `run_${'b'.repeat(32)}`,
    operation_id: `op_${'c'.repeat(32)}`,
  }
  const value = scheduler()
  value.dispatches = [accepted]
  expect(isSchedulerSnapshot(value)).toBe(true)
  expect(isSchedulerSnapshot({ ...value, dispatches: [{ ...accepted, run_id: '' }] })).toBe(false)
  expect(isSchedulerSnapshot({ ...value, dispatches: [{ ...accepted, state: 'skipped' }] })).toBe(false)
  expect(isSchedulerSnapshot({ ...value, dispatches: [{ ...accepted, code: 'invented' }] })).toBe(false)
})

it('GETs dashboard and scheduler through the read-only client once each', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(Response.json({ ok: true, data: dashboard() }))
    .mockResolvedValueOnce(Response.json({ ok: true, data: scheduler() }))
  vi.stubGlobal('fetch', fetcher)
  const client = new ApiClient()

  await expect(fetchDashboard(undefined, client)).resolves.toEqual(dashboard())
  await expect(fetchSchedulerSnapshot(undefined, client)).resolves.toEqual(scheduler())

  expect(fetcher.mock.calls.map(call => call[0])).toEqual(['/api/v1/dashboard', '/api/v1/scheduler'])
  for (const call of fetcher.mock.calls) {
    expect(call[1]).toMatchObject({ cache: 'no-store', method: 'GET', redirect: 'error' })
  }
})

it('rejects invalid successful payloads instead of retrying them', async () => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, data: { tasks: {} } }))
  vi.stubGlobal('fetch', fetcher)
  await expect(fetchDashboard(undefined, new ApiClient())).rejects.toMatchObject({ kind: 'read_error' })
  expect(fetcher).toHaveBeenCalledOnce()
})

it('cancels dashboard and scheduler reads before transport', async () => {
  const controller = new AbortController()
  controller.abort()
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const client = new ApiClient()
  await expect(fetchDashboard(controller.signal, client)).rejects.toMatchObject({ kind: 'cancelled' })
  await expect(fetchSchedulerSnapshot(controller.signal, client)).rejects.toMatchObject({ kind: 'cancelled' })
  expect(fetcher).not.toHaveBeenCalled()
})

it.each([
  ['dashboard', fetchDashboard],
  ['scheduler', fetchSchedulerSnapshot],
] as const)('classifies a %s 503 as busy without retrying', async (path, read) => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({
    ok: false,
    error: { code: 'storage_busy', message: 'synthetic private detail' },
  }, { status: 503 }))
  vi.stubGlobal('fetch', fetcher)
  await expect(read(undefined, new ApiClient())).rejects.toMatchObject({ kind: 'busy', status: 503 })
  expect(fetcher).toHaveBeenCalledOnce()
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/${path}`)
})
