import type { Collection, CollectionChange, CollectionPreview } from '../../../web/src/collections'
import type { RequestRef } from '../../../web/src/api'
import { operationFixture } from './operation-fixture'

export function collectionFixture(overrides: Partial<Collection> = {}): Collection {
  return { id: `collection_${'a'.repeat(32)}`, name: '每日任务', remark: '定时执行', revision: 3,
    created_at: '2026-12-12T00:00:00Z', updated_at: '2026-12-12T00:00:00Z', task_count: 2, ...overrides }
}
export function collectionPreview(change: CollectionChange): CollectionPreview {
  return { kind: `collections.${change.action}`, items: [{ id: change.collection?.id ?? '',
    name: change.collection?.name ?? change.input.name, revision: change.collection?.revision ?? 0, can_apply: true }],
    effects: { ...(change.collection ? { collection: change.collection } : {}),
      ...(change.action === 'delete' ? { detached: change.collection?.task_count, tasks_retained: true } : change.input) },
    intent_hash: '1'.repeat(64), confirmation_token: `${'2'.repeat(32)}.${'3'.repeat(64)}`, expires_at: '2099-01-01T00:00:00Z' }
}
export function collectionReceipt(reference: RequestRef, change: CollectionChange) {
  const collection = change.collection ?? collectionFixture({ revision: 1, task_count: 0 })
  return operationFixture({ request_id: reference.request_id, kind: `collections.${change.action}`, resource_type: 'collection', resource_id: collection.id,
    result: change.action === 'delete' ? { collection_id: collection.id, deleted: true, detached: collection.task_count, tasks_retained: true }
      : { collection: { ...collection, ...change.input, revision: change.action === 'create' ? 1 : collection.revision + 1 }, saved: true } })
}
