<script setup lang="ts">
import { msg } from '../i18n'
import { useOperationSpin } from '../spin'
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Pencil, Plus, RefreshCw, Save, Trash2, Activity } from '@lucide/vue'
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
import ModalCard from '../components/ModalCard.vue'
import { peekCache } from '../page-cache'
import ToastStack from '../components/ToastStack.vue'
import { invalidateProxyCache } from '../service-proxy-cache'

const props = defineProps<{ embedded?: boolean }>()

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const page = ref(1)
const q = ref('')
const result = ref<ProxyPage | null>(peekCache<ProxyPage>('proxies:1:') ?? null)
const loading = ref(false)
const uiSpin = useOperationSpin(loading)
const writing = ref(false)
const error = ref('')
const storageError = ref('')
const notice = ref('')
const mode = ref<'create' | 'update' | null>(null)
const editing = ref<ProxyConfig | null>(null)
const deleting = ref<ProxyConfig | null>(null)
const pending = ref<StoredReference | null>(null)
const checks = ref<InstanceType<typeof ProxyChecks> | null>(null)
type ProxyTab = 'overview'|'proxies'
function tabFromQuery(value: unknown): ProxyTab {
  return value === 'proxies' ? 'proxies' : 'overview'
}
const activeTab = ref<ProxyTab>(tabFromQuery(route.query.tab))
watch(() => route.query.tab, value => { activeTab.value = tabFromQuery(value) })
function switchTab(next: ProxyTab) {
  activeTab.value = next
  void router.replace({ path: route.path, query: next === 'overview' ? {} : { tab: next } })
}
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
  if (blocked.value || !mode.value) return
  const input: ProxyInput = { ...form }
  if (input.password_mode === 'replace') { if (!password.value) { error.value = '请输入新代理密码。'; return }; input.password = password.value }
  void nextTick(() => checks.value?.open(null, input, editing.value))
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
    if (!input.name || !input.host || !Number.isInteger(input.port) || Number(input.port) < 1 || Number(input.port) > 65535) { error.value = '请输入代理名称及有效地址和端口。'; return }
    if (input.password_mode === 'replace') { if (!password.value) { error.value = '请输入新代理密码。'; return }; input.password = password.value }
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
    invalidateProxyCache()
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
watch(() => form.type, () => { password.value = ''; form.password_mode = 'keep'; form.url = ''; form.port ??= 8080 })
watch([() => session.instanceId, () => session.session], () => {
  stopRead(); writeGeneration++; writing.value = false; mode.value = null; editing.value = null; deleting.value = null; pending.value = null; password.value = ''; Object.assign(form, emptyInput()); q.value = ''; page.value = 1; error.value = ''; notice.value = ''; storageError.value = ''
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
      <h1 v-if="!embedded" id="proxies-title" class="heading-6">{{ msg('代理') }}</h1><h2 v-else id="proxies-title" class="title-2">{{ msg('代理') }}</h2>
      <div v-if="activeTab === 'proxies'" class="heading-toolbar heading-actions">
        <SearchDialog :label="msg('搜索代理')" :model-value="q" :icon-aria-label="msg('打开代理搜索')" :submit-label="msg('搜索')" @update:model-value="q = $event" @submit="load(1)" />
        <button class="icon-button" type="button" :title="msg('新建代理')" :aria-label="msg('新建代理')" :disabled="blocked" @click="begin(null)"><Plus :size="20" aria-hidden="true" /><span class="sr-only">{{ msg('新建代理') }}</span></button>
        <button class="icon-button" type="button" :title="msg('刷新代理')" :aria-label="msg('刷新代理')" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <nav class="page-tabs" role="tablist" :aria-label="msg('代理功能')">
      <button type="button" role="tab" :aria-selected="activeTab === 'overview'" @click="switchTab('overview')">{{ msg('代理总览') }}</button>
      <button type="button" role="tab" :aria-selected="activeTab === 'proxies'" @click="switchTab('proxies')">{{ msg('代理列表') }}</button>
    </nav>
    <div v-show="activeTab === 'overview'"><ProxyOverviewView v-if="activeTab === 'overview'" embedded /></div>
    <div v-show="activeTab === 'proxies'">
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p><p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p></ToastStack>


    <div v-if="pending && !writing && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      {{ msg('上次代理操作结果尚未确认，请不要重复操作') }}
      <OperationPanel compact :request-id="pending.request_id" @reference-change="syncReference" />
    </div>

    <p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">{{ msg('刷新操作记录') }}</button>
    <ModalCard v-if="mode" :title="mode === 'create' ? msg('新建代理') : msg('编辑代理')" :kicker="msg('代理管理')" :close-label="msg('取消代理编辑')" :close-disabled="writing" @close="cancel">
      <form class="proxy-editor proxy-editor-modal" @submit.prevent="submit(mode!)">
      <fieldset :disabled="blocked">
        <div class="proxy-fields"><div class="field"><label for="proxy-name">{{ msg('名称') }}</label><input id="proxy-name" v-model="form.name" required autocomplete="off" /></div><div class="field"><label for="proxy-type">{{ msg('类型') }}</label><select id="proxy-type" v-model="form.type"><option v-for="type in proxyTypes" :key="type" :value="type">{{ type.toUpperCase() }}</option></select></div></div>
        <div class="proxy-fields"><div class="field"><label for="proxy-host">{{ msg('主机') }}</label><input id="proxy-host" v-model="form.host" required autocomplete="off" /></div><div class="field"><label for="proxy-port">{{ msg('端口') }}</label><input id="proxy-port" v-model.number="form.port" required type="number" min="1" max="65535" /></div></div>
        <div class="field"><label for="proxy-user">{{ msg('用户名') }}</label><input id="proxy-user" v-model="form.username" autocomplete="off" /></div>
        <SecretPatchField :key="`proxy-password-${editing?.id ?? 'new'}-${form.type}-${editing?.password_set ?? false}`" id="proxy-password" v-model="password" v-model:mode="form.password_mode" :label="msg(editing?.password_set ? '{label}（已设置）' : '{label}（未设置）', { label: msg('密码') })" :existing="Boolean(editing?.password_set)" :disabled="blocked" required autocomplete="new-password" />
        <label class="checkbox-field body-6"><input v-model="form.enabled" type="checkbox" /><span>{{ msg('启用代理') }}</span></label>
        <div class="proxy-editor-actions"><button type="submit" class="button-sm primary-button"><Save :size="16" aria-hidden="true" />{{ writing ? msg('正在保存') : msg('保存代理') }}</button><button type="button" class="button-sm" :disabled="blocked" @click="checkDraft"><Activity :size="16" aria-hidden="true" />{{ msg('检测当前填写内容') }}</button></div>
      </fieldset>
    </form>
    </ModalCard>
    <p v-if="loading" class="body-6" role="status">{{ msg('正在加载代理') }}</p>
    <ul v-if="result" class="proxy-list">
      <li v-for="proxy in result.items" :key="proxy.id"><div class="proxy-info"><h2 class="title-3">{{ proxy.name }}</h2><p class="body-6">{{ proxy.type.toUpperCase() }} · {{ msg(proxy.enabled ? '已启用' : '已停用') }} · {{ msg('{count} 项任务', { count: proxy.task_count }) }}</p><p class="mono body-6">{{ proxy.host }}:{{ proxy.port }}</p></div><div class="proxy-actions"><button type="button" class="icon-button" :title="msg('检测 {name}', { name: proxy.name })" :aria-label="msg('检测 {name}', { name: proxy.name })" :disabled="blocked" @click="checks?.open(proxy)"><Activity aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('编辑 {name}', { name: proxy.name })" :aria-label="msg('编辑 {name}', { name: proxy.name })" :disabled="blocked" @click="begin(proxy)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('删除 {name}', { name: proxy.name })" :aria-label="msg('删除 {name}', { name: proxy.name })" :disabled="blocked || proxy.task_count > 0" @click="deleting = { ...proxy }"><Trash2 aria-hidden="true" /></button></div></li>
    </ul>
    <p v-if="result && !result.total" class="body-6">{{ q ? msg('没有符合条件的代理') : msg('暂无代理') }}</p>
    <div v-if="result" class="proxy-pagination body-6"><span>{{ msg('共 {count} 项，第 {page} / {pages} 页', { count: result.total, page, pages }) }}</span><button type="button" class="icon-button" :title="msg('上一页代理')" :aria-label="msg('上一页代理')" :disabled="loading || writing || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" :title="msg('下一页代理')" :aria-label="msg('下一页代理')" :disabled="loading || writing || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
    </div>
    <ConfirmDialog v-if="deleting" :title="msg('删除代理')" :target="deleting.name" :target-label="msg('代理')" :version="String(deleting.revision)" :confirm-label="msg('确认删除')" :disabled="blocked" @cancel="deleting = null" @confirm="submit('delete')" />
    <ProxyChecks ref="checks" />
  </section>
</template>

<style scoped>
.proxies-page { min-width: 0; }
.proxy-toolbar, .proxy-actions, .proxy-pagination { display: flex; align-items: center; gap: 8px; }
.proxy-toolbar { align-items: flex-end; margin-bottom: 24px; }
.proxy-toolbar .field { flex: 1; max-width: 480px; margin: 0; }
.proxy-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.proxy-editor-modal { display: grid; gap: 4px; }
.proxy-editor-actions { display: flex; flex-wrap: wrap; gap: 10px; margin-top: 8px; }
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
