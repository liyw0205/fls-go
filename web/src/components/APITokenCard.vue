<script setup lang="ts">
import { locale, msg } from '../i18n'
import { computed, onBeforeUnmount, ref } from 'vue'
import { Copy, KeySquare, Plus, Trash2 } from '@lucide/vue'
import { ApiError } from '../api'
import { createAPIToken, readAPITokens, revokeAPIToken, validTokenName, type APIToken, type APITokenScope } from '../api-tokens'

const props = defineProps<{ revision: number; disabled?: boolean }>()

const tokens = ref<APIToken[]>([])
const limit = ref(64)
const loading = ref(false)
const busy = ref(false)
const error = ref('')
const notice = ref('')
const name = ref('')
const scope = ref<APITokenScope>('read')
const password = ref('')
const issued = ref('')
const copied = ref(false)
const revoking = ref<APIToken | null>(null)
let controller: AbortController | null = null
let disposed = false

const messages: Record<string, string> = {
  unauthenticated: '登录已失效，请重新登录后再管理 API 令牌。',
  session_expired: '登录已失效，请重新登录后再管理 API 令牌。',
  csrf_failed: '同源校验未通过，请刷新页面后重试。',
  stale_revision: '账户信息已变化，请刷新页面后再试。',
  token_limit: 'API 令牌数量已达上限，请先删除不用的令牌。',
  token_forbidden: 'API 令牌不能管理 API 令牌，请用账户密码登录后的页面操作。',
  invalid_request: '请检查令牌名称与当前密码。',
  not_found: '该 API 令牌已不存在。',
}
function failure(cause: unknown): string {
  if (cause instanceof ApiError) return messages[cause.code ?? ''] ?? messages[cause.kind] ?? cause.message
  if (cause instanceof Error) return cause.message
  return '操作未完成，请稍后重试。'
}

const blocked = computed(() => Boolean(props.disabled) || loading.value || busy.value || Boolean(revoking.value))
const canCreate = computed(() => !blocked.value && validTokenName(name.value) && password.value.length >= 8 && props.revision >= 1)
const usage = computed(() => `${tokens.value.length} / ${limit.value}`)

async function load() {
  controller?.abort()
  controller = new AbortController()
  loading.value = true
  error.value = ''
  try {
    const result = await readAPITokens(controller.signal)
    if (disposed) return
    tokens.value = result.items
    limit.value = result.max
  } catch (cause) {
    if (!disposed) error.value = failure(cause)
  } finally {
    if (!disposed) loading.value = false
  }
}

async function create() {
  if (!canCreate.value) { error.value = '请填写 1–64 字符的名称和当前密码。'; return }
  busy.value = true
  error.value = ''
  notice.value = ''
  issued.value = ''
  copied.value = false
  try {
    const result = await createAPIToken({ name: name.value.trim(), scope: scope.value, current_password: password.value, revision: props.revision })
    issued.value = result.token
    name.value = ''
    password.value = ''
    notice.value = '令牌已生成，请立即复制；关闭页面后无法再次查看。'
    await load()
  } catch (cause) {
    error.value = failure(cause)
  } finally {
    if (!disposed) busy.value = false
  }
}

async function revoke() {
  if (!revoking.value || !password.value) { error.value = '请输入当前账户密码。'; return }
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    await revokeAPIToken(revoking.value.id, { current_password: password.value, revision: props.revision })
    revoking.value = null
    password.value = ''
    notice.value = '令牌已删除，使用它的调用会立即失效。'
    await load()
  } catch (cause) {
    error.value = failure(cause)
  } finally {
    if (!disposed) busy.value = false
  }
}

async function copy() {
  try {
    await navigator.clipboard.writeText(issued.value)
    copied.value = true
  } catch {
    error.value = '无法访问剪贴板，请手动选择复制。'
  }
}

function scopeLabel(value: APITokenScope) { return value === 'read' ? '只读' : '读写' }
function lastUsed(value: APIToken) { return value.last_used_at ? new Date(value.last_used_at).toLocaleString(locale.value) : msg('尚未使用') }

onBeforeUnmount(() => { disposed = true; controller?.abort(); issued.value = ''; password.value = '' })
void load()
defineExpose({ reload: load })
</script>

