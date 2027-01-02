import { expect, it } from 'vitest'
import { createApp, h, nextTick, ref } from 'vue'
import ModalCard from '../../../web/src/components/ModalCard.vue'
import ConfirmDialog from '../../../web/src/components/ConfirmDialog.vue'

it('keeps focus inside the current dialog and returns to each opener on Escape', async () => {
  const root = document.createElement('div')
  root.id = 'app'
  document.body.append(root)
  const visible = ref(false)
  const confirming = ref(false)
  const app = createApp({ render: () => [
    h('button', { onClick: () => { visible.value = true } }, 'open'),
    visible.value && h(ModalCard, { title: 'Edit', onClose: () => { visible.value = false } }, () => [
      h('input'), h('button', { onClick: () => { confirming.value = true } }, 'remove'), h('input', { disabled: true }),
    ]),
    confirming.value && h(ConfirmDialog, { title: 'Remove', target: 'item', version: '1', confirmLabel: 'OK', onCancel: () => { confirming.value = false } }),
  ] })
  const key = (key: string, shiftKey = false) => document.activeElement?.dispatchEvent(new KeyboardEvent('keydown', { key, shiftKey, bubbles: true, cancelable: true }))
  try {
    app.mount(root)
    const opener = root.querySelector('button')!
    opener.focus()
    opener.click()
    await nextTick()
    const dialog = document.querySelector('[role=dialog]')!
    const [first, last] = dialog.querySelectorAll('button')
    expect(root.hasAttribute('inert')).toBe(true)
    expect(dialog.contains(document.activeElement)).toBe(true)
    first!.focus()
    key('Tab', true)
    expect(document.activeElement).toBe(last)
    key('Tab')
    expect(document.activeElement).toBe(first)
    last!.focus()
    last!.click()
    await nextTick()
    expect(dialog.closest('[inert]')).not.toBeNull()
    expect(document.activeElement?.closest('[role=alertdialog]')).toBeTruthy()
    key('Escape')
    await nextTick()
    expect(document.activeElement).toBe(last)
    expect(root.hasAttribute('inert')).toBe(true)
    key('Escape')
    await nextTick()
    expect(root.hasAttribute('inert')).toBe(false)
    expect(document.activeElement).toBe(opener)
  } finally { app.unmount(); root.remove() }
})
