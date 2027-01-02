import { api, ApiError, type RequestRef } from './api'
import { isObject, type Operation } from './models'
import { isBackupRestoreOperation, type BackupContent, type BackupStorageItem } from './backups'

// WebDAV 配置与远端文件。密码绝不回显：客户端只保存 password_set 与本次
// 表单内存中输入的新密码；新密码不写入 localStorage。
export interface WebDAVTestResult {
  at: string
  ok: boolean
  code: string
  message: string
  latency_ms: number
}

export interface WebDAVConfig {
  endpoint: string
  directory: string
  username: string
  password_set: boolean
  enabled: boolean
  revision: number
  updated_at: string
  last_test: WebDAVTestResult | null
}

export interface WebDAVConfigInput {
  endpoint: string
  directory: string
  username: string
  password: string | null
  clear_password: boolean
  enabled: boolean
  revision: number
}

export interface WebDAVFile {
  name: string
  size: number
  modified_at: string
}

export interface WebDAVScheduleInput {
  enabled: boolean
  daily_at: string
  keep_count: number
  revision: number
}

export interface WebDAVSchedule extends WebDAVScheduleInput {
  timezone: string
  last_result: { at: string; ok: boolean; code: string; message: string; name: string } | null
  receipt?: Operation
}

function validSchedule(value: unknown): value is WebDAVScheduleInput {
  return isObject(value) && typeof value.enabled === 'boolean'
    && typeof value.daily_at === 'string' && /^(?:[01]\d|2[0-3]):[0-5]\d$/.test(value.daily_at)
    && Number.isSafeInteger(value.keep_count) && Number(value.keep_count) >= 1
    && Number.isSafeInteger(value.revision) && Number(value.revision) >= 0
}

function scheduleResponse(value: unknown, status: number): value is WebDAVSchedule {
  if (status !== 200 || !isObject(value) || !validSchedule(value) || typeof value.timezone !== 'string') return false
  if (value.receipt !== undefined && !isObject(value.receipt)) return false
  const result = value.last_result
  return result === null || isObject(result) && typeof result.at === 'string' && Number.isFinite(Date.parse(result.at))
    && typeof result.ok === 'boolean' && typeof result.code === 'string' && typeof result.message === 'string' && typeof result.name === 'string'
}

export function getWebDAVSchedule(signal?: AbortSignal): Promise<WebDAVSchedule> {
  return api.request('backups/webdav/schedule', scheduleResponse, { signal })
}

export async function saveWebDAVSchedule(input: WebDAVScheduleInput, reference: RequestRef, signal?: AbortSignal): Promise<WebDAVSchedule> {
  if (!validSchedule(input)) throw new ApiError('invalid_request')
  const { enabled, daily_at, keep_count, revision } = input
  return api.request('backups/webdav/schedule', scheduleResponse, {
    method: 'PUT', body: { enabled, daily_at, keep_count, revision }, reference, signal,
  })
}

const archiveName = (value: unknown): value is string => typeof value === 'string'
  && (/^backup-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}\.zip$/.test(value) || /^[A-Za-z0-9][A-Za-z0-9._-]{0,199}\.zip$/.test(value))
const controlChars = /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/u
const dateText = (value: unknown) => value === '' || typeof value === 'string' && Number.isFinite(Date.parse(value))

const isTestResult = (value: unknown): value is WebDAVTestResult => isObject(value)
  && typeof value.at === 'string' && typeof value.ok === 'boolean'
  && typeof value.code === 'string' && typeof value.message === 'string' && value.message.length <= 1024
  && typeof value.latency_ms === 'number' && Number.isFinite(value.latency_ms) && value.latency_ms >= 0

