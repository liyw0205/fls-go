import { ref, watch, type Ref } from 'vue'

// Keeps an icon spinning while an operation is in flight, for at least minMs so fast
// operations still give visible feedback, and stops immediately once it finishes.
export function useOperationSpin(source: Ref<boolean>, minMs = 450) {
  const spinning = ref(source.value)
  let startedAt = source.value ? Date.now() : 0
  let stopTimer: ReturnType<typeof setTimeout> | undefined
  watch(source, active => {
    if (active) {
      if (stopTimer) { clearTimeout(stopTimer); stopTimer = undefined }
      if (!spinning.value) startedAt = Date.now()
      spinning.value = true
    } else if (spinning.value) {
      const remaining = Math.max(0, minMs - (Date.now() - startedAt))
      if (remaining <= 0) spinning.value = false
      else stopTimer = setTimeout(() => { spinning.value = false; stopTimer = undefined }, remaining)
    }
  }, { immediate: true })
  return spinning
}
