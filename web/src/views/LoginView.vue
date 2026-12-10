<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { LogIn, RefreshCw, Server } from '@lucide/vue'
import { useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '../session'
import { safeReturnPath } from '../router'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const token = ref('')
const remember = ref(false)
const busy = computed(() => session.status === 'loading')
let active = true
let submitting = false
onBeforeUnmount(() => { active = false; token.value = ''; if (submitting) session.clear() })
async function submit() {
  if (busy.value) return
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
  finally { submitting = false }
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
      <form @submit.prevent="submit">
        <div class="field"><label for="admin-token">管理员令牌</label><input id="admin-token" v-model="token" type="password" autocomplete="off" autocapitalize="off" spellcheck="false" required minlength="16" maxlength="512" :disabled="busy" /></div>
        <label class="checkbox-field body-6"><input v-model="remember" type="checkbox" :disabled="busy" /><span>保持登录</span></label>
        <button class="primary-button button-sm auth-submit" type="submit" :disabled="busy"><LogIn :size="18" aria-hidden="true" />{{ busy ? '正在登录' : '登录' }}</button>
      </form>
      <button v-if="session.error" class="button-sm reconnect-button" type="button" :disabled="busy" @click="reconnect"><RefreshCw :size="18" aria-hidden="true" />重新连接</button>
    </section>
  </main>
</template>
