export interface RequestRef {
  request_id: string
  idempotency_key: string
}

export type ApiErrorKind = 'invalid_request' | 'read_error' | 'cancelled' | 'unknown' | 'unauthenticated' | 'forbidden' | 'not_found' | 'conflict' | 'busy'

const messages: Record<ApiErrorKind, string> = {
  invalid_request: '填写内容有误，请检查后重试。',
  read_error: '无法加载服务返回的信息，请稍后重试。',
  cancelled: '已取消本次加载。',
  unknown: '无法确认是否保存成功，请先查看操作记录，不要重复操作。',
  unauthenticated: '登录已失效，请重新登录。',
  forbidden: '当前账号没有权限执行此操作，请刷新页面或重新登录后再试。',
  not_found: '没有找到对应的操作或内容。',
  conflict: '内容已在别处更新，请刷新后重试。',
  busy: '服务正忙，请稍后重试。',
}

export class ApiError extends Error {
  constructor(
    public readonly kind: ApiErrorKind,
    public readonly status?: number,
    public readonly reference?: RequestRef,
    public readonly retryAfter?: number,
    // Only stable error codes needed for recovery are retained; message text stays server-side.
    public readonly code?: string,
  ) {
    super(messages[kind])
    this.name = 'ApiError'
  }
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  body?: unknown
  reference?: RequestRef
  signal?: AbortSignal
  timeout?: number
  csrf?: string
  query?: Record<string, string | number | boolean>
  // Raw uploads and these two headers belong exclusively to this restore contract.
  backupRestore?: { sha256: string; confirm: 'new-isolated-root'; contents?: string[] }
}

export function newRequestRef(): RequestRef {
  const random = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('')
  return { request_id: random(), idempotency_key: random() }
}

const maxResponseBytes = 2 * 1024 * 1024
const maxRequestBytes = 1024 * 1024
const maxFileJSONBytes = 6 * 2 * 1024 * 1024 + 8192
const authSettingsWrites = new Set([
  'settings/password', 'settings/totp/enrollment', 'settings/totp/confirm', 'settings/totp/disable',
  'settings/auth/notification', 'settings/auth/notification/enrollment',
  'settings/auth/notification/confirm', 'settings/auth/notification/disable',
])
export interface FileResponse<T> { data: T; cleanupPending: boolean | null; pending: boolean }
const isObject = (value: unknown): value is Record<string, unknown> => value !== null && typeof value === 'object' && !Array.isArray(value)
const isRef = (value: RequestRef): boolean => /^[0-9a-f]{32}$/.test(value.request_id) && /^[0-9a-f]{32}$/.test(value.idempotency_key)

const storedBackupPath = /^backups\/backup-\d{8}-\d{6}-[a-f0-9]{8}\.zip(?:\/restore)?$/

function apiPath(path: string, query?: RequestOptions['query'], file = false): string {
  if (!/^[A-Za-z0-9_-]+(?:\/[A-Za-z0-9_-]+)*$/.test(path) && !storedBackupPath.test(path)) throw new ApiError('invalid_request')
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query ?? {})) {
    const longPath = file && (path === 'scripts/tree' || path === 'scripts/file' || path === 'scripts/change-preview' || path === 'tasks/file-references/preview')
      && (key === 'path' || key === 'destination' || key === 'source_path' || key === 'destination_path')
    if (!/^[a-z][a-z0-9_]{0,63}$/.test(key) || (longPath ? new TextEncoder().encode(String(value)).byteLength > 1000 : String(value).length > 256) || typeof value === 'number' && !Number.isFinite(value)) throw new ApiError('invalid_request')
    params.set(key, String(value))
  }
  return `/api/v1/${path}${params.size ? `?${params}` : ''}`
}

async function abortable<T>(work: Promise<T>, signal: AbortSignal): Promise<T> {
  let abort: () => void = () => undefined
  const stopped = new Promise<never>((_, reject) => {
    abort = () => reject(new Error('request stopped'))
    if (signal.aborted) abort()
    else signal.addEventListener('abort', abort, { once: true })
  })
  try { return await Promise.race([work, stopped]) }
  finally { signal.removeEventListener('abort', abort) }
}

