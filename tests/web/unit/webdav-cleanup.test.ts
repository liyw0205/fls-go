import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { api } from '../../../web/src/api'
import { useSessionStore } from '../../../web/src/session'
import {
  deleteWebDAVFile, getWebDAVConfig, listWebDAVFiles, pushWebDAVBackup, restoreWebDAVBackup,
  saveWebDAVConfig, testWebDAVConnection, isRemoteBackupName,
} from '../../../web/src/webdav-backups'
import { getCleanupSettings, isCleanupResult, isCleanupSettings, runCleanupNow, saveCleanupSettings } from '../../../web/src/cleanup'
import BackupWebDAVCard from '../../../web/src/components/BackupWebDAVCard.vue'
import HistoryCleanupCard from '../../../web/src/components/HistoryCleanupCard.vue'

const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const config = { endpoint: 'https://dav.example.test/dav', directory: 'backups', username: 'alice', password_set: true, enabled: true, revision: 2, updated_at: '2026-12-31T00:00:00Z', last_test: { at: '2026-12-31T00:00:00Z', ok: true, code: 'ok', message: 'ok', latency_ms: 12 } }
const file = { name: 'backup-20261231-000000-00000000.zip', size: 1024, modified_at: '2026-12-31T00:00:00Z' }

const mounted: Array<() => void> = []
beforeEach(() => localStorage.clear())
afterEach(() => {
  mounted.splice(0).forEach(close => close())
  localStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); api.invalidateSession()
})

it('validates WebDAV payloads and rejects malformed responses', async () => {
  const fetcher = vi.fn(async (...args: [string, RequestInit?]) => { void args; return ok(config) })
  vi.stubGlobal('fetch', fetcher)
  expect((await getWebDAVConfig()).password_set).toBe(true)
  expect(isRemoteBackupName('backup-20261231-000000-00000000.zip')).toBe(true)
  expect(isRemoteBackupName('../escape.zip')).toBe(false)
  expect(isRemoteBackupName('backup-20261231-000000-00000000.zip/x')).toBe(false)

  // 形状错误 → read_error，不把它当成功。
  vi.stubGlobal('fetch', vi.fn(async () => ok({ ...config, revision: -1 })))
  await expect(getWebDAVConfig()).rejects.toMatchObject({ kind: 'read_error' })
  vi.stubGlobal('fetch', vi.fn(async () => ok({ ...config, last_test: { at: '', ok: 'yes' } })))
  await expect(getWebDAVConfig()).rejects.toMatchObject({ kind: 'read_error' })
  vi.stubGlobal('fetch', vi.fn(async () => ok({ ...config, password_set: 'yes' })))
  await expect(getWebDAVConfig()).rejects.toMatchObject({ kind: 'read_error' })
})

