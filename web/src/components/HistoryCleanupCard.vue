<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Trash2 } from '@lucide/vue'
import { newRequestRef } from '../api'
import { cleanupErrorMessage, getCleanupSettings, runCleanupNow, saveCleanupSettings, validRetentionDays, type CleanupSettings } from '../cleanup'
import { locale, msg } from '../i18n'
import { useSessionStore } from '../session'
import ToastStack from './ToastStack.vue'

const session = useSessionStore()
const settings = ref<CleanupSettings | null>(null)
const days = ref(0)
const receiptDays = ref(0)
const loading = ref(false)
const saving = ref(false)
const running = ref(false)
const error = ref<(() => string) | null>(null)
const notice = ref<(() => string) | null>(null)
const busy = computed(() => loading.value || saving.value || running.value || !settings.value)
const dirty = computed(() => days.value !== settings.value?.history_days || receiptDays.value !== (settings.value?.receipt_days ?? 0))
const validDays = computed(() => validRetentionDays(days.value) && validRetentionDays(receiptDays.value))
const disabled = computed(() => days.value === 0 && receiptDays.value === 0)
const last = computed(() => settings.value?.last_result)
const capacity = computed(() => settings.value?.capacity)
const warning = computed(() => {
  const c = capacity.value
  if (!c) return ''
  const operationsFull = c.operations >= c.max_operations
  const requestsFull = c.requests >= c.max_requests
  if (operationsFull || requestsFull) {
    const limit = operationsFull && requestsFull ? msg('操作回执和请求映射已满') : operationsFull ? msg('操作回执已满') : msg('请求映射已满')
    return msg('{limit}，无法记录新操作。可立即归档符合条件的回执。', { limit })
  }
  if (c.operations >= c.max_operations * 0.9 || c.requests >= c.max_requests * 0.9) return msg('回执或请求映射用量已达 90%，请检查归档设置。')
  return ''
})

async function load() {
  if (!session.authenticated) return
  loading.value = true
  error.value = null
  try {
    const value = await getCleanupSettings()
    settings.value = value
    days.value = value.history_days
    receiptDays.value = value.receipt_days ?? 0
  } catch (cause) { error.value = () => cleanupErrorMessage(cause) }
  finally { loading.value = false }
}

async function save() {
  if (saving.value || !settings.value || !validDays.value) return false
  saving.value = true
  error.value = null
  notice.value = null
  try {
    const policy = settings.value.receipt_days === undefined ? days.value : { history_days: days.value, receipt_days: receiptDays.value }
    settings.value = await saveCleanupSettings(policy, settings.value.revision, newRequestRef())
    if (dirty.value) { error.value = () => msg('保留天数与保存结果不一致，请刷新后重试。'); return false }
    if (!running.value) {
      const { history_days, receipt_days } = settings.value
      notice.value = () => {
        if (!history_days && !receipt_days) return msg('已关闭自动清理。')
        const history = history_days ? msg('超过 {days} 天的运行记录和后台作业会自动清理。', { days: history_days }) : msg('已关闭历史清理。')
        return receipt_days ? `${history} ${msg('符合条件的回执将在 {days} 天后归档。', { days: receipt_days })}` : history
      }
    }
    return true
  } catch (cause) { error.value = () => cleanupErrorMessage(cause); return false }
  finally { saving.value = false }
}

async function runNow() {
  if (busy.value || !validDays.value || disabled.value) return
  running.value = true
  error.value = null
  notice.value = null
  try {
    if (dirty.value && !(await save())) return
    const result = await runCleanupNow(newRequestRef())
    notice.value = () => {
      const history = msg('已清理 {runs} 条运行记录、{jobs} 个后台作业、{logs} 份日志（用时 {duration} ms）。', { runs: result.runs_deleted, jobs: result.jobs_deleted, logs: result.logs_deleted, duration: result.duration_ms })
      return result.receipts_archived === undefined ? history : `${history} ${msg('归档 {count} 条回执。', { count: result.receipts_archived })}`
    }
    await load()
  } catch (cause) { error.value = () => cleanupErrorMessage(cause) }
  finally { running.value = false }
}

watch(() => session.authenticated, authed => { if (authed) void load() }, { immediate: true })
</script>

