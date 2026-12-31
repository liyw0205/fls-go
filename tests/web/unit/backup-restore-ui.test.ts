import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { api } from '../../../web/src/api'
import * as backups from '../../../web/src/backups'
import type { Operation, OperationState } from '../../../web/src/models'
import { listReferences, saveReference } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import BackupView from '../../../web/src/views/BackupView.vue'

const instance = 'backup-restore-instance'
const metadata = { format_version: 1, created_at: '2026-12-20T12:00:00Z', schema_version: 12, total_bytes: 4096, entry_count: 6, contents: ['database', 'data', 'secrets', 'scripts', 'log'] }
const id = `op_${'c'.repeat(32)}`
const digest = 'd'.repeat(64)
const stored = { request_id: 'a'.repeat(32), idempotency_key: 'b'.repeat(32), target: 'backups.restore', status: 'unknown' as const }
const mounted: Array<() => void> = []
// The page now also loads optional WebDAV configuration on mount; only count
// requests that belong to the assertion under test.
const calls = (fetcher: ReturnType<typeof vi.fn>, exclude = '/api/v1/backups/webdav') => fetcher.mock.calls.filter(([url]) => !String(url).includes(exclude))
function operation(requestId: string, state = 'succeeded'): Operation {
  const pending = ['prepared', 'accepted', 'running'].includes(state)
  return { id, request_id: requestId, kind: 'backups.restore', resource_type: 'backup_restore', resource_id: pending ? null : `restore-${id}`,
    intent_hash: 'e'.repeat(64), state: state as OperationState, code: '', message: '', result: pending && state !== 'unknown' ? {} : { restore_id: `restore-${id}`, activated: state === 'succeeded', ...(state === 'succeeded' || state === 'unknown' ? { preview: metadata } : {}) },
    version: 'f'.repeat(64), created_at: metadata.created_at, updated_at: metadata.created_at, events: [] }
}
function mount(instanceId = instance, subject = 'admin') {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instanceId
  session.status = 'ready'
  session.session = { subject, verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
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
function input(root: ParentNode) { return root.querySelector<HTMLInputElement>('#backup-file')! }
function previewButton(root: ParentNode) { return root.querySelector<HTMLButtonElement>('button[type="submit"]')! }
function button(root: ParentNode, text: string) { return [...root.querySelectorAll<HTMLButtonElement>('button')].find(item => item.textContent?.includes(text))! }
function submit(root: ParentNode) { root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })) }
async function choose(root: ParentNode, name = 'private-archive.zip') {
  const file = new File(['immutable private backup archive contents'], name, { type: 'application/zip' })
  Object.defineProperty(file, 'arrayBuffer', { value: vi.fn(async () => new TextEncoder().encode('immutable private backup archive contents').buffer) })
  Object.defineProperty(input(root), 'files', { value: [file], configurable: true })
  input(root).dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  return file
}
async function preview(root: ParentNode) {
  const file = await choose(root)
  submit(root)
  await vi.waitFor(() => expect(root.querySelector('.preview-card')).toBeTruthy())
  return file
}
async function confirm(root: ParentNode) {
  button(root, '恢复所选内容').click()
  await nextTick()
  expect(document.querySelector('.dialog-card')).toBeTruthy()
  button(document, '确定').click()
  await nextTick()
}

beforeEach(() => { localStorage.clear() })
afterEach(() => {
  mounted.splice(0).forEach(close => close())
  vi.restoreAllMocks(); vi.unstubAllGlobals(); localStorage.clear(); api.invalidateSession()
})

