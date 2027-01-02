<script setup lang="ts">
import { locale, msg } from '../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Copy, KeyRound, RefreshCw, ShieldCheck, Smartphone } from '@lucide/vue'
import { useRouter } from 'vue-router'
import { ApiError } from '../api'
import {
  confirmNotification, confirmTOTP, configureNotification, disableNotification, disableTOTP,
  enrollNotification, enrollTOTP, readAuthState, rotatePassword,
  type AuthState, type TOTPEnrollment,
} from '../account-security'
import { validPassword, type Challenge } from '../models'
import { useSessionStore } from '../session'
import APITokenCard from '../components/APITokenCard.vue'
import ProxyScopeSelect from '../components/ProxyScopeSelect.vue'
import ToastStack from '../components/ToastStack.vue'

const session = useSessionStore()
const router = useRouter()
const account = ref<AuthState | null>(null)
const totpEnrollment = ref<TOTPEnrollment | null>(null)
const notificationChallenge = ref<Challenge | null>(null)
const passwordCurrent = ref('')
const totpCurrent = ref('')
const totpDisableCurrent = ref('')
const notificationConfigCurrent = ref('')
const notificationEnrollCurrent = ref('')
const notificationDisableCurrent = ref('')
const newPassword = ref('')
const confirmPassword = ref('')
const passwordCode = ref('')
const totpConfirmCode = ref('')
const totpDisableCode = ref('')
const notificationConfigCode = ref('')
const notificationConfirmCode = ref('')
const chatID = ref('')
const botToken = ref('')
const apiBase = ref('')
const loading = ref(false)
const action = ref('')
const error = ref('')
const notice = ref('')
const uncertain = ref<'revoking' | 'totp-enrollment' | 'notification-enrollment' | null>(null)
const uncertainRevision = ref<number | null>(null)
const now = ref(Date.now())
const blocked = computed(() => loading.value || action.value !== '' || !session.authenticated || account.value === null)
const totpExpired = computed(() => !totpEnrollment.value || Date.parse(totpEnrollment.value.expires_at) <= now.value)
const challengeExpired = computed(() => !notificationChallenge.value || Date.parse(notificationChallenge.value.expires_at) <= now.value)
const notificationDelivery = computed(() => {
  const value = notificationChallenge.value?.delivery_status
  return value === 'sent' ? '验证码已发送' : value === 'sending' ? '验证码正在发送' : value === 'failed' ? '验证码发送失败' : value === 'unknown' ? '发送结果未知' : '等待发送结果'
})
const canRotatePassword = computed(() => !blocked.value && !uncertain.value && validPassword(passwordCurrent.value)
  && validPassword(newPassword.value) && newPassword.value !== passwordCurrent.value && newPassword.value === confirmPassword.value
  && (!account.value?.totp_enabled || /^\d{6}$/.test(passwordCode.value)))
const canEnrollTOTP = computed(() => !blocked.value && !uncertain.value && Boolean(account.value && !account.value.totp_enabled && !account.value.notification_enabled && validPassword(totpCurrent.value)))
const canConfirmTOTP = computed(() => !blocked.value && !uncertain.value && Boolean(totpEnrollment.value && !totpExpired.value && /^\d{6}$/.test(totpConfirmCode.value)))
const canDisableTOTP = computed(() => !blocked.value && !uncertain.value && Boolean(account.value?.totp_enabled && validPassword(totpDisableCurrent.value) && /^\d{6}$/.test(totpDisableCode.value)))
const canConfigureNotification = computed(() => !blocked.value && !uncertain.value && Boolean(account.value && !account.value.notification_enabled
  && validPassword(notificationConfigCurrent.value) && validTelegram() && (!account.value.totp_enabled || /^\d{6}$/.test(notificationConfigCode.value))))
const canEnrollNotification = computed(() => !blocked.value && !uncertain.value && Boolean(account.value?.notification_configured
  && !account.value.notification_enabled && !account.value.totp_enabled && validPassword(notificationEnrollCurrent.value)))
const canConfirmNotification = computed(() => !blocked.value && !uncertain.value && Boolean(notificationChallenge.value
  && notificationChallenge.value.delivery_status === 'sent' && !challengeExpired.value && /^\d{6}$/.test(notificationConfirmCode.value)))
