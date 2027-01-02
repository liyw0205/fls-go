<script setup lang="ts">
import { msg } from '../i18n'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { CheckCircle2, Eye, RefreshCw, X } from '@lucide/vue'
import {
  getUpdateInfo, getUpdateReleases, getUpdateState, startUpdate, updateErrorMessage, updatePhaseLabels,
  type UpdateInfo, type UpdateRelease, type UpdateState,
} from '../panel-update'
import { renderMarkdown } from '../markdown'
import { getServiceProxies } from '../service-proxies'
import GithubAccelSelect from './GithubAccelSelect.vue'
import { useDialogLayer } from './dialog-focus'

const info = ref<UpdateInfo | null>(null)
const releases = ref<UpdateRelease[]>([])
const selectedVersion = ref('')
const acknowledged = ref(false)
const loading = ref(false)
const error = ref('')
const notice = ref('')
const state = ref<UpdateState>({ id: '', phase: 'idle', version: '', bytes: 0, total: 0 })
const reconnecting = ref(false)
const reconnectFailed = ref(false)
const showChangelog = ref(false)
const changelogDialog = useDialogLayer(() => { showChangelog.value = false })

let timer: ReturnType<typeof setInterval> | undefined
let pollEpoch = 0
let failedStreak = 0

const selectedRelease = computed(() => releases.value.find(r => r.tag_name === selectedVersion.value) ?? null)
const active = computed(() => ['downloading', 'verifying', 'restarting'].includes(state.value.phase) || reconnecting.value)
const showProgress = computed(() => active.value || ['failed', 'rolled_back'].includes(state.value.phase))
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
    const rel = await getUpdateReleases()
    releases.value = rel
    if (!selectedVersion.value && rel.length) selectedVersion.value = rel[0]!.tag_name
    getUpdateInfo().then(i => { info.value = i }).catch(() => {})
    const st = await getUpdateState().catch(() => null)
    if (st) state.value = st
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载版本列表失败'
  } finally {
    loading.value = false
  }
}


async function start() {
  if (!selectedVersion.value || !acknowledged.value || active.value) return
  error.value = ''
  notice.value = ''
  try {
    const selectedProxy = await getServiceProxies().catch(() => ({ panel_update: '' }))
    const bound = selectedProxy.panel_update || ''
    const source = bound.startsWith('builtin:') ? bound.slice('builtin:'.length) : 'direct'
    const st = await startUpdate(selectedVersion.value, source)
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
        notice.value = msg('面板已更新到 {version}', { version: st.version })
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
        notice.value = msg('已更新到 {version}，正在刷新页面…', { version })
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
  <section class="settings-group" :aria-label="msg('面板在线更新')">
    <div class="section-heading">
      <h2 class="heading-6">{{ msg('面板更新') }}</h2>
      <div class="heading-toolbar"><button type="button" class="icon-button" :title="msg('刷新版本列表')" :aria-label="msg('刷新版本列表')" :disabled="loading || active" @click="loadAll"><RefreshCw :size="18" aria-hidden="true" /></button></div>
    </div>
    <p v-if="error" class="error body-6" role="alert">{{ updateErrorMessage(error) }}</p>
    <p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p>

    <dl class="data-list">
      <div><dt>{{ msg('当前版本') }}</dt><dd>{{ info?.current || msg('加载中') }}</dd></div>
      <div><dt>{{ msg('最新版本') }}</dt><dd>{{ info?.latest || releases[0]?.tag_name || '—' }}<span v-if="info?.available" class="caption-2"> · {{ msg('有新版本可更新') }}</span></dd></div>
    </dl>

    <div class="update-form">
      <div class="field">
        <label for="update-version">{{ msg('选择版本') }}</label>
        <select id="update-version" v-model="selectedVersion" :disabled="loading || active">
          <option v-for="r in releases" :key="r.tag_name" :value="r.tag_name">{{ r.tag_name }}{{ r.prerelease ? msg('（预发布）') : msg('（正式版）') }}</option>
        </select>
      </div>

      <div class="proxy-update-field">
        <label class="proxy-update-label">{{ msg('面板更新下载源 / 代理') }}</label>
        <GithubAccelSelect scope="panel_update" :label="msg('面板更新源/代理')" :hint="msg('可选直连、内置 GitHub 加速源或代理列表中的 HTTP/SOCKS 网络代理；选择后立即保存生效，失败时自动尝试备用源。')" />
      </div>

      <div v-if="selectedRelease" class="field">
        <div class="changelog-header">
          <label>{{ msg('更新日志（{version}）', { version: selectedRelease.tag_name }) }}</label>
          <button type="button" class="icon-button changelog-view-btn" :title="msg('在新窗口查看完整更新日志')" :aria-label="msg('查看完整更新日志')" @click="showChangelog = true">
            <Eye :size="17" />
          </button>
        </div>
        <p class="caption-2 changelog-hint">{{ msg('点击右侧图标可查看排版后的完整 Markdown 更新说明。') }}</p>
      </div>

      <div v-if="showProgress" class="progress-card" role="status">
        <p>{{ reconnecting ? msg('正在等待新版本启动并连接…') : msg(updatePhaseLabels[state.phase] || state.phase) }}<span v-if="state.version"> · {{ state.version }}</span></p>
        <progress :aria-label="msg('更新进度')" v-if="state.total > 0" :value="Math.min(state.bytes, state.total)" :max="state.total"></progress>
        <progress :aria-label="msg('更新进度')" v-else></progress>
        <p class="caption-2">{{ percent }}% · {{ bytesText }}</p>
        <p v-if="reconnectFailed" class="error body-6">{{ msg('自动重连超时，请稍后手动刷新页面确认状态。') }}</p>
      </div>

      <label class="checkbox-field body-6">
        <input type="checkbox" v-model="acknowledged" :disabled="active" />
        <span>{{ msg('我确认更新后重启服务（更新失败会自动回滚到当前版本）') }}</span>
      </label>
      <button type="button" class="button-sm primary-button" :disabled="!selectedVersion || !acknowledged || active" @click="start">
        <CheckCircle2 :size="16" aria-hidden="true" />{{ active ? msg('正在更新…') : msg('立即更新并重启') }}
      </button>
    </div>

    <Teleport to="body">
      <div v-if="showChangelog && selectedRelease" class="changelog-backdrop" @click.self="showChangelog = false" @keydown.esc="showChangelog = false">
        <section :ref="changelogDialog.dialog" class="changelog-dialog" role="dialog" aria-modal="true" :aria-label="msg('更新日志 {version}', { version: selectedRelease.tag_name })" @keydown="changelogDialog.keydown">
          <header class="changelog-dialog-header">
            <h3 class="heading-6">{{ msg('更新日志 · {version}', { version: selectedRelease.tag_name }) }}</h3>
            <button type="button" class="icon-button" :aria-label="msg('关闭更新日志')" @click="showChangelog = false"><X :size="20" /></button>
          </header>
          <div class="markdown-body" v-html="renderMarkdown(selectedRelease.body || msg('该版本暂无更新说明'))"></div>
        </section>
      </div>
    </Teleport>
  </section>
</template>

<style scoped>
.update-form { display: grid; gap: 14px; margin-top: 12px; max-width: 620px; }
.proxy-update-field { display: grid; gap: 6px; }
.proxy-update-label { font-size: 13px; font-weight: 500; color: var(--ink-soft); }
.proxy-update-field :deep(.proxy-scope-wrap) { margin: 0; max-width: none; }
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
