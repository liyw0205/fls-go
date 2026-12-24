import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App as VueApp } from 'vue'
import { createPinia } from 'pinia'
import ServiceView from '../../../web/src/views/ServiceView.vue'
import { useSessionStore } from '../../../web/src/session'
import { record } from '../fixtures/health-fixture'

const apps: VueApp[] = []
function mountApp(authenticated = false) {
  const root = document.createElement('div')
  document.body.append(root)
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.instanceId = record.instance_id
  if (authenticated) session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  const app = createApp(ServiceView)
  app.use(pinia)
  app.mount(root)
  apps.push(app)
  return { root, app, refresh: () => root.querySelector('button')!.click() }
}

afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  vi.unstubAllGlobals()
})

it('shows current service fields and refreshes', async () => {
  const fetcher = vi.fn().mockResolvedValue(Response.json({ ok: true, data: record }))
  vi.stubGlobal('fetch', fetcher)
  const view = mountApp()
  await vi.waitFor(() => expect(view.root.textContent).toContain('已连接'))
  expect(view.root.textContent).toContain(record.instance_id)
  view.refresh()
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
})

it('disables duplicate reads while loading', async () => {
  let complete: (value: Response) => void = () => {}
  const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => { complete = resolve }))
  vi.stubGlobal('fetch', fetcher)
  const view = mountApp()
  await nextTick()
  expect(view.root.querySelector('button')!.disabled).toBe(true)
  view.refresh()
  expect(fetcher).toHaveBeenCalledTimes(1)
  complete(Response.json({ ok: true, data: record }))
  await vi.waitFor(() => expect(view.root.querySelector('button')!.disabled).toBe(false))
})

it('retains previous record while showing a failed refresh', async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(Response.json({ ok: true, data: record })).mockResolvedValueOnce(new Response('', { status: 503 }))
  vi.stubGlobal('fetch', fetcher)
  const view = mountApp()
  await vi.waitFor(() => expect(view.root.textContent).toContain('已连接'))
  view.refresh()
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('503'))
  expect(view.root.querySelector('[role="status"]')?.textContent).toContain('加载失败')
  expect(view.root.textContent).toContain(record.instance_id)
})

it('hides service controls during a refresh and after it fails', async () => {
  const serviceInstanceID = 'a'.repeat(32)
  let refreshHealth: (value: Response) => void = () => {}
  let healthReads = 0
  const fetcher = vi.fn().mockImplementation((input: string) => {
    if (input.endsWith('/health')) {
      healthReads++
      return healthReads === 1
        ? Promise.resolve(Response.json({ ok: true, data: record }))
        : new Promise<Response>(resolve => { refreshHealth = resolve })
    }
    if (input.endsWith('/service/control')) {
      return Promise.resolve(Response.json({ ok: true, data: { available: true, mode: 'systemd', instance_id: serviceInstanceID } }))
    }
    throw new Error(`unexpected request: ${input}`)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = mountApp(true)
  const controls = () => [...view.root.querySelectorAll('button')].find(button => button.textContent?.includes('停止服务'))
  await vi.waitFor(() => expect(controls()).toBeDefined())
  view.refresh()
  await nextTick()
  expect(controls()).toBeUndefined()
  refreshHealth(new Response('', { status: 503 }))
  await vi.waitFor(() => expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('503'))
  expect(controls()).toBeUndefined()
})

it('cancels reads on unmount and never submits a mutation', async () => {
  let signal: AbortSignal | undefined
  const fetcher = vi.fn().mockImplementation((_url, options: RequestInit) => { signal = options.signal as AbortSignal; return new Promise(() => {}) })
  vi.stubGlobal('fetch', fetcher)
  const view = mountApp()
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  expect(signal?.aborted).toBe(true)
  expect(fetcher).toHaveBeenCalledTimes(1)
})
