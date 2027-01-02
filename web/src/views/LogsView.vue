<script setup lang="ts">
import { locale, msg } from '../i18n'
import { runStatusLabels } from '../runs'
import { operationKindLabel } from '../operation-labels'
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Eye, RefreshCw, Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { deleteLog, getLogPolicy, listLogs, setLogPolicy, tailLog, type LogEntry, type LogPage, type LogPolicy, type LogTail } from '../logs'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'
import SearchDialog from '../components/SearchDialog.vue'
import ModalCard from '../components/ModalCard.vue'

const props = defineProps<{ embedded?: boolean }>()
const session = useSessionStore()
const activeTab = ref<'logs' | 'policy'>('logs')
const page = ref<LogPage | null>(null)
const policy = ref<LogPolicy>({ retention_days: 0, revision: 0, updated_at: null })
const retentionDays = ref(0)
const queryInput = ref('')
const query = ref('')
const pageNumber = ref(1)
const tail = ref<LogTail | null>(null)
const tailError = ref('')
const tailLoading = ref(false)
const confirmation = ref<LogEntry | null>(null)
const pendingReference = ref<StoredReference | null>(null)
const loading = ref(false)
const uiSpin = useOperationSpin(loading)
const writing = ref(false)
const error = ref('')
const actionError = ref('')
const storageError = ref('')
let controller: AbortController | null = null
let tailController: AbortController | null = null
let generation = 0

const totalPages = computed(() => page.value ? Math.max(1, Math.ceil(page.value.total / page.value.page_size)) : 1)
const pendingOperation = computed(() => pendingReference.value?.request_id ?? '')
const actionBlocked = computed(() => writing.value || pendingReference.value !== null)
const formatDate = (value: string) => new Intl.DateTimeFormat(locale.value, { dateStyle: 'medium', timeStyle: 'medium', hour12: false }).format(new Date(value))
const formatSize = (value: number) => value < 1024 ? `${value} B` : value < 1024 * 1024 ? `${(value / 1024).toFixed(1)} KB` : `${(value / 1024 / 1024).toFixed(1)} MB`
const sourceLabels: Record<string, string> = { task: '任务运行', legacy: '旧数据迁移', 'dependency-install': 'Python 包安装', 'runtime-install': '运行环境安装', 'online-script-install': '在线脚本安装' }

const statusLabels: Record<string, string> = { ...runStatusLabels, succeeded: '已成功', cancelled: '已取消', partial: '部分完成' }
function logStatus(status: string) {
  if (!status) return msg('未记录')
  return Object.hasOwn(statusLabels, status) ? msg(statusLabels[status]) : status
}
function logSource(source: string) {
  return Object.hasOwn(sourceLabels, source) ? msg(sourceLabels[source]) : source
}

function scope() {
  return session.instanceId && session.session ? { instanceId: session.instanceId, subject: session.session.subject, session: session.session } : null
}

function safeMessage(cause: unknown): string {
  if (cause instanceof ApiError) {
    if (cause.kind === 'conflict') return cause.code === 'stale_version' ? '日志已更新，请刷新后重试。' : cause.code === 'log_busy' ? '该日志对应的任务仍在运行或结果尚未确认。' : '日志状态已更新，请重新加载后再试。'
    if (cause.kind === 'not_found') return '日志或操作记录已不存在，请刷新列表。'
    return cause.message
  }
  if (cause instanceof ReferenceError) return cause.message
  return '操作没有完成，请查看操作记录并刷新日志列表。'
}

function refreshPendingReference() {
  const current = scope()
  if (!current) { pendingReference.value = null; return }
  try {
    pendingReference.value = listReferences(current.instanceId, current.subject).find(item =>
      ['logs.delete', 'logs.policy.update'].includes(item.target ?? '') && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(item.status ?? 'unknown')) ?? null
    storageError.value = ''
  } catch (cause) {
    pendingReference.value = null
    storageError.value = safeMessage(cause)
  }
}

function isCurrent(value: NonNullable<ReturnType<typeof scope>>, epoch: number, signal: AbortSignal) {
  const active = scope()
  return epoch === generation && !signal.aborted && Boolean(active && session.authenticated && active.instanceId === value.instanceId && active.subject === value.subject && active.session === value.session)
}

function stopReads() {
  generation++
  controller?.abort()
  controller = null
  tailController?.abort()
  tailController = null
  loading.value = false
  tailLoading.value = false
}

