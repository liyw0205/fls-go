<script setup lang="ts">
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Download, KeyRound, Layers, Pencil, Plus, Power, RefreshCw, Save, Trash2, Upload, UserPlus } from '@lucide/vue'
import { locale, msg } from '../i18n'
import { ApiError, newRequestRef } from '../api'
import {
  batchEnvironment, environmentExportUrl, importEnvironment, listEnvironment, listEnvironmentGroups, previewEnvironment,
  recordEnvironmentExport, validEnvironmentKey, validEnvironmentValue, writeAccount, writeEnvironment, type ImportInput,
  writeEnvironmentGroup, type EnvironmentGroup, type EnvironmentVariable, type ImportResult, type ExportResult,
} from '../environment'
import { listReferences, ReferenceError, saveReference, updateReference, type StoredReference } from '../references'
import { useSessionStore } from '../session'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OperationPanel from '../components/OperationPanel.vue'
import ToastStack from '../components/ToastStack.vue'
import SearchDialog from '../components/SearchDialog.vue'
import ModalCard from '../components/ModalCard.vue'

const props = defineProps<{ embedded?: boolean }>()
const session = useSessionStore()
const items = ref<EnvironmentVariable[] | null>(null)
const groups = ref<EnvironmentGroup[]>([])
const query = ref('')
const groupFilter = ref('')
const loading = ref(false)
const uiSpin = useOperationSpin(loading)
const writing = ref(false)
const error = ref('')
const storageError = ref('')
const notice = ref('')
const mode = ref<'create' | 'update' | null>(null)
const editing = ref<EnvironmentVariable | null>(null)
const deleting = ref<EnvironmentVariable | null>(null)
const key = ref('')
const secret = ref('')
const clearValue = ref(false)
const addingAccount = ref(false)
const position = ref(0)
const enabled = ref(true)
const exportAccounts = ref(false)
const jsonImport = computed(() => importText.value.trimStart().startsWith('['))
const groupID = ref<string | null>(null)
const groupDialog = ref<'create' | 'update' | null>(null)
const editingGroup = ref<EnvironmentGroup | null>(null)
const groupName = ref('')
const groupPrefix = ref('')
const groupRemark = ref('')
const deletingGroup = ref<EnvironmentGroup | null>(null)
const importOpen = ref(false)
const importText = ref('')
const importConflict = ref<'skip' | 'overwrite'>('skip')
const importGroup = ref('')
const preview = ref<ImportResult | null>(null)
const previewing = ref(false)
let previewController: AbortController | null = null
const importError = ref('')
const selected = ref<string[]>([])
const batchAction = ref<'move' | 'delete' | null>(null)
const destination = ref('')
const downloading = ref(false)
const exportOpen = ref(false)
const exportIncludeValues = ref(true)
const exportGroup = ref('')
const exportResult = ref<ExportResult | null>(null)
const pending = ref<StoredReference | null>(null)
const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])
const blocked = computed(() => writing.value || loading.value || !session.authenticated || Boolean(storageError.value)
  || Boolean(pending.value && unresolved.has(pending.value.status ?? 'unknown')))
const groupMap = computed(() => new Map(groups.value.map(group => [group.id, group.name])))
const filtered = computed(() => items.value?.filter(item =>
  (!groupFilter.value || (groupFilter.value === 'none' ? !item.group_id : item.group_id === groupFilter.value))
  && item.key.toLowerCase().includes(query.value.trim().toLowerCase())) ?? [])
