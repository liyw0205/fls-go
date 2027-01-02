<script setup lang="ts">
import { formatDateTime } from '../datetime'
import { msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ClipboardList, RefreshCw, Save } from '@lucide/vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { isObject } from '../models'
import { clonePanelSettings, isPanelSettings, readPanelSettings, scriptTypes, writePanelSettings, type PanelSettings } from '../panel-settings'
import { useSessionStore } from '../session'
import { runtimeIssue, scriptRuntime, useRuntimeCatalog } from '../runtime-capabilities'
import { readPanelAccess, type PanelAccess } from '../panel-access'
import { readProxyTrust, type ProxyTrust } from '../proxy-trust'
import PanelUpdateCard from '../components/PanelUpdateCard.vue'
import AboutCard from '../components/AboutCard.vue'
import HistoryCleanupCard from '../components/HistoryCleanupCard.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'

const session = useSessionStore()
const { catalog: runtimeCatalog, refresh: refreshRuntimes } = useRuntimeCatalog()
const access = ref<PanelAccess | null>(null)
const proxyTrust = ref<ProxyTrust | null>(null)
const accessLabels = { local: '仅本机', network: '允许其他设备连接', custom: '指定网络地址' }
function typeRuntime(type: string) { return scriptRuntime(runtimeCatalog.value, `.${type}`) }
const router = useRouter()
const route = useRoute()
type SettingsSubView = 'panel' | 'update' | 'about'
function resolveSubView(q: Record<string, unknown>): SettingsSubView {
  const v = String(q.tab ?? '')
  return v === 'update' || v === 'about' ? v : 'panel'
}
const pageTab = ref<SettingsSubView>(resolveSubView(route.query))
if (route.query.tab === 'security' || route.query.tab === 'proxies') void router.replace(route.query.tab === 'security' ? { path: '/security' } : { path: '/proxies' })

watch(() => [route.query.tab, route.path], ([tab]) => {
  if (tab === 'security') { void router.replace({ path: '/security' }); return }
  if (tab === 'proxies') { void router.replace({ path: '/proxies' }); return }
  pageTab.value = resolveSubView(route.query)
})
function switchSubView(next: SettingsSubView) {
  pageTab.value = next
  void router.replace(next === 'panel' ? { path: '/settings' } : { path: '/settings', query: { tab: next } })
}

const settings = ref<PanelSettings | null>(null)
const originalReference = ref<StoredReference | null>(null)
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const actionError = ref('')
const storageError = ref('')
const notice = ref('')
const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])
const scope = () => session.instanceId && session.session
  ? { instance: session.instanceId, subject: session.session.subject, session: session.session } : null
const hasUnresolved = computed(() => Boolean(originalReference.value && unresolved.has(originalReference.value.status ?? 'unknown')))
const blocked = computed(() => loading.value || writing.value || !settings.value || !session.authenticated || Boolean(storageError.value) || hasUnresolved.value)
const dirty = computed(() => settings.value !== null && initial.value !== null && (fields.some(field => settings.value![field] !== initial.value![field])
  || scriptTypes.some(type => settings.value!.enabled_types[type] !== initial.value!.enabled_types[type])))
const valid = computed(() => settings.value !== null && isPanelSettings(settings.value))
const canSave = computed(() => !blocked.value && dirty.value && valid.value)
const fields = ['timezone_offset_hours', 'panel_time_offset_seconds', 'task_timeout_seconds', 'random_delay_seconds', 'max_active_runs', 'max_queued_runs'] as const
const initial = ref<PanelSettings | null>(null)
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let disposed = false

function safeMessage(cause: unknown): string {
  if (cause instanceof ApiError && cause.code === 'stale_revision') return '面板设置在另一个窗口中更新过，请刷新后再保存。'
  if (cause instanceof ApiError || cause instanceof ReferenceError) return cause.message
  return '无法保存面板设置，请查看操作记录。'
}

function sameContext(value: NonNullable<ReturnType<typeof scope>>) {
  return !disposed && session.authenticated && session.instanceId === value.instance && session.session === value.session
}