async function refresh() {
  stopReads()
  page.value = null
  error.value = ''
  tail.value = null
  tailError.value = ''
  const current = scope()
  if (!current || !session.authenticated) return
  const epoch = generation
  const activeController = new AbortController()
  controller = activeController
  loading.value = true
  try {
    const [items, savedPolicy] = await Promise.all([
      listLogs(query.value, pageNumber.value, activeController.signal),
      getLogPolicy(activeController.signal),
    ])
    if (!isCurrent(current, epoch, activeController.signal)) return
    const lastPage = Math.max(1, Math.ceil(items.total / items.page_size))
    if (pageNumber.value > lastPage) { pageNumber.value = lastPage; return await refresh() }
    page.value = items
    policy.value = savedPolicy
    retentionDays.value = savedPolicy.retention_days
  } catch (cause) {
    if (isCurrent(current, epoch, activeController.signal) && !(cause instanceof ApiError && cause.kind === 'cancelled')) error.value = safeMessage(cause)
  } finally {
    if (isCurrent(current, epoch, activeController.signal)) loading.value = false
  }
}

function applySearch() {
  query.value = queryInput.value.trim()
  pageNumber.value = 1
  void refresh()
}

function savePendingReference(reference: StoredReference) {
  const current = scope()
  if (!current) throw new ApiError('unauthenticated')
  saveReference(current.instanceId, current.subject, reference)
  pendingReference.value = reference
  storageError.value = ''
}

function updateReferenceStatus(reference: StoredReference, status: StoredReference['status'], operationId?: string) {
  const current = scope()
  if (!current) return
  const update: Partial<StoredReference> = { status }
  if (operationId) update.operation_id = operationId
  try {
    updateReference(current.instanceId, current.subject, reference.request_id, update)
    refreshPendingReference()
  } catch (cause) { storageError.value = safeMessage(cause) }
}

function isKnownRejection(cause: unknown) {
  return cause instanceof ApiError && cause.status !== undefined && cause.status >= 400 && cause.status < 500 && cause.status !== 401
}

async function savePolicy() {
  if (writing.value || loading.value) return
  actionError.value = ''
  storageError.value = ''
  const reference: StoredReference = { ...newRequestRef(), target: 'logs.policy.update', status: 'unknown' }
  try { savePendingReference(reference) }
  catch (cause) { storageError.value = safeMessage(cause); return }
  writing.value = true
  try {
    const result = await setLogPolicy({ ...policy.value, retention_days: retentionDays.value }, reference)
    updateReferenceStatus(reference, result.operation.state, result.operation.id)
    policy.value = result.policy
    retentionDays.value = result.policy.retention_days
    actionError.value = result.operation.state === 'succeeded' ? '' : '日志清理设置尚未确认，请查看操作记录。'
  } catch (cause) {
    if (isKnownRejection(cause)) { updateReferenceStatus(reference, 'rejected'); pendingReference.value = null }
    actionError.value = safeMessage(cause)
  } finally { writing.value = false }
}

function closeTail() {
  tailController?.abort()
  tail.value = null
  tailError.value = ''
  tailLoading.value = false
}
async function showTail(item: LogEntry) {
  tailController?.abort()
  tailController = new AbortController()
  tail.value = null
  tailError.value = ''
  tailLoading.value = true
  try { tail.value = await tailLog(item.id, tailController.signal) }
  catch (cause) { if (!(cause instanceof ApiError && cause.kind === 'cancelled')) tailError.value = safeMessage(cause) }
  finally { tailLoading.value = false }
}

async function confirmDelete() {
  const item = confirmation.value
  if (!item || writing.value) return
  actionError.value = ''
  storageError.value = ''
  const reference: StoredReference = { ...newRequestRef(), target: 'logs.delete', status: 'unknown' }
  try { savePendingReference(reference) }
  catch (cause) { storageError.value = safeMessage(cause); return }
  writing.value = true
  try {
    const result = await deleteLog(item.id, item.version, reference)
    updateReferenceStatus(reference, result.state, result.id)
    confirmation.value = null
    tail.value = null
    if (result.state === 'succeeded') await refresh()
    else actionError.value = '删除结果尚未确认，请查看操作记录。'
  } catch (cause) {
    if (isKnownRejection(cause)) { updateReferenceStatus(reference, 'rejected'); pendingReference.value = null }
    actionError.value = safeMessage(cause)
  } finally { writing.value = false }
}

function onReferenceChange() {
  refreshPendingReference()
  if (!pendingReference.value) { actionError.value = ''; void refresh() }
}