<template>
  <section class="cleanup-card" aria-labelledby="cleanup-title">
    <h2 id="cleanup-title" class="title-3">{{ msg('运行历史与作业清理') }}</h2>
    <p id="history-days-hint" class="caption-2">{{ msg('清理超过保留天数的运行记录、后台作业和关联日志。保留任务定义，以及排队中、运行中或结果未知的记录。') }}</p>
    <div class="cleanup-row">
      <label for="history-days" class="body-6">{{ msg('历史保留天数') }}</label>
      <input id="history-days" v-model.number="days" type="number" min="0" max="3650" step="1" inputmode="numeric" :disabled="busy" :aria-invalid="!validRetentionDays(days)" aria-describedby="history-days-hint retention-hint">
    </div>
    <template v-if="settings?.receipt_days !== undefined">
      <h3 class="body-6">{{ msg('操作回执归档') }}</h3>
      <p v-if="capacity" class="cleanup-row capacity body-6">
        <span>{{ msg('操作回执 {used} / {limit}', { used: capacity.operations, limit: capacity.max_operations }) }}</span>
        <span>{{ msg('请求映射 {used} / {limit}', { used: capacity.requests, limit: capacity.max_requests }) }}</span>
        <span>{{ msg('已归档 {count} 条', { count: capacity.archived }) }}</span>
      </p>
      <p v-if="warning" class="error body-6" role="status">{{ warning }}</p>
      <p id="receipt-days-hint" class="caption-2">{{ msg('仅归档超期、成功且无关联的回执。归档释放操作和请求名额，保留原始记录以供查询和防重，不释放磁盘空间。') }}</p>
      <div class="cleanup-row">
        <label for="receipt-days" class="body-6">{{ msg('回执保留天数') }}</label>
        <input id="receipt-days" v-model.number="receiptDays" type="number" min="0" max="3650" step="1" inputmode="numeric" :disabled="busy" :aria-invalid="!validRetentionDays(receiptDays)" aria-describedby="receipt-days-hint retention-hint">
      </div>
    </template>
    <p id="retention-hint" class="caption-2" :class="{ error: !validDays }">{{ msg('请输入 0 到 3650 的整数。0 表示关闭对应策略，每小时检查一次。') }}</p>
    <div class="cleanup-row">
      <button class="button-sm" type="button" :disabled="busy || !dirty || !validDays" @click="save">{{ saving ? msg('保存中') : msg('保存') }}</button>
      <button class="button-sm" type="button" :disabled="busy || !validDays || disabled" @click="runNow"><Trash2 :size="15" aria-hidden="true" />{{ running ? msg('清理中') : msg('立即清理一次') }}</button>
      <span v-if="dirty && settings && !disabled && validDays" class="caption-2">{{ msg('立即清理会先保存以上设置。') }}</span>
    </div>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error() }}</p><p v-if="notice" class="cleanup-notice body-6" role="status">{{ notice() }}</p></ToastStack>
    <p v-if="last" class="caption-2 cleanup-last">
      {{ msg('上次清理：{at}，删除 {runs} 条运行记录、{jobs} 个后台作业、{logs} 份日志。', { at: new Date(last.at).toLocaleString(locale), runs: last.runs_deleted, jobs: last.jobs_deleted, logs: last.logs_deleted }) }}
      <template v-if="last.receipts_archived !== undefined"> {{ msg('归档 {count} 条回执。', { count: last.receipts_archived }) }}</template>
    </p>
    <p v-else-if="settings" class="caption-2 cleanup-last">{{ msg('还没有执行过清理。') }}</p>
  </section>
</template>

<style scoped>
.cleanup-card { display: grid; gap: 10px; min-width: 0; padding: 16px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); overflow-wrap: anywhere; }
.cleanup-card h2 { margin: 0; }
.cleanup-card h3 { margin: 4px 0 0; padding-top: 14px; border-top: 1px solid var(--line); font-weight: 600; }
.cleanup-card p { margin: 0; }
.cleanup-card .caption-2 { color: var(--ink-soft); }
.cleanup-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.capacity { column-gap: 20px; font-variant-numeric: tabular-nums; }
.cleanup-row input { width: 96px; min-height: 38px; }
.cleanup-card .error { color: #a0263b; }
.cleanup-notice { color: #056451; }
</style>
