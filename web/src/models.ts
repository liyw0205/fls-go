export interface Setup {
  required: boolean
  bootstrap_ready: boolean
}

export interface Session {
  subject: string
  verification: 'not_configured' | 'verified'
  csrf_token: string
  expires_at: string
}

export interface Challenge {
  challenge_id: string
  method: 'totp' | 'notification'
  expires_at: string
  delivery_status?: 'sending' | 'sent' | 'failed' | 'unknown'
  resend_at?: string
}

export type LoginResult = { session: Session } | { verification_required: true; challenge: Challenge }
export type OperationState = 'prepared' | 'accepted' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'partial' | 'unknown' | 'rejected'
export type JobStatus = 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'partial' | 'unknown'

export interface OperationEvent {
  seq: number
  phase: string
  state: OperationState
  code: string
  message: string
  created_at: string
}

export interface Operation {
  id: string
  request_id: string
  kind: string
  resource_type: string
  resource_id: string | null
  intent_hash: string
  state: OperationState
  code: string
  message: string
  result: unknown
  version: string
  created_at: string
  updated_at: string
  events: OperationEvent[]
}

export interface Job {
  id: string
  kind: string
  operation_id: string
  status: JobStatus
  resource_type: string
  resource_id: string | null
  progress: unknown
  result: unknown
  code: string
  message: string
  cancel_requested: boolean
  version: string
  created_at: string
  updated_at: string
}

export const isObject = (value: unknown): value is Record<string, unknown> => value !== null && typeof value === 'object' && !Array.isArray(value)
const hex = (value: unknown, length: number) => typeof value === 'string' && new RegExp(`^[0-9a-f]{${length}}$`).test(value)
const name = (value: unknown, empty = false) => typeof value === 'string' && (empty && value === '' || /^[a-z][a-z0-9_.-]{0,63}$/.test(value))
const text = (value: unknown, length: number, empty = true) => typeof value === 'string' && (empty || value.length > 0) && value.length <= length && !/[\u0000-\u001f\u007f]/.test(value)
const date = (value: unknown) => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
const id = (value: unknown, prefix: string) => typeof value === 'string' && new RegExp(`^${prefix}_[0-9a-f]{32}$`).test(value)
const resource = (value: unknown) => value === null || text(value, 128, false)
const operationStates: readonly unknown[] = ['prepared', 'accepted', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown', 'rejected']
const jobStatuses: readonly unknown[] = ['queued', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown']

export function isSetup(value: unknown): value is Setup {
  return isObject(value) && typeof value.required === 'boolean' && typeof value.bootstrap_ready === 'boolean' && (value.required || !value.bootstrap_ready)
}

export function isSession(value: unknown): value is Session {
  return isObject(value) && value.subject === 'admin' && ['not_configured', 'verified'].includes(String(value.verification)) && hex(value.csrf_token, 64) && date(value.expires_at)
}

export function isChallenge(value: unknown): value is Challenge {
  return isObject(value) && hex(value.challenge_id, 64) && ['totp', 'notification'].includes(String(value.method)) && date(value.expires_at)
    && (value.delivery_status === undefined || ['sending', 'sent', 'failed', 'unknown'].includes(String(value.delivery_status)))
    && (value.resend_at === undefined || date(value.resend_at))
}

export function isLogin(value: unknown): value is LoginResult {
  if (!isObject(value) || Object.hasOwn(value, 'session_token')) return false
  if (Object.hasOwn(value, 'verification_required') || Object.hasOwn(value, 'challenge')) return value.verification_required === true && !Object.hasOwn(value, 'session') && isChallenge(value.challenge)
  return isSession(value.session)
}

export function isOperation(value: unknown): value is Operation {
  return isObject(value) && id(value.id, 'op') && hex(value.request_id, 32) && name(value.kind) && name(value.resource_type) && resource(value.resource_id)
    && hex(value.intent_hash, 64) && operationStates.includes(value.state) && name(value.code, true) && text(value.message, 2048)
    && Object.hasOwn(value, 'result') && hex(value.version, 64) && date(value.created_at) && date(value.updated_at)
    && Array.isArray(value.events) && value.events.length <= 128 && value.events.every((event, index) => isObject(event) && event.seq === index + 1 && name(event.phase) && operationStates.includes(event.state) && name(event.code, true) && text(event.message, 2048) && date(event.created_at))
}

export function isJob(value: unknown): value is Job {
  return isObject(value) && id(value.id, 'job') && id(value.operation_id, 'op') && name(value.kind) && jobStatuses.includes(value.status) && name(value.resource_type)
    && resource(value.resource_id) && Object.hasOwn(value, 'progress') && Object.hasOwn(value, 'result') && name(value.code, true) && text(value.message, 2048)
    && typeof value.cancel_requested === 'boolean' && hex(value.version, 64) && date(value.created_at) && date(value.updated_at)
}
