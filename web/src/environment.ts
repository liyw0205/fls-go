import { api, ApiError, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface EnvironmentVariable {
  key: string
  value_set: true
  revision: number
  updated_at: string
  group_id: string | null
}

export interface EnvironmentGroup {
  id: string
  name: string
  prefix: string
  remark: string
  revision: number
  created_at: string
  updated_at: string
}

export interface ImportResultItem {
  key: string
  state: string
  revision: number
}

export interface ImportResult {
  items: ImportResultItem[]
  created: number
  updated: number
  skipped: number
}

export interface ExportResult {
  keys: string[]
  count: number
  include_values: boolean
  group_id: string
}

export const validEnvironmentKey = (value: unknown): value is string => typeof value === 'string'
  && value.length >= 1 && value.length <= 200 && /^[A-Za-z_]/.test(value) && !/[^A-Za-z0-9_]/.test(value)
export const validEnvironmentValue = (value: string): boolean => new TextEncoder().encode(value).byteLength <= 16384
  && !value.includes('\u0000') && !/[\uD800-\uDFFF]/u.test(value)
export const validGroupID = (value: unknown): value is string => typeof value === 'string' && /^envgrp_[0-9a-f]{32}$/.test(value)
const revision = (value: unknown, minimum = 1) => Number.isSafeInteger(value) && Number(value) >= minimum
const date = (value: unknown) => typeof value === 'string'
  && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))
const optionalGroup = (value: unknown) => value === null || validGroupID(value)

function isVariable(value: unknown): value is EnvironmentVariable {
  return isObject(value) && Object.keys(value).length === 5 && validEnvironmentKey(value.key)
    && value.value_set === true && revision(value.revision) && date(value.updated_at)
    && optionalGroup(value.group_id)
}

function isGroup(value: unknown): value is EnvironmentGroup {
  return isObject(value) && Object.keys(value).length === 7 && validGroupID(value.id) && typeof value.name === 'string'
    && typeof value.prefix === 'string' && typeof value.remark === 'string'
    && revision(value.revision) && date(value.created_at) && date(value.updated_at)
}

function isImportResult(value: unknown): value is ImportResult {
  return isObject(value) && Array.isArray(value.items) && Number.isInteger(value.created)
    && Number.isInteger(value.updated) && Number.isInteger(value.skipped)
    && value.items.every(item => isObject(item) && validEnvironmentKey(item.key)
      && typeof item.state === 'string' && revision(item.revision))
}

function isExportResult(value: unknown): value is ExportResult {
  return isObject(value) && Array.isArray(value.keys) && Number.isInteger(value.count)
    && typeof value.include_values === 'boolean' && typeof value.group_id === 'string'
    && value.keys.every(validEnvironmentKey)
}

export async function listEnvironment(signal?: AbortSignal): Promise<{ items: EnvironmentVariable[] }> {
  return api.request('environment', (value, status): value is { items: EnvironmentVariable[] } => status === 200
    && isObject(value) && Array.isArray(value.items) && value.items.length <= 2000
    && value.items.every(isVariable) && new Set(value.items.map(item => item.key)).size === value.items.length, { signal })
}

export async function listEnvironmentGroups(signal?: AbortSignal): Promise<{ items: EnvironmentGroup[] }> {
  return api.request('environment-groups', (value, status): value is { items: EnvironmentGroup[] } => status === 200
    && isObject(value) && Array.isArray(value.items) && value.items.every(isGroup), { signal })
}

export async function writeEnvironmentGroup(action: 'create' | 'update' | 'delete', id: string, expectedRevision: number, input: { name: string; prefix: string; remark: string }, reference: RequestRef): Promise<Operation> {
  if (action === 'delete' ? !validGroupID(id) || !revision(expectedRevision) : !input.name.trim() || input.name.length > 200 || input.prefix.length > 200 || input.remark.length > 2000) {
    throw new ApiError('invalid_request')
  }
  const path = action === 'create' ? 'environment-groups' : `environment-groups/${id}`
  return api.request(path, (data, status): data is Operation => {
    if (status !== 200 || !isOperation(data) || data.request_id !== reference.request_id
      || data.kind !== `environment.group.${action}` || data.resource_type !== 'environment_group'
      || data.state !== 'succeeded' || !isObject(data.result)) return false
    if (action === 'delete') return data.result.id === id && data.result.deleted === true
    const group = data.result.group
    return isGroup(group) && (action === 'create' || group.revision === expectedRevision + 1)
  }, { method: action === 'create' ? 'POST' : action === 'delete' ? 'DELETE' : 'PUT', reference,
    body: action === 'delete' ? { revision: expectedRevision } : { ...input, revision: expectedRevision } })
}

export async function importEnvironment(body: { text?: string; items?: { key: string; value: string }[]; conflict?: 'skip' | 'overwrite'; group_id?: string | null }, reference: RequestRef): Promise<ImportResult> {
  return api.request('environment-import', (data, status): data is Operation => status === 200
    && isOperation(data) && data.request_id === reference.request_id && data.kind === 'environment.import'
    && data.state === 'succeeded' && isImportResult(data.result), { method: 'POST', reference, body })
    .then(receipt => receipt.result as ImportResult)
}

export async function recordEnvironmentExport(body: { group_id?: string | null; include_values?: boolean }, reference: RequestRef): Promise<ExportResult> {
  return api.request('environment-export', (data, status): data is Operation => status === 200
    && isOperation(data) && data.request_id === reference.request_id && data.kind === 'environment.export'
    && data.state === 'succeeded' && isExportResult(data.result), { method: 'POST', reference, body })
    .then(receipt => receipt.result as ExportResult)
}

export function environmentExportUrl(options: { group_id?: string; include_values?: boolean } = {}): string {
  const query = new URLSearchParams()
  if (options.group_id) query.set('group_id', options.group_id)
  if (options.include_values !== undefined) query.set('include_values', String(options.include_values))
  const suffix = query.toString()
  return `environment-export${suffix ? `?${suffix}` : ''}`
}

export async function writeEnvironment(action: 'create' | 'update' | 'delete', key: string, expectedRevision: number, value: string, reference: RequestRef, group?: string | null): Promise<Operation> {
  if (!validEnvironmentKey(key) || !revision(expectedRevision, action === 'create' ? 0 : 1)
    || action === 'create' && expectedRevision !== 0 || action !== 'delete' && !validEnvironmentValue(value)
    || group !== undefined && group !== null && !validGroupID(group)) throw new ApiError('invalid_request')
  return api.request(`environment/${key}`, (data, status): data is Operation => {
    if (status !== 200 || !isOperation(data) || data.request_id !== reference.request_id || data.kind !== `environment.${action}`
      || data.resource_type !== 'environment' || data.resource_id !== key || data.state !== 'succeeded' || !isObject(data.result)) return false
    if (action === 'delete') return data.result.key === key && data.result.deleted === true
    return isVariable(data.result.variable) && data.result.variable.key === key
      && (action === 'create' || data.result.variable.revision === expectedRevision + 1)
  }, { method: action === 'delete' ? 'DELETE' : 'PUT', reference,
    body: action === 'delete' ? { revision: expectedRevision } : { revision: expectedRevision, value, ...(group !== undefined ? { group_id: group } : {}) } })
}
