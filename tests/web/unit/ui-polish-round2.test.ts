import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '../../../web/src/api'
import { installButtonFeedback, hideHint } from '../../../web/src/button-feedback'
import { useSessionStore } from '../../../web/src/session'
import FileEditor from '../../../web/src/components/FileEditor.vue'
import { fileFixture } from '../fixtures/file-fixture'

afterEach(() => {
  hideHint()
  localStorage.clear(); sessionStorage.clear(); document.body.replaceChildren()
  vi.unstubAllGlobals(); vi.useRealTimers(); vi.restoreAllMocks(); api.invalidateSession()
})

it('shows a hint bubble on long press and hides it immediately on release', async () => {
  vi.useFakeTimers()
  const btn = document.createElement('button')
  btn.type = 'button'
  btn.className = 'icon-button'
  btn.title = '刷新面板设置'
  btn.setAttribute('aria-label', '刷新面板设置')
  btn.textContent = 'R'
  btn.getBoundingClientRect = () => ({ left: 100, right: 136, top: 100, bottom: 136, width: 36, height: 36, x: 100, y: 100, toJSON: () => ({}) } as DOMRect)
  document.body.append(btn)
  const uninstall = installButtonFeedback()
  try {
    btn.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0, clientX: 110, clientY: 110 }))
    expect(document.querySelector('.press-hint-bubble')).toBeNull()
    await vi.advanceTimersByTimeAsync(340)
    const bubble = document.querySelector('.press-hint-bubble')
    expect(bubble?.textContent).toBe('刷新面板设置')
    expect(bubble?.classList.contains('visible')).toBe(true)
    document.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, clientX: 110, clientY: 110 }))
    await vi.runAllTimersAsync()
    expect(document.querySelector('.press-hint-bubble')).toBeNull()
  } finally { uninstall() }
})

it('formats bytes with units and paginates scripts longer than 1500 lines without losing edits', async () => {
  const lines = Array.from({ length: 1605 }, (_, i) => `echo line_${i + 1}`)
  const content = lines.join('\n')
  const bytes = new TextEncoder().encode(content).length
  const filePayload = fileFixture({ path: 'demo/big.sh', name: 'big.sh', size: bytes, content })
  const pinia = createPinia(), session = useSessionStore(pinia)
  session.initialized = true; session.instanceId = 'inst-1'; session.status = 'ready'
  session.session = { subject: 'admin', verification: 'verified', csrf_token: '1'.repeat(64), expires_at: new Date(Date.now() + 3600000).toISOString() }
  api.csrf = session.session.csrf_token
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ok: true, data: filePayload })))
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: { template: '<div />' } }] })
  await router.push('/')
  const root = document.createElement('div'); document.body.append(root)
  const app = createApp(FileEditor, { path: 'demo/big.sh' }).use(pinia).use(router)
  app.mount(root)
  try {
    await vi.waitFor(() => expect(root.textContent).toContain('KB'))
    expect(root.querySelector('.pager-bar')).not.toBeNull()
    expect(root.textContent).toContain('共 1605 行')
    const textarea = root.querySelector<HTMLTextAreaElement>('#file-content')!
    expect(textarea.value.split('\n').length).toBe(1500)
    // Edit a line on page 2 and verify it merges into the full draft
    root.querySelector<HTMLButtonElement>('[aria-label="下一页文件内容"]')!.click()
    await nextTick()
    expect(textarea.value).toContain('echo line_1501')
    textarea.value = textarea.value.replace('echo line_1501', 'echo edited_1501')
    textarea.dispatchEvent(new Event('input', { bubbles: true }))
    await nextTick()
    root.querySelector<HTMLButtonElement>('[aria-label="上一页文件内容"]')!.click()
    await nextTick()
    root.querySelector<HTMLButtonElement>('[aria-label="下一页文件内容"]')!.click()
    await nextTick()
    expect(textarea.value).toContain('echo edited_1501')
  } finally { app.unmount(); root.remove() }
})
