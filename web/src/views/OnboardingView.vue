<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, onMounted, ref, watch } from 'vue'
import { RouterLink, onBeforeRouteLeave, useRoute, useRouter } from 'vue-router'
import { Bell, Bot, CheckCircle2, RefreshCw, Server } from '@lucide/vue'
import { useOnboardingStore, type BotConfiguration, type NotificationConfiguration, type OnboardingStepName, type OnboardingStepStatus } from '../onboarding'
import { safeReturnPath } from '../router'
import OperationPanel from '../components/OperationPanel.vue'

const NotificationsView = defineAsyncComponent(() => import('./NotificationsView.vue'))
const BotsView = defineAsyncComponent(() => import('./BotsView.vue'))
const router = useRouter()
const route = useRoute()
const onboarding = useOnboardingStore()
const destination = computed(() => safeReturnPath(route.query.return))

const heading = ref<HTMLElement | null>(null)
const notificationBusy = ref(false)
const botBusy = ref(false)

const stepMeta: Record<OnboardingStepName, { label: string; icon: typeof Bell; detail: string }> = {
  notification: {
    label: '通知推送',
    icon: Bell,
    detail: '跳过只表示暂不配置，不会开启或测试任何推送通道。',
  },
  bots: {
    label: '机器人接入',
    icon: Bot,
    detail: '跳过不会启用机器人。',
  },
}

const statusLabel: Record<OnboardingStepStatus, string> = {
  pending: '待处理',
  skipped: '已跳过',
  not_required: '无需处理',
  configured: '已配置',
}

const steps = computed(() => (['notification', 'bots'] as const).map((key) => ({
  key,
  label: stepMeta[key].label,
  icon: stepMeta[key].icon,
  status: onboarding.state ? onboarding.state[key].status : 'pending' as OnboardingStepStatus,
})))

const current = computed<OnboardingStepName>(() => onboarding.nextStep ?? 'bots')
const meta = computed(() => stepMeta[current.value])
const isLastStep = computed(() => current.value === 'bots')
const actionLabel = computed(() => isLastStep.value ? '跳过并完成' : '跳过并继续')
const loading = computed(() => onboarding.phase === 'loading' || onboarding.phase === 'idle')
const canSkip = computed(() => onboarding.phase === 'ready' && onboarding.nextStep !== null && !onboarding.busy && !notificationBusy.value && !botBusy.value && !onboarding.uncertain)
const notificationAvailable = computed(() => current.value === 'notification' && onboarding.state?.notification.configuration_available === true)
const botAvailable = computed(() => current.value === 'bots')
const showRecovery = computed(() => onboarding.phase === 'error' || onboarding.phase === 'blocked')
const missingApi = computed(() => onboarding.phase === 'error' && onboarding.error.includes('没有首次配置接口'))

async function retry(): Promise<void> {
  await onboarding.load()
}

async function skipCurrent(): Promise<void> {
  const step = onboarding.nextStep
  if (!step || !canSkip.value) return
  const next = await onboarding.skip(step)
  if (next?.complete) {
    await router.replace(destination.value)
    return
  }
  if (next) {
    await nextTick()
    heading.value?.focus()
  }
}
async function configureNotification(configuration: NotificationConfiguration): Promise<void> {
  const next = await onboarding.configureNotification(configuration)
  if (next) { await nextTick(); heading.value?.focus() }
}
async function configureBots(configuration: BotConfiguration): Promise<void> {
  const next = await onboarding.configureBots(configuration)
  if (next) { await nextTick(); heading.value?.focus() }
}
onBeforeRouteLeave(() => !onboarding.busy && !notificationBusy.value && !botBusy.value)

watch(() => onboarding.complete, (done) => {
  if (done) void router.replace(destination.value)
})

onMounted(() => {
  if (onboarding.phase === 'idle') void onboarding.load()
})
</script>

