import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { webcrypto } from 'node:crypto'
import { api, ApiClient, type RequestOptions } from '../../../web/src/api'
import { getBackupRestoreByRequest, hashBusinessBackup, isBackupRestoreOperation, restoreBusinessBackup } from '../../../web/src/backups'
import { listReferences, ReferenceError, saveReference } from '../../../web/src/references'

const reference = { request_id: 'a'.repeat(32), idempotency_key: 'b'.repeat(32) }
const id = `op_${'c'.repeat(32)}`
const sha256 = 'd'.repeat(64)
const metadata = { format_version: 1, created_at: '2026-12-20T12:00:00Z', schema_version: 12, total_bytes: 4096, entry_count: 6, contents: ['database', 'data', 'secrets', 'scripts', 'log'] }
function operation(state = 'succeeded') {
  const pending = ['prepared', 'accepted', 'running'].includes(state)
  const result = state === 'succeeded'
    ? { restore_id: `restore-${id}`, activated: true, preview: metadata }
    : state === 'running' || state === 'unknown'
      ? { restore_id: `restore-${id}`, activated: false, ...(state === 'unknown' ? { preview: metadata } : {}) }
      : { restore_id: `restore-${id}`, activated: false }
  return { id, request_id: reference.request_id, kind: 'backups.restore', resource_type: 'backup_restore', resource_id: pending ? null : `restore-${id}`,
    intent_hash: 'e'.repeat(64), state, code: '', message: '', result: pending && state !== 'running' && state !== 'unknown' ? {} : result,
    version: 'f'.repeat(64), created_at: metadata.created_at, updated_at: metadata.created_at, events: [] }
}
const ok = (data: unknown, status = 200, requestId = reference.request_id) => Response.json({ ok: true, request_id: requestId, data }, { status })
function archive(size = 128) {
  const file = new File(['immutable backup archive contents'], 'backup.zip', { type: 'application/octet-stream' })
  Object.defineProperty(file, 'size', { value: size })
  Object.defineProperty(file, 'arrayBuffer', { configurable: true, value: vi.fn(async () => new TextEncoder().encode('immutable backup archive contents').buffer) })
  return file
}

beforeEach(() => { localStorage.clear(); api.csrf = '1'.repeat(64) })
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); localStorage.clear(); api.invalidateSession() })

it('hashes immutable file bytes with SHA-256 without persisting content or an identity', async () => {
  const file = archive()
  const digest = vi.fn(async () => new Uint8Array(32).fill(0xab).buffer)
  vi.stubGlobal('crypto', { subtle: { digest } })
  await expect(hashBusinessBackup(file)).resolves.toBe('ab'.repeat(32))
  expect(digest).toHaveBeenCalledWith('SHA-256', await file.arrayBuffer())
  expect(localStorage.length).toBe(0)
})

it('computes the actual lowercase archive SHA-256 with Web Crypto', async () => {
  const file = archive()
  Object.defineProperty(file, 'arrayBuffer', { value: vi.fn(async () => new TextEncoder().encode('abc').buffer) })
  vi.stubGlobal('crypto', webcrypto)
  await expect(hashBusinessBackup(file)).resolves.toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
})

it.each([22, 64 * 1024 * 1024])('accepts the restore archive boundary %i', async size => {
  vi.stubGlobal('fetch', vi.fn(async () => ok(operation())))
  await expect(restoreBusinessBackup(archive(size), sha256, reference)).resolves.toEqual(operation())
})

it.each([21, 64 * 1024 * 1024 + 1])('rejects invalid file size %i before hashing or fetching', async size => {
  const file = archive(size)
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(hashBusinessBackup(file)).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(restoreBusinessBackup(file, sha256, reference)).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(file.arrayBuffer).not.toHaveBeenCalled()
  expect(fetcher).not.toHaveBeenCalled()
})

it('stops cancelled hashing before and after the digest', async () => {
  const stopped = new AbortController()
  stopped.abort()
  const file = archive()
  await expect(hashBusinessBackup(file, stopped.signal)).rejects.toMatchObject({ kind: 'cancelled' })
  expect(file.arrayBuffer).not.toHaveBeenCalled()
  const active = new AbortController()
  vi.stubGlobal('crypto', { subtle: { digest: vi.fn(async () => { active.abort(); return new Uint8Array(32).buffer }) } })
  await expect(hashBusinessBackup(file, active.signal)).rejects.toMatchObject({ kind: 'cancelled' })
})

