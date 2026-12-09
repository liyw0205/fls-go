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
  constructor(message: string, public readonly kind: 'read_error' | 'offline') {
    super(message)
  }
}

export async function fetchHealth(signal: AbortSignal): Promise<Health> {
  let response: Response
  try {
    response = await fetch('/api/v1/health', { signal: AbortSignal.any([signal, AbortSignal.timeout(8000)]), cache: 'no-store', credentials: 'same-origin' })
  } catch (error) {
    if (signal.aborted) throw error
    if (error instanceof DOMException && error.name === 'TimeoutError') throw new HealthError('Health check timed out.', 'read_error')
    throw new HealthError('The service could not be reached.', 'offline')
  }
  if (!response.ok) throw new HealthError(`Health check returned HTTP ${response.status}.`, 'read_error')
  let payload: unknown
  try {
    payload = await response.json()
  } catch {
    throw new HealthError('The service returned an invalid response.', 'read_error')
  }
  if (!isHealthResponse(payload)) throw new HealthError('The service returned an invalid health record.', 'read_error')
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
