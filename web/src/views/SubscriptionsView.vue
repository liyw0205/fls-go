<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { ChevronLeft, ChevronRight, ListChecks, Pencil, Play, Plus, RefreshCw, Trash2, X } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { useOperationSpin } from '../spin'
import { useSessionStore } from '../session'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import {
  createSubscription, deleteSubscription, emptySubscriptionInput, listSubscriptions, listSubscriptionTasks, syncSubscription, updateSubscription,
  type ManagedTask, type Subscription, type SubscriptionInput, type SubscriptionPage,
} from '../subscriptions'

const session = useSessionStore()
const result = ref<SubscriptionPage | null>(null)
const loading = ref(false)
const refreshing = ref(false)
const uiSpin = useOperationSpin(refreshing)
const error = ref('')
const notice = ref('')
const page = ref(1)
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const busyID = ref('')
const showForm = ref(false)
const editing = ref<Subscription | null>(null)
const form = reactive<SubscriptionInput>(emptySubscriptionInput())
const formError = ref('')
const saving = ref(false)
const deleting = ref<Subscription | null>(null)
const tasksFor = ref<Subscription | null>(null)
const tasks = ref<ManagedTask[]>([])
const tasksLoading = ref(false)
const tasksError = ref('')
const pending = ref<StoredReference | null>(null)
const syncReference = ref<StoredReference | null>(null)
const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])
let controller: AbortController | null = null
let generation = 0

function message(cause: unknown, fallback: string) {
  if (cause instanceof ApiError || cause instanceof ReferenceError) return cause.message
  return fallback
}
function scope() {
  return session.instanceId && session.session ? { instance: session.instanceId, subject: session.session.subject } : null
}
function reloadReferences() {
  const value = scope()
  if (!value) { pending.value = null; syncReference.value = null; return }
  try {
    const refs = listReferences(value.instance, value.subject).filter(item => item.target?.startsWith('subscriptions.'))
    pending.value = refs.filter(item => ['subscriptions.create', 'subscriptions.update', 'subscriptions.delete'].includes(item.target ?? '')
      && unresolved.has(item.status ?? 'unknown')).at(-1) ?? null
    syncReference.value = refs.filter(item => item.target === 'subscriptions.sync' && unresolved.has(item.status ?? 'unknown')).at(-1) ?? null
  } catch {
    pending.value = null
    syncReference.value = null
  }
}
function onReferenceChange() {
  const previousSync = syncReference.value?.request_id
  const previousPending = pending.value?.request_id
  reloadReferences()
  if (previousSync && !syncReference.value || previousPending && !pending.value) void refresh()
}
const blocking = computed(() => Boolean(pending.value && unresolved.has(pending.value.status ?? 'unknown')))
function stop() {
  generation++
  controller?.abort()
  loading.value = false
}
function clearErrors() { error.value = ''; notice.value = '' }

async function refresh() {
  if (!session.authenticated) { refreshing.value = false; return }
  refreshing.value = true
  stop()
  const epoch = generation
  const request = new AbortController()
  controller = request
  const instance = session.instanceId
  const snapshot = session.session
  const valid = () => epoch === generation && !request.signal.aborted && session.authenticated && instance === session.instanceId && snapshot === session.session
  loading.value = result.value === null
  error.value = ''
  try {
    const value = await listSubscriptions(page.value, 20, request.signal)
    if (!valid()) return
    result.value = value
    if (value.total > 0 && !value.items.length && page.value <= Math.ceil(value.total / 20)) throw new ApiError('read_error')
    if (page.value > pages.value) { page.value = pages.value; return }
  } catch (cause) {
    if (valid()) error.value = message(cause, '无法加载订阅列表，请稍后重试。')
  } finally {
    if (valid()) { loading.value = false; refreshing.value = false }
  }
}
function changePage(next: number) {
  if (next < 1 || next > pages.value || next === page.value) return
  page.value = next
  void refresh()
}
function foreground() { if (document.visibilityState === 'visible') void refresh() }
watch(page, () => { clearErrors() })
watch([() => session.instanceId, () => session.session], () => {
  stop()
  result.value = null
  page.value = 1
  showForm.value = false
  editing.value = null
  deleting.value = null
  tasksFor.value = null
  clearErrors()
  reloadReferences()
  if (session.authenticated) void refresh()
}, { flush: 'sync' })
onMounted(() => {
  document.addEventListener('visibilitychange', foreground)
  window.addEventListener('pageshow', foreground)
  reloadReferences()
  void refresh()
})
onActivated(() => { void refresh() })
onBeforeUnmount(() => {
  stop()
  document.removeEventListener('visibilitychange', foreground)
  window.removeEventListener('pageshow', foreground)
})

