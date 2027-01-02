<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { FolderPlus, Search, ShieldCheck, X } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { isObject, type Operation } from '../models'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { formatDateTime } from '../datetime'
import { createScriptDirectory, isDirectoryCreateAudit, isDirectoryCreateOperation, previewDirectoryCreate,
  readDirectoryRequest, validScriptPath, verifyDirectoryCreate, type DirectoryCreate, type DirectoryCreatePreview } from '../scripts'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'
import ToastStack from './ToastStack.vue'

const props = defineProps<{ directory: string }>()
const emit = defineEmits<{ created: [] }>()
const session = useSessionStore()
const name = ref('')
const creating = ref(false)
const busy = ref(false)
const reading = ref(false)
const error = ref('')
const storageError = ref('')
const preview = ref<DirectoryCreatePreview | null>(null)
const confirming = ref(false)
const operation = ref<Operation | null>(null)
const selected = ref<StoredReference | null>(null)
const references = ref<StoredReference[]>([])
const clock = ref(Date.now())
const timer = setInterval(() => { clock.value = Date.now() }, 1000)
const createTarget = 'scripts.directory.create'
const verifyTarget = 'scripts.directory.create.verify'
const terminal = new Set(['succeeded', 'failed', 'rejected'])
let controller: AbortController | null = null
let epoch = 0
let disposed = false

const path = computed(() => props.directory ? `${props.directory}/${name.value}` : name.value)
const validName = computed(() => validScriptPath(name.value) && !name.value.includes('/'))
const original = computed(() => isDirectoryCreateAudit(operation.value) ? operation.value.result.operation
  : isDirectoryCreateOperation(operation.value) ? operation.value : null)
const unresolved = computed(() => references.value.filter(item => item.target === createTarget && !terminal.has(item.status ?? 'unknown')))
const writable = computed(() => !!scope() && !busy.value && !reading.value && !storageError.value && !unresolved.value.length)
const previewReady = computed(() => !!preview.value && Date.parse(preview.value.expires_at) > clock.value && path.value === preview.value.effects.path && writable.value)
const stateLabels: Record<string, string> = { running: '运行中', unknown: '结果待确认', succeeded: '已成功', failed: '已失败', rejected: '已拒绝' }

