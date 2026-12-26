import { afterEach, describe, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory } from 'vue-router'
import AppShell from '../../../web/src/components/AppShell.vue'
import ProxiesView from '../../../web/src/views/ProxiesView.vue'
import ProxyOverviewView from '../../../web/src/views/ProxyOverviewView.vue'
import GithubAccelSelect from '../../../web/src/components/GithubAccelSelect.vue'
import { proxyTypes } from '../../../web/src/proxies'
import { createPanelRouter } from '../../../web/src/router'
import { useSessionStore } from '../../../web/src/session'
import { api } from '../../../web/src/api'
import { ensureProxyCache } from '../../../web/src/service-proxy-cache'

const apps: App[] = []
afterEach(() => {
  apps.splice(0).forEach(a => a.unmount())
  document.body.replaceChildren()
  localStorage.clear()
  sessionStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  api.csrf = ''
})

function setupSession() {
  const pinia = createPinia()
  const session = useSessionStore(pinia)
  session.initialized = true
  session.instanceId = 'c'.repeat(32)
  session.status = 'ready'
  session.setup = { required: false, bootstrap_ready: false, credentials_version: 2, migration_required: false, flow_version: 2 }
  session.session = { subject: 'admin', verification: 'verified', csrf_token: 'a'.repeat(64), expires_at: '2099-01-01T00:00:00Z' }
  api.csrf = session.session.csrf_token
  return { pinia, session }
}

function dispatchSwipe(target: EventTarget, startX: number, startY: number, endX: number, endY: number, moveX = endX, moveY = endY) {
  const start = new Event('touchstart', { bubbles: true })
  Object.defineProperty(start, 'touches', { value: [{ clientX: startX, clientY: startY }] })
  target.dispatchEvent(start)
  const move = new Event('touchmove', { bubbles: true })
  Object.defineProperty(move, 'touches', { value: [{ clientX: moveX, clientY: moveY }] })
  target.dispatchEvent(move)
  const end = new Event('touchend', { bubbles: true })
  Object.defineProperty(end, 'changedTouches', { value: [{ clientX: endX, clientY: endY }] })
  target.dispatchEvent(end)
}
function dispatchTouch(target: EventTarget, type: 'touchstart' | 'touchmove' | 'touchend', x: number, y: number) {
  const event = new Event(type, { bubbles: true })
  Object.defineProperty(event, type === 'touchend' ? 'changedTouches' : 'touches', { value: [{ clientX: x, clientY: y }] })
  target.dispatchEvent(event)
}

