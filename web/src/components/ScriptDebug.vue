<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Play, RefreshCw, Search, Square } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { getOperation, getOperationByRequest, getRun, type Run } from '../runs'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { isDebugOperation, readScriptDebugLog, startScriptDebug, stopScriptDebug } from '../debug'
import { useSessionStore } from '../session'
import ToastStack from './ToastStack.vue'
import { runtimeIssue } from '../runtime-capabilities'
import type { Runtime } from '../dependencies'

const props = defineProps<{ path: string; runtime?: Runtime }>()
const session = useSessionStore()
const run = ref<Run | null>(null)
const log = ref('')
const error = ref('')
const storageError = ref('')
const references = ref<StoredReference[]>([])
const activeReference = ref<StoredReference | null>(null)
const busy = ref(false)
const reading = ref(false)
let controller: AbortController | null = null
let generation = 0
let pollTimer: ReturnType<typeof setInterval> | null = null

const unresolved = computed(() => references.value.filter(item =>
  item.target === 'scripts.debug' || item.target === 'scripts.debug.stop'
    || item.target?.startsWith('scripts.debug.stop.') === true
    || item.target?.startsWith('scripts.debug.run_') === true
).filter(item => !['succeeded', 'failed', 'cancelled', 'rejected'].includes(item.status ?? 'unknown')))
const running = computed(() => run.value !== null && !run.value.slot_released && ['starting', 'queued', 'delaying', 'running', 'retry_wait'].includes(run.value.status))
const runtimeBlocked = computed(() => props.runtime?.status === 'unsupported' || props.runtime?.status === 'missing')
const canStart = computed(() => !!scope() && !runtimeBlocked.value && !busy.value && !reading.value && !storageError.value && !unresolved.value.length && !running.value)
const statusLabels: Record<string, string> = { queued: '排队中', delaying: '准备中', starting: '启动中', running: '运行中', success: '已成功', failed: '已失败', timeout: '已超时', stopped: '已停止', start_failed: '启动失败', unknown: '结果未知' }
const referenceLabels: Record<string, string> = { pending: '待确认', accepted: '已受理', running: '运行中', succeeded: '已完成', failed: '失败', cancelled: '已取消', rejected: '已拒绝', unknown: '结果待确认' }

