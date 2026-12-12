import { afterEach, expect, it, vi } from 'vitest'
import { fetchDashboard, fetchSchedulerSnapshot, isDashboard, isSchedulerSnapshot } from '../../../web/src/dashboard'
import { ApiClient } from '../../../web/src/api'
import { runFixture } from '../fixtures/run-fixture'
import { runStatuses } from '../../../web/src/runs'
import { safeReturnPath } from '../../../web/src/router'

function snapshot() {
  return {
    state: 'ready', revision: 1, last_reload_at: '2026-12-12T00:00:00Z',
    task_count: 1, scheduled_count: 1,
    entries: [{ task_id: `task_${'a'.repeat(32)}`, task_revision: 1, task_name: 'scheduled', cron: '0 8 * * *', next_virtual: '2026-12-12T08:00:00Z', next_real: '2026-12-12T08:00:00Z' }],
    failures: [], timezone: 'UTC+8', panel_offset_seconds: 0, dispatch_enabled: true, dispatches: [],
  }
}

function record() {
  return {
    tasks: { total: 2, enabled: 1, disabled: 1 },
    runs: { total: 1, occupied: 1, by_status: Object.fromEntries(runStatuses.map(status => [status, status === 'running' ? 1 : 0])) },
    recent_runs: [runFixture()], scheduler: snapshot(),
  }
}

afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

it('independently retains only the exact dashboard root for authentication returns', () => {
  expect(safeReturnPath('/')).toBe('/')
  for (const value of ['/?token=synthetic', '/#synthetic', '//other.invalid/', 'https://other.invalid/', '/\\other.invalid/', ['/', '/service'], null]) {
    expect(safeReturnPath(value)).toBe('/service')
  }
})

it('independently accepts exact real snapshots, pending/degraded plans and all eleven zero counters', () => {
  expect(isDashboard(record())).toBe(true)
  const empty = record()
  empty.tasks = { total: 0, enabled: 0, disabled: 0 }
  empty.runs = { total: 0, occupied: 0, by_status: Object.fromEntries(runStatuses.map(status => [status, 0])) }
  empty.recent_runs = []
  empty.scheduler = { ...snapshot(), state: 'pending', revision: 0, task_count: 0, scheduled_count: 0, entries: [], last_reload_at: '0001-01-01T00:00:00Z', dispatch_enabled: false }
  expect(isDashboard(empty)).toBe(true)
  const degraded = { ...snapshot(), state: 'degraded', failures: [{ code: 'source_error', error: 'synthetic fixture' }] }
  expect(isSchedulerSnapshot(degraded)).toBe(true)
  expect(isDashboard({ ...record(), scheduler: degraded })).toBe(true)
})

it.each([
  (value: ReturnType<typeof record>) => { value.tasks.disabled = 2 },
  (value: ReturnType<typeof record>) => { value.tasks.total = -1 },
  (value: ReturnType<typeof record>) => { value.tasks.enabled = 0.5 },
  (value: ReturnType<typeof record>) => { value.runs.occupied = 2 },
  (value: ReturnType<typeof record>) => { value.runs.by_status.running = 0 },
  (value: ReturnType<typeof record>) => { value.runs.by_status.unknown = Number.MAX_SAFE_INTEGER + 1 },
  (value: ReturnType<typeof record>) => { delete value.runs.by_status.queued },
  (value: ReturnType<typeof record>) => { value.runs.by_status.not_a_status = 0 },
  (value: ReturnType<typeof record>) => { value.recent_runs = [] },
  (value: ReturnType<typeof record>) => { value.recent_runs.push(runFixture()) },
  (value: ReturnType<typeof record>) => { value.runs.occupied = 0 },
  (value: ReturnType<typeof record>) => { value.runs.by_status.running = 0; value.runs.by_status.failed = 1 },
])('independently rejects impossible, missing or unsafe dashboard counters %#', mutate => {
  const value = record()
  mutate(value)
  expect(isDashboard(value)).toBe(false)
})

it('rejects missing or unknown envelope fields and untrusted records without changing null evidence', () => {
  const unknown = record()
  unknown.runs.by_status.running = 0
  unknown.runs.by_status.unknown = 1
  unknown.recent_runs = [runFixture({ status: 'unknown', start_at: null, return_code: null, task_id: null })]
  expect(isDashboard(unknown)).toBe(true)
  expect(unknown.recent_runs[0]!.start_at).toBeNull()
  expect(unknown.recent_runs[0]!.return_code).toBeNull()
  expect(isDashboard({ ...record(), maintenance: false })).toBe(false)
  expect(isDashboard({ tasks: record().tasks, runs: record().runs, recent_runs: [] })).toBe(false)
  expect(isDashboard({ ...record(), recent_runs: [runFixture({ id: 'run_bad' })] })).toBe(false)
  expect(isDashboard({ ...record(), recent_runs: Array.from({ length: 11 }, () => runFixture()) })).toBe(false)
})

