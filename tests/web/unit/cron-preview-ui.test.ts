import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { previewSchedule } from '../../../web/src/schedule'
import TaskFormView from '../../../web/src/views/TaskFormView.vue'

const instance = 'i'.repeat(32)
const sessionRecord = () => ({ subject: 'admin', verification: 'verified' as const, csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() })
const ok = (data: unknown, status = 200) => Response.json({ ok: true, data }, { status })
const preview = (cron: string) => ({
  cron,
  timezone_offset_hours: 8,
  panel_time_offset_seconds: 0,
  next: [
    { virtual_at: '2026-12-31T08:00:00+08:00', real_at: '2026-12-31T08:00:00+08:00' },
    { virtual_at: '2027-01-01T08:00:00+08:00', real_at: '2027-01-01T08:00:00+08:00' },
  ],
})

beforeEach(() => { localStorage.clear(); sessionStorage.clear(); api.csrf = null })
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); api.onUnauthorized = null; document.body.replaceChildren(); localStorage.clear() })

async function mount() {
  const pinia = createPinia()
  const store = useSessionStore(pinia)
  store.initialized = true
  store.instanceId = instance
  store.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  store.session = sessionRecord()
  store.status = 'ready'
  api.csrf = store.session.csrf_token
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(TaskFormView).use(pinia).use(router)
  app.mount(root)
  await router.push('/tasks/new')
  await nextTick()
  return { root, store, router, close: () => { app.unmount(); root.remove(); store.clear() } }
}

function setInput(root: HTMLElement, selector: string, value: string) {
  const element = root.querySelector<HTMLInputElement>(selector)!
  element.value = value
  element.dispatchEvent(new Event('input', { bubbles: true }))
}

it('previews the next schedule matches with the panel timezone without saving', async () => {
  const previewCalls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/runners') return ok({ items: [] })
    if (url.pathname === '/api/v1/onboarding') return ok({ revision: 3, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url.pathname === '/api/v1/schedule/preview') {
      previewCalls.push(url.search)
      expect(options.method ?? 'GET').toBe('GET')
      expect(url.searchParams.get('count')).toBe('5')
      return ok(preview(url.searchParams.get('cron') ?? ''))
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const mounted = await mount()
  try {
    setInput(mounted.root, '#task-cron', '0 8 * * *')
    const button = mounted.root.querySelector<HTMLButtonElement>('#task-cron-preview')!
    await vi.waitFor(() => expect(button.disabled).toBe(false))
    button.click()
    await vi.waitFor(() => expect(mounted.root.querySelector('.cron-preview')?.textContent).toContain('2026-12-31 08:00:00'))
    expect(mounted.root.querySelector('.cron-preview')?.textContent).toContain('UTC+8')
    expect(previewCalls).toHaveLength(1)
    expect(previewCalls[0]).toBe('?cron=0+8+*+*+*&count=5')
    // Previewing is read-only: no task write is attempted.
    expect(mounted.router.currentRoute.value.name).toBe('task-new')
  } finally { mounted.close() }
})

it('shows the server cron error and clears a stale preview when the expression changes', async () => {
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/runners') return ok({ items: [] })
    if (url.pathname === '/api/v1/onboarding') return ok({ revision: 3, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url.pathname === '/api/v1/schedule/preview') {
      const cron = url.searchParams.get('cron') ?? ''
      if (cron.includes('bad')) return Response.json({ ok: false, error: { code: 'invalid_cron', message: 'Cron 格式错误，仅支持 5 位或 6 位' } }, { status: 400 })
      return ok(preview(cron))
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const mounted = await mount()
  try {
    setInput(mounted.root, '#task-cron', 'bad cron')
    const badButton = mounted.root.querySelector<HTMLButtonElement>('#task-cron-preview')!
    await vi.waitFor(() => expect(badButton.disabled).toBe(false))
    badButton.click()
    await vi.waitFor(() => expect(mounted.root.querySelector('#task-cron-preview-error')?.textContent).toContain('定时规则无效'))
    setInput(mounted.root, '#task-cron', '0 8 * * *')
    const button = mounted.root.querySelector<HTMLButtonElement>('#task-cron-preview')!
    await vi.waitFor(() => expect(button.disabled).toBe(false))
    button.click()
    await vi.waitFor(() => expect(mounted.root.querySelector('.cron-preview')).not.toBeNull())
    setInput(mounted.root, '#task-cron', '0 9 * * *')
    await vi.waitFor(() => expect(mounted.root.querySelector('.cron-preview')).toBeNull())
    expect(mounted.root.querySelector('#task-cron-preview-error')).toBeNull()
  } finally { mounted.close() }
})

it('rejects empty or oversized cron expressions before any request', async () => {
  expect(() => previewSchedule('', undefined, 5)).toThrow()
  expect(() => previewSchedule('x'.repeat(301), undefined, 5)).toThrow()
  expect(() => previewSchedule('* * * * *', undefined, 0)).toThrow()
  expect(() => previewSchedule('* * * * *', undefined, 21)).toThrow()
})
