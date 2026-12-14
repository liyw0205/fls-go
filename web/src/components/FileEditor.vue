<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Download, Eye, FilePlus, RefreshCw, Save, Search, ShieldCheck, X } from '@lucide/vue'
import { RouterLink } from 'vue-router'
import { ApiError, newRequestRef, type FileResponse } from '../api'
import { isObject, type Operation } from '../models'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { createScriptFile, isFileAudit, isFileOperation, maxFileContent, previewFileChange, previewFileCreate, readFileRequest, readScriptFile, scriptDownloadURL,
  validFileContent, validScriptPath, verifyFileOperation, writeFileChange, type FileChange, type FileCreate, type FileCreatePreview, type FilePreview, type ScriptFile } from '../scripts'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ path?: string; taskId?: string; createDirectory?: string }>()
const emit = defineEmits<{ saved: [path?: string] }>()
const session = useSessionStore()
const file = ref<ScriptFile | null>(null)
const draft = ref('')
const baseline = ref('')
const loading = ref(false)
const needsRead = ref(false)
const busy = ref(false)
const reading = ref(false)
const error = ref('')
const storageError = ref('')
type Prepared = { mode: 'update'; change: FileChange; value: FilePreview } | { mode: 'create'; change: FileCreate; value: FileCreatePreview }
const preview = ref<Prepared | null>(null)
const creating = ref(false)
const createName = ref('')
const confirming = ref(false)
const replaceDraft = ref(false)
const references = ref<StoredReference[]>([])
const selected = ref<StoredReference | null>(null)
const operation = ref<Operation | null>(null)
const cleanupPending = ref<boolean | null>(null)
const clock = ref(Date.now())
const timer = setInterval(() => { clock.value = Date.now() }, 1000)
let controller: AbortController | null = null
let epoch = 0
let disposed = false
const fileTargets = new Set(['scripts.create', 'scripts.create.verify', 'scripts.update', 'tasks.config.update', 'scripts.verify', 'tasks.config.verify'])
const terminal = new Set(['succeeded', 'failed', 'rejected'])
const dirty = computed(() => draft.value !== baseline.value)
const draftBytes = computed(() => new TextEncoder().encode(draft.value).byteLength)
const unresolved = computed(() => references.value.filter(item => !terminal.has(item.status ?? 'unknown')))
const canWrite = computed(() => !loading.value && !busy.value && !reading.value && !storageError.value && !unresolved.value.length)
const canEdit = computed(() => file.value?.editable && !needsRead.value && canWrite.value)
const createAvailable = computed(() => !props.path && !props.taskId && validScriptPath(props.createDirectory, true))
const createPath = computed(() => props.createDirectory ? `${props.createDirectory}/${createName.value}` : createName.value)
const canCreate = computed(() => createAvailable.value && creating.value && canWrite.value)
const previewReady = computed(() => preview.value && preview.value.change.content === draft.value && Date.parse(preview.value.value.expires_at) > clock.value
  && (preview.value.mode === 'create' ? canCreate.value && preview.value.change.path === createPath.value : canEdit.value && preview.value.change.file === file.value))
const previewVersion = computed(() => preview.value?.mode === 'update' ? preview.value.value.effects.expected_version : preview.value?.value.effects.content_sha256 ?? '')
const original = computed(() => isFileAudit(operation.value) ? operation.value.result.operation : isFileOperation(operation.value) ? operation.value : null)
const canVerify = computed(() => original.value && !busy.value && !reading.value && !loading.value && !storageError.value
  && !unresolved.value.some(item => item.target?.endsWith('.verify')))
const stateLabels: Record<string, string> = { succeeded: '已成功', failed: '已失败', running: '运行中', unknown: '结果未知', rejected: '已拒绝' }
const receiptPath = computed(() => original.value && isObject(original.value.result) && typeof original.value.result.path === 'string' ? original.value.result.path : '')

