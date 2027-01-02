<script setup lang="ts">
import { locale, msg } from '../i18n'
import { formatDateTime } from '../datetime'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Eye, FolderInput, Search, ShieldCheck, Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef, type FileResponse } from '../api'
import { type Operation } from '../models'
import { RouterLink } from 'vue-router'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { executeScriptChange, isChangeAudit, isChangeOperation, prepareScriptChange, previewScriptChange, readChangeRequest, verifyScriptChange,
  appliedRenameResult, isTaskFileReferenceOperation, previewTaskFileReferenceUpdate, readTaskFileReferenceImpacts, readTaskFileReferenceRequest,
  updateTaskFileReferences, validScriptPath, type ChangePreview, type ChangeRequest, type FileReferencePreview, type ScriptChangePreview,
  type TaskFileReferencePreview, type TaskFileReferenceUpdate } from '../scripts'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'
import ToastStack from './ToastStack.vue'

const emit = defineEmits<{ changed: [] }>()
function referenceField(field: string) {
  if (field === 'config_path') return msg('配置路径')
  if (field === 'command') return msg('命令')
  return field
}
const props = defineProps<{ initialPath?: string; directory?: string; initialAction?: 'rename' | 'delete'; initialDestination?: string; lockAction?: boolean }>()
const session = useSessionStore()
const action = ref<'rename' | 'delete'>(props.initialAction ?? 'rename')
const source = ref(props.initialPath ?? '')
const destination = ref(props.initialDestination ?? '')
const manualReviewed = ref(false)
const preview = ref<ScriptChangePreview | null>(null)
const confirmation = ref<ChangePreview | null>(null)
const operation = ref<Operation | null>(null)
const renamePreview = ref<{ action: 'rename'; destination: string; snapshot: { path: string }; references: Pick<FileReferencePreview, 'items' | 'version'> } | null>(null)
const referenceConfirmation = ref<TaskFileReferencePreview | null>(null)
const referenceOperation = ref<Operation | null>(null)
const selectedConfig = ref<Record<string, boolean>>({})
const configPaths = ref<Record<string, string>>({})
const selected = ref<StoredReference | null>(null)
const references = ref<StoredReference[]>([])
const busy = ref(false)
const reading = ref(false)
const confirming = ref(false)
const error = ref('')
const storageError = ref('')
const clock = ref(Date.now())
const timer = setInterval(() => { clock.value = Date.now() }, 1000)
let controller: AbortController | null = null
let epoch = 0
let disposed = false
const targets = new Set(['scripts.change', 'scripts.change.verify'])
const referenceTargets = new Set(['tasks.file-references.update'])
const terminal = new Set(['succeeded', 'failed', 'rejected'])
const context = computed(() => session.authenticated && session.instanceId && session.session ? { instance: session.instanceId, subject: session.session.subject, session: session.session } : null)
const validSource = computed(() => validScriptPath(source.value))
const validDestination = computed(() => action.value === 'delete' ? !destination.value : validScriptPath(destination.value))
const canPreview = computed(() => !busy.value && !reading.value && !!context.value && validSource.value && validDestination.value && (action.value === 'delete' || destination.value !== source.value))
const previewReady = computed(() => !!preview.value && !!confirmation.value && Date.parse(confirmation.value.expires_at) > clock.value && manualReviewed.value === confirmation.value.effects.manual_reviewed)
const unresolved = computed(() => references.value.filter(ref => !terminal.has(ref.status ?? 'unknown')))
const canVerify = computed(() => !!operation.value && isChangeOperation(operation.value) && !busy.value && !reading.value && !unresolved.value.some(ref => ref.target === 'scripts.change.verify'))
const safeConfigReferences = computed(() => (renamePreview.value?.references.items ?? []).filter(item => item.fields.length === 1 && item.fields[0] === 'config_path'
  && item.suggested_config_path !== null && !item.manual && !item.active))
