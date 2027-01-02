<script setup lang="ts">
import { locale, msg } from '../i18n'
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Download, ExternalLink, RefreshCw, Search, Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import {getChrootEnv, installPackage, installRuntime, listEnvironmentJobs, listPackages, listRuntimes, prepareChrootEnv, validPackageRequirement, type ChrootEnvStatus, type PackagePage, type Runtime, type RuntimeEnvironment} from '../dependencies'
import type { Job } from '../models'
import { runtimeIssue, runtimePlatformLabel } from '../runtime-capabilities'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'

const session = useSessionStore()
const runtimes = ref<Runtime[]>([])
const platform = ref<string>()
const environment = ref<RuntimeEnvironment>()
const packages = ref<PackagePage | null>(null)
const chroot = ref<ChrootEnvStatus | null>(null)
const chrootConfirm = ref<'install' | 'rebuild' | null>(null)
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
function runtimeLabel(item: Runtime) {
  if (item.status === 'available') return msg('已安装')
  if (item.status === 'unsupported') return msg('当前系统不支持')
  if (item.status === 'error') return msg('检测失败')
  return item.install_supported ? msg('未安装，可安装') : msg('需要手动配置')
}
const python = computed(() => runtimes.value.find(item => item.name === 'python'))
const chrootText = computed(() => {
  const c = chroot.value
  if (!c?.configured) return ''
  if (c.ready && c.needs_rebuild) return msg('已就绪（{release}），但模块升级带来了新的 rootfs 版本，重建后才能使用新版本。', { release: c.release ?? 'Debian' })
  if (c.ready) return msg('已就绪：{release} 解包于模块数据目录，任务脚本经 chroot 运行，重启后自动补挂载。', { release: c.release ?? 'Debian' })
  if (c.state === 'absent') return c.module_available ? msg('尚未安装。可直接解包模块随包的 rootfs（校验通过后进行，不需要联网下载）。') : msg('当前刷入的模块没有随附 rootfs 归档，请升级到最新模块版本。')
  if (c.state === 'unknown') return msg('暂时无法读取运行环境状态，请刷新后重试。')
  return msg('运行环境需要修复或重建（校验标记缺失或与随包版本不一致）。')
})
const pythonBlocked = computed(() => python.value?.status === 'missing' || python.value?.status === 'unsupported')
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
    references.value = listReferences(session.instanceId, session.session.subject).filter(item => ['dependencies.install', 'runners.install', 'chrootenv.prepare'].includes(item.target ?? ''))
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
    includeRuntimes ? listRuntimes(signal) : Promise.resolve({ items: runtimes.value, platform: platform.value, environment: environment.value }),
    listPackages(page.value, 20, query.value, signal),
    getChrootEnv(signal),
  ])
  if (!valid()) return
  const [runtimeResult, packageResult] = results
  if (runtimeResult.status === 'fulfilled') { runtimes.value = runtimeResult.value.items; platform.value = runtimeResult.value.platform; environment.value = runtimeResult.value.environment }
  else { runtimes.value = []; platform.value = undefined; environment.value = undefined; error.value = message(runtimeResult.reason) }
  if (packageResult.status === 'fulfilled') { packages.value = packageResult.value; page.value = packageResult.value.page }
  else { packages.value = null; packageError.value = message(packageResult.reason) }
  const chrootResult = results[2]
  if (chrootResult.status === 'fulfilled') chroot.value = chrootResult.value
  else if (valid()) chroot.value = chroot.value?.configured ? { ...chroot.value, state: 'unknown' } : chroot.value
  loading.value = false
}

async function submit() {
  const input = confirmation.value
  if (!input || blocked.value || input.kind === 'package' && pythonBlocked.value || !session.instanceId || !session.session) return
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
    if (cause instanceof ApiError && ['invalid_request', 'install_active', 'queue_full', 'service_stopping', 'not_found', 'python_unavailable', 'runtime_unsupported', 'runtime_install_unavailable'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, reference.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, snapshot)) { writing.value = false; loadReferences(); void loadHistory() }
  }
}

