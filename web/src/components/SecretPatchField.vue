<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'

type SecretMode = 'keep' | 'replace' | 'clear'

const props = withDefaults(defineProps<{
  modelValue: string
  mode: SecretMode
  label: string
  id?: string
  existing?: boolean
  disabled?: boolean
  required?: boolean
  allowEmpty?: boolean
  multiline?: boolean
  autocomplete?: 'off' | 'new-password'
  emptyLabel?: string
}>(), { existing: false, disabled: false, required: false, allowEmpty: true, multiline: false, autocomplete: 'off', emptyLabel: '无密码' })

const emit = defineEmits<{
  'update:modelValue': [value: string]
  'update:mode': [value: SecretMode]
}>()

const generated = useId()
const fieldId = computed(() => props.id ?? `secret-patch-${generated}`)
const noSecret = ref(props.allowEmpty && (props.mode === 'clear' || (!props.existing && props.mode !== 'replace')))

function modeFor(value: string, empty: boolean): SecretMode {
  if (!props.allowEmpty) return value !== '' ? 'replace' : 'keep'
  if (empty) return 'clear'
  if (value !== '') return 'replace'
  return 'keep'
}

function toggle(checked: boolean) {
  if (!props.allowEmpty) return
  noSecret.value = checked
  emit('update:mode', modeFor(props.modelValue, checked))
}

function onInput(event: Event) {
  const value = (event.target as HTMLInputElement | HTMLTextAreaElement).value
  emit('update:modelValue', value)
  emit('update:mode', modeFor(value, noSecret.value))
}

function onBlur() {
  if (props.allowEmpty && !props.existing && !noSecret.value && props.modelValue === '') {
    noSecret.value = true
    emit('update:mode', 'clear')
  }
}

watch(() => props.mode, mode => {
  if (!props.allowEmpty) { noSecret.value = false; return }
  if (mode === 'clear') noSecret.value = true
  else if (mode === 'replace') noSecret.value = false
  else if (props.existing) noSecret.value = false
})

watch(() => props.existing, existing => {
  if (!props.allowEmpty) { noSecret.value = false; return }
  if (!existing && props.modelValue === '' && props.mode !== 'replace') noSecret.value = true
  if (existing && props.mode === 'keep') noSecret.value = false
})

const placeholder = computed(() => {
  if (noSecret.value) return '无需填写'
  if (props.existing) return '留空表示保持不变'
  if (!props.allowEmpty) return '必填，请输入'
  return props.multiline ? '请输入内容' : '请输入'
})

const note = computed(() => {
  if (noSecret.value) return props.existing ? '保存后将清除现有内容。' : '保存后不设置此值。'
  if (props.existing) return '留空表示保持不变，填写表示更换。'
  if (!props.allowEmpty) return '必填，填写后保存即生效。'
  return '填写后保存即生效。'
})

const requiredNow = computed(() => (props.required || !props.allowEmpty) && !noSecret.value
  && (props.mode === 'replace' || (!props.existing && !props.allowEmpty)))
</script>

<template>
  <div class="field secret-patch">
    <div class="secret-patch-heading">
      <label :for="fieldId">{{ label }}</label>
      <label v-if="allowEmpty" class="secret-patch-toggle">
        <input
          :id="`${fieldId}-empty`"
          type="checkbox"
          :checked="noSecret"
          :disabled="disabled"
          @change="toggle(($event.target as HTMLInputElement).checked)"
        />
        <span>{{ emptyLabel }}</span>
      </label>
    </div>
    <textarea
      v-if="multiline"
      :id="fieldId"
      :value="modelValue"
      rows="4"
      :disabled="disabled || noSecret"
      :required="requiredNow"
      :autocomplete="autocomplete"
      autocapitalize="off"
      spellcheck="false"
      :placeholder="placeholder"
      @input="onInput"
      @blur="onBlur"
    />
    <input
      v-else
      :id="fieldId"
      :value="modelValue"
      type="password"
      :disabled="disabled || noSecret"
      :required="requiredNow"
      :autocomplete="autocomplete"
      autocapitalize="off"
      spellcheck="false"
      :placeholder="placeholder"
      @input="onInput"
      @blur="onBlur"
    />
    <p class="secret-patch-note caption-2">{{ note }}</p>
  </div>
</template>

<style scoped>
.secret-patch { min-width: 0; }
.secret-patch-heading { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px 12px; }
.secret-patch-heading > label:first-child { color: var(--ink-soft); font-size: 13px; font-weight: 650; }
.secret-patch-toggle { display: inline-flex; align-items: center; gap: 5px; min-height: 28px; color: var(--muted); font-size: 12px; line-height: 18px; cursor: pointer; }
.secret-patch-toggle input { width: 15px; height: 15px; min-width: 0; min-height: 0; margin: 0; padding: 0; border: 0; border-radius: 3px; background: transparent; box-shadow: none; accent-color: var(--primary); flex: 0 0 auto; }
.secret-patch-toggle input:focus { border: 0; box-shadow: 0 0 0 3px rgba(79, 70, 229, .18); outline: none; }
.secret-patch input:disabled, .secret-patch textarea:disabled { background: #f2f4fa; color: #9a9fb0; cursor: not-allowed; }
.secret-patch-note { margin: 0; color: var(--muted); }
</style>
