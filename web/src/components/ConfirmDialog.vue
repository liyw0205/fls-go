<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, useId } from 'vue'
import { X } from '@lucide/vue'

withDefaults(defineProps<{ title: string; target: string; version: string; confirmLabel: string; disabled?: boolean; targetLabel?: string }>(), { disabled: false, targetLabel: '操作' })
const emit = defineEmits<{ confirm: []; cancel: [] }>()
const titleId = useId()
const dialog = ref<HTMLElement | null>(null)
const cancelButton = ref<HTMLButtonElement | null>(null)
let previousFocus: HTMLElement | null = null
let application: HTMLElement | null = null
let previouslyInert = false

function keydown(event: KeyboardEvent) {
  if (event.key === 'Escape') { event.preventDefault(); emit('cancel'); return }
  if (event.key !== 'Tab') return
  const buttons = Array.from(dialog.value?.querySelectorAll<HTMLButtonElement>('button:not(:disabled)') ?? [])
  const first = buttons[0]
  const last = buttons.at(-1)
  if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}

onMounted(async () => {
  previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  application = document.getElementById('app')
  previouslyInert = application?.hasAttribute('inert') ?? false
  application?.setAttribute('inert', '')
  await nextTick()
  cancelButton.value?.focus()
})
onBeforeUnmount(() => {
  if (!previouslyInert) application?.removeAttribute('inert')
  if (previousFocus?.isConnected) previousFocus.focus()
})
</script>

<template>
  <Teleport to="body">
    <div class="confirmation-backdrop" @click.self="emit('cancel')">
      <section ref="dialog" class="confirmation-dialog" role="alertdialog" aria-modal="true" :aria-labelledby="titleId" @keydown="keydown">
        <header><h2 :id="titleId" class="heading-6">{{ title }}</h2><button class="icon-button" type="button" aria-label="关闭确认" title="关闭确认" @click="emit('cancel')"><X :size="18" aria-hidden="true" /></button></header>
        <dl><div><dt>{{ targetLabel }}</dt><dd class="mono">{{ target }}</dd></div></dl>
        <slot />
        <footer><button ref="cancelButton" type="button" @click="emit('cancel')">返回</button><button class="primary-button" type="button" :disabled="disabled" @click="emit('confirm')">{{ confirmLabel }}</button></footer>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.confirmation-backdrop { position: fixed; inset: 0; z-index: 200; display: grid; align-items: center; justify-items: center; padding: 16px; background: rgb(32 33 36 / 35%); }
.confirmation-dialog { width: min(100%, 480px); max-height: calc(100dvh - 32px); overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; background: #fff; padding: 24px; border: 1px solid #dfe2e7; border-radius: 4px; }
header { display: flex; align-items: center; justify-content: space-between; gap: 16px; margin-bottom: 16px; }
header h2 { min-width: 0; overflow-wrap: anywhere; }
footer { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 12px; margin-top: 24px; }
dl > div { grid-template-columns: 56px minmax(0, 1fr); }
</style>
