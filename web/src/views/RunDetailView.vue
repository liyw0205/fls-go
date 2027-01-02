<script setup lang="ts">
import { msg } from '../i18n'
import { formatDateTime } from '../datetime'
import { ArrowLeft, Download, ExternalLink, RefreshCw } from '@lucide/vue'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { ApiError } from '../api'
import { getRunOriginalOperation } from '../run-details'
import { getRun, hasRunLog, type Run, runMessage, runSourceLabels, runStatusLabels } from '../runs'
import { operationKindLabel, operationStateLabels } from '../operation-labels'
import { safeReturnPath } from '../router'
import { useSessionStore } from '../session'

const route = useRoute()
const session = useSessionStore()
const runIdPattern = /^run_[a-f0-9]{32}$/

const activeTab = ref<'overview' | 'operation'>('overview')
const run = ref<Run | null>(null)
const operation = ref<Awaited<ReturnType<typeof getRunOriginalOperation>> | null>(null)
const runLoading = ref(false)
const operationLoading = ref(false)
const invalidId = ref(false)
const notFound = ref(false)
const runError = ref('')
const operationError = ref('')

const stopReasonLabels: Record<string, string> = {
  stop_requested: '用户手动停止',
  service_shutdown: '服务关闭',
  task_timeout: '任务超时',
}

interface ReadScope {
  instanceId: string
  subject: string
  session: unknown
}

let disposed = false
let runController: AbortController | null = null
let operationController: AbortController | null = null
let runGeneration = 0
let operationGeneration = 0

const backPath = computed(() => {
  const value = route.query.return
  if (typeof value !== 'string') return '/runs'
  const safe = safeReturnPath(value)
  return safe === '/runs' || safe.startsWith('/runs?') ? safe : '/runs'
})

const resultJSON = computed(() => operation.value
  ? JSON.stringify(operation.value.result, null, 2) ?? 'null'
  : '')

function captureScope(): ReadScope | null {
  const current = session.session
  if (!session.authenticated || !session.instanceId || !current?.subject || !current) return null
  return { instanceId: session.instanceId, subject: current.subject, session: current }
}

function scopeCurrent(scope: ReadScope, signal: AbortSignal): boolean {
  const current = session.session
  return !disposed && !signal.aborted && session.authenticated
    && session.instanceId === scope.instanceId && current === scope.session
    && current?.subject === scope.subject
}

function stopRunRead() {
  runGeneration++
  runController?.abort()
  runController = null
  runLoading.value = false
}

function stopOperationRead() {
  operationGeneration++
  operationController?.abort()
  operationController = null
  operationLoading.value = false
}

function stopReads() {
  stopRunRead()
  stopOperationRead()
}

function clearData() {
  run.value = null
  operation.value = null
  notFound.value = false
  runError.value = ''
  operationError.value = ''
}

function readErrorMessage(cause: unknown): string {
  return cause instanceof ApiError ? cause.message : '无法加载运行记录，请稍后重试。'
}

function operationErrorMessage(cause: unknown): string {
  if (cause instanceof ApiError && cause.kind === 'not_found') return '没有找到这次运行对应的操作记录。'
  return cause instanceof ApiError ? cause.message : '无法加载操作记录，请稍后重试。'
}

async function readOperation(value: Run, scope: ReadScope) {
  stopOperationRead()
  if (value.legacy_source_id !== undefined) {
    operation.value = null
    operationError.value = ''
    return
  }
  const epoch = operationGeneration
  const controller = new AbortController()
  operationController = controller
  operation.value = null
  operationError.value = ''
  operationLoading.value = true
  const current = () => epoch === operationGeneration && scopeCurrent(scope, controller.signal)
    && run.value?.id === value.id
  try {
    const receipt = await getRunOriginalOperation({ id: value.id, source: value.source }, controller.signal)
    if (current()) operation.value = receipt
  } catch (cause) {
    if (current() && !(cause instanceof ApiError && cause.kind === 'cancelled')) {
      operationError.value = operationErrorMessage(cause)
    }
  } finally {
    if (current()) operationLoading.value = false
    if (operationController === controller) operationController = null
  }
}

