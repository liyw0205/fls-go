import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import { createPanelRouter, safeReturnPath } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { useOnboardingStore } from '../../../web/src/onboarding'
import { runFixture, runId, timestamp } from '../fixtures/run-fixture'

const ok = (data: unknown) => Response.json({ ok: true, data })
const error = (status: number, code: string) => Response.json({ ok: false, error: { code, message: 'Synthetic read failure' } }, { status })
const operation = () => ({ id: `op_${'c'.repeat(32)}`, request_id: 'd'.repeat(32), kind: 'tasks.run', resource_type: 'run', resource_id: runId,
  intent_hash: 'e'.repeat(64), state: 'failed', code: 'run_failed', message: 'Original failure', result: {}, version: 'f'.repeat(64),
  created_at: timestamp, updated_at: timestamp, events: [{ seq: 1, phase: 'complete', state: 'failed', code: 'run_failed', message: '', created_at: timestamp }] })
const apps: App[] = []
const stores: ReturnType<typeof useSessionStore>[] = []

async function mount(path: string, fetcher: ReturnType<typeof vi.fn>, authenticated = true) {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'i'.repeat(32)
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = authenticated ? { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' } : null
  session.status = authenticated ? 'ready' : 'anonymous'
  api.csrf = session.session?.csrf_token ?? null
  api.onUnauthorized = () => session.clear()
  stores.push(session)
  const onboarding = useOnboardingStore(pinia)
  onboarding.phase = 'ready'
  onboarding.state = { revision: 3, complete: true, next_step: '', notification: { status: 'skipped', configuration_available: false }, bots: { status: 'skipped', configuration_available: false } }
  vi.stubGlobal('fetch', fetcher)
  const router = createPanelRouter(pinia, createMemoryHistory())
  await router.push(path)
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelApp).use(pinia).use(router)
  apps.push(app)
  app.mount(root)
  await nextTick()
  return { root, router, session }
}

afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  stores.splice(0).forEach(store => store.clear())
  document.body.replaceChildren()
  localStorage.clear()
  sessionStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  api.csrf = null
  api.onUnauthorized = null
})

it('retains only a valid detail ID and strictly bounded history return path through login', async () => {
  const back = '/runs?q=%E5%90%8C%E6%AD%A5&source=retry&slot_released=true&page=2&page_size=50'
  const path = `/runs/${runId}?return=${encodeURIComponent(back)}`
  expect(safeReturnPath(path)).toBe(path)
  expect(safeReturnPath(`/runs/${runId}`)).toBe(`/runs/${runId}`)
  for (const suffix of ['?unknown=1', '?return=%2F%2Fexternal.invalid', '?return=%2Fruns%3Fq%3Da%26q%3Db', '?return=%2Fruns%3F__proto__%3Dsynthetic', '?return=%2Fruns%3Fq%3D%25FF', '?return=%2Fruns&return=%2Fruns', '?return=%ZZ']) {
    expect(safeReturnPath(`/runs/${runId}${suffix}`)).not.toBe(`/runs/${runId}${suffix}`)
  }
  const fetcher = vi.fn()
  const view = await mount(path, fetcher, false)
  expect(view.router.currentRoute.value.name).toBe('login')
  expect(view.router.currentRoute.value.query.return).toBe(path)
  expect(fetcher).not.toHaveBeenCalled()
})