it('restores only after preview and explicit confirmation, saves the scoped reference before sending raw bytes', async () => {
  let original = ''
  const fetcher = vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/backups/preview') return Response.json({ ok: true, data: metadata })
    if (url === '/api/v1/backups/restore') {
      const references = listReferences(instance, 'admin')
      expect(references).toHaveLength(1)
      expect(references[0]).toMatchObject({ target: 'backups.restore', status: 'unknown' })
      original = references[0]!.request_id
      const headers = options.headers as Headers
      expect(headers.get('X-Request-ID')).toBe(original)
      expect(headers.get('Idempotency-Key')).toBe(references[0]!.idempotency_key)
      expect(headers.get('X-Backup-SHA256')).toBe(digest)
      expect(headers.get('X-Confirm-Restore')).toBe('new-isolated-root')
      expect(headers.get('Content-Type')).toBe('application/zip')
      expect(headers.get('X-CSRF-Token')).toBe('1'.repeat(64))
      expect(options.body).toBe(file)
      const persisted = localStorage.getItem(localStorage.key(0)!)!
      expect(persisted).not.toContain(file.name)
      expect(persisted).not.toContain(digest)
      expect(persisted).not.toContain('private backup archive contents')
      return Response.json({ ok: true, request_id: original, data: operation(original) })
    }
    expect(options.method).toBe('GET')
    return Response.json({ ok: true, data: operation(original) })
  })
  vi.stubGlobal('fetch', fetcher)
  const hash = vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  const { root } = mount()
  expect(button(root, '恢复所选内容')).toBeUndefined()
  const file = await preview(root)
  expect(localStorage.length).toBe(0)
  button(root, '恢复所选内容').click()
  await nextTick()
  expect(document.querySelector('.dialog-card')?.textContent).toContain('自动重启并应用所选备份')
  expect(hash).not.toHaveBeenCalled()
  expect(calls(fetcher)).toHaveLength(1)
  button(document, '取消').click()
  await nextTick()
  expect(hash).not.toHaveBeenCalled()
  expect(localStorage.length).toBe(0)
  await confirm(root)
  await vi.waitFor(() => expect(root.querySelector('[aria-label="恢复结果"]')).toBeTruthy())
  expect(hash.mock.calls[0]?.[0]).toBe(file)
  expect(root.querySelector('[aria-label="恢复结果"]')?.textContent).toContain(`restore-${id}`)
  expect(root.querySelector('[aria-label="恢复结果"]')?.textContent).toContain('已生效')
  expect(root.querySelector('[aria-label="恢复结果"]')?.textContent).toContain('备份已恢复并生效')
  expect(root.querySelector('[aria-label="恢复结果"]')?.textContent).not.toContain('/root/')
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ status: 'succeeded', operation_id: id })
  expect(calls(fetcher).filter(([url]) => url === '/api/v1/backups/restore')).toHaveLength(1)
})

it.each([[429, 'backup_preview_busy'], [403, 'csrf_failed'], [400, 'invalid_request']] as const)('unlocks only a known pre-claim refusal: %s %s', async (status, code) => {
  const fetcher = vi.fn(async (url: string) => url === '/api/v1/backups/preview'
    ? Response.json({ ok: true, data: metadata })
    : Response.json({ ok: false, error: { code, message: 'refused' } }, { status }))
  vi.stubGlobal('fetch', fetcher)
  vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  const { root } = mount()
  await preview(root)
  await confirm(root)
  await vi.waitFor(() => expect(listReferences(instance, 'admin')[0]?.status).toBe('rejected'))
  expect(root.textContent).toContain('未受理')
  expect(input(root).disabled).toBe(false)
  expect(calls(fetcher)).toHaveLength(2)
})

