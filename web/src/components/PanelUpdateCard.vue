<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { CheckCircle2, RefreshCw } from '@lucide/vue'
import {
  getUpdateInfo, getUpdateReleases, getUpdateSources, getUpdateState, testUpdateSource, startUpdate, updatePhaseLabels,
  type UpdateInfo, type UpdateRelease, type UpdateSource, type UpdateState,
} from '../panel-update'
import { api } from '../api'

const info = ref<UpdateInfo | null>(null)
const releases = ref<UpdateRelease[]>([])
const sources = ref<UpdateSource[]>([])
const selectedVersion = ref('')
const selectedSource = ref(localStorage.getItem('fls-go-update-source') || 'gh-proxy')
const acknowledged = ref(false)
const loading = ref(false)
const busyTesting = ref(false)
const sourceStatus = ref<Record<string, string>>({})
const error = ref('')
const notice = ref('')
const state = ref<UpdateState>({ id: '', phase: 'idle', version: '', bytes: 0, total: 0 })
const reconnecting = ref(false)
const reconnectFailed = ref(false)

let timer: ReturnType<typeof setInterval> | undefined
let pollEpoch = 0
let failedStreak = 0

const selectedRelease = computed(() => releases.value.find(r => r.tag_name === selectedVersion.value) ?? null)
const active = computed(() => ['downloading', 'verifying', 'restarting'].includes(state.value.phase) || reconnecting.value)
const percent = computed(() => {
  if (!state.value.total || state.value.total <= 0) return 0
  return Math.min(100, Math.floor(state.value.bytes * 100 / state.value.total))
})
const bytesText = computed(() => {
  const mb = (n: number) => (n / 1024 / 1024).toFixed(1)
  return state.value.total > 0 ? `${mb(state.value.bytes)} / ${mb(state.value.total)} MB` : `${mb(state.value.bytes)} MB`
})

async function loadAll() {
  loading.value = true
  error.value = ''
  try {
    const [s, rel] = await Promise.all([getUpdateSources(), getUpdateReleases()])
    sources.value = s
    releases.value = rel
    if (!selectedVersion.value && rel.length) selectedVersion.value = rel[0]!.tag_name
    // Fetch info without failing if GitHub is momentarily unreachable.
    getUpdateInfo().then(i => { info.value = i }).catch(() => {})
    const st = await getUpdateState().catch(() => null)
    if (st) state.value = st
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载版本列表失败'
  } finally {
    loading.value = false
  }
}

async function testOne(id: string) {
  sourceStatus.value[id] = '测速中…'
  try {
    const res = await testUpdateSource(id)
    sourceStatus.value[id] = res.ok ? `${res.latency_ms} ms` : (res.error || '不可用')
  } catch (e) {
    sourceStatus.value[id] = '测速失败'
  }
}

async function testAll() {
  busyTesting.value = true
  await Promise.allSettled(sources.value.map(s => testOne(s.id)))
  busyTesting.value = false
}

function saveSource(id: string) {
  selectedSource.value = id
  localStorage.setItem('fls-go-update-source', id)
}

async function start() {
  if (!selectedVersion.value || !acknowledged.value || active.value) return
  error.value = ''
  notice.value = ''
  try {
    const st = await startUpdate(selectedVersion.value, selectedSource.value)
    state.value = st
    startPolling()
  } catch (e) {
    error.value = e instanceof Error ? e.message : '无法开始更新'
  }
}

function startPolling() {
  stopPolling()
  const myEpoch = ++pollEpoch
  timer = setInterval(async () => {
    try {
      const st = await getUpdateState()
      if (myEpoch !== pollEpoch) return
      if (st.phase !== 'failed' && st.phase !== 'rolled_back') failedStreak = 0
      state.value = st
      if (reconnecting.value) {
        // Once reconnecting is in progress, let beginReconnect verify the new version via /health.
        return
      }
      if (st.phase === 'restarting') {
        beginReconnect()
      } else if (st.phase === 'succeeded') {
        stopPolling()
        reconnecting.value = false
        notice.value = '面板已更新到 ' + st.version
        setTimeout(() => window.location.reload(), 1200)
      } else if (st.phase === 'failed' || st.phase === 'rolled_back') {
        failedStreak++
        if (failedStreak >= 3) {
          stopPolling()
          error.value = st.error || '更新未完成'
        }
      }
    } catch {
      // Service may be restarting right now.
      if (state.value.phase === 'restarting' || state.value.phase === 'verifying') beginReconnect()
    }
  }, 1000)
}
function stopPolling() { if (timer) { clearInterval(timer); timer = undefined } }

