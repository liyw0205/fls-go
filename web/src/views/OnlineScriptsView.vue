<script setup lang="ts">
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ChevronLeft, ChevronRight, Download, ExternalLink, Layers, RefreshCw } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import OperationPanel from '../components/OperationPanel.vue'
import { importOnlineTasks, installOnlineScript, listOnlineScripts, listOnlineScriptJobs, refreshOnlineScripts, type OnlineCatalog, type OnlineScript, type OnlineJobPage, type OnlineScriptJobKind } from '../online-scripts'
import { setOnlineScriptSource, listOnlineSources, addCustomScriptSource, removeCustomScriptSource, type CustomScriptSource } from '../service-proxies'
import GithubAccelSelect from '../components/GithubAccelSelect.vue'
import type { Job } from '../models'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import ToastStack from '../components/ToastStack.vue'
import SearchDialog from '../components/SearchDialog.vue'
import { commandRuntime, runtimeIssue, scriptRuntime, useRuntimeCatalog } from '../runtime-capabilities'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const { catalog: runtimeCatalog } = useRuntimeCatalog()
const installRuntime = (script: OnlineScript) => script.type === 'raw' ? scriptRuntime(runtimeCatalog.value, script.link_name) : undefined
const taskRuntime = (command: string) => commandRuntime(runtimeCatalog.value, command)
const taskUnsupported = (command: string) => taskRuntime(command)?.status === 'unsupported'
function importableIndexes(script: OnlineScript) {
  return (selectedTasks.value[script.id] ?? []).filter(index => {
    const task = script.tasks[index - 1]
    return task && !taskUnsupported(task.command)
  })
}
const activeTab = ref<'catalog'|'history'|'records'>('catalog')
const expandedScript = ref<string | null>(null)
const onlineModalTab = ref<'install'|'tasks'>('install')
const catalog = ref<OnlineCatalog | null>(null)
const history = ref<OnlineJobPage | null>(null)
const historyError = ref('')
const historyLoading = ref(false)
const historyKind = ref<OnlineScriptJobKind>('scripts.online_refresh')
const error = ref('')
const storageError = ref('')
const loading = ref(false)
const refreshing = ref(false)
const uiSpin = useOperationSpin(refreshing)
const writing = ref(false)
const search = ref('')
const reference = ref<StoredReference | null>(null)
const installReference = ref<StoredReference | null>(null)
const requestHistory = ref<StoredReference[]>([])
const selectedHistoryRequest = ref<StoredReference | null>(null)
const installConfirm = ref<OnlineScript | null>(null)
const selectedTasks = ref<Record<string, number[]>>({})
const enableTasks = ref<Record<string, boolean>>({})
const lastImport = ref('')
const selection = ref({ page: 1, q: '', category: '' })
const uncategorizedLabel = '未分类'
// 分类 chip 来自目录汇总（后端 name 为空表示未分类，已排在最后）。
const categoryChips = computed(() => (catalog.value?.categories ?? []).map(entry => ({ value: entry.name || uncategorizedLabel, count: entry.count })))
const pages = computed(() => Math.max(1, Math.ceil((catalog.value?.total ?? 0) / 20)))
const historyPage = ref(1)
const selectedHistoryOperation = ref('')
const selectedHistoryKind = ref<OnlineScriptJobKind | ''>('')
const taskImportTarget = 'scripts.online_tasks_import'
const installActive = computed(() => installReference.value !== null && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(installReference.value.status ?? 'unknown'))
let controller: AbortController | null = null
let historyController: AbortController | null = null
let generation = 0
let historyGeneration = 0
let disposed = false

const customSources = ref<CustomScriptSource[]>([])
let customSourcesLoaded = false
const officialSources = [
  { name: '默认源（FLS 官方 fls-scripts）', url: 'https://cdn.jsdelivr.net/gh/liyw0205/fls-scripts@main/index.json' },
]
const allSourceOptions = computed(() => [...officialSources, ...customSources.value])
const selectedSourceUrl = ref(officialSources[0]!.url)
const showSourceAdd = ref(false)
const sourceDialogOpen = ref(false)
const newSourceName = ref('')
const newSourceUrl = ref('')
const switchingSource = ref(false)

async function loadCustomSources() {
  try {
    const info = await listOnlineSources()
    customSources.value = info.custom || []
    customSourcesLoaded = true
    const cur = info.url
    if (allSourceOptions.value.some(s => s.url === cur)) selectedSourceUrl.value = cur
  } catch { /* non-blocking */ }
}
watch(() => catalog.value?.source.url, url => { if (url) selectedSourceUrl.value = url })
function openSourceDialog() {
  sourceDialogOpen.value = true
  if (!customSourcesLoaded) void loadCustomSources()
}

async function onSourceChange() {
  await applySource(selectedSourceUrl.value)
}

