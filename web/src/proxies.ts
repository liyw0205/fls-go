import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export type ProxyType = 'http' | 'https' | 'socks4' | 'socks5' | 'socks5h' | 'github'
export interface ProxyConfig {
  id: string
  name: string
  type: ProxyType
  host: string
  port: number | null
  username: string
  password_set: boolean
  url: string
  enabled: boolean
  revision: number
  task_count: number
  created_at: string
  updated_at: string
}
export interface ProxyInput {
  name: string
  type: ProxyType
  host: string
  port: number | null
  username: string
  url: string
  enabled: boolean
  password_mode: 'keep' | 'replace' | 'clear'
  password?: string
}
export interface ProxyPage { items: ProxyConfig[]; page: number; page_size: number; total: number }
export const proxyTypes: ProxyType[] = ['http', 'https', 'socks4', 'socks5', 'socks5h', 'github']
export const proxyID = (value: unknown): value is string => typeof value === 'string' && /^[A-Za-z0-9_-]{1,200}$/.test(value)
const positive = (value: unknown) => Number.isSafeInteger(value) && Number(value) > 0
const date = (value: unknown) => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T/.test(value) && Number.isFinite(Date.parse(value))
export function isProxy(value: unknown): value is ProxyConfig {
  return isObject(value) && Object.keys(value).length === 13 && proxyID(value.id)
    && typeof value.name === 'string' && typeof value.type === 'string' && proxyTypes.includes(value.type as ProxyType)
    && typeof value.host === 'string' && typeof value.username === 'string' && typeof value.url === 'string'
    && typeof value.password_set === 'boolean' && typeof value.enabled === 'boolean' && positive(value.revision)
    && Number.isSafeInteger(value.task_count) && Number(value.task_count) >= 0 && date(value.created_at) && date(value.updated_at)
    && (value.type === 'github' ? value.port === null : positive(value.port) && Number(value.port) <= 65535)
}
const isPage = (value: unknown, status: number): value is ProxyPage => status === 200 && isObject(value)
  && Object.keys(value).length === 4 && Array.isArray(value.items) && value.items.length <= 100 && value.items.every(isProxy)
  && new Set(value.items.map(item => item.id)).size === value.items.length && positive(value.page) && positive(value.page_size)
  && Number(value.page_size) <= 100 && Number.isSafeInteger(value.total) && Number(value.total) >= value.items.length

export async function listProxies(page = 1, q = '', signal?: AbortSignal): Promise<ProxyPage> {
  if (!positive(page) || page > 1000000 || new TextEncoder().encode(q).byteLength > 200 || /[\u0000-\u001f\u007f-\u009f]/.test(q)) throw new ApiError('invalid_request')
  const result = await api.request('proxies', isPage, { query: { page, page_size: 20, ...(q ? { q } : {}) }, signal })
  if (result.page !== page || result.page_size !== 20) throw new ApiError('read_error')
  return result
}
export async function getProxy(id: string, signal?: AbortSignal): Promise<ProxyConfig> {
  if (!proxyID(id)) throw new ApiError('invalid_request')
  const result = await api.request(`proxies/${id}`, (value, status): value is ProxyConfig => status === 200 && isProxy(value), { signal })
  if (result.id !== id) throw new ApiError('read_error')
  return result
}
export async function writeProxy(action: 'create' | 'update' | 'delete', proxy: ProxyConfig | null, input: ProxyInput, reference: RequestRef): Promise<Operation> {
  if (action !== 'create' && (!proxy || !proxyID(proxy.id) || !positive(proxy.revision))) throw new ApiError('invalid_request')
  const id = proxy?.id
  return api.request(action === 'create' ? 'proxies' : `proxies/${id}`, (value, status): value is Operation => {
    if (status !== (action === 'create' ? 201 : 200) || !isOperation(value) || value.kind !== `proxies.${action}`
      || value.state !== 'succeeded' || value.resource_type !== 'proxy' || value.request_id !== reference.request_id
      || !proxyID(value.resource_id) || action !== 'create' && value.resource_id !== id || !isObject(value.result)) return false
    return action === 'delete' ? value.result.deleted === true && value.result.id === id && Object.keys(value.result).length === 2
      : Object.keys(value.result).length === 1 && isProxy(value.result.proxy) && value.result.proxy.id === value.resource_id
  }, { method: action === 'create' ? 'POST' : action === 'update' ? 'PUT' : 'DELETE', reference,
    body: action === 'delete' ? { revision: proxy!.revision } : { ...input, ...(action === 'update' ? { revision: proxy!.revision } : {}) } })
}
