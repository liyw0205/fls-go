import { actionMessage, api, ApiError, newRequestRef, type RequestRef } from './api'
import { msg } from './i18n'
import { isObject, isOperation, isTaskID, type Operation } from './models'
import type { StoredReference } from './references'

export const runStatuses = ['queued', 'retry_wait', 'delaying', 'starting', 'running', 'success', 'failed', 'timeout', 'stopped', 'start_failed', 'unknown'] as const
export type RunStatus = typeof runStatuses[number]
export type RunSource = 'manual' | 'cron' | 'retry' | 'debug'
export type RunStopReason = '' | 'stop_requested' | 'service_shutdown' | 'task_timeout'

export const runStatusLabels: Record<RunStatus, string> = {
  queued: '排队中', retry_wait: '等待重试', delaying: '延迟中', starting: '启动中', running: '运行中',
  success: '成功', failed: '失败', timeout: '超时', stopped: '已停止', start_failed: '启动失败', unknown: '未知',
}
export const runSourceLabels: Record<RunSource, string> = { manual: '手动', cron: '定时', retry: '重试', debug: '调试' }

// Current runner messages are result codes. Legacy imports can contain arbitrary text.
const runReasons: Record<string, string> = {
  restart_unknown: '重启后无法核实执行完成状态',
  nonzero_exit: '程序以非零退出码结束',
  log_create_failed: '无法创建运行日志',
  log_identity_failed: '无法确认运行日志的文件标识',
  process_tree_pending: '子进程仍未全部退出',
  execution_evidence_failed: '无法确认运行结果',
  exit_code_unknown: '无法获取退出码',
  task_timeout_requested: '任务超时，已请求停止',
  stop_requested_while_queued: '排队时已请求停止',
  stop_requested_while_retry_wait: '等待重试时已请求停止',
  stop_requested_while_delaying: '延迟期间已请求停止',
  stop_requested_before_start: '启动前已请求停止',
  cancelled_before_start: '启动前已取消',
  script_not_found: '任务脚本不存在',
  script_not_regular: '任务脚本不是普通文件',
  invalid_task_path: '无法展开任务路径',
  command_build_failed: '无法生成执行命令',
  command_parse: '任务命令的引号配对不合法',
  empty_command: '任务命令为空或包含非法字符',
  task_path_required: 'task 命令需要跟脚本路径',
  task_timeout_invalid: 'task -m 超时时长不合法',
  task_accounts_invalid: 'task 账号变量名或编号不合法',
  task_single_line_required: '账号选择与 -m 超时需要独立的 task 命令',
  runner_environment_changed: 'Linux 运行环境状态刚刚变化，请重试本次执行',
}

export function runMessage(run: Run): string {
  const code = run.message
  if (run.legacy_source_id !== undefined || !code) return code
  const reason = Object.hasOwn(runReasons, code) ? runReasons[code] : actionMessage(code)
  return reason ? msg('{reason}（{code}）', { reason: msg(reason), code }) : code
}

export interface Run {
  id: string
  task_id: string | null
  task_name: string
  command: string
  source: RunSource
  status: RunStatus
  retry_attempt: number
  max_retries: number
  timeout_seconds: number | null
  delay_seconds: number | null
  retry_interval_seconds: number | null
  retry_of: string | null
  retry_run_id: string | null
  scheduled_at: string | null
  scheduled_virtual_at: string | null
  start_at: string | null
  end_at: string | null
  duration_seconds: number | null
  return_code: number | null
  log_id: string | null
  message: string
  stop_requested: boolean
  stop_reason: RunStopReason
  slot_released: boolean
  created_at: string
  legacy_source_id?: string
}

export interface RunPage { items: Run[]; page: number; page_size: number; total: number }
export interface RunSubmission { operation: Operation; run: Run }
export interface RunResolution extends RunSubmission { runs: Run[] }
export type TaskRunKind = 'tasks.run' | 'tasks.stop'
export interface TaskRunTarget { kind: TaskRunKind; id: string | null }

const runKeys = [
  'id', 'task_id', 'task_name', 'command', 'source', 'status', 'retry_attempt', 'max_retries', 'timeout_seconds',
  'delay_seconds', 'retry_interval_seconds', 'retry_of', 'retry_run_id', 'scheduled_at', 'scheduled_virtual_at',
  'start_at', 'end_at', 'duration_seconds', 'return_code', 'log_id', 'message', 'stop_requested', 'stop_reason',
  'slot_released', 'created_at',
] as const
const sources: readonly unknown[] = ['manual', 'cron', 'retry', 'debug']
const stopReasons: readonly unknown[] = ['', 'stop_requested', 'service_shutdown', 'task_timeout']
const runId = (value: unknown): value is string => typeof value === 'string' && /^run_[a-f0-9]{32}$/.test(value)
const taskId = isTaskID
const logId = (value: unknown): value is string => typeof value === 'string' && /^log_[a-f0-9]{32}$/.test(value)
const date = (value: unknown): value is string => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
const integer = (value: unknown, min: number, max: number): value is number => Number.isSafeInteger(value) && (value as number) >= min && (value as number) <= max
const nullableInteger = (value: unknown, min: number, max: number) => value === null || integer(value, min, max)
const nullableDuration = (value: unknown) => value === null || typeof value === 'number' && Number.isFinite(value) && value >= 0
const nullableDate = (value: unknown) => value === null || date(value)
const nullableId = (value: unknown, prefix: 'run' | 'task' | 'log') => value === null || (prefix === 'run' ? runId(value) : prefix === 'task' ? taskId(value) : logId(value))
const encoder = new TextEncoder()
const boundedText = (value: unknown, max: number, empty = true) => typeof value === 'string' && (empty || value.length > 0) && encoder.encode(value).byteLength <= max && !value.includes('\u0000')

