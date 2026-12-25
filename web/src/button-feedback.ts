// Tactile feedback for icon buttons:
// - Long press (>280ms): scales the inner content slightly down to indicate pressing, restores on release.
// - Operation-in-progress spinning: handled via `.long-rotate-icon` / `spinningButton` helper so icons
//   rotate ONLY while an actual operation is running, not on long press.
let pressTimer: ReturnType<typeof setTimeout> | null = null
let activeButton: HTMLElement | null = null
let installed = false

function findTarget(target: EventTarget | null): HTMLElement | null {
  if (!(target instanceof Element)) return null
  return target.closest<HTMLElement>('.icon-button') as HTMLElement | null
}

export function stopPressFeedback() {
  if (pressTimer) { clearTimeout(pressTimer); pressTimer = null }
  if (activeButton) {
    activeButton.classList.remove('is-long-holding')
    activeButton = null
  }
}

function onPointerDown(event: PointerEvent) {
  if (event.button !== 0) return
  const el = findTarget(event.target)
  if (!el || (el as HTMLButtonElement).disabled) return
  stopPressFeedback()
  activeButton = el
  pressTimer = setTimeout(() => {
    pressTimer = null
    if (activeButton) activeButton.classList.add('is-long-holding')
  }, 280)
}

function onPointerUp() { stopPressFeedback() }

export function installButtonFeedback(): () => void {
  if (installed) return () => {}
  installed = true
  document.addEventListener('pointerdown', onPointerDown, { passive: true })
  document.addEventListener('pointerup', onPointerUp, { passive: true })
  document.addEventListener('pointercancel', stopPressFeedback, { passive: true })
  window.addEventListener('blur', stopPressFeedback)
  return () => {
    installed = false
    stopPressFeedback()
    document.removeEventListener('pointerdown', onPointerDown)
    document.removeEventListener('pointerup', onPointerUp)
    document.removeEventListener('pointercancel', stopPressFeedback)
    window.removeEventListener('blur', stopPressFeedback)
  }
}
