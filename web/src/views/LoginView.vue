<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { LogIn, RefreshCw, Server } from '@lucide/vue'
import { useRoute, useRouter } from 'vue-router'
import SecretField from '../components/SecretField.vue'
import { passwordLength, validPassword, validUsername } from '../models'
import { useSessionStore } from '../session'
import { msg } from '../i18n'
import LanguageSwitch from '../components/LanguageSwitch.vue'
import { safeReturnPath } from '../router'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const username = ref('')
const password = ref('')
const remember = ref(false)
const usernameTouched = ref(false)
const passwordTouched = ref(false)
const submitting = ref(false)
const busy = computed(() => session.status === 'loading' || submitting.value)
const secret = reactive({ mode: 'input' as 'input', touched: false })
const migrationRequired = computed(() => session.setup?.migration_required === true)
const usernameError = computed(() => usernameTouched.value && !validUsername(username.value) ? msg('用户名需为 3 至 32 位，只能包含英文字母、数字、下划线、点或连字符。') : '')
const passwordError = computed(() => {
  if (!passwordTouched.value) return ''
  const length = passwordLength(password.value)
  if (length === null) return msg('密码不能包含不可见字符。')
  return length >= 8 && length <= 32 ? '' : msg('密码长度需为 8 至 32 个字符。')
})
let active = true
let viewLoginSettled = false
onBeforeUnmount(() => {
  active = false
  clearSecrets()
  if (submitting.value && !viewLoginSettled) session.clear()
})
watch(busy, value => { if (value) { usernameTouched.value = true; passwordTouched.value = true; secret.touched = true } })
watch(() => session.setup?.migration_required, value => { if (value) clearSecrets() })
function clearSecrets() {
  username.value = ''
  password.value = ''
  usernameTouched.value = false
  passwordTouched.value = false
  secret.mode = 'input'
  secret.touched = false
}
function validate(): boolean {
  usernameTouched.value = true
  passwordTouched.value = true
  secret.touched = true
  return validUsername(username.value) && validPassword(password.value)
}
async function submit() {
  if (busy.value || submitting.value || migrationRequired.value || !validate()) return
  const credentials = { username: username.value, password: password.value }
  submitting.value = true
  try {
    await session.login(credentials.username, credentials.password, remember.value)
    viewLoginSettled = true
    username.value = ''
    password.value = ''
    submitting.value = false
    if (!active) return
    const destination = safeReturnPath(route.query.return)
    if (session.challenge) {
      await router.replace({ name: 'verify', query: { return: destination } })
    } else if (session.authenticated) {
      const target = session.session?.must_change_password ? '/security?initial_password=1' : (destination === '/login' || destination === '/verify' ? '/service' : destination)
      // Register fallback timer BEFORE awaiting router.replace so a slow guard cannot block it.
      window.setTimeout(() => {
        if (session.authenticated && window.location.pathname === '/login') {
          window.location.replace(target)
        }
      }, 900)
      void router.replace(target)
    }
  } catch { /* Store owns the safe error text. */ }
  finally {
    submitting.value = false
    clearSecrets()
  }
}
async function refreshAccountState() {
  if (busy.value) return
  submitting.value = true
  try {
    await session.initialize()
    if (!active) return
    submitting.value = false
    if (session.setup?.required) await router.replace({ name: 'setup' })
    if (active && session.authenticated) await router.replace(safeReturnPath(route.query.return))
  } catch { /* Store owns the safe error text. */ }
  finally { submitting.value = false }
}
</script>

<template>
  <main class="auth-page">
    <div class="auth-brand"><Server :size="24" aria-hidden="true" /><span class="title-2">FLS Go</span></div>
    <LanguageSwitch class="auth-language" />
    <section class="auth-content" aria-labelledby="login-title" :aria-busy="busy">
      <h1 id="login-title" class="heading-5">{{ msg('管理员登录') }}</h1>
      <div v-if="migrationRequired" class="login-state body-6" role="status">
        <h2 class="title-3">{{ msg('需要迁移旧版账户') }}</h2>
        <p class="body-6">{{ msg('旧版账户不能直接在网页登录。请在运行本服务的电脑上打开数据目录，执行下面的命令，并按提示完成迁移。') }}</p>
        <code class="login-command mono">fls-go auth migrate --data-dir 原数据目录</code>
      </div>
      <p v-if="session.error" class="error body-6" role="alert">{{ session.error }}</p>
      <form v-if="!migrationRequired" novalidate @submit.prevent="submit">
        <div class="field">
          <label for="login-username">{{ msg('用户名') }}</label>
          <input id="login-username" v-model="username" type="text" autocomplete="username" autocapitalize="none" spellcheck="false" required minlength="3" maxlength="32" :disabled="busy" :aria-invalid="Boolean(usernameError)" :aria-describedby="usernameError ? 'login-username-error' : undefined" @focus="usernameTouched = true" />
          <p v-if="usernameError" id="login-username-error" class="field-error body-6" role="alert">{{ usernameError }}</p>
        </div>
        <div class="login-secret"><SecretField id="login-password" v-model="password" v-model:mode="secret.mode" v-model:touched="secret.touched" :label="msg('密码')" autocomplete="current-password" required :disabled="busy" :error="passwordError" /></div>
        <label class="checkbox-field body-6"><input v-model="remember" type="checkbox" :disabled="busy" /><span>{{ msg('保持登录') }}</span></label>
        <button class="primary-button button-sm auth-submit" type="submit" :disabled="busy"><LogIn :size="18" aria-hidden="true" />{{ busy ? msg('正在登录') : msg('登录') }}</button>
      </form>
      <button v-if="migrationRequired || session.error" class="button-sm reconnect-button" type="button" :disabled="busy" @click="refreshAccountState"><RefreshCw :size="18" aria-hidden="true" />{{ msg('刷新账户状态') }}</button>
    </section>
  </main>
</template>

<style scoped>
.login-secret { margin-bottom: 24px; }
.login-state { display: grid; gap: 16px; margin-bottom: 24px; padding: 16px; border: 1px solid #e3c6a2; border-radius: 8px; background: #fff9f0; }
.login-state p, .login-state h2 { margin: 0; }
.login-command { display: block; max-width: 100%; padding: 12px; overflow-wrap: anywhere; border: 1px solid #dfe2e7; border-radius: 4px; background: #f7f8fa; color: #202124; font-size: 14px; line-height: 20px; user-select: all; }
.field-error { margin: 0; color: #a0263b; }
</style>
