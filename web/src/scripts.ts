import { api, ApiError, type FileResponse, type RequestRef } from './api'
import { isJob, isObject, isOperation, isTaskID, type Job, type Operation } from './models'

export const maxFileContent = 2 * 1024 * 1024
const bytes = (value: string) => new TextEncoder().encode(value).byteLength
const scalar = (value: string) => !/[\uD800-\uDFFF]/u.test(value)
const controls = /[\u0000-\u001f\u007f-\u009f]/u
const version = (value: unknown): value is string => typeof value === 'string' && /^[0-9a-f]{64}$/.test(value)
const integer = (value: unknown, min = 0): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value >= min
const date = (value: unknown) => typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value))

export function validScriptPath(value: unknown, root = false): value is string {
  return typeof value === 'string' && (value === '' ? root : bytes(value) <= 1000 && scalar(value) && !controls.test(value)
    && !/[:\\<>"|?*]/.test(value) && value.split('/').every(part => part !== '' && part !== '.' && part !== '..'
      && !/[. ]$/.test(part) && part.toLowerCase() !== '.fls-write' && !part.toLowerCase().startsWith('.fls-repo-')
      && !/^(?:CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|COM[1-9]|LPT[1-9])(?:\.|$)/i.test(part)))
}
export function validFileContent(value: unknown): value is string {
  return typeof value === 'string' && bytes(value) <= maxFileContent && scalar(value)
    && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/u.test(value)
}
export interface ScriptEntry { path: string; name: string; kind: 'directory' | 'file' | 'symlink' | 'other'; size: number; modified_at: string }
export interface ScriptTree { path: string; breadcrumbs: Array<{ path: string; name: string }>; version: string; items: ScriptEntry[]; page: number; page_size: number; total: number }
export interface ScriptImportSubmission { operation: Operation; job: Job }
export interface ScriptRepoResult { path: string; source_host: string; ref?: string; head?: string; outcome: 'applied' | 'not_applied' }
export interface ScriptRepoProgress { phase: string; path: string; completed: number; total: number; percent?: number }
export interface ScriptFile extends ScriptEntry { kind: 'file'; version: string; editable: boolean; content: string | null; references: { config_tasks: number }; reference_scope: 'config_path'; task_id?: string; task_revision?: number }
export interface FileReferenceImpact { task_id: string; task_name: string; revision: number; fields: string[]; suggested_config_path: string | null; manual: boolean; matched: boolean; active: boolean }
export interface FileRunImpact { run_id: string; task_id: string | null; source: string; status: string; matched: boolean; opaque: boolean }
export interface FileReferencePreview { items: FileReferenceImpact[]; active_runs: FileRunImpact[]; opaque_tasks: number; scope: 'config_path_and_literal_task_lines'; version: string }
export interface ChangeSnapshot { path: string; kind: 'file' | 'directory'; version: string; files: number; directories: number; bytes: number }
export interface ScriptChangePreview { action: 'rename' | 'delete'; destination: string; destination_version: string; snapshot: ChangeSnapshot; references: FileReferencePreview; version: string }
export interface ChangePreview { kind: 'scripts.change'; items: []; effects: { action: 'rename' | 'delete'; path: string; destination?: string; snapshot_version: string; destination_version?: string; references_version: string; manual_reviewed: boolean; evidence_checked: false }; intent_hash: string; confirmation_token: string; expires_at: string }
export interface ChangeRequest { action: 'rename' | 'delete'; path: string; destination?: string; snapshot_version: string; destination_version?: string; references_version: string; manual_reviewed: boolean }
export interface ChangeResult { action: 'rename' | 'delete'; path: string; destination?: string; references_version?: string; outcome: 'applied' | 'not_applied'; version?: string }
export interface TaskFileReferenceItem { task_id: string; revision: number; current_path: string; config_path: string }
export interface TaskFileReferenceUpdate {
  change_operation_id: string
  change_operation_version: string
  source_path: string
  destination_path: string
  references_version: string
  items: TaskFileReferenceItem[]
}
export interface TaskFileReferencePreview {
  kind: 'tasks.file-references.update'
  items: Array<{ id: string; name: string; revision: number; can_apply: boolean }>
  effects: { source_path: string; destination_path: string; updated: number; commands_rewritten: false }
  intent_hash: string
  confirmation_token: string
  expires_at: string
}
export interface ScriptQuery { path: string; q: string; page: number; pageSize: number }
export function scriptBreadcrumbs(path: string) {
  return [{ path: '', name: 'scripts' }, ...path.split('/').filter(Boolean).map((name, index, parts) => ({ path: parts.slice(0, index + 1).join('/'), name }))]
}
export function isScriptEntry(value: unknown): value is ScriptEntry {
  return isObject(value) && validScriptPath(value.path) && value.name === value.path.split('/').at(-1)
    && ['directory', 'file', 'symlink', 'other'].includes(String(value.kind)) && integer(value.size) && date(value.modified_at)
}
export function isScriptTree(value: unknown, query: ScriptQuery): value is ScriptTree {
  if (!isObject(value) || value.path !== query.path || !version(value.version) || value.page !== query.page || value.page_size !== query.pageSize
    || !integer(value.total) || value.total > 10000 || !Array.isArray(value.items) || value.items.length !== Math.min(query.pageSize, Math.max(0, value.total - (query.page - 1) * query.pageSize))
    || !value.items.every(isScriptEntry) || new Set(value.items.map(item => item.path)).size !== value.items.length) return false
  if (!value.items.every(item => item.path.split('/').slice(0, -1).join('/') === query.path && item.name.toLowerCase().includes(query.q.toLowerCase()))) return false
  const crumbs = scriptBreadcrumbs(query.path)
  return Array.isArray(value.breadcrumbs) && value.breadcrumbs.length === crumbs.length
    && value.breadcrumbs.every((item, index) => isObject(item) && item.path === crumbs[index]!.path && item.name === crumbs[index]!.name)
}
export function isScriptFile(value: unknown): value is ScriptFile {
  return isScriptEntry(value) && isObject(value) && value.kind === 'file' && version(value.version) && typeof value.editable === 'boolean'
    && (value.editable ? validFileContent(value.content) && bytes(value.content) === value.size : value.content === null)
    && value.size <= 512 * 1024 * 1024 && isObject(value.references) && integer(value.references.config_tasks) && value.reference_scope === 'config_path'
}
export async function listScriptTree(query: ScriptQuery, signal?: AbortSignal): Promise<ScriptTree> {
  if (!validScriptPath(query.path, true) || bytes(query.q) > 200 || !scalar(query.q) || controls.test(query.q)
    || !integer(query.page, 1) || query.page > 1000000 || !integer(query.pageSize, 1) || query.pageSize > 100) throw new ApiError('invalid_request')
  return (await api.fileRequest('scripts/tree', (value, status): value is ScriptTree => status === 200 && isScriptTree(value, query), {
    query: { path: query.path, q: query.q, page: query.page, page_size: query.pageSize }, signal,
  })).data
}
const importJob = (value: unknown): value is Job => isJob(value) && Object.keys(value).length === 14 && value.kind === 'scripts.import' && value.resource_type === 'script_tree'
export async function importScript(file: File, target: string, reference: RequestRef, signal?: AbortSignal): Promise<ScriptImportSubmission> {
  if (typeof File === 'undefined' || !(file instanceof File) || !validScriptPath(target, true)) throw new ApiError('invalid_request')
  const form = new FormData()
  form.append('path', target)
  form.append('file', file, file.name)
  return api.request('scripts/import', (value, status): value is ScriptImportSubmission => status === 202 && isObject(value)
    && Object.keys(value).length === 2 && isOperation(value.operation) && importJob(value.job)
    && value.operation.kind === 'scripts.import' && value.operation.resource_type === 'script_tree'
    && value.operation.request_id === reference.request_id && value.operation.id === value.job.operation_id
    && value.operation.resource_id === value.job.id && value.operation.state === 'accepted' && value.job.status === 'queued',
  { method: 'POST', body: form, reference, signal, timeout: 120000 })
}
const repoJob = (value: unknown): value is Job => isJob(value) && Object.keys(value).length === 14 && value.kind === 'scripts.repo_pull' && value.resource_type === 'script_directory'
export function validRepositoryURL(value: string): boolean {
  if (value.length === 0 || bytes(value) > 2048 || value.trim() !== value || controls.test(value) || value.includes('?') || value.includes('#')) return false
  try {
    const parsed = new URL(value)
    return ['http:', 'https:'].includes(parsed.protocol) && !!parsed.hostname && !parsed.username && !parsed.password && !parsed.search && !parsed.hash
  } catch { return false }
}
export function validRepositoryRef(value: string): boolean {
  if (value === '') return true
  return bytes(value) <= 255 && /^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$/.test(value) && !value.includes('..') && !value.includes('//')
    && !value.includes('@{') && !value.endsWith('.') && !value.endsWith('/') && !value.includes('/.')
    && !value.split('/').some(part => part.endsWith('.lock'))
}
export async function pullScriptRepository(repositoryURL: string, path: string, ref: string, proxyID: string, reference: RequestRef, signal?: AbortSignal): Promise<ScriptImportSubmission> {
  if (!validRepositoryURL(repositoryURL) || !validScriptPath(path) || !validRepositoryRef(ref)
    || proxyID !== '' && !/^[A-Za-z0-9_-]{1,200}$/.test(proxyID)) throw new ApiError('invalid_request')
  return api.request('scripts/repo-pull', (value, status): value is ScriptImportSubmission => status === 202 && isObject(value)
    && Object.keys(value).length === 2 && isOperation(value.operation) && repoJob(value.job)
    && value.operation.kind === 'scripts.repo_pull' && value.operation.resource_type === 'script_directory'
    && value.operation.request_id === reference.request_id && value.operation.id === value.job.operation_id
    && value.operation.resource_id === value.job.id && value.operation.state === (value.job.status === 'queued' ? 'accepted' : value.job.status),
  { method: 'POST', body: { repository_url: repositoryURL, path, ref, proxy_id: proxyID }, reference, signal })
}
function isFileReferencePreview(value: unknown): value is FileReferencePreview {
  return isObject(value) && Array.isArray(value.items) && Array.isArray(value.active_runs) && integer(value.opaque_tasks)
    && value.scope === 'config_path_and_literal_task_lines' && version(value.version) && value.items.length <= 200 && value.active_runs.length <= 200
    && value.items.every(item => isObject(item) && isTaskID(item.task_id) && typeof item.task_name === 'string' && integer(item.revision, 1)
      && Array.isArray(item.fields) && item.fields.every(field => field === 'config_path' || field === 'command') && (item.suggested_config_path === null || validScriptPath(item.suggested_config_path))
      && typeof item.manual === 'boolean' && typeof item.matched === 'boolean' && typeof item.active === 'boolean')
    && value.active_runs.every(run => isObject(run) && typeof run.run_id === 'string' && (run.task_id === null || isTaskID(run.task_id))
      && typeof run.source === 'string' && typeof run.status === 'string' && typeof run.matched === 'boolean' && typeof run.opaque === 'boolean')
}
function isChangeSnapshot(value: unknown): value is ChangeSnapshot {
  return isObject(value) && validScriptPath(value.path) && (value.kind === 'file' || value.kind === 'directory') && version(value.version)
    && integer(value.files) && integer(value.directories) && integer(value.bytes)
}
function isScriptChangePreview(value: unknown, action: 'rename' | 'delete', path: string, destination: string): value is ScriptChangePreview {
  return isObject(value) && value.action === action && value.destination === destination && isChangeSnapshot(value.snapshot)
    && value.snapshot.path === path && isFileReferencePreview(value.references) && version(value.version)
}
export async function previewScriptChange(action: 'rename' | 'delete', path: string, destination = '', signal?: AbortSignal): Promise<ScriptChangePreview> {
  if (!validScriptPath(path) || action !== 'rename' && action !== 'delete' || action === 'rename' && !validScriptPath(destination) || action === 'delete' && destination) throw new ApiError('invalid_request')
  return api.fileRequest('scripts/change-preview', (value, status): value is ScriptChangePreview => status === 200 && isScriptChangePreview(value, action, path, destination), {
    query: { action, path, ...(action === 'rename' ? { destination } : {}) }, signal,
  }).then(response => response.data)
}
function isChangePreview(value: unknown, change: ChangeRequest): value is ChangePreview {
  if (!isObject(value) || value.kind !== 'scripts.change' || !Array.isArray(value.items) || value.items.length !== 0 || !isObject(value.effects)
    || !version(value.intent_hash) || !token(value.confirmation_token) || !date(value.expires_at)) return false
  const effects = value.effects
  return effects.action === change.action && effects.path === change.path
    && (change.action === 'rename' ? effects.destination === change.destination : effects.destination === undefined || effects.destination === '')
    && effects.snapshot_version === change.snapshot_version
    && (change.action === 'rename' ? effects.destination_version === change.destination_version : effects.destination_version === undefined || effects.destination_version === '')
    && effects.references_version === change.references_version && effects.manual_reviewed === change.manual_reviewed && effects.evidence_checked === false
}
export async function prepareScriptChange(change: ChangeRequest, signal?: AbortSignal): Promise<ChangePreview> {
  if (!validScriptPath(change.path) || change.action === 'rename' && (!validScriptPath(change.destination) || !change.destination)
    || change.action === 'delete' && change.destination !== undefined || !version(change.snapshot_version) || !version(change.references_version)
    || change.action === 'rename' && !version(change.destination_version ?? '')) throw new ApiError('invalid_request')
  return api.request('operations/preview', (value, status): value is ChangePreview => status === 200 && isChangePreview(value, change), {
    method: 'POST', signal, body: { kind: 'scripts.change', options: { action: change.action, path: change.path, ...(change.destination ? { destination: change.destination } : {}), snapshot_version: change.snapshot_version, ...(change.destination_version ? { destination_version: change.destination_version } : {}), references_version: change.references_version, manual_reviewed: change.manual_reviewed } },
  })
}
export function isChangeOperation(value: unknown): value is Operation {
  if (!isOperation(value) || value.kind !== 'scripts.change' || value.resource_type !== 'file_tree' || value.resource_id !== null || !['running', 'unknown', 'succeeded', 'failed'].includes(value.state)) return false
  if (value.state === 'running' || value.state === 'unknown') return isObject(value.result) && Object.keys(value.result).length === 0
  return isObject(value.result) && (value.result.action === 'rename' || value.result.action === 'delete') && validScriptPath(value.result.path)
    && (value.result.action === 'rename' ? validScriptPath(value.result.destination) : value.result.destination === undefined)
    && (value.result.references_version === undefined || version(value.result.references_version)) && (value.result.outcome === 'applied' || value.result.outcome === 'not_applied')
    && (value.result.version === undefined || version(value.result.version))
    && (value.result.outcome !== 'applied' || version(value.result.version))
}
export function appliedRenameResult(value: Operation): ChangeResult | null {
  if (!isChangeOperation(value) || value.state !== 'succeeded' || !isObject(value.result)
    || value.result.action !== 'rename' || value.result.outcome !== 'applied' || !validScriptPath(value.result.destination)
    || !version(value.result.references_version)) return null
  return value.result as unknown as ChangeResult
}
export async function executeScriptChange(change: ChangeRequest, confirmation: ChangePreview, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!isChangePreview(confirmation, change) || Date.parse(confirmation.expires_at) <= Date.now()) throw new ApiError('invalid_request')
  return api.fileRequest('scripts/change', (value, status): value is Operation => isChangeOperation(value) && value.request_id === reference.request_id
    && (status === 202 ? ['running', 'unknown'].includes(value.state) : status === 200 && ['succeeded', 'failed'].includes(value.state)), {
    method: 'POST', reference, signal, body: { ...change, ...(change.destination ? { destination: change.destination } : {}), confirmation_token: confirmation.confirmation_token },
  })
}
export function isCopyOperation(value: unknown): value is Operation {
  return isOperation(value) && value.kind === 'scripts.copy' && value.resource_type === 'file_tree' && value.resource_id === null
    && ['succeeded', 'failed'].includes(value.state)
    && isObject(value.result) && value.result.action === 'copy' && validScriptPath(value.result.path) && validScriptPath(value.result.destination)
    && (value.result.outcome === 'applied' || value.result.outcome === 'not_applied')
    && Object.keys(value.result).every(key => ['action', 'path', 'destination', 'outcome'].includes(key))
}
export async function copyScript(path: string, destination: string, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!validScriptPath(path) || !validScriptPath(destination) || path === destination
    || destination.startsWith(`${path}/`) || path.startsWith(`${destination}/`)) throw new ApiError('invalid_request')
  return api.request('scripts/copy', (value, status): value is Operation => status === 200 && isCopyOperation(value) && value.request_id === reference.request_id, {
    method: 'POST', reference, signal, body: { path, destination },
  })
}
export function isChangeAudit(value: unknown): value is Operation & { result: { operation: Operation; cleanup_pending: boolean } } {
  return isOperation(value) && value.kind === 'operations.reconcile' && value.resource_type === 'operation' && isObject(value.result)
    && isChangeOperation(value.result.operation) && value.resource_id === value.result.operation.id && typeof value.result.cleanup_pending === 'boolean'
}
export async function readChangeRequest(reference: RequestRef & { operation_id?: string }, signal?: AbortSignal): Promise<Operation> {
  if (!/^[0-9a-f]{32}$/.test(reference.request_id) || reference.operation_id !== undefined && !/^op_[0-9a-f]{32}$/.test(reference.operation_id)) throw new ApiError('invalid_request')
  return api.request(reference.operation_id ? `operations/${reference.operation_id}` : `operations/by-request/${reference.request_id}`,
    (value, status): value is Operation => status === 200 && (isChangeOperation(value) || isChangeAudit(value)) && (!reference.operation_id || value.id === reference.operation_id), { signal })
}
export async function verifyScriptChange(original: Operation, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!isChangeOperation(original)) throw new ApiError('invalid_request')
  return api.fileRequest(`operations/${original.id}/reconcile`, (value, status): value is Operation => status === 200 && isChangeAudit(value) && value.request_id === reference.request_id, {
    method: 'POST', reference, signal, body: { expected_version: original.version, action: 'verify' },
  })
}
function isTaskFileReferenceUpdate(value: unknown, input: TaskFileReferenceUpdate): value is TaskFileReferencePreview {
  if (!isObject(value) || value.kind !== 'tasks.file-references.update' || !Array.isArray(value.items) || !isObject(value.effects)
    || !version(value.intent_hash) || !token(value.confirmation_token) || !date(value.expires_at)) return false
  const effects = value.effects
  return effects.source_path === input.source_path && effects.destination_path === input.destination_path
    && effects.updated === input.items.length && effects.commands_rewritten === false
    && value.items.length === input.items.length
    && value.items.every((item, index) => isObject(item) && item.id === input.items[index]!.task_id && typeof item.name === 'string'
      && integer(item.revision, 1) && item.revision === input.items[index]!.revision && item.can_apply === true)
}
function validTaskFileReferenceUpdate(input: TaskFileReferenceUpdate): boolean {
  return /^op_[0-9a-f]{32}$/.test(input.change_operation_id) && version(input.change_operation_version)
    && validScriptPath(input.source_path) && validScriptPath(input.destination_path) && version(input.references_version)
    && input.items.length > 0 && input.items.length <= 200
    && input.items.every(item => isTaskID(item.task_id) && integer(item.revision, 1) && validScriptPath(item.current_path) && validScriptPath(item.config_path))
}
export async function previewTaskFileReferenceUpdate(input: TaskFileReferenceUpdate, signal?: AbortSignal): Promise<TaskFileReferencePreview> {
  if (!validTaskFileReferenceUpdate(input)) throw new ApiError('invalid_request')
  return api.request('operations/preview', (value, status): value is TaskFileReferencePreview => status === 200 && isTaskFileReferenceUpdate(value, input), {
    method: 'POST', signal, body: { kind: 'tasks.file-references.update', options: input },
  })
}
export function isTaskFileReferenceOperation(value: unknown): value is Operation {
  if (!isOperation(value) || value.kind !== 'tasks.file-references.update' || value.resource_type !== 'task_set' || value.resource_id !== null
    || !['running', 'unknown', 'succeeded', 'failed'].includes(value.state)) return false
  if (value.state === 'running' || value.state === 'unknown') return isObject(value.result) && Object.keys(value.result).length === 0
  return isObject(value.result) && validScriptPath(value.result.source_path) && validScriptPath(value.result.destination_path)
    && integer(value.result.updated, 1) && /^op_[0-9a-f]{32}$/.test(String(value.result.change_operation_id)) && value.result.commands_rewritten === undefined
}
export async function updateTaskFileReferences(input: TaskFileReferenceUpdate, confirmation: TaskFileReferencePreview, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!validTaskFileReferenceUpdate(input) || !isTaskFileReferenceUpdate(confirmation, input) || Date.parse(confirmation.expires_at) <= Date.now()) throw new ApiError('invalid_request')
  return api.request('tasks/file-references', (value, status): value is Operation => status === 200 && isTaskFileReferenceOperation(value) && value.request_id === reference.request_id, {
    method: 'POST', reference, signal, body: { ...input, confirmation_token: confirmation.confirmation_token },
  })
}
export async function readTaskFileReferenceImpacts(sourcePath: string, destinationPath: string, signal?: AbortSignal): Promise<FileReferencePreview> {
  if (!validScriptPath(sourcePath) || !validScriptPath(destinationPath) || sourcePath === destinationPath
    || sourcePath.startsWith(`${destinationPath}/`) || destinationPath.startsWith(`${sourcePath}/`)) throw new ApiError('invalid_request')
  return (await api.fileRequest('tasks/file-references/preview', (value, status): value is FileReferencePreview => status === 200 && isFileReferencePreview(value), {
    signal, query: { source_path: sourcePath, destination_path: destinationPath },
  })).data
}
export async function readTaskFileReferenceRequest(reference: RequestRef & { operation_id?: string }, signal?: AbortSignal): Promise<Operation> {
  if (!/^[0-9a-f]{32}$/.test(reference.request_id) || reference.operation_id !== undefined && !/^op_[0-9a-f]{32}$/.test(reference.operation_id)) throw new ApiError('invalid_request')
  return api.request(reference.operation_id ? `operations/${reference.operation_id}` : `operations/by-request/${reference.request_id}`,
    (value, status): value is Operation => status === 200 && isTaskFileReferenceOperation(value) && (!reference.operation_id || value.id === reference.operation_id), { signal })
}
export async function readScriptFile(path: string, taskId?: string, signal?: AbortSignal): Promise<ScriptFile> {
  if (taskId ? !isTaskID(taskId) : !validScriptPath(path)) throw new ApiError('invalid_request')
  return (await api.fileRequest(taskId ? `tasks/${taskId}/config-file` : 'scripts/file', (value, status): value is ScriptFile => status === 200 && isScriptFile(value)
    && (taskId ? value.task_id === taskId && integer(value.task_revision, 1) : value.path === path && value.task_id === undefined && value.task_revision === undefined), {
    ...(taskId ? {} : { query: { path } }), signal,
  })).data
}
export function scriptDownloadURL(file: ScriptFile): string {
  if (!isScriptFile(file)) throw new ApiError('invalid_request')
  return `/api/v1/scripts/file/download?${new URLSearchParams({ path: file.path, expected_version: file.version })}`
}
export interface FileChange { file: ScriptFile; content: string }
export interface FileCreate { path: string; content: string }
export interface FileCreatePreview { kind: 'scripts.create'; items: []; effects: { path: string; content_sha256: string; size: number; evidence_checked: false }; intent_hash: string; confirmation_token: string; expires_at: string }
export interface FilePreview { kind: 'scripts.update' | 'tasks.config.update'; items: []; effects: { path: string; expected_version: string; content_sha256: string; evidence_checked: false; task_id?: string; task_revision?: number }; intent_hash: string; confirmation_token: string; expires_at: string }
const token = (value: unknown): value is string => typeof value === 'string' && /^[0-9a-f]{32}\.[0-9a-f]{32,480}$/.test(value)
const kind = (file: ScriptFile) => file.task_id ? 'tasks.config.update' : 'scripts.update'
function validChange(change: FileChange): boolean {
  return isScriptFile(change.file) && change.file.editable && validFileContent(change.content)
    && (change.file.task_id === undefined ? change.file.task_revision === undefined : isTaskID(change.file.task_id) && integer(change.file.task_revision, 1))
}
export async function fileContentSHA256(content: string): Promise<string> {
  if (!validFileContent(content)) throw new ApiError('invalid_request')
  const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(content))
  return Array.from(new Uint8Array(hash), byte => byte.toString(16).padStart(2, '0')).join('')
}
export function isFileCreatePreview(value: unknown, change: FileCreate, hash: string): value is FileCreatePreview {
  return validScriptPath(change.path) && validFileContent(change.content) && version(hash) && isObject(value) && value.kind === 'scripts.create'
    && Array.isArray(value.items) && value.items.length === 0 && isObject(value.effects)
    && Object.keys(value.effects).length === 4 && value.effects.path === change.path && value.effects.content_sha256 === hash
    && value.effects.size === bytes(change.content) && value.effects.evidence_checked === false
    && version(value.intent_hash) && token(value.confirmation_token) && date(value.expires_at)
}
export async function previewFileCreate(change: FileCreate, signal?: AbortSignal): Promise<FileCreatePreview> {
  if (!validScriptPath(change.path) || !validFileContent(change.content)) throw new ApiError('invalid_request')
  const hash = await fileContentSHA256(change.content)
  return api.request('operations/preview', (value, status): value is FileCreatePreview => status === 200 && isFileCreatePreview(value, change, hash), {
    method: 'POST', signal, body: { kind: 'scripts.create', options: { path: change.path, content_sha256: hash, size: bytes(change.content) } },
  })
}
export function isFileCreateOperation(value: unknown): value is Operation {
  if (!isOperation(value) || value.kind !== 'scripts.create' || value.resource_type !== 'file' || value.resource_id !== null
    || !['running', 'unknown', 'succeeded', 'failed'].includes(value.state)) return false
  if (value.state === 'running' || value.state === 'unknown') return isObject(value.result) && Object.keys(value.result).length === 0
  return isObject(value.result) && validScriptPath(value.result.path) && value.result.kind === 'file'
    && Object.keys(value.result).every(key => ['path', 'kind', 'outcome', 'version'].includes(key))
    && (value.state === 'succeeded' ? value.result.outcome === 'applied' && version(value.result.version)
      : value.result.outcome === 'not_applied' && value.result.version === undefined)
}
export async function createScriptFile(change: FileCreate, confirmation: FileCreatePreview, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!isFileCreatePreview(confirmation, change, await fileContentSHA256(change.content)) || Date.parse(confirmation.expires_at) <= Date.now()) throw new ApiError('invalid_request')
  return api.fileRequest('scripts/file', (value, status): value is Operation => isFileCreateOperation(value) && value.request_id === reference.request_id
    && (status === 202 ? ['running', 'unknown'].includes(value.state) : status === 200 && ['succeeded', 'failed'].includes(value.state)
      && isObject(value.result) && value.result.path === change.path), {
    method: 'POST', reference, signal, body: { path: change.path, content: change.content, confirmation_token: confirmation.confirmation_token },
  })
}
export interface DirectoryCreate { path: string }
export interface DirectoryCreatePreview { kind: 'scripts.directory.create'; items: []; effects: { path: string; kind: 'directory'; evidence_checked: false }; intent_hash: string; confirmation_token: string; expires_at: string }
export function isDirectoryCreatePreview(value: unknown, change: DirectoryCreate): value is DirectoryCreatePreview {
  return validScriptPath(change.path) && isObject(value) && value.kind === 'scripts.directory.create'
    && Array.isArray(value.items) && value.items.length === 0 && isObject(value.effects) && Object.keys(value.effects).length === 3
    && value.effects.path === change.path && value.effects.kind === 'directory' && value.effects.evidence_checked === false
    && version(value.intent_hash) && token(value.confirmation_token) && date(value.expires_at)
}
export async function previewDirectoryCreate(change: DirectoryCreate, signal?: AbortSignal): Promise<DirectoryCreatePreview> {
  if (!validScriptPath(change.path)) throw new ApiError('invalid_request')
  return api.request('operations/preview', (value, status): value is DirectoryCreatePreview => status === 200 && isDirectoryCreatePreview(value, change), {
    method: 'POST', signal, body: { kind: 'scripts.directory.create', options: { path: change.path } },
  })
}
export function isDirectoryCreateOperation(value: unknown): value is Operation {
  if (!isOperation(value) || value.kind !== 'scripts.directory.create' || value.resource_type !== 'directory' || value.resource_id !== null
    || !['running', 'unknown', 'succeeded', 'failed'].includes(value.state)) return false
  if (value.state === 'running' || value.state === 'unknown') return isObject(value.result) && Object.keys(value.result).length === 0
  return isObject(value.result) && validScriptPath(value.result.path) && value.result.kind === 'directory'
    && Object.keys(value.result).length === 3 && Object.hasOwn(value.result, 'outcome')
    && (value.state === 'succeeded' ? value.result.outcome === 'applied' : value.result.outcome === 'not_applied')
}
export async function createScriptDirectory(change: DirectoryCreate, confirmation: DirectoryCreatePreview, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!isDirectoryCreatePreview(confirmation, change) || Date.parse(confirmation.expires_at) <= Date.now()) throw new ApiError('invalid_request')
  return api.fileRequest('scripts/directory', (value, status): value is Operation => isDirectoryCreateOperation(value) && value.request_id === reference.request_id
    && (status === 202 ? ['running', 'unknown'].includes(value.state) : status === 200 && ['succeeded', 'failed'].includes(value.state)
      && isObject(value.result) && value.result.path === change.path), {
    method: 'POST', reference, signal, body: { path: change.path, confirmation_token: confirmation.confirmation_token },
  })
}
export function isDirectoryCreateAudit(value: unknown): value is Operation & { result: { operation: Operation; cleanup_pending: boolean } } {
  return isOperation(value) && value.kind === 'operations.reconcile' && value.resource_type === 'operation'
    && isObject(value.result) && isDirectoryCreateOperation(value.result.operation) && value.resource_id === value.result.operation.id
    && typeof value.result.cleanup_pending === 'boolean' && (value.state === 'succeeded'
      ? ['succeeded', 'failed'].includes(value.result.operation.state) : value.state === 'failed'
        && value.code === 'directory_create_unknown' && ['running', 'unknown'].includes(value.result.operation.state))
}
export async function readDirectoryRequest(reference: RequestRef & { operation_id?: string; target?: string }, signal?: AbortSignal): Promise<Operation> {
  if (!/^[0-9a-f]{32}$/.test(reference.request_id) || reference.operation_id !== undefined && !/^op_[0-9a-f]{32}$/.test(reference.operation_id)) throw new ApiError('invalid_request')
  return api.request(reference.operation_id ? `operations/${reference.operation_id}` : `operations/by-request/${reference.request_id}`,
    (value, status): value is Operation => {
      if (status !== 200 || !isOperation(value) || reference.operation_id && value.id !== reference.operation_id) return false
      const pendingAudit = value.kind === 'operations.reconcile' && value.resource_type === 'operation' && ['running', 'unknown'].includes(value.state)
      if (reference.target === 'scripts.directory.create') return isDirectoryCreateOperation(value)
      if (reference.target === 'scripts.directory.create.verify') return isDirectoryCreateAudit(value) || pendingAudit
      return false
    }, { signal })
}
export async function verifyDirectoryCreate(original: Operation, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!isDirectoryCreateOperation(original)) throw new ApiError('invalid_request')
  return api.fileRequest(`operations/${original.id}/reconcile`, (value, status): value is Operation => isOperation(value)
    && value.kind === 'operations.reconcile' && value.request_id === reference.request_id && value.resource_type === 'operation' && value.resource_id === original.id
    && (status === 202 ? ['running', 'unknown'].includes(value.state) : status === 200 && isDirectoryCreateAudit(value)), {
    method: 'POST', reference, signal, body: { expected_version: original.version, action: 'verify' },
  })
}
export function isFilePreview(value: unknown, change: FileChange, hash: string): value is FilePreview {
  if (!validChange(change) || !version(hash) || !isObject(value) || value.kind !== kind(change.file) || !Array.isArray(value.items) || value.items.length
    || !isObject(value.effects) || !version(value.intent_hash) || !token(value.confirmation_token) || !date(value.expires_at)) return false
  const effects = value.effects
  return effects.path === change.file.path && effects.expected_version === change.file.version && effects.content_sha256 === hash && effects.evidence_checked === false
    && (change.file.task_id ? effects.task_id === change.file.task_id && effects.task_revision === change.file.task_revision : effects.task_id === undefined && effects.task_revision === undefined)
}
export async function previewFileChange(change: FileChange, signal?: AbortSignal): Promise<FilePreview> {
  if (!validChange(change)) throw new ApiError('invalid_request')
  const hash = await fileContentSHA256(change.content)
  const file = change.file
  return api.request('operations/preview', (value, status): value is FilePreview => status === 200 && isFilePreview(value, change, hash), { method: 'POST', signal,
    body: { kind: kind(file), versions: { file: file.version }, ...(file.task_id ? { targets: [file.task_id], revisions: { [file.task_id]: file.task_revision } } : {}),
      options: { content_sha256: hash, ...(file.task_id ? {} : { path: file.path }) } },
  })
}
export function isFileOperation(value: unknown): value is Operation {
  if (isFileCreateOperation(value)) return true
  if (!(isOperation(value) && (value.kind === 'scripts.update' && value.resource_type === 'file' && value.resource_id === null
    || value.kind === 'tasks.config.update' && value.resource_type === 'task' && isTaskID(value.resource_id))
    && ['running', 'unknown', 'succeeded', 'failed'].includes(value.state))) return false
  if (value.state === 'running' || value.state === 'unknown') return true
  return isObject(value.result) && validScriptPath(value.result.path) && version(value.result.before_version)
    && (value.state === 'succeeded' ? value.result.outcome === 'applied' && version(value.result.after_version) : value.result.outcome === 'not_applied')
    && (value.kind === 'tasks.config.update' ? value.result.task_id === value.resource_id && integer(value.result.task_revision, 1) : value.result.task_id === undefined && value.result.task_revision === undefined)
}
export async function writeFileChange(change: FileChange, confirmation: FilePreview, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!validChange(change) || !isFilePreview(confirmation, change, await fileContentSHA256(change.content)) || Date.parse(confirmation.expires_at) <= Date.now()) throw new ApiError('invalid_request')
  const file = change.file
  return api.fileRequest(file.task_id ? `tasks/${file.task_id}/config-file` : 'scripts/file', (value, status): value is Operation => isFileOperation(value)
    && value.request_id === reference.request_id && value.kind === kind(file) && (file.task_id ? value.resource_id === file.task_id : value.resource_id === null)
    && (status === 202 ? ['running', 'unknown'].includes(value.state) : status === 200 && ['succeeded', 'failed'].includes(value.state)
      && isObject(value.result) && value.result.path === file.path && value.result.before_version === file.version
      && (value.state === 'succeeded' ? value.result.outcome === 'applied' && version(value.result.after_version) : value.result.outcome === 'not_applied')
      && (file.task_id ? value.result.task_id === file.task_id && value.result.task_revision === file.task_revision : value.result.task_id === undefined)), {
    method: 'PUT', reference, signal, body: { content: change.content, expected_version: file.version, confirmation_token: confirmation.confirmation_token,
      ...(file.task_id ? { task_revision: file.task_revision } : { path: file.path }) },
  })
}
export function isFileAudit(value: unknown): value is Operation & { result: { operation: Operation; cleanup_pending: boolean } } {
  return isOperation(value) && value.kind === 'operations.reconcile' && value.resource_type === 'operation'
    && isObject(value.result) && isFileOperation(value.result.operation) && value.resource_id === value.result.operation.id && typeof value.result.cleanup_pending === 'boolean'
    && (value.state === 'succeeded' ? ['succeeded', 'failed'].includes(value.result.operation.state) : value.state === 'failed'
      && value.code === (value.result.operation.kind === 'scripts.create' ? 'file_create_unknown' : 'file_update_unknown') && ['running', 'unknown'].includes(value.result.operation.state))
}
export async function readFileRequest(ref: RequestRef & { operation_id?: string }, signal?: AbortSignal): Promise<Operation> {
  if (!/^[0-9a-f]{32}$/.test(ref.request_id) || ref.operation_id !== undefined && !/^op_[0-9a-f]{32}$/.test(ref.operation_id)) throw new ApiError('invalid_request')
  return api.request(ref.operation_id ? `operations/${ref.operation_id}` : `operations/by-request/${ref.request_id}`,
    (value, status): value is Operation => status === 200 && (isFileOperation(value) || isFileAudit(value)) && (!ref.operation_id || value.id === ref.operation_id), { signal })
}
export async function verifyFileOperation(original: Operation, reference: RequestRef, signal?: AbortSignal): Promise<FileResponse<Operation>> {
  if (!isFileOperation(original)) throw new ApiError('invalid_request')
  return api.fileRequest(`operations/${original.id}/reconcile`, (value, status): value is Operation => isOperation(value) && value.kind === 'operations.reconcile'
    && value.request_id === reference.request_id && value.resource_type === 'operation' && value.resource_id === original.id
    && (status === 202 ? ['running', 'unknown'].includes(value.state) : status === 200 && isFileAudit(value)), {
    method: 'POST', reference, signal, body: { expected_version: original.version, action: 'verify' },
  })
}

export function parseScriptsSearch(search: string): { path: string; file: string; q: string; page: number } {
  if (search === '?') throw new ApiError('invalid_request')
  try { decodeURIComponent(search) } catch { throw new ApiError('invalid_request') }
  const params = new URLSearchParams(search)
  const entries = [...params.entries()]
  const path = params.get('path') ?? ''
  const file = params.get('file') ?? ''
  const q = params.get('q') ?? ''
  const page = params.get('page') ?? '1'
  if (new Set(entries.map(([key]) => key)).size !== entries.length || entries.some(([key]) => !['path', 'file', 'q', 'page'].includes(key))
    || !validScriptPath(path, true) || !validScriptPath(file, true) || file && file.split('/').slice(0, -1).join('/') !== path
    || bytes(q) > 200 || !scalar(q) || controls.test(q) || !/^[1-9]\d{0,6}$/.test(page) || Number(page) > 1000000) throw new ApiError('invalid_request')
  return { path, file, q, page: Number(page) }
}
