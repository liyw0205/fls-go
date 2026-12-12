import { api, ApiError } from './api'
import { isObject } from './models'
import { isRunPage, runStatuses, type RunPage, type RunSource, type RunStatus } from './runs'

export interface RunHistoryQuery {
  q: string
  taskId: string
  status: RunStatus | ''
  source: RunSource | ''
  slotReleased: '' | 'true' | 'false'
  page: number
  pageSize: number
}

const rawKeys = ['q', 'task_id', 'status', 'source', 'slot_released', 'page', 'page_size'] as const
const typedKeys = ['q', 'taskId', 'status', 'source', 'slotReleased', 'page', 'pageSize'] as const
const sources: readonly unknown[] = ['manual', 'cron', 'retry']
const slotValues: readonly unknown[] = ['', 'true', 'false']
const encoder = new TextEncoder()
const hasLoneSurrogate = (value: string) => /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?:^|[^\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(value)

function invalid(): never {
  throw new ApiError('invalid_request')
}

function validQ(value: unknown): value is string {
  return typeof value === 'string' && !value.includes('\u0000') && !hasLoneSurrogate(value) && encoder.encode(value).byteLength <= 200
}

function validTaskId(value: unknown): value is string {
  return value === '' || typeof value === 'string' && /^task_[a-f0-9]{32}$/.test(value)
}

function decimal(value: unknown, max: number): value is string {
  return typeof value === 'string' && /^[1-9]\d*$/.test(value) && Number(value) <= max
}

function validStatus(value: unknown): value is RunStatus | '' {
  return value === '' || runStatuses.includes(value as RunStatus)
}

function validSource(value: unknown): value is RunSource | '' {
  return value === '' || sources.includes(value)
}

function assertTyped(value: unknown): asserts value is RunHistoryQuery {
  if (!isObject(value) || Object.keys(value).length !== typedKeys.length || !typedKeys.every(key => Object.hasOwn(value, key))) invalid()
  if (!validQ(value.q) || !validTaskId(value.taskId) || !validStatus(value.status) || !validSource(value.source)
    || !slotValues.includes(value.slotReleased) || !Number.isSafeInteger(value.page) || (value.page as number) < 1 || (value.page as number) > 1000000
    || !Number.isSafeInteger(value.pageSize) || (value.pageSize as number) < 1 || (value.pageSize as number) > 100) invalid()
}

export function parseRunHistoryQuery(query: Record<string, unknown>): RunHistoryQuery {
  if (!isObject(query) || Object.keys(query).some(key => !rawKeys.includes(key as typeof rawKeys[number]))) invalid()
  for (const key of rawKeys) {
    if (Object.hasOwn(query, key) && typeof query[key] !== 'string') invalid()
  }
  if (Object.hasOwn(query, 'slot_released') && query.slot_released === '') invalid()

  const q = Object.hasOwn(query, 'q') ? query.q as string : ''
  const taskId = Object.hasOwn(query, 'task_id') ? query.task_id as string : ''
  const status = Object.hasOwn(query, 'status') ? query.status as string : ''
  const source = Object.hasOwn(query, 'source') ? query.source as string : ''
  const slotReleased = Object.hasOwn(query, 'slot_released') ? query.slot_released as string : ''
  const page = Object.hasOwn(query, 'page') ? query.page as string : '1'
  const pageSize = Object.hasOwn(query, 'page_size') ? query.page_size as string : '20'

  if (!validQ(q) || !validTaskId(taskId) || !validStatus(status) || !validSource(source)
    || !slotValues.includes(slotReleased) || !decimal(page, 1000000) || !decimal(pageSize, 100)) invalid()
  return { q, taskId, status, source, slotReleased: slotReleased as RunHistoryQuery['slotReleased'], page: Number(page), pageSize: Number(pageSize) }
}

export function parseRunHistorySearch(search: string): RunHistoryQuery {
  try { decodeURIComponent(search) } catch { invalid() }
  const raw: Record<string, unknown> = Object.create(null)
  for (const [key, value] of new URLSearchParams(search)) {
    if (Object.hasOwn(raw, key)) invalid()
    raw[key] = value
  }
  return parseRunHistoryQuery(raw)
}

function requestQuery(query: RunHistoryQuery): Record<string, string | number> {
  const value: Record<string, string | number> = { page: query.page, page_size: query.pageSize }
  if (query.q !== '') value.q = query.q
  if (query.taskId !== '') value.task_id = query.taskId
  if (query.status !== '') value.status = query.status
  if (query.source !== '') value.source = query.source
  if (query.slotReleased !== '') value.slot_released = query.slotReleased
  return value
}

export async function listRunHistory(query: RunHistoryQuery, signal?: AbortSignal): Promise<RunPage> {
  assertTyped(query)
  const expectedPage = query.page
  const expectedSize = query.pageSize
  const value = await api.request('runs', (body, status): body is RunPage => status === 200 && isRunPage(body), {
    signal,
    query: requestQuery(query),
  })
  if (value.page !== expectedPage || value.page_size !== expectedSize) throw new ApiError('read_error')
  const expectedLength = Math.max(0, Math.min(expectedSize, value.total - (expectedPage - 1) * expectedSize))
  if (value.items.length !== expectedLength) throw new ApiError('read_error')
  if (new Set(value.items.map(run => run.id)).size !== value.items.length) throw new ApiError('read_error')
  return value
}

export function runHistoryExportURL(query: RunHistoryQuery): string {
  assertTyped(query)
  const params = new URLSearchParams()
  if (query.q !== '') params.set('q', query.q)
  if (query.taskId !== '') params.set('task_id', query.taskId)
  if (query.status !== '') params.set('status', query.status)
  if (query.source !== '') params.set('source', query.source)
  if (query.slotReleased !== '') params.set('slot_released', query.slotReleased)
  const search = params.toString()
  return `/api/v1/runs/export${search ? `?${search}` : ''}`
}