async function readJSON(response: Response, signal: AbortSignal, maximum = maxResponseBytes): Promise<unknown> {
  const length = response.headers.get('Content-Length')
  if (length !== null && (!/^\d+$/.test(length) || Number(length) > maximum)) throw new Error('invalid response size')
  if (!/^application\/json(?:\s*;|$)/i.test(response.headers.get('Content-Type') ?? '') || !response.body) throw new Error('invalid response type')
  const reader = response.body.getReader()
  const cancel = () => { void reader.cancel().catch(() => undefined) }
  signal.addEventListener('abort', cancel, { once: true })
  const decoder = new TextDecoder('utf-8', { fatal: true })
  let bytes = 0
  let text = ''
  try {
    for (;;) {
      const part = await abortable(reader.read(), signal)
      if (part.done) break
      bytes += part.value.byteLength
      if (bytes > maximum) throw new Error('invalid response size')
      text += decoder.decode(part.value, { stream: true })
    }
    text += decoder.decode()
    return JSON.parse(text) as unknown
  } catch (error) {
    await reader.cancel().catch(() => undefined)
    throw error
  } finally {
    reader.releaseLock()
    signal.removeEventListener('abort', cancel)
  }
}

function retryAfter(response: Response): number | undefined {
  const value = response.headers.get('Retry-After')
  if (!value) return undefined
  const seconds = /^\d+$/.test(value) ? Number(value) : Math.ceil((Date.parse(value) - Date.now()) / 1000)
  return Number.isFinite(seconds) ? Math.max(0, Math.min(seconds, 86400)) : undefined
}

export class ApiClient {
  csrf: string | null = null
  onUnauthorized: (() => void) | null = null
  private generation = 0

  invalidateSession(): void {
    this.generation++
    this.csrf = null
    clearPageCache()
  }

  async request<T>(path: string, validate: (value: unknown, status: number) => value is T, options: RequestOptions = {}): Promise<T> {
    return (await this.transport(path, validate, options)).data
  }

  async fileRequest<T>(path: string, validate: (value: unknown, status: number) => value is T, options: RequestOptions = {}): Promise<FileResponse<T>> {
    const method = options.method ?? 'GET'
    if (!(method === 'GET' && (path === 'scripts/tree' || path === 'scripts/file' || path === 'scripts/change-preview' || path === 'tasks/file-references/preview' || /^tasks\/(?:task_)?[0-9a-f]{32}\/config-file$/.test(path))
      || method === 'PUT' && (path === 'scripts/file' || /^tasks\/(?:task_)?[0-9a-f]{32}\/config-file$/.test(path))
      || method === 'POST' && (path === 'scripts/file' || path === 'scripts/directory' || path === 'scripts/change' || /^operations\/op_[0-9a-f]{32}\/reconcile$/.test(path)))) throw new ApiError('invalid_request')
    return this.transport(path, validate, options, true)
  }

