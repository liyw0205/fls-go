<script setup lang="ts">
import { msg } from '../i18n'
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Download, RefreshCw, X } from '@lucide/vue'
import { ApiError } from '../api'
import { tailLogLines } from '../logs'
import { useDialogLayer } from './dialog-focus'

const props = defineProps<{ logId: string; title: string; live?: boolean }>()
const emit = defineEmits<{ close: [] }>()
const dialogLayer = useDialogLayer(() => emit('close'))

const text = ref('')
const output = ref<HTMLElement | null>(null)
const truncated = ref(false)
const loading = ref(false)
const error = ref('')
let controller: AbortController | null = null
let timer: ReturnType<typeof setTimeout> | undefined
let epoch = 0
let disposed = false

function message(cause: unknown) {
  if (cause instanceof ApiError && cause.kind === 'cancelled') return ''
  if (cause instanceof ApiError && cause.code === 'not_found') return '日志不存在，可能已被清理。'
  return cause instanceof ApiError ? cause.message : '无法读取运行日志。'
}

async function load(quiet = false) {
  if (!props.logId) {
    epoch++
    controller?.abort()
    text.value = ''
    truncated.value = false
    error.value = '本次运行尚未生成日志。'
    loading.value = false
    return
  }
  const run = ++epoch
  controller?.abort()
  const active = new AbortController()
  controller = active
  if (!quiet) {
    loading.value = true
    error.value = ''
  }
  try {
    const value = await tailLogLines(props.logId, 1200, active.signal)
    if (disposed || run !== epoch) return
    const el = output.value
    const follow = !el || el.scrollHeight - el.scrollTop - el.clientHeight < 32
    text.value = value.text
    if (follow && (props.live || value.truncated)) void nextTick(() => {
      if (output.value && run === epoch) output.value.scrollTop = output.value.scrollHeight
    })
    truncated.value = value.truncated
    error.value = ''
  } catch (cause) {
    if (disposed || run !== epoch) return
    if (!quiet || !text.value) error.value = message(cause)
  } finally {
    if (!disposed && run === epoch) loading.value = false
  }
}

function stopPolling() {
  if (timer) clearTimeout(timer)
  timer = undefined
}

function schedule() {
  stopPolling()
  if (!props.live || disposed || !props.logId) return
  timer = setTimeout(async () => {
    timer = undefined
    if (!props.live || disposed) return
    await load(true)
    schedule()
  }, 2000)
}

watch(() => props.logId, () => {
  epoch++
  controller?.abort()
  text.value = ''
  truncated.value = false
  error.value = ''
  void load()
  schedule()
}, { immediate: true })
watch(() => props.live, live => {
  schedule()
  if (!live) void load(true)
})
onBeforeUnmount(() => {
  disposed = true
  epoch++
  controller?.abort()
  stopPolling()
})
</script>

<template>
  <div class="dialog-overlay" @keydown.esc="emit('close')" @click.self="emit('close')">
    <section :ref="dialogLayer.dialog" class="dialog-card wide log-dialog" role="dialog" aria-modal="true" aria-labelledby="run-log-title" @keydown="dialogLayer.keydown">
      <header class="dialog-heading">
        <div>
          <p class="dialog-kicker">{{ msg('运行日志') }}</p>
          <h2 id="run-log-title" class="title-2">{{ title }}</h2>
        </div>
        <button class="icon-button" type="button" :aria-label="msg('关闭日志')" :title="msg('关闭日志')" @click="emit('close')"><X :size="18" aria-hidden="true" /></button>
      </header>
      <div class="dialog-body">
        <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
        <p v-if="truncated" class="caption-2">{{ msg('日志内容较长，仅显示末尾部分；完整内容可下载查看。') }}</p>
        <pre v-if="text" ref="output" class="run-log-text">{{ text }}</pre>
        <p v-else-if="loading" class="loading-state body-6" role="status">{{ msg('正在读取日志') }}</p>
        <p v-else-if="!error" class="caption-2">{{ msg('暂无日志输出。') }}</p>
      </div>
      <div class="dialog-actions">
        <a v-if="logId && !error" class="button-sm" :href="`/api/v1/logs/${logId}/download`" :title="msg('下载运行日志')"><Download :size="16" aria-hidden="true" />{{ msg('下载日志') }}</a>
        <span class="spacer"></span>
        <button class="button-sm" type="button" :disabled="loading" @click="load()"><RefreshCw :size="16" aria-hidden="true" />{{ msg('刷新') }}</button>
        <button class="button-sm" type="button" @click="emit('close')">{{ msg('关闭') }}</button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.log-dialog { min-height: 240px; }
.run-log-text { margin: 0; padding: 12px; max-height: 60dvh; overflow: auto; border: 1px solid var(--line); border-radius: 8px; background: #0f172a; color: #e2e8f0; font-size: 12px; line-height: 18px; white-space: pre-wrap; overflow-wrap: anywhere; }
@media (max-width: 640px) { .run-log-text { max-height: 50dvh; } }
</style>