async function readRun(id: string, scope: ReadScope) {
  const epoch = runGeneration
  const controller = new AbortController()
  runController = controller
  runLoading.value = true
  const current = () => epoch === runGeneration && scopeCurrent(scope, controller.signal)
  try {
    const value = await getRun(id, controller.signal)
    if (!current()) return
    if (value.id !== id) throw new ApiError('read_error')
    run.value = value
    runLoading.value = false
    void readOperation(value, scope)
  } catch (cause) {
    if (!current() || (cause instanceof ApiError && cause.kind === 'cancelled')) return
    if (cause instanceof ApiError && cause.kind === 'not_found') notFound.value = true
    else runError.value = readErrorMessage(cause)
  } finally {
    if (current()) runLoading.value = false
    if (runController === controller) runController = null
  }
}

function loadTarget() {
  stopReads()
  clearData()
  const id = route.params.id
  if (typeof id !== 'string' || !runIdPattern.test(id)) {
    invalidId.value = true
    return
  }
  invalidId.value = false
  const scope = captureScope()
  if (!scope) return
  void readRun(id, scope)
}

function retryOperation() {
  if (!run.value) return
  const scope = captureScope()
  if (!scope) return
  void readOperation(run.value, scope)
}

function textValue(value: string | null): string {
  if (value === null) return 'null'
  return value === '' ? '""' : value
}

function numberValue(value: number | null, suffix = ''): string {
  return value === null ? 'null' : `${value}${suffix}`
}

function booleanValue(value: boolean): string {
  return value ? 'true' : 'false'
}

function stopReasonValue(value: string): string {
  if (value === '') return '""'
  return msg('{reason}（{code}）', { reason: msg(stopReasonLabels[value] ?? '未知'), code: value })
}

watch(() => route.params.id, loadTarget, { immediate: true, flush: 'sync' })
watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  if (!session.authenticated) {
    stopReads()
    clearData()
    return
  }
  loadTarget()
}, { flush: 'sync' })

onBeforeUnmount(() => {
  disposed = true
  stopReads()
})

defineExpose({ refresh: loadTarget })
</script>

