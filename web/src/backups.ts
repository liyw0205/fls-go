import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface BackupPreview {
  format_version: number
  created_at: string
  schema_version: number
  total_bytes: number
  entry_count: number
}

const isPreview = (value: unknown): value is BackupPreview => isObject(value)
  && Object.keys(value).length === 5
  && value.format_version === 1
  && typeof value.created_at === 'string' && Number.isFinite(Date.parse(value.created_at))
  && Number.isSafeInteger(value.schema_version) && Number(value.schema_version) > 0
  && Number.isSafeInteger(value.total_bytes) && Number(value.total_bytes) >= 100 && Number(value.total_bytes) <= 64 * 1024 * 1024
  && Number.isSafeInteger(value.entry_count) && Number(value.entry_count) >= 6 && Number(value.entry_count) <= 50000

export async function previewBusinessBackup(file: File, signal?: AbortSignal): Promise<BackupPreview> {
  if (!file || file.size < 22 || file.size > 64 * 1024 * 1024) throw new ApiError('invalid_request')
  const body = new FormData()
  body.append('archive', file, file.name)
  return api.request('backups/preview', (value, status): value is BackupPreview => status === 200 && isPreview(value), {
    method: 'POST', body, signal, timeout: 120000,
  })
}

export interface BackupRestoreResult {
  restore_id: string
  activated: false
  preview?: BackupPreview
}

export function isBackupRestoreResult(value: unknown, operationId: string): value is BackupRestoreResult {
  return isObject(value) && Object.keys(value).every(key => ['restore_id', 'activated', 'preview'].includes(key))
    && value.restore_id === `restore-${operationId}` && /^op_[0-9a-f]{32}$/.test(operationId) && value.activated === false
    && (!Object.hasOwn(value, 'preview') || isPreview(value.preview))
}

export function isBackupRestoreOperation(value: unknown): value is Operation {
  if (!isOperation(value) || value.kind !== 'backups.restore' || value.resource_type !== 'backup_restore') return false
  if (value.resource_id === null) return ['prepared', 'accepted', 'running', 'unknown'].includes(value.state)
    && isObject(value.result) && Object.keys(value.result).length === 0
  return value.resource_id === `restore-${value.id}` && isBackupRestoreResult(value.result, value.id)
    && (value.state === 'succeeded' ? Object.hasOwn(value.result, 'preview')
      : ['failed', 'unknown'].includes(value.state) && !Object.hasOwn(value.result, 'preview'))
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

export async function restoreBusinessBackup(file: File, sha256: string, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!(file instanceof File) || file.size < 22 || file.size > 64 * 1024 * 1024 || !/^[0-9a-f]{64}$/.test(sha256)) throw new ApiError('invalid_request')
  return api.request('backups/restore', (value, status): value is Operation => isBackupRestoreOperation(value)
    && (status === 200 && ['succeeded', 'failed'].includes(value.state)
      || status === 202 && ['prepared', 'accepted', 'running', 'unknown'].includes(value.state)), {
    method: 'POST', body: file, reference, signal, timeout: 120000,
    backupRestore: { sha256, confirm: 'new-isolated-root' },
  })
}

export async function getBackupRestoreByRequest(requestId: string, signal?: AbortSignal): Promise<Operation> {
  if (!/^[0-9a-f]{32}$/.test(requestId)) throw new ApiError('invalid_request')
  // A principal-scoped alias lookup returns the original operation and its request ID.
  return api.request(`operations/by-request/${requestId}`, (value, status): value is Operation => status === 200
    && isBackupRestoreOperation(value), { signal })
}
