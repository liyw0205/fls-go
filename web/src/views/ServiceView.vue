<script setup lang="ts">
import { formatDateTime } from '../datetime'
import { msg } from '../i18n'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RefreshCw, RotateCw, Square } from '@lucide/vue'
import { getActivePinia } from 'pinia'
import { ApiError, newRequestRef } from '../api'
import { fetchHealth, HealthError, type Health } from '../health'
import { controlService, readServiceControl, type ServiceControlState } from '../service'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'

const session = getActivePinia() ? useSessionStore() : null
interface SystemInfo {
  hostname: string; os_name: string; kernel_arch: string; pid: number; cpu_cores: number;
  cpu_usage_percent: number; load_avg: string; mem_total_bytes: number; mem_used_bytes: number; mem_usage_percent: number;
  process_memory_bytes: number; disk_total_bytes: number; disk_used_bytes: number; disk_free_bytes: number;
  uptime_seconds: number; data_dir: string; timezone: string
}
const health = ref<Health | null>(null)
const systemInfo = ref<SystemInfo | null>(null)
function fmtBytes(n: number) {
  if (!Number.isFinite(n) || n <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n, i = 0
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++ }
  return v.toFixed(i === 0 ? 0 : 1) + ' ' + units[i]
}
function fmtUptime(sec: number) {
  const d = Math.floor(sec / 86400), h = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60)
  return d ? msg('{d} 天 {h} 小时 {m} 分钟', { d, h, m }) : msg('{h} 小时 {m} 分钟', { h, m })
}
const loading = ref(false)
const error = ref<string | HealthError>('')
const state = ref<'loading' | 'ready' | 'read_error' | 'offline'>('loading')
const controls = ref<ServiceControlState | null>(null)
const controlLoading = ref<'stop' | 'restart' | null>(null)
const controlMessage = ref('')
const storageError = ref('')
const pending = ref<StoredReference | null>(null)
const unresolved = computed(() => pending.value !== null
  && (!pending.value.service_instance_id || !controls.value || pending.value.service_instance_id === controls.value.instance_id)
  && ['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown'].includes(pending.value.status ?? 'unknown'))
const previousInstance = computed(() => pending.value?.service_instance_id !== undefined && controls.value !== null
  && pending.value.service_instance_id !== controls.value.instance_id)
let controller: AbortController | null = null

function referenceContext() {
  return session?.instanceId && session.session ? { instance: session.instanceId, subject: session.session.subject } : null
}

function syncReference() {
  const scope = referenceContext()
  pending.value = null
  storageError.value = ''
  if (!scope) return
  try {
    pending.value = listReferences(scope.instance, scope.subject).filter(item => item.target === 'service.control').at(-1) ?? null
  } catch (failure) {
    storageError.value = failure instanceof ReferenceError ? failure.message : '无法加载上次服务控制的记录。'
  }
}

