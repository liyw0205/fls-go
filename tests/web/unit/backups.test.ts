import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { previewBusinessBackup } from '../../../web/src/backups'

const maximumBytes = 64 * 1024 * 1024
const metadata = { format_version: 1, created_at: '2026-12-20T12:00:00Z', schema_version: 12, total_bytes: 4096, entry_count: 6, contents: ['database', 'data', 'secrets', 'scripts', 'log'] }
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })

function archive(size = 128) {
  const file = new File(['backup archive contents'], 'business-backup.zip', { type: 'application/zip' })
  Object.defineProperty(file, 'size', { value: size })
  return file
}

beforeEach(() => { localStorage.clear(); api.csrf = 'a'.repeat(64) })
afterEach(() => { localStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession() })

it('uploads one multipart archive with CSRF but no durable write headers or browser reference', async () => {
  const file = archive()
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    expect(input).toBe('/api/v1/backups/preview')
    expect(options).toMatchObject({ method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'error' })
    const headers = options.headers as Headers
    expect(headers.get('X-CSRF-Token')).toBe('a'.repeat(64))
    expect(headers.get('Content-Type')).toBeNull()
    expect(headers.get('X-Request-ID')).toBeNull()
    expect(headers.get('Idempotency-Key')).toBeNull()
    expect(options.body).toBeInstanceOf(FormData)
    const form = options.body as FormData
    expect([...form.keys()]).toEqual(['archive'])
    const uploaded = form.get('archive') as File
    expect(uploaded.name).toBe(file.name)
    expect(uploaded.type).toBe('application/zip')
    return ok(metadata)
  })
  vi.stubGlobal('fetch', fetcher)
  const persist = vi.spyOn(Storage.prototype, 'setItem')
  await expect(previewBusinessBackup(file)).resolves.toEqual(metadata)
  expect(fetcher).toHaveBeenCalledTimes(1)
  expect(persist).not.toHaveBeenCalled()
  expect(localStorage.length).toBe(0)
})

it.each([22, maximumBytes])('accepts the archive size boundary %i without adding a request reference', async size => {
  const fetcher = vi.fn(async () => ok(metadata))
  vi.stubGlobal('fetch', fetcher)
  await expect(previewBusinessBackup(archive(size))).resolves.toEqual(metadata)
  expect(fetcher).toHaveBeenCalledTimes(1)
})

it.each([0, 21, maximumBytes + 1])('rejects an invalid archive size %i before fetching', async size => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(previewBusinessBackup(archive(size))).rejects.toMatchObject({ kind: 'invalid_request', reference: undefined })
  expect(fetcher).not.toHaveBeenCalled()
})

it('does not grant the preview exception to durable backup writes', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(api.request('backups/restore', (_value): _value is unknown => true, { method: 'POST', body: {} })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})

it.each([
  { ...metadata, total_bytes: 100, entry_count: 6 },
  { ...metadata, total_bytes: maximumBytes, entry_count: 50000 },
])('accepts bounded metadata only: %j', async value => {
  vi.stubGlobal('fetch', vi.fn(async () => ok(value)))
  await expect(previewBusinessBackup(archive())).resolves.toEqual(value)
})

it.each([
  null,
  [],
  { ...metadata, format_version: 2 },
  { ...metadata, created_at: 'not-a-date' },
  { ...metadata, schema_version: 0 },
  { ...metadata, schema_version: 1.5 },
  { ...metadata, total_bytes: 99 },
  { ...metadata, total_bytes: maximumBytes + 1 },
  { ...metadata, entry_count: 5 },
  { ...metadata, entry_count: 50001 },
  { ...metadata, entry_count: '6' },
  { ...metadata, key_digest: 'private-key-digest' },
  { ...metadata, entries: [{ path: 'internal/private.db' }] },
  { format_version: 1, created_at: metadata.created_at, schema_version: 12, total_bytes: 4096 },
])('rejects invalid or secret-bearing preview metadata: %j', async value => {
  vi.stubGlobal('fetch', vi.fn(async () => ok(value)))
  await expect(previewBusinessBackup(archive())).rejects.toMatchObject({ kind: 'read_error', reference: undefined })
  expect(localStorage.length).toBe(0)
})

it('rejects a non-200 success instead of accepting an asynchronous operation receipt', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => ok(metadata, 202)))
  await expect(previewBusinessBackup(archive())).rejects.toMatchObject({ kind: 'read_error', status: 202, reference: undefined })
})

it.each([
  [400, 'invalid_backup', 'invalid_request'],
  [413, 'body_too_large', 'read_error'],
  [403, 'csrf_invalid', 'forbidden'],
])('retains preview error code for HTTP %i without a write reference', async (status, code, kind) => {
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: false, error: { code, message: 'server-only detail' } }, { status })))
  await expect(previewBusinessBackup(archive())).rejects.toMatchObject({ kind, code, status, reference: undefined })
  expect(localStorage.length).toBe(0)
})

it('reports a lost response as a read error, not an uncertain durable write', async () => {
  const fetcher = vi.fn(async () => { throw new Error('response lost') })
  vi.stubGlobal('fetch', fetcher)
  await expect(previewBusinessBackup(archive())).rejects.toMatchObject({ kind: 'read_error', reference: undefined })
  expect(fetcher).toHaveBeenCalledTimes(1)
  expect(localStorage.length).toBe(0)
})

it('does not send an already cancelled upload', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const controller = new AbortController()
  controller.abort()
  await expect(previewBusinessBackup(archive(), controller.signal)).rejects.toMatchObject({ kind: 'cancelled', reference: undefined })
  expect(fetcher).not.toHaveBeenCalled()
})

it('accepts rotated backup lists larger than five and relaxed item/page shapes', async () => {
  const items = Array.from({ length: 8 }, (_, i) => ({
    name: `backup-20261225-1200${String(i).padStart(2, '0')}-abcdef0${i}.zip`,
    size: 1024, created_at: '2026-12-25T12:00:00Z', contents: ['scripts'],
    extra: 'ignored',
  }))
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { items, limit: 20 } })))
  const { listBackups } = await import('../../../web/src/backups')
  const page = await listBackups()
  expect(page.items).toHaveLength(8)
  expect(page.limit).toBe(20)
})

it('relaxes restore receipt Object.keys and activated===false restrictions while still rejecting secrets', async () => {
  const { isBackupRestoreResult } = await import('../../../web/src/backups')
  expect(isBackupRestoreResult({ restore_id: 'restore-op_0123456789abcdef0123456789abcdef', activated: true, preview: metadata, extra: 1 }, 'op_0123456789abcdef0123456789abcdef')).toBe(true)
  expect(isBackupRestoreResult({ restore_id: 'restore-op_0123456789abcdef0123456789abcdef', activated: false }, '')).toBe(true)
  expect(isBackupRestoreResult({ restore_id: 'restore-op_0123456789abcdef0123456789abcdef', activated: true, preview: { ...metadata, key_digest: 'secret' } }, '')).toBe(false)
})