<template>
  <main class="onboarding-page">
    <div class="onboarding-brand">
      <Server :size="22" aria-hidden="true" />
      <span>FLS Go</span>
    </div>

    <section class="onboarding-surface" :class="{ 'onboarding-surface--notification': notificationAvailable || botAvailable }" :aria-busy="loading || onboarding.busy">
      <p class="onboarding-kicker">首次配置</p>
      <h1 ref="heading" class="onboarding-title" tabindex="-1">{{ meta.label }}</h1>

      <ol class="phase-nav" aria-label="首次配置步骤">
        <li
          v-for="(step, index) in steps"
          :key="step.key"
          class="phase-item"
          :class="{ 'is-current': step.key === current && !onboarding.complete, 'is-done': step.status !== 'pending' }"
        >
          <span class="phase-index" aria-hidden="true">{{ index + 1 }}</span>
          <span class="phase-text">
            <span class="phase-label">{{ step.label }}</span>
            <span class="phase-status" :data-status="step.status">{{ statusLabel[step.status] }}</span>
          </span>
        </li>
      </ol>

      <p v-if="loading" class="onboarding-note" role="status">正在加载首次配置状态。</p>

      <template v-else-if="onboarding.complete">
        <p class="onboarding-note onboarding-note--done" role="status">
          <CheckCircle2 :size="18" aria-hidden="true" />
          首次配置步骤已完成。
        </p>
        <div class="onboarding-actions">
          <RouterLink class="onboarding-primary" :to="destination">进入面板</RouterLink>
        </div>
      </template>

      <template v-else>
        <p class="onboarding-detail">{{ meta.detail }}</p>

        <p v-if="onboarding.notice" class="onboarding-note" role="status">{{ onboarding.notice }}</p>

        <div v-if="showRecovery" class="onboarding-alert" role="alert">
          <p>{{ onboarding.error }}</p>
          <p v-if="onboarding.uncertain" class="onboarding-request">
            待确认的操作 <code>{{ onboarding.uncertain.request_id }}</code>
            <RouterLink :to="{ name: 'operations', query: { request_id: onboarding.uncertain.request_id } }">查看操作记录</RouterLink>
          </p>
          <details v-if="onboarding.uncertain"><summary>操作记录</summary><OperationPanel :request-id="onboarding.uncertain.request_id" :record-reference="false" /></details>
          <p v-else-if="missingApi" class="onboarding-request">
            <RouterLink :to="destination">直接进入面板</RouterLink>
          </p>
        </div>

        <fieldset v-if="notificationAvailable" class="notification-flow" :disabled="onboarding.phase !== 'ready' || onboarding.busy || Boolean(onboarding.uncertain)">
          <NotificationsView onboarding :disabled="onboarding.phase !== 'ready' || onboarding.busy || Boolean(onboarding.uncertain)" @configure="configureNotification" @busy-change="notificationBusy = $event" />
        </fieldset>

        <fieldset v-if="botAvailable" class="notification-flow" :disabled="onboarding.phase !== 'ready' || onboarding.busy || Boolean(onboarding.uncertain)">
          <BotsView onboarding :configuration-available="onboarding.state?.bots.configuration_available === true" :disabled="onboarding.phase !== 'ready' || onboarding.busy || Boolean(onboarding.uncertain)" @configure="configureBots" @busy-change="botBusy = $event" />
        </fieldset>

        <div class="onboarding-actions">
          <button
            type="button"
            class="primary-button onboarding-primary"
            :disabled="!canSkip"
            @click="skipCurrent"
          >
            <RefreshCw v-if="onboarding.busy" :size="16" class="onboarding-spin" aria-hidden="true" />
            {{ onboarding.busy ? '正在跳过' : actionLabel }}
          </button>
          <button v-if="showRecovery" type="button" class="onboarding-secondary" :disabled="onboarding.busy" @click="retry">
            重新加载状态
          </button>
        </div>

      </template>
    </section>
  </main>
</template>

<style scoped>
.onboarding-page {
  min-height: 100vh;
  min-height: 100dvh;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: var(--grid-6, 24px);
  padding: 32px 16px;
  box-sizing: border-box;
  overflow-x: hidden;
}

.onboarding-brand {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  color: #202124;
  font-size: 15px;
  font-weight: 600;
}

.onboarding-surface {
  width: 100%;
  max-width: 520px;
  padding: 28px 24px 24px;
  box-sizing: border-box;
}
.onboarding-surface--notification { max-width: 960px; }
.notification-flow { border: 0; min-width: 0; padding: 24px 0 0; margin: 0; }

.onboarding-kicker {
  margin: 0 0 4px;
  color: #6b6f76;
  font-size: 12px;
  font-weight: 600;
  letter-spacing: 0;
}

.onboarding-title {
  margin: 0 0 20px;
  color: #202124;
  font-size: 24px;
  line-height: 32px;
  font-weight: 600;
}

.onboarding-title:focus {
  outline: none;
}

