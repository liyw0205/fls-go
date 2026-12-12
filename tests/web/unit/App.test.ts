import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App as VueApp } from 'vue'
import ServiceView from '../../../web/src/views/ServiceView.vue'
import { record } from '../fixtures/health-fixture'

const apps: VueApp[] = []
function mountApp() {
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(ServiceView)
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
  expect(view.root.textContent).toContain(record.web_sha256)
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
  expect(view.root.querySelector('[role="status"]')?.textContent).toContain('读取失败')
  expect(view.root.textContent).toContain(record.instance_id)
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