it.each(['succeeded', 'failed', 'prepared', 'accepted', 'running', 'unknown'])('uploads raw ZIP with exact hash, confirmation and durable identity for %s', async state => {
  const file = archive()
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    expect(input).toBe('/api/v1/backups/restore')
    expect(options).toMatchObject({ method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'error', body: file })
    const headers = options.headers as Headers
    expect(headers.get('Content-Type')).toBe('application/zip')
    expect(headers.get('X-CSRF-Token')).toBe('1'.repeat(64))
    expect(headers.get('X-Backup-SHA256')).toBe(sha256)
    expect(headers.get('X-Confirm-Restore')).toBe('new-isolated-root')
    expect(headers.get('X-Request-ID')).toBe(reference.request_id)
    expect(headers.get('Idempotency-Key')).toBe(reference.idempotency_key)
    return ok(operation(state), ['succeeded', 'failed'].includes(state) ? 200 : 202)
  })
  vi.stubGlobal('fetch', fetcher)
  await expect(restoreBusinessBackup(file, sha256, reference)).resolves.toEqual(operation(state))
  expect(fetcher).toHaveBeenCalledOnce()
  expect(localStorage.length).toBe(0)
})

it.each([
  ['health', { method: 'POST', reference, body: archive(), backupRestore: { sha256, confirm: 'new-isolated-root' } }],
  ['backups/restore', { method: 'PUT', reference, body: archive(), backupRestore: { sha256, confirm: 'new-isolated-root' } }],
  ['backups/restore', { method: 'POST', reference, body: archive(), backupRestore: { sha256: sha256.toUpperCase(), confirm: 'new-isolated-root' } }],
  ['backups/restore', { method: 'POST', reference, body: archive(), backupRestore: { sha256, confirm: 'overwrite' } }],
  ['backups/restore', { method: 'POST', reference, body: archive(), backupRestore: { sha256, confirm: 'new-isolated-root' }, query: { path: 'target' } }],
  ['backups/restore', { method: 'POST', reference, body: archive() }],
  ['tasks', { method: 'POST', reference, body: archive() }],
  ['backups/restore', { method: 'POST', body: archive(), backupRestore: { sha256, confirm: 'new-isolated-root' } }],
])('keeps raw ZIP and restore headers narrowly scoped: %s %j', async (path, options) => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(new ApiClient().request(path as string, (_value): _value is unknown => true, options as RequestOptions)).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})

