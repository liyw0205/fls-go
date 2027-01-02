import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type JobStatus, type Operation } from './models'

const hex32 = (value: unknown): value is string => typeof value === 'string' && /^[0-9a-f]{32}$/.test(value)
const readable = (value: unknown, max: number, empty = true): value is string => typeof value === 'string'
  && value.length <= max && (empty || value.length > 0) && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/u.test(value)
const nullable = (value: unknown, check: (item: string) => boolean): value is string | null =>
  value === null || typeof value === 'string' && check(value)
const date = (value: unknown): value is string | null => value === null || typeof value === 'string' && value.length <= 64 && Number.isFinite(Date.parse(value))
const subscriptionID = (value: unknown): value is string => typeof value === 'string' && /^sub_[0-9a-f]{32}$/.test(value)

export interface SubscriptionInput {
  name: string
  repository_url: string
  ref: string
  target_dir: string
  cron: string
  whitelist: string
  blacklist: string
  dependence: string
  extensions: string
  use_task_json: boolean
  auto_add: boolean
  auto_remove: boolean
  enabled: boolean
  task_enabled: boolean
  collection_id: string | null
  proxy_id: string | null
  remark: string
}

export interface Subscription extends SubscriptionInput {
  id: string
  revision: number
  last_synced_at: string | null
  last_status: string
  last_message: string
  next_run_at: string | null
  task_count: number
  created_at: string
  updated_at: string
}

export interface SubscriptionPage { items: Subscription[]; page: number; page_size: number; total: number }

export interface ManagedTask {
  task_id: string
  name: string
  remote_name: string
  source_file: string
  enabled: boolean
  revision: number
  cron: string
}

export interface SubscriptionTaskList { items: ManagedTask[]; total: number }

export interface SyncResult {
  subscription_id: string
  path: string
  head: string
  source: string
  found: number
  matched: number
  created: number
  updated: number
  deleted: number
  skipped: number
  unchanged: number
  busy_skipped: number
  dependence?: number
  dependence_files?: string[]
  busy_names?: string[]
  filtered_names?: string[]
  warnings?: string[]
}

export interface SyncHistoryItem {
  id: string
  trigger: string
  status: JobStatus
  progress: { phase: string; found?: number } | null
  result: SyncResult | null
  code: string
  message: string
  cancel_requested: boolean
  created_at: string
  updated_at: string
  request_id?: string
  operation_id?: string
  version?: string
}
export interface SyncHistoryPage { items: SyncHistoryItem[]; page: number; page_size: number; total: number }

const count = (value: unknown) => Number.isSafeInteger(value) && Number(value) >= 0
const names = (value: unknown) => value === undefined || Array.isArray(value) && value.every(item => typeof item === 'string')
function syncResult(value: unknown, id: string): value is SyncResult {
  return isObject(value) && value.subscription_id === id && typeof value.path === 'string'
    && typeof value.head === 'string' && typeof value.source === 'string'
    && [value.found, value.matched, value.created, value.updated, value.deleted, value.skipped, value.unchanged, value.busy_skipped].every(count)
    && (value.dependence === undefined || count(value.dependence))
    && [value.dependence_files, value.busy_names, value.filtered_names, value.warnings].every(names)
}
function historyItem(value: unknown, id: string): value is SyncHistoryItem {
  return isObject(value) && typeof value.id === 'string' && /^job_[a-f0-9]{32}$/.test(value.id)
    && typeof value.trigger === 'string' && typeof value.status === 'string' && typeof value.cancel_requested === 'boolean'
    && typeof value.code === 'string' && typeof value.message === 'string'
    && date(value.created_at) && value.created_at !== null && date(value.updated_at) && value.updated_at !== null
    && (value.result === null || syncResult(value.result, id))
    && (value.progress === null || isObject(value.progress) && typeof value.progress.phase === 'string'
      && (value.progress.found === undefined || count(value.progress.found)))
    && (value.request_id === undefined || hex32(value.request_id))
    && (value.operation_id === undefined || typeof value.operation_id === 'string' && /^op_[a-f0-9]{32}$/.test(value.operation_id))
    && (value.version === undefined || typeof value.version === 'string')
}
export function listSubscriptionHistory(id: string, page: number, pageSize: number, signal?: AbortSignal): Promise<SyncHistoryPage> {
  return api.request(`subscriptions/${id}/history`, (value, status): value is SyncHistoryPage => status === 200 && isObject(value)
    && value.page === page && value.page_size === pageSize && count(value.total) && Array.isArray(value.items)
    && value.items.length <= pageSize && value.items.length <= Number(value.total) && value.items.every(item => historyItem(item, id)),
  { query: { page, page_size: pageSize }, signal })
}

export interface SyncSubmission { operation: Operation; job: Job }
export interface SubscriptionDeleteResult { id: string; deleted: boolean; tasks_retained: boolean }

export const emptySubscriptionInput = (): SubscriptionInput => ({
  name: '', repository_url: '', ref: '', target_dir: '', cron: '', whitelist: '', blacklist: '', dependence: '', extensions: 'py,js,ts,sh',
  use_task_json: false, auto_add: true, auto_remove: false, enabled: true, task_enabled: true,
  collection_id: null, proxy_id: null, remark: '',
})