const canDisableNotification = computed(() => !blocked.value && !uncertain.value && Boolean(account.value?.notification_enabled && validPassword(notificationDisableCurrent.value)))
let controller: AbortController | null = null
let generation = 0
let active = true
let timer: ReturnType<typeof setInterval> | undefined

function validTelegram(): boolean {
  if (!/^(?:-?[0-9]{1,20}|@[A-Za-z0-9_]{5,64})$/.test(chatID.value)) return false
  if (!/^[0-9]{1,20}:[A-Za-z0-9_-]{20,128}$/.test(botToken.value)) return false
  if (!apiBase.value) return true
  try {
    const value = new URL(apiBase.value)
    if (value.username || value.password || value.search || value.hash || value.pathname !== '/') return false
    if (value.port && (!/^\d+$/.test(value.port) || Number(value.port) < 1 || Number(value.port) > 65535)) return false
    if (value.protocol === 'https:') return true
    const host = value.hostname.replace(/^\[|\]$/g, '')
    const loopbackV4 = /^127(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|\d?\d)){3}$/.test(host)
    return value.protocol === 'http:' && (host === 'localhost' || host === '::1' || loopbackV4)
  } catch { return false }
}

function clearSecrets() {
  passwordCurrent.value = ''
  totpCurrent.value = ''
  totpDisableCurrent.value = ''
  notificationConfigCurrent.value = ''
  notificationEnrollCurrent.value = ''
  notificationDisableCurrent.value = ''
  newPassword.value = ''
  confirmPassword.value = ''
  passwordCode.value = ''
  totpConfirmCode.value = ''
  totpDisableCode.value = ''
  notificationConfigCode.value = ''
  notificationConfirmCode.value = ''
  chatID.value = ''
  apiBase.value = ''
  botToken.value = ''
}

function stopRead() {
  generation++
  controller?.abort()
  controller = null
  loading.value = false
}

async function load() {
  stopRead()
  if (!session.authenticated) return
  const epoch = generation
  const request = new AbortController()
  controller = request
  loading.value = true
  error.value = ''
  try {
    const result = await readAuthState(request.signal)
    if (!active || epoch !== generation || request.signal.aborted || !session.authenticated) return
    account.value = result
  } catch (cause) {
    if (active && epoch === generation && !request.signal.aborted) error.value = errorMessage(cause)
  } finally {
    if (active && epoch === generation) loading.value = false
  }
}

function errorMessage(cause: unknown): string {
  if (!(cause instanceof ApiError)) return '无法加载账户安全状态。'
  switch (cause.code) {
    case 'stale_revision': return '账户安全设置已更新，请刷新后再操作。'
    case 'invalid_code': return '验证码无效或已使用，请等待新的验证码。'
    case 'challenge_expired': return '本次验证已过期，请重新发起验证。'
    case 'verification_attempts_exhausted': return '验证码错误次数太多，请重新发送验证码。'
    case 'notification_failed': return '验证码发送失败，请检查 Telegram 配置后重试。'
    case 'notification_unknown': return '无法确认验证码是否已发送，系统不会自动重发。'
    case 'resend_cooldown': return cause.retryAfter ? msg('发送过于频繁，请在 {seconds} 秒后重试。', { seconds: cause.retryAfter }) : '发送过于频繁，请稍后重试。'
    case 'maintenance_required': return '登录验证配置需要修复，本次设置没有完成。'
    case 'invalid_request': return '填写内容有误，请检查后重试。'
    case 'totp_already_enabled': return '动态验证码已启用，请先刷新页面状态。'
    case 'verification_not_configured': return '该验证方式尚未配置。'
    case 'notification_already_enabled': return '通知验证码已启用，请先刷新页面状态。'
    case 'unauthenticated':
    case 'session_expired': return '登录已失效，请重新登录。'
    default: return cause.message
  }
}

async function loginAgain(message: string) {
  if (!active) return
  clearSecrets()
  totpEnrollment.value = null
  notificationChallenge.value = null
  uncertain.value = null
  session.clear()
  session.error = msg(message)
  await router.replace({ name: 'login', query: { return: '/security' } })
}

