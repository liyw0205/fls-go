<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RefreshCw, Save } from '@lucide/vue'
import { RouterLink, useRouter } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { isObject } from '../models'
import { clonePanelSettings, isPanelSettings, readPanelSettings, scriptTypes, writePanelSettings, type PanelSettings } from '../panel-settings'
import { useSessionStore } from '../session'
import OperationPanel from '../components/OperationPanel.vue'

const session = useSessionStore()
const router = useRouter()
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
  if (cause instanceof ApiError && cause.code === 'stale_revision') return '面板配置已在其他会话中更新，请重新读取后再保存。'
  if (cause instanceof ApiError || cause instanceof ReferenceError) return cause.message
  return '无法完成面板配置操作，请查询原请求。'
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
      <div><h1 id="settings-title" class="heading-6">面板设置</h1><p v-if="settings" class="caption-2">修订 {{ settings.revision }}</p></div>
      <button class="icon-button" type="button" aria-label="刷新面板设置" title="刷新面板设置" :disabled="loading || writing || hasUnresolved" @click="refresh"><RefreshCw aria-hidden="true" /></button>
    </div>

    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="actionError" class="error body-6" role="alert">{{ actionError }}</p>
    <p v-if="notice" class="body-6" role="status">{{ notice }}</p>
    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <button v-if="storageError" class="button-sm" type="button" @click="syncReference">重读原请求记录</button>

    <div v-if="originalReference" class="original-request body-6">
      <p>{{ hasUnresolved ? '原配置请求结果待核对，请勿重复提交。' : '原配置请求已结束。' }}</p>
      <RouterLink :to="{ name: 'operations', query: { request_id: originalReference.request_id } }">查询原请求</RouterLink>
      <details><summary>原操作回执</summary><OperationPanel :request-id="originalReference.request_id" @reference-change="onReferenceChange" @inspect-request="router.push({ name: 'operations', query: { request_id: $event } })" @inspect-operation="router.push({ name: 'operation', params: { id: $event } })" /></details>
    </div>

    <p v-if="loading" class="body-6" role="status">正在读取面板配置</p>
    <form v-if="settings" class="settings-form" @submit.prevent="save">
      <fieldset :disabled="blocked">
        <section class="settings-group" aria-labelledby="clock-title">
          <h2 id="clock-title" class="title-3">面板时钟</h2>
          <div class="settings-grid">
            <div class="field">
              <label for="timezone-offset">时区偏移（小时）</label>
              <input id="timezone-offset" v-model.number="settings.timezone_offset_hours" type="number" min="-23" max="23" step="1" inputmode="numeric" required>
              <span class="caption-2">Cron 使用固定 UTC 偏移，不处理夏令时。</span>
            </div>
            <div class="field">
              <label for="panel-time-offset">面板时间校准（秒）</label>
              <input id="panel-time-offset" v-model.number="settings.panel_time_offset_seconds" type="number" min="-9223372036" max="9223372036" step="1" inputmode="numeric" required>
              <span class="caption-2">影响面板时钟和 Cron，不改变执行超时。</span>
            </div>
          </div>
        </section>

        <section class="settings-group" aria-labelledby="execution-title">
          <h2 id="execution-title" class="title-3">执行策略</h2>
          <div class="settings-grid">
            <div class="field">
              <label for="task-timeout">全局执行超时（秒）</label>
              <input id="task-timeout" v-model.number="settings.task_timeout_seconds" type="number" min="0" max="9223372036" step="1" inputmode="numeric" required>
              <span class="caption-2">0 表示不设全局超时；新运行按认领时的值计时。</span>
            </div>
            <div class="field">
              <label for="random-delay">默认随机延迟上限（秒）</label>
              <input id="random-delay" v-model.number="settings.random_delay_seconds" type="number" min="0" max="120" step="1" inputmode="numeric" required>
              <span class="caption-2">仅应用于选择默认延迟策略的任务；0 表示关闭。</span>
            </div>
          </div>
        </section>

        <section class="settings-group" aria-labelledby="capacity-title">
          <h2 id="capacity-title" class="title-3">运行容量</h2>
          <div class="settings-grid">
            <div class="field">
              <label for="max-active-runs">最大并发运行数</label>
              <input id="max-active-runs" v-model.number="settings.max_active_runs" type="number" min="1" max="32" step="1" inputmode="numeric" required>
            </div>
            <div class="field">
              <label for="max-queued-runs">最大排队数</label>
              <input id="max-queued-runs" v-model.number="settings.max_queued_runs" type="number" min="1" max="100" step="1" inputmode="numeric" required>
            </div>
          </div>
          <p class="caption-2">降低并发不会中断运行中的任务；已排队任务保留，直到容量允许派发。</p>
        </section>

        <section class="settings-group" aria-labelledby="script-types-title">
          <h2 id="script-types-title" class="title-3">允许执行的脚本类型</h2>
          <div class="type-options">
            <label v-for="type in scriptTypes" :key="type" class="body-6"><input v-model="settings.enabled_types[type]" type="checkbox">.{{ type }}</label>
          </div>
          <p class="caption-2">仅影响之后新建的运行；别名扩展名按其对应类型判断。禁用不会中断已经运行的进程。</p>
        </section>

        <div class="settings-actions">
          <button class="button-sm" type="submit" :disabled="!canSave"><Save aria-hidden="true" />{{ writing ? '正在保存' : '保存设置' }}</button>
          <span v-if="settings && !valid" class="error caption-2" role="alert">配置值超出允许范围。</span>
        </div>
      </fieldset>
    </form>
  </section>
</template>

<style scoped>
.panel-settings-page { min-width: 0; }
.section-heading > div { min-width: 0; }
.section-heading p { margin: 4px 0 0; }
.settings-form fieldset { min-width: 0; border: 0; padding: 0; margin: 0; }
.settings-group { padding: 20px 0; border-bottom: 1px solid #dfe2e7; }
.settings-group h2 { margin: 0 0 16px; }
.settings-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px 24px; max-width: 900px; }
.settings-grid .field { min-width: 0; margin: 0; }
.settings-grid input { width: 100%; }
.settings-grid .caption-2 { display: block; margin-top: 6px; }
.settings-actions { display: flex; align-items: center; gap: 12px; padding-top: 20px; }
.type-options { display: grid; grid-template-columns: repeat(auto-fit, minmax(100px, 1fr)); gap: 10px; max-width: 700px; }
.type-options label { display: flex; align-items: center; gap: 7px; }
.original-request { margin: 16px 0; overflow-wrap: anywhere; }
.original-request details { margin-top: 8px; }
.original-request summary { cursor: pointer; }
@media (max-width: 640px) { .settings-grid { grid-template-columns: minmax(0, 1fr); } .settings-actions { align-items: flex-start; flex-direction: column; } }
</style>
