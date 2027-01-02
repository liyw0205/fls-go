<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { CloudUpload, DownloadCloud, RefreshCw, Trash2, Upload } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import { locale, msg } from '../i18n'
import {
  backupContentCategories, backupContentLabels, backupContentHints, type BackupStorageItem,
} from '../backups'
import {
  deleteWebDAVFile, getWebDAVConfig, listWebDAVFiles, pushWebDAVBackup, restoreWebDAVBackup,
  saveWebDAVConfig, testWebDAVConnection, type WebDAVConfig, type WebDAVConfigInput, type WebDAVFile,
  getWebDAVSchedule, saveWebDAVSchedule, type WebDAVSchedule, type WebDAVScheduleInput,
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
const schedule = ref<WebDAVSchedule | null>(null)
const draft = ref<WebDAVScheduleInput>({ enabled: false, daily_at: '03:00', keep_count: 7, revision: 0 })
const scheduleLoading = ref(false)
const scheduleSaving = ref(false)
const scheduleError = ref('')
const scheduleDirty = computed(() => schedule.value && (draft.value.enabled !== schedule.value.enabled
  || draft.value.daily_at !== schedule.value.daily_at || draft.value.keep_count !== schedule.value.keep_count))
const result = computed(() => schedule.value?.last_result)
const scheduleScope = new AbortController()

function showSchedule(saved: WebDAVSchedule) {
  schedule.value = saved
  draft.value = { enabled: saved.enabled, daily_at: saved.daily_at, keep_count: saved.keep_count, revision: saved.revision }
}

async function loadSchedule() {
  if (scheduleLoading.value || scheduleSaving.value) return
  scheduleLoading.value = true
  scheduleError.value = ''
  try { showSchedule(await getWebDAVSchedule(scheduleScope.signal)) }
  catch { scheduleError.value = '计划加载失败，请刷新重试。' }
  finally { scheduleLoading.value = false }
}

async function saveSchedule() {
  if (!scheduleDirty.value || scheduleSaving.value || scheduleLoading.value) return
  scheduleError.value = ''; notice.value = ''
  scheduleSaving.value = true
  try {
    showSchedule(await saveWebDAVSchedule(draft.value, newRequestRef(), scheduleScope.signal))
    notice.value = '自动备份计划已保存。'
  } catch (cause) { scheduleError.value = message(cause) }
  finally { scheduleSaving.value = false }
}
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
      case 'invalid_request': return 'WebDAV 地址或参数无效。'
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
    if (cfg.endpoint && !schedule.value) void loadSchedule()
  } catch (cause) { loadError.value = message(cause) }
}

function openEdit() {
  applyForm(config.value ?? { endpoint: '', directory: '', username: '', password_set: false, enabled: true, revision: 0, updated_at: '', last_test: null })
  if (!config.value?.endpoint) form.value.enabled = true
  editing.value = true
}
function closeEdit() { if (!saving.value) { form.value.password = ''; editing.value = false } }