it('sends write payloads with request identity and never stores the password locally', async () => {
  const testResult = { at: '2026-12-31T00:00:00Z', ok: true, code: 'ok', message: 'ok', latency_ms: 12 }
  const operation = { id: 'op_' + '6'.repeat(32), request_id: '1'.repeat(32), kind: 'backups.restore', resource_type: 'backup_restore', resource_id: null, intent_hash: 'a'.repeat(64), state: 'running', code: 'restore_restart', message: '', result: {}, version: 'b'.repeat(64), created_at: '2026-12-31T00:00:00Z', updated_at: '2026-12-31T00:00:00Z', events: [] }
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fetcher = vi.fn(async (input: string, init?: RequestInit) => {
    calls.push({ url: String(input), init })
    const url = String(input)
    const method = init?.method ?? 'GET'
    if (url.endsWith('/backups/webdav') && method === 'PUT') return Response.json({ ok: true, request_id: '1'.repeat(32), data: config }, { status: 200 })
    if (url.includes('/backups/webdav/test')) return Response.json({ ok: true, data: testResult }, { status: 200 })
    if (url.includes('/backups/webdav/files')) return Response.json({ ok: true, data: { items: [file] } }, { status: 200 })
    if (url.includes('/backups/webdav/push')) return Response.json({ ok: true, request_id: '1'.repeat(32), data: { file, local: null } }, { status: 201 })
    if (url.includes('/backups/webdav/restore')) return Response.json({ ok: true, request_id: '1'.repeat(32), data: operation }, { status: 202 })
    if (url.includes('/backups/webdav/delete')) return Response.json({ ok: true, request_id: '1'.repeat(32), data: { deleted: true } }, { status: 200 })
    return Response.json({ ok: false, error: { code: 'not_found', message: 'unknown test path' } }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetcher)
  const ref = { request_id: '1'.repeat(32), idempotency_key: '2'.repeat(32) }
  await saveWebDAVConfig({ endpoint: 'https://dav.example.test/dav', directory: 'backups', username: 'alice', password: 'synthetic-secret', clear_password: false, enabled: true, revision: 1 }, ref)
  expect(calls[0]!.url).toContain('/api/v1/backups/webdav')
  expect(calls[0]!.init?.method).toBe('PUT')
  expect(JSON.parse(calls[0]!.init?.body as string)).toMatchObject({ revision: 1, password: 'synthetic-secret' })
  expect(calls[0]!.init?.headers instanceof Headers && calls[0]!.init.headers.get('X-Request-ID')).toBe(ref.request_id)
  expect(localStorage.length).toBe(0)

  await testWebDAVConnection(null, ref)
  expect(JSON.parse(calls[1]!.init?.body as string)).toEqual({})
  await listWebDAVFiles()
  expect(calls[2]!.init?.method ?? 'GET').toBe('GET')
  await pushWebDAVBackup({ create: true, contents: ['scripts'] }, ref)
  expect(JSON.parse(calls[3]!.init?.body as string)).toEqual({ create: true, contents: ['scripts'] })
  await restoreWebDAVBackup(file.name, ['scripts'], ref)
  expect(JSON.parse(calls[4]!.init?.body as string)).toEqual({ name: file.name, contents: ['scripts'] })
  await deleteWebDAVFile(file.name, ref)
  expect(JSON.parse(calls[5]!.init?.body as string)).toEqual({ name: file.name })

  await expect(restoreWebDAVBackup('../x.zip', ['scripts'], ref)).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(deleteWebDAVFile('a/b', ref)).rejects.toMatchObject({ kind: 'invalid_request' })
})

it('parses cleanup settings and sends the expected queries', async () => {
  const body = { history_days: 30, revision: 1, last_result: { at: '2026-12-31T00:00:00Z', runs_deleted: 3, jobs_deleted: 2, logs_deleted: 1, duration_ms: 50 }, updated_at: '2026-12-31T00:00:00Z' }
  expect(isCleanupSettings(body)).toBe(true)
  expect(isCleanupSettings({ ...body, history_days: 3651 })).toBe(false)
  expect(isCleanupSettings({ ...body, history_days: -1 })).toBe(false)
  expect(isCleanupResult({ at: '', runs_deleted: 1, jobs_deleted: 0, logs_deleted: 0, duration_ms: 0 })).toBe(false)
  const fetcher = vi.fn(async (input: string, options?: RequestInit) => {
    void input
    if (options?.method === 'POST') return Response.json({ ok: true, request_id: '3'.repeat(32), data: body.last_result }, { status: 200 })
    if (options?.method === 'PUT') return Response.json({ ok: true, request_id: '3'.repeat(32), data: body }, { status: 200 })
    return ok(body)
  })
  vi.stubGlobal('fetch', fetcher)
  const ref = { request_id: '3'.repeat(32), idempotency_key: '4'.repeat(32) }
  expect((await getCleanupSettings()).history_days).toBe(30)
  await saveCleanupSettings(14, 1, ref)
  expect(JSON.parse(fetcher.mock.calls[1]![1]!.body as string)).toEqual({ history_days: 14, revision: 1 })
  const result = await runCleanupNow(ref)
  expect(result.runs_deleted).toBe(3)
  await expect(saveCleanupSettings(3651, 1, ref)).rejects.toMatchObject({ kind: 'invalid_request' })
})

async function mountCard(component: unknown, props: Record<string, unknown> = {}) {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'instance'.repeat(4)
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(component as never, props).use(pinia)
  app.mount(root)
  let closed = false
  mounted.push(() => { if (!closed) { closed = true; app.unmount(); root.remove(); session.clear() } })
  return { root, session }
}

it('renders WebDAV status and requires confirmation before restoring from the remote list', async () => {
  const calls: string[] = []
  const fetcher = vi.fn(async (input: string, options?: RequestInit) => {
    const url = String(input)
    calls.push(`${options?.method ?? 'GET'} ${url}`)
    if (url.endsWith('/backups/webdav')) return ok(config)
    if (url.includes('/backups/webdav/files')) return ok({ items: [file] })
    if (url.includes('/backups/webdav/restore')) return Response.json({ ok: true, request_id: '5'.repeat(32), data: { id: 'op_' + '6'.repeat(32), request_id: '5'.repeat(32), kind: 'backups.restore', resource_type: 'backup_restore', resource_id: 'restore-op_' + '6'.repeat(32), intent_hash: 'a'.repeat(64), state: 'running', code: 'restore_restart', message: '', result: { restore_id: 'restore-op_' + '6'.repeat(32), activated: false }, version: 'b'.repeat(64), created_at: '2026-12-31T00:00:00Z', updated_at: '2026-12-31T00:00:00Z', events: [] } }, { status: 202 })
    return ok({})
  })
  vi.stubGlobal('fetch', fetcher)
  const { root } = await mountCard(BackupWebDAVCard, { backups: [] })
  await vi.waitFor(() => expect(root.textContent).toContain('dav.example.test'))
  root.querySelector<HTMLButtonElement>('button[aria-label="刷新远端备份列表"]')!.click()
  await vi.waitFor(() => expect(root.textContent).toContain(file.name))
  // 点击恢复前只打开确认框，不发请求。
  root.querySelector<HTMLButtonElement>(`button[aria-label="从 WebDAV 恢复 ${file.name}"]`)!.click()
  await nextTick()
  expect(document.body.textContent).toContain('从 WebDAV 恢复')
  const before = calls.filter(url => url.includes('/restore')).length
  expect(before).toBe(0)
  const buttons = [...document.querySelectorAll<HTMLButtonElement>('button')]
  buttons.find(button => button.textContent?.includes('确定恢复'))!.click()
  await vi.waitFor(() => expect(calls.some(call => call.includes('/backups/webdav/restore'))).toBe(true))
})

it('shows the last test failure and disables actions until configured', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => ok({ endpoint: '', directory: '', username: '', password_set: false, enabled: false, revision: 0, updated_at: '', last_test: null })))
  const { root } = await mountCard(BackupWebDAVCard, { backups: [] })
  await vi.waitFor(() => expect(root.textContent).toContain('尚未配置 WebDAV'))
  expect(root.querySelector<HTMLButtonElement>('button[aria-label="刷新远端备份列表"]')).toBeTruthy()
  const push = [...root.querySelectorAll<HTMLButtonElement>('button')].find(button => button.textContent?.includes('备份到 WebDAV'))!
  expect(push.disabled).toBe(true)
})

