import { onBeforeUnmount, onMounted, useTemplateRef, type Ref } from 'vue'

// Teleported confirmations can sit above an editor. Only the top layer is interactive.
const layers: Array<{ element: HTMLElement; opener: HTMLElement | null }> = []
let appWasInert = false

function controls(root: HTMLElement) {
  return Array.from(root.querySelectorAll<HTMLElement>('button,input,select,textarea,a[href],[tabindex],[contenteditable=true]'))
    .filter(el => el.tabIndex >= 0 && !el.matches(':disabled') && !el.closest('[hidden],[inert]') &&
      (el.checkVisibility?.({ visibilityProperty: true }) ?? true))
}

export function useDialogFocus(close: () => void, initial?: Ref<HTMLElement | null>) {
  const dialog = useTemplateRef<HTMLElement>('dialog')
  onMounted(() => {
    const element = dialog.value!
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const app = document.getElementById('app')
    if (!layers.length) {
      appWasInert = !!app?.hasAttribute('inert')
      app?.setAttribute('inert', '')
    }
    layers.at(-1)?.element.setAttribute('inert', '')
    layers.push({ element, opener })
    const target = initial?.value ?? controls(element)[0] ?? element
    target.focus({ preventScroll: true })
  })
  onBeforeUnmount(() => {
    const index = layers.findIndex(layer => layer.element === dialog.value)
    if (index < 0) return
    const [layer] = layers.splice(index, 1)
    const above = layers[index]
    if (above) {
      if (above.opener && layer!.element.contains(above.opener)) above.opener = layer!.opener
      return
    }
    const previous = layers.at(-1)?.element
    previous?.removeAttribute('inert')
    if (!previous && !appWasInert) document.getElementById('app')?.removeAttribute('inert')
    if (layer?.opener?.isConnected && !layer.opener.matches(':disabled')) layer.opener.focus()
    else previous?.focus()
  })
  function keydown(event: KeyboardEvent) {
    const element = dialog.value
    if (!element || event.defaultPrevented || event.isComposing || layers.at(-1)?.element !== element) return
    if (event.key === 'Escape') {
      event.preventDefault()
      event.stopPropagation()
      close()
    } else if (event.key === 'Tab') {
      const items = controls(element)
      const start = event.shiftKey ? items[0] : items.at(-1)
      if (document.activeElement === start || !items.includes(document.activeElement as HTMLElement)) {
        event.preventDefault()
        const target = (event.shiftKey ? items.at(-1) : items[0]) ?? element
        target.focus()
      }
    }
  }
  return keydown
}
