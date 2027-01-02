import { api, ApiError, type RequestRef } from './api'
import { msg } from './i18n'
import { isObject, isOperation, isJob, type Operation, type Job } from './models'

const types = ['bark', 'serverj', 'pushplus', 'telegram', 'qywxbot', 'dingding', 'feishu', 'smtp', 'ntfy', 'wxpusher', 'gotify', 'pushdeer', 'webhook', 'bot']
const publicKeys = new Set(['BARK_GROUP', 'BARK_SOUND', 'PUSH_PLUS_TEMPLATE', 'SMTP_SSL', 'SMTP_NAME', 'NTFY_PRIORITY', 'GOTIFY_PRIORITY', 'WEBHOOK_METHOD', 'WEBHOOK_CONTENT_TYPE', 'BOT_KIND', 'BOT_BINDING_ID', 'BOT_REVISION'])
const id = (v: unknown): v is string => typeof v === 'string' && /^[A-Za-z0-9_-]{1,200}$/.test(v)
const integer = (v: unknown, min = 0) => Number.isSafeInteger(v) && Number(v) >= min
const exact = (v: Record<string, unknown>, keys: string[]) => Object.keys(v).length === keys.length && keys.every(key => Object.hasOwn(v, key))
const jobID = (v: unknown): v is string => typeof v === 'string' && /^job_[a-f0-9]{32}$/.test(v)
export interface NotifyField { key: string; label: string; sensitive: boolean; kind: string; options: string[]; multiline: boolean; max_length: number }
export interface NotifyDefinition { id: string; name: string; fields: NotifyField[] }
export interface Channel { id: string; name: string; channel: string; enabled: boolean; log_mode: 'full' | 'trimmed'; revision: number; fields: Record<string, string>; secret_set: Record<string, boolean>; proxy_id: string; auth_bound: boolean; task_count: number; default: boolean; created_at: string; updated_at: string }
export interface ChannelInput { name: string; channel: string; enabled: boolean; log_mode: string; reset_fields: boolean; proxy_id: string; fields: Record<string, { mode: 'keep' | 'replace' | 'clear'; value?: string }> }
export const notificationChannelLabels: Record<string, string> = { bark: 'Bark', serverj: 'Server 酱', pushplus: 'PushPlus', telegram: 'Telegram', qywxbot: '企业微信', dingding: '钉钉', feishu: '飞书', smtp: 'SMTP', ntfy: 'Ntfy', wxpusher: 'WxPusher', gotify: 'Gotify', pushdeer: 'PushDeer', webhook: 'Webhook', bot: '机器人通知' }
export function notificationChannelLabel(channel: string): string { return notificationChannelLabels[channel] ? msg(notificationChannelLabels[channel]) : channel }
export interface ValidationIssue { field: string; message: string }
export interface ChannelValidation { id: string; channel: string; valid: boolean; issues: ValidationIssue[] }
export function validateChannel(channelID: string, signal?: AbortSignal) {
  return api.request(`notifications/${channelID}/validate`, (v, status): v is ChannelValidation => status === 200 && isObject(v)
    && v.id === channelID && typeof v.channel === 'string' && types.includes(v.channel) && typeof v.valid === 'boolean'
    && Array.isArray(v.issues) && v.issues.length <= 64
    && v.issues.every(issue => isObject(issue) && typeof issue.field === 'string' && typeof issue.message === 'string' && issue.message.length <= 500), { signal })
}
export interface ChannelPage { items: Channel[]; page: number; page_size: number; total: number }
export interface NotifyDefaults { ids: string[]; revision: number }
export interface DeliverySnapshot { id: string; name: string; channel: string; revision: number }
export interface DeliveryEvent { run_id: string; status: string; retry_attempt: number }
export const notificationPages = { dashboard: '仪表盘', onboarding: '首次配置', service: '服务状态', operations: '操作记录', operation: '操作记录详情', tasks: '任务', 'task-new': '新建任务', 'task-edit': '编辑任务', 'task-config': '任务配置', scripts: '脚本文件', collections: '合集', collection: '合集详情', runs: '运行记录', run: '运行详情', proxies: '代理', notifications: '通知', bots: '机器人' } as const
export type NotificationPage = keyof typeof notificationPages
export interface SystemDeliveryEvent { event_id: string; type: 'page_open' | 'login_locked' | 'webdav_backup_failed'; page?: NotificationPage }
export interface ScriptDeliveryEvent { run_id: string }
export interface Delivery { job: Job; snapshot: DeliverySnapshot; retry_of: string; event?: DeliveryEvent; system_event?: SystemDeliveryEvent; script?: ScriptDeliveryEvent }
export interface DeliveryPage { items: Delivery[]; page: number; page_size: number; total: number; pending_count?: number }
export interface DeliverySubmission { job: Job; operation: Operation }
const botFields = (v: Record<string, unknown>) => exact(v, ['BOT_KIND', 'BOT_BINDING_ID', 'BOT_REVISION'])
  && ['telegram', 'qq', 'onebot-v11'].includes(String(v.BOT_KIND)) && typeof v.BOT_BINDING_ID === 'string' && /^binding_[a-f0-9]{32}$/.test(v.BOT_BINDING_ID)
  && typeof v.BOT_REVISION === 'string' && /^[1-9][0-9]{0,18}$/.test(v.BOT_REVISION) && BigInt(v.BOT_REVISION) <= 9223372036854775807n
