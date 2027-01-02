<script setup lang="ts">
import { locale, msg } from '../i18n'
import { useOperationSpin } from '../spin'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ChevronLeft, ChevronRight, Copy, Download, FileArchive, FileCode2, FilePen, FileText, Folder, Image, MoreHorizontal, Move, Pencil, Play, Plus, RefreshCw, Terminal, Trash2, X } from '@lucide/vue'
import { ApiError } from '../api'
import DirectoryCreator from '../components/DirectoryCreator.vue'
import ChangeEditor from '../components/ChangeEditor.vue'
import FileEditor from '../components/FileEditor.vue'
import ScriptImporter from '../components/ScriptImporter.vue'
import ScriptRepoPull from '../components/ScriptRepoPull.vue'
import ScriptDebug from '../components/ScriptDebug.vue'
import ScriptCopyDialog from '../components/ScriptCopyDialog.vue'
import SearchDialog from '../components/SearchDialog.vue'
import { useDialogLayer } from '../components/dialog-focus'
import { listScriptTree, parseScriptsSearch, readScriptFile, scriptDownloadURL, type ScriptEntry, type ScriptTree } from '../scripts'
import { useSessionStore } from '../session'
import { runtimeIssue, scriptRuntime, useRuntimeCatalog } from '../runtime-capabilities'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const { catalog: runtimeCatalog, refresh: refreshRuntimes } = useRuntimeCatalog()
const fileRuntime = (path: string) => scriptRuntime(runtimeCatalog.value, path)
const result = ref<ScriptTree | null>(null)
const error = ref('')
const loading = ref(false)
const refreshing = ref(false)
const uiSpin = useOperationSpin(refreshing)
const search = ref('')
const selection = ref({ path: '', file: '', q: '', page: 1 })
const openMenu = ref<string | null>(null)
const dialog = ref<{ kind: 'edit' | 'debug' | 'rename' | 'move' | 'delete'; entry: Pick<ScriptEntry, 'name' | 'path'> } | null>(null)
const copyEntry = ref<ScriptEntry | null>(null)
const createOpen = ref(false)
const actionDialog = useDialogLayer(() => { if (dialog.value?.kind !== 'edit') closeAction() })
const createDialog = useDialogLayer(() => { createOpen.value = false })
const createTab = ref<'file' | 'folder' | 'import' | 'repo'>('file')
const actionError = ref('')
const pages = computed(() => Math.max(1, Math.ceil((result.value?.total ?? 0) / 20)))
const dialogTitle = computed(() => {
  const kind = dialog.value?.kind
  return kind === 'edit' ? '编辑' : kind === 'debug' ? '调试' : kind === 'rename' ? '重命名' : kind === 'move' ? '移动' : kind === 'delete' ? '删除' : ''
})
const moveBase = computed(() => {
  const current = dialog.value
  if (!current || current.kind !== 'move') return ''
  const parent = current.entry.path.split('/').slice(0, -1).join('/')
  return parent ? `${parent}/` : ''
})
let controller: AbortController | null = null
let generation = 0
function target(path: string, page = 1, q = '', file = '') {
  return { path: '/scripts', query: { ...(path ? { path } : {}), ...(page > 1 ? { page: String(page) } : {}), ...(q ? { q } : {}), ...(file ? { file } : {}) } }
}
async function refresh() {
  refreshing.value = true
  generation++
  controller?.abort()
  error.value = ''
  try { selection.value = parseScriptsSearch(route.fullPath.slice(route.path.length)) }
  catch (cause) { selection.value = { path: '', file: '', q: '', page: 1 }; error.value = cause instanceof ApiError ? cause.message : '目录路径有误，请重试。'; return }
  search.value = selection.value.q
  if (!session.authenticated) { refreshing.value = false; return }
  const epoch = generation
  const scope = { instance: session.instanceId, session: session.session }
  controller = new AbortController()
  const signal = controller.signal
  const current = () => generation === epoch && !signal.aborted && scope.instance === session.instanceId && scope.session === session.session
  loading.value = result.value === null
  try {
    const value = await listScriptTree({ ...selection.value, pageSize: 20 }, signal)
    if (!current()) return
    result.value = value
    if (selection.value.page > pages.value) void router.replace(target(selection.value.path, pages.value, selection.value.q, selection.value.file))
  } catch (cause) { if (current()) error.value = cause instanceof ApiError ? cause.message : '无法加载脚本目录。' }
  finally { if (current()) { loading.value = false; refreshing.value = false } }
}
function searchFiles() {
  const next = target(selection.value.path, 1, search.value.trim(), selection.value.file)
  try { parseScriptsSearch(router.resolve(next).fullPath.slice('/scripts'.length)) }
  catch { error.value = '搜索内容太长或包含不支持的字符。'; return }
  if (router.resolve(next).fullPath === route.fullPath) void refresh()
  else void router.replace(next)
}

