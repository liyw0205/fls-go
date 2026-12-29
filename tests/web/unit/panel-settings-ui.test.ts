import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { listReferences } from '../../../web/src/references'
import { useSessionStore } from '../../../web/src/session'
import PanelSettingsView from '../../../web/src/views/PanelSettingsView.vue'
import { operationFixture } from '../fixtures/operation-fixture'
import { linuxRuntimes } from '../fixtures/runtime-fixture'

const initial = {
  revision: 1,
  timezone_offset_hours: 8,
  panel_time_offset_seconds: 0,
  task_timeout_seconds: 1800,
  random_delay_seconds: 0,
  max_active_runs: 4,
  max_queued_runs: 100,
  enabled_types: Object.fromEntries(['py', 'sh', 'js', 'ts', 'ps1', 'bat', 'php', 'rb', 'pl', 'lua', 'jar'].map(type => [type, true])),
}
const instance = 'panel-settings-instance'
const ok = (data: unknown, request_id?: string) => Response.json({ ok: true, data, ...(request_id ? { request_id } : {}) })

beforeEach(() => localStorage.clear())
afterEach(() => { localStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession() })

function mount() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = instance
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = 'a'.repeat(64)
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp(PanelSettingsView).use(pinia).use(router)
  app.mount(root)
  return {
    root,
    close: () => { app.unmount(); root.remove(); session.clear() },
  }
}

it('keeps an uncertain write locked across remount and unlocks only after original receipt recovery', async () => {
  let writes = 0
  let recovered = false
  let requestID = ''
  vi.stubGlobal('fetch', vi.fn(async (input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/settings/panel' && options.method !== 'PUT') return ok(recovered ? { ...initial, revision: 2, max_active_runs: 5 } : initial)
    if (url.pathname === '/api/v1/settings/panel' && options.method === 'PUT') {
      writes++
      requestID = (options.headers as Headers).get('X-Request-ID')!
      expect(JSON.parse(options.body as string)).toMatchObject({ revision: 1, max_active_runs: 5 })
      throw new Error('response lost')
    }
    if (url.pathname === `/api/v1/operations/by-request/${requestID}`) {
      const operation = operationFixture({
        request_id: requestID,
        kind: 'settings.panel.update',
        resource_type: 'settings',
        resource_id: 'panel',
        state: recovered ? 'succeeded' : 'unknown',
        result: {},
      })
      return ok(operation, requestID)
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))

  const first = mount()
  await vi.waitFor(() => expect(first.root.querySelector<HTMLInputElement>('#max-active-runs')?.value).toBe('4'))
  const active = first.root.querySelector<HTMLInputElement>('#max-active-runs')!
  active.value = '5'
  active.dispatchEvent(new Event('input', { bubbles: true }))
  const form = first.root.querySelector('form')!
  await vi.waitFor(() => expect((first.root.querySelector('button[type="submit"]') as HTMLButtonElement).disabled).toBe(false))
  form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await vi.waitFor(() => expect(writes).toBe(1))
  await vi.waitFor(() => expect(listReferences(instance, 'admin')[0]).toMatchObject({ target: 'settings.panel.update', status: 'unknown' }))
  expect((first.root.querySelector('button[type="submit"]') as HTMLButtonElement).disabled).toBe(true)
  first.close()

  recovered = true
  const second = mount()
  try {
    await vi.waitFor(() => expect(listReferences(instance, 'admin')[0]).toMatchObject({ request_id: requestID, status: 'succeeded' }))
    expect(second.root.querySelector('a[href="/operations"]')?.textContent).toContain('查看操作记录')
    expect(second.root.querySelector('.operation-panel')).toBeNull()
    expect(second.root.querySelector<HTMLInputElement>('#max-active-runs')?.value).toBe('5')
    const next = second.root.querySelector<HTMLInputElement>('#max-active-runs')!
    next.value = '6'
    next.dispatchEvent(new Event('input', { bubbles: true }))
    await vi.waitFor(() => expect((second.root.querySelector('button[type="submit"]') as HTMLButtonElement).disabled).toBe(false))
    expect(writes).toBe(1)
  } finally { second.close() }
})

it('tracks checkbox-only changes, reverts, saves and receipt snapshots independently', async () => {
  const writes: Record<string, unknown>[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, options: RequestInit) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/settings/panel' && options.method !== 'PUT') return ok(initial)
    if (url.pathname === '/api/v1/settings/panel' && options.method === 'PUT') {
      const draft = JSON.parse(options.body as string) as Record<string, unknown>
      writes.push(draft)
      const requestID = (options.headers as Headers).get('X-Request-ID')!
      return ok(operationFixture({
        request_id: requestID, kind: 'settings.panel.update', resource_type: 'settings', resource_id: 'panel', state: 'succeeded',
        result: { settings: { ...draft, revision: Number(draft.revision) + 1 }, scheduler_apply: { state: 'pending', code: 'scheduler_pending' } },
      }), requestID)
    }
    throw new Error(`unexpected request ${url.pathname}`)
  }))

  const view = mount()
  try {
    await vi.waitFor(() => expect(view.root.querySelectorAll('input[type="checkbox"]')).toHaveLength(11))
    const checkbox = () => [...view.root.querySelectorAll<HTMLLabelElement>('.type-options label')]
      .find(label => label.textContent === '.js')!.querySelector<HTMLInputElement>('input')!
    const submit = () => view.root.querySelector<HTMLButtonElement>('button[type="submit"]')!
    const toggle = () => {
      const input = checkbox()
      input.checked = !input.checked
      input.dispatchEvent(new Event('change', { bubbles: true }))
    }
    expect(checkbox().checked).toBe(true)
    expect(submit().disabled).toBe(true)
    toggle()
    await vi.waitFor(() => expect(submit().disabled).toBe(false))
    toggle()
    await vi.waitFor(() => expect(submit().disabled).toBe(true))
    toggle()
    await vi.waitFor(() => expect(submit().disabled).toBe(false))
    view.root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(view.root.textContent).toContain('面板配置已保存'))
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({ revision: 1, enabled_types: { js: false } })
    expect(checkbox().checked).toBe(false)
    expect(submit().disabled).toBe(true)
    expect(listReferences(instance, 'admin')[0]).toMatchObject({ status: 'succeeded' })
    // Saving creates a new baseline whose nested map must also be independent.
    toggle()
    await vi.waitFor(() => expect(submit().disabled).toBe(false))
    toggle()
    await vi.waitFor(() => expect(submit().disabled).toBe(true))
    expect(writes).toHaveLength(1)
  } finally { view.close() }
})