function beginReconnect() {
  if (reconnecting.value) return
  reconnecting.value = true
  error.value = ''
  const started = Date.now()
  const check = setInterval(async () => {
    if (Date.now() - started > 60000) {
      clearInterval(check)
      reconnecting.value = false
      reconnectFailed.value = true
      return
    }
    try {
      const r = await fetch('/api/v1/health', { cache: 'no-store' })
      if (!r.ok) return
      const j = await r.json()
      const version = j?.data?.version
      if (version === state.value.version.replace(/^v/, '')) {
        clearInterval(check)
        reconnecting.value = false
        notice.value = '已更新到 ' + version + '，正在刷新页面…'
        setTimeout(() => window.location.reload(), 800)
      }
    } catch { /* still restarting */ }
  }, 1500)
}

onMounted(async () => {
  await loadAll()
  if (active.value) startPolling()
})
onBeforeUnmount(() => { stopPolling(); pollEpoch++ })
void api
</script>

<template>
  <section class="settings-group" aria-label="面板在线更新">
    <div class="section-heading">
      <h2 class="heading-6">面板更新</h2>
      <button type="button" class="icon-button" title="刷新版本列表" :disabled="loading || active" @click="loadAll"><RefreshCw :size="16" /></button>
    </div>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="notice" class="body-6" role="status">{{ notice }}</p>

    <dl class="data-list">
      <div><dt>当前版本</dt><dd>{{ info?.current || '加载中' }}</dd></div>
      <div><dt>最新版本</dt><dd>{{ info?.latest || releases[0]?.tag_name || '—' }}<span v-if="info?.available" class="caption-2"> · 有新版本可更新</span></dd></div>
    </dl>

    <div class="update-form">
      <div class="field">
        <label for="update-version">选择版本</label>
        <select id="update-version" v-model="selectedVersion" :disabled="loading || active">
          <option v-for="r in releases" :key="r.tag_name" :value="r.tag_name">{{ r.tag_name }}{{ r.prerelease ? '（预发布）' : '（正式版）' }}</option>
        </select>
      </div>
      <div class="field">
        <div class="label-row">
          <label for="update-source">GitHub 下载加速源</label>
          <button type="button" class="button-sm" :disabled="busyTesting || active" @click="testAll">{{ busyTesting ? '测速中…' : '批量测速' }}</button>
        </div>
        <div class="source-list">
          <label v-for="s in sources" :key="s.id" class="source-option" :class="{ selected: selectedSource === s.id }">
            <input type="radio" name="update-source" :value="s.id" :checked="selectedSource === s.id" :disabled="active" @change="saveSource(s.id)" />
            <span class="source-name">{{ s.name }}</span>
            <span class="caption-2">{{ sourceStatus[s.id] || '' }}</span>
          </label>
        </div>
      </div>

      <div v-if="selectedRelease" class="field">
        <label>更新日志（{{ selectedRelease.tag_name }}）</label>
        <pre class="changelog">{{ selectedRelease.body || '该版本暂无更新说明' }}</pre>
      </div>

      <div v-if="state.phase !== 'idle' || active || reconnecting" class="progress-card" role="status">
        <p>{{ reconnecting ? '正在等待新版本启动并连接…' : updatePhaseLabels[state.phase] || state.phase }}<span v-if="state.version"> · {{ state.version }}</span></p>
        <progress v-if="state.total > 0" :value="Math.min(state.bytes, state.total)" :max="state.total"></progress>
        <progress v-else></progress>
        <p class="caption-2">{{ percent }}% · {{ bytesText }}</p>
        <p v-if="reconnectFailed" class="error body-6">自动重连超时，请稍后手动刷新页面确认状态。</p>
      </div>

      <label class="checkbox-field body-6">
        <input type="checkbox" v-model="acknowledged" :disabled="active" />
        <span>我确认更新后重启服务（更新失败会自动回滚到当前版本）</span>
      </label>
      <button type="button" class="button-sm primary-button" :disabled="!selectedVersion || !acknowledged || active" @click="start">
        <CheckCircle2 :size="16" aria-hidden="true" />{{ active ? '正在更新…' : '立即更新并重启' }}
      </button>
    </div>
  </section>
</template>

<style scoped>
.update-form { display: grid; gap: 14px; margin-top: 12px; }
.label-row { display: flex; align-items: center; justify-content: space-between; gap: 10px; margin-bottom: 6px; }
.source-list { display: grid; gap: 6px; }
.source-option { display: flex; align-items: center; gap: 10px; padding: 8px 10px; border: 1px solid var(--line); border-radius: 8px; cursor: pointer; }
.source-option.selected { border-color: var(--primary); background: #f4f8ff; }
.source-name { font-weight: 600; }
.source-option .caption-2 { margin-left: auto; }
.changelog { max-height: 220px; overflow: auto; padding: 12px; margin: 0; border: 1px solid var(--line); border-radius: 8px; background: #f8f9fc; white-space: pre-wrap; word-break: break-word; font-size: 13px; line-height: 1.6; color: var(--ink); font-family: inherit; }
.progress-card { padding: 12px; border: 1px solid var(--line); border-radius: 8px; background: #f8f9fc; }
.progress-card progress { width: 100%; height: 10px; }
</style>