it.each(['accepted', 'prepared', 'running', 'unknown', 'lost'])('blocks replacement restore writes but allows read-only preview across remount for %s', async state => {
  let requestId = ''
  const fetcher = vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/backups/preview') return Response.json({ ok: true, data: metadata })
    if (url === '/api/v1/backups/restore') {
      requestId = (options.headers as Headers).get('X-Request-ID')!
      if (state === 'lost') throw new Error('response lost')
      return Response.json({ ok: true, request_id: requestId, data: operation(requestId, state) }, { status: 202 })
    }
    expect(options.method).toBe('GET')
    expect(url).toMatch(/\/operations\/(?:by-request\/|op_)/)
    return Response.json({ ok: true, data: operation(requestId, 'unknown') })
  })
  vi.stubGlobal('fetch', fetcher)
  vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  const first = mount()
  await preview(first.root)
  await confirm(first.root)
  await vi.waitFor(() => expect(first.root.textContent).toContain('上次恢复结果尚未确认'))
  await vi.waitFor(() => expect(input(first.root).disabled).toBe(false))
  expect(previewButton(first.root).disabled).toBe(false)
  expect(button(first.root, '恢复所选内容').disabled).toBe(true)
  // Read-only preview still works while the restore write is locked.
  submit(first.root)
  await vi.waitFor(() => expect(calls(fetcher).filter(([url]) => url === '/api/v1/backups/preview')).toHaveLength(2))
  expect(document.querySelector('.dialog-card')).toBeNull()
  first.close()
  const second = mount()
  await vi.waitFor(() => expect(second.root.querySelector('[aria-label="操作记录"]')).toBeTruthy())
  await vi.waitFor(() => expect(input(second.root).disabled).toBe(false))
  expect(second.root.textContent).toContain(requestId)
  expect(second.root.textContent).not.toContain('private-archive.zip')
  await choose(second.root)
  await vi.waitFor(() => expect(previewButton(second.root).disabled).toBe(false))
  expect(previewButton(second.root).disabled).toBe(false)
})

it('recovers success using the original request, releases the lock and displays activated status', async () => {
  saveReference(instance, 'admin', stored)
  const fetcher = vi.fn(async (url: string, options: RequestInit) => {
    expect(options.method).toBe('GET')
    expect(url).toContain(`/operations/by-request/${stored.request_id}`)
    return Response.json({ ok: true, data: operation(stored.request_id) })
  })
  vi.stubGlobal('fetch', fetcher)
  const { root } = mount()
  await vi.waitFor(() => expect(root.querySelector('[aria-label="恢复结果"]')).toBeTruthy())
  expect(input(root).disabled).toBe(false)
  expect(root.textContent).toContain('已生效')
  expect(listReferences(instance, 'admin')[0]).toMatchObject({ status: 'succeeded', operation_id: id })
  expect(calls(fetcher).every(([, options]) => options.method === 'GET')).toBe(true)
})

it('recovers an alias reference from the original receipt and updates the alias evidence', async () => {
  const alias = { ...stored, request_id: '9'.repeat(32) }
  saveReference(instance, 'admin', alias)
  const fetcher = vi.fn(async (url: string, options: RequestInit) => {
    expect(options.method).toBe('GET')
    expect(url).toContain(`/operations/by-request/${alias.request_id}`)
    return Response.json({ ok: true, request_id: alias.request_id, data: operation(stored.request_id) })
  })
  vi.stubGlobal('fetch', fetcher)
  const { root } = mount()
  await vi.waitFor(() => expect(root.querySelector('[aria-label="恢复结果"]')).toBeTruthy())
  expect(input(root).disabled).toBe(false)
  expect(listReferences(instance, 'admin')).toEqual([{ ...alias, status: 'succeeded', operation_id: id }])
  expect(calls(fetcher).every(([, options]) => options.method === 'GET')).toBe(true)
})

