import type { Run } from '../../../web/src/runs'

export const runId = `run_${'b'.repeat(32)}`
export const timestamp = '2026-12-12T00:00:00Z'

export function runFixture(overrides: Partial<Run> = {}): Run {
  return {
    id: runId,
    task_id: `task_${'a'.repeat(32)}`,
    task_name: '每日同步',
    command: 'echo one\necho two',
    source: 'manual',
    status: 'running',
    retry_attempt: 0,
    max_retries: 0,
    timeout_seconds: 1800,
    delay_seconds: 0,
    retry_interval_seconds: 30,
    retry_of: null,
    retry_run_id: null,
    scheduled_at: null,
    scheduled_virtual_at: null,
    start_at: timestamp,
    end_at: null,
    duration_seconds: null,
    return_code: null,
    log_id: null,
    message: '',
    stop_requested: false,
    stop_reason: '',
    slot_released: false,
    created_at: timestamp,
    ...overrides,
  }
}
