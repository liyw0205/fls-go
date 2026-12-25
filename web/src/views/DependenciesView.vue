<script setup lang="ts">
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Download, ExternalLink, RefreshCw, Search, Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { installPackage, installRuntime, listEnvironmentJobs, listPackages, listRuntimes, validPackageRequirement, type PackagePage, type Runtime } from '../dependencies'
import type { Job } from '../models'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'

const session = useSessionStore()
const runtimes = ref<Runtime[]>([])
const packages = ref<PackagePage | null>(null)
const activeTab = ref<'runtimes'|'packages'|'history'>('runtimes')
const history = ref<Job[]>([])
const historyKind = ref('dependencies.install')
const historyPage = ref(1)
const historyTotal = ref(0)
const historyLoading = ref(false)
const historyError = ref('')
const loading = ref(false)
const uiSpin = useOperationSpin(loading)
const writing = ref(false)
const error = ref('')
const packageError = ref('')
const storageError = ref('')
const search = ref('')
const query = ref('')
const page = ref(1)
const packageInput = ref('')
const selected = ref<{ requestId?: string; operationId?: string } | null>(null)
const references = ref<StoredReference[]>([])
const confirmation = ref<{ kind: 'package' | 'runtime'; name: string; action: 'install' | 'uninstall' } | null>(null)
const labels: Record<string, string> = { queued: '排队中', running: '运行中', succeeded: '已成功', failed: '已失败', cancelled: '已取消', partial: '部分完成', unknown: '结果未知' }
const runtimeLabels = { available: '可用', missing: '未安装', error: '检测异常' }
const pending = computed(() => references.value.find(item => ['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown'].includes(item.status ?? 'unknown')))
const pages = computed(() => Math.max(1, Math.ceil((packages.value?.total ?? 0) / 20)))
const historyPages = computed(() => Math.max(1, Math.ceil(historyTotal.value / 20)))
const blocked = computed(() => loading.value || writing.value || !!pending.value || !!storageError.value || !session.authenticated)
let controller: AbortController | null = null
let historyController: AbortController | null = null
let writeController: AbortController | null = null
let generation = 0
let historyGeneration = 0
let disposed = false

function message(cause: unknown) { return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '无法加载运行环境信息，请刷新后重试。' }
function current(instance: string, snapshot: unknown) { return !disposed && session.instanceId === instance && session.session === snapshot && session.authenticated }