function formatSize(size: number): string {
  if (!Number.isFinite(size) || size < 0) return '0 B'
  if (size < 1024) return `${size} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = size / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++ }
  return `${value >= 100 ? value.toFixed(0) : value >= 10 ? value.toFixed(1) : value.toFixed(2).replace(/0$/, '')} ${units[unit]}`
}
function entryVisual(entry: ScriptEntry): { icon: unknown; cls: string; tag: string } {
  if (entry.kind === 'directory') return { icon: Folder, cls: 'kind-folder', tag: '' }
  if (entry.kind !== 'file') return { icon: FileText, cls: 'kind-other', tag: '' }
  const ext = (entry.name.split('.').at(-1) || '').toLowerCase()
  if (['sh', 'bash', 'py', 'js', 'ts', 'mjs', 'go', 'rb', 'pl'].includes(ext)) return { icon: FileCode2, cls: 'kind-code', tag: ext.toUpperCase() }
  if (['json', 'yaml', 'yml', 'toml', 'ini', 'conf', 'env', 'xml', 'sql'].includes(ext)) return { icon: Terminal, cls: 'kind-config', tag: ext.toUpperCase() }
  if (['zip', 'tar', 'gz', '7z', 'rar', 'tgz'].includes(ext)) return { icon: FileArchive, cls: 'kind-archive', tag: ext.toUpperCase() }
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg'].includes(ext)) return { icon: Image, cls: 'kind-image', tag: ext.toUpperCase() }
  if (['md', 'txt'].includes(ext)) return { icon: FileText, cls: 'kind-doc', tag: ext.toUpperCase() }
  return { icon: FileText, cls: 'kind-doc', tag: ext.toUpperCase() }
}
function menuStyle(entry: ScriptEntry): Record<string, string> {
  const el = document.querySelector<HTMLElement>(`[data-menu-btn="${CSS.escape(entry.path)}"]`)
  const rect = el?.getBoundingClientRect()
  if (!rect) return { position: 'fixed', right: '16px', top: '120px' }
  const left = Math.max(12, Math.min(window.innerWidth - 136, rect.right - 128))
  const below = rect.bottom + 6
  const top = below + 170 > window.innerHeight ? Math.max(12, rect.top - 176) : below
  return { position: 'fixed', left: `${Math.round(left)}px`, top: `${Math.round(top)}px`, zIndex: '190' }
}
function openMenuKey(event: KeyboardEvent) { if (event.key === 'Escape') openMenu.value = null }

function refreshPage() { void refreshRuntimes(); void refresh() }
function fileSaved(path?: string) {
  createOpen.value = false
  if (!path) { void refresh(); return }
  void router.replace(target(path.split('/').slice(0, -1).join('/'), 1, '', path))
}
function openDialog(kind: 'edit' | 'debug' | 'rename' | 'move' | 'delete', entry: ScriptEntry) {
  openMenu.value = null
  actionError.value = ''
  dialog.value = { kind, entry }
}
function openCreate() {
  actionError.value = ''
  createTab.value = 'file'
  createOpen.value = true
}
function directoryCreated() { createOpen.value = false; void refresh() }
async function downloadEntry(entry: ScriptEntry) {
  openMenu.value = null
  actionError.value = ''
  if (entry.kind !== 'file') return
  try {
    const file = await readScriptFile(entry.path)
    const link = document.createElement('a')
    link.href = scriptDownloadURL(file)
    link.download = entry.name
    document.body.append(link)
    link.click()
    link.remove()
  } catch (cause) { actionError.value = cause instanceof ApiError ? cause.message : '无法下载该文件。' }
}
function closeAction() {
  dialog.value = null
  if (selection.value.file) void router.replace(target(selection.value.path, selection.value.page, selection.value.q))
}
function closeDialogs() {
  openMenu.value = null
  dialog.value = null
  copyEntry.value = null
  createOpen.value = false
}
watch(() => route.fullPath, () => {
  closeDialogs()
  void refresh()
  const path = selection.value.file
  if (path) dialog.value = { kind: 'edit', entry: { path, name: path.split('/').at(-1) ?? path } }
}, { immediate: true })
watch([() => session.instanceId, () => session.session], () => { closeDialogs(); void refresh() }, { flush: 'sync' })
window.addEventListener('keydown', openMenuKey)
onBeforeUnmount(() => { generation++; controller?.abort(); window.removeEventListener('keydown', openMenuKey) })
defineExpose({ refresh: refreshPage })
</script>

<template>
  <section class="scripts-page" aria-labelledby="scripts-title" :aria-busy="loading" @click="openMenu = null" @scroll="openMenu = null">
    <div class="section-heading">
      <h1 id="scripts-title" class="heading-6">{{ msg('脚本文件') }}</h1>
      <div class="heading-toolbar heading-actions">
        <SearchDialog :label="msg('搜索文件')" :model-value="search" :placeholder="msg('文件名关键字')" :icon-aria-label="msg('打开文件搜索')" @update:model-value="search = $event" @submit="searchFiles" />
        <button type="button" class="icon-button script-create-trigger" :title="msg('新建')" :aria-label="msg('新建')" @click="openCreate"><Plus :size="20" aria-hidden="true" /><span class="sr-only">{{ msg('新建') }}</span></button>
        <button type="button" class="icon-button" :title="msg('刷新脚本目录')" :aria-label="msg('刷新脚本目录')" :disabled="loading" @click="refreshPage"><RefreshCw :class="{ 'long-rotate-icon': uiSpin }" :size="18" aria-hidden="true" /></button>
      </div>
    </div>
    <nav v-if="result" class="script-breadcrumbs body-6" :aria-label="msg('脚本路径')">
      <template v-for="(crumb, index) in result.breadcrumbs" :key="crumb.path"><span v-if="index" aria-hidden="true">/</span><RouterLink :to="target(crumb.path)" :aria-current="crumb.path === result.path ? 'location' : undefined">{{ crumb.name }}</RouterLink></template>
    </nav>
    <p v-if="loading && !result" class="body-6" role="status">{{ msg('正在加载目录') }}</p>
    <p v-if="error" class="error body-6" role="alert">{{ msg(error) }}</p>
    <p v-if="actionError" class="error body-6" role="alert">{{ msg(actionError) }}</p>
    <template v-if="result && !error">
      <div class="list-meta-bar"><span>{{ msg('共 {count} 项', { count: result.total }) }}</span><span>{{ msg('第 {page} / {total} 页', { page: result.page, total: pages }) }}</span></div>
      <p v-if="!result.items.length" class="body-6">{{ selection.q ? msg('没有符合条件的文件') : msg('目录为空') }}</p>
      <ul class="script-list" :aria-label="msg('脚本目录')">
        <li v-for="entry in result.items" :key="entry.path">
          <div class="script-row-left">
            <div class="script-row-main">
              <span class="kind-badge" :class="entryVisual(entry).cls"><component :is="entryVisual(entry).icon" :size="17" aria-hidden="true" /></span>
              <div class="script-text-wrap">
                <RouterLink v-if="entry.kind === 'directory' || entry.kind === 'file'" class="body-5 script-name" :class="entryVisual(entry).cls + '-text'" :to="entry.kind === 'directory' ? target(entry.path) : target(selection.path, selection.page, selection.q, entry.path)" :aria-current="entry.path === selection.file ? 'true' : undefined">{{ entry.name }}</RouterLink><span v-else class="body-5 script-name">{{ entry.name }}</span>
                 <span class="script-meta-line caption-2"><span v-if="entry.kind === 'file'" class="script-size">{{ formatSize(entry.size) }}</span><span class="script-size-sep" v-if="entry.kind === 'file'"> · </span><time class="script-time">{{ new Date(entry.modified_at).toLocaleString(locale, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) }}</time></span>
                 <span v-if="entry.kind === 'file' && fileRuntime(entry.path)?.status === 'unsupported'" class="body-6">{{ runtimeIssue(fileRuntime(entry.path)) }}</span>
              </div>
            </div>
          </div>
          <div v-if="entry.kind === 'directory' || entry.kind === 'file'" class="script-row-actions" @click.stop>
            <div class="script-menu">
              <button class="icon-button script-menu-trigger row-icon-btn" type="button" :data-menu-btn="entry.path" :aria-label="msg('更多脚本操作 {name}', { name: entry.name })" :aria-expanded="openMenu === entry.path" :title="msg('更多操作')" @click="openMenu = openMenu === entry.path ? null : entry.path"><MoreHorizontal :size="19" aria-hidden="true" /></button>
            </div>
          </div>
        </li>
      </ul>
      <nav class="script-pagination" :aria-label="msg('脚本分页')"><button type="button" class="icon-button" :title="msg('上一页')" :aria-label="msg('上一页')" :disabled="selection.page <= 1" @click="router.replace(target(selection.path, selection.page - 1, selection.q, selection.file))"><ChevronLeft :size="18" aria-hidden="true" /></button><span class="body-6">{{ selection.page }} / {{ pages }}</span><button type="button" class="icon-button" :title="msg('下一页')" :aria-label="msg('下一页')" :disabled="selection.page >= pages" @click="router.replace(target(selection.path, selection.page + 1, selection.q, selection.file))"><ChevronRight :size="18" aria-hidden="true" /></button></nav>
    </template>
    <Teleport to="body">
      <div v-if="openMenu" class="menu-shield" aria-hidden="true" @click.stop="openMenu = null"></div>
      <div v-for="entry in (openMenu ? (result?.items ?? []).filter(item => item.path === openMenu) : [])" :key="`smenu-${entry.path}`" class="script-menu-popover row-menu-popover" role="group" :style="menuStyle(entry)" :aria-label="msg('{name} 操作', { name: entry.name })">
<button v-if="entry.kind === 'file'" type="button" @click="openDialog('edit', entry); openMenu = null"><FilePen aria-hidden="true" />{{ msg('编辑') }}</button>
                <button type="button" @click="openDialog('rename', entry); openMenu = null"><Pencil aria-hidden="true" />{{ msg('重命名') }}</button>
                <button v-if="entry.kind === 'file'" type="button" @click="openDialog('debug', entry); openMenu = null"><Play aria-hidden="true" />{{ msg('调试') }}</button>
                <button type="button" @click="openMenu = null; copyEntry = entry"><Copy aria-hidden="true" />{{ msg('复制') }}</button>
                <button type="button" @click="openDialog('move', entry)"><Move aria-hidden="true" />{{ msg('移动') }}</button>
                <button v-if="entry.kind === 'file'" type="button" @click="downloadEntry(entry)"><Download aria-hidden="true" />{{ msg('下载') }}</button>
                <button type="button" class="danger" @click="openDialog('delete', entry)"><Trash2 aria-hidden="true" />{{ msg('删除') }}</button>
              
      </div>
      <div v-if="dialog" class="dialog-overlay" @click.self="dialog.kind !== 'edit' && closeAction()">
        <section :ref="actionDialog.dialog" class="dialog-card wide script-dialog" role="dialog" aria-modal="true" aria-labelledby="script-dialog-title" @keydown="actionDialog.keydown">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">{{ msg('脚本文件') }}</p><h2 id="script-dialog-title" class="title-2">{{ msg(dialogTitle) }} {{ dialog.entry.name }}</h2></div>
            <button class="icon-button" type="button" :aria-label="msg('关闭脚本操作')" :title="msg('关闭脚本操作')" @click="closeAction"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body">
            <FileEditor v-if="dialog.kind === 'edit'" :path="dialog.entry.path" :runtime-catalog="runtimeCatalog" :create-directory="result && !error ? selection.path : undefined" @saved="fileSaved" />
            <ScriptDebug v-else-if="dialog.kind === 'debug'" :path="dialog.entry.path" :runtime="fileRuntime(dialog.entry.path)" />
            <ChangeEditor v-else :initial-path="dialog.entry.path" :initial-action="dialog.kind === 'delete' ? 'delete' : 'rename'" :initial-destination="dialog.kind === 'move' ? moveBase : ''" :lock-action="true" :directory="selection.path" @changed="refresh" />
          </div>
        </section>
      </div>
      <div v-if="createOpen" class="dialog-overlay" @click.self="createOpen = false">
        <section :ref="createDialog.dialog" class="dialog-card wide" role="dialog" aria-modal="true" aria-labelledby="script-create-title" @keydown="createDialog.keydown">
          <header class="dialog-heading">
            <div><p class="dialog-kicker">{{ msg('脚本文件') }}</p><h2 id="script-create-title" class="title-2">{{ msg('新建') }}</h2></div>
            <button class="icon-button" type="button" :aria-label="msg('关闭新建')" :title="msg('关闭新建')" @click="createOpen = false"><X :size="18" aria-hidden="true" /></button>
          </header>
          <div class="dialog-body">
            <p class="body-6">{{ msg('当前目录：') }}<span class="mono">{{ selection.path || 'scripts' }}</span></p>
            <nav class="create-tabs" role="tablist" :aria-label="msg('新建方式')">
              <button type="button" role="tab" :aria-selected="createTab === 'file'" @click="createTab = 'file'">{{ msg('新建文本文件') }}</button>
              <button type="button" role="tab" :aria-selected="createTab === 'folder'" @click="createTab = 'folder'">{{ msg('新建文件夹') }}</button>
              <button type="button" role="tab" :aria-selected="createTab === 'import'" @click="createTab = 'import'">{{ msg('导入文件') }}</button>
              <button type="button" role="tab" :aria-selected="createTab === 'repo'" @click="createTab = 'repo'">{{ msg('从仓库拉取') }}</button>
            </nav>
            <FileEditor v-if="createTab === 'file' && result && !error" :create-directory="selection.path" :runtime-catalog="runtimeCatalog" @saved="fileSaved" />
            <DirectoryCreator v-if="createTab === 'folder' && result && !error" :directory="selection.path" @created="directoryCreated" />
            <ScriptImporter v-else-if="createTab === 'import' && result && !error" :directory="selection.path" :runtime-catalog="runtimeCatalog" />
            <ScriptRepoPull v-else-if="createTab === 'repo' && result && !error" :directory="selection.path" />
          </div>
          <div class="dialog-actions"><button class="button-sm" type="button" @click="createOpen = false">{{ msg('关闭') }}</button></div>
        </section>
      </div>
      <ScriptCopyDialog v-if="copyEntry" :path="copyEntry.path" :directory="selection.path" @done="refresh" @close="copyEntry = null" />
    </Teleport>
  </section>
</template>

<style scoped>
.scripts-page { min-width: 0; }
a { color: #056451; }
.script-breadcrumbs { display: flex; flex-wrap: wrap; gap: 8px; margin: 0 0 16px; padding: 10px 14px; border: 1px solid var(--line); border-radius: 8px; background: var(--surface); }
.script-breadcrumbs a { overflow-wrap: anywhere; min-width: 0; }
.script-toolbar { display: flex; align-items: end; gap: 10px; margin-bottom: 16px; }
.script-search { display: flex; align-items: end; gap: 8px; flex: 0 1 420px; min-width: 0; }
.script-search .field { flex: 1; min-width: 0; }
.script-search .field input { min-height: 36px; height: 36px; padding: 5px 10px; font-size: 13px; }
.script-search-button { padding: 6px 10px; font-size: 13px; line-height: 18px; min-height: 36px; height: 36px; white-space: nowrap; }
.script-create { padding: 6px 12px; font-size: 13px; line-height: 18px; min-height: 36px; height: 36px; white-space: nowrap; }
.script-list { list-style: none; margin: 0; padding: 0; }
.script-list { list-style: none; margin: 0; padding: 0; }
.script-list li { display: flex; flex-wrap: nowrap; align-items: center; justify-content: space-between; gap: 8px 10px; border-top: 1px solid #edf0f7; padding: 10px 12px; min-width: 0; overflow: visible; }
.script-list li:hover { background: #fafbfe; }
.script-row-left { flex: 1 1 200px; min-width: 0; }
.script-row-main { display: flex; align-items: center; gap: 10px; min-width: 0; width: 100%; }
.script-text-wrap { flex: 1; min-width: 0; display: grid; gap: 2px; }
.script-meta-line { color: #8a91a3; font-size: 12px; line-height: 16px; }
.kind-badge { display: inline-flex; align-items: center; justify-content: center; width: 30px; height: 30px; border-radius: 8px; flex-shrink: 0; }
.kind-folder { background: #fff4d9; color: #b97b16; }
.kind-code { background: #e8f0ff; color: #2f5fd0; }
.kind-config { background: #e9f7f1; color: #12805c; }
.kind-archive { background: #f3eaff; color: #7b49c9; }
.kind-image { background: #fdeef5; color: #c13c78; }
.kind-doc { background: #f0f3f8; color: #5a6478; }
.kind-other { background: #f3f4f6; color: #6b7280; }
.kind-folder-text { color: #3b4458 !important; font-weight: 600; }
.kind-code-text { color: #2856b8 !important; }
.kind-config-text { color: #147353 !important; }
.kind-archive-text { color: #6f3fc0 !important; }
.kind-image-text { color: #a93468 !important; }
.kind-doc-text { color: #424b5c !important; }
.script-row-actions { margin-left: auto; display: flex; flex-shrink: 0; align-items: center; gap: 2px; position: relative; z-index: 1; }
.script-action { padding: 4px 9px; min-height: 32px; font-size: 12px; border-color: transparent; background: transparent; box-shadow: none; color: var(--ink-soft); }
.script-action:hover { background: var(--primary-wash); }
.script-menu-trigger { width: 34px; min-width: 34px; height: 34px; }
.script-name { display: inline-block; min-width: 0; text-decoration: none; overflow-wrap: anywhere; line-height: 20px; }
.script-size, .script-time { color: #8a91a3; font-size: 12px; white-space: nowrap; }


.row-menu-popover { position: fixed; }
.script-pagination { display: flex; align-items: center; justify-content: flex-end; gap: 12px; margin-top: 16px; }
.script-dialog .dialog-body { padding-bottom: 4px; }
.script-dialog { grid-template-rows: auto minmax(0, 1fr); }
.script-dialog :deep(.change-editor) { border-top: 0; margin-top: 0; padding-top: 0; }
.script-dialog :deep(.file-editor), .script-dialog :deep(.script-debug) { border-top: 0; margin-top: 0; padding-top: 0; }
.create-tabs { display: flex; flex-wrap: wrap; gap: 6px; }
.create-tabs button { padding: 6px 12px; border: 1px solid var(--line); border-radius: 999px; background: transparent; color: inherit; font-size: 13px; cursor: pointer; }
.create-tabs button[aria-selected="true"] { border-color: var(--primary); color: var(--primary); font-weight: 600; }
.dialog-body :deep(.section-heading) { margin-top: 4px; }
.dialog-body :deep(.script-import) { border-top: 0; margin-top: 0; padding-top: 0; }
.dialog-body :deep(.script-repo) { border-top: 0; margin-top: 0; padding-top: 0; }
.dialog-body :deep(.directory-creator) { border-top: 0; margin-top: 0; padding-top: 0; }
@media (max-width: 760px) { .script-action { padding: 4px 5px; font-size: 11px; } .script-list li { padding: 10px; gap: 6px; } .script-row-main { gap: 8px; } }
</style>
