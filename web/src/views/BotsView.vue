<script setup lang="ts">
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { Bell, Bot, CheckCircle2, Copy, KeyRound, RefreshCw, Save, Send, Sparkles, Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { createBotBinding, deleteBotBinding, listBots, recoverBot, testBot, validBotIdentity, validOneBotIdentity, validQQIdentity, writeOneBot, writeQQ, writeTelegram, type AvailableBot, type BotBinding, type BotInput, type BotState } from '../bots'
import { fetchLLMModels, readLLM, writeLLM, type LLMSettings } from '../bot-llm'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import { isObject, type Job, type Operation } from '../models'
import { isBotConfiguration, type BotConfiguration } from '../onboarding'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import SecretPatchField from '../components/SecretPatchField.vue'
import ToastStack from '../components/ToastStack.vue'
import ProxyScopeSelect from '../components/ProxyScopeSelect.vue'

const props = defineProps<{ onboarding?: boolean; disabled?: boolean; configurationAvailable?: boolean; embedded?: boolean }>()
const emit = defineEmits<{ busyChange: [busy: boolean]; configure: [configuration: BotConfiguration] }>()
const session = useSessionStore()
const bots = ref<BotState[]>([]), pending = ref<StoredReference | null>(null)
const selected = ref<AvailableBot>('telegram'), switching = ref<AvailableBot | null>(null)
const current = computed(() => bots.value.find(b => b.kind === selected.value))
const names = { telegram: 'Telegram', qq: 'QQ 官方机器人', 'onebot-v11': 'OneBot v11' }
const loading = ref(false), writing = ref(false), error = ref(''), storageError = ref(''), dirty = ref(false)
const uiSpin = useOperationSpin(loading)
const form = reactive({ enabled: false, api_base: 'https://api.telegram.org', app_id: '', sandbox: false, self_id: '', sources: '', users: '', chats: '', admins: '', mode: 'keep' as BotInput['bot_token']['mode'], token: '' })
const llm = ref<LLMSettings | null>(null), llmModels = ref<string[]>([]), llmLoading = ref(false), llmWriting = ref(false), llmError = ref('')
const llmOpen = ref(false)
const personaLength = computed(() => llmForm.persona.length)
const bindingOpen = ref(false)
const llmForm = reactive({ base_url: '', model: '', mode: 'keep' as BotInput['bot_token']['mode'], key: '', persona: '' })
const secretLabel = computed(() => selected.value === 'qq' ? 'Client Secret' : selected.value === 'onebot-v11' ? '接入 Token' : '机器人 Token')
const endpoint = `${window.location.origin.replace(/^http/, 'ws')}/ws`
const user = ref(''), chat = ref(''), bindingCode = ref(''), expiry = ref(''), deleting = ref<BotBinding | null>(null), testJob = ref<Job | null>(null)
const uncertain = new Set(['pending', 'prepared', 'unknown', 'not_found'])
const bindingChats = computed(() => current.value?.allowed_chats.filter(c => selected.value === 'qq' ? (user.value.startsWith('group:') ? c.startsWith('group:') : c === user.value) : selected.value !== 'onebot-v11' || c.startsWith('group:') || c === `private:${user.value}`) ?? [])
watch(user, () => { if (!bindingChats.value.includes(chat.value)) chat.value = bindingChats.value[0] ?? '' })
const blocked = computed(() => props.disabled || !session.authenticated || loading.value || writing.value || !current.value || Boolean(storageError.value) || Boolean(pending.value && uncertain.has(pending.value.status ?? 'unknown')))
const llmBlocked = computed(() => props.disabled || !session.authenticated || llmLoading.value || llmWriting.value || Boolean(pending.value && uncertain.has(pending.value.status ?? 'unknown')))
const confirmationBinding = ref('')
watch(current, bot => {
  if (!bot?.bindings.some(binding => binding.id === confirmationBinding.value)) confirmationBinding.value = ''
})
const configuration = computed<BotConfiguration | null>(() => {
  const bot = current.value, job = testJob.value
  if (blocked.value || dirty.value || !bot?.enabled || !bot.configured || !bot.bindings.some(binding => binding.id === confirmationBinding.value)
    || !job || job.status !== 'succeeded' || job.code || job.cancel_requested || job.kind !== `bots.${bot.kind}.test` || job.resource_type !== 'bot_test' || job.resource_id !== bot.kind
    || !isObject(job.result) || job.result.kind !== bot.kind || job.result.revision !== bot.revision || job.result.tested !== true
    || bot.kind === 'onebot-v11' && job.result.self_id !== bot.self_id) return null
  const evidence = { kind: bot.kind, bot_revision: bot.revision, binding_id: confirmationBinding.value, test_id: job.id, test_version: job.version }
  return isBotConfiguration(evidence) ? evidence : null
})
function confirmConfiguration() {
  if (props.onboarding && props.configurationAvailable && configuration.value) emit('configure', configuration.value)
}
const runtime: Record<string, string> = { disabled: '停用', stopped: '未运行', connecting: '连接中', running: '运行中', reconnecting: '重连中', failed: '失败', unavailable: '待开发' }
const jobLabels: Record<string, string> = { queued: '排队中', running: '检测中', succeeded: '身份已确认', failed: '失败', cancelled: '已取消', unknown: '结果未知' }
const codes: Record<string, string> = { bot_unauthorized: 'Token 或密钥无效', bot_forbidden: '连接被拒绝', bot_consumer_conflict: '已有其他程序在接收消息', bot_connection_unavailable: '连接不可用', bot_rate_limited: '请求过于频繁', bot_command_pending: '命令保存失败', bot_changed: '配置已更新', bot_stopped: '已停止接收消息', bot_not_connected: '未连接', bot_identity_mismatch: '机器人身份不匹配', invalid_configuration: '配置无效' }
let generation = 0, disposed = false, controller: AbortController | null = null
let llmGeneration = 0, llmController: AbortController | null = null
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
const same = (s: NonNullable<ReturnType<typeof scope>>, epoch: number) => !disposed && generation === epoch && session.instanceId === s.instance && session.session === s.session
const llmSame = (s: NonNullable<ReturnType<typeof scope>>, epoch: number) => !disposed && llmGeneration === epoch && session.instanceId === s.instance && session.session === s.session
const message = (cause: unknown) => cause instanceof Error ? cause.message : '无法确认机器人操作是否完成，请查看操作记录。'
watch(() => loading.value || writing.value, busy => emit('busyChange', busy), { immediate: true, flush: 'sync' })
function sync() {
  const s = scope()
  if (!s) { pending.value = null; return }
  try {
    const refs = listReferences(s.instance, s.session.subject).filter(r => r.target?.startsWith('bots.'))
    pending.value = refs.filter(r => uncertain.has(r.status ?? 'unknown')).at(-1) ?? refs.find(r => r.request_id === pending.value?.request_id) ?? refs.at(-1) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function fill() {
  if (!current.value) return
  Object.assign(form, { enabled: current.value.enabled, api_base: current.value.api_base, app_id: current.value.app_id ?? '', sandbox: current.value.sandbox ?? false, self_id: current.value.self_id ?? '', sources: current.value.allowed_sources?.join('\n') ?? '', users: current.value.allowed_users.join('\n'), chats: current.value.allowed_chats.join('\n'), admins: (current.value.admin_users ?? []).join('\n'), mode: 'keep', token: '' })
  user.value = current.value.allowed_users[0] ?? ''; chat.value = bindingChats.value[0] ?? ''; dirty.value = false
}
function fillLLM() {
  if (!llm.value) return
  Object.assign(llmForm, { base_url: llm.value.base_url, model: llm.value.model, mode: 'keep', key: '', persona: llm.value.persona || '' })
}
async function loadLLM(preserveError = false) {
  if (props.onboarding || llmWriting.value) return
  llmController?.abort(); const epoch = ++llmGeneration, s = scope()
  if (!s || !session.authenticated) return
  llmController = new AbortController(); llmLoading.value = true; if (!preserveError) llmError.value = ''
  try {
    const result = await readLLM(llmController.signal)
    if (!llmSame(s, epoch)) return
    llm.value = result; fillLLM()
  } catch (cause) { if (epoch === llmGeneration) llmError.value = message(cause) }
  finally { if (epoch === llmGeneration) llmLoading.value = false }
}
async function pullModels() {
  if (llmBlocked.value || !llmForm.base_url.trim()) { llmError.value = '请先填写 API 地址。'; return }
  const s = scope(); if (!s || !session.authenticated) return
  llmController?.abort(); const epoch = ++llmGeneration; llmController = new AbortController(); llmLoading.value = true; llmError.value = ''
  try {
    const models = await fetchLLMModels(llmForm.base_url, llmForm.mode === 'replace' ? llmForm.key : '', newRequestRef(), llmController.signal)
    if (!llmSame(s, epoch)) return
    llmModels.value = models
    if (!llmForm.model && models.length === 1) llmForm.model = models[0]
    if (!models.length) llmError.value = '接口没有返回可用模型。'
  } catch (cause) { if (epoch === llmGeneration) llmError.value = message(cause) }
  finally { if (epoch === llmGeneration) llmLoading.value = false }
}
async function saveLLM() {
  if (llmBlocked.value || !llm.value) return
  const s = scope(); if (!s || !session.authenticated) return
  const reference = newRequestRef()
  llmWriting.value = true; llmError.value = ''
  try {
    const key = { mode: llmForm.mode, ...(llmForm.mode === 'replace' ? { value: llmForm.key } : {}) }
    const result = await writeLLM({ revision: llm.value.revision, base_url: llmForm.base_url, model: llmForm.model, api_key: key, persona: llmForm.persona }, reference)
    if (disposed || session.instanceId !== s.instance || session.session !== s.session) return
    llm.value = result; llmForm.base_url = result.base_url; llmForm.model = result.model; llmForm.key = ''; llmForm.mode = 'keep'
  } catch (cause) { llmError.value = message(cause) }
  finally { llmWriting.value = false; llmForm.key = '' }
}
function selectBot(kind: AvailableBot) {
  if (loading.value || writing.value || storageError.value || pending.value && uncertain.has(pending.value.status ?? 'unknown') || selected.value === kind) return
  if (dirty.value) { switching.value = kind; return }
  changeBot(kind)
}
function changeBot(kind: AvailableBot) {
  generation++; controller?.abort(); selected.value = kind; switching.value = null; bindingCode.value = ''; expiry.value = ''; testJob.value = null; deleting.value = null; confirmationBinding.value = ''; form.token = ''; bindingOpen.value = false; fill()
}
async function load(reset = false, preserveError = false) {
  if (writing.value) return
  controller?.abort(); const epoch = ++generation, s = scope()
  if (!s || !session.authenticated) return
  controller = new AbortController(); loading.value = true; if (!preserveError) error.value = ''
  try { const result = await listBots(controller.signal); if (!same(s, epoch)) return; bots.value = result; if (reset || !dirty.value) fill() }
  catch (cause) { if (same(s, epoch)) error.value = message(cause) }
  finally { if (same(s, epoch)) loading.value = false }
}
async function recover() {
  sync(); const reference = pending.value, s = scope()
  if (!reference || !s || !session.authenticated || loading.value || writing.value || storageError.value) return
  controller?.abort(); const epoch = ++generation; controller = new AbortController(); loading.value = true; error.value = ''
  try {
    const result = await recoverBot(reference, controller.signal)
    if (!same(s, epoch)) return
    updateReference(s.instance, s.session.subject, reference.request_id, { status: result.operation.state, operation_id: result.operation.id })
    pending.value = { ...reference, status: result.operation.state, operation_id: result.operation.id }; testJob.value = result.job
    if (result.operation.kind === 'bots.binding.create' && !bindingCode.value) error.value = '上次绑定操作已恢复，绑定码未保留。'
  } catch (cause) { if (same(s, epoch)) error.value = message(cause) }
  finally { if (same(s, epoch)) { loading.value = false; await load(false, true) } }
}
async function execute(target: string, send: (reference: StoredReference, signal: AbortSignal) => Promise<{ operation: Operation; job?: Job; code?: string }>) {
  sync(); const s = scope()
  if (!s || blocked.value) return
  const reference: StoredReference = { ...newRequestRef(), target, status: 'unknown' }
  try { saveReference(s.instance, s.session.subject, reference) } catch (cause) { storageError.value = message(cause); return }
  pending.value = reference; controller?.abort(); const epoch = ++generation; controller = new AbortController(); writing.value = true; error.value = ''; bindingCode.value = ''; expiry.value = ''
  try {
    const request = send(reference, controller.signal); form.token = ''
    const result = await request
    if (!same(s, epoch)) return
    updateReference(s.instance, s.session.subject, reference.request_id, { status: result.operation.state, operation_id: result.operation.id })
    pending.value = { ...reference, status: result.operation.state, operation_id: result.operation.id }; testJob.value = result.job ?? null
    bindingCode.value = result.code ?? ''; if (bindingCode.value && typeof result.operation.result === 'object' && result.operation.result !== null && 'expires_at' in result.operation.result) expiry.value = String(result.operation.result.expires_at)
    if (target.endsWith('.configure')) dirty.value = false
  } catch (cause) {
    if (!same(s, epoch)) return
    error.value = message(cause)
    if (cause instanceof ApiError && !['unknown', 'busy', 'unauthenticated'].includes(cause.kind)) {
      try { updateReference(s.instance, s.session.subject, reference.request_id, { status: 'rejected' }); pending.value = { ...reference, status: 'rejected' } }
      catch (storageCause) { storageError.value = message(storageCause) }
    }
  } finally { if (same(s, epoch)) { form.token = ''; writing.value = false; await load(false, true) } }
}
function parseIDs(value: string, users: boolean) {
  const result = value.trim() ? value.trim().split(/[\s,]+/) : []
  if (result.length > 100 || !result.every(id => selected.value === 'qq' ? validQQIdentity(id) : selected.value === 'onebot-v11' ? validOneBotIdentity(id, users) : validBotIdentity(id, users)) || new Set(result).size !== result.length) throw new ApiError('invalid_request')
  return result
}
async function save() {
  if (!current.value || blocked.value) return
  try {
    const secret = { mode: form.mode, ...(form.mode === 'replace' ? { value: form.token } : {}) }
    const common = { revision: current.value.revision, enabled: form.enabled, allowed_users: parseIDs(form.users, true), allowed_chats: parseIDs(form.chats, false), admin_users: parseIDs(form.admins, true) }
    if (selected.value === 'onebot-v11') {
      const sources = form.sources.trim().split(/[\s,]+/)
      if (!sources[0] || sources.length > 32 || new Set(sources).size !== sources.length) throw new ApiError('invalid_request')
      const input = { ...common, self_id: form.self_id, allowed_sources: sources, access_token: secret }
      await execute('bots.onebot-v11.configure', async (reference, signal) => ({ operation: await writeOneBot(input, reference, signal) }))
    } else if (selected.value === 'qq') {
      const input = { ...common, app_id: form.app_id, sandbox: form.sandbox, client_secret: secret }
      await execute('bots.qq.configure', async (reference, signal) => ({ operation: await writeQQ(input, reference, signal) }))
    } else {
      const input: BotInput = { ...common, api_base: form.api_base, bot_token: secret }
      await execute('bots.telegram.configure', async (reference, signal) => ({ operation: await writeTelegram(input, reference, signal) }))
    }
  } catch (cause) { error.value = message(cause) }
}
async function test() { if (current.value && !dirty.value) await execute(`bots.${selected.value}.test`, (reference, signal) => testBot(selected.value, current.value!.revision, reference, signal)) }
function toggleBlocked(bot: BotState): boolean {
  return props.disabled || !session.authenticated || loading.value || writing.value || Boolean(storageError.value)
    || Boolean(pending.value && uncertain.has(pending.value.status ?? 'unknown'))
    || !bot.available || dirty.value
}
function toggleTitle(bot: BotState): string {
  if (!bot.available) return '该机器人类型当前不可用'
  if (!bot.configured && !bot.enabled) return '保存 Token 或密钥后可启用'
  if (dirty.value) return '请先保存或放弃当前修改'
  if (loading.value || writing.value) return '正在处理，请稍候'
  return bot.enabled ? `点击停用 ${names[bot.kind]}` : `点击启用 ${names[bot.kind]}`
}
async function toggleEnabled(bot: BotState) {
  if (toggleBlocked(bot)) return
  if (!bot.configured) { error.value = `请先保存 ${names[bot.kind]} 的 Token 或密钥，再启用机器人。`; return }
  const token = { mode: 'keep' as const }
  const common = { revision: bot.revision, enabled: !bot.enabled, allowed_users: bot.allowed_users, allowed_chats: bot.allowed_chats, admin_users: bot.admin_users ?? [] }
  try {
    if (bot.kind === 'onebot-v11') {
      await execute('bots.onebot-v11.configure', async (reference, signal) => ({ operation: await writeOneBot({ ...common, self_id: bot.self_id ?? '', allowed_sources: bot.allowed_sources ?? [], access_token: token }, reference, signal) }))
    } else if (bot.kind === 'qq') {
      await execute('bots.qq.configure', async (reference, signal) => ({ operation: await writeQQ({ ...common, app_id: bot.app_id ?? '', sandbox: bot.sandbox ?? false, client_secret: token }, reference, signal) }))
    } else {
      await execute('bots.telegram.configure', async (reference, signal) => ({ operation: await writeTelegram({ ...common, api_base: bot.api_base, bot_token: token }, reference, signal) }))
    }
  } catch (cause) { error.value = message(cause) }
}

async function bind() { if (current.value && !dirty.value) await execute(`bots.${selected.value}.binding_create`, (reference, signal) => createBotBinding(current.value!.revision, user.value, chat.value, reference, signal, selected.value)) }
async function bindUnknown() { if (current.value && !dirty.value) await execute(`bots.${selected.value}.binding_create`, (reference, signal) => createBotBinding(current.value!.revision, '', '', reference, signal, selected.value)) }
async function revoke() {
  const binding = deleting.value; deleting.value = null
  if (current.value && binding) await execute(`bots.${selected.value}.binding_delete.${binding.id}`, async (reference, signal) => ({ operation: await deleteBotBinding(current.value!.revision, binding.id, reference, signal, selected.value) }))
}
async function copy() { try { await navigator.clipboard.writeText(`/bind ${bindingCode.value}`) } catch { error.value = '无法写入剪贴板。' } }
async function copyEndpoint() { try { await navigator.clipboard.writeText(endpoint) } catch { error.value = '无法写入剪贴板。' } }
watch(() => [session.instanceId, session.session] as const, () => {
  controller?.abort(); generation++; loading.value = false; writing.value = false; bots.value = []; bindingCode.value = ''; expiry.value = ''; form.token = ''; dirty.value = false; testJob.value = null; deleting.value = null; switching.value = null; confirmationBinding.value = ''; bindingOpen.value = false
  llmController?.abort(); llmGeneration++; llmLoading.value = false; llmWriting.value = false; llmError.value = ''; llm.value = null; llmModels.value = []; llmForm.key = ''; llmForm.mode = 'keep'; llmOpen.value = false
  sync(); const originalKind = pending.value?.target?.split('.')[1]; if (originalKind === 'telegram' || originalKind === 'qq' || originalKind === 'onebot-v11') selected.value = originalKind
  void (async () => { await load(true); if (pending.value) await recover(); if (!props.onboarding) await loadLLM() })()
}, { immediate: true })
onBeforeUnmount(() => { disposed = true; generation++; llmGeneration++; controller?.abort(); llmController?.abort(); form.token = ''; llmForm.key = ''; bindingCode.value = '' })
</script>

<template>
  <section class="bots-page" aria-labelledby="bots-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <component :is="onboarding || embedded ? 'h2' : 'h1'" id="bots-title" :class="embedded ? 'title-2' : 'heading-6'">机器人</component>
      <div class="heading-tools">
        <RouterLink v-if="!onboarding && !embedded" to="/notifications" class="icon-button" title="通知目标" aria-label="通知目标"><Bell :size="18" aria-hidden="true" /></RouterLink>
        <button v-if="!onboarding" type="button" class="icon-button llm-toggle" title="AI 对话" aria-label="AI 对话" :disabled="llmWriting" @click="llmOpen = true"><Sparkles :size="18" aria-hidden="true" /></button>
        <button type="button" class="icon-button" title="刷新机器人" aria-label="刷新机器人" :disabled="loading || writing" @click="load()"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <ul class="bot-platforms" role="tablist" aria-label="机器人类型">
      <li v-for="bot in bots" :key="bot.kind" :data-selected="selected === bot.kind" role="presentation">
        <button type="button" class="platform-tab" role="tab" :aria-selected="selected === bot.kind" :disabled="!bot.available || loading || writing || Boolean(storageError) || Boolean(pending && uncertain.has(pending.status ?? 'unknown'))" @click="selectBot(bot.kind)">
          <Bot :size="17" aria-hidden="true" /><span class="platform-name">{{ names[bot.kind] }}</span>
          <span class="platform-state">{{ bot.available ? runtime[bot.runtime_state] : '不可用' }}</span>
        </button>
        <button type="button" class="runtime-toggle" :class="{ on: bot.enabled }" :disabled="toggleBlocked(bot)" :title="toggleTitle(bot)" :aria-label="bot.enabled ? `停用 ${names[bot.kind]}` : `启用 ${names[bot.kind]}`" @click="toggleEnabled(bot)">
          {{ bot.available ? (bot.enabled ? '启用' : '停用') : runtime[bot.runtime_state] }}
        </button>
      </li>
    </ul>
    <p v-if="loading" class="body-6" role="status">正在加载机器人</p>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p></ToastStack>

      <div v-if="pending && uncertain.has(pending.status ?? 'unknown')" class="original body-6"><p>上次机器人操作结果尚未确认，请不要重复操作</p><button type="button" class="button-sm" :disabled="loading || writing || Boolean(storageError)" @click="recover"><RefreshCw aria-hidden="true" />刷新结果</button></div>

    <button v-if="storageError" type="button" class="button-sm" :disabled="writing" @click="sync">刷新操作记录</button>
    <form v-if="current" @submit.prevent="save" @input="dirty = true" @change="dirty = true">
      <fieldset :disabled="blocked">
        <div class="config-heading">
          <div>
            <h2 class="title-3">{{ names[selected] }}</h2>
            <p class="body-6">{{ runtime[current.runtime_state] }}<span v-if="current.code"> · {{ codes[current.code] ?? '连接异常' }}</span></p>
          </div>
          <button type="button" class="button-sm" @click="bindingOpen = true"><KeyRound aria-hidden="true" />身份绑定</button>
        </div>
        <div v-if="selected === 'telegram'" class="bot-proxy-config" @change.stop @click.stop>
          <ProxyScopeSelect modal scope="bots" label="机器人连接代理" hint="用于 Telegram 机器人与平台收发消息（选择 http/socks5 类型代理，切换后立即生效）" />
        </div>
        <label v-if="selected === 'qq'" class="checkbox-field body-6"><input id="bot-sandbox" v-model="form.sandbox" type="checkbox" /><span>沙箱环境</span></label>
        <div class="fields"><SecretPatchField :key="`bot-token-${selected}-${current.revision}-${current.token_set}`" id="bot-token" v-model="form.token" v-model:mode="form.mode" :label="`${secretLabel}${current.token_set ? '（已设置）' : '（未设置）'}`" :existing="current.token_set" :disabled="blocked" required :allow-empty="false" /><div v-if="selected === 'telegram'" class="field"><label for="bot-api-base">API 地址</label><input id="bot-api-base" v-model="form.api_base" type="url" required maxlength="2048" autocomplete="off" /></div><div v-else-if="selected === 'qq'" class="field"><label for="bot-app-id">App ID</label><input id="bot-app-id" v-model="form.app_id" inputmode="numeric" pattern="[1-9][0-9]{0,19}" maxlength="20" autocomplete="off" :required="form.enabled || form.mode === 'replace'" /></div><div v-else class="field"><label for="bot-self-id">机器人 ID</label><input id="bot-self-id" v-model="form.self_id" inputmode="numeric" pattern="[1-9][0-9]{0,18}" maxlength="19" autocomplete="off" :required="form.enabled || form.mode === 'replace'" /></div></div>
        <div v-if="selected === 'onebot-v11'" class="fields"><div class="field"><label for="bot-sources">允许的来源 IP 或网段</label><textarea id="bot-sources" v-model="form.sources" rows="4" spellcheck="false" required /></div><div class="field"><label for="bot-ws-endpoint">反向 WebSocket 地址</label><input id="bot-ws-endpoint" :value="endpoint" type="text" readonly /><button type="button" class="icon-button" title="复制接入地址" aria-label="复制接入地址" @click="copyEndpoint"><Copy aria-hidden="true" /></button></div></div>
        <div class="fields"><div class="field"><label for="bot-users">{{ selected === 'qq' ? '允许的用户 ID（c2c:/group:）' : '允许的用户 ID' }}</label><textarea id="bot-users" v-model="form.users" rows="4" spellcheck="false" /></div><div class="field"><label for="bot-chats">{{ selected === 'qq' ? '允许的群/会话 ID（c2c:/group:）' : selected === 'onebot-v11' ? '允许的群/会话 ID（private:/group:）' : '允许的聊天 ID（群组 / 频道）' }}</label><textarea id="bot-chats" v-model="form.chats" rows="4" spellcheck="false" /></div></div>
        <div class="field"><label for="bot-admins">管理员 ID</label><textarea id="bot-admins" v-model="form.admins" rows="3" spellcheck="false" placeholder="留空则允许所有已绑定用户" /><p class="caption-2">与允许的用户 ID 分开填写。Telegram / OneBot 使用数字用户 ID，QQ 使用 c2c:/group: 前缀；只有已绑定且是管理员的用户才能使用指令和 AI 对话，留空时所有已绑定用户可用。</p></div>
        <div class="actions"><button type="submit" class="button-sm"><Save aria-hidden="true" />保存配置</button><button type="button" class="button-sm" :disabled="dirty || !current.token_set" @click="test"><Send aria-hidden="true" />检测身份</button></div>
      </fieldset>
    </form>
    <Teleport to="body">
      <div v-if="bindingOpen && current" class="bot-overlay" @click.self="bindingOpen = false">
        <section class="bot-dialog" role="dialog" aria-modal="true" aria-labelledby="bot-bindings-title">
          <header class="bot-dialog-heading">
            <div>
              <h2 id="bot-bindings-title" class="title-2">身份绑定</h2>
              <p class="caption-2">{{ names[selected] }} · 允许用户 {{ current.allowed_users.length }} 个 · 允许会话 {{ current.allowed_chats.length }} 个</p>
            </div>
            <button class="icon-button" type="button" aria-label="关闭身份绑定" title="关闭身份绑定" @click="bindingOpen = false">×</button>
          </header>
          <div class="bot-dialog-body">
            <form @submit.prevent="bind"><fieldset :disabled="blocked || dirty || !current.enabled"><div class="fields"><div class="field"><label for="bot-bind-user">{{ selected === 'qq' ? '发送者' : '用户 ID' }}</label><select id="bot-bind-user" v-model="user" required><option v-for="id in current.allowed_users" :key="id" :value="id">{{ id }}</option></select></div><div class="field"><label for="bot-bind-chat">{{ selected === 'qq' ? '会话' : '聊天 ID' }}</label><select id="bot-bind-chat" v-model="chat" required><option v-for="id in bindingChats" :key="id" :value="id">{{ id }}</option></select></div></div><div class="actions"><button type="submit" class="button-sm"><KeyRound aria-hidden="true" />生成绑定码</button><button type="button" class="button-sm" @click="bindUnknown"><KeyRound aria-hidden="true" />不知道 ID？生成自动识别绑定码</button></div><p class="caption-2">使用自动识别绑定码不需要预先知道 ID。对方在私聊或群里发送 <code>/bind 绑定码</code> 后，系统会把实际用户和会话加入允许列表并完成绑定；绑定码只能使用一次。</p></fieldset></form>
            <div v-if="bindingCode" class="binding-code body-6"><code>/bind {{ bindingCode }}</code><button type="button" class="icon-button" title="复制绑定命令" aria-label="复制绑定命令" @click="copy"><Copy aria-hidden="true" /></button><p>有效期至 {{ expiry }}</p></div>
            <ul class="binding-list"><li v-for="binding in current.bindings" :key="binding.id"><span class="body-6">{{ binding.user_id }} · {{ binding.chat_id }}</span><button type="button" class="icon-button" :title="`撤销绑定 ${binding.user_id}`" :aria-label="`撤销绑定 ${binding.user_id}`" :disabled="blocked || dirty" @click="deleting = binding"><Trash2 aria-hidden="true" /></button></li></ul>
            <p v-if="!current.bindings.length" class="body-6">暂无身份绑定</p>
          </div>
        </section>
      </div>
    </Teleport>
    <Teleport to="body">
      <div v-if="llmOpen && !onboarding" class="bot-overlay" @click.self="llmOpen = false">
        <section class="bot-dialog llm-settings" role="dialog" aria-modal="true" aria-labelledby="bot-llm-title">
          <header class="bot-dialog-heading">
            <div>
              <div class="llm-heading-line"><h2 id="bot-llm-title" class="title-2">AI 对话</h2><span class="caption-2">{{ llm?.configured ? '已配置' : '未配置' }}</span></div>
              <p class="caption-2">三种机器人共用这一套配置。配置后，已绑定的管理员发送的消息如果不是指令，会交给 AI 处理。</p>
            </div>
            <button class="icon-button" type="button" aria-label="关闭 AI 对话" title="关闭 AI 对话" @click="llmOpen = false">×</button>
          </header>
          <div class="bot-dialog-body">
            <ToastStack><p v-if="llmError" class="error body-6" role="alert">{{ llmError }}</p></ToastStack>
            <form v-if="llm" @submit.prevent="saveLLM">
              <fieldset :disabled="llmBlocked">
                <div class="fields">
                  <div class="field"><label for="bot-llm-base">API 地址</label><input id="bot-llm-base" v-model="llmForm.base_url" type="text" maxlength="2048" placeholder="api.openai.com 或 https://api.openai.com/v1" autocomplete="off" spellcheck="false" /><p class="caption-2">填写服务地址或域名即可，系统会自动补全 /v1。</p></div>
                  <div class="field"><label for="bot-llm-model">模型名</label><input id="bot-llm-model" v-model="llmForm.model" type="text" maxlength="300" list="bot-llm-model-list" autocomplete="off" spellcheck="false" /><datalist id="bot-llm-model-list"><option v-for="model in llmModels" :key="model" :value="model" /></datalist><select v-if="llmModels.length" id="bot-llm-model-pick" v-model="llmForm.model" aria-label="从获取到的模型中选择"><option value="">选择模型</option><option v-for="model in llmModels" :key="model" :value="model">{{ model }}</option></select></div>
                  <SecretPatchField :key="`bot-llm-key-${llm.revision}-${llm.key_set}`" id="bot-llm-key" v-model="llmForm.key" v-model:mode="llmForm.mode" :label="`API 密钥${llm.key_set ? '（已设置）' : '（未设置）'}`" :existing="llm.key_set" :disabled="llmBlocked" required autocomplete="new-password" />
                </div>
                <div class="field persona-field">
                  <label for="bot-llm-persona">AI 说话人设（人格提示词）</label>
                  <textarea id="bot-llm-persona" v-model="llmForm.persona" class="persona-editor-box" rows="8" maxlength="4000" placeholder="例如：你是一个温柔、活泼、说话简短的猫娘助手，偶尔带一点撒娇语气，但执行任务和回答技术问题时依然准确清晰。" autocomplete="off" spellcheck="false" />
                  <div class="persona-meta caption-2"><span>用于设定 AI 说话时的性格、语气与身份风格（不影响工具调用的准确性）。</span><span>{{ personaLength }} / 4000 字</span></div>
                </div>
                <p class="caption-2">只有已绑定且是管理员的用户才能使用 AI 对话。支持 OpenAI 兼容的模型服务。</p>
                <div class="actions"><button type="submit" class="button-sm"><Save aria-hidden="true" />保存 AI 对话配置</button><button type="button" class="button-sm" :disabled="llmBlocked || !llmForm.base_url.trim()" @click="pullModels"><RefreshCw aria-hidden="true" />获取模型列表</button><button type="button" class="button-sm" :disabled="llmBlocked" @click="loadLLM()"><RefreshCw aria-hidden="true" />刷新配置</button></div>
              </fieldset>
            </form>
            <p v-else-if="llmLoading" class="body-6" role="status">正在加载 AI 对话配置</p>
            <p v-else class="body-6">无法加载 AI 对话配置，请点击“刷新配置”重试。</p>
          </div>
        </section>
      </div>
    </Teleport>
    <section v-if="testJob" class="test-result body-6" aria-labelledby="bot-test-title"><h2 id="bot-test-title" class="heading-6">身份检测</h2><p>{{ jobLabels[testJob.status] ?? testJob.status }}<span v-if="testJob.code"> · {{ codes[testJob.code] ?? '检测异常' }}</span></p><p class="mono">{{ testJob.id }}</p><button type="button" class="icon-button" title="刷新检测" aria-label="刷新检测" :disabled="loading || writing" @click="recover"><RefreshCw aria-hidden="true" /></button></section>
    <section v-if="onboarding && configurationAvailable && current" class="test-result" aria-labelledby="bot-confirm-title">
      <h2 id="bot-confirm-title" class="heading-6">确认机器人配置</h2>
      <div class="field"><label for="bot-confirm-binding">确认身份绑定</label><select id="bot-confirm-binding" v-model="confirmationBinding" :disabled="blocked || dirty"><option value="" disabled>请选择身份绑定</option><option v-for="binding in current.bindings" :key="binding.id" :value="binding.id">{{ binding.user_id }} · {{ binding.chat_id }}</option></select></div>
      <button type="button" class="button-sm" :disabled="!configuration" @click="confirmConfiguration"><CheckCircle2 aria-hidden="true" />确认配置并完成</button>
    </section>
    <ConfirmDialog v-if="deleting && current" title="撤销机器人身份" :target="`${deleting.user_id} · ${deleting.chat_id}`" :version="String(current.revision)" confirm-label="确认撤销" :disabled="blocked" @cancel="deleting = null" @confirm="revoke" />
    <ConfirmDialog v-if="switching" title="放弃未保存配置" :target="names[switching]" :version="String(current?.revision ?? '')" confirm-label="放弃修改并切换" @cancel="switching = null" @confirm="changeBot(switching!)" />
  </section>
</template>

<style scoped>
.bots-page, fieldset { min-width: 0; }
.bots-page > form {
  padding: 16px 18px;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: var(--surface);
  box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22);
}
.bots-page > form form {
  margin-top: 14px;
  padding: 14px;
  border: 1px solid #edf0f7;
  border-radius: 10px;
  background: #fafbfe;
}
.bots-page .bindings {
  padding: 14px;
  border: 1px solid #edf0f7;
  border-radius: 10px;
  background: #fafbfe;
}
fieldset { border: 0; padding: 0; margin: 0; }
.binding-list { list-style: none; margin: 0 0 24px; padding: 0; }
.bot-platforms { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
.bot-platforms li { display: flex; flex-direction: column; align-items: stretch; gap: 6px; padding: 8px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); }
.bot-platforms li[data-selected="true"] { border-color: #c5cafa; background: var(--primary-wash); }
.bot-platforms .platform-tab { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; width: 100%; min-height: 34px; padding: 4px 6px; text-align: left; border: 0; border-radius: 8px; background: transparent; box-shadow: none; color: inherit; font-size: 13px; font-weight: 650; cursor: pointer; }
.bot-platforms .platform-tab svg { width: 16px; height: 16px; color: var(--primary); }
.bot-platforms .platform-name { flex: 1; min-width: 0; }
.bot-platforms .platform-state { flex-basis: 100%; font-size: 11px; line-height: 16px; font-weight: 400; color: var(--muted); }
.bot-platforms .runtime-toggle { width: 100%; min-height: 28px; padding: 3px 8px; font-size: 12px; }
.bot-platforms .runtime-toggle.on { border-color: #bfe6da; background: var(--success-wash); color: #086b53; }
.bot-platforms button:disabled { cursor: default; }
.binding-list { display: block; margin: 12px 0 0; }
.binding-list li { display: flex; align-items: center; gap: 12px; padding: 10px 0; border-bottom: 1px solid #eef0f5; }
.binding-list li > span { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.bot-platforms svg { width: 20px; height: 20px; flex-shrink: 0; }
.fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.actions { display: flex; gap: 8px; flex-wrap: wrap; }
.checkbox-field { margin-bottom: 16px; }
.bindings, .test-result { margin-top: 24px; padding-top: 24px; border-top: 1px solid #dfe2e7; }
.binding-code, .original, .test-result { overflow-wrap: anywhere; }
.binding-code { margin-top: 16px; }
.original { padding: 16px 0; }
.original > a { margin-left: 12px; }
.original details { margin-top: 12px; }
@media (max-width: 760px) { .fields { grid-template-columns: minmax(0, 1fr); gap: 0; } .bot-platforms { grid-template-columns: minmax(0, 1fr); gap: 6px; } .bot-platforms li { flex-direction: row; align-items: center; } .bot-platforms li .platform-tab { flex: 1; } .bot-platforms .platform-state { flex-basis: auto; } .bot-platforms .runtime-toggle { width: auto; min-width: 72px; } }

.heading-tools { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.config-heading { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 10px; margin-bottom: 4px; }
.config-heading h2, .config-heading p { margin: 0; }
.runtime-toggle { min-height: 32px; padding: 4px 10px; border: 1px solid var(--line); border-radius: 999px; background: var(--surface); color: var(--ink-soft); font-size: 12px; line-height: 18px; white-space: nowrap; box-shadow: none; }
.runtime-toggle:hover:not(:disabled) { border-color: #c5cafa; background: var(--primary-wash); color: var(--primary-deep); }
.runtime-toggle:disabled { opacity: .6; cursor: default; }
.llm-toggle { display: inline-flex; align-items: center; gap: 6px; min-height: 38px; padding: 6px 10px; }
.llm-toggle .caption-2 { color: var(--muted); }
.bot-overlay { position: fixed; inset: 0; z-index: 70; display: grid; place-items: center; padding: 16px; overflow-y: auto; background: rgba(24, 32, 45, .35); }
.bot-dialog { display: grid; grid-template-rows: auto minmax(0, 1fr); width: min(100%, 720px); max-height: calc(100dvh - 32px); overflow: hidden; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); box-shadow: 0 20px 50px -12px rgba(24, 32, 45, .32); }
.bot-dialog-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.bot-dialog-heading p { margin: 4px 0 0; color: var(--muted); }
.bot-dialog-body { display: grid; align-content: start; gap: 12px; min-height: 0; padding: 14px 16px; overflow-y: auto; }
.llm-heading-line { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.llm-heading-line h2 { margin: 0; }
.bot-dialog form { display: grid; gap: 12px; }
.persona-editor-box { box-sizing: border-box; display: block; width: 100%; height: 200px; min-height: 200px; max-height: 200px; resize: none; padding: 10px 12px; border: 1px solid #cfd6e6; border-radius: 10px; background: #fafbfe; color: var(--ink); font-size: 13px; line-height: 20px; overflow-y: auto; white-space: pre-wrap; }
.persona-editor-box:focus { border-color: var(--primary); background: #fff; outline: none; box-shadow: 0 0 0 3px rgba(47, 95, 208, .12); }
.persona-meta { display: flex; justify-content: space-between; flex-wrap: wrap; gap: 6px; margin-top: 4px; }
</style>
