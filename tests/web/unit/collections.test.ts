import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { getCollection, isCollection, isCollectionPage, isCollectionPreview, isCollectionReceipt, listCollections, previewCollection, validCollectionInput, writeCollection, type CollectionChange } from '../../../web/src/collections'
import { safeReturnPath } from '../../../web/src/router'
import { listTasks } from '../../../web/src/models'
import { listReferences, saveReference } from '../../../web/src/references'
import { collectionFixture, collectionPreview, collectionReceipt } from '../fixtures/collection-fixture'
import { taskFixture } from '../fixtures/task-fixture'

const collection = collectionFixture()
const reference = { request_id: '4'.repeat(32), idempotency_key: '5'.repeat(32) }
const change: CollectionChange = { action: 'update', collection, input: { name: '更新合集', remark: '新备注' } }
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data, request_id: reference.request_id }, { status })
afterEach(() => { api.csrf = null; localStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks() })

it('matches collection character limits while task search still uses UTF-8 byte limits', () => {
  expect(validCollectionInput({ name: '中'.repeat(200), remark: '文'.repeat(2000) })).toBe(true)
  expect(validCollectionInput({ name: '中'.repeat(201), remark: '' })).toBe(false)
  expect(validCollectionInput({ name: '', remark: '' })).toBe(false)
  expect(validCollectionInput({ name: 'abc\u0000', remark: '' })).toBe(false)
  expect(validCollectionInput({ name: 'abc\uD800', remark: '' })).toBe(false)
  expect(validCollectionInput({ name: 'x', remark: '', secret: 'x' })).toBe(false)
})
it('strictly validates collection records and actual page counts', () => {
  const page = { items: [collection], page: 1, page_size: 20, total: 1 }
  expect(isCollection(collection)).toBe(true)
  expect(isCollection({ ...collection, id: 'a'.repeat(32) })).toBe(true)
  expect(isCollection({ ...collection, id: 'A'.repeat(32) })).toBe(false)
  expect(isCollection({ ...collection, task_count: -1 })).toBe(false)
  expect(isCollection({ ...collection, id: 'bad' })).toBe(false)
  expect(isCollection({ ...collection, secret: 'x' })).toBe(false)
  expect(isCollectionPage(page)).toBe(true)
  expect(isCollectionPage({ ...page, total: 0 })).toBe(false)
  expect(isCollectionPage({ ...page, items: [collection, collection], total: 2 })).toBe(false)
})
it('lists searchable pages and rejects wrong pagination and mismatched detail identities', async () => {
  const fetcher = vi.fn().mockResolvedValue(ok({ items: [collection], page: 2, page_size: 20, total: 21 }))
  vi.stubGlobal('fetch', fetcher)
  await expect(listCollections({ q: ' 每日 ', page: 2, pageSize: 20 })).resolves.toMatchObject({ total: 21 })
  expect(fetcher.mock.calls[0]![0]).toBe('/api/v1/collections?page=2&page_size=20&q=%E6%AF%8F%E6%97%A5')
  await expect(listCollections({ q: '中'.repeat(100), page: 1, pageSize: 20 })).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(listCollections({ q: '', page: 1, pageSize: 20 })).rejects.toMatchObject({ kind: 'read_error' })
  fetcher.mockResolvedValue(ok(collection))
  await expect(getCollection(collection.id)).resolves.toEqual(collection)
  await expect(getCollection(`collection_${'b'.repeat(32)}`)).rejects.toMatchObject({ kind: 'read_error' })
})
it.each(['create', 'update', 'delete'] as const)('binds %s preview and synchronous receipt to exact action, target and input', async action => {
  const requested: CollectionChange = { ...change, action, collection: action === 'create' ? null : collection }
  const preview = collectionPreview(requested)
  const receipt = collectionReceipt(reference, requested)
  expect(isCollectionPreview(preview, requested)).toBe(true)
  expect(isCollectionPreview({ ...preview, kind: 'collections.other' }, requested)).toBe(false)
  expect(isCollectionPreview({ ...preview, confirmation_token: 'invalid' }, requested)).toBe(false)
  expect(isCollectionReceipt(receipt, action === 'create' ? 201 : 200, reference, requested)).toBe(true)
  expect(isCollectionReceipt({ ...receipt, request_id: '9'.repeat(32) }, action === 'create' ? 201 : 200, reference, requested)).toBe(false)
  const fetcher = vi.fn().mockResolvedValueOnce(ok(preview)).mockResolvedValueOnce(ok(receipt, action === 'create' ? 201 : 200))
  vi.stubGlobal('fetch', fetcher)
  api.csrf = 'f'.repeat(64)
  await previewCollection(requested)
  await writeCollection(requested, preview.confirmation_token, reference)
  const options = fetcher.mock.calls[1]![1] as RequestInit
  expect(options.method).toBe(action === 'create' ? 'POST' : action === 'update' ? 'PUT' : 'DELETE')
  expect((options.headers as Headers).get('X-Request-ID')).toBe(reference.request_id)
  expect(JSON.parse(options.body as string)).toEqual({ ...(action === 'delete' ? {} : change.input), ...(action === 'create' ? {} : { revision: collection.revision }), confirmation_token: preview.confirmation_token })
})
it('rejects mismatched preview effects and malformed write acknowledgements as unknown', async () => {
  const preview = collectionPreview(change)
  expect(isCollectionPreview({ ...preview, effects: { ...preview.effects, name: 'other' } }, change)).toBe(false)
  const deletion: CollectionChange = { ...change, action: 'delete' }
  const deletePreview = collectionPreview(deletion)
  expect(isCollectionPreview({ ...deletePreview, effects: { ...deletePreview.effects, tasks_retained: false } }, deletion)).toBe(false)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(ok({})))
  await expect(writeCollection(change, preview.confirmation_token, reference)).rejects.toMatchObject({ kind: 'unknown', reference })
})
it.each([collection.id, 'a'.repeat(32)])('sends and verifies the task collection %s filter without accepting unrelated tasks', async collectionId => {
  const task = taskFixture({ collection_id: collectionId })
  const fetcher = vi.fn().mockResolvedValue(ok({ items: [task], page: 1, page_size: 20, total: 1 }))
  vi.stubGlobal('fetch', fetcher)
  const query = { q: '', enabled: '' as const, page: 1, pageSize: 20, collectionId }
  await listTasks(query)
  expect(fetcher.mock.calls[0]![0]).toContain(`collection_id=${collectionId}`)
  fetcher.mockResolvedValue(ok({ items: [taskFixture()], page: 1, page_size: 20, total: 1 }))
  await expect(listTasks(query)).rejects.toMatchObject({ kind: 'read_error' })
  await expect(listTasks({ ...query, collectionId: '../bad' })).rejects.toMatchObject({ kind: 'invalid_request' })
})
it('preserves safe collection navigation and rejects duplicate or foreign query options', () => {
  expect(safeReturnPath(`/collections/${collection.id}?tab=add&page=2&q=x`)).toBe(`/collections/${collection.id}?tab=add&page=2&q=x`)
  expect(safeReturnPath(`/tasks?collection_id=${collection.id}`)).toBe(`/tasks?collection_id=${collection.id}`)
  expect(safeReturnPath(`/collections/${'a'.repeat(32)}?tab=add`)).toBe(`/collections/${'a'.repeat(32)}?tab=add`)
  expect(safeReturnPath(`/tasks?collection_id=${'a'.repeat(32)}`)).toBe(`/tasks?collection_id=${'a'.repeat(32)}`)
  expect(safeReturnPath('/collections?q=a&q=b')).toBe('/collections')
  expect(safeReturnPath('/collections?tab=add')).toBe('/collections')
  expect(safeReturnPath('/collections?return=https://other.invalid')).toBe('/collections')
  expect(safeReturnPath('https://other.invalid/collections')).toBe('/service')
})
it('keeps collection request references in the existing scoped storage format', () => {
  saveReference('test-instance', 'admin', { ...reference, target: 'collections.create', status: 'unknown' })
  expect(listReferences('test-instance', 'admin')).toHaveLength(1)
  expect(listReferences('another-instance', 'admin')).toHaveLength(0)
})
