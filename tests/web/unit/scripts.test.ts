import { webcrypto } from 'node:crypto'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, newRequestRef } from '../../../web/src/api'
import { safeReturnPath } from '../../../web/src/router'
import { createScriptDirectory, createScriptFile, fileContentSHA256, isDirectoryCreateAudit, isDirectoryCreateOperation, isDirectoryCreatePreview, isFileAudit, isFileCreateOperation, isFileCreatePreview, isFilePreview, isScriptFile, isScriptTree, listScriptTree, maxFileContent, parseScriptsSearch,
  previewDirectoryCreate, previewFileChange, previewFileCreate, readScriptFile, scriptDownloadURL, validFileContent, validScriptPath, verifyDirectoryCreate, verifyFileOperation, writeFileChange } from '../../../web/src/scripts'
import { createOperation, createPreviewFixture, fileFixture, fileOperation, fileTaskId, previewFixture, treeFixture } from '../fixtures/file-fixture'
import { operationFixture, operationId } from '../fixtures/operation-fixture'

beforeEach(() => { vi.stubGlobal('crypto', webcrypto); api.csrf = 'a'.repeat(64) })
afterEach(() => vi.unstubAllGlobals())
const ok = (data: unknown) => Response.json({ ok: true, data })

it('creates UTF-8 text with exact digest/size, rejects unrelated receipts and verifies the original without resending', async () => {
  const change = { path: 'example/new.py', content: '合成文本\n' }
  const preview = await createPreviewFixture(change)
  const reference = newRequestRef()
  const unknown = createOperation('unknown', { request_id: reference.request_id })
  const fetcher = vi.fn().mockResolvedValueOnce(ok(preview)).mockResolvedValueOnce(Response.json({ ok: false, request_id: reference.request_id, data: unknown,
    error: { code: 'file_create_unknown', message: 'private' } }, { status: 202 }))
  vi.stubGlobal('fetch', fetcher)
  expect(await previewFileCreate(change)).toEqual(preview)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ kind: 'scripts.create', options: { path: change.path, content_sha256: preview.effects.content_sha256, size: 13 } })
  expect(fetcher.mock.calls[0]![1].body).not.toContain(change.content)
  expect(isFileCreatePreview({ ...preview, effects: { ...preview.effects, size: 5 } }, change, preview.effects.content_sha256)).toBe(false)
  expect(isFileCreatePreview({ ...preview, effects: { ...preview.effects, content: 'private' } }, change, preview.effects.content_sha256)).toBe(false)
  await expect(createScriptFile({ ...change, content: 'other' }, preview, reference)).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(createScriptFile(change, { ...preview, expires_at: '2000-01-01T00:00:00Z' }, reference)).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).toHaveBeenCalledOnce()
  const response = await createScriptFile(change, preview, reference)
  expect(response).toMatchObject({ pending: true, cleanupPending: null, data: unknown })
  expect(fetcher.mock.calls[1]![1].method).toBe('POST')
  expect(JSON.parse(fetcher.mock.calls[1]![1].body)).toEqual({ ...change, confirmation_token: preview.confirmation_token })
  expect(isFileCreateOperation(createOperation())).toBe(true)
  expect(isFileCreateOperation(createOperation('failed'))).toBe(true)
  expect(isFileCreateOperation(createOperation('succeeded', { result: { path: change.path, kind: 'file', outcome: 'applied' } }))).toBe(false)
  expect(isFileCreateOperation(createOperation('succeeded', { result: { path: change.path, kind: 'file', outcome: 'applied', version: '5'.repeat(64), content: 'private' } }))).toBe(false)
  fetcher.mockResolvedValueOnce(Response.json({ ok: false, request_id: reference.request_id, data: unknown, error: { code: 'file_update_unknown', message: 'private' } }, { status: 202 }))
  await expect(createScriptFile(change, preview, reference)).rejects.toMatchObject({ kind: 'unknown' })
  const auditRef = newRequestRef()
  const audit = operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: auditRef.request_id, kind: 'operations.reconcile', resource_type: 'operation', resource_id: unknown.id,
    state: 'failed', code: 'file_create_unknown', result: { operation: unknown, cleanup_pending: true } })
  expect(isFileAudit(audit)).toBe(true)
  expect(isFileAudit({ ...audit, code: 'file_update_unknown' })).toBe(false)
  fetcher.mockResolvedValueOnce(Response.json({ ok: true, request_id: auditRef.request_id, data: audit, cleanup_pending: false }))
  expect((await verifyFileOperation(unknown, auditRef)).data).toEqual(audit)
  expect(fetcher.mock.calls[3]![0]).toBe(`/api/v1/operations/${unknown.id}/reconcile`)
})

