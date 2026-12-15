<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ChevronLeft, ChevronRight, Download, ExternalLink, RefreshCw, Search } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import OperationPanel from '../components/OperationPanel.vue'
import { importOnlineTasks, installOnlineScript, listOnlineScripts, refreshOnlineScripts, type OnlineCatalog, type OnlineScript } from '../online-scripts'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const catalog = ref<OnlineCatalog | null>(null)
const error = ref('')
const storageError = ref('')
const loading = ref(false)
const writing = ref(false)
const search = ref('')
const reference = ref<StoredReference | null>(null)
const installReference = ref<StoredReference | null>(null)
const installConfirm = ref<OnlineScript | null>(null)
const selectedTasks = ref<Record<string, number[]>>({})
const enableTasks = ref<Record<string, boolean>>({})
const lastImport = ref('')
const selection = ref({ page: 1, q: '' })
const pages = computed(() => Math.max(1, Math.ceil((catalog.value?.total ?? 0) / 20)))
const installActive = computed(() => installReference.value !== null && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(installReference.value.status ?? 'unknown'))
let controller: AbortController | null = null
let generation = 0

function target(page = 1, q = '') { return { path: '/online-scripts', query: { ...(page > 1 ? { page: String(page) } : {}), ...(q ? { q } : {}) } } }
function message(cause: unknown) { return cause instanceof ApiError ? cause.message : '在线脚本请求未确认，请查询原请求。' }
function current(instance: string, subject: string, sessionSnapshot: unknown) {
  return session.authenticated && session.instanceId === instance && session.session?.subject === subject && session.session === sessionSnapshot
}

async function load() {
  generation++
  const epoch = generation
  controller?.abort()
  catalog.value = null
  error.value = ''
  let page = 1
  let q = ''
  try {
    const url = new URL(route.fullPath, 'http://panel.invalid')
    const entries = [...url.searchParams.entries()]
    if (new Set(entries.map(([key]) => key)).size !== entries.length || entries.some(([key]) => key !== 'page' && key !== 'q')) throw new Error('query')
    q = url.searchParams.get('q') ?? ''
    const rawPage = url.searchParams.get('page')
    if (rawPage !== null) {
      if (!/^[1-9]\d{0,6}$/.test(rawPage) || Number(rawPage) > 1000000) throw new Error('page')
      page = Number(rawPage)
    }
  } catch { error.value = '在线脚本查询参数无效。'; return }
  selection.value = { page, q }
  search.value = q
  if (!session.authenticated) return
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot?.subject
  if (!instance || !sessionSnapshot || !subject) return
  controller = new AbortController()
  const signal = controller.signal
  const valid = () => epoch === generation && !signal.aborted && current(instance, subject, sessionSnapshot)
  loading.value = true
  try {
    const value = await listOnlineScripts(page, 20, q, signal)
    if (!valid()) return
    catalog.value = value
    for (const script of value.items) {
      selectedTasks.value[script.id] ??= []
      enableTasks.value[script.id] ??= false
    }
    if (page > pages.value) void router.replace(target(pages.value, q))
  } catch (cause) { if (valid()) error.value = message(cause) }
  finally { if (valid()) loading.value = false }
}

function loadReference() {
  reference.value = null
  installReference.value = null
  if (!session.instanceId || !session.session) return
  try {
    const references = listReferences(session.instanceId, session.session.subject)
    installReference.value = references.filter(item => item.target === 'scripts.online_install').at(-1) ?? null
    reference.value = references.find(item => ['scripts.online_refresh', 'online_scripts.tasks.import'].includes(item.target ?? '')
      && ['pending', 'accepted', 'queued', 'running', 'unknown'].includes(item.status ?? 'unknown')) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}

async function submitInstall() {
  const script = installConfirm.value
  const catalogVersion = catalog.value?.source.version
  if (!script || !catalogVersion || writing.value || installActive.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot.subject
  const next: StoredReference = { ...newRequestRef(), target: 'scripts.online_install', status: 'unknown' }
  try { saveReference(instance, subject, next) }
  catch (cause) { storageError.value = message(cause); return }
  installReference.value = next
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
  } catch (cause) {
    if (!current(instance, subject, sessionSnapshot)) return
    error.value = cause instanceof ApiError && cause.code === 'stale_version' ? '在线脚本目录已变化，请刷新后重新安装。' : message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'stale_version', 'install_active', 'queue_full', 'service_stopping', 'not_found'].includes(cause.code ?? '')) {
      try {
        updateReference(instance, subject, next.request_id, { status: 'rejected' })
        installReference.value = { ...next, status: 'rejected' }
      } catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, subject, sessionSnapshot)) writing.value = false
  }
}

