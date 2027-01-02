<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { RefreshCw } from '@lucide/vue'
import ModalCard from './ModalCard.vue'
import { actionMessage, ApiError, newRequestRef } from '../api'
import { msg } from '../i18n'
import { operationStateLabels } from '../operation-labels'
import { listReferences, saveReference, updateReference, ReferenceError } from '../references'
import { useSessionStore } from '../session'
import { listManifests, installManifest, cancelManifest, type Manifest, type ManifestJob, type ManifestPage } from '../subscription-manifests'

const props = defineProps<{ subscriptionId: string; name: string }>()
const session = useSessionStore()
const open = ref(false)
const page = ref<ManifestPage>()
const reviewing = ref<Manifest>()
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const uncertain = ref('')
const issues: Record<string, string> = {
  empty: '没有运行时依赖。', invalid: '清单格式有误，请修正后重新同步。', too_large: '清单过大，请拆分后重新同步。',
  unsupported: '仅支持包名和版本范围。请手动处理其他来源或安装选项。',
}
const active = (item: Manifest) => item.job?.status === 'running' || item.job?.status === 'queued'
const installing = computed(() => page.value?.items.some(active))
const retry = (item: Manifest) => item.job?.digest === item.digest && ['cancelled', 'partial', 'failed'].includes(item.job.status)
let read: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined

function stop() {
  clearTimeout(timer)
  read?.abort()
  loading.value = false
}
function close() {
  stop()
  open.value = false
  reviewing.value = undefined
  page.value = undefined
  error.value = ''
}
watch(() => [props.subscriptionId, session.instanceId, session.session], () => { close(); uncertain.value = '' })
onBeforeUnmount(close)

function jobLabel(job: ManifestJob) {
  if (job.status === 'running' || job.status === 'queued') {
    if (job.cancel_requested) return msg('已请求取消')
    if (job.progress?.phase === 'preparing') return msg('准备安装')
    if (job.progress?.phase === 'installing') return msg('正在安装依赖')
  }
  if (job.code === 'install_cancelled') return msg('安装中止，部分软件包可能已更改。')
  if (job.status === 'unknown') return msg('请先核对上次安装结果。')
  if (job.status === 'failed' || job.status === 'partial') return actionMessage(job.code) ?? msg(job.message || '依赖安装失败，请检查运行环境和软件源后重试。')
  return msg(operationStateLabels[job.status] || '未知')
}

async function load() {
  stop()
  open.value = true
  reviewing.value = undefined
  const request = new AbortController()
  read = request
  loading.value = true
  error.value = ''
  try {
    const next = await listManifests(props.subscriptionId, request.signal)
    if (request.signal.aborted) return
    page.value = next
    if (installing.value) timer = setTimeout(load, 1500)
    const instance = session.instanceId
    const subject = session.session?.subject
    if (instance && subject) {
      const refs = listReferences(instance, subject)
      for (const { job } of next.items) {
        if (!job?.request_id) continue
        if (uncertain.value === job.request_id) uncertain.value = ''
        const ref = refs.find(item => item.request_id === job.request_id)
        if (ref && ref.status !== job.status) updateReference(instance, subject, job.request_id, { status: job.status })
      }
    }
  } catch (cause) {
    if (!request.signal.aborted) error.value = cause instanceof ReferenceError ? cause.message : msg('读取清单失败，请刷新重试。')
  } finally {
    if (!request.signal.aborted) loading.value = false
  }
}

async function submit(item: Manifest, cancel = false) {
  const instance = session.instanceId
  const subject = session.session?.subject
  const id = props.subscriptionId
  if (!instance || !subject || !page.value || writing.value || (cancel ? !item.job : reviewing.value !== item)) return
  stop()
  const reference = newRequestRef()
  const current = () => session.instanceId === instance && session.session?.subject === subject && props.subscriptionId === id
  const environment = page.value.environment
  try {
    saveReference(instance, subject, { ...reference, target: cancel ? 'jobs.cancel' : 'subscriptions.install', status: 'pending' })
  } catch (cause) {
    error.value = cause instanceof ReferenceError ? cause.message : msg('无法保存操作记录，请检查浏览器存储空间后再试。')
    return
  }
  writing.value = true
  reviewing.value = undefined
  uncertain.value = ''
  try {
    const op = cancel && item.job ? await cancelManifest(item.job, reference) : (await installManifest(id, item, environment, reference)).operation
    updateReference(instance, subject, reference.request_id, { operation_id: op.id, status: op.state })
    if (current() && open.value) await load()
  } catch (cause) {
    const rejected = cause instanceof ApiError && cause.kind !== 'unknown'
    try { updateReference(instance, subject, reference.request_id, { status: rejected ? 'rejected' : 'unknown' }) } catch { /* retain pending reference */ }
    if (!current()) return
    if (!rejected) uncertain.value = reference.request_id
    if (open.value) {
      await load()
      if (open.value && (rejected || uncertain.value)) error.value = cause instanceof ApiError && cause.kind === 'conflict'
        ? msg('确认安装前请刷新清单，并检查是否有其他安装或同步任务。') : cause instanceof Error ? cause.message : msg('还无法确认结果。请先查看操作记录，不要重复提交。')
    }
  } finally { writing.value = false }
}
</script>

