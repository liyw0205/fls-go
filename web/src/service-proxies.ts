import { api, type RequestRef } from './api'
import { msg } from './i18n'
import { isObject } from './models'
import { isRefreshSubmission, type OnlineRefreshSubmission } from './online-scripts'

export interface ProxyBindings { [scope: string]: string }

const scopes = ['panel_update', 'online_scripts', 'bots', 'auth_telegram', 'backup']

export async function getServiceProxies(): Promise<ProxyBindings> {
  const r = await fetch('/api/v1/service-proxies', { headers: { Accept: 'application/json' } })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg('读取代理绑定失败'))
  return (j.data?.bindings as ProxyBindings) || {}
}

export async function saveServiceProxies(bindings: ProxyBindings): Promise<ProxyBindings> {
  const clean: ProxyBindings = {}
  for (const k of scopes) if (bindings[k]) clean[k] = bindings[k]
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: window.location.origin }
  if (api.csrf) headers['X-CSRF-Token'] = api.csrf
  const r = await fetch('/api/v1/service-proxies', { method: 'PUT', headers, body: JSON.stringify({ bindings: clean }) })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg(j?.error?.message || '保存代理绑定失败'))
  return (j.data?.bindings as ProxyBindings) || {}
}

export interface OnlineSourceInfo { url: string; presets: { id: string; name: string; url: string }[] }

export async function getOnlineScriptSource(): Promise<OnlineSourceInfo> {
  const r = await fetch('/api/v1/online-scripts/source', { headers: { Accept: 'application/json' } })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg('读取在线脚本源失败'))
  return j.data
}

export async function setOnlineScriptSource(url: string, reference: RequestRef, signal?: AbortSignal) {
  return api.request('online-scripts/source', (value, status): value is { url: string; submission: OnlineRefreshSubmission } =>
    isObject(value) && typeof value.url === 'string' && isRefreshSubmission(value.submission, status, reference),
  { method: 'PUT', body: { url }, reference, signal })
}

export interface CustomScriptSource { name: string; url: string }

export async function listOnlineSources(): Promise<{ url: string; presets: { id: string; name: string; url: string }[]; custom: CustomScriptSource[] }> {
  const r = await fetch('/api/v1/online-scripts/source', { headers: { Accept: 'application/json' } })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg('读取脚本源失败'))
  return j.data
}

async function req(url: string, method: string, body: unknown): Promise<CustomScriptSource[]> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: window.location.origin }
  if (api.csrf) headers['X-CSRF-Token'] = api.csrf
  const r = await fetch(url, { method, headers, body: JSON.stringify(body) })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg(j?.error?.message || '操作失败'))
  return j.data as CustomScriptSource[]
}
export const addCustomScriptSource = (name: string, url: string) => req('/api/v1/online-scripts/sources', 'POST', { name, url })
export const removeCustomScriptSource = (url: string) => req('/api/v1/online-scripts/sources', 'DELETE', { url })
