import { api, ApiError } from './api'
import { isObject } from './models'

export interface ScheduleRun { virtual_at: string; real_at: string }
export interface SchedulePreview {
  cron: string
  timezone_offset_hours: number
  panel_time_offset_seconds: number
  next: ScheduleRun[]
}

const isDate = (value: unknown): value is string => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
const isRun = (value: unknown): value is ScheduleRun => isObject(value)
  && isDate(value.virtual_at) && isDate(value.real_at)

export function validCronInput(value: string): boolean {
  const trimmed = value.trim()
  return trimmed.length > 0 && new TextEncoder().encode(trimmed).byteLength <= 300 && !trimmed.includes('\u0000')
}

// Lenient reader: only the fields the form displays are required.
export function isSchedulePreview(value: unknown): value is SchedulePreview {
  return isObject(value)
    && typeof value.cron === 'string'
    && Number.isSafeInteger(value.timezone_offset_hours)
    && Number.isSafeInteger(value.panel_time_offset_seconds)
    && Array.isArray(value.next) && value.next.length >= 1 && value.next.length <= 20 && value.next.every(isRun)
}

export function previewSchedule(cron: string, signal?: AbortSignal, count = 5): Promise<SchedulePreview> {
  if (!validCronInput(cron) || !Number.isSafeInteger(count) || count < 1 || count > 20) throw new ApiError('invalid_request')
  return api.request('schedule/preview', (value, status): value is SchedulePreview => status === 200 && isSchedulePreview(value), {
    query: { cron: cron.trim(), count },
    signal,
  })
}
