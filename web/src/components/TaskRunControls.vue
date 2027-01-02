<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { CircleStop, Play } from '@lucide/vue'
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
  runtimeBlocked?: boolean
  runtimeDescription?: string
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
const toast = ref<{ kind: 'info' | 'success' | 'error'; message: string } | null>(null)
let mounted = true
let toastTimer: ReturnType<typeof setTimeout> | undefined

const labels: Record<Run['status'], string> = {
  queued: '排队中', retry_wait: '等待重试', delaying: '延迟等待', starting: '正在启动', running: '运行中',
  success: '已成功', failed: '已失败', timeout: '已超时', stopped: '已停止', start_failed: '启动失败', unknown: '状态未知',
}
const statusLabel = computed(() => {
  if (props.readError) return '状态加载失败'
  if (!props.run) return ''
  if (props.run.status === 'unknown') return labels.unknown
  if (!props.run.slot_released && (props.run.stop_requested || stopSubmitted.value)) return '停止中'
  return labels[props.run.status]
})
const active = computed(() => Boolean(props.run && !props.run.slot_released))
const canRun = computed(() => !active.value && !props.blocked && !props.runtimeBlocked && !props.readError && !submitting.value && !needsRefresh.value && !receiptStorageError.value && session.authenticated)
const canStop = computed(() => active.value && !props.run?.stop_requested && !stopSubmitted.value && !props.blocked && !props.readError && !submitting.value && !needsRefresh.value && !receiptStorageError.value && session.authenticated)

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
    auth_channel_protected: '仅用于登录验证的渠道不能作为任务通知，请重新选择。',
  }
  const text = cause instanceof ApiError ? notificationErrors[cause.code ?? ''] ?? cause.message : '无法确认运行结果，请查看操作记录。'
  actionError.value = `${text}${suffix}`
}

function showToast(kind: 'info' | 'success' | 'error', message: string) {
  if (!mounted) return
  if (toastTimer) clearTimeout(toastTimer)
  toast.value = { kind, message }
  toastTimer = setTimeout(() => { if (mounted) toast.value = null }, 5000)
}

function persistReceipt(scope: NonNullable<ReturnType<typeof currentScope>>, reference: StoredReference): boolean {
  try {
    updateReference(scope.instanceId, scope.subject, reference.request_id, reference)
    return true
  } catch {
    if (isCurrent(scope)) {
      receiptStorageError.value = true
      actionError.value = '已找到操作，但无法更新本机记录；请在面板设置的“操作记录”中确认状态。'
    }
    return false
  }
}

function definitiveRejection(cause: unknown): boolean {
  return cause instanceof ApiError && cause.status !== undefined && [400, 403, 409, 422, 429].includes(cause.status)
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
    const runtimeFailure = cause instanceof ApiError && ['runtime_unsupported', 'unsupported_platform', 'missing_runner', 'script_type_disabled', 'unsupported_script_type'].includes(cause.code ?? '')
    needsRefresh.value = !runtimeFailure
    if (!runtimeFailure) actionError.value = msg('{error} 请刷新当前任务后再试一次。', { error: msg(actionError.value) })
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
    if (stored.status === 'unknown') actionError.value = '已找到操作记录，但暂时无法确认运行状态；请查看操作记录并等待刷新。'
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
    actionError.value = '无法保存操作记录，本次没有开始运行。'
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
    showToast('info', '开始运行')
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
    actionError.value = '无法保存操作记录，本次没有发出停止指令。'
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
    showToast('info', '已请求停止，正在等待任务退出')
  } catch (cause) {
    failure(cause, reference, scope)
  } finally {
    if (mounted) submitting.value = false
  }
}

// Only toast transitions from an active run state during this component lifetime,
// never replay success toasts when returning to the page and re-attaching a finished run.
watch(() => props.run?.status ?? null, (status, previous) => {
  const wasActive = previous === 'queued' || previous === 'running' || previous === 'retry_wait' || previous === 'delaying' || previous === 'starting'
  if (!wasActive) return
  if (status === 'success') showToast('success', '任务运行成功')
  else if (status === 'failed' || status === 'timeout' || status === 'start_failed') showToast('error', status === 'failed' ? '任务已失败' : status === 'timeout' ? '任务已超时' : '任务启动失败')
  else if (status === 'stopped') showToast('info', '任务已停止')
}, { flush: 'sync' })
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
onBeforeUnmount(() => { mounted = false; if (toastTimer) clearTimeout(toastTimer) })
</script>

