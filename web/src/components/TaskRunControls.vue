<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { CircleStop, ExternalLink, Play } from '@lucide/vue'
import { RouterLink } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import type { Operation, Task } from '../models'
import { saveReference, updateReference, type ReferenceStatus, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import { hasRunLog, reconcileReference, startTaskRun, stopRun, taskRunTarget, type Run, type RunResolution } from '../runs'

const props = defineProps<{
  task: Task
  run: Run | null
  operation: Operation | null
  reference: StoredReference | null
  blocked: boolean
  readError: boolean
}>()
const emit = defineEmits<{
  changed: [value: { runs: Run[]; run: Run; operation: Operation; reference: StoredReference }]
  pending: [value: StoredReference]
}>()
const session = useSessionStore()
const submitting = ref(false)
const stopSubmitted = ref(false)
const needsRefresh = ref(false)
const receiptStorageError = ref(false)
const actionError = ref('')
const localReference = ref<StoredReference | null>(null)
let mounted = true

const labels: Record<Run['status'], string> = {
  queued: '排队中', retry_wait: '等待重试', delaying: '延迟等待', starting: '正在启动', running: '运行中',
  success: '已成功', failed: '已失败', timeout: '已超时', stopped: '已停止', start_failed: '启动失败', unknown: '状态未知',
}
const statusLabel = computed(() => {
  if (props.readError) return '状态读取失败'
  if (!props.run) return ''
  if (props.run.status === 'unknown') return labels.unknown
  if (!props.run.slot_released && (props.run.stop_requested || stopSubmitted.value)) return '停止中'
  return labels[props.run.status]
})
const active = computed(() => Boolean(props.run && !props.run.slot_released))
const canRun = computed(() => !active.value && !props.blocked && !props.readError && !submitting.value && !needsRefresh.value && !receiptStorageError.value && session.authenticated)
const canStop = computed(() => active.value && !props.run?.stop_requested && !stopSubmitted.value && !props.blocked && !props.readError && !submitting.value && !needsRefresh.value && !receiptStorageError.value && session.authenticated)
const operationLink = computed(() => props.operation ? { name: 'operations', query: { operation_id: props.operation.id } } : null)
const requestReference = computed(() => localReference.value ?? props.reference)

function currentScope() {
  const instanceId = session.instanceId
  const value = session.session
  return instanceId && value ? { instanceId, subject: value.subject, session: value } : null
}

function isCurrent(scope: NonNullable<ReturnType<typeof currentScope>>): boolean {
  if (!mounted) return false
  const current = currentScope()
  return current?.instanceId === scope.instanceId && current.subject === scope.subject && current.session === scope.session
}

function setError(cause: unknown, suffix = '') {
  const notificationErrors: Record<string, string> = {
    notification_disabled: '通知渠道已停用，请调整任务通知策略后再运行。',
    auth_channel_protected: '认证专用渠道不能用于任务通知，请重新选择。',
  }
  const text = cause instanceof ApiError ? notificationErrors[cause.code ?? ''] ?? cause.message : '执行请求结果不确定。'
  const message = cause instanceof ApiError && cause.status ? `${text}（HTTP ${cause.status}）` : text
  actionError.value = `${message}${suffix}`
}

function persistReceipt(scope: NonNullable<ReturnType<typeof currentScope>>, reference: StoredReference): boolean {
  try {
    updateReference(scope.instanceId, scope.subject, reference.request_id, reference)
    return true
  } catch {
    if (isCurrent(scope)) {
      receiptStorageError.value = true
      actionError.value = '服务已返回原请求回执，但无法更新本地记录；请使用“查询原请求”核对。'
    }
    return false
  }
}

function definitiveRejection(cause: unknown): boolean {
  return cause instanceof ApiError && cause.status !== undefined && [400, 403, 409, 429].includes(cause.status)
    && cause.kind !== 'unknown'
}

function referenceStatus(run: Run, operation: Operation): ReferenceStatus {
  if (run.status === 'unknown' || operation.state === 'unknown') return 'unknown'
  if (!run.slot_released) return 'running'
  if (run.status === 'success') return 'succeeded'
  if (run.status === 'stopped') return 'cancelled'
  if (run.status === 'failed' || run.status === 'timeout' || run.status === 'start_failed') return 'failed'
  return operation.state
}

function failure(cause: unknown, reference: StoredReference, scope: NonNullable<ReturnType<typeof currentScope>>) {
  if (!isCurrent(scope)) return
  localReference.value = reference
  setError(cause)
  if (definitiveRejection(cause)) {
    const rejected: StoredReference = { ...reference, status: 'rejected' }
    localReference.value = rejected
    needsRefresh.value = true
    actionError.value = `${actionError.value} 请刷新当前任务后再显式重试。`
    persistReceipt(scope, rejected)
    emit('pending', rejected)
    return
  }
  emit('pending', reference)
  void reconcile(cause, reference, scope)
}

async function reconcile(cause: unknown, reference: StoredReference, scope: NonNullable<ReturnType<typeof currentScope>>) {
  if (!isCurrent(scope) || !(cause instanceof ApiError && cause.kind === 'unknown')) return
  try {
    const value: RunResolution = await reconcileReference(reference)
    if (!isCurrent(scope)) return
    const stored: StoredReference = { ...reference, operation_id: value.operation.id, status: referenceStatus(value.run, value.operation) }
    localReference.value = stored
    if (stored.status === 'unknown') actionError.value = '原请求已找到，但运行状态未知；请查询原请求并等待刷新。'
    persistReceipt(scope, stored)
    emit('changed', { ...value, reference: stored })
  } catch { /* Keep the uncertain reference and its manual query exit. */ }
}

async function runTask() {
  if (!canRun.value) return
  const scope = currentScope()
  if (!scope) return
  submitting.value = true
  actionError.value = ''
  const reference: StoredReference = { ...newRequestRef(), target: taskRunTarget('tasks.run', props.task.id), status: 'unknown' }
  try {
    saveReference(scope.instanceId, scope.subject, reference)
  } catch {
    actionError.value = '无法保存原请求记录，未发送执行请求。'
    submitting.value = false
    return
  }
  try {
    const value = await startTaskRun(props.task.id, props.task.revision, reference)
    if (!isCurrent(scope)) return
    const stored: StoredReference = { ...reference, operation_id: value.operation.id, status: referenceStatus(value.run, value.operation) }
    localReference.value = stored
    persistReceipt(scope, stored)
    emit('changed', { runs: [value.run], ...value, reference: stored })
  } catch (cause) {
    failure(cause, reference, scope)
  } finally {
    if (mounted) submitting.value = false
  }
}

async function stop() {
  if (!canStop.value || !props.run) return
  const scope = currentScope()
  if (!scope) return
  const stoppingId = props.run.id
  submitting.value = true
  actionError.value = ''
  const reference: StoredReference = { ...newRequestRef(), target: taskRunTarget('tasks.stop', stoppingId), status: 'unknown' }
  try {
    saveReference(scope.instanceId, scope.subject, reference)
  } catch {
    actionError.value = '无法保存原请求记录，未发送停止请求。'
    submitting.value = false
    return
  }
  try {
    const value = await stopRun(stoppingId, reference)
    if (!isCurrent(scope) || props.run?.id !== stoppingId) return
    stopSubmitted.value = true
    const stored: StoredReference = { ...reference, operation_id: value.operation.id, status: referenceStatus(value.run, value.operation) }
    localReference.value = stored
    persistReceipt(scope, stored)
    emit('changed', { runs: [value.run], ...value, reference: stored })
  } catch (cause) {
    failure(cause, reference, scope)
  } finally {
    if (mounted) submitting.value = false
  }
}

watch(() => props.run?.id ?? null, () => {
  stopSubmitted.value = false
  needsRefresh.value = false
})
watch(() => props.task, () => { needsRefresh.value = false; receiptStorageError.value = false }, { flush: 'sync' })
watch(() => [session.instanceId, session.session] as const, () => {
  stopSubmitted.value = false
  needsRefresh.value = false
  receiptStorageError.value = false
  localReference.value = null
  actionError.value = ''
}, { flush: 'sync' })
onBeforeUnmount(() => { mounted = false })
</script>

<template>
  <div class="run-controls" :aria-busy="submitting">
    <div class="run-actions">
      <button class="icon-button run-button" type="button" title="运行任务" aria-label="运行任务" :disabled="!canRun" @click="runTask"><Play :size="20" aria-hidden="true" /></button>
      <button class="icon-button run-button stop-button" type="button" title="停止运行" aria-label="停止运行" :disabled="!canStop" @click="stop"><CircleStop :size="20" aria-hidden="true" /></button>
    </div>
    <div v-if="run" class="run-state" aria-live="polite">
      <span class="run-badge" :data-status="readError ? 'unknown' : run.status">{{ statusLabel }}</span>
      <span v-if="readError" class="run-error body-6">运行状态读取失败</span>
      <span v-else-if="run.return_code !== null" class="run-code body-6 mono">退出码 {{ run.return_code }}</span>
      <span v-else class="run-code body-6">退出码未知</span>
      <span class="run-id body-6 mono">{{ run.id }}</span>
      <a v-if="hasRunLog(run)" class="run-link body-6" :href="`/api/v1/logs/${run.log_id}/download`">日志<ExternalLink :size="14" aria-hidden="true" /></a>
      <RouterLink v-if="operationLink" class="run-link body-6" :to="operationLink">原操作<ExternalLink :size="14" aria-hidden="true" /></RouterLink>
    </div>
    <p v-if="actionError" class="run-error body-6" role="alert">{{ actionError }}</p>
    <RouterLink v-if="requestReference" class="run-link body-6" :to="{ name: 'operations', query: { request_id: requestReference.request_id } }">查询原请求</RouterLink>
  </div>
</template>

<style scoped>
.run-controls { display: grid; justify-items: end; gap: 6px; min-width: 0; max-width: 360px; }
.run-actions { display: flex; gap: 4px; }
.run-button { border: 1px solid #cfd2d8; background: #fff; color: #202124; }
.run-button:hover:not(:disabled) { background: #ecedf0; }
.stop-button { color: #a23434; }
.run-state { display: flex; flex-wrap: wrap; justify-content: flex-end; align-items: center; gap: 4px 8px; min-width: 0; max-width: 100%; }
.run-badge { padding: 2px 8px; border-radius: 4px; background: #ecedf0; color: #30343a; font-size: 12px; line-height: 20px; font-weight: 600; white-space: nowrap; }
.run-badge[data-status="running"], .run-badge[data-status="starting"] { background: #eaf5ef; color: #056451; }
.run-badge[data-status="failed"], .run-badge[data-status="timeout"], .run-badge[data-status="start_failed"] { background: #fff0f1; color: #9d2938; }
.run-badge[data-status="unknown"] { background: #fff4e5; color: #7a4b00; }
.run-id { max-width: 100%; overflow-wrap: anywhere; color: #60646c; }
.run-code { color: #51545b; white-space: nowrap; }
.run-link { display: inline-flex; align-items: center; gap: 4px; color: #056451; text-decoration: underline; }
.run-error { margin: 0; max-width: 100%; color: #9d2938; overflow-wrap: anywhere; }
@media (max-width: 760px) {
  .run-controls { justify-items: start; max-width: 100%; }
  .run-state { justify-content: flex-start; }
}
</style>
