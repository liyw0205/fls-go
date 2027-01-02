<script setup lang="ts">
import { locale, msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Activity, RefreshCw, X } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { checkResult, getCheck, listChecks, submitDraftCheck, submitSavedCheck, type CheckMode, type CheckPage, type CheckSubmission, type ProxyCheck } from '../proxy-checks'
import type { ProxyConfig, ProxyInput } from '../proxies'
import { listReferences, saveReference, updateReference } from '../references'
import { useSessionStore } from '../session'
import OperationPanel from './OperationPanel.vue'
import { useDialogLayer } from './dialog-focus'

const emit = defineEmits<{ 'lock-change': [locked: boolean] }>()
const session = useSessionStore()

const opened = ref(false)
const dialogLayer = useDialogLayer(() => close())
const targetProxy = ref<ProxyConfig | null>(null)
const draftConfig = ref<ProxyInput | null>(null)
const draftBase = ref<ProxyConfig | null>(null)
const selectedMode = ref<CheckMode>('test')
const targetText = ref('')

const result = ref<CheckPage | null>(null)
const selected = ref<ProxyCheck | null>(null)
const pending = ref<{ request_id: string; operation_id?: string; status?: string } | null>(null)
const loading = ref(false)
const writing = ref(false)
const error = ref('')

const labels: Record<string, string> = { queued: '排队中', running: '检测中', succeeded: '检测成功', partial: '部分成功', failed: '检测失败', cancelled: '已取消', unknown: '结果未知' }
const codes: Record<string, string> = { sample_limit: '超过检测上限', timeout: '连接超时', cancelled: '已取消', client_unavailable: '检测工具不可用', proxy_changed: '代理配置已更新', proxy_missing: '代理已删除', proxy_disabled: '代理已停用', secret_unavailable: '密码不可用', dns_failed: '域名解析失败', connect_failed: '连接失败', tls_or_proxy_failed: '加密连接或代理连接失败', request_failed: '访问失败', target_http_error: '目标地址返回错误', proxy_auth_failed: '代理身份验证失败', credentials_unsupported: '密码格式不支持', git_failed: 'Git 访问失败', client_output_invalid: '检测结果无效' }
const uncertain = computed(() => Boolean(pending.value && !pending.value.operation_id && pending.value.status !== 'rejected'))
// Only an unconfirmed write blocks starting a new check; normal viewing and page lists are never locked.
const submitBlocked = computed(() => writing.value || Boolean(uncertain.value) || !session.authenticated)
const readings = computed(() => selected.value ? checkResult(selected.value.job.result, selected.value) ?? checkResult(selected.value.job.progress, selected.value) : null)
const dialogTitle = computed(() => targetProxy.value ? msg('检测 {name}', { name: targetProxy.value.name }) : draftConfig.value ? msg('检测 {name}', { name: draftConfig.value.name || msg('草稿配置') }) : msg('代理检测'))

let pollTimer: ReturnType<typeof setTimeout> | undefined
let generation = 0
let writeGeneration = 0
let disposed = false
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
const same = (value: NonNullable<ReturnType<typeof scope>>, epoch: number) => !disposed && value.instance === session.instanceId && value.session === session.session && epoch === writeGeneration
const message = (cause: unknown) => cause instanceof Error ? cause.message : '无法完成检测，请查看操作记录。'

function stopPolling() { if (pollTimer) { clearTimeout(pollTimer); pollTimer = undefined } }
function sync() {
  const value = scope()
  if (!value) { pending.value = null; return }
  try {
    const refs = listReferences(value.instance, value.session.subject).filter(ref => ref.target === 'jobs.proxy_check' || ref.target === 'jobs.proxy_check_retry')
    pending.value = refs.filter(ref => !ref.operation_id && ref.status !== 'rejected').at(-1) ?? null
  } catch { pending.value = null }
}

