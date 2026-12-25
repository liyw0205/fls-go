import type { RequestRef } from '../../../web/src/api'
import type { Task } from '../../../web/src/models'

const date = '2099-01-01T00:00:00Z'
export function taskFixture(overrides: Partial<Task> = {}): Task {
  return {
    id: `task_${'a'.repeat(32)}`, name: '每日同步', remark: '第一行\n第二行', command: 'echo one\necho two', cron: '', config_path: 'configs/main.toml',
    collection_id: null, proxy_id: null, enabled: true, pinned: false, env_set: {}, notify: { mode: 'none', ids: [] },
    random_delay: { mode: 'none', seconds: 0 }, retry: { attempts: 0, interval_seconds: 60 }, run_count: 0, revision: 1,
    created_at: date, updated_at: date, last_run_at: null, last_run_status: null, last_run_log_id: null, ...overrides,
  }
}

export function receiptFixture(reference: RequestRef, task = taskFixture(), overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: `op_${'d'.repeat(32)}`, request_id: reference.request_id, kind: 'tasks.create', resource_type: 'task', resource_id: task.id,
    intent_hash: 'e'.repeat(64), state: 'succeeded', code: '', message: '', version: 'f'.repeat(64), created_at: date, updated_at: date, events: [],
    result: { task, saved: true, scheduler_apply: { state: 'not_available', code: 'scheduler_pending' } }, ...overrides,
  }
}
