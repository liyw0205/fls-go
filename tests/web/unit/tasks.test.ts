import { afterEach, expect, it, vi } from 'vitest'
import { ApiError, newRequestRef, type RequestRef } from '../../../web/src/api'
import {
  createTask, defaultTaskInput, getTask, isTask, isTaskPage, listTasks, taskInputFrom, taskWriteFromReceipt, updateTask,
  type TaskInput, type TaskPage,
} from '../../../web/src/models'
import { taskFixture, receiptFixture } from '../fixtures/task-fixture'

const taskId = `task_${'a'.repeat(32)}`
const otherId = `task_${'b'.repeat(32)}`
const requestId = 'c'.repeat(32)

const ok = (data: unknown, status = 200, id = requestId) => Response.json({ ok: true, request_id: id, data }, { status })
const encoded = (value: string) => new TextEncoder().encode(value).byteLength
const reference = (): RequestRef => ({ request_id: requestId, idempotency_key: '9'.repeat(32) })
const input = (overrides: Partial<TaskInput> = {}): TaskInput => ({ ...defaultTaskInput(), name: '任务', command: 'echo ok', ...overrides })

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

it('accepts multiline command and remark but enforces UTF-8 byte limits and NUL only', () => {
  expect(isTask(taskFixture())).toBe(true)
  expect(isTask(taskFixture({ id: 'a'.repeat(32) }))).toBe(true)
  expect(isTask(taskFixture({ id: 'A'.repeat(32) }))).toBe(false)
  expect(isTask(taskFixture({ remark: 'x'.repeat(2000) }))).toBe(true)
  expect(isTask(taskFixture({ remark: '汉'.repeat(667) }))).toBe(false) // 2001 bytes
  expect(isTask(taskFixture({ name: '汉'.repeat(67) }))).toBe(false) // 201 bytes
  expect(isTask(taskFixture({ name: '汉'.repeat(66) }))).toBe(true) // 198 bytes
  expect(isTask(taskFixture({ command: 'a'.repeat(65535) + '\n' }))).toBe(true)
  expect(isTask(taskFixture({ command: 'a'.repeat(65536) + '\n' }))).toBe(false)
  expect(isTask(taskFixture({ name: 'bad\u0000name' }))).toBe(false)
  expect(isTask(taskFixture({ remark: 'bad\u0000remark' }))).toBe(false)
  expect(isTask(taskFixture({ command: 'bad\u0000command' }))).toBe(false)
  expect(isTask(taskFixture({ command: '' }))).toBe(false)
  expect(isTask(taskFixture({ remark: '' }))).toBe(true)
})

it('validates bounded cron fields and rejects unknown or secret task fields', () => {
  for (const path of ['/etc/passwd', '../up', 'a/../b', './a', 'a//b', 'a\\b', 'C:x', 'x'.repeat(1001)]) {
    expect(isTask(taskFixture({ config_path: path }))).toBe(false)
  }
  expect(isTask(taskFixture({ config_path: null }))).toBe(true)
  expect(isTask(taskFixture({ cron: '0 * * * *' }))).toBe(true)
  expect(isTask(taskFixture({ cron: 'x'.repeat(301) }))).toBe(false)
  expect(isTask(taskFixture({ cron: '0\n8 * * *' }))).toBe(false)
  expect(isTask({ ...taskFixture(), env: { SECRET: 'plaintext' } })).toBe(false)
  expect(isTask({ ...taskFixture(), confirmation_token: 'token' })).toBe(false)
})

it('validates pagination totals and task page bounds', () => {
  const page: TaskPage = { items: [taskFixture()], page: 1, page_size: 20, total: 1 }
  expect(isTaskPage(page)).toBe(true)
  expect(isTaskPage({ ...page, page: 0 })).toBe(false)
  expect(isTaskPage({ ...page, page_size: 101 })).toBe(false)
  expect(isTaskPage({ ...page, extra: true })).toBe(false)
  expect(isTaskPage({ ...page, items: [taskFixture(), taskFixture()] })).toBe(false)
  expect(isTaskPage({ ...page, items: [taskFixture(), taskFixture({ id: otherId })], total: 2 })).toBe(true)
  expect(isTaskPage({ ...page, items: [taskFixture({ revision: 0 })] })).toBe(false)
})

