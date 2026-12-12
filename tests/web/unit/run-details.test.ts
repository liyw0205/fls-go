import { afterEach, expect, it, vi } from 'vitest'
import { api } from '../../../web/src/api'
import { getRunOriginalOperation } from '../../../web/src/run-details'
import { operationFixture } from '../fixtures/operation-fixture'
import { runFixture, runId } from '../fixtures/run-fixture'

afterEach(() => { vi.unstubAllGlobals(); api.csrf = null })

it.each([
  ['manual', 'tasks.run'],
  ['cron', 'tasks.cron'],
  ['retry', 'tasks.retry'],
] as const)('reads only the original %s receipt binding', async (source, kind) => {
  const receipt = operationFixture({ kind, resource_type: 'run', resource_id: runId })
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, data: receipt }))
  vi.stubGlobal('fetch', fetcher)
  expect(await getRunOriginalOperation(runFixture({ source }))).toEqual(receipt)
  expect(String(fetcher.mock.calls[0]![0])).toBe(`/api/v1/runs/${runId}/operation`)
  expect(fetcher.mock.calls[0]![1].method).toBe('GET')
  expect(fetcher.mock.calls[0]![1].body).toBeUndefined()
})

it.each([
  operationFixture({ kind: 'tasks.stop', resource_type: 'run', resource_id: runId }),
  operationFixture({ kind: 'tasks.run', resource_type: 'run', resource_id: `run_${'a'.repeat(32)}` }),
  operationFixture({ kind: 'tasks.run', resource_type: 'task', resource_id: runId }),
  { ...operationFixture({ resource_type: 'run', resource_id: runId }), extra: true },
])('rejects a response that is not the exact original binding', async receipt => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ ok: true, data: receipt })))
  await expect(getRunOriginalOperation(runFixture())).rejects.toMatchObject({ kind: 'read_error' })
})

it('rejects malformed Run identities and sources without issuing a request', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  await expect(getRunOriginalOperation({ id: 'run_invalid', source: 'manual' })).rejects.toMatchObject({ kind: 'invalid_request' })
  await expect(getRunOriginalOperation({ id: runId, source: 'unknown' as 'manual' })).rejects.toMatchObject({ kind: 'invalid_request' })
  expect(fetcher).not.toHaveBeenCalled()
})
