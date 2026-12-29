import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia } from 'pinia'
import { api } from '../../../../web/src/api'
import { listReferences, saveReference } from '../../../../web/src/references'
import { useSessionStore } from '../../../../web/src/session'
import { jobFixture, jobId, operationFixture, operationId, requestId } from '../../fixtures/operation-fixture'
import OperationPanel from '../../../../web/src/components/OperationPanel.vue'

const apps: App[] = []
function mountPanel(props: { requestId?: string; operationId?: string; recordReference?: boolean; jobLog?: boolean } = { requestId }) {
  const root = document.createElement('div')
  document.body.append(root)
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.instanceId = 'test-instance'
  session.session = { subject: 'admin', verification: 'not_configured', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  api.csrf = session.session.csrf_token
  const app = createApp(OperationPanel, props)
  app.use(pinia).mount(root)
  apps.push(app)
  return { app, root, session }
}
const envelope = (data: unknown, status = 200, id?: string) => Response.json({ ok: true, data, ...(id ? { request_id: id } : {}) }, { status })
const button = (label: string, root: ParentNode = document) => Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find(item => item.textContent?.includes(label))!

beforeEach(() => { localStorage.clear(); api.csrf = null })
afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  vi.unstubAllGlobals()
})

it.each(['accepted', 'running', 'succeeded', 'failed', 'partial', 'unknown', 'cancelled'] as const)('reads and distinguishes %s receipts without a mutation', async state => {
  const fetcher = vi.fn().mockResolvedValue(envelope(operationFixture({ state })))
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  await vi.waitFor(() => expect(view.root.querySelector('[data-state]')?.getAttribute('data-state')).toBe(state))
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/operations/by-request/${requestId}`)
  expect(fetcher.mock.calls.every(call => call[1].method === 'GET')).toBe(true)
})

it.each([undefined, false])('resolves an alias request and respects recordReference=%s for existing ID references', async recordReference => {
  saveReference('test-instance', 'admin', { request_id: requestId, idempotency_key: '2'.repeat(32), status: 'unknown' })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(envelope(operationFixture({ request_id: '3'.repeat(32), result: { token: 'MUST_NOT_RENDER', total: 3 }, message: 'MUST_NOT_RENDER' }))))
  const view = mountPanel({ requestId, ...(recordReference === undefined ? {} : { recordReference }) })
  await vi.waitFor(() => expect(view.root.textContent).toContain(operationId))
  expect(view.root.textContent).not.toContain('MUST_NOT_RENDER')
  expect(listReferences('test-instance', 'admin')[0]).toEqual(recordReference === false
    ? { request_id: requestId, idempotency_key: '2'.repeat(32), status: 'unknown' }
    : { request_id: requestId, idempotency_key: '2'.repeat(32), operation_id: operationId, status: 'succeeded' })
})

it('rejects malformed identities before fetching', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel({ operationId: 'op_bad/../tasks' })
  await nextTick()
  expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('填写内容有误')
  expect(fetcher).not.toHaveBeenCalled()
})

it('does not associate a job from another original operation', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(envelope(operationFixture({ state: 'unknown', result: { job_id: jobId } }))).mockResolvedValueOnce(envelope(jobFixture({ status: 'unknown', operation_id: `op_${'9'.repeat(32)}` }))))
  const view = mountPanel()
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(view.root.textContent).not.toContain('关联后台任务')
  expect(button('确认批量操作结果', view.root)).toBeUndefined()
})

it('reads a cancellation receipt and identifies the original job owner', async () => {
  const cancellationId = `op_${'4'.repeat(32)}`
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(envelope(operationFixture({ id: cancellationId, kind: 'jobs.cancel', resource_type: 'job', resource_id: jobId, result: { job_id: jobId, cancel_requested: true } }))).mockResolvedValueOnce(envelope(jobFixture({ status: 'running', cancel_requested: true }))))
  const view = mountPanel({ operationId: cancellationId })
  await vi.waitFor(() => expect(view.root.textContent).toContain('已请求取消'))
  expect(view.root.querySelector('[role="alert"]')).toBeNull()
  expect(button('查看操作记录', view.root)).toBeDefined()
})

it('loads the retained dependency log for a cancelled install job', async () => {
  const fetcher = vi.fn().mockImplementation((path: string) => {
    if (path.includes('/dependencies/jobs/')) return envelope({ job_id: jobId, status: 'cancelled', text: 'cancel output', truncated: false })
    if (path.includes('/jobs/')) return envelope(jobFixture({ kind: 'dependencies.install', status: 'cancelled', resource_type: 'python_package', resource_id: 'sample' }))
    return envelope(operationFixture({ kind: 'dependencies.install', resource_type: 'python_package', resource_id: jobId, result: { job_id: jobId } }))
  })
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel({ requestId, jobLog: true })
  await vi.waitFor(() => expect(view.root.textContent).toContain('cancel output'))
  expect(fetcher.mock.calls.some(call => String(call[0]).includes(`/api/v1/dependencies/jobs/${jobId}/log`))).toBe(true)
})

it('renders validated per-task receipts from a completed bulk job', async () => {
  const itemRequestId = '7'.repeat(32)
  const result = { items: [{ id: `task_${'8'.repeat(32)}`, state: 'failed', request_id: itemRequestId, code: 'stale_revision' }], total: 1, applied: 0, failed: 1, cancelled: false, unprocessed: 0 }
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(envelope(operationFixture({ state: 'partial', resource_type: 'task_batch', resource_id: jobId, result: { job_id: jobId } }))).mockResolvedValueOnce(envelope(jobFixture({ status: 'partial', resource_type: 'task_batch', result }))))
  const view = mountPanel()
  await vi.waitFor(() => expect(view.root.textContent).toContain('逐项结果'))
  expect(view.root.textContent).toContain('失败 · stale_revision')
  expect(view.root.textContent).toContain(`task_${'8'.repeat(32)}`)
  expect(button('查看该项记录', view.root)).toBeDefined()
})

it('renders an unapplied item after the original bulk transaction is reconciled', async () => {
  const result = { items: [{ id: `task_${'8'.repeat(32)}`, state: 'failed', request_id: '7'.repeat(32), code: 'not_applied' }], total: 1, applied: 0, failed: 1, cancelled: false, unprocessed: 0 }
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(envelope(operationFixture({ state: 'failed', resource_type: 'task_batch', resource_id: jobId, result: { job_id: jobId } }))).mockResolvedValueOnce(envelope(jobFixture({ status: 'failed', resource_type: 'task_batch', result }))))
  const view = mountPanel()
  await vi.waitFor(() => expect(view.root.textContent).toContain('失败 · not_applied'))
  expect(button('查看该项记录', view.root)).toBeDefined()
})

it('saves a fresh reference before reconcile, sends current version, and retains unknown after a lost response without retry', async () => {
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'POST') {
      const refs = listReferences('test-instance', 'admin')
      expect(refs).toHaveLength(1)
      const headers = options.headers as Headers
      expect(refs[0]!.request_id).toBe(headers.get('X-Request-ID'))
      expect(refs[0]!.request_id).not.toBe(requestId)
      expect(refs[0]!.idempotency_key).not.toBe('a'.repeat(32))
      expect(JSON.parse(options.body as string)).toEqual({ expected_version: 'e'.repeat(64), action: 'verify' })
      expect(Object.keys(refs[0]!).sort()).toEqual(['idempotency_key', 'request_id', 'status', 'target'])
      throw new Error('secret remote transport error')
    }
    return envelope(path.includes('/jobs/') ? jobFixture({ status: 'unknown' }) : operationFixture({ state: 'unknown', result: { job_id: jobId } }))
  })
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  await vi.waitFor(() => expect(button('确认批量操作结果', view.root)?.disabled).toBe(false))
  button('确认批量操作结果', view.root).click()
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('请先查看操作记录，不要重复提交'))
  expect(fetcher.mock.calls.filter(call => call[1].method === 'POST')).toHaveLength(1)
  expect(listReferences('test-instance', 'admin')[0]!.status).toBe('unknown')
  expect(button('确认批量操作结果', view.root).disabled).toBe(true)
  expect(button('查看这次操作', view.root).disabled).toBe(false)
  expect(view.root.textContent).not.toContain('secret remote')
})

it('blocks a mutation when the reference cannot be persisted', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(envelope(operationFixture({ state: 'unknown', result: { job_id: jobId } }))).mockResolvedValueOnce(envelope(jobFixture({ status: 'unknown' })))
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  await vi.waitFor(() => expect(button('确认批量操作结果', view.root)?.disabled).toBe(false))
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('unavailable') })
  button('确认批量操作结果', view.root).click()
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('无法保存'))
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('requires explicit confirmation to cancel, uses job version, then re-reads the original receipt and job', async () => {
  const fetcher = vi.fn().mockImplementation(async (path: string, options: RequestInit) => {
    if (options.method === 'POST') {
      const id = (options.headers as Headers).get('X-Request-ID')!
      expect(path).toBe(`/api/v1/jobs/${jobId}/cancel`)
      expect(JSON.parse(options.body as string)).toEqual({ expected_version: 'f'.repeat(64) })
      return envelope(operationFixture({ id: `op_${'5'.repeat(32)}`, request_id: id, kind: 'jobs.cancel' }), 202, id)
    }
    return envelope(path.includes('/jobs/') ? jobFixture({ status: 'running' }) : operationFixture({ state: 'running', result: { job_id: jobId } }))
  })
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  await vi.waitFor(() => expect(button('取消后台任务', view.root)?.disabled).toBe(false))
  button('取消后台任务', view.root).click()
  await nextTick()
  expect(document.querySelector('[role="alertdialog"]')).not.toBeNull()
  expect(fetcher.mock.calls.filter(call => call[1].method === 'POST')).toHaveLength(0)
  button('确认取消').click()
  await vi.waitFor(() => expect(fetcher.mock.calls.filter(call => call[1].method === 'GET')).toHaveLength(4))
  expect(fetcher.mock.calls[3]![0]).toBe(`/api/v1/operations/${operationId}`)
  expect(fetcher.mock.calls[4]![0]).toBe(`/api/v1/jobs/${jobId}`)
  expect(listReferences('test-instance', 'admin')[0]!.status).toBe('succeeded')
})

it('cancels reads on leave without cancelling a job', async () => {
  let signal: AbortSignal | undefined
  const fetcher = vi.fn().mockImplementation((_path, options: RequestInit) => { signal = options.signal as AbortSignal; return new Promise(() => {}) })
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  expect(signal?.aborted).toBe(true)
  expect(fetcher).toHaveBeenCalledTimes(1)
  expect(fetcher.mock.calls[0]![1].method).toBe('GET')
})

it('clears receipts on unauthorized refresh and does not replay a mutation', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(envelope(operationFixture())).mockResolvedValueOnce(Response.json({ ok: false, error: { code: 'unauthenticated', message: 'secret' } }, { status: 401 }))
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  await vi.waitFor(() => expect(view.root.textContent).toContain(operationId))
  view.root.querySelector<HTMLButtonElement>('[aria-label="刷新记录"]')!.click()
  await vi.waitFor(() => expect(view.session.session).toBeNull())
  expect(view.root.textContent).not.toContain(operationId)
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('discards a late receipt after switching instance and never polls with the previous scope', async () => {
  let resolve!: (value: Response) => void
  const fetcher = vi.fn().mockImplementationOnce(() => new Promise<Response>(complete => { resolve = complete })).mockResolvedValue(envelope(operationFixture({ id: `op_${'6'.repeat(32)}`, state: 'failed' })))
  vi.stubGlobal('fetch', fetcher)
  const view = mountPanel()
  view.session.instanceId = 'other-instance'
  await nextTick()
  await vi.waitFor(() => expect(view.root.textContent).toContain(`op_${'6'.repeat(32)}`))
  resolve(envelope(operationFixture({ state: 'running' })))
  await nextTick()
  expect(view.root.textContent).not.toContain(operationId)
  expect(listReferences('other-instance', 'admin')).toEqual([])
})
