// Tactile feedback for icon buttons: long press plays a counter-clockwise rotation on the icon
// while keeping the button box fully visible; releasing stops the animation immediately.
let pressTimer: ReturnType<typeof setTimeout> | null = null
let activeButton: HTMLElement | null = null
let startX = 0
let startY = 0
let installed = false

function findTarget(target: EventTarget | null): HTMLElement | null {
  if (!(target instanceof Element)) return null
  return target.closest<HTMLElement>('.icon-button') as HTMLElement | null
}

export function stopPressFeedback() {
  if (pressTimer) { clearTimeout(pressTimer); pressTimer = null }
  if (activeButton) {
    activeButton.classList.remove('is-long-rotating')
    const svg = activeButton.querySelector('svg')
    svg?.classList.remove('long-rotate-icon')
    activeButton = null
  }
}

function onPointerDown(event: PointerEvent) {
  if (event.button !== 0) return
  const el = findTarget(event.target)
  if (!el || (el as HTMLButtonElement).disabled) return
  stopPressFeedback()
  activeButton = el
  startX = event.clientX
  startY = event.clientY
  pressTimer = setTimeout(() => {
    pressTimer = null
    if (activeButton) {
      activeButton.classList.add('is-long-rotating')
      activeButton.querySelector('svg')?.classList.add('long-rotate-icon')
    }
  }, 320)
}

function onPointerMove(event: PointerEvent) {
  if (!pressTimer || !activeButton) return
  if (Math.hypot(event.clientX - startX, event.clientY - startY) > 10) stopPressFeedback()
}

function onPointerUp() {
  stopPressFeedback()
}

export function installButtonFeedback(): () => void {
  if (installed) return () => {}
  installed = true
  document.addEventListener('pointerdown', onPointerDown, { passive: true })
  document.addEventListener('pointermove', onPointerMove, { passive: true })
  document.addEventListener('pointerup', onPointerUp, { passive: true })
  document.addEventListener('pointercancel', stopPressFeedback, { passive: true })
  window.addEventListener('scroll', stopPressFeedback, true)
  window.addEventListener('blur', stopPressFeedback)
  return () => {
    installed = false
    stopPressFeedback()
    document.removeEventListener('pointerdown', onPointerDown)
    document.removeEventListener('pointermove', onPointerMove)
    document.removeEventListener('pointerup', onPointerUp)
    document.removeEventListener('pointercancel', stopPressFeedback)
    window.removeEventListener('scroll', stopPressFeedback, true)
    window.removeEventListener('blur', stopPressFeedback)
  }
}
