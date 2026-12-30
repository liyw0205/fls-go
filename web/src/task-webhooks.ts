import { api } from './api'
import { isObject } from './models'

export interface WebhookStatus {
  configured: boolean
  created_at?: string
  last_used_at?: string
  trigger_count: number
}

export interface WebhookToken { token: string }

// Lenient readers: required fields only, so later server additions stay usable.
const isStatus = (value: unknown): value is WebhookStatus => isObject(value)
  && typeof value.configured === 'boolean' && typeof value.trigger_count === 'number'
  && (value.created_at === undefined || typeof value.created_at === 'string')
  && (value.last_used_at === undefined || typeof value.last_used_at === 'string')
const isToken = (value: unknown): value is WebhookToken => isObject(value)
  && typeof value.token === 'string' && /^[0-9a-f]{64}$/.test(value.token)
const isRevoked = (value: unknown): value is { revoked: boolean } => isObject(value) && typeof value.revoked === 'boolean'

export function readTaskWebhook(taskID: string, signal?: AbortSignal): Promise<WebhookStatus> {
  return api.request(`tasks/${taskID}/webhook`, (value, status): value is WebhookStatus => status === 200 && isStatus(value), { signal })
}

export function issueTaskWebhook(taskID: string, input: { current_password: string; revision: number }): Promise<WebhookToken> {
  return api.request(`tasks/${taskID}/webhook`, (value, status): value is WebhookToken => status === 201 && isToken(value), { method: 'POST', body: input })
}

export function revokeTaskWebhook(taskID: string, input: { current_password: string; revision: number }): Promise<{ revoked: boolean }> {
  return api.request(`tasks/${taskID}/webhook`, (value, status): value is { revoked: boolean } => status === 200 && isRevoked(value), { method: 'DELETE', body: input })
}