<template>
  <section class="security-group" aria-labelledby="api-token-title">
    <h2 id="api-token-title" class="title-3"><KeySquare aria-hidden="true" />{{ msg('API 令牌') }}</h2>
    <p class="caption-2">{{ msg('供脚本和外部系统调用面板 API。令牌只显示一次，数据库仅保存摘要；只读令牌只能查询，读写令牌可以执行任务等写操作。令牌不能用于账户与设置管理。') }}</p>
    <p class="body-6" role="status">{{ msg('已使用 {usage}', { usage }) }}</p>

    <p v-if="issued" class="caption-2" role="status">{{ msg('新令牌（仅显示一次）：') }}</p>
    <div v-if="issued" class="token-issued">
      <label class="sr-only" for="api-token-value">{{ msg('新生成的 API 令牌') }}</label>
      <input id="api-token-value" :value="issued" type="text" readonly spellcheck="false" @focus="($event.target as HTMLInputElement).select()" />
      <button type="button" class="button-sm" @click="copy"><Copy :size="16" aria-hidden="true" />{{ copied ? msg('已复制') : msg('复制') }}</button>
    </div>

    <form class="security-form token-form" @submit.prevent="create">
      <div class="security-grid">
        <div class="field"><label for="api-token-name">{{ msg('名称') }}</label><input id="api-token-name" v-model="name" type="text" maxlength="64" autocomplete="off" spellcheck="false" :placeholder="msg('例如：部署脚本')" :disabled="blocked" /></div>
        <div class="field"><label for="api-token-scope">{{ msg('权限') }}</label><select id="api-token-scope" v-model="scope" :disabled="blocked"><option value="read">{{ msg('只读') }}</option><option value="write">{{ msg('读写') }}</option></select></div>
      </div>
      <div class="security-grid">
        <div class="field"><label for="api-token-password">{{ msg('当前密码') }}</label><input id="api-token-password" v-model="password" type="password" autocomplete="current-password" :disabled="blocked" /></div>
      </div>
      <button class="button-sm" type="submit" :disabled="!canCreate"><Plus :size="16" aria-hidden="true" />{{ msg('生成令牌') }}</button>
    </form>

    <p v-if="loading" class="body-6" role="status">{{ msg('正在加载 API 令牌') }}</p>
    <ul v-else-if="tokens.length" class="token-list">
      <li v-for="token in tokens" :key="token.id">
        <div class="token-info">
          <strong>{{ token.name }}</strong>
          <p class="body-6">{{ msg(scopeLabel(token.scope)) }} · {{ msg('创建于 {time}', { time: new Date(token.created_at).toLocaleString(locale) }) }} · {{ lastUsed(token) }} · {{ msg('已调用 {count} 次', { count: token.use_count }) }}</p>
        </div>
        <button type="button" class="icon-button" :aria-label="msg('删除令牌 {name}', { name: token.name })" :title="msg('删除令牌 {name}', { name: token.name })" :disabled="blocked" @click="revoking = token"><Trash2 aria-hidden="true" /></button>
      </li>
    </ul>
    <p v-else-if="!loading" class="body-6" role="status">{{ msg('还没有 API 令牌。') }}</p>

    <div v-if="revoking" class="token-revoke">
      <p class="body-6" role="status">{{ msg('删除「{name}」后，使用该令牌的调用会立即失效。', { name: revoking.name }) }}</p>
      <div class="token-revoke-actions">
        <button type="button" class="button-sm danger-secondary" :disabled="busy" @click="revoke">{{ msg('确认删除') }}</button>
        <button type="button" class="button-sm" :disabled="busy" @click="revoking = null">{{ msg('取消') }}</button>
      </div>
    </div>
    <p v-if="error" class="field-error body-6" role="alert">{{ msg(error) }}</p>
    <p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p>
  </section>
</template>

<style scoped>
.token-issued { display: flex; gap: 8px; align-items: center; margin-bottom: 12px; }
.token-issued input { flex: 1; min-width: 0; font-family: var(--mono, ui-monospace, monospace); font-size: 12px; padding: 8px 10px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--bg); }
.token-form { margin-top: 0; }
.token-list { display: grid; gap: 8px; margin: 14px 0 0; padding: 0; list-style: none; }
.token-list > li { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 10px 12px; border: 1px solid var(--line); border-radius: 10px; background: var(--surface); }
.token-info, .token-revoke { min-width: 0; overflow-wrap: anywhere; }
.token-info p { margin: 2px 0 0; overflow-wrap: anywhere; }
.token-revoke { display: grid; gap: 8px; margin-top: 12px; padding: 12px; border: 1px solid var(--line); border-radius: 10px; background: #fff7f8; }
.token-revoke p { margin: 0; }
.token-revoke-actions { display: flex; flex-wrap: wrap; gap: 8px; }
@media (max-width: 640px) { .token-issued { flex-wrap: wrap; } .token-issued input { flex-basis: 100%; } }
</style>
