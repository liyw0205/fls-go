import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { operationFixture } from '../fixtures/operation-fixture'
import { runFixture, runId } from '../fixtures/run-fixture'
import { getOperation, getOperationByRequest, getRun, isRun, isRunPage, isSubmission, listOccupiedRuns, parseTaskRunTarget, readRunChain, reconcileReference, startTaskRun, stopRun, taskRunTarget } from '../../../web/src/runs'
import { isOperation } from '../../../web/src/models'

const taskId = `task_${'a'.repeat(32)}`
const reference = { request_id: 'c'.repeat(32), idempotency_key: '9'.repeat(32) }
const ok = (data: unknown, status = 200, requestId?: string) => Response.json({ ok: true, data, ...(requestId ? { request_id: requestId } : {}) }, { status })

afterEach(() => { vi.unstubAllGlobals(); api.csrf = null })

it('strictly validates all Run fields, unknown values and pages', () => {
  const run = runFixture()
  expect(isRun(run)).toBe(true)
  expect(isRun(runFixture({ task_id: null, start_at: null, end_at: null, return_code: null, log_id: null }))).toBe(true)
  expect(isRun({ ...run, extra: true })).toBe(false)
  expect(isRun({ ...run, status: 'invented' })).toBe(false)
  expect(isRun({ ...run, created_at: 'not-a-date' })).toBe(false)
  expect(isRun(runFixture({ timeout_seconds: null, delay_seconds: null, retry_interval_seconds: null, duration_seconds: 1.123456789 }))).toBe(true)
  for (const stop_reason of ['', 'stop_requested', 'service_shutdown', 'task_timeout'] as const) expect(isRun(runFixture({ stop_reason }))).toBe(true)
  for (const duration_seconds of [-1, Number.NaN, Infinity]) expect(isRun(runFixture({ duration_seconds }))).toBe(false)
  expect(isRun({ ...runFixture(), stop_reason: 'manual' })).toBe(false)
  expect(isRun(runFixture({ task_id: 'a'.repeat(32) }))).toBe(true)
  const legacy = runFixture({ legacy_source_id: 'old-history-id', command: '', status: 'unknown', slot_released: true,
    log_id: null, timeout_seconds: null, delay_seconds: null, retry_interval_seconds: null })
  expect(isRun(legacy)).toBe(true)
  expect(isRun({ ...legacy, legacy_source_id: '' })).toBe(false)
  expect(isRun({ ...legacy, legacy_source_id: null })).toBe(false)
  expect(isRun({ ...legacy, slot_released: false })).toBe(false)
  expect(isRun({ ...legacy, status: 'running' })).toBe(false)
  expect(isRun({ ...legacy, log_id: `log_${'a'.repeat(32)}` })).toBe(true)
  expect(isRun({ ...legacy, log_id: '../outside.log' })).toBe(false)
  expect(isRun({ ...legacy, retry_run_id: runId })).toBe(false)
  expect(isRun({ ...legacy, delay_seconds: 1 })).toBe(false)
  expect(isRun(runFixture({ command: '' }))).toBe(false)
  expect(isRunPage({ items: [run], page: 1, page_size: 20, total: 1 })).toBe(true)
  expect(isRunPage({ items: [run], page: 1, page_size: 20, total: 1, extra: true })).toBe(false)
})

it('encodes only approved task and Run IDs in persistent targets and reads legacy targets', () => {
  expect(taskRunTarget('tasks.run', taskId)).toBe(`tasks.run.${taskId}`)
  expect(parseTaskRunTarget(`tasks.run.${taskId}`)).toEqual({ kind: 'tasks.run', id: taskId })
  expect(parseTaskRunTarget(`tasks.stop.${runId}`)).toEqual({ kind: 'tasks.stop', id: runId })
  expect(parseTaskRunTarget('tasks.run')).toEqual({ kind: 'tasks.run', id: null })
  expect(parseTaskRunTarget(`tasks.stop.${taskId}`)).toBeNull()
  expect(parseTaskRunTarget(`tasks.run.${runId}`)).toBeNull()
  expect(parseTaskRunTarget(`tasks.run.${'a'.repeat(32)}`)).toEqual({ kind: 'tasks.run', id: 'a'.repeat(32) })
  expect(() => taskRunTarget('tasks.stop', taskId)).toThrow()
})

