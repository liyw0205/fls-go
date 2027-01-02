<script setup lang="ts">
import { formatDateTime } from '../datetime'
import { msg } from '../i18n'
import { onBeforeUnmount, ref } from 'vue'
import { Copy, Link2, RefreshCw, Trash2 } from '@lucide/vue'
import { readAuthState } from '../account-security'
import { ApiError } from '../api'
import { issueTaskWebhook, readTaskWebhook, revokeTaskWebhook, type WebhookStatus } from '../task-webhooks'

const props = defineProps<{ taskId: string }>()
const status = ref<WebhookStatus | null>(null)
const token = ref('')
const password = ref('')
const busy = ref(false)
const error = ref('')
const copied = ref(false)
let revision = 0
let disposed = false
let controller: AbortController | null = null

const messages: Record<string, string> = {
  unauthenticated: '登录状态已失效，请重新登录后再管理 Webhook。',
  csrf_failed: '同源校验未通过，请刷新页面后重试。',
  invalid_request: '请输入当前账户密码。',
  webhook_unknown: 'Webhook 不存在或已删除。',
  not_found: '任务不存在，可能已被删除。',
  stale_revision: '账户信息已变化，请重新打开页面后再试。',
}
function failure(cause: unknown): string {
  if (cause instanceof ApiError) return messages[cause.code ?? ''] ?? messages[cause.kind] ?? cause.message
  if (cause instanceof Error) return cause.message
  return '操作未完成，请稍后重试。'
}

async function load() {
  controller?.abort()
  controller = new AbortController()
  error.value = ''
  try {
    const [state, current] = await Promise.all([readAuthState(controller.signal), readTaskWebhook(props.taskId, controller.signal)])
    if (disposed) return
    revision = state.revision
    status.value = current
  } catch (cause) {
    if (!disposed) error.value = failure(cause)
  }
}

async function act(kind: 'issue' | 'revoke') {
  if (busy.value || !password.value) { error.value = '请输入当前账户密码。'; return }
  busy.value = true
  error.value = ''
  copied.value = false
  try {
    if (kind === 'issue') {
      const issued = await issueTaskWebhook(props.taskId, { current_password: password.value, revision })
      token.value = issued.token
    } else {
      await revokeTaskWebhook(props.taskId, { current_password: password.value, revision })
      token.value = ''
    }
    password.value = ''
    status.value = await readTaskWebhook(props.taskId)
  } catch (cause) {
    error.value = failure(cause)
  } finally {
    if (!disposed) busy.value = false
  }
}

async function copy() {
  try {
    await navigator.clipboard.writeText(triggerFull())
    copied.value = true
  } catch {
    error.value = '无法访问剪贴板，请手动选择复制。'
  }
}

const triggerBase = `${location.origin}/api/v1/webhooks/`
const triggerURL = triggerBase
function triggerFull() { return triggerBase + token.value }

onBeforeUnmount(() => { disposed = true; controller?.abort() })
void load()
</script>

<template>
  <section class="task-webhook" aria-labelledby="task-webhook-title">
    <h3 id="task-webhook-title" class="title-3"><Link2 :size="16" aria-hidden="true" />{{ msg('Webhook 触发') }}</h3>
    <p class="body-6">{{ msg('持有触发地址的外部系统可调用') }} <code class="mono">POST {{ triggerURL }}…</code> {{ msg('直接手动执行本任务（等同面板“执行”，与定时共用排队与并发约束；每分钟最多 6 次）。完整地址只在生成时显示一次。') }}</p>
    <p v-if="status?.configured && !token" class="body-6" role="status">{{ msg('已配置：创建于 {time}', { time: formatDateTime(status.created_at) }) }}<span v-if="status.last_used_at">{{ msg('，最近触发 {time}', { time: formatDateTime(status.last_used_at) }) }}</span>{{ msg('，累计 {count} 次。', { count: status.trigger_count }) }}</p>
    <p v-if="status && !status.configured && !token" class="body-6" role="status">{{ msg('当前未配置。') }}</p>
    <div v-if="token" class="task-webhook-token">
      <label class="sr-only" for="webhook-url">{{ msg('Webhook 触发地址') }}</label>
      <input id="webhook-url" :value="triggerFull()" type="text" readonly spellcheck="false" @focus="($event.target as HTMLInputElement).select()" />
      <button type="button" class="button-sm" @click="copy"><Copy :size="16" aria-hidden="true" />{{ copied ? msg('已复制') : msg('复制') }}</button>
    </div>
    <div class="task-webhook-actions">
      <label class="sr-only" for="webhook-password">{{ msg('当前账户密码') }}</label>
      <input id="webhook-password" v-model="password" type="password" autocomplete="current-password" :placeholder="msg('当前账户密码')" :disabled="busy" />
      <button v-if="!status?.configured || token" type="button" class="button-sm primary-button" :disabled="busy" @click="act('issue')">{{ status?.configured ? msg('重新生成') : msg('生成 Webhook') }}</button>
      <button v-else type="button" class="button-sm" :disabled="busy" @click="act('issue')"><RefreshCw :size="16" aria-hidden="true" />{{ msg('轮换') }}</button>
      <button v-if="status?.configured" type="button" class="button-sm danger-secondary" :disabled="busy" @click="act('revoke')"><Trash2 :size="16" aria-hidden="true" />{{ msg('删除') }}</button>
    </div>
    <p v-if="error" class="field-error body-6" role="alert">{{ msg(error) }}</p>
  </section>
</template>

<style scoped>
.task-webhook { display: grid; gap: 10px; min-width: 0; max-width: 100%; margin: 16px 0; padding: 14px 16px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); }
.task-webhook h3 { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; margin: 0; overflow-wrap: anywhere; }
.task-webhook p { margin: 0; color: var(--muted); overflow-wrap: anywhere; }
.task-webhook code { overflow-wrap: anywhere; word-break: break-word; }
.task-webhook-token { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; min-width: 0; max-width: 100%; }
.task-webhook-token input { flex: 1 1 200px; min-width: 0; width: 100%; font-family: var(--mono, ui-monospace, monospace); font-size: 12px; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--bg); }
.task-webhook-actions { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; min-width: 0; }
.task-webhook-actions input { flex: 1 1 180px; min-width: 0; min-height: 40px; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--surface); }
.task-webhook-actions button { flex: 0 1 auto; }
@media (max-width: 480px) { .task-webhook-actions button { flex: 1 1 auto; justify-content: center; } .task-webhook-token button { flex: 1 1 auto; justify-content: center; } }
</style>
