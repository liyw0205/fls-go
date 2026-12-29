<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { CircleStop, RefreshCw, Search, ShieldCheck } from '@lucide/vue'
import { actionMessage, api, ApiError, newRequestRef } from '../api'
import { operationKindLabel, operationStateLabels } from '../operation-labels'
import { formatDateTime } from '../datetime'
import { isJob, isObject, isOperation, type Job, type Operation, type OperationState } from '../models'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { validScriptPath, type ScriptRepoProgress, type ScriptRepoResult } from '../scripts'
import { useSessionStore } from '../session'
import { isTaskBulkResult } from '../task-bulk'
import { tailOnlineInstallLog, type OnlineInstallLog } from '../online-scripts'
import { tailDependencyInstallLog } from '../dependencies'
import ConfirmDialog from './ConfirmDialog.vue'
import ToastStack from './ToastStack.vue'

const props = withDefaults(defineProps<{ requestId?: string; operationId?: string; compact?: boolean; recordReference?: boolean; jobLog?: boolean }>(), { recordReference: true, jobLog: false })
const emit = defineEmits<{ 'reference-change': []; 'inspect-request': [requestId: string]; 'inspect-operation': [operationId: string] }>()
const session = useSessionStore()
const operation = ref<Operation | null>(null)
const job = ref<Job | null>(null)
const installLog = ref<OnlineInstallLog | null>(null)
const installLogError = ref('')
const loading = ref(false)
const writing = ref(false)
const readError = ref('')
const actionError = ref('')
const storageError = ref('')
const actionReference = ref<StoredReference | null>(null)
const confirmation = ref<{ id: string; version: string } | null>(null)
const recoveryConfirmation = ref<{ id: string; version: string; jobID: string; action: 'confirm_applied' | 'confirm_not_applied' } | null>(null)
let controller: AbortController | null = null
let timer: ReturnType<typeof setTimeout> | null = null
let generation = 0
let writeGeneration = 0
let disposed = false

const labels = operationStateLabels
const isOperationResponse = (value: unknown, status: number): value is Operation => status === 200 && isOperation(value)
const isJobResponse = (value: unknown, status: number): value is Job => status === 200 && isJob(value)
const uncertainAction = computed(() => actionReference.value && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(actionReference.value.status ?? 'unknown'))
const actionReady = computed(() => !loading.value && !writing.value && !readError.value && !uncertainAction.value && session.authenticated && Boolean(session.instanceId))
const canReconcile = computed(() => actionReady.value && operation.value?.state === 'unknown' && job.value?.status === 'unknown'
  && (operation.value.kind === 'tasks.bulk' && job.value.kind === 'tasks.bulk'
    || operation.value.kind === 'scripts.repo_pull' && job.value.kind === 'scripts.repo_pull'
    || ['dependencies.install', 'runners.install'].includes(operation.value.kind) && operation.value.kind === job.value.kind))
const canConfirmInstall = computed(() => canReconcile.value && operation.value !== null
  && ['dependencies.install', 'runners.install'].includes(operation.value.kind))
const canCancel = computed(() => actionReady.value && job.value !== null && ['queued', 'running'].includes(job.value.status) && !job.value.cancel_requested)
const installReturnCode = computed(() => job.value && ['dependencies.install', 'runners.install'].includes(job.value.kind)
  && isObject(job.value.result) && Number.isSafeInteger(job.value.result.return_code) ? Number(job.value.result.return_code) : null)
const installResultMessage = computed(() => {
  const value = job.value
  if (!value || !['dependencies.install', 'runners.install'].includes(value.kind) || !value.code) return ''
  return actionMessage(value.code) ?? (value.status === 'failed' ? '安装未完成。请查看安装日志。' : '')
})
const summary = computed(() => {
  const result = operation.value?.result
  if (!isObject(result)) return []
  return Object.entries({ total: '总数', changed: '已变更', succeeded: '成功数', applied: '已导入', failed: '失败数', skipped: '跳过数' })
    .flatMap(([key, label]) => typeof result[key] === 'number' && Number.isSafeInteger(result[key]) && result[key] >= 0 ? [{ label, value: result[key] as number }] : [])
})
const bulkResult = computed(() => job.value?.kind === 'tasks.bulk' && job.value.resource_type === 'task_batch' && isTaskBulkResult(job.value.result)
  ? job.value.result : null)