const selectedConfigReferences = computed(() => safeConfigReferences.value.filter(item => selectedConfig.value[item.task_id]))
function sourceConfigPath(item: FileReferencePreview['items'][number], sourcePath: string, destinationPath: string): string | null {
  const mapped = item.suggested_config_path
  if (!mapped || (mapped !== destinationPath && !mapped.startsWith(`${destinationPath}/`))) return null
  const suffix = mapped === destinationPath ? '' : mapped.slice(destinationPath.length + 1)
  return suffix ? `${sourcePath}/${suffix}` : sourcePath
}
const referenceInput = computed<TaskFileReferenceUpdate | null>(() => {
  const change = renamePreview.value
  const changed = operation.value
  if (!change || change.action !== 'rename' || !changed || !isChangeOperation(changed) || changed.state !== 'succeeded' || !selectedConfigReferences.value.length) return null
  const items = selectedConfigReferences.value.map(item => ({
    task_id: item.task_id,
    revision: item.revision,
    current_path: sourceConfigPath(item, change.snapshot.path, change.destination) ?? '',
    config_path: configPaths.value[item.task_id] ?? '',
  }))
  if (items.some(item => !validScriptPath(item.current_path) || !validScriptPath(item.config_path))) return null
  return { change_operation_id: changed.id, change_operation_version: changed.version, source_path: change.snapshot.path, destination_path: change.destination,
    references_version: change.references.version, items }
})
const referenceReady = computed(() => !!referenceInput.value && !!referenceConfirmation.value && Date.parse(referenceConfirmation.value.expires_at) > clock.value)
const stateLabels: Record<string, string> = { succeeded: '已成功', failed: '已失败', running: '运行中', unknown: '结果未知', rejected: '已拒绝' }

