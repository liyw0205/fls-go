import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createTaskDraft, draftKey, draftRevision, draftSchema, listTaskDrafts, maxTaskDrafts, readTaskDraft, saveTaskDraft, TaskDraftError, type TaskDraft } from '../../../web/src/task-drafts'
import type { TaskDraftFields } from '../../../web/src/models'
import { taskFixture } from '../fixtures/task-fixture'

const instance = 'instance-1'
const task = taskFixture()
const fields: TaskDraftFields = { name: '任务', remark: '备注\n第二行', cron: '', config_path: null, enabled: true, pinned: false }
const fresh = () => createTaskDraft(task.id, task, fields)
const newDraft = (value = fields) => createTaskDraft('new', null, value)

beforeEach(() => localStorage.clear())
afterEach(() => { vi.restoreAllMocks(); localStorage.clear() })

it('stores only the allowlisted draft fields and never command, env or tokens', () => {
  saveTaskDraft(instance, 'admin', fresh())
  const raw = localStorage.getItem(draftKey(instance, 'admin', task.id))!
  const stored = JSON.parse(raw) as Record<string, unknown>
  expect(Object.keys(stored).sort()).toEqual(['fields', 'revision', 'schema', 'source_revision', 'target', 'task_id', 'updated_at'])
  expect(Object.keys(stored.fields as object).sort()).toEqual(['config_path', 'cron', 'enabled', 'name', 'pinned', 'remark'])
  expect(raw).not.toContain('echo one')
  expect(raw).not.toContain('SECRET')
  expect(raw).not.toContain('csrf')
  expect(raw).not.toContain('idempotency')
})

it('persists bounded incomplete drafts including empty name and partial config path', () => {
  saveTaskDraft(instance, 'admin', newDraft({ ...fields, name: '', config_path: 'configs/partial' }))
  expect(readTaskDraft(instance, 'admin', 'new')).toMatchObject({ fields: { name: '', config_path: 'configs/partial' }, source_revision: null })
  saveTaskDraft(instance, 'admin', newDraft({ ...fields, config_path: '/incomplete/absolute' }))
  expect(readTaskDraft(instance, 'admin', 'new')?.fields.config_path).toBe('/incomplete/absolute')
  const wideFields = { ...fields, config_path: null, name: 'a', remark: '汉'.repeat(666) }
  saveTaskDraft(instance, 'admin', newDraft(wideFields))
  expect(readTaskDraft(instance, 'admin', 'new')?.fields.remark).toHaveLength(666)
  const tooWide = { ...wideFields, remark: '汉'.repeat(667) }
  expect(() => saveTaskDraft(instance, 'admin', newDraft(tooWide))).toThrow(TaskDraftError)
  expect(() => saveTaskDraft(instance, 'admin', newDraft({ ...fields, name: 'bad\u0000name' }))).toThrow(TaskDraftError)
  expect(() => createTaskDraft('new', null, tooWide)).toThrow(TaskDraftError)
  expect(() => createTaskDraft('new', null, { ...fields, name: 'bad\u0000name' })).toThrow(TaskDraftError)
})

it('isolates drafts by instance, subject and target', () => {
  saveTaskDraft(instance, 'admin', fresh())
  saveTaskDraft(instance, 'other', newDraft())
  saveTaskDraft('instance-2', 'admin', fresh())
  expect(readTaskDraft(instance, 'admin', task.id)?.fields.name).toBe('任务')
  expect(readTaskDraft(instance, 'admin', 'new')).toBeNull()
  expect(readTaskDraft(instance, 'other', task.id)).toBeNull()
  expect(readTaskDraft('instance-2', 'admin', task.id)).not.toBeNull()
  expect(listTaskDrafts(instance, 'admin').map(item => item.target)).toEqual([task.id])
  expect(() => draftKey('bad/instance', 'admin', 'new')).toThrow(TaskDraftError)
  expect(() => createTaskDraft(task.id, null, fields)).toThrow(TaskDraftError)
  expect(() => createTaskDraft(task.id, taskFixture({ id: `task_${'b'.repeat(32)}` }), fields)).toThrow(TaskDraftError)
})

