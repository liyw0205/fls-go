<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { AlertTriangle, Download, FileArchive, Plus, Search, Trash2, Upload, X } from '@lucide/vue'
import { msg, locale } from '../i18n'
import { ApiError, newRequestRef } from '../api'
import {
  backupContentCategories, backupContentHints, backupContentLabels, backupDownloadURL, describeBackupContents, createBackup, deleteBackup,
  getBackupRestoreByRequest, hashBusinessBackup, isBackupRestoreResult, listBackups, previewBusinessBackup,
  restoreBusinessBackup, restoreStoredBackup, type BackupContent, type BackupPreview, type BackupRestoreResult,
  type BackupStorageItem,
} from '../backups'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { fetchHealth } from '../health'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import BackupWebDAVCard from '../components/BackupWebDAVCard.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'
import { useDialogLayer } from '../components/dialog-focus'

const props = defineProps<{ embedded?: boolean }>()

const session = useSessionStore()
const file = ref<File | null>(null)
const preview = ref<BackupPreview | null>(null)
const loading = ref(false)
const writing = ref(false)
const recovering = ref(false)
const restarting = ref(false)
const error = ref('')
const storageError = ref('')
const notice = ref('')
const references = ref<StoredReference[]>([])
const selected = ref<string | null>(null)
const restored = ref<BackupRestoreResult | null>(null)
const backups = ref<BackupStorageItem[]>([])
const backupLimit = ref(5)
const listLoading = ref(false)
const listError = ref('')
const createOpen = ref(false)
const createDialog = useDialogLayer(() => { createOpen.value = false })
const createChecked = ref<Record<string, boolean>>({})
const createBusy = ref(false)
const deleteTarget = ref<BackupStorageItem | null>(null)
const deleteBusy = ref(false)
const checked = ref<Record<string, boolean>>({})
const restoreChoice = ref<
  | { kind: 'upload'; file: File; preview: BackupPreview; epoch: number; context: NonNullable<ReturnType<typeof scope>> }
  | { kind: 'stored'; item: BackupStorageItem }
  | null
>(null)
const restoreDialog = useDialogLayer(() => closeRestoreChoice())
const fileInputKey = ref(0)
let controller: AbortController | null = null
let recoveryController: AbortController | null = null
let listController: AbortController | null = null
let epoch = 0
let recoveryEpoch = 0
let listEpoch = 0
let disposed = false
// Not-found is not proof of non-publication. Only a known terminal receipt releases this lock.
const pending = computed(() => references.value.find(item => !['succeeded', 'failed', 'cancelled', 'partial', 'rejected'].includes(item.status ?? 'unknown')))
const blocked = computed(() => loading.value || writing.value || recovering.value || restarting.value || createBusy.value || deleteBusy.value || !!pending.value || !!storageError.value || !session.authenticated)
// Preview upload is read-only: an unresolved previous restore must not block inspecting a file.
const previewBlocked = computed(() => loading.value || writing.value || recovering.value || restarting.value || !!storageError.value || !session.authenticated)
const selectedCreateContents = computed(() => backupContentCategories.filter(category => createChecked.value[category]))
const choiceContents = computed<BackupContent[]>(() => {
  const choice = restoreChoice.value
  if (!choice) return []
  return choice.kind === 'upload' ? [...choice.preview.contents] : [...choice.item.contents]
})
const chosenContents = computed(() => choiceContents.value.filter(category => checked.value[category]))

