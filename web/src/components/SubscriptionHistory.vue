<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { ChevronLeft, ChevronRight, RefreshCw } from '@lucide/vue'
import { locale, msg } from '../i18n'
import { operationStateLabels } from '../operation-labels'
import { subscriptionMessage } from '../subscription-messages'
import { listSubscriptionHistory, type Subscription, type SyncHistoryItem, type SyncHistoryPage } from '../subscriptions'

const props = defineProps<{ subscription: Subscription; revision: number }>()
const emit = defineEmits<{ settled: [] }>()
const result = ref<SyncHistoryPage>()
const loading = ref(false)
const failed = ref(false)
const size = 10
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / size)))
const phases: Record<string, string> = { pull: '正在拉取仓库', discover: '正在查找脚本', reconcile: '正在更新托管任务' }
const sources: Record<string, string> = { tasks_json: 'tasks.json', qinglong: '青龙声明', scan: '目录扫描' }
const active = (item: SyncHistoryItem) => ['queued', 'running'].includes(item.status)
let controller: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined

function stop() {
  controller?.abort()
  clearTimeout(timer)
}
async function load(page = 1) {
  stop()
  const request = new AbortController()
  controller = request
  failed.value = false
  loading.value = true
  try {
    const next = await listSubscriptionHistory(props.subscription.id, page, size, request.signal)
    if (request.signal.aborted) return
    const wasActive = result.value?.items.some(active)
    result.value = next
    if (next.items.some(active)) timer = setTimeout(() => { void load(page) }, 2000)
    else if (wasActive) emit('settled')
  } catch {
    if (!request.signal.aborted) failed.value = true
  } finally {
    if (!request.signal.aborted) loading.value = false
  }
}
watch(() => [props.subscription.id, props.revision], () => { void load() }, { immediate: true })
onBeforeUnmount(stop)
</script>

<template>
  <section class="sync-history body-6" :aria-label="msg('同步历史 · {name}', { name: subscription.name })" :aria-busy="loading">
    <header>
      <h3 class="title-3">{{ msg('同步历史') }}</h3>
      <button class="icon-button" type="button" :aria-label="msg('刷新同步历史')" :disabled="loading" @click="load(result?.page)"><RefreshCw :size="16" aria-hidden="true" /></button>
    </header>
    <p v-if="failed" class="error" role="alert">{{ msg('无法加载同步历史，请刷新重试。') }}</p>
    <p v-else-if="!result" role="status">{{ msg('正在加载同步历史') }}</p>
    <p v-else-if="!result.items.length">{{ msg('暂无同步记录。点击立即同步可拉取仓库。') }}</p>
    <ol v-if="result?.items.length">
      <li v-for="item in result.items" :key="item.id">
        <div class="summary">
          <strong :class="{ error: item.status === 'failed' }">{{ msg(operationStateLabels[item.status] || '未知') }}</strong>
          <span>{{ msg(item.trigger === 'scheduled' ? '定时同步' : '手动同步') }}</span>
          <time :datetime="item.created_at">{{ new Date(item.created_at).toLocaleString(locale) }}</time>
          <RouterLink v-if="item.trigger === 'manual' && item.request_id" :to="`/operations?request_id=${item.request_id}`">
            {{ msg(active(item) && !item.cancel_requested ? '查看原请求并取消同步' : '查看原请求') }}
          </RouterLink>
        </div>
        <p v-if="active(item)" role="status">
          {{ msg(item.cancel_requested ? '已请求取消' : phases[item.progress?.phase ?? ''] || operationStateLabels[item.status] || '正在处理') }}
          <span v-if="item.progress?.found !== undefined">{{ msg('已发现 {count} 项', { count: item.progress.found }) }}</span>
        </p>
        <p v-if="item.message || item.code" :class="{ error: item.status === 'failed' }">{{ subscriptionMessage(item.message) }} <code>{{ item.code }}</code></p>
        <template v-if="item.result">
          <p>{{ msg('发现 {found}，匹配 {matched}，新增 {created}，更新 {updated}，删除 {deleted}，未变 {unchanged}', {
            found: item.result.found, matched: item.result.matched, created: item.result.created, updated: item.result.updated,
            deleted: item.result.deleted, unchanged: item.result.unchanged,
          }) }}</p>
          <p>{{ msg('过滤 {filtered}，依赖文件 {dependencies}，占用跳过 {busy}', { filtered: item.result.skipped, dependencies: item.result.dependence ?? 0, busy: item.result.busy_skipped }) }}</p>
          <details>
            <summary>{{ msg('同步明细') }}</summary>
            <p>{{ msg(sources[item.result.source] || item.result.source) }} · <code>{{ item.result.path }}</code></p>
            <p v-if="item.result.head">{{ msg('提交版本：') }}<code>{{ item.result.head }}</code></p>
            <p v-if="item.result.filtered_names?.length">{{ msg('已过滤：') }}{{ item.result.filtered_names.join(', ') }}</p>
            <p v-if="item.result.dependence_files?.length">{{ msg('只复制不建任务：') }}{{ item.result.dependence_files.join(', ') }}</p>
            <p v-if="item.result.busy_names?.length">{{ msg('占用跳过：') }}{{ item.result.busy_names.join(', ') }}</p>
          </details>
          <p v-for="(warning, index) in item.result.warnings" :key="index" class="warning">{{ msg('告警：') }}{{ subscriptionMessage(warning) }}</p>
        </template>
      </li>
    </ol>
    <nav v-if="result && pages > 1" :aria-label="msg('同步历史分页')">
      <span>{{ msg('共 {total} 项，第 {page} / {pages} 页', { total: result.total, page: result.page, pages }) }}</span>
      <button class="icon-button" type="button" :aria-label="msg('上一页')" :disabled="loading || result.page <= 1" @click="load(result.page - 1)"><ChevronLeft aria-hidden="true" /></button>
      <button class="icon-button" type="button" :aria-label="msg('下一页')" :disabled="loading || result.page >= pages" @click="load(result.page + 1)"><ChevronRight aria-hidden="true" /></button>
    </nav>
  </section>
</template>

<style scoped>
.sync-history { flex: 1 1 100%; min-width: 0; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
header, .summary, nav { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 14px; }
header, li, nav { border-top: 1px solid var(--line); padding-block: 12px; }
h3, ol, p { margin: 0; }
ol { list-style: none; padding: 0; }
time, details { color: var(--ink-soft); }
p, details { margin-top: 6px; }
summary { cursor: pointer; color: var(--primary-deep); width: fit-content; padding-block: 6px; }
.warning { color: #8a4c10; }
</style>
