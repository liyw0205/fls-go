import { api, ApiError, newRequestRef, type RequestRef } from './api'
import { invalidateCache } from './page-cache'

export interface Setup {
  required: boolean
  bootstrap_ready: false
  credentials_version: 1 | 2
  migration_required: boolean
  flow_version: 2
}

export interface AccountCredentials {
  username: string
  password: string
}

export interface Session {
  subject: string
  verification: 'not_configured' | 'verified'
  csrf_token: string
  expires_at: string
  must_change_password?: boolean
}

export interface Challenge {
  challenge_id: string
  method: 'totp' | 'notification'
  expires_at: string
  delivery_status?: 'sending' | 'sent' | 'failed' | 'unknown'
  resend_at?: string
}

export type LoginResult = { session: Session } | { verification_required: true; challenge: Challenge }
export type OperationState = 'prepared' | 'accepted' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'partial' | 'unknown' | 'rejected'
export type JobStatus = 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'partial' | 'unknown'

export interface OperationEvent {
  seq: number
  phase: string
  state: OperationState
  code: string
  message: string
  created_at: string
}

export interface Operation {
  id: string
  request_id: string
  kind: string
  resource_type: string
  resource_id: string | null
  intent_hash: string
  state: OperationState
  code: string
  message: string
  result: unknown
  version: string
  created_at: string
  updated_at: string
  events: OperationEvent[]
}

export interface Job {
  id: string
  kind: string
  operation_id: string
  status: JobStatus
  resource_type: string
  resource_id: string | null
  progress: unknown
  result: unknown
  code: string
  message: string
  cancel_requested: boolean
  version: string
  created_at: string
  updated_at: string
}

export const isObject = (value: unknown): value is Record<string, unknown> => value !== null && typeof value === 'object' && !Array.isArray(value)
const hex = (value: unknown, length: number) => typeof value === 'string' && new RegExp(`^[0-9a-f]{${length}}$`).test(value)
const name = (value: unknown, empty = false) => typeof value === 'string' && (empty && value === '' || /^[a-z][a-z0-9_.-]{0,63}$/.test(value))
const text = (value: unknown, length: number, empty = true) => typeof value === 'string' && (empty || value.length > 0) && value.length <= length && !/[\u0000-\u001f\u007f]/.test(value)
const encoder = new TextEncoder()
const utf8Length = (value: string): number => encoder.encode(value).byteLength
// Task fields follow the Go service: UTF-8 byte limits, no NUL, newlines allowed.
const taskText = (value: unknown, max: number, empty: boolean): value is string =>
  typeof value === 'string' && (empty || value !== '') && utf8Length(value) <= max && !value.includes('\u0000')
export const validTaskConfigPath = (value: string): boolean =>
  taskText(value, 1000, false) && !value.startsWith('/') && !value.includes(':') && !value.includes('\\')
    && (value === '.' || value.split('/').every(part => part !== '' && part !== '.' && part !== '..'))
