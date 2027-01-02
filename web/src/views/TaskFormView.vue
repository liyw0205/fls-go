<script setup lang="ts">
import { msg } from '../i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { onBeforeRouteLeave, useRoute, useRouter } from 'vue-router'
import { AlertTriangle, ArrowLeft, RefreshCw, ShieldAlert } from '@lucide/vue'
import TaskWebhookCard from '../components/TaskWebhookCard.vue'
import TaskEnvEditor from '../components/TaskEnvEditor.vue'
import FormActions from '../components/FormActions.vue'
import { focusSafe } from '../focus'
import { formatDateTime } from '../datetime'
import { previewSchedule, validCronInput, type SchedulePreview } from '../schedule'
import ProxyPicker from '../components/ProxyPicker.vue'
import NotificationPicker from '../components/NotificationPicker.vue'
import ToastStack from '../components/ToastStack.vue'
import { ApiError, newRequestRef } from '../api'
import {
  createTask, defaultTaskInput, getTask, taskID, taskInputFrom, updateTask, validTaskConfigPath,
  type Task, type TaskInput, type TaskWrite,
} from '../models'
import { peekCache, putCache } from '../page-cache'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import {
  clearTaskDraft, createTaskDraft, hasChanged, readTaskDraft, saveTaskDraft, TaskDraftError, type TaskDraft,
} from '../task-drafts'
import { useSessionStore } from '../session'
import { commandRuntime, runtimeIssue, useRuntimeCatalog } from '../runtime-capabilities'

type FormFields = { name: string; remark: string; command: string; cron: string; config_path: string; enabled: boolean; pinned: boolean }
type FieldName = keyof FormFields
type ConfirmState = { message: string; returnFocus: HTMLElement | null; resolve: (allow: boolean) => void }

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const { catalog: runtimeCatalog } = useRuntimeCatalog()
const routeID = computed(() => typeof route.params.id === 'string' ? route.params.id : null)
const target = computed(() => routeID.value ?? 'new')
const editing = computed(() => route.name === 'task-edit')
const isEditTarget = computed(() => route.name === 'task-new' || editing.value && taskID(target.value))
const scope = computed(() => session.instanceId && session.session ? { instanceId: session.instanceId, subject: session.session.subject } : null)
const source = ref<Task | null>(null)
const restoredRevision = ref<number | null>(null)
const server = ref<Task | null>(null)
const baseline = ref<TaskInput>(defaultTaskInput())
const fields = reactive<FormFields>({ name: '', remark: '', command: '', cron: '', config_path: '', enabled: true, pinned: false })
const unsupportedRuntime = computed(() => commandRuntime(runtimeCatalog.value, fields.command, true))
const commandIssue = computed(() => runtimeIssue(unsupportedRuntime.value ?? commandRuntime(runtimeCatalog.value, fields.command)))
const commandBlocked = computed(() => !!unsupportedRuntime.value && (!source.value || fields.command.trim() !== source.value.command.trim()))
const selectedProxy = ref('')
const selectedNotify = ref(defaultTaskInput().notify)
const notificationPicker = ref<InstanceType<typeof NotificationPicker> | null>(null)
const envEditor = ref<InstanceType<typeof TaskEnvEditor> | null>(null)
const envPanel = ref<HTMLElement | null>(null)
// env 只在用户改动环境变量时出现；省略的键由后端保留原密文。
const envPatch = ref<Record<string, string | null> | undefined>(undefined)
const envKeys = computed(() => Object.keys(source.value?.env_set ?? {}))
const activeSection = ref('basic')
const sections = computed(() => {
  const list = [
    { id: 'basic', label: '基本信息' },
    { id: 'command', label: '命令与配置' },
    { id: 'schedule', label: '定时规则' },
    { id: 'runtime', label: '代理与环境变量' },
    { id: 'notify', label: '通知' },
  ]
  if (editing.value && source.value) list.push({ id: 'advanced', label: '其他设置' })
  if (editing.value && server.value) list.push({ id: 'webhook', label: 'Webhook' })
  return list
})
const checkingNotify = ref(false)
const loading = ref(false)
const readError = ref('')
const fieldErrors = reactive<Partial<Record<FieldName | 'form', string>>>({})
const schedulePreview = ref<SchedulePreview | null>(null)
const scheduleError = ref('')
const scheduleLoading = ref(false)
const canPreviewSchedule = computed(() => !locked.value && validCronInput(fields.cron))
const storageError = ref('')
const writeError = ref('')
const notice = ref('')
const busy = ref(false)
const dirty = ref(false)
const stale = ref(false)
const operationReference = ref<StoredReference | null>(null)
const operationUncertain = ref(false)
const saved = ref(false)
const confirm = ref<ConfirmState | null>(null)
const form = ref<HTMLFormElement | null>(null)
const dialog = ref<HTMLElement | null>(null)
const page = ref<HTMLElement | null>(null)
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let submitting = false
let disposed = false
let navigating = false
let loadedContext = ''
let formScope: { instanceId: string; subject: string } | null = null
let formTarget = 'new'
let confirmActive = false
let confirmResolve: ((allow: boolean) => void) | null = null
let blockedReturn: Promise<boolean> | null = null
let blockedFrom: string | null = null

