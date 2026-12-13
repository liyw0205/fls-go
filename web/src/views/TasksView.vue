<script setup lang="ts">
import { computed, nextTick, onActivated, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, MoreHorizontal, Pencil, Pin, Plus, RefreshCw } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import TaskFilters from '../components/TaskFilters.vue'
import TaskBulkControls from '../components/TaskBulkControls.vue'
import TaskRunControls from '../components/TaskRunControls.vue'
import { ApiError } from '../api'
import { isCollectionID } from '../collections'
import { listTasks, type Operation, type TaskPage, type TaskQuery } from '../models'
import type { TaskBulkAction } from '../task-bulk'
import { listReferences, saveReference, updateReference, type ReferenceStatus, type StoredReference } from '../references'
import {
  isTaskRunReference, listOccupiedRuns, parseTaskRunTarget, readRunChain, reconcileReference, taskRunTarget,
  type Run, type RunResolution,
} from '../runs'
import { useSessionStore } from '../session'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const result = ref<TaskPage | null>(null)
const loading = ref(false)
const error = ref('')
const storageError = ref('')
const request = ref<StoredReference | null>(null)
const runs = ref<Run[]>([])
const operations = ref<Operation[]>([])
const references = ref<StoredReference[]>([])
const runError = ref('')
const unresolved = ref<StoredReference[]>([])
const chainByRequest = ref<Record<string, string[]>>({})
let controller: AbortController | null = null
let pollController: AbortController | null = null
let pollTimer: ReturnType<typeof setTimeout> | undefined
let generation = 0

function captureScope() {
  const instanceId = session.instanceId
  const value = session.session
  return instanceId && value ? { instanceId, subject: value.subject, session: value } : null
}

type RunScope = NonNullable<ReturnType<typeof captureScope>>

function isScopeCurrent(scope: RunScope, epoch: number, signal?: AbortSignal): boolean {
  if (epoch !== generation || signal?.aborted) return false
  const current = captureScope()
  return Boolean(current && current.instanceId === scope.instanceId && current.subject === scope.subject
    && current.session === scope.session)
}

function queryFromRoute(): TaskQuery {
  const q = typeof route.query.q === 'string' ? route.query.q : ''
  const enabled = route.query.enabled === 'true' || route.query.enabled === 'false' ? route.query.enabled : ''
  const pageRaw = typeof route.query.page === 'string' && /^\d{1,7}$/.test(route.query.page) ? Number(route.query.page) : 1
  return { q: q.slice(0, 201), enabled, collectionId: isCollectionID(route.query.collection_id) ? route.query.collection_id : '', page: pageRaw >= 1 && pageRaw <= 1000000 ? pageRaw : 1, pageSize: 20 }
}
const query = ref<TaskQuery>({ q: '', enabled: '', page: 1, pageSize: 20 })
const selectedTaskIDs = ref(new Set<string>())
const bulkAction = ref<TaskBulkAction>('disable')
const bulkControls = ref<InstanceType<typeof TaskBulkControls> | null>(null)
const openTaskMenu = ref<string | null>(null)
const totalPages = computed(() => result.value ? Math.max(1, Math.ceil(result.value.total / result.value.page_size)) : 1)
const selectedTasks = computed(() => (result.value?.items ?? []).filter(task => selectedTaskIDs.value.has(task.id)))
const empty = computed(() => !loading.value && !error.value && result.value !== null && result.value.items.length === 0)
const filtered = computed(() => Boolean(query.value.q) || Boolean(query.value.enabled) || Boolean(query.value.collectionId))
const canGoBack = computed(() => query.value.page > 1)
const blocked = computed(() => Boolean(runError.value || storageError.value || unresolved.value.length))

function isCancelled(cause: unknown): boolean {
  return cause instanceof ApiError && cause.kind === 'cancelled'
}

