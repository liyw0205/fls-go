<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { FileUp } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import OperationPanel from './OperationPanel.vue'
import { importScript, validScriptPath, type ScriptImportSubmission } from '../scripts'
import { useSessionStore } from '../session'

const props = defineProps<{ directory: string }>()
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
const canSubmit = computed(() => !!file.value && validScriptPath(target.value, true) && !busy.value && !!session.instanceId && !!session.session)

function message(cause: unknown) { return cause instanceof ApiError ? cause.message : '导入结果未确认，请查询原请求。' }
function loadPending() {
  if (!session.instanceId || !session.session) { reference.value = null; return }
  try {
    const pending = listReferences(session.instanceId, session.session.subject).find(item => item.target === 'scripts.import' && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(item.status ?? 'unknown'))
    reference.value = pending ?? null
  } catch { error.value = '无法读取原请求记录。' }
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
  catch { error.value = '无法保存原请求，请检查浏览器存储。'; return }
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
  } finally {
    if (current === generation.value) busy.value = false
  }
}
watch([() => session.instanceId, () => session.session], loadPending, { immediate: true })
onBeforeUnmount(() => { generation.value++; controller?.abort() })
</script>

<template>
  <section class="script-import" aria-labelledby="script-import-title" :aria-busy="busy">
    <div class="section-heading"><h2 id="script-import-title" class="title-2">导入文件</h2></div>
    <p class="body-6">支持单文件、ZIP、TAR、TAR.GZ 和 TGZ，单次最多 64 MiB。</p>
    <form class="import-form" @submit.prevent="submit">
      <label class="field"><span>选择文件</span><input type="file" :disabled="busy" @change="choose" /></label>
      <p class="body-6">归档导入到当前目录；单文件使用文件名作为目标。</p>
      <button type="submit" class="button-sm" :disabled="!canSubmit"><FileUp :size="18" aria-hidden="true" />{{ busy ? '正在提交' : '导入' }}</button>
    </form>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <OperationPanel v-if="reference" :request-id="reference.request_id" @inspect-request="reference = null" />
    <p v-if="operation" class="body-6 import-hint">作业已接收，可在原操作回执中查看进度和逐项结果。</p>
  </section>
</template>

<style scoped>
.script-import { border-top: 1px solid #dfe2e7; margin-top: 24px; padding-top: 24px; }
.import-form { display: flex; flex-wrap: wrap; align-items: end; gap: 12px; }
.import-form .field { flex: 1 1 280px; min-width: 0; }
.import-form input[type='file'] { width: 100%; }
.import-hint { color: #056451; }
</style>
