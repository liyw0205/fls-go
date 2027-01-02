<script setup lang="ts">
import { locale, msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Info, ChevronLeft, ChevronRight, Download, ExternalLink, RefreshCw, ScrollText, X } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import RunHistoryFilters from '../components/RunHistoryFilters.vue'
import LogDialog from '../components/LogDialog.vue'
import { useDialogLayer } from '../components/dialog-focus'
import { ApiError } from '../api'
import { listRunHistory, parseRunHistorySearch, runHistoryExportURL, type RunHistoryQuery } from '../run-history'
import { peekCache, putCache } from '../page-cache'
import { hasRunLog, type Run, type RunPage, runMessage, runSourceLabels, runStatusLabels } from '../runs'
import { useSessionStore } from '../session'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const result = ref<RunPage | null>(null)
const query = ref<RunHistoryQuery>({ q: '', taskId: '', status: '', source: '', slotReleased: '', page: 1, pageSize: 20 })
const loading = ref(false)
const error = ref('')
const invalidFilter = ref(false)
const logRun = ref<Run | null>(null)
const detailRun = ref<Run | null>(null)
const detailDialog = useDialogLayer(() => { detailRun.value = null })
let controller: AbortController | null = null
let generation = 0

const dateFormatter = computed(() => new Intl.DateTimeFormat(locale.value, { dateStyle: 'medium', timeStyle: 'medium', hour12: false }))
const durationFormatter = computed(() => new Intl.NumberFormat(locale.value, { maximumFractionDigits: 3 }))

const totalPages = computed(() => result.value ? Math.max(1, Math.ceil(result.value.total / result.value.page_size)) : 1)
const filtered = computed(() => Boolean(query.value.q || query.value.taskId || query.value.status || query.value.source || query.value.slotReleased))
const empty = computed(() => !loading.value && !error.value && result.value !== null && result.value.items.length === 0)
const exportURL = computed(() => invalidFilter.value ? '' : runHistoryExportURL(query.value))

function captureScope() {
  const value = session.session
  return session.instanceId && value ? { instanceId: session.instanceId, subject: value.subject, session: value } : null
}

type HistoryScope = NonNullable<ReturnType<typeof captureScope>>

function isScopeCurrent(scope: HistoryScope, epoch: number, signal: AbortSignal): boolean {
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
}

function routeFor(value: RunHistoryQuery) {
  const next: Record<string, string> = {}
  if (value.q) next.q = value.q
  if (value.taskId) next.task_id = value.taskId
  if (value.status) next.status = value.status
  if (value.source) next.source = value.source
  if (value.slotReleased) next.slot_released = value.slotReleased
  if (value.page > 1) next.page = String(value.page)
  if (value.pageSize !== 20) next.page_size = String(value.pageSize)
  return { name: 'runs', query: next }
}

function applyQuery(value: RunHistoryQuery) {
  const next = routeFor(value)
  if (router.resolve(next).fullPath === route.fullPath) { void refresh(); return }
  void router.push(next)
}

function clearFilters() {
  applyQuery({ ...query.value, q: '', taskId: '', status: '', source: '', slotReleased: '', page: 1 })
}

function clearInvalidFilters() {
  void router.replace({ name: 'runs' })
}

function formatDate(value: string | null): string {
  return value === null ? msg('未记录') : dateFormatter.value.format(new Date(value))
}

function formatDuration(value: number | null): string {
  return value === null ? msg('未记录') : msg('{duration} 秒', { duration: durationFormatter.value.format(value) })
}

function formatExitCode(value: number | null): string {
  return value === null ? msg('未记录') : String(value)
}