function scope() { return context.value ? { instance: context.value.instance, subject: context.value.subject } : null }
function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '无法确认文件变更是否完成，请查看操作记录。' }
function loadReferences() {
  const current = scope()
  if (!current) return
  try { references.value = listReferences(current.instance, current.subject).filter(ref => targets.has(ref.target ?? '') || referenceTargets.has(ref.target ?? '')); storageError.value = '' }
  catch (cause) { storageError.value = message(cause) }
}
function stop() { epoch++; controller?.abort(); controller = null }
function current(id: number) { return !disposed && id === epoch && !!context.value }
function changeRequest(value: ScriptChangePreview): ChangeRequest {
  return { action: value.action, path: value.snapshot.path, ...(value.action === 'rename' ? { destination: value.destination, destination_version: value.destination_version } : {}), snapshot_version: value.snapshot.version, references_version: value.references.version, manual_reviewed: manualReviewed.value }
}
async function prepare() {
  if (!canPreview.value) return
  stop(); const id = epoch; busy.value = true; error.value = ''; preview.value = null; confirmation.value = null; controller = new AbortController()
  try {
    const observed = await previewScriptChange(action.value, source.value, action.value === 'rename' ? destination.value : '', controller.signal)
    const change = changeRequest(observed)
    const token = await prepareScriptChange(change, controller.signal)
    if (current(id)) { preview.value = observed; confirmation.value = token }
  } catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) busy.value = false }
}
function persist(ref: StoredReference, patch: Partial<StoredReference>) {
  const current = scope(); if (!current) return
  try { updateReference(current.instance, current.subject, ref.request_id, patch); loadReferences() }
  catch (cause) { storageError.value = message(cause) }
}
function accept(ref: StoredReference, response: FileResponse<Operation>) {
  operation.value = response.data; selected.value = ref
  persist(ref, { operation_id: response.data.id, status: response.pending || response.cleanupPending ? 'unknown' : response.data.state })
}
function acceptReference(ref: StoredReference, response: Operation) {
  referenceOperation.value = response
  persist(ref, { operation_id: response.id, status: response.state })
}
async function restoreReferenceContext(value: Operation, signal: AbortSignal, id: number) {
  const result = appliedRenameResult(value)
  if (!result || !result.destination) return
  const references = await readTaskFileReferenceImpacts(result.path, result.destination, signal)
  if (!current(id)) return
  if (references.version !== result.references_version) throw new ApiError('conflict')
  renamePreview.value = { action: 'rename', destination: result.destination, snapshot: { path: result.path }, references }
  selectedConfig.value = {}
  configPaths.value = references.items.reduce<Record<string, string>>((paths, item) => {
    if (item.suggested_config_path !== null) paths[item.task_id] = item.suggested_config_path
    return paths
  }, {})
  referenceConfirmation.value = null
  referenceOperation.value = null
}
async function submit() {
  if (!preview.value || !confirmation.value || !previewReady.value || !context.value) return
  confirming.value = false; const ref: StoredReference = { ...newRequestRef(), target: 'scripts.change', status: 'unknown' }
  try { saveReference(context.value.instance, context.value.subject, ref); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  const id = epoch; selected.value = ref; busy.value = true; error.value = ''; controller = new AbortController()
  try {
    const observed = preview.value
    const response = await executeScriptChange(changeRequest(observed), confirmation.value, ref, controller.signal)
    accept(ref, response)
    preview.value = null; confirmation.value = null
    if (response.data.state === 'succeeded') emit('changed')
    if (appliedRenameResult(response.data)) await restoreReferenceContext(response.data, controller.signal, id)
  }
  catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) busy.value = false }
}
async function inspect(ref: StoredReference) {
  if (!context.value || busy.value || reading.value) return
  if (ref.target === 'scripts.change') {
    renamePreview.value = null
    referenceConfirmation.value = null
    referenceOperation.value = null
    selectedConfig.value = {}
  }
  const id = epoch; reading.value = true; error.value = ''; selected.value = ref; controller = new AbortController()
  try {
    const value = ref.target === 'tasks.file-references.update' ? await readTaskFileReferenceRequest(ref, controller.signal) : await readChangeRequest(ref, controller.signal)
    if (!current(id)) return
    if (ref.target === 'tasks.file-references.update') {
      if (!isTaskFileReferenceOperation(value)) throw new ApiError('read_error')
      referenceOperation.value = value; persist(ref, { operation_id: value.id, status: value.state })
    } else {
      operation.value = value; persist(ref, { operation_id: value.id, status: ['succeeded', 'failed', 'rejected', 'cancelled'].includes(value.state) ? value.state : 'unknown' })
      if (ref.target === 'scripts.change' && isChangeOperation(value) && value.state === 'succeeded') await restoreReferenceContext(value, controller.signal, id)
    }
  } catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) reading.value = false }
}
async function previewReferences() {
  const input = referenceInput.value
  if (!input || busy.value || reading.value) return
  const id = epoch; busy.value = true; error.value = ''; referenceConfirmation.value = null; controller = new AbortController()
  try { const value = await previewTaskFileReferenceUpdate(input, controller.signal); if (current(id)) referenceConfirmation.value = value }
  catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) busy.value = false }
}
async function submitReferences() {
  const input = referenceInput.value
  if (!input || !referenceConfirmation.value || !referenceReady.value || !context.value) return
  const ref: StoredReference = { ...newRequestRef(), target: 'tasks.file-references.update', status: 'unknown' }
  try { saveReference(context.value.instance, context.value.subject, ref); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  const id = epoch; busy.value = true; error.value = ''; controller = new AbortController()
  try { acceptReference(ref, await updateTaskFileReferences(input, referenceConfirmation.value, ref, controller.signal)); referenceConfirmation.value = null }
  catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) busy.value = false }
}
async function verify() {
  if (!context.value || !operation.value || !isChangeOperation(operation.value) || !canVerify.value) return
  const ref: StoredReference = { ...newRequestRef(), target: 'scripts.change.verify', status: 'unknown' }
  try { saveReference(context.value.instance, context.value.subject, ref); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  const id = epoch; selected.value = ref; busy.value = true; controller = new AbortController()
  try { accept(ref, await verifyScriptChange(operation.value, ref, controller.signal)) }
  catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) busy.value = false }
}
watch(() => props.initialPath, value => { if (!busy.value && !reading.value) source.value = value ?? '' })
watch([action, source, destination, manualReviewed], () => { preview.value = null; confirmation.value = null; renamePreview.value = null; referenceConfirmation.value = null; referenceOperation.value = null })
watch([() => session.instanceId, () => session.session], () => { stop(); operation.value = null; renamePreview.value = null; referenceConfirmation.value = null; referenceOperation.value = null; selected.value = null; loadReferences() }, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; stop(); clearInterval(timer) })
</script>