async function submitChroot() {
  const action = chrootConfirm.value
  if (!action || blocked.value || !session.instanceId || !session.session) return
  const instance = session.instanceId
  const snapshot = session.session
  const subject = snapshot.subject
  const reference: StoredReference = { ...newRequestRef(), target: 'chrootenv.prepare', status: 'unknown' }
  try { saveReference(instance, subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  loadReferences()
  selected.value = { requestId: reference.request_id }
  chrootConfirm.value = null
  writing.value = true
  error.value = ''
  writeController = new AbortController()
  try {
    const result = await prepareChrootEnv(action, reference, writeController.signal)
    if (!current(instance, snapshot)) return
    updateReference(instance, subject, reference.request_id, { operation_id: result.operation.id, status: result.operation.state })
  } catch (cause) {
    if (!current(instance, snapshot)) return
    error.value = message(cause)
    if (cause instanceof ApiError && ['invalid_request', 'prepare_active', 'queue_full', 'service_stopping', 'module_rootfs_missing', 'chroot_not_configured'].includes(cause.code ?? '')) {
      try { updateReference(instance, subject, reference.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally {
    if (current(instance, snapshot)) { writing.value = false; loadReferences(); void loadHistory(); void load() }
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
  if (pythonBlocked.value) return
  const name = packageInput.value.trim()
  if (!validPackageRequirement(name)) { error.value = '请输入正确的包名，可带方括号附加项和版本范围。'; return }
  confirmation.value = { kind: 'package', name, action: 'install' }
}

watch([() => session.instanceId, () => session.session], () => {
  controller?.abort(); historyController?.abort(); writeController?.abort(); generation++; historyGeneration++
  writing.value = false; loading.value = false; historyLoading.value = false; confirmation.value = null
  historyPage.value = 1; historyTotal.value = 0; historyError.value = ''; packageInput.value = ''
  references.value = []; selected.value = null; history.value = []; runtimes.value = []; packages.value = null; platform.value = undefined; environment.value = undefined; chroot.value = null; chrootConfirm.value = null
  loadReferences()
  if (pending.value) selected.value = { requestId: pending.value.request_id }
  refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; generation++; historyGeneration++; controller?.abort(); historyController?.abort(); writeController?.abort() })
defineExpose({ refresh })
</script>

<template>
  <section class="dependencies" aria-labelledby="dependencies-title" :aria-busy="loading || writing">
    <div class="section-heading"><h1 id="dependencies-title" class="heading-6">{{ msg('运行环境') }}</h1><div class="heading-toolbar"><button class="icon-button" type="button" :title="msg('重新检测')" :aria-label="msg('重新检测')" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button></div></div>
    <p v-if="error || storageError" class="error body-6" role="alert">{{ msg(error || storageError) }}</p>
    <p v-if="loading" class="body-6" role="status">{{ msg('正在检查运行面板的设备') }}</p>
    <nav class="page-tabs" role="tablist" :aria-label="msg('运行环境功能')">
      <button type="button" role="tab" :aria-selected="activeTab === 'runtimes'" @click="activeTab = 'runtimes'">{{ msg('运行环境') }}</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'packages'" @click="activeTab = 'packages'">{{ msg('Python 包') }}</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'history'" @click="activeTab = 'history'">{{ msg('安装记录') }}</button>
    </nav>
    <div v-show="activeTab === 'runtimes'" class="tab-panel">
    <section v-if="chroot?.configured" class="dependency-section" aria-labelledby="chroot-title">
      <h2 id="chroot-title" class="title-2">{{ msg('Linux 运行环境（模块自带 rootfs，chroot）') }}</h2>
      <p class="body-6">{{ chrootText }}</p>
      <p v-if="chroot.error" class="body-6">{{ msg(chroot.error) }}</p>
      <div class="chroot-actions">
        <button v-if="!chroot.ready && chroot.module_available" class="primary-button button-sm" type="button" :disabled="blocked" @click="chrootConfirm = 'install'"><Download :size="18" aria-hidden="true" />{{ msg('安装 Linux 运行环境') }}</button>
        <button v-else-if="chroot.ready && chroot.needs_rebuild" class="primary-button button-sm" type="button" :disabled="blocked" @click="chrootConfirm = 'rebuild'"><RefreshCw :size="18" aria-hidden="true" />{{ msg('重建为新版 rootfs') }}</button>
        <button v-else-if="chroot.ready" class="button-sm" type="button" :disabled="blocked" @click="chrootConfirm = 'install'">{{ msg('校验并补挂载') }}</button>
      </div>
    </section>
    <section class="dependency-section" aria-labelledby="runtimes-title"><h2 id="runtimes-title" class="title-2">{{ msg('脚本运行所需程序') }}</h2>
      <p class="body-6">{{ platform ? msg('面板运行在 {platform}。', { platform: runtimePlatformLabel(platform) }) : msg('这里显示运行面板的设备上的程序。') }} {{ environment === 'proot' ? msg('解释器检测与任务脚本经已安装的 proot 容器运行。') : environment === 'chroot' ? msg('解释器检测与任务脚本经模块自带的 chroot 运行环境执行。') : '' }} {{ msg('浏览器所在的设备无需安装。') }}</p>
      <p v-if="pending" class="body-6" role="status">{{ msg('安装或卸载还没结束，或结果尚未确认。') }}<button type="button" class="button-sm" @click="activeTab = 'history'; selected = { requestId: pending.request_id }">{{ msg('查看安装记录') }}</button></p>
      <ul class="runtime-list">
        <li v-for="(item, index) in runtimes" :key="item.name" class="runtime-row">
          <div><h3 class="title-3">{{ item.label }}</h3><span class="body-6" :data-state="item.status">{{ runtimeLabel(item) }}</span></div>
          <div class="runtime-version" :id="`runtime-detail-${index}`">
            <span v-if="item.version" class="body-6">{{ item.version }}</span>
            <span v-if="runtimeIssue(item) || item.reason" class="body-6">{{ runtimeIssue(item) || item.reason }}</span>
            <span v-if="item.command" class="mono caption-2">{{ item.command }}</span>
            <details v-if="item.status === 'error' && item.error && item.error !== item.reason" class="caption-2"><summary>{{ msg('检测详情') }}</summary>{{ msg(item.error) }}</details>
          </div>
          <button v-if="item.status === 'missing' && item.install_supported" class="button-sm" type="button" :aria-label="msg('安装 {label}', { label: item.label })" :aria-describedby="`runtime-detail-${index}`" :disabled="blocked" @click="confirmation = { kind: 'runtime', name: item.name, action: 'install' }"><Download :size="18" aria-hidden="true" />{{ msg('安装') }}</button>
          <a v-else-if="item.status === 'missing' && item.manual_url" :href="item.manual_url" target="_blank" rel="noopener noreferrer" class="manual-link body-5" :aria-label="msg('{label} 下载和安装说明', { label: item.label })" :aria-describedby="`runtime-detail-${index}`"><ExternalLink :size="16" aria-hidden="true" />{{ msg('安装说明') }}</a>
        </li>
      </ul>
    </section>
    </div>
    <div v-show="activeTab === 'packages'" class="tab-panel">
    <section class="dependency-section" aria-labelledby="packages-title"><div class="section-heading"><h2 id="packages-title" class="title-2">{{ msg('Python 包') }}</h2><span v-if="packages" class="caption-2">{{ msg('{count} 个包', { count: packages.total }) }}</span></div>
      <div v-if="pythonBlocked" class="body-6" role="status">{{ runtimeIssue(python) }} <button type="button" class="button-sm" @click="activeTab = 'runtimes'">{{ msg('查看 Python 安装方法') }}</button></div>
      <form class="package-install" @submit.prevent="preparePackage"><div class="field"><label for="dependency-name">{{ msg('包名与版本') }}</label><input id="dependency-name" v-model="packageInput" autocomplete="off" maxlength="200" placeholder="requests[socks]>=2,<3" :disabled="blocked || pythonBlocked" /></div><button type="submit" class="primary-button button-sm" :disabled="blocked || pythonBlocked || !packageInput.trim()"><Download :size="18" aria-hidden="true" />{{ msg('安装包') }}</button></form>
      <form class="filter-bar package-search" role="search" @submit.prevent="findPackages"><label class="sr-only" for="dependency-search">{{ msg('搜索已安装包') }}</label><input id="dependency-search" type="search" v-model="search" :placeholder="msg('搜索已安装包名称')" maxlength="200" :disabled="loading" /><button type="submit" class="button-sm" :disabled="loading"><Search :size="15" aria-hidden="true" />{{ msg('搜索') }}</button></form>
      <p v-if="packageError" class="error body-6" role="status">{{ msg(packageError) }}</p>
      <template v-if="packages"><div class="package-list"><div v-for="item in packages.items" :key="item.name" class="package-row"><span class="body-5">{{ item.name }}</span><span class="mono body-6">{{ item.version }}</span><button class="icon-button" type="button" :title="msg('卸载 {name}', { name: item.name })" :aria-label="msg('卸载 {name}', { name: item.name })" :disabled="blocked" @click="confirmation = { kind: 'package', name: item.name, action: 'uninstall' }"><Trash2 :size="18" aria-hidden="true" /></button></div></div><p v-if="!packages.items.length" class="body-6">{{ query ? msg('没有匹配的包') : msg('当前环境没有已安装的包') }}</p><div class="pagination"><button class="icon-button" type="button" :title="msg('上一页')" :aria-label="msg('上一页')" :disabled="loading || page <= 1" @click="changePage(page - 1)"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="caption-2">{{ page }} / {{ pages }}</span><button class="icon-button" type="button" :title="msg('下一页')" :aria-label="msg('下一页')" :disabled="loading || page >= pages" @click="changePage(page + 1)"><ChevronRight :size="18" aria-hidden="true" /></button></div></template>
    </section>
    </div>
    <div v-show="activeTab === 'history'" class="tab-panel">
    <section class="dependency-section" aria-labelledby="install-history-title">
      <div class="history-heading"><h2 id="install-history-title" class="title-2">{{ msg('安装与卸载历史') }}</h2></div>
      <div class="filter-bar history-filter-bar"><label class="body-6" for="dependency-history-kind">{{ msg('记录类型') }}</label><select id="dependency-history-kind" v-model="historyKind" :aria-label="msg('历史类型')" :disabled="historyLoading" @change="changeHistoryPage(1)"><option value="dependencies.install">{{ msg('Python 包') }}</option><option value="runners.install">{{ msg('运行环境') }}</option><option value="chrootenv.prepare">{{ msg('Linux 运行环境') }}</option></select></div>
      <button v-if="pending" type="button" class="button-sm" @click="selected = { requestId: pending.request_id }"><Search :size="18" aria-hidden="true" />{{ msg('查看未确认的安装') }}</button>
      <p v-if="historyError" class="error body-6" role="status">{{ msg(historyError) }}</p><p v-else-if="historyLoading" class="body-6" role="status">{{ msg('正在加载记录') }}</p><p v-else-if="!history.length" class="body-6">{{ msg('暂无记录') }}</p>
      <ol v-if="history.length" class="install-history"><li v-for="job in history" :key="job.id"><button type="button" class="history-link" @click="openJob(job)"><span class="body-5">{{ job.kind === 'runners.install' ? msg('运行环境') : job.kind === 'chrootenv.prepare' ? msg('Linux 运行环境') : msg('Python 包') }} · {{ job.resource_id }}</span><span class="caption-2">{{ msg(labels[job.status]) }} · {{ new Date(job.created_at).toLocaleString(locale) }}</span></button></li></ol>
      <div v-if="historyTotal" class="pagination"><button class="icon-button" type="button" :title="msg('历史上一页')" :aria-label="msg('历史上一页')" :disabled="historyLoading || historyPage <= 1" @click="changeHistoryPage(historyPage - 1)"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="caption-2">{{ historyPage }} / {{ historyPages }}</span><button class="icon-button" type="button" :title="msg('历史下一页')" :aria-label="msg('历史下一页')" :disabled="historyLoading || historyPage >= historyPages" @click="changeHistoryPage(historyPage + 1)"><ChevronRight :size="18" aria-hidden="true" /></button></div>
    </section>
    </div>
    <OperationPanel v-if="selected" :request-id="selected.requestId" :operation-id="selected.operationId" job-log @reference-change="changed" @inspect-request="id => selected = { requestId: id }" @inspect-operation="id => selected = { operationId: id }" />
    <ConfirmDialog v-if="confirmation" :title="confirmation.kind === 'runtime' ? msg('安装运行所需程序') : confirmation.action === 'uninstall' ? msg('卸载 Python 包') : msg('安装 Python 包')" :target-label="msg('名称')" :target="confirmation.name" :version="msg('当前运行环境')" :confirm-label="confirmation.action === 'uninstall' ? msg('开始卸载') : msg('开始安装')" :disabled="blocked || confirmation.kind === 'package' && pythonBlocked" @cancel="confirmation = null" @confirm="submit"><p class="body-6">{{ confirmation.kind === 'runtime' ? msg('程序会安装到运行面板的设备。安装结束后，面板会重新检测。') : confirmation.action === 'uninstall' ? msg('任务使用的 Python 将不再有这个包。') : msg('这个包会安装到任务使用的 Python 中。') }}</p></ConfirmDialog>
    <ConfirmDialog v-if="chrootConfirm" :title="chrootConfirm === 'install' ? msg('安装 Linux 运行环境') : msg('重建 Linux 运行环境')" :target-label="msg('来源')" :target="msg('模块自带 rootfs（{release}）', { release: chroot?.module_release ?? chroot?.release ?? 'Debian' })" :version="msg('锁定校验')" :confirm-label="chrootConfirm === 'install' ? msg('开始解包') : msg('开始重建')" :disabled="blocked" @cancel="chrootConfirm = null" @confirm="submitChroot"><p class="body-6">{{ chrootConfirm === 'install' ? msg('面板会先校验随包归档的 SHA-256，再解包到模块数据目录，全程不联网下载，约需 1-3 分钟；完成后即可在下方一键安装 Python 等解释器。') : msg('旧 rootfs 会先改名保留再重新解包，期间任务脚本回到 Android 原生模式；此前安装的解释器会尝试按记录自动重装（需要网络），失败可在运行环境页重新安装。') }}</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.dependencies { min-width: 0; }
.tab-panel { display: grid; gap: 16px; }
.dependency-section { margin-top: 24px; padding-top: 24px; border-top: 1px solid #dfe2e7; min-width: 0; }
.dependency-section h2 { margin: 0 0 16px; }
.runtime-list, .package-list { display: grid; gap: 0; }
.runtime-list { margin: 0; padding: 0; list-style: none; }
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
.chroot-actions { display: flex; flex-wrap: wrap; gap: 12px; }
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