<template>
  <div class="run-controls" :aria-busy="submitting">
    <div class="run-actions">
      <button class="icon-button run-button" type="button" :title="msg('运行任务')" :aria-label="msg('运行任务')" :disabled="!canRun" :aria-describedby="runtimeDescription" @click="runTask"><Play :size="18" aria-hidden="true" /></button>
      <button class="icon-button run-button stop-button" type="button" :title="msg('停止运行')" :aria-label="msg('停止运行')" :disabled="!canStop" @click="stop"><CircleStop :size="18" aria-hidden="true" /></button>
    </div>
    <Teleport to="body">
      <div v-if="toast" class="run-toast" :data-kind="toast.kind" :role="toast.kind === 'error' ? 'alert' : 'status'">{{ msg(toast.message) }}</div>
    </Teleport>
    <div class="run-accessible" aria-hidden="true">
      <span v-if="run">{{ msg(statusLabel) }}</span>
      <span v-if="run && readError">{{ msg('暂时无法加载运行状态') }}</span>
      <span v-else-if="run && run.return_code !== null">{{ msg('程序退出码 {code}', { code: run.return_code }) }}</span>
      <span v-else-if="run">{{ msg('程序退出码未知') }}</span>
      <span v-if="run">{{ run.id }}</span>
      <a v-if="run && hasRunLog(run)" :href="`/api/v1/logs/${run.log_id}/download`">{{ msg('日志') }}</a>
      <span v-if="actionError">{{ msg(actionError) }}</span>
      <span v-if="receiptStorageError">{{ msg('无法保存操作记录，本次没有开始运行') }}</span>
    </div>
    <div v-if="actionError || receiptStorageError" class="run-inline-notice" role="alert">
      <span v-if="actionError">{{ msg(actionError) }}</span>
      <span v-if="receiptStorageError">{{ msg('无法保存操作记录，本次没有开始运行') }}</span>
    </div>
  </div>
</template>

<style scoped>
.run-accessible { position: absolute; left: 0; top: 0; width: 1px; height: 1px; max-width: 100%; margin: 0; padding: 0; overflow: hidden; clip: rect(0, 0, 0, 0); clip-path: inset(50%); white-space: nowrap; border: 0; }
.run-inline-notice { flex-basis: 100%; display: flex; flex-wrap: wrap; gap: 6px; align-items: center; padding: 4px 6px; border-radius: 6px; background: #fff7f8; color: #9d2938; font-size: 12px; line-height: 16px; }
.run-inline-notice a { color: var(--primary); font-weight: 600; white-space: nowrap; }
.run-controls { position: relative; display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 4px; min-width: 0; max-width: 100%; }
.run-actions { display: flex; align-items: center; gap: 4px; }
.run-button { width: 36px; min-width: 36px; height: 36px; min-height: 36px; padding: 6px; }
.run-status-button { color: #60646c; }
.run-status-button[data-tone="active"] { color: #4a4bc4; }
.run-status-button[data-tone="success"] { color: #0b7a5d; }
.run-status-button[data-tone="danger"] { color: #b92f4a; }
.run-state { position: absolute; z-index: 30; top: calc(100% + 6px); right: 0; display: grid; align-content: start; width: min(360px, calc(100vw - 32px)); max-height: min(60vh, 320px); gap: 8px; padding: 12px; overflow-y: auto; overscroll-behavior: contain; border: 1px solid var(--line); border-radius: 10px; background: #fff; box-shadow: 0 14px 34px -12px rgba(24, 32, 45, .32); }
.run-state-heading { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.run-state-heading .icon-button { width: 26px; min-width: 26px; height: 26px; min-height: 26px; padding: 2px; }
.run-state-main { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 8px; min-width: 0; }
.run-badge { padding: 2px 8px; border-radius: 4px; background: #ecedf0; color: #30343a; font-size: 12px; line-height: 20px; font-weight: 600; white-space: nowrap; }
.run-badge[data-status="running"], .run-badge[data-status="starting"] { background: #eaf5ef; color: #056451; }
.run-badge[data-status="failed"], .run-badge[data-status="timeout"], .run-badge[data-status="start_failed"] { background: #fff0f1; color: #9d2938; }
.run-badge[data-status="unknown"] { background: #fff4e5; color: #7a4b00; }
.run-id { max-width: 100%; overflow-wrap: anywhere; color: #60646c; }
.run-code { color: #51545b; white-space: nowrap; }
.run-link { display: inline-flex; align-items: center; gap: 4px; color: #056451; text-decoration: underline; }
.run-error { margin: 0; max-width: 100%; color: #9d2938; overflow-wrap: anywhere; }
.run-toast { position: fixed; z-index: 30; top: 50%; left: 50%; transform: translate(-50%, -50%); max-width: min(420px, calc(100vw - 32px)); padding: 10px 14px; border: 1px solid var(--line); border-radius: 10px; background: #fff; box-shadow: 0 14px 36px -10px rgba(24, 32, 45, .3); font-size: 13px; line-height: 20px; overflow-wrap: anywhere; }
.run-toast[data-kind="success"] { border-color: #bfe6da; background: #f2fbf8; color: #086b53; }
.run-toast[data-kind="error"] { border-color: #f0c4cc; background: #fff5f6; color: #9d2938; }
@media (max-width: 760px) { .run-controls { justify-content: flex-start; } .run-state { right: auto; left: 0; } .run-toast { max-width: calc(100vw - 32px); } }
</style>