async function loadHistory() {
  const value = scope()
  if (!value || !session.authenticated) return
  loading.value = true
  try {
    const found = await listChecks(1)
    if (disposed) return
    result.value = found

  } catch { /* History is supplementary */ }
  finally { if (!disposed) loading.value = false }
}

async function openDetail(jobId: string) {
  const found = await getCheck(jobId)
  if (disposed) return
  selected.value = found
  const value = scope()
  if (value) {
    for (const ref of listReferences(value.instance, value.session.subject).filter(r => r.operation_id === found.job.operation_id)) {
      updateReference(value.instance, value.session.subject, ref.request_id, { status: found.job.status })
    }
    sync()
  }
}

function open(proxy: ProxyConfig | null, configuration?: ProxyInput, base: ProxyConfig | null = null) {
  sync()
  targetProxy.value = proxy
  draftConfig.value = configuration ?? null
  draftBase.value = base
  selectedMode.value = 'test'
  targetText.value = ''
  selected.value = null
  result.value = null
  error.value = ''
  opened.value = true
  void loadHistory()
}
function close() {
  opened.value = false
  stopPolling()
  generation++
  writeGeneration++
  writing.value = false
}
function schedulePoll(jobId: string, epoch: number) {
  stopPolling()
  pollTimer = setTimeout(async () => {
    if (epoch !== writeGeneration || disposed || !opened.value) return
    try {
      await openDetail(jobId)
      if (selected.value && ['queued', 'running'].includes(selected.value.job.status)) schedulePoll(jobId, epoch)
      else await loadHistory()
    } catch { if (epoch === writeGeneration) schedulePoll(jobId, epoch) }
  }, 900)
}

async function submit() {
  sync()
  const value = scope()
  if (!value || submitBlocked.value || !opened.value) return
  const targets = targetText.value.split('\n').map(item => item.trim()).filter(Boolean)
  if (targets.length > 3) { error.value = '最多设置三个检测地址。'; return }
  const reference = { ...newRequestRef(), target: 'jobs.proxy_check', status: 'unknown' as const }
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { error.value = message(cause); return }
  const epoch = ++writeGeneration
  writing.value = true
  error.value = ''
  pending.value = { ...reference, status: 'unknown' }
  const mode = selectedMode.value
  try {
    const response: CheckSubmission = await (targetProxy.value
      ? submitSavedCheck(targetProxy.value, mode, targets, reference)
      : submitDraftCheck(draftConfig.value!, draftBase.value, mode, targets, reference))
    if (!same(value, epoch) || !opened.value) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: response.operation.state, operation_id: response.operation.id })
    pending.value = { ...reference, status: response.operation.state, operation_id: response.operation.id }
    await openDetail(response.job.id)
    if (selected.value && ['queued', 'running'].includes(selected.value.job.status)) schedulePoll(response.job.id, epoch)
    else await loadHistory()
  } catch (cause) {
    if (!same(value, epoch) || !opened.value) return
    error.value = message(cause)
    if (cause instanceof ApiError && !['unknown', 'busy', 'unauthenticated'].includes(cause.kind)) {
      try { updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' }) } catch { /* keep reference */ }
      sync()
    }
  } finally { if (epoch === writeGeneration) writing.value = false }
}

async function recoverPending() {
  sync()
  const value = scope()
  if (!value || !pending.value) return
  try {
    const fresh = await listChecks(1)
    result.value = fresh
    const found = fresh.items.find(item => item.job.operation_id && item.job.operation_id === pending.value?.operation_id)
      ?? fresh.items[0]
    if (found) await openDetail(found.job.id)
    sync()
  } catch { /* keep pending state */ }
}

watch(uncertain, value => emit('lock-change', value), { immediate: true, flush: 'sync' })
watch([() => session.instanceId, () => session.session], () => { if (opened.value) close() })
onBeforeUnmount(() => { disposed = true; close() })
defineExpose({ open, check: open })
</script>