it.each(['succeeded', 'failed'] as const)('keeps malformed %s restore evidence locked across remount without success', async state => {
  let requestId = ''
  // Malformed non-boolean activated is rejected by the receipt validator.
  const malformed = () => ({ ...operation(requestId, state), result: {
    restore_id: `restore-${id}`, activated: 'unknown', ...(state === 'failed' ? { preview: metadata } : {}),
  } })
  const fetcher = vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/backups/preview') return Response.json({ ok: true, data: metadata })
    if (url === '/api/v1/backups/restore') requestId = (options.headers as Headers).get('X-Request-ID')!
    else expect(options.method).toBe('GET')
    return Response.json({ ok: true, request_id: requestId, data: malformed() })
  })
  vi.stubGlobal('fetch', fetcher)
  vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  const first = mount()
  await preview(first.root)
  await confirm(first.root)
  await vi.waitFor(() => expect(first.root.querySelector('[role="alert"]')).toBeTruthy())
  await vi.waitFor(() => expect(input(first.root).disabled).toBe(false))
  expect(previewButton(first.root).disabled).toBe(false)
  expect(first.root.querySelector('[aria-label="恢复结果"]')).toBeNull()
  expect(first.root.textContent).not.toContain('已恢复到新的独立目录')
  expect(first.root.querySelector('[role="status"]')?.textContent).not.toContain('恢复已发布')
  expect(listReferences(instance, 'admin')[0]?.status).toBe('unknown')
  first.close()
  const second = mount()
  await vi.waitFor(() => expect(second.root.querySelector('[role="alert"]')).toBeTruthy())
  await vi.waitFor(() => expect(input(second.root).disabled).toBe(false))
  await choose(second.root)
  await vi.waitFor(() => expect(previewButton(second.root).disabled).toBe(false))
  expect(second.root.querySelector('[aria-label="恢复结果"]')).toBeNull()
  expect(listReferences(instance, 'admin')[0]?.status).toBe('unknown')
  expect(calls(fetcher).filter(([url]) => url === '/api/v1/backups/restore')).toHaveLength(1)
  expect(calls(fetcher).filter(([url]) => url === '/api/v1/backups/preview')).toHaveLength(1)
})

it('does not unlock not-found or malformed recovery and does not resend, but allows read-only preview', async () => {
  saveReference(instance, 'admin', stored)
  const fetcher = vi.fn(async () => Response.json({ ok: false, error: { code: 'not_found', message: '/private/detail' } }, { status: 404 }))
  vi.stubGlobal('fetch', fetcher)
  const { root } = mount()
  await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).toBeTruthy())
  expect(input(root).disabled).toBe(false)
  expect(root.textContent).not.toContain('/private/detail')
  expect(listReferences(instance, 'admin')[0]?.status).toBe('unknown')
})

it('renders a terminal failed receipt without announcing success or activation', async () => {
  let requestId = ''
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/backups/preview') return Response.json({ ok: true, data: metadata })
    if (url === '/api/v1/backups/restore') requestId = (options.headers as Headers).get('X-Request-ID')!
    return Response.json({ ok: true, request_id: requestId, data: operation(requestId, 'failed') })
  }))
  vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  const { root } = mount()
  await preview(root)
  await confirm(root)
  await vi.waitFor(() => expect(root.textContent).toContain('恢复失败'))
  expect(root.querySelector('[aria-label="恢复结果"]')).toBeNull()
  expect(root.textContent).not.toContain('备份已恢复并生效')
  expect(root.textContent).not.toContain('恢复已发布')
  expect(root.textContent).not.toContain('激活状态')
  expect(listReferences(instance, 'admin')[0]?.status).toBe('failed')
  expect(input(root).disabled).toBe(false)
})

it('keeps unknown evidence locked when a recovery receipt belongs to another kind', async () => {
  saveReference(instance, 'admin', stored)
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { ...operation(stored.request_id), kind: 'tasks.bulk' } })))
  const { root } = mount()
  await vi.waitFor(() => expect(root.querySelector('[role="alert"]')).toBeTruthy())
  expect(input(root).disabled).toBe(false)
  expect(button(root, '恢复所选内容')?.disabled ?? true).toBe(true)
  expect(listReferences(instance, 'admin')[0]?.status).toBe('unknown')
  expect(root.querySelector('[aria-label="恢复结果"]')).toBeNull()
})