it.each([
  { ...operation(), kind: 'tasks.bulk' },
  { ...operation(), resource_type: 'backup' },
  { ...operation(), resource_id: `restore-op_${'9'.repeat(32)}` },
  { ...operation(), request_id: 'invalid' },
  { ...operation(), result: { restore_id: `restore-${id}`, activated: 'yes', preview: metadata } },
  { ...operation(), result: { restore_id: 'bad-id', activated: true, preview: metadata } },
  { ...operation(), result: { restore_id: `restore-${id}`, activated: true, preview: { ...metadata, key_digest: 'secret' } } },
  { ...operation(), result: { restore_id: `restore-${id}`, activated: true, preview: { ...metadata, entries: [{ path: 'private' }] } } },
])('rejects unrelated, non-boolean or secret-bearing restore receipts as unknown', async value => {
  vi.stubGlobal('fetch', vi.fn(async () => ok(value)))
  await expect(restoreBusinessBackup(archive(), sha256, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
})

it('accepts activated restore results with additional non-secret fields (no strict Object.keys whitelist)', async () => {
  const relaxed = { ...operation(), result: { restore_id: `restore-${id}`, activated: true, preview: metadata, note: 'restart applied', migration: { from: 38, to: 40 } } }
  vi.stubGlobal('fetch', vi.fn(async () => ok(relaxed)))
  await expect(restoreBusinessBackup(archive(), sha256, reference)).resolves.toMatchObject({ state: 'succeeded' })
})

it('accepts an alias POST envelope carrying the original restore receipt', async () => {
  const alias = { ...reference, request_id: '9'.repeat(32) }
  const fetcher = vi.fn(async (_input: string, options: RequestInit) => {
    expect((options.headers as Headers).get('X-Request-ID')).toBe(alias.request_id)
    expect((options.headers as Headers).get('Idempotency-Key')).toBe(reference.idempotency_key)
    return ok(operation(), 200, alias.request_id)
  })
  vi.stubGlobal('fetch', fetcher)
  await expect(restoreBusinessBackup(archive(), sha256, alias)).resolves.toEqual(operation())
  expect(fetcher).toHaveBeenCalledOnce()
})

it('rejects a POST envelope whose request ID does not match the submitted alias', async () => {
  const alias = { ...reference, request_id: '9'.repeat(32) }
  vi.stubGlobal('fetch', vi.fn(async () => ok(operation())))
  await expect(restoreBusinessBackup(archive(), sha256, alias)).rejects.toMatchObject({ kind: 'unknown', reference: alias })
})

it.each(['prepared', 'accepted', 'running', 'unknown'])('allows pending %s receipts with or without restore result', state => {
  expect(isBackupRestoreOperation({ ...operation(state), resource_id: null, result: {} })).toBe(true)
  expect(isBackupRestoreOperation({ ...operation(state), resource_id: null, result: { preview: metadata } })).toBe(true)
})

it('accepts staged running/unknown receipts with preview and terminal failed without preview', () => {
  for (const state of ['running', 'unknown']) {
    expect(isBackupRestoreOperation(operation(state))).toBe(true)
  }
  for (const state of ['failed']) {
    expect(isBackupRestoreOperation(operation(state))).toBe(true)
    expect(isBackupRestoreOperation({ ...operation(state), result: { restore_id: `restore-${id}`, activated: false, preview: metadata } })).toBe(true)
  }
})

it('requires terminal states for 200 and pending states for 202', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(ok(operation('running'))).mockResolvedValueOnce(ok(operation(), 202)))
  await expect(restoreBusinessBackup(archive(), sha256, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
  await expect(restoreBusinessBackup(archive(), sha256, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
  expect(isBackupRestoreOperation({ ...operation('unknown'), resource_id: null, result: {} })).toBe(true)
})

it('never retries a lost or cancelled restore and retains the original identity', async () => {
  const fetcher = vi.fn(async () => { throw new Error('lost private transport detail') })
  vi.stubGlobal('fetch', fetcher)
  await expect(restoreBusinessBackup(archive(), sha256, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
  expect(fetcher).toHaveBeenCalledOnce()
  const stopped = new AbortController()
  stopped.abort()
  await expect(restoreBusinessBackup(archive(), sha256, reference, stopped.signal)).rejects.toMatchObject({ kind: 'cancelled', reference })
  expect(fetcher).toHaveBeenCalledOnce()
})

it('recovers by original request with a read, never the archive or a new key', async () => {
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    expect(input).toBe(`/api/v1/operations/by-request/${reference.request_id}`)
    expect(options.method).toBe('GET')
    expect(options.body).toBeUndefined()
    expect((options.headers as Headers).get('X-Backup-SHA256')).toBeNull()
    return ok(operation())
  })
  vi.stubGlobal('fetch', fetcher)
  await expect(getBackupRestoreByRequest(reference.request_id)).resolves.toEqual(operation())
  expect(fetcher).toHaveBeenCalledOnce()
})

it('recovers by an alias request ID while accepting the original receipt request ID', async () => {
  const alias = '9'.repeat(32)
  const fetcher = vi.fn(async (input: string, options: RequestInit) => {
    expect(input).toBe(`/api/v1/operations/by-request/${alias}`)
    expect(options.method).toBe('GET')
    expect(options.body).toBeUndefined()
    return ok(operation(), 200, alias)
  })
  vi.stubGlobal('fetch', fetcher)
  await expect(getBackupRestoreByRequest(alias)).resolves.toEqual(operation())
  expect(fetcher).toHaveBeenCalledOnce()
})

it.each([
  { ...operation(), result: { restore_id: `restore-${id}`, activated: true, preview: { ...metadata, key_sha256: 'secret' } } },
  { ...operation(), kind: 'tasks.bulk' },
])('still validates restore alias reads against secrets and kind: %j', async value => {
  vi.stubGlobal('fetch', vi.fn(async () => ok(value)))
  await expect(getBackupRestoreByRequest('9'.repeat(32))).rejects.toMatchObject({ kind: 'read_error' })
})

it('stores only the exact backup restore reference target, separated by instance and subject', () => {
  const stored = { ...reference, target: 'backups.restore', status: 'unknown' as const }
  saveReference('instance', 'admin', stored)
  expect(listReferences('instance', 'admin')).toEqual([stored])
  expect(listReferences('other', 'admin')).toEqual([])
  expect(listReferences('instance', 'other')).toEqual([])
  expect(() => saveReference('instance', 'admin', { ...stored, target: 'backups.activate' })).toThrow(ReferenceError)
  expect(() => saveReference('instance', 'admin', { ...stored, sha256 } as typeof stored)).toThrow(ReferenceError)
  expect(() => saveReference('instance', 'admin', { ...stored, file: archive() } as typeof stored)).toThrow(ReferenceError)
})
