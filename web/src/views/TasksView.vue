<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Pencil, Pin, Plus, RefreshCw } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import TaskFilters from '../components/TaskFilters.vue'
import { ApiError } from '../api'
import { listTasks, type TaskPage, type TaskQuery } from '../models'
import { listReferences, saveReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const result = ref<TaskPage | null>(null)
const loading = ref(false)
const error = ref('')
const storageError = ref('')
const request = ref<StoredReference | null>(null)
let controller: AbortController | null = null
let generation = 0

const scope = computed(() => session.instanceId && session.session ? { instanceId: session.instanceId, subject: session.session.subject } : null)

function queryFromRoute(): TaskQuery {
  const q = typeof route.query.q === 'string' ? route.query.q : ''
  const enabled = route.query.enabled === 'true' || route.query.enabled === 'false' ? route.query.enabled : ''
  const pageRaw = typeof route.query.page === 'string' && /^\d{1,7}$/.test(route.query.page) ? Number(route.query.page) : 1
  return { q: q.slice(0, 201), enabled, page: pageRaw >= 1 && pageRaw <= 1000000 ? pageRaw : 1, pageSize: 20 }
}
const query = ref<TaskQuery>({ q: '', enabled: '', page: 1, pageSize: 20 })
const totalPages = computed(() => result.value ? Math.max(1, Math.ceil(result.value.total / result.value.page_size)) : 1)
const empty = computed(() => !loading.value && !error.value && result.value !== null && result.value.items.length === 0)
const filtered = computed(() => Boolean(query.value.q) || Boolean(query.value.enabled))
const canGoBack = computed(() => query.value.page > 1)

function routeFor(value: TaskQuery) {
  const next: Record<string, string> = {}
  if (value.q) next.q = value.q
  if (value.enabled) next.enabled = value.enabled
  if (value.page > 1) next.page = String(value.page)
  return { name: 'tasks', query: next }
}

function applyQuery(value: TaskQuery) {
  query.value = value
  const next = routeFor(value)
  if (router.resolve(next).fullPath === route.fullPath) { void refresh(); return }
  void router.replace(next)
}

function safeMessage(cause: unknown): string {
  return cause instanceof ApiError ? cause.message : '无法读取任务列表，请稍后重试。'
}

function stop() {
  generation++
  controller?.abort()
  controller = null
  loading.value = false
}

async function refresh() {
  stop()
  const epoch = generation
  controller = new AbortController()
  const signal = controller.signal
  request.value = null
  storageError.value = ''
  error.value = ''
  loading.value = true
  try {
    const page = await listTasks(query.value, signal)
    if (epoch !== generation || signal.aborted) return
    result.value = page
    if (page.items.length === 0 && page.total > 0 && query.value.page > 1) {
      const last = Math.max(1, Math.ceil(page.total / page.page_size))
      if (query.value.page <= last) throw new ApiError('read_error')
      applyQuery({ ...query.value, page: last })
      return
    }
  } catch (cause) {
    if (epoch !== generation || signal.aborted) return
    error.value = safeMessage(cause)
    if (cause instanceof ApiError && cause.kind === 'unknown' && cause.reference) {
      request.value = { ...cause.reference, target: 'operations.by_request', status: 'unknown' }
      const current = scope.value
      if (!current) return
      try { saveReference(current.instanceId, current.subject, request.value) }
      catch { storageError.value = '无法保存原请求记录，仍可使用下方请求 ID 查询。' }
    }
  } finally {
    if (epoch === generation) loading.value = false
  }
}

function resumeOperation() {
  const value = request.value
  const current = scope.value
  if (!value || !current) return
  storageError.value = ''
  try {
    const existing = listReferences(current.instanceId, current.subject).some(item => item.request_id === value.request_id)
    if (!existing) saveReference(current.instanceId, current.subject, value)
  } catch { storageError.value = '无法保存原请求记录，仍可使用下方请求 ID 查询。' }
  void router.push({ name: 'operations', query: { request_id: value.request_id } })
}

function formatDate(value: string | null): string {
  if (!value) return '从未运行'
  const parsed = Date.parse(value)
  return Number.isFinite(parsed) ? new Date(parsed).toLocaleString('zh-CN', { hour12: false }) : '时间无效'
}

function foreground(event: Event) {
  if (event instanceof PageTransitionEvent && event.persisted || document.visibilityState === 'visible') void refresh()
}

watch(() => route.fullPath, () => {
  query.value = queryFromRoute()
  void refresh()
}, { immediate: true })
watch([() => session.instanceId, () => session.session], () => {
  stop()
  result.value = null
  request.value = null
  if (session.authenticated) void refresh()
})
onMounted(() => {
  document.addEventListener('visibilitychange', foreground)
  window.addEventListener('pageshow', foreground)
  if (!result.value && !loading.value && !error.value) void refresh()
})
onActivated(() => { void refresh() })
onBeforeUnmount(() => {
  stop()
  result.value = null
  request.value = null
  document.removeEventListener('visibilitychange', foreground)
  window.removeEventListener('pageshow', foreground)
})
defineExpose({ refresh })
</script>

<template>
  <section class="tasks-page" aria-labelledby="tasks-title" :aria-busy="loading">
    <div class="section-heading">
      <h1 id="tasks-title" class="heading-6">任务</h1>
      <div class="heading-actions">
        <button class="icon-button" type="button" title="刷新任务" aria-label="刷新任务" :disabled="loading" @click="refresh"><RefreshCw :size="20" aria-hidden="true" /></button>
        <RouterLink to="/tasks/new" class="primary-action button-sm"><Plus :size="18" aria-hidden="true" />新建任务</RouterLink>
      </div>
    </div>
    <TaskFilters :model-value="query" @update:model-value="applyQuery" />
    <p v-if="loading" class="loading-state body-6" role="status">正在读取任务</p>
    <div v-else-if="error" class="read-error" role="alert">
      <p class="error body-6">{{ error }}</p>
      <p v-if="storageError" class="error body-6">{{ storageError }}</p>
      <div class="error-actions">
        <button type="button" class="button-sm" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />重试</button>
        <button v-if="request" type="button" class="button-sm" @click="resumeOperation">查询原请求</button>
      </div>
      <p v-if="request" class="request-id body-6 mono">{{ request.request_id }}</p>
    </div>
    <template v-else-if="result">
      <p v-if="result.total" class="list-summary body-6" role="status">共 {{ result.total }} 项，第 {{ result.page }} / {{ totalPages }} 页</p>
      <div v-if="empty" class="empty-state">
        <p class="title-3">{{ filtered ? '没有符合条件的任务' : '还没有任务' }}</p>
        <RouterLink v-if="!filtered" to="/tasks/new" class="primary-action button-sm"><Plus :size="18" aria-hidden="true" />新建任务</RouterLink>
        <button v-else type="button" class="button-sm" @click="applyQuery({ ...query, q: '', enabled: '', page: 1 })">清除筛选</button>
      </div>
      <ul v-else class="task-list" aria-label="任务列表">
        <li v-for="task in result.items" :key="task.id" class="task-row">
          <div class="task-main">
            <div class="task-title-line">
              <Pin v-if="task.pinned" :size="16" aria-label="已置顶" title="已置顶" />
              <h2 class="title-3">{{ task.name }}</h2>
              <span class="task-status body-6" :data-enabled="task.enabled">{{ task.enabled ? '已启用' : '已停用' }}</span>
            </div>
            <p v-if="task.remark" class="task-remark body-6">{{ task.remark }}</p>
            <p class="task-command mono body-6" :title="task.command">{{ task.command }}</p>
            <dl class="task-meta">
              <div><dt>配置</dt><dd class="mono">{{ task.config_path ?? '未设置' }}</dd></div>
              <div><dt>修订</dt><dd>{{ task.revision }}</dd></div>
              <div><dt>运行次数</dt><dd>{{ task.run_count }}</dd></div>
              <div><dt>最近运行</dt><dd>{{ formatDate(task.last_run_at) }}</dd></div>
            </dl>
            <p class="task-id body-6 mono">{{ task.id }}</p>
          </div>
          <RouterLink :to="`/tasks/${task.id}/edit`" class="edit-link button-sm" :aria-label="`编辑任务 ${task.name}`" :title="`编辑 ${task.name}`"><Pencil :size="18" aria-hidden="true" />编辑</RouterLink>
        </li>
      </ul>
      <nav class="pagination" aria-label="任务分页">
        <button type="button" class="button-sm" :disabled="!canGoBack" @click="applyQuery({ ...query, page: query.page - 1 })"><ChevronLeft :size="18" aria-hidden="true" />上一页</button>
        <span class="body-6">{{ query.page }} / {{ totalPages }}</span>
        <button type="button" class="button-sm" :disabled="query.page >= totalPages" @click="applyQuery({ ...query, page: query.page + 1 })">下一页<ChevronRight :size="18" aria-hidden="true" /></button>
      </nav>
    </template>
  </section>
</template>

<style scoped>
.tasks-page { min-width: 0; }
.heading-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; }
.primary-action { display: inline-flex; align-items: center; justify-content: center; gap: 8px; min-height: 44px; padding: 8px 12px; border: 1px solid #057a65; border-radius: 4px; background: #057a65; color: #fff; font-size: 14px; line-height: 20px; font-weight: 600; text-decoration: none; }
.primary-action:hover { background: #056451; }
.primary-action:active { transform: translateY(1px); }
.loading-state { color: #60646c; margin: 0 0 24px; }
.read-error { display: grid; gap: 12px; align-items: start; padding: 16px; border: 1px solid #e6c3c9; border-radius: 4px; background: #fff7f8; }
.read-error .error { margin: 0; }
.error-actions { display: flex; flex-wrap: wrap; gap: 12px; }
.request-id { margin: 0; overflow-wrap: anywhere; color: #60646c; }
.list-summary { margin: 0 0 12px; color: #60646c; }
.empty-state { display: grid; justify-items: start; gap: 12px; padding: 32px 0; border-top: 1px solid #dfe2e7; }
.empty-state p { margin: 0; }
.empty-state p + p { color: #60646c; }
.task-list { list-style: none; margin: 0; padding: 0; border-top: 1px solid #dfe2e7; }
.task-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 16px; align-items: start; padding: 20px 0; border-bottom: 1px solid #dfe2e7; }
.task-main { min-width: 0; display: grid; gap: 8px; }
.task-title-line { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.task-title-line svg { color: #057a65; flex-shrink: 0; }
.task-title-line h2 { margin: 0; min-width: 0; overflow-wrap: anywhere; }
.task-status { padding: 2px 8px; border-radius: 4px; background: #ecedf0; color: #51545b; font-weight: 500; white-space: nowrap; }
.task-status[data-enabled="true"] { background: #eaf5ef; color: #056451; }
.task-remark { margin: 0; color: #51545b; overflow-wrap: anywhere; white-space: pre-wrap; }
.task-command { margin: 0; max-width: 100%; padding: 8px 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; background: #f1f3f5; border-radius: 4px; color: #30343a; }
.task-meta { display: flex; flex-wrap: wrap; gap: 8px 24px; }
.task-meta > div { display: flex; min-width: 0; gap: 8px; padding: 0; }
.task-meta dt { white-space: nowrap; }
.task-meta dd { min-width: 0; overflow-wrap: anywhere; }
.task-id { margin: 0; color: #60646c; overflow-wrap: anywhere; }
.edit-link { display: inline-flex; align-items: center; justify-content: center; gap: 8px; min-height: 44px; padding: 8px 12px; border: 1px solid #cfd2d8; border-radius: 4px; color: #202124; text-decoration: none; background: #fff; font-size: 14px; line-height: 20px; font-weight: 600; }
.edit-link:hover { background: #ecedf0; }
.edit-link:active { transform: translateY(1px); }
.pagination { display: flex; flex-wrap: wrap; align-items: center; justify-content: center; gap: 16px; margin-top: 24px; }
@media (max-width: 560px) {
  .task-row { grid-template-columns: minmax(0, 1fr); }
  .edit-link { justify-self: start; }
  .heading-actions { gap: 4px; }
  .section-heading { align-items: flex-start; }
  .task-meta { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px 12px; }
  .task-meta > div { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0; }
}
</style>