it('creates an empty directory from an intent-bound preview and verifies an unknown receipt without resending', async () => {
  const change = { path: 'example/new-folder' }
  const preview = { kind: 'scripts.directory.create' as const, items: [] as [], effects: { ...change, kind: 'directory' as const, evidence_checked: false as const },
    intent_hash: '2'.repeat(64), confirmation_token: `${'3'.repeat(32)}.${'4'.repeat(64)}`, expires_at: new Date(Date.now() + 120000).toISOString() }
  const reference = newRequestRef()
  const pending = operationFixture({ kind: 'scripts.directory.create', resource_type: 'directory', resource_id: null, state: 'unknown', result: {}, request_id: reference.request_id })
  const original = operationFixture({ kind: 'scripts.directory.create', resource_type: 'directory', resource_id: null, state: 'succeeded', request_id: reference.request_id,
    result: { path: change.path, kind: 'directory', outcome: 'applied' } })
  const auditRef = newRequestRef()
  const audit = operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: auditRef.request_id, kind: 'operations.reconcile', resource_type: 'operation',
    resource_id: original.id, result: { operation: original, cleanup_pending: false } })
  const fetcher = vi.fn()
    .mockResolvedValueOnce(ok(preview))
    .mockResolvedValueOnce(Response.json({ ok: false, request_id: reference.request_id, data: pending,
      error: { code: 'directory_create_unknown', message: 'private' } }, { status: 202 }))
    .mockResolvedValueOnce(Response.json({ ok: true, request_id: auditRef.request_id, cleanup_pending: false, data: audit }))
  vi.stubGlobal('fetch', fetcher)
  expect(await previewDirectoryCreate(change)).toEqual(preview)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ kind: 'scripts.directory.create', options: change })
  expect(isDirectoryCreatePreview({ ...preview, effects: { ...preview.effects, path: 'other' } }, change)).toBe(false)
  await expect(createScriptDirectory({ path: 'example/other' }, preview, reference)).rejects.toMatchObject({ kind: 'invalid_request' })
  const response = await createScriptDirectory(change, preview, reference)
  expect(response).toMatchObject({ pending: true, data: pending })
  expect(fetcher.mock.calls[1]![0]).toBe('/api/v1/scripts/directory')
  expect(JSON.parse(fetcher.mock.calls[1]![1].body)).toEqual({ ...change, confirmation_token: preview.confirmation_token })
  expect(isDirectoryCreateOperation(original)).toBe(true)
  expect(isDirectoryCreateOperation({ ...original, result: { path: change.path, kind: 'directory', outcome: 'applied', private: true } })).toBe(false)
  expect(isDirectoryCreateAudit(audit)).toBe(true)
  expect((await verifyDirectoryCreate(pending, auditRef)).data).toEqual(audit)
  expect(fetcher.mock.calls[2]![0]).toBe(`/api/v1/operations/${pending.id}/reconcile`)
  expect(JSON.parse(fetcher.mock.calls[2]![1].body)).toEqual({ expected_version: pending.version, action: 'verify' })
})