export function isRun(value: unknown): value is Run {
  if (!isObject(value) || !runKeys.every(key => Object.hasOwn(value, key))) return false
  const legacy = Object.hasOwn(value, 'legacy_source_id')
  if (Object.keys(value).length !== runKeys.length + Number(legacy)
    || legacy && (!boundedText(value.legacy_source_id, 200, false) || value.slot_released !== true
      || !['success', 'failed', 'timeout', 'stopped', 'start_failed', 'unknown'].includes(value.status as string)
      || value.stop_requested !== false || value.stop_reason !== ''
      || [value.timeout_seconds, value.delay_seconds, value.retry_interval_seconds, value.retry_of, value.retry_run_id,
        value.scheduled_at, value.scheduled_virtual_at].some(field => field !== null))) return false
  return runId(value.id) && nullableId(value.task_id, 'task') && boundedText(value.task_name, 200, false)
    && boundedText(value.command, 65536, legacy) && sources.includes(value.source) && runStatuses.includes(value.status as RunStatus)
    && integer(value.retry_attempt, 0, 5) && integer(value.max_retries, 0, 5)
    && nullableInteger(value.timeout_seconds, 0, 9223372036) && nullableInteger(value.delay_seconds, 0, 120)
    && nullableInteger(value.retry_interval_seconds, 5, 3600) && nullableId(value.retry_of, 'run') && nullableId(value.retry_run_id, 'run')
    && nullableDate(value.scheduled_at) && nullableDate(value.scheduled_virtual_at) && nullableDate(value.start_at) && nullableDate(value.end_at)
    && nullableDuration(value.duration_seconds)
    && (value.return_code === null || Number.isSafeInteger(value.return_code))
    && nullableId(value.log_id, 'log') && boundedText(value.message, 12000) && typeof value.stop_requested === 'boolean'
    && stopReasons.includes(value.stop_reason) && typeof value.slot_released === 'boolean' && date(value.created_at)
}

export function hasRunLog(run: Run): boolean {
  return run.log_id !== null && (run.start_at !== null || run.legacy_source_id !== undefined)
}

export function isRunPage(value: unknown): value is RunPage {
  return isObject(value) && Object.keys(value).length === 4 && Array.isArray(value.items)
    && integer(value.page, 1, 1000000) && integer(value.page_size, 1, 100) && integer(value.total, 0, Number.MAX_SAFE_INTEGER)
    && value.items.length <= value.page_size && value.items.every(isRun)
}

export function isSubmission(value: unknown, status: number, kind: TaskRunKind): value is RunSubmission {
  if (status !== 202 || !isObject(value) || Object.keys(value).length !== 2 || !Object.hasOwn(value, 'operation') || !Object.hasOwn(value, 'run')) return false
  return isOperation(value.operation) && isRun(value.run) && value.operation.kind === kind
    && value.operation.resource_type === 'run' && value.operation.resource_id === value.run.id
}

function assertReference(reference: RequestRef) {
  if (!/^[0-9a-f]{32}$/.test(reference.request_id) || !/^[0-9a-f]{32}$/.test(reference.idempotency_key)) throw new ApiError('invalid_request')
}

export async function getRun(id: string, signal?: AbortSignal): Promise<Run> {
  if (!runId(id)) throw new ApiError('invalid_request')
  return api.request(`runs/${id}`, (value, status): value is Run => status === 200 && isRun(value) && value.id === id, { signal })
}

export async function getOperation(id: string, signal?: AbortSignal): Promise<Operation> {
  if (!/^op_[a-f0-9]{32}$/.test(id)) throw new ApiError('invalid_request')
  return api.request(`operations/${id}`, (value, status): value is Operation => status === 200 && isOperation(value) && value.id === id, { signal })
}

export async function getOperationByRequest(id: string, signal?: AbortSignal): Promise<Operation> {
  if (!/^[a-f0-9]{32}$/.test(id)) throw new ApiError('invalid_request')
  return api.request(`operations/by-request/${id}`, (value, status): value is Operation => status === 200 && isOperation(value) && value.request_id === id, { signal })
}

