import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'
import { locale, msg } from './i18n'

export const backupContentCategories = ['database', 'data', 'secrets', 'scripts', 'log'] as const
export type BackupContent = typeof backupContentCategories[number]
export const backupContentLabels: Record<BackupContent, string> = {
  database: '数据库（含实例密钥）',
  data: '其他数据文件',
  secrets: '其他密钥文件',
  scripts: '脚本文件',
  log: '日志文件',
}
export const backupContentHints: Record<BackupContent, string> = {
  database: '任务、渠道、运行记录等全部数据库内容，以及解密所需的实例密钥',
  data: '数据目录中的其他文件（不含数据库本体）',
  secrets: '除实例密钥之外保存的密钥文件',
  scripts: '脚本目录中的全部文件和文件夹',
  log: '日志目录中的全部文件',
}
export function describeBackupContents(contents: BackupContent[]): string {
  return contents.map(category => msg(backupContentLabels[category])).join(locale.value === 'zh-CN' ? '、' : ', ')
}

const isContent = (value: unknown): value is BackupContent => backupContentCategories.includes(value as BackupContent)
const isContentList = (value: unknown): value is BackupContent[] => Array.isArray(value) && value.length <= backupContentCategories.length
  && value.every(isContent) && new Set(value).size === value.length

export interface BackupPreview {
  format_version: number
  created_at: string
  schema_version: number
  total_bytes: number
  entry_count: number
  contents: BackupContent[]
}

const isPreview = (value: unknown, maxBytes = 64 * 1024 * 1024): value is BackupPreview => isObject(value)
  && value.format_version === 1
  && !Object.hasOwn(value, 'key_digest') && !Object.hasOwn(value, 'key_sha256') && !Object.hasOwn(value, 'entries')
  && typeof value.created_at === 'string' && Number.isFinite(Date.parse(value.created_at))
  && Number.isSafeInteger(value.schema_version) && Number(value.schema_version) > 0
  && Number.isSafeInteger(value.total_bytes) && Number(value.total_bytes) >= 0 && Number(value.total_bytes) <= maxBytes
  && Number.isSafeInteger(value.entry_count) && Number(value.entry_count) >= 5 && Number(value.entry_count) <= 50000
  && isContentList(value.contents) && value.contents.length > 0
  && (!value.contents.includes('database') || Number(value.total_bytes) >= 100 && Number(value.entry_count) >= 6)

export interface BackupStorageItem {
  name: string
  size: number
  created_at: string
  contents: BackupContent[]
}
export interface BackupStoragePage { items: BackupStorageItem[]; limit: number }

const isStorageItem = (value: unknown): value is BackupStorageItem => isObject(value)
  && /^backup-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}\.zip$/.test(String(value.name))
  && Number.isSafeInteger(value.size) && Number(value.size) > 0
  && typeof value.created_at === 'string' && Number.isFinite(Date.parse(value.created_at))
  && isContentList(value.contents)
const isStoragePage = (value: unknown): value is BackupStoragePage => isObject(value)
  && Array.isArray(value.items) && value.items.length <= 1000 && value.items.every(isStorageItem)
  && Number.isSafeInteger(value.limit) && Number(value.limit) >= 5 && Number(value.limit) <= 1000

export async function previewBusinessBackup(file: File, signal?: AbortSignal): Promise<BackupPreview> {
  if (!file || file.size < 22 || file.size > 64 * 1024 * 1024) throw new ApiError('invalid_request')
  const body = new FormData()
  body.append('archive', file, file.name)
  return api.request('backups/preview', (value, status): value is BackupPreview => status === 200 && isPreview(value), {
    method: 'POST', body, signal, timeout: 120000,
  })
}

export async function listBackups(signal?: AbortSignal): Promise<BackupStoragePage> {
  return api.request('backups', (value, status): value is BackupStoragePage => status === 200 && isStoragePage(value), { signal })
}

export async function createBackup(contents: BackupContent[], reference: RequestRef, signal?: AbortSignal): Promise<BackupStoragePage> {
  if (!isContentList(contents) || contents.length === 0) throw new ApiError('invalid_request')
  return api.request('backups', (value, status): value is BackupStoragePage => status === 201 && isObject(value)
    && isStoragePage({ items: value.items, limit: value.limit }), {
    method: 'POST', body: { contents }, reference, signal, timeout: 600000,
  })
}

