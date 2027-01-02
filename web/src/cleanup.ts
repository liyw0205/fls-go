import { api, ApiError, type RequestRef } from './api'
import { msg } from './i18n'
import { isObject } from './models'

// 运行历史与后台作业记录自动清理。0 表示关闭；正在运行、结果未知或
// 旧版迁移账本中的记录不会被清理，任务定义本身永不在清理范围内。
export interface CleanupResult {
  at: string
  runs_deleted: number
  jobs_deleted: number
  logs_deleted: number
  receipts_archived?: number
  duration_ms: number
}

interface ReceiptCapacity {
  operations: number
  requests: number
  max_operations: number
  max_requests: number
  archived: number
}

export interface CleanupSettings {
  history_days: number
  receipt_days?: number
  capacity?: ReceiptCapacity
  revision: number
  last_result: CleanupResult | null
  updated_at: string
}

export function cleanupErrorMessage(cause: unknown): string {
  if (!(cause instanceof ApiError)) return msg('无法完成清理设置操作，请稍后重试。')
  if (cause.code === 'cleanup_disabled') return msg('请先设置至少一项大于 0 的保留天数。')
  if (cause.kind === 'conflict') return msg('清理设置已在别处更新，请刷新后再保存。')
  if (cause.kind === 'unknown') return msg('清理结果暂时无法确认，请刷新后查看上次清理记录。')
  if (cause.kind === 'read_error') return msg('清理设置加载失败，请刷新后重试。')
  return msg(cause.message)
}

const nonNegativeInt = (value: unknown) => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
export const validRetentionDays = (value: unknown) => typeof value === 'number' && nonNegativeInt(value) && value <= 3650

function isReceiptCapacity(value: unknown): value is ReceiptCapacity {
  return isObject(value) && nonNegativeInt(value.operations) && nonNegativeInt(value.requests)
    && nonNegativeInt(value.max_operations) && value.max_operations !== 0
    && nonNegativeInt(value.max_requests) && value.max_requests !== 0 && nonNegativeInt(value.archived)
}

export function isCleanupResult(value: unknown): value is CleanupResult {
  return isObject(value) && typeof value.at === 'string' && value.at !== ''
    && nonNegativeInt(value.runs_deleted) && nonNegativeInt(value.jobs_deleted)
    && nonNegativeInt(value.logs_deleted) && nonNegativeInt(value.duration_ms)
    && (value.receipts_archived === undefined || nonNegativeInt(value.receipts_archived))
}

export function isCleanupSettings(value: unknown): value is CleanupSettings {
  return isObject(value) && validRetentionDays(value.history_days)
    && (value.receipt_days === undefined || validRetentionDays(value.receipt_days))
    && (value.capacity === undefined || isReceiptCapacity(value.capacity))
    && typeof value.revision === 'number' && Number.isSafeInteger(value.revision) && value.revision >= 0
    && (value.last_result === null || isCleanupResult(value.last_result))
    && (value.updated_at === '' || typeof value.updated_at === 'string')
}

export async function getCleanupSettings(signal?: AbortSignal): Promise<CleanupSettings> {
  return api.request('cleanup', (value, status): value is CleanupSettings => status === 200 && isCleanupSettings(value), { signal })
}

export async function saveCleanupSettings(days: number | Pick<CleanupSettings, 'history_days' | 'receipt_days'>, revision: number, reference: RequestRef, signal?: AbortSignal): Promise<CleanupSettings> {
  const { history_days, receipt_days } = typeof days === 'number' ? { history_days: days, receipt_days: undefined } : days
  if (!validRetentionDays(history_days) || (receipt_days !== undefined && !validRetentionDays(receipt_days))) throw new ApiError('invalid_request')
  return api.request('cleanup', (value, status): value is CleanupSettings => status === 200 && isCleanupSettings(value), {
    method: 'PUT', body: { history_days, receipt_days, revision }, reference, signal, timeout: 60000,
  })
}

export async function runCleanupNow(reference: RequestRef, signal?: AbortSignal): Promise<CleanupResult> {
  return api.request('cleanup/run', (value, status): value is CleanupResult => status === 200 && isCleanupResult(value), {
    method: 'POST', body: {}, reference, signal, timeout: 180000,
  })
}