it('shows why an existing Windows script option cannot run on Linux without rewriting its saved value', async () => {
  let saved: { enabled_types: Record<string, boolean>; revision: number } | undefined
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit) => {
    if (url === '/api/v1/runners') return ok(linuxRuntimes)
    if (url === '/api/v1/system-info') return ok({ access: { scope: 'network', port: 5700 } })
    if (url === '/api/v1/settings/panel' && options.method === 'GET') return ok(initial)
    if (url === '/api/v1/settings/panel' && options.method === 'PUT') {
      saved = JSON.parse(options.body as string)
      const requestID = (options.headers as Headers).get('X-Request-ID')!
      return ok(operationFixture({ request_id: requestID, kind: 'settings.panel.update', resource_type: 'settings', resource_id: 'panel', state: 'succeeded',
        result: { settings: { ...saved, revision: 2 }, scheduler_apply: { state: 'pending', code: 'scheduler_pending' } },
      }), requestID)
    }
    throw new Error(`unexpected request ${url}`)
  }))
  const view = mount()
  try {
    const checkbox = (label: string) => [...view.root.querySelectorAll<HTMLLabelElement>('.type-options label')]
      .find(item => item.textContent?.trim() === label)?.querySelector<HTMLInputElement>('input')
    await vi.waitFor(() => expect(checkbox('.ps1')?.disabled).toBe(true))
    const ps1 = checkbox('.ps1')!
    expect(ps1.checked).toBe(false)
    expect(document.getElementById(ps1.getAttribute('aria-describedby')!)?.textContent).toContain('Windows')
    expect(checkbox('.py')?.disabled).toBe(false)
    expect(view.root.textContent).toContain('其他设备使用运行面板的设备的 IP 地址和端口')
    const active = view.root.querySelector<HTMLInputElement>('#max-active-runs')!
    active.value = '5'
    active.dispatchEvent(new Event('input', { bubbles: true }))
    await vi.waitFor(() => expect(view.root.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(false))
    view.root.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await vi.waitFor(() => expect(saved).toMatchObject({ enabled_types: { ps1: true }, max_active_runs: 5 }))
  } finally { view.close() }
})
