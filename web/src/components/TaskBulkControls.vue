<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { RefreshCw, Search } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import type { Task } from '../models'
import OperationPanel from './OperationPanel.vue'
import CollectionPicker from './CollectionPicker.vue'
import type { Collection } from '../collections'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import { isTaskBulkAction, previewTaskBulk, submitTaskBulk, taskBulkActions, type TaskBulkAction, type TaskBulkPreview, type TaskBulkSubmission } from '../task-bulk'

const props = defineProps<{ tasks: Task[]; collection?: Collection; actions?: readonly TaskBulkAction[] }>()
const action = defineModel<TaskBulkAction>('action', { required: true })
const emit = defineEmits<{ completed: [] }>()
const session = useSessionStore()
const router = useRouter()
const preview = ref<TaskBulkPreview | null>(null)
const previewAction = ref<TaskBulkAction | null>(null)
const collectionID = ref('')
const previewCollectionID = ref<string | undefined>()
const membership = computed(() => action.value === 'move' || action.value === 'remove')
const targetCollectionID = computed(() => membership.value ? props.collection?.id ?? collectionID.value : undefined)
const now = ref(Date.now())
const loading = ref(false)
const writing = ref(false)
const error = ref('')
const storageError = ref('')
const confirmation = ref(false)
const pendingReference = ref<StoredReference | null>(null)
const recoveryBlocked = ref(false)
const submission = ref<TaskBulkSubmission | null>(null)
const actionNames: Record<TaskBulkAction, string> = { enable: '启用', disable: '停用', pin: '置顶', unpin: '取消置顶', copy: '复制', delete: '删除', move: '移动到合集', remove: '移出合集' }
let controller: AbortController | null = null
let expiryTimer: ReturnType<typeof setInterval> | null = null
let generation = 0
let writeGeneration = 0
let disposed = false
let previousFocus: HTMLElement | null = null
let application: HTMLElement | null = null
let previouslyInert = false

const scoped = () => session.instanceId && session.session
  ? { instanceId: session.instanceId, subject: session.session.subject, session: session.session } : null
const current = (scope: NonNullable<ReturnType<typeof scoped>>, epoch: number, signal?: AbortSignal) => {
  const now = scoped()
  return !disposed && epoch === generation && !signal?.aborted && Boolean(now && now.instanceId === scope.instanceId
    && now.subject === scope.subject && now.session === scope.session)
}
const canApply = computed(() => preview.value?.items.filter(item => item.can_apply).length ?? 0)
const expired = computed(() => Boolean(preview.value && Date.parse(preview.value.expires_at) <= now.value))
const exportCount = computed(() => preview.value?.items.length ?? 0)
const hasUnresolvedReference = computed(() => Boolean(pendingReference.value
    && ['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'].includes(pendingReference.value.status ?? 'unknown')))
const completedReference = computed(() => Boolean(pendingReference.value?.operation_id
  && ['succeeded', 'failed', 'partial', 'cancelled'].includes(pendingReference.value.status ?? '')))
const blocked = computed(() => loading.value || writing.value || recoveryBlocked.value || hasUnresolvedReference.value || !props.tasks.length || !session.authenticated)

function syncStoredReference() {
  const scope = scoped()
  if (!scope) {
    recoveryBlocked.value = false
    pendingReference.value = null
    return
  }
  try {
    const references = listReferences(scope.instanceId, scope.subject).filter(reference => reference.target === 'tasks.bulk')
    const unresolved = references.filter(reference => ['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'].includes(reference.status ?? 'unknown'))
    recoveryBlocked.value = unresolved.length > 0
    if (unresolved.length) pendingReference.value = unresolved.at(-1) ?? null
    else if (pendingReference.value) pendingReference.value = references.find(reference => reference.request_id === pendingReference.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) {
    recoveryBlocked.value = true
    storageError.value = safeMessage(cause)
  }
}

function handleReferenceChange() {
  syncStoredReference()
}

function changeAction() {
  stop()
  preview.value = null
  previewAction.value = null
  previewCollectionID.value = undefined
  closeConfirmation()
}

function safeMessage(cause: unknown): string {
  if (cause instanceof ReferenceError) return cause.message
  if (cause instanceof ApiError) {
    if (cause.code === 'confirmation_required') return '预览已过期，请重新预览。'
    if (cause.code === 'stale_revision') return '任务内容已更新，请刷新列表后重新选择。'
    return cause.message
  }
  return '批量操作失败，请查看操作记录。'
}

function closeConfirmation() {
  confirmation.value = false
  if (!previouslyInert) application?.removeAttribute('inert')
  if (previousFocus?.isConnected) previousFocus.focus()
  application = null
  previousFocus = null
  previouslyInert = false
}

function showConfirmation() {
  if (!preview.value || expired.value || !canApply.value || blocked.value) return
  previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  application = document.getElementById('app')
  previouslyInert = application?.hasAttribute('inert') ?? false
  application?.setAttribute('inert', '')
  confirmation.value = true
}

function onConfirmKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') { event.preventDefault(); closeConfirmation(); return }
  if (event.key !== 'Tab') return
  const buttons = Array.from(document.querySelectorAll<HTMLButtonElement>('.task-bulk-confirm button:not(:disabled)'))
  const first = buttons[0]
  const last = buttons.at(-1)
  if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}