export function isWebDAVConfig(value: unknown): value is WebDAVConfig {
  if (!isObject(value)) return false
  if (Object.hasOwn(value, 'password')) return false
  return typeof value.endpoint === 'string' && value.endpoint.length <= 2048 && !controlChars.test(value.endpoint)
    && typeof value.directory === 'string' && value.directory.length <= 1024 && !controlChars.test(value.directory)
    && typeof value.username === 'string' && value.username.length <= 200 && !controlChars.test(value.username)
    && typeof value.password_set === 'boolean' && typeof value.enabled === 'boolean'
    && Number.isSafeInteger(value.revision) && Number(value.revision) >= 0
    && (value.updated_at === '' || typeof value.updated_at === 'string' && Number.isFinite(Date.parse(value.updated_at)))
    && (value.last_test === null || isTestResult(value.last_test))
}

const isWebDAVFile = (value: unknown): value is WebDAVFile => isObject(value)
  && typeof value.name === 'string' && value.name.length <= 200 && !controlChars.test(value.name) && !value.name.includes('/')
  && Number.isSafeInteger(value.size) && Number(value.size) >= 0
  && dateText(value.modified_at)

export function isRemoteBackupName(name: string): boolean {
  return typeof name === 'string' && name.length <= 200 && !name.includes('/') && archiveName(name)
}

export async function getWebDAVConfig(signal?: AbortSignal): Promise<WebDAVConfig> {
  return api.request('backups/webdav', (value, status): value is WebDAVConfig => status === 200 && isWebDAVConfig(value), { signal })
}

export async function saveWebDAVConfig(input: WebDAVConfigInput, reference: RequestRef, signal?: AbortSignal): Promise<WebDAVConfig> {
  return api.request('backups/webdav', (value, status): value is WebDAVConfig => status === 200 && isWebDAVConfig(value), {
    method: 'PUT', body: input, reference, signal, timeout: 60000,
  })
}

export async function testWebDAVConnection(input: WebDAVConfigInput | null, reference: RequestRef, signal?: AbortSignal): Promise<WebDAVTestResult> {
  return api.request('backups/webdav/test', (value, status): value is WebDAVTestResult => status === 200 && isTestResult(value), {
    method: 'POST', body: input ?? {}, reference, signal, timeout: 180000,
  })
}

export async function listWebDAVFiles(signal?: AbortSignal): Promise<WebDAVFile[]> {
  const value = await api.request('backups/webdav/files', (body, status): body is { items: WebDAVFile[] } => status === 200
    && isObject(body) && Array.isArray(body.items) && body.items.length <= 1000 && body.items.every(isWebDAVFile), { signal, timeout: 60000 })
  return value.items
}

export async function pushWebDAVBackup(input: { name?: string; create?: boolean; contents?: BackupContent[] }, reference: RequestRef, signal?: AbortSignal): Promise<{ file: WebDAVFile; local: BackupStorageItem | null }> {
  const payload: Record<string, unknown> = {}
  if (input.name) payload.name = input.name
  if (input.create) payload.create = true
  if (input.contents) payload.contents = input.contents
  return api.request('backups/webdav/push', (body, status): body is { file: WebDAVFile; local: BackupStorageItem | null } => status === 201 && isObject(body)
    && isWebDAVFile(body.file) && (body.local === null || isObject(body.local) && typeof body.local.name === 'string'), {
    method: 'POST', body: payload, reference, signal, timeout: 600000,
  })
}

export async function restoreWebDAVBackup(name: string, contents: BackupContent[], reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!isRemoteBackupName(name) || !Array.isArray(contents) || contents.length === 0) throw new ApiError('invalid_request')
  return api.request('backups/webdav/restore', (body, status): body is Operation => isBackupRestoreOperation(body)
    && (status === 200 && ['succeeded', 'failed'].includes(body.state)
      || status === 202 && ['prepared', 'accepted', 'running', 'unknown'].includes(body.state)), {
    method: 'POST', body: { name, contents }, reference, signal, timeout: 600000,
  })
}

export async function deleteWebDAVFile(name: string, reference: RequestRef, signal?: AbortSignal): Promise<void> {
  if (!name || name.length > 200 || name.includes('/')) throw new ApiError('invalid_request')
  await api.request('backups/webdav/delete', (body, status): body is { deleted: boolean } => status === 200
    && isObject(body) && body.deleted === true, { method: 'POST', body: { name }, reference, signal, timeout: 60000 })
}