it('rejects corrupt, oversized, foreign-schema and extra-field drafts', () => {
  const key = draftKey(instance, 'admin', task.id)
  localStorage.setItem(key, '{private')
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'corrupt' }))
  localStorage.setItem(key, JSON.stringify({ ...fresh(), schema: 'other' }))
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'corrupt' }))
  localStorage.setItem(key, JSON.stringify({ ...fresh(), fields: { ...fields, command: 'secret' } }))
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'corrupt' }))
  localStorage.setItem(key, JSON.stringify({ ...fresh(), extra: 'secret' }))
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'corrupt' }))
  localStorage.setItem(key, 'x'.repeat(8 * 1024 + 1))
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'corrupt' }))
  localStorage.setItem(key, JSON.stringify({ ...fresh(), revision: draftRevision + 1 }))
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'corrupt' }))
})

it('migrates an existing v1 draft in memory and preserves its safe fields', () => {
  const legacy = fresh() as unknown as Record<string, unknown>
  legacy.revision = 1
  legacy.fields = { name: fields.name, remark: fields.remark, config_path: fields.config_path, enabled: fields.enabled, pinned: fields.pinned }
  localStorage.setItem(draftKey(instance, 'admin', task.id), JSON.stringify(legacy))
  expect(readTaskDraft(instance, 'admin', task.id)).toMatchObject({ revision: draftRevision, fields: { ...fields, cron: '' } })
})

it('reports capacity and storage failures without overwriting an existing draft', () => {
  const key = draftKey(instance, 'admin', task.id)
  const original = JSON.stringify(fresh())
  localStorage.setItem(key, original)
  const draft = fresh()
  draft.fields.remark = '\u0001'.repeat(2000)
  expect(() => saveTaskDraft(instance, 'admin', draft)).toThrow(expect.objectContaining({ kind: 'capacity' }))
  expect(localStorage.getItem(key)).toBe(original)
  expect(draft.fields.remark).toHaveLength(2000)
  expect(() => createTaskDraft(task.id, task, { ...fields, name: '汉'.repeat(200) })).toThrow(expect.objectContaining({ kind: 'invalid' }))
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota') })
  expect(() => saveTaskDraft(instance, 'admin', fresh())).toThrow(expect.objectContaining({ kind: 'storage' }))
  vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('denied') })
  expect(() => readTaskDraft(instance, 'admin', task.id)).toThrow(expect.objectContaining({ kind: 'storage' }))
})

it('lists only valid drafts in the scope and skips corrupted siblings', () => {
  saveTaskDraft(instance, 'admin', newDraft({ ...fields, name: '一' }))
  saveTaskDraft(instance, 'admin', fresh())
  localStorage.setItem(draftKey(instance, 'admin', `task_${'f'.repeat(32)}`), 'broken')
  const list = listTaskDrafts(instance, 'admin')
  expect(list.map(item => item.target).sort()).toEqual([task.id, 'new'].sort())
  expect(list.every(item => item.schema === draftSchema)).toBe(true)
})

it('returns a defensive copy so callers cannot mutate persisted state', () => {
  saveTaskDraft(instance, 'admin', fresh())
  const first = readTaskDraft(instance, 'admin', task.id) as TaskDraft
  first.fields.name = 'changed'
  expect(readTaskDraft(instance, 'admin', task.id)?.fields.name).toBe('任务')
})

it('bounds the number of drafts without evicting existing data', () => {
  for (let index = 0; index < maxTaskDrafts; index++) {
    const source = taskFixture({ id: `task_${index.toString(16).padStart(32, '0')}` })
    saveTaskDraft(instance, 'admin', createTaskDraft(source.id, source, fields))
  }
  expect(() => saveTaskDraft(instance, 'admin', newDraft())).toThrow(expect.objectContaining({ kind: 'capacity' }))
  expect(listTaskDrafts(instance, 'admin')).toHaveLength(maxTaskDrafts)
})
