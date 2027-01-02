import type { RequestRef } from './api'
import { msg } from './i18n'

export type ReferenceStatus = 'pending' | 'prepared' | 'accepted' | 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'partial' | 'unknown' | 'rejected' | 'not_found'
export interface StoredReference extends RequestRef {
  target?: string
  status?: ReferenceStatus
  operation_id?: string
  service_instance_id?: string
}

export const maxReferences = 100
const maxStorageBytes = 64 * 1024
const statuses = ['pending', 'prepared', 'accepted', 'queued', 'running', 'succeeded', 'failed', 'cancelled', 'partial', 'unknown', 'rejected', 'not_found']
const terminal = new Set(['succeeded', 'failed', 'cancelled', 'partial', 'rejected'])
const fields = new Set(['request_id', 'idempotency_key', 'target', 'status', 'operation_id', 'service_instance_id'])
const hex = (value: unknown) => typeof value === 'string' && /^[0-9a-f]{32}$/.test(value)

export class ReferenceError extends Error {
  constructor(public readonly kind: 'invalid' | 'corrupt' | 'capacity' | 'storage') {
    super(msg(kind === 'capacity' ? '本地保存的操作记录已满，尚未确认的记录不会自动删除。' : kind === 'storage' ? '无法保存操作记录，请检查浏览器存储空间后再试。' : '操作记录已损坏，请保留现有内容并检查浏览器存储。'))
    this.name = 'ReferenceError'
  }
}

function key(instanceId: string, subject: string): string {
  if (!/^[A-Za-z0-9_-]{1,128}$/.test(instanceId) || !/^[A-Za-z0-9_-]{1,64}$/.test(subject)) throw new ReferenceError('invalid')
  return `fls-go.references.v1:${instanceId}:${subject}`
}

function validate(value: unknown): value is StoredReference {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const ref = value as Record<string, unknown>
  return Object.keys(ref).every(field => fields.has(field)) && hex(ref.request_id) && hex(ref.idempotency_key)
    && (ref.target === undefined || ref.target === 'backups.restore' || typeof ref.target === 'string' && /^(?:operations|jobs|tasks|collections|scripts|proxies|notifications|onboarding|bots|dependencies|runners|chrootenv|logs|environment|subscriptions|settings|service)\.[a-z][a-z0-9_.-]{0,63}$/.test(ref.target))
    && (ref.status === undefined || typeof ref.status === 'string' && statuses.includes(ref.status))
    && (ref.operation_id === undefined || typeof ref.operation_id === 'string' && /^op_[0-9a-f]{32}$/.test(ref.operation_id))
    && (ref.service_instance_id === undefined || ref.target === 'service.control' && typeof ref.service_instance_id === 'string' && /^[0-9a-f]{32}$/.test(ref.service_instance_id))
}

export function listReferences(instanceId: string, subject: string): StoredReference[] {
  const storageKey = key(instanceId, subject)
  let raw: string | null
  try { raw = localStorage.getItem(storageKey) } catch { throw new ReferenceError('storage') }
  if (raw === null) return []
  if (raw.length > maxStorageBytes) throw new ReferenceError('corrupt')
  let value: unknown
  try { value = JSON.parse(raw) } catch { throw new ReferenceError('corrupt') }
  if (!Array.isArray(value) || value.length > maxReferences || !value.every(validate) || new Set(value.map(ref => ref.request_id)).size !== value.length) throw new ReferenceError('corrupt')
  return value.map(ref => ({ ...ref }))
}

function persist(instanceId: string, subject: string, refs: StoredReference[]): void {
  const value = JSON.stringify(refs)
  if (new TextEncoder().encode(value).byteLength > maxStorageBytes) throw new ReferenceError('capacity')
  try { localStorage.setItem(key(instanceId, subject), value) } catch { throw new ReferenceError('storage') }
}

export function saveReference(instanceId: string, subject: string, ref: StoredReference): void {
  if (!validate(ref)) throw new ReferenceError('invalid')
  const refs = listReferences(instanceId, subject)
  const previous = refs.find(item => item.request_id === ref.request_id)
  if (previous && previous.idempotency_key !== ref.idempotency_key) throw new ReferenceError('invalid')
  if (previous) {
    updateReference(instanceId, subject, ref.request_id, ref)
    return
  }
  if (refs.length === maxReferences) {
    const removable = refs.findIndex(item => item.status !== undefined && terminal.has(item.status))
    if (removable === -1) throw new ReferenceError('capacity')
    refs.splice(removable, 1)
  }
  refs.push({ ...ref, status: ref.status ?? 'unknown' })
  persist(instanceId, subject, refs)
}

export function updateReference(instanceId: string, subject: string, requestId: string, patch: Partial<StoredReference>): void {
  if (!hex(requestId) || patch.request_id !== undefined && patch.request_id !== requestId) throw new ReferenceError('invalid')
  const refs = listReferences(instanceId, subject)
  const index = refs.findIndex(item => item.request_id === requestId)
  if (index === -1) throw new ReferenceError('invalid')
  const old = refs[index]!
  if (Object.hasOwn(patch, 'idempotency_key') && patch.idempotency_key !== old.idempotency_key || Object.hasOwn(patch, 'operation_id') && old.operation_id !== undefined && patch.operation_id !== old.operation_id) throw new ReferenceError('invalid')
  const ref = { ...old, ...patch }
  if (!validate(ref)) throw new ReferenceError('invalid')
  refs[index] = ref
  persist(instanceId, subject, refs)
}