function syncReference() {
  const value = scope()
  if (!value) { originalReference.value = null; return }
  try {
    const refs = listReferences(value.instance, value.subject).filter(item => item.target === 'settings.panel.update')
    originalReference.value = refs.filter(item => unresolved.has(item.status ?? 'unknown')).at(-1) ?? refs.at(-1) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = safeMessage(cause) }
}

function stopRead() {
  generation++
  controller?.abort()
  controller = null
  loading.value = false
}

async function load() {
  stopRead()
  const value = scope()
  if (!value || !session.authenticated) return
  const epoch = generation
  const active = new AbortController()
  controller = active
  loading.value = true
  error.value = ''
  void readPanelAccess(active.signal).then(result => {
    if (!active.signal.aborted && sameContext(value)) access.value = result
  }).catch(() => { if (!active.signal.aborted && sameContext(value)) access.value = null })
  void readProxyTrust(active.signal).then(result => {
    if (!active.signal.aborted && sameContext(value)) proxyTrust.value = result
  }).catch(() => { if (!active.signal.aborted && sameContext(value)) proxyTrust.value = null })
  try {
    const found = await readPanelSettings(active.signal)
    if (epoch !== generation || active.signal.aborted || !sameContext(value)) return
    settings.value = clonePanelSettings(found)
    initial.value = clonePanelSettings(found)
  } catch (cause) {
    if (epoch === generation && !active.signal.aborted && sameContext(value)) error.value = safeMessage(cause)
  } finally {
    if (epoch === generation && sameContext(value)) loading.value = false
  }
}

function isKnownRejection(cause: unknown) {
  return cause instanceof ApiError && cause.status !== undefined && cause.status >= 400 && cause.status < 500 && cause.status !== 401
}

async function save() {
  syncReference()
  const value = scope()
  const draft = settings.value
  if (!value || !draft || blocked.value || !dirty.value || !isPanelSettings(draft)) return
  const reference: StoredReference = { ...newRequestRef(), target: 'settings.panel.update', status: 'unknown' }
  try {
    saveReference(value.instance, value.subject, reference)
    originalReference.value = reference
    storageError.value = ''
  } catch (cause) { storageError.value = safeMessage(cause); return }
  const epoch = ++writeGeneration
  writing.value = true
  actionError.value = ''
  notice.value = ''
  const request = writePanelSettings(clonePanelSettings(draft), reference)
  try {
    const receipt = await request
    if (epoch !== writeGeneration || !sameContext(value)) return
    updateReference(value.instance, value.subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    originalReference.value = { ...reference, status: receipt.state, operation_id: receipt.id }
    if (isObject(receipt.result) && isPanelSettings(receipt.result.settings)) {
      settings.value = clonePanelSettings(receipt.result.settings)
      initial.value = clonePanelSettings(receipt.result.settings)
    } else {
      await load()
    }
    notice.value = '面板配置已保存'
  } catch (cause) {
    if (epoch !== writeGeneration || !sameContext(value)) return
    actionError.value = safeMessage(cause)
    if (isKnownRejection(cause)) {
      try {
        updateReference(value.instance, value.subject, reference.request_id, { status: 'rejected' })
        originalReference.value = { ...reference, status: 'rejected' }
      } catch (storageCause) { storageError.value = safeMessage(storageCause) }
      if (cause instanceof ApiError && cause.code === 'stale_revision') await load()
    }
  } finally {
    if (epoch === writeGeneration && sameContext(value)) writing.value = false
  }
}

async function refresh() {
  if (writing.value) return
  syncReference()
  actionError.value = ''
  notice.value = ''
  void refreshRuntimes()
  await load()
}

function onReferenceChange() {
  syncReference()
  if (!hasUnresolved.value) {
    actionError.value = ''
    void load()
  }
}

watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  stopRead()
  writeGeneration++
  writing.value = false
  settings.value = null
  initial.value = null
  access.value = null
  originalReference.value = null
  error.value = ''
  actionError.value = ''
  notice.value = ''
  storageError.value = ''
  syncReference()
  if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })

function foreground() { if (document.visibilityState === 'visible') syncReference() }
window.addEventListener('pageshow', foreground)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => {
  disposed = true
  stopRead()
  writeGeneration++
  window.removeEventListener('pageshow', foreground)
  document.removeEventListener('visibilitychange', foreground)
})
</script>

