<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { Bot, ChevronLeft, ChevronRight, Pencil, Plus, RefreshCw, Save, Search, Send, Trash2, X } from '@lucide/vue'
import { RouterLink } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { getChannel, getDefaults, getDelivery, getNotifySchema, listChannels, listDeliveries, submitDelivery, systemEventLabel, writeChannel, writeDefaults, type Channel, type ChannelInput, type ChannelPage, type Delivery, type DeliveryPage, type NotifyDefaults, type NotifyDefinition } from '../notifications'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import type { NotificationConfiguration } from '../onboarding'
import { listBots, type BotState } from '../bots'

const props = defineProps<{ onboarding?: boolean; disabled?: boolean }>()
const emit = defineEmits<{ configure: [evidence: NotificationConfiguration]; busyChange: [busy: boolean] }>()
const session = useSessionStore()
const definitions = ref<NotifyDefinition[]>([])
const channels = ref<ChannelPage | null>(null)
const deliveries = ref<DeliveryPage | null>(null)
const defaults = ref<NotifyDefaults | null>(null)
const page = ref(1), historyPage = ref(1), q = ref('')
const loading = ref(false), writing = ref(false), error = ref(''), actionError = ref(''), storageError = ref('')
const pending = ref<StoredReference | null>(null)
const editing = ref<Channel | null>(null), editor = ref(false), deleting = ref<Channel | null>(null)
const selected = ref<Delivery | null>(null), retry = ref<{ delivery: Delivery; channel: Channel } | null>(null)
const form = reactive({ name: '', channel: 'webhook', enabled: true, log_mode: 'full', reset_fields: false })
const values = reactive<Record<string, string>>({}), modes = reactive<Record<string, 'keep' | 'replace' | 'clear'>>({})
const fields = computed(() => definitions.value.find(d => d.id === form.channel)?.fields ?? [])
const botStates = ref<BotState[]>([]), targetLoading = ref(false), targetError = ref('')
const targetBot = computed(() => botStates.value.find(b => b.kind === values.BOT_KIND))
const targetBinding = computed(() => targetBot.value?.bindings.find(b => b.id === values.BOT_BINDING_ID))
const targetValid = computed(() => targetBot.value?.enabled && targetBinding.value && String(targetBot.value.revision) === values.BOT_REVISION)
const botNames: Record<string, string> = { telegram: 'Telegram', qq: 'QQ 官方 Bot', 'onebot-v11': 'OneBot v11' }
const pages = computed(() => Math.max(1, Math.ceil((channels.value?.total ?? 0) / 20)))
const historyPages = computed(() => Math.max(1, Math.ceil((deliveries.value?.total ?? 0) / 20)))
const uncertain = new Set(['pending', 'prepared', 'unknown', 'not_found'])
const blocked = computed(() => props.disabled || loading.value || writing.value || !session.authenticated || Boolean(storageError.value) || Boolean(pending.value && uncertain.has(pending.value.status ?? 'unknown')))
watch(() => loading.value || writing.value, busy => emit('busyChange', busy), { immediate: true, flush: 'sync' })
const labels: Record<string, string> = { queued: '排队中', running: '发送中', succeeded: '投递已确认', failed: '失败', cancelled: '已取消', unknown: '结果未知' }
const codes: Record<string, string> = { channel_missing: '渠道已删除', channel_changed: '渠道修订已变化', channel_disabled: '渠道已停用', channel_invalid: '渠道配置不完整或无效', bot_target_unavailable: 'Bot 已停用、绑定已撤销或配置修订已变化', auth_channel_protected: '认证渠道受保护', delivery_rejected: '接收端拒绝投递', delivery_unknown: '无法确认接收结果', delivery_cancelled: '发送前已取消' }
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
let generation = 0, writeGeneration = 0, disposed = false
let controller: AbortController | null = null
let targetController: AbortController | null = null, targetGeneration = 0
const same = (s: NonNullable<ReturnType<typeof scope>>) => !disposed && session.instanceId === s.instance && session.session === s.session
const message = (cause: unknown) => cause instanceof Error ? cause.message : '通知操作未确认，请查询原请求。'
function sync() {
  const s = scope()
  if (!s) { pending.value = null; return }
  try {
    const refs = listReferences(s.instance, s.session.subject).filter(r => r.target?.startsWith('notifications.') && !r.target.startsWith('notifications.page_open.'))
    pending.value = refs.filter(r => uncertain.has(r.status ?? 'unknown')).at(-1) ?? refs.find(r => r.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function clearValues() { for (const key of Object.keys(values)) delete values[key]; for (const key of Object.keys(modes)) delete modes[key] }
function stopTargets() { targetGeneration++; targetController?.abort(); targetLoading.value = false; botStates.value = []; targetError.value = '' }
async function loadTargets() {
  stopTargets(); const s = scope(); if (!s || form.channel !== 'bot' || !editor.value) return
  const epoch = targetGeneration; targetController = new AbortController(); const signal = targetController.signal; targetLoading.value = true
  try { const result = await listBots(signal); if (same(s) && epoch === targetGeneration && !signal.aborted) botStates.value = result }
  catch (cause) { if (same(s) && epoch === targetGeneration && !signal.aborted) targetError.value = message(cause) }
  finally { if (same(s) && epoch === targetGeneration) targetLoading.value = false }
}
function selectTargetBot() { values.BOT_BINDING_ID = ''; values.BOT_REVISION = '' }
function bindTargetRevision() { if (targetBot.value?.enabled && targetBinding.value) values.BOT_REVISION = String(targetBot.value.revision) }
function cancel() { if (writing.value) return; stopTargets(); editor.value = false; editing.value = null; clearValues() }
function begin(channel: Channel | null, kind = 'webhook') {
  sync(); if (blocked.value || !definitions.value.length || channel?.auth_bound) return
  cancel(); editing.value = channel; editor.value = true
  Object.assign(form, channel ? { name: channel.name, channel: channel.channel, enabled: channel.enabled, log_mode: channel.log_mode, reset_fields: false } : { name: '', channel: kind, enabled: true, log_mode: 'full', reset_fields: false })
  for (const field of fields.value) { values[field.key] = channel?.fields[field.key] ?? ''; modes[field.key] = field.sensitive ? 'keep' : 'replace' }
  if (form.channel === 'bot') void loadTargets()
}
function changeType() {
  clearValues(); form.reset_fields = false
  for (const field of fields.value) { values[field.key] = ''; modes[field.key] = field.sensitive ? 'keep' : 'replace' }
  if (form.channel === 'bot') void loadTargets(); else stopTargets()
}
function stopRead() { generation++; controller?.abort(); loading.value = false }
async function load(next = page.value, history = historyPage.value) {
  if (writing.value) return
  stopRead(); const s = scope(); if (!s || !session.authenticated) return
  const epoch = generation; controller = new AbortController(); const signal = controller.signal
  loading.value = true; error.value = ''; channels.value = null; deliveries.value = null; defaults.value = null
  try {
    const schema = await getNotifySchema(signal)
    const policy = await getDefaults(signal)
    const result = await listChannels(next, q.value.trim(), signal)
    const historyResult = await listDeliveries(history, signal)
    if (!same(s) || epoch !== generation || signal.aborted) return
    const last = Math.max(1, Math.ceil(result.total / 20)), lastHistory = Math.max(1, Math.ceil(historyResult.total / 20))
    if (next > last || history > lastHistory) { await load(Math.min(next, last), Math.min(history, lastHistory)); return }
    definitions.value = schema; defaults.value = policy; channels.value = result; deliveries.value = historyResult; page.value = next; historyPage.value = history
  } catch (cause) { if (same(s) && epoch === generation && !signal.aborted) error.value = message(cause) }
  finally { if (same(s) && epoch === generation) loading.value = false }
}
async function execute(action: string, send: (reference: StoredReference, s: NonNullable<ReturnType<typeof scope>>) => Promise<{ id: string; state: StoredReference['status'] }>, explicitRetry = false) {
  sync(); const s = scope()
  if (!s || props.disabled || writing.value || loading.value || storageError.value || !session.authenticated || blocked.value && !explicitRetry) return
  const reference: StoredReference = { ...newRequestRef(), target: `notifications.${action}`, status: 'unknown' }
  try { saveReference(s.instance, s.session.subject, reference) } catch (cause) { storageError.value = message(cause); return }
  pending.value = reference; writing.value = true; actionError.value = ''; const epoch = ++writeGeneration
  try {
    const receipt = await send(reference, s)
    if (!same(s) || epoch !== writeGeneration) return
    updateReference(s.instance, s.session.subject, reference.request_id, { operation_id: receipt.id, status: receipt.state })
    pending.value = { ...reference, operation_id: receipt.id, status: receipt.state }
    editor.value = false; editing.value = null; clearValues(); selected.value = null
  } catch (cause) {
    if (!same(s) || epoch !== writeGeneration) return
    actionError.value = message(cause)
    if (cause instanceof ApiError && !['unknown', 'busy', 'unauthenticated'].includes(cause.kind)) {
      try { updateReference(s.instance, s.session.subject, reference.request_id, { status: 'rejected' }); pending.value = { ...reference, status: 'rejected' } }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally { if (same(s) && epoch === writeGeneration) { writing.value = false; await load() } }
}
async function save(action: 'create' | 'update' | 'delete') {
  const channel = action === 'delete' ? deleting.value : editing.value
  const input: ChannelInput = { ...form, fields: {} }
  if (action !== 'delete') {
    if (!form.name.trim() || editing.value && form.channel !== editing.value.channel && !form.reset_fields) { error.value = '请填写名称，并确认清空原渠道字段。'; return }
    if (form.channel === 'bot' && (targetLoading.value || form.enabled && !targetValid.value)) { error.value = '请选择已启用的 Bot 和真实身份绑定，并确认当前配置修订。'; return }
    for (const field of fields.value) { const mode = modes[field.key] ?? (field.sensitive ? 'keep' : 'replace'); input.fields[field.key] = { mode, ...(mode === 'replace' ? { value: values[field.key] ?? '' } : {}) } }
  }
  deleting.value = null
  await execute(action, reference => { for (const field of fields.value) if (field.sensitive) values[field.key] = ''; return writeChannel(action, channel, input, reference) })
}
async function changeDefault(channel: Channel, enabled: boolean) {
  const policy = defaults.value; if (!policy) return
  const ids = enabled ? [...policy.ids, channel.id] : policy.ids.filter(id => id !== channel.id)
  await execute('defaults', async (reference, s) => {
    const revisions: Record<string, number> = {}
    for (const id of ids) { const current = id === channel.id ? channel : await getChannel(id); revisions[id] = current.revision }
    if (!same(s)) throw new ApiError('invalid_request')
    return writeDefaults(policy, ids, revisions, reference)
  })
}
async function test(channel: Channel) { await execute('test', async reference => (await submitDelivery(channel, reference)).operation) }
async function inspect(delivery: Delivery) {
  const s = scope(); if (!s || writing.value || loading.value) return
  const epoch = generation; error.value = ''
  try { const result = await getDelivery(delivery.job.id); if (same(s) && epoch === generation) selected.value = result }
  catch (cause) { if (same(s) && epoch === generation) error.value = message(cause) }
}
async function prepareRetry(delivery: Delivery) {
  const s = scope(); if (!s || loading.value || writing.value || storageError.value) return
  const epoch = generation; error.value = ''
  try { const channel = await getChannel(delivery.snapshot.id); if (same(s) && epoch === generation) retry.value = { delivery, channel } }
  catch (cause) { if (same(s) && epoch === generation) error.value = message(cause) }
}
async function confirmRetry() { const current = retry.value; if (!current) return; retry.value = null; await execute('retry', async reference => (await submitDelivery(current.channel, reference, current.delivery)).operation, true) }
function configure() {
  sync()
  const delivery = selected.value
  if (!props.onboarding || blocked.value || !delivery || delivery.job.kind !== 'notifications.test' || delivery.job.status !== 'succeeded') return
  emit('configure', { channel_id: delivery.snapshot.id, channel_revision: delivery.snapshot.revision, delivery_id: delivery.job.id, delivery_version: delivery.job.version })
}
async function refresh() { if (writing.value) return; sync(); cancel(); selected.value = null; await load() }
watch([() => session.instanceId, () => session.session], () => {
  stopRead(); stopTargets(); writeGeneration++; writing.value = false; editor.value = false; editing.value = null; deleting.value = null; retry.value = null; selected.value = null
  clearValues(); channels.value = null; definitions.value = []; deliveries.value = null; defaults.value = null; pending.value = null; storageError.value = ''; actionError.value = ''; page.value = 1; historyPage.value = 1; q.value = ''
  sync(); if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') sync() }
window.addEventListener('pageshow', foreground); document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; stopRead(); stopTargets(); writeGeneration++; clearValues(); emit('busyChange', false); window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="notifications-page" aria-labelledby="notifications-title" :aria-busy="loading || writing">
    <div class="section-heading"><component :is="onboarding ? 'h2' : 'h1'" id="notifications-title" class="heading-6">通知</component><div class="actions"><button type="button" class="button-sm" :disabled="blocked || !definitions.length" @click="begin(null, 'bot')"><Bot aria-hidden="true" />新建 Bot 目标</button><button type="button" class="button-sm" :disabled="blocked || !definitions.length" @click="begin(null)"><Plus aria-hidden="true" />新建渠道</button></div></div>
    <div class="toolbar"><div class="field"><label for="notify-search">搜索渠道</label><input id="notify-search" v-model="q" type="search" :disabled="writing" @keydown.enter.prevent="load(1)" /></div><button type="button" class="icon-button" title="搜索渠道" aria-label="搜索渠道" :disabled="loading || writing" @click="load(1)"><Search aria-hidden="true" /></button><button type="button" class="icon-button" title="刷新通知" aria-label="刷新通知" :disabled="loading || writing" @click="refresh"><RefreshCw aria-hidden="true" /></button></div>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="actionError" class="error body-6" role="alert">{{ actionError }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <button v-if="storageError" type="button" class="button-sm" @click="sync">重读原请求记录</button>
    <div v-if="pending && pending.status !== 'rejected'" class="original-request body-6"><p>{{ uncertain.has(pending.status ?? 'unknown') ? '原通知操作结果待核对，请勿重复提交' : '原通知操作已保存' }}</p><RouterLink :to="{ name: 'operations', query: { request_id: pending.request_id } }">查询原请求</RouterLink><details><summary>原操作回执</summary><OperationPanel :request-id="pending.request_id" @reference-change="sync" /></details></div>
    <form v-if="editor" class="notify-editor" @submit.prevent="save(editing ? 'update' : 'create')">
      <div class="section-heading"><h2 class="title-3">{{ editing ? '编辑渠道' : '新建渠道' }}</h2><button type="button" class="icon-button" title="取消编辑" aria-label="取消编辑" :disabled="writing" @click="cancel"><X aria-hidden="true" /></button></div>
      <fieldset :disabled="blocked">
        <div class="fields"><div class="field"><label for="notify-name">名称</label><input id="notify-name" v-model="form.name" required autocomplete="off" /></div><div class="field"><label for="notify-channel">渠道</label><select id="notify-channel" v-model="form.channel" @change="changeType"><option v-for="d in definitions" :key="d.id" :value="d.id">{{ d.name }}</option></select></div></div>
        <label v-if="editing && form.channel !== editing.channel" class="checkbox-field body-6"><input v-model="form.reset_fields" type="checkbox" /><span>清空原渠道字段</span></label>
        <div v-if="form.channel === 'bot'" class="bot-target">
          <div class="section-heading"><h3 class="title-3">Bot 通知目标</h3><button type="button" class="icon-button" title="重读 Bot 绑定" aria-label="重读 Bot 绑定" :disabled="targetLoading" @click="loadTargets"><RefreshCw aria-hidden="true" /></button></div>
          <p v-if="targetLoading" class="body-6" role="status">正在读取身份绑定</p><p v-if="targetError" class="error body-6" role="alert">{{ targetError }}</p>
          <div class="fields"><div class="field"><label for="notify-BOT_KIND">适配器</label><select id="notify-BOT_KIND" v-model="values.BOT_KIND" :disabled="targetLoading" @change="selectTargetBot"><option value="">选择 Bot</option><option v-for="kind in ['telegram', 'qq', 'onebot-v11']" :key="kind" :value="kind">{{ botNames[kind] }}</option></select></div><div class="field"><label for="notify-BOT_BINDING_ID">身份绑定</label><select id="notify-BOT_BINDING_ID" v-model="values.BOT_BINDING_ID" :disabled="targetLoading || !targetBot?.enabled" @change="bindTargetRevision"><option value="">选择绑定</option><option v-if="values.BOT_BINDING_ID && !targetBinding" :value="values.BOT_BINDING_ID">原绑定已不可用</option><option v-for="binding in targetBot?.bindings ?? []" :key="binding.id" :value="binding.id">{{ binding.chat_id }} · {{ binding.user_id }}</option></select></div></div>
          <div class="actions body-6"><span>绑定修订 {{ values.BOT_REVISION || '未选择' }}<template v-if="targetBot"> · 当前修订 {{ targetBot.revision }} · {{ targetBot.enabled ? '启用' : '停用' }}</template></span><button type="button" class="icon-button" title="绑定当前配置修订" aria-label="绑定当前配置修订" :disabled="targetLoading || !targetBot?.enabled || !targetBinding" @click="bindTargetRevision"><RefreshCw aria-hidden="true" /></button><RouterLink v-if="!onboarding" to="/bots">管理 Bot 绑定</RouterLink></div>
          <p v-if="!targetLoading && values.BOT_KIND && !targetValid" class="error body-6">目标不可用或修订不匹配</p>
        </div>
        <div v-for="field in form.channel === 'bot' ? [] : fields" :key="`${form.channel}:${field.key}`" class="field">
          <label :for="`notify-${field.key}`">{{ field.label }}{{ field.sensitive ? (editing?.secret_set[field.key] ? '（已设置）' : '（未设置）') : '' }}</label>
          <select v-if="field.sensitive" :id="`notify-${field.key}-mode`" v-model="modes[field.key]" :aria-label="`${field.label}变更模式`" @change="values[field.key] = ''"><option value="keep">保留</option><option value="replace">替换</option><option value="clear">清除</option></select>
          <template v-if="!field.sensitive || modes[field.key] === 'replace'">
            <textarea v-if="field.multiline" :id="`notify-${field.key}`" v-model="values[field.key]" rows="4" autocomplete="off" spellcheck="false" />
            <label v-else-if="field.kind === 'boolean'" class="checkbox-field body-6"><input :id="`notify-${field.key}`" type="checkbox" :checked="values[field.key] === 'true'" @change="values[field.key] = ($event.target as HTMLInputElement).checked ? 'true' : 'false'" /><span>启用 SSL</span></label>
            <select v-else-if="field.options.length" :id="`notify-${field.key}`" v-model="values[field.key]"><option value="">默认</option><option v-for="option in field.options" :key="option" :value="option">{{ option }}</option></select>
            <input v-else :id="`notify-${field.key}`" v-model="values[field.key]" :type="field.sensitive ? 'password' : field.kind === 'integer' ? 'number' : 'text'" :min="field.kind === 'integer' ? 0 : undefined" autocomplete="off" />
          </template>
        </div>
        <div class="fields"><label class="checkbox-field body-6"><input v-model="form.enabled" type="checkbox" /><span>启用渠道</span></label><div class="field"><label for="notify-log-mode">日志模式</label><select id="notify-log-mode" v-model="form.log_mode"><option value="full">完整</option><option value="trimmed">精简</option></select></div></div>
        <button type="submit" class="button-sm"><Save aria-hidden="true" />保存渠道</button>
      </fieldset>
    </form>
    <p v-if="loading" class="body-6" role="status">正在读取通知</p>
    <ul v-if="channels" class="channel-list"><li v-for="channel in channels.items" :key="channel.id"><div class="row-info"><h2 class="title-3">{{ channel.name }}</h2><p class="body-6">{{ channel.channel }} · {{ channel.enabled ? '启用' : '停用' }} · 修订 {{ channel.revision }} · {{ channel.task_count }} 项任务{{ channel.auth_bound ? ' · 认证渠道' : '' }}</p><p v-if="channel.channel === 'bot'" class="body-6">{{ botNames[channel.fields.BOT_KIND ?? ''] }} · Bot 修订 {{ channel.fields.BOT_REVISION }}</p></div><div class="actions"><label class="checkbox-field body-6"><input type="checkbox" :checked="defaults?.ids.includes(channel.id)" :disabled="blocked || !defaults || channel.auth_bound || !channel.enabled && !channel.default" @change="changeDefault(channel, ($event.target as HTMLInputElement).checked)" /><span>默认</span></label><button type="button" class="icon-button" :title="`测试 ${channel.name}`" :aria-label="`测试 ${channel.name}`" :disabled="blocked || channel.auth_bound || !channel.enabled" @click="test(channel)"><Send aria-hidden="true" /></button><button type="button" class="icon-button" :title="`编辑 ${channel.name}`" :aria-label="`编辑 ${channel.name}`" :disabled="blocked || channel.auth_bound" @click="begin(channel)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="`删除 ${channel.name}`" :aria-label="`删除 ${channel.name}`" :disabled="blocked || channel.auth_bound || channel.task_count > 0 || channel.default" @click="deleting = channel"><Trash2 aria-hidden="true" /></button></div></li></ul>
    <p v-if="channels && !channels.total" class="body-6">暂无符合条件的渠道</p>
    <div v-if="channels" class="pagination body-6"><span>共 {{ channels.total }} 项，第 {{ page }} / {{ pages }} 页</span><button type="button" class="icon-button" title="上一页渠道" aria-label="上一页渠道" :disabled="loading || writing || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" title="下一页渠道" aria-label="下一页渠道" :disabled="loading || writing || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
    <section class="delivery-history" aria-labelledby="delivery-title"><div class="section-heading"><h2 id="delivery-title" class="heading-6">投递记录</h2></div>
      <p v-if="deliveries?.pending_count" class="body-6" role="status">{{ deliveries.pending_count }} 项通知待认领</p>
      <ul v-if="deliveries" class="channel-list"><li v-for="delivery in deliveries.items" :key="delivery.job.id"><div class="row-info"><h3 class="title-3">{{ delivery.snapshot.name }}</h3><p class="body-6">{{ labels[delivery.job.status] ?? delivery.job.status }} · {{ delivery.snapshot.channel }} · 修订 {{ delivery.snapshot.revision }}</p><p v-if="delivery.system_event" class="body-6">{{ systemEventLabel(delivery.system_event) }}</p><p class="body-6">{{ codes[delivery.job.code] ?? delivery.job.code }}</p></div><button type="button" class="icon-button" :title="`读取投递 ${delivery.job.id}`" :aria-label="`读取投递 ${delivery.job.id}`" :disabled="loading || writing" @click="inspect(delivery)"><Search aria-hidden="true" /></button></li></ul>
      <p v-if="deliveries && !deliveries.total" class="body-6">暂无投递记录</p>
      <div v-if="deliveries" class="pagination body-6"><span>共 {{ deliveries.total }} 项，第 {{ historyPage }} / {{ historyPages }} 页</span><button type="button" class="icon-button" title="上一页投递" aria-label="上一页投递" :disabled="loading || writing || historyPage <= 1" @click="load(page, historyPage - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" title="下一页投递" aria-label="下一页投递" :disabled="loading || writing || historyPage >= historyPages" @click="load(page, historyPage + 1)"><ChevronRight aria-hidden="true" /></button></div>
      <div v-if="selected" class="delivery-detail body-6"><h3 class="title-3">{{ selected.snapshot.name }} · {{ labels[selected.job.status] }}</h3><p class="mono">{{ selected.job.id }}</p><p v-if="selected.event"><RouterLink :to="`/runs/${selected.event.run_id}`">{{ selected.event.run_id }}</RouterLink> · {{ selected.event.status }} · 重试 {{ selected.event.retry_attempt }}</p><p v-else-if="selected.system_event">{{ systemEventLabel(selected.system_event) }} · {{ selected.system_event.event_id }}</p><p v-else>渠道测试</p><p v-if="selected.retry_of" class="mono">原投递：{{ selected.retry_of }}</p><p>{{ codes[selected.job.code] ?? selected.job.code }}</p><div class="actions"><button type="button" class="icon-button" title="刷新投递" aria-label="刷新投递" :disabled="loading || writing" @click="inspect(selected)"><RefreshCw aria-hidden="true" /></button><button v-if="['failed', 'unknown', 'cancelled'].includes(selected.job.status)" type="button" class="button-sm" :disabled="loading || writing || Boolean(storageError)" @click="prepareRetry(selected)"><Send aria-hidden="true" />显式重试</button></div><details><summary>原投递回执</summary><OperationPanel :operation-id="selected.job.operation_id" @reference-change="sync" /></details></div>
      <button v-if="onboarding && selected?.job.kind === 'notifications.test' && selected.job.status === 'succeeded'" type="button" class="button-sm" :disabled="blocked" @click="configure"><Save aria-hidden="true" />确认通知配置并继续</button>
    </section>
    <ConfirmDialog v-if="deleting" title="删除通知渠道" :target="deleting.name" :version="String(deleting.revision)" confirm-label="确认删除" :disabled="blocked" @cancel="deleting = null" @confirm="save('delete')" />
    <ConfirmDialog v-if="retry" title="重试通知投递" :target="retry.delivery.job.id" :version="retry.delivery.job.version" confirm-label="确认新建投递" :disabled="loading || writing || Boolean(storageError)" @cancel="retry = null" @confirm="confirmRetry"><p class="body-6">{{ retry.channel.name }} · 当前修订 {{ retry.channel.revision }}</p><p v-if="retry.delivery.job.status === 'unknown'" class="body-6">原结果未知，再次发送可能重复送达。</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.notifications-page, fieldset { min-width: 0; }
.toolbar, .actions, .pagination { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.toolbar { align-items: flex-end; margin-bottom: 24px; }
.toolbar .field { flex: 1; max-width: 480px; min-width: 120px; margin: 0; }
.fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.notify-editor { padding: 16px 0; border-block: 1px solid #dfe2e7; margin-bottom: 24px; }
.bot-target { min-width: 0; margin-bottom: 16px; }
.bot-target .actions span { overflow-wrap: anywhere; }
.section-heading { flex-wrap: wrap; gap: 8px; }
fieldset { border: 0; padding: 0; margin: 0; }
.notify-editor .checkbox-field { margin-bottom: 16px; }
.channel-list { padding: 0; margin: 0; list-style: none; }
.channel-list > li { display: flex; align-items: center; gap: 16px; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.row-info { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.row-info p { margin: 8px 0 0; }
.pagination { margin-top: 16px; }
.original-request, .delivery-detail { overflow-wrap: anywhere; }
.delivery-history { margin-top: 32px; padding-top: 24px; border-top: 1px solid #dfe2e7; }
.delivery-detail { padding: 16px 0; }
.delivery-detail .actions { margin-bottom: 16px; }
@media (max-width: 760px) { .fields { grid-template-columns: minmax(0, 1fr); gap: 0; } .channel-list > li { flex-wrap: wrap; } .channel-list .row-info { flex-basis: 100%; } }
</style>
