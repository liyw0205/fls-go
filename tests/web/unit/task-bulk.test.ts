import { afterEach, expect, it, vi } from 'vitest'
import { api, ApiError, type RequestRef } from '../../../web/src/api'
import { taskFixture } from '../fixtures/task-fixture'
import {
  isTaskBulkAction, isTaskBulkPreview, isTaskBulkSubmission, previewTaskBulk, submitTaskBulk,
  isTaskBulkResult, validTaskBulkTargets, type TaskBulkPreview,
} from '../../../web/src/task-bulk'

const date = '2026-12-12T00:00:00Z'
const task = taskFixture()
const reference: RequestRef = { request_id: '1'.repeat(32), idempotency_key: '2'.repeat(32) }
const preview: TaskBulkPreview = {
  kind: 'tasks.bulk', items: [{ id: task.id, name: task.name, revision: task.revision, can_apply: true }], effects: { action: 'disable', total: 1 },
  intent_hash: 'a'.repeat(64), confirmation_token: '3'.repeat(32) + '.' + '4'.repeat(64), expires_at: '2099-01-01T00:00:00Z',
}
const operation = {
  id: `op_${'a'.repeat(32)}`, request_id: reference.request_id, kind: 'tasks.bulk', resource_type: 'task_batch', resource_id: `job_${'b'.repeat(32)}`,
  intent_hash: 'c'.repeat(64), state: 'accepted', code: '', message: '', result: {}, version: 'd'.repeat(64), created_at: date, updated_at: date,
  events: [{ seq: 1, phase: 'queue', state: 'accepted', code: '', message: '', created_at: date }],
}
const job = {
  id: `job_${'b'.repeat(32)}`, kind: 'tasks.bulk', operation_id: operation.id, status: 'queued', resource_type: 'task_batch', resource_id: null,
  progress: null, result: {}, code: '', message: '', cancel_requested: false, version: 'e'.repeat(64), created_at: date, updated_at: date,
}
const ok = (data: unknown, status = 200) => Response.json({ ok: true, request_id: reference.request_id, data }, { status })

afterEach(() => { api.csrf = null; vi.unstubAllGlobals(); vi.restoreAllMocks() })

it('limits the action set and requires unique, bounded task snapshots', () => {
  expect(isTaskBulkAction('delete')).toBe(true)
  expect(isTaskBulkAction('run')).toBe(false)
  expect(validTaskBulkTargets([task])).toBe(true)
  expect(validTaskBulkTargets([taskFixture({ id: 'a'.repeat(32) })])).toBe(true)
  expect(validTaskBulkTargets([taskFixture({ id: 'A'.repeat(32) })])).toBe(false)
  expect(validTaskBulkTargets([])).toBe(false)
  expect(validTaskBulkTargets(Array.from({ length: 101 }, (_, index) => taskFixture({ id: `task_${String(index).padStart(32, '0')}` })))).toBe(false)
  expect(validTaskBulkTargets([task, task])).toBe(false)
})

it('rejects preview token expiry, extra or reordered items, duplicates and malformed partial items', () => {
  expect(isTaskBulkPreview(preview, [task])).toBe(true)
  expect(isTaskBulkPreview({ ...preview, confirmation_token: 'malformed' }, [task])).toBe(false)
  expect(isTaskBulkPreview({ ...preview, items: [...preview.items, preview.items[0]] }, [task])).toBe(false)
  expect(isTaskBulkPreview({ ...preview, items: [{ ...preview.items[0], id: `task_${'f'.repeat(32)}` }] }, [task])).toBe(false)
  expect(isTaskBulkPreview({ ...preview, items: [{ ...preview.items[0], can_apply: false }] }, [task])).toBe(false)
  expect(isTaskBulkPreview({ ...preview, expires_at: 'invalid' }, [task])).toBe(false)
  expect(isTaskBulkPreview({ ...preview, extra: true }, [task])).toBe(false)
})

it('previews with the exact selection and action without sending a business request identity', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok(preview))
  vi.stubGlobal('fetch', fetcher)
  api.csrf = 'f'.repeat(64)
  await expect(previewTaskBulk('disable', [task])).resolves.toEqual(preview)
  const [url, options] = fetcher.mock.calls[0]!
  expect(url).toBe('/api/v1/operations/preview')
  expect(options.method).toBe('POST')
  expect((options.headers as Headers).get('X-Request-ID')).toBeNull()
  expect((options.headers as Headers).get('X-CSRF-Token')).toBe(api.csrf)
  expect(JSON.parse(options.body as string)).toEqual({ kind: 'tasks.bulk', targets: [task.id], revisions: { [task.id]: task.revision }, options: { action: 'disable' } })
  fetcher.mockResolvedValueOnce(ok({ ...preview, items: [] }))
  await expect(previewTaskBulk('disable', [task])).rejects.toMatchObject({ kind: 'read_error' })
  await expect(previewTaskBulk('run' as never, [task])).rejects.toBeInstanceOf(ApiError)
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('accepts only the original request receipt and its queued task-batch job', () => {
  const value = { operation, job }
  expect(isTaskBulkSubmission(value, 202, reference)).toBe(true)
  expect(isTaskBulkSubmission(value, 200, reference)).toBe(false)
  expect(isTaskBulkSubmission({ operation: { ...operation, request_id: '9'.repeat(32) }, job }, 202, reference)).toBe(false)
  expect(isTaskBulkSubmission({ operation, job: { ...job, operation_id: `op_${'f'.repeat(32)}` } }, 202, reference)).toBe(false)
  expect(isTaskBulkSubmission({ operation, job: { ...job, resource_type: 'task' } }, 202, reference)).toBe(false)
})

