import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import PanelSettingsView from '../../../web/src/views/PanelSettingsView.vue'
import { readProxyTrust, isProxyTrust } from '../../../web/src/proxy-trust'

const ok = (data: unknown) => Response.json({ ok: true, data })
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
const trust = {
  configured_cidrs: ['10.0.0.0/8'],
  configured_count: 1,
  trusted_requests: 3,
  untrusted_requests: 1,
  last_observed_at: '2026-12-31T00:00:00Z',
  last_trusted: true,
  last_peer_in_cidr: true,
  last_forwarded_scheme_count: 1,
}

beforeEach(() => { localStorage.clear(); api.invalidateSession() })
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

function mount() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'trust-instance'
  session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = 'a'.repeat(64)
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div')
  document.body.append(root)
  createApp(PanelSettingsView).use(pinia).use(router).mount(root)
  return { root, close: () => { root.remove(); session.clear() } }
}

it('shows configured trusted proxy CIDRs and the most recent decision without client addresses', async () => {
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/settings/panel') return ok(initial)
    if (url.pathname === '/api/v1/runners') return ok({ items: [] })
    if (url.pathname === '/api/v1/system-info') return ok({ access: { scope: 'network', port: 5700 } })
    if (url.pathname === '/api/v1/proxy-trust') return ok(trust)
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const view = mount()
  try {
    await vi.waitFor(() => expect(view.root.textContent).toContain('已配置 1 个受信 CIDR'))
    expect(view.root.textContent).toContain('10.0.0.0/8')
    expect(view.root.textContent).toContain('已采信 3 次，未采信 1 次')
    expect(view.root.textContent).toContain('未采信')
    expect(view.root.textContent).not.toContain('203.0.113')
  } finally { view.close() }
})

it('states that no forwarded headers are trusted when no proxy is configured', async () => {
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://panel.test')
    if (url.pathname === '/api/v1/settings/panel') return ok(initial)
    if (url.pathname === '/api/v1/runners') return ok({ items: [] })
    if (url.pathname === '/api/v1/system-info') return ok({ access: { scope: 'network', port: 5700 } })
    if (url.pathname === '/api/v1/proxy-trust') return ok({ configured_cidrs: [], configured_count: 0, trusted_requests: 0, untrusted_requests: 2, last_trusted: false, last_peer_in_cidr: false, last_forwarded_scheme_count: 1 })
    throw new Error(`unexpected request ${url.pathname}`)
  }))
  const view = mount()
  try {
    await vi.waitFor(() => expect(view.root.textContent).toContain('未启用（默认不信任任何转发头）'))
    expect(view.root.textContent).toContain('已采信 0 次，未采信 2 次')
  } finally { view.close() }
})

it('validates the diagnostic payload leniently and rejects drifted counts', async () => {
  expect(isProxyTrust(trust)).toBe(true)
  expect(isProxyTrust({ ...trust, configured_count: 2 })).toBe(false)
  expect(isProxyTrust({ ...trust, configured_cidrs: [1] })).toBe(false)
  expect(isProxyTrust({ ...trust, last_trusted: 'yes' })).toBe(false)
  vi.stubGlobal('fetch', vi.fn(async () => ok(trust)))
  const result = await readProxyTrust()
  expect(result).toEqual(trust)
})
