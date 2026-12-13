import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface CollectionInput { name: string; remark: string }
export interface Collection extends CollectionInput {
  id: string
  revision: number
  created_at: string
  updated_at: string
  task_count: number
}
export interface CollectionQuery { q: string; page: number; pageSize: number }
export interface CollectionPage { items: Collection[]; page: number; page_size: number; total: number }
export type CollectionAction = 'create' | 'update' | 'delete'
export interface CollectionChange { action: CollectionAction; collection: Collection | null; input: CollectionInput }
export interface CollectionPreview {
  kind: string
  items: Array<{ id: string; name: string; revision: number; can_apply: true }>
  effects: Record<string, unknown>
  intent_hash: string
  confirmation_token: string
  expires_at: string
}
export const isCollectionID = (value: unknown): value is string => typeof value === 'string' && /^(?:collection_)?[0-9a-f]{32}$/.test(value)
const keys = (value: Record<string, unknown>, allowed: string[]) => Object.keys(value).every(key => allowed.includes(key))
const integer = (value: unknown, min = 0): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value >= min
const date = (value: unknown) => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
const text = (value: unknown, max: number, empty: boolean): value is string => typeof value === 'string'
  && (empty || value !== '') && Array.from(value).length <= max && !value.includes('\u0000')
  && !Array.from(value).some(character => /^[\uD800-\uDFFF]$/.test(character))
export function validCollectionInput(value: unknown): value is CollectionInput {
  return isObject(value) && keys(value, ['name', 'remark']) && text(value.name, 200, false) && text(value.remark, 2000, true)
}
export function isCollection(value: unknown): value is Collection {
  return isObject(value) && keys(value, ['id', 'name', 'remark', 'revision', 'created_at', 'updated_at', 'task_count'])
    && isCollectionID(value.id) && text(value.name, 200, false) && text(value.remark, 2000, true)
    && integer(value.revision, 1) && integer(value.task_count) && date(value.created_at) && date(value.updated_at)
}
export function isCollectionPage(value: unknown): value is CollectionPage {
  return isObject(value) && keys(value, ['items', 'page', 'page_size', 'total']) && integer(value.page, 1) && value.page <= 1000000
    && integer(value.page_size, 1) && value.page_size <= 100 && integer(value.total)
    && Array.isArray(value.items) && value.items.length <= Math.min(value.page_size, value.total) && value.items.every(isCollection)
    && new Set(value.items.map(item => item.id)).size === value.items.length
}
export async function listCollections(query: CollectionQuery, signal?: AbortSignal): Promise<CollectionPage> {
  const q = query.q.trim()
  if (new TextEncoder().encode(q).byteLength > 200 || q.includes('\u0000') || !integer(query.page, 1) || query.page > 1000000
    || !integer(query.pageSize, 1) || query.pageSize > 100) throw new ApiError('invalid_request')
  return api.request('collections', (value, status): value is CollectionPage => status === 200 && isCollectionPage(value)
    && value.page === query.page && value.page_size === query.pageSize, {
    query: { page: query.page, page_size: query.pageSize, ...(q ? { q } : {}) }, signal,
  })
}
export async function getCollection(id: string, signal?: AbortSignal): Promise<Collection> {
  if (!isCollectionID(id)) throw new ApiError('invalid_request')
  return api.request(`collections/${id}`, (value, status): value is Collection => status === 200 && isCollection(value) && value.id === id, { signal })
}
function validChange(change: CollectionChange): boolean {
  return ['create', 'update', 'delete'].includes(change.action) && (change.action === 'create' ? change.collection === null : isCollection(change.collection))
    && (change.action === 'delete' || validCollectionInput(change.input))
}
export function isCollectionPreview(value: unknown, change: CollectionChange): value is CollectionPreview {
  if (!validChange(change) || !isObject(value) || !keys(value, ['kind', 'items', 'effects', 'intent_hash', 'confirmation_token', 'expires_at'])
    || value.kind !== `collections.${change.action}` || !Array.isArray(value.items) || value.items.length !== 1
    || !isObject(value.effects) || typeof value.intent_hash !== 'string' || !/^[0-9a-f]{64}$/.test(value.intent_hash)
    || typeof value.confirmation_token !== 'string' || !/^[0-9a-f]{32}\.[0-9a-f]{32,480}$/.test(value.confirmation_token) || !date(value.expires_at)) return false
  const item = value.items[0]
  const collection = change.collection
  if (!isObject(item) || !keys(item, ['id', 'name', 'revision', 'can_apply']) || item.can_apply !== true
    || item.id !== (collection?.id ?? '') || item.revision !== (collection?.revision ?? 0) || item.name !== (collection?.name ?? change.input.name)) return false
  const effects = value.effects
  if (collection && (!isCollection(effects.collection) || effects.collection.id !== collection.id
    || effects.collection.revision !== collection.revision || effects.collection.name !== collection.name)) return false
  if (change.action === 'delete') return keys(effects, ['collection', 'detached', 'tasks_retained']) && effects.tasks_retained === true
    && integer(effects.detached) && effects.detached === collection?.task_count && isCollection(effects.collection) && effects.collection.task_count === effects.detached
  return keys(effects, ['collection', 'name', 'remark']) && effects.name === change.input.name && effects.remark === change.input.remark
}
export async function previewCollection(change: CollectionChange, signal?: AbortSignal): Promise<CollectionPreview> {
  if (!validChange(change)) throw new ApiError('invalid_request')
  const collection = change.collection
  return api.request('operations/preview', (value, status): value is CollectionPreview => status === 200 && isCollectionPreview(value, change), {
    method: 'POST', signal, body: { kind: `collections.${change.action}`, targets: collection ? [collection.id] : [],
      revisions: collection ? { [collection.id]: collection.revision } : {}, options: change.action === 'delete' ? {} : change.input },
  })
}
export function isCollectionReceipt(value: unknown, status: number, reference: RequestRef, change: CollectionChange): value is Operation {
  if (!isOperation(value) || status !== (change.action === 'create' ? 201 : 200) || value.request_id !== reference.request_id
    || value.kind !== `collections.${change.action}` || value.resource_type !== 'collection' || value.state !== 'succeeded'
    || !isObject(value.result)) return false
  const result = value.result
  if (change.action === 'delete') return keys(result, ['collection_id', 'deleted', 'tasks_retained', 'detached'])
    && value.resource_id === change.collection?.id && result.collection_id === value.resource_id
    && result.deleted === true && result.tasks_retained === true && result.detached === change.collection?.task_count
  return keys(result, ['collection', 'saved']) && result.saved === true && isCollection(result.collection)
    && result.collection.id === value.resource_id && result.collection.name === change.input.name && result.collection.remark === change.input.remark
    && (change.action === 'create' ? result.collection.revision === 1 : result.collection.id === change.collection?.id && result.collection.revision === change.collection.revision + 1)
}
export async function writeCollection(change: CollectionChange, token: string, reference: RequestRef): Promise<Operation> {
  if (!validChange(change) || !/^[0-9a-f]{32}\.[0-9a-f]{32,480}$/.test(token)) throw new ApiError('invalid_request')
  return api.request(change.collection ? `collections/${change.collection.id}` : 'collections',
    (value, status): value is Operation => isCollectionReceipt(value, status, reference, change), {
      method: change.action === 'create' ? 'POST' : change.action === 'update' ? 'PUT' : 'DELETE', reference,
      body: { ...(change.action === 'delete' ? {} : change.input), ...(change.collection ? { revision: change.collection.revision } : {}), confirmation_token: token },
    })
}