const repoProgress = computed<ScriptRepoProgress | null>(() => {
  const value = job.value?.kind === 'scripts.repo_pull' && isObject(job.value.progress) ? job.value.progress : null
  if (!value || !['connecting', 'cloning', 'publishing', 'complete'].includes(String(value.phase)) || !validScriptPath(value.path)
    || !Number.isSafeInteger(value.completed) || !Number.isSafeInteger(value.total) || Number(value.completed) < 0 || Number(value.total) < 1
    || Object.keys(value).some(key => !['phase', 'path', 'completed', 'total', 'percent'].includes(key))) return null
  if (Object.hasOwn(value, 'percent') && (!Number.isSafeInteger(value.percent) || Number(value.percent) < 0 || Number(value.percent) > 100)) return null
  return value as unknown as ScriptRepoProgress
})
const repoResult = computed<ScriptRepoResult | null>(() => {
  const value = job.value?.kind === 'scripts.repo_pull' && isObject(job.value.result) ? job.value.result : null
  if (!value || !validScriptPath(value.path) || typeof value.source_host !== 'string' || value.source_host.length > 255
    || !['applied', 'not_applied'].includes(String(value.outcome)) || Object.keys(value).some(key => !['path', 'source_host', 'ref', 'head', 'outcome'].includes(key))
    || Object.hasOwn(value, 'ref') && typeof value.ref !== 'string'
    || Object.hasOwn(value, 'head') && (typeof value.head !== 'string' || !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(value.head))) return null
  return value as unknown as ScriptRepoResult
})
const bulkStateLabels = { succeeded: '成功', failed: '失败', unknown: '结果未知' } as const
const repoPhases: Record<ScriptRepoProgress['phase'], string> = { connecting: '连接中', cloning: '下载中', publishing: '保存中', complete: '已完成' }

function safeMessage(cause: unknown): string {
  return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '操作没有完成，请重新查看操作记录。'
}

function stopReads() {
  generation++
  controller?.abort()
  controller = null
  if (timer !== null) clearTimeout(timer)
  timer = null
  loading.value = false
}

function context() {
  return session.instanceId && session.session ? { instanceId: session.instanceId, subject: session.session.subject, session: session.session } : null
}

function sameContext(value: NonNullable<ReturnType<typeof context>>) {
  return !disposed && session.instanceId === value.instanceId && session.session === value.session
}

function recordOriginal(value: Operation, scope: NonNullable<ReturnType<typeof context>>) {
  if (props.recordReference === false) return
  try {
    const references = listReferences(scope.instanceId, scope.subject)
    const ref = references.find(item => item.request_id === props.requestId) ?? references.find(item => item.operation_id === value.id)
    if (ref) {
      updateReference(scope.instanceId, scope.subject, ref.request_id, { status: value.state, operation_id: value.id })
      emit('reference-change')
    }
  } catch (cause) { storageError.value = safeMessage(cause) }
}