watch([() => session.instanceId, () => session.session], () => {
  stopReads()
  page.value = null
  error.value = ''
  actionError.value = ''
  confirmation.value = null
  refreshPendingReference()
  if (session.authenticated) void refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { stopReads(); page.value = null; tail.value = null })
</script>

<template>
  <section class="logs-page" aria-labelledby="logs-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <h1 v-if="!embedded" id="logs-title" class="heading-6">{{ msg('日志管理') }}</h1>
      <h2 v-else id="logs-title" class="title-2">{{ msg('日志管理') }}</h2>
      <div class="heading-toolbar heading-actions">
        <SearchDialog v-if="activeTab === 'logs'" :label="msg('搜索日志')" :model-value="queryInput" :placeholder="msg('日志编号、来源或任务名称')" :show-reset="Boolean(query)" :reset-label="msg('清除')" :icon-aria-label="msg('打开日志搜索')" @update:model-value="queryInput = $event" @submit="applySearch" @reset="queryInput = ''; applySearch()" />
        <button class="icon-button" type="button" :aria-label="msg('刷新日志')" :title="msg('刷新日志')" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="20" aria-hidden="true" /></button>
      </div>
    </div>

    <nav class="page-tabs" role="tablist" :aria-label="msg('日志管理功能')">
      <button type="button" role="tab" :aria-selected="activeTab === 'logs'" @click="activeTab = 'logs'">{{ msg('日志列表') }}</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'policy'" @click="activeTab = 'policy'">{{ msg('自动清理') }}</button>
    </nav>

    <div v-show="activeTab === 'policy'" class="tab-panel">
    <section class="log-policy" aria-labelledby="policy-title">
      <div>
        <h2 id="policy-title" class="title-3">{{ msg('自动清理') }}</h2>
        <p class="caption-2">{{ msg('按当前账户设置的保留时长清理。只清理已结束的运行和安装日志；结果未确认、正在运行的任务以及旧版迁移日志会保留。') }}</p>
      </div>
      <div class="policy-control">
        <label class="body-6" for="retention-days">{{ msg('保留天数') }}</label>
        <input id="retention-days" v-model.number="retentionDays" type="number" min="0" max="3650" step="1" :disabled="writing || loading" aria-describedby="retention-hint">
        <span id="retention-hint" class="caption-2">{{ msg('0 表示关闭') }}</span>
        <button class="button-sm" type="button" :disabled="actionBlocked || loading || retentionDays === policy.retention_days || !Number.isInteger(retentionDays) || retentionDays < 0 || retentionDays > 3650" @click="savePolicy">{{ writing ? msg('保存中') : msg('保存策略') }}</button>
      </div>
      <p v-if="policy.updated_at" class="caption-2 policy-updated">{{ msg('更新于 {time}', { time: formatDate(policy.updated_at) }) }}</p>
    </section>
    </div>
    <div v-show="activeTab === 'logs'" class="tab-panel">


    <ToastStack><p v-if="actionError" class="error body-6" role="alert">{{ msg(actionError) }}</p><p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p></ToastStack>


      <OperationPanel v-if="pendingOperation" :request-id="pendingOperation" :record-reference="false" @reference-change="onReferenceChange" />

    <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
    <p v-if="loading" class="loading-state body-6" role="status">{{ msg('正在加载日志') }}</p>
    <template v-else-if="page">
      <div class="list-meta-bar" role="status"><span>{{ msg('共 {count} 项', { count: page.total }) }}</span><span>{{ msg('第 {page} / {total} 页', { page: page.page, total: totalPages }) }}</span></div>
      <div v-if="page.items.length === 0" class="empty-state" role="status">{{ query ? msg('没有匹配的日志') : msg('暂无可管理的日志') }}</div>
      <div v-else class="log-list" :aria-label="msg('日志列表')">
        <article v-for="item in page.items" :key="item.id" class="log-row">
          <div class="log-info">
            <div class="log-heading"><h2 class="title-3">{{ item.resource_type === 'job' && item.name ? msg(operationKindLabel(item.name)) : item.name || logSource(item.source) }}</h2><span class="log-source body-6">{{ logSource(item.source) }}</span></div>
            <dl class="log-meta">
              <div><dt>{{ msg('编号') }}</dt><dd class="mono">{{ item.id }}</dd></div>
              <div><dt>{{ msg('状态') }}</dt><dd>{{ logStatus(item.status) }}</dd></div>
              <div><dt>{{ msg('大小') }}</dt><dd>{{ formatSize(item.size) }}<span v-if="!item.available"> {{ msg('· 文件不可用') }}</span></dd></div>
              <div><dt>{{ msg('创建时间') }}</dt><dd><time :datetime="item.created_at">{{ formatDate(item.created_at) }}</time></dd></div>
            </dl>
          </div>
          <div class="log-actions">
            <button class="icon-button" type="button" :aria-label="msg('查看 {id} 最新日志', { id: item.id })" :title="msg('查看最新日志')" :disabled="!item.available || loading || writing" @click="showTail(item)"><Eye :size="18" aria-hidden="true" /></button>
            <button class="icon-button danger-button" type="button" :aria-label="msg('删除 {id} 日志', { id: item.id })" :title="msg('删除日志')" :disabled="!item.deletable || loading || actionBlocked" @click="confirmation = item"><Trash2 :size="18" aria-hidden="true" /></button>
          </div>
        </article>
      </div>
      <nav v-if="totalPages > 1" class="pagination" :aria-label="msg('日志分页')">
        <button class="button-sm" type="button" :disabled="pageNumber <= 1 || loading" @click="pageNumber--; refresh()">{{ msg('上一页') }}</button>
        <span class="body-6">{{ pageNumber }} / {{ totalPages }}</span>
        <button class="button-sm" type="button" :disabled="pageNumber >= totalPages || loading" @click="pageNumber++; refresh()">{{ msg('下一页') }}</button>
      </nav>
    </template>

    <ModalCard v-if="tailLoading || tailError || tail" :title="msg('查看日志')" :kicker="msg('日志管理')" :label="msg('日志内容')" :wide="true" :close-label="msg('关闭日志查看')" @close="closeTail">
      <div class="log-tail-modal">
        <div class="tail-meta-bar">
          <span class="mono caption-2">{{ tail?.id }}</span>
          <span v-if="tail?.truncated" class="caption-2">{{ msg('日志较长，仅显示最后一部分') }}</span>
          <a v-if="tail" class="button-sm log-download-btn" :href="`/api/v1/logs/${tail.id}/download`">{{ msg('下载完整日志') }}</a>
        </div>
        <p v-if="tailLoading" class="body-6" role="status">{{ msg('正在加载日志内容…') }}</p>
        <p v-else-if="tailError" class="error body-6" role="alert">{{ msg(tailError) }}</p>
        <pre v-else-if="tail" class="log-content"><code>{{ tail.text || msg('日志暂无内容') }}</code></pre>
      </div>
    </ModalCard>

    <ConfirmDialog v-if="confirmation" :title="msg('删除日志')" :target-label="msg('日志编号')" :target="confirmation.id" :version="confirmation.version" :confirm-label="msg('删除日志')" :disabled="writing" @cancel="confirmation = null" @confirm="confirmDelete"><p class="body-6">{{ msg('删除后会从对应的运行或任务中移除日志；运行状态和操作记录会保留。此操作不可恢复。') }}</p></ConfirmDialog>
      </div>
</section>
</template>

<style scoped>
.logs-page { min-width: 0; }
.tab-panel { display: grid; gap: 12px; min-width: 0; }
.log-policy { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 12px 24px; align-items: center; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.log-policy h2, .log-policy p { margin: 0; }
.log-policy p.caption-2 { margin-top: 4px; color: #60646c; }
.policy-control { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.policy-control input { width: 104px; min-height: 40px; padding: 8px; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; color: #202124; }
.policy-updated { grid-column: 1 / -1; }
.log-search { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 16px 0; }
.log-search input { flex: 1 1 240px; min-width: 0; min-height: 40px; padding: 8px 10px; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; color: #202124; }
.log-list { border-top: 1px solid #dfe2e7; }
.log-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 12px 20px; align-items: center; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.log-heading { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.log-heading h2 { overflow-wrap: anywhere; margin: 0; }
.log-source { color: #60646c; }
.log-meta { display: flex; flex-wrap: wrap; gap: 4px 20px; margin: 8px 0 0; }
.log-meta > div { display: flex; flex-wrap: wrap; gap: 6px; min-width: 0; }
.log-meta dt { color: #60646c; }
.log-meta dd { min-width: 0; margin: 0; overflow-wrap: anywhere; }
.log-actions { display: flex; align-items: center; gap: 4px; }
.danger-button { color: #a52222; }
.log-tail-modal { display: grid; gap: 10px; }
.tail-meta-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.tail-meta-bar .log-download-btn { margin-left: auto; min-height: 32px; height: 32px; font-size: 12px; text-decoration: none; }
.log-content { max-height: 62vh; font-size: 12px; line-height: 19px; background: #111827; color: #e5e7eb; border-color: #1f2937; border-radius: 10px; }
.tail-heading { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; }
.tail-heading h2 { margin: 0; }
.log-content { max-height: 60vh; overflow: auto; margin: 12px 0 0; padding: 12px; border: 1px solid #dfe2e7; border-radius: 4px; background: #f6f7f8; color: #202124; white-space: pre-wrap; overflow-wrap: anywhere; }
@media (max-width: 640px) {
  .log-policy { grid-template-columns: minmax(0, 1fr); }
  .log-row { grid-template-columns: minmax(0, 1fr) auto; gap: 8px; }
  .log-actions { grid-column: 2; grid-row: 1; align-self: start; }
}
</style>
