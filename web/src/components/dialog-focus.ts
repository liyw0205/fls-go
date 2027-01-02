import { onBeforeUnmount, onMounted, ref, useTemplateRef, watch, type Ref } from 'vue'

// Teleported confirmations can sit above an editor. Only the top layer is interactive.
interface Layer {
  dialog: HTMLElement
  opener: HTMLElement | null
  // Elements this dialog made inert. Each layer releases exactly what it held,
  // so a confirmation closed over an editor leaves the editor usable again.
  inert: HTMLElement[]
}
const layers: Layer[] = []
// An element can sit beside several stacked dialogs (the page behind a modal
// that opened a confirmation). It stays inert until the last one releases it.
const inerted = new Map<HTMLElement, { count: number; preexisting: boolean }>()

function holdInert(element: HTMLElement) {
  const current = inerted.get(element)
  if (current) current.count++
  else inerted.set(element, { count: 1, preexisting: element.hasAttribute('inert') })
  element.setAttribute('inert', '')
}

function releaseInert(element: HTMLElement) {
  const current = inerted.get(element)
  if (!current) return
  if (--current.count > 0) return
  inerted.delete(element)
  if (!current.preexisting) element.removeAttribute('inert')
}

function controls(root: HTMLElement) {
  return Array.from(root.querySelectorAll<HTMLElement>('button,input,select,textarea,a[href],[tabindex],[contenteditable=true]'))
    .filter(el => el.tabIndex >= 0 && !el.matches(':disabled') && !el.closest('[hidden],[inert]') &&
      (el.checkVisibility?.({ visibilityProperty: true }) ?? true))
}

// Everything beside the dialog, at every level up to <body>. Works for a
// Teleport (the dialog is a body child) and for a dialog rendered in place
// inside the page, without assuming one particular wrapper element.
function outsideElements(dialog: HTMLElement) {
  const outside: HTMLElement[] = []
  let node: HTMLElement | null = dialog
  while (node && node !== document.body) {
    const parent: HTMLElement | null = node.parentElement
    if (!parent) break
    for (const child of Array.from(parent.children)) {
      if (child !== node && child instanceof HTMLElement) outside.push(child)
    }
    node = parent
  }
  return outside
}

function register(dialog: HTMLElement, initial?: HTMLElement | null) {
  const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
  const inert = outsideElements(dialog)
  for (const element of inert) holdInert(element)
  const below = layers.at(-1)
  if (below) {
    holdInert(below.dialog)
    inert.push(below.dialog)
  }
  if (!dialog.hasAttribute('tabindex')) dialog.setAttribute('tabindex', '-1')
  const layer: Layer = { dialog, opener, inert }
  layers.push(layer)
  ;(initial ?? controls(dialog)[0] ?? dialog).focus({ preventScroll: true })
  return layer
}

function unregister(layer: Layer) {
  const index = layers.findIndex(item => item.dialog === layer.dialog)
  if (index < 0) return
  layers.splice(index, 1)
  for (const element of layer.inert) releaseInert(element)
  const above = layers[index]
  if (above) {
    // A dialog opened on top of this one keeps the page inert; its own focus
    // target takes over from here.
    if (above.opener && layer.dialog.contains(above.opener)) above.opener = layer.opener
    return
  }
  if (layer.opener?.isConnected && !layer.opener.matches(':disabled')) layer.opener.focus()
  else layers.at(-1)?.dialog.focus()
}

function keydownFor(dialog: HTMLElement, close: () => void) {
  return (event: KeyboardEvent) => {
    if (event.defaultPrevented || event.isComposing || layers.at(-1)?.dialog !== dialog) return
    if (event.key === 'Escape') {
      event.preventDefault()
      event.stopPropagation()
      close()
    } else if (event.key === 'Tab') {
      const items = controls(dialog)
      const start = event.shiftKey ? items[0] : items.at(-1)
      if (document.activeElement === start || !items.includes(document.activeElement as HTMLElement)) {
        event.preventDefault()
        const target = (event.shiftKey ? items.at(-1) : items[0]) ?? dialog
        target.focus()
      }
    }
  }
}

// Shared dialogs (ModalCard, ConfirmDialog) keep the dialog element as a child.
export function useDialogFocus(close: () => void, initial?: Ref<HTMLElement | null>) {
  const dialog = useTemplateRef<HTMLElement>('dialog')
  let layer: ReturnType<typeof register> | null = null
  let listener: ((event: KeyboardEvent) => void) | null = null
  onMounted(() => {
    const element = dialog.value!
    layer = register(element, initial?.value)
    listener = keydownFor(element, close)
  })
  onBeforeUnmount(() => {
    if (layer) unregister(layer)
    layer = null
    listener = null
  })
  function keydown(event: KeyboardEvent) {
    if (!listener) return
    listener(event)
  }
  return keydown
}

// Dialogs that keep their own markup and scoped styles (conditional overlays
// rendered in place) bind this to the dialog element with v-if.
export function useDialogLayer(close: () => void) {
  const dialog = ref<HTMLElement | null>(null)
  let layer: ReturnType<typeof register> | null = null
  let listener: ((event: KeyboardEvent) => void) | null = null
  const release = () => {
    if (layer) unregister(layer)
    layer = null
    listener = null
  }
  watch(dialog, element => {
    release()
    if (!element) return
    layer = register(element)
    listener = keydownFor(element, close)
  }, { flush: 'post' })
  onBeforeUnmount(release)
  function keydown(event: KeyboardEvent) {
    if (!listener) return
    listener(event)
  }
  return { dialog, keydown }
}
