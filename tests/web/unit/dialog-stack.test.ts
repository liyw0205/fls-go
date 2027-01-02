import { expect, it } from 'vitest'
import { createApp, defineComponent, h, nextTick, ref } from 'vue'
import ModalCard from '../../../web/src/components/ModalCard.vue'
import ConfirmDialog from '../../../web/src/components/ConfirmDialog.vue'

// A dialog that opens a confirmation over itself must hand the editor back
// usable after the confirmation closes. Each layer releases only what it held,
// so the nested inert markers cannot leak and leave the page permanently dead.
it('restores the underlying dialog after a stacked confirmation closes', async () => {
  const root = document.createElement('div')
  root.id = 'app'
  document.body.append(root)
  const visible = ref(false)
  const confirming = ref(false)
  const editor = ref<HTMLElement | null>(null)
  const app = createApp(defineComponent({
    render: () => [
      h('button', { onClick: () => { visible.value = true } }, 'open'),
      visible.value && h(ModalCard, { title: 'Edit', onClose: () => { visible.value = false } }, () => [
        h('input', { ref: (el: unknown) => { editor.value = el as HTMLElement | null } }),
        h('button', { onClick: () => { confirming.value = true } }, 'remove'),
      ]),
      confirming.value && h(ConfirmDialog, { title: 'Remove', target: 'item', version: '1', confirmLabel: 'OK', onCancel: () => { confirming.value = false } }),
    ],
  }))
  try {
    app.mount(root)
    const opener = root.querySelector('button')!
    opener.focus()
    opener.click()
    await nextTick()
    const dialog = document.querySelector('[role=dialog]')!
    const remove = dialog.querySelectorAll('button')[1]!
    remove.click()
    await nextTick()
    const confirm = document.querySelector('[role=alertdialog]')!
    expect(confirm).not.toBeNull()
    expect(dialog.hasAttribute('inert')).toBe(true)
    // Close the confirmation by its cancel path, not by Escape.
    confirm.querySelectorAll('button')[0]!.click()
    await nextTick()
    expect(document.querySelector('[role=alertdialog]')).toBeNull()
    expect(dialog.hasAttribute('inert')).toBe(false)
    expect(root.hasAttribute('inert')).toBe(true)
    // The editor still accepts focus and clicks after the stack unwinds.
    const input = dialog.querySelector('input')!
    input.focus()
    expect(document.activeElement).toBe(input)
    editor.value?.click()
    expect(remove.disabled).toBe(false)
  } finally { app.unmount(); root.remove() }
})
