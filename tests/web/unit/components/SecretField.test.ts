import { afterEach, expect, it } from 'vitest'
import { createApp, h, nextTick, reactive, type App } from 'vue'
import SecretField from '../../../../web/src/components/SecretField.vue'

const apps: App[] = []
async function mount(options: { mode?: 'input' | 'keep' | 'clear'; value?: string; allowClear?: boolean; disabled?: boolean } = {}) {
  const state = reactive({ value: options.value ?? '', mode: options.mode ?? 'input', touched: false })
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp({ render: () => h(SecretField, {
    label: '测试机密', id: 'test-secret', modelValue: state.value, mode: state.mode, touched: state.touched,
    allowClear: options.allowClear, disabled: options.disabled, minlength: 8, required: true,
    'onUpdate:modelValue': (value: string) => { state.value = value },
    'onUpdate:mode': (mode: 'input' | 'keep' | 'clear') => { state.mode = mode },
    'onUpdate:touched': (touched: boolean) => { state.touched = touched },
  }) })
  app.mount(root)
  apps.push(app)
  await nextTick()
  const input = root.querySelector<HTMLInputElement>('input')!
  const button = (name: string) => root.querySelector<HTMLButtonElement>(`[aria-label="${name}"]`)!
  return { app, root, state, input, button }
}

afterEach(() => { apps.splice(0).forEach(app => app.unmount()); document.body.replaceChildren() })

it('retains an existing secret without displaying or requiring its value', async () => {
  const view = await mount({ mode: 'keep' })
  expect(view.input.value).toBe('')
  expect(view.input.required).toBe(false)
  expect(view.input.placeholder).toBe('未修改，保留现有值')
  expect(view.button('显示输入').disabled).toBe(true)
  expect(view.root.querySelector('[role="alert"]')).toBeNull()
  view.input.value = 'synthetic-secret'
  view.input.dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  expect(view.state.mode).toBe('input')
  expect(view.state.value).toBe('synthetic-secret')
})

it('toggles masking with accessible labels without persisting the input', async () => {
  const view = await mount({ value: 'synthetic-secret' })
  expect(view.input.type).toBe('password')
  view.button('显示输入').click()
  await nextTick()
  expect(view.input.type).toBe('text')
  view.button('隐藏输入').click()
  await nextTick()
  expect(view.input.type).toBe('password')
  expect(view.input.autocomplete).toBe('off')
})

it('explicitly clears, masks and focuses the field, then permits reverting to keep', async () => {
  const view = await mount({ value: 'synthetic-secret', allowClear: true })
  view.button('显示输入').click()
  await nextTick()
  view.button('清除机密').click()
  await nextTick()
  expect(view.state.value).toBe('')
  expect(view.state.mode).toBe('clear')
  expect(view.input.type).toBe('password')
  expect(document.activeElement).toBe(view.input)
  expect(view.input.required).toBe(false)
  expect(view.root.querySelector('[role="alert"]')).toBeNull()
  expect(view.root.textContent).toContain('保存后将清除现有值')
  view.root.querySelector<HTMLButtonElement>('.text-button')!.click()
  await nextTick()
  expect(view.state.mode).toBe('keep')
  expect(view.input.value).toBe('')
})

it('disables secret controls and connects validation feedback to the input', async () => {
  const view = await mount({ value: 'short', disabled: true, allowClear: true })
  expect(view.input.disabled).toBe(true)
  expect(view.button('显示输入').disabled).toBe(true)
  expect(view.button('清除机密').disabled).toBe(true)
  view.state.touched = true
  await nextTick()
  expect(view.input.getAttribute('aria-invalid')).toBe('true')
  expect(view.input.getAttribute('aria-describedby')).toBe('test-secret-error')
  expect(view.root.querySelector('[role="alert"]')?.textContent).toContain('8')
})

it('removes the secret from its owner when unmounted', async () => {
  const view = await mount({ value: 'synthetic-secret' })
  view.app.unmount()
  apps.splice(apps.indexOf(view.app), 1)
  expect(view.state.value).toBe('')
})