async function refresh() {
  stopReads()
  const scope = context()
  if (!scope || !session.authenticated || !props.requestId && !props.operationId) return
  if (props.requestId && !/^[0-9a-f]{32}$/.test(props.requestId) || props.operationId && !/^op_[0-9a-f]{32}$/.test(props.operationId)) {
    readError.value = new ApiError('invalid_request').message
    return
  }
  const epoch = generation
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  readError.value = ''
  storageError.value = ''
  confirmation.value = null
  recoveryConfirmation.value = null
  job.value = null
  installLog.value = null
  installLogError.value = ''
  const current = () => epoch === generation && sameContext(scope) && !signal.aborted
  try {
    const id = props.operationId ?? operation.value?.id
    const value = await api.request(id ? `operations/${id}` : `operations/by-request/${props.requestId}`, isOperationResponse, { signal })
    if (!current()) return
    if (id && value.id !== id) throw new ApiError('read_error')
    operation.value = value
    recordOriginal(value, scope)
    if (isObject(value.result) && Object.hasOwn(value.result, 'job_id')) {
      const jobId = value.result.job_id
      if (typeof jobId !== 'string' || !/^job_[0-9a-f]{32}$/.test(jobId)) throw new ApiError('read_error')
      const associated = await api.request(`jobs/${jobId}`, isJobResponse, { signal })
      if (!current()) return
      if (associated.id !== jobId) throw new ApiError('read_error')
      if (value.kind === 'jobs.cancel') {
        if (value.resource_type !== 'job' || value.resource_id !== jobId) throw new ApiError('read_error')
      } else if (value.kind === 'operations.reconcile') {
        if (value.resource_type !== 'operation' || value.resource_id !== value.result.operation_id || associated.operation_id !== value.result.operation_id) throw new ApiError('read_error')
      } else if (associated.operation_id !== value.id) throw new ApiError('read_error')
      job.value = associated
      const hasInstallLog = ['dependencies.install', 'runners.install'].includes(associated.kind)
        ? associated.status !== 'queued'
        : associated.kind === 'scripts.online_install' && !['queued', 'cancelled'].includes(associated.status)
      if (props.jobLog && hasInstallLog) {
        try {
          const value = associated.kind === 'scripts.online_install'
            ? await tailOnlineInstallLog(associated.id, 200, signal)
            : await tailDependencyInstallLog(associated.id, 200, signal)
          if (current()) installLog.value = value
        } catch (cause) {
          if (current()) installLogError.value = safeMessage(cause)
        }
      }
    }
    if (current() && ['accepted', 'running'].includes(value.state) && !writing.value) timer = setTimeout(() => { void refresh() }, 3000)
  } catch (cause) {
    if (current()) { readError.value = safeMessage(cause); job.value = null }
  } finally { if (current()) loading.value = false }
}

async function writeAction(action: 'reconcile' | 'cancel', expected: { id: string; version: string }, reconcileAction = 'verify') {
  const scope = context()
  const original = operation.value
  if (!scope || !original || !actionReady.value || action === 'reconcile' && !canReconcile.value || action === 'cancel' && !canCancel.value) return
  const epoch = ++writeGeneration
  const reference = { ...newRequestRef(), target: action === 'reconcile' ? 'operations.reconcile' : 'jobs.cancel', status: 'unknown' as const }
  actionError.value = ''
  storageError.value = ''
  try { saveReference(scope.instanceId, scope.subject, reference) }
  catch (cause) { storageError.value = safeMessage(cause); return }
  actionReference.value = reference
  emit('reference-change')
  stopReads()
  writing.value = true
  try {
    const isActionResponse = (candidate: unknown, status: number): candidate is Operation => status === (action === 'cancel' ? 202 : 200) && isOperation(candidate)
    const value = await api.request(action === 'reconcile' ? `operations/${expected.id}/reconcile` : `jobs/${expected.id}/cancel`, isActionResponse, {
      method: 'POST', reference,
      body: { expected_version: expected.version, ...(action === 'reconcile' ? { action: reconcileAction } : {}) },
    })
    if (value.request_id !== reference.request_id) throw new ApiError('unknown', undefined, reference)
    updateReference(scope.instanceId, scope.subject, reference.request_id, { status: value.state, operation_id: value.id })
    if (epoch !== writeGeneration || !sameContext(scope)) return
    actionReference.value = { ...reference, status: value.state, operation_id: value.id }
    emit('reference-change')
    writing.value = false
    await refresh()
  } catch (cause) {
    if (epoch === writeGeneration && sameContext(scope)) {
      actionError.value = safeMessage(cause)
      // The pre-saved unknown reference remains the recovery source, even for lost responses.
      emit('reference-change')
    }
  } finally { if (epoch === writeGeneration && sameContext(scope)) writing.value = false }
}

function reconcile() {
  if (canReconcile.value && operation.value) void writeAction('reconcile', { id: operation.value.id, version: operation.value.version })
}