const date = (value: unknown) => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
const id = (value: unknown, prefix: string) => typeof value === 'string' && new RegExp(`^${prefix}_[0-9a-f]{32}$`).test(value)
const resource = (value: unknown, maxBytes = 128) => value === null || text(value, maxBytes, false) && utf8Length(value as string) <= maxBytes
const operationStates: readonly unknown[] = ['prepared', 'accepted', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown', 'rejected']
const jobStatuses: readonly unknown[] = ['queued', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown']

const usernamePattern = /^[A-Za-z0-9_.-]{3,32}$/
const hasControl = (value: string) => /[\u0000-\u001f\u007f-\u009f]/u.test(value)
export function validUsername(value: unknown): value is string { return typeof value === 'string' && usernamePattern.test(value) && !hasControl(value) }
export function passwordLength(value: string): number | null {
  if (typeof value !== 'string') return null
  let length = 0
  for (const character of value) {
    if (hasControl(character) || /[\uD800-\uDFFF]/u.test(character)) return null
    length++
  }
  return length
}
export function validPassword(value: unknown): value is string {
  if (typeof value !== 'string') return false
  const length = passwordLength(value)
  return length !== null && length >= 8 && length <= 32
}
export function isAccountCredentials(value: unknown): value is AccountCredentials {
  return isObject(value) && Object.keys(value).length === 2 && validUsername(value.username) && validPassword(value.password)
}

export function isSetup(value: unknown): value is Setup {
  return isObject(value) && typeof value.required === 'boolean' && value.bootstrap_ready === false
    && (value.credentials_version === 1 || value.credentials_version === 2) && typeof value.migration_required === 'boolean'
    && value.flow_version === 2
    && (value.required && value.credentials_version === 2 && !value.migration_required || !value.required && value.credentials_version === 2 && !value.migration_required
      || !value.required && value.credentials_version === 1 && value.migration_required)
}

export function isSetupInitialized(value: unknown, status: number): value is { initialized: true } {
  return status === 201 && isObject(value) && Object.keys(value).length === 1 && value.initialized === true
}

export function isSession(value: unknown): value is Session {
  return isObject(value) && value.subject === 'admin' && ['not_configured', 'verified'].includes(String(value.verification)) && hex(value.csrf_token, 64) && date(value.expires_at) && (value.must_change_password === undefined || typeof value.must_change_password === 'boolean')
}

export function isChallenge(value: unknown): value is Challenge {
  return isObject(value) && hex(value.challenge_id, 64) && ['totp', 'notification'].includes(String(value.method)) && date(value.expires_at)
    && (value.delivery_status === undefined || ['sending', 'sent', 'failed', 'unknown'].includes(String(value.delivery_status)))
    && (value.resend_at === undefined || date(value.resend_at))
}

export function isLogin(value: unknown): value is LoginResult {
  if (!isObject(value) || Object.hasOwn(value, 'session_token')) return false
  if (Object.hasOwn(value, 'verification_required') || Object.hasOwn(value, 'challenge')) return value.verification_required === true && !Object.hasOwn(value, 'session') && isChallenge(value.challenge)
  return isSession(value.session)
}

export function isOperation(value: unknown): value is Operation {
  return isObject(value) && id(value.id, 'op') && hex(value.request_id, 32) && name(value.kind) && name(value.resource_type)
    && resource(value.resource_id, value.resource_type === 'environment' ? 200 : 128)
    && hex(value.intent_hash, 64) && operationStates.includes(value.state) && name(value.code, true) && text(value.message, 2048)
    && Object.hasOwn(value, 'result') && hex(value.version, 64) && date(value.created_at) && date(value.updated_at)
    && Array.isArray(value.events) && value.events.length <= 128 && value.events.every((event, index) => isObject(event) && event.seq === index + 1 && name(event.phase) && operationStates.includes(event.state) && name(event.code, true) && text(event.message, 2048) && date(event.created_at))
}

export function isJob(value: unknown): value is Job {
  return isObject(value) && id(value.id, 'job') && id(value.operation_id, 'op') && name(value.kind) && jobStatuses.includes(value.status) && name(value.resource_type)
    && resource(value.resource_id, value.resource_type === 'environment' ? 200 : 128) && Object.hasOwn(value, 'progress') && Object.hasOwn(value, 'result') && name(value.code, true) && text(value.message, 2048)
    && typeof value.cancel_requested === 'boolean' && hex(value.version, 64) && date(value.created_at) && date(value.updated_at)
}

export interface TaskNotify {
  mode: 'none' | 'default' | 'custom'
  ids: string[]
}

export interface TaskDelay {
  mode: 'none' | 'default' | 'custom'
  seconds: number
}

export interface TaskRetry {
  attempts: number
  interval_seconds: number
}

export const taskRunStatuses = ['queued', 'retry_wait', 'delaying', 'starting', 'running', 'success', 'failed', 'timeout', 'stopped', 'start_failed', 'unknown'] as const
export type TaskRunStatus = typeof taskRunStatuses[number]

export interface Task {
  id: string
  name: string
  remark: string
  command: string
  cron: string
  config_path: string | null
  collection_id: string | null
  proxy_id: string | null
  enabled: boolean
  pinned: boolean
  env_set: Record<string, boolean>
  notify: TaskNotify
  random_delay: TaskDelay
  retry: TaskRetry
  run_count: number
  revision: number
  created_at: string
  updated_at: string
  last_run_at: string | null
  last_run_status: TaskRunStatus | null
  last_run_log_id: string | null
}

export interface TaskInput {
  name: string
  remark: string
  command: string
  cron: string
  config_path: string | null
  collection_id: string | null
  proxy_id: string | null
  enabled: boolean
  pinned: boolean
  // 任务级环境变量补丁：字符串写入/覆盖该键，null 删除该键，
  // 未出现的键保持原密文不变；整个字段省略时完全不改动环境变量。
  env?: Record<string, string | null>
  notify: TaskNotify
  random_delay: TaskDelay
  retry: TaskRetry
}

export interface TaskPage {
  items: Task[]
  page: number
  page_size: number
  total: number
}

export interface TaskWrite {
  request_id: string
  receipt: Operation
  task: Task
  scheduler_pending: true
}

export const taskID = (value: string) => /^(?:task_)?[a-f0-9]{32}$/.test(value)
export function isTaskID(value: unknown): value is string { return typeof value === 'string' && taskID(value) }
const taskFields = ['id', 'name', 'remark', 'command', 'cron', 'config_path', 'collection_id', 'proxy_id', 'enabled', 'pinned', 'env_set', 'notify', 'random_delay', 'retry', 'run_count', 'revision', 'created_at', 'updated_at', 'last_run_at', 'last_run_status', 'last_run_log_id']
const allowedKeys = (value: Record<string, unknown>, names: readonly string[]) => Object.keys(value).every(key => names.includes(key))
const integer = (value: unknown, min: number, max: number) => typeof value === 'number' && Number.isSafeInteger(value) && value >= min && value <= max
const optionalText = (value: unknown, max: number) => value === null || typeof value === 'string' && utf8Length(value) <= max && !value.includes('\u0000')

function isNotify(value: unknown): value is TaskNotify {
  return isObject(value) && allowedKeys(value, ['mode', 'ids']) && ['none', 'default', 'custom'].includes(String(value.mode))
    && Array.isArray(value.ids) && value.ids.length <= 100 && new Set(value.ids).size === value.ids.length
    && value.ids.every(item => typeof item === 'string' && item.length > 0 && utf8Length(item) <= 200 && !/[\u0000\r\n\t]/.test(item))
    && (value.mode === 'custom' ? value.ids.length > 0 : value.ids.length === 0)
}

function isDelay(value: unknown): value is TaskDelay {
  return isObject(value) && allowedKeys(value, ['mode', 'seconds']) && ['none', 'default', 'custom'].includes(String(value.mode)) && integer(value.seconds, 0, 120)
}

function isRetry(value: unknown): value is TaskRetry {
  return isObject(value) && allowedKeys(value, ['attempts', 'interval_seconds']) && integer(value.attempts, 0, 5) && integer(value.interval_seconds, 5, 3600)
}

function isTaskFields(value: Record<string, unknown>): boolean {
  return taskText(value.name, 200, false) && taskText(value.remark, 2000, true) && taskText(value.command, 65536, false)
    && taskText(value.cron, 300, true) && !/[\r\n\t]/.test(String(value.cron)) && optionalText(value.config_path, 1000) && optionalText(value.collection_id, 200) && optionalText(value.proxy_id, 200)
    && (value.config_path === null || typeof value.config_path === 'string' && validTaskConfigPath(value.config_path))
    && [value.collection_id, value.proxy_id].every(value => value === null || taskText(value, 200, false) && !/[\r\n\t]/.test(value))
    && typeof value.enabled === 'boolean' && typeof value.pinned === 'boolean' && isNotify(value.notify) && isDelay(value.random_delay) && isRetry(value.retry)
}

export function isTask(value: unknown): value is Task {
  if (!isObject(value) || !allowedKeys(value, taskFields)) return false
  return taskID(String(value.id)) && isTaskFields(value) && isObject(value.env_set) && Object.keys(value.env_set).length <= 200
    && Object.entries(value.env_set).every(([key, flag]) => /^[A-Za-z_][A-Za-z0-9_]{0,199}$/.test(key) && flag === true)
    && integer(value.run_count, 0, Number.MAX_SAFE_INTEGER) && integer(value.revision, 1, Number.MAX_SAFE_INTEGER)
    && date(value.created_at) && date(value.updated_at) && (value.last_run_at === null || date(value.last_run_at))
    && (value.last_run_status === null || taskRunStatuses.includes(value.last_run_status as TaskRunStatus))
    && (value.last_run_log_id === null || typeof value.last_run_log_id === 'string' && /^log_[a-f0-9]{32}$/.test(value.last_run_log_id))
}

export function isTaskPage(value: unknown): value is TaskPage {
  return isObject(value) && allowedKeys(value, ['items', 'page', 'page_size', 'total']) && Array.isArray(value.items) && value.items.length <= Number(value.page_size) && value.items.length <= Number(value.total) && value.items.every(isTask)
    && new Set(value.items.map(item => item.id)).size === value.items.length
    && integer(value.page, 1, 1000000) && integer(value.page_size, 1, 100) && integer(value.total, 0, Number.MAX_SAFE_INTEGER)
}

export function isTaskResponse(value: unknown, status: number): value is Task {
  return status === 200 && isTask(value)
}

export function isTaskPageResponse(value: unknown, status: number): value is TaskPage {
  return status === 200 && isTaskPage(value)
}

// POST/PUT return the bare operations.Receipt; this converts it to the form's write result.
export function taskWriteFromReceipt(value: unknown, status: number, reference: RequestRef, expected: 'create' | 'update'): TaskWrite | null {
  if (!isOperation(value) || !(status === 201 && expected === 'create' || status === 200 && expected === 'update')) return null
  const kind = expected === 'create' ? 'tasks.create' : 'tasks.update'
  if (value.request_id !== reference.request_id || value.kind !== kind || value.resource_type !== 'task' || value.state !== 'succeeded') return null
  if (!isObject(value.result) || !allowedKeys(value.result, ['task', 'saved', 'scheduler_apply']) || value.result.saved !== true || !isTask(value.result.task)) return null
  const apply = value.result.scheduler_apply
  if (!isObject(apply) || !allowedKeys(apply, ['state', 'code']) || !['not_available', 'pending'].includes(apply.state as string) || apply.code !== 'scheduler_pending') return null
  if (value.resource_id !== value.result.task.id) return null
  return { request_id: value.request_id, receipt: value, task: value.result.task, scheduler_pending: true }
}

export interface TaskQuery {
  q: string
  enabled: '' | 'true' | 'false'
  page: number
  pageSize: number
  collectionId?: string
}

export async function listTasks(query: TaskQuery, signal?: AbortSignal): Promise<TaskPage> {
  const q = query.q.trim()
  if (query.collectionId && !/^(?:collection_)?[0-9a-f]{32}$/.test(query.collectionId)) throw new ApiError('invalid_request')
  if (utf8Length(q) > 200 || q.includes('\u0000') || !['', 'true', 'false'].includes(query.enabled) || !Number.isSafeInteger(query.page) || query.page < 1 || query.page > 1000000 || !Number.isSafeInteger(query.pageSize) || query.pageSize < 1 || query.pageSize > 100) throw new ApiError('invalid_request')
  const params: Record<string, string | number> = { page: query.page, page_size: query.pageSize }
  if (q) params.q = q
  if (query.enabled) params.enabled = query.enabled
  if (query.collectionId) params.collection_id = query.collectionId
  const result = await api.request('tasks', isTaskPageResponse, { query: params, signal })
  if (result.page !== query.page || result.page_size !== query.pageSize || result.items.length > result.page_size || result.total === 0 && result.items.length > 0
    || query.collectionId && result.items.some(task => task.collection_id !== query.collectionId)) throw new ApiError('read_error')
  return result
}

export async function getTask(id: string, signal?: AbortSignal): Promise<Task> {
  if (!taskID(id)) throw new ApiError('invalid_request')
  const result = await api.request(`tasks/${id}`, isTaskResponse, { signal })
  if (result.id !== id) throw new ApiError('read_error')
  return result
}

export function taskInputFrom(task: Task): TaskInput {
  return {
    name: task.name, remark: task.remark, command: task.command, cron: task.cron, config_path: task.config_path,
    collection_id: task.collection_id, proxy_id: task.proxy_id, enabled: task.enabled, pinned: task.pinned,
    notify: { mode: task.notify.mode, ids: [...task.notify.ids] }, random_delay: { ...task.random_delay }, retry: { ...task.retry },
  }
}

export function defaultTaskInput(): TaskInput {
  return {
    name: '', remark: '', command: '', cron: '', config_path: null, collection_id: null, proxy_id: null, enabled: true, pinned: false,
    notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 },
  }
}

export async function createTask(input: TaskInput, reference: RequestRef, signal?: AbortSignal): Promise<TaskWrite> {
  try {

  if (!isWriteInput(input)) throw new ApiError('invalid_request')
  const value = await api.request('tasks', (value, status): value is Operation => taskWriteFromReceipt(value, status, reference, 'create') !== null, { method: 'POST', body: bodyOf(input), reference, signal })
  const result = taskWriteFromReceipt(value, 201, reference, 'create')
  if (!result) throw new ApiError('unknown', undefined, reference)
  return result

  } finally { invalidateCache("tasks:") }
}


export async function updateTask(id: string, revision: number, input: TaskInput, reference: RequestRef, signal?: AbortSignal): Promise<TaskWrite> {
  try {

  if (!taskID(id) || !Number.isSafeInteger(revision) || revision < 1 || !isWriteInput(input)) throw new ApiError('invalid_request')
  const value = await api.request(`tasks/${id}`, (value, status): value is Operation => taskWriteFromReceipt(value, status, reference, 'update')?.task.id === id, { method: 'PUT', body: { ...bodyOf(input), revision }, reference, signal })
  const result = taskWriteFromReceipt(value, 200, reference, 'update')
  if (!result || result.task.id !== id) throw new ApiError('unknown', undefined, reference)
  return result

  } finally { invalidateCache("tasks:") }
}


export interface TaskDraftFields {
  name: string
  remark: string
  cron: string
  config_path: string | null
  enabled: boolean
  pinned: boolean
}

const envName = /^[A-Za-z_][A-Za-z0-9_]{0,199}$/

// isEnvPatch mirrors the server-side task environment patch limits so a bad
// draft fails locally instead of round-tripping a rejected write.
export function isEnvPatch(value: unknown): value is Record<string, string | null> {
  if (!isObject(value)) return false
  const entries = Object.entries(value)
  if (entries.length > 200) return false
  return entries.every(([key, item]) => envName.test(key)
    && (item === null || typeof item === 'string' && utf8Length(item) <= 16384 && !item.includes('\u0000')))
}

export function isWriteInput(value: TaskInput): value is TaskInput {
  if (!isTaskFields(value as unknown as Record<string, unknown>) || !allowedKeys(value as unknown as Record<string, unknown>, ['name', 'remark', 'command', 'cron', 'config_path', 'collection_id', 'proxy_id', 'enabled', 'pinned', 'env', 'notify', 'random_delay', 'retry'])) return false
  if (value.env !== undefined && !isEnvPatch(value.env)) return false
  return true
}

function bodyOf(value: TaskInput): object {
  return { ...value }
}

export function createRequestReference(): RequestRef {
  return newRequestRef()
}