async function addAndUseSource() {
  if (switchingSource.value) return
  switchingSource.value = true
  error.value = ''
  try {
    customSources.value = await addCustomScriptSource(newSourceName.value.trim(), newSourceUrl.value.trim())
    selectedSourceUrl.value = newSourceUrl.value.trim()
    newSourceName.value = ''
    newSourceUrl.value = ''
    showSourceAdd.value = false
    await applySource(selectedSourceUrl.value)
  } catch (e) {
    error.value = e instanceof Error ? e.message : '添加自定义源失败'
  } finally {
    switchingSource.value = false
  }
}

async function deleteSelectedCustom() {
  if (switchingSource.value) return
  switchingSource.value = true
  try {
    customSources.value = await removeCustomScriptSource(selectedSourceUrl.value)
    selectedSourceUrl.value = officialSources[0]!.url
    await applySource(selectedSourceUrl.value)
  } catch (e) {
    error.value = e instanceof Error ? e.message : '删除自定义源失败'
  } finally {
    switchingSource.value = false
  }
}

async function applySource(url: string) {
  if (switchingSource.value || writing.value) return
  switchingSource.value = true
  error.value = ''
  try {
    await setOnlineScriptSource(url)
    await submitRefresh()
  } catch (e) {
    error.value = e instanceof Error ? e.message : '切换在线脚本源失败'
  } finally {
    switchingSource.value = false
  }
}

function target(page = 1, q = selection.value.q, category = selection.value.category) {
  return { path: '/online-scripts', query: {
    ...(page > 1 ? { page: String(page) } : {}),
    ...(q ? { q } : {}),
    ...(category ? { category } : {}),
  } }
}
function chooseCategory(value: string) {
  if (value === selection.value.category) return
  void router.replace(target(1, selection.value.q, value))
}
function openScript(script: OnlineScript) {
  expandedScript.value = script.id
  onlineModalTab.value = 'install'
}
const statusLabels: Record<string, string> = { pending: '等待处理', prepared: '已准备', accepted: '已接收', queued: '排队中', running: '处理中', succeeded: '已完成', failed: '失败', cancelled: '已取消', partial: '部分完成', unknown: '结果未确认', rejected: '已拒绝' }
const targetLabels: Record<string, string> = { 'scripts.online_install': '脚本安装', 'scripts.online_refresh': '目录刷新', 'scripts.online_tasks_import': '导入脚本任务' }
function statusLabel(status?: string) { return statusLabels[status ?? 'unknown'] ?? '结果未确认' }
function message(cause: unknown) { return cause instanceof ApiError ? cause.message : '无法确认在线脚本操作是否完成，请查看操作记录。' }
function current(instance: string, subject: string, sessionSnapshot: unknown) {
  return !disposed && session.authenticated && session.instanceId === instance && session.session?.subject === subject && session.session === sessionSnapshot
}

async function load() {
  generation++
  const epoch = generation
  controller?.abort()
  loading.value = false
  error.value = ''
  let page = 1
  let q = ''
  let category = ''
  try {
    const url = new URL(route.fullPath, 'http://panel.invalid')
    const entries = [...url.searchParams.entries()]
    if (new Set(entries.map(([key]) => key)).size !== entries.length || entries.some(([key]) => key !== 'page' && key !== 'q' && key !== 'category')) throw new Error('query')
    q = url.searchParams.get('q') ?? ''
    category = url.searchParams.get('category') ?? ''
    if (new TextEncoder().encode(q).byteLength > 200 || /[\u0000-\u001f\u007f]/u.test(q)) throw new Error('q')
    if (new TextEncoder().encode(category).byteLength > 200 || /[\u0000-\u001f\u007f]/u.test(category)) throw new Error('category')
    const rawPage = url.searchParams.get('page')
    if (rawPage !== null) {
      if (!/^[1-9]\d{0,6}$/.test(rawPage) || Number(rawPage) > 1000000) throw new Error('page')
      page = Number(rawPage)
    }
  } catch { error.value = '在线脚本的筛选条件无效。'; return }
  selection.value = { page, q, category }
  search.value = q
  if (!session.authenticated) { refreshing.value = false; return }
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot?.subject
  if (!instance || !sessionSnapshot || !subject) return
  controller = new AbortController()
  const signal = controller.signal
  const valid = () => epoch === generation && !signal.aborted && current(instance, subject, sessionSnapshot)
  loading.value = catalog.value === null
  void loadHistory()
  try {
    const value = await listOnlineScripts(page, 20, q, category, signal)
    if (!valid()) return
    catalog.value = value
    for (const script of value.items) {
      selectedTasks.value[script.id] ??= []
      enableTasks.value[script.id] ??= false
    }
    if (page > pages.value) void router.replace(target(pages.value, q, category))
  } catch (cause) { if (valid()) error.value = message(cause) }
  finally { if (valid()) loading.value = false }
}