export async function listOccupiedRuns(signal?: AbortSignal): Promise<Run[]> {
  const pageSize = 20
  const seen = new Set<string>()
  const runs: Run[] = []
  let expectedTotal: number | null = null
  for (let page = 1; page <= 100; page++) {
    const value = await api.request('runs', (body, status): body is RunPage => status === 200 && isRunPage(body), {
      signal, query: { slot_released: false, page, page_size: pageSize },
    })
    if (value.page !== page || value.page_size !== pageSize) throw new ApiError('read_error')
    if (expectedTotal === null) expectedTotal = value.total
    else if (value.total !== expectedTotal) throw new ApiError('read_error')
    const expectedLength = Math.min(pageSize, expectedTotal - runs.length)
    if (value.items.length !== expectedLength) throw new ApiError('read_error')
    for (const run of value.items) {
      if (run.slot_released || seen.has(run.id)) throw new ApiError('read_error')
      seen.add(run.id)
      runs.push(run)
    }
    if (runs.length === expectedTotal) return runs
    if (value.items.length === 0 || expectedTotal > pageSize * 100) throw new ApiError('read_error')
  }
  throw new ApiError('read_error')
}

export async function readRuns(ids: string[], signal?: AbortSignal): Promise<Run[]> {
  if (new Set(ids).size !== ids.length || ids.some(id => !runId(id))) throw new ApiError('invalid_request')
  const output = new Array<Run>(ids.length)
  let cursor = 0
  async function worker() {
    while (cursor < ids.length) {
      const index = cursor++
      output[index] = await getRun(ids[index]!, signal)
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, ids.length) }, worker))
  return output
}

function sameTaskIdentity(previous: Run, next: Run): boolean {
  return next.retry_of === previous.id && next.source === 'retry'
    && (previous.task_id === null || next.task_id === null || previous.task_id === next.task_id)
}

export async function readRunChain(id: string, signal?: AbortSignal): Promise<Run[]> {
  if (!runId(id)) throw new ApiError('invalid_request')
  const runs: Run[] = []
  const seen = new Set<string>()
  let current = await getRun(id, signal)
  for (;;) {
    if (seen.has(current.id)) throw new ApiError('read_error')
    seen.add(current.id)
    runs.push(current)
    if (current.retry_run_id === null) return runs
    if (runs.length >= 6) throw new ApiError('read_error')
    const next = await getRun(current.retry_run_id, signal)
    if (!sameTaskIdentity(current, next)) throw new ApiError('read_error')
    current = next
  }
}

export async function startTaskRun(task: string, revision: number, reference: RequestRef): Promise<RunSubmission> {
  if (!taskId(task) || !Number.isSafeInteger(revision) || revision < 1) throw new ApiError('invalid_request')
  assertReference(reference)
  return api.request(`tasks/${task}/runs`, (body, status): body is RunSubmission => isSubmission(body, status, 'tasks.run')
    && body.operation.request_id === reference.request_id && (body.run.task_id === null || body.run.task_id === task), {
    method: 'POST', body: { revision }, reference,
  })
}

export async function stopRun(id: string, reference: RequestRef): Promise<RunSubmission> {
  if (!runId(id)) throw new ApiError('invalid_request')
  assertReference(reference)
  return api.request(`runs/${id}/stop`, (body, status): body is RunSubmission => isSubmission(body, status, 'tasks.stop')
    && body.operation.request_id === reference.request_id && body.run.id === id, {
    method: 'POST', body: {}, reference,
  })
}

export function taskRunTarget(kind: TaskRunKind, id: string): string {
  if (kind === 'tasks.run' ? !taskId(id) : !runId(id)) throw new ApiError('invalid_request')
  return `${kind}.${id}`
}

export function parseTaskRunTarget(target: string | undefined): TaskRunTarget | null {
  if (target === 'tasks.run') return { kind: 'tasks.run', id: null }
  if (target === 'tasks.stop') return { kind: 'tasks.stop', id: null }
  const match = /^(tasks\.(?:run|stop))\.(.+)$/.exec(target ?? '')
  if (!match) return null
  const kind = match[1] as TaskRunKind
  const id = match[2]!
  if (kind === 'tasks.run' ? !taskId(id) : !runId(id)) return null
  return { kind, id }
}

export function isTaskRunReference(value: { target?: string }): value is { target: string } {
  return parseTaskRunTarget(value.target) !== null
}

export async function reconcileReference(reference: StoredReference, signal?: AbortSignal): Promise<RunResolution> {
  const target = parseTaskRunTarget(reference.target)
  if (!target) throw new ApiError('invalid_request')
  const operation = reference.operation_id ? await getOperation(reference.operation_id, signal) : await getOperationByRequest(reference.request_id, signal)
  if (operation.request_id !== reference.request_id || operation.kind !== target.kind || operation.resource_type !== 'run'
    || !operation.resource_id || !runId(operation.resource_id)) throw new ApiError('read_error')
  if (target.kind === 'tasks.stop' && target.id !== null && operation.resource_id !== target.id) throw new ApiError('read_error')
  const runs = await readRunChain(operation.resource_id, signal)
  const first = runs[0]!
  if (target.kind === 'tasks.run' && target.id !== null && first.task_id !== null && first.task_id !== target.id) throw new ApiError('read_error')
  return { operation, run: runs[runs.length - 1]!, runs }
}

export function newRunReference(): RequestRef { return newRequestRef() }