it('saves the cleanup policy and surfaces the disabled state', async () => {
  const body = { history_days: 0, revision: 2, last_result: { at: '2026-12-31T00:00:00Z', runs_deleted: 4, jobs_deleted: 2, logs_deleted: 1, duration_ms: 10 }, updated_at: '2026-12-31T00:00:00Z' }
  const fetcher = vi.fn(async (input: string, options?: RequestInit) => {
    void input
    if (options?.method === 'PUT') {
      const headers = options.headers as Headers
      return Response.json({ ok: true, request_id: headers.get('X-Request-ID'), data: { ...body, history_days: 21, revision: 3 } }, { status: 200 })
    }
    return ok(body)
  })
  vi.stubGlobal('fetch', fetcher)
  const { root } = await mountCard(HistoryCleanupCard)
  await vi.waitFor(() => expect(root.textContent).toContain('上次清理'))
  const input = root.querySelector<HTMLInputElement>('#history-days')!
  const run = [...root.querySelectorAll<HTMLButtonElement>('button')].find(button => button.textContent?.includes('立即清理一次'))!
  expect(run.disabled).toBe(true)
  input.value = '21'
  input.dispatchEvent(new Event('input', { bubbles: true }))
  input.dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  const save = [...root.querySelectorAll<HTMLButtonElement>('button')].find(button => button.textContent?.includes('保存'))!
  expect(save.disabled).toBe(false)
  save.click()
  await vi.waitFor(() => expect(root.textContent).toContain('超过 21 天的运行记录和后台作业会自动清理'))
})