async function submitTaskImport(script: OnlineScript) {
  const indexes = selectedTasks.value[script.id] ?? []
  if (!indexes.length || writing.value || reference.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const sessionSnapshot = session.session
  const subject = sessionSnapshot.subject
  const next: StoredReference = { ...newRequestRef(), target: 'online_scripts.tasks.import', status: 'unknown' }
  try { saveReference(instance, subject, next) }
  catch (cause) { storageError.value = message(cause); return }
  reference.value = next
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
    reference.value = null
    lastImport.value = `已导入 ${result.imported} 个任务，跳过 ${result.skipped} 个重复任务。`
    selectedTasks.value[script.id] = []
  } catch (cause) {
    if (!current(instance, subject, sessionSnapshot)) return
    error.value = cause instanceof ApiError && cause.code === 'stale_version' ? '在线脚本目录已变化，请刷新后重新选择任务。' : message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'stale_version', 'not_found'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, next.request_id, { status: 'rejected' }); reference.value = null }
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
    await load()
  } catch (cause) {
    if (!current(instance, subject, sessionSnapshot)) return
    error.value = message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'refresh_active', 'queue_full', 'service_stopping'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, next.request_id, { status: 'rejected' }); reference.value = null }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, subject, sessionSnapshot)) writing.value = false
  }
}

function searchCatalog() { void router.replace(target(1, search.value.trim())) }
watch(() => route.fullPath, () => { void load() }, { immediate: true })
watch([() => session.instanceId, () => session.session], () => { controller?.abort(); writing.value = false; loadReference(); void load() }, { flush: 'sync' })
watch(() => reference.value?.status, status => { if (status && !['pending', 'accepted', 'queued', 'running', 'unknown'].includes(status)) reference.value = null })
onBeforeUnmount(() => { generation++; controller?.abort() })
defineExpose({ refresh: load })
</script>