function inputOf(item: Subscription): SubscriptionInput {
  return {
    name: item.name, repository_url: item.repository_url, ref: item.ref, target_dir: item.target_dir, cron: item.cron,
    whitelist: item.whitelist, blacklist: item.blacklist, dependence: item.dependence, extensions: item.extensions, use_task_json: item.use_task_json,
    auto_add: item.auto_add, auto_remove: item.auto_remove, enabled: item.enabled, task_enabled: item.task_enabled,
    collection_id: item.collection_id, proxy_id: item.proxy_id, remark: item.remark,
  }
}
function openCreate() {
  editing.value = null
  Object.assign(form, emptySubscriptionInput())
  formError.value = ''
  showForm.value = true
}
function openEdit(item: Subscription) {
  editing.value = item
  Object.assign(form, inputOf(item))
  formError.value = ''
  showForm.value = true
}
function closeForm() {
  if (saving.value) return
  showForm.value = false
  editing.value = null
  formError.value = ''
}
async function save() {
  if (saving.value || blocking.value) return
  if (!form.name.trim() || !form.repository_url.trim() || !form.target_dir.trim()) {
    formError.value = '请填写名称、仓库地址和目标目录。'
    return
  }
  const value = scope()
  if (!value) return
  const target = editing.value ? 'subscriptions.update' : 'subscriptions.create'
  const reference: StoredReference = { ...newRequestRef(), target, status: 'unknown' }
  try { saveReference(value.instance, value.subject, reference) }
  catch (cause) { formError.value = message(cause, '无法保存操作记录，请检查浏览器存储后再试。'); return }
  pending.value = reference
  saving.value = true
  formError.value = ''
  try {
    const payload: SubscriptionInput = { ...form, name: form.name.trim(), repository_url: form.repository_url.trim(), target_dir: form.target_dir.trim() }
    const saved = editing.value
      ? await updateSubscription(editing.value, payload, reference)
      : await createSubscription(payload, reference)
    try { updateReference(value.instance, value.subject, reference.request_id, { status: 'succeeded' }) } catch { /* keep the stored reference as-is */ }
    showForm.value = false
    editing.value = null
    pending.value = null
    notice.value = `已保存订阅「${saved.name}」。`
    await refresh()
  } catch (cause) {
    formError.value = message(cause, '无法保存订阅，请检查填写内容后重试。')
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try {
        updateReference(value.instance, value.subject, reference.request_id, { status: 'rejected' })
        pending.value = { ...reference, status: 'rejected' }
      } catch { /* keep the unknown reference for explicit recovery */ }
    }
  } finally {
    saving.value = false
  }
}
async function sync(item: Subscription) {
  if (busyID.value) return
  const value = scope()
  if (!value) return
  busyID.value = item.id
  clearErrors()
  const reference: StoredReference = { ...newRequestRef(), target: 'subscriptions.sync', status: 'unknown' }
  try { saveReference(value.instance, value.subject, reference) }
  catch (cause) { error.value = message(cause, '无法保存操作记录，请检查浏览器存储后再试。'); busyID.value = ''; return }
  syncReference.value = reference
  try {
    const submission = await syncSubscription(item.id, reference)
    try {
      updateReference(value.instance, value.subject, reference.request_id, {
        status: submission.operation.state, operation_id: submission.operation.id,
      })
    } catch { /* keep the unknown reference for explicit recovery */ }
    reloadReferences()
    notice.value = `已提交「${item.name}」的同步任务（${submission.job.status === 'queued' ? '排队中' : submission.job.status}），完成后刷新即可查看结果。`
    await refresh()
  } catch (cause) {
    error.value = message(cause, '无法提交同步任务，请稍后重试。')
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try {
        updateReference(value.instance, value.subject, reference.request_id, { status: 'rejected' })
        syncReference.value = { ...reference, status: 'rejected' }
      } catch { /* keep the unknown reference for explicit recovery */ }
    }
  } finally {
    busyID.value = ''
  }
}
function askDelete(item: Subscription) {
  deleting.value = item
  error.value = ''
  notice.value = ''
}
async function confirmDelete() {
  const target = deleting.value
  if (!target || busyID.value || blocking.value) return
  const value = scope()
  if (!value) return
  const reference: StoredReference = { ...newRequestRef(), target: 'subscriptions.delete', status: 'unknown' }
  try { saveReference(value.instance, value.subject, reference) }
  catch (cause) { deleting.value = null; error.value = message(cause, '无法保存操作记录，请检查浏览器存储后再试。'); return }
  pending.value = reference
  busyID.value = target.id
  try {
    const receipt = await deleteSubscription(target, reference)
    try { updateReference(value.instance, value.subject, reference.request_id, { status: 'succeeded' }) } catch { /* keep the stored reference as-is */ }
    deleting.value = null
    pending.value = null
    notice.value = receipt.tasks_retained ? `已删除订阅「${target.name}」，由它创建的任务已保留。` : `已删除订阅「${target.name}」。`
    await refresh()
  } catch (cause) {
    deleting.value = null
    error.value = message(cause, '无法删除订阅，请稍后重试。')
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try {
        updateReference(value.instance, value.subject, reference.request_id, { status: 'rejected' })
        pending.value = { ...reference, status: 'rejected' }
      } catch { /* keep the unknown reference for explicit recovery */ }
    }
  } finally {
    busyID.value = ''
  }
}
async function openTasks(item: Subscription) {
  tasksFor.value = item
  tasks.value = []
  tasksError.value = ''
  tasksLoading.value = true
  try {
    tasks.value = (await listSubscriptionTasks(item.id)).items
  } catch (cause) {
    tasksError.value = message(cause, '无法加载托管任务，请稍后重试。')
  } finally {
    tasksLoading.value = false
  }
}
function closeTasks() {
  tasksFor.value = null
  tasks.value = []
  tasksError.value = ''
}
function statusLabel(value: string) {
  switch (value) {
    case 'success': return '上次同步成功'
    case 'partial': return '上次同步部分完成'
    case 'failed': return '上次同步失败'
    case 'busy': return '上次同步因任务占用跳过'
    default: return '尚未同步'
  }
}
</script>

