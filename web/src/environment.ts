import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface EnvironmentVariable {
  key: string
  value_set: true
  revision: number
  updated_at: string
}

export const validEnvironmentKey = (value: unknown): value is string => typeof value === 'string'
  && value.length >= 1 && value.length <= 200 && /^[A-Za-z_]/.test(value) && !/[^A-Za-z0-9_]/.test(value)
export const validEnvironmentValue = (value: string): boolean => new TextEncoder().encode(value).byteLength <= 16384
  && !value.includes('\u0000') && !/[\uD800-\uDFFF]/u.test(value)
const revision = (value: unknown, minimum = 1) => Number.isSafeInteger(value) && Number(value) >= minimum
const date = (value: unknown) => typeof value === 'string'
  && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
function isVariable(value: unknown): value is EnvironmentVariable {
  return isObject(value) && Object.keys(value).length === 4 && validEnvironmentKey(value.key)
    && value.value_set === true && revision(value.revision) && date(value.updated_at)
}

export async function listEnvironment(signal?: AbortSignal): Promise<{ items: EnvironmentVariable[] }> {
  return api.request('environment', (value, status): value is { items: EnvironmentVariable[] } => status === 200
    && isObject(value) && Object.keys(value).length === 1 && Array.isArray(value.items) && value.items.length <= 200
    && value.items.every(isVariable) && new Set(value.items.map(item => item.key)).size === value.items.length, { signal })
}

export async function writeEnvironment(action: 'create' | 'update' | 'delete', key: string, expectedRevision: number, value: string, reference: RequestRef): Promise<Operation> {
  if (!validEnvironmentKey(key) || !revision(expectedRevision, action === 'create' ? 0 : 1)
    || action === 'create' && expectedRevision !== 0 || action !== 'delete' && !validEnvironmentValue(value)) throw new ApiError('invalid_request')
  return api.request(`environment/${key}`, (data, status): data is Operation => {
    if (status !== 200 || !isOperation(data) || data.request_id !== reference.request_id || data.kind !== `environment.${action}`
      || data.resource_type !== 'environment' || data.resource_id !== key || data.state !== 'succeeded' || !isObject(data.result)) return false
    if (action === 'delete') return Object.keys(data.result).length === 2 && data.result.key === key && data.result.deleted === true
    return Object.keys(data.result).length === 1 && isVariable(data.result.variable) && data.result.variable.key === key
      && (action === 'create' || data.result.variable.revision === expectedRevision + 1)
  }, { method: action === 'delete' ? 'DELETE' : 'PUT', reference,
    body: action === 'delete' ? { revision: expectedRevision } : { revision: expectedRevision, value } })
}
