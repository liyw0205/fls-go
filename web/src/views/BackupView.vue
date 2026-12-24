<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { AlertTriangle, FileArchive, Search, Upload } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { getBackupRestoreByRequest, hashBusinessBackup, isBackupRestoreResult, previewBusinessBackup, restoreBusinessBackup, type BackupPreview, type BackupRestoreResult } from '../backups'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'

const props = defineProps<{ embedded?: boolean }>()

const session = useSessionStore()
const file = ref<File | null>(null)
const preview = ref<BackupPreview | null>(null)
const loading = ref(false)
const writing = ref(false)
const recovering = ref(false)
const error = ref('')
const storageError = ref('')
const notice = ref('')
const references = ref<StoredReference[]>([])
const selected = ref<string | null>(null)
const restored = ref<BackupRestoreResult | null>(null)
const confirmation = ref<{ file: File; preview: BackupPreview; epoch: number; context: NonNullable<ReturnType<typeof scope>> } | null>(null)
const fileInputKey = ref(0)
let controller: AbortController | null = null
let recoveryController: AbortController | null = null
let epoch = 0
let recoveryEpoch = 0
let disposed = false
// Not-found is not proof of non-publication. Only a known terminal receipt releases this lock.
const pending = computed(() => references.value.find(item => !['succeeded', 'failed', 'cancelled', 'partial', 'rejected'].includes(item.status ?? 'unknown')))
const blocked = computed(() => loading.value || writing.value || recovering.value || !!pending.value || !!storageError.value || !session.authenticated)

function msg(cause: unknown) {
  if (cause instanceof ApiError && cause.code === 'invalid_backup') return '备份文件检查失败：文件不完整、版本不兼容，或不是有效的备份文件。'
  if (cause instanceof ApiError && cause.code === 'body_too_large') return '在线预览只支持不超过 64 MB 的备份文件和内容；更大的备份请在本地使用命令行工具检查。'
  return cause instanceof ApiError || cause instanceof ReferenceError ? cause.message : '无法完成备份操作，请查看操作记录；恢复结果未确认时，请不要重复操作。'
}
function scope() { return session.instanceId && session.session ? { instance: session.instanceId, session: session.session, subject: session.session.subject } : null }
function same(value: NonNullable<ReturnType<typeof scope>>) { return !disposed && session.authenticated && session.instanceId === value.instance && session.session === value.session }
function loadReferences() {
  const value = scope()
  if (!value || !session.authenticated) return
  try {
    references.value = listReferences(value.instance, value.subject).filter(item => item.target === 'backups.restore')
    storageError.value = ''
  } catch (cause) { storageError.value = msg(cause) }
}
function choose(event: Event) {
  if (blocked.value) return
  epoch++
  controller?.abort()
  const input = event.target as HTMLInputElement
  file.value = input.files?.[0] ?? null
  preview.value = null
  error.value = ''
  notice.value = ''
  confirmation.value = null
  restored.value = null
}
async function submit() {
  const value = scope()
  const selected = file.value
  if (!value || !selected || blocked.value) return
  const run = ++epoch
  const active = new AbortController()
  controller?.abort()
  controller = active
  loading.value = true
  preview.value = null
  error.value = ''
  notice.value = ''
  try {
    const data = await previewBusinessBackup(selected, active.signal)
    if (run !== epoch || !same(value) || file.value !== selected) return
    preview.value = data
    notice.value = '备份文件检查通过。本次上传只做预览，不会解压、恢复或替换当前服务。'
  } catch (cause) {
    if (run !== epoch || !same(value)) return
    error.value = msg(cause)
  } finally { if (run === epoch && same(value)) loading.value = false }
}

function prepareRestore() {
  const context = scope()
  if (!context || blocked.value || !file.value || !preview.value) return
  confirmation.value = { file: file.value, preview: preview.value, epoch, context }
}

