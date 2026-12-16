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
    storageError.value = failure instanceof ReferenceError ? failure.message : '无法读取原服务控制请求。'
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
      error.value = failure instanceof Error ? failure.message : '健康检查失败。'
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
    storageError.value = failure instanceof ReferenceError ? failure.message : '无法保存原服务控制请求。'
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
      ? '服务控制结果未知，请刷新确认状态，不要重复提交。'
      : failure instanceof Error ? failure.message : '服务控制失败。'
    if (failure instanceof ApiError && failure.status !== undefined && failure.status >= 400 && failure.status < 500 && failure.status !== 401) {
      try {
        updateReference(scope.instance, scope.subject, reference.request_id, { status: 'rejected' })
        pending.value = { ...reference, status: 'rejected' }
      } catch (storageFailure) {
        storageError.value = storageFailure instanceof ReferenceError ? storageFailure.message : '无法更新原服务控制请求。'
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
  <section aria-label="服务健康状态" :aria-busy="loading">
    <p class="status body-5" role="status" :data-state="state">
      <span class="status-indicator" aria-hidden="true"></span>
      {{ state === 'loading' ? '正在读取' : state === 'ready' ? '已连接' : state === 'offline' ? '离线' : '读取失败' }}
    </p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="controlMessage" class="body-6" role="status">{{ controlMessage }}</p>
    <div v-if="controls?.available" class="button-row" aria-label="服务控制">
      <button class="button-sm" type="button" :disabled="controlLoading !== null || unresolved || Boolean(storageError)" @click="control('stop')"><Square :size="16" aria-hidden="true" />{{ controlLoading === 'stop' ? '正在停止' : '停止服务' }}</button>
      <button class="button-sm" type="button" :disabled="controlLoading !== null || unresolved || Boolean(storageError)" @click="control('restart')"><RotateCw :size="16" aria-hidden="true" />{{ controlLoading === 'restart' ? '正在重启' : '重启服务' }}</button>
    </div>
    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <section v-if="pending" class="operation-receipt" aria-label="原服务控制回执">
      <p class="body-6">{{ unresolved ? '服务控制结果待核对，请勿重复提交。' : previousInstance ? '此回执属于之前的服务实例。' : '最近的服务控制回执' }}</p>
      <details><summary>查看原操作</summary><OperationPanel :request-id="pending.request_id" @reference-change="syncReference" /></details>
    </section>
    <dl v-if="health" class="data-list">
      <div><dt>版本</dt><dd>{{ health.version }}</dd></div>
      <div><dt>提交</dt><dd class="mono">{{ health.commit }}</dd></div>
      <div><dt>平台</dt><dd>{{ health.platform }}</dd></div>
      <div><dt>Go</dt><dd>{{ health.go_version }}</dd></div>
      <div><dt>启动时间</dt><dd>{{ health.started_at }}</dd></div>
      <div><dt>实例</dt><dd class="mono">{{ health.instance_id }}</dd></div>
      <div><dt>Web SHA256</dt><dd class="mono">{{ health.web_sha256 }}</dd></div>
    </dl>
    <div v-else-if="loading" class="skeleton" aria-hidden="true"><span></span><span></span><span></span></div>
  </section>
</template>

<style scoped>
.button-row { display: flex; flex-wrap: wrap; gap: 8px; margin: 16px 0; }
</style>
