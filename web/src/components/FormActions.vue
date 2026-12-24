<script setup lang="ts">
import { Save, X } from '@lucide/vue'
import ToastStack from './ToastStack.vue'

withDefaults(defineProps<{
  dirty: boolean
  busy?: boolean
  disabled?: boolean
  saveLabel?: string
  busyLabel?: string
  cancelLabel?: string
  status?: string
  error?: string
}>(), { busy: false, disabled: false, saveLabel: '保存', busyLabel: '正在保存', cancelLabel: '取消', status: '', error: '' })
defineEmits<{ save: []; cancel: [] }>()
</script>

<template>
  <div class="form-actions">
    <ToastStack><p v-if="error" class="error form-actions-error body-6" role="alert">{{ error }}</p></ToastStack>
    <p v-if="status" class="form-actions-status" role="status">{{ status }}</p>
    <p v-else class="form-actions-state">{{ busy ? busyLabel : dirty ? '有未保存的修改' : '没有未保存的修改' }}</p>
    <div class="form-actions-buttons">
      <button type="button" class="button-sm" :disabled="busy" @click="$emit('cancel')"><X :size="18" aria-hidden="true" />{{ cancelLabel }}</button>
      <button type="button" class="primary-button button-sm" :disabled="busy || disabled || !dirty" @click="$emit('save')"><Save :size="18" aria-hidden="true" />{{ busy ? busyLabel : saveLabel }}</button>
    </div>
  </div>
</template>

<style scoped>
.form-actions { position: sticky; bottom: 0; z-index: 2; display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 12px; margin-top: 24px; padding: 16px 0; border-top: 1px solid #dfe2e7; background: #fff; }
.form-actions-state, .form-actions-status, .form-actions-error { margin: 0; font-size: 14px; line-height: 20px; }
.form-actions-state { color: #60646c; }
.form-actions-status { color: #056451; }
.form-actions-error { color: #a0263b; overflow-wrap: anywhere; }
.form-actions-buttons { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 12px; margin-left: auto; }
@media (max-width: 760px) {
  .form-actions { padding: 12px 0 calc(12px + env(safe-area-inset-bottom)); }
  .form-actions-buttons { width: 100%; }
  .form-actions-buttons button { flex: 1; }
}
</style>