async function saveConfig() {
  if (saving.value) return
  actionError.value = ''; notice.value = ''
  saving.value = true
  try {
    const saved = await saveWebDAVConfig(inputPayload(), newRequestRef())
    config.value = saved
    applyForm(saved)
    files.value = null
    if (!schedule.value) void loadSchedule()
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
      notice.value = result.message || '连接测试成功，探针读写正常'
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
    notice.value = msg('已上传到 WebDAV：{name}', { name: result.file.name })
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
    notice.value = msg('已删除远端备份 {name}（本地备份不受影响）。', { name: item.name })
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
    while (session.authenticated && Date.now() < deadline) {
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
        notice.value = '恢复未完成，请查看操作记录。'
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
    void loadSchedule()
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
  schedule.value = null
  if (authed) { readReference(); void loadConfig() }
}, { immediate: true })
onBeforeUnmount(() => { scheduleScope.abort(); form.value.password = ''; restoreTarget.value = null })
</script>

<template>
  <section class="webdav-section" aria-labelledby="webdav-title">
    <div class="webdav-heading">
      <div><h2 id="webdav-title" class="title-3">{{ msg('WebDAV 远程备份') }}</h2><p class="caption-2">{{ msg('将备份上传到 WebDAV，或从远端文件恢复数据。') }}</p></div>
      <div class="webdav-toolbar">
        <button class="button-sm" type="button" :disabled="busy || loadingFiles" :aria-label="msg('刷新远端备份列表')" @click="refreshFiles"><RefreshCw :size="15" aria-hidden="true" />{{ msg(loadingFiles ? '加载中' : '查看远端列表') }}</button>
        <button class="button-sm" type="button" :disabled="busy" @click="openEdit">{{ msg('设置 WebDAV') }}</button>
      </div>
    </div>
    <ToastStack><p v-if="actionError || loadError" class="error body-6" role="alert">{{ msg(actionError || loadError) }}</p><p v-if="notice" class="body-6 webdav-notice" role="status">{{ msg(notice) }}</p><p v-if="testing || restoring" class="body-6" role="status">{{ msg(testing ? '正在连接 WebDAV 并做读写测试…' : '正在下载备份并准备恢复…') }}</p></ToastStack>
    <div v-if="config && config.endpoint" class="webdav-status body-6">
      <span class="mono">{{ config.endpoint }}{{ config.directory ? '/' + config.directory : '' }}</span>
      <span>{{ config.username || msg('匿名') }} · {{ msg(config.password_set ? '密码已保存' : '未设密码') }}</span>
      <span v-if="config.last_test" :class="config.last_test.ok ? 'test-ok' : 'test-fail'">{{ config.last_test.ok ? msg('上次测试通过') : msg('上次测试失败：{reason}', { reason: msg(config.last_test.message) }) }}</span>
    </div>
    <p v-else class="caption-2">{{ msg('尚未配置 WebDAV。保存连接后，点击「测试连接」检查读写权限。') }}</p>

    <div class="webdav-actions">
      <button class="button-sm" type="button" :disabled="busy || !config?.endpoint" @click="openPush"><CloudUpload :size="15" aria-hidden="true" />{{ msg('备份到 WebDAV') }}</button>
      <button class="button-sm" type="button" :disabled="busy || !config?.endpoint || testing" @click="runTest">{{ msg(testing ? '测试中' : '测试连接') }}</button>
    </div>

    <form v-if="config?.endpoint" class="webdav-schedule" :aria-label="msg('自动备份')" @submit.prevent="saveSchedule">
      <div class="webdav-toolbar">
        <label class="webdav-inline body-5"><input v-model="draft.enabled" type="checkbox" :disabled="!schedule || scheduleSaving || scheduleLoading || !config.enabled && !draft.enabled" />{{ msg('自动备份') }}</label>
        <button type="button" class="button-sm" :disabled="scheduleLoading || scheduleSaving" @click="loadSchedule"><RefreshCw :size="15" aria-hidden="true" />{{ msg(scheduleLoading ? '加载中' : '刷新计划') }}</button>
      </div>
      <p v-if="!config.enabled" class="body-6">{{ msg('WebDAV 连接已关闭，自动备份暂停。') }}</p>
      <template v-if="schedule">
        <div class="schedule-inputs">
          <div class="field"><label for="webdav-time">{{ msg('每日时间（面板 {timezone}）', { timezone: schedule.timezone }) }}</label><input id="webdav-time" v-model="draft.daily_at" type="time" required :disabled="scheduleSaving || scheduleLoading" /></div>
          <div class="field"><label for="webdav-keep">{{ msg('保留份数') }}</label><input id="webdav-keep" v-model.number="draft.keep_count" type="number" inputmode="numeric" min="1" step="1" required :disabled="scheduleSaving || scheduleLoading" /></div>
          <button type="submit" class="button-sm primary-action" :disabled="!scheduleDirty || busy || scheduleLoading || scheduleSaving || !draft.daily_at || !Number.isSafeInteger(draft.keep_count) || draft.keep_count < 1">{{ msg(scheduleSaving ? '保存中' : '保存计划') }}</button>
        </div>
        <p class="caption-2">{{ msg('每天上传完整备份，包含实例密钥。核验成功后只清理本计划的旧备份。失败时通知已启用的普通渠道。') }}</p>
        <p v-if="result" class="body-6" role="status"><strong>{{ msg('最近一次') }}</strong> {{ new Date(result.at).toLocaleString(locale) }} <span :class="result.ok ? 'test-ok' : result.code === 'queued' ? '' : 'test-fail'">{{ msg(result.message) }}</span> <span class="mono">{{ result.name }}</span></p>
        <p v-else class="caption-2">{{ msg('尚未执行自动备份。') }}</p>
      </template>
      <p v-if="scheduleError" role="alert" class="error body-6">{{ msg(scheduleError) }}</p>
    </form>
    <p v-if="pending && reference" class="body-6" role="status">{{ msg('上一次恢复结果尚未最终确认，可在下方「恢复操作记录」查看状态。') }}</p>

    <p v-if="listError" class="error body-6" role="alert">{{ msg(listError) }}</p>
    <div v-if="files !== null" class="webdav-remote">
      <h3 class="title-3">{{ msg('远端文件') }} <span class="caption-2">({{ files.length }})</span></h3>
      <p v-if="!files.length" class="caption-2">{{ msg('远端目录下没有备份文件。') }}</p>
      <ul v-else class="webdav-list" :aria-label="msg('WebDAV 远端备份')">
        <li v-for="item in files" :key="item.name" class="webdav-item">
          <div class="webdav-info">
            <strong class="body-5 mono">{{ item.name }}</strong>
            <span class="caption-2">{{ (item.size / 1024 / 1024).toFixed(1) }} MB{{ item.modified_at ? ' · ' + new Date(item.modified_at).toLocaleString(locale) : '' }}</span>
          </div>
          <div class="webdav-item-actions">
            <button class="button-sm" type="button" :disabled="busy || !item.name.endsWith('.zip')" :aria-label="msg('从 WebDAV 恢复 {name}', { name: item.name })" @click="prepareRestore(item)"><DownloadCloud :size="15" aria-hidden="true" />{{ msg('恢复') }}</button>
            <button class="icon-button webdav-del" type="button" :disabled="busy" :aria-label="msg('删除远端文件 {name}', { name: item.name })" :title="msg('只删除远端文件')" @click="deleteTarget = item"><Trash2 :size="15" aria-hidden="true" /></button>
          </div>
        </li>
      </ul>
    </div>

    <ModalCard v-if="editing" :title="msg('设置 WebDAV 连接')" :label="msg('设置 WebDAV 连接')" wide :close-disabled="saving" @close="closeEdit">
      <form class="webdav-form" @submit.prevent="saveConfig">
        <div class="field"><label for="webdav-endpoint">{{ msg('WebDAV 地址') }}</label><input id="webdav-endpoint" v-model="form.endpoint" type="text" placeholder="https://dav.example.com/dav" maxlength="2048" autocomplete="off" required /><p class="caption-2">{{ msg('填 http:// 或 https:// 开头的完整 WebDAV 服务地址，不要带用户名密码或查询参数。') }}</p></div>
        <div class="field"><label for="webdav-directory">{{ msg('备份目录') }}</label><input id="webdav-directory" v-model="form.directory" type="text" :placeholder="msg('fls-backups（留空表示根目录）')" maxlength="1024" autocomplete="off" /><p class="caption-2">{{ msg('相对于上面的地址，不存在会自动创建；不能用 .. 跳转目录。') }}</p></div>
        <div class="webdav-form-row">
          <div class="field"><label for="webdav-username">{{ msg('用户名') }}</label><input id="webdav-username" v-model="form.username" type="text" autocomplete="off" maxlength="200" /></div>
          <div class="field"><label for="webdav-password">{{ msg(config?.password_set ? '密码（留空保持不变）' : '密码') }}</label><input id="webdav-password" v-model="form.password" type="password" autocomplete="new-password" :placeholder="msg(config?.password_set ? '已保存，留空不改' : '应用密码或密码')" :disabled="form.clearPassword" /><p v-if="config?.password_set" class="caption-2"><label class="webdav-inline"><input v-model="form.clearPassword" type="checkbox" />{{ msg('清除已保存密码') }}</label></p></div>
        </div>
        <label class="webdav-inline body-6"><input v-model="form.enabled" type="checkbox" />{{ msg('启用 WebDAV 备份') }}</label>
        <div class="webdav-dialog-actions">
          <button class="button-sm" type="button" :disabled="saving || testing" @click="runTest">{{ msg(testing ? '测试中' : '测试连接') }}</button>
          <button class="button-sm" type="button" :disabled="saving" @click="closeEdit">{{ msg('取消') }}</button>
          <button class="button-sm primary-action" type="submit" :disabled="saving || !form.endpoint.trim()">{{ msg(saving ? '保存中' : '保存') }}</button>
        </div>
      </form>
    </ModalCard>

    <ModalCard v-if="pushOpen" :title="msg('备份到 WebDAV')" :label="msg('备份到 WebDAV')" :close-disabled="pushing" @close="!pushing && (pushOpen = false)">
      <div class="webdav-form">
        <p class="caption-2">{{ msg('本地会同时保留一份副本。上传成功后可在远端列表查看或从其它面板拉取恢复。') }}</p>
        <div class="field">
          <label for="webdav-push-source">{{ msg('备份来源') }}</label>
          <select id="webdav-push-source" v-model="pushChoice" :disabled="pushing">
            <option value="__new__">{{ msg('新建一份完整备份并上传') }}</option>
            <option v-for="item in props.backups" :key="item.name" :value="item.name">{{ msg('上传本地已有备份：{date}（{name}）', { date: new Date(item.created_at).toLocaleString(locale), name: item.name }) }}</option>
          </select>
        </div>
        <template v-if="pushChoice === '__new__'">
          <p class="body-6">{{ msg('选择备份内容') }}</p>
          <label v-for="category in backupContentCategories" :key="category" class="webdav-choice">
            <input type="checkbox" :checked="pushChecked[category]" :disabled="pushing" @change="pushChecked[category] = ($event.target as HTMLInputElement).checked" />
            <span><strong>{{ msg(backupContentLabels[category]) }}</strong><span class="caption-2">{{ msg(backupContentHints[category]) }}</span></span>
          </label>
        </template>
        <div class="webdav-dialog-actions">
          <button class="button-sm" type="button" :disabled="pushing" @click="pushOpen = false">{{ msg('取消') }}</button>
          <button class="button-sm primary-action" type="button" :disabled="pushing || pushChoice === '__new__' && !selectedContents.length" @click="submitPush"><Upload :size="15" aria-hidden="true" />{{ msg(pushing ? '正在上传' : '开始上传') }}</button>
        </div>
      </div>
    </ModalCard>

    <ModalCard v-if="restoreTarget" :title="msg('从 WebDAV 恢复')" :label="msg('从 WebDAV 恢复')" :close-disabled="restoring" @close="closeRestore">
      <div class="webdav-form">
        <p class="body-6 mono">{{ restoreTarget.name }}</p>
        <p class="caption-2">{{ msg('归档会从 WebDAV 下载到本机并校验完整性；确认后服务自动重启并替换所选内容（旧版本备份自动迁移升级）。恢复期间不要重复操作。') }}</p>
        <label v-for="category in backupContentCategories" :key="category" class="webdav-choice">
          <input type="checkbox" :checked="restoreChecked[category]" :disabled="restoring" @change="restoreChecked[category] = ($event.target as HTMLInputElement).checked" />
          <span><strong>{{ msg(backupContentLabels[category]) }}</strong><span class="caption-2">{{ msg(backupContentHints[category]) }}</span></span>
        </label>
        <div class="webdav-dialog-actions">
          <button class="button-sm" type="button" :disabled="restoring" @click="closeRestore">{{ msg('取消') }}</button>
          <button class="button-sm primary-action" type="button" :disabled="restoring || !restoreContents.length" @click="submitRestore"><DownloadCloud :size="15" aria-hidden="true" />{{ msg('确定恢复') }}</button>
        </div>
      </div>
    </ModalCard>

    <ConfirmDialog v-if="deleteTarget" :title="msg('删除 WebDAV 远端备份')" :target-label="msg('远端文件')" :target="deleteTarget.name" :version="deleteTarget.modified_at || String(deleteTarget.size)" :confirm-label="msg('删除远端文件')" :disabled="deleting" @cancel="deleteTarget = null" @confirm="removeRemote">
      <p class="body-6">{{ msg('只会删除 WebDAV 上的这一个文件，不会删除本机备份或其它远端文件。') }}</p>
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
.webdav-schedule { display: grid; gap: 10px; margin-top: 16px; padding-top: 14px; border-top: 1px solid var(--line); min-width: 0; }
.webdav-schedule p { margin: 0; max-width: 72ch; color: var(--ink); }
.webdav-schedule .error { color: #a0263b; }
.webdav-schedule .webdav-toolbar { justify-content: space-between; }
.webdav-schedule .webdav-inline { min-height: 36px; font-weight: 600; }
.schedule-inputs { display: flex; align-items: end; gap: 10px; flex-wrap: wrap; }
.schedule-inputs .field { flex: 1 1 140px; min-width: 0; max-width: 230px; }
.schedule-inputs input { min-width: 0; width: 100%; font-variant-numeric: tabular-nums; }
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