const encoder = new TextEncoder()
const bytes = (value: string) => encoder.encode(value).byteLength
const formInput = computed<TaskInput>(() => ({
  ...baseline.value,
  name: fields.name.trim(),
  remark: fields.remark,
  command: fields.command,
  cron: fields.cron.trim(),
  config_path: fields.config_path.trim() || null,
  enabled: fields.enabled,
  pinned: fields.pinned,
  proxy_id: selectedProxy.value || null,
  notify: { mode: selectedNotify.value.mode, ids: [...selectedNotify.value.ids] },
  ...(envPatch.value ? { env: envPatch.value } : {}),
}))
const locked = computed(() => busy.value || checkingNotify.value || loading.value || scheduleLoading.value || saved.value && !editing.value)
const allowedDraft = computed(() => ({ name: fields.name.trim(), remark: fields.remark, cron: fields.cron, config_path: fields.config_path.trim() || null, enabled: fields.enabled, pinned: fields.pinned }))
const sourceRevision = computed(() => restoredRevision.value ?? source.value?.revision ?? null)
const contextKey = computed(() => scope.value && isEditTarget.value ? `${scope.value.instanceId}|${scope.value.subject}|${target.value}` : '')

function message(cause: unknown): string {
  if (cause instanceof ApiError) {
    if (cause.code === 'stale_revision') return '任务已在别处更新，你未保存的修改仍然保留。'
    if (cause.code === 'unsupported_operation') return '该任务操作当前不可用。'
    if (cause.code === 'runtime_unsupported' || cause.code === 'unsupported_platform') return cause.message
    if (cause.code === 'invalid_request') return '任务内容不符合要求，请检查名称、备注、命令、定时规则和配置文件路径。'
    return cause.message
  }
  if (cause instanceof TaskDraftError || cause instanceof ReferenceError) return cause.message
  return '无法完成任务操作，请检查连接后重试。'
}

function setFields(task: Task): void {
  source.value = task
  restoredRevision.value = null
  baseline.value = taskInputFrom(task)
  fields.name = task.name
  fields.remark = task.remark
  fields.command = task.command
  fields.cron = task.cron
  fields.config_path = task.config_path ?? ''
  fields.enabled = task.enabled
  fields.pinned = task.pinned
  selectedProxy.value = task.proxy_id ?? ''
  selectedNotify.value = { mode: task.notify.mode, ids: [...task.notify.ids] }
  dirty.value = false
}

function resetForm(): void {
  source.value = null
  restoredRevision.value = null
  server.value = null
  baseline.value = defaultTaskInput()
  fields.name = ''
  fields.remark = ''
  fields.command = ''
  fields.cron = ''
  fields.config_path = ''
  fields.enabled = true
  fields.pinned = false
  selectedProxy.value = ''
  selectedNotify.value = defaultTaskInput().notify
  envPatch.value = undefined
  dirty.value = false
  stale.value = false
  operationReference.value = null
  operationUncertain.value = false
  saved.value = false
  storageError.value = ''
  writeError.value = ''
  notice.value = ''
  for (const key of Object.keys(fieldErrors) as (FieldName | 'form')[]) delete fieldErrors[key]
}

function restore(draft: TaskDraft, task: Task | null): void {
  fields.name = draft.fields.name
  fields.remark = draft.fields.remark
  fields.cron = draft.fields.cron
  fields.config_path = draft.fields.config_path ?? ''
  fields.enabled = draft.fields.enabled
  fields.pinned = draft.fields.pinned
  dirty.value = task ? hasChanged(task, draft.fields) : true
  if (task && draft.source_revision !== task.revision) {
    restoredRevision.value = draft.source_revision
    stale.value = true
    server.value = task
  }
  notice.value = '已恢复你未保存的修改'
}

function saveDraft(): boolean {
  const current = formScope
  storageError.value = ''
  if (!current) { storageError.value = '当前登录状态不完整，无法自动保存修改。'; return false }
  try {
    const value = allowedDraft.value
    const unchanged = source.value && !hasChanged(source.value, value)
    if (!dirty.value || unchanged) clearTaskDraft(current.instanceId, current.subject, formTarget)
    else {
      const draft = createTaskDraft(formTarget, source.value, value)
      if (restoredRevision.value !== null) draft.source_revision = restoredRevision.value
      saveTaskDraft(current.instanceId, current.subject, draft)
    }
    return true
  } catch (cause) {
    storageError.value = message(cause)
    return false
  }
}

function removeDraft(): boolean {
  const current = formScope
  if (!current) return true
  try { clearTaskDraft(current.instanceId, current.subject, formTarget); storageError.value = ''; return true }
  catch (cause) { storageError.value = message(cause); return false }
}

function validate(): boolean {
  for (const key of Object.keys(fieldErrors) as (FieldName | 'form')[]) delete fieldErrors[key]
  if (!fields.name.trim()) fieldErrors.name = '请输入任务名称。'
  else if (bytes(fields.name.trim()) > 200) fieldErrors.name = '任务名称不能超过 200 字节。'
  else if (fields.name.trim().includes('\u0000')) fieldErrors.name = '任务名称不能包含空字符。'
  if (bytes(fields.remark) > 2000) fieldErrors.remark = '备注不能超过 2000 字节。'
  else if (fields.remark.includes('\u0000')) fieldErrors.remark = '备注不能包含空字符。'
  if (!fields.command) fieldErrors.command = '请输入要保存的命令。'
  else if (bytes(fields.command) > 65536) fieldErrors.command = '命令不能超过 65536 字节。'
  else if (fields.command.includes('\u0000')) fieldErrors.command = '命令不能包含空字符。'
  else if (commandBlocked.value) fieldErrors.command = '请修改命令，改用这台设备支持的脚本。'
  if (bytes(fields.cron) > 300) fieldErrors.cron = '定时规则不能超过 300 字节。'
  else if (fields.cron.includes('\u0000')) fieldErrors.cron = '定时规则不能包含空字符。'
  const config = fields.config_path.trim()
  if (config && !validTaskConfigPath(config)) fieldErrors.config_path = '请输入有效的相对配置路径。'
  const first = (Object.keys(fieldErrors)[0] as FieldName | undefined)
  if (first) {
    void nextTick(() => {
      const field = form.value?.querySelector<HTMLElement>(`[data-field="${first}"]`)
      field?.scrollIntoView?.({ block: 'center' })
      focusSafe(field)
    })
    return false
  }
  if (envEditor.value && !envEditor.value.validate()) {
    jumpTo('runtime')
    void nextTick(() => focusSafe(envPanel.value?.querySelector<HTMLElement>('input:not([disabled])') ?? null))
    return false
  }
  return true
}