<template>
  <section class="run-detail-page" :aria-busy="runLoading || operationLoading">
    <RouterLink :to="backPath" class="back-link">
      <ArrowLeft :size="18" aria-hidden="true" />
      {{ msg('返回运行记录') }}
    </RouterLink>

    <div class="detail-heading">
      <div>
        <p class="heading-kicker">{{ msg('运行记录') }}</p>
        <h1 class="title-2">{{ msg('运行详情') }}</h1>
      </div>
      <div class="heading-actions">
        <button type="button" class="quiet-action" :disabled="runLoading" @click="loadTarget">
          <RefreshCw :size="18" aria-hidden="true" />
          {{ msg('刷新') }}
        </button>
        <a
          v-if="run && hasRunLog(run)"
          class="quiet-action"
          :href="`/api/v1/logs/${run.log_id}/download`"
        >
          <Download :size="18" aria-hidden="true" />
          {{ msg('下载日志') }}
        </a>
      </div>
    </div>

    <p v-if="invalidId" class="read-state error-state" role="alert">{{ msg('运行编号无效，无法加载。') }}</p>

    <div v-else-if="runLoading && !run" class="read-state" aria-live="polite">
      <RefreshCw :size="18" class="spin" aria-hidden="true" />
      {{ msg('正在加载运行记录…') }}
    </div>

    <div v-else-if="notFound" class="read-state empty-state" role="status">
      {{ msg('未找到该运行记录。它可能不存在，或不属于当前账户。') }}
    </div>

    <div v-else-if="runError" class="read-state error-state" role="alert">
      <span>{{ msg(runError) }}</span>
      <button type="button" class="quiet-action" @click="loadTarget">
        <RefreshCw :size="18" aria-hidden="true" />
        {{ msg('重新加载') }}
      </button>
    </div>

    <template v-else-if="run">
      <header class="run-identity">
        <h2 class="title-3">{{ run.task_name }}</h2>
        <div class="identity-badges">
          <span class="state-badge" :data-status="run.status">{{ msg(runStatusLabels[run.status]) }}</span>
          <span class="source-badge">{{ msg(runSourceLabels[run.source]) }}</span>
        </div>
      </header>

      <nav class="page-tabs" role="tablist" :aria-label="msg('运行详情内容')">
        <button type="button" role="tab" :aria-selected="activeTab === 'overview'" @click="activeTab = 'overview'">{{ msg('本次运行数据') }}</button>
        <button type="button" role="tab" :aria-selected="activeTab === 'operation'" @click="activeTab = 'operation'">{{ msg('操作记录') }}</button>
      </nav>

      <div v-show="activeTab === 'overview'" class="tab-panel">
      <section class="detail-section" aria-labelledby="run-fields-heading">
        <div class="section-heading-row">
          <h2 id="run-fields-heading" class="heading-6">{{ msg('本次运行数据') }}</h2>
          <span class="section-note">{{ msg('这里显示运行时保存的内容，不会随任务修改而变化。') }}</span>
        </div>
        <dl class="detail-list run-field-list">
          <div>
            <dt>{{ msg('运行编号') }}</dt>
            <dd class="mono break-value">{{ run.id }}</dd>
          </div>
          <div>
            <dt>{{ msg('任务编号') }}</dt>
            <dd>
              <RouterLink v-if="run.task_id" :to="`/tasks/${run.task_id}/edit`" class="inline-link mono break-value">
                {{ run.task_id }}
              </RouterLink>
              <span v-else class="null-value">null</span>
            </dd>
          </div>
          <div>
            <dt>{{ msg('任务名称') }}</dt>
            <dd class="break-value">{{ run.task_name }}</dd>
          </div>
          <div>
            <dt>{{ msg('命令') }}</dt>
            <dd><pre class="raw-block command-block">{{ run.command }}</pre></dd>
          </div>
          <div>
            <dt>{{ msg('来源') }}</dt>
            <dd><span class="source-badge">{{ msg(runSourceLabels[run.source]) }}</span> <code>{{ run.source }}</code></dd>
          </div>
          <div>
            <dt>{{ msg('状态') }}</dt>
            <dd><span class="state-badge" :data-status="run.status">{{ msg(runStatusLabels[run.status]) }}</span> <code>{{ run.status }}</code></dd>
          </div>
          <div>
            <dt>{{ msg('重试次数') }}</dt>
            <dd class="mono">{{ run.retry_attempt }}</dd>
          </div>
          <div>
            <dt>{{ msg('最大重试') }}</dt>
            <dd class="mono">{{ run.max_retries }}</dd>
          </div>
          <div>
            <dt>{{ msg('超时') }}</dt>
            <dd class="mono">{{ numberValue(run.timeout_seconds, msg(' 秒')) }}</dd>
          </div>
          <div>
            <dt>{{ msg('随机延迟') }}</dt>
            <dd class="mono">{{ numberValue(run.delay_seconds, msg(' 秒')) }}</dd>
          </div>
          <div>
            <dt>{{ msg('重试间隔') }}</dt>
            <dd class="mono">{{ numberValue(run.retry_interval_seconds, msg(' 秒')) }}</dd>
          </div>
          <div>
            <dt>{{ msg('重试来源') }}</dt>
            <dd>
              <RouterLink
                v-if="run.retry_of"
                :to="{ name: 'run', params: { id: run.retry_of }, query: { return: backPath } }"
                class="inline-link mono break-value"
              >{{ run.retry_of }}</RouterLink>
              <span v-else class="null-value">null</span>
            </dd>
          </div>
          <div>
            <dt>{{ msg('后续重试') }}</dt>
            <dd>
              <RouterLink
                v-if="run.retry_run_id"
                :to="{ name: 'run', params: { id: run.retry_run_id }, query: { return: backPath } }"
                class="inline-link mono break-value"
              >{{ run.retry_run_id }}</RouterLink>
              <span v-else class="null-value">null</span>
            </dd>
          </div>
          <div>
            <dt>{{ msg('计划时间（创建任务时）') }}</dt>
            <dd><time v-if="run.scheduled_at" :datetime="run.scheduled_at" class="mono break-value">{{ formatDateTime(run.scheduled_at) }}</time><span v-else class="null-value">null</span></dd>
          </div>
          <div>
            <dt>{{ msg('计划时间（系统计算）') }}</dt>
            <dd><time v-if="run.scheduled_virtual_at" :datetime="run.scheduled_virtual_at" class="mono break-value">{{ formatDateTime(run.scheduled_virtual_at) }}</time><span v-else class="null-value">null</span></dd>
          </div>
          <div>
            <dt>{{ msg('开始时间') }}</dt>
            <dd><time v-if="run.start_at" :datetime="run.start_at" class="mono break-value">{{ formatDateTime(run.start_at) }}</time><span v-else class="null-value">null</span></dd>
          </div>
          <div>
            <dt>{{ msg('结束时间') }}</dt>
            <dd><time v-if="run.end_at" :datetime="run.end_at" class="mono break-value">{{ formatDateTime(run.end_at) }}</time><span v-else class="null-value">null</span></dd>
          </div>
          <div>
            <dt>{{ msg('耗时') }}</dt>
            <dd class="mono">{{ numberValue(run.duration_seconds, msg(' 秒')) }}</dd>
          </div>
          <div>
            <dt>{{ msg('程序退出码') }}</dt>
            <dd class="mono">{{ numberValue(run.return_code) }}</dd>
          </div>
          <div>
            <dt>{{ msg('日志编号') }}</dt>
            <dd class="mono break-value">{{ textValue(run.log_id) }}</dd>
          </div>
          <div>
            <dt>{{ msg('消息') }}</dt>
            <dd><pre class="raw-block message-block">{{ textValue(runMessage(run)) }}</pre></dd>
          </div>
          <div>
            <dt>{{ msg('请求过停止') }}</dt>
            <dd class="mono">{{ booleanValue(run.stop_requested) }}</dd>
          </div>
          <div>
            <dt>{{ msg('停止原因') }}</dt>
            <dd>{{ stopReasonValue(run.stop_reason) }}</dd>
          </div>
          <div>
            <dt>{{ msg('已释放运行名额') }}</dt>
            <dd class="mono">{{ booleanValue(run.slot_released) }}</dd>
          </div>
          <div>
            <dt>{{ msg('创建时间') }}</dt>
            <dd><time :datetime="run.created_at" class="break-value">{{ formatDateTime(run.created_at) }}</time></dd>
          </div>
        </dl>
      </section>
      </div>

      <div v-show="activeTab === 'operation'" class="tab-panel">
      <section class="detail-section operation-section" aria-labelledby="operation-heading">
        <div class="section-heading-row">
          <h2 id="operation-heading" class="heading-6">{{ msg('操作记录') }}</h2>
          <RouterLink
            v-if="operation"
            :to="{ name: 'operation', params: { id: operation.id } }"
            class="operation-link"
          >
            {{ msg('打开操作记录') }}
            <ExternalLink :size="17" aria-hidden="true" />
          </RouterLink>
        </div>
        <p class="section-note operation-note">{{ msg('这里保存的是提交时的结果；之后运行状态变化不会改动这条记录。') }}</p>

        <p v-if="run.legacy_source_id !== undefined" class="read-state local-state legacy-history-note">
          {{ msg('这是旧版运行记录（编号 {id}），没有对应的操作记录。', { id: run.legacy_source_id }) }}
        </p>
        <div v-else-if="operationLoading" class="read-state local-state" aria-live="polite">
          <RefreshCw :size="18" class="spin" aria-hidden="true" />
          {{ msg('正在加载操作记录…') }}
        </div>

        <div v-else-if="operationError" class="local-error" role="alert">
          <span>{{ msg(operationError) }}</span>
          <button type="button" class="quiet-action" @click="retryOperation">
            <RefreshCw :size="18" aria-hidden="true" />
            {{ msg('重新加载记录') }}
          </button>
        </div>

        <template v-else-if="operation">
          <dl class="detail-list operation-field-list">
            <div>
              <dt>{{ msg('记录编号') }}</dt>
              <dd class="mono break-value">{{ operation.id }}</dd>
            </div>
            <div>
              <dt>{{ msg('操作编号') }}</dt>
              <dd class="mono break-value">{{ operation.request_id }}</dd>
            </div>
            <div>
              <dt>{{ msg('类型') }}</dt>
              <dd>{{ msg('{reason}（{code}）', { reason: msg(operationKindLabel(operation.kind)), code: operation.kind }) }}</dd>
            </div>
            <div>
              <dt>{{ msg('状态') }}</dt>
              <dd>{{ msg(operationStateLabels[operation.state] ?? operation.state) }}</dd>
            </div>
            <div>
              <dt>{{ msg('结果代码') }}</dt>
              <dd class="mono break-value">{{ textValue(operation.code) }}</dd>
            </div>
            <div>
              <dt>{{ msg('说明') }}</dt>
              <dd class="break-value">{{ textValue(operation.message) }}</dd>
            </div>
                        <div>
              <dt>{{ msg('对象类型') }}</dt>
              <dd class="mono">{{ operation.resource_type }}</dd>
            </div>
            <div>
              <dt>{{ msg('对象编号') }}</dt>
              <dd class="mono break-value">{{ textValue(operation.resource_id) }}</dd>
            </div>
                        <div>
              <dt>{{ msg('创建时间') }}</dt>
              <dd><time :datetime="operation.created_at" class="break-value">{{ formatDateTime(operation.created_at) }}</time></dd>
            </div>
            <div>
              <dt>{{ msg('更新时间') }}</dt>
              <dd><time :datetime="operation.updated_at" class="break-value">{{ formatDateTime(operation.updated_at) }}</time></dd>
            </div>
          </dl>

          <div class="receipt-block">
            <h3 class="heading-6">{{ msg('原始数据（供排查）') }}</h3>
            <pre class="raw-block json-block">{{ resultJSON }}</pre>
          </div>

          <div class="receipt-block">
            <h3 class="heading-6">{{ msg('处理步骤') }}</h3>
            <ol v-if="operation.events.length" class="event-list">
              <li v-for="event in operation.events" :key="event.seq">
                <div class="event-heading">
                  <span class="mono">#{{ event.seq }}</span>
                  <span>{{ msg(operationStateLabels[event.state] ?? event.state) }}</span>
                </div>
                <dl class="event-fields">
                  <div><dt>{{ msg('结果代码') }}</dt><dd class="mono break-value">{{ textValue(event.code) }}</dd></div>
                  <div><dt>{{ msg('说明') }}</dt><dd class="break-value">{{ textValue(event.message) }}</dd></div>
                  <div><dt>{{ msg('时间') }}</dt><dd><time :datetime="event.created_at" class="break-value">{{ formatDateTime(event.created_at) }}</time></dd></div>
                </dl>
              </li>
            </ol>
            <p v-else class="section-note">{{ msg('暂无处理步骤。') }}</p>
          </div>
        </template>
      </section>
      </div>
    </template>
  </section>