async function makePreview() {
  syncStoredReference()
  const scope = scoped()
  if (!scope || blocked.value || !isTaskBulkAction(action.value) || props.actions && !props.actions.includes(action.value)) return
  if (membership.value && !targetCollectionID.value) { error.value = '请先选择目标合集。'; return }
  const requestedAction = action.value
  const requestedCollectionID = targetCollectionID.value
  controller?.abort()
  const epoch = ++generation
  const currentController = new AbortController()
  controller = currentController
  const signal = currentController.signal
  preview.value = null
  previewAction.value = null
  submission.value = null
  confirmation.value = false
  error.value = ''
  storageError.value = ''
  loading.value = true
  try {
    const result = await previewTaskBulk(requestedAction, props.tasks, signal, requestedCollectionID)
    if (!current(scope, epoch, signal)) return
    preview.value = result
    previewAction.value = requestedAction
    previewCollectionID.value = requestedCollectionID
  } catch (cause) {
    if (current(scope, epoch, signal) && !(cause instanceof ApiError && cause.kind === 'cancelled')) error.value = safeMessage(cause)
  } finally {
    if (current(scope, epoch, signal)) loading.value = false
  }
}

async function previewSelected() {
  await nextTick()
  await makePreview()
}

async function confirmBulk() {
  const value = preview.value
  const requestedAction = previewAction.value
  const scope = scoped()
  syncStoredReference()
  if (!scope || !value || !requestedAction || action.value !== requestedAction || previewCollectionID.value !== targetCollectionID.value || expired.value || !canApply.value || blocked.value || writing.value) {
    if (expired.value) { preview.value = null; error.value = '预览已过期，请重新预览。' }
    closeConfirmation()
    return
  }
  const epoch = ++writeGeneration
  const reference = { ...newRequestRef(), target: 'tasks.bulk', status: 'unknown' as const }
  closeConfirmation()
  error.value = ''
  storageError.value = ''
  try { saveReference(scope.instanceId, scope.subject, reference) }
  catch (cause) { storageError.value = safeMessage(cause); return }
  pendingReference.value = reference
  writing.value = true
  try {
    const result = await submitTaskBulk(requestedAction, props.tasks, value.confirmation_token, reference, previewCollectionID.value)
    if (epoch !== writeGeneration || !current(scope, generation)) return
    updateReference(scope.instanceId, scope.subject, reference.request_id, { status: result.operation.state, operation_id: result.operation.id })
    pendingReference.value = { ...reference, status: result.operation.state, operation_id: result.operation.id }
    syncStoredReference()
    submission.value = result
    preview.value = null
    previewAction.value = null
  } catch (cause) {
    if (epoch !== writeGeneration || !current(scope, generation)) return
    error.value = safeMessage(cause)
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy') {
      try {
        updateReference(scope.instanceId, scope.subject, reference.request_id, { status: 'rejected' })
        pendingReference.value = { ...reference, status: 'rejected' }
        syncStoredReference()
      } catch (storageCause) { storageError.value = safeMessage(storageCause) }
    }
  } finally {
    if (epoch === writeGeneration && current(scope, generation)) writing.value = false
  }
}

function stop() {
  generation++
  controller?.abort()
  controller = null
  loading.value = false
}