async function loadHistory() {
  const historyEpoch = ++historyGeneration
  historyController?.abort()
  history.value = null
  historyError.value = ''
  historyLoading.value = false
  selectedHistoryOperation.value = ''
  selectedHistoryKind.value = ''
  if (disposed || !session.authenticated) return
  const instance = session.instanceId
  const snapshot = session.session
  if (!instance || !snapshot) return
  historyController = new AbortController()
  const signal = historyController.signal
  const valid = () => historyEpoch === historyGeneration && !signal.aborted && current(instance, snapshot.subject, snapshot)
  historyLoading.value = true
  try {
    const result = await listOnlineScriptJobs(historyKind.value, historyPage.value, signal)
    if (valid()) history.value = result
  } catch (cause) {
    if (valid()) historyError.value = message(cause)
  } finally { if (valid()) historyLoading.value = false }
}

function changeHistory(kind: OnlineScriptJobKind, page = 1) {
  historyKind.value = kind
  historyPage.value = page
  void loadHistory()
}

function selectHistoryJob(job: Job) {
  if (job.kind !== 'scripts.online_refresh' && job.kind !== 'scripts.online_install') return
  selectedHistoryOperation.value = selectedHistoryOperation.value === job.operation_id ? '' : job.operation_id
  selectedHistoryKind.value = selectedHistoryOperation.value ? job.kind : ''
}

let lastLoadedRefStatus = ''
function loadReference() {
  if (reference.value && reference.value.status === 'succeeded' && lastLoadedRefStatus !== reference.value.request_id) {
    lastLoadedRefStatus = reference.value.request_id
    void load()
  }
  reference.value = null
  installReference.value = null
  requestHistory.value = []
  storageError.value = ''
  if (!session.authenticated || !session.instanceId || !session.session) { selectedHistoryRequest.value = null; return }
  try {
    const references = listReferences(session.instanceId, session.session.subject)
    requestHistory.value = references.filter(item => ['scripts.online_install', 'scripts.online_refresh', taskImportTarget, 'online_scripts.tasks.import'].includes(item.target ?? '')).reverse()
    selectedHistoryRequest.value = requestHistory.value.find(item => item.request_id === selectedHistoryRequest.value?.request_id) ?? null
    installReference.value = references.filter(item => item.target === 'scripts.online_install').at(-1) ?? null
    reference.value = references.find(item => ['scripts.online_refresh', taskImportTarget, 'online_scripts.tasks.import'].includes(item.target ?? '')
      && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(item.status ?? 'unknown')) ?? null
    storageError.value = ''
  } catch (cause) { selectedHistoryRequest.value = null; storageError.value = message(cause) }
}

async function submitInstall() {
  const script = installConfirm.value
  const catalogVersion = catalog.value?.source.version
  if (!script || installRuntime(script)?.status === 'unsupported' || !catalogVersion || writing.value || installActive.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot.subject
  const next: StoredReference = { ...newRequestRef(), target: 'scripts.online_install', status: 'unknown' }
  try { saveReference(instance, subject, next) }
  catch (cause) { storageError.value = message(cause); return }
  installReference.value = next
  loadReference()
  installConfirm.value = null
  writing.value = true
  error.value = ''
  const requestController = new AbortController()
  controller?.abort()
  controller = requestController
  try {
    const result = await installOnlineScript(script.id, catalogVersion, next, requestController.signal)
    if (!current(instance, subject, sessionSnapshot)) return
    const updated = { ...next, operation_id: result.operation.id, status: result.operation.state }
    updateReference(instance, subject, next.request_id, updated)
    installReference.value = updated
    loadReference()
    void loadHistory()
  } catch (cause) {
    if (!current(instance, subject, sessionSnapshot)) return
    error.value = cause instanceof ApiError && cause.code === 'stale_version' ? '在线脚本目录已变化，请刷新后重新安装。' : message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'stale_version', 'install_active', 'queue_full', 'service_stopping', 'not_found', 'runtime_unsupported', 'unsupported_platform'].includes(cause.code ?? '')) {
      try {
        updateReference(instance, subject, next.request_id, { status: 'rejected' })
        installReference.value = { ...next, status: 'rejected' }
        loadReference()
      } catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, subject, sessionSnapshot)) writing.value = false
  }
}

