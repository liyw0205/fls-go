import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { listReferences, maxReferences, ReferenceError, saveReference, updateReference } from '../../../web/src/references'

const instance = 'a'.repeat(32)
const subject = 'admin'
const ref = { request_id: 'b'.repeat(32), idempotency_key: 'c'.repeat(32), target: 'operations.reconcile', status: 'unknown' as const }
beforeEach(() => localStorage.clear())
afterEach(() => vi.restoreAllMocks())

it('persists only permitted identifiers and separates instances and subjects', () => {
  saveReference(instance, subject, ref)
  expect(listReferences(instance, subject)).toEqual([ref])
  expect(listReferences('d'.repeat(32), subject)).toEqual([])
  expect(listReferences(instance, 'other')).toEqual([])
  expect(() => saveReference(instance, subject, { ...ref, csrf_token: 'private' } as typeof ref)).toThrow(ReferenceError)
  expect(() => saveReference(instance, subject, { ...ref, target: 'admin_token=private' })).toThrow(ReferenceError)
  expect(localStorage.getItem(localStorage.key(0)!)).not.toContain('private')
  saveReference(instance, subject, { ...ref, request_id: 'e'.repeat(32), target: 'subscriptions.sync' })
  expect(listReferences(instance, subject).at(-1)?.target).toBe('subscriptions.sync')
  saveReference(instance, subject, { ...ref, request_id: 'e'.repeat(32), target: 'proxies.update' })
  expect(listReferences(instance, subject).at(-1)?.target).toBe('proxies.update')
  saveReference(instance, subject, { ...ref, request_id: 'f'.repeat(32), target: `bots.telegram.binding_delete.binding_${'a'.repeat(32)}` })
  expect(listReferences(instance, subject).at(-1)?.target).toContain('bots.telegram.binding_delete.')
  const serviceRef = { ...ref, request_id: '9'.repeat(32), target: 'service.control', service_instance_id: '8'.repeat(32) }
  saveReference(instance, subject, serviceRef)
  expect(listReferences(instance, subject).at(-1)).toEqual(serviceRef)
  expect(() => saveReference(instance, subject, { ...serviceRef, request_id: '7'.repeat(32), service_instance_id: 'invalid' })).toThrow(ReferenceError)
})

it('preserves request identity while attaching the original receipt', () => {
  saveReference(instance, subject, ref)
  updateReference(instance, subject, ref.request_id, { operation_id: `op_${'d'.repeat(32)}`, status: 'succeeded' })
  expect(listReferences(instance, subject)[0]).toMatchObject({ ...ref, status: 'succeeded', operation_id: `op_${'d'.repeat(32)}` })
  expect(() => updateReference(instance, subject, ref.request_id, { idempotency_key: 'f'.repeat(32) })).toThrow(ReferenceError)
  expect(() => updateReference(instance, subject, ref.request_id, { operation_id: `op_${'e'.repeat(32)}` })).toThrow(ReferenceError)
  expect(() => updateReference(instance, subject, ref.request_id, { operation_id: undefined })).toThrow(ReferenceError)
  expect(() => updateReference(instance, subject, ref.request_id, { idempotency_key: undefined })).toThrow(ReferenceError)
})

it('rejects corrupted storage without silently replacing the evidence', () => {
  saveReference(instance, subject, ref)
  const key = localStorage.key(0)!
  localStorage.setItem(key, '{broken')
  expect(() => listReferences(instance, subject)).toThrow(ReferenceError)
  expect(() => saveReference(instance, subject, ref)).toThrow(ReferenceError)
  expect(localStorage.getItem(key)).toBe('{broken')
  localStorage.setItem(key, JSON.stringify([ref, ref]))
  expect(() => listReferences(instance, subject)).toThrow(ReferenceError)
})

it('never automatically evicts unresolved evidence when capacity is reached', () => {
  for (let index = 0; index < maxReferences; index++) saveReference(instance, subject, { ...ref, request_id: index.toString(16).padStart(32, '0') })
  expect(() => saveReference(instance, subject, ref)).toThrow(ReferenceError)
  expect(listReferences(instance, subject)).toHaveLength(maxReferences)
  updateReference(instance, subject, '0'.repeat(32), { status: 'succeeded' })
  saveReference(instance, subject, ref)
  expect(listReferences(instance, subject)).toHaveLength(maxReferences)
  expect(listReferences(instance, subject).some(item => item.request_id === '0'.repeat(32))).toBe(false)
  expect(listReferences(instance, subject).some(item => item.request_id === '1'.padStart(32, '0'))).toBe(true)
})

it('reports browser quota failures before callers can dispatch a write', () => {
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new DOMException('private quota details', 'QuotaExceededError') })
  try { saveReference(instance, subject, ref) } catch (error) {
    expect(error).toMatchObject({ kind: 'storage' })
    expect(String(error)).not.toContain('private quota details')
  }
})