it.each([
  { ...snapshot(), scheduled_count: 0 },
  { ...snapshot(), task_count: 0 },
  { ...snapshot(), entries: [{ ...snapshot().entries[0], task_revision: 0 }] },
  { ...snapshot(), entries: [{ ...snapshot().entries[0], next_real: 'not-a-date' }] },
  { ...snapshot(), revision: Number.MAX_SAFE_INTEGER + 1 },
  { ...snapshot(), last_reload_at: 'not-a-date' },
  { ...snapshot(), panel_offset_seconds: 9223372037 },
  { ...snapshot(), state: 'success' },
  { ...snapshot(), dispatch_enabled: 'true' },
  { ...snapshot(), failures: [{ code: 'source_error', error: 'x'.repeat(1025) }] },
  { ...snapshot(), dispatches: Array.from({ length: 101 }, () => ({})) },
  { ...snapshot(), invented: 'value' },
])('independently rejects malformed scheduler evidence %#', value => {
  expect(isSchedulerSnapshot(value)).toBe(false)
})

it('does not confuse a valid shared scheduler snapshot with current personal Run counts', () => {
  const value = record()
  value.scheduler.task_count = 10
  expect(isDashboard(value)).toBe(true)
  expect(isSchedulerSnapshot({ ...snapshot(), entries: [{ ...snapshot().entries[0], task_id: 'legacy-id' }] })).toBe(true)
  // Diagnostic IDs are storage data, not proof that an ID is a valid panel link.
  expect(isSchedulerSnapshot({ ...snapshot(), failures: [{ task_id: 'legacy-id', code: 'invalid_cron', error: 'synthetic' }] })).toBe(true)
})

it('rejects duplicate plan entries rather than inflating the scheduled count', () => {
  const value = snapshot()
  value.entries.push({ ...value.entries[0]! })
  value.task_count = value.scheduled_count = 2
  expect(isSchedulerSnapshot(value)).toBe(false)
})

it.each(['2025-02-29T00:00:00Z', '2026-02-30T00:00:00Z', '2026-12-12T24:00:00Z', '2026-12-12T00:00:00+24:00', '2026-12-12T00:00:00'])('rejects impossible or incomplete scheduler dates %s', date => {
  expect(isSchedulerSnapshot({ ...snapshot(), last_reload_at: date })).toBe(false)
  expect(isSchedulerSnapshot({ ...snapshot(), entries: [{ ...snapshot().entries[0], next_real: date }] })).toBe(false)
})

it('accepts nanosecond clock evidence without forcing real and virtual dates to match', () => {
  expect(isSchedulerSnapshot({ ...snapshot(), entries: [{ ...snapshot().entries[0], next_virtual: '2024-02-29T08:00:00.123456789+08:00', next_real: '2024-02-29T00:00:00.123456789Z' }] })).toBe(true)
})

it('independently requires HTTP 200 for both contracted GET responses', async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(Response.json({ ok: true, data: record() }, { status: 201 }))
    .mockResolvedValueOnce(Response.json({ ok: true, data: snapshot() }, { status: 202 }))
  vi.stubGlobal('fetch', fetcher)
  await expect(fetchDashboard(undefined, new ApiClient())).rejects.toMatchObject({ kind: 'read_error', status: 201 })
  await expect(fetchSchedulerSnapshot(undefined, new ApiClient())).rejects.toMatchObject({ kind: 'read_error', status: 202 })
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('cancels an in-flight dashboard read even when its transport ignores abort', async () => {
  let finish: (value: Response) => void = () => { throw new Error('Read was not started') }
  const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const controller = new AbortController()
  const pending = fetchDashboard(controller.signal, new ApiClient())
  const rejected = expect(pending).rejects.toMatchObject({ kind: 'cancelled' })
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledOnce())
  controller.abort()
  await rejected
  finish(Response.json({ ok: true, data: record() }))
  expect(fetcher).toHaveBeenCalledOnce()
})

it('does not let an obsolete dashboard 401 clear a newer client session', async () => {
  let finish: (value: Response) => void = () => { throw new Error('Read was not started') }
  vi.stubGlobal('fetch', vi.fn().mockImplementation(() => new Promise<Response>(resolve => { finish = resolve })))
  const client = new ApiClient()
  client.onUnauthorized = vi.fn()
  const pending = fetchDashboard(undefined, client)
  const rejected = expect(pending).rejects.toMatchObject({ kind: 'unauthenticated', status: 401 })
  client.invalidateSession()
  finish(Response.json({ ok: false, error: { code: 'session_expired', message: 'synthetic' } }, { status: 401 }))
  await rejected
  expect(client.onUnauthorized).not.toHaveBeenCalled()
})