<template>
  <section class="change-editor" :aria-label="msg('脚本重命名与删除')" :aria-busy="busy || reading">
    <div class="section-heading"><h2 class="title-2">{{ msg('文件或目录变更') }}</h2><span class="body-6">{{ msg('先预览，再确认') }}</span></div>
    <div class="change-form">
      <label v-if="!lockAction" class="field"><span>{{ msg('操作类型') }}</span><select v-model="action" :disabled="busy || reading || lockAction"><option value="rename">{{ msg('重命名或移动') }}</option><option value="delete">{{ msg('删除') }}</option></select></label>
      <label class="field"><span>{{ msg('原路径') }}</span><input v-model="source" :readonly="lockAction" autocomplete="off" spellcheck="false" :disabled="busy || reading" /></label>
      <label v-if="action === 'rename'" class="field"><span>{{ msg('新路径') }}</span><input v-model="destination" autocomplete="off" spellcheck="false" :disabled="busy || reading" /></label>
      <label class="check"><input v-model="manualReviewed" type="checkbox" :disabled="busy || reading" />{{ msg('我已检查无法自动识别的任务命令') }}</label>
      <button type="button" class="button-sm" :disabled="!canPreview" @click="prepare"><Eye :size="18" aria-hidden="true" />{{ msg('预览变更') }}</button>
    </div>
    <ToastStack><p v-if="error || storageError" class="error body-6" role="alert">{{ msg(error || storageError) }}</p></ToastStack>
    <section v-if="operation" class="change-receipt" :aria-label="msg('变更结果')"><h3 class="title-3">{{ isChangeAudit(operation) ? msg('变更确认结果') : msg('变更结果') }}</h3><p class="body-5" role="status">{{ msg(stateLabels[operation.state] ?? '结果待确认') }}</p><p v-if="operation.code" class="body-6">{{ operation.code }}</p><button v-if="isChangeOperation(operation)" type="button" class="button-sm" :disabled="!canVerify" @click="verify"><ShieldCheck :size="18" aria-hidden="true" />{{ msg('查看上次变更结果') }}</button></section>

    <section v-if="preview && confirmation" class="change-preview" :aria-label="msg('文件变更预览')">
      <dl><div><dt>{{ msg('目标') }}</dt><dd class="mono">{{ preview.snapshot.path }}</dd></div><div v-if="preview.action === 'rename'"><dt>{{ msg('新路径') }}</dt><dd class="mono">{{ preview.destination }}</dd></div></dl>
      <p class="body-6">{{ msg('{files} 个文件，{directories} 个目录，{bytes} 字节', { files: preview.snapshot.files, directories: preview.snapshot.directories, bytes: preview.snapshot.bytes }) }}</p>
      <p v-if="preview.references.items.length || preview.references.active_runs.length" class="body-6 error">{{ msg('有 {count} 个任务引用了这个路径，{active} 个任务正在运行。引用路径不会自动更新。', { count: preview.references.items.length, active: preview.references.active_runs.length }) }}</p>
      <ul v-if="preview.references.items.length" class="impact-list"><li v-for="item in preview.references.items" :key="item.task_id"><RouterLink :to="{ name: 'task-edit', params: { id: item.task_id } }">{{ item.task_name }}</RouterLink><span>{{ item.fields.map(referenceField).join(locale === 'en-US' ? ', ' : '、') }}{{ item.manual ? msg('，请手动确认') : '' }}</span></li></ul>
      <p v-if="preview.references.opaque_tasks" class="body-6 error">{{ msg('有 {count} 个任务命令无法自动识别，请手动确认。', { count: preview.references.opaque_tasks }) }}</p>
      <p class="body-6">{{ msg('请在 {time} 前确认', { time: formatDateTime(confirmation.expires_at) }) }}</p>
      <button type="button" class="primary-button button-sm" :disabled="!previewReady" @click="confirming = true"><FolderInput v-if="action === 'rename'" :size="18" aria-hidden="true" /><Trash2 v-else :size="18" aria-hidden="true" />{{ action === 'rename' ? msg('确认变更') : msg('确认删除') }}</button>
    </section>
    <section v-if="unresolved.length" class="change-references" :aria-label="msg('待确认的变更')"><p v-if="unresolved.length" class="error body-6">{{ msg('上次变更结果尚未确认，请不要重复操作。') }}</p><ol><li v-for="ref in unresolved.slice().reverse()" :key="ref.request_id"><span class="mono body-6">{{ ref.request_id }}</span><span>{{ msg(stateLabels[ref.status ?? 'unknown'] ?? '结果待确认') }}</span><button type="button" class="icon-button" :title="msg('查看变更操作')" :aria-label="msg('查看变更操作 {id}', { id: ref.request_id })" :disabled="busy || reading" @click="inspect(ref)"><Search :size="18" aria-hidden="true" /></button></li></ol></section>
    <section v-if="renamePreview && operation && isChangeOperation(operation) && operation.state === 'succeeded' && safeConfigReferences.length" class="change-references" :aria-label="msg('任务配置路径变更')">
      <h3 class="title-3">{{ msg('任务配置路径') }}</h3>
      <p class="body-6">{{ msg('选择需要跟随重命名一起更新的任务配置路径。命令内容不会自动修改。') }}</p>
      <ul class="impact-list"><li v-for="item in safeConfigReferences" :key="item.task_id">
        <label class="reference-choice"><input v-model="selectedConfig[item.task_id]" type="checkbox" :disabled="busy || reading" /><RouterLink :to="{ name: 'task-edit', params: { id: item.task_id } }">{{ item.task_name }}</RouterLink></label>
        <input v-model="configPaths[item.task_id]" class="config-path" readonly autocomplete="off" spellcheck="false" :disabled="busy || reading || !selectedConfig[item.task_id]" :aria-label="msg('更新后的配置路径')" />
      </li></ul>
      <button type="button" class="button-sm" :disabled="!referenceInput || busy || reading" @click="previewReferences"><Eye :size="18" aria-hidden="true" />{{ msg('预览配置变更') }}</button>
      <p v-if="referenceConfirmation" class="body-6">{{ msg('请在 {time} 前确认，将更新 {count} 个任务。', { time: formatDateTime(referenceConfirmation.expires_at), count: referenceConfirmation.effects.updated }) }}</p>
      <button v-if="referenceConfirmation" type="button" class="primary-button button-sm" :disabled="!referenceReady || busy || reading" @click="submitReferences"><FolderInput :size="18" aria-hidden="true" />{{ msg('确认配置变更') }}</button>
      <p v-if="referenceOperation" class="body-6" role="status">{{ msg('配置路径变更：') }}{{ msg(stateLabels[referenceOperation.state] ?? '结果待确认') }}</p>
    </section>
    <ConfirmDialog v-if="confirming && confirmation && preview" :title="msg('确认变更')" :target-label="msg('路径')" :target="preview.snapshot.path" :version="preview.snapshot.version" :confirm-label="msg('执行变更')" :disabled="!previewReady" @cancel="confirming = false" @confirm="submit" />
  </section>
</template>

<style scoped>
.change-editor { min-width: 0; border-top: 1px solid #dfe2e7; padding-top: 24px; margin-top: 24px; }
.change-form { display: grid; grid-template-columns: 160px minmax(0, 1fr) minmax(0, 1fr); gap: 12px; align-items: end; }
.check { grid-column: 1 / -1; display: flex; gap: 8px; align-items: center; }
.change-form button { justify-self: start; }
.change-preview, .change-references, .change-receipt { border-top: 1px solid #dfe2e7; padding-top: 16px; margin-top: 20px; }
dd, .mono { overflow-wrap: anywhere; }
.impact-list, .change-references ol { list-style: none; margin: 12px 0; padding: 0; }
.impact-list li, .change-references li { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 12px; border-top: 1px solid #dfe2e7; padding: 8px 0; }
.reference-choice { display: flex; gap: 8px; align-items: center; min-width: 0; }
.config-path { min-width: 0; width: 100%; }
.change-references li { grid-template-columns: minmax(0, 1fr) auto 44px; align-items: center; }
@media (max-width: 760px) { .change-form { grid-template-columns: 1fr; } .check { grid-column: auto; } .impact-list li { grid-template-columns: 1fr; gap: 4px; } }
</style>
