import { afterEach, describe, expect, it, vi } from 'vitest'
import { createApp, h, nextTick, type App } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import PanelUpdateCard from '../../../web/src/components/PanelUpdateCard.vue'
import { api } from '../../../web/src/api'

let app: App | undefined

afterEach(() => {
  app?.unmount()
  app = undefined
  document.body.replaceChildren()
  vi.unstubAllGlobals()
  api.csrf = ''
})

describe('PanelUpdateCard', () => {
  it('loads releases and sources and shows changelog and start gating', async () => {
    setActivePinia(createPinia())
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      const json = (data: unknown) => new Response(JSON.stringify({ ok: true, data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.includes('/panel-update/releases')) return json([{ tag_name: 'v0.1.0-dev.27', body: '1. 支持面板在线更新\n2. 新增加速源', prerelease: true, published_at: '', html_url: '' }])
      if (url.includes('/panel-update/sources')) return new Response(JSON.stringify({ ok: true, data: [{ id: 'direct', name: 'GitHub 直连', base: '' }, { id: 'gh-proxy', name: 'gh-proxy 加速', base: 'https://gh-proxy.com/' }], custom: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.includes('/panel-update/state')) return json({ id: '', phase: 'idle', version: '', bytes: 0, total: 0 })
      if (url.endsWith('/panel-update')) return json({ current: '0.1.0-dev.26', latest: 'v0.1.0-dev.27', available: true, current_tag: 'v0.1.0-dev.26', installable: true })
      return json({})
    })
    vi.stubGlobal('fetch', fetchMock)
    const root = document.createElement('div')
    document.body.append(root)
    app = createApp(h(PanelUpdateCard))
    app.mount(root)
    await new Promise(r => setTimeout(r, 50))
    await nextTick()
    expect(root.textContent).toContain('更新日志（v0.1.0-dev.27）')
    expect(root.textContent).toContain('面板更新源/代理')
    expect(root.textContent).not.toContain('GitHub 下载加速源')
    expect(root.querySelector('.proxy-modal-trigger')).not.toBeNull()
    // Dedicated accelerator dialog exposes built-in sources, direct connection and network proxies.
    root.querySelector<HTMLButtonElement>('.proxy-modal-trigger')!.click()
    await nextTick()
    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"][aria-modal="true"]')!
    expect(dialog.textContent).toContain('内置 GitHub 加速源')
    expect(dialog.textContent).toContain('直连（不使用代理或加速源）')
    expect(dialog.textContent).toContain('gh-proxy.com 加速')
    document.body.querySelector<HTMLButtonElement>('button[aria-label="关闭加速源选择"]')!.click()
    await nextTick()
    const startButton = [...root.querySelectorAll('button')].find(b => b.textContent?.includes('立即更新并重启'))!
    const viewBtn = root.querySelector<HTMLButtonElement>('button[aria-label="查看完整更新日志"]')!
    viewBtn.click()
    await nextTick()
    expect(document.body.querySelector('.markdown-body')?.textContent).toContain('支持面板在线更新')
    document.body.querySelector<HTMLButtonElement>('button[aria-label="关闭更新日志"]')?.click()
    expect(startButton.disabled).toBe(true)
    const checkbox = root.querySelector<HTMLInputElement>('input[type="checkbox"]')!
    checkbox.checked = true
    checkbox.dispatchEvent(new Event('change', { bubbles: true }))
    await nextTick()
    expect(startButton.disabled).toBe(false)
  })
})