async function restore() {
  const expected = confirmation.value
  confirmation.value = null
  if (!expected || blocked.value || !same(expected.context) || expected.epoch !== epoch
    || file.value !== expected.file || preview.value !== expected.preview) return
  const run = ++epoch
  const active = new AbortController()
  controller?.abort()
  controller = active
  writing.value = true
  error.value = ''
  notice.value = ''
  restored.value = null
  let submitted: StoredReference | undefined
  const current = () => run === epoch && same(expected.context) && file.value === expected.file && !active.signal.aborted
  try {
    const sha256 = await hashBusinessBackup(expected.file, active.signal)
    // Hashing can outlive this page/session. No identifier is saved and no bytes are sent until this check passes.
    if (!current()) return
    loadReferences()
    if (pending.value || storageError.value) return
    const reference: StoredReference = { ...newRequestRef(), target: 'backups.restore', status: 'unknown' }
    try { saveReference(expected.context.instance, expected.context.subject, reference) }
    catch (cause) { storageError.value = msg(cause); return }
    loadReferences()
    selected.value = reference.request_id
    submitted = reference
    const operation = await restoreBusinessBackup(expected.file, sha256, reference, active.signal)
    if (!current()) return
    updateReference(expected.context.instance, expected.context.subject, reference.request_id, { status: operation.state, operation_id: operation.id })
    if (operation.state === 'succeeded' && isBackupRestoreResult(operation.result, operation.id)) restored.value = operation.result
    notice.value = operation.state === 'succeeded' ? '恢复内容已保存到新的独立目录，尚未启用；当前服务没有被替换。'
      : operation.state === 'failed' ? '恢复失败，请查看操作记录。当前服务没有被替换。' : '恢复已开始，但结果尚未确认。请查看操作记录，不要重复上传或恢复。'
    loadReferences()
  } catch (cause) {
    if (!current()) return
    error.value = msg(cause)
    // Only explicit pre-claim rejections can release the local interlock. A
    // lost response, conflicting identity or failed receipt read is ambiguous.
    if (submitted && cause instanceof ApiError && (
      cause.status === 429 && cause.code === 'backup_preview_busy'
      || cause.status === 403 && cause.code === 'csrf_failed'
      || cause.status === 400 && ['invalid_request', 'invalid_request_id'].includes(cause.code ?? '')
    )) {
      selected.value = null
      try { updateReference(expected.context.instance, expected.context.subject, submitted.request_id, { status: 'rejected' }) }
      catch (storageCause) { storageError.value = msg(storageCause); return }
    }
    loadReferences()
  } finally { if (run === epoch && same(expected.context)) writing.value = false }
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
    if (restored.value) notice.value = '恢复内容已保存到新的独立目录，尚未启用；当前服务没有被替换。'
    loadReferences()
  } catch (cause) { if (current()) error.value = msg(cause) }
  finally { if (current()) recovering.value = false }
}

watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  epoch++
  recoveryEpoch++
  controller?.abort()
  recoveryController?.abort()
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
  confirmation.value = null
  loadReferences()
  if (pending.value) void recover(pending.value.request_id)
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { disposed = true; epoch++; recoveryEpoch++; controller?.abort(); recoveryController?.abort() })
</script>

