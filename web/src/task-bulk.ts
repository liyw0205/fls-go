import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, isTaskID, type Job, type Operation, type Task } from './models'
import { isCollectionID } from './collections'

export const taskBulkActions = ['enable', 'disable', 'pin', 'unpin', 'copy', 'delete', 'move', 'remove'] as const
export type TaskBulkAction = typeof taskBulkActions[number]

export interface TaskBulkPreviewItem {
  id: string
  name: string
  revision: number
  can_apply: boolean
  code?: 'not_found' | 'stale_revision' | 'resource_busy' | 'unsupported_operation' | 'invalid_request' | 'collection_conflict'
}

const previewMessages: Record<NonNullable<TaskBulkPreviewItem['code']>, string> = {
  not_found: '任务已不存在。',
  stale_revision: '任务内容已变化，请刷新页面后再试。',
  resource_busy: '任务当前正忙，请稍后再试。',
  collection_conflict: '合集状态已变化，请刷新页面后再试。',
  unsupported_operation: '当前任务不能执行这个操作。',
  invalid_request: '填写内容有误，请检查后重试。',
}

export function taskPreviewReason(code?: TaskBulkPreviewItem['code']): string {
  return code ? previewMessages[code] : '未说明原因'
}

export interface TaskBulkPreview {
  kind: 'tasks.bulk'
  items: TaskBulkPreviewItem[]
  effects: Record<string, unknown>
  intent_hash: string
  confirmation_token: string
  expires_at: string
}

export interface TaskBulkSubmission {
  operation: Operation
  job: Job
}

export interface TaskBulkItemResult {
  id: string
  state: 'succeeded' | 'failed' | 'unknown'
  request_id: string
  operation_id?: string
  code?: string
}

export interface TaskBulkResult {
  items: TaskBulkItemResult[]
  total: number
  applied: number
  failed: number
  cancelled: boolean
  unprocessed: number
}

const taskID = isTaskID
const hex = (value: unknown, size: number) => typeof value === 'string' && new RegExp(`^[0-9a-f]{${size}}$`).test(value)
const date = (value: unknown) => typeof value === 'string'
  && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value)
  && Number.isFinite(Date.parse(value))
const previewCodes = ['not_found', 'stale_revision', 'resource_busy', 'unsupported_operation', 'invalid_request', 'collection_conflict'] as const
const bulkResultCodes = [...previewCodes, 'maintenance_required', 'storage_busy', 'not_applied'] as const

export function validTaskBulkTargets(tasks: Task[]): boolean {
  return Array.isArray(tasks) && tasks.length > 0 && tasks.length <= 100
    && tasks.every(task => taskID(task.id) && Number.isSafeInteger(task.revision) && task.revision > 0)
    && new Set(tasks.map(task => task.id)).size === tasks.length
}

export function isTaskBulkAction(value: unknown): value is TaskBulkAction {
  return typeof value === 'string' && taskBulkActions.includes(value as TaskBulkAction)
}

export function isTaskBulkPreview(value: unknown, tasks: Task[], action?: TaskBulkAction, collectionID?: string): value is TaskBulkPreview {
  if (!validTaskBulkTargets(tasks) || !isObject(value) || Object.keys(value).some(key => ![
    'kind', 'items', 'effects', 'intent_hash', 'confirmation_token', 'expires_at',
  ].includes(key))) return false
  if (value.kind !== 'tasks.bulk' || !Array.isArray(value.items) || value.items.length !== tasks.length
    || !isObject(value.effects) || !hex(value.intent_hash, 64)
    || typeof value.confirmation_token !== 'string' || !/^[0-9a-f]{32}\.[0-9a-f]{32,480}$/.test(value.confirmation_token)
    || !date(value.expires_at)) return false
  if (action && (Object.keys(value.effects).some(key => !(action === 'move' || action === 'remove'
      ? ['action', 'total', 'collection_id', 'tasks_retained', 'runs_retained'] : ['action', 'total']).includes(key))
    || value.effects.action !== action || value.effects.total !== tasks.length
    || (action === 'move' || action === 'remove'
      ? value.effects.collection_id !== collectionID || value.effects.tasks_retained !== true || value.effects.runs_retained !== true
      : value.effects.collection_id !== undefined))) return false
  return value.items.every((raw, index) => {
    const task = tasks[index]
    if (!task || !isObject(raw) || Object.keys(raw).some(key => !['id', 'name', 'revision', 'can_apply', 'code'].includes(key))) return false
    if (raw.id !== task.id || raw.revision !== task.revision || typeof raw.can_apply !== 'boolean'
      || typeof raw.name !== 'string' || new TextEncoder().encode(raw.name).byteLength > 200 || raw.name.includes('\u0000')) return false
    if (raw.can_apply) return raw.name === task.name && raw.code === undefined
    return typeof raw.code === 'string' && previewCodes.includes(raw.code as typeof previewCodes[number])
      && (raw.name === '' || raw.name === task.name)
  })
}