function latestRun(values: Run[]): Run | null {
  let latest: Run | null = null
  for (const run of values) {
    if (!latest) { latest = run; continue }
    const currentTime = Date.parse(run.created_at)
    const latestTime = Date.parse(latest.created_at)
    if (currentTime > latestTime || currentTime === latestTime && (run.retry_attempt > latest.retry_attempt
      || run.retry_attempt === latest.retry_attempt && run.id > latest.id)) latest = run
  }
  return latest
}

function upsertReference(reference: StoredReference) {
  const index = references.value.findIndex(item => item.request_id === reference.request_id)
  if (index >= 0) references.value.splice(index, 1, reference)
  else references.value.push(reference)
}

function addUnresolved(reference: StoredReference) {
  if (reference.status === 'rejected') {
    unresolved.value = unresolved.value.filter(item => item.request_id !== reference.request_id)
    return
  }
  if (!unresolved.value.some(item => item.request_id === reference.request_id)) unresolved.value.push(reference)
}

function clearUnresolved(requestId: string) {
  unresolved.value = unresolved.value.filter(item => item.request_id !== requestId)
}

function setChain(reference: StoredReference, values: Run[]) {
  chainByRequest.value = { ...chainByRequest.value, [reference.request_id]: values.map(run => run.id) }
}

function patchForResolution(reference: StoredReference, value: RunResolution): Partial<StoredReference> {
  const target = parseTaskRunTarget(reference.target)
  const firstTaskId = value.runs.find(run => run.task_id !== null)?.task_id ?? null
  let nextTarget = reference.target
  if (target?.id === null && target.kind === 'tasks.run' && firstTaskId) nextTarget = taskRunTarget('tasks.run', firstTaskId)
  if (target?.id === null && target.kind === 'tasks.stop' && value.operation.resource_id) {
    nextTarget = taskRunTarget('tasks.stop', value.operation.resource_id)
  }
  return { target: nextTarget, operation_id: value.operation.id, status: referenceStatus(value.run) }
}

function referenceStatus(run: Run): ReferenceStatus {
  if (run.status === 'unknown') return 'unknown'
  if (!run.slot_released) return 'running'
  if (run.status === 'success') return 'succeeded'
  if (run.status === 'stopped') return 'cancelled'
  if (run.status === 'failed' || run.status === 'timeout' || run.status === 'start_failed') return 'failed'
  return 'unknown'
}

function routeFor(value: TaskQuery) {
  const next: Record<string, string> = {}
  if (value.q) next.q = value.q
  if (value.enabled) next.enabled = value.enabled
  if (value.collectionId) next.collection_id = value.collectionId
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
  pollController?.abort()
  pollController = null
  clearTimeout(pollTimer)
  loading.value = false
}

function mergeRuns(values: Run[]) {
  const map = new Map(runs.value.map(run => [run.id, run]))
  for (const run of values) map.set(run.id, run)
  runs.value = [...map.values()]
}

function mergeOperations(values: Operation[]) {
  const map = new Map(operations.value.map(operation => [operation.id, operation]))
  for (const operation of values) map.set(operation.id, operation)
  operations.value = [...map.values()]
}

function replaceRuns(values: Run[]) {
  const map = new Map<string, Run>()
  for (const run of values) map.set(run.id, run)
  runs.value = [...map.values()]
}

async function mapBounded<T, R>(values: T[], workers: number, run: (value: T) => Promise<R>): Promise<PromiseSettledResult<R>[]> {
  const output: PromiseSettledResult<R>[] = []
  let cursor = 0
  async function worker() {
    while (cursor < values.length) {
      const index = cursor++
      try { output[index] = { status: 'fulfilled', value: await run(values[index]!) } }
      catch (reason) { output[index] = { status: 'rejected', reason } }
    }
  }
  await Promise.all(Array.from({ length: Math.min(workers, values.length) }, worker))
  return output
}

const operationById = computed(() => new Map(operations.value.map(operation => [operation.id, operation])))
const runById = computed(() => new Map(runs.value.map(run => [run.id, run])))

