<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Eye, FolderInput, Search, ShieldCheck, Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef, type FileResponse } from '../api'
import { type Operation } from '../models'
import { RouterLink } from 'vue-router'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { executeScriptChange, isChangeAudit, isChangeOperation, prepareScriptChange, previewScriptChange, readChangeRequest, verifyScriptChange,
  validScriptPath, type ChangePreview, type ChangeRequest, type ScriptChangePreview } from '../scripts'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ initialPath?: string; directory?: string }>()
const session = useSessionStore()
const action = ref<'rename' | 'delete'>('rename')
const source = ref(props.initialPath ?? '')
const destination = ref('')
const manualReviewed = ref(false)
const preview = ref<ScriptChangePreview | null>(null)
const confirmation = ref<ChangePreview | null>(null)
const operation = ref<Operation | null>(null)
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
const terminal = new Set(['succeeded', 'failed', 'rejected'])
const context = computed(() => session.authenticated && session.instanceId && session.session ? { instance: session.instanceId, subject: session.session.subject, session: session.session } : null)
const validSource = computed(() => validScriptPath(source.value))
const validDestination = computed(() => action.value === 'delete' ? !destination.value : validScriptPath(destination.value))
const canPreview = computed(() => !busy.value && !reading.value && !!context.value && validSource.value && validDestination.value && (action.value === 'delete' || destination.value !== source.value))
const previewReady = computed(() => !!preview.value && !!confirmation.value && Date.parse(confirmation.value.expires_at) > clock.value && manualReviewed.value === confirmation.value.effects.manual_reviewed)
const unresolved = computed(() => references.value.filter(ref => !terminal.has(ref.status ?? 'unknown')))
const canVerify = computed(() => !!operation.value && isChangeOperation(operation.value) && !busy.value && !reading.value && !unresolved.value.some(ref => ref.target === 'scripts.change.verify'))
const stateLabels: Record<string, string> = { succeeded: '已成功', failed: '已失败', running: '运行中', unknown: '结果未知', rejected: '已拒绝' }

function scope() { return context.value ? { instance: context.value.instance, subject: context.value.subject } : null }
function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '文件变更未确认，请查询原请求。' }
function loadReferences() {
  const current = scope()
  if (!current) return
  try { references.value = listReferences(current.instance, current.subject).filter(ref => targets.has(ref.target ?? '')); storageError.value = '' }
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
async function submit() {
  if (!preview.value || !confirmation.value || !previewReady.value || !context.value) return
  confirming.value = false; const ref: StoredReference = { ...newRequestRef(), target: 'scripts.change', status: 'unknown' }
  try { saveReference(context.value.instance, context.value.subject, ref); loadReferences() }
  catch (cause) { storageError.value = message(cause); return }
  const id = epoch; selected.value = ref; busy.value = true; error.value = ''; controller = new AbortController()
  try { accept(ref, await executeScriptChange(changeRequest(preview.value), confirmation.value, ref, controller.signal)); preview.value = null; confirmation.value = null }
  catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) busy.value = false }
}
async function inspect(ref: StoredReference) {
  if (!context.value || busy.value || reading.value) return
  const id = epoch; reading.value = true; error.value = ''; selected.value = ref; controller = new AbortController()
  try {
    const value = await readChangeRequest(ref, controller.signal)
    if (!current(id)) return
    operation.value = value; persist(ref, { operation_id: value.id, status: isChangeAudit(value) ? value.state : terminal.has(ref.status ?? 'unknown') ? value.state : 'unknown' })
  } catch (cause) { if (current(id)) error.value = message(cause) }
  finally { if (current(id)) reading.value = false }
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
watch([action, source, destination, manualReviewed], () => { preview.value = null; confirmation.value = null })
watch([() => session.instanceId, () => session.session], () => { stop(); operation.value = null; selected.value = null; loadReferences() }, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; stop(); clearInterval(timer) })
</script>

