<script setup lang="ts">
import { msg } from '../i18n'
import { useOperationSpin } from '../spin'
import { computed, onActivated, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ArrowLeft, ChevronLeft, ChevronRight, Pencil, Plus, RefreshCw, Trash2 } from '@lucide/vue'
import { ApiError } from '../api'
import { getCollection, isCollectionID, listCollections, type Collection, type CollectionAction, type CollectionPage } from '../collections'
import { isObject, listTasks, type Operation, type Task, type TaskPage } from '../models'
import type { TaskBulkAction } from '../task-bulk'
import { useSessionStore } from '../session'
import CollectionEditor from '../components/CollectionEditor.vue'
import TaskBulkControls from '../components/TaskBulkControls.vue'
import SearchDialog from '../components/SearchDialog.vue'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const collection = ref<Collection | null>(null)
const result = ref<CollectionPage | null>(null)
const members = ref<TaskPage | null>(null)
const loading = ref(false)
const refreshing = ref(false)
const uiSpin = useOperationSpin(refreshing)
const error = ref('')
const search = ref('')
const mode = ref<CollectionAction | null>(null)
const editing = ref<Collection | null>(null)
const selected = ref(new Set<string>())
const bulkAction = ref<TaskBulkAction>('remove')
const detailID = computed(() => isCollectionID(route.params.id) ? route.params.id : '')
const adding = computed(() => Boolean(detailID.value && route.query.tab === 'add'))
const page = computed(() => typeof route.query.page === 'string' && /^[1-9]\d{0,6}$/.test(route.query.page) && Number(route.query.page) <= 1000000 ? Number(route.query.page) : 1)
const q = computed(() => typeof route.query.q === 'string' ? route.query.q : '')
const total = computed(() => detailID.value ? members.value?.total ?? 0 : result.value?.total ?? 0)
const pages = computed(() => Math.max(1, Math.ceil(total.value / 20)))
const selectedTasks = computed(() => (members.value?.items ?? []).filter(task => selected.value.has(task.id)))
const memberActions: readonly TaskBulkAction[] = ['enable', 'disable', 'pin', 'unpin', 'copy', 'delete', 'remove']
const addActions: readonly TaskBulkAction[] = ['move']
let controller: AbortController | null = null
let generation = 0
function stop() { generation++; controller?.abort(); loading.value = false }
function changeQuery(query: Record<string, string>) {
  void router.replace({ path: route.path, query })
}
function queryFor(next: number, term = q.value, add = adding.value) {
  return { ...(term ? { q: term } : {}), ...(next > 1 ? { page: String(next) } : {}), ...(detailID.value && add ? { tab: 'add' } : {}) }
}
async function refresh() {
  if (!session.authenticated) { refreshing.value = false; return }
  refreshing.value = true
  stop()
  const epoch = generation
  const request = new AbortController()
  controller = request
  const scope = { instance: session.instanceId, session: session.session }
  const current = () => epoch === generation && !request.signal.aborted && scope.instance === session.instanceId && scope.session === session.session
  selected.value = new Set()
  loading.value = detailID.value ? members.value === null : result.value === null
  error.value = ''
  try {
    if (detailID.value) {
      const [metadata, tasks] = await Promise.all([
        getCollection(detailID.value, request.signal),
        listTasks({ q: q.value, enabled: '', page: page.value, pageSize: 20, collectionId: adding.value ? '' : detailID.value }, request.signal),
      ])
      if (!current()) return
      collection.value = metadata
      if (editing.value?.id === metadata.id) editing.value = metadata
      members.value = tasks
      if (tasks.total > 0 && tasks.items.length === 0 && page.value <= Math.ceil(tasks.total / 20)) throw new ApiError('read_error')
    } else {
      const value = await listCollections({ q: q.value, page: page.value, pageSize: 20 }, request.signal)
      if (!current()) return
      result.value = value
      const fresh = value.items.find(item => item.id === editing.value?.id)
      if (fresh) editing.value = fresh
      if (value.total > 0 && !value.items.length && page.value <= Math.ceil(value.total / 20)) throw new ApiError('read_error')
    }
    if (page.value > pages.value) changeQuery(queryFor(pages.value))
  } catch (cause) {
    if (current()) {
      error.value = cause instanceof ApiError && cause.kind === 'not_found' && detailID.value ? '合集已删除或不存在。' : cause instanceof Error ? cause.message : '无法加载合集。'
      collection.value = null
      members.value = null
      result.value = null
    }
  } finally { if (current()) { loading.value = false; refreshing.value = false } }
}
function searchItems() {
  if (new TextEncoder().encode(search.value.trim()).byteLength > 200 || search.value.includes('\u0000')) { error.value = '搜索内容太长或包含不支持的字符。'; return }
  const next = queryFor(1, search.value.trim())
  if (router.resolve({ path: route.path, query: next }).fullPath === route.fullPath) void refresh()
  else changeQuery(next)
}
function edit(action: CollectionAction, target: Collection | null) { editing.value = target; mode.value = action }
function saved(receipt: Operation, action: CollectionAction) {
  mode.value = null
  editing.value = null
  if (action === 'delete' && detailID.value) { void router.push('/collections'); return }
  if (action === 'create' && isObject(receipt.result) && isObject(receipt.result.collection) && isCollectionID(receipt.result.collection.id)) {
    void router.push(`/collections/${receipt.result.collection.id}`)
    return
  }
  void refresh()
}
function toggleTask(task: Task, checked: boolean) {
  const next = new Set(selected.value)
  if (checked) next.add(task.id)
  else next.delete(task.id)
  selected.value = next
}
function foreground() { if (document.visibilityState === 'visible') void refresh() }
watch(() => route.fullPath, () => {
  search.value = q.value
  bulkAction.value = adding.value ? 'move' : 'remove'
  void refresh()
}, { immediate: true })
watch(detailID, () => { mode.value = null; editing.value = null; collection.value = null; members.value = null; result.value = null })
watch([() => session.instanceId, () => session.session], () => {
  stop()
  selected.value = new Set()
  collection.value = null
  members.value = null
  result.value = null
  mode.value = null
  editing.value = null
  error.value = ''
  if (session.authenticated) void refresh()
}, { flush: 'sync' })
onMounted(() => { document.addEventListener('visibilitychange', foreground); window.addEventListener('pageshow', foreground) })
onActivated(() => { void refresh() })
onBeforeUnmount(() => { stop(); document.removeEventListener('visibilitychange', foreground); window.removeEventListener('pageshow', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="collections-page" aria-labelledby="collections-title" :aria-busy="loading">
    <div class="section-heading">
      <div class="collection-title"><RouterLink v-if="detailID" to="/collections" class="back-link body-6"><ArrowLeft aria-hidden="true" />{{ msg('合集') }}</RouterLink><h1 id="collections-title" class="heading-6">{{ detailID ? collection?.name ?? msg('合集详情') : msg('合集') }}</h1></div>
      <div class="heading-toolbar collection-actions">
        <SearchDialog :label="detailID ? msg('搜索任务') : msg('搜索合集')" :model-value="search" :show-reset="Boolean(q)" :reset-label="msg('清除搜索')" @update:model-value="search = $event" @submit="searchItems" @reset="search = ''; changeQuery(queryFor(1, ''))" />
        <button v-if="!detailID" type="button" class="icon-button" :title="msg('新建合集')" :aria-label="msg('新建合集')" @click="edit('create', null)"><Plus :size="20" aria-hidden="true" /><span class="sr-only">{{ msg('新建合集') }}</span></button>
        <button type="button" class="icon-button" :title="msg('刷新合集')" :aria-label="msg('刷新合集')" :disabled="loading" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
        <template v-if="collection && detailID"><button type="button" class="icon-button" :title="msg('编辑合集')" :aria-label="msg('编辑合集')" @click="edit('update', collection)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('删除合集')" :aria-label="msg('删除合集')" @click="edit('delete', collection)"><Trash2 aria-hidden="true" /></button></template>
      </div>
    </div>
    <CollectionEditor :mode="mode" :collection="editing" @cancel="mode = null" @reload="refresh" @saved="saved" />
    <div v-if="detailID && collection?.remark" class="list-meta-bar collection-remark">{{ collection.remark }}</div>
    <div v-if="detailID && collection" class="list-meta-bar collection-metadata"><span>{{ msg('{count} 项成员', { count: collection.task_count }) }}</span><span class="mono caption-2">{{ collection.id }}</span></div>
    <div v-if="detailID && collection" class="member-tabs" role="tablist" :aria-label="msg('合集任务')">
      <button id="collection-members-tab" type="button" class="button-sm" role="tab" :aria-selected="!adding" aria-controls="collection-task-panel" @click="changeQuery(queryFor(1, '', false))">{{ msg('成员') }}</button>
      <button id="collection-add-tab" type="button" class="button-sm" role="tab" :aria-selected="adding" aria-controls="collection-task-panel" @click="changeQuery(queryFor(1, '', true))"><Plus aria-hidden="true" />{{ msg('添加任务') }}</button>
      <RouterLink :to="{ name: 'tasks', query: { collection_id: detailID } }" class="body-6">{{ msg('任务列表') }}</RouterLink>
    </div>
    <p v-if="loading" class="body-6" role="status">{{ detailID ? msg('正在加载合集任务') : msg('正在加载合集') }}</p>
    <div v-else-if="error" role="alert"><p class="error body-6">{{ msg(error) }}</p><button type="button" class="button-sm" @click="refresh"><RefreshCw aria-hidden="true" />{{ msg('重试') }}</button></div>
    <template v-else>
      <div v-if="detailID && collection && members" id="collection-task-panel" role="tabpanel" :aria-labelledby="adding ? 'collection-add-tab' : 'collection-members-tab'">
        <TaskBulkControls v-if="selectedTasks.length" v-model:action="bulkAction" :tasks="selectedTasks" :collection="collection" :actions="adding ? addActions : memberActions" @completed="refresh" />
        <p v-if="!members.items.length" class="body-6">{{ adding ? msg('没有符合条件的任务') : q ? msg('没有符合条件的成员') : msg('该合集暂无成员') }}</p>
        <ul class="collection-member-list" :aria-label="msg('合集任务列表')">
          <li v-for="task in members.items" :key="task.id">
            <label class="member-selection body-5"><input type="checkbox" :checked="selected.has(task.id)" :aria-label="msg('选择任务 {name}', { name: task.name })" @change="toggleTask(task, ($event.target as HTMLInputElement).checked)" /><span>{{ task.name }}</span></label>
            <p class="body-6">{{ task.enabled ? msg('已启用') : msg('已停用') }} · {{ msg('{count} 次运行', { count: task.run_count }) }}</p>
            <p v-if="task.remark" class="body-6 collection-remark">{{ task.remark }}</p>
            <p class="body-6">{{ msg('归属：') }}<RouterLink v-if="isCollectionID(task.collection_id)" :to="`/collections/${task.collection_id}`">{{ task.collection_id }}</RouterLink><span v-else>{{ task.collection_id ?? msg('未归属') }}</span></p>
            <div class="member-links body-6"><RouterLink :to="`/tasks/${task.id}/edit`"><Pencil aria-hidden="true" />{{ msg('编辑任务') }}</RouterLink><RouterLink :to="{ name: 'runs', query: { task_id: task.id } }">{{ msg('运行记录') }}</RouterLink></div>
          </li>
        </ul>
      </div>
      <template v-else-if="!detailID && result">
        <p v-if="!result.items.length" class="body-6">{{ q ? msg('没有符合条件的合集') : msg('还没有合集') }}</p>
        <ul class="collection-list" :aria-label="msg('合集列表')">
          <li v-for="item in result.items" :key="item.id"><div class="collection-item-main"><RouterLink :to="`/collections/${item.id}`" class="title-3">{{ item.name }}</RouterLink><p class="body-6">{{ msg('{count} 项任务', { count: item.task_count }) }}</p><p v-if="item.remark" class="body-6 collection-remark">{{ item.remark }}</p></div><div class="collection-actions"><button type="button" class="icon-button" :aria-label="msg('编辑合集 {name}', { name: item.name })" :title="msg('编辑合集')" @click="edit('update', item)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :aria-label="msg('删除合集 {name}', { name: item.name })" :title="msg('删除合集')" @click="edit('delete', item)"><Trash2 aria-hidden="true" /></button></div></li>
        </ul>
      </template>
      <nav v-if="result || members" class="collection-pagination body-6" :aria-label="msg('合集分页')"><span>{{ msg('共 {total} 项，第 {page} / {pages} 页', { total, page, pages }) }}</span><button type="button" class="icon-button" :title="msg('上一页')" :aria-label="msg('上一页')" :disabled="page <= 1" @click="changeQuery(queryFor(page - 1))"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('下一页')" :aria-label="msg('下一页')" :disabled="page >= pages" @click="changeQuery(queryFor(page + 1))"><ChevronRight aria-hidden="true" /></button></nav>
    </template>
  </section>
</template>

<style scoped>
.collections-page { min-width: 0; }
.section-heading { align-items: flex-start; flex-wrap: wrap; }
.collection-title { min-width: 0; flex: 1; }
.collection-title h1 { overflow-wrap: anywhere; }
.collection-actions, .collection-search, .member-tabs, .collection-pagination, .member-links { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.collection-actions { flex-shrink: 0; }
.back-link, .member-links a { display: inline-flex; align-items: center; gap: 8px; min-height: 44px; }
a { color: #056451; overflow-wrap: anywhere; }
.collection-remark { white-space: pre-wrap; overflow-wrap: anywhere; }
.collection-metadata { color: #60646c; }
.collection-metadata span { display: block; overflow-wrap: anywhere; margin-top: 8px; }
.member-tabs { margin: 16px 0; border-bottom: 1px solid #dfe2e7; padding-bottom: 12px; }
.member-tabs [aria-selected="true"] { color: #056451; background: #eaf5ef; border-color: #057a65; }
.member-tabs > a { margin-left: auto; min-height: 44px; display: flex; align-items: center; }
.collection-search { align-items: end; margin: 24px 0; }
.collection-search .field { flex: 1 1 200px; margin: 0; }
.collection-list, .collection-member-list { list-style: none; padding: 0; margin: 0; }
.collection-list { display: grid; gap: 12px; }
.collection-list > li { display: flex; align-items: flex-start; flex-wrap: wrap; gap: 14px; padding: 18px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); box-shadow: 0 4px 14px rgba(61, 70, 115, .045); }
.collection-item-main { min-width: 0; flex: 1 1 180px; }
.collection-list p, .collection-member-list p { margin: 6px 0 0; overflow-wrap: anywhere; }
.collection-member-list li { padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.member-selection { display: flex; align-items: center; gap: 12px; min-height: 44px; }
.member-selection span { overflow-wrap: anywhere; min-width: 0; }
.member-selection input { width: 18px; height: 18px; flex-shrink: 0; accent-color: #057a65; }
.member-links { margin-top: 8px; }
.collection-pagination { margin-top: 24px; }
.collection-pagination span { min-width: 0; flex: 1; }
</style>