async function refresh() {
  stop()
  error.value = ''
  if (invalidFilter.value) return
  const scope = captureScope()
  if (!scope) return
  const epoch = generation
  const currentQuery = { ...query.value }
  const currentController = new AbortController()
  controller = currentController
  const signal = currentController.signal
  const cacheKey = 'runs:' + JSON.stringify(currentQuery)
  const scopedKey = `${cacheKey}:${scope.instanceId}:${scope.subject}`
  const cached = peekCache<Awaited<ReturnType<typeof listRunHistory>>>(scopedKey)
  if (cached && !result.value) result.value = cached
  loading.value = result.value === null
  try {
    const page = await listRunHistory(currentQuery, signal)
    putCache(scopedKey, page)
    if (!isScopeCurrent(scope, epoch, signal)) return
    const lastPage = Math.max(1, Math.ceil(page.total / page.page_size))
    if (currentQuery.page > lastPage) {
      loading.value = false
      result.value = null
      await router.replace(routeFor({ ...currentQuery, page: lastPage }))
      return
    }
    result.value = page
    loading.value = false
  } catch (cause) {
    if (!isScopeCurrent(scope, epoch, signal) || cause instanceof ApiError && cause.kind === 'cancelled') return
    error.value = cause instanceof ApiError ? cause.message : '无法加载运行记录，请稍后重试。'
    result.value = null
    loading.value = false
  }
}

function loadRoute() {
  stop()
  result.value = null
  try {
    const parsed = parseRunHistorySearch(new URL(route.fullPath, 'http://panel.invalid').search)
    const hit = session.instanceId && session.session ? peekCache<NonNullable<typeof result.value>>(`runs:${JSON.stringify(parsed)}:${session.instanceId}:${session.session.subject}`) : undefined
    if (hit) { result.value = hit; loading.value = false }
  } catch { /* handled below */ }
  error.value = ''
  invalidFilter.value = false
  try {
    query.value = parseRunHistorySearch(new URL(route.fullPath, 'http://panel.invalid').search)
  } catch {
    query.value = { q: '', taskId: '', status: '', source: '', slotReleased: '', page: 1, pageSize: 20 }
    invalidFilter.value = true
    return
  }
  void refresh()
}

watch(() => route.fullPath, loadRoute, { immediate: true })
watch([() => session.instanceId, () => session.session], () => {
  stop()
  result.value = null
  error.value = ''
  if (session.authenticated) loadRoute()
}, { flush: 'sync' })
onBeforeUnmount(() => {
  stop()
  result.value = null
})

defineExpose({ refresh })
</script>