function rowName(item: Pick<EnvironmentVariable, 'key' | 'slot'>) {
  return item.slot ? `${item.key} · ${msg('账号 {slot}', { slot: item.slot })}` : item.key
}
// Task selection is 1-based within the enabled rows of the full key, even under a group filter.
const taskNumbers = computed(() => {
  const byID = new Map<string, number>()
  let key = '', number = 0
  for (const row of items.value ?? []) {
    if (key !== row.key) { key = row.key; number = 0 }
    if (row.id && row.enabled) byID.set(row.id, ++number)
  }
  return byID
})
const selectable = computed(() => filtered.value.flatMap(item => item.id ? [{ id: item.id, revision: item.revision, key: rowName(item) }] : []))
const selection = computed(() => {
  const ids = new Set(selected.value)
  return selectable.value.filter(item => ids.has(item.id))
})
watch([query, groupFilter, items], () => { selected.value = []; batchAction.value = null }, { flush: 'sync' })
watch([exportIncludeValues, exportGroup, exportAccounts], () => { exportResult.value = null; error.value = ''; notice.value = '' }, { flush: 'sync' })
function invalidatePreview() {
  previewController?.abort()
  previewController = null
  preview.value = null
  previewing.value = false
  importError.value = ''
}
watch([importText, importGroup, importConflict], invalidatePreview, { flush: 'sync' })
function closeImport() {
  invalidatePreview()
  importOpen.value = false
  importText.value = ''; importGroup.value = ''; importConflict.value = 'skip'
}
const dateFormatter = computed(() => new Intl.DateTimeFormat(locale.value, { dateStyle: 'medium', timeStyle: 'medium', hour12: false }))
const formatDate = (value: string) => dateFormatter.value.format(new Date(value))
const scope = () => session.instanceId && session.session ? { instance: session.instanceId, session: session.session } : null
let controller: AbortController | null = null
let generation = 0
let writeGeneration = 0
let disposed = false
const same = (value: NonNullable<ReturnType<typeof scope>>) => !disposed && session.authenticated && session.instanceId === value.instance && session.session === value.session
function message(cause: unknown) {
  if (cause instanceof ApiError && cause.code === 'variable_exists') return '变量已存在，请刷新后重新填写。'
  if (cause instanceof ApiError && cause.code === 'stale_revision') return '内容已更新，请刷新后重试。'
  if (cause instanceof ApiError && cause.code === 'group_exists') return '分组名称已存在，请换一个名称。'
  if (cause instanceof ApiError || cause instanceof ReferenceError) return cause.message
  return '无法完成环境变量操作，请查看操作记录。'
}
function syncReference() {
  const value = scope()
  if (!value) { pending.value = null; return }
  try {
    const refs = listReferences(value.instance, value.session.subject).filter(item => item.target?.startsWith('environment.'))
    pending.value = refs.filter(item => unresolved.has(item.status ?? 'unknown')).at(-1) ?? refs.find(item => item.request_id === pending.value?.request_id) ?? null
    storageError.value = ''
  } catch (cause) { storageError.value = message(cause) }
}
function stopRead() { generation++; controller?.abort(); loading.value = false }
async function load() {
  stopRead()
  const value = scope()
  if (!value || !session.authenticated) return
  const epoch = generation
  const active = new AbortController()
  controller = active
  loading.value = true
  error.value = ''
  items.value = null
  try {
    const found = await Promise.all([listEnvironment(active.signal, true), listEnvironmentGroups(active.signal)])
    if (epoch === generation && !active.signal.aborted && same(value)) {
      items.value = found[0].items
      groups.value = found[1].items
      if (groupFilter.value && groupFilter.value !== 'none' && !groups.value.some(group => group.id === groupFilter.value)) groupFilter.value = ''
      if (groupFilter.value === 'none' && !groups.value.length) groupFilter.value = ''
    }
  } catch (cause) { if (epoch === generation && !active.signal.aborted && same(value)) error.value = message(cause) }
  finally { if (epoch === generation && same(value)) loading.value = false }
}
function clearEditor() { mode.value = null; editing.value = null; key.value = ''; secret.value = ''; clearValue.value = false; groupID.value = null; addingAccount.value = false }
function cancel() { if (!writing.value) clearEditor() }
function begin(item: EnvironmentVariable | null, add = false) {
  syncReference()
  if (blocked.value) return
  clearEditor()
  addingAccount.value = add
  editing.value = item && !add ? { ...item } : null
  position.value = add ? Math.max(0, ...items.value?.filter(row => row.key === item?.key).map(row => row.position ?? 0) ?? []) + 1 : item?.position ?? 0
  enabled.value = add || item?.enabled !== false
  key.value = item?.key ?? ''
  groupID.value = item?.group_id ?? null
  mode.value = item && !add ? 'update' : 'create'
  error.value = ''; notice.value = ''
}
function openGroupDialog(action: 'create' | 'update', item: EnvironmentGroup | null) {
  syncReference()
  if (blocked.value) return
  editingGroup.value = item
  groupName.value = item?.name ?? ''
  groupPrefix.value = item?.prefix ?? ''
  groupRemark.value = item?.remark ?? ''
  groupDialog.value = action
  error.value = ''; notice.value = ''
}
function closeGroupDialog() { if (!writing.value) { groupDialog.value = null; editingGroup.value = null } }
async function runBatch(target: string, work: (reference: StoredReference) => Promise<unknown>, success: (value: unknown) => string, onStale?: () => void) {
  syncReference()
  const value = scope()
  if (!value || blocked.value) return
  const reference: StoredReference = { ...newRequestRef(), target, status: 'unknown' }
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { storageError.value = message(cause); return }
  const epoch = ++writeGeneration
  pending.value = reference
  writing.value = true
  error.value = ''; notice.value = ''
  try {
    const receipt = await work(reference)
    if (epoch !== writeGeneration || !same(value)) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: 'succeeded' })
    pending.value = { ...reference, status: 'succeeded' }
    notice.value = success(receipt)
    await load()
  } catch (cause) {
    if (epoch !== writeGeneration || !same(value)) return
    error.value = message(cause)
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try { updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' }); pending.value = { ...reference, status: 'rejected' } }
      catch (storageCause) { storageError.value = message(storageCause) }
      if (cause.code === 'stale_revision' || cause.code === 'variable_exists' || cause.code === 'group_exists' || cause.kind === 'not_found') onStale?.()
    }
  } finally { if (epoch === writeGeneration && same(value)) writing.value = false }
}
async function toggleAccount(item: EnvironmentVariable) {
  if (!item.id) return
  await runBatch('environment.account.update', ref => writeAccount(item.id, { revision: item.revision, enabled: !item.enabled }, ref),
    () => item.enabled ? '账号已停用' : '账号已启用')
}
async function submit(action: 'create' | 'update' | 'delete') {
  syncReference()
  const value = scope()
  if (!value || blocked.value || action !== 'delete' && !mode.value) return
  const target = action === 'delete' ? deleting.value : editing.value
  const variableKey = action === 'create' ? key.value : target?.key ?? ''
  if (action === 'delete' && target?.id && target.slot) {
    const row = { id: target.id, revision: target.revision }
    deleting.value = null
    await runBatch('environment.batch.delete', ref => batchEnvironment({ action: 'delete', items: [row] }, ref), () => '变量已删除')
    return
  }
  if (addingAccount.value || (action === 'update' && target?.id && target.slot !== undefined)) {
    if (!validEnvironmentValue(secret.value)) { error.value = '填写内容有误，请检查后重试。'; return }
    const body = { revision: target?.revision ?? 0, position: position.value, enabled: enabled.value, group_id: groupID.value ?? '',
      ...(addingAccount.value ? { key: variableKey } : {}),
      ...(addingAccount.value || secret.value || clearValue.value ? { value: secret.value } : {}) }
    secret.value = ''
    await runBatch(addingAccount.value ? 'environment.account.create' : 'environment.account.update', ref => writeAccount(target?.id, body, ref),
      () => { clearEditor(); return '账号已保存' }, clearEditor)
    return
  }
  if (action === 'update' && !secret.value && !clearValue.value) {
    if (target?.id && target.group_id !== groupID.value) {
      const row = { id: target.id, revision: target.revision }
      await runBatch('environment.batch.move', reference => batchEnvironment({ action: 'move', items: [row], group_id: groupID.value }, reference),
        () => { clearEditor(); return '分组已修改，变量值已保留' }, clearEditor)
    } else error.value = '请输入新值，或勾选清空变量值。'
    return
  }
  if (!validEnvironmentKey(variableKey) || action !== 'delete' && !validEnvironmentValue(secret.value)) {
    error.value = '变量名需以字母或下划线开头，只能包含字母、数字、下划线，最多 200 个字符；值不能包含空字符，且不超过 16 KB。'; return
  }
  const reference: StoredReference = { ...newRequestRef(), target: `environment.${action}`, status: 'unknown' }
  try { saveReference(value.instance, value.session.subject, reference) }
  catch (cause) { secret.value = ''; storageError.value = message(cause); return }
  const epoch = ++writeGeneration
  pending.value = reference
  writing.value = true
  error.value = ''; notice.value = ''; deleting.value = null
  const request = writeEnvironment(action, variableKey, target?.revision ?? 0, secret.value, reference, groups.value.length ? groupID.value : undefined)
  secret.value = ''
  try {
    const receipt = await request
    if (epoch !== writeGeneration || !same(value)) return
    updateReference(value.instance, value.session.subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    pending.value = { ...reference, status: receipt.state, operation_id: receipt.id }
    clearEditor()
    notice.value = action === 'delete' ? '变量已删除' : '变量已保存'
    await load()
  } catch (cause) {
    if (epoch !== writeGeneration || !same(value)) return
    error.value = message(cause)
    if (cause instanceof ApiError && cause.kind !== 'unknown' && cause.kind !== 'busy' && cause.kind !== 'unauthenticated') {
      try { updateReference(value.instance, value.session.subject, reference.request_id, { status: 'rejected' }); pending.value = { ...reference, status: 'rejected' } }
      catch (storageCause) { storageError.value = message(storageCause) }
      if (cause.code === 'stale_revision' || cause.code === 'variable_exists' || cause.kind === 'not_found') clearEditor()
    }
  } finally { if (epoch === writeGeneration && same(value)) writing.value = false }
}
async function submitGroup(action: 'create' | 'update' | 'delete') {
  const target = action === 'delete' ? deletingGroup.value : editingGroup.value
  if (action === 'delete' && !target) return
  if (action !== 'delete') {
    const name = groupName.value.trim()
    if (!name || name.length > 200) { error.value = '分组名称需为 1 到 200 个字符。'; return }
  }
  const id = target?.id ?? ''
  const expected = target?.revision ?? 0
  await runBatch(`environment.group.${action}`, reference =>
    writeEnvironmentGroup(action, id, expected, { name: groupName.value.trim(), prefix: groupPrefix.value.trim(), remark: groupRemark.value.trim() }, reference),
  () => {
    const label = action === 'delete' ? '分组已删除，组内变量已保留' : action === 'create' ? '分组已创建' : '分组已更新'
    groupDialog.value = null; editingGroup.value = null; deletingGroup.value = null
    return label
  }, () => { if (action !== 'delete') { groupDialog.value = null; editingGroup.value = null } else deletingGroup.value = null })
}
async function submitImport() {
  if (previewing.value || writing.value) return
  if (!importText.value.trim()) { importError.value = '请粘贴或输入 .env 内容。'; return }
  const input: ImportInput = { conflict: importConflict.value, group_id: importGroup.value || undefined }
  if (jsonImport.value) {
    try {
      const entries: unknown = JSON.parse(importText.value)
      if (!Array.isArray(entries) || !entries.length || entries.some(item => typeof item?.key !== 'string' || typeof item?.value !== 'string')) throw new Error()
      input.items = entries
    } catch { importError.value = '请检查账号 JSON 数组，每项需有变量名和字符串值。'; return }
  } else input.text = importText.value
  if (!preview.value) {
    const controller = new AbortController()
    previewController = controller
    previewing.value = true; importError.value = ''
    try {
      const result = await previewEnvironment(input, controller.signal)
      if (controller.signal.aborted) return
      if (result.error_code) {
        const where = msg(jsonImport.value ? '第 {line} 项' : '第 {line} 行', { line: result.error_line ?? 1 })
        importError.value = `${where}${locale.value === 'zh-CN' ? '：' : ': '}${msg(result.error_code === 'duplicate_key' ? '同一份内容里变量名重复，请保留一项。' : '请检查变量名、等号、引号和变量值。')}`
      } else preview.value = result
    } catch (cause) { if (!controller.signal.aborted) importError.value = message(cause) }
    finally { if (!controller.signal.aborted) previewing.value = false }
    return
  }
  const preview_hash = preview.value.preview_hash
  await runBatch('environment.import', reference => importEnvironment({ ...input, preview_hash }, reference), result => {
    const summary = result as ImportResult
    closeImport()
    return msg('导入完成：新增 {created}，更新 {updated}，跳过 {skipped}', { created: summary.created, updated: summary.updated, skipped: summary.skipped })
  }, invalidatePreview)
  if (importOpen.value && error.value) {
    if (blocked.value) closeImport()
    else importError.value = error.value
  }
}
async function submitSelection(action: 'move' | 'delete') {
  const entries = selection.value.map(({ id, revision }) => ({ id, revision }))
  if (!entries.length) return
  const group = action === 'move' ? { group_id: destination.value || null } : {}
  await runBatch(`environment.batch.${action}`, reference => batchEnvironment({ action, items: entries, ...group }, reference), () => {
    batchAction.value = null
    return msg(action === 'move' ? '已为 {count} 个变量修改分组' : '已删除 {count} 个变量', { count: entries.length })
  }, () => { batchAction.value = null; selected.value = [] })
  if (error.value) batchAction.value = null
}
async function submitExport() {
  await runBatch('environment.export', reference => recordEnvironmentExport({
    group_id: exportGroup.value || undefined, include_values: exportIncludeValues.value, accounts: exportAccounts.value || undefined,
  }, reference), result => {
    exportResult.value = result as ExportResult
    return msg('已记录导出 {count} 项，请下载文件', { count: exportResult.value.count })
  })
}
async function downloadExport() {
  const record = exportResult.value
  if (!record || downloading.value) return
  downloading.value = true
  try {
    const response = await fetch(`/api/v1/${environmentExportUrl(record)}`, { credentials: 'same-origin', cache: 'no-store', redirect: 'error' })
    if (!response.ok || !response.headers.get('content-type')?.startsWith(record.accounts ? 'application/json' : 'text/plain')) throw new Error()
    const blob = await response.blob()
    if (disposed || !exportOpen.value || record !== exportResult.value) return
    const link = document.createElement('a')
    link.href = URL.createObjectURL(blob)
    link.download = record.accounts ? (record.include_values ? 'environment-accounts.json' : 'environment-accounts.example.json')
      : record.include_values ? 'environment.env' : 'environment.env.example'
    link.click()
    setTimeout(() => URL.revokeObjectURL(link.href), 1000)
  } catch {
    if (record === exportResult.value) { error.value = '下载失败或变量已更新，请重新生成导出记录。'; exportResult.value = null }
  } finally { downloading.value = false }
}
async function refresh() { if (writing.value) return; syncReference(); clearEditor(); deleting.value = null; await load() }
watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  stopRead(); writeGeneration++; writing.value = false; clearEditor(); deleting.value = null; items.value = null; groups.value = []; pending.value = null
  query.value = ''; groupFilter.value = ''; error.value = ''; notice.value = ''; storageError.value = ''
  groupDialog.value = null; editingGroup.value = null; deletingGroup.value = null
  closeImport(); exportOpen.value = false; exportResult.value = null; exportGroup.value = ''; exportIncludeValues.value = true; exportAccounts.value = false
  syncReference()
  if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') syncReference() }
window.addEventListener('pageshow', foreground)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; stopRead(); writeGeneration++; clearEditor(); closeImport(); window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="environment-page" aria-labelledby="environment-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <h1 v-if="!props.embedded" id="environment-title" class="heading-6">{{ msg('全局环境变量') }}</h1><h2 v-else id="environment-title" class="title-2">{{ msg('全局环境变量') }}</h2>
      <div class="heading-toolbar heading-actions">
        <SearchDialog :label="msg('搜索变量名')" :model-value="query" :placeholder="msg('输入变量名关键字')" :icon-aria-label="msg('打开变量搜索')" @update:model-value="query = $event" @submit="() => {}" />
        <button type="button" class="icon-button" :title="msg('批量导入')" :aria-label="msg('批量导入')" :disabled="writing || loading" @click="importOpen = true; importText = ''; error = ''"><Upload :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('批量导入') }}</span></button>
        <button type="button" class="icon-button" :title="msg('导出环境变量')" :aria-label="msg('导出环境变量')" :disabled="blocked" @click="exportOpen = true; exportResult = null; error = ''"><Download :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('导出环境变量') }}</span></button>
        <button type="button" class="icon-button" :title="msg('管理分组')" :aria-label="msg('管理分组')" :disabled="blocked" @click="openGroupDialog('create', null)"><Layers :size="18" aria-hidden="true" /><span class="sr-only">{{ msg('管理分组') }}</span></button>
        <button type="button" class="icon-button" :title="msg('新建变量')" :aria-label="msg('新建变量')" :disabled="blocked || (items?.length ?? 0) >= 2000" @click="begin(null)"><Plus :size="20" aria-hidden="true" /><span class="sr-only">{{ msg('新建变量') }}</span></button>
        <button type="button" class="icon-button" :title="msg('刷新环境变量')" :aria-label="msg('刷新环境变量')" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <div class="list-meta-bar"><span>{{ msg('全局环境变量') }}</span><span>{{ items?.length ?? 0 }} / 2000</span></div>
    <p class="body-6">{{ msg('任务启动时会读取已启用的账号。勾选后可修改分组，无需重新输入值。') }}</p>
    <div v-if="groups.length" class="group-filters" role="group" :aria-label="msg('按分组筛选')">
      <button type="button" :class="{ active: !groupFilter }" @click="groupFilter = ''">{{ msg('全部分组') }}</button>
      <button v-for="group in groups" :key="group.id" type="button" :class="{ active: groupFilter === group.id }" @click="groupFilter = group.id">{{ group.name }}</button>
      <button type="button" :class="{ active: groupFilter === 'none' }" @click="groupFilter = 'none'">{{ msg('未分组') }}</button>
    </div>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p><p v-if="notice" class="body-6" role="status">{{ msg(notice) }}</p></ToastStack>

    <div v-if="pending && !writing && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      {{ msg('上次变量操作结果尚未确认，请不要重复操作') }}
      <OperationPanel compact :request-id="pending.request_id" @reference-change="syncReference" />
    </div>

    <p v-if="storageError" class="error body-6" role="alert">{{ msg(storageError) }}</p>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">{{ msg('刷新操作记录') }}</button>
    <ModalCard v-if="mode" :title="msg(addingAccount ? '新增账号' : mode === 'create' ? '新建变量' : '修改变量值')" :close-label="msg('取消变量编辑')" :close-disabled="writing" @close="cancel">
      <form class="environment-editor-modal" @submit.prevent="submit(mode!)">
      <fieldset :disabled="blocked">
        <div class="field"><label for="environment-key">{{ msg('变量名') }}</label><input id="environment-key" v-model="key" required maxlength="200" autocomplete="off" autocapitalize="off" spellcheck="false" :readonly="addingAccount || mode === 'update'" /></div>
        <div class="field"><label for="environment-value">{{ msg(mode === 'create' ? '值' : '新值') }}</label><textarea id="environment-value" v-model="secret" rows="4" autocomplete="off" autocapitalize="off" spellcheck="false" :disabled="clearValue" :placeholder="mode === 'update' && editing?.id ? msg('留空保留原值') : ''"></textarea></div>
        <template v-if="addingAccount || editing?.slot !== undefined">
          <div class="field"><label for="account-position">{{ msg('账号顺序') }}</label><input id="account-position" v-model.number="position" type="number" min="0" max="2147483647" required /><p class="body-6">{{ msg('数字越小越靠前，顺序相同时按账号编号排列。') }}</p></div>
          <label class="clear-value body-6"><input v-model="enabled" type="checkbox" />{{ msg('已启用') }}</label>
        </template>
        <label v-if="mode === 'update'" class="clear-value body-6"><input v-model="clearValue" type="checkbox" @change="secret = ''" />{{ msg('清空变量值') }}</label>
        <p v-if="error" role="alert" class="body-6 error">{{ msg(error) }}</p>
        <div v-if="groups.length" class="field"><label for="environment-group">{{ msg('所属分组') }}</label>
          <select id="environment-group" v-model="groupID">
            <option :value="null">{{ msg('未分组') }}</option>
            <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option>
          </select>
        </div>
        <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Save aria-hidden="true" />{{ msg(writing ? '正在保存' : '保存变量') }}</button><button type="button" class="button-sm" :disabled="writing" @click="cancel">{{ msg('取消') }}</button></div>
      </fieldset>
    </form>
    </ModalCard>
    <ModalCard v-if="groupDialog" :title="msg(groupDialog === 'create' ? '环境变量分组' : '编辑分组')" :close-label="msg('关闭分组弹窗')" :close-disabled="writing" @close="closeGroupDialog">
      <div class="group-manager">
        <ul v-if="groups.length" class="group-list">
          <li v-for="group in groups" :key="group.id">
            <div><strong>{{ group.name }}</strong><span v-if="group.prefix" class="body-6"> · {{ group.prefix }}</span><span v-if="group.remark" class="body-6"> · {{ group.remark }}</span></div>
            <div class="variable-actions">
              <button type="button" class="icon-button" :aria-label="msg('编辑分组 {name}', { name: group.name })" :disabled="blocked" @click="openGroupDialog('update', group)"><Pencil aria-hidden="true" /></button>
              <button type="button" class="icon-button" :aria-label="msg('删除分组 {name}', { name: group.name })" :disabled="blocked" @click="deletingGroup = group"><Trash2 aria-hidden="true" /></button>
            </div>
          </li>
        </ul>
        <p v-else class="body-6">{{ msg('暂无分组。') }}</p>
        <form class="environment-editor-modal" @submit.prevent="submitGroup(groupDialog)">
          <fieldset :disabled="blocked">
            <div class="field"><label for="group-name">{{ msg('分组名称') }}</label><input id="group-name" v-model="groupName" required maxlength="200" /></div>
            <div class="field"><label for="group-prefix">{{ msg('前缀（可选）') }}</label><input id="group-prefix" v-model="groupPrefix" maxlength="200" /></div>
            <div class="field"><label for="group-remark">{{ msg('备注（可选）') }}</label><input id="group-remark" v-model="groupRemark" maxlength="2000" /></div>
            <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Save aria-hidden="true" />{{ msg(writing ? '正在保存' : groupDialog === 'create' ? '新建分组' : '保存分组') }}</button><button type="button" class="button-sm" :disabled="writing" @click="closeGroupDialog">{{ msg('取消') }}</button></div>
          </fieldset>
        </form>
      </div>
    </ModalCard>
    <ModalCard v-if="importOpen" :title="msg('批量导入环境变量')" :close-label="msg('关闭导入弹窗')" :close-disabled="writing" @close="closeImport">
      <form class="environment-editor-modal" @submit.prevent="submitImport">
        <fieldset :disabled="writing">
          <div class="field"><label for="import-text">{{ msg('.env 文本或账号 JSON 数组') }}</label><textarea id="import-text" v-model="importText" :rows="preview ? 3 : 6" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="KEY=value"></textarea></div>
          <div class="field"><label for="import-conflict">{{ msg('同名变量') }}</label>
            <select id="import-conflict" v-model="importConflict"><option value="skip">{{ msg('跳过已有变量') }}</option><option value="overwrite">{{ msg('覆盖已有变量') }}</option></select>
          </div>
          <div v-if="groups.length" class="field"><label for="import-group">{{ msg('导入到分组') }}</label>
            <select id="import-group" v-model="importGroup"><option value="">{{ msg('不指定分组') }}</option><option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option></select>
          </div>
          <p v-if="importError" role="alert" class="body-6 error">{{ msg(importError) }}</p>
          <template v-if="preview">
            <p role="status" class="body-6">{{ msg('新增 {created}，覆盖 {updated}，跳过 {skipped}', { created: preview.created, updated: preview.updated, skipped: preview.skipped }) }}</p>
            <ul class="preview-list body-6" :aria-label="msg('导入预览')" tabindex="0">
              <li v-for="item in preview.items" :key="item.line">
                <span>{{ msg(jsonImport ? '第 {line} 项' : '第 {line} 行', { line: item.line ?? 1 }) }}</span><code>{{ rowName(item) }}</code>
                <span>{{ msg(item.conflict ? '同名冲突，' : '') }}{{ msg(item.state === 'skipped' ? '跳过' : item.state === 'updated' ? '覆盖' : '新增') }}</span>
              </li>
            </ul>
            <p v-if="blocked && !writing" class="body-6" role="status">{{ msg('请先确认上次操作的结果，再导入变量。') }}</p>
          </template>
          <div class="env-editor-actions"><button type="submit" class="button-sm primary-button" :disabled="previewing || (!!preview && blocked)"><Upload aria-hidden="true" />{{ msg(writing ? '正在导入' : previewing ? '正在预览' : preview ? '确认导入' : '预览导入') }}</button><button type="button" class="button-sm" :disabled="writing" @click="closeImport">{{ msg('取消') }}</button></div>
        </fieldset>
      </form>
    </ModalCard>
    <ModalCard v-if="exportOpen" :title="msg('导出环境变量')" :close-label="msg('关闭导出弹窗')" :close-disabled="writing" @close="exportOpen = false; exportResult = null">
      <form class="environment-editor-modal" @submit.prevent="submitExport">
        <fieldset :disabled="blocked || downloading">
          <div class="field"><label for="export-format">{{ msg('导出格式') }}</label>
            <select id="export-format" v-model="exportAccounts"><option :value="false">{{ msg('默认账号（.env）') }}</option><option :value="true">{{ msg('全部账号（JSON）') }}</option></select>
          </div>
          <div class="field"><label for="export-group">{{ msg('导出范围') }}</label>
            <select id="export-group" v-model="exportGroup"><option value="">{{ msg('全部分组') }}</option><option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option></select>
          </div>
          <div class="field"><label for="export-values">{{ msg('导出内容') }}</label>
            <select id="export-values" v-model="exportIncludeValues"><option :value="true">{{ msg('包含变量值（敏感）') }}</option><option :value="false">{{ msg('仅导出模板（不含值）') }}</option></select>
          </div>
          <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Download aria-hidden="true" />{{ msg(writing ? '正在准备' : '生成导出记录') }}</button><button type="button" class="button-sm" :disabled="writing" @click="exportOpen = false">{{ msg('取消') }}</button></div>
        </fieldset>
      </form>
      <p v-if="exportResult" class="body-6" role="status">{{ msg('已记录 {count} 项，操作回执不含明文值。', { count: exportResult.count }) }}</p>
      <p v-if="error" role="alert" class="body-6 error">{{ msg(error) }}</p>
      <button v-if="exportResult" type="button" class="button-sm primary-button" :disabled="writing || downloading" @click="downloadExport">{{ msg(downloading ? '正在下载' : exportResult.accounts ? '下载 JSON 文件' : '下载 .env 文件') }}</button>
    </ModalCard>
    <div v-if="selectable.length" class="selection-bar body-6">
      <label><input type="checkbox" :checked="selection.length === selectable.length" :indeterminate="selection.length > 0 && selection.length < selectable.length" :disabled="blocked" @change="selected = ($event.target as HTMLInputElement).checked ? selectable.map(row => row.id) : []" />{{ msg('全选当前列表') }}</label>
      <template v-if="selection.length">
        <span role="status">{{ msg('已选 {count} 个', { count: selection.length }) }}</span>
        <button type="button" class="button-sm" :disabled="blocked" @click="destination = ''; batchAction = 'move'">{{ msg('批量改组') }}</button>
        <button type="button" class="button-sm" :disabled="blocked" @click="batchAction = 'delete'">{{ msg('批量删除') }}</button>
      </template>
    </div>
    <ModalCard v-if="batchAction === 'move'" :title="msg('批量改组')" :close-label="msg('取消改组')" :close-disabled="writing" @close="batchAction = null">
      <form class="environment-editor-modal" @submit.prevent="submitSelection('move')">
        <p class="body-6">{{ msg('修改 {count} 个变量的分组，保留当前值。', { count: selection.length }) }}</p>
        <div class="field"><label for="batch-group">{{ msg('目标分组') }}</label>
          <select id="batch-group" v-model="destination" :disabled="blocked"><option value="">{{ msg('未分组') }}</option><option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option></select>
        </div>
        <div class="env-editor-actions"><button type="submit" class="button-sm primary-button" :disabled="blocked">{{ msg('确认改组') }}</button><button type="button" class="button-sm" :disabled="writing" @click="batchAction = null">{{ msg('取消') }}</button></div>
      </form>
    </ModalCard>
    <ConfirmDialog v-if="batchAction === 'delete'" :title="msg('批量删除环境变量')" :target="msg('{count} 个变量', { count: selection.length })" :target-label="msg('已选择')" version="" :confirm-label="msg('确认删除')" :disabled="blocked" @cancel="batchAction = null" @confirm="submitSelection('delete')">
      <p class="body-6">{{ msg('删除后，任务将无法再读取这些变量。') }}</p>
      <ul class="delete-list mono"><li v-for="row in selection" :key="row.id">{{ row.key }}</li></ul>
    </ConfirmDialog>
    <p v-if="loading" class="body-6" role="status">{{ msg('正在加载环境变量') }}</p>
    <ul v-if="items" class="environment-list">
      <li v-for="item in filtered" :key="item.id ?? item.key">
        <label v-if="item.id" class="row-select"><input v-model="selected" type="checkbox" :value="item.id" :aria-label="msg('选择变量 {name}', { name: rowName(item) })" :disabled="blocked" /></label>
        <div class="variable-info"><h2 class="title-3 mono">{{ rowName(item) }}</h2>
          <p v-if="item.slot !== undefined" class="body-6"><span v-if="!item.slot">{{ msg('默认账号') }} · </span>{{ msg('顺序 {position}', { position: item.position ?? 0 }) }} · {{ msg(item.enabled ? '已启用' : '已停用') }}<span v-if="item.id && item.enabled"> · {{ msg('任务序号 {number}', { number: taskNumbers.get(item.id) ?? '' }) }}</span></p>
          <p class="body-6"><KeyRound :size="14" aria-hidden="true" />{{ msg('已设置') }} · <span v-if="item.group_id">{{ groupMap.get(item.group_id) ?? msg('已删除分组') }} · </span><time :datetime="item.updated_at">{{ formatDate(item.updated_at) }}</time></p>
        </div>
        <div class="variable-actions">
          <template v-if="item.id && item.slot !== undefined">
            <button type="button" class="icon-button" :title="msg('为 {name} 新增账号', { name: rowName(item) })" :aria-label="msg('为 {name} 新增账号', { name: rowName(item) })" :disabled="blocked || items.length >= 2000" @click="begin(item, true)"><UserPlus aria-hidden="true" /></button>
            <button type="button" class="icon-button" :title="msg(item.enabled ? '停用 {name}' : '启用 {name}', { name: rowName(item) })" :aria-label="msg(item.enabled ? '停用 {name}' : '启用 {name}', { name: rowName(item) })" :disabled="blocked" @click="toggleAccount(item)"><Power aria-hidden="true" /></button>
          </template>
          <button type="button" class="icon-button" :title="msg('替换 {name} 的值', { name: rowName(item) })" :aria-label="msg('替换 {name} 的值', { name: rowName(item) })" :disabled="blocked" @click="begin(item)"><Pencil aria-hidden="true" /></button>
          <button type="button" class="icon-button" :title="msg('删除 {name}', { name: rowName(item) })" :aria-label="msg('删除 {name}', { name: rowName(item) })" :disabled="blocked" @click="deleting = { ...item }"><Trash2 aria-hidden="true" /></button>
        </div>
      </li>
    </ul>
    <p v-if="items && !mode && !filtered.length" class="body-6">{{ msg(query || groupFilter ? '没有符合条件的环境变量' : '暂无全局环境变量') }}</p>
    <ConfirmDialog v-if="deleting" :title="msg('删除环境变量')" :target="rowName(deleting)" :target-label="msg('变量')" :version="String(deleting.revision)" :confirm-label="msg('确认删除')" :disabled="blocked" @cancel="deleting = null" @confirm="submit('delete')" />
    <ConfirmDialog v-if="deletingGroup" :title="msg('删除环境变量分组')" :target="deletingGroup.name" :target-label="msg('分组')" :version="String(deletingGroup.revision)" :confirm-label="msg('确认删除')" :disabled="blocked" @cancel="deletingGroup = null" @confirm="submitGroup('delete')">
      <p class="body-6">{{ msg('分组将被删除，组内变量会保留并变为未分组。') }}</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.environment-page { min-width: 0; }
