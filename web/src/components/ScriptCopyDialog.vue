<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Copy, X } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { saveReference, updateReference, type StoredReference } from '../references'
import { copyScript, isCopyOperation, validScriptPath } from '../scripts'
import { useSessionStore } from '../session'
import { useDialogLayer } from './dialog-focus'

const props = defineProps<{ path: string; directory: string }>()
const emit = defineEmits<{ close: []; done: [] }>()
const session = useSessionStore()
const baseName = computed(() => props.path.split('/').at(-1) ?? '')
const destination = ref(props.directory ? `${props.directory}/${baseName.value}-copy` : `${baseName.value}-copy`)
const busy = ref(false)
const error = ref('')
const result = ref<'success' | 'failed' | ''>('')
const dialogLayer = useDialogLayer(() => emit('close'))
let controller: AbortController | null = null
let disposed = false

const valid = computed(() => validScriptPath(destination.value) && destination.value !== props.path
  && !destination.value.startsWith(`${props.path}/`) && !props.path.startsWith(`${destination.value}/`))
const context = computed(() => session.authenticated && session.instanceId && session.session
  ? { instance: session.instanceId, subject: session.session.subject, session: session.session } : null)

function message(cause: unknown) {
  if (cause instanceof ApiError && cause.kind === 'cancelled') return ''
  return cause instanceof ApiError ? cause.message : '无法完成复制，请查看操作记录。'
}

async function submit() {
  const current = context.value
  if (!current || !valid.value || busy.value) return
  busy.value = true
  error.value = ''
  result.value = ''
  controller?.abort()
  controller = new AbortController()
  let reference: StoredReference | null = null
  try {
    reference = { ...newRequestRef(), target: 'scripts.copy', status: 'unknown' }
    saveReference(current.instance, current.subject, reference)
    const value = await copyScript(props.path, destination.value, reference, controller.signal)
    if (disposed) return
    updateReference(current.instance, current.subject, reference.request_id, { operation_id: value.id, status: value.state as StoredReference['status'] })
    if (!isCopyOperation(value) || value.state !== 'succeeded') {
      result.value = 'failed'
      error.value = '复制失败，请查看操作记录。'
      return
    }
    result.value = 'success'
    emit('done')
  } catch (cause) {
    if (disposed) return
    if (reference) {
      try { updateReference(current.instance, current.subject, reference.request_id, { status: 'failed' }) } catch { /* local state only */ }
    }
    error.value = message(cause)
  } finally {
    if (!disposed) busy.value = false
  }
}
onBeforeUnmount(() => { disposed = true; controller?.abort() })
watch(() => props.path, () => {
  destination.value = props.directory ? `${props.directory}/${baseName.value}-copy` : `${baseName.value}-copy`
  error.value = ''
  result.value = ''
})
</script>

<template>
  <div class="dialog-overlay" @click.self="emit('close')">
    <section :ref="dialogLayer.dialog" class="dialog-card" role="dialog" aria-modal="true" aria-labelledby="script-copy-title" @keydown="dialogLayer.keydown">
      <header class="dialog-heading">
        <div>
          <p class="dialog-kicker">{{ msg('复制') }}</p>
          <h2 id="script-copy-title" class="title-2">{{ baseName }}</h2>
        </div>
        <button class="icon-button" type="button" :aria-label="msg('关闭复制')" :title="msg('关闭复制')" @click="emit('close')"><X :size="18" aria-hidden="true" /></button>
      </header>
      <div class="dialog-body">
        <p class="body-6">{{ msg('源路径：') }}<span class="mono">{{ path }}</span></p>
        <label class="field"><span>{{ msg('新路径') }}</span><input v-model="destination" autocomplete="off" spellcheck="false" :disabled="busy" :aria-label="msg('复制后的新路径')" /></label>
        <p v-if="!valid" class="caption-2">{{ msg('请输入有效的新路径，不能与原路径相同或互相包含。') }}</p>
        <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
        <p v-if="result === 'success'" class="body-6" role="status">{{ msg('复制完成。') }}</p>
      </div>
      <div class="dialog-actions">
        <button class="button-sm" type="button" :disabled="busy" @click="emit('close')">{{ msg('关闭') }}</button>
        <button class="primary-action button-sm" type="button" :disabled="!valid || busy" @click="submit"><Copy :size="16" aria-hidden="true" />{{ busy ? msg('正在复制') : msg('复制') }}</button>
      </div>
    </section>
  </div>
</template>
