<script setup lang="ts">
import { locale, msg } from '../i18n'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RefreshCw } from '@lucide/vue'
import { RouterLink, useRoute } from 'vue-router'
import { ApiError } from '../api'
import { isTaskID } from '../models'
import {
  fetchDashboard,
  fetchSchedulerSnapshot,
  type Dashboard,
  type DispatchCode,
  type DispatchState,
  type SchedulerSnapshot,
  type SchedulerState,
} from '../dashboard'
import { runStatuses, type RunSource, type RunStatus } from '../runs'
import { useSessionStore } from '../session'

const route = useRoute()
const session = useSessionStore()
const dashboard = ref<Dashboard | null>(null)
const dashboardAt = ref('')
const schedulerOverride = ref<SchedulerSnapshot | null>(null)
const schedulerAt = ref('')
const loading = ref(false)
const schedulerLoading = ref(false)
const dashboardError = ref('')
const schedulerError = ref('')
let controller: AbortController | null = null
let generation = 0

const statusLabels: Record<RunStatus, string> = {
  queued: '排队中',
  retry_wait: '等待重试',
  delaying: '延迟中',
  starting: '启动中',
  running: '运行中',
  success: '成功',
  failed: '失败',
  timeout: '超时',
  stopped: '已停止',
  start_failed: '启动失败',
  unknown: '未知',
}
const schedulerStateLabels: Record<SchedulerState, string> = {
  pending: '正在计算',
  ready: '已就绪',
  degraded: '信息不完整',
}
const dispatchStateLabels: Record<DispatchState, string> = {
  accepted: '已开始',
  skipped: '已跳过',
  failed: '失败',
}
const dispatchCodeLabels: Record<DispatchCode, string> = {
  '': '—',
  misfire: '错过计划时间',
  dispatch_error: '启动失败',
  execution_unavailable: '暂时无法运行',
  resource_busy: '资源不足',
  queue_full: '等待队列已满',
  task_changed: '任务已修改',
  unsupported_operation: '不支持此操作',
  service_closing: '服务正在关闭',
  maintenance_required: '系统维护中',
}
const sourceLabels: Record<RunSource, string> = { manual: '手动', cron: '定时', retry: '重试', debug: '调试' }
const dateFormatter = computed(() => new Intl.DateTimeFormat(locale.value, {
  dateStyle: 'medium',
  timeStyle: 'medium',
  hour12: false,
}))

const scheduler = computed(() => schedulerOverride.value ?? dashboard.value?.scheduler ?? null)
const snapshotStale = computed(() => Boolean(dashboard.value && dashboardError.value))
const refreshing = computed(() => loading.value || schedulerLoading.value)
const hasContent = computed(() => Boolean(dashboard.value || scheduler.value))
const visibleEntries = computed(() => scheduler.value?.entries.slice(0, 20) ?? [])
const visibleDispatches = computed(() => scheduler.value?.dispatches.slice(0, 10) ?? [])
const visibleFailures = computed(() => scheduler.value?.failures.slice(0, 10) ?? [])

function captureScope() {
  const value = session.session
  return session.instanceId && value
    ? { instanceId: session.instanceId, subject: value.subject, session: value }
    : null
}

type DashboardScope = NonNullable<ReturnType<typeof captureScope>>

function isScopeCurrent(scope: DashboardScope, epoch: number, signal: AbortSignal): boolean {
  if (epoch !== generation || signal.aborted) return false
  const current = captureScope()
  return Boolean(current && session.authenticated && current.instanceId === scope.instanceId
    && current.subject === scope.subject && current.session === scope.session)
}

function stop() {
  generation++
  controller?.abort()
  controller = null
  loading.value = false
  schedulerLoading.value = false
}

function clearData() {
  stop()
  dashboard.value = null
  dashboardAt.value = ''
  schedulerOverride.value = null
  schedulerAt.value = ''
  dashboardError.value = ''
  schedulerError.value = ''
}

function errorMessage(cause: unknown, fallback: string): string {
  return cause instanceof ApiError && cause.message ? cause.message : fallback
}

function isCancelled(cause: unknown): boolean {
  return cause instanceof ApiError && cause.kind === 'cancelled'
}

function nowISO() {
  return new Date().toISOString()
}

function formatDate(value: string | null | undefined): string {
  if (!value) return msg('未记录')
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : dateFormatter.value.format(date)
}

