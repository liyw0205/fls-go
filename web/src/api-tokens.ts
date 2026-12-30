import { api, ApiError } from './api'
import { isObject } from './models'

export type APITokenScope = 'read' | 'write'

export interface APIToken {
  id: string
  name: string
  scope: APITokenScope
  created_at: string
  last_used_at?: string
  use_count: number
}

const isScope = (value: unknown): value is APITokenScope => value === 'read' || value === 'write'
const isDate = (value: unknown): boolean => typeof value === 'string' && Number.isFinite(Date.parse(value))

// Lenient readers: only the contracted fields are required, so a later server
// addition (for example an expiry) stays readable.
export function isAPIToken(value: unknown): value is APIToken {
  return isObject(value)
    && typeof value.id === 'string' && /^tok_[0-9a-f]{32}$/.test(value.id)
    && typeof value.name === 'string' && value.name.length >= 1 && value.name.length <= 256
    && isScope(value.scope)
    && isDate(value.created_at)
    && (value.last_used_at === undefined || isDate(value.last_used_at))
    && Number.isSafeInteger(value.use_count) && Number(value.use_count) >= 0
}

export interface APITokenList { items: APIToken[]; max: number }

export function validTokenName(value: string): boolean {
  const trimmed = value.trim()
  return trimmed.length >= 1 && trimmed.length <= 64 && !/[\u0000-\u001f\u007f]/.test(trimmed)
}

export function readAPITokens(signal?: AbortSignal): Promise<APITokenList> {
  return api.request('settings/api-tokens', (value, status): value is APITokenList => status === 200 && isObject(value)
    && Array.isArray(value.items) && value.items.every(isAPIToken)
    && Number.isSafeInteger(value.max) && Number(value.max) >= 1, { signal })
}

export interface IssuedAPIToken { token: string; record: APIToken }

export function createAPIToken(input: { name: string; scope: APITokenScope; current_password: string; revision: number }): Promise<IssuedAPIToken> {
  if (!validTokenName(input.name) || !isScope(input.scope)) throw new ApiError('invalid_request')
  return api.request('settings/api-tokens', (value, status): value is IssuedAPIToken => status === 201 && isObject(value)
    && typeof value.token === 'string' && /^[0-9a-f]{64}$/.test(value.token) && isAPIToken(value.record), { method: 'POST', body: input })
}

export function revokeAPIToken(id: string, input: { current_password: string; revision: number }): Promise<{ revoked: true }> {
  if (!/^tok_[0-9a-f]{32}$/.test(id)) throw new ApiError('invalid_request')
  return api.request(`settings/api-tokens/${id}`, (value, status): value is { revoked: true } => status === 200
    && isObject(value) && Object.keys(value).length === 1 && value.revoked === true, { method: 'DELETE', body: input })
}