watch(() => props.tasks.map(task => `${task.id}:${task.revision}`).join(','), () => {
  stop()
  preview.value = null
  previewAction.value = null
  closeConfirmation()
  error.value = ''
})
watch(action, changeAction, { flush: 'sync' })
watch([targetCollectionID, () => props.collection?.revision, () => props.actions], changeAction, { flush: 'sync' })
watch([() => session.instanceId, () => session.session], () => {
  stop()
  writeGeneration++
  preview.value = null
  previewAction.value = null
  submission.value = null
  collectionID.value = ''
  pendingReference.value = null
  closeConfirmation()
  error.value = ''
  storageError.value = ''
  writing.value = false
  syncStoredReference()
}, { flush: 'sync', immediate: true })
watch(confirmation, async value => {
  if (!value) return
  await Promise.resolve()
  document.querySelector<HTMLButtonElement>('.task-bulk-confirm [data-cancel]')?.focus()
})
watch(preview, value => {
  if (expiryTimer !== null) clearInterval(expiryTimer)
  expiryTimer = null
  if (value) {
    now.value = Date.now()
    expiryTimer = setInterval(() => { now.value = Date.now() }, 1000)
  }
})
onBeforeUnmount(() => {
  disposed = true
  writeGeneration++
  stop()
  if (expiryTimer !== null) clearInterval(expiryTimer)
  closeConfirmation()
})

defineExpose({ previewSelected })

function inspectRequest(id: string) {
  void router.push({ name: 'operations', query: { request_id: id } })
}

function inspectOperation(id: string) {
  void router.push({ name: 'operation', params: { id } })
}
</script>

<template>
  <section class="task-bulk" aria-label="批量任务管理">
    <div class="task-bulk-toolbar">
      <label class="task-bulk-action"><span>批量操作</span><select v-model="action" :disabled="blocked || writing"><option v-for="item in actions ?? taskBulkActions" :key="item" :value="item">{{ actionNames[item] }}</option></select></label>
      <CollectionPicker v-if="membership && !collection" v-model="collectionID" label="目标合集" :disabled="blocked || writing" />
      <span v-if="membership && collection" class="body-5">目标合集：{{ collection.name }}</span>
      <button type="button" class="button-sm" :disabled="blocked || loading || writing" @click="makePreview"><Search :size="18" aria-hidden="true" />{{ loading ? '正在预览' : '预览' }}</button>
      <span class="body-6">已选 {{ tasks.length }} 项</span>
    </div>
    <p v-if="error" class="error body-6" role="alert">{{ error }}</p>
    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <p v-if="loading" class="body-6" role="status">正在加载批量预览</p>
    <div v-if="preview" class="task-bulk-preview" :aria-busy="loading">
      <div class="task-bulk-preview-heading"><h2 class="title-3">{{ actionNames[action] }}预览</h2><p class="body-6">共 {{ exportCount }} 项，可处理 {{ canApply }} 项，不能处理 {{ exportCount - canApply }} 项</p></div>
      <p v-if="membership" class="body-5">目标合集：{{ collection?.name ?? previewCollectionID }}。{{ action === 'move' ? '其他合集的任务将改变归属。' : '只移出该合集的任务。' }}任务与运行记录保留。</p>
      <p class="body-6">不能处理的项也会记录逐项结果；确认前请检查每项状态。预览有效至 {{ new Date(preview.expires_at).toLocaleString('zh-CN', { hour12: false }) }}。</p>
      <ul class="task-bulk-preview-list"><li v-for="item in preview.items" :key="item.id"><strong>{{ item.name || '任务不可用' }}</strong><span class="mono">{{ item.id }}</span><span :data-applicable="item.can_apply">{{ item.can_apply ? '可处理' : `无法处理：${item.code ?? '未说明原因'}` }}</span></li></ul>
      <p v-if="expired" class="error body-6" role="alert">预览已过期，请重新预览。</p>
      <button type="button" class="button-sm" :disabled="blocked || expired || !canApply" @click="showConfirmation">{{ action === 'delete' ? '确认删除所选任务' : `确认${actionNames[action]} ${tasks.length} 项` }}</button>
    </div>
    <div v-if="pendingReference && pendingReference.status !== 'rejected'" class="task-bulk-reference">
      <span class="body-6" role="status">{{ writing ? '正在处理批量操作' : recoveryBlocked || hasUnresolvedReference ? '上次批量操作结果尚未确认，请不要重复操作' : submission ? '已开始处理' : '上次批量操作已结束' }}</span>
      <span class="mono body-6">{{ pendingReference.request_id }}</span>
      <RouterLink :to="{ name: 'operations', query: { request_id: pendingReference.request_id } }" class="button-sm"><Search :size="18" aria-hidden="true" />查看操作记录</RouterLink>
    </div>
    <OperationPanel v-if="pendingReference?.operation_id" :request-id="pendingReference.request_id" @reference-change="handleReferenceChange" @inspect-request="inspectRequest" @inspect-operation="inspectOperation" />
    <button v-if="completedReference" type="button" class="button-sm" @click="emit('completed')"><RefreshCw :size="18" aria-hidden="true" />刷新任务列表</button>
    <Teleport to="body">
      <div v-if="confirmation && preview" class="task-bulk-backdrop" @click.self="closeConfirmation">
        <section class="task-bulk-confirm" role="alertdialog" aria-modal="true" aria-labelledby="task-bulk-confirm-title" @keydown="onConfirmKeydown">
          <h2 id="task-bulk-confirm-title" class="heading-6">{{ action === 'delete' ? '确认删除任务' : `确认${actionNames[action]}任务` }}</h2>
          <p class="body-5">操作：{{ actionNames[action] }}。共 {{ preview.items.length }} 项，可处理 {{ canApply }} 项，不能处理 {{ preview.items.length - canApply }} 项。</p>
          <p v-if="membership" class="body-5">目标合集：{{ collection?.name ?? previewCollectionID }}。不删除任务，不停止运行。</p>
          <p v-if="action === 'delete'" class="error body-6">删除后无法恢复；每项的实际结果请以操作记录为准。</p>
          <p class="mono body-6">请在 {{ preview.expires_at }} 前确认</p>
          <footer><button data-cancel type="button" class="button-sm" @click="closeConfirmation">返回</button><button type="button" class="button-sm" :disabled="writing || expired" @click="confirmBulk">{{ writing ? '正在处理' : action === 'delete' ? '确认删除' : `确认${actionNames[action]}` }}</button></footer>
        </section>
      </div>
    </Teleport>
  </section>
