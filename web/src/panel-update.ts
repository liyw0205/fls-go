import { msg } from './i18n'
import { api } from './api'

export interface UpdateSource { id: string; name: string; base: string }
export interface UpdateInfo { current: string; latest: string; available: boolean; current_tag: string; installable: boolean; reason?: string }
export interface UpdateRelease { tag_name: string; body: string; prerelease: boolean; published_at: string; html_url: string }
export interface UpdateState {
  id: string
  phase: 'idle' | 'downloading' | 'verifying' | 'restarting' | 'succeeded' | 'failed' | 'rolled_back'
  version: string
  bytes: number
  total: number
  error?: string
}
export interface SourceTestResult { source: string; ok: boolean; latency_ms: number; error?: string }

export const updatePhaseLabels: Record<string, string> = {
  idle: '空闲', downloading: '正在下载更新包', verifying: '正在校验程序文件',
  restarting: '正在替换并重启面板', succeeded: '更新完成', failed: '更新失败', rolled_back: '已回滚到原版本',
}

// The updater returns text rather than codes. Keep OS errors and version output intact.
export function updateErrorMessage(source: string): string {
  const failure = /^(下载更新包失败|解压更新包失败|准备更新助手失败|无法启动更新助手|备份当前程序失败|写入新二进制失败|替换二进制失败)：(.+)$/s.exec(source)
  if (failure) return msg('{reason}：{detail}', { reason: msg(failure[1]), detail: updateErrorDetail(failure[2]) })
  return updateErrorDetail(source)
}

function updateErrorDetail(source: string): string {
  const mismatch = /^新版本程序自检失败（版本不匹配：(.+)）$/s.exec(source)
  if (mismatch) return msg('新版本程序自检失败（版本不匹配：{version}）', { version: mismatch[1] })
  const hash = /^SHA256 校验失败（(.+)）$/.exec(source)
  if (hash) return msg('SHA256 校验失败（{hash}）', { hash: hash[1] })
  return msg(source)
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null
export const isInfo = (v: unknown): v is UpdateInfo => isObj(v) && typeof v.current === 'string' && typeof v.latest === 'string' && typeof v.available === 'boolean'
export const isReleaseList = (v: unknown): v is UpdateRelease[] => Array.isArray(v) && v.every(x => isObj(x) && typeof x.tag_name === 'string' && typeof x.body === 'string')
export const isSources = (v: unknown): v is UpdateSource[] => Array.isArray(v) && v.every(x => isObj(x) && typeof x.id === 'string')
export const isState = (v: unknown): v is UpdateState => isObj(v) && typeof v.phase === 'string' && typeof v.bytes === 'number' && typeof v.total === 'number'

export const getUpdateInfo = () => api.request('panel-update', isInfo, { timeout: 30000 })
export const getUpdateReleases = () => api.request('panel-update/releases', isReleaseList, { timeout: 30000 })
export interface SourceListPayload { sources: UpdateSource[]; custom: string[] }
export const getUpdateSources = async (): Promise<SourceListPayload> => {
  const r = await fetch('/api/v1/panel-update/sources', { headers: { Accept: 'application/json' } })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg('获取下载源失败'))
  return { sources: j.data as UpdateSource[], custom: (j.custom as string[]) || [] }
}
export const getUpdateState = (signal?: AbortSignal) => api.request('panel-update/state', isState, { signal, timeout: 5000 })

export async function testUpdateSource(source: string, customUrl = ''): Promise<SourceTestResult> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: window.location.origin }
  if (api.csrf) headers['X-CSRF-Token'] = api.csrf
  const r = await fetch('/api/v1/panel-update/sources/test', { method: 'POST', headers, body: JSON.stringify({ source, custom_url: customUrl }) })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg(j?.error?.message || '测速失败'))
  return j.data
}

export async function startUpdate(version: string, source: string, customUrl = ''): Promise<UpdateState> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: window.location.origin }
  if (api.csrf) headers['X-CSRF-Token'] = api.csrf
  const r = await fetch('/api/v1/panel-update/start', { method: 'POST', headers, body: JSON.stringify({ version, source, custom_url: customUrl, confirm_restart: true }) })
  const j = await r.json()
  if (!r.ok || !j.ok) throw new Error(msg(j?.error?.message || '无法开始更新'))
  return j.data
}
