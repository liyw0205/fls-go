<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'

defineOptions({ inheritAttrs: false })

const stack = ref<HTMLElement | null>(null)
const shown = ref(true)
let timer: ReturnType<typeof setTimeout> | undefined
let observer: MutationObserver | undefined

function clearTimer() {
  if (timer !== undefined) {
    clearTimeout(timer)
    timer = undefined
  }
}

// Plain messages are toasts and disappear after 5s. Receipts with recovery
// actions (buttons, links, details) stay available until the user dismisses
// them or leaves the page, so useful recovery controls are never hidden.
function refresh() {
  clearTimer()
  shown.value = true
  const el = stack.value
  if (!el || !(el.textContent ?? '').trim()) return
  if (el.querySelector('button, a, input, select, textarea, details, summary')) return
  timer = setTimeout(() => {
    shown.value = false
    timer = undefined
  }, 5000)
}

onMounted(() => {
  if (typeof MutationObserver !== 'undefined' && stack.value) {
    observer = new MutationObserver(refresh)
    observer.observe(stack.value, { childList: true, subtree: true, characterData: true })
  }
  refresh()
})

onBeforeUnmount(() => {
  clearTimer()
  observer?.disconnect()
})
</script>

<template>
  <div v-show="shown" ref="stack" class="toast-stack" aria-live="polite">
    <slot />
  </div>
</template>
