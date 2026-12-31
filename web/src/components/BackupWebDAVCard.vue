<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { CloudUpload, DownloadCloud, RefreshCw, Trash2, Upload } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import {
  backupContentCategories, backupContentLabels, backupContentHints, type BackupStorageItem,
} from '../backups'
import {
  deleteWebDAVFile, getWebDAVConfig, listWebDAVFiles, pushWebDAVBackup, restoreWebDAVBackup,
  saveWebDAVConfig, testWebDAVConnection, type WebDAVConfig, type WebDAVConfigInput, type WebDAVFile,
} from '../webdav-backups'
import { getBackupRestoreByRequest } from '../backups'
import { fetchHealth } from '../health'
import { listReferences, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from './ConfirmDialog.vue'
import ModalCard from './ModalCard.vue'
import ToastStack from './ToastStack.vue'

const props = defineProps<{ backups: BackupStorageItem[]; locked?: boolean }>()
const emit = defineEmits<{ restored: [] }>()
const session = useSessionStore()

const config = ref<WebDAVConfig | null>(null)
const loadError = ref('')
const actionError = ref('')
const notice = ref('')
const form = ref({ endpoint: '', directory: '', username: '', password: '', clearPassword: false, enabled: true })
const editing = ref(false)
const saving = ref(false)
const testing = ref(false)
const pushing = ref(false)
const files = ref<WebDAVFile[] | null>(null)
const loadingFiles = ref(false)
const listError = ref('')
const deleteTarget = ref<WebDAVFile | null>(null)
const deleting = ref(false)
const pushOpen = ref(false)
const pushChecked = ref<Record<string, boolean>>({})
const pushChoice = ref('__new__')

// 从 WebDAV 恢复的状态与本地恢复完全一致：持久记录原请求，服务重启后查原回执确认生效。
const restoreName = ref('')
const restoreChecked = ref<Record<string, boolean>>({})
const restoring = ref(false)
const restarting = ref(false)
const restoreTarget = ref<WebDAVFile | null>(null)
const reference = ref<StoredReference | null>(null)
const pending = computed(() => reference.value !== null && !['succeeded', 'failed', 'cancelled', 'partial', 'rejected'].includes(reference.value.status ?? 'unknown'))
const busy = computed(() => props.locked || saving.value || testing.value || pushing.value || deleting.value || restoring.value || restarting.value)
const selectedContents = computed(() => backupContentCategories.filter(c => pushChecked.value[c]))
const restoreContents = computed(() => backupContentCategories.filter(c => restoreChecked.value[c]))

function message(cause: unknown): string {
  if (cause instanceof ApiError) {
    switch (cause.code) {
      case 'stale_revision': return 'WebDAV 配置已在别处修改，请刷新后再保存。'
      case 'webdav_auth_failed': return 'WebDAV 用户名或密码不正确（或服务器拒绝了访问权限）。'
      case 'webdav_unreachable': return '无法连接 WebDAV 服务器，请检查地址、网络或代理设置。'
      case 'webdav_not_found': case 'not_found': return 'WebDAV 上找不到该文件或目录。'
      case 'webdav_unsupported': return 'WebDAV 服务器不支持该操作。'
      case 'invalid_request': return cause.message && cause.message !== 'Invalid backup request' ? cause.message : 'WebDAV 地址或参数无效。'
      case 'restore_in_progress': return '已有恢复正在等待重启生效，请稍后再试。'
      case 'backup_preview_busy': return '另一个备份/恢复操作正在执行，请稍后再试。'
      case 'cleanup_disabled': return cause.message
    }
    return cause.message
  }
  return '无法完成 WebDAV 操作，请稍后重试。'
}

function scope() { return session.instanceId && session.session ? { instance: session.instanceId, session: session.session, subject: session.session.subject } : null }

function applyForm(cfg: WebDAVConfig) {
  form.value = { endpoint: cfg.endpoint, directory: cfg.directory, username: cfg.username, password: '', clearPassword: false, enabled: cfg.enabled }
}

function inputPayload(): WebDAVConfigInput {
  const current = config.value
  return {
    endpoint: form.value.endpoint.trim(),
    directory: form.value.directory.trim(),
    username: form.value.username.trim(),
    password: form.value.password === '' ? null : form.value.password,
    clear_password: form.value.clearPassword,
    enabled: form.value.enabled,
    revision: current?.revision ?? 0,
  }
}

function readReference() {
  const value = scope()
  reference.value = null
  if (!value || !session.authenticated) return
  const list = listReferences(value.instance, value.subject).filter(item => item.target === 'backups.restore')
  if (list.length) reference.value = list[0] ?? null
}

async function loadConfig() {
  if (!session.authenticated) return
  loadError.value = ''
  try {
    const cfg = await getWebDAVConfig()
    if (!editing.value) applyForm(cfg)
    config.value = cfg
  } catch (cause) { loadError.value = message(cause) }
}

function openEdit() { applyForm(config.value ?? { endpoint: '', directory: '', username: '', password_set: false, enabled: true, revision: 0, updated_at: '', last_test: null }); editing.value = true }
function closeEdit() { if (!saving.value) { form.value.password = ''; editing.value = false } }

async function saveConfig() {
  if (saving.value) return
  actionError.value = ''; notice.value = ''
  saving.value = true
  try {
    const saved = await saveWebDAVConfig(inputPayload(), newRequestRef())
    config.value = saved
    applyForm(saved)
    editing.value = false
    form.value.password = ''
    notice.value = 'WebDAV 配置已保存。'
  } catch (cause) { actionError.value = message(cause) }
  finally { saving.value = false }
}

async function runTest() {
  if (testing.value || saving.value) return
  actionError.value = ''; notice.value = ''
  testing.value = true
  try {
    // 未展开编辑且已保存过配置时，测试当前已存配置；有未保存改动则先测表单内容。
    const cfg = config.value
    const dirty = !cfg || form.value.endpoint.trim() !== cfg.endpoint || form.value.directory.trim() !== cfg.directory
      || form.value.username.trim() !== cfg.username || form.value.password !== '' || form.value.clearPassword
    const result = await testWebDAVConnection(dirty ? inputPayload() : null, newRequestRef())
    if (result.ok) {
      notice.value = result.message || `连接成功（${result.latency_ms} ms），读写检查通过。`
      await loadConfig()
    } else {
      actionError.value = result.message || '连接测试未通过。'
      await loadConfig()
    }
  } catch (cause) { actionError.value = message(cause) }
  finally { testing.value = false }
}

async function refreshFiles() {
  loadingFiles.value = true
  listError.value = ''
  try { files.value = await listWebDAVFiles() }
  catch (cause) { listError.value = message(cause); files.value = null }
  finally { loadingFiles.value = false }
}

function openPush() {
  pushChecked.value = Object.fromEntries(backupContentCategories.map(c => [c, true]))
  pushChoice.value = '__new__'
  pushOpen.value = true
}

async function submitPush() {
  if (pushing.value) return
  actionError.value = ''; notice.value = ''
  pushing.value = true
  try {
    const result = pushChoice.value === '__new__'
      ? await pushWebDAVBackup({ create: true, contents: selectedContents.value }, newRequestRef())
      : await pushWebDAVBackup({ name: pushChoice.value }, newRequestRef())
    pushOpen.value = false
    notice.value = `已上传到 WebDAV：${result.file.name}`
    emit('restored')
    void refreshFiles()
  } catch (cause) { actionError.value = message(cause) }
  finally { pushing.value = false }
}

async function removeRemote() {
  const item = deleteTarget.value
  if (!item || deleting.value) return
  deleting.value = true
  actionError.value = ''
  try {
    await deleteWebDAVFile(item.name, newRequestRef())
    deleteTarget.value = null
    notice.value = `已删除远端备份 ${item.name}（本地备份不受影响）。`
    await refreshFiles()
  } catch (cause) { actionError.value = message(cause) }
  finally { deleting.value = false }
}

function prepareRestore(item: WebDAVFile) {
  restoreName.value = item.name
  restoreChecked.value = Object.fromEntries(backupContentCategories.map(c => [c, true]))
  restoreTarget.value = item
  actionError.value = ''
}

function closeRestore() { if (!restoring.value) restoreTarget.value = null }

const sleep = (ms: number) => new Promise(resolve => setTimeout(resolve, ms))
async function awaitActivation(requestId: string, instance: string, subject: string, beforeInstance: string) {
  restarting.value = true
  notice.value = '备份已下载并校验，服务正在自动重启并应用恢复…'
  const signal = new AbortController().signal
  try {
    const deadline = Date.now() + 120000
    while (!session.authenticated || Date.now() < deadline) {
      await sleep(1200)
      try {
        const health = await fetchHealth(signal)
        if (health.instance_id === beforeInstance) continue
        for (let attempt = 0; attempt < 10; attempt++) {
          const operation = await getBackupRestoreByRequest(requestId, signal)
          updateReference(instance, subject, requestId, { status: operation.state, operation_id: operation.id })
          if (operation.state === 'succeeded') {
            notice.value = 'WebDAV 备份已恢复并生效。'
            emit('restored')
            readReference()
            return
          }
          if (operation.state === 'failed') {
            actionError.value = '恢复应用失败，原有数据已保留；请查看操作记录。'
            readReference()
            return
          }
          await sleep(1000)
        }
        notice.value = '服务已重启并加载恢复数据。'
        readReference()
        return
      } catch { /* 重启窗口内连接失败属正常 */ }
    }
    notice.value = '恢复已提交，服务仍在重启，请稍后刷新页面查看。'
  } finally { restarting.value = false }
}

async function submitRestore() {
  const item = restoreTarget.value
  const contents = restoreContents.value
  const context = scope()
  if (!item || !contents.length || !context || restoring.value) return
  restoreTarget.value = null
  restoring.value = true
  actionError.value = ''
  notice.value = ''
  const localRef: StoredReference = { ...newRequestRef(), target: 'backups.restore', status: 'unknown' }
  saveReference(context.instance, context.subject, localRef)
  reference.value = localRef
  let submitted = false
  try {
    const operation = await restoreWebDAVBackup(item.name, contents, localRef)
    submitted = true
    updateReference(context.instance, context.subject, localRef.request_id, { status: operation.state, operation_id: operation.id })
    reference.value = { ...localRef, status: operation.state, operation_id: operation.id }
    if (operation.code === 'restore_restart' || operation.state === 'running') {
      await awaitActivation(localRef.request_id, context.instance, context.subject, context.instance)
    } else if (operation.state === 'succeeded') {
      notice.value = 'WebDAV 备份已恢复并生效。'
      emit('restored')
    } else {
      actionError.value = '恢复未完成，请查看操作记录。'
    }
    void loadConfig()
  } catch (cause) {
    actionError.value = message(cause)
    if (!submitted && cause instanceof ApiError && (cause.status === 400 || cause.status === 403 || cause.status === 429)) {
      updateReference(context.instance, context.subject, localRef.request_id, { status: 'rejected' })
      reference.value = { ...localRef, status: 'rejected' }
    }
  } finally { restoring.value = false }
}

watch(() => session.authenticated, authed => {
  files.value = null
  editing.value = false
  restoreTarget.value = null
  if (authed) { readReference(); void loadConfig() }
}, { immediate: true })
onBeforeUnmount(() => { form.value.password = ''; restoreTarget.value = null })
</script>

<template>
  <section class="webdav-section" aria-labelledby="webdav-title">
    <div class="webdav-heading">
      <div><h2 id="webdav-title" class="title-3">WebDAV 远程备份</h2><p class="caption-2">把本地备份上传到 WebDAV 网盘长期保存，或直接从网盘下载恢复；本地最多保留最近几份不受影响。</p></div>
      <div class="webdav-toolbar">
        <button class="button-sm" type="button" :disabled="busy || loadingFiles" aria-label="刷新远端备份列表" @click="refreshFiles"><RefreshCw :size="15" aria-hidden="true" />{{ loadingFiles ? '加载中' : '查看远端列表' }}</button>
        <button class="button-sm" type="button" :disabled="busy" @click="openEdit">设置 WebDAV</button>
      </div>
    </div>
    <ToastStack><p v-if="actionError || loadError" class="error body-6" role="alert">{{ actionError || loadError }}</p><p v-if="notice" class="body-6 webdav-notice" role="status">{{ notice }}</p><p v-if="testing || restoring" class="body-6" role="status">{{ testing ? '正在连接 WebDAV 并做读写测试…' : '正在下载备份并准备恢复…' }}</p></ToastStack>
    <div v-if="config && config.endpoint" class="webdav-status body-6">
      <span class="mono">{{ config.endpoint }}{{ config.directory ? '/' + config.directory : '' }}</span>
      <span>{{ config.username || '匿名' }} · {{ config.password_set ? '密码已保存' : '未设密码' }}</span>
      <span v-if="config.last_test" :class="config.last_test.ok ? 'test-ok' : 'test-fail'">{{ config.last_test.ok ? '上次测试通过' : '上次测试失败：' + config.last_test.message }}</span>
    </div>
    <p v-else class="caption-2">尚未配置 WebDAV。支持坚果云、Nextcloud、自建 WebDAV 等标准 http/https 服务；填完保存后点「测试连接」检查读写。</p>

    <div class="webdav-actions">
      <button class="button-sm" type="button" :disabled="busy || !config?.endpoint" @click="openPush"><CloudUpload :size="15" aria-hidden="true" />备份到 WebDAV</button>
      <button class="button-sm" type="button" :disabled="busy || !config?.endpoint || testing" @click="runTest">{{ testing ? '测试中' : '测试连接' }}</button>
    </div>

    <p v-if="pending && reference" class="body-6" role="status">上一次恢复结果尚未最终确认，可在下方「恢复操作记录」查看状态。</p>

    <p v-if="listError" class="error body-6" role="alert">{{ listError }}</p>
    <div v-if="files !== null" class="webdav-remote">
      <h3 class="title-3">远端文件 <span class="caption-2">{{ files.length }} 个</span></h3>
      <p v-if="!files.length" class="caption-2">远端目录下没有备份文件。</p>
      <ul v-else class="webdav-list" aria-label="WebDAV 远端备份">
        <li v-for="item in files" :key="item.name" class="webdav-item">
          <div class="webdav-info">
            <strong class="body-5 mono">{{ item.name }}</strong>
            <span class="caption-2">{{ (item.size / 1024 / 1024).toFixed(1) }} MB{{ item.modified_at ? ' · ' + new Date(item.modified_at).toLocaleString() : '' }}</span>
          </div>
          <div class="webdav-item-actions">
            <button class="button-sm" type="button" :disabled="busy || !item.name.endsWith('.zip')" :aria-label="`从 WebDAV 恢复 ${item.name}`" @click="prepareRestore(item)"><DownloadCloud :size="15" aria-hidden="true" />恢复</button>
            <button class="icon-button webdav-del" type="button" :disabled="busy" :aria-label="`删除远端文件 ${item.name}`" title="只删除远端文件" @click="deleteTarget = item"><Trash2 :size="15" aria-hidden="true" /></button>
          </div>
        </li>
      </ul>
    </div>

    <ModalCard v-if="editing" title="设置 WebDAV 连接" label="设置 WebDAV 连接" wide :close-disabled="saving" @close="closeEdit">
      <form class="webdav-form" @submit.prevent="saveConfig">
        <div class="field"><label for="webdav-endpoint">WebDAV 地址</label><input id="webdav-endpoint" v-model="form.endpoint" type="text" placeholder="https://dav.example.com/dav" maxlength="2048" autocomplete="off" required /><p class="caption-2">填 http:// 或 https:// 开头的完整 WebDAV 服务地址，不要带用户名密码或查询参数。</p></div>
        <div class="field"><label for="webdav-directory">备份目录</label><input id="webdav-directory" v-model="form.directory" type="text" placeholder="fls-backups（留空表示根目录）" maxlength="1024" autocomplete="off" /><p class="caption-2">相对于上面的地址，不存在会自动创建；不能用 .. 跳转目录。</p></div>
        <div class="webdav-form-row">
          <div class="field"><label for="webdav-username">用户名</label><input id="webdav-username" v-model="form.username" type="text" autocomplete="off" maxlength="200" /></div>
          <div class="field"><label for="webdav-password">密码{{ config?.password_set ? '（留空保持不变）' : '' }}</label><input id="webdav-password" v-model="form.password" type="password" autocomplete="new-password" :placeholder="config?.password_set ? '已保存，留空不改' : '应用密码或密码'" :disabled="form.clearPassword" /><p v-if="config?.password_set" class="caption-2"><label class="webdav-inline"><input v-model="form.clearPassword" type="checkbox" />清除已保存密码</label></p></div>
        </div>
        <label class="webdav-inline body-6"><input v-model="form.enabled" type="checkbox" />启用 WebDAV 备份</label>
        <div class="webdav-dialog-actions">
          <button class="button-sm" type="button" :disabled="saving || testing" @click="runTest">{{ testing ? '测试中' : '测试连接' }}</button>
          <button class="button-sm" type="button" :disabled="saving" @click="closeEdit">取消</button>
          <button class="button-sm primary-action" type="submit" :disabled="saving || !form.endpoint.trim()">{{ saving ? '保存中' : '保存' }}</button>
        </div>
      </form>
    </ModalCard>

    <ModalCard v-if="pushOpen" title="备份到 WebDAV" label="备份到 WebDAV" :close-disabled="pushing" @close="!pushing && (pushOpen = false)">
      <div class="webdav-form">
        <p class="caption-2">本地会同时保留一份副本。上传成功后可在远端列表查看或从其它面板拉取恢复。</p>
        <div class="field">
          <label for="webdav-push-source">备份来源</label>
          <select id="webdav-push-source" v-model="pushChoice" :disabled="pushing">
            <option value="__new__">新建一份完整备份并上传</option>
            <option v-for="item in props.backups" :key="item.name" :value="item.name">上传本地已有备份：{{ new Date(item.created_at).toLocaleString() }}（{{ item.name }}）</option>
          </select>
        </div>
        <template v-if="pushChoice === '__new__'">
          <p class="body-6">选择备份内容</p>
          <label v-for="category in backupContentCategories" :key="category" class="webdav-choice">
            <input type="checkbox" :checked="pushChecked[category]" :disabled="pushing" @change="pushChecked[category] = ($event.target as HTMLInputElement).checked" />
            <span><strong>{{ backupContentLabels[category] }}</strong><span class="caption-2">{{ backupContentHints[category] }}</span></span>
          </label>
        </template>
        <div class="webdav-dialog-actions">
          <button class="button-sm" type="button" :disabled="pushing" @click="pushOpen = false">取消</button>
          <button class="button-sm primary-action" type="button" :disabled="pushing || pushChoice === '__new__' && !selectedContents.length" @click="submitPush"><Upload :size="15" aria-hidden="true" />{{ pushing ? '正在上传' : '开始上传' }}</button>
        </div>
      </div>
    </ModalCard>

    <ModalCard v-if="restoreTarget" title="从 WebDAV 恢复" label="从 WebDAV 恢复" :close-disabled="restoring" @close="closeRestore">
      <div class="webdav-form">
        <p class="body-6 mono">{{ restoreTarget.name }}</p>
        <p class="caption-2">归档会从 WebDAV 下载到本机并校验完整性；确认后服务自动重启并替换所选内容（旧版本备份自动迁移升级）。恢复期间不要重复操作。</p>
        <label v-for="category in backupContentCategories" :key="category" class="webdav-choice">
          <input type="checkbox" :checked="restoreChecked[category]" :disabled="restoring" @change="restoreChecked[category] = ($event.target as HTMLInputElement).checked" />
          <span><strong>{{ backupContentLabels[category] }}</strong><span class="caption-2">{{ backupContentHints[category] }}</span></span>
        </label>
        <div class="webdav-dialog-actions">
          <button class="button-sm" type="button" :disabled="restoring" @click="closeRestore">取消</button>
          <button class="button-sm primary-action" type="button" :disabled="restoring || !restoreContents.length" @click="submitRestore"><DownloadCloud :size="15" aria-hidden="true" />确定恢复</button>
        </div>
      </div>
    </ModalCard>

    <ConfirmDialog v-if="deleteTarget" title="删除 WebDAV 远端备份" target-label="远端文件" :target="deleteTarget.name" :version="deleteTarget.modified_at || String(deleteTarget.size)" confirm-label="删除远端文件" :disabled="deleting" @cancel="deleteTarget = null" @confirm="removeRemote">
      <p class="body-6">只会删除 WebDAV 上的这一个文件，不会删除本机备份或其它远端文件。</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.webdav-section { margin-top: 18px; padding: 18px; border: 1px solid var(--line); border-radius: 12px; background: var(--surface); box-shadow: 0 8px 22px rgba(61, 70, 115, .045); min-width: 0; overflow-wrap: anywhere; }
.webdav-heading { display: flex; flex-wrap: wrap; align-items: flex-start; justify-content: space-between; gap: 10px 16px; }
.webdav-heading h2 { margin: 0 0 6px; }
.webdav-heading p { margin: 0; }
.webdav-toolbar, .webdav-actions { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
.webdav-actions { margin-top: 14px; }
.webdav-status { display: flex; flex-wrap: wrap; gap: 6px 18px; margin-top: 12px; padding: 10px 12px; border: 1px solid var(--line); border-radius: 8px; background: #fafbfe; }
.webdav-status span { min-width: 0; overflow-wrap: anywhere; }
.test-ok { color: #047857; font-weight: 600; }
.test-fail { color: #a0263b; }
.webdav-notice { color: #056451; }
.error { color: #a0263b; }
.webdav-remote { margin-top: 16px; }
.webdav-remote h3 { margin: 0 0 10px; }
.webdav-list { list-style: none; padding: 0; margin: 0; display: grid; gap: 8px; }
.webdav-item { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px; padding: 12px; border: 1px solid var(--line); border-radius: 10px; background: #fbfcff; }
.webdav-info { display: grid; gap: 2px; min-width: 0; flex: 1 1 200px; }
.webdav-info strong { overflow-wrap: anywhere; }
.webdav-item-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.webdav-del { color: #b92f4a; }
.webdav-form { display: grid; gap: 14px; min-width: 0; }
.webdav-form-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 12px; }
.webdav-inline { display: inline-flex; align-items: center; gap: 8px; cursor: pointer; }
.webdav-choice { display: flex; align-items: flex-start; gap: 10px; padding: 8px 0; border-top: 1px solid #f1f3f6; cursor: pointer; }
.webdav-choice input { margin-top: 3px; }
.webdav-choice span { display: grid; gap: 2px; min-width: 0; }
.webdav-dialog-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; padding-top: 10px; border-top: 1px solid var(--line); }
.primary-action { background: var(--primary); border-color: var(--primary); color: #fff; }
@media (max-width: 560px) { .webdav-form-row { grid-template-columns: minmax(0, 1fr); } }
</style>