async function submitTaskImport(script: OnlineScript) {
  const indexes = importableIndexes(script)
  if (!indexes.length || writing.value || reference.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot.subject
  const next: StoredReference = { ...newRequestRef(), target: taskImportTarget, status: 'unknown' }
  try { saveReference(instance, subject, next) }
  catch (cause) { storageError.value = message(cause); return }
  reference.value = next
  loadReference()
  writing.value = true
  error.value = ''
  lastImport.value = ''
  const requestController = new AbortController()
  controller?.abort()
  controller = requestController
  try {
    const operation = await importOnlineTasks(script.id, catalog.value?.source.version ?? '', indexes, enableTasks.value[script.id] ?? false, next, requestController.signal)
    if (!current(instance, subject, sessionSnapshot)) return
    const result = operation.result as { imported: number; skipped: number }
    updateReference(instance, subject, next.request_id, { operation_id: operation.id, status: operation.state })
    loadReference()
    reference.value = null
    lastImport.value = `已导入 ${result.imported} 个任务，跳过 ${result.skipped} 个重复任务。`
    selectedTasks.value[script.id] = []
  } catch (cause) {
    if (!current(instance, subject, sessionSnapshot)) return
    error.value = cause instanceof ApiError && cause.code === 'stale_version' ? '在线脚本目录已变化，请刷新后重新选择任务。' : message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'stale_version', 'not_found', 'runtime_unsupported', 'unsupported_platform'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, next.request_id, { status: 'rejected' }); loadReference() }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, subject, sessionSnapshot)) writing.value = false
  }
}

async function submitRefresh() {
  if (writing.value || reference.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot.subject
  const next: StoredReference = { ...newRequestRef(), target: 'scripts.online_refresh', status: 'unknown' }
  try { saveReference(instance, subject, next) }
  catch (cause) { storageError.value = message(cause); return }
  reference.value = next
  loadReference()
  writing.value = true
  error.value = ''
  const requestController = new AbortController()
  controller?.abort()
  controller = requestController
  try {
    const value = await refreshOnlineScripts(next, requestController.signal)
    if (!current(instance, subject, sessionSnapshot)) return
    updateReference(instance, subject, next.request_id, { operation_id: value.operation.id, status: value.operation.state })
    reference.value = { ...next, operation_id: value.operation.id, status: value.operation.state }
    loadReference()
    await load()
  } catch (cause) {
    if (!current(instance, subject, sessionSnapshot)) return
    error.value = message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'refresh_active', 'queue_full', 'service_stopping'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, next.request_id, { status: 'rejected' }); loadReference() }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, subject, sessionSnapshot)) writing.value = false
  }
}

function searchCatalog() { void router.replace(target(1, search.value.trim(), selection.value.category)) }
watch(() => route.fullPath, () => { void load() })
watch([() => session.instanceId, () => session.session], () => {
  controller?.abort()
  historyController?.abort()
  historyGeneration++
  history.value = null
  historyError.value = ''
  historyLoading.value = false
  historyKind.value = 'scripts.online_refresh'
  historyPage.value = 1
  selectedHistoryOperation.value = ''
  selectedHistoryKind.value = ''
  selectedHistoryRequest.value = null
  installConfirm.value = null
  selectedTasks.value = {}
  enableTasks.value = {}
  lastImport.value = ''
  writing.value = false
  loadReference()
  void load()
}, { flush: 'sync', immediate: true })
watch(() => reference.value?.status, status => { if (status && !['pending', 'accepted', 'queued', 'running', 'unknown'].includes(status)) reference.value = null })
onBeforeUnmount(() => { disposed = true; generation++; historyGeneration++; controller?.abort(); historyController?.abort() })
defineExpose({ refresh: load })
</script>