function scope() {
  return session.authenticated && session.instanceId && session.session ? { instance: session.instanceId, subject: session.session.subject, session: session.session, epoch } : null
}
function current(value: NonNullable<ReturnType<typeof scope>>) {
  return !disposed && value.epoch === epoch && value.instance === session.instanceId && value.session === session.session
}
function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '文件操作未确认，请查询原请求。' }
function loadReferences() {
  const context = scope()
  if (!context) return
  try { references.value = listReferences(context.instance, context.subject).filter(item => fileTargets.has(item.target ?? '')); storageError.value = '' }
  catch (cause) { storageError.value = message(cause) }
}
function stop() { epoch++; controller?.abort(); controller = null }
async function refresh() {
  if (busy.value || reading.value) return
  stop()
  preview.value = null
  confirming.value = false
  replaceDraft.value = false
  loadReferences()
  const context = scope()
  if (!context || !props.path && !props.taskId) return
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  file.value = null
  try {
    const value = await readScriptFile(props.path ?? '', props.taskId, signal)
    if (!current(context)) return
    file.value = value
    needsRead.value = false
    if (!dirty.value) draft.value = value.content ?? ''
    baseline.value = value.content ?? ''
  } catch (cause) {
    if (current(context)) {
      error.value = message(cause)
      if (cause instanceof ApiError && cause.code === 'stale_revision') needsRead.value = true
    }
  }
  finally { if (current(context)) loading.value = false }
}
async function prepare() {
  const context = scope()
  if (!context || !validFileContent(draft.value)) return
  const change: FileCreate | FileChange | null = creating.value ? { path: createPath.value, content: draft.value } : file.value ? { file: file.value, content: draft.value } : null
  if (!change || ('path' in change ? !canCreate.value || !validScriptPath(change.path) : !canEdit.value || !dirty.value)) return
  busy.value = true
  error.value = ''
  preview.value = null
  controller = new AbortController()
  try {
    const prepared: Prepared = 'path' in change ? { mode: 'create', change, value: await previewFileCreate(change, controller.signal) }
      : { mode: 'update', change, value: await previewFileChange(change, controller.signal) }
    if (current(context) && change.content === draft.value
      && ('path' in change ? change.path === createPath.value : change.file === file.value)) preview.value = prepared
  } catch (cause) {
    if (current(context)) {
      error.value = message(cause)
      if (cause instanceof ApiError && cause.code === 'stale_revision') needsRead.value = true
    }
  }
  finally { if (current(context)) busy.value = false }
}
function persist(context: NonNullable<ReturnType<typeof scope>>, reference: StoredReference, patch: Partial<StoredReference>) {
  updateReference(context.instance, context.subject, reference.request_id, patch)
  loadReferences()
  if (selected.value?.request_id === reference.request_id) selected.value = { ...reference, ...patch }
}
function applyAudit(context: NonNullable<ReturnType<typeof scope>>, value: Operation) {
  if (!isFileAudit(value)) return
  const original = value.result.operation
  needsRead.value = original.kind !== 'scripts.create'
  cleanupPending.value = value.result.cleanup_pending
  for (const reference of references.value.filter(item => item.target === original.kind
    && (item.operation_id === original.id || item.request_id === original.request_id))) {
    persist(context, reference, { operation_id: original.id, status: value.result.cleanup_pending || !['succeeded', 'failed'].includes(original.state) ? 'unknown' : original.state })
  }
}
function accept(context: NonNullable<ReturnType<typeof scope>>, reference: StoredReference, response: FileResponse<Operation>, audit: boolean) {
  operation.value = response.data
  cleanupPending.value = response.cleanupPending
  persist(context, reference, { operation_id: response.data.id, status: response.pending || response.cleanupPending ? 'unknown' : response.data.state })
  if (audit && !response.pending) applyAudit(context, response.data)
}
async function submit() {
  confirming.value = false
  const context = scope()
  const prepared = preview.value
  if (!context || !prepared || !previewReady.value) { error.value = '预览已过期或文件已变化，请重新预览。'; return }
  const reference: StoredReference = { ...newRequestRef(), target: prepared.value.kind, status: 'unknown' }
  error.value = ''
  try { saveReference(context.instance, context.subject, reference); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  selected.value = reference
  operation.value = null
  cleanupPending.value = null
  preview.value = null
  busy.value = true
  controller = new AbortController()
  try {
    const response = prepared.mode === 'create' ? await createScriptFile(prepared.change, prepared.value, reference, controller.signal)
      : await writeFileChange(prepared.change, prepared.value, reference, controller.signal)
    if (!current(context)) return
    accept(context, reference, response, false)
    needsRead.value = prepared.mode === 'update'
    if (!response.pending && !response.cleanupPending && response.data.state === 'succeeded') {
      baseline.value = prepared.change.content
      emit('saved', prepared.mode === 'create' ? prepared.change.path : undefined)
    }
  } catch (cause) {
    if (!current(context)) return
    error.value = message(cause)
    // These structured failures happen before the server claims a fresh write.
    if (cause instanceof ApiError && (cause.kind === 'invalid_request' && cause.status === undefined
      || ['invalid_request', 'stale_revision', 'config_file_not_set', 'confirmation_required', 'unsupported_operation', 'write_too_large'].includes(cause.code ?? ''))) {
      needsRead.value = true
      try { persist(context, reference, { status: 'rejected' }) } catch (storage) { storageError.value = message(storage) }
    }
  } finally { if (current(context)) busy.value = false }
}
async function inspect(reference: StoredReference) {
  const context = scope()
  if (!context || busy.value || reading.value || loading.value) return
  reading.value = true
  selected.value = reference
  operation.value = null
  cleanupPending.value = null
  error.value = ''
  controller = new AbortController()
  try {
    const value = await readFileRequest(reference, controller.signal)
    if (!current(context)) return
    const expectedKind = reference.target === 'scripts.verify' ? 'scripts.update' : reference.target === 'scripts.create.verify' ? 'scripts.create' : 'tasks.config.update'
    if (reference.target?.endsWith('.verify') ? !isFileAudit(value) || value.result.operation.kind !== expectedKind : !isFileOperation(value) || value.kind !== reference.target) throw new ApiError('read_error')
    operation.value = value
    // A GET has no cleanup status. An uncertain original stays locked until verify.
    persist(context, reference, { operation_id: value.id, status: isFileAudit(value) ? value.state : terminal.has(reference.status ?? 'unknown') ? value.state : 'unknown' })
    applyAudit(context, value)
  } catch (cause) { if (current(context)) error.value = message(cause) }
  finally { if (current(context)) reading.value = false }
}
async function verify() {
  const context = scope()
  const value = original.value
  if (!context || !value || !canVerify.value) return
  const reference: StoredReference = { ...newRequestRef(), target: value.kind === 'scripts.create' ? 'scripts.create.verify' : value.kind === 'scripts.update' ? 'scripts.verify' : 'tasks.config.verify', status: 'unknown' }
  try { saveReference(context.instance, context.subject, reference); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  selected.value = reference
  busy.value = true
  error.value = ''
  controller = new AbortController()
  try {
    const response = await verifyFileOperation(value, reference, controller.signal)
    if (current(context)) accept(context, reference, response, true)
  } catch (cause) { if (current(context)) error.value = message(cause) }
  finally { if (current(context)) busy.value = false }
}
watch([draft, createName, creating], () => { preview.value = null; confirming.value = false })
watch([() => props.path, () => props.taskId, () => props.createDirectory, () => session.instanceId, () => session.session], () => {
  stop()
  file.value = null; draft.value = ''; baseline.value = ''; preview.value = null; confirming.value = false; replaceDraft.value = false
  creating.value = false; createName.value = ''
  selected.value = null; operation.value = null; cleanupPending.value = null; references.value = []
  error.value = ''; storageError.value = ''; busy.value = false; reading.value = false; loading.value = false; needsRead.value = false
  void refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; stop(); clearInterval(timer); draft.value = ''; baseline.value = ''; preview.value = null })
defineExpose({ refresh })
</script>

<template>
  <section class="file-editor" aria-label="文件与原请求" :aria-busy="loading || busy || reading">
    <div v-if="createAvailable" class="section-heading"><h2 class="title-2">新建文件</h2><button type="button" class="icon-button" :title="creating ? '收起新建文件' : '新建文本文件'" :aria-label="creating ? '收起新建文件' : '新建文本文件'" :disabled="!canWrite" @click="creating = !creating"><X v-if="creating" :size="18" aria-hidden="true" /><FilePlus v-else :size="18" aria-hidden="true" /></button></div>
    <div v-if="path || taskId" class="section-heading"><h2 class="title-2">{{ taskId ? '任务配置文件' : '文件详情' }}</h2><button type="button" class="icon-button" title="重新读取文件" aria-label="重新读取文件" :disabled="loading || busy || reading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    <p v-if="loading" class="body-6" role="status">正在读取文件</p>
    <p v-if="error || storageError" class="error body-6" role="alert">{{ error || storageError }}</p>
    <p v-if="needsRead" class="body-6" role="status">请重新读取文件后继续编辑</p>
    <template v-if="createAvailable && creating">
      <div class="field"><label for="new-file-name">文件名</label><input id="new-file-name" v-model="createName" autocomplete="off" spellcheck="false" :disabled="!canCreate" :aria-invalid="!!createName && !validScriptPath(createPath)" /></div>
      <p class="body-6 mono file-path">{{ createPath || (createDirectory ? `${createDirectory}/` : 'scripts/') }}</p>
      <div class="field file-text"><label for="new-file-content">文件文本</label><textarea id="new-file-content" v-model="draft" rows="16" class="mono" autocomplete="off" spellcheck="false" :disabled="!canCreate" :aria-invalid="!validFileContent(draft)" /></div>
      <p class="body-6" :class="{ error: !validFileContent(draft) }">{{ draftBytes }} / {{ maxFileContent }} 字节</p>
      <button type="button" class="button-sm" :disabled="!canCreate || !validScriptPath(createPath) || !validFileContent(draft)" @click="prepare"><Eye :size="18" aria-hidden="true" />预览文件创建</button>
    </template>
    <template v-if="file">
      <dl><div><dt>路径</dt><dd class="mono">{{ file.path }}</dd></div><div><dt>文件版本</dt><dd class="mono">{{ file.version }}</dd></div><div v-if="file.task_id"><dt>任务修订</dt><dd>{{ file.task_revision }}</dd></div><div><dt>大小</dt><dd>{{ file.size }} 字节</dd></div><div><dt>修改时间</dt><dd>{{ file.modified_at }}</dd></div><div><dt>配置引用</dt><dd>{{ file.references.config_tasks }} 项任务</dd></div></dl>
      <a class="button-sm file-download" :href="scriptDownloadURL(file)" download><Download :size="18" aria-hidden="true" />下载此版本</a>
      <template v-if="file.editable">
        <div class="field file-text"><label for="file-content">{{ taskId ? '配置文本' : '脚本文本' }}</label><textarea id="file-content" v-model="draft" rows="16" class="mono" autocomplete="off" spellcheck="false" :disabled="!canEdit" :aria-invalid="!validFileContent(draft)" /></div>
        <p class="body-6" :class="{ error: !validFileContent(draft) }">{{ draftBytes }} / {{ maxFileContent }} 字节{{ dirty ? ' · 有未保存修改' : '' }}</p>
        <div class="file-actions"><button type="button" class="button-sm" :disabled="!canEdit || !dirty || !validFileContent(draft)" @click="prepare"><Eye :size="18" aria-hidden="true" />预览文件变更</button><button v-if="dirty" type="button" class="button-sm" :disabled="!canEdit" @click="replaceDraft = true"><RefreshCw :size="18" aria-hidden="true" />采用新读取内容</button></div>
      </template>
      <p v-else class="body-6">只读文件</p>
    </template>
    <section v-if="preview" class="file-preview" :aria-label="preview.mode === 'create' ? '文件创建预览' : '文件变更预览'"><h3 class="title-3">{{ preview.mode === 'create' ? '文件创建预览' : '文件变更预览' }}</h3><dl><div><dt>路径</dt><dd class="mono">{{ preview.value.effects.path }}</dd></div><div v-if="preview.mode === 'update'"><dt>原版本</dt><dd class="mono">{{ preview.value.effects.expected_version }}</dd></div><div v-else><dt>大小</dt><dd>{{ preview.value.effects.size }} 字节</dd></div><div><dt>文本摘要</dt><dd class="mono">{{ preview.value.effects.content_sha256 }}</dd></div><div><dt>到期时间</dt><dd>{{ preview.value.expires_at }}</dd></div></dl><p v-if="!previewReady" class="error body-6" role="status">预览已过期，请重新预览。</p><button type="button" class="primary-button button-sm" :disabled="!previewReady" @click="confirming = true"><Save :size="18" aria-hidden="true" />{{ preview.mode === 'create' ? '确认文件创建' : '确认文件变更' }}</button></section>
    <section v-if="references.length" class="file-references" aria-label="文件原请求"><h3 class="title-3">文件原请求</h3><p v-if="unresolved.length" class="error body-6" role="status">原文件操作结果待核对，请勿重复提交</p><ol><li v-for="reference in references.slice().reverse()" :key="reference.request_id"><span class="mono body-6">{{ reference.request_id }}</span><span class="body-6">{{ stateLabels[reference.status ?? 'unknown'] ?? '结果待核对' }}</span><button type="button" class="icon-button" title="查询原文件请求" :aria-label="`查询原文件请求 ${reference.request_id}`" :disabled="busy || reading || loading" @click="inspect(reference)"><Search :size="18" aria-hidden="true" /></button></li></ol></section>
    <section v-if="operation" class="file-receipt" aria-label="文件操作回执"><h3 class="title-3">{{ isFileAudit(operation) ? '文件核对回执' : '文件操作回执' }}</h3><p class="body-5" role="status" :data-state="operation.state">{{ stateLabels[operation.state] }}</p><dl><div><dt>操作 ID</dt><dd class="mono">{{ operation.id }}</dd></div><div v-if="original"><dt>原操作</dt><dd class="mono">{{ original.id }}</dd></div><div v-if="receiptPath"><dt>原路径</dt><dd class="mono">{{ receiptPath }}</dd></div><div v-if="operation.code"><dt>结果代码</dt><dd>{{ operation.code }}</dd></div></dl><p v-if="cleanupPending" class="error body-6" role="status">清理未决，原路径仍被占用</p><p v-else-if="cleanupPending === null && original" class="body-6">原清理状态未核对</p><div class="file-actions"><button v-if="original" type="button" class="button-sm" :disabled="!canVerify" @click="verify"><ShieldCheck :size="18" aria-hidden="true" />核对原文件证据</button><RouterLink v-if="selected" class="body-6" :to="{ name: 'operations', query: { request_id: selected.request_id } }">查询原请求</RouterLink></div></section>
    <ConfirmDialog v-if="confirming && preview" :title="preview.mode === 'create' ? '确认文件创建' : '确认文件变更'" target-label="文件" :target="preview.value.effects.path" :version="previewVersion" :confirm-label="preview.mode === 'create' ? '确认创建文件' : '确认保存文件'" :disabled="!previewReady" @cancel="confirming = false" @confirm="submit"><dl><div><dt>文本摘要</dt><dd class="mono">{{ preview.value.effects.content_sha256 }}</dd></div><div v-if="preview.mode === 'update' && preview.value.effects.task_id"><dt>任务修订</dt><dd>{{ preview.value.effects.task_revision }}</dd></div></dl></ConfirmDialog>
    <ConfirmDialog v-if="replaceDraft && file" title="替换内存草稿" target-label="文件" :target="file.path" :version="file.version" confirm-label="采用新读取内容" @cancel="replaceDraft = false" @confirm="draft = file.content ?? ''; baseline = draft; replaceDraft = false" />
  </section>
</template>

<style scoped>
.file-editor { min-width: 0; border-top: 1px solid #dfe2e7; padding-top: 24px; margin-top: 24px; }
.file-text { margin-top: 20px; }
.file-path { overflow-wrap: anywhere; }
textarea { width: 100%; min-height: 320px; resize: vertical; font-size: 14px; line-height: 20px; tab-size: 4; }
.file-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; }
.file-download { display: inline-flex; align-items: center; gap: 8px; }
a { color: #056451; overflow-wrap: anywhere; }
.file-preview, .file-references, .file-receipt { border-top: 1px solid #dfe2e7; margin-top: 24px; padding-top: 20px; min-width: 0; }
.file-references ol { list-style: none; padding: 0; margin: 0; }
.file-references li { display: grid; grid-template-columns: minmax(0, 1fr) auto 44px; gap: 12px; align-items: center; border-top: 1px solid #dfe2e7; padding: 8px 0; }
.file-references .mono { overflow-wrap: anywhere; }
[data-state="succeeded"] { color: #056451; }
[data-state="failed"], [data-state="unknown"] { color: #a0263b; }
@media (max-width: 560px) { .file-references li { grid-template-columns: minmax(0, 1fr) 44px; } .file-references li > span:nth-child(2) { grid-row: 2; } .file-references button { grid-column: 2; grid-row: 1 / 3; } }
</style>