.onboarding-title:focus-visible {
  outline: 2px solid #057a65;
  outline-offset: 4px;
  border-radius: 4px;
}

.phase-nav {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
  margin: 0 0 20px;
  padding: 0;
  list-style: none;
}

.phase-item {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  padding: 10px 12px;
  border: 1px solid #e3e5e8;
  border-radius: 8px;
  background: #fafafa;
}

.phase-item.is-current {
  border-color: #057a65;
  background: #f1f8f6;
}

.phase-index {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: none;
  width: 24px;
  height: 24px;
  border-radius: 50%;
  background: #eceef0;
  color: #4a4d52;
  font-size: 12px;
  font-weight: 600;
}

.phase-item.is-current .phase-index {
  background: #057a65;
  color: #ffffff;
}

.phase-item.is-done .phase-index {
  background: #d9ebe6;
  color: #04614f;
}

.phase-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.phase-label {
  color: #202124;
  font-size: 14px;
  line-height: 20px;
  font-weight: 500;
  overflow-wrap: anywhere;
}

.phase-status {
  color: #6b6f76;
  font-size: 12px;
  line-height: 16px;
}

.phase-status[data-status='skipped'],
.phase-status[data-status='not_required'] {
  color: #04614f;
}

.onboarding-detail {
  margin: 0 0 16px;
  color: #3c4046;
  font-size: 14px;
  line-height: 22px;
  text-wrap: pretty;
}

.onboarding-note {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 16px;
  padding: 10px 12px;
  border-radius: 8px;
  background: #f2f7f5;
  color: #04614f;
  font-size: 13px;
  line-height: 20px;
}

.onboarding-note--done {
  background: #eef7f3;
}

.onboarding-alert {
  margin: 0 0 16px;
  padding: 12px;
  border: 1px solid #e7c4c4;
  border-radius: 8px;
  background: #fdf4f4;
  color: #8f2222;
  font-size: 13px;
  line-height: 20px;
}

.onboarding-alert p {
  margin: 0;
}

.onboarding-request {
  margin-top: 6px !important;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 6px;
}

.onboarding-request code {
  font-family: var(--ui-font-mono, ui-monospace, monospace);
  font-size: 12px;
  overflow-wrap: anywhere;
}

.onboarding-request a {
  color: #057a65;
  font-weight: 600;
}

.onboarding-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 4px;
}

.onboarding-primary {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  min-height: 44px;
  padding: 8px 16px;
  border: 1px solid #057a65;
  border-radius: 8px;
  background: #057a65;
  color: #ffffff;
  font-size: 15px;
  font-weight: 600;
  text-decoration: none;
  cursor: pointer;
}

.onboarding-primary:hover:not(:disabled) {
  background: #056451;
  border-color: #056451;
}

.onboarding-primary:active:not(:disabled) {
  transform: translateY(1px);
}

.onboarding-primary:disabled {
  background: #c6cdcb;
  border-color: #c6cdcb;
  cursor: not-allowed;
}

.onboarding-primary:focus-visible,
.onboarding-secondary:focus-visible {
  outline: 2px solid #057a65;
  outline-offset: 2px;
}

.onboarding-secondary {
  min-height: 44px;
  padding: 8px 16px;
  border: 1px solid #d5d8dc;
  border-radius: 8px;
  background: #ffffff;
  color: #3c4046;
  font-size: 15px;
  font-weight: 500;
  cursor: pointer;
}

.onboarding-secondary:hover:not(:disabled) {
  background: #f4f5f6;
}

.onboarding-secondary:active:not(:disabled) {
  transform: translateY(1px);
}

.onboarding-secondary:disabled {
  color: #9aa0a6;
  cursor: not-allowed;
}

.onboarding-spin {
  animation: onboarding-spin 0.9s linear infinite;
}

@keyframes onboarding-spin {
  to {
    transform: rotate(360deg);
  }
}

@media (prefers-reduced-motion: reduce) {
  .onboarding-spin {
    animation: none;
  }

  .onboarding-primary:active:not(:disabled),
  .onboarding-secondary:active:not(:disabled) {
    transform: none;
  }
}

@media (max-width: 420px) {
  .onboarding-page {
    justify-content: flex-start;
    padding: 24px 12px;
  }

  .onboarding-surface {
    padding: 20px 16px;
  }

  .phase-nav {
    grid-template-columns: minmax(0, 1fr);
  }

  .onboarding-actions > * {
    flex: 1 1 100%;
  }
}
</style>