function expandRunIds(seed: string[]): string[] {
  const ids = new Set(seed)
  let changed = true
  while (changed) {
    changed = false
    for (const run of runs.value) {
      if (!ids.has(run.id)) continue
      if (run.retry_of && !ids.has(run.retry_of)) { ids.add(run.retry_of); changed = true }
      if (run.retry_run_id && !ids.has(run.retry_run_id)) { ids.add(run.retry_run_id); changed = true }
    }
  }
  return [...ids]
}

function referenceRunIds(reference: StoredReference): string[] {
  const target = parseTaskRunTarget(reference.target)
  const seed: string[] = []
  if (target?.kind === 'tasks.stop' && target.id) seed.push(target.id)
  const operation = reference.operation_id ? operationById.value.get(reference.operation_id) : undefined
  if (operation?.resource_id) seed.push(operation.resource_id)
  seed.push(...(chainByRequest.value[reference.request_id] ?? []))
  return expandRunIds(seed)
}

function referenceTaskId(reference: StoredReference): string | null {
  const target = parseTaskRunTarget(reference.target)
  if (target?.kind === 'tasks.run' && target.id) return target.id
  const operation = reference.operation_id ? operationById.value.get(reference.operation_id) : undefined
  if (operation?.resource_id) {
    const taskId = runById.value.get(operation.resource_id)?.task_id
    if (taskId) return taskId
  }
  for (const id of referenceRunIds(reference)) {
    const taskId = runById.value.get(id)?.task_id
    if (taskId) return taskId
  }
  return null
}

function storeResolution(scope: RunScope, reference: StoredReference, value: RunResolution, epoch: number, signal?: AbortSignal): void {
  if (!isScopeCurrent(scope, epoch, signal)) return
  const values = value.runs.length ? value.runs : [value.run]
  setChain(reference, values)
  mergeRuns(values)
  mergeOperations([value.operation])
  const patch = patchForResolution(reference, value)
  const stored = { ...reference, ...patch }
  upsertReference(stored)
  try {
    updateReference(scope.instanceId, scope.subject, reference.request_id, patch)
  } catch {
    if (isScopeCurrent(scope, epoch, signal)) storageError.value = '无法更新原请求记录，运行操作已锁定。'
    addUnresolved(stored)
    return
  }
  if (stored.status === 'unknown') addUnresolved(stored)
  else clearUnresolved(stored.request_id)
}

async function readRunState(scope: RunScope, epoch: number, signal: AbortSignal) {
  let stored: StoredReference[]
  try { stored = listReferences(scope.instanceId, scope.subject) } catch {
    if (isScopeCurrent(scope, epoch, signal)) storageError.value = '无法读取原请求记录，运行操作已锁定。'
    return
  }
  if (!isScopeCurrent(scope, epoch, signal)) return
  references.value = stored
  unresolved.value = []
  const validRequests = new Set(stored.map(reference => reference.request_id))
  chainByRequest.value = Object.fromEntries(Object.entries(chainByRequest.value).filter(([requestId]) => validRequests.has(requestId)))
  const queryable = stored.filter(reference => isTaskRunReference(reference) && reference.status !== 'rejected')
  const [discovered, reconciled] = await Promise.all([
    listOccupiedRuns(signal).then(value => ({ ok: true as const, value })).catch(reason => ({ ok: false as const, reason })),
    mapBounded(queryable, 3, reference => reconcileReference(reference, signal)),
  ])
  if (!isScopeCurrent(scope, epoch, signal)) return
  const chainRuns: Run[] = []
  for (let index = 0; index < reconciled.length; index++) {
    const outcome = reconciled[index]!
    const reference = queryable[index]
    if (!reference) continue
    if (outcome.status === 'fulfilled') {
      chainRuns.push(...outcome.value.runs)
      storeResolution(scope, reference, outcome.value, epoch, signal)
      continue
    }
    if (isCancelled(outcome.reason)) return
    addUnresolved(reference)
    if (!(outcome.reason instanceof ApiError && outcome.reason.kind === 'not_found')) {
      runError.value = '无法核对原运行请求，运行操作已锁定。'
    }
  }
  if (discovered.ok) {
    replaceRuns([...runs.value.filter(run => run.slot_released), ...discovered.value, ...chainRuns])
  } else if (!isCancelled(discovered.reason)) {
    runError.value = '无法读取运行状态，运行操作已锁定。'
  }
  schedulePoll()
}

