import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { api } from '../../../web/src/api'
import * as backups from '../../../web/src/backups'
import { listReferences } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import BackupView from '../../../web/src/views/BackupView.vue'

const instance = 'backup-preview-instance'
const metadata: backups.BackupPreview = { format_version: 1, created_at: '2026-12-20T12:00:00Z', schema_version: 12, total_bytes: 4096, entry_count: 6, contents: ['database', 'data', 'secrets', 'scripts', 'log'] }
const ok = (data: unknown = metadata) => Response.json({ ok: true, data })
const mounted: Array<() => void> = []
// The page now also loads optional WebDAV configuration on mount.
const calls = (fetcher: ReturnType<typeof vi.fn>, exclude = '/api/v1/backups/webdav') => fetcher.mock.calls.filter(([url]) => !String(url).includes(exclude))

beforeEach(() => localStorage.clear())
afterEach(() => {
  mounted.splice(0).forEach(close => close())
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.invalidateSession()
})

function mount() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instance
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  const baseFetch = globalThis.fetch
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, options?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    if (url === '/api/v1/backups' && (options?.method ?? 'GET') === 'GET') return Response.json({ ok: true, data: { items: [], limit: 5 } })
    if (url === '/api/v1/backups/webdav' && (options?.method ?? 'GET') === 'GET') return Response.json({ ok: true, data: { endpoint: '', directory: '', username: '', password_set: false, enabled: false, revision: 0, updated_at: '', last_test: null } })
    if (baseFetch) return baseFetch(input as RequestInfo, options)
    throw new TypeError('fetch unavailable')
  }))
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(BackupView).use(pinia)
  app.mount(root)
  let closed = false
  const close = () => { if (!closed) { closed = true; app.unmount(); root.remove(); session.clear() } }
  mounted.push(close)
  return { root, session, close }
}

function fileInput(root: ParentNode) { return root.querySelector<HTMLInputElement>('#backup-file')! }
function submitButton(root: ParentNode) { return root.querySelector<HTMLButtonElement>('button[type="submit"]')! }
function submit(root: ParentNode) { root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })) }
async function choose(root: ParentNode, size = 128, name = 'business-backup.zip') {
  const file = new File(['backup archive contents'], name, { type: 'application/zip' })
  Object.defineProperty(file, 'size', { value: size })
  Object.defineProperty(fileInput(root), 'files', { value: [file], configurable: true })
  fileInput(root).dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  return file
}

it('mounts a read-only preview form and renders only validated archive metadata without storing references', async () => {
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    expect(input).toBe('/api/v1/backups/preview')
    expect(options.method).toBe('POST')
    expect(options.body).toBeInstanceOf(FormData)
    const headers = options.headers as Headers
    expect(headers.get('X-CSRF-Token')).toBe('a'.repeat(64))
    expect(headers.get('X-Request-ID')).toBeNull()
    expect(headers.get('Idempotency-Key')).toBeNull()
    return ok()
  })
  vi.stubGlobal('fetch', fetcher)
  const { root } = mount()
  expect(calls(fetcher)).toHaveLength(0)
  expect(submitButton(root).disabled).toBe(true)
  expect(fileInput(root).accept).toBe('.zip,application/zip')
  expect(root.textContent).toContain('64 MB')
  expect(root.textContent).toContain('无需停止服务')
  expect(root.querySelectorAll('.backup-page button, section button')).not.toHaveLength(0)
  await choose(root)
  expect(submitButton(root).disabled).toBe(false)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('[aria-label="备份检查结果"]')).toBeTruthy())
  const result = root.querySelector('[aria-label="备份检查结果"]')!
  expect([...result.querySelectorAll('dt')].map(item => item.textContent)).toEqual(['备份格式', '创建时间', '数据库格式', '备份内容', '条目数'])
  expect([...result.querySelectorAll('dd')].map(item => item.textContent)).toEqual(['1', new Date(metadata.created_at).toLocaleString(), '12', '数据库（含实例密钥）、其他数据文件、其他密钥文件、脚本文件、日志文件', '6'])
  expect(root.querySelector('[role="status"]')?.textContent).toContain('不会解压、恢复或替换当前服务')
  expect(calls(fetcher)).toHaveLength(1)
  expect(listReferences(instance, 'admin')).toEqual([])
  expect(localStorage.length).toBe(0)
})

it.each([21, 64 * 1024 * 1024 + 1])('rejects invalid archive size %i locally without fetching or creating a reference', async size => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const { root } = mount()
  await choose(root, size)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).toBeTruthy())
  expect(root.querySelector('[aria-label="备份检查结果"]')).toBeNull()
  expect(calls(fetcher)).toHaveLength(0)
  expect(listReferences(instance, 'admin')).toEqual([])
  expect(submitButton(root).disabled).toBe(false)
  await choose(root)
  expect(root.querySelector('[role="alert"]')).toBeNull()
})