<template>
  <section class="online-scripts" aria-labelledby="online-scripts-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <h1 id="online-scripts-title" class="heading-6">在线脚本</h1>
      <button class="icon-button" type="button" title="同步脚本目录" aria-label="同步脚本目录" :disabled="loading || writing || !!reference" @click="submitRefresh"><RefreshCw :size="18" aria-hidden="true" /></button>
    </div>
    <p v-if="catalog" class="catalog-meta body-6">{{ catalog.total }} 个脚本 · 版本 {{ catalog.source.version.slice(0, 12) }} · {{ catalog.source.last_synced_at ? new Date(catalog.source.last_synced_at).toLocaleString() : '尚未同步' }}</p>
    <p v-if="catalog?.source.sync_message && catalog.source.sync_status !== 'succeeded'" class="error body-6" role="status">{{ catalog.source.sync_message }}</p>
    <form class="catalog-search" role="search" @submit.prevent="searchCatalog">
      <div class="field"><label for="online-script-search">搜索脚本</label><input id="online-script-search" v-model="search" type="search" autocomplete="off" :disabled="loading" /></div>
      <button class="button-sm" type="submit" :disabled="loading"><Search :size="18" aria-hidden="true" />搜索</button>
    </form>
    <p v-if="loading" class="body-6" role="status">正在读取在线脚本目录</p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <p v-if="lastImport" class="success body-6" role="status">{{ lastImport }}</p>
    <p v-if="reference" class="body-6">刷新作业状态可在原操作中查询；结果未知时不会自动重发。</p>
    <OperationPanel v-if="reference" :request-id="reference.request_id" @reference-change="loadReference" />
    <OperationPanel v-if="installReference" :request-id="installReference.request_id" job-log @reference-change="loadReference" />
    <template v-if="catalog && !error && !loading">
      <p v-if="!catalog.items.length" class="body-6 empty-catalog">{{ selection.q ? '没有符合条件的在线脚本' : '目录为空' }}</p>
      <ul class="online-list" aria-label="在线脚本列表">
        <li v-for="script in catalog.items" :key="script.id">
          <div class="script-heading"><h2 class="title-2">{{ script.name }}</h2><span class="script-type caption-2">{{ script.type === 'raw' ? '单文件' : 'Git 仓库' }}</span></div>
          <p class="body-6">{{ script.link_name }} · {{ script.task_count }} 个任务模板</p>
          <a v-if="script.doc_link" class="doc-link body-6" :href="script.doc_link" target="_blank" rel="noreferrer">查看文档 <ExternalLink :size="14" aria-hidden="true" /></a>
          <div v-if="script.install" class="install-command"><h3 class="title-3">安装命令</h3><pre class="task-command"><code>{{ script.install }}</code></pre></div>
          <div class="install-actions"><button class="button-sm" type="button" :disabled="writing || installActive || !!reference" @click="installConfirm = script"><Download :size="18" aria-hidden="true" />{{ script.install ? '下载并执行安装命令' : '下载脚本' }}</button></div>
          <ul v-if="script.tasks.length" class="task-list">
            <li v-for="(task, index) in script.tasks" :key="`${script.id}-${index}`">
              <label class="task-choice body-5"><input v-model="selectedTasks[script.id]" type="checkbox" :value="index + 1" :disabled="writing || !!reference" /><span>{{ task.name }}</span></label>
              <p class="body-6 task-cron">{{ task.cron || '手动执行' }}<span v-if="task.config_path"> · 配置 {{ task.config_path }}</span></p>
              <pre class="task-command"><code>{{ task.command }}</code></pre>
              <p v-if="task.variable_keys.length" class="body-6 variable-keys">变量：{{ task.variable_keys.join('、') }}</p>
              <p v-if="task.remark" class="body-6 task-remark">{{ task.remark }}</p>
            </li>
          </ul>
          <div v-if="script.tasks.length" class="task-import-actions">
            <label class="enable-on-import body-6"><input v-model="enableTasks[script.id]" type="checkbox" :disabled="writing || !!reference" />导入后立即启用</label>
            <button class="button-sm" type="button" :disabled="!(selectedTasks[script.id]?.length) || writing || !!reference" @click="submitTaskImport(script)">{{ writing && reference?.target === 'online_scripts.tasks.import' ? '正在导入' : '导入所选任务' }}</button>
          </div>
        </li>
      </ul>
      <nav v-if="catalog.total" class="catalog-pagination body-6" aria-label="在线脚本分页">
        <span>{{ selection.page }} / {{ pages }}</span>
        <button class="icon-button" type="button" title="上一页" aria-label="上一页" :disabled="selection.page <= 1" @click="router.replace(target(selection.page - 1, selection.q))"><ChevronLeft :size="18" aria-hidden="true" /></button>
        <button class="icon-button" type="button" title="下一页" aria-label="下一页" :disabled="selection.page >= pages" @click="router.replace(target(selection.page + 1, selection.q))"><ChevronRight :size="18" aria-hidden="true" /></button>
      </nav>
    </template>
    <ConfirmDialog v-if="installConfirm && catalog" title="确认在线脚本安装" target-label="安装目标" :target="installConfirm.link_name" :version="catalog.source.version" confirm-label="开始安装" :disabled="writing || installActive" @cancel="installConfirm = null" @confirm="submitInstall"><p class="body-6">{{ installConfirm.name }}</p><pre v-if="installConfirm.install" class="task-command"><code>{{ installConfirm.install }}</code></pre></ConfirmDialog>
  </section>
</template>

<style scoped>
.online-scripts { min-width: 0; }
.catalog-meta { overflow-wrap: anywhere; color: #60646c; }
.catalog-search { display: flex; align-items: end; gap: 12px; margin: 18px 0; }
.catalog-search .field { flex: 1; min-width: 0; margin: 0; }
.online-list, .task-list { margin: 0; padding: 0; list-style: none; }
.online-list > li { border-top: 1px solid #dfe2e7; padding: 20px 0; }
.script-heading { display: flex; align-items: baseline; flex-wrap: wrap; gap: 8px 12px; }
.script-heading h2 { margin: 0; min-width: 0; overflow-wrap: anywhere; }
.script-type { color: #60646c; }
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
@media (max-width: 420px) { .catalog-search { align-items: stretch; flex-direction: column; } .catalog-search button { align-self: flex-end; } }
</style>
