<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RefreshCw, RotateCw, Square } from '@lucide/vue'
import { getActivePinia } from 'pinia'
import { ApiError, newRequestRef } from '../api'
import { fetchHealth, HealthError, type Health } from '../health'
import { controlService, readServiceControl, type ServiceControlState } from '../service'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import OperationPanel from '../components/OperationPanel.vue'
import SectionTabs from '../components/SectionTabs.vue'
import ToastStack from '../components/ToastStack.vue'

const session = getActivePinia() ? useSessionStore() : null
const health = ref<Health | null>(null)
const loading = ref(false)
const error = ref('')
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
    if (!signal.aborted) { health.value = record; if (service) controls.value = service; state.value = 'ready' }
  } catch (failure) {
    if (!signal.aborted) {
      error.value = failure instanceof Error ? failure.message : '服务检测失败。'
      state.value = failure instanceof HealthError ? failure.kind : 'read_error'
    }
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

async function control(action: 'stop' | 'restart') {
  if (!controls.value?.available || controlLoading.value || unresolved.value || storageError.value) return
  if (!window.confirm(action === 'stop' ? '确认停止当前服务？' : '确认重启当前服务？')) return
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
    <h1 class="heading-6">服务状态</h1>
    <button class="button-sm" type="button" :disabled="loading" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />刷新</button>
  </div>
  <SectionTabs section="overview" />
  <section class="service-panel" aria-label="服务状态" :aria-busy="loading">
    <p class="status body-5" role="status" :data-state="state">
      <span class="status-indicator" aria-hidden="true"></span>
      {{ state === 'loading' ? '正在加载' : state === 'ready' ? '已连接' : state === 'offline' ? '离线' : '加载失败' }}
    </p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <ToastStack><p v-if="controlMessage" class="body-6" role="status">{{ controlMessage }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p></ToastStack>


      <section v-if="pending" class="operation-receipt" aria-label="上次服务控制结果"><p class="body-6">{{ unresolved ? '服务控制结果尚未确认，请不要重复操作。' : previousInstance ? '这是服务重启前的操作结果。' : '最近的服务控制结果' }}</p>

      <details><summary>查看操作记录</summary><OperationPanel :request-id="pending.request_id" @reference-change="syncReference" /></details>
      </section>

    <div v-if="controls?.available" class="button-row" aria-label="服务控制">
      <button class="button-sm" type="button" :disabled="controlLoading !== null || unresolved || Boolean(storageError)" @click="control('stop')"><Square :size="16" aria-hidden="true" />{{ controlLoading === 'stop' ? '正在停止' : '停止服务' }}</button>
      <button class="button-sm" type="button" :disabled="controlLoading !== null || unresolved || Boolean(storageError)" @click="control('restart')"><RotateCw :size="16" aria-hidden="true" />{{ controlLoading === 'restart' ? '正在重启' : '重启服务' }}</button>
    </div>
    <dl v-if="health" class="data-list">
      <div><dt>版本</dt><dd>{{ health.version }}</dd></div>
      <div><dt>运行平台</dt><dd>{{ health.platform }}</dd></div>
      <div><dt>启动时间</dt><dd>{{ health.started_at }}</dd></div>
      <div><dt>服务编号</dt><dd class="mono">{{ health.instance_id }}</dd></div>
    </dl>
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
.service-panel .data-list > div:nth-last-child(-n+2) { grid-column: 1 / -1; }
.button-row { display: flex; flex-wrap: wrap; gap: 8px; margin: 0; }
.operation-receipt { padding: 14px 16px; border: 1px solid var(--line); border-radius: 12px; background: #fafbfe; }
@media (max-width: 640px) {
  .service-panel { padding: 16px; }
  .service-panel .data-list { grid-template-columns: minmax(0, 1fr); }
  .service-panel .data-list > div:nth-last-child(-n+2) { grid-column: auto; }
}
</style>
