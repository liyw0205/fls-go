<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { ArrowLeft, Send, Server, ShieldCheck } from '@lucide/vue'
import { useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '../session'
import { msg } from '../i18n'
import LanguageSwitch from '../components/LanguageSwitch.vue'
import { safeReturnPath } from '../router'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const code = ref('')
const now = ref(Date.now())
const busy = computed(() => session.status === 'loading')
const notification = computed(() => session.challenge?.method === 'notification')
const expired = computed(() => !session.challenge || Date.parse(session.challenge.expires_at) <= now.value)
const remaining = computed(() => Math.max(0, Math.ceil((Date.parse(session.challenge?.resend_at ?? '') - now.value) / 1000)) || 0)
const delivery = computed(() => {
  const value = session.challenge?.delivery_status
  return value === 'sent' ? msg('验证码已发送') : value === 'sending' ? msg('验证码正在发送') : value === 'failed' ? msg('验证码发送失败') : value === 'unknown' ? msg('验证码发送结果未知') : msg('等待验证码')
})
const resendUnavailable = computed(() => session.challenge?.delivery_status === 'unknown' || session.challenge?.delivery_status === 'sending')
let timer: ReturnType<typeof setInterval> | undefined
let active = true
let submitting = false
onMounted(() => { timer = setInterval(() => { now.value = Date.now() }, 1000) })
onBeforeUnmount(() => { active = false; code.value = ''; clearInterval(timer); if (submitting) session.clear() })
async function submit() {
  if (busy.value || expired.value) return
  const value = code.value
  code.value = ''
  submitting = true
  try { await session.verify(value); submitting = false; if (active && session.authenticated) await router.replace(safeReturnPath(route.query.return)) }
  catch { /* Store owns the safe error text. */ }
  finally { submitting = false }
}
async function resend() {
  if (busy.value || expired.value || remaining.value > 0 || !notification.value || resendUnavailable.value) return
  submitting = true
  try { await session.resend() } catch { /* Never automatically resend an unknown delivery. */ }
  finally { submitting = false }
}
async function back() { session.clear(); await router.replace({ name: 'login', query: { return: safeReturnPath(route.query.return) } }) }
</script>

<template>
  <main class="auth-page">
    <div class="auth-brand"><Server :size="24" aria-hidden="true" /><span class="title-2">FLS Go</span></div>
    <LanguageSwitch class="auth-language" />
    <section class="auth-content" aria-labelledby="verify-title" :aria-busy="busy">
      <h1 id="verify-title" class="heading-5">{{ msg('身份验证') }}</h1>
      <p class="body-6 factor-name">{{ notification ? msg('Telegram 验证码') : msg('动态验证码') }}</p>
      <p v-if="notification" class="body-6" role="status">{{ delivery }}</p>
      <p v-if="expired" class="error body-6" role="alert">{{ msg('验证已过期，请重新登录。') }}</p>
      <p v-if="session.error" class="error body-6" role="alert">{{ session.error }}</p>
      <form @submit.prevent="submit">
        <div class="field"><label for="verification-code">{{ msg('验证码') }}</label><input id="verification-code" v-model="code" type="password" inputmode="numeric" autocomplete="off" pattern="[0-9]{6}" required minlength="6" maxlength="6" :disabled="busy || expired" /></div>
        <button class="primary-button button-sm auth-submit" type="submit" :disabled="busy || expired"><ShieldCheck :size="18" aria-hidden="true" />{{ busy ? msg('正在验证') : msg('验证身份') }}</button>
      </form>
      <div class="auth-secondary-actions">
        <button class="button-sm" type="button" @click="back"><ArrowLeft :size="18" aria-hidden="true" />{{ msg('返回登录') }}</button>
        <button v-if="notification" class="button-sm" type="button" :disabled="busy || expired || remaining > 0 || resendUnavailable" @click="resend"><Send :size="18" aria-hidden="true" />{{ remaining > 0 ? msg('{remaining}秒后重发', { remaining }) : msg('重新发送') }}</button>
      </div>
    </section>
  </main>
</template>
