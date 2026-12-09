<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { fetchHealth, HealthError, type Health } from './health'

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
      error.value = failure instanceof Error ? failure.message : 'Health check failed.'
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
  <header class="topbar">
    <span class="brand title-3">FLS Go</span>
    <span class="caption-2">Service</span>
  </header>
  <main>
    <div class="section-heading">
      <h1 class="heading-6">Connection status</h1>
      <button class="button-sm" type="button" :disabled="loading" @click="refresh">Refresh</button>
    </div>
    <section aria-label="Service health" :aria-busy="loading">
      <p class="status body-5" role="status" :data-state="state">
        <span class="status-indicator" aria-hidden="true"></span>
        {{ state === 'loading' ? 'Checking' : state === 'ready' ? 'Connected' : state === 'offline' ? 'Offline' : 'Read failed' }}
      </p>
      <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
      <dl v-if="health">
        <div><dt>Version</dt><dd>{{ health.version }}</dd></div>
        <div><dt>Commit</dt><dd class="mono">{{ health.commit }}</dd></div>
        <div><dt>Platform</dt><dd>{{ health.platform }}</dd></div>
        <div><dt>Go</dt><dd>{{ health.go_version }}</dd></div>
        <div><dt>Started</dt><dd>{{ health.started_at }}</dd></div>
        <div><dt>Instance</dt><dd class="mono">{{ health.instance_id }}</dd></div>
        <div><dt>Web SHA256</dt><dd class="mono">{{ health.web_sha256 }}</dd></div>
      </dl>
      <div v-else-if="loading" class="skeleton" aria-hidden="true"><span></span><span></span><span></span></div>
    </section>
  </main>
</template>