<template>
  <section class="runs-page" aria-labelledby="runs-title" :aria-busy="loading">
    <div class="section-heading">
      <h1 id="runs-title" class="heading-6">{{ msg('运行记录') }}</h1>
      <div class="heading-actions">
        <button class="icon-button" type="button" :aria-label="msg('刷新运行记录')" :title="msg('刷新运行记录')" :disabled="loading || invalidFilter" @click="refresh"><RefreshCw :size="20" aria-hidden="true" /></button>
        <a v-if="!invalidFilter" class="export-link button-sm" :href="exportURL" :aria-label="msg('导出 CSV')" :title="msg('导出 CSV')"><Download :size="20" aria-hidden="true" />{{ msg('导出 CSV') }}</a>
      </div>
    </div>

    <div v-if="invalidFilter" class="invalid-state">
      <p class="error body-6" role="alert">{{ msg('筛选条件无效，请清除筛选后重试。') }}</p>
      <button type="button" class="button-sm" @click="clearInvalidFilters">{{ msg('清除筛选') }}</button>
    </div>
    <template v-else>
      <RunHistoryFilters :model-value="query" @update:model-value="applyQuery" />
      <p v-if="loading" class="loading-state body-6" role="status">{{ msg('正在加载运行记录') }}</p>
      <div v-else-if="error" class="read-error" role="alert">
        <p class="error body-6">{{ msg(error) }}</p>
        <button type="button" class="button-sm" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />{{ msg('重试') }}</button>
      </div>
      <template v-else-if="result">
        <p v-if="result.total" class="list-summary body-6" role="status">{{ msg('共 {count} 项，第 {page} / {total} 页', { count: result.total, page: result.page, total: totalPages }) }}</p>
        <div v-if="empty" class="empty-state" role="status">
          <p class="title-3">{{ filtered ? msg('没有匹配的运行记录') : msg('暂无运行记录') }}</p>
          <button v-if="filtered" type="button" class="button-sm" @click="clearFilters">{{ msg('清除筛选') }}</button>
        </div>
        <ul v-else class="run-list" :aria-label="msg('运行记录列表')">
          <li v-for="run in result.items" :key="run.id" class="run-row">
            <div class="run-main">
              <div class="run-title-line">
                <h2 class="title-3">{{ run.task_name }}</h2>
                <span class="run-status body-6" :data-status="run.status">{{ msg(runStatusLabels[run.status]) }}</span>
                <span class="run-source body-6">{{ msg(runSourceLabels[run.source]) }}</span>
                <span class="run-duration body-6">{{ msg('时长') }} {{ formatDuration(run.duration_seconds) }}</span>
              </div>
              <dl class="run-meta">
                <div><dt>{{ msg('任务') }}</dt><dd><RouterLink v-if="run.task_id" :to="`/tasks/${run.task_id}/edit`" class="task-link mono">{{ run.task_id }}</RouterLink><span v-else>{{ msg('任务已删除') }}</span></dd></div>
                <div><dt>{{ msg('程序退出码') }}</dt><dd>{{ formatExitCode(run.return_code) }}</dd></div>
                <div><dt>{{ msg('开始时间') }}</dt><dd><time v-if="run.start_at" :datetime="run.start_at">{{ formatDate(run.start_at) }}</time><span v-else>{{ msg('未记录') }}</span></dd></div>
              </dl>
              <p v-if="run.retry_of || run.retry_run_id" class="retry-relation body-6"><span v-if="run.retry_of">{{ msg('重试来源') }} <b class="mono">{{ run.retry_of }}</b></span><span v-if="run.retry_run_id">{{ msg('重试运行') }} <b class="mono">{{ run.retry_run_id }}</b></span></p>
              <p v-if="run.message" class="run-message body-6">{{ runMessage(run) }}</p>
            </div>
            <div class="run-actions run-action-bar">
              <button type="button" class="icon-button run-act-btn" :aria-label="msg('查看运行 {id} 的详情', { id: run.id })" :title="msg('详情')" @click="detailRun = run"><Info :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('详情') }}</span></button>
              <button v-if="hasRunLog(run)" type="button" class="icon-button run-act-btn" :aria-label="msg('查看运行 {id} 的日志', { id: run.id })" :title="msg('查看日志')" @click="logRun = run"><ScrollText :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('查看日志') }}</span></button>
              <a v-if="hasRunLog(run)" class="icon-button run-act-btn" :href="`/api/v1/logs/${run.log_id}/download`" :aria-label="msg('下载运行 {id} 的日志', { id: run.id })" :title="msg('下载日志')"><Download :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('下载日志') }}</span></a>
            </div>
          </li>
        </ul>
        <nav class="pagination" :aria-label="msg('运行记录分页')">
          <button type="button" class="button-sm" :disabled="query.page <= 1" @click="applyQuery({ ...query, page: query.page - 1 })"><ChevronLeft :size="18" aria-hidden="true" />{{ msg('上一页') }}</button>
          <span class="body-6">{{ query.page }} / {{ totalPages }}</span>
          <button type="button" class="button-sm" :disabled="query.page >= totalPages" @click="applyQuery({ ...query, page: query.page + 1 })">{{ msg('下一页') }}<ChevronRight :size="18" aria-hidden="true" /></button>
        </nav>
      </template>
    </template>
    <div v-if="detailRun" class="dialog-overlay" @click.self="detailRun = null">
      <section :ref="detailDialog.dialog" class="dialog-card" role="dialog" aria-modal="true" aria-labelledby="run-detail-dialog-title" @keydown="detailDialog.keydown">
        <header class="dialog-heading">
          <div>
            <p class="dialog-kicker">{{ msg('运行详情') }}</p>
            <h2 id="run-detail-dialog-title" class="title-2">{{ detailRun.task_name }}</h2>
          </div>
          <button class="icon-button" type="button" :aria-label="msg('关闭运行详情')" :title="msg('关闭运行详情')" @click="detailRun = null"><X :size="18" aria-hidden="true" /></button>
        </header>
        <div class="dialog-body">
          <dl class="run-detail-list">
            <div><dt>{{ msg('运行编号') }}</dt><dd class="mono">{{ detailRun.id }}</dd></div>
            <div><dt>{{ msg('任务命令') }}</dt><dd><pre class="mono run-command-text">{{ detailRun.command }}</pre></dd></div>
            <div><dt>{{ msg('来源') }}</dt><dd>{{ msg(runSourceLabels[detailRun.source]) }}</dd></div>
            <div><dt>{{ msg('程序退出码') }}</dt><dd>{{ formatExitCode(detailRun.return_code) }}</dd></div>
            <div><dt>{{ msg('开始时间') }}</dt><dd>{{ formatDate(detailRun.start_at) }}</dd></div>
            <div><dt>{{ msg('结束时间') }}</dt><dd>{{ formatDate(detailRun.end_at) }}</dd></div>
            <div><dt>{{ msg('时长') }}</dt><dd>{{ formatDuration(detailRun.duration_seconds) }}</dd></div>
            <div v-if="detailRun.retry_of"><dt>{{ msg('重试来源') }}</dt><dd class="mono">{{ detailRun.retry_of }}</dd></div>
            <div v-if="detailRun.retry_run_id"><dt>{{ msg('重试运行') }}</dt><dd class="mono">{{ detailRun.retry_run_id }}</dd></div>
          </dl>
          <p v-if="detailRun.message" class="body-6">{{ runMessage(detailRun) }}</p>
        </div>
        <div class="dialog-actions">
          <RouterLink class="button-sm" :to="{ name: 'run', params: { id: detailRun.id }, query: { return: route.fullPath } }"><ExternalLink :size="16" aria-hidden="true" />{{ msg('打开运行详情页') }}</RouterLink>
          <span class="spacer"></span>
          <button class="button-sm" type="button" @click="detailRun = null">{{ msg('关闭') }}</button>
        </div>
      </section>
    </div>
    <LogDialog v-if="logRun" :log-id="logRun.log_id ?? ''" :title="logRun.task_name" :live="!logRun.slot_released && ['queued', 'retry_wait', 'delaying', 'starting', 'running'].includes(logRun.status)" @close="logRun = null" />
  </section>
