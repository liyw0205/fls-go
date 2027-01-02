import { reactive } from 'vue'
import { msg } from './i18n'
import { newRequestRef } from './api'
import { checkResult, getCheck, submitSavedCheck, type ProxyCheck } from './proxy-checks'
import type { ProxyConfig } from './proxies'
import { saveReference, updateReference } from './references'
import type { useSessionStore } from './session'

export interface LatencyState { status: 'idle' | 'running' | 'done'; latency_ms?: number; ok?: boolean; readonly text?: string; label?: string }

const states = reactive<Record<string, LatencyState>>({})
const codeLabels: Record<string, string> = { timeout: '超时', connect_failed: '连接失败', tls_or_proxy_failed: '加密失败', proxy_disabled: '已停用', proxy_missing: '已删除', client_unavailable: '缺 curl' }

export function proxyLatencyState(id: string): LatencyState {
  if (!states[id]) {
    const state: LatencyState = {
      status: 'idle',
      get text(): string { return this.label ? msg(this.label) : '' },
    }
    states[id] = state
  }
  return states[id]
}

export async function testProxyLatency(proxy: ProxyConfig, session: ReturnType<typeof useSessionStore>): Promise<void> {
  const current = proxyLatencyState(proxy.id)
  if (current.status === 'running') return
  const instance = session.instanceId, subject = session.session?.subject
  if (!instance || !subject) return
  const reference = { ...newRequestRef(), target: 'jobs.proxy_check', status: 'unknown' as const }
  try { saveReference(instance, subject, reference) } catch { /* latency test can run without local ref */ }
  current.status = 'running'
  current.label = '测速中'
  try {
    const submission = await submitSavedCheck(proxy, 'test', [], reference)
    try { updateReference(instance, subject, reference.request_id, { status: submission.operation.state, operation_id: submission.operation.id }) } catch { /* non-fatal */ }
    const jobID = submission.job.id
    for (let attempt = 0; attempt < 25; attempt++) {
      await new Promise(resolve => setTimeout(resolve, 800))
      const fresh: ProxyCheck = await getCheck(jobID)
      if (fresh.job.status === 'queued' || fresh.job.status === 'running') continue
      try { updateReference(instance, subject, reference.request_id, { status: fresh.job.status }) } catch { /* non-fatal */ }
      const result = checkResult(fresh.job.result, fresh)
      const first = result?.items[0]
      current.status = 'done'
      if (first && (first.complete || first.reachable) && first.http_status >= 200 && first.http_status < 400) {
        current.latency_ms = first.duration_ms
        current.ok = true
        current.label = `${first.duration_ms} ms`
      } else {
        current.latency_ms = undefined
        current.ok = false
        current.label = codeLabels[first?.code || fresh.job.code || ''] || '不可用'
      }
      return
    }
    current.status = 'done'
    current.ok = false
    current.label = '超时'
  } catch {
    current.status = 'done'
    current.ok = false
    current.label = '失败'
  }
}
