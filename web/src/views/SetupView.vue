<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RefreshCw, Server, UserPlus } from '@lucide/vue'
import { useRouter } from 'vue-router'
import SecretField from '../components/SecretField.vue'
import { passwordLength as passwordLengthOf, validPassword, validUsername } from '../models'
import { useSessionStore } from '../session'
import { msg } from '../i18n'
import LanguageSwitch from '../components/LanguageSwitch.vue'

const session = useSessionStore()
const router = useRouter()
const state = ref<'checking' | 'create' | 'migrate' | 'complete' | 'uncertain'>('checking')
const username = ref('')
const password = ref('')
const confirmation = ref('')
const usernameTouched = ref(false)
const passwordTouched = ref(false)
const confirmationTouched = ref(false)
const passwordMode = ref<'input' | 'keep' | 'clear'>('input')
const confirmationMode = ref<'input' | 'keep' | 'clear'>('input')
const submitting = ref(false)
const busy = computed(() => session.status === 'loading' || submitting.value)
const passwordLength = computed(() => passwordLengthOf(password.value))
const usernameError = computed(() => {
  if (!usernameTouched.value) return ''
  return validUsername(username.value) ? '' : msg('用户名需为 3 至 32 位，只能包含英文字母、数字、下划线、点或连字符。')
})
const passwordError = computed(() => {
  if (!passwordTouched.value) return ''
  const length = passwordLength.value
  if (length === null) return msg('密码不能包含不可见字符。')
  if (length < 8 || length > 32) return msg('密码长度需为 8 至 32 个字符。')
  return ''
})
const confirmationError = computed(() => {
  if (!confirmationTouched.value) return ''
  if (!confirmation.value) return msg('请再次输入密码。')
  if (confirmation.value !== password.value) return msg('两次输入的密码不一致。')
  return ''
})
const canSubmit = computed(() => validUsername(username.value) && validPassword(password.value) && confirmation.value === password.value)
let active = true
onBeforeUnmount(() => {
  active = false
  clearSecrets()
  if (submitting.value) session.clear()
})
function clearSecrets() {
  username.value = ''
  password.value = ''
  confirmation.value = ''
  usernameTouched.value = false
  passwordTouched.value = false
  confirmationTouched.value = false
  passwordMode.value = 'input'
  confirmationMode.value = 'input'
}
function syncState() {
  if (!session.setup) { state.value = 'checking'; return }
  if (session.setup.migration_required) { clearSecrets(); state.value = 'migrate'; return }
  if (session.setup.required && session.setupUncertain) { state.value = 'uncertain'; return }
  state.value = session.setup.required ? 'create' : 'complete'
}
watch(() => session.setup, syncState, { immediate: true, deep: true })
watch(busy, value => {
  if (!value) return
  usernameTouched.value = true
  passwordTouched.value = true
  confirmationTouched.value = true
})
async function submit() {
  if (busy.value || state.value !== 'create' || !canSubmit.value) {
    usernameTouched.value = true
    passwordTouched.value = true
    confirmationTouched.value = true
    return
  }
  const credentials = { username: username.value, password: password.value }
  submitting.value = true
  try {
    const outcome = await session.setupAdmin(credentials)
    username.value = ''
    password.value = ''
    confirmation.value = ''
    submitting.value = false
    if (!active) return
    if (outcome === 'initialized' || outcome === 'confirmed') await router.replace({ name: 'login' })
    else state.value = 'uncertain'
  } catch {
    if (active) {
      if (session.setupUncertain) state.value = 'uncertain'
      else syncState()
    }
  } finally {
    submitting.value = false
    clearSecrets()
  }
}
async function refreshState() {
  if (busy.value) return
  submitting.value = true
  try {
    await session.refreshSetup()
    if (!active) return
    if (!session.setup?.required && !session.setup?.migration_required) await router.replace({ name: 'login' })
    else syncState()
  } catch { /* Store owns the safe error text. */ }
  finally { submitting.value = false }
}
</script>

