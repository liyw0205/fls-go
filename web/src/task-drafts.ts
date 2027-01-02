import { msg } from './i18n'
import { isTask, taskID, type Task, type TaskDraftFields } from './models'

export const draftSchema = 'fls-go.task-draft.v1'
export const draftRevision = 2

export interface TaskDraft {
  schema: typeof draftSchema
  revision: typeof draftRevision
  target: string
  task_id: string | null
  source_revision: number | null
  fields: TaskDraftFields
  updated_at: string
}

const maxDraftBytes = 8 * 1024
export const maxTaskDrafts = 50
const maxScopeBytes = 128 * 1024
const fields = ['schema', 'revision', 'target', 'task_id', 'source_revision', 'fields', 'updated_at']
const fieldNames = ['name', 'remark', 'cron', 'config_path', 'enabled', 'pinned']
const legacyFieldNames = ['name', 'remark', 'config_path', 'enabled', 'pinned']
const isObject = (value: unknown): value is Record<string, unknown> => value !== null && typeof value === 'object' && !Array.isArray(value)
const encoder = new TextEncoder()
const utf8Length = (value: string): number => encoder.encode(value).byteLength
// Drafts may be incomplete (empty name/path); only hard limits and NUL are rejected.
const boundedText = (value: unknown, max: number) => typeof value === 'string' && utf8Length(value) <= max && !value.includes('\u0000')

export class TaskDraftError extends Error {
  constructor(public readonly kind: 'invalid' | 'scope' | 'corrupt' | 'capacity' | 'storage') {
    super(kind === 'capacity' ? msg('未保存的修改超出浏览器存储空间，已有内容没有被覆盖。')
      : kind === 'storage' ? msg('无法自动保存你的修改，请检查浏览器存储空间。')
      : kind === 'scope' ? msg('当前登录状态不完整，不能自动保存修改。')
      : msg('自动保存的内容已损坏，未载入表单。'))
    this.name = 'TaskDraftError'
  }
}

function validTarget(value: unknown): value is string {
  return value === 'new' || typeof value === 'string' && taskID(value)
}

export function draftKey(instanceId: string, subject: string, target: string): string {
  if (!/^[A-Za-z0-9_-]{1,128}$/.test(instanceId) || !/^[A-Za-z0-9_-]{1,64}$/.test(subject) || !validTarget(target)) throw new TaskDraftError('scope')
  return `fls-go.task-draft.v1:${instanceId}:${subject}:${target}`
}

function validFields(value: unknown): value is TaskDraftFields {
  if (!isObject(value) || Object.keys(value).length !== fieldNames.length || !Object.keys(value).every(key => fieldNames.includes(key))) return false
  if (!boundedText(value.name, 200) || !boundedText(value.remark, 2000)) return false
  if (!boundedText(value.cron, 300)) return false
  if (!(value.config_path === null || boundedText(value.config_path, 1000))) return false
  return typeof value.enabled === 'boolean' && typeof value.pinned === 'boolean'
}

function validLegacyFields(value: unknown): value is Omit<TaskDraftFields, 'cron'> {
  if (!isObject(value) || Object.keys(value).length !== legacyFieldNames.length || !Object.keys(value).every(key => legacyFieldNames.includes(key))) return false
  if (!boundedText(value.name, 200) || !boundedText(value.remark, 2000)) return false
  if (!(value.config_path === null || boundedText(value.config_path, 1000))) return false
  return typeof value.enabled === 'boolean' && typeof value.pinned === 'boolean'
}

function validate(value: unknown, target: string): value is TaskDraft {
  if (!isObject(value) || Object.keys(value).length !== fields.length || !Object.keys(value).every(key => fields.includes(key))) return false
  if (value.schema !== draftSchema || value.revision !== draftRevision || value.target !== target || !validFields(value.fields)) return false
  if (target === 'new' ? value.task_id !== null || value.source_revision !== null : value.task_id !== target || !Number.isSafeInteger(value.source_revision) || Number(value.source_revision) < 1) return false
  return typeof value.updated_at === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/.test(value.updated_at) && Number.isFinite(Date.parse(value.updated_at))
}

