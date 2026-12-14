import type { FileChange, FileCreate, FileCreatePreview, FilePreview, ScriptFile, ScriptTree } from '../../../web/src/scripts'
import { fileContentSHA256, scriptBreadcrumbs } from '../../../web/src/scripts'
import { operationFixture } from './operation-fixture'

export const fileVersion = '1'.repeat(64)
export const fileTaskId = `task_${'8'.repeat(32)}`
export function fileFixture(patch: Partial<ScriptFile> = {}): ScriptFile {
  return { path: 'example/config.json', name: 'config.json', kind: 'file', size: 3, modified_at: '2026-12-13T00:00:00Z', version: fileVersion,
    editable: true, content: '{}\n', references: { config_tasks: 1 }, reference_scope: 'config_path', ...patch }
}
export function treeFixture(patch: Partial<ScriptTree> = {}): ScriptTree {
  const path = patch.path ?? 'example'
  return { path, breadcrumbs: scriptBreadcrumbs(path), version: fileVersion, items: [fileFixture()], page: 1, page_size: 20, total: 1, ...patch }
}
export async function previewFixture(change: FileChange): Promise<FilePreview> {
  return { kind: change.file.task_id ? 'tasks.config.update' : 'scripts.update', items: [],
    effects: { path: change.file.path, expected_version: change.file.version, content_sha256: await fileContentSHA256(change.content), evidence_checked: false,
      ...(change.file.task_id ? { task_id: change.file.task_id, task_revision: change.file.task_revision } : {}) },
    intent_hash: '2'.repeat(64), confirmation_token: `${'3'.repeat(32)}.${'4'.repeat(64)}`, expires_at: new Date(Date.now() + 120000).toISOString() }
}
export async function createPreviewFixture(change: FileCreate): Promise<FileCreatePreview> {
  return { kind: 'scripts.create', items: [], effects: { path: change.path, content_sha256: await fileContentSHA256(change.content),
    size: new TextEncoder().encode(change.content).byteLength, evidence_checked: false }, intent_hash: '2'.repeat(64),
    confirmation_token: `${'3'.repeat(32)}.${'4'.repeat(64)}`, expires_at: new Date(Date.now() + 120000).toISOString() }
}
export function createOperation(state: 'succeeded' | 'failed' | 'unknown' = 'succeeded', patch: Parameters<typeof operationFixture>[0] = {}) {
  return operationFixture({ kind: 'scripts.create', resource_type: 'file', resource_id: null, state,
    result: state === 'unknown' ? {} : { path: 'example/new.py', kind: 'file', outcome: state === 'succeeded' ? 'applied' : 'not_applied',
      ...(state === 'succeeded' ? { version: '5'.repeat(64) } : {}) }, ...patch })
}
export function fileOperation(state: 'succeeded' | 'failed' | 'unknown' = 'succeeded', patch: Parameters<typeof operationFixture>[0] = {}) {
  const file = fileFixture()
  return operationFixture({ kind: 'scripts.update', resource_type: 'file', resource_id: null, state,
    result: state === 'unknown' ? null : { path: file.path, before_version: file.version, outcome: state === 'succeeded' ? 'applied' : 'not_applied',
      ...(state === 'succeeded' ? { after_version: '5'.repeat(64) } : {}) }, ...patch })
}
