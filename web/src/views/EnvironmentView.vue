<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { KeyRound, Pencil, Plus, RefreshCw, Save, Search, Trash2, X } from '@lucide/vue'
import { RouterLink, useRouter } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { listEnvironment, validEnvironmentKey, validEnvironmentValue, writeEnvironment, type EnvironmentVariable } from '../environment'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'

const props = defineProps<{ embedded?: boolean }>()
const session = useSessionStore()
const router = useRouter()
const items = ref<EnvironmentVariable[] | null>(null)
const query = ref('')
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const storageError = ref('')
const notice = ref('')
const mode = ref<'create' | 'update' | null>(null)
const editing = ref<EnvironmentVariable | null>(null)
const deleting = ref<EnvironmentVariable | null>(null)
const key = ref('')
const secret = ref('')
const pending = ref<StoredReference | null>(null)
const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])
const blocked = computed(() => writing.value || loading.value || !session.authenticated || Boolean(storageError.value)
  || Boolean(pending.value && unresolved.has(pending.value.status ?? 'unknown')))
const filtered = computed(() => items.value?.filter(item => item.key.toLowerCase().includes(query.value.trim().toLowerCase())) ?? [])
const formatDate = (value: string) => new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'medium', hour12: false }).format(new Date(value))
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let disposed = false
const same = (value: NonNullable<ReturnType<typeof scope>>) => !disposed && session.authenticated && session.instanceId === value.instance && session.session === value.session
function message(cause: unknown) {
  if (cause instanceof ApiError && cause.code === 'variable_exists') return '变量已存在，请刷新后重新填写。'
  if (cause instanceof ApiError && cause.code === 'stale_revision') return '变量内容已更新，请刷新后重试。'
  if (cause instanceof ApiError || cause instanceof ReferenceError) return cause.message
  return '无法完成环境变量操作，请查看操作记录。'
}
function syncReference() {
  const value = scope()
  if (!value) { pending.value = null; return }
  try {
    const refs = listReferences(value.instance, value.session.subject).filter(item => item.target?.startsWith('environment.'))
    pending.value = refs.filter(item => unresolved.has(item.status ?? 'unknown')).at(-1) ?? refs.find(item => item.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function stopRead() { generation++; controller?.abort(); loading.value = false }
async function load() {
  stopRead()
  const value = scope()
  if (!value || !session.authenticated) return
  const epoch = generation
  const active = new AbortController()
  controller = active
  loading.value = true
  error.value = ''
  items.value = null
  try {
    const found = await listEnvironment(active.signal)
    if (epoch === generation && !active.signal.aborted && same(value)) items.value = found.items
  } catch (cause) { if (epoch === generation && !active.signal.aborted && same(value)) error.value = message(cause) }
  finally { if (epoch === generation && same(value)) loading.value = false }
}
function clearEditor() { mode.value = null; editing.value = null; key.value = ''; secret.value = '' }
function cancel() { if (!writing.value) clearEditor() }
function begin(item: EnvironmentVariable | null) {
  syncReference()
  if (blocked.value) return
  clearEditor()
  editing.value = item ? { ...item } : null
  key.value = item?.key ?? ''
  mode.value = item ? 'update' : 'create'
  error.value = ''; notice.value = ''
}
async function submit(action: 'create' | 'update' | 'delete') {
  syncReference()
  const value = scope()
  if (!value || blocked.value || action !== 'delete' && !mode.value) return
  const target = action === 'delete' ? deleting.value : editing.value
  const variableKey = action === 'create' ? key.value : target?.key ?? ''
  if (!validEnvironmentKey(variableKey) || action !== 'delete' && !validEnvironmentValue(secret.value)) {
    error.value = '变量名需以字母或下划线开头，只能包含字母、数字、下划线，最多 200 个字符；值不能包含空字符，且不超过 16 KB。'; return
  }
  const reference: StoredReference = { ...newRequestRef(), target: `environment.${action}`, status: 'unknown' }
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { secret.value = ''; storageError.value = message(cause); return }
  const epoch = ++writeGeneration
  pending.value = reference
  writing.value = true
  error.value = ''; notice.value = ''; deleting.value = null
  const request = writeEnvironment(action, variableKey, target?.revision ?? 0, secret.value, reference)
  secret.value = ''
  try {
    const receipt = await request
    if (epoch !== writeGeneration || !same(value)) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    pending.value = { ...reference, status: receipt.state, operation_id: receipt.id }
    clearEditor()
    notice.value = action === 'delete' ? '变量已删除' : '变量已保存'
    await load()
  } catch (cause) {
    if (epoch !== writeGeneration || !same(value)) return
    error.value = message(cause)
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try { updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' }); pending.value = { ...reference, status: 'rejected' } }
      catch (storageCause) { storageError.value = message(storageCause) }
      if (cause.code === 'stale_revision' || cause.code === 'variable_exists' || cause.kind === 'not_found') clearEditor()
    }
  } finally { if (epoch === writeGeneration && same(value)) writing.value = false }
}
async function refresh() { if (writing.value) return; syncReference(); clearEditor(); deleting.value = null; await load() }
watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  stopRead(); writeGeneration++; writing.value = false; clearEditor(); deleting.value = null; items.value = null; pending.value = null
  query.value = ''; error.value = ''; notice.value = ''; storageError.value = ''
  syncReference()
  if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') syncReference() }
window.addEventListener('pageshow', foreground)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; stopRead(); writeGeneration++; clearEditor(); window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="environment-page" aria-labelledby="environment-title" :aria-busy="loading || writing">
    <div class="section-heading"><h1 v-if="!props.embedded" id="environment-title" class="heading-6">全局环境变量</h1><h2 v-else id="environment-title" class="title-2">全局环境变量</h2><button type="button" class="button-sm" :disabled="blocked || (items?.length ?? 0) >= 200" @click="begin(null)"><Plus aria-hidden="true" />新建变量</button></div>
    <div class="environment-toolbar"><div class="field"><label for="environment-search"><Search :size="16" aria-hidden="true" />搜索变量名</label><input id="environment-search" v-model="query" type="search" autocomplete="off" /></div><span class="body-6">{{ items?.length ?? 0 }} / 200</span><button type="button" class="icon-button" title="刷新环境变量" aria-label="刷新环境变量" :disabled="loading || writing" @click="refresh"><RefreshCw aria-hidden="true" /></button></div>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="notice" class="body-6" role="status">{{ notice }}</p></ToastStack>


      <div v-if="pending && pending.status !== 'rejected'" class="original-request body-6"><p>{{ unresolved.has(pending.status ?? 'unknown') ? '上次变量操作结果尚未确认，请不要重复操作' : '上次变量操作已结束' }}</p>

        <RouterLink :to="{ name: 'operations', query: { request_id: pending.request_id } }">查看操作记录</RouterLink>
        <details><summary>操作记录</summary><OperationPanel :request-id="pending.request_id" @reference-change="syncReference" @inspect-request="router.push({ name: 'operations', query: { request_id: $event } })" @inspect-operation="router.push({ name: 'operation', params: { id: $event } })" /></details>
      </div>

    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">刷新操作记录</button>
    <form v-if="mode" class="environment-editor" @submit.prevent="submit(mode!)">
      <div class="section-heading"><h2 class="title-3">{{ mode === 'create' ? '新建变量' : '修改变量值' }}</h2><button type="button" class="icon-button" title="取消变量编辑" aria-label="取消变量编辑" :disabled="writing" @click="cancel"><X aria-hidden="true" /></button></div>
      <fieldset :disabled="blocked">
        <div class="field"><label for="environment-key">变量名</label><input id="environment-key" v-model="key" required maxlength="200" autocomplete="off" autocapitalize="off" spellcheck="false" :readonly="mode === 'update'" /></div>
        <div class="field"><label for="environment-value">{{ mode === 'create' ? '值' : '新值' }}</label><textarea id="environment-value" v-model="secret" rows="4" autocomplete="off" autocapitalize="off" spellcheck="false"></textarea></div>
        <button type="submit" class="button-sm"><Save aria-hidden="true" />{{ writing ? '正在保存' : '保存变量' }}</button>
      </fieldset>
    </form>
    <p v-if="loading" class="body-6" role="status">正在加载环境变量</p>
    <ul v-if="items" class="environment-list">
      <li v-for="item in filtered" :key="item.key"><div class="variable-info"><h2 class="title-3 mono">{{ item.key }}</h2><p class="body-6"><KeyRound :size="14" aria-hidden="true" />已设置 · <time :datetime="item.updated_at">{{ formatDate(item.updated_at) }}</time></p></div><div class="variable-actions"><button type="button" class="icon-button" :title="`替换 ${item.key} 的值`" :aria-label="`替换 ${item.key} 的值`" :disabled="blocked" @click="begin(item)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="`删除 ${item.key}`" :aria-label="`删除 ${item.key}`" :disabled="blocked" @click="deleting = { ...item }"><Trash2 aria-hidden="true" /></button></div></li>
    </ul>
    <p v-if="items && !filtered.length" class="body-6">{{ query ? '没有符合条件的环境变量' : '暂无全局环境变量' }}</p>
    <ConfirmDialog v-if="deleting" title="删除环境变量" :target="deleting.key" target-label="变量" :version="String(deleting.revision)" confirm-label="确认删除" :disabled="blocked" @cancel="deleting = null" @confirm="submit('delete')" />
  </section>
</template>

<style scoped>
.environment-page { min-width: 0; }
.environment-toolbar, .variable-actions { display: flex; align-items: center; gap: 8px; }
.environment-toolbar { align-items: flex-end; margin-bottom: 24px; flex-wrap: wrap; }
.environment-toolbar .field { flex: 1; min-width: 160px; max-width: 480px; margin: 0; }
.environment-toolbar label { display: flex; align-items: center; gap: 8px; }
.environment-editor { padding: 16px 0; border-block: 1px solid #dfe2e7; margin-bottom: 24px; }
.environment-editor .field { max-width: 640px; }
.environment-editor textarea { width: 100%; resize: vertical; min-height: 96px; }
fieldset { min-width: 0; border: 0; padding: 0; margin: 0; }
.environment-list { list-style: none; padding: 0; margin: 0; }
.environment-list > li { display: flex; align-items: center; gap: 16px; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.variable-info { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.variable-info h2 { overflow-wrap: anywhere; }
.variable-info p { margin: 8px 0 0; }
.variable-actions { flex-shrink: 0; }
.original-request { margin-bottom: 16px; overflow-wrap: anywhere; }
@media (max-width: 760px) { .environment-list > li { gap: 8px; } }
</style>
