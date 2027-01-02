<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Download, Eye, FilePlus, RefreshCw, Save, Search, ShieldCheck, X } from '@lucide/vue'
import { ApiError, newRequestRef, type FileResponse } from '../api'
import { isObject, type Operation } from '../models'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { createScriptFile, isFileAudit, isFileOperation, maxFileContent, previewFileChange, previewFileCreate, readFileRequest, readScriptFile, scriptDownloadURL,
  validFileContent, validScriptPath, verifyFileOperation, writeFileChange, type FileChange, type FileCreate, type FileCreatePreview, type FilePreview, type ScriptFile } from '../scripts'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'
import { formatDateTime } from '../datetime'
import ToastStack from './ToastStack.vue'
import { runtimeIssue, scriptRuntime } from '../runtime-capabilities'
import type { RuntimeCatalog } from '../dependencies'

const props = defineProps<{ path?: string; taskId?: string; createDirectory?: string; runtimeCatalog?: RuntimeCatalog | null }>()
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
function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let v = bytes / 1024, i = 0
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++ }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2).replace(/0$/, '')} ${units[i]}`
}
const pageSizeLines = 1500
const currentLinePage = ref(1)
const totalLines = computed(() => draft.value ? draft.value.split('\n').length : 1)
const totalLinePages = computed(() => Math.max(1, Math.ceil(totalLines.value / pageSizeLines)))
const pagedMode = computed(() => totalLines.value > pageSizeLines)
const pageDraft = ref('')
let applyingPageDraft = false
let syncingExternalDraft = false

function buildPageSlice(page: number, source: string): string {
  const lines = source.split('\n')
  const start = (page - 1) * pageSizeLines
  return lines.slice(start, start + pageSizeLines).join('\n')
}
function setExternalDraft(value: string) {
  syncingExternalDraft = true
  draft.value = value
  if (currentLinePage.value > totalLinePages.value) currentLinePage.value = totalLinePages.value
  pageDraft.value = buildPageSlice(currentLinePage.value, value)
  void Promise.resolve().then(() => { syncingExternalDraft = false })
}
watch(pageDraft, val => {
  if (applyingPageDraft || syncingExternalDraft || !pagedMode.value) return
  const lines = draft.value.split('\n')
  const start = (currentLinePage.value - 1) * pageSizeLines
  const replacement = val.split('\n')
  lines.splice(start, pageSizeLines, ...replacement)
  draft.value = lines.join('\n')
})
function changeLinePage(next: number) {
  if (!pagedMode.value) return
  // Flush current pageDraft into full draft synchronously before switching
  const lines = draft.value.split('\n')
  const start = (currentLinePage.value - 1) * pageSizeLines
  lines.splice(start, pageSizeLines, ...pageDraft.value.split('\n'))
  const merged = lines.join('\n')
  const bounded = Math.max(1, Math.min(totalLinePagesOf(merged), next))
  currentLinePage.value = bounded
  applyingPageDraft = true
  pageDraft.value = buildPageSlice(bounded, merged)
  draft.value = merged
  void Promise.resolve().then(() => { applyingPageDraft = false })
}
function totalLinePagesOf(text: string) { return Math.max(1, Math.ceil((text ? text.split('\n').length : 1) / pageSizeLines)) }
watch(pagedMode, on => {
  if (on) { currentLinePage.value = 1; applyingPageDraft = true; pageDraft.value = buildPageSlice(1, draft.value); void Promise.resolve().then(() => { applyingPageDraft = false }) }
})
watch(draft, val => {
  // Keep pageDraft in sync when external code replaces full draft (reload etc.)
  if (pagedMode.value && !applyingPageDraft && buildPageSlice(currentLinePage.value, val) !== pageDraft.value && Math.abs(val.length - pageDraft.value.length) > 20) {
    applyingPageDraft = true
    pageDraft.value = buildPageSlice(currentLinePage.value, val)
    void Promise.resolve().then(() => { applyingPageDraft = false })
  }
}, { flush: 'post' })
const unresolved = computed(() => references.value.filter(item => !terminal.has(item.status ?? 'unknown')))
const canWrite = computed(() => !loading.value && !busy.value && !reading.value && !storageError.value && !unresolved.value.length)
const canEdit = computed(() => file.value?.editable && !needsRead.value && canWrite.value)
const createAvailable = computed(() => !props.path && !props.taskId && validScriptPath(props.createDirectory, true))
const createPath = computed(() => props.createDirectory ? `${props.createDirectory}/${createName.value}` : createName.value)
const canCreate = computed(() => createAvailable.value && creating.value && canWrite.value)
const createRuntime = computed(() => scriptRuntime(props.runtimeCatalog ?? null, createPath.value))
const createBlocked = computed(() => createRuntime.value?.status === 'unsupported')
const editRuntime = computed(() => scriptRuntime(props.runtimeCatalog ?? null, file.value?.path ?? ''))
const previewReady = computed(() => preview.value && preview.value.change.content === draft.value && Date.parse(preview.value.value.expires_at) > clock.value
  && (preview.value.mode === 'create' ? canCreate.value && !createBlocked.value && preview.value.change.path === createPath.value : canEdit.value && preview.value.change.file === file.value))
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
function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '文件操作未确认，请查看操作记录。' }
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
    if (!dirty.value) setExternalDraft(value.content ?? '')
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
  if (!change || ('path' in change ? !canCreate.value || createBlocked.value || !validScriptPath(change.path) : !canEdit.value || !dirty.value)) return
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
  file.value = null; draft.value = ''; baseline.value = ''; pageDraft.value = ''; currentLinePage.value = 1; preview.value = null; confirming.value = false; replaceDraft.value = false
  creating.value = false; createName.value = ''
  selected.value = null; operation.value = null; cleanupPending.value = null; references.value = []
  error.value = ''; storageError.value = ''; busy.value = false; reading.value = false; loading.value = false; needsRead.value = false
  void refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; stop(); clearInterval(timer); draft.value = ''; baseline.value = ''; preview.value = null })
defineExpose({ refresh })
</script>

<template>
  <section class="file-editor" :aria-label="msg('文件操作')" :aria-busy="loading || busy || reading">
    <div v-if="createAvailable" class="section-heading"><h2 class="title-2">{{ msg('新建文件') }}</h2><button type="button" class="icon-button" :title="creating ? msg('收起新建文件') : msg('新建文本文件')" :aria-label="creating ? msg('收起新建文件') : msg('新建文本文件')" :disabled="!canWrite" @click="creating = !creating"><X v-if="creating" :size="18" aria-hidden="true" /><FilePlus v-else :size="18" aria-hidden="true" /></button></div>
    <div v-if="path || taskId" class="section-heading"><h2 class="title-2">{{ taskId ? msg('任务配置文件') : msg('文件详情') }}</h2><button type="button" class="icon-button" :title="msg('重新加载文件')" :aria-label="msg('重新加载文件')" :disabled="loading || busy || reading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    <p v-if="loading" class="body-6" role="status">{{ msg('正在加载文件') }}</p>
    <ToastStack><p v-if="error || storageError" class="error body-6" role="alert">{{ msg(error || storageError) }}</p><p v-if="cleanupPending" class="error body-6" role="status">{{ msg('清理尚未完成，原路径仍被占用') }}</p><p v-else-if="cleanupPending === null && original" class="body-6">{{ msg('清理结果尚未确认') }}</p></ToastStack>

          <section v-if="operation" class="file-receipt" :aria-label="msg('文件操作结果')"><h3 class="title-3">{{ isFileAudit(operation) ? msg('文件确认结果') : msg('文件操作结果') }}</h3><p class="body-5" role="status" :data-state="operation.state">{{ msg(stateLabels[operation.state] ?? '结果待确认') }}</p><dl><div><dt>{{ msg('记录编号') }}</dt><dd class="mono">{{ operation.id }}</dd></div><div v-if="original"><dt>{{ msg('上次操作编号') }}</dt><dd class="mono">{{ original.id }}</dd></div><div v-if="receiptPath"><dt>{{ msg('原路径') }}</dt><dd class="mono">{{ receiptPath }}</dd></div><div v-if="operation.code"><dt>{{ msg('结果代码') }}</dt><dd>{{ operation.code }}</dd></div></dl><p v-if="cleanupPending" class="error body-6" role="status">{{ msg('清理尚未完成，原路径仍被占用') }}</p><p v-else-if="cleanupPending === null && original" class="body-6">{{ msg('清理结果尚未确认') }}</p><div class="file-actions"><button v-if="original" type="button" class="button-sm" :disabled="!canVerify" @click="verify"><ShieldCheck :size="18" aria-hidden="true" />{{ msg('查看上次操作结果') }}</button></div></section>

    <p v-if="needsRead" class="body-6" role="status">{{ msg('请重新加载文件后继续编辑') }}</p>
    <template v-if="createAvailable && creating">
       <div class="field"><label for="new-file-name">{{ msg('文件名') }}</label><input id="new-file-name" v-model="createName" autocomplete="off" spellcheck="false" :disabled="!canCreate" :aria-invalid="!!createName && (!validScriptPath(createPath) || createBlocked)" :aria-describedby="createBlocked ? 'new-file-compatibility' : undefined" /></div>
       <p v-if="createBlocked" id="new-file-compatibility" class="error body-6" role="status">{{ runtimeIssue(createRuntime) }} {{ msg('请使用兼容的文件类型。') }}</p>
      <p class="body-6 mono file-path">{{ createPath || (createDirectory ? `${createDirectory}/` : 'scripts/') }}</p>
      <div class="field file-text"><label for="new-file-content">{{ msg('文件文本') }}</label><textarea id="new-file-content" v-model="draft" rows="16" class="mono" autocomplete="off" spellcheck="false" :disabled="!canCreate" :aria-invalid="!validFileContent(draft)" /></div>
      <p class="body-6 file-size-bar" :class="{ error: !validFileContent(draft) }"><span>{{ formatBytes(draftBytes) }} / {{ formatBytes(maxFileContent) }}</span></p>
       <button type="button" class="button-sm" :disabled="!canCreate || createBlocked || !validScriptPath(createPath) || !validFileContent(draft)" @click="prepare"><Eye :size="18" aria-hidden="true" />{{ msg('预览文件创建') }}</button>
    </template>
    <template v-if="file">
      <p v-if="runtimeIssue(editRuntime)" class="body-6" role="status">{{ runtimeIssue(editRuntime) }} {{ msg('你仍可以查看和编辑这个文件。') }}</p>
      <dl><div><dt>{{ msg('路径') }}</dt><dd class="mono">{{ file.path }}</dd></div><div><dt>{{ msg('大小') }}</dt><dd>{{ formatBytes(file.size) }}</dd></div><div><dt>{{ msg('修改时间') }}</dt><dd>{{ formatDateTime(file.modified_at) }}</dd></div><div><dt>{{ msg('关联任务') }}</dt><dd>{{ msg('{count} 项任务', { count: file.references.config_tasks }) }}</dd></div></dl>
      <a class="button-sm file-download" :href="scriptDownloadURL(file)" download><Download :size="18" aria-hidden="true" />{{ msg('下载文件') }}</a>
      <template v-if="file.editable">
        <div v-if="pagedMode" class="pager-bar" :aria-label="msg('大文件分页')">
          <button type="button" class="button-sm" :disabled="currentLinePage <= 1" :aria-label="msg('上一页文件内容')" @click="changeLinePage(currentLinePage - 1)">{{ msg('上一页') }}</button>
          <span class="pager-info">{{ msg('第 {page} / {total} 页 · 共 {count} 行', { page: currentLinePage, total: totalLinePages, count: totalLines }) }}</span>
          <button type="button" class="button-sm" :disabled="currentLinePage >= totalLinePages" :aria-label="msg('下一页文件内容')" @click="changeLinePage(currentLinePage + 1)">{{ msg('下一页') }}</button>
          <span class="pager-range">{{ msg('当前显示 {first}–{last} 行', { first: (currentLinePage - 1) * pageSizeLines + 1, last: Math.min(currentLinePage * pageSizeLines, totalLines) }) }}</span>
        </div>
        <div class="field file-text"><label for="file-content">{{ taskId ? msg('配置文本') : msg('脚本文本') }}<span v-if="pagedMode" class="pager-inline-note">{{ msg('（已分页，每页 {count} 行）', { count: pageSizeLines }) }}</span></label><textarea v-if="pagedMode" id="file-content" v-model="pageDraft" rows="22" class="mono editor-code-area" autocomplete="off" autocapitalize="off" spellcheck="false" :disabled="!canEdit" :aria-invalid="!validFileContent(draft)" /><textarea v-else id="file-content" v-model="draft" rows="16" class="mono editor-code-area" autocomplete="off" autocapitalize="off" spellcheck="false" :disabled="!canEdit" :aria-invalid="!validFileContent(draft)" /></div>
        <div class="file-size-bar body-6" :class="{ error: !validFileContent(draft) }"><span>{{ msg('大小：') }}{{ formatBytes(draftBytes) }} / {{ formatBytes(maxFileContent) }}</span><span>{{ msg('{count} 行', { count: totalLines }) }}{{ dirty ? msg(' · 有未保存修改') : '' }}</span></div>
        <div class="file-actions"><button type="button" class="button-sm" :disabled="!canEdit || !dirty || !validFileContent(draft)" @click="prepare"><Eye :size="18" aria-hidden="true" />{{ msg('预览文件变更') }}</button><button v-if="dirty" type="button" class="button-sm" :disabled="!canEdit" @click="replaceDraft = true"><RefreshCw :size="18" aria-hidden="true" />{{ msg('载入最新内容') }}</button></div>
      </template>
      <p v-else class="body-6">{{ msg('只读文件') }}</p>
    </template>
    <section v-if="preview" class="file-preview" :aria-label="preview.mode === 'create' ? msg('文件创建预览') : msg('文件变更预览')"><h3 class="title-3">{{ preview.mode === 'create' ? msg('文件创建预览') : msg('文件变更预览') }}</h3><dl><div><dt>{{ msg('路径') }}</dt><dd class="mono">{{ preview.value.effects.path }}</dd></div><div v-if="preview.mode === 'create'"><dt>{{ msg('大小') }}</dt><dd>{{ formatBytes(preview.value.effects.size) }}</dd></div><div><dt>{{ msg('有效至') }}</dt><dd>{{ formatDateTime(preview.value.expires_at) }}</dd></div></dl><p v-if="!previewReady" class="error body-6" role="status">{{ msg('预览已过期，请重新预览。') }}</p><button type="button" class="primary-button button-sm" :disabled="!previewReady" @click="confirming = true"><Save :size="18" aria-hidden="true" />{{ preview.mode === 'create' ? msg('确认文件创建') : msg('确认文件变更') }}</button></section>
    <section v-if="references.length" class="file-references" :aria-label="msg('文件操作记录')"><h3 class="title-3">{{ msg('文件操作记录') }}</h3><p v-if="unresolved.length" class="error body-6" role="status">{{ msg('上次文件操作结果尚未确认，请不要重复操作') }}</p><ol><li v-for="reference in references.slice().reverse()" :key="reference.request_id"><span class="mono body-6">{{ reference.request_id }}</span><span class="body-6">{{ msg(stateLabels[reference.status ?? 'unknown'] ?? '结果待确认') }}</span><button type="button" class="icon-button" :title="msg('查看文件操作记录')" :aria-label="msg('查看文件操作记录 {id}', { id: reference.request_id })" :disabled="busy || reading || loading" @click="inspect(reference)"><Search :size="18" aria-hidden="true" /></button></li></ol></section>
    <ConfirmDialog v-if="confirming && preview" :title="preview.mode === 'create' ? msg('确认文件创建') : msg('确认文件变更')" :target-label="msg('文件')" :target="preview.value.effects.path" :version="previewVersion" :confirm-label="preview.mode === 'create' ? msg('确认创建文件') : msg('确认保存文件')" :disabled="!previewReady" @cancel="confirming = false" @confirm="submit" />
    <ConfirmDialog v-if="replaceDraft && file" :title="msg('放弃未保存的修改')" :target-label="msg('文件')" :target="file.path" :version="file.version" :confirm-label="msg('载入最新内容')" @cancel="replaceDraft = false" @confirm="setExternalDraft(file.content ?? ''); baseline = draft; replaceDraft = false" />
  </section>
</template>

<style scoped>
.file-editor { min-width: 0; border-top: 1px solid #dfe2e7; padding-top: 24px; margin-top: 24px; }
.file-text { margin-top: 20px; }
.file-path { overflow-wrap: anywhere; }
textarea.editor-code-area { width: 100%; min-height: 340px; resize: vertical; padding: 12px 14px; border: 1px solid #cfd6e6; border-radius: 10px; background: #fbfcfe; color: #263248; font-family: var(--ui-mono, ui-monospace, monospace); font-size: 13px; line-height: 21px; letter-spacing: 0; tab-size: 4; white-space: pre; overflow: auto; }
textarea.editor-code-area:focus { background: #fff; border-color: var(--primary); box-shadow: 0 0 0 3px rgba(47, 95, 208, .12); outline: none; }
.pager-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; margin-top: 16px; padding: 8px 12px; border: 1px solid var(--line); border-radius: 10px; background: #f7f9fd; }
.pager-bar .button-sm { min-height: 32px; height: 32px; padding: 4px 10px; font-size: 12px; }
.pager-info { font-size: 12px; font-weight: 600; color: var(--ink); }
.pager-range { margin-left: auto; font-size: 12px; color: var(--muted); }
.pager-inline-note { font-size: 12px; font-weight: 400; color: var(--muted); margin-left: 6px; }
.file-size-bar { display: flex; align-items: center; gap: 6px 16px; flex-wrap: wrap; margin: 6px 0 0; color: var(--muted); font-size: 13px; }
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
