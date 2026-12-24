<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Download, RefreshCw } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import RunHistoryFilters from '../components/RunHistoryFilters.vue'
import SectionTabs from '../components/SectionTabs.vue'
import { ApiError } from '../api'
import { listRunHistory, parseRunHistorySearch, runHistoryExportURL, type RunHistoryQuery } from '../run-history'
import { peekCache, putCache } from '../page-cache'
import { hasRunLog, type RunPage, type RunSource, type RunStatus } from '../runs'
import { useSessionStore } from '../session'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const result = ref<RunPage | null>(null)
const query = ref<RunHistoryQuery>({ q: '', taskId: '', status: '', source: '', slotReleased: '', page: 1, pageSize: 20 })
const loading = ref(false)
const error = ref('')
const invalidFilter = ref(false)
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
const sourceLabels: Record<RunSource, string> = { manual: '手动', cron: '定时', retry: '重试', debug: '调试' }
const dateFormatter = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'medium', hour12: false })
const durationFormatter = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 3 })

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
  return value === null ? '未记录' : dateFormatter.format(new Date(value))
}

function formatDuration(value: number | null): string {
  return value === null ? '未记录' : `${durationFormatter.format(value)} 秒`
}

function formatExitCode(value: number | null): string {
  return value === null ? '未记录' : String(value)
}

async function refresh() {
  stop()
  result.value = null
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
  const cached = peekCache<Awaited<ReturnType<typeof listRunHistory>>>(cacheKey)
  if (cached && !result.value) result.value = cached
  loading.value = result.value === null
  try {
    const page = await listRunHistory(currentQuery, signal)
    putCache(cacheKey, page)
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
      <h1 id="runs-title" class="heading-6">运行记录</h1>
      <div class="heading-actions">
        <button class="icon-button" type="button" aria-label="刷新运行记录" title="刷新运行记录" :disabled="loading || invalidFilter" @click="refresh"><RefreshCw :size="20" aria-hidden="true" /></button>
        <a v-if="!invalidFilter" class="export-link button-sm" :href="exportURL" aria-label="导出 CSV" title="导出 CSV"><Download :size="20" aria-hidden="true" />导出 CSV</a>
      </div>
    </div>

    <SectionTabs section="automation" />

    <div v-if="invalidFilter" class="invalid-state">
      <p class="error body-6" role="alert">筛选条件无效，请清除筛选后重试。</p>
      <button type="button" class="button-sm" @click="clearInvalidFilters">清除筛选</button>
    </div>
    <template v-else>
      <RunHistoryFilters :model-value="query" @update:model-value="applyQuery" />
      <p v-if="loading" class="loading-state body-6" role="status">正在加载运行记录</p>
      <div v-else-if="error" class="read-error" role="alert">
        <p class="error body-6">{{ error }}</p>
        <button type="button" class="button-sm" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />重试</button>
      </div>
      <template v-else-if="result">
        <p v-if="result.total" class="list-summary body-6" role="status">共 {{ result.total }} 项，第 {{ result.page }} / {{ totalPages }} 页</p>
        <div v-if="empty" class="empty-state" role="status">
          <p class="title-3">{{ filtered ? '没有匹配的运行记录' : '暂无运行记录' }}</p>
          <button v-if="filtered" type="button" class="button-sm" @click="clearFilters">清除筛选</button>
        </div>
        <ul v-else class="run-list" aria-label="运行记录列表">
          <li v-for="run in result.items" :key="run.id" class="run-row">
            <div class="run-main">
              <div class="run-title-line">
                <h2 class="title-3">{{ run.task_name }}</h2>
                <span class="run-status body-6" :data-status="run.status">{{ statusLabels[run.status] }}</span>
                <span class="run-source body-6">{{ sourceLabels[run.source] }}</span>
              </div>
              <p class="run-command mono body-6" :title="run.command">{{ run.command }}</p>
              <dl class="run-meta">
                <div class="run-id"><dt>运行编号</dt><dd><RouterLink :to="{ name: 'run', params: { id: run.id }, query: { return: route.fullPath } }" class="run-detail-link mono" :aria-label="`查看运行 ${run.id} 的详情`">{{ run.id }}</RouterLink></dd></div>
                <div><dt>任务</dt><dd><RouterLink v-if="run.task_id" :to="`/tasks/${run.task_id}/edit`" class="task-link mono">{{ run.task_id }}</RouterLink><span v-else>任务已删除</span></dd></div>
                <div><dt>来源</dt><dd>{{ sourceLabels[run.source] }}</dd></div>
                <div><dt>程序退出码</dt><dd>{{ formatExitCode(run.return_code) }}</dd></div>
                <div><dt>开始时间</dt><dd><time v-if="run.start_at" :datetime="run.start_at">{{ formatDate(run.start_at) }}</time><span v-else>未记录</span></dd></div>
                <div><dt>结束时间</dt><dd><time v-if="run.end_at" :datetime="run.end_at">{{ formatDate(run.end_at) }}</time><span v-else>未记录</span></dd></div>
                <div><dt>时长</dt><dd>{{ formatDuration(run.duration_seconds) }}</dd></div>
              </dl>
              <p v-if="run.retry_of || run.retry_run_id" class="retry-relation body-6"><span v-if="run.retry_of">重试来源 <b class="mono">{{ run.retry_of }}</b></span><span v-if="run.retry_run_id">重试运行 <b class="mono">{{ run.retry_run_id }}</b></span></p>
              <p v-if="run.message" class="run-message body-6">{{ run.message }}</p>
            </div>
            <div class="run-actions">
              <a v-if="hasRunLog(run)" class="log-link button-sm" :href="`/api/v1/logs/${run.log_id}/download`" :aria-label="`下载运行 ${run.id} 的日志`" title="下载运行日志"><Download :size="18" aria-hidden="true" />下载日志</a>
            </div>
          </li>
        </ul>
        <nav class="pagination" aria-label="运行记录分页">
          <button type="button" class="button-sm" :disabled="query.page <= 1" @click="applyQuery({ ...query, page: query.page - 1 })"><ChevronLeft :size="18" aria-hidden="true" />上一页</button>
          <span class="body-6">{{ query.page }} / {{ totalPages }}</span>
          <button type="button" class="button-sm" :disabled="query.page >= totalPages" @click="applyQuery({ ...query, page: query.page + 1 })">下一页<ChevronRight :size="18" aria-hidden="true" /></button>
        </nav>
      </template>
    </template>
  </section>
</template>

<style scoped>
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