it('rejects a wrong Run, operation or request identity before returning a read', async () => {
  const wrong = runFixture({ id: `run_${'d'.repeat(32)}` })
  const operation = operationFixture({ id: `op_${'d'.repeat(32)}`, request_id: 'd'.repeat(32) })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok(wrong)).mockResolvedValueOnce(ok(operation)).mockResolvedValueOnce(ok(operation)))
  await expect(getRun(runId)).rejects.toMatchObject({ kind: 'read_error' })
  await expect(getOperation(`op_${'c'.repeat(32)}`)).rejects.toMatchObject({ kind: 'read_error' })
  await expect(getOperationByRequest(reference.request_id)).rejects.toMatchObject({ kind: 'read_error' })
})

it('keeps a 202 with a different original request or task identity unknown', async () => {
  const run = runFixture()
  const operation = operationFixture({ request_id: 'd'.repeat(32), kind: 'tasks.run', resource_type: 'run', resource_id: run.id })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ run, operation }, 202, reference.request_id)))
  await expect(startTaskRun(taskId, 1, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
  const wrongTask = runFixture({ task_id: `task_${'d'.repeat(32)}` })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok({ run: wrongTask, operation: { ...operation, request_id: reference.request_id } }, 202, reference.request_id)))
  await expect(startTaskRun(taskId, 1, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
})

it.each(['duplicate', 'released', 'short', 'total'] as const)('rejects %s occupied pagination instead of silently treating it as complete', async failure => {
  const items = Array.from({ length: 20 }, (_, index) => runFixture({ id: `run_${index.toString(16).padStart(32, '0')}` }))
  const fetcher = vi.fn().mockImplementation((url: string) => {
    if (url.includes('page=1&')) {
      if (failure === 'duplicate') items[1] = items[0]!
      if (failure === 'released') items[0] = { ...items[0]!, slot_released: true }
      if (failure === 'short') items.pop()
      return ok({ items, page: 1, page_size: 20, total: 21 })
    }
    return ok({ items: [runFixture({ id: `run_${'f'.repeat(32)}` })], page: 2, page_size: 20, total: failure === 'total' ? 22 : 21 })
  })
  vi.stubGlobal('fetch', fetcher)
  await expect(listOccupiedRuns()).rejects.toMatchObject({ kind: 'read_error' })
})

it('follows a real-shaped retry chain and retains its original operation', async () => {
  const nextId = `run_${'d'.repeat(32)}`
  const first = runFixture({ status: 'failed', slot_released: true, retry_run_id: nextId })
  const next = runFixture({ id: nextId, source: 'retry', status: 'retry_wait', retry_of: first.id, retry_attempt: 1 })
  const operation = operationFixture({ request_id: reference.request_id, kind: 'tasks.run', resource_type: 'run', resource_id: first.id, state: 'failed' })
  vi.stubGlobal('fetch', vi.fn().mockImplementation((url: string) => ok(url.includes('operations/') ? operation : url.endsWith(nextId) ? next : first)))
  const value = await reconcileReference({ ...reference, target: taskRunTarget('tasks.run', taskId), status: 'failed' })
  expect(value.operation.id).toBe(operation.id)
  expect(value.runs.map(run => run.id)).toEqual([first.id, nextId])
  expect(value.run.id).toBe(nextId)
  expect(value.runs[0]!.status).toBe('failed')
})

