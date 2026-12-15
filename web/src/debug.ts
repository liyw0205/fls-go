import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'
import { isRun, isSubmission, type Run, type RunSubmission } from './runs'
import { validScriptPath } from './scripts'

export interface DebugLog { run: Run; log: string }

function validReference(reference: RequestRef): boolean {
  return /^[0-9a-f]{32}$/.test(reference.request_id) && /^[0-9a-f]{32}$/.test(reference.idempotency_key)
}

function isDebugSubmission(value: unknown, status: number, requestID: string): value is RunSubmission {
  if (status !== 202 || !isObject(value) || Object.keys(value).length !== 2 || !isOperation(value.operation) || !isRun(value.run)) return false
  return value.operation.kind === 'scripts.debug' && value.operation.request_id === requestID
    && value.run.source === 'debug' && value.run.task_id === null && value.operation.resource_id === value.run.id
}

export async function startScriptDebug(path: string, reference: RequestRef, signal?: AbortSignal): Promise<RunSubmission> {
  if (!validScriptPath(path) || !validReference(reference)) throw new ApiError('invalid_request')
  return api.request('scripts/debug-runs', (value, status): value is RunSubmission => isDebugSubmission(value, status, reference.request_id), {
    method: 'POST', body: { path }, reference, signal,
  })
}

export async function stopScriptDebug(id: string, reference: RequestRef, signal?: AbortSignal): Promise<RunSubmission> {
  if (!/^run_[a-f0-9]{32}$/.test(id) || !validReference(reference)) throw new ApiError('invalid_request')
  return api.request(`scripts/debug-runs/${id}/stop`, (value, status): value is RunSubmission =>
    isSubmission(value, status, 'tasks.stop') && value.operation.request_id === reference.request_id
      && value.run.id === id && value.run.source === 'debug', { method: 'POST', body: {}, reference, signal })
}

export async function readScriptDebugLog(id: string, lines = 400, signal?: AbortSignal): Promise<DebugLog> {
  if (!/^run_[a-f0-9]{32}$/.test(id) || !Number.isSafeInteger(lines) || lines < 1 || lines > 1200) throw new ApiError('invalid_request')
  return api.request(`scripts/debug-runs/${id}/log`, (value, status): value is DebugLog => status === 200
    && isObject(value) && Object.keys(value).length === 2 && isRun(value.run) && value.run.id === id
    && value.run.source === 'debug' && typeof value.log === 'string' && new TextEncoder().encode(value.log).byteLength <= 256 * 1024, {
    query: { lines }, signal,
  })
}

export function isDebugOperation(value: unknown, requestID: string): value is Operation {
  return isOperation(value) && value.request_id === requestID && value.resource_type === 'run'
    && /^run_[a-f0-9]{32}$/.test(value.resource_id ?? '')
    && (value.kind === 'scripts.debug' || value.kind === 'tasks.stop')
}
