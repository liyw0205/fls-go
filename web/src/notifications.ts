import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, isJob, type Operation, type Job } from './models'

const types = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook']
const publicKeys = new Set(['BARK_GROUP', 'BARK_SOUND', 'PUSH_PLUS_TEMPLATE', 'SMTP_SSL', 'SMTP_NAME', 'NTFY_PRIORITY', 'GOTIFY_PRIORITY', 'WEBHOOK_METHOD', 'WEBHOOK_CONTENT_TYPE'])
const id = (v: unknown): v is string => typeof v === 'string' && /^[A-Za-z0-9_-]{1,200}$/.test(v)
const integer = (v: unknown, min = 0) => Number.isSafeInteger(v) && Number(v) >= min
const exact = (v: Record<string, unknown>, keys: string[]) => Object.keys(v).length === keys.length && keys.every(key => Object.hasOwn(v, key))
const jobID = (v: unknown): v is string => typeof v === 'string' && /^job_[a-f0-9]{32}$/.test(v)
export interface NotifyField { key: string; label: string; sensitive: boolean; kind: string; options: string[]; multiline: boolean; max_length: number }
export interface NotifyDefinition { id: string; name: string; fields: NotifyField[] }
export interface Channel { id: string; name: string; channel: string; enabled: boolean; log_mode: 'full' | 'trimmed'; revision: number; fields: Record<string, string>; secret_set: Record<string, boolean>; auth_bound: boolean; task_count: number; default: boolean; created_at: string; updated_at: string }
export interface ChannelInput { name: string; channel: string; enabled: boolean; log_mode: string; reset_fields: boolean; fields: Record<string, { mode: 'keep' | 'replace' | 'clear'; value?: string }> }
export interface ChannelPage { items: Channel[]; page: number; page_size: number; total: number }
export interface NotifyDefaults { ids: string[]; revision: number }
export interface DeliverySnapshot { id: string; name: string; channel: string; revision: number }
export interface DeliveryEvent { run_id: string; status: string; retry_attempt: number }
export interface Delivery { job: Job; snapshot: DeliverySnapshot; retry_of: string; event?: DeliveryEvent }
export interface DeliveryPage { items: Delivery[]; page: number; page_size: number; total: number; pending_count?: number }
export interface DeliverySubmission { job: Job; operation: Operation }
export function isChannel(v: unknown): v is Channel {
  return isObject(v) && exact(v, ['id', 'name', 'channel', 'enabled', 'log_mode', 'revision', 'fields', 'secret_set', 'auth_bound', 'task_count', 'default', 'created_at', 'updated_at'])
    && id(v.id) && typeof v.name === 'string' && typeof v.channel === 'string' && types.includes(v.channel)
    && typeof v.enabled === 'boolean' && (v.log_mode === 'full' || v.log_mode === 'trimmed') && integer(v.revision, 1)
    && isObject(v.fields) && Object.entries(v.fields).every(([key, value]) => publicKeys.has(key) && typeof value === 'string')
    && isObject(v.secret_set) && Object.entries(v.secret_set).every(([key, value]) => /^[A-Z][A-Z0-9_]+$/.test(key) && !publicKeys.has(key) && typeof value === 'boolean')
    && typeof v.auth_bound === 'boolean' && integer(v.task_count) && typeof v.default === 'boolean'
    && typeof v.created_at === 'string' && Number.isFinite(Date.parse(v.created_at)) && typeof v.updated_at === 'string' && Number.isFinite(Date.parse(v.updated_at))
}
const isDefaults = (v: unknown): v is NotifyDefaults => isObject(v) && exact(v, ['ids', 'revision']) && integer(v.revision, 1) && Array.isArray(v.ids) && v.ids.length <= 4096 && v.ids.every(id) && new Set(v.ids).size === v.ids.length
const snapshot = (v: unknown): v is DeliverySnapshot => isObject(v) && exact(v, ['id', 'name', 'channel', 'revision']) && id(v.id) && typeof v.name === 'string' && typeof v.channel === 'string' && types.includes(v.channel) && integer(v.revision, 1)
const event = (v: unknown): v is DeliveryEvent => isObject(v) && exact(v, ['run_id', 'status', 'retry_attempt']) && typeof v.run_id === 'string' && /^run_[a-f0-9]{32}$/.test(v.run_id)
  && typeof v.status === 'string' && ['success', 'failed', 'start_failed', 'timeout', 'stopped', 'unknown'].includes(v.status) && integer(v.retry_attempt) && Number(v.retry_attempt) <= 5
