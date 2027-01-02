import { msg } from './i18n'

export interface Health {
  status: 'ok'
  version: string
  commit: string
  platform: string
  instance_id: string
  started_at: string
  web_sha256: string
  go_version: string
  build_time: string
  schema_min: number
  schema_max: number
}

export class HealthError extends Error {
  constructor(readonly source: string, readonly kind: 'read_error' | 'offline', readonly params?: Record<string, number>) {
    super(msg(source, params))
  }
}

export async function fetchHealth(signal: AbortSignal): Promise<Health> {
  let response: Response
  try {
    response = await fetch('/api/v1/health', { signal: AbortSignal.any([signal, AbortSignal.timeout(8000)]), cache: 'no-store', credentials: 'same-origin' })
  } catch (error) {
    if (signal.aborted) throw error
    if (error instanceof DOMException && error.name === 'TimeoutError') throw new HealthError('服务检测超时，请稍后重试。', 'read_error')
    throw new HealthError('无法连接服务。', 'offline')
  }
  if (!response.ok) throw new HealthError('服务检测失败（状态码 {status}）。', 'read_error', { status: response.status })
  let payload: unknown
  try {
    payload = await response.json()
  } catch {
    throw new HealthError('服务返回的内容无法识别。', 'read_error')
  }
  if (!isHealthResponse(payload)) throw new HealthError('服务返回的状态信息无法识别。', 'read_error')
  return payload.data
}

function isHealthResponse(value: unknown): value is { ok: true; data: Health } {
  if (!value || typeof value !== 'object' || !('ok' in value) || value.ok !== true || !('data' in value)) return false
  const data = value.data
  if (!data || typeof data !== 'object' || !('status' in data) || data.status !== 'ok') return false
  const strings = ['version', 'commit', 'platform', 'instance_id', 'started_at', 'web_sha256', 'go_version', 'build_time']
  if (!strings.every(key => key in data && typeof Reflect.get(data, key) === 'string' && Reflect.get(data, key).length > 0)) return false
  return 'schema_min' in data && Number.isInteger(data.schema_min) && 'schema_max' in data && Number.isInteger(data.schema_max)
}
