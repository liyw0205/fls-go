import { api } from './api'

export interface ProxyBindings { [scope: string]: string }

const scopes = ['panel_update', 'online_scripts', 'notify', 'bots']

export async function getServiceProxies(): Promise<ProxyBindings> {
  const r = await fetch('/api/v1/service-proxies', { headers: { Accept: 'application/json' } })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error('读取代理绑定失败')
  return (j.data?.bindings as ProxyBindings) || {}
}

export async function saveServiceProxies(bindings: ProxyBindings): Promise<ProxyBindings> {
  const clean: ProxyBindings = {}
  for (const k of scopes) if (bindings[k]) clean[k] = bindings[k]
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: window.location.origin }
  if (api.csrf) headers['X-CSRF-Token'] = api.csrf
  const r = await fetch('/api/v1/service-proxies', { method: 'PUT', headers, body: JSON.stringify({ bindings: clean }) })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(j?.error?.message || '保存代理绑定失败')
  return (j.data?.bindings as ProxyBindings) || {}
}

export interface OnlineSourceInfo { url: string; presets: { id: string; name: string; url: string }[] }

export async function getOnlineScriptSource(): Promise<OnlineSourceInfo> {
  const r = await fetch('/api/v1/online-scripts/source', { headers: { Accept: 'application/json' } })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error('读取在线脚本源失败')
  return j.data
}

export async function setOnlineScriptSource(url: string): Promise<{ url: string }> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: window.location.origin }
  if (api.csrf) headers['X-CSRF-Token'] = api.csrf
  const r = await fetch('/api/v1/online-scripts/source', { method: 'PUT', headers, body: JSON.stringify({ url }) })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(j?.error?.message || '切换在线脚本源失败')
  return j.data
}
