<script setup lang="ts">
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Download, KeyRound, Layers, Pencil, Plus, RefreshCw, Save, Trash2, Upload } from '@lucide/vue'
import { ApiError, newRequestRef } from '../api'
import {
  environmentExportUrl, importEnvironment, listEnvironment, listEnvironmentGroups,
  recordEnvironmentExport, validEnvironmentKey, validEnvironmentValue, writeEnvironment,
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
const formatDate = (value: string) => new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'medium', hour12: false }).format(new Date(value))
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
    const found = await Promise.all([listEnvironment(active.signal), listEnvironmentGroups(active.signal)])
    if (epoch === generation && !active.signal.aborted && same(value)) {
      items.value = found[0].items
      groups.value = found[1].items
      if (groupFilter.value && groupFilter.value !== 'none' && !groups.value.some(group => group.id === groupFilter.value)) groupFilter.value = ''
      if (groupFilter.value === 'none' && !groups.value.length) groupFilter.value = ''
    }
  } catch (cause) { if (epoch === generation && !active.signal.aborted && same(value)) error.value = message(cause) }
  finally { if (epoch === generation && same(value)) loading.value = false }
}
function clearEditor() { mode.value = null; editing.value = null; key.value = ''; secret.value = ''; groupID.value = null }
function cancel() { if (!writing.value) clearEditor() }
function begin(item: EnvironmentVariable | null) {
  syncReference()
  if (blocked.value) return
  clearEditor()
  editing.value = item ? { ...item } : null
  key.value = item?.key ?? ''
  groupID.value = item?.group_id ?? null
  mode.value = item ? 'update' : 'create'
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
async function submit(action: 'create' | 'update' | 'delete') {
  syncReference()
  const value = scope()
  if (!value || blocked.value || action !== 'delete' && !mode.value) return
  const target = action === 'delete' ? deleting.value : editing.value
  const variableKey = action === 'create' ? key.value : target?.key ?? ''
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
  if (!importText.value.trim()) { error.value = '请粘贴或输入 .env 内容。'; return }
  await runBatch('environment.import', reference => importEnvironment({
    text: importText.value, conflict: importConflict.value, group_id: importGroup.value || undefined,
  }, reference), result => {
    const summary = result as ImportResult
    importOpen.value = false; importText.value = ''
    return `导入完成：新增 ${summary.created}，更新 ${summary.updated}，跳过 ${summary.skipped}`
  })
}
async function submitExport() {
  await runBatch('environment.export', reference => recordEnvironmentExport({
    group_id: exportGroup.value || undefined, include_values: exportIncludeValues.value,
  }, reference), result => {
    exportResult.value = result as ExportResult
    return `已记录导出 ${exportResult.value.count} 个键，请下载文件`
  })
}
function downloadExport() {
  const url = environmentExportUrl({ group_id: exportGroup.value || undefined, include_values: exportIncludeValues.value })
  const link = document.createElement('a')
  link.href = `/api/v1/${url}`
  link.download = exportIncludeValues.value ? 'environment.env' : 'environment.env.example'
  link.click()
}
async function refresh() { if (writing.value) return; syncReference(); clearEditor(); deleting.value = null; await load() }
watch([() => session.instanceId, () => session.session, () => session.authenticated], () => {
  stopRead(); writeGeneration++; writing.value = false; clearEditor(); deleting.value = null; items.value = null; groups.value = []; pending.value = null
  query.value = ''; groupFilter.value = ''; error.value = ''; notice.value = ''; storageError.value = ''
  groupDialog.value = null; editingGroup.value = null; deletingGroup.value = null
  importOpen.value = false; importText.value = ''; exportOpen.value = false; exportResult.value = null
  syncReference()
  if (session.authenticated) void load()
}, { immediate: true, flush: 'sync' })
function foreground() { if (document.visibilityState === 'visible') syncReference() }
window.addEventListener('pageshow', foreground)
document.addEventListener('visibilitychange', foreground)
onBeforeUnmount(() => { disposed = true; stopRead(); writeGeneration++; clearEditor(); window.removeEventListener('pageshow', foreground); document.removeEventListener('visibilitychange', foreground) })
defineExpose({ refresh })
</script>

<template>
  <section class="environment-page" aria-labelledby="environment-title" :aria-busy="loading || writing">
    <div class="section-heading">
      <h1 v-if="!props.embedded" id="environment-title" class="heading-6">全局环境变量</h1><h2 v-else id="environment-title" class="title-2">全局环境变量</h2>
      <div class="heading-toolbar heading-actions">
        <SearchDialog label="搜索变量名" :model-value="query" placeholder="输入变量名关键字" icon-aria-label="打开变量搜索" @update:model-value="query = $event" @submit="() => {}" />
        <button type="button" class="icon-button" title="批量导入" aria-label="批量导入" :disabled="blocked" @click="importOpen = true; importText = ''; error = ''"><Upload :size="18" aria-hidden="true" /><span class="sr-only">批量导入</span></button>
        <button type="button" class="icon-button" title="导出环境变量" aria-label="导出环境变量" :disabled="blocked" @click="exportOpen = true; exportResult = null; error = ''"><Download :size="18" aria-hidden="true" /><span class="sr-only">导出环境变量</span></button>
        <button type="button" class="icon-button" title="管理分组" aria-label="管理分组" :disabled="blocked" @click="openGroupDialog('create', null)"><Layers :size="18" aria-hidden="true" /><span class="sr-only">管理分组</span></button>
        <button type="button" class="icon-button" title="新建变量" aria-label="新建变量" :disabled="blocked || (items?.length ?? 0) >= 2000" @click="begin(null)"><Plus :size="20" aria-hidden="true" /><span class="sr-only">新建变量</span></button>
        <button type="button" class="icon-button" title="刷新环境变量" aria-label="刷新环境变量" :disabled="loading || writing" @click="refresh"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <div class="list-meta-bar"><span>全局环境变量</span><span>{{ items?.length ?? 0 }} / 2000 个</span></div>
    <p class="body-6">任务启动时可以读取这里保存的变量。面板不会在列表中显示已保存的值；修改时请输入完整的新值。导入与导出可用于批量迁移 .env 配置。</p>
    <div v-if="groups.length" class="group-filters" role="group" aria-label="按分组筛选">
      <button type="button" :class="{ active: !groupFilter }" @click="groupFilter = ''">全部分组</button>
      <button v-for="group in groups" :key="group.id" type="button" :class="{ active: groupFilter === group.id }" @click="groupFilter = group.id">{{ group.name }}</button>
      <button type="button" :class="{ active: groupFilter === 'none' }" @click="groupFilter = 'none'">未分组</button>
    </div>
    <ToastStack><p v-if="error" class="error body-6" role="alert">{{ error }}</p><p v-if="notice" class="body-6" role="status">{{ notice }}</p></ToastStack>

    <div v-if="pending && !writing && unresolved.has(pending.status ?? 'unknown')" class="body-6" role="status">
      上次变量操作结果尚未确认，请不要重复操作
      <OperationPanel compact :request-id="pending.request_id" @reference-change="syncReference" />
    </div>

    <p v-if="storageError" class="error body-6" role="alert">{{ storageError }}</p>
    <button v-if="storageError" type="button" class="button-sm" @click="syncReference">刷新操作记录</button>
    <ModalCard v-if="mode" :title="mode === 'create' ? '新建变量' : '修改变量值'" kicker="全局环境变量" close-label="取消变量编辑" :close-disabled="writing" @close="cancel">
      <form class="environment-editor-modal" @submit.prevent="submit(mode!)">
      <fieldset :disabled="blocked">
        <div class="field"><label for="environment-key">变量名</label><input id="environment-key" v-model="key" required maxlength="200" autocomplete="off" autocapitalize="off" spellcheck="false" :readonly="mode === 'update'" /></div>
        <div class="field"><label for="environment-value">{{ mode === 'create' ? '值' : '新值' }}</label><textarea id="environment-value" v-model="secret" rows="4" autocomplete="off" autocapitalize="off" spellcheck="false"></textarea></div>
        <div v-if="groups.length" class="field"><label for="environment-group">所属分组</label>
          <select id="environment-group" v-model="groupID">
            <option :value="null">未分组</option>
            <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option>
          </select>
        </div>
        <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Save aria-hidden="true" />{{ writing ? '正在保存' : '保存变量' }}</button><button type="button" class="button-sm" :disabled="writing" @click="cancel">取消</button></div>
      </fieldset>
    </form>
    </ModalCard>
    <ModalCard v-if="groupDialog" :title="groupDialog === 'create' ? '环境变量分组' : '编辑分组'" kicker="分组管理" close-label="关闭分组弹窗" :close-disabled="writing" @close="closeGroupDialog">
      <div class="group-manager">
        <ul v-if="groups.length" class="group-list">
          <li v-for="group in groups" :key="group.id">
            <div><strong>{{ group.name }}</strong><span v-if="group.prefix" class="body-6"> · {{ group.prefix }}</span><span v-if="group.remark" class="body-6"> · {{ group.remark }}</span></div>
            <div class="variable-actions">
              <button type="button" class="icon-button" :aria-label="`编辑分组 ${group.name}`" :disabled="blocked" @click="openGroupDialog('update', group)"><Pencil aria-hidden="true" /></button>
              <button type="button" class="icon-button" :aria-label="`删除分组 ${group.name}`" :disabled="blocked" @click="deletingGroup = group"><Trash2 aria-hidden="true" /></button>
            </div>
          </li>
        </ul>
        <p v-else class="body-6">暂无分组。</p>
        <form class="environment-editor-modal" @submit.prevent="submitGroup(groupDialog)">
          <fieldset :disabled="blocked">
            <div class="field"><label for="group-name">分组名称</label><input id="group-name" v-model="groupName" required maxlength="200" /></div>
            <div class="field"><label for="group-prefix">前缀（可选）</label><input id="group-prefix" v-model="groupPrefix" maxlength="200" /></div>
            <div class="field"><label for="group-remark">备注（可选）</label><input id="group-remark" v-model="groupRemark" maxlength="2000" /></div>
            <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Save aria-hidden="true" />{{ writing ? '正在保存' : groupDialog === 'create' ? '新建分组' : '保存分组' }}</button><button type="button" class="button-sm" :disabled="writing" @click="closeGroupDialog">取消</button></div>
          </fieldset>
        </form>
      </div>
    </ModalCard>
    <ModalCard v-if="importOpen" title="批量导入环境变量" kicker=".env" close-label="关闭导入弹窗" :close-disabled="writing" @close="!writing && (importOpen = false)">
      <form class="environment-editor-modal" @submit.prevent="submitImport">
        <fieldset :disabled="blocked">
          <div class="field"><label for="import-text">.env 文本内容</label><textarea id="import-text" v-model="importText" rows="8" placeholder="KEY=value 或 export KEY=&quot;value&quot;"></textarea></div>
          <div class="field"><label for="import-conflict">同名变量</label>
            <select id="import-conflict" v-model="importConflict"><option value="skip">跳过已有变量</option><option value="overwrite">覆盖已有变量</option></select>
          </div>
          <div v-if="groups.length" class="field"><label for="import-group">导入到分组</label>
            <select id="import-group" v-model="importGroup"><option value="">不指定分组</option><option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option></select>
          </div>
          <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Upload aria-hidden="true" />{{ writing ? '正在导入' : '开始导入' }}</button><button type="button" class="button-sm" :disabled="writing" @click="importOpen = false">取消</button></div>
        </fieldset>
      </form>
    </ModalCard>
    <ModalCard v-if="exportOpen" title="导出环境变量" kicker=".env" close-label="关闭导出弹窗" :close-disabled="writing" @close="!writing && (exportOpen = false)">
      <form class="environment-editor-modal" @submit.prevent="submitExport">
        <fieldset :disabled="blocked">
          <div class="field"><label for="export-group">导出范围</label>
            <select id="export-group" v-model="exportGroup"><option value="">全部分组</option><option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option></select>
          </div>
          <div class="field"><label for="export-values">导出内容</label>
            <select id="export-values" v-model="exportIncludeValues"><option :value="true">包含变量值（敏感）</option><option :value="false">仅导出模板（不含值）</option></select>
          </div>
          <div class="env-editor-actions"><button type="submit" class="button-sm primary-button"><Download aria-hidden="true" />{{ writing ? '正在准备' : '生成导出记录' }}</button><button type="button" class="button-sm" :disabled="writing" @click="exportOpen = false">取消</button></div>
        </fieldset>
      </form>
      <p v-if="exportResult" class="body-6" role="status">已记录 {{ exportResult.count }} 个变量键，操作回执不含明文值。</p>
      <button v-if="exportResult" type="button" class="button-sm primary-button" @click="downloadExport">下载 .env 文件</button>
    </ModalCard>
    <p v-if="loading" class="body-6" role="status">正在加载环境变量</p>
    <ul v-if="items && !mode" class="environment-list">
      <li v-for="item in filtered" :key="item.key"><div class="variable-info"><h2 class="title-3 mono">{{ item.key }}</h2><p class="body-6"><KeyRound :size="14" aria-hidden="true" />已设置 · <span v-if="item.group_id">{{ groupMap.get(item.group_id) ?? '已删除分组' }} · </span><time :datetime="item.updated_at">{{ formatDate(item.updated_at) }}</time></p></div><div class="variable-actions"><button type="button" class="icon-button" :title="`替换 ${item.key} 的值`" :aria-label="`替换 ${item.key} 的值`" :disabled="blocked" @click="begin(item)"><Pencil aria-hidden="true" /></button><button type="button" class="icon-button" :title="`删除 ${item.key}`" :aria-label="`删除 ${item.key}`" :disabled="blocked" @click="deleting = { ...item }"><Trash2 aria-hidden="true" /></button></div></li>
    </ul>
    <p v-if="items && !mode && !filtered.length" class="body-6">{{ query || groupFilter ? '没有符合条件的环境变量' : '暂无全局环境变量' }}</p>
    <ConfirmDialog v-if="deleting" title="删除环境变量" :target="deleting.key" target-label="变量" :version="String(deleting.revision)" confirm-label="确认删除" :disabled="blocked" @cancel="deleting = null" @confirm="submit('delete')" />
    <ConfirmDialog v-if="deletingGroup" title="删除环境变量分组" :target="deletingGroup.name" target-label="分组" :version="String(deletingGroup.revision)" confirm-label="确认删除" :disabled="blocked" @cancel="deletingGroup = null" @confirm="submitGroup('delete')">
      <p class="body-6">分组将被删除，组内变量会保留并变为未分组。</p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.environment-page { min-width: 0; }
.environment-toolbar, .variable-actions { display: flex; align-items: center; gap: 8px; }
.environment-toolbar { align-items: flex-end; margin-bottom: 24px; flex-wrap: wrap; }
.environment-toolbar .field { flex: 1; min-width: 160px; max-width: 480px; margin: 0; }
.environment-toolbar label { display: flex; align-items: center; gap: 8px; }
.environment-editor-modal { display: grid; gap: 4px; }
.env-editor-actions { display: flex; gap: 10px; }
.environment-editor .field { max-width: 640px; }
.environment-editor textarea { width: 100%; resize: vertical; min-height: 96px; }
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
.group-manager { display: grid; gap: 16px; }
.original-request { margin-bottom: 16px; overflow-wrap: anywhere; }
@media (max-width: 760px) { .environment-list > li, .group-list > li { gap: 8px; } }
</style>