function scope() {
  return session.authenticated && session.instanceId && session.session
    ? { instance: session.instanceId, subject: session.session.subject, session: session.session, epoch } : null
}
function current(value: NonNullable<ReturnType<typeof scope>>) {
  return !disposed && value.epoch === epoch && value.instance === session.instanceId && value.session === session.session
}
function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '目录操作未确认，请查看操作记录。' }
function loadReferences() {
  const context = scope()
  if (!context) return
  try {
    references.value = listReferences(context.instance, context.subject).filter(item => item.target === createTarget || item.target === verifyTarget)
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function stop() { epoch++; controller?.abort(); controller = null }
function persist(context: NonNullable<ReturnType<typeof scope>>, reference: StoredReference, patch: Partial<StoredReference>) {
  updateReference(context.instance, context.subject, reference.request_id, patch)
  loadReferences()
  if (selected.value?.request_id === reference.request_id) selected.value = { ...reference, ...patch }
}
function saveOriginal(context: NonNullable<ReturnType<typeof scope>>, value: Operation, cleanupPending: boolean) {
  const ref = references.value.find(item => item.target === createTarget && item.request_id === value.request_id)
  if (ref) persist(context, ref, { operation_id: value.id, status: cleanupPending ? 'unknown' : value.state })
}
function applyAudit(context: NonNullable<ReturnType<typeof scope>>, value: Operation) {
  if (!isDirectoryCreateAudit(value)) return
  saveOriginal(context, value.result.operation, value.result.cleanup_pending || !['succeeded', 'failed'].includes(value.result.operation.state))
  if (!value.result.cleanup_pending && value.result.operation.state === 'succeeded') emit('created')
}
function toggle() { creating.value = !creating.value; name.value = ''; preview.value = null; confirming.value = false; error.value = '' }
async function prepare() {
  const context = scope()
  if (!context || !writable.value || !validName.value || !validScriptPath(path.value)) return
  const change: DirectoryCreate = { path: path.value }
  busy.value = true; error.value = ''; preview.value = null
  controller = new AbortController()
  try {
    const value = await previewDirectoryCreate(change, controller.signal)
    if (current(context) && path.value === change.path) preview.value = value
  } catch (cause) { if (current(context)) error.value = message(cause) }
  finally { if (current(context)) busy.value = false }
}
async function submit() {
  confirming.value = false
  const context = scope()
  const value = preview.value
  if (!context || !value || !previewReady.value) { error.value = '预览已过期或目录已变化，请重新预览。'; return }
  const change = { path: value.effects.path }
  const reference: StoredReference = { ...newRequestRef(), target: createTarget, status: 'unknown' }
  try { saveReference(context.instance, context.subject, reference); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  selected.value = reference; operation.value = null; preview.value = null; busy.value = true; error.value = ''
  controller = new AbortController()
  try {
    const response = await createScriptDirectory(change, value, reference, controller.signal)
    if (!current(context)) return
    operation.value = response.data
    persist(context, reference, { operation_id: response.data.id, status: response.pending || response.cleanupPending ? 'unknown' : response.data.state })
    if (!response.pending && !response.cleanupPending && response.data.state === 'succeeded') {
      creating.value = false; name.value = ''; emit('created')
    }
  } catch (cause) {
    if (!current(context)) return
    error.value = message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'confirmation_required', 'unsupported_operation'].includes(cause.code ?? '')) {
      try { persist(context, reference, { status: 'rejected' }) } catch (storage) { storageError.value = message(storage) }
    }
  } finally { if (current(context)) busy.value = false }
}
async function inspect(reference: StoredReference) {
  const context = scope()
  if (!context || busy.value || reading.value) return
  selected.value = reference; operation.value = null; error.value = ''; reading.value = true
  controller = new AbortController()
  try {
    const value = await readDirectoryRequest(reference, controller.signal)
    if (!current(context)) return
    if (reference.target === createTarget && !isDirectoryCreateOperation(value)
      || reference.target === verifyTarget && value.kind === 'operations.reconcile' && !isDirectoryCreateAudit(value)
        && !['running', 'unknown'].includes(value.state)) throw new ApiError('read_error')
    operation.value = value
    if (reference.target === createTarget && isDirectoryCreateOperation(value)) {
      if (!terminal.has(reference.status ?? 'unknown')) persist(context, reference, { operation_id: value.id, status: 'unknown' })
    } else if (reference.target === verifyTarget) {
      persist(context, reference, { operation_id: value.id, status: value.state })
      applyAudit(context, value)
    }
  } catch (cause) { if (current(context)) error.value = message(cause) }
  finally { if (current(context)) reading.value = false }
}
async function verify() {
  const context = scope()
  const value = original.value
  if (!context || !value || busy.value || reading.value || !isDirectoryCreateOperation(value)) return
  const reference: StoredReference = { ...newRequestRef(), target: verifyTarget, status: 'unknown' }
  try { saveReference(context.instance, context.subject, reference); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  selected.value = reference; busy.value = true; error.value = ''; controller = new AbortController()
  try {
    const response = await verifyDirectoryCreate(value, reference, controller.signal)
    if (!current(context)) return
    operation.value = response.data
    persist(context, reference, { operation_id: response.data.id, status: response.pending ? 'unknown' : response.data.state })
    if (!response.pending) applyAudit(context, response.data)
  } catch (cause) { if (current(context)) error.value = message(cause) }
  finally { if (current(context)) busy.value = false }
}

watch([() => props.directory, () => session.instanceId, () => session.session], () => {
  stop(); creating.value = false; name.value = ''; preview.value = null; confirming.value = false
  selected.value = null; operation.value = null; references.value = []; error.value = ''; storageError.value = ''; busy.value = false; reading.value = false
  loadReferences()
}, { immediate: true, flush: 'sync' })
watch(name, () => { preview.value = null; confirming.value = false })
onBeforeUnmount(() => { disposed = true; stop(); clearInterval(timer) })
</script>

<template>
  <section class="directory-creator" :aria-label="msg('目录创建')" :aria-busy="busy || reading">
    <div class="section-heading"><h2 class="title-2">{{ msg('新建目录') }}</h2><button type="button" class="icon-button" :title="creating ? msg('收起新建目录') : msg('新建目录')" :aria-label="creating ? msg('收起新建目录') : msg('新建目录')" :disabled="!writable" @click="toggle"><X v-if="creating" :size="18" aria-hidden="true" /><FolderPlus v-else :size="18" aria-hidden="true" /></button></div>
    <p v-if="unresolved.length" class="error body-6" role="status">{{ msg('无法确认目录是否创建成功，请先查看操作记录') }}</p>
    <ToastStack><p v-if="error || storageError" class="error body-6" role="alert">{{ msg(error || storageError) }}</p><p v-if="isDirectoryCreateAudit(operation) && operation.result.cleanup_pending" class="error body-6" role="status">{{ msg('清理尚未完成，原路径仍被占用') }}</p></ToastStack>

          <section v-if="operation" class="directory-receipt" :aria-label="msg('目录操作结果')"><h3 class="title-3">{{ isDirectoryCreateAudit(operation) ? msg('目录确认结果') : msg('目录操作结果') }}</h3><p class="body-5" role="status" :data-state="operation.state">{{ msg(stateLabels[operation.state] ?? '结果待确认') }}</p><dl><div><dt>{{ msg('记录编号') }}</dt><dd class="mono">{{ operation.id }}</dd></div><div v-if="original"><dt>{{ msg('目录') }}</dt><dd class="mono">{{ isObject(original.result) && typeof original.result.path === 'string' ? original.result.path : '' }}</dd></div><div v-if="operation.code"><dt>{{ msg('结果代码') }}</dt><dd>{{ operation.code }}</dd></div></dl><button v-if="original && !isDirectoryCreateAudit(operation)" type="button" class="button-sm" :disabled="busy || reading" @click="verify"><ShieldCheck :size="18" aria-hidden="true" />{{ msg('查看上次操作结果') }}</button><p v-if="isDirectoryCreateAudit(operation) && operation.result.cleanup_pending" class="error body-6" role="status">{{ msg('清理尚未完成，原路径仍被占用') }}</p></section>

    <template v-if="creating">
      <div class="field"><label for="new-directory-name">{{ msg('目录名') }}</label><input id="new-directory-name" v-model="name" autocomplete="off" spellcheck="false" :disabled="!writable" :aria-invalid="!!name && !validName" /></div>
      <p class="body-6 mono directory-path">{{ path || (directory ? `${directory}/` : 'scripts/') }}</p>
      <button type="button" class="button-sm" :disabled="!writable || !validName || !validScriptPath(path)" @click="prepare"><Search :size="18" aria-hidden="true" />{{ msg('预览目录创建') }}</button>
    </template>
    <section v-if="references.length" class="directory-references" :aria-label="msg('目录操作记录')"><h3 class="title-3">{{ msg('目录操作记录') }}</h3><ol><li v-for="reference in references.slice().reverse()" :key="reference.request_id"><span class="mono body-6">{{ reference.request_id }}</span><span class="body-6">{{ msg(stateLabels[reference.status ?? 'unknown'] ?? '结果待确认') }}</span><button type="button" class="icon-button" :title="reference.target === verifyTarget ? msg('查看目录确认结果') : msg('查看目录创建结果')" :aria-label="msg('查看目录操作记录 {id}', { id: reference.request_id })" :disabled="busy || reading" @click="inspect(reference)"><Search :size="18" aria-hidden="true" /></button></li></ol></section>
    <section v-if="preview" class="directory-preview" :aria-label="msg('目录创建预览')"><h3 class="title-3">{{ msg('目录创建预览') }}</h3><dl><div><dt>{{ msg('路径') }}</dt><dd class="mono">{{ preview.effects.path }}</dd></div><div><dt>{{ msg('内容') }}</dt><dd>{{ msg('空目录') }}</dd></div><div><dt>{{ msg('有效至') }}</dt><dd>{{ formatDateTime(preview.expires_at) }}</dd></div></dl><p v-if="!previewReady" class="error body-6" role="status">{{ msg('预览已过期，请重新预览。') }}</p><button type="button" class="primary-button button-sm" :disabled="!previewReady" @click="confirming = true"><FolderPlus :size="18" aria-hidden="true" />{{ msg('确认目录创建') }}</button></section>
    <ConfirmDialog v-if="confirming && preview" :title="msg('确认目录创建')" :target-label="msg('目录')" :target="preview.effects.path" :version="preview.intent_hash" :confirm-label="msg('确认创建目录')" :disabled="!previewReady" @cancel="confirming = false" @confirm="submit"><p class="body-6">{{ msg('将在当前父目录中创建一个空目录，不会覆盖现有路径。') }}</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.directory-creator { min-width: 0; border-top: 1px solid #dfe2e7; padding-top: 20px; margin-top: 24px; }
.directory-path, .directory-references .mono, dd { overflow-wrap: anywhere; min-width: 0; }
.directory-preview, .directory-references, .directory-receipt { border-top: 1px solid #dfe2e7; margin-top: 20px; padding-top: 16px; min-width: 0; }
.directory-references ol { list-style: none; padding: 0; margin: 0; }
.directory-references li { display: grid; grid-template-columns: minmax(0, 1fr) auto 44px; gap: 12px; align-items: center; border-top: 1px solid #dfe2e7; padding: 8px 0; }
@media (max-width: 560px) { .directory-references li { grid-template-columns: minmax(0, 1fr) 44px; } .directory-references li > span:nth-child(2) { grid-row: 2; } .directory-references button { grid-column: 2; grid-row: 1 / 3; } }
</style>
