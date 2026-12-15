import { api, ApiError } from './api'
import { isOperation, type Operation } from './models'
import type { Run, RunSource } from './runs'

const runIdPattern = /^run_[a-f0-9]{32}$/
const sourceKinds: Record<RunSource, string> = {
  manual: 'tasks.run',
  cron: 'tasks.cron',
  retry: 'tasks.retry',
  debug: 'scripts.debug',
}

export type OriginalOperationRun = Pick<Run, 'id' | 'source'>

export async function getRunOriginalOperation(run: OriginalOperationRun, signal?: AbortSignal): Promise<Operation> {
  const kind = Object.hasOwn(sourceKinds, run.source) ? sourceKinds[run.source] : null
  if (!runIdPattern.test(run.id) || kind === null) throw new ApiError('invalid_request')
  return api.request(`runs/${run.id}/operation`, (value, status): value is Operation =>
    status === 200 && isOperation(value) && value.resource_type === 'run'
      && value.resource_id === run.id && value.kind === kind, { signal })
}