describe('mobile navigation drawer gestures and proxy pickers', () => {
  it('opens drawer with a right swipe and closes it with a left swipe on mobile widths', async () => {
    const originalWidth = window.innerWidth
    Object.defineProperty(window, 'innerWidth', { value: 390, configurable: true })
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { bindings: {} } })))
    const { pinia } = setupSession()
    const router = createPanelRouter(pinia, createMemoryHistory())
    await router.push('/tasks')
    const root = document.createElement('div')
    document.body.append(root)
    const app = createApp(AppShell).use(pinia).use(router)
    app.mount(root)
    apps.push(app)
    await nextTick()
    const drawer = root.querySelector<HTMLElement>('.sidebar')!
    expect(drawer.classList.contains('open')).toBe(false)

    // Swipe right from the left edge opens the drawer.
    dispatchSwipe(window, 12, 300, 120, 306)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(true)

    // Vertical or tiny movement must not close the drawer.
    dispatchSwipe(root.querySelector('.drawer-backdrop')!, 160, 200, 155, 400)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(true)

    // Swipe left closes the drawer again.
    dispatchSwipe(drawer, 220, 320, 100, 325)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    Object.defineProperty(window, 'innerWidth', { value: originalWidth, configurable: true })
  })

  it('opens from a safe page area but ignores controls, horizontal content and vertical movement', async () => {
    const originalWidth = window.innerWidth
    Object.defineProperty(window, 'innerWidth', { value: 390, configurable: true })
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { bindings: {} } })))
    const { pinia } = setupSession()
    const router = createPanelRouter(pinia, createMemoryHistory())
    await router.push('/tasks')
    const root = document.createElement('div')
    document.body.append(root)
    const app = createApp(AppShell).use(pinia).use(router)
    app.mount(root)
    apps.push(app)
    await nextTick()
    const page = root.querySelector<HTMLElement>('main')!
    const button = root.querySelector<HTMLButtonElement>('button')!
    const horizontal = document.createElement('div')
    horizontal.dataset.noDrawerSwipe = 'true'
    page.append(horizontal)
    const drawer = root.querySelector<HTMLElement>('.sidebar')!

    // Vertical scrolling with small horizontal drift must never start the drawer.
    dispatchSwipe(page, 12, 300, 30, 380, 20, 360)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    dispatchSwipe(page, 180, 300, 205, 380, 195, 360)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)

    dispatchSwipe(page, 180, 300, 276, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(true)
    dispatchSwipe(root.querySelector('.drawer-backdrop')!, 160, 200, 80, 204)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)

    dispatchSwipe(page, 180, 300, 300, 306)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(true)
    dispatchSwipe(root.querySelector('.drawer-backdrop')!, 160, 200, 80, 204)
    await nextTick()
    button.dispatchEvent(new Event('touchstart', { bubbles: true }))
    dispatchSwipe(button, 20, 300, 140, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)

    dispatchSwipe(horizontal, 180, 300, 320, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    dispatchSwipe(page, 180, 300, 310, 380, 190, 340)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    Object.defineProperty(window, 'innerWidth', { value: originalWidth, configurable: true })
  })

  it('moves the drawer with the finger and snaps open or closed on release', async () => {
    const originalWidth = window.innerWidth
    Object.defineProperty(window, 'innerWidth', { value: 390, configurable: true })
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { bindings: {} } })))
    const { pinia } = setupSession()
    const router = createPanelRouter(pinia, createMemoryHistory())
    await router.push('/tasks')
    const root = document.createElement('div'); document.body.append(root)
    const app = createApp(AppShell).use(pinia).use(router); app.mount(root); apps.push(app)
    await nextTick()
    const page = root.querySelector<HTMLElement>('main')!
    const drawer = root.querySelector<HTMLElement>('.sidebar')!
    vi.spyOn(performance, 'now').mockReturnValueOnce(1000).mockReturnValueOnce(1500).mockImplementation(() => Date.now())
    dispatchTouch(page, 'touchstart', 20, 300)
    dispatchTouch(page, 'touchmove', 80, 304)
    await nextTick()
    expect(drawer.style.transform).toContain('translate3d(-80.263')
    expect(drawer.classList.contains('dragging')).toBe(true)
    expect(drawer.style.transition).toBe('none')
    dispatchTouch(page, 'touchend', 80, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    dispatchSwipe(page, 180, 300, 310, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(true)
    dispatchSwipe(drawer, 220, 300, 200, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    dispatchSwipe(page, 12, 300, 36, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(true)
    dispatchTouch(drawer, 'touchstart', 220, 300)
    dispatchTouch(drawer, 'touchmove', 120, 304)
    await nextTick()
    expect(drawer.classList.contains('dragging')).toBe(true)
    dispatchTouch(drawer, 'touchend', 120, 304)
    await nextTick()
    expect(drawer.classList.contains('open')).toBe(false)
    Object.defineProperty(window, 'innerWidth', { value: originalWidth, configurable: true })
  })

  it('keeps the sidebar in the desktop layout', async () => {
    const originalWidth = window.innerWidth
    Object.defineProperty(window, 'innerWidth', { value: 1280, configurable: true })
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { bindings: {} } })))
    const { pinia } = setupSession()
    const router = createPanelRouter(pinia, createMemoryHistory())
    await router.push('/tasks')
    const root = document.createElement('div'); document.body.append(root)
    const app = createApp(AppShell).use(pinia).use(router); app.mount(root); apps.push(app)
    await nextTick()
    const drawer = root.querySelector<HTMLElement>('.sidebar')!
    expect(drawer.style.transform).toBe('')
    expect(drawer.classList.contains('open')).toBe(false)
    Object.defineProperty(window, 'innerWidth', { value: originalWidth, configurable: true })
  })

  it('locks text selection during page gestures but preserves editable controls', async () => {
    const originalWidth = window.innerWidth
    Object.defineProperty(window, 'innerWidth', { value: 390, configurable: true })
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: { bindings: {} } })))
    const { pinia } = setupSession()
    const router = createPanelRouter(pinia, createMemoryHistory())
    await router.push('/tasks')
    const root = document.createElement('div'); document.body.append(root)
    const app = createApp(AppShell).use(pinia).use(router); app.mount(root); apps.push(app)
    await nextTick()
    const page = root.querySelector<HTMLElement>('main')!
    const input = document.createElement('input'); page.append(input)
    dispatchTouch(page, 'touchstart', 180, 300)
    expect(document.documentElement.classList.contains('drawer-gesture-selection-lock')).toBe(true)
    dispatchTouch(page, 'touchend', 180, 300)
    expect(document.documentElement.classList.contains('drawer-gesture-selection-lock')).toBe(false)
    dispatchTouch(input, 'touchstart', 180, 300)
    expect(document.documentElement.classList.contains('drawer-gesture-selection-lock')).toBe(false)
    dispatchTouch(input, 'touchend', 180, 300)
    Object.defineProperty(window, 'innerWidth', { value: originalWidth, configurable: true })
  })

  it('excludes GitHub type from proxy management options and opens modal pickers in proxy overview', async () => {
    expect(proxyTypes).toEqual(['http', 'https', 'socks4', 'socks5', 'socks5h'])
    expect(proxyTypes).not.toContain('github')
    const httpProxy = { id: 'proxy_' + '1'.repeat(32), name: 'SOCKS5 节点', type: 'socks5', host: '127.0.0.1', port: 1080, username: '', password_set: false, url: '', enabled: true, revision: 1, task_count: 0, created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z' }
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/proxies')) return Response.json({ ok: true, data: { items: [httpProxy], page: 1, page_size: 20, total: 1 } })
      if (url.startsWith('/api/v1/service-proxies')) return Response.json({ ok: true, data: { bindings: { bots: httpProxy.id } } })
      if (url.startsWith('/api/v1/tasks')) return Response.json({ ok: true, data: { items: [], total: 0, page: 1, page_size: 100 } })
      return Response.json({ ok: true, data: {} })
    }))
    const { pinia } = setupSession()
    const router = createPanelRouter(pinia, createMemoryHistory())
    await router.push('/proxies?tab=proxies')
    const root = document.createElement('div')
    document.body.append(root)
    const app = createApp(ProxiesView).use(pinia).use(router)
    app.mount(root)
    apps.push(app)
    await vi.waitFor(() => expect(root.textContent).toContain('SOCKS5 节点'))
    root.querySelector<HTMLButtonElement>('button[aria-label="新建代理"]')!.click()
    await nextTick()
    const options = [...document.querySelectorAll<HTMLOptionElement>('#proxy-type option')].map(o => o.value)
    expect(options).toEqual(['http', 'https', 'socks4', 'socks5', 'socks5h'])
    expect(document.querySelector('#proxy-url')).toBeNull()

    // Overview bindings now use modal dialogs instead of raw <select> dropdowns.
    const overviewApp = createApp(ProxyOverviewView).use(pinia).use(router)
    const overviewRoot = document.createElement('div')
    document.body.append(overviewRoot)
    overviewApp.mount(overviewRoot)
    apps.push(overviewApp)
    await vi.waitFor(() => expect(overviewRoot.querySelectorAll('.service-proxy-box .proxy-modal-trigger').length).toBe(4))
    expect(overviewRoot.querySelector('.service-proxy-box select')).toBeNull()
  })

  it('loads all network proxies, preserves the selected binding, and rolls back a failed save', async () => {
    const makeProxy = (n: number) => ({
      id: 'proxy_' + n.toString(16).padStart(32, '0'), name: `节点 ${n}`, type: 'socks5', host: '127.0.0.1', port: 1080,
      username: '', password_set: false, url: '', enabled: true, revision: 1, task_count: 0,
      created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z',
    })
    const items = Array.from({ length: 21 }, (_, i) => makeProxy(i + 1))
    let bindings = { panel_update: '' }
    let failNextSave = false
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.startsWith('/api/v1/proxies')) {
        const page = new URL(url, 'http://localhost').searchParams.get('page') || '1'
        const n = Number(page)
        return Response.json({ ok: true, data: { items: n === 1 ? items.slice(0, 20) : items.slice(20), page: n, page_size: 20, total: items.length } })
      }
      if (url === '/api/v1/service-proxies' && init?.method === 'PUT') {
        if (failNextSave) { failNextSave = false; return new Response(JSON.stringify({ ok: false, error: { message: '保存失败' } }), { status: 400 }) }
        bindings = JSON.parse(String(init.body)).bindings
        return Response.json({ ok: true, data: { bindings } })
      }
      if (url === '/api/v1/service-proxies') return Response.json({ ok: true, data: { bindings } })
      return Response.json({ ok: true, data: {} })
    }))
    const { pinia } = setupSession()
    setActivePinia(pinia)
    await ensureProxyCache(true)
    const root = document.createElement('div')
    document.body.append(root)
    const app = createApp(GithubAccelSelect, { scope: 'panel_update', label: '面板更新' }).use(pinia)
    app.mount(root)
    apps.push(app)
    await vi.waitFor(() => expect(root.querySelector('.proxy-modal-trigger')?.textContent).toContain('直连'))
    root.querySelector<HTMLButtonElement>('.proxy-modal-trigger')!.click()
    await vi.waitFor(() => expect(document.body.textContent).toContain('代理共 21 项，第 1 / 3 页'))
    document.body.querySelector<HTMLButtonElement>('button[aria-label="下一页代理"]')!.click()
    await nextTick()
    expect(document.body.textContent).toContain('节点 20')
    const node20 = [...document.body.querySelectorAll<HTMLInputElement>('input[type="radio"]')].find(input => input.parentElement?.textContent?.includes('节点 20'))!
    node20.click()
    await vi.waitFor(() => expect(root.textContent).toContain('节点 20'))
    failNextSave = true
    root.querySelector<HTMLButtonElement>('.proxy-modal-trigger')!.click()
    await vi.waitFor(() => expect(document.body.textContent).toContain('节点 20'))
    const direct = [...document.body.querySelectorAll<HTMLInputElement>('input[type="radio"]')].find(input => input.parentElement?.textContent?.includes('直连'))!
    direct.click()
    await vi.waitFor(() => expect(root.textContent).toContain('保存失败'))
    expect(root.textContent).toContain('节点 20')
  })
})