</template>

<style scoped>
.tab-panel { display: grid; gap: 16px; min-width: 0; }
.run-detail-page {
  min-width: 0;
  color: #30343a;
}

.back-link,
.quiet-action,
.operation-link {
  min-height: 44px;
  border-radius: 4px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  font-size: 14px;
  font-weight: 600;
  text-decoration: none;
}

.back-link {
  color: #51545b;
}

.detail-heading,
.section-heading-row,
.identity-badges,
.heading-actions,
.event-heading {
  display: flex;
  align-items: center;
}

.detail-heading {
  justify-content: space-between;
  gap: 20px;
  margin: 12px 0 24px;
}

.detail-heading h1,
.run-identity h2,
.section-heading-row h2,
.receipt-block h3 {
  margin: 0;
}

.heading-kicker {
  margin: 0 0 5px;
  color: #73777f;
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.12em;
}

.heading-actions {
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
}

.quiet-action,
.operation-link {
  border: 1px solid #d5d8de;
  padding: 0 14px;
  background: #fff;
  color: #30343a;
  cursor: pointer;
  font: inherit;
}

.quiet-action:hover,
.operation-link:hover {
  border-color: #bfc4cc;
  background: #f7f8fa;
}

.quiet-action:disabled {
  cursor: wait;
  opacity: 0.58;
}