function prepareInstallOutcome(action: 'confirm_applied' | 'confirm_not_applied') {
  if (canConfirmInstall.value && operation.value && job.value) recoveryConfirmation.value = {
    id: operation.value.id, version: operation.value.version, jobID: job.value.id, action,
  }
}

function confirmInstallOutcome() {
  const expected = recoveryConfirmation.value
  recoveryConfirmation.value = null
  if (!expected || !canConfirmInstall.value || operation.value?.id !== expected.id || operation.value.version !== expected.version || job.value?.id !== expected.jobID) {
    actionError.value = '记录已更新，请刷新后重新确认。'
    return
  }
  void writeAction('reconcile', expected, expected.action)
}

function confirmCancel() {
  const expected = confirmation.value
  confirmation.value = null
  recoveryConfirmation.value = null
  if (!expected || !canCancel.value || job.value?.id !== expected.id || job.value.version !== expected.version) {
    actionError.value = '后台任务已更新，请刷新后重新确认。'
    return
  }
  void writeAction('cancel', expected)
}

watch([() => props.requestId, () => props.operationId, () => props.jobLog, () => session.instanceId, () => session.session], () => {
  stopReads()
  writeGeneration++
  operation.value = null
  job.value = null
  installLog.value = null
  installLogError.value = ''
  confirmation.value = null
  actionReference.value = null
  readError.value = ''
  actionError.value = ''
  storageError.value = ''
  writing.value = false
  void refresh()
}, { immediate: true })
onBeforeUnmount(() => { disposed = true; writeGeneration++; stopReads(); operation.value = null; job.value = null; confirmation.value = null })
</script>