function stopRead(): void {
  generation++
  controller?.abort()
  controller = null
  loading.value = false
  stopSchedulePreview()
}

// Previewing never changes the task; a stale answer is discarded when the
// expression, session or route changes.
let scheduleController: AbortController | null = null
let scheduleGeneration = 0
function stopSchedulePreview(): void {
  scheduleGeneration++
  scheduleController?.abort()
  scheduleController = null
  scheduleLoading.value = false
}

async function previewCron(): Promise<void> {
  const expression = fields.cron.trim()
  if (!validCronInput(expression) || locked.value) return
  stopSchedulePreview()
  const epoch = scheduleGeneration
  const request = new AbortController()
  scheduleController = request
  scheduleLoading.value = true
  scheduleError.value = ''
  schedulePreview.value = null
  try {
    const result = await previewSchedule(expression, request.signal)
    if (disposed || epoch !== scheduleGeneration || request.signal.aborted) return
    if (fields.cron.trim() !== expression) return
    schedulePreview.value = result
  } catch (cause) {
    if (disposed || epoch !== scheduleGeneration || request.signal.aborted) return
    if (cause instanceof ApiError && cause.code === 'invalid_cron') scheduleError.value = cause.message
    else if (cause instanceof ApiError && cause.kind === 'cancelled') return
    else scheduleError.value = '无法预览下次执行时间，请稍后重试。'
  } finally {
    if (!disposed && epoch === scheduleGeneration) {
      scheduleLoading.value = false
      scheduleController = null
    }
  }
}

function focusables(): HTMLElement[] {
  return Array.from(dialog.value?.querySelectorAll<HTMLElement>('button:not(:disabled), a[href], input:not(:disabled), select:not(:disabled), textarea:not(:disabled)') ?? [])
}