function knownRejection(cause: unknown): cause is ApiError {
  return cause instanceof ApiError && cause.status !== undefined && cause.status >= 400 && cause.status < 500
}

async function runRevokingWrite(message: string, write: () => Promise<unknown>) {
  if (blocked.value || uncertain.value || !account.value) return
  const revision = account.value.revision
  action.value = message
  error.value = ''
  notice.value = ''
  try {
    await write()
    await loginAgain(msg('{action}已完成，所有已登录设备都会退出，请重新登录。', { action: msg(message) }))
  } catch (cause) {
    if (!active) return
    if (!session.authenticated || cause instanceof ApiError && cause.status === 401) {
      await loginAgain('登录已失效，请重新登录后检查账户安全状态。')
      return
    }
    if (knownRejection(cause)) {
      error.value = errorMessage(cause)
      if (cause.code === 'stale_revision') await load()
    } else {
      uncertain.value = 'revoking'
      uncertainRevision.value = revision
      error.value = '无法确认是否已保存成功，请不要重复操作。请确认登录状态；如果已退出，请重新登录后查看设置。'
    }
  } finally { action.value = '' }
}

async function submitPassword() {
  if (!canRotatePassword.value || !account.value) return
  const input = { current_password: passwordCurrent.value, new_password: newPassword.value, revision: account.value.revision,
    ...(account.value.totp_enabled ? { code: passwordCode.value } : {}) }
  clearSecrets()
  await runRevokingWrite('修改密码', () => rotatePassword(input))
}

async function beginTOTP() {
  if (!canEnrollTOTP.value || !account.value) return
  const input = { current_password: totpCurrent.value, revision: account.value.revision }
  totpCurrent.value = ''
  action.value = '正在生成动态验证码设置'
  error.value = ''
  notice.value = ''
  try {
    totpEnrollment.value = await enrollTOTP(input)
    uncertain.value = null
  } catch (cause) {
    if (cause instanceof ApiError && cause.status === 401 || !session.authenticated) {
      await loginAgain('登录已失效，请重新登录。')
    } else if (!knownRejection(cause)) {
      uncertain.value = 'totp-enrollment'
      error.value = '无法确认动态验证码是否已生成，密钥没有显示。再次操作会替换尚未确认的密钥，不会自动重试。'
    } else error.value = errorMessage(cause)
  } finally { action.value = '' }
}

async function confirmTOTPEnrollment() {
  if (!canConfirmTOTP.value || !totpEnrollment.value) return
  const input = { enrollment_id: totpEnrollment.value.enrollment_id, code: totpConfirmCode.value }
  totpConfirmCode.value = ''
  await runRevokingWrite('动态验证码启用', () => confirmTOTP(input))
}

async function disableTOTPFactor() {
  if (!canDisableTOTP.value || !account.value) return
  const input = { current_password: totpDisableCurrent.value, revision: account.value.revision, code: totpDisableCode.value }
  clearSecrets()
  await runRevokingWrite('动态验证码停用', () => disableTOTP(input))
}

async function saveNotificationConfig() {
  if (!canConfigureNotification.value || !account.value) return
  const input = { current_password: notificationConfigCurrent.value, revision: account.value.revision,
    ...(account.value.totp_enabled ? { code: notificationConfigCode.value } : {}),
    telegram: { api_base: apiBase.value, chat_id: chatID.value, bot_token: botToken.value } }
  clearSecrets()
  await runRevokingWrite('保存 Telegram 验证配置', () => configureNotification(input))
}

async function beginNotification() {
  if (!canEnrollNotification.value || !account.value) return
  const input = { current_password: notificationEnrollCurrent.value, revision: account.value.revision }
  notificationEnrollCurrent.value = ''
  action.value = '正在发送验证码'
  error.value = ''
  notice.value = ''
  try {
    const result = await enrollNotification(input)
    notificationChallenge.value = result.challenge
    uncertain.value = result.challenge.delivery_status === 'unknown' || result.challenge.delivery_status === 'sending' ? 'notification-enrollment' : null
    error.value = result.challenge.delivery_status === 'unknown' || result.challenge.delivery_status === 'sending'
      ? '无法确认验证码是否已发送，系统不会自动重发。等待发送间隔结束后可重新发送。' : ''
  } catch (cause) {
    if (cause instanceof ApiError && cause.status === 401 || !session.authenticated) {
      await loginAgain('登录已失效，请重新登录。')
    } else if (cause instanceof ApiError && cause.code === 'notification_unknown') {
      uncertain.value = 'notification-enrollment'
      error.value = '无法确认验证码是否已发送，系统不会自动重发。等待发送间隔结束后可重新发送。'
    } else if (!knownRejection(cause)) {
      uncertain.value = 'notification-enrollment'
      error.value = '无法确认验证码是否已发送，系统不会自动重发。请先检查 Telegram 收件箱，再重新发送。'
    } else error.value = errorMessage(cause)
  } finally { action.value = '' }
}