<template>
  <section class="backup-page" aria-labelledby="backup-title" :aria-busy="loading || writing || recovering">
    <div class="section-heading"><div><h1 v-if="!embedded" id="backup-title" class="heading-6">数据备份</h1><h2 v-else id="backup-title" class="title-2">数据备份</h2><p class="caption-2">先检查备份文件，再恢复到新的独立目录。</p></div></div>
    <div class="backup-warning body-6"><AlertTriangle aria-hidden="true" /><p>创建备份前需要先停止服务，并运行命令 <code>fls-goctl backup create</code>。恢复只会保存到新的独立目录，不会覆盖或启动当前服务。</p></div>
    <ToastStack><p v-if="error || storageError" class="error body-6" role="alert">{{ error || storageError }}</p><p v-if="notice" class="body-6" role="status">{{ notice }}</p><p v-if="writing" role="status" class="body-6">正在检查备份文件并准备恢复，请不要重复操作。</p></ToastStack>
    <form class="backup-form" @submit.prevent="submit">
      <label for="backup-file" class="body-6"><FileArchive aria-hidden="true" />选择 fls-go 备份文件（ZIP，备份包和内容均不超过 64 MB）</label>
      <input id="backup-file" :key="fileInputKey" type="file" accept=".zip,application/zip" :disabled="blocked" @change="choose">
      <p v-if="file" class="caption-2">{{ file.name }} · {{ (file.size / 1024 / 1024).toFixed(1) }} MB</p>
      <button class="button-sm" type="submit" :disabled="blocked || !file"><Upload aria-hidden="true" />{{ loading ? '正在检查备份文件' : '上传并检查' }}</button>
    </form>
    <section v-if="preview" class="preview-card" aria-label="备份检查结果">
      <h2 class="title-3">备份文件检查通过</h2>
      <dl><dt>备份格式</dt><dd>{{ preview.format_version }}</dd><dt>创建时间</dt><dd>{{ new Date(preview.created_at).toLocaleString() }}</dd><dt>数据库格式</dt><dd>{{ preview.schema_version }}</dd><dt>备份内容</dt><dd>{{ preview.total_bytes.toLocaleString() }} 字节</dd><dt>条目数</dt><dd>{{ preview.entry_count }}</dd></dl>
      <p class="caption-2">预览不会显示密钥、内部文件路径或逐项清单，也不代表可以直接启动恢复后的服务。</p>
      <button class="button-sm" type="button" :disabled="blocked" @click="prepareRestore">恢复到新的独立目录</button>
    </section>
    <section v-if="restored" aria-label="恢复结果" class="preview-card">
      <h2 class="title-3">已恢复到新的独立目录</h2>
      <dl><dt>恢复编号</dt><dd class="mono">{{ restored.restore_id }}</dd><dt>保存位置</dt><dd class="mono">&lt;runtimeRoot&gt;.restores/{{ restored.restore_id }}</dd><dt>启用状态</dt><dd>未启用</dd></dl>
      <p class="body-6">恢复内容会保存到服务器上的新目录，不会启动新服务，也不会替换当前服务。保存位置由系统决定。</p>
    </section>
    <section v-if="references.length" aria-label="恢复操作记录">
      <p v-if="pending" class="body-6" role="status">上次恢复结果尚未确认，暂时不能预览或恢复。请查看操作记录，不要重复操作。</p>
      <div v-for="reference in references" :key="reference.request_id" class="restore-reference">
        <span class="mono body-6">{{ reference.request_id }}</span>
        <span v-if="reference.status === 'rejected'" class="caption-2">未受理</span>
        <button v-else type="button" :disabled="writing || recovering || loading" @click="recover(reference.request_id)"><Search aria-hidden="true" />查看恢复状态</button>
      </div>
    </section>
    <OperationPanel v-if="selected && !writing" :request-id="selected" :record-reference="false" />
    <ConfirmDialog v-if="confirmation" title="确认恢复到独立目录" target-label="备份文件" :target="confirmation.file.name" :version="`归档格式 ${confirmation.preview.format_version} / 数据库 ${confirmation.preview.schema_version}`" confirm-label="确认恢复" :disabled="blocked" @cancel="confirmation = null" @confirm="restore">
      <p class="body-6">这份备份会恢复到服务器上的新目录，不会覆盖、启用或启动当前服务。确认后只执行一次；结果未确认时请查看操作记录。</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.backup-page { min-width: 0; }
.backup-warning { display: flex; gap: 10px; align-items: flex-start; padding: 14px; margin: 18px 0; border: 1px solid #e7c66a; border-radius: 8px; background: #fff9e8; }
.backup-warning svg { flex: 0 0 auto; margin-top: 2px; }
.backup-warning p { margin: 0; }
.backup-form { display: grid; justify-items: start; gap: 12px; padding: 18px 0; }
.backup-form label { display: flex; align-items: center; gap: 8px; }
.preview-card { max-width: 700px; padding: 18px; border: 1px solid #dfe2e7; border-radius: 10px; }
.preview-card h2 { margin: 0 0 14px; }
.preview-card dl { display: grid; grid-template-columns: minmax(120px, 1fr) minmax(0, 2fr); gap: 8px 16px; }
.preview-card dt { color: #60646c; }
.preview-card dd { margin: 0; overflow-wrap: anywhere; }
.restore-reference { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; margin: 12px 0; overflow-wrap: anywhere; }
@media (max-width: 500px) { .preview-card dl { grid-template-columns: 1fr; gap: 2px; } .preview-card dd { margin-bottom: 8px; } }
</style>