function readStored(value: unknown, target: string): TaskDraft | null {
  if (!isObject(value) || Object.keys(value).length !== fields.length || !Object.keys(value).every(key => fields.includes(key))) return null
  if (value.schema !== draftSchema || value.target !== target) return null
  if (target === 'new' ? value.task_id !== null || value.source_revision !== null : value.task_id !== target || !Number.isSafeInteger(value.source_revision) || Number(value.source_revision) < 1) return null
  if (typeof value.updated_at !== 'string' || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/.test(value.updated_at) || !Number.isFinite(Date.parse(value.updated_at))) return null
  if (value.revision === draftRevision && validFields(value.fields)) return { ...value, fields: { ...value.fields } } as TaskDraft
  if (value.revision === 1 && validLegacyFields(value.fields)) {
    return { ...value, revision: draftRevision, fields: { ...value.fields, cron: '' } } as TaskDraft
  }
  return null
}

export function readTaskDraft(instanceId: string, subject: string, target: string): TaskDraft | null {
  const storageKey = draftKey(instanceId, subject, target)
  let raw: string | null
  try { raw = localStorage.getItem(storageKey) } catch { throw new TaskDraftError('storage') }
  if (raw === null) return null
  if (new TextEncoder().encode(raw).byteLength > maxDraftBytes) throw new TaskDraftError('corrupt')
  let value: unknown
  try { value = JSON.parse(raw) } catch { throw new TaskDraftError('corrupt') }
  const stored = readStored(value, target)
  if (!stored) throw new TaskDraftError('corrupt')
  return stored
}

function selectedFields(value: TaskDraftFields): TaskDraftFields {
  // Explicit allowlist: command, env, tokens and full request bodies never enter storage.
  const result: unknown = { name: value.name, remark: value.remark, cron: value.cron, config_path: value.config_path, enabled: value.enabled, pinned: value.pinned }
  if (!validFields(result)) throw new TaskDraftError('invalid')
  return { ...result }
}

export function createTaskDraft(target: string, source: Task | null, value: TaskDraftFields): TaskDraft {
  if (!validTarget(target)) throw new TaskDraftError('scope')
  // Editing drafts require a loaded server task; a new-task draft never claims a task identity.
  if (target !== 'new' && (!source || source.id !== target)) throw new TaskDraftError('scope')
  return {
    schema: draftSchema, revision: draftRevision, target, task_id: target === 'new' ? null : target,
    source_revision: target === 'new' ? null : source!.revision, fields: selectedFields(value), updated_at: new Date().toISOString(),
  }
}

export function saveTaskDraft(instanceId: string, subject: string, draft: TaskDraft): void {
  const storageKey = draftKey(instanceId, subject, draft.target)
  if (!validate(draft, draft.target)) throw new TaskDraftError('invalid')
  const raw = JSON.stringify(draft)
  if (new TextEncoder().encode(raw).byteLength > maxDraftBytes) throw new TaskDraftError('capacity')
  try {
    const prefix = draftKey(instanceId, subject, 'new').slice(0, -3)
    const keys = Array.from({ length: localStorage.length }, (_, index) => localStorage.key(index)).filter((key): key is string => key !== null && key.startsWith(prefix) && key !== storageKey)
    if (keys.length >= maxTaskDrafts || keys.reduce((size, key) => size + utf8Length(localStorage.getItem(key) ?? ''), utf8Length(raw)) > maxScopeBytes) throw new TaskDraftError('capacity')
    localStorage.setItem(storageKey, raw)
  } catch (cause) {
    if (cause instanceof TaskDraftError) throw cause
    throw new TaskDraftError('storage')
  }
}

export function clearTaskDraft(instanceId: string, subject: string, target: string): void {
  try { localStorage.removeItem(draftKey(instanceId, subject, target)) } catch { throw new TaskDraftError('storage') }
}

export function listTaskDrafts(instanceId: string, subject: string): TaskDraft[] {
  const prefix = draftKey(instanceId, subject, 'new').slice(0, -3)
  let keys: string[]
  try { keys = Array.from({ length: localStorage.length }, (_, index) => localStorage.key(index)).filter((key): key is string => key !== null && key.startsWith(prefix)) } catch { throw new TaskDraftError('storage') }
  const result: TaskDraft[] = []
  for (const key of keys) {
    const target = key.slice(prefix.length)
    if (!validTarget(target)) continue
    try { const draft = readTaskDraft(instanceId, subject, target); if (draft) result.push(draft) } catch { /* Corrupt drafts stay isolated and are surfaced when opened. */ }
  }
  return result.sort((a, b) => b.updated_at.localeCompare(a.updated_at))
}

export function hasChanged(source: Task, draft: TaskDraftFields): boolean {
  if (!isTask(source)) return false
  return source.name !== draft.name || source.remark !== draft.remark || source.cron !== draft.cron || source.config_path !== draft.config_path || source.enabled !== draft.enabled || source.pinned !== draft.pinned
}
