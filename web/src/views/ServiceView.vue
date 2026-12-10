<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { RefreshCw } from '@lucide/vue'
import { fetchHealth, HealthError, type Health } from '../health'

const health = ref<Health | null>(null)
const loading = ref(false)
const error = ref('')
const state = ref<'loading' | 'ready' | 'read_error' | 'offline'>('loading')
let controller: AbortController | null = null

async function refresh() {
  if (loading.value) return
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  state.value = 'loading'
  try {
    const record = await fetchHealth(signal)
    if (!signal.aborted) { health.value = record; state.value = 'ready' }
  } catch (failure) {
    if (!signal.aborted) {
      error.value = failure instanceof Error ? failure.message : '健康检查失败。'
      state.value = failure instanceof HealthError ? failure.kind : 'read_error'
    }
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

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
