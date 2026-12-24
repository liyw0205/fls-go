import { afterEach, expect, it } from 'vitest'
import { createApp, h, nextTick, reactive, type App } from 'vue'
import SecretPatchField from '../../../../web/src/components/SecretPatchField.vue'

const apps: App[] = []

async function mount(options: { existing?: boolean; mode?: 'keep' | 'replace' | 'clear'; value?: string; multiline?: boolean; allowEmpty?: boolean } = {}) {
  const state = reactive({ value: options.value ?? '', mode: options.mode ?? 'keep' })
  const root = document.createElement('div')
  document.body.append(root)
  const app = createApp({ render: () => h(SecretPatchField, {
    id: 'test-secret', label: '测试密码', existing: options.existing ?? false, multiline: options.multiline, allowEmpty: options.allowEmpty ?? true,
    modelValue: state.value, mode: state.mode,
    'onUpdate:modelValue': (value: string) => { state.value = value },
    'onUpdate:mode': (mode: 'keep' | 'replace' | 'clear') => { state.mode = mode },
  }) })
  app.mount(root)
  apps.push(app)
  await nextTick()
  return {
    root, state,
    input: () => root.querySelector<HTMLInputElement>('#test-secret')!,
    empty: () => root.querySelector<HTMLInputElement>('#test-secret-empty')!,
  }
}

afterEach(() => { apps.splice(0).forEach(app => app.unmount()); document.body.replaceChildren() })

it('first-time fields start as no password and never remove the disabled input', async () => {
  const view = await mount()
  expect(view.empty().checked).toBe(true)
  expect(view.input().disabled).toBe(true)
  expect(view.input().type).toBe('password')
  expect(view.root.textContent).toContain('保存后不设置此值')
  expect(view.root.querySelector('#test-secret')).not.toBeNull()
  expect(view.state.mode).toBe('keep')
})

it('leaves an existing secret unchanged when blank and replaces it when typed', async () => {
  const view = await mount({ existing: true })
  expect(view.empty().checked).toBe(false)
  expect(view.input().disabled).toBe(false)
  expect(view.input().placeholder).toBe('留空表示保持不变')
  view.input().dispatchEvent(new Event('blur'))
  await nextTick()
  expect(view.state.mode).toBe('keep')
  expect(view.state.value).toBe('')
  view.input().value = 'synthetic-secret'
  view.input().dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  expect(view.state.mode).toBe('replace')
  expect(view.state.value).toBe('synthetic-secret')
  view.input().value = ''
  view.input().dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  expect(view.state.mode).toBe('keep')
})

it('clears an existing secret when the no-password checkbox is checked', async () => {
  const view = await mount({ existing: true })
  view.empty().checked = true
  view.empty().dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  expect(view.state.mode).toBe('clear')
  expect(view.input().disabled).toBe(true)
  expect(view.root.textContent).toContain('保存后将清除现有内容')
})

it('auto-checks no password when a first-time field is left blank after blur', async () => {
  const view = await mount()
  view.empty().checked = false
  view.empty().dispatchEvent(new Event('change', { bubbles: true }))
  await nextTick()
  expect(view.input().disabled).toBe(false)
  view.input().dispatchEvent(new Event('blur'))
  await nextTick()
  expect(view.empty().checked).toBe(true)
  expect(view.state.mode).toBe('clear')
  expect(view.input().disabled).toBe(true)
})

it('required secrets never offer a no-password option', async () => {
  const view = await mount({ allowEmpty: false })
  expect(view.root.querySelector('#test-secret-empty')).toBeNull()
  expect(view.input().disabled).toBe(false)
  expect(view.input().required).toBe(true)
  expect(view.root.textContent).toContain('必填，填写后保存即生效')
})

it('required existing secrets stay optional to update and require a value only when replacing', async () => {
  const view = await mount({ allowEmpty: false, existing: true })
  expect(view.root.querySelector('#test-secret-empty')).toBeNull()
  expect(view.input().disabled).toBe(false)
  expect(view.input().required).toBe(false)
  view.input().value = 'new-required-secret'
  view.input().dispatchEvent(new Event('input', { bubbles: true }))
  await nextTick()
  expect(view.state.mode).toBe('replace')
  expect(view.input().required).toBe(true)
})