.variable-actions, .selection-bar, .selection-bar label, .row-select { display: flex; align-items: center; gap: 8px; }
.selection-bar, .env-editor-actions, .heading-actions { flex-wrap: wrap; }
.selection-bar label, .row-select, .clear-value { min-height: 40px; cursor: pointer; }
.clear-value { display: flex; align-items: center; gap: 8px; margin-bottom: 12px; }
.row-select { min-width: 28px; }
.selection-bar input, .row-select input { width: 18px; height: 18px; margin: 0; }
.environment-editor-modal, .group-manager { display: grid; grid-template-columns: minmax(0, 1fr); gap: 4px; min-width: 0; }
.environment-editor-modal select, .environment-editor-modal textarea { min-width: 0; max-width: 100%; width: 100%; }
.environment-editor-modal textarea { resize: vertical; }
.env-editor-actions { display: flex; gap: 10px; }
.preview-list, .delete-list { max-height: 28dvh; overflow-y: auto; margin: 0 0 16px; padding: 0; list-style: none; overflow-wrap: anywhere; }
.preview-list li { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; gap: 8px; padding: 8px 0; border-bottom: 1px solid #dfe2e7; }
.preview-list li span:last-child { max-width: 9em; text-align: right; }
fieldset { min-width: 0; border: 0; padding: 0; margin: 0; }
.environment-list, .group-list { list-style: none; padding: 0; margin: 0; }
.environment-list > li, .group-list > li { display: flex; align-items: center; gap: 16px; padding: 16px 0; border-bottom: 1px solid #dfe2e7; }
.variable-info { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.variable-info h2 { overflow-wrap: anywhere; }
.variable-info p { margin: 8px 0 0; }
.variable-actions { flex-shrink: 0; }
.group-filters { display: flex; flex-wrap: wrap; gap: 8px; margin: 12px 0 16px; }
.group-filters button { padding: 4px 12px; border: 1px solid #dfe2e7; border-radius: 999px; background: #fff; cursor: pointer; }
.group-filters button.active { border-color: #1f2937; background: #1f2937; color: #fff; }
.group-manager { gap: 16px; }
.group-list li > div:first-child { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.group-filters button { max-width: 100%; overflow-wrap: anywhere; white-space: normal; }
@media (max-width: 500px) {
  .environment-list > li { display: grid; grid-template-columns: auto minmax(0, 1fr); }
  .environment-list .variable-actions { grid-column: 2; flex-wrap: wrap; justify-content: flex-end; }
  .section-heading { flex-wrap: wrap; }
  .preview-list li { grid-template-columns: auto minmax(0, 1fr); }
  .preview-list li span:last-child { grid-column: 2; max-width: none; text-align: left; }
}
@media (max-width: 760px) { .environment-list > li, .group-list > li { gap: 8px; } }
</style>