it('renders current unknown Run and original failed receipt as different evidence without storage or writes', async () => {
  const run = runFixture({ task_id: null, status: 'unknown', command: 'private-current-command', return_code: null, duration_seconds: null })
  const receipt = operation()
  receipt.result = { run_id: runId, run: { command: 'historical-command', status: 'failed' } } as typeof receipt.result
  const fetcher = vi.fn().mockImplementation(async (url: string) => ok(url.endsWith('/operation') ? receipt : run))
  const view = await mount(`/runs/${runId}`, fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain(receipt.id))
  expect(view.root.textContent).toContain(run.command)
  expect(view.root.textContent).toContain(receipt.request_id)
  expect(view.root.textContent).toContain(receipt.message)
  expect(view.root.textContent).toContain('historical-command')
  expect(view.root.textContent).not.toMatch(/退出码\s*0/)
  expect(view.root.querySelector(`a[href="/operations/${receipt.id}"]`)).not.toBeNull()
  expect(view.root.querySelector('a[href^="/tasks/"]')).toBeNull()
  expect(localStorage.length).toBe(0)
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it.each([null, `log_${'a'.repeat(32)}`])('renders imported history and its actual log %s without requesting a fabricated receipt', async logId => {
  const taskId = 'a'.repeat(32)
  const run = runFixture({ legacy_source_id: 'legacy-history', task_id: taskId, command: '', status: 'unknown', slot_released: true,
    log_id: logId, start_at: null, timeout_seconds: null, delay_seconds: null, retry_interval_seconds: null })
  const fetcher = vi.fn().mockResolvedValue(ok(run))
  const view = await mount(`/runs/${runId}`, fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain('legacy-history'))
  expect(view.root.textContent).toContain('没有对应的操作记录')
  expect(view.root.querySelector('a[href*="/logs/"]')?.getAttribute('href') ?? null).toBe(logId === null ? null : `/api/v1/logs/${logId}/download`)
  expect(view.root.querySelector(`a[href="/tasks/${taskId}/edit"]`)).not.toBeNull()
  expect(view.router.resolve(`/tasks/${taskId}/edit`).name).toBe('task-edit')
  expect(fetcher).toHaveBeenCalledOnce()
  expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/runs/${runId}`)
})

it.each([404, 503])('keeps the actual Run when its original receipt read fails with %s', async status => {
  const run = runFixture({ command: 'retained-run-command' })
  const fetcher = vi.fn().mockImplementation(async (url: string) => url.endsWith('/operation') ? error(status, status === 404 ? 'not_found' : 'maintenance_required') : ok(run))
  const view = await mount(`/runs/${runId}`, fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(view.root.textContent).toContain(run.command)
  expect(view.root.querySelector('a[href^="/operations/op_"]')).toBeNull()
  expect(fetcher.mock.calls.every(([, options]) => options.method === 'GET')).toBe(true)
})

it('rejects an original stop receipt and does not make it a valid execution link', async () => {
  const fetcher = vi.fn().mockImplementation(async (url: string) => ok(url.endsWith('/operation') ? { ...operation(), kind: 'tasks.stop' } : runFixture()))
  const view = await mount(`/runs/${runId}`, fetcher)
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')).not.toBeNull())
  expect(view.root.querySelector('a[href^="/operations/op_"]')).toBeNull()
})

it('offers logs only with actual start evidence and preserves history filters on return', async () => {
  const run = runFixture({ start_at: null, status: 'retry_wait', source: 'retry', log_id: `log_${'a'.repeat(32)}` })
  const back = '/runs?q=previous&source=retry&slot_released=false&page=2'
  const fetcher = vi.fn().mockImplementation(async (url: string) => ok(url.endsWith('/operation') ? { ...operation(), kind: 'tasks.retry' } : run))
  const view = await mount(`/runs/${runId}?return=${encodeURIComponent(back)}`, fetcher)
  await vi.waitFor(() => expect(view.root.textContent).toContain(operation().id))
  expect(view.root.querySelector('a[href*="/logs/"]')).toBeNull()
  expect(view.root.querySelector(`a[href="${back}"]`)).not.toBeNull()
})

it('isolates an abandoned detail read when navigating to a different Run', async () => {
  let finish: (value: Response) => void = () => { throw new Error('Read was not started') }
  const next = `run_${'a'.repeat(32)}`
  const fetcher = vi.fn().mockImplementation(async (url: string) => {
    if (url.endsWith(`/runs/${runId}`)) return new Promise<Response>(resolve => { finish = resolve })
    return ok(url.endsWith('/operation') ? { ...operation(), resource_id: next } : runFixture({ id: next, command: 'new-run-command' }))
  })
  const view = await mount(`/runs/${runId}`, fetcher)
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalled())
  const oldSignal = fetcher.mock.calls[0]![1].signal as AbortSignal
  await view.router.push(`/runs/${next}`)
  await vi.waitFor(() => expect(view.root.textContent).toContain('new-run-command'))
  expect(oldSignal.aborted).toBe(true)
  finish(ok(runFixture({ command: 'abandoned-command' })))
  await new Promise(resolve => setTimeout(resolve, 20))
  expect(view.root.textContent).not.toContain('abandoned-command')
})
