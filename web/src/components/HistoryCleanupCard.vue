<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Trash2 } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { getCleanupSettings, runCleanupNow, saveCleanupSettings, type CleanupResult, type CleanupSettings } from '../cleanup'
import { useSessionStore } from '../session'
import ToastStack from './ToastStack.vue'

const session = useSessionStore()
const settings = ref<CleanupSettings | null>(null)
const days = ref(0)
const loading = ref(false)
const saving = ref(false)
const running = ref(false)
const error = ref('')
const notice = ref('')
let saved = 0

const dirty = computed(() => days.value !== saved)
const validDays = computed(() => Number.isInteger(days.value) && days.value >= 0 && days.value <= 3650)
const last = computed<CleanupResult | null>(() => settings.value?.last_result ?? null)

function message(cause: unknown): string {
  if (cause instanceof ApiError) {
    if (cause.code === 'stale_revision') return '清理设置已在别处更新，请刷新后再保存。'
    if (cause.code === 'cleanup_disabled') return cause.message
    return cause.message
  }
  return '无法完成清理设置操作，请稍后重试。'
}

async function load() {
  if (!session.authenticated) return
  loading.value = true
  error.value = ''
  try {
    const value = await getCleanupSettings()
    settings.value = value
    days.value = value.history_days
    saved = value.history_days
  } catch (cause) { error.value = message(cause) }
  finally { loading.value = false }
}

async function save() {
  if (saving.value || !settings.value || !validDays.value) return
  saving.value = true
  error.value = ''
  notice.value = ''
  try {
    const value = await saveCleanupSettings(days.value, settings.value.revision, newRequestRef())
    settings.value = value
    saved = value.history_days
    notice.value = days.value === 0 ? '已关闭自动清理（0 天）。' : `已保存：超过 ${days.value} 天的运行记录和后台作业会自动清理。`
  } catch (cause) { error.value = message(cause) }
  finally { saving.value = false }
}

async function runNow() {
  if (running.value || saving.value || !settings.value) return
  if (!validDays.value) return
  running.value = true
  error.value = ''
  notice.value = ''
  try {
    // 保存了未应用的修改再点立即清理，让用户看到的就是刚填的天数。
    if (dirty.value) await save()
    if (days.value <= 0) { error.value = '请先填写大于 0 的保留天数并保存，再执行立即清理。'; return }
    const result = await runCleanupNow(newRequestRef())
    notice.value = `已清理 ${result.runs_deleted} 条运行记录、${result.jobs_deleted} 个后台作业、${result.logs_deleted} 份日志（用时 ${result.duration_ms} ms）。`
    await load()
  } catch (cause) { error.value = message(cause) }
  finally { running.value = false }
}

watch(() => session.authenticated, authed => { if (authed) void load() }, { immediate: true })
onBeforeUnmount(() => {})
</script>

<template>
  <section class="cleanup-card" aria-labelledby="cleanup-title">
    <h2 id="cleanup-title" class="title-3">运行历史与作业清理</h2>
    <p class="caption-2">超过保留天数的运行记录（runs）、后台作业（jobs）及其关联日志会被自动清理。正在运行、排队中或结果未知的记录永远不删；任务定义本身不会被清理。</p>
    <div class="cleanup-row">
      <label for="history-days" class="body-6">保留天数</label>
      <input id="history-days" v-model.number="days" type="number" min="0" max="3650" step="1" inputmode="numeric" :disabled="loading || saving || running" aria-describedby="history-days-hint">
      <span id="history-days-hint" class="caption-2">0 表示关闭（默认）；每小时检查一次</span>
      <button class="button-sm" type="button" :disabled="loading || saving || running || !dirty || !validDays" @click="save">{{ saving ? '保存中' : '保存' }}</button>
      <button class="button-sm" type="button" :disabled="loading || saving || running || !validDays || days === 0" @click="runNow"><Trash2 :size="15" aria-hidden="true" />{{ running ? '清理中' : '立即清理一次' }}</button>
    </div>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="notice" class="cleanup-notice body-6" role="status">{{ notice }}</p></ToastStack>
    <p v-if="last" class="caption-2 cleanup-last">上次清理：{{ new Date(last.at).toLocaleString() }}，删除 {{ last.runs_deleted }} 条运行记录、{{ last.jobs_deleted }} 个后台作业、{{ last.logs_deleted }} 份日志。</p>
    <p v-else-if="settings" class="caption-2 cleanup-last">还没有执行过清理。</p>
  </section>
</template>

<style scoped>
.cleanup-card { display: grid; gap: 10px; min-width: 0; padding: 16px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); overflow-wrap: anywhere; }
.cleanup-card h2 { margin: 0; }
.cleanup-card p { margin: 0; }
.cleanup-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.cleanup-row input { width: 96px; min-height: 38px; }
.error { color: #a0263b; }
.cleanup-notice { color: #056451; }
.cleanup-last { color: var(--muted); }
</style>
