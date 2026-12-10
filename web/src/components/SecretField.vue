<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { Eye, EyeOff, X } from '@lucide/vue'

type SecretMode = 'input' | 'keep' | 'clear'

const props = withDefaults(defineProps<{
  modelValue: string
  label: string
  id?: string
  minlength?: number
  maxlength?: number
  required?: boolean
  disabled?: boolean
  autocomplete?: 'off' | 'new-password' | 'current-password'
  mode?: SecretMode
  touched?: boolean
  error?: string
  hint?: string
  allowClear?: boolean
}>(), { minlength: 0, maxlength: 512, required: false, disabled: false, autocomplete: 'off', mode: 'input', touched: false, error: '', hint: '', allowClear: false })
const emit = defineEmits<{
  'update:modelValue': [value: string]
  'update:mode': [value: SecretMode]
  'update:touched': [value: boolean]
}>()
const generated = useId()
const fieldId = computed(() => props.id ?? `secret-${generated}`)
const errorId = `${fieldId.value}-error`
const hintId = `${fieldId.value}-hint`
const shown = ref(false)
const edited = ref(false)
const retained = computed(() => props.mode === 'keep' && !edited.value)
const value = computed({
  get: () => retained.value ? '' : props.modelValue,
  set: (next: string) => {
    edited.value = true
    if (props.mode !== 'input') emit('update:mode', next ? 'input' : 'keep')
    emit('update:modelValue', next)
  },
})
const invalid = computed(() => props.touched && !props.error && !retained.value && props.mode !== 'clear' && (props.required && !props.modelValue || props.minlength > 0 && props.modelValue.length > 0 && props.modelValue.length < props.minlength))
const shownError = computed(() => props.error || (invalid.value ? `至少输入 ${props.minlength} 个字符。` : ''))
const describedBy = computed(() => [shownError.value ? errorId : '', props.hint ? hintId : ''].filter(Boolean).join(' ') || undefined)
const input = ref<HTMLInputElement | null>(null)

function clear(returnFocus = false) {
  shown.value = false
  edited.value = false
  emit('update:modelValue', '')
  emit('update:mode', props.allowClear ? 'clear' : 'input')
  emit('update:touched', true)
  if (returnFocus) void nextTick(() => input.value?.focus())
}

function release() {
  emit('update:modelValue', '')
  shown.value = false
  edited.value = false
}

watch(() => props.mode, mode => {
  if (mode !== 'input') { edited.value = false; shown.value = false; emit('update:modelValue', '') }
})
onBeforeUnmount(release)
defineExpose({ clear, release })
</script>

<template>
  <div class="secret-field">
    <label :for="fieldId">{{ label }}</label>
    <div class="secret-input">
      <input
        :id="fieldId"
        ref="input"
        v-model="value"
        :type="shown ? 'text' : 'password'"
        :autocomplete="autocomplete"
        autocapitalize="off"
        spellcheck="false"
        :required="required && !retained && mode !== 'clear'"
        :minlength="minlength || undefined"
        :maxlength="maxlength"
        :disabled="disabled"
        :aria-invalid="Boolean(shownError)"
        :aria-describedby="describedBy"
        :placeholder="retained ? '未修改，保留现有值' : undefined"
        @focus="emit('update:touched', true)"
        @input="edited = true"
      />
      <button v-if="allowClear && mode !== 'clear'" type="button" class="icon-button secret-action" title="清除已保存的机密" aria-label="清除机密" :disabled="disabled" @click="clear(true)"><X :size="18" aria-hidden="true" /></button>
      <button type="button" class="icon-button secret-action" :title="shown ? '隐藏输入' : '显示输入'" :aria-label="shown ? '隐藏输入' : '显示输入'" :disabled="disabled || retained" @click="shown = !shown"><EyeOff v-if="shown" :size="18" aria-hidden="true" /><Eye v-else :size="18" aria-hidden="true" /></button>
    </div>
    <p v-if="mode === 'keep'" class="secret-note body-6" role="status">保留现有值</p>
    <p v-if="mode === 'clear'" class="secret-note body-6" role="status">保存后将清除现有值。<button type="button" class="text-button" :disabled="disabled" @click="emit('update:mode', 'keep')">撤销清除</button></p>
    <p v-if="hint" :id="hintId" class="secret-note body-6">{{ hint }}</p>
    <p v-if="shownError" :id="errorId" class="field-error" role="alert">{{ shownError }}</p>
  </div>
</template>

<style scoped>
.secret-field { display: grid; min-width: 0; gap: 8px; }
.secret-field > label { font-size: 14px; line-height: 20px; font-weight: 500; }
.secret-input { display: flex; min-width: 0; gap: 4px; }
.secret-input input { flex: 1; min-width: 0; min-height: 44px; padding: 10px 12px; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; color: #202124; font-size: 16px; line-height: 24px; }
.secret-input input[readonly] { background: #f1f3f5; color: #51545b; }
.secret-input input[aria-invalid="true"] { border-color: #a0263b; }
.secret-action { flex-shrink: 0; }
.secret-note { margin: 0; color: #60646c; }
.text-button { min-height: 32px; min-width: 0; padding: 4px 8px; border-color: transparent; background: transparent; color: #056451; font-size: 14px; line-height: 20px; font-weight: 600; vertical-align: middle; }
.text-button:hover:not(:disabled) { background: #eaf5ef; }
.field-error { margin: 0; color: #a0263b; font-size: 14px; line-height: 20px; }
</style>