.run-identity {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  padding-bottom: 18px;
  border-bottom: 1px solid #dfe2e7;
}

.run-identity h2 {
  min-width: 0;
  overflow-wrap: anywhere;
}

.identity-badges {
  flex: 0 0 auto;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 6px;
}

.state-badge,
.source-badge {
  min-height: 26px;
  border-radius: 4px;
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  font-size: 12px;
  font-weight: 700;
}

.source-badge {
  background: #f1f3f6;
  color: #51545b;
}

.state-badge {
  background: #eef2f7;
  color: #3f4650;
}

.state-badge[data-status="success"] {
  background: #e8f4ef;
  color: #056451;
}

.state-badge[data-status="failed"],
.state-badge[data-status="start_failed"],
.state-badge[data-status="timeout"] {
  background: #faecef;
  color: #a0263b;
}

.state-badge[data-status="running"],
.state-badge[data-status="starting"] {
  background: #eaf3f2;
  color: #245f57;
}

.state-badge[data-status="stopped"],
.state-badge[data-status="unknown"] {
  background: #f3f1ed;
  color: #625b50;
}

.detail-section {
  margin-top: 28px;
  min-width: 0;
}

.section-heading-row {
  justify-content: space-between;
  gap: 16px;
}

.section-note {
  margin: 4px 0 12px;
  color: #73777f;
  font-size: 12px;
}