<template>
  <section class="subscriptions-page" aria-labelledby="subscriptions-title" :aria-busy="loading">
    <div class="section-heading">
      <h1 id="subscriptions-title" class="heading-6">订阅管理</h1>
      <div class="subscription-actions">
        <button type="button" class="button-sm" :disabled="blocking" @click="openCreate"><Plus :size="18" aria-hidden="true" />新建订阅</button>
        <button type="button" class="icon-button" title="刷新订阅" aria-label="刷新订阅" :disabled="loading" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <p v-if="notice" class="body-6 notice" role="status">{{ notice }}</p>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <div v-if="pending && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      上次订阅操作结果尚未确认，请先核对原请求，不要重复提交
      <OperationPanel compact :request-id="pending.request_id" @reference-change="onReferenceChange" />
    </div>
    <div v-if="syncReference" class="body-6" role="status">
      最近一次同步任务仍在处理，请查看进度
      <OperationPanel compact :request-id="syncReference.request_id" @reference-change="onReferenceChange" />
    </div>
    <p v-if="loading" class="body-6" role="status">正在加载订阅</p>
    <template v-else-if="result">
      <p v-if="!result.items.length" class="body-6">还没有订阅。新建订阅后，面板会按定时规则拉取仓库并自动增删任务。</p>
      <ul class="subscription-list" aria-label="订阅列表">
        <li v-for="item in result.items" :key="item.id">
          <div class="subscription-main">
            <div class="subscription-heading">
              <h2 class="title-3">{{ item.name }}</h2>
              <span class="badge" :class="item.enabled ? 'badge-on' : 'badge-off'">{{ item.enabled ? '已启用' : '已停用' }}</span>
              <span class="badge" :class="item.last_status === 'failed' ? 'badge-off' : 'badge-on'">{{ statusLabel(item.last_status) }}</span>
            </div>
            <p class="body-6 mono">{{ item.repository_url }}</p>
            <p class="body-6">目标目录：<span class="mono">{{ item.target_dir }}</span> · 分支/引用：{{ item.ref || '默认' }} · 扩展名：{{ item.extensions || '不限' }}</p>
            <p class="body-6">定时：<span class="mono">{{ item.cron || '仅手动同步' }}</span> · 托管任务：{{ item.task_count }} · 下次运行：{{ item.next_run_at ? new Date(item.next_run_at).toLocaleString() : '—' }}</p>
            <p class="body-6">上次同步：{{ item.last_synced_at ? new Date(item.last_synced_at).toLocaleString() : '尚未同步' }}{{ item.last_message ? ' · ' + item.last_message : '' }}</p>
            <p v-if="item.remark" class="body-6 pre-wrap">{{ item.remark }}</p>
          </div>
          <div class="subscription-buttons">
            <button type="button" class="button-sm" :disabled="busyID === item.id || blocking" @click="sync(item)"><Play :size="16" aria-hidden="true" />立即同步</button>
            <button type="button" class="button-sm" @click="openTasks(item)"><ListChecks :size="16" aria-hidden="true" />托管任务</button>
            <button type="button" class="icon-button" :aria-label="`编辑订阅 ${item.name}`" title="编辑订阅" :disabled="blocking" @click="openEdit(item)"><Pencil :size="18" aria-hidden="true" /></button>
            <button type="button" class="icon-button" :aria-label="`删除订阅 ${item.name}`" title="删除订阅" :disabled="blocking" @click="askDelete(item)"><Trash2 :size="18" aria-hidden="true" /></button>
          </div>
        </li>
      </ul>
      <nav class="subscription-pagination body-6" aria-label="订阅分页">
        <span>共 {{ result.total }} 项，第 {{ page }} / {{ pages }} 页</span>
        <button type="button" class="icon-button" title="上一页" aria-label="上一页" :disabled="page <= 1" @click="changePage(page - 1)"><ChevronLeft aria-hidden="true" /></button>
        <button type="button" class="icon-button" title="下一页" aria-label="下一页" :disabled="page >= pages" @click="changePage(page + 1)"><ChevronRight aria-hidden="true" /></button>
      </nav>
    </template>

    <Teleport to="body">
      <div v-if="showForm" class="dialog-backdrop" @click.self="closeForm">
        <section class="dialog-panel" role="dialog" aria-modal="true" aria-labelledby="subscription-form-title">
          <header>
            <h2 id="subscription-form-title" class="heading-6">{{ editing ? '编辑订阅' : '新建订阅' }}</h2>
            <button type="button" class="icon-button" aria-label="关闭" title="关闭" :disabled="saving" @click="closeForm"><X :size="18" aria-hidden="true" /></button>
          </header>
          <form class="subscription-form" @submit.prevent="save">
            <label class="field"><span>名称</span><input v-model="form.name" type="text" maxlength="200" required placeholder="例如：签到脚本合集" /></label>
            <label class="field"><span>仓库地址</span><input v-model="form.repository_url" type="text" maxlength="4096" required placeholder="https://github.com/user/repo.git" /></label>
            <div class="form-row">
              <label class="field"><span>分支 / 引用</span><input v-model="form.ref" type="text" maxlength="200" placeholder="留空使用默认分支" /></label>
              <label class="field"><span>目标目录（脚本目录下）</span><input v-model="form.target_dir" type="text" maxlength="1000" required placeholder="例如：demo" /></label>
            </div>
            <div class="form-row">
              <label class="field"><span>定时规则（cron）</span><input v-model="form.cron" type="text" maxlength="100" placeholder="例如：0 8 * * *，留空仅手动同步" /></label>
              <label class="field"><span>脚本扩展名</span><input v-model="form.extensions" type="text" maxlength="2000" placeholder="例如：py,js,sh" /></label>
            </div>
            <p class="body-6 form-hint">这里的星期按面板规则：0 为周一；仓库脚本声明的青龙定时（0/7 为周日、带 <code>?</code>）会自动换算。</p>
            <div class="form-row">
              <label class="field"><span>白名单（正则，可空）</span><input v-model="form.whitelist" type="text" maxlength="2000" placeholder="任务名匹配才纳入" /></label>
              <label class="field"><span>黑名单（正则，可空）</span><input v-model="form.blacklist" type="text" maxlength="2000" placeholder="任务名匹配则排除" /></label>
            </div>
            <label class="field"><span>依赖文件（正则，可空）</span><input v-model="form.dependence" type="text" maxlength="2000" placeholder="命中的文件照常复制但不生成任务，对应青龙 ql repo 的依赖文件参数" /></label>
            <label class="field"><span>备注</span><textarea v-model="form.remark" rows="2" maxlength="2000" /></label>
            <div class="form-checks">
              <label><input v-model="form.use_task_json" type="checkbox" />优先读取 tasks.json</label>
              <label><input v-model="form.auto_add" type="checkbox" />自动新增任务</label>
              <label><input v-model="form.auto_remove" type="checkbox" />自动删除已移除任务</label>
              <label><input v-model="form.enabled" type="checkbox" />启用定时同步</label>
              <label><input v-model="form.task_enabled" type="checkbox" />新建任务默认启用</label>
            </div>
            <p v-if="formError" class="error body-6" role="alert">{{ formError }}</p>
            <footer>
              <button type="button" :disabled="saving" @click="closeForm">取消</button>
              <button type="submit" class="primary-button" :disabled="saving || blocking">{{ saving ? '正在保存…' : '保存' }}</button>
            </footer>
          </form>
        </section>
      </div>
      <div v-if="tasksFor" class="dialog-backdrop" @click.self="closeTasks">
        <section class="dialog-panel" role="dialog" aria-modal="true" aria-labelledby="subscription-tasks-title">
          <header>
            <h2 id="subscription-tasks-title" class="heading-6">托管任务 · {{ tasksFor.name }}</h2>
            <button type="button" class="icon-button" aria-label="关闭" title="关闭" @click="closeTasks"><X :size="18" aria-hidden="true" /></button>
          </header>
          <p v-if="tasksLoading" class="body-6" role="status">正在加载托管任务</p>
          <p v-else-if="tasksError" class="error body-6" role="alert">{{ tasksError }}</p>
          <p v-else-if="!tasks.length" class="body-6">该订阅目前没有托管任务。</p>
          <ul v-else class="managed-tasks">
            <li v-for="task in tasks" :key="task.task_id">
              <RouterLink :to="`/tasks/${task.task_id}/edit`" class="title-4">{{ task.name }}</RouterLink>
              <p class="body-6">远端名称：{{ task.remote_name || '—' }} · 源文件：<span class="mono">{{ task.source_file || '—' }}</span></p>
              <p class="body-6">定时：<span class="mono">{{ task.cron || '无' }}</span> · {{ task.enabled ? '已启用' : '已停用' }}</p>
            </li>
          </ul>
        </section>
      </div>
    </Teleport>
    <ConfirmDialog v-if="deleting" title="删除订阅" :target="deleting.name" :version="String(deleting.revision)" confirm-label="删除订阅" :disabled="busyID === deleting.id" @cancel="deleting = null" @confirm="confirmDelete">
      <p class="body-6">删除后不再拉取该订阅；由它自动创建的任务会保留在任务列表中，不会被一并删除。</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.subscriptions-page { min-width: 0; }