const isSubscription = (value: unknown): value is Subscription => isObject(value)
  && subscriptionID(value.id) && readable(value.name, 200, false) && readable(value.repository_url, 4096, false)
  && readable(value.ref, 200) && readable(value.target_dir, 1000, false) && readable(value.cron, 100)
  && readable(value.whitelist, 2000) && readable(value.blacklist, 2000) && readable(value.dependence, 2000) && readable(value.extensions, 2000)
  && typeof value.use_task_json === 'boolean' && typeof value.auto_add === 'boolean' && typeof value.auto_remove === 'boolean'
  && typeof value.enabled === 'boolean' && typeof value.task_enabled === 'boolean'
  && nullable(value.collection_id, item => item.length > 0 && item.length <= 200)
  && nullable(value.proxy_id, item => item.length > 0 && item.length <= 200)
  && readable(value.remark, 2000) && Number.isSafeInteger(value.revision) && Number(value.revision) >= 1
  && date(value.last_synced_at) && readable(value.last_status, 32) && readable(value.last_message, 2000)
  && date(value.next_run_at) && Number.isSafeInteger(value.task_count) && Number(value.task_count) >= 0
  && date(value.created_at) && value.created_at !== null && date(value.updated_at) && value.updated_at !== null

const isPage = (value: unknown, page: number, pageSize: number): value is SubscriptionPage => isObject(value)
  && Array.isArray(value.items) && value.items.length <= pageSize && value.items.every(isSubscription)
  && value.page === page && value.page_size === pageSize
  && Number.isSafeInteger(value.total) && Number(value.total) >= 0 && value.items.length <= Number(value.total)

const isManagedTask = (value: unknown): value is ManagedTask => isObject(value)
  && typeof value.task_id === 'string' && /^task_[0-9a-f]{32}$/.test(value.task_id)
  && readable(value.name, 200, false) && readable(value.remote_name, 200) && readable(value.source_file, 1000)
  && typeof value.enabled === 'boolean' && Number.isSafeInteger(value.revision) && Number(value.revision) >= 1
  && readable(value.cron, 100)

const isTaskList = (value: unknown): value is SubscriptionTaskList => isObject(value)
  && Array.isArray(value.items) && value.items.length <= 500 && value.items.every(isManagedTask)
  && value.total === value.items.length

function receiptSubscription(value: unknown, status: number, kind: string, created: Subscription | null): Subscription | null {
  if (!isOperation(value) || value.kind !== kind || value.state !== 'succeeded') return null
  if (!isObject(value.result) || !isSubscription(value.result.subscription)) return null
  const subscription = value.result.subscription
  if (created) {
    if (status !== 200 || subscription.id !== created.id || subscription.revision !== created.revision + 1) return null
  } else if (status !== 201) {
    return null
  }
  return subscription
}

export async function listSubscriptions(page: number, pageSize: number, signal?: AbortSignal): Promise<SubscriptionPage> {
  return api.request('subscriptions', (value, status): value is SubscriptionPage => status === 200 && isPage(value, page, pageSize), {
    query: { page, page_size: pageSize }, signal,
  })
}
export async function getSubscription(id: string, signal?: AbortSignal): Promise<Subscription> {
  return api.request(`subscriptions/${id}`, (value, status): value is Subscription => status === 200 && isSubscription(value), { signal })
}
export async function listSubscriptionTasks(id: string, signal?: AbortSignal): Promise<SubscriptionTaskList> {
  return api.request(`subscriptions/${id}/tasks`, (value, status): value is SubscriptionTaskList => status === 200 && isTaskList(value), { signal })
}
export async function createSubscription(input: SubscriptionInput, reference: RequestRef, signal?: AbortSignal): Promise<Subscription> {
  const created = await api.request('subscriptions', (value, status): value is Operation => status === 201 && receiptSubscription(value, status, 'subscriptions.create', null) !== null, {
    method: 'POST', body: input, reference, signal,
  })
  return receiptSubscription(created, 201, 'subscriptions.create', null) as Subscription
}
export async function updateSubscription(current: Subscription, input: SubscriptionInput, reference: RequestRef, signal?: AbortSignal): Promise<Subscription> {
  const updated = await api.request(`subscriptions/${current.id}`, (value, status): value is Operation => status === 200 && receiptSubscription(value, status, 'subscriptions.update', current) !== null, {
    method: 'PUT', body: { ...input, revision: current.revision }, reference, signal,
  })
  return receiptSubscription(updated, 200, 'subscriptions.update', current) as Subscription
}
export async function deleteSubscription(current: Subscription, reference: RequestRef, signal?: AbortSignal): Promise<SubscriptionDeleteResult> {
  const receipt = await api.request(`subscriptions/${current.id}`, (value, status): value is Operation => status === 200 && isOperation(value)
    && value.kind === 'subscriptions.delete' && value.state === 'succeeded' && isObject(value.result)
    && value.result.id === current.id && value.result.deleted === true && typeof value.result.tasks_retained === 'boolean', {
    method: 'DELETE', body: { revision: current.revision }, reference, signal,
  })
  return receipt.result as SubscriptionDeleteResult
}
export async function syncSubscription(id: string, reference: RequestRef, signal?: AbortSignal): Promise<SyncSubmission> {
  return api.request(`subscriptions/${id}/sync`, (value, status): value is SyncSubmission => status === 202 && isObject(value)
    && isOperation(value.operation) && value.operation.kind === 'subscriptions.sync' && isJob(value.job) && value.job.kind === 'subscriptions.sync'
    && value.job.resource_id === id && value.job.operation_id === value.operation.id && value.operation.resource_id === value.job.id, {
    method: 'POST', body: {}, reference, signal,
  })
}
export { hex32, ApiError }