<template>
  <Teleport to="body">
    <div v-if="opened" class="check-backdrop" @click.self="close">
      <section :ref="dialogLayer.dialog" class="check-dialog" role="dialog" aria-modal="true" :aria-label="dialogTitle" @keydown="dialogLayer.keydown">
        <header class="check-dialog-header">
          <div><h3 class="title-2">{{ dialogTitle }}</h3><p class="caption-2">{{ msg('选择检测模式后点击「开始检测」，不会自动发起测试。') }}</p></div>
          <button type="button" class="icon-button" :aria-label="msg('关闭代理检测浮窗')" :title="msg('关闭')" @click="close"><X :size="18" aria-hidden="true" /></button>
        </header>
        <div class="check-body">
          <div class="mode-bar" role="radiogroup" :aria-label="msg('检测模式')">
            <label class="mode-option" :class="{ active: selectedMode === 'test' }"><input v-model="selectedMode" type="radio" value="test" :disabled="writing" /><span>{{ msg('连接检测') }}</span></label>
            <label class="mode-option" :class="{ active: selectedMode === 'quality' }"><input v-model="selectedMode" type="radio" value="quality" :disabled="writing" /><span>{{ msg('质量检测') }}</span></label>
          </div>
          <div class="field">
            <label for="proxy-check-targets">{{ msg('检测地址（可选，每行一个，最多 3 个；留空使用默认目标）') }}</label>
            <textarea id="proxy-check-targets" v-model="targetText" rows="2" :disabled="writing" :placeholder="msg('留空自动使用默认测试地址')" />
          </div>
          <div class="action-bar">
            <button type="button" class="button-sm primary-button" :disabled="submitBlocked" @click="submit"><Activity :size="16" aria-hidden="true" />{{ writing || selected && ['queued', 'running'].includes(selected.job.status) ? msg('检测中…') : msg('开始检测') }}</button>
            <button v-if="selected" type="button" class="button-sm" :disabled="submitBlocked || selected.job.status === 'running' || selected.job.status === 'queued'" @click="submit"><Activity :size="15" aria-hidden="true" />{{ msg('重新检测') }}</button>
            <button type="button" class="icon-button" :title="msg('刷新检测记录')" :aria-label="msg('刷新检测记录')" :disabled="loading || writing" @click="loadHistory()"><RefreshCw :size="16" aria-hidden="true" /></button>
          </div>
          <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
          <div v-if="uncertain" class="pending-box body-6" role="status">
            <p>{{ msg('上次检测操作结果待确认，请勿重复检测。') }}</p>
            <div class="action-bar"><button type="button" class="button-sm" :disabled="writing" @click="recoverPending">{{ msg('核对最新结果') }}</button><OperationPanel compact :request-id="pending!.request_id" @reference-change="recoverPending" /></div>
          </div>

          <div v-if="selected" class="current-result" aria-live="polite">
            <div class="result-head"><strong class="body-5">{{ selected.mode === 'quality' ? msg('质量检测') : msg('连接检测') }} · {{ msg(labels[selected.job.status] ?? selected.job.status) }}</strong><span v-if="selected.job.code" class="error body-6">{{ msg(codes[selected.job.code] ?? selected.job.code) }}</span></div>
            <ul class="probe-list">
              <li v-for="item in readings?.items ?? []" :key="`${item.target}:${item.attempt}`" class="probe-item">
                <span class="mono probe-url">{{ item.target }}</span>
                <span class="probe-meta">
                  <b :class="item.complete ? 'ok-text' : 'bad-text'">{{ item.complete ? `${item.duration_ms} ms` : msg(codes[item.code] ?? item.code) }}</b>
                  <span v-if="item.http_status" class="caption-2">HTTP {{ item.http_status }}</span>
                  <span class="caption-2">{{ msg('第 {attempt} 次', { attempt: item.attempt }) }}</span>
                </span>
              </li>
            </ul>
            <p v-if="!readings?.items.length" class="caption-2">{{ msg('正在等待检测结果…') }}</p>
          </div>

          <details v-if="result?.items.length" class="history-box">
            <summary class="body-6">{{ msg('历史检测记录（{count}）', { count: result.total }) }}</summary>
            <ul class="history-list">
              <li v-for="item in result.items" :key="item.job.id">
                <button type="button" class="history-btn" :class="{ active: selected?.job.id === item.job.id }" @click="openDetail(item.job.id)">
                  <span>{{ item.snapshot.name }} · {{ item.mode === 'quality' ? msg('质量') : msg('连接') }} · {{ msg(labels[item.job.status] ?? item.job.status) }}</span>
                  <time class="caption-2">{{ new Date(item.job.created_at).toLocaleString(locale, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) }}</time>
                </button>
              </li>
            </ul>
          </details>
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.check-backdrop { position: fixed; inset: 0; z-index: 180; display: grid; place-items: center; padding: 16px; overflow-y: auto; background: rgba(24, 32, 45, .42); }
.check-dialog { display: grid; grid-template-rows: auto minmax(0, 1fr); width: min(560px, 100%); max-height: min(86dvh, 780px); overflow: hidden; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 20px 50px rgba(15, 23, 42, .2); }
.check-dialog-header { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.check-dialog-header > div, .history-btn > span { min-width: 0; overflow-wrap: anywhere; }
.check-dialog-header h3, .check-dialog-header p { margin: 0; }
.check-dialog-header p { margin-top: 4px; font-size: 12px; }
.check-body { display: grid; align-content: start; gap: 12px; padding: 14px 16px; overflow-y: auto; min-height: 0; }
.mode-bar { display: flex; flex-wrap: wrap; gap: 8px; }
.mode-option { flex: 1 1 120px; display: flex; align-items: center; justify-content: center; gap: 8px; min-height: 38px; padding: 6px 10px; border: 1px solid var(--line); border-radius: 9px; background: #fafbfe; font-size: 13px; font-weight: 600; cursor: pointer; }
.mode-option.active { border-color: #bfc9f8; background: var(--primary-wash); color: var(--primary-deep); }
.mode-option input { margin: 0; accent-color: var(--primary); }
.field { margin: 0; padding: 0; border: 0; background: transparent; }
.field textarea { width: 100%; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; font-size: 12px; }
.action-bar { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.current-result { padding: 12px; border: 1px solid #dfe6f5; border-radius: 10px; background: #fafbff; }
.result-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; }
.probe-list { list-style: none; padding: 0; margin: 0; display: grid; gap: 6px; }
.probe-item { display: flex; align-items: center; justify-content: space-between; gap: 10px; padding: 6px 8px; border-radius: 7px; background: #fff; border: 1px solid #edf0f7; }
.probe-url { font-size: 11px; overflow-wrap: anywhere; min-width: 0; flex: 1; color: var(--ink-soft); }
.probe-meta { display: flex; flex-wrap: wrap; max-width: 100%; align-items: center; gap: 8px; flex-shrink: 0; font-size: 12px; }
.ok-text { color: #047857; }
.bad-text { color: #b91c1c; }
.pending-box { padding: 10px 12px; border-radius: 10px; background: #fff9e8; border: 1px solid #f0dfa8; }
.history-box { border-top: 1px solid var(--line); padding-top: 8px; }
.history-box summary { cursor: pointer; color: var(--ink-soft); font-size: 13px; }
.history-list { list-style: none; padding: 0; margin: 8px 0 0; display: grid; gap: 4px; }
.history-btn { width: 100%; display: flex; justify-content: space-between; align-items: center; gap: 8px; min-height: 36px; padding: 6px 10px; border: 1px solid #edf0f7; border-radius: 8px; background: #fff; font-size: 12px; text-align: left; }
.history-btn.active { border-color: #bfc9f8; background: var(--primary-wash); }
@media (max-width: 520px) { .probe-item { flex-direction: column; align-items: flex-start; gap: 4px; } .history-btn { flex-wrap: wrap; } }
</style>
