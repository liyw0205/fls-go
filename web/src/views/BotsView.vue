<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { Bell, Bot, CheckCircle2, Copy, KeyRound, RefreshCw, Save, Send, Trash2 } from '@lucide/vue'
import { RouterLink } from 'vue-router'
import { ApiError, newRequestRef } from '../api'
import { createBotBinding, deleteBotBinding, listBots, recoverBot, testBot, validBotIdentity, validOneBotIdentity, validQQIdentity, writeOneBot, writeQQ, writeTelegram, type AvailableBot, type BotBinding, type BotInput, type BotState } from '../bots'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import { isObject, type Job, type Operation } from '../models'
import { isBotConfiguration, type BotConfiguration } from '../onboarding'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'

const props = defineProps<{ onboarding?: boolean; disabled?: boolean; configurationAvailable?: boolean }>()
const emit = defineEmits<{ busyChange: [busy: boolean]; configure: [configuration: BotConfiguration] }>()
const session = useSessionStore()
const bots = ref<BotState[]>([]), pending = ref<StoredReference | null>(null)
const selected = ref<AvailableBot>('telegram'), switching = ref<AvailableBot | null>(null)
const current = computed(() => bots.value.find(b => b.kind === selected.value))
const names = { telegram: 'Telegram', qq: 'QQ 官方 Bot', 'onebot-v11': 'OneBot v11' }
const loading = ref(false), writing = ref(false), error = ref(''), storageError = ref(''), dirty = ref(false)
const form = reactive({ enabled: false, api_base: 'https://api.telegram.org', app_id: '', sandbox: false, self_id: '', sources: '', users: '', chats: '', mode: 'keep' as BotInput['bot_token']['mode'], token: '' })
const secretLabel = computed(() => selected.value === 'qq' ? 'Client Secret' : selected.value === 'onebot-v11' ? '接入 Token' : 'Bot Token')
const endpoint = `${window.location.origin.replace(/^http/, 'ws')}/ws`
const user = ref(''), chat = ref(''), bindingCode = ref(''), expiry = ref(''), deleting = ref<BotBinding | null>(null), testJob = ref<Job | null>(null)
const uncertain = new Set(['pending', 'prepared', 'unknown', 'not_found'])
const bindingChats = computed(() => current.value?.allowed_chats.filter(c => selected.value === 'qq' ? (user.value.startsWith('group:') ? c.startsWith('group:') : c === user.value) : selected.value !== 'onebot-v11' || c.startsWith('group:') || c === `private:${user.value}`) ?? [])
watch(user, () => { if (!bindingChats.value.includes(chat.value)) chat.value = bindingChats.value[0] ?? '' })
const blocked = computed(() => props.disabled || !session.authenticated || loading.value || writing.value || !current.value || Boolean(storageError.value) || Boolean(pending.value && uncertain.has(pending.value.status ?? 'unknown')))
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
const codes: Record<string, string> = { bot_unauthorized: '凭证无效', bot_forbidden: '接入被拒绝', bot_consumer_conflict: '存在其他轮询消费者', bot_connection_unavailable: '连接不可用', bot_rate_limited: '服务限流', bot_command_pending: '命令持久化失败', bot_changed: '配置已变化', bot_stopped: '接入已停止', bot_not_connected: '未连接', bot_identity_mismatch: '机器人身份不匹配', invalid_configuration: '配置无效' }
let generation = 0, disposed = false, controller: AbortController | null = null
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
const same = (s: NonNullable<ReturnType<typeof scope>>, epoch: number) => !disposed && generation === epoch && session.instanceId === s.instance && session.session === s.session
const message = (cause: unknown) => cause instanceof Error ? cause.message : '机器人操作未确认，请查询原请求。'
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
  Object.assign(form, { enabled: current.value.enabled, api_base: current.value.api_base, app_id: current.value.app_id ?? '', sandbox: current.value.sandbox ?? false, self_id: current.value.self_id ?? '', sources: current.value.allowed_sources?.join('\n') ?? '', users: current.value.allowed_users.join('\n'), chats: current.value.allowed_chats.join('\n'), mode: 'keep', token: '' })
  user.value = current.value.allowed_users[0] ?? ''; chat.value = bindingChats.value[0] ?? ''; dirty.value = false
}
function selectBot(kind: AvailableBot) {
  if (loading.value || writing.value || storageError.value || pending.value && uncertain.has(pending.value.status ?? 'unknown') || selected.value === kind) return
  if (dirty.value) { switching.value = kind; return }
  changeBot(kind)
}
function changeBot(kind: AvailableBot) {
  generation++; controller?.abort(); selected.value = kind; switching.value = null; bindingCode.value = ''; expiry.value = ''; testJob.value = null; deleting.value = null; confirmationBinding.value = ''; form.token = ''; fill()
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
    if (result.operation.kind === 'bots.binding.create' && !bindingCode.value) error.value = '原绑定请求已恢复，绑定码未保留。'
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
    const common = { revision: current.value.revision, enabled: form.enabled, allowed_users: parseIDs(form.users, true), allowed_chats: parseIDs(form.chats, false) }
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
async function bind() { if (current.value && !dirty.value) await execute(`bots.${selected.value}.binding_create`, (reference, signal) => createBotBinding(current.value!.revision, user.value, chat.value, reference, signal, selected.value)) }
async function revoke() {
  const binding = deleting.value; deleting.value = null
  if (current.value && binding) await execute(`bots.${selected.value}.binding_delete.${binding.id}`, async (reference, signal) => ({ operation: await deleteBotBinding(current.value!.revision, binding.id, reference, signal, selected.value) }))
}
async function copy() { try { await navigator.clipboard.writeText(`/bind ${bindingCode.value}`) } catch { error.value = '无法写入剪贴板。' } }
async function copyEndpoint() { try { await navigator.clipboard.writeText(endpoint) } catch { error.value = '无法写入剪贴板。' } }
watch(() => [session.instanceId, session.session] as const, () => {
  controller?.abort(); generation++; loading.value = false; writing.value = false; bots.value = []; bindingCode.value = ''; expiry.value = ''; form.token = ''; dirty.value = false; testJob.value = null; deleting.value = null; switching.value = null; confirmationBinding.value = ''
  sync(); const originalKind = pending.value?.target?.split('.')[1]; if (originalKind === 'telegram' || originalKind === 'qq' || originalKind === 'onebot-v11') selected.value = originalKind
  void (async () => { await load(true); if (pending.value) await recover() })()
}, { immediate: true })
onBeforeUnmount(() => { disposed = true; generation++; controller?.abort(); form.token = ''; bindingCode.value = '' })
</script>

<template>
  <section class="bots-page" aria-labelledby="bots-title" :aria-busy="loading || writing">
    <div class="section-heading"><component :is="onboarding ? 'h2' : 'h1'" id="bots-title" class="heading-6">机器人</component><RouterLink v-if="!onboarding" to="/notifications" class="button-sm"><Bell aria-hidden="true" />通知目标</RouterLink><button type="button" class="icon-button" title="刷新机器人" aria-label="刷新机器人" :disabled="loading || writing" @click="load()"><RefreshCw aria-hidden="true" /></button></div>
    <ul class="platforms" role="tablist" aria-label="机器人类型"><li v-for="bot in bots" :key="bot.kind" role="presentation"><button type="button" role="tab" :aria-selected="selected === bot.kind" :disabled="!bot.available || loading || writing || Boolean(storageError) || Boolean(pending && uncertain.has(pending.status ?? 'unknown'))" @click="selectBot(bot.kind)"><Bot aria-hidden="true" />{{ names[bot.kind] }}</button><span>{{ runtime[bot.runtime_state] }}</span></li></ul>
    <p v-if="loading" class="body-6" role="status">正在读取机器人</p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <button v-if="storageError" type="button" class="button-sm" :disabled="writing" @click="sync">重读原请求记录</button>
    <div v-if="pending" class="original body-6"><p>{{ uncertain.has(pending.status ?? 'unknown') ? '原机器人操作待核对，请勿重复提交' : '原机器人操作已认领' }}</p><button type="button" class="button-sm" :disabled="loading || writing || Boolean(storageError)" @click="recover"><RefreshCw aria-hidden="true" />核对原请求</button><RouterLink :to="{ name: 'operations', query: { request_id: pending.request_id } }">查询原请求</RouterLink><details><summary>原操作回执</summary><OperationPanel :request-id="pending.request_id" :record-reference="false" @reference-change="recover" /></details></div>
    <form v-if="current" @submit.prevent="save" @input="dirty = true" @change="dirty = true">
      <fieldset :disabled="blocked">
        <h2 class="title-3">{{ names[selected] }}</h2><p class="body-6">{{ runtime[current.runtime_state] }} · 修订 {{ current.revision }}<span v-if="current.code"> · {{ codes[current.code] ?? '接入异常' }}</span></p>
        <label class="checkbox-field body-6"><input id="bot-enabled" v-model="form.enabled" type="checkbox" /><span>启用</span></label>
        <label v-if="selected === 'qq'" class="checkbox-field body-6"><input id="bot-sandbox" v-model="form.sandbox" type="checkbox" /><span>沙箱环境</span></label>
        <div class="fields"><div class="field"><label for="bot-token-mode">{{ secretLabel }}{{ current.token_set ? '（已设置）' : '（未设置）' }}</label><select id="bot-token-mode" v-model="form.mode" @change="form.token = ''"><option value="keep">保留</option><option value="replace">替换</option><option value="clear">清除</option></select><input v-if="form.mode === 'replace'" id="bot-token" v-model="form.token" :aria-label="secretLabel" type="password" required autocomplete="off" spellcheck="false" /></div><div v-if="selected === 'telegram'" class="field"><label for="bot-api-base">API 地址</label><input id="bot-api-base" v-model="form.api_base" type="url" required maxlength="2048" autocomplete="off" /></div><div v-else-if="selected === 'qq'" class="field"><label for="bot-app-id">App ID</label><input id="bot-app-id" v-model="form.app_id" inputmode="numeric" pattern="[1-9][0-9]{0,19}" maxlength="20" autocomplete="off" :required="form.enabled || form.mode === 'replace'" /></div><div v-else class="field"><label for="bot-self-id">机器人 ID</label><input id="bot-self-id" v-model="form.self_id" inputmode="numeric" pattern="[1-9][0-9]{0,18}" maxlength="19" autocomplete="off" :required="form.enabled || form.mode === 'replace'" /></div></div>
        <div v-if="selected === 'onebot-v11'" class="fields"><div class="field"><label for="bot-sources">允许的来源 IP/CIDR</label><textarea id="bot-sources" v-model="form.sources" rows="4" spellcheck="false" required /></div><div class="field"><label for="bot-ws-endpoint">反向 WebSocket</label><input id="bot-ws-endpoint" :value="endpoint" type="text" readonly /><button type="button" class="icon-button" title="复制接入地址" aria-label="复制接入地址" @click="copyEndpoint"><Copy aria-hidden="true" /></button></div></div>
        <div class="fields"><div class="field"><label for="bot-users">{{ selected === 'qq' ? '允许的发送者（c2c:/group:）' : '允许的用户 ID' }}</label><textarea id="bot-users" v-model="form.users" rows="4" spellcheck="false" /></div><div class="field"><label for="bot-chats">{{ selected === 'qq' ? '允许的会话（c2c:/group:）' : selected === 'onebot-v11' ? '允许的会话（private:/group:）' : '允许的聊天 ID' }}</label><textarea id="bot-chats" v-model="form.chats" rows="4" spellcheck="false" /></div></div>
        <div class="actions"><button type="submit" class="button-sm"><Save aria-hidden="true" />保存配置</button><button type="button" class="button-sm" :disabled="dirty || !current.token_set" @click="test"><Send aria-hidden="true" />检测身份</button></div>
      </fieldset>
    </form>
    <section v-if="current" class="bindings" aria-labelledby="bot-bindings-title"><h2 id="bot-bindings-title" class="heading-6">身份绑定</h2>
      <form @submit.prevent="bind"><fieldset :disabled="blocked || dirty || !current.enabled"><div class="fields"><div class="field"><label for="bot-bind-user">{{ selected === 'qq' ? '发送者' : '用户 ID' }}</label><select id="bot-bind-user" v-model="user" required><option v-for="id in current.allowed_users" :key="id" :value="id">{{ id }}</option></select></div><div class="field"><label for="bot-bind-chat">{{ selected === 'qq' ? '会话' : '聊天 ID' }}</label><select id="bot-bind-chat" v-model="chat" required><option v-for="id in bindingChats" :key="id" :value="id">{{ id }}</option></select></div></div><button type="submit" class="button-sm"><KeyRound aria-hidden="true" />生成绑定码</button></fieldset></form>
      <div v-if="bindingCode" class="binding-code body-6"><code>/bind {{ bindingCode }}</code><button type="button" class="icon-button" title="复制绑定命令" aria-label="复制绑定命令" @click="copy"><Copy aria-hidden="true" /></button><p>有效期至 {{ expiry }}</p></div>
      <ul class="binding-list"><li v-for="binding in current.bindings" :key="binding.id"><span class="body-6">{{ binding.user_id }} · {{ binding.chat_id }}</span><button type="button" class="icon-button" :title="`撤销绑定 ${binding.user_id}`" :aria-label="`撤销绑定 ${binding.user_id}`" :disabled="blocked || dirty" @click="deleting = binding"><Trash2 aria-hidden="true" /></button></li></ul><p v-if="!current.bindings.length" class="body-6">暂无身份绑定</p>
    </section>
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
fieldset { border: 0; padding: 0; margin: 0; }
.platforms, .binding-list { list-style: none; margin: 0 0 24px; padding: 0; }
.platforms li, .binding-list li { display: flex; align-items: center; gap: 12px; padding: 12px 0; border-bottom: 1px solid #dfe2e7; }
.platforms button { display: flex; align-items: center; gap: 8px; flex: 1; min-width: 0; text-align: left; border: 0; border-radius: 4px; background: transparent; padding: 8px; color: inherit; font: inherit; cursor: pointer; }
.platforms button[aria-selected="true"] { background: #e8f3ed; }
.platforms button:disabled { cursor: default; }
.binding-list li > span { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.platforms svg { width: 20px; height: 20px; flex-shrink: 0; }
.fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.actions { display: flex; gap: 8px; flex-wrap: wrap; }
.checkbox-field { margin-bottom: 16px; }
.bindings, .test-result { margin-top: 24px; padding-top: 24px; border-top: 1px solid #dfe2e7; }
.binding-code, .original, .test-result { overflow-wrap: anywhere; }
.binding-code { margin-top: 16px; }
.original { padding: 16px 0; }
.original > a { margin-left: 12px; }
.original details { margin-top: 12px; }
@media (max-width: 760px) { .fields { grid-template-columns: minmax(0, 1fr); gap: 0; } }
</style>