function backupError(cause: unknown) {
  if (cause instanceof ApiError && cause.code === 'invalid_backup') return '备份文件检查失败：文件不完整、版本不兼容，或不是有效的备份文件。'
  if (cause instanceof ApiError && cause.code === 'body_too_large') return '在线预览只支持不超过 64 MB 的备份文件和内容；更大的备份请在本地使用命令行工具检查。'
  if (cause instanceof ApiError && cause.code === 'restore_in_progress') return '另一个恢复任务正在等待重启生效，请稍后再试。'
  if (cause instanceof ApiError && cause.code === 'not_found') return '备份不存在或已被删除。'
  if (cause instanceof ApiError && cause.code === 'backup_preview_busy') return '另一个备份操作正在进行，请稍后再试。'
  return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '无法完成备份操作，请查看操作记录；恢复结果未确认时，请不要重复操作。'
}
function scope() { return session.instanceId && session.session ? { instance: session.instanceId, session: session.session, subject: session.session.subject } : null }
const sleep = (ms: number) => new Promise(resolve => setTimeout(resolve, ms))
// Restore staging returns an `unknown` receipt right before the server restarts
// into the restored data. Wait for the new instance and read the final receipt.
async function awaitRestoreActivation(requestId: string, context: NonNullable<ReturnType<typeof scope>>, signal: AbortSignal): Promise<void> {
  restarting.value = true
  notice.value = '备份校验通过，服务正在自动重启并应用恢复，请稍候…'
  const before = session.instanceId
  const deadline = Date.now() + 120000
  try {
    while (!disposed && Date.now() < deadline) {
      await sleep(1200)
      if (disposed || signal.aborted) return
      try {
        const health = await fetchHealth(signal)
        if (health.instance_id !== before) {
          // Give startup FinalizeRestore a moment if still reconciling.
          for (let attempt = 0; attempt < 10; attempt++) {
            try {
              const operation = await getBackupRestoreByRequest(requestId, signal)
              updateReference(context.instance, context.subject, requestId, { status: operation.state, operation_id: operation.id })
              if (operation.state === 'succeeded') {
                restored.value = isBackupRestoreResult(operation.result, operation.id) ? operation.result : null
                notice.value = '备份已恢复并生效，数据已加载完成。'
              } else if (operation.state === 'failed') {
                notice.value = '恢复应用失败，已保留原有数据；请查看操作记录。'
              } else {
                await sleep(1000)
                continue
              }
              loadReferences()
              void loadBackups(true)
              return
            } catch (cause) {
              if (cause instanceof ApiError && cause.code === 'unauthenticated') throw cause
              await sleep(1000)
            }
          }
          notice.value = '恢复未完成，请查看操作记录。'
          return
        }
      } catch { /* server is mid-restart */ }
    }
    notice.value = '恢复已提交，服务仍在重启，请稍后刷新页面查看。'
  } finally { if (!disposed) restarting.value = false }
}
function same(value: NonNullable<ReturnType<typeof scope>>) { return !disposed && session.authenticated && session.instanceId === value.instance && session.session === value.session }
function loadReferences() {
  const value = scope()
  if (!value || !session.authenticated) return
  try {
    references.value = listReferences(value.instance, value.subject).filter(item => item.target === 'backups.restore')
    storageError.value = ''
  } catch (cause) { storageError.value = backupError(cause) }
}
async function loadBackups(quiet = false) {
  if (!session.authenticated) { backups.value = []; return }
  const run = ++listEpoch
  listController?.abort()
  const active = new AbortController()
  listController = active
  if (!quiet) listLoading.value = true
  listError.value = ''
  try {
    const page = await listBackups(active.signal)
    if (disposed || run !== listEpoch) return
    backups.value = page.items
    backupLimit.value = page.limit
  } catch (cause) {
    if (disposed || run !== listEpoch || cause instanceof ApiError && cause.kind === 'cancelled') return
    listError.value = backupError(cause)
  } finally { if (!disposed && run === listEpoch) listLoading.value = false }
}
function choose(event: Event) {
  if (previewBlocked.value) return
  epoch++
  controller?.abort()
  const input = event.target as HTMLInputElement
  file.value = input.files?.[0] ?? null
  preview.value = null
  error.value = ''
  notice.value = ''
  restoreChoice.value = null
  restored.value = null
}
async function submit() {
  const value = scope()
  const selected = file.value
  if (!value || !selected || previewBlocked.value) return
  const run = ++epoch
  const active = new AbortController()
  controller?.abort()
  controller = active
  loading.value = true
  preview.value = null
  restoreChoice.value = null
  error.value = ''
  notice.value = ''
  try {
    const data = await previewBusinessBackup(selected, active.signal)
    if (run !== epoch || !same(value) || file.value !== selected) return
    preview.value = data
    notice.value = '备份文件检查通过。本次上传只做预览，不会解压、恢复或替换当前服务。'
  } catch (cause) {
    if (run !== epoch || !same(value)) return
    error.value = backupError(cause)
  } finally { if (run === epoch && same(value)) loading.value = false }
}
function openCreate() {
  if (blocked.value) return
  error.value = ''
  createChecked.value = Object.fromEntries(backupContentCategories.map(category => [category, true]))
  createOpen.value = true
}
async function submitCreate() {
  const contents = selectedCreateContents.value
  if (!contents.length || createBusy.value) return
  createBusy.value = true
  error.value = ''
  notice.value = ''
  try {
    const page = await createBackup(contents, newRequestRef())
    backups.value = page.items
    backupLimit.value = page.limit
    createOpen.value = false
    notice.value = '备份已创建。'
  } catch (cause) { error.value = backupError(cause) }
  finally { createBusy.value = false }
}
async function removeBackup() {
  const item = deleteTarget.value
  if (!item || deleteBusy.value) return
  deleteBusy.value = true
  error.value = ''
  notice.value = ''
  try {
    await deleteBackup(item.name, newRequestRef())
    deleteTarget.value = null
    notice.value = '备份已删除。'
    await loadBackups(true)
  } catch (cause) {
    deleteTarget.value = null
    error.value = backupError(cause)
  } finally { deleteBusy.value = false }
}
function prepareRestore() {
  const context = scope()
  if (!context || blocked.value || !file.value || !preview.value) return
  checked.value = Object.fromEntries(preview.value.contents.map(category => [category, true]))
  restoreChoice.value = { kind: 'upload', file: file.value, preview: preview.value, epoch, context }
  error.value = ''
}
function prepareStored(item: BackupStorageItem) {
  if (blocked.value || !item.contents.length) return
  checked.value = Object.fromEntries(item.contents.map(category => [category, true]))
  restoreChoice.value = { kind: 'stored', item }
  error.value = ''
  notice.value = ''
}
function closeRestoreChoice() {
  if (writing.value) return
  restoreChoice.value = null
}
async function restore() {
  const current = restoreChoice.value
  const contents = chosenContents.value
  restoreChoice.value = null
  if (!current || current.kind !== 'upload' || !contents.length || blocked.value || !same(current.context)
    || current.epoch !== epoch || file.value !== current.file || preview.value !== current.preview) return
  const expected = current
  const run = ++epoch
  const active = new AbortController()
  controller?.abort()
  controller = active
  writing.value = true
  error.value = ''
  notice.value = ''
  restored.value = null
  let submitted: StoredReference | undefined
  const isCurrent = () => run === epoch && same(expected.context) && file.value === expected.file && !active.signal.aborted
  try {
    const sha256 = await hashBusinessBackup(expected.file, active.signal)
    // Hashing can outlive this page/session. No identifier is saved and no bytes are sent until this check passes.
    if (!isCurrent()) return
    loadReferences()
    if (pending.value || storageError.value) return
    const reference: StoredReference = { ...newRequestRef(), target: 'backups.restore', status: 'unknown' }
    try { saveReference(expected.context.instance, expected.context.subject, reference) }
    catch (cause) { storageError.value = backupError(cause); return }
    loadReferences()
    selected.value = reference.request_id
    submitted = reference
    const operation = await restoreBusinessBackup(expected.file, sha256, reference, active.signal, contents)
    if (!isCurrent()) return
    updateReference(expected.context.instance, expected.context.subject, reference.request_id, { status: operation.state, operation_id: operation.id })
    if (operation.state === 'succeeded' && isBackupRestoreResult(operation.result, operation.id)) restored.value = operation.result
    notice.value = operation.state === 'succeeded' ? '所选内容已恢复并生效。'
      : operation.state === 'failed' ? '恢复失败，当前服务数据未改变。' : '恢复已准备完成。'
    loadReferences()
    void loadBackups(true)
    if (operation.code === 'restore_restart') {
      if (operation.code === 'restore_restart') await awaitRestoreActivation(reference.request_id, expected.context, active.signal)
    }
  } catch (cause) {
    if (!isCurrent()) return
    error.value = backupError(cause)
    // Only explicit pre-claim rejections can release the local interlock. A
    // lost response, conflicting identity or failed receipt read is ambiguous.
    if (submitted && cause instanceof ApiError && (
      cause.status === 429 && cause.code === 'backup_preview_busy'
      || cause.status === 403 && cause.code === 'csrf_failed'
      || cause.status === 400 && ['invalid_request', 'invalid_request_id'].includes(cause.code ?? '')
    )) {
      selected.value = null
      try { updateReference(expected.context.instance, expected.context.subject, submitted.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = backupError(storageCause); return }
    }
    loadReferences()
  } finally { if (run === epoch && same(expected.context)) writing.value = false }
}
async function restoreStored() {
  const choice = restoreChoice.value
  const contents = chosenContents.value
  restoreChoice.value = null
  const context = scope()
  if (!choice || choice.kind !== 'stored' || !context || !contents.length || blocked.value) return
  const run = ++epoch
  const active = new AbortController()
  controller?.abort()
  controller = active
  writing.value = true
  error.value = ''
  notice.value = ''
  restored.value = null
  let submitted: StoredReference | undefined
  const isCurrent = () => run === epoch && same(context) && !active.signal.aborted
  try {
    loadReferences()
    if (pending.value || storageError.value) return
    const reference: StoredReference = { ...newRequestRef(), target: 'backups.restore', status: 'unknown' }
    try { saveReference(context.instance, context.subject, reference) }
    catch (cause) { storageError.value = backupError(cause); return }
    loadReferences()
    selected.value = reference.request_id
    submitted = reference
    const operation = await restoreStoredBackup(choice.item.name, contents, reference, active.signal)
    if (!isCurrent()) return
    updateReference(context.instance, context.subject, reference.request_id, { status: operation.state, operation_id: operation.id })
    if (operation.state === 'succeeded' && isBackupRestoreResult(operation.result, operation.id)) restored.value = operation.result
    notice.value = operation.state === 'succeeded' ? '所选内容已恢复并生效。'
      : operation.state === 'failed' ? '恢复失败，当前服务数据未改变。' : '恢复已准备完成。'
    loadReferences()
    void loadBackups(true)
    if (operation.code === 'restore_restart') {
      if (operation.code === 'restore_restart') await awaitRestoreActivation(reference.request_id, context, active.signal)
    }
  } catch (cause) {
    if (!isCurrent()) return
    error.value = backupError(cause)
    if (submitted && cause instanceof ApiError && cause.kind !== 'unknown') {
      selected.value = null
      try { updateReference(context.instance, context.subject, submitted.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = backupError(storageCause); return }
    }
    loadReferences()
  } finally { if (run === epoch && same(context)) writing.value = false }
}
async function recover(requestId: string) {
  const value = scope()
  if (!value || !session.authenticated || writing.value) return
  const run = ++recoveryEpoch
  recoveryController?.abort()
  const active = new AbortController()
  recoveryController = active
  selected.value = requestId
  recovering.value = true
  restored.value = null
  notice.value = ''
  error.value = ''
  const current = () => run === recoveryEpoch && same(value) && !active.signal.aborted
  try {
    const operation = await getBackupRestoreByRequest(requestId, active.signal)
    if (!current()) return
    updateReference(value.instance, value.subject, requestId, { status: operation.state, operation_id: operation.id })
    restored.value = operation.state === 'succeeded' && isBackupRestoreResult(operation.result, operation.id) ? operation.result : null
    if (restored.value && restored.value.activated) notice.value = '备份已恢复并生效，数据已加载完成。'
    else if (operation.code === 'restore_restart') {
      recovering.value = false
      await awaitRestoreActivation(requestId, value, active.signal)
    }
    loadReferences()
  } catch (cause) { if (current()) error.value = backupError(cause) }
  finally { if (current()) recovering.value = false }
}

watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  epoch++
  recoveryEpoch++
  listEpoch++
  controller?.abort()
  recoveryController?.abort()
  listLoading.value = false
  listController?.abort()
  loading.value = false
  writing.value = false
  recovering.value = false
  file.value = null
  fileInputKey.value++
  preview.value = null
  error.value = ''
  storageError.value = ''
  notice.value = ''
  references.value = []
  selected.value = null
  restored.value = null
  backups.value = []
  createOpen.value = false
  deleteTarget.value = null
  restoreChoice.value = null
  loadReferences()
  if (session.authenticated) void loadBackups()
  if (pending.value) void recover(pending.value.request_id)
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; epoch++; recoveryEpoch++; listEpoch++; controller?.abort(); recoveryController?.abort(); listController?.abort() })
</script>

