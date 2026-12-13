import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type Operation } from './models'
import type { StoredReference } from './references'

export interface BotBinding { id: string; user_id: string; chat_id: string; created_at: string }
export interface BotState {
  kind: 'telegram' | 'qq' | 'onebot-v11'
  available: boolean; configured: boolean; enabled: boolean; revision: number; token_set: boolean
  api_base: string; allowed_users: string[]; allowed_chats: string[]; bindings: BotBinding[]
  runtime_state: string; code: string
}
export interface BotInput { revision: number; enabled: boolean; api_base: string; allowed_users: string[]; allowed_chats: string[]; bot_token: { mode: 'keep' | 'replace' | 'clear'; value?: string } }
export interface BindingChallenge { operation: Operation; code?: string }
const exact = (v: Record<string, unknown>, keys: string[]) => Object.keys(v).length === keys.length && keys.every(key => Object.hasOwn(v, key))
const integer = (v: unknown, min = 0) => Number.isSafeInteger(v) && Number(v) >= min
const bindingID = (v: unknown): v is string => typeof v === 'string' && /^binding_[a-f0-9]{32}$/.test(v)
const jobID = (v: unknown): v is string => typeof v === 'string' && /^job_[a-f0-9]{32}$/.test(v)
const date = (v: unknown) => typeof v === 'string' && Number.isFinite(Date.parse(v))
export function validBotIdentity(value: unknown, user = false): value is string {
  if (typeof value !== 'string' || !(user ? /^[1-9][0-9]{0,18}$/ : /^-?[1-9][0-9]{0,18}$/).test(value)) return false
  const number = BigInt(value)
  return number >= -9223372036854775808n && number <= 9223372036854775807n
}
const ids = (v: unknown, user: boolean): v is string[] => Array.isArray(v) && v.length <= 100 && v.every(id => validBotIdentity(id, user)) && new Set(v).size === v.length
const binding = (v: unknown): v is BotBinding => isObject(v) && exact(v, ['id', 'user_id', 'chat_id', 'created_at']) && bindingID(v.id) && validBotIdentity(v.user_id, true) && validBotIdentity(v.chat_id) && date(v.created_at)
export function isBotState(v: unknown): v is BotState {
  if (!isObject(v) || !exact(v, ['kind', 'available', 'configured', 'enabled', 'revision', 'token_set', 'api_base', 'allowed_users', 'allowed_chats', 'bindings', 'runtime_state', 'code'])
    || typeof v.available !== 'boolean' || typeof v.configured !== 'boolean' || typeof v.enabled !== 'boolean' || typeof v.token_set !== 'boolean'
    || !integer(v.revision) || typeof v.api_base !== 'string' || v.api_base.length > 2048 || !ids(v.allowed_users, true) || !ids(v.allowed_chats, false)
    || !Array.isArray(v.bindings) || v.bindings.length > 100 || !v.bindings.every(binding) || new Set(v.bindings.map(b => b.id)).size !== v.bindings.length
    || typeof v.code !== 'string' || !/^(?:[a-z][a-z0-9_]{0,63})?$/.test(v.code)) return false
  if (v.kind !== 'telegram') return (v.kind === 'qq' || v.kind === 'onebot-v11') && !v.available && !v.configured && !v.enabled && !v.token_set && v.revision === 0
    && v.api_base === '' && !v.allowed_users.length && !v.allowed_chats.length && !v.bindings.length && v.runtime_state === 'unavailable' && v.code === ''
  try {
    const url = new URL(v.api_base)
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password || url.search || url.hash || url.pathname !== '/') return false
  } catch { return false }
  const users = v.allowed_users, chats = v.allowed_chats
  return v.available && integer(v.revision, 1) && ['disabled', 'stopped', 'connecting', 'running', 'reconnecting', 'failed'].includes(String(v.runtime_state))
    && v.configured === (v.token_set && v.allowed_users.length > 0 && v.allowed_chats.length > 0) && (!v.enabled || v.configured)
    && (v.enabled ? v.runtime_state !== 'disabled' : v.runtime_state === 'disabled')
    && v.bindings.every(b => users.includes(b.user_id) && chats.includes(b.chat_id))
}
export function listBots(signal?: AbortSignal) {
  return api.request('bots', (v, status): v is BotState[] => status === 200 && Array.isArray(v) && v.length === 3 && v.every(isBotState)
    && v[0].kind === 'telegram' && v[1].kind === 'qq' && v[2].kind === 'onebot-v11', { signal })
}
const challengeResult = (v: unknown) => isObject(v) && exact(v, ['challenge_id', 'user_id', 'chat_id', 'expires_at']) && bindingID(v.challenge_id) && validBotIdentity(v.user_id, true) && validBotIdentity(v.chat_id) && date(v.expires_at)
const testResult = (v: unknown) => isObject(v) && exact(v, ['kind', 'revision', 'self_id', 'tested']) && v.kind === 'telegram' && integer(v.revision, 1) && validBotIdentity(v.self_id, true) && v.tested === true
function isTestJob(v: unknown): v is Job {
  return isJob(v) && Object.keys(v).length === 14 && v.kind === 'bots.telegram.test' && v.resource_type === 'bot_test' && v.resource_id === 'telegram'
    && (v.progress === null || isObject(v.progress) && !Object.keys(v.progress).length)
    && (v.status === 'succeeded' ? testResult(v.result) : v.result === null || isObject(v.result) && !Object.keys(v.result).length)
}
export function isBotOperation(value: unknown, reference: StoredReference): value is Operation {
  if (!isOperation(value) || Object.keys(value).length !== 14 || value.events.some(event => Object.keys(event).length !== 6)
    || value.request_id !== reference.request_id || reference.operation_id !== undefined && value.id !== reference.operation_id) return false
  const action = reference.target
  if (action === 'bots.telegram.test') {
    if (value.kind !== 'bots.telegram.test' || value.resource_type !== 'bot_test' || !jobID(value.resource_id) || !isObject(value.result) || !jobID(value.result.job_id) || value.resource_id !== value.result.job_id) return false
    if (value.state === 'accepted') return exact(value.result, ['job_id']) || exact(value.result, ['job_id', 'status', 'result']) && value.result.status === 'queued' && isObject(value.result.result) && !Object.keys(value.result.result).length
    return exact(value.result, ['job_id', 'status', 'result']) && value.result.status === value.state && isObject(value.result.result)
      && (value.state === 'succeeded' ? testResult(value.result.result) : Object.keys(value.result.result).length === 0)
  }
  const deleting = /^bots\.telegram\.binding_delete\.(binding_[a-f0-9]{32})$/.exec(action ?? '')
  const kind = action === 'bots.telegram.configure' ? 'bots.configure' : action === 'bots.telegram.binding_create' ? 'bots.binding.create' : deleting ? 'bots.binding.delete' : ''
  if (!kind || value.kind !== kind || value.resource_type !== (deleting ? 'bot_binding' : 'bot') || value.resource_id !== (deleting?.[1] ?? 'telegram') || !isObject(value.result)) return false
  if (value.state !== 'succeeded') return Object.keys(value.result).length === 0
  return deleting ? exact(value.result, ['deleted']) && value.result.deleted === true : kind === 'bots.binding.create' ? challengeResult(value.result)
    : exact(value.result, ['bot']) && isBotState(value.result.bot) && value.result.bot.kind === 'telegram'
}
export function writeTelegram(input: BotInput, reference: RequestRef, signal?: AbortSignal) {
  const stored = { ...reference, target: 'bots.telegram.configure' }
  return api.request('bots/telegram', (v, status): v is Operation => status === 200 && isBotOperation(v, stored) && v.state === 'succeeded'
    && isObject(v.result) && isBotState(v.result.bot) && v.result.bot.revision === input.revision + 1 && v.result.bot.enabled === input.enabled
    && v.result.bot.api_base === (input.api_base || 'https://api.telegram.org')
    && v.result.bot.allowed_users.join() === [...input.allowed_users].sort().join() && v.result.bot.allowed_chats.join() === [...input.allowed_chats].sort().join(), { method: 'PUT', body: input, reference, signal })
}
export function testTelegram(revision: number, reference: RequestRef, signal?: AbortSignal) {
  return api.request('bots/telegram/test', (v, status): v is { operation: Operation; job: Job } => status === 202 && isObject(v) && exact(v, ['operation', 'job'])
    && isBotOperation(v.operation, { ...reference, target: 'bots.telegram.test' }) && v.operation.state === 'accepted' && isTestJob(v.job)
    && v.job.kind === 'bots.telegram.test' && v.job.resource_type === 'bot_test' && v.job.resource_id === 'telegram' && v.job.operation_id === v.operation.id && v.job.id === v.operation.resource_id && v.job.status === 'queued', { method: 'POST', body: { revision }, reference, signal })
}
export function createBotBinding(revision: number, user: string, chat: string, reference: RequestRef, signal?: AbortSignal) {
  return api.request('bots/telegram/bindings', (v, status): v is BindingChallenge => status === 200 && isObject(v) && exact(v, ['operation', ...(v.code === undefined ? [] : ['code'])])
    && isBotOperation(v.operation, { ...reference, target: 'bots.telegram.binding_create' }) && v.operation.state === 'succeeded' && isObject(v.operation.result)
    && v.operation.result.user_id === user && v.operation.result.chat_id === chat && (v.code === undefined || typeof v.code === 'string' && /^[a-f0-9]{32}$/.test(v.code)), { method: 'POST', body: { revision, user_id: user, chat_id: chat }, reference, signal })
}
export function deleteBotBinding(revision: number, id: string, reference: RequestRef, signal?: AbortSignal) {
  if (!bindingID(id)) throw new ApiError('invalid_request')
  return api.request(`bots/telegram/bindings/${id}`, (v, status): v is Operation => status === 200 && isBotOperation(v, { ...reference, target: `bots.telegram.binding_delete.${id}` }) && v.state === 'succeeded', { method: 'DELETE', body: { revision }, reference, signal })
}
export async function recoverBot(reference: StoredReference, signal?: AbortSignal) {
  const operation = await api.request(`operations/by-request/${reference.request_id}`, (v, status): v is Operation => status === 200 && isBotOperation(v, reference), { signal })
  let job: Job | null = null
  if (operation.kind === 'bots.telegram.test') {
    job = await api.request(`jobs/${operation.resource_id}`, (v, status): v is Job => status === 200 && isTestJob(v) && v.id === operation.resource_id && v.operation_id === operation.id, { signal })
    if (!['accepted', 'running'].includes(operation.state)) {
      const original = isObject(operation.result) ? operation.result.result : null, result = job.result
      if (job.status !== operation.state || !isObject(original) || !isObject(result) || Object.keys(original).length !== Object.keys(result).length
        || !Object.entries(original).every(([key, value]) => result[key] === value)) throw new ApiError('read_error')
    }
  }
  return { operation, job }
}