export function isChannel(v: unknown): v is Channel {
  return isObject(v) && exact(v, ['id', 'name', 'channel', 'enabled', 'log_mode', 'revision', 'fields', 'secret_set', 'proxy_id', 'auth_bound', 'task_count', 'default', 'created_at', 'updated_at'])
    && id(v.id) && typeof v.name === 'string' && typeof v.channel === 'string' && types.includes(v.channel)
    && typeof v.enabled === 'boolean' && (v.log_mode === 'full' || v.log_mode === 'trimmed') && integer(v.revision, 1)
    && typeof v.proxy_id === 'string' && (v.proxy_id === '' || /^(?:proxy_)?[0-9a-f]{32}$/.test(v.proxy_id))
    && isObject(v.fields) && Object.entries(v.fields).every(([key, value]) => publicKeys.has(key) && typeof value === 'string')
    && isObject(v.secret_set) && Object.entries(v.secret_set).every(([key, value]) => /^[A-Z][A-Z0-9_]+$/.test(key) && !publicKeys.has(key) && typeof value === 'boolean')
    && (v.channel === 'bot' ? botFields(v.fields) && Object.keys(v.secret_set).length === 0 && v.auth_bound === false : Object.keys(v.fields).every(key => !key.startsWith('BOT_')))
    && typeof v.auth_bound === 'boolean' && integer(v.task_count) && typeof v.default === 'boolean'
    && typeof v.created_at === 'string' && Number.isFinite(Date.parse(v.created_at)) && typeof v.updated_at === 'string' && Number.isFinite(Date.parse(v.updated_at))
}
const isDefaults = (v: unknown): v is NotifyDefaults => isObject(v) && exact(v, ['ids', 'revision']) && integer(v.revision, 1) && Array.isArray(v.ids) && v.ids.length <= 4096 && v.ids.every(id) && new Set(v.ids).size === v.ids.length
const snapshot = (v: unknown): v is DeliverySnapshot => isObject(v) && exact(v, ['id', 'name', 'channel', 'revision']) && id(v.id) && typeof v.name === 'string' && typeof v.channel === 'string' && types.includes(v.channel) && integer(v.revision, 1)
const event = (v: unknown): v is DeliveryEvent => isObject(v) && exact(v, ['run_id', 'status', 'retry_attempt']) && typeof v.run_id === 'string' && /^run_[a-f0-9]{32}$/.test(v.run_id)
  && typeof v.status === 'string' && ['success', 'failed', 'start_failed', 'timeout', 'stopped', 'unknown'].includes(v.status) && integer(v.retry_attempt) && Number(v.retry_attempt) <= 5
export const isSystemEvent = (v: unknown): v is SystemDeliveryEvent => isObject(v) && typeof v.event_id === 'string' && /^[a-f0-9]{32}$/.test(v.event_id)
  && (v.type === 'page_open' && exact(v, ['event_id', 'type', 'page']) && typeof v.page === 'string' && Object.hasOwn(notificationPages, v.page)
    || (v.type === 'login_locked' || v.type === 'webdav_backup_failed') && exact(v, ['event_id', 'type']))
export function systemEventLabel(event: SystemDeliveryEvent): string {
  if (event.type === 'webdav_backup_failed') return msg('WebDAV 自动备份失败')
  return event.type === 'page_open' ? msg('页面打开 · {page}', { page: msg(notificationPages[event.page!]) }) : msg('登录失败锁定告警')
}
const scriptEvent = (v: unknown): v is ScriptDeliveryEvent => isObject(v) && exact(v, ['run_id'])
  && typeof v.run_id === 'string' && /^run_[a-f0-9]{32}$/.test(v.run_id)