function formatSchedulerOffset(value: number): string {
  return msg('{seconds} 秒', { seconds: `${value >= 0 ? '+' : ''}${value}` })
}

function itemText(value: unknown): string {
  return typeof value === 'string' && value ? value : ''
}

function isRunId(value: unknown): value is string {
  return typeof value === 'string' && /^run_[a-f0-9]{32}$/.test(value)
}

function isOperationId(value: unknown): value is string {
  return typeof value === 'string' && /^op_[a-f0-9]{32}$/.test(value)
}

function taskPath(value: unknown): string | null {
  return isTaskID(value) ? `/tasks/${value}/edit` : null
}

function runPath(value: unknown): string | null {
  return isRunId(value) ? `/runs/${value}` : null
}

function operationPath(value: unknown): string | null {
  return isOperationId(value) ? `/operations/${value}` : null
}

function taskLabel(value: unknown, name?: unknown): string {
  return itemText(name) || itemText(value) || msg('任务未记录')
}

function schedulerNote(state: SchedulerState): string {
  if (state === 'pending') return msg('下一轮计划仍在计算，当前计划不代表任务一定会执行。')
  if (state === 'degraded') return msg('定时计划暂时无法计算，当前显示的可能是之前的计划，不能保证任务会按时执行。')
  return msg('计划已就绪；实际执行情况以下方记录为准。')
}

async function refresh() {
  stop()
  const scope = captureScope()
  if (!scope) return
  const epoch = generation
  const currentController = new AbortController()
  controller = currentController
  const signal = currentController.signal
  loading.value = true
  try {
    const value = await fetchDashboard(signal)
    if (!isScopeCurrent(scope, epoch, signal)) return
    dashboard.value = value
    dashboardAt.value = nowISO()
    schedulerOverride.value = null
    schedulerAt.value = dashboardAt.value
    dashboardError.value = ''
    schedulerError.value = ''
    loading.value = false
  } catch (cause) {
    if (!isScopeCurrent(scope, epoch, signal) || isCancelled(cause)) return
    dashboardError.value = errorMessage(cause, '无法加载完整的仪表盘，下面只显示仍能读到的定时计划信息。')
    loading.value = false
    schedulerLoading.value = true
    try {
      const snapshot = await fetchSchedulerSnapshot(signal)
      if (!isScopeCurrent(scope, epoch, signal)) return
      schedulerOverride.value = snapshot
      schedulerAt.value = nowISO()
      schedulerError.value = ''
    } catch (schedulerCause) {
      if (!isScopeCurrent(scope, epoch, signal) || isCancelled(schedulerCause)) return
      schedulerError.value = errorMessage(schedulerCause, '运行状态加载失败。')
    } finally {
      if (isScopeCurrent(scope, epoch, signal)) schedulerLoading.value = false
    }
  }
}

watch(() => route.fullPath, () => {
  if (route.name === 'dashboard') void refresh()
}, { immediate: true })

watch([() => session.instanceId, () => session.session], () => {
  clearData()
  if (session.authenticated && route.name === 'dashboard') void refresh()
}, { flush: 'sync' })

function visibilityChange() {
  if (document.visibilityState === 'visible') void refresh()
}

function pageShow() {
  void refresh()
}

onMounted(() => {
  document.addEventListener('visibilitychange', visibilityChange)
  window.addEventListener('pageshow', pageShow)
})

onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', visibilityChange)
  window.removeEventListener('pageshow', pageShow)
  clearData()
})

defineExpose({ refresh })
</script>