export async function deleteBackup(name: string, reference: RequestRef, signal?: AbortSignal): Promise<void> {
  if (!/^backup-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}\.zip$/.test(name)) throw new ApiError('invalid_request')
  await api.request(`backups/${name}`, (value, status): value is { deleted: boolean } => status === 200 && isObject(value)
    && value.deleted === true, { method: 'DELETE', body: {}, reference, signal })
}

export function backupDownloadURL(name: string): string {
  if (!/^backup-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}\.zip$/.test(name)) throw new ApiError('invalid_request')
  return `/api/v1/backups/${name}/download`
}

export interface BackupRestoreResult {
  restore_id: string
  activated: boolean
  preview?: BackupPreview
}

export function isBackupRestoreResult(value: unknown, operationId: string): value is BackupRestoreResult {
  return isObject(value)
    && typeof value.restore_id === 'string' && /^restore-op_[0-9a-f]{32}$/.test(value.restore_id)
    && (operationId === '' || value.restore_id === `restore-${operationId}`)
    && typeof value.activated === 'boolean'
    && (!Object.hasOwn(value, 'preview') || isPreview(value.preview, 8 * 1024 ** 3))
}

export function isBackupRestoreOperation(value: unknown): value is Operation {
  if (!isOperation(value) || value.kind !== 'backups.restore' || value.resource_type !== 'backup_restore') return false
  if (value.resource_id === null) {
    return ['prepared', 'accepted', 'running', 'unknown'].includes(value.state) && isObject(value.result)
  }
  if (!isBackupRestoreResult(value.result, value.id) || value.resource_id !== value.result.restore_id) return false
  if (value.state === 'succeeded') return value.result.activated === true || Object.hasOwn(value.result, 'preview')
  return ['prepared', 'accepted', 'running', 'failed', 'unknown'].includes(value.state)
}

/** Hash the same immutable File that will be uploaded; never retain its bytes or digest in storage. */
export async function hashBusinessBackup(file: File, signal?: AbortSignal): Promise<string> {
  if (!(file instanceof File) || file.size < 22 || file.size > 64 * 1024 * 1024) throw new ApiError('invalid_request')
  if (signal?.aborted) throw new ApiError('cancelled')
  const bytes = await file.arrayBuffer()
  if (signal?.aborted) throw new ApiError('cancelled')
  const digest = await crypto.subtle.digest('SHA-256', bytes)
  if (signal?.aborted) throw new ApiError('cancelled')
  return Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, '0')).join('')
}

export async function restoreBusinessBackup(file: File, sha256: string, reference: RequestRef, signal?: AbortSignal, contents?: BackupContent[]): Promise<Operation> {
  if (!(file instanceof File) || file.size < 22 || file.size > 64 * 1024 * 1024 || !/^[0-9a-f]{64}$/.test(sha256)) throw new ApiError('invalid_request')
  if (contents !== undefined && (!isContentList(contents) || contents.length === 0)) throw new ApiError('invalid_request')
  return api.request('backups/restore', (value, status): value is Operation => isBackupRestoreOperation(value)
    && (status === 200 && ['succeeded', 'failed'].includes(value.state)
      || status === 202 && ['prepared', 'accepted', 'running', 'unknown'].includes(value.state)), {
    method: 'POST', body: file, reference, signal, timeout: 120000,
    backupRestore: { sha256, confirm: 'new-isolated-root', ...(contents ? { contents } : {}) },
  })
}

export async function restoreStoredBackup(name: string, contents: BackupContent[], reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!/^backup-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}\.zip$/.test(name) || !isContentList(contents) || contents.length === 0) throw new ApiError('invalid_request')
  return api.request(`backups/${name}/restore`, (value, status): value is Operation => isBackupRestoreOperation(value)
    && (status === 200 && ['succeeded', 'failed'].includes(value.state)
      || status === 202 && ['prepared', 'accepted', 'running', 'unknown'].includes(value.state)), {
    method: 'POST', body: { contents }, reference, signal, timeout: 600000,
  })
}

export async function getBackupRestoreByRequest(requestId: string, signal?: AbortSignal): Promise<Operation> {
  if (!/^[0-9a-f]{32}$/.test(requestId)) throw new ApiError('invalid_request')
  // A principal-scoped alias lookup returns the original operation and its request ID.
  return api.request(`operations/by-request/${requestId}`, (value, status): value is Operation => status === 200
    && isBackupRestoreOperation(value), { signal })
}