</template>

<style scoped>
.run-action-bar { display: inline-flex; align-items: center; flex-wrap: nowrap; gap: 4px; padding: 4px; border: 1px solid var(--line); border-radius: 11px; background: var(--surface); }
.run-action-bar .run-act-btn { width: 36px; min-width: 36px; height: 36px; min-height: 36px; padding: 7px; border-radius: 8px; display: inline-flex; align-items: center; justify-content: center; color: var(--ink-soft); text-decoration: none; }
.run-action-bar .run-act-btn:hover { background: var(--primary-wash); color: var(--primary); }
.runs-page { min-width: 0; }
.heading-actions { display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 12px; }
.export-link, .log-link { display: inline-flex; align-items: center; justify-content: center; gap: 8px; min-height: 44px; padding: 8px 12px; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; color: #202124; text-decoration: none; font-size: 14px; line-height: 20px; font-weight: 600; }
.export-link:hover, .log-link:hover { background: #ecedf0; }
.export-link:active, .log-link:active { transform: translateY(1px); }
.invalid-state, .read-error { display: grid; justify-items: start; gap: 12px; padding: 16px; border: 1px solid #e6c3c9; border-radius: 4px; background: #fff7f8; }
.invalid-state .error, .read-error .error { margin: 0; }
.loading-state { color: #60646c; margin: 0 0 24px; }
.list-summary { margin: 0 0 12px; color: #60646c; }
.empty-state { display: grid; justify-items: start; gap: 12px; padding: 32px 0; border-top: 1px solid #dfe2e7; }
.empty-state p { margin: 0; }
.run-list { list-style: none; margin: 0; padding: 0; border-top: 1px solid #dfe2e7; }
.run-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 16px; align-items: start; padding: 20px 0; border-bottom: 1px solid #dfe2e7; }
.run-main { min-width: 0; display: grid; gap: 10px; }
.run-actions { display: flex; align-items: flex-start; min-width: 0; }
.run-title-line { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.run-title-line h2 { margin: 0; min-width: 0; overflow-wrap: anywhere; }
.run-status { padding: 2px 8px; border-radius: 4px; background: #ecedf0; color: #51545b; font-weight: 500; white-space: nowrap; }
.run-status[data-status="success"] { background: #eaf5ef; color: #056451; }
.run-status[data-status="failed"], .run-status[data-status="timeout"], .run-status[data-status="start_failed"] { background: #fff0f2; color: #9d2938; }
.run-status[data-status="running"], .run-status[data-status="starting"], .run-status[data-status="delaying"], .run-status[data-status="retry_wait"], .run-status[data-status="queued"] { background: #edf4ff; color: #28558a; }
.run-source { padding: 2px 8px; border: 1px solid #dfe2e7; border-radius: 4px; color: #60646c; white-space: nowrap; }
.run-duration { padding: 2px 8px; border: 1px solid #dfe2e7; border-radius: 4px; color: #60646c; white-space: nowrap; }
.run-detail-list { display: grid; gap: 8px; margin: 0; }
.run-detail-list > div { display: grid; grid-template-columns: 96px minmax(0, 1fr); gap: 12px; padding: 0; }
.run-detail-list dt { white-space: nowrap; }
.run-detail-list dd { min-width: 0; margin: 0; overflow-wrap: anywhere; }
.run-command-text { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; font-size: 12px; line-height: 18px; }
.run-command { margin: 0; max-height: 88px; padding: 8px 12px; overflow: auto; overflow-wrap: anywhere; white-space: pre-wrap; border-radius: 4px; background: #f1f3f5; color: #30343a; }
.run-meta { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px 20px; }
.run-meta > div { display: grid; grid-template-columns: minmax(0, 1fr); min-width: 0; gap: 2px; padding: 0; }
.run-meta dt { white-space: nowrap; }
.run-meta dd { min-width: 0; overflow-wrap: anywhere; }
.run-id { grid-column: span 2; }
.run-detail-link { color: #056451; text-decoration: underline; text-decoration-color: #a9cec5; text-underline-offset: 3px; }
.task-link { color: #056451; overflow-wrap: anywhere; }
.retry-relation { display: flex; flex-wrap: wrap; gap: 4px 16px; margin: 0; color: #60646c; }
.retry-relation b { color: #30343a; font-weight: 500; overflow-wrap: anywhere; }
.run-message { margin: 0; color: #51545b; overflow-wrap: anywhere; white-space: pre-wrap; }
.pagination { display: flex; flex-wrap: wrap; align-items: center; justify-content: center; gap: 16px; margin-top: 24px; }
@media (max-width: 720px) {
  .run-row { grid-template-columns: minmax(0, 1fr); }
  .run-actions { width: 100%; }
  .run-meta { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .run-id { grid-column: span 2; }
}
@media (max-width: 560px) {
  .section-heading { align-items: flex-start; }
  .heading-actions { gap: 4px; }
  .export-link { padding-inline: 8px; }
  .run-meta { grid-template-columns: minmax(0, 1fr); }
  .run-id { grid-column: 1; }
}
</style>