it('converts only a strict bare succeeded receipt and rejects wrapped or mismatched bodies', () => {
  const ref = reference()
  const task = taskFixture()
  const receipt = receiptFixture(ref, task)
  expect(taskWriteFromReceipt(receipt, 201, ref, 'create')).toMatchObject({ request_id: requestId, task, scheduler_pending: true })
  expect(taskWriteFromReceipt({ request_id: requestId, receipt, task, scheduler_pending: true }, 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt(receipt, 200, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt(receipt, 201, ref, 'update')).toBeNull()
  expect(taskWriteFromReceipt(receiptFixture(ref, task, { request_id: '8'.repeat(32) }), 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt(receiptFixture(ref, task, { kind: 'tasks.update' }), 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt(receiptFixture(ref, task, { resource_type: 'job' }), 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt(receiptFixture(ref, task, { resource_id: otherId }), 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt(receiptFixture(ref, task, { state: 'unknown' }), 201, ref, 'create')).toBeNull()
  const result = receipt.result as Record<string, unknown>
  expect(taskWriteFromReceipt({ ...receipt, result: { ...result, saved: false } }, 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt({ ...receipt, result: { ...result, saved: 'true' } }, 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt({ ...receipt, result: { ...result, scheduler_apply: { state: 'not_available', code: 'other' } } }, 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt({ ...receipt, result: { ...result, scheduler_apply: undefined } }, 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt({ ...receipt, result: { ...result, task: { ...task, id: otherId } } }, 201, ref, 'create')).toBeNull()
  expect(taskWriteFromReceipt({ ...receipt, result: { ...result, extra: 'secret' } }, 201, ref, 'create')).toBeNull()
})

it('POSTs the real Input body with request identity and validates the bare receipt', async () => {
  const ref = reference()
  const task = taskFixture({ revision: 1, cron: '0 8 * * 0' })
  const fetcher = vi.fn().mockResolvedValue(ok(receiptFixture(ref, task), 201, ref.request_id))
  vi.stubGlobal('fetch', fetcher)
  const value = input({ cron: '0 8 * * 0' })
  const result = await createTask(value, ref)
  const [url, options] = fetcher.mock.calls[0]!
  expect(url).toBe('/api/v1/tasks')
  expect(options.method).toBe('POST')
  const headers = options.headers as Headers
  expect(headers.get('X-Request-ID')).toBe(ref.request_id)
  expect(headers.get('Idempotency-Key')).toBe(ref.idempotency_key)
  expect(JSON.parse(options.body as string)).toEqual(value)
  expect(JSON.parse(options.body as string)).not.toHaveProperty('env')
  expect(result.task.id).toBe(taskId)
})

it('accepts pending scheduler application without mistaking a saved task for a completed reload', () => {
  const ref = reference()
  const receipt = receiptFixture(ref, taskFixture({ cron: '*/2 * * * * *' }))
  const result = receipt.result as Record<string, unknown>
  const pending = { ...receipt, result: { ...result, scheduler_apply: { state: 'pending', code: 'scheduler_pending' } } }
  expect(taskWriteFromReceipt(pending, 201, ref, 'create')).toMatchObject({ scheduler_pending: true })
  for (const state of ['ready', 'failed', 'accepted']) {
    expect(taskWriteFromReceipt({ ...pending, result: { ...pending.result, scheduler_apply: { state, code: 'scheduler_pending' } } }, 201, ref, 'create')).toBeNull()
  }
})

it('PUTs the revision with preserved advanced fields and rejects a wrapped success body as unknown', async () => {
  const ref = reference()
  const task = taskFixture({ revision: 4, collection_id: 'collection-1', proxy_id: 'proxy-1', env_set: { API_KEY: true }, notify: { mode: 'default', ids: [] }, random_delay: { mode: 'custom', seconds: 5 }, retry: { attempts: 2, interval_seconds: 30 } })
  const receipt = receiptFixture(ref, task, { kind: 'tasks.update', resource_id: task.id })
  const fetcher = vi.fn().mockResolvedValueOnce(ok(receipt, 200, ref.request_id))
  vi.stubGlobal('fetch', fetcher)
  const value: TaskInput = { ...defaultTaskInput(), name: 'x', command: 'echo', collection_id: 'collection-1', proxy_id: 'proxy-1', notify: { mode: 'default', ids: [] }, random_delay: { mode: 'custom', seconds: 5 }, retry: { attempts: 2, interval_seconds: 30 } }
  await updateTask(taskId, 4, value, ref)
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/tasks/${taskId}`)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body as string)).toEqual({ ...value, revision: 4 })

  fetcher.mockResolvedValueOnce(ok({ request_id: ref.request_id, receipt, task, scheduler_pending: true }, 200, ref.request_id))
  await expect(updateTask(taskId, 4, value, ref)).rejects.toMatchObject({ kind: 'unknown', reference: ref })
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('does not dispatch invalid input and enforces search byte limits', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(createTask(input({ name: '' }), reference())).rejects.toBeInstanceOf(ApiError)
  await expect(createTask(input({ name: '汉'.repeat(67) }), reference())).rejects.toBeInstanceOf(ApiError)
  expect(fetcher).not.toHaveBeenCalled()
  await expect(listTasks({ q: '汉'.repeat(67), enabled: '', page: 1, pageSize: 20 })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
  fetcher.mockResolvedValue(ok(receiptFixture(reference()), 201, reference().request_id))
  await expect(createTask(input({ command: 'line\nnext' }), reference())).resolves.toBeDefined()
  expect(fetcher).toHaveBeenCalledOnce()
})

it('lists with the contracted query and verifies the echoed page', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ items: [taskFixture()], page: 2, page_size: 10, total: 11 }))
  vi.stubGlobal('fetch', fetcher)
  const page = await listTasks({ q: '  同步 ', enabled: 'true', page: 2, pageSize: 10 })
  expect(fetcher.mock.calls[0]![0]).toBe('/api/v1/tasks?page=2&page_size=10&q=%E5%90%8C%E6%AD%A5&enabled=true')
  expect(page.total).toBe(11)
  fetcher.mockResolvedValueOnce(ok({ items: [], page: 3, page_size: 10, total: 0 }))
  await expect(listTasks({ q: '', enabled: '', page: 2, pageSize: 10 })).rejects.toMatchObject({ kind: 'read_error' })
})

it('reads one task and refuses a response for another ID', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok(taskFixture())).mockResolvedValueOnce(ok(taskFixture({ id: otherId }))))
  expect((await getTask(taskId)).id).toBe(taskId)
  await expect(getTask(taskId)).rejects.toMatchObject({ kind: 'read_error' })
  expect(encoded('汉')).toBe(3)
  expect(newRequestRef().request_id).toMatch(/^[0-9a-f]{32}$/)
})

it('keeps a saved cron expression when building an edit form input', () => {
  const task = taskFixture({ cron: '15 30 6 * * 0' })
  expect(taskInputFrom(task).cron).toBe(task.cron)
})

it('sends the environment patch only when the caller provides one', async () => {
  const ref = reference()
  const task = taskFixture({ revision: 4, env_set: { KEEP: true, DROP: true } })
  const receipt = receiptFixture(ref, task, { kind: 'tasks.update', resource_id: task.id })
  const fetcher = vi.fn().mockResolvedValue(ok(receipt, 200, ref.request_id))
  vi.stubGlobal('fetch', fetcher)
  const value: TaskInput = { ...input(), env: { KEEP: null, DROP: 'synthetic-rotated', EXTRA: 'v' } }
  await updateTask(taskId, 4, value, ref)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body as string).env).toEqual({ KEEP: null, DROP: 'synthetic-rotated', EXTRA: 'v' })

  // 未改动环境变量时整个字段不出现，服务端保留原密文。
  fetcher.mockResolvedValueOnce(ok(receipt, 200, ref.request_id))
  await updateTask(taskId, 4, input(), ref)
  expect(JSON.parse(fetcher.mock.calls[1]![1].body as string)).not.toHaveProperty('env')
})

it('rejects an environment patch that cannot reach the server intact', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(updateTask(taskId, 4, input({ env: { 'BAD-KEY': 'v' } }), reference())).rejects.toBeInstanceOf(ApiError)
  await expect(updateTask(taskId, 4, input({ env: { OK: 'x'.repeat(16385) } }), reference())).rejects.toBeInstanceOf(ApiError)
  await expect(updateTask(taskId, 4, input({ env: { '1NUM': 'v' } }), reference())).rejects.toBeInstanceOf(ApiError)
  await expect(updateTask(taskId, 4, input({ env: { OK: '\u0000' } }), reference())).rejects.toBeInstanceOf(ApiError)
  const oversized = Object.fromEntries(Array.from({ length: 201 }, (_, index) => [`KEY_${index}`, 'v']))
  await expect(updateTask(taskId, 4, input({ env: oversized }), reference())).rejects.toBeInstanceOf(ApiError)
  expect(fetcher).not.toHaveBeenCalled()

  // 空字符串表示写入空值，null 表示删除该键，两者都是合法补丁。
  const ref = reference()
  const receipt = receiptFixture(ref, taskFixture({ revision: 5 }), { kind: 'tasks.update', resource_id: taskId })
  fetcher.mockResolvedValue(ok(receipt, 200, ref.request_id))
  await updateTask(taskId, 4, input({ env: { EMPTY: '', GONE: null } }), ref)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body as string).env).toEqual({ EMPTY: '', GONE: null })
})