<template>
  <section class="backup-page" aria-labelledby="backup-title" :aria-busy="loading || writing || recovering || restarting || createBusy || deleteBusy || listLoading">
    <div class="section-heading"><div class="backup-title-wrap"><h1 v-if="!embedded" id="backup-title" class="heading-6">{{ msg('数据备份') }}</h1><h2 v-else id="backup-title" class="title-2">{{ msg('数据备份') }}</h2><p class="caption-2">{{ msg('无需停止服务即可创建在线备份（保留最近 {limit} 份，超出自动淘汰最旧备份），恢复会在重启后自动生效。', { limit: backupLimit }) }}</p></div></div>
    <div class="backup-warning body-6"><AlertTriangle aria-hidden="true" /><p>{{ msg('创建备份不需要停止服务，最多保留最近 {limit} 份（超出后自动删除最旧的备份）。恢复会在校验通过并自动重启服务后替换所选内容，请确认当前无正在运行的重要任务。', { limit: backupLimit }) }}</p></div>
    <ToastStack><p v-if="error || storageError || listError" class="error body-6" role="alert">{{ msg(error || storageError || listError) }}</p><p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p><p v-if="writing || restarting" role="status" class="body-6">{{ msg(restarting ? '服务正在重启以应用恢复，请勿关闭或刷新页面。' : '正在检查备份文件并准备恢复，请不要重复操作。') }}</p></ToastStack>
    <section class="backup-list-section" aria-labelledby="backup-list-title">
      <div class="backup-list-heading">
        <h2 id="backup-list-title" class="title-3">{{ msg('备份列表') }} <span class="caption-2">{{ msg('{count} 份', { count: backups.length }) }}</span></h2>
        <button class="primary-action button-sm" type="button" :disabled="blocked" @click="openCreate"><Plus :size="16" aria-hidden="true" />{{ msg('创建备份') }}</button>
      </div>
      <p v-if="listLoading" class="body-6">{{ msg('正在加载备份列表') }}</p>
      <p v-else-if="!backups.length" class="body-6">{{ msg('还没有备份。') }}</p>
       <ul v-else class="backup-list" :aria-label="msg('备份列表')">
         <li v-for="item in backups" :key="item.name" class="backup-card">
           <button class="backup-delete icon-button" type="button" :disabled="blocked" :aria-label="msg('删除备份 {date}', { date: new Date(item.created_at).toLocaleString(locale) })" :title="msg('删除备份')" @click="deleteTarget = item"><Trash2 :size="16" aria-hidden="true" /></button>
           <div class="backup-info">
            <strong class="body-5">{{ new Date(item.created_at).toLocaleString(locale) }}</strong>
            <span class="caption-2">{{ (item.size / 1024 / 1024).toFixed(1) }} MB · {{ describeBackupContents(item.contents) || msg('空备份') }}</span>
          </div>
          <div class="backup-actions">
            <button class="backup-action button-sm" type="button" :disabled="blocked" @click="prepareStored(item)">{{ msg('恢复') }}</button>
            <a class="backup-action button-sm" :href="backupDownloadURL(item.name)" :aria-label="msg('下载备份 {name}', { name: item.name })"><Download :size="15" aria-hidden="true" />{{ msg('下载') }}</a>
          </div>
        </li>
      </ul>
    </section>
    <section class="backup-upload" aria-labelledby="backup-upload-title">
      <h2 id="backup-upload-title" class="title-3">{{ msg('从备份文件恢复') }}</h2>
      <form class="backup-form" @submit.prevent="submit">
        <label for="backup-file" class="body-6"><FileArchive aria-hidden="true" />{{ msg('选择 fls-go 备份文件（ZIP，备份包和内容均不超过 64 MB）') }}</label>
        <input id="backup-file" :key="fileInputKey" type="file" accept=".zip,application/zip" :disabled="previewBlocked" @change="choose">
        <p v-if="file" class="caption-2">{{ file.name }} · {{ (file.size / 1024 / 1024).toFixed(1) }} MB</p>
        <button class="button-sm" type="submit" :disabled="previewBlocked || !file"><Upload aria-hidden="true" />{{ msg(loading ? '正在检查备份文件' : '上传并检查') }}</button>
      </form>
      <section v-if="preview" class="preview-card" :aria-label="msg('备份检查结果')">
        <h2 class="title-3">{{ msg('备份文件检查通过') }}</h2>
        <dl><dt>{{ msg('备份格式') }}</dt><dd>{{ preview.format_version }}</dd><dt>{{ msg('创建时间') }}</dt><dd>{{ new Date(preview.created_at).toLocaleString() }}</dd><dt>{{ msg('数据库格式') }}</dt><dd>{{ preview.schema_version }}</dd><dt>{{ msg('备份内容') }}</dt><dd>{{ describeBackupContents(preview.contents) || msg('无内容') }}</dd><dt>{{ msg('条目数') }}</dt><dd>{{ preview.entry_count }}</dd></dl>
        <p class="caption-2">{{ msg('预览不会显示密钥、内部文件路径或逐项清单，也不代表可以直接启动恢复后的服务。') }}</p>
        <button class="button-sm" type="button" :disabled="blocked || !preview.contents.length" @click="prepareRestore">{{ msg('恢复所选内容') }}</button>
      </section>
    </section>
    <BackupWebDAVCard :backups="backups" :locked="blocked" @restored="loadBackups(true); loadReferences()" />
    <section v-if="restored" :aria-label="msg('恢复结果')" class="preview-card">
      <h2 class="title-3">{{ msg(restored.activated ? '备份已恢复并生效' : '恢复已准备') }}</h2>
      <dl><dt>{{ msg('恢复编号') }}</dt><dd class="mono">{{ restored.restore_id }}</dd><dt>{{ msg('启用状态') }}</dt><dd>{{ msg(restored.activated ? '已生效' : '待重启') }}</dd><template v-if="restored.preview"><dt>{{ msg('备份内容') }}</dt><dd>{{ describeBackupContents(restored.preview.contents) }}</dd><dt>{{ msg('备份时间') }}</dt><dd>{{ new Date(restored.preview.created_at).toLocaleString(locale) }}</dd></template></dl>
      <p v-if="restored.activated" class="body-6">{{ msg('服务已重启并加载所选恢复内容。如果界面未刷新出最新数据，可手动刷新页面。') }}</p>
    </section>
    <section v-if="references.length" :aria-label="msg('恢复操作记录')">
      <p v-if="pending" class="body-6" role="status">{{ msg('上次恢复结果尚未确认；仍可上传预览备份文件，确认状态可点「查看恢复状态」。') }}</p>
      <div v-for="reference in references" :key="reference.request_id" class="restore-reference">
        <span class="mono body-6">{{ reference.request_id }}</span>
        <span v-if="reference.status === 'rejected'" class="caption-2">{{ msg('未受理') }}</span>
        <button v-else type="button" :disabled="writing || recovering || loading" @click="recover(reference.request_id)"><Search aria-hidden="true" />{{ msg('查看恢复状态') }}</button>
      </div>
    </section>
    <OperationPanel v-if="selected && !writing" :request-id="selected" :record-reference="false" />
    <Teleport to="body">
      <div v-if="createOpen" class="dialog-overlay" @click.self="createOpen = false">
        <section :ref="createDialog.dialog" class="dialog-card" role="dialog" aria-modal="true" aria-labelledby="backup-create-title" @keydown="createDialog.keydown">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">{{ msg('在线备份') }}</p><h2 id="backup-create-title" class="title-2">{{ msg('选择备份内容') }}</h2></div>
            <button class="icon-button" type="button" :aria-label="msg('关闭创建备份')" :title="msg('关闭创建备份')" :disabled="createBusy" @click="createOpen = false"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body">
            <p class="caption-2">{{ msg('勾选需要备份的内容。未勾选的内容不会写入备份包。') }}</p>
            <label v-for="category in backupContentCategories" :key="category" class="backup-choice">
              <input type="checkbox" :checked="createChecked[category]" :disabled="createBusy" @change="createChecked[category] = ($event.target as HTMLInputElement).checked" />
              <span><strong>{{ msg(backupContentLabels[category]) }}</strong><span class="caption-2">{{ msg(backupContentHints[category]) }}</span></span>
            </label>
          </div>
          <div class="dialog-actions">
            <button class="button-sm" type="button" :disabled="createBusy" @click="createOpen = false">{{ msg('取消') }}</button>
            <button class="primary-action button-sm" type="button" :disabled="createBusy || !selectedCreateContents.length" @click="submitCreate">{{ msg(createBusy ? '正在创建' : '确定') }}</button>
          </div>
        </section>
      </div>
      <div v-if="restoreChoice" class="dialog-overlay" @click.self="closeRestoreChoice">
        <section :ref="restoreDialog.dialog" class="dialog-card" role="dialog" aria-modal="true" aria-labelledby="backup-restore-title" @keydown="restoreDialog.keydown">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">{{ msg('恢复备份') }}</p><h2 id="backup-restore-title" class="title-2">{{ msg('选择恢复内容') }}</h2></div>
            <button class="icon-button" type="button" :aria-label="msg('关闭恢复选择')" :title="msg('关闭恢复选择')" :disabled="writing" @click="closeRestoreChoice"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body">
            <p class="body-6 mono">{{ restoreChoice.kind === 'upload' ? restoreChoice.file.name : restoreChoice.item.name }}</p>
            <p class="caption-2">{{ msg('只会恢复勾选的内容。确认后服务会自动重启并应用所选备份（旧版本数据库备份会自动迁移升级）。') }}</p>
            <p v-if="!choiceContents.length" class="caption-2">{{ msg('这个备份里没有可恢复的内容。') }}</p>
            <label v-for="category in choiceContents" :key="category" class="backup-choice">
              <input type="checkbox" :checked="checked[category]" :disabled="writing" @change="checked[category] = ($event.target as HTMLInputElement).checked" />
              <span><strong>{{ msg(backupContentLabels[category]) }}</strong><span class="caption-2">{{ msg(backupContentHints[category]) }}</span></span>
            </label>
          </div>
          <div class="dialog-actions">
            <button class="button-sm" type="button" :disabled="writing" @click="closeRestoreChoice">{{ msg('取消') }}</button>
            <button class="primary-action button-sm" type="button" :disabled="blocked || !chosenContents.length" @click="restoreChoice.kind === 'upload' ? restore() : restoreStored()"><Upload :size="16" aria-hidden="true" />{{ msg('确定') }}</button>
          </div>
        </section>
      </div>
    </Teleport>
    <ConfirmDialog v-if="deleteTarget" :title="msg('删除备份')" :target-label="msg('备份文件')" :target="deleteTarget.name" :version="deleteTarget.created_at" :confirm-label="msg('确认删除')" :disabled="deleteBusy || blocked" @cancel="deleteTarget = null" @confirm="removeBackup">
      <p class="body-6">{{ msg('删除后无法恢复该备份文件。当前服务和其他备份不受影响。') }}</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.backup-page { min-width: 0; }