<template>
  <template v-if="compact">
    <button v-if="readError || storageError || operation?.state === 'unknown'" class="button-sm" type="button" :disabled="loading" @click="refresh"><RefreshCw :size="16" aria-hidden="true" />刷新结果</button>
    <p v-if="bulkResult" class="body-6" role="status">成功 {{ bulkResult.applied }} 项，失败 {{ bulkResult.failed }} 项，未处理 {{ bulkResult.unprocessed }} 项</p>
  </template>
  <section v-else class="operation-panel" aria-label="操作记录" :aria-busy="loading || writing">
    <div class="section-heading"><h2 class="title-2">操作记录</h2><button class="icon-button" type="button" title="刷新记录" aria-label="刷新记录" :disabled="loading || writing" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    <p v-if="loading" role="status" class="body-6">正在加载</p>
    <ToastStack><p v-if="readError || actionError || storageError" class="error body-6" role="alert">{{ readError || actionError || storageError }}</p></ToastStack>
    <template v-if="operation">
      <p class="operation-state body-5" role="status" :data-state="operation.state">{{ labels[operation.state] }}</p>
      <dl><div><dt>记录编号</dt><dd class="mono">{{ operation.id }}</dd></div><div><dt>操作编号</dt><dd class="mono">{{ operation.request_id }}</dd></div><div><dt>类型</dt><dd>{{ operationKindLabel(operation.kind) }}</dd></div><div><dt>技术类型</dt><dd class="mono type-tech">{{ operation.kind }}</dd></div><div><dt>更新时间</dt><dd>{{ formatDateTime(operation.updated_at) }}</dd></div><div v-if="operation.code"><dt>结果说明</dt><dd>{{ operation.code }}</dd></div><div v-for="item in summary" :key="item.label"><dt>{{ item.label }}</dt><dd>{{ item.value }}</dd></div></dl>
      <div v-if="operation.events.length" class="event-list"><h3 class="title-3">处理过程</h3><ol><li v-for="event in operation.events" :key="event.seq"><span>{{ labels[event.state] }}</span><time>{{ formatDateTime(event.created_at) }}</time></li></ol></div>
      <div v-if="job" class="job-details"><h3 class="title-3">关联后台任务</h3><dl><div><dt>后台任务编号</dt><dd class="mono">{{ job.id }}</dd></div><div><dt>关联操作</dt><dd class="mono">{{ job.operation_id }}</dd></div><div><dt>状态</dt><dd>{{ labels[job.status] }}{{ job.cancel_requested ? ' · 已请求取消' : '' }}</dd></div></dl><button v-if="job.operation_id !== operation.id" type="button" @click="emit('inspect-operation', job.operation_id)"><Search :size="18" aria-hidden="true" />查看操作记录</button>
        <p v-if="installResultMessage" class="body-6" role="status">{{ installResultMessage }}</p>
        <details v-if="['dependencies.install', 'runners.install'].includes(job.kind) && (job.code || installReturnCode !== null)" class="body-6">
          <summary>安装详情</summary>
          <dl><div v-if="installReturnCode !== null"><dt>程序退出码</dt><dd>{{ installReturnCode }}</dd></div><div v-if="job.code"><dt>结果代码</dt><dd>{{ job.code }}<span v-if="job.message"> · {{ job.message }}</span></dd></div></dl>
        </details>
        <div v-if="props.jobLog && ['scripts.online_install', 'dependencies.install', 'runners.install'].includes(job.kind)" class="install-log"><h4 class="title-3">安装日志</h4><p v-if="installLogError" class="error body-6" role="status">{{ installLogError }}</p><pre v-else-if="installLog" class="task-command"><code>{{ installLog.text || '日志暂无内容' }}</code></pre></div>
        <div v-if="repoProgress" class="repo-progress"><p class="body-6">{{ repoPhases[repoProgress.phase as ScriptRepoProgress['phase']] }} · {{ repoProgress.path }}</p><progress v-if="repoProgress.percent !== undefined" max="100" :value="repoProgress.percent" :aria-label="`下载进度 ${repoProgress.percent}%`"></progress><span v-if="repoProgress.percent !== undefined" class="body-6">{{ repoProgress.percent }}%</span></div>
        <dl v-if="repoResult" class="repo-result"><div><dt>目标目录</dt><dd>{{ repoResult.path }}</dd></div><div><dt>来源地址</dt><dd>{{ repoResult.source_host }}</dd></div><div v-if="repoResult.ref"><dt>分支或标签</dt><dd>{{ repoResult.ref }}</dd></div><div v-if="repoResult.head"><dt>当前提交</dt><dd class="mono">{{ repoResult.head }}</dd></div><div><dt>结果</dt><dd>{{ repoResult.outcome === 'applied' ? '已发布' : '未发布' }}</dd></div></dl>
        <div v-if="bulkResult" class="bulk-results"><h4 class="title-3">逐项结果</h4><p class="body-6">成功 {{ bulkResult.applied }} 项，失败 {{ bulkResult.failed }} 项，未处理 {{ bulkResult.unprocessed }} 项</p><ol><li v-for="item in bulkResult.items" :key="item.id"><span>{{ item.id }}</span><span :data-state="item.state">{{ bulkStateLabels[item.state] }}{{ item.code ? ` · ${item.code}` : '' }}</span><button type="button" @click="emit('inspect-request', item.request_id)"><Search :size="18" aria-hidden="true" />查看该项记录</button></li></ol></div>
      </div>
      <div class="operation-actions"><button v-if="operation.state === 'unknown' && ['tasks.bulk', 'scripts.repo_pull'].includes(operation.kind) && job" type="button" :disabled="!canReconcile" @click="reconcile"><ShieldCheck :size="18" aria-hidden="true" />{{ operation.kind === 'tasks.bulk' ? '确认批量操作结果' : '确认下载结果' }}</button><template v-if="canConfirmInstall"><p class="recovery-note body-6">请先确认安装或卸载程序已经退出，并检查是否安装完成。结果未确认期间，同一目标不会重复执行。</p><button type="button" :disabled="!actionReady" @click="prepareInstallOutcome('confirm_applied')"><ShieldCheck :size="18" aria-hidden="true" />确认已完成</button><button type="button" :disabled="!actionReady" @click="prepareInstallOutcome('confirm_not_applied')"><ShieldCheck :size="18" aria-hidden="true" />确认未完成</button></template><button v-if="job && ['queued', 'running'].includes(job.status) && !job.cancel_requested" type="button" :disabled="!canCancel" @click="confirmation = { id: job.id, version: job.version }"><CircleStop :size="18" aria-hidden="true" />取消后台任务</button></div>
    </template>
    <div v-if="actionReference" class="action-reference"><span class="body-5">{{ writing ? '正在处理' : labels[actionReference.status as OperationState] ?? '结果未知' }}</span><span class="mono body-6">{{ actionReference.request_id }}</span><button type="button" :disabled="writing" @click="emit('inspect-request', actionReference.request_id)"><Search :size="18" aria-hidden="true" />查看这次操作</button></div>
    <ConfirmDialog v-if="confirmation" title="确认取消后台任务" :target="confirmation.id" :version="confirmation.version" confirm-label="确认取消" @cancel="confirmation = null" @confirm="confirmCancel" />
    <ConfirmDialog v-if="recoveryConfirmation" title="确认安装结果" target-label="安装或卸载" :target="recoveryConfirmation.jobID" :version="recoveryConfirmation.version" :confirm-label="recoveryConfirmation.action === 'confirm_applied' ? '确认已完成' : '确认未完成'" @cancel="recoveryConfirmation = null" @confirm="confirmInstallOutcome"><p>请先在系统中确认安装或卸载程序已经退出，并检查包或运行环境是否安装完成。确认后，这个目标会解除锁定。</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.operation-panel { min-width: 0; margin-top: 24px; border-top: 1px solid #dfe2e7; padding-top: 24px; }
.operation-state { margin: 0 0 12px; color: #51545b; }
.operation-state[data-state="succeeded"] { color: #056451; }
.operation-state[data-state="failed"], .operation-state[data-state="unknown"], .operation-state[data-state="partial"] { color: #a0263b; }
.job-details, .event-list { border-top: 1px solid #dfe2e7; padding-top: 20px; margin-top: 20px; }
.bulk-results { border-top: 1px solid #dfe2e7; padding-top: 16px; margin-top: 16px; }
.recovery-note { flex-basis: 100%; margin: 0; }
.repo-progress, .repo-result { border-top: 1px solid #dfe2e7; padding-top: 16px; margin-top: 16px; }
.install-log { border-top: 1px solid #dfe2e7; padding-top: 16px; margin-top: 16px; }
.install-log h4 { margin: 0 0 12px; }
.repo-progress { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 8px 16px; }
.repo-progress p { grid-column: 1 / -1; margin: 0; overflow-wrap: anywhere; }
.repo-progress progress { width: 100%; height: 8px; }
.repo-result dd { overflow-wrap: anywhere; }
.bulk-results h4, .bulk-results p { margin: 0 0 12px; }
.bulk-results ol { margin: 0; padding: 0; list-style: none; }
.bulk-results li { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; align-items: center; gap: 8px 16px; padding: 10px 0; border-top: 1px solid #dfe2e7; }
.bulk-results li > * { min-width: 0; overflow-wrap: anywhere; }
.bulk-results li [data-state="succeeded"] { color: #056451; }
.bulk-results li [data-state="failed"], .bulk-results li [data-state="unknown"] { color: #a0263b; }
@media (max-width: 560px) { .bulk-results li { grid-template-columns: minmax(0, 1fr); gap: 4px; } }
.event-list ol { padding-left: 20px; margin: 12px 0 0; }
.event-list li { margin-bottom: 12px; font-size: 14px; line-height: 20px; overflow-wrap: anywhere; }
.event-list li span { display: inline-block; margin-right: 12px; }
.event-list time { color: #60646c; }
.operation-actions { display: flex; flex-wrap: wrap; gap: 12px; margin-top: 20px; }
.operation-actions:empty { display: none; }
.action-reference { display: grid; gap: 12px; margin-top: 20px; padding-top: 20px; border-top: 1px solid #dfe2e7; }
.action-reference .mono { overflow-wrap: anywhere; }
.action-reference button { justify-self: start; }
</style>
