<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { KeyRound, RefreshCw, Server } from '@lucide/vue'
import { useRouter } from 'vue-router'
import { useSessionStore } from '../session'

const session = useSessionStore()
const router = useRouter()
const bootstrap = ref('')
const admin = ref('')
const busy = computed(() => session.status === 'loading')
const ready = computed(() => session.setup?.bootstrap_ready === true)
let active = true
let submitting = false
onBeforeUnmount(() => { active = false; bootstrap.value = ''; admin.value = ''; if (submitting) session.clear() })
async function submit() {
  if (busy.value || !ready.value) return
  const bootstrapValue = bootstrap.value
  const adminValue = admin.value
  bootstrap.value = ''; admin.value = ''
  submitting = true
  try { await session.setupAdmin(bootstrapValue, adminValue); submitting = false; if (active) await router.replace({ name: 'login' }) }
  catch { /* Store owns the safe error text. */ }
  finally { submitting = false }
}
async function reconnect() {
  if (busy.value) return
  submitting = true
  try { await session.initialize(); submitting = false; if (active && session.setup && !session.setup.required) await router.replace({ name: 'login' }) }
  catch { /* Store owns the safe error text. */ }
  finally { submitting = false }
}
</script>

<template>
  <main class="auth-page">
    <div class="auth-brand"><Server :size="24" aria-hidden="true" /><span class="title-2">FLS Go</span></div>
    <section class="auth-content" aria-labelledby="setup-title" :aria-busy="busy">
      <h1 id="setup-title" class="heading-5">初始化管理员</h1>
      <p v-if="!ready" class="error body-6" role="alert">服务端引导令牌尚未就绪。</p>
      <p v-if="session.error" class="error body-6" role="alert">{{ session.error }}</p>
      <form @submit.prevent="submit">
        <div class="field"><label for="bootstrap">引导令牌</label><input id="bootstrap" v-model="bootstrap" type="password" autocomplete="off" autocapitalize="off" spellcheck="false" required maxlength="512" :disabled="busy || !ready" /></div>
        <div class="field"><label for="new-admin">管理员令牌</label><input id="new-admin" v-model="admin" type="password" autocomplete="off" autocapitalize="off" spellcheck="false" required minlength="16" maxlength="512" :disabled="busy || !ready" /></div>
        <button class="primary-button button-sm auth-submit" type="submit" :disabled="busy || !ready"><KeyRound :size="18" aria-hidden="true" />{{ busy ? '正在初始化' : '创建管理员' }}</button>
      </form>
      <button v-if="!ready || session.error" class="button-sm reconnect-button" type="button" :disabled="busy" @click="reconnect"><RefreshCw :size="18" aria-hidden="true" />重新连接</button>
    </section>
  </main>
</template>
