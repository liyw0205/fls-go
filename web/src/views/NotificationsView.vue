<script setup lang="ts">
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Eye, Pencil, Plus, RefreshCw, Save, Send, ShieldCheck, Trash2 } from '@lucide/vue'
import { RouterLink } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { getChannel, getDefaults, getDelivery, getNotifySchema, listChannels, listDeliveries, notificationChannelLabel, submitDelivery, systemEventLabel, validateChannel, writeChannel, writeDefaults, type Channel, type ChannelInput, type ChannelPage, type ChannelValidation, type Delivery, type DeliveryPage, type NotifyDefaults, type NotifyDefinition } from '../notifications'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
// Fields the channel cannot work without. These never offer 无密码/不设置.
const requiredSecrets: Record<string, string[]> = {
  bark: ['BARK_PUSH'],
  serverj: ['PUSH_KEY'],
  pushplus: ['PUSH_PLUS_TOKEN'],
  telegram: ['TG_BOT_TOKEN', 'TG_USER_ID'],
  qywxbot: ['QYWX_KEY'],
  dingding: ['DD_BOT_TOKEN', 'DD_BOT_SECRET'],
  feishu: ['FSKEY'],
  smtp: ['SMTP_SERVER', 'SMTP_EMAIL', 'SMTP_PASSWORD'],
  ntfy: ['NTFY_URL', 'NTFY_TOPIC'],
  wxpusher: ['WXPUSHER_APP_TOKEN'],
  gotify: ['GOTIFY_URL', 'GOTIFY_TOKEN'],
  pushdeer: ['DEER_KEY'],
  webhook: ['WEBHOOK_URL'],
}
function sensitiveRequired(channel: string, key: string): boolean {
  return requiredSecrets[channel]?.includes(key) ?? false
}

import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import SecretPatchField from '../components/SecretPatchField.vue'
import ToastStack from '../components/ToastStack.vue'
import type { NotificationConfiguration } from '../onboarding'
import { listBots, type BotState } from '../bots'
import { botCommandKinds, botCommandKindLabels, listBotCommandJobs } from '../bot-records'
import type { Job } from '../models'
import ProxyScopeSelect from '../components/ProxyScopeSelect.vue'
import SearchDialog from '../components/SearchDialog.vue'
import { invalidateCache, peekCache, putCache } from '../page-cache'