function schedulePoll() {
  clearTimeout(pollTimer)
  const ids = runs.value.filter(run => !run.slot_released).map(run => run.id)
  if (!ids.length || runError.value || storageError.value || !captureScope()) return
  pollTimer = setTimeout(() => { void poll() }, 2000)
}

function referenceAnchorId(reference: StoredReference): string | null {
  const operation = reference.operation_id ? operationById.value.get(reference.operation_id) : undefined
  if (operation?.resource_id) return operation.resource_id
  const target = parseTaskRunTarget(reference.target)
  return target?.kind === 'tasks.stop' ? target.id : null
}

async function poll() {
  const epoch = generation
  const scope = captureScope()
  if (!scope) return
  const anchors = new Map<string, StoredReference[]>()
  for (const reference of references.value) {
    if (reference.status === 'rejected' || !isTaskRunReference(reference)) continue
    const id = referenceAnchorId(reference)
    if (!id) continue
    const values = anchors.get(id) ?? []
    values.push(reference)
    anchors.set(id, values)
  }
  for (const run of runs.value) if (!run.slot_released) anchors.set(run.id, anchors.get(run.id) ?? [])
  const ids = [...anchors.keys()]
  if (!ids.length) return
  pollController?.abort()
  const currentController = new AbortController()
  pollController = currentController
  const signal = currentController.signal
  const outcomes = await mapBounded(ids, 4, id => readRunChain(id, signal))
  if (!isScopeCurrent(scope, epoch, signal)) return
  const chains = new Map<string, Run[]>()
  let needsDiscovery = false
  for (let index = 0; index < outcomes.length; index++) {
    const outcome = outcomes[index]!
    const id = ids[index]!
    if (outcome.status === 'rejected') {
      if (isCancelled(outcome.reason)) return
      runError.value = '无法刷新运行状态，运行操作已锁定。'
      return
    }
    chains.set(id, outcome.value)
    mergeRuns(outcome.value)
    if (outcome.value.length > 1 || outcome.value.some(run => run.slot_released)) needsDiscovery = true
  }
  for (const [id, refs] of anchors) {
    const chain = chains.get(id)
    if (!chain?.length) continue
    for (const reference of refs) {
      const operation = reference.operation_id ? operationById.value.get(reference.operation_id) : undefined
      if (!operation) continue
      const run = latestRun(chain)
      if (!run) continue
      storeResolution(scope, reference, { operation, run, runs: chain }, epoch, signal)
    }
  }
  if (needsDiscovery) {
    try {
      const active = await listOccupiedRuns(signal)
      if (!isScopeCurrent(scope, epoch, signal)) return
      replaceRuns([...runs.value.filter(run => run.slot_released), ...active])
    } catch (cause) {
      if (!isScopeCurrent(scope, epoch, signal) || isCancelled(cause)) return
      runError.value = '无法发现当前运行状态，运行操作已锁定。'
      return
    }
  }
  schedulePoll()
}

function runChanged(value: { runs: Run[]; run: Run; operation: Operation; reference: StoredReference }) {
  if (!captureScope()) return
  setChain(value.reference, value.runs)
  mergeRuns(value.runs.length ? value.runs : [value.run])
  mergeOperations([value.operation])
  upsertReference(value.reference)
  if (value.reference.status === 'unknown') addUnresolved(value.reference)
  else clearUnresolved(value.reference.request_id)
  schedulePoll()
}

function runPending(value: StoredReference) {
  if (!captureScope()) return
  upsertReference(value)
  if (value.status === 'rejected') clearUnresolved(value.request_id)
  else addUnresolved(value)
}