function ask(value: string): Promise<boolean> {
  if (confirmActive) return Promise.resolve(false)
  confirmActive = true
  document.querySelector('.app-layout')?.setAttribute('inert', '')
  page.value?.setAttribute('inert', '')
  const returnFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  return new Promise(resolve => {
    confirmResolve = resolve
    confirm.value = { message: value, returnFocus, resolve }
    void nextTick(() => focusSafe(focusables().find(el => !['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName)) ?? focusables()[0]))
  })
}

function answer(allow: boolean): void {
  if (!confirmActive) return
  confirmActive = false
  const state = confirm.value
  const resolve = confirmResolve
  confirm.value = null
  confirmResolve = null
  page.value?.removeAttribute('inert')
  document.querySelector('.app-layout')?.removeAttribute('inert')
  if (state?.returnFocus?.isConnected) focusSafe(state.returnFocus)
  resolve?.(allow)
}

function dialogKeydown(event: KeyboardEvent): void {
  if (!confirmActive) return
  if (event.key === 'Escape') { event.preventDefault(); answer(false); return }
  if (event.key !== 'Tab') return
  const targets = focusables()
  const first = targets[0]
  const last = targets.at(-1)
  if (!first || !last) return
  if (event.shiftKey && (document.activeElement === first || !dialog.value?.contains(document.activeElement))) { event.preventDefault(); last.focus() }
  else if (!event.shiftKey && (document.activeElement === last || !dialog.value?.contains(document.activeElement))) { event.preventDefault(); first.focus() }
}

function newTaskPlaceholder(): Task {
  return {
    id: 'task_' + '0'.repeat(32), name: '', remark: '', command: '', cron: '', config_path: null, collection_id: null, proxy_id: null,
    enabled: true, pinned: false, env_set: {}, notify: { mode: 'none', ids: [] }, random_delay: { mode: 'none', seconds: 0 },
    retry: { attempts: 0, interval_seconds: 60 }, run_count: 0, revision: 1, created_at: new Date(0).toISOString(), updated_at: new Date(0).toISOString(), last_run_at: null, last_run_status: null, last_run_log_id: null,
  }
}

function loadDraft(task: Task | null): void {
  const current = scope.value
  if (!current) return
  try {
    const draft = readTaskDraft(current.instanceId, current.subject, target.value)
    if (draft) restore(draft, task)
    const referenceTarget = target.value === 'new' ? 'tasks.create' : `tasks.update.${target.value}`
    const pending = listReferences(current.instanceId, current.subject).reverse().find(item => item.target === referenceTarget && !['succeeded', 'failed', 'cancelled', 'partial', 'rejected'].includes(item.status ?? 'unknown'))
    if (pending) {
      operationReference.value = pending
      operationUncertain.value = true
      writeError.value = '无法确认是否保存成功，请先查看操作记录，不要重复操作。'
    }
  } catch (cause) {
    storageError.value = message(cause)
    writeError.value = '自动保存的修改已损坏，未载入表单。'
  }
}

async function loadTask(keepFields: boolean): Promise<Task | null> {
  stopRead()
  if (!editing.value) return null
  const current = scope.value
  if (!current) return null
  const id = target.value
  const epoch = generation
  controller = new AbortController()
  const readController = controller
  const cached = peekCache<Task>('task:' + id)
  loading.value = !cached
  readError.value = ''
  try {
    if (cached && !source.value) { server.value = cached; if (!dirty.value) setFields(cached) }
    const task = await getTask(id, readController.signal)
    if (task) putCache('task:' + id, task)
    if (epoch !== generation || disposed || contextKey.value !== `${current.instanceId}|${current.subject}|${id}`) return null
    server.value = task
    if (!keepFields && !dirty.value) { setFields(task); server.value = task }
    else if (!source.value) {
      source.value = task
      baseline.value = taskInputFrom(task)
      selectedNotify.value = { mode: task.notify.mode, ids: [...task.notify.ids] }
    }
    return task
  } catch (cause) {
    if (epoch === generation && !disposed) {
      if (keepFields && source.value) writeError.value = message(cause)
      else readError.value = message(cause)
    }
    return null
  } finally { if (epoch === generation && !disposed) loading.value = false }
}

async function refresh(): Promise<void> {
  if (busy.value || checkingNotify.value) return
  if (!isEditTarget.value) { readError.value = '任务编号无效。'; return }
  if (!scope.value) return
  if (!editing.value) {
    if (dirty.value) return
    stopRead()
    readError.value = ''
    if (loadedContext !== contextKey.value) {
      resetForm()
      loadedContext = contextKey.value
      formScope = { ...scope.value }
      formTarget = target.value
      setFields(newTaskPlaceholder())
      source.value = null
      loadDraft(null)
    }
    return
  }
  const first = loadedContext !== contextKey.value
  const current = scope.value
  if (!current) return
  const stillSame = contextKey.value === `${current.instanceId}|${current.subject}|${target.value}`
  if (!stillSame) return
  if (first) { resetForm(); loadedContext = contextKey.value; formScope = { ...current }; formTarget = target.value }
  else if ((dirty.value || operationUncertain.value) && !readError.value) return
  const keepFields = !first && source.value !== null
  const task = await loadTask(keepFields)
  if (!task) return
  if (first) {
    if (!dirty.value) { setFields(task); loadDraft(task) }
    else saveDraft()
    if (typeof route.query.saved === 'string' && listReferences(current.instanceId, current.subject).some(item => item.request_id === route.query.saved && item.status === 'succeeded')) notice.value = '已保存，定时计划尚未生效'
  } else if (!dirty.value) setFields(task)
}

function markDirty(): void {
  if (saved.value && !editing.value) return
  if (saved.value && !operationUncertain.value) { saved.value = false; operationReference.value = null; notice.value = ''; writeError.value = '' }
  dirty.value = true
  saveDraft()
}

// 环境变量只在内存：值不回显也不进草稿，因此仅当编辑器真正改动时才置脏。
function onEnvChange(patch: Record<string, string | null> | undefined): void {
  envPatch.value = patch
  if (patch !== undefined) markDirty()
}

function jumpTo(id: string): void {
  const el = page.value?.querySelector<HTMLElement>(`[data-section="${id}"]`)
  el?.scrollIntoView?.({ behavior: 'smooth', block: 'start' })
  activeSection.value = id
}

let sectionObserver: IntersectionObserver | null = null
function observeSections(): void {
  sectionObserver?.disconnect()
  sectionObserver = null
  const nodes = page.value?.querySelectorAll<HTMLElement>('[data-section]') ?? []
  if (!nodes.length || typeof IntersectionObserver === 'undefined') return
  sectionObserver = new IntersectionObserver(entries => {
    for (const entry of entries) {
      if (entry.isIntersecting) activeSection.value = (entry.target as HTMLElement).dataset.section ?? activeSection.value
    }
  }, { rootMargin: '-132px 0px -60% 0px', threshold: 0 })
  nodes.forEach(node => sectionObserver?.observe(node))
}

function createReference(): StoredReference | null {
  const current = scope.value
  if (!current) return null
  if (operationReference.value && (operationUncertain.value || operationReference.value.status === 'succeeded')) return operationReference.value
  const reference: StoredReference = { ...newRequestRef(), target: editing.value ? `tasks.update.${target.value}` : 'tasks.create', status: 'unknown' }
  try { saveReference(current.instanceId, current.subject, reference) }
  catch (cause) { writeError.value = msg('无法保存操作记录，本次没有提交修改。{error}', { error: msg(message(cause)) }); return null }
  operationReference.value = reference
  operationUncertain.value = false
  return reference
}

function lockSaved(): void {
  saved.value = true
  dirty.value = false
  stale.value = false
  operationUncertain.value = false
  notice.value = '已保存，定时计划尚未生效'
}

async function save(): Promise<void> {
  if (submitting || busy.value || checkingNotify.value || saved.value) return
  if (operationUncertain.value) { writeError.value = '无法确认是否保存成功，请先查看操作记录，不要重复操作。'; return }
  if (stale.value) { writeError.value = '请先解决任务已在别处更新的问题。'; return }
  if (!scope.value || !isEditTarget.value) return
  if (editing.value && (!source.value || loading.value)) return
  if (!validate()) return
  if (!saveDraft()) { writeError.value = '未能自动保存修改，本次没有提交任务。'; return }
  const notifyContext = contextKey.value
  const notifyEpoch = writeGeneration
  checkingNotify.value = true
  try {
    if (!await notificationPicker.value?.validate() || notifyContext !== contextKey.value || notifyEpoch !== writeGeneration || disposed) return
  } finally { checkingNotify.value = false }
  const reference = createReference()
  if (!reference) return
  if (operationUncertain.value || reference.status === 'succeeded') {
    writeError.value = '上次操作的结果尚未确认，请先查看操作记录，暂时不能再次创建。'
    return
  }
  submitting = true
  busy.value = true
  const epoch = ++writeGeneration
  writeError.value = ''
  notice.value = ''
  const current = scope.value
  const context = contextKey.value
  try {
    const result: TaskWrite = editing.value
      ? await updateTask(target.value, sourceRevision.value!, formInput.value, reference)
      : await createTask(formInput.value, reference)
    if (epoch !== writeGeneration || disposed || context !== contextKey.value) return
    operationReference.value = { ...reference, status: 'succeeded', operation_id: result.receipt.id }
    lockSaved()
    const draftCleared = removeDraft()
    let referenceSaved = false
    if (draftCleared) {
      try { updateReference(current.instanceId, current.subject, reference.request_id, { status: 'succeeded', operation_id: result.receipt.id }); referenceSaved = true }
      catch { /* Preserve the protected original reference until explicitly queried. */ }
    }
    if (!referenceSaved || !draftCleared) {
      operationUncertain.value = true
      writeError.value = referenceSaved
        ? '任务已保存，但本机保存的修改没有清理干净。请查看操作记录，不要再次创建。'
        : '任务已保存，但本机的操作记录更新失败。请查看操作记录，不要再次创建。'
      return
    }
    if (!editing.value) {
      navigating = true
      await router.replace({ name: 'task-edit', params: { id: result.task.id }, query: { saved: reference.request_id } })
      return
    }
    source.value = result.task
    server.value = result.task
    baseline.value = taskInputFrom(result.task)
    setFields(result.task)
    lockSaved()
  } catch (cause) {
    if (epoch !== writeGeneration || disposed) return
    const error = cause instanceof ApiError ? cause : null
    if (error?.kind === 'unauthenticated') {
      try { updateReference(current.instanceId, current.subject, reference.request_id, { status: 'rejected' }) } catch { /* Preserve the reference if storage is unavailable. */ }
      saveDraft()
      writeError.value = '登录已失效，可以自动保存的修改已保留。重新登录后不会自动提交。'
      return
    }
    if (error?.code === 'stale_revision') {
      stale.value = true
      writeError.value = message(cause)
      try { updateReference(current.instanceId, current.subject, reference.request_id, { status: 'rejected' }) } catch { /* Keep the request ID visible. */ }
      operationReference.value = { ...reference, status: 'rejected' }
      server.value = null
      await refreshConflict()
      return
    }
    if (error && (error.kind === 'invalid_request' || error.status === 403 || error.status === 404 || ['unsupported_operation', 'runtime_unsupported', 'unsupported_platform'].includes(error.code ?? ''))) {
      try { updateReference(current.instanceId, current.subject, reference.request_id, { status: 'rejected' }) } catch { operationUncertain.value = true }
      writeError.value = message(cause)
      return
    }
    operationUncertain.value = true
    saveDraft()
    writeError.value = error?.kind === 'unknown'
      ? '无法确认是否保存成功，请先查看操作记录，不要重复操作。'
      : msg('{error} 请先查看操作记录，再决定是否重试。', { error: msg(message(cause)) })
  } finally {
    if (epoch === writeGeneration && !disposed) { submitting = false; busy.value = false }
  }
}

async function refreshConflict(): Promise<void> {
  if (!editing.value || !scope.value) return
  const task = await loadTask(true)
  if (task && !stale.value) stale.value = true
}

function continueFromServer(): void {
  if (!server.value || loading.value) return
  source.value = server.value
  restoredRevision.value = null
  baseline.value = taskInputFrom(server.value)
  stale.value = false
  dirty.value = true
  writeError.value = ''
  notice.value = '已载入最新内容继续编辑，你的修改已保留'
  saveDraft()
}

async function adoptServer(): Promise<void> {
  if (!server.value) return
  if (dirty.value && !await ask('载入最新内容会覆盖你未保存的修改。仍然载入？')) return
  const task = server.value
  setFields(task)
  server.value = task
  stale.value = false
  writeError.value = ''
  notice.value = '已载入最新内容'
  removeDraft()
}

async function cancel(): Promise<void> {
  if (busy.value || checkingNotify.value) return
  if (dirty.value) {
    saveDraft()
    if (!await ask('离开后，未自动保存的内容（例如命令）会丢失。可以自动保存的修改会保留。')) return
  }
  navigating = true
  await router.push({ name: 'tasks' })
}

function isAuthNavigation(): boolean {
  return !session.authenticated || route.name === 'login' || route.name === 'verify'
}

onBeforeRouteLeave(async (to) => {
  if ((busy.value || checkingNotify.value) && !navigating && session.authenticated && to.name !== 'login' && to.name !== 'verify') return false
  if (navigating || !dirty.value || isAuthNavigation() || to.name === 'login' || to.name === 'verify') return true
  saveDraft()
  if (blockedReturn && blockedFrom === to.fullPath) return blockedReturn
  blockedFrom = to.fullPath
  blockedReturn = ask('离开后，未自动保存的内容（例如命令）会丢失。可以自动保存的修改会保留。').then(allow => {
    blockedReturn = null
    blockedFrom = null
    if (allow) navigating = true
    return allow
  })
  return blockedReturn
})

function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) { saveDraft(); event.preventDefault(); event.returnValue = '' }
}

watch(() => session.session, (value, previous) => {
  if (previous && !value && !disposed) {
    saveDraft()
    writeGeneration++
    stopRead()
  }
})
watch(() => fields.cron, () => {
  stopSchedulePreview()
  schedulePreview.value = null
  scheduleError.value = ''
})
watch(() => contextKey.value, () => { if (session.authenticated && isEditTarget.value) void refresh() })
watch(() => [route.name, route.query.saved], () => { if (session.authenticated && isEditTarget.value) void refresh() })
watch(() => [isEditTarget.value, loading.value, source.value?.id, server.value?.id, editing.value], () => void nextTick(observeSections))

onMounted(() => {
  window.addEventListener('beforeunload', beforeUnload)
  document.addEventListener('visibilitychange', foreground)
  window.addEventListener('pageshow', foreground)
  if (isEditTarget.value) void refresh()
  void nextTick(observeSections)
})
onBeforeUnmount(() => {
  if (dirty.value) saveDraft()
  sectionObserver?.disconnect()
  sectionObserver = null
  disposed = true
  writeGeneration++
  stopRead()
  window.removeEventListener('beforeunload', beforeUnload)
  document.removeEventListener('visibilitychange', foreground)
  window.removeEventListener('pageshow', foreground)
  if (confirmActive) answer(false)
})

function foreground(): void { if (document.visibilityState === 'visible') void refresh() }

defineExpose({ refresh, save, cancel, fields, dirty, saved, operationReference })
</script>

<template>
  <section ref="page" class="task-form-page" aria-labelledby="task-form-title" :aria-busy="loading || busy || checkingNotify">
    <RouterLink to="/tasks" class="back-link button-sm" @click.prevent="cancel"><ArrowLeft :size="18" aria-hidden="true" />{{ msg('返回任务') }}</RouterLink>
    <div class="section-heading form-title-row">
      <h1 id="task-form-title" class="heading-6">{{ editing ? msg('编辑任务') : msg('新建任务') }}</h1>
      <div class="heading-toolbar heading-actions">
        <button class="icon-button" type="button" :aria-label="msg('刷新任务配置')" :title="msg('刷新任务配置')" :disabled="loading || busy" @click="refresh"><RefreshCw :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <p v-if="!isEditTarget" class="error body-6" role="alert">{{ msg('任务编号无效。') }}</p>
    <template v-else>
      <p v-if="loading" class="form-note body-6" role="status">{{ msg('正在加载任务') }}</p>
      <div v-if="readError" class="read-error" role="alert">
        <p class="error body-6">{{ msg(readError) }}</p>
        <button type="button" class="button-sm" @click="refresh"><RefreshCw :size="18" aria-hidden="true" />{{ msg('重试') }}</button>
      </div>
      <ToastStack><p v-if="writeError" class="error body-6" role="alert">{{ msg(writeError) }}</p><p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p><p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p></ToastStack>



        <section v-if="operationReference && operationUncertain" class="operation-recovery" :aria-label="msg('保存状态')"><p class="body-6">{{ msg('暂时无法确认是否保存成功，请不要重复操作。') }}</p>


        </section>

      <section v-if="editing && source && sourceRevision" class="task-context" :aria-label="msg('任务信息')">
        <p class="body-6">{{ msg('任务') }} <span class="mono">{{ target }}</span></p>
              </section>
      <form v-if="!readError" ref="form" novalidate @input="markDirty" @submit.prevent="save">
        <nav class="form-nav" :aria-label="msg('表单分区导航')">
          <button v-for="section in sections" :key="section.id" type="button" class="form-nav-chip body-6" :class="{ active: activeSection === section.id }" :aria-current="activeSection === section.id ? 'true' : undefined" @click="jumpTo(section.id)">{{ msg(section.label) }}</button>
        </nav>
        <section id="task-section-basic" data-section="basic" class="form-section">
          <h2 class="title-3">{{ msg('基本信息') }}</h2>
          <div class="field-group">
          <div class="field" data-field="name"><label for="task-name">{{ msg('任务名称') }} <span aria-hidden="true" class="required">*</span></label><input id="task-name" v-model="fields.name" type="text" autocomplete="off" spellcheck="false" :disabled="locked" :aria-invalid="Boolean(fieldErrors.name)" :aria-describedby="fieldErrors.name ? 'task-name-error' : undefined" /><p v-if="fieldErrors.name" id="task-name-error" class="field-error">{{ msg(fieldErrors.name) }}</p></div>
          <div class="field" data-field="remark"><label for="task-remark">{{ msg('备注') }}</label><textarea id="task-remark" v-model="fields.remark" rows="3" :disabled="locked" :aria-invalid="Boolean(fieldErrors.remark)" :aria-describedby="fieldErrors.remark ? 'task-remark-error' : undefined"></textarea><p v-if="fieldErrors.remark" id="task-remark-error" class="field-error">{{ msg(fieldErrors.remark) }}</p></div>
          </div>
        <div class="toggle-fields">
          <label class="checkbox-field body-6"><input v-model="fields.enabled" type="checkbox" :disabled="locked" /><span>{{ msg('启用任务') }}</span></label>
          <label class="checkbox-field body-6"><input v-model="fields.pinned" type="checkbox" :disabled="locked" /><span>{{ msg('置顶任务') }}</span></label>
        </div>
        </section>
        <section id="task-section-command" data-section="command" class="form-section">
          <h2 class="title-3">{{ msg('命令与配置') }}</h2>
        <div class="field" data-field="command" tabindex="-1">
          <label for="task-command">{{ msg('命令') }} <span aria-hidden="true" class="required">*</span></label>
          <textarea id="task-command" v-model="fields.command" rows="8" autocomplete="off" spellcheck="false" :placeholder="msg('输入命令')" :disabled="locked" :aria-invalid="Boolean(fieldErrors.command) || commandBlocked" :aria-describedby="[fieldErrors.command && 'task-command-error', commandIssue && 'task-command-compatibility'].filter(Boolean).join(' ') || undefined"></textarea>
          <p v-if="commandIssue" id="task-command-compatibility" class="body-6" role="status">{{ commandIssue }}{{ unsupportedRuntime && !commandBlocked ? msg(' 你仍可以修改任务的其他设置。') : '' }}</p>
          <p v-if="fieldErrors.command" id="task-command-error" class="field-error" role="alert">{{ msg(fieldErrors.command) }}</p>
        </div>
        <div class="field" data-field="config_path"><label for="task-config">{{ msg('配置文件路径') }}</label><input id="task-config" v-model="fields.config_path" type="text" autocomplete="off" spellcheck="false" :disabled="locked" :aria-invalid="Boolean(fieldErrors.config_path)" :aria-describedby="fieldErrors.config_path ? 'task-config-error' : undefined" /><p v-if="fieldErrors.config_path" id="task-config-error" class="field-error">{{ msg(fieldErrors.config_path) }}</p><RouterLink v-if="editing && server?.config_path" :to="`/tasks/${server.id}/config`" class="body-6">{{ msg('配置文件') }}</RouterLink></div>
        </section>
        <section id="task-section-schedule" data-section="schedule" class="form-section">
          <h2 class="title-3">{{ msg('定时规则') }}</h2>
        <div class="field" data-field="cron"><label for="task-cron">{{ msg('定时规则') }}</label><div class="cron-row"><input id="task-cron" v-model="fields.cron" type="text" maxlength="300" autocomplete="off" spellcheck="false" :placeholder="msg('留空表示手动任务')" :disabled="locked" :aria-invalid="Boolean(fieldErrors.cron) || Boolean(scheduleError)" :aria-describedby="[fieldErrors.cron && 'task-cron-error', scheduleError && 'task-cron-preview-error'].filter(Boolean).join(' ') || undefined" /><button id="task-cron-preview" type="button" class="button-sm" :disabled="locked || !canPreviewSchedule" @click="previewCron">{{ scheduleLoading ? msg('正在计算') : msg('预览下次执行') }}</button></div><p v-if="fieldErrors.cron" id="task-cron-error" class="field-error">{{ msg(fieldErrors.cron) }}</p><p v-else-if="scheduleError" id="task-cron-preview-error" class="field-error" role="alert">{{ msg(scheduleError) }}</p><div v-else-if="schedulePreview && schedulePreview.cron === fields.cron.trim()" class="cron-preview" aria-live="polite"><p class="body-6">{{ msg('按面板时间（UTC{offset}）接下来的执行时间：', { offset: (schedulePreview.timezone_offset_hours >= 0 ? '+' : '') + schedulePreview.timezone_offset_hours }) }}</p><ol><li v-for="run in schedulePreview.next" :key="run.virtual_at">{{ formatDateTime(run.virtual_at) }}</li></ol></div><p v-else class="field-note">{{ msg('支持 5 或 6 段定时表达式。启用任务后，面板会按规则自动运行。') }}</p></div>
        </section>
        <section ref="envPanel" id="task-section-runtime" data-section="runtime" class="form-section">
          <h2 class="title-3">{{ msg('代理与环境变量') }}</h2>
        <ProxyPicker v-model="selectedProxy" :disabled="locked || stale || operationUncertain" @update:model-value="markDirty" />
          <TaskEnvEditor ref="envEditor" :keys="envKeys" :disabled="locked || stale || operationUncertain" @change="onEnvChange" />
        </section>
        <section id="task-section-notify" data-section="notify" class="form-section">
        <NotificationPicker :key="contextKey" ref="notificationPicker" v-model="selectedNotify" :disabled="locked || stale || operationUncertain" @update:model-value="markDirty" />
        </section>
        <section v-if="editing && source" id="task-section-advanced" data-section="advanced" class="form-section form-advanced" aria-labelledby="advanced-title">
          <h2 id="advanced-title" class="title-3">{{ msg('其他高级设置') }}</h2>
          <p class="body-6">{{ msg('本页不修改以下设置，保存后任务保持原值。') }}</p>
          <dl>
            <div><dt>{{ msg('合集') }}</dt><dd>{{ source.collection_id ?? msg('未设置') }}</dd></div>
            <div><dt>{{ msg('随机延迟') }}</dt><dd>{{ source.random_delay.mode === 'none' ? msg('未启用') : source.random_delay.mode === 'default' ? msg('默认延迟') : msg('{seconds} 秒', { seconds: source.random_delay.seconds }) }}</dd></div>
            <div><dt>{{ msg('重试') }}</dt><dd>{{ msg('{count} 次，间隔 {interval} 秒', { count: source.retry.attempts, interval: source.retry.interval_seconds }) }}</dd></div>
          </dl>
        </section>
        <section v-if="stale" class="conflict" role="alert" aria-labelledby="conflict-title">
          <h2 id="conflict-title" class="title-3"><ShieldAlert :size="20" aria-hidden="true" />{{ msg('任务已在别处更新') }}</h2>
                    <button v-if="!server" type="button" class="button-sm" :disabled="loading" @click="refreshConflict">{{ msg('加载最新内容') }}</button>
          <div v-else class="conflict-actions"><button type="button" class="button-sm" @click="continueFromServer">{{ msg('保留我的修改并继续编辑') }}</button><button type="button" class="button-sm" @click="adoptServer">{{ msg('载入最新内容') }}</button></div>
        </section>
        <FormActions :dirty="dirty" :busy="busy || checkingNotify" :disabled="saved || stale || operationUncertain || loading" :status="saved ? msg('已保存，定时计划尚未生效') : ''" @save="save" @cancel="cancel" />
      </form>
      <section v-if="editing && server" id="task-section-webhook" data-section="webhook" class="form-webhook">
        <TaskWebhookCard :task-id="target" />
      </section>
    </template>
    <Teleport to="body">
      <section v-if="confirm" class="confirm-layer" role="presentation" @click.self="answer(false)">
        <div ref="dialog" class="confirm-dialog" role="dialog" aria-modal="true" aria-labelledby="confirm-title" @keydown="dialogKeydown">
          <h2 id="confirm-title" class="title-2"><AlertTriangle :size="20" aria-hidden="true" />{{ msg('确认操作') }}</h2>
          <p class="body-6">{{ msg(confirm.message) }}</p>
          <div class="confirm-actions"><button type="button" class="button-sm" @click="answer(false)">{{ msg('继续编辑') }}</button><button type="button" class="button-sm danger-secondary" @click="answer(true)">{{ msg('确认离开') }}</button></div>
        </div>
      </section>
    </Teleport>
  </section>
</template>

<style scoped>
.task-form-page { min-width: 0; max-width: 900px; }
.task-form-page > form {
  display: grid;
  gap: 16px;
  padding: 18px 20px;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: var(--surface);
  box-shadow: 0 1px 2px rgba(24, 32, 45, .04), 0 10px 28px -20px rgba(24, 32, 45, .22);
}
.back-link { display: inline-flex; align-items: center; gap: 8px; min-height: 44px; padding: 8px 12px; border: 1px solid #cfd2d8; border-radius: 4px; color: #30343a; text-decoration: none; background: #fff; font-size: 14px; line-height: 20px; font-weight: 600; }
.back-link:hover { background: #ecedf0; }
.form-title-row { margin-top: 12px; }
.field-group { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
.field-group > .field { margin-bottom: 0; }
.field textarea { resize: vertical; min-height: 88px; }
.field input[aria-invalid="true"], .field textarea[aria-invalid="true"] { border-color: #a0263b; }
.field-error { margin: 0; font-size: 14px; line-height: 20px; color: #a0263b; }
.field-note { margin: 0; color: #5c626b; font-size: 13px; line-height: 18px; }
.required { color: #a0263b; }
.toggle-fields { display: flex; flex-wrap: wrap; gap: 18px; margin: 0; padding: 10px 14px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.toggle-fields .checkbox-field { margin: 0; }
.form-nav { position: sticky; top: 68px; z-index: 12; display: flex; gap: 8px; margin: -4px -4px 0; padding: 6px 4px; overflow-x: auto; overscroll-behavior: contain; background: var(--surface); scrollbar-width: thin; }
.form-nav-chip { flex: 0 0 auto; min-height: 34px; padding: 6px 12px; border: 1px solid var(--line-strong); border-radius: 999px; background: var(--surface); color: var(--muted); font-weight: 600; white-space: nowrap; cursor: pointer; }
.form-nav-chip:hover { border-color: #aeb9d4; background: #fafbff; }
.form-nav-chip.active { border-color: var(--primary); background: var(--primary-wash); color: var(--primary-deep); }
.form-section { display: grid; gap: 16px; min-width: 0; padding-top: 16px; border-top: 1px solid var(--line); scroll-margin-top: 128px; overflow-wrap: anywhere; }
.form-section > h2 { margin: 0; }
.form-section .field:last-child, .form-section .toggle-fields:last-child { margin-bottom: 0; }
.form-advanced { padding: 14px 16px; border: 1px solid #edf0f7; border-radius: 10px; background: #fafbfe; }
.form-advanced p { margin: 0; color: #60646c; }
.form-webhook { scroll-margin-top: 128px; }
.task-context { display: flex; flex-wrap: wrap; gap: 8px 24px; margin-bottom: 14px; padding: 10px 12px; border: 1px solid var(--line); border-radius: 10px; background: #fafbfe; color: #60646c; }
.task-context p { margin: 0; overflow-wrap: anywhere; }
.read-error { display: grid; justify-items: start; gap: 12px; }
.form-note { color: #60646c; }
.form-notice { margin: 0 0 24px; color: #056451; }
.form-error { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 12px; padding: 12px; border: 1px solid #e6c3c9; border-radius: 4px; background: #fff7f8; }
.form-error p { margin: 0; color: #a0263b; overflow-wrap: anywhere; }
.conflict { margin-top: 24px; padding: 16px; border: 1px solid #e5c98f; border-radius: 4px; background: #fffaf0; }
.conflict h2 { display: flex; gap: 8px; align-items: center; margin: 0 0 12px; color: #79530b; }
.conflict p { margin: 0 0 12px; }
.conflict-actions { display: flex; flex-wrap: wrap; gap: 12px; }
.cron-row { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
.cron-row input { flex: 1 1 220px; min-width: 0; }
.cron-preview { display: grid; gap: 4px; margin-top: 8px; padding: 10px 12px; border: 1px solid var(--line); border-radius: 10px; background: #fafbfe; }
.cron-preview p { margin: 0; color: var(--muted); }
.cron-preview ol { margin: 0; padding-left: 20px; color: var(--muted); font-variant-numeric: tabular-nums; }
.operation-recovery { margin-top: 14px; padding: 14px 16px; border: 1px solid var(--line); border-radius: 12px; background: #fafbfe; }
.operation-recovery h2 { margin: 0 0 12px; }
.operation-recovery p { margin: 0 0 12px; }
.request-id { overflow-wrap: anywhere; color: #60646c; }
.confirm-layer { position: fixed; inset: 0; z-index: 40; display: grid; place-items: center; padding: 16px; background: rgb(32 33 36 / 35%); }
.confirm-dialog { width: min(100%, 448px); max-height: calc(100dvh - 32px); overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; padding: 24px; border-radius: 4px; background: #fff; box-shadow: 0 12px 32px rgb(32 33 36 / 18%); }
.confirm-dialog h2 { display: flex; align-items: center; gap: 8px; margin: 0 0 12px; }
.confirm-dialog p { color: #51545b; }
.confirm-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 12px; }
.danger-secondary { color: #8a1f33; border-color: #d9aeb7; }
.danger-secondary:hover:not(:disabled) { background: #fff0f2; }
.form-nav + .form-section { border-top: 0; padding-top: 8px; }
@media (max-width: 640px) {
  .form-nav { top: 60px; }
  .field-group { grid-template-columns: minmax(0, 1fr); gap: 0; }
  .field-group > .field { margin-bottom: 24px; }
  .conflict-actions { display: grid; }
  .confirm-actions button { flex: 1; }
}
</style>
