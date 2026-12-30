import type { Task, TaskQuery } from './models'

// The tasks.bulk API accepts at most 100 targets per operation (task-bulk.ts
// validTaskBulkTargets), so the frontend selection set is capped identically.
export const taskBulkSelectionLimit = 100

// Insertion-ordered id → task snapshot; the snapshot carries the revision the
// preview will pin, refreshed rows re-sync it.
export type TaskSelection = Map<string, Task>

export function taskFilterKey(query: TaskQuery): string {
  return `${query.q}\u0000${query.enabled}\u0000${query.collectionId}`
}

export function toggleTaskSelection(current: TaskSelection, task: Task, checked: boolean): TaskSelection {
  if (current.has(task.id)) {
    if (!checked) {
      const next = new Map(current)
      next.delete(task.id)
      return next
    }
    return current
  }
  if (!checked || current.size >= taskBulkSelectionLimit) return current
  return new Map(current).set(task.id, task)
}

export function addTaskSelection(current: TaskSelection, tasks: Task[]): TaskSelection {
  let next = current
  for (const task of tasks) {
    if (next.has(task.id) || next.size >= taskBulkSelectionLimit) continue
    if (next === current) next = new Map(current)
    next.set(task.id, task)
  }
  return next
}

export function removeTaskSelection(current: TaskSelection, ids: Iterable<string>): TaskSelection {
  let next = current
  for (const id of ids) {
    if (!next.has(id)) continue
    if (next === current) next = new Map(current)
    next.delete(id)
  }
  return next
}

// Refreshed pages carry newer revisions for still-listed tasks; only entries
// already selected across pages are re-synced, nothing is added or dropped.
export function syncTaskSelectionWithPage(current: TaskSelection, pageTasks: Task[]): TaskSelection {
  let next = current
  for (const task of pageTasks) {
    const stored = next.get(task.id)
    if (!stored || stored.revision === task.revision) continue
    if (next === current) next = new Map(current)
    next.set(task.id, task)
  }
  return next
}
