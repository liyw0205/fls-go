import type { Job, Operation } from '../../../web/src/models'

export const requestId = 'a'.repeat(32)
export const operationId = `op_${'b'.repeat(32)}`
export const jobId = `job_${'c'.repeat(32)}`
export const timestamp = '2026-12-10T00:00:00Z'

export function operationFixture(overrides: Partial<Operation> = {}): Operation {
  return {
    id: operationId, request_id: requestId, kind: 'tasks.bulk', resource_type: 'task', resource_id: jobId,
    intent_hash: 'd'.repeat(64), state: 'succeeded', code: '', message: '', result: {}, version: 'e'.repeat(64),
    created_at: timestamp, updated_at: timestamp, events: [], ...overrides,
  }
}

export function jobFixture(overrides: Partial<Job> = {}): Job {
  return {
    id: jobId, kind: 'tasks.bulk', operation_id: operationId, status: 'succeeded', resource_type: 'task', resource_id: null,
    progress: {}, result: {}, code: '', message: '', cancel_requested: false, version: 'f'.repeat(64),
    created_at: timestamp, updated_at: timestamp, ...overrides,
  }
}