<template>
  <section class="change-editor" aria-label="脚本重命名与删除" :aria-busy="busy || reading">
    <div class="section-heading"><h2 class="title-2">文件或目录变更</h2><span class="body-6">先预览，再确认</span></div>
    <div class="change-form">
      <label class="field"><span>操作</span><select v-model="action" :disabled="busy || reading"><option value="rename">重命名或移动</option><option value="delete">删除</option></select></label>
      <label class="field"><span>原路径</span><input v-model="source" autocomplete="off" spellcheck="false" :disabled="busy || reading" /></label>
      <label v-if="action === 'rename'" class="field"><span>新路径</span><input v-model="destination" autocomplete="off" spellcheck="false" :disabled="busy || reading" /></label>
      <label class="check"><input v-model="manualReviewed" type="checkbox" :disabled="busy || reading" />我已检查无法自动解析的任务命令</label>
      <button type="button" class="button-sm" :disabled="!canPreview" @click="prepare"><Eye :size="18" aria-hidden="true" />预览变更</button>
    </div>
    <p v-if="error || storageError" class="error body-6" role="alert">{{ error || storageError }}</p>
    <section v-if="preview && confirmation" class="change-preview" aria-label="文件变更预览">
      <dl><div><dt>目标</dt><dd class="mono">{{ preview.snapshot.path }}</dd></div><div><dt>摘要版本</dt><dd class="mono">{{ preview.snapshot.version }}</dd></div><div v-if="preview.action === 'rename'"><dt>新路径</dt><dd class="mono">{{ preview.destination }}</dd></div><div><dt>引用版本</dt><dd class="mono">{{ preview.references.version }}</dd></div></dl>
      <p class="body-6">{{ preview.snapshot.files }} 个文件，{{ preview.snapshot.directories }} 个目录，{{ preview.snapshot.bytes }} 字节</p>
      <p v-if="preview.references.items.length || preview.references.active_runs.length" class="body-6 error">发现 {{ preview.references.items.length }} 项任务引用、{{ preview.references.active_runs.length }} 个活动运行。引用路径不会自动改写。</p>
      <ul v-if="preview.references.items.length" class="impact-list"><li v-for="item in preview.references.items" :key="item.task_id"><RouterLink :to="{ name: 'task-edit', params: { id: item.task_id } }">{{ item.task_name }}</RouterLink><span>{{ item.fields.join('、') }}{{ item.manual ? '，需人工检查' : '' }}</span></li></ul>
      <p v-if="preview.references.opaque_tasks" class="body-6 error">有 {{ preview.references.opaque_tasks }} 个任务命令无法可靠解析，必须人工检查。</p>
      <p class="body-6">确认有效期至 {{ confirmation.expires_at }}</p>
      <button type="button" class="primary-button button-sm" :disabled="!previewReady" @click="confirming = true"><FolderInput v-if="action === 'rename'" :size="18" aria-hidden="true" /><Trash2 v-else :size="18" aria-hidden="true" />确认{{ action === 'rename' ? '变更' : '删除' }}</button>
    </section>
    <section v-if="references.length" class="change-references" aria-label="变更原请求"><h3 class="title-3">变更原请求</h3><p v-if="unresolved.length" class="error body-6">原变更结果待核对，请勿重复提交。</p><ol><li v-for="ref in references.slice().reverse()" :key="ref.request_id"><span class="mono body-6">{{ ref.request_id }}</span><span>{{ stateLabels[ref.status ?? 'unknown'] ?? '结果待核对' }}</span><button type="button" class="icon-button" title="查询原变更请求" :aria-label="`查询变更请求 ${ref.request_id}`" :disabled="busy || reading" @click="inspect(ref)"><Search :size="18" aria-hidden="true" /></button></li></ol></section>
    <section v-if="operation" class="change-receipt" aria-label="变更回执"><h3 class="title-3">{{ isChangeAudit(operation) ? '变更核对回执' : '变更回执' }}</h3><p class="body-5" role="status">{{ stateLabels[operation.state] ?? '结果待核对' }}</p><p v-if="operation.code" class="body-6">{{ operation.code }}</p><button v-if="isChangeOperation(operation)" type="button" class="button-sm" :disabled="!canVerify" @click="verify"><ShieldCheck :size="18" aria-hidden="true" />核对原变更证据</button></section>
    <ConfirmDialog v-if="confirming && confirmation && preview" title="确认文件变更" target-label="路径" :target="preview.snapshot.path" :version="preview.snapshot.version" confirm-label="执行变更" :disabled="!previewReady" @cancel="confirming = false" @confirm="submit" />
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
.change-references li { grid-template-columns: minmax(0, 1fr) auto 44px; align-items: center; }
@media (max-width: 760px) { .change-form { grid-template-columns: 1fr; } .check { grid-column: auto; } .impact-list li { grid-template-columns: 1fr; gap: 4px; } }
</style>
