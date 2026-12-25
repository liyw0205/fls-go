import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '../../../web/src/api'
import { installButtonFeedback, stopPressFeedback } from '../../../web/src/button-feedback'
import { useSessionStore } from '../../../web/src/session'
import FileEditor from '../../../web/src/components/FileEditor.vue'
import { fileFixture } from '../fixtures/file-fixture'

afterEach(() => {
  stopPressFeedback()
  localStorage.clear(); sessionStorage.clear(); document.body.replaceChildren()
  vi.unstubAllGlobals(); vi.useRealTimers(); vi.restoreAllMocks(); api.invalidateSession()
})

it('scales icon content down on long press without spinning and restores on release', async () => {
  vi.useFakeTimers()
  const btn = document.createElement('button')
  btn.type = 'button'
  btn.className = 'icon-button'
  btn.innerHTML = '<svg></svg>'
  document.body.append(btn)
  const uninstall = installButtonFeedback()
  try {
    btn.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0, clientX: 110, clientY: 110 }))
    expect(btn.classList.contains('is-long-holding')).toBe(false)
    await vi.advanceTimersByTimeAsync(300)
    expect(btn.classList.contains('is-long-holding')).toBe(true)
    expect(btn.classList.contains('is-long-rotating')).toBe(false)
    document.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, clientX: 110, clientY: 110 }))
    await vi.runAllTimersAsync()
    expect(btn.classList.contains('is-long-holding')).toBe(false)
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