<template>
  <main class="auth-page">
    <div class="auth-brand"><Server :size="24" aria-hidden="true" /><span class="title-2">FLS Go</span></div>
    <LanguageSwitch class="auth-language" />
    <section class="auth-content setup-content" aria-labelledby="setup-title" :aria-busy="busy">
      <h1 id="setup-title" class="heading-5">{{ msg('初始化管理员账户') }}</h1>
      <div v-if="state === 'checking'" class="setup-state body-6" role="status">{{ msg('正在加载初始化状态') }}</div>
      <div v-else-if="state === 'migrate'" class="setup-state setup-notice" role="status">
        <h2 class="title-3">{{ msg('需要迁移旧版账户') }}</h2>
        <p class="body-6">{{ msg('旧版账户不能直接在网页登录。请在运行本服务的电脑上打开数据目录，执行下面的命令，并按提示完成迁移。') }}</p>
        <code class="setup-command mono">fls-go auth migrate --data-dir 原数据目录</code>
      </div>
      <div v-else-if="state === 'complete'" class="setup-state body-6" role="status">{{ msg('管理员账户已创建，请返回登录。') }}</div>
      <div v-else-if="state === 'uncertain'" class="setup-state body-6" role="status">{{ msg('暂时无法确认账户是否创建成功。刷新状态不会重复创建。') }}</div>
      <p v-if="session.error" class="error body-6" role="alert">{{ session.error }}</p>
      <form v-if="state === 'create'" novalidate @submit.prevent="submit">
        <div class="field">
          <label for="setup-username">{{ msg('用户名') }}</label>
          <input id="setup-username" v-model="username" type="text" autocomplete="username" autocapitalize="none" spellcheck="false" required minlength="3" maxlength="32" :disabled="busy" :aria-invalid="Boolean(usernameError)" :aria-describedby="usernameError ? 'setup-username-error' : 'setup-username-hint'" @focus="usernameTouched = true" />
          <p id="setup-username-hint" class="field-hint body-6">{{ msg('3 至 32 位，只能包含英文字母、数字、下划线、点或连字符，区分大小写。') }}</p>
          <p v-if="usernameError" id="setup-username-error" class="field-error body-6" role="alert">{{ usernameError }}</p>
        </div>
        <div class="setup-secret">
          <SecretField id="setup-password" v-model="password" v-model:mode="passwordMode" v-model:touched="passwordTouched" :label="msg('密码')" autocomplete="new-password" required :disabled="busy" :error="passwordError" :hint="msg('8 至 32 个字符')" />
        </div>
        <div class="setup-secret">
          <SecretField id="setup-password-confirmation" v-model="confirmation" v-model:mode="confirmationMode" v-model:touched="confirmationTouched" :label="msg('再次输入密码')" autocomplete="new-password" required :disabled="busy" :error="confirmationError" />
        </div>
        <button class="primary-button button-sm auth-submit" type="submit" :disabled="busy"><UserPlus :size="18" aria-hidden="true" />{{ busy ? msg('正在创建账户') : msg('创建管理员账户') }}</button>
      </form>
      <button v-if="state !== 'create'" class="button-sm reconnect-button" type="button" :disabled="busy" @click="refreshState"><RefreshCw :size="18" aria-hidden="true" />{{ msg('刷新账户状态') }}</button>
    </section>
  </main>
</template>

<style scoped>
.setup-content { max-width: 448px; }
.setup-state { display: grid; gap: 16px; margin-bottom: 24px; padding: 16px; border: 1px solid #dfe2e7; border-radius: 8px; background: #fff; }
.setup-state p, .setup-state h2 { margin: 0; }
.setup-notice { border-color: #e3c6a2; background: #fff9f0; }
.setup-command { display: block; max-width: 100%; padding: 12px; overflow-wrap: anywhere; border: 1px solid #dfe2e7; border-radius: 4px; background: #f7f8fa; color: #202124; font-size: 14px; line-height: 20px; user-select: all; }
.setup-secret { margin-bottom: 24px; }
.field-hint, .field-error { margin: 0; }
.field-error { color: #a0263b; }
</style>
