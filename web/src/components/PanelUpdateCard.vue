<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { CheckCircle2, Eye, RefreshCw, X } from '@lucide/vue'
import {
  getUpdateInfo, getUpdateReleases, getUpdateSources, getUpdateState, testUpdateSource, startUpdate, updatePhaseLabels,
  type UpdateInfo, type UpdateRelease, type UpdateSource, type UpdateState,
} from '../panel-update'
import { renderMarkdown } from '../markdown'
import ServiceProxyBindings from './ServiceProxyBindings.vue'

const info = ref<UpdateInfo | null>(null)
const releases = ref<UpdateRelease[]>([])
const sources = ref<UpdateSource[]>([])
const customSources = ref<string[]>([])
const customInput = ref('')
const selectedVersion = ref('')
const selectedSource = ref(localStorage.getItem('fls-go-update-source') || 'gh-proxy')
const customSelectedUrl = ref(localStorage.getItem('fls-go-custom-source-url') || '')
const acknowledged = ref(false)
const loading = ref(false)
const busyTesting = ref(false)
const testingCurrent = ref(false)
const currentStatusText = ref('')
const error = ref('')
const notice = ref('')
const state = ref<UpdateState>({ id: '', phase: 'idle', version: '', bytes: 0, total: 0 })
const reconnecting = ref(false)
const reconnectFailed = ref(false)
const showChangelog = ref(false)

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

const sourceOptions = computed(() => [
  ...sources.value,
  ...customSources.value.map(url => {
    try { return { id: 'custom:' + url, name: '自定义：' + new URL(url).host, base: url } }
    catch { return { id: 'custom:' + url, name: '自定义：' + url, base: url } }
  }),
])

function currentSourceUrl(): string {
  if (selectedSource.value === '__custom_new') return customInput.value.trim()
  if (selectedSource.value.startsWith('custom:')) return selectedSource.value.slice('custom:'.length)
  return ''
}

async function loadAll() {
  loading.value = true
  error.value = ''
  try {
    const [s, rel] = await Promise.all([getUpdateSources(), getUpdateReleases()])
    sources.value = s.sources
    customSources.value = s.custom
    releases.value = rel
    if (!selectedVersion.value && rel.length) selectedVersion.value = rel[0]!.tag_name
    if (selectedSource.value === 'custom' && customSelectedUrl.value) {
      selectedSource.value = 'custom:' + customSelectedUrl.value
    }
    getUpdateInfo().then(i => { info.value = i }).catch(() => {})
    const st = await getUpdateState().catch(() => null)
    if (st) state.value = st
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载版本列表失败'
  } finally {
    loading.value = false
  }
}

async function testOne(id: string, url = '') {
  currentStatusText.value = '测速中…'
  try {
    const res = await testUpdateSource(id, url)
    currentStatusText.value = res.ok ? `可用 · ${res.latency_ms} ms` : (res.error || '不可用')
  } catch {
    currentStatusText.value = '测速失败'
  }
}

async function testCurrent() {
  testingCurrent.value = true
  try {
    const url = currentSourceUrl()
    if (url) { await testOne('custom:' + url, url); return }
    await testOne(selectedSource.value)
  } finally {
    testingCurrent.value = false
  }
}

async function testAll() {
  busyTesting.value = true
  // Show summary in status area without stretching cards.
  let okCount = 0, total = 0, bestId = selectedSource.value, bestMs = Infinity
  for (const s of sourceOptions.value) {
    total++
    currentStatusText.value = `测速中 (${okCount}/${total})…`
    const res = await testUpdateSource(s.id).catch(() => null)
    if (res?.ok) {
      okCount++
      if (res.latency_ms < bestMs) { bestMs = res.latency_ms; bestId = s.id }
    }
  }
  currentStatusText.value = `测速完成：${okCount}/${total} 个可用` + (bestMs < Infinity ? `，最快 ${bestMs} ms` : '')
  if (bestMs < Infinity) selectSource(bestId)
  busyTesting.value = false
}