<template>
  <section class="panel-settings-page" aria-labelledby="settings-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <div><h1 id="settings-title" class="heading-6">{{ pageTab === 'update' ? msg('面板更新') : pageTab === 'about' ? msg('关于') : msg('面板设置') }}</h1></div>
      <div v-if="pageTab === 'panel'" class="heading-toolbar"><button class="icon-button" type="button" :aria-label="msg('刷新面板设置')" :title="msg('刷新面板设置')" :disabled="loading || writing || hasUnresolved" @click="refresh"><RefreshCw aria-hidden="true" /></button></div>
    </div>
    <nav class="page-tabs" role="tablist" :aria-label="msg('系统设置分类')">
      <button type="button" role="tab" :aria-selected="pageTab === 'panel'" @click="switchSubView('panel')">{{ msg('面板设置') }}</button>
      <button type="button" role="tab" :aria-selected="pageTab === 'update'" @click="switchSubView('update')">{{ msg('面板更新') }}</button>
      <button type="button" role="tab" :aria-selected="pageTab === 'about'" @click="switchSubView('about')">{{ msg('关于') }}</button>
    </nav>

    <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
    <ToastStack><p v-if="actionError" class="error body-6" role="alert">{{ msg(actionError) }}</p><p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p></ToastStack>


      <div v-if="originalReference && hasUnresolved" class="original-request body-6">{{ msg('正在确认设置是否已保存，请先不要重复提交。') }}
        <OperationPanel compact :request-id="originalReference.request_id" @reference-change="onReferenceChange" />
      </div>

    <p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p>
    <button v-if="storageError" class="button-sm" type="button" @click="syncReference">{{ msg('刷新操作记录') }}</button>


    <div v-if="pageTab === 'panel'">
    <p v-if="loading" class="body-6" role="status">{{ msg('正在加载面板配置') }}</p>
    <section class="settings-group diagnostics-group" aria-labelledby="diagnostics-title">
      <div class="diagnostics-heading">
        <div>
          <h2 id="diagnostics-title" class="title-3">{{ msg('问题排查') }}</h2>
          <p class="caption-2">{{ msg('如果某次操作结果还没确认，或想查看之前的操作，可以在这里查看操作记录。') }}</p>
        </div>
        <RouterLink to="/operations" class="diagnostics-link"><ClipboardList :size="15" aria-hidden="true" />{{ msg('查看操作记录') }}</RouterLink>
      </div>
    </section>
    <section v-if="access" class="settings-group" aria-labelledby="access-title">
      <h2 id="access-title" class="title-3">{{ msg('面板访问范围') }}</h2>
      <p class="body-5">{{ msg('{scope} · 端口 {port}', { scope: msg(accessLabels[access.scope]), port: access.port }) }}</p>
      <p v-if="access.local_url" class="body-6">{{ msg('在运行面板的设备上打开') }} <code>{{ access.local_url }}</code></p>
      <p v-if="access.scope === 'network'" class="body-6">{{ msg('其他设备使用运行面板的设备的 IP 地址和端口。请只向可信网络开放；如需公网访问，请使用 HTTPS 并限制访问。') }}</p>
      <p v-if="access.scope === 'local'" class="body-6">{{ msg('面板不直接接受其他设备的连接。') }}</p>
      <p v-if="access.scope === 'custom'" class="body-6">{{ msg('能否从其他设备访问，取决于启动时指定的地址和网络设置。请只向可信网络开放。') }}</p>
      <p v-if="runtimeCatalog?.platform === 'android'" class="body-6">{{ msg('原生 Android 模块以 root 身份运行。不需要从其他设备访问时，建议切到仅本机。') }}</p>
      <p class="caption-2">{{ msg('如需更改，请按你的安装方式调整启动选项；重启服务后生效。') }}</p>
    </section>
    <section v-if="proxyTrust" class="settings-group" aria-labelledby="proxy-trust-title">
      <h2 id="proxy-trust-title" class="title-3">{{ msg('受信反向代理') }}</h2>
      <p class="body-5">{{ proxyTrust.configured_count ? msg('已配置 {count} 个受信 CIDR', { count: proxyTrust.configured_count }) : msg('未启用（默认不信任任何转发头）') }}</p>
      <p v-if="proxyTrust.configured_cidrs.length" class="body-6">{{ msg('受信地址：') }}<code>{{ proxyTrust.configured_cidrs.join(', ') }}</code></p>
      <p class="body-6">{{ msg('已采信 {yes} 次，未采信 {no} 次', { yes: proxyTrust.trusted_requests, no: proxyTrust.untrusted_requests }) }}<span v-if="proxyTrust.last_observed_at">{{ msg('；最近一次 {time}：{result}（直连{match}受信 CIDR，X-Forwarded-Proto 头数量 {count}）。', { time: formatDateTime(proxyTrust.last_observed_at), result: proxyTrust.last_trusted ? msg('已采信为 HTTPS') : msg('未采信'), match: proxyTrust.last_peer_in_cidr ? msg('命中') : msg('未命中'), count: proxyTrust.last_forwarded_scheme_count }) }}</span></p>
      <p class="body-6">{{ msg('该日志只记录是否采信与来源命中情况，不保存客户端地址或转发头内容。') }}</p>
      <p class="caption-2">{{ msg('由启动参数 --trusted-proxies 配置，重启服务后生效。') }}</p>
    </section>
    <form v-if="settings" class="settings-form" @submit.prevent="save">
      <fieldset :disabled="blocked">
        <section class="settings-group" aria-labelledby="clock-title">
          <h2 id="clock-title" class="title-3">{{ msg('面板时钟') }}</h2>
          <div class="settings-grid">
            <div class="field">
              <label for="timezone-offset">{{ msg('时区偏移（小时）') }}</label>
              <input id="timezone-offset" v-model.number="settings.timezone_offset_hours" type="number" min="-23" max="23" step="1" inputmode="numeric" required>
              <span class="caption-2">{{ msg('定时任务按这里设置的时区计算，不受夏令时影响。') }}</span>
            </div>
            <div class="field">
              <label for="panel-time-offset">{{ msg('面板时间校准（秒）') }}</label>
              <input id="panel-time-offset" v-model.number="settings.panel_time_offset_seconds" type="number" min="-9223372036" max="9223372036" step="1" inputmode="numeric" required>
              <span class="caption-2">{{ msg('影响页面显示时间和定时计算，不改变任务执行超时。') }}</span>
            </div>
          </div>
        </section>

        <section class="settings-group" aria-labelledby="execution-title">
          <h2 id="execution-title" class="title-3">{{ msg('任务运行') }}</h2>
          <div class="settings-grid">
            <div class="field">
              <label for="task-timeout">{{ msg('全局执行超时（秒）') }}</label>
              <input id="task-timeout" v-model.number="settings.task_timeout_seconds" type="number" min="0" max="9223372036" step="1" inputmode="numeric" required>
              <span class="caption-2">{{ msg('0 表示不设全局超时；新运行按恢复时的值计时。') }}</span>
            </div>
            <div class="field">
              <label for="random-delay">{{ msg('默认随机延迟上限（秒）') }}</label>
              <input id="random-delay" v-model.number="settings.random_delay_seconds" type="number" min="0" max="120" step="1" inputmode="numeric" required>
              <span class="caption-2">{{ msg('仅应用于选择默认延迟策略的任务；0 表示关闭。') }}</span>
            </div>
          </div>
        </section>

        <section class="settings-group" aria-labelledby="capacity-title">
          <h2 id="capacity-title" class="title-3">{{ msg('运行容量') }}</h2>
          <div class="settings-grid">
            <div class="field">
              <label for="max-active-runs">{{ msg('最多同时运行的任务数') }}</label>
              <input id="max-active-runs" v-model.number="settings.max_active_runs" type="number" min="1" max="32" step="1" inputmode="numeric" required>
            </div>
            <div class="field">
              <label for="max-queued-runs">{{ msg('最多等待执行的任务数') }}</label>
              <input id="max-queued-runs" v-model.number="settings.max_queued_runs" type="number" min="1" max="100" step="1" inputmode="numeric" required>
            </div>
          </div>
          <p class="caption-2">{{ msg('减少同时运行的任务数不会中断正在执行的任务；等待中的任务会保留，直到有空位再开始。') }}</p>
        </section>

        <section class="settings-group" aria-labelledby="script-types-title">
          <h2 id="script-types-title" class="title-3">{{ msg('允许执行的脚本类型') }}</h2>
          <div class="type-options">
            <div v-for="type in scriptTypes" :key="type" class="type-option">
              <label class="body-6" :class="{ 'type-unavailable': typeRuntime(type)?.status === 'unsupported' }">
                <input v-if="typeRuntime(type)?.status === 'unsupported'" type="checkbox" disabled :aria-describedby="`type-${type}-reason`">
                <input v-else v-model="settings.enabled_types[type]" type="checkbox" :aria-describedby="runtimeIssue(typeRuntime(type)) ? `type-${type}-reason` : undefined">.{{ type }}
              </label>
              <p v-if="runtimeIssue(typeRuntime(type))" :id="`type-${type}-reason`" class="body-6">{{ runtimeIssue(typeRuntime(type)) }}</p>
            </div>
          </div>
          <p class="caption-2">{{ msg('只影响之后开始的运行，不会中断正在执行的任务。') }}<RouterLink to="/dependencies">{{ msg('查看运行环境') }}</RouterLink></p>
        </section>

        <div class="settings-actions">
          <button class="button-sm" type="submit" :disabled="!canSave"><Save aria-hidden="true" />{{ writing ? msg('正在保存') : msg('保存设置') }}</button>
          <span v-if="settings && !valid" class="error caption-2" role="alert">{{ msg('配置值超出允许范围。') }}</span>
        </div>
      </fieldset>
    </form>
      <HistoryCleanupCard />
      </div>
    <div v-if="pageTab === 'update'"><PanelUpdateCard /></div>
    <div v-if="pageTab === 'about'"><AboutCard /></div>
  </section>