export function isDelivery(v: unknown): v is Delivery {
  if (!isObject(v) || !exact(v, ['job', 'snapshot', 'retry_of', ...(v.event === undefined ? [] : ['event'])]) || !isJob(v.job) || Object.keys(v.job).length !== 14
    || !['notifications.test', 'notifications.event'].includes(v.job.kind) || (v.job.kind === 'notifications.event' ? !event(v.event) : v.event !== undefined) || v.job.resource_type !== 'notification_delivery' || !snapshot(v.snapshot)
    || v.job.resource_id !== v.snapshot.id || !(v.retry_of === '' || jobID(v.retry_of))) return false
  const saved = v.snapshot
  const savedEvent = event(v.event) ? v.event : undefined
  return [v.job.result, v.job.progress].every(data => data === null || isObject(data) && (Object.keys(data).length === 0
    || exact(data, ['snapshot', 'retry_of', ...(v.event === undefined ? [] : ['event'])]) && snapshot(data.snapshot) && data.retry_of === v.retry_of
      && (savedEvent === undefined ? data.event === undefined : event(data.event) && data.event.run_id === savedEvent.run_id && data.event.status === savedEvent.status && data.event.retry_attempt === savedEvent.retry_attempt)
      && Object.keys(saved).every(key => saved[key as keyof DeliverySnapshot] === (data.snapshot as DeliverySnapshot)[key as keyof DeliverySnapshot])))
}
export function getNotifySchema(signal?: AbortSignal) {
  return api.request('notifications/schema', (v, status): v is NotifyDefinition[] => status === 200 && Array.isArray(v) && v.length === types.length
    && new Set(v.map(d => d.id)).size === types.length && v.every(d => isObject(d) && exact(d, ['id', 'name', 'fields']) && types.includes(String(d.id)) && typeof d.name === 'string' && Array.isArray(d.fields)
      && d.fields.length <= 10 && new Set(d.fields.map(f => f.key)).size === d.fields.length && d.fields.every(f => isObject(f) && exact(f, ['key', 'label', 'sensitive', 'kind', 'options', 'multiline', 'max_length'])
        && typeof f.key === 'string' && /^[A-Z][A-Z0-9_]+$/.test(f.key) && typeof f.label === 'string' && f.sensitive === !publicKeys.has(f.key)
        && typeof f.kind === 'string' && ['secret', 'text', 'select', 'boolean', 'integer'].includes(f.kind) && Array.isArray(f.options) && f.options.every(o => typeof o === 'string') && typeof f.multiline === 'boolean' && integer(f.max_length, 1) && Number(f.max_length) <= 16384)), { signal })
}
export function listChannels(page = 1, q = '', signal?: AbortSignal) {
  return api.request('notifications', (v, status): v is ChannelPage => status === 200 && isObject(v) && exact(v, ['items', 'page', 'page_size', 'total']) && v.page === page && v.page_size === 20
    && Array.isArray(v.items) && v.items.length <= 20 && v.items.every(isChannel) && new Set(v.items.map(c => c.id)).size === v.items.length && integer(v.total, v.items.length), { query: { page, page_size: 20, ...(q ? { q } : {}) }, signal })
}
export function getChannel(channelID: string, signal?: AbortSignal) {
  if (!id(channelID)) throw new ApiError('invalid_request')
  return api.request(`notifications/${channelID}`, (v, status): v is Channel => status === 200 && isChannel(v) && v.id === channelID, { signal })
}
export function getDefaults(signal?: AbortSignal) { return api.request('notifications/defaults', (v, status): v is NotifyDefaults => status === 200 && isDefaults(v), { signal }) }
export function writeChannel(action: 'create' | 'update' | 'delete', channel: Channel | null, input: ChannelInput, reference: RequestRef) {
  return api.request(action === 'create' ? 'notifications' : `notifications/${channel!.id}`, (v, status): v is Operation => status === (action === 'create' ? 201 : 200) && isOperation(v)
    && v.kind === `notifications.${action}` && v.resource_type === 'notification' && id(v.resource_id) && (action === 'create' || v.resource_id === channel!.id) && v.request_id === reference.request_id && v.state === 'succeeded'
    && isObject(v.result) && (action === 'delete' ? exact(v.result, ['id', 'deleted']) && v.result.id === channel!.id && v.result.deleted === true : exact(v.result, ['channel']) && isChannel(v.result.channel) && v.result.channel.id === v.resource_id), {
    method: action === 'create' ? 'POST' : action === 'update' ? 'PUT' : 'DELETE', reference, body: action === 'delete' ? { revision: channel!.revision } : { ...input, ...(channel ? { revision: channel.revision } : {}) },
  })
}
export function writeDefaults(policy: NotifyDefaults, ids: string[], revisions: Record<string, number>, reference: RequestRef) {
  return api.request('notifications/defaults', (v, status): v is Operation => status === 200 && isOperation(v) && v.kind === 'notifications.defaults' && v.resource_type === 'notification_policy'
    && v.resource_id === 'default' && v.request_id === reference.request_id && v.state === 'succeeded' && isDefaults(v.result) && v.result.ids.length === ids.length && v.result.ids.every(id => ids.includes(id)), { method: 'PUT', reference, body: { revision: policy.revision, ids, revisions } })
}
export function listDeliveries(page = 1, signal?: AbortSignal) {
  return api.request('notification-deliveries', (v, status): v is DeliveryPage => status === 200 && isObject(v) && exact(v, ['items', 'page', 'page_size', 'total', ...(v.pending_count === undefined ? [] : ['pending_count'])]) && (v.pending_count === undefined || integer(v.pending_count, 1)) && v.page === page && v.page_size === 20
    && Array.isArray(v.items) && v.items.length <= 20 && v.items.every(isDelivery) && new Set(v.items.map(d => d.job.id)).size === v.items.length && integer(v.total, v.items.length), { query: { page, page_size: 20 }, signal })
}
export function getDelivery(deliveryID: string, signal?: AbortSignal) {
  if (!jobID(deliveryID)) throw new ApiError('invalid_request')
  return api.request(`notification-deliveries/${deliveryID}`, (v, status): v is Delivery => status === 200 && isDelivery(v) && v.job.id === deliveryID, { signal })
}
export function submitDelivery(channel: Channel, reference: RequestRef, retry?: Delivery) {
  const kind = retry?.job.kind ?? 'notifications.test'
  return api.request(retry ? `notification-deliveries/${retry.job.id}/retry` : `notifications/${channel.id}/test`, (v, status): v is DeliverySubmission => status === 202 && isObject(v) && exact(v, ['operation', 'job'])
    && isOperation(v.operation) && isJob(v.job) && v.operation.kind === kind && v.operation.resource_type === 'notification_delivery' && v.operation.request_id === reference.request_id
    && v.operation.resource_id === v.job.id && v.operation.id === v.job.operation_id && v.operation.state === 'accepted' && v.job.kind === kind && v.job.resource_type === 'notification_delivery' && v.job.resource_id === channel.id && v.job.status === 'queued', {
    method: 'POST', reference, body: retry ? { expected_version: retry.job.version, channel_revision: channel.revision } : { revision: channel.revision },
  })
}