<template>
  <section class="online-scripts" aria-labelledby="online-scripts-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <h1 id="online-scripts-title" class="heading-6">在线脚本</h1>
      <div class="heading-toolbar heading-actions">
        <SearchDialog v-if="activeTab === 'catalog'" label="搜索脚本" :model-value="search" icon-aria-label="打开脚本搜索" @update:model-value="search = $event" @submit="searchCatalog" />
        <button type="button" class="icon-button" :class="{ 'has-filter': sourceDialogOpen || customSources.length > 0 }" title="脚本源设置" aria-label="脚本源设置" aria-haspopup="dialog" :aria-expanded="sourceDialogOpen" @click="openSourceDialog"><Layers :size="18" aria-hidden="true" /></button>
        <button class="icon-button" type="button" title="更新脚本目录" aria-label="更新脚本目录" :disabled="loading || writing || !!reference" @click="submitRefresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <nav class="page-tabs" role="tablist" aria-label="在线脚本功能">
      <button type="button" role="tab" :aria-selected="activeTab === 'catalog'" @click="activeTab = 'catalog'">脚本目录</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'history'" @click="activeTab = 'history'">处理历史</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'records'" @click="activeTab = 'records'">本机记录</button>
    </nav>
    <Teleport to="body">
      <div v-if="sourceDialogOpen" class="dialog-overlay" @click.self="sourceDialogOpen = false">
        <section class="dialog-card" role="dialog" aria-modal="true" aria-label="脚本源设置">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">在线脚本</p><h2 class="title-2">脚本目录源</h2></div>
            <button type="button" class="icon-button" aria-label="关闭脚本源设置" title="关闭脚本源设置" @click="sourceDialogOpen = false">×</button>
          </header>
          <div class="dialog-body">
            <p v-if="catalog" class="catalog-meta body-6">当前源共 {{ catalog.total }} 个脚本 · {{ catalog.source.last_synced_at ? `最近更新 ${new Date(catalog.source.last_synced_at).toLocaleString()}` : '尚未更新' }}</p>
            <div class="source-dialog-field">
              <label for="online-source-select" class="body-6">选择脚本源</label>
              <div class="source-select-row">
                <select id="online-source-select" v-model="selectedSourceUrl" :disabled="switchingSource || loading || writing" @change="onSourceChange">
                  <option v-for="(s, i) in officialSources" :key="'official-'+i" :value="s.url">{{ s.name }}</option>
                  <option v-for="(s, i) in customSources" :key="'custom-'+i" :value="s.url">自定义：{{ s.name }}</option>
                  <option v-if="selectedSourceUrl && !allSourceOptions.some(s => s.url === selectedSourceUrl)" :value="selectedSourceUrl">自定义源：{{ selectedSourceUrl }}</option>
                </select>
                <button v-if="customSources.some(c => c.url === selectedSourceUrl)" type="button" class="button-sm" title="删除当前自定义源" :disabled="switchingSource" @click="deleteSelectedCustom">删除</button>
                <button type="button" class="button-sm" :aria-expanded="showSourceAdd" @click="showSourceAdd = !showSourceAdd">{{ showSourceAdd ? '收起' : '添加源' }}</button>
              </div>
            </div>
            <div v-if="showSourceAdd" class="source-add-box">
              <div class="source-add-fields">
                <input v-model="newSourceName" type="text" placeholder="源名称（如：某某的脚本仓库）" aria-label="自定义源名称" maxlength="40" />
                <input v-model="newSourceUrl" type="url" placeholder="目录地址，如 https://example.com/index.json" aria-label="自定义源目录地址" />
                <button type="button" class="button-sm primary-button" :disabled="switchingSource || !newSourceName.trim() || !newSourceUrl.trim()" @click="addAndUseSource">保存并使用</button>
              </div>
              <p class="caption-2">用于添加他人维护的在线脚本目录（index.json 格式）。保存后会立即切换并刷新目录。</p>
            </div>
            <div class="source-dialog-field">
              <label class="body-6">下载源加速 / 网络代理</label>
              <GithubAccelSelect scope="online_scripts" label="脚本加速源/代理" hint="下载 GitHub 脚本、目录与克隆仓库可使用内置加速源或网络代理，选择后立即生效" />
            </div>
          </div>
          <div class="dialog-actions"><button type="button" class="button-sm" @click="sourceDialogOpen = false">完成</button></div>
        </section>
      </div>
    </Teleport>
    <p v-if="catalog?.source.sync_message && catalog.source.sync_status !== 'succeeded'" class="error body-6" role="status">{{ catalog.source.sync_message }}</p>
    <p v-if="loading" class="body-6" role="status">正在加载在线脚本目录</p>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p><p v-if="lastImport" class="success body-6" role="status">{{ lastImport }}</p></ToastStack>



      <OperationPanel v-if="reference" :request-id="reference.request_id" @reference-change="loadReference" />
      <OperationPanel v-if="installReference" :request-id="installReference.request_id" job-log @reference-change="loadReference" />

    <div v-if="reference" class="list-meta-bar"><span>任务进度可在操作记录中查看；结果未确认时不会自动重新发送。</span></div>
    <div class="tab-panel history-panel job-history" v-show="activeTab === 'history'" :aria-busy="historyLoading">
      <div class="history-tabs"><button class="button-sm" type="button" :aria-pressed="historyKind === 'scripts.online_refresh'" @click="changeHistory('scripts.online_refresh')">目录刷新</button><button class="button-sm" type="button" :aria-pressed="historyKind === 'scripts.online_install'" @click="changeHistory('scripts.online_install')">脚本安装</button></div>
      <p v-if="historyError" class="error body-6" role="alert">{{ historyError }}</p>
      <p v-else-if="historyLoading" class="body-6" role="status">正在加载在线脚本处理记录</p>
      <p v-else-if="!history || !history.items.length" class="body-6">暂无在线脚本处理记录</p>
      <ol v-else class="history-list"><li v-for="job in history.items" :key="job.id">
        <button class="history-entry" type="button" :aria-expanded="selectedHistoryOperation === job.operation_id" @click="selectHistoryJob(job)">{{ job.kind === 'scripts.online_refresh' ? '目录刷新' : '脚本安装' }} · {{ statusLabel(job.status) }} · {{ new Date(job.created_at).toLocaleString() }}</button>
      </li></ol>
      <OperationPanel v-if="selectedHistoryOperation" :operation-id="selectedHistoryOperation" :job-log="selectedHistoryKind === 'scripts.online_install'" />
      <nav v-if="history && history.total > 20" class="catalog-pagination body-6" aria-label="在线脚本处理历史分页">
        <button class="button-sm" type="button" :disabled="historyLoading || historyPage <= 1" @click="changeHistory(historyKind, historyPage - 1)">上一页</button><span>{{ historyPage }}</span>
        <button class="button-sm" type="button" :disabled="historyLoading || historyPage * 20 >= history.total" @click="changeHistory(historyKind, historyPage + 1)">下一页</button>
      </nav>
    </div>
    <div class="tab-panel history-panel job-history" v-show="activeTab === 'records'">
      <div class="list-meta-bar"><span>只显示当前账户在本机保存的记录；查看记录不会重新导入、刷新或安装。</span></div>
      <ul v-if="requestHistory.length" class="history-list"><li v-for="item in requestHistory" :key="item.request_id">
        <button class="history-entry" type="button" :aria-expanded="selectedHistoryRequest?.request_id === item.request_id" @click="selectedHistoryRequest = selectedHistoryRequest?.request_id === item.request_id ? null : item">{{ targetLabels[item.target ?? ''] ?? item.target ?? '在线脚本操作' }} · {{ statusLabel(item.status) }} · {{ item.request_id }}</button>
      </li></ul>
      <p v-else class="body-6">此浏览器没有已保存的在线脚本操作记录。</p>
      <OperationPanel v-if="selectedHistoryRequest" :request-id="selectedHistoryRequest.request_id" :job-log="selectedHistoryRequest.target === 'scripts.online_install'" @reference-change="loadReference" />
    </div>
    <div class="tab-panel" v-show="activeTab === 'catalog'">
    <template v-if="catalog && !error">
      <nav v-if="categoryChips.length" class="category-chips" aria-label="按分类筛选">
        <button type="button" class="category-chip" :class="{ active: !selection.category }" :aria-pressed="!selection.category" @click="chooseCategory('')">全部</button>
        <button v-for="chip in categoryChips" :key="chip.value" type="button" class="category-chip" :class="{ active: selection.category === chip.value }" :aria-pressed="selection.category === chip.value" @click="chooseCategory(chip.value)">{{ chip.value }} <span class="category-count">{{ chip.count }}</span></button>
      </nav>
      <p v-if="!catalog.items.length" class="body-6 empty-catalog">{{ selection.q || selection.category ? '没有符合条件的在线脚本' : '目录为空' }}</p>
      <ul class="online-list" aria-label="在线脚本列表">
        <li v-for="script in catalog.items" :key="script.id" class="online-card">
          <div class="online-card-main">
            <div class="script-heading"><h2 class="title-3">{{ script.name }}</h2><span v-if="script.category" class="script-category caption-2">{{ script.category }}</span><span class="script-type caption-2">{{ script.type === 'raw' ? '单文件' : 'Git 仓库' }}</span></div>
            <p class="body-6 online-card-meta">{{ script.link_name }} · {{ script.task_count }} 个任务模板</p>
          </div>
          <button class="button-sm" type="button" @click="openScript(script)">查看详情与安装</button>
            <div v-show="expandedScript === script.id" class="online-modal-backdrop" @click.self="expandedScript = null">
            <section class="online-modal" role="dialog" aria-modal="true" :aria-label="`${script.name}安装与导入`">
              <header class="online-modal-heading">
                <div><h2 class="title-2">{{ script.name }}</h2><p class="caption-2">{{ script.category ? `${script.category} · ` : '' }}{{ script.link_name }} · {{ script.task_count }} 个任务模板</p></div>
                <button class="icon-button" type="button" aria-label="关闭脚本详情" @click="expandedScript = null">×</button>
              </header>
              <nav class="online-modal-tabs" role="tablist" aria-label="脚本详情导航">
                <button type="button" role="tab" :aria-selected="onlineModalTab === 'install'" @click="onlineModalTab = 'install'">安装说明</button>
                <button type="button" role="tab" :aria-selected="onlineModalTab === 'tasks'" @click="onlineModalTab = 'tasks'">任务模板 <span>{{ script.tasks.length }}</span></button>
              </nav>
              <div class="online-modal-body">
                <div v-show="onlineModalTab === 'install'" class="online-modal-pane">
                  <a v-if="script.doc_link" class="doc-link body-6" :href="script.doc_link" target="_blank" rel="noreferrer">查看文档 <ExternalLink :size="14" aria-hidden="true" /></a>
                  <div v-if="script.install" class="install-command"><h3 class="title-3">安装命令</h3><pre class="task-command"><code>{{ script.install }}</code></pre></div>
                  <p v-else class="body-6">该脚本没有安装命令，可直接下载脚本文件。</p>
                  <p v-if="runtimeIssue(installRuntime(script))" :id="`install-compatibility-${script.id}`" class="body-6" role="status">{{ runtimeIssue(installRuntime(script)) }}</p>
                  <div class="install-actions"><button class="button-sm" type="button" :aria-describedby="runtimeIssue(installRuntime(script)) ? `install-compatibility-${script.id}` : undefined" :disabled="writing || installActive || !!reference || installRuntime(script)?.status === 'unsupported'" @click="installConfirm = script"><Download :size="18" aria-hidden="true" />{{ script.install ? '下载并执行安装命令' : '下载脚本' }}</button></div>
                </div>
                <div v-show="onlineModalTab === 'tasks'" class="online-modal-pane">
                  <p v-if="!script.tasks.length" class="body-6">该脚本没有可导入的任务模板。</p>
                  <ul v-if="script.tasks.length" class="task-list">
                    <li v-for="(task, index) in script.tasks" :key="`${script.id}-${index}`">
                      <label class="task-choice body-5"><input v-if="taskUnsupported(task.command)" type="checkbox" disabled :aria-describedby="`template-compatibility-${script.id}-${index}`" /><input v-else v-model="selectedTasks[script.id]" type="checkbox" :value="index + 1" :disabled="writing || !!reference" :aria-describedby="runtimeIssue(taskRuntime(task.command)) ? `template-compatibility-${script.id}-${index}` : undefined" /><span>{{ task.name }}</span></label>
                      <p v-if="runtimeIssue(taskRuntime(task.command))" :id="`template-compatibility-${script.id}-${index}`" class="body-6">{{ runtimeIssue(taskRuntime(task.command)) }}</p>
                      <p class="body-6 task-cron">{{ task.cron || '手动执行' }}<span v-if="task.config_path"> · 配置 {{ task.config_path }}</span></p>
                      <pre class="task-command"><code>{{ task.command }}</code></pre>
                      <p v-if="task.variable_keys.length" class="body-6 variable-keys">变量：{{ task.variable_keys.join('、') }}</p>
                      <p v-if="task.remark" class="body-6 task-remark">{{ task.remark }}</p>
                    </li>
                  </ul>
                  <div v-if="script.tasks.length" class="task-import-actions">
                    <label class="enable-on-import body-6"><input v-model="enableTasks[script.id]" type="checkbox" :disabled="writing || !!reference" />导入后立即启用</label>
                    <button class="button-sm" type="button" :disabled="!importableIndexes(script).length || writing || !!reference" @click="submitTaskImport(script)">{{ writing && reference?.target === taskImportTarget ? '正在导入' : '导入所选任务' }}</button>
                  </div>
                </div>
              </div>
            </section>
          </div>
        </li>
      </ul>
      <nav v-if="catalog.total" class="catalog-pagination body-6" aria-label="在线脚本分页">
        <span>{{ selection.page }} / {{ pages }}</span>
        <button class="icon-button" type="button" title="上一页" aria-label="上一页" :disabled="selection.page <= 1" @click="router.replace(target(selection.page - 1, selection.q, selection.category))"><ChevronLeft :size="18" aria-hidden="true" /></button>
        <button class="icon-button" type="button" title="下一页" aria-label="下一页" :disabled="selection.page >= pages" @click="router.replace(target(selection.page + 1, selection.q, selection.category))"><ChevronRight :size="18" aria-hidden="true" /></button>
      </nav>
    </template>
    </div>
    <ConfirmDialog v-if="installConfirm && catalog" title="安装在线脚本" target-label="安装目标" :target="installConfirm.link_name" :version="catalog.source.version" confirm-label="开始安装" :disabled="writing || installActive || installRuntime(installConfirm)?.status === 'unsupported'" @cancel="installConfirm = null" @confirm="submitInstall"><p class="body-6">{{ installConfirm.name }}</p><p v-if="runtimeIssue(installRuntime(installConfirm))" class="body-6" role="status">{{ runtimeIssue(installRuntime(installConfirm)) }}</p><p v-if="installConfirm.install" class="body-6">以下命令将在运行面板的设备上执行。请确认你信任此脚本来源。</p><pre v-if="installConfirm.install" class="task-command"><code>{{ installConfirm.install }}</code></pre></ConfirmDialog>
  </section>