async function refresh() {
  stop()
  const scope = captureScope()
  const epoch = generation
  if (!scope) { loading.value = false; return }
  controller = new AbortController()
  const signal = controller.signal
  request.value = null
  storageError.value = ''
  runError.value = ''
  error.value = ''
  loading.value = true
  try {
    const page = await listTasks(query.value, signal)
    if (!isScopeCurrent(scope, epoch, signal)) return
    result.value = page
    if (page.items.length === 0 && page.total > 0 && query.value.page > 1) {
      const last = Math.max(1, Math.ceil(page.total / page.page_size))
      if (query.value.page <= last) throw new ApiError('read_error')
      applyQuery({ ...query.value, page: last })
      return
    }
    if (page.items.length > 0) await readRunState(scope, epoch, signal)
    else {
      runs.value = []
      operations.value = []
      references.value = []
      unresolved.value = []
      chainByRequest.value = {}
    }
  } catch (cause) {
    if (!isScopeCurrent(scope, epoch, signal)) return
    error.value = safeMessage(cause)
    if (cause instanceof ApiError && cause.kind === 'unknown' && cause.reference) {
      request.value = { ...cause.reference, target: 'operations.by_request', status: 'unknown' }
      try { saveReference(scope.instanceId, scope.subject, request.value) }
      catch {
        if (isScopeCurrent(scope, epoch, signal)) storageError.value = '无法保存原请求记录，仍可使用下方请求 ID 查询。'
      }
    }
  } finally {
    if (isScopeCurrent(scope, epoch, signal)) loading.value = false
  }
}

function resumeOperation() {
  const value = request.value
  const scope = captureScope()
  if (!value || !scope) return
  storageError.value = ''
  try {
    const existing = listReferences(scope.instanceId, scope.subject).some(item => item.request_id === value.request_id)
    if (!existing) saveReference(scope.instanceId, scope.subject, value)
  } catch { storageError.value = '无法保存原请求记录，仍可使用下方请求 ID 查询。' }
  void router.push({ name: 'operations', query: { request_id: value.request_id } })
}

interface TaskRunView {
  run: Run | null
  operation: Operation | null
  reference: StoredReference | null
}

const taskRunViews = computed(() => {
  const views = new Map<string, TaskRunView>()
  const infos = references.value.map(reference => ({
    reference,
    target: parseTaskRunTarget(reference.target),
    taskId: referenceTaskId(reference),
    runIds: referenceRunIds(reference),
  }))
  for (const task of result.value?.items ?? []) {
    const taskRefs = infos.filter(info => info.taskId === task.id)
    const startRefs = taskRefs.filter(info => info.target?.kind === 'tasks.run')
    const primary = (startRefs.length ? startRefs : taskRefs).at(-1) ?? null
    const active = new Map<string, Run>()
    for (const run of runs.value) {
      if (run.task_id === task.id && !run.slot_released) active.set(run.id, run)
    }
    for (const info of taskRefs) {
      for (const id of info.runIds) {
        const run = runById.value.get(id)
        if (run && !run.slot_released) active.set(run.id, run)
      }
    }
    let run = latestRun([...active.values()])
    if (!run) {
      const chainRefs = startRefs.length ? startRefs : taskRefs
      for (let index = chainRefs.length - 1; index >= 0 && !run; index--) {
        const values = chainRefs[index]!.runIds.map(id => runById.value.get(id)).filter((value): value is Run => Boolean(value))
        run = latestRun(values)
      }
    }
    const matching = run
      ? taskRefs.filter(info => info.runIds.includes(run!.id)).sort((left, right) =>
        Number(left.target?.kind !== 'tasks.run') - Number(right.target?.kind !== 'tasks.run'))
      : []
    const reference = (matching.at(-1) ?? primary)?.reference ?? null
    const operation = reference?.operation_id ? operationById.value.get(reference.operation_id) ?? null : null
    views.set(task.id, { run, operation, reference })
  }
  return views
})

function formatDate(value: string | null): string {
  if (!value) return '从未运行'
  const parsed = Date.parse(value)
  return Number.isFinite(parsed) ? new Date(parsed).toLocaleString('zh-CN', { hour12: false }) : '时间无效'
}

