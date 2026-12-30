import { describe, expect, it } from 'vitest'
import {
  addTaskSelection, removeTaskSelection, syncTaskSelectionWithPage,
  taskBulkSelectionLimit, taskFilterKey, toggleTaskSelection, type TaskSelection,
} from '../../../web/src/task-selection'
import type { TaskQuery } from '../../../web/src/models'
import { taskFixture } from '../fixtures/task-fixture'

const taskAt = (index: number, revision = 1) => taskFixture({ id: `task_${String(index).padStart(32, '0')}`, revision })

describe('task selection', () => {
  it('toggles a single task and reports identity for no-op changes', () => {
    const start: TaskSelection = new Map()
    const first = toggleTaskSelection(start, taskAt(1), true)
    expect([...first.keys()]).toEqual([taskAt(1).id])
    expect(toggleTaskSelection(first, taskAt(1), true)).toBe(first)
    const undone = toggleTaskSelection(first, taskAt(1), false)
    expect(undone.size).toBe(0)
    expect(toggleTaskSelection(start, taskAt(1), false)).toBe(start)
  })

  it('caps the selection at the bulk API limit without dropping earlier picks', () => {
    let selection: TaskSelection = new Map()
    for (let index = 0; index < taskBulkSelectionLimit + 5; index += 1) {
      selection = toggleTaskSelection(selection, taskAt(index), true)
    }
    expect(selection.size).toBe(taskBulkSelectionLimit)
    expect(selection.has(taskAt(0).id)).toBe(true)
    expect(selection.has(taskAt(taskBulkSelectionLimit).id)).toBe(false)
    // A rejected add leaves the previous map untouched, so callers can reuse it.
    expect(toggleTaskSelection(selection, taskAt(1), false).size).toBe(taskBulkSelectionLimit - 1)
  })

  it('merges pages or filtered results in order and stops at the limit', () => {
    const base = addTaskSelection(new Map(), [taskAt(1), taskAt(2)])
    const merged = addTaskSelection(base, [taskAt(2), taskAt(3)])
    expect([...merged.keys()].map(id => id.slice(-1))).toEqual(['1', '2', '3'])
    expect(merged).not.toBe(base)
    expect(addTaskSelection(base, [])).toBe(base)
    const many = Array.from({ length: taskBulkSelectionLimit }, (_, index) => taskAt(index + 100))
    const capped = addTaskSelection(base, many)
    expect(capped.size).toBe(taskBulkSelectionLimit)
    expect(capped.has(taskAt(100).id)).toBe(true)
    // The two preselected tasks consume quota, so only 98 of the fresh batch fit.
    expect(capped.has(taskAt(100 + taskBulkSelectionLimit - 3).id)).toBe(true)
    expect(capped.has(taskAt(100 + taskBulkSelectionLimit - 2).id)).toBe(false)
    expect(addTaskSelection(capped, many)).toBe(capped)
  })

  it('removes only listed ids', () => {
    const base = addTaskSelection(new Map(), [taskAt(1), taskAt(2), taskAt(3)])
    expect(removeTaskSelection(base, [taskAt(2).id, 'task_' + 'f'.repeat(32)])).not.toBe(base)
    expect([...removeTaskSelection(base, [taskAt(2).id]).keys()]).toEqual([taskAt(1).id, taskAt(3).id])
    expect(removeTaskSelection(base, [])).toBe(base)
  })

  it('re-syncs revisions for selected rows appearing on a page only', () => {
    const base = new Map([[taskAt(1).id, taskAt(1, 4)], [taskAt(2).id, taskAt(2, 2)]])
    const refreshed = syncTaskSelectionWithPage(base, [taskAt(1, 7), taskAt(3, 1)])
    expect(refreshed.get(taskAt(1).id)?.revision).toBe(7)
    expect(refreshed.get(taskAt(2).id)?.revision).toBe(2)
    expect(refreshed.has(taskAt(3).id)).toBe(false)
    expect(syncTaskSelectionWithPage(base, [taskAt(1, 4)])).toBe(base)
  })

  it('derives the filter identity from everything except the page', () => {
    const query: TaskQuery = { q: 'sync', enabled: 'true', collectionId: '', page: 1, pageSize: 20 }
    expect(taskFilterKey(query)).toBe(taskFilterKey({ ...query, page: 9 }))
    expect(taskFilterKey(query)).not.toBe(taskFilterKey({ ...query, q: '' }))
    expect(taskFilterKey(query)).not.toBe(taskFilterKey({ ...query, enabled: 'false' }))
    expect(taskFilterKey(query)).not.toBe(taskFilterKey({ ...query, collectionId: 'c'.repeat(32) }))
  })
})