it.each(['../a', '/a', 'a//b', 'a/./b', 'a/../b', 'a\\b', 'a:b', 'a\u0000b', 'a\u0085b', 'CON.txt', 'nul', 'COM1', 'a/.FLS-WRITE/b', '.fls-repo-user', 'a/.FLS-REPO-user/b', 'a.', 'a ', 'a?', '\uD800', '中'.repeat(334)])('rejects unsafe script path %s', path => {
  expect(validScriptPath(path)).toBe(false)
})
it('uses UTF-8 limits and root-only empty paths without truncation', () => {
  expect(validScriptPath('')).toBe(false)
  expect(validScriptPath('', true)).toBe(true)
  expect(validScriptPath('中'.repeat(333) + 'a')).toBe(true)
  expect(validFileContent('中'.repeat(699050))).toBe(true)
  expect(validFileContent('x'.repeat(maxFileContent + 1))).toBe(false)
  expect(validFileContent('\uD800')).toBe(false)
  expect(validFileContent('\t\r\n')).toBe(true)
  expect(validFileContent('\u0085')).toBe(false)
})
it('checks exact tree page, parent paths, breadcrumbs and file identity', () => {
  const query = { path: 'example', q: '', page: 1, pageSize: 20 }
  expect(isScriptTree(treeFixture(), query)).toBe(true)
  expect(isScriptTree(treeFixture({ items: [fileFixture({ name: 'other.json', path: 'example/other.json' })] }), { ...query, q: 'missing' })).toBe(false)
  expect(isScriptTree(treeFixture({ items: [fileFixture({ path: 'other/config.json' })] }), query)).toBe(false)
  expect(isScriptTree(treeFixture({ breadcrumbs: [] }), query)).toBe(false)
  expect(isScriptTree(treeFixture({ total: 30 }), query)).toBe(false)
  expect(isScriptTree(treeFixture({ page: 2 }), query)).toBe(false)
  expect(isScriptFile(fileFixture({ size: 4 }))).toBe(false)
  expect(isScriptFile(fileFixture({ editable: false, content: null }))).toBe(true)
  expect(isScriptFile(fileFixture({ editable: false }))).toBe(false)
})
it('reads actual pagination and encodes full 1000-byte paths only for file APIs', async () => {
  const path = 'x'.repeat(1000)
  const fetcher = vi.fn().mockResolvedValue(ok(treeFixture({ path, items: [], total: 0, page: 3 })))
  vi.stubGlobal('fetch', fetcher)
  await listScriptTree({ path, q: '', page: 3, pageSize: 20 })
  expect(new URL(fetcher.mock.calls[0]![0], 'http://test').searchParams.get('path')).toBe(path)
  expect(fetcher.mock.calls[0]![0]).toContain('page=3')
})
it.each([fileTaskId, 'a'.repeat(32)])('reads task-bound configuration for %s without accepting a caller path or another revision identity', async taskId => {
  const fetcher = vi.fn().mockResolvedValueOnce(ok(fileFixture({ task_id: taskId, task_revision: 7 }))).mockResolvedValueOnce(ok(fileFixture({ task_id: taskId, task_revision: 0 })))
  vi.stubGlobal('fetch', fetcher)
  await readScriptFile('ignored', taskId)
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/tasks/${taskId}/config-file`)
  await expect(readScriptFile('', taskId)).rejects.toMatchObject({ kind: 'read_error' })
})
it('downloads only the previously read exact version', () => {
  const url = new URL(scriptDownloadURL(fileFixture()), 'http://test')
  expect(url.pathname).toBe('/api/v1/scripts/file/download')
  expect(url.searchParams.get('path')).toBe(fileFixture().path)
  expect(url.searchParams.get('expected_version')).toBe(fileFixture().version)
})
it('binds preview to path, UTF-8 digest, file version and stored task revision without sending text', async () => {
  const change = { file: fileFixture({ task_id: fileTaskId, task_revision: 7 }), content: '合成文本\n' }
  const preview = await previewFixture(change)
  const fetcher = vi.fn().mockResolvedValue(ok(preview))
  vi.stubGlobal('fetch', fetcher)
  expect(await previewFileChange(change)).toEqual(preview)
  const body = JSON.parse(fetcher.mock.calls[0]![1].body)
  expect(body).toEqual({ kind: 'tasks.config.update', targets: [fileTaskId], revisions: { [fileTaskId]: 7 }, versions: { file: change.file.version }, options: { content_sha256: preview.effects.content_sha256 } })
  expect(JSON.stringify(body)).not.toContain(change.content)
  expect(isFilePreview({ ...preview, effects: { ...preview.effects, path: 'other.json' } }, change, preview.effects.content_sha256)).toBe(false)
  expect(isFilePreview({ ...preview, effects: { ...preview.effects, task_revision: 8 } }, change, preview.effects.content_sha256)).toBe(false)
  expect(isFilePreview(preview, change, '9'.repeat(64))).toBe(false)
  expect(await fileContentSHA256('abc')).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
})
it.each(['succeeded', 'failed', 'unknown'] as const)('preserves file %s responses including 202 and cleanup', async state => {
  const reference = newRequestRef()
  const change = { file: fileFixture(), content: 'changed' }
  const preview = await previewFixture(change)
  const data = fileOperation(state, { request_id: reference.request_id })
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: state !== 'unknown', data, request_id: reference.request_id,
    ...(state === 'unknown' ? { error: { code: 'file_update_unknown', message: 'private' } } : { cleanup_pending: true }) }, { status: state === 'unknown' ? 202 : 200 }))
  vi.stubGlobal('fetch', fetcher)
  const response = await writeFileChange(change, preview, reference)
  expect(response.data.state).toBe(state)
  expect(response.pending).toBe(state === 'unknown')
  expect(response.cleanupPending).toBe(state === 'unknown' ? null : true)
  expect(fetcher).toHaveBeenCalledOnce()
})
it('rejects expired or content-mutated previews before dispatch', async () => {
  const change = { file: fileFixture(), content: 'new' }
  const preview = await previewFixture(change)
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(writeFileChange({ ...change, content: 'changed' }, preview, newRequestRef())).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(writeFileChange(change, { ...preview, expires_at: '2000-01-01T00:00:00Z' }, newRequestRef())).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})
it.each([fileTaskId, 'a'.repeat(32)])('writes task %s config with revision but never path', async taskId => {
  const reference = newRequestRef()
  const change = { file: fileFixture({ task_id: taskId, task_revision: 7 }), content: 'new' }
  const preview = await previewFixture(change)
  const data = fileOperation('succeeded', { request_id: reference.request_id, kind: 'tasks.config.update', resource_type: 'task', resource_id: taskId,
    result: { path: change.file.path, before_version: change.file.version, after_version: '5'.repeat(64), outcome: 'applied', task_id: taskId, task_revision: 7 } })
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, request_id: reference.request_id, data, cleanup_pending: false }))
  vi.stubGlobal('fetch', fetcher)
  await writeFileChange(change, preview, reference)
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/tasks/${taskId}/config-file`)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ content: 'new', expected_version: change.file.version, task_revision: 7, confirmation_token: preview.confirmation_token })
})
it('verifies a specified original with a fresh audit reference and preserves nested cleanup', async () => {
  const reference = newRequestRef()
  const original = fileOperation('failed')
  const audit = operationFixture({ id: `op_${'6'.repeat(32)}`, request_id: reference.request_id, kind: 'operations.reconcile', resource_type: 'operation', resource_id: operationId,
    result: { operation: original, cleanup_pending: true } })
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, request_id: reference.request_id, data: audit, cleanup_pending: false }))
  vi.stubGlobal('fetch', fetcher)
  expect((await verifyFileOperation(original, reference)).data).toEqual(audit)
  expect(isFileAudit(audit)).toBe(true)
  expect(isFileAudit({ ...audit, resource_id: `op_${'9'.repeat(32)}` })).toBe(false)
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/operations/${original.id}/reconcile`)
  expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({ action: 'verify', expected_version: original.version })
})
it.each(['?path=../a', '?path=a&path=b', '?file=other/a&path=example', '?q=%00', '?q=%ZZ', '?page=0', '?page=1000001', '?extra=1'])('rejects invalid scripts navigation %s', search => {
  expect(() => parseScriptsSearch(search)).toThrow()
  expect(safeReturnPath(`/scripts${search}`)).toBe('/scripts')
})
it('accepts bounded deep links but rejects cross-origin and unknown configuration routes', () => {
  const path = `/scripts?path=example&file=example%2Fconfig.json&page=2`
  expect(safeReturnPath(path)).toBe(path)
  expect(safeReturnPath(`https://example.test${path}`)).toBe('/service')
  expect(safeReturnPath(`/tasks/${fileTaskId}/config?path=other`)).toBe(`/tasks/${fileTaskId}/config`)
  expect(safeReturnPath(`/tasks/${'a'.repeat(32)}/config`)).toBe(`/tasks/${'a'.repeat(32)}/config`)
  expect(safeReturnPath('/scripts/other')).toBe('/service')
})