async function refresh() {
  if (loading.value) return
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  state.value = 'loading'
  controls.value = null
  try {
    const record = await fetchHealth(signal)
    const service = session?.authenticated ? await readServiceControl(signal) : null
    let sysInfo: SystemInfo | null = null
    if (session?.authenticated) {
      try {
        const r = await fetch('/api/v1/system-info', { signal, headers: { Accept: 'application/json' } })
        const j = await r.json()
        if (j.ok) sysInfo = j.data
      } catch { /* optional system info */ }
    }
    if (!signal.aborted) { health.value = record; systemInfo.value = sysInfo; if (service) controls.value = service; state.value = 'ready' }
  } catch (failure) {
    if (!signal.aborted) {
      error.value = failure instanceof HealthError ? failure : failure instanceof Error ? failure.message : '服务检测失败。'
      state.value = failure instanceof HealthError ? failure.kind : 'read_error'
    }
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

async function control(action: 'stop' | 'restart') {
  if (!controls.value?.available || controlLoading.value || unresolved.value || storageError.value) return
  if (!window.confirm(action === 'stop' ? msg('确认停止当前服务？') : msg('确认重启当前服务？'))) return
  const scope = referenceContext()
  if (!scope) return
  const reference: StoredReference = { ...newRequestRef(), target: 'service.control', service_instance_id: controls.value.instance_id, status: 'unknown' }
  try {
    saveReference(scope.instance, scope.subject, reference)
    pending.value = reference
  } catch (failure) {
    storageError.value = failure instanceof ReferenceError ? failure.message : '无法保存操作记录。'
    return
  }
  controlLoading.value = action
  controlMessage.value = ''
  try {
    const receipt = await controlService(action, controls.value.instance_id, reference)
    updateReference(scope.instance, scope.subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    pending.value = { ...reference, status: receipt.state, operation_id: receipt.id }
    controlMessage.value = action === 'stop' ? '已请求停止服务。' : '已请求重启服务。'
  } catch (failure) {
    controlMessage.value = failure instanceof ApiError && failure.kind === 'unknown'
      ? '无法确认服务控制是否成功，请刷新确认状态，不要重复操作。'
      : failure instanceof Error ? failure.message : '服务控制失败。'
    if (failure instanceof ApiError && failure.status !== undefined && failure.status >= 400 && failure.status < 500 && failure.status !== 401) {
      try {
        updateReference(scope.instance, scope.subject, reference.request_id, { status: 'rejected' })
        pending.value = { ...reference, status: 'rejected' }
      } catch (storageFailure) {
        storageError.value = storageFailure instanceof ReferenceError ? storageFailure.message : '无法更新操作记录。'
      }
    }
  } finally {
    controlLoading.value = null
  }
}

watch(() => session ? [session.instanceId, session.session, session.authenticated] : [], syncReference, { immediate: true })
onMounted(refresh)
onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <div class="section-heading">
    <h1 class="heading-6">{{ msg('服务状态') }}</h1>
    <button class="button-sm" type="button" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />{{ msg('刷新') }}</button>
  </div>
  <section class="service-panel" :aria-label="msg('服务状态')" :aria-busy="loading">
    <p class="status body-5" role="status" :data-state="state">
      <span class="status-indicator" aria-hidden="true"></span>
      {{ state === 'loading' ? msg('正在加载') : state === 'ready' ? msg('已连接') : state === 'offline' ? msg('离线') : msg('加载失败') }}
    </p>
    <p v-if="error" class="error body-6" role="alert">{{ typeof error === 'string' ? msg(error) : msg(error.source, error.params) }}</p>
    <ToastStack><p v-if="controlMessage" class="body-6" role="status">{{ msg(controlMessage) }}</p><p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p></ToastStack>


      <section v-if="pending" class="operation-receipt" :aria-label="msg('上次服务控制结果')"><p class="body-6">{{ unresolved ? msg('服务控制结果尚未确认，请不要重复操作。') : previousInstance ? msg('这是服务重启前的操作结果。') : msg('最近的服务控制结果') }}</p>

      <OperationPanel v-if="unresolved" compact :request-id="pending.request_id" @reference-change="syncReference" />
      </section>

    <div v-if="controls?.available" class="button-row" :aria-label="msg('服务控制')">
      <button class="button-sm" type="button" :disabled="controlLoading !== null || unresolved || Boolean(storageError)" @click="control('stop')"><Square :size="16" aria-hidden="true" />{{ controlLoading === 'stop' ? msg('正在停止') : msg('停止服务') }}</button>
      <button class="button-sm" type="button" :disabled="controlLoading !== null || unresolved || Boolean(storageError)" @click="control('restart')"><RotateCw :size="16" aria-hidden="true" />{{ controlLoading === 'restart' ? msg('正在重启') : msg('重启服务') }}</button>
    </div>
    <dl v-if="health" class="data-list">
      <div><dt>{{ msg('版本') }}</dt><dd>{{ health.version }}</dd></div>
      <div><dt>{{ msg('运行平台') }}</dt><dd>{{ health.platform }}</dd></div>
      <div><dt>{{ msg('启动时间') }}</dt><dd>{{ formatDateTime(health.started_at) }}</dd></div>
      <div><dt>{{ msg('服务编号') }}</dt><dd class="mono">{{ health.instance_id }}</dd></div>
    </dl>
    <template v-if="systemInfo">
      <h2 class="heading-6 sys-subtitle">{{ msg('系统资源') }}</h2>
      <dl class="data-list">
        <div><dt>{{ msg('CPU 使用率') }}</dt><dd>{{ msg('{usage}%（{cores} 核）', { usage: systemInfo.cpu_usage_percent, cores: systemInfo.cpu_cores }) }}</dd></div>
        <div><dt>{{ msg('系统负载 1 / 5 / 15 分钟') }}</dt><dd>{{ systemInfo.load_avg || '—' }}</dd></div>
        <div><dt>{{ msg('内存使用') }}</dt><dd>{{ fmtBytes(systemInfo.mem_used_bytes) }} / {{ fmtBytes(systemInfo.mem_total_bytes) }}{{ msg('（{usage}%）', { usage: systemInfo.mem_usage_percent }) }}</dd></div>
        <div><dt>{{ msg('面板进程占用内存') }}</dt><dd>{{ fmtBytes(systemInfo.process_memory_bytes) }}</dd></div>
        <div><dt>{{ msg('磁盘已用 / 总量') }}</dt><dd>{{ fmtBytes(systemInfo.disk_used_bytes) }} / {{ fmtBytes(systemInfo.disk_total_bytes) }}</dd></div>
        <div><dt>{{ msg('磁盘可用') }}</dt><dd>{{ fmtBytes(systemInfo.disk_free_bytes) }}</dd></div>
      </dl>
      <h2 class="heading-6 sys-subtitle">{{ msg('运行环境') }}</h2>
      <dl class="data-list">
        <div><dt>{{ msg('主机名') }}</dt><dd>{{ systemInfo.hostname }}</dd></div>
        <div><dt>{{ msg('操作系统') }}</dt><dd>{{ systemInfo.os_name }}</dd></div>
        <div><dt>{{ msg('主进程 PID') }}</dt><dd class="mono">{{ systemInfo.pid }}</dd></div>
        <div><dt>{{ msg('面板已运行') }}</dt><dd>{{ fmtUptime(systemInfo.uptime_seconds) }}</dd></div>
        <div><dt>{{ msg('数据目录') }}</dt><dd class="mono">{{ systemInfo.data_dir }}</dd></div>
        <div><dt>{{ msg('系统时区') }}</dt><dd>{{ systemInfo.timezone }}</dd></div>
      </dl>
    </template>
    <div v-else-if="loading" class="skeleton" aria-hidden="true"><span></span><span></span><span></span></div>
  </section>
</template>

<style scoped>
.service-panel {
  display: grid;
  gap: 16px;
  padding: 20px;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: var(--surface);
  box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22);
}
.service-panel .status { margin: 0; }
.service-panel .data-list { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px 14px; }
.service-panel .data-list > div { display: grid; gap: 3px; padding: 10px 12px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.sys-subtitle { margin: 6px 0 0; font-size: 14px; color: #4b5563; }
.button-row { display: flex; flex-wrap: wrap; gap: 8px; margin: 0; }
.operation-receipt { padding: 14px 16px; border: 1px solid var(--line); border-radius: 12px; background: #fafbfe; }
@media (max-width: 640px) {
  .service-panel { padding: 16px; }
  .service-panel .data-list { grid-template-columns: minmax(0, 1fr); }
  .service-panel .data-list > div:nth-last-child(-n+2) { grid-column: auto; }
}
</style>