it('rejects a retry with different parent or task identity', async () => {
  const nextId = `run_${'d'.repeat(32)}`
  const first = runFixture({ retry_run_id: nextId })
  const next = runFixture({ id: nextId, source: 'retry', retry_of: `run_${'e'.repeat(32)}` })
  vi.stubGlobal('fetch', vi.fn().mockImplementation((url: string) => ok(url.endsWith(nextId) ? next : first)))
  await expect(readRunChain(first.id)).rejects.toMatchObject({ kind: 'read_error' })
  vi.stubGlobal('fetch', vi.fn().mockImplementation((url: string) => ok(url.endsWith(nextId) ? { ...next, retry_of: first.id, task_id: `task_${'e'.repeat(32)}` } : first)))
  await expect(readRunChain(first.id)).rejects.toMatchObject({ kind: 'read_error' })
})

it('rejects a seventh retry-chain member before fetching beyond six attempts', async () => {
  const ids = Array.from({ length: 7 }, (_, index) => `run_${index.toString(16).padStart(32, '0')}`)
  const fetcher = vi.fn().mockImplementation((url: string) => {
    const index = ids.findIndex(id => url.endsWith(id))
    return ok(runFixture({ id: ids[index]!, source: index ? 'retry' : 'manual', retry_attempt: Math.min(5, index), retry_of: index ? ids[index - 1]! : null, retry_run_id: ids[index + 1] ?? null }))
  })
  vi.stubGlobal('fetch', fetcher)
  await expect(readRunChain(ids[0]!)).rejects.toMatchObject({ kind: 'read_error' })
  expect(fetcher).toHaveBeenCalledTimes(6)
})

it('cancels only a read without issuing a business request', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const controller = new AbortController()
  controller.abort()
  await expect(getRun(runId, controller.signal)).rejects.toMatchObject({ kind: 'cancelled' })
  expect(fetcher).not.toHaveBeenCalled()
})

it('follows total across run pages and uses a bounded page size', async () => {
  const first = Array.from({ length: 20 }, (_, index) => runFixture({ id: `run_${index.toString(16).padStart(32, '0')}` }))
  const last = runFixture({ id: `run_${'f'.repeat(32)}` })
  const fetcher = vi.fn().mockImplementation(async (input: RequestInfo | URL) => {
    const url = String(input)
    return ok(url.includes('page=1&') ? { items: first, page: 1, page_size: 20, total: 21 } : { items: [last], page: 2, page_size: 20, total: 21 })
  })
  vi.stubGlobal('fetch', fetcher)
  const values = await listOccupiedRuns()
  expect(values).toHaveLength(21)
  expect(fetcher).toHaveBeenCalledTimes(2)
  expect(String(fetcher.mock.calls[0]![0])).toContain('page_size=20')
})

it('sends strict start and stop bodies and validates the 202 submission', async () => {
  const run = runFixture({ slot_released: true, status: 'success', return_code: 0 })
  const startOperation = operationFixture({ request_id: reference.request_id, kind: 'tasks.run', resource_type: 'run', resource_id: run.id, state: 'accepted' })
  const stopOperation = operationFixture({ request_id: reference.request_id, kind: 'tasks.stop', resource_type: 'run', resource_id: run.id, state: 'accepted' })
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok({ operation: startOperation, run }, 202, reference.request_id))
    .mockResolvedValueOnce(ok({ operation: stopOperation, run }, 202, reference.request_id))
  vi.stubGlobal('fetch', fetcher)
  await startTaskRun(taskId, 3, reference)
  await stopRun(runId, reference)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ revision: 3 })
  expect(JSON.parse(fetcher.mock.calls[1]![1].body)).toEqual({})
})

it('rejects a naked operation or a malformed 202 response', async () => {
  const run = runFixture()
  const operation = operationFixture({ request_id: reference.request_id, kind: 'tasks.run', resource_type: 'run', resource_id: run.id })
  expect(isOperation(operation)).toBe(true)
  expect(isSubmission({ operation, run }, 202, 'tasks.run')).toBe(true)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok(operation, 202, reference.request_id)))
  await expect(startTaskRun(taskId, 1, reference)).rejects.toMatchObject({ kind: 'unknown' })
})
