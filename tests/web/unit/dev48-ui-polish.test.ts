import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import PanelApp from '../../../web/src/App.vue'
import { api } from '../../../web/src/api'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { invalidateCache } from '../../../web/src/page-cache'

afterEach(() => {
  localStorage.clear(); sessionStorage.clear(); invalidateCache()
  document.body.replaceChildren()
  vi.unstubAllGlobals(); vi.restoreAllMocks(); api.invalidateSession(); api.onUnauthorized = null
})

const ok = (data: unknown) => Response.json({ ok: true, data })

async function mountAt(path: string, extraFetch?: (url: string, options: RequestInit) => Promise<Response | null>) {
  const pinia = createPinia(), session = useSessionStore(pinia), instance = 'p'.repeat(32)
  session.initialized = true; session.instanceId = instance; session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request, options: RequestInit = {}) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const custom = extraFetch ? await extraFetch(url, options) : null
    if (custom) return custom
    if (url === '/api/v1/onboarding') return ok({ revision: 1, notification: { status: 'not_required', configuration_available: false }, bots: { status: 'not_required', configuration_available: false }, next_step: '', complete: true })
    if (url === '/api/v1/health') return ok({ version: '0.1.0-dev.47', commit: 'a'.repeat(40), build_time: '2026-12-25T00:00:00Z', platform: 'linux_arm64', go_version: 'go1.26.12' })
    if (url.startsWith('/api/v1/panel-update')) return ok({ sources: [], custom: [], current: 'dev.47', latest: 'dev.47', available: false, phase: 'idle', id: '', version: '', bytes: 0, total: 0 })
    if (url === '/api/v1/proxies' || url.startsWith('/api/v1/proxies?')) return ok({ items: [], page: 1, page_size: 20, total: 0 })
    if (url.startsWith('/api/v1/tasks')) return ok({ items: [], page: 1, page_size: 100, total: 0 })
    if (url.includes('/service-proxies')) return ok({ panel_update: '', online_scripts: '', bots: '', auth_telegram: '', notify: '' })
    return ok({ items: [], page: 1, page_size: 20, total: 0 })
  }))
  const router = createPanelRouter(pinia, createMemoryHistory())
  const root = document.createElement('div'); document.body.append(root)
  root.id = 'app'
  const app = createApp(PanelApp).use(pinia).use(router)
  app.mount(root)
  await router.push(path)
  await vi.waitFor(() => expect(root.querySelector('main')).not.toBeNull())
  return { root, router, close: () => { app.unmount(); root.remove() } }
}

it('places proxy overview as the first tab inside proxy management without a standalone sidebar link', async () => {
  const view = await mountAt('/proxies')
  try {
    await vi.waitFor(() => expect(view.root.querySelectorAll('[role="tab"]').length).toBe(2))
    const tabs = Array.from(view.root.querySelectorAll<HTMLButtonElement>('.page-tabs [role="tab"]'))
    expect(tabs.map(t => t.textContent?.trim())).toEqual(['代理总览', '代理列表'])
    expect(tabs[0]!.getAttribute('aria-selected')).toBe('true')
    expect(view.root.querySelector('.main-navigation a[href="/proxy-overview"]')).toBeNull()
    tabs[1]!.click(); await nextTick()
    expect(view.router.currentRoute.value.path).toBe('/proxies')
    await vi.waitFor(() => expect(view.router.currentRoute.value.query.tab).toBe('proxies'))
    tabs[0]!.click()
    await vi.waitFor(() => expect(view.router.currentRoute.value.query.tab).toBeUndefined())
  } finally { view.close() }

  const redirected = await mountAt('/proxy-overview')
  try {
    await vi.waitFor(() => expect(redirected.router.currentRoute.value.path).toBe('/proxies'))
    expect(redirected.router.currentRoute.value.query.tab).toBe('overview')
  } finally { redirected.close() }
})

it('switches among 面板设置 / 面板更新 / 关于 with a three-tab nav and returns to panel settings', async () => {
  const view = await mountAt('/settings')
  try {
    const nav = view.root.querySelector('.page-tabs[aria-label="系统设置分类"]')!
    const tabs = Array.from(nav.querySelectorAll<HTMLButtonElement>('[role="tab"]'))
    expect(tabs.map(t => t.textContent)).toEqual(['面板设置', '面板更新', '关于'])
    tabs[2]!.click()
    await vi.waitFor(() => expect(view.root.querySelector('h1')?.textContent).toBe('关于'))
    const tabsAgain = Array.from(view.root.querySelectorAll<HTMLButtonElement>('.page-tabs[aria-label="系统设置分类"] [role="tab"]'))
    tabsAgain[0]!.click()
    await vi.waitFor(() => expect(view.root.querySelector('h1')?.textContent).toBe('面板设置'))
  } finally { view.close() }
})

it('shows Telegram proxy selector inside its config card as a modal trigger and hides env list while editing', async () => {
  const view = await mountAt('/bots', async url => {
    if (url === '/api/v1/bots') { const base = { configured: true, enabled: true, token_set: true, revision: 1, allowed_users: [], allowed_chats: [], bindings: [], code: '' }; return ok([{ ...base, kind: 'telegram', available: true, api_base: 'https://api.telegram.org', runtime_state: 'running' }, { ...base, kind: 'qq', available: false, configured: false, enabled: false, token_set: false, revision: 0, api_base: '', runtime_state: 'unavailable' }, { ...base, kind: 'onebot-v11', available: false, configured: false, enabled: false, token_set: false, revision: 0, api_base: '', runtime_state: 'unavailable' }]) }
    return null
  })
  try {
    await vi.waitFor(() => expect(view.root.querySelector('.bots-page > form .bot-proxy-config')).not.toBeNull())
    const trigger = view.root.querySelector<HTMLButtonElement>('.bots-page > form .bot-proxy-config button.picker-trigger')!
    expect(trigger.textContent).toContain('机器人连接代理')
    expect(view.root.querySelector('.bots-page > .bot-proxy-config')).toBeNull()
    trigger.click()
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"] .picker-list, [role="dialog"]')).not.toBeNull())
    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!
    expect(dialog.textContent).toContain('选择代理')
  } finally { view.close() }

  const env = await mountAt('/environment', async url => {
    if (url === '/api/v1/environment-accounts') return ok({ items: [{ id: `env_${'1'.repeat(32)}`, key: 'FOO_KEY', slot: 0, enabled: true, position: 0, value_set: true, revision: 1, updated_at: new Date().toISOString(), group_id: null }] })
    return null
  })
  try {
    await vi.waitFor(() => expect(env.root.querySelector('.environment-list')).not.toBeNull())
    const createBtn = Array.from(env.root.querySelectorAll<HTMLButtonElement>('button')).find(b => b.textContent?.includes('新建变量'))!
    createBtn.focus()
    createBtn.click(); await nextTick()
    expect(document.body.querySelector('#environment-key')).not.toBeNull()
    expect(env.root.querySelector('.environment-list')).not.toBeNull()
    expect(env.root.hasAttribute('inert')).toBe(true)
    expect(document.querySelector('[role="dialog"]')).not.toBeNull()
    const cancel = document.body.querySelector<HTMLButtonElement>('[aria-label="取消变量编辑"]')!
    cancel.click(); await nextTick()
    expect(env.root.querySelector('.environment-list')).not.toBeNull()
    expect(env.root.hasAttribute('inert')).toBe(false)
    expect(createBtn).toBe(document.activeElement)
  } finally { env.close() }
})
