import { api, ApiError, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type Operation } from './models'

export interface Runtime {
  name: string
  label: string
  status: 'available' | 'missing' | 'error' | 'unsupported'
  command: string
  version: string
  error: string
  install_supported: boolean
  manual_url: string
  reason?: string
}

export type RuntimeEnvironment = 'host' | 'chroot' | 'proot'
export interface RuntimeCatalog { items: Runtime[]; platform?: string; environment?: RuntimeEnvironment }

export interface Package { name: string; version: string }
export interface PackagePage { items: Package[]; query: string; page: number; page_size: number; total: number }
export interface DependencySubmission { operation: Operation; job: Job }
export interface DependencyLog { job_id: string; status: Job['status']; text: string; truncated: boolean }
export interface JobPage { items: Job[]; page: number; page_size: number; total: number }

const safeText = (value: unknown, limit: number): value is string => typeof value === 'string' && value.length <= limit && !/[\u0000-\u001f\u007f]/u.test(value)
const packageName = (value: unknown): value is string => typeof value === 'string' && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value)
export const validPackageRequirement = (value: string): boolean => value.length <= 200
  && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}(\[[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*\])?((===|==|!=|~=|<=|>=|<|>)[A-Za-z0-9.*+!_-]+(,(===|==|!=|~=|<=|>=|<|>)[A-Za-z0-9.*+!_-]+)*)?$/.test(value)
const runtimeNames = ['python', 'bash', 'node', 'typescript', 'php', 'ruby', 'perl', 'lua', 'java']

function isRuntime(value: unknown): value is Runtime {
  if (!isObject(value) || !safeText(value.name, 80) || !safeText(value.label, 80)
    || !['available', 'missing', 'error', 'unsupported'].includes(String(value.status)) || !safeText(value.command, 2048) || !safeText(value.version, 200)
    || !safeText(value.error, 300) || typeof value.install_supported !== 'boolean' || !safeText(value.manual_url, 2048)
    || value.reason !== undefined && !safeText(value.reason, 1000)) return false
  if (value.manual_url) {
    try { if (new URL(value.manual_url).protocol !== 'https:') return false } catch { return false }
  }
  return true
}

function isPackage(value: unknown): value is Package {
  return isObject(value) && packageName(value.name) && safeText(value.version, 200)
}

function isPackagePage(value: unknown): value is PackagePage {
  return isObject(value) && Array.isArray(value.items) && value.items.length <= Number(value.page_size)
    && value.items.every(isPackage) && safeText(value.query, 200) && Number.isSafeInteger(value.page) && Number(value.page) >= 1
    && Number.isSafeInteger(value.page_size) && Number(value.page_size) >= 1 && Number(value.page_size) <= 100
    && Number.isSafeInteger(value.total) && Number(value.total) >= 0
}

function isSubmission(value: unknown, status: number, reference: RequestRef, kind: string): value is DependencySubmission {
  if (status !== 202 || !isObject(value) || !isOperation(value.operation) || !isJob(value.job)) return false
  const operation = value.operation
  const job = value.job
  const expectedType: Record<string, string> = { 'dependencies.install': 'python_package', 'runners.install': 'script_runtime', 'chrootenv.prepare': 'chroot_env' }
  const expected = expectedType[kind] ?? ''
  const stateMatches = job.status === 'queued' ? operation.state === 'accepted' : operation.state === job.status
  return job.kind === kind && job.resource_type === expected && operation.kind === job.kind
    && operation.resource_type === job.resource_type && operation.resource_id === job.id && operation.request_id === reference.request_id
    && operation.id === job.operation_id && stateMatches
}

export async function listRuntimes(signal?: AbortSignal): Promise<RuntimeCatalog> {
  return api.request('runners', (value, status): value is RuntimeCatalog => status === 200 && isObject(value)
    && Array.isArray(value.items) && value.items.every(isRuntime)
    && (value.platform === undefined || safeText(value.platform, 80))
    && (value.environment === undefined || value.environment === 'host' || value.environment === 'chroot' || value.environment === 'proot'), { signal, timeout: 15000 })
}

export async function listPackages(page: number, pageSize: number, query: string, signal?: AbortSignal): Promise<PackagePage> {
  if (!Number.isSafeInteger(page) || page < 1 || page > 1000000 || !Number.isSafeInteger(pageSize) || pageSize < 1 || pageSize > 100
    || new TextEncoder().encode(query).byteLength > 200 || /[\u0000-\u001f\u007f]/u.test(query)) throw new ApiError('invalid_request')
  return api.request('dependencies/packages', (value, status): value is PackagePage => status === 200 && isPackagePage(value), {
    query: { page, page_size: pageSize, q: query }, signal, timeout: 40000,
  })
}

export async function listEnvironmentJobs(kind: string, page: number, signal?: AbortSignal): Promise<JobPage> {
  if (!['dependencies.install', 'runners.install', 'chrootenv.prepare'].includes(kind) || !Number.isSafeInteger(page) || page < 1 || page > 1000000) throw new ApiError('invalid_request')
  return api.request('jobs', (value, status): value is JobPage => status === 200 && isObject(value)
    && Array.isArray(value.items) && value.items.length <= 20 && value.items.every(isJob) && value.items.every(item => item.kind === kind)
    && Number.isSafeInteger(value.page) && Number(value.page) >= 1 && Number(value.page) <= page
    && value.page_size === 20 && Number.isSafeInteger(value.total) && Number(value.total) >= 0, {
    query: { kind, page, page_size: 20 }, signal,
  })
}

export async function installPackage(action: 'install' | 'uninstall', name: string, reference: RequestRef, signal?: AbortSignal): Promise<DependencySubmission> {
  if (!['install', 'uninstall'].includes(action) || !(action === 'install' ? validPackageRequirement(name) : packageName(name))) throw new ApiError('invalid_request')
  return api.request('dependencies/install', (value, status): value is DependencySubmission => isSubmission(value, status, reference, 'dependencies.install'), {
    method: 'POST', body: { action, name }, reference, signal, timeout: 15000,
  })
}

export async function installRuntime(name: string, reference: RequestRef, signal?: AbortSignal): Promise<DependencySubmission> {
  if (!runtimeNames.includes(name) || name === 'cmd') throw new ApiError('invalid_request')
  return api.request('runners/install', (value, status): value is DependencySubmission => isSubmission(value, status, reference, 'runners.install'), {
    method: 'POST', body: { name }, reference, signal, timeout: 15000,
  })
}

export async function tailDependencyInstallLog(jobID: string, lines = 200, signal?: AbortSignal): Promise<DependencyLog> {
  if (!/^job_[0-9a-f]{32}$/.test(jobID) || !Number.isSafeInteger(lines) || lines < 1 || lines > 1200) throw new ApiError('invalid_request')
  return api.request(`dependencies/jobs/${jobID}/log`, (value, status): value is DependencyLog => status === 200
    && isObject(value) && value.job_id === jobID
    && ['queued', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown'].includes(String(value.status))
    && typeof value.text === 'string' && new TextEncoder().encode(value.text).byteLength <= 256 * 1024 && typeof value.truncated === 'boolean', {
    query: { lines }, signal,
  })
}

export interface ChrootEnvStatus {
  configured: boolean
  ready: boolean
  state: string
  release?: string
  sha256?: string
  prepared_at?: string
  module_available?: boolean
  module_sha256?: string
  module_release?: string
  needs_rebuild?: boolean
  error?: string
}

function isChrootStatus(value: unknown): value is ChrootEnvStatus {
  return isObject(value) && typeof value.configured === 'boolean' && typeof value.ready === 'boolean'
    && safeText(value.state, 40)
    && (value.release === undefined || safeText(value.release, 80))
    && (value.sha256 === undefined || safeText(value.sha256, 80))
    && (value.prepared_at === undefined || safeText(value.prepared_at, 60))
    && (value.module_available === undefined || typeof value.module_available === 'boolean')
    && (value.module_sha256 === undefined || safeText(value.module_sha256, 80))
    && (value.module_release === undefined || safeText(value.module_release, 80))
    && (value.needs_rebuild === undefined || typeof value.needs_rebuild === 'boolean')
    && (value.error === undefined || safeText(value.error, 1000))
}

export async function getChrootEnv(signal?: AbortSignal): Promise<ChrootEnvStatus> {
  return api.request('chroot-env', (value, status): value is ChrootEnvStatus => status === 200 && isChrootStatus(value), { signal, timeout: 10000 })
}

export async function prepareChrootEnv(action: 'install' | 'rebuild', reference: RequestRef, signal?: AbortSignal): Promise<DependencySubmission> {
  if (!['install', 'rebuild'].includes(action)) throw new ApiError('invalid_request')
  return api.request('chroot-env/prepare', (value, status): value is DependencySubmission => isSubmission(value, status, reference, 'chrootenv.prepare'), {
    method: 'POST', body: { action }, reference, signal, timeout: 15000,
  })
}