<template>
  <div class="dashboard-page">
    <header class="dashboard-toolbar">
      <div class="dashboard-heading">
        <h1 class="heading-6">{{ msg('仪表盘') }}</h1>
        <p class="caption-2 dashboard-summary">
          {{ msg('任务、运行记录、下次执行与启动情况') }}
          <span v-if="dashboardAt"> · {{ msg('上次加载 {time}', { time: formatDate(dashboardAt) }) }}</span>
          <span v-if="snapshotStale"> · {{ msg('可能不是最新') }}</span>
        </p>
      </div>
      <button
        class="icon-button dashboard-refresh"
        type="button"
        :aria-label="msg('刷新仪表盘')"
        :title="msg('刷新仪表盘')"
        :disabled="refreshing"
        @click="refresh"
      >
        <RefreshCw :size="20" aria-hidden="true" />
      </button>
    </header>

    <div class="dashboard-state" aria-live="polite">
      <p v-if="refreshing && hasContent" class="caption-2">{{ msg('正在刷新，当前显示的是上次加载的内容。') }}</p>
      <p v-if="dashboardError" class="error body-6" role="alert">
        {{ msg(dashboardError) }}
        <template v-if="dashboard"> {{ msg('任务和运行统计仍停留在 {time}，可能不是最新。', { time: formatDate(dashboardAt) }) }}</template>
      </p>
      <p v-if="schedulerError && scheduler" class="error body-6" role="alert">
        {{ msg('运行状态加载失败：{error} 下面的定时计划信息仍停留在 {time}，可能不是最新。', { error: msg(schedulerError), time: formatDate(schedulerAt) }) }}
      </p>
      <p v-else-if="schedulerError" class="error body-6" role="alert">
        {{ msg('运行状态加载失败：{error}', { error: msg(schedulerError) }) }}
      </p>
    </div>

    <div v-if="refreshing && !hasContent" class="skeleton" :aria-label="msg('正在加载仪表盘')">
      <span></span><span></span><span></span>
    </div>

    <template v-if="dashboard">
      <section class="dashboard-section" aria-labelledby="dashboard-tasks-title">
        <div class="section-heading">
          <h2 id="dashboard-tasks-title" class="title-3">{{ msg('任务') }}</h2>
          <span class="caption-2">{{ msg('共 {count} 项', { count: dashboard.tasks.total }) }}</span>
        </div>
        <dl class="metric-grid task-metrics">
          <div><dt>{{ msg('全部任务') }}</dt><dd>{{ dashboard.tasks.total }}</dd></div>
          <div><dt>{{ msg('已启用') }}</dt><dd>{{ dashboard.tasks.enabled }}</dd></div>
          <div><dt>{{ msg('已停用') }}</dt><dd>{{ dashboard.tasks.disabled }}</dd></div>
        </dl>
      </section>

      <section class="dashboard-section" aria-labelledby="dashboard-runs-title">
        <div class="section-heading">
          <h2 id="dashboard-runs-title" class="title-3">{{ msg('运行') }}</h2>
          <span class="caption-2">{{ msg('共 {total} 条 · 未释放占位 {occupied}', { total: dashboard.runs.total, occupied: dashboard.runs.occupied }) }}</span>
        </div>
        <p class="caption-2 dashboard-note">
          {{ msg('未释放占位 {count} 个。未知与占用状态不表示任务成功，也不证明进程仍在运行。', { count: dashboard.runs.occupied }) }}
        </p>
        <dl class="status-grid">
          <div v-for="status in runStatuses" :key="status">
            <dt>{{ msg(statusLabels[status]) }}</dt>
            <dd>{{ dashboard.runs.by_status[status] }}</dd>
          </div>
        </dl>
      </section>

      <section class="dashboard-section" aria-labelledby="dashboard-recent-title">
        <div class="section-heading">
          <h2 id="dashboard-recent-title" class="title-3">{{ msg('最近运行') }}</h2>
          <span class="caption-2">{{ msg('最近 {count} 条', { count: dashboard.recent_runs.length }) }}</span>
        </div>
        <p v-if="dashboard.recent_runs.length === 0" class="caption-2 dashboard-empty">{{ msg('暂无运行记录。') }}</p>
        <ul v-else class="dashboard-list run-list">
          <li v-for="run in dashboard.recent_runs" :key="run.id">
            <div class="run-line">
              <RouterLink v-if="runPath(run.id)" :to="runPath(run.id)!" class="mono run-link">{{ run.id }}</RouterLink>
              <span v-else class="mono">{{ run.id }}</span>
              <span class="run-status">{{ msg(statusLabels[run.status]) }}</span>
              <span v-if="!run.slot_released" class="run-flag">{{ msg('占位未释放') }}</span>
            </div>
            <dl class="run-facts">
              <div v-if="run.task_name || run.task_id">
                <dt>{{ msg('任务') }}</dt>
                <dd>
                  <RouterLink v-if="taskPath(run.task_id)" :to="taskPath(run.task_id)!" class="mono">{{ taskLabel(run.task_id, run.task_name) }}</RouterLink>
                  <span v-else class="mono">{{ taskLabel(run.task_id, run.task_name) }}</span>
                </dd>
              </div>
              <div><dt>{{ msg('来源') }}</dt><dd>{{ msg(sourceLabels[run.source]) }}</dd></div>
              <div><dt>{{ msg('开始') }}</dt><dd>{{ formatDate(run.start_at) }}</dd></div>
            </dl>
          </li>
        </ul>
      </section>
    </template>

    <template v-if="scheduler">
      <section class="dashboard-section" aria-labelledby="dashboard-schedule-title">
        <div class="section-heading">
          <h2 id="dashboard-schedule-title" class="title-3">{{ msg('下一计划') }}</h2>
          <span class="caption-2">{{ msg('{count} 项已排程', { count: scheduler.scheduled_count }) }}</span>
        </div>
        <div class="scheduler-meta caption-2">
          <span>{{ msg('状态 {value}', { value: msg(schedulerStateLabels[scheduler.state]) }) }}</span>
          <span>{{ msg('时区 {value}', { value: scheduler.timezone }) }}</span>
          <span>{{ msg('面板时间偏移 {value}', { value: formatSchedulerOffset(scheduler.panel_offset_seconds) }) }}</span>
          <span>{{ msg('上次刷新 {value}', { value: formatDate(scheduler.last_reload_at) }) }}</span>
          <span v-if="schedulerOverride">{{ msg('单独刷新 {value}', { value: formatDate(schedulerAt) }) }}</span>
        </div>
        <p class="caption-2 dashboard-note">{{ schedulerNote(scheduler.state) }}</p>
        <p v-if="scheduler.scheduled_count === 0 && scheduler.state !== 'ready'" class="caption-2 dashboard-empty">
          {{ msg('暂时没有显示计划，不能据此判断没有任务。') }}
        </p>
        <p v-else-if="scheduler.scheduled_count === 0" class="caption-2 dashboard-empty">{{ msg('当前没有定时任务。') }}</p>
        <ul v-else class="dashboard-list schedule-list">
          <li v-for="entry in visibleEntries" :key="`${entry.task_id}:${entry.task_revision}:${entry.next_real}`">
            <div class="entry-title">
              <RouterLink v-if="taskPath(entry.task_id)" :to="taskPath(entry.task_id)!" class="entry-name">{{ entry.task_name || msg('未命名任务') }}</RouterLink>
              <span v-else class="entry-name">{{ entry.task_name || msg('未命名任务') }}</span>
              <span class="mono entry-id">{{ entry.task_id || msg('未记录任务编号') }}</span>
            </div>
            <dl class="entry-facts">
              <div><dt>{{ msg('计划') }}</dt><dd class="mono">{{ entry.cron }}</dd></div>
              <div><dt>{{ msg('计划时间') }}</dt><dd>{{ formatDate(entry.next_virtual) }}</dd></div>
              <div><dt>{{ msg('本机时间') }}</dt><dd>{{ formatDate(entry.next_real) }}</dd></div>
            </dl>
          </li>
        </ul>
        <p v-if="scheduler.scheduled_count > visibleEntries.length" class="caption-2 dashboard-count-note">
          {{ msg('显示 {shown} / {total} 条，共 {total} 条。', { shown: visibleEntries.length, total: scheduler.scheduled_count }) }}
        </p>
      </section>

      <section class="dashboard-section" aria-labelledby="dashboard-dispatch-title">
        <div class="section-heading">
          <h2 id="dashboard-dispatch-title" class="title-3">{{ msg('启动记录') }}</h2>
          <span class="caption-2">{{ scheduler.dispatch_enabled ? msg('自动执行已开启') : msg('自动执行已关闭') }} · {{ msg('{count} 条记录', { count: scheduler.dispatches.length }) }}</span>
        </div>
        <p class="caption-2 dashboard-note">
          {{ msg('这里只显示最近 10 条自动执行记录，共 {count} 条。', { count: scheduler.dispatches.length }) }}
        </p>
        <p v-if="scheduler.dispatches.length === 0" class="caption-2 dashboard-empty">{{ msg('暂无自动执行记录。') }}</p>
        <ul v-else class="dashboard-list dispatch-list">
          <li v-for="(dispatch, index) in visibleDispatches" :key="`${dispatch.scheduled_at}:${dispatch.task_id}:${index}`">
            <div class="run-line">
              <span class="diagnostic-state">{{ msg(dispatchStateLabels[dispatch.state]) }}</span>
              <span class="diagnostic-code">{{ msg(dispatchCodeLabels[dispatch.code]) }}</span>
              <span class="caption-2">{{ formatDate(dispatch.attempted_at) }}</span>
            </div>
            <dl class="entry-facts">
              <div>
                <dt>{{ msg('任务') }}</dt>
                <dd>
                  <RouterLink v-if="taskPath(dispatch.task_id)" :to="taskPath(dispatch.task_id)!" class="mono">{{ dispatch.task_id }}</RouterLink>
                  <span v-else-if="dispatch.task_id" class="mono">{{ dispatch.task_id }}</span>
                  <span v-else>{{ msg('任务未记录') }}</span>
                </dd>
              </div>
              <div>
                <dt>{{ msg('计划 / 虚拟') }}</dt>
                <dd>{{ formatDate(dispatch.scheduled_at) }} / {{ formatDate(dispatch.scheduled_virtual_at) }}</dd>
              </div>
              <div v-if="dispatch.run_id || dispatch.operation_id">
                <dt>{{ msg('结果') }}</dt>
                <dd class="diagnostic-links">
                  <RouterLink v-if="runPath(dispatch.run_id)" :to="runPath(dispatch.run_id)!" class="mono">{{ dispatch.run_id }}</RouterLink>
                  <span v-else-if="dispatch.run_id" class="mono">{{ dispatch.run_id }}</span>
                  <RouterLink v-if="operationPath(dispatch.operation_id)" :to="operationPath(dispatch.operation_id)!" class="mono">{{ dispatch.operation_id }}</RouterLink>
                  <span v-else-if="dispatch.operation_id" class="mono">{{ dispatch.operation_id }}</span>
                </dd>
              </div>
            </dl>
          </li>
        </ul>
        <p v-if="scheduler.dispatches.length > visibleDispatches.length" class="caption-2 dashboard-count-note">
          {{ msg('显示 {shown} / {total} 条启动记录。', { shown: visibleDispatches.length, total: scheduler.dispatches.length }) }}
        </p>
      </section>

      <section v-if="scheduler.failures.length" class="dashboard-section" aria-labelledby="dashboard-failure-title">
        <div class="section-heading">
          <h2 id="dashboard-failure-title" class="title-3">{{ msg('自动执行失败') }}</h2>
          <span class="caption-2">{{ msg('{count} 条记录', { count: scheduler.failures.length }) }}</span>
        </div>
        <p class="caption-2 dashboard-note">{{ msg('这里只显示最近 10 条失败记录，共 {count} 条。', { count: scheduler.failures.length }) }}</p>
        <ul class="dashboard-list failure-list">
          <li v-for="(failure, index) in visibleFailures" :key="`${failure.task_id ?? ''}:${failure.code}:${index}`">
            <div class="run-line">
              <span class="diagnostic-code">{{ failure.code || '—' }}</span>
              <span class="failure-name">{{ taskLabel(failure.task_id, failure.task_name) }}</span>
            </div>
            <dl class="entry-facts">
              <div v-if="failure.task_id">
                <dt>{{ msg('任务') }}</dt>
                <dd>
                  <RouterLink v-if="taskPath(failure.task_id)" :to="taskPath(failure.task_id)!" class="mono">{{ failure.task_id }}</RouterLink>
                  <span v-else class="mono">{{ failure.task_id }}</span>
                </dd>
              </div>
              <div><dt>{{ msg('错误') }}</dt><dd class="mono">{{ failure.error || msg('未记录') }}</dd></div>
            </dl>
          </li>
        </ul>
        <p v-if="scheduler.failures.length > visibleFailures.length" class="caption-2 dashboard-count-note">
          {{ msg('显示 {shown} / {total} 条失败记录。', { shown: visibleFailures.length, total: scheduler.failures.length }) }}
        </p>
      </section>
    </template>

    <section v-if="!hasContent && !refreshing" class="dashboard-section" aria-labelledby="dashboard-unavailable-title">
      <h2 id="dashboard-unavailable-title" class="title-3">{{ msg('仪表盘暂不可用') }}</h2>
      <p class="caption-2">{{ msg('暂时没有可显示的数据，请刷新重试。') }}</p>
      <div><button class="primary-button" type="button" :aria-label="msg('刷新仪表盘')" :title="msg('刷新仪表盘')" @click="refresh">{{ msg('刷新') }}</button></div>
    </section>
  </div>
