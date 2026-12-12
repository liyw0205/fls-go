import { api, type ApiClient } from './api'
import { isObject } from './models'
import { isRun, runStatuses, type Run, type RunStatus } from './runs'

export interface DashboardTaskCounts {
  total: number
  enabled: number
  disabled: number
}

export interface DashboardRunCounts {
  total: number
  occupied: number
  by_status: Record<RunStatus, number>
}

export type SchedulerState = 'pending' | 'ready' | 'degraded'
export type DispatchState = 'accepted' | 'skipped' | 'failed'
export type DispatchCode =
  | ''
  | 'misfire'
  | 'dispatch_error'
  | 'execution_unavailable'
  | 'resource_busy'
  | 'queue_full'
  | 'task_changed'
  | 'unsupported_operation'
  | 'service_closing'
  | 'maintenance_required'

export interface SchedulerEntry {
  task_id: string
  task_revision: number
  task_name: string
  cron: string
  next_virtual: string
  next_real: string
}

export interface SchedulerFailure {
  task_id?: string
  task_name?: string
  code: string
  error: string
}

export interface SchedulerDispatch {
  task_id: string
  scheduled_at: string
  scheduled_virtual_at: string
  attempted_at: string
  state: DispatchState
  code: DispatchCode
  run_id: string
  operation_id: string
}

export interface SchedulerSnapshot {
  state: SchedulerState
  revision: number
  last_reload_at: string
  task_count: number
  scheduled_count: number
  entries: SchedulerEntry[]
  failures: SchedulerFailure[]
  timezone: string
  panel_offset_seconds: number
  dispatch_enabled: boolean
  dispatches: SchedulerDispatch[]
}

export interface Dashboard {
  tasks: DashboardTaskCounts
  runs: DashboardRunCounts
  recent_runs: Run[]
  scheduler: SchedulerSnapshot
}

const dashboardKeys = ['tasks', 'runs', 'recent_runs', 'scheduler'] as const
const taskKeys = ['total', 'enabled', 'disabled'] as const
const runCountKeys = ['total', 'occupied', 'by_status'] as const
const schedulerKeys = [
  'state', 'revision', 'last_reload_at', 'task_count', 'scheduled_count', 'entries', 'failures',
  'timezone', 'panel_offset_seconds', 'dispatch_enabled', 'dispatches',
] as const
const entryKeys = ['task_id', 'task_revision', 'task_name', 'cron', 'next_virtual', 'next_real'] as const
const dispatchKeys = [
  'task_id', 'scheduled_at', 'scheduled_virtual_at', 'attempted_at', 'state', 'code', 'run_id', 'operation_id',
] as const
const schedulerStates: readonly unknown[] = ['pending', 'ready', 'degraded']
const dispatchStates: readonly unknown[] = ['accepted', 'skipped', 'failed']
const dispatchCodes: readonly unknown[] = [
  '', 'misfire', 'dispatch_error', 'execution_unavailable', 'resource_busy', 'queue_full',
  'task_changed', 'unsupported_operation', 'service_closing', 'maintenance_required',
]
const runIdPattern = /^run_[a-f0-9]{32}$/
const operationIdPattern = /^op_[a-f0-9]{32}$/
const dateTimePattern = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,9})?(?:Z|([+-])(\d{2}):(\d{2}))$/

const integer = (value: unknown, min: number, max: number): value is number =>
  Number.isSafeInteger(value) && (value as number) >= min && (value as number) <= max

const exactObject = (value: unknown, keys: readonly string[]): value is Record<string, unknown> =>
  isObject(value) && Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key))

const text = (value: unknown, min: number, max: number): value is string =>
  typeof value === 'string' && [...value].length >= min && [...value].length <= max && !value.includes('\u0000')

const optionalText = (value: unknown, max: number): value is string | undefined =>
  value === undefined || text(value, 0, max)

const leapYear = (year: number) => year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0)

