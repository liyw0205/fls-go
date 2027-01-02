import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type Operation } from './models'

const digest = (value: unknown): value is string => typeof value === 'string' && /^[0-9a-f]{64}$/.test(value)
const date = (value: unknown): boolean => value === null || typeof value === 'string' && Number.isFinite(Date.parse(value))
// Install hints and commands legitimately contain newlines; reject only other control characters.
const safeText = (value: unknown, max: number, required = false): value is string => typeof value === 'string'
  && value.length <= max && (!required || value.length > 0) && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/u.test(value)
const envKey = (value: unknown): value is string => typeof value === 'string' && /^[A-Za-z_][A-Za-z0-9_]{0,199}$/.test(value)
// 分类名与后端 cleanCategory 同规则：允许中文，按码点计数上限 40，拒绝控制字符。
const categoryText = (value: unknown): value is string => typeof value === 'string'
  && [...value].length <= 40 && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/u.test(value)

export interface OnlineTaskSummary {
  name: string
  cron: string
  command: string
  remark: string
  config_path: string
  variable_keys: string[]
}

export interface OnlineScript {
  id: string
  version: string
  name: string
  type: 'raw' | 'repo'
  // 空字符串表示脚本源没有给出分类（界面显示为「未分类」）。
  category: string
  link_name: string
  install: string
  doc_link: string
  task_count: number
  tasks: OnlineTaskSummary[]
}

export interface OnlineCategory { name: string; count: number }

export interface OnlineCatalog {
  source: { id: string; url: string; version: string; sync_status: string; sync_message: string; last_synced_at: string | null; presets?: { id: string; name: string; url: string }[] }
  items: OnlineScript[]
  // 当前搜索条件下目录里的分类汇总；name 为空表示未分类。
  categories: OnlineCategory[]
  page: number
  page_size: number
  total: number
}

export interface OnlineRefreshSubmission { operation: Operation; job: Job }
export interface OnlineInstallLog { job_id: string; status: Job['status']; text: string; truncated: boolean }
export interface OnlineTaskImportResult { script_id: string; version: string; imported: number; skipped: number; enabled: boolean; tasks: Array<{ name: string; task_id?: string; state: 'imported' | 'already_imported' }> }
export type OnlineScriptJobKind = 'scripts.online_refresh' | 'scripts.online_install'
export interface OnlineJobPage { items: Job[]; page: number; page_size: number; total: number }

const isTask = (value: unknown): value is OnlineTaskSummary => isObject(value)
  && safeText(value.name, 200, true) && safeText(value.cron, 100) && safeText(value.command, 65536, true)
  && safeText(value.remark, 2000) && safeText(value.config_path, 1000)
  && Array.isArray(value.variable_keys) && value.variable_keys.length <= 200 && value.variable_keys.every(envKey)

const isScript = (value: unknown): value is OnlineScript => isObject(value)
	&& /^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$/.test(String(value.id)) && safeText(value.name, 200, true)
	&& digest(value.version)
  && (value.type === 'raw' || value.type === 'repo') && safeText(value.link_name, 1000, true)
  && safeText(value.install, 65536)
  && categoryText(value.category)
  && safeText(value.doc_link, 2048) && Number.isSafeInteger(value.task_count) && Number(value.task_count) >= 0
  && Array.isArray(value.tasks) && value.tasks.length === value.task_count && value.tasks.every(isTask)

const isCatalog = (value: unknown, page: number, pageSize: number): value is OnlineCatalog => isObject(value)
  && isObject(value.source) && value.source.id === 'default' && safeText(value.source.url, 4096, true)
  && digest(value.source.version) && safeText(value.source.sync_status, 32) && safeText(value.source.sync_message, 200)
  && date(value.source.last_synced_at) && Number.isSafeInteger(value.page) && value.page === page
  && Number.isSafeInteger(value.page_size) && value.page_size === pageSize
  && Number.isSafeInteger(value.total) && Number(value.total) >= 0 && Number(value.total) <= 1000
  && Array.isArray(value.items) && value.items.length === Math.min(pageSize, Math.max(0, Number(value.total) - (page - 1) * pageSize))
  && value.items.every(isScript)
  && Array.isArray(value.categories) && value.categories.length <= 1001
  && value.categories.every((entry, index, list): boolean => isObject(entry) && categoryText(entry.name)
    && Number.isSafeInteger(entry.count) && Number(entry.count) > 0
    && list.findIndex(other => isObject(other) && other.name === entry.name) === index)

export const isRefreshSubmission = (value: unknown, status: number, reference: RequestRef): value is OnlineRefreshSubmission => {
  if (status !== 202 || !isObject(value) || !isOperation(value.operation) || !isJob(value.job)) return false
  const operation = value.operation
  const job = value.job
  const stateMatches = job.status === 'queued' ? operation.state === 'accepted' : operation.state === job.status
  return job.kind === 'scripts.online_refresh' && job.resource_type === 'online_source'
    && operation.kind === job.kind && operation.resource_type === job.resource_type && operation.resource_id === job.id
    && operation.request_id === reference.request_id && operation.id === job.operation_id && stateMatches
}

