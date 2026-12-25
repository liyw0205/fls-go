<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Pencil, Plus, RefreshCw, Save, Trash2, X, Activity } from '@lucide/vue'
import { useRoute, useRouter } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { listProxies, proxyTypes, writeProxy, type ProxyConfig, type ProxyInput, type ProxyPage } from '../proxies'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import SecretPatchField from '../components/SecretPatchField.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ProxyChecks from '../components/ProxyChecks.vue'
import ProxyOverviewView from './ProxyOverviewView.vue'
import SearchDialog from '../components/SearchDialog.vue'
import ToastStack from '../components/ToastStack.vue'

const props = defineProps<{ embedded?: boolean }>()

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const page = ref(1)
const q = ref('')
const result = ref<ProxyPage | null>(null)
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const storageError = ref('')
const notice = ref('')
const mode = ref<'create' | 'update' | null>(null)
const editing = ref<ProxyConfig | null>(null)
const deleting = ref<ProxyConfig | null>(null)
const pending = ref<StoredReference | null>(null)
const checks = ref<InstanceType<typeof ProxyChecks> | null>(null)
type ProxyTab = 'overview'|'proxies'|'diagnostics'
function tabFromQuery(value: unknown): ProxyTab {
  return value === 'proxies' || value === 'diagnostics' ? value : 'overview'
}
const activeTab = ref<ProxyTab>(tabFromQuery(route.query.tab))
watch(() => route.query.tab, value => { activeTab.value = tabFromQuery(value) })
function switchTab(next: ProxyTab) {
  activeTab.value = next
  void router.replace({ path: route.path, query: next === 'overview' ? {} : { tab: next } })
}
const diagnosticsBlocked = ref(true)
const emptyInput = (): ProxyInput => ({ name: '', type: 'http', host: '', port: 8080, username: '', url: '', enabled: true, password_mode: 'keep' })
const form = reactive<ProxyInput>(emptyInput())
const password = ref('')
const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])
const blocked = computed(() => writing.value || loading.value || !session.authenticated || Boolean(storageError.value) || Boolean(pending.value && unresolved.has(pending.value.status ?? 'unknown')))
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let disposed = false
const same = (value: NonNullable<ReturnType<typeof scope>>) => !disposed && session.instanceId === value.instance && session.session === value.session
function message(cause: unknown) {
  if (cause instanceof ApiError && cause.code === 'proxy_referenced') return '代理仍被任务绑定，请先修改任务代理。'
  if (cause instanceof ApiError && cause.code === 'stale_revision') return '代理配置已更新，请刷新后再编辑。'
  return cause instanceof Error ? cause.message : '无法完成代理操作，请查看操作记录。'
}
function syncReference() {
  const value = scope()
  if (!value) { pending.value = null; return }
  try {
    const refs = listReferences(value.instance, value.session.subject).filter(item => item.target?.startsWith('proxies.'))
    pending.value = refs.filter(item => unresolved.has(item.status ?? 'unknown')).at(-1) ?? refs.find(item => item.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function stopRead() { generation++; controller?.abort(); loading.value = false }
async function load(next = page.value) {
  stopRead()
  const value = scope()
  if (!value || !session.authenticated) return
  const epoch = generation
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  result.value = null
  try {
    const found = await listProxies(next, q.value.trim(), signal)
    if (epoch !== generation || signal.aborted || !same(value)) return
    const last = Math.max(1, Math.ceil(found.total / 20))
    if (next > last) { await load(last); return }
    page.value = next
    result.value = found
  } catch (cause) { if (epoch === generation && !signal.aborted && same(value)) error.value = message(cause) }
  finally { if (epoch === generation && same(value)) loading.value = false }
}
function cancel() { if (writing.value) return; mode.value = null; editing.value = null; password.value = ''; form.password_mode = 'keep' }
function checkDraft() {
  if (blocked.value || diagnosticsBlocked.value || !mode.value) return
  const input: ProxyInput = { ...form }
  if (input.type === 'github') { input.host = ''; input.port = null; input.username = ''; input.password_mode = 'clear' }
  else if (input.password_mode === 'replace') { if (!password.value) { error.value = '请输入新代理密码。'; return }; input.password = password.value }
  activeTab.value = 'diagnostics'
  void nextTick(() => checks.value?.check(null, input, editing.value))
  password.value = ''
}
function begin(proxy: ProxyConfig | null) {
  syncReference()
  if (blocked.value) return
  cancel()
  editing.value = proxy ? { ...proxy } : null
  Object.assign(form, proxy ? { name: proxy.name, type: proxy.type, host: proxy.host, port: proxy.port, username: proxy.username, url: proxy.url, enabled: proxy.enabled, password_mode: 'keep' } : emptyInput())
  mode.value = proxy ? 'update' : 'create'
  error.value = ''
  notice.value = ''
}
async function submit(action: 'create' | 'update' | 'delete') {
  syncReference()
  const value = scope()
  if (!value || blocked.value || action !== 'delete' && !mode.value) return
  const target = action === 'delete' ? deleting.value : editing.value
  const input: ProxyInput = { ...form, name: form.name.trim(), host: form.host.trim(), url: form.url.trim() }
  if (action !== 'delete') {
    if (!input.name || input.type !== 'github' && (!input.host || !Number.isInteger(input.port) || Number(input.port) < 1 || Number(input.port) > 65535)) { error.value = '请输入代理名称及有效地址和端口。'; return }
    if (input.type === 'github') { input.host = ''; input.port = null; input.username = ''; input.password_mode = 'clear' }
    else if (input.password_mode === 'replace') { if (!password.value) { error.value = '请输入新代理密码。'; return }; input.password = password.value }
  }
  const reference: StoredReference = { ...newRequestRef(), target: `proxies.${action}`, status: 'unknown' }
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  const epoch = ++writeGeneration
  pending.value = reference
  writing.value = true
  error.value = ''
  deleting.value = null
  password.value = ''
  try {
    const receipt = await writeProxy(action, target, input, reference)
    if (epoch !== writeGeneration || !same(value)) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    pending.value = { ...reference, status: receipt.state, operation_id: receipt.id }
    mode.value = null
    editing.value = null
    notice.value = action === 'delete' ? '代理已删除' : '代理已保存'
    await load(action === 'create' ? 1 : page.value)
  } catch (cause) {
    if (epoch !== writeGeneration || !same(value)) return
    error.value = message(cause)
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try { updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' }); pending.value = { ...reference, status: 'rejected' } }
      catch (storageCause) { storageError.value = message(storageCause) }
      if (cause.code === 'stale_revision' || cause.kind === 'not_found') { mode.value = null; editing.value = null }
    }
  } finally { if (epoch === writeGeneration && same(value)) writing.value = false }
}
async function refresh() { if (writing.value) return; syncReference(); cancel(); await load() }
watch(() => form.type, () => { password.value = ''; form.password_mode = 'keep'; if (form.type === 'github') { form.host = ''; form.port = null; form.username = '' } else { form.url = ''; form.port ??= 8080 } })
watch([() => session.instanceId, () => session.session], () => {
  stopRead(); writeGeneration++; writing.value = false; mode.value = null; editing.value = null; deleting.value = null; result.value = null; pending.value = null; password.value = ''; Object.assign(form, emptyInput()); q.value = ''; page.value = 1; error.value = ''; notice.value = ''; storageError.value = ''
  syncReference()
  if (session.authenticated) void load(1)
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') syncReference() }
window.addEventListener('pageshow', foreground)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; stopRead(); writeGeneration++; password.value = ''; window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="proxies-page" aria-labelledby="proxies-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <h1 v-if="!embedded" id="proxies-title" class="heading-6">代理</h1><h2 v-else id="proxies-title" class="title-2">代理</h2>
      <div v-if="activeTab === 'proxies'" class="heading-actions">
        <SearchDialog label="搜索代理" :model-value="q" icon-aria-label="打开代理搜索" submit-label="搜索" @update:model-value="q = $event" @submit="load(1)" />
        <button class="icon-button" type="button" title="新建代理" aria-label="新建代理" :disabled="blocked" @click="begin(null)"><Plus :size="20" aria-hidden="true" /><span class="sr-only">新建代理</span></button>
        <button class="icon-button" type="button" title="刷新代理" aria-label="刷新代理" :disabled="loading || writing" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <nav class="page-tabs" role="tablist" aria-label="代理功能">
      <button type="button" role="tab" :aria-selected="activeTab === 'overview'" @click="switchTab('overview')">代理总览</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'proxies'" @click="switchTab('proxies')">代理列表</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'diagnostics'" @click="switchTab('diagnostics')">连接检测</button>
    </nav>
    <div v-show="activeTab === 'overview'"><ProxyOverviewView v-if="activeTab === 'overview'" embedded /></div>
    <div v-show="activeTab === 'proxies'">
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="notice" class="body-6" role="status">{{ notice }}</p></ToastStack>


    <div v-if="pending && !writing && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      上次代理操作结果尚未确认，请不要重复操作
      <OperationPanel compact :request-id="pending.request_id" @reference-change="syncReference" />
    </div>

    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">刷新操作记录</button>
    <form v-if="mode" class="proxy-editor" @submit.prevent="submit(mode!)">
      <div class="section-heading"><h2 class="title-3">{{ mode === 'create' ? '新建代理' : '编辑代理' }}</h2><button type="button" class="icon-button" title="取消代理编辑" aria-label="取消代理编辑" :disabled="writing" @click="cancel"><X aria-hidden="true" /></button></div>
      <fieldset :disabled="blocked">
        <div class="proxy-fields"><div class="field"><label for="proxy-name">名称</label><input id="proxy-name" v-model="form.name" required autocomplete="off" /></div><div class="field"><label for="proxy-type">类型</label><select id="proxy-type" v-model="form.type"><option v-for="type in proxyTypes" :key="type" :value="type">{{ type.toUpperCase() }}</option></select></div></div>
        <template v-if="form.type !== 'github'">
          <div class="proxy-fields"><div class="field"><label for="proxy-host">主机</label><input id="proxy-host" v-model="form.host" required autocomplete="off" /></div><div class="field"><label for="proxy-port">端口</label><input id="proxy-port" v-model.number="form.port" required type="number" min="1" max="65535" /></div></div>
          <div class="field"><label for="proxy-user">用户名</label><input id="proxy-user" v-model="form.username" autocomplete="off" /></div>
          <SecretPatchField :key="`proxy-password-${editing?.id ?? 'new'}-${form.type}-${editing?.password_set ?? false}`" id="proxy-password" v-model="password" v-model:mode="form.password_mode" :label="`密码${editing?.password_set ? '（已设置）' : '（未设置）'}`" :existing="Boolean(editing?.password_set)" :disabled="blocked" required autocomplete="new-password" />
        </template>
        <div v-else class="field"><label for="proxy-url">GitHub 地址前缀</label><input id="proxy-url" v-model="form.url" type="url" required autocomplete="off" /></div>
        <label class="checkbox-field body-6"><input v-model="form.enabled" type="checkbox" /><span>启用代理</span></label>
        <button type="submit" class="button-sm"><Save aria-hidden="true" />{{ writing ? '正在保存' : '保存代理' }}</button>
        <button type="button" class="button-sm" :disabled="diagnosticsBlocked" @click="checkDraft"><Activity aria-hidden="true" />检测当前填写内容</button>
      </fieldset>
    </form>
    <p v-if="loading" class="body-6" role="status">正在加载代理</p>
    <ul v-if="result" class="proxy-list">
      <li v-for="proxy in result.items" :key="proxy.id"><div class="proxy-info"><h2 class="title-3">{{ proxy.name }}</h2><p class="body-6">{{ proxy.type === 'github' ? 'GitHub' : 'HTTP' }} · {{ proxy.enabled ? '启用' : '停用' }} · {{ proxy.task_count }} 项任务</p><p class="mono body-6">{{ proxy.type === 'github' ? proxy.url : `${proxy.host}:${proxy.port}` }}</p></div><div class="proxy-actions"><button type="button" class="icon-button" :title="`检测 ${proxy.name}`" :aria-label="`检测 ${proxy.name}`" :disabled="blocked || diagnosticsBlocked" @click="activeTab = 'diagnostics'; $nextTick(() => checks?.check(proxy))"><Activity aria-hidden="true" /></button><button type="button" class="icon-button" :title="`编辑 ${proxy.name}`" :aria-label="`编辑 ${proxy.name}`" :disabled="blocked" @click="begin(proxy)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="`删除 ${proxy.name}`" :aria-label="`删除 ${proxy.name}`" :disabled="blocked || proxy.task_count > 0" @click="deleting = { ...proxy }"><Trash2 aria-hidden="true" /></button></div></li>
    </ul>
    <p v-if="result && !result.total" class="body-6">{{ q ? '没有符合条件的代理' : '暂无代理' }}</p>
    <div v-if="result" class="proxy-pagination body-6"><span>共 {{ result.total }} 项，第 {{ page }} / {{ pages }} 页</span><button type="button" class="icon-button" title="上一页代理" aria-label="上一页代理" :disabled="loading || writing || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" title="下一页代理" aria-label="下一页代理" :disabled="loading || writing || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
    </div>
    <div v-show="activeTab === 'diagnostics'">
    <ConfirmDialog v-if="deleting" title="删除代理" :target="deleting.name" target-label="代理" :version="String(deleting.revision)" confirm-label="确认删除" :disabled="blocked" @cancel="deleting = null" @confirm="submit('delete')" />
    <ProxyChecks ref="checks" @lock-change="diagnosticsBlocked = $event" />
    </div>
  </section>
</template>

<style scoped>
.proxies-page { min-width: 0; }
.proxy-toolbar, .proxy-actions, .proxy-pagination { display: flex; align-items: center; gap: 8px; }
.proxy-toolbar { align-items: flex-end; margin-bottom: 24px; }
.proxy-toolbar .field { flex: 1; max-width: 480px; margin: 0; }
.proxy-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.proxy-editor { padding: 16px 0; border-block: 1px solid #dfe2e7; margin-bottom: 24px; }
fieldset { min-width: 0; border: 0; padding: 0; margin: 0; }
.proxy-editor .checkbox-field { margin-bottom: 16px; }
.proxy-list { list-style: none; padding: 0; margin: 0; }
.proxy-list > li { display: flex; align-items: center; gap: 16px; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.proxy-info { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.proxy-info p { margin: 8px 0 0; }
.proxy-actions { flex-shrink: 0; }
.proxy-pagination { margin-top: 16px; flex-wrap: wrap; }
.original-request { margin-bottom: 16px; overflow-wrap: anywhere; }
@media (max-width: 760px) { .proxy-fields { grid-template-columns: minmax(0, 1fr); gap: 0; } }
</style>