function selectSource(id: string) {
  selectedSource.value = id
  currentStatusText.value = ''
  localStorage.setItem('fls-go-update-source', id)
  const u = currentSourceUrl()
  if (u) localStorage.setItem('fls-go-custom-source-url', u)
}

async function start() {
  if (!selectedVersion.value || !acknowledged.value || active.value) return
  const url = currentSourceUrl()
  if (selectedSource.value === '__custom_new' && !url) { error.value = '请输入自定义加速源地址'; return }
  error.value = ''
  notice.value = ''
  try {
    const st = await startUpdate(selectedVersion.value, selectedSource.value.startsWith('custom:') ? 'custom:' + url : selectedSource.value, url)
    state.value = st
    failedStreak = 0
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
      if (reconnecting.value) return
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

      <div class="field source-field">
        <label for="update-source">GitHub 下载加速源</label>
        <div class="source-row">
          <select id="update-source" :value="selectedSource" :disabled="active" @change="selectSource(($event.target as HTMLSelectElement).value)">
            <option v-for="s in sourceOptions" :key="s.id" :value="s.id">{{ s.name }}</option>
            <option value="__custom_new">自定义加速源…</option>
          </select>
          <button type="button" class="button-sm source-btn" :disabled="testingCurrent || active" @click="testCurrent">{{ testingCurrent ? '测速中' : '测速' }}</button>
          <button type="button" class="button-sm source-btn" :disabled="busyTesting || active" @click="testAll">{{ busyTesting ? '测速中…' : '全部测速' }}</button>
        </div>
        <input
          v-if="selectedSource === '__custom_new'"
          v-model="customInput"
          class="custom-source-input"
          type="text"
          placeholder="输入加速源前缀，如 https://gh-proxy.com/"
          aria-label="自定义加速源地址"
          :disabled="active"
          @blur="customInput = customInput.trim()"
        />
        <p v-if="currentStatusText" class="caption-2 source-status-text" aria-live="polite">{{ currentStatusText }}</p>
      </div>

      <div v-if="selectedRelease" class="field">
        <div class="changelog-header">
          <label>更新日志（{{ selectedRelease.tag_name }}）</label>
          <button type="button" class="icon-button changelog-view-btn" title="在新窗口查看完整更新日志" aria-label="查看完整更新日志" @click="showChangelog = true">
            <Eye :size="17" />
          </button>
        </div>
        <p class="caption-2 changelog-hint">点击右侧图标可查看排版后的完整 Markdown 更新说明。</p>
      </div>

      <div v-if="state.phase !== 'idle' || active || reconnecting" class="progress-card" role="status">
        <p>{{ reconnecting ? '正在等待新版本启动并连接…' : updatePhaseLabels[state.phase] || state.phase }}<span v-if="state.version"> · {{ state.version }}</span></p>
        <progress v-if="state.total > 0" :value="Math.min(state.bytes, state.total)" :max="state.total"></progress>
        <progress v-else></progress>
        <p class="caption-2">{{ percent }}% · {{ bytesText }}</p>
        <p v-if="reconnectFailed" class="error body-6">自动重连超时，请稍后手动刷新页面确认状态。</p>
      </div>

      <details class="proxy-settings-details">
        <summary class="body-6">为面板更新单独指定代理（当前未设置或可在「代理管理」配置）</summary>
        <ServiceProxyBindings compact />
      </details>
      <label class="checkbox-field body-6">
        <input type="checkbox" v-model="acknowledged" :disabled="active" />
        <span>我确认更新后重启服务（更新失败会自动回滚到当前版本）</span>
      </label>
      <button type="button" class="button-sm primary-button" :disabled="!selectedVersion || !acknowledged || active" @click="start">
        <CheckCircle2 :size="16" aria-hidden="true" />{{ active ? '正在更新…' : '立即更新并重启' }}
      </button>
    </div>

    <Teleport to="body">
      <div v-if="showChangelog && selectedRelease" class="changelog-backdrop" @click.self="showChangelog = false" @keydown.esc="showChangelog = false">
        <section class="changelog-dialog" role="dialog" aria-modal="true" :aria-label="'更新日志 ' + selectedRelease.tag_name">
          <header class="changelog-dialog-header">
            <h3 class="heading-6">更新日志 · {{ selectedRelease.tag_name }}</h3>
            <button type="button" class="icon-button" aria-label="关闭更新日志" @click="showChangelog = false"><X :size="20" /></button>
          </header>
          <div class="markdown-body" v-html="renderMarkdown(selectedRelease.body || '该版本暂无更新说明')"></div>
        </section>
      </div>
    </Teleport>
  </section>
</template>

<style scoped>
.update-form { display: grid; gap: 14px; margin-top: 12px; max-width: 620px; }
.source-field label { display: block; margin-bottom: 6px; font-weight: 500; }
.source-row { display: flex; gap: 8px; align-items: stretch; }
.source-row select { flex: 1; min-width: 0; }
.source-btn { flex-shrink: 0; white-space: nowrap; padding: 0 12px; }
.custom-source-input { margin-top: 8px; width: 100%; }
.source-status-text { margin: 6px 0 0; min-height: 18px; }
.changelog-header { display: flex; align-items: center; gap: 8px; }
.changelog-header label { font-weight: 500; }
.changelog-view-btn { display: inline-flex; align-items: center; justify-content: center; width: 30px; height: 30px; border-radius: 6px; color: var(--primary, #2563eb); }
.changelog-view-btn:hover { background: #eef4ff; }
.changelog-hint { margin: 4px 0 0; }
.progress-card { padding: 12px; border: 1px solid var(--line, #dfe2e7); border-radius: 8px; background: #f8f9fc; }
.progress-card progress { width: 100%; height: 10px; }
.proxy-settings-details { margin: 4px 0; }
.proxy-settings-details summary { cursor: pointer; color: var(--primary, #2563eb); }
.proxy-settings-details :deep(.service-proxy-box) { margin-top: 10px; margin-bottom: 0; }
</style>

<style>
.changelog-backdrop { position: fixed; inset: 0; z-index: 1200; background: rgba(15, 23, 42, 0.45); display: flex; align-items: center; justify-content: center; padding: 20px; }
.changelog-dialog { background: #fff; border-radius: 12px; box-shadow: 0 20px 50px rgba(0,0,0,0.18); width: min(860px, 100%); max-height: min(84dvh, 900px); display: flex; flex-direction: column; overflow: hidden; }
.changelog-dialog-header { display: flex; align-items: center; justify-content: space-between; padding: 16px 20px; border-bottom: 1px solid #e5e7eb; }
.changelog-dialog-header h3 { margin: 0; }
.markdown-body { padding: 20px 24px 28px; overflow-y: auto; line-height: 1.7; color: #1f2937; font-size: 14px; word-break: break-word; }
.markdown-body h1, .markdown-body h2, .markdown-body h3, .markdown-body h4 { margin: 18px 0 10px; line-height: 1.35; color: #111827; }
.markdown-body h1:first-child, .markdown-body h2:first-child { margin-top: 0; }
.markdown-body p { margin: 8px 0; }
.markdown-body ul, .markdown-body ol { padding-left: 22px; margin: 8px 0; }
.markdown-body li { margin: 4px 0; }
.markdown-body code { background: #f3f4f6; padding: 2px 5px; border-radius: 4px; font-size: 0.9em; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.markdown-body pre { background: #111827; color: #f9fafb; padding: 14px; border-radius: 8px; overflow-x: auto; margin: 12px 0; }
.markdown-body pre code { background: transparent; color: inherit; padding: 0; }
.markdown-body a { color: #2563eb; text-decoration: underline; }
.markdown-body blockquote { margin: 10px 0; padding: 6px 12px; border-left: 4px solid #93c5fd; background: #eff6ff; color: #374151; }
.markdown-body hr { border: none; border-top: 1px solid #e5e7eb; margin: 16px 0; }
.markdown-body table { width: 100%; border-collapse: collapse; margin: 12px 0; display: block; overflow-x: auto; }
.markdown-body th, .markdown-body td { border: 1px solid #e5e7eb; padding: 7px 10px; text-align: left; white-space: nowrap; }
.markdown-body th { background: #f9fafb; font-weight: 600; }
</style>