</template>

<style scoped>
.online-scripts { min-width: 0; }
.tab-panel { display: grid; gap: 12px; min-width: 0; }
.history-panel { padding-top: 4px; }
.catalog-meta { overflow-wrap: anywhere; color: #60646c; }
.catalog-meta { margin: 0; color: var(--muted); font-size: 13px; }
.source-dialog-field { display: grid; gap: 8px; }
.source-dialog-field label { font-weight: 600; }
.source-select-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.source-select-row select { flex: 1 1 220px; min-width: 0; min-height: 40px; }
.category-chips { display: flex; flex-wrap: wrap; gap: 8px; margin: 0 0 14px; padding: 2px 0; }
.category-chip { display: inline-flex; align-items: center; gap: 6px; min-height: 34px; padding: 5px 12px; border: 1px solid var(--line-strong); border-radius: 999px; background: var(--surface); color: var(--ink-soft); font-size: 13px; line-height: 18px; cursor: pointer; max-width: 100%; overflow-wrap: anywhere; }
.category-chip:hover:not(:disabled) { border-color: #aeb9d4; background: #fafbff; }
.category-chip.active { border-color: var(--primary); background: var(--primary-wash); color: var(--primary-deep); font-weight: 600; }
.category-count { color: var(--muted); font-size: 12px; }
.category-chip.active .category-count { color: var(--primary-deep); }
.online-list, .task-list { margin: 0; padding: 0; list-style: none; }
.online-list { display: grid; gap: 10px; }
.online-card { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 12px 16px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); box-shadow: 0 1px 2px rgba(24, 32, 45, .04); }
.online-card-main { min-width: 0; display: grid; gap: 3px; }
.online-card-meta { color: var(--muted); overflow-wrap: anywhere; }
.online-modal-backdrop { position: fixed; inset: 0; z-index: 80; display: grid; place-items: center; padding: 16px; overflow-y: auto; overscroll-behavior: contain; background: rgba(24, 32, 45, .35); }
.online-modal { display: grid; grid-template-rows: auto auto minmax(0, 1fr); width: min(100%, 680px); max-height: calc(100dvh - 32px); overflow: hidden; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 20px 50px -12px rgba(24, 32, 45, .32); }
.online-modal-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.online-modal-heading p { margin: 2px 0 0; color: var(--muted); }
.online-modal-body { display: grid; align-content: start; gap: 12px; min-height: 0; padding: 14px 16px 16px; overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; }
.online-modal-tabs { display: flex; flex-wrap: nowrap; gap: 4px; width: calc(100% - 32px); margin: 12px 16px 0; padding: 4px; overflow-x: auto; border: 1px solid var(--line); border-radius: 12px; background: #fafbfe; scrollbar-width: none; }
.online-modal-tabs::-webkit-scrollbar { display: none; }
.online-modal-tabs button { flex: 0 0 auto; min-height: 34px; padding: 6px 12px; border: 0; border-radius: 8px; background: transparent; box-shadow: none; color: var(--muted); font-size: 13px; font-weight: 650; }
.online-modal-tabs button[aria-selected="true"] { background: var(--primary); color: #fff; }
.online-modal-tabs button span { opacity: .72; }
.online-modal-pane { display: grid; align-content: start; gap: 12px; min-width: 0; }
@media (max-width: 640px) { .online-card { flex-wrap: wrap; } .online-card > button { width: 100%; } }
.job-history { margin-top: 24px; border-top: 1px solid #dfe2e7; padding-top: 16px; }
.job-history summary { cursor: pointer; }
.history-list { margin: 12px 0; padding-left: 20px; }
.history-list li { padding: 12px 0; border-top: 1px solid #eceef1; }
.history-entry { border: 0; background: transparent; padding: 0; text-align: left; cursor: pointer; }
.script-heading { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px 10px; }
.script-heading h2 { margin: 0; min-width: 0; overflow-wrap: anywhere; }
.script-type, .script-category { color: #60646c; }
.script-category { padding: 1px 7px; border: 1px solid var(--line); border-radius: 999px; background: #f7f8fc; }
.doc-link { display: inline-flex; align-items: center; gap: 6px; }
.task-list { margin-top: 14px; }
.task-list > li { border-top: 1px solid #eceef1; padding: 12px 0; }
.task-list h3, .task-list p { margin: 0 0 6px; }
.task-choice, .enable-on-import { display: flex; align-items: flex-start; gap: 8px; min-width: 0; }
.task-choice { margin-bottom: 8px; }
.task-choice span { min-width: 0; overflow-wrap: anywhere; }
.task-import-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; padding-top: 8px; }
.install-command { margin-top: 14px; }
.install-command h3 { margin: 0 0 8px; }
.install-actions { display: flex; flex-wrap: wrap; gap: 12px; margin-top: 12px; }
.task-cron, .variable-keys, .task-remark { color: #60646c; overflow-wrap: anywhere; }
.task-command { margin: 8px 0; padding: 10px; max-width: 100%; overflow: auto; border: 1px solid #dfe2e7; border-radius: 4px; background: #f7f8fa; color: #20242a; white-space: pre-wrap; overflow-wrap: anywhere; }
.task-command code { font: inherit; }
.catalog-pagination { display: flex; align-items: center; justify-content: flex-end; gap: 12px; border-top: 1px solid #dfe2e7; padding-top: 16px; }
.empty-catalog { color: #60646c; }


.source-add-box { padding: 12px; border: 1px solid var(--line); border-radius: 10px; background: #fafbfe; }
.source-add-fields { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; }
.source-add-fields input { width: 100%; min-width: 0; min-height: 40px; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; font-size: 13px; }
.source-add-box .caption-2 { margin: 6px 0 0; color: #6b7280; }

</style>