.operation-note {
  margin-bottom: 16px;
}

.detail-list {
  min-width: 0;
  margin: 12px 0 0;
  border-top: 1px solid #dfe2e7;
}

.detail-list > div {
  min-width: 0;
  display: grid;
  grid-template-columns: minmax(150px, 200px) minmax(0, 1fr);
  gap: 24px;
  align-items: start;
  padding: 12px 0;
  border-bottom: 1px solid #e7e9ed;
}

.detail-list dt,
.event-fields dt {
  color: #60646c;
  font-size: 13px;
  line-height: 1.55;
}

.detail-list dd,
.event-fields dd {
  min-width: 0;
  margin: 0;
  color: #30343a;
  font-size: 14px;
  line-height: 1.55;
}

.break-value,
.raw-block {
  overflow-wrap: anywhere;
  word-break: break-word;
}

.inline-link {
  color: #056451;
  text-decoration: underline;
  text-decoration-color: #a9cec5;
  text-underline-offset: 3px;
}

.null-value {
  color: #858991;
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
}

.raw-block {
  max-width: 100%;
  margin: 0;
  padding: 12px;
  border: 1px solid #e2e4e8;
  border-radius: 4px;
  background: #f7f8fa;
  color: #30343a;
  font: 12px/1.65 ui-monospace, SFMono-Regular, Consolas, monospace;
  white-space: pre-wrap;
}

.command-block {
  max-height: 260px;
  overflow: auto;
}

.message-block {
  max-height: 180px;
  overflow: auto;
}

.read-state,
.local-error {
  min-height: 64px;
  border-top: 1px solid #dfe2e7;
  border-bottom: 1px solid #dfe2e7;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 12px 0;
  color: #60646c;
  font-size: 14px;
}

.error-state,
.local-error {
  color: #a0263b;
}

.local-error {
  justify-content: space-between;
  flex-wrap: wrap;
}

.empty-state {
  color: #51545b;
}

.local-state {
  min-height: 52px;
}

.legacy-history-note {
  display: block;
  overflow-wrap: anywhere;
}

.operation-section {
  padding-top: 24px;
  border-top: 1px solid #dfe2e7;
}

.receipt-block {
  margin-top: 22px;
}

.receipt-block h3 {
  margin-bottom: 10px;
}

.json-block {
  max-height: 420px;
  overflow: auto;
  background: #f5f7f8;
}

.event-list {
  margin: 0;
  padding: 0;
  list-style: none;
  border-top: 1px solid #dfe2e7;
}

.event-list > li {
  padding: 12px 0;
  border-bottom: 1px solid #e7e9ed;
}

.event-heading {
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 8px;
  font-size: 13px;
}

.event-phase {
  min-height: 24px;
  border-radius: 4px;
  display: inline-flex;
  align-items: center;
  padding: 1px 7px;
  background: #f1f3f6;
  color: #51545b;
  font-size: 12px;
  font-weight: 700;
}

.event-fields {
  margin: 0;
}

.event-fields > div {
  min-width: 0;
  display: grid;
  grid-template-columns: 96px minmax(0, 1fr);
  gap: 16px;
  padding: 3px 0;
}

.spin {
  animation: spin 1s linear infinite;
}

@keyframes spin {
  to { transform: rotate(360deg); }
}

@media (max-width: 720px) {
  .detail-heading,
  .run-identity {
    align-items: flex-start;
    flex-direction: column;
  }

  .heading-actions,
  .identity-badges {
    justify-content: flex-start;
  }

  .detail-list > div {
    grid-template-columns: minmax(130px, 170px) minmax(0, 1fr);
    gap: 16px;
  }
}

@media (max-width: 560px) {
  .detail-heading {
    margin-top: 8px;
  }

  .heading-actions {
    width: 100%;
  }

  .heading-actions .quiet-action {
    flex: 1 1 132px;
  }

  .detail-list > div,
  .event-fields > div {
    grid-template-columns: minmax(0, 1fr);
    gap: 4px;
  }

  .section-heading-row {
    align-items: flex-start;
    flex-direction: column;
  }

  .operation-link {
    width: 100%;
  }
}

@media (prefers-reduced-motion: reduce) {
  .spin { animation: none; }
}
</style>