function loadReferences() {
  if (!session.instanceId || !session.session) return
  try {
    references.value = listReferences(session.instanceId, session.session.subject).filter(item => ['dependencies.install', 'runners.install'].includes(item.target ?? ''))
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}

async function loadHistory() {
  const epoch = ++historyGeneration
  historyController?.abort()
  if (!session.authenticated || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const snapshot = session.session
  historyController = new AbortController()
  const signal = historyController.signal
  const valid = () => epoch === historyGeneration && !signal.aborted && current(instance, snapshot)
  historyLoading.value = true
  historyError.value = ''
  try {
    const result = await listEnvironmentJobs(historyKind.value, historyPage.value, signal)
    if (!valid()) return
    history.value = result.items
    historyPage.value = result.page
    historyTotal.value = result.total
  } catch (cause) {
    if (valid()) { history.value = []; historyTotal.value = 0; historyError.value = message(cause) }
  } finally { if (valid()) historyLoading.value = false }
}

async function load(includeRuntimes = true) {
  const epoch = ++generation
  controller?.abort()
  if (!session.authenticated || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const snapshot = session.session
  controller = new AbortController()
  const signal = controller.signal
  const valid = () => epoch === generation && !signal.aborted && current(instance, snapshot)
  loading.value = true
  error.value = ''
  packageError.value = ''
  const results = await Promise.allSettled([
    includeRuntimes ? listRuntimes(signal) : Promise.resolve(runtimes.value),
    listPackages(page.value, 20, query.value, signal),
  ])
  if (!valid()) return
  const [runtimeResult, packageResult] = results
  if (runtimeResult.status === 'fulfilled') runtimes.value = runtimeResult.value
  else { runtimes.value = []; error.value = message(runtimeResult.reason) }
  if (packageResult.status === 'fulfilled') { packages.value = packageResult.value; page.value = packageResult.value.page }
  else { packages.value = null; packageError.value = packageResult.reason instanceof ApiError && packageResult.reason.code === 'python_unavailable' ? 'Python 或 pip 不可用，请先检查运行环境。' : message(packageResult.reason) }
  loading.value = false
}

async function submit() {
  const input = confirmation.value
  if (!input || blocked.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const snapshot = session.session
  const subject = snapshot.subject
  const reference: StoredReference = { ...newRequestRef(), target: input.kind === 'package' ? 'dependencies.install' : 'runners.install', status: 'unknown' }
  try { saveReference(instance, subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  loadReferences()
  selected.value = { requestId: reference.request_id }
  confirmation.value = null
  writing.value = true
  error.value = ''
  writeController = new AbortController()
  try {
    const result = input.kind === 'package'
      ? await installPackage(input.action, input.name, reference, writeController.signal)
      : await installRuntime(input.name, reference, writeController.signal)
    if (!current(instance, snapshot)) return
    updateReference(instance, subject, reference.request_id, { operation_id: result.operation.id, status: result.operation.state })
    selected.value = { requestId: reference.request_id }
    packageInput.value = ''
  } catch (cause) {
    if (!current(instance, snapshot)) return
    error.value = cause instanceof ApiError && cause.code === 'install_active' ? '该目标已有正在运行或结果尚未确认的安装，请先查看安装记录。' : message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'install_active', 'queue_full', 'service_stopping', 'not_found', 'python_unavailable'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, reference.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, snapshot)) { writing.value = false; loadReferences(); void loadHistory() }
  }
}

function changed() {
  const wasPending = !!pending.value
  loadReferences()
  void loadHistory()
  if (wasPending && !pending.value) void load()
}
function refresh() { void load(); void loadHistory() }
function findPackages() { query.value = search.value.trim(); page.value = 1; void load(false) }
function changePage(value: number) { page.value = value; void load(false) }
function changeHistoryPage(value: number) { historyPage.value = value; void loadHistory() }
function openJob(job: Job) { selected.value = { operationId: job.operation_id } }
function preparePackage() {
  const name = packageInput.value.trim()
  if (!validPackageRequirement(name)) { error.value = '请输入正确的包名，可带方括号附加项和版本范围。'; return }
  confirmation.value = { kind: 'package', name, action: 'install' }
}

watch([() => session.instanceId, () => session.session], () => {
  controller?.abort(); historyController?.abort(); writeController?.abort(); generation++; historyGeneration++
  writing.value = false; loading.value = false; historyLoading.value = false; confirmation.value = null
  historyPage.value = 1; historyTotal.value = 0; historyError.value = ''; packageInput.value = ''
  references.value = []; selected.value = null; history.value = []; runtimes.value = []; packages.value = null
  loadReferences()
  if (pending.value) selected.value = { requestId: pending.value.request_id }
  refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; generation++; historyGeneration++; controller?.abort(); historyController?.abort(); writeController?.abort() })
defineExpose({ refresh })
</script>

<template>
  <section class="dependencies" aria-labelledby="dependencies-title" :aria-busy="loading || writing">
    <div class="section-heading"><h1 id="dependencies-title" class="heading-6">运行环境</h1><div class="heading-toolbar"><button class="icon-button" type="button" title="重新检测" aria-label="重新检测" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button></div></div>
    <p v-if="error || storageError" class="error body-6" role="alert">{{ error || storageError }}</p>
    <p v-if="loading" class="body-6" role="status">正在检查运行环境并加载 Python 包</p>
    <nav class="page-tabs" role="tablist" aria-label="运行环境功能">
      <button type="button" role="tab" :aria-selected="activeTab === 'runtimes'" @click="activeTab = 'runtimes'">运行环境</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'packages'" @click="activeTab = 'packages'">Python 包</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'history'" @click="activeTab = 'history'">安装记录</button>
    </nav>
    <div v-show="activeTab === 'runtimes'" class="tab-panel">
    <section class="dependency-section" aria-labelledby="runtimes-title"><h2 id="runtimes-title" class="title-2">运行环境</h2>
      <div class="runtime-list"><div v-for="item in runtimes" :key="item.name" class="runtime-row"><div><h3 class="title-3">{{ item.label }}</h3><span class="body-6" :data-state="item.status">{{ runtimeLabels[item.status] }}</span></div><div class="runtime-version"><span class="body-6">{{ item.version || item.error || '未找到可用程序' }}</span><span v-if="item.command" class="mono caption-2">{{ item.command }}</span></div><button v-if="item.status === 'missing' && item.install_supported" class="button-sm" type="button" :disabled="blocked" @click="confirmation = { kind: 'runtime', name: item.name, action: 'install' }"><Download :size="18" aria-hidden="true" />安装</button><a v-else-if="item.status === 'missing' && item.manual_url" :href="item.manual_url" target="_blank" rel="noopener noreferrer" class="manual-link body-5"><ExternalLink :size="16" aria-hidden="true" />官方下载</a></div></div>
    </section>
    </div>
    <div v-show="activeTab === 'packages'" class="tab-panel">
    <section class="dependency-section" aria-labelledby="packages-title"><div class="section-heading"><h2 id="packages-title" class="title-2">Python 包</h2><span v-if="packages" class="caption-2">{{ packages.total }} 个包</span></div>
      <form class="package-install" @submit.prevent="preparePackage"><div class="field"><label for="dependency-name">包名与版本</label><input id="dependency-name" v-model="packageInput" autocomplete="off" maxlength="200" placeholder="requests[socks]>=2,<3" :disabled="blocked" /></div><button type="submit" class="primary-button button-sm" :disabled="blocked || !packageInput.trim()"><Download :size="18" aria-hidden="true" />安装包</button></form>
      <form class="filter-bar package-search" role="search" @submit.prevent="findPackages"><label class="sr-only" for="dependency-search">搜索已安装包</label><input id="dependency-search" type="search" v-model="search" placeholder="搜索已安装包名称" maxlength="200" :disabled="loading" /><button type="submit" class="button-sm" :disabled="loading"><Search :size="15" aria-hidden="true" />搜索</button></form>
      <p v-if="packageError" class="error body-6" role="status">{{ packageError }}</p>
      <template v-if="packages"><div class="package-list"><div v-for="item in packages.items" :key="item.name" class="package-row"><span class="body-5">{{ item.name }}</span><span class="mono body-6">{{ item.version }}</span><button class="icon-button" type="button" :title="`卸载 ${item.name}`" :aria-label="`卸载 ${item.name}`" :disabled="blocked" @click="confirmation = { kind: 'package', name: item.name, action: 'uninstall' }"><Trash2 :size="18" aria-hidden="true" /></button></div></div><p v-if="!packages.items.length" class="body-6">{{ query ? '没有匹配的包' : '当前环境没有已安装的包' }}</p><div class="pagination"><button class="icon-button" type="button" title="上一页" aria-label="上一页" :disabled="loading || page <= 1" @click="changePage(page - 1)"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="caption-2">{{ page }} / {{ pages }}</span><button class="icon-button" type="button" title="下一页" aria-label="下一页" :disabled="loading || page >= pages" @click="changePage(page + 1)"><ChevronRight :size="18" aria-hidden="true" /></button></div></template>
    </section>
    </div>
    <div v-show="activeTab === 'history'" class="tab-panel">
    <section class="dependency-section" aria-labelledby="install-history-title">
      <div class="history-heading"><h2 id="install-history-title" class="title-2">安装与卸载历史</h2></div>
      <div class="filter-bar history-filter-bar"><label class="body-6" for="dependency-history-kind">记录类型</label><select id="dependency-history-kind" v-model="historyKind" aria-label="历史类型" :disabled="historyLoading" @change="changeHistoryPage(1)"><option value="dependencies.install">Python 包</option><option value="runners.install">运行环境</option></select></div>
      <button v-if="pending" type="button" class="button-sm" @click="selected = { requestId: pending.request_id }"><Search :size="18" aria-hidden="true" />查看未确认的安装</button>
      <p v-if="historyError" class="error body-6" role="status">{{ historyError }}</p><p v-else-if="historyLoading" class="body-6" role="status">正在加载记录</p><p v-else-if="!history.length" class="body-6">暂无记录</p>
      <ol v-if="history.length" class="install-history"><li v-for="job in history" :key="job.id"><button type="button" class="history-link" @click="openJob(job)"><span class="body-5">{{ job.kind === 'runners.install' ? '运行环境' : 'Python 包' }} · {{ job.resource_id }}</span><span class="caption-2">{{ labels[job.status] }} · {{ new Date(job.created_at).toLocaleString() }}</span></button></li></ol>
      <div v-if="historyTotal" class="pagination"><button class="icon-button" type="button" title="历史上一页" aria-label="历史上一页" :disabled="historyLoading || historyPage <= 1" @click="changeHistoryPage(historyPage - 1)"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="caption-2">{{ historyPage }} / {{ historyPages }}</span><button class="icon-button" type="button" title="历史下一页" aria-label="历史下一页" :disabled="historyLoading || historyPage >= historyPages" @click="changeHistoryPage(historyPage + 1)"><ChevronRight :size="18" aria-hidden="true" /></button></div>
    </section>
    </div>
    <OperationPanel v-if="selected" :request-id="selected.requestId" :operation-id="selected.operationId" job-log @reference-change="changed" @inspect-request="id => selected = { requestId: id }" @inspect-operation="id => selected = { operationId: id }" />
    <ConfirmDialog v-if="confirmation" :title="confirmation.kind === 'runtime' ? '确认安装运行环境' : confirmation.action === 'uninstall' ? '确认卸载 Python 包' : '确认安装 Python 包'" target-label="目标" :target="confirmation.name" version="当前运行环境" :confirm-label="confirmation.action === 'uninstall' ? '开始卸载' : '开始安装'" :disabled="blocked" @cancel="confirmation = null" @confirm="submit"><p class="body-6">{{ confirmation.kind === 'runtime' ? '将调用系统包管理器安装运行环境。' : confirmation.action === 'uninstall' ? '将从任务使用的 Python 环境卸载该包。' : '将安装到任务使用的 Python 环境。' }}</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.dependencies { min-width: 0; }
.tab-panel { display: grid; gap: 16px; }
.dependency-section { margin-top: 24px; padding-top: 24px; border-top: 1px solid #dfe2e7; min-width: 0; }
.dependency-section h2 { margin: 0 0 16px; }
.runtime-list, .package-list { display: grid; gap: 0; }
.runtime-row { display: grid; grid-template-columns: 128px minmax(0, 1fr) auto; gap: 16px; align-items: center; padding: 12px 0; border-bottom: 1px solid #ecedf0; min-width: 0; }
.runtime-row h3 { margin: 0; }
.runtime-version { min-width: 0; display: grid; gap: 4px; overflow-wrap: anywhere; }
.runtime-version .mono { word-break: break-all; }
[data-state='available'] { color: #056451; }
[data-state='error'] { color: #a0263b; }
.manual-link { display: inline-flex; align-items: center; gap: 8px; color: #2457aa; }
.package-install { display: flex; gap: 12px; align-items: end; margin-bottom: 16px; }
.history-heading h2 { margin-bottom: 10px !important; }
.history-filter-bar { display: inline-flex; align-items: center; gap: 10px; padding: 8px 12px; }
.history-filter-bar label { margin: 0; font-size: 13px; color: var(--ink-soft); }
.field { flex: 1; min-width: 0; }
.field input { width: 100%; }
.package-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(80px, 1fr) 44px; gap: 16px; align-items: center; min-height: 48px; border-bottom: 1px solid #ecedf0; }
.package-row span { overflow-wrap: anywhere; }
.pagination { display: flex; align-items: center; justify-content: flex-end; gap: 12px; margin-top: 16px; }
.install-history { list-style: none; padding: 0; margin: 16px 0 0; }
.history-link { display: flex; justify-content: space-between; align-items: center; gap: 16px; width: 100%; border: 0; border-radius: 0; border-bottom: 1px solid #ecedf0; background: transparent; padding: 12px 0; text-align: left; }
.history-link span { min-width: 0; overflow-wrap: anywhere; }
@media (max-width: 600px) {
  .runtime-row { grid-template-columns: minmax(0, 1fr) auto; gap: 8px; }
  .runtime-version { grid-row: 2; grid-column: 1 / -1; }
  .history-link { align-items: flex-start; flex-direction: column; gap: 4px; }
  .package-install, .package-search { flex-wrap: wrap; }
  .package-install .field, .package-search .field { flex-basis: 100%; }
}
</style>