function validCollectionTarget(action: TaskBulkAction, collectionID?: string): boolean {
  return action === 'move' || action === 'remove' ? isCollectionID(collectionID) : collectionID === undefined
}

export async function previewTaskBulk(action: TaskBulkAction, tasks: Task[], signal?: AbortSignal, collectionID?: string): Promise<TaskBulkPreview> {
  if (!isTaskBulkAction(action) || !validTaskBulkTargets(tasks) || !validCollectionTarget(action, collectionID)) throw new ApiError('invalid_request')
  const revisions = Object.fromEntries(tasks.map(task => [task.id, task.revision]))
  const result = await api.request('operations/preview', (value, status): value is TaskBulkPreview =>
    status === 200 && isTaskBulkPreview(value, tasks, action, collectionID), {
    method: 'POST', signal,
    body: { kind: 'tasks.bulk', targets: tasks.map(task => task.id), revisions, options: { action, ...(collectionID ? { collection_id: collectionID } : {}) } },
  })
  if (result.kind !== 'tasks.bulk') throw new ApiError('read_error')
  return result
}

export function isTaskBulkSubmission(value: unknown, status: number, reference: RequestRef): value is TaskBulkSubmission {
  if (status !== 202 || !isObject(value) || Object.keys(value).some(key => key !== 'operation' && key !== 'job')
    || !isOperation(value.operation) || !isJob(value.job)) return false
  const operation = value.operation
  const job = value.job
  return operation.request_id === reference.request_id && operation.kind === 'tasks.bulk' && operation.resource_type === 'task_batch'
    && operation.resource_id === job.id && operation.state === 'accepted'
    && job.kind === 'tasks.bulk' && job.resource_type === 'task_batch' && job.resource_id === null
    && job.operation_id === operation.id && job.status === 'queued'
}

export function isTaskBulkResult(value: unknown): value is TaskBulkResult {
  if (!isObject(value) || Object.keys(value).some(key => !['items', 'total', 'applied', 'failed', 'cancelled', 'unprocessed'].includes(key))
    || !Array.isArray(value.items) || value.items.length > 100
    || typeof value.total !== 'number' || !Number.isSafeInteger(value.total) || value.total < 1 || value.total > 100
    || typeof value.applied !== 'number' || !Number.isSafeInteger(value.applied) || value.applied < 0
    || typeof value.failed !== 'number' || !Number.isSafeInteger(value.failed) || value.failed < 0
    || typeof value.unprocessed !== 'number' || !Number.isSafeInteger(value.unprocessed) || value.unprocessed < 0
    || typeof value.cancelled !== 'boolean' || value.items.length + value.unprocessed !== value.total) return false
  const ids = new Set<string>()
  let applied = 0
  let failed = 0
  for (const raw of value.items) {
    if (!isObject(raw) || Object.keys(raw).some(key => !['id', 'state', 'request_id', 'operation_id', 'code'].includes(key))
      || !taskID(raw.id) || ids.has(raw.id) || !hex(raw.request_id, 32)
      || !['succeeded', 'failed', 'unknown'].includes(String(raw.state))) return false
    ids.add(raw.id)
    if (raw.state === 'succeeded') {
      if (typeof raw.operation_id !== 'string' || !/^op_[0-9a-f]{32}$/.test(raw.operation_id) || raw.code !== undefined) return false
      applied++
    } else {
      if (raw.operation_id !== undefined || typeof raw.code !== 'string' || !bulkResultCodes.includes(raw.code as typeof bulkResultCodes[number])) return false
      failed++
    }
  }
  return applied === value.applied && failed === value.failed
}

export async function submitTaskBulk(
  action: TaskBulkAction,
  tasks: Task[],
  confirmationToken: string,
  reference: RequestRef,
  collectionID?: string,
): Promise<TaskBulkSubmission> {
  if (!isTaskBulkAction(action) || !validTaskBulkTargets(tasks) || !validCollectionTarget(action, collectionID)
    || !/^[0-9a-f]{32}\.[0-9a-f]{32,480}$/.test(confirmationToken)
    || !hex(reference.request_id, 32) || !hex(reference.idempotency_key, 32)) throw new ApiError('invalid_request', undefined, reference)
  const result = await api.request('tasks/bulk', (value, status): value is TaskBulkSubmission =>
    isTaskBulkSubmission(value, status, reference), {
    method: 'POST', reference,
    body: {
      action,
      ...(collectionID ? { collection_id: collectionID } : {}),
      items: tasks.map(({ id, revision }) => ({ id, revision })),
      confirmation_token: confirmationToken,
    },
  })
  if (result.operation.request_id !== reference.request_id) throw new ApiError('unknown', undefined, reference)
  return result
}
