<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Download } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { pullScriptRepository, validRepositoryRef, validRepositoryURL, validScriptPath } from '../scripts'
import { useSessionStore } from '../session'
import OperationPanel from './OperationPanel.vue'
import ProxyPicker from './ProxyPicker.vue'
import ToastStack from './ToastStack.vue'

const props = defineProps<{ directory: string }>()
const session = useSessionStore()
const repositoryURL = ref('')
const targetName = ref('')
const refName = ref('')
const proxyID = ref('')
const busy = ref(false)
const error = ref('')
const storageError = ref('')
const reference = ref<StoredReference | null>(null)
const receiptReady = ref(false)
const generation = ref(0)
let controller: AbortController | null = null

const targetPath = computed(() => props.directory ? `${props.directory}/${targetName.value}` : targetName.value)
const locked = computed(() => !!reference.value && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(reference.value.status ?? 'unknown'))
const canSubmit = computed(() => !busy.value && !locked.value && !!session.instanceId && !!session.session
  && validRepositoryURL(repositoryURL.value) && validScriptPath(targetPath.value) && validRepositoryRef(refName.value))

function safeMessage(cause: unknown) {
  return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '无法确认下载结果，请查看操作记录。'
}

function loadPending() {
  if (!session.instanceId || !session.session) { reference.value = null; receiptReady.value = false; return }
  try {
    // Keep the latest receipt visible after a fast job reaches a terminal state;
    // otherwise a lost response can disappear before the user can inspect it.
    const references = listReferences(session.instanceId, session.session.subject).filter(item => item.target === 'scripts.repo_pull')
    reference.value = references.length ? references[references.length - 1]! : null
    receiptReady.value = reference.value !== null
    storageError.value = ''
  } catch (cause) {
    reference.value = null
    receiptReady.value = false
    storageError.value = safeMessage(cause)
  }
}

function wasRejected(cause: unknown): cause is ApiError {
  return cause instanceof ApiError && ['invalid_request', 'target_exists', 'path_changed', 'proxy_disabled', 'stale_revision', 'repo_capacity', 'queue_full', 'service_stopping'].includes(cause.code ?? '')
}

async function submit() {
  if (!canSubmit.value || !session.instanceId || !session.session) return
  const current = ++generation.value
  const context = { instance: session.instanceId, subject: session.session.subject, session: session.session }
  const next: StoredReference = { ...newRequestRef(), target: 'scripts.repo_pull', status: 'unknown' }
  try { saveReference(context.instance, context.subject, next) }
  catch (cause) { storageError.value = safeMessage(cause); return }
  reference.value = next
  receiptReady.value = false
  error.value = ''
  storageError.value = ''
  busy.value = true
  controller?.abort()
  controller = new AbortController()
  try {
    const value = await pullScriptRepository(repositoryURL.value, targetPath.value, refName.value, proxyID.value, next, controller.signal)
    if (current !== generation.value) return
    try { updateReference(context.instance, context.subject, next.request_id, { operation_id: value.operation.id, status: value.operation.state }) }
    catch (cause) { storageError.value = safeMessage(cause) }
    reference.value = { ...next, operation_id: value.operation.id, status: value.operation.state }
    repositoryURL.value = ''
  } catch (cause) {
    if (current !== generation.value) return
    if (wasRejected(cause)) {
      try { updateReference(context.instance, context.subject, next.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = safeMessage(storageCause) }
      reference.value = null
    }
    error.value = safeMessage(cause)
  } finally {
    if (current === generation.value) {
      busy.value = false
      receiptReady.value = reference.value !== null
    }
  }
}

watch([() => session.instanceId, () => session.session], () => {
  generation.value++
  controller?.abort()
  busy.value = false
  reference.value = null
  receiptReady.value = false
  loadPending()
}, { immediate: true, flush: 'sync' })
watch(() => props.directory, () => { targetName.value = '' })
onBeforeUnmount(() => { generation.value++; controller?.abort() })
</script>

<template>
  <section class="repo-pull" aria-labelledby="repo-pull-title" :aria-busy="busy">
    <div class="section-heading"><h2 id="repo-pull-title" class="title-2">{{ msg('从 Git 仓库下载') }}</h2></div>
    <form class="repo-form" @submit.prevent="submit">
      <label class="field"><span>{{ msg('Git 仓库地址（HTTPS 或 HTTP）') }}</span><input v-model="repositoryURL" type="url" autocomplete="url" spellcheck="false" :disabled="busy || locked" /></label>
      <label class="field"><span>{{ msg('目标目录名') }}</span><input v-model="targetName" autocomplete="off" spellcheck="false" :disabled="busy || locked" /></label>
      <label class="field"><span>{{ msg('分支或标签') }}</span><input v-model="refName" autocomplete="off" spellcheck="false" :disabled="busy || locked" /></label>
      <ProxyPicker v-model="proxyID" :label="msg('下载代理')" :disabled="busy || locked" />
      <button type="submit" class="button-sm" :disabled="!canSubmit"><Download :size="18" aria-hidden="true" />{{ busy ? msg('正在下载') : msg('开始下载') }}</button>
    </form>
    <ToastStack><p v-if="error || storageError" class="error body-6" role="alert">{{ msg(error || storageError) }}</p></ToastStack>
    <OperationPanel v-if="reference && receiptReady" :request-id="reference.request_id" @reference-change="loadPending" />
  </section>
</template>

<style scoped>
.repo-pull { border-top: 1px solid #dfe2e7; margin-top: 24px; padding-top: 24px; }
.repo-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: end; gap: 12px; }
.repo-form > .field:first-child { grid-column: 1 / -1; }
.repo-form :deep(.proxy-picker) { grid-column: 1 / -1; margin-bottom: 0; }
@media (max-width: 640px) { .repo-form { grid-template-columns: minmax(0, 1fr); } .repo-form > .field:first-child, .repo-form :deep(.proxy-picker) { grid-column: auto; } }
</style>