async function confirmNotificationFactor() {
  if (!canConfirmNotification.value || !notificationChallenge.value) return
  const input = { challenge_id: notificationChallenge.value.challenge_id, code: notificationConfirmCode.value }
  notificationConfirmCode.value = ''
  await runRevokingWrite('通知验证码启用', () => confirmNotification(input))
}

async function disableNotificationFactor() {
  if (!canDisableNotification.value || !account.value) return
  const input = { current_password: notificationDisableCurrent.value, revision: account.value.revision }
  clearSecrets()
  await runRevokingWrite('通知验证码停用', () => disableNotification(input))
}

async function checkUncertain() {
  if (action.value || !uncertain.value) return
  if (uncertain.value !== 'revoking') {
    const kind = uncertain.value
    uncertain.value = null
    if (kind === 'totp-enrollment') error.value = '可以重新输入当前密码并再次生成；旧的设置密钥会被替换。'
    else error.value = '可以重新输入当前密码并再次发送验证码；发送间隔限制仍然有效。'
    return
  }
  action.value = '正在确认登录状态'
  try {
    const result = await readAuthState()
    if (!active) return
    if (result.revision === uncertainRevision.value) {
      account.value = result
      uncertain.value = null
      error.value = '当前仍处于登录状态，上次保存没有提交。请确认状态后再试一次。'
    } else {
      await loginAgain('账户设置已变化，请重新登录并检查安全状态。')
    }
  } catch (cause) {
    if (!active) return
    if (!session.authenticated || cause instanceof ApiError && cause.status === 401) {
      await loginAgain('上次保存可能已经成功，但当前登录已失效。请重新登录后检查安全状态。')
    } else error.value = '仍无法确认上次保存的结果；请不要重复操作，稍后再确认。'
  } finally { action.value = '' }
}

async function refresh() {
  if (action.value || uncertain.value === 'revoking') return
  error.value = ''
  await load()
}

function foreground() { if (document.visibilityState === 'visible') void refresh() }

async function copySecret() {
  if (!totpEnrollment.value) return
  try {
    await navigator.clipboard.writeText(totpEnrollment.value.secret)
    notice.value = '密钥已复制到剪贴板。'
  } catch { error.value = '无法复制到剪贴板，请手动选择密钥。' }
}

watch([() => session.session, () => session.authenticated], () => {
  stopRead()
  account.value = null
  totpEnrollment.value = null
  notificationChallenge.value = null
  uncertain.value = null
  uncertainRevision.value = null
  clearSecrets()
  error.value = ''
  notice.value = ''
  if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })

timer = setInterval(() => { now.value = Date.now() }, 1000)
window.addEventListener('pageshow', refresh)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => {
  active = false
  stopRead()
  clearSecrets()
  totpEnrollment.value = null
  notificationChallenge.value = null
  clearInterval(timer)
  window.removeEventListener('pageshow', refresh)
  document.removeEventListener('visibilitychange', foreground)
})
</script>