function rfc3339Nano(value: unknown): value is string {
  if (typeof value !== 'string') return false
  const match = dateTimePattern.exec(value)
  if (!match) return false
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const hour = Number(match[4])
  const minute = Number(match[5])
  const second = Number(match[6])
  const days = [31, leapYear(year) ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
  if (month < 1 || month > 12 || day < 1 || day > days[month - 1]! || hour > 23 || minute > 59 || second > 59) return false
  if (match[7] !== undefined && (Number(match[8]) > 23 || Number(match[9]) > 59)) return false
  return true
}

function isSchedulerEntry(value: unknown): value is SchedulerEntry {
  if (!exactObject(value, entryKeys)) return false
  return text(value.task_id, 0, 200) && integer(value.task_revision, 1, Number.MAX_SAFE_INTEGER)
    && text(value.task_name, 0, 200) && text(value.cron, 0, 65536)
    && rfc3339Nano(value.next_virtual) && rfc3339Nano(value.next_real)
}

function isSchedulerFailure(value: unknown): value is SchedulerFailure {
  if (!isObject(value)) return false
  const keys = Object.keys(value)
  if (!keys.every(key => key === 'code' || key === 'error' || key === 'task_id' || key === 'task_name')
    || !Object.hasOwn(value, 'code') || !Object.hasOwn(value, 'error')) return false
  return optionalText(value.task_id, 200) && optionalText(value.task_name, 200)
    && text(value.code, 0, 64) && text(value.error, 0, 1024)
}

function isSchedulerDispatch(value: unknown): value is SchedulerDispatch {
  if (!exactObject(value, dispatchKeys)) return false
  if (!text(value.task_id, 0, 200) || !rfc3339Nano(value.scheduled_at)
    || !rfc3339Nano(value.scheduled_virtual_at) || !rfc3339Nano(value.attempted_at)
    || !dispatchStates.includes(value.state) || !dispatchCodes.includes(value.code)
    || typeof value.run_id !== 'string' || typeof value.operation_id !== 'string') return false
  if (value.state === 'accepted') return runIdPattern.test(value.run_id) && operationIdPattern.test(value.operation_id)
  return value.run_id === '' && value.operation_id === ''
}

export function isSchedulerSnapshot(value: unknown): value is SchedulerSnapshot {
  if (!exactObject(value, schedulerKeys) || !schedulerStates.includes(value.state)
    || !integer(value.revision, 0, Number.MAX_SAFE_INTEGER)
    || !rfc3339Nano(value.last_reload_at)
    || !integer(value.task_count, 0, 100000) || !integer(value.scheduled_count, 0, 100000)
    || !Array.isArray(value.entries) || value.entries.length > 100000
    || value.scheduled_count !== value.entries.length || value.task_count < value.entries.length
    || !value.entries.every(isSchedulerEntry)
    || !Array.isArray(value.failures) || value.failures.length > 100
    || !value.failures.every(isSchedulerFailure)
    || !text(value.timezone, 1, 200)
    || !integer(value.panel_offset_seconds, -9223372036, 9223372036)
    || typeof value.dispatch_enabled !== 'boolean'
    || !Array.isArray(value.dispatches) || value.dispatches.length > 100
    || !value.dispatches.every(isSchedulerDispatch)) return false
  return new Set(value.entries.map(entry => entry.task_id)).size === value.entries.length
}

export function isDashboard(value: unknown): value is Dashboard {
  if (!exactObject(value, dashboardKeys)
    || !exactObject(value.tasks, taskKeys)
    || !exactObject(value.runs, runCountKeys)
    || !Array.isArray(value.recent_runs)
    || !isSchedulerSnapshot(value.scheduler)) return false

  const { total, enabled, disabled } = value.tasks
  if (!integer(total, 0, Number.MAX_SAFE_INTEGER) || !integer(enabled, 0, total)
    || !integer(disabled, 0, total) || enabled + disabled !== total) return false

  const runTotal = value.runs.total
  const occupied = value.runs.occupied
  const byStatus = value.runs.by_status as Record<RunStatus, number>
  if (!integer(runTotal, 0, Number.MAX_SAFE_INTEGER) || !integer(occupied, 0, runTotal)
    || !exactObject(byStatus, runStatuses)) return false
  let statusTotal = 0
  for (const status of runStatuses) {
    const count = byStatus[status]
    if (!integer(count, 0, runTotal)) return false
    statusTotal += count
  }
  if (statusTotal !== runTotal) return false

  if (value.recent_runs.length !== Math.min(10, runTotal)) return false
  const recentStatuses = Object.fromEntries(runStatuses.map(status => [status, 0])) as Record<RunStatus, number>
  const recentIds = new Set<string>()
  let recentOccupied = 0
  for (const run of value.recent_runs) {
    if (!isRun(run) || recentIds.has(run.id)) return false
    recentIds.add(run.id)
    recentStatuses[run.status]++
    if (!run.slot_released) recentOccupied++
  }
  for (const status of runStatuses) {
    if (byStatus[status] < recentStatuses[status]) return false
  }
  return occupied >= recentOccupied
}

export async function fetchDashboard(signal?: AbortSignal, client: ApiClient = api): Promise<Dashboard> {
  return client.request('dashboard', (value, status): value is Dashboard => status === 200 && isDashboard(value), { signal })
}

export async function fetchSchedulerSnapshot(signal?: AbortSignal, client: ApiClient = api): Promise<SchedulerSnapshot> {
  return client.request('scheduler', (value, status): value is SchedulerSnapshot => status === 200 && isSchedulerSnapshot(value), { signal })
}