const props = defineProps<{ onboarding?: boolean; disabled?: boolean; show?: 'channels' | 'deliveries' }>()
const emit = defineEmits<{ configure: [evidence: NotificationConfiguration]; busyChange: [busy: boolean] }>()
const session = useSessionStore()
const definitions = ref<NotifyDefinition[]>([])
const channels = ref<ChannelPage | null>(null)
const deliveries = ref<DeliveryPage | null>(null)
type RecordTab = 'notifications' | 'bot-notifications' | 'commands'
const recordTab = ref<RecordTab>('notifications')
const recordPage = ref(1)
const commandJobs = ref<Job[] | null>(null)
const commandLoading = ref(false)
const commandError = ref('')
const defaults = ref<NotifyDefaults | null>(null)
const page = ref(1), q = ref('')
const loading = ref(false), writing = ref(false), error = ref(''), actionError = ref(''), storageError = ref('')
const uiSpin = useOperationSpin(loading)
const pending = ref<StoredReference | null>(null)
const editing = ref<Channel | null>(null), editor = ref(false), chooser = ref(false), deleting = ref<Channel | null>(null)
const selected = ref<Delivery | null>(null), retry = ref<{ delivery: Delivery; channel: Channel } | null>(null)
const form = reactive({ name: '', channel: 'webhook', enabled: true, log_mode: 'full', reset_fields: false })
const proxyId = ref('')
const testingIds = ref<Set<string>>(new Set())
const testToast = ref<{ kind: 'success' | 'error'; text: string } | null>(null)
const validation = ref<{ id: string; result: ChannelValidation } | null>(null)
const validatingIds = ref<Set<string>>(new Set())
function isValidating(id: string) { return validatingIds.value.has(id) }
let testToastTimer: ReturnType<typeof setTimeout> | undefined
function showTestToast(kind: 'success' | 'error', text: string) {
  if (testToastTimer) clearTimeout(testToastTimer)
  testToast.value = { kind, text }
  testToastTimer = setTimeout(() => { testToast.value = null }, 5000)
}
function isTesting(id: string) { return testingIds.value.has(id) }
const values = reactive<Record<string, string>>({}), modes = reactive<Record<string, 'keep' | 'replace' | 'clear'>>({})
const supportsProxy = computed(() => form.channel !== 'smtp' && !(form.channel === 'bot' && values.BOT_KIND === 'onebot-v11'))
const fields = computed(() => definitions.value.find(d => d.id === form.channel)?.fields ?? [])
const typeName = computed(() => definitions.value.find(d => d.id === form.channel)?.name ?? form.channel)
const botStates = ref<BotState[]>([]), targetLoading = ref(false), targetError = ref('')
const targetBot = computed(() => botStates.value.find(b => b.kind === values.BOT_KIND))
const targetBinding = computed(() => targetBot.value?.bindings.find(b => b.id === values.BOT_BINDING_ID))
const targetValid = computed(() => targetBot.value?.enabled && targetBinding.value && String(targetBot.value.revision) === values.BOT_REVISION)
const botNames: Record<string, string> = { telegram: 'Telegram', qq: 'QQ 官方机器人', 'onebot-v11': 'OneBot v11' }
const pages = computed(() => Math.max(1, Math.ceil((channels.value?.total ?? 0) / 20)))
const notificationRecords = computed(() => (deliveries.value?.items ?? []).filter(delivery => delivery.snapshot.channel !== 'bot'))
const botNotificationRecords = computed(() => (deliveries.value?.items ?? []).filter(delivery => delivery.snapshot.channel === 'bot'))
const activeDeliveryRecords = computed(() => recordTab.value === 'bot-notifications' ? botNotificationRecords.value : notificationRecords.value)
const sortedCommandJobs = computed(() => [...(commandJobs.value ?? [])].sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || b.id.localeCompare(a.id)))
const currentRecordTotal = computed(() => recordTab.value === 'commands' ? sortedCommandJobs.value.length : activeDeliveryRecords.value.length)
const recordPages = computed(() => Math.max(1, Math.ceil(currentRecordTotal.value / 20)))
const recordPageItems = computed(() => activeDeliveryRecords.value.slice((recordPage.value - 1) * 20, recordPage.value * 20))
const commandPageItems = computed(() => sortedCommandJobs.value.slice((recordPage.value - 1) * 20, recordPage.value * 20))
const uncertain = new Set(['pending', 'prepared', 'unknown', 'not_found'])
const blocked = computed(() => props.disabled || loading.value || writing.value || !session.authenticated || Boolean(storageError.value) || Boolean(pending.value && uncertain.has(pending.value.status ?? 'unknown')))
watch(() => loading.value || writing.value, busy => emit('busyChange', busy), { immediate: true, flush: 'sync' })
const labels: Record<string, string> = { queued: '排队中', running: '发送中', succeeded: '已发送成功', failed: '发送失败', cancelled: '已取消', partial: '部分送达', unknown: '结果未知' }
const commandKindLabel = (kind: string) => botCommandKindLabels[kind as keyof typeof botCommandKindLabels] ?? kind
const commandLabels: Record<string, string> = { queued: '排队中', running: '处理中', succeeded: '已响应', failed: '失败', cancelled: '已取消', partial: '部分完成', unknown: '结果未知' }
const codes: Record<string, string> = { channel_missing: '渠道已删除', channel_changed: '渠道内容已更新', channel_disabled: '渠道已停用', channel_invalid: '渠道内容不完整或有误', bot_target_unavailable: '机器人已停用、绑定已撤销或配置已更新', auth_channel_protected: '登录验证渠道受保护', delivery_rejected: '接收方拒收', delivery_unknown: '无法确认发送结果', delivery_cancelled: '发送前已取消' }
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
let generation = 0, writeGeneration = 0, disposed = false
let controller: AbortController | null = null
let commandController: AbortController | null = null
let commandGeneration = 0
let targetController: AbortController | null = null, targetGeneration = 0
const same = (s: NonNullable<ReturnType<typeof scope>>) => !disposed && session.instanceId === s.instance && session.session === s.session
const message = (cause: unknown) => cause instanceof Error ? cause.message : '无法确认通知操作是否完成，请查看操作记录。'
function sync() {
  const s = scope()
  if (!s) { pending.value = null; return }
  try {
    const refs = listReferences(s.instance, s.session.subject).filter(r => r.target?.startsWith('notifications.') && !r.target.startsWith('notifications.page_open.'))
    pending.value = refs.filter(r => uncertain.has(r.status ?? 'unknown')).at(-1) ?? refs.find(r => r.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function clearValues() { proxyId.value = ''; for (const key of Object.keys(values)) delete values[key]; for (const key of Object.keys(modes)) delete modes[key] }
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
function cancel() { if (writing.value) return; stopTargets(); editor.value = false; editing.value = null; chooser.value = false; clearValues() }
function closeChooser() { if (!writing.value) chooser.value = false }
function openChooser() { sync(); if (blocked.value || !definitions.value.length) return; cancel(); chooser.value = true }
function chooseType(id: string) { if (blocked.value) return; chooser.value = false; begin(null, id) }
function begin(channel: Channel | null, kind = 'webhook') {
  sync(); if (blocked.value || !definitions.value.length || channel?.auth_bound) return
  cancel(); editing.value = channel; editor.value = true
  Object.assign(form, channel ? { name: channel.name, channel: channel.channel, enabled: channel.enabled, log_mode: channel.log_mode, reset_fields: false } : { name: '', channel: kind, enabled: true, log_mode: 'full', reset_fields: false })
  proxyId.value = channel?.proxy_id ?? ''
  for (const field of fields.value) { values[field.key] = channel?.fields[field.key] ?? ''; modes[field.key] = field.sensitive ? 'keep' : 'replace' }
  if (form.channel === 'bot') void loadTargets()
}
function stopRead() { generation++; controller?.abort(); loading.value = false }
function stopCommands() { commandGeneration++; commandController?.abort(); commandController = null; commandLoading.value = false }
async function load(next = page.value) {
  if (writing.value) return
  stopRead(); const s = scope(); if (!s || !session.authenticated) return
  const epoch = generation; controller = new AbortController(); const signal = controller.signal
  const cacheKey = `notify:page:${s.instance}:${s.session.subject}:${next}:${q.value.trim()}`
  const cached = peekCache<{ schema: NotifyDefinition[]; policy: NotifyDefaults; result: ChannelPage; historyResult: DeliveryPage }>(cacheKey)
  if (cached) {
    definitions.value = cached.schema; defaults.value = cached.policy
    channels.value = cached.result; deliveries.value = cached.historyResult
    loading.value = false
  } else {
    loading.value = true
  }
  error.value = ''; if (!cached) { channels.value = null; deliveries.value = null; defaults.value = null }
  try {
    const [schema, policy, result, historyResult] = await Promise.all([
      getNotifySchema(signal),
      getDefaults(signal),
      listChannels(next, q.value.trim(), signal),
      listDeliveries(1, signal, 100),
    ])
    if (!same(s) || epoch !== generation || signal.aborted) return
    const last = Math.max(1, Math.ceil(result.total / 20))
    if (next > last) { await load(last); return }
    definitions.value = schema; defaults.value = policy; channels.value = result; deliveries.value = historyResult; page.value = next
    putCache(cacheKey, { schema, policy, result, historyResult })
    if (recordPage.value > recordPages.value) recordPage.value = recordPages.value
  } catch (cause) { if (same(s) && epoch === generation && !signal.aborted) error.value = message(cause) }
  finally { if (same(s) && epoch === generation) loading.value = false }
}
async function loadCommands() {
  if (commandLoading.value) return
  stopCommands(); const s = scope(); if (!s || !session.authenticated) return
  const epoch = commandGeneration; commandController = new AbortController(); const signal = commandController.signal
  commandLoading.value = true; commandError.value = ''
  try {
    const pages = await Promise.all(botCommandKinds.map(kind => listBotCommandJobs(kind, signal)))
    if (!same(s) || epoch !== commandGeneration || signal.aborted) return
    commandJobs.value = pages.flatMap(page => page.items)
  } catch (cause) { if (same(s) && epoch === commandGeneration && !signal.aborted) commandError.value = message(cause) }
  finally { if (same(s) && epoch === commandGeneration) commandLoading.value = false }
}
function selectRecordTab(tab: RecordTab) {
  recordTab.value = tab; recordPage.value = 1
  if (tab === 'commands' && !commandJobs.value && !commandLoading.value) void loadCommands()
}
function formatTime(value: string): string {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'medium', hour12: false }).format(date)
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
  } finally { if (same(s) && epoch === writeGeneration) { writing.value = false; invalidateCache('notify:'); await load() } }
}
async function save(action: 'create' | 'update' | 'delete') {
  const channel = action === 'delete' ? deleting.value : editing.value
  const input: ChannelInput = { ...form, proxy_id: supportsProxy.value ? proxyId.value : '', fields: {} }
  if (action !== 'delete') {
    if (!form.name.trim() || editing.value && form.channel !== editing.value.channel && !form.reset_fields) { error.value = '请填写名称，并确认清空原来的渠道内容。'; return }
    if (form.channel === 'bot' && (targetLoading.value || form.enabled && !targetValid.value)) { error.value = '请选择已启用的机器人和有效的身份绑定。'; return }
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
async function validate(channel: Channel) {
  if (validatingIds.value.has(channel.id) || writing.value || props.disabled) return
  validatingIds.value = new Set([...validatingIds.value, channel.id])
  actionError.value = ''
  validation.value = null
  try {
    const result = await validateChannel(channel.id)
    validation.value = { id: channel.id, result }
  } catch (cause) {
    actionError.value = message(cause)
  } finally {
    const next = new Set(validatingIds.value)
    next.delete(channel.id)
    validatingIds.value = next
  }
}

async function test(channel: Channel) {
  const s = scope()
  if (!s || testingIds.value.has(channel.id) || writing.value || props.disabled) return
  const reference: StoredReference = { ...newRequestRef(), target: 'notifications.test', status: 'unknown' }
  try { saveReference(s.instance, s.session.subject, reference) } catch (cause) { storageError.value = message(cause); return }
  testingIds.value = new Set([...testingIds.value, channel.id])
  actionError.value = ''
  try {
    const submission = await submitDelivery(channel, reference)
    if (!same(s)) return
    updateReference(s.instance, s.session.subject, reference.request_id, { status: submission.operation.state, operation_id: submission.operation.id })
    // Poll actual test delivery outcome so user sees real 成功/失败 toast.
    const jobId = submission.job.id
    for (let attempt = 0; attempt < 30; attempt++) {
      await new Promise(resolve => setTimeout(resolve, 900))
      if (!same(s) || disposed) return
      try {
        const fresh = await getDelivery(jobId)
        if (!['queued', 'running', 'pending'].includes(fresh.job.status)) {
          if (fresh.job.status === 'succeeded') showTestToast('success', `「${channel.name}」测试通知发送成功`)
          else showTestToast('error', `「${channel.name}」测试失败：${codes[fresh.job.code || ''] ?? fresh.job.message ?? '发送未成功'}`)
          break
        }
      } catch { /* keep polling */ }
    }
    // Refresh deliveries list silently without clearing channels (no page flicker).
    try {
      deliveries.value = await listDeliveries(1, undefined, 100)
      channels.value = await listChannels(page.value, q.value.trim(), undefined)
    } catch { /* non-fatal */ }
    sync()
  } catch (cause) {
    if (cause instanceof ApiError && !['unknown', 'busy', 'unauthenticated'].includes(cause.kind)) {
      try { updateReference(s.instance, s.session.subject, reference.request_id, { status: 'rejected' }) } catch { /* keep */ }
      showTestToast('error', `「${channel.name}」测试失败：${message(cause)}`)
    } else {
      showTestToast('error', `「${channel.name}」测试请求未确认，请在发送记录中查看结果`)
    }
    sync()
  } finally {
    if (!disposed) {
      const next = new Set(testingIds.value)
      next.delete(channel.id)
      testingIds.value = next
    }
  }
}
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
async function retryFromDetail() { const current = selected.value; if (!current) return; await prepareRetry(current); selected.value = null }
async function confirmRetry() { const current = retry.value; if (!current) return; retry.value = null; await execute('retry', async reference => (await submitDelivery(current.channel, reference, current.delivery)).operation, true) }
function configure() {
  sync()
  const delivery = selected.value
  if (!props.onboarding || blocked.value || !delivery || delivery.job.kind !== 'notifications.test' || delivery.job.status !== 'succeeded') return
  emit('configure', { channel_id: delivery.snapshot.id, channel_revision: delivery.snapshot.revision, delivery_id: delivery.job.id, delivery_version: delivery.job.version })
}
async function refresh() { if (writing.value) return; sync(); cancel(); selected.value = null; await load(); if (recordTab.value === 'commands') await loadCommands() }
watch([() => session.instanceId, () => session.session], () => {
  stopRead(); stopCommands(); stopTargets(); writeGeneration++; writing.value = false; editor.value = false; editing.value = null; chooser.value = false; deleting.value = null; retry.value = null; selected.value = null
  clearValues(); channels.value = null; definitions.value = []; deliveries.value = null; defaults.value = null; pending.value = null; storageError.value = ''; actionError.value = ''; page.value = 1; q.value = ''
  recordTab.value = 'notifications'; recordPage.value = 1; commandJobs.value = null; commandError.value = ''
  sync(); if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') sync() }
window.addEventListener('pageshow', foreground); document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; stopRead(); stopCommands(); stopTargets(); writeGeneration++; clearValues(); emit('busyChange', false); window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="notifications-page" aria-labelledby="notifications-title" :aria-busy="loading || writing">
    <div v-if="onboarding" class="section-heading"><h2 id="notifications-title" class="heading-6">通知</h2></div>
    <div v-show="(props.show ?? 'channels') === 'channels'">
    <div class="notify-channel-heading">
      <div class="list-meta-bar notify-count-bar" v-if="channels"><span>共 {{ channels.total }} 个渠道</span><span>第 {{ page }} / {{ pages }} 页</span></div>
      <span v-else></span>
      <div class="heading-toolbar">
        <SearchDialog label="搜索渠道" :model-value="q" icon-aria-label="搜索渠道" @update:model-value="q = $event" @submit="load(1)" />
        <button type="button" class="icon-button" title="新建渠道" aria-label="新建渠道" :disabled="blocked || !definitions.length" @click="openChooser"><Plus :size="20" aria-hidden="true" /><span class="sr-only">新建渠道</span></button>
        <button type="button" class="icon-button" title="刷新通知" aria-label="刷新通知" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <Teleport to="body">
      <div v-if="testToast" class="notify-test-toast" :class="testToast.kind" role="status" aria-live="polite">{{ testToast.text }}</div>
    </Teleport>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="actionError" class="error body-6" role="alert">{{ actionError }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p></ToastStack>

      <div v-if="pending && !writing && uncertain.has(pending.status ?? 'unknown')" class="original-request body-6"><p>上次通知操作结果尚未确认，请不要重复操作</p><OperationPanel compact :request-id="pending.request_id" @reference-change="sync" /></div>

    <button v-if="storageError" type="button" class="button-sm" @click="sync">刷新操作记录</button>
    <div v-if="chooser" class="notify-overlay" @click.self="closeChooser">
      <section class="notify-dialog notify-type-dialog" role="dialog" aria-modal="true" aria-labelledby="notify-type-title">
        <header class="notify-dialog-heading">
          <div><p class="notify-dialog-kicker">新建渠道</p><h2 id="notify-type-title" class="title-2">选择渠道类型</h2></div>
          <button class="icon-button" type="button" aria-label="关闭渠道类型选择" title="关闭" :disabled="writing" @click="closeChooser">×</button>
        </header>
        <div class="notify-dialog-body">
          <p class="body-6">不同渠道的配置项不同。选择渠道类型后，下一步填写该渠道的专属配置。</p>
          <div class="notify-type-grid">
            <button v-for="d in definitions.filter(item => item.id !== 'bot')" :key="d.id" type="button" class="notify-type-option" :data-channel-type="d.id" :disabled="blocked" @click="chooseType(d.id)">
              <strong class="title-3">{{ d.name }}</strong>
              <span class="caption-2">{{ d.fields.length ? `${d.fields.length} 项配置` : '选择后填写配置' }}</span>
            </button>
          </div>
        </div>
      </section>
    </div>

    <div v-if="editor" class="notify-overlay" @click.self="cancel">
      <section class="notify-dialog notify-editor-dialog" role="dialog" aria-modal="true" aria-labelledby="notify-editor-title">
        <header class="notify-dialog-heading">
          <div><p class="notify-dialog-kicker">{{ editing ? '编辑渠道' : '新建渠道' }}</p><h2 id="notify-editor-title" class="title-2">{{ typeName }}</h2><p class="caption-2">渠道类型已固定，不能在这里切换。</p></div>
          <button class="icon-button" type="button" aria-label="关闭渠道编辑" title="关闭" :disabled="writing" @click="cancel">×</button>
        </header>
        <form class="notify-editor" @submit.prevent="save(editing ? 'update' : 'create')">
          <div class="notify-dialog-body">
            <fieldset :disabled="blocked">
              <div class="field"><label for="notify-name">名称</label><input id="notify-name" v-model="form.name" required autocomplete="off" /></div>
              <div v-if="form.channel === 'bot'" class="bot-target">
                <div class="section-heading"><h3 class="title-3">机器人通知</h3><button type="button" class="icon-button" title="重新加载机器人绑定" aria-label="重新加载机器人绑定" :disabled="targetLoading" @click="loadTargets"><RefreshCw aria-hidden="true" /></button></div>
                <p v-if="targetLoading" class="body-6" role="status">正在加载身份绑定</p><p v-if="targetError" class="error body-6" role="alert">{{ targetError }}</p>
                <div class="fields"><div class="field"><label for="notify-BOT_KIND">机器人类型</label><select id="notify-BOT_KIND" v-model="values.BOT_KIND" :disabled="targetLoading" @change="selectTargetBot"><option value="">选择机器人</option><option v-for="kind in ['telegram', 'qq', 'onebot-v11']" :key="kind" :value="kind">{{ botNames[kind] }}</option></select></div><div class="field"><label for="notify-BOT_BINDING_ID">身份绑定</label><select id="notify-BOT_BINDING_ID" v-model="values.BOT_BINDING_ID" :disabled="targetLoading || !targetBot?.enabled" @change="bindTargetRevision"><option value="">选择绑定</option><option v-if="values.BOT_BINDING_ID && !targetBinding" :value="values.BOT_BINDING_ID">原来的身份绑定已不可用</option><option v-for="binding in targetBot?.bindings ?? []" :key="binding.id" :value="binding.id">{{ binding.chat_id }} · {{ binding.user_id }}</option></select></div></div>
                <div class="actions body-6"><span>{{ targetBot ? `${targetBot.enabled ? '机器人已启用' : '机器人已停用'}${values.BOT_BINDING_ID ? ' · 已选择身份绑定' : ''}` : '未选择机器人' }}</span><button type="button" class="icon-button" title="绑定当前机器人配置" aria-label="绑定当前机器人配置" :disabled="targetLoading || !targetBot?.enabled || !targetBinding" @click="bindTargetRevision"><RefreshCw aria-hidden="true" /></button><RouterLink v-if="!onboarding" to="/bots">管理机器人绑定</RouterLink></div>
                <p v-if="!targetLoading && values.BOT_KIND && !targetValid" class="error body-6">目标不可用或配置不匹配</p>
              </div>
              <template v-for="field in form.channel === 'bot' ? [] : fields" :key="`${editing?.id ?? 'new'}:${form.channel}:${field.key}`">
                <SecretPatchField
                  v-if="field.sensitive"
                  :id="`notify-${field.key}`"
                  v-model="values[field.key]"
                  v-model:mode="modes[field.key]"
                  :label="`${field.label}${editing?.secret_set[field.key] ? '（已设置）' : '（未设置）'}`"
                  :existing="Boolean(editing?.secret_set[field.key])"
                  :multiline="field.multiline"
                  :disabled="blocked"
                  :required="sensitiveRequired(form.channel, field.key)"
                  :allow-empty="!sensitiveRequired(form.channel, field.key)"
                  :empty-label="/(PASSWORD|PASS|TOKEN|KEY|SECRET|COOKIE|AUTH)/i.test(field.key) ? '无密码' : '不设置'"
                />
                <div v-else class="field">
                  <label :for="`notify-${field.key}`">{{ field.label }}</label>
                  <textarea v-if="field.multiline" :id="`notify-${field.key}`" v-model="values[field.key]" rows="4" autocomplete="off" spellcheck="false" />
                  <label v-else-if="field.kind === 'boolean'" class="checkbox-field body-6"><input :id="`notify-${field.key}`" type="checkbox" :checked="values[field.key] === 'true'" @change="values[field.key] = ($event.target as HTMLInputElement).checked ? 'true' : 'false'" /><span>启用 SSL</span></label>
                  <select v-else-if="field.options.length" :id="`notify-${field.key}`" v-model="values[field.key]"><option value="">默认</option><option v-for="option in field.options" :key="option" :value="option">{{ option }}</option></select>
                  <input v-else :id="`notify-${field.key}`" v-model="values[field.key]" :type="field.kind === 'integer' ? 'number' : 'text'" :min="field.kind === 'integer' ? 0 : undefined" autocomplete="off" />
                </div>
              </template>
              <div class="fields"><label class="checkbox-field body-6"><input v-model="form.enabled" type="checkbox" /><span>启用渠道</span></label><div class="field"><label for="notify-log-mode">日志模式</label><select id="notify-log-mode" v-model="form.log_mode"><option value="full">完整</option><option value="trimmed">精简</option></select></div></div>
              <ProxyScopeSelect v-if="supportsProxy" v-model="proxyId" scope="notify" label="连接代理" hint="仅用于这个通知渠道；不设置时直连。选择 http/socks5 类型代理，保存渠道后生效。" />
            </fieldset>
          </div>
          <footer class="notify-dialog-footer">
            <button type="button" class="button-sm" :disabled="writing" @click="cancel">取消</button>
            <button type="submit" class="primary-button button-sm" :disabled="blocked"><Save :size="18" aria-hidden="true" />保存渠道</button>
          </footer>
        </form>
      </section>
    </div>
    <p v-if="loading && !channels" class="body-6" role="status">正在加载通知</p>
    <ul v-if="channels" class="channel-list"><li v-for="channel in channels.items" :key="channel.id"><div class="row-info"><h2 class="title-3">{{ channel.name }}</h2><p class="body-6">{{ notificationChannelLabel(channel.channel) }} · {{ channel.enabled ? '启用' : '停用' }} · {{ channel.task_count }} 项任务{{ channel.auth_bound ? ' · 登录验证渠道' : '' }}</p><p v-if="channel.channel === 'bot'" class="body-6">机器人：{{ botNames[channel.fields.BOT_KIND ?? ''] }}</p></div><div class="actions"><label class="checkbox-field body-6"><input type="checkbox" :checked="defaults?.ids.includes(channel.id)" :disabled="blocked || !defaults || channel.auth_bound || !channel.enabled && !channel.default" @change="changeDefault(channel, ($event.target as HTMLInputElement).checked)" /><span>默认</span></label><button type="button" class="icon-button" :title="isValidating(channel.id) ? `正在校验 ${channel.name}` : `校验 ${channel.name}`" :aria-label="`校验 ${channel.name}`" :disabled="blocked || channel.auth_bound || isValidating(channel.id)" @click="validate(channel)"><ShieldCheck aria-hidden="true" /></button><button type="button" class="icon-button test-send-btn" :class="{ 'is-testing': isTesting(channel.id) }" :title="isTesting(channel.id) ? `正在测试 ${channel.name}` : `测试 ${channel.name}`" :aria-label="`测试 ${channel.name}`" :disabled="blocked || channel.auth_bound || !channel.enabled || isTesting(channel.id)" @click="test(channel)"><Send :class="{ 'pulse-sending': isTesting(channel.id) }" aria-hidden="true" /></button><button type="button" class="icon-button" :title="`编辑 ${channel.name}`" :aria-label="`编辑 ${channel.name}`" :disabled="blocked || channel.auth_bound" @click="begin(channel)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="`删除 ${channel.name}`" :aria-label="`删除 ${channel.name}`" :disabled="blocked || channel.auth_bound || channel.task_count > 0 || channel.default" @click="deleting = channel"><Trash2 aria-hidden="true" /></button></div></li></ul>
    <section v-if="validation" class="validation-result body-6" role="status" aria-live="polite"><p v-if="validation.result.valid">离线校验通过：字段与格式完整，未发送任何消息。</p><template v-else><p>离线校验发现问题（未发送任何消息）：</p><ul><li v-for="(issue, index) in validation.result.issues" :key="index"><code v-if="issue.field" class="mono">{{ issue.field }}</code> {{ issue.message }}</li></ul></template><button type="button" class="button-sm" @click="validation = null">关闭</button></section>
    <p v-if="channels && !channels.total" class="body-6">暂无符合条件的渠道</p>
    <div v-if="channels" class="pagination body-6"><span>共 {{ channels.total }} 项，第 {{ page }} / {{ pages }} 页</span><button type="button" class="icon-button" title="上一页渠道" aria-label="上一页渠道" :disabled="loading || writing || page <= 1" @click="load(page - 1)"><ChevronLeft aria-hidden="true" /></button><button type="button" class="icon-button" title="下一页渠道" aria-label="下一页渠道" :disabled="loading || writing || page >= pages" @click="load(page + 1)"><ChevronRight aria-hidden="true" /></button></div>
    </div>
    <section v-show="(props.show ?? 'channels') === 'deliveries'" class="delivery-history" aria-labelledby="delivery-title">
      <div class="section-heading"><div><h2 id="delivery-title" class="heading-6">发送记录</h2><p class="caption-2">查看每条通知消息的发送结果、触发原因和失败详情。</p></div></div>
      <nav class="page-tabs" role="tablist" aria-label="记录类型">
        <button type="button" role="tab" :aria-selected="recordTab === 'notifications'" @click="selectRecordTab('notifications')">渠道通知</button>
        <button type="button" role="tab" :aria-selected="recordTab === 'bot-notifications'" @click="selectRecordTab('bot-notifications')">机器人通知</button>
        <button type="button" role="tab" :aria-selected="recordTab === 'commands'" @click="selectRecordTab('commands')">指令响应</button>
      </nav>
      <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
      <template v-if="recordTab !== 'commands'">
        <p v-if="deliveries?.pending_count" class="body-6" role="status">{{ deliveries.pending_count }} 条通知待确认</p>
        <p v-if="loading" class="body-6" role="status">正在加载发送记录</p>
        <template v-else-if="deliveries">
          <ul v-if="recordPageItems.length" class="channel-list">
            <li v-for="delivery in recordPageItems" :key="delivery.job.id" class="delivery-card">
              <button type="button" class="icon-button card-top-right" :title="`查看发送记录 ${delivery.job.id}`" :aria-label="`查看发送记录 ${delivery.job.id}`" :disabled="loading || writing" @click="inspect(delivery)"><Eye :size="17" aria-hidden="true" /></button>
              <div class="row-info">
                <h3 class="title-3">{{ delivery.snapshot.name }}</h3>
                <p class="body-6">{{ labels[delivery.job.status] ?? delivery.job.status }} · {{ notificationChannelLabel(delivery.snapshot.channel) }}</p>
                <p v-if="delivery.system_event" class="body-6">{{ systemEventLabel(delivery.system_event) }}</p>
                <p v-else-if="delivery.script" class="body-6">脚本主动通知 · 来自任务运行</p>
                <p class="body-6">{{ codes[delivery.job.code] ?? delivery.job.code }}</p>
              </div>
            </li>
          </ul>
          <p v-else class="body-6">{{ recordTab === 'notifications' ? '暂无渠道通知发送记录' : '暂无机器人通知发送记录' }}</p>
          <p v-if="deliveries.total > deliveries.items.length" class="caption-2">仅显示最近 {{ deliveries.items.length }} 条记录；当前分类共 {{ currentRecordTotal }} 条。</p>
          <div class="pagination body-6">
            <span>共 {{ currentRecordTotal }} 条，第 {{ recordPage }} / {{ recordPages }} 页</span>
            <button type="button" class="icon-button" title="上一页记录" aria-label="上一页记录" :disabled="loading || writing || recordPage <= 1" @click="recordPage--"><ChevronLeft aria-hidden="true" /></button>
            <button type="button" class="icon-button" title="下一页记录" aria-label="下一页记录" :disabled="loading || writing || recordPage >= recordPages" @click="recordPage++"><ChevronRight aria-hidden="true" /></button>
          </div>

          <button v-if="onboarding && selected?.job.kind === 'notifications.test' && selected.job.status === 'succeeded'" type="button" class="button-sm" :disabled="blocked" @click="configure"><Save aria-hidden="true" />确认通知配置并继续</button>
        </template>
      </template>
      <template v-else>
        <p v-if="commandLoading" class="body-6" role="status">正在加载指令响应记录</p>
        <p v-else-if="commandError" class="error body-6" role="alert">{{ commandError }}</p>
        <template v-else-if="commandJobs">
          <ul v-if="commandPageItems.length" class="channel-list">
            <li v-for="job in commandPageItems" :key="job.id">
              <div class="row-info">
                <h3 class="title-3">{{ commandKindLabel(job.kind) }}</h3>
                <p class="body-6">{{ commandLabels[job.status] ?? job.status }} · {{ formatTime(job.created_at) }}</p>
                <p v-if="job.code" class="body-6">{{ codes[job.code] ?? job.code }}</p>
                <p class="body-6 mono">{{ job.id }}</p>
              </div>
            </li>
          </ul>
          <p v-else class="body-6">暂无指令响应记录</p>
          <div v-if="commandPageItems.length" class="pagination body-6">
            <span>共 {{ currentRecordTotal }} 条，第 {{ recordPage }} / {{ recordPages }} 页</span>
            <button type="button" class="icon-button" title="上一页指令响应" aria-label="上一页指令响应" :disabled="commandLoading || recordPage <= 1" @click="recordPage--"><ChevronLeft aria-hidden="true" /></button>
            <button type="button" class="icon-button" title="下一页指令响应" aria-label="下一页指令响应" :disabled="commandLoading || recordPage >= recordPages" @click="recordPage++"><ChevronRight aria-hidden="true" /></button>
          </div>
        </template>
      </template>
    </section>
    <div v-if="selected" class="delivery-detail-overlay" @click.self="selected = null">
      <section class="delivery-detail notify-dialog body-6" role="dialog" aria-modal="true" aria-label="发送详情">
        <header class="notify-dialog-heading">
          <div><h3 class="title-2">{{ selected.snapshot.name }} · {{ labels[selected.job.status] }}</h3><p class="caption-2">{{ notificationChannelLabel(selected.snapshot.channel) }} · {{ formatTime(selected.job.created_at) }}</p></div>
          <button type="button" class="icon-button" aria-label="关闭发送详情" title="关闭" @click="selected = null">×</button>
        </header>
        <div class="notify-dialog-body">
          <p class="mono caption-2">任务编号：{{ selected.job.id }}</p>
          <p v-if="selected.script"><strong>脚本主动通知 · 关联运行：</strong><RouterLink :to="`/runs/${selected.script.run_id}`">{{ selected.script.run_id }}</RouterLink></p>
          <p v-else-if="selected.event"><strong>关联运行：</strong><RouterLink :to="`/runs/${selected.event.run_id}`">{{ selected.event.run_id }}</RouterLink> · {{ selected.event.status }} · 重试 {{ selected.event.retry_attempt }}</p>
          <p v-else-if="selected.system_event"><strong>触发来源：</strong>{{ systemEventLabel(selected.system_event) }}</p>
          <p v-else><strong>发送类型：</strong>手动测试发送</p>
          <p v-if="selected.job.code && codes[selected.job.code]"><strong>结果说明：</strong>{{ codes[selected.job.code] }}</p>
          <p v-if="selected.retry_of" class="mono caption-2">上次发送编号：{{ selected.retry_of }}</p>
        </div>
        <footer class="notify-dialog-footer">
          <button type="button" class="icon-button" title="刷新记录" aria-label="刷新记录" :disabled="loading || writing" @click="inspect(selected)"><RefreshCw aria-hidden="true" /></button>
          <button v-if="['failed', 'unknown', 'cancelled'].includes(selected.job.status)" type="button" class="button-sm" :disabled="loading || writing || Boolean(storageError)" @click="retryFromDetail"><Send aria-hidden="true" />重新发送</button>
          <button v-if="onboarding && selected?.job.kind === 'notifications.test' && selected.job.status === 'succeeded'" type="button" class="button-sm primary-button" :disabled="blocked" @click="configure">确认通知配置并继续</button>
          <button type="button" class="button-sm" @click="selected = null">关闭</button>
        </footer>
      </section>
    </div>
    <ConfirmDialog v-if="deleting" title="删除通知渠道" :target="deleting.name" :version="String(deleting.revision)" confirm-label="确认删除" :disabled="blocked" @cancel="deleting = null" @confirm="save('delete')" />
    <ConfirmDialog v-if="retry" title="重新发送通知" :target="retry.delivery.job.id" :version="retry.delivery.job.version" confirm-label="确认重新发送" :disabled="loading || writing || Boolean(storageError)" @cancel="retry = null" @confirm="confirmRetry"><p class="body-6">{{ retry.channel.name }}</p><p v-if="retry.delivery.job.status === 'unknown'" class="body-6">上次发送结果未确认，再次发送可能会重复送达。</p></ConfirmDialog>
  </section>
</template>

<style scoped>
.validation-result { display: grid; gap: 8px; margin: 12px 0; padding: 12px 14px; border: 1px solid var(--line); border-radius: 10px; background: #fafbfe; }
.validation-result p { margin: 0; }
.validation-result ul { margin: 0; padding-left: 20px; }
.notifications-page, fieldset { min-width: 0; }
.test-send-btn.is-testing { color: var(--muted) !important; background: #f1f3f8 !important; cursor: wait; }
.pulse-sending { animation: fls-test-pulse 1s ease-in-out infinite; }
@keyframes fls-test-pulse { 0%, 100% { opacity: .45; } 50% { opacity: 1; } }
.notify-test-toast { position: fixed; z-index: 30; top: 80px; right: 24px; max-width: min(360px, calc(100vw - 32px)); padding: 11px 16px; border-radius: 12px; font-size: 14px; font-weight: 600; box-shadow: 0 14px 32px -10px rgba(15, 23, 42, .22); animation: fls-toast-in .2s ease; }
.notify-test-toast.success { background: #eefcf6; border: 1px solid #9fe4cd; color: #086b53; }
.notify-test-toast.error { background: #fff2f4; border: 1px solid #f3b8c2; color: #a6263b; }
@keyframes fls-toast-in { from { opacity: 0; transform: translateY(-8px); } to { opacity: 1; transform: translateY(0); } }
@media (max-width: 560px) { .notify-test-toast { top: 70px; right: 16px; left: 16px; max-width: none; } }
.notify-channel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-bottom: 12px; }
.notify-channel-heading h2 { margin: 0; }
.toolbar, .actions, .pagination { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.toolbar { align-items: flex-end; margin-bottom: 24px; }
.toolbar-side { display: grid; align-content: end; justify-items: center; gap: 6px; flex: 0 0 auto; }
.toolbar .field { flex: 1; max-width: 480px; min-width: 120px; margin: 0; }
.fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.notify-overlay { position: fixed; inset: 0; z-index: 70; display: grid; place-items: center; padding: 16px; overflow-y: auto; overscroll-behavior: contain; background: rgba(24, 32, 45, .35); }
.notify-dialog { display: grid; grid-template-rows: auto minmax(0, 1fr); width: min(100%, 680px); max-height: calc(100dvh - 32px); overflow: hidden; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 20px 50px -12px rgba(24, 32, 45, .32); }
.notify-type-dialog { width: min(100%, 720px); }
.notify-dialog-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.notify-dialog-heading p { margin: 2px 0 0; color: var(--muted); }
.notify-dialog-kicker { margin: 0 !important; color: var(--muted); font-size: 11px; line-height: 16px; font-weight: 600; }
.notify-dialog-body { display: grid; align-content: start; gap: 12px; min-height: 0; padding: 14px 16px; overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; }
.notify-editor { display: grid; grid-template-rows: minmax(0, 1fr) auto; min-height: 0; border: 0; margin: 0; padding: 0; }
.notify-editor fieldset { min-width: 0; }
.notify-dialog-footer { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 10px; padding: 12px 16px; border-top: 1px solid var(--line); background: var(--surface); }
.notify-type-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.notify-type-option { display: grid; grid-template-columns: minmax(0, 1fr); justify-content: stretch; justify-items: flex-start; gap: 4px; min-height: 64px; padding: 12px 14px; text-align: left; border: 1px solid var(--line); border-radius: 10px; background: #fff; box-shadow: none; }
.notify-type-option:hover:not(:disabled) { background: var(--primary-wash); border-color: #c5cafa; }
.notify-type-option strong { color: var(--ink); }
.notify-type-option span { color: var(--muted); }
.bot-target { min-width: 0; margin-bottom: 0; }
.bot-target { min-width: 0; margin-bottom: 16px; }
.bot-target .actions span { overflow-wrap: anywhere; }
.section-heading { flex-wrap: wrap; gap: 8px; }
fieldset { border: 0; padding: 0; margin: 0; }
.notify-dialog .checkbox-field { margin-bottom: 0; }
.channel-list { padding: 0; margin: 0; list-style: none; }
.channel-list > li { position: relative; display: flex; align-items: center; gap: 16px; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.delivery-card { padding-right: 44px !important; }
.card-top-right { position: absolute; top: 12px; right: 6px; width: 34px; min-width: 34px; height: 34px; }
.error-text { color: #b91c1c; }
.delivery-detail-overlay { position: fixed; inset: 0; z-index: 180; display: grid; place-items: center; padding: 16px; background: rgba(24, 32, 45, .42); }
.delivery-detail.notify-dialog { position: relative; width: min(100%, 480px); margin: 0; max-height: calc(100dvh - 32px); }
.row-info { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.row-info p { margin: 8px 0 0; }
.pagination { margin-top: 16px; }
.original-request, .delivery-detail { overflow-wrap: anywhere; }
.delivery-history { margin-top: 0; padding-top: 0; border-top: 0; }

.delivery-detail .actions { margin-bottom: 16px; }
@media (max-width: 760px) { .fields, .notify-type-grid { grid-template-columns: minmax(0, 1fr); gap: 0; } .notify-type-grid { gap: 10px; } .channel-list > li { flex-wrap: wrap; } .channel-list .row-info { flex-basis: 100%; } .notify-dialog-heading { padding: 12px 14px; } .notify-dialog-body { padding: 12px 14px; } .notify-dialog-footer { padding: 10px 14px; } }
</style>