</template>

<style scoped>
.task-bulk { min-width: 0; margin: 16px 0; padding: 12px 0; border-top: 1px solid #dfe2e7; border-bottom: 1px solid #dfe2e7; }
.task-bulk-toolbar { display: flex; align-items: end; flex-wrap: wrap; gap: 12px; }
.task-bulk-action { display: grid; gap: 4px; font-size: 14px; line-height: 20px; }
.task-bulk-action select { min-height: 44px; min-width: 170px; border: 1px solid #cfd2d8; border-radius: 4px; padding: 8px 12px; background: #fff; }
.task-bulk-preview { display: grid; gap: 12px; margin-top: 16px; }
.task-bulk-preview-heading { display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: 8px; }
.task-bulk-preview-heading h2, .task-bulk-preview-heading p, .task-bulk-preview > p { margin: 0; }
.task-bulk-preview-list { list-style: none; margin: 0; padding: 0; border-top: 1px solid #dfe2e7; }
.task-bulk-preview-list li { display: grid; grid-template-columns: minmax(0, 1fr) minmax(120px, auto) auto; gap: 8px 16px; padding: 10px 0; border-bottom: 1px solid #dfe2e7; }
.task-bulk-preview-list li > * { min-width: 0; overflow-wrap: anywhere; }
.task-bulk-preview-list [data-applicable="true"] { color: #056451; }
.task-bulk-preview-list [data-applicable="false"] { color: #9d2938; }
.task-bulk-reference { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; margin-top: 16px; }
.task-bulk-reference .mono { overflow-wrap: anywhere; }
.task-bulk-reference a { display: inline-flex; align-items: center; gap: 8px; min-height: 44px; color: #056451; text-decoration: none; }
.task-bulk-reference a:hover { text-decoration: underline; }
.task-bulk-backdrop { position: fixed; inset: 0; z-index: 70; display: grid; align-items: center; justify-items: center; padding: 16px; background: rgb(32 33 36 / 35%); }
.task-bulk-confirm { width: min(100%, 480px); max-height: calc(100dvh - 32px); overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; padding: 24px; border: 1px solid #dfe2e7; border-radius: 4px; background: #fff; }
.task-bulk-confirm h2, .task-bulk-confirm p { overflow-wrap: anywhere; }
.task-bulk-confirm footer { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 12px; margin-top: 24px; }
@media (max-width: 560px) { .task-bulk-preview-list li { grid-template-columns: minmax(0, 1fr); gap: 4px; } }
</style>