it('fails closed when reference persistence fails, before dispatching the restore', async () => {
  const fetcher = vi.fn(async () => Response.json({ ok: true, data: metadata }))
  vi.stubGlobal('fetch', fetcher)
  vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  const { root } = mount()
  await preview(root)
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota detail') })
  await confirm(root)
  await vi.waitFor(() => expect(root.querySelector('[role="alert"]')?.textContent).toContain('无法保存操作记录'))
  expect(calls(fetcher)).toHaveLength(1)
  expect(root.textContent).not.toContain('quota detail')
  expect(localStorage.length).toBe(0)
})

it.each(['session', 'instance', 'logout', 'unmount'] as const)('drops a hash completed after %s without saving a reference or sending bytes', async change => {
  let release!: (digest: string) => void
  let signal: AbortSignal | undefined
  vi.spyOn(backups, 'hashBusinessBackup').mockImplementation((_file, active) => { signal = active; return new Promise(resolve => { release = resolve }) })
  const fetcher = vi.fn(async () => Response.json({ ok: true, data: metadata }))
  vi.stubGlobal('fetch', fetcher)
  const { root, session, close } = mount()
  await preview(root)
  const original = input(root)
  await confirm(root)
  expect(input(root).disabled).toBe(true)
  if (change === 'session') session.session = { ...session.session!, csrf_token: '2'.repeat(64) }
  else if (change === 'instance') session.instanceId = 'other-instance'
  else if (change === 'logout') session.clear()
  else close()
  await nextTick()
  expect(signal?.aborted).toBe(true)
  release(digest)
  await nextTick(); await nextTick()
  expect(calls(fetcher)).toHaveLength(1)
  expect(localStorage.length).toBe(0)
  if (change !== 'unmount') {
    expect(input(root)).not.toBe(original)
    expect(input(root).files).toHaveLength(0)
    expect(root.textContent).not.toContain('private-archive.zip')
    expect(root.querySelector('[aria-label="恢复结果"]')).toBeNull()
  }
})

it.each(['session', 'instance', 'logout', 'unmount'] as const)('preserves original unknown evidence but drops a late restore response after %s', async change => {
  let release!: (value: ReturnType<typeof operation>) => void
  let signal: AbortSignal | undefined
  vi.spyOn(backups, 'hashBusinessBackup').mockResolvedValue(digest)
  vi.spyOn(backups, 'restoreBusinessBackup').mockImplementation((_file, _digest, _ref, active) => { signal = active; return new Promise(resolve => { release = resolve }) })
  const fetcher = vi.fn(async (url: string) => url === '/api/v1/backups/preview' ? Response.json({ ok: true, data: metadata })
    : Response.json({ ok: false, error: { code: 'not_found', message: 'not found' } }, { status: 404 }))
  vi.stubGlobal('fetch', fetcher)
  const { root, session, close } = mount()
  await preview(root)
  await confirm(root)
  await vi.waitFor(() => expect(listReferences(instance, 'admin')).toHaveLength(1))
  const reference = listReferences(instance, 'admin')[0]!
  if (change === 'session') session.session = { ...session.session!, csrf_token: '2'.repeat(64) }
  else if (change === 'instance') session.instanceId = 'other-instance'
  else if (change === 'logout') session.clear()
  else close()
  await nextTick()
  expect(signal?.aborted).toBe(true)
  release(operation(reference.request_id))
  await nextTick(); await nextTick()
  expect(listReferences(instance, 'admin')[0]?.status).toBe('unknown')
  expect(root.querySelector('[aria-label="恢复结果"]')).toBeNull()
  if (change === 'instance') expect(listReferences('other-instance', 'admin')).toEqual([])
})

it('does not load restore references from another instance or subject', async () => {
  saveReference(instance, 'admin', stored)
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const first = mount('other-instance')
  const second = mount(instance, 'other')
  await nextTick()
  expect(input(first.root).disabled).toBe(false)
  expect(input(second.root).disabled).toBe(false)
  expect(first.root.textContent).not.toContain(stored.request_id)
  expect(second.root.textContent).not.toContain(stored.request_id)
  // Only the optional WebDAV config read is allowed; no restore reference lookup.
  expect(calls(fetcher)).toHaveLength(0)
})
