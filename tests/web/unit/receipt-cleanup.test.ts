import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { api } from '../../../web/src/api'
import { isCleanupResult, isCleanupSettings } from '../../../web/src/cleanup'
import HistoryCleanupCard from '../../../web/src/components/HistoryCleanupCard.vue'
import { useSessionStore } from '../../../web/src/session'
import { setLocale } from '../../../web/src/i18n'

const capacity = { operations: 4095, max_operations: 4096, requests: 4096, max_requests: 4096, archived: 4 }
const settings = { history_days: 0, receipt_days: 0, capacity, revision: 1, last_result: null, updated_at: '' }
const result = { at: '2026-12-31T00:00:00Z', runs_deleted: 0, jobs_deleted: 0, logs_deleted: 0, receipts_archived: 6, duration_ms: 10 }
let unmount: (() => void) | undefined

afterEach(() => {
  unmount?.()
  setLocale('zh-CN')
  vi.unstubAllGlobals()
  api.invalidateSession()
})

async function mount(failSave = false) {
  const methods: string[] = []
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (_url: string, init: RequestInit) => {
    methods.push(init.method ?? 'GET')
    const request_id = new Headers(init.headers).get('X-Request-ID')
    const updated = { ...settings, revision: 2, receipt_days: 30 }
    if (init.method === 'PUT') {
      writes.push(JSON.parse(init.body as string))
      if (failSave) return Response.json({ ok: false, error: { code: 'stale_revision', message: '清理设置已被其他请求修改，请刷新后重试' } }, { status: 409 })
      return Response.json({ ok: true, request_id, data: updated })
    }
    if (init.method === 'POST') return Response.json({ ok: true, request_id, data: result })
    const refreshed = { ...updated, last_result: result, capacity: { ...capacity, operations: 4089, requests: 4090, archived: 10 } }
    return Response.json({ ok: true, data: methods.includes('POST') ? refreshed : settings })
  })
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(HistoryCleanupCard).use(pinia)
  app.mount(root)
  unmount = () => { app.unmount(); root.remove(); session.clear() }
  await vi.waitFor(() => expect(root.textContent).toContain('4096 / 4096'))
  const input = root.querySelector<HTMLInputElement>('#receipt-days')!
  const run = [...root.querySelectorAll('button')].find(button => button.textContent?.includes('立即清理一次'))!
  async function fill(value: string) {
    input.value = value
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await nextTick()
  }
  return { root, run, fill, methods, writes }
}

it('reclaims receipt capacity independently and refreshes the persisted summary', async () => {
  const { root, run, fill, methods, writes } = await mount()
  expect(root.textContent).toContain('请求映射已满')
  expect(root.textContent).toContain('4095 / 4096')
  expect(root.textContent).toContain('不释放磁盘空间')
  expect(run.disabled).toBe(true)
  await fill('3651')
  expect(run.disabled).toBe(true)
  await fill('30')
  expect(run.disabled).toBe(false)
  run.click()
  await vi.waitFor(() => expect(root.textContent).toContain('4090 / 4096'))
  expect(root.textContent).toContain('归档 6 条回执')
  expect(root.textContent).not.toContain('请求映射已满')
  expect(methods).toEqual(['GET', 'PUT', 'POST', 'GET'])
  expect(writes).toEqual([{ history_days: 0, receipt_days: 30, revision: 1 }])
})

it('never runs a previous policy after a failed save', async () => {
  const { root, run, fill, methods } = await mount(true)
  await fill('30')
  run.click()
  await vi.waitFor(() => expect(root.querySelector('[role=alert]')).toBeTruthy())
  expect(methods).toEqual(['GET', 'PUT'])
  expect(run.disabled).toBe(false)
  setLocale('en-US')
  await nextTick()
  expect(root.textContent).toContain('Cleanup settings changed elsewhere')
  expect(root.textContent).not.toMatch(/[\u4e00-\u9fff]/)
})

it('retranslates counts, controls and the last outcome without repeating writes', async () => {
  const { root, run, fill, methods } = await mount()
  setLocale('en-US')
  await nextTick()
  expect(root.textContent).toContain('Request mapping limit reached')
  expect(run.textContent).toContain('Run cleanup now')
  await fill('30')
  run.click()
  await vi.waitFor(() => expect(root.textContent).toContain('Last cleanup'))
  expect(root.textContent).toContain('Archived 6 receipts')
  expect(root.textContent).not.toMatch(/[\u4e00-\u9fff]/)
  setLocale('zh-CN')
  await nextTick()
  expect(root.textContent).toContain('归档 6 条回执')
  expect(methods).toEqual(['GET', 'PUT', 'POST', 'GET'])
})

it('accepts additive fields and validates optional retention data', () => {
  expect(isCleanupSettings({ ...settings, next: true })).toBe(true)
  expect(isCleanupSettings({ ...settings, receipt_days: -1 })).toBe(false)
  expect(isCleanupSettings({ ...settings, capacity: { ...capacity, max_requests: 0 } })).toBe(false)
  expect(isCleanupResult({ ...result, receipts_archived: 1.5 })).toBe(false)
})
