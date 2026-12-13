import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type Operation } from './models'
import { proxyID, proxyTypes, type ProxyConfig, type ProxyInput, type ProxyType } from './proxies'

export type CheckMode = 'test' | 'quality'
export interface CheckSnapshot { origin: 'saved' | 'draft'; proxy_id: string; revision: number; name: string; type: ProxyType; host: string; port: number | null; url: string; enabled: boolean; password_set: boolean }
export interface Probe { target: string; attempt: number; mode: CheckMode; http_status: number; duration_ms: number; bytes: number; reachable: boolean; complete: boolean; code: string }
export interface CheckResult { snapshot: CheckSnapshot; mode: CheckMode; retry_of: string; items: Probe[] }
export interface ProxyCheck { job: Job; snapshot: CheckSnapshot; mode: CheckMode; targets: string[]; retry_of: string }
export interface CheckPage { items: ProxyCheck[]; page: number; page_size: number; total: number }
export interface CheckSubmission { operation: Operation; job: Job }
const jobID = (value: unknown): value is string => typeof value === 'string' && /^job_[a-f0-9]{32}$/.test(value)
const mode = (value: unknown): value is CheckMode => value === 'test' || value === 'quality'
const integer = (value: unknown, min = 0, max = Number.MAX_SAFE_INTEGER) => Number.isSafeInteger(value) && Number(value) >= min && Number(value) <= max
const exact = (value: Record<string, unknown>, keys: string[]) => Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key))
function isSnapshot(value: unknown): value is CheckSnapshot {
  return isObject(value) && exact(value, ['origin', 'proxy_id', 'revision', 'name', 'type', 'host', 'port', 'url', 'enabled', 'password_set'])
    && (value.origin === 'saved' ? proxyID(value.proxy_id) && integer(value.revision, 1) : value.origin === 'draft' && value.proxy_id === '' && value.revision === 0)
    && typeof value.name === 'string' && typeof value.type === 'string' && proxyTypes.includes(value.type as ProxyType)
    && typeof value.host === 'string' && typeof value.url === 'string' && typeof value.enabled === 'boolean' && typeof value.password_set === 'boolean'
    && (value.type === 'github' ? value.port === null && !value.password_set : integer(value.port, 1, 65535))
}
function isCheckJob(value: unknown): value is Job {
  return isJob(value) && Object.keys(value).length === 14 && value.kind === 'proxies.check' && value.resource_type === 'proxy_check'
}
export function checkResult(value: unknown, check: ProxyCheck): CheckResult | null {
  if (!isObject(value) || !exact(value, ['snapshot', 'mode', 'retry_of', 'items']) || !isSnapshot(value.snapshot)
    || value.mode !== check.mode || value.retry_of !== check.retry_of || !Array.isArray(value.items) || value.items.length > check.targets.length * (check.mode === 'quality' ? 3 : 1)) return null
  const snapshot = value.snapshot
  if (Object.keys(check.snapshot).some(key => snapshot[key as keyof CheckSnapshot] !== check.snapshot[key as keyof CheckSnapshot])) return null
  const seen = new Set<string>()
  for (const item of value.items) {
    if (!isObject(item) || !exact(item, ['target', 'attempt', 'mode', 'http_status', 'duration_ms', 'bytes', 'reachable', 'complete', 'code'])
      || typeof item.target !== 'string' || !check.targets.includes(item.target) || !integer(item.attempt, 1, check.mode === 'quality' ? 3 : 1)
      || item.mode !== check.mode || !integer(item.http_status, 0, 599) || !integer(item.duration_ms) || !integer(item.bytes, 0, 65536)
      || typeof item.reachable !== 'boolean' || typeof item.complete !== 'boolean' || typeof item.code !== 'string' || !/^(?:[a-z][a-z0-9_]{0,63})?$/.test(item.code)) return null
    const key = `${item.target}:${item.attempt}`
    if (seen.has(key)) return null
    seen.add(key)
  }
  return value as unknown as CheckResult
}
export function isProxyCheck(value: unknown): value is ProxyCheck {
  if (!isObject(value) || !exact(value, ['job', 'snapshot', 'mode', 'targets', 'retry_of']) || !isCheckJob(value.job) || !isSnapshot(value.snapshot)
    || !mode(value.mode) || !Array.isArray(value.targets) || value.targets.length < 1 || value.targets.length > 3
    || !value.targets.every(target => typeof target === 'string' && /^https?:\/\//.test(target)) || new Set(value.targets).size !== value.targets.length
    || !(value.retry_of === '' || jobID(value.retry_of)) || value.job.resource_id !== (value.snapshot.origin === 'saved' ? value.snapshot.proxy_id : null)) return false
  const check = value as unknown as ProxyCheck
  return [check.job.progress, check.job.result].every(result => result === null || isObject(result) && Object.keys(result).length === 0 || checkResult(result, check) !== null)
}
export async function listChecks(page = 1, signal?: AbortSignal): Promise<CheckPage> {
  if (!integer(page, 1, 1000000)) throw new ApiError('invalid_request')
  return api.request('proxy-checks', (value, status): value is CheckPage => status === 200 && isObject(value) && exact(value, ['items', 'page', 'page_size', 'total'])
    && value.page === page && value.page_size === 20 && Array.isArray(value.items) && value.items.length <= 20 && value.items.every(isProxyCheck)
    && new Set(value.items.map(item => item.job.id)).size === value.items.length && integer(value.total, value.items.length), { query: { page, page_size: 20 }, signal })
}
export async function getCheck(id: string, signal?: AbortSignal): Promise<ProxyCheck> {
  if (!jobID(id)) throw new ApiError('invalid_request')
  return api.request(`proxy-checks/${id}`, (value, status): value is ProxyCheck => status === 200 && isProxyCheck(value) && value.job.id === id, { signal })
}
async function submit(path: string, body: unknown, reference: RequestRef): Promise<CheckSubmission> {
  return api.request(path, (value, status): value is CheckSubmission => status === 202 && isObject(value) && exact(value, ['operation', 'job'])
    && isOperation(value.operation) && isCheckJob(value.job) && value.operation.kind === 'proxies.check' && value.operation.resource_type === 'proxy_check'
    && value.operation.request_id === reference.request_id && value.operation.resource_id === value.job.id && value.operation.id === value.job.operation_id
    && value.operation.state === 'accepted' && value.job.status === 'queued', { method: 'POST', body, reference })
}
export function submitSavedCheck(proxy: ProxyConfig, selectedMode: CheckMode, targets: string[], reference: RequestRef) {
  return submit(`proxies/${proxy.id}/checks`, { revision: proxy.revision, mode: selectedMode, targets }, reference)
}
export function submitDraftCheck(configuration: ProxyInput, base: ProxyConfig | null, selectedMode: CheckMode, targets: string[], reference: RequestRef) {
  return submit('proxy-checks', { configuration, mode: selectedMode, targets, revision: base?.revision ?? 0, base_proxy_id: base?.id ?? '' }, reference)
}
export function retryCheck(check: ProxyCheck, revision: number, reference: RequestRef) {
  return submit(`proxy-checks/${check.job.id}/retry`, { expected_version: check.job.version, proxy_revision: revision }, reference)
}