<template>
  <section class="security-page" aria-labelledby="security-title" :aria-busy="loading || Boolean(action)">
    <div class="section-heading">
      <div><h1 id="security-title" class="heading-6">{{ msg('账户安全') }}</h1><p v-if="account" class="caption-2">{{ account.username }}</p></div>
      <button class="icon-button" type="button" :aria-label="msg('刷新账户安全信息')" :title="msg('刷新账户安全信息')" :disabled="loading || Boolean(action) || Boolean(uncertain)" @click="refresh"><RefreshCw aria-hidden="true" /></button>
    </div>

    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p><p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p></ToastStack>
    <p v-if="loading" class="body-6" role="status">{{ msg('正在加载账户安全状态') }}</p>
    <div v-if="uncertain" class="uncertain-state body-6" role="status">
      <p>{{ msg('有尚未确认的安全操作，系统不会自动重试。') }}</p>
      <button class="button-sm" type="button" :disabled="Boolean(action)" @click="checkUncertain">{{ uncertain === 'revoking' ? msg('确认登录状态') : msg('查看处理方式') }}</button>
    </div>

    <template v-if="account">
      <section v-if="account.credentials_version === 2" class="security-group" aria-labelledby="password-title">
        <h2 id="password-title" class="title-3"><KeyRound aria-hidden="true" />{{ msg('密码') }}</h2>
        <p v-if="session.session?.must_change_password" class="error body-6" role="status">{{ msg('你正在使用系统生成的初始密码登录。请先在这里设置一个新密码后再使用面板。') }}</p>
          <p class="caption-2">{{ msg('修改密码后，所有已登录设备都会退出。') }}</p>
        <form class="security-form" @submit.prevent="submitPassword">
          <div class="security-grid">
            <div class="field"><label for="current-password">{{ msg('当前密码') }}</label><input id="current-password" v-model="passwordCurrent" type="password" autocomplete="current-password" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div class="field"><label for="new-password">{{ msg('新密码') }}</label><input id="new-password" v-model="newPassword" type="password" autocomplete="new-password" minlength="8" maxlength="32" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div class="field"><label for="confirm-password">{{ msg('确认新密码') }}</label><input id="confirm-password" v-model="confirmPassword" type="password" autocomplete="new-password" minlength="8" maxlength="32" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div v-if="account.totp_enabled" class="field"><label for="password-code">{{ msg('当前动态验证码') }}</label><input id="password-code" v-model="passwordCode" type="password" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" minlength="6" maxlength="6" required :disabled="blocked || Boolean(uncertain)" /></div>
          </div>
          <button class="button-sm" type="submit" :disabled="!canRotatePassword"><KeyRound aria-hidden="true" />{{ msg('修改密码') }}</button>
        </form>
      </section>
      <section v-else class="security-group" aria-labelledby="password-title">
        <h2 id="password-title" class="title-3"><KeyRound aria-hidden="true" />{{ msg('密码') }}</h2>
        <p class="caption-2">{{ msg('此账户仍使用旧版登录方式。请先在运行本服务的电脑上完成账户迁移，再回来修改密码。') }}</p>
      </section>

      <section class="security-group" aria-labelledby="totp-title">
        <h2 id="totp-title" class="title-3"><ShieldCheck aria-hidden="true" />{{ msg('动态验证码') }}</h2>
        <p class="caption-2">{{ msg('状态：{state}', { state: msg(account.totp_enabled ? '已启用' : '未启用') }) }}</p>
        <form v-if="!account.totp_enabled && !account.notification_enabled && !totpEnrollment" class="security-form" @submit.prevent="beginTOTP">
          <div class="security-grid"><div class="field"><label for="totp-current-password">{{ msg('当前密码') }}</label><input id="totp-current-password" v-model="totpCurrent" type="password" autocomplete="current-password" required :disabled="blocked || Boolean(uncertain)" /></div></div>
          <button class="button-sm" type="submit" :disabled="!canEnrollTOTP"><ShieldCheck aria-hidden="true" />{{ msg('开始设置') }}</button>
        </form>
        <div v-if="totpEnrollment" class="enrollment-details body-6">
          <p>{{ msg('设置密钥只在当前页面保留；刷新或离开页面后，需要重新开始。有效期至 {time}。', { time: new Date(totpEnrollment.expires_at).toLocaleString(locale) }) }}</p>
          <label for="totp-secret">{{ msg('设置密钥') }}</label>
          <div class="secret-row"><code id="totp-secret" class="secret-value">{{ totpEnrollment.secret }}</code><button class="icon-button" type="button" :aria-label="msg('复制密钥')" :title="msg('复制密钥')" @click="copySecret"><Copy aria-hidden="true" /></button></div>
          <label for="totp-uri">{{ msg('设置链接') }}</label><code id="totp-uri" class="secret-uri">{{ totpEnrollment.uri }}</code>
          <form class="security-form" @submit.prevent="confirmTOTPEnrollment">
            <div class="security-grid"><div class="field"><label for="totp-confirm-code">{{ msg('动态验证码') }}</label><input id="totp-confirm-code" v-model="totpConfirmCode" type="password" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" minlength="6" maxlength="6" required :disabled="blocked || Boolean(uncertain) || totpExpired" /></div></div>
            <button class="button-sm" type="submit" :disabled="!canConfirmTOTP"><ShieldCheck aria-hidden="true" />{{ msg('确认并启用') }}</button>
          </form>
        </div>
        <form v-if="account.totp_enabled" class="security-form" @submit.prevent="disableTOTPFactor">
          <div class="security-grid">
            <div class="field"><label for="totp-disable-password">{{ msg('当前密码') }}</label><input id="totp-disable-password" v-model="totpDisableCurrent" type="password" autocomplete="current-password" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div class="field"><label for="totp-disable-code">{{ msg('当前动态验证码') }}</label><input id="totp-disable-code" v-model="totpDisableCode" type="password" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" minlength="6" maxlength="6" required :disabled="blocked || Boolean(uncertain)" /></div>
          </div>
          <button class="button-sm" type="submit" :disabled="!canDisableTOTP">{{ msg('停用动态验证码') }}</button>
        </form>
        <p v-if="account.notification_enabled" class="caption-2">{{ msg('通知验证码已启用。请先停用当前验证方式，再设置另一种方式。') }}</p>
      </section>

      <section class="security-group" aria-labelledby="notification-title">
        <h2 id="notification-title" class="title-3"><Smartphone aria-hidden="true" />{{ msg('Telegram 验证') }}</h2>
        <p class="caption-2">{{ msg('配置：{config} · 状态：{state}', { config: msg(account.notification_configured ? '已保存（不会显示）' : '未配置'), state: msg(account.notification_enabled ? '已启用' : '未启用') }) }}</p>
        <ProxyScopeSelect scope="auth_telegram" :label="msg('验证码发送代理')" :hint="msg('用于发送登录验证 Telegram 验证码时走该网络代理（选择 http/socks5 类型代理）')" />
        <form v-if="!account.notification_enabled" class="security-form" @submit.prevent="saveNotificationConfig">
          <p class="body-6">{{ msg('保存后，所有已登录设备都会退出。请重新登录，再发送验证码。') }}</p>
          <div class="security-grid">
            <div class="field"><label for="telegram-chat-id">{{ msg('Telegram 聊天 ID') }}</label><input id="telegram-chat-id" v-model="chatID" type="text" autocomplete="off" maxlength="65" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div class="field"><label for="telegram-bot-token">{{ msg('机器人 Token') }}</label><input id="telegram-bot-token" v-model="botToken" type="password" autocomplete="new-password" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div class="field"><label for="telegram-api-base">{{ msg('API 地址（可选）') }}</label><input id="telegram-api-base" v-model="apiBase" type="url" autocomplete="url" maxlength="2048" placeholder="https://api.telegram.org" :disabled="blocked || Boolean(uncertain)" /></div>
            <div class="field"><label for="telegram-current-password">{{ msg('当前密码') }}</label><input id="telegram-current-password" v-model="notificationConfigCurrent" type="password" autocomplete="current-password" required :disabled="blocked || Boolean(uncertain)" /></div>
            <div v-if="account.totp_enabled" class="field"><label for="telegram-totp-code">{{ msg('当前动态验证码') }}</label><input id="telegram-totp-code" v-model="notificationConfigCode" type="password" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" minlength="6" maxlength="6" required :disabled="blocked || Boolean(uncertain)" /></div>
          </div>
          <button class="button-sm" type="submit" :disabled="!canConfigureNotification"><Smartphone aria-hidden="true" />{{ msg('保存 Telegram 配置') }}</button>
        </form>

        <form v-if="account.notification_configured && !account.notification_enabled && !account.totp_enabled" class="security-form" @submit.prevent="beginNotification">
          <div class="security-grid"><div class="field"><label for="notification-current-password">{{ msg('当前密码') }}</label><input id="notification-current-password" v-model="notificationEnrollCurrent" type="password" autocomplete="current-password" required :disabled="blocked || Boolean(uncertain)" /></div></div>
          <button class="button-sm" type="submit" :disabled="!canEnrollNotification"><Smartphone aria-hidden="true" />{{ msg('发送确认码') }}</button>
        </form>

        <div v-if="notificationChallenge" class="enrollment-details body-6">
          <p role="status">{{ msg(notificationDelivery) }} · {{ msg('有效期至 {time}。刷新或离开页面后需重新发起。', { time: new Date(notificationChallenge.expires_at).toLocaleString(locale) }) }}</p>
          <p v-if="notificationChallenge.resend_at">{{ msg('下次允许发送：{time}', { time: new Date(notificationChallenge.resend_at).toLocaleString(locale) }) }}</p>
          <form class="security-form" @submit.prevent="confirmNotificationFactor">
            <div class="security-grid"><div class="field"><label for="notification-code">{{ msg('Telegram 验证码') }}</label><input id="notification-code" v-model="notificationConfirmCode" type="password" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" minlength="6" maxlength="6" required :disabled="blocked || Boolean(uncertain) || notificationChallenge.delivery_status !== 'sent' || challengeExpired" /></div></div>
            <button class="button-sm" type="submit" :disabled="!canConfirmNotification"><ShieldCheck aria-hidden="true" />{{ msg('确认并启用') }}</button>
          </form>
        </div>

        <form v-if="account.notification_enabled" class="security-form" @submit.prevent="disableNotificationFactor">
          <div class="security-grid"><div class="field"><label for="notification-disable-password">{{ msg('当前密码') }}</label><input id="notification-disable-password" v-model="notificationDisableCurrent" type="password" autocomplete="current-password" required :disabled="blocked || Boolean(uncertain)" /></div></div>
          <button class="button-sm" type="submit" :disabled="!canDisableNotification">{{ msg('停用通知验证码') }}</button>
        </form>
        <p v-if="account.totp_enabled" class="caption-2">{{ msg('动态验证码已启用。设置 Telegram 通知时，需要输入新的动态验证码，但不会自动开启通知验证。') }}</p>
      </section>

      <APITokenCard :revision="account.revision" :disabled="blocked || Boolean(uncertain)" />

      <p class="security-footer caption-2">{{ msg('修改密码、启用或关闭验证方式、更改 Telegram 配置后，所有已登录设备都会退出。每次安全操作都需要重新输入验证码。') }}</p>
    </template>
  </section>
