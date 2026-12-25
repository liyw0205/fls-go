import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface LogEntry {
  id: string
  source: string
  resource_type: string
  name: string
  status: string
  created_at: string
  size: number
  version: string
  available: boolean
  deletable: boolean
}

export interface LogPage { items: LogEntry[]; page: number; page_size: number; total: number }
export interface LogTail { id: string; text: string; truncated: boolean }
export interface LogPolicy { retention_days: number; revision: number; updated_at: string | null }
export interface PolicyUpdate { operation: Operation; policy: LogPolicy }

const idPattern = /^log_[a-f0-9]{32}$/
const date = (value: unknown) => typeof value === 'string' && Number.isFinite(Date.parse(value))
const version = (value: unknown) => typeof value === 'string' && /^[a-f0-9]{64}$/.test(value)

function isEntry(value: unknown): value is LogEntry {
  return isObject(value) && Object.keys(value).length === 10
    && idPattern.test(String(value.id)) && typeof value.source === 'string' && value.source.length > 0
    && typeof value.resource_type === 'string' && typeof value.name === 'string' && typeof value.status === 'string'
    && date(value.created_at) && Number.isSafeInteger(value.size) && Number(value.size) >= 0
    && version(value.version) && typeof value.available === 'boolean' && typeof value.deletable === 'boolean'
}

function isPage(value: unknown): value is LogPage {
  return isObject(value) && Object.keys(value).length === 4 && Array.isArray(value.items)
    && Number.isSafeInteger(value.page) && Number(value.page) >= 1
    && Number.isSafeInteger(value.page_size) && Number(value.page_size) >= 1 && Number(value.page_size) <= 100
    && Number.isSafeInteger(value.total) && Number(value.total) >= 0 && value.items.length <= Number(value.page_size)
    && value.items.every(isEntry)
}

function isTail(value: unknown): value is LogTail {
  return isObject(value) && Object.keys(value).length === 3 && typeof value.id === 'string' && idPattern.test(value.id)
    && typeof value.text === 'string' && new TextEncoder().encode(value.text).byteLength <= 256 * 1024 && typeof value.truncated === 'boolean'
}

function isPolicy(value: unknown): value is LogPolicy {
  return isObject(value) && Object.keys(value).length === 3
    && Number.isSafeInteger(value.retention_days) && Number(value.retention_days) >= 0 && Number(value.retention_days) <= 3650
    && Number.isSafeInteger(value.revision) && Number(value.revision) >= 0
    && (value.updated_at === null || date(value.updated_at))
}

export async function listLogs(query: string, page: number, signal?: AbortSignal): Promise<LogPage> {
  if (new TextEncoder().encode(query).byteLength > 200 || !Number.isSafeInteger(page) || page < 1 || page > 1000000) throw new ApiError('invalid_request')
  return api.request('logs', (value, status): value is LogPage => status === 200 && isPage(value), { signal, query: { q: query, page, page_size: 20 } })
}

export async function tailLog(id: string, signal?: AbortSignal): Promise<LogTail> {
  return tailLogLines(id, 200, signal)
}

export async function tailLogLines(id: string, lines: number, signal?: AbortSignal): Promise<LogTail> {
  if (!idPattern.test(id) || !Number.isSafeInteger(lines) || lines < 1 || lines > 1200) throw new ApiError('invalid_request')
  return api.request(`logs/${id}/tail`, (value, status): value is LogTail => status === 200 && isTail(value), { signal, query: { lines } })
}

export async function getLogPolicy(signal?: AbortSignal): Promise<LogPolicy> {
  return api.request('logs/policy', (value, status): value is LogPolicy => status === 200 && isPolicy(value), { signal })
}

function isPolicyUpdate(value: unknown, status: number, reference: RequestRef): value is PolicyUpdate {
  return status === 200 && isObject(value) && Object.keys(value).length === 2 && isOperation(value.operation)
    && value.operation.request_id === reference.request_id && value.operation.kind === 'logs.policy.update' && isPolicy(value.policy)
}

export async function setLogPolicy(policy: LogPolicy, reference: RequestRef): Promise<PolicyUpdate> {
  if (!isPolicy(policy) || !/^[0-9a-f]{32}$/.test(reference.request_id) || !/^[0-9a-f]{32}$/.test(reference.idempotency_key)) throw new ApiError('invalid_request')
  return api.request('logs/policy', (value, status): value is PolicyUpdate => isPolicyUpdate(value, status, reference), {
    method: 'PUT', body: { retention_days: policy.retention_days, revision: policy.revision }, reference,
  })
}

export async function deleteLog(id: string, fileVersion: string, reference: RequestRef): Promise<Operation> {
  if (!idPattern.test(id) || !version(fileVersion) || !/^[0-9a-f]{32}$/.test(reference.request_id) || !/^[0-9a-f]{32}$/.test(reference.idempotency_key)) throw new ApiError('invalid_request')
  return api.request(`logs/${id}`, (value, status): value is Operation => status === 200 && isOperation(value)
    && value.request_id === reference.request_id && value.kind === 'logs.delete' && value.resource_id === id, {
    method: 'DELETE', body: { version: fileVersion }, reference,
  })
}
