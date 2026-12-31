import { api, ApiError, type RequestRef } from './api'
import { isObject } from './models'

// 运行历史与后台作业记录自动清理。0 表示关闭；正在运行、结果未知或
// 旧版迁移账本中的记录不会被清理，任务定义本身永不在清理范围内。
export interface CleanupResult {
  at: string
  runs_deleted: number
  jobs_deleted: number
  logs_deleted: number
  duration_ms: number
}

export interface CleanupSettings {
  history_days: number
  revision: number
  last_result: CleanupResult | null
  updated_at: string
}

const nonNegativeInt = (value: unknown) => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0

export function isCleanupResult(value: unknown): value is CleanupResult {
  return isObject(value) && typeof value.at === 'string' && value.at !== ''
    && nonNegativeInt(value.runs_deleted) && nonNegativeInt(value.jobs_deleted)
    && nonNegativeInt(value.logs_deleted) && nonNegativeInt(value.duration_ms)
}

export function isCleanupSettings(value: unknown): value is CleanupSettings {
  return isObject(value) && typeof value.history_days === 'number' && Number.isInteger(value.history_days)
    && value.history_days >= 0 && value.history_days <= 3650
    && typeof value.revision === 'number' && Number.isSafeInteger(value.revision) && value.revision >= 0
    && (value.last_result === null || isCleanupResult(value.last_result))
    && (value.updated_at === '' || typeof value.updated_at === 'string')
}

export async function getCleanupSettings(signal?: AbortSignal): Promise<CleanupSettings> {
  return api.request('cleanup', (value, status): value is CleanupSettings => status === 200 && isCleanupSettings(value), { signal })
}

export async function saveCleanupSettings(days: number, revision: number, reference: RequestRef, signal?: AbortSignal): Promise<CleanupSettings> {
  if (!Number.isInteger(days) || days < 0 || days > 3650) throw new ApiError('invalid_request')
  return api.request('cleanup', (value, status): value is CleanupSettings => status === 200 && isCleanupSettings(value), {
    method: 'PUT', body: { history_days: days, revision }, reference, signal, timeout: 60000,
  })
}

export async function runCleanupNow(reference: RequestRef, signal?: AbortSignal): Promise<CleanupResult> {
  return api.request('cleanup/run', (value, status): value is CleanupResult => status === 200 && isCleanupResult(value), {
    method: 'POST', body: {}, reference, signal, timeout: 180000,
  })
}