function foreground(event: Event) {
  if ((event instanceof PageTransitionEvent && event.persisted) || document.visibilityState === 'visible') void refresh()
}

function toggleTask(task: TaskPage['items'][number], checked: boolean) {
  const next = new Set(selectedTaskIDs.value)
  if (checked && next.size < 100) next.add(task.id)
  else if (!checked) next.delete(task.id)
  selectedTaskIDs.value = next
}

async function prepareSingleAction(task: TaskPage['items'][number], selectedAction: TaskBulkAction, event: Event) {
  event.stopPropagation()
  openTaskMenu.value = null
  selectedTaskIDs.value = new Set([task.id])
  bulkAction.value = selectedAction
  await nextTick()
  bulkControls.value?.$el.scrollIntoView({ block: 'nearest' })
  await bulkControls.value?.previewSelected()
}

watch(() => route.fullPath, () => {
  openTaskMenu.value = null
  selectedTaskIDs.value = new Set()
  query.value = queryFromRoute()
  void refresh()
}, { immediate: true })
watch([() => session.instanceId, () => session.session], () => {
  stop()
  openTaskMenu.value = null
  selectedTaskIDs.value = new Set()
  result.value = null
  request.value = null
  runs.value = []
  operations.value = []
  references.value = []
  unresolved.value = []
  chainByRequest.value = {}
  storageError.value = ''
  runError.value = ''
  if (session.authenticated) void refresh()
}, { flush: 'sync' })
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
  runs.value = []
  operations.value = []
  references.value = []
  unresolved.value = []
  chainByRequest.value = {}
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
    <TaskBulkControls v-if="selectedTasks.length" ref="bulkControls" v-model:action="bulkAction" :tasks="selectedTasks" @completed="selectedTaskIDs = new Set(); void refresh()" />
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
      <div v-if="runError || storageError || unresolved.length" class="run-notice" role="alert">
        <span v-if="runError" class="body-6">{{ runError }}</span>
        <span v-if="storageError" class="body-6">{{ storageError }}</span>
        <template v-for="item in unresolved" :key="item.request_id">
          <RouterLink class="body-6 mono" :to="{ name: 'operations', query: { request_id: item.request_id } }">{{ item.request_id }}</RouterLink>
        </template>
        <button type="button" class="button-sm" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />重新读取</button>
      </div>
      <div v-if="empty" class="empty-state">
        <p class="title-3">{{ filtered ? '没有符合条件的任务' : '还没有任务' }}</p>
        <RouterLink v-if="!filtered" to="/tasks/new" class="primary-action button-sm"><Plus :size="18" aria-hidden="true" />新建任务</RouterLink>
        <button v-else type="button" class="button-sm" @click="applyQuery({ ...query, q: '', enabled: '', collectionId: '', page: 1 })">清除筛选</button>
      </div>
      <ul v-else class="task-list" aria-label="任务列表">
        <li v-for="task in result.items" :key="task.id" class="task-row">
          <div class="task-main">
            <div class="task-title-line">
              <label class="task-selection"><input type="checkbox" :checked="selectedTaskIDs.has(task.id)" :aria-label="`选择任务 ${task.name}`" :disabled="!selectedTaskIDs.has(task.id) && selectedTaskIDs.size >= 100" @change="toggleTask(task, ($event.target as HTMLInputElement).checked)" /></label>
              <Pin v-if="task.pinned" :size="16" aria-label="已置顶" title="已置顶" />
              <h2 class="title-3">{{ task.name }}</h2>
              <span class="task-status body-6" :data-enabled="task.enabled">{{ task.enabled ? '已启用' : '已停用' }}</span>
            </div>
            <p v-if="task.remark" class="task-remark body-6">{{ task.remark }}</p>
            <p class="task-command mono body-6" :title="task.command">{{ task.command }}</p>
            <dl class="task-meta">
              <div><dt>配置</dt><dd class="mono"><RouterLink v-if="task.config_path" :to="`/tasks/${task.id}/config`">{{ task.config_path }}</RouterLink><span v-else>未设置</span></dd></div>
              <div><dt>合集</dt><dd><RouterLink v-if="isCollectionID(task.collection_id)" :to="`/collections/${task.collection_id}`">{{ task.collection_id }}</RouterLink><span v-else>{{ task.collection_id ?? '未归属' }}</span></dd></div>
              <div><dt>修订</dt><dd>{{ task.revision }}</dd></div>
              <div><dt>运行次数</dt><dd>{{ task.run_count }}</dd></div>
              <div><dt>最近运行</dt><dd>{{ formatDate(task.last_run_at) }}</dd></div>
            </dl>
            <p class="task-id body-6 mono">{{ task.id }}</p>
          </div>
          <div class="task-actions">
            <TaskRunControls
              :task="task"
              :run="taskRunViews.get(task.id)?.run ?? null"
              :operation="taskRunViews.get(task.id)?.operation ?? null"
              :reference="taskRunViews.get(task.id)?.reference ?? null"
              :blocked="blocked"
              :read-error="Boolean(runError)"
              @changed="runChanged"
              @pending="runPending"
            />
            <RouterLink :to="`/tasks/${task.id}/edit`" class="edit-link button-sm" :aria-label="`编辑任务 ${task.name}`" :title="`编辑 ${task.name}`"><Pencil :size="18" aria-hidden="true" />编辑</RouterLink>
            <div class="task-menu" @keydown.esc.stop.prevent="openTaskMenu = null">
              <button class="icon-button" type="button" :aria-label="`更多任务操作 ${task.name}`" :aria-expanded="openTaskMenu === task.id" :aria-controls="`task-menu-${task.id}`" title="更多任务操作" @click="openTaskMenu = openTaskMenu === task.id ? null : task.id"><MoreHorizontal :size="20" aria-hidden="true" /></button>
              <div v-if="openTaskMenu === task.id" :id="`task-menu-${task.id}`" class="task-menu-items" role="group" :aria-label="`${task.name}操作`">
                <button v-if="task.enabled" type="button" @click="prepareSingleAction(task, 'disable', $event)">停用</button>
                <button v-else type="button" @click="prepareSingleAction(task, 'enable', $event)">启用</button>
                <button v-if="task.pinned" type="button" @click="prepareSingleAction(task, 'unpin', $event)">取消置顶</button>
                <button v-else type="button" @click="prepareSingleAction(task, 'pin', $event)">置顶</button>
                <button type="button" @click="prepareSingleAction(task, 'copy', $event)">复制</button>
                <button class="danger" type="button" @click="prepareSingleAction(task, 'delete', $event)">删除</button>
              </div>
            </div>
          </div>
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
.task-actions { display: grid; justify-items: end; gap: 12px; min-width: 0; }
.task-menu > button { display: grid; place-items: center; width: 44px; min-height: 44px; cursor: pointer; }
.task-menu-items { display: grid; width: 144px; margin-top: 4px; padding: 4px; border: 1px solid #cfd2d8; border-radius: 4px; background: #fff; }
.task-menu-items button { min-height: 40px; border: 0; padding: 8px 10px; background: transparent; color: #202124; text-align: left; cursor: pointer; }
.task-menu-items button:hover { background: #ecedf0; }
.task-menu-items button.danger { color: #a0263b; }
.run-notice { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; margin: 0 0 12px; padding: 8px 12px; border: 1px solid #e6c3c9; border-radius: 4px; background: #fff7f8; color: #9d2938; overflow-wrap: anywhere; }
.run-notice a { color: #9d2938; }
.task-title-line { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; min-width: 0; }
.task-selection { display: inline-grid; place-items: center; min-width: 44px; min-height: 44px; flex: 0 0 44px; }
.task-selection input { width: 20px; height: 20px; accent-color: #057a65; }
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
  .task-actions { justify-items: start; width: 100%; }
  .edit-link { justify-self: start; }
  .heading-actions { gap: 4px; }
  .section-heading { align-items: flex-start; }
  .task-meta { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px 12px; }
  .task-meta > div { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0; }
}
</style>