export function isDelivery(v: unknown): v is Delivery {
  if (!isObject(v)) return false
  const keys = ['snapshot', 'retry_of', ...(v.event === undefined ? [] : ['event']), ...(v.system_event === undefined ? [] : ['system_event']), ...(v.script === undefined ? [] : ['script'])]
  if (!exact(v, ['job', ...keys]) || !isJob(v.job) || Object.keys(v.job).length !== 14
    || !['notifications.test', 'notifications.event', 'notifications.script'].includes(v.job.kind)
    || (v.job.kind === 'notifications.event' ? !(event(v.event) && v.system_event === undefined && v.script === undefined || isSystemEvent(v.system_event) && v.event === undefined && v.script === undefined)
      : v.job.kind === 'notifications.script' ? !(scriptEvent(v.script) && v.event === undefined && v.system_event === undefined) : v.event !== undefined || v.system_event !== undefined || v.script !== undefined)
    || v.job.resource_type !== 'notification_delivery' || !snapshot(v.snapshot)
    || v.job.resource_id !== v.snapshot.id || !(v.retry_of === '' || jobID(v.retry_of))) return false
  const saved = v.snapshot
  const savedEvent = event(v.event) ? v.event : undefined
  const savedSystem = isSystemEvent(v.system_event) ? v.system_event : undefined
  const savedScript = scriptEvent(v.script) ? v.script : undefined
  return [v.job.result, v.job.progress].every(data => data === null || isObject(data) && (Object.keys(data).length === 0
    || exact(data, keys) && snapshot(data.snapshot) && data.retry_of === v.retry_of
      && (savedEvent === undefined ? data.event === undefined : event(data.event) && data.event.run_id === savedEvent.run_id && data.event.status === savedEvent.status && data.event.retry_attempt === savedEvent.retry_attempt)
      && (savedSystem === undefined ? data.system_event === undefined : isSystemEvent(data.system_event) && data.system_event.event_id === savedSystem.event_id && data.system_event.type === savedSystem.type && data.system_event.page === savedSystem.page)
      && (savedScript === undefined ? data.script === undefined : scriptEvent(data.script) && data.script.run_id === savedScript.run_id)
      && Object.keys(saved).every(key => saved[key as keyof DeliverySnapshot] === (data.snapshot as DeliverySnapshot)[key as keyof DeliverySnapshot])))
}
export function submitPageOpen(page: NotificationPage, reference: RequestRef, signal?: AbortSignal) {
  return api.request('notifications/page-open', (v, status): v is Operation => status === 200 && isOperation(v) && v.kind === 'notifications.page_open' && v.resource_type === 'notification_event'
    && v.resource_id === reference.request_id && v.request_id === reference.request_id && v.state === 'succeeded' && isObject(v.result) && exact(v.result, ['system_event', 'channel_count'])
    && isSystemEvent(v.result.system_event) && v.result.system_event.event_id === reference.request_id && v.result.system_event.type === 'page_open' && v.result.system_event.page === page
    && integer(v.result.channel_count) && Number(v.result.channel_count) <= 4096, { method: 'POST', body: { page }, reference, signal })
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
export function listDeliveries(page = 1, signal?: AbortSignal, pageSize = 20) {
  if (!Number.isSafeInteger(pageSize) || pageSize < 1 || pageSize > 100) throw new ApiError('invalid_request')
  return api.request('notification-deliveries', (v, status): v is DeliveryPage => status === 200 && isObject(v) && exact(v, ['items', 'page', 'page_size', 'total', ...(v.pending_count === undefined ? [] : ['pending_count'])]) && (v.pending_count === undefined || integer(v.pending_count, 1)) && v.page === page && v.page_size === pageSize
    && Array.isArray(v.items) && v.items.length <= pageSize && v.items.every(isDelivery) && new Set(v.items.map(d => d.job.id)).size === v.items.length && integer(v.total, v.items.length), { query: { page, page_size: pageSize }, signal })
}
export function getDelivery(deliveryID: string, signal?: AbortSignal) {
  if (!jobID(deliveryID)) throw new ApiError('invalid_request')
  return api.request(`notification-deliveries/${deliveryID}`, (v, status): v is Delivery => status === 200 && isDelivery(v) && v.job.id === deliveryID, { signal })
}
export function cancelDelivery(job: Job, reference: RequestRef) {
  if (!jobID(job.id) || job.resource_type !== 'notification_delivery' || job.cancel_requested || !['queued', 'running'].includes(job.status)) throw new ApiError('invalid_request')
  return api.request(`jobs/${job.id}/cancel`, (v, status): v is Operation => status === 202 && isOperation(v)
    && v.kind === 'jobs.cancel' && v.request_id === reference.request_id && v.resource_type === 'job' && v.resource_id === job.id
    && isObject(v.result) && v.result.job_id === job.id && v.result.cancel_requested === true,
  { method: 'POST', reference, body: { expected_version: job.version } })
}
export function submitDelivery(channel: Channel, reference: RequestRef, retry?: Delivery) {
  const kind = retry?.job.kind ?? 'notifications.test'
  return api.request(retry ? `notification-deliveries/${retry.job.id}/retry` : `notifications/${channel.id}/test`, (v, status): v is DeliverySubmission => status === 202 && isObject(v) && exact(v, ['operation', 'job'])
    && isOperation(v.operation) && isJob(v.job) && v.operation.kind === kind && v.operation.resource_type === 'notification_delivery' && v.operation.request_id === reference.request_id
    && v.operation.resource_id === v.job.id && v.operation.id === v.job.operation_id && v.operation.state === 'accepted' && v.job.kind === kind && v.job.resource_type === 'notification_delivery' && v.job.resource_id === channel.id && v.job.status === 'queued', {
    method: 'POST', reference, body: retry ? { expected_version: retry.job.version, channel_revision: channel.revision } : { revision: channel.revision },
  })
}
