// Global long-press tooltip & tactile press animation for icon buttons and dropdown menu items.
// Uses event delegation so dynamically rendered buttons get hints automatically without per-component boilerplate.
let activeTip: HTMLDivElement | null = null
let pressTimer: ReturnType<typeof setTimeout> | null = null
let activeButton: HTMLElement | null = null
let startX = 0
let startY = 0
let installed = false

function findTarget(target: EventTarget | null): HTMLElement | null {
  if (!(target instanceof Element)) return null
  return target.closest<HTMLElement>('.icon-button, [role="menuitem"], .script-menu-popover button, .task-menu-popover button, .menu-item-with-icon') as HTMLElement | null
}

function showHint(el: HTMLElement) {
  const text = (el.getAttribute('aria-label') || el.getAttribute('title') || el.textContent || '').trim()
  if (!text) return
  hideHint()
  const tip = document.createElement('div')
  tip.className = 'press-hint-bubble'
  tip.textContent = text
  tip.setAttribute('role', 'tooltip')
  document.body.appendChild(tip)
  const rect = el.getBoundingClientRect()
  const tRect = tip.getBoundingClientRect()
  let left = rect.left + rect.width / 2 - tRect.width / 2
  left = Math.max(10, Math.min(window.innerWidth - tRect.width - 10, left))
  let top = rect.top - tRect.height - 8
  if (top < 8) top = rect.bottom + 8
  tip.style.left = `${Math.round(left)}px`
  tip.style.top = `${Math.round(top)}px`
  tip.classList.add('visible')
  activeTip = tip
  el.classList.add('is-long-pressing')
}

export function hideHint() {
  if (activeTip) { activeTip.remove(); activeTip = null }
  if (activeButton) activeButton.classList.remove('is-long-pressing')
}

function clearPress() {
  if (pressTimer) { clearTimeout(pressTimer); pressTimer = null }
  hideHint()
  activeButton = null
}

function onPointerDown(event: PointerEvent) {
  if (event.button !== 0) return
  const el = findTarget(event.target)
  if (!el || (el as HTMLButtonElement).disabled) return
  clearPress()
  activeButton = el
  startX = event.clientX
  startY = event.clientY
  el.classList.add('is-pressing')
  pressTimer = setTimeout(() => {
    pressTimer = null
    if (activeButton) {
      showHint(activeButton)
    }
  }, 320)
}

function onPointerMove(event: PointerEvent) {
  if (!pressTimer || !activeButton) return
  if (Math.hypot(event.clientX - startX, event.clientY - startY) > 10) clearPress()
}

function onPointerUp() {
  if (activeButton) activeButton.classList.remove('is-pressing')
  // If long-press hint was shown, hide on release without firing an extra action delay; let normal click proceed normally.
  setTimeout(clearPress, 0)
}

export function installButtonFeedback(): () => void {
  if (installed) return () => {}
  installed = true
  document.addEventListener('pointerdown', onPointerDown, { passive: true })
  document.addEventListener('pointermove', onPointerMove, { passive: true })
  document.addEventListener('pointerup', onPointerUp, { passive: true })
  document.addEventListener('pointercancel', clearPress, { passive: true })
  window.addEventListener('scroll', clearPress, true)
  window.addEventListener('blur', clearPress)
  return () => {
    installed = false
    clearPress()
    document.removeEventListener('pointerdown', onPointerDown)
    document.removeEventListener('pointermove', onPointerMove)
    document.removeEventListener('pointerup', onPointerUp)
    document.removeEventListener('pointercancel', clearPress)
    window.removeEventListener('scroll', clearPress, true)
    window.removeEventListener('blur', clearPress)
  }
}