.section-heading { align-items: flex-start; flex-wrap: wrap; }
.subscription-actions, .subscription-buttons, .subscription-pagination { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.subscription-list, .managed-tasks { list-style: none; padding: 0; margin: 16px 0 0; display: grid; gap: 12px; }
.subscription-list > li { display: flex; align-items: flex-start; flex-wrap: wrap; gap: 14px; padding: 18px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); box-shadow: 0 4px 14px rgba(61, 70, 115, .045); }
.subscription-main { min-width: 0; flex: 1 1 240px; }
.subscription-heading { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.subscription-main p { margin: 6px 0 0; overflow-wrap: anywhere; }
.badge { padding: 2px 8px; border-radius: 999px; font-size: 12px; line-height: 18px; }
.badge-on { color: #056451; background: #eaf5ef; }
.badge-off { color: #8a2c2c; background: #fbeaea; }
.pre-wrap { white-space: pre-wrap; }
.notice { color: #056451; overflow-wrap: anywhere; }
.subscription-pagination { margin-top: 24px; }
.subscription-pagination span { min-width: 0; flex: 1; }
.dialog-backdrop { position: fixed; inset: 0; z-index: 200; display: grid; align-items: center; justify-items: center; padding: 16px; background: rgb(32 33 36 / 35%); }
.dialog-panel { width: min(100%, 640px); max-height: calc(100dvh - 32px); overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; background: #fff; padding: 24px; border: 1px solid #dfe2e7; border-radius: 4px; }
.dialog-panel > header { display: flex; align-items: center; justify-content: space-between; gap: 16px; margin-bottom: 16px; }
.dialog-panel > header h2 { min-width: 0; overflow-wrap: anywhere; }
.subscription-form { display: grid; gap: 12px; }
.form-row { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 12px; }
.field { display: grid; gap: 4px; }
.field span { font-size: 12px; color: #60646c; }
.field input, .field textarea { min-width: 0; width: 100%; padding: 8px 10px; border: 1px solid #dfe2e7; border-radius: 6px; font: inherit; }
.form-hint { margin: 4px 0 0; color: #60646c; }
.form-checks { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 6px 12px; }
.form-checks label { display: flex; align-items: center; gap: 8px; min-height: 32px; }
.subscription-form footer { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 12px; margin-top: 8px; }
.managed-tasks > li { padding: 12px 0; border-bottom: 1px solid #dfe2e7; }
.managed-tasks p { margin: 4px 0 0; overflow-wrap: anywhere; }
</style>