export async function listOnlineScripts(page: number, pageSize: number, query: string, category = '', signal?: AbortSignal): Promise<OnlineCatalog> {
  if (!Number.isSafeInteger(page) || page < 1 || page > 1000000 || !Number.isSafeInteger(pageSize) || pageSize < 1 || pageSize > 100
    || new TextEncoder().encode(query).byteLength > 200 || /[\u0000-\u001f\u007f]/u.test(query)
    || new TextEncoder().encode(category).byteLength > 200 || /[\u0000-\u001f\u007f]/u.test(category)) throw new ApiError('invalid_request')
  return api.request('online-scripts', (value, status): value is OnlineCatalog => status === 200 && isCatalog(value, page, pageSize), {
    query: { page, page_size: pageSize, q: query, ...(category ? { category } : {}) }, signal,
  })
}

export async function listOnlineScriptJobs(kind: OnlineScriptJobKind, page: number, signal?: AbortSignal): Promise<OnlineJobPage> {
  if (!['scripts.online_refresh', 'scripts.online_install'].includes(kind) || !Number.isSafeInteger(page) || page < 1 || page > 1000000) throw new ApiError('invalid_request')
  return api.request('jobs', (value, status): value is OnlineJobPage => status === 200 && isObject(value)
    && Object.keys(value).length === 4 && Array.isArray(value.items) && value.items.length <= 20 && value.items.every(isJob)
    && value.items.every(job => job.kind === kind) && Number.isSafeInteger(value.page) && value.page === page
    && value.page_size === 20 && Number.isSafeInteger(value.total) && Number(value.total) >= 0,
  { query: { kind, page, page_size: 20 }, signal })
}

export async function refreshOnlineScripts(reference: RequestRef, signal?: AbortSignal): Promise<OnlineRefreshSubmission> {
  return api.request('online-scripts/refresh', (value, status): value is OnlineRefreshSubmission => isRefreshSubmission(value, status, reference), {
    method: 'POST', body: {}, reference, signal,
  })
}

export async function installOnlineScript(scriptID: string, catalogVersion: string, reference: RequestRef, signal?: AbortSignal): Promise<OnlineRefreshSubmission> {
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$/.test(scriptID) || !digest(catalogVersion)) throw new ApiError('invalid_request')
  return api.request('online-scripts/install', (value, status): value is OnlineRefreshSubmission => {
    if (status !== 202 || !isObject(value) || Object.keys(value).length !== 2 || !isOperation(value.operation) || !isJob(value.job)) return false
    const { operation, job } = value
    const stateMatches = job.status === 'queued' ? operation.state === 'accepted' : operation.state === job.status
    return job.kind === 'scripts.online_install' && job.resource_type === 'online_script' && job.resource_id === scriptID
      && operation.kind === job.kind && operation.resource_type === job.resource_type && operation.resource_id === job.id
      && operation.request_id === reference.request_id && operation.id === job.operation_id && stateMatches
  }, { method: 'POST', body: { script_id: scriptID, catalog_version: catalogVersion }, reference, signal })
}

export async function tailOnlineInstallLog(jobID: string, lines = 200, signal?: AbortSignal): Promise<OnlineInstallLog> {
  if (!/^job_[0-9a-f]{32}$/.test(jobID) || !Number.isSafeInteger(lines) || lines < 1 || lines > 1200) throw new ApiError('invalid_request')
  return api.request(`online-scripts/installs/${jobID}/log`, (value, status): value is OnlineInstallLog => status === 200
    && isObject(value) && value.job_id === jobID && ['queued', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown'].includes(String(value.status))
    && typeof value.text === 'string' && new TextEncoder().encode(value.text).byteLength <= 256 * 1024 && typeof value.truncated === 'boolean', {
    query: { lines }, signal,
  })
}

export async function importOnlineTasks(scriptID: string, version: string, indexes: number[], enabled: boolean, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$/.test(scriptID) || !digest(version) || !indexes.length || indexes.length > 100
    || indexes.some(index => !Number.isSafeInteger(index) || index < 1) || new Set(indexes).size !== indexes.length) throw new ApiError('invalid_request')
  return api.request('online-scripts/tasks/import', (value, status): value is Operation => status === 200 && isOperation(value)
    && value.kind === 'online_scripts.tasks.import' && value.resource_type === 'online_script' && value.resource_id === scriptID
    && value.request_id === reference.request_id && value.state === 'succeeded' && isObject(value.result)
    && value.result.script_id === scriptID && value.result.version === version
    && Number.isSafeInteger(value.result.imported) && Number(value.result.imported) >= 0
    && Number.isSafeInteger(value.result.skipped) && Number(value.result.skipped) >= 0
    && value.result.enabled === enabled && Array.isArray(value.result.tasks)
    && value.result.tasks.length === indexes.length && value.result.tasks.every(task => isObject(task) && safeText(task.name, 200, true)
      && (task.state === 'imported' ? typeof task.task_id === 'string' && /^task_[0-9a-f]{32}$/.test(task.task_id)
        : task.state === 'already_imported' && task.task_id === undefined)), {
    method: 'POST', body: { script_id: scriptID, expected_version: version, task_indexes: [...indexes].sort((a, b) => a - b), enabled }, reference, signal,
  })
}