</template>

<style scoped>
.panel-settings-page { min-width: 0; }
.section-heading > div { min-width: 0; }
.settings-quick-nav { display: flex; align-items: center; gap: 8px; }
.section-heading p { margin: 4px 0 0; }
.settings-form fieldset { min-width: 0; border: 0; padding: 0; margin: 0; }
.settings-group { padding: 18px 20px; margin-bottom: 14px; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22); }
.settings-group h2 { margin: 0 0 16px; }
.settings-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; max-width: none; }
.settings-grid .field { min-width: 0; margin: 0; padding: 12px 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.settings-grid input { width: 100%; }
.settings-grid .caption-2 { display: block; margin-top: 6px; }
.settings-actions { display: flex; align-items: center; gap: 12px; padding: 12px 14px; border: 1px solid var(--line); border-radius: 12px; background: #fafbfe; }
.type-options { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(150px, 100%), 1fr)); gap: 14px; padding: 12px 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.type-options label { display: flex; align-items: center; gap: 7px; }
.type-option p { margin: 4px 0 0; overflow-wrap: anywhere; }
.type-unavailable { color: var(--ink-soft); }
.original-request { margin: 16px 0; overflow-wrap: anywhere; }
.original-request details { margin-top: 8px; }
.original-request summary { cursor: pointer; }
@media (max-width: 640px) { .settings-grid { grid-template-columns: minmax(0, 1fr); } .settings-actions { align-items: flex-start; flex-direction: column; } }
.diagnostics-group { margin-bottom: 16px; }
.diagnostics-heading { display: flex; align-items: center; justify-content: space-between; gap: 14px; flex-wrap: wrap; }
.diagnostics-heading > div { min-width: 0; }
.diagnostics-heading h2 { margin-bottom: 3px; }
.diagnostics-heading p { margin: 0; color: var(--muted); }
.diagnostics-link { display: inline-flex; align-items: center; gap: 6px; min-height: 40px; padding: 0 12px; border: 1px solid var(--line-strong); border-radius: var(--radius-card, 10px); background: #fff; color: #202124; font-size: 13px; font-weight: 500; text-decoration: none; white-space: nowrap; }
.diagnostics-link:hover { background: #f1f3f5; color: #202124; text-decoration: none; }
</style>