</template>

<style scoped>
.security-page { min-width: 0; }
.section-heading > div { min-width: 0; }
.section-heading p { margin: 4px 0 0; overflow-wrap: anywhere; }
.security-group {
  padding: 18px 20px;
  margin-bottom: 14px;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: var(--surface);
  box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22);
}
.security-group h2 { display: flex; align-items: center; gap: 8px; margin: 0 0 8px; }
.security-group > p { margin: 8px 0 16px; }
.security-form { display: grid; justify-items: start; gap: 14px; margin-top: 14px; padding: 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.security-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px 24px; width: 100%; max-width: 900px; }
.security-grid .field { min-width: 0; margin: 0; padding: 12px 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.security-grid input { width: 100%; }
.uncertain-state { display: flex; align-items: center; justify-content: space-between; gap: 16px; margin: 16px 0; padding: 12px 0; border-top: 1px solid #c8ccd2; border-bottom: 1px solid #c8ccd2; }
.uncertain-state p { margin: 0; }
.enrollment-details { display: grid; gap: 8px; max-width: 900px; margin-top: 16px; overflow-wrap: anywhere; }
.enrollment-details p, .enrollment-details label { margin: 0; }
.secret-row { display: flex; align-items: center; gap: 8px; min-width: 0; }
.secret-value, .secret-uri { min-width: 0; padding: 8px; border: 1px solid #dfe2e7; border-radius: 4px; background: #f7f8fa; color: #202124; overflow-wrap: anywhere; user-select: all; }
.secret-uri { display: block; }
.security-footer { max-width: 900px; padding: 20px 0; }
@media (max-width: 640px) { .security-grid { grid-template-columns: minmax(0, 1fr); } .uncertain-state { align-items: flex-start; flex-direction: column; } }
</style>