.backup-title-wrap { min-width: 0; }
.backup-title-wrap p { margin: 6px 0 0; }
.backup-warning { display: flex; gap: 10px; align-items: flex-start; padding: 14px; margin: 18px 0; border: 1px solid #e7c66a; border-radius: 8px; background: #fff9e8; min-width: 0; }
.backup-warning svg { flex: 0 0 auto; margin-top: 2px; }
.backup-warning p { margin: 0; min-width: 0; overflow-wrap: anywhere; }
.backup-list-section { padding: 18px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); box-shadow: 0 8px 22px rgba(61, 70, 115, .045); }
.backup-list-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 10px; }
.backup-list-heading h2 { margin: 0; }
.backup-list { display: grid; gap: 10px; list-style: none; margin: 0; padding: 0; }
.backup-list > li { display: flex; position: relative; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px 14px; padding: 14px 48px 14px 14px; border: 1px solid var(--line); border-radius: 10px; background: #fbfcff; }
.backup-info { display: grid; gap: 3px; min-width: 0; flex: 1 1 260px; }
.backup-info strong { overflow-wrap: anywhere; }
.backup-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.backup-action { min-height: 34px; min-width: 72px; padding: 5px 10px; display: inline-flex; align-items: center; justify-content: center; gap: 5px; border: 1px solid var(--line-strong); border-radius: 8px; color: var(--ink); background: var(--surface); box-shadow: 0 1px 2px rgba(20, 23, 51, .04); font-size: 13px; line-height: 18px; text-decoration: none; cursor: pointer; }
.backup-action:hover:not(:disabled) { background: var(--primary-wash); border-color: #c5cafa; color: var(--primary-deep); text-decoration: none; }
.backup-action:focus-visible { outline: 3px solid rgba(79, 70, 229, .28); outline-offset: 2px; }
.backup-action:disabled { opacity: .52; cursor: default; }
.backup-delete { position: absolute; top: 8px; right: 8px; width: 32px; min-width: 32px; height: 32px; min-height: 32px; padding: 6px; color: #b92f4a; }
.backup-delete:hover:not(:disabled) { color: #a1263e; background: var(--danger-wash); }
.backup-upload { margin-top: 18px; min-width: 0; max-width: 760px; padding: 18px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); box-shadow: 0 8px 22px rgba(61, 70, 115, .045); overflow-wrap: anywhere; }
.backup-upload h2 { margin: 0 0 8px; }
.backup-upload .backup-form { margin: 0; max-width: 100%; min-width: 0; justify-items: stretch; padding: 0; border: 0; background: transparent; box-shadow: none; }
.backup-form { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; min-width: 0; }
.backup-form label { display: flex; align-items: flex-start; gap: 8px; max-width: 100%; overflow-wrap: anywhere; line-height: 22px; }
.backup-form label svg { flex-shrink: 0; margin-top: 2px; }
.backup-form input[type="file"] { display: block; width: 100%; max-width: 100%; min-width: 0; padding: 8px; border: 1px dashed var(--line-strong); border-radius: 10px; background: #fafbfe; font-size: 12px; color: var(--ink-soft); }
.backup-form input[type="file"]::file-selector-button { margin-right: 10px; padding: 6px 10px; border: 1px solid var(--line); border-radius: 6px; background: #fff; color: var(--ink); font-size: 12px; cursor: pointer; }
.backup-form .button-sm { justify-self: start; max-width: 100%; }
.backup-page > section > .preview-card, .backup-upload ~ .preview-card, .preview-card { max-width: 760px; min-width: 0; padding: 18px; border: 1px solid #dfe2e7; border-radius: 12px; background: var(--surface); overflow-wrap: anywhere; }
.preview-card h2 { margin: 0 0 14px; }
.preview-card dl { display: grid; grid-template-columns: minmax(96px, auto) minmax(0, 1fr); gap: 8px 16px; }
.preview-card dt { color: #60646c; }
.preview-card dd { margin: 0; min-width: 0; overflow-wrap: anywhere; word-break: break-word; }
.restore-reference { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; margin: 12px 0; overflow-wrap: anywhere; }
.backup-choice { display: flex; align-items: flex-start; gap: 10px; padding: 8px 0; border-top: 1px solid #f1f3f6; cursor: pointer; }
.backup-choice:first-of-type { border-top: 0; }
.backup-choice input { margin-top: 3px; }
.backup-choice span { display: grid; gap: 2px; min-width: 0; }
@media (max-width: 500px) { .preview-card dl { grid-template-columns: 1fr; gap: 2px; } .preview-card dd { margin-bottom: 8px; } }
</style>