it('validates bounded per-item job results before rendering receipts', () => {
  const result = {
    items: [{ id: task.id, state: 'succeeded', request_id: '5'.repeat(32), operation_id: `op_${'6'.repeat(32)}` }],
    total: 1, applied: 1, failed: 0, cancelled: false, unprocessed: 0,
  }
  expect(isTaskBulkResult(result)).toBe(true)
  expect(isTaskBulkResult({ ...result, items: [{ ...result.items[0], operation_id: 'not-an-operation' }] })).toBe(false)
  expect(isTaskBulkResult({ ...result, applied: 0 })).toBe(false)
  expect(isTaskBulkResult({ ...result, items: [{ ...result.items[0], secret: 'must-not-render' }] })).toBe(false)
})

it('accepts the not-applied result produced by original-transaction reconciliation', () => {
  const result = {
    items: [{ id: task.id, state: 'failed', request_id: '5'.repeat(32), code: 'not_applied' }],
    total: 1, applied: 0, failed: 1, cancelled: false, unprocessed: 0,
  }
  expect(isTaskBulkResult(result)).toBe(true)
  expect(isTaskBulkResult({ ...result, items: [{ ...result.items[0], code: 'unrecognized_code' }] })).toBe(false)
})

it('reads collection-conflict receipts and exposes the implemented membership actions', () => {
  const result = {
    items: [{ id: task.id, state: 'failed', request_id: '5'.repeat(32), code: 'collection_conflict' }],
    total: 1, applied: 0, failed: 1, cancelled: false, unprocessed: 0,
  }
  expect(isTaskBulkResult(result)).toBe(true)
  expect(isTaskBulkAction('move')).toBe(true)
  expect(isTaskBulkAction('remove')).toBe(true)
})

it.each(['move', 'remove'] as const)('binds %s previews and submissions to a required collection target', async action => {
  const collectionID = `collection_${'a'.repeat(32)}`
  const value = { ...preview, effects: { action, total: 1, collection_id: collectionID, tasks_retained: true, runs_retained: true } }
  const fetcher = vi.fn().mockResolvedValueOnce(ok(value)).mockResolvedValueOnce(ok({ operation, job }, 202))
  vi.stubGlobal('fetch', fetcher)
  await expect(previewTaskBulk(action, [task])).rejects.toMatchObject({ kind: 'invalid_request' })
  await previewTaskBulk(action, [task], undefined, collectionID)
  await submitTaskBulk(action, [task], value.confirmation_token, reference, collectionID)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body).options.collection_id).toBe(collectionID)
  expect(JSON.parse(fetcher.mock.calls[1]![1].body).collection_id).toBe(collectionID)
  expect(isTaskBulkPreview(value, [task], action, `collection_${'b'.repeat(32)}`)).toBe(false)
  expect(isTaskBulkPreview({ ...value, effects: { ...value.effects, action: 'delete' } }, [task], action, collectionID)).toBe(false)
})

it('submits exactly once with the saved request reference and rejects a malformed acknowledgement as unknown', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ operation, job }, 202))
  vi.stubGlobal('fetch', fetcher)
  const result = await submitTaskBulk('disable', [task], preview.confirmation_token, reference)
  expect(result.job.id).toBe(job.id)
  const [url, options] = fetcher.mock.calls[0]!
  expect(url).toBe('/api/v1/tasks/bulk')
  expect((options.headers as Headers).get('X-Request-ID')).toBe(reference.request_id)
  expect((options.headers as Headers).get('Idempotency-Key')).toBe(reference.idempotency_key)
  expect(JSON.parse(options.body as string)).toEqual({ action: 'disable', items: [{ id: task.id, revision: task.revision }], confirmation_token: preview.confirmation_token })
  fetcher.mockResolvedValueOnce(ok({ operation: { ...operation, request_id: '9'.repeat(32) }, job }, 202))
  await expect(submitTaskBulk('disable', [task], preview.confirmation_token, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
  expect(fetcher).toHaveBeenCalledTimes(2)
})