</template>

<style scoped>
.dashboard-page {
  display: grid;
  gap: 20px;
  min-width: 0;
}
.dashboard-toolbar {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  min-width: 0;
}
.dashboard-heading {
  display: grid;
  gap: 4px;
  min-width: 0;
}
.dashboard-heading h1,
.dashboard-summary {
  margin: 0;
}
.dashboard-summary {
  color: #60646c;
  overflow-wrap: anywhere;
}
.dashboard-refresh {
  flex: 0 0 44px;
  width: 44px;
  height: 44px;
  margin-left: auto;
}
.dashboard-state {
  display: grid;
  gap: 8px;
  min-width: 0;
}
.dashboard-state p {
  margin: 0;
}
.dashboard-state .error {
  margin-bottom: 0;
}
.dashboard-section {
  display: grid;
  gap: 14px;
  min-width: 0;
  padding: 18px 20px;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: var(--surface);
  box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22);
}
.dashboard-section .section-heading {
  margin-bottom: 0;
}
.dashboard-note,
.dashboard-empty,
.dashboard-count-note {
  margin: 0;
  color: #60646c;
  overflow-wrap: anywhere;
}
.dashboard-count-note {
  padding-top: 4px;
}
.metric-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 16px 24px;
}
.metric-grid > div {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  min-width: 0;
  gap: 4px;
  padding: 12px 14px;
  border: 1px solid #edf0f7;
  border-radius: 10px;
  background: #fafbfe;
}
.metric-grid dd {
  font-size: 24px;
  line-height: 32px;
  font-weight: 600;
}
.status-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(112px, 1fr));
  gap: 12px 16px;
}
.status-grid > div {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  min-width: 0;
  gap: 2px;
  padding: 0;
  border: 0;
}
.status-grid dd {
  font-size: 20px;
  line-height: 28px;
  font-weight: 600;
}
.scheduler-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 16px;
  color: #60646c;
  overflow-wrap: anywhere;
}
.dashboard-list {
  display: grid;
  gap: 0;
  margin: 0;
  padding: 0;
  list-style: none;
}
.dashboard-list > li {
  display: grid;
  gap: 8px;
  min-width: 0;
  padding: 14px 0;
  border-top: 1px solid #eef0f3;
}
.dashboard-list > li:first-child {
  border-top: 0;
  padding-top: 0;
}
.run-line {
  display: flex;
  align-items: baseline;
  gap: 8px 12px;
  flex-wrap: wrap;
  min-width: 0;
}
.run-link,
.run-link:visited {
  color: #056451;
  text-decoration: underline;
  text-underline-offset: 2px;
  overflow-wrap: anywhere;
}
.run-status,
.run-flag,
.diagnostic-state {
  font-size: 14px;
  line-height: 20px;
  font-weight: 600;
}
.run-status {
  color: #51545b;
}
.run-flag {
  color: #a0263b;
}
.run-facts,
.entry-facts {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 20px;
  color: #60646c;
}
.run-facts > div,
.entry-facts > div {
  display: flex;
  gap: 6px;
  min-width: 0;
  padding: 0;
}
.run-facts dt,
.entry-facts dt {
  flex: 0 0 auto;
}
.run-facts dd,
.entry-facts dd {
  color: #202124;
}
.entry-title {
  display: flex;
  align-items: baseline;
  gap: 8px 12px;
  flex-wrap: wrap;
  min-width: 0;
}
.entry-name {
  min-width: 0;
  color: #202124;
  font-weight: 500;
  overflow-wrap: anywhere;
}
a.entry-name {
  color: #056451;
  text-decoration: underline;
  text-underline-offset: 2px;
}
.entry-id {
  color: #60646c;
  font-size: 12px;
  line-height: 16px;
  overflow-wrap: anywhere;
}
.diagnostic-state {
  color: #056451;
}
.diagnostic-code {
  color: #202124;
  font-weight: 500;
  overflow-wrap: anywhere;
}
.diagnostic-links {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 12px;
}
.failure-name {
  min-width: 0;
  overflow-wrap: anywhere;
}
.dashboard-section .primary-button {
  min-width: 128px;
}
@media (max-width: 760px) {
  .dashboard-page {
    gap: 24px;
  }
  .dashboard-toolbar {
    align-items: center;
  }
  .metric-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .metric-grid > div:first-child {
    grid-column: 1 / -1;
  }
  .status-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
@media (max-width: 420px) {
  .dashboard-heading h1 {
    font-size: 18px;
    line-height: 28px;
  }
  .run-facts,
  .entry-facts {
    display: grid;
    gap: 4px;
  }
}
</style>
