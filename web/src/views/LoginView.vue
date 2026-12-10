<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { LogIn, RefreshCw, Server } from '@lucide/vue'
import { useRoute, useRouter } from 'vue-router'
import SecretField from '../components/SecretField.vue'
import { useSessionStore } from '../session'
import { safeReturnPath } from '../router'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const token = ref('')
const remember = ref(false)
const fieldError = ref('')
const busy = computed(() => session.status === 'loading')
const secret = reactive({ mode: 'input' as 'input', touched: false })
let active = true
let submitting = false
onBeforeUnmount(() => { active = false; token.value = ''; secret.mode = 'input'; secret.touched = false; if (submitting) session.clear() })
watch(busy, value => { if (value) secret.touched = true })
function validate(): boolean {
  fieldError.value = ''
  secret.touched = true
  const length = new TextEncoder().encode(token.value).byteLength
  if (length < 16) fieldError.value = '管理员令牌至少需要 16 字节。'
  else if (length > 512) fieldError.value = '管理员令牌不能超过 512 字节。'
  return !fieldError.value
}
async function submit() {
  if (busy.value || !validate()) return
  const value = token.value
  token.value = ''
  submitting = true
  try {
    await session.login(value, remember.value)
    submitting = false
    if (!active) return
    const destination = safeReturnPath(route.query.return)
    if (session.challenge) await router.replace({ name: 'verify', query: { return: destination } })
    else if (session.authenticated) await router.replace(destination)
  } catch { /* Store owns the safe error text. */ }
  finally { submitting = false; token.value = ''; secret.mode = 'input' }
}
async function reconnect() {
  if (busy.value) return
  submitting = true
  try {
    await session.initialize()
    submitting = false
    if (active && session.setup?.required) await router.replace({ name: 'setup' })
    else if (active && session.authenticated) await router.replace(safeReturnPath(route.query.return))
  } catch { /* Store owns the safe error text. */ }
  finally { submitting = false }
}
</script>

<template>
  <main class="auth-page">
    <div class="auth-brand"><Server :size="24" aria-hidden="true" /><span class="title-2">FLS Go</span></div>
    <section class="auth-content" aria-labelledby="login-title" :aria-busy="busy">
      <h1 id="login-title" class="heading-5">管理员登录</h1>
      <p v-if="session.error" class="error body-6" role="alert">{{ session.error }}</p>
      <form novalidate @submit.prevent="submit">
        <div class="login-secret"><SecretField id="admin-token" v-model="token" v-model:mode="secret.mode" v-model:touched="secret.touched" label="管理员令牌" :maxlength="512" required autocomplete="off" :disabled="busy" :error="fieldError" /></div>
        <label class="checkbox-field body-6"><input v-model="remember" type="checkbox" :disabled="busy" /><span>保持登录</span></label>
        <button class="primary-button button-sm auth-submit" type="submit" :disabled="busy"><LogIn :size="18" aria-hidden="true" />{{ busy ? '正在登录' : '登录' }}</button>
      </form>
      <button v-if="session.error" class="button-sm reconnect-button" type="button" :disabled="busy" @click="reconnect"><RefreshCw :size="18" aria-hidden="true" />重新连接</button>
    </section>
  </main>
</template>

<style scoped>
.login-secret { margin-bottom: 24px; }
</style>
