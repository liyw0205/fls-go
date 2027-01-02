<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { FileUp } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import OperationPanel from './OperationPanel.vue'
import ToastStack from './ToastStack.vue'
import { importScript, validScriptPath, type ScriptImportSubmission } from '../scripts'
import { useSessionStore } from '../session'
import { runtimeIssue, scriptRuntime } from '../runtime-capabilities'
import type { RuntimeCatalog } from '../dependencies'

const props = defineProps<{ directory: string; runtimeCatalog?: RuntimeCatalog | null }>()
const session = useSessionStore()
const file = ref<File | null>(null)
const busy = ref(false)
const error = ref('')
const reference = ref<StoredReference | null>(null)
const generation = ref(0)
const operation = ref<ScriptImportSubmission | null>(null)
let controller: AbortController | null = null

const target = computed(() => {
  if (!file.value) return props.directory
  const archive = /\.(?:zip|tar|tar\.gz|tgz)$/i.test(file.value.name)
  if (archive) return props.directory
  return props.directory ? `${props.directory}/${file.value.name}` : file.value.name
})
const runtime = computed(() => scriptRuntime(props.runtimeCatalog ?? null, file.value?.name ?? ''))
const unsupported = computed(() => runtime.value?.status === 'unsupported')
const canSubmit = computed(() => !!file.value && !unsupported.value && validScriptPath(target.value, true) && !busy.value && !!session.instanceId && !!session.session)

function message(cause: unknown) { return cause instanceof ApiError ? cause.message : '无法确认导入结果，请查看操作记录。' }
function loadPending() {
  if (!session.instanceId || !session.session) { reference.value = null; return }
  try {
    const pending = listReferences(session.instanceId, session.session.subject).find(item => item.target === 'scripts.import' && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(item.status ?? 'unknown'))
    reference.value = pending ?? null
  } catch { error.value = '无法加载操作记录。' }
}
function choose(event: Event) {
  file.value = (event.target as HTMLInputElement).files?.[0] ?? null
  error.value = ''
}
async function submit() {
  if (!canSubmit.value || !file.value || !session.instanceId || !session.session) return
  const current = ++generation.value
  const context = { instance: session.instanceId, subject: session.session.subject, session: session.session }
  const next: StoredReference = { ...newRequestRef(), target: 'scripts.import', status: 'unknown' }
  try { saveReference(context.instance, context.subject, next) }
  catch { error.value = '无法保存操作记录，请检查浏览器存储空间。'; return }
  reference.value = next
  operation.value = null
  error.value = ''
  busy.value = true
  controller?.abort()
  controller = new AbortController()
  try {
    const value = await importScript(file.value, target.value, next, controller.signal)
    if (current !== generation.value) return
    operation.value = value
    updateReference(context.instance, context.subject, next.request_id, { operation_id: value.operation.id, status: value.operation.state })
    reference.value = { ...next, operation_id: value.operation.id, status: value.operation.state }
    file.value = null
  } catch (cause) {
    if (current !== generation.value) return
    error.value = message(cause)
    if (cause instanceof ApiError && ['runtime_unsupported', 'unsupported_platform'].includes(cause.code ?? '')) {
      try {
        updateReference(context.instance, context.subject, next.request_id, { status: 'rejected' })
        reference.value = null
      } catch { /* Keep the stored reference if updating it fails. */ }
    }
  } finally {
    if (current === generation.value) busy.value = false
  }
}
watch([() => session.instanceId, () => session.session], loadPending, { immediate: true })
onBeforeUnmount(() => { generation.value++; controller?.abort() })
</script>

<template>
  <section class="script-import" aria-labelledby="script-import-title" :aria-busy="busy">
    <div class="section-heading"><h2 id="script-import-title" class="title-2">{{ msg('导入文件') }}</h2></div>
    <p class="body-6">{{ msg('支持单个文件以及 ZIP、TAR、TAR.GZ、TGZ 压缩包，单次最大 64 MB。') }}</p>
    <form class="import-form" @submit.prevent="submit">
      <label class="field"><span>{{ msg('选择文件') }}</span><input type="file" :disabled="busy" :aria-describedby="runtimeIssue(runtime) ? 'import-compatibility' : undefined" @change="choose" /></label>
      <p class="body-6">{{ msg('压缩包会导入到当前目录；单个文件会以原文件名保存。') }}</p>
      <p v-if="runtimeIssue(runtime)" id="import-compatibility" class="body-6" role="status">{{ runtimeIssue(runtime) }}{{ unsupported ? msg(' 请选择兼容的文件。') : msg(' 文件可以先导入。') }}</p>
      <button type="submit" class="button-sm" :disabled="!canSubmit"><FileUp :size="18" aria-hidden="true" />{{ busy ? msg('正在导入') : msg('导入') }}</button>
    </form>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p><p v-if="operation" class="body-6 import-hint">{{ msg('已开始处理，可在操作记录中查看进度和每项结果。') }}</p></ToastStack>

      <OperationPanel v-if="reference" :request-id="reference.request_id" @inspect-request="reference = null" />


  </section>
</template>

<style scoped>
.script-import { border-top: 1px solid #dfe2e7; margin-top: 24px; padding-top: 24px; }
.import-form { display: flex; flex-wrap: wrap; align-items: end; gap: 12px; }
.import-form .field { flex: 1 1 280px; min-width: 0; }
.import-form input[type='file'] { width: 100%; }
.import-hint { color: #056451; }
</style>
