import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type Operation } from './models'
import type { StoredReference } from './references'

export interface BotBinding { id: string; user_id: string; chat_id: string; created_at: string }
export interface BotState {
  kind: 'telegram' | 'qq' | 'onebot-v11'
  available: boolean; configured: boolean; enabled: boolean; revision: number; token_set: boolean
  api_base: string; allowed_users: string[]; allowed_chats: string[]; admin_users?: string[]; bindings: BotBinding[]
  runtime_state: string; code: string
  app_id?: string; sandbox?: boolean
  self_id?: string; allowed_sources?: string[]
}
export interface BotInput { revision: number; enabled: boolean; api_base: string; allowed_users: string[]; allowed_chats: string[]; admin_users: string[]; bot_token: { mode: 'keep' | 'replace' | 'clear'; value?: string } }
export interface QQBotInput { revision: number; enabled: boolean; app_id: string; sandbox: boolean; allowed_users: string[]; allowed_chats: string[]; admin_users: string[]; client_secret: BotInput['bot_token'] }
export interface OneBotInput { revision: number; enabled: boolean; self_id: string; allowed_sources: string[]; allowed_users: string[]; allowed_chats: string[]; admin_users: string[]; access_token: BotInput['bot_token'] }
export type AvailableBot = 'telegram' | 'qq' | 'onebot-v11'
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
export const validQQIdentity = (value: unknown): value is string => typeof value === 'string' && /^(?:c2c|group):[A-Za-z0-9_-]{1,128}$/.test(value)
export const validOneBotIdentity = (value: unknown, user = false): value is string => user ? validBotIdentity(value, true) : typeof value === 'string' && /^(?:private|group):/.test(value) && validBotIdentity(value.slice(value.indexOf(':') + 1), true)
const identity = (kind: unknown, value: unknown, user = false): value is string => kind === 'qq' ? validQQIdentity(value) : kind === 'onebot-v11' ? validOneBotIdentity(value, user) : validBotIdentity(value, user)
const sameOneBotScene = (user: string, chat: string) => chat.startsWith('group:') || chat === `private:${user}`
const sameScene = (user: string, chat: string) => user.startsWith('group:') && chat.startsWith('group:') || user.startsWith('c2c:') && user === chat
const ids = (v: unknown, kind: unknown, user: boolean): v is string[] => Array.isArray(v) && v.length <= 100 && v.every(id => identity(kind, id, user)) && new Set(v).size === v.length
const binding = (v: unknown, kind: unknown): v is BotBinding => isObject(v) && exact(v, ['id', 'user_id', 'chat_id', 'created_at']) && bindingID(v.id) && identity(kind, v.user_id, true) && identity(kind, v.chat_id) && date(v.created_at) && (kind !== 'qq' || sameScene(v.user_id, v.chat_id)) && (kind !== 'onebot-v11' || sameOneBotScene(v.user_id, v.chat_id))
export function isBotState(v: unknown): v is BotState {
  if (!isObject(v)) return false
  const keys = ['kind', 'available', 'configured', 'enabled', 'revision', 'token_set', 'api_base', 'allowed_users', 'allowed_chats', 'bindings', 'runtime_state', 'code', ...(v.kind === 'qq' && v.available === true ? ['app_id', 'sandbox'] : []), ...(v.kind === 'onebot-v11' && v.available === true ? ['self_id', 'allowed_sources'] : [])]
  if (Object.keys(v).some(key => !keys.includes(key) && key !== 'admin_users') || keys.some(key => !Object.hasOwn(v, key))
    || typeof v.available !== 'boolean' || typeof v.configured !== 'boolean' || typeof v.enabled !== 'boolean' || typeof v.token_set !== 'boolean'
    || !integer(v.revision) || typeof v.api_base !== 'string' || v.api_base.length > 2048 || !ids(v.allowed_users, v.kind, true) || !ids(v.allowed_chats, v.kind, false)
    || v.admin_users !== undefined && !ids(v.admin_users, v.kind, true)
    || !Array.isArray(v.bindings) || v.bindings.length > 100 || !v.bindings.every(b => binding(b, v.kind)) || new Set(v.bindings.map(b => b.id)).size !== v.bindings.length
    || typeof v.code !== 'string' || !/^(?:[a-z][a-z0-9_]{0,63})?$/.test(v.code)) return false
  if (v.kind !== 'telegram' && !((v.kind === 'qq' || v.kind === 'onebot-v11') && v.available)) return (v.kind === 'qq' || v.kind === 'onebot-v11') && !v.available && !v.configured && !v.enabled && !v.token_set && v.revision === 0
    && v.api_base === '' && !v.allowed_users.length && !v.allowed_chats.length && !v.bindings.length && v.runtime_state === 'unavailable' && v.code === ''
  if (v.kind === 'onebot-v11') {
    if (v.api_base !== '' || typeof v.self_id !== 'string' || v.self_id !== '' && !validBotIdentity(v.self_id, true) || v.token_set && !v.self_id
      || !Array.isArray(v.allowed_sources) || !v.allowed_sources.length || v.allowed_sources.length > 32 || !v.allowed_sources.every(s => typeof s === 'string' && s.length <= 64 && /^[0-9a-fA-F:.]+\/[0-9]{1,3}$/.test(s)) || new Set(v.allowed_sources).size !== v.allowed_sources.length) return false
  } else try {
    const url = new URL(v.api_base)
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password || url.search || url.hash || url.pathname !== '/') return false
  } catch { return false }
  if (v.kind === 'qq' && (typeof v.app_id !== 'string' || v.app_id !== '' && !/^[1-9][0-9]{0,19}$/.test(v.app_id) || typeof v.sandbox !== 'boolean'
    || v.api_base !== (v.sandbox ? 'https://sandbox.api.sgroup.qq.com' : 'https://api.bot.qq.com') || v.token_set && !v.app_id)) return false
  const users = v.allowed_users, chats = v.allowed_chats
  return v.available && integer(v.revision, 1) && ['disabled', 'stopped', 'connecting', 'running', 'reconnecting', 'failed'].includes(String(v.runtime_state))
    && v.configured === (v.token_set && (v.kind !== 'qq' || v.app_id !== '') && (v.kind !== 'onebot-v11' || v.self_id !== '')) && (!v.enabled || v.configured)
    && (v.enabled ? v.runtime_state !== 'disabled' : v.runtime_state === 'disabled')
    && v.bindings.every(b => users.includes(b.user_id) && chats.includes(b.chat_id))
}
export function listBots(signal?: AbortSignal) {
  return api.request('bots', (v, status): v is BotState[] => status === 200 && Array.isArray(v) && v.length === 3 && v.every(isBotState)
    && v[0].kind === 'telegram' && v[1].kind === 'qq' && v[2].kind === 'onebot-v11', { signal })
}
const challengeResult = (v: unknown, kind: AvailableBot) => isObject(v) && exact(v, ['challenge_id', 'user_id', 'chat_id', 'expires_at']) && bindingID(v.challenge_id) && (v.user_id === '' && v.chat_id === '' || identity(kind, v.user_id, true) && identity(kind, v.chat_id) && (kind !== 'qq' || sameScene(v.user_id, v.chat_id)) && (kind !== 'onebot-v11' || sameOneBotScene(v.user_id, v.chat_id))) && date(v.expires_at)
const testResult = (v: unknown, kind: AvailableBot) => isObject(v) && exact(v, ['kind', 'revision', 'self_id', 'tested']) && v.kind === kind && integer(v.revision, 1) && (kind === 'qq' ? typeof v.self_id === 'string' && /^[A-Za-z0-9_-]{1,128}$/.test(v.self_id) : validBotIdentity(v.self_id, true)) && v.tested === true
function isTestJob(v: unknown, kind: AvailableBot): v is Job {
  return isJob(v) && Object.keys(v).length === 14 && v.kind === `bots.${kind}.test` && v.resource_type === 'bot_test' && v.resource_id === kind
    && (v.progress === null || isObject(v.progress) && !Object.keys(v.progress).length)
    && (v.status === 'succeeded' ? testResult(v.result, kind) : v.result === null || isObject(v.result) && !Object.keys(v.result).length)
}
export function isBotOperation(value: unknown, reference: StoredReference): value is Operation {
  if (!isOperation(value) || Object.keys(value).length !== 14 || value.events.some(event => Object.keys(event).length !== 6)
    || value.request_id !== reference.request_id || reference.operation_id !== undefined && value.id !== reference.operation_id) return false
  const match = /^bots\.(telegram|qq|onebot-v11)\.(.+)$/.exec(reference.target ?? '')
  if (!match) return false
  const adapter = match[1] as AvailableBot, action = match[2]
  if (action === 'test') {
    if (value.kind !== `bots.${adapter}.test` || value.resource_type !== 'bot_test' || !jobID(value.resource_id) || !isObject(value.result) || !jobID(value.result.job_id) || value.resource_id !== value.result.job_id) return false
    if (value.state === 'accepted') return exact(value.result, ['job_id']) || exact(value.result, ['job_id', 'status', 'result']) && value.result.status === 'queued' && isObject(value.result.result) && !Object.keys(value.result.result).length
    return exact(value.result, ['job_id', 'status', 'result']) && value.result.status === value.state && isObject(value.result.result)
      && (value.state === 'succeeded' ? testResult(value.result.result, adapter) : Object.keys(value.result.result).length === 0)
  }
  const deleting = /^binding_delete\.(binding_[a-f0-9]{32})$/.exec(action)
  const kind = action === 'configure' ? 'bots.configure' : action === 'binding_create' ? 'bots.binding.create' : deleting ? 'bots.binding.delete' : ''
  if (!kind || value.kind !== kind || value.resource_type !== (deleting ? 'bot_binding' : 'bot') || value.resource_id !== (deleting?.[1] ?? adapter) || !isObject(value.result)) return false
  if (value.state !== 'succeeded') return Object.keys(value.result).length === 0
  return deleting ? exact(value.result, ['deleted']) && value.result.deleted === true : kind === 'bots.binding.create' ? challengeResult(value.result, adapter)
    : exact(value.result, ['bot']) && isBotState(value.result.bot) && value.result.bot.kind === adapter
}
export function writeTelegram(input: BotInput, reference: RequestRef, signal?: AbortSignal) {
  const stored = { ...reference, target: 'bots.telegram.configure' }
  return api.request('bots/telegram', (v, status): v is Operation => status === 200 && isBotOperation(v, stored) && v.state === 'succeeded'
    && isObject(v.result) && isBotState(v.result.bot) && v.result.bot.revision === input.revision + 1 && v.result.bot.enabled === input.enabled
    && v.result.bot.api_base === (input.api_base || 'https://api.telegram.org')
    && v.result.bot.allowed_users.join() === [...input.allowed_users].sort().join() && v.result.bot.allowed_chats.join() === [...input.allowed_chats].sort().join(), { method: 'PUT', body: input, reference, signal })
}
export function writeQQ(input: QQBotInput, reference: RequestRef, signal?: AbortSignal) {
  return api.request('bots/qq', (v, status): v is Operation => status === 200 && isBotOperation(v, { ...reference, target: 'bots.qq.configure' }) && v.state === 'succeeded'
    && isObject(v.result) && isBotState(v.result.bot) && v.result.bot.revision === input.revision + 1 && v.result.bot.enabled === input.enabled
    && v.result.bot.app_id === input.app_id && v.result.bot.sandbox === input.sandbox
    && v.result.bot.allowed_users.join() === [...input.allowed_users].sort().join() && v.result.bot.allowed_chats.join() === [...input.allowed_chats].sort().join(), { method: 'PUT', body: input, reference, signal })
}
export function writeOneBot(input: OneBotInput, reference: RequestRef, signal?: AbortSignal) {
  return api.request('bots/onebot-v11', (v, status): v is Operation => status === 200 && isBotOperation(v, { ...reference, target: 'bots.onebot-v11.configure' }) && v.state === 'succeeded'
    && isObject(v.result) && isBotState(v.result.bot) && v.result.bot.revision === input.revision + 1 && v.result.bot.enabled === input.enabled && v.result.bot.self_id === input.self_id
    && v.result.bot.allowed_users.join() === [...input.allowed_users].sort().join() && v.result.bot.allowed_chats.join() === [...input.allowed_chats].sort().join(), { method: 'PUT', body: input, reference, signal })
}
export function testBot(kind: AvailableBot, revision: number, reference: RequestRef, signal?: AbortSignal) {
  return api.request(`bots/${kind}/test`, (v, status): v is { operation: Operation; job: Job } => status === 202 && isObject(v) && exact(v, ['operation', 'job'])
    && isBotOperation(v.operation, { ...reference, target: `bots.${kind}.test` }) && v.operation.state === 'accepted' && isTestJob(v.job, kind)
    && v.job.operation_id === v.operation.id && v.job.id === v.operation.resource_id && v.job.status === 'queued', { method: 'POST', body: { revision }, reference, signal })
}
export const testTelegram = (revision: number, reference: RequestRef, signal?: AbortSignal) => testBot('telegram', revision, reference, signal)
export function createBotBinding(revision: number, user: string, chat: string, reference: RequestRef, signal?: AbortSignal, kind: AvailableBot = 'telegram') {
  const unknown = user === '' && chat === ''
  if (!unknown && (!identity(kind, user, true) || !identity(kind, chat))) throw new ApiError('invalid_request')
  return api.request(`bots/${kind}/bindings`, (v, status): v is BindingChallenge => status === 200 && isObject(v) && exact(v, ['operation', ...(v.code === undefined ? [] : ['code'])])
    && isBotOperation(v.operation, { ...reference, target: `bots.${kind}.binding_create` }) && v.operation.state === 'succeeded' && isObject(v.operation.result)
    && v.operation.result.user_id === user && v.operation.result.chat_id === chat && (v.code === undefined || typeof v.code === 'string' && /^[a-f0-9]{32}$/.test(v.code)), { method: 'POST', body: { revision, user_id: user, chat_id: chat }, reference, signal })
}
export function deleteBotBinding(revision: number, id: string, reference: RequestRef, signal?: AbortSignal, kind: AvailableBot = 'telegram') {
  if (!bindingID(id)) throw new ApiError('invalid_request')
  return api.request(`bots/${kind}/bindings/${id}`, (v, status): v is Operation => status === 200 && isBotOperation(v, { ...reference, target: `bots.${kind}.binding_delete.${id}` }) && v.state === 'succeeded', { method: 'DELETE', body: { revision }, reference, signal })
}
export async function recoverBot(reference: StoredReference, signal?: AbortSignal) {
  const operation = await api.request(`operations/by-request/${reference.request_id}`, (v, status): v is Operation => status === 200 && isBotOperation(v, reference), { signal })
  let job: Job | null = null
  if (operation.kind === 'bots.telegram.test' || operation.kind === 'bots.qq.test' || operation.kind === 'bots.onebot-v11.test') {
    const kind = operation.kind.split('.')[1] as AvailableBot
    job = await api.request(`jobs/${operation.resource_id}`, (v, status): v is Job => status === 200 && isTestJob(v, kind) && v.id === operation.resource_id && v.operation_id === operation.id, { signal })
    if (!['accepted', 'running'].includes(operation.state)) {
      const original = isObject(operation.result) ? operation.result.result : null, result = job.result
      if (job.status !== operation.state || !isObject(original) || !isObject(result) || Object.keys(original).length !== Object.keys(result).length
        || !Object.entries(original).every(([key, value]) => result[key] === value)) throw new ApiError('read_error')
    }
  }
  return { operation, job }
}
