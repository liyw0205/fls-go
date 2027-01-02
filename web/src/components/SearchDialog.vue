<script setup lang="ts">
import { nextTick, ref, useId } from 'vue'
import { Search, X } from '@lucide/vue'
import { useDialogLayer } from './dialog-focus'

const props = withDefaults(defineProps<{
  label: string
  modelValue: string
  placeholder?: string
  disabled?: boolean
  iconLabel?: string
  submitLabel?: string
  showReset?: boolean
  resetLabel?: string
  iconAriaLabel?: string
  spinning?: boolean
}>(), { submitLabel: '搜索', showReset: false, resetLabel: '清除搜索' })
const emit = defineEmits<{
  'update:modelValue': [value: string]
  submit: []
  reset: []
}>()

const uid = useId()
const open = ref(false)
const dialogLayer = useDialogLayer(() => closeDialog())

async function openDialog() {
  open.value = true
  await nextTick()
}
function closeDialog() { open.value = false }
const localSpin = ref(false)
function onSubmit() {
  localSpin.value = true
  emit('submit')
  closeDialog()
  setTimeout(() => { localSpin.value = false }, 480)
}
function onReset() {
  emit('reset')
  closeDialog()
}
function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape') return
  event.preventDefault()
  event.stopPropagation()
  closeDialog()
}
</script>

<template>
  <button
    type="button"
    class="icon-button"
    :class="{ 'has-filter': modelValue }"
    :title="iconAriaLabel || `打开${label}`"
    :aria-label="iconAriaLabel || `打开${label}`"
    aria-haspopup="dialog"
    :aria-expanded="open"
    :disabled="disabled"
    @click="openDialog"
  >
    <Search :size="18" :class="{ 'long-rotate-icon': spinning || localSpin }" aria-hidden="true" />
  </button>
  <Teleport to="body">
    <div v-if="open" class="dialog-overlay" style="z-index: 200" @click.self="closeDialog" @keydown="onKeydown">
      <section :ref="dialogLayer.dialog" class="dialog-card search-dialog-card" role="dialog" aria-modal="true" :aria-label="props.label" @keydown="dialogLayer.keydown">
        <header class="dialog-heading">
          <div><p class="dialog-kicker">筛选</p><h2 class="title-2">{{ props.label }}</h2></div>
          <button type="button" class="icon-button" :aria-label="`关闭${props.label}`" :title="`关闭${props.label}`" @click="closeDialog">
            <X :size="18" aria-hidden="true" />
          </button>
        </header>
        <form class="search-dialog-form" role="search" @submit.prevent="onSubmit">
          <div class="dialog-body">
            <label class="sr-only" :for="`search-dialog-${uid}`">{{ props.label }}</label>
            <input
              :id="`search-dialog-${uid}`"

              class="search-dialog-input"
              type="search"
              :value="modelValue"
              :placeholder="placeholder || props.label"
              autocomplete="off"
              maxlength="200"
              @input="emit('update:modelValue', ($event.target as HTMLInputElement).value)"
            />
          </div>
          <div class="dialog-actions">
            <button v-if="showReset" type="button" class="button-sm" :disabled="disabled" @click="onReset">{{ resetLabel }}</button>
            <button type="button" class="button-sm" @click="closeDialog">取消</button>
            <button type="submit" class="button-sm primary-button" :disabled="disabled">
              <Search :size="15" :class="{ 'long-rotate-icon': spinning || localSpin }" aria-hidden="true" />{{ submitLabel }}
            </button>
          </div>
        </form>
      </section>
    </div>
  </Teleport>
</template>