<template>
  <button type="button" class="button-sm" @click="load">{{ msg('依赖清单') }}</button>
  <ModalCard v-if="open" :title="msg('依赖清单 · {name}', { name })" :close-label="msg('关闭')" @close="close">
    <section class="manifest-list body-6">
      <header>
        <strong v-if="page">{{ msg('目标环境：{environment}', { environment: page.environment === 'host' ? msg('本机') : page.environment }) }}</strong>
        <button type="button" class="icon-button" :aria-label="msg('刷新')" :disabled="loading || writing" @click="load"><RefreshCw :size="16" aria-hidden="true" /></button>
      </header>
      <p v-if="error" role="alert" class="error">{{ error }}</p>
      <p v-if="writing" role="status">{{ msg('正在提交安装请求') }}</p>
      <RouterLink v-if="uncertain" :to="`/operations?request_id=${uncertain}`" @click="close">{{ msg('查看原请求') }}</RouterLink>
      <p v-if="loading && !page" role="status">{{ msg('正在读取清单') }}</p>
      <p v-else-if="page && !page.items.length">{{ msg('同步后会在仓库根目录和 scripts 目录查找 requirements.txt 和 package.json。') }}</p>
      <p v-else-if="page">{{ msg('同步只复制文件。安装前请核对软件包和目标环境。') }}</p>
      <article v-for="item in page?.items" :key="item.path" :aria-label="item.path">
        <header>
          <strong>{{ item.path }}</strong>
          <span v-if="item.installed">{{ msg('此版本已安装') }}</span>
          <strong v-else-if="item.changed">{{ msg('上次安装后有变更') }}</strong>
        </header>
        <p v-if="item.issue">{{ msg(issues[item.issue] ?? '清单格式有误，请修正后重新同步。') }}</p>
        <details v-else :open="item === reviewing">
          <summary>{{ msg('查看 {count} 个软件包', { count: item.packages.length }) }}</summary>
          <code>{{ item.packages.join(', ') }}</code>
        </details>
        <div v-if="item.job" class="actions">
          <span v-if="item.job.digest !== item.digest">{{ msg('上个版本的安装记录') }}</span>
          <span role="status" :class="{ error: item.job.status === 'failed' }">{{ jobLabel(item.job) }}</span>
          <RouterLink v-if="item.job.request_id" :to="`/operations?request_id=${item.job.request_id}`" @click="close">{{ msg('查看原请求') }}</RouterLink>
          <button v-if="active(item)" type="button" class="button-sm" :disabled="writing || item.job.cancel_requested" @click="submit(item, true)">{{ msg('取消安装') }}</button>
        </div>
        <template v-if="item === reviewing">
          <p>{{ msg(item.runtime === 'python' ? '将修改当前 Python 环境。安装第三方软件包可能运行构建代码，请仅安装可信依赖。' : '仅安装 dependencies 到清单所在目录的 node_modules。禁用安装脚本，忽略仓库的锁文件和 npm 配置。') }}</p>
          <div class="actions">
            <button type="button" class="button-sm" @click="reviewing = undefined">{{ msg('取消') }}</button>
            <button type="button" class="button-sm primary" :disabled="writing" @click="submit(item)">{{ msg('确认安装') }}</button>
          </div>
        </template>
        <button v-else-if="!item.issue && !item.installed && item.job?.status !== 'unknown' && !active(item)" type="button" class="button-sm"
          :disabled="writing || installing || loading || !!error" @click="reviewing = item">{{ msg(retry(item) ? '重试安装' : '安装依赖') }}</button>
      </article>
    </section>
  </ModalCard>
</template>

<style scoped>
.manifest-list { min-width: 0; overflow-wrap: anywhere; }
header, .actions { display: flex; align-items: center; gap: 8px 12px; flex-wrap: wrap; }
header { justify-content: space-between; }
article { margin-top: 14px; padding-top: 14px; border-top: 1px solid var(--line); }
p, .actions, details { margin-block: 8px; }
summary { color: var(--primary-deep); cursor: pointer; padding-block: 6px; }
code { display: block; white-space: normal; max-height: 12rem; overflow-y: auto; }
header span { color: var(--ink-soft); }
</style>