function scope() {
  return session.authenticated && session.instanceId && session.session
    ? { instance: session.instanceId, subject: session.session.subject, session: session.session, generation } : null
}
function current(value: NonNullable<ReturnType<typeof scope>>) {
  return value.generation === generation && value.instance === session.instanceId && value.session === session.session
}
function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '无法确认脚本调试结果，请查看操作记录。' }
function stopReads() {
  generation++
  controller?.abort()
  controller = null
  if (pollTimer) clearInterval(pollTimer)
  pollTimer = null
}
function persist(context: NonNullable<ReturnType<typeof scope>>, reference: StoredReference, patch: Partial<StoredReference>) {
  updateReference(context.instance, context.subject, reference.request_id, patch)
  references.value = listReferences(context.instance, context.subject).filter(item => item.target?.startsWith('scripts.debug') === true)
  activeReference.value = references.value.find(item => item.request_id === reference.request_id) ?? { ...reference, ...patch }
}
function loadReferences() {
  const context = scope()
  if (!context) { references.value = []; return }
  try {
    references.value = listReferences(context.instance, context.subject).filter(item => item.target?.startsWith('scripts.debug') === true)
    storageError.value = ''
    const pending = unresolved.value.at(-1)
    if (pending) void inspect(pending)
  } catch (cause) { storageError.value = message(cause) }
}
function nextStatus(runValue: Run): StoredReference['status'] {
  if (runValue.status === 'success') return 'succeeded'
  if (runValue.status === 'stopped') return 'cancelled'
  if (runValue.status === 'failed' || runValue.status === 'timeout' || runValue.status === 'start_failed') return 'failed'
  return 'unknown'
}
function applyRun(reference: StoredReference, value: Run) {
  run.value = value
  if ((reference.target === 'scripts.debug' || reference.target === `scripts.debug.${value.id}`) && value.slot_released) {
    const status = nextStatus(value)
    if (status !== 'unknown' && reference.status !== status) {
      const context = scope()
      if (context) {
        try { persist(context, reference, { status }) } catch (cause) { storageError.value = message(cause) }
      }
    }
  }
}
async function readLog(id: string, context: NonNullable<ReturnType<typeof scope>>) {
  try {
    const value = await readScriptDebugLog(id, 400, controller?.signal)
    if (current(context)) log.value = value.log
  } catch (cause) {
    if (current(context) && !(cause instanceof ApiError && cause.kind === 'cancelled')) error.value = message(cause)
  }
}
async function refreshRun(reference = activeReference.value) {
  const context = scope()
  const id = run.value?.id ?? (reference?.target?.startsWith('scripts.debug.stop.') ? reference.target.slice('scripts.debug.stop.'.length) : '')
  if (!context || !id) return
  try {
    const value = await getRun(id, controller?.signal)
    if (!current(context)) return
    if (value.source !== 'debug') throw new ApiError('read_error')
    run.value = value
    const startReference = references.value.find(item => item.target === `scripts.debug.${id}`)
      ?? (activeReference.value?.target === 'scripts.debug' ? activeReference.value : undefined)
    if (startReference) applyRun(startReference, value)
    await readLog(id, context)
    startPolling()
  } catch (cause) {
    if (current(context) && !(cause instanceof ApiError && cause.kind === 'cancelled')) error.value = message(cause)
  }
}
function startPolling() {
  if (pollTimer) clearInterval(pollTimer)
  if (run.value && !run.value.slot_released) pollTimer = setInterval(() => { void refreshRun() }, 2000)
  else pollTimer = null
}
async function inspect(reference: StoredReference) {
  const context = scope()
  if (!context || busy.value || reading.value) return
  stopReads()
  const currentScope = scope()
  if (!currentScope) return
  activeReference.value = reference
  error.value = ''
  reading.value = true
  controller = new AbortController()
  try {
    const operation = reference.operation_id ? await getOperation(reference.operation_id, controller.signal) : await getOperationByRequest(reference.request_id, controller.signal)
    if (!current(currentScope)) return
    if (!isDebugOperation(operation, reference.request_id)) throw new ApiError('read_error')
    if (reference.target === 'scripts.debug' ? operation.kind !== 'scripts.debug' : operation.kind !== 'tasks.stop') throw new ApiError('read_error')
    const expectedRun = reference.target?.startsWith('scripts.debug.stop.') ? reference.target.slice('scripts.debug.stop.'.length) : ''
    if (expectedRun && operation.resource_id !== expectedRun) throw new ApiError('read_error')
    persist(currentScope, reference, { operation_id: operation.id, status: operation.state })
    const found = await getRun(operation.resource_id!, controller.signal)
    if (!current(currentScope) || found.source !== 'debug') return
    const startReference = reference.target === 'scripts.debug'
      ? { ...reference, target: `scripts.debug.${found.id}`, operation_id: operation.id, status: operation.state }
      : references.value.find(item => item.target === `scripts.debug.${found.id}`)
    if (reference.target === 'scripts.debug') persist(currentScope, reference, { target: `scripts.debug.${found.id}` })
    if (startReference) applyRun(startReference, found)
    else run.value = found
    await readLog(found.id, currentScope)
    startPolling()
  } catch (cause) {
    if (current(currentScope) && !(cause instanceof ApiError && cause.kind === 'cancelled')) error.value = message(cause)
  } finally { if (current(currentScope)) reading.value = false }
}
async function start() {
  const context = scope()
  if (!context || !canStart.value) return
  const reference: StoredReference = { ...newRequestRef(), target: 'scripts.debug', status: 'unknown' }
  try { saveReference(context.instance, context.subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  references.value = listReferences(context.instance, context.subject).filter(item => item.target?.startsWith('scripts.debug') === true)
  activeReference.value = reference
  busy.value = true
  error.value = ''
  controller = new AbortController()
  try {
    const result = await startScriptDebug(props.path, reference, controller.signal)
    if (!current(context)) return
    persist(context, reference, { target: `scripts.debug.${result.run.id}`, operation_id: result.operation.id, status: result.operation.state })
    run.value = result.run
    log.value = ''
    await refreshRun(reference)
    startPolling()
  } catch (cause) {
    if (!current(context)) return
    error.value = message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'runtime_unsupported', 'unsupported_platform', 'missing_runner', 'script_type_disabled', 'unsupported_script_type'].includes(cause.code ?? '')) {
      try { persist(context, reference, { status: 'rejected' }) } catch (storage) { storageError.value = message(storage) }
    }
  } finally { if (current(context)) busy.value = false }
}
async function stop() {
  const context = scope()
  const currentRun = run.value
  if (!context || !currentRun || currentRun.source !== 'debug' || busy.value || currentRun.slot_released) return
  const reference: StoredReference = { ...newRequestRef(), target: `scripts.debug.stop.${currentRun.id}`, status: 'unknown' }
  try { saveReference(context.instance, context.subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  references.value = listReferences(context.instance, context.subject).filter(item => item.target?.startsWith('scripts.debug') === true)
  busy.value = true
  error.value = ''
  controller = new AbortController()
  try {
    const result = await stopScriptDebug(currentRun.id, reference, controller.signal)
    if (!current(context)) return
    persist(context, reference, { operation_id: result.operation.id, status: result.operation.state })
    run.value = result.run
    await refreshRun(reference)
  } catch (cause) { if (current(context)) error.value = message(cause) }
  finally { if (current(context)) busy.value = false }
}

watch([() => props.path, () => session.instanceId, () => session.session], () => {
  stopReads()
  run.value = null; log.value = ''; error.value = ''; storageError.value = ''
  activeReference.value = null; references.value = []; busy.value = false; reading.value = false
  loadReferences()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(stopReads)
</script>

<template>
  <section class="script-debug" aria-labelledby="script-debug-title" :aria-busy="busy || reading">
    <div class="section-heading"><h2 id="script-debug-title" class="title-2">{{ msg('脚本调试') }}</h2>
      <div class="debug-actions">
        <button type="button" class="button-sm" :disabled="!canStart" :aria-describedby="runtimeIssue(runtime) ? 'debug-compatibility' : undefined" @click="start"><Play :size="16" aria-hidden="true" />{{ msg('启动') }}</button>
        <button v-if="running" type="button" class="button-sm danger-button" :disabled="busy || reading" @click="stop"><Square :size="16" aria-hidden="true" />{{ msg('停止') }}</button>
        <button type="button" class="icon-button" :title="msg('刷新调试状态')" :aria-label="msg('刷新调试状态')" :disabled="busy || reading || !run" @click="refreshRun()"><RefreshCw :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <p class="body-6 mono debug-path">{{ path }}</p>
    <p v-if="runtimeIssue(runtime)" id="debug-compatibility" class="body-6" role="status">{{ runtimeIssue(runtime) }}</p>
    <p v-if="unresolved.length" class="error body-6" role="status">{{ msg('上次调试结果还没确认，查看操作记录前不会重复启动。') }}</p>
    <ToastStack><p v-if="error || storageError" class="error body-6" role="alert">{{ msg(error || storageError) }}</p></ToastStack>
    <section v-if="run" class="debug-run" :aria-label="msg('调试运行状态')">
      <dl><div><dt>{{ msg('状态') }}</dt><dd>{{ msg(statusLabels[run.status] ?? '未知') }}</dd></div><div><dt>{{ msg('程序退出码') }}</dt><dd>{{ run.return_code ?? msg('未记录') }}</dd></div><div><dt>{{ msg('运行编号') }}</dt><dd class="mono">{{ run.id }}</dd></div></dl>
      <pre class="debug-log" :aria-label="msg('调试日志')">{{ log || msg('暂无日志') }}</pre>
    </section>
    <section v-if="references.length" class="debug-references" :aria-label="msg('调试操作记录')">
      <h3 class="title-3">{{ msg('调试记录') }}</h3>
      <ul><li v-for="reference in references.slice().reverse()" :key="reference.request_id"><span class="mono body-6">{{ reference.request_id }}</span><span class="body-6">{{ msg(referenceLabels[reference.status ?? 'unknown'] ?? '结果待确认') }}</span><button type="button" class="icon-button" :title="msg('查看操作记录')" :aria-label="msg('查看调试记录 {id}', { id: reference.request_id })" :disabled="busy || reading" @click="inspect(reference)"><Search :size="16" aria-hidden="true" /></button></li></ul>
    </section>
  </section>
</template>

<style scoped>
.script-debug { border-top: 1px solid #dfe2e7; margin-top: 24px; padding-top: 24px; min-width: 0; }
.debug-actions { display: flex; align-items: center; gap: 8px; }
.debug-path { overflow-wrap: anywhere; }
.debug-run { border-top: 1px solid #dfe2e7; margin-top: 16px; padding-top: 12px; }
.debug-run dl { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin: 0 0 12px; }
.debug-run dl > div { min-width: 0; }
.debug-run dt { color: #60646c; font-size: 12px; }
.debug-run dd { margin: 2px 0 0; overflow-wrap: anywhere; }
.debug-log { max-height: 360px; overflow: auto; margin: 0; padding: 12px; border: 1px solid #dfe2e7; background: #f8f9fa; color: #20242a; font: 13px/1.55 ui-monospace, SFMono-Regular, Menlo, monospace; white-space: pre-wrap; overflow-wrap: anywhere; }
.debug-references { margin-top: 16px; }
.debug-references ul { list-style: none; margin: 0; padding: 0; }
.debug-references li { display: grid; grid-template-columns: minmax(0, 1fr) 96px 36px; gap: 8px; align-items: center; border-top: 1px solid #dfe2e7; padding: 8px 0; }
.debug-references li > span:first-child { overflow-wrap: anywhere; }
.debug-references li > span:nth-child(2) { color: #60646c; }
.danger-button { color: #a0263b; border-color: #e6b8c0; }
@media (max-width: 560px) { .debug-run dl { grid-template-columns: minmax(0, 1fr); } .debug-references li { grid-template-columns: minmax(0, 1fr) 84px 36px; } }
</style>
