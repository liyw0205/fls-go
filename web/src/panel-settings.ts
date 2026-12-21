import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface PanelSettings {
  revision: number
  timezone_offset_hours: number
  panel_time_offset_seconds: number
  task_timeout_seconds: number
  random_delay_seconds: number
  max_active_runs: number
  max_queued_runs: number
  enabled_types: Record<'py' | 'sh' | 'js' | 'ts' | 'ps1' | 'bat' | 'php' | 'rb' | 'pl' | 'lua' | 'jar', boolean>
}

export const scriptTypes = ['py', 'sh', 'js', 'ts', 'ps1', 'bat', 'php', 'rb', 'pl', 'lua', 'jar'] as const

export function clonePanelSettings(settings: PanelSettings): PanelSettings {
  return { ...settings, enabled_types: { ...settings.enabled_types } }
}

const integer = (value: unknown, min: number, max: number): value is number =>
  Number.isSafeInteger(value) && Number(value) >= min && Number(value) <= max
const fields = [
  'revision', 'timezone_offset_hours', 'panel_time_offset_seconds', 'task_timeout_seconds',
  'random_delay_seconds', 'max_active_runs', 'max_queued_runs', 'enabled_types',
] as const

export function isPanelSettings(value: unknown): value is PanelSettings {
  const types = isObject(value) ? value.enabled_types : undefined
  return isObject(value) && Object.keys(value).length === fields.length && fields.every(key => Object.hasOwn(value, key))
    && integer(value.revision, 1, Number.MAX_SAFE_INTEGER)
    && integer(value.timezone_offset_hours, -23, 23)
    && integer(value.panel_time_offset_seconds, -9223372036, 9223372036)
    && integer(value.task_timeout_seconds, 0, 9223372036)
    && integer(value.random_delay_seconds, 0, 120)
    && integer(value.max_active_runs, 1, 32) && integer(value.max_queued_runs, 1, 100)
    && isObject(types) && Object.keys(types).length === scriptTypes.length
    && scriptTypes.every(type => typeof types[type] === 'boolean')
}

export async function readPanelSettings(signal?: AbortSignal): Promise<PanelSettings> {
  return api.request('settings/panel', (value, status): value is PanelSettings => status === 200 && isPanelSettings(value), { signal })
}

export async function writePanelSettings(input: PanelSettings, reference: RequestRef): Promise<Operation> {
  if (!isPanelSettings(input) || input.revision === Number.MAX_SAFE_INTEGER) throw new ApiError('invalid_request')
  return api.request('settings/panel', (data, status): data is Operation => {
    if (status !== 200 || !isOperation(data) || data.request_id !== reference.request_id || data.kind !== 'settings.panel.update'
      || data.resource_type !== 'settings' || data.resource_id !== 'panel' || data.state !== 'succeeded' || !isObject(data.result)
      || Object.keys(data.result).length !== 2 || !isPanelSettings(data.result.settings)
      || data.result.settings.revision !== input.revision + 1 || !isObject(data.result.scheduler_apply)
      || Object.keys(data.result.scheduler_apply).length !== 2 || data.result.scheduler_apply.state !== 'pending'
      || data.result.scheduler_apply.code !== 'scheduler_pending') return false
    return true
  }, { method: 'PUT', reference, body: input })
}