it('clears the old preview before a new request and disables duplicate uploads while loading', async () => {
  let release: ((response: Response) => void) | undefined
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok())
    .mockImplementationOnce(() => new Promise<Response>(resolve => { release = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const { root } = mount()
  await choose(root)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('.preview-card')).toBeTruthy())
  submit(root)
  await nextTick()
  expect(root.querySelector('.preview-card')).toBeNull()
  expect(root.querySelector('[role="status"]')).toBeNull()
  expect(fileInput(root).disabled).toBe(true)
  expect(submitButton(root).disabled).toBe(true)
  expect(root.querySelector('section')?.getAttribute('aria-busy')).toBe('true')
  submit(root)
  expect(calls(fetcher)).toHaveLength(2)
  release!(ok({ ...metadata, entry_count: 7 }))
  await vi.waitFor(() => expect(root.querySelector('.preview-card dd:last-of-type')?.textContent).toBe('7'))
  expect(submitButton(root).disabled).toBe(false)
})

it('clears the old metadata and notice when another archive is selected or selection is cancelled', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => ok()))
  const { root } = mount()
  await choose(root)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('.preview-card')).toBeTruthy())
  await choose(root, 256, 'another-backup.zip')
  expect(root.textContent).toContain('another-backup.zip')
  expect(root.querySelector('.preview-card')).toBeNull()
  expect(root.querySelector('[role="status"]')).toBeNull()
  Object.defineProperty(fileInput(root), 'files', { value: [], configurable: true })
  fileInput(root).dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  expect(submitButton(root).disabled).toBe(true)
  expect(root.textContent).not.toContain('another-backup.zip')
})

it.each([
  [400, 'invalid_backup', '备份文件检查失败'],
  [413, 'body_too_large', '64 MB'],
])('shows a safe preview error for HTTP %i without server detail or retained metadata', async (status, code, message) => {
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: false, error: { code, message: 'private server path /internal/backup' } }, { status })))
  const { root } = mount()
  await choose(root)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('[role="alert"]')?.textContent).toContain(message))
  expect(root.textContent).not.toContain('/internal/backup')
  expect(root.querySelector('.preview-card')).toBeNull()
  expect(listReferences(instance, 'admin')).toEqual([])
})

it.each(['session', 'instance', 'logout'] as const)('drops a late preview after %s changes and replaces the native file input', async change => {
  let release: ((value: backups.BackupPreview) => void) | undefined
  let signal: AbortSignal | undefined
  const preview = vi.spyOn(backups, 'previewBusinessBackup').mockImplementation((_file, active) => {
    signal = active
    return new Promise(resolve => { release = resolve })
  })
  const { root, session } = mount()
  await choose(root)
  const original = fileInput(root)
  submit(root)
  expect(preview).toHaveBeenCalledTimes(1)
  if (change === 'session') session.session = { ...session.session!, csrf_token: 'b'.repeat(64) }
  else if (change === 'instance') session.instanceId = 'another-instance'
  else session.clear()
  await nextTick()
  expect(signal?.aborted).toBe(true)
  expect(fileInput(root)).not.toBe(original)
  expect(fileInput(root).files).toHaveLength(0)
  expect(root.textContent).not.toContain('business-backup.zip')
  expect(submitButton(root).disabled).toBe(true)
  release!(metadata)
  await vi.waitFor(() => expect(root.querySelector('section')?.getAttribute('aria-busy')).toBe('false'))
  await nextTick()
  expect(root.querySelector('.preview-card')).toBeNull()
  expect(root.querySelector('[role="status"]')).toBeNull()
  expect(root.querySelector('[role="alert"]')).toBeNull()
})

it('clears completed metadata and the selected native file on same-account session replacement', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => ok()))
  const { root, session } = mount()
  await choose(root)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('.preview-card')).toBeTruthy())
  const original = fileInput(root)
  session.session = { ...session.session!, csrf_token: 'b'.repeat(64) }
  await nextTick()
  expect(root.querySelector('.preview-card')).toBeNull()
  expect(root.querySelector('[role="status"]')).toBeNull()
  expect(fileInput(root)).not.toBe(original)
  expect(fileInput(root).files).toHaveLength(0)
  expect(submitButton(root).disabled).toBe(true)
})

it('aborts an active upload on unmount without starting follow-up operation reads', async () => {
  let signal: AbortSignal | undefined
  let release: ((response: Response) => void) | undefined
  const fetcher = vi.fn((_input: string, options: RequestInit) => {
    signal = options.signal as AbortSignal
    return new Promise<Response>(resolve => { release = resolve })
  })
  vi.stubGlobal('fetch', fetcher)
  const { root, close } = mount()
  await choose(root)
  submit(root)
  close()
  expect(signal?.aborted).toBe(true)
  release!(ok())
  await nextTick()
  expect(calls(fetcher)).toHaveLength(1)
  expect(localStorage.length).toBe(0)
})