  private async transport<T>(path: string, validate: (value: unknown, status: number) => value is T, options: RequestOptions, file = false): Promise<FileResponse<T>> {
    const url = apiPath(path, options.query, file)
    const method = options.method ?? 'GET'
    const write = method !== 'GET'
    const business = write && !path.startsWith('auth/') && !authSettingsWrites.has(path) && path !== 'operations/preview' && path !== 'backups/preview'
    const restore = options.backupRestore
    const rawRestore = path === 'backups/restore' && method === 'POST' && !file && restore !== undefined
    if (restore !== undefined && (!rawRestore || options.query !== undefined || !/^[0-9a-f]{64}$/.test(restore.sha256)
      || restore.confirm !== 'new-isolated-root' || restore.contents !== undefined && (!Array.isArray(restore.contents) || restore.contents.length > 8 || restore.contents.some(value => !/^[a-z]{1,32}$/.test(value))) || !(options.body instanceof Blob) || options.body.size < 22 || options.body.size > 64 * 1024 * 1024)) throw new ApiError('invalid_request')
    if (business && !options.reference) throw new ApiError('invalid_request')
    if (!['GET', 'POST', 'PUT', 'PATCH', 'DELETE'].includes(method) || !write && options.body !== undefined || options.reference && !isRef(options.reference)) throw new ApiError('invalid_request')
    if (options.signal?.aborted) throw new ApiError('cancelled', undefined, options.reference)
    const timeout = options.timeout ?? 8000
    const onlineBackup = method === 'POST' && (path === 'backups' || storedBackupPath.test(path) && path.endsWith('/restore'))
    if (!Number.isInteger(timeout) || timeout < 1 || timeout > (onlineBackup ? 600000 : 120000)) throw new ApiError('invalid_request')
    const headers = new Headers({ Accept: 'application/json' })
    let body: BodyInit | undefined
    if (options.body !== undefined) {
      if (options.body instanceof Blob) {
        if (!rawRestore) throw new ApiError('invalid_request')
        body = options.body
        headers.set('Content-Type', 'application/zip')
        headers.set('X-Backup-SHA256', restore!.sha256)
        headers.set('X-Confirm-Restore', restore!.confirm)
        if (restore!.contents?.length) headers.set('X-Backup-Contents', restore!.contents.join(','))
      } else if (typeof FormData !== 'undefined' && options.body instanceof FormData) {
        body = options.body
      } else {
        try { body = JSON.stringify(options.body) } catch { throw new ApiError('invalid_request') }
        if (body === undefined || new TextEncoder().encode(body).byteLength > (file && (method === 'PUT' || method === 'POST' && path === 'scripts/file') ? maxFileJSONBytes : maxRequestBytes)) throw new ApiError('invalid_request')
        headers.set('Content-Type', 'application/json')
      }
    }
    if (write && (options.csrf ?? this.csrf)) headers.set('X-CSRF-Token', options.csrf ?? this.csrf!)
    if (options.reference) {
      headers.set('X-Request-ID', options.reference.request_id)
      headers.set('Idempotency-Key', options.reference.idempotency_key)
    }
    const controller = new AbortController()
    const generation = this.generation
    const signal = options.signal ? AbortSignal.any([controller.signal, options.signal]) : controller.signal
    const timer = setTimeout(() => controller.abort(), timeout)
    let status: number | undefined
    try {
      const response = await abortable(fetch(url, { method, body, headers, signal, credentials: 'same-origin', cache: 'no-store', redirect: 'error' }), signal)
      status = response.status
      if (response.redirected || response.type === 'opaqueredirect') throw new Error('invalid redirect')
      if (status === 401) {
        if (generation === this.generation) this.onUnauthorized?.()
        throw new ApiError('unauthenticated', status, options.reference)
      }
      const largeFileRead = file && method === 'GET' && path !== 'scripts/tree' && status === 200
      const payload = await readJSON(response, signal, largeFileRead ? maxFileJSONBytes : maxResponseBytes)
      if (!isObject(payload)) throw new Error('invalid envelope')
      if (!response.ok) {
        if (payload.ok !== false || !isObject(payload.error) || typeof payload.error.code !== 'string' || typeof payload.error.message !== 'string') throw new Error('invalid error envelope')
        const kind: ApiErrorKind = status === 409 ? 'conflict' : status === 429 || status === 503 ? 'busy' : status === 403 ? 'forbidden' : status === 404 ? 'not_found' : status === 400 ? 'invalid_request' : business ? 'unknown' : 'read_error'
        const code = /^[a-z][a-z0-9_]{0,63}$/.test(payload.error.code) ? payload.error.code : undefined
        throw new ApiError(kind, status, options.reference, retryAfter(response), code)
      }
      const pending = file && write && status === 202
      const pendingCode = path === 'scripts/file' && method === 'POST' ? 'file_create_unknown'
        : path === 'scripts/directory' && method === 'POST' ? 'directory_create_unknown'
          : path === 'scripts/change' && method === 'POST' ? 'script_change_unknown' : 'file_update_unknown'
      if (pending ? payload.ok !== false || !isObject(payload.error) || payload.error.code !== pendingCode || typeof payload.error.message !== 'string'
        : payload.ok !== true) throw new Error('invalid success envelope')
      if (!Object.hasOwn(payload, 'data') || !validate(payload.data, status)) throw new Error('invalid success data')
      if (file && write && (status !== 200 && !pending || payload.request_id !== options.reference?.request_id
        || !pending && typeof payload.cleanup_pending !== 'boolean')) throw new Error('invalid file receipt')
      if (business && payload.request_id !== undefined && payload.request_id !== options.reference!.request_id) throw new Error('invalid receipt identity')
      return { data: payload.data, pending, cleanupPending: file && write && !pending ? payload.cleanup_pending as boolean : null }
    } catch (error) {
      if (error instanceof ApiError) throw error
      if (business) throw new ApiError('unknown', status, options.reference)
      if (options.signal?.aborted) throw new ApiError('cancelled', status)
      throw new ApiError('read_error', status)
    } finally {
      clearTimeout(timer)
    }
  }
}

export const api = new ApiClient()

import { clearAll as clearPageCache } from './page-cache'
