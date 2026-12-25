// Focus only non-typing controls automatically so mobile soft keyboards never pop up
// unless the user explicitly taps an input or textarea.
export function focusSafe(el: HTMLElement | null | undefined): void {
  if (!el) return
  const tag = el.tagName.toUpperCase()
  if (tag === 'TEXTAREA' || tag === 'SELECT') return
  if (tag === 'INPUT') {
    const type = (el as HTMLInputElement).type
    if (!['button', 'submit', 'reset', 'checkbox', 'radio'].includes(type)) return
  }
  if ((el as HTMLInputElement).isContentEditable) return
  el.focus({ preventScroll: true })
}
