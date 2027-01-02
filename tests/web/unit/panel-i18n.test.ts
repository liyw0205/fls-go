import { afterEach, expect, it, vi } from 'vitest'
import { createPinia } from 'pinia'
import { createApp, nextTick, type App } from 'vue'
import { setLocale } from '../../../web/src/i18n'
import TaskEnvEditor from '../../../web/src/components/TaskEnvEditor.vue'
import ServiceView from '../../../web/src/views/ServiceView.vue'

let app: App | undefined
afterEach(() => {
  app?.unmount()
  document.body.replaceChildren()
  setLocale('zh-CN')
  vi.unstubAllGlobals()
})

it('switches task variable controls and validation without translating or clearing user input', async () => {
  const root = document.createElement('div')
  document.body.append(root)
  app = createApp(TaskEnvEditor, { keys: ['TOKEN'] })
  const editor = app.mount(root) as unknown as { validate(): boolean }
  root.querySelector<HTMLButtonElement>('.task-env-actions button')!.click()
  await nextTick()
  const key = root.querySelector<HTMLInputElement>('[aria-label="新环境变量名"]')!
  key.value = '任务'
  key.dispatchEvent(new Event('input'))
  expect(editor.validate()).toBe(false)
  await nextTick()
  expect(root.querySelector('[role="alert"]')?.textContent).toContain('变量名“任务”无效')
  setLocale('en-US')
  await nextTick()
  expect(root.querySelector<HTMLInputElement>('[aria-label="New variable name"]')?.value).toBe('任务')
  expect(root.querySelector('[role="alert"]')?.textContent).toContain('Invalid variable name “任务”')
  expect(root.querySelector('[aria-label="Delete variable TOKEN"]')).toBeTruthy()
  setLocale('zh-CN')
  await nextTick()
  expect(root.querySelector('[role="alert"]')?.textContent).toContain('变量名“任务”无效')
})

it('keeps an existing HTTP error localized when switching languages without another service request', async () => {
  const request = vi.fn(async () => new Response('', { status: 503 }))
  vi.stubGlobal('fetch', request)
  const root = document.createElement('div')
  app = createApp(ServiceView).use(createPinia())
  app.mount(root)
  await vi.waitFor(() => expect(root.querySelector('[role="alert"]')?.textContent).toContain('状态码 503'))
  setLocale('en-US')
  await nextTick()
  expect(root.querySelector('[aria-label="Service status"]')).toBeTruthy()
  expect(root.querySelector('[role="alert"]')?.textContent).toBe('Service check failed (HTTP 503).')
  expect(request).toHaveBeenCalledTimes(1)
})
