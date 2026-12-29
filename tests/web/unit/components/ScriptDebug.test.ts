import { afterEach, expect, it, vi } from 'vitest'
import { createApp, h, type App } from 'vue'
import { createPinia } from 'pinia'
import ScriptDebug from '../../../../web/src/components/ScriptDebug.vue'
import { api } from '../../../../web/src/api'
import { listReferences, saveReference } from '../../../../web/src/references'
import { useSessionStore } from '../../../../web/src/session'
import { operationFixture, requestId } from '../../fixtures/operation-fixture'
import { runFixture } from '../../fixtures/run-fixture'
import { unsupportedPowershell } from '../../fixtures/runtime-fixture'

const instance = 'i'.repeat(32)
const runID = `run_${'f'.repeat(32)}`
const logID = `log_${'e'.repeat(32)}`
const apps: App[] = []
const ok = (data: unknown) => Response.json({ ok: true, data })

afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  localStorage.clear()
  api.csrf = null
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('settles an accepted debug request from its completed Run after remount', async () => {
  const reference = { request_id: requestId, idempotency_key: '7'.repeat(32), target: 'scripts.debug', status: 'unknown' as const }
  saveReference(instance, 'admin', reference)
  const run = runFixture({
    id: runID, task_id: null, task_name: 'Script debug: hello.sh', command: 'task "hello.sh"', source: 'debug',
    status: 'success', retry_interval_seconds: null, end_at: '2026-12-12T00:00:01Z', duration_seconds: 1,
    return_code: 0, log_id: logID, slot_released: true,
  })
  const operation = operationFixture({ kind: 'scripts.debug', resource_type: 'run', resource_id: runID, state: 'accepted' })
  const fetcher = vi.fn((input: string) => {
    if (input.includes('/operations/by-request/')) return ok(operation)
    if (input.endsWith(`/runs/${runID}`)) return ok(run)
    if (input.includes(`/scripts/debug-runs/${runID}/log`)) return ok({ run, log: 'done' })
    throw new Error(`Unexpected request: ${input}`)
  })
  vi.stubGlobal('fetch', fetcher)

  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.instanceId = instance
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  api.csrf = session.session.csrf_token
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp({ render: () => h(ScriptDebug, { path: 'hello.sh' }) }).use(pinia)
  app.mount(root)
  apps.push(app)

  await vi.waitFor(() => expect(listReferences(instance, 'admin')[0]).toMatchObject({
    target: `scripts.debug.${runID}`, status: 'succeeded',
  }))
  expect(root.querySelector<HTMLButtonElement>('button')?.disabled).toBe(false)
  expect(root.textContent).toContain('done')
  expect(fetcher).toHaveBeenCalledTimes(3)
})

it('explains a disabled Windows-only script before a Linux debug request is sent', async () => {
  const fetcher = vi.fn()
  vi.stubGlobal('fetch', fetcher)
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.instanceId = instance
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp({ render: () => h(ScriptDebug, { path: 'existing.ps1', runtime: unsupportedPowershell }) }).use(pinia)
  app.mount(root)
  apps.push(app)
  const start = [...root.querySelectorAll('button')].find(button => button.textContent?.trim() === '启动')!
  expect(start.disabled).toBe(true)
  expect(document.getElementById(start.getAttribute('aria-describedby')!)?.textContent).toContain('Windows')
  start.click()
  expect(fetcher).not.toHaveBeenCalled()
})
