import { afterEach, expect, it, vi } from 'vitest'
import { createApp, h, nextTick, ref, type App } from 'vue'
import ToastStack from '../../../../web/src/components/ToastStack.vue'

const apps: App[] = []

afterEach(() => {
  apps.splice(0).forEach(app => app.unmount())
  document.body.replaceChildren()
  vi.useRealTimers()
})

async function flush() {
  await nextTick()
  await Promise.resolve()
  await nextTick()
}

async function mount(content: () => unknown) {
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp({ render: () => h(ToastStack, null, { default: content }) })
  app.mount(root)
  apps.push(app)
  await flush()
  return root
}

it('hides a plain toast after 5 seconds and shows it again when a new message arrives', async () => {
  vi.useFakeTimers()
  const message = ref('已保存')
  const root = await mount(() => h('p', { class: 'success' }, message.value))
  const stack = () => root.querySelector<HTMLElement>('.toast-stack')!
  expect(stack().style.display).not.toBe('none')
  vi.advanceTimersByTime(5000)
  await flush()
  expect(stack().style.display).toBe('none')
  message.value = '已复制'
  await flush()
  expect(stack().style.display).not.toBe('none')
  expect(stack().textContent).toContain('已复制')
})

it('keeps a toast with recovery actions available beyond 5 seconds', async () => {
  vi.useFakeTimers()
  const root = await mount(() => h('section', [h('p', '写入结果不确定'), h('button', { type: 'button' }, '查看操作记录')]))
  vi.advanceTimersByTime(5000)
  await flush()
  expect(root.querySelector<HTMLElement>('.toast-stack')!.style.display).not.toBe('none')
})

it('does not schedule hiding while the toast stack is empty', async () => {
  vi.useFakeTimers()
  const root = await mount(() => null)
  vi.advanceTimersByTime(5000)
  await flush()
  expect(root.querySelector<HTMLElement>('.toast-stack')!.style.display).not.toBe('none')
})
