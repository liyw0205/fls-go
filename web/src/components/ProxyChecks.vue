<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, RefreshCw, RotateCcw } from '@lucide/vue'
import { RouterLink, useRouter } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { checkResult, getCheck, listChecks, retryCheck, submitDraftCheck, submitSavedCheck, type CheckMode, type CheckPage, type CheckSubmission, type ProxyCheck } from '../proxy-checks'
import { getProxy, type ProxyConfig, type ProxyInput } from '../proxies'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'
import OperationPanel from './OperationPanel.vue'
import ToastStack from './ToastStack.vue'

const emit = defineEmits<{ 'lock-change': [locked: boolean] }>()
const session = useSessionStore()
const router = useRouter()
const selectedMode = ref<CheckMode>('test')
const targetText = ref('')
const result = ref<CheckPage | null>(null)
const selected = ref<ProxyCheck | null>(null)
const pending = ref<StoredReference | null>(null)
const confirmation = ref<{ check: ProxyCheck; proxy: ProxyConfig | null } | null>(null)
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const storageError = ref('')
const page = ref(1)
const labels: Record<string, string> = { queued: '排队中', running: '检测中', succeeded: '成功', partial: '部分完成', failed: '失败', cancelled: '已取消', unknown: '结果未知' }
const codes: Record<string, string> = { sample_limit: '超过检测上限', timeout: '连接超时', cancelled: '已取消', client_unavailable: '检测工具不可用', proxy_changed: '代理配置已更新', proxy_missing: '代理已删除', proxy_disabled: '代理已停用', secret_unavailable: '密码不可用', dns_failed: '域名解析失败', connect_failed: '连接失败', tls_or_proxy_failed: '加密连接或代理连接失败', request_failed: '访问失败', target_http_error: '目标地址返回错误', proxy_auth_failed: '代理身份验证失败', credentials_unsupported: '检测工具不支持这种密码格式', git_failed: 'Git 仓库访问失败', client_output_invalid: '检测结果无效' }
const uncertain = computed(() => pending.value && !pending.value.operation_id && pending.value.status !== 'rejected')
const locked = computed(() => writing.value || loading.value || Boolean(storageError.value) || Boolean(uncertain.value) || !session.authenticated)
const readings = computed(() => selected.value ? checkResult(selected.value.job.result, selected.value) ?? checkResult(selected.value.job.progress, selected.value) : null)
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const canRetry = computed(() => !locked.value && selected.value && ['succeeded', 'failed', 'partial', 'cancelled', 'unknown'].includes(selected.value.job.status))
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined
let disposed = false
const same = (value: NonNullable<ReturnType<typeof scope>>) => !disposed && value.instance === session.instanceId && value.session === session.session
const message = (cause: unknown) => cause instanceof Error ? cause.message : '无法完成连接检测，请查看操作记录。'
function stop() { generation++; controller?.abort(); if (pollTimer) { clearTimeout(pollTimer); pollTimer = undefined } loading.value = false }
function sync() {
  const value = scope()
  if (!value) return
  try {
    const refs = listReferences(value.instance, value.session.subject).filter(ref => ref.target === 'jobs.proxy_check' || ref.target === 'jobs.proxy_check_retry')
    pending.value = refs.filter(ref => !ref.operation_id && ref.status !== 'rejected').at(-1) ?? refs.find(ref => ref.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
async function load(id = selected.value?.job.id, next = page.value) {
  stop()
  const value = scope()
  if (!value || !session.authenticated) return
  const epoch = generation
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true; error.value = ''; selected.value = null; confirmation.value = null; result.value = null
  try {
    const found = await listChecks(next, signal)
    const detail = id ? await getCheck(id, signal) : null
    if (signal.aborted || epoch !== generation || !same(value)) return
    const last = Math.max(1, Math.ceil(found.total / 20))
    if (next > last) { await load(id, last); return }
    result.value = found; page.value = next; selected.value = detail
    if (detail) {
      const refs = listReferences(value.instance, value.session.subject).filter(ref => ref.operation_id === detail.job.operation_id)
      for (const ref of refs) updateReference(value.instance, value.session.subject, ref.request_id, { status: detail.job.status })
      sync()
    }
  } catch (cause) { if (!signal.aborted && epoch === generation && same(value)) error.value = message(cause) }
  finally { if (epoch === generation && same(value)) loading.value = false }
}
async function write(action: 'new' | 'retry', execute: (reference: StoredReference) => Promise<CheckSubmission>) {
  sync()
  const value = scope()
  if (!value || locked.value) return
  const reference: StoredReference = { ...newRequestRef(), target: action === 'new' ? 'jobs.proxy_check' : 'jobs.proxy_check_retry', status: 'unknown' }
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  const epoch = ++writeGeneration
  writing.value = true; pending.value = reference; error.value = ''; confirmation.value = null
  try {
    const response = await execute(reference)
    if (epoch !== writeGeneration || !same(value)) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: response.operation.state, operation_id: response.operation.id })
    pending.value = { ...reference, status: response.operation.state, operation_id: response.operation.id }
    await load(response.job.id, 1)
    if (selected.value && ['queued', 'running'].includes(selected.value.job.status)) schedulePoll(selected.value.job.id)
  } catch (cause) {
    if (epoch !== writeGeneration || !same(value)) return
    error.value = message(cause)
    if (cause instanceof ApiError && !['unknown', 'busy', 'unauthenticated'].includes(cause.kind)) {
      try { updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' }); sync() }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally { if (epoch === writeGeneration && same(value)) writing.value = false }
}
function schedulePoll(jobId: string) {
  if (pollTimer) clearTimeout(pollTimer)
  pollTimer = setTimeout(async () => {
    try {
      const fresh = await getCheck(jobId)
      selected.value = fresh
      result.value = await listChecks(page.value)
      if (['queued', 'running'].includes(fresh.job.status)) schedulePoll(jobId)
    } catch { /* retry on next user refresh */ }
  }, 1200)
}
async function check(proxy: ProxyConfig | null, configuration?: ProxyInput, base: ProxyConfig | null = null) {
  const mode = selectedMode.value
  const targets = targetText.value.split('\n').map(value => value.trim()).filter(Boolean)
  if (targets.length > 3) { error.value = '最多设置三个检测目标。'; return }
  await write('new', reference => proxy ? submitSavedCheck(proxy, mode, targets, reference) : submitDraftCheck(configuration!, base, mode, targets, reference))
}
async function prepareRetry() {
  const value = scope()
  const check = selected.value
  if (!value || !check || !canRetry.value) return
  const epoch = generation
  loading.value = true; error.value = ''
  try {
    const proxy = check.snapshot.origin === 'saved' ? await getProxy(check.snapshot.proxy_id) : null
    if (same(value) && epoch === generation) confirmation.value = { check, proxy }
  } catch (cause) { if (same(value) && epoch === generation) error.value = message(cause) }
  finally { if (same(value) && epoch === generation) loading.value = false }
}
function confirmRetry() {
  const value = confirmation.value
  if (value) void write('retry', reference => retryCheck(value.check, value.proxy?.revision ?? 0, reference))
}
watch(locked, value => emit('lock-change', value), { immediate: true, flush: 'sync' })
watch([() => session.instanceId, () => session.session], () => {
  stop(); writeGeneration++; writing.value = false; result.value = null; selected.value = null; pending.value = null; confirmation.value = null; page.value = 1; error.value = ''; storageError.value = ''; targetText.value = ''; selectedMode.value = 'test'
  sync(); if (session.authenticated) void load(undefined, 1)
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') sync() }
window.addEventListener('pageshow', foreground)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; if (pollTimer) clearTimeout(pollTimer); stop(); writeGeneration++; window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ check })
</script>

<template>
  <section class="proxy-checks" aria-labelledby="proxy-checks-title" :aria-busy="loading || writing">
    <div class="section-heading"><h2 id="proxy-checks-title" class="heading-6">连接检测</h2><button type="button" class="icon-button" title="刷新检测结果" aria-label="刷新检测结果" :disabled="loading || writing" @click="sync(); load()"><RefreshCw aria-hidden="true" /></button></div>
    <div class="check-settings"><fieldset :disabled="locked"><legend class="body-6">检测模式</legend><label><input v-model="selectedMode" type="radio" value="test" />连接</label><label><input v-model="selectedMode" type="radio" value="quality" />质量</label></fieldset><div class="field"><label for="proxy-check-targets">检测地址（每行一个，可留空）</label><textarea id="proxy-check-targets" v-model="targetText" :disabled="locked" rows="3" /></div></div>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p></ToastStack>
    <button v-if="storageError" type="button" class="button-sm" @click="sync">重读操作记录</button>
    <details v-if="pending && pending.status !== 'rejected'" :open="Boolean(uncertain)" class="check-request"><summary>{{ uncertain ? '上次检测操作结果待确认' : '上次检测操作' }}</summary><OperationPanel :request-id="pending.request_id" @reference-change="sync" @inspect-request="router.push({ name: 'operations', query: { request_id: $event } })" @inspect-operation="router.push({ name: 'operation', params: { id: $event } })" /></details>
    <p v-if="loading" role="status" class="body-6">正在加载检测结果</p>
    <ul v-if="result" class="check-list"><li v-for="item in result.items" :key="item.job.id"><button class="check-row" type="button" :disabled="loading || writing" :aria-pressed="selected?.job.id === item.job.id" @click="load(item.job.id)"><span>{{ item.snapshot.name }} · {{ item.mode === 'quality' ? '质量' : '连接' }} · {{ labels[item.job.status] }}<small class="mono">{{ item.job.id }}</small></span><time>{{ new Date(item.job.created_at).toLocaleString() }}</time></button></li></ul>
    <p v-if="result && !result.total" class="body-6">暂无检测记录</p>
    <div v-if="result" class="check-pagination body-6"><span>共 {{ result.total }} 项，第 {{ page }} / {{ pages }} 页</span><button type="button" class="icon-button" title="上一页检测" aria-label="上一页检测" :disabled="loading || writing || page <= 1" @click="load(undefined, page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" title="下一页检测" aria-label="下一页检测" :disabled="loading || writing || page >= pages" @click="load(undefined, page + 1)"><ChevronRight aria-hidden="true" /></button></div>
    <div v-if="selected" class="check-detail">
      <div class="section-heading"><h3 class="title-3">{{ selected.snapshot.name }} · {{ labels[selected.job.status] }}</h3><button type="button" class="button-sm" :disabled="!canRetry" @click="prepareRetry"><RotateCcw aria-hidden="true" />重新检测</button></div>
      <dl class="body-6"><div><dt>配置来源</dt><dd>{{ selected.snapshot.origin === 'saved' ? '已保存' : '未保存的修改' }}</dd></div><div><dt>代理</dt><dd>{{ selected.snapshot.type === 'github' ? 'GitHub' : 'HTTP' }} · {{ selected.snapshot.type === 'github' ? selected.snapshot.url : `${selected.snapshot.host}:${selected.snapshot.port}` }}</dd></div><div><dt>密码</dt><dd>{{ selected.snapshot.password_set ? '已设置' : '未设置' }}</dd></div><div v-if="selected.retry_of"><dt>上次检测</dt><dd><button type="button" class="link-button mono" @click="load(selected.retry_of)">{{ selected.retry_of }}</button></dd></div><div v-if="selected.job.code"><dt>结果</dt><dd>{{ codes[selected.job.code] ?? selected.job.code }}</dd></div></dl>
      <ul class="probe-list"><li v-for="item in readings?.items ?? []" :key="`${item.target}:${item.attempt}`"><p class="mono body-6">{{ item.target }}</p><p class="body-6">第 {{ item.attempt }} 次：{{ item.complete ? '成功' : codes[item.code] ?? item.code }}，耗时 {{ item.duration_ms }} 毫秒<template v-if="item.http_status">，响应状态 {{ item.http_status }}</template></p></li></ul>
      <p v-if="!readings?.items.length" class="body-6">暂无检测结果</p>
      <details class="check-request"><summary>任务与操作记录</summary><OperationPanel :operation-id="selected.job.operation_id" @reference-change="sync" @inspect-request="router.push({ name: 'operations', query: { request_id: $event } })" @inspect-operation="router.push({ name: 'operation', params: { id: $event } })" /></details>
      <RouterLink :to="{ name: 'operation', params: { id: selected.job.operation_id } }">查看操作记录</RouterLink>
    </div>
    <ConfirmDialog v-if="confirmation" title="重新检测代理" :target="confirmation.check.job.id" :version="confirmation.check.job.version" confirm-label="确认开始检测" :disabled="locked" @cancel="confirmation = null" @confirm="confirmRetry"><p class="body-6">{{ confirmation.proxy ? confirmation.proxy.name : '沿用上次检测内容' }}</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.proxy-checks { min-width: 0; margin-top: 20px; padding: 18px 20px; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22); }
.check-settings { display: grid; grid-template-columns: 160px minmax(0, 1fr); gap: 14px; padding: 12px 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
fieldset { min-width: 0; border: 0; padding: 0; margin: 0; }
fieldset label { display: inline-flex; align-items: center; gap: 8px; margin: 8px 16px 8px 0; }
textarea { box-sizing: border-box; width: 100%; resize: vertical; }
.check-list, .probe-list { list-style: none; padding: 0; margin: 0; } .check-list { display: grid; gap: 10px; margin-top: 10px; } .check-list li { border: 1px solid #e5e7eb; border-radius: 10px; background: #fafbfe; padding: 4px 12px; } .check-list li:has([aria-pressed="true"]) { border-color: #93c5fd; background: #f0f7ff; } .check-row { border-bottom: 0; }
.check-row { display: flex; justify-content: space-between; text-align: left; width: 100%; border: 0; border-bottom: 1px solid #dfe2e7; border-radius: 0; padding: 12px 0; background: transparent; gap: 16px; }
.check-row span { min-width: 0; overflow-wrap: anywhere; }
.check-row small { display: block; margin-top: 8px; }
.check-row time { flex-shrink: 0; }
.check-pagination { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 16px; }
.check-detail { margin-top: 20px; overflow-wrap: anywhere; padding: 16px 18px; border: 1px solid #dfe2e7; border-radius: 12px; background: #fff; box-shadow: 0 1px 2px rgba(24,32,45,.04); } .probe-list { display: grid; gap: 8px; margin-top: 10px; } .probe-list li { border: 1px solid #eef0f4; border-radius: 8px; padding: 8px 10px; background: #f8f9fc; }
.check-detail dl > div { display: grid; grid-template-columns: 80px minmax(0, 1fr); }
.probe-list li { border-bottom: 1px solid #dfe2e7; padding: 8px 0; }
.check-request { margin-block: 16px; overflow-wrap: anywhere; }
@media (max-width: 760px) { .check-settings { grid-template-columns: minmax(0, 1fr); } .check-row { flex-direction: column; gap: 8px; } }
</style>
